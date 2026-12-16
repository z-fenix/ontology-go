package spec

import "testing"

const automationOK = `automationType:
  apiName: notifyGrounded
  trigger:
    event: { objectType: Aircraft, on: MODIFY, condition: "object.status == 'GROUNDED'" }
  action:
    type: groundAircraft
    parameters: { reason: "grounded via automation" }
`

const scheduleOK = `automationType:
  apiName: nightlySweep
  trigger:
    schedule: { cron: "0 2 * * *", timezone: "UTC" }
  action:
    type: groundAircraft
    parameters: { aircraft: "{{nowPlaceholder}}", reason: "nightly" }
`

func withAction(extra map[string]string) map[string]string {
	m := map[string]string{
		"a.yaml": `objectType:
  apiName: Aircraft
  primaryKey: tailNumber
  titleProperty: tailNumber
  properties:
    tailNumber: { type: string, required: true }
    status:     { type: string }
  datasource: { connector: mro_db, table: public.aircraft }
`,
		"gr.yaml": `actionType:
  apiName: groundAircraft
  parameters:
    aircraft: { type: objectRef<Aircraft>, required: false }
    reason:   { type: string, required: true }
  rules:
    - modifyObject: { object: "{{aircraft}}", set: { status: "GROUNDED" } }
`,
	}
	for k, v := range extra {
		m[k] = v
	}
	return m
}

func TestAutomationCompileOK(t *testing.T) {
	srcYAML := replace(automationOK, "on: MODIFY,", "on: MODIFY, sources: [DATASOURCE], includeInitialSync: true,")
	ont, diags := compileMap(t, withOntology(withAction(map[string]string{"auto.yaml": srcYAML})))
	if len(diags) != 0 {
		t.Fatalf("unexpected diagnostics: %v", diags.Codes())
	}
	at := ont.Automations["notifyGrounded"]
	if at == nil || !at.Enabled || at.Trigger.Event == nil || at.Trigger.Event.ObjectType != "Aircraft" ||
		len(at.Trigger.Event.Sources) != 1 || at.Trigger.Event.Sources[0] != "DATASOURCE" || !at.Trigger.Event.IncludeInitialSync ||
		at.Action.Type != "groundAircraft" || at.Action.Parameters["reason"] != "grounded via automation" {
		t.Fatalf("automation = %+v", at)
	}
}

func TestAutomationSchedule(t *testing.T) {
	ont, diags := compileMap(t, withOntology(withAction(map[string]string{"auto.yaml": scheduleOK})))
	if len(diags) != 0 {
		t.Fatalf("unexpected diagnostics: %v", diags.Codes())
	}
	at := ont.Automations["nightlySweep"]
	if at == nil || at.Trigger.Schedule == nil || at.Trigger.Schedule.Cron != "0 2 * * *" || at.Trigger.Schedule.Timezone != "UTC" {
		t.Fatalf("automation = %+v", at)
	}
}

func TestAutomationDisabled(t *testing.T) {
	ont, diags := compileMap(t, withOntology(withAction(map[string]string{
		"auto.yaml": replace(automationOK, "apiName: notifyGrounded", "apiName: notifyGrounded\n  enabled: false"),
	})))
	if len(diags) != 0 {
		t.Fatalf("unexpected diagnostics: %v", diags.Codes())
	}
	if ont.Automations["notifyGrounded"].Enabled {
		t.Error("enabled: false must be honoured")
	}
}

func TestAutomationDiagnostics(t *testing.T) {
	cases := []struct {
		name  string
		files map[string]string
		code  string
	}{
		{"AU001 neither event nor schedule", withAction(map[string]string{
			"auto.yaml": "automationType:\n  apiName: x\n  trigger: {}\n  action: { type: groundAircraft }\n",
		}), "AU001"},
		{"AU001 both event and schedule", withAction(map[string]string{
			"auto.yaml": "automationType:\n  apiName: x\n  trigger: { event: { objectType: Aircraft, on: MODIFY }, schedule: { cron: \"0 2 * * *\" } }\n  action: { type: groundAircraft }\n",
		}), "AU001"},
		{"AU002 unknown object type", withAction(map[string]string{
			"auto.yaml": replace(automationOK, "objectType: Aircraft", "objectType: Nope"),
		}), "AU002"},
		{"AU002 bad on", withAction(map[string]string{
			"auto.yaml": replace(automationOK, "on: MODIFY", "on: UPDATE"),
		}), "AU002"},
		{"AU002 bad source", withAction(map[string]string{
			"auto.yaml": replace(automationOK, "on: MODIFY", "on: MODIFY, sources: [KAFKA]"),
		}), "AU002"},
		{"AU002 empty sources", withAction(map[string]string{
			"auto.yaml": replace(automationOK, "on: MODIFY", "on: MODIFY, sources: []"),
		}), "AU002"},
		{"AU003 bad cron", withAction(map[string]string{
			"auto.yaml": replace(scheduleOK, `cron: "0 2 * * *"`, `cron: "not a cron"`),
		}), "AU003"},
		{"AU003 bad timezone", withAction(map[string]string{
			"auto.yaml": replace(scheduleOK, `timezone: "UTC"`, `timezone: "Nowhere/Fake"`),
		}), "AU003"},
		{"AU004 unknown action", withAction(map[string]string{
			"auto.yaml": replace(automationOK, "type: groundAircraft", "type: nopeAction"),
		}), "AU004"},
		{"AU005 unbalanced parameter template", withAction(map[string]string{
			"auto.yaml": replace(automationOK, `reason: "grounded via automation"`, `reason: "{{oops"`),
		}), "AU005"},
		{"G002 duplicate automation", withAction(map[string]string{
			"a1.yaml": automationOK, "a2.yaml": automationOK,
		}), "G002"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			_, diags := compileMap(t, withOntology(tc.files))
			if !hasCode(diags, tc.code) {
				t.Errorf("expected %s, got %v", tc.code, diags.Codes())
			}
		})
	}
}
