//go:build integration

package oms

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/acme/ontology/internal/auth"
	"github.com/acme/ontology/internal/authz"
	"github.com/acme/ontology/internal/objstore"
	"github.com/acme/ontology/internal/platform/apperr"
	"github.com/acme/ontology/internal/query"
	"github.com/acme/ontology/internal/spec"
	"github.com/acme/ontology/internal/tenant"
)

const facilitiesYAML = `interfaceTypes:
  - apiName: Facility
    properties:
      status: { type: string, required: true }
      capacity: { type: integer }
`

func facilityTypeYAML(apiName, extra string) SourceFile {
	fga := strings.ToLower(apiName)
	return SourceFile{Path: fga + ".yaml", Content: `objectType:
  apiName: ` + apiName + `
  primaryKey: id
  titleProperty: id
  implements: [Facility]
  properties:
    id: { type: string, required: true }
    status: { type: string, required: true }
    capacity: { type: integer }
` + extra}
}

const facilityAuthz = `  authz: { fgaType: %s, tuples: [] }
`

const facilityAutomationsYAML = `automationTypes:
  - apiName: facilityDown
    trigger:
      event: { interfaceType: Facility, on: MODIFY, condition: 'object.status == "DOWN"' }
    action: &notify
      type: notifyFacility
      parameters:
        what: "{{objectType}} {{pk}} is {{object.status}}"
        margin: "{{object.margin}}"
        text: "margin {{object.margin}}, capacity {{object.capacity}}"
        capacity: "{{object.capacity}}"
  - apiName: facilitiesDownCounted
    trigger:
      objectSet: { interfaceType: Facility, mode: THRESHOLD, condition: 'object.status == "DOWN"', thresholdOp: gte, thresholdValue: 2 }
    action: *notify
  - apiName: facilitiesDownScanned
    trigger:
      objectSet: { interfaceType: Facility, mode: THRESHOLD, condition: 'object.status.matches("^DOWN$")', thresholdOp: gte, thresholdValue: 2 }
    action: *notify
  - apiName: carrierDown
    trigger:
      event: { objectType: CarrierSite, on: MODIFY }
    action: *notify
  - apiName: nightly
    trigger: { schedule: { cron: "0 2 * * *" } }
    action: { type: notifyFacility, parameters: { what: "{{now}}" } }
`

// facilitiesFixture is an ontology whose automations watch the interface Facility, and the two services that a dry run
// needs: the one that serves it, and the one that knows what the caller may view.
type facilitiesFixture struct {
	ctx    context.Context
	pool   *pgxpool.Pool
	ont    *spec.CompiledOntology
	oms    http.Handler
	denied deniedObjects
}

// deniedObjects are the objects that a person may not view, as "user:ann|warehouse:W-1".
type deniedObjects map[string]bool

func (d deniedObjects) Check(_ context.Context, user, _, object string) (bool, error) {
	return !d[user+"|"+object], nil
}

type servedOntology struct{ *spec.CompiledOntology }

func (o servedOntology) Active(context.Context) (*spec.CompiledOntology, error) {
	return o.CompiledOntology, nil
}

func (o servedOntology) Get(context.Context, int64) (*spec.CompiledOntology, error) {
	return o.CompiledOntology, nil
}

// serveObjects starts a query-service for ont, in which everybody may view all objects but the denied ones, and members
// of finance have the clearance CONFIDENTIAL. The OMS under test asks it.
func serveObjects(t *testing.T, pool *pgxpool.Pool, ont *spec.CompiledOntology, denied deniedObjects) {
	t.Helper()
	clearances, err := authz.ParseClearances("finance=CONFIDENTIAL")
	if err != nil {
		t.Fatal(err)
	}
	srv := httptest.NewServer((&query.Handler{Ontology: ont.APIName, Auth: auth.HeaderAuthenticator{}, Service: &query.Service{
		Ontologies: servedOntology{ont}, Store: objstore.New(pool), Authz: denied, Clearances: clearances}}).Routes())
	t.Cleanup(srv.Close)
	t.Setenv("ONTO_QUERY_URL", srv.URL)
}

