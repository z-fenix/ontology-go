package query

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/acme/ontology/internal/attachment"
	"github.com/acme/ontology/internal/audit"
	"github.com/acme/ontology/internal/auth"
	"github.com/acme/ontology/internal/notify"
	"github.com/acme/ontology/internal/objstore"
	"github.com/acme/ontology/internal/platform/apperr"
	"github.com/acme/ontology/internal/spec"
	"github.com/acme/ontology/internal/tenant"
)

// countingBlobs knows which objects are stored.
type countingBlobs struct {
	*attachment.MemBlobStorage
	mu        sync.Mutex
	keys      map[string]bool
	puts      int
	beforePut func(context.Context) error
	deleteErr error
}

func (b *countingBlobs) PutObject(ctx context.Context, key, contentType string, data []byte) error {
	if b.beforePut != nil {
		if err := b.beforePut(ctx); err != nil {
			return err
		}
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	b.keys[key] = true
	b.puts++
	return b.MemBlobStorage.PutObject(ctx, key, contentType, data)
}

func (b *countingBlobs) DeleteObject(ctx context.Context, key string) error {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.deleteErr != nil {
		return b.deleteErr
	}
	delete(b.keys, key)
	return b.MemBlobStorage.DeleteObject(ctx, key)
}

type dossierDeliveryFixture struct {
	svc     *Service
	ctx     context.Context
	blobs   *countingBlobs
	inbox   *notify.MemStore
	audit   *audit.MemoryReadAuditStore
	report  *LiveReport
	nightly Caller
}

// newDossierDelivery has a report about an aircraft that alice may read completely and bob without its budget. carol
// may not read the report's private twin, and dave is no active user.
func newDossierDelivery(t *testing.T) *dossierDeliveryFixture {
	t.Helper()
	svc, readAudit := newDossierTestService()
	f := &dossierDeliveryFixture{
		svc: svc, audit: readAudit, inbox: notify.NewMemStore(),
		ctx:     tenant.WithOrg(context.Background(), "default"),
		blobs:   &countingBlobs{MemBlobStorage: attachment.NewMemBlobStorage("http://s3.local/reports"), keys: map[string]bool{}},
		nightly: Caller{ID: auth.AutomationIDPrefix + "nightly", OrgID: "default", Kind: auth.KindService},
	}
	svc.ReportBlobs = f.blobs
	svc.Notify = notify.NewService(f.inbox, nil, nil, nil)
	svc.RecipientAuth = &StaticRecipientAuthResolver{UsersByID: map[string]RecipientAuthProfile{
		"alice":    {UserID: "alice", Groups: []string{"admins"}, Clearance: string(spec.SensRestricted)},
		"alice-id": {UserID: "alice", Groups: []string{"admins"}, Clearance: string(spec.SensRestricted)},
		"bob":      {UserID: "bob", Groups: []string{"ops"}, Clearance: string(spec.SensInternal)},
		"carol":    {UserID: "carol", Groups: []string{"guests"}, Clearance: string(spec.SensInternal)},
	}}
	var err error
	f.report, err = svc.CreateLiveReport(f.ctx, reportParamCaller, CreateLiveReportRequest{
		Title:      "Dossier {{params.aircraft.tailNumber}}",
		Visibility: SavedVisibilityShared,
		Shares: []LiveReportShare{
			{PrincipalKind: SharePrincipalUser, PrincipalID: f.nightly.ID, Role: ShareRoleViewer},
			{PrincipalKind: SharePrincipalGroup, PrincipalID: "admins", Role: ShareRoleViewer},
			{PrincipalKind: SharePrincipalGroup, PrincipalID: "ops", Role: ShareRoleViewer},
		},
		Parameters: []LiveReportParameter{{Name: "aircraft", Kind: "objectRef", ObjectType: "Aircraft", Required: true}},
		Sections:   []LiveReportSection{{ID: "text", Kind: "markdown", Title: "Budget", Markdown: "{{params.aircraft.secretBudget}}"}},
	})
	if err != nil {
		t.Fatalf("CreateLiveReport: %v", err)
	}
	return f
}

func (f *dossierDeliveryFixture) request(recipients ...string) DossierDeliveryRequest {
	return DossierDeliveryRequest{ObjectPK: "B-1001", Recipients: recipients, Justification: "Nightly incident dossier", DeliveryKey: "event:7"}
}

func (f *dossierDeliveryFixture) messages(t *testing.T, user string) []notify.InboxItem {
	t.Helper()
	items, _, err := f.inbox.ListInbox(f.ctx, user, notify.InboxFilter{Limit: 10})
	if err != nil {
		t.Fatalf("inbox of %s: %v", user, err)
	}
	return items
}

func TestDossierDeliveryGivesEachRecipientTheirOwnFile(t *testing.T) {
	f := newDossierDelivery(t)
	out, err := f.svc.DeliverReportDossiers(f.ctx, f.nightly, f.report.ID, f.request("alice", "bob", "carol", "dave", "alice-id"))
	if err != nil {
		t.Fatalf("deliver: %v", err)
	}
	byUser := map[string]DeliveredDossier{}
	for _, sn := range out.Snapshots {
		byUser[sn.RecipientID] = sn
	}
	if len(out.Snapshots) != 2 || byUser["alice"].SnapshotID == "" || byUser["bob"].SnapshotID == "" {
		t.Fatalf("snapshots %+v, want one for alice and one for bob", out.Snapshots)
	}
	want := []SkippedDossierRecipient{{"carol", "REPORT_NOT_FOUND"}, {"dave", "RECIPIENT_NOT_ACTIVE"}}
	if !slices.Equal(out.SkippedRecipients, want) {
		t.Errorf("skipped %+v, want %+v", out.SkippedRecipients, want)
	}

	// Rendered with the rights of the recipient, not of the automation: only bob's copy lacks the budget.
	reads, err := f.audit.ListReads(f.ctx, audit.ReadAuditFilter{Operation: "DELIVER_REPORT_DOSSIER", Limit: 10})
	if err != nil || len(reads) != 2 {
		t.Fatalf("%d audit records, error %v; want 2", len(reads), err)
	}
	for _, r := range reads {
		if redacted := slices.Contains(r.RedactedFields, "Aircraft.secretBudget"); redacted != (r.Actor == "bob") {
			t.Errorf("redacted fields of %s: %v", r.Actor, r.RedactedFields)
		}
	}

	for _, user := range []string{"alice", "bob"} {
		caller := Caller{ID: user, OrgID: "default", Kind: "USER"}
		list, err := f.svc.ListMyReportSnapshots(f.ctx, caller, f.report.ID)
		if err != nil || len(list) != 1 || list[0].DossierJobID != out.DossierJobID {
			t.Fatalf("snapshots of %s: %+v, error %v", user, list, err)
		}
		snap, pdf, err := f.svc.DownloadReportSnapshot(f.ctx, caller, list[0].ID)
		if err != nil || !bytes.HasPrefix(pdf, []byte("%PDF-")) || !strings.Contains(snap.WatermarkText, "recipient="+user) {
			t.Errorf("download by %s: %v", user, err)
		}
		if msgs := f.messages(t, user); len(msgs) != 1 || !strings.Contains(msgs[0].DeepLink, list[0].ID) || !strings.Contains(msgs[0].Title, "Dossier B-1001") {
			t.Errorf("messages to %s: %+v", user, msgs)
		}
	}
	if _, _, err := f.svc.DownloadReportSnapshot(f.ctx, Caller{ID: "bob", OrgID: "default"}, byUser["alice"].SnapshotID); err == nil {
		t.Error("bob can download the file of alice")
	}
	jobs, err := f.svc.ListLiveReportDossierJobs(f.ctx, reportParamCaller, f.report.ID, 10)
	if err != nil || len(jobs) != 1 || jobs[0].Mode != "PER_RECIPIENT" || jobs[0].RequestedBy != f.nightly.ID {
		t.Errorf("jobs %+v, error %v", jobs, err)
	}

	// The same step runs again, for example because its first answer got lost.
	again, err := f.svc.DeliverReportDossiers(f.ctx, f.nightly, f.report.ID, f.request("alice", "bob"))
	if err != nil || !again.Repeated || again.DossierJobID != out.DossierJobID || len(again.Snapshots) != 2 {
		t.Errorf("repeated request: %+v, error %v; want the dossiers of the first one", again, err)
	}
	// One trigger can run the step for several objects, and each of them has dossiers of its own.
	other := f.request("alice")
	other.ObjectPK = "B-1002"
	if got, err := f.svc.DeliverReportDossiers(f.ctx, f.nightly, f.report.ID, other); err != nil || got.Repeated || got.DossierJobID == out.DossierJobID {
		t.Errorf("another object with the same key: %+v, error %v; want a delivery of its own", got, err)
	}
	if len(f.blobs.keys) != 3 || len(f.messages(t, "alice")) != 2 {
		t.Errorf("after the repeated request and the other object: %d files, %d messages to alice; want 3 and 2", len(f.blobs.keys), len(f.messages(t, "alice")))
	}
}

func TestDossierDeliveryRefusals(t *testing.T) {
	for name, tc := range map[string]struct {
		change func(*dossierDeliveryFixture, *DossierDeliveryRequest)
		status int
		code   string
	}{
		"no justification for sensitive data": {func(_ *dossierDeliveryFixture, r *DossierDeliveryRequest) { r.Justification = "" }, http.StatusPreconditionRequired, "EXPORT_JUSTIFICATION_REQUIRED"},
		"nobody may read it":                  {func(_ *dossierDeliveryFixture, r *DossierDeliveryRequest) { r.Recipients = []string{"carol", "dave"} }, http.StatusUnprocessableEntity, "DOSSIER_NO_RECIPIENTS"},
		"unknown object":                      {func(_ *dossierDeliveryFixture, r *DossierDeliveryRequest) { r.ObjectPK = "B-9999" }, http.StatusUnprocessableEntity, "DOSSIER_NO_RECIPIENTS"},
		"no recipients":                       {func(_ *dossierDeliveryFixture, r *DossierDeliveryRequest) { r.Recipients = []string{" "} }, http.StatusBadRequest, "INVALID_DOSSIER_REQUEST"},
		"no object":                           {func(_ *dossierDeliveryFixture, r *DossierDeliveryRequest) { r.ObjectPK = "" }, http.StatusBadRequest, "INVALID_DOSSIER_REQUEST"},
		"no object storage":                   {func(f *dossierDeliveryFixture, _ *DossierDeliveryRequest) { f.svc.ReportBlobs = nil }, http.StatusServiceUnavailable, "STORAGE_UNAVAILABLE"},
		"a person":                            {func(f *dossierDeliveryFixture, _ *DossierDeliveryRequest) { f.nightly = reportParamCaller }, http.StatusForbidden, "PERMISSION_DENIED"},
		"another service":                     {func(f *dossierDeliveryFixture, _ *DossierDeliveryRequest) { f.nightly.ID = "client:billing" }, http.StatusForbidden, "PERMISSION_DENIED"},
		"an automation without the report":    {func(f *dossierDeliveryFixture, _ *DossierDeliveryRequest) { f.nightly.ID = "automate:other" }, http.StatusNotFound, "REPORT_NOT_FOUND"},
	} {
		t.Run(name, func(t *testing.T) {
			f := newDossierDelivery(t)
			req := f.request("alice", "bob")
			tc.change(f, &req)
			_, err := f.svc.DeliverReportDossiers(f.ctx, f.nightly, f.report.ID, req)
			if ae := apperr.As(err); ae == nil || ae.HTTPStatus != tc.status || ae.Code != tc.code {
				t.Fatalf("error %v, want %d %s", err, tc.status, tc.code)
			}
			jobs, _ := f.svc.ListLiveReportDossierJobs(f.ctx, reportParamCaller, f.report.ID, 10)
			if len(f.blobs.keys) != 0 || len(jobs) != 0 || len(f.messages(t, "alice")) != 0 {
				t.Errorf("%d files, %d jobs, %d messages to alice; want none", len(f.blobs.keys), len(jobs), len(f.messages(t, "alice")))
			}
		})
	}
}

func TestDossierDeliveryEndpoint(t *testing.T) {
	f := newDossierDelivery(t)
	h := &Handler{Service: f.svc, Ontology: "mro", AllowAnyOntology: true, Auth: staticTestAuth{p: auth.Principal{ID: f.nightly.ID, OrgID: "default", Kind: auth.KindService}}}
	router := h.Routes()
	for i, want := range []int{http.StatusCreated, http.StatusOK} { // the second one is a repetition
		rr := httptest.NewRecorder()
		router.ServeHTTP(rr, httptest.NewRequest(http.MethodPost, "/api/v1/ontologies/mro/reports/"+f.report.ID+"/dossier-deliveries",
			strings.NewReader(`{"objectPk":"B-1001","recipients":["alice"],"justification":"Nightly incident dossier","deliveryKey":"event:7"}`)))
		if rr.Code != want || !strings.Contains(rr.Body.String(), `"recipientId":"alice"`) {
			t.Fatalf("request %d: status %d, want %d; body %s", i+1, rr.Code, want, rr.Body.String())
		}
	}
}

func TestRecipientsAreReadWithTheirOwnMarkings(t *testing.T) {
	// The caller who starts the rendering may see marked rows, the recipient may not.
	ctx := callerCtx(context.Background(), Caller{ID: "editor", OrgID: "default", Markings: []string{"CLASSIFICATION:SECRET"}})
	recCtx, recipient := recipientContext(ctx, "mro", RecipientAuthProfile{UserID: "bob"})
	if marks, enforced := objstore.CallerMarkingsFrom(recCtx); !enforced || len(marks) != 0 || len(recipient.Markings) != 0 {
		t.Errorf("bob is read with the markings %v (enforced: %v), want none", marks, enforced)
	}
	if marks, _ := objstore.CallerMarkingsFrom(callerCtx(recCtx, recipient)); len(marks) != 0 {
		t.Errorf("markings %v come back when a service method takes the context", marks)
	}
}

func TestDossierDeliveryTellsTheAutomationNoReportData(t *testing.T) {
	f := newDossierDelivery(t)
	title := "Budget {{params.aircraft.secretBudget}}"
	if _, err := f.svc.UpdateLiveReport(f.ctx, reportParamCaller, f.report.ID, UpdateLiveReportRequest{Title: &title}); err != nil {
		t.Fatalf("UpdateLiveReport: %v", err)
	}
	req := f.request("alice")
	req.Justification = ""
	_, err := f.svc.DeliverReportDossiers(f.ctx, f.nightly, f.report.ID, req)
	ae := apperr.As(err)
	if ae == nil || ae.Code != "EXPORT_JUSTIFICATION_REQUIRED" {
		t.Fatalf("error %v, want EXPORT_JUSTIFICATION_REQUIRED", err)
	}
	if strings.Contains(ae.Message, "990000") || !strings.Contains(ae.Message, f.report.ID) {
		t.Errorf("message %q, want the ID of the report and nothing that only alice may see", ae.Message)
	}
	for _, want := range []string{"first answer", "repeated answer"} {
		out, err := f.svc.DeliverReportDossiers(f.ctx, f.nightly, f.report.ID, f.request("alice"))
		if err != nil || len(out.Snapshots) != 1 {
			t.Fatalf("%s: %+v, error %v", want, out, err)
		}
		if raw, _ := json.Marshal(out); strings.Contains(string(raw), "990000") || strings.Contains(string(raw), "reports/") {
			t.Errorf("the %s shows data of the report or where the file is: %s", want, raw)
		}
	}
	if own := f.messages(t, "alice"); len(own) != 1 || !strings.Contains(own[0].Title, "990000") {
		t.Errorf("alice is told %+v, want the title with the budget she may see", own)
	}
}

func TestDossierDeliverySurvivesALostConnection(t *testing.T) {
	f := newDossierDelivery(t)
	ctx, hangUp := context.WithCancel(f.ctx)
	f.blobs.beforePut = func(ctx context.Context) error {
		hangUp()
		return ctx.Err()
	}
	if _, err := f.svc.DeliverReportDossiers(ctx, f.nightly, f.report.ID, f.request("alice", "bob")); err != nil {
		t.Fatalf("the caller hung up, and nothing was delivered: %v", err)
	}
	again, err := f.svc.DeliverReportDossiers(f.ctx, f.nightly, f.report.ID, f.request("alice", "bob"))
	if err != nil || !again.Repeated || len(again.Snapshots) != 2 || f.blobs.puts != 2 {
		t.Errorf("repeated request: %+v, error %v, %d files made; want the two of the first request", again, err, f.blobs.puts)
	}
}

func TestDossierDeliveryWorksOnRecipientsTogetherAndOnceForAKey(t *testing.T) {
	f := newDossierDelivery(t)
	both, second := make(chan struct{}), make(chan struct{})
	var mu sync.Mutex
	waiting := 0
	f.blobs.beforePut = func(context.Context) error {
		mu.Lock()
		if waiting++; waiting == 2 {
			close(both)
		}
		mu.Unlock()
		select {
		case <-both:
		case <-time.After(5 * time.Second):
			return errors.New("the recipients are served one after the other")
		}
		<-second
		return nil
	}
	var wg sync.WaitGroup
	outs, errs := make([]*DossierDelivery, 2), make([]error, 2)
	deliver := func(i int) {
		defer wg.Done()
		outs[i], errs[i] = f.svc.DeliverReportDossiers(f.ctx, f.nightly, f.report.ID, f.request("alice", "bob"))
	}
	wg.Add(2)
	go deliver(0)
	select {
	case <-both:
	case <-time.After(6 * time.Second):
	}
	go deliver(1) // the caller gave up waiting and asks again while the first request still runs
	time.Sleep(50 * time.Millisecond)
	close(second)
	wg.Wait()
	if err := errors.Join(errs...); err != nil {
		t.Fatal(err)
	}
	if outs[0].DossierJobID != outs[1].DossierJobID || f.blobs.puts != 2 || len(f.messages(t, "alice")) != 1 {
		t.Errorf("%d files made and %d messages to alice, want 2 and 1", f.blobs.puts, len(f.messages(t, "alice")))
	}
}

func TestDeletingAReportOrSubscriptionDeletesItsFiles(t *testing.T) {
	for name, tc := range map[string]struct {
		remove    func(f *dossierDeliveryFixture, subID string) error
		filesLeft int
	}{
		"report": {func(f *dossierDeliveryFixture, _ string) error {
			return f.svc.DeleteLiveReport(f.ctx, reportParamCaller, f.report.ID)
		}, 0},
		"subscription": {func(f *dossierDeliveryFixture, subID string) error {
			return f.svc.DeleteLiveReportSubscription(f.ctx, reportParamCaller, f.report.ID, subID)
		}, 2},
	} {
		t.Run(name, func(t *testing.T) {
			f := newDossierDelivery(t)
			if _, err := f.svc.DeliverReportDossiers(f.ctx, f.nightly, f.report.ID, f.request("alice", "bob")); err != nil {
				t.Fatalf("deliver: %v", err)
			}
			sub, err := f.svc.CreateLiveReportSubscription(f.ctx, reportParamCaller, f.report.ID, CreateLiveReportSubscriptionRequest{
				Name: "Weekly", CronExpr: "0 8 * * 1", RecipientUsers: []string{"alice"}, Parameters: map[string]any{"aircraft": "B-1001"},
			})
			if err != nil {
				t.Fatalf("CreateLiveReportSubscription: %v", err)
			}
			if _, err := f.svc.TriggerLiveReportSubscriptionNow(f.ctx, reportParamCaller, f.report.ID, sub.ID); err != nil || len(f.blobs.keys) != 3 {
				t.Fatalf("%d files, error %v; want 3", len(f.blobs.keys), err)
			}

			// While object storage does not answer, nothing is removed: the rows are all that knows the files.
			f.blobs.deleteErr = errors.New("connection refused")
			if ae := apperr.As(tc.remove(f, sub.ID)); ae == nil || ae.HTTPStatus != http.StatusServiceUnavailable {
				t.Errorf("without object storage: error %v, want 503", ae)
			}
			if _, err := f.svc.GetLiveReport(f.ctx, reportParamCaller, f.report.ID); err != nil {
				t.Errorf("the report is gone: %v", err)
			}
			f.blobs.deleteErr = nil
			if err := tc.remove(f, sub.ID); err != nil {
				t.Fatalf("remove: %v", err)
			}
			if len(f.blobs.keys) != tc.filesLeft {
				t.Errorf("%d files left, want %d", len(f.blobs.keys), tc.filesLeft)
			}
		})
	}
}

func TestBatchDossierNeedsEveryRequiredParameter(t *testing.T) {
	svc, rpt := newTailReportService(t)
	ctx := tenant.WithOrg(context.Background(), "default")
	for name, req := range map[string]GenerateReportDossiersRequest{
		"one object":  {ObjectPK: "B-1001", Justification: "Quarterly review"},
		"two objects": {ObjectPKs: []string{"B-1001", "B-1002"}, Justification: "Quarterly review"},
	} {
		t.Run(name, func(t *testing.T) {
			_, err := svc.GenerateLiveReportDossiers(ctx, reportParamCaller, rpt.ID, req)
			wantMissingParams(t, err, "period")
		})
	}
}

func TestSnapshotLinkOpensTheReportsPage(t *testing.T) {
	link := snapshotLink(LiveReportSnapshot{ID: "rsnp_1", ReportID: "rpt_1", Ontology: "mro"})
	if link != "?page=reports&ontology=mro&reportId=rpt_1&snapshotId=rsnp_1" {
		t.Errorf("link %q does not name the page as the console expects it", link)
	}
}

func TestRepeatedDossierDeliveryAfterExpiryFails(t *testing.T) {
	f := newDossierDelivery(t)
	if _, err := f.svc.DeliverReportDossiers(f.ctx, f.nightly, f.report.ID, f.request("alice")); err != nil {
		t.Fatalf("deliver: %v", err)
	}
	if n, err := f.svc.SweepExpiredReportSnapshots(f.ctx, time.Now().Add(8*24*time.Hour), 100); err != nil || n != 1 {
		t.Fatalf("swept %d, error %v; want 1", n, err)
	}
	out, err := f.svc.DeliverReportDossiers(f.ctx, f.nightly, f.report.ID, f.request("alice"))
	if ae := apperr.As(err); out != nil || ae.HTTPStatus != http.StatusGone || ae.Code != "DOSSIER_EXPIRED" {
		t.Errorf("answer %+v, error %v; want 410 DOSSIER_EXPIRED, because alice has nothing to open", out, err)
	}
}

func TestDossierDeliverySurvivesAPanic(t *testing.T) {
	f := newDossierDelivery(t)
	f.blobs.beforePut = func(context.Context) error { panic("broken report") }
	if _, err := f.svc.DeliverReportDossiers(f.ctx, f.nightly, f.report.ID, f.request("alice", "bob")); err == nil {
		t.Error("no error")
	}
}
