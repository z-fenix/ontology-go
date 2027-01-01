package indexer

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/acme/ontology/internal/objstore"
	"github.com/acme/ontology/internal/spec"
	"github.com/acme/ontology/internal/tenant"
)

// ErrNoFiles means that a datasource with syncMode incremental_files has a connector that does not read files.
var ErrNoFiles = errors.New("syncMode incremental_files needs an s3_parquet or sftp connector")

// syncFiles synchronizes a datasource that consists of files.
// A full sync streams each file one at a time in bounded batches (default 5,000 rows) into PostgreSQL
// indexer.file_reconcile_stage to resolve cross-file duplicate PKs out-of-core, then reconciles in
// resumable 5,000-row chunks against obj.* and indexer.sync_epoch_pk before calling MarkMissingNotInEpochWith.
// Incremental runs only stream files that are new or have changed, one at a time.
func (ix *Indexer) syncFiles(ctx context.Context, ont *spec.CompiledOntology, p *sourcePlan, q RowSource, source string, cur cursor,
	full, initialSync bool) (mode string, stats objstore.SyncStats, err error) {
	mode = string(spec.DatasourceSyncModeIncrementalFiles)
	if full {
		mode = "full"
	}
	src, ok := q.(FileSource)
	if !ok {
		return mode, stats, ErrNoFiles
	}
	manifest := manifestOf(ont, p)
	known, err := manifest.fingerprints(ctx, ix.DB)
	if err != nil {
		return mode, stats, err
	}
	set, err := src.openFiles(ctx, p)
	if err != nil {
		return mode, stats, err
	}
	upToDate := func(f sourceFile) bool { return known[f.key] == f.fingerprint }
	// Files may arrive in any order. The newest row of an object counts, as in a full sync.
	dated := src.rowsAreDated(p)
	opts := objstore.SyncOptions{EmitOutbox: true, InitialSync: initialSync, SourceID: p.sourceID, TrackSourceTS: dated}

	if full {
		orgID := tenant.OrgFrom(ctx)
		targetEpoch := cur.fullEpoch + 1
		if cur.fullAfterPK != "" && cur.fullEpoch > 0 {
			targetEpoch = cur.fullEpoch
		}
		if err := ix.write(ctx, func(tx pgx.Tx) error {
			_, err := tx.Exec(ctx, `
DELETE FROM indexer.file_reconcile_stage
WHERE org_id = $1 AND ontology = $2 AND source = $3 AND epoch = $4`,
				orgID, ont.APIName, source, targetEpoch)
			return err
		}); err != nil {
			set.close()
			return mode, stats, fmt.Errorf("reset file reconcile stage: %w", err)
		}

		batchSize := ix.fullBatch()
		for i := range set.files {
			if err := set.streamFile(ctx, &set.files[i], batchSize, func(batch []objstore.SourceRow) error {
				return ix.stageFileRows(ctx, orgID, ont.APIName, source, targetEpoch, dated, batch)
			}); err != nil {
				set.close()
				return mode, stats, err
			}
		}
		set.close()

		// The fingerprints are from before the first file was read, so the next run reads what has changed since then.
		files := set.files
		if cur.fullAfterPK != "" {
			// This run only reads the rows after the interruption. What is new since then may have rows before it.
			files = slices.DeleteFunc(slices.Clone(files), func(f sourceFile) bool { return !upToDate(f) })
		}
		staged := &stagedFileRowSource{
			RowSource: q,
			db:        ix.DB,
			orgID:     orgID,
			ontology:  ont.APIName,
			source:    source,
			epoch:     targetEpoch,
		}
		stats, err = ix.fullSync(ctx, ont, p, staged, source, cur, opts, func(ctx context.Context, tx pgx.Tx) error {
			if _, err := tx.Exec(ctx, `
DELETE FROM indexer.file_reconcile_stage
WHERE org_id = $1 AND ontology = $2 AND source = $3 AND epoch <= $4`,
				orgID, ont.APIName, source, targetEpoch); err != nil {
				return err
			}
			if err := manifest.retain(ctx, tx, files); err != nil {
				return err
			}
			return manifest.add(ctx, tx, files...)
		})
		return mode, stats, err
	}

	defer set.close()
	opts.SkipOlder = opts.TrackSourceTS
	for _, f := range set.files {
		if upToDate(f) {
			continue
		}
		st, err := ix.syncFile(ctx, ont, p, set, manifest, f, opts)
		stats.Add(st)
		if err != nil {
			return mode, stats, err
		}
	}
	for _, f := range set.files {
		delete(known, f.key)
	}
	err = ix.write(ctx, func(tx pgx.Tx) error {
		if len(known) > 0 { // files that are gone; one may come back as it was after a full sync has deleted its objects
			if err := manifest.retain(ctx, tx, set.files); err != nil {
				return err
			}
		}
		_, err := tx.Exec(ctx, `UPDATE indexer.sync_state SET runs_since_full_sync = runs_since_full_sync + 1
WHERE org_id = $1 AND ontology = $2 AND source = $3`, tenant.OrgFrom(ctx), ont.APIName, source)
		return err
	})
	return mode, stats, err
}

