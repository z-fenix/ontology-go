package indexer

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"sort"
	"strings"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/acme/ontology/internal/spec"
	"github.com/acme/ontology/internal/tenant"
)

// ErrSchemaDrift indicates a datasource column mismatch blocked by schemaDriftPolicy: BLOCK.
var ErrSchemaDrift = errors.New("datasource schema drift blocked sync")

// SchemaDriftReport captures column differences between expected Ontology mappings and actual source schema.
type SchemaDriftReport struct {
	Detected       bool     `json:"detected"`
	Policy         string   `json:"policy"` // WARN | BLOCK | IGNORE
	MissingColumns []string `json:"missingColumns,omitempty"`
	ExtraColumns   []string `json:"extraColumns,omitempty"`
	SourceColumns  []string `json:"sourceColumns,omitempty"`
}

// SyncRunRecord is one row in oms.sync_run tracking pipeline / indexer synchronization execution & drift.
type SyncRunRecord struct {
	ID           string            `json:"id"`
	Ontology     string            `json:"ontology"`
	ObjectType   string            `json:"objectType"`
	Connector    string            `json:"connector"`
	Mode         string            `json:"mode"`   // FULL | INCREMENTAL | TRANSFORM
	Status       string            `json:"status"` // RUNNING | SUCCEEDED | FAILED | DRIFT_DETECTED
	RowsSynced   int64             `json:"rowsSynced"`
	RowsDeleted  int64             `json:"rowsDeleted"`
	SchemaDrift  SchemaDriftReport `json:"schemaDrift"`
	ErrorMessage string            `json:"errorMessage,omitempty"`
	TriggeredBy  string            `json:"triggeredBy"`
	StartedAt    time.Time         `json:"startedAt"`
	FinishedAt   *time.Time        `json:"finishedAt,omitempty"`
}

// InspectPostgresSchemaDrift probes the live source query/table metadata (zero rows read via WHERE false)
// and compares actual column names against the object type's expected mapped columns.
func InspectPostgresSchemaDrift(ctx context.Context, q Querier, ot *spec.ObjectType) (SchemaDriftReport, error) {
	dss := ot.EffectiveDatasources()
	if len(dss) == 0 {
		return SchemaDriftReport{}, fmt.Errorf("object type %s has no datasource", ot.APIName)
	}
	return InspectPostgresDatasourceDrift(ctx, q, ot, dss[0], 0)
}

// InspectPostgresDatasourceDrift probes schema drift for one specific datasource binding of ot.
func InspectPostgresDatasourceDrift(ctx context.Context, q Querier, ot *spec.ObjectType, ds *spec.Datasource, idx int) (SchemaDriftReport, error) {
	plan, err := planForDatasource(ot, ds, idx)
	if err != nil {
		return SchemaDriftReport{}, err
	}
	rep := SchemaDriftReport{Policy: plan.driftPolicy}
	if plan.driftPolicy == "IGNORE" {
		return rep, nil
	}
	rows, err := q.Query(ctx, fmt.Sprintf(`SELECT * FROM %s WHERE false`, plan.fromClause()))
	if err != nil {
		return rep, err
	}
	defer rows.Close()

	descs := rows.FieldDescriptions()
	actualSet := map[string]bool{}
	actualList := make([]string, 0, len(descs))
	for _, fd := range descs {
		name := strings.ToLower(string(fd.Name))
		actualSet[name] = true
		actualList = append(actualList, string(fd.Name))
	}
	sort.Strings(actualList)
	rep.SourceColumns = actualList

	expectedSet := map[string]bool{}
	for _, c := range plan.columns {
		lc := strings.ToLower(c.col)
		expectedSet[lc] = true
		if !actualSet[lc] {
			rep.MissingColumns = append(rep.MissingColumns, c.col)
		}
	}
	if plan.tsCol != "" {
		lc := strings.ToLower(plan.tsCol)
		expectedSet[lc] = true
		if !actualSet[lc] {
			rep.MissingColumns = append(rep.MissingColumns, plan.tsCol)
		}
	}
	for _, col := range actualList {
		if !expectedSet[strings.ToLower(col)] {
			rep.ExtraColumns = append(rep.ExtraColumns, col)
		}
	}
	sort.Strings(rep.MissingColumns)
	sort.Strings(rep.ExtraColumns)
	rep.Detected = len(rep.MissingColumns) > 0 || len(rep.ExtraColumns) > 0
	return rep, nil
}

