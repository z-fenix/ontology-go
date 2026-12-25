package automate

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"slices"
	"sync"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/acme/ontology/internal/objstore"
	"github.com/acme/ontology/internal/spec"
	"github.com/acme/ontology/internal/tenant"
)

// Watcher runs the automations whose trigger is a condition rather than a change: the size of an object set
// reaching a threshold, or the metric of a time series leaving its range. It evaluates them again and again and
// runs the automation when the condition begins to hold, not while it goes on holding.
//
// Which conditions hold is kept in automate.trigger_state. A replica that takes over or restarts therefore neither
// repeats a run nor misses one: the beginning is stored first, and stays open until the automation has run for it.
// The first evaluation of an automation only takes stock; a condition that holds by then does not run it.
type Watcher struct {
	Store           *Store
	Objects         *objstore.Store
	Ontologies      OntologySource
	Applier         Applier
	AgentDispatcher *AgentTaskDispatcher
	Series          SeriesReader
	// Tick is how often the watcher looks for automations that are due (default 10s).
	Tick time.Duration
	// Interval is the time between two evaluations of an automation that names none (default 1m).
	Interval time.Duration

	once sync.Once
	cond *conditionCache
}

const (
	// watchLease is how long an evaluation may go without a sign of life before another replica takes over.
	watchLease = 2 * time.Minute
	// maxWatches is how many automations of one ontology a process evaluates at the same time.
	maxWatches = 4
	// seriesPage objects are read with seriesRequests requests at a time, well within watchLease.
	seriesPage     = 100
	seriesRequests = 8
	setPage        = 1000
)

// Run evaluates until ctx is cancelled.
func (w *Watcher) Run(ctx context.Context) {
	tick := w.Tick
	if tick <= 0 {
		tick = 10 * time.Second
	}
	t := time.NewTicker(tick)
	defer t.Stop()
	for {
		if err := w.checkOnce(ctx); err != nil && ctx.Err() == nil {
			slog.WarnContext(ctx, "automate: evaluating triggers failed", "err", err)
		}
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		}
	}
}

// watched describes what the trigger of at observes; "" when changes or a schedule trigger it.
func watched(at *spec.AutomationType) string {
	switch {
	case at.Trigger.ObjectSet != nil && at.Trigger.ObjectSet.Mode == "THRESHOLD":
		if at.Trigger.ObjectSet.InterfaceType != "" {
			return "iset:" + at.Trigger.ObjectSet.InterfaceType
		}
		return "set:" + at.Trigger.ObjectSet.ObjectType
	case at.Trigger.TimeSeries != nil:
		return "series:" + at.Trigger.TimeSeries.ObjectType + "." + at.Trigger.TimeSeries.Property
	}
	return ""
}

func (w *Watcher) checkOnce(ctx context.Context) error {
	ont, err := w.Ontologies.Active(ctx)
	if err != nil {
		return err
	}
	w.once.Do(func() { w.cond, err = newConditionCache() })
	if w.cond == nil {
		return fmt.Errorf("automation conditions are not available: %w", err)
	}
	var mu sync.Mutex
	var failed []error
	var wg sync.WaitGroup
	slots := make(chan struct{}, maxWatches)
	for _, name := range slices.Sorted(maps.Keys(ont.Automations)) {
		at := ont.Automations[name]
		if !at.Enabled || watched(at) == "" {
			continue
		}
		slots <- struct{}{}
		wg.Go(func() {
			defer func() { <-slots }()
			if err := w.watch(ctx, ont, at); err != nil {
				mu.Lock()
				defer mu.Unlock()
				failed = append(failed, fmt.Errorf("automation %s: %w", at.APIName, err))
			}
		})
	}
	wg.Wait()
	return errors.Join(failed...)
}

