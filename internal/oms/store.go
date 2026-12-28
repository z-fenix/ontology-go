// Package oms implements the Ontology Metadata Service: the publish state machine,
// metadata queries, and version/RID assignment described in Spec §5.
package oms

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"sort"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/acme/ontology/internal/spec"
	"github.com/acme/ontology/internal/tenant"
)

// DB is the subset of pgx used by the store (satisfied by *pgxpool.Pool and pgx.Tx).
type DB interface {
	Exec(ctx context.Context, sql string, args ...any) (pgconn.CommandTag, error)
	Query(ctx context.Context, sql string, args ...any) (pgx.Rows, error)
	QueryRow(ctx context.Context, sql string, args ...any) pgx.Row
	SendBatch(ctx context.Context, b *pgx.Batch) pgx.BatchResults
	Begin(ctx context.Context) (pgx.Tx, error)
}

// Status values for an ontology version.
const (
	StatusPending    = "PENDING"
	StatusActive     = "ACTIVE"
	StatusSuperseded = "SUPERSEDED"
	StatusFailed     = "FAILED"
	StatusRolledBack = "ROLLED_BACK"
)

// Version is a stored ontology version row.
// MainBranch is the implicit branch every ontology has always had; existing Store methods
// operate on it alone (branch.go adds the multi-branch operations, Spec 7.2).
const MainBranch = "main"

type Version struct {
	Ontology    string                 `json:"ontology"`
	Version     int64                  `json:"version"`
	GitCommit   string                 `json:"gitCommit"`
	Checksum    string                 `json:"checksum"`
	Status      string                 `json:"status"`
	Compiled    *spec.CompiledOntology `json:"compiled,omitempty"`
	ChangeSet   spec.ChangeSet         `json:"changeset"`
	PublishedBy string                 `json:"publishedBy"`
	PublishedAt time.Time              `json:"publishedAt"`
	// Branch is "main" for every version InsertVersion creates; InsertBranchVersion (branch.go)
	// is the only caller that sets it to something else.
	Branch string `json:"branch,omitempty"`
}

// Store persists ontology metadata.
type Store struct{ db DB }

// NewStore returns a Store over db.
func NewStore(db DB) *Store { return &Store{db: db} }

// ErrNoActive indicates an ontology exists but has no active version yet.
var ErrNoActive = errors.New("no active version")

// EnsureOntology inserts the ontology row if absent.
func (s *Store) EnsureOntology(ctx context.Context, tx DB, apiName, displayName string) error {
	orgID := tenant.OrgFrom(ctx)
	_, err := tx.Exec(ctx,
		`INSERT INTO oms.ontology (org_id, api_name, display_name) VALUES ($1, $2, $3) ON CONFLICT (org_id, api_name) DO NOTHING`,
		orgID, apiName, displayName)
	return err
}

// LockOntology serializes publishes by locking the ontology row (FOR UPDATE).
func (s *Store) LockOntology(ctx context.Context, tx DB, apiName string) (activeVersion *int64, err error) {
	orgID := tenant.OrgFrom(ctx)
	var v *int64
	err = tx.QueryRow(ctx, `SELECT active_version FROM oms.ontology WHERE org_id = $1 AND api_name = $2 FOR UPDATE`, orgID, apiName).Scan(&v)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, ErrNoActive
	}
	return v, err
}

// FindByChecksum returns an existing version with the same checksum (idempotent publish), or nil.
func (s *Store) FindByChecksum(ctx context.Context, tx DB, apiName, checksum string) (*Version, error) {
	orgID := tenant.OrgFrom(ctx)
	row := tx.QueryRow(ctx,
		`SELECT version, status FROM oms.ontology_version WHERE org_id = $1 AND ontology = $2 AND branch = $3 AND checksum = $4`, orgID, apiName, MainBranch, checksum)
	var v Version
	v.Ontology, v.Checksum = apiName, checksum
	err := row.Scan(&v.Version, &v.Status)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return &v, nil
}

// NextVersion returns max(version)+1 for the ontology (1 when none exist).
func (s *Store) NextVersion(ctx context.Context, tx DB, apiName string) (int64, error) {
	orgID := tenant.OrgFrom(ctx)
	var max *int64
	if err := tx.QueryRow(ctx, `SELECT max(version) FROM oms.ontology_version WHERE org_id = $1 AND ontology = $2 AND branch = $3`, orgID, apiName, MainBranch).Scan(&max); err != nil {
		return 0, err
	}
	if max == nil {
		return 1, nil
	}
	return *max + 1, nil
}

