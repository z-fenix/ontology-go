package search

import (
	"testing"

	"github.com/acme/ontology/internal/spec"
)

func fixtureType() *spec.ObjectType {
	return &spec.ObjectType{
		APIName:       "WorkOrder",
		PrimaryKey:    "workOrderId",
		PropertyOrder: []string{"workOrderId", "summary", "priority", "secretNote", "summaryEmbedding"},
		Properties: map[string]*spec.Property{
			"workOrderId":      {APIName: "workOrderId", Type: spec.TypeRef{Base: spec.TString}},
			"summary":          {APIName: "summary", Type: spec.TypeRef{Base: spec.TString}},
			"priority":         {APIName: "priority", Type: spec.TypeRef{Base: spec.TInteger}},
			"secretNote":       {APIName: "secretNote", Type: spec.TypeRef{Base: spec.TString}, Sensitivity: spec.SensConfidential},
			"summaryEmbedding": {APIName: "summaryEmbedding", Type: spec.TypeRef{Base: spec.TVector, Dim: 8}, DerivedFrom: "summary"},
		},
		Search: &spec.SearchConfig{Enabled: true, TextFields: []string{"summary"}},
	}
}

func TestBuildMappingShape(t *testing.T) {
	_, mappings, err := BuildMapping(fixtureType(), 8)
	if err != nil {
		t.Fatal(err)
	}
	props := mappings["properties"].(map[string]any)
	if _, ok := props["secret_note"]; ok {
		t.Error("a CONFIDENTIAL property must not appear in the mapping")
	}
	summary := props["summary"].(map[string]any)
	if summary["type"] != "text" || summary["analyzer"] != "standard" {
		t.Errorf("summary = %v", summary)
	}
	fields := summary["fields"].(map[string]any)["keyword"].(map[string]any)
	if fields["type"] != "keyword" {
		t.Errorf("summary.keyword = %v", fields)
	}
	if props["priority"].(map[string]any)["type"] != "long" {
		t.Errorf("priority = %v", props["priority"])
	}
	vec := props["summary_embedding"].(map[string]any)
	if vec["type"] != "knn_vector" || vec["dimension"] != 8 {
		t.Errorf("summary_embedding = %v", vec)
	}
	// The primary key property is mapped like any other string property too (as "keyword",
	// alongside the system "_pk" field); that redundancy is harmless and lets a caller filter on
	// the property's own name.
	if props["work_order_id"].(map[string]any)["type"] != "keyword" {
		t.Errorf("work_order_id = %v", props["work_order_id"])
	}
}

func TestBuildMappingDimensionMismatch(t *testing.T) {
	if _, _, err := BuildMapping(fixtureType(), 16); err == nil {
		t.Fatal("a 16-dim embedder against a vector(8) property must fail at mapping time")
	}
}

func TestBuildMappingNoEmbedderSkipsDimensionCheck(t *testing.T) {
	if _, _, err := BuildMapping(fixtureType(), 0); err != nil {
		t.Fatalf("embedderDim=0 (no embedder configured) must not fail: %v", err)
	}
}

func TestTextFieldWithoutSearchConfigIsKeywordOnly(t *testing.T) {
	ot := fixtureType()
	ot.Search = &spec.SearchConfig{Enabled: true} // no textFields
	_, mappings, err := BuildMapping(ot, 8)
	if err != nil {
		t.Fatal(err)
	}
	props := mappings["properties"].(map[string]any)
	if props["summary"].(map[string]any)["type"] != "keyword" {
		t.Errorf("summary without textFields = %v", props["summary"])
	}
}

func TestVectorPropertiesOnlyDerivedFrom(t *testing.T) {
	ot := fixtureType()
	ot.PropertyOrder = append(ot.PropertyOrder, "orphanVector")
	ot.Properties["orphanVector"] = &spec.Property{APIName: "orphanVector", Type: spec.TypeRef{Base: spec.TVector, Dim: 4}}
	vs := VectorProperties(ot)
	if len(vs) != 1 || vs[0].APIName != "summaryEmbedding" {
		t.Errorf("vector properties = %v", vs)
	}
}

func TestIndexName(t *testing.T) {
	if got := IndexName("default", "MRO", "WorkOrder"); got != "onto-mro-work_order" {
		t.Errorf("IndexName = %q", got)
	}
	if got := IndexName("acme", "MRO", "WorkOrder"); got != "onto-acme.mro-work_order" {
		t.Errorf("index of another organization = %q", got)
	}
}
