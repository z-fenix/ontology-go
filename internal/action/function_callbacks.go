package action

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"math"
	"math/big"
	"net/http"
	"net/http/httptest"
	"net/url"
	"slices"
	"sort"
	"strconv"
	"strings"

	"github.com/go-chi/chi/v5"

	"github.com/acme/ontology/internal/audit"
	"github.com/acme/ontology/internal/auth"
	"github.com/acme/ontology/internal/authz"
	"github.com/acme/ontology/internal/objstore"
	"github.com/acme/ontology/internal/platform/apperr"
	"github.com/acme/ontology/internal/platform/httpx"
	"github.com/acme/ontology/internal/platform/obs"
	"github.com/acme/ontology/internal/spec"
	"github.com/acme/ontology/internal/tenant"
)

// CallbackSearchRequest is the wire body of POST /{token}/search and POST /{token}/system/search.
type CallbackSearchRequest struct {
	Type      string             `json:"type"`
	Where     *objstore.Where    `json:"where,omitempty"`
	OrderBy   []objstore.OrderBy `json:"orderBy,omitempty"`
	PageSize  int                `json:"pageSize,omitempty"`
	PageToken string             `json:"pageToken,omitempty"`
}

// CallbackSearchResponse is the wire response of /search and /search-around callbacks.
type CallbackSearchResponse struct {
	Data          []*WireObject `json:"data"`
	NextPageToken string        `json:"nextPageToken,omitempty"`
}

// WireObject is the exported wire representation of an ontology object exchanged with function runtimes.
type WireObject = wireObject

// CallbackSearchAroundHop represents one traversal hop in POST /{token}/search-around.
type CallbackSearchAroundHop struct {
	Link      string          `json:"link"`
	EdgeWhere *objstore.Where `json:"edgeWhere,omitempty"`
	Where     *objstore.Where `json:"where,omitempty"`
}

// CallbackSearchAroundRequest is the wire body of POST /{token}/search-around and POST /{token}/system/search-around.
// Callers may specify a single hop via Link (+ optional EdgeWhere) or 1..3 hops via Hops.
type CallbackSearchAroundRequest struct {
	Type        string                    `json:"type"`
	PK          string                    `json:"pk,omitempty"`
	Where       *objstore.Where           `json:"where,omitempty"`
	Link        string                    `json:"link,omitempty"`
	EdgeWhere   *objstore.Where           `json:"edgeWhere,omitempty"`
	Hops        []CallbackSearchAroundHop `json:"hops,omitempty"`
	TargetWhere *objstore.Where           `json:"targetWhere,omitempty"`
	OrderBy     []objstore.OrderBy        `json:"orderBy,omitempty"`
	PageSize    int                       `json:"pageSize,omitempty"`
	PageToken   string                    `json:"pageToken,omitempty"`
}

// CallbackAggregateRequest is the wire body of POST /{token}/aggregate and POST /{token}/system/aggregate.
type CallbackAggregateRequest struct {
	Type      string                 `json:"type,omitempty"`
	ObjectSet *objstore.ObjectSetDef `json:"objectSet,omitempty"`
	Where     *objstore.Where        `json:"where,omitempty"`
	GroupBy   []string               `json:"groupBy,omitempty"`
	Metrics   []objstore.Metric      `json:"metrics,omitempty"`
	Limit     int                    `json:"limit,omitempty"`
}

// CallbackAggregateResponse is the wire response of /aggregate callbacks.
type CallbackAggregateResponse struct {
	Groups    []objstore.AggRow `json:"groups"`
	Truncated bool              `json:"truncated,omitempty"`
}

// ExtendedReader adds full Where search, 1..3 hop graph traversal with edgeWhere, and server-side
// aggregate callbacks to Reader. Implementations enforce caller OpenFGA, RestrictedView, Markings,
// PBAC purpose, and cell-level masking.
type ExtendedReader interface {
	Reader
	SearchCallback(ctx context.Context, req CallbackSearchRequest) (*CallbackSearchResponse, error)
	SearchAroundCallback(ctx context.Context, req CallbackSearchAroundRequest) (*CallbackSearchResponse, error)
	AggregateCallback(ctx context.Context, req CallbackAggregateRequest) (*CallbackAggregateResponse, error)
}

// ExtendedSystemReader adds /system/search, /system/search-around, and /system/aggregate on top of SystemReader.
type ExtendedSystemReader interface {
	SystemReader
	SearchCallback(ctx context.Context, req CallbackSearchRequest) (*CallbackSearchResponse, error)
	SearchAroundCallback(ctx context.Context, req CallbackSearchAroundRequest) (*CallbackSearchResponse, error)
	AggregateCallback(ctx context.Context, req CallbackAggregateRequest) (*CallbackAggregateResponse, error)
}

// NormalizedSearchAroundHops normalizes single-hop shorthand (Link + EdgeWhere) or multi-hop Hops,
// validating 1..MaxLinkDepth (3) hops.
func NormalizedSearchAroundHops(req CallbackSearchAroundRequest) ([]CallbackSearchAroundHop, error) {
	hops := req.Hops
	if len(hops) == 0 && strings.TrimSpace(req.Link) != "" {
		hops = []CallbackSearchAroundHop{{Link: strings.TrimSpace(req.Link), EdgeWhere: req.EdgeWhere}}
	} else if len(hops) > 0 && strings.TrimSpace(req.Link) != "" {
		return nil, apperr.BadRequest("INVALID_BODY", "specify either link or hops, not both")
	}
	if len(hops) == 0 {
		return nil, apperr.BadRequest("INVALID_BODY", "search-around requires link or at least one hop")
	}
	// Count dotted segments too so max link depth 3 cannot be bypassed via "a.b".
	totalDepth := 0
	for i := range hops {
		link := strings.TrimSpace(hops[i].Link)
		if link == "" {
			return nil, apperr.BadRequest("INVALID_BODY", "hops[%d].link is required", i)
		}
		hops[i].Link = link
		totalDepth += strings.Count(link, ".") + 1
	}
	if totalDepth > objstore.MaxLinkDepth {
		return nil, apperr.BadRequest("MAX_LINK_DEPTH_EXCEEDED",
			"search-around supports at most %d hops, got %d", objstore.MaxLinkDepth, totalDepth)
	}
	return hops, nil
}

