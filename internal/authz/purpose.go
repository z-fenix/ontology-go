package authz

import (
	"slices"
	"strings"

	"github.com/acme/ontology/internal/spec"
)

// NormalizePurposes trims, deduplicates, and returns active compliance purpose codes.
func NormalizePurposes(in []string) []string {
	if len(in) == 0 {
		return nil
	}
	seen := make(map[string]bool, len(in))
	out := make([]string, 0, len(in))
	for _, raw := range in {
		code := strings.TrimSpace(raw)
		if code == "" || seen[code] {
			continue
		}
		seen[code] = true
		out = append(out, code)
	}
	return out
}

// ObjectTypePermittedByPurpose checks whether activePurposes satisfy ot's PBAC purpose requirement.
// Returns (allowed, matchedPurpose).
func ObjectTypePermittedByPurpose(ot *spec.ObjectType, activePurposes []string) (bool, string) {
	norm := NormalizePurposes(activePurposes)
	if ot == nil || (!ot.RequirePurpose && len(ot.AllowedPurposes) == 0) {
		if len(norm) > 0 {
			return true, norm[0]
		}
		return true, ""
	}
	if len(norm) == 0 {
		return false, ""
	}
	if len(ot.AllowedPurposes) == 0 {
		return true, norm[0]
	}
	for _, p := range norm {
		if slices.Contains(ot.AllowedPurposes, p) {
			return true, p
		}
	}
	return false, ""
}

// PropertyPermittedByPurpose checks whether activePurposes satisfy p's PBAC purpose requirement.
func PropertyPermittedByPurpose(p *spec.Property, activePurposes []string) bool {
	if p == nil || (!p.RequirePurpose && len(p.AllowedPurposes) == 0) {
		return true
	}
	norm := NormalizePurposes(activePurposes)
	if len(norm) == 0 {
		return false
	}
	if len(p.AllowedPurposes) == 0 {
		return true
	}
	for _, code := range norm {
		if slices.Contains(p.AllowedPurposes, code) {
			return true
		}
	}
	return false
}
