package indexer

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"sort"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/acme/ontology/internal/lease"
	"github.com/acme/ontology/internal/objstore"
	"github.com/acme/ontology/internal/pipeline"
	"github.com/acme/ontology/internal/platform/metrics"
	"github.com/acme/ontology/internal/spec"
	"github.com/acme/ontology/internal/tenant"
)

// Defaults.
const (
	DefaultBatchSize      = 1000
	DefaultFullBatchSize  = 5000
	DefaultCDCBatchLimit  = 1000
	DefaultCDCIdleTimeout = 500 * time.Millisecond
	DefaultFullInterval   = time.Hour
	// MaxDeleteFraction guards against wiping a type when a source query returns nothing by
	// mistake: a full sync that would delete more than this fraction is refused (see Force).
	MaxDeleteFraction = 0.5
)

// ErrDeleteGuard means a full sync was refused because it would delete too many objects.
var ErrDeleteGuard = errors.New("full sync would delete too many objects")

// Indexer syncs datasource rows into object tables.
type Indexer struct {
	DB         *pgxpool.Pool           // ontology database (object tables + indexer.sync_state)
	Store      *objstore.Store         // object table writer
	Sources    map[string]Querier      // connector name -> PostgreSQL source database (legacy / PG shorthand)
	RowSources map[string]RowSource    // connector name -> dialect-neutral RowSource (postgres, mysql, s3_parquet)
	Kafka      map[string]*KafkaSource // connector name -> pure-Go Kafka / Redpanda Debezium CDC consumer
	// Connections, when set, opens the sources anew for each round and takes the place of the three maps above.
	Connections *Connections
	// FullInterval is how often a type with a timestampColumn also gets a full snapshot
	// (to catch hard deletes). Types without a timestampColumn always sync fully.
	FullInterval  time.Duration
	BatchSize     int
	FullBatchSize int
	// WriteConcurrency is how many transactions write a batch at the same time (DefaultWriteConcurrency when not
	// set), and MaxWriteConcurrency how many while a backlog lasts (twice as many when not set, but a single one stays
	// single). With one, a batch commits together with the position in the source.
	WriteConcurrency    int
	MaxWriteConcurrency int
	CDCBatchLimit       int
	CDCIdleTimeout      time.Duration
	// Force disables the mass-delete guard for the next full syncs.
	Force bool
	// Search, when set, keeps OpenSearch in sync (Spec 4.2) after each datasource sync round.
	// It is independent of the sync above: it reads obj.*'s own cursor, not the datasource's, so
	// it also picks up changes made through the Action Service (writes, soft deletes) that never
	// touch a source table.
	Search SearchSyncer

	guest bool // the ontology belongs to another organization, see supplies
}

// SearchSyncer is the subset of *search.Sink the indexer calls (kept as an interface here so this
// package does not import internal/search just to know the Sink type, and so tests can fake it).
type SearchSyncer interface {
	SyncAll(ctx context.Context, ont *spec.CompiledOntology) []SearchSyncResult
}

// SearchSyncResult mirrors search.SyncResult's shape without an import of that package.
type SearchSyncResult struct {
	ObjectType string
	Indexed    int
	Deleted    int
	Error      string
}

// Result reports one source's sync.
type Result struct {
	Source string             `json:"source"`
	Mode   string             `json:"mode"` // incremental | full
	Stats  objstore.SyncStats `json:"stats"`
	Error  string             `json:"error,omitempty"`
	// Skipped says why a type was left out. That is not an error: its connector has no address.
	Skipped string `json:"skipped,omitempty"`
	// Organization is empty for the default one.
	Organization string `json:"organization,omitempty"`
	Ontology     string `json:"ontology,omitempty"`
}

type cursor struct {
	ts            *time.Time
	pk            string
	lastFull      *time.Time
	fullEpoch     int64
	fullAfterPK   string
	fullStartedAt *time.Time
	fullSeen      int64
	fullMaxTS     *time.Time
	fullMaxPK     string
	cdcLSN        string
	cdcSlot       string
}

func (ix *Indexer) batch() int {
	if ix.BatchSize <= 0 {
		return DefaultBatchSize
	}
	return ix.BatchSize
}

func (ix *Indexer) fullBatch() int {
	if ix.FullBatchSize > 0 {
		return ix.FullBatchSize
	}
	return DefaultFullBatchSize
}

func (ix *Indexer) cdcBatchLimit() int {
	if ix.CDCBatchLimit > 0 {
		return ix.CDCBatchLimit
	}
	return DefaultCDCBatchLimit
}

func (ix *Indexer) cdcIdleTimeout() time.Duration {
	if ix.CDCIdleTimeout > 0 {
		return ix.CDCIdleTimeout
	}
	return DefaultCDCIdleTimeout
}

// write runs fn in a transaction, unless another replica has taken over since the source was read.
func (ix *Indexer) write(ctx context.Context, fn func(pgx.Tx) error) error {
	return lease.InTx(ctx, ix.DB, fn)
}

