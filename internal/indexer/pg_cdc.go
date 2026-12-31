package indexer

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/jackc/pglogrepl"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgproto3"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/acme/ontology/internal/objstore"
	"github.com/acme/ontology/internal/spec"
	"github.com/acme/ontology/internal/tenant"
)

// ErrLogicalReplicationDisabled is returned when a datasource requests syncMode: logical_replication
// against a PostgreSQL server whose wal_level is not "logical". The indexer never silently falls
// back to polling.
var ErrLogicalReplicationDisabled = errors.New("postgresql logical replication requires wal_level=logical")

type cdcOp struct {
	delete bool
	pk     string
	row    objstore.SourceRow
}

// syncLogicalReplication performs strict-precheck PostgreSQL WAL logical replication CDC using
// pglogrepl + pgoutput. On first run (or forceFull / interrupted baseline), it ensures the
// publication & replication slot exist, records a consistent baseline LSN, and completes a
// chunked full snapshot before streaming incremental WAL transactions on subsequent rounds.
func (ix *Indexer) syncLogicalReplication(
	ctx context.Context,
	ont *spec.CompiledOntology,
	p *sourcePlan,
	q RowSource,
	source string,
	cur cursor,
	forceFull bool,
	initialSync bool,
) (string, objstore.SyncStats, error) {
	pgSrc, ok := asPostgresSource(q)
	if !ok || pgSrc.Q == nil {
		return "logical_replication", objstore.SyncStats{}, fmt.Errorf("syncMode logical_replication requires a PostgreSQL datasource connection")
	}

	// Strict fail-closed preflight: never silently degrade to polling.
	if err := checkPostgresLogicalWalLevel(ctx, pgSrc.Q); err != nil {
		return "logical_replication", objstore.SyncStats{}, err
	}

	pubName := p.ds.Publication
	if pubName == "" {
		pubName = defaultPGReplicationIdent("onto_pub", ont.APIName+"_"+source)
	}
	slotName := p.ds.ReplicationSlot
	if slotName == "" {
		slotName = defaultPGReplicationIdent("onto_slot", tenant.OrgFrom(ctx)+"_"+ont.APIName+"_"+source)
	}

	if err := ensurePGPublication(ctx, pgSrc.Q, pubName, p.table); err != nil {
		return "logical_replication", objstore.SyncStats{}, fmt.Errorf("ensure publication %q: %w", pubName, err)
	}

	needBaseline := forceFull || cur.lastFull == nil || cur.fullAfterPK != "" || cur.cdcLSN == ""
	if needBaseline {
		replConn, err := openPGReplicationConn(ctx, pgSrc)
		if err != nil {
			return "logical_replication", objstore.SyncStats{}, fmt.Errorf("open replication connection: %w", err)
		}
		consistentLSN, created, err := ensurePGReplicationSlot(ctx, pgSrc.Q, replConn, slotName)
		if err != nil {
			_ = replConn.Close(ctx)
			return "logical_replication", objstore.SyncStats{}, fmt.Errorf("ensure replication slot %q: %w", slotName, err)
		}
		baselineLSN := cur.cdcLSN
		if created && consistentLSN != "" {
			baselineLSN = consistentLSN
		}
		if baselineLSN == "" || forceFull {
			sys, err := pglogrepl.IdentifySystem(ctx, replConn)
			if err != nil {
				_ = replConn.Close(ctx)
				return "logical_replication", objstore.SyncStats{}, fmt.Errorf("identify replication system: %w", err)
			}
			baselineLSN = sys.XLogPos.String()
		}
		_ = replConn.Close(ctx)

		// Persist the baseline slot/LSN before starting chunked fullSync so an interrupted baseline
		// resumes with the same WAL anchor.
		if err := ix.write(ctx, func(tx pgx.Tx) error {
			return saveCDCCursor(ctx, tx, ont.APIName, source, baselineLSN, slotName)
		}); err != nil {
			return "full", objstore.SyncStats{}, err
		}

		stats, err := ix.fullSync(ctx, ont, p, pgSrc, source, cur, objstore.SyncOptions{InitialSync: initialSync}, nil)
		if err != nil {
			return "full", stats, err
		}
		if err := ix.write(ctx, func(tx pgx.Tx) error {
			return saveCDCCursor(ctx, tx, ont.APIName, source, baselineLSN, slotName)
		}); err != nil {
			return "full", stats, err
		}
		return "full", stats, nil
	}

	// Incremental WAL logical replication drain from cur.cdcLSN.
	startLSN, err := pglogrepl.ParseLSN(cur.cdcLSN)
	if err != nil {
		return "logical_replication", objstore.SyncStats{}, fmt.Errorf("invalid persisted cdc_lsn %q: %w", cur.cdcLSN, err)
	}
	replConn, err := openPGReplicationConn(ctx, pgSrc)
	if err != nil {
		return "logical_replication", objstore.SyncStats{}, fmt.Errorf("open replication connection: %w", err)
	}
	defer func() {
		closeCtx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
		defer cancel()
		_ = replConn.Close(closeCtx)
	}()

	if _, _, err := ensurePGReplicationSlot(ctx, pgSrc.Q, replConn, slotName); err != nil {
		return "logical_replication", objstore.SyncStats{}, fmt.Errorf("ensure replication slot %q: %w", slotName, err)
	}
	sys, err := pglogrepl.IdentifySystem(ctx, replConn)
	if err != nil {
		return "logical_replication", objstore.SyncStats{}, fmt.Errorf("identify replication system: %w", err)
	}
	targetLSN := sys.XLogPos

	pluginArgs := []string{
		"proto_version '1'",
		fmt.Sprintf("publication_names '%s'", strings.ReplaceAll(pubName, "'", "''")),
	}
	if err := pglogrepl.StartReplication(ctx, replConn, slotName, startLSN, pglogrepl.StartReplicationOptions{
		Mode:       pglogrepl.LogicalReplication,
		PluginArgs: pluginArgs,
	}); err != nil {
		return "logical_replication", objstore.SyncStats{}, fmt.Errorf("start logical replication on slot %q: %w", slotName, err)
	}

	var total objstore.SyncStats
	opts := objstore.SyncOptions{EmitOutbox: true, InitialSync: false, SourceID: p.sourceID}
	relations := map[uint32]*pglogrepl.RelationMessage{}
	confirmedLSN := startLSN
	persistedLSN := startLSN
	inTx := false
	txCommitTS := time.Now().UTC()
	var txOps []cdcOp
	appliedOps := 0
	limit := ix.cdcBatchLimit()
	idleTimeout := ix.cdcIdleTimeout()

	for {
		if ctx.Err() != nil {
			return "logical_replication", total, ctx.Err()
		}
		waitTimeout := idleTimeout
		if inTx && waitTimeout < 5*time.Second {
			waitTimeout = 5 * time.Second
		}
		recvCtx, cancel := context.WithTimeout(ctx, waitTimeout)
		rawMsg, err := replConn.ReceiveMessage(recvCtx)
		cancel()
		if err != nil {
			if pgconn.Timeout(err) || errors.Is(err, context.DeadlineExceeded) {
				if !inTx {
					break // caught up cleanly
				}
				if ctx.Err() != nil {
					return "logical_replication", total, ctx.Err()
				}
				return "logical_replication", total, fmt.Errorf("logical replication stalled mid-transaction: %w", err)
			}
			return "logical_replication", total, fmt.Errorf("receive WAL message: %w", err)
		}
		if errMsg, ok := rawMsg.(*pgproto3.ErrorResponse); ok {
			return "logical_replication", total, fmt.Errorf("postgres replication error (%s): %s", errMsg.Code, errMsg.Message)
		}
		cd, ok := rawMsg.(*pgproto3.CopyData)
		if !ok || len(cd.Data) == 0 {
			continue
		}
		switch cd.Data[0] {
		case pglogrepl.PrimaryKeepaliveMessageByteID:
			pkm, err := pglogrepl.ParsePrimaryKeepaliveMessage(cd.Data[1:])
			if err != nil {
				return "logical_replication", total, fmt.Errorf("parse keepalive: %w", err)
			}
			if !inTx && len(txOps) == 0 && pkm.ServerWALEnd > confirmedLSN {
				confirmedLSN = pkm.ServerWALEnd
			}
			if pkm.ReplyRequested {
				if err := sendStandbyAck(ctx, replConn, confirmedLSN); err != nil {
					return "logical_replication", total, fmt.Errorf("send standby status update: %w", err)
				}
			}
			if !inTx && len(txOps) == 0 && pkm.ServerWALEnd >= targetLSN {
				goto done
			}
		case pglogrepl.XLogDataByteID:
			xld, err := pglogrepl.ParseXLogData(cd.Data[1:])
			if err != nil {
				return "logical_replication", total, fmt.Errorf("parse xlog data: %w", err)
			}
			msg, err := pglogrepl.Parse(xld.WALData)
			if err != nil {
				return "logical_replication", total, fmt.Errorf("parse pgoutput message: %w", err)
			}
			switch m := msg.(type) {
			case *pglogrepl.BeginMessage:
				inTx = true
				txOps = txOps[:0]
				if !m.CommitTime.IsZero() {
					txCommitTS = m.CommitTime.UTC()
				} else {
					txCommitTS = time.Now().UTC()
				}
			case *pglogrepl.RelationMessage:
				relations[m.RelationID] = m
			case *pglogrepl.InsertMessage:
				rel := relations[m.RelationID]
				if rel == nil || !pgRelationMatchesTable(rel, p.table) {
					continue
				}
				row, err := decodePGOutputRow(rel, p, m.Tuple, txCommitTS)
				if err != nil {
					return "logical_replication", total, fmt.Errorf("decode WAL insert on %s: %w", p.table, err)
				}
				txOps = append(txOps, cdcOp{row: row})
			case *pglogrepl.UpdateMessage:
				rel := relations[m.RelationID]
				if rel == nil || !pgRelationMatchesTable(rel, p.table) {
					continue
				}
				row, err := decodePGOutputRow(rel, p, m.NewTuple, txCommitTS)
				if err != nil {
					return "logical_replication", total, fmt.Errorf("decode WAL update on %s: %w", p.table, err)
				}
				if m.OldTuple != nil {
					if oldPK, err := decodePGOutputPK(rel, p, m.OldTuple); err == nil && oldPK != "" && oldPK != row.PK {
						txOps = append(txOps, cdcOp{delete: true, pk: oldPK})
					}
				}
				txOps = append(txOps, cdcOp{row: row})
			case *pglogrepl.DeleteMessage:
				rel := relations[m.RelationID]
				if rel == nil || !pgRelationMatchesTable(rel, p.table) {
					continue
				}
				pk, err := decodePGOutputPK(rel, p, m.OldTuple)
				if err != nil {
					return "logical_replication", total, fmt.Errorf("decode WAL delete on %s: %w", p.table, err)
				}
				if pk != "" {
					txOps = append(txOps, cdcOp{delete: true, pk: pk})
				}
			case *pglogrepl.CommitMessage:
				commitLSN := m.TransactionEndLSN
				if commitLSN == 0 {
					commitLSN = xld.WALStart + pglogrepl.LSN(len(xld.WALData))
				}
				var txStats objstore.SyncStats
				if len(txOps) > 0 || commitLSN > persistedLSN {
					err = ix.write(ctx, func(tx pgx.Tx) error {
						st, err := ix.applyCDCOps(ctx, tx, ont, p, txOps, opts)
						if err != nil {
							return err
						}
						txStats = st
						return saveCDCCursor(ctx, tx, ont.APIName, source, commitLSN.String(), slotName)
					})
					if err != nil {
						return "logical_replication", total, err
					}
					total.Add(txStats)
					persistedLSN = commitLSN
				}
				confirmedLSN = commitLSN
				appliedOps += len(txOps)
				txOps = txOps[:0]
				inTx = false
				if err := sendStandbyAck(ctx, replConn, confirmedLSN); err != nil {
					return "logical_replication", total, fmt.Errorf("send standby status update: %w", err)
				}
				if appliedOps >= limit {
					goto done
				}
			}
		}
	}

done:
	if confirmedLSN > persistedLSN {
		if err := ix.write(ctx, func(tx pgx.Tx) error {
			return saveCDCCursor(ctx, tx, ont.APIName, source, confirmedLSN.String(), slotName)
		}); err != nil {
			return "logical_replication", total, err
		}
		_ = sendStandbyAck(ctx, replConn, confirmedLSN)
	}
	return "logical_replication", total, nil
}

