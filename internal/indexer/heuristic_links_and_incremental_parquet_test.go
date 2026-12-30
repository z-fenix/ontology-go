package indexer

import (
	"bytes"
	"os"
	"path/filepath"
	"testing"

	"github.com/parquet-go/parquet-go"

	"github.com/acme/ontology/internal/spec"
)

func TestHeuristicLinkInferenceAcrossRelationalAndParquetTables(t *testing.T) {
	tables := []DiscoveredTable{
		{
			Table:             "public.customers",
			Name:              "customers",
			PrimaryKeyColumns: []string{"id"},
			Columns: []DiscoveredColumn{
				{Name: "id", SourceType: "text", IsPrimaryKey: true},
				{Name: "name", SourceType: "text"},
			},
		},
		{
			Table:             "public.orders",
			Name:              "orders",
			PrimaryKeyColumns: []string{"order_id"},
			Columns: []DiscoveredColumn{
				{Name: "order_id", SourceType: "text", IsPrimaryKey: true},
				{Name: "customer_id", SourceType: "text"},
				{Name: "bad_type_customer_id", SourceType: "integer"},
				{Name: "order_id_dup", SourceType: "text"},
			},
		},
	}

	rep := FinalizeDiscoveryReport("erp", "postgres", tables, 100, false)
	if len(rep.SuggestedLinks) != 0 {
		t.Fatalf("without inferHeuristicLinks expected 0 links, got %d", len(rep.SuggestedLinks))
	}
	AppendHeuristicSuggestedLinks(rep)
	if len(rep.SuggestedLinks) != 1 {
		t.Fatalf("expected 1 HEURISTIC_NAMING link (orders.customer_id -> customers.id), got %d: %#v", len(rep.SuggestedLinks), rep.SuggestedLinks)
	}
	lk := rep.SuggestedLinks[0]
	if lk.InferenceSource != "HEURISTIC_NAMING" || lk.Confidence <= 0 || lk.FromObjectType != "Orders" || lk.ToObjectType != "Customers" || lk.ForeignKeyColumn != "customer_id" {
		t.Fatalf("unexpected heuristic link: %#v", lk)
	}

	// Declared FK retains confidence=1.0 and is NOT duplicated by heuristic pass.
	tables[1].ForeignKeys = []DiscoveredForeignKey{{
		Column:           "customer_id",
		ReferencedTable:  "public.customers",
		ReferencedColumn: "id",
	}}
	repFK := FinalizeDiscoveryReport("erp", "postgres", tables, 100, false)
	AppendHeuristicSuggestedLinks(repFK)
	if len(repFK.SuggestedLinks) != 1 || repFK.SuggestedLinks[0].InferenceSource != "DECLARED_FK" || repFK.SuggestedLinks[0].Confidence != 1.0 {
		t.Fatalf("expected single DECLARED_FK link with confidence 1.0, got %#v", repFK.SuggestedLinks)
	}
}

type sampleParquetOrder struct {
	OrderID string `parquet:"order_id"`
	Title   string `parquet:"title"`
}

func writeIncrementalParquetFixture(t *testing.T, path string, rows []sampleParquetOrder) {
	t.Helper()
	var buf bytes.Buffer
	w := parquet.NewGenericWriter[sampleParquetOrder](&buf)
	if _, err := w.Write(rows); err != nil {
		t.Fatalf("write parquet: %v", err)
	}
	if err := w.Close(); err != nil {
		t.Fatalf("close parquet: %v", err)
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatalf("mkdir: %v", err)
	}
	if err := os.WriteFile(path, buf.Bytes(), 0o644); err != nil {
		t.Fatalf("write file: %v", err)
	}
}

func TestParquetFileFingerprintFollowsContentAndMapping(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "orders", "part-001.parquet")
	writeIncrementalParquetFixture(t, path, []sampleParquetOrder{{OrderID: "O-1", Title: "Alpha"}, {OrderID: "O-2", Title: "Beta"}})
	writeIncrementalParquetFixture(t, filepath.Join(dir, "orders_archive", "part-001.parquet"), []sampleParquetOrder{{OrderID: "O-9"}})

	ot := &spec.ObjectType{
		APIName:       "Order",
		PrimaryKey:    "orderId",
		PropertyOrder: []string{"orderId", "title"},
		Properties: map[string]*spec.Property{
			"orderId": {APIName: "orderId", Type: spec.TypeRef{Base: spec.TString}},
			"title":   {APIName: "title", Type: spec.TypeRef{Base: spec.TString}},
		},
	}
	src := &ParquetSource{Storage: LocalParquetDir{Root: dir}}
	fingerprint := func(titleColumn string) string {
		t.Helper()
		plan, err := planForDatasource(ot, &spec.Datasource{Connector: "lake", Table: "orders",
			ColumnMapping: map[string]string{"orderId": "order_id", "title": titleColumn}}, 0)
		if err != nil {
			t.Fatal(err)
		}
		set, err := src.openFiles(t.Context(), plan)
		if err != nil {
			t.Fatal(err)
		}
		if len(set.files) != 1 || set.files[0].key != "orders/part-001.parquet" {
			t.Fatalf("files = %+v, want orders/part-001.parquet", set.files)
		}
		return set.files[0].fingerprint
	}
	first := fingerprint("title")
	if again := fingerprint("title"); again != first {
		t.Error("the fingerprint of an unchanged file has changed")
	}
	if fingerprint("subtitle") == first {
		t.Error("the fingerprint does not change with the mapping of the columns")
	}
	writeIncrementalParquetFixture(t, path, []sampleParquetOrder{{OrderID: "O-1", Title: "Alpha"}, {OrderID: "O-2", Title: "Zeta"}})
	if fingerprint("title") == first {
		t.Error("the fingerprint does not change with the content")
	}
}
