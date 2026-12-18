package automate

import (
	"context"
	"log/slog"
	"time"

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
	// Tick is how often the scheduler wakes to check (default 1m; shorten only for tests).
	Tick time.Duration

	last time.Time
}

// Run ticks until ctx is cancelled.
func (s *Scheduler) Run(ctx context.Context) {
	tick := s.Tick
	if tick <= 0 {
		tick = time.Minute
	}
	s.last = time.Now().UTC()
	t := time.NewTicker(tick)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
			s.checkOnce(ctx)
		}
	}
}

func (s *Scheduler) checkOnce(ctx context.Context) {
	now := time.Now().UTC()
	windowStart, windowEnd := s.last, now
	s.last = now
	ont, err := s.Ontologies.Active(ctx)
	if err != nil {
		slog.WarnContext(ctx, "automate: scheduler cannot read ontology", "err", err)
		return
	}
	for _, at := range ont.Automations {
		if !at.Enabled || at.Trigger.Schedule == nil {
			continue
		}
		due, err := dueTimes(at.Trigger.Schedule, windowStart, windowEnd)
		if err != nil {
			slog.WarnContext(ctx, "automate: invalid schedule", "automation", at.APIName, "err", err)
			continue
		}
		for _, when := range due {
			s.fire(ctx, ont.APIName, at, when)
		}
	}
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

func (s *Scheduler) fire(ctx context.Context, ontology string, at *spec.AutomationType, when time.Time) {
	claimed, err := s.claim(ctx, ontology, at.APIName, when)
	if err != nil {
		slog.WarnContext(ctx, "automate: claiming schedule tick failed", "ontology", ontology, "automation", at.APIName, "err", err)
		return
	}
	if !claimed {
		return // another tick (this instance retrying, or another instance) already ran it
	}
	trigger := "schedule:" + when.Format(time.RFC3339)
	if at.Effect != nil && at.Effect.AgentTask != nil {
		ares, aerr := s.AgentDispatcher.Dispatch(ctx, ontology, at, "SCHEDULE", "", "", scheduleVars(when))
		out := RunOutcome{Ontology: ontology, Automation: at.APIName, Trigger: trigger, Status: "SUCCEEDED"}
		if aerr != nil {
			out.Status = "FAILED"
			out.Error = aerr.Error()
		} else if ares != nil && ares.Status == "FAILED" {
			out.Status = "FAILED"
			out.Error = ares.ErrorMsg
		}
		if err := s.Store.RecordRun(ctx, out); err != nil {
			slog.ErrorContext(ctx, "automate: recording agentTask run failed", "ontology", ontology, "automation", at.APIName, "err", err)
		}
		return
	}
	params, err := renderParams(at.Action.Parameters, scheduleVars(when))
	if err != nil {
		_ = s.Store.RecordRun(ctx, RunOutcome{Ontology: ontology, Automation: at.APIName, Trigger: trigger, Status: "SKIPPED", Error: err.Error()})
		return
	}
	res, err := Run(ctx, s.Applier, at, params)
	out := outcomeOf(at, trigger, res, err)
	out.Ontology = ontology
	if err := s.Store.RecordRun(ctx, out); err != nil {
		slog.ErrorContext(ctx, "automate: recording run failed", "ontology", ontology, "automation", at.APIName, "err", err)
	}
}

// claim reports whether this call is the one that gets to run (ontology, automation, when): true only for
// the first INSERT across every scheduler instance and every retry.
func (s *Scheduler) claim(ctx context.Context, ontology, automation string, when time.Time) (bool, error) {
	tag, err := s.Store.Pool.Exec(ctx, `
INSERT INTO automate.schedule_tick (org_id, ontology, automation, scheduled_at) VALUES ($1, $2, $3, $4)
ON CONFLICT (org_id, ontology, automation, scheduled_at) DO NOTHING`, tenant.OrgFrom(ctx), ontology, automation, when)
	if err != nil {
		return false, err
	}
	return tag.RowsAffected() == 1, nil
}
