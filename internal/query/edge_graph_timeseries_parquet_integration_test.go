//go:build integration

package query

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"math"
	"os"
	"testing"
	"testing/fstest"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/parquet-go/parquet-go"

	"github.com/acme/ontology/internal/authz"
	"github.com/acme/ontology/internal/objstore"
	"github.com/acme/ontology/internal/spec"
	"github.com/acme/ontology/internal/tenant"
)

func TestIntegrationEdgeSemanticsWeightedGraphAndParquetExportRLS(t *testing.T) {
	dsn := os.Getenv("ONTO_TEST_DSN")
	if dsn == "" {
		t.Skip("ONTO_TEST_DSN not set")
	}
	baseCtx := context.Background()
	pool, err := pgxpool.New(baseCtx, dsn)
	if err != nil {
		t.Fatal(err)
	}
	defer pool.Close()

	suffix := fmt.Sprintf("%d", time.Now().UnixNano()%1_000_000)
	orgID := "org_edge_" + suffix
	ontName := "edge_it_" + suffix
	ctx := tenant.WithOrg(baseCtx, orgID)

	files, ldiags := spec.LoadFS(fstest.MapFS{
		"ontology.yaml": {Data: []byte(fmt.Sprintf(`
ontology:
  apiName: %s
  displayName: Edge Semantics IT
  connectors:
    erp: { kind: postgres, dsnRef: env://ERP_DSN }
`, ontName))},
		"types.yaml": {Data: []byte(`
objectTypes:
  - apiName: Hub
    displayName: Hub
    primaryKey: id
    titleProperty: name
    properties:
      id: { type: string, required: true }
      name: { type: string, required: true }
      totalTransitCost:
        type: double
        derived:
          aggregate:
            link: outbound
            op: sum
            edgeProperty: transitCost
`)},
		"links.yaml": {Data: []byte(`
linkTypes:
  - apiName: route
    displayName: Route
    from: { objectType: Hub, apiName: outbound, cardinality: MANY }
    to: { objectType: Hub, apiName: inbound, cardinality: MANY }
    joinTable:
      connector: erp
      table: hub_routes
      fromColumn: from_pk
      toColumn: to_pk
    properties:
      region: { type: string }
      transitCost: { type: double }
      marginPct:
        type: double
        maskingPolicy:
          combine: ALL
          maskMode: NULL
          rules:
            - "region == actor.attributes.region"
`)},
	}, ".")
	if ldiags.HasErrors(false) {
		t.Fatalf("load: %v", ldiags)
	}
	ont, cdiags := spec.Compile(files)
	if cdiags.HasErrors(false) {
		t.Fatalf("compile: %v", cdiags)
	}
	ont.Version = 1

	stmts, err := objstore.PlanDDL(nil, ont)
	if err != nil {
		t.Fatalf("plan DDL: %v", err)
	}
	for _, stmt := range stmts {
		if _, err := pool.Exec(baseCtx, stmt); err != nil {
			t.Fatalf("apply DDL: %v\n%s", err, stmt)
		}
	}
	hubTbl := ont.ObjectTypes["Hub"].TableName
	linkTbl := ont.LinkTypes["route"].TableName
	t.Cleanup(func() {
		_, _ = pool.Exec(baseCtx, fmt.Sprintf("DROP TABLE IF EXISTS %s CASCADE", linkTbl))
		_, _ = pool.Exec(baseCtx, fmt.Sprintf("DROP TABLE IF EXISTS %s CASCADE", hubTbl))
		_, _ = pool.Exec(baseCtx, `DELETE FROM query.export_job WHERE org_id = $1`, orgID)
		_, _ = pool.Exec(baseCtx, `DELETE FROM edits.scenario_link_overlay WHERE org_id = $1`, orgID)
		_, _ = pool.Exec(baseCtx, `DELETE FROM edits.scenario WHERE org_id = $1`, orgID)
	})

	// Seed Hub objects and weighted/masked join-table edges inside strict RLS tenant transaction.
	if err := tenant.WithTx(ctx, pool, func(tx pgx.Tx) error {
		for _, id := range []string{"A", "B", "C"} {
			if _, err := tx.Exec(ctx, fmt.Sprintf(
				`INSERT INTO %s (_org_id, _pk, _rid, _version, _markings, _deleted, "id", "name") VALUES ($1, $2, $3, 1, '{}', false, $2, $4)`,
				hubTbl), orgID, id, "ri.hub."+id, "Hub-"+id); err != nil {
				return err
			}
		}
		edges := []struct {
			from, to, region string
			cost, margin     float64
		}{
			{"A", "C", "EMEA", 10.0, 25.0},
			{"A", "B", "APAC", 2.0, 12.0},
			{"B", "C", "APAC", 3.0, 18.0},
		}
		for _, e := range edges {
			if _, err := tx.Exec(ctx, fmt.Sprintf(
				`INSERT INTO %s (_org_id, from_pk, to_pk, _source, _deleted, "region", "transit_cost", "margin_pct") VALUES ($1, $2, $3, 'EDIT', false, $4, $5, $6)`,
				linkTbl), orgID, e.from, e.to, e.region, e.cost, e.margin); err != nil {
				return err
			}
		}
		return nil
	}); err != nil {
		t.Fatalf("seed hubs & routes: %v", err)
	}

	pgStore := objstore.New(pool)
	expStore := NewPGExportStore(pool)
	svc := &Service{
		Ontologies: staticActionOnt{ont},
		Store:      pgStore,
		Authz:      authz.AllowAll{},
		Exports:    expStore,
	}

	apacCaller := Caller{
		ID:         "alice",
		OrgID:      orgID,
		Groups:     []string{"ops"},
		Clearance:  "INTERNAL",
		Attributes: map[string]any{"region": "APAC"},
	}

	// 1. derived.aggregate.edgeProperty: Hub A totalTransitCost = 10.0 + 2.0 = 12.0
	hubA, _, err := svc.Get(ctx, apacCaller, nil, "Hub", "A")
	if err != nil {
		t.Fatalf("Get Hub A failed: %v", err)
	}
	if got, _ := hubA.Properties["totalTransitCost"].(float64); math.Abs(got-12.0) > 1e-6 {
		t.Fatalf("expected derived edge aggregate totalTransitCost=12.0, got %v", hubA.Properties["totalTransitCost"])
	}

	// 2. LT010 edge masking on Links: APAC caller sees marginPct on A->B (APAC), but A->C (EMEA) masks marginPct!
	linksPage, err := svc.Links(ctx, apacCaller, nil, "Hub", "A", "outbound", 20)
	if err != nil {
		t.Fatalf("Links Hub A outbound failed: %v", err)
	}
	for _, lv := range linksPage.Data {
		switch lv.PK {
		case "B":
			if lv.LinkProperties["marginPct"] == nil {
				t.Fatalf("expected APAC caller to see marginPct on A->B, got %+v", lv.LinkProperties)
			}
		case "C":
			if lv.LinkProperties["marginPct"] != nil {
				t.Fatalf("expected EMEA edge marginPct masked to nil for APAC caller, got %+v", lv.LinkProperties)
			}
		}
	}

	// 3. Anti-side-channel SearchAround.EdgeWhere: filtering marginPct > 20 MUST NOT return C (whose marginPct=25 is EMEA-masked)!
	saPage, err := svc.ObjectSetSearch(ctx, apacCaller, ObjectSetSearchRequest{
		ObjectSet: objstore.ObjectSetDef{
			SearchAround: &objstore.SearchAroundObjectSet{
				From: objstore.ObjectSetDef{
					Filter: &objstore.FilterObjectSet{
						From:  objstore.ObjectSetDef{Base: &objstore.BaseObjectSet{ObjectType: "Hub"}},
						Where: &objstore.Where{Eq: &objstore.Cmp{Field: "id", Value: "A"}},
					},
				},
				Link:      "outbound",
				EdgeWhere: &objstore.Where{Gt: &objstore.Cmp{Field: "marginPct", Value: 20.0}},
			},
		},
	})
	if err != nil {
		t.Fatalf("ObjectSetSearch with masked edgeWhere failed: %v", err)
	}
	if len(saPage.Data) != 0 {
		t.Fatalf("side-channel leak: EMEA-masked edge matched marginPct > 20 for APAC caller: %+v", saPage.Data)
	}

	// Filtering marginPct >= 10 DOES return B (APAC edge marginPct=12)!
	saPage2, err := svc.ObjectSetSearch(ctx, apacCaller, ObjectSetSearchRequest{
		ObjectSet: objstore.ObjectSetDef{
			SearchAround: &objstore.SearchAroundObjectSet{
				From: objstore.ObjectSetDef{
					Filter: &objstore.FilterObjectSet{
						From:  objstore.ObjectSetDef{Base: &objstore.BaseObjectSet{ObjectType: "Hub"}},
						Where: &objstore.Where{Eq: &objstore.Cmp{Field: "id", Value: "A"}},
					},
				},
				Link:      "outbound",
				EdgeWhere: &objstore.Where{Gte: &objstore.Cmp{Field: "marginPct", Value: 10.0}},
			},
		},
	})
	if err != nil || len(saPage2.Data) != 1 || saPage2.Data[0].PK != "B" {
		t.Fatalf("expected only Hub B for APAC edgeWhere marginPct>=10, got err=%v data=%+v", err, saPage2.Data)
	}

	// 4. Weighted Dijkstra shortest path over PG join table picks A -> B -> C (weight 5.0) over direct A -> C (weight 10.0)
	sp, err := svc.ShortestPath(ctx, apacCaller, ShortestPathRequest{
		From:           GraphNodeRef{ObjectType: "Hub", PK: "A"},
		To:             GraphNodeRef{ObjectType: "Hub", PK: "C"},
		LinkTypes:      []string{"outbound"},
		WeightProperty: "transitCost",
	})
	if err != nil || !sp.Found || sp.Hops != 2 || sp.TotalWeight == nil || math.Abs(*sp.TotalWeight-5.0) > 1e-6 {
		t.Fatalf("expected weighted shortest path A->B->C (5.0), got err=%v res=%+v", err, sp)
	}

	// 5. Governed Parquet export persists format='parquet' into PostgreSQL query.export_job (migration 000117) and round-trips via parquet-go!
	expOut, err := svc.ExportObjects(ctx, apacCaller, ExportRequest{
		ObjectType:    "Hub",
		Format:        "parquet",
		Justification: "Integration parquet export verification",
	})
	if err != nil {
		t.Fatalf("ExportObjects parquet failed: %v", err)
	}
	if expOut.Job == nil || expOut.Job.Format != "parquet" || expOut.Job.RowCount != 3 {
		t.Fatalf("unexpected persisted parquet export job: %+v", expOut.Job)
	}
	loadedJob, err := expStore.GetExportJob(ctx, ontName, expOut.Job.ID)
	if err != nil || loadedJob.Format != "parquet" {
		t.Fatalf("GetExportJob parquet from PG failed: job=%+v err=%v", loadedJob, err)
	}

	pf, err := parquet.OpenFile(bytes.NewReader(expOut.Data), int64(len(expOut.Data)))
	if err != nil {
		t.Fatalf("parquet.OpenFile failed: %v", err)
	}
	rd := parquet.NewReader(pf)
	defer func() { _ = rd.Close() }()
	count := 0
	for {
		row := map[string]any{}
		if err := rd.Read(&row); err != nil {
			if err == io.EOF {
				break
			}
			t.Fatalf("parquet read failed: %v", err)
		}
		count++
	}
	if count != 3 {
		t.Fatalf("expected 3 rows in parquet export, got %d", count)
	}
}
