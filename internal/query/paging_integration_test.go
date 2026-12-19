//go:build integration

package query

import (
	"context"
	"database/sql"
	"fmt"
	"os"
	"slices"
	"strings"
	"testing"

	_ "github.com/go-sql-driver/mysql"
	"github.com/jackc/pgx/v5"

	"github.com/acme/ontology/internal/authz"
	"github.com/acme/ontology/internal/objstore"
	"github.com/acme/ontology/internal/spec"
	"github.com/acme/ontology/internal/webhook"
)

func TestIntegrationPagesWhileObjectsChange(t *testing.T) {
	order := []objstore.OrderBy{{Field: "priority", Direction: "desc"}}
	for _, mode := range []string{VisibilityPushdown, VisibilityPerObject, "object set"} {
		// The two changes shift the rows in opposite directions, so each is checked on its own.
		for _, change := range []string{"object added in front", "object read before removed"} {
			t.Run(mode+"/"+change, func(t *testing.T) {
				s, az := integrationService(t)
				if mode != VisibilityPerObject {
					s.Visible = &authz.VisibleSets{Lister: az, TTL: -1}
				}
				ctx, st, ont := context.Background(), s.Store.(*objstore.Store), loadOntology(t)
				read := func(token string) (*Page, error) {
					if mode == "object set" {
						return s.ObjectSetSearch(ctx, alice, ObjectSetSearchRequest{PageSize: 4, PageToken: token, OrderBy: order,
							ObjectSet: objstore.ObjectSetDef{Base: &objstore.BaseObjectSet{ObjectType: "WorkOrder"}}})
					}
					return s.Search(ctx, alice, "WorkOrder", SearchRequest{PageSize: 4, PageToken: token, OrderBy: order})
				}
				before := collectPages(t, read, nil)
				pool := testPool(t)
				got := collectPages(t, read, func(page int) {
					edit := objstore.Edit{Op: objstore.OpDelete, Ref: objstore.ObjectRef{Type: "WorkOrder", PK: before[page]}}
					if change == "object added in front" {
						pk := fmt.Sprintf("WO-%03d", page)
						az.visible["user:alice"][pk] = true
						edit = objstore.Edit{Op: objstore.OpCreate, Ref: objstore.ObjectRef{Type: "WorkOrder", PK: pk}, Changes: map[string]any{
							"summary": "s", "status": "OPEN", "tailNumber": "B-1234", "priority": int64(5)}}
					}
					if err := pgx.BeginFunc(ctx, pool, func(tx pgx.Tx) error {
						_, err := st.ApplyEdits(ctx, tx, ont, []objstore.Edit{edit})
						return err
					}); err != nil {
						t.Fatal(err)
					}
				})
				if !slices.Equal(got, before) {
					t.Errorf("the pages read while objects changed:\n got %v\nwant %v", got, before)
				}
			})
		}
	}
}

func TestIntegrationReplicasShareThePageTokenKey(t *testing.T) {
	s, _ := integrationService(t)
	ctx, pool := context.Background(), testPool(t)
	first, err := LoadPageTokens(ctx, pool)
	if err != nil {
		t.Fatal(err)
	}
	second, err := LoadPageTokens(ctx, pool)
	if err != nil {
		t.Fatal(err)
	}
	s.PageTokens = first
	page, err := s.Search(ctx, alice, "WorkOrder", SearchRequest{PageSize: 2})
	if err != nil || page.NextPageToken == "" {
		t.Fatalf("page = %+v, %v", page, err)
	}
	s.PageTokens = second
	if _, err := s.Search(ctx, alice, "WorkOrder", SearchRequest{PageSize: 2, PageToken: page.NextPageToken}); err != nil {
		t.Errorf("the token of one replica at another: %v", err)
	}
}

// shipmentOntology has a virtual table with a numeric key and every kind of column that can be sorted by.
func shipmentOntology(kind string) *spec.CompiledOntology {
	props := map[string]*spec.Property{}
	var order []string
	for _, p := range []struct {
		name string
		base spec.BaseType
	}{{"id", spec.TLong}, {"code", spec.TString}, {"weight", spec.TDouble}, {"volume", spec.TDouble}, {"price", spec.TDecimal},
		{"pieces", spec.TLong}, {"urgent", spec.TBoolean}, {"day", spec.TDate}, {"sent", spec.TTimestamp},
		{"stage", spec.TString}, {"sealed", spec.TBoolean}, {"mass", spec.TDouble}, {"room", spec.TString}} {
		props[p.name] = &spec.Property{APIName: p.name, Column: p.name, Type: spec.TypeRef{Base: p.base}, Sensitivity: spec.SensPublic}
		order = append(order, p.name)
	}
	return &spec.CompiledOntology{APIName: "logistics", Version: 1, Connectors: map[string]spec.Connector{"carrier": {Kind: kind}},
		ObjectTypes: map[string]*spec.ObjectType{"Shipment": {APIName: "Shipment", PrimaryKey: "id", TitleProperty: "code", PropertyOrder: order,
			Properties: props, Datasource: &spec.Datasource{Connector: "carrier", Mode: spec.DatasourceModeVirtual, Table: "shipment"}}}}
}

