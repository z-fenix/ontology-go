//go:build integration

package query

import (
	"context"
	"errors"
	"os"
	"slices"
	"strconv"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/acme/ontology/internal/tenant"
)

func TestIntegrationDossierDeliveryIsStoredOnceAndExpires(t *testing.T) {
	dsn := os.Getenv("ONTO_TEST_DSN")
	if dsn == "" {
		t.Skip("ONTO_TEST_DSN not set")
	}
	pool, err := pgxpool.New(context.Background(), dsn)
	if err != nil {
		t.Fatalf("pgxpool.New: %v", err)
	}
	defer pool.Close()
	store := &PGObjectSetStore{DB: pool}
	suffix := strconv.FormatInt(time.Now().UnixNano(), 36)
	in := func(org string) context.Context {
		return tenant.WithStrictRLS(tenant.WithOrg(context.Background(), org+suffix), true)
	}
	ctx, other := in("org_deliver_a_"), in("org_deliver_b_")

	now := time.Now().UTC().Truncate(time.Microsecond)
	report := LiveReport{
		ID: newLiveReportID(), OrgID: tenant.OrgFrom(ctx), Ontology: "mro", Title: "Dossier", Visibility: SavedVisibilityOrg,
		Sections:  []LiveReportSection{{ID: "s1", Kind: "markdown", Title: "Text", Markdown: "x"}},
		CreatedBy: "alice", UpdatedBy: "alice", CreatedAt: now, UpdatedAt: now,
	}
	if err := store.CreateLiveReport(ctx, report, nil); err != nil {
		t.Fatalf("CreateLiveReport: %v", err)
	}
	defer func() { _, _ = store.DeleteLiveReport(ctx, "mro", report.ID) }()

	job := LiveReportDossierJob{
		ID: newDossierJobID(), OrgID: report.OrgID, Ontology: "mro", ReportID: report.ID, Mode: "PER_RECIPIENT", TargetType: "Aircraft",
		ObjectCount: 1, WatermarkDigest: "d1", Justification: "Nightly incident dossier", Status: "COMPLETED", RequestedBy: "automate:nightly", CreatedAt: now,
	}
	snapshots := func() []LiveReportSnapshot {
		var out []LiveReportSnapshot
		for _, user := range []string{"alice", "bob"} {
			id := newReportSnapID()
			out = append(out, LiveReportSnapshot{
				ID: id, OrgID: report.OrgID, DossierJobID: job.ID, ReportID: report.ID, Ontology: "mro", RecipientID: user, Filename: "d.pdf",
				S3Key: "reports/" + id + ".pdf", WatermarkText: "recipient=" + user, SHA256: "x", SizeBytes: 1, RenderedAt: now, ExpiresAt: now.Add(time.Hour),
			})
		}
		return out
	}

	// The same step runs in two replicas at once: one of them stores its files, the other one nothing.
	var wg sync.WaitGroup
	created, errs := make([]bool, 4), make([]error, 4)
	for i := range created {
		wg.Add(1)
		go func() {
			defer wg.Done()
			created[i], errs[i] = store.CreateDossierDelivery(ctx, job, snapshots())
		}()
	}
	wg.Wait()
	wins := 0
	for _, c := range created {
		if c {
			wins++
		}
	}
	if err := errors.Join(errs...); err != nil || wins != 1 {
		t.Fatalf("%d requests stored the delivery, error %v; want one", wins, err)
	}
	got, snaps, err := store.GetDossierDelivery(ctx, "mro", job.ID)
	if err != nil || got == nil || got.Mode != "PER_RECIPIENT" || len(snaps) != 2 || snaps[0].RecipientID != "alice" || snaps[0].DossierJobID != job.ID || snaps[0].SubscriptionID != "" {
		t.Fatalf("delivery %+v with %+v, error %v", got, snaps, err)
	}
	if list, err := store.ListReportSnapshots(ctx, "mro", report.ID, "bob"); err != nil || len(list) != 1 || list[0].ID != snaps[1].ID {
		t.Errorf("snapshots of bob %+v, error %v", list, err)
	}
	if got, snaps, err := store.GetDossierDelivery(other, "mro", job.ID); err != nil || got != nil || len(snaps) != 0 {
		t.Errorf("another organization reads the delivery: %+v %+v, error %v", got, snaps, err)
	}

	// A delivery whose snapshot cannot be stored leaves no job behind.
	broken := job
	broken.ID = newDossierJobID()
	orphan := snapshots()[:1]
	orphan[0].DossierJobID, orphan[0].SubscriptionID = "", ""
	if ok, err := store.CreateDossierDelivery(ctx, broken, orphan); err == nil || ok {
		t.Error("a snapshot that belongs to nothing was stored")
	}
	if got, _, err := store.GetDossierDelivery(ctx, "mro", broken.ID); err != nil || got != nil {
		t.Errorf("job %+v of a failed delivery, error %v", got, err)
	}

	sub := LiveReportSubscription{
		ID: newReportSubID(), OrgID: report.OrgID, ReportID: report.ID, Ontology: "mro", Name: "Weekly", CronExpr: "0 8 * * 1", Timezone: "UTC",
		RecipientUsers: []string{"alice"}, SnapshotTTLHours: 1, CreatedBy: "alice", CreatedAt: now, UpdatedAt: now,
	}
	if err := store.CreateReportSubscription(ctx, sub); err != nil {
		t.Fatalf("CreateReportSubscription: %v", err)
	}
	sent := snapshots()[:1]
	sent[0].DossierJobID, sent[0].SubscriptionID = "", sub.ID
	if err := store.CreateReportSnapshot(ctx, sent[0]); err != nil {
		t.Fatalf("CreateReportSnapshot: %v", err)
	}
	if all, err := store.ReportSnapshotKeys(ctx, "mro", report.ID, ""); err != nil || len(all) != 3 {
		t.Errorf("files of the report %q, error %v; want 3", all, err)
	}
	if keys, err := store.ReportSnapshotKeys(other, "mro", report.ID, ""); err != nil || len(keys) != 0 {
		t.Errorf("another organization sees the files %q, error %v", keys, err)
	}
	if keys, err := store.DeleteReportSubscription(ctx, "mro", report.ID, sub.ID); err != nil || !slices.Equal(keys, []string{sent[0].S3Key}) {
		t.Errorf("files of the deleted subscription %q, error %v; want %q", keys, err, sent[0].S3Key)
	}

	expired, err := store.DeleteExpiredReportSnapshots(ctx, now.Add(2*time.Hour), 100)
	if err != nil || len(expired) != 2 || expired[0].S3Key == "" || expired[0].DossierJobID != job.ID {
		t.Errorf("expired snapshots %+v, error %v; want both with their keys", expired, err)
	}

	next, files := job, snapshots()
	next.ID = newDossierJobID()
	for i := range files {
		files[i].DossierJobID = next.ID
	}
	if ok, err := store.CreateDossierDelivery(ctx, next, files); err != nil || !ok {
		t.Fatalf("CreateDossierDelivery: %v, error %v", ok, err)
	}
	if keys, err := store.DeleteLiveReport(other, "mro", report.ID); err == nil || len(keys) != 0 {
		t.Errorf("another organization deletes the report: files %q, error %v", keys, err)
	}
	keys, err := store.DeleteLiveReport(ctx, "mro", report.ID)
	slices.Sort(keys)
	want := []string{files[0].S3Key, files[1].S3Key}
	slices.Sort(want)
	if err != nil || !slices.Equal(keys, want) {
		t.Errorf("files of the deleted report %q, error %v; want %q", keys, err, want)
	}
}
