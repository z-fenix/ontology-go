package agent

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/acme/ontology/internal/tenant"
)

// sandboxes is an action service that keeps the steps of sandboxes and what was committed.
type sandboxes struct {
	mu        sync.Mutex          // the agent reads in parallel
	steps     map[string][]string // by sandbox
	committed []string
	removers  []string        // who asked to remove a step
	refuse    map[string]bool // people who may not remove steps
	seq       int
}

func (s *sandboxes) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	s.mu.Lock()
	defer s.mu.Unlock()
	_, path, _ := strings.Cut(r.URL.Path, "/ontologies/mro/")
	part := strings.Split(path, "/")
	id, answer := "", map[string]any{}
	if part[0] == "scenarios" && len(part) > 1 {
		id = part[1]
	}
	switch {
	case part[0] == "actions":
		s.seq++
		id, rid := r.Header.Get("X-Onto-Scenario"), fmt.Sprintf("%s-%d", part[1], s.seq)
		s.steps[id] = append(s.steps[id], rid)
		answer["actionRid"] = rid
	case part[0] != "scenarios": // what the agent reads while it goes on
	case id == "":
		s.seq++
		answer["scenarioId"], answer["status"] = fmt.Sprintf("scn-%d", s.seq), "OPEN"
	case r.Method == http.MethodDelete:
		s.removers = append(s.removers, r.Header.Get("X-Actor"))
		if s.refuse[r.Header.Get("X-Actor")] {
			w.WriteHeader(http.StatusForbidden)
			answer["errorCode"] = "SCENARIO_PERMISSION_DENIED"
			break
		}
		s.steps[id] = slices.DeleteFunc(s.steps[id], func(rid string) bool { return rid == part[3] })
	case part[len(part)-1] == "commit":
		s.committed = append(s.committed, s.steps[id]...)
		answer["status"] = "COMMITTED"
	default:
		steps := []map[string]any{}
		for _, rid := range s.steps[id] {
			steps = append(steps, map[string]any{"actionRid": rid})
		}
		answer["scenarioId"], answer["status"], answer["steps"] = id, "OPEN", steps
	}
	_ = json.NewEncoder(w).Encode(answer)
}

func (s *sandboxes) runtime(t *testing.T) *Runtime {
	t.Helper()
	s.steps = map[string][]string{}
	srv := httptest.NewServer(s)
	t.Cleanup(srv.Close)
	rt, _ := agentAPI(t, RuntimeConfig{ActionURL: srv.URL, QueryURL: srv.URL, HTTPClient: srv.Client()})
	return rt
}

// asked stages a change in the sandbox of a session, as the agent does, and requests its approval.
func (s *sandboxes) asked(t *testing.T, rt *Runtime, sess *Session, action string) (approvalID, rid string) {
	t.Helper()
	ctx, bob := tenant.WithOrg(t.Context(), "default"), someone("bob")
	backend := rt.backendFor("mro")
	id, _ := rt.ensureOpenScenario(ctx, backend, bob.Headers(""), sess, action)
	staged, err := backend.ApplyInScenario(ctx, bob.Headers(""), id, action, nil)
	if err != nil {
		t.Fatal(err)
	}
	rid = strArg(staged, "actionRid")
	approvalID = "apr-" + rid
	rt.pauseForApprovalWithID(ctx, approvalID, sess, "turn", bob, ContentBlock{ToolUseID: "call-" + rid, ToolName: "action_" + action}, ApprovalScenarioPromote,
		action, "", "approvers", map[string]any{"actionName": action, "scenarioId": id, "stepRid": rid}, nil)
	return approvalID, rid
}

func sandboxSession(t *testing.T, rt *Runtime, id string) *Session {
	t.Helper()
	sess := &Session{SessionID: id, Ontology: "mro", ActorID: "bob", Surface: SurfaceWebConsole, ToolDomain: DomainBusiness, PermissionMode: ModeDefault}
	if err := rt.Store.CreateSession(tenant.WithOrg(t.Context(), "default"), sess); err != nil {
		t.Fatal(err)
	}
	return sess
}

