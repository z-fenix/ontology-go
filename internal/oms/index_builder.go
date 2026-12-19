package oms

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/acme/ontology/internal/objstore"
	"github.com/acme/ontology/internal/tenant"
)

// Index statuses.
const (
	IndexPending  = "PENDING"
	IndexBuilding = "BUILDING"
	IndexReady    = "READY"
	IndexFailed   = "FAILED"
)

const (
	// indexPoll is how often the builder looks for work that nobody told it about, such as a publish on another replica.
	indexPoll = time.Minute
	// indexYieldCheck must be well below PostgreSQL's deadlock_timeout (1s): a publish that waits for the table while
	// the build waits for the transaction of the publish is a deadlock, and PostgreSQL would abort either of them.
	indexYieldCheck = 200 * time.Millisecond
	indexYieldDelay = 3 * time.Second
)

// IndexBuilder creates the indexes that the active ontology versions declare, and removes those that none declares any
// more. It works in the background and without blocking reads or writes of the tables. One replica works at a time.
type IndexBuilder struct {
	pool *pgxpool.Pool
	wake chan struct{}
	// declared caches the indexes of the ontology versions seen last, so that looking for work reads no definitions.
	declared map[activeVersion][]objstore.Index
}

type activeVersion struct {
	org, ontology string
	version       int64
}

// NewIndexBuilder returns a builder over pool; start it with Run.
func NewIndexBuilder(pool *pgxpool.Pool) *IndexBuilder {
	return &IndexBuilder{pool: pool, wake: make(chan struct{}, 1)}
}

// Wake makes a running builder look for work now.
func (b *IndexBuilder) Wake() {
	if b == nil {
		return
	}
	select {
	case b.wake <- struct{}{}:
	default:
	}
}

// Run works until ctx ends.
func (b *IndexBuilder) Run(ctx context.Context) {
	for ctx.Err() == nil {
		wait, err := b.Reconcile(ctx)
		if err != nil && ctx.Err() == nil {
			slog.ErrorContext(ctx, "declared indexes: cannot look for work", "err", err)
		}
		timer := time.NewTimer(wait)
		select {
		case <-ctx.Done():
		case <-b.wake:
		case <-timer.C:
		}
		timer.Stop()
	}
}

// Reconcile does all the work that is due, and returns how long to wait before looking again.
func (b *IndexBuilder) Reconcile(ctx context.Context) (time.Duration, error) {
	// A connection of its own: a build can take hours, and changes the settings of the session.
	conn, err := pgx.ConnectConfig(ctx, b.pool.Config().ConnConfig.Copy())
	if err != nil {
		return indexPoll, err
	}
	defer func() {
		_ = conn.Close(context.WithoutCancel(ctx))
		<-conn.PgConn().CleanupDone() // has asked PostgreSQL to stop a build that was under way
	}()
	// PostgreSQL would finish a build that nobody waits for, and nobody would make it give way: it has to notice when
	// this process or its machine is gone.
	if _, err := conn.Exec(ctx, `SET statement_timeout = 0; SET lock_timeout = 0; SET client_connection_check_interval = '5s';
SET tcp_keepalives_idle = 30; SET tcp_keepalives_interval = 10; SET tcp_keepalives_count = 3`); err != nil {
		return indexPoll, err
	}
	var mine bool
	if err := conn.QueryRow(ctx, `SELECT pg_try_advisory_lock(hashtext('oms_object_index'))`).Scan(&mine); err != nil {
		return indexPoll, err
	}
	if !mine {
		return 10 * time.Second, nil // another replica is at it; it may have missed the latest publish
	}
	for {
		wait, err := b.step(ctx, conn)
		if err != nil {
			return 10 * time.Second, err
		}
		if wait > 0 {
			return wait, nil
		}
	}
}

// step builds or removes one index. It returns 0 when there may be more to do, else how long to wait.
func (b *IndexBuilder) step(ctx context.Context, conn *pgx.Conn) (time.Duration, error) {
	wanted, err := b.wanted(ctx)
	if err != nil {
		return 0, err
	}
	if err := b.record(ctx, wanted); err != nil {
		return 0, err
	}
	names := make([]string, 0, len(wanted))
	for name := range wanted {
		names = append(names, name)
	}
	var due string
	err = b.pool.QueryRow(ctx, `SELECT name FROM oms.object_index
WHERE name = ANY($1) AND status <> 'READY' AND next_attempt_at <= now() ORDER BY next_attempt_at, name LIMIT 1`, names).Scan(&due)
	if err == nil {
		return 0, b.build(ctx, conn, wanted[due])
	}
	if !errors.Is(err, pgx.ErrNoRows) {
		return 0, err
	}
	// An index that another one replaces stays until that one is ready.
	var unused, table string
	err = b.pool.QueryRow(ctx, `SELECT name, table_name FROM oms.object_index o WHERE name <> ALL($1) AND next_attempt_at <= now()
  AND NOT EXISTS (SELECT 1 FROM oms.object_index n WHERE n.table_name = o.table_name AND n.name = ANY($1) AND n.status <> 'READY')
ORDER BY name LIMIT 1`, names).Scan(&unused, &table)
	if err == nil {
		return 0, b.remove(ctx, conn, unused, table)
	}
	if !errors.Is(err, pgx.ErrNoRows) {
		return 0, err
	}
	var seconds float64
	err = b.pool.QueryRow(ctx, `SELECT coalesce(extract(epoch FROM min(next_attempt_at) - now()), $2)::float8 FROM oms.object_index
WHERE next_attempt_at > now() AND (name <> ALL($1) OR status <> 'READY')`, names, indexPoll.Seconds()).Scan(&seconds)
	return min(max(time.Duration(seconds*float64(time.Second)), time.Second), indexPoll), err
}

