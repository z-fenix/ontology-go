//go:build integration

package action

import (
	"context"
	"errors"
	"net/http/httptest"
	"os"
	"strconv"
	"strings"
	"testing"
	"testing/fstest"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/acme/ontology/internal/auth"
	"github.com/acme/ontology/internal/authz"
	"github.com/acme/ontology/internal/iam"
	"github.com/acme/ontology/internal/notify"
	"github.com/acme/ontology/internal/objstore"
	"github.com/acme/ontology/internal/spec"
	"github.com/acme/ontology/internal/tenant"
)

// scheduledExecution is a worker with a real database and a real iam-service, in an organization of its own.
type scheduledExecution struct {
	*testing.T
	ctx       context.Context
	pool      *pgxpool.Pool
	iam       *iam.PGStore
	iamSrv    *httptest.Server
	ont       *spec.CompiledOntology
	eng       *Engine
	store     *PGScheduledActionStore
	worker    *ScheduledActionWorker
	inbox     *notify.MemStore
	org       string
	user      string // whose account it is about
	initiator Actor
	due       time.Time // when the scheduled actions of the test are due
}

func newScheduledExecution(t *testing.T) *scheduledExecution {
	t.Helper()
	dsn := os.Getenv("ONTO_TEST_DSN")
	if dsn == "" {
		t.Skip("ONTO_TEST_DSN not set")
	}
	pool, err := pgxpool.New(t.Context(), dsn)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(pool.Close)
	run := strconv.FormatInt(time.Now().UnixNano(), 36)
	f := &scheduledExecution{T: t, pool: pool, org: "org-" + run, user: "alice-" + run, iam: iam.NewPGStore(pool), inbox: notify.NewMemStore(),
		store: &PGScheduledActionStore{DB: pool}, due: time.Now().UTC().Add(time.Hour).Truncate(time.Microsecond)}
	f.ctx = tenant.WithOrg(t.Context(), f.org)
	f.initiator = Actor{ID: f.user, OrgID: f.org, Kind: ActorUser, Groups: []string{"planners"}}

	loaded, diags := spec.LoadFS(fstest.MapFS{
		"ontology.yaml": {Data: []byte("ontology:\n  apiName: exec_" + run + "\n  displayName: Scheduled execution\n")},
		"objects/wo.yaml": {Data: []byte(`objectTypes:
  - apiName: WorkOrder
    primaryKey: id
    titleProperty: title
    properties:
      id: { type: string, required: true }
      title: { type: string, required: true }
`)},
		"actions/wo.yaml": {Data: []byte(`actionTypes:
  - apiName: createWO
    parameters:
      id: { type: string, required: true }
      title: { type: string, required: true }
    submissionCriteria:
      - expr: "'planners' in user.groups"
        message: only planners create work orders
    rules:
      - createObject:
          objectType: WorkOrder
          set: { id: "{{id}}", title: "{{title}}" }
  - apiName: createApprovedWO
    parameters:
      id: { type: string, required: true }
      title: { type: string, required: true }
    approval:
      stages:
        - name: lead-review
          approverGroups: ["approvers"]
          minApprovals: 1
    rules:
      - createObject:
          objectType: WorkOrder
          set: { id: "{{id}}", title: "{{title}}" }
`)}}, ".")
	ont, compiled := spec.Compile(loaded)
	if diags = append(diags, compiled...); diags.HasErrors(false) {
		t.Fatal(diags)
	}
	ont.Version = 1
	f.ont = ont
	ddl, err := objstore.PlanDDL(nil, ont)
	if err != nil {
		t.Fatal(err)
	}
	for _, stmt := range ddl {
		f.exec(stmt)
	}

	// The signing keys in the database belong to the whole deployment, so all tests on it need the same master key.
	box, err := iam.NewSecretBox([]byte("0123456789abcdef0123456789abcdef"))
	if err != nil {
		t.Fatal(err)
	}
	svc, err := iam.NewService(t.Context(), f.iam, box, nil, "http://iam.test", nil)
	if err != nil {
		t.Fatal(err)
	}
	svc.ServiceToken = "service-" + run
	f.iamSrv = httptest.NewServer(iam.NewHandler(svc).Routes())
	t.Cleanup(f.iamSrv.Close)
	t.Cleanup(func() {
		for _, table := range []string{"iam.user_group WHERE user_id IN (SELECT id FROM iam.user WHERE org_id = $1)", "iam.user WHERE org_id = $1",
			"iam.group WHERE org_id = $1", "iam.organization WHERE id = $1", "edits.scheduled_action WHERE org_id = $1",
			"edits.approval_request WHERE org_id = $1"} {
			_, _ = pool.Exec(context.Background(), "DELETE FROM "+table, f.org)
		}
	})
	f.must(f.iam.UpsertOrganization(t.Context(), &iam.Organization{ID: f.org, Name: f.org, DisplayName: f.org}))
	f.must(f.iam.UpsertGroup(t.Context(), &iam.Group{ID: "g-" + run, OrgID: f.org, Name: "planners", DisplayName: "Planners", Path: "/planners", Clearance: "INTERNAL"}))
	f.account(iam.UserStatusActive, "planners")

	store := objstore.New(pool)
	f.eng = &Engine{Ontologies: staticOntForSched{ont: ont}, Objects: store, Authz: authz.AllowAll{},
		Committer: NewPGCommitter(pool, store), Approvals: &PGApprovalStore{DB: pool}, ScheduledActions: f.store,
		Notify: notify.NewService(f.inbox, nil, nil, nil)}
	f.worker = &ScheduledActionWorker{Engine: f.eng, Ontology: ont.APIName, Now: func() time.Time { return f.due },
		Requester: PresentRequester(&auth.RequesterTokens{IAMURL: f.iamSrv.URL, ServiceToken: svc.ServiceToken, HTTP: f.iamSrv.Client()})}
	return f
}

