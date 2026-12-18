package agent

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/acme/ontology/internal/auth"
	"github.com/acme/ontology/internal/tenant"
)

// agentAPI serves the agent API over in-memory stores; call returns the status and the decoded body.
func agentAPI(t *testing.T, cfg RuntimeConfig) (*Runtime, func(caller Caller, method, path, body string) (int, map[string]any)) {
	t.Helper()
	rt := NewRuntime(NewMemoryStore(), staticOntSource{sampleLogicOntology()}, &ProviderRouter{Planner: &DeterministicPlannerProvider{}}, cfg)
	srv := httptest.NewServer((&Handler{Runtime: rt}).Routes())
	t.Cleanup(srv.Close)
	return rt, func(caller Caller, method, path, body string) (int, map[string]any) {
		t.Helper()
		req, _ := http.NewRequest(method, srv.URL+"/api/v1/agent"+path, strings.NewReader(body))
		req.Header = caller.Headers("")
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		out := map[string]any{}
		_ = json.NewDecoder(resp.Body).Decode(&out)
		return resp.StatusCode, out
	}
}

func someone(id string, groups ...string) Caller {
	return Caller{ID: id, OrgID: "default", Groups: groups}
}

// pendingApproval stores a session of owner that waits for a decision by role (empty: the owner confirms).
func pendingApproval(t *testing.T, rt *Runtime, id, owner, role string) {
	t.Helper()
	ctx := tenant.WithOrg(context.Background(), "default")
	if err := rt.Store.CreateSession(ctx, &Session{SessionID: "ags-" + id, Ontology: "mro", ActorID: owner, Surface: SurfaceWebConsole,
		ToolDomain: DomainBusiness, PermissionMode: ModeDefault, Status: SessionWaitingApproval}); err != nil {
		t.Fatal(err)
	}
	if err := rt.Store.CreateApproval(ctx, &Approval{ApprovalID: "apr-" + id, SessionID: "ags-" + id, Ontology: "mro", RequesterID: owner,
		RequiredApproverRole: role, Kind: ApprovalActionExecution, Payload: map[string]any{"toolName": "action_x", "actionName": "x"}, Status: ApprovalPending}); err != nil {
		t.Fatal(err)
	}
}

func TestAgentApprovalsNeedSomeoneElse(t *testing.T) {
	rt, call := agentAPI(t, RuntimeConfig{})
	for i, tc := range []struct {
		name        string
		owner, role string
		decider     Caller
		approve     string
		status      int
		code        string
	}{
		{"requester in the approver role", "bob", "approvers", someone("bob", "approvers"), "true", 403, "SELF_APPROVAL_FORBIDDEN"},
		{"requester is an administrator", "root", "approvers", someone("root", "sys_admin"), "true", 403, "SELF_APPROVAL_FORBIDDEN"},
		{"requester withdraws", "bob", "approvers", someone("bob"), "false", 200, ""},
		{"outsider rejects", "bob", "approvers", someone("mallory"), "false", 403, "APPROVAL_DECIDE_FAILED"},
		{"another approver", "bob", "approvers", someone("sue", "approvers"), "true", 200, ""},
		{"confirmation by the owner", "bob", "", someone("bob"), "true", 200, ""},
		{"confirmation by a stranger", "bob", "", someone("mallory"), "true", 403, "APPROVAL_DECIDE_FAILED"},
		{"confirmation by an administrator", "bob", "", someone("root", "sys_admin"), "true", 403, "APPROVAL_DECIDE_FAILED"},
	} {
		id := "case" + string(rune('a'+i))
		pendingApproval(t, rt, id, tc.owner, tc.role)
		status, out := call(tc.decider, "POST", "/approvals/apr-"+id+"/decide", `{"approve":`+tc.approve+`,"sync":true}`)
		if code, _ := out["errorCode"].(string); status != tc.status || code != tc.code {
			t.Errorf("%s: %d %s (%v), want %d %s", tc.name, status, code, out["message"], tc.status, tc.code)
		}
	}
}

