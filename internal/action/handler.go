package action

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/go-chi/chi/v5"

	"github.com/acme/ontology/internal/objstore"
	"github.com/acme/ontology/internal/omsclient"
	"github.com/acme/ontology/internal/platform/apperr"
	"github.com/acme/ontology/internal/platform/httpx"
	"github.com/acme/ontology/internal/platform/usage"
	"github.com/acme/ontology/internal/tenant"
)

// IdentityFunc extracts the caller from a request. Production MUST verify an OIDC JWT
// (Spec §8.1); HeaderIdentity is for local development only.
type IdentityFunc func(r *http.Request) (Actor, error)

// HeaderIdentity trusts X-Actor / X-Org-Id / X-Actor-Kind / X-On-Behalf-Of / X-Actor-Groups / X-Actor-Roles / X-Actor-Markings. Dev only.
func HeaderIdentity(r *http.Request) (Actor, error) {
	orgID, err := tenant.NormalizeOrgID(r.Header.Get(tenant.OrgHeader))
	if err != nil {
		return Actor{}, apperr.BadRequest("INVALID_ORG", "%v", err)
	}
	a := Actor{
		ID:         r.Header.Get("X-Actor"),
		OrgID:      orgID,
		Kind:       ActorKind(strings.ToUpper(r.Header.Get("X-Actor-Kind"))),
		OnBehalfOf: r.Header.Get("X-On-Behalf-Of"),
		Clearance:  strings.TrimSpace(r.Header.Get("X-Actor-Clearance")),
	}
	if a.ID == "" {
		return a, apperr.New(http.StatusUnauthorized, "UNAUTHENTICATED", "missing X-Actor header")
	}
	if a.Kind == "" {
		a.Kind = ActorUser
	}
	if a.Kind != ActorUser && a.Kind != ActorAgent && a.Kind != ActorService {
		return a, apperr.BadRequest("INVALID_ACTOR", "X-Actor-Kind must be USER, AGENT or SERVICE")
	}
	splitCSV := func(raw string) []string {
		var out []string
		for _, part := range strings.Split(raw, ",") {
			if p := strings.TrimSpace(part); p != "" {
				out = append(out, p)
			}
		}
		return out
	}
	if g := r.Header.Get("X-Actor-Groups"); g != "" {
		a.Groups = splitCSV(g)
	}
	if roles := r.Header.Get("X-Actor-Roles"); roles != "" {
		a.Roles = splitCSV(roles)
	}
	if m := r.Header.Get("X-Actor-Markings"); m != "" {
		a.Markings = splitCSV(m)
	}
	if dm := r.Header.Get("X-Actor-Declassify-Markings"); dm != "" {
		a.DeclassifyMarkings = splitCSV(dm)
	}
	a.Justification = requestJustification(r)
	if reqP := strings.TrimSpace(r.Header.Get("X-Onto-Purpose")); reqP != "" {
		a.RequestedPurpose = reqP
		reqList := splitCSV(reqP)
		if grantedRaw := strings.TrimSpace(r.Header.Get("X-Actor-Purposes")); grantedRaw != "" {
			gset := map[string]bool{}
			for _, g := range splitCSV(grantedRaw) {
				gset[g] = true
			}
			for _, rp := range reqList {
				if gset[rp] {
					a.AuthorizedPurposes = append(a.AuthorizedPurposes, rp)
				}
			}
		} else {
			a.AuthorizedPurposes = reqList
		}
		if len(a.AuthorizedPurposes) > 0 {
			a.Purpose = a.AuthorizedPurposes[0]
		}
	}
	a.EmergencySessionID = strings.TrimSpace(r.Header.Get("X-Emergency-Session-Id"))
	return a, nil
}

