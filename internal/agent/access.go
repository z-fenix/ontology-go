package agent

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/acme/ontology/internal/auth"
	"github.com/acme/ontology/internal/authz"
	"github.com/acme/ontology/internal/compassguard"
	"github.com/acme/ontology/internal/omsclient"
	"github.com/acme/ontology/internal/tenant"
)

// defaultAdminGroups administer the agent service when RuntimeConfig.AdminGroups is empty.
var defaultAdminGroups = []string{"sys_admin", "platform_admin"}

// accessError refuses a request. Its code reaches API clients; an empty code leaves the choice to the handler.
type accessError struct {
	Status  int // 403 when zero
	Code    string
	Message string
}

func (e *accessError) Error() string { return "FORBIDDEN: " + e.Message }

func forbidden(format string, args ...any) error {
	return &accessError{Message: fmt.Sprintf(format, args...)}
}

// writeDenied answers a refused request and reports whether err was one.
func writeDenied(w http.ResponseWriter, err error, fallbackCode string) bool {
	var denied *accessError
	if !errors.As(err, &denied) {
		return false
	}
	status, code := denied.Status, denied.Code
	if status == 0 {
		status = http.StatusForbidden
	}
	if code == "" {
		code = fallbackCode
	}
	writeJSON(w, status, map[string]any{"errorCode": code, "message": denied.Message})
	return true
}

// person is who is accountable for a request: the user an agent acts for, or the caller itself.
func (c Caller) person() string {
	if c.OnBehalfOf != "" {
		return c.OnBehalfOf
	}
	return c.ID
}

// mayUse refuses an ontology that the caller's token does not cover.
func (c Caller) mayUse(ontology string) error {
	if c.Ontologies == nil || slices.Contains(c.Ontologies, ontology) {
		return nil
	}
	return &accessError{Code: "ONTOLOGY_NOT_ALLOWED", Message: fmt.Sprintf("this token may not be used for ontology %q", ontology)}
}

// listedOntology returns the ontology a list request asks for ("" for all). A token limited to some ontologies
// never lists others: without the parameter it gets its only one, or has to choose.
func (h *Handler) listedOntology(w http.ResponseWriter, r *http.Request, c Caller) (string, bool) {
	ont := strings.TrimSpace(r.URL.Query().Get("ontology"))
	if ont == "" && len(c.Ontologies) == 1 {
		ont = c.Ontologies[0]
	}
	if ont == "" && c.Ontologies != nil {
		writeDenied(w, &accessError{Status: http.StatusBadRequest, Code: "ONTOLOGY_REQUIRED",
			Message: fmt.Sprintf("this token is limited to the ontologies %v: name one with ?ontology=", c.Ontologies)}, "")
		return "", false
	}
	if ont != "" && writeDenied(w, c.mayUse(ont), "") {
		return "", false
	}
	return ont, true
}

func (c Caller) hasAnyGroup(groups ...string) bool { return slices.ContainsFunc(groups, c.HasGroup) }

// isAny reports whether the caller, or the user it acts for, is one of ids.
func (c Caller) isAny(ids ...string) bool {
	return slices.ContainsFunc(ids, func(id string) bool { return id != "" && (id == c.ID || id == c.OnBehalfOf) })
}

func (rt *Runtime) isAdmin(c Caller) bool {
	if len(rt.Config.AdminGroups) > 0 {
		return c.hasAnyGroup(rt.Config.AdminGroups...)
	}
	return c.hasAnyGroup(defaultAdminGroups...)
}

// requireAdmin guards settings that apply to everyone, such as quotas and prompt versions.
func (h *Handler) requireAdmin(fn authedHandler) http.HandlerFunc {
	return h.requireAuth(func(w http.ResponseWriter, r *http.Request, caller Caller) {
		if !h.Runtime.isAdmin(caller) {
			writeDenied(w, forbidden("only an administrator of the agent service may change this"), "FORBIDDEN")
			return
		}
		fn(w, r, caller)
	})
}

