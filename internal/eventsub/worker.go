package eventsub

import (
	"context"
	"errors"
	"log/slog"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/acme/ontology/internal/omsclient"
	"github.com/acme/ontology/internal/serviceprincipal"
	"github.com/acme/ontology/internal/spec"
)

// Worker runs Engine continuously in automate-service, flushing outbox cursors and processing
// requested DLQ replays on both a short poll interval and immediate pg_notify wakeups.
type Worker struct {
	Engine    *Engine
	Load      func(ctx context.Context) (*spec.CompiledOntology, error)
	Interval  time.Duration
	PGConnect func(ctx context.Context) (*pgx.Conn, error)
	wakeCh    chan struct{}
	waiting   string // the last flush error about a missing grant, to log it once
}

// Run loops until ctx is canceled.
func (w *Worker) Run(ctx context.Context) {
	if w == nil || w.Engine == nil || w.Load == nil {
		return
	}
	interval := w.Interval
	if interval <= 0 {
		interval = time.Second
	}
	if w.wakeCh == nil {
		w.wakeCh = make(chan struct{}, 1)
	}
	if w.PGConnect != nil {
		go w.listenWake(ctx)
	}

	w.tick(ctx)
	t := time.NewTicker(interval)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
			w.tick(ctx)
		case <-w.wakeCh:
			w.tick(ctx)
		}
	}
}

func (w *Worker) tick(ctx context.Context) {
	ont, err := w.Load(ctx)
	if err != nil || ont == nil {
		return
	}
	if len(ont.EventSubscriptions) == 0 {
		return
	}
	ctx = omsclient.WithOntology(ctx, ont.APIName)
	_, err = w.Engine.FlushOntology(ctx, ont)
	waiting := ""
	if errors.Is(err, serviceprincipal.ErrNotGranted) {
		waiting = err.Error() // on every tick until an administrator grants the account
	}
	if err != nil && ctx.Err() == nil && (waiting == "" || waiting != w.waiting) {
		slog.WarnContext(ctx, "eventsub flush failed", "ontology", ont.APIName, "err", err)
	}
	w.waiting = waiting
	if _, err := w.Engine.ProcessRequestedReplays(ctx, ont); err != nil && ctx.Err() == nil {
		slog.WarnContext(ctx, "eventsub replay pass failed", "ontology", ont.APIName, "err", err)
	}
}

func (w *Worker) listenWake(ctx context.Context) {
	for {
		if ctx.Err() != nil {
			return
		}
		conn, err := w.PGConnect(ctx)
		if err != nil {
			select {
			case <-ctx.Done():
				return
			case <-time.After(3 * time.Second):
				continue
			}
		}
		if _, err := conn.Exec(ctx, "LISTEN "+WakeNotifyChannel); err == nil {
			for {
				if _, err := conn.WaitForNotification(ctx); err != nil {
					break
				}
				select {
				case w.wakeCh <- struct{}{}:
				default:
				}
			}
		}
		_ = conn.Close(context.Background())
		select {
		case <-ctx.Done():
			return
		case <-time.After(time.Second):
		}
	}
}
