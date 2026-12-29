package authz

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"strings"

	"github.com/acme/ontology/internal/spec"
)

// HasMaskingBypassRole reports whether actor matches any explicit bypass role/group on mp.
func HasMaskingBypassRole(mp *spec.PropertyMaskingPolicy, actor ActorContext) (bool, string) {
	if mp == nil || len(mp.BypassRoles) == 0 {
		return false, ""
	}
	return HasBypassRole(&spec.RestrictedViewPolicy{BypassRoles: mp.BypassRoles}, actor)
}

// CompilePropertyMaskingSQL compiles p.MaskingPolicy into a parameterized PostgreSQL boolean predicate
// evaluating to TRUE when actor is permitted to read the unmasked value of p on the current row.
func CompilePropertyMaskingSQL(
	ot *spec.ObjectType,
	p *spec.Property,
	actor ActorContext,
	colFn func(propName string) (string, *spec.Property, error),
	argFn func(val any, cast string) string,
) (sqlExpr string, bypassed bool, matchedBypass string, err error) {
	return CompilePropertyMaskingDialectSQL(ot, p, actor, RVDialectPG, colFn, argFn)
}

// CompilePropertyMaskingDialectSQL compiles p.MaskingPolicy into a parameterized SQL predicate for dialect.
func CompilePropertyMaskingDialectSQL(
	ot *spec.ObjectType,
	p *spec.Property,
	actor ActorContext,
	dialect RVSQLDialect,
	colFn func(propName string) (string, *spec.Property, error),
	argFn func(val any, cast string) string,
) (sqlExpr string, bypassed bool, matchedBypass string, err error) {
	if ot == nil || p == nil || p.MaskingPolicy == nil || len(p.MaskingPolicy.Rules) == 0 {
		return rvTrueLit(dialect), false, "", nil
	}
	mp := p.MaskingPolicy
	if ok, role := HasMaskingBypassRole(mp, actor); ok {
		return rvTrueLit(dialect), true, role, nil
	}
	joiner := " AND "
	if mp.EffectiveCombine() == "ANY" {
		joiner = " OR "
	}
	parts := make([]string, 0, len(mp.Rules))
	for _, rule := range mp.Rules {
		ast, perr := spec.ParseRestrictedExpr(rule.Expr)
		if perr != nil {
			return "", false, "", fmt.Errorf("maskingPolicy %s.%s parse: %w", ot.APIName, p.APIName, perr)
		}
		s, cerr := compileRVNodeSQL(ast, actor, dialect, false, colFn, argFn)
		if cerr != nil {
			return "", false, "", cerr
		}
		parts = append(parts, "("+s+")")
	}
	if len(parts) == 1 {
		return parts[0], false, "", nil
	}
	return "(" + strings.Join(parts, joiner) + ")", false, "", nil
}

// MatchPropertyMasking evaluates p.MaskingPolicy in memory against props for actor.
// Returns unmasked=true when the cell value may be shown unmasked to actor.
func MatchPropertyMasking(
	ot *spec.ObjectType,
	p *spec.Property,
	actor ActorContext,
	props map[string]any,
) (unmasked bool, bypassed bool, matchedBypass string, err error) {
	if ot == nil || p == nil || p.MaskingPolicy == nil || len(p.MaskingPolicy.Rules) == 0 {
		return true, false, "", nil
	}
	mp := p.MaskingPolicy
	if ok, role := HasMaskingBypassRole(mp, actor); ok {
		return true, true, role, nil
	}
	combineAny := mp.EffectiveCombine() == "ANY"
	for _, rule := range mp.Rules {
		ast, perr := spec.ParseRestrictedExpr(rule.Expr)
		if perr != nil {
			return false, false, "", fmt.Errorf("maskingPolicy %s.%s parse: %w", ot.APIName, p.APIName, perr)
		}
		ok := evalRVNode(ot, ast, actor, props, false)
		if combineAny && ok {
			return true, false, "", nil
		}
		if !combineAny && !ok {
			return false, false, "", nil
		}
	}
	return !combineAny, false, "", nil
}

// ApplyPropertyMask formats a masked cell value according to mode (NULL, LAST4, EMAIL, SHA256_PREFIX).
// Nil values remain nil so missing values are never fabricated into non-null strings.
func ApplyPropertyMask(mode string, val any) any {
	if val == nil {
		return nil
	}
	switch strings.ToUpper(strings.TrimSpace(mode)) {
	case "", spec.MaskModeNull:
		return nil
	case spec.MaskModeLast4:
		s := fmt.Sprint(val)
		r := []rune(s)
		if len(r) <= 4 {
			return "****"
		}
		return "****" + string(r[len(r)-4:])
	case spec.MaskModeEmail:
		s := fmt.Sprint(val)
		at := strings.IndexByte(s, '@')
		if at <= 0 {
			return "****"
		}
		local := []rune(s[:at])
		if len(local) > 1 {
			return string(local[0]) + "***" + s[at:]
		}
		return "***" + s[at:]
	case spec.MaskModeSHA256Prefix:
		sum := sha256.Sum256([]byte(fmt.Sprint(val)))
		return "sha256:" + hex.EncodeToString(sum[:6])
	default:
		return nil
	}
}
