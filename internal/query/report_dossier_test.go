package query

import (
	"archive/zip"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/acme/ontology/internal/audit"
	"github.com/acme/ontology/internal/auth"
	"github.com/acme/ontology/internal/authz"
	"github.com/acme/ontology/internal/objstore"
	"github.com/acme/ontology/internal/platform/apperr"
	"github.com/acme/ontology/internal/spec"
	"github.com/acme/ontology/internal/tenant"
)

func newDossierTestService() (*Service, *audit.MemoryReadAuditStore) {
	ont := buildGraphAndReportTestOntology()
	ont.ObjectTypes["Aircraft"].Properties["model"] = &spec.Property{
		APIName: "model",
		Type:    spec.TypeRef{Base: spec.TString},
	}
	ont.ObjectTypes["Aircraft"].Properties["secretBudget"] = &spec.Property{
		APIName:     "secretBudget",
		Type:        spec.TypeRef{Base: spec.TDouble},
		Sensitivity: spec.SensRestricted,
	}
	store := &graphTestStore{
		objs: map[objstore.ObjectRef]*objstore.Object{
			{Type: "Aircraft", PK: "B-1001"}: {
				Ref:     objstore.ObjectRef{Type: "Aircraft", PK: "B-1001"},
				Version: 1,
				Props: map[string]any{
					"tailNumber":   "B-1001",
					"model":        "A320neo",
					"status":       "ACTIVE",
					"secretBudget": 990000.0,
				},
			},
			{Type: "Aircraft", PK: "B-1002"}: {
				Ref:     objstore.ObjectRef{Type: "Aircraft", PK: "B-1002"},
				Version: 1,
				Props: map[string]any{
					"tailNumber":   "B-1002",
					"model":        "C919",
					"status":       "MAINTENANCE",
					"secretBudget": 750000.0,
				},
			},
		},
		links: map[string][]objstore.ObjectRef{},
		hist:  map[string][]objstore.ObjectSnapshot{},
	}
	readAudit := &audit.MemoryReadAuditStore{}
	svc := &Service{
		Ontologies: quiverTestOntSource{ont: ont},
		Store:      store,
		Authz:      authz.AllowAll{},
		Clearances: authz.Clearances{"ops": spec.SensInternal, "admins": spec.SensRestricted},
		ObjectSets: NewMemObjectSetStore(),
		Exports:    NewMemExportStore(),
		ReadAudit:  readAudit,
	}
	return svc, readAudit
}

