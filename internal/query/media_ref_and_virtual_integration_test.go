//go:build integration

package query

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"image"
	"image/png"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"
	"testing/fstest"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/acme/ontology/internal/action"
	"github.com/acme/ontology/internal/audit"
	"github.com/acme/ontology/internal/auth"
	"github.com/acme/ontology/internal/authz"
	"github.com/acme/ontology/internal/compassguard"
	"github.com/acme/ontology/internal/media"
	"github.com/acme/ontology/internal/objstore"
	"github.com/acme/ontology/internal/pipeline"
	"github.com/acme/ontology/internal/platform/apperr"
	"github.com/acme/ontology/internal/spec"
	"github.com/acme/ontology/internal/tenant"
)

func TestIntegrationMediaReferenceDualGateErasureAndVirtualTableAudit(t *testing.T) {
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
	orgID := "org_mref_" + suffix
	ontName := "mref_it_" + suffix

	files := fstest.MapFS{
		"ontology.yaml": &fstest.MapFile{Data: []byte(fmt.Sprintf(`ontology:
  apiName: %s
  displayName: MediaRef & Virtual Integration
  connectors:
    db: { kind: postgres, dsnRef: "vault://db" }
`, ontName))},
		"objects/all.yaml": &fstest.MapFile{Data: []byte(`objectTypes:
  - apiName: InspectionRecord
    primaryKey: id
    titleProperty: title
    properties:
      id: { type: string, required: true }
      title: { type: string, required: true }
      region: { type: string, required: true }
      manualRef:
        type: mediaReference
        mediaConstraint:
          allowedMediaSets: [manuals, secret_manuals]
          acceptMimeTypes: ["text/plain", "application/pdf"]
      secretRef:
        type: mediaReference
        sensitivity: RESTRICTED
    restrictedView:
      combine: ALL
      rules:
        - expr: "region in actor.groups"
  - apiName: VirtualMetrics
    primaryKey: metricId
    titleProperty: region
    properties:
      metricId: { type: string, required: true }
      region: { type: string, required: true }
      secretNote:
        type: string
        sensitivity: RESTRICTED
    datasource:
      mode: VIRTUAL
      dataset: metrics_gold
`)},
		"actions/all.yaml": &fstest.MapFile{Data: []byte(`actionTypes:
  - apiName: createInspection
    parameters:
      id: { type: string, required: true }
      title: { type: string, required: true }
      region: { type: string, required: true }
      manualRef: { type: mediaReference }
      secretRef: { type: mediaReference }
    rules:
      - createObject:
          objectType: InspectionRecord
          set:
            id: "{{id}}"
            title: "{{title}}"
            region: "{{region}}"
            manualRef: "{{manualRef}}"
            secretRef: "{{secretRef}}"
  - apiName: mutateVirtual
    parameters:
      metricId: { type: string, required: true }
      region: { type: string, required: true }
    rules:
      - createObject:
          objectType: VirtualMetrics
          set:
            metricId: "{{metricId}}"
            region: "{{region}}"
`)},
	}

	loaded, loadDiags := spec.LoadFS(files, ".")
	if loadDiags.HasErrors(false) {
		t.Fatalf("load spec: %v", loadDiags)
	}
	ont, diags := spec.Compile(loaded)
	if diags.HasErrors(false) {
		t.Fatalf("compile spec: %v", diags)
	}
	ont.Version = 1

	stmts, err := objstore.PlanDDL(nil, ont)
	if err != nil {
		t.Fatalf("plan DDL: %v", err)
	}
	for _, st := range stmts {
		if _, err := pool.Exec(baseCtx, st); err != nil {
			t.Fatalf("apply DDL %s: %v", st, err)
		}
	}
	t.Cleanup(func() {
		_, _ = pool.Exec(baseCtx, fmt.Sprintf(`DROP TABLE IF EXISTS %s CASCADE`, ont.ObjectTypes["InspectionRecord"].TableName))
		_, _ = pool.Exec(baseCtx, `DELETE FROM media.media_set WHERE org_id = $1`, orgID)
		_, _ = pool.Exec(baseCtx, `DELETE FROM pipeline.dataset WHERE org_id = $1`, orgID)
		_, _ = pool.Exec(baseCtx, `DELETE FROM edits.erased_object WHERE org_id = $1`, orgID)
		_, _ = pool.Exec(baseCtx, `DELETE FROM edits.object_edit WHERE org_id = $1`, orgID)
		_, _ = pool.Exec(baseCtx, `DELETE FROM edits.action_run WHERE org_id = $1`, orgID)
		_, _ = pool.Exec(baseCtx, `DELETE FROM edits.outbox WHERE org_id = $1`, orgID)
	})

	orgCtx := tenant.WithOrg(baseCtx, orgID)
	store := objstore.New(pool)
	embedRouter := &media.EmbedderRouter{DefaultMode: media.EmbeddingModeDeterministic, Dim: media.DefaultEmbeddingDim}
	mediaStore := media.NewStore(pool, embedRouter)
	mediaStore.OntologyProvider = func(context.Context, string) (*spec.CompiledOntology, error) {
		return ont, nil
	}

	// 1. Seed public and SECRET Media Sets & documents.
	pubMS, err := mediaStore.CreateMediaSet(orgCtx, ontName, "alice", nil, media.CreateMediaSetRequest{
		APIName:     "manuals",
		DisplayName: "Maintenance Manuals",
	})
	if err != nil {
		t.Fatalf("create manuals media set: %v", err)
	}
	secMS, err := mediaStore.CreateMediaSet(orgCtx, ontName, "alice", []string{"CLASSIFICATION:SECRET"}, media.CreateMediaSetRequest{
		APIName:     "secret_manuals",
		DisplayName: "Secret Manuals",
		Markings:    []string{"CLASSIFICATION:SECRET"},
	})
	if err != nil {
		t.Fatalf("create secret_manuals media set: %v", err)
	}
	pubDoc, err := mediaStore.IngestDocument(orgCtx, media.IngestDocumentRequest{
		Ontology:      ontName,
		MediaSetID:    pubMS.ID,
		Filename:      "amm-29.txt",
		ContentType:   "text/plain",
		Data:          []byte("HYDRAULIC-SYSTEM-MANUAL-PAGE-1-CONTENT"),
		EmbeddingMode: media.EmbeddingModeDeterministic,
		UploadedBy:    "alice",
	})
	if err != nil {
		t.Fatalf("ingest pubDoc: %v", err)
	}
	secDoc, err := mediaStore.IngestDocument(orgCtx, media.IngestDocumentRequest{
		Ontology:      ontName,
		MediaSetID:    secMS.ID,
		Filename:      "secret-amm.txt",
		ContentType:   "text/plain",
		Data:          []byte("CLASSIFIED-CONTENT-TOP-SECRET"),
		EmbeddingMode: media.EmbeddingModeDeterministic,
		UploadedBy:    "alice",
		CallerMarks:   []string{"CLASSIFICATION:SECRET"},
	})
	if err != nil {
		t.Fatalf("ingest secDoc: %v", err)
	}
	var pngBuf bytes.Buffer
	_ = png.Encode(&pngBuf, image.NewRGBA(image.Rect(0, 0, 2, 2)))
	imgDoc, err := mediaStore.IngestDocument(orgCtx, media.IngestDocumentRequest{
		Ontology:      ontName,
		MediaSetID:    pubMS.ID,
		Filename:      "diagram.png",
		ContentType:   "image/png",
		Data:          pngBuf.Bytes(),
		EmbeddingMode: media.EmbeddingModeDeterministic,
		UploadedBy:    "alice",
	})
	if err != nil {
		t.Fatalf("ingest imgDoc: %v", err)
	}

	// 2. Test action-service PGMediaReferenceValidator + 409 VIRTUAL_OBJECT_READ_ONLY.
	committer := action.NewPGCommitter(pool, store)
	eng := &action.Engine{
		Ontologies: fakeOnt{ont},
		Objects:    store,
		Authz:      authz.AllowAll{},
		Committer:  committer,
		MediaRefs:  &action.PGMediaReferenceValidator{Pool: pool, Compass: compassguard.New(pool)},
	}

	// 2a. Caller lacking CLASSIFICATION:SECRET cannot bind secret_manuals doc -> 403 MEDIA_REFERENCE_ACCESS_DENIED.
	_, err = eng.Apply(orgCtx, action.ApplyRequest{
		ActionType: "createInspection",
		Actor:      action.Actor{ID: "bob", Kind: action.ActorUser, OrgID: orgID, Groups: []string{"APAC"}, Clearance: "CONFIDENTIAL"},
		Parameters: map[string]any{
			"id":        "INSP-DENY",
			"title":     "Denied Bind",
			"region":    "APAC",
			"manualRef": map[string]any{"mediaSet": "secret_manuals", "documentId": secDoc.ID},
		},
	})
	if ae := apperr.As(err); ae == nil || ae.HTTPStatus != http.StatusForbidden || ae.Code != "MEDIA_REFERENCE_ACCESS_DENIED" {
		t.Fatalf("expected 403 MEDIA_REFERENCE_ACCESS_DENIED on unauthorized mediaSet bind, got %v", err)
	}

	// 2b. MIME mismatch against mediaConstraint (image/png not in [text/plain, application/pdf]) -> 422 MEDIA_CONSTRAINT_VIOLATION.
	_, err = eng.Apply(orgCtx, action.ApplyRequest{
		ActionType: "createInspection",
		Actor:      action.Actor{ID: "alice", Kind: action.ActorUser, OrgID: orgID, Groups: []string{"APAC"}, Clearance: "RESTRICTED"},
		Parameters: map[string]any{
			"id":        "INSP-BADMIME",
			"title":     "Bad Mime",
			"region":    "APAC",
			"manualRef": map[string]any{"mediaSet": "manuals", "documentId": imgDoc.ID},
		},
	})
	if ae := apperr.As(err); ae == nil || ae.HTTPStatus != http.StatusUnprocessableEntity || ae.Code != "MEDIA_CONSTRAINT_VIOLATION" {
		t.Fatalf("expected 422 MEDIA_CONSTRAINT_VIOLATION on disallowed MIME, got %v", err)
	}

	// 2c. Authorized write succeeds and enriches canonical sha256/filename/mimeType/versionNum.
	_, err = eng.Apply(orgCtx, action.ApplyRequest{
		ActionType: "createInspection",
		Actor:      action.Actor{ID: "alice", Kind: action.ActorUser, OrgID: orgID, Groups: []string{"APAC"}, Clearance: "RESTRICTED", Markings: []string{"CLASSIFICATION:SECRET"}},
		Parameters: map[string]any{
			"id":        "INSP-1",
			"title":     "Hydraulic Inspection",
			"region":    "APAC",
			"manualRef": map[string]any{"mediaSet": "manuals", "documentId": pubDoc.ID, "page": 1},
			"secretRef": map[string]any{"mediaSet": "secret_manuals", "documentId": secDoc.ID},
		},
	})
	if err != nil {
		t.Fatalf("authorized createInspection failed: %v", err)
	}
	_, err = eng.Apply(orgCtx, action.ApplyRequest{
		ActionType: "createInspection",
		Actor:      action.Actor{ID: "alice", Kind: action.ActorUser, OrgID: orgID, Groups: []string{"APAC"}, Clearance: "RESTRICTED", Markings: []string{"CLASSIFICATION:SECRET"}},
		Parameters: map[string]any{
			"id":        "INSP-SEC-HOST",
			"title":     "Secret Manual On Public Field",
			"region":    "APAC",
			"manualRef": map[string]any{"mediaSet": "secret_manuals", "documentId": secDoc.ID},
		},
	})
	if err != nil {
		t.Fatalf("createInspection INSP-SEC-HOST failed: %v", err)
	}

	// 2d. Mutating VIRTUAL object type without WRITEBACK returns 409 VIRTUAL_OBJECT_READ_ONLY.
	_, err = eng.Apply(orgCtx, action.ApplyRequest{
		ActionType: "mutateVirtual",
		Actor:      action.Actor{ID: "alice", Kind: action.ActorUser, OrgID: orgID},
		Parameters: map[string]any{"metricId": "M-1", "region": "APAC"},
	})
	if ae := apperr.As(err); ae == nil || ae.HTTPStatus != http.StatusConflict || ae.Code != "VIRTUAL_OBJECT_READ_ONLY" {
		t.Fatalf("expected 409 VIRTUAL_OBJECT_READ_ONLY, got %v", err)
	}

	// 3. Seed pipeline.dataset row for VirtualMetrics hosted Iceberg virtual table.
	if _, err := pool.Exec(baseCtx, `
INSERT INTO pipeline.dataset (id, org_id, ontology, name, display_name, catalog_namespace, table_name, default_branch, markings)
VALUES ($1, $2, $3, 'metrics_gold', 'Metrics Gold', 'ns_test', 'metrics_gold', 'main', ARRAY[]::text[])`,
		"ds_"+suffix, orgID, ontName); err != nil {
		t.Fatalf("seed pipeline.dataset: %v", err)
	}
	iceRunner := &fakeIcebergRunner{
		resp: &pipeline.RunnerDatasetQueryResult{
			Dataset:    "metrics_gold",
			Branch:     "main",
			SnapshotID: 7,
			Columns:    []string{"metric_id", "region", "secret_note"},
			Rows:       [][]any{{"M-1", "APAC", "TOP-SECRET-NOTE"}},
		},
	}
	virtExec := NewVirtualTableExecutor(nil, pool)
	virtExec.Runner = iceRunner

	readAudit := audit.NewPGReadAuditStore(pool)
	svc := &Service{
		Ontologies: fakeOnt{ont},
		Store:      store,
		Authz:      authz.AllowAll{},
		Media:      mediaStore,
		Compass:    compassguard.New(pool),
		ReadAudit:  readAudit,
		Virtual:    virtExec,
	}
	h := &Handler{Service: svc, Ontology: ontName, Auth: auth.HeaderAuthenticator{}}
	routes := h.Routes()

	doReq := func(method, path string, body string, hdrs map[string]string) *httptest.ResponseRecorder {
		req := httptest.NewRequest(method, path, strings.NewReader(body))
		req.Header.Set("X-Org-Id", orgID)
		for k, v := range hdrs {
			req.Header.Set(k, v)
		}
		rec := httptest.NewRecorder()
		routes.ServeHTTP(rec, req)
		return rec
	}

	// 4. Dual-gate GET /objects/InspectionRecord/INSP-1/media/manualRef
	// 4a. Authorized caller -> 200 metadata + audit.read_log(channel='media_reference').
	metaRec := doReq(http.MethodGet, fmt.Sprintf("/api/v1/ontologies/%s/objects/InspectionRecord/INSP-1/media/manualRef?meta=true", ontName), "", map[string]string{
		"X-Actor":           "alice",
		"X-Actor-Groups":    "APAC",
		"X-Actor-Clearance": "CONFIDENTIAL",
	})
	if metaRec.Code != http.StatusOK {
		t.Fatalf("expected 200 meta, got %d: %s", metaRec.Code, metaRec.Body.String())
	}
	var metaResp map[string]any
	if err := json.Unmarshal(metaRec.Body.Bytes(), &metaResp); err != nil {
		t.Fatalf("decode metaResp: %v", err)
	}
	if refMap, _ := metaResp["reference"].(map[string]any); refMap["sha256"] == "" || refMap["filename"] != "amm-29.txt" {
		t.Fatalf("expected enriched canonical envelope, got %+v", refMap)
	}

	// 4b. HTTP Range streaming -> 206 Partial Content with exact 10 bytes.
	rangeRec := doReq(http.MethodGet, fmt.Sprintf("/api/v1/ontologies/%s/objects/InspectionRecord/INSP-1/media/manualRef", ontName), "", map[string]string{
		"X-Actor":           "alice",
		"X-Actor-Groups":    "APAC",
		"X-Actor-Clearance": "CONFIDENTIAL",
		"Range":             "bytes=0-9",
	})
	if rangeRec.Code != http.StatusPartialContent || rangeRec.Body.String() != "HYDRAULIC-" {
		t.Fatalf("expected 206 'HYDRAULIC-', got status=%d body=%q", rangeRec.Code, rangeRec.Body.String())
	}

	// 4c. Gate 1 failure (host RestrictedView denies EU actor on APAC object) -> 403 MEDIA_REFERENCE_ACCESS_DENIED.
	rvDeny := doReq(http.MethodGet, fmt.Sprintf("/api/v1/ontologies/%s/objects/InspectionRecord/INSP-1/media/manualRef?meta=true", ontName), "", map[string]string{
		"X-Actor":           "bob",
		"X-Actor-Groups":    "EU",
		"X-Actor-Clearance": "RESTRICTED",
	})
	if rvDeny.Code != http.StatusForbidden || !strings.Contains(rvDeny.Body.String(), "MEDIA_REFERENCE_ACCESS_DENIED") {
		t.Fatalf("expected 403 MEDIA_REFERENCE_ACCESS_DENIED on host RestrictedView fail, got %d: %s", rvDeny.Code, rvDeny.Body.String())
	}

	// 4d. Gate 1 failure (property sensitivity RESTRICTED redacted for CONFIDENTIAL caller) -> 403 MEDIA_REFERENCE_ACCESS_DENIED.
	redDeny := doReq(http.MethodGet, fmt.Sprintf("/api/v1/ontologies/%s/objects/InspectionRecord/INSP-1/media/secretRef?meta=true", ontName), "", map[string]string{
		"X-Actor":           "bob",
		"X-Actor-Groups":    "APAC",
		"X-Actor-Clearance": "CONFIDENTIAL",
		"X-Actor-Markings":  "CLASSIFICATION:SECRET",
	})
	if redDeny.Code != http.StatusForbidden || !strings.Contains(redDeny.Body.String(), "MEDIA_REFERENCE_ACCESS_DENIED") {
		t.Fatalf("expected 403 MEDIA_REFERENCE_ACCESS_DENIED on redacted property, got %d: %s", redDeny.Code, redDeny.Body.String())
	}

	// 4e. Gate 2 failure (host visible, but caller lacks target MediaSet CLASSIFICATION:SECRET) -> 403 MEDIA_REFERENCE_ACCESS_DENIED.
	msDeny := doReq(http.MethodGet, fmt.Sprintf("/api/v1/ontologies/%s/objects/InspectionRecord/INSP-SEC-HOST/media/manualRef?meta=true", ontName), "", map[string]string{
		"X-Actor":           "bob",
		"X-Actor-Groups":    "APAC",
		"X-Actor-Clearance": "CONFIDENTIAL",
	})
	if msDeny.Code != http.StatusForbidden || !strings.Contains(msDeny.Body.String(), "MEDIA_REFERENCE_ACCESS_DENIED") {
		t.Fatalf("expected 403 MEDIA_REFERENCE_ACCESS_DENIED on target MediaSet marking fail, got %d: %s", msDeny.Code, msDeny.Body.String())
	}

	// 5. Virtual table hosted Iceberg query: sensitivity redaction (__redacted) + audit.read_log(channel='virtual_table').
	vRec := doReq(http.MethodPost, fmt.Sprintf("/api/v1/ontologies/%s/objects/VirtualMetrics/search", ontName), `{"pageSize":10}`, map[string]string{
		"Content-Type":      "application/json",
		"X-Actor":           "bob",
		"X-Actor-Groups":    "APAC",
		"X-Actor-Clearance": "CONFIDENTIAL",
	})
	if vRec.Code != http.StatusOK {
		t.Fatalf("virtual search status=%d body=%s", vRec.Code, vRec.Body.String())
	}
	if !strings.Contains(vRec.Body.String(), `"__redacted":["secretNote"]`) || strings.Contains(vRec.Body.String(), "TOP-SECRET-NOTE") {
		t.Fatalf("expected secretNote redacted on virtual table read, got: %s", vRec.Body.String())
	}

	// Verify both audit.read_log channels were written to PostgreSQL 19!
	auditRows, err := readAudit.ListReads(orgCtx, audit.ReadAuditFilter{OrgID: orgID, Ontology: ontName, Limit: 50})
	if err != nil {
		t.Fatalf("list read audit: %v", err)
	}
	seenMediaRefCh, seenVirtualCh := false, false
	for _, ev := range auditRows {
		if ev.Channel == "media_reference" && ev.Outcome == "ALLOWED" {
			seenMediaRefCh = true
		}
		if ev.Channel == "virtual_table" && ev.Outcome == "ALLOWED" {
			seenVirtualCh = true
		}
	}
	if !seenMediaRefCh || !seenVirtualCh {
		t.Fatalf("expected both media_reference (%v) and virtual_table (%v) channels in audit.read_log", seenMediaRefCh, seenVirtualCh)
	}

	// 5b. Fail-closed read audit check: broken ReadAudit store MUST return 503 READ_AUDIT_UNAVAILABLE on BOTH channels!
	svc.ReadAudit = failingReadAuditStore{err: errors.New("audit ledger offline")}
	failMediaRec := doReq(http.MethodGet, fmt.Sprintf("/api/v1/ontologies/%s/objects/InspectionRecord/INSP-1/media/manualRef?meta=true", ontName), "", map[string]string{
		"X-Actor":           "alice",
		"X-Actor-Groups":    "APAC",
		"X-Actor-Clearance": "CONFIDENTIAL",
	})
	if failMediaRec.Code != http.StatusServiceUnavailable {
		t.Fatalf("expected 503 READ_AUDIT_UNAVAILABLE for media_reference fail-closed audit, got %d", failMediaRec.Code)
	}
	failVirtRec := doReq(http.MethodPost, fmt.Sprintf("/api/v1/ontologies/%s/objects/VirtualMetrics/search", ontName), `{"pageSize":10}`, map[string]string{
		"Content-Type":      "application/json",
		"X-Actor":           "alice",
		"X-Actor-Groups":    "APAC",
		"X-Actor-Clearance": "RESTRICTED",
	})
	if failVirtRec.Code != http.StatusServiceUnavailable {
		t.Fatalf("expected 503 READ_AUDIT_UNAVAILABLE for virtual_table fail-closed audit, got %d", failVirtRec.Code)
	}
	svc.ReadAudit = readAudit

	// 6. Anti-dangling delete guard: DeleteDocument & DeleteMediaSet MUST return 409 MEDIA_DOCUMENT_REFERENCED.
	if err := mediaStore.DeleteDocument(orgCtx, ontName, pubDoc.ID); err == nil || apperr.As(err).HTTPStatus != http.StatusConflict || apperr.As(err).Code != "MEDIA_DOCUMENT_REFERENCED" {
		t.Fatalf("expected 409 MEDIA_DOCUMENT_REFERENCED on DeleteDocument, got %v", err)
	}
	if err := mediaStore.DeleteMediaSet(orgCtx, ontName, pubMS.ID); err == nil || apperr.As(err).HTTPStatus != http.StatusConflict || apperr.As(err).Code != "MEDIA_DOCUMENT_REFERENCED" {
		t.Fatalf("expected 409 MEDIA_DOCUMENT_REFERENCED on DeleteMediaSet, got %v", err)
	}

	// 7. HTTP 428 physical erasure tombstones referencing mediaReference columns across obj.*.
	boundDoc, err := mediaStore.IngestDocument(orgCtx, media.IngestDocumentRequest{
		Ontology:      ontName,
		MediaSetID:    pubMS.ID,
		Filename:      "bound-to-insp2.txt",
		ContentType:   "text/plain",
		Data:          []byte("BOUND-DOC-CONTENT"),
		ObjectType:    "InspectionRecord",
		ObjectPK:      "INSP-OWNER",
		EmbeddingMode: media.EmbeddingModeDeterministic,
		UploadedBy:    "alice",
	})
	if err != nil {
		t.Fatalf("ingest boundDoc: %v", err)
	}
	for _, id := range []string{"INSP-OWNER", "INSP-REF"} {
		if _, err := eng.Apply(orgCtx, action.ApplyRequest{
			ActionType: "createInspection",
			Actor:      action.Actor{ID: "alice", Kind: action.ActorUser, OrgID: orgID, Groups: []string{"APAC"}, Clearance: "RESTRICTED"},
			Parameters: map[string]any{
				"id":        id,
				"title":     "Owner/Ref " + id,
				"region":    "APAC",
				"manualRef": map[string]any{"mediaSet": "manuals", "documentId": boundDoc.ID},
			},
		}); err != nil {
			t.Fatalf("create %s: %v", id, err)
		}
	}
	erRes, err := store.EraseObject(orgCtx, pool, ont, "InspectionRecord", "INSP-OWNER", objstore.ErasureOptions{
		ReceiptID:      "rcpt_" + suffix,
		Actor:          "alice",
		SuppressResync: true,
	})
	if err != nil {
		t.Fatalf("EraseObject failed: %v", err)
	}
	if erRes.MediaDocsDeleted != 1 || erRes.MediaRefsTombstoned < 1 {
		t.Fatalf("expected MediaDocsDeleted=1 and MediaRefsTombstoned>=1, got %+v", erRes)
	}
	// Verify INSP-REF.manualRef was cleanly cleared (nullable property tombstoned to NULL).
	gotRefMap, err := store.GetMany(orgCtx, ont, []objstore.ObjectRef{{Type: "InspectionRecord", PK: "INSP-REF"}})
	if err != nil {
		t.Fatalf("GetMany INSP-REF: %v", err)
	}
	if got := gotRefMap[objstore.ObjectRef{Type: "InspectionRecord", PK: "INSP-REF"}]; got == nil || got.Props["manualRef"] != nil {
		t.Fatalf("expected INSP-REF.manualRef tombstoned to nil, got %+v", got)
	}
	_ = bytes.NewReader(nil)
}