// requireEditor refuses to change a shared asset that belongs to someone else.
func (rt *Runtime) requireEditor(c Caller, createdBy, what string) error {
	if c.isAny(createdBy) || rt.isAdmin(c) {
		return nil
	}
	return forbidden("%s belongs to %q; only its creator or an administrator may change it", what, createdBy)
}

// readSession checks who may read a session: its owner, auditors, approvers and administrators, who must also
// hold every marking the session picked up.
func (rt *Runtime) readSession(c Caller, sess *Session) error {
	if sess.ActorID != c.ID && !c.hasAnyGroup("auditors", "approvers", "sys_admin") {
		return forbidden("cannot read another user's session")
	}
	if err := c.mayUse(sess.Ontology); err != nil {
		return err
	}
	if !authz.SatisfiesMarkings(c.Markings, sess.Markings) {
		return &accessError{Code: "MARKING_REQUIRED", Message: "session contains CBAC markings not held by caller"}
	}
	return nil
}

// ownSession checks who may continue a session or change its history: only its owner, because it runs with the
// owner's identity.
func (rt *Runtime) ownSession(c Caller, sess *Session) error {
	if sess.ActorID != c.ID {
		return forbidden("session belongs to %s", sess.ActorID)
	}
	if err := c.mayUse(sess.Ontology); err != nil {
		return err
	}
	if !authz.SatisfiesMarkings(c.Markings, sess.Markings) {
		return &accessError{Code: "MARKING_REQUIRED", Message: fmt.Sprintf("session requires CBAC markings %v", authz.MissingMarkings(c.Markings, sess.Markings))}
	}
	return nil
}

// withSession loads the session of the request, applies check and answers failures itself.
func (h *Handler) withSession(w http.ResponseWriter, r *http.Request, id string, check func(*Session) error) (*Session, bool) {
	sess, err := h.Runtime.Store.GetSession(r.Context(), id)
	if err == nil {
		if err = check(sess); err == nil {
			return sess, true
		}
	}
	switch {
	case writeDenied(w, err, "FORBIDDEN"):
	case errors.Is(err, ErrNotFound):
		writeJSON(w, http.StatusNotFound, map[string]any{"errorCode": "SESSION_NOT_FOUND", "message": "session not found"})
	default:
		writeJSON(w, http.StatusInternalServerError, map[string]any{"errorCode": "GET_FAILED", "message": err.Error()})
	}
	return nil, false
}

// authorizeDecision applies separation of duties to an agent approval. A request without an approver role is a
// confirmation and belongs to the session owner alone. Every other request needs somebody in the role who is
// not the requester; the requester may only withdraw it.
func authorizeDecision(app *Approval, sess *Session, decider Caller, approve bool) error {
	if err := decider.mayUse(sess.Ontology); err != nil {
		return err
	}
	if app.RequiredApproverRole == "" {
		if decider.ID != sess.ActorID {
			return forbidden("approval %s is a confirmation only %s can give", app.ApprovalID, sess.ActorID)
		}
		return nil
	}
	if decider.isAny(app.RequesterID, sess.ActorID) {
		if approve {
			return &accessError{Code: "SELF_APPROVAL_FORBIDDEN", Message: fmt.Sprintf("%s requested this; another approver must decide it", decider.person())}
		}
		return nil
	}
	if !decider.hasAnyGroup(app.RequiredApproverRole, "approvers", "sys_admin") {
		return forbidden("approval %s requires group %q (caller %s has %v)", app.ApprovalID, app.RequiredApproverRole, decider.ID, decider.Groups)
	}
	return nil
}

// keepCaller remembers who a paused session or workflow run belongs to, so that it continues with that identity
// and not with the approver's. Credentials stay in memory only.
func (rt *Runtime) keepCaller(key string, c Caller) {
	rt.mu.Lock()
	defer rt.mu.Unlock()
	if rt.paused == nil {
		rt.paused = map[string]Caller{}
	}
	rt.paused[key] = c
}

