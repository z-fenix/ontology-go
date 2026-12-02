package automate

import (
	"context"
	"log/slog"
	"strings"
	"time"

	"github.com/acme/ontology/internal/objstore"
	"github.com/acme/ontology/internal/spec"
)

// Poller drives event-triggered automations from edits.outbox.
type Poller struct {
	Store      *Store
	Objects    *objstore.Store
	Ontologies OntologySource
	Applier    Applier
	// Interval between polls when the outbox is caught up (default 2s).
	Interval time.Duration
	// BatchSize is the most outbox rows read per poll (default 200).
	BatchSize int

	cond *conditionCache
}

// Run polls until ctx is cancelled.
func (p *Poller) Run(ctx context.Context) {
	interval, batch := p.Interval, p.BatchSize
	if interval <= 0 {
		interval = 2 * time.Second
	}
	if batch <= 0 {
		batch = 200
	}
	t := time.NewTicker(interval)
	defer t.Stop()
	for {
		n, err := p.pollOnce(ctx, batch)
		switch {
		case err != nil && ctx.Err() == nil:
			slog.WarnContext(ctx, "automate: poll failed", "err", err)
		case n > 0:
			slog.InfoContext(ctx, "automate: processed outbox rows", "count", n)
		}
		if n == batch {
			continue // more rows likely waiting; do not wait out the interval
		}
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		}
	}
}

// pollOnce processes up to batch outbox rows and returns how many it read.
func (p *Poller) pollOnce(ctx context.Context, batch int) (int, error) {
	ont, err := p.Ontologies.Active(ctx)
	if err != nil {
		return 0, err
	}
	if p.cond == nil {
		p.cond, err = newConditionCache()
		if err != nil {
			return 0, err
		}
	}
	types := eventObjectTypes(ont)
	cursor, err := p.Store.Cursor(ctx)
	if err != nil {
		return 0, err
	}
	rows, err := p.Store.PollOutbox(ctx, cursor, types, batch)
	if err != nil {
		return 0, err
	}
	for _, row := range rows {
		if err := p.handle(ctx, ont, row); err != nil {
			slog.ErrorContext(ctx, "automate: handling outbox row failed; advancing past it anyway",
				"outboxId", row.ID, "objectType", row.ObjectType, "pk", row.PK, "err", err)
		}
		if err := p.Store.AdvanceCursor(ctx, row.ID); err != nil {
			return len(rows), err
		}
	}
	return len(rows), nil
}

// eventObjectTypes lists the object types any enabled event-triggered automation watches.
func eventObjectTypes(ont *spec.CompiledOntology) []string {
	seen := map[string]bool{}
	var out []string
	for _, at := range ont.Automations {
		if at.Enabled && at.Trigger.Event != nil && !seen[at.Trigger.Event.ObjectType] {
			seen[at.Trigger.Event.ObjectType] = true
			out = append(out, at.Trigger.Event.ObjectType)
		}
	}
	return out
}

// handle evaluates every matching automation against one outbox row (a DELETE's object is no
// longer in obj.*, so Event.Object is empty for it: conditions and {{object.*}} templates do not
// resolve past the top level, which lookupPath reports as a normal render error, recorded as a
// SKIPPED run rather than failing the poll).
func (p *Poller) handle(ctx context.Context, ont *spec.CompiledOntology, row outboxRow) error {
	ev := Event{ObjectType: row.ObjectType, PK: row.PK, Op: strings.ToUpper(row.Op)}
	if ev.Op != "DELETE" {
		obj, err := p.Objects.Get(ctx, ont, objstore.ObjectRef{Type: row.ObjectType, PK: row.PK})
		if err == nil { // a since-deleted or since-renamed-type object just means an empty Object
			ev.Object = obj.Props
		}
	}
	if ev.Object == nil {
		ev.Object = map[string]any{}
	}
	trigger := "event:" + ev.ObjectType + ":" + ev.PK + ":" + ev.Op
	for _, at := range ont.Automations {
		if !at.Enabled || !matchesEvent(at, ev) {
			continue
		}
		ok, err := p.cond.eval(at.APIName, condOf(at), ev.Object)
		if err != nil {
			_ = p.Store.RecordRun(ctx, RunOutcome{Automation: at.APIName, Trigger: trigger, Status: "SKIPPED", Error: err.Error()})
			continue
		}
		if !ok {
			continue
		}
		p.invoke(ctx, at, eventVars(ev), trigger)
	}
	return nil
}

func condOf(at *spec.AutomationType) string {
	if at.Trigger.Event == nil {
		return ""
	}
	return at.Trigger.Event.Condition
}

func (p *Poller) invoke(ctx context.Context, at *spec.AutomationType, vars map[string]any, trigger string) {
	params, err := renderParams(at.Action.Parameters, vars)
	if err != nil {
		_ = p.Store.RecordRun(ctx, RunOutcome{Automation: at.APIName, Trigger: trigger, Status: "SKIPPED", Error: err.Error()})
		return
	}
	res, err := Run(ctx, p.Applier, at, params)
	out := RunOutcome{Automation: at.APIName, Trigger: trigger}
	switch {
	case err != nil:
		out.Status, out.Error = "FAILED", err.Error()
	default:
		out.Status, out.ActionRID = res.Status, res.ActionRID
	}
	if err := p.Store.RecordRun(ctx, out); err != nil {
		slog.ErrorContext(ctx, "automate: recording run failed", "automation", at.APIName, "err", err)
	}
}
