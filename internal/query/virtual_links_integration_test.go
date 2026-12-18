//go:build integration

package query

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"testing"
	"testing/fstest"

	"github.com/jackc/pgx/v5"

	"github.com/acme/ontology/internal/authz"
	"github.com/acme/ontology/internal/objstore"
	"github.com/acme/ontology/internal/spec"
)

// Suppliers and orders are stored, quotes are a virtual table in another database.
func quoteOntology(t *testing.T) *spec.CompiledOntology {
	t.Helper()
	files := fstest.MapFS{
		"ontology.yaml": {Data: []byte(`ontology:
  apiName: sourcing
  connectors:
    quotes_db: { kind: postgres }
`)},
		"object-types/supplier.yaml": {Data: []byte(`objectType:
  apiName: Supplier
  primaryKey: supplierId
  titleProperty: supplierId
  properties:
    supplierId: { type: integer, required: true }
`)},
		"object-types/order.yaml": {Data: []byte(`objectType:
  apiName: PurchaseOrder
  primaryKey: orderId
  titleProperty: orderId
  properties:
    orderId: { type: string, required: true }
    quoteId: { type: string }
`)},
		"object-types/quote.yaml": {Data: []byte(`objectType:
  apiName: Quote
  primaryKey: quoteId
  titleProperty: quoteId
  properties:
    quoteId: { type: string, required: true }
    supplierId: { type: integer }
    region: { type: string }
    price: { type: double, sensitivity: CONFIDENTIAL }
  datasource: { connector: quotes_db, mode: VIRTUAL, table: public.quote }
`)},
		"link-types.yaml": {Data: []byte(`linkTypes:
  - apiName: supplierQuotes
    from: { objectType: Supplier, apiName: quotes, cardinality: MANY }
    to:   { objectType: Quote, apiName: supplier, cardinality: ONE }
    foreignKey: { on: Quote, property: supplierId }
  - apiName: orderQuote
    from: { objectType: PurchaseOrder, apiName: quote, cardinality: ONE }
    to:   { objectType: Quote, apiName: orders, cardinality: MANY }
    foreignKey: { on: PurchaseOrder, property: quoteId }
  - apiName: shortlist
    from: { objectType: Supplier, apiName: shortlisted, cardinality: MANY }
    to:   { objectType: Quote, apiName: shortlistedBy, cardinality: MANY }
    joinTable: { connector: quotes_db, table: public.shortlist, fromColumn: supplier_id, toColumn: quote_id }
    properties:
      rank: { type: integer }
      note: { type: string, sensitivity: CONFIDENTIAL }
`)},
	}
	loaded, ld := spec.LoadFS(files, "sourcing")
	ont, cd := spec.Compile(loaded)
	if d := append(ld, cd...); d.HasErrors(false) {
		t.Fatal(d)
	}
	ont.Version = 1
	return ont
}