func (ix *Indexer) loadCursor(ctx context.Context, ont, source string) (cursor, error) {
	var c cursor
	var pk, afterPK, fullMaxPK, cdcLSN, cdcSlot *string
	err := ix.DB.QueryRow(ctx, `
SELECT cursor_ts, cursor_pk, last_full_sync,
       full_sync_epoch, full_sync_after_pk, full_sync_started_at,
       full_sync_seen, full_sync_max_ts, full_sync_max_pk,
       cdc_lsn, cdc_slot
FROM indexer.sync_state
WHERE org_id = $1 AND ontology = $2 AND source = $3`, tenant.OrgFrom(ctx), ont, source).Scan(
		&c.ts, &pk, &c.lastFull,
		&c.fullEpoch, &afterPK, &c.fullStartedAt,
		&c.fullSeen, &c.fullMaxTS, &fullMaxPK,
		&cdcLSN, &cdcSlot,
	)
	if errors.Is(err, pgx.ErrNoRows) {
		return cursor{}, nil
	}
	if pk != nil {
		c.pk = *pk
	}
	if afterPK != nil {
		c.fullAfterPK = *afterPK
	}
	if fullMaxPK != nil {
		c.fullMaxPK = *fullMaxPK
	}
	if cdcLSN != nil {
		c.cdcLSN = *cdcLSN
	}
	if cdcSlot != nil {
		c.cdcSlot = *cdcSlot
	}
	return c, err
}

func saveCursor(ctx context.Context, tx pgx.Tx, ont, source string, c cursor, full bool) error {
	_, err := tx.Exec(ctx, `
INSERT INTO indexer.sync_state (org_id, ontology, source, cursor_ts, cursor_pk, last_full_sync, last_run_at, last_error)
VALUES ($1, $2, $3, $4, $5, CASE WHEN $6 THEN now() END, now(), NULL)
ON CONFLICT (org_id, ontology, source) DO UPDATE SET cursor_ts = EXCLUDED.cursor_ts, cursor_pk = EXCLUDED.cursor_pk,
  last_full_sync = COALESCE(EXCLUDED.last_full_sync, indexer.sync_state.last_full_sync),
  last_run_at = now(), last_error = NULL`, tenant.OrgFrom(ctx), ont, source, c.ts, c.pk, full)
	return err
}

func saveFullChunkCheckpoint(ctx context.Context, tx pgx.Tx, ont, source string, epoch int64, afterPK string, seen int64, maxTS *time.Time, maxPK string) error {
	var maxPKPtr *string
	if maxPK != "" {
		maxPKPtr = &maxPK
	}
	_, err := tx.Exec(ctx, `
INSERT INTO indexer.sync_state (
  org_id, ontology, source,
  full_sync_epoch, full_sync_after_pk, full_sync_started_at,
  full_sync_seen, full_sync_max_ts, full_sync_max_pk,
  last_run_at, last_error
) VALUES ($1, $2, $3, $4, $5, now(), $6, $7, $8, now(), NULL)
ON CONFLICT (org_id, ontology, source) DO UPDATE SET
  full_sync_epoch = EXCLUDED.full_sync_epoch,
  full_sync_after_pk = EXCLUDED.full_sync_after_pk,
  full_sync_started_at = CASE
    WHEN indexer.sync_state.full_sync_epoch = EXCLUDED.full_sync_epoch
     AND indexer.sync_state.full_sync_started_at IS NOT NULL
    THEN indexer.sync_state.full_sync_started_at
    ELSE now()
  END,
  full_sync_seen = EXCLUDED.full_sync_seen,
  full_sync_max_ts = EXCLUDED.full_sync_max_ts,
  full_sync_max_pk = EXCLUDED.full_sync_max_pk,
  last_run_at = now(),
  last_error = NULL`, tenant.OrgFrom(ctx), ont, source, epoch, afterPK, seen, maxTS, maxPKPtr)
	return err
}

func saveFullSyncComplete(ctx context.Context, tx pgx.Tx, ont, source string, epoch int64, c cursor) error {
	_, err := tx.Exec(ctx, `
INSERT INTO indexer.sync_state (
  org_id, ontology, source, cursor_ts, cursor_pk, last_full_sync,
  full_sync_epoch, full_sync_after_pk, full_sync_started_at,
  full_sync_seen, full_sync_max_ts, full_sync_max_pk,
  last_run_at, last_error
) VALUES ($1, $2, $3, $4, $5, now(), $6, NULL, NULL, 0, NULL, NULL, now(), NULL)
ON CONFLICT (org_id, ontology, source) DO UPDATE SET
  cursor_ts = EXCLUDED.cursor_ts,
  cursor_pk = EXCLUDED.cursor_pk,
  last_full_sync = now(),
  full_sync_epoch = EXCLUDED.full_sync_epoch,
  full_sync_after_pk = NULL,
  full_sync_started_at = NULL,
  full_sync_seen = 0,
  full_sync_max_ts = NULL,
  full_sync_max_pk = NULL,
  last_run_at = now(),
  last_error = NULL`, tenant.OrgFrom(ctx), ont, source, c.ts, c.pk, epoch)
	return err
}

