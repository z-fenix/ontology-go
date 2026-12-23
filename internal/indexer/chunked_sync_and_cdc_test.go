package indexer

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pglogrepl"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/acme/ontology/internal/objstore"
	"github.com/acme/ontology/internal/spec"
)

func TestPGOutputDecodeRowAndPK(t *testing.T) {
	ot := &spec.ObjectType{
		APIName:       "WorkOrder",
		PrimaryKey:    "workOrderId",
		PropertyOrder: []string{"workOrderId", "summary", "priority", "estimatedCost", "active", "dueAt", "tags"},
		Properties: map[string]*spec.Property{
			"workOrderId":   {APIName: "workOrderId", Type: spec.TypeRef{Base: spec.TString}},
			"summary":       {APIName: "summary", Type: spec.TypeRef{Base: spec.TString}},
			"priority":      {APIName: "priority", Type: spec.TypeRef{Base: spec.TInteger}},
			"estimatedCost": {APIName: "estimatedCost", Type: spec.TypeRef{Base: spec.TDecimal}},
			"active":        {APIName: "active", Type: spec.TypeRef{Base: spec.TBoolean}},
			"dueAt":         {APIName: "dueAt", Type: spec.TypeRef{Base: spec.TTimestamp}},
			"tags":          {APIName: "tags", Type: spec.TypeRef{Base: spec.TArray}},
		},
		Datasource: &spec.Datasource{
			Connector:       "mro_db",
			Table:           "public.work_orders",
			TimestampColumn: "updated_at",
			ColumnMapping: map[string]string{
				"workOrderId":   "work_order_id",
				"estimatedCost": "estimated_cost",
				"dueAt":         "due_at",
			},
		},
	}
	plan, err := planFor(ot)
	if err != nil {
		t.Fatal(err)
	}
	rel := &pglogrepl.RelationMessage{
		RelationID:   42,
		Namespace:    "public",
		RelationName: "work_orders",
		Columns: []*pglogrepl.RelationMessageColumn{
			{Name: "work_order_id", Flags: 1},
			{Name: "summary"},
			{Name: "priority"},
			{Name: "estimated_cost"},
			{Name: "active"},
			{Name: "due_at"},
			{Name: "tags"},
			{Name: "updated_at"},
		},
	}
	if !pgRelationMatchesTable(rel, "work_orders") || !pgRelationMatchesTable(rel, "public.work_orders") {
		t.Fatal("expected relation to match public.work_orders")
	}

	commitTS := time.Date(2026, 12, 22, 10, 0, 0, 0, time.UTC)
	tuple := &pglogrepl.TupleData{
		ColumnNum: 8,
		Columns: []*pglogrepl.TupleDataColumn{
			{DataType: pglogrepl.TupleDataTypeText, Data: []byte("WO-101")},
			{DataType: pglogrepl.TupleDataTypeToast}, // unchanged TOAST must be omitted
			{DataType: pglogrepl.TupleDataTypeText, Data: []byte("2")},
			{DataType: pglogrepl.TupleDataTypeText, Data: []byte("450.25")},
			{DataType: pglogrepl.TupleDataTypeText, Data: []byte("t")},
			{DataType: pglogrepl.TupleDataTypeText, Data: []byte("2026-12-22 14:30:00.5+00")},
			{DataType: pglogrepl.TupleDataTypeNull},
			{DataType: pglogrepl.TupleDataTypeText, Data: []byte("2026-12-22 12:00:00+00")},
		},
	}

	row, err := decodePGOutputRow(rel, plan, tuple, commitTS)
	if err != nil {
		t.Fatalf("decodePGOutputRow failed: %v", err)
	}
	if row.PK != "WO-101" {
		t.Fatalf("PK = %q, want WO-101", row.PK)
	}
	if _, hasSummary := row.Props["summary"]; hasSummary {
		t.Fatalf("unchanged TOAST column should be omitted from Props, got %v", row.Props)
	}
	if row.Props["priority"] != int64(2) || row.Props["estimatedCost"] != "450.25" || row.Props["active"] != true {
		t.Fatalf("unexpected decoded scalar props: %+v", row.Props)
	}
	if v, ok := row.Props["tags"]; !ok || v != nil {
		t.Fatalf("NULL column should explicitly map to nil, got ok=%v v=%v", ok, v)
	}
	wantTS := time.Date(2026, 12, 22, 12, 0, 0, 0, time.UTC)
	if !row.TS.Equal(wantTS) {
		t.Fatalf("TS = %v, want %v", row.TS, wantTS)
	}

	// Delete tuple with REPLICA IDENTITY DEFAULT only carries key column + nulls.
	delTuple := &pglogrepl.TupleData{
		ColumnNum: 8,
		Columns: []*pglogrepl.TupleDataColumn{
			{DataType: pglogrepl.TupleDataTypeText, Data: []byte("WO-101")},
			{DataType: pglogrepl.TupleDataTypeNull},
			{DataType: pglogrepl.TupleDataTypeNull},
			{DataType: pglogrepl.TupleDataTypeNull},
			{DataType: pglogrepl.TupleDataTypeNull},
			{DataType: pglogrepl.TupleDataTypeNull},
			{DataType: pglogrepl.TupleDataTypeNull},
			{DataType: pglogrepl.TupleDataTypeNull},
		},
	}
	delPK, err := decodePGOutputPK(rel, plan, delTuple)
	if err != nil || delPK != "WO-101" {
		t.Fatalf("decodePGOutputPK = %q, %v; want WO-101", delPK, err)
	}
}

