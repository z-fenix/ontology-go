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
		"useOntologyClient(overrideScenarioId?: string, overrideBranch?: string, overridePurpose?: string)",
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
		"def with_context(self, *, scenario_id: Optional[str] = None, branch: Optional[str] = None,",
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

func TestFiveLanguageSDKParityLinkedAggAsOfSavedSetsFormulaUndoAndAgents(t *testing.T) {
	ont := loadMROCompiled(t)

	tsBytes, err := TypeScript(ont, Options{})
	if err != nil {
		t.Fatalf("TypeScript: %v", err)
	}
	tsStr := string(tsBytes)
	for _, want := range []string{
		`export type WorkOrderLinkedField = `,
		`"aircraft.baseAirport"`,
		"asOf?: string;",
		"savedObjectSets: SavedObjectSetsClient;",
		"timeseries: TimeSeriesClient;",
		"applyBatch(",
		"undoAction(actionRid: string",
		"agentUrl?: string;",
		"readonly mroCopilot: TypedAgentClient;",
		"readonly mediaSets: MediaSetsClient;",
		"upload(mediaSetId: string, req: MediaUploadRequest): Promise<MediaDocument>",
	} {
		if !strings.Contains(tsStr, want) {
			t.Errorf("TS OSDK 2.0 missing %q", want)
		}
	}

	reactBytes, err := React(ont, Options{})
	if err != nil {
		t.Fatalf("React: %v", err)
	}
	reactStr := string(reactBytes)
	for _, want := range []string{
		"export function useSavedObjectSetSearch",
		"export function useSavedObjectSetAggregate",
		"export function useTimeSeriesFormula",
		"export function useMediaSetsSearch",
		"export function useMroCopilotAgent",
	} {
		if !strings.Contains(reactStr, want) {
			t.Errorf("React OSDK 2.0 missing %q", want)
		}
	}

	pyBytes, err := Python(ont, Options{})
	if err != nil {
		t.Fatalf("Python: %v", err)
	}
	pyStr := string(pyBytes)
	for _, want := range []string{
		`WorkOrderLinkedField = Literal[`,
		`"aircraft.baseAirport"`,
		"as_of: Optional[str] = None",
		"self.saved_object_sets = SavedObjectSetsAPI(t)",
		"self.timeseries = TimeSeriesAPI(t)",
		"atomic: bool = False",
		"def undo_action(",
		"agent_url: Optional[str] = None",
		"self.mroCopilot = TypedAgentClient(t, \"mroCopilot\")",
		"def upload(self, media_set_id: str, filename: str",
	} {
		if !strings.Contains(pyStr, want) {
			t.Errorf("Python OSDK 2.0 missing %q", want)
		}
	}

	javaBytes, err := Java(ont, Options{})
	if err != nil {
		t.Fatalf("Java: %v", err)
	}
	javaStr := string(javaBytes)
	for _, want := range []string{
		"public interface WorkOrderOrderField extends Name",
		"public enum WorkOrderLinkedField implements Name, WorkOrderOrderField",
		`aircraft_baseAirport("aircraft.baseAirport")`,
		"public final SavedObjectSetApi savedObjectSets;",
		"public final TimeSeriesApi timeseries;",
		"public List<BatchItem> applyBatch(List<A> items, boolean atomic)",
		"public UndoActionResult undoAction(",
		"public ClientOptions agentUrl(String url)",
		"this.mroCopilot = new TypedAgentClient(t, \"mroCopilot\");",
		"public MediaDocument upload(String mediaSetId",
	} {
		if !strings.Contains(javaStr, want) {
			t.Errorf("Java OSDK 2.0 missing %q", want)
		}
	}

	goBytes, err := Go(ont, Options{})
	if err != nil {
		t.Fatalf("Go: %v", err)
	}
	goStr := string(goBytes)
	for _, want := range []string{
		"AircraftBaseAirport",
		`"aircraft.baseAirport"`,
		`AsOf             string`,
		"SavedObjectSets  *SavedObjectSetsClient",
		"TimeSeries       *TimeSeriesClient",
		"func (a *Action[A]) ApplyBatch(ctx context.Context, items []A, opts ...BatchOptions)",
		"func (c *Client) UndoAction(ctx context.Context, actionRID string, opts ...UndoActionOptions)",
		"AgentURL   string",
		`MroCopilot: &TypedAgentClient{t: t, APIName: "mroCopilot"}`,
		"func (c *MediaSetsClient) Upload(ctx context.Context, mediaSetID string, req MediaUploadRequest)",
	} {
		if !strings.Contains(goStr, want) {
			t.Errorf("Go OSDK 2.0 missing %q", want)
		}
	}
}