func (ix *Indexer) abortFullSyncCheckpoint(ctx context.Context, ont, source string, epoch int64) {
	if ctx.Err() != nil {
		return
	}
	orgID := tenant.OrgFrom(ctx)
	_ = ix.write(ctx, func(tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, `
UPDATE indexer.sync_state
SET full_sync_after_pk = NULL, full_sync_started_at = NULL, full_sync_seen = 0, full_sync_max_ts = NULL, full_sync_max_pk = NULL
WHERE org_id = $1 AND ontology = $2 AND source = $3`, orgID, ont, source); err != nil {
			return err
		}
		_, err := tx.Exec(ctx, `DELETE FROM indexer.sync_epoch_pk WHERE org_id = $1 AND ontology = $2 AND source = $3 AND epoch <= $4`,
			orgID, ont, source, epoch)
		return err
	})
}

func saveCDCCursor(ctx context.Context, tx pgx.Tx, ont, source, lsn, slot string) error {
	_, err := tx.Exec(ctx, `
INSERT INTO indexer.sync_state (org_id, ontology, source, cdc_lsn, cdc_slot, last_run_at, last_error)
VALUES ($1, $2, $3, $4, $5, now(), NULL)
ON CONFLICT (org_id, ontology, source) DO UPDATE SET
  cdc_lsn = EXCLUDED.cdc_lsn,
  cdc_slot = EXCLUDED.cdc_slot,
  last_run_at = now(),
  last_error = NULL`, tenant.OrgFrom(ctx), ont, source, lsn, slot)
	return err
}

// noteState shows on a source that it is not synchronized. It leaves the time of the last run alone.
func (ix *Indexer) noteState(ctx context.Context, ont, source, note string) {
	if _, err := ix.DB.Exec(ctx, `
INSERT INTO indexer.sync_state (org_id, ontology, source, last_error) VALUES ($1, $2, $3, $4)
ON CONFLICT (org_id, ontology, source) DO UPDATE SET last_error = EXCLUDED.last_error`,
		tenant.OrgFrom(ctx), ont, source, note); err != nil {
		slog.WarnContext(ctx, "indexer: cannot record state", "source", source, "err", err)
	}
}

func (ix *Indexer) recordRun(ctx context.Context, ont, source string, stats objstore.SyncStats, runErr error) {
	if ctx.Err() != nil {
		return // the run was cut short; what it did not finish is not a failure of the source
	}
	statsJSON, _ := json.Marshal(stats)
	var msg *string
	if runErr != nil {
		s := runErr.Error()
		msg = &s
	}
	if _, err := ix.DB.Exec(ctx, `
INSERT INTO indexer.sync_state (org_id, ontology, source, last_run_at, last_error, stats) VALUES ($1, $2, $3, now(), $4, $5)
ON CONFLICT (org_id, ontology, source) DO UPDATE SET last_run_at = now(), last_error = EXCLUDED.last_error, stats = EXCLUDED.stats`,
		tenant.OrgFrom(ctx), ont, source, msg, statsJSON); err != nil {
		slog.WarnContext(ctx, "indexer: cannot record run", "source", source, "err", err)
	}
}

func (ix *Indexer) rowSource(connector string) (RowSource, error) {
	if ix.Connections != nil && ix.Connections.failed[connector] != nil {
		return nil, ix.Connections.failed[connector]
	}
	if rs, ok := ix.RowSources[connector]; ok && rs != nil {
		return rs, nil
	}
	if q, ok := ix.Sources[connector]; ok && q != nil {
		return &PostgresSource{Q: q}, nil
	}
	return nil, fmt.Errorf("connector %q has no source connection configured", connector)
}

// SyncObjectType syncs one object type (its single or first datasource). For multi-datasource object types,
// SyncAll invokes SyncObjectDatasource for each declared datasource independently.
func (ix *Indexer) SyncObjectType(ctx context.Context, ont *spec.CompiledOntology, typ string, forceFull bool) (Result, error) {
	return ix.SyncObjectDatasource(ctx, ont, typ, 0, forceFull)
}