// takeCaller returns the identity a paused session or run continues with. After a restart the credentials are
// gone: the rest then runs without any, and services that need them refuse until the owner acts again.
func (rt *Runtime) takeCaller(key string, current, owner Caller) Caller {
	rt.mu.Lock()
	kept, ok := rt.paused[key]
	delete(rt.paused, key)
	rt.mu.Unlock()
	switch {
	case current.ID == owner.ID:
		return current
	case ok && kept.ID == owner.ID:
		return kept
	}
	return owner
}

// openedApproval returns the id of the approval request an action-service call opened instead of taking effect.
func openedApproval(out map[string]any) string {
	if commit, ok := out["commit"].(map[string]any); ok {
		out = commit
	}
	if strArg(out, "status") != "PENDING_APPROVAL" {
		return ""
	}
	return strArg(out, "approvalId")
}

// ---------- Workflow runs ----------

func workflowCallerKey(runID string) string { return "workflow:" + runID }

// starter is who the steps of the run act as: the person who started it, or the agent that did so for them.
func (run *WorkflowRun) starter(ctx context.Context) Caller {
	c := Caller{ID: run.TriggeredBy, OrgID: tenant.OrgFrom(ctx)}
	if run.StartedVia != "" {
		c.ID, c.Kind, c.OnBehalfOf = run.StartedVia, auth.KindAgent, run.TriggeredBy
	}
	return c
}

// runIdentity is who a workflow run acts as while it advances.
type runIdentity struct {
	mu     sync.Mutex
	caller Caller
	// renew obtains new credentials. It is nil while whoever the run acts as drives it with a request of their own.
	renew func(context.Context) (string, error)
}

// known returns the identity as it is.
func (id *runIdentity) known() Caller {
	id.mu.Lock()
	defer id.mu.Unlock()
	return id.caller
}

// current returns the identity with credentials that are still good for a while.
func (id *runIdentity) current(ctx context.Context) (Caller, error) {
	id.mu.Lock()
	defer id.mu.Unlock()
	if id.renew == nil || auth.Outlives(id.caller.RawAuthHeader, time.Minute) {
		return id.caller, nil
	}
	header, err := id.renew(ctx)
	if err == nil && header != "" {
		id.caller.RawAuthHeader = header
	}
	return id.caller, err
}

// errWaitForRequester means that a step can only go on with credentials that the starter of the run brings.
var errWaitForRequester = errors.New("REQUESTER_NEEDED")

// nodeCaller returns who a step acts as. A step that calls other services waits with errWaitForRequester if it would
// need the starter's credentials and they have run out. It fails if the starter may not act any more.
func (rt *Runtime) nodeCaller(ctx context.Context, who *runIdentity, def *WorkflowDef, run *WorkflowRun, node WorkflowNode) (Caller, error) {
	if node.Kind != WFNodeActionExec && !(node.Kind == WFNodeLogicFn && run.ProviderMode != ProviderModeReplay && rt.logicReads(ctx, def.Ontology, node.Config.LogicFunction)) {
		return who.known(), nil
	}
	c, err := who.current(ctx)
	switch {
	case errors.Is(err, auth.ErrRequesterRefused):
		return c, fmt.Errorf("REQUESTER_REFUSED: the run cannot go on as %s, who started it: %w", run.TriggeredBy, err)
	case err != nil:
		return c, fmt.Errorf("%w: %s, who started the run, has to come back for it to go on: %w", errWaitForRequester, run.TriggeredBy, err)
	}
	return c, nil
}

// logicReads reports whether a logic function may read data as its caller.
func (rt *Runtime) logicReads(ctx context.Context, ontology, function string) bool {
	if rt.Ontologies == nil {
		return false
	}
	ont, err := rt.Ontologies.Active(omsclient.WithOntology(ctx, ontology))
	if err != nil {
		return false // executing the function reports it
	}
	ft := ont.FunctionTypes[strings.TrimSpace(function)]
	return ft != nil && ft.LLM != nil && (len(ft.LLM.AllowedTools) > 0 || ft.LLM.Prompt.ContextMaxHops > 0)
}

