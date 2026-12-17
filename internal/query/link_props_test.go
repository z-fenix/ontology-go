package query

import (
	"context"
	"testing"

	"github.com/acme/ontology/internal/authz"
	"github.com/acme/ontology/internal/objstore"
	"github.com/acme/ontology/internal/spec"
)

type linkPropMemStore struct {
	fakeStore
	links map[string][]*objstore.Object
}

func (m *linkPropMemStore) Links(_ context.Context, _ *spec.CompiledOntology, from objstore.ObjectRef, nav string, _ int) ([]*objstore.Object, error) {
	return m.links[from.Type+":"+from.PK+":"+nav], nil
}

func TestLinksExposeAndRedactEdgePropertiesWithMarkings(t *testing.T) {
	ont := loadOntology(t)
	lt := ont.LinkTypes["aircraftParts"]
	if lt == nil {
		t.Fatal("expected aircraftParts link in mro example")
	}
	lt.Properties = map[string]*spec.Property{
		"quantity": {APIName: "quantity", Type: spec.TypeRef{Base: spec.TInteger}, Sensitivity: spec.SensPublic},
		"unitCost": {APIName: "unitCost", Type: spec.TypeRef{Base: spec.TDecimal}, Sensitivity: spec.SensConfidential, Markings: []string{"COMPARTMENT:FINANCE"}},
	}
	lt.PropertyOrder = []string{"quantity", "unitCost"}

	ac := &objstore.Object{
		Ref:   objstore.ObjectRef{Type: "Aircraft", PK: "B-1001"},
		RID:   "ri.ac.1",
		Props: map[string]any{"tailNumber": "B-1001", "model": "A320"},
	}
	part := &objstore.Object{
		Ref:       objstore.ObjectRef{Type: "Part", PK: "P-900"},
		RID:       "ri.part.900",
		Props:     map[string]any{"partNumber": "P-900", "name": "Turbine Blade"},
		EdgeProps: map[string]any{"quantity": int64(4), "unitCost": "1250.00"},
	}
	st := &linkPropMemStore{
		fakeStore: fakeStore{objs: []*objstore.Object{ac, part}},
		links:     map[string][]*objstore.Object{"Aircraft:B-1001:parts": {part}},
	}
	cl, err := authz.ParseClearances("finance=CONFIDENTIAL")
	if err != nil {
		t.Fatal(err)
	}
	svc := &Service{
		Ontologies: fakeOnt{ont},
		Store:      st,
		Authz:      authz.AllowAll{},
		Clearances: cl,
	}

	// Regular user without finance marking sees quantity, but unitCost is redacted.
	page, err := svc.Links(context.Background(), Caller{ID: "bob", OrgID: "default"}, nil, "Aircraft", "B-1001", "parts", 10)
	if err != nil {
		t.Fatalf("Links for bob: %v", err)
	}
	if len(page.Data) != 1 {
		t.Fatalf("expected 1 part, got %d", len(page.Data))
	}
	if page.Data[0].LinkProperties["quantity"] != int64(4) || page.Data[0].LinkProperties["unitCost"] != nil {
		t.Fatalf("bob linkProperties = %+v", page.Data[0].LinkProperties)
	}
	if len(page.Data[0].LinkRedacted) != 1 || page.Data[0].LinkRedacted[0] != "unitCost" {
		t.Fatalf("bob linkRedacted = %v", page.Data[0].LinkRedacted)
	}

	// Finance user with COMPARTMENT:FINANCE sees both quantity and unitCost.
	pageFin, err := svc.Links(context.Background(), Caller{
		ID: "alice", OrgID: "default", Groups: []string{"finance"}, Markings: []string{"COMPARTMENT:FINANCE"},
	}, nil, "Aircraft", "B-1001", "parts", 10)
	if err != nil {
		t.Fatalf("Links for alice: %v", err)
	}
	if pageFin.Data[0].LinkProperties["unitCost"] != "1250.00" || len(pageFin.Data[0].LinkRedacted) != 0 {
		t.Fatalf("alice linkProperties = %+v redacted=%v", pageFin.Data[0].LinkProperties, pageFin.Data[0].LinkRedacted)
	}
}