func shipmentRows() []string {
	var rows []string
	cell := func(i, every int, v string) string {
		if i%every == 0 {
			return "NULL"
		}
		return v
	}
	for i := 1; i <= 23; i++ {
		// The keys differ by less than a double can tell apart.
		rows = append(rows, fmt.Sprintf("(%d, %s, %s, %s, %s, %s, %s, %s, %s, %s, %s, %s, %s)", 1700000000000000000+i,
			cell(i, 5, fmt.Sprintf("'c%d'", i%4)), cell(i, 6, fmt.Sprintf("%d.1", i%3)), cell(i, 4, fmt.Sprintf("0.%d", i%3+1)),
			cell(i, 7, fmt.Sprintf("12345678901234567.%02d", i%3)), cell(i, 5, fmt.Sprintf("900719925474099%d", i%4+2)),
			cell(i, 4, []string{"true", "false"}[i%2]), cell(i, 3, fmt.Sprintf("'2026-01-%02d'", i%4+1)),
			cell(i, 6, fmt.Sprintf("'2026-01-01 00:00:00.%06d'", i%4)), cell(i, 5, []string{"'open'", "'done'", "'held'"}[i%3]),
			cell(i, 4, []string{"true", "false"}[i%2]), cell(i, 7, fmt.Sprintf("0.1234567890123456789%d", i%4)), cell(i, 5, fmt.Sprint(i%12))))
	}
	return rows
}

func TestIntegrationPagesOfVirtualTables(t *testing.T) {
	check := func(t *testing.T, kind, dsn string) {
		t.Setenv("ONTO_SOURCE_CARRIER_DSN", dsn)
		exec := NewVirtualTableExecutor(webhook.EnvSecrets{}, nil)
		defer exec.Close()
		s := &Service{Ontologies: fakeOnt{shipmentOntology(kind)}, Authz: authz.AllowAll{}, Virtual: exec}
		orders := [][]objstore.OrderBy{nil}
		for _, f := range []string{"id", "code", "weight", "volume", "price", "pieces", "urgent", "day", "sent", "stage", "sealed", "mass", "room"} {
			orders = append(orders, []objstore.OrderBy{{Field: f}}, []objstore.OrderBy{{Field: f, Direction: "desc"}},
				[]objstore.OrderBy{{Field: "code", Direction: "desc"}, {Field: f}}, []objstore.OrderBy{{Field: f}, {Field: "weight", Direction: "desc"}})
		}
		for _, ob := range orders {
			read := func(size int) []string {
				return collectPages(t, func(token string) (*Page, error) {
					return s.Search(context.Background(), alice, "Shipment", SearchRequest{PageSize: size, PageToken: token, OrderBy: ob})
				}, nil)
			}
			want := read(1000)
			if n := len(slices.Compact(slices.Sorted(slices.Values(want)))); n != 23 || len(want) != n {
				t.Fatalf("%v: %d rows and %d keys, want 23", ob, len(want), n)
			}
			for _, size := range []int{1, 4} {
				if got := read(size); !slices.Equal(got, want) {
					t.Errorf("%v: pages of %d\n got %s\nwant %s", ob, size, strings.Join(got, " "), strings.Join(want, " "))
				}
			}
		}
	}
	values := "INSERT INTO shipment VALUES " + strings.Join(shipmentRows(), ", ")
	t.Run("postgres", func(t *testing.T) {
		dsn, source := sourceDatabase(t)
		// The order of an enumerated type is not that of its labels.
		for _, stmt := range []string{`CREATE TYPE stage AS ENUM ('open', 'held', 'done')`, `CREATE TABLE shipment (id BIGINT PRIMARY KEY, code VARCHAR(20),
  weight FLOAT8, volume REAL, price NUMERIC(19,2), pieces BIGINT, urgent BOOLEAN, day DATE, sent TIMESTAMPTZ, stage stage, sealed BOOLEAN,
  mass NUMERIC(40,25), room INT)`, values} {
			if _, err := source.Exec(context.Background(), stmt); err != nil {
				t.Fatal(err)
			}
		}
		check(t, "postgres", dsn)
	})
	t.Run("mysql", func(t *testing.T) {
		dsn := os.Getenv("ONTO_TEST_MYSQL_DSN")
		if dsn == "" {
			t.Skip("ONTO_TEST_MYSQL_DSN not set")
		}
		db, err := sql.Open("mysql", dsn)
		if err != nil {
			t.Fatal(err)
		}
		defer db.Close()
		for _, stmt := range []string{`DROP TABLE IF EXISTS shipment`, `CREATE TABLE shipment (id BIGINT UNSIGNED PRIMARY KEY, code VARCHAR(20), weight DOUBLE,
  volume FLOAT, price DECIMAL(19,2), pieces BIGINT, urgent BOOLEAN, day DATE, sent DATETIME(6), stage ENUM('open', 'held', 'done'), sealed BIT(1),
  mass DECIMAL(40,25), room INT)`, values} {
			if _, err := db.Exec(stmt); err != nil {
				t.Fatal(err)
			}
		}
		check(t, "mysql", dsn)
	})
}
