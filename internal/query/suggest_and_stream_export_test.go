package query

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"testing/fstest"
	"time"

	"github.com/parquet-go/parquet-go"
	"github.com/xuri/excelize/v2"

	"github.com/acme/ontology/internal/attachment"
	"github.com/acme/ontology/internal/objstore"
	"github.com/acme/ontology/internal/platform/apperr"
	"github.com/acme/ontology/internal/spec"
)

func compileSuggestAndExportTestOntology(t *testing.T) *spec.CompiledOntology {
	t.Helper()
	files, ld := spec.LoadFS(fstest.MapFS{
		"ontology.yaml": {Data: []byte("ontology:\n  apiName: fleet_ops\n  displayName: Fleet Ops\n")},
		"objects.yaml": {Data: []byte(`objectTypes:
  - apiName: Aircraft
    primaryKey: tail
    titleProperty: model
    properties:
      tail: { type: string, required: true }
      model: { type: string, required: true }
      secretCode:
        type: string
        sensitivity: CONFIDENTIAL
      fleetHours: { type: integer }
`)},
	}, ".")
	if ld.HasErrors(false) {
		t.Fatal(ld)
	}
	ont, diags := spec.Compile(files)
	if diags.HasErrors(false) {
		t.Fatal(diags)
	}
	ont.Version = 1
	return ont
}

func TestSecurityTrimmedSuggestPrefixFuzzyAndZeroLeak(t *testing.T) {
	ont := compileSuggestAndExportTestOntology(t)
	st := &fakeStore{
		objs: []*objstore.Object{
			{
				Ref:      objstore.ObjectRef{Type: "Aircraft", PK: "9V-SKA"},
				RID:      "ri.fleet_ops.aircraft.9V-SKA",
				Markings: []string{"ORGANIZATION:OPS"},
				Props:    map[string]any{"tail": "9V-SKA", "model": "Airbus A350-900", "secretCode": "ALPHA-CLASSIFIED", "fleetHours": int64(4200)},
			},
			{
				Ref:      objstore.ObjectRef{Type: "Aircraft", PK: "9V-SKB"},
				RID:      "ri.fleet_ops.aircraft.9V-SKB",
				Markings: []string{"ORGANIZATION:OPS", "CLASSIFICATION:SECRET"},
				Props:    map[string]any{"tail": "9V-SKB", "model": "Airbus A380-800", "secretCode": "OMEGA-SECRET", "fleetHours": int64(8100)},
			},
		},
	}
	svc := &Service{
		Ontologies: fakeOnt{o: ont},
		Store:      st,
	}

	opsCaller := Caller{ID: "ops", Clearance: "INTERNAL", Markings: []string{"ORGANIZATION:OPS"}}
	fullCaller := Caller{ID: "lead", Clearance: "CONFIDENTIAL", Markings: []string{"ORGANIZATION:OPS", "CLASSIFICATION:SECRET"}}

	// 1. Prefix match trims 9V-SKB (missing CLASSIFICATION:SECRET) and returns 9V-SKA only.
	res, err := svc.SuggestObjects(context.Background(), opsCaller, "Aircraft", SuggestObjectsRequest{
		Prefix: "Airbus",
		Limit:  5,
	})
	if err != nil {
		t.Fatalf("SuggestObjects failed: %v", err)
	}
	if len(res.Suggestions) != 1 || res.Suggestions[0].PK != "9V-SKA" {
		t.Fatalf("expected [9V-SKA] only, got %+v", res.Suggestions)
	}

	// 2. Zero-leak check: searching for CONFIDENTIAL secretCode value returns 0 hits for INTERNAL caller!
	leakRes, err := svc.SuggestObjects(context.Background(), opsCaller, "Aircraft", SuggestObjectsRequest{
		Prefix: "ALPHA-CLASSIFIED",
		Limit:  5,
	})
	if err != nil {
		t.Fatalf("SuggestObjects zero-leak check failed: %v", err)
	}
	if len(leakRes.Suggestions) != 0 {
		t.Fatalf("CONFIDENTIAL field leaked through /suggest for INTERNAL caller: %+v", leakRes.Suggestions)
	}

	// 3. Full caller sees both objects and can match fuzzy typo ("Airbs").
	fuzzyRes, err := svc.SuggestObjects(context.Background(), fullCaller, "", SuggestObjectsRequest{
		Prefix: "Airbs",
		Fuzzy:  true,
		Limit:  10,
	})
	if err != nil {
		t.Fatalf("fuzzy SuggestObjects failed: %v", err)
	}
	if len(fuzzyRes.Suggestions) != 2 {
		t.Fatalf("expected 2 fuzzy hits for fullCaller, got %+v", fuzzyRes.Suggestions)
	}
}

