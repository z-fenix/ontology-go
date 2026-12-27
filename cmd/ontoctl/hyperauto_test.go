package main

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/acme/ontology/internal/indexer"
	"github.com/acme/ontology/internal/oms"
)

func TestHyperAutoCLIDiscoverAndBootstrap(t *testing.T) {
	var lastDiscoverPath string
	var lastBootstrapPath string
	var lastBootstrapReq oms.HyperAutoBootstrapRequest

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method == http.MethodPost && strings.HasSuffix(r.URL.Path, "/connectors/erp_pg/discover"):
			lastDiscoverPath = r.URL.Path
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(indexer.DiscoveryReport{
				Connector:     "erp_pg",
				ConnectorKind: "postgres",
				MaxTables:     200,
				Tables: []indexer.DiscoveredTable{
					{
						Table:                    "erp.customers",
						Status:                   indexer.DiscoverStatusReady,
						SuggestedObjectType:      "Customers",
						PrimaryKeyColumns:        []string{"customer_id"},
						SuggestedTimestampColumn: "updated_at",
						Columns:                  []indexer.DiscoveredColumn{{Name: "customer_id"}, {Name: "updated_at"}},
					},
					{
						Table:               "erp.order_items",
						Status:              indexer.DiscoverStatusRequiresKeySelection,
						SuggestedObjectType: "OrderItems",
						PrimaryKeyColumns:   []string{"order_id", "line_no"},
						Columns:             []indexer.DiscoveredColumn{{Name: "order_id"}, {Name: "line_no"}, {Name: "line_uid"}},
					},
				},
			})
		case r.Method == http.MethodPost && strings.HasSuffix(r.URL.Path, "/branches/main/hyperauto/bootstrap"):
			w.WriteHeader(http.StatusForbidden)
			_, _ = w.Write([]byte(`{"errorCode":"HYPERAUTO_MAIN_FORBIDDEN","message":"main is locked"}`))
		case r.Method == http.MethodPost && strings.HasSuffix(r.URL.Path, "/branches/feat/erp-auto/hyperauto/bootstrap"):
			lastBootstrapPath = r.URL.Path
			_ = json.NewDecoder(r.Body).Decode(&lastBootstrapReq)
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(oms.HyperAutoBootstrapResponse{
				Ontology:         "erp",
				Branch:           "feat/erp-auto",
				Connector:        "erp_pg",
				ConnectorKind:    "postgres",
				DryRun:           lastBootstrapReq.DryRun,
				Valid:            true,
				AddedObjectTypes: []string{"Customers", "OrderItems"},
				AddedLinkTypes:   []string{"orderItemsCustomers"},
				ChangedFiles:     []string{"object-types/customers.yaml", "object-types/order-items.yaml", "link-types.yaml"},
				UnifiedDiff:      "--- /dev/null\n+++ b/object-types/customers.yaml\n",
			})
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer srv.Close()

	// 1. hyperauto discover
	var out, errBuf bytes.Buffer
	root := newRootCmd(&out, &errBuf)
	root.SetArgs([]string{"hyperauto", "discover", "--server", srv.URL, "--ontology", "erp", "--connector", "erp_pg", "--actor", "alice"})
	if err := root.Execute(); err != nil {
		t.Fatalf("hyperauto discover failed: %v", err)
	}
	if lastDiscoverPath != "/api/v1/ontologies/erp/connectors/erp_pg/discover" {
		t.Fatalf("unexpected discover path: %q", lastDiscoverPath)
	}
	if !strings.Contains(out.String(), "COMPOSITE_PK_REQUIRES_KEY_SELECTION") || !strings.Contains(out.String(), "erp.customers") {
		t.Fatalf("unexpected discover table output:\n%s", out.String())
	}

	// 2. hyperauto bootstrap --branch main -> surfaces 403 HYPERAUTO_MAIN_FORBIDDEN
	out.Reset()
	root = newRootCmd(&out, &errBuf)
	root.SetArgs([]string{"hyperauto", "bootstrap", "--server", srv.URL, "--ontology", "erp", "--connector", "erp_pg", "--branch", "main", "--actor", "alice"})
	err := root.Execute()
	if err == nil || !strings.Contains(err.Error(), "HYPERAUTO_MAIN_FORBIDDEN") {
		t.Fatalf("expected HYPERAUTO_MAIN_FORBIDDEN error, got %v", err)
	}

	// 3. hyperauto bootstrap --branch feat/erp-auto --select-pk --dry-run --format diff
	out.Reset()
	root = newRootCmd(&out, &errBuf)
	root.SetArgs([]string{
		"hyperauto", "bootstrap",
		"--server", srv.URL,
		"--ontology", "erp",
		"--connector", "erp_pg",
		"--branch", "feat/erp-auto",
		"--table", "erp.customers",
		"--select-pk", "erp.order_items=line_uid",
		"--skip-table", "erp.staging",
		"--dry-run",
		"--format", "diff",
		"--actor", "alice",
	})
	if err := root.Execute(); err != nil {
		t.Fatalf("hyperauto bootstrap failed: %v", err)
	}
	if lastBootstrapPath != "/api/v1/ontologies/erp/branches/feat/erp-auto/hyperauto/bootstrap" {
		t.Fatalf("unexpected bootstrap path: %q", lastBootstrapPath)
	}
	if !lastBootstrapReq.DryRun || len(lastBootstrapReq.Tables) != 3 {
		t.Fatalf("unexpected bootstrap request payload: %+v", lastBootstrapReq)
	}
	if !strings.Contains(out.String(), "+++ b/object-types/customers.yaml") {
		t.Fatalf("expected unified diff output, got:\n%s", out.String())
	}
}
