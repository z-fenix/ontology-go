//go:build integration

package oms

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/acme/ontology/internal/auth"
	"github.com/acme/ontology/internal/automate"
	"github.com/acme/ontology/internal/objstore"
	"github.com/acme/ontology/internal/platform/apperr"
	"github.com/acme/ontology/internal/tenant"
)

const employeeYAML = `objectType:
  apiName: Employee
  primaryKey: id
  titleProperty: id
  restrictedView:
    rules:
      - { name: region, expr: "region == actor.department" }
  properties:
    id: { type: string, required: true }
    region: { type: string }
    grade: { type: string }
    salary: { type: integer, sensitivity: CONFIDENTIAL }
`

const raiseYAML = `actionType:
  apiName: noteRaise
  parameters:
    employee: { type: "objectRef<Employee>" }
    grade: { type: string }
    salary: { type: string }
    text: { type: string }
    all: { type: string }
  rules:
    - modifyObject: { object: "{{employee}}", set: { grade: "'A'" } }
---
automationType:
  apiName: raise
  trigger:
    event: { objectType: Employee, on: MODIFY, condition: 'changed("salary")' }
  action:
    type: noteRaise
    parameters:
      employee: "{{pk}}"
      grade: "{{previous.grade}}"
      salary: "{{previous.salary}}"
      text: "{{previous.salary}} to {{object.salary}}"
      all: "{{previous}}"
`

func TestAutomationBacktestShowsOnlyWhatTheCallerMayRead(t *testing.T) {
	ctx, pool, svc, store := setup(t)
	clean := func() { _, _ = pool.Exec(ctx, `DELETE FROM edits.outbox WHERE aggregate = 'Employee'`) }
	clean()
	t.Cleanup(clean)
	action, automation, _ := strings.Cut(raiseYAML, "---\n")
	if _, err := svc.Publish(ctx, PublishInput{Ontology: "mro", Actor: "alice", Files: []SourceFile{
		{Path: "ontology.yaml", Content: ontologyYAML}, {Path: "employee.yaml", Content: employeeYAML},
		{Path: "action.yaml", Content: action}, {Path: "automation.yaml", Content: automation},
	}}); err != nil {
		t.Fatalf("%v %v", err, apperr.As(err).Details)
	}
	ont, err := store.GetActiveCompiled(ctx, "mro")
	if err != nil {
		t.Fatal(err)
	}
	ctx = tenant.WithOrg(ctx, tenant.DefaultOrgID)
	serveObjects(t, pool, ont, deniedObjects{})
	oms := NewHandler(svc, store, auth.HeaderAuthenticator{}, []string{"onto-owners"}).Routes()

	// E-2 came from another region, where the caller could not see it.
	was := map[string]map[string]any{
		"E-1": {"id": "E-1", "region": "north", "grade": "B", "salary": 7101},
		"E-2": {"id": "E-2", "region": "south", "grade": "C", "salary": 7102},
	}
	if err := tenant.WithTx(ctx, pool, func(tx pgx.Tx) error {
		for _, pk := range []string{"E-1", "E-2"} {
			now := map[string]any{"region": "north", "grade": "A", "salary": int64(7200)}
			if _, err := objstore.New(pool).ApplyEdits(ctx, tx, ont, []objstore.Edit{{Op: objstore.OpCreate, Ref: objstore.ObjectRef{Type: "Employee", PK: pk}, Changes: now}}); err != nil {
				return err
			}
			if err := objstore.EmitObjectEdited(ctx, tx, "Employee", pk, objstore.ObjectEditedPayload{Ontology: "mro", Source: objstore.OutboxSourceAction,
				Op: objstore.OpModify, OntologyVersion: ont.Version, Before: was[pk], After: now, ChangedFields: []string{"grade", "salary"}}); err != nil {
				return err
			}
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}

	backtest := func(groups string) (map[string]automate.BacktestSampleHit, string) {
		t.Helper()
		req := httptest.NewRequest(http.MethodPost, "/api/v1/ontologies/mro/automations/raise/backtest", nil)
		for name, v := range map[string]string{"X-Actor": "ann", "X-Actor-Groups": groups, "X-Actor-Department": "north"} {
			req.Header.Set(name, v)
		}
		rec := httptest.NewRecorder()
		oms.ServeHTTP(rec, req)
		var res automate.BacktestResult
		if err := json.Unmarshal(rec.Body.Bytes(), &res); err != nil || rec.Code != http.StatusOK || res.MatchedCount != 2 || len(res.SampleHits) != 2 {
			t.Fatalf("backtest: %d %s", rec.Code, rec.Body)
		}
		hits := map[string]automate.BacktestSampleHit{}
		for _, hit := range res.SampleHits {
			hits[hit.PK] = hit
		}
		return hits, rec.Body.String()
	}

	hits, body := backtest("onto-owners")
	if strings.Contains(body, "710") || strings.Contains(body, "7200") {
		t.Errorf("an owner without the clearance gets a salary: %s", body)
	}
	if hit := hits["E-1"]; !slices.Equal(hit.RedactedParams, []string{"all", "salary", "text"}) || hit.RenderedParams["grade"] != "B" || !slices.Equal(hit.ChangedFields, []string{"grade"}) {
		t.Errorf("without the clearance: %+v", hit)
	}

	hits, _ = backtest("onto-owners,finance")
	if hit := hits["E-1"]; len(hit.RedactedParams) != 0 || hit.RenderedParams["text"] != "7101 to 7200" || !slices.Equal(hit.ChangedFields, []string{"grade", "salary"}) {
		t.Errorf("with the clearance: %+v", hit)
	}
	if hit := hits["E-2"]; !slices.Equal(hit.RedactedParams, []string{"all", "grade", "salary", "text"}) {
		t.Errorf("a state that the Restricted View hid from the caller: %+v", hit)
	}
}
