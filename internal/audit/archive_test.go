package audit

import (
	"bytes"
	"testing"
	"time"

	"github.com/parquet-go/parquet-go"
)

func TestArchiveHelpersAndCronMatching(t *testing.T) {
	if err := ValidateArchiveCron("30 2 * * *"); err != nil {
		t.Fatalf("expected valid cron, got %v", err)
	}
	if err := ValidateArchiveCron("not-a-cron"); err == nil {
		t.Fatalf("expected invalid cron error")
	}

	from := time.Date(2026, 6, 10, 2, 0, 0, 0, time.UTC)
	to := time.Date(2026, 6, 10, 3, 0, 0, 0, time.UTC)
	fired, err := cronFiredBetween("30 2 * * *", from, to)
	if err != nil || !fired {
		t.Fatalf("expected cron 30 2 * * * to fire in [02:00, 03:00], fired=%v err=%v", fired, err)
	}
	notFired, err := cronFiredBetween("30 4 * * *", from, to)
	if err != nil || notFired {
		t.Fatalf("expected cron 30 4 * * * not to fire in [02:00, 03:00], fired=%v err=%v", notFired, err)
	}

	if got := cleanS3Prefix(" s3://audit-cold/prod/ "); got != "audit-cold/prod" {
		t.Fatalf("cleanS3Prefix = %q, want audit-cold/prod", got)
	}

	cutoff := time.Date(2026, 6, 10, 12, 0, 0, 0, time.UTC)
	if !isDayEligibleForPrune(time.Date(2026, 6, 9, 0, 0, 0, 0, time.UTC), cutoff) {
		t.Fatalf("day ending 2026-06-10T00:00Z should be eligible before cutoff 2026-06-10T12:00Z")
	}
	if isDayEligibleForPrune(time.Date(2026, 6, 10, 0, 0, 0, 0, time.UTC), cutoff) {
		t.Fatalf("day ending 2026-06-11T00:00Z must NOT be eligible before cutoff 2026-06-10T12:00Z")
	}

	if _, err := normalizeAuditTables([]string{"unknown.table"}); err == nil {
		t.Fatalf("expected error for unknown table")
	}
	all, err := normalizeAuditTables(nil)
	if err != nil || len(all) != 4 {
		t.Fatalf("expected 4 default audit tables, got %v err=%v", all, err)
	}
}

func TestParquetEncodeDecodeAllAuditSchemas(t *testing.T) {
	iamRows := []iamAuditParquetRow{{
		ID: 42, OrgID: "default", ActorID: "admin", Action: "user.create",
		TargetType: "user", TargetID: "u1", Outcome: "SUCCESS",
		DetailJSON: `{"role":"viewer"}`, PrevHash: "", EntryHash: "abc123",
		CreatedAtUTC: "2026-01-01T10:00:00.000000Z",
	}}
	b, err := encodeParquetRows(iamRows)
	if err != nil {
		t.Fatalf("encode iam rows: %v", err)
	}
	gotIAM, err := parquet.Read[iamAuditParquetRow](bytes.NewReader(b), int64(len(b)))
	if err != nil || len(gotIAM) != 1 || gotIAM[0].ActorID != "admin" || gotIAM[0].ID != 42 {
		t.Fatalf("decode iam rows: got=%+v err=%v", gotIAM, err)
	}

	secRows := []secretAuditParquetRow{{
		ID: 7, OrgID: "default", SecretName: "erp_db", Action: "RESOLVE",
		Actor: "oms", Consumer: "indexer", Detail: "v1", EntryHash: "sec1",
		RecordedAtUTC: "2026-01-01T10:00:00.000000Z",
	}}
	sb, err := encodeParquetRows(secRows)
	if err != nil {
		t.Fatalf("encode secret rows: %v", err)
	}
	gotSec, err := parquet.Read[secretAuditParquetRow](bytes.NewReader(sb), int64(len(sb)))
	if err != nil || len(gotSec) != 1 || gotSec[0].SecretName != "erp_db" {
		t.Fatalf("decode secret rows: got=%+v err=%v", gotSec, err)
	}

	ckRows := []checkpointEventParquetRow{{
		ID: "ckev_1", OrgID: "default", ScopeKind: "DATA_ERASURE", Actor: "admin",
		ActorRolesJSON: `["platform_admin"]`, ActionName: "erase", Justification: "GDPR ticket #9",
		Outcome: "ALLOWED", MetadataJSON: `{}`, EntryHash: "ck1",
		RecordedAtUTC: "2026-01-01T10:00:00.000000Z",
	}}
	cb, err := encodeParquetRows(ckRows)
	if err != nil {
		t.Fatalf("encode checkpoint rows: %v", err)
	}
	gotCK, err := parquet.Read[checkpointEventParquetRow](bytes.NewReader(cb), int64(len(cb)))
	if err != nil || len(gotCK) != 1 || gotCK[0].Justification != "GDPR ticket #9" {
		t.Fatalf("decode checkpoint rows: got=%+v err=%v", gotCK, err)
	}

	readRows := []readLogParquetRow{{
		ID: "rd_1", OrgID: "default", Ontology: "mro", Channel: "rest",
		Operation: "get_object", Actor: "alice", ActorRolesJSON: `["viewer"]`,
		ObjectType: "WorkOrder", ObjectPK: "WO-1", Sensitivity: "CONFIDENTIAL",
		MarkingsJSON: `["EXPORT"]`, ReturnedCount: 1, SamplePKsJSON: `["WO-1"]`,
		RedactedFieldsJSON: `[]`, Outcome: "ALLOWED", MetadataJSON: `{}`,
		EntryHash: "rd1", RecordedAtUTC: "2026-01-01T10:00:00.000000Z",
	}}
	rb, err := encodeParquetRows(readRows)
	if err != nil {
		t.Fatalf("encode read_log rows: %v", err)
	}
	gotRead, err := parquet.Read[readLogParquetRow](bytes.NewReader(rb), int64(len(rb)))
	if err != nil || len(gotRead) != 1 || gotRead[0].ObjectPK != "WO-1" || gotRead[0].ReturnedCount != 1 {
		t.Fatalf("decode read_log rows: got=%+v err=%v", gotRead, err)
	}
}
