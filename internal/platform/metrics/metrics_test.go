package metrics

import (
	"errors"
	"testing"
	"time"

	"github.com/prometheus/client_golang/prometheus/testutil"
)

func TestHelpersRecord(t *testing.T) {
	ObserveHTTP("GET", "/api/v1/x/{id}", 200, 10*time.Millisecond)
	if got := testutil.ToFloat64(HTTPRequests.WithLabelValues("GET", "/api/v1/x/{id}", "200")); got != 1 {
		t.Errorf("http requests = %v", got)
	}
	ObserveHTTPClient("mro.internal", "POST", 0, time.Millisecond)
	if got := testutil.ToFloat64(HTTPClientRequests.WithLabelValues("mro.internal", "POST", "error")); got != 1 {
		t.Errorf("client error requests = %v", got)
	}
	ObserveAction("assignWorkOrder", "apply", "COMMITTED", time.Millisecond)
	ObserveAction("assignWorkOrder", "apply", "PERMISSION_DENIED", time.Millisecond)
	if got := testutil.ToFloat64(ActionRuns.WithLabelValues("assignWorkOrder", "apply", "PERMISSION_DENIED")); got != 1 {
		t.Errorf("action runs = %v", got)
	}
	AddSweep(2, 1, 3, 0)
	if got := testutil.ToFloat64(SweeperItems.WithLabelValues("side_effects")); got != 3 {
		t.Errorf("sweeper side effects = %v", got)
	}
	workOrders := IndexerSource{Org: "default", Ontology: "mro", Source: "object:WorkOrder"}
	ObserveIndexerSync(workOrders, "full", IndexerRowCounts{Inserted: 4, Deleted: 1}, nil, time.Second)
	if got := testutil.ToFloat64(IndexerRows.WithLabelValues("default", "mro", "object:WorkOrder", "inserted")); got != 4 {
		t.Errorf("indexer inserted = %v", got)
	}
	if testutil.ToFloat64(IndexerLastSuccess.WithLabelValues("default", "mro", "object:WorkOrder")) == 0 {
		t.Error("last success timestamp not set")
	}
	SetIndexerLag(workOrders, -time.Second)
	if got := testutil.ToFloat64(IndexerCursorLag.WithLabelValues("default", "mro", "object:WorkOrder")); got != 0 {
		t.Errorf("negative lag must clamp to 0, got %v", got)
	}
	ObserveIndexerSync(IndexerSource{Org: "acme", Ontology: "mro", Source: "object:WorkOrder"}, "full", IndexerRowCounts{}, nil, time.Second)
	ForgetIndexer("acme", "mro")
	if n := testutil.CollectAndCount(IndexerLastSuccess); n != 1 {
		t.Errorf("%d sources with a last success, want only that of the default organization", n)
	}
	ObserveFGACheck(false, errors.New("down"), time.Millisecond)
	ObserveFGACheck(true, nil, time.Millisecond)
	if n := testutil.CollectAndCount(FGACheckDuration); n != 2 {
		t.Errorf("fga series = %d, want 2 (error, allowed)", n)
	}
}

func TestRegistryGathers(t *testing.T) {
	ObserveHTTP("GET", "/healthz", 200, time.Millisecond)
	families, err := Registry.Gather()
	if err != nil {
		t.Fatal(err)
	}
	names := map[string]bool{}
	for _, f := range families {
		names[f.GetName()] = true
	}
	for _, want := range []string{"go_goroutines", "onto_http_requests_total"} {
		if !names[want] {
			t.Errorf("missing %s", want)
		}
	}
}

func TestVisibilityMetrics(t *testing.T) {
	CountQueryVisibility("search", "pushdown")
	if got := testutil.ToFloat64(QueryVisibility.WithLabelValues("search", "pushdown")); got != 1 {
		t.Errorf("visibility = %v", got)
	}
	CountPushdownFallback("truncated")
	if got := testutil.ToFloat64(QueryPushdownFallbacks.WithLabelValues("truncated")); got != 1 {
		t.Errorf("fallbacks = %v", got)
	}
	ObserveFGAList(3, true, nil, time.Millisecond)
	ObserveFGAList(1000, false, nil, time.Millisecond)
	ObserveFGAList(0, false, errors.New("down"), time.Millisecond)
	if n := testutil.CollectAndCount(FGAListDuration); n != 3 {
		t.Errorf("list duration series = %d, want 3", n)
	}
	CountFGAListCache(true)
	CountFGAListCache(false)
	if got := testutil.ToFloat64(FGAListCache.WithLabelValues("hit")); got != 1 {
		t.Errorf("cache hits = %v", got)
	}
}

