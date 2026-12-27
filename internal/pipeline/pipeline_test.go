package pipeline

import (
	"context"
	"os"
	"reflect"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5/pgtype"

	_ "github.com/acme/ontology/internal/expr"
	"github.com/acme/ontology/internal/spec"
	"github.com/acme/ontology/internal/tenant"
)

func loadExampleOntology(t *testing.T) *spec.CompiledOntology {
	t.Helper()
	files, ld := spec.LoadFS(os.DirFS("../../examples/ontology"), "examples/ontology")
	ont, cd := spec.Compile(files)
	if d := append(ld, cd...); d.HasErrors(false) {
		t.Fatalf("compile example ontology: %v", d.Codes())
	}
	return ont
}

func TestValidateAndSortDAGDetectsCyclesAndBadIdentifiers(t *testing.T) {
	ont := loadExampleOntology(t)

	// Cyclic DAG must fail.
	cyclic := &PipelineDefinition{
		APIName: "cyclicPipe",
		Nodes: []PipelineNode{
			{ID: "n1", Kind: NodeFilter, Config: NodeConfig{Field: "status", Op: "eq", Value: "OPEN"}},
			{ID: "n2", Kind: NodeFilter, Config: NodeConfig{Field: "status", Op: "eq", Value: "OPEN"}},
		},
		Edges: []PipelineEdge{
			{ID: "e1", Source: "n1", Target: "n2"},
			{ID: "e2", Source: "n2", Target: "n1"},
		},
	}
	if _, err := ValidateAndSortDAG(cyclic, ont); err == nil || !strings.Contains(err.Error(), "cycle") {
		t.Fatalf("expected cycle error, got %v", err)
	}

	// SQL injection attempt in field name must fail.
	badCol := &PipelineDefinition{
		APIName: "badCol",
		Nodes: []PipelineNode{
			{ID: "src", Kind: NodeSource, Config: NodeConfig{SourceKind: "OBJECT_TYPE", ObjectType: "Aircraft"}},
			{ID: "flt", Kind: NodeFilter, Config: NodeConfig{Field: "status; DROP TABLE users;--", Op: "eq", Value: "ACTIVE"}},
		},
		Edges: []PipelineEdge{{ID: "e1", Source: "src", Target: "flt"}},
	}
	if _, err := ValidateAndSortDAG(badCol, ont); err == nil {
		t.Fatal("expected invalid field error")
	}

	// Disallowed schema in PG_TABLE must fail.
	badTbl := &PipelineDefinition{
		APIName: "badTbl",
		Nodes: []PipelineNode{
			{ID: "src", Kind: NodeSource, Config: NodeConfig{SourceKind: "PG_TABLE", TableName: "pg_catalog.pg_shadow"}},
		},
	}
	if _, err := ValidateAndSortDAG(badTbl, ont); err == nil {
		t.Fatal("expected pg_catalog PG_TABLE rejection")
	}
}