// SyncObjectDatasource syncs one datasource binding (sourceIdx) of an object type with its own independent cursor.
func (ix *Indexer) SyncObjectDatasource(ctx context.Context, ont *spec.CompiledOntology, typ string, sourceIdx int, forceFull bool) (res Result, err error) {
	ot := ont.ObjectTypes[typ]
	dss := ot.EffectiveDatasources()
	if ot == nil || sourceIdx < 0 || sourceIdx >= len(dss) {
		return Result{Source: "object:" + typ}, fmt.Errorf("object type %q has no datasource at index %d", typ, sourceIdx)
	}
	ds := dss[sourceIdx]
	source := "object:" + typ
	if ot.IsMultiDatasource() {
		source = "object:" + typ + ":" + ds.EffectiveID(sourceIdx)
	}
	res = Result{Source: source}
	start := time.Now()
	defer func() { observeSync(ctx, ont, res, err, time.Since(start)) }()
	plan, err := planForDatasource(ot, ds, sourceIdx)
	if err != nil {
		return res, err
	}
	q, err := ix.rowSource(ds.Connector)
	if err != nil {
		ix.recordRun(ctx, ont.APIName, source, res.Stats, err)
		return res, err
	}
	cur, err := ix.loadCursor(ctx, ont.APIName, source)
	if err != nil {
		return res, err
	}
	interval := ix.FullInterval
	if interval <= 0 {
		interval = DefaultFullInterval
	}
	initialSync := cur.lastFull == nil && cur.ts == nil
	useCDC := ds.SyncMode.Effective() == spec.DatasourceSyncModeLogicalReplication
	useIncrementalFiles := ds.SyncMode.Effective() == spec.DatasourceSyncModeIncrementalFiles
	full := forceFull || cur.fullAfterPK != "" || plan.tsCol == "" || cur.lastFull == nil || time.Since(*cur.lastFull) > interval
	if useIncrementalFiles && !forceFull {
		full = cur.lastFull != nil && time.Since(*cur.lastFull) > interval
	}

	// Inspect source schema drift (zero rows read) before pulling rows across all supported tabular connectors
	// (postgres, mysql, mssql, clickhouse, s3_parquet).
	var drift SchemaDriftReport
	if _, supportsDrift := q.(ColumnInspector); supportsDrift {
		connKind := ont.Connectors[ds.Connector].Kind
		if rep, derr := InspectDatasourceSchemaDrift(ctx, connKind, q, ot, ds, sourceIdx); derr == nil {
			drift = rep
			if rep.Detected && rep.Policy == "BLOCK" && len(rep.MissingColumns) > 0 {
				blockErr := fmt.Errorf("%w: %s missing source columns %v", ErrSchemaDrift, typ, rep.MissingColumns)
				res.Error = blockErr.Error()
				ix.recordRun(ctx, ont.APIName, source, res.Stats, blockErr)
				ix.recordPipelineRunBestEffort(ctx, SyncRunRecord{
					Ontology:     ont.APIName,
					ObjectType:   typ,
					Connector:    ds.Connector,
					Mode:         syncModeLabel(full, plan.transformSQL != "", useCDC),
					Status:       "DRIFT_DETECTED",
					SchemaDrift:  rep,
					ErrorMessage: blockErr.Error(),
					StartedAt:    start,
				})
				return res, blockErr
			}
		}
	}
	if err := ix.leaveToPipelines(ctx, ont, q, plan); err != nil {
		ix.recordRun(ctx, ont.APIName, source, res.Stats, err)
		return res, err
	}
	switch {
	case useCDC:
		res.Mode, res.Stats, err = ix.syncLogicalReplication(ctx, ont, plan, q, source, cur, forceFull, initialSync)
		if err == nil {
			metrics.SetIndexerLag(metricsSource(ctx, ont, source), 0)
		}
	case useIncrementalFiles && !full:
		if incSrc, ok := q.(IncrementalFileSource); ok {
			res.Mode = "incremental_files"
			res.Stats, err = ix.syncIncrementalFiles(ctx, ont, plan, incSrc, ds.Connector, source, initialSync)
			if err == nil {
				metrics.SetIndexerLag(metricsSource(ctx, ont, source), 0)
			}
			break
		}
		res.Mode = "full"
		res.Stats, err = ix.fullSync(ctx, ont, plan, q, source, cur, initialSync)
		if err == nil {
			metrics.SetIndexerLag(metricsSource(ctx, ont, source), 0)
		}
	case full:
		res.Mode = "full"
		res.Stats, err = ix.fullSync(ctx, ont, plan, q, source, cur, initialSync)
		if err == nil {
			if useIncrementalFiles {
				if incSrc, ok := q.(IncrementalFileSource); ok {
					// Refresh incremental file manifest after periodic or forced full reconcile.
					if _, entries, _, merr := incSrc.ReadIncrementalFiles(ctx, plan, map[string]SyncedFileEntry{}); merr == nil && len(entries) > 0 {
						_ = NewFileSyncManifestStore(ix.DB).UpsertSyncedFiles(ctx, ont.APIName, typ, ds.Connector, entries)
					}
				}
			}
			metrics.SetIndexerLag(metricsSource(ctx, ont, source), 0)
		}
	default:
		res.Mode = "incremental"
		res.Stats, err = ix.incremental(ctx, ont, plan, q, source, cur, initialSync)
	}
	ix.recordRun(ctx, ont.APIName, source, res.Stats, err)
	status := "SUCCEEDED"
	errMsg := ""
	if err != nil {
		status = "FAILED"
		errMsg = err.Error()
		res.Error = errMsg
	} else if drift.Detected {
		status = "DRIFT_DETECTED"
	}
	ix.recordPipelineRunBestEffort(ctx, SyncRunRecord{
		Ontology:     ont.APIName,
		ObjectType:   typ,
		Connector:    ds.Connector,
		Mode:         syncModeLabel(res.Mode == "full", plan.transformSQL != "", res.Mode == "logical_replication"),
		Status:       status,
		RowsSynced:   int64(res.Stats.Inserted + res.Stats.Updated),
		RowsDeleted:  int64(res.Stats.Deleted),
		SchemaDrift:  drift,
		ErrorMessage: errMsg,
		StartedAt:    start,
	})
	return res, err
}

