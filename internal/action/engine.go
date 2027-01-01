package action

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"slices"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/acme/ontology/internal/attachment"
	"github.com/acme/ontology/internal/audit"
	"github.com/acme/ontology/internal/auth"
	"github.com/acme/ontology/internal/authz"
	"github.com/acme/ontology/internal/compassguard"
	"github.com/acme/ontology/internal/expr"
	"github.com/acme/ontology/internal/idgen"
	"github.com/acme/ontology/internal/notify"
	"github.com/acme/ontology/internal/objstore"
	"github.com/acme/ontology/internal/platform/apperr"
	"github.com/acme/ontology/internal/platform/metrics"
	"github.com/acme/ontology/internal/secrets"
	"github.com/acme/ontology/internal/spec"
	"github.com/acme/ontology/internal/tenant"
	"github.com/acme/ontology/internal/webhook"
)

// MaxEditedObjects bounds the objects one action may edit (Spec §7.3 step 9).
const MaxEditedObjects = 10000

// Engine executes action types (Spec §7.3).
type Engine struct {
	Ontologies OntologySource
	// OntologyResolver resolves any same-organization ontology's live active compiled schema for
	// cross-ontology federated action execution and linked scenario lifecycle operations.
	OntologyResolver func(ctx context.Context, ontology string) (*spec.CompiledOntology, error)
	// Compass enforces bilateral Compass folder CBAC/trash/member policies on federated ontologies.
	Compass   *compassguard.Guard
	Objects   ObjectLoader
	Authz     authz.Authorizer
	Committer Committer
	// Dispatcher runs write-back and side-effect workflows. nil disables both: write-back actions
	// are rejected with 501 and side effects stay PENDING.
	Dispatcher Dispatcher
	// SyncWait is how long apply waits for a write-back workflow before returning 202 (default 10s).
	SyncWait time.Duration
	// StaleRetries is how many times a STALE_OBJECT conflict is retried from step 4 (default 1).
	StaleRetries int
	// Runtimes holds static out-of-process function runtimes by name (typescript, python, etc.).
	Runtimes map[string]*RemoteRuntime
	// RuntimeResolver, when set, dynamically resolves (ontology, runtimeName) from OMS / env registry.
	RuntimeResolver func(ontology, runtimeName string) *RemoteRuntime
	// RuntimeSelector, when set, resolves a versioned runtime using branch, caller groups, and version-pin headers.
	RuntimeSelector func(ctx context.Context, rc RuntimeRouteContext) *RemoteRuntime
	// Visible, when set, lets function reads filter Find results by the actor's visible set
	// (OpenFGA ListObjects) instead of one Check per object.
	Visible *authz.VisibleSets
	// Attachments, when set, validates and transitions STAGING S3 attachments to BOUND on commit.
	Attachments *attachment.Manager
	// MediaRefs, when set, validates `mediaReference` property writes against Media Sets, constraints, and permissions.
	MediaRefs MediaReferenceValidator
	// Scenarios, when set, enables Copy-on-Write Scenario sandboxes (X-Onto-Scenario & /scenarios).
	Scenarios objstore.ScenarioStore
	// ApproverGroups may inspect, commit, or discard PENDING_APPROVAL scenarios created by other principals.
	ApproverGroups []string
	// Webhooks, when set, replays queued WRITEBACK webhooks during Scenario Commit (with reverse compensation)
	// and serves declarative webhook egress callbacks for read-only FunctionTypes.
	Webhooks *webhook.Executor
	// Clearances enforces property-level sensitivity redaction before passing objects into action functions.
	Clearances authz.Clearances
	// CipherStore and CipherLicenses enforce ENCRYPT licenses and seal Cipher-protected properties
	// into CIPHER::v1 envelopes before persistence into obj.*, edits.*, history, or CoW Scenarios.
	CipherStore    *secrets.Store
	CipherLicenses CipherLicenseChecker
	// CodeGen allocates business codes / serial numbers and supports CoW draft promotion. Nil means the CodeGen of
	// a PGCommitter.
	CodeGen *idgen.Engine
	// Approvals stores native multi-stage Action approval requests (edits.approval_request).
	Approvals ApprovalStore
	// Delegations stores single-hop approval vacation delegations (edits.approval_delegation).
	Delegations ApprovalDelegationStore
	// ScheduledActions stores deferred/cancellable actions (edits.scheduled_action).
	ScheduledActions ScheduledActionStore
	// SchedulingRefused, when set, is why actions cannot be scheduled in this deployment (SchedulingRefusal).
	SchedulingRefused error
	// Notify, when set, emits in-app and external channel notifications for approval & scenario events.
	Notify *notify.Service
	// RequesterToken returns the Authorization header with which the remote function of an approved action reads
	// objects as the requester (auth.RequesterTokens). Nil passes none.
	RequesterToken func(ctx context.Context, approvalID string) (string, error)
	// SystemAccounts resolves the service accounts that functions read as (function.systemReader). Without it, or
	// without ReadAudit, such reads fail.
	SystemAccounts SystemAccounts
	// ReadAudit records what functions read as a service account.
	ReadAudit audit.ReadAuditStore
	// Now overrides time.Now for deterministic approval timeout tests.
	Now func() time.Time

	celMu    sync.RWMutex
	celCache map[string]*compiledActionExpr

	approvalLocksMu sync.Mutex
	approvalLocks   map[string]*sync.Mutex
}

func (e *Engine) lockApproval(key string) func() {
	e.approvalLocksMu.Lock()
	if e.approvalLocks == nil {
		e.approvalLocks = map[string]*sync.Mutex{}
	}
	mu := e.approvalLocks[key]
	if mu == nil {
		mu = &sync.Mutex{}
		e.approvalLocks[key] = mu
	}
	e.approvalLocksMu.Unlock()
	mu.Lock()
	return mu.Unlock
}

type compiledActionExpr struct {
	env      *expr.Env
	criteria []*expr.Program
}

func (e *Engine) compiledAction(ont *spec.CompiledOntology, at *spec.ActionType) (*expr.Env, []*expr.Program, error) {
	key := fmt.Sprintf("%s/%d/%s/%s", ont.APIName, ont.Version, ont.Checksum, at.APIName)
	e.celMu.RLock()
	cached := e.celCache[key]
	e.celMu.RUnlock()
	if cached != nil {
		return cached.env, cached.criteria, nil
	}
	env, err := expr.NewEnv(at)
	if err != nil {
		return nil, nil, err
	}
	criteria := make([]*expr.Program, len(at.SubmissionCriteria))
	for i, c := range at.SubmissionCriteria {
		if c.Function != nil {
			continue
		}
		if criteria[i], err = env.Compile(c.Expr); err != nil {
			return nil, nil, fmt.Errorf("criterion %d of %s does not compile: %w", i, at.APIName, err)
		}
	}
	e.celMu.Lock()
	if e.celCache == nil {
		e.celCache = map[string]*compiledActionExpr{}
	}
	e.celCache[key] = &compiledActionExpr{env: env, criteria: criteria}
	e.celMu.Unlock()
	return env, criteria, nil
}

func (e *Engine) loader(ctx context.Context) ObjectLoader {
	return e.loaderForOverlay(objstore.ScenarioOverlayFromContext(ctx))
}

func (e *Engine) withObjects(loader ObjectLoader) *Engine {
	return &Engine{
		Ontologies:       e.Ontologies,
		OntologyResolver: e.OntologyResolver,
		Compass:          e.Compass,
		Objects:          loader,
		Authz:            e.Authz,
		Committer:        e.Committer,
		Dispatcher:       e.Dispatcher,
		SyncWait:         e.SyncWait,
		StaleRetries:     e.StaleRetries,
		Runtimes:         e.Runtimes,
		RuntimeResolver:  e.RuntimeResolver,
		RuntimeSelector:  e.RuntimeSelector,
		Visible:          e.Visible,
		Attachments:      e.Attachments,
		MediaRefs:        e.MediaRefs,
		Scenarios:        e.Scenarios,
		ApproverGroups:   e.ApproverGroups,
		Webhooks:         e.Webhooks,
		Clearances:       e.Clearances,
		CipherStore:      e.CipherStore,
		CipherLicenses:   e.CipherLicenses,
		CodeGen:          e.CodeGen,
		Approvals:        e.Approvals,
		Delegations:      e.Delegations,
		ScheduledActions: e.ScheduledActions,
		Notify:           e.Notify,
		RequesterToken:   e.RequesterToken,
		SystemAccounts:   e.SystemAccounts,
		ReadAudit:        e.ReadAudit,
		Now:              e.Now,
	}
}

func newActionRID() string {
	var b [16]byte
	_, _ = rand.Read(b[:])
	b[6] = (b[6] & 0x0f) | 0x40
	b[8] = (b[8] & 0x3f) | 0x80
	return fmt.Sprintf("ri.action-run.%x-%x-%x-%x-%x", b[0:4], b[4:6], b[6:8], b[8:10], b[10:])
}

// requestHash fingerprints the request for idempotency-key reuse detection.
// encoding/json sorts map keys, so the hash is stable for equal parameters. scheduledAt is nil for an action that
// runs at once.
func requestHash(actionType string, params map[string]any, scheduledAt *time.Time) string {
	if scheduledAt != nil {
		utc := scheduledAt.UTC()
		scheduledAt = &utc
	}
	b, _ := json.Marshal(struct {
		A string         `json:"a"`
		P map[string]any `json:"p"`
		S *time.Time     `json:"s,omitempty"`
	}{actionType, params, scheduledAt})
	sum := sha256.Sum256(b)
	return hex.EncodeToString(sum[:])
}

func (e *Engine) withBranchMain(ctx context.Context) context.Context {
	if tenant.IsMainBranch(ctx) || objstore.MainCompiledFromContext(ctx) != nil || e.Ontologies == nil {
		return ctx
	}
	if mainOnt, err := e.Ontologies.Active(tenant.WithBranch(ctx, tenant.DefaultBranch)); err == nil && mainOnt != nil {
		return objstore.WithMainCompiled(ctx, mainOnt)
	}
	return ctx
}

