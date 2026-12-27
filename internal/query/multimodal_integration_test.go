//go:build integration

package query

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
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
	"github.com/acme/ontology/internal/spec"
	"github.com/acme/ontology/internal/tenant"
)

func buildMinimalIntegrationPDF(pages int) []byte {
	var buf bytes.Buffer
	buf.WriteString("%PDF-1.4\n")
	offsets := []int{0}
	writeObj := func(body string) {
		offsets = append(offsets, buf.Len())
		buf.WriteString(body)
	}
	var kids []string
	for i := 0; i < pages; i++ {
		kids = append(kids, fmt.Sprintf("%d 0 R", 3+i))
	}
	writeObj("1 0 obj\n<< /Type /Catalog /Pages 2 0 R >>\nendobj\n")
	writeObj(fmt.Sprintf("2 0 obj\n<< /Type /Pages /Kids [%s] /Count %d >>\nendobj\n", strings.Join(kids, " "), pages))
	for i := 0; i < pages; i++ {
		objNum := 3 + i
		writeObj(fmt.Sprintf("%d 0 obj\n<< /Type /Page /Parent 2 0 R /MediaBox [0 0 200 200] >>\nendobj\n", objNum))
	}
	xrefOffset := buf.Len()
	fmt.Fprintf(&buf, "xref\n0 %d\n0000000000 65535 f \n", len(offsets))
	for _, off := range offsets[1:] {
		fmt.Fprintf(&buf, "%010d 00000 n \n", off)
	}
	fmt.Fprintf(&buf, "trailer\n<< /Size %d /Root 1 0 R >>\nstartxref\n%d\n%%%%EOF\n", len(offsets), xrefOffset)
	return buf.Bytes()
}

type testHeaderClearanceAuth struct{}

func (testHeaderClearanceAuth) Authenticate(r *http.Request) (auth.Principal, error) {
	p, err := (auth.HeaderAuthenticator{}).Authenticate(r)
	if err != nil {
		return p, err
	}
	p.Clearance = strings.ToUpper(strings.TrimSpace(r.Header.Get("X-Actor-Clearance")))
	return p, nil
}

