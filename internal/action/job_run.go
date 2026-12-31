package action

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"strconv"
	"sync/atomic"
	"time"

	"github.com/acme/ontology/internal/notify"
	"github.com/acme/ontology/internal/omsclient"
	"github.com/acme/ontology/internal/platform/apperr"
)

const (
	// actionJobRetryAfter is how long a job waits before its ontology is asked for again.
	actionJobRetryAfter = 30 * time.Second
	// actionJobWaitLimit is how long a job waits for its ontology before it is given up.
	actionJobWaitLimit = 24 * time.Hour
)

// errJobPostponed tells that the worker has given the job back, to be claimed again later.
var errJobPostponed = errors.New("the action job waits for its ontology")

// ontologyOutOfReach reports whether err means that an ontology could not be loaded although it may exist, for example
// because OMS is starting.
func ontologyOutOfReach(err error) bool {
	var ae *apperr.Error
	return errors.As(err, &ae) && (ae.Code == "ONTOLOGY_UNAVAILABLE" || ae.Code == "ONTOLOGY_NOT_FOUND") &&
		!errors.Is(err, omsclient.ErrNotFound)
}

// actionJobRun is the work of one worker on a job. It starts with the progress that earlier workers recorded.
type actionJobRun struct {
	engine *Engine
	store  ActionJobStore
	st     *actionJobStored

	processed, succeeded, failed int
	actionRIDs                   []string
	errRows                      []jobErrorRow
	errorSummary                 string // of an atomic batch
	cancelled                    bool
}

func newActionJobRun(engine *Engine, store ActionJobStore, st *actionJobStored) (*actionJobRun, error) {
	errRows, err := parseAnyActionJobErrorsCSV(st.ErrorsCSV, st.Payload)
	if err != nil {
		return nil, fmt.Errorf("read the recorded errors: %w", err)
	}
	return &actionJobRun{
		engine: engine, store: store, st: st, errRows: errRows,
		processed: st.Job.ProcessedItems, succeeded: st.Job.SucceededItems, failed: st.Job.FailedItems, actionRIDs: st.Job.ActionRIDs,
	}, nil
}

// request returns the request that applies one item. Its key tells a later worker whether the item was applied.
func (r *actionJobRun) request(idx int) ApplyRequest {
	return ApplyRequest{
		ActionType:      r.st.Job.ActionType,
		Parameters:      r.st.Payload.Items[idx],
		OntologyVersion: r.st.Payload.OntologyVersion,
		IdempotencyKey:  fmt.Sprintf("job:%s:%d", r.st.Job.ID, idx),
		ScenarioID:      r.st.Job.ScenarioID,
		Actor:           r.st.Actor,
		Mode:            ModeApply,
	}
}

func (r *actionJobRun) requests() []ApplyRequest {
	reqs := make([]ApplyRequest, len(r.st.Payload.Items))
	for i := range reqs {
		reqs[i] = r.request(i)
	}
	return reqs
}

func (r *actionJobRun) record(idx int, res *ApplyResult, err error) {
	r.processed++
	if err != nil {
		ae := apperr.As(err)
		r.failed++
		r.errRows = append(r.errRows, jobErrorRow{
			Index: idx, ObjectRef: summarizeJobItemRef(r.st.Payload.Items[idx]), Code: ae.Code, Message: ae.Message,
		})
		return
	}
	r.succeeded++
	if res != nil && res.ActionRID != "" {
		r.actionRIDs = append(r.actionRIDs, res.ActionRID)
	}
}

func (r *actionJobRun) recordBatch(results []*ApplyResult) {
	for i, res := range results {
		r.record(i, res, nil)
	}
}

func (r *actionJobRun) formatErrorsCSV() string {
	if len(r.st.Payload.SourceHeaders) > 0 {
		return formatImportJobErrorsCSV(r.st.Payload.SourceHeaders, r.st.Payload.RowNumbers, r.st.Payload.RawRows, r.errRows)
	}
	return formatActionJobErrorsCSV(r.errRows)
}

// saveProgress lets a later worker start where this one is.
func (r *actionJobRun) saveProgress(ctx context.Context) (cancelRequested bool, err error) {
	return r.store.UpdateProgress(ctx, r.st.Claim, r.processed, r.succeeded, r.failed, r.actionRIDs, r.formatErrorsCSV())
}

// chunkEnd returns the end of the chunk that starts after the recorded progress.
func (r *actionJobRun) chunkEnd() int {
	size := r.st.Job.ChunkSize
	if size <= 0 {
		size = 100
	}
	return min(r.processed+size, len(r.st.Payload.Items))
}