// leaveToPipelines takes the columns out of the plan that the source does not have and a pipeline supplies. A column
// that nobody supplies stays in it, so that reading the source fails.
func (ix *Indexer) leaveToPipelines(ctx context.Context, ont *spec.CompiledOntology, q RowSource, p *sourcePlan) error {
	source, ok := q.(interface {
		Columns(context.Context, *sourcePlan) ([]string, error)
	})
	if !ok { // Parquet files and change events tell row by row what they supply
		return nil
	}
	defs, err := pipeline.NewPGStore(ix.DB).ListDefinitions(ctx, ont.APIName)
	if err != nil {
		return fmt.Errorf("list the pipelines of %s: %w", ont.APIName, err)
	}
	supplied := pipeline.SuppliedProperties(defs, p.ot)
	if len(supplied) == 0 {
		return nil
	}
	names, err := source.Columns(ctx, p)
	if err != nil {
		return err
	}
	p.columns = slices.DeleteFunc(p.columns, func(c column) bool {
		return c.prop != p.ot.PrimaryKey && supplied[c.prop] &&
			!slices.ContainsFunc(names, func(name string) bool { return strings.EqualFold(name, c.col) })
	})
	return nil
}

func syncModeLabel(full, hasTransform, isCDC bool) string {
	if isCDC {
		return "LOGICAL_REPLICATION"
	}
	if hasTransform {
		return "TRANSFORM"
	}
	if full {
		return "FULL"
	}
	return "INCREMENTAL"
}

func (ix *Indexer) syncIncrementalFiles(
	ctx context.Context,
	ont *spec.CompiledOntology,
	p *sourcePlan,
	incSrc IncrementalFileSource,
	connectorName, source string,
	initialSync bool,
) (objstore.SyncStats, error) {
	manifestStore := NewFileSyncManifestStore(ix.DB)
	manifest, err := manifestStore.ListManifest(ctx, ont.APIName, p.ot.APIName, connectorName)
	if err != nil {
		return objstore.SyncStats{}, fmt.Errorf("load file sync manifest: %w", err)
	}
	rows, syncedFiles, _, err := incSrc.ReadIncrementalFiles(ctx, p, manifest)
	if err != nil {
		return objstore.SyncStats{}, err
	}
	var total objstore.SyncStats
	opts := objstore.SyncOptions{EmitOutbox: true, InitialSync: initialSync, SourceID: p.sourceID}
	batchSize := ix.batch()
	for i := 0; i < len(rows); i += batchSize {
		end := i + batchSize
		if end > len(rows) {
			end = len(rows)
		}
		chunk := rows[i:end]
		st, serr := ix.writeBatch(ctx, ont, p.ot.APIName, chunk, opts, ix.writers(len(chunk), i/batchSize), nil)
		total.Add(st)
		if serr != nil {
			return total, serr
		}
	}
	if len(syncedFiles) > 0 {
		if uerr := manifestStore.UpsertSyncedFiles(ctx, ont.APIName, p.ot.APIName, connectorName, syncedFiles); uerr != nil {
			return total, fmt.Errorf("persist file sync manifest: %w", uerr)
		}
	}
	now := time.Now().UTC()
	_ = ix.write(ctx, func(tx pgx.Tx) error {
		return saveCursor(ctx, tx, ont.APIName, source, cursor{ts: &now}, false)
	})
	return total, nil
}

func (ix *Indexer) incremental(ctx context.Context, ont *spec.CompiledOntology, p *sourcePlan, q RowSource, source string, cur cursor, initialSync bool) (objstore.SyncStats, error) {
	var total objstore.SyncStats
	opts := objstore.SyncOptions{EmitOutbox: true, InitialSync: initialSync, SourceID: p.sourceID}
	for fullBatches := 0; ; fullBatches++ {
		rows, err := q.ReadChanges(ctx, p, cur.ts, cur.pk, ix.batch())
		if err != nil || len(rows) == 0 {
			if err == nil {
				metrics.SetIndexerLag(metricsSource(ctx, ont, source), 0) // caught up
			}
			return total, err
		}
		last := rows[len(rows)-1]
		next := cursor{ts: &last.TS, pk: last.PK}
		st, err := ix.writeBatch(ctx, ont, p.ot.APIName, rows, opts, ix.writers(len(rows), fullBatches), func(ctx context.Context, tx pgx.Tx) error {
			return saveCursor(ctx, tx, ont.APIName, source, next, false) // never ahead of the data
		})
		total.Add(st)
		if err != nil {
			return total, err
		}
		cur = next
		if len(rows) < ix.batch() {
			metrics.SetIndexerLag(metricsSource(ctx, ont, source), 0) // caught up
			return total, nil
		}
		metrics.SetIndexerLag(metricsSource(ctx, ont, source), time.Since(last.TS)) // a backlog remains
	}
}

