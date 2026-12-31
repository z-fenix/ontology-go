package action

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"time"

	"github.com/go-chi/chi/v5"

	"github.com/acme/ontology/internal/objstore"
	"github.com/acme/ontology/internal/platform/apperr"
	"github.com/acme/ontology/internal/platform/httpx"
	"github.com/acme/ontology/internal/platform/metrics"
	"github.com/acme/ontology/internal/platform/obs"
	"github.com/acme/ontology/internal/spec"
	"github.com/acme/ontology/internal/tenant"
	"github.com/acme/ontology/internal/webhook"
)

// Remote function runtimes (TypeScript, Python) run as separate services. For each invocation the
// engine POSTs {ref, actor, params, objects, lists, reader} to <URL>/functions/<ref> and gets back
// {"edits": [...]}. The function reads further objects through reader.url, a callback into this
// service that is valid only while the invocation runs and goes through the same viewer checks and
// read limit as Go functions. Returned edits are validated and committed like any other edits;
// the runtime itself never writes. See runtimes/README.md for the wire format.

// MaxFunctionResponse bounds a runtime's response body.
const MaxFunctionResponse = 4 << 20

// RuntimeRouteContext supplies caller, branch, and version-pin signals for multi-version canary routing.
type RuntimeRouteContext struct {
	Ontology         string
	RuntimeName      string
	Branch           string
	ActorID          string
	Groups           []string
	RequestedVersion string
}

// RemoteRuntime calls functions hosted by an out-of-process runtime.
type RemoteRuntime struct {
	// Name is the logical runtime name declared in ontology YAML (e.g. mro_fn, typescript, python).
	Name string
	// Version identifies the hosted release version served by this endpoint (e.g. v1, v2).
	Version string
	// URL is the runtime service's base URL, e.g. http://ont-fn-mro-v1:9100.
	URL string
	// CallbackURL is this service's base URL as reachable from the runtime.
	CallbackURL string
	// Token, when set, is sent as a bearer token to the runtime.
	Token string
	// Timeout bounds one invocation (default 10s).
	Timeout time.Duration
	// Client defaults to a client that propagates the trace (obs.Client).
	Client *http.Client
	// Callbacks holds the reader endpoints of running invocations.
	Callbacks *FunctionCallbacks
	// MaxConcurrency caps calls in flight to this runtime (0 = unlimited). A call beyond the
	// limit is rejected immediately (FUNCTION_RUNTIME_BUSY) rather than queued, so a slow or
	// stuck runtime cannot pile up Action Service goroutines or Temporal activity slots.
	MaxConcurrency int
	// Breaker, when set, short-circuits calls after consecutive infrastructure failures
	// (network errors, timeouts, bad gateway) rather than every caller waiting out the full
	// Timeout one at a time. Business rejections (the runtime answering 422) do not count
	// towards it.
	Breaker *CircuitBreaker
	// OnOutcome, when set, observes each invocation's infrastructure outcome for canary auto-rollback guards.
	OnOutcome func(infraErr bool, breakerOpen bool, dur time.Duration)

	semOnce sync.Once
	sem     chan struct{}
}

type wireRef struct {
	Type string `json:"type"`
	PK   string `json:"pk"`
}

type wireObject struct {
	Type     string         `json:"type"`
	PK       string         `json:"pk"`
	Version  int64          `json:"version"`
	Markings []string       `json:"markings,omitempty"`
	Props    map[string]any `json:"props"`
}

type wireActor struct {
	ID         string   `json:"id"`
	OrgID      string   `json:"orgId,omitempty"`
	Kind       string   `json:"kind"`
	OnBehalfOf string   `json:"onBehalfOf,omitempty"`
	Groups     []string `json:"groups,omitempty"`
	Roles      []string `json:"roles,omitempty"`
	Markings   []string `json:"markings,omitempty"`
}

type wireReader struct {
	URL     string `json:"url"`
	OSDKURL string `json:"osdkUrl,omitempty"`
	// SystemURL serves reads as a service account; empty unless the action type declares function.systemReader.
	SystemURL string `json:"systemUrl,omitempty"`
}

type functionRequest struct {
	Ref        string                   `json:"ref"`
	Kind       string                   `json:"kind,omitempty"` // "action" (default) | "query"
	Ontology   string                   `json:"ontology,omitempty"`
	ScenarioID string                   `json:"scenarioId,omitempty"`
	Actor      wireActor                `json:"actor"`
	Params     map[string]any           `json:"params"`
	Objects    map[string]*wireObject   `json:"objects"`
	Lists      map[string][]*wireObject `json:"lists"`
	ObjectSets map[string]any           `json:"objectSets,omitempty"`
	Reader     wireReader               `json:"reader"`
}

// wireTarget is the other end of a link. ExpectedVersion is needed if the link changes that object.
type wireTarget struct {
	Type            string `json:"type"`
	PK              string `json:"pk"`
	ExpectedVersion int64  `json:"expectedVersion,omitempty"`
}

type wireEdit struct {
	Op              string         `json:"op"`
	Type            string         `json:"type"`
	PK              string         `json:"pk"`
	Changes         map[string]any `json:"changes,omitempty"`
	Markings        []string       `json:"markings,omitempty"`
	SetMarkings     bool           `json:"setMarkings,omitempty"`
	ExpectedVersion int64          `json:"expectedVersion,omitempty"`
	LinkType        string         `json:"linkType,omitempty"`
	Target          *wireTarget    `json:"target,omitempty"`
}

