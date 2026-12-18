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

	h := NewHandler(svc, store, auth.HeaderAuthenticator{}, []string{"onto-owners"}).Routes()
	for _, path := range []string{"/writeback/status", "/automations/runs"} {
		for group, shown := range map[string]bool{"onto-owners": true, "staff": false} {
			req := httptest.NewRequest("GET", "/api/v1/ontologies/mro"+path, nil)
			req.Header.Set("X-Actor", "bob")
			req.Header.Set("X-Actor-Groups", group)
			rec := httptest.NewRecorder()
			h.ServeHTTP(rec, req)
			if rec.Code != http.StatusOK || strings.Contains(rec.Body.String(), "WO-7") != shown {
				t.Errorf("%s as a member of %s: %d, want row data %v: %s", path, group, rec.Code, shown, rec.Body)
			}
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