// execute runs what is left of the job. It stops between two items when ctx is cancelled or the claim is lost. If the
// job can never be completed, it returns the reason.
func (r *actionJobRun) execute(ctx, runCtx context.Context, lost *atomic.Bool) (reason string, err error) {
	switch err = r.loadOntology(runCtx); {
	case errors.Is(err, omsclient.ErrNotFound):
		return apperr.As(err).Message, nil
	case err != nil:
	case r.st.Job.Mode == ActionJobModeAtomic:
		err = r.executeAtomic(runCtx)
	default:
		err = r.executeChunks(ctx, runCtx, lost)
	}
	if ontologyOutOfReach(err) {
		return r.waitForOntology(runCtx, err)
	}
	return "", err
}

// loadOntology makes sure that the ontology of the job is there. A job that was created without a version keeps to the
// one that is active now.
func (r *actionJobRun) loadOntology(ctx context.Context) error {
	ont, err := r.engine.resolveOntology(ctx, r.st.Payload.OntologyVersion)
	if err != nil || r.st.Payload.OntologyVersion != nil {
		return err
	}
	if err := r.store.FixVersion(ctx, r.st.Claim, ont.Version); err != nil {
		return err
	}
	r.st.Payload.OntologyVersion = &ont.Version
	return nil
}

func (r *actionJobRun) executeAtomic(ctx context.Context) error {
	results, err := r.engine.ApplyBatchAtomic(ctx, r.requests())
	if errors.Is(err, errJobTaken) || ontologyOutOfReach(err) {
		return err
	}
	if err != nil {
		ae := apperr.As(err)
		r.processed, r.failed = len(r.st.Payload.Items), len(r.st.Payload.Items)
		r.errorSummary = ae.Message
		r.errRows = append(r.errRows, jobErrorRow{Index: 0, ObjectRef: "atomic_batch", Code: ae.Code, Message: ae.Message})
	}
	r.recordBatch(results)
	return nil
}

func (r *actionJobRun) executeChunks(ctx, runCtx context.Context, lost *atomic.Bool) error {
	for r.processed < len(r.st.Payload.Items) {
		for idx, end := r.processed, r.chunkEnd(); idx < end; idx++ {
			if lost.Load() {
				return errJobTaken
			}
			if ctx.Err() != nil {
				return ctx.Err()
			}
			if preErr, hasPre := r.st.Payload.PreParseErrors[idx]; hasPre {
				r.record(idx, nil, apperr.BadRequest(preErr.Code, "%s", preErr.Message))
				continue
			}
			res, err := r.engine.Apply(runCtx, r.request(idx))
			if errors.Is(err, errJobTaken) || ontologyOutOfReach(err) {
				return err
			}
			r.record(idx, res, err)
		}
		cancelRequested, err := r.saveProgress(runCtx)
		if errors.Is(err, errJobTaken) {
			return err
		}
		if err == nil && cancelRequested && r.processed < len(r.st.Payload.Items) {
			r.cancelled = true
			return nil
		}
	}
	return nil
}

// waitForOntology gives the job back until the ontology can be loaded, or returns why it is given up.
func (r *actionJobRun) waitForOntology(ctx context.Context, cause error) (reason string, err error) {
	since := time.Now()
	if r.processed > r.st.Job.ProcessedItems {
		if _, err := r.saveProgress(ctx); err != nil {
			return "", err
		}
	} else if r.st.BlockedSince != nil {
		since = *r.st.BlockedSince
	}
	if time.Since(since) >= actionJobWaitLimit {
		return fmt.Sprintf("the ontology could not be loaded for %d hours", int(actionJobWaitLimit.Hours())), nil
	}
	status := ActionJobStatusRunning
	if r.processed == 0 && !r.st.Interrupted {
		status = ActionJobStatusQueued // nothing has been applied
	}
	if err := r.store.Postpone(ctx, r.st.Claim, status, actionJobRetryAfter, since, "waiting: the ontology cannot be loaded at the moment"); err != nil {
		return "", err
	}
	slog.WarnContext(ctx, "action job waits: cannot load its ontology", "jobId", r.st.Job.ID, "ontology", r.st.Job.Ontology, "err", cause)
	return "", errJobPostponed
}