func TestRateLimitAndRuntimeMetrics(t *testing.T) {
	CountRateLimitStoreError("redis", "fail_open")
	if got := testutil.ToFloat64(RateLimitStoreErrors.WithLabelValues("redis", "fail_open")); got != 1 {
		t.Errorf("store errors = %v", got)
	}
	ObserveRuntimeCall("python", nil, time.Millisecond)
	ObserveRuntimeCall("python", errors.New("down"), time.Millisecond)
	if n := testutil.CollectAndCount(RuntimeCallDuration); n != 2 {
		t.Errorf("runtime call series = %d, want 2", n)
	}
	CountRuntimeRejection("python", "circuit_open")
	if got := testutil.ToFloat64(RuntimeRejections.WithLabelValues("python", "circuit_open")); got != 1 {
		t.Errorf("rejections = %v", got)
	}
	SetRuntimeCircuitOpen("python", true)
	if got := testutil.ToFloat64(RuntimeCircuitOpen.WithLabelValues("python")); got != 1 {
		t.Errorf("circuit open = %v", got)
	}
	SetRuntimeCircuitOpen("python", false)
	if got := testutil.ToFloat64(RuntimeCircuitOpen.WithLabelValues("python")); got != 0 {
		t.Errorf("circuit open after close = %v", got)
	}
	ObserveSearch("text", nil, time.Millisecond)
	ObserveSearch("semantic", errors.New("down"), time.Millisecond)
	if n := testutil.CollectAndCount(SearchDuration); n != 2 {
		t.Errorf("search duration series = %d, want 2", n)
	}
	ObserveEmbedding(nil, time.Millisecond)
	if n := testutil.CollectAndCount(EmbeddingDuration); n != 1 {
		t.Errorf("embedding duration series = %d, want 1", n)
	}
}

func TestOperationalDomainMetrics(t *testing.T) {
	CountIAMAuthAttempt("auth.login", "success")
	CountIAMAuthAttempt("auth.login", "failed")
	CountIAMAccountLockout()
	CountIAMMFAVerification(false)
	CountIAMMFAVerification(true)
	CountIAMTokenIssued("access")
	CountIAMTokenRevoked("oauth_access_revoke")
	if got := testutil.ToFloat64(IAMAuthAttempts.WithLabelValues("auth.login", "failed")); got != 1 {
		t.Errorf("iam auth failed = %v", got)
	}
	if got := testutil.ToFloat64(IAMAccountLockouts); got != 1 {
		t.Errorf("iam lockouts = %v", got)
	}
	if got := testutil.ToFloat64(IAMMFAVerifications.WithLabelValues("failed")); got != 1 {
		t.Errorf("iam mfa failed = %v", got)
	}

	ObserveWorkbenchOperation("recon_parse", nil, 5*time.Millisecond)
	ObserveWorkbenchOperation("recon_export", errors.New("boom"), 10*time.Millisecond)
	if got := testutil.ToFloat64(WorkbenchOperations.WithLabelValues("recon_export", "error")); got != 1 {
		t.Errorf("workbench errors = %v", got)
	}

	ObserveAgentLLM("openai", "live", errors.New("timeout"), 120*time.Millisecond)
	CountAgentQuotaRejection("org")
	CountAgentWorkflowRun("FAILED")
	if got := testutil.ToFloat64(AgentLLMRequests.WithLabelValues("openai", "live", "error")); got != 1 {
		t.Errorf("agent llm errors = %v", got)
	}
	if got := testutil.ToFloat64(AgentQuotaRejections.WithLabelValues("org")); got != 1 {
		t.Errorf("agent quota rejections = %v", got)
	}
	if got := testutil.ToFloat64(AgentWorkflowRuns.WithLabelValues("FAILED")); got != 1 {
		t.Errorf("agent workflow runs = %v", got)
	}

	CountAutomateRun("FAILED")
	CountAutomateDLQ()
	CountWritebackDLQ("erp_pg")
	CountPipelineRun("BLOCKED_BY_QUALITY", 3)
	if got := testutil.ToFloat64(AutomateDeadLetters); got != 1 {
		t.Errorf("automate dlq = %v", got)
	}
	if got := testutil.ToFloat64(WritebackDeadLetters.WithLabelValues("erp_pg")); got != 1 {
		t.Errorf("writeback dlq = %v", got)
	}
	if got := testutil.ToFloat64(PipelineQuarantinedRows); got != 3 {
		t.Errorf("pipeline quarantined = %v", got)
	}

	CountFGASyncError("outbox")
	SetFGASyncUnconfirmed("default", "mro", 7)
	if got := testutil.ToFloat64(FGASyncUnconfirmed.WithLabelValues("default", "mro")); got != 7 {
		t.Errorf("fga unconfirmed = %v", got)
	}
	ForgetFGASync("default", "mro")
	if n := testutil.CollectAndCount(FGASyncUnconfirmed); n != 0 {
		t.Errorf("fga unconfirmed series after forget = %d, want 0", n)
	}

	CountCryptoLegacyDecrypt("iam")
	if got := testutil.ToFloat64(CryptoLegacyDecrypts.WithLabelValues("iam")); got != 1 {
		t.Errorf("legacy decrypts = %v", got)
	}
}
