package pipeline

import (
	"context"
	"errors"
	"fmt"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/acme/ontology/internal/tenant"
)

// DatasetRecord is a registered Apache Iceberg dataset managed under a tenant and ontology.
type DatasetRecord struct {
	ID                    string     `json:"id"`
	OrgID                 string     `json:"orgId"`
	Ontology              string     `json:"ontology"`
	Name                  string     `json:"name"`
	DisplayName           string     `json:"displayName"`
	Description           string     `json:"description,omitempty"`
	CatalogNamespace      string     `json:"catalogNamespace"`
	TableName             string     `json:"tableName"`
	WarehouseLocation     string     `json:"warehouseLocation,omitempty"`
	DefaultBranch         string     `json:"defaultBranch"`
	Markings              []string   `json:"markings"`
	SchemaEvolutionPolicy string     `json:"schemaEvolutionPolicy"` // STRICT | ADD_COLUMNS
	LastSnapshotID        SnapshotID `json:"lastSnapshotId"`
	LastRunID             string     `json:"lastRunId,omitempty"`
	CreatedBy             string     `json:"createdBy,omitempty"`
	CreatedAt             time.Time  `json:"createdAt"`
	UpdatedAt             time.Time  `json:"updatedAt"`
}

// DatasetSchemaField describes one column of an Iceberg dataset schema.
type DatasetSchemaField struct {
	ID       int    `json:"id"`
	Name     string `json:"name"`
	Type     string `json:"type"`
	Required bool   `json:"required"`
}

// DatasetSnapshot describes one immutable Apache Iceberg snapshot.
type DatasetSnapshot struct {
	SnapshotID       SnapshotID        `json:"snapshotId"`
	ParentSnapshotID SnapshotID        `json:"parentSnapshotId,omitempty"`
	SequenceNumber   int64             `json:"sequenceNumber"`
	TimestampMs      int64             `json:"timestampMs"`
	Operation        string            `json:"operation"`
	Summary          map[string]string `json:"summary,omitempty"`
	ManifestList     string            `json:"manifestList,omitempty"`
}

// DatasetBranch describes an Apache Iceberg branch or tag reference.
type DatasetBranch struct {
	Name       string     `json:"name"`
	Type       string     `json:"type"` // branch | tag
	SnapshotID SnapshotID `json:"snapshotId"`
}

// DatasetPreviewResult holds sampled rows read from a dataset branch or historical snapshot.
type DatasetPreviewResult struct {
	Dataset    string               `json:"dataset"`
	Branch     string               `json:"branch,omitempty"`
	SnapshotID SnapshotID           `json:"snapshotId"`
	Schema     []DatasetSchemaField `json:"schema"`
	Columns    []string             `json:"columns"`
	Rows       []map[string]any     `json:"rows"`
	DurationMs int64                `json:"durationMs"`
}

// CatalogNamespaceFor returns the deterministic tenant+ontology Iceberg SQL catalog namespace.
func CatalogNamespaceFor(orgID, ontology string) string {
	org := strings.TrimSpace(orgID)
	if org == "" {
		org = tenant.DefaultOrgID
	}
	return sanitizeIdent(org) + "__" + sanitizeIdent(ontology)
}

func sanitizeIdent(s string) string {
	s = strings.ToLower(strings.TrimSpace(s))
	var b strings.Builder
	for _, r := range s {
		if (r >= 'a' && r <= 'z') || (r >= '0' && r <= '9') || r == '_' {
			b.WriteRune(r)
		} else {
			b.WriteByte('_')
		}
	}
	out := b.String()
	if out == "" {
		return "default"
	}
	return out
}

// DatasetStore persists pipeline.dataset metadata under PostgreSQL tenant RLS.
type DatasetStore interface {
	ListDatasets(ctx context.Context, ontology string) ([]DatasetRecord, error)
	GetDataset(ctx context.Context, ontology, name string) (*DatasetRecord, error)
	UpsertDataset(ctx context.Context, rec DatasetRecord) (*DatasetRecord, error)
	DeleteDataset(ctx context.Context, ontology, name string) error
	UpdateDatasetSnapshot(ctx context.Context, ontology, name string, snapshotID int64, runID string) error
	// RecordBranchSnapshot notes the newest snapshot of a dataset branch, for the pipelines with a trigger on it.
	RecordBranchSnapshot(ctx context.Context, ontology, name, branch string, snapshotID int64) error
}