func (ix *Indexer) applyCDCOps(ctx context.Context, tx pgx.Tx, ont *spec.CompiledOntology, p *sourcePlan, ops []cdcOp, opts objstore.SyncOptions) (objstore.SyncStats, error) {
	var total objstore.SyncStats
	var pendingUpserts []objstore.SourceRow
	var pendingDeletes []string

	flushUpserts := func() error {
		if len(pendingUpserts) == 0 {
			return nil
		}
		st, err := ix.Store.UpsertFromSourceWith(ctx, tx, ont, p.ot.APIName, pendingUpserts, opts)
		if err != nil {
			return err
		}
		total.Add(st)
		pendingUpserts = pendingUpserts[:0]
		return nil
	}
	flushDeletes := func() error {
		if len(pendingDeletes) == 0 {
			return nil
		}
		n, err := ix.Store.DeleteFromSourceWith(ctx, tx, ont, p.ot.APIName, pendingDeletes, opts)
		if err != nil {
			return err
		}
		total.Deleted += n
		pendingDeletes = pendingDeletes[:0]
		return nil
	}

	for _, op := range ops {
		if op.delete {
			if err := flushUpserts(); err != nil {
				return total, err
			}
			pendingDeletes = append(pendingDeletes, op.pk)
		} else {
			if err := flushDeletes(); err != nil {
				return total, err
			}
			pendingUpserts = append(pendingUpserts, op.row)
		}
	}
	if err := flushUpserts(); err != nil {
		return total, err
	}
	if err := flushDeletes(); err != nil {
		return total, err
	}
	return total, nil
}

