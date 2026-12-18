package writeback

import (
	"context"
	"errors"
	"log/slog"
	"time"

	"github.com/acme/ontology/internal/spec"
)

// OntologySource returns the active version of an ontology.
type OntologySource interface {
	Active(ctx context.Context) (*spec.CompiledOntology, error)
}

// Worker keeps delivering the changes of an ontology to its sinks. Any number of replicas may run: one of them
// delivers at a time.
type Worker struct {
	Engine     *Engine
	Ontologies OntologySource
	// Interval between runs when everything is delivered (default 2s).
	Interval time.Duration
	// HoldInterval between attempts at a sink whose target cannot be used (default 30s).
	HoldInterval time.Duration

	held map[string]time.Time // sink -> when to try again
}

// Run delivers until ctx is cancelled.
func (w *Worker) Run(ctx context.Context) {
	interval := w.Interval
	if interval <= 0 {
		interval = 2 * time.Second
	}
	for {
		more, err := w.runOnce(ctx)
		if err != nil && ctx.Err() == nil {
			slog.WarnContext(ctx, "writeback: run failed", "err", err)
		}
		if more && err == nil {
			continue
		}
		select {
		case <-ctx.Done():
			return
		case <-time.After(interval):
		}
	}
}

func (w *Worker) runOnce(ctx context.Context) (more bool, err error) {
	ont, err := w.Ontologies.Active(ctx)
	if err != nil {
		return false, err
	}
	if ont == nil {
		return false, errors.New("no active ontology version")
	}
	if w.held == nil {
		w.held = map[string]time.Time{}
	}
	res, err := w.Engine.process(ctx, ont, func(sink string) bool { return time.Now().Before(w.held[sink]) })
	if res == nil {
		return false, err
	}
	for _, h := range res.Held {
		wait := w.HoldInterval
		if wait <= 0 {
			wait = 30 * time.Second
		}
		w.held[h.SinkName] = time.Now().Add(wait)
		slog.WarnContext(ctx, "writeback: the target of a sink cannot be used; its changes wait", "ontology", ont.APIName, "sink", h.SinkName, "reason", h.Reason)
	}
	if res.Processed > 0 {
		slog.InfoContext(ctx, "writeback: delivered changes", "ontology", ont.APIName, "delivered", res.Delivered, "failed", res.Failed)
	}
	return res.More, err
}