func (e *Engine) resolveOntology(ctx context.Context, v *int64) (*spec.CompiledOntology, error) {
	if v != nil {
		o, err := e.Ontologies.Get(ctx, *v)
		if err != nil {
			return nil, apperr.New(http.StatusNotFound, "ONTOLOGY_NOT_FOUND", "ontology version %d not found", *v).Wrap(err)
		}
		return o, nil
	}
	o, err := e.Ontologies.Active(ctx)
	if err != nil {
		return nil, apperr.New(http.StatusServiceUnavailable, "ONTOLOGY_UNAVAILABLE", "no active ontology").Wrap(err)
	}
	return o, nil
}

// visibleSet returns the actor's complete visible set for ot, or nil when it is unavailable,
// incomplete or not needed (callers then check objects one by one).
func (e *Engine) visibleSet(ctx context.Context, actor Actor, ot *spec.ObjectType) *authz.Visible {
	if e.Visible == nil || ot == nil || ot.Authz == nil {
		return nil
	}
	user, ok := permissionsOf(actor)
	if !ok {
		return authz.NewVisible(nil)
	}
	set, err := e.Visible.For(ctx, []string{authz.UserName(ctx, user)}, "viewer", ot.Authz.FGAType)
	if err != nil || !set.Complete {
		return nil
	}
	return set
}

// allowed checks one relation of the actor; of the user it acts for if it is an agent. Whether an agent may use the
// ontology at all is decided by its token (auth.Principal.MayUseOntology). Backend failures fail closed with 503.
func (e *Engine) allowed(ctx context.Context, actor Actor, relation, object string) (bool, error) {
	user, ok := permissionsOf(actor)
	if !ok {
		return false, nil
	}
	ok, err := e.Authz.Check(ctx, authz.UserName(ctx, user), relation, object)
	if err != nil {
		return false, apperr.New(http.StatusServiceUnavailable, "AUTHZ_UNAVAILABLE", "authorization check failed").Wrap(err)
	}
	return ok, nil
}

// permissionsOf names the user whose permissions the actor has: an agent has those of the user it acts for, and
// none when it acts for nobody.
func permissionsOf(a Actor) (user string, ok bool) {
	if a.Kind == ActorAgent {
		return a.OnBehalfOf, a.OnBehalfOf != ""
	}
	return a.ID, true
}

// Apply runs one action (validate-only or apply) and records its outcome in the metrics.
func (e *Engine) Apply(ctx context.Context, req ApplyRequest) (*ApplyResult, error) {
	start := time.Now()
	res, err := e.apply(ctx, req)
	mode := "apply"
	if req.Mode == ModeValidate {
		mode = "validate"
	}
	outcome, actionType := "", req.ActionType
	switch {
	case err != nil:
		outcome = apperr.As(err).Code
		if outcome == "ACTION_TYPE_NOT_FOUND" {
			actionType = "unknown" // caller-supplied names must not become label values
		}
	case res != nil:
		outcome = res.Status
	}
	metrics.ObserveAction(actionType, mode, outcome, time.Since(start))
	return res, err
}

func actorCtx(ctx context.Context, actor Actor) context.Context {
	if actor.OrgID != "" {
		ctx = tenant.WithOrg(ctx, actor.OrgID)
	}
	if _, has := objstore.CallerMarkingsFrom(ctx); len(actor.Markings) > 0 || !has {
		ctx = objstore.WithCallerMarkings(ctx, actor.Markings)
	}
	return ctx
}

func actorPrincipal(a Actor) auth.Principal {
	return auth.Principal{
		ID:                 a.ID,
		OrgID:              a.OrgID,
		Kind:               string(a.Kind),
		OnBehalfOf:         a.OnBehalfOf,
		Groups:             a.Groups,
		Roles:              a.Roles,
		Clearance:          a.Clearance,
		Markings:           a.Markings,
		DeclassifyMarkings: a.DeclassifyMarkings,
	}
}

func (e *Engine) apply(ctx context.Context, req ApplyRequest) (*ApplyResult, error) {
	ctx = e.withBranchMain(actorCtx(ctx, req.Actor))
	if branch := tenant.BranchFrom(ctx); branch != tenant.DefaultBranch && req.Mode == ModeApply && req.ScenarioID == "" {
		return nil, apperr.New(http.StatusConflict, "BRANCH_WRITE_REQUIRES_SCENARIO",
			"direct writes on non-main branch %q are forbidden; create a Scenario sandbox on branch %q and pass %s",
			branch, branch, ScenarioHeader).
			WithDetails(map[string]any{"branch": branch, "header": ScenarioHeader})
	}
	// 1. resolve caller ontology + action target (local or federated <alias>.<remoteAction>)
	callerOnt, err := e.resolveOntology(ctx, req.OntologyVersion)
	if err != nil {
		return nil, err
	}
	if req.Actor.ID == "" {
		return nil, apperr.New(http.StatusUnauthorized, "UNAUTHENTICATED", "missing actor")
	}
	targetCtx, ont, at, isFed, err := e.resolveActionTarget(ctx, callerOnt, req.ActionType, req.Actor)
	if err != nil {
		return nil, err
	}
	parentScenarioID := req.ScenarioID
	execReq := req
	if isFed {
		execReq.ActionType = at.APIName
		execReq.OntologyVersion = nil
	}
	hash := requestHash(execReq.ActionType, execReq.Parameters, execReq.ScheduledAt)

	// 2. idempotency (baseline commits only; scenario steps are isolated inside the sandbox)
	if execReq.ScenarioID == "" && execReq.Mode == ModeApply && execReq.IdempotencyKey != "" {
		if res, err := e.answeredBefore(targetCtx, ont, at, execReq, hash); res != nil || err != nil {
			return res, err
		}
	}

	var scenarioRec *objstore.ScenarioRecord
	baseCtx := targetCtx
	workCtx := targetCtx
	if parentScenarioID != "" {
		if isFed {
			parentRec, err := e.loadScenarioForApply(ctx, callerOnt, req)
			if err != nil {
				return nil, err
			}
			childRec, err := e.loadOrProvisionChildScenarioForApply(parentRec, targetCtx, ont, execReq.Mode)
			if err != nil {
				return nil, err
			}
			if childRec != nil {
				execReq.ScenarioID = childRec.Meta.ScenarioID
				scenarioRec = childRec
				workCtx = objstore.WithScenarioOverlay(targetCtx, childRec.Overlay)
			} else {
				execReq.ScenarioID = ""
			}
		} else {
			rec, err := e.loadScenarioForApply(ctx, ont, execReq)
			if err != nil {
				return nil, err
			}
			scenarioRec = rec
			workCtx = objstore.WithScenarioOverlay(ctx, rec.Overlay)
		}
	}

	// 3. parameters
	rp, err := resolveParams(ont, at, execReq.Parameters)
	if err != nil {
		return nil, err
	}
	env, criteria, err := e.compiledAction(ont, at)
	if err != nil {
		return nil, err
	}

	retries := e.StaleRetries
	if retries == 0 {
		retries = 1
	}
	for attempt := 0; ; attempt++ {
		res, err := e.attempt(baseCtx, workCtx, execReq, ont, at, env, criteria, rp, hash, scenarioRec)
		if !errors.Is(err, ErrPreCommitVersionConflict) &&
			(errors.Is(err, objstore.ErrStale) || (errors.Is(err, objstore.ErrAlreadyExists) && hasCreateOrModify(at))) &&
			attempt < retries && execReq.ScenarioID == "" {
			continue // re-read objects (step 4) and try again
		}
		if errors.Is(err, ErrIdempotencyRace) && execReq.ScenarioID == "" {
			if r, rerr := e.answeredBefore(baseCtx, ont, at, execReq, hash); r != nil || rerr != nil {
				return r, rerr
			}
		}
		if err == nil && res != nil && isFed && parentScenarioID != "" && res.ScenarioID != "" {
			res.ScenarioID = parentScenarioID
		}
		return res, mapCommitErr(err)
	}
}

// answeredBefore returns the answer to an earlier request with the same idempotency key, or (nil, nil) when the key is
// unused. That request ran the action, asked for approval or scheduled the action.
func (e *Engine) answeredBefore(ctx context.Context, ont *spec.CompiledOntology, at *spec.ActionType, req ApplyRequest, hash string) (*ApplyResult, error) {
	res, err := e.replay(ctx, req, hash)
	if err != nil {
		return nil, err
	}
	if res != nil {
		if req.ReturnEdits && res.Status == StatusCommitted {
			if perr := e.populateReturnedEdits(ctx, ont, req.Actor, res); perr != nil {
				return nil, perr
			}
		}
		return res, nil
	}
	if req.BypassApproval {
		return nil, nil
	}
	if res, err = e.openedRequest(ctx, ont, at, req, hash); res != nil || err != nil {
		return res, err
	}
	return e.scheduledBefore(ctx, ont, at, req, hash)
}

func idempotencyKeyReused() error {
	return apperr.New(http.StatusConflict, "IDEMPOTENCY_KEY_REUSED",
		"idempotency key was already used with different parameters or another time")
}

// replay returns the stored result of the run that used the idempotency key, or (nil, nil) when none did.
func (e *Engine) replay(ctx context.Context, req ApplyRequest, hash string) (*ApplyResult, error) {
	prior, err := e.Committer.FindByIdempotency(ctx, req.Actor.ID, req.ActionType, req.IdempotencyKey)
	if err != nil || prior == nil {
		return nil, err
	}
	if prior.RequestHash != hash {
		return nil, idempotencyKeyReused()
	}
	switch prior.Status {
	case StatusCommitted:
		if prior.Result != nil {
			return prior.Result, nil
		}
	case StatusFailed, StatusCompensated:
		return nil, apperr.New(http.StatusConflict, "ACTION_RUN_FAILED",
			"an earlier run with this idempotency key ended as %s; use a new key to retry", prior.Status).
			WithDetails(map[string]any{"actionRid": prior.ActionRID})
	}
	return &ApplyResult{ActionRID: prior.ActionRID, Status: prior.Status}, nil
}

