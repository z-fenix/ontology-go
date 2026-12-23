//go:build integration

package objstore

import (
	"context"
	"os"
	"testing"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/acme/ontology/internal/spec"
)

func TestIntegrationPostGISGeoShapePredicatesAndIsValid(t *testing.T) {
	dsn := os.Getenv("ONTO_TEST_DSN")
	if dsn == "" {
		t.Skip("ONTO_TEST_DSN not set")
	}
	ctx := context.Background()
	pool, err := pgxpool.New(ctx, dsn)
	if err != nil {
		t.Fatal(err)
	}
	defer pool.Close()

	ont := &spec.CompiledOntology{
		APIName: "geoshape_it",
		ObjectTypes: map[string]*spec.ObjectType{
			"Zone": {
				APIName:       "Zone",
				TableName:     "obj.geoshape_it__zone",
				PrimaryKey:    "id",
				Datasource:    &spec.Datasource{Connector: "geo_db", Table: "zones", ConflictStrategy: spec.ApplyUserEdits},
				PropertyOrder: []string{"id", "name", "center", "boundary"},
				Properties: map[string]*spec.Property{
					"id":       {APIName: "id", Type: spec.TypeRef{Base: spec.TString}, Column: "id", Required: true},
					"name":     {APIName: "name", Type: spec.TypeRef{Base: spec.TString}, Column: "name"},
					"center":   {APIName: "center", Type: spec.TypeRef{Base: spec.TGeoPoint}, Column: "center"},
					"boundary": {APIName: "boundary", Type: spec.TypeRef{Base: spec.TGeoShape}, Column: "boundary"},
				},
			},
		},
	}

	_, _ = pool.Exec(ctx, `DROP TABLE IF EXISTS obj.geoshape_it__zone CASCADE`)
	t.Cleanup(func() { _, _ = pool.Exec(context.Background(), `DROP TABLE IF EXISTS obj.geoshape_it__zone CASCADE`) })

	ddl, err := GenerateDDL(ont)
	if err != nil {
		t.Fatal(err)
	}
	for _, stmt := range ddl {
		if _, err := pool.Exec(ctx, stmt); err != nil {
			t.Fatalf("DDL failed: %v\n%s", err, stmt)
		}
	}

	store := New(pool)
	inner := map[string]any{
		"type": "Polygon",
		"coordinates": [][][]float64{{
			{103.85, 1.25}, {103.95, 1.25}, {103.95, 1.35}, {103.85, 1.35}, {103.85, 1.25},
		}},
	}
	overlap := map[string]any{
		"type": "Polygon",
		"coordinates": [][][]float64{{
			{103.95, 1.35}, {104.10, 1.35}, {104.10, 1.50}, {103.95, 1.50}, {103.95, 1.35},
		}},
	}
	far := map[string]any{
		"type": "Polygon",
		"coordinates": [][][]float64{{
			{110.0, 20.0}, {110.2, 20.0}, {110.2, 20.2}, {110.0, 20.2}, {110.0, 20.0},
		}},
	}

	tx, err := pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	_, err = store.UpsertFromSource(ctx, tx, ont, "Zone", []SourceRow{
		{PK: "Z1", Props: map[string]any{"id": "Z1", "name": "Inner", "center": map[string]any{"lat": 1.30, "lon": 103.90}, "boundary": inner}},
		{PK: "Z2", Props: map[string]any{"id": "Z2", "name": "Overlap", "center": map[string]any{"lat": 1.42, "lon": 104.02}, "boundary": overlap}},
		{PK: "Z3", Props: map[string]any{"id": "Z3", "name": "Far", "center": map[string]any{"lat": 20.1, "lon": 110.1}, "boundary": far}},
	})
	if err != nil {
		_ = tx.Rollback(ctx)
		t.Fatalf("UpsertFromSource: %v", err)
	}
	if err := tx.Commit(ctx); err != nil {
		t.Fatal(err)
	}

	// Verify round-trip read returns valid GeoJSON map.
	got, err := store.Get(ctx, ont, ObjectRef{Type: "Zone", PK: "Z1"})
	if err != nil {
		t.Fatalf("Get Z1: %v", err)
	}
	if b, ok := got.Props["boundary"].(map[string]any); !ok || b["type"] != "Polygon" {
		t.Fatalf("expected GeoJSON Polygon on Z1, got %#v", got.Props["boundary"])
	}

	fence := map[string]any{
		"type": "Polygon",
		"coordinates": [][][]float64{{
			{103.80, 1.20}, {104.00, 1.20}, {104.00, 1.40}, {103.80, 1.40}, {103.80, 1.20},
		}},
	}

	// 1. withinPolygon matches only Z1
	res, _, err := store.Search(ctx, ont, "Zone", SearchQuery{
		Where: &Where{WithinPolygon: &GeoShapeCmp{Field: "boundary", Shape: fence}},
	})
	if err != nil || len(res) != 1 || res[0].Ref.PK != "Z1" {
		t.Fatalf("withinPolygon got %d rows (err=%v), want [Z1]", len(res), err)
	}

	// 2. intersects matches Z1 and Z2
	res, _, err = store.Search(ctx, ont, "Zone", SearchQuery{
		Where: &Where{Intersects: &GeoShapeCmp{Field: "boundary", Shape: fence}},
	})
	if err != nil || len(res) != 2 {
		t.Fatalf("intersects got %d rows (err=%v), want 2", len(res), err)
	}

	// 3. geoContains matches Z1 for point inside Z1
	pt := map[string]any{"type": "Point", "coordinates": []float64{103.90, 1.30}}
	res, _, err = store.Search(ctx, ont, "Zone", SearchQuery{
		Where: &Where{GeoContains: &GeoShapeCmp{Field: "boundary", Shape: pt}},
	})
	if err != nil || len(res) != 1 || res[0].Ref.PK != "Z1" {
		t.Fatalf("geoContains got %d rows (err=%v), want [Z1]", len(res), err)
	}

	// 4. withinDistance on geoshape matches Z1 & Z2 near (1.30, 103.90) within 25km
	res, _, err = store.Search(ctx, ont, "Zone", SearchQuery{
		Where: &Where{WithinDistance: &WithinDistanceCmp{Field: "boundary", Center: GeoPoint{Lat: 1.30, Lon: 103.90}, DistanceMeters: 25000}},
	})
	if err != nil || len(res) != 2 {
		t.Fatalf("withinDistance on geoshape got %d rows (err=%v), want 2", len(res), err)
	}
}