// watch evaluates at when it is due, and runs it for the episodes that began and have not been handled.
func (w *Watcher) watch(ctx context.Context, ont *spec.CompiledOntology, at *spec.AutomationType) (err error) {
	interval := w.Interval
	if interval <= 0 {
		interval = time.Minute
	}
	var cooldown time.Duration
	if tr := at.Trigger.ObjectSet; tr != nil && tr.PollIntervalSeconds > 0 {
		interval = time.Duration(tr.PollIntervalSeconds) * time.Second
	}
	if tr := at.Trigger.TimeSeries; tr != nil {
		cooldown = time.Duration(tr.CooldownMinutes) * time.Minute
	}
	l, err := w.Store.claimWatch(ctx, ont.APIName, at.APIName, watched(at), interval, cooldown)
	if err != nil || l == nil {
		return err
	}
	evaluated := false
	defer func() {
		err = errors.Join(err, l.release(context.WithoutCancel(ctx), evaluated))
	}()
	// An automation that cannot run now does not keep its condition from being evaluated.
	runErr := w.runPending(ctx, ont, at, l)
	if !l.due || errors.Is(runErr, errLeaseLost) {
		return runErr
	}
	if at.Trigger.TimeSeries != nil {
		err = w.evaluateSeries(ctx, ont, at, l)
	} else {
		err = w.evaluateSet(ctx, ont, at, l)
	}
	if evaluated = err == nil; !evaluated || runErr != nil {
		return errors.Join(runErr, err)
	}
	return w.runPending(ctx, ont, at, l)
}

func (w *Watcher) evaluateSet(ctx context.Context, ont *spec.CompiledOntology, at *spec.AutomationType, l *watchLeaseHeld) error {
	tr := at.Trigger.ObjectSet
	rawTypes := targetObjectTypesFor(ont, tr.ObjectType, tr.InterfaceType)
	slices.Sort(rawTypes)
	var targetTypes []string
	for _, tn := range rawTypes {
		if ot := ont.ObjectTypes[tn]; ot != nil && !ot.IsVirtual() {
			targetTypes = append(targetTypes, tn)
		}
	}
	if len(targetTypes) == 0 {
		subject := tr.ObjectType
		if subject == "" {
			subject = "@" + tr.InterfaceType
		}
		return fmt.Errorf("objects of %s are not stored here and cannot be watched", subject)
	}
	wheres := make(map[string]*objstore.Where, len(targetTypes))
	allPushdown := true
	for _, tn := range targetTypes {
		where, ok := TranslateConditionToWhere(ont.ObjectTypes[tn], tr.Condition)
		if !ok {
			allPushdown = false
			break
		}
		wheres[tn] = where
	}
	if allPushdown {
		matched := 0
		for _, tn := range targetTypes {
			if err := l.renew(ctx); err != nil {
				return err
			}
			rows, _, err := w.Objects.Aggregate(ctx, ont, tn, objstore.AggQuery{
				Where:   wheres[tn],
				Metrics: []objstore.Metric{{Op: "count", Name: "n"}},
			})
			if err != nil {
				return err
			}
			matched += extractAggCount(rows)
		}
		active := tr.ThresholdValue != nil && CompareThreshold(float64(matched), tr.ThresholdOp, float64(*tr.ThresholdValue))
		slog.DebugContext(ctx, "automate: evaluated threshold trigger via SQL aggregate pushdown",
			"ontology", ont.APIName, "automation", at.APIName, "evaluationMode", EvalModeSQLAggregate, "matched", matched, "active", active)
		return l.save(ctx, []observation{{active: active, metric: float64(matched)}})
	}
	var set setEvaluation
	for _, tn := range targetTypes {
		if err := w.eachObject(ctx, ont, tn, setPage, l, func(objs []*objstore.Object) error {
			for _, o := range objs {
				set.add(w.cond, at, o.Props)
			}
			return nil
		}); err != nil {
			return err
		}
	}
	if err := set.check(); err != nil {
		return err
	}
	slog.DebugContext(ctx, "automate: evaluated threshold trigger via CEL scan fallback",
		"ontology", ont.APIName, "automation", at.APIName, "evaluationMode", EvalModeCELScan, "matched", set.matched)
	return l.save(ctx, []observation{{active: set.reached(tr), metric: float64(set.matched)}})
}