type functionResponse struct {
	Edits  []wireEdit `json:"edits"`
	Output any        `json:"output"`
}

// QueryActor identifies the caller bound to a FunctionCallbacks token.
type QueryActor struct {
	ID            string
	OrgID         string
	Kind          string
	OnBehalfOf    string
	Groups        []string
	Roles         []string
	Clearance     string
	Markings      []string
	RawAuthHeader string
}

// QueryInvokeInput is one out-of-process read-only FunctionType invocation.
type QueryInvokeInput struct {
	Ontology        string
	ScenarioID      string
	Actor           QueryActor
	Params          map[string]any
	Objects         map[string]*objstore.Object
	Lists           map[string][]*objstore.Object
	ObjectSets      map[string]any
	Reader          Reader
	AllowedWebhooks []string
}

type functionError struct {
	Code    string `json:"errorCode"`
	Message string `json:"message"`
}

type findRequest struct {
	Type  string           `json:"type"`
	Eq    map[string]any   `json:"eq,omitempty"`
	In    map[string][]any `json:"in,omitempty"`
	Limit int              `json:"limit,omitempty"`
}

// FunctionCallbacks serves read callbacks, declarative webhook egress, and the unified internal
// OSDK query proxy for running remote function invocations (Spec §7).
type FunctionCallbacks struct {
	// Webhooks executes outbound HTTP calls declared in the function's webhooks allowlist.
	Webhooks *webhook.Executor
	// OSDKHandler dispatches internal /{token}/osdk/* requests in-process (used by query-service).
	OSDKHandler http.Handler
	// OSDKPrepare optionally attaches trusted caller context before dispatching to OSDKHandler.
	OSDKPrepare func(ctx context.Context, actor QueryActor, scenarioID string) context.Context
	// OSDKBaseURL forwards internal /{token}/osdk/* requests over HTTP (used by action-service -> query-service).
	OSDKBaseURL string
	// OSDKClient is the HTTP client used when OSDKBaseURL is set.
	OSDKClient *http.Client

	mu   sync.Mutex
	live map[string]*invocation
}

type invocation struct {
	ctx             context.Context
	ont             *spec.CompiledOntology
	reader          Reader
	system          SystemReader // nil unless the action type declares function.systemReader
	actor           QueryActor
	scenarioID      string
	allowedWebhooks map[string]bool
}

// NewFunctionCallbacks builds an empty callback registry.
func NewFunctionCallbacks() *FunctionCallbacks {
	return &FunctionCallbacks{live: map[string]*invocation{}}
}

func (c *FunctionCallbacks) add(inv *invocation) (string, error) {
	b := make([]byte, 32)
	if _, err := rand.Read(b); err != nil {
		return "", err
	}
	token := hex.EncodeToString(b)
	c.mu.Lock()
	defer c.mu.Unlock()
	c.live[token] = inv
	return token, nil
}

func (c *FunctionCallbacks) remove(token string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	delete(c.live, token)
}

func (c *FunctionCallbacks) get(token string) *invocation {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.live[token]
}

// Handler serves POST /{token}/get, POST /{token}/find, the same two under /{token}/system for reads as a service
// account, POST /{token}/webhooks/{webhook}, and GET/POST /{token}/osdk/*; mount it at /internal/function-reads.
func (c *FunctionCallbacks) Handler() http.Handler {
	r := chi.NewRouter()
	r.Post("/{token}/get", c.readGet)
	r.Post("/{token}/find", c.readFind)
	r.Post("/{token}/system/get", c.systemGet)
	r.Post("/{token}/system/find", c.systemFind)
	r.Post("/{token}/webhooks/{webhook}", c.callWebhook)
	r.Get("/{token}/osdk/*", c.proxyOSDK)
	r.Post("/{token}/osdk/*", c.proxyOSDK)
	return r
}

func toWire(o *objstore.Object) *wireObject {
	if o == nil {
		return nil
	}
	return &wireObject{Type: o.Ref.Type, PK: o.Ref.PK, Version: o.Version, Markings: o.Markings, Props: o.Props}
}

func (c *FunctionCallbacks) lookup(w http.ResponseWriter, r *http.Request) *invocation {
	inv := c.get(chi.URLParam(r, "token"))
	if inv == nil {
		httpx.WriteError(w, r, apperr.New(http.StatusNotFound, "INVOCATION_NOT_FOUND", "no running function invocation"))
	}
	return inv
}

func readError(err error) error {
	if errors.Is(err, objstore.ErrNotFound) {
		return apperr.New(http.StatusNotFound, "OBJECT_NOT_FOUND", "%v", err)
	}
	var ae *apperr.Error
	if errors.As(err, &ae) {
		return ae
	}
	return apperr.New(http.StatusUnprocessableEntity, "FUNCTION_READ_FAILED", "%v", err)
}

