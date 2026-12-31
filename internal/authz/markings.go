package authz

import (
	"net/http"
	"sort"
	"strings"

	"github.com/acme/ontology/internal/auth"
	"github.com/acme/ontology/internal/platform/apperr"
	"github.com/acme/ontology/internal/spec"
)

// NormalizeMarkings trims, uppercases, deduplicates, and sorts a marking list.
func NormalizeMarkings(raw []string) []string {
	if len(raw) == 0 {
		return nil
	}
	seen := make(map[string]bool, len(raw))
	out := make([]string, 0, len(raw))
	for _, item := range raw {
		m := strings.ToUpper(strings.TrimSpace(item))
		if m != "" && !seen[m] {
			seen[m] = true
			out = append(out, m)
		}
	}
	sort.Strings(out)
	return out
}

// UnionMarkings returns the sorted deduplicated union across multiple marking slices.
func UnionMarkings(sets ...[]string) []string {
	seen := map[string]bool{}
	var out []string
	for _, set := range sets {
		for _, item := range set {
			m := strings.ToUpper(strings.TrimSpace(item))
			if m != "" && !seen[m] {
				seen[m] = true
				out = append(out, m)
			}
		}
	}
	sort.Strings(out)
	return out
}

// SatisfiesMarkings enforces Mandatory AND CBAC semantics: returns true iff callerMarkings
// contains EVERY marking listed in required. An empty required list always passes.
func SatisfiesMarkings(callerMarkings, required []string) bool {
	if len(required) == 0 {
		return true
	}
	held := make(map[string]bool, len(callerMarkings))
	for _, m := range callerMarkings {
		held[strings.ToUpper(strings.TrimSpace(m))] = true
	}
	for _, req := range required {
		r := strings.ToUpper(strings.TrimSpace(req))
		if r == "" {
			continue
		}
		if !held[r] {
			return false
		}
	}
	return true
}

// MissingMarkings returns the sorted subset of required markings absent from callerMarkings.
func MissingMarkings(callerMarkings, required []string) []string {
	if len(required) == 0 {
		return nil
	}
	held := make(map[string]bool, len(callerMarkings))
	for _, m := range callerMarkings {
		held[strings.ToUpper(strings.TrimSpace(m))] = true
	}
	var missing []string
	seen := map[string]bool{}
	for _, req := range required {
		r := strings.ToUpper(strings.TrimSpace(req))
		if r != "" && !held[r] && !seen[r] {
			seen[r] = true
			missing = append(missing, r)
		}
	}
	sort.Strings(missing)
	return missing
}

// HasMarkingAdmin reports whether p is authorized to alter object-instance CBAC markings.
func HasMarkingAdmin(p auth.Principal) bool {
	if auth.IsPlatformAdmin(p) {
		return true
	}
	for _, g := range p.Groups {
		if g == "marking_admin" {
			return true
		}
	}
	for _, r := range p.Roles {
		if r == "marking_admin" {
			return true
		}
	}
	return false
}

// CanMutateMarkings enforces the Q8 invariant for modifying object markings:
// any added or removed marking requires BOTH marking_admin privilege AND the caller holding every changed marking.
func CanMutateMarkings(p auth.Principal, current, desired []string) error {
	curNorm := NormalizeMarkings(current)
	desNorm := NormalizeMarkings(desired)
	curSet := make(map[string]bool, len(curNorm))
	for _, m := range curNorm {
		curSet[m] = true
	}
	desSet := make(map[string]bool, len(desNorm))
	for _, m := range desNorm {
		desSet[m] = true
	}
	var changed []string
	for _, m := range desNorm {
		if !curSet[m] {
			changed = append(changed, m)
		}
	}
	for _, m := range curNorm {
		if !desSet[m] {
			changed = append(changed, m)
		}
	}
	if len(changed) == 0 {
		return nil
	}
	if !HasMarkingAdmin(p) {
		return apperr.New(http.StatusForbidden, "MARKING_ADMIN_REQUIRED",
			"modifying object markings requires marking_admin privilege")
	}
	if missing := MissingMarkings(p.Markings, changed); len(missing) > 0 {
		return apperr.New(http.StatusForbidden, "MARKING_NOT_HELD",
			"caller must hold markings %v to add or remove them", missing)
	}
	return nil
}

