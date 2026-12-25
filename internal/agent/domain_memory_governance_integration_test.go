//go:build integration

package agent_test

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/acme/ontology/internal/action"
	"github.com/acme/ontology/internal/agent"
	"github.com/acme/ontology/internal/audit"
	"github.com/acme/ontology/internal/authz"
	"github.com/acme/ontology/internal/iam"
	"github.com/acme/ontology/internal/media"
	"github.com/acme/ontology/internal/objstore"
	"github.com/acme/ontology/internal/spec"
	"github.com/acme/ontology/internal/tenant"
)

type memGovOntSource struct{ ont *spec.CompiledOntology }

func (s memGovOntSource) Active(context.Context) (*spec.CompiledOntology, error) { return s.ont, nil }
func (s memGovOntSource) Get(context.Context, int64) (*spec.CompiledOntology, error) {
	return s.ont, nil
}

func TestDomainMemoryGovernanceAndCascadeErasureStrictRLS(t *testing.T) {
	dsn := os.Getenv("ONTO_TEST_DSN")
	if dsn == "" {
		dsn = os.Getenv("ONTO_DB_DSN")
	}
	if dsn == "" {
		t.Skip("ONTO_TEST_DSN / ONTO_DB_DSN not set")
	}
	ctx := context.Background()
	pool, err := pgxpool.New(ctx, dsn)
	if err != nil {
		t.Fatalf("connect PG: %v", err)
	}
	t.Cleanup(pool.Close)

	t.Setenv("ONTO_STRICT_RLS", "true")
	if err := tenant.CheckStrictRLS(ctx, pool); err != nil {
		t.Fatalf("strict RLS unavailable: %v", err)
	}

	const (
		orgA       = "org_mem_gov_a"
		orgB       = "org_mem_gov_b"
		ontName    = "mem_gov_demo"
		tableName  = "obj.mem_gov_item"
		objectType = "MemGovItem"
	)

	// Verify PG 19 strict RLS on agent.domain_memory.
	var rlsEnabled, rlsForced bool
	if err := pool.QueryRow(ctx, `
SELECT relrowsecurity, relforcerowsecurity
FROM pg_class c JOIN pg_namespace n ON n.oid = c.relnamespace
WHERE n.nspname = 'agent' AND c.relname = 'domain_memory'`).Scan(&rlsEnabled, &rlsForced); err != nil {
		t.Fatalf("inspect agent.domain_memory RLS: %v", err)
	}
	if !rlsEnabled || !rlsForced {
		t.Fatalf("agent.domain_memory must have ENABLE + FORCE ROW LEVEL SECURITY, got enabled=%v forced=%v", rlsEnabled, rlsForced)
	}

	cleanup := func() {
		for _, org := range []string{orgA, orgB} {
			_, _ = pool.Exec(ctx, `DELETE FROM agent.domain_memory WHERE org_id = $1`, org)
			_, _ = pool.Exec(ctx, `DELETE FROM edits.erased_object WHERE org_id = $1`, org)
			_, _ = pool.Exec(ctx, `DELETE FROM iam.erasure_receipt WHERE org_id = $1`, org)
			_, _ = pool.Exec(ctx, `DELETE FROM iam.checkpoint_event WHERE org_id = $1`, org)
			_, _ = pool.Exec(ctx, `DELETE FROM iam.audit_log WHERE org_id = $1`, org)
			_, _ = pool.Exec(ctx, `DELETE FROM iam.user_account WHERE org_id = $1`, org)
			_, _ = pool.Exec(ctx, `DELETE FROM iam.organization WHERE id = $1`, org)
		}
		_, _ = pool.Exec(ctx, `DROP TABLE IF EXISTS `+tableName)
	}
	cleanup()
	t.Cleanup(cleanup)

	ont := &spec.CompiledOntology{
		APIName: ontName,
		Version: 1,
		ObjectTypes: map[string]*spec.ObjectType{
			objectType: {
				APIName:       objectType,
				PrimaryKey:    "id",
				TitleProperty: "name",
				TableName:     tableName,
				Properties: map[string]*spec.Property{
					"id":   {APIName: "id", Column: "id", Type: spec.TypeRef{Base: spec.TString}},
					"name": {APIName: "name", Column: "name", Type: spec.TypeRef{Base: spec.TString}},
				},
			},
		},
	}

	rt := agent.NewRuntime(agent.NewPGStore(pool), memGovOntSource{ont: ont}, &agent.ProviderRouter{}, agent.RuntimeConfig{})
	rt.Embedder = &media.EmbedderRouter{DefaultMode: media.EmbeddingModeDeterministic, Dim: 1024}
	h := &agent.Handler{Runtime: rt}
	router := h.Routes()

	doJSON := func(method, path, org, actor, groups, markings, just string, body any) *httptest.ResponseRecorder {
		var rdr *bytes.Reader
		if body != nil {
			b, _ := json.Marshal(body)
			rdr = bytes.NewReader(b)
		} else {
			rdr = bytes.NewReader(nil)
		}
		req := httptest.NewRequest(method, path, rdr)
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set(tenant.OrgHeader, org)
		req.Header.Set("X-Actor", actor)
		req.Header.Set("X-Actor-Groups", groups)
		if markings != "" {
			req.Header.Set("X-Actor-Markings", markings)
		}
		if just != "" {
			req.Header.Set("X-Justification", just)
		}
		rec := httptest.NewRecorder()
		router.ServeHTTP(rec, req)
		return rec
	}

	// 1. CBAC Marking enforcement on DomainMemory list & search.
	rec := doJSON(http.MethodPost, "/api/v1/agent/domain-memory", orgA, "alice", "sys_admin", "SECRET_OPS", "", map[string]any{
		"ontology":           ontName,
		"title":              "Classified turbine overhaul SOP",
		"content":            "Use classified alloy spec XR-9 during overhaul.",
		"markings":           []string{"SECRET_OPS"},
		"verificationStatus": "VERIFIED",
		"embeddingMode":      "deterministic",
	})
	if rec.Code != http.StatusCreated {
		t.Fatalf("create classified memory: %d %s", rec.Code, rec.Body.String())
	}
	var classifiedMem agent.DomainMemory
	_ = json.Unmarshal(rec.Body.Bytes(), &classifiedMem)

	// Unmarked caller bob sees 0 results on list & search.
	if r := doJSON(http.MethodGet, "/api/v1/agent/domain-memory?ontology="+ontName, orgA, "bob", "analysts", "", "", nil); r.Code != http.StatusOK || strings.Contains(r.Body.String(), classifiedMem.ID) {
		t.Fatalf("unmarked caller must not see SECRET_OPS memory in list: %d %s", r.Code, r.Body.String())
	}
	if r := doJSON(http.MethodPost, "/api/v1/agent/domain-memory/search", orgA, "bob", "analysts", "", "", map[string]any{
		"ontology": ontName, "query": "classified alloy", "embeddingMode": "deterministic",
	}); r.Code != http.StatusOK || strings.Contains(r.Body.String(), classifiedMem.ID) {
		t.Fatalf("unmarked caller must not recall SECRET_OPS memory in search: %d %s", r.Code, r.Body.String())
	}
	// Caller holding SECRET_OPS sees it cleanly.
	if r := doJSON(http.MethodPost, "/api/v1/agent/domain-memory/search", orgA, "bob", "analysts", "SECRET_OPS", "", map[string]any{
		"ontology": ontName, "query": "classified alloy", "embeddingMode": "deterministic",
	}); r.Code != http.StatusOK || !strings.Contains(r.Body.String(), classifiedMem.ID) {
		t.Fatalf("marked caller should recall SECRET_OPS memory: %d %s", r.Code, r.Body.String())
	}

	// 2. Expired TTL memory is excluded automatically.
	past := time.Now().UTC().Add(-1 * time.Hour)
	recExp := doJSON(http.MethodPost, "/api/v1/agent/domain-memory", orgA, "alice", "sys_admin", "", "", map[string]any{
		"ontology":           ontName,
		"title":              "Stale temporary workaround",
		"content":            "Temporary bypass expired yesterday.",
		"verificationStatus": "VERIFIED",
		"expiresAt":          past,
		"embeddingMode":      "deterministic",
	})
	if recExp.Code != http.StatusCreated {
		t.Fatalf("create expired memory: %d %s", recExp.Code, recExp.Body.String())
	}
	var expMem agent.DomainMemory
	_ = json.Unmarshal(recExp.Body.Bytes(), &expMem)
	if r := doJSON(http.MethodGet, "/api/v1/agent/domain-memory?ontology="+ontName, orgA, "alice", "sys_admin", "", "", nil); strings.Contains(r.Body.String(), expMem.ID) {
		t.Fatalf("expired memory must be excluded from list: %s", r.Body.String())
	}

	// 3. PROPOSED -> VERIFIED / REJECTED review workflow.
	recProp := doJSON(http.MethodPost, "/api/v1/agent/domain-memory", orgA, "bob", "analysts", "", "", map[string]any{
		"ontology":           ontName,
		"title":              "Proposed bearing vibration threshold",
		"content":            "Bearing vibration over 4.2 mm/s warrants inspection.",
		"verificationStatus": "PROPOSED",
		"embeddingMode":      "deterministic",
	})
	if recProp.Code != http.StatusCreated {
		t.Fatalf("create proposed memory: %d %s", recProp.Code, recProp.Body.String())
	}
	var propMem agent.DomainMemory
	_ = json.Unmarshal(recProp.Body.Bytes(), &propMem)

	// Default semantic search only injects VERIFIED memories -> PROPOSED must NOT be recalled.
	if r := doJSON(http.MethodPost, "/api/v1/agent/domain-memory/search", orgA, "alice", "sys_admin", "", "", map[string]any{
		"ontology": ontName, "query": "bearing vibration", "embeddingMode": "deterministic",
	}); strings.Contains(r.Body.String(), propMem.ID) {
		t.Fatalf("PROPOSED memory must not be injected by default search: %s", r.Body.String())
	}

	// Approve via ontology-scoped alias route POST /api/v1/ontologies/{ont}/memories/{id}/verify.
	verRec := doJSON(http.MethodPost, "/api/v1/ontologies/"+ontName+"/memories/"+propMem.ID+"/verify", orgA, "alice", "sys_admin", "", "", map[string]any{
		"decision": "APPROVE",
	})
	if verRec.Code != http.StatusOK {
		t.Fatalf("verify memory approve: %d %s", verRec.Code, verRec.Body.String())
	}
	var verifiedMem agent.DomainMemory
	_ = json.Unmarshal(verRec.Body.Bytes(), &verifiedMem)
	if verifiedMem.VerificationStatus != agent.MemoryStatusVerified || verifiedMem.VerifiedBy != "alice" || verifiedMem.VerifiedAt == nil {
		t.Fatalf("expected VERIFIED memory with audit metadata, got %+v", verifiedMem)
	}
	if r := doJSON(http.MethodPost, "/api/v1/agent/domain-memory/search", orgA, "alice", "sys_admin", "", "", map[string]any{
		"ontology": ontName, "query": "bearing vibration", "embeddingMode": "deterministic",
	}); !strings.Contains(r.Body.String(), propMem.ID) {
		t.Fatalf("approved VERIFIED memory should now be recalled: %s", r.Body.String())
	}

	// 4. Single-memory HTTP 428 Physical Erasure -> iam.erasure_receipt (DOMAIN_MEMORY).
	if r := doJSON(http.MethodDelete, "/api/v1/agent/domain-memory/"+propMem.ID+"/erase", orgA, "alice", "sys_admin", "", "", nil); r.Code != http.StatusPreconditionRequired {
		t.Fatalf("expected 428 JUSTIFICATION_REQUIRED on memory erase without justification, got %d %s", r.Code, r.Body.String())
	}
	erRec := doJSON(http.MethodDelete, "/api/v1/agent/domain-memory/"+propMem.ID+"/erase", orgA, "alice", "sys_admin", "", "GDPR Article 17 domain memory erasure #901", nil)
	if erRec.Code != http.StatusOK {
		t.Fatalf("physical erase domain memory failed: %d %s", erRec.Code, erRec.Body.String())
	}
	var memReceipt audit.ErasureReceipt
	_ = json.Unmarshal(erRec.Body.Bytes(), &memReceipt)
	if memReceipt.TargetKind != "DOMAIN_MEMORY" || memReceipt.TargetID != propMem.ID || memReceipt.ReceiptSHA256 == "" {
		t.Fatalf("unexpected DOMAIN_MEMORY erasure receipt: %+v", memReceipt)
	}

	// 5. Same-transaction cascade physical erasure from PGObjectEraser.EraseObject.
	ddlStmts := []string{
		`CREATE TABLE IF NOT EXISTS ` + tableName + ` (
			"_org_id" TEXT NOT NULL DEFAULT 'default',
			"_pk" TEXT NOT NULL,
			"_version" BIGINT NOT NULL DEFAULT 1,
			"_markings" TEXT[] NOT NULL DEFAULT '{}',
			"id" TEXT,
			"name" TEXT,
			PRIMARY KEY ("_org_id", "_pk")
		)`,
		`GRANT SELECT, INSERT, UPDATE, DELETE ON ` + tableName + ` TO onto_tenant_rls`,
		`ALTER TABLE ` + tableName + ` ENABLE ROW LEVEL SECURITY`,
		`ALTER TABLE ` + tableName + ` FORCE ROW LEVEL SECURITY`,
		`DROP POLICY IF EXISTS p_tenant ON ` + tableName,
		`CREATE POLICY p_tenant ON ` + tableName + `
			USING ("_org_id" = COALESCE(NULLIF(current_setting('app.org_id', true), ''), 'default'))
			WITH CHECK ("_org_id" = COALESCE(NULLIF(current_setting('app.org_id', true), ''), 'default'))`,
	}
	for _, stmt := range ddlStmts {
		if _, err := pool.Exec(ctx, stmt); err != nil {
			t.Fatalf("prepare test object table (%s): %v", stmt, err)
		}
	}
	if _, err := pool.Exec(ctx, `INSERT INTO `+tableName+` ("_org_id", "_pk", "id", "name") VALUES ($1, 'ITEM-1', 'ITEM-1', 'Sensitive Rotor') ON CONFLICT ("_org_id", "_pk") DO NOTHING`, orgA); err != nil {
		t.Fatalf("insert test object row: %v", err)
	}

	for _, title := range []string{"Rotor memory 1", "Rotor memory 2"} {
		r := doJSON(http.MethodPost, "/api/v1/agent/domain-memory", orgA, "alice", "sys_admin", "", "", map[string]any{
			"ontology":      ontName,
			"scope":         "OBJECT",
			"objectType":    objectType,
			"objectPk":      "ITEM-1",
			"title":         title,
			"content":       "Bound memory for ITEM-1",
			"embeddingMode": "deterministic",
		})
		if r.Code != http.StatusCreated {
			t.Fatalf("create bound memory %q: %d %s", title, r.Code, r.Body.String())
		}
	}

	eraser := &action.PGObjectEraser{
		Pool:       pool,
		Ontologies: memGovOntSource{ont: ont},
		Store:      objstore.New(pool),
		Authz:      authz.AllowAll{},
	}
	objReceipt, err := eraser.EraseObject(
		tenant.WithOrg(ctx, orgA),
		action.Actor{ID: "alice", OrgID: orgA, Roles: []string{"sys_admin"}},
		ontName, objectType, "ITEM-1",
		"GDPR Article 17 object & memory cascade erasure #902",
		true,
	)
	if err != nil {
		t.Fatalf("PGObjectEraser.EraseObject failed: %v", err)
	}
	if got, _ := objReceipt.Summary["domainMemoriesDeleted"].(int64); got != 2 {
		if gotF, _ := objReceipt.Summary["domainMemoriesDeleted"].(float64); gotF != 2 {
			t.Fatalf("expected domainMemoriesDeleted=2 in OBJECT erasure receipt, got %+v", objReceipt.Summary)
		}
	}
	var remainingObjMem int
	if err := pool.QueryRow(ctx, `SELECT count(*) FROM agent.domain_memory WHERE org_id = $1 AND object_type = $2 AND object_pk = 'ITEM-1'`, orgA, objectType).Scan(&remainingObjMem); err != nil || remainingObjMem != 0 {
		t.Fatalf("expected 0 remaining agent.domain_memory rows for erased object ITEM-1, got %d (err=%v)", remainingObjMem, err)
	}

	// 6. User physical erasure cascade via iam.Service.EraseUser.
	iamStore := iam.NewPGStore(pool)
	iamSvc := &iam.Service{
		Store:      iamStore,
		Compliance: iam.NewPGComplianceStore(pool),
	}
	if err := iamStore.UpsertOrganization(ctx, &iam.Organization{ID: orgA, Name: orgA, DisplayName: "Mem Gov Org A", Status: iam.OrgStatusActive}); err != nil {
		t.Fatalf("upsert org: %v", err)
	}
	if err := iamStore.UpsertUser(ctx, &iam.User{ID: "usr-mem-admin", OrgID: orgA, Username: "alice_admin", DisplayName: "Alice Admin", Status: iam.UserStatusActive, Clearance: iam.ClearanceRestricted}); err != nil {
		t.Fatalf("upsert admin user: %v", err)
	}
	if err := iamStore.UpsertUser(ctx, &iam.User{ID: "usr-mem-bob", OrgID: orgA, Username: "bob_erased", DisplayName: "Bob Erased", Status: iam.UserStatusActive, Clearance: iam.ClearanceInternal}); err != nil {
		t.Fatalf("upsert target user: %v", err)
	}
	rBobMem := doJSON(http.MethodPost, "/api/v1/agent/domain-memory", orgA, "bob_erased", "analysts", "", "", map[string]any{
		"ontology":      ontName,
		"title":         "Bob personal insight",
		"content":       "Personal operator note created by bob_erased",
		"embeddingMode": "deterministic",
	})
	if rBobMem.Code != http.StatusCreated {
		t.Fatalf("create bob memory: %d %s", rBobMem.Code, rBobMem.Body.String())
	}
	adminIdentity := &iam.ResolvedIdentity{
		User:  &iam.User{ID: "usr-mem-admin", OrgID: orgA, Username: "alice_admin"},
		Roles: []string{"sys_admin"},
	}
	userReceipt, st, code, err := iamSvc.EraseUser(ctx, adminIdentity, "usr-mem-bob", "GDPR right-to-erasure for departed user bob_erased", "127.0.0.1", "test")
	if err != nil || st != http.StatusOK {
		t.Fatalf("iam.Service.EraseUser failed: st=%d code=%s err=%v", st, code, err)
	}
	if got, _ := userReceipt.Summary["domainMemoriesDeleted"].(int64); got < 1 {
		if gotF, _ := userReceipt.Summary["domainMemoriesDeleted"].(float64); gotF < 1 {
			t.Fatalf("expected domainMemoriesDeleted>=1 in USER erasure receipt, got %+v", userReceipt.Summary)
		}
	}
	var remainingBobMem int
	if err := pool.QueryRow(ctx, `SELECT count(*) FROM agent.domain_memory WHERE org_id = $1 AND created_by = 'bob_erased'`, orgA).Scan(&remainingBobMem); err != nil || remainingBobMem != 0 {
		t.Fatalf("expected 0 remaining agent.domain_memory rows for bob_erased, got %d (err=%v)", remainingBobMem, err)
	}
}