// settle adds what an earlier worker applied without recording it, and applies nothing itself.
func (r *actionJobRun) settle(ctx context.Context) error {
	if r.st.Job.Mode == ActionJobModeAtomic {
		results, err := r.engine.batchAnsweredBefore(ctx, r.requests())
		if err != nil {
			return err
		}
		r.recordBatch(results)
		return nil
	}
	for idx, end := r.processed, r.chunkEnd(); idx < end; idx++ {
		req := r.request(idx)
		hash := requestHash(req.ActionType, req.Parameters, nil)
		res, err := r.engine.replay(ctx, req, hash)
		if res == nil && err == nil {
			res, err = r.engine.openedRequestOf(ctx, r.st.Job.Ontology, req, hash)
		}
		var answer *apperr.Error
		if err != nil && !errors.As(err, &answer) {
			return err // the database did not answer
		}
		if res != nil || err != nil {
			r.record(idx, res, err)
		}
	}
	return nil
}

// outcome returns the final status of the job. reason tells why it ended before everything was processed.
func (r *actionJobRun) outcome(reason string) (status, summary string) {
	total := len(r.st.Payload.Items)
	switch {
	case r.processed < total && r.cancelled:
		status = ActionJobStatusCancelled
	case r.processed == total && r.failed == 0:
		status = ActionJobStatusSucceeded
	case r.succeeded > 0:
		status = ActionJobStatusPartialFailed
	default:
		status = ActionJobStatusFailed
	}
	switch {
	case r.processed < total && reason != "":
		summary = fmt.Sprintf("%s; %d of %d items were not processed", reason, total-r.processed, total)
	case r.errorSummary != "":
		summary = r.errorSummary
	case len(r.errRows) > 0:
		summary = fmt.Sprintf("item %d: %s", r.errRows[0].Index, r.errRows[0].Message)
	}
	return status, summary
}

// runClaimed executes what is left of the job and records how it ended. It returns an error if the job has not ended.
func (w *ActionJobWorker) runClaimed(ctx, runCtx context.Context, st *actionJobStored, lost *atomic.Bool) error {
	r, err := newActionJobRun(w.Engine, w.Store, st)
	if err != nil {
		return err
	}
	var status, summary string
	if st.Unleased && st.Job.Mode == ActionJobModeAtomic {
		// Its items had no idempotency keys, so running it again could apply it twice.
		status = ActionJobStatusFailed
		summary = "the service stopped while the job was running; check whether its changes were applied before submitting it again"
	} else {
		reason := ""
		switch {
		case st.Job.CancelRequested:
			r.cancelled = true
		case st.Attempts > maxActionJobAttempts:
			reason = fmt.Sprintf("the service stopped %d times while running this job", maxActionJobAttempts)
		default:
			if reason, err = r.execute(ctx, runCtx, lost); err != nil {
				return err
			}
		}
		if st.Job.CancelRequested || reason != "" {
			if err := r.settle(runCtx); err != nil {
				return err
			}
		}
		status, summary = r.outcome(reason)
	}
	return w.Store.FinishJob(runCtx, st.Claim, status, r.processed, r.succeeded, r.failed, r.actionRIDs,
		r.formatErrorsCSV(), summary, w.notifyEnd(runCtx, r, status))
}

// notifyEnd tells the submitter how the job ended, and returns the ID of the notification if they get one.
func (w *ActionJobWorker) notifyEnd(ctx context.Context, r *actionJobRun, status string) string {
	st := r.st
	if !st.Payload.NotifyOnComplete || w.Engine.Notify == nil || st.Actor.ID == "" {
		return ""
	}
	res, err := w.Engine.Notify.Emit(ctx, notify.Event{
		Ontology:       st.Job.Ontology,
		Category:       notify.CategoryActionNotify,
		Severity:       notify.SeverityInfo,
		Title:          fmt.Sprintf("Action job %s (%s): %s", st.Job.ID, st.Job.ActionType, status),
		Body:           fmt.Sprintf("Processed %d/%d items (%d succeeded, %d failed).", r.processed, len(st.Payload.Items), r.succeeded, r.failed),
		DeepLink:       "?page=platform-monitor",
		ResourceKind:   "ActionJob",
		ResourceID:     st.Job.ID,
		RecipientUsers: []string{st.Actor.ID},
		SummaryFields: map[string]string{
			"jobId":      st.Job.ID,
			"actionType": st.Job.ActionType,
			"status":     status,
			"succeeded":  strconv.Itoa(r.succeeded),
			"failed":     strconv.Itoa(r.failed),
		},
		DedupeKey: "action-job:" + st.Job.ID,
	})
	if err != nil || res.InboxCreated == 0 {
		return ""
	}
	return "notified:" + st.Job.ID
}