func TestCompileMultiSourceJoinFilterDeriveWithWatermark(t *testing.T) {
	ont := loadExampleOntology(t)
	def := &PipelineDefinition{
		APIName:          "fleetMaintenanceEnrichment",
		Ontology:         "mro",
		TargetObjectType: "WorkOrder",
		WatermarkColumn:  "dueAt",
		WatermarkValue:   "2026-01-01T00:00:00Z",
		Nodes: []PipelineNode{
			{ID: "src_wo", Kind: NodeSource, Label: "WorkOrders", Config: NodeConfig{SourceKind: "OBJECT_TYPE", ObjectType: "WorkOrder"}},
			{ID: "src_ac", Kind: NodeSource, Label: "Aircraft", Config: NodeConfig{SourceKind: "OBJECT_TYPE", ObjectType: "Aircraft"}},
			{
				ID: "join_fleet", Kind: NodeJoin, Label: "Join Aircraft",
				Config: NodeConfig{JoinType: "LEFT", LeftNodeID: "src_wo", RightNodeID: "src_ac", LeftKey: "tailNumber", RightKey: "tailNumber", RightPrefix: "ac_"},
			},
			{ID: "flt_open", Kind: NodeFilter, Label: "Open Only", Config: NodeConfig{Field: "status", Op: "eq", Value: "OPEN"}},
			{
				ID: "drv_score", Kind: NodeDerive, Label: "Risk Score",
				Config: NodeConfig{Expressions: []DeriveExpr{
					{OutputField: "priorityWeighted", Op: "MUL", LeftField: "priority", Literal: "10"},
					{OutputField: "tagSummary", Op: "CONCAT", LeftField: "tailNumber", RightField: "summary", Literal: " - "},
				}},
			},
			{ID: "out_wo", Kind: NodeOutput, Label: "Write WorkOrder", Config: NodeConfig{TargetObjectType: "WorkOrder", PKField: "workOrderId"}},
		},
		Edges: []PipelineEdge{
			{ID: "e1", Source: "src_wo", Target: "join_fleet"},
			{ID: "e2", Source: "src_ac", Target: "join_fleet"},
			{ID: "e3", Source: "join_fleet", Target: "flt_open"},
			{ID: "e4", Source: "flt_open", Target: "drv_score"},
			{ID: "e5", Source: "drv_score", Target: "out_wo"},
		},
	}

	dag, err := ValidateAndSortDAG(def, ont)
	if err != nil {
		t.Fatalf("ValidateAndSortDAG failed: %v", err)
	}
	cs, err := CompileCTE(dag, ont, Watermark{Value: def.WatermarkValue})
	if err != nil {
		t.Fatalf("CompileCTE failed: %v", err)
	}
	for _, want := range []string{
		"WITH",
		`"cte_src_wo" AS`,
		`"cte_src_ac" AS`,
		"LEFT JOIN",
		`CAST(l."tailNumber" AS TEXT) = CAST(r."tailNumber" AS TEXT)`,
		`CAST("status" AS TEXT) = $`,
		`AS "priorityWeighted"`,
		`AS "tagSummary"`,
		`SELECT * FROM "cte_out_wo"`,
	} {
		if !strings.Contains(cs.SQL, want) {
			t.Errorf("compiled CTE SQL lacks %q:\n%s", want, cs.SQL)
		}
	}
	if len(cs.Args) < 3 {
		t.Fatalf("expected parameterized args (watermark + filter + derive), got %d", len(cs.Args))
	}
}

