//go:build integration

package query

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
	"testing/fstest"
	"time"

	"github.com/acme/ontology/internal/action"
	"github.com/acme/ontology/internal/audit"
	"github.com/acme/ontology/internal/auth"
	"github.com/acme/ontology/internal/authz"
	"github.com/acme/ontology/internal/objstore"
	"github.com/acme/ontology/internal/spec"
	"github.com/acme/ontology/internal/tenant"
)

func TestIntegrationPurposeReadAuditStampingAndCommentCascadeErasure(t *testing.T) {
	pool := openQueryTestPGPool(t)

	orgID := "org_pbac_cmt_" + time.Now().Format("150405")
	ctx := tenant.WithStrictRLS(tenant.WithOrg(context.Background(), orgID), true)
	if err := tenant.CheckStrictRLS(ctx, pool); err != nil {
		t.Fatalf("strict RLS check failed: %v", err)
	}

	files, ld := spec.LoadFS(fstest.MapFS{
		"ontology.yaml": {Data: []byte("ontology:\n  apiName: health_it\n")},
		"patient.yaml": {Data: []byte(`
objectType:
  apiName: PatientCase
  primaryKey: id
  titleProperty: name
  requirePurpose: true
  allowedPurposes: [CLINICAL_CARE, SAFETY_AUDIT]
  properties:
    id: { type: string, required: true }
    name: { type: string, required: true }
    notes:
      type: string
      requirePurpose: true
      allowedPurposes: [CLINICAL_CARE]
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

	// Provision physical table for PatientCase and clean up after test.
	ddl, err := objstore.GenerateDDL(ont)
	if err != nil {
		t.Fatalf("GenerateDDL: %v", err)
	}
	for _, stmt := range ddl {
		if _, err := pool.Exec(context.Background(), stmt); err != nil {
			t.Fatalf("exec DDL %s: %v", stmt, err)
		}
	}
	tbl := ont.ObjectTypes["PatientCase"].TableName
	t.Cleanup(func() {
		_, _ = pool.Exec(context.Background(), `DELETE FROM oms.object_comment WHERE org_id = $1`, orgID)
		_, _ = pool.Exec(context.Background(), `DELETE FROM `+tbl+` WHERE _org_id = $1`, orgID)
		_, _ = pool.Exec(context.Background(), `DELETE FROM obj_history.object_snapshot WHERE org_id = $1`, orgID)
		_, _ = pool.Exec(context.Background(), `DELETE FROM edits.erased_object WHERE org_id = $1`, orgID)
	})

	store := objstore.New(pool)
	if _, err := pool.Exec(context.Background(),
		`INSERT INTO `+tbl+` ("_org_id", "_pk", "_rid", "_version", "id", "name", "notes") VALUES ($1, $2, $3, 1, $2, $4, $5)`,
		orgID, "PAT-900", "ri.obj.PatientCase.PAT-900", "Jane Roe", "Private clinical note",
	); err != nil {
		t.Fatalf("seed PatientCase: %v", err)
	}

	readAudit := audit.NewPGReadAuditStore(pool)
	cmtStore := NewPGCommentStore(pool)
	if _, err := cmtStore.CreateComment(ctx, ObjectComment{
		OrgID:      orgID,
		Ontology:   "health_it",
		ObjectType: "PatientCase",
		ObjectPK:   "PAT-900",
		AuthorID:   "alice",
		Body:       "Sensitive comment that MUST be physically deleted on object erasure",
	}); err != nil {
		t.Fatalf("seed object comment: %v", err)
	}

	svc := &Service{
		Ontologies: fakeOnt{ont},
		Store:      store,
		Authz:      authz.AllowAll{},
		Clearances: authz.Clearances{"sys_admin": spec.SensRestricted},
		ReadAudit:  readAudit,
		Comments:   cmtStore,
	}
	h := &Handler{
		Service:          svc,
		Ontology:         "health_it",
		AllowAnyOntology: true,
		Auth:             auth.HeaderAuthenticator{},
	}
	router := h.Routes()

	// 1. HTTP GET with X-Onto-Purpose: SAFETY_AUDIT + X-Emergency-Session-Id writes both columns to PostgreSQL audit.read_log.
	req := httptest.NewRequest(http.MethodGet, "/api/v1/ontologies/health_it/objects/PatientCase/PAT-900", nil)
	req.Header.Set("X-Org-Id", orgID)
	req.Header.Set("X-Actor", "alice")
	req.Header.Set("X-Actor-Groups", "sys_admin")
	req.Header.Set("X-Onto-Purpose", "SAFETY_AUDIT")
	req.Header.Set("X-Emergency-Session-Id", "emg_pg19_99")
	rec := httptest.NewRecorder()
	router.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("GET PatientCase with SAFETY_AUDIT status=%d body=%s", rec.Code, rec.Body.String())
	}
	var view struct {
		Properties map[string]any `json:"properties"`
		Redacted   []string       `json:"__redacted"`
	}
	_ = json.Unmarshal(rec.Body.Bytes(), &view)
	if view.Properties["notes"] != nil {
		t.Fatalf("expected notes masked under SAFETY_AUDIT, got %v", view.Properties["notes"])
	}
	rows, err := readAudit.ListReads(ctx, audit.ReadAuditFilter{OrgID: orgID, EmergencySessionID: "emg_pg19_99"})
	if err != nil || len(rows) == 0 || rows[0].PurposeID != "SAFETY_AUDIT" || rows[0].EmergencySessionID != "emg_pg19_99" {
		t.Fatalf("expected PostgreSQL audit.read_log stamped with SAFETY_AUDIT + emg_pg19_99, got %+v err=%v", rows, err)
	}

	// 2. Physical object erasure cascades physical DELETE on oms.object_comment and records commentsDeleted in iam.erasure_receipt.
	eraser := &action.PGObjectEraser{
		Pool:       pool,
		Ontologies: fakeOnt{ont},
		Store:      store,
	}
	receipt, err := eraser.EraseObject(ctx, action.Actor{
		ID:                 "alice",
		OrgID:              orgID,
		Groups:             []string{"sys_admin"},
		Roles:              []string{"platform_admin"},
		AuthorizedPurposes: []string{"CLINICAL_CARE"},
	}, "health_it", "PatientCase", "PAT-900", "GDPR Art.17 erasure request", true)
	if err != nil {
		t.Fatalf("EraseObject: %v", err)
	}
	var gotDeleted int64
	switch v := receipt.Summary["commentsDeleted"].(type) {
	case int64:
		gotDeleted = v
	case int:
		gotDeleted = int64(v)
	case float64:
		gotDeleted = int64(v)
	}
	if gotDeleted != 1 {
		t.Fatalf("expected commentsDeleted=1 in erasure receipt summary, got %+v", receipt.Summary)
	}
	var remaining int
	if err := pool.QueryRow(context.Background(),
		`SELECT COUNT(*) FROM oms.object_comment WHERE org_id = $1 AND ontology = 'health_it' AND object_type = 'PatientCase' AND object_pk = 'PAT-900'`,
		orgID).Scan(&remaining); err != nil {
		t.Fatalf("count remaining comments: %v", err)
	}
	if remaining != 0 {
		t.Fatalf("expected 0 remaining rows in oms.object_comment after physical erasure, got %d", remaining)
	}
}
