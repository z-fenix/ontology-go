//go:build integration

package recovery

import (
	"context"
	"encoding/hex"
	"encoding/xml"
	"net/http"
	"net/http/httptest"
	"os"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/acme/ontology/internal/attachment"
	"github.com/acme/ontology/internal/authz"
	ontocrypto "github.com/acme/ontology/internal/crypto"
	"github.com/acme/ontology/internal/iam"
	"github.com/acme/ontology/internal/search"
	"github.com/acme/ontology/internal/secrets"
)

var iamKey, secretsKey = strings.Repeat("a1", 32), strings.Repeat("b2", 32)

// bucket answers requests for the list of its objects, two at a time.
func bucket(t *testing.T, sizes map[string]int64) *attachment.S3Client {
	t.Helper()
	type content struct {
		Key  string
		Size int64
	}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var res struct {
			XMLName               xml.Name `xml:"ListBucketResult"`
			IsTruncated           bool
			NextContinuationToken string
			Contents              []content
		}
		after := r.URL.Query().Get("continuation-token")
		for key, size := range sizes {
			if key > after && strings.HasPrefix(key, r.URL.Query().Get("prefix")) {
				res.Contents = append(res.Contents, content{key, size})
			}
		}
		slices.SortFunc(res.Contents, func(a, b content) int { return strings.Compare(a.Key, b.Key) })
		if len(res.Contents) > 2 {
			res.Contents, res.IsTruncated = res.Contents[:2], true
			res.NextContinuationToken = res.Contents[1].Key
		}
		_ = xml.NewEncoder(w).Encode(res)
	}))
	t.Cleanup(srv.Close)
	return &attachment.S3Client{Endpoint: srv.URL, Bucket: "files", AccessKeyID: "a", SecretAccessKey: "b", PathStyle: true}
}

func database(t *testing.T) *pgxpool.Pool {
	t.Helper()
	dsn := os.Getenv("ONTO_TEST_DSN")
	if dsn == "" {
		t.Skip("ONTO_TEST_DSN not set")
	}
	pool, err := pgxpool.New(t.Context(), dsn)
	if err != nil {
		t.Fatal(err)
	}
	clean := func() {
		for _, sql := range []string{`TRUNCATE edits.attachment, edits.outbox, authz.derived_tuple, authz.iam_tuple, oms.tenant_secret, iam.signing_key, indexer.search_state, media.document, media.media_set, query.live_report_snapshot, query.live_report_subscription, query.live_report, iam.purpose_grant, iam.access_purpose, iam.emergency_access_session CASCADE`,
			`DELETE FROM iam.organization WHERE id = 'recovered'`} {
			if _, err := pool.Exec(context.Background(), sql); err != nil {
				t.Fatal(err)
			}
		}
	}
	clean()
	t.Cleanup(func() { clean(); pool.Close() })
	// An organization that is not active has data, too.
	exec(t, pool, `INSERT INTO iam.organization (id, name, display_name, status) VALUES ('recovered', 'recovered', 'Recovered', 'DISABLED')`)
	return pool
}

func exec(t *testing.T, db *pgxpool.Pool, sql string, args ...any) {
	t.Helper()
	if _, err := db.Exec(t.Context(), sql, args...); err != nil {
		t.Fatalf("%v\n%s", err, sql)
	}
}