func (w *Watcher) evaluateSeries(ctx context.Context, ont *spec.CompiledOntology, at *spec.AutomationType, l *watchLeaseHeld) error {
	tr := at.Trigger.TimeSeries
	unread := 0
	var unreadErr error
	if err := w.eachObject(ctx, ont, tr.ObjectType, seriesPage, l, func(objs []*objstore.Object) error {
		obs := make([]observation, len(objs))
		errs := make([]error, len(objs))
		slots := make(chan struct{}, seriesRequests)
		var wg sync.WaitGroup
		for i, o := range objs {
			slots <- struct{}{}
			wg.Go(func() {
				defer func() { <-slots }()
				value, ok, err := w.Series.metric(ctx, ont, o, tr)
				errs[i] = err
				obs[i] = observation{pk: o.Ref.PK, unknown: err != nil, empty: !ok,
					active: ok && CompareThreshold(value, tr.Op, tr.Threshold), metric: value}
			})
		}
		wg.Wait()
		if err := ctx.Err(); err != nil {
			return err
		}
		for _, err := range errs {
			if err != nil {
				unread++
				unreadErr = err
			}
		}
		return l.save(ctx, obs)
	}); err != nil {
		return err
	}
	if unread > 0 {
		slog.WarnContext(ctx, "automate: some series could not be read; their state is unchanged",
			"ontology", ont.APIName, "automation", at.APIName, "series", unread, "err", unreadErr)
	}
	return l.forgetDeleted(ctx, func(pks []string) (map[string]bool, error) {
		refs := make([]objstore.ObjectRef, len(pks))
		for i, pk := range pks {
			refs[i] = objstore.ObjectRef{Type: tr.ObjectType, PK: pk}
		}
		found, err := w.Objects.GetManyScoped(ctx, ont, refs, nil)
		live := make(map[string]bool, len(found))
		for ref := range found {
			live[ref.PK] = true
		}
		return live, err
	})
}

// eachObject pages through the live objects of typ, keeping the lease alive.
func (w *Watcher) eachObject(ctx context.Context, ont *spec.CompiledOntology, typ string, size int, l *watchLeaseHeld, fn func([]*objstore.Object) error) error {
	if ot := ont.ObjectTypes[typ]; ot == nil || ot.IsVirtual() {
		return fmt.Errorf("objects of type %s are not stored here and cannot be watched", typ)
	}
	page := objstore.Page{Size: size}
	for {
		if err := l.renew(ctx); err != nil {
			return err
		}
		objs, next, err := w.Objects.Find(ctx, ont, typ, objstore.Filter{}, page)
		if err != nil {
			return err
		}
		if err := fn(objs); err != nil {
			return err
		}
		if next == "" {
			return nil
		}
		page.Token = next
	}
}

// runPending runs at once for every open episode.
func (w *Watcher) runPending(ctx context.Context, ont *spec.CompiledOntology, at *spec.AutomationType, l *watchLeaseHeld) error {
	run := launcher{store: w.Store, applier: w.Applier, agents: w.AgentDispatcher}
	for {
		episodes, err := l.pending(ctx)
		if err != nil || len(episodes) == 0 {
			return err
		}
		for _, ep := range episodes {
			if at.Trigger.TimeSeries != nil {
				err = w.runForObject(ctx, ont, at, ep, run)
			} else {
				err = w.runForSet(ctx, ont, at, ep, run, l)
			}
			if err != nil {
				return err
			}
			if err := l.finish(ctx, ep); err != nil {
				return err
			}
			if err := l.renew(ctx); err != nil {
				return err
			}
		}
	}
}

func (w *Watcher) runForObject(ctx context.Context, ont *spec.CompiledOntology, at *spec.AutomationType, ep episode, run launcher) error {
	tr := at.Trigger.TimeSeries
	o := occasion{
		cause: fmt.Sprintf("episode:%d", ep.id), trigger: "timeseries:" + tr.ObjectType + ":" + ep.pk + ":" + tr.Property,
		triggerKind: "TIMESERIES", objectType: tr.ObjectType, pk: ep.pk,
	}
	props, err := currentProps(ctx, w.Objects, ont, objstore.ObjectRef{Type: tr.ObjectType, PK: ep.pk})
	if err != nil {
		return err
	}
	if props == nil {
		return run.skip(ctx, ont, at, o, "the object no longer exists")
	}
	o.vars = eventVars(Event{ObjectType: tr.ObjectType, PK: ep.pk, Op: "MODIFY", Object: props})
	o.vars["metricValue"] = ep.metric
	return run.launch(ctx, ont, at, o)
}

