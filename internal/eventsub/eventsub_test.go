package eventsub

import (
	"context"
	"strings"
	"testing"
	"testing/fstest"
	"time"

	"github.com/acme/ontology/internal/authz"
	"github.com/acme/ontology/internal/secrets"
	"github.com/acme/ontology/internal/serviceprincipal"
	"github.com/acme/ontology/internal/spec"
)

type contextualMapFGA struct {
	direct map[string]bool
	// allowedByTuple lets tests assert contextual tuples derived from before/after props.
	allowIfTuple func(user, relation, object string, extra []authz.Tuple) bool
}

func (m contextualMapFGA) Check(_ context.Context, user, relation, object string) (bool, error) {
	return m.direct[user+"|"+relation+"|"+object], nil
}

func (m contextualMapFGA) CheckWith(_ context.Context, user, relation, object string, extra []authz.Tuple) (bool, error) {
	if m.direct[user+"|"+relation+"|"+object] {
		return true, nil
	}
	if m.allowIfTuple != nil {
		return m.allowIfTuple(user, relation, object, extra), nil
	}
	return false, nil
}

func compileEventSubOntology(t *testing.T) *spec.CompiledOntology {
	t.Helper()
	files, ld := spec.LoadFS(fstest.MapFS{
		"ontology.yaml": {Data: []byte(`ontology:
  apiName: supply
  displayName: Supply Chain
  cipherChannels:
    - apiName: pii
      defaultMaskPattern: last4
`)},
		"objects.yaml": {Data: []byte(`objectType:
  apiName: SupplyAlert
  primaryKey: alertId
  titleProperty: alertId
  authz:
    fgaType: supply_alert
    tuples:
      - relation: region_scope
        target: "region:{{region}}"
  restrictedView:
    combine: ALL
    rules:
      - name: same_dept
        expr: "department == actor.department"
  properties:
    alertId: { type: string, required: true }
    region: { type: string }
    department: { type: string }
    severity: { type: string, constraints: { enum: [LOW, HIGH, CRITICAL] } }
    summary: { type: string }
    secretMargin: { type: string, sensitivity: RESTRICTED }
    contactPhone: { type: string, cipher: { channel: pii, maskPattern: last4 } }
`)},
		"webhooks.yaml": {Data: []byte(`webhooks:
  - name: apacOpsWebhook
    url: "https://ops.internal/events"
`)},
		"events.yaml": {Data: []byte(`eventSubscriptions:
  - apiName: apacCriticalAlertStream
    displayName: APAC Critical Alerts
    objectType: SupplyAlert
    principalId: svc-apac-ops
    filter:
      and:
        - eq: { field: region, value: APAC }
        - in: { field: severity, values: [CRITICAL, HIGH] }
    events: [ADDED, MODIFIED, REMOVED]
    target:
      webhook: apacOpsWebhook
`)},
	}, "mem")
	if ld.HasErrors(false) {
		t.Fatalf("load: %v", ld)
	}
	ont, cd := spec.Compile(files)
	if cd.HasErrors(false) {
		t.Fatalf("compile: %v", cd)
	}
	return ont
}

