//go:build integration

package oms

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/acme/ontology/internal/auth"
	"github.com/acme/ontology/internal/connector"
	"github.com/acme/ontology/internal/indexer"
	"github.com/acme/ontology/internal/spec"
	"github.com/acme/ontology/internal/tenant"
)

func TestIntegrationHyperAutoDiscoveryBootstrapAndRLS(t *testing.T) {
	ctx, pool, svc, store := setup(t)
	ctxDefault := tenant.WithStrictRLS(tenant.WithOrg(ctx, tenant.DefaultOrgID), true)
	_, _ = pool.Exec(ctxDefault, `INSERT INTO iam.organization (id, name, status) VALUES ('org_isolated', 'Isolated Org', 'ACTIVE') ON CONFLICT (id) DO NOTHING`)
	ctxOrgB := tenant.WithStrictRLS(tenant.WithOrg(ctx, "org_isolated"), true)

	// Create a live isolated PostgreSQL schema simulating an external ERP source database.
	_, err := pool.Exec(ctx, `
DROP SCHEMA IF EXISTS hyperauto_src CASCADE;
CREATE SCHEMA hyperauto_src;
CREATE TABLE hyperauto_src.customers (
  customer_id UUID PRIMARY KEY,
  display_name TEXT NOT NULL,
  updated_at TIMESTAMPTZ NOT NULL DEFAULT now()
);
COMMENT ON TABLE hyperauto_src.customers IS 'ERP customer master table';
CREATE TABLE hyperauto_src.orders (
  order_id BIGINT PRIMARY KEY,
  customer_id UUID NOT NULL REFERENCES hyperauto_src.customers(customer_id),
  total_amount NUMERIC(12,2) NOT NULL,
  modified_at TIMESTAMPTZ NOT NULL DEFAULT now()
);
CREATE TABLE hyperauto_src.order_items (
  order_id BIGINT NOT NULL,
  line_no INTEGER NOT NULL,
  line_uid UUID NOT NULL,
  sku TEXT NOT NULL,
  PRIMARY KEY (order_id, line_no)
);
`)
	if err != nil {
		t.Fatalf("create hyperauto_src schema: %v", err)
	}
	t.Cleanup(func() {
		_, _ = pool.Exec(context.Background(), `DROP SCHEMA IF EXISTS hyperauto_src CASCADE`)
	})

	// Wire DiscoverPostgresQuerier against the live test PG pool for deterministic integration verification.
	svc.SetConnectorDiscoverer(func(c context.Context, _ connector.Addresses, name string, _ spec.Connector, opts indexer.DiscoverOptions) (*indexer.DiscoveryReport, error) {
		return indexer.DiscoverPostgresQuerier(c, name, pool, opts)
	})

	// Publish initial minimal ontology on main with erp_pg connector.
	ontYAML := `ontology:
  apiName: hyper_erp
  displayName: Hyper ERP
  connectors:
    erp_pg:
      kind: postgres
`
	seedObjYAML := `objectType:
  apiName: SeedEntity
  displayName: Seed Entity
  primaryKey: id
  titleProperty: id
  properties:
    id: { type: string, required: true }
`
	if _, err := svc.Publish(ctxDefault, PublishInput{
		Ontology:  "hyper_erp",
		GitCommit: "init-v1",
		Actor:     "alice",
		Files: []SourceFile{
			{Path: "ontology.yaml", Content: ontYAML},
			{Path: "object-types/seed-entity.yaml", Content: seedObjYAML},
		},
	}); err != nil {
		t.Fatalf("publish hyper_erp: %v", err)
	}

	// Create draft branch with slash in name.
	if _, err := svc.CreateBranch(ctxDefault, "hyper_erp", "feat/erp-hyperauto", "alice"); err != nil {
		t.Fatalf("CreateBranch: %v", err)
	}

	h := NewHandler(svc, store, auth.HeaderAuthenticator{}, []string{"sys_admin"})
	routes := h.Routes()

	doReq := func(method, url string, body any, org string) *httptest.ResponseRecorder {
		t.Helper()
		var buf bytes.Buffer
		if body != nil {
			_ = json.NewEncoder(&buf).Encode(body)
		}
		req := httptest.NewRequest(method, url, &buf)
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("X-Actor", "alice")
		req.Header.Set("X-Actor-Groups", "sys_admin")
		if org != "" {
			req.Header.Set(tenant.OrgHeader, org)
		}
		rec := httptest.NewRecorder()
		routes.ServeHTTP(rec, req)
		return rec
	}

	// 1. Live PostgreSQL metadata discovery against hyperauto_src.
	discRec := doReq(http.MethodPost, "/api/v1/ontologies/hyper_erp/connectors/erp_pg/discover", HyperAutoDiscoverRequest{
		Branch: "feat/erp-hyperauto",
		Schema: "hyperauto_src",
	}, tenant.DefaultOrgID)
	if discRec.Code != http.StatusOK {
		t.Fatalf("discover expected 200, got %d: %s", discRec.Code, discRec.Body.String())
	}
	var rep indexer.DiscoveryReport
	if err := json.Unmarshal(discRec.Body.Bytes(), &rep); err != nil {
		t.Fatalf("decode discover response: %v", err)
	}
	if len(rep.Tables) != 3 {
		t.Fatalf("expected 3 tables in hyperauto_src, got %d: %+v", len(rep.Tables), rep.Tables)
	}
	var foundComposite bool
	for _, tbl := range rep.Tables {
		if tbl.Name == "order_items" {
			foundComposite = true
			if tbl.Status != indexer.DiscoverStatusRequiresKeySelection {
				t.Fatalf("expected composite PK table order_items to require key selection, got %q", tbl.Status)
			}
		}
	}
	if !foundComposite {
		t.Fatalf("order_items table missing from discovery report")
	}
	if len(rep.SuggestedLinks) != 1 {
		t.Fatalf("expected 1 FK suggested link (orders -> customers), got %+v", rep.SuggestedLinks)
	}

	// 2. Main branch hard lock -> 403 HYPERAUTO_MAIN_FORBIDDEN.
	mainRec := doReq(http.MethodPost, "/api/v1/ontologies/hyper_erp/branches/main/hyperauto/bootstrap", HyperAutoBootstrapRequest{
		Connector: "erp_pg",
		Schema:    "hyperauto_src",
	}, tenant.DefaultOrgID)
	if mainRec.Code != http.StatusForbidden || !strings.Contains(mainRec.Body.String(), "HYPERAUTO_MAIN_FORBIDDEN") {
		t.Fatalf("expected 403 HYPERAUTO_MAIN_FORBIDDEN, got %d: %s", mainRec.Code, mainRec.Body.String())
	}

	// 3. Unresolved composite PK without selectedPrimaryKey -> 422 COMPOSITE_PK_REQUIRES_KEY_SELECTION.
	compRec := doReq(http.MethodPost, "/api/v1/ontologies/hyper_erp/branches/feat/erp-hyperauto/hyperauto/bootstrap", HyperAutoBootstrapRequest{
		Connector: "erp_pg",
		Schema:    "hyperauto_src",
	}, tenant.DefaultOrgID)
	if compRec.Code != http.StatusUnprocessableEntity || !strings.Contains(compRec.Body.String(), "COMPOSITE_PK_REQUIRES_KEY_SELECTION") {
		t.Fatalf("expected 422 COMPOSITE_PK_REQUIRES_KEY_SELECTION, got %d: %s", compRec.Code, compRec.Body.String())
	}

	// 4. polishLabels: true with unconfigured LLM provider -> 503 LLM_PROVIDER_NOT_CONFIGURED.
	polRec := doReq(http.MethodPost, "/api/v1/ontologies/hyper_erp/branches/feat/erp-hyperauto/hyperauto/bootstrap", HyperAutoBootstrapRequest{
		Connector:    "erp_pg",
		Schema:       "hyperauto_src",
		PolishLabels: true,
		Tables: []HyperAutoTableSelection{
			{Table: "hyperauto_src.customers"},
		},
	}, tenant.DefaultOrgID)
	if polRec.Code != http.StatusServiceUnavailable || !strings.Contains(polRec.Body.String(), "LLM_PROVIDER_NOT_CONFIGURED") {
		t.Fatalf("expected 503 LLM_PROVIDER_NOT_CONFIGURED, got %d: %s", polRec.Code, polRec.Body.String())
	}

	// 5. Positive bootstrap on slash branch with explicit selectedPrimaryKey for composite-PK order_items.
	bootRec := doReq(http.MethodPost, "/api/v1/ontologies/hyper_erp/branches/feat/erp-hyperauto/hyperauto/bootstrap", HyperAutoBootstrapRequest{
		Connector: "erp_pg",
		Schema:    "hyperauto_src",
		Tables: []HyperAutoTableSelection{
			{Table: "hyperauto_src.customers"},
			{Table: "hyperauto_src.orders"},
			{Table: "hyperauto_src.order_items", SelectedPrimaryKey: "line_uid"},
		},
	}, tenant.DefaultOrgID)
	if bootRec.Code != http.StatusOK {
		t.Fatalf("bootstrap expected 200, got %d: %s", bootRec.Code, bootRec.Body.String())
	}
	var bootResp HyperAutoBootstrapResponse
	if err := json.Unmarshal(bootRec.Body.Bytes(), &bootResp); err != nil {
		t.Fatalf("decode bootstrap response: %v", err)
	}
	if !bootResp.Valid || bootResp.SavedVersion < 2 || len(bootResp.AddedObjectTypes) != 3 || len(bootResp.AddedLinkTypes) != 1 {
		t.Fatalf("unexpected bootstrap response: %+v", bootResp)
	}

	// 6. Add live physical column to hyperauto_src.orders and verify lossless incremental re-scan!
	if _, err := pool.Exec(ctx, `ALTER TABLE hyperauto_src.orders ADD COLUMN priority_level INTEGER`); err != nil {
		t.Fatalf("alter table add column: %v", err)
	}
	rescanRec := doReq(http.MethodPost, "/api/v1/ontologies/hyper_erp/branches/feat/erp-hyperauto/hyperauto/bootstrap", HyperAutoBootstrapRequest{
		Connector: "erp_pg",
		Schema:    "hyperauto_src",
		Tables: []HyperAutoTableSelection{
			{Table: "hyperauto_src.orders"},
		},
	}, tenant.DefaultOrgID)
	if rescanRec.Code != http.StatusOK {
		t.Fatalf("incremental rescan expected 200, got %d: %s", rescanRec.Code, rescanRec.Body.String())
	}
	var rescanResp HyperAutoBootstrapResponse
	if err := json.Unmarshal(rescanRec.Body.Bytes(), &rescanResp); err != nil {
		t.Fatalf("decode rescan response: %v", err)
	}
	if len(rescanResp.AddedObjectTypes) != 0 || len(rescanResp.UpdatedObjectTypes) != 1 || len(rescanResp.AddedProperties) != 1 || rescanResp.AddedProperties[0].Property != "priorityLevel" {
		t.Fatalf("expected incremental rescan to add only priorityLevel on Orders, got %+v", rescanResp)
	}

	// 7. Closed branch must return 403 HYPERAUTO_MAIN_FORBIDDEN.
	if _, err := svc.CloseBranchBy(ctxDefault, "hyper_erp", "feat/erp-hyperauto", "alice"); err != nil {
		t.Fatalf("CloseBranchBy: %v", err)
	}
	closedRec := doReq(http.MethodPost, "/api/v1/ontologies/hyper_erp/branches/feat/erp-hyperauto/hyperauto/bootstrap", HyperAutoBootstrapRequest{
		Connector: "erp_pg",
		Schema:    "hyperauto_src",
	}, tenant.DefaultOrgID)
	if closedRec.Code != http.StatusForbidden || !strings.Contains(closedRec.Body.String(), "HYPERAUTO_MAIN_FORBIDDEN") {
		t.Fatalf("expected 403 HYPERAUTO_MAIN_FORBIDDEN on CLOSED branch, got %d: %s", closedRec.Code, closedRec.Body.String())
	}

	// 8. Verify studio audit recorded HYPERAUTO_DISCOVER & HYPERAUTO_BOOTSTRAP under default org and is invisible to org_isolated (strict RLS).
	defaultAudit, err := store.ListStudioAudit(ctxDefault, "hyper_erp", 20)
	if err != nil {
		t.Fatalf("ListStudioAudit default: %v", err)
	}
	var sawDiscover, sawBootstrap bool
	for _, e := range defaultAudit {
		if e.Action == "HYPERAUTO_DISCOVER" {
			sawDiscover = true
		}
		if e.Action == "HYPERAUTO_BOOTSTRAP" {
			sawBootstrap = true
		}
	}
	if !sawDiscover || !sawBootstrap {
		t.Fatalf("expected HYPERAUTO_DISCOVER and HYPERAUTO_BOOTSTRAP in studio_audit, got %+v", defaultAudit)
	}
	isoAudit, err := store.ListStudioAudit(ctxOrgB, "hyper_erp", 20)
	if err != nil {
		t.Fatalf("ListStudioAudit org_isolated: %v", err)
	}
	if len(isoAudit) != 0 {
		t.Fatalf("RLS leak: org_isolated saw %d studio_audit rows from default org", len(isoAudit))
	}
}