func (c *FunctionCallbacks) readGet(w http.ResponseWriter, r *http.Request) {
	inv := c.lookup(w, r)
	if inv == nil {
		return
	}
	var ref wireRef
	if err := httpx.DecodeJSON(r, &ref); err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	if inv.reader == nil {
		httpx.WriteError(w, r, apperr.New(http.StatusNotImplemented, "READER_UNAVAILABLE", "legacy reader is not configured"))
		return
	}
	o, err := inv.reader.Get(inv.ctx, objstore.ObjectRef{Type: ref.Type, PK: ref.PK})
	if err != nil {
		httpx.WriteError(w, r, readError(err))
		return
	}
	httpx.WriteJSON(w, http.StatusOK, toWire(o))
}

func (c *FunctionCallbacks) readFind(w http.ResponseWriter, r *http.Request) {
	inv := c.lookup(w, r)
	if inv == nil {
		return
	}
	req, f, err := decodeFind(inv.ont, r)
	if err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	limit, everything := req.Limit, false
	if limit <= 0 || limit > MaxFindResults {
		limit, everything = MaxFindResults, true
	}
	if inv.reader == nil {
		httpx.WriteError(w, r, apperr.New(http.StatusNotImplemented, "READER_UNAVAILABLE", "legacy reader is not configured"))
		return
	}
	objs, more, err := inv.reader.Find(inv.ctx, req.Type, f, limit)
	if err != nil {
		httpx.WriteError(w, r, readError(err))
		return
	}
	if more && everything { // the function would take a part for the whole
		httpx.WriteError(w, r, apperr.New(http.StatusUnprocessableEntity, "TOO_MANY_OBJECTS",
			"more than %d objects of type %s match; narrow the search, or pass a limit of at most %d to get a part of them", MaxFindResults, req.Type, MaxFindResults))
		return
	}
	out := make([]*wireObject, 0, len(objs))
	for _, o := range objs {
		out = append(out, toWire(o))
	}
	httpx.WriteJSON(w, http.StatusOK, map[string]any{"data": out, "hasMore": more})
}

// decodeFind reads the request of a search and converts its values to the types of the properties.
func decodeFind(ont *spec.CompiledOntology, r *http.Request) (findRequest, objstore.Filter, error) {
	f := objstore.Filter{Eq: map[string]any{}, In: map[string][]any{}}
	dec := json.NewDecoder(r.Body)
	dec.UseNumber()
	dec.DisallowUnknownFields()
	var req findRequest
	if err := dec.Decode(&req); err != nil {
		return req, f, apperr.BadRequest("INVALID_BODY", "invalid request body: %v", err)
	}
	ot := ont.ObjectTypes[req.Type]
	if ot == nil {
		return req, f, apperr.BadRequest("UNKNOWN_OBJECT_TYPE", "unknown object type %q", req.Type)
	}
	for k, v := range req.Eq {
		cv, err := filterValue(ot, k, v)
		if err != nil {
			return req, f, err
		}
		f.Eq[k] = cv
	}
	for k, vs := range req.In {
		f.In[k] = []any{}
		for _, v := range vs {
			cv, err := filterValue(ot, k, v)
			if err != nil {
				return req, f, err
			}
			f.In[k] = append(f.In[k], cv)
		}
	}
	return req, f, nil
}

// systemInvocation returns the invocation if its function may read as a service account.
func (c *FunctionCallbacks) systemInvocation(w http.ResponseWriter, r *http.Request) *invocation {
	inv := c.lookup(w, r)
	if inv != nil && inv.system == nil {
		httpx.WriteError(w, r, apperr.New(http.StatusForbidden, "SYSTEM_READ_NOT_DECLARED", "the action type declares no function.systemReader"))
		return nil
	}
	return inv
}

func (c *FunctionCallbacks) systemGet(w http.ResponseWriter, r *http.Request) {
	inv := c.systemInvocation(w, r)
	if inv == nil {
		return
	}
	var ref wireRef
	if err := httpx.DecodeJSON(r, &ref); err != nil {
		httpx.WriteError(w, r, inv.system.Fail(err))
		return
	}
	o, err := inv.system.Get(inv.ctx, objstore.ObjectRef{Type: ref.Type, PK: ref.PK})
	if err != nil {
		httpx.WriteError(w, r, readError(err))
		return
	}
	httpx.WriteJSON(w, http.StatusOK, toWire(o))
}

func (c *FunctionCallbacks) systemFind(w http.ResponseWriter, r *http.Request) {
	inv := c.systemInvocation(w, r)
	if inv == nil {
		return
	}
	req, f, err := decodeFind(inv.ont, r)
	if err == nil && req.Limit != 0 {
		err = apperr.BadRequest("INVALID_BODY", "a search as a service account has no limit: it returns every match")
	}
	if err != nil {
		httpx.WriteError(w, r, inv.system.Fail(err))
		return
	}
	objs, err := inv.system.Find(inv.ctx, req.Type, f)
	if err != nil {
		httpx.WriteError(w, r, readError(err))
		return
	}
	out := make([]*wireObject, 0, len(objs))
	for _, o := range objs {
		out = append(out, toWire(o))
	}
	httpx.WriteJSON(w, http.StatusOK, map[string]any{"data": out})
}

type webhookProxyRequest struct {
	PathSuffix string            `json:"pathSuffix,omitempty"`
	Query      map[string]string `json:"query,omitempty"`
	Headers    map[string]string `json:"headers,omitempty"`
	Body       map[string]any    `json:"body,omitempty"`
}

