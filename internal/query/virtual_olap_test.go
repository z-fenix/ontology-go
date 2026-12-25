package query

import (
	"context"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/acme/ontology/internal/authz"
	"github.com/acme/ontology/internal/objstore"
	"github.com/acme/ontology/internal/pipeline"
	"github.com/acme/ontology/internal/platform/apperr"
	"github.com/acme/ontology/internal/spec"
	"github.com/acme/ontology/internal/tenant"
	"github.com/acme/ontology/internal/webhook"
)

func virtualOLAPTestOT(mode string) *spec.ObjectType {
	ot := &spec.ObjectType{
		APIName:       "TelemetryEvent",
		PrimaryKey:    "eventId",
		TitleProperty: "region",
		PropertyOrder: []string{"eventId", "region", "score", "note"},
		Properties: map[string]*spec.Property{
			"eventId": {APIName: "eventId", Column: "event_id", Type: spec.TypeRef{Base: spec.TString}, Required: true},
			"region":  {APIName: "region", Column: "region", Type: spec.TypeRef{Base: spec.TString}},
			"score":   {APIName: "score", Column: "score", Type: spec.TypeRef{Base: spec.TDouble}},
			"note":    {APIName: "note", Column: "note", Type: spec.TypeRef{Base: spec.TString}},
		},
		RestrictedView: &spec.RestrictedViewPolicy{
			Combine: "ALL",
			Rules: []spec.RestrictedViewRule{
				{Expr: "region in actor.groups"},
			},
			BypassRoles: []string{"platform_admin"},
		},
	}
	switch mode {
	case "clickhouse":
		ot.Datasource = &spec.Datasource{Connector: "ch_conn", Table: "analytics.telemetry_events", Mode: spec.DatasourceModeVirtual}
	case "mssql":
		ot.Datasource = &spec.Datasource{Connector: "mssql_conn", Table: "dbo.telemetry_events", Mode: spec.DatasourceModeVirtual}
	case "iceberg":
		ot.Datasource = &spec.Datasource{Mode: spec.DatasourceModeVirtual, Dataset: "telemetry_gold"}
	}
	return ot
}

