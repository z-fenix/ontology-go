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

// IsOrganizationMarking reports whether m belongs to the disjunctive ORGANIZATION category.
func IsOrganizationMarking(m string) bool {
	return strings.HasPrefix(strings.ToUpper(strings.TrimSpace(m)), "ORGANIZATION:")
}

// SplitDualModeMarkings partitions normalized markings into conjunctive mandatory markings (AND)
// and disjunctive organization branch markings (OR).
func SplitDualModeMarkings(raw []string) (mandatory []string, orgs []string) {
	norm := NormalizeMarkings(raw)
	for _, m := range norm {
		if IsOrganizationMarking(m) {
			orgs = append(orgs, m)
		} else {
			mandatory = append(mandatory, m)
		}
	}
	return mandatory, orgs
}

// DualModeMarkingsSQL builds a PostgreSQL boolean predicate enforcing Palantir dual-mode CBAC:
//   - Every non-ORGANIZATION:* marking in colExpr MUST be present in paramExpr (conjunctive AND).
//   - If colExpr contains one or more ORGANIZATION:* markings, at least one MUST be present in paramExpr (disjunctive OR).
//   - Rows with cardinality(colExpr) = 0 short-circuit to TRUE without unnesting.
func DualModeMarkingsSQL(colExpr, paramExpr string) string {
	return "(cardinality(" + colExpr + ") = 0 OR (" +
		"NOT EXISTS (SELECT 1 FROM unnest(" + colExpr + ") AS _mk WHERE _mk NOT LIKE 'ORGANIZATION:%' AND _mk <> ALL(" + paramExpr + ")) " +
		"AND (NOT EXISTS (SELECT 1 FROM unnest(" + colExpr + ") AS _mk WHERE _mk LIKE 'ORGANIZATION:%') " +
		"OR EXISTS (SELECT 1 FROM unnest(" + colExpr + ") AS _mk WHERE _mk LIKE 'ORGANIZATION:%' AND _mk = ANY(" + paramExpr + ")))))"
}

// SatisfiesMarkings enforces Palantir dual-mode CBAC semantics:
//   - All non-ORGANIZATION:* markings in required MUST be held by callerMarkings (AND).
//   - If required contains one or more ORGANIZATION:* markings, callerMarkings MUST hold at least one of them (OR).
//   - If required contains no ORGANIZATION:* markings, no organization branch restriction applies.
func SatisfiesMarkings(callerMarkings, required []string) bool {
	if len(required) == 0 {
		return true
	}
	held := make(map[string]bool, len(callerMarkings))
	for _, m := range callerMarkings {
		if u := strings.ToUpper(strings.TrimSpace(m)); u != "" {
			held[u] = true
		}
	}
	hasOrgReq := false
	matchedOrg := false
	for _, req := range required {
		r := strings.ToUpper(strings.TrimSpace(req))
		if r == "" {
			continue
		}
		if IsOrganizationMarking(r) {
			hasOrgReq = true
			if held[r] {
				matchedOrg = true
			}
			continue
		}
		if !held[r] {
			return false
		}
	}
	return !hasOrgReq || matchedOrg
}