func (c *FunctionCallbacks) callWebhook(w http.ResponseWriter, r *http.Request) {
	inv := c.lookup(w, r)
	if inv == nil {
		return
	}
	name := chi.URLParam(r, "webhook")
	if !inv.allowedWebhooks[name] {
		httpx.WriteError(w, r, apperr.New(http.StatusForbidden, "WEBHOOK_NOT_DECLARED",
			"webhook %q is not declared in this function's webhooks allowlist", name))
		return
	}
	wh := inv.ont.Webhooks[name]
	if wh == nil {
		httpx.WriteError(w, r, apperr.New(http.StatusNotFound, "WEBHOOK_NOT_FOUND",
			"webhook %q is not defined in ontology %q", name, inv.ont.APIName))
		return
	}
	if c.Webhooks == nil {
		httpx.WriteError(w, r, apperr.New(http.StatusNotImplemented, "WEBHOOK_UNAVAILABLE",
			"webhook egress executor is not configured on this service"))
		return
	}
	var req webhookProxyRequest
	if r.ContentLength != 0 {
		raw, err := io.ReadAll(io.LimitReader(r.Body, 1<<20))
		if err != nil {
			httpx.WriteError(w, r, apperr.BadRequest("INVALID_BODY", "cannot read body: %v", err))
			return
		}
		if len(bytes.TrimSpace(raw)) > 0 {
			dec := json.NewDecoder(bytes.NewReader(raw))
			dec.UseNumber()
			dec.DisallowUnknownFields()
			if err := dec.Decode(&req); err != nil {
				httpx.WriteError(w, r, apperr.BadRequest("INVALID_BODY", "invalid webhook request body: %v", err))
				return
			}
		}
	}
	u, err := url.Parse(wh.URL)
	if err != nil || u.Scheme == "" || u.Host == "" {
		httpx.WriteError(w, r, apperr.BadRequest("INVALID_WEBHOOK_URL", "webhook %q URL cannot be statically resolved without action template variables", name))
		return
	}
	if sfx := strings.TrimSpace(req.PathSuffix); sfx != "" {
		if strings.Contains(sfx, "..") || strings.HasPrefix(sfx, "//") || strings.Contains(sfx, "://") {
			httpx.WriteError(w, r, apperr.BadRequest("INVALID_WEBHOOK_PATH", "invalid pathSuffix %q", sfx))
			return
		}
		u.Path = strings.TrimRight(u.Path, "/") + "/" + strings.TrimLeft(sfx, "/")
	}
	if len(req.Query) > 0 {
		q := u.Query()
		for k, v := range req.Query {
			q.Set(k, v)
		}
		u.RawQuery = q.Encode()
	}
	cleanHeaders := map[string]string{}
	for k, v := range req.Headers {
		kl := strings.ToLower(strings.TrimSpace(k))
		if kl == "authorization" || kl == "host" {
			continue
		}
		cleanHeaders[k] = v
	}
	body := req.Body
	if body == nil {
		body = wh.Body
	}
	resp, err := c.Webhooks.Do(inv.ctx, webhook.Request{
		Name:      wh.Name,
		Method:    wh.Method,
		URL:       u.String(),
		Headers:   cleanHeaders,
		Body:      body,
		TimeoutMs: wh.TimeoutMs,
		Retry:     wh.Retry,
		Auth:      wh.Auth,
		TLS:       wh.TLS,
	}, "")
	if err != nil {
		ae := apperr.New(http.StatusBadGateway, "WEBHOOK_CALL_FAILED", "webhook %s failed: %v", name, err)
		if resp != nil {
			ae = ae.WithDetails(map[string]any{"status": resp.Status, "body": resp.Body})
		}
		httpx.WriteError(w, r, ae)
		return
	}
	out := map[string]any{"status": resp.Status, "body": resp.Body}
	var parsed any
	if resp.Body != "" && json.Unmarshal([]byte(resp.Body), &parsed) == nil {
		out["json"] = parsed
	}
	httpx.WriteJSON(w, http.StatusOK, out)
}

