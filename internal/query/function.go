package query

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"math/big"
	"net/http"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"github.com/google/cel-go/cel"
	"github.com/google/uuid"

	"github.com/acme/ontology/internal/action"
	"github.com/acme/ontology/internal/objstore"
	"github.com/acme/ontology/internal/platform/apperr"
	"github.com/acme/ontology/internal/spec"
	"github.com/acme/ontology/internal/tenant"
	"github.com/acme/ontology/internal/webhook"
)

// ExecuteFunctionRequest invokes a read-only FunctionType.
type ExecuteFunctionRequest struct {
	Parameters      map[string]any `json:"parameters"`
	OntologyVersion *int64         `json:"ontologyVersion,omitempty"`
	ProviderMode    string         `json:"providerMode,omitempty"` // optional for AIP Logic: live | replay
	Model           string         `json:"model,omitempty"`
}

// ExecuteFunctionResult wraps the typed output of a read-only FunctionType execution.
type ExecuteFunctionResult struct {
	Function        string `json:"function"`
	Output          any    `json:"output"`
	OntologyVersion int64  `json:"ontologyVersion"`
	ProviderMode    string `json:"providerMode,omitempty"`
	Provider        string `json:"provider,omitempty"`
	Model           string `json:"model,omitempty"`
}

// FunctionWebhookCall is an optional override payload for declarative webhook calls inside a Go QueryFunc.
type FunctionWebhookCall struct {
	PathSuffix string
	Query      map[string]string
	Headers    map[string]string
	Body       map[string]any
}

// QueryFuncInput carries validated inputs and governed capabilities for a Go read-only FunctionType.
type QueryFuncInput struct {
	Caller     Caller
	ScenarioID string
	Params     map[string]any
	Objects    map[string]*objstore.Object
	Lists      map[string][]*objstore.Object
	ObjectSets map[string]objstore.ObjectSetDef
	Service    *Service
	CallHook   func(ctx context.Context, name string, call FunctionWebhookCall) (*webhook.Response, error)
}

// QueryFunc implements a read-only FunctionType in Go.
type QueryFunc func(ctx context.Context, in QueryFuncInput) (any, error)

// QueryFunctionRegistry stores registered Go read-only FunctionType implementations by ref.
type QueryFunctionRegistry struct {
	mu  sync.RWMutex
	fns map[string]QueryFunc
}

// NewQueryFunctionRegistry allocates an empty QueryFunctionRegistry.
func NewQueryFunctionRegistry() *QueryFunctionRegistry {
	return &QueryFunctionRegistry{fns: map[string]QueryFunc{}}
}

// Register binds ref to fn.
func (r *QueryFunctionRegistry) Register(ref string, fn QueryFunc) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.fns[ref] = fn
}

// Lookup resolves ref.
func (r *QueryFunctionRegistry) Lookup(ref string) (QueryFunc, bool) {
	if r == nil {
		return nil, false
	}
	r.mu.RLock()
	defer r.mu.RUnlock()
	fn, ok := r.fns[ref]
	return fn, ok
}

type trustedCallerCtxKey struct{}

// withTrustedCaller attaches an already-authenticated Caller to ctx for internal in-process OSDK callbacks.
func withTrustedCaller(ctx context.Context, c Caller) context.Context {
	return context.WithValue(ctx, trustedCallerCtxKey{}, c)
}

func trustedCallerFromContext(ctx context.Context) (Caller, bool) {
	if ctx == nil {
		return Caller{}, false
	}
	c, ok := ctx.Value(trustedCallerCtxKey{}).(Caller)
	return c, ok
}