// BuildSearchAroundObjectSet compiles CallbackSearchAroundRequest into a canonical objstore.ObjectSetDef
// (Base + 1..3 SearchAround hops with edgeWhere + optional per-hop & final TargetWhere filters).
func BuildSearchAroundObjectSet(ont *spec.CompiledOntology, req CallbackSearchAroundRequest) (*objstore.ObjectSetDef, *objstore.ObjectSetPlan, error) {
	if ont == nil {
		return nil, nil, apperr.BadRequest("INVALID_BODY", "ontology is required")
	}
	typ := strings.TrimSpace(req.Type)
	if typ == "" {
		return nil, nil, apperr.BadRequest("INVALID_BODY", "type is required")
	}
	ot := ont.ObjectTypes[typ]
	if ot == nil {
		return nil, nil, apperr.BadRequest("UNKNOWN_OBJECT_TYPE", "unknown object type %q", typ)
	}
	hops, err := NormalizedSearchAroundHops(req)
	if err != nil {
		return nil, nil, err
	}
	cur := objstore.ObjectSetDef{Base: &objstore.BaseObjectSet{ObjectType: typ}}
	var baseWhere *objstore.Where
	if strings.TrimSpace(req.PK) != "" {
		pkVal, perr := objstore.PKValue(ot.Properties[ot.PrimaryKey], strings.TrimSpace(req.PK))
		if perr != nil {
			return nil, nil, apperr.BadRequest("INVALID_FILTER", "invalid pk %q: %v", req.PK, perr)
		}
		pkCond := objstore.Where{Eq: &objstore.Cmp{Field: ot.PrimaryKey, Value: pkVal}}
		if req.Where != nil {
			baseWhere = &objstore.Where{And: []objstore.Where{pkCond, *req.Where}}
		} else {
			baseWhere = &pkCond
		}
	} else {
		baseWhere = req.Where
	}
	if baseWhere != nil {
		cur = objstore.ObjectSetDef{Filter: &objstore.FilterObjectSet{From: cur, Where: baseWhere}}
	}
	for _, h := range hops {
		cur = objstore.ObjectSetDef{
			SearchAround: &objstore.SearchAroundObjectSet{
				From:      cur,
				Link:      h.Link,
				EdgeWhere: h.EdgeWhere,
			},
		}
		if h.Where != nil {
			cur = objstore.ObjectSetDef{Filter: &objstore.FilterObjectSet{From: cur, Where: h.Where}}
		}
	}
	if req.TargetWhere != nil {
		cur = objstore.ObjectSetDef{Filter: &objstore.FilterObjectSet{From: cur, Where: req.TargetWhere}}
	}
	extra := make([]string, 0, len(req.OrderBy))
	for _, ob := range req.OrderBy {
		extra = append(extra, ob.Field)
	}
	plan, err := objstore.InspectObjectSet(ont, &cur, extra)
	if err != nil {
		return nil, nil, apperr.BadRequest("INVALID_QUERY", "%v", err)
	}
	return &cur, plan, nil
}

func decodeCallbackJSON(r *http.Request, dst any) error {
	dec := json.NewDecoder(io.LimitReader(r.Body, 2<<20))
	dec.UseNumber()
	dec.DisallowUnknownFields()
	if err := dec.Decode(dst); err != nil {
		return apperr.BadRequest("INVALID_BODY", "invalid request body: %v", err)
	}
	return nil
}

func (c *FunctionCallbacks) applyBoundActorHeaders(inv *invocation, h http.Header) {
	h.Del("Authorization")
	h.Del("X-Actor")
	h.Del("X-Org-Id")
	h.Del("X-Actor-Kind")
	h.Del("X-On-Behalf-Of")
	h.Del("X-Actor-Groups")
	h.Del("X-Actor-Roles")
	h.Del("X-Actor-Clearance")
	h.Del("X-Actor-Markings")
	h.Del(auth.HeaderPurpose)
	h.Del("X-Emergency-Session-Id")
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
	if p := inv.actor.RequestedPurpose; p != "" {
		h.Set(auth.HeaderPurpose, p)
	} else if len(inv.actor.AuthorizedPurposes) > 0 {
		h.Set(auth.HeaderPurpose, strings.Join(inv.actor.AuthorizedPurposes, ","))
	} else if inv.actor.Purpose != "" {
		h.Set(auth.HeaderPurpose, inv.actor.Purpose)
	}
	if inv.actor.EmergencySessionID != "" {
		h.Set("X-Emergency-Session-Id", inv.actor.EmergencySessionID)
	}
	if inv.scenarioID != "" {
		h.Set(ScenarioHeader, inv.scenarioID)
	}
	if b := tenant.BranchFrom(inv.ctx); b != tenant.DefaultBranch {
		h.Set(tenant.BranchHeader, b)
	}
}

func (c *FunctionCallbacks) invokeOSDKJSON(inv *invocation, method, subPath string, payload any) (int, []byte, error) {
	var bodyReader io.Reader
	if payload != nil {
		b, err := json.Marshal(payload)
		if err != nil {
			return 0, nil, err
		}
		bodyReader = bytes.NewReader(b)
	}
	if c.OSDKHandler != nil {
		pctx := inv.ctx
		if c.OSDKPrepare != nil {
			pctx = c.OSDKPrepare(pctx, inv.actor, inv.scenarioID)
		}
		req, err := http.NewRequestWithContext(context.WithValue(pctx, chi.RouteCtxKey, nil), method, subPath, bodyReader)
		if err != nil {
			return 0, nil, err
		}
		if payload != nil {
			req.Header.Set("Content-Type", "application/json")
		}
		req.Header.Set("Accept", "application/json")
		c.applyBoundActorHeaders(inv, req.Header)
		rec := httptest.NewRecorder()
		c.OSDKHandler.ServeHTTP(rec, req)
		return rec.Code, rec.Body.Bytes(), nil
	}
	if c.OSDKBaseURL == "" {
		return 0, nil, apperr.New(http.StatusNotImplemented, "OSDK_PROXY_UNAVAILABLE",
			"internal OSDK query proxy is not configured on this service")
	}
	targetURL := strings.TrimRight(c.OSDKBaseURL, "/") + subPath
	upReq, err := http.NewRequestWithContext(inv.ctx, method, targetURL, bodyReader)
	if err != nil {
		return 0, nil, err
	}
	if payload != nil {
		upReq.Header.Set("Content-Type", "application/json")
	}
	upReq.Header.Set("Accept", "application/json")
	c.applyBoundActorHeaders(inv, upReq.Header)
	client := c.OSDKClient
	if client == nil {
		client = obs.Client(0)
	}
	resp, err := client.Do(upReq)
	if err != nil {
		return 0, nil, apperr.New(http.StatusBadGateway, "OSDK_PROXY_FAILED", "query service unreachable").Wrap(err)
	}
	defer resp.Body.Close()
	raw, err := io.ReadAll(io.LimitReader(resp.Body, MaxFunctionResponse))
	if err != nil {
		return 0, nil, err
	}
	return resp.StatusCode, raw, nil
}

func decodeOSDKError(status int, raw []byte) error {
	var body struct {
		ErrorCode string         `json:"errorCode"`
		Message   string         `json:"message"`
		Details   map[string]any `json:"details,omitempty"`
	}
	_ = json.Unmarshal(raw, &body)
	code := body.ErrorCode
	if code == "" {
		code = "FUNCTION_READ_FAILED"
	}
	msg := body.Message
	if msg == "" {
		msg = fmt.Sprintf("query callback failed with HTTP %d", status)
	}
	ae := apperr.New(status, code, "%s", msg)
	if len(body.Details) > 0 {
		ae = ae.WithDetails(body.Details)
	}
	return ae
}

func decodeOSDKPageToCallback(raw []byte) (*CallbackSearchResponse, error) {
	var page struct {
		Data []struct {
			Type       string         `json:"type"`
			PK         string         `json:"pk"`
			Version    int64          `json:"version"`
			Markings   []string       `json:"markings,omitempty"`
			Properties map[string]any `json:"properties"`
			Props      map[string]any `json:"props"`
		} `json:"data"`
		NextPageToken string `json:"nextPageToken,omitempty"`
	}
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.UseNumber()
	if err := dec.Decode(&page); err != nil {
		return nil, err
	}
	out := make([]*wireObject, 0, len(page.Data))
	for _, d := range page.Data {
		props := d.Properties
		if props == nil {
			props = d.Props
		}
		out = append(out, &wireObject{
			Type:     d.Type,
			PK:       d.PK,
			Version:  d.Version,
			Markings: d.Markings,
			Props:    props,
		})
	}
	return &CallbackSearchResponse{Data: out, NextPageToken: page.NextPageToken}, nil
}

