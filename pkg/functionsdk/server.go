// Package functionsdk provides a zero-internal-dependency Go SDK for authoring standalone,
// ontology-owned Action and Query function runtime services. Domain teams compile and deploy
// their own binaries using functionsdk and register them dynamically with OMS — core platform
// services (action-service, query-service) never statically import domain business logic.
package functionsdk

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"sort"
	"strings"
	"sync"
	"time"
)

// EditOp matches the ontology write protocol edit operations.
type EditOp string

const (
	OpCreate         EditOp = "CREATE"
	OpModify         EditOp = "MODIFY"
	OpCreateOrModify EditOp = "CREATE_OR_MODIFY"
	OpDelete         EditOp = "DELETE"
	OpLink           EditOp = "LINK"
	OpUpdateLink     EditOp = "UPDATE_LINK"
	OpUnlink         EditOp = "UNLINK"
)

// Actor represents the authenticated principal passed by action-service or query-service.
type Actor struct {
	ID         string   `json:"id"`
	Kind       string   `json:"kind"`
	OnBehalfOf string   `json:"onBehalfOf,omitempty"`
	Groups     []string `json:"groups,omitempty"`
}

// HasGroup reports whether actor belongs to group.
func (a Actor) HasGroup(group string) bool {
	for _, g := range a.Groups {
		if g == group {
			return true
		}
	}
	return false
}

// Object is a typed ontology object snapshot (already visibility-checked and redacted for Actor).
type Object struct {
	Type    string         `json:"type"`
	PK      string         `json:"pk"`
	Version int64          `json:"version"`
	Props   map[string]any `json:"props"`
}

// TargetRef identifies the target of a LINK or UNLINK edit.
type TargetRef struct {
	Type string `json:"type"`
	PK   string `json:"pk"`
	// ExpectedVersion is the Version the function read the target with. It is required when the link type keeps its
	// foreign key on the target, because the edit then changes the target.
	ExpectedVersion *int64 `json:"expectedVersion,omitempty"`
}

// Edit is a single atomic edit returned by an ActionFunc. Functions never write to the DB directly.
type Edit struct {
	Op   EditOp `json:"op"`
	Type string `json:"type"`
	PK   string `json:"pk"`
	// ExpectedVersion is the Version the function read the object with. If the object has changed since, nothing is
	// written and the function is called again. The platform refuses a MODIFY or DELETE without it, and a LINK or UNLINK
	// whose foreign key is on this object. An object that an earlier edit of the same call created or changed needs none.
	ExpectedVersion *int64         `json:"expectedVersion,omitempty"`
	Changes         map[string]any `json:"changes,omitempty"`
	Markings        []string       `json:"markings,omitempty"`
	SetMarkings     bool           `json:"setMarkings,omitempty"`
	LinkType        string         `json:"linkType,omitempty"`
	Target          *TargetRef     `json:"target,omitempty"`
}

// BusinessError returns a deterministic HTTP 422 (or custom 4xx) business rule rejection to callers.
type BusinessError struct {
	Status  int
	Code    string
	Message string
}

func (e *BusinessError) Error() string { return e.Code + ": " + e.Message }

// Reject creates a 422 Unprocessable Entity business rule rejection.
func Reject(code, format string, args ...any) error {
	return &BusinessError{Status: http.StatusUnprocessableEntity, Code: code, Message: fmt.Sprintf(format, args...)}
}

// Forbidden creates a 403 Forbidden governance rejection (mapped as structured rejection).
func Forbidden(code, format string, args ...any) error {
	return &BusinessError{Status: http.StatusForbidden, Code: code, Message: fmt.Sprintf(format, args...)}
}