// Handler exposes the Action Service HTTP API (Spec §7.8).
type Handler struct {
	Engine            *Engine
	Committer         Committer
	Ontology          string          // default ontology apiName when single-ontology mode is used
	AllowedOntologies map[string]bool // optional allowlist for multi-ontology hosting
	AllowAnyOntology  bool            // when true, route any {ont} through omsclient.Registry
	Identity          IdentityFunc
	MaxBatch          int
	// Audit serves the run-listing endpoints; nil disables them (501).
	Audit AuditStore
	// AuditGroups may read every run; everyone else sees only their own.
	AuditGroups []string
	// Limiter rate-limits validate/apply per actor and action type; nil disables limiting.
	Limiter *Limiter
	// Eraser serves physical object erasure and anti-resync tombstone management.
	Eraser ObjectEraser
	// Merger serves governed master-data entity resolution merge and unmerge operations.
	Merger EntityMerger
	// JobStore and JobWorker back persistent asynchronous bulk action jobs (edits.action_job).
	JobStore  ActionJobStore
	JobWorker *ActionJobWorker
	// CartStore backs persistent collaborative Workshop action carts (edits.workshop_action_cart).
	CartStore WorkshopCartStore
	// Usage records lock-free daily asset usage telemetry.
	Usage *usage.Recorder
}

// Routes mounts the endpoints.
func (h *Handler) Routes() http.Handler {
	r := chi.NewRouter()
	r.Get("/healthz", func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusOK) })
	wrap := func(fn http.HandlerFunc) http.HandlerFunc {
		return h.withOntology(fn)
	}
	wrapActor := func(fn http.HandlerFunc) http.HandlerFunc {
		return h.withActor(fn)
	}
	r.Get("/api/v1/approvals", wrapActor(h.listAllApprovals))
	r.Route("/api/v1/approvals/delegations", func(r chi.Router) {
		r.Get("/", wrapActor(h.listApprovalDelegations))
		r.Post("/", wrapActor(h.createApprovalDelegation))
		r.Delete("/{id}", wrapActor(h.revokeApprovalDelegation))
	})
	r.Route("/api/v1/ontologies/{ont}", func(r chi.Router) {
		r.Post("/actions/applyBatch", wrap(h.applyBatch))
		r.Post("/actions/{action}/validate", wrap(h.run(ModeValidate)))
		r.Post("/actions/{action}/apply", wrap(h.run(ModeApply)))
		r.Post("/actions/{action}/applyBatch", wrap(h.applyBatch))
		r.Post("/actions/{action}/jobs", wrap(h.createActionJob))
		r.Post("/actions/{action}/import/jobs", wrap(h.createImportActionJob))
		r.Get("/actions/jobs/{jobId}", wrap(h.getActionJob))
		r.Get("/actions/jobs/{jobId}/errors.csv", wrap(h.getActionJobErrorsCSV))
		r.Post("/actions/jobs/{jobId}/cancel", wrap(h.cancelActionJob))
		r.Get("/actionJobs", wrap(h.listActionJobs))
		r.Get("/actionJobs/{jobId}", wrap(h.getActionJob))
		r.Get("/actionJobs/{jobId}/errors.csv", wrap(h.getActionJobErrorsCSV))
		r.Post("/actionJobs/{jobId}/cancel", wrap(h.cancelActionJob))
		r.Post("/import/preview", wrap(h.importPreview))
		r.Post("/import/commit", wrap(h.importCommit))
		r.Get("/actionRuns", wrap(h.listRuns))
		r.Get("/actionRuns/{rid}", wrap(h.getRun))
		r.Get("/actionRuns/{rid}/edits", wrap(h.getRunEdits))
		r.Post("/actionRuns/{rid}/undo", wrap(h.undoRun))
		r.Get("/approvals", wrap(h.listApprovals))
		r.Get("/approvals/{id}", wrap(h.getApproval))
		r.Post("/approvals/{id}/approve", wrap(h.approveRequest))
		r.Post("/approvals/{id}/reject", wrap(h.rejectRequest))
		r.Post("/approvals/{id}/execute", wrap(h.executeApprovedRequest))
		r.Get("/scheduled-actions", wrap(h.listScheduledActions))
		r.Post("/scheduled-actions/{id}/cancel", wrap(h.cancelScheduledAction))
		r.Post("/scenarios", wrap(h.createScenario))
		r.Get("/scenarios", wrap(h.listScenarios))
		r.Post("/scenarios/compare", wrap(h.compareScenarios))
		r.Post("/scenarios/compose", wrap(h.composeScenarios))
		r.Post("/scenarios/sweep", wrap(h.sweepScenarioParameters))
		r.Post("/scenarios/sweep/materialize", wrap(h.materializeScenarioSweep))
		r.Get("/scenarios/{scenarioId}", wrap(h.getScenario))
		r.Get("/scenarios/{scenarioId}/shares", wrap(h.listScenarioShares))
		r.Post("/scenarios/{scenarioId}/shares", wrap(h.upsertScenarioShare))
		r.Delete("/scenarios/{scenarioId}/shares/{shareId}", wrap(h.deleteScenarioShare))
		r.Post("/scenarios/{scenarioId}/fork", wrap(h.forkScenario))
		r.Post("/scenarios/{scenarioId}/rebase", wrap(h.rebaseScenario))
		r.Delete("/scenarios/{scenarioId}/steps/{actionRid}", wrap(h.removeScenarioStep))
		r.Post("/scenarios/{scenarioId}/propose", wrap(h.proposeScenario))
		r.Post("/scenarios/{scenarioId}/validate-invariants", wrap(h.validateScenarioInvariants))
		r.Post("/scenarios/{scenarioId}/commit", wrap(h.commitScenario))
		r.Post("/scenarios/{scenarioId}/discard", wrap(h.discardScenario))
		r.Post("/scenarios/{scenarioId}/upgrade", wrap(h.upgradeScenario))
		r.Route("/workshop-apps/{app}/cart", func(r chi.Router) {
			r.Get("/", wrap(h.getWorkshopCart))
			r.Put("/", wrap(h.putWorkshopCart))
			r.Delete("/", wrap(h.deleteWorkshopCart))
			r.Post("/submit", wrap(h.submitWorkshopCart))
		})
		r.Post("/objects/{type}/{pk}/erase", wrap(h.eraseObject))
		r.Post("/objects/{type}/merge", wrap(h.mergeObjects))
		r.Get("/merges", wrap(h.listMerges))
		r.Post("/merges/{mergeId}/unmerge", wrap(h.unmergeObjects))
		r.Get("/erasure/tombstones", wrap(h.listErasureTombstones))
		r.Delete("/erasure/tombstones/{type}/{pk}", wrap(h.clearErasureTombstone))
	})
	return r
}

