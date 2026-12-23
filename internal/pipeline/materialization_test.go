package pipeline

import (
	"slices"
	"testing"

	"github.com/acme/ontology/internal/spec"
)

func TestIsSensitiveMaterializationProp(t *testing.T) {
	cases := []struct {
		name string
		prop *spec.Property
		want bool
	}{
		{"public", &spec.Property{APIName: "name", Sensitivity: spec.SensPublic}, false},
		{"internal", &spec.Property{APIName: "code", Sensitivity: spec.SensInternal}, false},
		{"confidential", &spec.Property{APIName: "ssn", Sensitivity: spec.SensConfidential}, true},
		{"restricted", &spec.Property{APIName: "salary", Sensitivity: spec.SensRestricted}, true},
		{"visibleToRelation", &spec.Property{APIName: "cost", Sensitivity: spec.SensInternal, VisibleToRelation: "finance_viewer"}, true},
	}
	for _, tc := range cases {
		if got := IsSensitiveMaterializationProp(tc.prop); got != tc.want {
			t.Errorf("%s: got %v, want %v", tc.name, got, tc.want)
		}
	}
}

func TestMergeInheritedMarkingsNeverDowngrades(t *testing.T) {
	got := MergeInheritedMarkings([]string{"EXPORT_CONTROL", "ITAR"}, []string{"ITAR", "PII", "  "})
	want := []string{"EXPORT_CONTROL", "ITAR", "PII"}
	if !slices.Equal(got, want) {
		t.Fatalf("MergeInheritedMarkings = %v, want %v", got, want)
	}
}