// fullSync reads every source row in bounded resumable chunks (default 5,000 rows, written by
// short transactions, see writeBatch), tracks seen primary keys in indexer.sync_epoch_pk, and reconciles missing rows
// against the epoch in a finalization transaction with the mass-delete guard.
func (ix *Indexer) fullSync(ctx context.Context, ont *spec.CompiledOntology, p *sourcePlan, q RowSource, source string, cur cursor, initialSync bool) (objstore.SyncStats, error) {
	var total objstore.SyncStats
	orgID := tenant.OrgFrom(ctx)
	batchSize := ix.fullBatch()
	opts := objstore.SyncOptions{EmitOutbox: true, InitialSync: initialSync, SourceID: p.sourceID}

	epoch := cur.fullEpoch + 1
	after := ""
	seen := int64(0)
	var maxTS *time.Time
	maxPK := ""
	_, keyOrdered := q.(keyOrderedSource)
	resumable := cur.fullAfterPK != "" && cur.fullEpoch > 0
	if resumable && keyOrdered {
		var err error
		if resumable, err = ix.epochInKeyOrder(ctx, ont.APIName, source, cur.fullEpoch); err != nil {
			return total, err
		}
	}
	if resumable {
		// Resume an interrupted chunked full sync from its committed primary-key checkpoint.
		epoch = cur.fullEpoch
		after = cur.fullAfterPK
		seen = cur.fullSeen
		maxTS = cur.fullMaxTS
		maxPK = cur.fullMaxPK
	}

	for fullBatches := 0; ; fullBatches++ {
		rows, err := q.ReadPage(ctx, p, after, batchSize)
		if err != nil {
			return total, err
		}
		if len(rows) == 0 {
			break
		}
		pks := make([]string, 0, len(rows))
		nextMaxTS := maxTS
		nextMaxPK := maxPK
		for _, r := range rows {
			if r.PK != "" {
				pks = append(pks, r.PK)
			}
			if p.tsCol != "" && (nextMaxTS == nil || r.TS.After(*nextMaxTS) || (r.TS.Equal(*nextMaxTS) && r.PK > nextMaxPK)) {
				ts := r.TS
				nextMaxTS, nextMaxPK = &ts, r.PK
			}
		}
		if keyOrdered {
			pks = append(pks, keyOrderMark)
		}
		nextAfter := rows[len(rows)-1].PK
		nextSeen := seen + int64(len(rows))
		st, err := ix.writeBatch(ctx, ont, p.ot.APIName, rows, opts, ix.writers(len(rows), fullBatches), func(ctx context.Context, tx pgx.Tx) error {
			if len(pks) > 0 {
				if _, err := tx.Exec(ctx, `
INSERT INTO indexer.sync_epoch_pk (org_id, ontology, source, epoch, pk)
SELECT $1, $2, $3, $4, pk FROM unnest($5::text[]) AS pk
ON CONFLICT DO NOTHING`, orgID, ont.APIName, source, epoch, pks); err != nil {
					return err
				}
			}
			return saveFullChunkCheckpoint(ctx, tx, ont.APIName, source, epoch, nextAfter, nextSeen, nextMaxTS, nextMaxPK)
		})
		total.Add(st)
		if err != nil {
			return total, err
		}
		after = nextAfter
		seen = nextSeen
		maxTS = nextMaxTS
		maxPK = nextMaxPK
		if len(rows) < batchSize {
			break
		}
	}

	var deleted int
	err := ix.write(ctx, func(tx pgx.Tx) error {
		// Before the first ANALYZE of these tables the planner expects one row in each and compares every object with
		// every key. Both sides are read in full anyway, so a hash or merge join is right at any size. ANALYZE is no
		// remedy here: the role of strict row-level security may not run it, and PostgreSQL then skips it.
		if _, err := tx.Exec(ctx, `SET LOCAL enable_nestloop = off`); err != nil {
			return err
		}
		existing, err := ix.Store.CountSourcedForSource(ctx, tx, ont, p.ot.APIName, p.sourceID)
		if err != nil {
			return err
		}
		gone, err := ix.Store.CountMissingNotInEpoch(ctx, tx, ont, p.ot.APIName, source, epoch, p.sourceID)
		if err != nil {
			return err
		}
		if !ix.Force && existing >= 10 && float64(gone) > MaxDeleteFraction*float64(existing) {
			return fmt.Errorf("%w: %d of %d %s objects are missing from the source; rerun with force after checking it",
				ErrDeleteGuard, gone, existing, p.ot.APIName)
		}
		n, err := ix.Store.MarkMissingNotInEpochWith(ctx, tx, ont, p.ot.APIName, source, epoch, opts)
		if err != nil {
			return err
		}
		deleted = n
		if err := saveFullSyncComplete(ctx, tx, ont.APIName, source, epoch, cursor{ts: maxTS, pk: maxPK}); err != nil {
			return err
		}
		_, err = tx.Exec(ctx, `DELETE FROM indexer.sync_epoch_pk WHERE org_id = $1 AND ontology = $2 AND source = $3 AND epoch <= $4`,
			orgID, ont.APIName, source, epoch)
		return err
	})
	if errors.Is(err, ErrDeleteGuard) {
		// Clear the incomplete checkpoint so the next run (after fixing the source or setting --force)
		// starts a clean full-table scan without deleting any objects.
		ix.abortFullSyncCheckpoint(ctx, ont.APIName, source, epoch)
		return total, err
	}
	if err != nil {
		return total, err
	}
	total.Deleted = deleted
	return total, nil
}