func TestExpectationsPoliciesWarnQuarantineFailAndReplay(t *testing.T) {
	ont := loadExampleOntology(t)
	minP, maxP := 1.0, 5.0
	def := &PipelineDefinition{
		ID:               "pipe_test_1",
		Ontology:         "mro",
		APIName:          "workOrderQualityGate",
		TargetObjectType: "WorkOrder",
		Nodes: []PipelineNode{
			{ID: "src", Kind: NodeSource, Config: NodeConfig{SourceKind: "INLINE"}},
			{
				ID: "exp", Kind: NodeExpectations, Label: "Quality Gate",
				Config: NodeConfig{Rules: []QualityRule{
					{Name: "pk_not_null", Kind: RuleNotNull, Field: "workOrderId", Severity: SeverityQuarantine},
					{Name: "pk_unique", Kind: RuleUnique, Field: "workOrderId", Severity: SeverityQuarantine},
					{Name: "priority_range", Kind: RuleRange, Field: "priority", Min: &minP, Max: &maxP, Severity: SeverityQuarantine},
					{Name: "status_enum", Kind: RuleEnum, Field: "status", AllowedValues: []string{"OPEN", "IN_PROGRESS", "DONE"}, Severity: SeverityWarn},
					{Name: "tail_ref", Kind: RuleRefIntegrity, Field: "tailNumber", RefObjectType: "Aircraft", Severity: SeverityQuarantine},
				}},
			},
			{ID: "out", Kind: NodeOutput, Config: NodeConfig{TargetObjectType: "WorkOrder", PKField: "workOrderId"}},
		},
		Edges: []PipelineEdge{
			{ID: "e1", Source: "src", Target: "exp"},
			{ID: "e2", Source: "exp", Target: "out"},
		},
	}

	dag, err := ValidateAndSortDAG(def, ont)
	if err != nil {
		t.Fatal(err)
	}
	rows := []map[string]any{
		{"workOrderId": "WO-1", "priority": 3, "status": "OPEN", "tailNumber": "9V-SKA"},       // valid
		{"workOrderId": "WO-2", "priority": 4, "status": "LEGACY", "tailNumber": "9V-SKA"},     // WARN only -> passes
		{"workOrderId": "WO-3", "priority": 99, "status": "OPEN", "tailNumber": "9V-SKA"},      // QUARANTINE (range)
		{"workOrderId": "WO-4", "priority": 2, "status": "OPEN", "tailNumber": "MISSING-TAIL"}, // QUARANTINE (ref)
		{"workOrderId": "WO-1", "priority": 2, "status": "OPEN", "tailNumber": "9V-SKA"},       // QUARANTINE (unique)
	}
	refCheck := func(_ context.Context, _ string, _ []string) (map[string]bool, error) {
		return map[string]bool{"9V-SKA": true}, nil
	}
	qo, err := EvaluateExpectations(context.Background(), dag, rows, "run-1", refCheck)
	if err != nil {
		t.Fatal(err)
	}
	if qo.Report.Blocked {
		t.Fatal("QUARANTINE/WARN policies must not block batch")
	}
	if len(qo.ValidRows) != 2 || qo.Report.WarningRows != 1 || len(qo.QuarantineRows) != 3 {
		t.Fatalf("unexpected quality outcome: valid=%d warn=%d quar=%d", len(qo.ValidRows), qo.Report.WarningRows, len(qo.QuarantineRows))
	}

	// FAIL severity must block the entire batch.
	defFail := *def
	defFail.Nodes = append([]PipelineNode(nil), def.Nodes...)
	defFail.Nodes[1].Config.Rules = []QualityRule{
		{Name: "strict_priority", Kind: RuleRange, Field: "priority", Min: &minP, Max: &maxP, Severity: SeverityFail},
	}
	dagFail, _ := ValidateAndSortDAG(&defFail, ont)
	qoFail, err := EvaluateExpectations(context.Background(), dagFail, rows, "run-2", refCheck)
	if err != nil {
		t.Fatal(err)
	}
	if !qoFail.Report.Blocked || qoFail.Report.BlockingErrors != 1 {
		t.Fatalf("expected FAIL rule to block batch, got %+v", qoFail.Report)
	}

	// Verify quarantine persistence + tenant isolation + replay re-validation in MemoryStore.
	mem := NewMemoryStore()
	ctxA := tenant.WithOrg(context.Background(), "tenant_a")
	ctxB := tenant.WithOrg(context.Background(), "tenant_b")
	savedDef, err := mem.UpsertDefinition(ctxA, *def)
	if err != nil {
		t.Fatal(err)
	}
	qrow := qo.QuarantineRows[0] // WO-3 with priority=99
	qrow.PipelineID = savedDef.ID
	if err := mem.InsertQuarantineRows(ctxA, []QuarantineRow{qrow}); err != nil {
		t.Fatal(err)
	}
	if listB, _ := mem.ListQuarantineRows(ctxB, "mro", "", "", 50); len(listB) != 0 {
		t.Fatalf("expected tenant_b isolation to return 0 rows, got %d", len(listB))
	}

	exec := &Executor{Store: mem, RefChecker: refCheck}
	// Still-invalid patch (priority=88) must be rejected by quality gate on replay!
	if _, err := exec.ReplayQuarantineRow(ctxA, ont, "mro", qrow.ID, map[string]any{"priority": 88}, "alice"); err == nil || !strings.Contains(err.Error(), "QUALITY_GATE_FAILED") {
		t.Fatalf("expected replay quality gate failure, got %v", err)
	}
	// Valid patch (priority=4, tailNumber check skipped when Objects==nil) succeeds and transitions to REPLAYED.
	replayed, err := exec.ReplayQuarantineRow(ctxA, ont, "mro", qrow.ID, map[string]any{"priority": 4}, "alice")
	if err != nil {
		t.Fatalf("expected valid replay to succeed, got %v", err)
	}
	if replayed.Status != "REPLAYED" || replayed.ReplayedBy != "alice" {
		t.Fatalf("unexpected replayed row state: %+v", replayed)
	}
}

