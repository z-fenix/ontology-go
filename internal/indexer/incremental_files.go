package indexer

import (
	"context"
	"errors"
	"slices"

	"github.com/jackc/pgx/v5"

	"github.com/acme/ontology/internal/objstore"
	"github.com/acme/ontology/internal/spec"
	"github.com/acme/ontology/internal/tenant"
)

// ErrNoFiles means that a datasource with syncMode incremental_files has a connector that does not read files.
var ErrNoFiles = errors.New("syncMode incremental_files needs an s3_parquet or sftp connector")

// syncFiles synchronizes a datasource that consists of files. A full sync reads all of them, holds their rows in memory,
// and deletes the objects that none has any more. The runs in between only read the files that are new or have changed, one at a time.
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
	opts := objstore.SyncOptions{EmitOutbox: true, InitialSync: initialSync, SourceID: p.sourceID, TrackSourceTS: src.rowsAreDated(p)}

	if full {
		rows, err := set.readAll(ctx)
		set.close()
		if err != nil {
			return mode, stats, err
		}
		// The fingerprints are from before the first file was read, so the next run reads what has changed since then.
		files := set.files
		if cur.fullAfterPK != "" {
			// This run only reads the rows after the interruption. What is new since then may have rows before it.
			files = slices.DeleteFunc(slices.Clone(files), func(f sourceFile) bool { return !upToDate(f) })
		}
		stats, err = ix.fullSync(ctx, ont, p, loadedSource{q, rows}, source, cur, opts, func(ctx context.Context, tx pgx.Tx) error {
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

// syncFile writes the rows of a file and then notes that this has been done.
func (ix *Indexer) syncFile(ctx context.Context, ont *spec.CompiledOntology, p *sourcePlan, set *fileSet, manifest fileManifest, f sourceFile,
	opts objstore.SyncOptions) (total objstore.SyncStats, err error) {
	rows, err := set.read(ctx, &f)
	if err != nil {
		return total, err
	}
	for batch := 0; ; batch++ {
		n := min(ix.batch(), len(rows))
		last := n == len(rows)
		st, err := ix.writeBatch(ctx, ont, p.ot.APIName, rows[:n], opts, ix.writers(n, batch), func(ctx context.Context, tx pgx.Tx) error {
			if !last {
				return nil
			}
			return manifest.add(ctx, tx, f)
		})
		total.Add(st)
		if err != nil || last {
			return total, err
		}
		rows = rows[n:]
	}
}
