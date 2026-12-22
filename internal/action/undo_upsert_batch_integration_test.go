//go:build integration

package action

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"sync/atomic"
	"testing"
	"testing/fstest"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/acme/ontology/internal/authz"
	"github.com/acme/ontology/internal/objstore"
	"github.com/acme/ontology/internal/platform/apperr"
	"github.com/acme/ontology/internal/spec"
	"github.com/acme/ontology/internal/webhook"
	"github.com/acme/ontology/pkg/functionsdk"
)

func compileSemanticTestOntology(t *testing.T, webhookBaseURL string) *spec.CompiledOntology {
	t.Helper()
	files := fstest.MapFS{
		"ontology.yaml": &fstest.MapFile{Data: []byte(`ontology:
  apiName: semantic_test
  displayName: Semantic Test
  connectors:
    db: { kind: postgres, dsnRef: "env://TEST" }
`)},
		"objects/asset.yaml": &fstest.MapFile{Data: []byte(`objectType:
  apiName: Asset
  primaryKey: id
  titleProperty: name
  pkReuse: forbid
  properties:
    id: { type: string, required: true }
    name: { type: string, required: true }
    status: { type: string, required: true }
    notes: string
    owner: string
  datasource:
    connector: db
    table: public.asset
`)},
		"objects/site.yaml": &fstest.MapFile{Data: []byte(`objectType:
  apiName: Site
  primaryKey: id
  titleProperty: name
  properties:
    id: { type: string, required: true }
    name: { type: string, required: true }
  datasource:
    connector: db
    table: public.site
`)},
		"links/asset_site.yaml": &fstest.MapFile{Data: []byte(`linkTypes:
  - apiName: assetAtSite
    from: { objectType: Asset, apiName: sites, cardinality: MANY }
    to: { objectType: Site, apiName: assets, cardinality: MANY }
    joinTable:
      connector: db
      table: link_asset_site
      fromColumn: asset_id
      toColumn: site_id
    properties:
      role: string
      weight: integer
`)},
		"webhooks/erp.yaml": &fstest.MapFile{Data: []byte(`webhooks:
  - name: erp_sync_compensable
    method: POST
    url: "` + webhookBaseURL + `/erp/apply"
    body:
      assetId: "{{id}}"
    compensate:
      method: POST
      url: "` + webhookBaseURL + `/erp/compensate"
      body:
        assetId: "{{id}}"
  - name: erp_sync_no_compensate
    method: POST
    url: "` + webhookBaseURL + `/erp/irreversible"
    body:
      assetId: "{{id}}"
`)},
		"actions/all.yaml": &fstest.MapFile{Data: []byte(`actionTypes:
  - apiName: upsertAsset
    parameters:
      id: { type: string, required: true }
      name: { type: string, required: true }
      notes: { type: string, required: false }
    submissionCriteria:
      - expr: "name != 'FORBIDDEN'"
        message: "name is forbidden"
    rules:
      - createOrModifyObject:
          objectType: Asset
          set:
            id: "{{id}}"
            name: "{{name}}"
            notes: "{{notes}}"
          onCreate:
            status: "NEW"
            owner: "{{user.id}}"
          onModify:
            status: "UPDATED"
  - apiName: modifyAsset
    parameters:
      asset: { type: objectRef<Asset>, required: true }
      name: { type: string, required: true }
      notes: { type: string, required: false }
    rules:
      - modifyObject:
          object: "{{asset}}"
          set:
            name: "{{name}}"
            notes: "{{notes}}"
  - apiName: deleteAsset
    parameters:
      asset: { type: objectRef<Asset>, required: true }
    rules:
      - deleteObject:
          object: "{{asset}}"
  - apiName: irreversibleModify
    undoable: false
    parameters:
      asset: { type: objectRef<Asset>, required: true }
      name: { type: string, required: true }
    rules:
      - modifyObject:
          object: "{{asset}}"
          set:
            name: "{{name}}"
  - apiName: linkAssetSite
    parameters:
      asset: { type: objectRef<Asset>, required: true }
      site: { type: objectRef<Site>, required: true }
      role: { type: string, required: true }
      weight: { type: integer, required: true }
    rules:
      - addLink:
          linkType: assetAtSite
          from: "{{asset}}"
          to: "{{site}}"
          set:
            role: "{{role}}"
            weight: "{{weight}}"
  - apiName: updateAssetSiteLink
    parameters:
      asset: { type: objectRef<Asset>, required: true }
      site: { type: objectRef<Site>, required: true }
      role: { type: string, required: true }
      weight: { type: integer, required: true }
    rules:
      - updateLink:
          linkType: assetAtSite
          from: "{{asset}}"
          to: "{{site}}"
          set:
            role: "{{role}}"
            weight: "{{weight}}"
  - apiName: unlinkAssetSite
    parameters:
      asset: { type: objectRef<Asset>, required: true }
      site: { type: objectRef<Site>, required: true }
    rules:
      - removeLink:
          linkType: assetAtSite
          from: "{{asset}}"
          to: "{{site}}"
  - apiName: fnUpsertAsset
    parameters:
      id: { type: string, required: true }
      name: { type: string, required: true }
    function:
      runtime: go_test
      ref: upsertAssetFn
  - apiName: wbCompensable
    parameters:
      id: { type: string, required: true }
      name: { type: string, required: true }
    rules:
      - createOrModifyObject:
          objectType: Asset
          set:
            id: "{{id}}"
            name: "{{name}}"
          onCreate:
            status: "SYNCED"
    sideEffects:
      - webhook: erp_sync_compensable
        mode: WRITEBACK
  - apiName: wbIrreversible
    parameters:
      id: { type: string, required: true }
      name: { type: string, required: true }
    rules:
      - createOrModifyObject:
          objectType: Asset
          set:
            id: "{{id}}"
            name: "{{name}}"
          onCreate:
            status: "SYNCED"
    sideEffects:
      - webhook: erp_sync_no_compensate
        mode: WRITEBACK
`)},
	}
	loaded, ldiags := spec.LoadFS(files, "mem")
	if ldiags.HasErrors(false) {
		t.Fatalf("load spec: %v", ldiags)
	}
	ont, cdiags := spec.Compile(loaded)
	if cdiags.HasErrors(false) {
		t.Fatalf("compile spec: %v", cdiags)
	}
	ont.Version = 1
	return ont
}

