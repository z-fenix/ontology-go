package automate

import (
	"context"
	"log/slog"
	"time"

	"github.com/acme/ontology/internal/pipeline"
)

// DatasetOrchestrationWorker periodically reconciles committed Apache Iceberg dataset snapshots
// and dispatches idempotent event-driven cascade events for downstream pipelines and materializations
// with maxCascadeDepth and cooldown protection.
type DatasetOrchestrationWorker struct {
	Ontologies     OntologySource
	Orchestrator   *pipeline.Orchestrator
	Interval       time.Duration
	IsOrgSuspended func(orgID string) bool
}

// Run polls and processes pending dataset cascade events until ctx is cancelled.
func (w *DatasetOrchestrationWorker) Run(ctx context.Context) {
	if w.Orchestrator == nil || w.Ontologies == nil {
		return
	}
	interval := w.Interval
	if interval <= 0 {
		interval = 5 * time.Second
	}
	ticker := time.NewTicker(interval)
	defer ticker.Stop()

	w.tick(ctx)
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			w.tick(ctx)
		}
	}
}

func (w *DatasetOrchestrationWorker) tick(ctx context.Context) {
	ont, err := w.Ontologies.Active(ctx)
	if err != nil {
		return
	}
	dispatched, err := w.Orchestrator.ProcessPendingEvents(ctx, ont)
	if err != nil {
		slog.WarnContext(ctx, "dataset orchestration tick failed", "ontology", ont.APIName, "err", err)
		return
	}
	if dispatched > 0 {
		slog.InfoContext(ctx, "dataset orchestration dispatched cascade targets", "ontology", ont.APIName, "count", dispatched)
	}
}
