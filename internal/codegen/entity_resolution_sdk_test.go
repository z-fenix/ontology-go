package codegen

import (
	"strings"
	"testing"
)

func TestFiveLanguageSDKEntityResolutionParity(t *testing.T) {
	ont := example(t)

	ts, err := TypeScript(ont, Options{})
	if err != nil {
		t.Fatalf("TypeScript: %v", err)
	}
	for _, want := range []string{
		"export class EntityResolutionClient",
		"readonly entityResolution: EntityResolutionClient",
		"/duplicates/scan",
		"/duplicates/candidates",
		"/duplicates/candidates/dismiss",
		"/duplicates/preview-merge",
	} {
		if !strings.Contains(string(ts), want) {
			t.Fatalf("TypeScript SDK missing %q", want)
		}
	}

	react, err := React(ont, Options{ClientImportPath: "./client"})
	if err != nil {
		t.Fatalf("React: %v", err)
	}
	for _, want := range []string{
		"DuplicateCandidateListOptions",
		"DuplicateCandidateListResult",
		"export function useDuplicateCandidates",
		"client.entityResolution.listCandidates",
	} {
		if !strings.Contains(string(react), want) {
			t.Fatalf("React SDK missing %q", want)
		}
	}

	py, err := Python(ont, Options{})
	if err != nil {
		t.Fatalf("Python: %v", err)
	}
	for _, want := range []string{
		"class EntityResolutionAPI:",
		"self.entity_resolution = EntityResolutionAPI(t)",
		"def list_candidates(",
		"def dismiss_candidate(",
		"def preview_merge(",
	} {
		if !strings.Contains(string(py), want) {
			t.Fatalf("Python SDK missing %q", want)
		}
	}

	goSrc, err := Go(ont, Options{})
	if err != nil {
		t.Fatalf("Go: %v", err)
	}
	for _, want := range []string{
		"type EntityResolutionClient struct",
		"EntityResolution *EntityResolutionClient",
		"func (c *EntityResolutionClient) Scan(",
		"func (c *EntityResolutionClient) ListCandidates(",
		"func (c *EntityResolutionClient) DismissCandidate(",
		"func (c *EntityResolutionClient) PreviewMerge(",
	} {
		if !strings.Contains(string(goSrc), want) {
			t.Fatalf("Go SDK missing %q", want)
		}
	}

	javaSrc, err := Java(ont, Options{})
	if err != nil {
		t.Fatalf("Java: %v", err)
	}
	for _, want := range []string{
		"public static final class EntityResolutionApi",
		"public final EntityResolutionApi entityResolution;",
		"public EntityResolutionApi entityResolution()",
		"public DuplicateScanResult scan(",
		"public DuplicateCandidateListResult listCandidates(",
		"public DismissDuplicateCandidateResult dismissCandidate(",
		"public DuplicateMergePreviewResult previewMerge(",
	} {
		if !strings.Contains(string(javaSrc), want) {
			t.Fatalf("Java SDK missing %q", want)
		}
	}
}
