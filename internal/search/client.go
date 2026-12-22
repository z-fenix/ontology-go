// Package search indexes ontology objects into OpenSearch for full-text and vector (semantic)
// search (Spec 4.2), and answers those two kinds of query for query-service and the MCP server.
//
// Client talks to OpenSearch's plain REST API over net/http rather than a generated/typed SDK:
// the surface this package needs — create an index, bulk index/delete, run a query — is small
// and has been stable across OpenSearch versions, and a hand-written client avoids pinning to
// one version of a typed library whose exact method and struct shapes are hard to verify without
// running them. The project takes the same approach elsewhere for REST APIs it calls a handful of
// ways (internal/authz's OpenFGA client, internal/webhook's Vault client).
package search

import (
	"bytes"
	"context"
	"crypto/tls"
	"encoding/json"
	"fmt"
	"io"
	"maps"
	"net/http"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/acme/ontology/internal/platform/obs"
)

// Client is a minimal OpenSearch REST client.
type Client struct {
	// URL is the cluster's base URL, e.g. http://localhost:9200.
	URL string
	// Username/Password enable HTTP basic auth; empty disables it (the dev cluster runs with its
	// security plugin disabled — see docker-compose.dev.yaml's "search" profile).
	Username, Password string
	// InsecureSkipVerify allows a self-signed certificate (development only).
	InsecureSkipVerify bool
	// HTTPClient defaults to a client with obs.Transport (tracing) and InsecureSkipVerify applied.
	HTTPClient *http.Client

	defaultOnce   sync.Once
	defaultClient *http.Client
}

func (c *Client) client() *http.Client {
	if c.HTTPClient != nil {
		return c.HTTPClient
	}
	c.defaultOnce.Do(func() {
		var base http.RoundTripper
		if c.InsecureSkipVerify {
			base = &http.Transport{TLSClientConfig: &tls.Config{InsecureSkipVerify: true}} //nolint:gosec // opt-in, development only
		}
		c.defaultClient = &http.Client{Transport: obs.Transport(base), Timeout: 30 * time.Second}
	})
	return c.defaultClient
}

// OpenSearchError is a non-2xx response, with the cluster's own error body for diagnosis.
type OpenSearchError struct {
	Status int
	Body   string
}

func (e *OpenSearchError) Error() string {
	return fmt.Sprintf("opensearch: HTTP %d: %s", e.Status, truncate(e.Body, 2048))
}

func truncate(s string, n int) string {
	if len(s) <= n {
		return s
	}
	return s[:n] + "…(truncated)"
}

func (c *Client) do(ctx context.Context, method, path, contentType string, body []byte) ([]byte, error) {
	req, err := http.NewRequestWithContext(ctx, method, strings.TrimRight(c.URL, "/")+path, bytes.NewReader(body))
	if err != nil {
		return nil, err
	}
	if contentType != "" {
		req.Header.Set("Content-Type", contentType)
	}
	req.Header.Set("Accept", "application/json")
	if c.Username != "" {
		req.SetBasicAuth(c.Username, c.Password)
	}
	resp, err := c.client().Do(req)
	if err != nil {
		return nil, fmt.Errorf("opensearch: request failed: %w", err)
	}
	defer resp.Body.Close()
	raw, err := io.ReadAll(io.LimitReader(resp.Body, 16<<20))
	if err != nil {
		return nil, fmt.Errorf("opensearch: read response: %w", err)
	}
	if resp.StatusCode >= 300 {
		return raw, &OpenSearchError{Status: resp.StatusCode, Body: string(raw)}
	}
	return raw, nil
}

// EnsureIndex creates index with the given settings and mappings if it does not already exist.
// An existing index is left untouched (this does not update mappings in place — see
// README's "更新映射" note on changing search config for a type already indexed).
func (c *Client) EnsureIndex(ctx context.Context, index string, settings, mappings map[string]any) error {
	if _, err := c.do(ctx, http.MethodHead, "/"+index, "", nil); err == nil {
		return nil // already exists
	}
	body, err := json.Marshal(map[string]any{"settings": settings, "mappings": mappings})
	if err != nil {
		return err
	}
	_, err = c.do(ctx, http.MethodPut, "/"+index, "application/json", body)
	var ose *OpenSearchError
	if err != nil && isAlreadyExists(err, &ose) {
		return nil // a concurrent creator won the race
	}
	return err
}

