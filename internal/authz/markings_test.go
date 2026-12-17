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