func (c *FunctionCallbacks) preferOSDKForScopedReader(inv *invocation) bool {
	if c.OSDKHandler == nil && c.OSDKBaseURL == "" {
		return false
	}
	_, isScoped := inv.reader.(*scopedReader)
	return isScoped || inv.reader == nil
}

func (c *FunctionCallbacks) readSearch(w http.ResponseWriter, r *http.Request) {
	inv := c.lookup(w, r)
	if inv == nil {
		return
	}
	var req CallbackSearchRequest
	if err := decodeCallbackJSON(r, &req); err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	if strings.TrimSpace(req.Type) == "" {
		httpx.WriteError(w, r, apperr.BadRequest("INVALID_BODY", "type is required"))
		return
	}
	if c.preferOSDKForScopedReader(inv) {
		body := map[string]any{}
		if req.Where != nil {
			body["where"] = req.Where
		}
		if len(req.OrderBy) > 0 {
			body["orderBy"] = req.OrderBy
		}
		if req.PageSize > 0 {
			body["pageSize"] = req.PageSize
		}
		if req.PageToken != "" {
			body["pageToken"] = req.PageToken
		}
		subPath := fmt.Sprintf("/api/v1/ontologies/%s/objects/%s/search", url.PathEscape(inv.ont.APIName), url.PathEscape(req.Type))
		status, raw, err := c.invokeOSDKJSON(inv, http.MethodPost, subPath, body)
		if err != nil {
			httpx.WriteError(w, r, readError(err))
			return
		}
		if status != http.StatusOK {
			httpx.WriteError(w, r, decodeOSDKError(status, raw))
			return
		}
		out, err := decodeOSDKPageToCallback(raw)
		if err != nil {
			httpx.WriteError(w, r, readError(err))
			return
		}
		if sr, ok := inv.reader.(*scopedReader); ok {
			if err := sr.count(len(out.Data)); err != nil {
				httpx.WriteError(w, r, readError(err))
				return
			}
		}
		httpx.WriteJSON(w, http.StatusOK, out)
		return
	}
	ext, ok := inv.reader.(ExtendedReader)
	if !ok {
		httpx.WriteError(w, r, apperr.New(http.StatusNotImplemented, "READER_UNAVAILABLE", "search callback is not supported by the configured reader"))
		return
	}
	out, err := ext.SearchCallback(inv.ctx, req)
	if err != nil {
		httpx.WriteError(w, r, readError(err))
		return
	}
	httpx.WriteJSON(w, http.StatusOK, out)
}

func (c *FunctionCallbacks) readSearchAround(w http.ResponseWriter, r *http.Request) {
	inv := c.lookup(w, r)
	if inv == nil {
		return
	}
	var req CallbackSearchAroundRequest
	if err := decodeCallbackJSON(r, &req); err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	if c.preferOSDKForScopedReader(inv) {
		setDef, _, err := BuildSearchAroundObjectSet(inv.ont, req)
		if err != nil {
			httpx.WriteError(w, r, err)
			return
		}
		body := map[string]any{"objectSet": setDef}
		if len(req.OrderBy) > 0 {
			body["orderBy"] = req.OrderBy
		}
		if req.PageSize > 0 {
			body["pageSize"] = req.PageSize
		}
		if req.PageToken != "" {
			body["pageToken"] = req.PageToken
		}
		subPath := fmt.Sprintf("/api/v1/ontologies/%s/objectSets/search", url.PathEscape(inv.ont.APIName))
		status, raw, err := c.invokeOSDKJSON(inv, http.MethodPost, subPath, body)
		if err != nil {
			httpx.WriteError(w, r, readError(err))
			return
		}
		if status != http.StatusOK {
			httpx.WriteError(w, r, decodeOSDKError(status, raw))
			return
		}
		out, err := decodeOSDKPageToCallback(raw)
		if err != nil {
			httpx.WriteError(w, r, readError(err))
			return
		}
		if sr, ok := inv.reader.(*scopedReader); ok {
			if err := sr.count(len(out.Data)); err != nil {
				httpx.WriteError(w, r, readError(err))
				return
			}
		}
		httpx.WriteJSON(w, http.StatusOK, out)
		return
	}
	ext, ok := inv.reader.(ExtendedReader)
	if !ok {
		httpx.WriteError(w, r, apperr.New(http.StatusNotImplemented, "READER_UNAVAILABLE", "search-around callback is not supported by the configured reader"))
		return
	}
	out, err := ext.SearchAroundCallback(inv.ctx, req)
	if err != nil {
		httpx.WriteError(w, r, readError(err))
		return
	}
	httpx.WriteJSON(w, http.StatusOK, out)
}

func (c *FunctionCallbacks) readAggregate(w http.ResponseWriter, r *http.Request) {
	inv := c.lookup(w, r)
	if inv == nil {
		return
	}
	var req CallbackAggregateRequest
	if err := decodeCallbackJSON(r, &req); err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	if strings.TrimSpace(req.Type) == "" && req.ObjectSet == nil {
		httpx.WriteError(w, r, apperr.BadRequest("INVALID_BODY", "aggregate requires either type or objectSet"))
		return
	}
	if c.preferOSDKForScopedReader(inv) {
		var subPath string
		body := map[string]any{}
		if len(req.GroupBy) > 0 {
			body["groupBy"] = req.GroupBy
		}
		if len(req.Metrics) > 0 {
			body["metrics"] = req.Metrics
		}
		if req.Limit > 0 {
			body["limit"] = req.Limit
		}
		if req.ObjectSet != nil {
			os := *req.ObjectSet
			if req.Where != nil {
				os = objstore.ObjectSetDef{Filter: &objstore.FilterObjectSet{From: os, Where: req.Where}}
			}
			body["objectSet"] = os
			subPath = fmt.Sprintf("/api/v1/ontologies/%s/objectSets/aggregate", url.PathEscape(inv.ont.APIName))
		} else {
			if req.Where != nil {
				body["where"] = req.Where
			}
			subPath = fmt.Sprintf("/api/v1/ontologies/%s/objects/%s/aggregate", url.PathEscape(inv.ont.APIName), url.PathEscape(req.Type))
		}
		status, raw, err := c.invokeOSDKJSON(inv, http.MethodPost, subPath, body)
		if err != nil {
			httpx.WriteError(w, r, readError(err))
			return
		}
		if status != http.StatusOK {
			httpx.WriteError(w, r, decodeOSDKError(status, raw))
			return
		}
		var agg CallbackAggregateResponse
		dec := json.NewDecoder(bytes.NewReader(raw))
		dec.UseNumber()
		if err := dec.Decode(&agg); err != nil {
			httpx.WriteError(w, r, readError(err))
			return
		}
		if agg.Groups == nil {
			agg.Groups = []objstore.AggRow{}
		}
		httpx.WriteJSON(w, http.StatusOK, agg)
		return
	}
	ext, ok := inv.reader.(ExtendedReader)
	if !ok {
		httpx.WriteError(w, r, apperr.New(http.StatusNotImplemented, "READER_UNAVAILABLE", "aggregate callback is not supported by the configured reader"))
		return
	}
	out, err := ext.AggregateCallback(inv.ctx, req)
	if err != nil {
		httpx.WriteError(w, r, readError(err))
		return
	}
	httpx.WriteJSON(w, http.StatusOK, out)
}