// Request is the invocation payload handed to both ActionFunc and QueryFunc handlers.
type Request struct {
	Ref        string               `json:"ref"`
	Kind       string               `json:"kind"`
	Ontology   string               `json:"ontology"`
	ScenarioID string               `json:"scenarioId,omitempty"`
	Actor      Actor                `json:"actor"`
	Params     map[string]any       `json:"params"`
	Objects    map[string]*Object   `json:"objects"`
	Lists      map[string][]*Object `json:"lists"`
	ObjectSets map[string]any       `json:"objectSets,omitempty"`

	// Reader calls back to the platform's per-invocation scoped read endpoint (/get, /find).
	Reader *Reader `json:"-"`
	// SystemReader reads as a service account. It is nil unless the action type declares function.systemReader.
	SystemReader *SystemReader `json:"-"`
	// OSDK calls back to the platform's per-invocation read-only query API (/objects/*/search, /aggregate).
	OSDK *OSDKClient `json:"-"`
}

// ActionFunc computes atomic edits from a validated ActionRequest without mutating external state.
type ActionFunc func(ctx context.Context, req *Request) ([]Edit, error)

// QueryFunc computes a read-only output from a validated QueryRequest.
type QueryFunc func(ctx context.Context, req *Request) (any, error)

// ManifestEntry advertises one registered function via GET /functions.
type ManifestEntry struct {
	Ref         string `json:"ref"`
	Kind        string `json:"kind"` // action | query
	Description string `json:"description,omitempty"`
}

// Options configures a standalone function runtime HTTP server.
type Options struct {
	Token          string
	MaxConcurrency int
	HTTPClient     *http.Client
}

type regEntry struct {
	kind         string
	desc         string
	action       ActionFunc
	query        QueryFunc
	transform    TransformFunc
	rawTransform RawParquetTransformFunc
}

// Server serves registered ActionFunc and QueryFunc handlers over the ontology runtime protocol.
type Server struct {
	opts   Options
	client *http.Client
	sem    chan struct{}

	mu   sync.RWMutex
	regs map[string]regEntry
}

// NewServer creates a new standalone pluggable function runtime server.
func NewServer(opts Options) *Server {
	c := opts.HTTPClient
	if c == nil {
		c = &http.Client{Timeout: 15 * time.Second}
	}
	s := &Server{
		opts:   opts,
		client: c,
		regs:   map[string]regEntry{},
	}
	if opts.MaxConcurrency > 0 {
		s.sem = make(chan struct{}, opts.MaxConcurrency)
	}
	return s
}

// RegisterAction registers a domain Action function by ref.
func (s *Server) RegisterAction(ref, description string, fn ActionFunc) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.regs["action:"+ref] = regEntry{kind: "action", desc: description, action: fn}
}

// RegisterQuery registers a domain read-only Query function by ref.
func (s *Server) RegisterQuery(ref, description string, fn QueryFunc) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.regs["query:"+ref] = regEntry{kind: "query", desc: description, query: fn}
}

// Manifest returns the sorted list of all registered functions.
func (s *Server) Manifest() []ManifestEntry {
	s.mu.RLock()
	defer s.mu.RUnlock()
	out := make([]ManifestEntry, 0, len(s.regs))
	for k, e := range s.regs {
		_, ref, _ := strings.Cut(k, ":")
		out = append(out, ManifestEntry{Ref: ref, Kind: e.kind, Description: e.desc})
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].Kind != out[j].Kind {
			return out[i].Kind < out[j].Kind
		}
		return out[i].Ref < out[j].Ref
	})
	return out
}

// Handler returns an http.Handler serving /healthz, /functions, POST /functions/{ref}, and POST /transforms/{ref}.
func (s *Server) Handler() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("/healthz", func(w http.ResponseWriter, _ *http.Request) {
		s.mu.RLock()
		var fns, xforms []string
		for k, e := range s.regs {
			_, ref, _ := strings.Cut(k, ":")
			if e.kind == "transform" {
				xforms = append(xforms, ref)
			} else {
				fns = append(fns, ref)
			}
		}
		s.mu.RUnlock()
		sort.Strings(fns)
		sort.Strings(xforms)
		writeJSON(w, http.StatusOK, map[string]any{
			"status":     "ok",
			"functions":  fns,
			"transforms": xforms,
		})
	})
	mux.HandleFunc("/functions", func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet {
			w.WriteHeader(http.StatusMethodNotAllowed)
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{
			"sdk":       "ontology-go/functionsdk/v1",
			"functions": s.Manifest(),
		})
	})
	mux.HandleFunc("/functions/", s.handleInvoke)
	mux.HandleFunc("/transforms/", s.handleTransform)
	return mux
}