func (e *Engine) checkActionPurpose(ont *spec.CompiledOntology, at *spec.ActionType, actor Actor) error {
	if ont == nil || at == nil {
		return nil
	}
	active := actor.AuthorizedPurposesForOntology(ont.APIName)
	checkOT := func(ot *spec.ObjectType) error {
		if ot == nil || (!ot.RequirePurpose && len(ot.AllowedPurposes) == 0) {
			return nil
		}
		if ok, _ := authz.ObjectTypePermittedByPurpose(ot, active); ok {
			return nil
		}
		msg := fmt.Sprintf("action %q targets purpose-protected objectType %q; an authorized compliance purpose (%s) is required", at.APIName, ot.APIName, auth.HeaderPurpose)
		if len(ot.AllowedPurposes) > 0 {
			msg = fmt.Sprintf("action %q targets purpose-protected objectType %q; an authorized compliance purpose in %v (%s) is required", at.APIName, ot.APIName, ot.AllowedPurposes, auth.HeaderPurpose)
		}
		return apperr.New(http.StatusForbidden, "PURPOSE_REQUIRED", "%s", msg).WithDetails(map[string]any{
			"actionType":      at.APIName,
			"objectType":      ot.APIName,
			"allowedPurposes": ot.AllowedPurposes,
		})
	}
	checked := map[string]bool{}
	for _, p := range at.Parameters {
		if p != nil && p.Type.ObjectType != "" && !checked[p.Type.ObjectType] {
			checked[p.Type.ObjectType] = true
			if err := checkOT(ont.ObjectTypes[p.Type.ObjectType]); err != nil {
				return err
			}
		}
	}
	for _, r := range at.Rules {
		var ot *spec.ObjectType
		if r.ObjectType != "" {
			ot = ont.ObjectTypes[r.ObjectType]
		} else if r.Object != "" {
			if p := at.Parameters[spec.ParamRef(r.Object)]; p != nil && p.Type.ObjectType != "" {
				ot = ont.ObjectTypes[p.Type.ObjectType]
			}
		}
		if ot != nil {
			if !checked[ot.APIName] {
				checked[ot.APIName] = true
				if err := checkOT(ot); err != nil {
					return err
				}
			}
			for propName := range r.Set {
				if prop := ot.Properties[propName]; prop != nil && !authz.PropertyPermittedByPurpose(prop, active) {
					return apperr.New(http.StatusForbidden, "PURPOSE_REQUIRED",
						"writing property %s.%s requires an authorized compliance purpose (%s)", ot.APIName, propName, auth.HeaderPurpose).
						WithDetails(map[string]any{"actionType": at.APIName, "objectType": ot.APIName, "property": propName, "allowedPurposes": prop.AllowedPurposes})
				}
			}
			for propName := range r.OnModify {
				if prop := ot.Properties[propName]; prop != nil && !authz.PropertyPermittedByPurpose(prop, active) {
					return apperr.New(http.StatusForbidden, "PURPOSE_REQUIRED",
						"writing property %s.%s requires an authorized compliance purpose (%s)", ot.APIName, propName, auth.HeaderPurpose).
						WithDetails(map[string]any{"actionType": at.APIName, "objectType": ot.APIName, "property": propName, "allowedPurposes": prop.AllowedPurposes})
				}
			}
		}
	}
	return nil
}

