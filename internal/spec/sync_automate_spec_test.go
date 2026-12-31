package spec

import (
	"strings"
	"testing"
)

func TestDatasourceLogicalReplicationValidation(t *testing.T) {
	validOntology := `ontology:
  apiName: fleet
  connectors:
    pg_main:
      kind: postgres
`
	validObject := `objectType:
  apiName: Vehicle
  primaryKey: id
  titleProperty: name
  properties:
    id: { type: string, required: true }
    name: { type: string }
  datasource:
    connector: pg_main
    table: public.vehicles
    syncMode: logical_replication
    replicationSlot: onto_slot_fleet_vehicles
    publication: onto_pub_fleet_vehicles
`
	ont, diags := compileMap(t, map[string]string{
		"ontology.yaml": validOntology,
		"vehicle.yaml":  validObject,
	})
	if diags.HasErrors(false) {
		t.Fatalf("unexpected compile errors: %v", diags)
	}
	ds := ont.ObjectTypes["Vehicle"].Datasource
	if ds.SyncMode != DatasourceSyncModeLogicalReplication || ds.ReplicationSlot != "onto_slot_fleet_vehicles" || ds.Publication != "onto_pub_fleet_vehicles" {
		t.Fatalf("unexpected datasource sync config: %+v", ds)
	}

	cases := []struct {
		name      string
		ontYAML   string
		objYAML   string
		wantCode  string
		wantMatch string
	}{
		{
			name:      "invalid syncMode value",
			ontYAML:   validOntology,
			objYAML:   strings.ReplaceAll(validObject, "syncMode: logical_replication", "syncMode: streaming"),
			wantCode:  "OT033",
			wantMatch: "polling, logical_replication, mysql_binlog, or incremental_files",
		},
		{
			name:      "logical_replication on mysql connector",
			ontYAML:   strings.ReplaceAll(validOntology, "kind: postgres", "kind: mysql"),
			objYAML:   validObject,
			wantCode:  "OT033",
			wantMatch: "only supports postgres",
		},
		{
			name:      "incremental_files on postgres connector",
			ontYAML:   validOntology,
			objYAML:   strings.ReplaceAll(validObject, "syncMode: logical_replication", "syncMode: incremental_files"),
			wantCode:  "OT033",
			wantMatch: "only supports s3_parquet and sftp",
		},
		{
			name:      "logical_replication on virtual datasource",
			ontYAML:   validOntology,
			objYAML:   strings.ReplaceAll(validObject, "syncMode: logical_replication", "mode: VIRTUAL\n    syncMode: logical_replication"),
			wantCode:  "OT033",
			wantMatch: "VIRTUAL",
		},
		{
			name:      "logical_replication with transformSql",
			ontYAML:   validOntology,
			objYAML:   strings.ReplaceAll(validObject, "syncMode: logical_replication", "syncMode: logical_replication\n    transformSql: SELECT id, name FROM public.vehicles"),
			wantCode:  "OT033",
			wantMatch: "transformSql",
		},
		{
			name:      "invalid replicationSlot identifier",
			ontYAML:   validOntology,
			objYAML:   strings.ReplaceAll(validObject, "replicationSlot: onto_slot_fleet_vehicles", "replicationSlot: Bad-Slot!"),
			wantCode:  "OT033",
			wantMatch: "replicationSlot",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			_, ds := compileMap(t, map[string]string{
				"ontology.yaml": tc.ontYAML,
				"vehicle.yaml":  tc.objYAML,
			})
			if !ds.HasErrors(false) {
				t.Fatalf("expected compile error %s, got none", tc.wantCode)
			}
			found := false
			for _, d := range ds {
				if d.Code == tc.wantCode && strings.Contains(d.Message, tc.wantMatch) {
					found = true
					break
				}
			}
			if !found {
				t.Fatalf("expected diagnostic %s containing %q; got %v", tc.wantCode, tc.wantMatch, ds)
			}
		})
	}
}

func TestAutomationRetryPolicyValidation(t *testing.T) {
	baseAuto := `automationType:
  apiName: autoGround
  trigger:
    event:
      objectType: Aircraft
      on: MODIFY
  action:
    type: groundAircraft
    parameters:
      aircraft: "{{pk}}"
      reason: "auto"
  retryPolicy:
    maxAttempts: 4
    initialBackoffSeconds: 10
    maxBackoffSeconds: 120
    backoffMultiplier: 2.5
`
	ont, diags := compileMap(t, withOntology(withAction(map[string]string{"auto.yaml": baseAuto})))
	if diags.HasErrors(false) {
		t.Fatalf("unexpected errors: %v", diags)
	}
	pol := ont.Automations["autoGround"].RetryPolicy
	if pol == nil || pol.MaxAttempts != 4 || pol.InitialBackoffSeconds != 10 || pol.MaxBackoffSeconds != 120 || pol.BackoffMultiplier != 2.5 {
		t.Fatalf("unexpected retryPolicy: %+v", pol)
	}

	var nilPol *AutomationRetryPolicy
	if eff := nilPol.Effective(); eff.MaxAttempts != 1 {
		t.Fatalf("nil policy should disable retries (maxAttempts=1), got %+v", eff)
	}

	invalidCases := []struct {
		name      string
		old, repl string
	}{
		{"maxAttempts too high", "maxAttempts: 4", "maxAttempts: 11"},
		{"maxAttempts negative", "maxAttempts: 4", "maxAttempts: -1"},
		{"maxBackoff below initial", "maxBackoffSeconds: 120", "maxBackoffSeconds: 5"},
		{"multiplier below 1", "backoffMultiplier: 2.5", "backoffMultiplier: 0.5"},
	}
	for _, tc := range invalidCases {
		t.Run(tc.name, func(t *testing.T) {
			raw := strings.ReplaceAll(baseAuto, tc.old, tc.repl)
			_, ds := compileMap(t, withOntology(withAction(map[string]string{"auto.yaml": raw})))
			if !ds.HasErrors(false) {
				t.Fatalf("expected AU009 error for %s, got none", tc.name)
			}
			hasAU009 := false
			for _, d := range ds {
				if d.Code == "AU009" {
					hasAU009 = true
					break
				}
			}
			if !hasAU009 {
				t.Fatalf("expected AU009 diagnostic, got %v", ds)
			}
		})
	}
}