func TestIntegrationAIPMultimodalDualGateQuotasAuditAndStrictRLS(t *testing.T) {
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
	orgA := "org_mm_a_" + suffix
	orgB := "org_mm_b_" + suffix
	ontName := "mm_it_" + suffix

	files := fstest.MapFS{
		"ontology.yaml": &fstest.MapFile{Data: []byte(fmt.Sprintf(`ontology:
  apiName: %s
  displayName: Multimodal AIP Integration
`, ontName))},
		"objects/all.yaml": &fstest.MapFile{Data: []byte(`objectTypes:
  - apiName: WorkOrder
    primaryKey: id
    titleProperty: title
    properties:
      id: { type: string, required: true }
      title: { type: string, required: true }
      region: { type: string, required: true }
      photoRef:
        type: mediaReference
        mediaConstraint:
          allowedMediaSets: [public_photos, secret_photos]
          acceptMimeTypes: ["image/png", "application/pdf"]
      secretRef:
        type: mediaReference
        sensitivity: RESTRICTED
      galleryRefs:
        type: "array<mediaReference>"
    restrictedView:
      combine: ALL
      rules:
        - expr: "region in actor.groups"
`)},
		"actions/all.yaml": &fstest.MapFile{Data: []byte(`actionTypes:
  - apiName: createWorkOrder
    parameters:
      id: { type: string, required: true }
      title: { type: string, required: true }
      region: { type: string, required: true }
      photoRef: { type: mediaReference }
      secretRef: { type: mediaReference }
    rules:
      - createObject:
          objectType: WorkOrder
          set:
            id: "{{id}}"
            title: "{{title}}"
            region: "{{region}}"
            photoRef: "{{photoRef}}"
            secretRef: "{{secretRef}}"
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
		_, _ = pool.Exec(baseCtx, fmt.Sprintf(`DROP TABLE IF EXISTS %s CASCADE`, ont.ObjectTypes["WorkOrder"].TableName))
		for _, org := range []string{orgA, orgB} {
			_, _ = pool.Exec(baseCtx, `DELETE FROM media.media_set WHERE org_id = $1`, org)
			_, _ = pool.Exec(baseCtx, `DELETE FROM audit.read_log WHERE org_id = $1`, org)
			_, _ = pool.Exec(baseCtx, `DELETE FROM edits.object_edit WHERE org_id = $1`, org)
			_, _ = pool.Exec(baseCtx, `DELETE FROM edits.action_run WHERE org_id = $1`, org)
			_, _ = pool.Exec(baseCtx, `DELETE FROM edits.outbox WHERE org_id = $1`, org)
		}
	})

	orgACtx := tenant.WithOrg(baseCtx, orgA)
	store := objstore.New(pool)
	embedRouter := &media.EmbedderRouter{DefaultMode: media.EmbeddingModeDeterministic, Dim: media.DefaultEmbeddingDim}
	mediaStore := media.NewStore(pool, embedRouter)
	mediaStore.OntologyProvider = func(context.Context, string) (*spec.CompiledOntology, error) {
		return ont, nil
	}

	pubMS, err := mediaStore.CreateMediaSet(orgACtx, ontName, "alice", nil, media.CreateMediaSetRequest{
		APIName:     "public_photos",
		DisplayName: "Public Photos",
	})
	if err != nil {
		t.Fatalf("create public_photos: %v", err)
	}
	secMS, err := mediaStore.CreateMediaSet(orgACtx, ontName, "alice", []string{"CLASSIFICATION:SECRET"}, media.CreateMediaSetRequest{
		APIName:     "secret_photos",
		DisplayName: "Secret Photos",
		Markings:    []string{"CLASSIFICATION:SECRET"},
	})
	if err != nil {
		t.Fatalf("create secret_photos: %v", err)
	}

	var pngBuf bytes.Buffer
	_ = png.Encode(&pngBuf, image.NewRGBA(image.Rect(0, 0, 2, 2)))
	pngBytes := pngBuf.Bytes()

	pubDoc, err := mediaStore.IngestDocument(orgACtx, media.IngestDocumentRequest{
		Ontology: ontName, MediaSetID: pubMS.ID, Filename: "wing.png", ContentType: "image/png",
		Data: pngBytes, EmbeddingMode: media.EmbeddingModeDeterministic, UploadedBy: "alice",
	})
	if err != nil {
		t.Fatalf("ingest pubDoc: %v", err)
	}
	secDoc, err := mediaStore.IngestDocument(orgACtx, media.IngestDocumentRequest{
		Ontology: ontName, MediaSetID: secMS.ID, Filename: "classified-report.pdf", ContentType: "application/pdf",
		Data: buildMinimalIntegrationPDF(3), EmbeddingMode: media.EmbeddingModeDeterministic, UploadedBy: "alice",
		CallerMarks: []string{"CLASSIFICATION:SECRET"},
	})
	if err != nil {
		t.Fatalf("ingest secDoc: %v", err)
	}

	eng := &action.Engine{
		Ontologies: fakeOnt{ont},
		Objects:    store,
		Authz:      authz.AllowAll{},
		Committer:  action.NewPGCommitter(pool, store),
		MediaRefs:  &action.PGMediaReferenceValidator{Pool: pool, Compass: compassguard.New(pool)},
	}
	pubRef := map[string]any{"mediaSet": "public_photos", "documentId": pubDoc.ID, "mimeType": "image/png"}
	secRef := map[string]any{"mediaSet": "secret_photos", "documentId": secDoc.ID, "mimeType": "application/pdf"}
	_, err = eng.Apply(orgACtx, action.ApplyRequest{
		ActionType: "createWorkOrder",
		Actor: action.Actor{
			ID: "alice", Kind: action.ActorUser, OrgID: orgA,
			Groups: []string{"APAC"}, Clearance: "RESTRICTED", Markings: []string{"CLASSIFICATION:SECRET"},
		},
		Parameters: map[string]any{
			"id":        "WO-MM-1",
			"title":     "Engine Cowling Inspection",
			"region":    "APAC",
			"photoRef":  pubRef,
			"secretRef": secRef,
		},
	})
	if err != nil {
		t.Fatalf("createWorkOrder: %v", err)
	}
	// Populate 5-item array<mediaReference> directly on the materialized table to verify >4 block 413 quota.
	galleryJSON, _ := json.Marshal([]any{pubRef, pubRef, pubRef, pubRef, pubRef})
	if _, err := pool.Exec(baseCtx,
		fmt.Sprintf(`UPDATE %s SET gallery_refs = $1::jsonb WHERE _org_id = $2 AND id = $3`, ont.ObjectTypes["WorkOrder"].TableName),
		string(galleryJSON), orgA, "WO-MM-1",
	); err != nil {
		t.Fatalf("seed gallery_refs: %v", err)
	}

	readAudit := audit.NewPGReadAuditStore(pool)
	svc := &Service{
		Ontologies: fakeOnt{ont},
		Store:      store,
		Authz:      authz.AllowAll{},
		Media:      mediaStore,
		Compass:    compassguard.New(pool),
		ReadAudit:  readAudit,
	}
	h := &Handler{
		Service:          svc,
		Ontology:         ontName,
		AllowAnyOntology: true,
		Auth:             testHeaderClearanceAuth{},
		ServiceToken:     "it-svc-token-secret",
	}
	router := h.Routes()

	doMM := func(org, actor, groups, clearance, markings, prop string, body map[string]any, simToken string) *httptest.ResponseRecorder {
		raw, _ := json.Marshal(body)
		req := httptest.NewRequest(http.MethodPost, fmt.Sprintf("/api/v1/ontologies/%s/objects/WorkOrder/WO-MM-1/multimodal/%s", ontName, prop), bytes.NewReader(raw))
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set(tenant.OrgHeader, org)
		req.Header.Set("X-Actor", actor)
		req.Header.Set("X-Actor-Groups", groups)
		req.Header.Set("X-Actor-Clearance", clearance)
		req.Header.Set("X-Actor-Markings", markings)
		if simToken != "" {
			req.Header.Set(HeaderSimulateCaller, "true")
			req.Header.Set(HeaderIAMServiceToken, simToken)
		}
		rr := httptest.NewRecorder()
		router.ServeHTTP(rr, req)
		return rr
	}

	// 1. Authorized caller reads photoRef -> 200 with inline base64 PNG and fail-closed audit.read_log(channel='aip_multimodal')!
	rr := doMM(orgA, "alice", "APAC", "RESTRICTED", "CLASSIFICATION:SECRET", "photoRef", map[string]any{}, "")
	if rr.Code != http.StatusOK {
		t.Fatalf("expected 200 for authorized photoRef, got %d: %s", rr.Code, rr.Body.String())
	}
	var okResp MultimodalResolveResponse
	if err := json.Unmarshal(rr.Body.Bytes(), &okResp); err != nil {
		t.Fatalf("decode okResp: %v", err)
	}
	if len(okResp.Items) != 1 || okResp.Items[0].MimeType != "image/png" || okResp.Items[0].DataBase64 != base64.StdEncoding.EncodeToString(pngBytes) {
		t.Fatalf("unexpected resolved PNG item: %+v", okResp.Items)
	}

	// 2. Authorized caller reads 3-page PDF secretRef with maxPages=2 -> 413 MEDIA_INPUT_TOO_LARGE!
	rr = doMM(orgA, "alice", "APAC", "RESTRICTED", "CLASSIFICATION:SECRET", "secretRef", map[string]any{"maxPages": 2}, "")
	if rr.Code != http.StatusRequestEntityTooLarge || !strings.Contains(rr.Body.String(), "MEDIA_INPUT_TOO_LARGE") {
		t.Fatalf("expected 413 MEDIA_INPUT_TOO_LARGE for 3-page PDF with maxPages=2, got %d: %s", rr.Code, rr.Body.String())
	}
	// With maxPages=5 -> 200 OK with pageCount=3!
	rr = doMM(orgA, "alice", "APAC", "RESTRICTED", "CLASSIFICATION:SECRET", "secretRef", map[string]any{"maxPages": 5}, "")
	if rr.Code != http.StatusOK {
		t.Fatalf("expected 200 for 3-page PDF with maxPages=5, got %d: %s", rr.Code, rr.Body.String())
	}
	var pdfResp MultimodalResolveResponse
	_ = json.Unmarshal(rr.Body.Bytes(), &pdfResp)
	if len(pdfResp.Items) != 1 || pdfResp.Items[0].PageCount != 3 || pdfResp.Items[0].MimeType != "application/pdf" {
		t.Fatalf("expected pageCount=3 application/pdf, got %+v", pdfResp.Items)
	}

	// 3. Array exceeding 4 media blocks -> 413 MEDIA_INPUT_TOO_LARGE!
	rr = doMM(orgA, "alice", "APAC", "RESTRICTED", "CLASSIFICATION:SECRET", "galleryRefs", map[string]any{}, "")
	if rr.Code != http.StatusRequestEntityTooLarge || !strings.Contains(rr.Body.String(), "MEDIA_INPUT_TOO_LARGE") {
		t.Fatalf("expected 413 MEDIA_INPUT_TOO_LARGE for 5-item galleryRefs, got %d: %s", rr.Code, rr.Body.String())
	}

	// 4. Simulated caller (via X-IAM-Service-Token + X-Simulate-Caller) lacking CLASSIFICATION:SECRET -> 403 MEDIA_REFERENCE_ACCESS_DENIED!
	rr = doMM(orgA, "bob-sim", "APAC", "RESTRICTED", "", "secretRef", map[string]any{}, "it-svc-token-secret")
	if rr.Code != http.StatusForbidden || !strings.Contains(rr.Body.String(), "MEDIA_REFERENCE_ACCESS_DENIED") {
		t.Fatalf("expected 403 MEDIA_REFERENCE_ACCESS_DENIED for simulated caller without secret marking, got %d: %s", rr.Code, rr.Body.String())
	}
	// Wrong service token -> 401 INVALID_SERVICE_TOKEN!
	rr = doMM(orgA, "bob-sim", "APAC", "RESTRICTED", "", "secretRef", map[string]any{}, "wrong-token")
	if rr.Code != http.StatusUnauthorized {
		t.Fatalf("expected 401 for wrong service token, got %d: %s", rr.Code, rr.Body.String())
	}

	// 5. Gate 1 RestrictedView denial (wrong region group EMEA) -> 403 MEDIA_REFERENCE_ACCESS_DENIED!
	rr = doMM(orgA, "carol", "EMEA", "RESTRICTED", "CLASSIFICATION:SECRET", "photoRef", map[string]any{}, "")
	if rr.Code != http.StatusForbidden || !strings.Contains(rr.Body.String(), "MEDIA_REFERENCE_ACCESS_DENIED") {
		t.Fatalf("expected 403 MEDIA_REFERENCE_ACCESS_DENIED for RestrictedView denial, got %d: %s", rr.Code, rr.Body.String())
	}

	// 6. Strict RLS cross-tenant isolation: orgB cannot see orgA's object or audit rows!
	rr = doMM(orgB, "alice", "APAC", "RESTRICTED", "CLASSIFICATION:SECRET", "photoRef", map[string]any{}, "")
	if rr.Code != http.StatusNotFound {
		t.Fatalf("expected 404 cross-tenant RLS isolation for orgB, got %d: %s", rr.Code, rr.Body.String())
	}

	// 7. Verify SHA-256 hash-chained audit.read_log rows with channel='aip_multimodal' exist in orgA and are invisible to orgB!
	logsA, err := readAudit.ListReads(orgACtx, audit.ReadAuditFilter{OrgID: orgA, Ontology: ontName, Channel: "aip_multimodal", Limit: 50})
	if err != nil {
		t.Fatalf("ListReads orgA: %v", err)
	}
	if len(logsA) < 4 {
		t.Fatalf("expected at least 4 aip_multimodal audit rows (2 ALLOWED + 2 DENIED), got %d", len(logsA))
	}
	if !audit.VerifyReadLogChain(logsA) {
		t.Fatalf("audit.read_log hash chain verification failed")
	}
	logsB, err := readAudit.ListReads(tenant.WithOrg(baseCtx, orgB), audit.ReadAuditFilter{OrgID: orgB, Ontology: ontName, Channel: "aip_multimodal", Limit: 50})
	if err != nil {
		t.Fatalf("ListReads orgB: %v", err)
	}
	if len(logsB) != 0 {
		t.Fatalf("expected 0 audit rows in orgB under strict RLS, got %d", len(logsB))
	}
}