func (e *Engine) attempt(baseCtx, ctx context.Context, req ApplyRequest, ont *spec.CompiledOntology, at *spec.ActionType,
	env *expr.Env, criteria []*expr.Program, rp *resolvedParams, hash string, scenarioRec *objstore.ScenarioRecord) (*ApplyResult, error) {

	// 3b. PBAC compliance purpose enforcement across target ObjectTypes and written properties.
	if err := e.checkActionPurpose(ont, at, req.Actor); err != nil {
		return nil, err
	}

	// 4. expand objectSet<T/@I> parameters under caller visibility + load referenced objects; missing or invisible ones are reported identically
	expandedObjectSets, err := e.expandObjectSetParams(ctx, ont, at, rp, req.Actor)
	if err != nil {
		return nil, err
	}
	refs := rp.allRefs()
	objs, err := e.loader(ctx).GetMany(ctx, ont, refs)
	if err != nil {
		return nil, err
	}
	phase1Versions := make(map[objstore.ObjectRef]int64, len(refs))
	for _, ref := range refs {
		obj, ok := objs[ref]
		if !ok {
			return nil, apperr.New(http.StatusBadRequest, "OBJECT_NOT_FOUND", "object %s not found", ref)
		}
		if ot := ont.ObjectTypes[ref.Type]; ot != nil {
			if ok, _ := authz.ObjectTypePermittedByPurpose(ot, req.Actor.AuthorizedPurposesForOntology(ont.APIName)); !ok {
				return nil, apperr.New(http.StatusForbidden, "PURPOSE_REQUIRED",
					"object type %q requires an authorized compliance purpose (%s)", ot.APIName, auth.HeaderPurpose).
					WithDetails(map[string]any{"objectType": ot.APIName, "allowedPurposes": ot.AllowedPurposes})
			}
			if !authz.ObjectTypePermittedByMarkings(ot, req.Actor.Markings) || !authz.SatisfiesMarkings(req.Actor.Markings, obj.Markings) {
				return nil, apperr.New(http.StatusBadRequest, "OBJECT_NOT_FOUND", "object %s not found", ref)
			}
			if ot.RestrictedView != nil && len(ot.RestrictedView.Rules) > 0 {
				if rvOK, _, _, rerr := authz.MatchRestrictedView(ot, req.Actor.ActorContext(), obj.Props); rerr != nil || !rvOK {
					return nil, apperr.New(http.StatusBadRequest, "OBJECT_NOT_FOUND", "object %s not found", ref)
				}
			}
			if ot.Authz != nil {
				ok, err := e.allowed(ctx, req.Actor, "viewer", authz.ObjectName(ctx, ot.Authz.FGAType, ref.PK))
				if err != nil {
					return nil, err
				}
				if !ok {
					return nil, apperr.New(http.StatusBadRequest, "OBJECT_NOT_FOUND", "object %s not found", ref)
				}
			}
		}
		phase1Versions[ref] = obj.Version
	}

	// 5. action permission
	if at.Permission != nil {
		ref := rp.refs[spec.ParamRef(at.Permission.On)]
		ot := ont.ObjectTypes[ref.Type]
		if ot == nil || ot.Authz == nil {
			return nil, apperr.New(http.StatusInternalServerError, "INTERNAL", "permission target %s has no authz binding", ref.Type)
		}
		ok, err := e.allowed(ctx, req.Actor, at.Permission.Relation, authz.ObjectName(ctx, ot.Authz.FGAType, ref.PK))
		if err != nil {
			return nil, err
		}
		if !ok {
			return nil, apperr.New(http.StatusForbidden, "PERMISSION_DENIED", "not allowed to run %s on %s", at.APIName, ref)
		}
	}

	// 6. submission criteria
	vars := celVars(ont, at, rp, objs, req.Actor)
	if err := e.attachLinks(ctx, ont, at, req.Actor, rp, objs, vars); err != nil {
		return nil, err
	}
	val, err := e.evalSubmissionCriteria(ctx, ont, at, criteria, vars, rp, objs, req.Actor)
	if err != nil {
		return nil, err
	}
	if val.Result != StatusValid {
		details := map[string]any{"criteria": val.Criteria}
		if len(val.ParameterErrors) > 0 {
			details["parameterErrors"] = val.ParameterErrors
		}
		return nil, apperr.New(http.StatusUnprocessableEntity, "SUBMISSION_CRITERIA_FAILED", "%s", firstFailure(val)).
			WithDetails(details)
	}
	if err := e.checkSchedule(req); err != nil {
		return nil, err
	}

	// 7. validate-only stops here (nothing is written; no PRE_COMMIT external webhook call)
	if req.Mode == ModeValidate {
		return &ApplyResult{Status: StatusValid, OntologyVersion: ont.Version, Validation: val}, nil
	}

	// 7b. Two-phase zero-DB-lock PRE_COMMIT synchronous webhook handling:
	// - Deferred when waiting for approval or scheduled execution (real call runs on final commit).
	// - Inside CoW Scenarios: strictly no outbound network; resolves simulatedWebhookResponse / sandboxMockResponse.
	// - On live main commit: executes Stage 2 with zero open SQL transaction before Stage 3 optimistic commit.
	actionRID := newActionRID()
	var preCommitEffect *PlannedEffect
	simulatedWebhook := false
	deferredForApproval := false
	if !req.BypassApproval && at.Approval != nil && len(at.Approval.Stages) > 0 && scenarioRec == nil {
		need, aerr := e.shouldRequireApproval(ont, at, vars)
		if aerr != nil {
			return nil, aerr
		}
		deferredForApproval = need
	}
	deferredForSchedule := req.ScheduledAt != nil && scenarioRec == nil
	if pe := at.PreCommitEffect(); pe != nil {
		switch {
		case scenarioRec != nil:
			mockVals, merr := buildPreCommitMockValues(pe, req.SimulatedWebhookResponse, true)
			if merr != nil {
				return nil, merr
			}
			vars["webhookResponse"] = mockVals
			simulatedWebhook = true
			preCommitEffect = &PlannedEffect{Kind: EffectWebhook, Name: pe.Webhook, Mode: "SIMULATED_WEBHOOK"}
		case deferredForApproval || deferredForSchedule:
			mockVals, _ := buildPreCommitMockValues(pe, req.SimulatedWebhookResponse, false)
			vars["webhookResponse"] = mockVals
		default:
			idemKey := req.IdempotencyKey
			if idemKey == "" {
				idemKey = "precommit:" + actionRID
			}
			respVals, perr := e.executePreCommitWebhook(ctx, ont, pe, env, vars, idemKey)
			if perr != nil {
				return nil, perr
			}
			vars["webhookResponse"] = respVals
			preCommitEffect = &PlannedEffect{Kind: EffectWebhook, Name: pe.Webhook, Mode: string(spec.WebhookPreCommit)}
		}
	}

	// 8. build edits + resolve createOrModifyObject + auto-generate PK / business codes
	edits, skippedRules, err := e.buildEdits(ctx, ont, at, env, vars, rp, objs, req.Actor)
	if err != nil {
		return nil, err
	}
	if !hasWriteback(at) {
		for _, ed := range edits {
			if ed.Op == objstore.OpCreate || ed.Op == objstore.OpModify || ed.Op == objstore.OpCreateOrModify || ed.Op == objstore.OpDelete {
				if ot := ont.ObjectTypes[ed.Ref.Type]; ot != nil && ot.IsVirtualTable() {
					return nil, apperr.Conflict("VIRTUAL_OBJECT_READ_ONLY",
						"virtual object type %q is read-only unless the action declares an external WRITEBACK effect", ot.APIName)
				}
			}
		}
	}
	if err := e.resolveUpsertEdits(ctx, ont, at, edits, objs, req.Actor); err != nil {
		return nil, err
	}
	if err := e.resolveObjectifiedLinkEdits(ctx, ont, at, edits, objs, req.Actor); err != nil {
		return nil, err
	}
	if err := e.resolveAutoIDs(ctx, ont, edits, scenarioRec != nil); err != nil {
		return nil, err
	}

	// 9. post-edit validation
	before, beforeVers, beforeMarks, err := e.checkEditsDetailed(ctx, ont, at, edits, objs, req.Actor)
	if err != nil {
		return nil, err
	}
	if e.Attachments != nil {
		if err := e.Attachments.ValidateEdits(ctx, ont, req.Actor.ID, edits); err != nil {
			return nil, err
		}
	}
	if e.MediaRefs != nil {
		if err := e.MediaRefs.ValidateMediaReferenceEdits(ctx, ont, req.Actor, edits); err != nil {
			return nil, err
		}
	}
	sealedMasks, err := e.sealCipherEdits(ctx, ont, edits, objs, req.Actor)
	if err != nil {
		return nil, err
	}
	auditParams := maskCipherAuditParams(ont, at, req.Parameters, sealedMasks)
	if len(expandedObjectSets) > 0 {
		auditParams = cloneMapShallow(auditParams)
		auditParams["_expandedObjectSets"] = expandedObjectSets
	}

	// 10. render side effects now, against the objects that were validated
	effects, err := planEffects(ont, at, env, vars)
	if err != nil {
		return nil, err
	}
	if scenarioRec != nil {
		if simulatedWebhook && preCommitEffect != nil {
			effects = append([]PlannedEffect{*preCommitEffect}, effects...)
		}
		// Simulating needs no approval; committing the scenario asks for the approvals noted here.
		need, aerr := e.shouldRequireApproval(ont, at, vars)
		if aerr != nil {
			return nil, aerr
		}
		scRes, serr := e.applyToScenario(baseCtx, ont, at, req, scenarioRec, val, edits, effects, need, sealedMasks)
		if serr != nil {
			return nil, serr
		}
		scRes.Edits.SkippedRules = skippedRules
		scRes.SimulatedWebhook = simulatedWebhook
		if req.ReturnEdits {
			if recAfter, lerr := e.Scenarios.GetScenario(baseCtx, ont.APIName, req.ScenarioID); lerr == nil && recAfter != nil {
				scCtx := objstore.WithScenarioOverlay(baseCtx, recAfter.Overlay)
				_ = e.populateReturnedEdits(scCtx, ont, req.Actor, scRes)
			}
		}
		return scRes, nil
	}
	// 10a. Native multi-stage Action approval gate (when action declares approval policy and not yet approved).
	if deferredForApproval {
		return e.createApprovalRequest(ctx, ont, at, req, hash, val, edits, objs, sealedMasks)
	}
	if deferredForSchedule {
		return e.createScheduledAction(ctx, ont, at, req, hash, val, edits, objs, sealedMasks, "", ScheduledStatusScheduled)
	}
	// 10b. When executing a final-approved request, enforce optimistic baseline version match.
	if len(req.ExpectedBaselineVersions) > 0 {
		for ref, o := range objs {
			if exp, ok := req.ExpectedBaselineVersions[ref.Type+":"+ref.PK]; ok && o != nil && o.Version != exp {
				return nil, apperr.Conflict("APPROVAL_VERSION_CONFLICT",
					"object %s changed from version %d to %d while awaiting approval", ref, exp, o.Version)
			}
		}
		for i := range edits {
			ref := objstore.EditedObject(ont, edits[i])
			if exp, ok := req.ExpectedBaselineVersions[ref.Type+":"+ref.PK]; ok && edits[i].ExpectedVersion > 0 && edits[i].ExpectedVersion != exp {
				return nil, apperr.Conflict("APPROVAL_VERSION_CONFLICT",
					"object %s changed from version %d to %d while awaiting approval", ref, exp, edits[i].ExpectedVersion)
			}
		}
	}
	writeback := hasWriteback(at)
	if writeback && e.Dispatcher == nil {
		return nil, apperr.New(http.StatusNotImplemented, "WRITEBACK_NOT_SUPPORTED",
			"action %s uses a WRITEBACK webhook but no workflow dispatcher is configured", at.APIName)
	}
	summary := summarize(edits)
	summary.SkippedRules = skippedRules
	res := &ApplyResult{Status: StatusCommitted, OntologyVersion: ont.Version, Validation: val, Edits: summary}
	var phase1Check map[objstore.ObjectRef]int64
	if preCommitEffect != nil && preCommitEffect.Mode == string(spec.WebhookPreCommit) {
		phase1Check = phase1Versions
	}
	in := &CommitInput{
		Ontology: ont, ActionRID: actionRID, ActionType: at.APIName, Actor: req.Actor,
		IdempotencyKey: req.IdempotencyKey, RequestHash: hash, Parameters: auditParams,
		Edits: edits, Before: before, BeforeVersions: beforeVers, BeforeMarkings: beforeMarks,
		Phase1ReadVersions: phase1Check, PreCommitEffect: preCommitEffect,
		Effects: effects, Result: res, CausalDepth: req.CausalDepth,
	}
	if writeback {
		wbRes, werr := e.applyWriteback(ctx, in)
		if werr != nil {
			return nil, werr
		}
		if req.ReturnEdits && wbRes != nil && wbRes.Status == StatusCommitted {
			if perr := e.populateReturnedEdits(ctx, ont, req.Actor, wbRes); perr != nil {
				return nil, perr
			}
		}
		return wbRes, nil
	}

	// 11. commit synchronously, then bind attachments (for non-PG test committers) and dispatch side effects
	committed, err := e.Committer.Commit(ctx, in)
	if err != nil {
		if errors.Is(err, objstore.ErrStale) && preCommitEffect != nil {
			return nil, fmt.Errorf("%w: %v", ErrPreCommitVersionConflict, err)
		}
		return nil, err
	}
	if _, isPG := e.Committer.(*PGCommitter); !isPG && e.Attachments != nil {
		_ = e.Attachments.BindEdits(ctx, ont, req.Actor.ID, edits)
	}
	e.dispatchSideEffects(ctx, committed.ActionRID, len(effects))
	if req.ReturnEdits {
		if perr := e.populateReturnedEdits(ctx, ont, req.Actor, committed); perr != nil {
			return nil, perr
		}
	}
	return committed, nil
}

// applyWriteback reserves the run, starts its workflow and waits up to SyncWait (Spec §7.3 step 11).
func (e *Engine) applyWriteback(ctx context.Context, in *CommitInput) (*ApplyResult, error) {
	if err := e.Committer.Reserve(ctx, in); err != nil {
		return nil, err
	}
	wait := e.SyncWait
	if wait <= 0 {
		wait = 10 * time.Second
	}
	out, err := e.Dispatcher.RunWriteback(ctx, in.ActionRID, wait)
	if err != nil {
		// The workflow never started: mark the run so its idempotency key does not stick to a ghost.
		_ = e.Committer.MarkRun(context.WithoutCancel(ctx), in.ActionRID, StatusFailed, "WORKFLOW_START_FAILED", err.Error())
		return nil, apperr.New(http.StatusServiceUnavailable, "WORKFLOW_UNAVAILABLE", "could not start the write-back workflow").Wrap(err)
	}
	if out == nil {
		return &ApplyResult{ActionRID: in.ActionRID, Status: StatusWritebackPending,
			OntologyVersion: in.Ontology.Version, Validation: in.Result.Validation, Edits: in.Result.Edits}, nil
	}
	if out.Status == StatusCommitted && e.Attachments != nil {
		_ = e.Attachments.BindEdits(ctx, in.Ontology, in.Actor.ID, in.Edits)
	}
	return writebackResult(in.ActionRID, out)
}

func writebackResult(actionRID string, out *WritebackOutcome) (*ApplyResult, error) {
	switch out.Status {
	case StatusCommitted:
		if out.Result != nil {
			return out.Result, nil
		}
		return &ApplyResult{ActionRID: actionRID, Status: StatusCommitted}, nil
	case StatusCompensated:
		return nil, apperr.New(http.StatusConflict, out.ErrorCode, "%s; the external write-back was compensated", out.Message).
			WithDetails(map[string]any{"actionRid": actionRID, "status": StatusCompensated})
	}
	code := out.ErrorCode
	if code == "" {
		code = "WRITEBACK_FAILED"
	}
	status := http.StatusFailedDependency
	if code != "WRITEBACK_FAILED" {
		status = http.StatusConflict
	}
	return nil, apperr.New(status, code, "%s", out.Message).WithDetails(map[string]any{"actionRid": actionRID})
}

func (e *Engine) dispatchSideEffects(ctx context.Context, actionRID string, n int) {
	if n == 0 || e.Dispatcher == nil {
		return
	}
	if err := e.Dispatcher.StartSideEffects(context.WithoutCancel(ctx), actionRID); err != nil {
		// The PENDING rows stay in side_effect_run; a sweeper can restart them.
		slog.WarnContext(ctx, "side-effect workflow not started", "actionRid", actionRID, "err", err)
	}
}

