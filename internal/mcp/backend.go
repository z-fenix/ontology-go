package mcp

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/acme/ontology/internal/platform/obs"
)

// forwardedHeaders carry the caller's identity and read/sandbox context to the backend services,
// which perform all authentication and authorization. Authorization holds an OIDC bearer token in
// production; the X-Actor headers are honored only by backends running with ONTO_AUTH_DEV_HEADERS.
var forwardedHeaders = []string{
	"Authorization",
	"X-Actor",
	"X-Org-Id",
	"X-Actor-Kind",
	"X-On-Behalf-Of",
	"X-Actor-Groups",
	"X-Actor-Roles",
	"X-Actor-Clearance",
	"X-Actor-Markings",
	"X-Onto-Scenario",
	"X-Onto-Branch",
	"X-Onto-Purpose",
	"X-Emergency-Session-Id",
	"X-Onto-Consistency",
	"X-Onto-As-Of",
	"X-Onto-Client",
}

// Backend calls query-service and action-service on behalf of the MCP caller.
type Backend struct {
	QueryURL  string
	ActionURL string
	AgentURL  string
	Ontology  string
	HTTP      *http.Client
	// Exchange, when set, replaces the caller's bearer token with one issued for the backends
	// (RFC 8693). Without it the caller's Authorization header is forwarded as is, which is only
	// correct when the backends accept the token's audience (development, or one shared audience).
	Exchange *TokenExchange
}

// BackendError is a non-2xx response from a backend service.
type BackendError struct {
	Status  int
	Code    string
	Message string
	Details map[string]any
}

func (e *BackendError) Error() string {
	if e.Code != "" {
		return fmt.Sprintf("%s (%d): %s", e.Code, e.Status, e.Message)
	}
	return fmt.Sprintf("backend returned %d: %s", e.Status, e.Message)
}

func (b *Backend) call(ctx context.Context, from http.Header, method, base, path string, body any, extra map[string]string) (map[string]any, error) {
	var rdr io.Reader
	if body != nil {
		raw, err := json.Marshal(body)
		if err != nil {
			return nil, err
		}
		rdr = bytes.NewReader(raw)
	}
	req, err := http.NewRequestWithContext(ctx, method, strings.TrimRight(base, "/")+path, rdr)
	if err != nil {
		return nil, err
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("X-Onto-Channel", "mcp")
	for _, h := range forwardedHeaders {
		if v := from.Get(h); v != "" {
			req.Header.Set(h, v)
		}
	}
	if req.Header.Get("X-Onto-Client") == "" {
		req.Header.Set("X-Onto-Client", "mcp/ontology-mcp")
	}
	if b.Exchange != nil {
		if tok := bearerToken(from.Get("Authorization")); tok != "" {
			backendToken, err := b.Exchange.Exchange(ctx, tok)
			if err != nil {
				return nil, &BackendError{Status: http.StatusUnauthorized, Code: "TOKEN_EXCHANGE_FAILED", Message: err.Error()}
			}
			req.Header.Set("Authorization", "Bearer "+backendToken)
		}
	}
	for k, v := range extra {
		req.Header.Set(k, v)
	}
	client := b.HTTP
	if client == nil {
		client = obs.Client(30 * time.Second)
	}
	resp, err := client.Do(req)
	if err != nil {
		return nil, fmt.Errorf("backend unavailable: %w", err)
	}
	defer resp.Body.Close()
	raw, _ := io.ReadAll(io.LimitReader(resp.Body, 8<<20))
	var out map[string]any
	_ = json.Unmarshal(raw, &out)
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		be := &BackendError{Status: resp.StatusCode, Message: strings.TrimSpace(string(raw))}
		if out != nil {
			be.Code, _ = out["errorCode"].(string)
			if m, ok := out["message"].(string); ok {
				be.Message = m
			}
			be.Details, _ = out["details"].(map[string]any)
		}
		return nil, be
	}
	if out == nil {
		out = map[string]any{}
	}
	return out, nil
}

func (b *Backend) objectsPath(parts ...string) string {
	p := "/api/v1/ontologies/" + url.PathEscape(b.Ontology) + "/objects"
	for _, s := range parts {
		p += "/" + url.PathEscape(s)
	}
	return p
}

func (b *Backend) interfacesPath(parts ...string) string {
	p := "/api/v1/ontologies/" + url.PathEscape(b.Ontology) + "/interfaces"
	for _, s := range parts {
		p += "/" + url.PathEscape(s)
	}
	return p
}

func (b *Backend) objectSetsPath(parts ...string) string {
	p := "/api/v1/ontologies/" + url.PathEscape(b.Ontology) + "/objectSets"
	for _, s := range parts {
		p += "/" + url.PathEscape(s)
	}
	return p
}