type applyBody struct {
	ActionType               string         `json:"actionType,omitempty"`
	StepID                   string         `json:"stepId,omitempty"`
	Parameters               map[string]any `json:"parameters"`
	OntologyVersion          *int64         `json:"ontologyVersion,omitempty"`
	ScheduledAt              string         `json:"scheduledAt,omitempty"`
	ReturnEdits              bool           `json:"returnEdits,omitempty"`
	SimulatedWebhookResponse map[string]any `json:"simulatedWebhookResponse,omitempty"`
}

const maxBatchBodyBytes = 16 << 20

func decode(w http.ResponseWriter, r *http.Request, v any) error {
	return decodeLimit(w, r, v, 1<<20)
}

func decodeLimit(w http.ResponseWriter, r *http.Request, v any, maxBytes int64) error {
	var buf bytes.Buffer
	if _, err := buf.ReadFrom(http.MaxBytesReader(w, r.Body, maxBytes)); err != nil {
		return apperr.BadRequest("INVALID_BODY", "cannot read body: %v", err)
	}
	dec := json.NewDecoder(&buf)
	dec.UseNumber() // keep integer precision; coerce() understands json.Number
	dec.DisallowUnknownFields()
	if err := dec.Decode(v); err != nil {
		return apperr.BadRequest("INVALID_BODY", "invalid request body: %v", err)
	}
	return nil
}