func (s *Server) handleInvoke(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		w.WriteHeader(http.StatusMethodNotAllowed)
		return
	}
	if s.opts.Token != "" && r.Header.Get("Authorization") != "Bearer "+s.opts.Token {
		writeJSON(w, http.StatusUnauthorized, map[string]any{"errorCode": "UNAUTHORIZED", "message": "invalid runtime token"})
		return
	}
	if s.sem != nil {
		select {
		case s.sem <- struct{}{}:
			defer func() { <-s.sem }()
		default:
			writeJSON(w, http.StatusServiceUnavailable, map[string]any{"errorCode": "RUNTIME_BUSY", "message": "max concurrency reached"})
			return
		}
	}

	ref := strings.TrimPrefix(r.URL.Path, "/functions/")
	if ref == "" || strings.Contains(ref, "/") {
		writeJSON(w, http.StatusNotFound, map[string]any{"errorCode": "FUNCTION_NOT_FOUND", "message": "invalid function ref"})
		return
	}

	var wire struct {
		Ref        string               `json:"ref"`
		Kind       string               `json:"kind"`
		Ontology   string               `json:"ontology"`
		ScenarioID string               `json:"scenarioId"`
		Actor      Actor                `json:"actor"`
		Params     map[string]any       `json:"params"`
		Objects    map[string]*Object   `json:"objects"`
		Lists      map[string][]*Object `json:"lists"`
		ObjectSets map[string]any       `json:"objectSets"`
		Reader     *struct {
			URL       string `json:"url"`
			OSDKURL   string `json:"osdkUrl"`
			SystemURL string `json:"systemUrl"`
		} `json:"reader"`
	}
	dec := json.NewDecoder(io.LimitReader(r.Body, 16<<20))
	dec.UseNumber()
	if err := dec.Decode(&wire); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]any{"errorCode": "INVALID_REQUEST", "message": err.Error()})
		return
	}
	kind := wire.Kind
	if kind == "" {
		kind = "action"
	}
	s.mu.RLock()
	entry, ok := s.regs[kind+":"+ref]
	s.mu.RUnlock()
	if !ok {
		writeJSON(w, http.StatusNotFound, map[string]any{"errorCode": "FUNCTION_NOT_REGISTERED", "message": fmt.Sprintf("%s function %q is not registered", kind, ref)})
		return
	}

	req := &Request{
		Ref:        ref,
		Kind:       kind,
		Ontology:   wire.Ontology,
		ScenarioID: wire.ScenarioID,
		Actor:      wire.Actor,
		Params:     wire.Params,
		Objects:    wire.Objects,
		Lists:      wire.Lists,
		ObjectSets: wire.ObjectSets,
	}
	if req.Params == nil {
		req.Params = map[string]any{}
	}
	if req.Objects == nil {
		req.Objects = map[string]*Object{}
	}
	if req.Lists == nil {
		req.Lists = map[string][]*Object{}
	}
	if wire.Reader != nil {
		if wire.Reader.URL != "" {
			req.Reader = &Reader{baseURL: strings.TrimRight(wire.Reader.URL, "/"), http: s.client}
		}
		if wire.Reader.SystemURL != "" {
			req.SystemReader = &SystemReader{reader: Reader{baseURL: strings.TrimRight(wire.Reader.SystemURL, "/"), http: s.client}}
		}
		if wire.Reader.OSDKURL != "" {
			req.OSDK = &OSDKClient{baseURL: strings.TrimRight(wire.Reader.OSDKURL, "/"), ontology: wire.Ontology, http: s.client}
		}
	}

	if kind == "query" {
		out, err := entry.query(r.Context(), req)
		if err != nil {
			writeFuncErr(w, err)
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{"output": out})
		return
	}
	edits, err := entry.action(r.Context(), req)
	if err != nil {
		writeFuncErr(w, err)
		return
	}
	if edits == nil {
		edits = []Edit{}
	}
	writeJSON(w, http.StatusOK, map[string]any{"edits": edits})
}