func checkPostgresLogicalWalLevel(ctx context.Context, q Querier) error {
	rows, err := q.Query(ctx, `SHOW wal_level`)
	if err != nil {
		return fmt.Errorf("check source wal_level: %w", err)
	}
	defer rows.Close()
	if !rows.Next() {
		if err := rows.Err(); err != nil {
			return fmt.Errorf("check source wal_level: %w", err)
		}
		return fmt.Errorf("%w: empty SHOW wal_level response", ErrLogicalReplicationDisabled)
	}
	var walLevel string
	if err := rows.Scan(&walLevel); err != nil {
		return fmt.Errorf("scan source wal_level: %w", err)
	}
	if strings.ToLower(strings.TrimSpace(walLevel)) != "logical" {
		return fmt.Errorf("%w: source database wal_level is %q (requires 'logical')", ErrLogicalReplicationDisabled, walLevel)
	}
	return nil
}

func openPGReplicationConn(ctx context.Context, src PostgresSource) (*pgconn.PgConn, error) {
	var cfg *pgconn.Config
	var err error
	switch {
	case strings.TrimSpace(src.DSN) != "":
		cfg, err = pgconn.ParseConfig(src.DSN)
		if err != nil {
			return nil, err
		}
		if src.Dial != nil {
			cfg.DialFunc = src.Dial
		}
	case src.Q != nil:
		pool, ok := src.Q.(*pgxpool.Pool)
		if !ok || pool == nil {
			return nil, fmt.Errorf("postgres source has no DSN configured for replication")
		}
		cfg = pool.Config().ConnConfig.Config.Copy()
	default:
		return nil, fmt.Errorf("postgres source has no DSN configured for replication")
	}
	params := make(map[string]string, len(cfg.RuntimeParams)+1)
	for k, v := range cfg.RuntimeParams {
		params[k] = v
	}
	params["replication"] = "database"
	cfg.RuntimeParams = params
	return pgconn.ConnectConfig(ctx, cfg)
}

