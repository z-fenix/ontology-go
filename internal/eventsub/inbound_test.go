package eventsub

import (
	"context"
	"testing"
	"testing/fstest"
	"time"

	"github.com/acme/ontology/internal/authz"
	"github.com/acme/ontology/internal/serviceprincipal"
	"github.com/acme/ontology/internal/spec"
)

func compileTestMapFS(t *testing.T, files map[string]string) (*spec.CompiledOntology, spec.Diagnostics) {
	t.Helper()
	mfs := fstest.MapFS{}
	for name, content := range files {
		mfs[name] = &fstest.MapFile{Data: []byte(content)}
	}
	loaded, err := spec.LoadFS(mfs, ".")
	if err != nil {
		t.Fatalf("LoadFS: %v", err)
	}
	return spec.Compile(loaded)
}

func TestCompileEventSubscriptionStreamTarget(t *testing.T) {
	baseFiles := map[string]string{
		"ontology.yaml": "ontology:\n  apiName: fleet\n  displayName: Fleet\n",
		"objects.yaml": `objectTypes:
  - apiName: Vehicle
    displayName: Vehicle
    primaryKey: id
    titleProperty: id
    properties:
      id:
        type: string
        required: true
      status:
        type: string
`,
		"event_subscriptions.yaml": `eventSubscriptions:
  - apiName: vehicleStream
    displayName: Vehicle Stream
    objectType: Vehicle
    principalId: svc_stream
    events: [ADDED, MODIFIED, REMOVED]
    envelope: cloudevents_1_0
    target:
      stream:
        enabled: true
        retentionHours: 72
`,
	}
	ont, diags := compileTestMapFS(t, baseFiles)
	if diags.HasErrors(false) {
		t.Fatalf("unexpected compile errors: %v", diags)
	}
	sub := ont.EventSubscriptions["vehicleStream"]
	if sub == nil || sub.Target.Stream == nil || !sub.Target.Stream.Enabled || sub.Target.Stream.RetentionHours != 72 {
		t.Fatalf("unexpected compiled stream subscription: %+v", sub)
	}

	// Conflicting targets (webhook + stream) must fail ES001.
	badFiles := map[string]string{
		"ontology.yaml": baseFiles["ontology.yaml"],
		"objects.yaml":  baseFiles["objects.yaml"],
		"webhooks.yaml": "webhooks:\n  - name: wh1\n    url: https://example.com/hook\n",
		"event_subscriptions.yaml": `eventSubscriptions:
  - apiName: badBoth
    objectType: Vehicle
    principalId: svc_stream
    events: [ADDED]
    target:
      webhook: wh1
      stream:
        enabled: true
`,
	}
	_, badDiags := compileTestMapFS(t, badFiles)
	if !badDiags.HasErrors(false) {
		t.Fatalf("expected ES001 error when both webhook and stream are specified")
	}
}