func writeFuncErr(w http.ResponseWriter, err error) {
	var be *BusinessError
	if errors.As(err, &be) {
		st := be.Status
		if st == 0 {
			st = http.StatusUnprocessableEntity
		}
		writeJSON(w, st, map[string]any{"errorCode": be.Code, "message": be.Message})
		return
	}
	writeJSON(w, http.StatusUnprocessableEntity, map[string]any{"errorCode": "FUNCTION_REJECTED", "message": err.Error()})
}

func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}

// Reader calls back to the platform's scoped /get and /find endpoints.
type Reader struct {
	baseURL string
	http    *http.Client
}

// Get loads one object by type and primary key under the caller's OpenFGA permissions.
func (r *Reader) Get(ctx context.Context, objectType, pk string) (*Object, error) {
	if r == nil {
		return nil, fmt.Errorf("reader callback unavailable")
	}
	var obj Object
	code, raw, err := postJSON(ctx, r.http, r.baseURL+"/get", map[string]any{"type": objectType, "pk": pk})
	if err != nil {
		return nil, err
	}
	if code == http.StatusNotFound {
		return nil, nil
	}
	if code != http.StatusOK {
		return nil, fmt.Errorf("reader get HTTP %d: %s", code, string(raw))
	}
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.UseNumber()
	if err := dec.Decode(&obj); err != nil {
		return nil, err
	}
	if obj.PK == "" {
		return nil, nil
	}
	return &obj, nil
}

// Find returns the objects of objectType whose properties equal eq and that the caller may see, at most limit of them.
// Use FindUpTo to learn whether there are more. With a limit of 0 it returns all of them, or an error if there are more
// than 10000: use that for totals and for changes to every match.
func (r *Reader) Find(ctx context.Context, objectType string, eq map[string]any, limit int) ([]*Object, error) {
	objects, _, err := r.find(ctx, objectType, eq, limit)
	return objects, err
}

// FindUpTo is Find with a limit from 1 to 10000. hasMore says that further objects match, or that this could not be
// ruled out.
func (r *Reader) FindUpTo(ctx context.Context, objectType string, eq map[string]any, limit int) (objects []*Object, hasMore bool, err error) {
	if limit < 1 {
		return nil, false, fmt.Errorf("the limit is %d, want at least 1", limit)
	}
	return r.find(ctx, objectType, eq, limit)
}

func (r *Reader) find(ctx context.Context, objectType string, eq map[string]any, limit int) ([]*Object, bool, error) {
	if r == nil {
		return nil, false, fmt.Errorf("reader callback unavailable")
	}
	payload := map[string]any{"type": objectType}
	if len(eq) > 0 {
		payload["eq"] = eq
	}
	if limit > 0 {
		payload["limit"] = limit
	}
	code, raw, err := postJSON(ctx, r.http, r.baseURL+"/find", payload)
	if err != nil {
		return nil, false, err
	}
	if code != http.StatusOK {
		return nil, false, fmt.Errorf("reader find HTTP %d: %s", code, string(raw))
	}
	var out struct {
		Data    []*Object `json:"data"`
		Objects []*Object `json:"objects"`
		HasMore bool      `json:"hasMore"`
	}
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.UseNumber()
	if err := dec.Decode(&out); err != nil {
		return nil, false, err
	}
	if len(out.Data) > 0 {
		return out.Data, out.HasMore, nil
	}
	return out.Objects, out.HasMore, nil
}

