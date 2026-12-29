package iam

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/acme/ontology/internal/authz"
	"github.com/acme/ontology/internal/platform/metrics"
)

// tupleBatch is how many tuples are in doubt at a time.
const tupleBatch = 1000

// tupleSync makes OpenFGA have the tuples that follow from the tables of IAM: it writes the missing ones and deletes
// those that it wrote earlier and that no longer follow. Tuples that are not on record are left alone.
type tupleSync struct {
	record TupleRecord
	// wanted returns every tuple that follows from the tables, by store. It must fail rather than leave some out,
	// because those would be deleted.
	wanted func(context.Context) (map[string][]authz.Tuple, error)
	// write sends tuples to a store.
	write  func(ctx context.Context, store string, writes, deletes []authz.Tuple) error
	stores []string
	// changed is called after OpenFGA has got something.
	changed func(context.Context)
	// nowRefused is called with wanted tuples that OpenFGA refused for the first time since this process started.
	nowRefused func(ctx context.Context, store string, tuples []authz.Tuple)

	turn chan struct{} // held by the one that syncs, so that a process never waits with more than one connection
	// behind is set while the tables may have changes that the last sync did not see.
	behind atomic.Bool
	// refused are the wanted tuples that OpenFGA refused, by store. The maps in it are never changed, only replaced.
	refused   map[string]map[authz.Tuple]bool
	refusedMu sync.Mutex
}

// syncedTuples is what a sync changed. OpenFGA has all other wanted tuples too, except for the refused ones: they do not
// fit its authorization model, and trying again does not help. Whoever deletes something because the wanted tuples
// replace it must check that none was refused.
type syncedTuples struct{ Written, Deleted, Refused int }

// lock waits until nobody else changes tuples, neither in this process nor in another replica.
func (s *tupleSync) lock(ctx context.Context) (record LockedTupleRecord, unlock func(), err error) {
	select {
	case s.turn <- struct{}{}:
	case <-ctx.Done():
		return nil, nil, fmt.Errorf("wait for another sync: %w", ctx.Err())
	}
	if record, err = s.record.Lock(ctx); err != nil {
		<-s.turn
		return nil, nil, err
	}
	return record, func() { record.Release(); <-s.turn }, nil
}

// run compares and changes the tuples. With all set, it also writes those that are on record as written, which repairs
// a store that has lost some, and those that OpenFGA refused before, which helps after a change of its authorization
// model. It tries every store, so that one that cannot be reached does not keep the others back.
func (s *tupleSync) run(ctx context.Context, all bool) (done syncedTuples, err error) {
	s.behind.Store(true)
	record, unlock, err := s.lock(ctx)
	if err != nil {
		return done, err
	}
	defer unlock()

	s.behind.Store(false) // changes from here on set it again
	defer func() {
		if err != nil {
			s.behind.Store(true)
		}
	}()
	wanted, err := s.wanted(ctx)
	if err != nil {
		return done, fmt.Errorf("read groups, roles and grants: %w", err)
	}
	recorded, err := s.record.Load(ctx, s.stores)
	if err != nil {
		return done, err
	}
	var failed []error
	for _, store := range s.stores {
		writes, deletes := compareTuples(wanted[store], recorded[store], all)
		refused, known := map[authz.Tuple]bool{}, s.refusedBy(store)
		if !all {
			writes = slices.DeleteFunc(writes, func(t authz.Tuple) bool {
				if known[t] {
					refused[t] = true
				}
				return refused[t]
			})
		}
		// Deletions first: they are the ones that must not wait.
		n, err := s.apply(ctx, record, store, nil, deletes, nil)
		done.Deleted += n
		if err == nil {
			n, err = s.apply(ctx, record, store, writes, nil, refused)
			done.Written += n
		}
		done.Refused += len(refused)
		s.reportRefused(ctx, store, refused)
		if err != nil {
			failed = append(failed, fmt.Errorf("OpenFGA store %s: %w", store, err))
		}
	}
	if done.Written+done.Deleted > 0 && s.changed != nil {
		s.changed(ctx)
	}
	return done, errors.Join(failed...)
}