// workflowDigest identifies the steps of a workflow, so that an approval only covers what the approver saw.
func workflowDigest(def *WorkflowDef) string {
	b, _ := json.Marshal(struct {
		N []WorkflowNode
		E []WorkflowEdge
	}{def.Nodes, def.Edges})
	sum := sha256.Sum256(b)
	return hex.EncodeToString(sum[:])
}

var errWorkflowChanged = &accessError{Status: http.StatusConflict, Code: "WORKFLOW_CHANGED",
	Message: "the workflow definition changed after this run asked for approval; start a new run"}

// authorizeCheckpoint decides who may resume a run at an approval step. With an approver role it must be somebody
// in that role who did not start the run; whoever started it may only withdraw. Without a role the step is a
// confirmation by whoever started the run, or by an administrator.
func (rt *Runtime) authorizeCheckpoint(c Caller, run *WorkflowRun, def *WorkflowDef, role string, approve, overrides bool) error {
	if err := c.mayUse(run.Ontology); err != nil {
		return err
	}
	starter := c.isAny(run.TriggeredBy)
	switch {
	case role == "" && !starter && !rt.isAdmin(c):
		return forbidden("only %s, who started run %s, can confirm this step", run.TriggeredBy, run.ID)
	case role != "" && starter && approve:
		return &accessError{Code: "SELF_APPROVAL_FORBIDDEN", Message: fmt.Sprintf("%s started this run; another approver must decide it", c.person())}
	case role != "" && !starter && !c.hasAnyGroup(role, "sys_admin") && !slices.Contains(c.Roles, role):
		return forbidden("this step requires approver role %q", role)
	case overrides && !starter:
		return forbidden("only %s, who started run %s, can change its inputs", run.TriggeredBy, run.ID)
	}
	if digest := strArg(run.CheckpointPayload, "definitionDigest"); approve && digest != "" && digest != workflowDigest(def) {
		return errWorkflowChanged
	}
	return nil
}

// authorizeRetry lets whoever started a run retry the step that failed, or continue it where it waits for them. What
// an approver signed off stays as it was: neither the inputs nor the definition may differ.
func (rt *Runtime) authorizeRetry(c Caller, run *WorkflowRun, def *WorkflowDef, overrides bool) error {
	if !c.isAny(run.TriggeredBy) {
		return forbidden("only %s, who started run %s, can continue it", run.TriggeredBy, run.ID)
	}
	if err := c.mayUse(run.Ontology); err != nil {
		return err
	}
	for _, st := range run.NodeStates {
		out, _ := st.Output.(map[string]any)
		if st.Kind != WFNodeHumanApproval || strArg(out, "approverRole") == "" || st.Status != "SUCCEEDED" {
			continue
		}
		if overrides {
			return forbidden("run %s was approved with its inputs; they cannot change afterwards", run.ID)
		}
		if strArg(out, "definitionDigest") != workflowDigest(def) {
			return errWorkflowChanged
		}
	}
	return nil
}

// canSeeRun tells who may read a run and its data: whoever started it, the approvers of its steps, auditors and
// administrators.
func (rt *Runtime) canSeeRun(c Caller, run *WorkflowRun) bool {
	if c.mayUse(run.Ontology) != nil {
		return false
	}
	return c.HasGroup("auditors") || rt.mayCancelRun(c, run)
}

// mayCancelRun tells who may cancel a run: everyone who may see it except auditors, who only read.
func (rt *Runtime) mayCancelRun(c Caller, run *WorkflowRun) bool {
	if c.mayUse(run.Ontology) != nil {
		return false
	}
	if c.isAny(run.TriggeredBy) || rt.isAdmin(c) {
		return true
	}
	for _, st := range run.NodeStates {
		out, _ := st.Output.(map[string]any)
		role := strArg(out, "approverRole")
		if st.Kind == WFNodeHumanApproval && role != "" && (c.HasGroup(role) || slices.Contains(c.Roles, role)) {
			return true
		}
	}
	return false
}

// ---------- Shared assets ----------