// ConfigureOSDKCallbacks wires cbs to dispatch /{token}/osdk/* directly into h.Routes() in-process,
// preserving the invoking principal and Scenario overlay without requiring external auth headers.
func (h *Handler) ConfigureOSDKCallbacks(cbs *action.FunctionCallbacks) {
	if cbs == nil || h == nil {
		return
	}
	cbs.OSDKHandler = h.Routes()
	cbs.OSDKPrepare = func(ctx context.Context, actor action.QueryActor, _ string) context.Context {
		c := Caller{
			ID:         actor.ID,
			OrgID:      actor.OrgID,
			Kind:       actor.Kind,
			OnBehalfOf: actor.OnBehalfOf,
			Groups:     actor.Groups,
			Roles:      actor.Roles,
			Clearance:  actor.Clearance,
			Markings:   actor.Markings,
		}
		if c.OrgID != "" {
			ctx = tenant.WithOrg(ctx, c.OrgID)
		}
		ctx = objstore.WithCallerMarkings(ctx, c.Markings)
		return withTrustedCaller(ctx, c)
	}
}

// ExecuteFunction validates parameters, executes a Go/TS/Python read-only FunctionType under caller
// permissions (and active ScenarioOverlay if present), validates the typed output, and returns it.
func (s *Service) ExecuteFunction(ctx context.Context, c Caller, fnName string, req ExecuteFunctionRequest) (*ExecuteFunctionResult, error) {
	ctx = callerCtx(ctx, c)
	ont, err := s.ontology(ctx, req.OntologyVersion)
	if err != nil {
		return nil, err
	}
	ft := ont.FunctionTypes[fnName]
	if ft == nil {
		return nil, apperr.New(http.StatusNotFound, "FUNCTION_TYPE_NOT_FOUND", "function type %q not found", fnName)
	}

	given := req.Parameters
	if given == nil {
		given = map[string]any{}
	}
	for k := range given {
		if _, ok := ft.Parameters[k]; !ok {
			return nil, apperr.BadRequest("UNKNOWN_PARAMETER", "unknown parameter %q for function %s", k, ft.APIName)
		}
	}

	paramsOut := map[string]any{}
	objectsOut := map[string]*objstore.Object{}
	listsOut := map[string][]*objstore.Object{}
	setsOut := map[string]objstore.ObjectSetDef{}
	wireSets := map[string]any{}

	for _, pname := range ft.ParamOrder {
		fp := ft.Parameters[pname]
		raw, present := given[pname]
		if !present || raw == nil {
			if fp.Default != nil {
				raw = fp.Default
				present = true
			}
		}
		if !present || raw == nil {
			if fp.Required {
				return nil, apperr.BadRequest("MISSING_PARAMETER", "missing required parameter %q", pname)
			}
			paramsOut[pname] = nil
			continue
		}

		switch fp.Type.Kind {
		case spec.FKindValue:
			val, verr := validateFunctionValue(ont, pname, fp.Type.Value, fp.Constraints, fp.Fields, raw)
			if verr != nil {
				return nil, verr
			}
			paramsOut[pname] = val

		case spec.FKindObjectRef:
			obj, wireVal, rerr := s.resolveFunctionObjectRef(ctx, c, req.OntologyVersion, ont, pname, fp.Type, raw)
			if rerr != nil {
				return nil, rerr
			}
			objectsOut[pname] = obj
			paramsOut[pname] = wireVal

		case spec.FKindObjectRefList:
			arr, ok := raw.([]any)
			if !ok {
				return nil, apperr.BadRequest("INVALID_PARAMETER", "parameter %q expects an array of object references", pname)
			}
			objs := make([]*objstore.Object, 0, len(arr))
			wires := make([]any, 0, len(arr))
			for i, item := range arr {
				obj, wireVal, rerr := s.resolveFunctionObjectRef(ctx, c, req.OntologyVersion, ont, fmt.Sprintf("%s[%d]", pname, i), fp.Type, item)
				if rerr != nil {
					return nil, rerr
				}
				objs = append(objs, obj)
				wires = append(wires, wireVal)
			}
			listsOut[pname] = objs
			paramsOut[pname] = wires

		case spec.FKindObjectSet:
			def, expanded, serr := s.resolveFunctionObjectSet(ctx, ont, pname, fp.Type, raw)
			if serr != nil {
				return nil, serr
			}
			setsOut[pname] = expanded
			rawExpanded, _ := toGenericMap(expanded)
			wireSets[pname] = rawExpanded
			rawOrig, _ := toGenericMap(def)
			paramsOut[pname] = rawOrig
		}
	}

	scenarioID := ""
	if ov := objstore.ScenarioOverlayFromContext(ctx); ov != nil {
		scenarioID = ov.ScenarioID
	}
	allowedHooks := ft.AllowedWebhooks()

	var rawOut any
	var logicMeta *LogicInvokeOutput
	if ft.IsLLM() {
		if s.Logic == nil {
			return nil, apperr.New(http.StatusServiceUnavailable, "LLM_PROVIDER_NOT_CONFIGURED",
				"AIP Logic executor is not configured for function %q", ft.APIName)
		}
		resolved := map[string]any{}
		for k, obj := range objectsOut {
			if obj != nil {
				resolved[k] = obj.Props
			}
		}
		for k, list := range listsOut {
			arr := make([]any, 0, len(list))
			for _, o := range list {
				if o != nil {
					arr = append(arr, o.Props)
				}
			}
			resolved[k] = arr
		}
		lout, lerr := s.Logic.ExecuteLogic(ctx, c, ont, ft, LogicInvokeInput{
			Ontology:        ont.APIName,
			Function:        ft.APIName,
			Parameters:      paramsOut,
			ResolvedObjects: resolved,
			ProviderMode:    req.ProviderMode,
			Model:           req.Model,
			ScenarioID:      scenarioID,
		})
		if lerr != nil {
			return nil, lerr
		}
		logicMeta = lout
		rawOut = lout.Output
	} else if ft.Expression != "" {
		rawOut, err = evalDeclarativeFunctionCEL(ft, paramsOut, objectsOut, listsOut, c)
		if err != nil {
			return nil, apperr.New(http.StatusUnprocessableEntity, "FUNCTION_EXPRESSION_FAILED", "expression for %s failed: %v", ft.APIName, err)
		}
	} else {
		var rt *action.RemoteRuntime
		if s.RuntimeResolver != nil {
			rt = s.RuntimeResolver(ont.APIName, ft.Function.Runtime)
		}
		if rt == nil && s.Runtimes != nil {
			rt = s.Runtimes[ft.Function.Runtime]
		}
		switch {
		case ft.Function.Runtime == "go":
			fn, ok := s.Functions.Lookup(ft.Function.Ref)
			if !ok {
				return nil, apperr.New(http.StatusNotImplemented, "FUNCTION_NOT_REGISTERED",
					"function %q is not registered", ft.Function.Ref)
			}
			allowSet := map[string]bool{}
			for _, w := range allowedHooks {
				allowSet[w] = true
			}
			in := QueryFuncInput{
				Caller:     c,
				ScenarioID: scenarioID,
				Params:     paramsOut,
				Objects:    objectsOut,
				Lists:      listsOut,
				ObjectSets: setsOut,
				Service:    s,
				CallHook: func(hctx context.Context, name string, call FunctionWebhookCall) (*webhook.Response, error) {
					return s.execDeclaredWebhook(hctx, ont, allowSet, name, call)
				},
			}
			rawOut, err = fn(ctx, in)
			if err != nil {
				var ae *apperr.Error
				if errors.As(err, &ae) {
					return nil, ae
				}
				return nil, apperr.New(http.StatusInternalServerError, "FUNCTION_FAILED", "function %s failed", ft.Function.Ref).Wrap(err)
			}

		case rt != nil:
			rawOut, err = rt.CallQuery(ctx, ont, ft.Function.Ref, action.QueryInvokeInput{
				Ontology:   ont.APIName,
				ScenarioID: scenarioID,
				Actor: action.QueryActor{
					ID:         c.ID,
					OrgID:      c.OrgID,
					Kind:       c.Kind,
					OnBehalfOf: c.OnBehalfOf,
					Groups:     c.Groups,
					Roles:      c.Roles,
					Clearance:  c.Clearance,
					Markings:   c.Markings,
				},
				Params:          paramsOut,
				Objects:         objectsOut,
				Lists:           listsOut,
				ObjectSets:      wireSets,
				Reader:          &queryCallbackReader{svc: s, caller: c, version: req.OntologyVersion},
				AllowedWebhooks: allowedHooks,
			})
			if err != nil {
				return nil, err
			}

		default:
			return nil, apperr.New(http.StatusNotImplemented, "FUNCTION_RUNTIME_UNAVAILABLE",
				"function runtime %q is not configured for ontology %q", ft.Function.Runtime, ont.APIName)
		}
	}

	checkedOut, err := s.validateFunctionOutput(ctx, c, req.OntologyVersion, ont, ft.APIName, ft.Output, rawOut)
	if err != nil {
		return nil, err
	}
	res := &ExecuteFunctionResult{
		Function:        ft.APIName,
		Output:          checkedOut,
		OntologyVersion: ont.Version,
	}
	if logicMeta != nil {
		res.ProviderMode = logicMeta.ProviderMode
		res.Provider = logicMeta.Provider
		res.Model = logicMeta.Model
	}
	return res, nil
}