// keyOrderMark is the entry of indexer.sync_epoch_pk that says that the full sync of its epoch reads a source in key
// order. No object has an empty primary key.
const keyOrderMark = ""

// epochInKeyOrder reports whether an interrupted full sync read its source in key order. Earlier versions read
// every source in the order of the key as text. Going on from their last key in another order would skip rows, and the
// reconciliation would then delete the objects of those rows.
func (ix *Indexer) epochInKeyOrder(ctx context.Context, ont, source string, epoch int64) (ok bool, err error) {
	err = ix.DB.QueryRow(ctx, `
SELECT EXISTS (SELECT 1 FROM indexer.sync_epoch_pk WHERE org_id = $1 AND ontology = $2 AND source = $3 AND epoch = $4 AND pk = $5)`,
		tenant.OrgFrom(ctx), ont, source, epoch, keyOrderMark).Scan(&ok)
	return ok, err
}

// SyncLinkType syncs one many-to-many join table (always a full snapshot).
func (ix *Indexer) SyncLinkType(ctx context.Context, ont *spec.CompiledOntology, name string) (res Result, err error) {
	source := "link:" + name
	res = Result{Source: source, Mode: "full"}
	start := time.Now()
	defer func() { observeSync(ctx, ont, res, err, time.Since(start)) }()
	lt := ont.LinkTypes[name]
	if lt == nil || lt.JoinTable == nil {
		return res, fmt.Errorf("link type %q has no join table", name)
	}
	q, err := ix.rowSource(lt.JoinTable.Connector)
	if err != nil {
		ix.recordRun(ctx, ont.APIName, source, res.Stats, err)
		return res, err
	}
	rows, err := q.ReadLinks(ctx, linkPlanFor(lt))
	if err == nil {
		err = ix.write(ctx, func(tx pgx.Tx) error {
			st, err := ix.Store.SyncLinksWithOntology(ctx, tx, ont.APIName, lt, rows, true)
			res.Stats = st
			if err != nil {
				return err
			}
			return saveCursor(ctx, tx, ont.APIName, source, cursor{}, true)
		})
	}
	ix.recordRun(ctx, ont.APIName, source, res.Stats, err)
	if err != nil {
		res.Error = err.Error()
	}
	return res, err
}

// supplies reports whether the rows of a type come from the sources of ctx's organization. Those of a SHARED type are
// visible to every organization, so only the one that owns the ontology supplies them.
func (ix *Indexer) supplies(ot *spec.ObjectType) bool {
	return !ix.guest || ot.TenantScope.Effective() != spec.TenantScopeShared
}

// isGuest reports whether ctx's organization uses an ontology that another one shares with it.
func (ix *Indexer) isGuest(ctx context.Context, ont string) (guest bool, err error) {
	err = tenant.WithReadTx(ctx, ix.DB, func(tx pgx.Tx) error {
		return tx.QueryRow(ctx, `SELECT count(*) > 0 AND count(*) FILTER (WHERE org_id = $1) = 0 FROM oms.ontology WHERE api_name = $2`,
			tenant.OrgFrom(ctx), ont).Scan(&guest)
	})
	return guest, err
}