func (rt *Runtime) compassSubject(c Caller) compassguard.Subject {
	return compassguard.Subject{
		ID:       c.ID,
		Groups:   c.Groups,
		Markings: c.Markings,
		IsAdmin:  rt.isAdmin(c) || strings.EqualFold(c.Kind, "SERVICE"),
	}
}

func (rt *Runtime) checkWorkflowCompass(ctx context.Context, c Caller, def *WorkflowDef) (compassguard.Decision, error) {
	if rt.Compass == nil || def == nil || strings.EqualFold(c.Kind, "SERVICE") {
		return compassguard.Decision{Allowed: true}, nil
	}
	dec, err := rt.Compass.Evaluate(ctx, rt.compassSubject(c), compassguard.KindAgentWorkflow, def.Ontology, def.ID, def.APIName)
	if err != nil {
		return compassguard.Decision{}, err
	}
	if !dec.Allowed {
		return dec, &accessError{Status: dec.DenialStatus, Code: dec.DenialCode, Message: dec.DenialMessage}
	}
	return dec, nil
}

// editableWorkflow returns the stored workflow that saving def would replace, if caller may replace it.
func (rt *Runtime) editableWorkflow(ctx context.Context, c Caller, def *WorkflowDef) (*WorkflowDef, error) {
	if err := c.mayUse(def.Ontology); err != nil {
		return nil, err
	}
	list, err := rt.Workflows.ListWorkflowDefs(ctx, "")
	if err != nil {
		return nil, err
	}
	var found *WorkflowDef
	for i := range list {
		if d := &list[i]; (def.ID != "" && d.ID == def.ID) || (d.Ontology == def.Ontology && d.APIName == def.APIName) {
			dec, cerr := rt.checkWorkflowCompass(ctx, c, d)
			if cerr != nil {
				return nil, cerr
			}
			if compassguard.RoleRank(dec.GrantedRole) >= compassguard.RoleRank(compassguard.RoleEditor) {
				if err := c.mayUse(d.Ontology); err != nil {
					return nil, err
				}
			} else if err := errors.Join(c.mayUse(d.Ontology), rt.requireEditor(c, d.CreatedBy, "workflow "+d.APIName)); err != nil {
				return nil, err
			}
			found = d
		}
	}
	return found, nil
}

// editableSuite is editableWorkflow for evaluation suites.
func (rt *Runtime) editableSuite(ctx context.Context, c Caller, suite *EvalSuite) (*EvalSuite, error) {
	if err := c.mayUse(suite.Ontology); err != nil {
		return nil, err
	}
	list, err := rt.Evals.ListSuites(ctx, "")
	if err != nil {
		return nil, err
	}
	var found *EvalSuite
	for i := range list {
		if s := &list[i]; (suite.ID != "" && s.ID == suite.ID) || (s.Ontology == suite.Ontology && s.Name == suite.Name) {
			if err := errors.Join(c.mayUse(s.Ontology), rt.requireEditor(c, s.CreatedBy, "evaluation suite "+s.Name)); err != nil {
				return nil, err
			}
			found = s
		}
	}
	return found, nil
}

// ParseExternalMCPTokens parses "name=token,other=vault://ref" into the tokens the platform presents to external
// MCP servers. resolve looks up secret references and may be nil.
func ParseExternalMCPTokens(raw string, resolve func(string) (string, error)) (map[string]string, error) {
	out := map[string]string{}
	for _, part := range strings.Split(raw, ",") {
		if strings.TrimSpace(part) == "" {
			continue
		}
		name, token, ok := strings.Cut(part, "=")
		name, token = strings.TrimSpace(name), strings.TrimSpace(token)
		if !ok || name == "" || token == "" {
			return nil, errors.New("external MCP tokens must be written as name=token")
		}
		if resolve != nil {
			v, err := resolve(token)
			if err != nil {
				return nil, fmt.Errorf("token of external MCP server %s: %w", name, err)
			}
			token = v
		}
		out[name] = token
	}
	return out, nil
}
