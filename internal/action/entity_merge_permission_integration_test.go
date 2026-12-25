//go:build integration

package action

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"
	"testing/fstest"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/acme/ontology/internal/authz"
	"github.com/acme/ontology/internal/objstore"
	"github.com/acme/ontology/internal/spec"
)

// mergeAccess lets everybody see every object, except for the denied "user|relation|object".
type mergeAccess struct {
	deny map[string]bool
	// siteObjects are of a type whose viewers are those of its site, which is a tuple derived from the object. The
	// synchronization with OpenFGA removes the derived tuples of deleted objects.
	siteObjects map[string]bool
	tuples      map[authz.Tuple]bool
	// during, if set, runs once, in the middle of the permission checks of a request.
	during func()
}

func (a *mergeAccess) Check(ctx context.Context, user, relation, object string) (bool, error) {
	return a.CheckWith(ctx, user, relation, object, nil)
}

func (a *mergeAccess) CheckWith(_ context.Context, user, relation, object string, extra []authz.Tuple) (bool, error) {
	if during := a.during; during != nil {
		a.during = nil
		during()
	}
	if a.deny[user+"|"+relation+"|"+object] {
		return false, nil
	}
	if !a.siteObjects[object] {
		return true, nil
	}
	site := authz.Tuple{User: "site:SHA", Relation: "site", Object: object}
	if a.tuples[site] {
		return true, nil
	}
	for _, t := range extra {
		if t == site {
			return true, nil
		}
	}
	return false, nil
}

type mergeFixture struct {
	t      *testing.T
	ctx    context.Context
	pool   *pgxpool.Pool
	store  *objstore.Store
	ont    *spec.CompiledOntology
	access *mergeAccess
	routes http.Handler
}

const secretCost, secretNote = 4711.25, "classified supplier audit"

