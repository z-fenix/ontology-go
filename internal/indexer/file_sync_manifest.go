package indexer

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"slices"
	"strings"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/acme/ontology/internal/objstore"
	"github.com/acme/ontology/internal/spec"
	"github.com/acme/ontology/internal/tenant"
)

// sourceFile is a file of a datasource.
type sourceFile struct {
	key         string
	size        int64
	fingerprint string // see fileFingerprint
	rows        int    // once it has been read
}

// fileSet is what a source has for a datasource at one moment.
type fileSet struct {
	files  []sourceFile // in the order in which they are to be read
	stream func(ctx context.Context, f *sourceFile, batchSize int, onBatch func([]objstore.SourceRow) error) error
	load   func(ctx context.Context, f sourceFile) ([]objstore.SourceRow, error)
	close  func()
}

// streamFile reads a single file in bounded chunks of at most batchSize rows without holding the full
// datasource in memory, updating f.rows with the number of rows yielded.
func (s *fileSet) streamFile(ctx context.Context, f *sourceFile, batchSize int, onBatch func([]objstore.SourceRow) error) error {
	if batchSize <= 0 {
		batchSize = 5000
	}
	if s.stream != nil {
		f.rows = 0
		return s.stream(ctx, f, batchSize, func(batch []objstore.SourceRow) error {
			f.rows += len(batch)
			return onBatch(batch)
		})
	}
	rows, err := s.load(ctx, *f)
	if err != nil {
		return err
	}
	f.rows = len(rows)
	slices.SortFunc(rows, byKey)
	for len(rows) > 0 {
		n := min(batchSize, len(rows))
		if err := onBatch(rows[:n]); err != nil {
			return err
		}
		rows = rows[n:]
	}
	return nil
}

func byKey(a, b objstore.SourceRow) int { return strings.Compare(a.PK, b.PK) }

// FileSource is a RowSource that consists of files (S3 Parquet and SFTP). The sync mode incremental_files needs one.
type FileSource interface {
	RowSource
	openFiles(ctx context.Context, p *sourcePlan) (*fileSet, error)
	// rowsAreDated reports whether a row says itself how old it is, instead of being as old as the sync.
	rowsAreDated(p *sourcePlan) bool
}

// fileFingerprint tells whether a file has to be read. It changes with the content of the file, for which version
// stands, and with the columns that the datasource takes from it.
func fileFingerprint(p *sourcePlan, size int64, version string) string {
	type mapped struct {
		Property, Column string
		Type             spec.TypeRef
	}
	columns := make([]mapped, len(p.columns))
	for i, c := range p.columns {
		columns[i] = mapped{c.prop, c.col, p.ot.Properties[c.prop].Type}
	}
	data, _ := json.Marshal([]any{size, version, p.pkCol, p.tsCol, columns})
	sum := sha256.Sum256(data)
	return "sha256:" + hex.EncodeToString(sum[:])
}

// fileManifest lists the files that the objects of a datasource contain. A file is only added after its rows have been
// written. Thus an interruption leads to reading a file again, but never to leaving one out.
type fileManifest struct {
	ontology, objectType, sourceID, connector string
}

func manifestOf(ont *spec.CompiledOntology, p *sourcePlan) fileManifest {
	return fileManifest{ont.APIName, p.ot.APIName, p.sourceID, p.ds.Connector}
}

// fingerprints returns those of the files by their keys.
func (m fileManifest) fingerprints(ctx context.Context, db *pgxpool.Pool) (map[string]string, error) {
	rows, err := db.Query(ctx, `
SELECT file_key, fingerprint FROM indexer.file_sync_manifest
WHERE org_id = $1 AND ontology = $2 AND object_type = $3 AND source_id = $4 AND connector_name = $5`,
		tenant.OrgFrom(ctx), m.ontology, m.objectType, m.sourceID, m.connector)
	if err != nil {
		return nil, fmt.Errorf("load the file sync manifest: %w", err)
	}
	out := map[string]string{}
	var key, fingerprint string
	if _, err := pgx.ForEachRow(rows, []any{&key, &fingerprint}, func() error {
		out[key] = fingerprint
		return nil
	}); err != nil {
		return nil, fmt.Errorf("load the file sync manifest: %w", err)
	}
	return out, nil
}

// add notes that the rows of files have been written.
func (m fileManifest) add(ctx context.Context, tx pgx.Tx, files ...sourceFile) error {
	keys, fingerprints := make([]string, len(files)), make([]string, len(files))
	sizes, rows := make([]int64, len(files)), make([]int64, len(files))
	for i, f := range files {
		keys[i], fingerprints[i], sizes[i], rows[i] = f.key, f.fingerprint, f.size, int64(f.rows)
	}
	_, err := tx.Exec(ctx, `
INSERT INTO indexer.file_sync_manifest
  (org_id, ontology, object_type, source_id, connector_name, file_key, file_size, fingerprint, row_count, synced_at)
SELECT $1, $2, $3, $4, $5, f.key, f.size, f.fingerprint, f.rows, now()
FROM unnest($6::text[], $7::bigint[], $8::text[], $9::bigint[]) AS f(key, size, fingerprint, rows)
ON CONFLICT (org_id, ontology, object_type, source_id, connector_name, file_key) DO UPDATE SET
  file_size = EXCLUDED.file_size, fingerprint = EXCLUDED.fingerprint, row_count = EXCLUDED.row_count, synced_at = EXCLUDED.synced_at`,
		tenant.OrgFrom(ctx), m.ontology, m.objectType, m.sourceID, m.connector, keys, sizes, fingerprints, rows)
	if err != nil {
		return fmt.Errorf("update the file sync manifest: %w", err)
	}
	return nil
}

// retain removes every file that is not among files, also those of a connector that the datasource had before.
func (m fileManifest) retain(ctx context.Context, tx pgx.Tx, files []sourceFile) error {
	keys := make([]string, len(files))
	for i, f := range files {
		keys[i] = f.key
	}
	_, err := tx.Exec(ctx, `
DELETE FROM indexer.file_sync_manifest
WHERE org_id = $1 AND ontology = $2 AND object_type = $3 AND source_id = $4 AND (connector_name <> $5 OR file_key <> ALL($6::text[]))`,
		tenant.OrgFrom(ctx), m.ontology, m.objectType, m.sourceID, m.connector, keys)
	if err != nil {
		return fmt.Errorf("update the file sync manifest: %w", err)
	}
	return nil
}