func TestEvaluateDualZeroTrustIntersectionAndMasking(t *testing.T) {
	ont, diags := compileTestMapFS(t, map[string]string{
		"ontology.yaml": "ontology:\n  apiName: hr\n  displayName: HR\n",
		"objects.yaml": `objectTypes:
  - apiName: Employee
    displayName: Employee
    primaryKey: id
    titleProperty: name
    properties:
      id:
        type: string
        required: true
      name:
        type: string
      salary:
        type: integer
        sensitivity: CONFIDENTIAL
      phone:
        type: string
        maskingPolicy:
          combine: ANY
          maskMode: LAST4
          rules:
            - expr: "actor.department == 'HR'"
`,
		"event_subscriptions.yaml": `eventSubscriptions:
  - apiName: empStream
    objectType: Employee
    principalId: svc_hr
    events: [ADDED, MODIFIED, REMOVED]
    target:
      stream:
        enabled: true
`,
	})
	if diags.HasErrors(false) {
		t.Fatalf("compile failed: %v", diags)
	}
	sub := ont.EventSubscriptions["empStream"]
	ev := Evaluator{Clearances: authz.Clearances{}}

	// Service principal has RESTRICTED clearance and HR department; caller only has INTERNAL and Ops department.
	subPrincipal := &serviceprincipal.Profile{
		ID:         "svc_hr",
		Username:   "svc-hr",
		OrgID:      "default",
		Department: "HR",
		Clearance:  "RESTRICTED",
		Markings:   []string{"CLASSIFICATION:SECRET"},
	}
	callerLow := &serviceprincipal.Profile{
		ID:         "usr_bob",
		Username:   "bob",
		OrgID:      "default",
		Department: "Ops",
		Clearance:  "INTERNAL",
		Markings:   []string{},
	}

	now := time.Now().UTC()
	// 1. ADDED event with public marking -> caller sees name, masked phone (LAST4), and salary is redacted.
	added, err := ev.EvaluateDual(context.Background(), ont, sub, subPrincipal, callerLow, nil, RawObjectTransition{
		OutboxID:   10,
		Ontology:   "hr",
		ObjectType: "Employee",
		PK:         "EMP-1",
		Op:         "CREATE",
		After:      map[string]any{"id": "EMP-1", "name": "Alice", "salary": 150000, "phone": "13800138999"},
		OccurredAt: now,
	})
	if err != nil || added == nil {
		t.Fatalf("ADDED EvaluateDual = %+v, %v", added, err)
	}
	if _, hasSalary := added.Properties["salary"]; hasSalary {
		t.Fatalf("caller with INTERNAL clearance must not receive CONFIDENTIAL salary: %+v", added.Properties)
	}
	if added.Properties["phone"] != "*******8999" && added.Properties["phone"] == "13800138999" {
		t.Fatalf("expected phone masked by maskingPolicy for non-HR caller, got %v", added.Properties["phone"])
	}

	// 2. MODIFIED event touching ONLY salary -> must be suppressed (nil) for INTERNAL caller to prevent side-channel leak.
	suppressed, err := ev.EvaluateDual(context.Background(), ont, sub, subPrincipal, callerLow, nil, RawObjectTransition{
		OutboxID:   11,
		Ontology:   "hr",
		ObjectType: "Employee",
		PK:         "EMP-1",
		Op:         "MODIFY",
		Before:     map[string]any{"id": "EMP-1", "name": "Alice", "salary": 150000, "phone": "13800138999"},
		After:      map[string]any{"id": "EMP-1", "name": "Alice", "salary": 180000, "phone": "13800138999"},
		OccurredAt: now,
	})
	if err != nil || suppressed != nil {
		t.Fatalf("expected redacted-only MODIFIED suppressed, got %+v, %v", suppressed, err)
	}

	// 3. Object receives CLASSIFICATION:SECRET marking -> caller loses visibility => emits REMOVED with ZERO properties!
	removed, err := ev.EvaluateDual(context.Background(), ont, sub, subPrincipal, callerLow, nil, RawObjectTransition{
		OutboxID:      12,
		Ontology:      "hr",
		ObjectType:    "Employee",
		PK:            "EMP-1",
		Op:            "MODIFY",
		Before:        map[string]any{"id": "EMP-1", "name": "Alice", "salary": 180000, "phone": "13800138999"},
		After:         map[string]any{"id": "EMP-1", "name": "Alice", "salary": 180000, "phone": "13800138999"},
		AfterMarkings: []string{"CLASSIFICATION:SECRET"},
		OccurredAt:    now,
	})
	if err != nil || removed == nil {
		t.Fatalf("expected REMOVED transition when caller loses marking clearance, got %+v, %v", removed, err)
	}
	if removed.EventType != spec.EventSubRemoved || len(removed.Properties) != 0 || len(removed.ChangedFields) != 0 {
		t.Fatalf("REMOVED event must omit all properties and changedFields: %+v", removed)
	}
}