func (c *FunctionCallbacks) systemSearch(w http.ResponseWriter, r *http.Request) {
	inv := c.systemInvocation(w, r)
	if inv == nil {
		return
	}
	var req CallbackSearchRequest
	if err := decodeCallbackJSON(r, &req); err != nil {
		httpx.WriteError(w, r, inv.system.Fail(err))
		return
	}
	ext, ok := inv.system.(ExtendedSystemReader)
	if !ok {
		httpx.WriteError(w, r, inv.system.Fail(apperr.New(http.StatusNotImplemented, "SYSTEM_READ_UNSUPPORTED", "system search is not supported")))
		return
	}
	out, err := ext.SearchCallback(inv.ctx, req)
	if err != nil {
		httpx.WriteError(w, r, readError(err))
		return
	}
	httpx.WriteJSON(w, http.StatusOK, out)
}

func (c *FunctionCallbacks) systemSearchAround(w http.ResponseWriter, r *http.Request) {
	inv := c.systemInvocation(w, r)
	if inv == nil {
		return
	}
	var req CallbackSearchAroundRequest
	if err := decodeCallbackJSON(r, &req); err != nil {
		httpx.WriteError(w, r, inv.system.Fail(err))
		return
	}
	ext, ok := inv.system.(ExtendedSystemReader)
	if !ok {
		httpx.WriteError(w, r, inv.system.Fail(apperr.New(http.StatusNotImplemented, "SYSTEM_READ_UNSUPPORTED", "system search-around is not supported")))
		return
	}
	out, err := ext.SearchAroundCallback(inv.ctx, req)
	if err != nil {
		httpx.WriteError(w, r, readError(err))
		return
	}
	httpx.WriteJSON(w, http.StatusOK, out)
}

func (c *FunctionCallbacks) systemAggregate(w http.ResponseWriter, r *http.Request) {
	inv := c.systemInvocation(w, r)
	if inv == nil {
		return
	}
	var req CallbackAggregateRequest
	if err := decodeCallbackJSON(r, &req); err != nil {
		httpx.WriteError(w, r, inv.system.Fail(err))
		return
	}
	ext, ok := inv.system.(ExtendedSystemReader)
	if !ok {
		httpx.WriteError(w, r, inv.system.Fail(apperr.New(http.StatusNotImplemented, "SYSTEM_READ_UNSUPPORTED", "system aggregate is not supported")))
		return
	}
	out, err := ext.AggregateCallback(inv.ctx, req)
	if err != nil {
		httpx.WriteError(w, r, readError(err))
		return
	}
	httpx.WriteJSON(w, http.StatusOK, out)
}

// ---------- In-process fallback on scopedReader (for standalone action engine tests without query-service) ----------

type callbackObjectSetStore interface {
	ObjectSetSearch(ctx context.Context, ont *spec.CompiledOntology, q objstore.ObjectSetSearchQuery) ([]*objstore.Object, *objstore.Position, error)
}

func (r *scopedReader) checkActorPurpose(ot *spec.ObjectType) error {
	if ot == nil || (!ot.RequirePurpose && len(ot.AllowedPurposes) == 0) {
		return nil
	}
	ontName := ""
	if r.ont != nil {
		ontName = r.ont.APIName
	}
	if ok, _ := authz.ObjectTypePermittedByPurpose(ot, r.actor.AuthorizedPurposesForOntology(ontName)); ok {
		return nil
	}
	return apperr.New(http.StatusForbidden, "PURPOSE_REQUIRED",
		"object type %q requires an authorized compliance purpose (%s)", ot.APIName, auth.HeaderPurpose)
}

func (r *scopedReader) checkQueryableFields(fields []objstore.QueryField) error {
	clearance := spec.SensPublic
	if r.e != nil {
		clearance = r.e.Clearances.LevelFor(r.actor.Groups, r.actor.Clearance)
	}
	ontName := ""
	if r.ont != nil {
		ontName = r.ont.APIName
	}
	purposes := r.actor.AuthorizedPurposesForOntology(ontName)
	actorCtx := r.actor.ActorContext()
	for _, f := range fields {
		if strings.HasPrefix(f.Type, "link:") {
			lt := r.ont.LinkTypes[strings.TrimPrefix(f.Type, "link:")]
			if lt == nil {
				continue
			}
			p := lt.Properties[f.Field]
			if p == nil {
				continue
			}
			if !authz.PropertyPermittedByMarkings(p, r.actor.Markings) || authz.NeedsRedaction(p, clearance) || !authz.PropertyPermittedByPurpose(p, purposes) {
				return apperr.New(http.StatusForbidden, "FIELD_NOT_PERMITTED",
					"link property %s.%s cannot be filtered by caller", lt.APIName, f.Field)
			}
			if p.MaskingPolicy != nil && len(p.MaskingPolicy.Rules) > 0 {
				if bypassed, _ := authz.HasMaskingBypassRole(p.MaskingPolicy, actorCtx); !bypassed {
					return apperr.New(http.StatusForbidden, "FIELD_NOT_PERMITTED",
						"masked link property %s.%s cannot be filtered without bypass role", lt.APIName, f.Field)
				}
			}
			continue
		}
		ot := r.ont.ObjectTypes[f.Type]
		if ot == nil {
			continue
		}
		p := ot.Properties[f.Field]
		if p == nil {
			continue
		}
		if !authz.PropertyPermittedByMarkings(p, r.actor.Markings) || authz.NeedsRedaction(p, clearance) || !authz.PropertyPermittedByPurpose(p, purposes) {
			return apperr.New(http.StatusForbidden, "FIELD_NOT_PERMITTED",
				"property %s.%s cannot be filtered, sorted, or aggregated by caller", f.Type, f.Field)
		}
		if p.MaskingPolicy != nil && len(p.MaskingPolicy.Rules) > 0 {
			if bypassed, _ := authz.HasMaskingBypassRole(p.MaskingPolicy, actorCtx); !bypassed {
				return apperr.New(http.StatusForbidden, "FIELD_NOT_PERMITTED",
					"masked property %s.%s cannot be queried without bypass role in standalone callback", f.Type, f.Field)
			}
		}
	}
	return nil
}