// SearchRequest configures a POST /search callback with full Where filters, ordering, and pagination.
type SearchRequest struct {
	Type      string           `json:"type"`
	Where     map[string]any   `json:"where,omitempty"`
	OrderBy   []map[string]any `json:"orderBy,omitempty"`
	PageSize  int              `json:"pageSize,omitempty"`
	PageToken string           `json:"pageToken,omitempty"`
}

// SearchPage is one page of objects returned by Search or SearchAround callbacks.
type SearchPage struct {
	Data          []*Object `json:"data"`
	NextPageToken string    `json:"nextPageToken,omitempty"`
}

// SearchAroundHop represents one hop in a 1..3 hop graph traversal callback.
type SearchAroundHop struct {
	Link      string         `json:"link"`
	EdgeWhere map[string]any `json:"edgeWhere,omitempty"`
	Where     map[string]any `json:"where,omitempty"`
}

// SearchAroundRequest configures a POST /search-around callback (1..3 hops with optional edgeWhere).
type SearchAroundRequest struct {
	Type        string            `json:"type"`
	PK          string            `json:"pk,omitempty"`
	Where       map[string]any    `json:"where,omitempty"`
	Link        string            `json:"link,omitempty"`
	EdgeWhere   map[string]any    `json:"edgeWhere,omitempty"`
	Hops        []SearchAroundHop `json:"hops,omitempty"`
	TargetWhere map[string]any    `json:"targetWhere,omitempty"`
	OrderBy     []map[string]any  `json:"orderBy,omitempty"`
	PageSize    int               `json:"pageSize,omitempty"`
	PageToken   string            `json:"pageToken,omitempty"`
}

// AggregateRequest configures a server-side POST /aggregate callback.
type AggregateRequest struct {
	Type      string           `json:"type,omitempty"`
	ObjectSet map[string]any   `json:"objectSet,omitempty"`
	Where     map[string]any   `json:"where,omitempty"`
	GroupBy   []string         `json:"groupBy,omitempty"`
	Metrics   []map[string]any `json:"metrics,omitempty"`
	Limit     int              `json:"limit,omitempty"`
}

// AggregateResult is the server-side aggregation response.
type AggregateResult struct {
	Groups    []AggGroup `json:"groups"`
	Truncated bool       `json:"truncated,omitempty"`
}

// Search runs POST /search under the caller's permissions with full Where filtering, sorting, and pagination.
func (r *Reader) Search(ctx context.Context, req SearchRequest) (*SearchPage, error) {
	if r == nil {
		return nil, fmt.Errorf("reader callback unavailable")
	}
	code, raw, err := postJSON(ctx, r.http, r.baseURL+"/search", req)
	if err != nil {
		return nil, err
	}
	if code != http.StatusOK {
		return nil, fmt.Errorf("reader search HTTP %d: %s", code, string(raw))
	}
	var out SearchPage
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.UseNumber()
	if err := dec.Decode(&out); err != nil {
		return nil, err
	}
	return &out, nil
}

// SearchAround runs POST /search-around (1..3 hops with optional edgeWhere) under the caller's permissions.
func (r *Reader) SearchAround(ctx context.Context, req SearchAroundRequest) (*SearchPage, error) {
	if r == nil {
		return nil, fmt.Errorf("reader callback unavailable")
	}
	code, raw, err := postJSON(ctx, r.http, r.baseURL+"/search-around", req)
	if err != nil {
		return nil, err
	}
	if code != http.StatusOK {
		return nil, fmt.Errorf("reader search-around HTTP %d: %s", code, string(raw))
	}
	var out SearchPage
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.UseNumber()
	if err := dec.Decode(&out); err != nil {
		return nil, err
	}
	return &out, nil
}

// Aggregate runs server-side POST /aggregate (count/sum/avg/min/max/groupBy) under the caller's permissions.
func (r *Reader) Aggregate(ctx context.Context, req AggregateRequest) (*AggregateResult, error) {
	if r == nil {
		return nil, fmt.Errorf("reader callback unavailable")
	}
	code, raw, err := postJSON(ctx, r.http, r.baseURL+"/aggregate", req)
	if err != nil {
		return nil, err
	}
	if code != http.StatusOK {
		return nil, fmt.Errorf("reader aggregate HTTP %d: %s", code, string(raw))
	}
	var out AggregateResult
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.UseNumber()
	if err := dec.Decode(&out); err != nil {
		return nil, err
	}
	return &out, nil
}