// GetActiveCompiled returns the active compiled ontology (preferring the caller's org, falling back to shared ontologies), or ErrNoActive.
func (s *Store) GetActiveCompiled(ctx context.Context, apiName string) (*spec.CompiledOntology, error) {
	orgID := tenant.OrgFrom(ctx)
	var raw []byte
	err := s.db.QueryRow(ctx, `
SELECT v.compiled FROM oms.ontology o
JOIN oms.ontology_version v ON v.org_id = o.org_id AND v.ontology = o.api_name AND v.branch = $3 AND v.version = o.active_version
WHERE o.api_name = $2 AND (o.org_id = $1 OR o.shared = true)
ORDER BY (o.org_id = $1) DESC
LIMIT 1`, orgID, apiName, MainBranch).Scan(&raw)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, ErrNoActive
	}
	if err != nil {
		return nil, err
	}
	return decodeCompiled(raw)
}

// GetCompiled returns a specific version's compiled ontology.
func (s *Store) GetCompiled(ctx context.Context, apiName string, version int64) (*spec.CompiledOntology, error) {
	orgID := tenant.OrgFrom(ctx)
	var raw []byte
	err := s.db.QueryRow(ctx, `
SELECT v.compiled FROM oms.ontology_version v
JOIN oms.ontology o ON o.org_id = v.org_id AND o.api_name = v.ontology
WHERE v.ontology = $2 AND v.branch = $3 AND v.version = $4 AND (o.org_id = $1 OR o.shared = true)
ORDER BY (o.org_id = $1) DESC
LIMIT 1`, orgID, apiName, MainBranch, version).Scan(&raw)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return decodeCompiled(raw)
}

func decodeCompiled(raw []byte) (*spec.CompiledOntology, error) {
	var c spec.CompiledOntology
	if err := json.Unmarshal(raw, &c); err != nil {
		return nil, fmt.Errorf("decode compiled ontology: %w", err)
	}
	return &c, nil
}