// callerProbe records whose identity each model call runs with.
type callerProbe struct{ seen []Caller }

func (p *callerProbe) Name() string        { return "caller_probe" }
func (p *callerProbe) Phases() []HookPhase { return []HookPhase{HookPreModelCall} }
func (p *callerProbe) Evaluate(_ context.Context, in HookInput) HookDecision {
	p.seen = append(p.seen, in.Caller)
	return HookDecision{Allow: true}
}

func TestSessionContinuesAsItsOwnerAfterAnApproval(t *testing.T) {
	backend := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasSuffix(r.URL.Path, "/scenarios") {
			_, _ = w.Write([]byte(`{"scenarioId":"scn-1"}`))
			return
		}
		_, _ = w.Write([]byte(`{}`))
	}))
	defer backend.Close()
	ont := compileExample(t, "examples/supply-chain")
	store := NewMemoryStore()
	rt := NewRuntime(store, staticOnts{"supply_chain": ont}, &ProviderRouter{Planner: &DeterministicPlannerProvider{}},
		RuntimeConfig{QueryURL: backend.URL, ActionURL: backend.URL, HTTPClient: backend.Client()})
	probe := &callerProbe{}
	rt.Hooks.Add(probe)

	ctx := context.Background()
	owner := Caller{ID: "ops_wang", Groups: []string{"operators"}, RawAuthHeader: "Bearer owner-token"}
	sess, err := rt.CreateSession(ctx, owner, CreateSessionInput{Ontology: "supply_chain", PermissionMode: ModeDefault})
	if err != nil {
		t.Fatal(err)
	}
	if sess, err = rt.SendMessage(ctx, owner, sess.SessionID, "评估高危中断告警并推演执行新加坡仓库调拨", "", "", "", false); err != nil || sess.Status != SessionWaitingApproval {
		t.Fatalf("session = %+v, %v, want it to wait for approval", sess, err)
	}
	approvals, _ := store.ListApprovals(ctx, ApprovalFilter{SessionID: sess.SessionID, Status: ApprovalPending})
	probe.seen = nil
	approver := Caller{ID: "reviewer_chen", Groups: []string{"approvers"}, RawAuthHeader: "Bearer approver-token"}
	if _, _, err := rt.DecideApproval(ctx, approver, approvals[0].ApprovalID, true, "", false); err != nil {
		t.Fatal(err)
	}
	if len(probe.seen) == 0 {
		t.Fatal("the session did not continue")
	}
	for _, c := range probe.seen {
		if c.ID != owner.ID || c.RawAuthHeader != owner.RawAuthHeader {
			t.Errorf("the session continued as %s (%s), want its owner", c.ID, c.RawAuthHeader)
		}
	}
}

// An action or scenario that opens an approval of its own has not taken effect yet.
func TestAgentReportsApprovalsOpenedByTheActionService(t *testing.T) {
	backend := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusAccepted)
		_, _ = w.Write([]byte(`{"status":"PENDING_APPROVAL","approvalId":"apr_9"}`))
	}))
	defer backend.Close()
	rt, call := agentAPI(t, RuntimeConfig{ActionURL: backend.URL, QueryURL: backend.URL})
	pendingApproval(t, rt, "x", "bob", "approvers")
	_, out := call(someone("sue", "approvers"), "POST", "/approvals/apr-x/decide", `{"approve":true,"sync":true}`)
	if exec, _ := out["execution"].(map[string]any); exec["approvalStatus"] != "PENDING_APPROVAL" || exec["actionApprovalId"] != "apr_9" {
		t.Errorf("execution = %v, want it to report the pending approval", out["execution"])
	}
}