// evalDeclarativeFunctionCEL evaluates a read-only FunctionType declared with `expression: <CEL>`
// without requiring any external function runtime process.
func evalDeclarativeFunctionCEL(ft *spec.FunctionType, params map[string]any, objects map[string]*objstore.Object, lists map[string][]*objstore.Object, c Caller) (any, error) {
	opts := []cel.EnvOption{
		cel.Variable("caller", cel.MapType(cel.StringType, cel.DynType)),
	}
	vars := map[string]any{
		"caller": map[string]any{
			"id":       c.ID,
			"orgId":    c.OrgID,
			"kind":     c.Kind,
			"groups":   c.Groups,
			"roles":    c.Roles,
			"markings": c.Markings,
		},
	}
	for _, pname := range ft.ParamOrder {
		opts = append(opts, cel.Variable(pname, cel.DynType))
		if obj, ok := objects[pname]; ok && obj != nil {
			vars[pname] = obj.Props
		} else if list, ok := lists[pname]; ok {
			arr := make([]any, 0, len(list))
			for _, o := range list {
				if o != nil {
					arr = append(arr, o.Props)
				}
			}
			vars[pname] = arr
		} else {
			vars[pname] = params[pname]
		}
	}
	env, err := cel.NewEnv(opts...)
	if err != nil {
		return nil, err
	}
	ast, iss := env.Compile(ft.Expression)
	if iss != nil && iss.Err() != nil {
		return nil, iss.Err()
	}
	prg, err := env.Program(ast)
	if err != nil {
		return nil, err
	}
	val, _, err := prg.Eval(vars)
	if err != nil {
		return nil, err
	}
	return val.Value(), nil
}

