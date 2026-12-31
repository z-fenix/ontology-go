package eventsub

import (
	"slices"
	"testing"
	"time"

	"github.com/acme/ontology/internal/serviceprincipal"
	"github.com/acme/ontology/internal/spec"
)

func TestFormatCloudEvent10AndSecurityTrimmedSubscriptionSchema(t *testing.T) {
	now := time.Date(2026, 12, 31, 8, 30, 0, 0, time.UTC)
	ev := DeliveredEvent{
		DeliveryID:   "dlv-42",
		Ontology:     "mro",
		Subscription: "wo_stream",
		EventType:    "MODIFY",
		ObjectType:   "WorkOrder",
		PK:           "WO-77",
		OutboxID:     901,
		OccurredAt:   now,
		Properties:   map[string]any{"orderId": "WO-77", "status": "OPEN"},
		Redacted:     []string{"costCenter"},
	}

	ce, attrs := FormatCloudEvent10(ev)
	if ce["specversion"] != "1.0" {
		t.Fatalf("expected specversion 1.0, got %v", ce["specversion"])
	}
	if ce["type"] != "com.ontology.mro.WorkOrder.modify" {
		t.Fatalf("unexpected CloudEvent type: %v", ce["type"])
	}
	if ce["source"] != "/ontologies/mro/subscriptions/wo_stream" {
		t.Fatalf("unexpected CloudEvent source: %v", ce["source"])
	}
	if ce["subject"] != "WorkOrder/WO-77" {
		t.Fatalf("unexpected CloudEvent subject: %v", ce["subject"])
	}
	if attrs["specversion"] != "1.0" || attrs["id"] != "dlv-42" || attrs["subject"] != "WorkOrder/WO-77" {
		t.Fatalf("unexpected CloudEvent binary attributes: %+v", attrs)
	}

	ont := &spec.CompiledOntology{
		APIName: "mro",
		ObjectTypes: map[string]*spec.ObjectType{
			"WorkOrder": {
				APIName:       "WorkOrder",
				PrimaryKey:    "orderId",
				PropertyOrder: []string{"orderId", "status", "secretNotes", "markedTag", "cipherPin", "purposeOnly"},
				Properties: map[string]*spec.Property{
					"orderId": {APIName: "orderId", Type: spec.TypeRef{Base: spec.TString}, Required: true, Sensitivity: spec.SensPublic},
					"status":  {APIName: "status", Type: spec.TypeRef{Base: spec.TString}, Sensitivity: spec.SensInternal},
					"secretNotes": {
						APIName:     "secretNotes",
						Type:        spec.TypeRef{Base: spec.TString},
						Sensitivity: spec.SensRestricted,
					},
					"markedTag": {
						APIName:     "markedTag",
						Type:        spec.TypeRef{Base: spec.TString},
						Sensitivity: spec.SensInternal,
						Markings:    []string{"ITAR"},
					},
					"cipherPin": {
						APIName:     "cipherPin",
						Type:        spec.TypeRef{Base: spec.TString},
						Sensitivity: spec.SensInternal,
						Cipher:      &spec.PropertyCipherConfig{Channel: "pii"},
					},
					"purposeOnly": {
						APIName:         "purposeOnly",
						Type:            spec.TypeRef{Base: spec.TString},
						Sensitivity:     spec.SensInternal,
						RequirePurpose:  true,
						AllowedPurposes: []string{"SAFETY_AUDIT"},
					},
				},
			},
		},
	}
	sub := &spec.EventSubscription{
		APIName:     "wo_stream",
		DisplayName: "WorkOrder Stream",
		ObjectType:  "WorkOrder",
		PrincipalID: "svc-reader",
		Events:      []string{"CREATE", "MODIFY"},
		Envelope:    spec.EventEnvelopeCloudEvents10,
	}
	sp := &serviceprincipal.Profile{
		ID:        "svc-reader",
		Clearance: string(spec.SensInternal),
		Markings:  []string{"OPS"},
		Purposes:  []string{"BILLING"},
	}

	res, err := BuildSubscriptionJSONSchema(ont, sub, sp)
	if err != nil {
		t.Fatalf("BuildSubscriptionJSONSchema: %v", err)
	}
	if res.Envelope != spec.EventEnvelopeCloudEvents10 {
		t.Fatalf("expected cloudevents_1_0 envelope, got %q", res.Envelope)
	}
	if !slices.Equal(res.ReadableFields, []string{"orderId", "status"}) {
		t.Fatalf("expected only [orderId status] readable, got %v", res.ReadableFields)
	}
	for _, wantOmitted := range []string{"secretNotes", "markedTag", "cipherPin", "purposeOnly"} {
		if !slices.Contains(res.OmittedFields, wantOmitted) {
			t.Errorf("expected %q omitted from schema, omitted=%v", wantOmitted, res.OmittedFields)
		}
	}
	if res.JSONSchema["$schema"] != "https://json-schema.org/draft/2020-12/schema" {
		t.Fatalf("unexpected $schema: %v", res.JSONSchema["$schema"])
	}
}
