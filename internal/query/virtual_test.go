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
	pgSQL, pgArgs, _, err := buildVirtualSearchSQL(dialectPG, nil, pgOT, objstore.SearchQuery{
		Where:   &objstore.Where{And: []objstore.Where{{Eq: &objstore.Cmp{Field: "region", Value: "APAC"}}, {Gte: &objstore.Cmp{Field: "amount", Value: 100.0}}}},
		OrderBy: []objstore.OrderBy{{Field: "amount", Direction: "DESC"}},
		After:   &objstore.Position{Keys: []*string{positionText("250")}, PK: "PO-7"},
	}, objstore.KeyRange{Same: 1, Next: objstore.NextPK}, 21)
	if err != nil {
		t.Fatalf("buildVirtualSearchSQL PG: %v", err)
	}
	if !strings.Contains(pgSQL, `FROM "public"."ext_orders"`) || !strings.Contains(pgSQL, `"region" = $1`) || !strings.Contains(pgSQL, `"amount" = $3 AND "order_id" > $4 ORDER BY source_row."amount" DESC, source_row."order_id" ASC LIMIT $5`) || len(pgArgs) != 5 {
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

func TestVirtualFilterCannotWidenTheVisibleSet(t *testing.T) {
	// An "or" filter next to the visible keys must not turn them into one more alternative.
	ot := virtualOntology("").ObjectTypes["ExternalOrderPG"]
	where := &objstore.Where{Or: []objstore.Where{{Eq: &objstore.Cmp{Field: "region", Value: "EU"}}, {Eq: &objstore.Cmp{Field: "region", Value: "US"}}}}
	search, _, _, err := buildVirtualSearchSQL(dialectPG, nil, ot, objstore.SearchQuery{Where: where, RestrictPKs: []string{"PO-1"}}, objstore.KeyRange{}, 10)
	if err != nil {
		t.Fatal(err)
	}
	aggregate, _, err := buildVirtualAggregateSQL(dialectPG, ot, objstore.AggQuery{Where: where, RestrictPKs: []string{"PO-1"}})
	if err != nil {
		t.Fatal(err)
	}
	for _, sql := range []string{search, aggregate} {
		if !strings.Contains(sql, `WHERE (("region" = $1) OR ("region" = $2)) AND `) {
			t.Errorf("the filter is not enclosed: %s", sql)
		}
	}
}

func TestVirtualPagesOfRESTSource(t *testing.T) {
	items := `{"items":[{"rate_id":"R-5","rate_usd":10},{"rate_id":"R-1","rate_usd":20},{"rate_id":"R-4"},{"rate_id":"R-3","rate_usd":10},{"rate_id":"R-2","rate_usd":20}]}`
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(items))
	}))
	defer srv.Close()
	t.Setenv("ONTO_SOURCE_CARRIER_API_URL", srv.URL)
	svc := &Service{Ontologies: virtualStaticOnt{virtualOntology(srv.URL)}, Authz: authz.AllowAll{}, Virtual: NewVirtualTableExecutor(webhook.EnvSecrets{}, nil)}
	for direction, want := range map[string]string{"asc": "R-4 R-3 R-5 R-1 R-2", "desc": "R-1 R-2 R-3 R-5 R-4"} {
		var got []string
		req := SearchRequest{PageSize: 2, OrderBy: []objstore.OrderBy{{Field: "rateUsd", Direction: direction}}}
		for {
			page, err := svc.Search(context.Background(), Caller{ID: "alice", OrgID: "default"}, "CarrierRate", req)
			if err != nil {
				t.Fatal(err)
			}
			for _, o := range page.Data {
				got = append(got, o.PK)
			}
			if req.PageToken = page.NextPageToken; req.PageToken == "" {
				break
			}
		}
		if strings.Join(got, " ") != want {
			t.Errorf("%s: pages = %v, want %s", direction, got, want)
		}
	}
}

// Numeric keys stay apart even where a float64 cannot tell them from each other.
func TestVirtualRESTSourceWithLongKeys(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte(`{"items":[{"rate_id":1700000000000000003,"rate_usd":1},{"rate_id":1700000000000000001,"rate_usd":1},{"rate_id":1700000000000000002,"rate_usd":1}]}`))
	}))
	defer srv.Close()
	t.Setenv("ONTO_SOURCE_CARRIER_API_URL", srv.URL)
	for _, base := range []spec.BaseType{spec.TString, spec.TLong} {
		ont := virtualOntology(srv.URL)
		ont.ObjectTypes["CarrierRate"].Properties["rateId"].Type.Base = base
		svc := &Service{Ontologies: virtualStaticOnt{ont}, Authz: authz.AllowAll{}, Virtual: NewVirtualTableExecutor(webhook.EnvSecrets{}, nil)}
		got := collectPages(t, func(token string) (*Page, error) {
			return svc.Search(context.Background(), Caller{ID: "alice", OrgID: "default"}, "CarrierRate",
				SearchRequest{PageSize: 1, PageToken: token, OrderBy: []objstore.OrderBy{{Field: "rateUsd"}}})
		}, nil)
		if strings.Join(got, " ") != "1700000000000000001 1700000000000000002 1700000000000000003" {
			t.Errorf("%s key: pages = %v", base, got)
		}
	}
}

// collectPages reads a search page by page and calls between after each page but the last.
func collectPages(t *testing.T, read func(token string) (*Page, error), between func(page int)) []string {
	t.Helper()
	var pks []string
	token := ""
	for n := 0; n < 200; n++ {
		page, err := read(token)
		if err != nil {
			t.Fatal(err)
		}
		for _, o := range page.Data {
			pks = append(pks, o.PK)
		}
		if token = page.NextPageToken; token == "" {
			return pks
		}
		if between != nil {
			between(n)
		}
	}
	t.Fatal("too many pages")
	return nil
}
