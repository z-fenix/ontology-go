package graphqlgw

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"mime"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"time"

	gql "github.com/graphql-go/graphql"
	"github.com/graphql-go/graphql/language/ast"
	"github.com/graphql-go/graphql/language/parser"

	"github.com/acme/ontology/internal/auth"
	"github.com/acme/ontology/internal/omsclient"
	"github.com/acme/ontology/internal/platform/apperr"
	"github.com/acme/ontology/internal/spec"
	"github.com/acme/ontology/internal/tenant"
)

// OntologySource returns the active compiled ontology (satisfied by *omsclient.Cache).
type OntologySource interface {
	Active(ctx context.Context) (*spec.CompiledOntology, error)
}

// Limits bound the work one request can cause. Zero values mean the defaults.
type Limits struct {
	// MaxDepth is the deepest field nesting (default 10). Introspection fields are not counted.
	MaxDepth int
	// MaxComplexity bounds the estimated number of resolved fields (default 5000): every field
	// costs 1, and the selections under a list field are multiplied by its pageSize.
	MaxComplexity int
	// DefaultPageSize is used for list fields without a pageSize argument (default 20).
	DefaultPageSize int
	// MaxBody is the largest request body in bytes (default 1 MiB).
	MaxBody int64
	// DisableIntrospection rejects __schema and __type queries.
	DisableIntrospection bool
	// SubscriptionReauthInterval controls how often active GraphQL SSE subscriptions
	// re-verify the caller's token via Gateway.Auth (default 5s).
	SubscriptionReauthInterval time.Duration
	// SubscriptionKeepAlive is the interval of SSE comment lines on active subscriptions (default 20s).
	SubscriptionKeepAlive time.Duration
}

func (l Limits) withDefaults() Limits {
	if l.MaxDepth <= 0 {
		l.MaxDepth = 10
	}
	if l.MaxComplexity <= 0 {
		l.MaxComplexity = 5000
	}
	if l.DefaultPageSize <= 0 {
		l.DefaultPageSize = 20
	}
	if l.MaxBody <= 0 {
		l.MaxBody = 1 << 20
	}
	return l
}

// Gateway serves POST /graphql (and GET /graphql for queries), as well as
// /api/v1/ontologies/{ont}/graphql when multi-ontology hosting is enabled.
type Gateway struct {
	Ontologies OntologySource
	Backend    Backend
	// BackendFor, when set, resolves the Backend for a specific ontology apiName.
	BackendFor func(ontology string) Backend
	// Auth, when set, rejects unauthenticated requests before any backend call. The backends
	// authenticate and authorize every call again with the forwarded credentials.
	Auth   auth.Authenticator
	Limits Limits

	mu     sync.Mutex
	cached map[string]*built
}

// forwardedHeaders carry the caller's identity, tenant org, markings, consistency preference, branch, asOf timestamp, resume cursor, and scenario overlay ID to the backends.
var forwardedHeaders = []string{"Authorization", "X-Actor", "X-Org-Id", "X-Actor-Kind", "X-On-Behalf-Of", "X-Actor-Groups", "X-Actor-Roles", "X-Actor-Clearance", "X-Actor-Markings", "X-Onto-Consistency", "X-Onto-Scenario", "X-Onto-Branch", "X-Onto-Purpose", "X-Emergency-Session-Id", "X-Onto-As-Of", "Last-Event-ID"}

// Routes mounts /graphql, /api/v1/ontologies/{ont}/graphql, and /healthz.
func (g *Gateway) Routes() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("/healthz", func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusOK) })
	mux.HandleFunc("/graphql", g.serve)
	mux.HandleFunc("/api/v1/ontologies/", func(w http.ResponseWriter, r *http.Request) {
		rest := strings.TrimPrefix(r.URL.Path, "/api/v1/ontologies/")
		parts := strings.Split(rest, "/")
		if len(parts) == 2 && parts[0] != "" && parts[1] == "graphql" {
			r = r.WithContext(omsclient.WithOntology(r.Context(), parts[0]))
			g.serve(w, r)
			return
		}
		http.NotFound(w, r)
	})
	return mux
}

