package query

import (
	"bytes"
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"strconv"
	"strings"
	"testing"
	"testing/fstest"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/acme/ontology/internal/attachment"
	"github.com/acme/ontology/internal/audit"
	"github.com/acme/ontology/internal/authz"
	"github.com/acme/ontology/internal/notify"
	"github.com/acme/ontology/internal/objstore"
	"github.com/acme/ontology/internal/omsclient"
	"github.com/acme/ontology/internal/spec"
	"github.com/acme/ontology/internal/tenant"
)

type reportSubOntSource struct{ ont *spec.CompiledOntology }

func (s reportSubOntSource) Active(context.Context) (*spec.CompiledOntology, error) {
	return s.ont, nil
}
func (s reportSubOntSource) Get(context.Context, int64) (*spec.CompiledOntology, error) {
	return s.ont, nil
}

// TestReportSubscriptionPerRecipientTrimmingAndStrictRLS verifies the full Live Report
// subscription security contract against real PostgreSQL 19 with ONTO_STRICT_RLS=true:
//  1. Per-recipient independent evaluation under each active user's IAM groups/clearance/markings
//     (disabled users are skipped; privileged vs basic user receive differently trimmed PDFs).
//  2. Distinct per-recipient watermarks, SHA-256 digests, and audit.read_log(channel='report_subscription').
//  3. Strict recipient binding on download (403 SNAPSHOT_RECIPIENT_MISMATCH for another user or admin).
//  4. Zero-leak notification split (1-to-1 EMAIL_SMTP attaches personal PDF; FEISHU webhook has zero
//     attachment and zero row/KPI values).
//  5. Multi-replica (org_id, subscription_id, tick_minute) idempotency, TTL expiration sweep,
//     and cross-tenant strict RLS isolation.
func TestReportSubscriptionPerRecipientTrimmingAndStrictRLS(t *testing.T) {
	dsn := os.Getenv("ONTO_TEST_DSN")
	if dsn == "" {
		t.Skip("ONTO_TEST_DSN not set")
	}
	pool, err := pgxpool.New(context.Background(), dsn)
	if err != nil {
		t.Fatalf("pgxpool.New: %v", err)
	}
	defer pool.Close()

	suffix := strconv.FormatInt(time.Now().UnixNano(), 36)
	orgAlpha := "org_rsub_a_" + suffix
	orgBeta := "org_rsub_b_" + suffix
	ontName := "rsub_ont_" + suffix
	ctxAlpha := tenant.WithStrictRLS(tenant.WithOrg(context.Background(), orgAlpha), true)
	ctxBeta := tenant.WithStrictRLS(tenant.WithOrg(context.Background(), orgBeta), true)
	if err := tenant.CheckStrictRLS(ctxAlpha, pool); err != nil {
		t.Fatalf("CheckStrictRLS: %v", err)
	}

	// Compile an ontology with RestrictedView (row-level filter by region) and CONFIDENTIAL column.
	fsys := fstest.MapFS{
		"ontology.yaml": {Data: []byte("ontology:\n  apiName: " + ontName + "\n  displayName: Report Sub Test\n")},
		"object-types/shipment-case.yaml": {Data: []byte(`
objectType:
  apiName: ShipmentCase
  displayName: Shipment Case
  primaryKey: caseId
  titleProperty: title
  properties:
    caseId: { type: string, required: true }
    title: { type: string, required: true }
    region: { type: string, required: true }
    costUsd: { type: double, sensitivity: CONFIDENTIAL }
  restrictedView:
    rules:
      - expr: "region == 'PUBLIC' OR region IN actor.groups"
`)},
	}
	files, loadDiags := spec.LoadFS(fsys, ".")
	if loadDiags.HasErrors(false) {
		t.Fatalf("LoadFS: %+v", loadDiags)
	}
	ont, diags := spec.Compile(files)
	if diags.HasErrors(false) {
		t.Fatalf("Compile: %+v", diags)
	}
	ont.Version = 1
	ot := ont.ObjectTypes["ShipmentCase"]

	// Provision physical table using real objstore.GenerateDDL (includes PG19 RLS + onto_tenant_rls grants).
	stmts, err := objstore.GenerateDDL(ont)
	if err != nil {
		t.Fatalf("GenerateDDL: %v", err)
	}
	for _, stmt := range stmts {
		if _, err := pool.Exec(context.Background(), stmt); err != nil {
			t.Fatalf("exec DDL %q: %v", stmt, err)
		}
	}

	t.Cleanup(func() {
		_, _ = pool.Exec(context.Background(), `DROP TABLE IF EXISTS `+ot.TableName+` CASCADE`)
		for _, oid := range []string{orgAlpha, orgBeta} {
			octx := tenant.WithOrg(context.Background(), oid)
			_ = tenant.WithTx(octx, pool, func(tx pgx.Tx) error {
				_, _ = tx.Exec(octx, `DELETE FROM query.live_report_snapshot WHERE org_id = $1`, oid)
				_, _ = tx.Exec(octx, `DELETE FROM query.live_report_subscription_tick WHERE org_id = $1`, oid)
				_, _ = tx.Exec(octx, `DELETE FROM query.live_report_subscription WHERE org_id = $1`, oid)
				_, _ = tx.Exec(octx, `DELETE FROM query.live_report_share WHERE org_id = $1`, oid)
				_, _ = tx.Exec(octx, `DELETE FROM query.live_report WHERE org_id = $1`, oid)
				return nil
			})
		}
	})

	rowsSeed := []struct {
		pk, title, region string
		cost              float64
	}{
		{"C-1", "Public Port Delay", "PUBLIC", 100.0},
		{"C-2", "Public Rail Delay", "PUBLIC", 200.0},
		{"C-3", "Classified Defense Lot A", "EXEC_ONLY", 99000.0},
		{"C-4", "Classified Defense Lot B", "EXEC_ONLY", 88000.0},
		{"C-5", "Classified Defense Lot C", "EXEC_ONLY", 77000.0},
	}
	if err := tenant.WithTx(ctxAlpha, pool, func(tx pgx.Tx) error {
		for _, r := range rowsSeed {
			if _, err := tx.Exec(ctxAlpha, fmt.Sprintf(`
INSERT INTO %s ("_org_id","_pk","_rid","_version","_deleted","case_id","title","region","cost_usd")
VALUES ($1,$2,$3,1,false,$2,$4,$5,$6)`, ot.TableName),
				orgAlpha, r.pk, "ri.onto.object."+r.pk, r.title, r.region, r.cost); err != nil {
				return fmt.Errorf("seed row %s: %w", r.pk, err)
			}
		}
		return nil
	}); err != nil {
		t.Fatalf("seed rows: %v", err)
	}

	blobs := attachment.NewMemBlobStorage("http://s3.local/reports")
	notifyStore := notify.NewMemStore()
	notifySvc := notify.NewService(notifyStore, nil, nil, nil)

	chSMTP, err := notifySvc.CreateChannel(ctxAlpha, "admin", notify.ChannelInput{
		Name:   "exec-smtp",
		Kind:   notify.ChannelEmailSMTP,
		Config: map[string]any{"host": "127.0.0.1", "port": 2525, "tlsMode": "none", "fromAddress": "reports@onto.local"},
	})
	if err != nil {
		t.Fatalf("create smtp channel: %v", err)
	}
	chFeishu, err := notifySvc.CreateChannel(ctxAlpha, "admin", notify.ChannelInput{
		Name:   "ops-feishu",
		Kind:   notify.ChannelFeishu,
		Config: map[string]any{"webhookUrl": "https://open.feishu.cn/open-apis/bot/v2/hook/test"},
	})
	if err != nil {
		t.Fatalf("create feishu channel: %v", err)
	}

	// Active recipients resolver: exec_alice (CONFIDENTIAL + exec_team) vs basic_bob (PUBLIC only).
	// disabled_carol is intentionally omitted (as PGIAMRecipientAuthResolver filters status='ACTIVE').
	authResolver := &StaticRecipientAuthResolver{
		UsersByGroup: map[string][]RecipientAuthProfile{
			"weekly_briefing": {
				{
					UserID:    "exec_alice",
					Email:     "alice@onto.local",
					Groups:    []string{"EXEC_ONLY", "weekly_briefing"},
					Roles:     []string{"analyst"},
					Clearance: "CONFIDENTIAL",
				},
				{
					UserID:    "basic_bob",
					Email:     "bob@onto.local",
					Groups:    []string{"weekly_briefing"},
					Roles:     []string{"viewer"},
					Clearance: "PUBLIC",
				},
			},
		},
	}

	readAuditStore := audit.NewPGReadAuditStore(pool)
	svc := &Service{
		Ontologies:    reportSubOntSource{ont: ont},
		Store:         objstore.New(pool),
		Authz:         authz.AllowAll{},
		Clearances:    authz.Clearances{},
		ObjectSets:    &PGObjectSetStore{DB: pool},
		Exports:       NewPGExportStore(pool),
		ReportBlobs:   blobs,
		RecipientAuth: authResolver,
		Notify:        notifySvc,
		ReadAudit:     readAuditStore,
	}

	ctxAlphaOnt := omsclient.WithOntology(ctxAlpha, ontName)
	ctxBetaOnt := omsclient.WithOntology(ctxBeta, ontName)
	aliceCaller := Caller{ID: "exec_alice", OrgID: orgAlpha, Kind: "USER", Groups: []string{"EXEC_ONLY", "weekly_briefing"}, Clearance: "CONFIDENTIAL"}
	bobCaller := Caller{ID: "basic_bob", OrgID: orgAlpha, Kind: "USER", Groups: []string{"weekly_briefing"}, Clearance: "PUBLIC"}
	adminCaller := Caller{ID: "sys_admin", OrgID: orgAlpha, Kind: "USER", Groups: []string{"sys_admin"}, Roles: []string{"sys_admin"}, Clearance: "RESTRICTED"}

	// 1. Create ORG-visible LiveReport containing KPI + table sections.
	rpt, err := svc.CreateLiveReport(ctxAlphaOnt, aliceCaller, CreateLiveReportRequest{
		Title:      "Weekly Shipment Risk Briefing",
		Visibility: SavedVisibilityOrg,
		Sections: []LiveReportSection{
			{ID: "s1", Kind: "kpi", Title: "Visible Cases", ObjectType: "ShipmentCase", Op: "count"},
			{ID: "s2", Kind: "table", Title: "Case Ledger", ObjectType: "ShipmentCase", Columns: []string{"caseId", "title", "region", "costUsd"}, Limit: 20},
		},
	})
	if err != nil {
		t.Fatalf("CreateLiveReport: %v", err)
	}

	// 2. Create scheduled subscription targeting weekly_briefing group + both SMTP & Feishu channels.
	sub, err := svc.CreateLiveReportSubscription(ctxAlphaOnt, aliceCaller, rpt.ID, CreateLiveReportSubscriptionRequest{
		Name:                   "Monday 08:00 Briefing",
		CronExpr:               "0 8 * * 1",
		Timezone:               "Asia/Shanghai",
		RecipientGroups:        []string{"weekly_briefing"},
		RecipientUsers:         []string{"disabled_carol"}, // inactive/missing in resolver -> must be skipped
		ChannelIDs:             []string{chSMTP.ID, chFeishu.ID},
		AttachPDFOnDirectEmail: true,
		SnapshotTTLHours:       24,
	})
	if err != nil {
		t.Fatalf("CreateLiveReportSubscription: %v", err)
	}

	// 3. Dispatch scheduled tick once -> must create 2 distinct security-trimmed snapshots.
	// Downloads compare the expiry of a snapshot with the real clock, so the tick has to be a recent one. It is early in
	// its minute for the second execution below to be in the same one.
	tickTime := time.Now().UTC().Truncate(time.Minute).Add(12 * time.Second)
	run1, err := svc.RunLiveReportSubscription(ctxAlphaOnt, *sub, tickTime, false)
	if err != nil {
		t.Fatalf("RunLiveReportSubscription #1: %v", err)
	}
	if run1.SkippedDuplicate || run1.RecipientsResolved != 2 || run1.SnapshotsCreated != 2 || run1.GroupNoticesQueued != 1 {
		t.Fatalf("unexpected run1 result: %+v", run1)
	}

	// Multi-replica idempotency: second execution for the same minute MUST be skipped as duplicate!
	runDup, err := svc.RunLiveReportSubscription(ctxAlphaOnt, *sub, tickTime.Add(15*time.Second), false)
	if err != nil {
		t.Fatalf("RunLiveReportSubscription duplicate: %v", err)
	}
	if !runDup.SkippedDuplicate || runDup.SnapshotsCreated != 0 {
		t.Fatalf("expected multi-replica tick deduplication, got %+v", runDup)
	}

	snapsByUser := map[string]LiveReportSnapshot{}
	for _, sn := range run1.Snapshots {
		snapsByUser[sn.RecipientID] = sn
	}
	aliceSnap, okA := snapsByUser["exec_alice"]
	bobSnap, okB := snapsByUser["basic_bob"]
	if !okA || !okB {
		t.Fatalf("expected snapshots for exec_alice and basic_bob, got %+v", snapsByUser)
	}
	if _, hasDisabled := snapsByUser["disabled_carol"]; hasDisabled {
		t.Fatalf("disabled_carol must not receive a snapshot")
	}
	if aliceSnap.SHA256 == bobSnap.SHA256 {
		t.Fatalf("expected distinct security-trimmed PDF digests for exec_alice vs basic_bob, both got %s", aliceSnap.SHA256)
	}
	if !strings.Contains(aliceSnap.WatermarkText, "recipient=exec_alice") || !strings.Contains(bobSnap.WatermarkText, "recipient=basic_bob") {
		t.Fatalf("expected personalized recipient watermarks, got alice=%q bob=%q", aliceSnap.WatermarkText, bobSnap.WatermarkText)
	}

	// 4. Verify audit.read_log recorded channel='report_subscription' with trimmed counts (5 for alice vs 2 for bob + redacted costUsd for bob).
	var aliceCount, bobCount int
	var bobRedacted []string
	if err := tenant.WithReadTx(ctxAlpha, pool, func(tx pgx.Tx) error {
		if err := tx.QueryRow(ctxAlpha, `
SELECT returned_count FROM audit.read_log
WHERE org_id = $1 AND channel = 'report_subscription' AND actor = 'exec_alice' AND object_pk = $2
ORDER BY recorded_at DESC LIMIT 1`, orgAlpha, rpt.ID).Scan(&aliceCount); err != nil {
			return err
		}
		return tx.QueryRow(ctxAlpha, `
SELECT returned_count, redacted_fields FROM audit.read_log
WHERE org_id = $1 AND channel = 'report_subscription' AND actor = 'basic_bob' AND object_pk = $2
ORDER BY recorded_at DESC LIMIT 1`, orgAlpha, rpt.ID).Scan(&bobCount, &bobRedacted)
	}); err != nil {
		t.Fatalf("query audit.read_log: %v", err)
	}
	if aliceCount != 5 || bobCount != 2 {
		t.Fatalf("per-recipient security trimming failed: exec_alice saw %d rows (want 5), basic_bob saw %d rows (want 2)", aliceCount, bobCount)
	}
	if len(bobRedacted) == 0 || !strings.Contains(strings.Join(bobRedacted, ","), "costUsd") {
		t.Fatalf("expected CONFIDENTIAL column costUsd redacted for PUBLIC user basic_bob, got %v", bobRedacted)
	}

	// 5. Verify STRICT recipient binding on download (even platform admin is denied!).
	if _, _, err := svc.DownloadReportSnapshot(ctxAlphaOnt, bobCaller, aliceSnap.ID); err == nil || !strings.Contains(err.Error(), "SNAPSHOT_RECIPIENT_MISMATCH") {
		t.Fatalf("expected 403 SNAPSHOT_RECIPIENT_MISMATCH for basic_bob downloading aliceSnap, got %v", err)
	}
	if _, _, err := svc.DownloadReportSnapshot(ctxAlphaOnt, adminCaller, aliceSnap.ID); err == nil || !strings.Contains(err.Error(), "SNAPSHOT_RECIPIENT_MISMATCH") {
		t.Fatalf("expected 403 SNAPSHOT_RECIPIENT_MISMATCH even for sys_admin downloading aliceSnap, got %v", err)
	}
	gotSnap, pdfData, err := svc.DownloadReportSnapshot(ctxAlphaOnt, aliceCaller, aliceSnap.ID)
	if err != nil || gotSnap.ID != aliceSnap.ID || !bytes.HasPrefix(pdfData, []byte("%PDF-")) {
		t.Fatalf("expected valid PDF download for exec_alice, err=%v len=%d", err, len(pdfData))
	}

	// 6. Verify Zero-Leak Channel Split: 2 personal SMTP deliveries carry pdfAttachmentBase64, 1 Feishu carries ZERO attachment or secrets.
	deliveries, err := notifyStore.ListDeliveries(ctxAlpha, notify.DeliveryFilter{Limit: 20})
	if err != nil || len(deliveries) != 3 {
		t.Fatalf("expected 3 deliveries (2 SMTP + 1 Feishu), got %d err=%v", len(deliveries), err)
	}
	smtpCount, feishuCount := 0, 0
	for _, d := range deliveries {
		switch d.ChannelKind {
		case notify.ChannelEmailSMTP:
			smtpCount++
			if b64, _ := d.Payload["pdfAttachmentBase64"].(string); b64 == "" {
				t.Fatalf("expected 1-to-1 SMTP email for %s to include pdfAttachmentBase64", d.RecipientID)
			}
		case notify.ChannelFeishu:
			feishuCount++
			if _, hasPDF := d.Payload["pdfAttachmentBase64"]; hasPDF {
				t.Fatalf("zero-leak violation: Feishu webhook must NEVER receive pdfAttachmentBase64")
			}
			bodyStr := fmt.Sprint(d.Payload)
			if strings.Contains(bodyStr, "99000") || strings.Contains(bodyStr, "Classified Defense") {
				t.Fatalf("zero-leak violation: Feishu webhook leaked sensitive report data: %s", bodyStr)
			}
		}
	}
	if smtpCount != 2 || feishuCount != 1 {
		t.Fatalf("expected 2 SMTP + 1 Feishu deliveries, got smtp=%d feishu=%d", smtpCount, feishuCount)
	}

	// 7. Strict cross-tenant RLS isolation: orgBeta sees 0 subscriptions and 0 snapshots from orgAlpha.
	betaSubs, err := svc.reportSubStore().ListReportSubscriptions(ctxBetaOnt, ontName, rpt.ID)
	if err != nil || len(betaSubs) != 0 {
		t.Fatalf("strict RLS leak: orgBeta saw %d subscriptions from orgAlpha (err=%v)", len(betaSubs), err)
	}
	if _, err := svc.reportSubStore().GetReportSnapshot(ctxBetaOnt, ontName, aliceSnap.ID); err == nil {
		t.Fatalf("strict RLS leak: orgBeta read orgAlpha snapshot %s", aliceSnap.ID)
	}

	// 8. Internal dispatch endpoint token check + TTL expiration sweep.
	h := &Handler{Service: svc, Ontology: ontName, AllowAnyOntology: true, ServiceToken: "secret-svc-tok"}
	routes := h.Routes()
	reqUnauth := httptest.NewRequest(http.MethodPost, "/internal/report-subscriptions/dispatch", strings.NewReader(`{"orgId":"`+orgAlpha+`"}`))
	recUnauth := httptest.NewRecorder()
	routes.ServeHTTP(recUnauth, reqUnauth)
	if recUnauth.Code != http.StatusUnauthorized {
		t.Fatalf("expected 401 without X-IAM-Service-Token, got %d", recUnauth.Code)
	}

	swept, err := svc.SweepExpiredReportSnapshots(ctxAlphaOnt, tickTime.Add(48*time.Hour), 100)
	if err != nil || swept != 2 {
		t.Fatalf("expected 2 expired snapshots swept, got swept=%d err=%v", swept, err)
	}
	if blobs.Has(aliceSnap.S3Key) || blobs.Has(bobSnap.S3Key) {
		t.Fatalf("expected S3 snapshot blobs deleted on TTL sweep")
	}
}