func check(t *testing.T, p *Platform) *Report {
	t.Helper()
	r, err := p.Check(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	return r
}

func TestIntegrationCheckFindsMissingAttachments(t *testing.T) {
	db := database(t)
	for _, a := range []struct {
		org, id, status string
		size            int
	}{
		{"default", "complete", "BOUND", 5}, {"default", "unknown-size", "BOUND", 0}, {"default", "short", "BOUND", 5}, {"default", "gone", "BOUND", 5},
		{"default", "upload-not-finished", "STAGING", 5}, {"recovered", "gone-too", "BOUND", 5},
	} {
		exec(t, db, `INSERT INTO edits.attachment (org_id, attachment_id, ontology, s3_key, filename, size_bytes, status, uploader_id, bound_object_type, bound_object_pk, expires_at)
VALUES ($1, $2, 'mro', $1 || '/' || $2, 'f', $3, $4, 'alice', 'WorkOrder', 'WO-1', now())`, a.org, a.id, a.size, a.status)
	}
	objects := map[string]int64{"default/complete": 5, "default/unknown-size": 7, "default/short": 3, "default/nobody-knows": 1}
	for prefix, name := range map[string]string{"": "the platform's bucket", "attachments/": "the bucket of a backup"} {
		t.Run(name, func(t *testing.T) {
			stored := map[string]int64{"postgres/archive": 1}
			for key, size := range objects {
				stored[prefix+key] = size
			}
			r := check(t, &Platform{DB: db, Attachments: bucket(t, stored), AttachmentPrefix: prefix})
			if r.Attachments.Bound != 5 || r.Attachments.Missing != 3 || len(r.Problems) != 1 {
				t.Fatalf("attachments = %+v, problems = %q", r.Attachments, r.Problems)
			}
			all := strings.Join(r.Attachments.Examples, "\n")
			for _, want := range []string{"short of mro WorkOrder/WO-1 in organization default: 3 bytes instead of 5", "gone of mro", "gone-too of mro WorkOrder/WO-1 in organization recovered: missing"} {
				if !strings.Contains(all, want) {
					t.Errorf("no %q in\n%s", want, all)
				}
			}
		})
	}
}

func TestIntegrationCheckTriesTheMasterKeys(t *testing.T) {
	db := database(t)
	raw, _ := hex.DecodeString(iamKey)
	box, err := iam.NewSecretBox(raw)
	if err != nil {
		t.Fatal(err)
	}
	pem, err := box.Encrypt([]byte("private key"))
	if err != nil {
		t.Fatal(err)
	}
	exec(t, db, `INSERT INTO iam.signing_key (kid, alg, status, public_jwk, private_pem_enc) VALUES ('k1', 'RS256', 'ACTIVE', '{}', $1)`, pem)
	raw, _ = hex.DecodeString(secretsKey)
	for _, org := range []string{"default", "recovered"} {
		ciphertext, nonce, err := secrets.Encrypt(raw, []byte("password"))
		if err != nil {
			t.Fatal(err)
		}
		exec(t, db, `INSERT INTO oms.tenant_secret (id, org_id, name, ciphertext, nonce) VALUES ($1, $1, 'erp', $2, $3)`, org, ciphertext, nonce)
	}

	if r := check(t, &Platform{DB: db, IAMMasterKey: iamKey, SecretsMasterKey: secretsKey}); len(r.Problems) > 0 {
		t.Errorf("with the right keys: %q", r.Problems)
	}
	r := check(t, &Platform{DB: db, IAMMasterKey: secretsKey, SecretsMasterKey: iamKey})
	if len(r.Problems) != 2 || !strings.Contains(r.Problems[0], "ONTO_IAM_MASTER_KEY is not") || !strings.Contains(r.Problems[1], "ONTO_SECRETS_MASTER_KEY is not the one that 2 of 2") {
		t.Errorf("with the keys exchanged: %q", r.Problems)
	}
	r = check(t, &Platform{DB: db})
	if unchecked := strings.Join(r.Unchecked, "\n"); len(r.Problems) > 0 || !strings.Contains(unchecked, "ONTO_IAM_MASTER_KEY") || !strings.Contains(unchecked, "ONTO_SECRETS_MASTER_KEY") {
		t.Errorf("without keys: %+v", r)
	}
}

func TestIntegrationPermissionsThatDoNotMatchTheDatabase(t *testing.T) {
	url := os.Getenv("ONTO_TEST_FGA_URL")
	if url == "" {
		t.Skip("ONTO_TEST_FGA_URL not set")
	}
	db, ctx := database(t), t.Context()
	admin := &authz.Admin{APIURL: url}
	model, err := os.ReadFile("../../deploy/openfga/model.json")
	if err != nil {
		t.Fatal(err)
	}
	// The second ontology has a store of its own.
	var fga *authz.OpenFGA
	for _, name := range []string{"recovery-shared", "recovery-own"} {
		store, _, err := admin.EnsureStore(ctx, name)
		if err != nil {
			t.Fatal(err)
		}
		id, _, err := admin.EnsureModel(ctx, store.ID, model)
		if err != nil {
			t.Fatal(err)
		}
		if fga == nil {
			fga = authz.NewOpenFGA(url, store.ID, id)
			continue
		}
		fga.StoreOverrides, fga.ModelOverrides = map[string]string{"second": store.ID}, map[string]string{"second": id}
	}
	order := func(user, pk string) authz.Tuple {
		return authz.Tuple{User: "user:" + user, Relation: "assignee", Object: "work_order:" + pk}
	}
	var want []authz.Tuple
	for i := range 250 { // more than one page of OpenFGA, and of the statements
		want = append(want, order("T-1", "kept-"+string(rune('a'+i%26))+strings.Repeat("x", i/26)))
	}
	lost, unconfirmed := order("T-1", "lost"), order("T-1", "unconfirmed")
	byHand := authz.Tuple{User: "user:alice", Relation: "engineer", Object: "base:SIN"} // not the kind that objects have
	later := order("T-9", "from-a-later-time")
	if err := fga.WriteTuples(ctx, append(slices.Clone(want), byHand, later), []authz.Tuple{lost, unconfirmed}); err != nil {
		t.Fatal(err)
	}
	record := func(org, ontology string, confirmed bool, tuples ...authz.Tuple) {
		for _, tu := range tuples {
			exec(t, db, `INSERT INTO authz.derived_tuple (org_id, ontology, object_type, object_pk, fga_user, relation, fga_object, confirmed)
VALUES ($1, $2, 'WorkOrder', $5, $3, $4, $5, $6)`, org, ontology, tu.User, tu.Relation, tu.Object, confirmed)
		}
	}
	record("default", "mro", true, append(want, lost)...)
	record("default", "mro", false, unconfirmed)
	record("recovered", "second", true, want[0]) // which is in the other store only

	r := check(t, &Platform{DB: db, FGA: fga})
	if p := r.Permissions; p.Recorded != 253 || p.Missing != 2 || p.Unrecorded != 1 || len(r.Problems) != 1 ||
		!slices.Equal(p.UnrecordedExamples, []string{"user:T-9 assignee work_order:from-a-later-time"}) {
		t.Fatalf("permissions = %+v, problems = %q", p, r.Problems)
	}
	done, err := (&Platform{DB: db, FGA: fga}).Rebuild(ctx)
	if err != nil || done.Permissions != 2 {
		t.Fatalf("rebuild = %+v, %v", done, err)
	}
	var doubtful []string
	if err := db.QueryRow(ctx, `SELECT array_agg(org_id || ' ' || fga_object ORDER BY org_id, fga_object) FROM authz.derived_tuple WHERE NOT confirmed`).Scan(&doubtful); err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(doubtful, []string{"default " + lost.Object, "default " + unconfirmed.Object, "recovered " + want[0].Object}) {
		t.Errorf("fga-sync will settle %q", doubtful)
	}
}

// OpenFGA was restored to an earlier time than the database: members that iam-service has on record are missing.
func TestIntegrationPermissionsOfGroupsThatAreMissing(t *testing.T) {
	url := os.Getenv("ONTO_TEST_FGA_URL")
	if url == "" {
		t.Skip("ONTO_TEST_FGA_URL not set")
	}
	db, ctx := database(t), t.Context()
	admin := &authz.Admin{APIURL: url}
	model, err := os.ReadFile("../../deploy/openfga/model.json")
	if err != nil {
		t.Fatal(err)
	}
	var stores [2]string
	for i := range stores {
		store, _, err := admin.EnsureStore(ctx, "recovery-groups-"+iam.RandomToken(6))
		if err != nil {
			t.Fatal(err)
		}
		if _, _, err := admin.EnsureModel(ctx, store.ID, model); err != nil {
			t.Fatal(err)
		}
		stores[i] = store.ID
	}
	fga := authz.NewOpenFGA(url, stores[0], "")
	fga.StoreOverrides = map[string]string{"second": stores[1]}
	member := func(user string) authz.Tuple {
		return authz.Tuple{User: "user:" + user, Relation: "member", Object: "group:hangar"}
	}
	if err := fga.WriteTuples(ctx, []authz.Tuple{member("kept"), member("by-hand")}, nil); err != nil {
		t.Fatal(err)
	}
	record := iam.NewPGTupleRecord(db)
	locked, err := record.Lock(ctx)
	if err != nil {
		t.Fatal(err)
	}
	for store, tuples := range map[string][]authz.Tuple{
		stores[0]: {member("kept"), member("lost")}, stores[1]: {member("kept")}, "former-store": {member("lost")},
	} {
		if err := locked.Confirm(ctx, store, tuples, nil); err != nil {
			t.Fatal(err)
		}
	}
	locked.Release()

	p := &Platform{DB: db, FGA: fga}
	r := check(t, p)
	if got := r.Permissions; got.Recorded != 3 || got.Missing != 2 || len(r.Problems) != 1 ||
		!slices.Equal(got.UnrecordedExamples, []string{"user:by-hand member group:hangar"}) {
		t.Fatalf("permissions = %+v, problems = %q", got, r.Problems)
	}
	if done, err := p.Rebuild(ctx); err != nil || done.Permissions != 2 {
		t.Fatalf("rebuild = %+v, %v", done, err)
	}
	recorded, err := record.Load(ctx, stores[:])
	if err != nil {
		t.Fatal(err)
	}
	if recorded[stores[0]][member("lost")] || recorded[stores[1]][member("kept")] || !recorded[stores[0]][member("kept")] {
		t.Errorf("iam-service will not write the missing ones again: %v", recorded)
	}
}

// External systems recognize a change by its number.
func TestIntegrationRebuildNeverUsesTheNumberOfALostChangeAgain(t *testing.T) {
	db := database(t)
	number := func() (n int64) {
		t.Helper()
		if err := db.QueryRow(t.Context(), `INSERT INTO edits.outbox (aggregate, aggregate_id, event_type, payload) VALUES ('WorkOrder', 'WO-1', 'ObjectEdited', '{}') RETURNING id`).Scan(&n); err != nil {
			t.Fatal(err)
		}
		return n
	}
	restored := number()
	done, err := (&Platform{DB: db}).Rebuild(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	if next := number(); next != done.NextChange+1 || next < restored+skippedChanges {
		t.Errorf("after %d comes %d; rebuild said %d", restored, next, done.NextChange)
	}
}

func TestIntegrationRebuildDeletesTheSearchIndexes(t *testing.T) {
	db := database(t)
	exec(t, db, `INSERT INTO indexer.search_state (org_id, ontology, object_type) VALUES ('default', 'mro', 'WorkOrder'), ('recovered', 'mro', 'WorkOrder')`)
	var deleted []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method == http.MethodGet && r.URL.Path == "/onto-*/_alias":
			_, _ = w.Write([]byte(`{"onto-mro-work_order":{"aliases":{}},"onto-mro-aircraft-0123":{"aliases":{"onto-mro-aircraft":{}}}}`))
		case r.Method == http.MethodDelete:
			deleted = append(deleted, r.URL.Path)
		default:
			t.Errorf("%s %s", r.Method, r.URL)
		}
	}))
	defer srv.Close()
	done, err := (&Platform{DB: db, Search: &search.Client{URL: srv.URL}}).Rebuild(t.Context())
	if err != nil || len(done.SearchIndexes) != 2 || !slices.Equal(deleted, []string{"/onto-mro-aircraft-0123", "/onto-mro-work_order"}) {
		t.Errorf("rebuild = %+v, %v; deleted %q", done, err, deleted)
	}
	var left int
	if err := db.QueryRow(t.Context(), `SELECT count(*) FROM indexer.search_state`).Scan(&left); err != nil || left != 0 {
		t.Errorf("%d positions are left, %v", left, err)
	}
}

