package authz

// ListObjects support: enumerating the objects a user may access, so that permission filtering can
// happen in SQL instead of one Check per candidate row.

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
	"time"

	"github.com/acme/ontology/internal/platform/metrics"
	"github.com/acme/ontology/internal/platform/obs"
)

// Lister enumerates the objects of one type that a user holds a relation on.
type Lister interface {
	ListObjects(ctx context.Context, user, relation, objectType string) (ListResult, error)
}

// ListResult is the outcome of one ListObjects call.
type ListResult struct {
	// IDs are object ids without the "<type>:" prefix, deduplicated, in no particular order.
	IDs []string
	// Complete is false when the server may have cut the result short. OpenFGA returns what it
	// found when it hits OPENFGA_LIST_OBJECTS_MAX_RESULTS or OPENFGA_LIST_OBJECTS_DEADLINE without
	// saying so (openfga/openfga#1961), so a result of exactly the maximum size, or one that took
	// nearly the whole deadline, is treated as possibly incomplete.
	Complete bool
}

// Defaults of the OpenFGA server flags the client must mirror.
const (
	DefaultListMaxResults = 1000
	DefaultListDeadline   = 3 * time.Second
)

type consistencyKey struct{}

// WithHigherConsistency marks ctx so that OpenFGA calls ask for HIGHER_CONSISTENCY and the
// visible-set cache is bypassed (read-your-writes after a permission change).
func WithHigherConsistency(ctx context.Context) context.Context {
	return context.WithValue(ctx, consistencyKey{}, true)
}

// HigherConsistency reports whether ctx was marked by WithHigherConsistency.
func HigherConsistency(ctx context.Context) bool {
	v, _ := ctx.Value(consistencyKey{}).(bool)
	return v
}

func consistency(ctx context.Context) string {
	if HigherConsistency(ctx) {
		return "HIGHER_CONSISTENCY"
	}
	return ""
}

type listRequest struct {
	AuthorizationModelID string `json:"authorization_model_id,omitempty"`
	Type                 string `json:"type"`
	Relation             string `json:"relation"`
	User                 string `json:"user"`
	Consistency          string `json:"consistency,omitempty"`
}

type streamedLine struct {
	Result *streamedResult `json:"result,omitempty"`
	Error  *streamedError  `json:"error,omitempty"`
}

type streamedResult struct {
	Object string `json:"object"`
}

type streamedError struct {
	Code    json.RawMessage `json:"code"`
	Message string          `json:"message"`
}

func (f *OpenFGA) listMax() int {
	if f.ListMaxResults > 0 {
		return f.ListMaxResults
	}
	return DefaultListMaxResults
}

func (f *OpenFGA) listDeadline() time.Duration {
	if f.ListDeadline > 0 {
		return f.ListDeadline
	}
	return DefaultListDeadline
}

func (f *OpenFGA) listClient() *http.Client {
	if f.ListHTTP != nil {
		return f.ListHTTP
	}
	// The server answers within its deadline; leave room for the network on top of it.
	return obs.Client(f.listDeadline() + 2*time.Second)
}

// ListObjects calls POST /stores/{store_id}/list-objects (or streamed-list-objects when
// ListStreamed is set) and records its latency and result size.
func (f *OpenFGA) ListObjects(ctx context.Context, user, relation, objectType string) (ListResult, error) {
	start := time.Now()
	res, err := f.listObjects(ctx, user, relation, objectType)
	metrics.ObserveFGAList(len(res.IDs), res.Complete, err, time.Since(start))
	return res, err
}

func (f *OpenFGA) listObjects(ctx context.Context, user, relation, objectType string) (ListResult, error) {
	storeID, modelID := f.storeAndModelFor(ctx)
	body, err := json.Marshal(listRequest{AuthorizationModelID: modelID, Type: objectType, Relation: relation,
		User: user, Consistency: consistency(ctx)})
	if err != nil {
		return ListResult{}, err
	}
	endpoint := "list-objects"
	if f.ListStreamed {
		endpoint = "streamed-list-objects"
	}
	url := fmt.Sprintf("%s/stores/%s/%s", f.APIURL, storeID, endpoint)
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, url, bytes.NewReader(body))
	if err != nil {
		return ListResult{}, err
	}
	req.Header.Set("Content-Type", "application/json")
	f.setAuth(req)
	start := time.Now()
	resp, err := f.listClient().Do(req)
	if err != nil {
		return ListResult{}, fmt.Errorf("%w: %v", ErrUnavailable, err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		msg, _ := io.ReadAll(io.LimitReader(resp.Body, 2048))
		return ListResult{}, fmt.Errorf("%w: openfga %s: %s", ErrUnavailable, resp.Status, strings.TrimSpace(string(msg)))
	}
	var objects []string
	if f.ListStreamed {
		objects, err = decodeStreamed(resp.Body)
	} else {
		var out struct {
			Objects []string `json:"objects"`
		}
		err = json.NewDecoder(resp.Body).Decode(&out)
		objects = out.Objects
	}
	if err != nil {
		return ListResult{}, fmt.Errorf("%w: list objects: %v", ErrUnavailable, err)
	}
	elapsed := time.Since(start)
	res := ListResult{IDs: stripType(objects, objectType), Complete: true}
	if !f.ListStreamed && len(objects) >= f.listMax() {
		res.Complete = false // exactly at the cap: there may be more
	}
	if elapsed >= f.listDeadline()*9/10 {
		res.Complete = false // the server may have stopped at its deadline
	}
	return res, nil
}

// decodeStreamed reads the newline-delimited {"result":{"object":...}} / {"error":{...}} stream.
func decodeStreamed(r io.Reader) ([]string, error) {
	dec := json.NewDecoder(r)
	var out []string
	for {
		var line streamedLine
		err := dec.Decode(&line)
		if errors.Is(err, io.EOF) {
			return out, nil
		}
		if err != nil {
			return nil, err
		}
		if line.Error != nil {
			return nil, fmt.Errorf("stream error %s: %s", strings.TrimSpace(string(line.Error.Code)), line.Error.Message)
		}
		if line.Result != nil && line.Result.Object != "" {
			out = append(out, line.Result.Object)
		}
	}
}

// stripType turns ["work_order:WO-1", ...] into ["WO-1", ...], dropping duplicates and objects of
// another type.
func stripType(objects []string, objectType string) []string {
	prefix := objectType + ":"
	seen := make(map[string]bool, len(objects))
	ids := make([]string, 0, len(objects))
	for _, o := range objects {
		id, ok := strings.CutPrefix(o, prefix)
		if !ok || seen[id] {
			continue
		}
		seen[id] = true
		ids = append(ids, id)
	}
	return ids
}