func (f *scheduledExecution) must(err error) {
	f.Helper()
	if err != nil {
		f.Fatal(err)
	}
}

func (f *scheduledExecution) exec(sql string, args ...any) {
	f.Helper()
	_, err := f.pool.Exec(f.ctx, sql, args...)
	f.must(err)
}

// account sets the present state of the initiator's account.
func (f *scheduledExecution) account(status string, groups ...string) {
	f.Helper()
	id := "u-" + strings.TrimPrefix(f.org, "org-")
	f.must(f.iam.UpsertUser(f.ctx, &iam.User{ID: id, OrgID: f.org, Username: f.user, Status: status}))
	var ids []string
	if len(groups) > 0 {
		ids = []string{"g-" + strings.TrimPrefix(f.org, "org-")}
	}
	f.must(f.iam.SetUserGroups(f.ctx, id, ids))
}

// schedule has the initiator, a planner at this time, schedule the creation of a work order.
func (f *scheduledExecution) schedule(pk string) string {
	f.Helper()
	res, err := f.eng.Apply(f.ctx, ApplyRequest{ActionType: "createWO", Actor: f.initiator, ScheduledAt: &f.due,
		Parameters: map[string]any{"id": pk, "title": "Inspect"}})
	if err != nil || res.Status != StatusScheduled {
		f.Fatalf("schedule %s: %+v, %v", pk, res, err)
	}
	return res.ScheduledActionID
}

func (f *scheduledExecution) process(want int) {
	f.Helper()
	if n, err := f.worker.ProcessDueOnce(f.ctx); err != nil || n != want {
		f.Fatalf("processed %d, %v; want %d", n, err, want)
	}
}

func (f *scheduledExecution) record(id string) *ScheduledAction {
	f.Helper()
	rec, err := f.store.Get(f.ctx, f.ont.APIName, id)
	if err != nil || rec == nil {
		f.Fatalf("scheduled action %s: %+v, %v", id, rec, err)
	}
	return rec
}

func (f *scheduledExecution) exists(pk string) bool {
	f.Helper()
	ref := objstore.ObjectRef{Type: "WorkOrder", PK: pk}
	objs, err := f.eng.Objects.GetMany(f.ctx, f.ont, []objstore.ObjectRef{ref})
	f.must(err)
	return objs[ref] != nil
}

