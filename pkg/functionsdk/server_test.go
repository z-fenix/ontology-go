package functionsdk

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
)

func TestServerManifestActionQueryAndRejection(t *testing.T) {
	srv := NewServer(Options{Token: "secret-tok"})
	srv.RegisterAction("approveItem", "Approve a domain item", func(_ context.Context, req *Request) ([]Edit, error) {
		if !req.Actor.HasGroup("approvers") {
			return nil, Reject("APPROVER_REQUIRED", "only approvers may approve")
		}
		item := req.Objects["item"]
		return []Edit{{
			Op:              OpModify,
			Type:            item.Type,
			PK:              item.PK,
			ExpectedVersion: Ptr(item.Version),
			Changes:         map[string]any{"status": "APPROVED"},
		}}, nil
	})
	srv.RegisterQuery("scoreRisk", "Compute a risk score", func(_ context.Context, req *Request) (any, error) {
		return map[string]any{"score": FloatVal(req.Params, "weight") * 10}, nil
	})

	ts := httptest.NewServer(srv.Handler())
	defer ts.Close()

	// 1. Manifest introspection (GET /functions)
	resp, err := http.Get(ts.URL + "/functions")
	if err != nil || resp.StatusCode != http.StatusOK {
		t.Fatalf("manifest resp = %v, err = %v", resp, err)
	}
	var man struct {
		Functions []ManifestEntry `json:"functions"`
	}
	_ = json.NewDecoder(resp.Body).Decode(&man)
	resp.Body.Close()
	if len(man.Functions) != 2 {
		t.Fatalf("manifest functions = %+v, want 2", man.Functions)
	}

	// 2. Unauthorized without bearer token
	unauth, _ := http.Post(ts.URL+"/functions/approveItem", "application/json", bytes.NewReader([]byte(`{}`)))
	if unauth.StatusCode != http.StatusUnauthorized {
		t.Fatalf("expected 401 without token, got %d", unauth.StatusCode)
	}
	unauth.Body.Close()

	// 3. Action rejected (422) when actor lacks approvers group
	doPost := func(path string, payload any) *http.Response {
		b, _ := json.Marshal(payload)
		req, _ := http.NewRequest(http.MethodPost, ts.URL+path, bytes.NewReader(b))
		req.Header.Set("Authorization", "Bearer secret-tok")
		req.Header.Set("Content-Type", "application/json")
		r, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		return r
	}

	rej := doPost("/functions/approveItem", map[string]any{
		"kind":    "action",
		"actor":   map[string]any{"id": "bob", "kind": "USER", "groups": []string{"sales"}},
		"objects": map[string]any{"item": map[string]any{"type": "Item", "pk": "I-1", "version": 2, "props": map[string]any{}}},
	})
	if rej.StatusCode != http.StatusUnprocessableEntity {
		t.Fatalf("expected 422, got %d", rej.StatusCode)
	}
	rej.Body.Close()

	// 4. Action succeeds for approvers
	okResp := doPost("/functions/approveItem", map[string]any{
		"kind":    "action",
		"actor":   map[string]any{"id": "chen", "kind": "USER", "groups": []string{"approvers"}},
		"objects": map[string]any{"item": map[string]any{"type": "Item", "pk": "I-1", "version": 2, "props": map[string]any{}}},
	})
	if okResp.StatusCode != http.StatusOK {
		t.Fatalf("expected 200, got %d", okResp.StatusCode)
	}
	var actOut struct {
		Edits []Edit `json:"edits"`
	}
	_ = json.NewDecoder(okResp.Body).Decode(&actOut)
	okResp.Body.Close()
	if len(actOut.Edits) != 1 || actOut.Edits[0].Changes["status"] != "APPROVED" {
		t.Fatalf("unexpected edits: %+v", actOut.Edits)
	}

	// 5. Query succeeds
	qResp := doPost("/functions/scoreRisk", map[string]any{
		"kind":   "query",
		"params": map[string]any{"weight": 2.5},
	})
	if qResp.StatusCode != http.StatusOK {
		t.Fatalf("expected 200 on query, got %d", qResp.StatusCode)
	}
	var qOut struct {
		Output map[string]any `json:"output"`
	}
	_ = json.NewDecoder(qResp.Body).Decode(&qOut)
	qResp.Body.Close()
	if qOut.Output["score"] != float64(25) {
		t.Fatalf("unexpected query output: %+v", qOut.Output)
	}
}
