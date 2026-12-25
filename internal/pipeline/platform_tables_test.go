package pipeline

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/acme/ontology/internal/tenant"
)

func tableSource(table string) *PipelineDefinition {
	return &PipelineDefinition{Ontology: "mro", APIName: "orders", Nodes: []PipelineNode{
		{ID: "src", Kind: NodeSource, Config: NodeConfig{SourceKind: "pg_table", TableName: table}}}}
}

func TestTablesOfTheDeploymentAreForTheDefaultOrganization(t *testing.T) {
	var jobs []RunnerJobRequest
	runner := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var job RunnerJobRequest
		_ = json.NewDecoder(r.Body).Decode(&job)
		jobs = append(jobs, job)
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"id":"` + job.RunID + `","status":"QUEUED"}`))
	}))
	defer runner.Close()

	for _, tc := range []struct {
		org, table string
		allowed    bool
	}{
		{"default", "staging.orders", true},
		{"default", "public.orders", true},
		{"default", "obj.mro__order", true},
		{"acme", "obj.mro__order", true},
		{"acme", "staging.orders", false},
		{"acme", "public.orders", false},
	} {
		jobs = nil
		store := NewMemoryStore()
		exec := NewExecutor(nil, store)
		exec.RequireRunner, exec.Runner = true, NewRunnerClient(runner.URL, "token")
		ctx := tenant.WithOrg(context.Background(), tc.org)
		def, err := store.UpsertDefinition(ctx, *tableSource(tc.table))
		if err != nil {
			t.Fatal(err)
		}
		_, previewErr := exec.Preview(ctx, nil, def, 10)
		run, runErr := exec.Run(ctx, nil, def, "alice")
		if tc.allowed {
			if previewErr != nil || runErr != nil || len(jobs) != 2 || jobs[0].OrgID != tc.org || jobs[1].OrgID != tc.org {
				t.Errorf("%s reads %s: preview %v, run %v, jobs %+v", tc.org, tc.table, previewErr, runErr, jobs)
			}
			continue
		}
		for _, err := range []error{previewErr, runErr} {
			var refused *RunnerAPIError
			if !errors.As(err, &refused) || refused.Status != http.StatusForbidden || refused.Code != "PIPELINE_TABLE_NOT_PERMITTED" || !strings.Contains(refused.Message, tc.table) {
				t.Errorf("%s reads %s: %v; want 403 PIPELINE_TABLE_NOT_PERMITTED", tc.org, tc.table, err)
			}
		}
		if len(jobs) != 0 {
			t.Errorf("%s reads %s: %d jobs were sent", tc.org, tc.table, len(jobs))
		}
		if run == nil || run.Status != "FAILED" || !strings.Contains(run.ErrorMessage, tc.table) { // the list of runs says why
			t.Errorf("%s reads %s: run = %+v", tc.org, tc.table, run)
		}
	}
}