func (c *FunctionCallbacks) proxyOSDK(w http.ResponseWriter, r *http.Request) {
	inv := c.lookup(w, r)
	if inv == nil {
		return
	}
	if r.Method != http.MethodGet && r.Method != http.MethodPost {
		httpx.WriteError(w, r, apperr.New(http.StatusMethodNotAllowed, "OSDK_METHOD_NOT_ALLOWED", "internal OSDK proxy only allows GET and POST"))
		return
	}
	subPath := "/" + strings.TrimLeft(chi.URLParam(r, "*"), "/")
	wantPrefix := "/api/v1/ontologies/" + inv.ont.APIName + "/"
	if !strings.HasPrefix(subPath, wantPrefix) {
		httpx.WriteError(w, r, apperr.New(http.StatusForbidden, "OSDK_PATH_FORBIDDEN",
			"internal OSDK proxy only allows queries on ontology %q", inv.ont.APIName))
		return
	}
	rel := strings.TrimPrefix(subPath, wantPrefix)
	if strings.HasPrefix(rel, "actions/") || rel == "actions" ||
		strings.HasPrefix(rel, "scenarios") || strings.HasPrefix(rel, "attachments/upload") {
		httpx.WriteError(w, r, apperr.New(http.StatusForbidden, "OSDK_WRITE_FORBIDDEN",
			"internal OSDK proxy is strictly read-only (%s is not allowed)", rel))
		return
	}

	applyBoundHeaders := func(h http.Header) {
		h.Del("Authorization")
		h.Del("X-Actor")
		h.Del("X-Org-Id")
		h.Del("X-Actor-Kind")
		h.Del("X-On-Behalf-Of")
		h.Del("X-Actor-Groups")
		h.Del("X-Actor-Roles")
		h.Del("X-Actor-Clearance")
		h.Del("X-Actor-Markings")
		h.Del("X-Onto-Scenario")
		h.Del(tenant.BranchHeader)
		if inv.actor.RawAuthHeader != "" {
			h.Set("Authorization", inv.actor.RawAuthHeader)
		}
		if inv.actor.ID != "" {
			h.Set("X-Actor", inv.actor.ID)
		}
		if inv.actor.OrgID != "" {
			h.Set("X-Org-Id", inv.actor.OrgID)
		}
		if inv.actor.Kind != "" {
			h.Set("X-Actor-Kind", inv.actor.Kind)
		}
		if inv.actor.OnBehalfOf != "" {
			h.Set("X-On-Behalf-Of", inv.actor.OnBehalfOf)
		}
		if len(inv.actor.Groups) > 0 {
			h.Set("X-Actor-Groups", strings.Join(inv.actor.Groups, ","))
		}
		if len(inv.actor.Roles) > 0 {
			h.Set("X-Actor-Roles", strings.Join(inv.actor.Roles, ","))
		}
		if inv.actor.Clearance != "" {
			h.Set("X-Actor-Clearance", inv.actor.Clearance)
		}
		if len(inv.actor.Markings) > 0 {
			h.Set("X-Actor-Markings", strings.Join(inv.actor.Markings, ","))
		}
		if inv.scenarioID != "" {
			h.Set(ScenarioHeader, inv.scenarioID)
		}
		if b := tenant.BranchFrom(inv.ctx); b != tenant.DefaultBranch {
			h.Set(tenant.BranchHeader, b)
		}
	}

	if c.OSDKHandler != nil {
		pctx := inv.ctx
		if c.OSDKPrepare != nil {
			pctx = c.OSDKPrepare(pctx, inv.actor, inv.scenarioID)
		}
		// Clear any outer chi.RouteContext carried by inv.ctx so nested in-process OSDK routing starts clean.
		subReq := r.Clone(context.WithValue(pctx, chi.RouteCtxKey, nil))
		subReq.RequestURI = ""
		subReq.URL.Path = subPath
		subReq.URL.RawPath = ""
		applyBoundHeaders(subReq.Header)
		c.OSDKHandler.ServeHTTP(w, subReq)
		return
	}

	if c.OSDKBaseURL == "" {
		httpx.WriteError(w, r, apperr.New(http.StatusNotImplemented, "OSDK_PROXY_UNAVAILABLE",
			"internal OSDK query proxy is not configured on this service"))
		return
	}
	targetURL := strings.TrimRight(c.OSDKBaseURL, "/") + subPath
	if r.URL.RawQuery != "" {
		targetURL += "?" + r.URL.RawQuery
	}
	upReq, err := http.NewRequestWithContext(inv.ctx, r.Method, targetURL, r.Body)
	if err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	for k, vv := range r.Header {
		for _, v := range vv {
			upReq.Header.Add(k, v)
		}
	}
	applyBoundHeaders(upReq.Header)
	client := c.OSDKClient
	if client == nil {
		client = obs.Client(0)
	}
	resp, err := client.Do(upReq)
	if err != nil {
		httpx.WriteError(w, r, apperr.New(http.StatusBadGateway, "OSDK_PROXY_FAILED", "query service unreachable").Wrap(err))
		return
	}
	defer resp.Body.Close()
	if ct := resp.Header.Get("Content-Type"); ct != "" {
		w.Header().Set("Content-Type", ct)
	}
	if ver := resp.Header.Get("X-Ontology-Version"); ver != "" {
		w.Header().Set("X-Ontology-Version", ver)
	}
	w.WriteHeader(resp.StatusCode)
	_, _ = io.Copy(w, io.LimitReader(resp.Body, MaxFunctionResponse))
}

func filterValue(ot *spec.ObjectType, prop string, v any) (any, error) {
	p := ot.Properties[prop]
	if p == nil {
		return nil, apperr.BadRequest("UNKNOWN_PROPERTY", "%s has no property %q", ot.APIName, prop)
	}
	if !scalarBase(p.Type.Base) {
		return nil, apperr.BadRequest("FIELD_NOT_FILTERABLE", "%s.%s cannot be filtered on", ot.APIName, prop)
	}
	cv, err := coerce(p.Type.Base, v)
	if err != nil {
		return nil, apperr.BadRequest("INVALID_FILTER", "%s.%s: %v", ot.APIName, prop, err)
	}
	return cv, nil
}

func scalarBase(b spec.BaseType) bool {
	switch b {
	case spec.TString, spec.TUUID, spec.TAttachment, spec.TInteger, spec.TLong, spec.TDouble, spec.TDecimal,
		spec.TBoolean, spec.TTimestamp, spec.TDate:
		return true
	}
	return false
}