// wanted returns the indexes that the active versions of all organizations declare, by name.
func (b *IndexBuilder) wanted(ctx context.Context) (map[string]objstore.Index, error) {
	rows, err := b.pool.Query(ctx, `SELECT id FROM iam.organization WHERE id <> $1`, tenant.DefaultOrgID)
	if err != nil {
		return nil, err
	}
	orgs, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		return nil, err
	}
	out, seen := map[string]objstore.Index{}, map[activeVersion][]objstore.Index{}
	for _, org := range append([]string{tenant.DefaultOrgID}, orgs...) {
		octx := tenant.WithOrg(ctx, org)
		rows, err := b.pool.Query(octx, `SELECT org_id, api_name, active_version FROM oms.ontology WHERE org_id = $1 AND active_version IS NOT NULL`, org)
		if err != nil {
			return nil, err
		}
		active, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (v activeVersion, err error) {
			return v, row.Scan(&v.org, &v.ontology, &v.version)
		})
		if err != nil {
			return nil, err
		}
		for _, v := range active {
			list, ok := b.declared[v]
			if !ok {
				ont, err := NewStore(b.pool).GetCompiled(octx, v.ontology, v.version)
				if err != nil {
					return nil, err
				}
				if ont != nil {
					if list, err = objstore.DeclaredIndexes(ont); err != nil {
						return nil, err
					}
				}
			}
			seen[v] = list
			for _, ix := range list {
				out[ix.Name] = ix
			}
		}
	}
	b.declared = seen
	return out, nil
}

// record brings oms.object_index in line with what is wanted and with what the database has. Only the holder of the
// lock calls it, so a row that says BUILDING was left by a builder that stopped.
func (b *IndexBuilder) record(ctx context.Context, wanted map[string]objstore.Index) error {
	var names, tables []string
	for _, ix := range wanted {
		names, tables = append(names, ix.Name), append(tables, ix.Table)
	}
	return pgx.BeginFunc(ctx, b.pool, func(tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, `INSERT INTO oms.object_index (name, table_name) SELECT * FROM unnest($1::text[], $2::text[])
ON CONFLICT (name) DO NOTHING`, names, tables); err != nil {
			return err
		}
		_, err := tx.Exec(ctx, `UPDATE oms.object_index o SET
  status = CASE WHEN s.valid THEN 'READY' ELSE 'PENDING' END,
  error = '', builder_pid = NULL,
  finished_at = CASE WHEN s.valid THEN coalesce(o.finished_at, now()) END,
  next_attempt_at = CASE WHEN o.status = 'READY' THEN now() ELSE o.next_attempt_at END
FROM (SELECT n.name, `+indexIsValid+` AS valid FROM oms.object_index n) s
WHERE s.name = o.name AND CASE WHEN s.valid THEN o.status <> 'READY' ELSE o.status IN ('READY', 'BUILDING') END`, objstore.Schema)
		return err
	})
}

const queryCanceled = "57014"

// indexIsValid tells whether index n.name exists in schema $1 and is complete.
const indexIsValid = `EXISTS (SELECT 1 FROM pg_index i JOIN pg_class c ON c.oid = i.indexrelid
  WHERE c.relname = n.name AND c.relnamespace = to_regnamespace($1) AND i.indisvalid)`