func cloneMapShallow(in map[string]any) map[string]any {
	out := make(map[string]any, len(in)+1)
	for k, v := range in {
		out[k] = v
	}
	return out
}

func (e *Engine) buildEdits(ctx context.Context, ont *spec.CompiledOntology, at *spec.ActionType, env *expr.Env,
	vars map[string]any, rp *resolvedParams, objs map[objstore.ObjectRef]*objstore.Object, actor Actor) ([]objstore.Edit, []string, error) {

	if at.Function == nil {
		return expandRules(ont, at, env, vars, rp, objs, func(ref objstore.ObjectRef) (*objstore.Object, error) {
			return e.lookupUpsertTarget(ctx, ont, at, ref, reqActorOr(actor))
		})
	}
	var fn Func
	var rt *RemoteRuntime
	if e.RuntimeSelector != nil {
		rt = e.RuntimeSelector(ctx, RuntimeRouteContext{
			Ontology:         ont.APIName,
			RuntimeName:      at.Function.Runtime,
			Branch:           tenant.BranchFrom(ctx),
			ActorID:          actor.ID,
			Groups:           actor.Groups,
			RequestedVersion: tenant.FunctionVersionFrom(ctx),
		})
	}
	if rt == nil && e.RuntimeResolver != nil {
		rt = e.RuntimeResolver(ont.APIName, at.Function.Runtime)
	}
	if rt == nil && e.Runtimes != nil {
		rt = e.Runtimes[at.Function.Runtime]
	}
	if rt == nil {
		return nil, nil, apperr.New(http.StatusNotImplemented, "FUNCTION_RUNTIME_UNAVAILABLE",
			"function runtime %q is not configured for ontology %q", at.Function.Runtime, ont.APIName)
	}
	fn = rt.Func(ont, at.Function.Ref, at.Function.Webhooks...)
	in := FuncInput{
		Params: rp.values, Objects: map[string]*objstore.Object{}, Lists: map[string][]*objstore.Object{},
		Reader: &scopedReader{ont: ont, loader: e.loader(ctx), e: e, actor: actor}, Actor: actor,
	}
	var system *systemReader
	if at.Function.SystemReader != nil {
		system = &systemReader{e: e, ont: ont, at: at, loader: e.loader(ctx), caller: actor}
		in.SystemReader = system
	}
	for name, ref := range rp.refs {
		in.Objects[name] = e.redactObjectForActor(ctx, ont, actor, objs[ref])
	}
	for name, list := range rp.refLists {
		for _, ref := range list {
			in.Lists[name] = append(in.Lists[name], e.redactObjectForActor(ctx, ont, actor, objs[ref]))
		}
	}
	for name, list := range rp.objectSets {
		for _, ref := range list {
			in.Lists[name] = append(in.Lists[name], e.redactObjectForActor(ctx, ont, actor, objs[ref]))
		}
	}
	edits, err := fn(ctx, in)
	if system != nil {
		if failed := system.failure(); failed != nil { // whatever the function made of it
			return nil, nil, failed
		}
	}
	if err != nil {
		var ae *apperr.Error
		if errors.As(err, &ae) {
			return nil, nil, ae
		}
		return nil, nil, apperr.New(http.StatusInternalServerError, "FUNCTION_FAILED", "function %s failed", at.Function.Ref).Wrap(err)
	}
	return edits, nil, nil
}

// mayEdit checks one object that at's function edits or links without it being a parameter: the caller must see it
// and hold the relation the action type declares for its type. Types without an authz block are not restricted.
func (e *Engine) mayEdit(ctx context.Context, ont *spec.CompiledOntology, at *spec.ActionType, ref objstore.ObjectRef, actor Actor) error {
	ot := ont.ObjectTypes[ref.Type]
	if ot == nil || ot.Authz == nil {
		return nil
	}
	relation := ""
	if at != nil && at.Function != nil {
		relation = at.Function.EditRelations[ref.Type]
	}
	if relation == "" {
		return apperr.New(http.StatusForbidden, "PERMISSION_DENIED",
			"the function may not edit %s objects that are not parameters: declare function.editRelations.%s", ref.Type, ref.Type)
	}
	for _, rel := range slices.Compact([]string{"viewer", relation}) {
		ok, err := e.allowed(ctx, actor, rel, authz.ObjectName(ctx, ot.Authz.FGAType, ref.PK))
		if err != nil {
			return err
		}
		if !ok {
			return apperr.New(http.StatusForbidden, "PERMISSION_DENIED", "not allowed to edit %s/%s", ref.Type, ref.PK)
		}
	}
	return nil
}

// checkEdits enforces types, constraints, edit permissions, and required properties on the post-edit state, and
// returns the pre-edit property snapshot of each modified/deleted object. known holds the objects whose access was
// already checked: the parameters of at, or every object of a scenario being committed (at is nil).
func (e *Engine) checkEdits(ctx context.Context, ont *spec.CompiledOntology, at *spec.ActionType, edits []objstore.Edit,
	known map[objstore.ObjectRef]*objstore.Object, actor Actor) (map[objstore.ObjectRef]map[string]any, error) {
	before, _, _, err := e.checkEditsDetailed(ctx, ont, at, edits, known, actor)
	return before, err
}

