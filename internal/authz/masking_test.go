package authz_test

import (
	"strings"
	"testing"

	"github.com/acme/ontology/internal/authz"
	"github.com/acme/ontology/internal/spec"
)

func TestPropertyMaskingModesAndSQLPushdown(t *testing.T) {
	ot := &spec.ObjectType{
		APIName: "Shipment",
		Properties: map[string]*spec.Property{
			"id":     {APIName: "id", Type: spec.TypeRef{Base: spec.TString}},
			"region": {APIName: "region", Type: spec.TypeRef{Base: spec.TString}},
			"unitCost": {
				APIName: "unitCost",
				Type:    spec.TypeRef{Base: spec.TDouble},
				MaskingPolicy: &spec.PropertyMaskingPolicy{
					Combine:     "ANY",
					MaskMode:    spec.MaskModeNull,
					BypassRoles: []string{"finance_admin"},
					Rules: []spec.RestrictedViewRule{
						{Expr: "region == actor.attributes.region"},
						{Expr: "'finance_auditor' IN actor.groups"},
					},
				},
			},
		},
	}

	ap := ot.Properties["unitCost"]
	euActor := authz.ActorContext{ID: "u1", Attributes: map[string]any{"region": "EU"}}
	cnActor := authz.ActorContext{ID: "u2", Attributes: map[string]any{"region": "CN"}}
	auditor := authz.ActorContext{ID: "u3", Groups: []string{"finance_auditor"}}
	bypass := authz.ActorContext{ID: "u4", Roles: []string{"finance_admin"}}

	row := map[string]any{"id": "S-1", "region": "CN", "unitCost": 420.5}

	if ok, _, _, err := authz.MatchPropertyMasking(ot, ap, euActor, row); err != nil || ok {
		t.Fatalf("expected EU actor masked on CN row, got ok=%t err=%v", ok, err)
	}
	if ok, _, _, err := authz.MatchPropertyMasking(ot, ap, cnActor, row); err != nil || !ok {
		t.Fatalf("expected CN actor unmasked on CN row, got ok=%t err=%v", ok, err)
	}
	if ok, _, _, err := authz.MatchPropertyMasking(ot, ap, auditor, row); err != nil || !ok {
		t.Fatalf("expected finance_auditor unmasked, got ok=%t err=%v", ok, err)
	}
	if ok, bypassed, role, err := authz.MatchPropertyMasking(ot, ap, bypass, row); err != nil || !ok || !bypassed || role != "finance_admin" {
		t.Fatalf("expected bypass role finance_admin, got ok=%t bypassed=%t role=%q err=%v", ok, bypassed, role, err)
	}

	sqlExpr, _, _, err := authz.CompilePropertyMaskingSQL(ot, ap, euActor, func(propName string) (string, *spec.Property, error) {
		return `"t0"."` + propName + `"`, ot.Properties[propName], nil
	}, func(val any, cast string) string { return "$1" + cast })
	if err != nil || !strings.Contains(sqlExpr, `"t0"."region"`) {
		t.Fatalf("unexpected compiled masking SQL: %q err=%v", sqlExpr, err)
	}

	if got := authz.ApplyPropertyMask(spec.MaskModeNull, 420.5); got != nil {
		t.Fatalf("NULL mask should return nil, got %v", got)
	}
	if got := authz.ApplyPropertyMask(spec.MaskModeLast4, "13800138000"); got != "****8000" {
		t.Fatalf("LAST4 mask got %v", got)
	}
	if got := authz.ApplyPropertyMask(spec.MaskModeEmail, "alice@acme.com"); got != "a***@acme.com" {
		t.Fatalf("EMAIL mask got %v", got)
	}
	if got, ok := authz.ApplyPropertyMask(spec.MaskModeSHA256Prefix, "secret-1").(string); !ok || !strings.HasPrefix(got, "sha256:") || len(got) != 19 {
		t.Fatalf("SHA256_PREFIX mask got %v", got)
	}
	if got := authz.ApplyPropertyMask(spec.MaskModeLast4, nil); got != nil {
		t.Fatalf("nil value must remain nil when masked, got %v", got)
	}
}
