//go:build integration

package objstore

import (
	"slices"
	"strings"
	"testing"
)

// A scenario's copy of an object is as restricted as the object itself.
func TestIntegrationScenarioObjectsKeepTheirMarkings(t *testing.T) {
	ctx, pool, ont, s := setup(t)
	finance := "COMPARTMENT:FINANCE"
	marked := newWO("WO-1")
	marked.Markings = []string{finance}
	later := newWO("WO-3") // restricted only after the scenario touched it
	if _, err := apply(ctx, pool, s, ont, marked, newWO("WO-2"), later); err != nil {
		t.Fatal(err)
	}
	scenarios := &PGScenarioStore{DB: pool}
	meta, err := scenarios.CreateScenario(ctx, ScenarioMeta{Ontology: ont.APIName, BaseOntologyVer: 1, Name: "markings", CreatedBy: "alice"})
	if err != nil {
		t.Fatal(err)
	}
	created := newWO("WO-4")
	created.Markings = []string{finance}
	raised := Edit{Op: OpModify, Ref: wo("WO-2"), Markings: []string{finance}, SetMarkings: true}
	edits := []Edit{
		{Op: OpModify, Ref: wo("WO-1"), Changes: map[string]any{"status": "DONE"}},
		raised,
		{Op: OpModify, Ref: wo("WO-3"), Changes: map[string]any{"status": "DONE"}},
		created,
		newWO("WO-5"),
	}
	baseline, err := s.GetMany(ctx, ont, []ObjectRef{wo("WO-1"), wo("WO-2"), wo("WO-3")})
	if err != nil {
		t.Fatal(err)
	}
	objs, links, inMemory, err := FoldScenarioEdits(ont, nil, edits, baseline)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := scenarios.AppendScenarioAction(ctx, ont.APIName, meta.ScenarioID, ScenarioActionEntry{ActionRID: "r", ActionType: "a", ActorID: "alice"}, objs, links); err != nil {
		t.Fatal(err)
	}
	if _, err := apply(ctx, pool, s, ont, Edit{Op: OpModify, Ref: wo("WO-3"), Markings: []string{finance}, SetMarkings: true}); err != nil {
		t.Fatal(err)
	}
	rec, err := scenarios.GetScenario(ctx, ont.APIName, meta.ScenarioID)
	if err != nil {
		t.Fatal(err)
	}

	refs := []ObjectRef{wo("WO-1"), wo("WO-2"), wo("WO-3"), wo("WO-4"), wo("WO-5")}
	for overlay, ov := range map[string]*ScenarioOverlay{"stored": rec.Overlay, "in memory": inMemory} {
		read := func(markings ...string) map[string]string {
			rctx := WithScenarioOverlay(WithCallerMarkings(ctx, markings), ov)
			return map[string]string{
				"get":    pksRead(t, func() ([]*Object, error) { m, err := s.GetMany(rctx, ont, refs); return values(m), err }),
				"search": pksRead(t, func() ([]*Object, error) { o, _, err := s.Search(rctx, ont, "WorkOrder", SearchQuery{}); return o, err }),
				"interface": pksRead(t, func() ([]*Object, error) {
					o, _, err := s.InterfaceSearch(rctx, ont, "StatusTracked", InterfaceSearchQuery{Types: []string{"WorkOrder"}})
					return o, err
				}),
				"set": pksRead(t, func() ([]*Object, error) {
					o, _, err := s.ObjectSetSearch(rctx, ont, ObjectSetSearchQuery{Set: &ObjectSetDef{Base: &BaseObjectSet{ObjectType: "WorkOrder"}}})
					return o, err
				}),
			}
		}
		for how, got := range read() {
			if got != "WO-5" {
				t.Errorf("%s overlay, %s without the marking: %s, want WO-5", overlay, how, got)
			}
		}
		for how, got := range read(finance) {
			if got != "WO-1,WO-2,WO-3,WO-4,WO-5" {
				t.Errorf("%s overlay, %s with the marking: %s", overlay, how, got)
			}
		}
	}

	// Committing writes the markings the scenario set, and only those.
	byPK := map[string]Edit{}
	for _, ed := range CoalesceScenarioEdits(ont, rec.Overlay) {
		byPK[ed.Ref.PK] = ed
	}
	if ed := byPK["WO-1"]; ed.SetMarkings {
		t.Errorf("WO-1 is committed with markings %v, but the scenario did not change them", ed.Markings)
	}
	for _, pk := range []string{"WO-2", "WO-4"} {
		if ed := byPK[pk]; !slices.Equal(ed.Markings, []string{finance}) {
			t.Errorf("%s is committed with markings %v, want %s", pk, ed.Markings, finance)
		}
	}
}

func pksRead(t *testing.T, read func() ([]*Object, error)) string {
	t.Helper()
	objs, err := read()
	if err != nil {
		t.Fatal(err)
	}
	var pks []string
	for _, o := range objs {
		pks = append(pks, o.Ref.PK)
	}
	slices.Sort(pks)
	return strings.Join(pks, ",")
}

func values(m map[ObjectRef]*Object) []*Object {
	var out []*Object
	for _, o := range m {
		out = append(out, o)
	}
	return out
}
