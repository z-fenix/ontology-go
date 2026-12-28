package automate

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"os"
	"slices"
	"strings"
	"time"

	"github.com/acme/ontology/internal/objstore"
	"github.com/acme/ontology/internal/outbox"
	"github.com/acme/ontology/internal/platform/metrics"
	"github.com/acme/ontology/internal/spec"
)

// Poller drives event-triggered automations from edits.outbox using leased virtual partitions.
type Poller struct {
	Store           *Store
	Objects         *objstore.Store
	Ontologies      OntologySource
	Applier         Applier
	AgentDispatcher *AgentTaskDispatcher
	Functions       FunctionInvoker
	Notifier        StepNotifier
	// Interval between polls when the outbox is caught up (default 2s).
	Interval time.Duration
	// BatchSize is the most outbox rows read per poll (default 200).
	BatchSize int
	// Partitions is the number of virtual hash partitions across edits.outbox (default 16).
	Partitions int
	// MaxPartitions caps how many partitions this replica claims (0 = all available).
	MaxPartitions int
	// LeaseDuration is how long a partition lease stays valid without renewal (default 15s).
	LeaseDuration time.Duration
	// InstanceID uniquely identifies this replica in automate.partition_cursor.lease_owner.
	InstanceID string
	// SettleWait is how long a poll waits for transactions that are still writing changes (default 2s).
	SettleWait time.Duration
	// MaxDepth bounds recursive automation chains (default DefaultMaxCausalDepth = 5).
	MaxDepth int

	cond *conditionCache
}

func (p *Poller) ownerID() string {
	if p.InstanceID != "" {
		return p.InstanceID
	}
	host, _ := os.Hostname()
	var b [4]byte
	_, _ = rand.Read(b[:])
	p.InstanceID = fmt.Sprintf("%s:%d:%s", host, os.Getpid(), hex.EncodeToString(b[:]))
	return p.InstanceID
}

func (p *Poller) numPartitions() int {
	if p.Partitions <= 0 {
		return DefaultPartitions
	}
	return p.Partitions
}

func (p *Poller) maxDepth() int {
	if p.MaxDepth <= 0 {
		return DefaultMaxCausalDepth
	}
	return p.MaxDepth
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
		if n == batch && err == nil {
			continue // more rows likely waiting; do not wait out the interval
		}
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		}
	}
}

// pollOnce claims/renews partition leases, processes up to batch outbox rows, and returns how many it read.
// A row whose outcome is open because the platform is not available stops its partition: the cursor stays before
// the row and the next poll reads it again, while the other partitions go on.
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
	tail, err := p.Store.OutboxTail(ctx, ont.APIName)
	if err != nil {
		return 0, err
	}
	numParts := p.numPartitions()
	if err := p.Store.EnsurePartitions(ctx, ont.APIName, numParts, tail); err != nil {
		return 0, err
	}
	owner := p.ownerID()
	positions, err := p.Store.ClaimPartitions(ctx, ont.APIName, owner, numParts, p.MaxPartitions, p.LeaseDuration)
	if err != nil {
		return 0, err
	}
	behind := []int{}
	for part, position := range positions {
		if position < tail {
			behind = append(behind, part)
		}
	}
	if len(behind) == 0 {
		return 0, nil
	}
	if settled, err := outbox.WaitForWriters(ctx, p.Store.Pool, p.SettleWait); err != nil || !settled {
		return 0, err
	}
	var stopped []error
	held := []int{}
	for {
		before := len(held)
		rows, err := p.Store.PollPartitionedOutbox(ctx, ont.APIName, owner, numParts, eventObjectTypes(ont), held, tail, batch)
		if err != nil {
			return 0, err
		}
		for _, row := range rows {
			if slices.Contains(held, row.PartitionID) {
				continue
			}
			if err := p.handle(ctx, ont, row); err != nil {
				if ctx.Err() != nil {
					return len(rows), ctx.Err()
				}
				held = append(held, row.PartitionID)
				stopped = append(stopped, fmt.Errorf("outbox row %d (%s/%s) waits for the next poll: %w", row.ID, row.ObjectType, row.PK, err))
				continue
			}
			if err := p.Store.AdvancePartitions(ctx, ont.APIName, owner, []int{row.PartitionID}, row.ID); err != nil {
				return len(rows), err
			}
		}
		if len(rows) == batch && len(held) > before {
			continue // the rows of a stopped partition must not keep those of the others out of the batch
		}
		if len(rows) < batch {
			// Everything up to tail was read, so the rows no automation watches need not be scanned again.
			done := slices.DeleteFunc(behind, func(part int) bool { return slices.Contains(held, part) })
			if err := p.Store.AdvancePartitions(ctx, ont.APIName, owner, done, tail); err != nil {
				return len(rows), err
			}
		}
		return len(rows), errors.Join(stopped...)
	}
}