// PGDatasetStore implements DatasetStore backed by pipeline.dataset.
type PGDatasetStore struct {
	Pool *pgxpool.Pool
}

// NewPGDatasetStore creates a PostgreSQL-backed DatasetStore.
func NewPGDatasetStore(pool *pgxpool.Pool) *PGDatasetStore { return &PGDatasetStore{Pool: pool} }

func (s *PGDatasetStore) ListDatasets(ctx context.Context, ontology string) ([]DatasetRecord, error) {
	out := []DatasetRecord{}
	err := tenant.WithReadTx(ctx, s.Pool, func(tx pgx.Tx) error {
		rows, err := tx.Query(ctx, `
SELECT id, org_id, ontology, name, display_name, description,
       catalog_namespace, table_name, warehouse_location, default_branch,
       markings, schema_evolution_policy, last_snapshot_id, last_run_id,
       created_by, created_at, updated_at
FROM pipeline.dataset
WHERE ontology = $1
ORDER BY updated_at DESC`, ontology)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			rec, err := scanDataset(rows)
			if err != nil {
				return err
			}
			out = append(out, rec)
		}
		return rows.Err()
	})
	return out, err
}

func (s *PGDatasetStore) GetDataset(ctx context.Context, ontology, name string) (*DatasetRecord, error) {
	var out *DatasetRecord
	err := tenant.WithReadTx(ctx, s.Pool, func(tx pgx.Tx) error {
		row := tx.QueryRow(ctx, `
SELECT id, org_id, ontology, name, display_name, description,
       catalog_namespace, table_name, warehouse_location, default_branch,
       markings, schema_evolution_policy, last_snapshot_id, last_run_id,
       created_by, created_at, updated_at
FROM pipeline.dataset
WHERE ontology = $1 AND (name = $2 OR id = $2)
LIMIT 1`, ontology, name)
		rec, err := scanDataset(row)
		if errors.Is(err, pgx.ErrNoRows) {
			return ErrNotFound
		}
		if err != nil {
			return err
		}
		out = &rec
		return nil
	})
	return out, err
}

func (s *PGDatasetStore) UpsertDataset(ctx context.Context, rec DatasetRecord) (*DatasetRecord, error) {
	if !reDatasetName.MatchString(rec.Name) {
		return nil, fmt.Errorf("invalid dataset name %q (must match %s)", rec.Name, reDatasetName.String())
	}
	orgID := tenant.OrgFrom(ctx)
	if rec.ID == "" {
		rec.ID = "dset_" + uuid.NewString()[:16]
	}
	rec.OrgID = orgID
	if rec.DisplayName == "" {
		rec.DisplayName = rec.Name
	}
	if rec.CatalogNamespace == "" {
		rec.CatalogNamespace = CatalogNamespaceFor(orgID, rec.Ontology)
	}
	if rec.TableName == "" {
		rec.TableName = rec.Name
	}
	if rec.DefaultBranch == "" {
		rec.DefaultBranch = "main"
	}
	if rec.Markings == nil {
		rec.Markings = []string{}
	}
	if rec.SchemaEvolutionPolicy == "" {
		rec.SchemaEvolutionPolicy = SchemaEvolutionStrict
	}
	var saved DatasetRecord
	err := tenant.WithTx(ctx, s.Pool, func(tx pgx.Tx) error {
		row := tx.QueryRow(ctx, `
INSERT INTO pipeline.dataset
  (id, org_id, ontology, name, display_name, description,
   catalog_namespace, table_name, warehouse_location, default_branch,
   markings, schema_evolution_policy, last_snapshot_id, last_run_id, created_by, updated_at)
VALUES ($1,$2,$3,$4,$5,$6,$7,$8,$9,$10,$11,$12,$13,$14,$15,now())
ON CONFLICT (org_id, ontology, name) DO UPDATE SET
  display_name = EXCLUDED.display_name,
  description = EXCLUDED.description,
  warehouse_location = CASE WHEN EXCLUDED.warehouse_location <> '' THEN EXCLUDED.warehouse_location ELSE pipeline.dataset.warehouse_location END,
  default_branch = CASE WHEN EXCLUDED.default_branch <> '' THEN EXCLUDED.default_branch ELSE pipeline.dataset.default_branch END,
  markings = EXCLUDED.markings,
  schema_evolution_policy = EXCLUDED.schema_evolution_policy,
  last_snapshot_id = CASE WHEN EXCLUDED.last_snapshot_id <> 0 THEN EXCLUDED.last_snapshot_id ELSE pipeline.dataset.last_snapshot_id END,
  last_run_id = CASE WHEN EXCLUDED.last_run_id <> '' THEN EXCLUDED.last_run_id ELSE pipeline.dataset.last_run_id END,
  updated_at = now()
RETURNING id, org_id, ontology, name, display_name, description,
          catalog_namespace, table_name, warehouse_location, default_branch,
          markings, schema_evolution_policy, last_snapshot_id, last_run_id,
          created_by, created_at, updated_at`,
			rec.ID, orgID, rec.Ontology, rec.Name, rec.DisplayName, rec.Description,
			rec.CatalogNamespace, rec.TableName, rec.WarehouseLocation, rec.DefaultBranch,
			rec.Markings, rec.SchemaEvolutionPolicy, int64(rec.LastSnapshotID), rec.LastRunID, rec.CreatedBy)
		var err error
		saved, err = scanDataset(row)
		return err
	})
	if err != nil {
		return nil, err
	}
	return &saved, nil
}