func (e *Engine) checkEditsDetailed(ctx context.Context, ont *spec.CompiledOntology, at *spec.ActionType, edits []objstore.Edit,
	known map[objstore.ObjectRef]*objstore.Object, actor Actor) (map[objstore.ObjectRef]map[string]any, map[objstore.ObjectRef]int64, map[objstore.ObjectRef][]string, error) {

	fail := func(format string, args ...any) error {
		return apperr.New(http.StatusUnprocessableEntity, "EDIT_VALIDATION_FAILED", format, args...)
	}
	touched := map[objstore.ObjectRef]bool{}
	var missing []objstore.ObjectRef // existing objects first touched by a function
	for _, ed := range edits {
		refs := []objstore.ObjectRef{ed.Ref}
		if ed.Op == objstore.OpLink || ed.Op == objstore.OpUpdateLink || ed.Op == objstore.OpUnlink {
			refs = append(refs, ed.Target)
		}
		for _, ref := range refs {
			if _, ok := known[ref]; !ok && !touched[ref] && ed.Op != objstore.OpCreate {
				missing = append(missing, ref)
			}
			touched[ref] = true
		}
	}
	if len(touched) > MaxEditedObjects {
		return nil, nil, nil, apperr.New(http.StatusRequestEntityTooLarge, "TOO_MANY_EDITS",
			"action edits %d objects; the limit is %d", len(touched), MaxEditedObjects)
	}
	current := map[objstore.ObjectRef]*objstore.Object{}
	for k, v := range known {
		current[k] = v
	}
	if len(missing) > 0 {
		for _, ref := range missing {
			if err := e.mayEdit(ctx, ont, at, ref, actor); err != nil {
				return nil, nil, nil, err
			}
		}
		loaded, err := e.loader(ctx).GetMany(ctx, ont, missing)
		if err != nil {
			return nil, nil, nil, err
		}
		for k, v := range loaded {
			if ot := ont.ObjectTypes[k.Type]; ot != nil {
				if !authz.ObjectTypePermittedByMarkings(ot, actor.Markings) || !authz.SatisfiesMarkings(actor.Markings, v.Markings) {
					return nil, nil, nil, apperr.New(http.StatusForbidden, "PERMISSION_DENIED",
						"not allowed to edit %s/%s", k.Type, k.PK)
				}
				if ot.RestrictedView != nil && len(ot.RestrictedView.Rules) > 0 {
					if rvOK, _, _, rerr := authz.MatchRestrictedView(ot, actor.ActorContext(), v.Props); rerr != nil || !rvOK {
						return nil, nil, nil, apperr.New(http.StatusForbidden, "PERMISSION_DENIED",
							"not allowed to edit %s/%s (restrictedView)", k.Type, k.PK)
					}
				}
			}
			current[k] = v
		}
	}

	// Collect any parent object references needed for MarkingInheritance (FK properties + intra-action OpLink).
	parentRefsToLoad := map[objstore.ObjectRef]bool{}
	linkParentsByChild := map[objstore.ObjectRef][]objstore.ObjectRef{}
	for _, ed := range edits {
		if ed.Op == objstore.OpLink {
			if lt := ont.LinkTypes[ed.LinkType]; lt != nil {
				for _, pair := range [][2]objstore.ObjectRef{{ed.Ref, ed.Target}, {ed.Target, ed.Ref}} {
					childRef, parentRef := pair[0], pair[1]
					if childOT := ont.ObjectTypes[childRef.Type]; childOT != nil && childOT.MarkingInheritance != nil {
						for _, linkRef := range childOT.MarkingInheritance.InheritFromLinks {
							if res, ok := authz.ResolveParentLinkTarget(ont, childOT, linkRef); ok && res.LinkType.APIName == lt.APIName && res.ParentType == parentRef.Type {
								linkParentsByChild[childRef] = append(linkParentsByChild[childRef], parentRef)
								if _, ok := current[parentRef]; !ok {
									parentRefsToLoad[parentRef] = true
								}
							}
						}
					}
				}
			}
			continue
		}
		if ed.Op == objstore.OpCreate || ed.Op == objstore.OpModify {
			if ot := ont.ObjectTypes[ed.Ref.Type]; ot != nil && ot.MarkingInheritance != nil {
				for _, linkRef := range ot.MarkingInheritance.InheritFromLinks {
					res, ok := authz.ResolveParentLinkTarget(ont, ot, linkRef)
					if !ok || res.FKProperty == "" {
						continue
					}
					fkVal, present := ed.Changes[res.FKProperty]
					if !present {
						if curObj := current[ed.Ref]; curObj != nil {
							fkVal = curObj.Props[res.FKProperty]
						}
					}
					if fkVal != nil {
						pkStr := strings.TrimSpace(fmtPK(fkVal))
						if pkStr != "" {
							parentRef := objstore.ObjectRef{Type: res.ParentType, PK: pkStr}
							if _, ok := current[parentRef]; !ok {
								parentRefsToLoad[parentRef] = true
							}
						}
					}
				}
			}
		}
	}
	parentObjects := map[objstore.ObjectRef]*objstore.Object{}
	for ref, o := range current {
		parentObjects[ref] = o
	}
	if len(parentRefsToLoad) > 0 {
		refs := make([]objstore.ObjectRef, 0, len(parentRefsToLoad))
		for ref := range parentRefsToLoad {
			refs = append(refs, ref)
		}
		loadedParents, lerr := e.loader(ctx).GetMany(ctx, ont, refs)
		if lerr != nil {
			return nil, nil, nil, lerr
		}
		for ref, o := range loadedParents {
			parentObjects[ref] = o
		}
	}

	deleted, err := e.deletedTargets(ctx, ont, edits)
	if err != nil {
		return nil, nil, nil, err
	}

	principal := actorPrincipal(actor)
	actorCtx := actor.ActorContext()
	state := map[objstore.ObjectRef]map[string]any{}
	resolvedMarkings := map[objstore.ObjectRef][]string{}
	before := map[objstore.ObjectRef]map[string]any{}
	beforeVersions := map[objstore.ObjectRef]int64{}
	beforeMarkings := map[objstore.ObjectRef][]string{}
	for ref, o := range current {
		if o != nil {
			beforeVersions[ref] = o.Version
			if len(o.Markings) > 0 {
				beforeMarkings[ref] = append([]string(nil), o.Markings...)
				resolvedMarkings[ref] = append([]string(nil), o.Markings...)
			}
		}
	}
	for i := range edits {
		ed := &edits[i]
		if ed.Op == objstore.OpLink || ed.Op == objstore.OpUpdateLink || ed.Op == objstore.OpUnlink {
			lt, ok := ont.LinkTypes[ed.LinkType]
			if !ok {
				return nil, nil, nil, fail("unknown link type %q", ed.LinkType)
			}
			if ed.Op == objstore.OpUpdateLink && lt.JoinTable == nil {
				return nil, nil, nil, fail("UPDATE_LINK is only supported on joinTable link types (%s uses foreignKey)", ed.LinkType)
			}
			for prop, v := range ed.Changes {
				p := lt.Properties[prop]
				if p == nil {
					return nil, nil, nil, fail("link %s: unknown edge property %q", ed.LinkType, prop)
				}
				if !authz.PropertyPermittedByMarkings(p, actor.Markings) {
					missingMarks := authz.MissingMarkings(actor.Markings, p.Markings)
					return nil, nil, nil, authz.MarkingForbiddenError("FIELD_NOT_PERMITTED",
						fmt.Sprintf("edge property %s.%s requires markings %v not held by caller", lt.APIName, prop, missingMarks),
						missingMarks, ed.Ref.Type, ed.Ref.PK)
				}
				if err := checkProperty(ont, p, v); err != nil {
					return nil, nil, nil, fail("link %s.%s: %v", lt.APIName, prop, err)
				}
			}
			// Enforce marking inheritance on standalone OpLink (prevent mounting low-marking child onto high-marking parent).
			if ed.Op == objstore.OpLink {
				for _, pair := range [][2]objstore.ObjectRef{{ed.Ref, ed.Target}, {ed.Target, ed.Ref}} {
					childRef, parentRef := pair[0], pair[1]
					childOT := ont.ObjectTypes[childRef.Type]
					if childOT == nil || childOT.MarkingInheritance == nil {
						continue
					}
					for _, linkRef := range childOT.MarkingInheritance.InheritFromLinks {
						res, ok := authz.ResolveParentLinkTarget(ont, childOT, linkRef)
						if !ok || res.LinkType.APIName != lt.APIName || res.ParentType != parentRef.Type {
							continue
						}
						var parentMarks []string
						if pot := ont.ObjectTypes[parentRef.Type]; pot != nil {
							parentMarks = authz.UnionMarkings(parentMarks, pot.Markings)
						}
						if po := parentObjects[parentRef]; po != nil {
							parentMarks = authz.UnionMarkings(parentMarks, po.Markings)
						}
						if rm := resolvedMarkings[parentRef]; len(rm) > 0 {
							parentMarks = authz.UnionMarkings(parentMarks, rm)
						}
						inherited, missingMarks := authz.EnforceMarkingInheritance(actor.Markings, resolvedMarkings[childRef], parentMarks)
						if len(missingMarks) > 0 {
							return nil, nil, nil, authz.MarkingForbiddenError("MARKING_INHERITANCE_FORBIDDEN",
								fmt.Sprintf("linking %s to %s requires inherited CBAC markings %v not held by caller", childRef, parentRef, missingMarks),
								missingMarks, childRef.Type, childRef.PK)
						}
						if len(inherited) > 0 {
							resolvedMarkings[childRef] = inherited
						}
					}
				}
			}
			continue
		}
		ot := ont.ObjectTypes[ed.Ref.Type]
		if ot == nil {
			return nil, nil, nil, fail("unknown object type %q", ed.Ref.Type)
		}
		if !authz.ObjectTypePermittedByMarkings(ot, actor.Markings) {
			missingMarks := authz.MissingMarkings(actor.Markings, ot.Markings)
			return nil, nil, nil, authz.MarkingForbiddenError("MARKING_REQUIRED",
				fmt.Sprintf("object type %s requires markings %v not held by caller", ot.APIName, missingMarks),
				missingMarks, ot.APIName, ed.Ref.PK)
		}
		for prop, v := range ed.Changes {
			p := ot.Properties[prop]
			if p == nil {
				return nil, nil, nil, fail("%s: unknown property %q", ed.Ref, prop)
			}
			if !authz.PropertyPermittedByMarkings(p, actor.Markings) {
				missingMarks := authz.MissingMarkings(actor.Markings, p.Markings)
				return nil, nil, nil, authz.MarkingForbiddenError("FIELD_NOT_PERMITTED",
					fmt.Sprintf("modifying %s.%s requires markings %v", ot.APIName, prop, missingMarks),
					missingMarks, ot.APIName, ed.Ref.PK)
			}
			if err := checkProperty(ont, p, v); err != nil {
				return nil, nil, nil, fail("%s.%s: %v", ed.Ref, prop, err)
			}
		}
		switch ed.Op {
		case objstore.OpCreate:
			if ed.SetMarkings || len(ed.Markings) > 0 {
				if err := authz.CanMutateMarkings(principal, nil, ed.Markings); err != nil {
					return nil, nil, nil, err
				}
			}
			prev, seen := state[ed.Ref]
			gone := deleted[ed.Ref]
			if !ed.Restore && (gone != nil || (seen && prev == nil)) && !ot.AllowsPKReuse() {
				return nil, nil, nil, apperr.New(http.StatusConflict, "PK_REUSE_FORBIDDEN",
					"%s was deleted and %s does not allow reusing primary keys (pkReuse: forbid)", ed.Ref, ot.APIName)
			}
			if _, recorded := before[ed.Ref]; gone != nil && !recorded {
				// The create replaces a deleted object: keep what it was in the audit record.
				b := objectMap(gone)
				b["_previousRid"] = gone.RID
				b["_deleted"] = true
				before[ed.Ref] = b
				beforeVersions[ed.Ref] = gone.Version
				if len(gone.Markings) > 0 {
					beforeMarkings[ed.Ref] = append([]string(nil), gone.Markings...)
				}
			}
			m := map[string]any{}
			for k, v := range ed.Changes {
				m[k] = v
			}
			m[ot.PrimaryKey] = ed.Ref.PK
			if ot.StateMachine != nil {
				gotState := formatStateVal(m[ot.StateMachine.Property])
				if gotState != ot.StateMachine.Initial {
					actName := ""
					if at != nil {
						actName = at.APIName
					}
					return nil, nil, nil, apperr.New(http.StatusConflict, "INVALID_STATE_TRANSITION",
						"creating %s requires initial state %s=%q, got %q", ed.Ref, ot.StateMachine.Property, ot.StateMachine.Initial, gotState).
						WithDetails(map[string]any{
							"objectType":      ot.APIName,
							"primaryKey":      ed.Ref.PK,
							"property":        ot.StateMachine.Property,
							"from":            "",
							"to":              gotState,
							"expectedInitial": ot.StateMachine.Initial,
							"allowedTargets":  []string{ot.StateMachine.Initial},
							"actionType":      actName,
						})
				}
			}
			state[ed.Ref] = m

			// Evaluate MarkingInheritance (defaultMarkings + inheritFromLinks union).
			if ot.MarkingInheritance != nil {
				parentSets := collectParentMarkingsForEdit(ont, ot, ed.Ref, m, parentObjects, resolvedMarkings, linkParentsByChild[ed.Ref])
				inherited, missingMarks := authz.EnforceMarkingInheritance(actor.Markings, ot.MarkingInheritance.DefaultMarkings, ed.Markings, parentSets)
				if len(missingMarks) > 0 {
					return nil, nil, nil, authz.MarkingForbiddenError("MARKING_INHERITANCE_FORBIDDEN",
						fmt.Sprintf("creating %s requires inherited CBAC markings %v not held by caller", ed.Ref, missingMarks),
						missingMarks, ot.APIName, ed.Ref.PK)
				}
				if len(inherited) > 0 {
					ed.Markings = inherited
					ed.SetMarkings = true
					resolvedMarkings[ed.Ref] = inherited
				}
			} else if len(ed.Markings) > 0 {
				resolvedMarkings[ed.Ref] = authz.NormalizeMarkings(ed.Markings)
			}

			// Evaluate row-level ABAC writePolicy for CREATE.
			if ot.WritePolicy != nil {
				allowed, _, failedExpr, werr := authz.MatchWritePolicy(ot, "CREATE", actorCtx, m)
				if werr != nil {
					return nil, nil, nil, apperr.New(http.StatusInternalServerError, "WRITE_POLICY_ERROR", "writePolicy evaluation failed").Wrap(werr)
				}
				if !allowed {
					return nil, nil, nil, apperr.New(http.StatusForbidden, "WRITE_POLICY_DENIED",
						"creating %s denied by object writePolicy", ed.Ref).WithDetails(map[string]any{
						"objectType": ot.APIName,
						"primaryKey": ed.Ref.PK,
						"operation":  "CREATE",
						"rule":       failedExpr,
					})
				}
			}
		case objstore.OpModify, objstore.OpDelete:
			o := current[ed.Ref]
			m, ok := state[ed.Ref]
			if !ok {
				if o == nil {
					return nil, nil, nil, apperr.New(http.StatusBadRequest, "OBJECT_NOT_FOUND", "object %s not found", ed.Ref)
				}
				if !authz.SatisfiesMarkings(actor.Markings, o.Markings) {
					missingMarks := authz.MissingMarkings(actor.Markings, o.Markings)
					return nil, nil, nil, authz.MarkingForbiddenError("MARKING_REQUIRED",
						fmt.Sprintf("not allowed to edit %s: missing required CBAC markings %v", ed.Ref, missingMarks),
						missingMarks, ot.APIName, ed.Ref.PK)
				}
				before[ed.Ref] = objectMap(o)
				beforeVersions[ed.Ref] = o.Version
				if len(o.Markings) > 0 {
					beforeMarkings[ed.Ref] = append([]string(nil), o.Markings...)
				}
				m = objectMap(o)
			}
			if ed.Op == objstore.OpDelete {
				if ot.WritePolicy != nil {
					allowed, _, failedExpr, werr := authz.MatchWritePolicy(ot, "DELETE", actorCtx, m)
					if werr != nil {
						return nil, nil, nil, apperr.New(http.StatusInternalServerError, "WRITE_POLICY_ERROR", "writePolicy evaluation failed").Wrap(werr)
					}
					if !allowed {
						return nil, nil, nil, apperr.New(http.StatusForbidden, "WRITE_POLICY_DENIED",
							"deleting %s denied by object writePolicy", ed.Ref).WithDetails(map[string]any{
							"objectType": ot.APIName,
							"primaryKey": ed.Ref.PK,
							"operation":  "DELETE",
							"rule":       failedExpr,
						})
					}
				}
				state[ed.Ref] = nil
				continue
			}
			// Check writePolicy against pre-edit state before modifying (prevents mutating rows outside actor's write scope).
			if ot.WritePolicy != nil {
				allowed, _, failedExpr, werr := authz.MatchWritePolicy(ot, "MODIFY", actorCtx, m)
				if werr != nil {
					return nil, nil, nil, apperr.New(http.StatusInternalServerError, "WRITE_POLICY_ERROR", "writePolicy evaluation failed").Wrap(werr)
				}
				if !allowed {
					return nil, nil, nil, apperr.New(http.StatusForbidden, "WRITE_POLICY_DENIED",
						"modifying %s denied by object writePolicy", ed.Ref).WithDetails(map[string]any{
						"objectType": ot.APIName,
						"primaryKey": ed.Ref.PK,
						"operation":  "MODIFY",
						"rule":       failedExpr,
					})
				}
			}
			if ed.SetMarkings {
				var curMarkings []string
				if o != nil {
					curMarkings = o.Markings
				}
				if _, err := authz.ValidateMarkingDeclassification(principal, curMarkings, ed.Markings, actor.Justification); err != nil {
					return nil, nil, nil, err
				}
			}
			prevState := ""
			if ot.StateMachine != nil {
				prevState = formatStateVal(m[ot.StateMachine.Property])
			}
			for k, v := range ed.Changes {
				m[k] = v
			}
			if ot.StateMachine != nil {
				nextState := formatStateVal(m[ot.StateMachine.Property])
				if nextState != prevState {
					if at != nil {
						ok, allowed := ot.StateMachine.ValidateTransition(prevState, nextState, at.APIName)
						if !ok {
							if allowed == nil {
								allowed = []string{}
							}
							return nil, nil, nil, apperr.New(http.StatusConflict, "INVALID_STATE_TRANSITION",
								"invalid state transition on %s.%s: %q -> %q via action %q",
								ed.Ref, ot.StateMachine.Property, prevState, nextState, at.APIName).
								WithDetails(map[string]any{
									"objectType":     ot.APIName,
									"primaryKey":     ed.Ref.PK,
									"property":       ot.StateMachine.Property,
									"from":           prevState,
									"to":             nextState,
									"allowedTargets": allowed,
									"actionType":     at.APIName,
								})
						}
					} else if !ot.StateMachine.IsReachable(prevState, nextState) {
						allowed := ot.StateMachine.AllowedTargets(prevState, "")
						if allowed == nil {
							allowed = []string{}
						}
						return nil, nil, nil, apperr.New(http.StatusConflict, "INVALID_STATE_TRANSITION",
							"unreachable state transition on %s.%s: %q -> %q",
							ed.Ref, ot.StateMachine.Property, prevState, nextState).
							WithDetails(map[string]any{
								"objectType":     ot.APIName,
								"primaryKey":     ed.Ref.PK,
								"property":       ot.StateMachine.Property,
								"from":           prevState,
								"to":             nextState,
								"allowedTargets": allowed,
							})
					}
				}
			}
			state[ed.Ref] = m

			// Re-evaluate MarkingInheritance on MODIFY (e.g. when FK changes to a higher-marking parent).
			if ot.MarkingInheritance != nil {
				var curMarkings []string
				if o != nil {
					curMarkings = o.Markings
				}
				parentSets := collectParentMarkingsForEdit(ont, ot, ed.Ref, m, parentObjects, resolvedMarkings, linkParentsByChild[ed.Ref])
				baseMarks := curMarkings
				if ed.SetMarkings {
					baseMarks = ed.Markings
				}
				inherited, missingMarks := authz.EnforceMarkingInheritance(actor.Markings, baseMarks, parentSets)
				if len(missingMarks) > 0 {
					return nil, nil, nil, authz.MarkingForbiddenError("MARKING_INHERITANCE_FORBIDDEN",
						fmt.Sprintf("modifying %s requires inherited CBAC markings %v not held by caller", ed.Ref, missingMarks),
						missingMarks, ot.APIName, ed.Ref.PK)
				}
				if len(inherited) > 0 && !slices.Equal(authz.NormalizeMarkings(curMarkings), inherited) {
					ed.Markings = inherited
					ed.SetMarkings = true
				}
				if len(inherited) > 0 {
					resolvedMarkings[ed.Ref] = inherited
				}
			}

			// Re-evaluate writePolicy against post-edit state (prevents reassigning row out of authorized boundary).
			if ot.WritePolicy != nil {
				allowed, _, failedExpr, werr := authz.MatchWritePolicy(ot, "MODIFY", actorCtx, m)
				if werr != nil {
					return nil, nil, nil, apperr.New(http.StatusInternalServerError, "WRITE_POLICY_ERROR", "writePolicy evaluation failed").Wrap(werr)
				}
				if !allowed {
					return nil, nil, nil, apperr.New(http.StatusForbidden, "WRITE_POLICY_DENIED",
						"post-edit state of %s violates object writePolicy", ed.Ref).WithDetails(map[string]any{
						"objectType": ot.APIName,
						"primaryKey": ed.Ref.PK,
						"operation":  "MODIFY",
						"rule":       failedExpr,
					})
				}
			}
		}
	}
	for ref, m := range state {
		if m == nil {
			continue
		}
		ot := ont.ObjectTypes[ref.Type]
		for _, name := range ot.PropertyOrder {
			if p := ot.Properties[name]; p.Required && p.Type.Base != spec.TVector && m[name] == nil {
				return nil, nil, nil, fail("%s: required property %q is missing after the edit", ref, name)
			}
		}
	}
	return before, beforeVersions, beforeMarkings, nil
}