// runForSet runs at for an object set that reached its threshold: once for every member when the templates of at
// refer to an object (as {{pk}} or {{ref}} does, or when an objectRef<@Interface> action parameter is auto-bound),
// otherwise once.
func (w *Watcher) runForSet(ctx context.Context, ont *spec.CompiledOntology, at *spec.AutomationType, ep episode, run launcher, l *watchLeaseHeld) error {
	tr := at.Trigger.ObjectSet
	subject := tr.ObjectType
	if subject == "" {
		subject = "@" + tr.InterfaceType
	}
	o := occasion{
		cause: fmt.Sprintf("episode:%d", ep.id), trigger: "objectSet:" + subject + ":THRESHOLD",
		triggerKind: "OBJECT_SET", objectType: tr.ObjectType,
	}
	o.vars = eventVars(Event{ObjectType: tr.ObjectType, Op: "MODIFY"})
	for _, perObject := range []string{"pk", "primaryKey", "ref", "object", "previous"} {
		delete(o.vars, perObject)
	}
	needsPerMember := !rendersWith(at, o.vars) || needsPolymorphicMemberBinding(ont, at)
	if !needsPerMember {
		return run.launch(ctx, ont, at, o)
	}
	targetTypes := targetObjectTypesFor(ont, tr.ObjectType, tr.InterfaceType)
	slices.Sort(targetTypes)
	for _, tn := range targetTypes {
		if ot := ont.ObjectTypes[tn]; ot == nil || ot.IsVirtual() {
			continue
		}
		if err := w.eachObject(ctx, ont, tn, setPage, l, func(objs []*objstore.Object) error {
			var set setEvaluation
			for _, obj := range objs {
				if !set.add(w.cond, at, obj.Props) {
					continue
				}
				member := o
				member.objectType = tn
				if tr.InterfaceType != "" {
					member.cause += ":" + tn + ":" + obj.Ref.PK
				} else {
					member.cause += ":" + obj.Ref.PK
				}
				member.pk = obj.Ref.PK
				member.vars = eventVars(Event{ObjectType: tn, PK: obj.Ref.PK, Op: "MODIFY", Object: obj.Props})
				if err := run.launch(ctx, ont, at, member); err != nil {
					return err
				}
				if err := l.renew(ctx); err != nil {
					return err
				}
			}
			return nil
		}); err != nil {
			return err
		}
	}
	return nil
}

func needsPolymorphicMemberBinding(ont *spec.CompiledOntology, at *spec.AutomationType) bool {
	if ont == nil || at == nil || at.Trigger.ObjectSet == nil || at.Trigger.ObjectSet.InterfaceType == "" {
		return false
	}
	if at.Effect != nil && at.Effect.AgentTask != nil {
		return false
	}
	act := ont.ActionTypes[at.Action.Type]
	if act == nil {
		return false
	}
	iface := at.Trigger.ObjectSet.InterfaceType
	it := ont.InterfaceTypes[iface]
	for pName, pSpec := range act.Parameters {
		if pSpec.Type.Kind == spec.KindObjectRef && pSpec.Type.Interface != "" {
			if pSpec.Type.Interface == iface || (it != nil && it.ExtendsInterface(pSpec.Type.Interface)) {
				if _, explicit := at.Action.Parameters[pName]; !explicit {
					return true
				}
			}
		}
	}
	return false
}

// rendersWith reports whether vars are all that the templates of at refer to.
func rendersWith(at *spec.AutomationType, vars map[string]any) bool {
	if at.Effect != nil && at.Effect.AgentTask != nil {
		_, err := renderOne(at.Effect.AgentTask.Prompt, vars)
		return err == nil
	}
	_, err := renderParams(at.Action.Parameters, vars)
	return err == nil
}

// observation is the result of evaluating the condition for one object, or for a whole set (pk "").
type observation struct {
	pk      string
	active  bool
	metric  float64
	empty   bool // the series has no value; that does not end an episode
	unknown bool // the series could not be read
}

// episode is one time a condition began to hold.
type episode struct {
	id     int64
	pk     string
	metric float64
}

// watchLeaseHeld is the right to evaluate one automation.
type watchLeaseHeld struct {
	store      *Store
	ontology   string
	automation string
	owner      string
	cooldown   time.Duration
	due        bool // the interval has passed; otherwise there are only open episodes
	baseline   bool // the automation was evaluated before
}