func (b *IndexBuilder) build(ctx context.Context, conn *pgx.Conn, ix objstore.Index) error {
	if _, err := b.pool.Exec(ctx, `UPDATE oms.object_index SET status = 'BUILDING', error = '', attempts = attempts + 1,
  builder_pid = $2, started_at = now(), finished_at = NULL WHERE name = $1`, ix.Name, int64(conn.PgConn().PID())); err != nil {
		return err
	}
	slog.InfoContext(ctx, "declared indexes: building", "index", ix.Name, "table", ix.Table)
	start := time.Now()
	// A failed attempt leaves an invalid index, which every write would go on maintaining.
	yielded, err := b.online(ctx, conn, ix.Table, objstore.DropIndex(ix.Name), ix.Create)
	switch {
	case ctx.Err() != nil:
		return ctx.Err()
	case err == nil:
		slog.InfoContext(ctx, "declared indexes: ready", "index", ix.Name, "table", ix.Table, "duration", time.Since(start).Round(time.Millisecond))
		_, err = b.pool.Exec(ctx, `UPDATE oms.object_index SET status = 'READY', builder_pid = NULL, finished_at = now() WHERE name = $1`, ix.Name)
		return err
	case yielded:
		slog.InfoContext(ctx, "declared indexes: gave way to a change of the table, will try again", "index", ix.Name, "table", ix.Table)
		_, err = b.pool.Exec(ctx, `UPDATE oms.object_index SET status = 'PENDING', builder_pid = NULL, attempts = attempts - 1,
  next_attempt_at = now() + $2::float8 * interval '1 second' WHERE name = $1`, ix.Name, indexYieldDelay.Seconds())
		return err
	}
	slog.ErrorContext(ctx, "declared indexes: failed, will try again", "index", ix.Name, "table", ix.Table, "err", err)
	if conn.IsClosed() {
		// The lock went with the session, so the rest is up to whoever gets it next.
		return errors.Join(err, b.failed(ctx, ix.Name, err))
	}
	if _, derr := b.online(ctx, conn, ix.Table, objstore.DropIndex(ix.Name)); derr != nil {
		slog.WarnContext(ctx, "declared indexes: cannot remove the incomplete index yet", "index", ix.Name, "err", derr)
	}
	return b.failed(ctx, ix.Name, err)
}

// failed records why work on an index failed. The next attempts follow after 30 seconds, 1 minute and so on up to an hour.
func (b *IndexBuilder) failed(ctx context.Context, name string, cause error) error {
	_, err := b.pool.Exec(ctx, `UPDATE oms.object_index SET status = 'FAILED', error = $2, builder_pid = NULL, finished_at = now(),
  next_attempt_at = now() + least(power(2, least(greatest(attempts, 1), 10) - 1) * 30, 3600) * interval '1 second' WHERE name = $1`, name, indexError(cause))
	return err
}

func indexError(err error) string {
	var pe *pgconn.PgError
	if !errors.As(err, &pe) {
		return err.Error()
	}
	msg := fmt.Sprintf("%s (SQLSTATE %s)", pe.Message, pe.Code)
	if pe.Hint != "" {
		msg += " " + pe.Hint
	}
	return msg
}

func (b *IndexBuilder) remove(ctx context.Context, conn *pgx.Conn, name, table string) error {
	yielded, err := b.online(ctx, conn, table, objstore.DropIndex(name))
	switch {
	case ctx.Err() != nil:
		return ctx.Err()
	case err == nil:
		slog.InfoContext(ctx, "declared indexes: removed", "index", name, "table", table)
		_, err = b.pool.Exec(ctx, `DELETE FROM oms.object_index WHERE name = $1`, name)
		return err
	case yielded:
		_, err = b.pool.Exec(ctx, `UPDATE oms.object_index SET next_attempt_at = now() + $2::float8 * interval '1 second' WHERE name = $1`,
			name, indexYieldDelay.Seconds())
		return err
	}
	slog.ErrorContext(ctx, "declared indexes: cannot remove an unused index, will try again", "index", name, "table", table, "err", err)
	if _, uerr := b.pool.Exec(ctx, `UPDATE oms.object_index SET attempts = attempts + 1 WHERE name = $1`, name); uerr != nil {
		return uerr
	}
	if conn.IsClosed() {
		return errors.Join(err, b.failed(ctx, name, err))
	}
	return b.failed(ctx, name, err)
}

// online runs statements that work on table next to reads and writes. Anything that needs a stronger lock, such as a
// publish that adds a column, would wait for them, and all reads and writes behind it; online gives way to it.
func (b *IndexBuilder) online(ctx context.Context, conn *pgx.Conn, table string, stmts ...string) (yielded bool, err error) {
	pid := int64(conn.PgConn().PID())
	watch, stop := context.WithCancel(ctx)
	gaveWay := make(chan bool, 1)
	go func() {
		ticker := time.NewTicker(indexYieldCheck)
		defer ticker.Stop()
		yielding := false
		for {
			select {
			case <-watch.Done():
				gaveWay <- yielding
				return
			case <-ticker.C:
			}
			var canceled bool
			// Not with watch: whether the build was canceled must be known even when it ends at this moment.
			err := b.pool.QueryRow(ctx, `SELECT coalesce(bool_or(pg_cancel_backend($2::int)), false) WHERE EXISTS (
  SELECT 1 FROM pg_locks w JOIN pg_locks h USING (database, relation)
  WHERE w.relation = to_regclass($1) AND NOT w.granted AND h.granted AND h.pid = $2 AND h.mode = 'ShareUpdateExclusiveLock'
    AND w.mode IN ('ShareLock', 'ShareRowExclusiveLock', 'ExclusiveLock', 'AccessExclusiveLock'))`, table, pid).Scan(&canceled)
			if err == nil && canceled {
				yielding = true // watching goes on: the statement may have ended just before, and the next one begun
			}
		}
	}()
	for _, stmt := range stmts {
		if _, err = conn.Exec(ctx, stmt); err != nil {
			break
		}
	}
	stop()
	var pe *pgconn.PgError
	return <-gaveWay && errors.As(err, &pe) && pe.Code == queryCanceled, err
}
