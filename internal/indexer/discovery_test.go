package indexer

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"testing"

	"github.com/parquet-go/parquet-go"

	"github.com/acme/ontology/internal/connector"
	"github.com/acme/ontology/internal/spec"
	"github.com/acme/ontology/internal/tenant"
)

func TestMapSourceTypeToOntologyAcrossDialects(t *testing.T) {
	cases := []struct {
		kind, src, want string
	}{
		{"postgres", "uuid", "uuid"},
		{"postgres", "character varying", "string"},
		{"postgres", "bigint", "long"},
		{"postgres", "integer", "integer"},
		{"postgres", "numeric(12,2)", "decimal(12,2)"},
		{"postgres", "timestamp with time zone", "timestamp"},
		{"postgres", "geography(Point,4326)", "geopoint"},
		{"mysql", "tinyint(1)", "boolean"},
		{"mysql", "varchar(128)", "string"},
		{"mysql", "decimal(10,3)", "decimal(10,3)"},
		{"mysql", "datetime", "timestamp"},
		{"mssql", "uniqueidentifier", "uuid"},
		{"mssql", "bit", "boolean"},
		{"mssql", "nvarchar", "string"},
		{"mssql", "datetimeoffset", "timestamp"},
		{"clickhouse", "Nullable(Int64)", "long"},
		{"clickhouse", "LowCardinality(String)", "string"},
		{"clickhouse", "DateTime64(3)", "timestamp"},
		{"clickhouse", "Nullable(Decimal(18, 4))", "decimal(18,4)"},
		{"s3_parquet", "INT64", "long"},
		{"s3_parquet", "INT32", "integer"},
		{"s3_parquet", "DOUBLE", "double"},
		{"s3_parquet", "BYTE_ARRAY", "string"},
	}
	for _, tc := range cases {
		if got := MapSourceTypeToOntology(tc.kind, tc.src); got != tc.want {
			t.Errorf("MapSourceTypeToOntology(%q, %q) = %q, want %q", tc.kind, tc.src, got, tc.want)
		}
	}
}

func TestFinalizeDiscoveryReportPrimaryKeysAndLinks(t *testing.T) {
	tables := []DiscoveredTable{
		{
			Table:             "erp.customers",
			Schema:            "erp",
			Name:              "customers",
			PrimaryKeyColumns: []string{"customer_id"},
			Columns: []DiscoveredColumn{
				{Name: "customer_id", SourceType: "uuid", Nullable: false},
				{Name: "display_name", SourceType: "varchar", Nullable: false},
				{Name: "updated_at", SourceType: "timestamptz", Nullable: false},
			},
		},
		{
			Table:             "erp.sales_orders",
			Schema:            "erp",
			Name:              "sales_orders",
			PrimaryKeyColumns: []string{"order_id"},
			Columns: []DiscoveredColumn{
				{Name: "order_id", SourceType: "bigint", Nullable: false},
				{Name: "customer_id", SourceType: "uuid", Nullable: false},
				{Name: "total_amount", SourceType: "numeric(12,2)", Nullable: false},
				{Name: "modified_at", SourceType: "timestamp", Nullable: true},
			},
			ForeignKeys: []DiscoveredForeignKey{
				{ConstraintName: "fk_order_customer", Column: "customer_id", ReferencedSchema: "erp", ReferencedTable: "erp.customers", ReferencedColumn: "customer_id"},
			},
		},
		{
			Table:             "erp.order_line_items",
			Schema:            "erp",
			Name:              "order_line_items",
			PrimaryKeyColumns: []string{"order_id", "line_no"}, // composite PK -> must require key selection
			Columns: []DiscoveredColumn{
				{Name: "order_id", SourceType: "bigint", Nullable: false},
				{Name: "line_no", SourceType: "integer", Nullable: false},
				{Name: "line_uid", SourceType: "uuid", Nullable: false},
			},
		},
		{
			Table:             "erp.audit_staging",
			Schema:            "erp",
			Name:              "audit_staging",
			PrimaryKeyColumns: nil, // 0 PK -> must require key selection
			Columns: []DiscoveredColumn{
				{Name: "event_id", SourceType: "varchar", Nullable: false},
			},
		},
	}

	rep := FinalizeDiscoveryReport("erp_pg", "postgres", tables, 200, false)
	if len(rep.Tables) != 4 {
		t.Fatalf("expected 4 tables, got %d", len(rep.Tables))
	}
	if rep.Tables[0].Status != DiscoverStatusReady || rep.Tables[0].SuggestedObjectType != "Customers" || rep.Tables[0].SuggestedPrimaryKeyProperty != "customerId" {
		t.Fatalf("unexpected customers table: %+v", rep.Tables[0])
	}
	if rep.Tables[0].SuggestedTimestampColumn != "updated_at" {
		t.Fatalf("expected watermark updated_at, got %q", rep.Tables[0].SuggestedTimestampColumn)
	}
	if rep.Tables[1].Status != DiscoverStatusReady || rep.Tables[1].SuggestedTimestampColumn != "modified_at" {
		t.Fatalf("unexpected sales_orders table: %+v", rep.Tables[1])
	}
	if rep.Tables[2].Status != DiscoverStatusRequiresKeySelection || rep.Tables[2].SuggestedPrimaryKeyColumn != "" {
		t.Fatalf("composite PK table must require key selection, got %+v", rep.Tables[2])
	}
	if rep.Tables[3].Status != DiscoverStatusRequiresKeySelection {
		t.Fatalf("no-PK table must require key selection, got %+v", rep.Tables[3])
	}
	if len(rep.SuggestedLinks) != 1 {
		t.Fatalf("expected 1 suggested link, got %+v", rep.SuggestedLinks)
	}
	lk := rep.SuggestedLinks[0]
	if lk.FromObjectType != "SalesOrders" || lk.ToObjectType != "Customers" || lk.ForeignKeyProperty != "customerId" {
		t.Fatalf("unexpected suggested link: %+v", lk)
	}
}