func (s *Service) execDeclaredWebhook(ctx context.Context, ont *spec.CompiledOntology, allow map[string]bool, name string, call FunctionWebhookCall) (*webhook.Response, error) {
	if !allow[name] {
		return nil, apperr.New(http.StatusForbidden, "WEBHOOK_NOT_DECLARED",
			"webhook %q is not declared in this function's webhooks allowlist", name)
	}
	wh := ont.Webhooks[name]
	if wh == nil {
		return nil, apperr.New(http.StatusNotFound, "WEBHOOK_NOT_FOUND", "webhook %q not found", name)
	}
	if s.Webhooks == nil {
		return nil, apperr.New(http.StatusNotImplemented, "WEBHOOK_UNAVAILABLE", "webhook executor is not configured")
	}
	u, err := url.Parse(wh.URL)
	if err != nil || u.Scheme == "" || u.Host == "" {
		return nil, apperr.BadRequest("INVALID_WEBHOOK_URL", "invalid webhook URL")
	}
	if sfx := strings.TrimSpace(call.PathSuffix); sfx != "" {
		if strings.Contains(sfx, "..") || strings.HasPrefix(sfx, "//") || strings.Contains(sfx, "://") {
			return nil, apperr.BadRequest("INVALID_WEBHOOK_PATH", "invalid pathSuffix %q", sfx)
		}
		u.Path = strings.TrimRight(u.Path, "/") + "/" + strings.TrimLeft(sfx, "/")
	}
	if len(call.Query) > 0 {
		q := u.Query()
		for k, v := range call.Query {
			q.Set(k, v)
		}
		u.RawQuery = q.Encode()
	}
	body := call.Body
	if body == nil {
		body = wh.Body
	}
	headers := map[string]string{}
	for k, v := range call.Headers {
		if strings.EqualFold(k, "authorization") || strings.EqualFold(k, "host") {
			continue
		}
		headers[k] = v
	}
	return s.Webhooks.Do(ctx, webhook.Request{
		Name: wh.Name, Method: wh.Method, URL: u.String(), Headers: headers,
		Body: body, TimeoutMs: wh.TimeoutMs, Retry: wh.Retry, Auth: wh.Auth,
	}, "")
}

