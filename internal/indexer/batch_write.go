package indexer

import (
	"context"
	"hash/fnv"
	"sync"

	"github.com/jackc/pgx/v5"

	"github.com/acme/ontology/internal/objstore"
	"github.com/acme/ontology/internal/spec"
)

const (
	// DefaultWriteConcurrency is how many transactions write a batch at the same time.
	DefaultWriteConcurrency = 4
	// minRowsPerWriter is the least number of rows that are worth a transaction of their own.
	minRowsPerWriter = 100
	// backlogBatches is how many full batches in a row count as a backlog.
	backlogBatches = 5
)

// writers returns how many transactions write a batch of rows. fullBatches is the number of batches before it that
// left more to read: while a backlog lasts, MaxWriteConcurrency applies instead of WriteConcurrency.
func (ix *Indexer) writers(rows, fullBatches int) int {
	n := ix.WriteConcurrency
	if n <= 0 {
		n = DefaultWriteConcurrency
	}
	if fullBatches >= backlogBatches {
		switch {
		case ix.MaxWriteConcurrency > 0:
			n = max(n, ix.MaxWriteConcurrency)
		case n > 1: // somebody who asks for a single transaction gets one
			n *= 2
		}
	}
	return max(1, min(n, rows/minRowsPerWriter))
}

// writeBatch merges a batch of source rows and then lets finish record how far the source has been read.
//
// A single writer does both in one transaction. With several, each object belongs to one of them, and finish runs once
// all have committed. If the indexer is interrupted in between, the next run reads the batch again; the rows that were
// written the first time are unchanged then, so they give no new version and no second event.
func (ix *Indexer) writeBatch(ctx context.Context, ont *spec.CompiledOntology, typ string, rows []objstore.SourceRow,
	opts objstore.SyncOptions, writers int, finish func(context.Context, pgx.Tx) error) (objstore.SyncStats, error) {
	var total objstore.SyncStats
	if writers <= 1 {
		err := ix.write(ctx, func(tx pgx.Tx) (err error) {
			if total, err = ix.Store.UpsertFromSourceWith(ctx, tx, ont, typ, rows, opts); err != nil {
				return err
			}
			if finish == nil {
				return nil
			}
			return finish(ctx, tx)
		})
		if err != nil {
			return objstore.SyncStats{}, err
		}
		return total, nil
	}

	parts := splitByObject(rows, writers)
	written := make([]objstore.SyncStats, len(parts))
	wctx, stop := context.WithCancelCause(ctx)
	defer stop(nil)
	var wg sync.WaitGroup
	for i, part := range parts {
		wg.Go(func() {
			var st objstore.SyncStats
			err := ix.write(wctx, func(tx pgx.Tx) (err error) {
				st, err = ix.Store.UpsertFromSourceWith(wctx, tx, ont, typ, part, opts)
				return err
			})
			if err != nil {
				stop(err) // the first error ends the others
				return
			}
			written[i] = st
		})
	}
	wg.Wait()
	for _, st := range written { // also when another part failed: these have committed
		total.Add(st)
	}
	if err := context.Cause(wctx); err != nil {
		return total, err
	}
	if finish == nil {
		return total, nil
	}
	return total, ix.write(ctx, func(tx pgx.Tx) error { return finish(ctx, tx) })
}

// splitByObject distributes rows over at most n parts. All rows of an object go to the same part, in their order.
func splitByObject(rows []objstore.SourceRow, n int) [][]objstore.SourceRow {
	parts := make([][]objstore.SourceRow, n)
	for _, r := range rows {
		h := fnv.New32a()
		h.Write([]byte(r.PK))
		i := h.Sum32() % uint32(n)
		parts[i] = append(parts[i], r)
	}
	out := parts[:0]
	for _, part := range parts {
		if len(part) > 0 {
			out = append(out, part)
		}
	}
	return out
}
