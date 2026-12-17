package query

import (
	"context"
	"sync"
	"testing"
	"time"

	"github.com/acme/ontology/internal/authz"
	"github.com/acme/ontology/internal/objstore"
)

type memOutboxWatcher struct {
	mu     sync.Mutex
	events []OutboxEvent
	subs   map[chan struct{}]struct{}
}

func newMemOutboxWatcher() *memOutboxWatcher {
	return &memOutboxWatcher{subs: map[chan struct{}]struct{}{}}
}

func (m *memOutboxWatcher) Push(ev OutboxEvent) int64 {
	m.mu.Lock()
	ev.Seq = int64(len(m.events) + 1)
	if ev.CreatedAt.IsZero() {
		ev.CreatedAt = time.Now().UTC()
	}
	m.events = append(m.events, ev)
	for ch := range m.subs {
		select {
		case ch <- struct{}{}:
		default:
		}
	}
	m.mu.Unlock()
	return ev.Seq
}

func (m *memOutboxWatcher) LatestSeq(_ context.Context, orgID, ontology string) (int64, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	var max int64
	for _, e := range m.events {
		if e.OrgID == orgID && e.Ontology == ontology && e.Seq > max {
			max = e.Seq
		}
	}
	return max, nil
}

func (m *memOutboxWatcher) ListAfter(_ context.Context, orgID, ontology string, afterSeq int64, limit int) ([]OutboxEvent, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	var out []OutboxEvent
	for _, e := range m.events {
		if e.OrgID == orgID && e.Ontology == ontology && e.Seq > afterSeq {
			out = append(out, e)
			if limit > 0 && len(out) >= limit {
				break
			}
		}
	}
	return out, nil
}

func (m *memOutboxWatcher) Subscribe() (<-chan struct{}, func()) {
	ch := make(chan struct{}, 1)
	m.mu.Lock()
	m.subs[ch] = struct{}{}
	m.mu.Unlock()
	return ch, func() {
		m.mu.Lock()
		delete(m.subs, ch)
		m.mu.Unlock()
	}
}