// SystemReader reads the properties that the action type lists in function.systemReader, as the service account named
// there and whatever the caller may see. If a read is not complete, or fails for another reason, the whole action fails,
// whatever the function returns. Take care what of it ends up in edits and rejections: the caller sees those.
type SystemReader struct {
	reader Reader
}

// Get loads one object by type and primary key. It returns nil if there is none.
func (r *SystemReader) Get(ctx context.Context, objectType, pk string) (*Object, error) {
	if r == nil {
		return nil, errNoSystemReader
	}
	return r.reader.Get(ctx, objectType, pk)
}

// Find returns every object of objectType whose properties equal eq. More than 10000 are an error.
func (r *SystemReader) Find(ctx context.Context, objectType string, eq map[string]any) ([]*Object, error) {
	if r == nil {
		return nil, errNoSystemReader
	}
	return r.reader.Find(ctx, objectType, eq, 0)
}

// Search executes POST /system/search as the declared service account.
func (r *SystemReader) Search(ctx context.Context, req SearchRequest) (*SearchPage, error) {
	if r == nil {
		return nil, errNoSystemReader
	}
	return r.reader.Search(ctx, req)
}

// SearchAround executes POST /system/search-around (1..3 hops with edgeWhere) as the declared service account.
func (r *SystemReader) SearchAround(ctx context.Context, req SearchAroundRequest) (*SearchPage, error) {
	if r == nil {
		return nil, errNoSystemReader
	}
	return r.reader.SearchAround(ctx, req)
}

// Aggregate executes server-side POST /system/aggregate as the declared service account.
func (r *SystemReader) Aggregate(ctx context.Context, req AggregateRequest) (*AggregateResult, error) {
	if r == nil {
		return nil, errNoSystemReader
	}
	return r.reader.Aggregate(ctx, req)
}

var errNoSystemReader = errors.New("the action type declares no function.systemReader")

// CallWebhook invokes a declarative ontology webhook through the platform's host-governed egress proxy.
func (r *Reader) CallWebhook(ctx context.Context, webhookName string, payload map[string]any) (map[string]any, error) {
	if r == nil {
		return nil, fmt.Errorf("reader callback unavailable")
	}
	if payload == nil {
		payload = map[string]any{}
	}
	u := fmt.Sprintf("%s/webhooks/%s", r.baseURL, url.PathEscape(webhookName))
	code, raw, err := postJSON(ctx, r.http, u, payload)
	if err != nil {
		return nil, err
	}
	if code < 200 || code >= 300 {
		return nil, fmt.Errorf("webhook %s HTTP %d: %s", webhookName, code, string(raw))
	}
	var out map[string]any
	if len(raw) > 0 {
		dec := json.NewDecoder(bytes.NewReader(raw))
		dec.UseNumber()
		if err := dec.Decode(&out); err != nil {
			return nil, err
		}
	}
	return out, nil
}

// OSDKClient calls back to the platform's read-only OSDK query API (/objects/*/search, /aggregate).
type OSDKClient struct {
	baseURL  string
	ontology string
	http     *http.Client
}

