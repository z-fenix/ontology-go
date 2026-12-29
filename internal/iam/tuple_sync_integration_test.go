//go:build integration

package iam

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"net/http"
	"os"
	"slices"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/acme/ontology/internal/authz"
	"github.com/acme/ontology/internal/omsclient"
)

// syncFixture is an OpenFGA with two stores, and the tuples that the tables of IAM would lead to.
type syncFixture struct {
	fga         *authz.OpenFGA
	shared, own string

	mu     sync.Mutex
	wanted map[string][]authz.Tuple
	down   map[string]bool // stores that cannot be reached
	broken error           // what reading the tables ends with
}

func newSyncFixture(t *testing.T) *syncFixture {
	t.Helper()
	url := os.Getenv("ONTO_TEST_FGA_URL")
	if url == "" {
		t.Skip("ONTO_TEST_FGA_URL not set")
	}
	model, err := os.ReadFile("../../deploy/openfga/model.json")
	if err != nil {
		t.Fatal(err)
	}
	admin := &authz.Admin{APIURL: url}
	store := func(name string) (string, string) {
		s, _, err := admin.EnsureStore(t.Context(), name+"-"+RandomToken(6))
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() {
			req, _ := http.NewRequest(http.MethodDelete, url+"/stores/"+s.ID, nil)
			if resp, err := http.DefaultClient.Do(req); err == nil {
				resp.Body.Close()
			}
		})
		m, _, err := admin.EnsureModel(t.Context(), s.ID, model)
		if err != nil {
			t.Fatal(err)
		}
		return s.ID, m
	}
	f := &syncFixture{wanted: map[string][]authz.Tuple{}, down: map[string]bool{}}
	var sharedModel, ownModel string
	f.shared, sharedModel = store("tuple-sync-shared")
	f.own, ownModel = store("tuple-sync-own")
	f.fga = authz.NewOpenFGA(url, f.shared, sharedModel)
	f.fga.StoreOverrides, f.fga.ModelOverrides = map[string]string{"second": f.own}, map[string]string{"second": ownModel}
	return f
}

// replica is one iam-service that shares the tables, OpenFGA and the record with others.
func (f *syncFixture) replica(record TupleRecord) *tupleSync {
	return &tupleSync{
		record: record, stores: []string{f.shared, f.own}, turn: make(chan struct{}, 1),
		wanted: func(context.Context) (map[string][]authz.Tuple, error) {
			f.mu.Lock()
			defer f.mu.Unlock()
			out := map[string][]authz.Tuple{}
			for store, tuples := range f.wanted {
				out[store] = slices.Clone(tuples)
			}
			return out, f.broken
		},
		write: func(ctx context.Context, store string, writes, deletes []authz.Tuple) error {
			f.mu.Lock()
			down := f.down[store]
			f.mu.Unlock()
			if down {
				return authz.ErrUnavailable
			}
			return f.fga.WriteTuples(f.in(ctx, store), writes, deletes)
		},
	}
}

func (f *syncFixture) in(ctx context.Context, store string) context.Context {
	if store == f.own {
		return omsclient.WithOntology(ctx, "second")
	}
	return ctx
}

func (f *syncFixture) set(store string, tuples ...authz.Tuple) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.wanted[store] = tuples
}

func (f *syncFixture) reach(store string, ok bool) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.down[store] = !ok
}

// check compares a store with the tuples it should have.
func (f *syncFixture) check(t *testing.T, store string, want ...authz.Tuple) {
	t.Helper()
	have := map[authz.Tuple]bool{}
	if err := f.fga.EachTuple(t.Context(), store, func(tu authz.Tuple) { have[tu] = true }); err != nil {
		t.Fatal(err)
	}
	for _, w := range want {
		if !have[w] {
			t.Errorf("missing: %v", w)
		}
		delete(have, w)
	}
	for tu := range have {
		t.Errorf("should not be there: %v", tu)
	}
}

