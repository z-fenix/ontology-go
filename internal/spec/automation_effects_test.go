package spec_test

import (
	"fmt"
	"strings"
	"testing"
	"testing/fstest"

	"github.com/acme/ontology/internal/spec"
)

func TestAutomationMultiStepEffectsAndWindowsAU010(t *testing.T) {
	baseFiles := func(autoYAML string) fstest.MapFS {
		return fstest.MapFS{
			"ontology.yaml": &fstest.MapFile{Data: []byte("ontology:\n  apiName: auto_effects_test\n  displayName: Auto Effects\n")},
			"objects/wo.yaml": &fstest.MapFile{Data: []byte(`objectTypes:
  - apiName: WorkOrder
    primaryKey: id
    titleProperty: title
    properties:
      id: { type: string, required: true }
      title: { type: string, required: true }
      status: { type: string }
`)},
			"actions/wo.yaml": &fstest.MapFile{Data: []byte(`actionTypes:
  - apiName: escalateOrder
    parameters:
      wo: { type: objectRef<WorkOrder>, required: true }
      note: { type: string }
    rules:
      - modifyObject:
          object: "{{wo}}"
          set:
            status: "ESCALATED"
`)},
			"functions/fn.yaml": &fstest.MapFile{Data: []byte(`functionTypes:
  - apiName: scoreRisk
    displayName: Score Risk
    kind: llm
    parameters:
      status: { type: string }
    output:
      type: string
    llm:
      prompt:
        template: "Assess risk for status {{status}}"
`)},
			"automations/auto.yaml": &fstest.MapFile{Data: []byte(autoYAML)},
		}
	}

	t.Run("valid multi-step effects with mute and digest windows", func(t *testing.T) {
		fs := baseFiles(`automationTypes:
  - apiName: triagePipeline
    trigger:
      event:
        objectType: WorkOrder
        on: MODIFY
    muteWindowSeconds: 120
    muteScope: OBJECT
    digestWindowSeconds: 300
    digestNotify:
      channel: IN_APP
      recipients: ["ops-oncall"]
      subject: "WorkOrder Digest"
      body: "{{count}} updates"
    effects:
      - id: evaluateRisk
        kind: functionCall
        functionCall:
          function: scoreRisk
          parameters:
            status: "{{object.status}}"
      - id: runEscalate
        kind: action
        when: "steps.evaluateRisk.output == 'HIGH'"
        onError: ABORT
        action:
          type: escalateOrder
          parameters:
            wo: "{{pk}}"
            note: "Risk={{steps.evaluateRisk.output}}"
      - id: notifyTeam
        kind: notify
        onError: CONTINUE
        notify:
          channel: IN_APP
          recipients: ["alice"]
          subject: "Escalated {{pk}}"
          body: "Risk={{steps.evaluateRisk.output}}"
`)
		loaded, d1 := spec.LoadFS(fs, ".")
		if d1.HasErrors(false) {
			t.Fatalf("unexpected load errors: %v", d1)
		}
		ont, d2 := spec.Compile(loaded)
		if d2.HasErrors(false) {
			t.Fatalf("unexpected compile errors: %v", d2)
		}
		at := ont.Automations["triagePipeline"]
		if at == nil || len(at.Effects) != 3 {
			t.Fatalf("expected 3 compiled effects, got %+v", at)
		}
		if at.MuteWindowSeconds != 120 || at.MuteScope != "OBJECT" || at.DigestWindowSeconds != 300 {
			t.Fatalf("unexpected windows: %+v", at)
		}
	})

	t.Run("rejects duplicate step id, bad CEL when, unknown function, and combining action+effects", func(t *testing.T) {
		fs := baseFiles(`automationTypes:
  - apiName: badEffects
    trigger:
      event:
        objectType: WorkOrder
        on: CREATE
    muteWindowSeconds: -5
    muteScope: INVALID
    effects:
      - id: dupStep
        kind: functionCall
        when: "1 + 2"
        functionCall:
          function: nonexistentFn
      - id: dupStep
        kind: action
        onError: EXPLODE
        action:
          type: unknownAct
  - apiName: mixedModes
    trigger:
      event:
        objectType: WorkOrder
        on: CREATE
    action:
      type: escalateOrder
    effects:
      - id: step1
        kind: notify
        notify:
          subject: "hi"
`)
		loaded, _ := spec.LoadFS(fs, ".")
		_, diags := spec.Compile(loaded)
		var au010 int
		for _, d := range diags {
			if d.Code == "AU010" {
				au010++
			}
		}
		if au010 < 7 {
			t.Fatalf("expected >=7 AU010 diagnostics, got %d: %v", au010, diags)
		}
	})

	t.Run("a dossier step names who gets the dossiers", func(t *testing.T) {
		many := make([]string, 101)
		for i := range many {
			many[i] = fmt.Sprintf("u%d", i)
		}
		for name, tc := range map[string]struct {
			recipients string
			valid      bool
		}{
			"two users":       {`["alice", "bob"]`, true},
			"none":            {``, false},
			"an empty list":   {`[]`, false},
			"a blank name":    {`["alice", " "]`, false},
			"too many":        {`["` + strings.Join(many, `", "`) + `"]`, false},
			"an object field": {`["{{object.owner}}"]`, false},
		} {
			line := ""
			if tc.recipients != "" {
				line = "\n          recipients: " + tc.recipients
			}
			loaded, _ := spec.LoadFS(baseFiles(`automationTypes:
  - apiName: incidentPack
    trigger:
      event:
        objectType: WorkOrder
        on: CREATE
    effects:
      - id: pack
        kind: generateDossier
        generateDossier:
          reportId: rpt_1`+line+"\n"), ".")
			_, diags := spec.Compile(loaded)
			var found []string
			for _, d := range diags {
				if d.Code == "AU010" {
					found = append(found, d.Message)
				}
			}
			if tc.valid != (len(found) == 0) || (!tc.valid && !strings.Contains(strings.Join(found, " "), "recipients")) {
				t.Errorf("%s: AU010 diagnostics %q, want valid = %v", name, found, tc.valid)
			}
		}
	})
}
