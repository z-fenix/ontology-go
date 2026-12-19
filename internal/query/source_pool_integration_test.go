//go:build integration

package query

import (
	"context"
	"fmt"
	"math"
	"math/rand"
	"net/url"
	"os"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/acme/ontology/internal/authz"
	"github.com/acme/ontology/internal/objstore"
	"github.com/acme/ontology/internal/secrets"
	"github.com/acme/ontology/internal/spec"
	"github.com/acme/ontology/internal/tenant"
)

// sourceDatabase creates an empty database that is not the platform's, as a connector would point at.
func sourceDatabase(t *testing.T) (dsn string, pool *pgxpool.Pool) {
	t.Helper()
	return namedSourceDatabase(t, "onto_query_source")
}

func namedSourceDatabase(t *testing.T, name string) (dsn string, pool *pgxpool.Pool) {
	t.Helper()
	if os.Getenv("ONTO_TEST_DSN") == "" {
		t.Skip("ONTO_TEST_DSN not set")
	}
	ctx, platform := context.Background(), testPool(t)
	for _, stmt := range []string{`DROP DATABASE IF EXISTS ` + name + ` WITH (FORCE)`, `CREATE DATABASE ` + name} {
		if _, err := platform.Exec(ctx, stmt); err != nil {
			t.Fatal(err)
		}
	}
	u, err := url.Parse(os.Getenv("ONTO_TEST_DSN"))
	if err != nil {
		t.Fatal(err)
	}
	u.Path = "/" + name
	if pool, err = pgxpool.New(ctx, u.String()); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(pool.Close)
	return u.String(), pool
}

type secretValues map[string]string

func (s secretValues) Secret(_ context.Context, ref string) (string, error) {
	if v, ok := s[ref]; ok {
		return v, nil
	}
	return "", fmt.Errorf("no secret %s", ref)
}

func partOntology(conn spec.Connector) *spec.CompiledOntology {
	return &spec.CompiledOntology{APIName: "parts", Version: 1, Connectors: map[string]spec.Connector{"stock": conn},
		ObjectTypes: map[string]*spec.ObjectType{"Part": {APIName: "Part", PrimaryKey: "partId", TitleProperty: "partId", PropertyOrder: []string{"partId"},
			Properties: map[string]*spec.Property{"partId": {APIName: "partId", Column: "part_id", Type: spec.TypeRef{Base: spec.TString}, Required: true, Sensitivity: spec.SensPublic}},
			Datasource: &spec.Datasource{Connector: "stock", Mode: spec.DatasourceModeVirtual, Table: "public.part"}}}}
}

func TestIntegrationVirtualTablesStayWithinTheEgressPolicy(t *testing.T) {
	dsn, source := sourceDatabase(t)
	platform := testPool(t)
	for _, db := range []*pgxpool.Pool{source, platform} { // the platform's is what the fallback used to read
		if _, err := db.Exec(context.Background(), `DROP TABLE IF EXISTS public.part; CREATE TABLE public.part (part_id TEXT); INSERT INTO public.part VALUES ('P-1')`); err != nil {
			t.Fatal(err)
		}
	}
	t.Cleanup(func() { _, _ = platform.Exec(context.Background(), `DROP TABLE IF EXISTS public.part`) })
	u, _ := url.Parse(dsn)
	egress := secrets.NewEgressStore(platform)
	allow := func(org string, hosts ...string) {
		t.Helper()
		if _, err := egress.UpsertPolicy(tenant.WithOrg(context.Background(), org), "test", secrets.EgressPolicy{AllowedHosts: hosts}); err != nil {
			t.Fatal(err)
		}
	}
	t.Cleanup(func() { _, _ = platform.Exec(context.Background(), `DELETE FROM oms.egress_policy`) })
	t.Setenv("ONTO_DB_DSN", os.Getenv("ONTO_TEST_DSN"))

	exec := NewVirtualTableExecutor(secretValues{"env://STOCK": dsn, "env://PLATFORM": os.Getenv("ONTO_TEST_DSN")}, platform)
	exec.Egress = egress
	t.Cleanup(exec.Close)
	read := func(org, ref string) error {
		s := &Service{Ontologies: virtualStaticOnt{partOntology(spec.Connector{Kind: "postgres", DSNRef: ref})}, Authz: authz.AllowAll{}, Virtual: exec}
		page, err := s.Search(context.Background(), Caller{ID: "alice", OrgID: org}, "Part", SearchRequest{})
		if err == nil && len(page.Data) != 1 {
			t.Errorf("%s reads %d parts", ref, len(page.Data))
		}
		return err
	}
	refused := func(what, reason string, err error) {
		t.Helper()
		if err == nil {
			t.Errorf("%s: the database was read", what)
		} else if code(t, err) != "VIRTUAL_CONNECTOR_UNAVAILABLE" || !strings.Contains(err.Error(), reason) {
			t.Errorf("%s: %v, want a reason with %q", what, err, reason)
		}
	}

	allow("default")
	refused("address outside the allowlist", "egress denied", read("default", "env://STOCK"))
	allow("default", u.Host)
	if err := read("default", "env://STOCK"); err != nil {
		t.Errorf("allowed address: %v", err)
	}
	refused("another organization", "has no address", read("acme", "env://STOCK"))
	allow("default", "elsewhere.example.com")
	refused("after the host was taken off the allowlist", "egress denied", read("default", "env://STOCK")) // connections are pooled

	allow("default", u.Host)
	refused("connector without an address", "has no address", read("default", ""))
	refused("unknown secret", "has no address", read("default", "env://MISSING"))
	refused("platform database", "platform database", read("default", "env://PLATFORM"))

	allow("default")
	t.Setenv("ONTO_SOURCE_STOCK_DSN", dsn)
	if err := read("default", "env://STOCK"); err != nil {
		t.Errorf("address of the operator: %v", err)
	}
}