// claimWatch returns a lease when the automation is due or has open episodes and no other replica works on it.
func (s *Store) claimWatch(ctx context.Context, ontology, automation, subject string, interval, cooldown time.Duration) (*watchLeaseHeld, error) {
	l := &watchLeaseHeld{store: s, ontology: ontology, automation: automation, owner: newAutoID("watch"), cooldown: cooldown}
	claimed := false
	err := l.tx(ctx, func(tx pgx.Tx, org string) error {
		if _, err := tx.Exec(ctx, `
INSERT INTO automate.trigger_watch (org_id, ontology, automation, subject) VALUES ($1, $2, $3, $4) ON CONFLICT DO NOTHING`,
			org, ontology, automation, subject); err != nil {
			return err
		}
		var free, open bool
		var before string
		if err := tx.QueryRow(ctx, `
SELECT w.subject, w.baseline, w.lease_until IS NULL OR w.lease_until < now(), w.checked_at IS NULL OR w.checked_at <= now() - $4::interval,
  EXISTS (SELECT 1 FROM automate.trigger_state s WHERE s.org_id = $1 AND s.ontology = $2 AND s.automation = $3 AND s.fired_episode < s.episode)
FROM automate.trigger_watch w WHERE w.org_id = $1 AND w.ontology = $2 AND w.automation = $3 FOR UPDATE`,
			org, ontology, automation, interval).Scan(&before, &l.baseline, &free, &l.due, &open); err != nil {
			return err
		}
		if before != subject {
			if _, err := tx.Exec(ctx, `DELETE FROM automate.trigger_state WHERE org_id = $1 AND ontology = $2 AND automation = $3`, org, ontology, automation); err != nil {
				return err
			}
			l.baseline, l.due = false, true
		}
		if claimed = free && (l.due || open); !claimed {
			return nil
		}
		_, err := tx.Exec(ctx, `
UPDATE automate.trigger_watch SET subject = $4, baseline = $5, lease_owner = $6, lease_until = now() + $7::interval
WHERE org_id = $1 AND ontology = $2 AND automation = $3`, org, ontology, automation, subject, l.baseline, l.owner, watchLease)
		return err
	})
	if err != nil || !claimed {
		return nil, err
	}
	return l, nil
}

func (l *watchLeaseHeld) tx(ctx context.Context, fn func(tx pgx.Tx, org string) error) error {
	return tenant.WithTx(ctx, l.store.Pool, func(tx pgx.Tx) error { return fn(tx, tenant.OrgFrom(ctx)) })
}

// renew extends the lease. It fails when another replica has taken over.
func (l *watchLeaseHeld) renew(ctx context.Context) error {
	return l.tx(ctx, func(tx pgx.Tx, org string) error {
		tag, err := tx.Exec(ctx, `
UPDATE automate.trigger_watch SET lease_until = now() + $5::interval
WHERE org_id = $1 AND ontology = $2 AND automation = $3 AND lease_owner = $4`, org, l.ontology, l.automation, l.owner, watchLease)
		if err == nil && tag.RowsAffected() == 0 {
			err = errLeaseLost
		}
		return err
	})
}

// release gives the lease up. After a failed evaluation the next one waits for the interval too, but the first
// evaluation counts as done only when it covered every object.
func (l *watchLeaseHeld) release(ctx context.Context, evaluated bool) error {
	return l.tx(ctx, func(tx pgx.Tx, org string) error {
		_, err := tx.Exec(ctx, `
UPDATE automate.trigger_watch SET lease_owner = NULL, lease_until = NULL, baseline = baseline OR $5,
  checked_at = CASE WHEN $6 THEN now() ELSE checked_at END
WHERE org_id = $1 AND ontology = $2 AND automation = $3 AND lease_owner = $4`, org, l.ontology, l.automation, l.owner, evaluated, l.due)
		return err
	})
}