func ensurePGPublication(ctx context.Context, q Querier, pubName, table string) error {
	schema, tbl := splitTableName(table)
	rows, err := q.Query(ctx, `SELECT puballtables FROM pg_publication WHERE pubname = $1`, pubName)
	if err != nil {
		return err
	}
	exists := false
	allTables := false
	if rows.Next() {
		exists = true
		if err := rows.Scan(&allTables); err != nil {
			rows.Close()
			return err
		}
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return err
	}
	if !exists {
		_, err = q.Exec(ctx, fmt.Sprintf(`CREATE PUBLICATION %s FOR TABLE %s`, ident(pubName), tableIdent(table)))
		return err
	}
	if allTables {
		return nil
	}
	tRows, err := q.Query(ctx, `SELECT 1 FROM pg_publication_tables WHERE pubname = $1 AND schemaname = $2 AND tablename = $3`, pubName, schema, tbl)
	if err != nil {
		return err
	}
	inPub := tRows.Next()
	tRows.Close()
	if err := tRows.Err(); err != nil {
		return err
	}
	if !inPub {
		_, err = q.Exec(ctx, fmt.Sprintf(`ALTER PUBLICATION %s ADD TABLE %s`, ident(pubName), tableIdent(table)))
		return err
	}
	return nil
}