// newMergeFixture has the duplicates M-1 (kept) and M-2, each with a cost that only finance may see and a note that
// needs a marking, and orders and suppliers of M-2.
func newMergeFixture(t *testing.T) *mergeFixture {
	t.Helper()
	dsn := os.Getenv("ONTO_TEST_DSN")
	if dsn == "" {
		t.Skip("ONTO_TEST_DSN not set")
	}
	ctx := context.Background()
	pool, err := pgxpool.New(ctx, dsn)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(pool.Close)
	files, ld := spec.LoadFS(fstest.MapFS{
		"ontology.yaml": {Data: []byte(`ontology:
  apiName: merge_test
  displayName: Merge Test
  connectors:
    db: { kind: postgres, dsnRef: "env://TEST" }
`)},
		"objects.yaml": {Data: []byte(`objectTypes:
  - apiName: Material
    primaryKey: id
    titleProperty: name
    entityResolution:
      enabled: true
      matchFields:
        - { property: name, weight: 1.0 }
    authz:
      fgaType: material
      tuples:
        - { relation: site, target: "site:{{site}}" }
    properties:
      id: { type: string, required: true }
      name: { type: string, required: true }
      site: string
      leadDays: integer
      status: string
      unitCost: { type: double, sensitivity: CONFIDENTIAL, visibleToRelation: cost_viewer }
      auditNote: { type: string, markings: ["EXPORT_CONTROL:ITAR"] }
  - apiName: PurchaseOrder
    primaryKey: id
    titleProperty: id
    authz:
      fgaType: purchase_order
      tuples: []
    properties:
      id: { type: string, required: true }
      materialId: string
  - apiName: Supplier
    primaryKey: id
    titleProperty: id
    authz:
      fgaType: supplier
      tuples: []
    properties:
      id: { type: string, required: true }
`)},
		"links.yaml": {Data: []byte(`linkTypes:
  - apiName: materialOrders
    from: { objectType: Material, apiName: orders, cardinality: MANY }
    to: { objectType: PurchaseOrder, apiName: material, cardinality: ONE }
    foreignKey: { on: PurchaseOrder, property: materialId }
  - apiName: materialSuppliers
    from: { objectType: Material, apiName: suppliers, cardinality: MANY }
    to: { objectType: Supplier, apiName: materials, cardinality: MANY }
    joinTable:
      connector: db
      table: link_material_supplier
      fromColumn: material_id
      toColumn: supplier_id
    properties:
      agreedPrice: { type: double, sensitivity: CONFIDENTIAL }
`)},
	}, "mem")
	ont, cd := spec.Compile(files)
	if diags := append(ld, cd...); diags.HasErrors(false) {
		t.Fatalf("ontology: %v", diags)
	}
	ont.Version = 1
	ddl, err := objstore.GenerateDDL(ont)
	if err != nil {
		t.Fatal(err)
	}
	reset := append([]string{`DROP SCHEMA IF EXISTS obj CASCADE`}, ddl...)
	reset = append(reset, `TRUNCATE edits.outbox, edits.object_merge_source, edits.object_merge_ledger`,
		`DELETE FROM edits.erased_object WHERE ontology = 'merge_test'`,
		`DELETE FROM obj_history.object_snapshot WHERE ontology = 'merge_test'`,
		`DELETE FROM obj_history.link_snapshot WHERE ontology = 'merge_test'`)
	for _, s := range reset {
		if _, err := pool.Exec(ctx, s); err != nil {
			t.Fatalf("%v\n%s", err, s)
		}
	}
	f := &mergeFixture{t: t, ctx: ctx, pool: pool, store: objstore.New(pool), ont: ont, access: &mergeAccess{
		deny: map[string]bool{}, siteObjects: map[string]bool{}, tuples: map[authz.Tuple]bool{}}}
	// Nobody has the relation that shows the cost, unless a test grants it.
	for _, u := range []string{"alice", "bob", "carol", "root"} {
		f.access.deny["user:"+u+"|cost_viewer|material:M-1"] = true
		f.access.deny["user:"+u+"|cost_viewer|material:M-2"] = true
	}
	material := func(pk string, days int, cost float64) objstore.Edit {
		return objstore.Edit{Op: objstore.OpCreate, Ref: objstore.ObjectRef{Type: "Material", PK: pk}, Changes: map[string]any{
			"id": pk, "name": "Battery cell", "site": "SHA", "leadDays": days, "status": "OPEN", "unitCost": cost, "auditNote": secretNote}}
	}
	order := func(pk string) objstore.Edit {
		return objstore.Edit{Op: objstore.OpCreate, Ref: objstore.ObjectRef{Type: "PurchaseOrder", PK: pk},
			Changes: map[string]any{"id": pk, "materialId": "M-2"}}
	}
	supplier := func(pk string) objstore.Edit {
		return objstore.Edit{Op: objstore.OpCreate, Ref: objstore.ObjectRef{Type: "Supplier", PK: pk}, Changes: map[string]any{"id": pk}}
	}
	supplies := func(pk string) objstore.Edit {
		return objstore.Edit{Op: objstore.OpLink, Ref: objstore.ObjectRef{Type: "Material", PK: "M-2"}, LinkType: "materialSuppliers",
			Target: objstore.ObjectRef{Type: "Supplier", PK: pk}, Changes: map[string]any{"agreedPrice": secretCost}}
	}
	f.edit(material("M-1", 10, secretCost), material("M-2", 20, secretCost+1), order("PO-OPEN"), order("PO-HIDDEN"),
		supplier("SUP-OPEN"), supplier("SUP-HIDDEN"), supplies("SUP-OPEN"), supplies("SUP-HIDDEN"))
	f.routes = (&Handler{Ontology: "merge_test", Identity: HeaderIdentity, AuditGroups: []string{"auditors"},
		Merger: &PGEntityMerger{Pool: pool, Ontologies: fakeOnt{ont}, Store: f.store, Authz: f.access, AuditGroups: []string{"auditors"}},
	}).Routes()
	return f
}

func (f *mergeFixture) edit(edits ...objstore.Edit) {
	f.t.Helper()
	if err := pgx.BeginFunc(f.ctx, f.pool, func(tx pgx.Tx) error {
		_, err := f.store.ApplyEdits(f.ctx, tx, f.ont, edits)
		return err
	}); err != nil {
		f.t.Fatal(err)
	}
}

// call sends one request. who is the actor, followed by headers and their values.
func (f *mergeFixture) call(method, path string, body any, who ...string) (status int, code, raw string) {
	f.t.Helper()
	b, err := json.Marshal(body)
	if err != nil {
		f.t.Fatal(err)
	}
	r := httptest.NewRequest(method, "/api/v1/ontologies/merge_test"+path, bytes.NewReader(b))
	r.Header.Set("X-Actor", who[0])
	for i := 1; i+1 < len(who); i += 2 {
		r.Header.Set(who[i], who[i+1])
	}
	w := httptest.NewRecorder()
	f.routes.ServeHTTP(w, r)
	var e struct {
		ErrorCode string `json:"errorCode"`
	}
	_ = json.Unmarshal(w.Body.Bytes(), &e)
	return w.Code, e.ErrorCode, w.Body.String()
}

