// Package authz checks object-level permissions (Spec §8.2).
package authz

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"strings"
	"time"

	"github.com/acme/ontology/internal/omsclient"
	"github.com/acme/ontology/internal/platform/metrics"
	"github.com/acme/ontology/internal/platform/obs"
)

// ErrUnavailable means the authorization backend could not answer; callers MUST fail closed.
var ErrUnavailable = errors.New("authorization backend unavailable")

// Authorizer answers "may user have relation on object?".
// user and object use OpenFGA notation, e.g. "user:alice", "work_order:WO-1".
type Authorizer interface {
	Check(ctx context.Context, user, relation, object string) (bool, error)
}

// ContextualAuthorizer can also take relationships into account that its store does not hold.
type ContextualAuthorizer interface {
	CheckWith(ctx context.Context, user, relation, object string, extra []Tuple) (bool, error)
}

// CheckWith answers what az.Check would if the relationships extra existed as well. An Authorizer that is not a
// ContextualAuthorizer answers without them.
func CheckWith(ctx context.Context, az Authorizer, user, relation, object string, extra []Tuple) (bool, error) {
	if c, ok := az.(ContextualAuthorizer); ok && len(extra) > 0 {
		return c.CheckWith(ctx, user, relation, object, extra)
	}
	return az.Check(ctx, user, relation, object)
}

// AllowAll permits everything. Local development only.
type AllowAll struct{}

// Check always allows.
func (AllowAll) Check(context.Context, string, string, string) (bool, error) { return true, nil }

// OpenFGA calls the OpenFGA HTTP Check API.
type OpenFGA struct {
	APIURL  string // e.g. http://openfga:8080
	StoreID string
	ModelID string // optional; empty uses the store's latest model
	Token   string // optional bearer token (ONTO_FGA_TOKEN) for authenticated OpenFGA servers
	HTTP    *http.Client

	// StoreOverrides maps ontology apiName -> per-ontology OpenFGA store ID (ONTO_FGA_STORES).
	StoreOverrides map[string]string
	// ModelOverrides maps ontology apiName -> per-ontology OpenFGA model ID (optional).
	ModelOverrides map[string]string

	// ListMaxResults must equal the server's OPENFGA_LIST_OBJECTS_MAX_RESULTS (default 1000): a
	// ListObjects result of that size is treated as possibly incomplete.
	ListMaxResults int

	// ListDeadline must equal the server's OPENFGA_LIST_OBJECTS_DEADLINE (default 3s): a call that
	// takes 90% of it is treated as possibly incomplete.
	ListDeadline time.Duration

	// ListStreamed uses streamed-list-objects, which is limited by the deadline only.
	ListStreamed bool

	// ListHTTP is the client for ListObjects (default: ListDeadline plus 2s timeout).
	ListHTTP *http.Client
}

// NewOpenFGA builds a client with a short timeout, honoring ONTO_FGA_TOKEN and ONTO_FGA_STORES.
func NewOpenFGA(apiURL, storeID, modelID string) *OpenFGA {
	f := &OpenFGA{
		APIURL:  apiURL,
		StoreID: storeID,
		ModelID: modelID,
		Token:   strings.TrimSpace(os.Getenv("ONTO_FGA_TOKEN")),
		HTTP:    obs.Client(3 * time.Second),
	}
	if raw := strings.TrimSpace(os.Getenv("ONTO_FGA_STORES")); raw != "" {
		f.StoreOverrides = map[string]string{}
		f.ModelOverrides = map[string]string{}
		for _, part := range strings.Split(raw, ",") {
			ont, val, ok := strings.Cut(strings.TrimSpace(part), "=")
			if !ok {
				continue
			}
			ont = strings.TrimSpace(ont)
			val = strings.TrimSpace(val)
			if ont == "" || val == "" {
				continue
			}
			if sid, mid, hasModel := strings.Cut(val, ":"); hasModel {
				f.StoreOverrides[ont] = strings.TrimSpace(sid)
				f.ModelOverrides[ont] = strings.TrimSpace(mid)
			} else {
				f.StoreOverrides[ont] = val
			}
		}
	}
	return f
}

func (f *OpenFGA) storeAndModelFor(ctx context.Context) (storeID, modelID string) {
	storeID, modelID = f.StoreID, f.ModelID
	if ont := omsclient.OntologyFromContext(ctx); ont != "" && len(f.StoreOverrides) > 0 {
		if sid, ok := f.StoreOverrides[ont]; ok && sid != "" {
			storeID = sid
			modelID = f.ModelOverrides[ont]
		}
	}
	return storeID, modelID
}

func (f *OpenFGA) setAuth(req *http.Request) {
	if f.Token != "" {
		req.Header.Set("Authorization", "Bearer "+f.Token)
	}
}

type tupleKey struct {
	User     string `json:"user"`
	Relation string `json:"relation"`
	Object   string `json:"object"`
}

type checkRequest struct {
	TupleKey             tupleKey          `json:"tuple_key"`
	ContextualTuples     *contextualTuples `json:"contextual_tuples,omitempty"`
	AuthorizationModelID string            `json:"authorization_model_id,omitempty"`
	Consistency          string            `json:"consistency,omitempty"`
}

type contextualTuples struct {
	TupleKeys []tupleKey `json:"tuple_keys"`
}

// Check calls POST /stores/{store_id}/check and records its latency.
func (f *OpenFGA) Check(ctx context.Context, user, relation, object string) (bool, error) {
	return f.CheckWith(ctx, user, relation, object, nil)
}

// CheckWith is Check with extra as contextual tuples. They may also be in the store.
func (f *OpenFGA) CheckWith(ctx context.Context, user, relation, object string, extra []Tuple) (bool, error) {
	start := time.Now()
	ok, err := f.check(ctx, user, relation, object, extra)
	metrics.ObserveFGACheck(ok, err, time.Since(start))
	return ok, err
}

func (f *OpenFGA) check(ctx context.Context, user, relation, object string, extra []Tuple) (bool, error) {
	storeID, modelID := f.storeAndModelFor(ctx)
	in := checkRequest{TupleKey: tupleKey{user, relation, object}, AuthorizationModelID: modelID, Consistency: consistency(ctx)}
	if len(extra) > 0 {
		in.ContextualTuples = &contextualTuples{}
		for _, t := range extra {
			in.ContextualTuples.TupleKeys = append(in.ContextualTuples.TupleKeys, tupleKey{t.User, t.Relation, t.Object})
		}
	}
	body, err := json.Marshal(in)
	if err != nil {
		return false, err
	}
	url := fmt.Sprintf("%s/stores/%s/check", f.APIURL, storeID)
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, url, bytes.NewReader(body))
	if err != nil {
		return false, err
	}
	req.Header.Set("Content-Type", "application/json")
	f.setAuth(req)
	resp, err := f.HTTP.Do(req)
	if err != nil {
		return false, fmt.Errorf("%w: %v", ErrUnavailable, err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		msg, _ := io.ReadAll(io.LimitReader(resp.Body, 2048))
		return false, fmt.Errorf("%w: openfga %s: %s", ErrUnavailable, resp.Status, msg)
	}
	var out struct {
		Allowed bool `json:"allowed"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&out); err != nil {
		return false, fmt.Errorf("%w: decode: %v", ErrUnavailable, err)
	}
	return out.Allowed, nil
}