func (b *Backend) savedObjectSetsPath(parts ...string) string {
	p := "/api/v1/ontologies/" + url.PathEscape(b.Ontology) + "/savedObjectSets"
	for _, s := range parts {
		p += "/" + url.PathEscape(s)
	}
	return p
}

func (b *Backend) actionRunsPath(parts ...string) string {
	p := "/api/v1/ontologies/" + url.PathEscape(b.Ontology) + "/actionRuns"
	for _, s := range parts {
		p += "/" + url.PathEscape(s)
	}
	return p
}

func (b *Backend) actionPath(action, op string) string {
	return "/api/v1/ontologies/" + url.PathEscape(b.Ontology) + "/actions/" + url.PathEscape(action) + "/" + op
}

func (b *Backend) functionPath(fn string) string {
	return "/api/v1/ontologies/" + url.PathEscape(b.Ontology) + "/functions/" + url.PathEscape(fn) + "/execute"
}

func (b *Backend) scenariosPath(parts ...string) string {
	p := "/api/v1/ontologies/" + url.PathEscape(b.Ontology) + "/scenarios"
	for _, s := range parts {
		p += "/" + url.PathEscape(s)
	}
	return p
}

func (b *Backend) attachmentsPath(parts ...string) string {
	p := "/api/v1/ontologies/" + url.PathEscape(b.Ontology) + "/attachments"
	for _, s := range parts {
		p += "/" + url.PathEscape(s)
	}
	return p
}

// GetObject reads one object.
func (b *Backend) GetObject(ctx context.Context, h http.Header, typ, pk string) (map[string]any, error) {
	return b.call(ctx, h, http.MethodGet, b.QueryURL, b.objectsPath(typ, pk), nil, nil)
}

// GetObjectAt reads one object, optionally at a historical RFC 3339 point-in-time asOf timestamp.
func (b *Backend) GetObjectAt(ctx context.Context, h http.Header, typ, pk, asOf string) (map[string]any, error) {
	if strings.TrimSpace(asOf) == "" {
		return b.GetObject(ctx, h, typ, pk)
	}
	p := b.objectsPath(typ, pk) + "?asOf=" + url.QueryEscape(strings.TrimSpace(asOf))
	return b.call(ctx, h, http.MethodGet, b.QueryURL, p, nil, nil)
}

// Links follows a link from an object.
func (b *Backend) Links(ctx context.Context, h http.Header, typ, pk, link string, pageSize int) (map[string]any, error) {
	return b.LinksAt(ctx, h, typ, pk, link, pageSize, "")
}

// LinksAt follows a link from an object, optionally at a historical RFC 3339 point-in-time asOf timestamp.
func (b *Backend) LinksAt(ctx context.Context, h http.Header, typ, pk, link string, pageSize int, asOf string) (map[string]any, error) {
	p := b.objectsPath(typ, pk, "links", link)
	q := url.Values{}
	if pageSize > 0 {
		q.Set("pageSize", fmt.Sprintf("%d", pageSize))
	}
	if strings.TrimSpace(asOf) != "" {
		q.Set("asOf", strings.TrimSpace(asOf))
	}
	if enc := q.Encode(); enc != "" {
		p += "?" + enc
	}
	return b.call(ctx, h, http.MethodGet, b.QueryURL, p, nil, nil)
}

// Search runs an object-set search; body follows the query-service request format.
func (b *Backend) Search(ctx context.Context, h http.Header, typ string, body map[string]any) (map[string]any, error) {
	return b.call(ctx, h, http.MethodPost, b.QueryURL, b.objectsPath(typ, "search"), body, nil)
}

// Aggregate runs an aggregation.
func (b *Backend) Aggregate(ctx context.Context, h http.Header, typ string, body map[string]any) (map[string]any, error) {
	return b.call(ctx, h, http.MethodPost, b.QueryURL, b.objectsPath(typ, "aggregate"), body, nil)
}

// TextSearch runs a full-text search over search.textFields (Spec 4.2).
func (b *Backend) TextSearch(ctx context.Context, h http.Header, typ string, body map[string]any) (map[string]any, error) {
	return b.call(ctx, h, http.MethodPost, b.QueryURL, b.objectsPath(typ, "search", "text"), body, nil)
}

// SemanticSearch runs a vector (k-NN) search (Spec 4.2).
func (b *Backend) SemanticSearch(ctx context.Context, h http.Header, typ string, body map[string]any) (map[string]any, error) {
	return b.call(ctx, h, http.MethodPost, b.QueryURL, b.objectsPath(typ, "search", "semantic"), body, nil)
}

// HybridSearch runs a combined BM25 + vector k-NN search fused via RRF.
func (b *Backend) HybridSearch(ctx context.Context, h http.Header, typ string, body map[string]any) (map[string]any, error) {
	return b.call(ctx, h, http.MethodPost, b.QueryURL, b.objectsPath(typ, "search", "hybrid"), body, nil)
}