func (f *mergeFixture) merge(resolutions map[string]any, who ...string) (status int, code, raw string) {
	f.t.Helper()
	return f.call("POST", "/objects/Material/merge", map[string]any{"targetPk": "M-1", "sourcePks": []string{"M-2"},
		"fieldResolutions": resolutions, "reason": "same cell entered twice"}, who...)
}

// merged is the number of a merge done by alice.
func (f *mergeFixture) merged(resolutions map[string]any) string {
	f.t.Helper()
	status, _, raw := f.merge(resolutions, "alice")
	var rec struct {
		ID string `json:"id"`
	}
	if err := json.Unmarshal([]byte(raw), &rec); err != nil || status != http.StatusOK || rec.ID == "" {
		f.t.Fatalf("merge = %d %s", status, raw)
	}
	return rec.ID
}

func (f *mergeFixture) unmerge(id string, force bool, who ...string) (status int, code, raw string) {
	f.t.Helper()
	return f.call("POST", "/merges/"+id+"/unmerge", map[string]any{"force": force, "reason": "not the same"}, who...)
}

// exists reports whether the merged-away M-2 is an object of its own.
func (f *mergeFixture) exists() bool {
	f.t.Helper()
	found, err := f.store.GetMany(f.ctx, f.ont, []objstore.ObjectRef{{Type: "Material", PK: "M-2"}})
	if err != nil {
		f.t.Fatal(err)
	}
	return len(found) == 1
}

func (f *mergeFixture) target() *objstore.Object {
	f.t.Helper()
	o, err := f.store.Get(f.ctx, f.ont, objstore.ObjectRef{Type: "Material", PK: "M-1"})
	if err != nil {
		f.t.Fatal(err)
	}
	return o
}

// refusedAsUnknown requires the answer that a merge gets which does not exist, and that nothing changed.
func (f *mergeFixture) refusedAsUnknown(id string, who ...string) {
	f.t.Helper()
	wantStatus, _, want := f.unmerge("mrg_0000000000000000", false, who...)
	status, code, raw := f.unmerge(id, false, who...)
	if status != http.StatusNotFound || code != "MERGE_NOT_FOUND" || status != wantStatus {
		f.t.Errorf("unmerge = %d %s, want 404 MERGE_NOT_FOUND", status, raw)
	}
	if got := strings.ReplaceAll(raw, id, "mrg_0000000000000000"); got != want {
		f.t.Errorf("the answer tells that the merge exists:\n%s\nan unknown merge:\n%s", got, want)
	}
	if f.exists() {
		f.t.Fatal("the merge was reversed")
	}
}

func TestIntegrationUnmergeIsForTheMergerAndAdministrators(t *testing.T) {
	f := newMergeFixture(t)
	id := f.merged(map[string]any{"leadDays": 20})
	f.refusedAsUnknown(id, "bob")
	f.refusedAsUnknown(id, "bob", "X-Actor-Groups", "auditors")
	// An agent has the permissions of the user it acts for.
	f.refusedAsUnknown(id, "alice", "X-Actor-Kind", "AGENT", "X-On-Behalf-Of", "bob")
	for _, admin := range [][]string{
		{"alice"},
		{"carol", "X-Actor-Roles", "org_admin"},
		{"root", "X-Actor-Roles", "platform_admin"},
	} {
		if status, _, raw := f.unmerge(id, false, admin...); status != http.StatusOK || !f.exists() {
			t.Fatalf("%v: unmerge = %d %s", admin, status, raw)
		}
		if got := f.target().Props["leadDays"]; got != int64(10) {
			t.Errorf("%v: leadDays after the unmerge = %v, want 10", admin, got)
		}
		// Somebody else does not learn that it was reversed either.
		if _, code, _ := f.unmerge(id, false, "bob"); code != "MERGE_NOT_FOUND" {
			t.Errorf("reversed merge: bob gets %s", code)
		}
		id = f.merged(map[string]any{"leadDays": 20})
	}
}

