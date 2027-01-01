package automate

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"slices"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/robfig/cron"

	"github.com/acme/ontology/internal/action"
	"github.com/acme/ontology/internal/objstore"
	"github.com/acme/ontology/internal/spec"
	"github.com/acme/ontology/internal/tenant"
)

// BatchApplier is optionally implemented by Appliers (including *action.Engine) that execute
// an atomic all-or-nothing batch of up to 1,000 action steps in a single database transaction.
type BatchApplier interface {
	ApplyBatchAtomic(ctx context.Context, reqs []action.ApplyRequest) ([]*action.ApplyResult, error)
}

// Scheduler drives schedule-triggered automations. It wakes once a minute (cron's finest grain
// here, since AU003 requires the standard 5-field minute/hour/dom/month/dow format, not the
// 6-field seconds form), and for every enabled schedule automation whose cron would have fired
// at some point in the window since the last tick, dispatches it once.
//
// When trigger.schedule.objectSet is declared (AU013), Scheduler sweeps matching objects up to
// maxObjectsPerRun (default 200, max 1000) and executes in ONCE, FOR_EACH_OBJECT (idempotent
// per (scheduled_at, object_type, object_pk) via automate.schedule_object_run), or ATOMIC_BATCH mode.
type Scheduler struct {
	Store           *Store
	Objects         *objstore.Store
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

// FireOnce executes a single scheduled tick for at at timestamp when (exported for deterministic tests).
func (s *Scheduler) FireOnce(ctx context.Context, ont *spec.CompiledOntology, at *spec.AutomationType, when time.Time) error {
	return s.fire(ctx, ont, at, when)
}

// fire runs at for the tick when unless another tick (this instance retrying, or another instance) already did.
// It returns an error when the tick could not be claimed.
func (s *Scheduler) fire(ctx context.Context, ont *spec.CompiledOntology, at *spec.AutomationType, when time.Time) error {
	sc := at.Trigger.Schedule
	if sc != nil && sc.ObjectSet != nil {
		return s.fireObjectSetSweep(ctx, ont, at, when)
	}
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

func (s *Scheduler) objectStore() *objstore.Store {
	if s.Objects != nil {
		return s.Objects
	}
	if s.Store != nil && s.Store.Pool != nil {
		return objstore.New(s.Store.Pool)
	}
	return nil
}

func parseWhereMap(raw map[string]any) (*objstore.Where, error) {
	if len(raw) == 0 {
		return nil, nil
	}
	b, err := json.Marshal(raw)
	if err != nil {
		return nil, err
	}
	var w objstore.Where
	if err := json.Unmarshal(b, &w); err != nil {
		return nil, err
	}
	return &w, nil
}

func resolveScheduledObjects(ctx context.Context, pool *pgxpool.Pool, objects *objstore.Store,
	ont *spec.CompiledOntology, at *spec.AutomationType) ([]*objstore.Object, error) {
	sc := at.Trigger.Schedule
	if sc == nil || sc.ObjectSet == nil || objects == nil {
		return nil, nil
	}
	osRef := sc.ObjectSet
	limit := sc.MaxObjectsPerRun
	if limit <= 0 {
		limit = 200
	}
	if limit > 1000 {
		limit = 1000
	}

	var candidates []*objstore.Object
	switch {
	case osRef.ObjectType != "":
		w, err := parseWhereMap(osRef.Where)
		if err != nil {
			return nil, fmt.Errorf("parse schedule.objectSet.where: %w", err)
		}
		objs, _, err := objects.Search(ctx, ont, osRef.ObjectType, objstore.SearchQuery{Where: w, Limit: limit})
		if err != nil {
			return nil, err
		}
		candidates = objs

	case osRef.InterfaceType != "":
		var implTypes []string
		for name, ot := range ont.ObjectTypes {
			if ot != nil && ot.HasMaterializedTable() && ot.ImplementsInterface(osRef.InterfaceType) {
				implTypes = append(implTypes, name)
			}
		}
		slices.Sort(implTypes)
		for _, typ := range implTypes {
			rem := limit - len(candidates)
			if rem <= 0 {
				break
			}
			objs, _, err := objects.Search(ctx, ont, typ, objstore.SearchQuery{Limit: rem})
			if err != nil {
				return nil, err
			}
			candidates = append(candidates, objs...)
		}

	case osRef.SavedObjectSetID != "":
		if pool == nil {
			return nil, errors.New("database pool is required to resolve savedObjectSetId")
		}
		var (
			kind, resultKind, resultType, staticTarget string
			staticPKs                                  []string
			defRaw                                     []byte
		)
		err := tenant.WithReadTx(ctx, pool, func(tx pgx.Tx) error {
			return tx.QueryRow(ctx, `
SELECT kind, result_kind, result_type, static_target_type, static_pks, definition
FROM query.saved_object_set
WHERE org_id = $1 AND ontology = $2 AND id = $3`,
				tenant.OrgFrom(ctx), ont.APIName, osRef.SavedObjectSetID).Scan(
				&kind, &resultKind, &resultType, &staticTarget, &staticPKs, &defRaw)
		})
		if err != nil {
			return nil, fmt.Errorf("resolve savedObjectSetId %q: %w", osRef.SavedObjectSetID, err)
		}
		if strings.EqualFold(kind, "STATIC") {
			targetType := staticTarget
			if targetType == "" {
				targetType = resultType
			}
			refs := make([]objstore.ObjectRef, 0, min(len(staticPKs), limit))
			for _, pk := range staticPKs {
				if len(refs) >= limit {
					break
				}
				refs = append(refs, objstore.ObjectRef{Type: targetType, PK: pk})
			}
			if len(refs) > 0 {
				got, err := objects.GetMany(ctx, ont, refs)
				if err != nil {
					return nil, err
				}
				for _, ref := range refs {
					if o := got[ref]; o != nil {
						candidates = append(candidates, o)
					}
				}
			}
		} else {
			// Dynamic saved object set: extract optional where filter from definition JSON.
			var where *objstore.Where
			if len(defRaw) > 0 {
				var defObj map[string]any
				if json.Unmarshal(defRaw, &defObj) == nil {
					if rawWhere, ok := defObj["where"].(map[string]any); ok {
						where, _ = parseWhereMap(rawWhere)
					} else if filter, ok := defObj["filter"].(map[string]any); ok {
						where, _ = parseWhereMap(filter)
					}
				}
			}
			if strings.EqualFold(resultKind, "INTERFACE_TYPE") {
				for name, ot := range ont.ObjectTypes {
					if ot != nil && ot.HasMaterializedTable() && ot.ImplementsInterface(resultType) && len(candidates) < limit {
						objs, _, err := objects.Search(ctx, ont, name, objstore.SearchQuery{Where: where, Limit: limit - len(candidates)})
						if err != nil {
							return nil, err
						}
						candidates = append(candidates, objs...)
					}
				}
			} else if resultType != "" {
				objs, _, err := objects.Search(ctx, ont, resultType, objstore.SearchQuery{Where: where, Limit: limit})
				if err != nil {
					return nil, err
				}
				candidates = objs
			}
		}
	}

	if strings.TrimSpace(osRef.Condition) == "" {
		return candidates, nil
	}
	cc, err := newConditionCache()
	if err != nil {
		return nil, err
	}
	matched := make([]*objstore.Object, 0, len(candidates))
	for _, obj := range candidates {
		ok, err := cc.eval(at.APIName, osRef.Condition, obj.Props)
		if err != nil {
			return nil, err
		}
		if ok {
			matched = append(matched, obj)
		}
	}
	return matched, nil
}

func (s *Scheduler) fireObjectSetSweep(ctx context.Context, ont *spec.CompiledOntology, at *spec.AutomationType, when time.Time) error {
	sc := at.Trigger.Schedule
	mode := strings.ToUpper(strings.TrimSpace(sc.ExecutionMode))
	if mode == "" {
		mode = "FOR_EACH_OBJECT"
	}

	objs, err := resolveScheduledObjects(ctx, s.Store.Pool, s.objectStore(), ont, at)
	if err != nil {
		return fmt.Errorf("automate schedule %s sweep: %w", at.APIName, err)
	}
	run := launcher{store: s.Store, applier: s.Applier, agents: s.AgentDispatcher, functions: s.Functions, notifier: s.Notifier}
	tickStr := when.UTC().Format(time.RFC3339)

	switch mode {
	case "ONCE":
		claimed, err := claimTick(ctx, s.Store.Pool, ont.APIName, at.APIName, when)
		if err != nil || !claimed {
			return err
		}
		pks := make([]string, 0, len(objs))
		for _, o := range objs {
			pks = append(pks, o.Ref.PK)
		}
		vars := scheduleVars(when)
		vars["objectSet"] = map[string]any{
			"count": len(objs),
			"pks":   pks,
		}
		if err := run.launch(ctx, ont, at, occasion{
			cause:       "schedule:" + tickStr,
			trigger:     "schedule:" + tickStr,
			triggerKind: "SCHEDULE",
			vars:        vars,
		}); err != nil {
			slog.ErrorContext(ctx, "automate: scheduled ONCE objectSet sweep failed", "ontology", ont.APIName, "automation", at.APIName, "err", err)
		}
		return nil

	case "FOR_EACH_OBJECT":
		// Record tick idempotently while relying on automate.schedule_object_run for exact per-object deduplication.
		_, _ = claimTick(ctx, s.Store.Pool, ont.APIName, at.APIName, when)
		for _, obj := range objs {
			claimed, cerr := claimScheduleObjectRun(ctx, s.Store.Pool, ont.APIName, at.APIName, when, obj.Ref.Type, obj.Ref.PK, "FOR_EACH_OBJECT")
			if cerr != nil {
				return cerr
			}
			if !claimed {
				continue
			}
			vars := scheduleVars(when)
			for k, v := range eventVars(Event{ObjectType: obj.Ref.Type, PK: obj.Ref.PK, Op: "SCHEDULE", Object: obj.Props}) {
				vars[k] = v
			}
			lerr := run.launch(ctx, ont, at, occasion{
				cause:       fmt.Sprintf("schedule:%s:%s:%s", tickStr, obj.Ref.Type, obj.Ref.PK),
				trigger:     "schedule:" + tickStr,
				triggerKind: "SCHEDULE",
				objectType:  obj.Ref.Type,
				pk:          obj.Ref.PK,
				vars:        vars,
			})
			if lerr != nil {
				_ = updateScheduleObjectRun(ctx, s.Store.Pool, ont.APIName, at.APIName, when, obj.Ref.Type, obj.Ref.PK, "FAILED", "", lerr.Error())
				slog.ErrorContext(ctx, "automate: scheduled FOR_EACH_OBJECT failed", "ontology", ont.APIName, "automation", at.APIName, "pk", obj.Ref.PK, "err", lerr)
			} else {
				_ = updateScheduleObjectRun(ctx, s.Store.Pool, ont.APIName, at.APIName, when, obj.Ref.Type, obj.Ref.PK, "SUCCEEDED", "", "")
			}
		}
		return nil

	case "ATOMIC_BATCH":
		claimed, err := claimTick(ctx, s.Store.Pool, ont.APIName, at.APIName, when)
		if err != nil || !claimed {
			return err
		}
		if len(objs) == 0 {
			return nil
		}
		if err := verifyAutomationPurposeGrant(ctx, s.Store.Pool, ont.APIName, at); err != nil {
			return err
		}
		actor := action.AutomationActor(at.APIName)
		if p := strings.TrimSpace(at.Purpose); p != "" {
			actor.Purpose = p
			actor.AuthorizedPurposes = []string{p}
			actor.RequestedPurpose = p
		}
		var claimedObjs []*objstore.Object
		reqs := make([]action.ApplyRequest, 0, len(objs))
		for _, obj := range objs {
			ok, cerr := claimScheduleObjectRun(ctx, s.Store.Pool, ont.APIName, at.APIName, when, obj.Ref.Type, obj.Ref.PK, "ATOMIC_BATCH")
			if cerr != nil {
				return cerr
			}
			if !ok {
				continue
			}
			vars := scheduleVars(when)
			for k, v := range eventVars(Event{ObjectType: obj.Ref.Type, PK: obj.Ref.PK, Op: "SCHEDULE", Object: obj.Props}) {
				vars[k] = v
			}
			params, rerr := renderParams(at.Action.Parameters, vars)
			if rerr != nil {
				_ = updateScheduleObjectRun(ctx, s.Store.Pool, ont.APIName, at.APIName, when, obj.Ref.Type, obj.Ref.PK, "FAILED", "", rerr.Error())
				return rerr
			}
			bindPolymorphicActionParams(ont, at, obj.Ref.Type, obj.Ref.PK, params)
			claimedObjs = append(claimedObjs, obj)
			reqs = append(reqs, action.ApplyRequest{
				ActionType:     at.Action.Type,
				Parameters:     params,
				Mode:           action.ModeApply,
				Actor:          actor,
				CausalDepth:    1,
				IdempotencyKey: fmt.Sprintf("auto:%s:%s:schedule:%s:%s:%s", ont.APIName, at.APIName, tickStr, obj.Ref.Type, obj.Ref.PK),
			})
		}
		if len(reqs) == 0 {
			return nil
		}

		var results []*action.ApplyResult
		var batchErr error
		if ba, ok := s.Applier.(BatchApplier); ok {
			results, batchErr = ba.ApplyBatchAtomic(ctx, reqs)
		} else {
			for _, rq := range reqs {
				res, aerr := s.Applier.Apply(ctx, rq)
				if aerr != nil {
					batchErr = aerr
					break
				}
				results = append(results, res)
			}
		}

		status := "COMMITTED"
		errMsg := ""
		if batchErr != nil {
			status = "FAILED"
			errMsg = batchErr.Error()
		}
		for i, obj := range claimedObjs {
			rid := ""
			rowSt := "SUCCEEDED"
			if batchErr != nil {
				rowSt = "FAILED"
			} else if i < len(results) && results[i] != nil {
				rid = results[i].ActionRID
				if results[i].Status == action.StatusPendingApproval {
					rowSt = "PENDING_APPROVAL"
				}
			}
			_ = updateScheduleObjectRun(ctx, s.Store.Pool, ont.APIName, at.APIName, when, obj.Ref.Type, obj.Ref.PK, rowSt, rid, errMsg)
		}
		summaryRID := ""
		if len(results) > 0 && results[0] != nil {
			summaryRID = results[0].ActionRID
		}
		_ = s.Store.RecordRun(ctx, RunOutcome{
			Ontology:   ont.APIName,
			Automation: at.APIName,
			Trigger:    "schedule:" + tickStr,
			ActionRID:  summaryRID,
			Status:     status,
			Error:      errMsg,
			Cause:      "schedule:" + tickStr + ":atomic_batch",
		})
		return batchErr
	}
	return nil
}

// claimTick reports whether this call is the one that gets to run (ontology, name, when): true only for
// the first INSERT across every scheduler instance and every retry.
func claimTick(ctx context.Context, pool *pgxpool.Pool, ontology, name string, when time.Time) (claimed bool, err error) {
	err = tenant.WithTx(ctx, pool, func(tx pgx.Tx) error {
		tag, err := tx.Exec(ctx, `
INSERT INTO automate.schedule_tick (org_id, ontology, automation, scheduled_at) VALUES ($1, $2, $3, $4)
ON CONFLICT (org_id, ontology, automation, scheduled_at) DO NOTHING`, tenant.OrgFrom(ctx), ontology, name, when.UTC())
		claimed = tag.RowsAffected() == 1
		return err
	})
	return claimed && err == nil, err
}

func claimScheduleObjectRun(ctx context.Context, pool *pgxpool.Pool, ontology, automation string, when time.Time,
	objectType, pk, mode string) (claimed bool, err error) {
	err = tenant.WithTx(ctx, pool, func(tx pgx.Tx) error {
		tag, err := tx.Exec(ctx, `
INSERT INTO automate.schedule_object_run
  (org_id, ontology, automation, scheduled_at, object_type, object_pk, execution_mode, status)
VALUES ($1, $2, $3, $4, $5, $6, $7, 'CLAIMED')
ON CONFLICT (org_id, ontology, automation, scheduled_at, object_type, object_pk) DO NOTHING`,
			tenant.OrgFrom(ctx), ontology, automation, when.UTC(), objectType, pk, mode)
		claimed = tag.RowsAffected() == 1
		return err
	})
	return claimed && err == nil, err
}

func updateScheduleObjectRun(ctx context.Context, pool *pgxpool.Pool, ontology, automation string, when time.Time,
	objectType, pk, status, actionRID, errSummary string) error {
	return tenant.WithTx(ctx, pool, func(tx pgx.Tx) error {
		_, err := tx.Exec(ctx, `
UPDATE automate.schedule_object_run
SET status = $7, action_rid = $8, error_summary = $9
WHERE org_id = $1 AND ontology = $2 AND automation = $3 AND scheduled_at = $4
  AND object_type = $5 AND object_pk = $6`,
			tenant.OrgFrom(ctx), ontology, automation, when.UTC(), objectType, pk, status, actionRID, errSummary)
		return err
	})
}
