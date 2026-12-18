package authz

import (
	"fmt"
	"strings"
	"testing"

	"github.com/acme/ontology/internal/spec"
)

func testRestrictedObjectType() *spec.ObjectType {
	return &spec.ObjectType{
		APIName: "SupplyOrder",
		Properties: map[string]*spec.Property{
			"orderId":    {APIName: "orderId", Type: spec.TypeRef{Base: spec.TString}, Column: "order_id"},
			"region":     {APIName: "region", Type: spec.TypeRef{Base: spec.TString}, Column: "region"},
			"ownerId":    {APIName: "ownerId", Type: spec.TypeRef{Base: spec.TString}, Column: "owner_id"},
			"riskScore":  {APIName: "riskScore", Type: spec.TypeRef{Base: spec.TInteger}, Column: "risk_score"},
			"reviewers":  {APIName: "reviewers", Type: spec.TypeRef{Base: spec.TArray}, Column: "reviewers"},
			"department": {APIName: "department", Type: spec.TypeRef{Base: spec.TString}, Column: "department"},
		},
		RestrictedView: &spec.RestrictedViewPolicy{
			Combine:     "ALL",
			BypassRoles: []string{"sys_admin", "platform_admin"},
			Rules: []spec.RestrictedViewRule{
				{
					Expr:        "(region == actor.attributes.region OR region IN actor.groups OR ownerId == actor.id) AND riskScore >= 0",
					Description: "Users see orders in their assigned region/groups or owned by themselves",
				},
			},
		},
	}
}

func TestRestrictedViewSQLAndInMemoryParity(t *testing.T) {
	ot := testRestrictedObjectType()

	// 1. Regular actor in APAC region
	bob := ActorContext{
		ID:         "bob",
		OrgID:      "default",
		Department: "supply_ops",
		Groups:     []string{"apac_ops", "CN-EAST"},
		Roles:      []string{"operator"},
		Attributes: map[string]any{"region": "APAC"},
	}

	var args []any
	sqlExpr, bypassed, _, err := CompileRestrictedViewSQL(ot, bob,
		func(prop string) (string, *spec.Property, error) {
			p := ot.Properties[prop]
			return `t1."` + p.Column + `"`, p, nil
		},
		func(val any, cast string) string {
			args = append(args, val)
			return fmt.Sprintf("$%d%s", len(args), cast)
		},
	)
	if err != nil {
		t.Fatalf("CompileRestrictedViewSQL: %v", err)
	}
	if bypassed {
		t.Fatalf("bob must not bypass Restricted View")
	}
	if !strings.Contains(sqlExpr, `t1."region" = $1::text`) || !strings.Contains(sqlExpr, `t1."owner_id" = $`) {
		t.Fatalf("unexpected compiled SQL: %s (args=%v)", sqlExpr, args)
	}
	if len(args) != 5 {
		t.Fatalf("expected 5 bound parameters (APAC, apac_ops, CN-EAST, bob, 0), got %d: %v", len(args), args)
	}

	// Verify in-memory matches
	rowAPAC := map[string]any{"region": "APAC", "ownerId": "charlie", "riskScore": 80}
	if ok, _, _, err := MatchRestrictedView(ot, bob, rowAPAC); err != nil || !ok {
		t.Fatalf("expected APAC row visible to bob: ok=%v err=%v", ok, err)
	}
	rowEMEA := map[string]any{"region": "EMEA", "ownerId": "charlie", "riskScore": 80}
	if ok, _, _, err := MatchRestrictedView(ot, bob, rowEMEA); err != nil || ok {
		t.Fatalf("expected EMEA row hidden from bob: ok=%v err=%v", ok, err)
	}
	rowEMEAProtectedByOwner := map[string]any{"region": "EMEA", "ownerId": "bob", "riskScore": 10}
	if ok, _, _, err := MatchRestrictedView(ot, bob, rowEMEAProtectedByOwner); err != nil || !ok {
		t.Fatalf("expected bob-owned row visible even in EMEA")
	}

	// 2. Admin with explicit bypass role
	alice := ActorContext{
		ID:     "alice",
		Groups: []string{"sys_admin"},
		Roles:  []string{"platform_admin"},
	}
	sqlBypass, bypassed, matchedRole, err := CompileRestrictedViewSQL(ot, alice, nil, nil)
	if err != nil || !bypassed || sqlBypass != "TRUE" || matchedRole != "sys_admin" {
		t.Fatalf("expected bypass for alice: sql=%s bypassed=%v role=%q err=%v", sqlBypass, bypassed, matchedRole, err)
	}
	if ok, byp, _, err := MatchRestrictedView(ot, alice, rowEMEA); err != nil || !ok || !byp {
		t.Fatalf("expected alice bypass in memory")
	}
}

func TestRestrictedViewArrayMembershipAndStartsWith(t *testing.T) {
	ot := testRestrictedObjectType()
	ot.RestrictedView = &spec.RestrictedViewPolicy{
		Rules: []spec.RestrictedViewRule{
			{Expr: "actor.id IN reviewers OR department STARTS_WITH actor.department"},
		},
	}
	actor := ActorContext{ID: "li_wen", Department: "ENG"}
	if ok, _, _, err := MatchRestrictedView(ot, actor, map[string]any{"reviewers": []any{"alice", "li_wen"}, "department": "FIN"}); err != nil || !ok {
		t.Fatalf("expected actor.id IN reviewers to match")
	}
	if ok, _, _, err := MatchRestrictedView(ot, actor, map[string]any{"reviewers": []any{"alice"}, "department": "ENG-PLATFORM"}); err != nil || !ok {
		t.Fatalf("expected STARTS_WITH to match")
	}
	if ok, _, _, err := MatchRestrictedView(ot, actor, map[string]any{"reviewers": []any{"alice"}, "department": "FIN-AUDIT"}); err != nil || ok {
		t.Fatalf("expected non-matching row denied")
	}

	var args []any
	sqlExpr, _, _, err := CompileRestrictedViewSQL(ot, actor,
		func(prop string) (string, *spec.Property, error) {
			p := ot.Properties[prop]
			return `t1."` + p.Column + `"`, p, nil
		},
		func(val any, cast string) string {
			args = append(args, val)
			return fmt.Sprintf("$%d%s", len(args), cast)
		},
	)
	if err != nil {
		t.Fatalf("CompileRestrictedViewSQL: %v", err)
	}
	if !strings.Contains(sqlExpr, "@>") || !strings.Contains(sqlExpr, "LIKE") {
		t.Fatalf("unexpected SQL for IN array + STARTS_WITH: %s", sqlExpr)
	}
}