type queryCallbackReader struct {
	svc     *Service
	caller  Caller
	version *int64
}

func (r *queryCallbackReader) Get(ctx context.Context, ref objstore.ObjectRef) (*objstore.Object, error) {
	view, _, err := r.svc.Get(ctx, r.caller, r.version, ref.Type, ref.PK)
	if err != nil {
		return nil, err
	}
	return &objstore.Object{
		Ref:     objstore.ObjectRef{Type: view.Type, PK: view.PK},
		RID:     view.RID,
		Version: view.Version,
		Props:   view.Properties,
	}, nil
}

func (r *queryCallbackReader) Find(ctx context.Context, typ string, f objstore.Filter, limit int) ([]*objstore.Object, error) {
	var conds []objstore.Where
	for k, v := range f.Eq {
		conds = append(conds, objstore.Where{Eq: &objstore.Cmp{Field: k, Value: v}})
	}
	for k, vs := range f.In {
		conds = append(conds, objstore.Where{In: &objstore.InCmp{Field: k, Values: vs}})
	}
	var w *objstore.Where
	if len(conds) == 1 {
		w = &conds[0]
	} else if len(conds) > 1 {
		w = &objstore.Where{And: conds}
	}
	if limit <= 0 || limit > MaxPageSize {
		limit = MaxPageSize
	}
	page, err := r.svc.Search(ctx, r.caller, typ, SearchRequest{
		Where:           w,
		PageSize:        limit,
		OntologyVersion: r.version,
	})
	if err != nil {
		return nil, err
	}
	out := make([]*objstore.Object, 0, len(page.Data))
	for _, v := range page.Data {
		out = append(out, &objstore.Object{
			Ref:     objstore.ObjectRef{Type: v.Type, PK: v.PK},
			RID:     v.RID,
			Version: v.Version,
			Props:   v.Properties,
		})
	}
	return out, nil
}

func (s *Service) resolveFunctionObjectRef(ctx context.Context, c Caller, version *int64, ont *spec.CompiledOntology,
	label string, dt spec.FunctionDataType, raw any) (*objstore.Object, any, error) {

	var typ, pk string
	switch x := raw.(type) {
	case string:
		if dt.Interface != "" {
			return nil, nil, apperr.BadRequest("INVALID_PARAMETER",
				"parameter %q targets interface @%s and requires {\"type\": ..., \"pk\": ...}", label, dt.Interface)
		}
		typ, pk = dt.ObjectType, x
	case map[string]any:
		t, _ := x["type"].(string)
		p := pkFromAny(x["pk"])
		if t == "" && dt.ObjectType != "" {
			t = dt.ObjectType
		}
		typ, pk = t, p
	default:
		if dt.ObjectType != "" {
			typ, pk = dt.ObjectType, pkFromAny(raw)
		}
	}
	if typ == "" || pk == "" {
		return nil, nil, apperr.BadRequest("INVALID_PARAMETER", "parameter %q requires a non-empty object reference", label)
	}
	if dt.ObjectType != "" && typ != dt.ObjectType {
		return nil, nil, apperr.BadRequest("INVALID_PARAMETER", "parameter %q expects object type %s, got %s", label, dt.ObjectType, typ)
	}
	if dt.Interface != "" {
		ot := ont.ObjectTypes[typ]
		if ot == nil || !ot.ImplementsInterface(dt.Interface) {
			return nil, nil, apperr.BadRequest("INVALID_PARAMETER", "parameter %q: %s does not implement interface @%s", label, typ, dt.Interface)
		}
	}

	view, _, err := s.Get(ctx, c, version, typ, pk)
	if err != nil {
		var ae *apperr.Error
		if errors.As(err, &ae) && ae.HTTPStatus == http.StatusNotFound {
			return nil, nil, apperr.BadRequest("OBJECT_NOT_FOUND", "object %s/%s not found", typ, pk)
		}
		return nil, nil, err
	}
	obj := &objstore.Object{
		Ref:     objstore.ObjectRef{Type: view.Type, PK: view.PK},
		RID:     view.RID,
		Version: view.Version,
		Props:   view.Properties,
	}
	if dt.Interface != "" {
		return obj, map[string]any{"type": view.Type, "pk": view.PK}, nil
	}
	return obj, view.PK, nil
}