// SyncAll syncs every Kafka CDC stream connector, every tabular datasource-backed object type,
// then every join table, then (if Search is set) OpenSearch. A failing source is reported and does not stop the others.
func (ix *Indexer) SyncAll(ctx context.Context, ont *spec.CompiledOntology, forceFull bool) (out []Result) {
	add := func(r Result, err error, what string) {
		if err != nil {
			if ctx.Err() == nil { // else the service stops, or another replica has taken over
				slog.ErrorContext(ctx, "indexer: "+what+" failed", "organization", tenant.OrgFrom(ctx), "ontology", ont.APIName, "source", r.Source, "err", err)
			}
			if r.Error == "" {
				r.Error = err.Error()
			}
		}
		r.Ontology = ont.APIName
		if org := tenant.OrgFrom(ctx); org != tenant.DefaultOrgID {
			r.Organization = org
		}
		out = append(out, r)
	}
	if ix.DB != nil {
		guest, err := ix.isGuest(ctx, ont.APIName)
		if err != nil {
			add(Result{Source: "ontology:" + ont.APIName}, err, "reading its owner")
			return out
		}
		ix.guest = guest
	}
	ix.connect(ctx, ont)
	for _, name := range sortedKeys(ont.Connectors) {
		if ont.Connectors[name].Kind != "kafka" || ix.Kafka[name] == nil && ix.Connections == nil {
			continue
		}
		if r, skip := ix.leaveOut(ctx, ont, "kafka:"+name, name); skip {
			add(r, nil, "")
			continue
		}
		r, err := ix.SyncKafkaConnector(ctx, ont, name)
		add(r, err, "kafka cdc sync")
	}
	for _, name := range sortedKeys(ont.ObjectTypes) {
		ot := ont.ObjectTypes[name]
		dss := ot.EffectiveDatasources()
		if len(dss) == 0 || ot.IsVirtualTable() || !ix.supplies(ot) {
			continue
		}
		for idx, ds := range dss {
			connKind := ont.Connectors[ds.Connector].Kind
			if connKind == "kafka" || connKind == "webhook_push" {
				continue // kafka synced via ix.Kafka above; webhook_push ingested via POST /api/v1/ingest
			}
			srcKey := "object:" + name
			if ot.IsMultiDatasource() {
				srcKey = "object:" + name + ":" + ds.EffectiveID(idx)
			}
			if r, skip := ix.leaveOut(ctx, ont, srcKey, ds.Connector); skip {
				add(r, nil, "")
				continue
			}
			r, err := ix.SyncObjectDatasource(ctx, ont, name, idx, forceFull)
			add(r, err, "object sync")
		}
	}
	for _, name := range sortedKeys(ont.LinkTypes) {
		join := ont.LinkTypes[name].JoinTable
		if join == nil {
			continue
		}
		if r, skip := ix.leaveOut(ctx, ont, "link:"+name, join.Connector); skip {
			add(r, nil, "")
			continue
		}
		r, err := ix.SyncLinkType(ctx, ont, name)
		add(r, err, "link sync")
	}
	if ix.Search != nil {
		for _, sr := range ix.Search.SyncAll(ctx, ont) {
			var err error
			if sr.Error != "" {
				err = errors.New(sr.Error)
			}
			add(Result{Source: "search:" + sr.ObjectType, Mode: "search",
				Stats: objstore.SyncStats{Inserted: sr.Indexed, Deleted: sr.Deleted}}, err, "search sync")
		}
	}
	if ix.DB != nil {
		hasHealth := false
		for _, ot := range ont.ObjectTypes {
			if ot != nil && ot.HealthChecks != nil {
				hasHealth = true
				break
			}
		}
		if hasHealth {
			if _, err := NewHealthEvaluator(ix.DB).RunOntology(ctx, ont, ""); err != nil {
				slog.WarnContext(ctx, "indexer: health check sweep failed", "ontology", ont.APIName, "err", err)
			}
		}
	}
	return out
}

// Run syncs on every tick until ctx is cancelled, or until somebody else asks for a turn (see lease.Requested).
// ontologyFn is called each round so a newly published version is picked up without a restart.
func (ix *Indexer) Run(ctx context.Context, interval time.Duration, ontologyFn func(context.Context) (*spec.CompiledOntology, error)) {
	t := time.NewTicker(interval)
	defer t.Stop()
	for {
		if ont, err := ontologyFn(ctx); err != nil {
			slog.WarnContext(ctx, "indexer: no ontology", "err", err)
		} else {
			for _, r := range ix.SyncAll(ctx, ont, false) {
				if r.Error == "" && (r.Stats.Inserted+r.Stats.Updated+r.Stats.Deleted) > 0 {
					slog.InfoContext(ctx, "indexer: synced", "organization", tenant.OrgFrom(ctx), "ontology", ont.APIName, "source", r.Source, "mode", r.Mode, "stats", r.Stats)
				}
			}
		}
		select {
		case <-ctx.Done():
			return
		case <-lease.Requested(ctx):
			return
		case <-t.C:
		}
	}
}

func sortedKeys[V any](m map[string]V) []string {
	out := make([]string, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	sort.Strings(out)
	return out
}

func metricsSource(ctx context.Context, ont *spec.CompiledOntology, source string) metrics.IndexerSource {
	return metrics.IndexerSource{Org: tenant.OrgFrom(ctx), Ontology: ont.APIName, Source: source}
}

func observeSync(ctx context.Context, ont *spec.CompiledOntology, res Result, err error, d time.Duration) {
	mode := res.Mode
	if mode == "" {
		mode = "none"
	}
	st := res.Stats
	metrics.ObserveIndexerSync(metricsSource(ctx, ont, res.Source), mode, metrics.IndexerRowCounts{
		Inserted:  st.Inserted,
		Updated:   st.Updated,
		Unchanged: st.Unchanged,
		Skipped:   st.Skipped,
		Deleted:   st.Deleted,
	}, err, d)
}
