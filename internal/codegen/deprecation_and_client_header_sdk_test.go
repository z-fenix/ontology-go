package codegen

import (
	"strings"
	"testing"

	"github.com/acme/ontology/internal/spec"
)

func TestFiveLanguageSDKAllAssetDeprecationSunsetAndClientHeader(t *testing.T) {
	ont := &spec.CompiledOntology{
		APIName:     "logistics",
		DisplayName: "Logistics",
		Version:     5,
		Checksum:    "sha256:sunset-parity",
		ObjectTypes: map[string]*spec.ObjectType{
			"Warehouse": {
				APIName:       "Warehouse",
				DisplayName:   "Warehouse",
				PrimaryKey:    "id",
				PropertyOrder: []string{"id", "legacyCode"},
				Properties: map[string]*spec.Property{
					"id": {APIName: "id", Type: spec.TypeRef{Base: spec.TString}, Required: true},
					"legacyCode": {
						APIName:          "legacyCode",
						Type:             spec.TypeRef{Base: spec.TString},
						Status:           spec.StatusDeprecated,
						DeprecatedReason: "Use id instead",
						ReplacedBy:       "id",
						SunsetAt:         "2027-06-01T00:00:00Z",
					},
				},
			},
			"LegacyDepot": {
				APIName:          "LegacyDepot",
				DisplayName:      "Legacy Depot",
				PrimaryKey:       "id",
				Status:           spec.StatusDeprecated,
				DeprecatedReason: "Replaced by Warehouse",
				ReplacedBy:       "Warehouse",
				SunsetAt:         "2027-09-01T00:00:00Z",
				PropertyOrder:    []string{"id"},
				Properties: map[string]*spec.Property{
					"id": {APIName: "id", Type: spec.TypeRef{Base: spec.TString}, Required: true},
				},
			},
		},
		InterfaceTypes: map[string]*spec.InterfaceType{
			"LegacyFacility": {
				APIName:          "LegacyFacility",
				DisplayName:      "Legacy Facility",
				Status:           spec.StatusDeprecated,
				DeprecatedReason: "Use Site interface",
				ReplacedBy:       "Site",
				SunsetAt:         "2027-10-01T00:00:00Z",
				PropertyOrder:    []string{"id"},
				Properties: map[string]*spec.Property{
					"id": {APIName: "id", Type: spec.TypeRef{Base: spec.TString}, Required: true},
				},
			},
		},
		LinkTypes: map[string]*spec.LinkType{
			"WarehouseToLegacyDepot": {
				APIName:          "WarehouseToLegacyDepot",
				Status:           spec.StatusDeprecated,
				DeprecatedReason: "Direct link retiring",
				SunsetAt:         "2027-08-01T00:00:00Z",
				From:             spec.LinkSide{ObjectType: "Warehouse", APIName: "legacyDepots", Cardinality: spec.CardMany},
				To:               spec.LinkSide{ObjectType: "LegacyDepot", APIName: "parentWarehouse", Cardinality: spec.CardOne},
			},
		},
		ActionTypes: map[string]*spec.ActionType{
			"archiveLegacyDepot": {
				APIName:          "archiveLegacyDepot",
				DisplayName:      "Archive Legacy Depot",
				Status:           spec.StatusDeprecated,
				DeprecatedReason: "Use retireWarehouse",
				SunsetAt:         "2027-11-01T00:00:00Z",
				ParamOrder:       []string{"depot"},
				Parameters: map[string]*spec.ActionParam{
					"depot": {APIName: "depot", Type: spec.ParamType{Kind: spec.KindObjectRef, ObjectType: "LegacyDepot"}, Required: true},
				},
			},
		},
		FunctionTypes: map[string]*spec.FunctionType{
			"legacyScore": {
				APIName:          "legacyScore",
				DisplayName:      "Legacy Score",
				Status:           spec.StatusDeprecated,
				DeprecatedReason: "Use fleetScore",
				SunsetAt:         "2027-12-01T00:00:00Z",
				ParamOrder:       []string{"id"},
				Parameters: map[string]*spec.FunctionParam{
					"id": {APIName: "id", Type: spec.FunctionDataType{Kind: spec.FKindValue, Value: spec.TypeRef{Base: spec.TString}}, Required: true},
				},
				Output: spec.FunctionOutput{Type: spec.FunctionDataType{Kind: spec.FKindValue, Value: spec.TypeRef{Base: spec.TDouble}}},
			},
		},
	}

	opts := Options{AppID: "fleet-portal"}

	// 1. TypeScript
	tsOut, err := TypeScript(ont, opts)
	if err != nil {
		t.Fatalf("TypeScript: %v", err)
	}
	tsStr := string(tsOut)
	for _, want := range []string{
		`export const DEFAULT_CLIENT_ID = "osdk/ts/fleet-portal";`,
		`"X-Onto-Client"`,
		`clientId?: string;`,
		`@deprecated Replaced by Warehouse (replaced by Warehouse) [sunset: 2027-09-01T00:00:00Z]`,
		`@deprecated Use id instead (replaced by id) [sunset: 2027-06-01T00:00:00Z]`,
		`@deprecated Use Site interface (replaced by Site) [sunset: 2027-10-01T00:00:00Z]`,
		`@deprecated Link "legacyDepots": Direct link retiring [sunset: 2027-08-01T00:00:00Z]`,
		`@deprecated Use retireWarehouse [sunset: 2027-11-01T00:00:00Z]`,
		`@deprecated Use fleetScore [sunset: 2027-12-01T00:00:00Z]`,
	} {
		if !strings.Contains(tsStr, want) {
			t.Errorf("TypeScript SDK missing %q", want)
		}
	}

	// 2. React (both inline and ClientImportPath modes)
	for _, ropts := range []Options{opts, {AppID: "fleet-portal", ClientImportPath: "./client"}} {
		reactOut, err := React(ont, ropts)
		if err != nil {
			t.Fatalf("React(%+v): %v", ropts, err)
		}
		reactStr := string(reactOut)
		for _, want := range []string{
			`export const REACT_CLIENT_ID = "osdk/react/fleet-portal";`,
			`export function createReactClient(options: ClientOptions): OntologyClient`,
			`@deprecated Use Site interface (replaced by Site) [sunset: 2027-10-01T00:00:00Z]`,
			`@deprecated Use fleetScore [sunset: 2027-12-01T00:00:00Z]`,
			`@deprecated Use retireWarehouse [sunset: 2027-11-01T00:00:00Z]`,
		} {
			if !strings.Contains(reactStr, want) {
				t.Errorf("React SDK (import=%q) missing %q", ropts.ClientImportPath, want)
			}
		}
	}

	// 3. Python
	pyOut, err := Python(ont, opts)
	if err != nil {
		t.Fatalf("Python: %v", err)
	}
	pyStr := string(pyOut)
	for _, want := range []string{
		`DEFAULT_CLIENT_ID = "osdk/python/fleet-portal"`,
		`"X-Onto-Client": self.client_id`,
		`client_id: Optional[str] = None`,
		`Deprecated: Use Site interface (replaced by Site) [sunset: 2027-10-01T00:00:00Z]`,
		`Deprecated: Direct link retiring [sunset: 2027-08-01T00:00:00Z]`,
		`Deprecated: Use fleetScore [sunset: 2027-12-01T00:00:00Z]`,
		`Deprecated: Use retireWarehouse [sunset: 2027-11-01T00:00:00Z]`,
		`warnings.warn("legacyDepots is deprecated:`,
		`warnings.warn("LegacyFacility is deprecated:`,
		`warnings.warn("legacyScore is deprecated:`,
		`warnings.warn("archiveLegacyDepot is deprecated:`,
	} {
		if !strings.Contains(pyStr, want) {
			t.Errorf("Python SDK missing %q", want)
		}
	}

	// 4. Go
	goOut, err := Go(ont, opts)
	if err != nil {
		t.Fatalf("Go: %v", err)
	}
	goStr := string(goOut)
	for _, want := range []string{
		`DefaultClientID`,
		`"osdk/go/fleet-portal"`,
		`"X-Onto-Client"`,
		`ClientID`,
		`// Deprecated: Use Site interface (replaced by Site) [sunset: 2027-10-01T00:00:00Z]`,
		`// Deprecated: Direct link retiring [sunset: 2027-08-01T00:00:00Z]`,
		`// Deprecated: Use fleetScore [sunset: 2027-12-01T00:00:00Z]`,
		`// Deprecated: Use retireWarehouse [sunset: 2027-11-01T00:00:00Z]`,
	} {
		if !strings.Contains(goStr, want) {
			t.Errorf("Go SDK missing %q", want)
		}
	}

	// 5. Java
	javaOut, err := Java(ont, opts)
	if err != nil {
		t.Fatalf("Java: %v", err)
	}
	javaStr := string(javaOut)
	for _, want := range []string{
		`public static final String DEFAULT_CLIENT_ID = "osdk/java/fleet-portal";`,
		`merged.put("X-Onto-Client", defaultClientId);`,
		`public ClientOptions clientId(String clientId)`,
		`@deprecated Use Site interface (replaced by Site) [sunset: 2027-10-01T00:00:00Z]`,
		`@deprecated Direct link retiring [sunset: 2027-08-01T00:00:00Z]`,
		`@deprecated Use fleetScore [sunset: 2027-12-01T00:00:00Z]`,
		`@deprecated Use retireWarehouse [sunset: 2027-11-01T00:00:00Z]`,
	} {
		if !strings.Contains(javaStr, want) {
			t.Errorf("Java SDK missing %q", want)
		}
	}

	// 6. OpenAPI
	oasOut, err := OpenAPI(ont, OpenAPIOptions{}, "json")
	if err != nil {
		t.Fatalf("OpenAPI: %v", err)
	}
	oasStr := string(oasOut)
	for _, want := range []string{
		`"deprecated": true`,
		`"x-sunset-at": "2027-09-01T00:00:00Z"`,
		`"x-sunset-at": "2027-10-01T00:00:00Z"`,
		`"x-sunset-at": "2027-08-01T00:00:00Z"`,
		`"x-sunset-at": "2027-11-01T00:00:00Z"`,
		`"x-sunset-at": "2027-12-01T00:00:00Z"`,
	} {
		if !strings.Contains(oasStr, want) {
			t.Errorf("OpenAPI spec missing %q", want)
		}
	}
}
