package query

import (
	"bytes"
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/acme/ontology/internal/audit"
	"github.com/acme/ontology/internal/auth"
	"github.com/acme/ontology/internal/authz"
	"github.com/acme/ontology/internal/objstore"
	"github.com/acme/ontology/internal/spec"
)

type failingReadAuditStore struct{ err error }

func (f failingReadAuditStore) RecordRead(context.Context, audit.ReadAuditEvent) (*audit.ReadAuditEvent, error) {
	return nil, f.err
}

func (f failingReadAuditStore) ListReads(context.Context, audit.ReadAuditFilter) ([]audit.ReadAuditEvent, error) {
	return nil, f.err
}

func TestReadAuditCapturesChannelSensitivityAndSearchSamples(t *testing.T) {
	ont := loadOntology(t)
	// Ensure WorkOrder has a CONFIDENTIAL property for sensitivity detection.
	if wo := ont.ObjectTypes["WorkOrder"]; wo != nil {
		for _, p := range wo.Properties {
			if p.APIName == "title" {
				p.Sensitivity = spec.SensConfidential
			}
		}
	}
	store := &fakeStore{
		objs: []*objstore.Object{
			{
				Ref:      objstore.ObjectRef{Type: "WorkOrder", PK: "WO-101"},
				Version:  1,
				Markings: []string{"COMPARTMENT:AVIONICS"},
				Props:    map[string]any{"workOrderId": "WO-101", "title": "Engine overhaul", "status": "OPEN"},
			},
			{
				Ref:     objstore.ObjectRef{Type: "WorkOrder", PK: "WO-102"},
				Version: 1,
				Props:   map[string]any{"workOrderId": "WO-102", "title": "Routine check", "status": "OPEN"},
			},
		},
	}
	readAudit := audit.NewMemoryReadAuditStore()
	h := &Handler{
		Service: &Service{
			Ontologies: fakeOnt{ont},
			Store:      store,
			Authz:      authz.AllowAll{},
			ReadAudit:  readAudit,
		},
		Ontology: ont.APIName,
		Auth:     auth.HeaderAuthenticator{},
	}
	routes := h.Routes()

	// 1. Single GET via graphql channel records objectPk, channel, markings, and sensitivity.
	req := httptest.NewRequest(http.MethodGet, "/api/v1/ontologies/"+ont.APIName+"/objects/WorkOrder/WO-101", nil)
	req.Header.Set("X-Actor", "alice")
	req.Header.Set("X-Actor-Clearance", "RESTRICTED")
	req.Header.Set("X-Actor-Markings", "COMPARTMENT:AVIONICS")
	req.Header.Set(audit.HeaderChannel, "graphql")
	rec := httptest.NewRecorder()
	routes.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("GET status=%d body=%s", rec.Code, rec.Body.String())
	}

	// 2. Search via mcp channel captures queryHash, returnedCount, and samplePks.
	sreq := httptest.NewRequest(http.MethodPost, "/api/v1/ontologies/"+ont.APIName+"/objects/WorkOrder/search", bytes.NewBufferString(`{"pageSize":10}`))
	sreq.Header.Set("Content-Type", "application/json")
	sreq.Header.Set("X-Actor", "alice")
	sreq.Header.Set("X-Actor-Clearance", "RESTRICTED")
	sreq.Header.Set("X-Actor-Markings", "COMPARTMENT:AVIONICS")
	sreq.Header.Set(audit.HeaderChannel, "mcp")
	srec := httptest.NewRecorder()
	routes.ServeHTTP(srec, sreq)
	if srec.Code != http.StatusOK {
		t.Fatalf("SEARCH status=%d body=%s", srec.Code, srec.Body.String())
	}

	events, err := readAudit.ListReads(context.Background(), audit.ReadAuditFilter{OrgID: "default", Limit: 10})
	if err != nil {
		t.Fatalf("ListReads: %v", err)
	}
	if len(events) != 2 {
		t.Fatalf("expected 2 read audit events, got %d", len(events))
	}
	if !audit.VerifyReadLogChain(events) {
		t.Fatalf("expected valid SHA-256 read audit chain")
	}
	// Newest first: events[0] is SEARCH, events[1] is GET.
	if events[0].Operation != "SEARCH" || events[0].Channel != "mcp" || events[0].ReturnedCount != 2 || len(events[0].SamplePKs) != 2 || events[0].QueryHash == "" {
		t.Fatalf("unexpected SEARCH audit event: %+v", events[0])
	}
	if events[1].Operation != "GET" || events[1].Channel != "graphql" || events[1].ObjectPK != "WO-101" || events[1].Sensitivity != "CONFIDENTIAL" {
		t.Fatalf("unexpected GET audit event: %+v", events[1])
	}
}