func TestVirtualOLAPSQLDialectsAndRestrictedViewWeaving(t *testing.T) {
	actor := &authz.ActorContext{ID: "alice", Groups: []string{"APAC", "EU"}}
	q := objstore.SearchQuery{
		Where: &objstore.Where{
			And: []objstore.Where{
				{Contains: &objstore.Cmp{Field: "note", Value: "hydraulic"}},
				{Gte: &objstore.Cmp{Field: "score", Value: 80.5}},
			},
		},
		OrderBy: []objstore.OrderBy{{Field: "score", Direction: "DESC"}},
		Limit:   25,
	}

	t.Run("ClickHouse search & aggregate pushdown with RestrictedView", func(t *testing.T) {
		ot := virtualOLAPTestOT("clickhouse")
		sqlStr, args, _, err := buildVirtualSearchSQLWithActor(dialectClickHouse, nil, ot, q, objstore.KeyRange{Next: objstore.NextAny}, 26, actor)
		if err != nil {
			t.Fatalf("build clickhouse search SQL: %v", err)
		}
		for _, want := range []string{
			"`analytics`.`telemetry_events` AS source_row",
			"ilike(toString(`note`), ?)",
			"`region` IN (?, ?)",
			"toString(`score`)",
			"ORDER BY source_row.`score` DESC, source_row.`event_id` ASC LIMIT ?",
		} {
			if !strings.Contains(sqlStr, want) {
				t.Errorf("clickhouse search SQL missing %q:\n%s", want, sqlStr)
			}
		}
		if len(args) != 5 {
			t.Errorf("expected 5 clickhouse args (contains, gte, APAC, EU, limit), got %d: %v", len(args), args)
		}

		aggSQL, aggArgs, err := buildVirtualAggregateSQLWithActor(dialectClickHouse, ot, objstore.AggQuery{
			GroupBy: []string{"region"},
			Metrics: []objstore.Metric{{Op: "avg", Field: "score", Name: "avgScore"}},
			Limit:   10,
		}, actor)
		if err != nil {
			t.Fatalf("build clickhouse agg SQL: %v", err)
		}
		if !strings.Contains(aggSQL, "AVG(`score`)") || !strings.Contains(aggSQL, "`region` IN (?, ?)") || !strings.Contains(aggSQL, "LIMIT ?") {
			t.Errorf("unexpected clickhouse agg SQL: %s", aggSQL)
		}
		if len(aggArgs) != 3 {
			t.Errorf("expected 3 clickhouse agg args, got %d: %v", len(aggArgs), aggArgs)
		}
	})

	t.Run("MSSQL T-SQL @pN placeholders, OFFSET FETCH, and RestrictedView", func(t *testing.T) {
		ot := virtualOLAPTestOT("mssql")
		sqlStr, args, _, err := buildVirtualSearchSQLWithActor(dialectMSSQL, nil, ot, q, objstore.KeyRange{Next: objstore.NextAny}, 26, actor)
		if err != nil {
			t.Fatalf("build mssql search SQL: %v", err)
		}
		for _, want := range []string{
			"[dbo].[telemetry_events] AS source_row",
			"LOWER(CAST([note] AS NVARCHAR(MAX))) LIKE LOWER(@p1)",
			"[region] IN (@p3, @p4)",
			"CAST([score] AS NVARCHAR(4000))",
			"ORDER BY source_row.[score] DESC, source_row.[event_id] ASC OFFSET 0 ROWS FETCH NEXT @p5 ROWS ONLY",
		} {
			if !strings.Contains(sqlStr, want) {
				t.Errorf("mssql search SQL missing %q:\n%s", want, sqlStr)
			}
		}
		if len(args) != 5 {
			t.Errorf("expected 5 mssql args, got %d: %v", len(args), args)
		}

		// Ungrouped aggregate in MSSQL must omit OFFSET/FETCH (which requires ORDER BY).
		ungroupedSQL, _, err := buildVirtualAggregateSQLWithActor(dialectMSSQL, ot, objstore.AggQuery{
			Metrics: []objstore.Metric{{Op: "count", Name: "total"}},
		}, actor)
		if err != nil {
			t.Fatalf("build mssql ungrouped agg SQL: %v", err)
		}
		if strings.Contains(ungroupedSQL, "OFFSET") || strings.Contains(ungroupedSQL, "LIMIT") {
			t.Errorf("mssql ungrouped aggregate should not include OFFSET/LIMIT: %s", ungroupedSQL)
		}

		// Grouped aggregate in MSSQL uses ORDER BY + OFFSET 0 ROWS FETCH NEXT.
		groupedSQL, _, err := buildVirtualAggregateSQLWithActor(dialectMSSQL, ot, objstore.AggQuery{
			GroupBy: []string{"region"},
			Metrics: []objstore.Metric{{Op: "sum", Field: "score", Name: "sumScore"}},
			Limit:   20,
		}, actor)
		if err != nil {
			t.Fatalf("build mssql grouped agg SQL: %v", err)
		}
		if !strings.Contains(groupedSQL, "OFFSET 0 ROWS FETCH NEXT") {
			t.Errorf("expected OFFSET FETCH on grouped mssql aggregate: %s", groupedSQL)
		}
	})

	t.Run("Bypass role skips RestrictedView predicate weaving", func(t *testing.T) {
		admin := &authz.ActorContext{ID: "root", Roles: []string{"platform_admin"}}
		ot := virtualOLAPTestOT("clickhouse")
		sqlStr, _, _, err := buildVirtualSearchSQLWithActor(dialectClickHouse, nil, ot, objstore.SearchQuery{Limit: 5}, objstore.KeyRange{Next: objstore.NextAny}, 6, admin)
		if err != nil {
			t.Fatalf("bypass build failed: %v", err)
		}
		if strings.Contains(sqlStr, "WHERE") {
			t.Errorf("expected no WHERE clause for bypass role, got: %s", sqlStr)
		}
	})
}

type fakeIcebergRunner struct {
	lastReq pipeline.RunnerDatasetQueryRequest
	resp    *pipeline.RunnerDatasetQueryResult
}

func (f *fakeIcebergRunner) QueryDataset(_ context.Context, req pipeline.RunnerDatasetQueryRequest) (*pipeline.RunnerDatasetQueryResult, error) {
	f.lastReq = req
	return f.resp, nil
}