// ObjectTypePermittedByMarkings reports whether callerMarkings satisfies all schema-level markings on ot.
func ObjectTypePermittedByMarkings(ot *spec.ObjectType, callerMarkings []string) bool {
	if ot == nil {
		return true
	}
	return SatisfiesMarkings(callerMarkings, ot.Markings)
}

// PropertyPermittedByMarkings reports whether callerMarkings satisfies all mandatory markings on p.
func PropertyPermittedByMarkings(p *spec.Property, callerMarkings []string) bool {
	if p == nil {
		return true
	}
	return SatisfiesMarkings(callerMarkings, p.Markings)
}

// RedactWithMarkings applies BOTH sensitivity redaction (with optional ReBAC unlocked fields)
// AND Mandatory CBAC Markings redaction. Notice visibleToRelation NEVER overrides Markings.
func RedactWithMarkings(ot *spec.ObjectType, props map[string]any, level spec.Sensitivity, callerMarkings []string, unlocked map[string]bool) (map[string]any, []string) {
	out, redacted := RedactWithUnlocked(ot, props, level, unlocked)
	redSet := make(map[string]bool, len(redacted))
	for _, name := range redacted {
		redSet[name] = true
	}
	for name, p := range ot.Properties {
		if _, present := out[name]; present && !PropertyPermittedByMarkings(p, callerMarkings) {
			out[name] = nil
			if !redSet[name] {
				redSet[name] = true
				redacted = append(redacted, name)
			}
		}
	}
	sort.Strings(redacted)
	return out, redacted
}

// RedactLinkWithMarkings applies sensitivity clearance + Mandatory CBAC Markings redaction to joinTable link edge properties.
func RedactLinkWithMarkings(lt *spec.LinkType, props map[string]any, level spec.Sensitivity, callerMarkings []string) (map[string]any, []string) {
	if lt == nil || len(props) == 0 {
		return nil, nil
	}
	out := make(map[string]any, len(props))
	var redacted []string
	for name, val := range props {
		p := lt.Properties[name]
		if p != nil && (NeedsRedaction(p, level) || !PropertyPermittedByMarkings(p, callerMarkings)) {
			out[name] = nil
			redacted = append(redacted, name)
			continue
		}
		out[name] = val
	}
	sort.Strings(redacted)
	return out, redacted
}

// RedactLinkWithMasking applies sensitivity clearance, Mandatory CBAC Markings, and cell-level
// dynamic ABAC maskingPolicy (LT010) to joinTable link edge properties.
func RedactLinkWithMasking(lt *spec.LinkType, props map[string]any, level spec.Sensitivity, callerMarkings []string, actor ActorContext) (map[string]any, []string, error) {
	out, redacted := RedactLinkWithMarkings(lt, props, level, callerMarkings)
	if lt == nil || len(out) == 0 {
		return out, redacted, nil
	}
	redSet := make(map[string]bool, len(redacted))
	for _, r := range redacted {
		redSet[r] = true
	}
	synOT := &spec.ObjectType{
		APIName:       "link:" + lt.APIName,
		Properties:    lt.Properties,
		PropertyOrder: lt.PropertyOrder,
	}
	for _, pn := range lt.PropertyOrder {
		p := lt.Properties[pn]
		if p == nil || p.MaskingPolicy == nil || redSet[pn] {
			continue
		}
		unmasked, _, _, err := MatchPropertyMasking(synOT, p, actor, props)
		if err != nil {
			return nil, nil, err
		}
		if !unmasked {
			if _, present := out[pn]; present {
				out[pn] = ApplyPropertyMask(p.MaskingPolicy.EffectiveMaskMode(), out[pn])
			}
			redSet[pn] = true
			redacted = append(redacted, pn)
		}
	}
	sort.Strings(redacted)
	return out, redacted, nil
}

// ObjectEffectiveMarkings returns the combined schema + instance markings for an object.
func ObjectEffectiveMarkings(ot *spec.ObjectType, instanceMarkings []string) []string {
	if ot == nil {
		return NormalizeMarkings(instanceMarkings)
	}
	return UnionMarkings(ot.Markings, instanceMarkings)
}