// schemaFor returns the schema of ont, rebuilding it when the ontology changed.
func (g *Gateway) schemaFor(ont *spec.CompiledOntology) (*built, error) {
	key := ont.APIName + "/" + ont.Checksum + "/" + strconv.FormatInt(ont.Version, 10)
	g.mu.Lock()
	defer g.mu.Unlock()
	if g.cached == nil {
		g.cached = map[string]*built{}
	}
	if b, ok := g.cached[key]; ok {
		return b, nil
	}
	be := g.Backend
	if g.BackendFor != nil {
		be = g.BackendFor(ont.APIName)
	}
	b, err := buildSchema(ont, be, g.Limits.withDefaults().DefaultPageSize)
	if err != nil {
		return nil, err
	}
	// Evict superseded schema versions for this ontology so the cache stays bounded.
	prefix := ont.APIName + "/"
	for k := range g.cached {
		if strings.HasPrefix(k, prefix) {
			delete(g.cached, k)
		}
	}
	g.cached[key] = b
	return b, nil
}

type request struct {
	Query         string         `json:"query"`
	Variables     map[string]any `json:"variables"`
	OperationName string         `json:"operationName"`
}

type gqlErr struct {
	Message    string         `json:"message"`
	Extensions map[string]any `json:"extensions,omitempty"`
}

func writeErrors(w http.ResponseWriter, status int, code, format string, args ...any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(map[string]any{"errors": []gqlErr{{
		Message: fmt.Sprintf(format, args...), Extensions: map[string]any{"code": code}}}})
}

