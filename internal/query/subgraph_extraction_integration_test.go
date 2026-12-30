//go:build integration

package query

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"testing"
	"testing/fstest"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/acme/ontology/internal/action"
	"github.com/acme/ontology/internal/auth"
	"github.com/acme/ontology/internal/authz"
	"github.com/acme/ontology/internal/media"
	"github.com/acme/ontology/internal/objstore"
	"github.com/acme/ontology/internal/spec"
	"github.com/acme/ontology/internal/tenant"
)

type staticActionOnt struct{ o *spec.CompiledOntology }

func (s staticActionOnt) Active(context.Context) (*spec.CompiledOntology, error) { return s.o, nil }
func (s staticActionOnt) Get(_ context.Context, v int64) (*spec.CompiledOntology, error) {
	return s.o, nil
}

func TestIntegrationMediaSubgraphAtomicCommitAndScenarioStaging(t *testing.T) {
	dsn := os.Getenv("ONTO_TEST_DSN")
	if dsn == "" {
		t.Skip("ONTO_TEST_DSN not set")
	}
	baseCtx := context.Background()
	pool, err := pgxpool.New(baseCtx, dsn)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(pool.Close)

	suffix := fmt.Sprintf("%d", time.Now().UnixNano()%1_000_000)
	orgID := "org_subg_" + suffix
	ontName := "subg_it_" + suffix
	ctx := tenant.WithOrg(baseCtx, orgID)

	files, ldiags := spec.LoadFS(fstest.MapFS{
		"ontology.yaml": &fstest.MapFile{Data: []byte(fmt.Sprintf("ontology:\n  apiName: %s\n  displayName: Subgraph IT\n", ontName))},
		"objects.yaml": &fstest.MapFile{Data: []byte(`objectTypes:
  - apiName: PurchaseOrder
    primaryKey: poId
    titleProperty: vendor
    properties:
      poId: { type: string, required: true }
      vendor: { type: string }
      totalAmount: { type: double }
  - apiName: POLineItem
    primaryKey: lineId
    titleProperty: sku
    properties:
      lineId: { type: string, required: true }
      poId: { type: string }
      sku: { type: string }
      amount: { type: double }
`)},
		"links.yaml": &fstest.MapFile{Data: []byte(`linkTypes:
  - apiName: poHasLines
    from: { objectType: PurchaseOrder, apiName: lines, cardinality: MANY }
    to: { objectType: POLineItem, apiName: po, cardinality: ONE }
    foreignKey:
      on: POLineItem
      property: poId
`)},
		"actions.yaml": &fstest.MapFile{Data: []byte(`actionTypes:
  - apiName: createPO
    displayName: Create PO
    parameters:
      poId: { type: string, required: true }
      vendor: { type: string, required: true }
      totalAmount: { type: double, required: true }
    rules:
      - createObject:
          objectType: PurchaseOrder
          set:
            poId: "{{poId}}"
            vendor: "{{vendor}}"
            totalAmount: "{{totalAmount}}"
  - apiName: addPOLine
    displayName: Add PO Line
    parameters:
      lineId: { type: string, required: true }
      poId: { type: string, required: true }
      sku: { type: string, required: true }
      amount: { type: double, required: true }
    rules:
      - createObject:
          objectType: POLineItem
          set:
            lineId: "{{lineId}}"
            poId: "{{poId}}"
            sku: "{{sku}}"
            amount: "{{amount}}"
`)},
	}, ".")
	if ldiags.HasErrors(false) {
		t.Fatalf("load spec: %v", ldiags)
	}
	ont, diags := spec.Compile(files)
	if diags.HasErrors(false) {
		t.Fatalf("compile spec: %v", diags)
	}
	ont.Version = 1

	poOT := ont.ObjectTypes["PurchaseOrder"]
	lnOT := ont.ObjectTypes["POLineItem"]
	poTbl := poOT.TableName
	lnTbl := lnOT.TableName
	poIDCol := objstore.ColumnName(poOT.Properties["poId"])
	lnPoCol := objstore.ColumnName(lnOT.Properties["poId"])
	stmts, err := objstore.PlanDDL(nil, ont)
	if err != nil {
		t.Fatalf("plan DDL: %v", err)
	}
	for _, stmt := range stmts {
		if _, err := pool.Exec(baseCtx, stmt); err != nil {
			t.Fatalf("apply DDL: %v\n%s", err, stmt)
		}
	}
	t.Cleanup(func() {
		_, _ = pool.Exec(baseCtx, fmt.Sprintf("DROP TABLE IF EXISTS %s CASCADE", lnTbl))
		_, _ = pool.Exec(baseCtx, fmt.Sprintf("DROP TABLE IF EXISTS %s CASCADE", poTbl))
		_, _ = pool.Exec(baseCtx, `DELETE FROM media.extraction_draft WHERE org_id = $1 AND ontology = $2`, orgID, ontName)
		_, _ = pool.Exec(baseCtx, `DELETE FROM media.extraction_pipeline WHERE org_id = $1 AND ontology = $2`, orgID, ontName)
		_, _ = pool.Exec(baseCtx, `DELETE FROM media.chunk WHERE org_id = $1`, orgID)
		_, _ = pool.Exec(baseCtx, `DELETE FROM media.document WHERE org_id = $1 AND ontology = $2`, orgID, ontName)
		_, _ = pool.Exec(baseCtx, `DELETE FROM media.media_set WHERE org_id = $1 AND ontology = $2`, orgID, ontName)
		_, _ = pool.Exec(baseCtx, `DELETE FROM edits.scenario_edit WHERE org_id = $1`, orgID)
		_, _ = pool.Exec(baseCtx, `DELETE FROM edits.scenario WHERE org_id = $1`, orgID)
		_, _ = pool.Exec(baseCtx, `DELETE FROM edits.outbox WHERE org_id = $1 AND ontology = $2`, orgID, ontName)
		_, _ = pool.Exec(baseCtx, `DELETE FROM edits.object_edit WHERE org_id = $1`, orgID)
		_, _ = pool.Exec(baseCtx, `DELETE FROM edits.action_run WHERE org_id = $1`, orgID)
	})

	// Mount real action-service wired to PGStore + PGCommitter (which implements Scenarios).
	pgStore := objstore.New(pool)
	committer := action.NewPGCommitter(pool, pgStore)
	actEngine := &action.Engine{
		Ontologies: staticActionOnt{ont},
		Objects:    pgStore,
		Authz:      authz.AllowAll{},
		Committer:  committer,
		Scenarios:  &objstore.PGScenarioStore{DB: pool},
	}
	actHandler := &action.Handler{
		Engine:   actEngine,
		Ontology: ontName,
		Identity: func(*http.Request) (action.Actor, error) {
			return action.Actor{ID: "alice", Kind: action.ActorUser, OrgID: orgID, Groups: []string{"sys_admin"}}, nil
		},
	}
	actSrv := httptest.NewServer(actHandler.Routes())
	t.Cleanup(actSrv.Close)

	// Mount real query-service media routes pointing at actSrv.
	embedRouter := &media.EmbedderRouter{DefaultMode: media.EmbeddingModeDeterministic, Dim: media.DefaultEmbeddingDim}
	mediaStore := media.NewStore(pool, embedRouter)
	mediaStore.OntologyProvider = func(context.Context, string) (*spec.CompiledOntology, error) { return ont, nil }
	svc := &Service{
		Ontologies:       staticActionOnt{ont},
		Store:            pgStore,
		Authz:            authz.AllowAll{},
		Media:            mediaStore,
		Vision:           &media.VisionExtractor{},
		ActionServiceURL: actSrv.URL,
	}
	qh := &Handler{
		Service:  svc,
		Ontology: ontName,
		Auth:     auth.HeaderAuthenticator{},
	}
	qSrv := httptest.NewServer(qh.Routes())
	t.Cleanup(qSrv.Close)

	doJSON := func(method, path string, body any) (*http.Response, map[string]any) {
		raw, _ := json.Marshal(body)
		req, _ := http.NewRequestWithContext(ctx, method, qSrv.URL+path, bytes.NewReader(raw))
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("X-Actor", "alice")
		req.Header.Set("X-Org-Id", orgID)
		req.Header.Set("X-Actor-Groups", "sys_admin")
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatalf("%s %s failed: %v", method, path, err)
		}
		defer resp.Body.Close()
		var out map[string]any
		_ = json.NewDecoder(resp.Body).Decode(&out)
		return resp, out
	}

	// 1. Create media set + ingest markdown purchase order with line items table.
	resp, msOut := doJSON(http.MethodPost, "/api/v1/ontologies/"+ontName+"/media-sets", map[string]any{
		"apiName":     "po_docs",
		"displayName": "PO Docs",
	})
	if resp.StatusCode != http.StatusCreated {
		t.Fatalf("create media set status=%d body=%+v", resp.StatusCode, msOut)
	}
	mediaSetID := fmt.Sprint(msOut["id"])

	docText := "poId: PO-7001\nvendor: SkyWorks GmbH\ntotalAmount: 300.0\n\n| lineId | sku | amount |\n| --- | --- | --- |\n| LN-71 | SEAL-1 | 120.0 |\n| LN-72 | PUMP-2 | 180.0 |\n"
	resp, docOut := doJSON(http.MethodPost, "/api/v1/ontologies/"+ontName+"/media-sets/"+mediaSetID+"/documents", map[string]any{
		"filename":      "po-7001.md",
		"textContent":   docText,
		"embeddingMode": "deterministic",
	})
	if resp.StatusCode != http.StatusCreated {
		t.Fatalf("ingest doc status=%d body=%+v", resp.StatusCode, docOut)
	}
	docID := fmt.Sprint(docOut["id"])

	blueprint := map[string]any{
		"rootStepId": "root",
		"childExtractions": []map[string]any{{
			"stepPrefix":       "line",
			"relationName":     "lines",
			"targetObjectType": "POLineItem",
			"targetActionType": "addPOLine",
			"parentBindings":   map[string]string{"poId": "{{$batch.root}}"},
		}},
	}

	// 2. Extract SUBGRAPH draft #1 -> stage into CoW Scenario (zero production rows written).
	resp, draftStage := doJSON(http.MethodPost, "/api/v1/ontologies/"+ontName+"/media-sets/extract", map[string]any{
		"mediaSetId":        mediaSetID,
		"documentId":        docID,
		"targetObjectType":  "PurchaseOrder",
		"targetActionType":  "createPO",
		"extractionMode":    "SUBGRAPH",
		"subgraphBlueprint": blueprint,
		"providerMode":      "replay",
	})
	if resp.StatusCode != http.StatusCreated {
		t.Fatalf("extract draft #1 status=%d body=%+v", resp.StatusCode, draftStage)
	}
	draftStageID := fmt.Sprint(draftStage["id"])

	resp, stageOut := doJSON(http.MethodPost, "/api/v1/ontologies/"+ontName+"/media-sets/drafts/"+draftStageID+"/commit", map[string]any{
		"stageInScenario": true,
		"scenarioName":    "PO-7001 Dry-Run",
	})
	if resp.StatusCode != http.StatusOK || stageOut["stagedInScenario"] != true || fmt.Sprint(stageOut["scenarioId"]) == "" {
		t.Fatalf("stage in scenario failed status=%d body=%+v", resp.StatusCode, stageOut)
	}
	var prodCount int
	if err := pool.QueryRow(baseCtx, fmt.Sprintf(`SELECT count(*) FROM %s WHERE "_org_id" = $1`, poTbl), orgID).Scan(&prodCount); err != nil {
		t.Fatal(err)
	}
	if prodCount != 0 {
		t.Fatalf("stageInScenario MUST leave 0 production PO rows, got %d", prodCount)
	}

	// 3. Extract SUBGRAPH draft #2 -> atomic production commit via applyBatch(atomic:true) creating 1 PO + 2 linked lines.
	resp, draftProd := doJSON(http.MethodPost, "/api/v1/ontologies/"+ontName+"/media-sets/extract", map[string]any{
		"mediaSetId":        mediaSetID,
		"documentId":        docID,
		"targetObjectType":  "PurchaseOrder",
		"targetActionType":  "createPO",
		"extractionMode":    "SUBGRAPH",
		"subgraphBlueprint": blueprint,
		"providerMode":      "replay",
	})
	if resp.StatusCode != http.StatusCreated {
		t.Fatalf("extract draft #2 status=%d body=%+v", resp.StatusCode, draftProd)
	}
	draftProdID := fmt.Sprint(draftProd["id"])

	resp, commitOut := doJSON(http.MethodPost, "/api/v1/ontologies/"+ontName+"/media-sets/drafts/"+draftProdID+"/commit", map[string]any{})
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("atomic subgraph commit failed status=%d body=%+v", resp.StatusCode, commitOut)
	}
	var poCount, lineCount int
	_ = pool.QueryRow(baseCtx, fmt.Sprintf(`SELECT count(*) FROM %s WHERE "_org_id" = $1 AND %q = 'PO-7001'`, poTbl, poIDCol), orgID).Scan(&poCount)
	_ = pool.QueryRow(baseCtx, fmt.Sprintf(`SELECT count(*) FROM %s WHERE "_org_id" = $1 AND %q = 'PO-7001'`, lnTbl, lnPoCol), orgID).Scan(&lineCount)
	if poCount != 1 || lineCount != 2 {
		t.Fatalf("expected 1 PurchaseOrder + 2 linked POLineItems in production, got po=%d lines=%d (resp=%+v)", poCount, lineCount, commitOut)
	}
}
