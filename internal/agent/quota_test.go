package agent

import (
	"context"
	"errors"
	"net/http"
	"testing"

	"github.com/acme/ontology/internal/tenant"
)

func TestQuotaStorePoliciesEnforcementAndTenantIsolation(t *testing.T) {
	store := NewMemoryQuotaStore()
	ctxA := tenant.WithOrg(context.Background(), "org_alpha")
	ctxB := tenant.WithOrg(context.Background(), "org_beta")

	// 1. Configure org, user, and logic function quotas for org_alpha.
	if _, err := store.UpsertPolicy(ctxA, QuotaPolicy{
		ScopeKind:         QuotaScopeOrg,
		ScopeID:           "org_alpha",
		DailyTokenLimit:   1000,
		DailyCostLimitCNY: 5.0,
		Enabled:           true,
	}); err != nil {
		t.Fatalf("upsert org policy: %v", err)
	}
	if _, err := store.UpsertPolicy(ctxA, QuotaPolicy{
		ScopeKind:       QuotaScopeLogicFunction,
		ScopeID:         "mro:triageWorkOrder",
		DailyTokenLimit: 300,
		Enabled:         true,
	}); err != nil {
		t.Fatalf("upsert logic policy: %v", err)
	}

	// Below quota passes.
	if err := store.CheckQuota(ctxA, "alice", "mro", "triageWorkOrder"); err != nil {
		t.Fatalf("expected initial check to pass: %v", err)
	}

	// Record 320 tokens on triageWorkOrder -> exceeds function daily limit (300), but not org limit (1000).
	if err := store.RecordUsage(ctxA, UsageRecord{
		ActorID:       "alice",
		Ontology:      "mro",
		SourceKind:    UsageSourceLogic,
		LogicFunction: "triageWorkOrder",
		Provider:      "openai",
		Model:         "gpt-4o-mini",
		ProviderMode:  "live",
		InputTokens:   200,
		OutputTokens:  120,
		CostCNY:       0.05,
	}); err != nil {
		t.Fatalf("record usage: %v", err)
	}

	err := store.CheckQuota(ctxA, "alice", "mro", "triageWorkOrder")
	var qerr *QuotaExceededError
	if !errors.As(err, &qerr) {
		t.Fatalf("expected QuotaExceededError, got %v", err)
	}
	if qerr.HTTPStatus() != http.StatusTooManyRequests || qerr.ScopeKind != QuotaScopeLogicFunction {
		t.Fatalf("unexpected quota error details: %+v", qerr)
	}

	// Different logic function under org_alpha still passes while under org limit.
	if err := store.CheckQuota(ctxA, "alice", "mro", "otherLogic"); err != nil {
		t.Fatalf("expected other logic function under org limit to pass: %v", err)
	}

	// Another tenant org_beta is completely isolated.
	if err := store.CheckQuota(ctxB, "alice", "mro", "triageWorkOrder"); err != nil {
		t.Fatalf("expected org_beta to be isolated from org_alpha quotas: %v", err)
	}

	// Recording 700 more tokens pushes org_alpha over its 1000 daily org limit.
	if err := store.RecordUsage(ctxA, UsageRecord{
		ActorID:      "bob",
		Ontology:     "mro",
		SourceKind:   UsageSourceSession,
		Provider:     "openai",
		Model:        "gpt-4o",
		ProviderMode: "live",
		InputTokens:  500,
		OutputTokens: 200,
		CostCNY:      1.0,
	}); err != nil {
		t.Fatalf("record second usage: %v", err)
	}
	err = store.CheckQuota(ctxA, "bob", "mro", "otherLogic")
	if !errors.As(err, &qerr) || qerr.ScopeKind != QuotaScopeOrg {
		t.Fatalf("expected ORG QuotaExceededError, got %v", err)
	}

	// Verify usage summary aggregates accurately per org.
	sumA, err := store.SummarizeUsage(ctxA, 30, 10)
	if err != nil {
		t.Fatalf("SummarizeUsage org_alpha: %v", err)
	}
	if sumA.TotalCalls != 2 || sumA.TotalTokens != 1020 || len(sumA.ByActor) != 2 || len(sumA.ByFunction) != 1 {
		t.Fatalf("unexpected summary for org_alpha: %+v", sumA)
	}
	sumB, err := store.SummarizeUsage(ctxB, 30, 10)
	if err != nil {
		t.Fatalf("SummarizeUsage org_beta: %v", err)
	}
	if sumB.TotalCalls != 0 {
		t.Fatalf("expected empty summary for org_beta, got %+v", sumB)
	}
}