func (h *Handler) servesOntology(ont string) bool {
	if ont == "" {
		return false
	}
	if h.AllowAnyOntology {
		return true
	}
	if len(h.AllowedOntologies) > 0 {
		return h.AllowedOntologies[ont]
	}
	return ont == h.Ontology
}

func (h *Handler) requestOntology(r *http.Request) string {
	if ont := chi.URLParam(r, "ont"); ont != "" {
		return ont
	}
	return h.Ontology
}

type actorCtxKey struct{}

func (h *Handler) withOntology(next http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		ont := chi.URLParam(r, "ont")
		if !h.servesOntology(ont) {
			httpx.WriteError(w, r, apperr.New(http.StatusNotFound, "ONTOLOGY_NOT_FOUND", "ontology %q is not served here", ont))
			return
		}
		actor, err := h.Identity(r)
		if err != nil {
			httpx.WriteError(w, r, err)
			return
		}
		ctx := omsclient.WithOntology(r.Context(), ont)
		if actor.OrgID != "" {
			ctx = tenant.WithOrg(ctx, actor.OrgID)
		}
		branch := strings.TrimSpace(r.Header.Get(tenant.BranchHeader))
		if branch == "" {
			branch = strings.TrimSpace(r.URL.Query().Get("branch"))
		}
		branch = tenant.NormalizeBranch(branch)
		ctx = tenant.WithBranch(ctx, branch)
		if branch != tenant.DefaultBranch {
			w.Header().Set(tenant.BranchHeader, branch)
		}
		if fnVer := strings.TrimSpace(r.Header.Get(tenant.FunctionVersionHeader)); fnVer != "" {
			ctx = tenant.WithFunctionVersion(ctx, fnVer)
		}
		ctx = objstore.WithCallerMarkings(ctx, actor.Markings)
		ctx = context.WithValue(ctx, actorCtxKey{}, actor)
		next(w, r.WithContext(ctx))
	}
}

func (h *Handler) withActor(next http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		actor, err := h.Identity(r)
		if err != nil {
			httpx.WriteError(w, r, err)
			return
		}
		ctx := r.Context()
		if actor.OrgID != "" {
			ctx = tenant.WithOrg(ctx, actor.OrgID)
		}
		ctx = objstore.WithCallerMarkings(ctx, actor.Markings)
		ctx = context.WithValue(ctx, actorCtxKey{}, actor)
		next(w, r.WithContext(ctx))
	}
}

func (h *Handler) prepareActor(w http.ResponseWriter, r *http.Request) (Actor, bool) {
	if actor, ok := r.Context().Value(actorCtxKey{}).(Actor); ok {
		return actor, true
	}
	actor, err := h.Identity(r)
	if err != nil {
		httpx.WriteError(w, r, err)
		return Actor{}, false
	}
	return actor, true
}

func (h *Handler) prepare(w http.ResponseWriter, r *http.Request) (Actor, bool) {
	if actor, ok := r.Context().Value(actorCtxKey{}).(Actor); ok {
		return actor, true
	}
	ont := chi.URLParam(r, "ont")
	if !h.servesOntology(ont) {
		httpx.WriteError(w, r, apperr.New(http.StatusNotFound, "ONTOLOGY_NOT_FOUND", "ontology %q is not served here", ont))
		return Actor{}, false
	}
	actor, err := h.Identity(r)
	if err != nil {
		httpx.WriteError(w, r, err)
		return Actor{}, false
	}
	return actor, true
}

func causalDepthHeader(r *http.Request, actor Actor) int {
	if actor.Kind != ActorService {
		return 0
	}
	if s := strings.TrimSpace(r.Header.Get("X-Onto-Causal-Depth")); s != "" {
		if n, err := strconv.Atoi(s); err == nil && n > 0 {
			return n
		}
	}
	return 0
}

