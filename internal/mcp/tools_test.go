package mcp

import (
	"testing"

	"github.com/acme/ontology/internal/spec"
)

// withVectorSearch clones WorkOrder onto ont with search.enabled; WorkOrder already has a
// vector(1024)+derivedFrom property in examples/ontology (descriptionEmbedding), so this just
// turns search on rather than adding a second vector property (mirrors
// internal/query/search_test.go's withSearch).
func withVectorSearch(ont *spec.CompiledOntology) {
	wo := *ont.ObjectTypes["WorkOrder"]
	wo.Search = &spec.SearchConfig{Enabled: true, TextFields: []string{"summary"}}
	ont.ObjectTypes["WorkOrder"] = &wo
}

func toolNames(ont *spec.CompiledOntology) []string {
	var names []string
	for _, t := range BuildTools(ont) {
		names = append(names, t.Name)
	}
	return names
}

func TestSemanticSearchToolNotAdvertisedWithoutVectorSearch(t *testing.T) {
	ont := loadOntology(t)
	for _, name := range toolNames(ont) {
		if name == ToolSemanticSearch {
			t.Fatal("objects_semantic_search must not be advertised when no object type supports it")
		}
	}
}

func TestSemanticSearchToolAdvertisedWhenConfigured(t *testing.T) {
	ont := loadOntology(t)
	withVectorSearch(ont)
	tools := BuildTools(ont)
	var tool *Tool
	for i := range tools {
		if tools[i].Name == ToolSemanticSearch {
			tool = &tools[i]
		}
	}
	if tool == nil {
		t.Fatal("objects_semantic_search must be advertised once a type supports it")
	}
	enum, _ := tool.InputSchema["properties"].(map[string]any)["objectType"].(map[string]any)["enum"].([]string)
	if len(enum) != 1 || enum[0] != "WorkOrder" {
		t.Errorf("objectType enum = %v", enum)
	}
	// search.enabled without a vector(N)+derivedFrom property is not enough on its own.
	ont2 := loadOntology(t)
	wo := *ont2.ObjectTypes["WorkOrder"]
	wo.Search = &spec.SearchConfig{Enabled: true, TextFields: []string{"summary"}}
	delete(wo.Properties, "descriptionEmbedding")
	ont2.ObjectTypes["WorkOrder"] = &wo
	for _, name := range toolNames(ont2) {
		if name == ToolSemanticSearch || name == ToolHybridSearch {
			t.Fatalf("text-only search must not advertise %s", name)
		}
	}
	var sawText bool
	for _, name := range toolNames(ont2) {
		if name == ToolTextSearch {
			sawText = true
		}
	}
	if !sawText {
		t.Fatal("text-only search must advertise objects_text_search")
	}
}
