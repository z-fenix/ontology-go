package agent

import (
	"context"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/acme/ontology/internal/tenant"
)

// crossedStore lets a test do something between the moment when a run is read and the moment when it is written.
type crossedStore struct {
	WorkflowStore
	afterRead func()
}

func (s *crossedStore) GetWorkflowRun(ctx context.Context, id string) (*WorkflowRun, error) {
	run, err := s.WorkflowStore.GetWorkflowRun(ctx, id)
	if s.afterRead != nil {
		s.afterRead()
	}
	return run, err
}

// once returns a function that calls do the first time only, also when do comes back to it.
func once(do func()) func() {
	done := false
	return func() {
		if !done {
			done = true
			do()
		}
	}
}

// inPairs returns a function that holds its caller until a second one is there.
func inPairs() func() {
	var mu sync.Mutex
	var other chan struct{}
	return func() {
		mu.Lock()
		if other != nil {
			close(other)
			other = nil
			mu.Unlock()
			return
		}
		mine := make(chan struct{})
		other = mine
		mu.Unlock()
		select {
		case <-mine:
		case <-time.After(5 * time.Second): // the other one failed
		}
	}
}

// temporalStub is Temporal with a worker that gets something done before a call returns.
type temporalStub struct {
	WorkflowDispatcher
	meanwhile func(runID string)
}

func (d temporalStub) StartRun(_ context.Context, run *WorkflowRun) (string, string, error) {
	d.meanwhile(run.ID)
	return run.TemporalWorkflowID, "execution-1", nil
}

func (d temporalStub) CancelRun(_ context.Context, workflowID, _ string) error {
	d.meanwhile(strings.TrimPrefix(workflowID, "agent-wf:"))
	return nil
}

func (d temporalStub) SignalApproval(context.Context, string, string, ApprovalSignalPayload) error {
	return nil
}