func memberOf(user, group string) authz.Tuple {
	return authz.Tuple{User: "user:" + user, Relation: "member", Object: "group:" + group}
}

// eachRecord runs a test with the record in PostgreSQL and with the one in memory.
func eachRecord(t *testing.T, test func(*testing.T, TupleRecord)) {
	t.Run("memory", func(t *testing.T) { test(t, NewMemTupleRecord()) })
	t.Run("PostgreSQL", func(t *testing.T) {
		dsn := os.Getenv("ONTO_TEST_DSN")
		if dsn == "" {
			t.Skip("ONTO_TEST_DSN not set")
		}
		pool, err := pgxpool.New(t.Context(), dsn)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(pool.Close)
		test(t, NewPGTupleRecord(pool))
	})
}

func TestIntegrationTupleSyncDeletesOnlyWhatItWrote(t *testing.T) {
	eachRecord(t, func(t *testing.T, record TupleRecord) {
		f := newSyncFixture(t)
		byHand := memberOf("guest", "hangar")
		if err := f.fga.WriteTuples(t.Context(), []authz.Tuple{byHand}, nil); err != nil {
			t.Fatal(err)
		}
		many := make([]authz.Tuple, 2*tupleBatch+1) // more than fits in one batch
		for i := range many {
			many[i] = memberOf(fmt.Sprintf("m%d", i), "hangar")
		}
		s := f.replica(record)
		f.set(f.shared, append(many, many[0])...)
		f.set(f.own, many[0], many[1])
		if done, err := s.run(t.Context(), false); err != nil || done.Written != len(many)+2 || done.Deleted != 0 {
			t.Fatalf("first sync: %+v, %v", done, err)
		}
		f.check(t, f.shared, append(slices.Clone(many), byHand)...)
		if done, err := s.run(t.Context(), false); err != nil || done != (syncedTuples{}) {
			t.Fatalf("nothing has changed, but: %+v, %v", done, err)
		}
		f.set(f.shared, many[0])
		f.set(f.own, many[0])
		if done, err := s.run(t.Context(), false); err != nil || done.Written != 0 || done.Deleted != len(many) {
			t.Fatalf("sync after removals: %+v, %v", done, err)
		}
		f.check(t, f.shared, many[0], byHand)
		f.check(t, f.own, many[0])
	})
}

func TestIntegrationTupleSyncAfterFailures(t *testing.T) {
	eachRecord(t, func(t *testing.T, record TupleRecord) {
		f := newSyncFixture(t)
		s := f.replica(record)
		mia, noa := memberOf("mia", "hangar"), memberOf("noa", "hangar")
		f.set(f.shared, mia)
		f.set(f.own, mia)
		if _, err := s.run(t.Context(), false); err != nil {
			t.Fatal(err)
		}

		// Without all tables, nothing may be taken for a removal.
		f.set(f.shared)
		f.broken = errors.New("connection reset")
		if _, err := s.run(t.Context(), false); !errors.Is(err, f.broken) {
			t.Fatalf("err = %v", err)
		}
		f.check(t, f.shared, mia)
		f.broken = nil

		// One store that cannot be reached does not keep the other one back. A new process knows what is missing.
		f.set(f.shared, noa)
		f.set(f.own, noa)
		f.reach(f.shared, false)
		if _, err := s.run(t.Context(), false); !errors.Is(err, authz.ErrUnavailable) {
			t.Fatalf("err = %v", err)
		}
		f.check(t, f.shared, mia)
		f.check(t, f.own, noa)
		if n, err := record.Unconfirmed(t.Context(), s.stores); err != nil || n != 1 {
			t.Errorf("%d unconfirmed, %v", n, err)
		}
		f.reach(f.shared, true)
		ctx, stop := context.WithCancel(t.Context())
		ended := make(chan struct{})
		var caughtUp atomic.Int32
		go func() {
			defer close(ended)
			f.replica(record).keepUp(ctx, 20*time.Millisecond, time.Hour, func(context.Context, syncedTuples) { caughtUp.Add(1) })
		}()
		for deadline := time.Now().Add(10 * time.Second); caughtUp.Load() == 0 && time.Now().Before(deadline); {
			time.Sleep(20 * time.Millisecond)
		}
		stop()
		<-ended
		f.check(t, f.shared, noa)
		if n := caughtUp.Load(); n != 1 {
			t.Errorf("reported %d times that it made up for changes", n)
		}

		// A store that lost its tuples gets them again.
		if err := f.fga.WriteTuples(t.Context(), nil, []authz.Tuple{noa}); err != nil {
			t.Fatal(err)
		}
		if _, err := s.run(t.Context(), true); err != nil {
			t.Fatal(err)
		}
		f.check(t, f.shared, noa)
	})
}