func (g *Gateway) serve(w http.ResponseWriter, r *http.Request) {
	lim := g.Limits.withDefaults()
	var req request
	switch r.Method {
	case http.MethodPost:
		// Only JSON bodies: a form post from another site cannot reach the resolvers (CSRF).
		mt, _, _ := mime.ParseMediaType(r.Header.Get("Content-Type"))
		if mt != "application/json" && mt != "application/graphql-response+json" {
			writeErrors(w, http.StatusUnsupportedMediaType, "UNSUPPORTED_MEDIA_TYPE", "Content-Type must be application/json")
			return
		}
		body, err := io.ReadAll(http.MaxBytesReader(w, r.Body, lim.MaxBody))
		if err != nil {
			writeErrors(w, http.StatusRequestEntityTooLarge, "BODY_TOO_LARGE", "the request body exceeds %d bytes", lim.MaxBody)
			return
		}
		if err := json.Unmarshal(body, &req); err != nil {
			writeErrors(w, http.StatusBadRequest, "INVALID_BODY", "invalid JSON body: %v", err)
			return
		}
	case http.MethodGet:
		q := r.URL.Query()
		req.Query, req.OperationName = q.Get("query"), q.Get("operationName")
		if v := q.Get("variables"); v != "" {
			if err := json.Unmarshal([]byte(v), &req.Variables); err != nil {
				writeErrors(w, http.StatusBadRequest, "INVALID_VARIABLES", "variables must be a JSON object")
				return
			}
		}
	default:
		w.Header().Set("Allow", "GET, POST")
		writeErrors(w, http.StatusMethodNotAllowed, "METHOD_NOT_ALLOWED", "use POST (or GET for queries)")
		return
	}
	if strings.TrimSpace(req.Query) == "" {
		writeErrors(w, http.StatusBadRequest, "QUERY_REQUIRED", "query is required")
		return
	}

	ctx := r.Context()
	var p auth.Principal
	if g.Auth != nil {
		var err error
		p, err = g.Auth.Authenticate(r)
		if ae := apperr.As(err); err != nil && ae.HTTPStatus == http.StatusForbidden { // signed in, but the token does not cover this
			writeErrors(w, ae.HTTPStatus, ae.Code, "%s", ae.Message)
			return
		}
		if err != nil {
			w.Header().Set("WWW-Authenticate", `Bearer realm="ontology-graphql"`)
			writeErrors(w, http.StatusUnauthorized, "UNAUTHENTICATED", "authentication required")
			return
		}
		if p.OrgID != "" {
			ctx = tenant.WithOrg(ctx, p.OrgID)
		}
	} else if rawOrg := strings.TrimSpace(r.Header.Get(tenant.OrgHeader)); rawOrg != "" {
		if orgID, err := tenant.NormalizeOrgID(rawOrg); err == nil {
			ctx = tenant.WithOrg(ctx, orgID)
		}
	}

	doc, err := parser.Parse(parser.ParseParams{Source: req.Query})
	if err != nil {
		writeErrors(w, http.StatusBadRequest, "GRAPHQL_PARSE_FAILED", "%v", err)
		return
	}
	if omsclient.OntologyFromContext(ctx) == "" {
		if hOnt := strings.TrimSpace(r.Header.Get("X-Onto-Ontology")); hOnt != "" {
			ctx = omsclient.WithOntology(ctx, hOnt)
		} else if qOnt := strings.TrimSpace(r.URL.Query().Get("ontology")); qOnt != "" {
			ctx = omsclient.WithOntology(ctx, qOnt)
		}
	}
	ont, err := g.Ontologies.Active(ctx)
	if err != nil {
		slog.ErrorContext(r.Context(), "graphql: ontology unavailable", "err", err)
		writeErrors(w, http.StatusServiceUnavailable, "ONTOLOGY_UNAVAILABLE", "the ontology is not available")
		return
	}
	if !p.MayUseOntology(ont.APIName) {
		writeErrors(w, http.StatusForbidden, "ONTOLOGY_NOT_ALLOWED", "this token may not be used for ontology %q", ont.APIName)
		return
	}
	b, err := g.schemaFor(ont)
	if err != nil {
		slog.ErrorContext(r.Context(), "graphql: schema generation failed", "err", err)
		writeErrors(w, http.StatusInternalServerError, "SCHEMA_UNAVAILABLE", "cannot build the GraphQL schema: %v", err)
		return
	}
	a := analyze(doc, req.Variables, b.listFields, lim)
	switch {
	case r.Method == http.MethodGet && a.mutation:
		writeErrors(w, http.StatusMethodNotAllowed, "MUTATION_OVER_GET", "mutations need POST")
		return
	case a.introspection && lim.DisableIntrospection:
		writeErrors(w, http.StatusBadRequest, "INTROSPECTION_DISABLED", "introspection is disabled")
		return
	case a.depth > lim.MaxDepth:
		writeErrors(w, http.StatusBadRequest, "QUERY_TOO_DEEP", "query depth %d exceeds %d", a.depth, lim.MaxDepth)
		return
	case a.cost > lim.MaxComplexity:
		writeErrors(w, http.StatusBadRequest, "QUERY_TOO_COMPLEX", "estimated cost %d exceeds %d (lower pageSize or select fewer nested fields)",
			a.cost, lim.MaxComplexity)
		return
	}

	h := http.Header{}
	for _, k := range forwardedHeaders {
		if v := r.Header.Get(k); v != "" {
			h.Set(k, v)
		}
	}
	h.Set("X-Onto-Channel", "graphql")
	if op := selectedOperation(doc, req.OperationName); op != nil && op.Operation == ast.OperationTypeSubscription {
		g.serveSubscriptionSSE(w, r, b, req, doc, p, h)
		return
	}
	res := gql.Do(gql.Params{
		Schema:         b.schema,
		RequestString:  req.Query,
		VariableValues: req.Variables,
		OperationName:  req.OperationName,
		Context:        withHeaders(r.Context(), h),
	})
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(res)
}

func selectedOperation(doc *ast.Document, opName string) *ast.OperationDefinition {
	if doc == nil {
		return nil
	}
	var first *ast.OperationDefinition
	count := 0
	for _, d := range doc.Definitions {
		op, ok := d.(*ast.OperationDefinition)
		if !ok {
			continue
		}
		if opName != "" {
			if op.Name != nil && op.Name.Value == opName {
				return op
			}
			continue
		}
		count++
		if first == nil {
			first = op
		}
	}
	if opName == "" && count == 1 {
		return first
	}
	return nil
}