func (r *scopedReader) loadAllVisibleForCallback(ctx context.Context, typ string, where *objstore.Where, order []objstore.OrderBy, limit int) ([]*objstore.Object, error) {
	ot := r.ont.ObjectTypes[typ]
	if ot == nil {
		return nil, apperr.BadRequest("UNKNOWN_OBJECT_TYPE", "unknown object type %q", typ)
	}
	if err := r.checkActorPurpose(ot); err != nil {
		return nil, err
	}
	extra := make([]string, 0, len(order))
	for _, ob := range order {
		extra = append(extra, ob.Field)
	}
	fields, err := objstore.QueryFields(r.ont, typ, where, extra)
	if err != nil {
		return nil, apperr.BadRequest("INVALID_QUERY", "%v", err)
	}
	if err := r.checkQueryableFields(fields); err != nil {
		return nil, err
	}
	if !authz.ObjectTypePermittedByMarkings(ot, r.actor.Markings) {
		return []*objstore.Object{}, nil
	}
	var set *authz.Visible
	if r.e != nil {
		set = r.e.visibleSet(ctx, r.actor, ot)
	}
	var matched []*objstore.Object
	page := objstore.Page{Size: findPageSize}
	for {
		objs, next, err := r.loader.Find(ctx, r.ont, typ, objstore.Filter{}, page)
		if err != nil {
			return nil, err
		}
		for _, o := range objs {
			if err := r.count(1); err != nil {
				return nil, err
			}
			ok, err := r.found(ctx, ot, set, o)
			if err != nil {
				return nil, err
			}
			if !ok {
				continue
			}
			match, err := objstore.EvalWhere(ot, o.Props, where)
			if err != nil {
				return nil, apperr.BadRequest("INVALID_QUERY", "%v", err)
			}
			if !match {
				continue
			}
			matched = append(matched, r.redactCopy(ctx, o))
			if limit > 0 && len(matched) > limit {
				return matched, nil
			}
		}
		if next == "" {
			break
		}
		page.Token = next
	}
	SortObjectsByOrder(ot, matched, order)
	return matched, nil
}

// SearchCallback implements ExtendedReader on *scopedReader for standalone in-process executions.
func (r *scopedReader) SearchCallback(ctx context.Context, req CallbackSearchRequest) (*CallbackSearchResponse, error) {
	pageSize := req.PageSize
	if pageSize <= 0 {
		pageSize = 100
	}
	if pageSize > MaxFindResults {
		pageSize = MaxFindResults
	}
	offset := 0
	if req.PageToken != "" {
		v, err := strconv.Atoi(req.PageToken)
		if err != nil || v < 0 {
			return nil, apperr.BadRequest("INVALID_PAGE_TOKEN", "invalid pageToken")
		}
		offset = v
	}
	matched, err := r.loadAllVisibleForCallback(ctx, req.Type, req.Where, req.OrderBy, 0)
	if err != nil {
		return nil, err
	}
	if offset > len(matched) {
		offset = len(matched)
	}
	end := min(offset+pageSize, len(matched))
	data := make([]*wireObject, 0, end-offset)
	for _, o := range matched[offset:end] {
		data = append(data, toWire(o))
	}
	next := ""
	if end < len(matched) {
		next = strconv.Itoa(end)
	}
	return &CallbackSearchResponse{Data: data, NextPageToken: next}, nil
}

// SearchAroundCallback implements ExtendedReader on *scopedReader when backed by a SQL *objstore.Store.
func (r *scopedReader) SearchAroundCallback(ctx context.Context, req CallbackSearchAroundRequest) (*CallbackSearchResponse, error) {
	setDef, plan, err := BuildSearchAroundObjectSet(r.ont, req)
	if err != nil {
		return nil, err
	}
	for _, tname := range plan.Types {
		if err := r.checkActorPurpose(r.ont.ObjectTypes[tname]); err != nil {
			return nil, err
		}
	}
	if err := r.checkQueryableFields(plan.Fields); err != nil {
		return nil, err
	}
	ss, ok := r.loader.(callbackObjectSetStore)
	if !ok {
		return nil, apperr.New(http.StatusNotImplemented, "SEARCH_AROUND_UNAVAILABLE", "search-around requires an OSDK query proxy or SQL object store")
	}
	pageSize := req.PageSize
	if pageSize <= 0 {
		pageSize = 100
	}
	if pageSize > MaxFindResults {
		pageSize = MaxFindResults
	}
	objs, _, err := ss.ObjectSetSearch(ctx, r.ont, objstore.ObjectSetSearchQuery{
		Set: setDef, OrderBy: req.OrderBy, Limit: pageSize,
	})
	if err != nil {
		return nil, apperr.BadRequest("INVALID_QUERY", "%v", err)
	}
	out := make([]*wireObject, 0, len(objs))
	for _, o := range objs {
		if err := r.count(1); err != nil {
			return nil, err
		}
		vis, verr := r.visible(ctx, o)
		if verr != nil {
			return nil, verr
		}
		if !vis {
			continue
		}
		out = append(out, toWire(r.redactCopy(ctx, o)))
	}
	return &CallbackSearchResponse{Data: out}, nil
}

// AggregateCallback implements ExtendedReader on *scopedReader for standalone in-process executions.
func (r *scopedReader) AggregateCallback(ctx context.Context, req CallbackAggregateRequest) (*CallbackAggregateResponse, error) {
	typ := strings.TrimSpace(req.Type)
	var objs []*objstore.Object
	var err error
	if req.ObjectSet != nil {
		os := *req.ObjectSet
		if req.Where != nil {
			os = objstore.ObjectSetDef{Filter: &objstore.FilterObjectSet{From: os, Where: req.Where}}
		}
		extra := append([]string(nil), req.GroupBy...)
		for _, m := range req.Metrics {
			if m.Field != "" {
				extra = append(extra, m.Field)
			}
		}
		plan, perr := objstore.InspectObjectSet(r.ont, &os, extra)
		if perr != nil {
			return nil, apperr.BadRequest("INVALID_QUERY", "%v", perr)
		}
		for _, tname := range plan.Types {
			if err := r.checkActorPurpose(r.ont.ObjectTypes[tname]); err != nil {
				return nil, err
			}
		}
		if err := r.checkQueryableFields(plan.Fields); err != nil {
			return nil, err
		}
		typ = plan.Target.Name
		ss, ok := r.loader.(callbackObjectSetStore)
		if !ok {
			return nil, apperr.New(http.StatusNotImplemented, "AGGREGATE_UNAVAILABLE", "objectSet aggregate requires an OSDK query proxy or SQL object store")
		}
		rawObjs, _, serr := ss.ObjectSetSearch(ctx, r.ont, objstore.ObjectSetSearchQuery{Set: &os, Limit: MaxFindResults})
		if serr != nil {
			return nil, apperr.BadRequest("INVALID_QUERY", "%v", serr)
		}
		for _, o := range rawObjs {
			if err := r.count(1); err != nil {
				return nil, err
			}
			if vis, verr := r.visible(ctx, o); verr != nil {
				return nil, verr
			} else if vis {
				objs = append(objs, r.redactCopy(ctx, o))
			}
		}
	} else {
		extra := append([]string(nil), req.GroupBy...)
		for _, m := range req.Metrics {
			if m.Field != "" {
				extra = append(extra, m.Field)
			}
		}
		fields, ferr := objstore.QueryFields(r.ont, typ, req.Where, extra)
		if ferr != nil {
			return nil, apperr.BadRequest("INVALID_QUERY", "%v", ferr)
		}
		if err := r.checkQueryableFields(fields); err != nil {
			return nil, err
		}
		objs, err = r.loadAllVisibleForCallback(ctx, typ, req.Where, nil, 0)
		if err != nil {
			return nil, err
		}
	}
	ot := r.ont.ObjectTypes[typ]
	if ot == nil {
		return nil, apperr.BadRequest("UNKNOWN_OBJECT_TYPE", "unknown object type %q", typ)
	}
	groups, trunc, err := ComputeInMemoryAggregate(ot, objs, req.GroupBy, req.Metrics, req.Limit)
	if err != nil {
		return nil, err
	}
	return &CallbackAggregateResponse{Groups: groups, Truncated: trunc}, nil
}

// ---------- ExtendedSystemReader implementation on *systemReader ----------

