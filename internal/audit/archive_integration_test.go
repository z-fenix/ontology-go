//go:build integration

package audit

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/parquet-go/parquet-go"

	"github.com/acme/ontology/internal/attachment"
	"github.com/acme/ontology/internal/tenant"
)

type corruptReadBackBlobs struct {
	attachment.BlobStorage
}

func (c corruptReadBackBlobs) GetObject(ctx context.Context, key string, maxBytes int64) ([]byte, error) {
	b, err := c.BlobStorage.GetObject(ctx, key, maxBytes)
	if err != nil {
		return nil, err
	}
	if len(b) > 0 {
		b[len(b)-1] ^= 0xff // flip last byte to simulate S3 corruption
	}
	return b, nil
}

func TestIntegrationAuditColdArchiveAndStrictRLS(t *testing.T) {
	dsn := strings.TrimSpace(os.Getenv("ONTO_TEST_DSN"))
	if dsn == "" {
		t.Skip("ONTO_TEST_DSN not set")
	}
	ctx := context.Background()
	cfg, err := pgxpool.ParseConfig(dsn)
	if err != nil {
		t.Fatal(err)
	}
	tenant.ConfigurePool(cfg)
	pool, err := pgxpool.NewWithConfig(ctx, cfg)
	if err != nil {
		t.Fatal(err)
	}
	defer pool.Close()

	suffix := strings.ReplaceAll(uuid.NewString(), "-", "")[:8]
	orgA := "archive_a_" + suffix
	orgB := "archive_b_" + suffix

	for _, org := range []string{orgA, orgB} {
		if _, err := pool.Exec(ctx, `INSERT INTO iam.organization (id, name, display_name, status) VALUES ($1, $1, $1, 'ACTIVE') ON CONFLICT (id) DO NOTHING`, org); err != nil {
			t.Fatalf("create org %s: %v", org, err)
		}
	}

	var blobs attachment.BlobStorage
	var s3CleanupKeys []string
	if s3Cli := ArchiveBlobsFromEnv(); s3Cli != nil {
		if err := s3Cli.EnsureBucket(ctx); err != nil {
			t.Fatalf("ensure S3 bucket: %v", err)
		}
		blobs = s3Cli
		t.Logf("running cold-archive integration test against live S3 endpoint=%s bucket=%s", s3Cli.Endpoint, s3Cli.Bucket)
	} else {
		blobs = attachment.NewMemBlobStorage("http://s3.test/audit-archive")
		t.Log("running cold-archive integration test against MemBlobStorage (ONTO_S3_ENDPOINT not set)")
	}

	t.Cleanup(func() {
		cctx := context.Background()
		for _, k := range s3CleanupKeys {
			_ = blobs.DeleteObject(cctx, k)
		}
		for _, org := range []string{orgA, orgB} {
			// Temporarily bypass immutability triggers in test cleanup via session_replication_role if superuser.
			tx, err := pool.Begin(cctx)
			if err == nil {
				_, _ = tx.Exec(cctx, `SET LOCAL session_replication_role = 'replica'`)
				_, _ = tx.Exec(cctx, `DELETE FROM iam.audit_log WHERE org_id = $1`, org)
				_, _ = tx.Exec(cctx, `DELETE FROM oms.secret_audit WHERE org_id = $1`, org)
				_, _ = tx.Exec(cctx, `DELETE FROM iam.checkpoint_event WHERE org_id = $1`, org)
				_, _ = tx.Exec(cctx, `DELETE FROM audit.read_log WHERE org_id = $1`, org)
				_, _ = tx.Exec(cctx, `DELETE FROM iam.audit_archive_receipt WHERE org_id = $1`, org)
				_, _ = tx.Exec(cctx, `DELETE FROM iam.audit_retention_policy WHERE org_id = $1`, org)
				_, _ = tx.Exec(cctx, `DELETE FROM iam.organization WHERE id = $1`, org)
				_ = tx.Commit(cctx)
			}
		}
	})

	now := time.Now().UTC().Truncate(time.Microsecond)
	oldDay := utcDayStart(now.AddDate(0, 0, -200))   // > 180d (eligible for prune)
	recentDay := utcDayStart(now.AddDate(0, 0, -2))  // < 180d (protected by 180d statutory floor)
	oldTS := oldDay.Add(10 * time.Hour)
	recentTS := recentDay.Add(14 * time.Hour)

	seedDayRows := func(org string, ts time.Time, tag string) {
		t.Helper()
		orgCtx := tenant.WithOrg(ctx, org)
		if err := tenant.WithTx(orgCtx, pool, func(tx pgx.Tx) error {
			// 1. iam.audit_log
			h1 := ComputeIAMAuditHash("", org, "alice", "user.login", "user", tag, "SUCCESS", "10.0.0.1", ts)
			if _, err := tx.Exec(orgCtx, `
INSERT INTO iam.audit_log (org_id, actor_id, action, target_type, target_id, outcome, ip_addr, user_agent, detail, prev_hash, entry_hash, created_at)
VALUES ($1,'alice','user.login','user',$2,'SUCCESS','10.0.0.1','test-agent','{"tag":"`+tag+`"}'::jsonb,'',$3,$4)`,
				org, tag, h1, ts); err != nil {
				return fmt.Errorf("seed iam.audit_log: %w", err)
			}
			// 2. oms.secret_audit
			h2 := ComputeSecretAuditHash("", org, "db_"+tag, "RESOLVE", "oms", "indexer", "v1", ts)
			if _, err := tx.Exec(orgCtx, `
INSERT INTO oms.secret_audit (org_id, secret_name, action, actor, consumer, detail, prev_hash, entry_hash, recorded_at)
VALUES ($1,$2,'RESOLVE','oms','indexer','v1','',$3,$4)`,
				org, "db_"+tag, h2, ts); err != nil {
				return fmt.Errorf("seed oms.secret_audit: %w", err)
			}
			// 3. iam.checkpoint_event
			ckPayload := fmt.Sprintf("%s|%s|%s|%s|%s|%s|%s|%s|%s|%s",
				"", org, "DATA_ERASURE", "alice", "Object", tag, "export", "compliance ticket "+tag, "ALLOWED", CanonicalTime(ts))
			h3 := sha256Hex([]byte(ckPayload))
			if _, err := tx.Exec(orgCtx, `
INSERT INTO iam.checkpoint_event
  (id, org_id, policy_id, scope_kind, actor, actor_roles, resource_type, resource_id, action_name, justification, outcome, metadata, prev_hash, entry_hash, recorded_at)
VALUES ($1,$2,'pol1','DATA_ERASURE','alice',ARRAY['platform_admin'],'Object',$3,'export',$4,'ALLOWED','{}'::jsonb,'',$5,$6)`,
				"ck_"+org+"_"+tag, org, tag, "compliance ticket "+tag, h3, ts); err != nil {
				return fmt.Errorf("seed iam.checkpoint_event: %w", err)
			}
			// 4. audit.read_log
			rdEvt := ReadAuditEvent{
				OrgID: org, Ontology: "mro", Channel: "rest", Operation: "get_object",
				Actor: "alice", ObjectType: "WorkOrder", ObjectPK: "WO-" + tag,
				Sensitivity: "CONFIDENTIAL", QueryHash: "qh_" + tag, ReturnedCount: 1,
				Outcome: "ALLOWED", RecordedAt: ts,
			}
			h4 := ComputeReadLogHash(rdEvt)
			if _, err := tx.Exec(orgCtx, `
INSERT INTO audit.read_log
  (id, org_id, ontology, channel, operation, actor, actor_roles, ip_addr, object_type, object_pk, sensitivity, markings, query_hash, returned_count, sample_pks, redacted_fields, outcome, metadata, prev_hash, entry_hash, recorded_at)
VALUES ($1,$2,'mro','rest','get_object','alice',ARRAY['viewer'],'10.0.0.1','WorkOrder',$3,'CONFIDENTIAL',ARRAY['EXPORT'],$4,1,ARRAY[$3],ARRAY[]::text[],'ALLOWED','{}'::jsonb,'',$5,$6)`,
				"rd_"+org+"_"+tag, org, "WO-"+tag, "qh_"+tag, h4, ts); err != nil {
				return fmt.Errorf("seed audit.read_log: %w", err)
			}
			return nil
		}); err != nil {
			t.Fatal(err)
		}
	}

	seedDayRows(orgA, oldTS, "old")
	seedDayRows(orgA, recentTS, "recent")
	seedDayRows(orgB, oldTS, "orgb_old")

	countRows := func(org, table string, day time.Time) int64 {
		t.Helper()
		var n int64
		tsCol := "recorded_at"
		if table == TableIAMAuditLog {
			tsCol = "created_at"
		}
		err := tenant.WithReadTx(tenant.WithOrg(ctx, org), pool, func(tx pgx.Tx) error {
			return tx.QueryRow(ctx, fmt.Sprintf(`SELECT count(*) FROM %s WHERE org_id = $1 AND %s >= $2 AND %s < $3`, table, tsCol, tsCol),
				org, day, day.Add(24*time.Hour)).Scan(&n)
		})
		if err != nil {
			t.Fatalf("count %s: %v", table, err)
		}
		return n
	}

	// 1. Fail-safe: unconfigured archive_s3_prefix must fail without pruning anything.
	archiver := &Archiver{Pool: pool, Blobs: blobs, Now: func() time.Time { return now }}
	pruneTrue := true
	if _, err := archiver.RunOrgArchive(ctx, orgA, ArchiveRunOptions{Prune: &pruneTrue}); !errors.Is(err, ErrArchiveNotConfigured) {
		t.Fatalf("expected ErrArchiveNotConfigured without prefix, got %v", err)
	}
	if countRows(orgA, TableIAMAuditLog, oldDay) != 1 {
		t.Fatalf("unconfigured archive must never delete hot rows")
	}

	// Configure retention policy with archive_s3_prefix & auto_archive_enabled.
	prefix := "test-audit-cold/" + suffix
	for _, org := range []string{orgA, orgB} {
		if err := tenant.WithTx(tenant.WithOrg(ctx, org), pool, func(tx pgx.Tx) error {
			_, err := tx.Exec(ctx, `
INSERT INTO iam.audit_retention_policy (org_id, retention_days, archive_s3_prefix, auto_archive_enabled, archive_cron, prune_after_archive, read_audit_mode, updated_by)
VALUES ($1, 180, $2, true, '*/5 * * * *', true, 'sensitive', 'test')
ON CONFLICT (org_id) DO UPDATE SET
  archive_s3_prefix = EXCLUDED.archive_s3_prefix,
  auto_archive_enabled = EXCLUDED.auto_archive_enabled,
  archive_cron = EXCLUDED.archive_cron,
  prune_after_archive = EXCLUDED.prune_after_archive`, org, prefix)
			return err
		}); err != nil {
			t.Fatalf("upsert policy for %s: %v", org, err)
		}
	}

	// 2. Corrupted read-back SHA-256 MUST fail, record FAILED receipt, and leave hot DB untouched.
	corruptArchiver := &Archiver{Pool: pool, Blobs: corruptReadBackBlobs{blobs}, Now: func() time.Time { return now }}
	corruptSum, err := corruptArchiver.RunOrgArchive(ctx, orgA, ArchiveRunOptions{
		Tables: []string{TableIAMAuditLog},
		Prune:  &pruneTrue,
	})
	if err != nil {
		t.Fatalf("corrupt RunOrgArchive unexpected top-level err: %v", err)
	}
	if corruptSum.Failures == 0 || corruptSum.TotalPruned != 0 {
		t.Fatalf("expected failure and 0 pruned rows on SHA-256 mismatch, got %+v", corruptSum)
	}
	if countRows(orgA, TableIAMAuditLog, oldDay) != 1 {
		t.Fatalf("SHA-256 verification failure must NEVER prune hot DB rows")
	}

	// 3. Mode 1 (prune=false): cold backup archives all 4 tables x 2 days into Parquet + Manifest, keeping 100% hot rows.
	pruneFalse := false
	sumBackup, err := archiver.RunOrgArchive(ctx, orgA, ArchiveRunOptions{
		Prune:       &pruneFalse,
		TriggeredBy: "integration-backup",
	})
	if err != nil {
		t.Fatalf("RunOrgArchive(prune=false): %v", err)
	}
	if sumBackup.Failures != 0 {
		t.Fatalf("unexpected archive failures: %+v", sumBackup.Tables)
	}
	if sumBackup.TotalArchived != 8 || sumBackup.TotalPruned != 0 || len(sumBackup.Receipts) != 8 {
		t.Fatalf("expected 8 archived rows/receipts and 0 pruned, got archived=%d pruned=%d receipts=%d",
			sumBackup.TotalArchived, sumBackup.TotalPruned, len(sumBackup.Receipts))
	}
	for _, r := range sumBackup.Receipts {
		s3CleanupKeys = append(s3CleanupKeys, r.ParquetKey, r.ManifestKey)
		if r.Status != ArchiveStatusArchived || !r.ChainVerified || r.ParquetSHA256 == "" {
			t.Fatalf("unexpected receipt state: %+v", r)
		}
		// Read back Parquet + Manifest from S3 and decode Parquet rows to verify format validity.
		mBytes, err := blobs.GetObject(ctx, r.ManifestKey, 1<<20)
		if err != nil {
			t.Fatalf("read manifest %s: %v", r.ManifestKey, err)
		}
		var man ArchiveManifest
		if err := json.Unmarshal(mBytes, &man); err != nil {
			t.Fatalf("parse manifest %s: %v", r.ManifestKey, err)
		}
		if man.ParquetSHA256 != r.ParquetSHA256 || !man.ChainVerified || man.RowCount != 1 {
			t.Fatalf("manifest mismatch: %+v vs receipt %+v", man, r)
		}
		pBytes, err := blobs.GetObject(ctx, r.ParquetKey, 4<<20)
		if err != nil {
			t.Fatalf("read parquet %s: %v", r.ParquetKey, err)
		}
		if sha256Hex(pBytes) != r.ParquetSHA256 {
			t.Fatalf("parquet sha256 mismatch for %s", r.ParquetKey)
		}
		if r.TableName == TableIAMAuditLog {
			rows, err := parquet.Read[iamAuditParquetRow](bytes.NewReader(pBytes), int64(len(pBytes)))
			if err != nil || len(rows) != 1 || rows[0].ActorID != "alice" {
				t.Fatalf("decode iam parquet: rows=%+v err=%v", rows, err)
			}
		}
	}
	// Verify hot DB still has every single row after prune=false.
	for _, tbl := range AllAuditTables {
		if countRows(orgA, tbl, oldDay) != 1 || countRows(orgA, tbl, recentDay) != 1 {
			t.Fatalf("prune=false must preserve all hot rows in %s", tbl)
		}
	}

	// Idempotency check: second prune=false run exports 0 new days.
	sumIdem, err := archiver.RunOrgArchive(ctx, orgA, ArchiveRunOptions{Prune: &pruneFalse})
	if err != nil || sumIdem.TotalArchived != 0 || len(sumIdem.Receipts) != 0 {
		t.Fatalf("expected idempotent 0-op rerun, got %+v err=%v", sumIdem, err)
	}

	// 4. Mode 2 (prune=true): re-verifies S3 SHA-256 and prunes ONLY the 200d-old rows, leaving 2d-old rows intact!
	sumPrune, err := archiver.RunOrgArchive(ctx, orgA, ArchiveRunOptions{
		Prune:       &pruneTrue,
		TriggeredBy: "integration-prune",
	})
	if err != nil {
		t.Fatalf("RunOrgArchive(prune=true): %v", err)
	}
	if sumPrune.Failures != 0 || sumPrune.TotalPruned != 4 {
		t.Fatalf("expected 4 pruned rows (1 per table for >180d day) and 0 failures, got pruned=%d failures=%d tables=%+v",
			sumPrune.TotalPruned, sumPrune.Failures, sumPrune.Tables)
	}
	for _, tbl := range AllAuditTables {
		if gotOld := countRows(orgA, tbl, oldDay); gotOld != 0 {
			t.Fatalf("expected 0 remaining >180d rows in %s, got %d", tbl, gotOld)
		}
		if gotRecent := countRows(orgA, tbl, recentDay); gotRecent != 1 {
			t.Fatalf("expected 1 remaining <180d row in %s (protected by statutory floor), got %d", tbl, gotRecent)
		}
	}

	// Verify PURGE_ANCHOR rows were appended to ledgers.
	var secretAnchors int
	if err := tenant.WithReadTx(tenant.WithOrg(ctx, orgA), pool, func(tx pgx.Tx) error {
		return tx.QueryRow(ctx, `SELECT count(*) FROM oms.secret_audit WHERE org_id = $1 AND action = 'PURGE_ANCHOR'`, orgA).Scan(&secretAnchors)
	}); err != nil || secretAnchors < 1 {
		t.Fatalf("expected PURGE_ANCHOR in oms.secret_audit, got %d err=%v", secretAnchors, err)
	}

	// Verify DB immutability trigger still blocks direct pruning of <180d rows even with app.audit_purge_authorized='true'.
	errRecentDel := tenant.WithTx(tenant.WithOrg(ctx, orgA), pool, func(tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, `SET LOCAL app.audit_purge_authorized = 'true'`); err != nil {
			return err
		}
		_, err := tx.Exec(ctx, `DELETE FROM oms.secret_audit WHERE org_id = $1 AND recorded_at >= $2`, orgA, recentDay)
		return err
	})
	if errRecentDel == nil || !strings.Contains(errRecentDel.Error(), "AUDIT_RETENTION_LOCKED") {
		t.Fatalf("expected AUDIT_RETENTION_LOCKED on <180d delete, got %v", errRecentDel)
	}

	// 5. Cron scheduler RunTick archives & prunes orgB automatically.
	sched := &ArchiveScheduler{
		Archiver: archiver,
		ListOrgs: func(_ context.Context) ([]string, error) { return []string{orgB}, nil },
	}
	if err := sched.RunTick(ctx, now.Add(-10*time.Minute), now); err != nil {
		t.Fatalf("ArchiveScheduler.RunTick(orgB): %v", err)
	}
	if countRows(orgB, TableIAMAuditLog, oldDay) != 0 {
		t.Fatalf("expected scheduler to archive and prune orgB >180d rows")
	}
	orgBReceipts, err := archiver.ListReceipts(ctx, ArchiveReceiptFilter{OrgID: orgB})
	if err != nil || len(orgBReceipts) != 4 {
		t.Fatalf("expected 4 receipts for orgB, got %d err=%v", len(orgBReceipts), err)
	}
	for _, r := range orgBReceipts {
		s3CleanupKeys = append(s3CleanupKeys, r.ParquetKey, r.ManifestKey)
	}

	// 6. Strict PG 19 RLS isolation: orgB cannot see or download orgA's receipts, and presign works for owner.
	strictCtx := tenant.WithStrictRLS(ctx, true)
	orgAReceipts, err := archiver.ListReceipts(strictCtx, ArchiveReceiptFilter{OrgID: orgA, Status: ArchiveStatusPruned})
	if err != nil || len(orgAReceipts) != 4 {
		t.Fatalf("strict RLS list orgA PRUNED receipts: got %d err=%v", len(orgAReceipts), err)
	}
	if _, err := archiver.GetReceipt(strictCtx, orgB, orgAReceipts[0].ID); !errors.Is(err, ErrArchiveReceiptNotFound) {
		t.Fatalf("strict RLS violation: orgB accessed orgA receipt %s (err=%v)", orgAReceipts[0].ID, err)
	}
	dl, err := archiver.PresignReceiptDownload(strictCtx, orgA, orgAReceipts[0].ID, "parquet", 10*time.Minute)
	if err != nil || dl.DownloadURL == "" || dl.SHA256 != orgAReceipts[0].ParquetSHA256 {
		t.Fatalf("PresignReceiptDownload failed: dl=%+v err=%v", dl, err)
	}
}
