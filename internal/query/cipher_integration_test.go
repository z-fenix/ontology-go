//go:build integration

package query

import (
	"context"
	"crypto/rand"
	"encoding/json"
	"errors"
	"net/http"
	"os"
	"strings"
	"testing"
	"testing/fstest"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/acme/ontology/internal/action"
	"github.com/acme/ontology/internal/audit"
	"github.com/acme/ontology/internal/authz"
	ontocrypto "github.com/acme/ontology/internal/crypto"
	"github.com/acme/ontology/internal/iam"
	"github.com/acme/ontology/internal/objstore"
	"github.com/acme/ontology/internal/platform/apperr"
	"github.com/acme/ontology/internal/secrets"
	"github.com/acme/ontology/internal/spec"
	"github.com/acme/ontology/internal/tenant"
)

type failingCipherAuditStore struct {
	err error
}

func (f failingCipherAuditStore) RecordRead(context.Context, audit.ReadAuditEvent) (*audit.ReadAuditEvent, error) {
	return nil, f.err
}

func (f failingCipherAuditStore) ListReads(context.Context, audit.ReadAuditFilter) ([]audit.ReadAuditEvent, error) {
	return nil, f.err
}

func buildCipherTestOntology(t *testing.T, ontName string) *spec.CompiledOntology {
	t.Helper()
	fsys := fstest.MapFS{
		"ontology.yaml": &fstest.MapFile{Data: []byte(`
ontology:
  apiName: ` + ontName + `
  displayName: Cipher Test Ontology
  connectors:
    crm_db:
      type: postgres
  cipherChannels:
    - apiName: customerPiiCh
      displayName: Customer PII Channel
      defaultMaskPattern: last4
      requireJustification: true
`)},
		"objects/customer.yaml": &fstest.MapFile{Data: []byte(`
objectType:
  apiName: Customer
  displayName: Customer
  primaryKey: id
  titleProperty: name
  datasource:
    connector: crm_db
    table: raw_customers
    primaryKeyColumn: id
  properties:
    id:
      type: string
      required: true
    name:
      type: string
      required: true
    phone:
      type: string
      sensitivity: CONFIDENTIAL
      cipher:
        channel: customerPiiCh
        maskPattern: last4
`)},
		"actions/create_customer.yaml": &fstest.MapFile{Data: []byte(`
actionType:
  apiName: createCustomer
  displayName: Create Customer
  parameters:
    id:
      type: string
      required: true
    name:
      type: string
      required: true
    phone:
      type: string
      required: false
  rules:
    - createObject:
        objectType: Customer
        set:
          id: "{{id}}"
          name: "{{name}}"
          phone: "{{phone}}"
`)},
	}
	files, loadDiags := spec.LoadFS(fsys, "cipher_test")
	if loadDiags.HasErrors(false) {
		t.Fatalf("load cipher ontology: %v", loadDiags)
	}
	ont, diags := spec.Compile(files)
	if diags.HasErrors(false) {
		t.Fatalf("compile cipher ontology: %v", diags)
	}
	ont.Version = 1
	return ont
}