func pkFromAny(v any) string {
	switch x := v.(type) {
	case nil:
		return ""
	case string:
		return x
	case json.Number:
		return x.String()
	case int, int64, int32, float64:
		return fmt.Sprint(x)
	}
	return ""
}

func (s *Service) resolveFunctionObjectSet(ctx context.Context, ont *spec.CompiledOntology,
	label string, dt spec.FunctionDataType, raw any) (objstore.ObjectSetDef, objstore.ObjectSetDef, error) {

	b, err := json.Marshal(raw)
	if err != nil {
		return objstore.ObjectSetDef{}, objstore.ObjectSetDef{}, apperr.BadRequest("INVALID_PARAMETER", "parameter %q: %v", label, err)
	}
	var def objstore.ObjectSetDef
	dec := json.NewDecoder(strings.NewReader(string(b)))
	dec.UseNumber()
	dec.DisallowUnknownFields()
	if err := dec.Decode(&def); err != nil {
		return objstore.ObjectSetDef{}, objstore.ObjectSetDef{}, apperr.BadRequest("INVALID_PARAMETER", "parameter %q is not a valid ObjectSet: %v", label, err)
	}
	expanded, err := s.expandObjectSet(ctx, ont.APIName, &def, 0, map[string]bool{})
	if err != nil {
		return objstore.ObjectSetDef{}, objstore.ObjectSetDef{}, err
	}
	plan, err := objstore.InspectObjectSet(ont, expanded, nil)
	if err != nil {
		return objstore.ObjectSetDef{}, objstore.ObjectSetDef{}, apperr.BadRequest("INVALID_PARAMETER", "parameter %q: %v", label, err)
	}
	if dt.ObjectType != "" && (plan.Target.Kind != objstore.SetTargetObject || plan.Target.Name != dt.ObjectType) {
		return objstore.ObjectSetDef{}, objstore.ObjectSetDef{}, apperr.BadRequest("INVALID_PARAMETER",
			"parameter %q expects objectSet<%s>, got %s(%s)", label, dt.ObjectType, plan.Target.Kind, plan.Target.Name)
	}
	if dt.Interface != "" && (plan.Target.Kind != objstore.SetTargetInterface || plan.Target.Name != dt.Interface) {
		return objstore.ObjectSetDef{}, objstore.ObjectSetDef{}, apperr.BadRequest("INVALID_PARAMETER",
			"parameter %q expects objectSet<@%s>, got %s(%s)", label, dt.Interface, plan.Target.Kind, plan.Target.Name)
	}
	return def, *expanded, nil
}

func validateFunctionValue(ont *spec.CompiledOntology, label string, tr spec.TypeRef, c spec.Constraints, fields map[string]*spec.StructField, raw any) (any, error) {
	bad := func(format string, args ...any) error {
		return apperr.BadRequest("INVALID_PARAMETER", "parameter %q: "+format, append([]any{label}, args...)...)
	}
	val, err := coerceFunctionValue(ont, tr, fields, raw)
	if err != nil {
		return nil, bad("%v", err)
	}
	if err := checkFunctionConstraints(tr.Base, c, val); err != nil {
		return nil, bad("%v", err)
	}
	return val, nil
}