// compareTuples returns what to write and to delete. Unconfirmed tuples may or may not be there, so they are always
// among the two.
func compareTuples(wanted []authz.Tuple, recorded map[authz.Tuple]bool, all bool) (writes, deletes []authz.Tuple) {
	want := make(map[authz.Tuple]bool, len(wanted))
	for _, t := range wanted {
		if want[t] {
			continue
		}
		want[t] = true
		if all || !recorded[t] {
			writes = append(writes, t)
		}
	}
	for t := range recorded {
		if !want[t] {
			deletes = append(deletes, t)
		}
	}
	return writes, deletes
}

// apply writes or deletes tuples in batches and records them. Tuples that OpenFGA refuses to write are added to refused.
func (s *tupleSync) apply(ctx context.Context, record LockedTupleRecord, store string, writes, deletes []authz.Tuple, refused map[authz.Tuple]bool) (n int, err error) {
	for tuples := range slices.Chunk(slices.Concat(writes, deletes), tupleBatch) {
		if err := record.Doubt(ctx, store, tuples); err != nil {
			return n, err
		}
		written, deleted := tuples, []authz.Tuple(nil)
		var no []authz.Tuple
		if len(deletes) > 0 {
			written, deleted = nil, tuples
			err = s.write(ctx, store, nil, deleted)
		} else {
			written, no, err = s.writeValid(ctx, store, tuples)
		}
		if err != nil {
			return n, err
		}
		if err := record.Confirm(ctx, store, written, slices.Concat(deleted, no)); err != nil {
			// The lock may be lost and another replica at work, which has to look at these tuples again.
			ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
			defer cancel()
			return n, errors.Join(err, s.record.Doubt(ctx, store, tuples))
		}
		n += len(written) + len(deleted)
		for _, t := range no {
			refused[t] = true
		}
	}
	return n, nil
}

// writeValid writes tuples and returns those that OpenFGA refuses, because the authorization model has no such type or
// relation. OpenFGA refuses a request as a whole, but one bad grant must not cost everybody else their rights.
func (s *tupleSync) writeValid(ctx context.Context, store string, tuples []authz.Tuple) (written, refused []authz.Tuple, err error) {
	err = s.write(ctx, store, tuples, nil)
	switch {
	case err == nil:
		return tuples, nil, nil
	case !errors.Is(err, authz.ErrInvalidTuple):
		return nil, nil, err
	case len(tuples) == 1:
		return nil, tuples, nil
	}
	for half := range slices.Chunk(tuples, (len(tuples)+1)/2) {
		w, r, err := s.writeValid(ctx, store, half)
		written, refused = append(written, w...), append(refused, r...)
		if err != nil {
			return written, refused, err
		}
	}
	return written, refused, nil
}

// refusedBy returns the wanted tuples that a store has refused.
func (s *tupleSync) refusedBy(store string) map[authz.Tuple]bool {
	s.refusedMu.Lock()
	defer s.refusedMu.Unlock()
	return s.refused[store]
}

// reportRefused remembers and counts the refused tuples of a store, and reports the new ones.
func (s *tupleSync) reportRefused(ctx context.Context, store string, refused map[authz.Tuple]bool) {
	if len(refused) > 0 {
		metrics.CountFGASyncError("iam_refused")
	}
	var added []authz.Tuple
	known := s.refusedBy(store)
	for t := range refused {
		if !known[t] {
			added = append(added, t)
		}
	}
	slices.SortFunc(added, compareTuple)
	for _, t := range added {
		slog.ErrorContext(ctx, "iam: OpenFGA refuses this right; after a change of the authorization model, run POST /api/v1/iam/fga/sync",
			"store", store, "user", t.User, "relation", t.Relation, "object", t.Object, "reason", refusalReason(t))
	}
	if len(added) > 0 && s.nowRefused != nil {
		s.nowRefused(ctx, store, added)
	}
	s.refusedMu.Lock()
	defer s.refusedMu.Unlock()
	if s.refused == nil {
		s.refused = map[string]map[authz.Tuple]bool{}
	}
	s.refused[store] = refused
}