func (h *Handler) run(mode Mode) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		actor, ok := h.prepare(w, r)
		if !ok {
			return
		}
		if wait := h.Limiter.AllowContext(r.Context(), actor, chi.URLParam(r, "action"), 1); wait > 0 {
			httpx.WriteError(w, r, RateLimited(w, wait))
			return
		}
		var body applyBody
		if err := decode(w, r, &body); err != nil {
			httpx.WriteError(w, r, err)
			return
		}
		if body.Parameters == nil {
			body.Parameters = map[string]any{}
		}
		var scheduledAt *time.Time
		if rawSched := strings.TrimSpace(body.ScheduledAt); rawSched != "" {
			parsed, perr := time.Parse(time.RFC3339Nano, rawSched)
			if perr != nil {
				httpx.WriteError(w, r, apperr.BadRequest("INVALID_SCHEDULED_AT", "scheduledAt must be a valid RFC3339 timestamp: %v", perr))
				return
			}
			utc := parsed.UTC()
			scheduledAt = &utc
		}
		actionName := chi.URLParam(r, "action")
		res, err := h.Engine.Apply(r.Context(), ApplyRequest{
			ActionType: actionName, Parameters: body.Parameters, OntologyVersion: body.OntologyVersion,
			IdempotencyKey: r.Header.Get("Idempotency-Key"),
			ScenarioID:     strings.TrimSpace(r.Header.Get(ScenarioHeader)),
			Actor:          actor, Mode: mode,
			CausalDepth:              causalDepthHeader(r, actor),
			ScheduledAt:              scheduledAt,
			ReturnEdits:              body.ReturnEdits,
			SimulatedWebhookResponse: body.SimulatedWebhookResponse,
		})
		if err != nil {
			h.emitAndRecordAction(w, r, actionName, 0, mode == ModeApply, true)
			httpx.WriteError(w, r, err)
			return
		}
		var ontVer int64
		if res != nil {
			ontVer = res.OntologyVersion
		}
		h.emitAndRecordAction(w, r, actionName, ontVer, mode == ModeApply, false)
		status := http.StatusOK
		if res != nil && (res.Status == StatusPendingApproval || res.Status == StatusScheduled) {
			status = http.StatusAccepted
		}
		httpx.WriteJSON(w, status, res)
	}
}

type batchItem struct {
	Index             int           `json:"index"`
	StepID            string        `json:"stepId,omitempty"`
	ActionType        string        `json:"actionType,omitempty"`
	CreatedPrimaryKey string        `json:"createdPrimaryKey,omitempty"`
	Result            *ApplyResult  `json:"result,omitempty"`
	Error             *apperr.Error `json:"error,omitempty"`
}

func firstCreatedOrModifiedPK(res *ApplyResult) string {
	if res == nil {
		return ""
	}
	if len(res.Edits.Created) > 0 && res.Edits.Created[0].PK != "" {
		return res.Edits.Created[0].PK
	}
	if len(res.Edits.Modified) > 0 && res.Edits.Modified[0].PK != "" {
		return res.Edits.Modified[0].PK
	}
	return ""
}

// MaxBatchRequests is the number of requests that applyBatch accepts when Handler.MaxBatch is not set.
const MaxBatchRequests = 1000

