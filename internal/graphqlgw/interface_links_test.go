package graphqlgw

import (
	"context"
	"net/http"
	"testing"
	"testing/fstest"

	gql "github.com/graphql-go/graphql"

	"github.com/acme/ontology/internal/spec"
)

type polyFakeBackend struct {
	*fakeBackend
	lastOSBody map[string]any
}

func (p *polyFakeBackend) InterfaceSearch(_ context.Context, _ http.Header, _ string, _ map[string]any) (map[string]any, error) {
	return map[string]any{
		"data": []any{
			map[string]any{"type": "Aircraft", "pk": "AC-1", "rid": "ri.o.ac.1", "version": float64(1), "properties": map[string]any{"status": "ACTIVE"}},
		},
		"ontologyVersion": float64(1),
	}, nil
}

func (p *polyFakeBackend) LinksAt(_ context.Context, _ http.Header, typ, pk, link string, _ int, _ string) (map[string]any, error) {
	if typ == "Aircraft" && pk == "AC-1" && link == "homeFacility" {
		return map[string]any{
			"data": []any{
				map[string]any{"type": "Facility", "pk": "FAC-1", "rid": "ri.o.fac.1", "version": float64(1), "properties": map[string]any{"id": "FAC-1", "name": "Hangar 1"}},
			},
		}, nil
	}
	return map[string]any{"data": []any{}}, nil
}

func (p *polyFakeBackend) ObjectSetSearch(_ context.Context, _ http.Header, body map[string]any) (map[string]any, error) {
	p.lastOSBody = body
	return map[string]any{
		"data": []any{
			map[string]any{"type": "Aircraft", "pk": "AC-1", "rid": "ri.o.ac.1", "version": float64(1), "properties": map[string]any{"status": "ACTIVE"}},
		},
		"ontologyVersion": float64(1),
	}, nil
}

func TestGraphQLInterfaceLinksAndNarrowToObjectSetSearch(t *testing.T) {
	files := fstest.MapFS{
		"ontology.yaml": &fstest.MapFile{Data: []byte(`ontology:
  apiName: gql_poly
  displayName: GraphQL Polymorphic
`)},
		"interfaces/all.yaml": &fstest.MapFile{Data: []byte(`interfaceTypes:
  - apiName: Asset
    properties:
      status: { type: string, required: true }
    links:
      - apiName: homeFacility
        target: Facility
        cardinality: ONE
`)},
		"objects/all.yaml": &fstest.MapFile{Data: []byte(`objectTypes:
  - apiName: Facility
    primaryKey: id
    titleProperty: name
    properties:
      id: { type: string, required: true }
      name: { type: string, required: true }
  - apiName: Aircraft
    primaryKey: id
    titleProperty: id
    implements: [Asset]
    properties:
      id: { type: string, required: true }
      status: { type: string, required: true }
      facilityId: string
`)},
		"links/all.yaml": &fstest.MapFile{Data: []byte(`linkTypes:
  - apiName: aircraftHomeFacility
    from: { objectType: Aircraft, apiName: homeFacility, cardinality: ONE }
    to: { objectType: Facility, apiName: aircraftList, cardinality: MANY }
    foreignKey: { on: Aircraft, property: facilityId }
`)},
	}
	loaded, ld := spec.LoadFS(files, "mem")
	if ld.HasErrors(false) {
		t.Fatalf("load: %v", ld)
	}
	ont, cd := spec.Compile(loaded)
	if cd.HasErrors(false) {
		t.Fatalf("compile: %v", cd)
	}

	be := &polyFakeBackend{fakeBackend: &fakeBackend{}}

	built, err := buildSchema(ont, be, 20)
	if err != nil {
		t.Fatalf("buildSchema: %v", err)
	}

	ctx := withHeaders(context.Background(), http.Header{})
	r1 := gql.Do(gql.Params{
		Schema:  built.schema,
		Context: ctx,
		RequestString: `{
			assetSearch {
				data {
					type
					pk
					status
					homeFacility { pk name }
				}
			}
		}`,
	})
	if len(r1.Errors) != 0 {
		t.Fatalf("assetSearch with interface link failed: %+v", r1.Errors)
	}

	r2 := gql.Do(gql.Params{
		Schema:  built.schema,
		Context: ctx,
		RequestString: `query($os: JSON!) {
			objectSetSearch(objectSet: $os) {
				data {
					type
					pk
					object { ... on Aircraft { pk status } }
				}
			}
		}`,
		VariableValues: map[string]any{
			"os": map[string]any{
				"narrowTo": map[string]any{
					"from":       map[string]any{"base": map[string]any{"interfaceType": "Asset"}},
					"objectType": "Aircraft",
				},
			},
		},
	})
	if len(r2.Errors) != 0 {
		t.Fatalf("objectSetSearch with narrowTo failed: %+v", r2.Errors)
	}
	if be.lastOSBody == nil || be.lastOSBody["objectSet"] == nil {
		t.Fatalf("expected objectSetSearch backend call with narrowTo payload")
	}
}