// ListVersions returns version metadata (newest first), without the compiled blob.
func (s *Store) ListVersions(ctx context.Context, apiName string, limit int) ([]Version, error) {
	orgID := tenant.OrgFrom(ctx)
	rows, err := s.db.Query(ctx, `
SELECT version, git_commit, checksum, status, published_by, published_at
FROM oms.ontology_version WHERE org_id = $1 AND ontology = $2 AND branch = $3 ORDER BY version DESC LIMIT $4`, orgID, apiName, MainBranch, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []Version
	for rows.Next() {
		v := Version{Ontology: apiName}
		if err := rows.Scan(&v.Version, &v.GitCommit, &v.Checksum, &v.Status, &v.PublishedBy, &v.PublishedAt); err != nil {
			return nil, err
		}
		out = append(out, v)
	}
	return out, rows.Err()
}

// InsertVersion writes a PENDING version row.
func (s *Store) InsertVersion(ctx context.Context, tx DB, v *Version) error {
	orgID := tenant.OrgFrom(ctx)
	compiled, err := json.Marshal(v.Compiled)
	if err != nil {
		return err
	}
	changeset, err := json.Marshal(v.ChangeSet)
	if err != nil {
		return err
	}
	_, err = tx.Exec(ctx, `
INSERT INTO oms.ontology_version (org_id, ontology, branch, version, git_commit, checksum, compiled, changeset, status, published_by)
VALUES ($1,$2,$3,$4,$5,$6,$7,$8,$9,$10)`,
		orgID, v.Ontology, MainBranch, v.Version, v.GitCommit, v.Checksum, compiled, changeset, StatusPending, v.PublishedBy)
	return err
}

// AssignRIDs reuses the RID for an existing (org, ontology, kind, apiName) or mints a new one.
// Returns a map "<kind>/<apiName>" -> rid for the caller to stamp into the compiled blob.
func (s *Store) AssignRIDs(ctx context.Context, tx DB, apiName string, version int64, items []RIDItem) (map[string]string, error) {
	orgID := tenant.OrgFrom(ctx)
	out := make(map[string]string, len(items))
	for _, it := range items {
		prevNames := it.PreviousAPINames
		if prevNames == nil {
			prevNames = []string{}
		}
		var rid string
		err := tx.QueryRow(ctx, `
INSERT INTO oms.type_registry (org_id, ontology, kind, api_name, rid, first_version, storage_table, previous_api_names)
VALUES ($1,$2,$3,$4,$5,$6,$7,$8)
ON CONFLICT (org_id, ontology, kind, api_name) DO UPDATE SET
  last_version = NULL,
  storage_table = COALESCE(NULLIF(oms.type_registry.storage_table, ''), EXCLUDED.storage_table),
  previous_api_names = CASE
    WHEN cardinality(EXCLUDED.previous_api_names) > 0 THEN EXCLUDED.previous_api_names
    ELSE oms.type_registry.previous_api_names
  END
RETURNING rid`, orgID, apiName, it.Kind, it.APIName, newRID(it.Kind), version, it.StorageTable, prevNames).Scan(&rid)
		if err != nil {
			return nil, err
		}
		out[it.Kind+"/"+it.APIName] = rid
	}
	return out, nil
}

// ApplyTypeRenamesTx atomically renames oms.type_registry entries for applied renameObjectType
// migrations so the original RID, storage_table, and previous_api_names chain stay intact.
func (s *Store) ApplyTypeRenamesTx(ctx context.Context, tx DB, ontology string, ont *spec.CompiledOntology, apply []spec.Migration) error {
	orgID := tenant.OrgFrom(ctx)
	for _, m := range apply {
		if m.Type != spec.MigRenameObjectType || m.From == "" || m.To == "" {
			continue
		}
		ot := ont.ObjectTypes[m.To]
		if ot == nil {
			continue
		}
		prevNames := ot.PreviousAPINames
		if prevNames == nil {
			prevNames = []string{m.From}
		}
		if _, err := tx.Exec(ctx, `
UPDATE oms.type_registry
SET api_name = $4,
    storage_table = COALESCE(NULLIF(storage_table, ''), $5),
    previous_api_names = $6,
    last_version = NULL
WHERE org_id = $1 AND ontology = $2 AND kind = 'object-type' AND api_name = $3`,
			orgID, ontology, m.From, m.To, ot.TableName, prevNames); err != nil {
			return err
		}
	}
	return nil
}

// RIDItem names a type needing a RID.
type RIDItem struct {
	Kind             string
	APIName          string
	StorageTable     string
	PreviousAPINames []string
}

// Activate makes version the active one and supersedes the previous active version.
func (s *Store) Activate(ctx context.Context, tx DB, apiName string, version int64) error {
	orgID := tenant.OrgFrom(ctx)
	if _, err := tx.Exec(ctx,
		`UPDATE oms.ontology_version SET status = $1 WHERE org_id = $2 AND ontology = $3 AND branch = $4 AND status = $5`,
		StatusSuperseded, orgID, apiName, MainBranch, StatusActive); err != nil {
		return err
	}
	if _, err := tx.Exec(ctx,
		`UPDATE oms.ontology_version SET status = $1 WHERE org_id = $2 AND ontology = $3 AND branch = $4 AND version = $5`,
		StatusActive, orgID, apiName, MainBranch, version); err != nil {
		return err
	}
	if _, err := tx.Exec(ctx,
		`UPDATE oms.ontology SET active_version = $1 WHERE org_id = $2 AND api_name = $3`, version, orgID, apiName); err != nil {
		return err
	}
	// Spec §5.1: notify listeners of the version change.
	_, err := tx.Exec(ctx, `SELECT pg_notify('oms_version', $1)`, fmt.Sprintf("%s:%d", apiName, version))
	return err
}

// MarkStatus sets a version's status (e.g. FAILED), outside the publish transaction.
func (s *Store) MarkStatus(ctx context.Context, apiName string, version int64, status string, errInfo any) error {
	orgID := tenant.OrgFrom(ctx)
	var errJSON []byte
	if errInfo != nil {
		errJSON, _ = json.Marshal(errInfo)
	}
	_, err := s.db.Exec(ctx,
		`UPDATE oms.ontology_version SET status = $1, error = $2 WHERE org_id = $3 AND ontology = $4 AND branch = $5 AND version = $6`,
		status, errJSON, orgID, apiName, MainBranch, version)
	return err
}

// MarkDDLApplied records the DDL completion time.
func (s *Store) MarkDDLApplied(ctx context.Context, apiName string, version int64) error {
	orgID := tenant.OrgFrom(ctx)
	_, err := s.db.Exec(ctx,
		`UPDATE oms.ontology_version SET ddl_applied_at = now() WHERE org_id = $1 AND ontology = $2 AND branch = $3 AND version = $4`, orgID, apiName, MainBranch, version)
	return err
}

// RawDB exposes the underlying DB for DDL execution by the service layer.
func (s *Store) RawDB() DB { return s.db }

// AppliedMigration is the record of a migration OMS executed during a publish.
type AppliedMigration struct {
	Key        string         `json:"key"`
	Type       string         `json:"type"`
	ObjectType string         `json:"objectType,omitempty"`
	Version    int64          `json:"version"`
	Status     string         `json:"status"`
	AppliedBy  string         `json:"appliedBy"`
	AppliedAt  time.Time      `json:"appliedAt"`
	Details    map[string]any `json:"details,omitempty"`
}

// Applied-migration statuses: APPLIED changed data or schema; SKIPPED was recorded without effect
// (a dropAllEdits declared before the object type had any data).
const (
	MigrationApplied = "APPLIED"
	MigrationSkipped = "SKIPPED"
)

// AppliedMigrationKeys returns the keys of the migrations already recorded for the ontology.
func (s *Store) AppliedMigrationKeys(ctx context.Context, tx DB, apiName string) (map[string]bool, error) {
	orgID := tenant.OrgFrom(ctx)
	rows, err := tx.Query(ctx, `SELECT migration_key FROM oms.applied_migration WHERE org_id = $1 AND ontology = $2`, orgID, apiName)
	if err != nil {
		return nil, err
	}
	keys, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		return nil, err
	}
	out := make(map[string]bool, len(keys))
	for _, k := range keys {
		out[k] = true
	}
	return out, nil
}