// serveSubscriptionSSE streams GraphQL Subscription operations over W3C GraphQL-over-SSE
// (distinct connections mode: event: next + event: complete) and re-verifies caller auth periodically.
func (g *Gateway) serveSubscriptionSSE(w http.ResponseWriter, r *http.Request, b *built, req request, doc *ast.Document, p auth.Principal, h http.Header) {
	vr := gql.ValidateDocument(&b.schema, doc, nil)
	if !vr.IsValid {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusBadRequest)
		_ = json.NewEncoder(w).Encode(&gql.Result{Errors: vr.Errors})
		return
	}
	subCtx, cancel := context.WithCancel(r.Context())
	defer cancel()

	var authCloseMu sync.Mutex
	var authCloseErr *gqlErr
	if g.Auth != nil {
		interval := g.Limits.SubscriptionReauthInterval
		if interval <= 0 {
			interval = 5 * time.Second
		}
		go func() {
			t := time.NewTicker(interval)
			defer t.Stop()
			for {
				select {
				case <-subCtx.Done():
					return
				case <-t.C:
					nowP, err := g.Auth.Authenticate(r.WithContext(subCtx))
					if err == nil && (nowP.ID != p.ID || nowP.OrgID != p.OrgID) {
						err = apperr.New(http.StatusUnauthorized, "UNAUTHENTICATED", "credential identity changed")
					}
					if err != nil {
						code, msg, status := "UNAUTHENTICATED", err.Error(), http.StatusUnauthorized
						if ae := apperr.As(err); ae != nil {
							code, msg, status = ae.Code, ae.Message, ae.HTTPStatus
						}
						authCloseMu.Lock()
						authCloseErr = &gqlErr{
							Message:    msg,
							Extensions: map[string]any{"code": code, "status": status},
						}
						authCloseMu.Unlock()
						cancel()
						return
					}
				}
			}
		}()
	}

	flusher, ok := w.(http.Flusher)
	if !ok {
		writeErrors(w, http.StatusInternalServerError, "STREAMING_UNSUPPORTED", "streaming not supported")
		return
	}

	hooks := &subHooks{ready: make(chan struct{})}
	resCh := gql.Subscribe(gql.Params{
		Schema:         b.schema,
		RequestString:  req.Query,
		VariableValues: req.Variables,
		OperationName:  req.OperationName,
		Context:        withSubHooks(withHeaders(subCtx, h), hooks),
	})

	startSSE := func() {
		w.Header().Set("Content-Type", "text/event-stream; charset=utf-8")
		w.Header().Set("Cache-Control", "no-cache")
		w.Header().Set("Connection", "keep-alive")
		w.Header().Set("X-Accel-Buffering", "no")
		w.WriteHeader(http.StatusOK)
		_, _ = fmt.Fprint(w, ": ready\n\n")
		flusher.Flush()
	}
	writeNext := func(payload any) bool {
		raw, err := json.Marshal(payload)
		if err != nil {
			return false
		}
		if _, err := fmt.Fprintf(w, "event: next\ndata: %s\n\n", raw); err != nil {
			return false
		}
		flusher.Flush()
		return true
	}

	var firstResult *gql.Result
	var hasFirst bool
	select {
	case <-hooks.ready:
		startSSE()
	case first, more := <-resCh:
		select {
		case <-hooks.ready:
			startSSE()
			if more && first != nil {
				firstResult = first
				hasFirst = true
			}
		default:
			w.Header().Set("Content-Type", "application/json")
			if more && first != nil {
				_ = json.NewEncoder(w).Encode(first)
			} else {
				_ = json.NewEncoder(w).Encode(map[string]any{"errors": []gqlErr{{
					Message: "subscription closed before start", Extensions: map[string]any{"code": "SUBSCRIPTION_FAILED"}}}})
			}
			return
		}
	case <-subCtx.Done():
		authCloseMu.Lock()
		ce := authCloseErr
		authCloseMu.Unlock()
		if r.Context().Err() == nil && ce != nil {
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusUnauthorized)
			_ = json.NewEncoder(w).Encode(map[string]any{"errors": []gqlErr{*ce}})
		}
		return
	}

	if hasFirst {
		if !writeNext(firstResult) {
			return
		}
	}
	interval := g.Limits.SubscriptionKeepAlive
	if interval <= 0 {
		interval = 20 * time.Second
	}
	keepAlive := time.NewTicker(interval)
	defer keepAlive.Stop()
	for open := true; open; {
		select {
		case res, more := <-resCh:
			if open = more; res != nil && !writeNext(res) {
				return
			}
		case <-keepAlive.C: // proxies close a connection on which nothing arrives, often after 60 seconds
			if _, err := fmt.Fprint(w, ": keepalive\n\n"); err != nil {
				return
			}
			flusher.Flush()
		}
	}
	authCloseMu.Lock()
	ce := authCloseErr
	authCloseMu.Unlock()
	if r.Context().Err() == nil && ce != nil {
		_ = writeNext(map[string]any{"errors": []gqlErr{*ce}})
	}
	_, _ = fmt.Fprint(w, "event: complete\ndata: \n\n")
	flusher.Flush()
}