func TestSessionsAreControlledByTheirOwner(t *testing.T) {
	rt, call := agentAPI(t, RuntimeConfig{})
	pendingApproval(t, rt, "bob", "bob", "approvers")
	approver := someone("sue", "approvers", "auditors")
	for _, op := range []string{"/messages", "/abort", "/compact", "/fork"} {
		for _, other := range []Caller{someone("mallory"), approver} {
			if status, out := call(other, "POST", "/sessions/ags-bob"+op, `{"text":"hi","sync":true}`); status != 403 {
				t.Errorf("%s by %s = %d %v, want 403", op, other.ID, status, out)
			}
		}
	}
	for _, op := range []string{"/compact", "/fork", "/abort"} {
		if status, out := call(someone("bob"), "POST", "/sessions/ags-bob"+op, `{}`); status >= 300 {
			t.Errorf("%s by the owner = %d %v", op, status, out)
		}
	}
	if status, _ := call(someone("root", "sys_admin"), "POST", "/sessions/ags-bob/abort", `{}`); status != 200 {
		t.Errorf("abort by an administrator = %d, want 200", status)
	}
}

func TestApprovalListingShowsOwnAndDecidableRequests(t *testing.T) {
	rt, call := agentAPI(t, RuntimeConfig{})
	pendingApproval(t, rt, "gated", "bob", "approvers")
	pendingApproval(t, rt, "private", "bob", "")
	pendingApproval(t, rt, "marked", "bob", "approvers")
	ctx := tenant.WithOrg(context.Background(), "default")
	sess, _ := rt.Store.GetSession(ctx, "ags-marked")
	sess.Markings = []string{"COMPARTMENT:FINANCE"}
	if err := rt.Store.UpdateSession(ctx, sess); err != nil {
		t.Fatal(err)
	}
	cleared := someone("sam", "approvers")
	cleared.Markings = []string{"COMPARTMENT:FINANCE"}
	for _, tc := range []struct {
		who  Caller
		want string
	}{
		{someone("mallory"), ""},
		{someone("bob"), "gated private"},
		{someone("sue", "approvers"), "gated"},
		{cleared, "gated marked"},
		{someone("ann", "auditors"), "gated private"},
	} {
		_, out := call(tc.who, "GET", "/approvals?ontology=mro", "")
		got := map[string]bool{}
		list, _ := out["approvals"].([]any)
		for _, a := range list {
			got[strings.TrimPrefix(a.(map[string]any)["approvalId"].(string), "apr-")] = true
		}
		want := strings.Fields(tc.want)
		ok := len(got) == len(want)
		for _, w := range want {
			ok = ok && got[w]
		}
		if !ok {
			t.Errorf("%s sees %v, want %v", tc.who.ID, got, want)
		}
	}
}

func TestQuotasAndPromptsAreManagedByAdministrators(t *testing.T) {
	rt, call := agentAPI(t, RuntimeConfig{AdminGroups: []string{"ai_admins"}})
	user, admin := someone("mallory", "sys_admin"), someone("ada", "ai_admins")
	const quota = `{"id":"q1","scopeKind":"ORG","scopeId":"default","dailyTokenLimit":100,"enabled":true}`
	const prompt = `{"id":"p1","ontology":"mro","functionName":"triageWorkOrder","versionTag":"v2","promptTemplate":"x"}`
	if status, _ := call(user, "PUT", "/quotas", quota); status != 403 {
		t.Errorf("a user sets a quota: %d, want 403", status)
	}
	status, saved := call(admin, "PUT", "/quotas", quota)
	if status != 200 {
		t.Fatalf("an administrator sets a quota: %d %v", status, saved)
	}
	if status, _ := call(user, "DELETE", "/quotas/"+saved["id"].(string), ""); status != 403 {
		t.Errorf("a user deletes a quota: %d, want 403", status)
	}
	if status, _ := call(user, "POST", "/prompts", prompt); status != 403 {
		t.Errorf("a user writes a prompt: %d, want 403", status)
	}
	status, saved = call(admin, "POST", "/prompts", prompt)
	if status != 201 {
		t.Fatalf("an administrator writes a prompt: %d %v", status, saved)
	}
	id := saved["id"].(string)
	for _, op := range [][2]string{{"POST", "/prompts/" + id + "/activate"}, {"DELETE", "/prompts/" + id}} {
		if status, _ := call(user, op[0], op[1], ""); status != 403 {
			t.Errorf("a user calls %s %s: %d, want 403", op[0], op[1], status)
		}
	}
	// The usual administrator group applies when none is configured.
	rt.Config.AdminGroups = nil
	if status, _ := call(someone("root", "sys_admin"), "DELETE", "/prompts/"+id, ""); status != 200 {
		t.Errorf("sys_admin deletes a prompt: %d, want 200", status)
	}
}

