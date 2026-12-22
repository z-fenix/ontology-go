//go:build integration

package query

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/acme/ontology/internal/authz"
	"github.com/acme/ontology/internal/objstore"
	"github.com/acme/ontology/internal/search"
)

func TestIntegrationPgVectorFacetsPaginationRerankAndScenarioFusion(t *testing.T) {
	s, az, apply := indexedService(t)
	ctx := context.Background()

	// Enable VisibilityPushdown via setAuthz.
	s.Visible = &authz.VisibleSets{Lister: az}
	// Seed 4 WorkOrders in baseline PostgreSQL (Alice can see WO-101, WO-102, WO-103; NOT WO-104).
	apply(
		objstore.Edit{Op: objstore.OpCreate, Ref: objstore.ObjectRef{Type: "WorkOrder", PK: "WO-101"}, Changes: map[string]any{"summary": "turbine hydraulic pump Alpha", "status": "OPEN", "tailNumber": "B-1001", "priority": int64(1), "estimatedCost": 1200.0}},
		objstore.Edit{Op: objstore.OpCreate, Ref: objstore.ObjectRef{Type: "WorkOrder", PK: "WO-102"}, Changes: map[string]any{"summary": "turbine hydraulic valve Beta", "status": "OPEN", "tailNumber": "B-1002", "priority": int64(2), "estimatedCost": 4500.0}},
		objstore.Edit{Op: objstore.OpCreate, Ref: objstore.ObjectRef{Type: "WorkOrder", PK: "WO-103"}, Changes: map[string]any{"summary": "turbine hydraulic hose Gamma", "status": "DONE", "tailNumber": "B-1003", "priority": int64(3), "estimatedCost": 9000.0}},
		objstore.Edit{Op: objstore.OpCreate, Ref: objstore.ObjectRef{Type: "WorkOrder", PK: "WO-104"}, Changes: map[string]any{"summary": "turbine hydraulic secret Delta", "status": "DONE", "tailNumber": "B-1004", "priority": int64(1), "estimatedCost": 9999.0}},
	)
	az.visible["user:alice"]["WO-101"] = true
	az.visible["user:alice"]["WO-102"] = true
	az.visible["user:alice"]["WO-103"] = true

	// Wait until built-in pgvector text index covers the seeded objects.
	var p1 *SearchResultPage
	var err error
	for deadline := time.Now().Add(15 * time.Second); ; time.Sleep(100 * time.Millisecond) {
		p1, err = s.TextSearch(ctx, alice, "WorkOrder", TextSearchRequest{
			Query:    "turbine hydraulic",
			PageSize: 2,
			Facets:   []FacetRequest{{Field: "status"}},
		})
		if err != nil {
			t.Fatal(err)
		}
		if (!p1.IndexIncomplete && p1.TotalCount == 3) || time.Now().After(deadline) {
			break
		}
	}

	// 1. Security-trimmed facets & cursor pagination on pgvector.
	if p1.TotalCount != 3 || len(p1.Data) != 2 || p1.NextPageToken == "" {
		t.Fatalf("page 1: total=%d len=%d token=%q data=%+v", p1.TotalCount, len(p1.Data), p1.NextPageToken, p1.Data)
	}
	statusCounts := map[string]int64{}
	for _, b := range p1.Facets["status"] {
		statusCounts[b.Value] = b.Count
	}
	// WO-104 (DONE, hidden) MUST NOT be counted -> OPEN=2, DONE=1.
	if statusCounts["OPEN"] != 2 || statusCounts["DONE"] != 1 {
		t.Fatalf("expected security-trimmed facets OPEN=2 DONE=1, got %+v", statusCounts)
	}

	p2, err := s.TextSearch(ctx, alice, "WorkOrder", TextSearchRequest{
		Query:     "turbine hydraulic",
		PageSize:  2,
		PageToken: p1.NextPageToken,
		Facets:    []FacetRequest{{Field: "status"}},
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(p2.Data) != 1 || p2.NextPageToken != "" {
		t.Fatalf("page 2: len=%d nextToken=%q data=%+v", len(p2.Data), p2.NextPageToken, p2.Data)
	}
	if p2.Data[0].PK == p1.Data[0].PK || p2.Data[0].PK == p1.Data[1].PK {
		t.Fatalf("page 2 overlapped with page 1: p1=%v p2=%v", p1.Data, p2.Data)
	}

	// Confidential facet blocked with 403 FIELD_NOT_PERMITTED.
	if _, err := s.TextSearch(ctx, alice, "WorkOrder", TextSearchRequest{
		Query:  "turbine",
		Facets: []FacetRequest{{Field: "estimatedCost"}},
	}); !isCode(err, "FIELD_NOT_PERMITTED") {
		t.Fatalf("expected FIELD_NOT_PERMITTED on confidential facet, got %v", err)
	}

	// 2. Rerank fail-closed (503) & mock HTTP Reranker reordering.
	if _, err := s.TextSearch(ctx, alice, "WorkOrder", TextSearchRequest{
		Query:  "turbine hydraulic",
		Rerank: true,
	}); !isCode(err, "RERANK_NOT_CONFIGURED") {
		t.Fatalf("expected RERANK_NOT_CONFIGURED, got %v", err)
	}

	rerankSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var req struct {
			Documents []string `json:"documents"`
		}
		_ = json.NewDecoder(r.Body).Decode(&req)
		// Reverse order so the last candidate becomes #1.
		results := make([]map[string]any, len(req.Documents))
		for i := range req.Documents {
			results[i] = map[string]any{"index": len(req.Documents) - 1 - i, "relevance_score": float64(len(req.Documents)-i) * 0.25}
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"results": results})
	}))
	defer rerankSrv.Close()
	s.Reranker = &search.HTTPReranker{URL: rerankSrv.URL}

	rerankedPage, err := s.TextSearch(ctx, alice, "WorkOrder", TextSearchRequest{
		Query:    "turbine hydraulic",
		PageSize: 3,
		Rerank:   true,
	})
	if err != nil {
		t.Fatalf("pgvector rerank failed: %v", err)
	}
	if !rerankedPage.Reranked || len(rerankedPage.Data) != 3 || rerankedPage.Data[0].PK == p1.Data[0].PK {
		t.Fatalf("expected reranked order to differ from baseline top hit, got %+v", rerankedPage.Data)
	}
	s.Reranker = nil

	// 3. CoW Scenario overlay fusion on pgvector (CREATE + MODIFY + DELETE) under OpenFGA VisibilityPushdown!
	scenarios := &objstore.PGScenarioStore{DB: testPool(t)}
	s.Scenarios = scenarios
	ont := s.Ontologies.(fakeOnt).o
	scMeta, err := scenarios.CreateScenario(ctx, objstore.ScenarioMeta{
		Ontology:        ont.APIName,
		BaseOntologyVer: ont.Version,
		Name:            "PgVectorScenarioSearch",
		CreatedBy:       "alice",
	})
	if err != nil {
		t.Fatal(err)
	}
	_, err = scenarios.AppendScenarioAction(ctx, ont.APIName, scMeta.ScenarioID,
		objstore.ScenarioActionEntry{ActionRID: "ri.action-run.pgv1", ActionType: "create", ActorID: "alice"},
		[]objstore.ScenarioObjectOverlay{
			{
				ObjectType: "WorkOrder", ObjectPK: "WO-101", BaseVersion: 1, SimVersion: 2, Op: objstore.OpDelete, Deleted: true,
			},
			{
				ObjectType: "WorkOrder", ObjectPK: "WO-SCN-NEW", BaseVersion: 0, SimVersion: 1, Op: objstore.OpCreate,
				FullProps: map[string]any{
					"id":            "WO-SCN-NEW",
					"summary":       "QuantumTurbineBlade99 hydraulic overhaul",
					"status":        "OPEN",
					"tailNumber":    "B-9999",
					"priority":      int64(1),
					"estimatedCost": 3300.0,
				},
			},
		}, nil)
	if err != nil {
		t.Fatal(err)
	}

	scCtx, err := s.WithScenario(ctx, ont.APIName, scMeta.ScenarioID, alice)
	if err != nil {
		t.Fatal(err)
	}

	// TextSearch in Scenario MUST find WO-SCN-NEW and reflect tailNumber=B-9999 facet!
	scText, err := s.TextSearch(scCtx, alice, "WorkOrder", TextSearchRequest{
		Query:  "QuantumTurbineBlade99",
		Facets: []FacetRequest{{Field: "tailNumber"}},
	})
	if err != nil {
		t.Fatalf("pgvector Scenario TextSearch failed: %v", err)
	}
	if len(scText.Data) != 1 || scText.Data[0].PK != "WO-SCN-NEW" {
		t.Fatalf("expected WO-SCN-NEW in pgvector Scenario TextSearch, got %+v", scText.Data)
	}
	if len(scText.Facets["tailNumber"]) != 1 || scText.Facets["tailNumber"][0].Value != "B-9999" {
		t.Fatalf("expected B-9999 facet in Scenario search, got %+v", scText.Facets)
	}

	// HybridSearch in Scenario MUST find WO-SCN-NEW AND exclude deleted WO-101!
	scHybrid, err := s.HybridSearch(scCtx, alice, "WorkOrder", HybridSearchRequest{
		Query:    "QuantumTurbineBlade99 hydraulic",
		PageSize: 10,
	})
	if err != nil {
		t.Fatalf("pgvector Scenario HybridSearch failed: %v", err)
	}
	if !containsHit(scHybrid.Data, "WO-SCN-NEW") {
		t.Fatalf("expected WO-SCN-NEW in pgvector Scenario HybridSearch, got %+v", scHybrid.Data)
	}
	if containsHit(scHybrid.Data, "WO-101") {
		t.Fatalf("deleted WO-101 leaked into pgvector Scenario HybridSearch")
	}

	// Baseline TextSearch (without Scenario) MUST NOT find WO-SCN-NEW AND shared index MUST NOT contain it!
	baseCheck, err := s.TextSearch(ctx, alice, "WorkOrder", TextSearchRequest{Query: "QuantumTurbineBlade99"})
	if err != nil {
		t.Fatal(err)
	}
	if len(baseCheck.Data) != 0 {
		t.Fatalf("Scenario-created WO-SCN-NEW leaked into baseline search: %+v", baseCheck.Data)
	}
	var leakedCount int
	if err := testPool(t).QueryRow(ctx, `SELECT count(*) FROM obj_vector.object_embedding WHERE pk = 'WO-SCN-NEW'`).Scan(&leakedCount); err != nil {
		t.Fatal(err)
	}
	if leakedCount != 0 {
		t.Fatalf("Scenario-created WO-SCN-NEW polluted shared obj_vector.object_embedding (rows=%d)", leakedCount)
	}
}