func TestIntegrationUnmergeChecksBothObjects(t *testing.T) {
	t.Run("relation to the kept object", func(t *testing.T) {
		f := newMergeFixture(t)
		id := f.merged(nil)
		f.access.deny["user:alice|viewer|material:M-1"] = true
		f.refusedAsUnknown(id, "alice")
	})
	t.Run("relation to the merged object", func(t *testing.T) {
		f := newMergeFixture(t)
		id := f.merged(nil)
		f.access.deny["user:carol|viewer|material:M-2"] = true
		f.refusedAsUnknown(id, "carol", "X-Actor-Roles", "org_admin")
	})
	t.Run("marking", func(t *testing.T) {
		f := newMergeFixture(t)
		f.edit(objstore.Edit{Op: objstore.OpModify, Ref: objstore.ObjectRef{Type: "Material", PK: "M-2"}, Markings: []string{"EXPORT_CONTROL:ITAR"}, SetMarkings: true})
		status, _, raw := f.merge(nil, "alice", "X-Actor-Markings", "EXPORT_CONTROL:ITAR")
		if status != http.StatusOK {
			t.Fatalf("merge = %d %s", status, raw)
		}
		var rec struct{ ID string }
		_ = json.Unmarshal([]byte(raw), &rec)
		f.refusedAsUnknown(rec.ID, "alice") // she no longer has the marking
		// The kept object may have lost the marking; the merged one still needs it.
		f.edit(objstore.Edit{Op: objstore.OpModify, Ref: objstore.ObjectRef{Type: "Material", PK: "M-1"}, SetMarkings: true})
		f.refusedAsUnknown(rec.ID, "alice")
	})
	t.Run("restricted view of the merged object", func(t *testing.T) {
		f := newMergeFixture(t)
		id := f.merged(nil)
		f.ont.ObjectTypes["Material"].RestrictedView = &spec.RestrictedViewPolicy{Rules: []spec.RestrictedViewRule{{Expr: "leadDays < 15"}}}
		f.refusedAsUnknown(id, "alice")
	})
	t.Run("write policy", func(t *testing.T) {
		f := newMergeFixture(t)
		id := f.merged(nil)
		f.ont.ObjectTypes["Material"].WritePolicy = &spec.WritePolicy{Rules: []spec.WritePolicyRule{{Expr: "'planners' IN actor.groups"}}}
		if status, code, raw := f.unmerge(id, false, "alice"); status != http.StatusForbidden || code != "WRITE_POLICY_DENIED" || f.exists() {
			t.Errorf("unmerge = %d %s", status, raw)
		}
		if status, _, raw := f.unmerge(id, false, "alice", "X-Actor-Groups", "planners"); status != http.StatusOK {
			t.Errorf("unmerge by a planner = %d %s", status, raw)
		}
	})
	t.Run("erased object", func(t *testing.T) {
		f := newMergeFixture(t)
		id := f.merged(nil)
		for _, pk := range []string{"M-2", "M-1"} {
			if _, err := f.store.EraseObject(f.ctx, f.pool, f.ont, "Material", pk, objstore.ErasureOptions{ReceiptID: "ers_test", Actor: "root", SuppressResync: true}); err != nil {
				t.Fatal(err)
			}
			f.refusedAsUnknown(id, "bob")
		}
	})
	t.Run("relations of the merged object are gone from OpenFGA", func(t *testing.T) {
		f := newMergeFixture(t)
		site := func(pk string) authz.Tuple {
			return authz.Tuple{User: "site:SHA", Relation: "site", Object: "material:" + pk}
		}
		f.access.siteObjects = map[string]bool{"material:M-1": true, "material:M-2": true}
		f.access.tuples = map[authz.Tuple]bool{site("M-1"): true, site("M-2"): true}
		id := f.merged(nil)
		delete(f.access.tuples, site("M-2"))
		if status, _, raw := f.unmerge(id, false, "alice"); status != http.StatusOK || !f.exists() {
			t.Errorf("unmerge = %d %s", status, raw)
		}
	})
}

func TestIntegrationForceUnmergeIsNotForAuditors(t *testing.T) {
	f := newMergeFixture(t)
	id := f.merged(nil)
	f.edit(objstore.Edit{Op: objstore.OpModify, Ref: objstore.ObjectRef{Type: "Material", PK: "M-1"}, Changes: map[string]any{"leadDays": 11}})
	if status, code, raw := f.unmerge(id, false, "alice"); status != http.StatusConflict || code != "UNMERGE_CONFLICT" {
		t.Fatalf("unmerge after a change = %d %s", status, raw)
	}
	for _, who := range [][]string{{"alice"}, {"bob", "X-Actor-Groups", "auditors"}, {"alice", "X-Actor-Groups", "auditors"}} {
		if status, code, raw := f.unmerge(id, true, who...); status != http.StatusForbidden || code != "FORCE_UNMERGE_FORBIDDEN" || f.exists() {
			t.Fatalf("%v: forced unmerge = %d %s", who, status, raw)
		}
	}
	// Auditors may still read the ledger.
	if status, _, raw := f.call("GET", "/merges", nil, "bob", "X-Actor-Groups", "auditors"); status != http.StatusOK || !strings.Contains(raw, id) {
		t.Errorf("ledger for an auditor = %d %s", status, raw)
	}
	if status, _, raw := f.unmerge(id, true, "carol", "X-Actor-Roles", "org_admin"); status != http.StatusOK || !f.exists() {
		t.Errorf("forced unmerge by an administrator = %d %s", status, raw)
	}
}

