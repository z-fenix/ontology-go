package authz

import (
	"testing"

	"github.com/acme/ontology/internal/auth"
	"github.com/acme/ontology/internal/spec"
)

func TestMarkingsMandatoryAND(t *testing.T) {
	req := []string{"COMPARTMENT:FINANCE", "EXPORT_CONTROL:CN_ONLY"}
	if SatisfiesMarkings([]string{"COMPARTMENT:FINANCE"}, req) {
		t.Fatal("partial markings must NOT satisfy mandatory AND")
	}
	if !SatisfiesMarkings([]string{"COMPARTMENT:FINANCE", "EXPORT_CONTROL:CN_ONLY", "COMPARTMENT:PII"}, req) {
		t.Fatal("superset markings must satisfy mandatory AND")
	}
	if !SatisfiesMarkings(nil, nil) {
		t.Fatal("empty requirements must pass")
	}
	missing := MissingMarkings([]string{"COMPARTMENT:FINANCE"}, req)
	if len(missing) != 1 || missing[0] != "EXPORT_CONTROL:CN_ONLY" {
		t.Fatalf("missing = %v, want [EXPORT_CONTROL:CN_ONLY]", missing)
	}
}

func TestRedactWithMarkingsOverridesVisibleToRelation(t *testing.T) {
	ot := &spec.ObjectType{
		APIName: "Budget",
		Properties: map[string]*spec.Property{
			"title": {APIName: "title", Sensitivity: spec.SensInternal},
			"amount": {
				APIName:           "amount",
				Sensitivity:       spec.SensConfidential,
				VisibleToRelation: "viewer",
				Markings:          []string{"COMPARTMENT:FINANCE", "EXPORT_CONTROL:CN_ONLY"},
			},
		},
	}
	props := map[string]any{"title": "Q4", "amount": 9000}

	// Even with RESTRICTED clearance AND visibleToRelation unlocked, missing EXPORT_CONTROL:CN_ONLY MUST redact!
	out, red := RedactWithMarkings(ot, props, spec.SensRestricted, []string{"COMPARTMENT:FINANCE"}, map[string]bool{"amount": true})
	if out["amount"] != nil || len(red) != 1 || red[0] != "amount" {
		t.Fatalf("missing marking must redact even when unlocked: out=%v red=%v", out, red)
	}

	// Holding BOTH markings plus clearance reveals the field.
	out2, red2 := RedactWithMarkings(ot, props, spec.SensRestricted, []string{"COMPARTMENT:FINANCE", "EXPORT_CONTROL:CN_ONLY"}, nil)
	if out2["amount"] != 9000 || len(red2) != 0 {
		t.Fatalf("holding all markings must reveal field: out=%v red=%v", out2, red2)
	}
}

func TestCanMutateMarkings(t *testing.T) {
	regular := auth.Principal{ID: "bob", Markings: []string{"COMPARTMENT:FINANCE"}}
	if err := CanMutateMarkings(regular, nil, []string{"COMPARTMENT:FINANCE"}); err == nil {
		t.Fatal("non-marking_admin must be rejected")
	}
	adminWithout := auth.Principal{ID: "admin", Roles: []string{"marking_admin"}, Markings: []string{"COMPARTMENT:PII"}}
	if err := CanMutateMarkings(adminWithout, nil, []string{"COMPARTMENT:FINANCE"}); err == nil {
		t.Fatal("marking_admin not holding target marking must be rejected")
	}
	adminWith := auth.Principal{ID: "alice", Roles: []string{"marking_admin"}, Markings: []string{"COMPARTMENT:FINANCE", "EXPORT_CONTROL:CN_ONLY"}}
	if err := CanMutateMarkings(adminWith, []string{"COMPARTMENT:FINANCE"}, []string{"COMPARTMENT:FINANCE", "EXPORT_CONTROL:CN_ONLY"}); err != nil {
		t.Fatalf("marking_admin holding changed markings should succeed, got %v", err)
	}
}