func ensurePGReplicationSlot(ctx context.Context, q Querier, replConn *pgconn.PgConn, slotName string) (string, bool, error) {
	rows, err := q.Query(ctx, `SELECT COALESCE(confirmed_flush_lsn::text, restart_lsn::text, '') FROM pg_replication_slots WHERE slot_name = $1`, slotName)
	if err != nil {
		return "", false, err
	}
	exists := false
	var existingLSN string
	if rows.Next() {
		exists = true
		_ = rows.Scan(&existingLSN)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return "", false, err
	}
	if exists {
		return existingLSN, false, nil
	}
	res, err := pglogrepl.CreateReplicationSlot(ctx, replConn, slotName, "pgoutput", pglogrepl.CreateReplicationSlotOptions{
		Mode:           pglogrepl.LogicalReplication,
		SnapshotAction: "NOEXPORT_SNAPSHOT",
	})
	if err != nil {
		var pgErr *pgconn.PgError
		if errors.As(err, &pgErr) && pgErr.Code == "42710" { // duplicate_object race
			return "", false, nil
		}
		return "", false, err
	}
	return res.ConsistentPoint, true, nil
}

func sendStandbyAck(ctx context.Context, replConn *pgconn.PgConn, lsn pglogrepl.LSN) error {
	return pglogrepl.SendStandbyStatusUpdate(ctx, replConn, pglogrepl.StandbyStatusUpdate{
		WALWritePosition: lsn,
		WALFlushPosition: lsn,
		WALApplyPosition: lsn,
		ClientTime:       time.Now(),
	})
}

func decodePGOutputRow(rel *pglogrepl.RelationMessage, p *sourcePlan, tuple *pglogrepl.TupleData, commitTS time.Time) (objstore.SourceRow, error) {
	if rel == nil || tuple == nil {
		return objstore.SourceRow{}, fmt.Errorf("missing relation or tuple data")
	}
	cols := make(map[string]any, len(rel.Columns))
	for i, col := range rel.Columns {
		if i >= len(tuple.Columns) {
			break
		}
		tc := tuple.Columns[i]
		switch tc.DataType {
		case pglogrepl.TupleDataTypeNull:
			cols[col.Name] = nil
		case pglogrepl.TupleDataTypeToast:
			// Unchanged TOASTed column: omit so rowFromColumns leaves existing value untouched.
			continue
		case pglogrepl.TupleDataTypeText:
			cols[col.Name] = string(tc.Data)
		default:
			cols[col.Name] = string(tc.Data)
		}
	}
	if commitTS.IsZero() {
		commitTS = time.Now().UTC()
	}
	return rowFromColumns(p, cols, commitTS)
}

func decodePGOutputPK(rel *pglogrepl.RelationMessage, p *sourcePlan, tuple *pglogrepl.TupleData) (string, error) {
	if rel == nil || tuple == nil {
		return "", fmt.Errorf("missing relation or tuple data")
	}
	var pkBase spec.BaseType
	for _, c := range p.columns {
		if c.col == p.pkCol {
			pkBase = c.base
			break
		}
	}
	if pkBase == "" {
		pkBase = spec.TString
	}
	for i, col := range rel.Columns {
		if col.Name != p.pkCol || i >= len(tuple.Columns) {
			continue
		}
		tc := tuple.Columns[i]
		if tc.DataType == pglogrepl.TupleDataTypeNull {
			return "", nil
		}
		nv, err := normalize(pkBase, string(tc.Data))
		if err != nil {
			return "", fmt.Errorf("primary key column %s: %w", p.pkCol, err)
		}
		if nv == nil {
			return "", nil
		}
		return fmt.Sprint(nv), nil
	}
	return "", fmt.Errorf("WAL tuple has no primary key column %s", p.pkCol)
}

func pgRelationMatchesTable(rel *pglogrepl.RelationMessage, table string) bool {
	if rel == nil {
		return false
	}
	relName := rel.RelationName
	if rel.Namespace != "" {
		relName = rel.Namespace + "." + rel.RelationName
	}
	return sameTable(relName, table)
}

func splitTableName(name string) (schema, table string) {
	if s, t, ok := strings.Cut(strings.TrimSpace(name), "."); ok {
		return s, t
	}
	return "public", strings.TrimSpace(name)
}

func defaultPGReplicationIdent(prefix, raw string) string {
	var b strings.Builder
	b.WriteString(prefix)
	b.WriteByte('_')
	for _, r := range strings.ToLower(raw) {
		switch {
		case r >= 'a' && r <= 'z', r >= '0' && r <= '9':
			b.WriteRune(r)
		default:
			b.WriteByte('_')
		}
	}
	out := b.String()
	if len(out) <= 63 {
		return out
	}
	sum := sha256.Sum256([]byte(prefix + ":" + raw))
	suffix := "_" + hex.EncodeToString(sum[:4])
	return out[:63-len(suffix)] + suffix
}