func (s *Service) validateFunctionOutput(ctx context.Context, c Caller, version *int64, ont *spec.CompiledOntology,
	fnName string, outSpec spec.FunctionOutput, raw any) (any, error) {

	fail := func(format string, args ...any) error {
		return apperr.New(http.StatusBadGateway, "FUNCTION_INVALID_OUTPUT",
			"function %s returned invalid output: "+format, append([]any{fnName}, args...)...)
	}
	if raw == nil {
		return nil, fail("output is null")
	}
	switch outSpec.Type.Kind {
	case spec.FKindValue:
		v, err := coerceFunctionValue(ont, outSpec.Type.Value, outSpec.Fields, raw)
		if err != nil {
			return nil, fail("%v", err)
		}
		return v, nil

	case spec.FKindObjectRef:
		_, wireVal, err := s.resolveFunctionObjectRef(ctx, c, version, ont, "output", outSpec.Type, raw)
		if err != nil {
			return nil, fail("%v", err)
		}
		return wireVal, nil

	case spec.FKindObjectRefList:
		arr, ok := raw.([]any)
		if !ok {
			return nil, fail("expected array of object references, got %T", raw)
		}
		wires := make([]any, 0, len(arr))
		for i, item := range arr {
			_, wireVal, err := s.resolveFunctionObjectRef(ctx, c, version, ont, fmt.Sprintf("output[%d]", i), outSpec.Type, item)
			if err != nil {
				return nil, fail("%v", err)
			}
			wires = append(wires, wireVal)
		}
		return wires, nil
	}
	return raw, nil
}

func coerceFunctionValue(ont *spec.CompiledOntology, tr spec.TypeRef, fields map[string]*spec.StructField, v any) (any, error) {
	switch tr.Base {
	case spec.TString, spec.TAttachment:
		s, ok := v.(string)
		if !ok {
			return nil, fmt.Errorf("expects string, got %T", v)
		}
		return s, nil
	case spec.TUUID:
		s, ok := v.(string)
		if !ok {
			return nil, fmt.Errorf("expects UUID string, got %T", v)
		}
		u, err := uuid.Parse(s)
		if err != nil {
			return nil, fmt.Errorf("invalid UUID %q", s)
		}
		return u.String(), nil
	case spec.TBoolean:
		b, ok := v.(bool)
		if !ok {
			return nil, fmt.Errorf("expects boolean, got %T", v)
		}
		return b, nil
	case spec.TInteger:
		n, ok := toInt64Val(v)
		if !ok || n < math.MinInt32 || n > math.MaxInt32 {
			return nil, fmt.Errorf("expects 32-bit integer, got %v", v)
		}
		return n, nil
	case spec.TLong:
		n, ok := toInt64Val(v)
		if !ok {
			return nil, fmt.Errorf("expects 64-bit integer, got %v", v)
		}
		return n, nil
	case spec.TDouble:
		f, ok := toFloat64Val(v)
		if !ok || math.IsNaN(f) || math.IsInf(f, 0) {
			return nil, fmt.Errorf("expects finite number, got %v", v)
		}
		return f, nil
	case spec.TDecimal:
		switch x := v.(type) {
		case string:
			if _, ok := new(big.Rat).SetString(x); !ok {
				return nil, fmt.Errorf("invalid decimal %q", x)
			}
			return x, nil
		case json.Number:
			if _, ok := new(big.Rat).SetString(x.String()); !ok {
				return nil, fmt.Errorf("invalid decimal %q", x.String())
			}
			return x.String(), nil
		case float64, int, int64:
			return fmt.Sprint(x), nil
		}
		return nil, fmt.Errorf("expects decimal, got %T", v)
	case spec.TDate:
		s, ok := v.(string)
		if !ok {
			return nil, fmt.Errorf("expects YYYY-MM-DD date string, got %T", v)
		}
		if _, err := time.Parse(time.DateOnly, s); err != nil {
			return nil, fmt.Errorf("invalid date %q", s)
		}
		return s, nil
	case spec.TTimestamp:
		s, ok := v.(string)
		if !ok {
			return nil, fmt.Errorf("expects RFC3339 timestamp string, got %T", v)
		}
		if _, err := time.Parse(time.RFC3339Nano, s); err != nil {
			return nil, fmt.Errorf("invalid timestamp %q", s)
		}
		return s, nil
	case spec.TGeoPoint:
		gp, err := objstore.ParseGeoPointValue(v)
		if err != nil {
			return nil, err
		}
		return map[string]any{"lat": gp.Lat, "lon": gp.Lon}, nil
	case spec.TStruct:
		m, ok := v.(map[string]any)
		if !ok {
			return nil, fmt.Errorf("expects JSON object for struct, got %T", v)
		}
		if len(fields) > 0 {
			return objstore.ValidateStructValue(ont, fields, m)
		}
		return m, nil
	case spec.TArray:
		arr, ok := v.([]any)
		if !ok {
			return nil, fmt.Errorf("expects array, got %T", v)
		}
		elem := spec.TypeRef{Base: spec.TString}
		if tr.Elem != nil {
			elem = *tr.Elem
		}
		out := make([]any, len(arr))
		for i, item := range arr {
			if item == nil {
				return nil, fmt.Errorf("array element [%d] must not be null", i)
			}
			cv, err := coerceFunctionValue(ont, elem, nil, item)
			if err != nil {
				return nil, fmt.Errorf("[%d]: %w", i, err)
			}
			out[i] = cv
		}
		return out, nil
	}
	return v, nil
}