// A process may stop at any point. What it had begun is on record as unconfirmed.
func TestIntegrationTupleSyncSettlesWhatAnotherReplicaHadBegun(t *testing.T) {
	eachRecord(t, func(t *testing.T, record TupleRecord) {
		f := newSyncFixture(t)
		begun := memberOf("mia", "hangar")
		if err := record.Doubt(t.Context(), f.shared, []authz.Tuple{begun}); err != nil {
			t.Fatal(err)
		}
		if err := f.fga.WriteTuples(t.Context(), []authz.Tuple{begun}, nil); err != nil {
			t.Fatal(err)
		}
		if _, err := f.replica(record).run(t.Context(), false); err != nil { // mia has left in the meantime
			t.Fatal(err)
		}
		f.check(t, f.shared)
	})
}

// While one replica is about to write a membership, it is taken away and another replica syncs. The first one must not
// have the last word.
func TestIntegrationTupleSyncOfReplicasAtTheSameTime(t *testing.T) {
	eachRecord(t, func(t *testing.T, record TupleRecord) {
		f := newSyncFixture(t)
		f.set(f.shared, memberOf("mia", "hangar"))
		first, second := f.replica(record), f.replica(record)
		secondDone := make(chan error, 1)
		send, started := first.write, false
		first.write = func(ctx context.Context, store string, writes, deletes []authz.Tuple) error {
			if !started {
				started = true
				f.set(f.shared)
				go func() {
					_, err := second.run(t.Context(), false)
					secondDone <- err
				}()
				select {
				case err := <-secondDone:
					t.Error("the second replica did not wait")
					secondDone <- err
				case <-time.After(300 * time.Millisecond):
				}
			}
			return send(ctx, store, writes, deletes)
		}
		if _, err := first.run(t.Context(), false); err != nil {
			t.Fatal(err)
		}
		if err := <-secondDone; err != nil {
			t.Fatal(err)
		}
		f.check(t, f.shared)
	})
}

