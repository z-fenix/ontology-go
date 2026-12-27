package query

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"image"
	"image/png"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"testing/fstest"
	"time"

	"github.com/acme/ontology/internal/attachment"
	"github.com/acme/ontology/internal/audit"
	"github.com/acme/ontology/internal/auth"
	"github.com/acme/ontology/internal/authz"
	"github.com/acme/ontology/internal/media"
	"github.com/acme/ontology/internal/objstore"
	"github.com/acme/ontology/internal/spec"
	"github.com/acme/ontology/internal/tenant"
)

func makeUnitPNG(t *testing.T) []byte {
	t.Helper()
	var buf bytes.Buffer
	if err := png.Encode(&buf, image.NewRGBA(image.Rect(0, 0, 2, 2))); err != nil {
		t.Fatalf("encode png: %v", err)
	}
	return buf.Bytes()
}

func makeUnitPDF(pages int) []byte {
	var kids []string
	var objs strings.Builder
	for i := 0; i < pages; i++ {
		num := 3 + i
		kids = append(kids, fmt.Sprintf("%d 0 R", num))
		fmt.Fprintf(&objs, "%d 0 obj\n<< /Type /Page /Parent 2 0 R /MediaBox [0 0 100 100] >>\nendobj\n", num)
	}
	return []byte(fmt.Sprintf("%%PDF-1.4\n1 0 obj\n<< /Type /Catalog /Pages 2 0 R >>\nendobj\n2 0 obj\n<< /Type /Pages /Kids [%s] /Count %d >>\nendobj\n%s%%%%EOF\n",
		strings.Join(kids, " "), pages, objs.String()))
}

func compileMultimodalQueryOntology(t *testing.T) *spec.CompiledOntology {
	t.Helper()
	files, d1 := spec.LoadFS(fstest.MapFS{
		"ontology.yaml": &fstest.MapFile{Data: []byte(`ontology:
  apiName: inspect_mm
  displayName: Inspection Multimodal
`)},
		"objects.yaml": &fstest.MapFile{Data: []byte(`objectTypes:
  - apiName: WorkOrder
    primaryKey: id
    titleProperty: title
    properties:
      id: { type: string, required: true }
      title: { type: string, required: true }
      photoAtt: { type: attachment }
      secretAtt:
        type: attachment
        sensitivity: RESTRICTED
      pdfAtt: { type: attachment }
      oversizeAtt: { type: attachment }
      galleryRefs: { type: "array<mediaReference>" }
`)},
	}, ".")
	if d1.HasErrors(false) {
		t.Fatalf("load spec: %v", d1)
	}
	ont, d2 := spec.Compile(files)
	if d2.HasErrors(false) {
		t.Fatalf("compile spec: %v", d2)
	}
	ont.Version = 1
	return ont
}

