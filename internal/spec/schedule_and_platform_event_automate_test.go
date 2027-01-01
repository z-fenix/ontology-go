package spec

import (
	"testing"
	"testing/fstest"
)

func compileAutomationSpecFS(t *testing.T, extra map[string]string) (*CompiledOntology, Diagnostics) {
	t.Helper()
	mfs := fstest.MapFS{
		"ontology.yaml": &fstest.MapFile{Data: []byte("ontology:\n  apiName: ops\n  displayName: Ops\n")},
		"objects.yaml": &fstest.MapFile{Data: []byte(`objectTypes:
  - apiName: WorkOrder
    displayName: Work Order
    primaryKey: id
    titleProperty: title
    properties:
      id:
        type: string
        required: true
      title:
        type: string
        required: true
      status:
        type: string
`)},
		"actions.yaml": &fstest.MapFile{Data: []byte(`actionTypes:
  - apiName: escalateWorkOrder
    displayName: Escalate Work Order
    parameters:
      wo:
        type: objectRef<WorkOrder>
        required: true
      note:
        type: string
    rules:
      - modifyObject:
          object: "{{wo}}"
          set:
            status: "'ESCALATED'"
`)},
	}
	for k, v := range extra {
		mfs[k] = &fstest.MapFile{Data: []byte(v)}
	}
	files, err := LoadFS(mfs, ".")
	if err != nil {
		t.Fatalf("LoadFS: %v", err)
	}
	return Compile(files)
}

func TestScheduleObjectSetSweepAndPlatformEventCompilation(t *testing.T) {
	ont, diags := compileAutomationSpecFS(t, map[string]string{
		"automations.yaml": `automationTypes:
  - apiName: nightlySweep
    displayName: Nightly WorkOrder Sweep
    trigger:
      schedule:
        cron: "0 2 * * *"
        timezone: UTC
        executionMode: ATOMIC_BATCH
        maxObjectsPerRun: 500
        objectSet:
          objectType: WorkOrder
          where:
            eq:
              field: status
              value: OPEN
          condition: "object.status == 'OPEN'"
    action:
      type: escalateWorkOrder
      parameters:
        wo: "{{object.id}}"
        note: "Swept at {{now}}"
  - apiName: driftAutoHeal
    displayName: Schema Drift Auto Triage
    trigger:
      platformEvent:
        kinds: [SCHEMA_DRIFT_DETECTED, PIPELINE_FAILED, FINOPS_BUDGET_THRESHOLD]
        minSeverity: WARNING
        objectType: WorkOrder
        quarantineThreshold: 25
    effects:
      - id: notifyOps
        kind: notify
        notify:
          channel: IN_APP
          recipients: ["alice"]
          subject: "Platform alert {{event.kind}}"
          body: "{{event.summary}}"
`,
	})
	if diags.HasErrors(false) {
		t.Fatalf("unexpected compile errors: %v", diags)
	}
	sw := ont.Automations["nightlySweep"]
	if sw == nil || sw.Trigger.Schedule == nil || sw.Trigger.Schedule.ObjectSet == nil {
		t.Fatalf("expected nightlySweep schedule.objectSet compiled: %+v", sw)
	}
	if sw.Trigger.Schedule.ExecutionMode != "ATOMIC_BATCH" || sw.Trigger.Schedule.MaxObjectsPerRun != 500 {
		t.Fatalf("unexpected schedule config: %+v", sw.Trigger.Schedule)
	}
	pe := ont.Automations["driftAutoHeal"]
	if pe == nil || pe.Trigger.PlatformEvent == nil || len(pe.Trigger.PlatformEvent.Kinds) != 3 {
		t.Fatalf("expected driftAutoHeal platformEvent compiled: %+v", pe)
	}

	// AU013 violation: maxObjectsPerRun > 1000 & missing objectSet with FOR_EACH_OBJECT.
	_, badSched := compileAutomationSpecFS(t, map[string]string{
		"automations.yaml": `automationTypes:
  - apiName: badSweep
    trigger:
      schedule:
        cron: "0 2 * * *"
        executionMode: FOR_EACH_OBJECT
        maxObjectsPerRun: 5000
    action:
      type: escalateWorkOrder
      parameters:
        wo: "WO-1"
`,
	})
	if !badSched.HasErrors(false) {
		t.Fatalf("expected AU013 errors for invalid schedule config")
	}

	// AU014 violation: invalid platformEvent kind.
	_, badPE := compileAutomationSpecFS(t, map[string]string{
		"automations.yaml": `automationTypes:
  - apiName: badPlatformEvent
    trigger:
      platformEvent:
        kinds: [UNKNOWN_KIND]
        minSeverity: BOGUS
    effects:
      - id: n1
        kind: notify
        notify:
          recipients: ["alice"]
          subject: "x"
`,
	})
	if !badPE.HasErrors(false) {
		t.Fatalf("expected AU014 errors for invalid platformEvent kind/severity")
	}
}