func TestParameterizedDossierEvaluationSinglePDFBatchZIPAndAudit(t *testing.T) {
	svc, readAudit := newDossierTestService()
	ctx := tenant.WithOrg(context.Background(), "default")
	lowClearanceCaller := Caller{ID: "analyst1", OrgID: "default", Kind: "USER", Groups: []string{"ops"}}
	highClearanceCaller := Caller{ID: "alice", OrgID: "default", Kind: "USER", Groups: []string{"admins"}, Roles: []string{"admin"}}

	// Create a parameterized dossier template with {{params.*}} interpolation and chart section.
	rpt, err := svc.CreateLiveReport(ctx, highClearanceCaller, CreateLiveReportRequest{
		Title:      "Aircraft Dossier: {{params.aircraft.tailNumber}}",
		Visibility: SavedVisibilityOrg,
		Parameters: []LiveReportParameter{
			{Name: "aircraft", Label: "Target Aircraft", Kind: "objectRef", ObjectType: "Aircraft", Required: true},
			{Name: "auditNote", Label: "Audit Note", Kind: "string", DefaultValue: "Standard Review"},
		},
		Sections: []LiveReportSection{
			{
				ID:       "intro",
				Kind:     "markdown",
				Title:    "Summary for {{params.aircraft.model}}",
				Markdown: "Tail={{params.aircraft.tailNumber}} | Budget={{params.aircraft.secretBudget}} | Note={{params.auditNote}}",
			},
			{
				ID:         "fleetChart",
				Kind:       "chart",
				Title:      "Fleet Status Distribution",
				ObjectType: "Aircraft",
				ChartType:  "bar",
				Op:         "count",
				GroupBy:    "status",
			},
			{
				ID:         "fleetTrend",
				Kind:       "chart",
				Title:      "Fleet Trend Line",
				ObjectType: "Aircraft",
				ChartType:  "line",
				Op:         "count",
				GroupBy:    "status",
			},
			{
				ID:         "fleetShare",
				Kind:       "chart",
				Title:      "Fleet Share Pie",
				ObjectType: "Aircraft",
				ChartType:  "pie",
				Op:         "count",
				GroupBy:    "status",
			},
		},
	})
	if err != nil {
		t.Fatalf("CreateLiveReport: %v", err)
	}

	// 1. Low-clearance caller sees [REDACTED] for RESTRICTED property interpolated into markdown!
	evLow, err := svc.EvaluateLiveReportWithParams(ctx, lowClearanceCaller, rpt.ID, map[string]any{"aircraft": "B-1001"})
	if err != nil {
		t.Fatalf("EvaluateLiveReportWithParams (low): %v", err)
	}
	if evLow.Title != "Aircraft Dossier: B-1001" {
		t.Fatalf("expected interpolated title, got %q", evLow.Title)
	}
	if !strings.Contains(evLow.Sections[0].Markdown, "Budget=[REDACTED]") {
		t.Fatalf("expected RESTRICTED property to be redacted in template markdown, got: %q", evLow.Sections[0].Markdown)
	}
	if strings.Contains(evLow.Sections[0].Markdown, "990000") {
		t.Fatalf("RESTRICTED value leaked into markdown: %q", evLow.Sections[0].Markdown)
	}

	// 2. Single dossier without justification on RESTRICTED report must fail closed with HTTP 428.
	_, err = svc.GenerateLiveReportDossiers(ctx, highClearanceCaller, rpt.ID, GenerateReportDossiersRequest{
		ObjectPK: "B-1001",
	})
	var ae *apperr.Error
	if !errors.As(err, &ae) || ae.HTTPStatus != http.StatusPreconditionRequired {
		t.Fatalf("expected HTTP 428 without justification, got: %v", err)
	}

	// 3. Batch cap > 100 objects must return 400 DOSSIER_BATCH_LIMIT_EXCEEDED.
	tooMany := make([]string, 101)
	for i := range tooMany {
		tooMany[i] = fmt.Sprintf("B-%04d", i)
	}
	_, err = svc.GenerateLiveReportDossiers(ctx, highClearanceCaller, rpt.ID, GenerateReportDossiersRequest{
		ObjectPKs:     tooMany,
		Justification: "Annual regulatory audit batch",
	})
	if !errors.As(err, &ae) || ae.Code != "DOSSIER_BATCH_LIMIT_EXCEEDED" {
		t.Fatalf("expected DOSSIER_BATCH_LIMIT_EXCEEDED for 101 objects, got: %v", err)
	}

	// 4. HTTP handler end-to-end: single PDF + batch ZIP + immutable audit.read_log(channel='report_dossier').
	h := &Handler{
		Service:          svc,
		Ontology:         "mro",
		AllowAnyOntology: true,
		Auth: staticTestAuth{p: auth.Principal{
			ID: "alice", OrgID: "default", Groups: []string{"admins"}, Roles: []string{"admin"},
		}},
	}
	router := h.Routes()

	singleBody, _ := json.Marshal(GenerateReportDossiersRequest{
		ObjectPK:      "B-1001",
		Justification: "Compliance inspection dossier export",
	})
	req := httptest.NewRequest(http.MethodPost, "/api/v1/ontologies/mro/reports/"+rpt.ID+"/generate-dossiers", bytes.NewReader(singleBody))
	req.Header.Set("Content-Type", "application/json")
	rr := httptest.NewRecorder()
	router.ServeHTTP(rr, req)
	if rr.Code != http.StatusOK {
		t.Fatalf("single dossier HTTP status=%d body=%s", rr.Code, rr.Body.String())
	}
	if !bytes.HasPrefix(rr.Body.Bytes(), []byte("%PDF-")) {
		t.Fatalf("expected valid PDF bytes starting with %%PDF-, got len=%d", rr.Body.Len())
	}
	if rr.Header().Get(HeaderDossierJobID) == "" || rr.Header().Get(HeaderExportWatermark) == "" {
		t.Fatalf("expected dossier job & watermark headers, got %v", rr.Header())
	}

	// Batch ZIP with 2 aircraft.
	batchBody, _ := json.Marshal(GenerateReportDossiersRequest{
		ObjectPKs:     []string{"B-1001", "B-1002"},
		Justification: "Fleet safety dossier pack",
	})
	req2 := httptest.NewRequest(http.MethodPost, "/api/v1/ontologies/mro/reports/"+rpt.ID+"/generate-dossiers", bytes.NewReader(batchBody))
	req2.Header.Set("Content-Type", "application/json")
	rr2 := httptest.NewRecorder()
	router.ServeHTTP(rr2, req2)
	if rr2.Code != http.StatusOK || rr2.Header().Get("Content-Type") != "application/zip" {
		t.Fatalf("batch dossier ZIP status=%d ct=%q body=%s", rr2.Code, rr2.Header().Get("Content-Type"), rr2.Body.String())
	}
	zr, zerr := zip.NewReader(bytes.NewReader(rr2.Body.Bytes()), int64(rr2.Body.Len()))
	if zerr != nil {
		t.Fatalf("invalid ZIP archive: %v", zerr)
	}
	if len(zr.File) != 3 { // 2 PDFs + manifest.json
		t.Fatalf("expected 3 entries in batch ZIP (2 PDFs + manifest.json), got %d", len(zr.File))
	}

	// Verify audit.read_log recorded channel='report_dossier' for both exports.
	evts, err := readAudit.ListReads(ctx, audit.ReadAuditFilter{Operation: "GENERATE_REPORT_DOSSIER", Limit: 10})
	if err != nil {
		t.Fatalf("ListReads: %v", err)
	}
	var dossierAudits int
	for _, ev := range evts {
		if ev.Channel == ReportDossierAuditChannel && ev.Operation == "GENERATE_REPORT_DOSSIER" {
			dossierAudits++
		}
	}
	if dossierAudits != 2 {
		t.Fatalf("expected 2 audit.read_log events with channel=report_dossier, got %d (%+v)", dossierAudits, evts)
	}

	// Verify dossier jobs ledger recorded both runs.
	jobs, err := svc.ListLiveReportDossierJobs(ctx, highClearanceCaller, rpt.ID, 10)
	if err != nil || len(jobs) != 2 {
		t.Fatalf("expected 2 dossier jobs in ledger, got len=%d err=%v", len(jobs), err)
	}
}