func (s *systemReader) checkDeclaredFields(as *scopedReader, fields []objstore.QueryField) error {
	clearance := spec.SensPublic
	if s.e != nil && as != nil {
		clearance = s.e.Clearances.LevelFor(as.actor.Groups, as.actor.Clearance)
	}
	for _, f := range fields {
		if strings.HasPrefix(f.Type, "link:") {
			lt := s.ont.LinkTypes[strings.TrimPrefix(f.Type, "link:")]
			if lt == nil {
				continue
			}
			p := lt.Properties[f.Field]
			if p == nil || as == nil {
				continue
			}
			if !authz.PropertyPermittedByMarkings(p, as.actor.Markings) || authz.NeedsRedaction(p, clearance) {
				return s.incomplete(as, "link property "+lt.APIName+"."+f.Field)
			}
			if p.MaskingPolicy != nil && len(p.MaskingPolicy.Rules) > 0 {
				if bypassed, _ := authz.HasMaskingBypassRole(p.MaskingPolicy, as.actor.ActorContext()); !bypassed {
					return s.incomplete(as, "masked link property "+lt.APIName+"."+f.Field)
				}
			}
			continue
		}
		props, err := s.declared(f.Type)
		if err != nil {
			return err
		}
		if err := s.filterable(f.Type, props, f.Field); err != nil {
			return err
		}
	}
	return nil
}

func (s *systemReader) checkServicePurpose(as *scopedReader, ot *spec.ObjectType, props []string) error {
	if ot == nil {
		return nil
	}
	purposes := as.actor.AuthorizedPurposesForOntology(s.ont.APIName)
	if ok, _ := authz.ObjectTypePermittedByPurpose(ot, purposes); !ok {
		return s.incomplete(as, "object type "+ot.APIName+" (purpose required)")
	}
	for _, name := range props {
		if p := ot.Properties[name]; p != nil && !authz.PropertyPermittedByPurpose(p, purposes) {
			return s.incomplete(as, "property "+ot.APIName+"."+name+" (purpose required)")
		}
	}
	return nil
}

func (s *systemReader) loadDeclaredMatching(ctx context.Context, as *scopedReader, typ string, props []string, byRelation []*spec.Property, where *objstore.Where, order []objstore.OrderBy, event audit.ReadAuditEvent) ([]*objstore.Object, error) {
	ot := s.ont.ObjectTypes[typ]
	var objs []*objstore.Object
	for page := (objstore.Page{Size: findPageSize}); ; {
		found, next, err := s.loader.Find(unfiltered(ctx), s.ont, typ, objstore.Filter{}, page)
		if err != nil {
			return nil, s.Fail(err)
		}
		for _, o := range found {
			if err := as.count(1); err != nil {
				return nil, s.Fail(err)
			}
			ok, err := objstore.EvalWhere(ot, o.Props, where)
			if err != nil {
				return nil, s.Fail(apperr.BadRequest("INVALID_QUERY", "%v", err))
			}
			if !ok {
				continue
			}
			objs = append(objs, o)
			if len(objs) > MaxFindResults {
				return nil, s.refuse(ctx, as, event, apperr.New(http.StatusUnprocessableEntity, "TOO_MANY_OBJECTS",
					"more than %d objects of type %s match; narrow the search", MaxFindResults, typ))
			}
		}
		if next == "" {
			break
		}
		page.Token = next
	}
	revealed, err := s.reveal(ctx, as, props, byRelation, objs)
	if err != nil {
		return nil, s.refuse(ctx, as, event, err)
	}
	SortObjectsByOrder(ot, revealed, order)
	return revealed, nil
}

// SearchCallback executes POST /{token}/system/search as the declared service account with fail-closed completeness
// and mandatory audit logging.
func (s *systemReader) SearchCallback(ctx context.Context, req CallbackSearchRequest) (*CallbackSearchResponse, error) {
	typ := strings.TrimSpace(req.Type)
	props, err := s.declared(typ)
	if err != nil {
		return nil, s.Fail(err)
	}
	extra := make([]string, 0, len(req.OrderBy))
	for _, ob := range req.OrderBy {
		extra = append(extra, ob.Field)
	}
	fields, err := objstore.QueryFields(s.ont, typ, req.Where, extra)
	if err != nil {
		return nil, s.Fail(apperr.BadRequest("INVALID_QUERY", "%v", err))
	}
	if err := s.checkDeclaredFields(nil, fields); err != nil {
		return nil, s.Fail(err)
	}
	as, err := s.account(ctx)
	if err != nil {
		return nil, s.Fail(err)
	}
	if err := s.checkDeclaredFields(as, fields); err != nil {
		return nil, s.Fail(err)
	}
	event := audit.ReadAuditEvent{
		Operation:  "SEARCH",
		ObjectType: typ,
		QueryHash:  audit.QueryHash(map[string]any{"where": req.Where, "orderBy": req.OrderBy}),
	}
	if err := s.checkServicePurpose(as, s.ont.ObjectTypes[typ], props); err != nil {
		return nil, s.refuse(ctx, as, event, err)
	}
	byRelation, err := s.readable(as, typ, props)
	if err != nil {
		return nil, s.refuse(ctx, as, event, err)
	}
	objs, err := s.loadDeclaredMatching(ctx, as, typ, props, byRelation, req.Where, req.OrderBy, event)
	if err != nil {
		return nil, err
	}
	offset := 0
	if req.PageToken != "" {
		v, perr := strconv.Atoi(req.PageToken)
		if perr != nil || v < 0 || v > len(objs) {
			return nil, s.Fail(apperr.BadRequest("INVALID_PAGE_TOKEN", "invalid pageToken"))
		}
		offset = v
	}
	end := len(objs)
	if req.PageSize > 0 && offset+req.PageSize < end {
		end = offset + req.PageSize
	}
	sliced := objs[offset:end]
	if err := s.record(ctx, as, event, sliced); err != nil {
		return nil, s.Fail(err)
	}
	out := make([]*wireObject, 0, len(sliced))
	for _, o := range sliced {
		out = append(out, toWire(o))
	}
	next := ""
	if end < len(objs) {
		next = strconv.Itoa(end)
	}
	return &CallbackSearchResponse{Data: out, NextPageToken: next}, nil
}