// GetObjectProvenance returns cell-level write provenance per readable property (omits redacted, cell-masked, and Cipher fields).
func (b *Backend) GetObjectProvenance(ctx context.Context, h http.Header, typ, pk string) (map[string]any, error) {
	return b.call(ctx, h, http.MethodGet, b.QueryURL, b.objectsPath(typ, pk, "provenance"), nil, nil)
}

// MultiObjectHybridSearch executes cross-type or interface-scoped polymorphic hybrid search.
func (b *Backend) MultiObjectHybridSearch(ctx context.Context, h http.Header, body map[string]any) (map[string]any, error) {
	return b.call(ctx, h, http.MethodPost, b.QueryURL, b.objectsPath("search", "hybrid"), body, nil)
}

// InterfaceTextSearch runs polymorphic BM25 text search across concrete types implementing iface.
func (b *Backend) InterfaceTextSearch(ctx context.Context, h http.Header, iface string, body map[string]any) (map[string]any, error) {
	return b.call(ctx, h, http.MethodPost, b.QueryURL, b.interfacesPath(iface, "search", "text"), body, nil)
}

// InterfaceSemanticSearch runs polymorphic k-NN vector search across concrete types implementing iface.
func (b *Backend) InterfaceSemanticSearch(ctx context.Context, h http.Header, iface string, body map[string]any) (map[string]any, error) {
	return b.call(ctx, h, http.MethodPost, b.QueryURL, b.interfacesPath(iface, "search", "semantic"), body, nil)
}

// InterfaceHybridSearch runs polymorphic BM25 + k-NN hybrid RRF search across concrete types implementing iface.
func (b *Backend) InterfaceHybridSearch(ctx context.Context, h http.Header, iface string, body map[string]any) (map[string]any, error) {
	return b.call(ctx, h, http.MethodPost, b.QueryURL, b.interfacesPath(iface, "search", "hybrid"), body, nil)
}

// ScanDuplicates triggers a SQL-blocked incremental duplicate scan for typ.
func (b *Backend) ScanDuplicates(ctx context.Context, h http.Header, typ string, body map[string]any) (map[string]any, error) {
	return b.call(ctx, h, http.MethodPost, b.QueryURL, b.objectsPath(typ, "duplicates", "scan"), body, nil)
}

// ListDuplicateCandidates queries the security-trimmed duplicate candidate triage queue for typ.
func (b *Backend) ListDuplicateCandidates(ctx context.Context, h http.Header, typ, status string, minScore float64, limit, offset int) (map[string]any, error) {
	p := b.objectsPath(typ, "duplicates", "candidates")
	vals := url.Values{}
	if strings.TrimSpace(status) != "" {
		vals.Set("status", strings.TrimSpace(status))
	}
	if minScore > 0 {
		vals.Set("minScore", strconv.FormatFloat(minScore, 'f', -1, 64))
	}
	if limit > 0 {
		vals.Set("limit", strconv.Itoa(limit))
	}
	if offset > 0 {
		vals.Set("offset", strconv.Itoa(offset))
	}
	if enc := vals.Encode(); enc != "" {
		p += "?" + enc
	}
	return b.call(ctx, h, http.MethodGet, b.QueryURL, p, nil, nil)
}

// DismissDuplicateCandidate marks a duplicate candidate pair DISMISSED with pair_fingerprint lock.
func (b *Backend) DismissDuplicateCandidate(ctx context.Context, h http.Header, typ string, body map[string]any) (map[string]any, error) {
	return b.call(ctx, h, http.MethodPost, b.QueryURL, b.objectsPath(typ, "duplicates", "candidates", "dismiss"), body, nil)
}

// PreviewEntityMerge executes a zero-write Dry-Run survivorship merge preview.
func (b *Backend) PreviewEntityMerge(ctx context.Context, h http.Header, typ string, body map[string]any) (map[string]any, error) {
	return b.call(ctx, h, http.MethodPost, b.QueryURL, b.objectsPath(typ, "duplicates", "preview-merge"), body, nil)
}

// InterfaceSearch searches across every object type implementing iface.
func (b *Backend) InterfaceSearch(ctx context.Context, h http.Header, iface string, body map[string]any) (map[string]any, error) {
	return b.call(ctx, h, http.MethodPost, b.QueryURL, b.interfacesPath(iface, "search"), body, nil)
}

// InterfaceAggregate aggregates across every object type implementing iface.
func (b *Backend) InterfaceAggregate(ctx context.Context, h http.Header, iface string, body map[string]any) (map[string]any, error) {
	return b.call(ctx, h, http.MethodPost, b.QueryURL, b.interfacesPath(iface, "aggregate"), body, nil)
}