func TestIntegrationTupleSyncWithRightsThatTheModelDoesNotHave(t *testing.T) {
	f := newSyncFixture(t)
	record := NewMemTupleRecord()
	s := f.replica(record)
	bad := authz.Tuple{User: "user:mia", Relation: "superuser", Object: "ontology:mro"}
	var good []authz.Tuple
	for i := range 150 {
		good = append(good, memberOf(fmt.Sprintf("m%d", i), "hangar"))
	}
	f.set(f.shared, append(slices.Clone(good[:70]), append([]authz.Tuple{bad}, good[70:]...)...)...)
	if done, err := s.run(t.Context(), false); err != nil || done != (syncedTuples{Written: len(good), Refused: 1}) {
		t.Fatalf("sync = %+v, %v", done, err)
	}
	f.check(t, f.shared, good...)
	if got := s.refused[f.shared]; !maps.Equal(got, map[authz.Tuple]bool{bad: true}) {
		t.Errorf("reported as refused: %v", got)
	}
	if n, _ := record.Unconfirmed(t.Context(), s.stores); n != 0 {
		t.Errorf("%d tuples would be tried again without end", n)
	}

	// Refused tuples cost a request each, so only a full sync tries them again. They still count as refused.
	requests, send := 0, s.write
	s.write = func(ctx context.Context, store string, writes, deletes []authz.Tuple) error {
		requests++
		return send(ctx, store, writes, deletes)
	}
	if done, err := s.run(t.Context(), false); err != nil || done != (syncedTuples{Refused: 1}) || requests != 0 {
		t.Errorf("next sync = %+v, %v with %d requests", done, err, requests)
	}
	if done, err := s.run(t.Context(), true); err != nil || done != (syncedTuples{Written: len(good), Refused: 1}) || requests == 0 {
		t.Errorf("full sync = %+v, %v with %d requests", done, err, requests)
	}
	f.set(f.shared, good...)
	if done, err := s.run(t.Context(), false); err != nil || done != (syncedTuples{}) {
		t.Errorf("sync without the refused tuple = %+v, %v", done, err)
	}
}

func TestIntegrationUnrecordedTuples(t *testing.T) {
	f := newSyncFixture(t)
	s := f.replica(NewMemTupleRecord())
	mia := memberOf("mia", "hangar")
	f.set(f.shared, mia)
	left, gone := memberOf("former", "hangar"), memberOf("deleted", "hangar")
	role := authz.Tuple{User: "user:former", Relation: "assignee", Object: "role:releaser"}
	object := authz.Tuple{User: "user:former", Relation: "engineer", Object: "base:SHA"} // never one of IAM's
	if err := f.fga.WriteTuples(t.Context(), []authz.Tuple{left, gone, role, object}, nil); err != nil {
		t.Fatal(err)
	}
	if err := f.fga.WriteTuples(t.Context(), nil, []authz.Tuple{gone}); err != nil {
		t.Fatal(err)
	}
	if err := f.fga.WriteTuples(f.in(t.Context(), f.own), []authz.Tuple{left}, nil); err != nil {
		t.Fatal(err)
	}
	if _, err := s.run(t.Context(), false); err != nil {
		t.Fatal(err)
	}
	got, err := s.unrecorded(t.Context(), f.shared, f.fga.EachTupleOfType)
	if err != nil {
		t.Fatal(err)
	}
	for _, w := range []UnrecordedTuple{{left, f.shared}, {role, f.shared}, {left, f.own}} {
		if !slices.Contains(got, w) {
			t.Errorf("not listed: %+v", w)
		}
	}
	if len(got) != 3 {
		t.Errorf("listed: %+v", got)
	}
}

// An administrator can delete any tuple. The ones that follow from the tables come back with the next sync.
func TestIntegrationTuplesDeletedByHand(t *testing.T) {
	eachRecord(t, func(t *testing.T, record TupleRecord) {
		f := newSyncFixture(t)
		s := f.replica(record)
		wanted, left := memberOf("mia", "hangar"), memberOf("former", "hangar")
		f.set(f.shared, wanted)
		if _, err := s.run(t.Context(), false); err != nil {
			t.Fatal(err)
		}
		if err := f.fga.WriteTuples(t.Context(), []authz.Tuple{left}, nil); err != nil {
			t.Fatal(err)
		}
		tuples := []authz.Tuple{wanted, left, wanted}
		if err := s.deleteByHand(t.Context(), tuples, func(ctx context.Context) error {
			return f.fga.WriteTuples(ctx, nil, []authz.Tuple{wanted, left})
		}); err != nil {
			t.Fatal(err)
		}
		f.check(t, f.shared)
		if done, err := s.run(t.Context(), false); err != nil || done != (syncedTuples{Written: 1}) {
			t.Fatalf("sync = %+v, %v", done, err)
		}
		f.check(t, f.shared, wanted)
	})
}