// SearchAroundCallback executes POST /{token}/system/search-around as the declared service account.
// Every traversed source/target ObjectType and referenced property must be declared in function.systemReader.
func (s *systemReader) SearchAroundCallback(ctx context.Context, req CallbackSearchAroundRequest) (*CallbackSearchResponse, error) {
	setDef, plan, err := BuildSearchAroundObjectSet(s.ont, req)
	if err != nil {
		return nil, s.Fail(err)
	}
	if plan.Target.Kind != objstore.SetTargetObject {
		return nil, s.Fail(apperr.BadRequest("INVALID_QUERY", "system search-around must resolve to a concrete objectType"))
	}
	for _, tname := range plan.Types {
		if _, derr := s.declared(tname); derr != nil {
			return nil, s.Fail(derr)
		}
	}
	if err := s.checkDeclaredFields(nil, plan.Fields); err != nil {
		return nil, s.Fail(err)
	}
	targetType := plan.Target.Name
	targetProps, err := s.declared(targetType)
	if err != nil {
		return nil, s.Fail(err)
	}
	as, err := s.account(ctx)
	if err != nil {
		return nil, s.Fail(err)
	}
	event := audit.ReadAuditEvent{
		Operation:  "SEARCH_AROUND",
		ObjectType: targetType,
		QueryHash:  audit.QueryHash(map[string]any{"type": req.Type, "pk": req.PK, "link": req.Link, "hops": req.Hops, "targetWhere": req.TargetWhere}),
	}
	if err := s.checkDeclaredFields(as, plan.Fields); err != nil {
		return nil, s.refuse(ctx, as, event, err)
	}
	for _, tname := range plan.Types {
		tprops, _ := s.declared(tname)
		if err := s.checkServicePurpose(as, s.ont.ObjectTypes[tname], tprops); err != nil {
			return nil, s.refuse(ctx, as, event, err)
		}
		if _, err := s.readable(as, tname, tprops); err != nil {
			return nil, s.refuse(ctx, as, event, err)
		}
	}
	byRelation, err := s.readable(as, targetType, targetProps)
	if err != nil {
		return nil, s.refuse(ctx, as, event, err)
	}
	ss, ok := s.loader.(callbackObjectSetStore)
	if !ok {
		return nil, s.Fail(apperr.New(http.StatusNotImplemented, "SYSTEM_SEARCH_AROUND_UNAVAILABLE", "system search-around requires a SQL object store"))
	}
	found, _, err := ss.ObjectSetSearch(unfiltered(ctx), s.ont, objstore.ObjectSetSearchQuery{
		Set:     setDef,
		OrderBy: req.OrderBy,
		Limit:   MaxFindResults + 1,
	})
	if err != nil {
		return nil, s.Fail(err)
	}
	if len(found) > MaxFindResults {
		return nil, s.refuse(ctx, as, event, apperr.New(http.StatusUnprocessableEntity, "TOO_MANY_OBJECTS",
			"more than %d objects of type %s match; narrow the search", MaxFindResults, targetType))
	}
	if err := as.count(len(found)); err != nil {
		return nil, s.Fail(err)
	}
	objs, err := s.reveal(ctx, as, targetProps, byRelation, found)
	if err != nil {
		return nil, s.refuse(ctx, as, event, err)
	}
	offset := 0
	if req.PageToken != "" {
		v, perr := strconv.Atoi(req.PageToken)
		if perr != nil || v < 0 || v > len(objs) {
			return nil, s.Fail(apperr.BadRequest("INVALID_PAGE_TOKEN", "invalid pageToken"))
		}
		offset = v
	}
	end := len(objs)
	if req.PageSize > 0 && offset+req.PageSize < end {
		end = offset + req.PageSize
	}
	sliced := objs[offset:end]
	if err := s.record(ctx, as, event, sliced); err != nil {
		return nil, s.Fail(err)
	}
	out := make([]*wireObject, 0, len(sliced))
	for _, o := range sliced {
		out = append(out, toWire(o))
	}
	next := ""
	if end < len(objs) {
		next = strconv.Itoa(end)
	}
	return &CallbackSearchResponse{Data: out, NextPageToken: next}, nil
}

// AggregateCallback executes POST /{token}/system/aggregate as the declared service account.
func (s *systemReader) AggregateCallback(ctx context.Context, req CallbackAggregateRequest) (*CallbackAggregateResponse, error) {
	extra := append([]string(nil), req.GroupBy...)
	for _, m := range req.Metrics {
		if m.Field != "" {
			extra = append(extra, m.Field)
		}
	}
	var typ string
	var fields []objstore.QueryField
	var osDef *objstore.ObjectSetDef
	if req.ObjectSet != nil {
		os := *req.ObjectSet
		if req.Where != nil {
			os = objstore.ObjectSetDef{Filter: &objstore.FilterObjectSet{From: os, Where: req.Where}}
		}
		plan, err := objstore.InspectObjectSet(s.ont, &os, extra)
		if err != nil {
			return nil, s.Fail(apperr.BadRequest("INVALID_QUERY", "%v", err))
		}
		if plan.Target.Kind != objstore.SetTargetObject {
			return nil, s.Fail(apperr.BadRequest("INVALID_QUERY", "system aggregate must target a concrete objectType"))
		}
		for _, tname := range plan.Types {
			if _, derr := s.declared(tname); derr != nil {
				return nil, s.Fail(derr)
			}
		}
		typ = plan.Target.Name
		fields = plan.Fields
		osDef = &os
	} else {
		typ = strings.TrimSpace(req.Type)
		if _, err := s.declared(typ); err != nil {
			return nil, s.Fail(err)
		}
		var err error
		fields, err = objstore.QueryFields(s.ont, typ, req.Where, extra)
		if err != nil {
			return nil, s.Fail(apperr.BadRequest("INVALID_QUERY", "%v", err))
		}
	}
	if err := s.checkDeclaredFields(nil, fields); err != nil {
		return nil, s.Fail(err)
	}
	props, err := s.declared(typ)
	if err != nil {
		return nil, s.Fail(err)
	}
	as, err := s.account(ctx)
	if err != nil {
		return nil, s.Fail(err)
	}
	event := audit.ReadAuditEvent{
		Operation:  "AGGREGATE",
		ObjectType: typ,
		QueryHash:  audit.QueryHash(map[string]any{"where": req.Where, "groupBy": req.GroupBy, "metrics": req.Metrics}),
	}
	if err := s.checkDeclaredFields(as, fields); err != nil {
		return nil, s.refuse(ctx, as, event, err)
	}
	if err := s.checkServicePurpose(as, s.ont.ObjectTypes[typ], props); err != nil {
		return nil, s.refuse(ctx, as, event, err)
	}
	byRelation, err := s.readable(as, typ, props)
	if err != nil {
		return nil, s.refuse(ctx, as, event, err)
	}

	var objs []*objstore.Object
	if osDef != nil {
		ss, ok := s.loader.(callbackObjectSetStore)
		if !ok {
			return nil, s.Fail(apperr.New(http.StatusNotImplemented, "SYSTEM_AGGREGATE_UNAVAILABLE", "system objectSet aggregate requires a SQL object store"))
		}
		found, _, serr := ss.ObjectSetSearch(unfiltered(ctx), s.ont, objstore.ObjectSetSearchQuery{
			Set: osDef, Limit: MaxFindResults + 1,
		})
		if serr != nil {
			return nil, s.Fail(serr)
		}
		if len(found) > MaxFindResults {
			return nil, s.refuse(ctx, as, event, apperr.New(http.StatusUnprocessableEntity, "TOO_MANY_OBJECTS",
				"more than %d objects of type %s match; narrow the search", MaxFindResults, typ))
		}
		if err := as.count(len(found)); err != nil {
			return nil, s.Fail(err)
		}
		objs, err = s.reveal(ctx, as, props, byRelation, found)
		if err != nil {
			return nil, s.refuse(ctx, as, event, err)
		}
	} else {
		objs, err = s.loadDeclaredMatching(ctx, as, typ, props, byRelation, req.Where, nil, event)
		if err != nil {
			return nil, err
		}
	}
	groups, trunc, err := ComputeInMemoryAggregate(s.ont.ObjectTypes[typ], objs, req.GroupBy, req.Metrics, req.Limit)
	if err != nil {
		return nil, s.Fail(err)
	}
	if err := s.record(ctx, as, event, objs); err != nil {
		return nil, s.Fail(err)
	}
	return &CallbackAggregateResponse{Groups: groups, Truncated: trunc}, nil
}