func TestIntegrationLinksCrossVirtualTables(t *testing.T) {
	dsn, source := sourceDatabase(t)
	pool, ctx := testPool(t), context.Background()
	if _, err := source.Exec(ctx, `CREATE TABLE public.quote (quote_id TEXT, supplier_id INT, region TEXT, price FLOAT8);
INSERT INTO public.quote VALUES ('Q-1', 1, 'EU', 10), ('Q-2', 1, 'US', 20), ('Q-3', 2, 'EU', 30), ('Q-4', NULL, 'EU', 40)`); err != nil {
		t.Fatal(err)
	}
	t.Setenv("ONTO_SOURCE_QUOTES_DB_DSN", dsn)
	ont := quoteOntology(t)
	ddl, err := objstore.GenerateDDL(ont)
	if err != nil {
		t.Fatal(err)
	}
	for _, stmt := range append([]string{`DROP SCHEMA IF EXISTS obj CASCADE`}, ddl...) {
		if _, err := pool.Exec(ctx, stmt); err != nil {
			t.Fatalf("%v\n%s", err, stmt)
		}
	}
	store := objstore.New(pool)
	ref := func(typ, pk string) objstore.ObjectRef { return objstore.ObjectRef{Type: typ, PK: pk} }
	if err := pgx.BeginFunc(ctx, pool, func(tx pgx.Tx) error {
		_, err := store.ApplyEdits(ctx, tx, ont, []objstore.Edit{
			{Op: objstore.OpCreate, Ref: ref("Supplier", "1")},
			{Op: objstore.OpCreate, Ref: ref("Supplier", "2"), Markings: []string{"COMPARTMENT:FINANCE"}},
			{Op: objstore.OpCreate, Ref: ref("PurchaseOrder", "O-1"), Changes: map[string]any{"quoteId": "Q-1"}},
			{Op: objstore.OpCreate, Ref: ref("PurchaseOrder", "O-2"), Changes: map[string]any{"quoteId": "Q-1"}, Markings: []string{"COMPARTMENT:FINANCE"}},
			{Op: objstore.OpCreate, Ref: ref("PurchaseOrder", "O-3")},
		})
		return err
	}); err != nil {
		t.Fatal(err)
	}
	// Pairs of such a link come from its join table; the indexer writes them.
	if _, err := pool.Exec(ctx, fmt.Sprintf(`INSERT INTO %s ("from_pk", "to_pk", "_source", "rank", "note")
VALUES ('1', 'Q-3', 'DATASOURCE', 1, 'cheap'), ('1', 'Q-2', 'DATASOURCE', 2, 'late'), ('2', 'Q-3', 'DATASOURCE', 1, '')`, objstore.LinkTableName(ont.LinkTypes["shortlist"]))); err != nil {
		t.Fatal(err)
	}
	exec := NewVirtualTableExecutor(secretValues{}, nil)
	t.Cleanup(exec.Close)
	s := &Service{Ontologies: virtualStaticOnt{ont}, Store: store, Authz: authz.AllowAll{}, Virtual: exec}
	reader, finance := Caller{ID: "alice"}, Caller{ID: "bob", Markings: []string{"COMPARTMENT:FINANCE"}}

	for _, c := range []struct {
		caller        Caller
		typ, pk, link string
		want          string
	}{
		{reader, "Supplier", "1", "quotes", "Q-1,Q-2"},
		{reader, "Quote", "Q-1", "supplier", "1"},
		{reader, "Quote", "Q-4", "supplier", ""},
		{reader, "PurchaseOrder", "O-1", "quote", "Q-1"},
		{reader, "PurchaseOrder", "O-3", "quote", ""},
		{finance, "Quote", "Q-1", "orders", "O-1,O-2"},
		{reader, "Quote", "Q-1", "orders", "O-1"}, // O-2 and supplier 2 are marked
		{reader, "Quote", "Q-3", "supplier", ""},
		{finance, "Quote", "Q-3", "supplier", "2"},
		{reader, "Supplier", "1", "shortlisted", "Q-2,Q-3"},
		{finance, "Quote", "Q-3", "shortlistedBy", "1,2"},
		{reader, "Quote", "Q-3", "shortlistedBy", "1"},
	} {
		page, err := s.Links(ctx, c.caller, nil, c.typ, c.pk, c.link, 0)
		if err != nil {
			t.Errorf("%s %s.%s: %v", c.typ, c.pk, c.link, err)
			continue
		}
		var got []string
		for _, o := range page.Data {
			got = append(got, o.PK)
			if o.Type == "Quote" && (o.Properties["price"] != nil || !slices.Contains(o.Redacted, "price")) {
				t.Errorf("%s: the confidential price is not redacted", o.PK)
			}
			if c.link == "shortlisted" && (o.LinkProperties["rank"] == nil || o.LinkProperties["note"] != nil || !slices.Contains(o.LinkRedacted, "note")) {
				t.Errorf("link to %s: properties %v, redacted %v", o.PK, o.LinkProperties, o.LinkRedacted)
			}
		}
		if strings.Join(got, ",") != c.want {
			t.Errorf("%s %s.%s as %s = %v, want %s", c.typ, c.pk, c.link, c.caller.ID, got, c.want)
		}
	}
	// The Restricted View of a virtual table holds for objects reached through links as well.
	ont.ObjectTypes["Quote"].RestrictedView = &spec.RestrictedViewPolicy{Rules: []spec.RestrictedViewRule{{Expr: "region == actor.attributes.region"}}}
	if page, err := s.Links(ctx, Caller{ID: "alice", Attributes: map[string]any{"region": "US"}}, nil, "Supplier", "1", "quotes", 0); err != nil || len(page.Data) != 1 || page.Data[0].PK != "Q-2" {
		t.Errorf("quotes of supplier 1 in the US: %+v, %v", page, err)
	}
	ont.ObjectTypes["Quote"].RestrictedView = nil

	// One SQL statement cannot reach both databases. Saying so beats an empty or failed result.
	viaLink := &objstore.Where{Link: &objstore.LinkCmp{Path: "quotes", Where: &objstore.Where{Eq: &objstore.Cmp{Field: "region", Value: "EU"}}}}
	_, err = s.Search(ctx, reader, "Supplier", SearchRequest{Where: viaLink})
	if got := code(t, err); got != "VIRTUAL_TABLE_UNSUPPORTED" {
		t.Errorf("link filter: %v", err)
	}
	_, err = s.ObjectSetSearch(ctx, reader, ObjectSetSearchRequest{ObjectSet: objstore.ObjectSetDef{SearchAround: &objstore.SearchAroundObjectSet{
		From: objstore.ObjectSetDef{Base: &objstore.BaseObjectSet{ObjectType: "Supplier"}}, Link: "quotes"}}})
	if got := code(t, err); got != "VIRTUAL_TABLE_UNSUPPORTED" {
		t.Errorf("searchAround: %v", err)
	}
}
