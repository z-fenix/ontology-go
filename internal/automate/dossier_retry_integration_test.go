//go:build integration

package automate

import (
	"context"
	"fmt"
	"net/http"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/acme/ontology/internal/platform/apperr"
	"github.com/acme/ontology/internal/spec"
	"github.com/acme/ontology/internal/tenant"
)

// lossyDeliverer is a query-service whose first answer gets lost.
type lossyDeliverer struct {
	FunctionInvoker
	keys []string
}

func (d *lossyDeliverer) DeliverDossier(_ context.Context, _, _ string, req DossierDeliveryRequest) (*DossierDelivery, error) {
	d.keys = append(d.keys, req.DeliveryKey)
	if len(d.keys) == 1 {
		return nil, apperr.New(http.StatusServiceUnavailable, "DOSSIER_UNAVAILABLE", "timeout awaiting response")
	}
	return &DossierDelivery{DossierJobID: "dos_1"}, nil
}

func TestIntegrationRetriedDossierStepAsksForTheSameDelivery(t *testing.T) {
	dsn := os.Getenv("ONTO_TEST_DSN")
	if dsn == "" {
		t.Skip("ONTO_TEST_DSN not set")
	}
	pool, err := pgxpool.New(context.Background(), dsn)
	if err != nil {
		t.Fatalf("pgxpool.New: %v", err)
	}
	defer pool.Close()
	suffix := fmt.Sprintf("%d", time.Now().UnixNano())
	ctx := tenant.WithOrg(context.Background(), "org_dossier_retry_"+suffix)
	ont := &spec.CompiledOntology{APIName: "dossier_retry_" + suffix, Version: 1}
	at := &spec.AutomationType{
		APIName: "incidentPack", Enabled: true,
		RetryPolicy: &spec.AutomationRetryPolicy{MaxAttempts: 3, InitialBackoffSeconds: 1, MaxBackoffSeconds: 5, BackoffMultiplier: 1},
		Effects: []spec.AutomationEffectStep{{ID: "pack", Kind: "generateDossier", GenerateDossier: &spec.AutomationDossierStep{
			ReportID: "rpt_1", Recipients: []string{"alice"},
		}}},
	}
	ont.Automations = map[string]*spec.AutomationType{at.APIName: at}

	for name, o := range map[string]occasion{
		"event":    {cause: "event:101", trigger: "event:Aircraft:B-1001:MODIFY", triggerKind: "EVENT", objectType: "Aircraft", pk: "B-1001"},
		"schedule": {trigger: "schedule:2026-12-30T08:00:00Z", triggerKind: "SCHEDULE"},
	} {
		t.Run(name, func(t *testing.T) {
			query, store, now := &lossyDeliverer{}, &Store{Pool: pool}, time.Now().UTC()
			l := launcher{store: store, functions: query, nowFn: func() time.Time { return now }}
			if err := l.launch(ctx, ont, at, o); err != nil {
				t.Fatalf("launch: %v", err)
			}
			rw := &RetryWorker{Store: store, Ontologies: staticOntSource{ont: ont}, Applier: &fakePipelineApplier{}, Functions: query, Now: func() time.Time { return now.Add(time.Minute) }}
			if n, err := rw.ProcessDueOnce(ctx); err != nil || n != 1 {
				t.Fatalf("retried %d runs, error %v; want 1", n, err)
			}
			run := o.cause
			if run == "" {
				run = o.trigger
			}
			if len(query.keys) != 2 || query.keys[0] != query.keys[1] || !strings.Contains(query.keys[0], run) {
				t.Errorf("delivery keys %q, want the one of the first run twice", query.keys)
			}
		})
	}
}