func TestDiscoverParquetSourceFooterOnlyRangeReads(t *testing.T) {
	dir := t.TempDir()
	type shipmentRow struct {
		ShipmentID string  `parquet:"shipment_id"`
		WeightKg   float64 `parquet:"weight_kg"`
		CreatedAt  int64   `parquet:"created_at"`
	}
	dsDir := filepath.Join(dir, "lake", "shipments", "dt=2026-01-01")
	if err := os.MkdirAll(dsDir, 0o755); err != nil {
		t.Fatal(err)
	}
	pFile := filepath.Join(dsDir, "part-0000.parquet")
	if err := parquet.WriteFile(pFile, []shipmentRow{{ShipmentID: "SH-1", WeightKg: 12.5, CreatedAt: 1700000000}}); err != nil {
		t.Fatal(err)
	}

	countingReader := &countingParquetReader{inner: LocalParquetDir{Root: dir}}
	src := &ParquetSource{Storage: countingReader, BasePrefix: "lake"}
	rep, err := DiscoverParquetSource(context.Background(), "lake_s3", src, DiscoverOptions{})
	if err != nil {
		t.Fatalf("DiscoverParquetSource failed: %v", err)
	}
	if countingReader.getObjectCalls != 0 {
		t.Fatalf("expected zero full GetObject calls during Parquet discovery, got %d", countingReader.getObjectCalls)
	}
	if countingReader.rangeCalls == 0 {
		t.Fatalf("expected Parquet Footer Range GET calls > 0")
	}
	if len(rep.Tables) != 1 {
		t.Fatalf("expected 1 parquet dataset, got %d", len(rep.Tables))
	}
	tbl := rep.Tables[0]
	if tbl.Table != "shipments" || tbl.SuggestedObjectType != "Shipments" {
		t.Fatalf("unexpected dataset metadata: %+v", tbl)
	}
	if tbl.Status != DiscoverStatusRequiresKeySelection {
		t.Fatalf("parquet dataset must require explicit key selection, got %q", tbl.Status)
	}
	if len(tbl.Columns) != 3 {
		t.Fatalf("expected 3 parquet columns, got %+v", tbl.Columns)
	}
}

type countingParquetReader struct {
	inner          LocalParquetDir
	getObjectCalls int
	rangeCalls     int
}

func (r *countingParquetReader) ListObjects(ctx context.Context, prefix string) ([]string, error) {
	return r.inner.ListObjects(ctx, prefix)
}

func (r *countingParquetReader) GetObject(ctx context.Context, key string, maxBytes int64) ([]byte, error) {
	r.getObjectCalls++
	return r.inner.GetObject(ctx, key, maxBytes)
}

func (r *countingParquetReader) HeadObject(ctx context.Context, key string) (int64, bool, error) {
	return r.inner.HeadObject(ctx, key)
}

func (r *countingParquetReader) GetObjectRange(ctx context.Context, key string, start, end int64) ([]byte, error) {
	r.rangeCalls++
	return r.inner.GetObjectRange(ctx, key, start, end)
}

func TestDiscoverConnectorTenantIsolationAndUnsupportedKind(t *testing.T) {
	_, err := DiscoverConnector(context.Background(), connector.Addresses{}, "wh", spec.Connector{Kind: "webhook_push"}, DiscoverOptions{})
	if !errors.Is(err, ErrDiscoveryUnsupportedKind) {
		t.Fatalf("expected ErrDiscoveryUnsupportedKind, got %v", err)
	}

	// Non-default tenant must NEVER borrow deployment ONTO_SOURCE_* env vars.
	t.Setenv("ONTO_SOURCE_ERP_DB_DSN", "postgres://user:pass@127.0.0.1:5432/erp")
	ctxOtherOrg := tenant.WithOrg(context.Background(), "org_tenant_b")
	_, err = DiscoverConnector(ctxOtherOrg, connector.Addresses{}, "erp_db", spec.Connector{Kind: "postgres"}, DiscoverOptions{})
	if err == nil {
		t.Fatalf("expected non-default organization without vault secret to fail closed")
	}

	// Non-default tenant s3_parquet must fail closed without EgressStore and never read ONTO_S3_* env.
	t.Setenv("ONTO_S3_ENDPOINT", "http://127.0.0.1:9000")
	t.Setenv("ONTO_S3_BUCKET", "deployment-bucket")
	t.Setenv("ONTO_S3_ACCESS_KEY", "ak")
	t.Setenv("ONTO_S3_SECRET_KEY", "sk")
	_, err = DiscoverConnector(ctxOtherOrg, connector.Addresses{}, "lake_s3", spec.Connector{Kind: "s3_parquet"}, DiscoverOptions{})
	if !errors.Is(err, ErrDiscoveryEgressRequired) {
		t.Fatalf("expected ErrDiscoveryEgressRequired for non-default tenant s3_parquet without Egress, got %v", err)
	}
}