func TestResolveObjectMultimodalAttachmentDualGateQuotasAndFailClosedAudit(t *testing.T) {
	ont := compileMultimodalQueryOntology(t)
	ctx := tenant.WithOrg(context.Background(), "default")

	pngBytes := makeUnitPNG(t)
	pdf3Bytes := makeUnitPDF(3)
	oversizeBytes := bytes.Repeat([]byte{0x89, 'P', 'N', 'G', 0x0d, 0x0a, 0x1a, 0x0a}, (media.MaxMultimodalFileBytes/8)+16)

	attStore := attachment.NewMemStore()
	blobs := attachment.NewMemBlobStorage("http://s3.local")
	attSvc := &attachment.Manager{Store: attStore, Blobs: blobs}
	now := time.Now().UTC()

	seedAtt := func(id, filename, ct, prop string, data []byte, marks []string, bound bool) {
		s3Key := "inspect_mm/" + id + "/" + filename
		if err := blobs.PutObject(ctx, s3Key, ct, data); err != nil {
			t.Fatalf("PutObject %s: %v", id, err)
		}
		rec := attachment.Record{
			OrgID:        "default",
			AttachmentID: id,
			Ontology:     "inspect_mm",
			S3Key:        s3Key,
			Filename:     filename,
			ContentType:  ct,
			SizeBytes:    int64(len(data)),
			Status:       attachment.StatusStaging,
			UploaderID:   "alice",
			Markings:     marks,
			CreatedAt:    now,
			ExpiresAt:    now.Add(24 * time.Hour),
		}
		if err := attStore.SaveStaging(ctx, rec); err != nil {
			t.Fatalf("SaveStaging %s: %v", id, err)
		}
		if bound {
			if err := attStore.Bind(ctx, "inspect_mm", id, "WorkOrder", "WO-1", prop, marks, now); err != nil {
				t.Fatalf("Bind %s: %v", id, err)
			}
		}
	}

	seedAtt("att-png", "crack.png", "image/png", "photoAtt", pngBytes, []string{"CLASSIFICATION:SECRET"}, true)
	seedAtt("att-sec", "classified.png", "image/png", "secretAtt", pngBytes, nil, true)
	seedAtt("att-pdf", "report-3p.pdf", "application/pdf", "pdfAtt", pdf3Bytes, nil, true)
	seedAtt("att-big", "huge.png", "image/png", "oversizeAtt", oversizeBytes, nil, true)

	store := &fakeStore{
		objs: []*objstore.Object{
			{
				Ref: objstore.ObjectRef{Type: "WorkOrder", PK: "WO-1"},
				Props: map[string]any{
					"id":          "WO-1",
					"title":       "Blade Crack Check",
					"photoAtt":    "att-png",
					"secretAtt":   "att-sec",
					"pdfAtt":      "att-pdf",
					"oversizeAtt": "att-big",
					"galleryRefs": []any{
						map[string]any{"mediaSet": "ms", "documentId": "d1"},
						map[string]any{"mediaSet": "ms", "documentId": "d2"},
						map[string]any{"mediaSet": "ms", "documentId": "d3"},
						map[string]any{"mediaSet": "ms", "documentId": "d4"},
						map[string]any{"mediaSet": "ms", "documentId": "d5"},
					},
				},
			},
		},
	}

	readAudit := audit.NewMemoryReadAuditStore()
	svc := &Service{
		Ontologies:  fakeOnt{ont},
		Store:       store,
		Authz:       authz.AllowAll{},
		Attachments: attSvc,
		ReadAudit:   readAudit,
	}
	h := &Handler{
		Service:          svc,
		Ontology:         "inspect_mm",
		AllowAnyOntology: true,
		Auth:             auth.HeaderAuthenticator{},
		ServiceToken:     "unit-svc-secret",
	}
	router := h.Routes()

	call := func(actor, clearance, markings, prop string, body map[string]any, simToken string) *httptest.ResponseRecorder {
		raw, _ := json.Marshal(body)
		req := httptest.NewRequest(http.MethodPost, "/api/v1/ontologies/inspect_mm/objects/WorkOrder/WO-1/multimodal/"+prop, bytes.NewReader(raw))
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set(tenant.OrgHeader, "default")
		req.Header.Set("X-Actor", actor)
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

	// 1. Authorized PNG attachment -> 200 inline base64 + mandatory audit.read_log(channel='aip_multimodal').
	rr := call("alice", "RESTRICTED", "CLASSIFICATION:SECRET", "photoAtt", map[string]any{}, "")
	if rr.Code != http.StatusOK {
		t.Fatalf("expected 200 for photoAtt, got %d: %s", rr.Code, rr.Body.String())
	}
	var resp MultimodalResolveResponse
	_ = json.Unmarshal(rr.Body.Bytes(), &resp)
	if len(resp.Items) != 1 || resp.Items[0].DataBase64 != base64.StdEncoding.EncodeToString(pngBytes) || resp.Items[0].MimeType != "image/png" {
		t.Fatalf("unexpected PNG response: %+v", resp.Items)
	}
	if strings.Contains(rr.Body.String(), "http://") || strings.Contains(rr.Body.String(), "https://") {
		t.Fatalf("multimodal response must never emit presigned URLs: %s", rr.Body.String())
	}
	logs, _ := readAudit.ListReads(ctx, audit.ReadAuditFilter{OrgID: "default", Channel: "aip_multimodal"})
	if len(logs) != 1 || logs[0].Outcome != "ALLOWED" || logs[0].Operation != "AIP_MULTIMODAL_READ" {
		t.Fatalf("expected 1 ALLOWED aip_multimodal audit event, got %+v", logs)
	}

	// 2. Gate 2 attachment marking denied -> 403 MEDIA_REFERENCE_ACCESS_DENIED + DENIED audit.
	rr = call("bob", "RESTRICTED", "", "photoAtt", map[string]any{}, "")
	if rr.Code != http.StatusForbidden || !strings.Contains(rr.Body.String(), "MEDIA_REFERENCE_ACCESS_DENIED") {
		t.Fatalf("expected 403 MEDIA_REFERENCE_ACCESS_DENIED, got %d: %s", rr.Code, rr.Body.String())
	}

	// 3. Gate 1 property clearance redacted (PUBLIC caller reading RESTRICTED secretAtt) -> 403 MEDIA_REFERENCE_ACCESS_DENIED.
	rr = call("bob-sim", "PUBLIC", "CLASSIFICATION:SECRET", "secretAtt", map[string]any{}, "unit-svc-secret")
	if rr.Code != http.StatusForbidden || !strings.Contains(rr.Body.String(), "MEDIA_REFERENCE_ACCESS_DENIED") {
		t.Fatalf("expected 403 MEDIA_REFERENCE_ACCESS_DENIED on redacted secretAtt, got %d: %s", rr.Code, rr.Body.String())
	}

	// 4. PDF page count quota: 3-page PDF with maxPages=2 -> 413 MEDIA_INPUT_TOO_LARGE; maxPages=5 -> 200 OK.
	rr = call("alice", "RESTRICTED", "CLASSIFICATION:SECRET", "pdfAtt", map[string]any{"maxPages": 2}, "")
	if rr.Code != http.StatusRequestEntityTooLarge || !strings.Contains(rr.Body.String(), "MEDIA_INPUT_TOO_LARGE") {
		t.Fatalf("expected 413 MEDIA_INPUT_TOO_LARGE for 3-page PDF with maxPages=2, got %d: %s", rr.Code, rr.Body.String())
	}
	rr = call("alice", "RESTRICTED", "CLASSIFICATION:SECRET", "pdfAtt", map[string]any{"maxPages": 5}, "")
	if rr.Code != http.StatusOK {
		t.Fatalf("expected 200 for 3-page PDF with maxPages=5, got %d: %s", rr.Code, rr.Body.String())
	}

	// 5. > 10 MiB file -> 413 MEDIA_INPUT_TOO_LARGE.
	rr = call("alice", "RESTRICTED", "CLASSIFICATION:SECRET", "oversizeAtt", map[string]any{}, "")
	if rr.Code != http.StatusRequestEntityTooLarge || !strings.Contains(rr.Body.String(), "MEDIA_INPUT_TOO_LARGE") {
		t.Fatalf("expected 413 MEDIA_INPUT_TOO_LARGE for >10MiB attachment, got %d: %s", rr.Code, rr.Body.String())
	}

	// 6. Fail-closed audit.read_log: if audit store fails, return 503 READ_AUDIT_UNAVAILABLE and emit zero media bytes!
	svc.ReadAudit = failingReadAuditStore{err: errors.New("audit ledger offline")}
	rr = call("alice", "RESTRICTED", "CLASSIFICATION:SECRET", "photoAtt", map[string]any{}, "")
	if rr.Code != http.StatusServiceUnavailable || !strings.Contains(rr.Body.String(), "READ_AUDIT_UNAVAILABLE") {
		t.Fatalf("expected 503 READ_AUDIT_UNAVAILABLE when audit fails, got %d: %s", rr.Code, rr.Body.String())
	}
	if strings.Contains(rr.Body.String(), base64.StdEncoding.EncodeToString(pngBytes)) {
		t.Fatalf("fail-closed audit failure must never return media bytes")
	}

	// 7. Invalid X-IAM-Service-Token with X-Simulate-Caller: true -> 401.
	rr = call("bob-sim", "RESTRICTED", "CLASSIFICATION:SECRET", "photoAtt", map[string]any{}, "bad-token")
	if rr.Code != http.StatusUnauthorized {
		t.Fatalf("expected 401 for bad service token, got %d: %s", rr.Code, rr.Body.String())
	}
}
