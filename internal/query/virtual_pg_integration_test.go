//go:build integration

package query

import (
	"context"
	"os"
	"testing"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/acme/ontology/internal/authz"
	"github.com/acme/ontology/internal/objstore"
	"github.com/acme/ontology/internal/spec"
	"github.com/acme/ontology/internal/webhook"
)

func TestPostgresVirtualTableZeroCopyPushdown(t *testing.T) {
	dsn := os.Getenv("ONTO_TEST_DSN")
	if dsn == "" {
		t.Skip("set ONTO_TEST_DSN to run PostgreSQL virtual table integration test")
	}
	ctx := context.Background()
	pool, err := pgxpool.New(ctx, dsn)
	if err != nil {
		t.Fatalf("pgxpool.New: %v", err)
	}
	defer pool.Close()

	// Create an external source table outside obj.* (no obj.* table is ever created).
	if _, err := pool.Exec(ctx, `
		DROP TABLE IF EXISTS public.ext_freight_quotes;
		CREATE TABLE public.ext_freight_quotes (
			quote_id TEXT PRIMARY KEY,
			region TEXT NOT NULL,
			carrier TEXT NOT NULL,
			cost_usd DOUBLE PRECISION NOT NULL
		);
		INSERT INTO public.ext_freight_quotes (quote_id, region, carrier, cost_usd) VALUES
			('Q-1', 'APAC', 'DHL Air', 4200.0),
			('Q-2', 'APAC', 'FedEx Air', 3800.0),
			('Q-3', 'EU',   'Maersk',   1900.0);
	`); err != nil {
		t.Fatalf("seed external table: %v", err)
	}
	defer func() { _, _ = pool.Exec(ctx, `DROP TABLE IF EXISTS public.ext_freight_quotes`) }()

	t.Setenv("ONTO_SOURCE_EXT_PG_DSN", dsn)
	ont := &spec.CompiledOntology{
		APIName: "freight",
		Version: 1,
		Connectors: map[string]spec.Connector{
			"ext_pg": {Kind: "postgres"},
		},
		ObjectTypes: map[string]*spec.ObjectType{
			"FreightQuote": {
				APIName:       "FreightQuote",
				PrimaryKey:    "quoteId",
				TitleProperty: "carrier",
				PropertyOrder: []string{"quoteId", "region", "carrier", "costUsd"},
				Properties: map[string]*spec.Property{
					"quoteId": {APIName: "quoteId", Column: "quote_id", Type: spec.TypeRef{Base: spec.TString}, Required: true, Sensitivity: spec.SensPublic},
					"region":  {APIName: "region", Column: "region", Type: spec.TypeRef{Base: spec.TString}, Sensitivity: spec.SensPublic},
					"carrier": {APIName: "carrier", Column: "carrier", Type: spec.TypeRef{Base: spec.TString}, Sensitivity: spec.SensPublic},
					"costUsd": {APIName: "costUsd", Column: "cost_usd", Type: spec.TypeRef{Base: spec.TDouble}, Sensitivity: spec.SensPublic},
				},
				Datasource: &spec.Datasource{
					Connector: "ext_pg",
					Mode:      spec.DatasourceModeVirtual,
					Table:     "public.ext_freight_quotes",
				},
			},
		},
	}

	svc := &Service{
		Ontologies: virtualStaticOnt{ont},
		Authz:      authz.AllowAll{},
		Virtual:    NewVirtualTableExecutor(webhook.EnvSecrets{}, pool),
	}
	caller := Caller{ID: "alice", OrgID: "default"}

	// 1. Get single record directly from external PG table.
	v, _, err := svc.Get(ctx, caller, nil, "FreightQuote", "Q-2")
	if err != nil {
		t.Fatalf("Get virtual PG: %v", err)
	}
	if v.Properties["carrier"] != "FedEx Air" || v.Properties["costUsd"] != 3800.0 {
		t.Fatalf("unexpected Get result: %+v", v)
	}

	// 2. Search with pushed-down WHERE + ORDER BY DESC.
	page, err := svc.Search(ctx, caller, "FreightQuote", SearchRequest{
		Where:   &objstore.Where{Eq: &objstore.Cmp{Field: "region", Value: "APAC"}},
		OrderBy: []objstore.OrderBy{{Field: "costUsd", Direction: "DESC"}},
	})
	if err != nil {
		t.Fatalf("Search virtual PG: %v", err)
	}
	if len(page.Data) != 2 || page.Data[0].PK != "Q-1" || page.Data[1].PK != "Q-2" {
		t.Fatalf("unexpected Search results: %+v", page.Data)
	}

	// 3. Aggregate with pushed-down GROUP BY + SUM/COUNT.
	agg, err := svc.Aggregate(ctx, caller, "FreightQuote", AggregateRequest{
		GroupBy: []string{"region"},
		Metrics: []objstore.Metric{
			{Name: "cnt", Op: "count"},
			{Name: "totalUsd", Op: "sum", Field: "costUsd"},
		},
	})
	if err != nil {
		t.Fatalf("Aggregate virtual PG: %v", err)
	}
	if len(agg.Groups) != 2 {
		t.Fatalf("expected 2 region groups, got %+v", agg.Groups)
	}
}