// eventObjectTypes lists the object types any enabled event-, objectSet-, or geofence-triggered automation watches.
func eventObjectTypes(ont *spec.CompiledOntology) []string {
	seen := map[string]bool{}
	var out []string
	for _, at := range ont.Automations {
		if !at.Enabled || (at.Trigger.Event == nil && at.Trigger.ObjectSet == nil && at.Trigger.Geofence == nil) {
			continue
		}
		for _, typ := range TriggerObjectTypesOf(ont, at).Participating {
			if !seen[typ] {
				seen[typ] = true
				out = append(out, typ)
			}
		}
	}
	slices.Sort(out)
	return out
}

// handle evaluates every matching automation against one outbox row. An error means that the row has to be
// handled again; automations that already ran for it do not run twice.
func (p *Poller) handle(ctx context.Context, ont *spec.CompiledOntology, row outboxRow) error {
	ev := Event{
		ObjectType:    row.ObjectType,
		PK:            row.PK,
		Op:            strings.ToUpper(row.Op),
		Source:        row.Source,
		InitialSync:   row.InitialSync,
		CausalDepth:   row.CausalDepth,
		Object:        map[string]any{},
		Previous:      row.Before,
		ChangedFields: row.ChangedFields,
	}
	if ev.Op != "DELETE" {
		props, err := currentProps(ctx, p.Objects, ont, objstore.ObjectRef{Type: row.ObjectType, PK: row.PK})
		if err != nil {
			return err
		}
		if props != nil { // nil: deleted since
			ev.Object = props
		}
	}
	if ev.Previous == nil {
		ev.Previous = map[string]any{}
	}
	run := launcher{store: p.Store, applier: p.Applier, agents: p.AgentDispatcher, functions: p.Functions, notifier: p.Notifier}
	maxDepth := p.maxDepth()
	for _, name := range slices.Sorted(maps.Keys(ont.Automations)) {
		at := ont.Automations[name]
		if !at.Enabled {
			continue
		}
		var matched bool
		var condErr error
		switch {
		case at.Trigger.Event != nil:
			if !matchesEventInOntology(ont, at, ev) {
				continue
			}
			matched, condErr = p.cond.evalEvent(at.APIName, at.Trigger.Event.Condition, ev)
		case at.Trigger.ObjectSet != nil:
			matched, condErr = EvaluateObjectSetTransitionInOntology(ont, p.cond, at, ev)
		case at.Trigger.Geofence != nil:
			if err := p.handleGeofenceAutomation(ctx, ont, at, row, ev, run, maxDepth); err != nil {
				return err
			}
			continue
		default:
			continue
		}
		o := occasion{
			cause:       fmt.Sprintf("event:%d", row.ID),
			trigger:     "event:" + ev.ObjectType + ":" + ev.PK + ":" + ev.Op,
			triggerKind: TriggerKindOf(at),
			objectType:  ev.ObjectType,
			pk:          ev.PK,
			vars:        eventVars(ev),
			causalDepth: ev.CausalDepth,
		}
		var err error
		switch {
		case condErr != nil:
			err = run.skip(ctx, ont, at, o, condErr.Error())
		case !matched:
		case ev.CausalDepth >= maxDepth:
			metrics.CountAutomateCycleBreak(at.APIName)
			errMsg := fmt.Sprintf("CYCLE_LIMIT_EXCEEDED: causal depth %d reached maxDepth %d", ev.CausalDepth, maxDepth)
			err = p.Store.recordOutcome(ctx,
				RunOutcome{Ontology: ont.APIName, Automation: at.APIName, Trigger: o.trigger, Cause: o.cause, Status: "FAILED", Error: errMsg},
				&RunHistoryEntry{
					Ontology: ont.APIName, AutomationName: at.APIName, TriggerKind: o.triggerKind,
					Status: "FAILED", ObjectType: ev.ObjectType, PK: ev.PK, ActionType: at.Action.Type,
					ErrorMessage: errMsg, CausalDepth: ev.CausalDepth,
				}, nil)
		default:
			err = run.launch(ctx, ont, at, o)
		}
		if err != nil {
			return err
		}
	}
	return nil
}

// currentProps returns the properties of a live object, or nil when there is none.
func currentProps(ctx context.Context, objects *objstore.Store, ont *spec.CompiledOntology, ref objstore.ObjectRef) (map[string]any, error) {
	found, err := objects.GetManyScoped(ctx, ont, []objstore.ObjectRef{ref}, nil)
	if err != nil {
		return nil, fmt.Errorf("read %s: %w", ref, err)
	}
	if o := found[ref]; o != nil {
		return o.Props, nil
	}
	return nil, nil
}