func TestFiveLanguageSDKParityCipherScheduledWritebackSecurityAndProcess(t *testing.T) {
	ont := loadMROCompiled(t)

	// 1. TypeScript
	tsBytes, err := TypeScript(ont, Options{})
	if err != nil {
		t.Fatalf("TypeScript: %v", err)
	}
	tsStr := string(tsBytes)
	for _, want := range []string{
		"export class CipherClient",
		`X-Checkpoint-Justification`,
		"justification is required for audited cipher decryption",
		"readonly cipher: CipherClient;",
		"export class ScheduledActionsClient",
		"readonly scheduledActions: ScheduledActionsClient;",
		"schedule(params: A, opts: ScheduleOptions): Promise<ActionResult>",
		"scheduledActionId?: string;",
		"writebackStatus(pk: PK",
		"batchWritebackStatus(pks: PK[]",
		"/writeback-status/batch",
		"export class SecurityClient",
		"readonly security: SecurityClient;",
		"/security/explain",
		"export class ProcessClient",
		"readonly process: ProcessClient;",
		"/process/analyze",
	} {
		if !strings.Contains(tsStr, want) {
			t.Errorf("TypeScript OSDK missing %q", want)
		}
	}

	// 2. React (both inline and external client import modes)
	for _, opts := range []Options{{}, {ClientImportPath: "./client"}} {
		reactBytes, err := React(ont, opts)
		if err != nil {
			t.Fatalf("React(%+v): %v", opts, err)
		}
		reactStr := string(reactBytes)
		for _, want := range []string{
			"export function useCipherDecrypt",
			"schedule: (params: A, opts: ScheduleOptions) => Promise<ActionResult>;",
			"client.cipher.decrypt(",
		} {
			if !strings.Contains(reactStr, want) {
				t.Errorf("React OSDK (%+v) missing %q", opts, want)
			}
		}
	}

	// 3. Python
	pyBytes, err := Python(ont, Options{})
	if err != nil {
		t.Fatalf("Python: %v", err)
	}
	pyStr := string(pyBytes)
	for _, want := range []string{
		"class CipherAPI:",
		`"X-Checkpoint-Justification"`,
		"justification is required for audited cipher decryption",
		"self.cipher = CipherAPI(t)",
		"class ScheduledActionsAPI:",
		"self.scheduled_actions = ScheduledActionsAPI(t)",
		"def schedule(self, *,",
		"scheduled_action_id: Optional[str] = None",
		"def writeback_status(self, pk: str",
		"def batch_writeback_status(self, pks: Sequence[str]",
		"/writeback-status/batch",
		"class SecurityAPI:",
		"self.security = SecurityAPI(t)",
		"/security/explain",
		"class ProcessAPI:",
		"self.process = ProcessAPI(t)",
		"/process/analyze",
	} {
		if !strings.Contains(pyStr, want) {
			t.Errorf("Python OSDK missing %q", want)
		}
	}

	// 4. Go
	goBytes, err := Go(ont, Options{})
	if err != nil {
		t.Fatalf("Go: %v", err)
	}
	goStr := string(goBytes)
	for _, want := range []string{
		"type CipherClient struct",
		`"X-Checkpoint-Justification"`,
		"justification is required for audited cipher decryption",
		"Cipher           *CipherClient",
		"type ScheduledActionsClient struct",
		"ScheduledActions *ScheduledActionsClient",
		"func (a *Action[A]) Schedule(",
		`ScheduledActionID string`,
		"func (s *ObjectSet[P]) WritebackStatus(",
		"func (s *ObjectSet[P]) BatchWritebackStatus(",
		`"/writeback-status/batch"`,
		"type SecurityClient struct",
		"Security         *SecurityClient",
		`"/security/explain"`,
		"type ProcessClient struct",
		"Process          *ProcessClient",
		`"/process/analyze"`,
	} {
		if !strings.Contains(goStr, want) {
			t.Errorf("Go OSDK missing %q", want)
		}
	}

	// 5. Java
	javaBytes, err := Java(ont, Options{})
	if err != nil {
		t.Fatalf("Java: %v", err)
	}
	javaStr := string(javaBytes)
	for _, want := range []string{
		"public static final class CipherApi",
		`"X-Checkpoint-Justification"`,
		"justification is required for audited cipher decryption",
		"public final CipherApi cipher;",
		"public CipherApi cipher()",
		"public static final class ScheduledActionApi",
		"public final ScheduledActionApi scheduledActions;",
		"public ActionResult schedule(A params, String scheduledAt, String idempotencyKey)",
		"String scheduledActionId",
		"public ObjectWritebackStatus writebackStatus(String pk)",
		"public BatchWritebackStatusResult batchWritebackStatus(List<String> pks)",
		`"/writeback-status/batch"`,
		"public static final class SecurityApi",
		"public final SecurityApi security;",
		`"/security/explain"`,
		"public static final class ProcessApi",
		"public final ProcessApi process;",
		`"/process/analyze"`,
	} {
		if !strings.Contains(javaStr, want) {
			t.Errorf("Java OSDK missing %q", want)
		}
	}
}