// Search executes POST /api/v1/ontologies/{ont}/objects/{type}/search through the scoped OSDK proxy.
func (c *OSDKClient) Search(ctx context.Context, objectType string, body map[string]any) ([]*Object, error) {
	if c == nil {
		return nil, fmt.Errorf("osdk callback unavailable")
	}
	if body == nil {
		body = map[string]any{}
	}
	u := fmt.Sprintf("%s/api/v1/ontologies/%s/objects/%s/search", c.baseURL, url.PathEscape(c.ontology), url.PathEscape(objectType))
	code, raw, err := postJSON(ctx, c.http, u, body)
	if err != nil {
		return nil, err
	}
	if code != http.StatusOK {
		return nil, fmt.Errorf("osdk search HTTP %d: %s", code, string(raw))
	}
	var page struct {
		Data []struct {
			Type       string         `json:"type"`
			PK         string         `json:"pk"`
			Version    int64          `json:"version"`
			Properties map[string]any `json:"properties"`
		} `json:"data"`
	}
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.UseNumber()
	if err := dec.Decode(&page); err != nil {
		return nil, err
	}
	out := make([]*Object, 0, len(page.Data))
	for _, d := range page.Data {
		out = append(out, &Object{Type: d.Type, PK: d.PK, Version: d.Version, Props: d.Properties})
	}
	return out, nil
}

// AggGroup represents one aggregation bucket returned by POST /objects/{type}/aggregate.
type AggGroup struct {
	Group   map[string]any `json:"group,omitempty"`
	Metrics map[string]any `json:"metrics"`
}

// Get executes GET /api/v1/ontologies/{ont}/objects/{type}/{pk} through the scoped OSDK proxy.
func (c *OSDKClient) Get(ctx context.Context, objectType, pk string) (*Object, error) {
	if c == nil {
		return nil, fmt.Errorf("osdk callback unavailable")
	}
	u := fmt.Sprintf("%s/api/v1/ontologies/%s/objects/%s/%s", c.baseURL, url.PathEscape(c.ontology), url.PathEscape(objectType), url.PathEscape(pk))
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, u, nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("Accept", "application/json")
	resp, err := c.http.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode == http.StatusNotFound {
		return nil, nil
	}
	raw, err := io.ReadAll(io.LimitReader(resp.Body, 16<<20))
	if err != nil {
		return nil, err
	}
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("osdk get HTTP %d: %s", resp.StatusCode, string(raw))
	}
	var view struct {
		Type       string         `json:"type"`
		PK         string         `json:"pk"`
		Version    int64          `json:"version"`
		Properties map[string]any `json:"properties"`
	}
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.UseNumber()
	if err := dec.Decode(&view); err != nil {
		return nil, err
	}
	if view.PK == "" {
		return nil, nil
	}
	return &Object{Type: view.Type, PK: view.PK, Version: view.Version, Props: view.Properties}, nil
}

// Aggregate executes POST /api/v1/ontologies/{ont}/objects/{type}/aggregate through the scoped OSDK proxy.
func (c *OSDKClient) Aggregate(ctx context.Context, objectType string, body map[string]any) ([]AggGroup, error) {
	if c == nil {
		return nil, fmt.Errorf("osdk callback unavailable")
	}
	if body == nil {
		body = map[string]any{}
	}
	u := fmt.Sprintf("%s/api/v1/ontologies/%s/objects/%s/aggregate", c.baseURL, url.PathEscape(c.ontology), url.PathEscape(objectType))
	code, raw, err := postJSON(ctx, c.http, u, body)
	if err != nil {
		return nil, err
	}
	if code != http.StatusOK {
		return nil, fmt.Errorf("osdk aggregate HTTP %d: %s", code, string(raw))
	}
	var res struct {
		Groups []AggGroup `json:"groups"`
	}
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.UseNumber()
	if err := dec.Decode(&res); err != nil {
		return nil, err
	}
	return res.Groups, nil
}