// applyBatch runs each request in its own transaction by default (Spec §7.8), or in a single
// all-or-nothing PostgreSQL transaction when atomic: true is set. Supports both homogeneous
// /actions/{action}/applyBatch and heterogeneous /actions/applyBatch with symbolic
// {{$batch.<stepId>}} primary key references across steps.
func (h *Handler) applyBatch(w http.ResponseWriter, r *http.Request) {
	actor, ok := h.prepare(w, r)
	if !ok {
		return
	}
	var body struct {
		Atomic      bool        `json:"atomic,omitempty"`
		ReturnEdits bool        `json:"returnEdits,omitempty"`
		Requests    []applyBody `json:"requests"`
	}
	if err := decodeLimit(w, r, &body, maxBatchBodyBytes); err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	max := h.MaxBatch
	if max <= 0 {
		max = MaxBatchRequests
	}
	if len(body.Requests) == 0 || len(body.Requests) > max {
		httpx.WriteError(w, r, apperr.BadRequest("INVALID_BATCH", "a batch must contain 1..%d requests", max))
		return
	}
	defaultAction := strings.TrimSpace(chi.URLParam(r, "action"))
	actionCounts := map[string]int{}
	resolvedActions := make([]string, len(body.Requests))
	for i, item := range body.Requests {
		if strings.TrimSpace(item.ScheduledAt) != "" {
			httpx.WriteError(w, r, apperr.BadRequest("BATCH_SCHEDULING_UNSUPPORTED",
				"batch[%d]: a batch cannot schedule actions; submit each action with scheduledAt to the apply endpoint", i).
				WithDetails(map[string]any{"batchIndex": i}))
			return
		}
		actName := strings.TrimSpace(item.ActionType)
		if actName == "" {
			actName = defaultAction
		}
		if actName == "" {
			httpx.WriteError(w, r, apperr.BadRequest("INVALID_BATCH",
				"batch[%d]: actionType is required when invoking /actions/applyBatch", i).
				WithDetails(map[string]any{"batchIndex": i}))
			return
		}
		resolvedActions[i] = actName
		actionCounts[actName]++
	}
	for actName, cnt := range actionCounts {
		if wait := h.Limiter.AllowContext(r.Context(), actor, actName, cnt); wait > 0 {
			httpx.WriteError(w, r, RateLimited(w, wait))
			return
		}
	}
	scenarioID := strings.TrimSpace(r.Header.Get(ScenarioHeader))
	if body.Atomic {
		reqs := make([]ApplyRequest, len(body.Requests))
		for i, item := range body.Requests {
			params := item.Parameters
			if params == nil {
				params = map[string]any{}
			}
			reqs[i] = ApplyRequest{
				ActionType:               resolvedActions[i],
				StepID:                   strings.TrimSpace(item.StepID),
				Parameters:               params,
				OntologyVersion:          item.OntologyVersion,
				ScenarioID:               scenarioID,
				Actor:                    actor,
				Mode:                     ModeApply,
				CausalDepth:              causalDepthHeader(r, actor),
				ReturnEdits:              body.ReturnEdits || item.ReturnEdits,
				SimulatedWebhookResponse: item.SimulatedWebhookResponse,
			}
		}
		results, err := h.Engine.ApplyBatchAtomic(r.Context(), reqs)
		if err != nil {
			httpx.WriteError(w, r, err)
			return
		}
		out := make([]batchItem, len(results))
		for i, res := range results {
			out[i] = batchItem{
				Index:             i,
				StepID:            reqs[i].StepID,
				ActionType:        reqs[i].ActionType,
				CreatedPrimaryKey: firstCreatedOrModifiedPK(res),
				Result:            res,
			}
		}
		httpx.WriteJSON(w, http.StatusOK, map[string]any{"atomic": true, "results": out})
		return
	}
	stepPKs := newBatchStepPKRegistry()
	seenSteps := map[string]int{}
	out := make([]batchItem, 0, len(body.Requests))
	for i, item := range body.Requests {
		stepID := strings.TrimSpace(item.StepID)
		if stepID != "" {
			if !reBatchStepID.MatchString(stepID) {
				out = append(out, batchItem{
					Index:      i,
					StepID:     stepID,
					ActionType: resolvedActions[i],
					Error:      apperr.BadRequest("INVALID_BATCH_STEP_ID", "stepId %q must match %s", stepID, reBatchStepID.String()),
				})
				continue
			}
			if prev, dup := seenSteps[stepID]; dup {
				out = append(out, batchItem{
					Index:      i,
					StepID:     stepID,
					ActionType: resolvedActions[i],
					Error:      apperr.BadRequest("DUPLICATE_BATCH_STEP_ID", "duplicate stepId %q (already used at batch[%d])", stepID, prev),
				})
				continue
			}
			seenSteps[stepID] = i
		}
		params := item.Parameters
		if params == nil {
			params = map[string]any{}
		}
		resolvedParams, rerr := stepPKs.resolveParams(params)
		if rerr != nil {
			out = append(out, batchItem{
				Index:      i,
				StepID:     stepID,
				ActionType: resolvedActions[i],
				Error:      apperr.As(rerr),
			})
			continue
		}
		res, err := h.Engine.Apply(r.Context(), ApplyRequest{
			ActionType:               resolvedActions[i],
			StepID:                   stepID,
			Parameters:               resolvedParams,
			OntologyVersion:          item.OntologyVersion,
			ScenarioID:               scenarioID,
			Actor:                    actor,
			Mode:                     ModeApply,
			CausalDepth:              causalDepthHeader(r, actor),
			ReturnEdits:              body.ReturnEdits || item.ReturnEdits,
			SimulatedWebhookResponse: item.SimulatedWebhookResponse,
		})
		bi := batchItem{
			Index:      i,
			StepID:     stepID,
			ActionType: resolvedActions[i],
			Result:     res,
		}
		if err != nil {
			bi.Error = apperr.As(err)
		} else if res != nil {
			bi.CreatedPrimaryKey = firstCreatedOrModifiedPK(res)
			stepPKs.recordSummary(stepID, res.Edits)
		}
		out = append(out, bi)
	}
	httpx.WriteJSON(w, http.StatusOK, map[string]any{"results": out})
}

