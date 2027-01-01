package query

import (
	"context"
	"net/http"
	"slices"

	"github.com/acme/ontology/internal/action"
	"github.com/acme/ontology/internal/objstore"
	"github.com/acme/ontology/internal/platform/apperr"
	"github.com/acme/ontology/internal/tenant"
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
			ID:                 actor.ID,
			OrgID:              actor.OrgID,
			Kind:               actor.Kind,
			OnBehalfOf:         actor.OnBehalfOf,
			Groups:             actor.Groups,
			Roles:              actor.Roles,
			Clearance:          actor.Clearance,
			Markings:           actor.Markings,
			Purpose:            actor.Purpose,
			AuthorizedPurposes: actor.AuthorizedPurposes,
			PurposeOntologies:  actor.PurposeOntologies,
			RequestedPurpose:   actor.RequestedPurpose,
			EmergencySessionID: actor.EmergencySessionID,
			Email:              actor.Email,
			Department:         actor.Department,
			Attributes:         actor.Attributes,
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
	reportedName := ft.APIName
	if ft.IsFederated() {
		if err := s.checkOntologyCompass(ctx, c, ont); err != nil {
			return nil, err
		}
		if err := s.checkTargetBranchAccess(ctx, c, ft.SourceOntology); err != nil {
			return nil, err
		}
		pctx := s.crossOntologyTargetCtx(ctx, ft.SourceOntology)
		pOnt, perr := s.ontology(pctx, nil)
		if perr != nil {
			return nil, perr
		}
		if err := s.checkOntologyCompass(pctx, c, pOnt); err != nil {
			return nil, err
		}
		if pOnt.Exports == nil || !slices.Contains(pOnt.Exports.FunctionTypes, ft.RemoteAPIName) {
			return nil, apperr.New(http.StatusForbidden, "FEDERATED_EXPORT_REVOKED",
				"functionType %q is no longer exported by provider ontology %q", ft.RemoteAPIName, pOnt.APIName).
				WithDetails(map[string]any{
					"consumerOntology":   ont.APIName,
					"providerOntology":   pOnt.APIName,
					"functionType":       fnName,
					"remoteFunctionType": ft.RemoteAPIName,
				})
		}
		remoteFT := pOnt.FunctionTypes[ft.RemoteAPIName]
		if remoteFT == nil || remoteFT.IsFederated() {
			return nil, apperr.New(http.StatusForbidden, "FEDERATED_EXPORT_REVOKED",
				"exported functionType %q no longer exists on provider ontology %q", ft.RemoteAPIName, pOnt.APIName)
		}
		ctx = pctx
		ont = pOnt
		ft = remoteFT
		req.OntologyVersion = nil
	}

	objects := &callerFunctionObjects{queryCallbackReader: queryCallbackReader{svc: s, caller: c, version: req.OntologyVersion}, ontology: ont.APIName}
	in, err := action.ResolveFunctionInputs(ctx, ont, ft, req.Parameters, objects)
	if err != nil {
		return nil, err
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
		for k, obj := range in.Objects {
			if obj != nil {
				resolved[k] = obj.Props
			}
		}
		for k, list := range in.Lists {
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
			Parameters:      in.Params,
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
		rawOut, err = action.EvalFunctionExpression(ft, in, c.queryActor())
		if err != nil {
			return nil, err
		}
	} else {
		var rt *action.RemoteRuntime
		if s.RuntimeSelector != nil {
			rt = s.RuntimeSelector(ctx, action.RuntimeRouteContext{
				Ontology:         ont.APIName,
				RuntimeName:      ft.Function.Runtime,
				Branch:           tenant.BranchFrom(ctx),
				ActorID:          c.ID,
				Groups:           c.Groups,
				RequestedVersion: tenant.FunctionVersionFrom(ctx),
			})
		}
		if rt == nil && s.RuntimeResolver != nil {
			rt = s.RuntimeResolver(ont.APIName, ft.Function.Runtime)
		}
		if rt == nil && s.Runtimes != nil {
			rt = s.Runtimes[ft.Function.Runtime]
		}
		if rt == nil {
			return nil, apperr.New(http.StatusNotImplemented, "FUNCTION_RUNTIME_UNAVAILABLE",
				"function runtime %q is not configured for ontology %q", ft.Function.Runtime, ont.APIName)
		}
		rawOut, err = rt.CallQuery(ctx, ont, ft.Function.Ref, action.QueryInvokeInput{
			Ontology:        ont.APIName,
			ScenarioID:      scenarioID,
			Actor:           c.queryActor(),
			Params:          in.Params,
			Objects:         in.Objects,
			Lists:           in.Lists,
			ObjectSets:      in.ObjectSets,
			Reader:          objects,
			AllowedWebhooks: allowedHooks,
		})
		if err != nil {
			return nil, err
		}
	}

	checkedOut, err := action.CheckFunctionOutput(ctx, ont, ft, rawOut, objects)
	if err != nil {
		return nil, err
	}
	res := &ExecuteFunctionResult{
		Function:        reportedName,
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

func (c Caller) queryActor() action.QueryActor {
	return action.QueryActor{
		ID:                 c.ID,
		OrgID:              c.OrgID,
		Kind:               c.Kind,
		OnBehalfOf:         c.OnBehalfOf,
		Groups:             c.Groups,
		Roles:              c.Roles,
		Clearance:          c.Clearance,
		Markings:           c.Markings,
		Purpose:            c.Purpose,
		AuthorizedPurposes: c.AuthorizedPurposes,
		PurposeOntologies:  c.PurposeOntologies,
		RequestedPurpose:   c.RequestedPurpose,
		EmergencySessionID: c.EmergencySessionID,
		Email:              c.Email,
		Department:         c.Department,
		Attributes:         c.Attributes,
	}
}

// callerFunctionObjects reads what the parameters and the output of a function name as the caller.
type callerFunctionObjects struct {
	queryCallbackReader
	ontology string
}

func (o *callerFunctionObjects) ExpandObjectSet(ctx context.Context, def *objstore.ObjectSetDef) (*objstore.ObjectSetDef, error) {
	return o.svc.expandObjectSet(ctx, o.ontology, o.caller, def, 0, map[string]bool{})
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

func (r *queryCallbackReader) Find(ctx context.Context, typ string, f objstore.Filter, limit int) ([]*objstore.Object, bool, error) {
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
	req := SearchRequest{Where: w, OntologyVersion: r.version}
	out := []*objstore.Object{}
	for {
		req.PageSize = min(limit+1-len(out), MaxPageSize)
		page, err := r.svc.Search(ctx, r.caller, typ, req)
		if err != nil {
			return nil, false, err
		}
		for _, v := range page.Data {
			if len(out) == limit {
				return out, true, nil
			}
			out = append(out, &objstore.Object{
				Ref:     objstore.ObjectRef{Type: v.Type, PK: v.PK},
				RID:     v.RID,
				Version: v.Version,
				Props:   v.Properties,
			})
		}
		if page.NextPageToken == "" {
			return out, false, nil
		}
		if len(out) == limit && page.ScanLimited {
			return out, true, nil
		}
		req.PageToken = page.NextPageToken
	}
}

func (r *queryCallbackReader) SearchCallback(ctx context.Context, req action.CallbackSearchRequest) (*action.CallbackSearchResponse, error) {
	page, err := r.svc.Search(ctx, r.caller, req.Type, SearchRequest{
		Where:           req.Where,
		OrderBy:         req.OrderBy,
		PageSize:        req.PageSize,
		PageToken:       req.PageToken,
		OntologyVersion: r.version,
	})
	if err != nil {
		return nil, err
	}
	return pageToCallbackResponse(page), nil
}

func (r *queryCallbackReader) SearchAroundCallback(ctx context.Context, req action.CallbackSearchAroundRequest) (*action.CallbackSearchResponse, error) {
	ont, err := r.svc.ontology(ctx, r.version)
	if err != nil {
		return nil, err
	}
	setDef, _, err := action.BuildSearchAroundObjectSet(ont, req)
	if err != nil {
		return nil, err
	}
	page, err := r.svc.ObjectSetSearch(ctx, r.caller, ObjectSetSearchRequest{
		ObjectSet:       *setDef,
		OrderBy:         req.OrderBy,
		PageSize:        req.PageSize,
		PageToken:       req.PageToken,
		OntologyVersion: r.version,
	})
	if err != nil {
		return nil, err
	}
	return pageToCallbackResponse(page), nil
}

func (r *queryCallbackReader) AggregateCallback(ctx context.Context, req action.CallbackAggregateRequest) (*action.CallbackAggregateResponse, error) {
	var res *AggregateResult
	var err error
	if req.ObjectSet != nil {
		os := *req.ObjectSet
		if req.Where != nil {
			os = objstore.ObjectSetDef{Filter: &objstore.FilterObjectSet{From: os, Where: req.Where}}
		}
		res, err = r.svc.ObjectSetAggregate(ctx, r.caller, ObjectSetAggregateRequest{
			ObjectSet:       os,
			GroupBy:         req.GroupBy,
			Metrics:         req.Metrics,
			Limit:           req.Limit,
			OntologyVersion: r.version,
		})
	} else {
		res, err = r.svc.Aggregate(ctx, r.caller, req.Type, AggregateRequest{
			Where:           req.Where,
			GroupBy:         req.GroupBy,
			Metrics:         req.Metrics,
			Limit:           req.Limit,
			OntologyVersion: r.version,
		})
	}
	if err != nil {
		return nil, err
	}
	groups := res.Groups
	if groups == nil {
		groups = []objstore.AggRow{}
	}
	return &action.CallbackAggregateResponse{Groups: groups, Truncated: res.Truncated}, nil
}

func pageToCallbackResponse(page *Page) *action.CallbackSearchResponse {
	out := make([]*action.WireObject, 0, len(page.Data))
	for _, v := range page.Data {
		out = append(out, &action.WireObject{
			Type:     v.Type,
			PK:       v.PK,
			Version:  v.Version,
			Markings: v.Markings,
			Props:    v.Properties,
		})
	}
	return &action.CallbackSearchResponse{Data: out, NextPageToken: page.NextPageToken}
}
