package query

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"sync"
	"testing"
	"testing/fstest"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/acme/ontology/internal/attachment"
	"github.com/acme/ontology/internal/auth"
	"github.com/acme/ontology/internal/media"
	"github.com/acme/ontology/internal/notify"
	"github.com/acme/ontology/internal/spec"
	"github.com/acme/ontology/internal/tenant"
)

func openQueryTestPGPool(t *testing.T) *pgxpool.Pool {
	t.Helper()
	dsn := os.Getenv("ONTO_TEST_DB_DSN")
	if dsn == "" {
		dsn = os.Getenv("ONTO_TEST_DSN")
	}
	if dsn == "" {
		t.Skip("ONTO_TEST_DB_DSN / ONTO_TEST_DSN not set; skipping PostgreSQL 19 extraction pipeline integration test")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	pool, err := pgxpool.New(ctx, dsn)
	if err != nil {
		t.Fatalf("pgxpool.New: %v", err)
	}
	t.Cleanup(pool.Close)
	return pool
}

func buildExtractionPipelineTestOntology(t *testing.T) *spec.CompiledOntology {
	t.Helper()
	files, ld := spec.LoadFS(fstest.MapFS{
		"ontology.yaml": {Data: []byte("ontology:\n  apiName: mro\n")},
		"defect.yaml": {Data: []byte(`
objectType:
  apiName: DefectReport
  primaryKey: reportId
  titleProperty: title
  properties:
    reportId: { type: string, required: true }
    title: { type: string, required: true }
    severity: { type: string }
    sourceDoc: { type: attachment }
`)},
		"action.yaml": {Data: []byte(`
actionType:
  apiName: createDefectWithDoc
  displayName: Create Defect Report
  parameters:
    reportId: { type: string, required: true }
    title: { type: string, required: true }
    severity: { type: string, required: false }
    sourceDoc: { type: attachment, required: false }
  rules:
    - createObject:
        objectType: DefectReport
        set:
          reportId: "{{reportId}}"
          title: "{{title}}"
          severity: "{{severity}}"
          sourceDoc: "{{sourceDoc}}"
`)},
	}, "mem")
	if ld.HasErrors(false) {
		t.Fatalf("load spec: %v", ld)
	}
	ont, cd := spec.Compile(files)
	if cd.HasErrors(false) {
		t.Fatalf("compile spec: %v", cd)
	}
	ont.Version = 1
	return ont
}

func TestExtractionPipelineDualTrackAutoCommitProvenanceAndReviewNotification(t *testing.T) {
	pool := openQueryTestPGPool(t)
	ont := buildExtractionPipelineTestOntology(t)

	orgAlpha := "org_epipe_alpha_" + time.Now().Format("150405")
	orgBeta := "org_epipe_beta_" + time.Now().Format("150405")
	ctxAlpha := tenant.WithStrictRLS(tenant.WithOrg(context.Background(), orgAlpha), true)
	ctxBeta := tenant.WithStrictRLS(tenant.WithOrg(context.Background(), orgBeta), true)
	if err := tenant.CheckStrictRLS(ctxAlpha, pool); err != nil {
		t.Fatalf("strict RLS check failed: %v", err)
	}

	// Capture outgoing action-service calls to verify automatic provenance attachment binding.
	var mu sync.Mutex
	var capturedParams []map[string]any
	actionSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body struct {
			Parameters map[string]any `json:"parameters"`
		}
		_ = json.NewDecoder(r.Body).Decode(&body)
		mu.Lock()
		capturedParams = append(capturedParams, body.Parameters)
		mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"actionRid": "ri.action-run.epipe-001",
			"status":    "COMMITTED",
		})
	}))
	defer actionSrv.Close()

	attStore := attachment.NewMemStore()
	attBlobs := attachment.NewMemBlobStorage("http://s3.local/onto")
	attMgr := &attachment.Manager{Store: attStore, Blobs: attBlobs}

	embedRouter := &media.EmbedderRouter{DefaultMode: media.EmbeddingModeDeterministic, Dim: media.DefaultEmbeddingDim}
	mediaStore := media.NewStore(pool, embedRouter)
	notifyStore := notify.NewPGStore(pool)
	notifySvc := notify.NewService(notifyStore, nil, nil, nil)

	h := &Handler{
		Service: &Service{
			Ontologies:       fixedOntSource{ont},
			Media:            mediaStore,
			Vision:           &media.VisionExtractor{Provider: "openai"}, // no live key configured
			ActionServiceURL: actionSrv.URL,
			Attachments:      attMgr,
			Notify:           notifySvc,
		},
		Ontology: "mro",
		Auth:     auth.HeaderAuthenticator{},
	}
	router := h.Routes()

	// Create Media Set in orgAlpha and clean up after test.
	ms, err := mediaStore.CreateMediaSet(ctxAlpha, "mro", "alice", nil, media.CreateMediaSetRequest{
		APIName:     "inspection_reports",
		DisplayName: "Inspection Reports",
	})
	if err != nil {
		t.Fatalf("CreateMediaSet: %v", err)
	}
	t.Cleanup(func() {
		_ = mediaStore.DeleteMediaSet(ctxAlpha, "mro", ms.ID)
		_, _ = pool.Exec(context.Background(), `DELETE FROM notify.inbox_item WHERE org_id = $1`, orgAlpha)
	})

	doJSON := func(method, path, orgID, actor string, payload any) *httptest.ResponseRecorder {
		var buf bytes.Buffer
		if payload != nil {
			_ = json.NewEncoder(&buf).Encode(payload)
		}
		req := httptest.NewRequest(method, path, &buf)
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("X-Org-Id", orgID)
		req.Header.Set("X-Actor", actor)
		req.Header.Set(media.EmbeddingModeHeader, media.EmbeddingModeDeterministic)
		rec := httptest.NewRecorder()
		router.ServeHTTP(rec, req)
		return rec
	}

	// 1. Create high-confidence auto-commit pipeline (replay mode, threshold 0.50, triggerOnIngest=true).
	autoOn := true
	threshLow := 0.50
	rec := doJSON(http.MethodPost, "/api/v1/ontologies/mro/media-sets/"+ms.ID+"/pipelines", orgAlpha, "alice", media.UpsertExtractionPipelineRequest{
		Name:                "auto-defect-intake",
		TargetObjectType:    "DefectReport",
		TargetActionType:    "createDefectWithDoc",
		AttachmentParam:     "sourceDoc",
		ProviderMode:        media.VisionModeReplay,
		AutoCommitEnabled:   &autoOn,
		AutoCommitThreshold: &threshLow,
		TriggerOnIngest:     &autoOn,
		ReviewerUsers:       []string{"inspector_chen"},
	})
	if rec.Code != http.StatusCreated {
		t.Fatalf("create pipeline status=%d body=%s", rec.Code, rec.Body.String())
	}
	var autoPipe media.ExtractionPipeline
	_ = json.Unmarshal(rec.Body.Bytes(), &autoPipe)

	// Verify PG 19 strict RLS: orgBeta cannot see orgAlpha's pipeline.
	betaPipes, err := mediaStore.ListExtractionPipelines(ctxBeta, "mro", ms.ID)
	if err != nil || len(betaPipes) != 0 {
		t.Fatalf("strict RLS violation: orgBeta saw %+v err=%v", betaPipes, err)
	}

	// 2. Upload document -> automatically triggers pipeline -> AUTO_COMMITTED + automatic provenance attachment!
	docText := "reportId: DEF-9001\ntitle: Crack near wing root fastener\nseverity: HIGH\n"
	ingestRec := doJSON(http.MethodPost, "/api/v1/ontologies/mro/media-sets/"+ms.ID+"/documents", orgAlpha, "alice", map[string]any{
		"filename":    "wing_inspection.txt",
		"contentType": "text/plain",
		"textContent": docText,
	})
	if ingestRec.Code != http.StatusCreated {
		t.Fatalf("ingest document status=%d body=%s", ingestRec.Code, ingestRec.Body.String())
	}
	var ingestResp struct {
		ID              string                    `json:"id"`
		PipelineResults []media.PipelineRunResult `json:"pipelineResults"`
	}
	_ = json.Unmarshal(ingestRec.Body.Bytes(), &ingestResp)
	if len(ingestResp.PipelineResults) != 1 {
		t.Fatalf("expected 1 pipelineResult on ingest, got %+v", ingestResp.PipelineResults)
	}
	pr := ingestResp.PipelineResults[0]
	if pr.Outcome != "AUTO_COMMITTED" || pr.Draft == nil || pr.Draft.Status != "AUTO_COMMITTED" {
		t.Fatalf("expected AUTO_COMMITTED outcome, got %+v", pr)
	}
	if pr.BoundAttachmentID == "" || pr.Draft.BoundAttachmentID != pr.BoundAttachmentID {
		t.Fatalf("expected provenance attachment auto-bound, got %+v", pr)
	}
	mu.Lock()
	if len(capturedParams) != 1 || capturedParams[0]["sourceDoc"] != pr.BoundAttachmentID {
		t.Fatalf("expected action-service to receive bound attachmentId %q, got %+v", pr.BoundAttachmentID, capturedParams)
	}
	mu.Unlock()
	attRec, err := attStore.Get(ctxAlpha, "mro", pr.BoundAttachmentID)
	if err != nil || attRec == nil || attRec.Filename != "wing_inspection.txt" {
		t.Fatalf("expected staged provenance attachment record, got rec=%+v err=%v", attRec, err)
	}

	// Attempting to re-commit an AUTO_COMMITTED draft must return 409 DRAFT_ALREADY_SUBMITTED.
	dupCommit := doJSON(http.MethodPost, "/api/v1/ontologies/mro/media-sets/drafts/"+pr.Draft.ID+"/commit", orgAlpha, "alice", map[string]any{})
	if dupCommit.Code != http.StatusConflict {
		t.Fatalf("expected 409 on re-committing AUTO_COMMITTED draft, got %d %s", dupCommit.Code, dupCommit.Body.String())
	}

	// 3. Create strict threshold pipeline (0.99) -> falls back to PENDING_REVIEW + emits EXTRACTION_REVIEW notification!
	triggerOff := false
	threshHigh := 0.99
	rec2 := doJSON(http.MethodPost, "/api/v1/ontologies/mro/media-sets/"+ms.ID+"/pipelines", orgAlpha, "alice", media.UpsertExtractionPipelineRequest{
		Name:                "strict-review-intake",
		TargetObjectType:    "DefectReport",
		TargetActionType:    "createDefectWithDoc",
		ProviderMode:        media.VisionModeReplay,
		AutoCommitEnabled:   &autoOn,
		AutoCommitThreshold: &threshHigh,
		TriggerOnIngest:     &triggerOff,
		ReviewerUsers:       []string{"inspector_chen"},
	})
	if rec2.Code != http.StatusCreated {
		t.Fatalf("create strict pipeline status=%d body=%s", rec2.Code, rec2.Body.String())
	}
	var strictPipe media.ExtractionPipeline
	_ = json.Unmarshal(rec2.Body.Bytes(), &strictPipe)

	runRec := doJSON(http.MethodPost, "/api/v1/ontologies/mro/media-sets/"+ms.ID+"/pipelines/"+strictPipe.ID+"/run", orgAlpha, "alice", media.RunExtractionPipelineRequest{
		DocumentID: ingestResp.ID,
	})
	if runRec.Code != http.StatusOK {
		t.Fatalf("run strict pipeline status=%d body=%s", runRec.Code, runRec.Body.String())
	}
	var runRes media.PipelineRunResult
	_ = json.Unmarshal(runRec.Body.Bytes(), &runRes)
	if runRes.Outcome != "PENDING_REVIEW" || runRes.Draft == nil || runRes.Draft.Status != "PENDING_REVIEW" {
		t.Fatalf("expected PENDING_REVIEW when minConfidence < 0.99, got %+v", runRes)
	}
	if runRes.NotifiedCount != 1 {
		t.Fatalf("expected 1 EXTRACTION_REVIEW inbox notification, got %d", runRes.NotifiedCount)
	}

	// Verify real PG 19 notify.inbox_item row for inspector_chen.
	inboxItems, _, err := notifyStore.ListInbox(ctxAlpha, "inspector_chen", notify.InboxFilter{Category: notify.CategoryExtractionReview})
	if err != nil || len(inboxItems) != 1 {
		t.Fatalf("expected 1 EXTRACTION_REVIEW inbox item for inspector_chen, got %+v err=%v", inboxItems, err)
	}
	if !strings.Contains(inboxItems[0].DeepLink, "page=media-sets") || !strings.Contains(inboxItems[0].DeepLink, runRes.Draft.ID) {
		t.Fatalf("unexpected EXTRACTION_REVIEW deepLink: %q", inboxItems[0].DeepLink)
	}

	// 4. Human-reviewed commit ALSO automatically binds provenance attachment when unset!
	manualCommit := doJSON(http.MethodPost, "/api/v1/ontologies/mro/media-sets/drafts/"+runRes.Draft.ID+"/commit", orgAlpha, "alice", map[string]any{
		"reviewNotes": "Verified by QA inspector",
	})
	if manualCommit.Code != http.StatusOK {
		t.Fatalf("manual draft commit status=%d body=%s", manualCommit.Code, manualCommit.Body.String())
	}
	var commitOut struct {
		Draft media.ExtractionDraft `json:"draft"`
	}
	_ = json.Unmarshal(manualCommit.Body.Bytes(), &commitOut)
	if commitOut.Draft.Status != "SUBMITTED" || commitOut.Draft.BoundAttachmentID == "" {
		t.Fatalf("expected SUBMITTED draft with auto-bound provenance attachment, got %+v", commitOut.Draft)
	}

	// 5. Strict live-mode check: never silently degrade from live to replay when Vision API key is unset -> must return 503.
	liveRec := doJSON(http.MethodPost, "/api/v1/ontologies/mro/media-sets/"+ms.ID+"/pipelines/"+strictPipe.ID+"/run", orgAlpha, "alice", media.RunExtractionPipelineRequest{
		DocumentID:   ingestResp.ID,
		ProviderMode: media.VisionModeLive,
	})
	if liveRec.Code != http.StatusServiceUnavailable {
		t.Fatalf("expected 503 when live Vision API key is unset, got %d %s", liveRec.Code, liveRec.Body.String())
	}
}