func (ix *Indexer) stageFileRows(ctx context.Context, orgID, ontology, source string, epoch int64, dated bool, batch []objstore.SourceRow) error {
	if len(batch) == 0 {
		return nil
	}
	// Deduplicate within the batch so PostgreSQL ON CONFLICT does not see the same PK twice in one INSERT.
	dedup := make(map[string]objstore.SourceRow, len(batch))
	for _, r := range batch {
		if prev, ok := dedup[r.PK]; !ok || !dated || !r.TS.Before(prev.TS) {
			dedup[r.PK] = r
		}
	}
	pks := make([]string, 0, len(dedup))
	tsList := make([]time.Time, 0, len(dedup))
	propsList := make([]string, 0, len(dedup))
	for _, r := range dedup {
		raw, err := json.Marshal(r.Props)
		if err != nil {
			return fmt.Errorf("encode staged props for %q: %w", r.PK, err)
		}
		pks = append(pks, r.PK)
		ts := r.TS.UTC()
		if ts.IsZero() {
			ts = time.Unix(0, 0).UTC()
		}
		tsList = append(tsList, ts)
		propsList = append(propsList, string(raw))
	}
	return ix.write(ctx, func(tx pgx.Tx) error {
		_, err := tx.Exec(ctx, `
INSERT INTO indexer.file_reconcile_stage (org_id, ontology, source, epoch, pk, row_ts, props)
SELECT $1, $2, $3, $4, s.pk, s.row_ts, s.props::jsonb
FROM unnest($5::text[], $6::timestamptz[], $7::text[]) AS s(pk, row_ts, props)
ON CONFLICT (org_id, ontology, source, epoch, pk) DO UPDATE SET
  row_ts = EXCLUDED.row_ts,
  props = EXCLUDED.props
WHERE NOT $8 OR EXCLUDED.row_ts >= indexer.file_reconcile_stage.row_ts`,
			orgID, ontology, source, epoch, pks, tsList, propsList, dated)
		return err
	})
}

// stagedFileRowSource reads reconciled rows in primary-key text order from indexer.file_reconcile_stage.
type stagedFileRowSource struct {
	RowSource
	db       *pgxpool.Pool
	orgID    string
	ontology string
	source   string
	epoch    int64
}

func (s *stagedFileRowSource) ReadPage(ctx context.Context, p *sourcePlan, afterPK string, limit int) ([]objstore.SourceRow, error) {
	if limit <= 0 {
		limit = 5000
	}
	propBase := make(map[string]spec.BaseType, len(p.columns))
	for _, c := range p.columns {
		propBase[c.prop] = c.base
	}
	var out []objstore.SourceRow
	err := tenant.WithReadTx(ctx, s.db, func(tx pgx.Tx) error {
		rows, err := tx.Query(ctx, `
SELECT pk, row_ts, props
FROM indexer.file_reconcile_stage
WHERE org_id = $1 AND ontology = $2 AND source = $3 AND epoch = $4 AND pk > $5
ORDER BY pk ASC
LIMIT $6`, s.orgID, s.ontology, s.source, s.epoch, afterPK, limit)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var pk string
			var rowTS time.Time
			var propsRaw []byte
			if err := rows.Scan(&pk, &rowTS, &propsRaw); err != nil {
				return err
			}
			rawMap := map[string]any{}
			if len(propsRaw) > 0 {
				dec := json.NewDecoder(bytes.NewReader(propsRaw))
				dec.UseNumber()
				if err := dec.Decode(&rawMap); err != nil {
					return fmt.Errorf("decode staged row %q: %w", pk, err)
				}
			}
			props := make(map[string]any, len(rawMap))
			for k, v := range rawMap {
				if base, ok := propBase[k]; ok {
					nv, nerr := normalize(base, v)
					if nerr != nil {
						return fmt.Errorf("staged property %s: %w", k, nerr)
					}
					props[k] = nv
				} else {
					props[k] = v
				}
			}
			out = append(out, objstore.SourceRow{PK: pk, Props: props, TS: rowTS.UTC()})
		}
		return rows.Err()
	})
	return out, err
}

// syncFile streams the rows of one file in bounded batches and records the file in the manifest only
// after every batch has been written cleanly.
func (ix *Indexer) syncFile(ctx context.Context, ont *spec.CompiledOntology, p *sourcePlan, set *fileSet, manifest fileManifest, f sourceFile,
	opts objstore.SyncOptions) (total objstore.SyncStats, err error) {
	batchIdx := 0
	if err := set.streamFile(ctx, &f, ix.batch(), func(batch []objstore.SourceRow) error {
		if len(batch) == 0 {
			return nil
		}
		slices.SortFunc(batch, byKey)
		st, werr := ix.writeBatch(ctx, ont, p.ot.APIName, batch, opts, ix.writers(len(batch), batchIdx), nil)
		total.Add(st)
		batchIdx++
		return werr
	}); err != nil {
		return total, err
	}
	err = ix.write(ctx, func(tx pgx.Tx) error {
		return manifest.add(ctx, tx, f)
	})
	return total, err
}
