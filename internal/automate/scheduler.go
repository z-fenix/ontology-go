package automate

import (
	"context"
	"errors"
	"log/slog"
	"maps"
	"slices"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/robfig/cron"

	"github.com/acme/ontology/internal/spec"
	"github.com/acme/ontology/internal/tenant"
)

// Scheduler drives schedule-triggered automations. It wakes once a minute (cron's finest grain
// here, since AU003 requires the standard 5-field minute/hour/dom/month/dow format, not the
// 6-field seconds form), and for every enabled schedule automation whose cron would have fired
// at some point in the window since the last tick, dispatches it once. "Would have fired" is
// computed with Schedule.Next from just before the window to just before now, so a tick that is
// briefly delayed does not skip a run, and restarting mid-minute does not replay a run already
// recorded (schedule_tick's unique (automation, scheduled_at) catches both this instance retrying
// and a second instance running at the same time: whichever is the first to insert wins, the
// other sees 0 rows affected and does not dispatch).
type Scheduler struct {
	Store           *Store
	Ontologies      OntologySource
	Applier         Applier
	AgentDispatcher *AgentTaskDispatcher
	Functions       FunctionInvoker
	Notifier        StepNotifier
	// Tick is how often the scheduler wakes to check (default 1m; shorten only for tests).
	Tick time.Duration
}

// Run ticks until ctx is cancelled.
func (s *Scheduler) Run(ctx context.Context) { everyTick(ctx, s.Tick, s.check) }

// maxCatchUp limits how far back a scheduler looks after it could not check its schedules for a while.
const maxCatchUp = time.Hour

// everyTick calls check with the time that passed since the last call that succeeded. A check that fails, because
// the ontology or the database cannot be reached, is repeated with the longer window, so its ticks are not lost;
// the ticks that were claimed already stay claimed.
func everyTick(ctx context.Context, tick time.Duration, check func(ctx context.Context, from, to time.Time) error) {
	if tick <= 0 {
		tick = time.Minute
	}
	last := time.Now().UTC()
	t := time.NewTicker(tick)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		}
		now := time.Now().UTC()
		if from := now.Add(-maxCatchUp); last.Before(from) {
			last = from
		}
		if err := check(ctx, last, now); err != nil {
			if ctx.Err() == nil {
				slog.WarnContext(ctx, "automate: checking schedules failed; trying again at the next tick", "err", err)
			}
			continue
		}
		last = now
	}
}

func (s *Scheduler) check(ctx context.Context, from, to time.Time) error {
	ont, err := s.Ontologies.Active(ctx)
	if err != nil {
		return err
	}
	var failed []error
	for _, name := range slices.Sorted(maps.Keys(ont.Automations)) {
		at := ont.Automations[name]
		if !at.Enabled || at.Trigger.Schedule == nil {
			continue
		}
		due, err := dueTimes(at.Trigger.Schedule, from, to)
		if err != nil {
			slog.WarnContext(ctx, "automate: invalid schedule", "automation", at.APIName, "err", err)
			continue
		}
		for _, when := range due {
			failed = append(failed, s.fire(ctx, ont, at, when))
		}
	}
	return errors.Join(failed...)
}

// dueTimes returns every moment schedule would fire in (from, to]. 5-field cron is minute
// resolution, so in practice this is 0 or 1 entries for a 1-minute tick, more if the scheduler
// fell behind.
func dueTimes(sc *spec.AutomationSchedule, from, to time.Time) ([]time.Time, error) {
	loc := time.UTC
	if sc.Timezone != "" {
		l, err := time.LoadLocation(sc.Timezone)
		if err != nil {
			return nil, err
		}
		loc = l
	}
	sched, err := cron.ParseStandard(sc.Cron)
	if err != nil {
		return nil, err
	}
	var out []time.Time
	t := from.In(loc)
	for {
		next := sched.Next(t)
		if next.IsZero() || next.After(to) {
			return out, nil
		}
		out = append(out, next)
		t = next
	}
}

// fire runs at for the tick when unless another tick (this instance retrying, or another instance) already did.
// It returns an error when the tick could not be claimed.
func (s *Scheduler) fire(ctx context.Context, ont *spec.CompiledOntology, at *spec.AutomationType, when time.Time) error {
	claimed, err := claimTick(ctx, s.Store.Pool, ont.APIName, at.APIName, when)
	if err != nil || !claimed {
		return err
	}
	run := launcher{store: s.Store, applier: s.Applier, agents: s.AgentDispatcher, functions: s.Functions, notifier: s.Notifier}
	if err := run.launch(ctx, ont, at, occasion{
		trigger: "schedule:" + when.Format(time.RFC3339), triggerKind: "SCHEDULE", vars: scheduleVars(when),
	}); err != nil {
		slog.ErrorContext(ctx, "automate: scheduled run failed", "ontology", ont.APIName, "automation", at.APIName, "err", err)
	}
	return nil
}

// claimTick reports whether this call is the one that gets to run (ontology, name, when): true only for
// the first INSERT across every scheduler instance and every retry.
func claimTick(ctx context.Context, pool *pgxpool.Pool, ontology, name string, when time.Time) (claimed bool, err error) {
	err = tenant.WithTx(ctx, pool, func(tx pgx.Tx) error {
		tag, err := tx.Exec(ctx, `
INSERT INTO automate.schedule_tick (org_id, ontology, automation, scheduled_at) VALUES ($1, $2, $3, $4)
ON CONFLICT (org_id, ontology, automation, scheduled_at) DO NOTHING`, tenant.OrgFrom(ctx), ontology, name, when)
		claimed = tag.RowsAffected() == 1
		return err
	})
	return claimed && err == nil, err
}