func TestVirtualHostedIcebergMarkingsBranchAndTimeout(t *testing.T) {
	ot := virtualOLAPTestOT("iceberg")
	ont := &spec.CompiledOntology{
		APIName:     "mro",
		ObjectTypes: map[string]*spec.ObjectType{ot.APIName: ot},
	}

	runner := &fakeIcebergRunner{
		resp: &pipeline.RunnerDatasetQueryResult{
			Dataset:    "telemetry_gold",
			Branch:     "draft-q4",
			SnapshotID: 42,
			Columns:    []string{"event_id", "region", "score", "note"},
			Rows:       [][]any{{"EV-1", "APAC", 92.5, "ok"}},
		},
	}
	exec := &VirtualTableExecutor{
		Runner:       runner,
		QueryTimeout: 5 * time.Second,
		LookupDataset: func(_ context.Context, _, _ string) (*IcebergDatasetMeta, error) {
			return &IcebergDatasetMeta{
				CatalogNamespace: "org_default_mro",
				DefaultBranch:    "main",
				Markings:         []string{"CLASSIFICATION:SECRET"},
			}, nil
		},
	}

	// 1. Caller lacking dataset CBAC Markings is blocked fail-closed with 403 MARKING_NOT_HELD.
	ctxDenied := tenant.WithBranch(objstore.WithCallerMarkings(context.Background(), []string{"CLASSIFICATION:INTERNAL"}), "draft-q4")
	ctxDenied = withVirtualActor(ctxDenied, authz.ActorContext{ID: "bob", Groups: []string{"APAC"}})
	_, _, err := exec.Search(ctxDenied, ont, ot, objstore.SearchQuery{Limit: 10})
	if ae := apperr.As(err); ae == nil || ae.HTTPStatus != http.StatusForbidden || ae.Code != "MARKING_NOT_HELD" {
		t.Fatalf("expected 403 MARKING_NOT_HELD for unauthorized iceberg dataset marking, got %v", err)
	}

	// 2. Authorized caller gets branch-scoped DuckDB SQL pushdown with RestrictedView woven in.
	ctxOK := tenant.WithBranch(objstore.WithCallerMarkings(context.Background(), []string{"CLASSIFICATION:SECRET"}), "draft-q4")
	ctxOK = withVirtualActor(ctxOK, authz.ActorContext{ID: "alice", Groups: []string{"APAC"}})
	objs, more, err := exec.Search(ctxOK, ont, ot, objstore.SearchQuery{Limit: 10})
	if err != nil {
		t.Fatalf("expected authorized iceberg search to succeed, got %v", err)
	}
	if more || len(objs) != 1 || objs[0].Ref.PK != "EV-1" {
		t.Fatalf("unexpected iceberg search results: len=%d more=%v", len(objs), more)
	}
	if runner.lastReq.Branch != "draft-q4" || !runner.lastReq.FallbackToMain {
		t.Errorf("expected X-Onto-Branch=draft-q4 with FallbackToMain=true, got branch=%q fallback=%v", runner.lastReq.Branch, runner.lastReq.FallbackToMain)
	}
	if !strings.Contains(runner.lastReq.SQL, `"iceberg_source" AS source_row`) || !strings.Contains(runner.lastReq.SQL, `"region" IN ($1)`) {
		t.Errorf("expected DuckDB iceberg SQL with woven RestrictedView, got: %s", runner.lastReq.SQL)
	}
}

func TestVirtualOLAPEgressBlockedFailClosed(t *testing.T) {
	ot := virtualOLAPTestOT("clickhouse")
	ont := &spec.CompiledOntology{
		APIName: "mro",
		Connectors: map[string]spec.Connector{
			"ch_conn": {Kind: "clickhouse", DSNRef: "env://TEST_CH_DSN"},
		},
		ObjectTypes: map[string]*spec.ObjectType{ot.APIName: ot},
	}
	t.Setenv("TEST_CH_DSN", "clickhouse://user:pw@forbidden.example.com:9000/default")
	exec := &VirtualTableExecutor{
		Secrets: webhook.EnvSecrets{},
		Egress:  nil, // nil EgressStore refuses all dsnRef external databases fail-closed
	}
	_, _, err := exec.Search(context.Background(), ont, ot, objstore.SearchQuery{Limit: 5})
	if ae := apperr.As(err); ae == nil || ae.HTTPStatus != http.StatusServiceUnavailable || ae.Code != "VIRTUAL_CONNECTOR_UNAVAILABLE" {
		t.Fatalf("expected 503 VIRTUAL_CONNECTOR_UNAVAILABLE when egress policy rejects clickhouse dsnRef, got %v", err)
	}
}