func TestDualModeOrganizationORAndMandatoryAND(t *testing.T) {
	req := []string{"ORGANIZATION:NORTH", "ORGANIZATION:SOUTH", "COMPARTMENT:FINANCE"}
	if !SatisfiesMarkings([]string{"ORGANIZATION:NORTH", "COMPARTMENT:FINANCE"}, req) {
		t.Fatal("holding one ORGANIZATION marking + all mandatory markings must pass")
	}
	if !SatisfiesMarkings([]string{"ORGANIZATION:SOUTH", "COMPARTMENT:FINANCE"}, req) {
		t.Fatal("holding alternate ORGANIZATION marking + all mandatory markings must pass")
	}
	if SatisfiesMarkings([]string{"ORGANIZATION:NORTH"}, req) {
		t.Fatal("missing mandatory COMPARTMENT:FINANCE must deny even when ORGANIZATION matches")
	}
	if SatisfiesMarkings([]string{"ORGANIZATION:WEST", "COMPARTMENT:FINANCE"}, req) {
		t.Fatal("holding non-matching ORGANIZATION marking must deny")
	}
	if !SatisfiesMarkings([]string{"COMPARTMENT:FINANCE"}, []string{"COMPARTMENT:FINANCE"}) {
		t.Fatal("object with zero ORGANIZATION markings imposes no org-branch restriction")
	}
	missing := MissingMarkings([]string{"ORGANIZATION:WEST"}, req)
	if len(missing) != 3 || missing[0] != "COMPARTMENT:FINANCE" || missing[1] != "ORGANIZATION:NORTH" || missing[2] != "ORGANIZATION:SOUTH" {
		t.Fatalf("unexpected missing markings under dual-mode CBAC: %v", missing)
	}
	// Exact-held check on CanMutateMarkings prevents holding ORGANIZATION:NORTH from adding ORGANIZATION:SOUTH.
	adminNorth := auth.Principal{ID: "alice", Roles: []string{"marking_admin"}, Markings: []string{"ORGANIZATION:NORTH"}}
	if err := CanMutateMarkings(adminNorth, []string{"ORGANIZATION:NORTH"}, []string{"ORGANIZATION:NORTH", "ORGANIZATION:SOUTH"}); err == nil {
		t.Fatal("holding ORGANIZATION:NORTH must NOT permit adding ORGANIZATION:SOUTH")
	}
}

func TestValidateMarkingDeclassification(t *testing.T) {
	cur := []string{"COMPARTMENT:FINANCE", "EXPORT_CONTROL:CN_ONLY"}
	next := []string{"COMPARTMENT:FINANCE"}
	// Missing explicit DECLASSIFY grant -> 403 DECLASSIFY_PERMISSION_REQUIRED
	admin := auth.Principal{ID: "alice", Roles: []string{"marking_admin"}, Markings: cur}
	if _, err := ValidateMarkingDeclassification(admin, cur, next, "Approved declassification review"); err == nil {
		t.Fatal("expected DECLASSIFY_PERMISSION_REQUIRED")
	} else if ae := err.(interface{ Error() string }); ae == nil {
		t.Fatal("expected error")
	}
	// With DECLASSIFY grant but justification < 8 chars -> 428 DECLASSIFICATION_JUSTIFICATION_REQUIRED
	admin.DeclassifyMarkings = []string{"EXPORT_CONTROL:CN_ONLY"}
	if _, err := ValidateMarkingDeclassification(admin, cur, next, "short"); err == nil {
		t.Fatal("expected DECLASSIFICATION_JUSTIFICATION_REQUIRED")
	}
	// With DECLASSIFY grant + >= 8 char justification -> succeeds and reports removed marking
	removed, err := ValidateMarkingDeclassification(admin, cur, next, "Board compliance review #2026-04 approved removal")
	if err != nil {
		t.Fatalf("expected declassification to succeed, got %v", err)
	}
	if len(removed) != 1 || removed[0] != "EXPORT_CONTROL:CN_ONLY" {
		t.Fatalf("removed = %v, want [EXPORT_CONTROL:CN_ONLY]", removed)
	}
}
