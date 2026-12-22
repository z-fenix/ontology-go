package notify

import (
	"context"
	"log/slog"
	"time"

	"github.com/acme/ontology/internal/tenant"
)

// BackoffSchedule defines the 5-step exponential retry intervals before dead-lettering.
var BackoffSchedule = []time.Duration{
	10 * time.Second,
	30 * time.Second,
	2 * time.Minute,
	10 * time.Minute,
	30 * time.Minute,
}

// DeliveryMetricHook is invoked after each delivery attempt so services can record Prometheus counters/gauges.
type DeliveryMetricHook func(orgID, channelKind, outcome string, deadLetterCount int64)

// Worker polls notify.delivery for each active tenant using FOR UPDATE SKIP LOCKED,
// dispatches pending messages across SMTP/Feishu/DingTalk, applies exponential backoff on
// transient failures, and moves permanent or exhausted deliveries to DEAD_LETTER.
type Worker struct {
	Service   *Service
	Interval  time.Duration
	BatchSize int
	OnMetric  DeliveryMetricHook
}

// NewWorker returns a durable multi-replica notification delivery worker.
func NewWorker(svc *Service) *Worker {
	return &Worker{
		Service:   svc,
		Interval:  2 * time.Second,
		BatchSize: 20,
	}
}

// BackoffForAttempt returns the wait duration after the given 1-based attempt number.
func BackoffForAttempt(attempt int) time.Duration {
	if attempt <= 0 {
		return BackoffSchedule[0]
	}
	idx := attempt - 1
	if idx >= len(BackoffSchedule) {
		return BackoffSchedule[len(BackoffSchedule)-1]
	}
	return BackoffSchedule[idx]
}

// ProcessOnce claims and delivers up to BatchSize pending notifications for ctx's active tenant.
func (w *Worker) ProcessOnce(ctx context.Context) (processed int, err error) {
	if w == nil || w.Service == nil || w.Service.Store == nil {
		return 0, nil
	}
	batchSize := w.BatchSize
	if batchSize <= 0 {
		batchSize = 20
	}
	now := w.Service.now()
	claimed, err := w.Service.Store.ClaimPendingDeliveries(ctx, batchSize, now)
	if err != nil {
		return 0, err
	}
	if len(claimed) == 0 {
		return 0, nil
	}

	for _, d := range claimed {
		ch, cerr := w.Service.Store.GetChannel(ctx, d.ChannelID)
		var sendErr error
		if cerr != nil {
			sendErr = permanentErr("load channel %s: %v", d.ChannelID, cerr)
		} else if !ch.Enabled {
			sendErr = permanentErr("channel %q is disabled", ch.Name)
		} else {
			sendErr = w.Service.DispatchDelivery(ctx, ch, d)
		}

		outcome := "sent"
		if sendErr == nil {
			if merr := w.Service.Store.MarkDeliverySent(ctx, d.ID, w.Service.now()); merr != nil {
				slog.ErrorContext(ctx, "notify mark sent failed", "deliveryId", d.ID, "err", merr)
			}
		} else if IsPermanent(sendErr) || d.Attempts >= d.MaxAttempts {
			outcome = "dead_letter"
			if merr := w.Service.Store.MarkDeliveryDeadLetter(ctx, d.ID, sendErr.Error()); merr != nil {
				slog.ErrorContext(ctx, "notify mark dead-letter failed", "deliveryId", d.ID, "err", merr)
			}
			slog.WarnContext(ctx, "notify delivery dead-lettered",
				"deliveryId", d.ID, "channel", d.ChannelKind, "attempts", d.Attempts, "err", sendErr)
		} else {
			outcome = "retry"
			nextAt := w.Service.now().Add(BackoffForAttempt(d.Attempts))
			if merr := w.Service.Store.ScheduleDeliveryRetry(ctx, d.ID, nextAt, sendErr.Error()); merr != nil {
				slog.ErrorContext(ctx, "notify schedule retry failed", "deliveryId", d.ID, "err", merr)
			}
			slog.WarnContext(ctx, "notify delivery scheduled retry",
				"deliveryId", d.ID, "channel", d.ChannelKind, "attempt", d.Attempts, "nextAt", nextAt, "err", sendErr)
		}

		if w.OnMetric != nil {
			dlCount, _ := w.Service.Store.CountDeadLetters(ctx)
			w.OnMetric(tenant.OrgFrom(ctx), d.ChannelKind, outcome, dlCount)
		}
		processed++
	}
	return processed, nil
}

// Run polls deliveries continuously across all active organizations until ctx is cancelled.
func (w *Worker) Run(ctx context.Context, listOrgs func(context.Context) ([]string, error)) {
	interval := w.Interval
	if interval <= 0 {
		interval = 2 * time.Second
	}
	ticker := time.NewTicker(interval)
	defer ticker.Stop()

	runCycle := func() {
		orgs := []string{tenant.DefaultOrgID}
		if listOrgs != nil {
			if fetched, err := listOrgs(ctx); err == nil && len(fetched) > 0 {
				orgs = fetched
			}
		}
		for _, orgID := range orgs {
			orgCtx := tenant.WithOrg(ctx, orgID)
			if _, err := w.ProcessOnce(orgCtx); err != nil && ctx.Err() == nil {
				slog.ErrorContext(orgCtx, "notify worker poll failed", "org", orgID, "err", err)
			}
		}
	}

	runCycle()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			runCycle()
		}
	}
}
