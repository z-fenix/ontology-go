package indexer

import (
	"bytes"
	"context"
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

func TestParquetReadIncrementalFilesSkipsUnchangedManifestEntries(t *testing.T) {
	dir := t.TempDir()
	writeIncrementalParquetFixture(t, filepath.Join(dir, "orders", "part-001.parquet"), []sampleParquetOrder{
		{OrderID: "O-1", Title: "Alpha"},
		{OrderID: "O-2", Title: "Beta"},
	})

	ot := &spec.ObjectType{
		APIName:       "Order",
		PrimaryKey:    "orderId",
		PropertyOrder: []string{"orderId", "title"},
		Properties: map[string]*spec.Property{
			"orderId": {APIName: "orderId", Type: spec.TypeRef{Base: spec.TString}},
			"title":   {APIName: "title", Type: spec.TypeRef{Base: spec.TString}},
		},
	}
	ds := &spec.Datasource{
		Connector: "lake",
		Table:     "orders",
		SyncMode:  spec.DatasourceSyncModeIncrementalFiles,
		ColumnMapping: map[string]string{
			"orderId": "order_id",
			"title":   "title",
		},
	}
	plan, err := planForDatasource(ot, ds, 0)
	if err != nil {
		t.Fatalf("planForDatasource: %v", err)
	}

	src := &ParquetSource{Storage: LocalParquetDir{Root: dir}}
	manifest := map[string]SyncedFileEntry{}

	// First pass: reads part-001.parquet (2 rows, 0 skipped).
	rows1, synced1, skipped1, err := src.ReadIncrementalFiles(context.Background(), plan, manifest)
	if err != nil {
		t.Fatalf("ReadIncrementalFiles pass 1: %v", err)
	}
	if len(rows1) != 2 || len(synced1) != 1 || skipped1 != 0 {
		t.Fatalf("pass 1 got rows=%d synced=%d skipped=%d, want 2/1/0", len(rows1), len(synced1), skipped1)
	}
	for _, e := range synced1 {
		manifest[e.FileKey] = e
	}

	// Second pass with new partition part-002.parquet: skips part-001.parquet (O(delta files)), ingests only part-002!
	writeIncrementalParquetFixture(t, filepath.Join(dir, "orders", "part-002.parquet"), []sampleParquetOrder{
		{OrderID: "O-3", Title: "Gamma"},
	})
	rows2, synced2, skipped2, err := src.ReadIncrementalFiles(context.Background(), plan, manifest)
	if err != nil {
		t.Fatalf("ReadIncrementalFiles pass 2: %v", err)
	}
	if len(rows2) != 1 || rows2[0].PK != "O-3" || len(synced2) != 1 || skipped2 != 1 {
		t.Fatalf("pass 2 got rows=%d (pk=%v) synced=%d skipped=%d, want 1(O-3)/1/1", len(rows2), rows2, len(synced2), skipped2)
	}
}