func isAlreadyExists(err error, ose **OpenSearchError) bool {
	if e, ok := err.(*OpenSearchError); ok {
		*ose = e
		return e.Status == http.StatusBadRequest && strings.Contains(e.Body, "resource_already_exists_exception")
	}
	return false
}

// BulkOp is one action for Bulk: exactly one of Index or Delete is set.
type BulkOp struct {
	Index  string         // index name
	ID     string         // document id (the object's _pk)
	Doc    map[string]any // set for an index/upsert; nil means Delete
	Delete bool
}

// BulkResult is one item's outcome within a Bulk response.
type BulkResult struct {
	ID     string
	Status int
	Error  string
}

// Bulk sends ops as one OpenSearch _bulk request (NDJSON) and reports each item's outcome.
// Partial failure within a batch is normal (OpenSearch does not fail the whole batch for one bad
// document); callers should inspect per-item results rather than treat a nil error as "every item
// succeeded".
func (c *Client) Bulk(ctx context.Context, ops []BulkOp) ([]BulkResult, error) {
	if len(ops) == 0 {
		return nil, nil
	}
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	for _, op := range ops {
		action := "index"
		if op.Delete {
			action = "delete"
		}
		if err := enc.Encode(map[string]any{action: map[string]any{"_index": op.Index, "_id": op.ID}}); err != nil {
			return nil, err
		}
		if !op.Delete {
			if err := enc.Encode(op.Doc); err != nil {
				return nil, err
			}
		}
	}
	raw, err := c.do(ctx, http.MethodPost, "/_bulk", "application/x-ndjson", buf.Bytes())
	if err != nil {
		return nil, err
	}
	var resp struct {
		Items []map[string]struct {
			ID     string `json:"_id"`
			Status int    `json:"status"`
			Error  *struct {
				Type   string `json:"type"`
				Reason string `json:"reason"`
			} `json:"error,omitempty"`
		} `json:"items"`
	}
	if err := json.Unmarshal(raw, &resp); err != nil {
		return nil, fmt.Errorf("opensearch: invalid bulk response: %w", err)
	}
	out := make([]BulkResult, 0, len(resp.Items))
	for _, item := range resp.Items {
		for _, r := range item { // exactly one key ("index" or "delete") per item
			br := BulkResult{ID: r.ID, Status: r.Status}
			if r.Error != nil {
				br.Error = r.Error.Type + ": " + r.Error.Reason
			}
			out = append(out, br)
		}
	}
	return out, nil
}

// Search runs query (an OpenSearch query DSL body, e.g. {"size":10,"query":{...}}) against index
// and returns the raw hits (each with its _id, _score, _source, and optional sort tuple).
type Hit struct {
	ID     string         `json:"_id"`
	Score  float64        `json:"_score"`
	Source map[string]any `json:"_source"`
	Sort   []any          `json:"sort,omitempty"`
}

func (c *Client) Search(ctx context.Context, index string, query map[string]any) ([]Hit, int, error) {
	hits, total, _, err := c.SearchWithAggs(ctx, index, query)
	return hits, total, err
}

// SearchWithAggs runs an OpenSearch query DSL body and returns hits, total match count, and raw aggregations.
func (c *Client) SearchWithAggs(ctx context.Context, index string, query map[string]any) ([]Hit, int, map[string]json.RawMessage, error) {
	body, err := json.Marshal(query)
	if err != nil {
		return nil, 0, nil, err
	}
	raw, err := c.do(ctx, http.MethodPost, "/"+index+"/_search", "application/json", body)
	if err != nil {
		return nil, 0, nil, err
	}
	var resp struct {
		Hits struct {
			Total struct {
				Value int `json:"value"`
			} `json:"total"`
			Hits []Hit `json:"hits"`
		} `json:"hits"`
		Aggregations map[string]json.RawMessage `json:"aggregations"`
	}
	if err := json.Unmarshal(raw, &resp); err != nil {
		return nil, 0, nil, fmt.Errorf("opensearch: invalid search response: %w", err)
	}
	return resp.Hits.Hits, resp.Hits.Total.Value, resp.Aggregations, nil
}