// Func returns a Func that invokes ref in this runtime.
func (rt *RemoteRuntime) Func(ont *spec.CompiledOntology, ref string, allowedWebhooks ...string) Func {
	return func(ctx context.Context, in FuncInput) ([]objstore.Edit, error) {
		var edits []objstore.Edit
		err := rt.withAdmission(func() error {
			var cerr error
			edits, cerr = rt.call(ctx, ont, ref, in, allowedWebhooks)
			return cerr
		})
		return edits, err
	}
}

// CallQuery invokes a read-only FunctionType in this runtime and returns its decoded JSON output.
func (rt *RemoteRuntime) CallQuery(ctx context.Context, ont *spec.CompiledOntology, ref string, in QueryInvokeInput) (any, error) {
	var out any
	err := rt.withAdmission(func() error {
		var cerr error
		out, cerr = rt.callQuery(ctx, ont, ref, in)
		return cerr
	})
	return out, err
}

func (rt *RemoteRuntime) withAdmission(run func() error) error {
	if rt.Breaker != nil && !rt.Breaker.Allow() {
		metrics.CountRuntimeRejection(rt.Name, "circuit_open")
		if rt.OnOutcome != nil {
			rt.OnOutcome(true, true, 0)
		}
		return apperr.New(http.StatusServiceUnavailable, "FUNCTION_RUNTIME_UNAVAILABLE",
			"the %s function runtime is temporarily unavailable (circuit open after repeated failures)", rt.Name)
	}
	if sem := rt.semaphore(); sem != nil {
		select {
		case sem <- struct{}{}:
			defer func() { <-sem }()
		default:
			metrics.CountRuntimeRejection(rt.Name, "concurrency_limit")
			return apperr.New(http.StatusServiceUnavailable, "FUNCTION_RUNTIME_BUSY",
				"the %s function runtime is at its concurrency limit (%d)", rt.Name, rt.MaxConcurrency)
		}
	}
	start := time.Now()
	err := run()
	dur := time.Since(start)
	infraErr := isRuntimeInfraError(err)
	breakerOpen := false
	if rt.Breaker != nil {
		rt.Breaker.RecordResult(!infraErr)
		if infraErr {
			breakerOpen = !rt.Breaker.Allow()
		}
	}
	metrics.ObserveRuntimeCall(rt.Name, err, dur)
	if rt.Version != "" {
		metrics.ObserveFunctionReleaseCall(rt.Name, rt.Version, err)
	}
	if rt.OnOutcome != nil {
		rt.OnOutcome(infraErr, breakerOpen, dur)
	}
	return err
}

// semaphore lazily creates the concurrency-limiting channel the first time it is needed; a nil
// return (MaxConcurrency <= 0) means unlimited.
func (rt *RemoteRuntime) semaphore() chan struct{} {
	if rt.MaxConcurrency <= 0 {
		return nil
	}
	rt.semOnce.Do(func() { rt.sem = make(chan struct{}, rt.MaxConcurrency) })
	return rt.sem
}

// isRuntimeInfraError reports whether err means the runtime itself is unhealthy (network
// failure, timeout, bad gateway, oversized response) rather than the function answering
// normally with a business rejection — only the former should trip the circuit breaker, since a
// steady stream of expected 422s is not a reason to stop sending calls.
func isRuntimeInfraError(err error) bool {
	if err == nil {
		return false
	}
	var ae *apperr.Error
	if errors.As(err, &ae) && (ae.HTTPStatus == http.StatusUnprocessableEntity || ae.HTTPStatus == http.StatusForbidden) {
		return false
	}
	return true
}

func makeWebhookSet(names []string) map[string]bool {
	if len(names) == 0 {
		return nil
	}
	m := make(map[string]bool, len(names))
	for _, n := range names {
		if n = strings.TrimSpace(n); n != "" {
			m[n] = true
		}
	}
	return m
}

// call is RemoteRuntime.Func without admission control or metrics, split out so those concerns
// do not clutter the wire protocol itself.
func (rt *RemoteRuntime) call(ctx context.Context, ont *spec.CompiledOntology, ref string, in FuncInput, allowedWebhooks []string) ([]objstore.Edit, error) {
	scenarioID := ""
	if ov := objstore.ScenarioOverlayFromContext(ctx); ov != nil {
		scenarioID = ov.ScenarioID
	}
	inv := &invocation{
		ont:    ont,
		reader: in.Reader,
		system: in.SystemReader,
		actor: QueryActor{
			ID:            in.Actor.ID,
			OrgID:         in.Actor.OrgID,
			Kind:          string(in.Actor.Kind),
			OnBehalfOf:    in.Actor.OnBehalfOf,
			Groups:        in.Actor.Groups,
			Roles:         in.Actor.Roles,
			Clearance:     in.Actor.Clearance,
			Markings:      in.Actor.Markings,
			RawAuthHeader: in.Actor.RawAuthHeader,
		},
		scenarioID:      scenarioID,
		allowedWebhooks: makeWebhookSet(allowedWebhooks),
	}
	req := functionRequest{
		Ref:        ref,
		Kind:       "action",
		Ontology:   ont.APIName,
		ScenarioID: scenarioID,
		Actor: wireActor{
			ID:         in.Actor.ID,
			OrgID:      in.Actor.OrgID,
			Kind:       string(in.Actor.Kind),
			OnBehalfOf: in.Actor.OnBehalfOf,
			Groups:     in.Actor.Groups,
			Roles:      in.Actor.Roles,
			Markings:   in.Actor.Markings,
		},
		Params:  in.Params,
		Objects: map[string]*wireObject{},
		Lists:   map[string][]*wireObject{},
	}
	for name, o := range in.Objects {
		req.Objects[name] = toWire(o)
	}
	for name, list := range in.Lists {
		for _, o := range list {
			req.Lists[name] = append(req.Lists[name], toWire(o))
		}
	}
	out, err := rt.doInvoke(ctx, ref, inv, req)
	if err != nil {
		return nil, err
	}
	return decodeEdits(ont, out.Edits)
}

