package query

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/acme/ontology/internal/authz"
	"github.com/acme/ontology/internal/objstore"
	"github.com/acme/ontology/internal/spec"
	"github.com/acme/ontology/internal/webhook"
)

func virtualOntology(restURL string) *spec.CompiledOntology {
	return &spec.CompiledOntology{
		APIName: "supply_chain",
		Version: 4,
		Connectors: map[string]spec.Connector{
			"carrier_api": {Kind: "rest", BaseURL: restURL},
			"erp_pg":      {Kind: "postgres", DSNRef: "env://ERP_DSN"},
			"erp_mysql":   {Kind: "mysql", DSNRef: "env://MYSQL_DSN"},
		},
		ObjectTypes: map[string]*spec.ObjectType{
			"CarrierRate": {
				APIName:       "CarrierRate",
				DisplayName:   "Carrier Rate",
				PrimaryKey:    "rateId",
				TitleProperty: "carrier",
				PropertyOrder: []string{"rateId", "carrier", "lane", "rateUsd", "marginPct"},
				Properties: map[string]*spec.Property{
					"rateId":    {APIName: "rateId", Column: "rate_id", Type: spec.TypeRef{Base: spec.TString}, Required: true, Sensitivity: spec.SensPublic},
					"carrier":   {APIName: "carrier", Column: "carrier", Type: spec.TypeRef{Base: spec.TString}, Sensitivity: spec.SensPublic},
					"lane":      {APIName: "lane", Column: "lane", Type: spec.TypeRef{Base: spec.TString}, Sensitivity: spec.SensPublic},
					"rateUsd":   {APIName: "rateUsd", Column: "rate_usd", Type: spec.TypeRef{Base: spec.TDouble}, Sensitivity: spec.SensInternal},
					"marginPct": {APIName: "marginPct", Column: "margin_pct", Type: spec.TypeRef{Base: spec.TDouble}, Sensitivity: spec.SensConfidential, Markings: []string{"COMPARTMENT:FINANCE"}},
				},
				Datasource: &spec.Datasource{
					Connector: "carrier_api",
					Mode:      spec.DatasourceModeVirtual,
					Table:     "/rates",
					ItemsPath: "items",
				},
			},
			"ExternalOrderPG": {
				APIName:       "ExternalOrderPG",
				PrimaryKey:    "orderId",
				TitleProperty: "orderId",
				PropertyOrder: []string{"orderId", "region", "amount"},
				Properties: map[string]*spec.Property{
					"orderId": {APIName: "orderId", Column: "order_id", Type: spec.TypeRef{Base: spec.TString}, Required: true},
					"region":  {APIName: "region", Column: "region", Type: spec.TypeRef{Base: spec.TString}},
					"amount":  {APIName: "amount", Column: "amount", Type: spec.TypeRef{Base: spec.TDouble}},
				},
				Datasource: &spec.Datasource{Connector: "erp_pg", Mode: spec.DatasourceModeVirtual, Table: "public.ext_orders"},
			},
			"ExternalOrderMySQL": {
				APIName:       "ExternalOrderMySQL",
				PrimaryKey:    "orderId",
				TitleProperty: "orderId",
				PropertyOrder: []string{"orderId", "region", "amount"},
				Properties: map[string]*spec.Property{
					"orderId": {APIName: "orderId", Column: "order_id", Type: spec.TypeRef{Base: spec.TString}, Required: true},
					"region":  {APIName: "region", Column: "region", Type: spec.TypeRef{Base: spec.TString}},
					"amount":  {APIName: "amount", Column: "amount", Type: spec.TypeRef{Base: spec.TDouble}},
				},
				Datasource: &spec.Datasource{Connector: "erp_mysql", Mode: spec.DatasourceModeVirtual, Table: "erp.ext_orders"},
			},
		},
	}
}

type virtualStaticOnt struct{ ont *spec.CompiledOntology }

func (s virtualStaticOnt) Active(context.Context) (*spec.CompiledOntology, error) { return s.ont, nil }
func (s virtualStaticOnt) Get(context.Context, int64) (*spec.CompiledOntology, error) {
	return s.ont, nil
}