func TestReadAuditFailClosedOnSensitiveReadsAndAllSyncMode(t *testing.T) {
	ont := loadOntology(t)
	store := &fakeStore{
		objs: []*objstore.Object{
			{
				Ref:      objstore.ObjectRef{Type: "WorkOrder", PK: "WO-SEC"},
				Version:  1,
				Markings: []string{"COMPARTMENT:SECRET"},
				Props:    map[string]any{"workOrderId": "WO-SEC", "title": "Classified", "status": "OPEN"},
			},
			{
				Ref:     objstore.ObjectRef{Type: "Aircraft", PK: "AC-PUB"},
				Version: 1,
				Props:   map[string]any{"tailNumber": "AC-PUB"},
			},
		},
	}
	// Ensure Aircraft has no CONFIDENTIAL/RESTRICTED properties so it is non-sensitive in sensitive mode.
	if ac := ont.ObjectTypes["Aircraft"]; ac != nil {
		for _, p := range ac.Properties {
			p.Sensitivity = spec.SensPublic
		}
		ac.Markings = nil
	}
	h := &Handler{
		Service: &Service{
			Ontologies: fakeOnt{ont},
			Store:      store,
			Authz:      authz.AllowAll{},
			ReadAudit:  failingReadAuditStore{err: errors.New("db write down")},
		},
		Ontology: ont.APIName,
		Auth:     auth.HeaderAuthenticator{},
	}
	routes := h.Routes()

	// 1. Sensitive marked object MUST fail closed (503) when audit ledger fails.
	req := httptest.NewRequest(http.MethodGet, "/api/v1/ontologies/"+ont.APIName+"/objects/WorkOrder/WO-SEC", nil)
	req.Header.Set("X-Actor", "alice")
	req.Header.Set("X-Actor-Clearance", "RESTRICTED")
	req.Header.Set("X-Actor-Markings", "COMPARTMENT:SECRET")
	rec := httptest.NewRecorder()
	routes.ServeHTTP(rec, req)
	if rec.Code != http.StatusServiceUnavailable {
		t.Fatalf("expected 503 READ_AUDIT_UNAVAILABLE for sensitive object, got %d body=%s", rec.Code, rec.Body.String())
	}

	// 2. Non-sensitive PUBLIC object still succeeds in default "sensitive" mode.
	t.Setenv(audit.EnvReadAuditMode, audit.ModeSensitive)
	pubReq := httptest.NewRequest(http.MethodGet, "/api/v1/ontologies/"+ont.APIName+"/objects/Aircraft/AC-PUB", nil)
	pubReq.Header.Set("X-Actor", "alice")
	pubRec := httptest.NewRecorder()
	routes.ServeHTTP(pubRec, pubReq)
	if pubRec.Code != http.StatusOK {
		t.Fatalf("expected 200 for PUBLIC object in sensitive mode, got %d body=%s", pubRec.Code, pubRec.Body.String())
	}

	// 3. In "all_sync" mode, even PUBLIC reads MUST fail closed (503) if audit ledger fails!
	t.Setenv(audit.EnvReadAuditMode, audit.ModeAllSync)
	pubRec2 := httptest.NewRecorder()
	routes.ServeHTTP(pubRec2, pubReq)
	if pubRec2.Code != http.StatusServiceUnavailable {
		t.Fatalf("expected 503 in all_sync mode, got %d body=%s", pubRec2.Code, pubRec2.Body.String())
	}
}