func TestAsyncStreamExportCSVParkuetXLSXAndMarkingsGate(t *testing.T) {
	ont := compileSuggestAndExportTestOntology(t)
	st := &fakeStore{
		objs: []*objstore.Object{
			{
				Ref:      objstore.ObjectRef{Type: "Aircraft", PK: "AC-01"},
				RID:      "ri.fleet_ops.aircraft.AC-01",
				Markings: []string{"ORGANIZATION:OPS"},
				Props:    map[string]any{"tail": "AC-01", "model": "A350", "secretCode": "TOP-1", "fleetHours": int64(100)},
			},
			{
				Ref:      objstore.ObjectRef{Type: "Aircraft", PK: "AC-02"},
				RID:      "ri.fleet_ops.aircraft.AC-02",
				Markings: []string{"ORGANIZATION:OPS"},
				Props:    map[string]any{"tail": "AC-02", "model": "B787", "secretCode": "TOP-2", "fleetHours": int64(250)},
			},
		},
	}
	blobs := attachment.NewMemBlobStorage("http://s3.local/exports")
	exports := NewMemExportStore()
	svc := &Service{
		Ontologies:  fakeOnt{o: ont},
		Store:       st,
		Exports:     exports,
		ReportBlobs: blobs,
	}

	caller := Caller{ID: "alice", OrgID: "default", Kind: "USER", Clearance: "INTERNAL", Markings: []string{"ORGANIZATION:OPS"}}

	// 1. Synchronous HTTP 428 checkpoint gate blocks async_stream export without justification.
	_, err := svc.ExportObjects(context.Background(), caller, ExportRequest{
		ObjectType: "Aircraft",
		Format:     "csv",
		Mode:       "async_stream",
	})
	if err == nil || apperr.As(err) == nil || apperr.As(err).HTTPStatus != http.StatusPreconditionRequired {
		t.Fatalf("expected 428 EXPORT_JUSTIFICATION_REQUIRED, got %v", err)
	}

	// 2. Run async_stream exports for CSV, Parquet, and XLSX and inspect S3 artifacts!
	for _, format := range []string{"csv", "parquet", "xlsx"} {
		out, err := svc.ExportObjects(context.Background(), caller, ExportRequest{
			ObjectType:    "Aircraft",
			Format:        format,
			Mode:          "async_stream",
			Justification: "Monthly fleet maintenance compliance audit",
		})
		if err != nil {
			t.Fatalf("ExportObjects async_stream %s failed: %v", format, err)
		}
		if !out.AsyncStream || out.Job == nil {
			t.Fatalf("expected async_stream outcome for %s, got %+v", format, out)
		}
		var completed *ExportJob
		deadline := time.Now().Add(5 * time.Second)
		for time.Now().Before(deadline) {
			j, gerr := exports.GetExportJob(callerCtx(context.Background(), caller), "fleet_ops", out.Job.ID)
			if gerr == nil && j.Status == "COMPLETED" {
				completed = j
				break
			}
			if gerr == nil && j.Status == "FAILED" {
				t.Fatalf("async_stream %s failed: %s", format, j.ErrorSummary)
			}
			time.Sleep(15 * time.Millisecond)
		}
		if completed == nil {
			t.Fatalf("async_stream %s did not complete within 5s", format)
		}
		if completed.RowCount != 2 || completed.ProcessedRows != 2 || completed.S3Key == "" || completed.ByteSize <= 0 {
			t.Fatalf("unexpected completed %s job: %+v", format, completed)
		}
		raw, rerr := blobs.GetObject(context.Background(), completed.S3Key, 10<<20)
		if rerr != nil {
			t.Fatalf("read S3 %s artifact: %v", format, rerr)
		}
		switch format {
		case "csv":
			txt := string(raw)
			if !strings.Contains(txt, "ONTO_EXPORT_WATERMARK:") || !strings.Contains(txt, "AC-01") || strings.Contains(txt, "TOP-1") {
				t.Fatalf("unexpected CSV stream output (or confidential secretCode leaked): %s", txt)
			}
		case "parquet":
			pf, perr := parquet.OpenFile(bytes.NewReader(raw), int64(len(raw)))
			if perr != nil || pf.NumRows() != 2 {
				t.Fatalf("invalid streamed Parquet file: rows=%d err=%v", pf.NumRows(), perr)
			}
		case "xlsx":
			xf, xerr := excelize.OpenReader(bytes.NewReader(raw))
			if xerr != nil {
				t.Fatalf("invalid streamed XLSX file: %v", xerr)
			}
			rows, _ := xf.GetRows(xf.GetSheetName(0))
			_ = xf.Close()
			if len(rows) != 4 || !strings.Contains(rows[0][0], "ONTO_EXPORT_WATERMARK:") {
				t.Fatalf("unexpected streamed XLSX rows: %+v", rows)
			}
		}

		// 3. Verify HTTP download endpoint enforces Markings re-check (403 when revoked) & supports ?presign=true.
		if format == "csv" {
			h := &Handler{Service: svc, AllowAnyOntology: true}
			// Revoked caller (missing ORGANIZATION:OPS) -> 403 MARKING_NOT_HELD!
			revokedCaller := Caller{ID: "alice", OrgID: "default", Kind: "USER", Clearance: "INTERNAL"}
			reqRevoked := httptest.NewRequest(http.MethodGet, "/api/v1/ontologies/fleet_ops/exports/"+completed.ID+"/download", nil)
			reqRevoked = reqRevoked.WithContext(withTrustedCaller(reqRevoked.Context(), revokedCaller))
			recRevoked := httptest.NewRecorder()
			h.Routes().ServeHTTP(recRevoked, reqRevoked)
			if recRevoked.Code != http.StatusForbidden {
				t.Fatalf("expected 403 when caller markings revoked before download, got %d: %s", recRevoked.Code, recRevoked.Body.String())
			}

			// Authorized caller with ?presign=true -> 200 JSON presigned URL!
			reqPre := httptest.NewRequest(http.MethodGet, "/api/v1/ontologies/fleet_ops/exports/"+completed.ID+"/download?presign=true", nil)
			reqPre = reqPre.WithContext(withTrustedCaller(reqPre.Context(), caller))
			recPre := httptest.NewRecorder()
			h.Routes().ServeHTTP(recPre, reqPre)
			if recPre.Code != http.StatusOK {
				t.Fatalf("expected 200 presigned download, got %d: %s", recPre.Code, recPre.Body.String())
			}
			var preResp map[string]any
			if err := json.Unmarshal(recPre.Body.Bytes(), &preResp); err != nil || preResp["download"] == nil {
				t.Fatalf("unexpected presign payload: %s", recPre.Body.String())
			}
		}
	}
}
