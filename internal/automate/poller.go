package automate

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"fmt"
	"log/slog"
	"os"
	"strings"
	"time"

	"github.com/acme/ontology/internal/objstore"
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

// pollOnce claims/renews partition leases, processes up to batch outbox rows, and returns how many it read.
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
	numParts := p.numPartitions()
	if _, err := p.Store.EnsurePartitions(ctx, ont.APIName, numParts); err != nil {
		return 0, err
	}
	owner := p.ownerID()
	owned, err := p.Store.ClaimPartitions(ctx, ont.APIName, owner, numParts, p.MaxPartitions, p.LeaseDuration)
	if err != nil || len(owned) == 0 {
		return 0, err
	}
	types := eventObjectTypes(ont)
	rows, err := p.Store.PollPartitionedOutbox(ctx, ont.APIName, owner, numParts, types, batch)
	if err != nil {
		return 0, err
	}
	for _, row := range rows {
		if err := p.handle(ctx, ont, row); err != nil {
			slog.ErrorContext(ctx, "automate: handling outbox row failed; advancing past it anyway",
				"ontology", ont.APIName, "outboxId", row.ID, "objectType", row.ObjectType, "pk", row.PK, "err", err)
		}
		if err := p.Store.AdvancePartitionCursor(ctx, ont.APIName, owner, row.PartitionID, row.ID); err != nil {
			return len(rows), err
		}
	}
	return len(rows), nil
}

// eventObjectTypes lists the object types any enabled event- or objectSet-triggered automation watches.
func eventObjectTypes(ont *spec.CompiledOntology) []string {
	seen := map[string]bool{}
	var out []string
	for _, at := range ont.Automations {
		if !at.Enabled {
			continue
		}
		if at.Trigger.Event != nil && !seen[at.Trigger.Event.ObjectType] {
			seen[at.Trigger.Event.ObjectType] = true
			out = append(out, at.Trigger.Event.ObjectType)
		}
		if at.Trigger.ObjectSet != nil && !seen[at.Trigger.ObjectSet.ObjectType] {
			seen[at.Trigger.ObjectSet.ObjectType] = true
			out = append(out, at.Trigger.ObjectSet.ObjectType)
		}
	}
	return out
}

