package oms

import (
	"testing"

	"github.com/acme/ontology/internal/auth"
	"github.com/acme/ontology/internal/spec"
)

func TestObjectViewTabAccessTrimmingAndETagIsolation(t *testing.T) {
	ont := &spec.CompiledOntology{
		APIName:  "asset_ops",
		Version:  2,
		Checksum: "chk-v2",
		ObjectViews: map[string]*spec.ObjectView{
			"asset360": {
				APIName:    "asset360",
				ObjectType: "Asset",
				IsDefault:  true,
				Tabs: []spec.ObjectViewTab{
					{ID: "overview", Title: "Overview"},
					{
						ID:     "opsAudit",
						Title:  "Ops Audit",
						Access: &spec.WorkshopAccessPolicy{AllowedGroups: []string{"ops_leads"}},
					},
					{
						ID:     "classifiedFinance",
						Title:  "Classified Finance",
						Access: &spec.WorkshopAccessPolicy{AllowedRoles: []string{"finance_admin"}, RequiredMarkings: []string{"COMPARTMENT:FINANCE"}},
					},
				},
			},
		},
	}

	// 1. Standard operator sees ONLY the unrestricted overview tab.
	operator := auth.Principal{ID: "op1", Kind: "USER", Groups: []string{"field_ops"}, Roles: []string{"viewer"}}
	fOp, tagOp := FilterCompiledWorkshopApps(operator, ont)
	opTabs := fOp.ObjectViews["asset360"].Tabs
	if len(opTabs) != 1 || opTabs[0].ID != "overview" {
		t.Fatalf("expected only [overview] tab for operator, got %+v", opTabs)
	}

	// 2. Finance admin WITHOUT mandatory CBAC marking still gets classifiedFinance stripped.
	finNoMark := auth.Principal{ID: "fin1", Kind: "USER", Groups: []string{"ops_leads"}, Roles: []string{"finance_admin"}}
	fNoMark, tagNoMark := FilterCompiledWorkshopApps(finNoMark, ont)
	if len(fNoMark.ObjectViews["asset360"].Tabs) != 2 {
		t.Fatalf("expected 2 tabs (overview + opsAudit) for finance_admin without marking, got %+v", fNoMark.ObjectViews["asset360"].Tabs)
	}
	if tagOp == tagNoMark {
		t.Fatalf("expected distinct ETag accessTags for operator vs ops_leads, both=%q", tagOp)
	}

	// 3. Full privileged principal sees all 3 tabs with a distinct ETag accessTag.
	full := auth.Principal{ID: "cfo", Kind: "USER", Groups: []string{"ops_leads"}, Roles: []string{"finance_admin"}, Markings: []string{"COMPARTMENT:FINANCE"}}
	fFull, tagFull := FilterCompiledWorkshopApps(full, ont)
	if len(fFull.ObjectViews["asset360"].Tabs) != 3 {
		t.Fatalf("expected 3 tabs for full principal, got %+v", fFull.ObjectViews["asset360"].Tabs)
	}
	if tagFull == tagNoMark || tagFull == tagOp {
		t.Fatalf("expected distinct ETag accessTag for full principal, got op=%q noMark=%q full=%q", tagOp, tagNoMark, tagFull)
	}

	// 4. Cached ontology must never be mutated in place.
	if len(ont.ObjectViews["asset360"].Tabs) != 3 {
		t.Fatalf("cached ObjectView.Tabs was mutated")
	}
}