func setupSemanticActionPG(t *testing.T, webhookBaseURL string) (context.Context, *pgxpool.Pool, *spec.CompiledOntology, *Engine, *objstore.Store, *PGCommitter) {
	t.Helper()
	dsn := os.Getenv("ONTO_TEST_DSN")
	if dsn == "" {
		t.Skip("ONTO_TEST_DSN not set")
	}
	ctx := context.Background()
	pool, err := pgxpool.New(ctx, dsn)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(pool.Close)
	ont := compileSemanticTestOntology(t, webhookBaseURL)
	ddl, err := objstore.GenerateDDL(ont)
	if err != nil {
		t.Fatal(err)
	}
	reset := append([]string{`DROP SCHEMA IF EXISTS obj CASCADE`}, ddl...)
	reset = append(reset,
		`TRUNCATE edits.side_effect_run, edits.outbox, edits.object_edit, edits.action_run`,
		`DELETE FROM edits.erased_object`,
	)
	for _, s := range reset {
		if _, err := pool.Exec(ctx, s); err != nil {
			t.Fatalf("%v\n%s", err, s)
		}
	}
	store := objstore.New(pool)
	pgc := NewPGCommitter(pool, store)
	e := &Engine{
		Ontologies: fakeOnt{ont},
		Objects:    store,
		Authz:      authz.AllowAll{},
		Committer:  pgc,
		Webhooks:   &webhook.Executor{AllowedHosts: []string{"127.0.0.1", "localhost"}},
	}
	return ctx, pool, ont, e, store, pgc
}