// SearchAround executes POST /api/v1/ontologies/{ont}/objectSets/search for 1..3 hops with optional edgeWhere.
func (c *OSDKClient) SearchAround(ctx context.Context, req SearchAroundRequest) ([]*Object, error) {
	if c == nil {
		return nil, fmt.Errorf("osdk callback unavailable")
	}
	cur := map[string]any{"base": map[string]any{"objectType": req.Type}}
	if req.PK != "" || len(req.Where) > 0 {
		var w map[string]any
		if req.PK != "" {
			// Callers with a non-"id" PK should prefer Reader.SearchAround; OSDKClient passes where directly.
			if len(req.Where) > 0 {
				w = req.Where
			}
		} else {
			w = req.Where
		}
		if w != nil {
			cur = map[string]any{"filter": map[string]any{"from": cur, "where": w}}
		}
	}
	hops := req.Hops
	if len(hops) == 0 && req.Link != "" {
		hops = []SearchAroundHop{{Link: req.Link, EdgeWhere: req.EdgeWhere}}
	}
	for _, h := range hops {
		sa := map[string]any{"from": cur, "link": h.Link}
		if len(h.EdgeWhere) > 0 {
			sa["edgeWhere"] = h.EdgeWhere
		}
		cur = map[string]any{"searchAround": sa}
		if len(h.Where) > 0 {
			cur = map[string]any{"filter": map[string]any{"from": cur, "where": h.Where}}
		}
	}
	if len(req.TargetWhere) > 0 {
		cur = map[string]any{"filter": map[string]any{"from": cur, "where": req.TargetWhere}}
	}
	body := map[string]any{"objectSet": cur}
	if len(req.OrderBy) > 0 {
		body["orderBy"] = req.OrderBy
	}
	if req.PageSize > 0 {
		body["pageSize"] = req.PageSize
	}
	if req.PageToken != "" {
		body["pageToken"] = req.PageToken
	}
	u := fmt.Sprintf("%s/api/v1/ontologies/%s/objectSets/search", c.baseURL, url.PathEscape(c.ontology))
	code, raw, err := postJSON(ctx, c.http, u, body)
	if err != nil {
		return nil, err
	}
	if code != http.StatusOK {
		return nil, fmt.Errorf("osdk searchAround HTTP %d: %s", code, string(raw))
	}
	var page struct {
		Data []struct {
			Type       string         `json:"type"`
			PK         string         `json:"pk"`
			Version    int64          `json:"version"`
			Properties map[string]any `json:"properties"`
		} `json:"data"`
	}
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.UseNumber()
	if err := dec.Decode(&page); err != nil {
		return nil, err
	}
	out := make([]*Object, 0, len(page.Data))
	for _, d := range page.Data {
		out = append(out, &Object{Type: d.Type, PK: d.PK, Version: d.Version, Props: d.Properties})
	}
	return out, nil
}

func postJSON(ctx context.Context, client *http.Client, targetURL string, body any) (int, []byte, error) {
	b, err := json.Marshal(body)
	if err != nil {
		return 0, nil, err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, targetURL, bytes.NewReader(b))
	if err != nil {
		return 0, nil, err
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "application/json")
	resp, err := client.Do(req)
	if err != nil {
		return 0, nil, err
	}
	defer resp.Body.Close()
	raw, err := io.ReadAll(io.LimitReader(resp.Body, 16<<20))
	return resp.StatusCode, raw, err
}

// Helpers for decoding typed values from JSON-number-decoded maps.

func StringVal(m map[string]any, key string) string {
	if m == nil {
		return ""
	}
	v, _ := m[key].(string)
	return v
}

func BoolVal(m map[string]any, key string) bool {
	if m == nil {
		return false
	}
	v, _ := m[key].(bool)
	return v
}

func FloatVal(m map[string]any, key string) float64 {
	if m == nil {
		return 0
	}
	switch x := m[key].(type) {
	case json.Number:
		f, _ := x.Float64()
		return f
	case float64:
		return x
	case int64:
		return float64(x)
	case int:
		return float64(x)
	default:
		return 0
	}
}

func Int64Val(m map[string]any, key string) int64 {
	if m == nil {
		return 0
	}
	switch x := m[key].(type) {
	case json.Number:
		i, err := x.Int64()
		if err == nil {
			return i
		}
		f, _ := x.Float64()
		return int64(f)
	case int64:
		return x
	case int:
		return int64(x)
	case float64:
		return int64(x)
	default:
		return 0
	}
}

// Ptr returns a pointer to v (useful for Edit.ExpectedVersion).
func Ptr[T any](v T) *T { return &v }
