package action

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"sync/atomic"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/acme/ontology/internal/tenant"
)

const (
	// actionJobLease is how long a worker that is gone without a word keeps its job.
	actionJobLease = time.Minute
	// maxActionJobAttempts is how many workers in a row may leave a job without recording progress. A job that brings
	// the service down would otherwise do so again and again.
	maxActionJobAttempts = 5
)

// errJobTaken tells a worker that another one goes on with its job, or that the job has ended.
var errJobTaken = errors.New("another worker has taken the action job over")

// jobClaim is the right of one worker to run a job. The next worker that claims the job gets another token.
type jobClaim struct {
	jobID string
	token int64
}

type jobClaimKey struct{}

func withJobClaim(ctx context.Context, c jobClaim) context.Context {
	return context.WithValue(ctx, jobClaimKey{}, c)
}

// guardJobClaim makes sure that the worker still has the claim of ctx, and that no other one gets the job before tx
// ends. A worker can lose its claim without noticing, because it was paused or cut off from the database. Without a
// claim in ctx there is nothing to check.
func guardJobClaim(ctx context.Context, tx pgx.Tx) error {
	c, ok := ctx.Value(jobClaimKey{}).(jobClaim)
	if !ok {
		return nil
	}
	// Renewing the lease and recording progress do not have to wait for this lock. ClaimJob passes over the job.
	var one int
	err := tx.QueryRow(ctx, `
SELECT 1 FROM edits.action_job WHERE org_id = $1 AND id = $2 AND claim_token = $3 AND status = 'RUNNING' FOR KEY SHARE`,
		tenant.OrgFrom(ctx), c.jobID, c.token).Scan(&one)
	if errors.Is(err, pgx.ErrNoRows) {
		return errJobTaken
	}
	if err != nil {
		return fmt.Errorf("check the claim of the action job: %w", err)
	}
	return nil
}

// keepClaim renews the lease until release is called. lost turns true when another worker has the job.
func (w *ActionJobWorker) keepClaim(ctx context.Context, c jobClaim) (lost *atomic.Bool, release func()) {
	lost = &atomic.Bool{}
	ctx, cancel := context.WithCancel(ctx)
	done := make(chan struct{})
	go func() {
		defer close(done)
		t := time.NewTicker(w.lease() / 3)
		defer t.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-t.C:
			}
			err := w.Store.RenewClaim(ctx, c, w.lease())
			if errors.Is(err, errJobTaken) {
				lost.Store(true)
				return
			}
			if err != nil && ctx.Err() == nil {
				slog.WarnContext(ctx, "cannot renew the lease of an action job", "jobId", c.jobID, "err", err)
			}
		}
	}()
	return lost, func() { cancel(); <-done }
}

func (w *ActionJobWorker) lease() time.Duration { return durationOr(w.Lease, actionJobLease) }