func TestCipherColumnEncryptionAndAuditIntegration(t *testing.T) {
	dsn := os.Getenv("ONTO_TEST_DSN")
	if dsn == "" {
		t.Skip("ONTO_TEST_DSN not set")
	}
	ctx := context.Background()
	pool, err := pgxpool.New(ctx, dsn)
	if err != nil {
		t.Fatalf("pgxpool.New: %v", err)
	}
	defer pool.Close()

	ontName := "cipher_int"
	ont := buildCipherTestOntology(t, ontName)
	tableIdent := ont.ObjectTypes["Customer"].TableName

	// Provision obj.cipher_int__customer table (including PG 19 strict RLS policy) using generated DDL.
	stmts, err := objstore.GenerateDDL(ont)
	if err != nil {
		t.Fatalf("GenerateDDL: %v", err)
	}
	for _, stmt := range stmts {
		if _, err := pool.Exec(ctx, stmt); err != nil {
			t.Fatalf("exec DDL %q: %v", stmt, err)
		}
	}
	t.Cleanup(func() {
		_, _ = pool.Exec(context.Background(), `DROP TABLE IF EXISTS `+tableIdent+` CASCADE`)
		_, _ = pool.Exec(context.Background(), `DELETE FROM iam.cipher_license WHERE ontology = $1`, ontName)
		_, _ = pool.Exec(context.Background(), `DELETE FROM audit.read_log WHERE ontology = $1`, ontName)
		_, _ = pool.Exec(context.Background(), `DELETE FROM edits.object_edit WHERE ontology = $1`, ontName)
		_, _ = pool.Exec(context.Background(), `DELETE FROM edits.action_run WHERE ontology = $1`, ontName)
		_, _ = pool.Exec(context.Background(), `DELETE FROM obj_history.object_snapshot WHERE ontology = $1`, ontName)
	})

	key := make([]byte, 32)
	if _, err := rand.Read(key); err != nil {
		t.Fatalf("rand key: %v", err)
	}
	stdSecretStore, err := secrets.NewStore(pool, key)
	if err != nil {
		t.Fatalf("NewStore standard: %v", err)
	}
	gmSecretStore, err := secrets.NewStore(pool, key)
	if err != nil {
		t.Fatalf("NewStore gm: %v", err)
	}
	gmSecretStore.Profile = ontocrypto.ProfileGM

	objStore := objstore.New(pool)
	objStore.CipherSealer = stdSecretStore.SealCipherEnvelopeOnly
	committer := action.NewPGCommitter(pool, objStore)
	prov := &mutableOntProvider{ont: ont}
	readAudit := audit.NewPGReadAuditStore(pool)
	licStore := iam.NewPGCipherLicenseStore(pool)

	eng := &action.Engine{
		Ontologies:     prov,
		Objects:        objStore,
		Authz:          authz.AllowAll{},
		Clearances:     authz.Clearances{"sec_group": spec.SensRestricted},
		CipherStore:    stdSecretStore,
		CipherLicenses: &action.PGCipherLicenseChecker{Pool: pool},
		Committer:      committer,
	}
	svc := &Service{
		Ontologies:     prov,
		Store:          objStore,
		Authz:          authz.AllowAll{},
		Clearances:     authz.Clearances{"sec_group": spec.SensRestricted},
		CipherStore:    stdSecretStore,
		CipherLicenses: &PGCipherLicenseResolver{Pool: pool},
		ReadAudit:      readAudit,
	}

	orgACtx := tenant.WithStrictRLS(tenant.WithOrg(ctx, "org_cipher_a"), true)
	orgBCtx := tenant.WithStrictRLS(tenant.WithOrg(ctx, "org_cipher_b"), true)

	writerNoLic := action.Actor{ID: "bob", Kind: action.ActorUser, OrgID: "org_cipher_a", Groups: []string{"sec_group"}}
	writerLic := action.Actor{ID: "alice", Kind: action.ActorUser, OrgID: "org_cipher_a", Groups: []string{"sec_group"}}
	callerAlice := Caller{ID: "alice", OrgID: "org_cipher_a", Groups: []string{"sec_group"}, Roles: []string{"analyst"}}
	callerBob := Caller{ID: "bob", OrgID: "org_cipher_a", Groups: []string{"sec_group"}, Roles: []string{"analyst"}}
	callerOrgB := Caller{ID: "alice", OrgID: "org_cipher_b", Groups: []string{"sec_group"}, Roles: []string{"analyst"}}

	// 1. Without ENCRYPT license, Action write to Cipher field fails closed with 403 CIPHER_ENCRYPT_DENIED.
	_, err = eng.Apply(orgACtx, action.ApplyRequest{
		ActionType: "createCustomer",
		Actor:      writerNoLic,
		Parameters: map[string]any{"id": "CUST-0", "name": "Unlicensed", "phone": "13800138000"},
	})
	var ae *apperr.Error
	if !errors.As(err, &ae) || ae.HTTPStatus != http.StatusForbidden || ae.Code != "CIPHER_ENCRYPT_DENIED" {
		t.Fatalf("expected 403 CIPHER_ENCRYPT_DENIED, got %v", err)
	}

	// 2. Grant ENCRYPT+DECRYPT license to alice in org_cipher_a.
	_, err = licStore.UpsertCipherLicense(orgACtx, iam.CipherLicense{
		OrgID:         "org_cipher_a",
		Ontology:      ontName,
		Channel:       "customerPiiCh",
		PrincipalKind: "USER",
		PrincipalID:   "alice",
		Permissions:   []string{secrets.CipherPermEncrypt, secrets.CipherPermDecrypt},
		GrantedBy:     "admin",
		Description:   "integration test grant",
	})
	if err != nil {
		t.Fatalf("grant alice cipher license: %v", err)
	}

	// 3. With ENCRYPT license, Action succeeds under AES-256-GCM (standard) and persists ONLY ciphertext.
	res, err := eng.Apply(orgACtx, action.ApplyRequest{
		ActionType: "createCustomer",
		Actor:      writerLic,
		Parameters: map[string]any{"id": "CUST-1", "name": "Alice Standard", "phone": "13800135678"},
	})
	if err != nil {
		t.Fatalf("createCustomer standard: %v", err)
	}

	// Verify raw DB column stores CIPHER::v1 envelope and zero plaintext anywhere in obj.* or edits.action_run.
	var rawPhone string
	var rawRunParams []byte
	if err := tenant.WithReadTx(orgACtx, pool, func(tx pgx.Tx) error {
		if err := tx.QueryRow(orgACtx, `SELECT phone FROM `+tableIdent+` WHERE _org_id = 'org_cipher_a' AND _pk = 'CUST-1'`).Scan(&rawPhone); err != nil {
			return err
		}
		return tx.QueryRow(orgACtx, `SELECT parameters FROM edits.action_run WHERE action_rid = $1`, res.ActionRID).Scan(&rawRunParams)
	}); err != nil {
		t.Fatalf("query raw phone / action_run: %v", err)
	}
	if !strings.HasPrefix(rawPhone, "CIPHER::v1::customerPiiCh::") || strings.Contains(rawPhone, "13800135678") {
		t.Fatalf("expected sealed CIPHER envelope without plaintext, got %q", rawPhone)
	}
	if strings.Contains(string(rawRunParams), "13800135678") {
		t.Fatalf("edits.action_run.parameters leaked plaintext: %s", string(rawRunParams))
	}
	var runParamsMap map[string]any
	_ = json.Unmarshal(rawRunParams, &runParamsMap)
	if runParamsMap["phone"] != "****5678" {
		t.Fatalf("expected masked action_run.parameters.phone=****5678, got %v", runParamsMap["phone"])
	}

	// 4. Repeat under GM SM4-GCM profile (dual-mode compliance).
	engGM := &action.Engine{
		Ontologies:     prov,
		Objects:        objStore,
		Authz:          authz.AllowAll{},
		Clearances:     authz.Clearances{"sec_group": spec.SensRestricted},
		CipherStore:    gmSecretStore,
		CipherLicenses: &action.PGCipherLicenseChecker{Pool: pool},
		Committer:      committer,
	}
	if _, err := engGM.Apply(orgACtx, action.ApplyRequest{
		ActionType: "createCustomer",
		Actor:      writerLic,
		Parameters: map[string]any{"id": "CUST-GM", "name": "Alice GM", "phone": "13900139999"},
	}); err != nil {
		t.Fatalf("createCustomer gm: %v", err)
	}
	svcGM := &Service{
		Ontologies:     prov,
		Store:          objStore,
		Authz:          authz.AllowAll{},
		Clearances:     authz.Clearances{"sec_group": spec.SensRestricted},
		CipherStore:    gmSecretStore,
		CipherLicenses: &PGCipherLicenseResolver{Pool: pool},
		ReadAudit:      readAudit,
	}
	gmDec, err := svcGM.DecryptCipherProperty(orgACtx, callerAlice, nil, "Customer", "CUST-GM", "phone", "SM4 audit test", "127.0.0.1")
	if err != nil {
		t.Fatalf("DecryptCipherProperty GM: %v", err)
	}
	if gmDec.Value != "13900139999" || gmDec.MaskedValue != "****9999" {
		t.Fatalf("unexpected GM decrypted payload: %+v", gmDec)
	}

	// 5. Datasource sync auto-seals incoming plaintext rows via objstore.UpsertFromSourceWith.
	tx, err := pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin sync tx: %v", err)
	}
	if err := tenant.ApplyTx(orgACtx, tx); err != nil {
		tx.Rollback(ctx)
		t.Fatalf("ApplyTx: %v", err)
	}
	_, err = objStore.UpsertFromSourceWith(orgACtx, tx, ont, "Customer", []objstore.SourceRow{
		{PK: "CUST-SYNC", Props: map[string]any{"id": "CUST-SYNC", "name": "Synced Row", "phone": "13700134321"}, TS: time.Now().UTC()},
		{PK: "CUST-NULL", Props: map[string]any{"id": "CUST-NULL", "name": "No Phone", "phone": nil}, TS: time.Now().UTC()},
	}, objstore.SyncOptions{EmitOutbox: true})
	if err != nil {
		tx.Rollback(ctx)
		t.Fatalf("UpsertFromSourceWith: %v", err)
	}
	if err := tx.Commit(ctx); err != nil {
		t.Fatalf("commit sync tx: %v", err)
	}
	var syncedRaw string
	if err := tenant.WithReadTx(orgACtx, pool, func(tx pgx.Tx) error {
		return tx.QueryRow(orgACtx, `SELECT phone FROM `+tableIdent+` WHERE _org_id = 'org_cipher_a' AND _pk = 'CUST-SYNC'`).Scan(&syncedRaw)
	}); err != nil {
		t.Fatalf("query synced raw phone: %v", err)
	}
	if !strings.HasPrefix(syncedRaw, "CIPHER::v1::customerPiiCh::") || strings.Contains(syncedRaw, "13700134321") {
		t.Fatalf("datasource sync leaked plaintext: %q", syncedRaw)
	}

	// 6. Query guards: eq / contains / orderBy / aggregate fail with 400 CIPHER_FIELD_NOT_QUERYABLE; isNull succeeds!
	for name, req := range map[string]SearchRequest{
		"eq":       {Where: &objstore.Where{Eq: &objstore.Cmp{Field: "phone", Value: "13800135678"}}},
		"contains": {Where: &objstore.Where{Contains: &objstore.Cmp{Field: "phone", Value: "5678"}}},
		"orderBy":  {OrderBy: []objstore.OrderBy{{Field: "phone", Direction: "asc"}}},
	} {
		_, err := svc.Search(orgACtx, callerAlice, "Customer", req)
		if !errors.As(err, &ae) || ae.HTTPStatus != http.StatusBadRequest || ae.Code != "CIPHER_FIELD_NOT_QUERYABLE" {
			t.Fatalf("search %s: expected 400 CIPHER_FIELD_NOT_QUERYABLE, got %v", name, err)
		}
	}
	_, err = svc.Aggregate(orgACtx, callerAlice, "Customer", AggregateRequest{GroupBy: []string{"phone"}})
	if !errors.As(err, &ae) || ae.HTTPStatus != http.StatusBadRequest || ae.Code != "CIPHER_FIELD_NOT_QUERYABLE" {
		t.Fatalf("aggregate groupBy phone: expected 400 CIPHER_FIELD_NOT_QUERYABLE, got %v", err)
	}
	nullPage, err := svc.Search(orgACtx, callerAlice, "Customer", SearchRequest{
		Where: &objstore.Where{IsNull: &objstore.FieldRef{Field: "phone"}},
	})
	if err != nil {
		t.Fatalf("isNull on cipher property should succeed: %v", err)
	}
	if len(nullPage.Data) != 1 || nullPage.Data[0].PK != "CUST-NULL" {
		t.Fatalf("expected CUST-NULL from isNull, got %+v", nullPage.Data)
	}

	// 7. Masked read projection on Get & Search returns irreversible mask + __cipherFields metadata.
	gotAlice, _, err := svc.Get(orgACtx, callerAlice, nil, "Customer", "CUST-1")
	if err != nil {
		t.Fatalf("Get CUST-1 as alice: %v", err)
	}
	if gotAlice.Properties["phone"] != "****5678" {
		t.Fatalf("expected masked phone ****5678, got %v", gotAlice.Properties["phone"])
	}
	metaAlice, ok := gotAlice.CipherFields["phone"]
	if !ok || metaAlice.Channel != "customerPiiCh" || !metaAlice.Masked || !metaAlice.CanDecrypt {
		t.Fatalf("unexpected alice __cipherFields: %+v", gotAlice.CipherFields)
	}

	gotBob, _, err := svc.Get(orgACtx, callerBob, nil, "Customer", "CUST-1")
	if err != nil {
		t.Fatalf("Get CUST-1 as bob: %v", err)
	}
	if gotBob.Properties["phone"] != "****5678" || gotBob.CipherFields["phone"].CanDecrypt {
		t.Fatalf("expected bob masked with canDecrypt=false, got prop=%v meta=%+v", gotBob.Properties["phone"], gotBob.CipherFields["phone"])
	}

	// 8. Single-field decrypt: unlicensed -> 403, empty justification -> 428, failing audit -> 503, valid -> 200 + audit.read_log.
	_, err = svc.DecryptCipherProperty(orgACtx, callerBob, nil, "Customer", "CUST-1", "phone", "support ticket", "10.0.0.1")
	if !errors.As(err, &ae) || ae.HTTPStatus != http.StatusForbidden || ae.Code != "CIPHER_DECRYPT_DENIED" {
		t.Fatalf("bob decrypt: expected 403 CIPHER_DECRYPT_DENIED, got %v", err)
	}
	_, err = svc.DecryptCipherProperty(orgACtx, callerAlice, nil, "Customer", "CUST-1", "phone", "   ", "10.0.0.1")
	if !errors.As(err, &ae) || ae.HTTPStatus != http.StatusPreconditionRequired || ae.Code != "CIPHER_DECRYPT_JUSTIFICATION_REQUIRED" {
		t.Fatalf("empty justification: expected 428 CIPHER_DECRYPT_JUSTIFICATION_REQUIRED, got %v", err)
	}

	svcFailAudit := &Service{
		Ontologies:     prov,
		Store:          objStore,
		Authz:          authz.AllowAll{},
		Clearances:     authz.Clearances{"sec_group": spec.SensRestricted},
		CipherStore:    stdSecretStore,
		CipherLicenses: &PGCipherLicenseResolver{Pool: pool},
		ReadAudit:      failingCipherAuditStore{err: errors.New("audit db down")},
	}
	decFail, err := svcFailAudit.DecryptCipherProperty(orgACtx, callerAlice, nil, "Customer", "CUST-1", "phone", "ticket-1", "10.0.0.1")
	if !errors.As(err, &ae) || ae.HTTPStatus != http.StatusServiceUnavailable || ae.Code != "AUDIT_WRITE_FAILED" || decFail != nil {
		t.Fatalf("failing audit must fail closed with 503 AUDIT_WRITE_FAILED and nil payload, got res=%+v err=%v", decFail, err)
	}

	decOK, err := svc.DecryptCipherProperty(orgACtx, callerAlice, nil, "Customer", "CUST-1", "phone", "ticket-9001", "10.0.0.1")
	if err != nil {
		t.Fatalf("alice decrypt CUST-1: %v", err)
	}
	if decOK.Value != "13800135678" || decOK.MaskedValue != "****5678" || decOK.AuditEventID == "" {
		t.Fatalf("unexpected decrypt result: %+v", decOK)
	}

	// Verify tamper-evident audit.read_log row recorded with channel = 'cipher_decrypt'.
	var auditChannel, auditOp, auditOutcome string
	if err := tenant.WithReadTx(orgACtx, pool, func(tx pgx.Tx) error {
		return tx.QueryRow(orgACtx, `SELECT channel, operation, outcome FROM audit.read_log WHERE id = $1`, decOK.AuditEventID).
			Scan(&auditChannel, &auditOp, &auditOutcome)
	}); err != nil {
		t.Fatalf("verify audit.read_log row: %v", err)
	}
	if auditChannel != "cipher_decrypt" || auditOp != "CIPHER_DECRYPT" || auditOutcome != "ALLOWED" {
		t.Fatalf("unexpected audit row: channel=%q op=%q outcome=%q", auditChannel, auditOp, auditOutcome)
	}

	// 9. Cross-tenant strict RLS isolation: org_cipher_b cannot see org_cipher_a's license or object.
	orgBLics, err := licStore.ListCipherLicenses(orgBCtx, "org_cipher_b", ontName, "")
	if err != nil {
		t.Fatalf("list orgB licenses: %v", err)
	}
	if len(orgBLics) != 0 {
		t.Fatalf("cross-tenant leak in iam.cipher_license: %+v", orgBLics)
	}
	_, err = svc.DecryptCipherProperty(orgBCtx, callerOrgB, nil, "Customer", "CUST-1", "phone", "cross-tenant probe", "10.0.0.2")
	if !errors.As(err, &ae) || ae.HTTPStatus != http.StatusNotFound {
		t.Fatalf("expected 404 OBJECT_NOT_FOUND across tenants, got %v", err)
	}
}