// fannedOut returns a runtime with a run whose steps "left" and "right" may start, and an approval after them.
func fannedOut(t *testing.T, ctx context.Context, store WorkflowStore) (*Runtime, *crossedStore, *WorkflowDef, *WorkflowRun) {
	t.Helper()
	crossed := &crossedStore{WorkflowStore: store}
	rt := NewRuntime(NewMemoryStore(), nil, nil, RuntimeConfig{})
	rt.Workflows = crossed
	def, err := store.UpsertWorkflowDef(ctx, WorkflowDef{
		Ontology: "mro", APIName: "fannedOut", DisplayName: "Fanned out", Nodes: []WorkflowNode{
			{ID: "fan", Kind: WFNodeParallel, Label: "Fan"},
			{ID: "left", Kind: WFNodeAgentStep, Label: "Left", Config: WorkflowNodeConfig{PromptTemplate: "left", OutputKey: "leftResult"}},
			{ID: "right", Kind: WFNodeAgentStep, Label: "Right", Config: WorkflowNodeConfig{PromptTemplate: "right", OutputKey: "rightResult"}},
			{ID: "approve", Kind: WFNodeHumanApproval, Label: "Approve", Config: WorkflowNodeConfig{ApproverRole: "approvers"}},
		}, Edges: []WorkflowEdge{
			{ID: "e1", Source: "fan", Target: "left"}, {ID: "e2", Source: "fan", Target: "right"},
			{ID: "e3", Source: "left", Target: "approve"}, {ID: "e4", Source: "right", Target: "approve"},
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	states := map[string]WorkflowNodeState{}
	for _, n := range def.Nodes {
		states[n.ID] = WorkflowNodeState{NodeID: n.ID, Kind: n.Kind, Label: n.Label, Status: "PENDING"}
	}
	now := time.Now().UTC()
	run, err := store.CreateWorkflowRun(ctx, WorkflowRun{
		ID: "wfrun_updates", WorkflowID: def.ID, Ontology: def.Ontology, WorkflowName: def.APIName, Status: "RUNNING", ProviderMode: ProviderModeReplay,
		ContextVars: map[string]any{}, NodeStates: states, TriggeredBy: "alice", ExecutionEngine: "TEMPORAL", TemporalWorkflowID: "agent-wf:wfrun_updates",
		StartedAt: now, UpdatedAt: now,
	})
	if err != nil {
		t.Fatal(err)
	}
	carryOut(t, ctx, rt, run.ID, "fan")
	return rt, crossed, def, run
}

func carryOut(t *testing.T, ctx context.Context, rt *Runtime, runID, nodeID string) {
	t.Helper()
	if out, err := rt.ExecuteWorkflowNodeActivity(ctx, runID, nodeID); err != nil || out.Status != "SUCCEEDED" {
		t.Errorf("step %s = %+v, %v", nodeID, out, err)
	}
}

// parallelStepsKeepBothResults carries out two steps that read the run at the same time, every time they read it.
func parallelStepsKeepBothResults(t *testing.T, ctx context.Context, store WorkflowStore) {
	t.Helper()
	rt, crossed, _, run := fannedOut(t, ctx, store)
	crossed.afterRead = inPairs()
	var wg sync.WaitGroup
	for _, id := range []string{"left", "right"} {
		wg.Go(func() { carryOut(t, ctx, rt, run.ID, id) })
	}
	wg.Wait()
	got, err := store.GetWorkflowRun(ctx, run.ID)
	if err != nil {
		t.Fatal(err)
	}
	for _, id := range []string{"left", "right"} {
		if st := got.NodeStates[id]; st.Status != "SUCCEEDED" || st.Output == nil || st.Attempts != 1 {
			t.Errorf("step %s = %+v", id, st)
		}
		if got.ContextVars[id] == nil || got.ContextVars[id+"Result"] == nil {
			t.Errorf("the output of %s is missing in %v", id, got.ContextVars)
		}
	}
}

func TestParallelStepsKeepBothResults(t *testing.T) {
	parallelStepsKeepBothResults(t, tenant.WithOrg(t.Context(), "default"), NewMemoryWorkflowStore())
}

func TestStartingARunKeepsWhatTheWorkerAlreadyDid(t *testing.T) {
	ctx := tenant.WithOrg(t.Context(), "default")
	rt, _, def, _ := fannedOut(t, ctx, NewMemoryWorkflowStore())
	rt.WorkflowRunner = temporalStub{meanwhile: func(runID string) { carryOut(t, ctx, rt, runID, "fan") }}
	started, err := rt.StartWorkflowRun(ctx, Caller{ID: "alice", OrgID: "default"}, def, nil, ProviderModeReplay)
	if err != nil {
		t.Fatal(err)
	}
	if st := started.NodeStates["fan"]; st.Status != "SUCCEEDED" || started.TemporalRunID != "execution-1" {
		t.Errorf("step = %+v, execution = %q", st, started.TemporalRunID)
	}
}

func TestCancellingARunKeepsWhatFinishedMeanwhile(t *testing.T) {
	ctx := tenant.WithOrg(t.Context(), "default")
	rt, _, _, run := fannedOut(t, ctx, NewMemoryWorkflowStore())
	rt.WorkflowRunner = temporalStub{meanwhile: func(runID string) { carryOut(t, ctx, rt, runID, "left") }}
	got, err := rt.CancelWorkflowRun(ctx, Caller{ID: "alice", OrgID: "default"}, run.ID)
	if err != nil {
		t.Fatal(err)
	}
	if got.Status != "CANCELLED" || got.ErrorMessage != "Cancelled by alice" || got.NodeStates["left"].Status != "SUCCEEDED" {
		t.Errorf("run = %s %q, step = %+v", got.Status, got.ErrorMessage, got.NodeStates["left"])
	}
}

func TestOnlyTheFirstDecisionOfACheckpointCounts(t *testing.T) {
	ctx := tenant.WithOrg(t.Context(), "default")
	rt, crossed, _, run := fannedOut(t, ctx, NewMemoryWorkflowStore())
	rt.WorkflowRunner = temporalStub{}
	carryOut(t, ctx, rt, run.ID, "left")
	carryOut(t, ctx, rt, run.ID, "right")
	if err := rt.PauseWorkflowForApprovalActivity(ctx, run.ID, "approve"); err != nil {
		t.Fatal(err)
	}
	crossed.afterRead = once(func() { // carol decides while bob's request is on its way
		if _, err := rt.ApplyApprovalDecisionActivity(ctx, run.ID, ApprovalSignalPayload{NodeID: "approve", Decision: "APPROVE", ReviewedBy: "carol"}); err != nil {
			t.Error(err)
		}
	})
	bob := Caller{ID: "bob", OrgID: "default", Roles: []string{"approvers"}}
	if _, err := rt.ResumeWorkflowRun(ctx, bob, run.ID, "REJECT", "rejected after race", nil); err == nil || !strings.Contains(err.Error(), "not WAITING_APPROVAL") {
		t.Errorf("the second decision = %v", err)
	}
	got, err := crossed.GetWorkflowRun(ctx, run.ID)
	if err != nil {
		t.Fatal(err)
	}
	if st := got.NodeStates["approve"]; got.Status != "RUNNING" || st.Status != "SUCCEEDED" || got.ResumedBy != "carol" {
		t.Errorf("run = %s by %s, step = %+v", got.Status, got.ResumedBy, st)
	}
}