// CreateObjectSet registers a composable ObjectSet AST and returns a 24h-TTL handle.
func (b *Backend) CreateObjectSet(ctx context.Context, h http.Header, body map[string]any) (map[string]any, error) {
	return b.call(ctx, h, http.MethodPost, b.QueryURL, b.objectSetsPath(), body, nil)
}

// GetObjectSet reads a registered 24h-TTL ObjectSet handle.
func (b *Backend) GetObjectSet(ctx context.Context, h http.Header, id string) (map[string]any, error) {
	return b.call(ctx, h, http.MethodGet, b.QueryURL, b.objectSetsPath(id), nil, nil)
}

// ObjectSetSearch executes a search over an inline or handle-referenced ObjectSet AST.
func (b *Backend) ObjectSetSearch(ctx context.Context, h http.Header, body map[string]any) (map[string]any, error) {
	return b.call(ctx, h, http.MethodPost, b.QueryURL, b.objectSetsPath("search"), body, nil)
}

// ObjectSetAggregate executes an aggregation over an inline or handle-referenced ObjectSet AST.
func (b *Backend) ObjectSetAggregate(ctx context.Context, h http.Header, body map[string]any) (map[string]any, error) {
	return b.call(ctx, h, http.MethodPost, b.QueryURL, b.objectSetsPath("aggregate"), body, nil)
}

// ListSavedObjectSets lists saved permanent ObjectSets visible to the caller.
func (b *Backend) ListSavedObjectSets(ctx context.Context, h http.Header, q, kind, visibility, projectID string) (map[string]any, error) {
	p := b.savedObjectSetsPath()
	vals := url.Values{}
	if strings.TrimSpace(q) != "" {
		vals.Set("q", strings.TrimSpace(q))
	}
	if strings.TrimSpace(kind) != "" {
		vals.Set("kind", strings.TrimSpace(kind))
	}
	if strings.TrimSpace(visibility) != "" {
		vals.Set("visibility", strings.TrimSpace(visibility))
	}
	if strings.TrimSpace(projectID) != "" {
		vals.Set("projectId", strings.TrimSpace(projectID))
	}
	if enc := vals.Encode(); enc != "" {
		p += "?" + enc
	}
	return b.call(ctx, h, http.MethodGet, b.QueryURL, p, nil, nil)
}

// GetSavedObjectSet fetches one saved permanent ObjectSet definition by ID.
func (b *Backend) GetSavedObjectSet(ctx context.Context, h http.Header, id string) (map[string]any, error) {
	return b.call(ctx, h, http.MethodGet, b.QueryURL, b.savedObjectSetsPath(id), nil, nil)
}

// SavedObjectSetSearch executes a search over a saved permanent ObjectSet.
func (b *Backend) SavedObjectSetSearch(ctx context.Context, h http.Header, id string, body map[string]any) (map[string]any, error) {
	return b.call(ctx, h, http.MethodPost, b.QueryURL, b.savedObjectSetsPath(id, "search"), body, nil)
}

// SavedObjectSetAggregate executes an aggregation over a saved permanent ObjectSet.
func (b *Backend) SavedObjectSetAggregate(ctx context.Context, h http.Header, id string, body map[string]any) (map[string]any, error) {
	return b.call(ctx, h, http.MethodPost, b.QueryURL, b.savedObjectSetsPath(id, "aggregate"), body, nil)
}

// TimeSeriesFormula evaluates a multi-step timeseries formula pipeline on query-service.
func (b *Backend) TimeSeriesFormula(ctx context.Context, h http.Header, body map[string]any) (map[string]any, error) {
	p := "/api/v1/ontologies/" + url.PathEscape(b.Ontology) + "/timeseries/formula"
	return b.call(ctx, h, http.MethodPost, b.QueryURL, p, body, nil)
}

// TimeSeriesRollup evaluates a zero-persistence fleet timeseries rollup over an ObjectSet on query-service.
func (b *Backend) TimeSeriesRollup(ctx context.Context, h http.Header, body map[string]any) (map[string]any, error) {
	p := "/api/v1/ontologies/" + url.PathEscape(b.Ontology) + "/timeseries/rollup"
	return b.call(ctx, h, http.MethodPost, b.QueryURL, p, body, nil)
}

// BatchTimeSeriesPoints retrieves up to 100 authorized object timeseries properties in one vectorized call.
func (b *Backend) BatchTimeSeriesPoints(ctx context.Context, h http.Header, body map[string]any) (map[string]any, error) {
	p := "/api/v1/ontologies/" + url.PathEscape(b.Ontology) + "/timeseries/batch-points"
	return b.call(ctx, h, http.MethodPost, b.QueryURL, p, body, nil)
}