// Ping checks the cluster is reachable (used for readiness, not on the request path).
func (c *Client) Ping(ctx context.Context) error {
	_, err := c.do(ctx, http.MethodGet, "/", "", nil)
	return err
}

// UpdateMapping applies additive mapping updates in place (PUT /{index}/_mapping). Incompatible
// changes (such as changing an existing field's type or analyzer) return an *OpenSearchError (400).
func (c *Client) UpdateMapping(ctx context.Context, index string, mappings map[string]any) error {
	body, err := json.Marshal(mappings)
	if err != nil {
		return err
	}
	_, err = c.do(ctx, http.MethodPut, "/"+index+"/_mapping", "application/json", body)
	return err
}

// DeleteIndex deletes a physical index, ignoring 404.
func (c *Client) DeleteIndex(ctx context.Context, index string) error {
	_, err := c.do(ctx, http.MethodDelete, "/"+index, "", nil)
	if e, ok := err.(*OpenSearchError); ok && e.Status == http.StatusNotFound {
		return nil
	}
	return err
}

// Indexes returns the names of the indexes of the platform.
func (c *Client) Indexes(ctx context.Context) ([]string, error) {
	raw, err := c.do(ctx, http.MethodGet, "/"+indexPrefix+"*/_alias", "", nil)
	if err != nil {
		return nil, err
	}
	var byName map[string]json.RawMessage
	if err := json.Unmarshal(raw, &byName); err != nil {
		return nil, fmt.Errorf("opensearch: invalid _alias response: %w", err)
	}
	return slices.Sorted(maps.Keys(byName)), nil
}

// AliasTargets returns the physical index names currently pointed to by alias. If alias does not
// exist or is a concrete bare index rather than an alias, it returns (nil, false, nil) when bare
// or missing so callers can distinguish alias swaps from bare-index replacement.
func (c *Client) AliasTargets(ctx context.Context, alias string) (targets []string, isBareIndex bool, err error) {
	raw, err := c.do(ctx, http.MethodGet, "/_alias/"+alias, "", nil)
	if err != nil {
		if e, ok := err.(*OpenSearchError); ok && (e.Status == http.StatusNotFound || e.Status == http.StatusBadRequest) {
			// Check whether a bare index with that exact name exists.
			if _, herr := c.do(ctx, http.MethodHead, "/"+alias, "", nil); herr == nil {
				return nil, true, nil
			}
			return nil, false, nil
		}
		return nil, false, err
	}
	var parsed map[string]struct {
		Aliases map[string]any `json:"aliases"`
	}
	if err := json.Unmarshal(raw, &parsed); err != nil {
		return nil, false, fmt.Errorf("opensearch: invalid _alias response: %w", err)
	}
	for idx, entry := range parsed {
		if _, ok := entry.Aliases[alias]; ok {
			targets = append(targets, idx)
		} else if idx == alias {
			isBareIndex = true
		}
	}
	return targets, isBareIndex, nil
}

// SwapAlias points alias to newIndex, atomically removing oldTargets (and deleting a bare index of
// the same name first if isBareIndex is true), then deletes superseded oldTargets.
func (c *Client) SwapAlias(ctx context.Context, alias, newIndex string, oldTargets []string, isBareIndex bool) error {
	if isBareIndex && alias != newIndex {
		if err := c.DeleteIndex(ctx, alias); err != nil {
			return err
		}
	}
	var actions []map[string]any
	for _, old := range oldTargets {
		if old != newIndex {
			actions = append(actions, map[string]any{"remove": map[string]any{"index": old, "alias": alias}})
		}
	}
	actions = append(actions, map[string]any{"add": map[string]any{"index": newIndex, "alias": alias}})
	body, err := json.Marshal(map[string]any{"actions": actions})
	if err != nil {
		return err
	}
	if _, err := c.do(ctx, http.MethodPost, "/_aliases", "application/json", body); err != nil {
		return err
	}
	for _, old := range oldTargets {
		if old != newIndex {
			_ = c.DeleteIndex(ctx, old)
		}
	}
	return nil
}