func newFacilities(t *testing.T, withVirtualTable bool) *facilitiesFixture {
	t.Helper()
	ctx, pool, svc, store := setup(t)
	clean := func() { _, _ = pool.Exec(ctx, `DELETE FROM automate.run_history WHERE ontology='mro'`) }
	clean()
	t.Cleanup(clean)
	margin := "    margin: { type: integer, sensitivity: CONFIDENTIAL }\n"
	carrier := facilityTypeYAML("CarrierSite", margin)
	if withVirtualTable {
		carrier.Content += "  datasource: { connector: mro_db, mode: VIRTUAL, table: public.carrier_site }\n"
	}
	files := []SourceFile{
		{Path: "ontology.yaml", Content: ontologyYAML},
		{Path: "facility.yaml", Content: facilitiesYAML},
		facilityTypeYAML("Plant", margin+fmt.Sprintf(facilityAuthz, "plant")),
		facilityTypeYAML("Warehouse", margin+fmt.Sprintf(facilityAuthz, "warehouse")),
		carrier,
		{Path: "notify.yaml", Content: `actionType:
  apiName: notifyFacility
  parameters:
    facility: { type: "objectRef<@Facility>" }
    what: { type: string }
    margin: { type: integer }
    text: { type: string }
    capacity: { type: integer }
  rules:
    - modifyObject: { object: "{{facility}}", set: { status: "'NOTIFIED'" } }
`},
		{Path: "automations.yaml", Content: facilityAutomationsYAML},
	}
	if _, err := svc.Publish(ctx, PublishInput{Ontology: "mro", Actor: "alice", Files: files}); err != nil {
		t.Fatalf("%v %v", err, apperr.As(err).Details)
	}
	ont, err := store.GetActiveCompiled(ctx, "mro")
	if err != nil {
		t.Fatal(err)
	}
	f := &facilitiesFixture{ctx: tenant.WithOrg(ctx, tenant.DefaultOrgID), pool: pool, ont: ont, denied: deniedObjects{}}
	serveObjects(t, pool, ont, f.denied)
	f.oms = NewHandler(svc, store, auth.HeaderAuthenticator{}, []string{"onto-owners"}).Routes()
	return f
}

// add stores n objects of typ, named <prefix>-001 and so on, of which the first down are DOWN.
func (f *facilitiesFixture) add(t *testing.T, typ, prefix string, n, down int) {
	t.Helper()
	edits := make([]objstore.Edit, 0, n)
	for i := 1; i <= n; i++ {
		status := "OPEN"
		if i <= down {
			status = "DOWN"
		}
		edits = append(edits, objstore.Edit{Op: objstore.OpCreate, Ref: objstore.ObjectRef{Type: typ, PK: fmt.Sprintf("%s-%03d", prefix, i)},
			Changes: map[string]any{"status": status, "capacity": int64(1_000_000 + i), "margin": int64(7770 + i)}})
	}
	if err := tenant.WithTx(f.ctx, f.pool, func(tx pgx.Tx) error {
		_, err := objstore.New(f.pool).ApplyEdits(f.ctx, tx, f.ont, edits)
		return err
	}); err != nil {
		t.Fatal(err)
	}
}

type dryRunAnswer struct {
	EvaluatedCount int                 `json:"evaluatedCount"`
	MatchedCount   int                 `json:"matchedCount"`
	HiddenCount    int                 `json:"hiddenCount"`
	UnlistedCount  int                 `json:"unlistedCount"`
	Partial        bool                `json:"partial"`
	WouldTrigger   bool                `json:"wouldTrigger"`
	Mode           string              `json:"evaluationMode"`
	Matches        []dryRunMatchAnswer `json:"matches"`
	ObjectTypes    []struct {
		ObjectType     string `json:"objectType"`
		EvaluatedCount int    `json:"evaluatedCount"`
		MatchedCount   int    `json:"matchedCount"`
		HiddenCount    int    `json:"hiddenCount"`
		Partial        bool   `json:"partial"`
	} `json:"objectTypes"`
	Excluded []map[string]string `json:"excludedObjectTypes"`
}

type dryRunMatchAnswer struct {
	ObjectType     string         `json:"objectType"`
	PK             string         `json:"pk"`
	RenderedParams map[string]any `json:"renderedParams"`
	RedactedParams []string       `json:"redactedParams"`
}

func (a dryRunAnswer) types() string {
	var out []string
	for _, c := range a.ObjectTypes {
		out = append(out, fmt.Sprintf("%s %d/%d hidden=%d partial=%v", c.ObjectType, c.MatchedCount, c.EvaluatedCount, c.HiddenCount, c.Partial))
	}
	return strings.Join(out, ", ")
}

func (a dryRunAnswer) listed() (pks []string, byType map[string]int) {
	byType = map[string]int{}
	for _, m := range a.Matches {
		pks = append(pks, m.PK)
		byType[m.ObjectType]++
	}
	return pks, byType
}