func (s *PGDatasetStore) DeleteDataset(ctx context.Context, ontology, name string) error {
	return tenant.WithTx(ctx, s.Pool, func(tx pgx.Tx) error {
		tag, err := tx.Exec(ctx, `DELETE FROM pipeline.dataset WHERE ontology = $1 AND (name = $2 OR id = $2)`, ontology, name)
		if err != nil {
			return err
		}
		if tag.RowsAffected() == 0 {
			return ErrNotFound
		}
		return nil
	})
}

func (s *PGDatasetStore) UpdateDatasetSnapshot(ctx context.Context, ontology, name string, snapshotID int64, runID string) error {
	return tenant.WithTx(ctx, s.Pool, func(tx pgx.Tx) error {
		_, err := tx.Exec(ctx, `
UPDATE pipeline.dataset
SET last_snapshot_id = $3,
    last_run_id = CASE WHEN $4 <> '' THEN $4 ELSE last_run_id END,
    updated_at = now()
WHERE ontology = $1 AND name = $2`, ontology, name, snapshotID, runID)
		return err
	})
}

func (s *PGDatasetStore) RecordBranchSnapshot(ctx context.Context, ontology, name, branch string, snapshotID int64) error {
	return tenant.WithTx(ctx, s.Pool, func(tx pgx.Tx) error {
		_, err := tx.Exec(ctx, `
UPDATE pipeline.dataset
SET branch_snapshots = branch_snapshots || jsonb_build_object($4::text, $5::bigint::text)
WHERE org_id = $1 AND ontology = $2 AND name = $3`, tenant.OrgFrom(ctx), ontology, name, branch, snapshotID)
		return err
	})
}

func scanDataset(r rowScanner) (DatasetRecord, error) {
	var rec DatasetRecord
	var lastSnap int64
	if err := r.Scan(
		&rec.ID, &rec.OrgID, &rec.Ontology, &rec.Name, &rec.DisplayName, &rec.Description,
		&rec.CatalogNamespace, &rec.TableName, &rec.WarehouseLocation, &rec.DefaultBranch,
		&rec.Markings, &rec.SchemaEvolutionPolicy, &lastSnap, &rec.LastRunID,
		&rec.CreatedBy, &rec.CreatedAt, &rec.UpdatedAt,
	); err != nil {
		return rec, err
	}
	rec.LastSnapshotID = SnapshotID(lastSnap)
	if rec.Markings == nil {
		rec.Markings = []string{}
	}
	return rec, nil
}

// MemoryDatasetStore is an in-memory DatasetStore for unit tests.
type MemoryDatasetStore struct {
	mu   sync.RWMutex
	rows map[string]DatasetRecord
}