func (f *scheduledExecution) runs() (n int) {
	f.Helper()
	f.must(f.pool.QueryRow(f.ctx, `SELECT count(*) FROM edits.action_run WHERE org_id = $1`, f.org).Scan(&n))
	return n
}

func (f *scheduledExecution) notices() (titles []string) {
	f.Helper()
	items, _, err := f.inbox.ListInbox(f.ctx, f.user, notify.InboxFilter{})
	f.must(err)
	for _, it := range items {
		titles = append(titles, it.Title)
	}
	return titles
}

// A scheduled action runs with the rights its initiator has when it is due, not those of the time it was submitted.
func TestIntegrationScheduledActionsUseThePresentRights(t *testing.T) {
	t.Run("unchanged", func(t *testing.T) {
		f := newScheduledExecution(t)
		id := f.schedule("WO-1")
		f.process(1)
		if rec := f.record(id); rec.Status != ScheduledStatusCommitted || rec.ActionRunID == "" || !f.exists("WO-1") {
			t.Errorf("%+v, executed %v", rec, f.exists("WO-1"))
		}
	})
	t.Run("account disabled", func(t *testing.T) {
		f := newScheduledExecution(t)
		id := f.schedule("WO-1")
		f.account(iam.UserStatusDisabled, "planners")
		f.process(1)
		if rec := f.record(id); rec.Status != ScheduledStatusFailed || rec.ErrorCode != "REQUESTER_NOT_PERMITTED" || f.exists("WO-1") {
			t.Errorf("%s %s, executed %v", rec.Status, rec.ErrorCode, f.exists("WO-1"))
		}
		if got := f.notices(); len(got) != 1 {
			t.Errorf("notifications of the initiator: %v", got)
		}
	})
	t.Run("submitted by an agent", func(t *testing.T) {
		f := newScheduledExecution(t)
		agent := &iam.Application{OrgID: f.org, ClientID: "helper-" + f.user, Name: "Helper", ClientType: "AGENT", Enabled: true, AllowedOntologies: []string{f.ont.APIName}}
		f.must(f.iam.UpsertApplication(f.ctx, agent))
		t.Cleanup(func() {
			_, _ = f.pool.Exec(context.Background(), `DELETE FROM iam.application WHERE org_id = $1`, f.org)
		})
		f.initiator = Actor{ID: "agent:" + agent.ClientID, OrgID: f.org, Kind: ActorAgent, OnBehalfOf: f.user, Groups: []string{"planners"}}
		id := f.schedule("WO-1")
		f.process(1)
		if rec := f.record(id); rec.Status != ScheduledStatusCommitted || rec.ActorOnBehalfOf != f.user {
			t.Errorf("%s %s for %q", rec.Status, rec.ErrorMessage, rec.ActorOnBehalfOf)
		}
		id = f.schedule("WO-2")
		agent.Enabled = false
		f.must(f.iam.UpsertApplication(f.ctx, agent))
		f.process(1)
		if rec := f.record(id); rec.ErrorCode != "REQUESTER_NOT_PERMITTED" || f.exists("WO-2") {
			t.Errorf("agent disabled: %s %s, executed %v", rec.Status, rec.ErrorCode, f.exists("WO-2"))
		}
		if got := f.notices(); len(got) != 1 {
			t.Errorf("notifications of the user the agent acts for: %v", got)
		}
	})
	t.Run("no longer in the group", func(t *testing.T) {
		f := newScheduledExecution(t)
		id := f.schedule("WO-1")
		f.account(iam.UserStatusActive)
		f.process(1)
		if rec := f.record(id); rec.Status != ScheduledStatusFailed || rec.ErrorCode != "SUBMISSION_CRITERIA_FAILED" || f.exists("WO-1") {
			t.Errorf("%s %s, executed %v", rec.Status, rec.ErrorCode, f.exists("WO-1"))
		}
		if got := f.notices(); len(got) != 1 {
			t.Errorf("notifications of the initiator: %v", got)
		}
	})
	t.Run("identity service out of reach", func(t *testing.T) {
		f := newScheduledExecution(t)
		id := f.schedule("WO-1")
		healthy := f.worker.Requester
		f.worker.Requester = func(context.Context, *ScheduledAction) (Actor, error) {
			return Actor{}, errors.New("connection refused")
		}
		f.process(1)
		if rec := f.record(id); rec.Status != ScheduledStatusExecuting || f.exists("WO-1") || len(f.notices()) != 0 {
			t.Fatalf("%s, executed %v, notified %v; want it to be tried again", rec.Status, f.exists("WO-1"), f.notices())
		}
		f.worker.Requester = healthy
		f.due = f.due.Add(scheduledClaimLease + time.Second)
		f.process(1)
		if rec := f.record(id); rec.Status != ScheduledStatusCommitted || !f.exists("WO-1") {
			t.Errorf("%s, executed %v", rec.Status, f.exists("WO-1"))
		}
	})
}