func TestIntegrationRotateKeysDualModeStandardToGMAndRollback(t *testing.T) {
	db := database(t)
	ctx := t.Context()

	iamKeyRaw, _ := hex.DecodeString(iamKey)
	secKeyRaw, _ := hex.DecodeString(secretsKey)

	// 1. Seed IAM signing key and tenant secret in standard mode (v1: AES-256-GCM).
	stdBox, err := iam.NewSecretBoxWithProfile(ontocrypto.ProfileStandard, iamKeyRaw, nil)
	if err != nil {
		t.Fatal(err)
	}
	v1PEM, err := stdBox.Encrypt([]byte("BEGIN PRIVATE KEY standard"))
	if err != nil {
		t.Fatal(err)
	}
	exec(t, db, `INSERT INTO iam.signing_key (kid, alg, status, public_jwk, private_pem_enc) VALUES ('kid-rot-1', 'RS256', 'ACTIVE', '{}', $1)`, v1PEM)

	v1CT, v1Nonce, err := secrets.EncryptWithProfile(ontocrypto.ProfileStandard, secKeyRaw, []byte("vault-secret-value"))
	if err != nil {
		t.Fatal(err)
	}
	exec(t, db, `INSERT INTO oms.tenant_secret (id, org_id, name, scope, ciphertext, nonce, masked_preview) VALUES ('sec-rot-1', 'default', 'erp_dsn', 'CONNECTOR', $1, $2, '***')`, v1CT, v1Nonce)

	// 2. Switch to GM profile (SM4-GCM): dry-run reports 1 IAM signing key + 1 tenant secret pending migration.
	gmPlat := &Platform{
		DB:               db,
		IAMMasterKey:     iamKey,
		SecretsMasterKey: secretsKey,
		CryptoProfile:    ontocrypto.ProfileGM,
	}
	dryRep, err := gmPlat.RotateKeys(ctx, RotateKeysOptions{Scope: "all", DryRun: true, Actor: "test-gm"})
	if err != nil {
		t.Fatalf("dry-run rotate to gm: %v", err)
	}
	if dryRep.CryptoProfile != "gm" || dryRep.IAMSigningKeys.Rotated != 1 || dryRep.TenantSecrets.Rotated != 1 {
		t.Fatalf("unexpected dry-run report: %+v", dryRep)
	}

	// 3. Execute live zero-downtime migration v1: -> gm1:.
	rep, err := gmPlat.RotateKeys(ctx, RotateKeysOptions{Scope: "all", DryRun: false, Actor: "test-gm"})
	if err != nil {
		t.Fatalf("rotate to gm: %v", err)
	}
	if rep.TotalRotated != 2 {
		t.Fatalf("expected TotalRotated=2, got %+v", rep)
	}
	var gotPEM, gotCT, gotNonce []byte
	if err := db.QueryRow(ctx, `SELECT private_pem_enc FROM iam.signing_key WHERE kid = 'kid-rot-1'`).Scan(&gotPEM); err != nil {
		t.Fatal(err)
	}
	if err := db.QueryRow(ctx, `SELECT ciphertext, nonce FROM oms.tenant_secret WHERE id = 'sec-rot-1'`).Scan(&gotCT, &gotNonce); err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(string(gotPEM), "gm1:") || !strings.HasPrefix(string(gotCT), "gm1:") {
		t.Fatalf("expected gm1: prefixes after rotation; pem=%q ct=%q", gotPEM[:4], gotCT[:4])
	}
	// Second run in GM mode must be idempotent (0 rotated).
	rep2, err := gmPlat.RotateKeys(ctx, RotateKeysOptions{Scope: "all", DryRun: false, Actor: "test-gm"})
	if err != nil || rep2.TotalRotated != 0 {
		t.Fatalf("expected idempotent 0 rotated on repeat run, got %+v err=%v", rep2, err)
	}

	// 4. Bidirectional rollback gm1: -> v1: (standard mode) recovers exact original plaintexts.
	stdPlat := &Platform{
		DB:               db,
		IAMMasterKey:     iamKey,
		SecretsMasterKey: secretsKey,
		CryptoProfile:    ontocrypto.ProfileStandard,
	}
	backRep, err := stdPlat.RotateKeys(ctx, RotateKeysOptions{Scope: "all", DryRun: false, Actor: "test-std"})
	if err != nil || backRep.TotalRotated != 2 {
		t.Fatalf("rollback gm -> standard failed: rep=%+v err=%v", backRep, err)
	}
	if err := db.QueryRow(ctx, `SELECT private_pem_enc FROM iam.signing_key WHERE kid = 'kid-rot-1'`).Scan(&gotPEM); err != nil {
		t.Fatal(err)
	}
	if err := db.QueryRow(ctx, `SELECT ciphertext, nonce FROM oms.tenant_secret WHERE id = 'sec-rot-1'`).Scan(&gotCT, &gotNonce); err != nil {
		t.Fatal(err)
	}
	ptPEM, err := stdBox.Decrypt(gotPEM)
	if err != nil || string(ptPEM) != "BEGIN PRIVATE KEY standard" {
		t.Fatalf("decrypted PEM mismatch after rollback: %q err=%v", ptPEM, err)
	}
	ptSec, err := secrets.Decrypt(secKeyRaw, gotCT, gotNonce)
	if err != nil || string(ptSec) != "vault-secret-value" {
		t.Fatalf("decrypted secret mismatch after rollback: %q err=%v", ptSec, err)
	}
}

