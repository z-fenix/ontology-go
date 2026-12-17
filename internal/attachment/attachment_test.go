package attachment

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"testing/fstest"
	"time"

	"github.com/acme/ontology/internal/objstore"
	"github.com/acme/ontology/internal/platform/apperr"
	"github.com/acme/ontology/internal/spec"
)

func testOntology(t *testing.T) *spec.CompiledOntology {
	t.Helper()
	files, ld := spec.LoadFS(fstest.MapFS{
		"ontology.yaml": {Data: []byte("ontology:\n  apiName: mro\n")},
		"doc.yaml": {Data: []byte(`
objectType:
  apiName: ManualDoc
  primaryKey: docId
  titleProperty: docId
  properties:
    docId: { type: string, required: true }
    file: attachment
`)},
	}, "mem")
	if ld.HasErrors(false) {
		t.Fatalf("load: %v", ld)
	}
	ont, cd := spec.Compile(files)
	if cd.HasErrors(false) {
		t.Fatalf("compile: %v", cd)
	}
	return ont
}

func TestS3SigV4PresignAndLifecycle(t *testing.T) {
	now := time.Date(2026, 12, 16, 5, 0, 0, 0, time.UTC)
	s3 := &S3Client{
		Endpoint:        "https://s3.ap-southeast-1.amazonaws.com",
		Region:          "ap-southeast-1",
		Bucket:          "onto-files",
		AccessKeyID:     "AKIAEXAMPLE",
		SecretAccessKey: "wJalrXUtnFEMI/K7MDENG+bPxRfiCYEXAMPLEKEY",
	}
	putReq, err := s3.PresignPut("mro/staging/alice/att-1/report.pdf", "application/pdf", 15*time.Minute, now)
	if err != nil {
		t.Fatalf("PresignPut: %v", err)
	}
	if !strings.Contains(putReq.URL, "X-Amz-Algorithm=AWS4-HMAC-SHA256") ||
		!strings.Contains(putReq.URL, "X-Amz-SignedHeaders=") ||
		!strings.Contains(putReq.URL, "X-Amz-Signature=") {
		t.Errorf("unexpected presigned PUT URL: %s", putReq.URL)
	}

	getReq, err := s3.PresignGet("mro/staging/alice/att-1/report.pdf", "report.pdf", "application/pdf", 15*time.Minute, now)
	if err != nil || !strings.Contains(getReq.URL, "response-content-disposition=") {
		t.Fatalf("PresignGet = %+v, err=%v", getReq, err)
	}

	// Full two-phase upload -> bind -> hijacking guard -> orphan GC -> text extraction.
	ctx := context.Background()
	ont := testOntology(t)
	blobs := NewMemBlobStorage("http://s3.local/onto")
	store := NewMemStore()
	curTime := now
	mgr := &Manager{Store: store, Blobs: blobs, Now: func() time.Time { return curTime }}

	up, err := mgr.InitiateUpload(ctx, "mro", "alice", UploadRequest{
		Filename:    "hydraulic_notes.md",
		ContentType: "text/markdown",
		SizeBytes:   42,
	})
	if err != nil {
		t.Fatalf("InitiateUpload: %v", err)
	}
	rec, _ := store.Get(ctx, "mro", up.AttachmentID)
	blobs.PutBytes(rec.S3Key, []byte("# Hydraulic System\nCheck actuator pressure."))

	// Another user (mallory) cannot hijack alice's STAGING upload.
	hijackErr := mgr.BindEdits(ctx, ont, "mallory", []objstore.Edit{{
		Op:      objstore.OpCreate,
		Ref:     objstore.ObjectRef{Type: "ManualDoc", PK: "D-2"},
		Changes: map[string]any{"docId": "D-2", "file": up.AttachmentID},
	}})
	if ae := apperr.As(hijackErr); ae == nil || ae.Code != "ATTACHMENT_ACCESS_DENIED" {
		t.Fatalf("expected ATTACHMENT_ACCESS_DENIED, got %v", hijackErr)
	}

	// Alice binds her STAGING upload to ManualDoc/D-1.
	if err := mgr.BindEdits(ctx, ont, "alice", []objstore.Edit{{
		Op:      objstore.OpCreate,
		Ref:     objstore.ObjectRef{Type: "ManualDoc", PK: "D-1"},
		Changes: map[string]any{"docId": "D-1", "file": up.AttachmentID},
	}}); err != nil {
		t.Fatalf("BindEdits: %v", err)
	}

	// Rebinding the same attachment to a different object is rejected.
	rebindErr := mgr.BindEdits(ctx, ont, "alice", []objstore.Edit{{
		Op:      objstore.OpCreate,
		Ref:     objstore.ObjectRef{Type: "ManualDoc", PK: "D-3"},
		Changes: map[string]any{"docId": "D-3", "file": up.AttachmentID},
	}})
	if ae := apperr.As(rebindErr); ae == nil || ae.Code != "ATTACHMENT_ALREADY_BOUND" {
		t.Fatalf("expected ATTACHMENT_ALREADY_BOUND, got %v", rebindErr)
	}

	// Direct markdown text extraction + external PDF OCR HTTP extractor.
	ext := &TextExtractor{Store: store, Blobs: blobs}
	mdText, err := ext.ExtractAttachmentText(ctx, "mro", up.AttachmentID)
	if err != nil || !strings.Contains(mdText, "Check actuator pressure.") {
		t.Fatalf("markdown extraction = %q, err=%v", mdText, err)
	}

	ocrSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("X-Filename") != "schematic.pdf" {
			t.Errorf("X-Filename = %q", r.Header.Get("X-Filename"))
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"text":"Landing gear schematic rev 4"}`))
	}))
	defer ocrSrv.Close()
	ext.ExtractorURL = ocrSrv.URL

	pdfUp, _ := mgr.InitiateUpload(ctx, "mro", "alice", UploadRequest{Filename: "schematic.pdf", ContentType: "application/pdf", SizeBytes: 128})
	pdfRec, _ := store.Get(ctx, "mro", pdfUp.AttachmentID)
	blobs.PutBytes(pdfRec.S3Key, []byte("%PDF-1.7 fake bytes"))
	_ = mgr.BindEdits(ctx, ont, "alice", []objstore.Edit{{
		Op: objstore.OpModify, Ref: objstore.ObjectRef{Type: "ManualDoc", PK: "D-1"},
		Changes: map[string]any{"file": pdfUp.AttachmentID},
	}})
	pdfText, err := ext.ExtractAttachmentText(ctx, "mro", pdfUp.AttachmentID)
	if err != nil || pdfText != "Landing gear schematic rev 4" {
		t.Fatalf("PDF OCR extraction = %q, err=%v", pdfText, err)
	}

	// Orphan staging sweep deletes unbound 24h+ expired uploads from S3.
	orphan, _ := mgr.InitiateUpload(ctx, "mro", "alice", UploadRequest{Filename: "abandoned.bin", SizeBytes: 10})
	orphanRec, _ := store.Get(ctx, "mro", orphan.AttachmentID)
	blobs.PutBytes(orphanRec.S3Key, []byte("0123456789"))

	curTime = curTime.Add(25 * time.Hour)
	swept, err := mgr.SweepOrphans(ctx, 50)
	if err != nil || swept != 1 {
		t.Fatalf("SweepOrphans = %d, err=%v", swept, err)
	}
	if blobs.Has(orphanRec.S3Key) {
		t.Error("orphan S3 blob must be deleted")
	}
	if !blobs.Has(rec.S3Key) {
		t.Error("BOUND attachment blob must never be swept")
	}
}

func TestS3ClientPublicEndpointPresign(t *testing.T) {
	cli := &S3Client{
		Endpoint:        "http://rustfs:9000",
		PublicEndpoint:  "http://127.0.0.1:9000",
		Region:          "us-east-1",
		Bucket:          "ontology-attachments",
		AccessKeyID:     "onto",
		SecretAccessKey: "ontorustfssecret",
		PathStyle:       true,
	}
	now := time.Date(2026, 12, 17, 6, 0, 0, 0, time.UTC)
	putReq, err := cli.PresignPut("mro/att-1/doc.pdf", "application/pdf", 10*time.Minute, now)
	if err != nil {
		t.Fatalf("PresignPut failed: %v", err)
	}
	if !strings.HasPrefix(putReq.URL, "http://127.0.0.1:9000/ontology-attachments/mro/att-1/doc.pdf") {
		t.Fatalf("unexpected presign PUT URL: %s", putReq.URL)
	}
	getReq, err := cli.PresignGet("mro/att-1/doc.pdf", "doc.pdf", "application/pdf", 10*time.Minute, now)
	if err != nil {
		t.Fatalf("PresignGet failed: %v", err)
	}
	if !strings.HasPrefix(getReq.URL, "http://127.0.0.1:9000/ontology-attachments/mro/att-1/doc.pdf") {
		t.Fatalf("unexpected presign GET URL: %s", getReq.URL)
	}
}