// RecordSyncRun inserts one finished pipeline synchronization record into oms.sync_run under tenant RLS.
func RecordSyncRun(ctx context.Context, pool *pgxpool.Pool, rec SyncRunRecord) (*SyncRunRecord, error) {
	if pool == nil {
		return &rec, nil
	}
	if rec.ID == "" {
		rec.ID = newSyncRunID()
	}
	if rec.TriggeredBy == "" {
		rec.TriggeredBy = "indexer"
	}
	if rec.StartedAt.IsZero() {
		rec.StartedAt = time.Now().UTC()
	}
	now := time.Now().UTC()
	if rec.FinishedAt == nil {
		rec.FinishedAt = &now
	}
	driftJSON, err := json.Marshal(rec.SchemaDrift)
	if err != nil {
		return nil, err
	}
	orgID := tenant.OrgFrom(ctx)
	tx, err := pool.Begin(ctx)
	if err != nil {
		return nil, err
	}
	defer tx.Rollback(ctx) //nolint:errcheck
	if err := tenant.ApplyTx(ctx, tx); err != nil {
		return nil, err
	}
	_, err = tx.Exec(ctx, `
INSERT INTO oms.sync_run
  (id, org_id, ontology, object_type, connector, mode, status, rows_synced, rows_deleted, schema_drift, error_message, triggered_by, started_at, finished_at)
VALUES ($1,$2,$3,$4,$5,$6,$7,$8,$9,$10,$11,$12,$13,$14)`,
		rec.ID, orgID, rec.Ontology, rec.ObjectType, rec.Connector, rec.Mode, rec.Status,
		rec.RowsSynced, rec.RowsDeleted, driftJSON, rec.ErrorMessage, rec.TriggeredBy,
		rec.StartedAt, rec.FinishedAt,
	)
	if err != nil {
		return nil, err
	}
	if err := tx.Commit(ctx); err != nil {
		return nil, err
	}
	return &rec, nil
}

// ListSyncRuns lists recent pipeline synchronization runs for an ontology in the active tenant.
func ListSyncRuns(ctx context.Context, pool *pgxpool.Pool, ontology, objectType string, limit int) ([]SyncRunRecord, error) {
	if limit <= 0 || limit > 200 {
		limit = 50
	}
	orgID := tenant.OrgFrom(ctx)
	var (
		query string
		args  []any
	)
	if strings.TrimSpace(objectType) != "" {
		query = `
SELECT id, ontology, object_type, connector, mode, status, rows_synced, rows_deleted,
       schema_drift, error_message, triggered_by, started_at, finished_at
FROM oms.sync_run
WHERE org_id = $1 AND ontology = $2 AND object_type = $3
ORDER BY started_at DESC
LIMIT $4`
		args = []any{orgID, ontology, objectType, limit}
	} else {
		query = `
SELECT id, ontology, object_type, connector, mode, status, rows_synced, rows_deleted,
       schema_drift, error_message, triggered_by, started_at, finished_at
FROM oms.sync_run
WHERE org_id = $1 AND ontology = $2
ORDER BY started_at DESC
LIMIT $3`
		args = []any{orgID, ontology, limit}
	}
	rows, err := pool.Query(ctx, query, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := make([]SyncRunRecord, 0)
	for rows.Next() {
		var r SyncRunRecord
		var rawDrift []byte
		if err := rows.Scan(
			&r.ID, &r.Ontology, &r.ObjectType, &r.Connector, &r.Mode, &r.Status,
			&r.RowsSynced, &r.RowsDeleted, &rawDrift, &r.ErrorMessage, &r.TriggeredBy,
			&r.StartedAt, &r.FinishedAt,
		); err != nil {
			return nil, err
		}
		if len(rawDrift) > 0 {
			_ = json.Unmarshal(rawDrift, &r.SchemaDrift)
		}
		out = append(out, r)
	}
	return out, rows.Err()
}

func (ix *Indexer) recordPipelineRunBestEffort(ctx context.Context, rec SyncRunRecord) {
	if ix == nil || ix.DB == nil || ctx.Err() != nil {
		return
	}
	if _, err := RecordSyncRun(ctx, ix.DB, rec); err != nil {
		slog.WarnContext(ctx, "indexer: skipped oms.sync_run write", "objectType", rec.ObjectType, "err", err)
	}
}

func newSyncRunID() string {
	var b [8]byte
	_, _ = rand.Read(b[:])
	return "sync_" + hex.EncodeToString(b[:])
}
