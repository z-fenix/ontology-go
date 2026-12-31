//go:build integration

package oms

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/acme/ontology/internal/auth"
	"github.com/acme/ontology/internal/tenant"
)

func TestIntegrationStorageReconcileSchemaIdempotentAndTypeConflict(t *testing.T) {
	ctx, pool, svc, store := setup(t)
	h := NewHandler(svc, store, auth.HeaderAuthenticator{}, []string{"sys_admin"})
	srv := httptest.NewServer(h.Routes())
	defer srv.Close()

	ontName := "reconcile_lab"
	cleanup := func() {
		_, _ = pool.Exec(ctx, `DELETE FROM oms.studio_audit WHERE ontology = $1`, ontName)
		_, _ = pool.Exec(ctx, `DELETE FROM oms.ontology WHERE api_name = $1`, ontName)
		_, _ = pool.Exec(ctx, `DROP TABLE IF EXISTS obj.reconcile_lab__widget CASCADE`)
	}
	cleanup()
	t.Cleanup(cleanup)

	files := []SourceFile{
		{Path: "ontology.yaml", Content: "ontology:\n  apiName: reconcile_lab\n  displayName: Reconcile Lab\n  connectors:\n    erp: { kind: postgres }\n"},
		{Path: "objects.yaml", Content: `objectTypes:
  - apiName: Widget
    displayName: Widget
    primaryKey: widgetId
    titleProperty: widgetId
    datasource: { connector: erp, table: erp_widgets }
    indexes:
      - fields: [{ field: status }]
    properties:
      widgetId: { type: string, required: true }
      status: { type: string }
      unitCount: { type: integer }
`},
	}
	pubCtx := tenant.WithOrg(ctx, "default")
	if res, err := svc.Publish(pubCtx, PublishInput{Ontology: ontName, Actor: "alice", Files: files}); err != nil {
		t.Fatalf("publish: %v (%+v)", err, res)
	}

	// Simulate physical drift: drop column unit_count and drop declared index.
	if _, err := pool.Exec(ctx, `ALTER TABLE obj.reconcile_lab__widget DROP COLUMN IF EXISTS unit_count`); err != nil {
		t.Fatalf("drop column: %v", err)
	}

	doReconcile := func(body map[string]any) (int, []byte) {
		raw, _ := json.Marshal(body)
		req, err := http.NewRequestWithContext(ctx, http.MethodPost, srv.URL+"/api/v1/ontologies/"+ontName+"/storage/reconcile-schema", bytes.NewReader(raw))
		if err != nil {
			t.Fatal(err)
		}
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("X-Actor", "alice")
		req.Header.Set("X-Actor-Groups", "sys_admin")
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		var buf bytes.Buffer
		_, _ = buf.ReadFrom(resp.Body)
		return resp.StatusCode, buf.Bytes()
	}

	// 1. dryRun=true detects missing column unit_count and missing declared index without altering DB.
	code, raw := doReconcile(map[string]any{"dryRun": true})
	if code != http.StatusOK {
		t.Fatalf("dryRun reconcile status = %d: %s", code, raw)
	}
	var dryResp StorageReconcileResponse
	if err := json.Unmarshal(raw, &dryResp); err != nil {
		t.Fatalf("decode dryRun: %v", err)
	}
	if dryResp.MissingColumns < 1 || dryResp.MissingIndexes < 1 || dryResp.AppliedCount != 0 {
		t.Fatalf("expected missing column & index in dryRun, got %+v", dryResp)
	}

	// 2. dryRun=false applies additive column & index idempotently.
	code, raw = doReconcile(map[string]any{"dryRun": false})
	if code != http.StatusOK {
		t.Fatalf("apply reconcile status = %d: %s", code, raw)
	}
	var applyResp StorageReconcileResponse
	if err := json.Unmarshal(raw, &applyResp); err != nil {
		t.Fatalf("decode apply: %v", err)
	}
	if applyResp.AppliedCount < 2 {
		t.Fatalf("expected >=2 applied actions, got %+v", applyResp)
	}

	// 3. Re-running dryRun=false is a clean 0-op idempotent pass.
	code, raw = doReconcile(map[string]any{"dryRun": false})
	if code != http.StatusOK {
		t.Fatalf("second reconcile status = %d: %s", code, raw)
	}
	var noopResp StorageReconcileResponse
	_ = json.Unmarshal(raw, &noopResp)
	if noopResp.MissingColumns != 0 || noopResp.MissingIndexes != 0 || noopResp.AppliedCount != 0 {
		t.Fatalf("expected 0-op idempotent pass, got %+v", noopResp)
	}

	// 4. Introduce an incompatible physical column type -> strict 409 COLUMN_TYPE_CONFLICT!
	if _, err := pool.Exec(ctx, `ALTER TABLE obj.reconcile_lab__widget ALTER COLUMN unit_count TYPE TEXT USING unit_count::text`); err != nil {
		t.Fatalf("alter incompatible type: %v", err)
	}
	code, raw = doReconcile(map[string]any{"dryRun": false})
	if code != http.StatusConflict || !bytes.Contains(raw, []byte("COLUMN_TYPE_CONFLICT")) {
		t.Fatalf("expected 409 COLUMN_TYPE_CONFLICT, got %d: %s", code, raw)
	}
}