func TestIntegrationMergeAnswersHideWhatTheCallerCannotSee(t *testing.T) {
	f := newMergeFixture(t)
	for _, u := range []string{"alice", "carol"} {
		f.access.deny["user:"+u+"|viewer|purchase_order:PO-HIDDEN"] = true
		f.access.deny["user:"+u+"|viewer|supplier:SUP-HIDDEN"] = true
	}
	check := func(what, raw string) {
		t.Helper()
		for _, hidden := range []string{"4711.25", "4712.25", secretNote, "PO-HIDDEN", "SUP-HIDDEN"} {
			if strings.Contains(raw, hidden) {
				t.Errorf("%s contains %q: %s", what, hidden, raw)
			}
		}
		for _, shown := range []string{"PO-OPEN", "SUP-OPEN", `"M-1"`, `"M-2"`, "same cell entered twice"} {
			if !strings.Contains(raw, shown) {
				t.Errorf("%s lacks %q: %s", what, shown, raw)
			}
		}
	}
	status, _, raw := f.merge(map[string]any{"leadDays": 20}, "alice")
	if status != http.StatusOK {
		t.Fatalf("merge = %d %s", status, raw)
	}
	check("the merge", raw)
	var rec struct{ ID string }
	_ = json.Unmarshal([]byte(raw), &rec)
	for _, who := range [][]string{{"alice"}, {"carol", "X-Actor-Roles", "org_admin"}} {
		status, _, raw = f.call("GET", "/merges?objectType=Material", nil, who...)
		if status != http.StatusOK {
			t.Fatalf("ledger = %d %s", status, raw)
		}
		check("the ledger of "+who[0], raw)
	}
	if _, _, raw = f.call("GET", "/merges", nil, "bob"); strings.Contains(raw, rec.ID) {
		t.Errorf("bob sees the merge of alice: %s", raw)
	}
	status, _, raw = f.unmerge(rec.ID, false, "alice")
	if status != http.StatusOK {
		t.Fatalf("unmerge = %d %s", status, raw)
	}
	check("the unmerge", raw)
}

func TestIntegrationMergeRefusesFieldsTheCallerCannotSee(t *testing.T) {
	f := newMergeFixture(t)
	for _, field := range []string{"unitCost", "auditNote"} {
		status, code, raw := f.merge(map[string]any{"leadDays": 20, field: nil}, "alice")
		if status != http.StatusForbidden || code != "FIELD_NOT_PERMITTED" || !strings.Contains(raw, field) {
			t.Errorf("merge with the hidden %s = %d %s", field, status, raw)
		}
		if !f.exists() {
			t.Fatalf("merged although %s is hidden", field)
		}
	}
	// Seeing the field on one of the objects only is not enough.
	delete(f.access.deny, "user:alice|cost_viewer|material:M-2")
	if _, code, raw := f.merge(map[string]any{"unitCost": secretCost + 1}, "alice"); code != "FIELD_NOT_PERMITTED" {
		t.Errorf("merge with the cost of the kept object hidden: %s", raw)
	}
	if o := f.target(); o.Props["unitCost"] != secretCost || o.Props["auditNote"] != secretNote || o.Props["leadDays"] != int64(10) {
		t.Errorf("kept object after refused merges = %v", o.Props)
	}
	// Without them the merge keeps the values of the kept object.
	id := f.merged(map[string]any{"leadDays": 20})
	if o := f.target(); o.Props["unitCost"] != secretCost || o.Props["auditNote"] != secretNote || o.Props["leadDays"] != int64(20) {
		t.Errorf("kept object after the merge = %v", o.Props)
	}
	if status, _, raw := f.unmerge(id, false, "alice"); status != http.StatusOK {
		t.Fatalf("unmerge = %d %s", status, raw)
	}
	// Who may see them may choose them: by the relation, the clearance or the marking.
	delete(f.access.deny, "user:alice|cost_viewer|material:M-1")
	id = f.merged(map[string]any{"unitCost": secretCost + 1})
	if status, _, raw := f.unmerge(id, false, "alice"); status != http.StatusOK {
		t.Fatalf("unmerge = %d %s", status, raw)
	}
	status, _, raw := f.merge(map[string]any{"unitCost": secretCost + 1, "auditNote": "checked"}, "bob",
		"X-Actor-Clearance", "CONFIDENTIAL", "X-Actor-Markings", "EXPORT_CONTROL:ITAR")
	if status != http.StatusOK {
		t.Fatalf("merge with clearance and marking = %d %s", status, raw)
	}
	if o := f.target(); o.Props["unitCost"] != secretCost+1 || o.Props["auditNote"] != "checked" {
		t.Errorf("kept object = %v", o.Props)
	}
}