func TestVirtualTableRESTFederationAndMarkingsRedaction(t *testing.T) {
	restSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/rates" {
			http.NotFound(w, r)
			return
		}
		_ = json.NewEncoder(w).Encode(map[string]any{
			"items": []map[string]any{
				{"rate_id": "RT-001", "carrier": "DHL Air", "lane": "SHA-MEM", "rate_usd": 4200.0, "margin_pct": 18.5},
				{"rate_id": "RT-002", "carrier": "FedEx Express", "lane": "SHA-MEM", "rate_usd": 3950.0, "margin_pct": 14.0},
				{"rate_id": "RT-003", "carrier": "Maersk Ocean", "lane": "SHA-RTM", "rate_usd": 1800.0, "margin_pct": 22.0},
			},
		})
	}))
	defer restSrv.Close()

	ont := virtualOntology(restSrv.URL)
	svc := &Service{
		Ontologies: virtualStaticOnt{ont},
		Authz:      authz.AllowAll{},
		Clearances: authz.Clearances{"finance": spec.SensConfidential},
		Virtual:    NewVirtualTableExecutor(webhook.EnvSecrets{}, nil),
	}

	ctx := context.Background()
	alice := Caller{ID: "alice", OrgID: "default", Groups: []string{"finance"}, Markings: []string{"COMPARTMENT:FINANCE"}}
	bob := Caller{ID: "bob", OrgID: "default"}

	// 1. Get single virtual object: Alice sees marginPct, Bob gets marginPct redacted.
	vAlice, _, err := svc.Get(ctx, alice, nil, "CarrierRate", "RT-001")
	if err != nil {
		t.Fatalf("Get as alice: %v", err)
	}
	if vAlice.Properties["marginPct"] != 18.5 || len(vAlice.Redacted) != 0 {
		t.Fatalf("expected unredacted marginPct for alice, got %+v", vAlice)
	}
	vBob, _, err := svc.Get(ctx, bob, nil, "CarrierRate", "RT-001")
	if err != nil {
		t.Fatalf("Get as bob: %v", err)
	}
	if vBob.Properties["marginPct"] != nil || len(vBob.Redacted) != 1 || vBob.Redacted[0] != "marginPct" {
		t.Fatalf("expected marginPct redacted for bob, got %+v", vBob)
	}

	// 2. Search with Where + OrderBy DESC.
	page, err := svc.Search(ctx, alice, "CarrierRate", SearchRequest{
		Where:   &objstore.Where{Eq: &objstore.Cmp{Field: "lane", Value: "SHA-MEM"}},
		OrderBy: []objstore.OrderBy{{Field: "rateUsd", Direction: "DESC"}},
	})
	if err != nil {
		t.Fatalf("Search virtual REST: %v", err)
	}
	if len(page.Data) != 2 || page.Data[0].PK != "RT-001" || page.Data[1].PK != "RT-002" {
		t.Fatalf("unexpected virtual search results: %+v", page.Data)
	}

	// 3. ObjectSetSearch on Filter(Base(CarrierRate)) works without SQL SetStore.
	osPage, err := svc.ObjectSetSearch(ctx, alice, ObjectSetSearchRequest{
		ObjectSet: objstore.ObjectSetDef{
			Filter: &objstore.FilterObjectSet{
				From:  objstore.ObjectSetDef{Base: &objstore.BaseObjectSet{ObjectType: "CarrierRate"}},
				Where: &objstore.Where{Lte: &objstore.Cmp{Field: "rateUsd", Value: 2000.0}},
			},
		},
	})
	if err != nil {
		t.Fatalf("ObjectSetSearch virtual: %v", err)
	}
	if len(osPage.Data) != 1 || osPage.Data[0].PK != "RT-003" {
		t.Fatalf("unexpected ObjectSet virtual search result: %+v", osPage.Data)
	}

	// 4. Aggregate by lane (count + avg).
	agg, err := svc.Aggregate(ctx, alice, "CarrierRate", AggregateRequest{
		GroupBy: []string{"lane"},
		Metrics: []objstore.Metric{
			{Name: "cnt", Op: "count"},
			{Name: "avgRate", Op: "avg", Field: "rateUsd"},
		},
	})
	if err != nil {
		t.Fatalf("Aggregate virtual REST: %v", err)
	}
	if len(agg.Groups) != 2 {
		t.Fatalf("expected 2 lane groups, got %+v", agg.Groups)
	}
}

func TestVirtualTableSQLPushdownDialects(t *testing.T) {
	ont := virtualOntology("")

	pgOT := ont.ObjectTypes["ExternalOrderPG"]
	pgSQL, pgArgs, _, err := buildVirtualSearchSQL(dialectPG, pgOT, objstore.SearchQuery{
		Where:   &objstore.Where{And: []objstore.Where{{Eq: &objstore.Cmp{Field: "region", Value: "APAC"}}, {Gte: &objstore.Cmp{Field: "amount", Value: 100.0}}}},
		OrderBy: []objstore.OrderBy{{Field: "amount", Direction: "DESC"}},
		Limit:   20,
		Offset:  5,
	})
	if err != nil {
		t.Fatalf("buildVirtualSearchSQL PG: %v", err)
	}
	if !strings.Contains(pgSQL, `FROM "public"."ext_orders"`) || !strings.Contains(pgSQL, `"region" = $1`) || !strings.Contains(pgSQL, `LIMIT $3 OFFSET $4`) || len(pgArgs) != 4 {
		t.Fatalf("unexpected PG SQL: %s args=%v", pgSQL, pgArgs)
	}

	myOT := ont.ObjectTypes["ExternalOrderMySQL"]
	mySQL, myArgs, err := buildVirtualAggregateSQL(dialectMySQL, myOT, objstore.AggQuery{
		Where:   &objstore.Where{Eq: &objstore.Cmp{Field: "region", Value: "EU"}},
		GroupBy: []string{"region"},
		Metrics: []objstore.Metric{{Name: "total", Op: "sum", Field: "amount"}},
		Limit:   50,
	})
	if err != nil {
		t.Fatalf("buildVirtualAggregateSQL MySQL: %v", err)
	}
	if !strings.Contains(mySQL, "FROM `erp`.`ext_orders`") || !strings.Contains(mySQL, "SUM(`amount`)") || !strings.Contains(mySQL, "`region` = ?") || len(myArgs) != 2 {
		t.Fatalf("unexpected MySQL SQL: %s args=%v", mySQL, myArgs)
	}
}