// SuggestObjects executes security-trimmed prefix/fuzzy autocomplete on query-service.
func (b *Backend) SuggestObjects(ctx context.Context, h http.Header, typ string, body map[string]any) (map[string]any, error) {
	var p string
	if strings.TrimSpace(typ) != "" {
		p = "/api/v1/ontologies/" + url.PathEscape(b.Ontology) + "/objects/" + url.PathEscape(typ) + "/suggest"
	} else {
		p = "/api/v1/ontologies/" + url.PathEscape(b.Ontology) + "/objects/suggest"
	}
	return b.call(ctx, h, http.MethodPost, b.QueryURL, p, body, nil)
}

// TimeSeriesCorrelate computes Pearson & Spearman lead/lag cross-correlation across two authorized series.
func (b *Backend) TimeSeriesCorrelate(ctx context.Context, h http.Header, body map[string]any) (map[string]any, error) {
	p := "/api/v1/ontologies/" + url.PathEscape(b.Ontology) + "/timeseries/correlate"
	return b.call(ctx, h, http.MethodPost, b.QueryURL, p, body, nil)
}

// TimeSeriesEventsOverlay extracts security-trimmed ontology state transitions and action runs in a time window.
func (b *Backend) TimeSeriesEventsOverlay(ctx context.Context, h http.Header, body map[string]any, scenarioID string) (map[string]any, error) {
	p := "/api/v1/ontologies/" + url.PathEscape(b.Ontology) + "/timeseries/events-overlay"
	var extra map[string]string
	if sid := strings.TrimSpace(scenarioID); sid != "" {
		extra = map[string]string{"X-Onto-Scenario": sid}
	}
	return b.call(ctx, h, http.MethodPost, b.QueryURL, p, body, extra)
}

// GraphAnalytics runs security-trimmed subgraph topology algorithms (PageRank, degree, betweenness, components).
func (b *Backend) GraphAnalytics(ctx context.Context, h http.Header, body map[string]any, scenarioID string) (map[string]any, error) {
	p := "/api/v1/ontologies/" + url.PathEscape(b.Ontology) + "/graph/analytics"
	var extra map[string]string
	if sid := strings.TrimSpace(scenarioID); sid != "" {
		extra = map[string]string{"X-Onto-Scenario": sid}
	}
	return b.call(ctx, h, http.MethodPost, b.QueryURL, p, body, extra)
}

// GraphMotifs finds security-trimmed multi-hop paths matching an ordered typed motif pattern.
func (b *Backend) GraphMotifs(ctx context.Context, h http.Header, body map[string]any, scenarioID string) (map[string]any, error) {
	p := "/api/v1/ontologies/" + url.PathEscape(b.Ontology) + "/graph/motifs"
	var extra map[string]string
	if sid := strings.TrimSpace(scenarioID); sid != "" {
		extra = map[string]string{"X-Onto-Scenario": sid}
	}
	return b.call(ctx, h, http.MethodPost, b.QueryURL, p, body, extra)
}

// GetObjectMediaReferenceMeta fetches governed metadata and chunks for a mediaReference property on an object.
func (b *Backend) GetObjectMediaReferenceMeta(ctx context.Context, h http.Header, typ, pk, prop string) (map[string]any, error) {
	p := b.objectsPath(typ, pk, "media", prop) + "?meta=true"
	return b.call(ctx, h, http.MethodGet, b.QueryURL, p, nil, nil)
}

// ListWorkshopSavedViews lists zero-cache Workshop saved views visible to the caller.
func (b *Backend) ListWorkshopSavedViews(ctx context.Context, h http.Header, appName, pageID string) (map[string]any, error) {
	p := "/api/v1/ontologies/" + url.PathEscape(b.Ontology) + "/workshopSavedViews"
	vals := url.Values{}
	if strings.TrimSpace(appName) != "" {
		vals.Set("appName", strings.TrimSpace(appName))
	}
	if strings.TrimSpace(pageID) != "" {
		vals.Set("pageId", strings.TrimSpace(pageID))
	}
	if enc := vals.Encode(); enc != "" {
		p += "?" + enc
	}
	return b.call(ctx, h, http.MethodGet, b.QueryURL, p, nil, nil)
}

// ListScheduledActions lists deferred/cancellable actions visible to the caller.
func (b *Backend) ListScheduledActions(ctx context.Context, h http.Header, status string, limit int) (map[string]any, error) {
	p := "/api/v1/ontologies/" + url.PathEscape(b.Ontology) + "/scheduled-actions"
	vals := url.Values{}
	if strings.TrimSpace(status) != "" {
		vals.Set("status", strings.TrimSpace(status))
	}
	if limit > 0 {
		vals.Set("limit", fmt.Sprintf("%d", limit))
	}
	if enc := vals.Encode(); enc != "" {
		p += "?" + enc
	}
	return b.call(ctx, h, http.MethodGet, b.ActionURL, p, nil, nil)
}