func TestIntegrationCheckMediaDocumentsReportArchivesAndExpiredGrantRebuild(t *testing.T) {
	db := database(t)
	ctx := t.Context()

	// Seed one S3-backed MediaSet document (complete) and one missing, plus one report snapshot (present) and one missing.
	exec(t, db, `INSERT INTO media.media_set (id, org_id, ontology, api_name, display_name) VALUES ('ms-rec-1', 'default', 'mro', 'manuals', 'Manuals')`)
	exec(t, db, `INSERT INTO media.document (id, org_id, media_set_id, ontology, filename, storage_key, byte_size) VALUES
('doc-ok', 'default', 'ms-rec-1', 'mro', 'ok.pdf', 'media/default/mro/ok.pdf', 120),
('doc-missing', 'default', 'ms-rec-1', 'mro', 'lost.pdf', 'media/default/mro/lost.pdf', 400)`)

	exec(t, db, `INSERT INTO query.live_report (id, org_id, ontology, title, created_by) VALUES ('rep-rec-1', 'default', 'mro', 'Shift Brief', 'alice')`)
	exec(t, db, `INSERT INTO query.live_report_subscription (id, org_id, ontology, report_id, name, cron_expr, created_by) VALUES ('sub-rec-1', 'default', 'mro', 'rep-rec-1', 'Daily', '0 8 * * *', 'alice')`)
	exec(t, db, `INSERT INTO query.live_report_snapshot (id, org_id, subscription_id, report_id, ontology, recipient_id, filename, s3_key, watermark_text, sha256, size_bytes, expires_at) VALUES
('snap-ok', 'default', 'sub-rec-1', 'rep-rec-1', 'mro', 'alice', 'ok.pdf', 'reports/default/mro/rep-rec-1/snap-ok.pdf', 'wm', 'sha1', 250, now() + interval '1 day'),
('snap-missing', 'default', 'sub-rec-1', 'rep-rec-1', 'mro', 'alice', 'lost.pdf', 'reports/default/mro/rep-rec-1/snap-missing.pdf', 'wm', 'sha2', 300, now() + interval '1 day')`)

	// Seed an expired PBAC purpose grant and an expired Break-Glass emergency session.
	past := time.Now().UTC().Add(-10 * time.Minute)
	exec(t, db, `INSERT INTO iam.organization (id, name, display_name, status) VALUES ('default', 'default', 'Default', 'ACTIVE') ON CONFLICT (id) DO NOTHING`)
	exec(t, db, `INSERT INTO iam.access_purpose (org_id, code, display_name, description, status, created_by)
VALUES ('default', 'SAFETY_AUDIT', 'Safety Audit', 'Audit purpose', 'ACTIVE', 'admin') ON CONFLICT DO NOTHING`)
	exec(t, db, `INSERT INTO iam.purpose_grant (id, org_id, purpose_code, subject_type, subject_id, granted_by, expires_at)
VALUES ('pg-exp-1', 'default', 'SAFETY_AUDIT', 'user', 'alice', 'admin', $1)`, past)
	exec(t, db, `INSERT INTO iam.emergency_access_session (id, org_id, responder_id, responder_username, incident_ticket, justification, duration_minutes, status, expires_at)
VALUES ('emg-exp-1', 'default', 'usr-emg-1', 'alice', 'INC-999', 'Emergency turbine diagnostic access', 15, 'ACTIVE', $1)`, past)

	stored := map[string]int64{
		"media/default/mro/ok.pdf":                  120,
		"reports/default/mro/rep-rec-1/snap-ok.pdf": 250,
	}
	plat := &Platform{DB: db, Attachments: bucket(t, stored)}
	rep := check(t, plat)

	if rep.MediaDocuments == nil || rep.MediaDocuments.Bound != 2 || rep.MediaDocuments.Missing != 1 {
		t.Fatalf("unexpected MediaDocuments report: %+v", rep.MediaDocuments)
	}
	if rep.ReportArchives == nil || rep.ReportArchives.Bound != 2 || rep.ReportArchives.Missing != 1 {
		t.Fatalf("unexpected ReportArchives report: %+v", rep.ReportArchives)
	}
	if rep.ExpiredGrants == nil || rep.ExpiredGrants.PurposeGrants != 1 || rep.ExpiredGrants.EmergencySessions != 1 || rep.ExpiredGrants.Total != 2 {
		t.Fatalf("unexpected ExpiredGrants report: %+v", rep.ExpiredGrants)
	}
	if len(rep.Problems) != 2 {
		t.Fatalf("expected 2 problems (media + report archive missing), got %q", rep.Problems)
	}

	rebuilt, err := plat.Rebuild(ctx)
	if err != nil {
		t.Fatalf("Rebuild failed: %v", err)
	}
	if rebuilt.ExpiredGrantsPruned != 2 {
		t.Fatalf("expected ExpiredGrantsPruned=2, got %+v", rebuilt)
	}

	// Re-check after rebuild must show zero expired grants.
	repAfter := check(t, plat)
	if repAfter.ExpiredGrants != nil {
		t.Fatalf("expected zero expired grants after Rebuild, got %+v", repAfter.ExpiredGrants)
	}
}