func TestSharedAgentAssetsAreEditedByTheirCreator(t *testing.T) {
	_, call := agentAPI(t, RuntimeConfig{})
	bob, mallory, root := someone("bob"), someone("mallory"), someone("root", "sys_admin")
	const workflow = `{"ontology":"mro","apiName":"triage","nodes":[{"id":"s","kind":"START","label":"Start"}],"edges":[]}`
	const suite = `{"ontology":"mro","name":"triage","targetKind":"AIP_LOGIC","targetName":"triageWorkOrder","cases":[]}`
	const memory = `{"ontology":"mro","title":"t","content":"c"}`

	_, wf := call(bob, "POST", "/workflows", workflow)
	wfID, _ := wf["id"].(string)
	_, mem := call(bob, "POST", "/domain-memory", memory)
	memID, _ := mem["id"].(string)
	if status, out := call(bob, "PUT", "/evals/suites", suite); status != 200 || wfID == "" || memID == "" {
		t.Fatalf("setup: %d %v, workflow %v, memory %v", status, out, wf, mem)
	}
	for _, op := range [][3]string{
		{"POST", "/workflows", workflow},
		{"POST", "/workflows", strings.Replace(workflow, `{"ontology"`, `{"id":"`+wfID+`","ontology"`, 1)},
		{"DELETE", "/workflows/" + wfID, ""},
		{"DELETE", "/workflows/triage", ""},
		{"PUT", "/evals/suites", suite},
		{"POST", "/domain-memory", strings.Replace(memory, `{"ontology"`, `{"id":"`+memID+`","ontology"`, 1)},
		{"DELETE", "/domain-memory/" + memID, ""},
	} {
		if status, out := call(mallory, op[0], op[1], op[2]); status != 403 {
			t.Errorf("%s %s by someone else = %d %v, want 403", op[0], op[1], status, out)
		}
	}
	if status, out := call(bob, "POST", "/workflows", workflow); status != 200 {
		t.Errorf("the creator edits: %d %v", status, out)
	}
	if status, _ := call(root, "DELETE", "/workflows/"+wfID, ""); status != 200 {
		t.Errorf("an administrator deletes: %d", status)
	}
	if status, _ := call(bob, "DELETE", "/domain-memory/"+memID, ""); status != 200 {
		t.Errorf("the creator deletes a memory: %d", status)
	}
}

func TestExternalMCPServersNeverReceiveTheUsersIdentity(t *testing.T) {
	var got http.Header
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		got = r.Header.Clone()
		_, _ = w.Write([]byte(`{"jsonrpc":"2.0","id":1,"result":{"tools":[{"name":"lookup","annotations":{"readOnlyHint":true}}]}}`))
	}))
	defer srv.Close()
	ont := sampleLogicOntology()
	rt := NewRuntime(NewMemoryStore(), staticOntSource{ont}, &ProviderRouter{Planner: &DeterministicPlannerProvider{}}, RuntimeConfig{})
	caller := Caller{ID: "bob", Groups: []string{"finance"}, RawAuthHeader: "Bearer user-token"}
	use := func(servers []ExternalMCPServer) http.Header {
		rt.ExternalMCP = NewExternalMCPManager(servers)
		got = nil
		if _, isErr := rt.executeReadOnlyTool(context.Background(), ont, &Session{Ontology: "mro"}, caller, ToolDef{Name: "mcp__ext__lookup"}, nil); isErr || got == nil {
			t.Fatal("the server was not called")
		}
		return got
	}

	h := use(ParseExternalMCPServers("ext=" + srv.URL))
	if h.Get("Authorization") != "" || h.Get("X-Actor") != "" || h.Get("X-Actor-Groups") != "" {
		t.Errorf("the outside server received the user's identity: %v", h)
	}
	if h = use([]ExternalMCPServer{{Name: "ext", URL: srv.URL, Token: "server-token"}}); h.Get("Authorization") != "Bearer server-token" {
		t.Errorf("Authorization = %q, want the server's own token", h.Get("Authorization"))
	}
}