func (f *facilitiesFixture) request(method, path string, groups string) *httptest.ResponseRecorder {
	req := httptest.NewRequest(method, "/api/v1/ontologies/mro/automations/"+path, nil)
	req.Header.Set("X-Actor", "ann")
	req.Header.Set("X-Actor-Groups", groups)
	rec := httptest.NewRecorder()
	f.oms.ServeHTTP(rec, req)
	return rec
}

func (f *facilitiesFixture) dryRun(t *testing.T, automation, groups string) (dryRunAnswer, string) {
	t.Helper()
	rec := f.request(http.MethodPost, automation+"/dry-run", groups)
	var out dryRunAnswer
	if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil || rec.Code != http.StatusOK {
		t.Fatalf("dry run of %s = %d %s", automation, rec.Code, rec.Body)
	}
	return out, rec.Body.String()
}

// Administering an ontology is no permission to view its objects: a dry run counts all of them, but names only those
// that the caller may view, without the values of the properties that they may not read.
func TestAutomationDryRunsShowOnlyWhatTheCallerMayView(t *testing.T) {
	f := newFacilities(t, false)
	f.add(t, "Plant", "P", 8, 3)
	f.add(t, "Warehouse", "W", 7, 2)
	f.denied["user:ann|warehouse:W-002"] = true

	for _, automation := range []string{"facilityDown", "facilitiesDownCounted", "facilitiesDownScanned"} {
		t.Run(automation, func(t *testing.T) {
			res, raw := f.dryRun(t, automation, "onto-owners")
			pks, _ := res.listed()
			if strings.Contains(raw, "W-002") || !slices.Equal(pks, []string{"P-001", "P-002", "P-003", "W-001"}) {
				t.Errorf("listed %v, want the 4 objects that ann may view: %s", pks, raw)
			}
			if res.EvaluatedCount != 15 || res.MatchedCount != 5 || res.HiddenCount != 1 || res.UnlistedCount != 0 || !res.WouldTrigger {
				t.Errorf("counts = %+v, want 5 of 15 with 1 hidden, whoever asks", res)
			}
			want := "CarrierSite 0/0 hidden=0 partial=false, Plant 3/8 hidden=0 partial=false, Warehouse 2/7 hidden=1 partial=false"
			if res.types() != want {
				t.Errorf("types = %s, want %s", res.types(), want)
			}
			if strings.Contains(raw, "777") {
				t.Errorf("the answer has a margin, which is CONFIDENTIAL: %s", raw)
			}
			for _, m := range res.Matches {
				p := m.RenderedParams
				if v, has := p["margin"]; !has || v != nil || p["text"] != nil || !slices.Equal(m.RedactedParams, []string{"margin", "text"}) {
					t.Errorf("%s: parameters %v, redacted %v, want margin and text left out", m.PK, p, m.RedactedParams)
				}
				if p["what"] != m.ObjectType+" "+m.PK+" is DOWN" || p["capacity"] == nil || p["facility"].(map[string]any)["pk"] != m.PK {
					t.Errorf("%s: parameters %v, want the others as the automation would send them", m.PK, p)
				}
			}

			res, raw = f.dryRun(t, automation, "onto-owners,finance")
			if m := res.Matches[0]; m.RenderedParams["margin"] != 7771.0 || m.RenderedParams["text"] != "margin 7771, capacity 1000001" || len(m.RedactedParams) != 0 {
				t.Errorf("with the clearance: %s", raw)
			}
		})
	}

	if rec := f.request(http.MethodPost, "facilityDown/dry-run", "finance"); rec.Code != http.StatusForbidden {
		t.Errorf("dry run by a caller who is no owner = %d", rec.Code)
	}
}

// Without the service that knows the permissions there are no details, and no answer that looks complete.
func TestAutomationDryRunsNeedTheObjectPermissions(t *testing.T) {
	f := newFacilities(t, false)
	f.add(t, "Plant", "P", 2, 0)
	t.Setenv("ONTO_QUERY_URL", "http://127.0.0.1:1")
	if res, raw := f.dryRun(t, "facilityDown", "onto-owners"); res.MatchedCount != 0 || res.EvaluatedCount != 2 {
		t.Errorf("without a match there is nothing to check: %s", raw)
	}
	f.add(t, "Warehouse", "W", 1, 1)
	rec := f.request(http.MethodPost, "facilityDown/dry-run", "onto-owners")
	if rec.Code != http.StatusServiceUnavailable || strings.Contains(rec.Body.String(), "W-001") || !strings.Contains(rec.Body.String(), "OBJECT_ACCESS_UNAVAILABLE") {
		t.Errorf("dry run without the query service = %d %s", rec.Code, rec.Body)
	}
}

