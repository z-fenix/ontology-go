//go:build integration

package automate

import (
	"context"
	"os"
	"strconv"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/acme/ontology/internal/notify"
	"github.com/acme/ontology/internal/spec"
	"github.com/acme/ontology/internal/tenant"
)

// stoppingNotifier stands for a process that stops while it sends a digest: before, or right after it was sent.
type stoppingNotifier struct {
	StepNotifier // nil: the process stops before
	stop         context.CancelFunc
}

func (n stoppingNotifier) NotifyStep(ctx context.Context, ontology, automation string, step spec.AutomationNotifyStep, msg StepMessage) error {
	defer n.stop()
	if n.StepNotifier == nil {
		return context.Canceled
	}
	return n.StepNotifier.NotifyStep(ctx, ontology, automation, step, msg)
}

// A digest whose sender stopped is taken over by another one, and every recipient gets it once.
func TestIntegrationInterruptedDigestsAreResumed(t *testing.T) {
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
	ctx := tenant.WithOrg(t.Context(), "org-"+run)
	t.Cleanup(func() {
		_, _ = pool.Exec(context.Background(), `DELETE FROM automate.digest_bucket WHERE org_id = $1`, "org-"+run)
		_, _ = pool.Exec(context.Background(), `DELETE FROM automate.run_history WHERE org_id = $1`, "org-"+run)
	})
	at := &spec.AutomationType{APIName: "digestRule", DigestWindowSeconds: 60, Trigger: spec.AutomationTrigger{Event: &spec.AutomationEvent{ObjectType: "WorkOrder"}},
		DigestNotify: &spec.AutomationNotifyStep{Channel: "IN_APP", Recipients: []string{"oncall"}, Subject: "Digest {{count}} updates"}}
	ont := &spec.CompiledOntology{APIName: "digest_" + run, Version: 1, Automations: map[string]*spec.AutomationType{at.APIName: at}}

	for name, sent := range map[string]bool{"stopped before sending": false, "stopped before recording that it was sent": true} {
		t.Run(name, func(t *testing.T) {
			inbox := notify.NewMemStore()
			notifier := &ServiceStepNotifier{Service: notify.NewService(inbox, nil, nil, nil)}
			received := func() int {
				t.Helper()
				items, _, err := inbox.ListInbox(ctx, "oncall", notify.InboxFilter{})
				if err != nil {
					t.Fatal(err)
				}
				return len(items)
			}
			now := time.Now().UTC()
			id, err := EnqueueDigestItem(ctx, pool, ont.APIName, at, "scope", DigestBucketItem{Trigger: "event", ObjectType: "WorkOrder", PK: "WO-1"}, now)
			if err != nil {
				t.Fatal(err)
			}
			flusher := &DigestFlusher{Store: &Store{Pool: pool}, Ontologies: staticOntSource{ont: ont}, Now: func() time.Time { return now }}
			status := func() (s string) {
				t.Helper()
				if err := pool.QueryRow(ctx, `SELECT status FROM automate.digest_bucket WHERE id = $1`, id).Scan(&s); err != nil {
					t.Fatal(err)
				}
				return s
			}

			now = now.Add(2 * time.Minute)
			stopped, stop := context.WithCancel(ctx)
			flusher.Notifier = stoppingNotifier{stop: stop}
			if sent {
				flusher.Notifier = stoppingNotifier{StepNotifier: notifier, stop: stop}
			}
			_, _ = flusher.FlushDueOnce(stopped)
			if got := status(); got != "FLUSHING" {
				t.Fatalf("status %s after the process stopped", got)
			}
			flusher.Notifier = notifier
			if n, err := flusher.FlushDueOnce(ctx); err != nil || n != 0 {
				t.Errorf("%d flushed while the first sender may still be at it, %v", n, err)
			}
			now = now.Add(digestClaimLease + time.Second)
			if n, err := flusher.FlushDueOnce(ctx); err != nil || n != 1 || status() != "SENT" {
				t.Errorf("%d flushed, %v, status %s", n, err, status())
			}
			var recorded int
			if err := pool.QueryRow(ctx, `SELECT count(*) FROM automate.run_history WHERE org_id = $1 AND summary LIKE '%' || $2 || '%'`, "org-"+run, id).Scan(&recorded); err != nil || recorded != 1 {
				t.Errorf("%d entries in the run history, %v", recorded, err)
			}
			if got := received(); got != 1 {
				t.Errorf("the recipient got it %d times", got)
			}
		})
	}
}
