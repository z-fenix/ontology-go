package authz

import (
	"fmt"
	"net/http"
	"strings"

	"github.com/acme/ontology/internal/platform/apperr"
	"github.com/acme/ontology/internal/spec"
)

// HasWritePolicyBypassRole reports whether actor holds any role/group listed in wp.BypassRoles.
func HasWritePolicyBypassRole(wp *spec.WritePolicy, actor ActorContext) (bool, string) {
	if wp == nil || len(wp.BypassRoles) == 0 {
		return false, ""
	}
	held := make(map[string]bool, len(actor.Roles)+len(actor.Groups))
	for _, r := range actor.Roles {
		if r = strings.TrimSpace(r); r != "" {
			held[r] = true
		}
	}
	for _, g := range actor.Groups {
		if g = strings.TrimSpace(g); g != "" {
			held[g] = true
		}
	}
	for _, want := range wp.BypassRoles {
		w := strings.TrimSpace(want)
		if w != "" && held[w] {
			return true, w
		}
	}
	return false, ""
}

// MatchWritePolicy evaluates ot.WritePolicy for operation ("CREATE", "MODIFY", or "DELETE")
// against actor and row props. Returns allowed=true when no policy or no rules apply to op.
func MatchWritePolicy(ot *spec.ObjectType, op string, actor ActorContext, props map[string]any) (allowed bool, bypassed bool, failedExpr string, err error) {
	if ot == nil || ot.WritePolicy == nil || len(ot.WritePolicy.Rules) == 0 {
		return true, false, "", nil
	}
	if ok, _ := HasWritePolicyBypassRole(ot.WritePolicy, actor); ok {
		return true, true, "", nil
	}
	op = strings.ToUpper(strings.TrimSpace(op))
	applicable := make([]spec.WritePolicyRule, 0, len(ot.WritePolicy.Rules))
	for _, r := range ot.WritePolicy.Rules {
		if len(r.Operations) == 0 {
			applicable = append(applicable, r)
			continue
		}
		for _, rop := range r.Operations {
			if strings.EqualFold(strings.TrimSpace(rop), op) {
				applicable = append(applicable, r)
				break
			}
		}
	}
	if len(applicable) == 0 {
		return true, false, "", nil
	}
	combineAny := ot.WritePolicy.EffectiveCombine() == "ANY"
	var lastFailed string
	for _, rule := range applicable {
		ast, perr := spec.ParseRestrictedExpr(rule.Expr)
		if perr != nil {
			return false, false, rule.Expr, fmt.Errorf("writePolicy %s parse: %w", ot.APIName, perr)
		}
		matched := evalRVNode(ot, ast, actor, props, false)
		if combineAny && matched {
			return true, false, "", nil
		}
		if !combineAny && !matched {
			return false, false, rule.Expr, nil
		}
		if !matched {
			lastFailed = rule.Expr
		}
	}
	if combineAny {
		return false, false, lastFailed, nil
	}
	return true, false, "", nil
}

// ParentLinkResolution identifies how an object type navigates to a parent object for marking inheritance.
type ParentLinkResolution struct {
	LinkType   *spec.LinkType
	ParentType string
	FKProperty string // non-empty when the link is a foreign key stored on the child object type
}

// ResolveParentLinkTarget resolves a linkRef (LinkType apiName or navigation name on ot)
// to the target parent ObjectType and optional foreign-key property stored on ot.
func ResolveParentLinkTarget(ont *spec.CompiledOntology, ot *spec.ObjectType, linkRef string) (ParentLinkResolution, bool) {
	if ont == nil || ot == nil || strings.TrimSpace(linkRef) == "" {
		return ParentLinkResolution{}, false
	}
	var lt *spec.LinkType
	if direct, ok := ont.LinkTypes[linkRef]; ok && (direct.From.ObjectType == ot.APIName || direct.To.ObjectType == ot.APIName) {
		lt = direct
	} else {
		for _, cand := range ont.LinkTypes {
			if (cand.From.ObjectType == ot.APIName && cand.From.APIName == linkRef) ||
				(cand.To.ObjectType == ot.APIName && cand.To.APIName == linkRef) {
				lt = cand
				break
			}
		}
	}
	if lt == nil {
		return ParentLinkResolution{}, false
	}
	parentType := lt.To.ObjectType
	if lt.To.ObjectType == ot.APIName && lt.From.ObjectType != ot.APIName {
		parentType = lt.From.ObjectType
	}
	fkProp := ""
	if lt.ForeignKey != nil && lt.ForeignKey.On == ot.APIName {
		fkProp = lt.ForeignKey.Property
	}
	return ParentLinkResolution{
		LinkType:   lt,
		ParentType: parentType,
		FKProperty: fkProp,
	}, true
}

// EnforceMarkingInheritance computes the strict non-downgrading union of all default, parent-inherited,
// existing, and explicitly requested markings, and returns any markings missing from callerMarkings.
func EnforceMarkingInheritance(callerMarkings []string, sets ...[]string) (finalMarkings []string, missing []string) {
	finalMarkings = UnionMarkings(sets...)
	if len(finalMarkings) == 0 {
		return nil, nil
	}
	missing = MissingMarkings(callerMarkings, finalMarkings)
	return finalMarkings, missing
}

// MarkingForbiddenError builds a structured 403 error carrying missingMarkings and object context
// so the Console can directly open a pre-populated Self-Service JIT elevation request.
func MarkingForbiddenError(code, msg string, missing []string, objectType, primaryKey string) *apperr.Error {
	details := map[string]any{
		"missingMarkings": NormalizeMarkings(missing),
	}
	if objectType != "" {
		details["objectType"] = objectType
	}
	if primaryKey != "" {
		details["primaryKey"] = primaryKey
	}
	return apperr.New(http.StatusForbidden, code, "%s", msg).WithDetails(details)
}