// CancelScheduledAction cancels a pending scheduled action on action-service.
func (b *Backend) CancelScheduledAction(ctx context.Context, h http.Header, id, reason string) (map[string]any, error) {
	p := "/api/v1/ontologies/" + url.PathEscape(b.Ontology) + "/scheduled-actions/" + url.PathEscape(id) + "/cancel"
	body := map[string]any{}
	if strings.TrimSpace(reason) != "" {
		body["reason"] = strings.TrimSpace(reason)
	}
	return b.call(ctx, h, http.MethodPost, b.ActionURL, p, body, nil)
}

// CompareScenarios evaluates 1..6 CoW Scenarios side-by-side against current production baseline.
func (b *Backend) CompareScenarios(ctx context.Context, h http.Header, body map[string]any) (map[string]any, error) {
	return b.call(ctx, h, http.MethodPost, b.ActionURL, b.scenariosPath("compare"), body, nil)
}

// ComposeScenarios merges 2..6 same-branch CoW Scenarios (whole or step-level cherry-pick) via deterministic replay.
func (b *Backend) ComposeScenarios(ctx context.Context, h http.Header, body map[string]any) (map[string]any, error) {
	return b.call(ctx, h, http.MethodPost, b.ActionURL, b.scenariosPath("compose"), body, nil)
}

// SweepScenarios evaluates a bounded What-If parameter grid (1..3 axes, <= 12 variants) in memory by default.
func (b *Backend) SweepScenarios(ctx context.Context, h http.Header, body map[string]any) (map[string]any, error) {
	return b.call(ctx, h, http.MethodPost, b.ActionURL, b.scenariosPath("sweep"), body, nil)
}

// MaterializeScenarioSweep promotes one ephemeral sweep parameter combination into a persisted OPEN Scenario.
func (b *Backend) MaterializeScenarioSweep(ctx context.Context, h http.Header, body map[string]any) (map[string]any, error) {
	return b.call(ctx, h, http.MethodPost, b.ActionURL, b.scenariosPath("sweep", "materialize"), body, nil)
}

// ObjectsContext assembles a deterministic, permission-filtered, token-budgeted subgraph around anchor objects.
func (b *Backend) ObjectsContext(ctx context.Context, h http.Header, body map[string]any) (map[string]any, error) {
	return b.call(ctx, h, http.MethodPost, b.QueryURL, b.objectsPath("context"), body, nil)
}

// SearchMediaChunks executes permission-filtered PgVector/hybrid RAG search over Media Sets documents.
func (b *Backend) SearchMediaChunks(ctx context.Context, h http.Header, body map[string]any) (map[string]any, error) {
	p := "/api/v1/ontologies/" + url.PathEscape(b.Ontology) + "/media-sets/search"
	return b.call(ctx, h, http.MethodPost, b.QueryURL, p, body, nil)
}

// AnalyzeProcessFlow runs state-machine process mining over obj_history.object_snapshot on query-service.
func (b *Backend) AnalyzeProcessFlow(ctx context.Context, h http.Header, body map[string]any, scenarioID string) (map[string]any, error) {
	p := "/api/v1/ontologies/" + url.PathEscape(b.Ontology) + "/process/analyze"
	var extra map[string]string
	if sid := strings.TrimSpace(scenarioID); sid != "" {
		extra = map[string]string{"X-Onto-Scenario": sid}
	}
	return b.call(ctx, h, http.MethodPost, b.QueryURL, p, body, extra)
}

// Validate checks an action's parameters and submission criteria without writing anything.
func (b *Backend) Validate(ctx context.Context, h http.Header, action string, params map[string]any) (map[string]any, error) {
	return b.call(ctx, h, http.MethodPost, b.ActionURL, b.actionPath(action, "validate"), map[string]any{"parameters": params}, nil)
}

// Apply executes an action. idemKey, when set, makes retries of the same call safe.
func (b *Backend) Apply(ctx context.Context, h http.Header, action string, params map[string]any, idemKey string) (map[string]any, error) {
	return b.ApplyWithOptions(ctx, h, action, params, idemKey, false)
}

// ApplyWithOptions executes an action with optional idempotency key and inline returnEdits projection.
func (b *Backend) ApplyWithOptions(ctx context.Context, h http.Header, action string, params map[string]any, idemKey string, returnEdits bool) (map[string]any, error) {
	extra := map[string]string{}
	if idemKey != "" {
		extra["Idempotency-Key"] = idemKey
	}
	body := map[string]any{"parameters": params}
	if returnEdits {
		body["returnEdits"] = true
	}
	return b.call(ctx, h, http.MethodPost, b.ActionURL, b.actionPath(action, "apply"), body, extra)
}

