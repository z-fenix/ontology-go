package objstore

import (
	"context"
	"errors"
	"fmt"
	"iter"
	"slices"

	"github.com/jackc/pgx/v5"
)

// syncChunk is how many objects a sync writes to the database at a time.
const syncChunk = 1000

// rowWrite is a statement that writes one object.
type rowWrite struct {
	pk   string
	sql  string
	args []any
}

// writeRows sends the statements to the database together, which takes one round trip instead of one each, and
// reports which of them wrote their object. They run in the given order. An error names the object it is about.
func writeRows(ctx context.Context, tx DB, typ string, writes []rowWrite) ([]bool, error) {
	if len(writes) == 0 {
		return nil, nil
	}
	batch := &pgx.Batch{}
	for _, w := range writes {
		batch.Queue(w.sql, w.args...)
	}
	res := tx.SendBatch(ctx, batch)
	defer res.Close()
	written := make([]bool, len(writes))
	for i, w := range writes {
		tag, err := res.Exec()
		if unsent := (pgx.ErrPreprocessingBatch{}); errors.As(err, &unsent) { // not necessarily about this object
			return nil, fmt.Errorf("%s: %w", typ, err)
		}
		if err != nil {
			return nil, fmt.Errorf("%s/%s: %w", typ, w.pk, err)
		}
		written[i] = tag.RowsAffected() > 0
	}
	return written, res.Close()
}

// distinctChunks splits rows into chunks of at most n in which no object occurs twice, so that the rows of a chunk
// do not depend on each other.
func distinctChunks(rows []SourceRow, n int) iter.Seq[[]SourceRow] {
	return func(yield func([]SourceRow) bool) {
		start, seen := 0, map[string]bool{}
		for i, r := range rows {
			if i-start == n || r.PK != "" && seen[r.PK] {
				if !yield(rows[start:i]) {
					return
				}
				start = i
				clear(seen)
			}
			seen[r.PK] = true
		}
		if start < len(rows) {
			yield(rows[start:])
		}
	}
}

// changeLog collects what a sync has to record about the objects it wrote: their history, and the events that tell
// others about the change.
type changeLog struct {
	snapshots []ObjectSnapshot
	events    []objectEvent
}

// write records the changes in the order in which they were added, and empties the log. It holds each object once.
func (l *changeLog) write(ctx context.Context, tx DB, typ string, opts SyncOptions) error {
	if err := recordSnapshots(ctx, tx, l.snapshots); err != nil {
		return fmt.Errorf("record history of %s: %w", typ, err)
	}
	insert := insertOutbox
	if opts.HoldEvents {
		insert = insertHeldEvents
	}
	for part := range slices.Chunk(l.events, syncChunk) {
		if err := insertEvents(ctx, tx, insert, typ, part); err != nil {
			return fmt.Errorf("record change events of %s: %w", typ, err)
		}
	}
	*l = changeLog{}
	return nil
}