func TestLiveObjectSetWatchSSEWithMarkingsFilterAndResume(t *testing.T) {
	ont := loadOntology(t)
	st := &fakeStore{objs: []*objstore.Object{
		{
			Ref:   objstore.ObjectRef{Type: "WorkOrder", PK: "WO-1"},
			RID:   "ri.wo.1",
			Props: map[string]any{"workOrderId": "WO-1", "summary": "Open task", "status": "OPEN", "tailNumber": "B-1001"},
		},
		{
			Ref:      objstore.ObjectRef{Type: "WorkOrder", PK: "WO-SECRET"},
			RID:      "ri.wo.2",
			Markings: []string{"COMPARTMENT:FINANCE"},
			Props:    map[string]any{"workOrderId": "WO-SECRET", "summary": "Classified", "status": "OPEN", "tailNumber": "B-1001"},
		},
		{
			Ref:   objstore.ObjectRef{Type: "WorkOrder", PK: "WO-CLOSED"},
			RID:   "ri.wo.3",
			Props: map[string]any{"workOrderId": "WO-CLOSED", "summary": "Done task", "status": "DONE", "tailNumber": "B-1001"},
		},
	}}
	outbox := newMemOutboxWatcher()
	svc := &Service{
		Ontologies: fakeOnt{ont},
		Store:      st,
		Authz:      authz.AllowAll{},
		Outbox:     outbox,
	}

	// Pre-populate events before watch starts (tests Last-Event-ID resume!).
	// Event 1: org_a WO-1 CREATED (matches filter status==OPEN)
	// Event 2: org_a WO-SECRET CREATED (must be filtered out because caller lacks COMPARTMENT:FINANCE!)
	// Event 3: org_b WO-1 CREATED (must be filtered out because wrong tenant!)
	// Event 4: org_a WO-CLOSED CREATED (must be filtered out because status==DONE != OPEN!)
	outbox.Push(OutboxEvent{OrgID: "org_a", Ontology: "mro", ObjectType: "WorkOrder", PK: "WO-1", Op: objstore.OpCreate})
	outbox.Push(OutboxEvent{OrgID: "org_a", Ontology: "mro", ObjectType: "WorkOrder", PK: "WO-SECRET", Op: objstore.OpCreate})
	outbox.Push(OutboxEvent{OrgID: "org_b", Ontology: "mro", ObjectType: "WorkOrder", PK: "WO-1", Op: objstore.OpCreate})
	outbox.Push(OutboxEvent{OrgID: "org_a", Ontology: "mro", ObjectType: "WorkOrder", PK: "WO-CLOSED", Op: objstore.OpCreate})

	// Register a temporary ObjectSet handle filtered to status == OPEN.
	caller := Caller{ID: "bob", OrgID: "org_a"}
	def := objstore.ObjectSetDef{
		Filter: &objstore.FilterObjectSet{
			From:  objstore.ObjectSetDef{Base: &objstore.BaseObjectSet{ObjectType: "WorkOrder"}},
			Where: &objstore.Where{Eq: &objstore.Cmp{Field: "status", Value: "OPEN"}},
		},
	}
	handle, err := svc.CreateObjectSet(context.Background(), caller, CreateObjectSetRequest{ObjectSet: def})
	if err != nil {
		t.Fatalf("CreateObjectSet: %v", err)
	}

	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()

	type emitted struct {
		event string
		seq   int64
		data  any
	}
	var got []emitted
	readyCh := make(chan struct{}, 1)

	go func() {
		<-readyCh
		// Event 5: live delete of WO-1 after stream is live.
		outbox.Push(OutboxEvent{OrgID: "org_a", Ontology: "mro", ObjectType: "WorkOrder", PK: "WO-1", Op: objstore.OpDelete})
	}()

	err = svc.WatchObjectSet(ctx, caller, WatchObjectSetRequest{
		ObjectSetID:  handle.ObjectSetID,
		LastEventID:  1, // resume after seq 1 -> wait: to test seq 1 replay, use inline watch or push seq 1 first!
		PollInterval: 50 * time.Millisecond,
		Heartbeat:    time.Second,
	}, func(event string, seq int64, payload any) error {
		got = append(got, emitted{event: event, seq: seq, data: payload})
		if event == "ready" {
			select {
			case readyCh <- struct{}{}:
			default:
			}
		}
		if event == "DELETED" {
			cancel()
		}
		return nil
	})
	if err != nil {
		t.Fatalf("WatchObjectSet: %v", err)
	}

	// Expected sequence: ready (seq 1) -> DELETED (seq 5); events 2 (marking), 3 (other org), 4 (status=DONE) MUST NOT be emitted!
	if len(got) != 2 || got[0].event != "ready" || got[1].event != "DELETED" || got[1].seq != 5 {
		t.Fatalf("unexpected watch stream events: %+v", got)
	}

	// Now also test live CREATED delivery when starting at LatestSeq.
	ctx2, cancel2 := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel2()
	var got2 []emitted
	ready2 := make(chan struct{}, 1)
	go func() {
		<-ready2
		outbox.Push(OutboxEvent{OrgID: "org_a", Ontology: "mro", ObjectType: "WorkOrder", PK: "WO-1", Op: objstore.OpCreate})
	}()
	err = svc.WatchObjectSet(ctx2, caller, WatchObjectSetRequest{
		ObjectSet:    &def,
		PollInterval: 50 * time.Millisecond,
		Heartbeat:    time.Second,
	}, func(event string, seq int64, payload any) error {
		got2 = append(got2, emitted{event: event, seq: seq, data: payload})
		if event == "ready" {
			ready2 <- struct{}{}
		}
		if event == "CREATED" {
			cancel2()
		}
		return nil
	})
	if err != nil {
		t.Fatalf("live CREATED watch: %v", err)
	}
	if len(got2) != 2 || got2[1].event != "CREATED" {
		t.Fatalf("expected ready + CREATED, got %+v", got2)
	}
	we, ok := got2[1].data.(WatchEvent)
	if !ok || we.Object == nil || we.Object.PK != "WO-1" {
		t.Fatalf("unexpected CREATED payload: %+v", got2[1].data)
	}
}