func TestEvaluatorZeroLeakageEdgeMatrixCipherMaskAndRedaction(t *testing.T) {
	ont := compileEventSubOntology(t)
	sub := ont.EventSubscriptions["apacCriticalAlertStream"]
	principal := &serviceprincipal.Profile{
		ID:         "usr_svc_1",
		Username:   "svc-apac-ops",
		OrgID:      "default",
		Department: "ops-apac",
		Groups:     []string{"grp-apac"},
		Clearance:  "INTERNAL",
		Markings:   []string{"REGION:APAC"},
	}
	ev := &Evaluator{
		Authorizer: contextualMapFGA{
			allowIfTuple: func(user, relation, object string, extra []authz.Tuple) bool {
				if user != "user:svc-apac-ops" || relation != "viewer" {
					return false
				}
				for _, tp := range extra {
					if tp.Relation == "region_scope" && tp.User == "region:APAC" && tp.Object == object {
						return true
					}
				}
				return false
			},
		},
	}

	ctx := context.Background()
	now := time.Now().UTC()
	cipherVal := secrets.CipherEnvelopePrefix + "v1:deadbeef1234"

	// 1. Invisible/unmatched -> visible+matched => ADDED with __redacted and masked Cipher (never raw ciphertext!).
	added, err := ev.Evaluate(ctx, ont, sub, principal, RawObjectTransition{
		OutboxID:   10,
		Ontology:   "supply",
		ObjectType: "SupplyAlert",
		PK:         "AL-1",
		Op:         "CREATE",
		After: map[string]any{
			"alertId":      "AL-1",
			"region":       "APAC",
			"department":   "ops-apac",
			"severity":     "CRITICAL",
			"summary":      "Port congestion",
			"secretMargin": "$9.9M",
			"contactPhone": cipherVal,
		},
		AfterMarkings: []string{"REGION:APAC"},
		OccurredAt:    now,
	})
	if err != nil || added == nil || added.EventType != spec.EventSubAdded {
		t.Fatalf("expected ADDED event, got %+v err=%v", added, err)
	}
	if _, leaked := added.Properties["secretMargin"]; leaked {
		t.Fatalf("RESTRICTED secretMargin must be stripped from properties: %+v", added.Properties)
	}
	if len(added.Redacted) != 1 || added.Redacted[0] != "secretMargin" {
		t.Fatalf("expected __redacted=[secretMargin], got %v", added.Redacted)
	}
	phoneStr, _ := added.Properties["contactPhone"].(string)
	if phoneStr == "" || strings.Contains(phoneStr, secrets.CipherEnvelopePrefix) || strings.Contains(phoneStr, "deadbeef") {
		t.Fatalf("cipher contactPhone must be masked and never expose ciphertext, got %q", phoneStr)
	}

	// 2. Visible -> visible where ONLY unauthorized column (secretMargin) changes => SUPPRESSED (nil)!
	suppressed, err := ev.Evaluate(ctx, ont, sub, principal, RawObjectTransition{
		OutboxID:   11,
		Ontology:   "supply",
		ObjectType: "SupplyAlert",
		PK:         "AL-1",
		Op:         "MODIFY",
		Before: map[string]any{
			"alertId": "AL-1", "region": "APAC", "department": "ops-apac", "severity": "CRITICAL",
			"summary": "Port congestion", "secretMargin": "$9.9M", "contactPhone": cipherVal,
		},
		After: map[string]any{
			"alertId": "AL-1", "region": "APAC", "department": "ops-apac", "severity": "CRITICAL",
			"summary": "Port congestion", "secretMargin": "$12.5M", "contactPhone": cipherVal,
		},
		BeforeMarkings: []string{"REGION:APAC"},
		AfterMarkings:  []string{"REGION:APAC"},
		OccurredAt:     now,
	})
	if err != nil || suppressed != nil {
		t.Fatalf("expected MODIFIED with only unauthorized column change to be suppressed, got %+v err=%v", suppressed, err)
	}

	// 3. Visible -> visible where a permitted column (summary) changes => MODIFIED with only visible changedFields.
	modified, err := ev.Evaluate(ctx, ont, sub, principal, RawObjectTransition{
		OutboxID:   12,
		Ontology:   "supply",
		ObjectType: "SupplyAlert",
		PK:         "AL-1",
		Op:         "MODIFY",
		Before: map[string]any{
			"alertId": "AL-1", "region": "APAC", "department": "ops-apac", "severity": "CRITICAL",
			"summary": "Port congestion", "secretMargin": "$9.9M", "contactPhone": cipherVal,
		},
		After: map[string]any{
			"alertId": "AL-1", "region": "APAC", "department": "ops-apac", "severity": "CRITICAL",
			"summary": "Port cleared", "secretMargin": "$15.0M", "contactPhone": cipherVal,
		},
		BeforeMarkings: []string{"REGION:APAC"},
		AfterMarkings:  []string{"REGION:APAC"},
		OccurredAt:     now,
	})
	if err != nil || modified == nil || modified.EventType != spec.EventSubModified {
		t.Fatalf("expected MODIFIED event, got %+v err=%v", modified, err)
	}
	if len(modified.ChangedFields) != 1 || modified.ChangedFields[0] != "summary" {
		t.Fatalf("expected changedFields=[summary] (no secretMargin leak), got %v", modified.ChangedFields)
	}

	// 4. Visible -> lost CBAC marking (or filter unmatched / region moved to EMEA) => REMOVED with ZERO post-change props!
	removed, err := ev.Evaluate(ctx, ont, sub, principal, RawObjectTransition{
		OutboxID:   13,
		Ontology:   "supply",
		ObjectType: "SupplyAlert",
		PK:         "AL-1",
		Op:         "MODIFY",
		Before: map[string]any{
			"alertId": "AL-1", "region": "APAC", "department": "ops-apac", "severity": "CRITICAL", "summary": "Port cleared",
		},
		After: map[string]any{
			"alertId": "AL-1", "region": "APAC", "department": "ops-apac", "severity": "CRITICAL", "summary": "TOP SECRET MOVE",
		},
		BeforeMarkings: []string{"REGION:APAC"},
		AfterMarkings:  []string{"REGION:APAC", "EYES:ONLY"},
		OccurredAt:     now,
	})
	if err != nil || removed == nil || removed.EventType != spec.EventSubRemoved {
		t.Fatalf("expected REMOVED event on marking escalation, got %+v err=%v", removed, err)
	}
	if len(removed.Properties) != 0 || len(removed.ChangedFields) != 0 || removed.PK != "AL-1" {
		t.Fatalf("REMOVED must carry ONLY pk + metadata and ZERO properties, got %+v", removed)
	}

	// 5. Invisible -> invisible (EMEA / wrong department) => silent drop, zero PK leakage!
	dropped, err := ev.Evaluate(ctx, ont, sub, principal, RawObjectTransition{
		OutboxID:   14,
		Ontology:   "supply",
		ObjectType: "SupplyAlert",
		PK:         "AL-EMEA-9",
		Op:         "CREATE",
		After: map[string]any{
			"alertId": "AL-EMEA-9", "region": "EMEA", "department": "ops-emea", "severity": "CRITICAL", "summary": "Hidden",
		},
		AfterMarkings: []string{"REGION:EMEA"},
		OccurredAt:    now,
	})
	if err != nil || dropped != nil {
		t.Fatalf("expected invisible->invisible silent drop, got %+v err=%v", dropped, err)
	}
}