func reqActorOr(a Actor) Actor { return a }

func formatStateVal(v any) string {
	if v == nil {
		return ""
	}
	if s, ok := v.(string); ok {
		return strings.TrimSpace(s)
	}
	return strings.TrimSpace(fmt.Sprint(v))
}

func collectParentMarkingsForEdit(
	ont *spec.CompiledOntology,
	ot *spec.ObjectType,
	childRef objstore.ObjectRef,
	props map[string]any,
	parentObjects map[objstore.ObjectRef]*objstore.Object,
	resolvedMarkings map[objstore.ObjectRef][]string,
	linkedParents []objstore.ObjectRef,
) []string {
	if ot == nil || ot.MarkingInheritance == nil {
		return nil
	}
	var all []string
	collectFromParent := func(parentRef objstore.ObjectRef) {
		if pot := ont.ObjectTypes[parentRef.Type]; pot != nil && len(pot.Markings) > 0 {
			all = authz.UnionMarkings(all, pot.Markings)
		}
		if po := parentObjects[parentRef]; po != nil && len(po.Markings) > 0 {
			all = authz.UnionMarkings(all, po.Markings)
		}
		if rm := resolvedMarkings[parentRef]; len(rm) > 0 {
			all = authz.UnionMarkings(all, rm)
		}
	}
	for _, linkRef := range ot.MarkingInheritance.InheritFromLinks {
		res, ok := authz.ResolveParentLinkTarget(ont, ot, linkRef)
		if !ok || res.FKProperty == "" {
			continue
		}
		if fv, ok := props[res.FKProperty]; ok && fv != nil {
			pkStr := strings.TrimSpace(fmtPK(fv))
			if pkStr != "" {
				collectFromParent(objstore.ObjectRef{Type: res.ParentType, PK: pkStr})
			}
		}
	}
	for _, parentRef := range linkedParents {
		collectFromParent(parentRef)
	}
	return all
}

func hasCreateOrModify(at *spec.ActionType) bool {
	if at == nil {
		return false
	}
	if at.Function != nil {
		return true
	}
	for _, r := range at.Rules {
		if r.Kind == spec.RuleCreateOrModify {
			return true
		}
	}
	return false
}