func TestDefaultPGReplicationIdent(t *testing.T) {
	short := defaultPGReplicationIdent("onto_slot", "default_mro_object:Aircraft")
	if short != "onto_slot_default_mro_object_aircraft" {
		t.Fatalf("short ident = %q", short)
	}
	longA := defaultPGReplicationIdent("onto_slot", strings.Repeat("tenant_alpha_very_long_ontology_", 4)+"source_a")
	longB := defaultPGReplicationIdent("onto_slot", strings.Repeat("tenant_alpha_very_long_ontology_", 4)+"source_b")
	if len(longA) > 63 || len(longB) > 63 {
		t.Fatalf("ident exceeds 63 bytes: %d, %d", len(longA), len(longB))
	}
	if longA == longB {
		t.Fatalf("truncated idents must remain distinct: %q", longA)
	}
}

type stubWalLevelQuerier struct {
	walLevel string
	queryErr error
}

type stubSingleStringRows struct {
	val  string
	done bool
}

func (r *stubSingleStringRows) Close()                                       {}
func (r *stubSingleStringRows) Err() error                                   { return nil }
func (r *stubSingleStringRows) CommandTag() pgconn.CommandTag                { return pgconn.CommandTag{} }
func (r *stubSingleStringRows) FieldDescriptions() []pgconn.FieldDescription { return nil }
func (r *stubSingleStringRows) Next() bool {
	if r.done {
		return false
	}
	r.done = true
	return true
}
func (r *stubSingleStringRows) Scan(dest ...any) error {
	if len(dest) == 1 {
		if ptr, ok := dest[0].(*string); ok {
			*ptr = r.val
		}
	}
	return nil
}
func (r *stubSingleStringRows) Values() ([]any, error) { return []any{r.val}, nil }
func (r *stubSingleStringRows) RawValues() [][]byte    { return [][]byte{[]byte(r.val)} }
func (r *stubSingleStringRows) Conn() *pgx.Conn        { return nil }

func (q stubWalLevelQuerier) Query(_ context.Context, _ string, _ ...any) (pgx.Rows, error) {
	if q.queryErr != nil {
		return nil, q.queryErr
	}
	return &stubSingleStringRows{val: q.walLevel}, nil
}

func (q stubWalLevelQuerier) Exec(_ context.Context, _ string, _ ...any) (pgconn.CommandTag, error) {
	return pgconn.CommandTag{}, nil
}

func TestCheckPostgresLogicalWalLevel(t *testing.T) {
	if err := checkPostgresLogicalWalLevel(context.Background(), stubWalLevelQuerier{walLevel: "logical"}); err != nil {
		t.Fatalf("expected logical to pass, got %v", err)
	}
	err := checkPostgresLogicalWalLevel(context.Background(), stubWalLevelQuerier{walLevel: "replica"})
	if !errors.Is(err, ErrLogicalReplicationDisabled) {
		t.Fatalf("expected ErrLogicalReplicationDisabled for replica, got %v", err)
	}
}

type nonPostgresRowSource struct{}

func (nonPostgresRowSource) ReadChanges(context.Context, *sourcePlan, *time.Time, string, int) ([]objstore.SourceRow, error) {
	return nil, nil
}
func (nonPostgresRowSource) ReadPage(context.Context, *sourcePlan, string, int) ([]objstore.SourceRow, error) {
	return nil, nil
}
func (nonPostgresRowSource) ReadLinks(context.Context, *linkPlan) ([]objstore.LinkRow, error) {
	return nil, nil
}

func TestSyncLogicalReplicationRejectsNonPostgresSource(t *testing.T) {
	ix := &Indexer{}
	_, _, err := ix.syncLogicalReplication(context.Background(), &spec.CompiledOntology{APIName: "mro"}, &sourcePlan{ds: &spec.Datasource{}}, nonPostgresRowSource{}, "object:Aircraft", cursor{}, false, true)
	if err == nil || !strings.Contains(err.Error(), "PostgreSQL") {
		t.Fatalf("expected PostgreSQL source error, got %v", err)
	}
}

func TestPostgresSourcePointerComparableAndUnwrapped(t *testing.T) {
	var a RowSource = &PostgresSource{DSN: "postgres://example/a"}
	var b RowSource = &PostgresSource{DSN: "postgres://example/a"}
	if a != a {
		t.Fatalf("expected identical *PostgresSource RowSource interfaces to compare equal")
	}
	if a == b {
		t.Fatalf("expected distinct *PostgresSource RowSource instances to compare unequal")
	}
	if got, ok := asPostgresSource(a); !ok || got.DSN != "postgres://example/a" {
		t.Fatalf("asPostgresSource(*PostgresSource) = (%+v, %v)", got, ok)
	}
	if got, ok := asPostgresSource(PostgresSource{DSN: "postgres://example/b"}); !ok || got.DSN != "postgres://example/b" {
		t.Fatalf("asPostgresSource(PostgresSource) = (%+v, %v)", got, ok)
	}
	var nilPtr *PostgresSource
	if _, ok := asPostgresSource(nilPtr); ok {
		t.Fatalf("expected nil *PostgresSource not to match")
	}
}
