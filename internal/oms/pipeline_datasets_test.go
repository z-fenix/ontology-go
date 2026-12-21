package oms

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/acme/ontology/internal/audit"
	"github.com/acme/ontology/internal/auth"
	"github.com/acme/ontology/internal/pipeline"
)

func TestDatasetMarkingsReadAuditAndBranchDivergedEnforcement(t *testing.T) {
	// Mock pipeline-runner returning dataset preview and 409 BRANCH_DIVERGED on diverged merge.
	mockRunner := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/v1/datasets/create":
			_ = json.NewEncoder(w).Encode(map[string]any{"warehouseLocation": "s3://ontology-attachments/iceberg/default/mro/secret_metrics"})
		case "/v1/datasets/preview":
			_ = json.NewEncoder(w).Encode(pipeline.DatasetPreviewResult{
				Dataset:    "secret_metrics",
				Branch:     "main",
				SnapshotID: 1001,
				Columns:    []string{"id", "cost"},
				Rows:       []map[string]any{{"id": "WO-1", "cost": 420.0}},
			})
		case "/v1/datasets/branches/merge":
			w.WriteHeader(http.StatusConflict)
			_ = json.NewEncoder(w).Encode(map[string]any{"code": "BRANCH_DIVERGED", "message": "branches diverged; fast-forward refused"})
		default:
			http.NotFound(w, r)
		}
	}))
	defer mockRunner.Close()

	h := NewHandler(nil, nil, auth.HeaderAuthenticator{}, []string{"sys_admin"})
	exec := pipeline.NewExecutor(nil, pipeline.NewMemoryStore())
	exec.RequireRunner = true
	exec.Runner = pipeline.NewRunnerClient(mockRunner.URL, "")
	h.SetPipelineExecutor(exec)
	readAudit := audit.NewMemoryReadAuditStore()
	h.SetReadAuditStore(readAudit)
	h.SetPipelineRunnerToken("cb-secret-token")

	srv := httptest.NewServer(h.Routes())
	defer srv.Close()

	// 1. Owner creates a restricted dataset with Markings.
	createBody := `{"name":"secret_metrics","displayName":"Secret Metrics","markings":["COMPARTMENT:FINANCE"]}`
	req, _ := http.NewRequest(http.MethodPost, srv.URL+"/api/v1/ontologies/mro/datasets", bytes.NewBufferString(createBody))
	req.Header.Set("X-Actor", "alice")
	req.Header.Set("X-Actor-Groups", "sys_admin")
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatalf("create dataset request: %v", err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusCreated {
		t.Fatalf("create dataset status = %d, want 201", resp.StatusCode)
	}

	// 2. Caller WITHOUT COMPARTMENT:FINANCE marking is blocked with 403 MARKING_REQUIRED.
	prevReq, _ := http.NewRequest(http.MethodGet, srv.URL+"/api/v1/ontologies/mro/datasets/secret_metrics/preview", nil)
	prevReq.Header.Set("X-Actor", "bob")
	prevReq.Header.Set("X-Actor-Groups", "analyst")
	resp, err = http.DefaultClient.Do(prevReq)
	if err != nil {
		t.Fatalf("preview without marking: %v", err)
	}
	var errPayload map[string]any
	_ = json.NewDecoder(resp.Body).Decode(&errPayload)
	resp.Body.Close()
	if resp.StatusCode != http.StatusForbidden {
		t.Fatalf("expected 403 MARKING_REQUIRED, got %d (%v)", resp.StatusCode, errPayload)
	}

	// 3. Caller WITH COMPARTMENT:FINANCE marking succeeds AND records a Level-3 MLPS read audit event.
	okReq, _ := http.NewRequest(http.MethodGet, srv.URL+"/api/v1/ontologies/mro/datasets/secret_metrics/preview?limit=10", nil)
	okReq.Header.Set("X-Actor", "carol")
	okReq.Header.Set("X-Actor-Groups", "analyst")
	okReq.Header.Set("X-Actor-Markings", "COMPARTMENT:FINANCE")
	okReq.Header.Set("X-Onto-Channel", "CONSOLE")
	resp, err = http.DefaultClient.Do(okReq)
	if err != nil {
		t.Fatalf("preview with marking: %v", err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("expected 200 OK with marking, got %d", resp.StatusCode)
	}
	events, _ := readAudit.ListReads(t.Context(), audit.ReadAuditFilter{OrgID: "default", Ontology: "mro"})
	if len(events) != 1 || events[0].Operation != "DATASET_PREVIEW" || events[0].ObjectType != "dataset:secret_metrics" || events[0].ReturnedCount != 1 {
		t.Fatalf("expected DATASET_PREVIEW read audit entry, got %+v", events)
	}

	// 4. Diverged Fast-Forward merge preserves HTTP 409 BRANCH_DIVERGED.
	mergeReq, _ := http.NewRequest(http.MethodPost, srv.URL+"/api/v1/ontologies/mro/datasets/secret_metrics/branches/feat_div/merge", bytes.NewBufferString(`{"targetBranch":"main"}`))
	mergeReq.Header.Set("X-Actor", "alice")
	mergeReq.Header.Set("X-Actor-Groups", "sys_admin")
	resp, err = http.DefaultClient.Do(mergeReq)
	if err != nil {
		t.Fatalf("merge branch: %v", err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusConflict {
		t.Fatalf("expected 409 BRANCH_DIVERGED, got %d", resp.StatusCode)
	}

	// 5. Internal materialize callback rejects invalid bearer token with 401.
	matReq, _ := http.NewRequest(http.MethodPost, srv.URL+"/internal/pipelines/runs/prun_1/materialize", bytes.NewBufferString(`{}`))
	matReq.Header.Set("Authorization", "Bearer wrong-token")
	resp, err = http.DefaultClient.Do(matReq)
	if err != nil {
		t.Fatalf("materialize callback: %v", err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusUnauthorized {
		t.Fatalf("expected 401 on wrong callback token, got %d", resp.StatusCode)
	}
}
