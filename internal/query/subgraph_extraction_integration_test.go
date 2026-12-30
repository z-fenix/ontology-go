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

// draftCommitEnv is query-service wired to a real action-service, with a media set to extract purchase orders from.
type draftCommitEnv struct {
	t          *testing.T
	ctx        context.Context
	pool       *pgxpool.Pool
	orgID      string
	ontName    string
	poTbl      string
	lnTbl      string
	poIDCol    string
	lnPoCol    string
	mediaSetID string
	queryURL   string
	actionURL  string
	scenarios  *objstore.PGScenarioStore
	media      *media.Store
}

func newDraftCommitEnv(t *testing.T) *draftCommitEnv {
	t.Helper()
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
	scenarios := &objstore.PGScenarioStore{DB: pool}
	actEngine := &action.Engine{
		Ontologies: staticActionOnt{ont},
		Objects:    pgStore,
		Authz:      authz.AllowAll{},
		Committer:  committer,
		Scenarios:  scenarios,
	}
	actHandler := &action.Handler{
		Engine:   actEngine,
		Ontology: ontName,
		Identity: func(r *http.Request) (action.Actor, error) {
			return action.Actor{ID: r.Header.Get("X-Actor"), Kind: action.ActorUser, OrgID: orgID, Groups: auth.SplitList(r.Header.Get("X-Actor-Groups"))}, nil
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
		Scenarios:        scenarios,
		ActionServiceURL: actSrv.URL,
	}
	qh := &Handler{
		Service:  svc,
		Ontology: ontName,
		Auth:     auth.HeaderAuthenticator{},
	}
	qSrv := httptest.NewServer(qh.Routes())
	t.Cleanup(qSrv.Close)

	env := &draftCommitEnv{
		t: t, ctx: ctx, pool: pool, orgID: orgID, ontName: ontName,
		poTbl: poTbl, lnTbl: lnTbl, poIDCol: poIDCol, lnPoCol: lnPoCol,
		queryURL: qSrv.URL, actionURL: actSrv.URL, scenarios: scenarios, media: mediaStore,
	}
	resp, msOut := env.doJSON(http.MethodPost, "/media-sets", map[string]any{
		"apiName":     "po_docs",
		"displayName": "PO Docs",
	})
	if resp.StatusCode != http.StatusCreated {
		t.Fatalf("create media set status=%d body=%+v", resp.StatusCode, msOut)
	}
	env.mediaSetID = fmt.Sprint(msOut["id"])
	return env
}

// doJSON calls query-service as alice; path is relative to the ontology.
func (e *draftCommitEnv) doJSON(method, path string, body any) (*http.Response, map[string]any) {
	e.t.Helper()
	return e.send(method, e.queryURL, path, "alice", "sys_admin", body)
}

func (e *draftCommitEnv) send(method, base, path, actor, groups string, body any) (*http.Response, map[string]any) {
	e.t.Helper()
	return e.sendInScenario("", method, base, path, actor, groups, body)
}

// sendInScenario sends a request as a client does that works in a scenario.
func (e *draftCommitEnv) sendInScenario(scenarioID, method, base, path, actor, groups string, body any) (*http.Response, map[string]any) {
	e.t.Helper()
	raw, _ := json.Marshal(body)
	req, _ := http.NewRequestWithContext(e.ctx, method, base+"/api/v1/ontologies/"+e.ontName+path, bytes.NewReader(raw))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("X-Actor", actor)
	req.Header.Set("X-Org-Id", e.orgID)
	req.Header.Set("X-Actor-Groups", groups)
	if scenarioID != "" {
		req.Header.Set(ScenarioHeader, scenarioID)
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		e.t.Fatalf("%s %s failed: %v", method, path, err)
	}
	defer resp.Body.Close()
	var out map[string]any
	_ = json.NewDecoder(resp.Body).Decode(&out)
	return resp, out
}

func (e *draftCommitEnv) ingest(filename, text string) string {
	e.t.Helper()
	resp, out := e.doJSON(http.MethodPost, "/media-sets/"+e.mediaSetID+"/documents", map[string]any{
		"filename":      filename,
		"textContent":   text,
		"embeddingMode": "deterministic",
	})
	if resp.StatusCode != http.StatusCreated {
		e.t.Fatalf("ingest doc status=%d body=%+v", resp.StatusCode, out)
	}
	return fmt.Sprint(out["id"])
}

func purchaseOrderBlueprint() map[string]any {
	return map[string]any{
		"rootStepId": "root",
		"childExtractions": []map[string]any{{
			"stepPrefix":       "line",
			"relationName":     "lines",
			"targetObjectType": "POLineItem",
			"targetActionType": "addPOLine",
			"parentBindings":   map[string]string{"poId": "{{$batch.root}}"},
		}},
	}
}

func (e *draftCommitEnv) extract(docID, mode string) map[string]any {
	e.t.Helper()
	req := map[string]any{
		"mediaSetId":       e.mediaSetID,
		"documentId":       docID,
		"targetObjectType": "PurchaseOrder",
		"targetActionType": "createPO",
		"extractionMode":   mode,
		"providerMode":     "replay",
	}
	if mode == media.ExtractionModeSubgraph {
		req["subgraphBlueprint"] = purchaseOrderBlueprint()
	}
	resp, draft := e.doJSON(http.MethodPost, "/media-sets/extract", req)
	if resp.StatusCode != http.StatusCreated {
		e.t.Fatalf("extract draft status=%d body=%+v", resp.StatusCode, draft)
	}
	return draft
}

func (e *draftCommitEnv) commit(draftID any, body map[string]any) (*http.Response, map[string]any) {
	e.t.Helper()
	return e.doJSON(http.MethodPost, fmt.Sprintf("/media-sets/drafts/%v/commit", draftID), body)
}

func (e *draftCommitEnv) productionRows() (orders, lines int) {
	e.t.Helper()
	for tbl, n := range map[string]*int{e.poTbl: &orders, e.lnTbl: &lines} {
		if err := e.pool.QueryRow(e.ctx, fmt.Sprintf(`SELECT count(*) FROM %s WHERE "_org_id" = $1`, tbl), e.orgID).Scan(n); err != nil {
			e.t.Fatal(err)
		}
	}
	return orders, lines
}

func TestIntegrationMediaSubgraphAtomicCommitAndScenarioStaging(t *testing.T) {
	env := newDraftCommitEnv(t)
	docID := env.ingest("po-7001.md", "poId: PO-7001\nvendor: SkyWorks GmbH\ntotalAmount: 300.0\n\n| lineId | sku | amount |\n| --- | --- | --- |\n| LN-71 | SEAL-1 | 120.0 |\n| LN-72 | PUMP-2 | 180.0 |\n")

	// 1. Stage a SUBGRAPH draft into a scenario: no production row is written.
	resp, stageOut := env.commit(env.extract(docID, media.ExtractionModeSubgraph)["id"], map[string]any{
		"stageInScenario": true,
		"scenarioName":    "PO-7001 Dry-Run",
	})
	if resp.StatusCode != http.StatusOK || stageOut["stagedInScenario"] != true || fmt.Sprint(stageOut["scenarioId"]) == "" {
		t.Fatalf("stage in scenario failed status=%d body=%+v", resp.StatusCode, stageOut)
	}
	if orders, lines := env.productionRows(); orders != 0 || lines != 0 {
		t.Fatalf("stageInScenario MUST leave 0 production rows, got po=%d lines=%d", orders, lines)
	}

	// 2. Commit a second draft: one atomic batch creates the order and its two linked lines.
	resp, commitOut := env.commit(env.extract(docID, media.ExtractionModeSubgraph)["id"], map[string]any{})
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("atomic subgraph commit failed status=%d body=%+v", resp.StatusCode, commitOut)
	}
	var poCount, lineCount int
	_ = env.pool.QueryRow(env.ctx, fmt.Sprintf(`SELECT count(*) FROM %s WHERE "_org_id" = $1 AND %q = 'PO-7001'`, env.poTbl, env.poIDCol), env.orgID).Scan(&poCount)
	_ = env.pool.QueryRow(env.ctx, fmt.Sprintf(`SELECT count(*) FROM %s WHERE "_org_id" = $1 AND %q = 'PO-7001'`, env.lnTbl, env.lnPoCol), env.orgID).Scan(&lineCount)
	if poCount != 1 || lineCount != 2 {
		t.Fatalf("expected 1 PurchaseOrder + 2 linked POLineItems in production, got po=%d lines=%d (resp=%+v)", poCount, lineCount, commitOut)
	}
}