// undoRun serves POST /api/v1/ontologies/{ont}/actionRuns/{rid}/undo.
func (h *Handler) undoRun(w http.ResponseWriter, r *http.Request) {
	actor, ok := h.prepare(w, r)
	if !ok {
		return
	}
	var body struct {
		Reason        string `json:"reason,omitempty"`
		Force         bool   `json:"force,omitempty"`
		SkipWriteback bool   `json:"skipWriteback,omitempty"`
	}
	if r.Body != nil && r.ContentLength != 0 {
		if err := decode(w, r, &body); err != nil {
			httpx.WriteError(w, r, err)
			return
		}
	}
	isAdmin := slices.ContainsFunc(actor.Groups, func(g string) bool {
		return g == "sys_admin" || g == "platform_admin" || slices.Contains(h.Engine.ApproverGroups, g)
	})
	res, err := h.Engine.Undo(r.Context(), h.Audit, UndoRequest{
		ActionRID:     chi.URLParam(r, "rid"),
		Reason:        body.Reason,
		Force:         body.Force,
		SkipWriteback: body.SkipWriteback,
		Actor:         actor,
		IsAdmin:       isAdmin,
	})
	if err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	status := http.StatusOK
	if res != nil && res.Status == StatusWritebackPending {
		status = http.StatusAccepted
	}
	httpx.WriteJSON(w, status, res)
}

// getRun returns a run to its actor, the user an agent acted for, or an auditor.
func (h *Handler) getRun(w http.ResponseWriter, r *http.Request) {
	actor, ok := h.prepare(w, r)
	if !ok {
		return
	}
	rr, err := h.Committer.GetRun(r.Context(), chi.URLParam(r, "rid"))
	if err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	reqOnt := h.requestOntology(r)
	if rr == nil || (rr.Ontology != "" && rr.Ontology != reqOnt) || !h.canSeeRun(actor, rr.ActorID, rr.OnBehalfOf) {
		httpx.WriteError(w, r, apperr.New(http.StatusNotFound, "ACTION_RUN_NOT_FOUND", "action run not found"))
		return
	}
	httpx.WriteJSON(w, http.StatusOK, rr)
}