func TestIntegrationMergeAnswersDoNotTellHiddenObjectsFromMissingOnes(t *testing.T) {
	f := newMergeFixture(t)
	f.access.deny["user:alice|viewer|material:M-2"] = true
	try := func(source string) string {
		_, code, raw := f.call("POST", "/objects/Material/merge", map[string]any{"targetPk": "M-1", "sourcePks": []string{source},
			"reason": "same cell entered twice"}, "alice")
		if code != "OBJECT_NOT_FOUND" {
			t.Errorf("merge of %s = %s", source, raw)
		}
		return strings.ReplaceAll(raw, source, "?")
	}
	if hidden, missing := try("M-2"), try("M-404"); hidden != missing {
		t.Errorf("hidden: %s\nmissing: %s", hidden, missing)
	}
}

func TestIntegrationMergeAndUnmergeNeedTheMainBranch(t *testing.T) {
	f := newMergeFixture(t)
	elsewhere := [][]string{{"alice", "X-Onto-Scenario", "scn_1"}, {"alice", "X-Onto-Branch", "pricing"}}
	for _, who := range elsewhere {
		if status, code, raw := f.merge(nil, who...); status != http.StatusConflict || code != "MERGE_REQUIRES_MAIN" {
			t.Errorf("%v: merge = %d %s", who, status, raw)
		}
		if !f.exists() {
			t.Fatalf("%v: merged on main", who)
		}
	}
	id := f.merged(nil)
	for _, who := range elsewhere {
		if status, code, raw := f.unmerge(id, false, who...); status != http.StatusConflict || code != "MERGE_REQUIRES_MAIN" {
			t.Errorf("%v: unmerge = %d %s", who, status, raw)
		}
		if f.exists() {
			t.Fatalf("%v: unmerged on main", who)
		}
	}
	if status, _, raw := f.unmerge(id, false, "alice", "X-Onto-Branch", "main"); status != http.StatusOK {
		t.Errorf("unmerge on main = %d %s", status, raw)
	}
}

func TestIntegrationMergeChecksTheWritePolicyBeforeAndAfter(t *testing.T) {
	fixture := func(t *testing.T, expr string) *mergeFixture {
		f := newMergeFixture(t) // the kept object has 10 lead days
		f.ont.ObjectTypes["Material"].WritePolicy = &spec.WritePolicy{Rules: []spec.WritePolicyRule{{Operations: []string{"MODIFY"}, Expr: expr}}}
		return f
	}
	for _, c := range []struct {
		name, expr  string
		resolutions map[string]any
	}{
		{"the current values are refused", "leadDays > 15", nil},
		{"the resolutions would make the current values pass", "leadDays > 15", map[string]any{"leadDays": 99}},
		{"the resolutions would move the object out of reach", "leadDays < 15", map[string]any{"leadDays": 99}},
	} {
		t.Run(c.name, func(t *testing.T) {
			f := fixture(t, c.expr)
			status, code, raw := f.merge(c.resolutions, "alice")
			if status != http.StatusForbidden || code != "WRITE_POLICY_DENIED" {
				t.Errorf("merge = %d %s, want 403 WRITE_POLICY_DENIED", status, raw)
			}
			if !f.exists() || fmt.Sprint(f.target().Props["leadDays"]) != "10" {
				t.Fatalf("the refused merge was done: %v", f.target().Props)
			}
		})
	}
	t.Run("the values before and after pass", func(t *testing.T) {
		f := fixture(t, "leadDays < 15")
		if status, _, raw := f.merge(map[string]any{"leadDays": 12}, "alice"); status != http.StatusOK || f.exists() {
			t.Errorf("merge = %d %s, want 200", status, raw)
		}
	})
}