// MissingMarkings returns the sorted list of unsatisfied required markings under dual-mode CBAC:
// all absent mandatory markings, plus all required ORGANIZATION:* markings when the caller holds none of them.
func MissingMarkings(callerMarkings, required []string) []string {
	if len(required) == 0 {
		return nil
	}
	held := make(map[string]bool, len(callerMarkings))
	for _, m := range callerMarkings {
		if u := strings.ToUpper(strings.TrimSpace(m)); u != "" {
			held[u] = true
		}
	}
	var missing []string
	var reqOrgs []string
	matchedOrg := false
	seen := map[string]bool{}
	for _, req := range required {
		r := strings.ToUpper(strings.TrimSpace(req))
		if r == "" {
			continue
		}
		if IsOrganizationMarking(r) {
			if held[r] {
				matchedOrg = true
			}
			if !seen[r] {
				seen[r] = true
				reqOrgs = append(reqOrgs, r)
			}
			continue
		}
		if !held[r] && !seen[r] {
			seen[r] = true
			missing = append(missing, r)
		}
	}
	if len(reqOrgs) > 0 && !matchedOrg {
		missing = append(missing, reqOrgs...)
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

// RemovedMarkings returns the sorted list of markings present in current that are absent from desired.
func RemovedMarkings(current, desired []string) []string {
	curNorm := NormalizeMarkings(current)
	if len(curNorm) == 0 {
		return nil
	}
	desSet := make(map[string]bool, len(desired))
	for _, m := range NormalizeMarkings(desired) {
		desSet[m] = true
	}
	var removed []string
	for _, m := range curNorm {
		if !desSet[m] {
			removed = append(removed, m)
		}
	}
	return removed
}

const MinDeclassificationJustificationLen = 8

// ValidateMarkingDeclassification enforces controlled CBAC declassification for object edits:
//   - Adding markings follows CanMutateMarkings (marking_admin + holding every added marking).
//   - Removing any existing marking additionally requires an explicit per-marking DECLASSIFY grant
//     (403 DECLASSIFY_PERMISSION_REQUIRED) and a justification of at least 8 characters
//     (428 DECLASSIFICATION_JUSTIFICATION_REQUIRED).
func ValidateMarkingDeclassification(p auth.Principal, current, desired []string, justification string) ([]string, error) {
	if err := CanMutateMarkings(p, current, desired); err != nil {
		return nil, err
	}
	return CheckDeclassificationAuthority(p, current, desired, justification)
}

// CheckDeclassificationAuthority enforces explicit per-marking DECLASSIFY authority and
// mandatory justification (>= 8 chars) whenever desired removes one or more markings from current.
func CheckDeclassificationAuthority(p auth.Principal, current, desired []string, justification string) ([]string, error) {
	removed := RemovedMarkings(current, desired)
	if len(removed) == 0 {
		return nil, nil
	}
	held := make(map[string]bool, len(p.Markings))
	for _, m := range NormalizeMarkings(p.Markings) {
		held[m] = true
	}
	var notHeld []string
	for _, m := range removed {
		if !held[m] {
			notHeld = append(notHeld, m)
		}
	}
	if len(notHeld) > 0 {
		return nil, apperr.New(http.StatusForbidden, "MARKING_NOT_HELD",
			"caller must hold markings %v to remove them", notHeld)
	}
	declassSet := make(map[string]bool, len(p.DeclassifyMarkings))
	for _, m := range NormalizeMarkings(p.DeclassifyMarkings) {
		declassSet[m] = true
	}
	var missingDeclass []string
	for _, m := range removed {
		if !declassSet[m] {
			missingDeclass = append(missingDeclass, m)
		}
	}
	if len(missingDeclass) > 0 {
		return nil, apperr.New(http.StatusForbidden, "DECLASSIFY_PERMISSION_REQUIRED",
			"removing CBAC markings %v requires explicit DECLASSIFY grant", missingDeclass).
			WithDetails(map[string]any{"missingDeclassifyMarkings": missingDeclass, "removedMarkings": removed})
	}
	if len([]rune(strings.TrimSpace(justification))) < MinDeclassificationJustificationLen {
		return nil, apperr.New(http.StatusPreconditionRequired, "DECLASSIFICATION_JUSTIFICATION_REQUIRED",
			"removing CBAC markings %v requires a declassification justification of at least %d characters",
			removed, MinDeclassificationJustificationLen).
			WithDetails(map[string]any{
				"removedMarkings": removed,
				"minLength":       MinDeclassificationJustificationLen,
				"header":          auth.HeaderJustification,
			})
	}
	return removed, nil
}

// CanMutateMarkings enforces the marking mutation invariant:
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
	held := make(map[string]bool, len(p.Markings))
	for _, m := range NormalizeMarkings(p.Markings) {
		held[m] = true
	}
	var missing []string
	for _, m := range changed {
		if !held[m] {
			missing = append(missing, m)
		}
	}
	if len(missing) > 0 {
		sort.Strings(missing)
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
