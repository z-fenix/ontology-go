//go:build integration

package oms_test

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/acme/ontology/internal/auth"
	"github.com/acme/ontology/internal/oms"
	"github.com/acme/ontology/internal/pipeline"
	"github.com/acme/ontology/internal/tenant"
)

// Organizations other than the default one cannot save a pipeline that reads tables of the deployment, but can
// still pause one from before.
func TestIntegrationPipelinesOnTablesOfTheDeployment(t *testing.T) {
	dsn := os.Getenv("ONTO_TEST_DSN")
	if dsn == "" {
		t.Skip("ONTO_TEST_DSN not set")
	}
	ctx := context.Background()
	pool, err := pgxpool.New(ctx, dsn)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(pool.Close)
	t.Setenv("ONTO_STRICT_RLS", "true")
	const org, ont = "org_pipeline_tables", "pipeline_tables_demo"
	clean := func() {
		for _, q := range []string{
			`DELETE FROM pipeline.definition WHERE ontology = $1`,
			`DELETE FROM oms.type_registry WHERE ontology = $1`,
			`DELETE FROM oms.applied_migration WHERE ontology = $1`,
			`DELETE FROM oms.ontology_version_file WHERE ontology = $1`,
			`DELETE FROM oms.ontology_version WHERE ontology = $1`,
			`DELETE FROM oms.ontology WHERE api_name = $1`,
		} {
			if _, err := pool.Exec(ctx, q, ont); err != nil {
				t.Errorf("%s: %v", q, err)
			}
		}
		if _, err := pool.Exec(ctx, `DROP TABLE IF EXISTS obj.`+ont+`__order`); err != nil {
			t.Error(err)
		}
	}
	clean()
	t.Cleanup(clean)

	store := oms.NewStore(pool)
	svc := oms.NewService(store)
	h := oms.NewHandler(svc, store, auth.HeaderAuthenticator{}, []string{"sys_admin"})
	h.SetPipelineExecutor(pipeline.NewExecutor(pool, pipeline.NewPGStore(pool)))
	srv := httptest.NewServer(h.Routes())
	t.Cleanup(srv.Close)
	files := []oms.SourceFile{
		{Path: "ontology.yaml", Content: "ontology:\n  apiName: " + ont + "\n  displayName: Tables\n"},
		{Path: "objects.yaml", Content: "objectTypes:\n  - apiName: Order\n    displayName: Order\n    primaryKey: id\n    titleProperty: id\n    properties:\n      id: { type: string, required: true }\n"},
	}
	for _, o := range []string{org, tenant.DefaultOrgID} {
		if _, err := svc.Publish(tenant.WithOrg(ctx, o), oms.PublishInput{Ontology: ont, Files: files, Actor: "alice"}); err != nil {
			t.Fatal(err)
		}
	}

	for _, tc := range []struct {
		org, table, status string
		want               int
	}{
		{org, "staging.orders", "ACTIVE", http.StatusForbidden},
		{org, "public.orders", "", http.StatusForbidden},
		{org, "staging.orders", "PAUSED", http.StatusOK},
		{org, "obj." + ont + "__order", "ACTIVE", http.StatusOK},
		{tenant.DefaultOrgID, "staging.orders", "ACTIVE", http.StatusOK},
	} {
		body := `{"apiName":"orders","status":"` + tc.status + `","nodes":[{"id":"src","kind":"SOURCE","config":{"sourceKind":"PG_TABLE","tableName":"` + tc.table + `"}}],"edges":[]}`
		req, _ := http.NewRequest(http.MethodPost, srv.URL+"/api/v1/ontologies/"+ont+"/pipelines", strings.NewReader(body))
		req.Header.Set("X-Actor", "alice")
		req.Header.Set("X-Actor-Groups", "sys_admin")
		req.Header.Set("X-Org-Id", tc.org)
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		got, _ := io.ReadAll(resp.Body)
		resp.Body.Close()
		if resp.StatusCode != tc.want || tc.want == http.StatusForbidden && !strings.Contains(string(got), "PIPELINE_TABLE_NOT_PERMITTED") {
			t.Errorf("%s saves a pipeline on %s as %q: %d %s; want %d", tc.org, tc.table, tc.status, resp.StatusCode, got, tc.want)
		}
	}
}
