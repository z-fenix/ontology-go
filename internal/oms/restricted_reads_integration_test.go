//go:build integration

package oms

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/acme/ontology/internal/auth"
	"github.com/acme/ontology/internal/authz"
	"github.com/acme/ontology/internal/automate"
	"github.com/acme/ontology/internal/pipeline"
)

// Pages that everyone may open show rejected rows and object keys to owners only.
func TestOperationPagesHideRowDataFromOthers(t *testing.T) {
	ctx, pool, svc, store := setup(t)
	sink := SourceFile{Path: "sinks.yaml", Content: `writebackSinks:
  - { apiName: erpSync, enabled: true, objectType: WorkOrder, connector: mro_db, targetTable: public.wo_out, operations: [MODIFY] }
`}
	if _, err := svc.Publish(ctx, PublishInput{Ontology: "mro", Files: files(woYAML(""), sink), Actor: "alice"}); err != nil {
		t.Fatal(err)
	}
	clean := func() {
		_, _ = pool.Exec(ctx, `DELETE FROM edits.writeback_sink_cursor WHERE sink_name='erpSync'`)
		_, _ = pool.Exec(ctx, `DELETE FROM automate.run_history WHERE ontology='mro'`)
		for _, table := range []string{"automate.run", "indexer.sync_state", "indexer.search_state", "oms.sync_run", "ops.health_check_result", "ops.health_alert", "pipeline.definition"} {
			_, _ = pool.Exec(ctx, `DELETE FROM `+table+` WHERE ontology='mro'`)
		}
	}
	clean()
	t.Cleanup(clean)
	if _, err := pool.Exec(ctx, `INSERT INTO edits.writeback_sink_cursor (org_id, ontology, sink_name, last_error) VALUES ('default','mro','erpSync','Key (id)=(WO-7) is refused')`); err != nil {
		t.Fatal(err)
	}
	if err := automate.RecordRunHistory(ctx, pool, automate.RunHistoryEntry{Ontology: "mro", AutomationName: "a", TriggerKind: "EVENT",
		Status: "FAILED", PK: "WO-7", ErrorMessage: "WO-7 is refused", Summary: "one object"}); err != nil {
		t.Fatal(err)
	}

	for _, stmt := range []string{
		`INSERT INTO automate.run (ontology, automation, trigger, status, error) VALUES ('mro','a','event:WorkOrder:WO-7:MODIFY','FAILED','WO-7 is refused')`,
		`INSERT INTO indexer.sync_state (ontology, source, cursor_pk, last_error) VALUES ('mro','WorkOrder','WO-7','Key (id)=(WO-7) exists')`,
		`INSERT INTO indexer.search_state (ontology, object_type, cursor_pk, last_error) VALUES ('mro','WorkOrder','WO-7','mapping of WO-7')`,
		`INSERT INTO oms.sync_run (id, ontology, object_type, status, error_message) VALUES ('r1','mro','WorkOrder','FAILED','Key (id)=(WO-7) exists')`,
		`INSERT INTO ops.health_check_result (ontology, object_type, check_name, check_kind, status, message, details) VALUES
			('mro','WorkOrder','links','REFERENTIAL_INTEGRITY','WARNING','1 orphan record(s)','{"orphanCount":1,"samplePKs":["WO-7"]}'),
			('mro','WorkOrder','unique','UNIQUENESS','ERROR','the check could not be carried out','{"error":"invalid value WO-7"}'),
			('mro','WorkOrder','fresh','FRESHNESS','ERROR','ERROR: invalid value WO-7 (SQLSTATE 22P02)','{}')`,
		`INSERT INTO ops.health_alert (id, ontology, object_type, check_name, check_kind, message, details) VALUES
			('al1','mro','WorkOrder','links','REFERENTIAL_INTEGRITY','1 orphan record(s)','{"orphanCount":1,"samplePKs":["WO-7"]}')`,
		`INSERT INTO pipeline.definition (id, ontology, api_name) VALUES ('p1','mro','p1')`,
		`INSERT INTO pipeline.run (id, pipeline_id, ontology, pipeline_name, status, error_message, quality_report) VALUES
			('pr1','p1','mro','p1','FAILED','WO-7 is refused','{"rules":[{"ruleName":"r","failedRows":1,"sampleReasons":["value WO-7"]}]}')`,
	} {
		if _, err := pool.Exec(ctx, stmt); err != nil {
			t.Fatalf("%v\n%s", err, stmt)
		}
	}

	hd := NewHandler(svc, store, auth.HeaderAuthenticator{}, []string{"onto-owners"})
	hd.SetPipelineExecutor(pipeline.NewExecutor(pool, pipeline.NewPGStore(pool)))
	h := hd.Routes()
	for path, kept := range map[string]string{ // what everybody still sees
		"/writeback/status":  `"failing":true`,
		"/automations/runs":  `"FAILED"`,
		"/ops/status":        `"failed":true`,
		"/pipelines/runs":    `"FAILED"`,
		"/pipelines/p1/runs": `"failedRows":1`,
		"/health":            `"orphanCount":1`,
	} {
		for group, shown := range map[string]bool{"onto-owners": true, "staff": false} {
			req := httptest.NewRequest("GET", "/api/v1/ontologies/mro"+path, nil)
			req.Header.Set("X-Actor", "bob")
			req.Header.Set("X-Actor-Groups", group)
			rec := httptest.NewRecorder()
			h.ServeHTTP(rec, req)
			if rec.Code != http.StatusOK || strings.Contains(rec.Body.String(), "WO-7") != shown {
				t.Errorf("%s as a member of %s: %d, want row data %v: %s", path, group, rec.Code, shown, rec.Body)
			}
			if !strings.Contains(rec.Body.String(), kept) {
				t.Errorf("%s as a member of %s lacks %s: %s", path, group, kept, rec.Body)
			}
		}
	}
}

