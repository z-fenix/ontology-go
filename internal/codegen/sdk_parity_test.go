package codegen

import (
	"strings"
	"testing"

	"github.com/acme/ontology/internal/spec"
)

func TestFiveLanguageSDKParityGeoShapeBranchAndDeprecation(t *testing.T) {
	ont := &spec.CompiledOntology{
		APIName:     "logistics",
		DisplayName: "Logistics",
		Version:     4,
		Checksum:    "sha256:parity",
		ObjectTypes: map[string]*spec.ObjectType{
			"Warehouse": {
				APIName:       "Warehouse",
				DisplayName:   "Warehouse",
				PrimaryKey:    "id",
				PropertyOrder: []string{"id", "location", "serviceZone", "legacyCode"},
				Properties: map[string]*spec.Property{
					"id":          {APIName: "id", Type: spec.TypeRef{Base: spec.TString}, Required: true},
					"location":    {APIName: "location", Type: spec.TypeRef{Base: spec.TGeoPoint}},
					"serviceZone": {APIName: "serviceZone", Type: spec.TypeRef{Base: spec.TGeoShape}},
					"legacyCode": {
						APIName:          "legacyCode",
						Type:             spec.TypeRef{Base: spec.TString},
						Status:           spec.StatusDeprecated,
						DeprecatedReason: "Replaced by warehouseCode",
						ReplacedBy:       "id",
					},
				},
			},
			"LegacyDepot": {
				APIName:          "LegacyDepot",
				DisplayName:      "Legacy Depot",
				PrimaryKey:       "id",
				Status:           spec.StatusDeprecated,
				DeprecatedReason: "Consolidated into Warehouse",
				ReplacedBy:       "Warehouse",
				PropertyOrder:    []string{"id"},
				Properties: map[string]*spec.Property{
					"id": {APIName: "id", Type: spec.TypeRef{Base: spec.TString}, Required: true},
				},
			},
		},
	}

	// 1. TypeScript
	tsOut, err := TypeScript(ont, Options{})
	if err != nil {
		t.Fatalf("TypeScript: %v", err)
	}
	tsStr := string(tsOut)
	for _, want := range []string{
		"export interface GeoShape",
		"withinPolygon: { field: F; shape: GeoShape }",
		"intersects: { field: F; shape: GeoShape }",
		"geoContains: { field: F; shape: GeoShape }",
		"export const geo =",
		"serviceZone: GeoShape | null;",
		`X-Onto-Branch`,
		"withBranch(branch: string): OntologyClient;",
		"withContext(ctx: RequestContext): OntologyClient;",
		"@deprecated Consolidated into Warehouse (replaced by Warehouse)",
		"@deprecated Replaced by warehouseCode (replaced by id)",
	} {
		if !strings.Contains(tsStr, want) {
			t.Errorf("TypeScript SDK missing %q", want)
		}
	}

	// 2. React
	reactOut, err := React(ont, Options{})
	if err != nil {
		t.Fatalf("React: %v", err)
	}
	reactStr := string(reactOut)
	for _, want := range []string{
		"branch?: string;",
		"useOntologyClient(overrideScenarioId?: string, overrideBranch?: string)",
		"useLegacyDepot",
		"@deprecated Consolidated into Warehouse (replaced by Warehouse)",
		"useWarehouseWatch",
	} {
		if !strings.Contains(reactStr, want) {
			t.Errorf("React SDK missing %q", want)
		}
	}

	// 3. Python
	pyOut, err := Python(ont, Options{})
	if err != nil {
		t.Fatalf("Python: %v", err)
	}
	pyStr := string(pyOut)
	for _, want := range []string{
		"class GeoShape(",
		"def within_polygon(self, field: F, *, shape: GeoShape)",
		"def intersects(self, field: F, *, shape: GeoShape)",
		"def geo_contains(self, field: F, *, shape: GeoShape)",
		"serviceZone: Optional[GeoShape] = None",
		`"X-Onto-Branch"`,
		"def with_branch(self, branch: str) -> OntologyClient:",
		"def with_context(self, *, scenario_id: Optional[str] = None, branch: Optional[str] = None)",
		"DeprecationWarning",
		"Deprecated: Consolidated into Warehouse (replaced by Warehouse)",
	} {
		if !strings.Contains(pyStr, want) {
			t.Errorf("Python SDK missing %q", want)
		}
	}

	// 4. Java
	javaOut, err := Java(ont, Options{})
	if err != nil {
		t.Fatalf("Java: %v", err)
	}
	javaStr := string(javaOut)
	for _, want := range []string{
		"public record GeoShape(",
		"Where<F> withinPolygon(F field, GeoShape shape)",
		"Where<F> intersects(F field, GeoShape shape)",
		"Where<F> geoContains(F field, GeoShape shape)",
		"GeoShape serviceZone",
		"GeoShape.fromJson",
		`"X-Onto-Branch"`,
		"public Client withBranch(String branch)",
		"public Client withContext(String scenarioId, String branch)",
		"@Deprecated",
		"@deprecated Consolidated into Warehouse (replaced by Warehouse)",
	} {
		if !strings.Contains(javaStr, want) {
			t.Errorf("Java SDK missing %q", want)
		}
	}

	// 5. Go
	goOut, err := Go(ont, Options{})
	if err != nil {
		t.Fatalf("Go: %v", err)
	}
	goStr := string(goOut)
	for _, want := range []string{
		"type GeoShape struct",
		"func WithinPolygon(field string, shape GeoShape) Where",
		"func Intersects(field string, shape GeoShape) Where",
		"func GeoContains(field string, shape GeoShape) Where",
		"ServiceZone *GeoShape",
		`"X-Onto-Branch"`,
		"func WithBranchContext(ctx context.Context, branch string)",
		"func (c *Client) WithBranch(branch string) *Client",
		"func (c *Client) WithContext(scenarioID, branch string) *Client",
		"// Deprecated: Consolidated into Warehouse (replaced by Warehouse)",
		"// Deprecated: Replaced by warehouseCode (replaced by id)",
	} {
		if !strings.Contains(goStr, want) {
			t.Errorf("Go SDK missing %q", want)
		}
	}
}