// WatchObjectSet opens a live SSE stream against query-service /objectSets/watch.
// Caller is responsible for closing the returned response body.
func (b *Backend) WatchObjectSet(ctx context.Context, h http.Header, body map[string]any, lastEventID string) (*http.Response, error) {
	raw, err := json.Marshal(body)
	if err != nil {
		return nil, err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, strings.TrimRight(b.QueryURL, "/")+b.objectSetsPath("watch"), bytes.NewReader(raw))
	if err != nil {
		return nil, err
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "text/event-stream")
	channel := h.Get("X-Onto-Channel")
	if channel == "" {
		channel = "mcp"
	}
	req.Header.Set("X-Onto-Channel", channel)
	for _, k := range forwardedHeaders {
		if v := h.Get(k); v != "" {
			req.Header.Set(k, v)
		}
	}
	if req.Header.Get("X-Onto-Client") == "" {
		req.Header.Set("X-Onto-Client", "mcp/ontology-mcp")
	}
	if strings.TrimSpace(lastEventID) != "" {
		req.Header.Set("Last-Event-ID", strings.TrimSpace(lastEventID))
	}
	if b.Exchange != nil {
		if tok := bearerToken(h.Get("Authorization")); tok != "" {
			backendToken, err := b.Exchange.Exchange(ctx, tok)
			if err != nil {
				return nil, &BackendError{Status: http.StatusUnauthorized, Code: "TOKEN_EXCHANGE_FAILED", Message: err.Error()}
			}
			req.Header.Set("Authorization", "Bearer "+backendToken)
		}
	}
	var tr http.RoundTripper
	if b.HTTP != nil && b.HTTP.Transport != nil {
		tr = b.HTTP.Transport
	} else {
		tr = obs.Client(0).Transport
	}
	streamClient := &http.Client{Transport: tr, Timeout: 0}
	resp, err := streamClient.Do(req)
	if err != nil {
		return nil, fmt.Errorf("backend unavailable: %w", err)
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		defer resp.Body.Close()
		errBody, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
		var out map[string]any
		_ = json.Unmarshal(errBody, &out)
		be := &BackendError{Status: resp.StatusCode, Message: strings.TrimSpace(string(errBody))}
		if out != nil {
			be.Code, _ = out["errorCode"].(string)
			if m, ok := out["message"].(string); ok {
				be.Message = m
			}
			be.Details, _ = out["details"].(map[string]any)
		}
		return nil, be
	}
	return resp, nil
}

// ApplyBatch executes a batch of action invocations, optionally in a single atomic transaction.
func (b *Backend) ApplyBatch(ctx context.Context, h http.Header, action string, requests []map[string]any, atomic bool) (map[string]any, error) {
	body := map[string]any{"requests": requests}
	if atomic {
		body["atomic"] = true
	}
	return b.call(ctx, h, http.MethodPost, b.ActionURL, b.actionPath(action, "applyBatch"), body, nil)
}

// UndoAction reverts a previously committed action run by RID.
func (b *Backend) UndoAction(ctx context.Context, h http.Header, actionRID string, body map[string]any) (map[string]any, error) {
	if body == nil {
		body = map[string]any{}
	}
	return b.call(ctx, h, http.MethodPost, b.ActionURL, b.actionRunsPath(actionRID, "undo"), body, nil)
}

// ApplyHeterogeneousBatch executes a heterogeneous cross-action batch (POST /actions/applyBatch)
// supporting symbolic step references ({{$batch.<stepId>}}) and atomic single-transaction commits.
func (b *Backend) ApplyHeterogeneousBatch(ctx context.Context, h http.Header, requests []map[string]any, atomic bool) (map[string]any, error) {
	p := "/api/v1/ontologies/" + url.PathEscape(b.Ontology) + "/actions/applyBatch"
	return b.call(ctx, h, http.MethodPost, b.ActionURL, p, map[string]any{"atomic": atomic, "requests": requests}, nil)
}

// RenderReport evaluates a parameterized Live Report on query-service (POST /reports/{reportId}/render).
func (b *Backend) RenderReport(ctx context.Context, h http.Header, reportID string, body map[string]any) (map[string]any, error) {
	p := "/api/v1/ontologies/" + url.PathEscape(b.Ontology) + "/reports/" + url.PathEscape(reportID) + "/render"
	if body == nil {
		body = map[string]any{}
	}
	return b.call(ctx, h, http.MethodPost, b.QueryURL, p, body, nil)
}

// GenerateReportDossiers runs single or batch watermarked dossier generation on query-service.
func (b *Backend) GenerateReportDossiers(ctx context.Context, h http.Header, reportID string, body map[string]any) (map[string]any, error) {
	p := "/api/v1/ontologies/" + url.PathEscape(b.Ontology) + "/reports/" + url.PathEscape(reportID) + "/generate-dossiers"
	if body == nil {
		body = map[string]any{}
	}
	return b.call(ctx, h, http.MethodPost, b.QueryURL, p, body, nil)
}