// handle evaluates every matching automation against one outbox row.
func (p *Poller) handle(ctx context.Context, ont *spec.CompiledOntology, row outboxRow) error {
	ev := Event{
		ObjectType:    row.ObjectType,
		PK:            row.PK,
		Op:            strings.ToUpper(row.Op),
		Source:        row.Source,
		InitialSync:   row.InitialSync,
		CausalDepth:   row.CausalDepth,
		Previous:      row.Before,
		ChangedFields: row.ChangedFields,
	}
	if ev.Op != "DELETE" {
		obj, err := p.Objects.Get(ctx, ont, objstore.ObjectRef{Type: row.ObjectType, PK: row.PK})
		if err == nil {
			ev.Object = obj.Props
		}
	}
	if ev.Object == nil {
		ev.Object = map[string]any{}
	}
	if ev.Previous == nil {
		ev.Previous = map[string]any{}
	}
	trigger := "event:" + ev.ObjectType + ":" + ev.PK + ":" + ev.Op
	maxDepth := p.maxDepth()
	for _, at := range ont.Automations {
		if !at.Enabled {
			continue
		}
		var (
			matched     bool
			condErr     error
			triggerKind = TriggerKindOf(at)
		)
		switch {
		case at.Trigger.Event != nil:
			if !matchesEvent(at, ev) {
				continue
			}
			matched, condErr = p.cond.evalEvent(at.APIName, at.Trigger.Event.Condition, ev)
		case at.Trigger.ObjectSet != nil:
			matched, condErr = EvaluateObjectSetTransition(p.cond, at, ev)
		default:
			continue
		}
		if condErr != nil {
			_ = p.Store.RecordRun(ctx, RunOutcome{Ontology: ont.APIName, Automation: at.APIName, Trigger: trigger, Status: "SKIPPED", Error: condErr.Error()})
			continue
		}
		if !matched {
			continue
		}
		if ev.CausalDepth >= maxDepth {
			metrics.CountAutomateCycleBreak(at.APIName)
			errMsg := fmt.Sprintf("CYCLE_LIMIT_EXCEEDED: causal depth %d reached maxDepth %d", ev.CausalDepth, maxDepth)
			_ = p.Store.RecordRun(ctx, RunOutcome{
				Ontology:   ont.APIName,
				Automation: at.APIName,
				Trigger:    trigger,
				Status:     "FAILED",
				Error:      errMsg,
			})
			_ = RecordRunHistory(ctx, p.Store.Pool, RunHistoryEntry{
				Ontology: ont.APIName, AutomationName: at.APIName, TriggerKind: triggerKind,
				Status: "FAILED", ObjectType: ev.ObjectType, PK: ev.PK, ActionType: at.Action.Type,
				ErrorMessage: errMsg, CausalDepth: ev.CausalDepth,
			})
			continue
		}
		if at.Effect != nil && at.Effect.AgentTask != nil {
			started := time.Now()
			ares, aerr := p.AgentDispatcher.Dispatch(ctx, ont.APIName, at, triggerKind, ev.ObjectType, ev.PK, eventVars(ev))
			durMs := int(time.Since(started).Milliseconds())
			out := RunOutcome{
				Ontology:   ont.APIName,
				Automation: at.APIName,
				Trigger:    trigger,
				Status:     "SUCCEEDED",
			}
			if aerr != nil {
				out.Status = "FAILED"
				out.Error = aerr.Error()
			} else if ares != nil && ares.Status == "FAILED" {
				out.Status = "FAILED"
				out.Error = ares.ErrorMsg
			}
			if recErr := p.Store.RecordRun(ctx, out); recErr != nil {
				return recErr
			}
			_ = RecordRunHistory(ctx, p.Store.Pool, RunHistoryEntry{
				Ontology:       ont.APIName,
				AutomationName: at.APIName,
				TriggerKind:    triggerKind,
				Status:         out.Status,
				ObjectType:     ev.ObjectType,
				PK:             ev.PK,
				ActionType:     "effect.agentTask",
				Summary:        trigger,
				ErrorMessage:   out.Error,
				CausalDepth:    ev.CausalDepth,
				DurationMs:     durMs,
			})
			continue
		}
		params, err := renderParams(at.Action.Parameters, eventVars(ev))
		if err != nil {
			_ = p.Store.RecordRun(ctx, RunOutcome{Ontology: ont.APIName, Automation: at.APIName, Trigger: trigger, Status: "SKIPPED", Error: err.Error()})
			continue
		}
		started := time.Now()
		res, err := RunWithDepth(ctx, p.Applier, at, params, ev.CausalDepth+1)
		durMs := int(time.Since(started).Milliseconds())
		out := outcomeOf(at, trigger, res, err)
		out.Ontology = ont.APIName
		if recErr := p.Store.RecordRun(ctx, out); recErr != nil {
			return recErr
		}
		histStatus := "SUCCEEDED"
		if out.Status == "FAILED" {
			histStatus = "FAILED"
			_, _ = RecordDeadLetter(ctx, p.Store.Pool, DeadLetterEntry{
				Ontology:       ont.APIName,
				AutomationName: at.APIName,
				TriggerKind:    triggerKind,
				ObjectType:     ev.ObjectType,
				PK:             ev.PK,
				ActionType:     at.Action.Type,
				RenderedParams: params,
				ErrorMessage:   out.Error,
				Attempts:       1,
				Status:         "PENDING",
			})
		}
		_ = RecordRunHistory(ctx, p.Store.Pool, RunHistoryEntry{
			Ontology:       ont.APIName,
			AutomationName: at.APIName,
			TriggerKind:    triggerKind,
			Status:         histStatus,
			ObjectType:     ev.ObjectType,
			PK:             ev.PK,
			ActionType:     at.Action.Type,
			ActionRID:      out.ActionRID,
			Summary:        trigger,
			ErrorMessage:   out.Error,
			CausalDepth:    ev.CausalDepth,
			DurationMs:     durMs,
		})
	}
	return nil
}