func NewMemoryDatasetStore() *MemoryDatasetStore {
	return &MemoryDatasetStore{rows: map[string]DatasetRecord{}}
}

func (m *MemoryDatasetStore) key(org, ont, name string) string {
	return org + "\x00" + ont + "\x00" + name
}

func (m *MemoryDatasetStore) ListDatasets(ctx context.Context, ontology string) ([]DatasetRecord, error) {
	m.mu.RLock()
	defer m.mu.RUnlock()
	org := tenant.OrgFrom(ctx)
	out := []DatasetRecord{}
	for _, r := range m.rows {
		if r.OrgID == org && r.Ontology == ontology {
			out = append(out, r)
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].UpdatedAt.After(out[j].UpdatedAt) })
	return out, nil
}

func (m *MemoryDatasetStore) GetDataset(ctx context.Context, ontology, name string) (*DatasetRecord, error) {
	m.mu.RLock()
	defer m.mu.RUnlock()
	org := tenant.OrgFrom(ctx)
	if r, ok := m.rows[m.key(org, ontology, name)]; ok {
		cp := r
		return &cp, nil
	}
	for _, r := range m.rows {
		if r.OrgID == org && r.Ontology == ontology && r.ID == name {
			cp := r
			return &cp, nil
		}
	}
	return nil, ErrNotFound
}

func (m *MemoryDatasetStore) UpsertDataset(ctx context.Context, rec DatasetRecord) (*DatasetRecord, error) {
	if !reDatasetName.MatchString(rec.Name) {
		return nil, fmt.Errorf("invalid dataset name %q", rec.Name)
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	org := tenant.OrgFrom(ctx)
	now := time.Now().UTC()
	k := m.key(org, rec.Ontology, rec.Name)
	if prev, ok := m.rows[k]; ok {
		rec.ID = prev.ID
		rec.CreatedAt = prev.CreatedAt
		if rec.LastSnapshotID == 0 {
			rec.LastSnapshotID = prev.LastSnapshotID
		}
		if rec.LastRunID == "" {
			rec.LastRunID = prev.LastRunID
		}
	} else {
		if rec.ID == "" {
			rec.ID = "dset_" + uuid.NewString()[:16]
		}
		rec.CreatedAt = now
	}
	rec.OrgID = org
	if rec.DisplayName == "" {
		rec.DisplayName = rec.Name
	}
	if rec.CatalogNamespace == "" {
		rec.CatalogNamespace = CatalogNamespaceFor(org, rec.Ontology)
	}
	if rec.TableName == "" {
		rec.TableName = rec.Name
	}
	if rec.DefaultBranch == "" {
		rec.DefaultBranch = "main"
	}
	if rec.Markings == nil {
		rec.Markings = []string{}
	}
	if rec.SchemaEvolutionPolicy == "" {
		rec.SchemaEvolutionPolicy = SchemaEvolutionStrict
	}
	rec.UpdatedAt = now
	m.rows[k] = rec
	cp := rec
	return &cp, nil
}

func (m *MemoryDatasetStore) DeleteDataset(ctx context.Context, ontology, name string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	org := tenant.OrgFrom(ctx)
	k := m.key(org, ontology, name)
	if _, ok := m.rows[k]; ok {
		delete(m.rows, k)
		return nil
	}
	return ErrNotFound
}

func (m *MemoryDatasetStore) UpdateDatasetSnapshot(ctx context.Context, ontology, name string, snapshotID int64, runID string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	org := tenant.OrgFrom(ctx)
	k := m.key(org, ontology, name)
	r, ok := m.rows[k]
	if !ok {
		return ErrNotFound
	}
	r.LastSnapshotID = SnapshotID(snapshotID)
	if runID != "" {
		r.LastRunID = runID
	}
	r.UpdatedAt = time.Now().UTC()
	m.rows[k] = r
	return nil
}

// RecordBranchSnapshot has nothing to note: trigger subscriptions exist in PostgreSQL only.
func (m *MemoryDatasetStore) RecordBranchSnapshot(context.Context, string, string, string, int64) error {
	return nil
}