// The database aggregates every point of the range in the buckets the service makes itself for other sources.
func TestIntegrationPostgresTimeSeriesAggregateTheWholeRange(t *testing.T) {
	dsn, source := sourceDatabase(t)
	ctx := context.Background()
	start := time.Date(2026, 3, 1, 7, 13, 5, 250_000, time.UTC)
	rnd := rand.New(rand.NewSource(1))
	var points []TimeSeriesPoint
	for i := range 4000 {
		points = append(points, TimeSeriesPoint{Timestamp: start.Add(time.Duration(i)*17*time.Minute + time.Duration(rnd.Intn(1e6))*time.Microsecond), Value: float64(rnd.Intn(1e7)) / 1e4})
	}
	var times []time.Time
	var values []float64
	for _, p := range points {
		times, values = append(times, p.Timestamp), append(values, p.Value)
	}
	end := times[len(times)-1]
	same := func(a, b TimeSeriesPoint) bool { // sums depend on the order of the additions in the last digits
		return a.Timestamp.Equal(b.Timestamp) && math.Abs(a.Value-b.Value) < 1.5e-4
	}
	for table, typ := range map[string]string{"egt": "timestamptz", "egt_local": "timestamp"} {
		if _, err := source.Exec(ctx, fmt.Sprintf(`CREATE TABLE public.%s (series_id TEXT, ts %s, value NUMERIC)`, table, typ)); err != nil {
			t.Fatal(err)
		}
		if _, err := source.Exec(ctx, fmt.Sprintf(`INSERT INTO public.%s SELECT 's', ts, value::numeric FROM unnest($1::%s[], $2::float8[]) p(ts, value)`, table, typ), times, values); err != nil {
			t.Fatal(err)
		}
		if _, err := source.Exec(ctx, fmt.Sprintf(`INSERT INTO public.%s VALUES ('s', $1, NULL), ('other', $1, 1)`, table), end); err != nil {
			t.Fatal(err)
		}
	}
	t.Setenv("ONTO_SOURCE_TELEMETRY_DSN", dsn+"&timezone=Asia/Shanghai")
	ref := objstore.ObjectRef{Type: "Aircraft", PK: "B-1"}
	exec := NewVirtualTableExecutor(secretValues{}, nil)
	t.Cleanup(exec.Close)
	for _, table := range []string{"egt", "egt_local"} {
		ont := &spec.CompiledOntology{APIName: "mro", Version: 1, Connectors: map[string]spec.Connector{"telemetry": {Kind: "postgres"}},
			ObjectTypes: map[string]*spec.ObjectType{"Aircraft": {APIName: "Aircraft", PrimaryKey: "tail", TitleProperty: "tail", PropertyOrder: []string{"tail", "egt"},
				Properties: map[string]*spec.Property{
					"tail": {APIName: "tail", Type: spec.TypeRef{Base: spec.TString}, Required: true, Sensitivity: spec.SensPublic},
					"egt": {APIName: "egt", Type: spec.TypeRef{Base: spec.TTimeSeries}, Sensitivity: spec.SensPublic,
						TimeSeries: &spec.TimeSeriesConfig{Connector: "telemetry", Table: "public." + table}},
				}}}}
		s := &Service{Ontologies: virtualStaticOnt{ont}, Authz: authz.AllowAll{}, Virtual: exec,
			Store: stubObjStore{objs: map[objstore.ObjectRef]*objstore.Object{ref: {Ref: ref, Version: 1, Props: map[string]any{"tail": "B-1", "egt": "s"}}}}}
		for _, c := range []struct {
			interval, agg string
			limit         int
		}{
			{"1h", "avg", 5000}, {"7h", "avg", 20}, {"1d", "sum", 10}, {"7d", "count", 100}, {"90m", "min", 50}, {"1d", "max", 3}, {"1d", "last", 10}, {"1d", "last", 100},
			{"", "raw", 50}, {"", "raw", 4000}, {"1h", "raw", 7},
		} {
			from := start.Add(5 * time.Hour) // inside a bucket
			res, err := s.GetTimeSeriesPoints(ctx, Caller{ID: "alice"}, "Aircraft", "B-1", "egt",
				TimeSeriesPointsRequest{From: &from, To: &end, Interval: c.interval, Agg: c.agg, Limit: c.limit})
			if err != nil {
				t.Fatalf("%s %+v: %v", table, c, err)
			}
			want := filterAndSortPoints(points, from, end)
			if c.agg != "raw" {
				d, _ := parseTimeSeriesInterval(c.interval)
				want = downsamplePoints(want, d, c.agg)
			}
			cut := len(want) > c.limit
			want = want[max(0, len(want)-c.limit):]
			if !slices.EqualFunc(res.Points, want, same) {
				t.Errorf("%s %+v: %d points from %v, want %d from %v", table, c, len(res.Points), res.Points[:1], len(want), want[:1])
			}
			if got := reflect.ValueOf(*res).FieldByName("Truncated"); !got.IsValid() || got.Bool() != cut {
				t.Errorf("%s %+v: truncated = %v, want %t", table, c, got, cut)
			}
		}
	}
}