// lookupUpsertTarget checks whether ref exists in the active store/overlay and verifies that actor
// is permitted to inspect and modify it when present (invisible existing objects cannot be overwritten).
func (e *Engine) lookupUpsertTarget(ctx context.Context, ont *spec.CompiledOntology, at *spec.ActionType, ref objstore.ObjectRef, actor Actor) (*objstore.Object, error) {
	found, err := e.loader(ctx).GetMany(ctx, ont, []objstore.ObjectRef{ref})
	if err != nil {
		return nil, err
	}
	o, ok := found[ref]
	if !ok || o == nil || o.Deleted {
		return nil, nil
	}
	if ot := ont.ObjectTypes[ref.Type]; ot != nil {
		if !authz.ObjectTypePermittedByMarkings(ot, actor.Markings) || !authz.SatisfiesMarkings(actor.Markings, o.Markings) {
			return nil, apperr.New(http.StatusForbidden, "PERMISSION_DENIED", "not allowed to modify existing %s/%s", ref.Type, ref.PK)
		}
		if ot.RestrictedView != nil && len(ot.RestrictedView.Rules) > 0 {
			if rvOK, _, _, rerr := authz.MatchRestrictedView(ot, actor.ActorContext(), o.Props); rerr != nil || !rvOK {
				return nil, apperr.New(http.StatusForbidden, "PERMISSION_DENIED", "not allowed to modify existing %s/%s (restrictedView)", ref.Type, ref.PK)
			}
		}
		if ot.Authz != nil {
			allowed, aerr := e.allowed(ctx, actor, "viewer", authz.ObjectName(ctx, ot.Authz.FGAType, ref.PK))
			if aerr != nil {
				return nil, aerr
			}
			if !allowed {
				return nil, apperr.New(http.StatusForbidden, "PERMISSION_DENIED", "not allowed to modify existing %s/%s", ref.Type, ref.PK)
			}
		}
	}
	return o, nil
}

// resolveUpsertEdits converts pre-commit OpCreateOrModify edits returned by remote functions
// into concrete OpCreate or OpModify edits against live/scenario state.
func (e *Engine) resolveUpsertEdits(ctx context.Context, ont *spec.CompiledOntology, at *spec.ActionType,
	edits []objstore.Edit, objs map[objstore.ObjectRef]*objstore.Object, actor Actor) error {
	localLive := map[objstore.ObjectRef]bool{}
	localDeleted := map[objstore.ObjectRef]bool{}
	for i := range edits {
		ed := &edits[i]
		switch ed.Op {
		case objstore.OpCreate:
			if !isAutoSentinel(ed.Ref.PK) {
				localLive[ed.Ref] = true
				delete(localDeleted, ed.Ref)
			}
		case objstore.OpDelete:
			localDeleted[ed.Ref] = true
			delete(localLive, ed.Ref)
		case objstore.OpCreateOrModify:
			ot := ont.ObjectTypes[ed.Ref.Type]
			if ot == nil {
				continue // reported by checkEdits
			}
			if isAutoSentinel(ed.Ref.PK) {
				ed.Op = objstore.OpCreate
				if ed.Ref.PK == "" {
					ed.Ref.PK = idgen.AutoSentinel
				}
				continue
			}
			if localLive[ed.Ref] {
				ed.Op = objstore.OpModify
				delete(ed.Changes, ot.PrimaryKey)
				continue
			}
			if localDeleted[ed.Ref] {
				ed.Op = objstore.OpCreate
				localLive[ed.Ref] = true
				delete(localDeleted, ed.Ref)
				continue
			}
			existing, ok := objs[ed.Ref]
			if !ok || existing == nil {
				var err error
				existing, err = e.lookupUpsertTarget(ctx, ont, at, ed.Ref, actor)
				if err != nil {
					return err
				}
			}
			if existing != nil && !existing.Deleted {
				// Non-parameter existing object modified by function must satisfy editRelations.
				if _, wasParam := objs[ed.Ref]; !wasParam {
					if err := e.mayEdit(ctx, ont, at, ed.Ref, actor); err != nil {
						return err
					}
					objs[ed.Ref] = existing
				}
				ed.Op = objstore.OpModify
				if ed.ExpectedVersion == 0 {
					ed.ExpectedVersion = existing.Version
				}
				delete(ed.Changes, ot.PrimaryKey)
			} else if ed.ExpectedVersion > 0 { // the function read the object, and it was deleted since
				return fmt.Errorf("%w: %s", objstore.ErrStale, ed.Ref)
			} else {
				ed.Op = objstore.OpCreate
				localLive[ed.Ref] = true
			}
		}
	}
	return nil
}

func hasWriteback(at *spec.ActionType) bool {
	for _, se := range at.SideEffects {
		if se.Webhook != "" && se.WebhookMode == spec.WebhookWriteback {
			return true
		}
	}
	return false
}

func firstFailure(v Validation) string {
	for _, c := range v.Criteria {
		if !c.Passed {
			if c.Message != "" {
				return c.Message
			}
			return fmt.Sprintf("submission criterion %d failed", c.Index)
		}
	}
	return "submission criteria failed"
}

func summarize(edits []objstore.Edit) EditSummary {
	s := EditSummary{Created: []RefJSON{}, Modified: []RefJSON{}, Deleted: []RefJSON{}, Links: []LinkJSON{}}
	seen := map[string]bool{}
	add := func(list *[]RefJSON, op string, r objstore.ObjectRef) {
		key := op + "|" + r.String()
		if !seen[key] {
			seen[key] = true
			*list = append(*list, RefJSON{Type: r.Type, PK: r.PK})
		}
	}
	for _, ed := range edits {
		switch ed.Op {
		case objstore.OpCreate:
			add(&s.Created, "c", ed.Ref)
		case objstore.OpModify:
			add(&s.Modified, "m", ed.Ref)
		case objstore.OpDelete:
			add(&s.Deleted, "d", ed.Ref)
		default:
			s.Links = append(s.Links, LinkJSON{Op: string(ed.Op), LinkType: ed.LinkType,
				From: RefJSON{ed.Ref.Type, ed.Ref.PK}, To: RefJSON{ed.Target.Type, ed.Target.PK}, Properties: ed.Changes})
		}
	}
	for _, l := range [][]RefJSON{s.Created, s.Modified, s.Deleted} {
		sort.Slice(l, func(i, j int) bool { return l[i].Type+l[i].PK < l[j].Type+l[j].PK })
	}
	return s
}

// DeletedLoader is implemented by object stores that can read soft-deleted objects
// (objstore.Store). The engine uses it to apply pkReuse before committing; without it a forbidden
// reuse is still rejected by the store at commit time.
type DeletedLoader interface {
	GetDeleted(ctx context.Context, ont *spec.CompiledOntology, refs []objstore.ObjectRef) (map[objstore.ObjectRef]*objstore.Object, error)
}

// deletedTargets returns the soft-deleted objects whose primary keys CREATE edits would reuse.
func (e *Engine) deletedTargets(ctx context.Context, ont *spec.CompiledOntology, edits []objstore.Edit) (map[objstore.ObjectRef]*objstore.Object, error) {
	var refs []objstore.ObjectRef
	for _, ed := range edits {
		if _, known := ont.ObjectTypes[ed.Ref.Type]; ed.Op == objstore.OpCreate && known {
			refs = append(refs, ed.Ref)
		}
	}
	if len(refs) == 0 {
		return nil, nil
	}
	out := map[objstore.ObjectRef]*objstore.Object{}
	if dl, ok := e.Objects.(DeletedLoader); ok {
		base, err := dl.GetDeleted(ctx, ont, refs)
		if err != nil {
			return nil, err
		}
		for k, v := range base {
			out[k] = v
		}
	}
	if ov := objstore.ScenarioOverlayFromContext(ctx); ov != nil {
		for _, r := range refs {
			if item, touched := ov.Objects[r.Type][r.PK]; touched {
				if item.Deleted {
					out[r] = &objstore.Object{Ref: r, RID: "ri.scenario-deleted." + r.String(), Version: item.SimVersion, Props: item.FullProps, Deleted: true}
				} else {
					delete(out, r)
				}
			}
		}
	}
	return out, nil
}

// mapCommitErr converts storage errors into API errors (Spec §7.9).
func mapCommitErr(err error) error {
	if err == nil {
		return nil
	}
	var ae *apperr.Error
	if errors.As(err, &ae) {
		return ae
	}
	if ie, ok := isScenarioInvariantErr(err); ok {
		return scenarioInvariantError(ie.Violations)
	}
	var ee *objstore.EditError
	details := map[string]any{}
	if errors.As(err, &ee) {
		details["edit"] = ee.Index
		details["object"] = ee.Edit.Ref.String()
	}
	switch {
	case errors.Is(err, ErrPreCommitVersionConflict):
		return apperr.New(http.StatusConflict, "PRE_COMMIT_VERSION_CONFLICT", "an object changed while PRE_COMMIT webhook was executing: %v", err).Wrap(err).WithDetails(details)
	case errors.Is(err, objstore.ErrStale):
		return apperr.New(http.StatusConflict, "STALE_OBJECT", "an object was modified concurrently; retry").Wrap(err).WithDetails(details)
	case errors.Is(err, objstore.ErrPKReuseForbidden):
		return apperr.New(http.StatusConflict, "PK_REUSE_FORBIDDEN", "the primary key of a deleted object cannot be reused").Wrap(err).WithDetails(details)
	case errors.Is(err, objstore.ErrAlreadyExists):
		return apperr.New(http.StatusConflict, "OBJECT_ALREADY_EXISTS", "an object with this primary key already exists").Wrap(err).WithDetails(details)
	case errors.Is(err, objstore.ErrNotFound):
		return apperr.New(http.StatusBadRequest, "OBJECT_NOT_FOUND", "an edited object no longer exists").Wrap(err).WithDetails(details)
	case errors.Is(err, objstore.ErrInvalidEdit), errors.Is(err, objstore.ErrInvalidValue), errors.Is(err, objstore.ErrUnknownType):
		return apperr.New(http.StatusUnprocessableEntity, "EDIT_VALIDATION_FAILED", "%v", err).WithDetails(details)
	case errors.Is(err, objstore.ErrUnsupported):
		return apperr.New(http.StatusNotImplemented, "VIRTUAL_TABLE_UNSUPPORTED", "%v", err)
	}
	return err
}