// RecordMigration stores m and reports false when its key was already recorded (another publish
// ran it first); the caller must then skip the migration.
func (s *Store) RecordMigration(ctx context.Context, tx DB, apiName string, m AppliedMigration) (bool, error) {
	orgID := tenant.OrgFrom(ctx)
	details, err := json.Marshal(m.Details)
	if err != nil {
		return false, err
	}
	if m.Details == nil {
		details = []byte("{}")
	}
	tag, err := tx.Exec(ctx, `INSERT INTO oms.applied_migration
  (org_id, ontology, migration_key, kind, object_type, version, status, applied_by, details)
VALUES ($1, $2, $3, $4, NULLIF($5, ''), $6, $7, $8, $9)
ON CONFLICT (org_id, ontology, migration_key) DO NOTHING`,
		orgID, apiName, m.Key, m.Type, m.ObjectType, m.Version, m.Status, m.AppliedBy, details)
	if err != nil {
		return false, err
	}
	return tag.RowsAffected() == 1, nil
}

// UpdateMigrationDetails replaces the details of a recorded migration (filled in after it ran).
func (s *Store) UpdateMigrationDetails(ctx context.Context, tx DB, apiName, key string, details map[string]any) error {
	orgID := tenant.OrgFrom(ctx)
	raw, err := json.Marshal(details)
	if err != nil {
		return err
	}
	_, err = tx.Exec(ctx, `UPDATE oms.applied_migration SET details = $4 WHERE org_id = $1 AND ontology = $2 AND migration_key = $3`,
		orgID, apiName, key, raw)
	return err
}

// ListMigrations returns the recorded migrations, newest first. With afterVersion > 0 only those
// recorded by later versions are returned.
func (s *Store) ListMigrations(ctx context.Context, apiName string, afterVersion int64) ([]AppliedMigration, error) {
	orgID := tenant.OrgFrom(ctx)
	rows, err := s.db.Query(ctx, `
SELECT migration_key, kind, COALESCE(object_type, ''), version, status, applied_by, applied_at, details
FROM oms.applied_migration WHERE org_id = $1 AND ontology = $2 AND version > $3
ORDER BY version DESC, applied_at DESC, migration_key`, orgID, apiName, afterVersion)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []AppliedMigration{}
	for rows.Next() {
		var m AppliedMigration
		var details []byte
		if err := rows.Scan(&m.Key, &m.Type, &m.ObjectType, &m.Version, &m.Status, &m.AppliedBy, &m.AppliedAt, &details); err != nil {
			return nil, err
		}
		if len(details) > 0 {
			_ = json.Unmarshal(details, &m.Details)
		}
		out = append(out, m)
	}
	return out, rows.Err()
}

// MissingActiveServicePrincipals returns the sorted subset of principalIDs that do not correspond
// to an ACTIVE SERVICE user in iam.user within the caller's current organization (Rule ES001).
func (s *Store) MissingActiveServicePrincipals(ctx context.Context, principalIDs []string) ([]string, error) {
	if s == nil || s.db == nil || len(principalIDs) == 0 {
		return nil, nil
	}
	orgID := tenant.OrgFrom(ctx)
	clean := make([]string, 0, len(principalIDs))
	seen := make(map[string]bool, len(principalIDs))
	for _, id := range principalIDs {
		id = strings.TrimSpace(id)
		if id != "" && !seen[id] {
			seen[id] = true
			clean = append(clean, id)
		}
	}
	if len(clean) == 0 {
		return nil, nil
	}
	rows, err := s.db.Query(ctx, `
SELECT id, username
FROM iam."user"
WHERE org_id = $1 AND kind = 'SERVICE' AND status = 'ACTIVE' AND (username = ANY($2::text[]) OR id = ANY($2::text[]))`,
		orgID, clean)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	found := map[string]bool{}
	for rows.Next() {
		var id, username string
		if err := rows.Scan(&id, &username); err != nil {
			return nil, err
		}
		found[id] = true
		found[username] = true
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	var missing []string
	for _, id := range clean {
		if !found[id] {
			missing = append(missing, id)
		}
	}
	sort.Strings(missing)
	return missing, nil
}