func (rt *RemoteRuntime) callQuery(ctx context.Context, ont *spec.CompiledOntology, ref string, in QueryInvokeInput) (any, error) {
	inv := &invocation{
		ont:             ont,
		reader:          in.Reader,
		actor:           in.Actor,
		scenarioID:      in.ScenarioID,
		allowedWebhooks: makeWebhookSet(in.AllowedWebhooks),
	}
	req := functionRequest{
		Ref:        ref,
		Kind:       "query",
		Ontology:   ont.APIName,
		ScenarioID: in.ScenarioID,
		Actor: wireActor{
			ID:         in.Actor.ID,
			OrgID:      in.Actor.OrgID,
			Kind:       in.Actor.Kind,
			OnBehalfOf: in.Actor.OnBehalfOf,
			Groups:     in.Actor.Groups,
			Roles:      in.Actor.Roles,
			Markings:   in.Actor.Markings,
		},
		Params:     in.Params,
		Objects:    map[string]*wireObject{},
		Lists:      map[string][]*wireObject{},
		ObjectSets: in.ObjectSets,
	}
	for name, o := range in.Objects {
		req.Objects[name] = toWire(o)
	}
	for name, list := range in.Lists {
		for _, o := range list {
			req.Lists[name] = append(req.Lists[name], toWire(o))
		}
	}
	out, err := rt.doInvoke(ctx, ref, inv, req)
	if err != nil {
		return nil, err
	}
	return out.Output, nil
}

func (rt *RemoteRuntime) doInvoke(ctx context.Context, ref string, inv *invocation, req functionRequest) (*functionResponse, error) {
	if rt.Callbacks == nil || rt.CallbackURL == "" {
		return nil, apperr.New(http.StatusNotImplemented, "FUNCTION_RUNTIME_UNAVAILABLE",
			"runtime %s has no callback URL configured", rt.Name)
	}
	timeout := rt.Timeout
	if timeout <= 0 {
		timeout = 10 * time.Second
	}
	cctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	inv.ctx = cctx
	token, err := rt.Callbacks.add(inv)
	if err != nil {
		return nil, err
	}
	defer rt.Callbacks.remove(token)

	cbBase := strings.TrimRight(rt.CallbackURL, "/") + "/internal/function-reads/" + token
	req.Reader = wireReader{URL: cbBase, OSDKURL: cbBase + "/osdk"}
	if inv.system != nil {
		req.Reader.SystemURL = cbBase + "/system"
	}
	body, err := json.Marshal(req)
	if err != nil {
		return nil, err
	}
	hr, err := http.NewRequestWithContext(cctx, http.MethodPost,
		strings.TrimRight(rt.URL, "/")+"/functions/"+url.PathEscape(ref), bytes.NewReader(body))
	if err != nil {
		return nil, err
	}
	hr.Header.Set("Content-Type", "application/json")
	if rt.Token != "" {
		hr.Header.Set("Authorization", "Bearer "+rt.Token)
	}
	client := rt.Client
	if client == nil {
		client = obs.Client(0)
	}
	resp, err := client.Do(hr)
	if err != nil {
		return nil, apperr.New(http.StatusBadGateway, "FUNCTION_RUNTIME_UNAVAILABLE",
			"cannot reach the %s function runtime", rt.Name).Wrap(err)
	}
	defer resp.Body.Close()
	raw, err := io.ReadAll(io.LimitReader(resp.Body, MaxFunctionResponse+1))
	if err != nil {
		return nil, apperr.New(http.StatusBadGateway, "FUNCTION_FAILED", "reading the %s runtime response", rt.Name).Wrap(err)
	}
	if len(raw) > MaxFunctionResponse {
		return nil, apperr.New(http.StatusBadGateway, "FUNCTION_FAILED", "function %s returned more than %d bytes", ref, MaxFunctionResponse)
	}
	if resp.StatusCode != http.StatusOK {
		var fe functionError
		_ = json.Unmarshal(raw, &fe)
		if resp.StatusCode == http.StatusUnprocessableEntity || resp.StatusCode == http.StatusForbidden {
			if fe.Code == "" {
				if resp.StatusCode == http.StatusForbidden {
					fe.Code = "FUNCTION_FORBIDDEN"
				} else {
					fe.Code = "FUNCTION_REJECTED"
				}
			}
			return nil, apperr.New(resp.StatusCode, fe.Code, "%s", fe.Message)
		}
		return nil, apperr.New(http.StatusBadGateway, "FUNCTION_FAILED",
			"function %s failed in the %s runtime (HTTP %d): %s", ref, rt.Name, resp.StatusCode, fe.Message)
	}
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.UseNumber()
	var out functionResponse
	if err := dec.Decode(&out); err != nil {
		return nil, apperr.New(http.StatusBadGateway, "FUNCTION_FAILED", "function %s returned an invalid response: %v", ref, err)
	}
	return &out, nil
}