func TestRejectedChangesAreNotCommittedWithTheNext(t *testing.T) {
	sue := someone("sue", "approvers")
	for name, tc := range map[string]struct {
		refuse     []string
		message    string
		removedBy  []string // right after the rejection
		newSandbox bool     // because the rejected change could not be removed
	}{
		"removed by its requester": {nil, "已从沙箱", []string{"bob"}, false},
		"removed by the decider":   {[]string{"bob"}, "已从沙箱", []string{"bob", "sue"}, false},
		"not removable":            {[]string{"bob", "sue"}, "还没有从沙箱", []string{"bob", "sue"}, true},
	} {
		t.Run(name, func(t *testing.T) {
			s := &sandboxes{refuse: map[string]bool{}}
			rt := s.runtime(t)
			for _, who := range tc.refuse {
				s.refuse[who] = true
			}
			sess := sandboxSession(t, rt, "ags-1")
			rejected, rejectedStep := s.asked(t, rt, sess, "scrapParts")
			first := sess.ActiveScenarioID
			_, out, err := rt.DecideApproval(t.Context(), sue, rejected, false, "too expensive", false)
			if err != nil {
				t.Fatal(err)
			}
			if message, _ := out["message"].(string); !strings.Contains(message, tc.message) {
				t.Errorf("the agent is told %q, want %q", message, tc.message)
			}
			if !slices.Equal(s.removers, tc.removedBy) {
				t.Errorf("%v asked to remove the change, want %v", s.removers, tc.removedBy)
			}

			approved, approvedStep := s.asked(t, rt, sess, "orderParts")
			if moved := sess.ActiveScenarioID != first; moved != tc.newSandbox {
				t.Errorf("the agent went on in %s after %s", sess.ActiveScenarioID, first)
			}
			if _, _, err := rt.DecideApproval(t.Context(), sue, approved, true, "", false); err != nil {
				t.Fatal(err)
			}
			if !slices.Equal(s.committed, []string{approvedStep}) {
				t.Errorf("committed %v, want only %s and not %s", s.committed, approvedStep, rejectedStep)
			}
		})
	}
}

// The commit is refused while a change that was rejected in any session is still in the sandbox, and removes it if it can.
func TestSandboxesAreNotCommittedWithRejectedChanges(t *testing.T) {
	s := &sandboxes{refuse: map[string]bool{"bob": true, "sue": true}}
	rt := s.runtime(t)
	one, two := sandboxSession(t, rt, "ags-1"), sandboxSession(t, rt, "ags-2")
	rejected, _ := s.asked(t, rt, one, "scrapParts")
	two.ActiveScenarioID = one.ActiveScenarioID
	pending, kept := s.asked(t, rt, two, "orderParts")
	if _, _, err := rt.DecideApproval(t.Context(), someone("sue", "approvers"), rejected, false, "too expensive", false); err != nil {
		t.Fatal(err)
	}
	ctx := tenant.WithOrg(t.Context(), "default")
	app, err := rt.Store.GetApproval(ctx, pending)
	if err != nil {
		t.Fatal(err)
	}
	if out := rt.carryOut(ctx, two, app, someone("bob")); !out.failed || len(s.committed) != 0 {
		t.Errorf("committed %v with a rejected change in the sandbox: %+v", s.committed, out)
	}
	s.refuse = nil
	if out := rt.carryOut(ctx, two, app, someone("bob")); out.failed || !slices.Equal(s.committed, []string{kept}) {
		t.Errorf("committed %v, want only %s: %+v", s.committed, kept, out)
	}
}

func TestStepOfAnApproval(t *testing.T) {
	diff := map[string]any{"steps": []any{map[string]any{"actionRid": "r1"}, map[string]any{"actionRid": "r2"}}}
	for name, tc := range map[string]struct {
		app  Approval
		want string
	}{
		"recorded":                    {Approval{Kind: ApprovalScenarioPromote, Payload: map[string]any{"actionName": "a", "stepRid": "r1"}, Diff: diff}, "r1"},
		"of an earlier release":       {Approval{Kind: ApprovalScenarioPromote, Payload: map[string]any{"actionName": "a"}, Diff: diff}, "r2"},
		"of an earlier release alone": {Approval{Kind: ApprovalScenarioPromote, Payload: map[string]any{"actionName": "a"}, Diff: map[string]any{"actionRid": "r3"}}, "r3"},
		"commits what was there":      {Approval{Kind: ApprovalScenarioPromote, Payload: map[string]any{"toolName": "scenario_commit"}, Diff: diff}, ""},
		"not about a sandbox":         {Approval{Kind: ApprovalActionExecution, Payload: map[string]any{"actionName": "a"}, Diff: diff}, ""},
	} {
		if got := tc.app.stagedStep(); got != tc.want {
			t.Errorf("%s: %q, want %q", name, got, tc.want)
		}
	}
}