// ClarifyAgentSession submits structured clarification answers to a suspended WAITING_CLARIFICATION agent session.
func (b *Backend) ClarifyAgentSession(ctx context.Context, h http.Header, sessionID string, body map[string]any) (map[string]any, error) {
	if strings.TrimSpace(b.AgentURL) == "" {
		return nil, &BackendError{Status: http.StatusNotImplemented, Code: "AGENT_UNAVAILABLE", Message: "agent-service URL is not configured on this gateway"}
	}
	p := "/api/v1/agent/sessions/" + url.PathEscape(sessionID) + "/clarify"
	if body == nil {
		body = map[string]any{}
	}
	return b.call(ctx, h, http.MethodPost, b.AgentURL, p, body, nil)
}

// ApplyInScenario simulates an action inside a Copy-on-Write Scenario sandbox (intercepting external writebacks).
func (b *Backend) ApplyInScenario(ctx context.Context, h http.Header, scenarioID, action string, params map[string]any) (map[string]any, error) {
	extra := map[string]string{"X-Onto-Scenario": scenarioID}
	return b.call(ctx, h, http.MethodPost, b.ActionURL, b.actionPath(action, "apply"), map[string]any{"parameters": params}, extra)
}

// ExecuteFunction invokes a read-only FunctionType on query-service.
func (b *Backend) ExecuteFunction(ctx context.Context, h http.Header, fn string, params map[string]any) (map[string]any, error) {
	return b.call(ctx, h, http.MethodPost, b.QueryURL, b.functionPath(fn), map[string]any{"parameters": params}, nil)
}

// CreateScenario opens a Copy-on-Write sandbox scenario on action-service.
func (b *Backend) CreateScenario(ctx context.Context, h http.Header, body map[string]any) (map[string]any, error) {
	return b.call(ctx, h, http.MethodPost, b.ActionURL, b.scenariosPath(), body, nil)
}

// ListScenarios lists Copy-on-Write scenarios visible to the caller, optionally filtered by status.
func (b *Backend) ListScenarios(ctx context.Context, h http.Header, status string) (map[string]any, error) {
	p := b.scenariosPath()
	if status != "" {
		p += "?status=" + url.QueryEscape(status)
	}
	return b.call(ctx, h, http.MethodGet, b.ActionURL, p, nil, nil)
}

// GetScenario reads a scenario's metadata, accumulated CoW edits, and recorded actions.
func (b *Backend) GetScenario(ctx context.Context, h http.Header, id string) (map[string]any, error) {
	return b.call(ctx, h, http.MethodGet, b.ActionURL, b.scenariosPath(id), nil, nil)
}

// ProposeScenario transitions an OPEN scenario into PENDING_APPROVAL.
func (b *Backend) ProposeScenario(ctx context.Context, h http.Header, id string) (map[string]any, error) {
	return b.call(ctx, h, http.MethodPost, b.ActionURL, b.scenariosPath(id, "propose"), map[string]any{}, nil)
}

// CommitScenario merges a scenario's CoW delta into the base store and replays deferred side effects.
func (b *Backend) CommitScenario(ctx context.Context, h http.Header, id string) (map[string]any, error) {
	return b.call(ctx, h, http.MethodPost, b.ActionURL, b.scenariosPath(id, "commit"), map[string]any{}, nil)
}

// UpgradeScenario adapts a scenario's base ontology version to the active ontology version after human confirmation.
func (b *Backend) UpgradeScenario(ctx context.Context, h http.Header, id string) (map[string]any, error) {
	return b.call(ctx, h, http.MethodPost, b.ActionURL, b.scenariosPath(id, "upgrade"), map[string]any{}, nil)
}

// DiscardScenario discards an uncommitted scenario without altering the base store.
func (b *Backend) DiscardScenario(ctx context.Context, h http.Header, id string) (map[string]any, error) {
	return b.call(ctx, h, http.MethodPost, b.ActionURL, b.scenariosPath(id, "discard"), map[string]any{}, nil)
}

// RemoveScenarioStep takes one staged action out of a scenario.
func (b *Backend) RemoveScenarioStep(ctx context.Context, h http.Header, id, actionRID string) (map[string]any, error) {
	return b.call(ctx, h, http.MethodDelete, b.ActionURL, b.scenariosPath(id, "steps", actionRID), nil, nil)
}

// GetAttachment reads attachment metadata from query-service.
func (b *Backend) GetAttachment(ctx context.Context, h http.Header, id string) (map[string]any, error) {
	return b.call(ctx, h, http.MethodGet, b.QueryURL, b.attachmentsPath(id), nil, nil)
}

// DownloadAttachment obtains a short-lived presigned S3 download URL gated on parent-object visibility.
func (b *Backend) DownloadAttachment(ctx context.Context, h http.Header, id string) (map[string]any, error) {
	return b.call(ctx, h, http.MethodGet, b.QueryURL, b.attachmentsPath(id, "download"), nil, nil)
}