func TestValidateWriteModeAndSchedule(t *testing.T) {
	ont := loadExampleOntology(t)
	validate := func(writeMode, cron string) error {
		_, err := ValidateAndSortDAG(&PipelineDefinition{
			APIName: "parts", ScheduleCron: cron,
			Nodes: []PipelineNode{
				{ID: "src", Kind: NodeSource, Config: NodeConfig{SourceKind: "INLINE"}},
				{ID: "out", Kind: NodeOutput, Config: NodeConfig{TargetObjectType: "Part", WriteMode: writeMode}},
			},
			Edges: []PipelineEdge{{ID: "e1", Source: "src", Target: "out"}},
		}, ont)
		return err
	}
	for _, ok := range [][2]string{{"", ""}, {"UPSERT", "*/5 * * * *"}, {"APPEND_ONLY", "0 2 * * 1-5"}} {
		if err := validate(ok[0], ok[1]); err != nil {
			t.Errorf("writeMode %q, scheduleCron %q: %v", ok[0], ok[1], err)
		}
	}
	for _, bad := range [][2]string{{"REPLACE", ""}, {"", "hourly"}, {"", "0 0 2 * * *"}, {"", "61 * * * *"}, {"", "@every 1m"}} {
		if err := validate(bad[0], bad[1]); err == nil {
			t.Errorf("writeMode %q, scheduleCron %q must be rejected", bad[0], bad[1])
		}
	}
}

func TestIntegerKeysKeepTheirDigits(t *testing.T) {
	for _, v := range []any{normalizeDBValue(int64(9007199254740993)), normalizeDBValue(int32(1234567)), float64(1234567)} {
		if got := nonEmptyStr(v); strings.ContainsAny(got, ".e") || !strings.HasSuffix(got, "3") && got != "1234567" {
			t.Errorf("key %v (%T) became %q", v, v, got)
		}
	}
}

func TestLongDecimalsKeepTheirDigits(t *testing.T) {
	var n pgtype.Numeric
	if err := n.Scan("12345678901234567890.123456"); err != nil {
		t.Fatal(err)
	}
	if got := nonEmptyStr(normalizeDBValue(n)); got != "12345678901234567890.123456" {
		t.Errorf("decimal = %s, want every digit", got)
	}
}

func TestWatermarkLookbackIsValidated(t *testing.T) {
	ont := loadExampleOntology(t)
	for _, tc := range []struct{ column, lookback, want string }{
		{"seq", "", ""}, {"seq", "1000", ""}, {"seq", "0.5", ""}, {"seq", " 24h ", ""}, {"seq", "7d", ""}, {"", "0", ""},
		{"", "24h", "needs a watermarkColumn"},
		{"seq", "-5", "neither"}, {"seq", "1 day", "neither"}, {"seq", "1h30m", "neither"}, {"seq", "5; DROP TABLE x", "neither"},
	} {
		_, err := ValidateAndSortDAG(&PipelineDefinition{APIName: "p", WatermarkColumn: tc.column, WatermarkLookback: tc.lookback,
			Nodes: []PipelineNode{{ID: "src", Kind: NodeSource, Config: NodeConfig{SourceKind: "PG_TABLE", TableName: "staging.parts"}}}}, ont)
		if tc.want == "" && err != nil || tc.want != "" && (err == nil || !strings.Contains(err.Error(), tc.want)) {
			t.Errorf("column %q, look-back %q: %v, want %q", tc.column, tc.lookback, err, tc.want)
		}
	}
}

func TestArraysAndStructsAreReadFromTheirJSONText(t *testing.T) {
	array := &spec.Property{APIName: "parts", Type: spec.TypeRef{Base: spec.TArray, Elem: &spec.TypeRef{Base: spec.TString}}}
	structure := &spec.Property{APIName: "size", Type: spec.TypeRef{Base: spec.TStruct}}
	text := &spec.Property{APIName: "note", Type: spec.TypeRef{Base: spec.TString}}
	for _, tc := range []struct {
		property *spec.Property
		value    any
		want     any
	}{
		{array, `["a","b c"]`, []any{"a", "b c"}},
		{array, `[]`, []any{}},
		{array, []any{"a"}, []any{"a"}},
		{array, `a, b`, `a, b`},
		{array, `null`, `null`},
		{array, nil, nil},
		{structure, `{"width":2}`, map[string]any{"width": 2.0}},
		{structure, `wide`, `wide`},
		{text, `["a","b c"]`, `["a","b c"]`},
	} {
		if got := coercePropValue(tc.property, tc.value); !reflect.DeepEqual(got, tc.want) {
			t.Errorf("%s of %#v = %#v; want %#v", tc.property.APIName, tc.value, got, tc.want)
		}
	}
}
