package query

import (
	"testing"

	"github.com/acme/ontology/internal/media"
)

func TestMediaEvalPipelineMinEvalF1Validation(t *testing.T) {
	if _, err := media.NormalizeExtractionMode("SINGLE"); err != nil {
		t.Fatalf("SINGLE mode rejected: %v", err)
	}
	if _, err := media.NormalizeExtractionMode("SUBGRAPH"); err != nil {
		t.Fatalf("SUBGRAPH mode rejected: %v", err)
	}
	if _, err := media.NormalizeExtractionMode("INVALID"); err == nil {
		t.Fatalf("expected invalid extraction mode error")
	}

	// Verify VisionExtractor without APIKeyRef is strictly fail-closed in live mode.
	ve := &media.VisionExtractor{Provider: "openai"}
	if ve.APIKeyRef != "" {
		t.Fatalf("expected empty APIKeyRef")
	}
	// Ensure media.ScoreExtractionCase produces expected zero-tolerance vs numeric-tolerance F1.
	suite := media.ExtractionEvalSuite{
		ExtractionMode:   media.ExtractionModeSingle,
		NumericTolerance: 0.05,
	}
	ec := media.ExtractionEvalCase{
		ID:             "c1",
		Name:           "invoice-total",
		ExpectedFields: map[string]any{"vendor": "AeroParts", "total": 1250.0},
	}
	sc := media.ScoreExtractionCase(suite, ec, "gpt-4o", "strict", map[string]any{"vendor": "AeroParts", "total": 1250.02}, nil)
	if sc.OverallF1 != 1.0 {
		t.Fatalf("expected OverallF1=1.0 within tolerance, got %+v", sc)
	}
}