// save stores what was observed. A condition that begins to hold opens an episode, except in the first evaluation
// of the automation. A condition that ends during the cooldown of the last run closes its episode unhandled.
func (l *watchLeaseHeld) save(ctx context.Context, obs []observation) error {
	var pks, idle, unknown []string
	var active []bool
	var metrics []float64
	for _, o := range obs {
		switch {
		case o.unknown:
			if !l.baseline { // remember that this object was there from the start
				unknown = append(unknown, o.pk)
			}
		case o.empty:
			idle = append(idle, o.pk)
		default:
			pks, active, metrics = append(pks, o.pk), append(active, o.active), append(metrics, o.metric)
		}
	}
	return l.tx(ctx, func(tx pgx.Tx, org string) error {
		if len(pks) > 0 {
			if _, err := tx.Exec(ctx, `
INSERT INTO automate.trigger_state AS s (org_id, ontology, automation, pk, active, metric, episode)
SELECT $1, $2, $3, o.pk, o.active, o.metric, CASE WHEN o.active AND $7 THEN nextval('automate.trigger_episode') ELSE 0 END
FROM unnest($4::text[], $5::boolean[], $6::float8[]) AS o(pk, active, metric)
ON CONFLICT (org_id, ontology, automation, pk) DO UPDATE SET
  active = EXCLUDED.active, metric = EXCLUDED.metric, changed_at = now(),
  episode = CASE WHEN EXCLUDED.active AND s.active IS FALSE THEN nextval('automate.trigger_episode') ELSE s.episode END,
  fired_episode = CASE WHEN NOT EXCLUDED.active AND s.last_fired_at > now() - $8::interval THEN s.episode ELSE s.fired_episode END
WHERE s.active IS DISTINCT FROM EXCLUDED.active`,
				org, l.ontology, l.automation, pks, active, metrics, l.baseline, l.cooldown); err != nil {
				return err
			}
		}
		const add = `INSERT INTO automate.trigger_state (org_id, ontology, automation, pk, active)
SELECT $1, $2, $3, pk, $5 FROM unnest($4::text[]) AS pk ON CONFLICT DO NOTHING`
		if len(idle) > 0 {
			if _, err := tx.Exec(ctx, add, org, l.ontology, l.automation, idle, false); err != nil {
				return err
			}
		}
		if len(unknown) > 0 {
			if _, err := tx.Exec(ctx, add, org, l.ontology, l.automation, unknown, nil); err != nil {
				return err
			}
		}
		return nil
	})
}

// pending returns open episodes whose cooldown is over.
func (l *watchLeaseHeld) pending(ctx context.Context) (out []episode, err error) {
	err = l.tx(ctx, func(tx pgx.Tx, org string) error {
		rows, err := tx.Query(ctx, `
SELECT episode, pk, COALESCE(metric, 0) FROM automate.trigger_state
WHERE org_id = $1 AND ontology = $2 AND automation = $3 AND fired_episode < episode
  AND (last_fired_at IS NULL OR last_fired_at <= now() - $4::interval)
ORDER BY episode LIMIT 500`, org, l.ontology, l.automation, l.cooldown)
		if err != nil {
			return err
		}
		out, err = pgx.CollectRows(rows, func(row pgx.CollectableRow) (ep episode, err error) {
			err = row.Scan(&ep.id, &ep.pk, &ep.metric)
			return ep, err
		})
		return err
	})
	return out, err
}

func (l *watchLeaseHeld) finish(ctx context.Context, ep episode) error {
	return l.tx(ctx, func(tx pgx.Tx, org string) error {
		_, err := tx.Exec(ctx, `
UPDATE automate.trigger_state SET fired_episode = GREATEST(fired_episode, $5), last_fired_at = now()
WHERE org_id = $1 AND ontology = $2 AND automation = $3 AND pk = $4`, org, l.ontology, l.automation, ep.pk, ep.id)
		return err
	})
}

// forgetDeleted drops the state of objects that live reports as gone.
func (l *watchLeaseHeld) forgetDeleted(ctx context.Context, live func(pks []string) (map[string]bool, error)) error {
	after := ""
	for {
		if err := l.renew(ctx); err != nil {
			return err
		}
		var pks []string
		if err := l.tx(ctx, func(tx pgx.Tx, org string) error {
			rows, err := tx.Query(ctx, `
SELECT pk FROM automate.trigger_state WHERE org_id = $1 AND ontology = $2 AND automation = $3 AND pk > $4 ORDER BY pk LIMIT $5`,
				org, l.ontology, l.automation, after, setPage)
			if err != nil {
				return err
			}
			pks, err = pgx.CollectRows(rows, pgx.RowTo[string])
			return err
		}); err != nil || len(pks) == 0 {
			return err
		}
		found, err := live(pks)
		if err != nil {
			return err
		}
		gone := slices.DeleteFunc(slices.Clone(pks), func(pk string) bool { return found[pk] })
		if len(gone) > 0 {
			if err := l.tx(ctx, func(tx pgx.Tx, org string) error {
				_, err := tx.Exec(ctx, `DELETE FROM automate.trigger_state WHERE org_id = $1 AND ontology = $2 AND automation = $3 AND pk = ANY($4)`,
					org, l.ontology, l.automation, gone)
				return err
			}); err != nil {
				return err
			}
		}
		if len(pks) < setPage {
			return nil
		}
		after = pks[len(pks)-1]
	}
}
