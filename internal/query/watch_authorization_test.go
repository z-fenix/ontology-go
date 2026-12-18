package query

import (
	"bufio"
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/acme/ontology/internal/auth"
	"github.com/acme/ontology/internal/authz"
	"github.com/acme/ontology/internal/objstore"
	"github.com/acme/ontology/internal/platform/apperr"
)

// liveAuth answers like a bearer authenticator: what it returns for a token changes while the token is in use.
type liveAuth struct {
	mu  sync.Mutex
	p   auth.Principal
	err error
}

func (a *liveAuth) Authenticate(*http.Request) (auth.Principal, error) {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.p, a.err
}

func (a *liveAuth) set(p auth.Principal, err error) {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.p, a.err = p, err
}

func TestObjectSetWatchFollowsTheCallersRights(t *testing.T) {
	marked := wo("WO-1", "B-1", "1")
	marked.Markings = []string{"COMPARTMENT:FINANCE"}
	outbox := newMemOutboxWatcher()
	alice := auth.Principal{ID: "alice", Kind: auth.KindUser, OrgID: "default", Markings: []string{"COMPARTMENT:FINANCE"}}
	live := &liveAuth{p: alice}
	h := &Handler{Ontology: "mro", Auth: live, Service: &Service{Ontologies: fakeOnt{loadOntology(t)}, Authz: authz.AllowAll{}, Outbox: outbox,
		Store: &fakeStore{objs: []*objstore.Object{marked, wo("WO-2", "B-1", "1")}}}}
	srv := httptest.NewServer(h.Routes())
	defer srv.Close()
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	req, _ := http.NewRequestWithContext(ctx, http.MethodPost, srv.URL+"/api/v1/ontologies/mro/objectSets/watch",
		strings.NewReader(`{"objectSet":{"base":{"objectType":"WorkOrder"}}}`))
	req.Header.Set("Content-Type", "application/json")
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("watch = %d", resp.StatusCode)
	}
	lines := bufio.NewScanner(resp.Body)
	next := func() string { // "<event> <data>", empty at the end of the stream
		event := ""
		for lines.Scan() {
			if e, ok := strings.CutPrefix(lines.Text(), "event: "); ok {
				event = e
			}
			if d, ok := strings.CutPrefix(lines.Text(), "data: "); ok {
				return event + " " + d
			}
		}
		return event
	}
	changed := func(pk string) {
		outbox.Push(OutboxEvent{OrgID: "default", Ontology: "mro", ObjectType: "WorkOrder", PK: pk, Op: objstore.OpModify})
	}
	expect := func(step, event, part string) {
		t.Helper()
		if got := next(); !strings.HasPrefix(got, event) || !strings.Contains(got, part) {
			t.Errorf("%s: got %q, want %s with %s", step, got, event, part)
		}
	}

	expect("start", "ready", "")
	changed("WO-1")
	expect("with the marking", "UPDATED", "WO-1")

	alice.Markings = nil
	live.set(alice, nil)
	changed("WO-1") // now out of sight, which the client learns as a deletion
	expect("after the marking was taken away", "DELETED", "WO-1")
	changed("WO-1")
	changed("WO-2")
	expect("after the marking was taken away", "UPDATED", "WO-2")

	live.set(auth.Principal{}, apperr.New(http.StatusUnauthorized, "UNAUTHENTICATED", "token has expired"))
	changed("WO-2")
	expect("after the token expired", "closed", "token has expired")
	if got := next(); got != "" {
		t.Errorf("after closing: %q", got)
	}
}