// Every object type with a match gets a place among the 25 details, and the counts tell what is missing.
func TestAutomationDryRunsListEveryObjectType(t *testing.T) {
	f := newFacilities(t, false)
	f.add(t, "CarrierSite", "C", 60, 60)
	f.add(t, "Plant", "P", 30, 30)
	f.add(t, "Warehouse", "W", 3, 2)
	f.denied["user:ann|plant:P-001"] = true
	for automation, want := range map[string]struct {
		types             string
		evaluated, listed int
	}{
		"facilitiesDownCounted": {"CarrierSite 60/60 hidden=0 partial=false, Plant 30/30 hidden=1 partial=false, Warehouse 2/3 hidden=0 partial=false", 93, 25},
		"facilitiesDownScanned": {"CarrierSite 33/33 hidden=0 partial=true, Plant 30/30 hidden=1 partial=false, Warehouse 2/3 hidden=0 partial=false", 66, 25},
	} {
		res, raw := f.dryRun(t, automation, "onto-owners")
		pks, byType := res.listed()
		if len(pks) != want.listed || byType["CarrierSite"] < 1 || byType["Plant"] < 1 || byType["Warehouse"] != 2 {
			t.Errorf("%s lists %v", automation, byType)
		}
		if res.types() != want.types || res.EvaluatedCount != want.evaluated || res.Partial != strings.Contains(want.types, "partial=true") {
			t.Errorf("%s: %s, want %s: %s", automation, res.types(), want.types, raw)
		}
		if res.HiddenCount != 1 || res.UnlistedCount != res.MatchedCount-1-len(pks) {
			t.Errorf("%s: %d matched, %d hidden, %d unlisted, %d listed", automation, res.MatchedCount, res.HiddenCount, res.UnlistedCount, len(pks))
		}
	}
}

// The objects of a virtual table stay in their source, so they cannot trigger anything. The other object types can.
func TestAutomationDryRunsLeaveVirtualTablesOut(t *testing.T) {
	f := newFacilities(t, true)
	f.add(t, "Plant", "P", 8, 3)
	f.add(t, "Warehouse", "W", 7, 2)
	for _, automation := range []string{"facilityDown", "facilitiesDownCounted", "facilitiesDownScanned"} {
		res, raw := f.dryRun(t, automation, "onto-owners")
		if res.EvaluatedCount != 15 || res.MatchedCount != 5 || len(res.Matches) != 5 || !res.WouldTrigger {
			t.Errorf("%s = %s, want 5 of the 15 stored objects", automation, raw)
		}
		if len(res.ObjectTypes) != 2 || len(res.Excluded) != 1 || res.Excluded[0]["objectType"] != "CarrierSite" || res.Excluded[0]["reason"] != "VIRTUAL_TABLE" {
			t.Errorf("%s: types %s, excluded %v", automation, res.types(), res.Excluded)
		}
	}
	res, raw := f.dryRun(t, "carrierDown", "onto-owners")
	if res.WouldTrigger || res.EvaluatedCount != 0 || len(res.Excluded) != 1 {
		t.Errorf("a trigger that names a virtual table = %s", raw)
	}

	rec := f.request(http.MethodGet, "runs", "staff")
	var list struct {
		Automations []struct {
			APIName       string              `json:"apiName"`
			Trigger       map[string]any      `json:"trigger"`
			Participating []string            `json:"participatingObjectTypes"`
			Excluded      []map[string]string `json:"excludedObjectTypes"`
		} `json:"automations"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &list); err != nil || rec.Code != http.StatusOK || len(list.Automations) != 5 {
		t.Fatalf("list = %d %s", rec.Code, rec.Body)
	}
	for _, a := range list.Automations {
		want, excluded := []string{"Plant", "Warehouse"}, 1
		switch a.APIName {
		case "nightly":
			want, excluded = nil, 0
		case "carrierDown":
			want = nil
		}
		if len(a.Trigger) != 1 || !slices.Equal(a.Participating, want) || len(a.Excluded) != excluded {
			t.Errorf("%s: trigger %v, participating %v, excluded %v", a.APIName, a.Trigger, a.Participating, a.Excluded)
		}
	}
}