// analysis is the static cost estimate of a document.
type analysis struct {
	depth         int
	cost          int
	mutation      bool
	introspection bool
}

type analyzer struct {
	fragments  map[string]*ast.FragmentDefinition
	vars       map[string]any
	listFields map[string]bool
	defPage    int
	res        *analysis
}

// analyze estimates depth and cost of every operation in doc (the worst one counts).
func analyze(doc *ast.Document, vars map[string]any, listFields map[string]bool, lim Limits) analysis {
	res := &analysis{}
	a := &analyzer{fragments: map[string]*ast.FragmentDefinition{}, vars: vars, listFields: listFields, defPage: lim.DefaultPageSize, res: res}
	for _, d := range doc.Definitions {
		if f, ok := d.(*ast.FragmentDefinition); ok && f.Name != nil {
			a.fragments[f.Name.Value] = f
		}
	}
	for _, d := range doc.Definitions {
		op, ok := d.(*ast.OperationDefinition)
		if !ok {
			continue
		}
		if op.Operation == ast.OperationTypeMutation {
			res.mutation = true
		}
		depth, cost := a.selections(op.SelectionSet, 0, map[string]bool{})
		res.depth = max(res.depth, depth)
		res.cost = max(res.cost, cost)
	}
	return *res
}

func (a *analyzer) pageSize(f *ast.Field) int {
	for _, arg := range f.Arguments {
		if arg.Name == nil || arg.Name.Value != "pageSize" {
			continue
		}
		switch v := arg.Value.(type) {
		case *ast.IntValue:
			if n, err := strconv.Atoi(v.Value); err == nil && n > 0 {
				return n
			}
		case *ast.Variable:
			if v.Name != nil {
				if n, ok := a.vars[v.Name.Value].(float64); ok && n > 0 {
					return int(n)
				}
			}
		}
	}
	return a.defPage
}

// selections returns the maximum depth reached and the cost of a selection set at depth.
func (a *analyzer) selections(ss *ast.SelectionSet, depth int, visiting map[string]bool) (int, int) {
	if ss == nil {
		return depth, 0
	}
	maxDepth, cost := depth, 0
	for _, sel := range ss.Selections {
		switch s := sel.(type) {
		case *ast.Field:
			if s.Name == nil {
				continue
			}
			if strings.HasPrefix(s.Name.Value, "__") {
				if s.Name.Value != "__typename" {
					a.res.introspection = true
				}
				continue // introspection reads the schema only
			}
			d, c := a.selections(s.SelectionSet, depth+1, visiting)
			mult := 1
			if a.listFields[s.Name.Value] {
				mult = a.pageSize(s)
			}
			cost += 1 + mult*c
			maxDepth = max(maxDepth, d)
		case *ast.InlineFragment:
			d, c := a.selections(s.SelectionSet, depth, visiting)
			cost += c
			maxDepth = max(maxDepth, d)
		case *ast.FragmentSpread:
			if s.Name == nil || visiting[s.Name.Value] {
				continue // a fragment cycle is rejected by validation anyway
			}
			f := a.fragments[s.Name.Value]
			if f == nil {
				continue
			}
			visiting[s.Name.Value] = true
			d, c := a.selections(f.SelectionSet, depth, visiting)
			delete(visiting, s.Name.Value)
			cost += c
			maxDepth = max(maxDepth, d)
		}
	}
	return maxDepth, cost
}
