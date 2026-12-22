package oms

import (
	"testing"

	"github.com/acme/ontology/internal/auth"
	"github.com/acme/ontology/internal/spec"
)

func TestWorkshopAppAndPageAccessEnforcement(t *testing.T) {
	ont := &spec.CompiledOntology{
		APIName: "enterprise_agent",
		Version: 4,
		WorkshopApps: map[string]*spec.WorkshopApp{
			"deliveryWorkbench": {
				APIName:     "deliveryWorkbench",
				DisplayName: "Delivery Workbench",
				Pages: []spec.WorkshopPage{
					{ID: "home", Title: "Home", Widgets: []spec.WorkshopWidget{{ID: "w1", Kind: "metric_card"}}},
					{
						ID:      "governance",
						Title:   "Governance",
						Access:  &spec.WorkshopAccessPolicy{AllowedGroups: []string{"sys_admin", "approvers"}},
						Widgets: []spec.WorkshopWidget{{ID: "w2", Kind: "object_table"}},
					},
				},
			},
			"financeRestrictedApp": {
				APIName:     "financeRestrictedApp",
				DisplayName: "Finance Audit",
				Access: &spec.WorkshopAccessPolicy{
					AllowedRoles:     []string{"finance_auditor", "platform_admin"},
					RequiredMarkings: []string{"COMPARTMENT:FINANCE"},
				},
				Widgets: []spec.WorkshopWidget{{ID: "w3", Kind: "object_table"}},
			},
		},
	}

	// 1. Standard business user sees deliveryWorkbench with ONLY the public "home" page, and cannot see financeRestrictedApp.
	salesUser := auth.Principal{ID: "sales_li", Kind: "USER", Groups: []string{"sales"}, Roles: []string{"workbench_operator"}}
	filteredSales, tagSales := FilterCompiledWorkshopApps(salesUser, ont)
	if len(filteredSales.WorkshopApps) != 1 {
		t.Fatalf("expected 1 visible app for salesUser, got %d", len(filteredSales.WorkshopApps))
	}
	if _, ok := filteredSales.WorkshopApps["financeRestrictedApp"]; ok {
		t.Fatalf("salesUser must not see financeRestrictedApp")
	}
	dw := filteredSales.WorkshopApps["deliveryWorkbench"]
	if dw == nil || len(dw.Pages) != 1 || dw.Pages[0].ID != "home" {
		t.Fatalf("expected only 'home' page for salesUser, got %+v", dw.Pages)
	}

	// 2. Admin without COMPARTMENT:FINANCE marking still cannot bypass mandatory CBAC requiredMarkings!
	adminNoMarking := auth.Principal{ID: "admin_nomark", Kind: "USER", Groups: []string{"sys_admin"}, Roles: []string{"platform_admin"}}
	filteredAdminNoMark, _ := FilterCompiledWorkshopApps(adminNoMarking, ont)
	if _, ok := filteredAdminNoMark.WorkshopApps["financeRestrictedApp"]; ok {
		t.Fatalf("admin missing COMPARTMENT:FINANCE must be denied financeRestrictedApp")
	}
	if len(filteredAdminNoMark.WorkshopApps["deliveryWorkbench"].Pages) != 2 {
		t.Fatalf("admin should see both pages of deliveryWorkbench")
	}

	// 3. Full privileged user with both role and COMPARTMENT:FINANCE sees both apps and all pages, with distinct ETag fingerprint.
	alice := auth.Principal{
		ID:       "alice",
		Kind:     "USER",
		Groups:   []string{"sys_admin"},
		Roles:    []string{"platform_admin"},
		Markings: []string{"COMPARTMENT:FINANCE"},
	}
	filteredAlice, tagAlice := FilterCompiledWorkshopApps(alice, ont)
	if len(filteredAlice.WorkshopApps) != 2 {
		t.Fatalf("expected 2 apps for alice, got %d", len(filteredAlice.WorkshopApps))
	}
	if tagSales == tagAlice {
		t.Fatalf("expected distinct ETag fingerprints for different visibility views")
	}
	// Original cached ontology must never be mutated.
	if len(ont.WorkshopApps["deliveryWorkbench"].Pages) != 2 {
		t.Fatalf("original cached CompiledOntology was mutated!")
	}
}