func checkFunctionConstraints(base spec.BaseType, c spec.Constraints, v any) error {
	switch base {
	case spec.TString, spec.TAttachment:
		s, _ := v.(string)
		if c.MaxLen != nil && utf8.RuneCountInString(s) > *c.MaxLen {
			return fmt.Errorf("length exceeds maxLength %d", *c.MaxLen)
		}
		if c.Regex != nil {
			if ok, err := regexp.MatchString(*c.Regex, s); err != nil || !ok {
				return fmt.Errorf("does not match pattern %s", *c.Regex)
			}
		}
		if len(c.Enum) > 0 {
			found := false
			for _, e := range c.Enum {
				if s == e {
					found = true
					break
				}
			}
			if !found {
				return fmt.Errorf("value %q is not in enum %v", s, c.Enum)
			}
		}
	case spec.TInteger, spec.TLong, spec.TDouble:
		f, ok := toFloat64Val(v)
		if ok {
			if c.Min != nil && f < *c.Min {
				return fmt.Errorf("value %v is below min %v", f, *c.Min)
			}
			if c.Max != nil && f > *c.Max {
				return fmt.Errorf("value %v exceeds max %v", f, *c.Max)
			}
		}
	}
	return nil
}

func toInt64Val(v any) (int64, bool) {
	switch x := v.(type) {
	case int:
		return int64(x), true
	case int32:
		return int64(x), true
	case int64:
		return x, true
	case float64:
		if x == math.Trunc(x) && math.Abs(x) < 1<<53 {
			return int64(x), true
		}
	case json.Number:
		n, err := x.Int64()
		return n, err == nil
	}
	return 0, false
}

func toFloat64Val(v any) (float64, bool) {
	switch x := v.(type) {
	case float64:
		return x, true
	case float32:
		return float64(x), true
	case json.Number:
		f, err := strconv.ParseFloat(x.String(), 64)
		return f, err == nil
	}
	if n, ok := toInt64Val(v); ok {
		return float64(n), true
	}
	return 0, false
}

func toGenericMap(v any) (map[string]any, error) {
	b, err := json.Marshal(v)
	if err != nil {
		return nil, err
	}
	var out map[string]any
	if err := json.Unmarshal(b, &out); err != nil {
		return nil, err
	}
	return out, nil
}