// Replaying a failed automation run may open an approval request; nothing has changed then.
func TestReplayedAutomationsThatNeedApproval(t *testing.T) {
	ctx, pool, svc, store := setup(t)
	if _, err := svc.Publish(ctx, PublishInput{Ontology: "mro", Files: files(woYAML("")), Actor: "alice"}); err != nil {
		t.Fatal(err)
	}
	clean := func() {
		_, _ = pool.Exec(ctx, `DELETE FROM automate.run_history WHERE ontology='mro'`)
		_, _ = pool.Exec(ctx, `DELETE FROM automate.dead_letter WHERE ontology='mro'`)
	}
	clean()
	t.Cleanup(clean)
	answer := ""
	actions := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { _, _ = w.Write([]byte(answer)) }))
	defer actions.Close()
	t.Setenv("ONTO_ACTION_URL", actions.URL)
	h := NewHandler(svc, store, auth.HeaderAuthenticator{}, []string{"onto-owners"}).Routes()
	for _, tc := range []struct{ answer, status, summary string }{
		{`{"actionRid":"ri.1","status":"COMMITTED"}`, "SUCCEEDED", "DLQ replay succeeded"},
		{`{"status":"PENDING_APPROVAL","approvalId":"apr_1"}`, "PENDING_APPROVAL", "DLQ replay waits for approval apr_1"},
	} {
		clean()
		answer = tc.answer
		dl, err := automate.RecordDeadLetter(ctx, pool, automate.DeadLetterEntry{Ontology: "mro", AutomationName: "a", TriggerKind: "EVENT", ActionType: "close"})
		if err != nil {
			t.Fatal(err)
		}
		req := httptest.NewRequest("POST", "/api/v1/ontologies/mro/automations/dlq/"+dl.ID+"/replay", nil)
		req.Header.Set("X-Actor", "alice")
		req.Header.Set("X-Actor-Groups", "onto-owners")
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)
		runs, err := automate.ListRunHistory(ctx, pool, "mro", "a", 5)
		if err != nil || rec.Code != http.StatusOK || len(runs) != 1 || runs[0].Status != tc.status || runs[0].Summary != tc.summary {
			t.Errorf("replay answered %s: %d %s, history %+v, %v; want %s", tc.answer, rec.Code, rec.Body, runs, err, tc.status)
		}
	}
}

// The resources of a project are as restricted as the project itself.
func TestProjectResourcesFollowTheMarkingsOfTheProject(t *testing.T) {
	ctx, pool, svc, store := setup(t)
	compass := NewCompassStore(pool)
	proj, err := compass.UpsertProject(ctx, CompassProject{Slug: "merger", DisplayName: "Merger", Markings: []string{"MNPI"}, CreatedBy: "alice"}, []string{"MNPI"})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = compass.DeleteProject(ctx, proj.ID) })
	if _, err := compass.MountResource(ctx, ProjectResource{ProjectID: proj.ID, ResourceKind: "ONTOLOGY", Ontology: "mro", ResourceID: "mro", DisplayName: "Target company"}); err != nil {
		t.Fatal(err)
	}
	get := func(path string, p auth.Principal) *httptest.ResponseRecorder {
		h := NewHandler(svc, store, fixedPrincipal(p), nil)
		h.SetCompassStore(compass)
		rec := httptest.NewRecorder()
		h.Routes().ServeHTTP(rec, httptest.NewRequest("GET", path, nil))
		return rec
	}
	cleared := auth.Principal{ID: "carol", Kind: auth.KindUser, Markings: authz.NormalizeMarkings([]string{"MNPI"})}
	for _, path := range []string{"/api/v1/projects/" + proj.ID, "/api/v1/projects/" + proj.ID + "/resources"} {
		if rec := get(path, auth.Principal{ID: "bob", Kind: auth.KindUser}); rec.Code != http.StatusNotFound {
			t.Errorf("%s without the marking: %d, want 404: %s", path, rec.Code, rec.Body)
		}
		if rec := get(path, cleared); rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), "Target company") {
			t.Errorf("%s with the marking: %d %s", path, rec.Code, rec.Body)
		}
		other := cleared
		other.AllowedOntologies = []string{"supply_chain"}
		if rec := get(path, other); rec.Code != http.StatusOK || strings.Contains(rec.Body.String(), "Target company") {
			t.Errorf("%s with a token for another ontology: %d %s", path, rec.Code, rec.Body)
		}
	}
}

type fixedPrincipal auth.Principal

func (p fixedPrincipal) Authenticate(*http.Request) (auth.Principal, error) {
	return auth.Principal(p), nil
}
