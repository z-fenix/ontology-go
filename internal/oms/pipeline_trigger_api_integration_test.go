//go:build integration

package oms

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/acme/ontology/internal/auth"
	"github.com/acme/ontology/internal/pipeline"
)

func TestPipelineTriggerBranchesThroughTheAPI(t *testing.T) {
	ctx, pool, svc, store := setup(t)
	if _, err := pool.Exec(ctx, `TRUNCATE pipeline.definition, pipeline.dataset, pipeline.orchestration_event CASCADE`); err != nil {
		t.Fatal(err)
	}
	if _, err := svc.Publish(ctx, PublishInput{Ontology: "mro", GitCommit: "v1", Actor: "alice", Files: files(woYAML(""))}); err != nil {
		t.Fatal(err)
	}
	runner := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"snapshotId": "501"}`))
	}))
	t.Cleanup(runner.Close)
	exec := pipeline.NewExecutor(pool, pipeline.NewPGStore(pool))
	exec.Runner = pipeline.NewRunnerClient(runner.URL, "")
	orch := pipeline.NewOrchestrator(pool, exec, nil)
	h := NewHandler(svc, store, auth.HeaderAuthenticator{}, []string{"sys_admin"})
	h.SetPipelineExecutor(exec)
	h.SetOrchestrator(orch)
	srv := httptest.NewServer(h.Routes())
	t.Cleanup(srv.Close)

	post := func(path, body string) (int, string) {
		t.Helper()
		req, _ := http.NewRequest(http.MethodPost, srv.URL+"/api/v1/ontologies/mro"+path, strings.NewReader(body))
		req.Header.Set("X-Actor", "alice")
		req.Header.Set("X-Actor-Groups", "sys_admin")
		res, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer res.Body.Close()
		var answer json.RawMessage
		_ = json.NewDecoder(res.Body).Decode(&answer)
		return res.StatusCode, string(answer)
	}
	save := func(trigger string) (int, string) {
		t.Helper()
		return post("/pipelines", `{"apiName": "summary", "status": "ACTIVE", "triggers": {"upstreams": [`+trigger+`]},
  "nodes": [{"id": "src", "kind": "SOURCE", "config": {"sourceKind": "INLINE", "inlineRows": [{"id": "1"}]}},
            {"id": "out", "kind": "OUTPUT", "config": {"targetKind": "ICEBERG_DATASET", "datasetName": "summary"}}],
  "edges": [{"id": "e1", "source": "src", "target": "out"}]}`)
	}
	for _, refused := range []string{
		`{"kind": "OBJECT_TYPE", "name": "WorkOrder", "branch": "staging"}`,
		`{"kind": "ICEBERG_DATASET", "name": "orders", "branch": "no branch"}`,
	} {
		if status, body := save(refused); status != http.StatusBadRequest || !strings.Contains(body, "INVALID_PIPELINE_TRIGGER") {
			t.Errorf("%s: %d %s, want 400 INVALID_PIPELINE_TRIGGER", refused, status, body)
		}
	}
	if status, body := save(`{"kind": "OBJECT_TYPE", "name": "WorkOrder", "branch": "main"}`); status != http.StatusOK {
		t.Errorf("object type on main: %d %s", status, body)
	}
	if status, body := save(`{"kind": "ICEBERG_DATASET", "name": "orders", "branch": "staging", "debounceSeconds": 1}`); status != http.StatusOK {
		t.Fatalf("dataset branch: %d %s", status, body)
	}

	if _, err := exec.Datasets.UpsertDataset(ctx, pipeline.DatasetRecord{Ontology: "mro", Name: "orders"}); err != nil {
		t.Fatal(err)
	}
	ont, err := store.GetActiveCompiled(ctx, "mro")
	if err != nil {
		t.Fatal(err)
	}
	triggered := func(when string, want int) {
		t.Helper()
		if got, err := orch.ReconcileTriggerSubscriptions(ctx, ont); err != nil || got != want {
			t.Fatalf("%s: %d events, %v; want %d", when, got, err, want)
		}
	}
	if status, body := post("/datasets/orders/branches/feat/merge", `{"targetBranch": "main"}`); status != http.StatusOK {
		t.Fatalf("merge into main: %d %s", status, body)
	}
	triggered("merge into main", 0)
	if status, body := post("/datasets/orders/branches/feat/merge", `{"targetBranch": "staging"}`); status != http.StatusOK {
		t.Fatalf("merge into staging: %d %s", status, body)
	}
	triggered("merge into staging", 1)
}
