package functionsdk

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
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

func TestServerMultiInputTransformJSONBatchAndS3Parquet(t *testing.T) {
	srv := NewServer(Options{Token: "xform-tok"})
	srv.RegisterTransform("joinOrdersAndRates", "Join orders with rates", func(_ context.Context, req *TransformRequest) ([]map[string]any, error) {
		rateByCode := map[string]float64{}
		for _, r := range req.Input("rates") {
			rateByCode[fmt.Sprint(r["code"])] = FloatVal(r, "rate")
		}
		var out []map[string]any
		for _, o := range req.Input("orders") {
			qty := FloatVal(o, "qty")
			if qty < 0 {
				return nil, Reject("NEGATIVE_QTY", "qty must be >= 0")
			}
			code := fmt.Sprint(o["code"])
			out = append(out, map[string]any{
				"order_id": fmt.Sprint(o["order_id"]),
				"total":    qty * rateByCode[code],
			})
		}
		return out, nil
	})
	ts := httptest.NewServer(srv.Handler())
	defer ts.Close()

	// 1. GET /functions includes kind: "transform" and GET /healthz includes transforms list.
	manResp, err := http.Get(ts.URL + "/functions")
	if err != nil || manResp.StatusCode != http.StatusOK {
		t.Fatalf("GET /functions failed: %v", err)
	}
	var man struct {
		Functions []ManifestEntry `json:"functions"`
	}
	_ = json.NewDecoder(manResp.Body).Decode(&man)
	manResp.Body.Close()
	if len(man.Functions) != 1 || man.Functions[0].Kind != "transform" || man.Functions[0].Ref != "joinOrdersAndRates" {
		t.Fatalf("unexpected transform manifest: %+v", man.Functions)
	}

	hzResp, err := http.Get(ts.URL + "/healthz")
	if err != nil || hzResp.StatusCode != http.StatusOK {
		t.Fatalf("GET /healthz failed: %v", err)
	}
	var hz struct {
		Transforms []string `json:"transforms"`
	}
	_ = json.NewDecoder(hzResp.Body).Decode(&hz)
	hzResp.Body.Close()
	if len(hz.Transforms) != 1 || hz.Transforms[0] != "joinOrdersAndRates" {
		t.Fatalf("unexpected healthz transforms: %+v", hz.Transforms)
	}

	doPost := func(path string, payload any) *http.Response {
		b, _ := json.Marshal(payload)
		req, _ := http.NewRequest(http.MethodPost, ts.URL+path, bytes.NewReader(b))
		req.Header.Set("Authorization", "Bearer xform-tok")
		req.Header.Set("Content-Type", "application/json")
		r, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		return r
	}

	// 2. Multi-input JSON_BATCH
	jResp := doPost("/transforms/joinOrdersAndRates", map[string]any{
		"mode": "JSON_BATCH",
		"inputs": map[string]any{
			"orders": []map[string]any{{"order_id": "O-1", "code": "ENG", "qty": 3}},
			"rates":  []map[string]any{{"code": "ENG", "rate": 200}},
		},
	})
	if jResp.StatusCode != http.StatusOK {
		t.Fatalf("JSON_BATCH transform status = %d", jResp.StatusCode)
	}
	var jOut struct {
		Rows []map[string]any `json:"rows"`
	}
	_ = json.NewDecoder(jResp.Body).Decode(&jOut)
	jResp.Body.Close()
	if len(jOut.Rows) != 1 || jOut.Rows[0]["order_id"] != "O-1" || jOut.Rows[0]["total"] != float64(600) {
		t.Fatalf("unexpected JSON_BATCH output: %+v", jOut.Rows)
	}

	// 3. Multi-input S3_PARQUET pure-Go parquet-go round-trip
	ordersPQ, err := encodeTransformParquet([]map[string]any{
		{"order_id": "O-PQ", "code": "AVN", "qty": float64(5)},
	})
	if err != nil {
		t.Fatalf("encode orders parquet: %v", err)
	}
	ratesPQ, err := encodeTransformParquet([]map[string]any{
		{"code": "AVN", "rate": float64(150)},
	})
	if err != nil {
		t.Fatalf("encode rates parquet: %v", err)
	}
	var uploadedOut []byte
	mockS3 := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/orders.parquet":
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write(ordersPQ)
		case "/rates.parquet":
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write(ratesPQ)
		case "/out.parquet":
			var buf bytes.Buffer
			_, _ = buf.ReadFrom(r.Body)
			uploadedOut = buf.Bytes()
			w.WriteHeader(http.StatusOK)
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer mockS3.Close()

	pqResp := doPost("/transforms/joinOrdersAndRates", map[string]any{
		"mode": "S3_PARQUET",
		"inputUrls": map[string]string{
			"orders": mockS3.URL + "/orders.parquet",
			"rates":  mockS3.URL + "/rates.parquet",
		},
		"outputUrl": mockS3.URL + "/out.parquet",
	})
	if pqResp.StatusCode != http.StatusOK {
		t.Fatalf("S3_PARQUET transform status = %d", pqResp.StatusCode)
	}
	var pqOut struct {
		RowsWritten int `json:"rowsWritten"`
	}
	_ = json.NewDecoder(pqResp.Body).Decode(&pqOut)
	pqResp.Body.Close()
	if pqOut.RowsWritten != 1 {
		t.Fatalf("expected rowsWritten=1, got %d", pqOut.RowsWritten)
	}
	decodedOut, err := decodeTransformParquet(uploadedOut)
	if err != nil {
		t.Fatalf("decode uploaded parquet: %v", err)
	}
	if len(decodedOut) != 1 || decodedOut[0]["order_id"] != "O-PQ" || decodedOut[0]["total"] != float64(750) {
		t.Fatalf("unexpected S3_PARQUET output rows: %+v", decodedOut)
	}
}