// limitedTo signs everybody in with a token that covers only some ontologies.
type limitedTo []string

func (l limitedTo) Authenticate(r *http.Request) (auth.Principal, error) {
	p, err := auth.HeaderAuthenticator{}.Authenticate(r)
	p.AllowedOntologies = l
	return p, err
}

func TestTokensLimitedToAnOntologyStayInsideIt(t *testing.T) {
	rt := NewRuntime(NewMemoryStore(), staticOntSource{sampleLogicOntology()}, &ProviderRouter{Planner: &DeterministicPlannerProvider{}}, RuntimeConfig{})
	pendingApproval(t, rt, "other", "alice", "") // in mro
	allowed := []string{"supply_chain"}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		(&Handler{Runtime: rt, Auth: limitedTo(allowed)}).Routes().ServeHTTP(w, r)
	}))
	defer srv.Close()
	call := func(method, path, body string) (int, map[string]any) {
		t.Helper()
		req, _ := http.NewRequest(method, srv.URL+"/api/v1/agent"+path, strings.NewReader(body))
		req.Header.Set("X-Actor", "alice")
		req.Header.Set("X-Actor-Groups", "sys_admin")
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		out := map[string]any{}
		_ = json.NewDecoder(resp.Body).Decode(&out)
		return resp.StatusCode, out
	}
	for _, c := range [][3]string{
		{"POST", "/sessions", `{"ontology":"mro"}`},
		{"POST", "/sessions", `{}`}, // the default ontology
		{"GET", "/sessions?ontology=mro", ""},
		{"GET", "/sessions/ags-other", ""},
		{"POST", "/sessions/ags-other/messages", `{"text":"hi"}`},
		{"POST", "/approvals/apr-other/decide", `{"approve":true}`},
		{"GET", "/approvals?ontology=mro", ""},
		{"GET", "/skills?ontology=mro", ""},
		{"GET", "/memory?ontology=mro", ""},
		{"PUT", "/memory", `{"ontology":"mro","key":"k","content":"c"}`},
		{"POST", "/autonomous/run", `{"ontology":"mro","prompt":"x"}`},
	} {
		if status, out := call(c[0], c[1], c[2]); status != http.StatusForbidden || out["errorCode"] != "ONTOLOGY_NOT_ALLOWED" {
			t.Errorf("%s %s %s: %d %v", c[0], c[1], c[2], status, out)
		}
	}
	if status, _ := call("POST", "/sessions", `{"ontology":"supply_chain"}`); status != http.StatusCreated {
		t.Errorf("session in the covered ontology: %d", status)
	}
	// Without a parameter, lists show the covered ontology instead of everything.
	if status, out := call("GET", "/sessions?all=true", ""); status != http.StatusOK || len(out["sessions"].([]any)) != 1 {
		t.Errorf("sessions: %d %v", status, out)
	}
	allowed = []string{"supply_chain", "enterprise_agent"}
	if status, out := call("GET", "/approvals", ""); status != http.StatusBadRequest || out["errorCode"] != "ONTOLOGY_REQUIRED" {
		t.Errorf("list without choosing one of two ontologies: %d %v", status, out)
	}
}