// ---------- Shared deterministic sort & aggregate helpers (reused by scopedReader, systemReader, and OMS contract tests) ----------

// SortObjectsByOrder sorts objs stably according to order, placing null values last in both directions.
func SortObjectsByOrder(ot *spec.ObjectType, objs []*objstore.Object, order []objstore.OrderBy) {
	if ot == nil || len(order) == 0 || len(objs) <= 1 {
		return
	}
	slices.SortStableFunc(objs, func(a, b *objstore.Object) int {
		for _, by := range order {
			p := ot.Properties[by.Field]
			if p == nil {
				continue
			}
			va, vb := a.Props[by.Field], b.Props[by.Field]
			if va == nil || vb == nil {
				if va == nil && vb == nil {
					continue
				}
				if va == nil {
					return 1
				}
				return -1
			}
			var c int
			if strings.EqualFold(by.Direction, "desc") {
				c = objstore.CompareValues(p.Type.Base, vb, va)
			} else {
				c = objstore.CompareValues(p.Type.Base, va, vb)
			}
			if c != 0 {
				return c
			}
		}
		return 0
	})
}

// ComputeInMemoryAggregate evaluates grouped metrics (count, countDistinct, sum, avg, min, max)
// over an already permission-filtered slice of objects.
func ComputeInMemoryAggregate(ot *spec.ObjectType, objs []*objstore.Object, groupBy []string, metrics []objstore.Metric, limit int) ([]objstore.AggRow, bool, error) {
	if ot == nil {
		return nil, false, apperr.BadRequest("UNKNOWN_OBJECT_TYPE", "object type is required")
	}
	for _, gf := range groupBy {
		if ot.Properties[gf] == nil {
			return nil, false, apperr.BadRequest("INVALID_QUERY", "%s has no groupBy property %q", ot.APIName, gf)
		}
	}
	if len(metrics) == 0 {
		metrics = []objstore.Metric{{Op: "count", Name: "count"}}
	}
	for _, m := range metrics {
		op := strings.ToLower(strings.TrimSpace(m.Op))
		switch op {
		case "count":
			if m.Field != "" && ot.Properties[m.Field] == nil {
				return nil, false, apperr.BadRequest("INVALID_QUERY", "%s has no metric property %q", ot.APIName, m.Field)
			}
		case "countdistinct", "count_distinct", "distinct_count", "min", "max":
			if m.Field == "" || ot.Properties[m.Field] == nil {
				return nil, false, apperr.BadRequest("INVALID_QUERY", "metric %q requires a valid property on %s", m.Op, ot.APIName)
			}
		case "sum", "avg":
			p := ot.Properties[m.Field]
			if p == nil {
				return nil, false, apperr.BadRequest("INVALID_QUERY", "metric %q requires a valid property on %s", m.Op, ot.APIName)
			}
			switch p.Type.Base {
			case spec.TInteger, spec.TLong, spec.TDouble, spec.TDecimal:
			default:
				return nil, false, apperr.BadRequest("INVALID_QUERY", "metric %q requires a numeric property, got %s.%s (%s)", m.Op, ot.APIName, m.Field, p.Type.Base)
			}
		default:
			return nil, false, apperr.BadRequest("INVALID_QUERY", "unsupported aggregate metric op %q", m.Op)
		}
	}
	if limit <= 0 {
		limit = objstore.DefaultAggLimit
	}
	if limit > objstore.MaxAggLimit {
		limit = objstore.MaxAggLimit
	}

	type bucket struct {
		key   string
		group map[string]any
		objs  []*objstore.Object
	}
	buckets := map[string]*bucket{}
	var order []string

	if len(groupBy) == 0 {
		buckets[""] = &bucket{key: "", objs: objs}
		order = []string{""}
	} else {
		for _, o := range objs {
			gmap := make(map[string]any, len(groupBy))
			keyParts := make([]string, len(groupBy))
			for i, gf := range groupBy {
				v := o.Props[gf]
				gmap[gf] = v
				raw, _ := json.Marshal(v)
				keyParts[i] = string(raw)
			}
			k := strings.Join(keyParts, "\x00")
			bk, exists := buckets[k]
			if !exists {
				bk = &bucket{key: k, group: gmap}
				buckets[k] = bk
				order = append(order, k)
			}
			bk.objs = append(bk.objs, o)
		}
		sort.Strings(order)
	}

	truncated := false
	if len(order) > limit {
		order = order[:limit]
		truncated = true
	}

	rows := make([]objstore.AggRow, 0, len(order))
	for _, k := range order {
		bk := buckets[k]
		row := objstore.AggRow{
			Group:   bk.group,
			Metrics: make(map[string]any, len(metrics)),
		}
		for _, m := range metrics {
			name := objstore.MetricName(m)
			op := strings.ToLower(strings.TrimSpace(m.Op))
			switch op {
			case "count":
				if m.Field == "" {
					row.Metrics[name] = int64(len(bk.objs))
				} else {
					var cnt int64
					for _, o := range bk.objs {
						if o.Props[m.Field] != nil {
							cnt++
						}
					}
					row.Metrics[name] = cnt
				}
			case "countdistinct", "count_distinct", "distinct_count":
				seen := map[string]bool{}
				for _, o := range bk.objs {
					if v := o.Props[m.Field]; v != nil {
						raw, _ := json.Marshal(v)
						seen[string(raw)] = true
					}
				}
				row.Metrics[name] = int64(len(seen))
			case "sum", "avg":
				var sum float64
				var cnt int64
				for _, o := range bk.objs {
					v, ok := aggNumeric(o.Props[m.Field])
					if !ok {
						continue
					}
					sum += v
					cnt++
				}
				if cnt == 0 {
					row.Metrics[name] = nil
				} else if op == "sum" {
					row.Metrics[name] = cleanFloat(sum)
				} else {
					row.Metrics[name] = cleanFloat(sum / float64(cnt))
				}
			case "min", "max":
				p := ot.Properties[m.Field]
				var best any
				for _, o := range bk.objs {
					v := o.Props[m.Field]
					if v == nil {
						continue
					}
					if best == nil {
						best = v
						continue
					}
					cmpRes := objstore.CompareValues(p.Type.Base, v, best)
					if (op == "min" && cmpRes < 0) || (op == "max" && cmpRes > 0) {
						best = v
					}
				}
				row.Metrics[name] = best
			}
		}
		rows = append(rows, row)
	}
	return rows, truncated, nil
}

func aggNumeric(v any) (float64, bool) {
	switch x := v.(type) {
	case nil:
		return 0, false
	case int:
		return float64(x), true
	case int32:
		return float64(x), true
	case int64:
		return float64(x), true
	case float64:
		if math.IsNaN(x) || math.IsInf(x, 0) {
			return 0, false
		}
		return x, true
	case json.Number:
		f, err := x.Float64()
		return f, err == nil && !math.IsNaN(f) && !math.IsInf(f, 0)
	case string:
		if r, ok := new(big.Rat).SetString(strings.TrimSpace(x)); ok {
			f, _ := r.Float64()
			return f, !math.IsNaN(f) && !math.IsInf(f, 0)
		}
		f, err := strconv.ParseFloat(strings.TrimSpace(x), 64)
		return f, err == nil && !math.IsNaN(f) && !math.IsInf(f, 0)
	default:
		return 0, false
	}
}

func cleanFloat(f float64) float64 {
	return math.Round(f*1e12) / 1e12
}