func TestIntegrationUpsertAtomicBatchAndUndo(t *testing.T) {
	var compensateCalls atomic.Int32
	wbSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/erp/compensate" {
			compensateCalls.Add(1)
		}
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte(`{"ok":true}`))
	}))
	defer wbSrv.Close()

	// Remote function server emitting CREATE_OR_MODIFY.
	fnSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var req struct {
			Params map[string]any `json:"params"`
		}
		_ = json.NewDecoder(r.Body).Decode(&req)
		_ = json.NewEncoder(w).Encode(map[string]any{
			"edits": []functionsdk.Edit{{
				Op:   functionsdk.OpCreateOrModify,
				Type: "Asset",
				PK:   req.Params["id"].(string),
				Changes: map[string]any{
					"id":     req.Params["id"],
					"name":   req.Params["name"],
					"status": "FN_UPSERTED",
				},
			}},
		})
	}))
	defer fnSrv.Close()

	ctx, pool, ont, e, store, auditStore := setupSemanticActionPG(t, wbSrv.URL)
	e.Runtimes = map[string]*RemoteRuntime{
		"go_test": {Name: "go_test", URL: fnSrv.URL, CallbackURL: "http://127.0.0.1:1", Callbacks: NewFunctionCallbacks(), Client: fnSrv.Client()},
	}

	alice := Actor{ID: "alice", Kind: "USER", Groups: []string{"ops"}}
	admin := Actor{ID: "admin", Kind: "USER", Groups: []string{"sys_admin"}}

	// 1. Declarative createOrModifyObject: first call creates with onCreate, second call modifies with onModify.
	r1, err := e.Apply(ctx, ApplyRequest{
		ActionType: "upsertAsset",
		Parameters: map[string]any{"id": "A-1", "name": "Pump 1", "notes": "initial"},
		Actor:      alice, Mode: ModeApply,
	})
	if err != nil {
		t.Fatalf("upsert create failed: %v", err)
	}
	if len(r1.Edits.Created) != 1 || len(r1.Edits.Modified) != 0 {
		t.Fatalf("expected 1 created edit, got %+v", r1.Edits)
	}
	a1, err := store.Get(ctx, ont, objstore.ObjectRef{Type: "Asset", PK: "A-1"})
	if err != nil || a1.Props["status"] != "NEW" || a1.Props["owner"] != "alice" || a1.Version != 1 {
		t.Fatalf("after create: %+v, err=%v", a1, err)
	}

	r2, err := e.Apply(ctx, ApplyRequest{
		ActionType: "upsertAsset",
		Parameters: map[string]any{"id": "A-1", "name": "Pump 1 v2", "notes": "tuned"},
		Actor:      alice, Mode: ModeApply,
	})
	if err != nil {
		t.Fatalf("upsert modify failed: %v", err)
	}
	if len(r2.Edits.Modified) != 1 || len(r2.Edits.Created) != 0 {
		t.Fatalf("expected 1 modified edit, got %+v", r2.Edits)
	}
	a1, _ = store.Get(ctx, ont, objstore.ObjectRef{Type: "Asset", PK: "A-1"})
	if a1.Props["status"] != "UPDATED" || a1.Props["name"] != "Pump 1 v2" || a1.Props["owner"] != "alice" || a1.Version != 2 {
		t.Fatalf("after modify: %+v", a1)
	}

	// Remote function CREATE_OR_MODIFY (creates A-FN-1, then updates A-FN-1).
	if _, err := e.Apply(ctx, ApplyRequest{
		ActionType: "fnUpsertAsset",
		Parameters: map[string]any{"id": "A-FN-1", "name": "Remote 1"},
		Actor:      alice, Mode: ModeApply,
	}); err != nil {
		t.Fatalf("fn upsert create: %v", err)
	}
	if _, err := e.Apply(ctx, ApplyRequest{
		ActionType: "fnUpsertAsset",
		Parameters: map[string]any{"id": "A-FN-1", "name": "Remote 2"},
		Actor:      alice, Mode: ModeApply,
	}); err != nil {
		t.Fatalf("fn upsert modify: %v", err)
	}
	afn, _ := store.Get(ctx, ont, objstore.ObjectRef{Type: "Asset", PK: "A-FN-1"})
	if afn == nil || afn.Props["name"] != "Remote 2" || afn.Version != 2 {
		t.Fatalf("remote upsert state: %+v", afn)
	}

	// 2. Atomic batch: rollback on second item failure leaves zero DB changes.
	_, err = e.ApplyBatchAtomic(ctx, []ApplyRequest{
		{ActionType: "upsertAsset", Parameters: map[string]any{"id": "A-ROLLBACK", "name": "Should Not Persist"}, Actor: alice, Mode: ModeApply},
		{ActionType: "upsertAsset", Parameters: map[string]any{"id": "A-ROLLBACK-2", "name": "FORBIDDEN"}, Actor: alice, Mode: ModeApply},
	})
	if apperr.As(err).Code != "SUBMISSION_CRITERIA_FAILED" {
		t.Fatalf("expected SUBMISSION_CRITERIA_FAILED on atomic batch failure, got %v", err)
	}
	if ghost, _ := store.Get(ctx, ont, objstore.ObjectRef{Type: "Asset", PK: "A-ROLLBACK"}); ghost != nil {
		t.Fatalf("atomic batch leaked A-ROLLBACK into DB: %+v", ghost)
	}

	// Atomic batch with intra-batch read-your-writes (item 0 creates A-BATCH, item 1 modifies A-BATCH).
	batchRes, err := e.ApplyBatchAtomic(ctx, []ApplyRequest{
		{ActionType: "upsertAsset", Parameters: map[string]any{"id": "A-BATCH", "name": "Step 1"}, Actor: alice, Mode: ModeApply},
		{ActionType: "upsertAsset", Parameters: map[string]any{"id": "A-BATCH", "name": "Step 2"}, Actor: alice, Mode: ModeApply},
	})
	if err != nil || len(batchRes) != 2 {
		t.Fatalf("atomic batch read-your-writes failed: %v, res=%+v", err, batchRes)
	}
	ab, _ := store.Get(ctx, ont, objstore.ObjectRef{Type: "Asset", PK: "A-BATCH"})
	if ab == nil || ab.Props["name"] != "Step 2" || ab.Props["status"] != "UPDATED" || ab.Version != 2 {
		t.Fatalf("after atomic batch: %+v", ab)
	}

	// 3. Undo MODIFY (r2 on A-1): restores Pump 1, status NEW, notes initial!
	u2, err := e.Undo(ctx, auditStore, UndoRequest{ActionRID: r2.ActionRID, Reason: "revert v2", Actor: alice})
	if err != nil {
		t.Fatalf("undo modify failed: %v", err)
	}
	a1, _ = store.Get(ctx, ont, objstore.ObjectRef{Type: "Asset", PK: "A-1"})
	if a1.Props["name"] != "Pump 1" || a1.Props["status"] != "NEW" || a1.Props["notes"] != "initial" || a1.Version != 3 {
		t.Fatalf("after undo modify: %+v", a1)
	}
	// Original run must now be marked UNDONE and repeat undo must return 409 ALREADY_UNDONE.
	origRun, _ := e.Committer.GetRun(ctx, r2.ActionRID)
	if origRun.Status != StatusUndone || origRun.UndoneByRID != u2.UndoActionRID {
		t.Fatalf("expected original run UNDONE with undoneByRid=%s, got %+v", u2.UndoActionRID, origRun)
	}
	if _, err := e.Undo(ctx, auditStore, UndoRequest{ActionRID: r2.ActionRID, Actor: alice}); apperr.As(err).Code != "ALREADY_UNDONE" {
		t.Fatalf("expected ALREADY_UNDONE, got %v", err)
	}

	// 4. Undo optimistic conflict (409 UNDO_CONFLICT) & admin force: true override.
	m1, err := e.Apply(ctx, ApplyRequest{
		ActionType: "modifyAsset",
		Parameters: map[string]any{"asset": "A-1", "name": "Before Conflict", "notes": "v4"},
		Actor:      alice, Mode: ModeApply,
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := e.Apply(ctx, ApplyRequest{
		ActionType: "modifyAsset",
		Parameters: map[string]any{"asset": "A-1", "name": "Concurrent Edit", "notes": "v5"},
		Actor:      alice, Mode: ModeApply,
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := e.Undo(ctx, auditStore, UndoRequest{ActionRID: m1.ActionRID, Actor: alice}); apperr.As(err).Code != "UNDO_CONFLICT" {
		t.Fatalf("expected UNDO_CONFLICT, got %v", err)
	}
	// Non-admin cannot use force: true.
	if _, err := e.Undo(ctx, auditStore, UndoRequest{ActionRID: m1.ActionRID, Force: true, Actor: alice, IsAdmin: false}); apperr.As(err).HTTPStatus != http.StatusForbidden {
		t.Fatalf("expected 403 for non-admin force, got %v", err)
	}
	// Admin force: true succeeds and restores pre-m1 state ("Pump 1").
	if _, err := e.Undo(ctx, auditStore, UndoRequest{ActionRID: m1.ActionRID, Force: true, Reason: "admin override", Actor: admin, IsAdmin: true}); err != nil {
		t.Fatalf("admin forced undo failed: %v", err)
	}
	a1, _ = store.Get(ctx, ont, objstore.ObjectRef{Type: "Asset", PK: "A-1"})
	if a1.Props["name"] != "Pump 1" {
		t.Fatalf("expected forced undo to restore Pump 1, got %+v", a1.Props)
	}

	// 5. Undo DELETE on pkReuse: forbid object resurrects row cleanly!
	delRes, err := e.Apply(ctx, ApplyRequest{
		ActionType: "deleteAsset",
		Parameters: map[string]any{"asset": "A-1"},
		Actor:      alice, Mode: ModeApply,
	})
	if err != nil {
		t.Fatal(err)
	}
	if gone, _ := store.Get(ctx, ont, objstore.ObjectRef{Type: "Asset", PK: "A-1"}); gone != nil {
		t.Fatalf("expected A-1 soft-deleted")
	}
	if _, err := e.Undo(ctx, auditStore, UndoRequest{ActionRID: delRes.ActionRID, Reason: "restore accidental delete", Actor: alice}); err != nil {
		t.Fatalf("undo delete under pkReuse:forbid failed: %v", err)
	}
	a1, err = store.Get(ctx, ont, objstore.ObjectRef{Type: "Asset", PK: "A-1"})
	if err != nil || a1 == nil || a1.Props["name"] != "Pump 1" {
		t.Fatalf("expected A-1 restored with Pump 1, got %+v, err=%v", a1, err)
	}

	// 6. Undo LINK -> UPDATE_LINK -> UNLINK with joinTable edge properties restored!
	if err := pgx.BeginFunc(ctx, pool, func(tx pgx.Tx) error {
		_, err := store.ApplyEdits(ctx, tx, ont, []objstore.Edit{{
			Op: objstore.OpCreate, Ref: objstore.ObjectRef{Type: "Site", PK: "S-1"},
			Changes: map[string]any{"id": "S-1", "name": "Hangzhou"},
		}})
		return err
	}); err != nil {
		t.Fatal(err)
	}
	lAdd, err := e.Apply(ctx, ApplyRequest{
		ActionType: "linkAssetSite",
		Parameters: map[string]any{"asset": "A-1", "site": "S-1", "role": "PRIMARY", "weight": 10},
		Actor:      alice, Mode: ModeApply,
	})
	if err != nil {
		t.Fatal(err)
	}
	lUpd, err := e.Apply(ctx, ApplyRequest{
		ActionType: "updateAssetSiteLink",
		Parameters: map[string]any{"asset": "A-1", "site": "S-1", "role": "BACKUP", "weight": 99},
		Actor:      alice, Mode: ModeApply,
	})
	if err != nil {
		t.Fatal(err)
	}
	// Undo updateLink -> restores role=PRIMARY, weight=10!
	if _, err := e.Undo(ctx, auditStore, UndoRequest{ActionRID: lUpd.ActionRID, Actor: alice}); err != nil {
		t.Fatalf("undo updateLink failed: %v", err)
	}
	lp, err := objstore.GetLinkProps(ctx, pool, ont, "assetAtSite", "A-1", "S-1")
	if err != nil || lp["role"] != "PRIMARY" || lp["weight"] != int64(10) {
		t.Fatalf("expected restored link props role=PRIMARY weight=10, got %+v (err=%v)", lp, err)
	}
	// Undo addLink -> removes link completely!
	if _, err := e.Undo(ctx, auditStore, UndoRequest{ActionRID: lAdd.ActionRID, Actor: alice}); err != nil {
		t.Fatalf("undo addLink failed: %v", err)
	}
	lp, _ = objstore.GetLinkProps(ctx, pool, ont, "assetAtSite", "A-1", "S-1")
	if lp != nil {
		t.Fatalf("expected link removed after undo addLink, got %+v", lp)
	}

	// 7. undoable: false -> 409 ACTION_NOT_UNDOABLE.
	irrev, err := e.Apply(ctx, ApplyRequest{
		ActionType: "irreversibleModify",
		Parameters: map[string]any{"asset": "A-1", "name": "Locked"},
		Actor:      alice, Mode: ModeApply,
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := e.Undo(ctx, auditStore, UndoRequest{ActionRID: irrev.ActionRID, Actor: alice}); apperr.As(err).Code != "ACTION_NOT_UNDOABLE" {
		t.Fatalf("expected ACTION_NOT_UNDOABLE, got %v", err)
	}

	// 8. Physically erased tombstone -> 409 OBJECT_ERASED.
	crErase, err := e.Apply(ctx, ApplyRequest{
		ActionType: "upsertAsset",
		Parameters: map[string]any{"id": "A-ERASED", "name": "Temp"},
		Actor:      alice, Mode: ModeApply,
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(ctx, `INSERT INTO edits.erased_object (org_id, ontology, object_type, pk, receipt_id, erased_by) VALUES ('default','semantic_test','Asset','A-ERASED','rec_1','admin')`); err != nil {
		t.Fatal(err)
	}
	if _, err := e.Undo(ctx, auditStore, UndoRequest{ActionRID: crErase.ActionRID, Actor: alice}); apperr.As(err).Code != "OBJECT_ERASED" {
		t.Fatalf("expected OBJECT_ERASED, got %v", err)
	}

	// 9. WRITEBACK with compensate fires compensating webhook; WRITEBACK without compensate requires admin skipWriteback: true.
	pgc := e.Committer.(*PGCommitter)
	wbRID1 := "act_wb_comp_1"
	wbIn1 := &CommitInput{
		Ontology:   ont,
		ActionRID:  wbRID1,
		ActionType: "wbCompensable",
		Actor:      alice,
		Parameters: map[string]any{"id": "A-WB1", "name": "Synced 1"},
		Edits: []objstore.Edit{{
			Op: objstore.OpCreate, Ref: objstore.ObjectRef{Type: "Asset", PK: "A-WB1"},
			Changes: map[string]any{"id": "A-WB1", "name": "Synced 1", "status": "SYNCED"},
		}},
		Effects: []PlannedEffect{
			{
				Kind:       EffectWebhook,
				Name:       "erp_sync_compensable",
				Mode:       ModeWriteback,
				Request:    &webhook.Request{Name: "erp_sync_compensable", Method: "POST", URL: wbSrv.URL + "/erp/apply"},
				Compensate: &webhook.Request{Name: "erp_sync_compensable", Method: "POST", URL: wbSrv.URL + "/erp/compensate"},
			},
		},
		Result: &ApplyResult{ActionRID: wbRID1, Status: StatusCommitted, OntologyVersion: 1},
	}
	if err := pgc.Reserve(ctx, wbIn1); err != nil {
		t.Fatal(err)
	}
	if err := pgc.RecordEffect(ctx, wbRID1, EffectAttempt{Kind: EffectWebhook, Name: "erp_sync_compensable", Mode: ModeWriteback, Status: "SUCCEEDED", Attempt: 1}); err != nil {
		t.Fatal(err)
	}
	if _, err := pgc.CommitReserved(ctx, wbIn1); err != nil {
		t.Fatal(err)
	}
	uwb, err := e.Undo(ctx, auditStore, UndoRequest{ActionRID: wbRID1, Reason: "compensate erp", Actor: alice})
	if err != nil {
		t.Fatalf("undo compensable writeback failed: %v", err)
	}
	if compensateCalls.Load() != 1 || len(uwb.CompensatedWritebacks) != 1 {
		t.Fatalf("expected 1 compensating webhook call, got calls=%d res=%+v", compensateCalls.Load(), uwb)
	}

	wbRID2 := "act_wb_nocomp_2"
	wbIn2 := &CommitInput{
		Ontology:   ont,
		ActionRID:  wbRID2,
		ActionType: "wbIrreversible",
		Actor:      alice,
		Parameters: map[string]any{"id": "A-WB2", "name": "Synced 2"},
		Edits: []objstore.Edit{{
			Op: objstore.OpCreate, Ref: objstore.ObjectRef{Type: "Asset", PK: "A-WB2"},
			Changes: map[string]any{"id": "A-WB2", "name": "Synced 2", "status": "SYNCED"},
		}},
		Effects: []PlannedEffect{
			{Kind: EffectWebhook, Name: "erp_sync_no_compensate", Mode: ModeWriteback, Request: &webhook.Request{Name: "erp_sync_no_compensate", Method: "POST", URL: wbSrv.URL + "/erp/irreversible"}},
		},
		Result: &ApplyResult{ActionRID: wbRID2, Status: StatusCommitted, OntologyVersion: 1},
	}
	if err := pgc.Reserve(ctx, wbIn2); err != nil {
		t.Fatal(err)
	}
	if err := pgc.RecordEffect(ctx, wbRID2, EffectAttempt{Kind: EffectWebhook, Name: "erp_sync_no_compensate", Mode: ModeWriteback, Status: "SUCCEEDED", Attempt: 1}); err != nil {
		t.Fatal(err)
	}
	if _, err := pgc.CommitReserved(ctx, wbIn2); err != nil {
		t.Fatal(err)
	}
	if _, err := e.Undo(ctx, auditStore, UndoRequest{ActionRID: wbRID2, Actor: alice}); apperr.As(err).Code != "UNDO_WRITEBACK_UNSUPPORTED" {
		t.Fatalf("expected UNDO_WRITEBACK_UNSUPPORTED, got %v", err)
	}
	if _, err := e.Undo(ctx, auditStore, UndoRequest{ActionRID: wbRID2, SkipWriteback: true, Reason: "local rollback only", Actor: admin, IsAdmin: true}); err != nil {
		t.Fatalf("admin skipWriteback undo failed: %v", err)
	}
	if gone, _ := store.Get(ctx, ont, objstore.ObjectRef{Type: "Asset", PK: "A-WB2"}); gone != nil {
		t.Fatalf("expected A-WB2 deleted after admin skipWriteback undo")
	}
}