// keepUp runs a sync at once, then every interval, and after a failure every retry until it succeeds. It calls caughtUp
// after each one that changed something: a change in the tables is normally carried over by whoever made it.
func (s *tupleSync) keepUp(ctx context.Context, retry, interval time.Duration, caughtUp func(context.Context, syncedTuples)) {
	var last time.Time
	for {
		pending, err := s.record.Unconfirmed(ctx, s.stores)
		if err != nil || pending > 0 || s.behind.Load() || time.Since(last) >= interval {
			if done, err := s.run(ctx, false); err == nil {
				last = time.Now()
				if done.Written+done.Deleted > 0 {
					caughtUp(ctx, done)
				}
			} else if ctx.Err() == nil {
				metrics.CountFGASyncError("iam")
				slog.ErrorContext(ctx, "iam: OpenFGA does not have all changes of groups, roles and grants yet; trying again", "err", err)
			}
		}
		select {
		case <-ctx.Done():
			return
		case <-time.After(retry):
		}
	}
}

// deleteByHand calls del, with which an administrator deletes tuples. Those that IAM wrote are in doubt afterwards, so
// that the next sync finds them: it writes the ones again that still follow from the tables.
func (s *tupleSync) deleteByHand(ctx context.Context, tuples []authz.Tuple, del func(context.Context) error) error {
	record, unlock, err := s.lock(ctx)
	if err != nil {
		return err
	}
	defer unlock()
	recorded, err := s.record.Load(ctx, s.stores)
	if err != nil {
		return err
	}
	for _, store := range s.stores {
		var own []authz.Tuple
		for _, t := range tuples {
			if _, ok := recorded[store][t]; ok && !slices.Contains(own, t) {
				own = append(own, t)
			}
		}
		if err := record.Doubt(ctx, store, own); err != nil {
			return err
		}
	}
	return del(ctx)
}

// kindsOfTuples are the object types that IAM writes tuples for, and their relations (none means all). A store of
// ONTO_FGA_STORES gets only the members of groups.
var kindsOfTuples = map[string][]string{
	"group":        {"member", "parent"},
	"role":         {"assignee"},
	"organization": nil,
	"application":  nil,
	"ontology":     nil,
	"resource":     nil,
}

// UnrecordedTuple is one in OpenFGA that looks like those of IAM, but does not follow from its tables and is not on
// record. An administrator wrote it by hand, or it is left over from a removal before there was a record.
type UnrecordedTuple struct {
	authz.Tuple
	Store string `json:"store"`
}

// unrecorded lists the tuples of the kinds that IAM writes that are neither wanted nor on record.
func (s *tupleSync) unrecorded(ctx context.Context, primary string, each func(ctx context.Context, store, objectType string, fn func(authz.Tuple)) error) ([]UnrecordedTuple, error) {
	recorded, err := s.record.Load(ctx, s.stores)
	if err != nil {
		return nil, err
	}
	wanted, err := s.wanted(ctx)
	if err != nil {
		return nil, err
	}
	out := []UnrecordedTuple{}
	for _, store := range s.stores {
		known := recorded[store]
		if known == nil {
			known = map[authz.Tuple]bool{}
		}
		for _, t := range wanted[store] {
			known[t] = true
		}
		for _, typ := range slices.Sorted(maps.Keys(kindsOfTuples)) {
			relations := kindsOfTuples[typ]
			if store != primary {
				if typ != "group" {
					continue
				}
				relations = []string{"member"}
			}
			if err := each(ctx, store, typ, func(t authz.Tuple) {
				if _, ok := known[t]; !ok && (relations == nil || slices.Contains(relations, t.Relation)) {
					out = append(out, UnrecordedTuple{Tuple: t, Store: store})
				}
			}); err != nil {
				return nil, fmt.Errorf("OpenFGA store %s: %w", store, err)
			}
		}
	}
	slices.SortFunc(out, func(a, b UnrecordedTuple) int {
		return cmp.Or(strings.Compare(a.Store, b.Store), compareTuple(a.Tuple, b.Tuple))
	})
	return out, nil
}