// decodeEdits converts wire edits, coercing changed values to their property types. An edit that changes an existing
// object must give the version that the function read, or it could overwrite a change that the function has not seen.
func decodeEdits(ont *spec.CompiledOntology, in []wireEdit) ([]objstore.Edit, error) {
	bad := func(i int, format string, args ...any) error {
		return apperr.New(http.StatusUnprocessableEntity, "EDIT_VALIDATION_FAILED", "function edit %d: %s", i, fmt.Sprintf(format, args...))
	}
	out := make([]objstore.Edit, 0, len(in))
	touched := map[objstore.ObjectRef]bool{} // created here, or checked against the version of an earlier edit
	for i, we := range in {
		op := objstore.EditOp(strings.ToUpper(we.Op))
		switch op {
		case objstore.OpCreate, objstore.OpModify, objstore.OpCreateOrModify, objstore.OpDelete, objstore.OpLink, objstore.OpUpdateLink, objstore.OpUnlink:
		default:
			return nil, bad(i, "unknown op %q", we.Op)
		}
		ot := ont.ObjectTypes[we.Type]
		if we.Type == "" || (we.PK == "" && !((op == objstore.OpCreate || op == objstore.OpCreateOrModify) && ot != nil && ot.PrimaryKeyStrategy.IsAuto())) {
			return nil, bad(i, "type and pk are required")
		}
		ed := objstore.Edit{Op: op, Ref: objstore.ObjectRef{Type: we.Type, PK: we.PK},
			Markings: we.Markings, SetMarkings: we.SetMarkings || len(we.Markings) > 0,
			ExpectedVersion: max(we.ExpectedVersion, 0), LinkType: we.LinkType}
		if op == objstore.OpLink || op == objstore.OpUpdateLink || op == objstore.OpUnlink {
			if we.LinkType == "" || we.Target == nil || we.Target.Type == "" || we.Target.PK == "" {
				return nil, bad(i, "%s needs linkType and target", op)
			}
			ed.Target = objstore.ObjectRef{Type: we.Target.Type, PK: we.Target.PK}
		}
		fk, isFK := objstore.ForeignKeyEdit(ont, ed)
		field := "expectedVersion"
		if fk.Ref != ed.Ref {
			field, ed.ExpectedVersion = "target.expectedVersion", max(we.Target.ExpectedVersion, 0)
		}
		if isFK || op == objstore.OpModify || op == objstore.OpDelete {
			if ed.ExpectedVersion == 0 && !touched[fk.Ref] && ont.ObjectTypes[fk.Ref.Type] != nil {
				return nil, bad(i, "%s needs %s, the version of %s that the function read", op, field, fk.Ref)
			}
			touched[fk.Ref] = true
		} else if op == objstore.OpCreate || op == objstore.OpCreateOrModify {
			touched[fk.Ref] = true
		}
		if len(we.Changes) > 0 {
			ed.Changes = make(map[string]any, len(we.Changes))
			var propMap map[string]*spec.Property
			if op == objstore.OpLink || op == objstore.OpUpdateLink {
				if lt := ont.LinkTypes[we.LinkType]; lt != nil {
					if lt.ViaObjectType != nil {
						if midOT := ont.ObjectTypes[lt.ViaObjectType.ObjectType]; midOT != nil {
							propMap = midOT.Properties
						}
					} else {
						propMap = lt.Properties
					}
				}
			} else if ot != nil {
				propMap = ot.Properties
			}
			for k, v := range we.Changes {
				ed.Changes[k] = v
				if propMap == nil || v == nil {
					continue // unknown types and properties are reported by edit validation
				}
				p := propMap[k]
				if p == nil || !scalarBase(p.Type.Base) {
					continue
				}
				if (op == objstore.OpCreate || op == objstore.OpCreateOrModify) && ot != nil && isAutoValue(v) && ((k == ot.PrimaryKey && ot.PrimaryKeyStrategy.IsAuto()) || p.CodeRule != "") {
					continue // resolved immediately afterward by resolveAutoIDs
				}
				cv, err := coerce(p.Type.Base, v)
				if err != nil {
					return nil, bad(i, "%s.%s: %v", we.Type, k, err)
				}
				ed.Changes[k] = cv
			}
		}
		out = append(out, ed)
	}
	return out, nil
}

// ParseRuntimes parses "mro_fn=http://127.0.0.1:9101,python=http://py:9100".
func ParseRuntimes(s string) (map[string]string, error) {
	out := map[string]string{}
	for _, part := range strings.Split(s, ",") {
		if part = strings.TrimSpace(part); part == "" {
			continue
		}
		name, u, ok := strings.Cut(part, "=")
		name, u = strings.TrimSpace(name), strings.TrimSpace(u)
		if !ok || !spec.ValidRuntimeName(name) || name == "go" {
			return nil, fmt.Errorf("invalid function runtime %q: want <runtime-name>=<url>", part)
		}
		if pu, err := url.Parse(u); err != nil || (pu.Scheme != "http" && pu.Scheme != "https") || pu.Host == "" {
			return nil, fmt.Errorf("invalid URL for runtime %s: %q", name, u)
		}
		out[name] = u
	}
	return out, nil
}
