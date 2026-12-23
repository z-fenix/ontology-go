package media

import (
	"testing"
)

func TestNormalizeFieldCitationBBoxes(t *testing.T) {
	chunks := []ChunkRecord{
		{
			ID:         "chk_1",
			PageNumber: 2,
			Content:    "Invoice Total: 48500.00 USD due within 30 days",
			BBoxes:     []CitationBBox{{Page: 2, X: 0.1, Y: 0.25, W: 0.75, H: 0.12}},
		},
	}
	citations := []FieldCitation{
		{
			Field:       "vendorName",
			Value:       "Acme Aero",
			PageNumber:  1,
			BoundingBox: []int{120, 80, 350, 40},
		},
		{
			Field:      "totalAmount",
			Value:      48500,
			PageNumber: 2,
			Quote:      "48500.00 USD",
		},
	}

	got := NormalizeFieldCitationBBoxes(citations, chunks)
	if len(got["vendorName"]) != 1 || got["vendorName"][0].Page != 1 || got["vendorName"][0].X != 0.12 || got["vendorName"][0].Y != 0.08 {
		t.Fatalf("unexpected converted legacy bbox: %+v", got["vendorName"])
	}
	if len(got["totalAmount"]) != 1 || got["totalAmount"][0].Page != 2 || got["totalAmount"][0].Y != 0.25 {
		t.Fatalf("expected chunk-inherited bbox on page 2, got %+v", got["totalAmount"])
	}
	if len(citations[0].BBoxes) != 1 || len(citations[1].BBoxes) != 1 {
		t.Fatalf("expected citations slice mutated in place with normalized BBoxes: %+v", citations)
	}
}

func TestSliceVerticalBBox(t *testing.T) {
	full := CitationBBox{Page: 1, X: 0.1, Y: 0.1, W: 0.8, H: 0.8}
	part0 := sliceVerticalBBox(full, 0, 2)
	part1 := sliceVerticalBBox(full, 1, 2)
	if part0.Y != 0.1 || part0.H != 0.4 || part1.Y != 0.5 || part1.H != 0.4 {
		t.Fatalf("unexpected vertical slice: part0=%+v part1=%+v", part0, part1)
	}
}
