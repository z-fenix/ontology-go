package agent

import (
	"context"
	"slices"
	"testing"

	"github.com/acme/ontology/internal/notify"
	"github.com/acme/ontology/internal/tenant"
)

// inboxes connects rt to in-memory notifications for a small organization; the result lists who was told about a
// resource.
func inboxes(t *testing.T, rt *Runtime) func(resourceID string) []string {
	t.Helper()
	members := func(ids ...string) (out []notify.ResolvedRecipient) {
		for _, id := range ids {
			out = append(out, notify.ResolvedRecipient{UserID: id})
		}
		return out
	}
	store := notify.NewMemStore()
	rt.Notify = notify.NewService(store, &notify.StaticRecipientResolver{UsersByGroup: map[string][]notify.ResolvedRecipient{
		"approvers":      members("bob", "sue"),
		"finance":        members("bob", "carol"),
		"sys_admin":      members("root"),
		"platform_admin": members("pat"),
	}}, nil, nil)
	return func(resourceID string) []string {
		t.Helper()
		var told []string
		for _, id := range []string{"bob", "carol", "pat", "root", "sue"} {
			items, _, err := store.ListInbox(tenant.WithOrg(context.Background(), "default"), id, notify.InboxFilter{})
			if err != nil {
				t.Fatal(err)
			}
			if slices.ContainsFunc(items, func(it notify.InboxItem) bool { return it.ResourceID == resourceID }) {
				told = append(told, id)
			}
		}
		return told
	}
}

func TestAgentApprovalNotifiesWhoMayDecide(t *testing.T) {
	for _, tc := range []struct {
		name, role string
		want       []string
	}{
		{"confirmation by the session owner", "", []string{"bob"}},
		{"approver role without the requester", "finance", []string{"carol"}},
	} {
		rt, _ := agentAPI(t, RuntimeConfig{})
		told := inboxes(t, rt)
		ctx := tenant.WithOrg(t.Context(), "default")
		sess := &Session{SessionID: "ags-1", Ontology: "mro", ActorID: "bob", Surface: SurfaceWebConsole,
			ToolDomain: DomainBusiness, PermissionMode: ModeDefault, Status: SessionRunning}
		if err := rt.Store.CreateSession(ctx, sess); err != nil {
			t.Fatal(err)
		}
		rt.pauseForApproval(ctx, sess, "turn-1", someone("bob"), ContentBlock{ToolUseID: "call-1", ToolName: "mcp__ext__write"},
			ApprovalActionExecution, "Call an outside tool", "", tc.role, nil, nil)
		apps, err := rt.Store.ListApprovals(ctx, ApprovalFilter{SessionID: sess.SessionID})
		if err != nil || len(apps) != 1 {
			t.Fatalf("%s: approvals = %v, %v", tc.name, apps, err)
		}
		if got := told(apps[0].ApprovalID); !slices.Equal(got, tc.want) {
			t.Errorf("%s: told %v, want %v", tc.name, got, tc.want)
		}
	}
}

func TestWorkflowCheckpointNotifiesWhoMayDecide(t *testing.T) {
	for _, tc := range []struct {
		name, role string
		want       []string
	}{
		{"confirmation by whoever started the run", "", []string{"bob"}},
		{"approver role without whoever started the run", "finance", []string{"carol"}},
	} {
		rt, _ := agentAPI(t, RuntimeConfig{})
		told := inboxes(t, rt)
		ctx := tenant.WithOrg(t.Context(), "default")
		def, err := rt.Workflows.UpsertWorkflowDef(ctx, WorkflowDef{
			Ontology: "mro", APIName: "release", CreatedBy: "bob",
			Nodes: []WorkflowNode{
				{ID: "start", Kind: WFNodeStart, Label: "Start"},
				{ID: "check", Kind: WFNodeHumanApproval, Label: "Check", Config: WorkflowNodeConfig{ApproverRole: tc.role}},
			},
			Edges: []WorkflowEdge{{ID: "e1", Source: "start", Target: "check"}},
		})
		if err != nil {
			t.Fatal(err)
		}
		run, err := rt.StartWorkflowRun(ctx, someone("bob"), def, nil, "")
		if err != nil || run.Status != "WAITING_APPROVAL" {
			t.Fatalf("%s: run = %+v, %v", tc.name, run, err)
		}
		if got := told(run.ID); !slices.Equal(got, tc.want) {
			t.Errorf("%s: told %v, want %v", tc.name, got, tc.want)
		}
	}
}