// lostResults loses what a worker records about the actions it carried out, as when the process stops before that.
type lostResults struct{ *PGScheduledActionStore }

func (lostResults) Complete(context.Context, *ScheduledAction, string, string, string, string) (bool, error) {
	return false, errors.New("connection reset")
}

// An action whose worker stopped is taken over by another one, and is carried out once.
func TestIntegrationInterruptedScheduledActionsAreResumed(t *testing.T) {
	later := scheduledClaimLease + time.Second
	t.Run("stopped before executing", func(t *testing.T) {
		f := newScheduledExecution(t)
		id := f.schedule("WO-1")
		if claimed, err := f.store.ClaimDue(f.ctx, f.ont.APIName, f.due, 10); err != nil || len(claimed) != 1 {
			t.Fatalf("%d claimed, %v", len(claimed), err)
		}
		f.process(0) // the first worker may still be at it
		f.due = f.due.Add(later)
		f.process(1)
		if rec := f.record(id); rec.Status != ScheduledStatusCommitted || !f.exists("WO-1") {
			t.Errorf("%s, executed %v", rec.Status, f.exists("WO-1"))
		}
		f.due = f.due.Add(later)
		f.process(0)
	})
	t.Run("stopped before recording the result", func(t *testing.T) {
		f := newScheduledExecution(t)
		id := f.schedule("WO-1")
		f.eng.ScheduledActions = lostResults{f.store}
		f.process(1)
		if rec := f.record(id); rec.Status != ScheduledStatusExecuting || !f.exists("WO-1") {
			t.Fatalf("%s, executed %v", rec.Status, f.exists("WO-1"))
		}
		f.eng.ScheduledActions = f.store
		// It has been carried out, so what became of the initiator since does not matter.
		f.account(iam.UserStatusDisabled)
		f.due = f.due.Add(later)
		f.process(1)
		if rec := f.record(id); rec.Status != ScheduledStatusCommitted || rec.ActionRunID == "" || f.runs() != 1 {
			t.Errorf("%+v after %d runs, want one that committed", rec, f.runs())
		}
	})
	t.Run("a worker that was given up does not overwrite the result", func(t *testing.T) {
		f := newScheduledExecution(t)
		id := f.schedule("WO-1")
		slow, err := f.store.ClaimDue(f.ctx, f.ont.APIName, f.due, 10)
		if err != nil || len(slow) != 1 {
			t.Fatalf("%d claimed, %v", len(slow), err)
		}
		f.due = f.due.Add(later)
		taken, err := f.store.ClaimDue(f.ctx, f.ont.APIName, f.due, 10)
		if err != nil || len(taken) != 1 {
			t.Fatalf("%d taken over, %v", len(taken), err)
		}
		if ok, err := f.store.Complete(f.ctx, slow[0], ScheduledStatusFailed, "", "TIMEOUT", "too slow"); ok || err != nil {
			t.Errorf("recorded %v, %v", ok, err)
		}
		if ok, err := f.store.Complete(f.ctx, taken[0], ScheduledStatusCommitted, "ri.run", "", ""); !ok || err != nil {
			t.Errorf("recorded %v, %v", ok, err)
		}
		if rec := f.record(id); rec.Status != ScheduledStatusCommitted || rec.ErrorCode != "" {
			t.Errorf("%+v", rec)
		}
	})
}
