// Package metrics holds the Prometheus metrics of all services in one registry. Domain packages
// record through the helper functions; obs serves the registry at /metrics.
package metrics

import (
	"strconv"
	"sync"
	"time"

	"github.com/prometheus/client_golang/prometheus"
	"github.com/prometheus/client_golang/prometheus/collectors"
)

// Registry holds every metric below plus the Go runtime and process collectors.
var Registry = prometheus.NewRegistry()

// Buckets for durations from 1ms to ~30s.
var durationBuckets = []float64{.001, .0025, .005, .01, .025, .05, .1, .25, .5, 1, 2.5, 5, 10, 30}

var (
	// HTTPRequests counts served requests by route template (never the raw path).
	HTTPRequests = prometheus.NewCounterVec(prometheus.CounterOpts{
		Name: "onto_http_requests_total",
		Help: "HTTP requests served, by method, route template and status code.",
	}, []string{"method", "route", "code"})

	// HTTPDuration observes request latency by route template.
	HTTPDuration = prometheus.NewHistogramVec(prometheus.HistogramOpts{
		Name:    "onto_http_request_duration_seconds",
		Help:    "HTTP request latency, by method and route template.",
		Buckets: durationBuckets,
	}, []string{"method", "route"})

	// HTTPClientRequests counts outgoing requests by target host.
	HTTPClientRequests = prometheus.NewCounterVec(prometheus.CounterOpts{
		Name: "onto_http_client_requests_total",
		Help: "Outgoing HTTP requests, by target host, method and status code (\"error\" when no response).",
	}, []string{"host", "method", "code"})

	// HTTPClientDuration observes outgoing request latency by target host.
	HTTPClientDuration = prometheus.NewHistogramVec(prometheus.HistogramOpts{
		Name:    "onto_http_client_request_duration_seconds",
		Help:    "Outgoing HTTP request latency, by target host.",
		Buckets: durationBuckets,
	}, []string{"host"})

	// DBQueryDuration observes PostgreSQL statement latency by SQL operation.
	DBQueryDuration = prometheus.NewHistogramVec(prometheus.HistogramOpts{
		Name:    "onto_db_query_duration_seconds",
		Help:    "PostgreSQL statement latency, by operation (SELECT, INSERT, ...) and result.",
		Buckets: durationBuckets,
	}, []string{"operation", "result"})

	// ActionRuns counts action invocations by outcome: the run status (COMMITTED, VALID,
	// WRITEBACK_PENDING) or the error code.
	ActionRuns = prometheus.NewCounterVec(prometheus.CounterOpts{
		Name: "onto_action_runs_total",
		Help: "Action invocations, by action type, mode (apply|validate) and outcome (status or error code).",
	}, []string{"action_type", "mode", "outcome"})

	// ActionDuration observes how long an invocation took in the engine (including the synchronous
	// wait for a write-back workflow).
	ActionDuration = prometheus.NewHistogramVec(prometheus.HistogramOpts{
		Name:    "onto_action_duration_seconds",
		Help:    "Action invocation latency in the engine, by action type and mode.",
		Buckets: durationBuckets,
	}, []string{"action_type", "mode"})

	// EffectDuration observes write-back, compensation and side-effect calls.
	EffectDuration = prometheus.NewHistogramVec(prometheus.HistogramOpts{
		Name:    "onto_action_effect_duration_seconds",
		Help:    "Duration of one effect attempt, by kind (webhook|notify), mode (WRITEBACK|COMPENSATE|SIDE_EFFECT) and result.",
		Buckets: durationBuckets,
	}, []string{"kind", "mode", "result"})

	// SweeperItems counts what the stuck-run sweeper handled.
	SweeperItems = prometheus.NewCounterVec(prometheus.CounterOpts{
		Name: "onto_sweeper_items_total",
		Help: "Runs handled by the stuck-run sweeper, by kind (writeback|resolved|side_effects|error).",
	}, []string{"kind"})

	// RateLimited counts requests rejected with 429.
	RateLimited = prometheus.NewCounterVec(prometheus.CounterOpts{
		Name: "onto_rate_limited_total",
		Help: "Action requests rejected by the rate limiter, by action type.",
	}, []string{"action_type"})

	// IndexerSyncDuration observes one source sync.
	IndexerSyncDuration = prometheus.NewHistogramVec(prometheus.HistogramOpts{
		Name:    "onto_indexer_sync_duration_seconds",
		Help:    "Duration of one indexer source sync, by organization, ontology, source, mode (incremental|full) and result.",
		Buckets: prometheus.ExponentialBuckets(0.01, 3, 10),
	}, []string{"org", "ontology", "source", "mode", "result"})

	// IndexerRows counts rows applied per source and operation.
	IndexerRows = prometheus.NewCounterVec(prometheus.CounterOpts{
		Name: "onto_indexer_rows_total",
		Help: "Source rows processed by the indexer, by organization, ontology, source and operation (inserted|updated|unchanged|skipped|deleted).",
	}, []string{"org", "ontology", "source", "op"})

	// IndexerCursorLag is how far the incremental cursor trails the source: the age of the last
	// change applied while a backlog remains, 0 once the indexer has caught up.
	IndexerCursorLag = prometheus.NewGaugeVec(prometheus.GaugeOpts{
		Name: "onto_indexer_cursor_lag_seconds",
		Help: "Age of the last applied source change while a backlog remains (0 when caught up), by organization, ontology and source.",
	}, []string{"org", "ontology", "source"})

	// IndexerLastSuccess is the Unix time of the last successful sync per source.
	IndexerLastSuccess = prometheus.NewGaugeVec(prometheus.GaugeOpts{
		Name: "onto_indexer_last_success_timestamp_seconds",
		Help: "Unix time of the last successful sync, by organization, ontology and source.",
	}, []string{"org", "ontology", "source"})

	// WorkLeaseHeld is 1 on the replica that does the work of a background service, and 0 on those that wait.
	WorkLeaseHeld = prometheus.NewGaugeVec(prometheus.GaugeOpts{
		Name: "onto_work_lease_held",
		Help: "1 if this replica does the work of a background service, 0 if it waits to take over, by service, organization and ontology.",
	}, []string{"worker", "org", "ontology"})

	// FGACheckDuration observes OpenFGA Check calls.
	FGACheckDuration = prometheus.NewHistogramVec(prometheus.HistogramOpts{
		Name:    "onto_fga_check_duration_seconds",
		Help:    "OpenFGA Check latency, by result (allowed|denied|error).",
		Buckets: durationBuckets,
	}, []string{"result"})

	// QueryScanned observes how many candidate objects a query read to fill one response.
	QueryScanned = prometheus.NewHistogramVec(prometheus.HistogramOpts{
		Name:    "onto_query_scanned_objects",
		Help:    "Candidate objects read per query (permission filtering reads more than it returns), by operation and object type.",
		Buckets: prometheus.ExponentialBuckets(1, 4, 9),
	}, []string{"operation", "object_type"})

	// QueryVisibility counts how permission filtering was done: none (type without authz),
	// pushdown (visible set from ListObjects, filtered in SQL) or per_object (one Check per row).
	QueryVisibility = prometheus.NewCounterVec(prometheus.CounterOpts{
		Name: "onto_query_visibility_total",
		Help: "Permission-filtered reads, by operation and strategy (none|pushdown|per_object).",
	}, []string{"operation", "strategy"})

	// QueryPushdownFallbacks counts reads that could not use push-down, by reason.
	QueryPushdownFallbacks = prometheus.NewCounterVec(prometheus.CounterOpts{
		Name: "onto_query_pushdown_fallbacks_total",
		Help: "Reads that fell back to per-object checks, by reason (truncated|too_many|error).",
	}, []string{"reason"})

	// FGAListDuration observes OpenFGA ListObjects latency.
	FGAListDuration = prometheus.NewHistogramVec(prometheus.HistogramOpts{
		Name:    "onto_fga_list_objects_duration_seconds",
		Help:    "OpenFGA ListObjects latency, by result (complete|incomplete|error).",
		Buckets: durationBuckets,
	}, []string{"result"})

	// FGAListResults observes how many objects ListObjects returned.
	FGAListResults = prometheus.NewHistogram(prometheus.HistogramOpts{
		Name:    "onto_fga_list_objects_results",
		Help:    "Objects returned by one OpenFGA ListObjects call.",
		Buckets: prometheus.ExponentialBuckets(1, 4, 10),
	})

	// FGAListCache counts visible-set cache lookups.
	FGAListCache = prometheus.NewCounterVec(prometheus.CounterOpts{
		Name: "onto_fga_list_cache_total",
		Help: "Visible-set cache lookups, by result (hit|miss).",
	}, []string{"result"})

	// RateLimitStoreErrors counts a shared rate limit store (Redis or PostgreSQL) failing a
	// check, by store and the outcome applied (fail_open|fail_closed).
	RateLimitStoreErrors = prometheus.NewCounterVec(prometheus.CounterOpts{
		Name: "onto_ratelimit_store_errors_total",
		Help: "Shared rate limit store failures, by store (redis|postgres) and outcome (fail_open|fail_closed).",
	}, []string{"store", "outcome"})

	// RuntimeCallDuration observes one out-of-process function runtime call.
	RuntimeCallDuration = prometheus.NewHistogramVec(prometheus.HistogramOpts{
		Name:    "onto_function_runtime_call_duration_seconds",
		Help:    "Out-of-process function runtime call latency, by runtime and result.",
		Buckets: durationBuckets,
	}, []string{"runtime", "result"})

	// RuntimeRejections counts calls a runtime never received because this process turned them
	// away first, by runtime and reason (concurrency_limit|circuit_open).
	RuntimeRejections = prometheus.NewCounterVec(prometheus.CounterOpts{
		Name: "onto_function_runtime_rejections_total",
		Help: "Function runtime calls rejected before being sent, by runtime and reason (concurrency_limit|circuit_open).",
	}, []string{"runtime", "reason"})

	// RuntimeCircuitOpen is 1 while a runtime's circuit breaker is open (calls short-circuited
	// without being sent), else 0.
	RuntimeCircuitOpen = prometheus.NewGaugeVec(prometheus.GaugeOpts{
		Name: "onto_function_runtime_circuit_open",
		Help: "1 while the circuit breaker for a function runtime is open, else 0.",
	}, []string{"runtime"})

	// SearchDuration observes one OpenSearch query.
	SearchDuration = prometheus.NewHistogramVec(prometheus.HistogramOpts{
		Name:    "onto_search_duration_seconds",
		Help:    "OpenSearch query latency, by mode (text|semantic) and result.",
		Buckets: durationBuckets,
	}, []string{"mode", "result"})

	// EmbeddingDuration observes one embedding provider call.
	EmbeddingDuration = prometheus.NewHistogramVec(prometheus.HistogramOpts{
		Name:    "onto_embedding_duration_seconds",
		Help:    "Embedding provider call latency, by result.",
		Buckets: durationBuckets,
	}, []string{"result"})

	// AutomateCycleBreaks counts automations halted by the causal recursion depth guard.
	AutomateCycleBreaks = prometheus.NewCounterVec(prometheus.CounterOpts{
		Name: "onto_automate_cycle_breaks_total",
		Help: "Automation triggers halted because causalDepth reached maxDepth, by automation.",
	}, []string{"automation"})

	// IAMAuthAttempts counts credential verifications by method and outcome (success|failed|locked|disabled|mfa_failed).
	IAMAuthAttempts = prometheus.NewCounterVec(prometheus.CounterOpts{
		Name: "onto_iam_auth_attempts_total",
		Help: "IAM authentication attempts, by method and outcome.",
	}, []string{"method", "outcome"})

	// IAMAccountLockouts counts accounts locked after consecutive failed logins.
	IAMAccountLockouts = prometheus.NewCounter(prometheus.CounterOpts{
		Name: "onto_iam_account_lockouts_total",
		Help: "Accounts locked after exceeding consecutive login failures.",
	})

	// IAMMFAVerifications counts TOTP / recovery-code verifications by outcome (success|failed).
	IAMMFAVerifications = prometheus.NewCounterVec(prometheus.CounterOpts{
		Name: "onto_iam_mfa_verifications_total",
		Help: "IAM second-factor verifications, by outcome (success|failed).",
	}, []string{"outcome"})

	// IAMTokensIssued counts minted access tokens by kind (access|delegated|impersonated).
	IAMTokensIssued = prometheus.NewCounterVec(prometheus.CounterOpts{
		Name: "onto_iam_tokens_issued_total",
		Help: "Access tokens issued by IAM, by kind.",
	}, []string{"kind"})

	// IAMTokensRevoked counts revoked sessions and access tokens by reason.
	IAMTokensRevoked = prometheus.NewCounterVec(prometheus.CounterOpts{
		Name: "onto_iam_tokens_revoked_total",
		Help: "Sessions and access tokens revoked by IAM, by reason.",
	}, []string{"reason"})

	// WorkbenchOperations counts workbench-service operations by operation name and result (ok|error).
	WorkbenchOperations = prometheus.NewCounterVec(prometheus.CounterOpts{
		Name: "onto_workbench_operations_total",
		Help: "Workbench operations handled, by operation and result (ok|error).",
	}, []string{"operation", "result"})

	// WorkbenchDuration observes workbench-service operation latency by operation name.
	WorkbenchDuration = prometheus.NewHistogramVec(prometheus.HistogramOpts{
		Name:    "onto_workbench_operation_duration_seconds",
		Help:    "Workbench operation latency, by operation.",
		Buckets: durationBuckets,
	}, []string{"operation"})

	// AgentLLMRequests counts LLM provider calls by provider, mode (live|replay|planner), and result (ok|error).
	AgentLLMRequests = prometheus.NewCounterVec(prometheus.CounterOpts{
		Name: "onto_agent_llm_requests_total",
		Help: "Agent LLM provider calls, by provider, mode and result (ok|error).",
	}, []string{"provider", "mode", "result"})

	// AgentLLMDuration observes LLM provider latency by provider and mode.
	AgentLLMDuration = prometheus.NewHistogramVec(prometheus.HistogramOpts{
		Name:    "onto_agent_llm_duration_seconds",
		Help:    "Agent LLM provider call latency, by provider and mode.",
		Buckets: durationBuckets,
	}, []string{"provider", "mode"})

	// AgentQuotaRejections counts AI requests rejected with HTTP 429 due to token/cost quota limits.
	AgentQuotaRejections = prometheus.NewCounterVec(prometheus.CounterOpts{
		Name: "onto_agent_quota_rejections_total",
		Help: "Agent/Logic requests rejected by AI token/cost quotas, by scope.",
	}, []string{"scope"})

	// AgentWorkflowRuns counts terminal and paused workflow transitions by status.
	AgentWorkflowRuns = prometheus.NewCounterVec(prometheus.CounterOpts{
		Name: "onto_agent_workflow_runs_total",
		Help: "Agent workflow run outcomes, by status (SUCCEEDED|FAILED|WAITING_APPROVAL|CANCELLED).",
	}, []string{"status"})

	// AutomateRuns counts recorded automation runs by status.
	AutomateRuns = prometheus.NewCounterVec(prometheus.CounterOpts{
		Name: "onto_automate_runs_total",
		Help: "Automation executions recorded, by status.",
	}, []string{"status"})

	// AutomateDeadLetters counts failed automation invocations written to the dead-letter queue.
	AutomateDeadLetters = prometheus.NewCounter(prometheus.CounterOpts{
		Name: "onto_automate_dlq_total",
		Help: "Failed automation invocations written to automate.dead_letter.",
	})

	// WritebackDeadLetters counts failed external writeback deliveries written to edits.writeback_dlq.
	WritebackDeadLetters = prometheus.NewCounterVec(prometheus.CounterOpts{
		Name: "onto_writeback_dlq_total",
		Help: "Failed external writeback deliveries written to edits.writeback_dlq, by sink.",
	}, []string{"sink"})

	// PipelineRuns counts executed pipeline runs by terminal status.
	PipelineRuns = prometheus.NewCounterVec(prometheus.CounterOpts{
		Name: "onto_pipeline_runs_total",
		Help: "Pipeline execution runs, by status (SUCCEEDED|FAILED|BLOCKED_BY_QUALITY).",
	}, []string{"status"})

	// PipelineQuarantinedRows counts rows diverted to pipeline.quarantine_row by quality rules.
	PipelineQuarantinedRows = prometheus.NewCounter(prometheus.CounterOpts{
		Name: "onto_pipeline_quarantined_rows_total",
		Help: "Rows diverted to pipeline quarantine by quality expectations.",
	})

	// PipelineCircuitOpenBlocks counts downstream pipeline or materialization dispatches blocked
	// by an open Data Health BLOCK_DOWNSTREAM circuit breaker.
	PipelineCircuitOpenBlocks = prometheus.NewCounterVec(prometheus.CounterOpts{
		Name: "onto_pipeline_circuit_open_blocks_total",
		Help: "Downstream pipeline or materialization dispatches blocked by an open Data Health circuit breaker, by org, ontology, target_kind, target, and object_type.",
	}, []string{"org", "ontology", "target_kind", "target", "object_type"})

	// DataHealthInvariantViolations reports the current number of violating objects detected by
	// declarative cross-object semantic conservation invariants (HC006).
	DataHealthInvariantViolations = prometheus.NewGaugeVec(prometheus.GaugeOpts{
		Name: "onto_data_health_invariant_violations",
		Help: "Violating object count observed by cross-object semantic invariant checks (HC006), by org, ontology, object_type, check_name, invariant_kind, and severity.",
	}, []string{"org", "ontology", "object_type", "check_name", "invariant_kind", "severity"})

	// QuarantineBacklogRows reports the live count of unresolved QUARANTINED rows awaiting steward triage.
	QuarantineBacklogRows = prometheus.NewGaugeVec(prometheus.GaugeOpts{
		Name: "onto_quarantine_backlog_rows",
		Help: "Current number of unresolved QUARANTINED rows awaiting steward triage, by org, ontology, and source (indexer|pipeline).",
	}, []string{"org", "ontology", "source"})

	// FinOpsBudgetUtilization reports the live usage/limit utilization ratio for configured FinOps budgets.
	FinOpsBudgetUtilization = prometheus.NewGaugeVec(prometheus.GaugeOpts{
		Name: "onto_finops_budget_utilization_ratio",
		Help: "Current FinOps budget utilization ratio (used / effective_limit), by org_id, budget_id, scope_kind, scope_id, metric, and period.",
	}, []string{"org_id", "budget_id", "scope_kind", "scope_id", "metric", "period"})

	// FGASyncErrors counts permission sync failures by stage: those of fga-sync (settle|full|outbox|ontology) and those
	// of iam-service (iam: OpenFGA did not get a change yet; iam_refused: OpenFGA refuses a grant).
	FGASyncErrors = prometheus.NewCounterVec(prometheus.CounterOpts{
		Name: "onto_fga_sync_errors_total",
		Help: "OpenFGA synchronization errors, by stage (settle|full|outbox|ontology of fga-sync, iam|iam_refused of iam-service).",
	}, []string{"stage"})

	// FGASyncUnconfirmed reports unconfirmed derived tuples awaiting OpenFGA confirmation.
	FGASyncUnconfirmed = prometheus.NewGaugeVec(prometheus.GaugeOpts{
		Name: "onto_fga_sync_unconfirmed_backlog",
		Help: "Unconfirmed derived tuples awaiting OpenFGA confirmation, by organization and ontology.",
	}, []string{"org", "ontology"})

	// CryptoLegacyDecrypts counts decryptions served by a previous master key during key rotation.
	CryptoLegacyDecrypts = prometheus.NewCounterVec(prometheus.CounterOpts{
		Name: "onto_crypto_legacy_key_decrypts_total",
		Help: "Decryptions using a previous master key during rotation, by scope (iam|secrets).",
	}, []string{"scope"})

	// FunctionReleaseCalls counts hosted function calls by runtime, release version, and result.
	FunctionReleaseCalls = prometheus.NewCounterVec(prometheus.CounterOpts{
		Name: "onto_function_release_calls_total",
		Help: "Hosted function runtime invocations, by runtime, release version, and result (ok|error).",
	}, []string{"runtime", "version", "result"})

	// FunctionCanaryRollbacks counts automatic canary rollbacks triggered by error-rate or breaker guards.
	FunctionCanaryRollbacks = prometheus.NewCounterVec(prometheus.CounterOpts{
		Name: "onto_function_canary_rollbacks_total",
		Help: "Automatic function canary rollbacks triggered by data-plane health guards, by ontology and runtime.",
	}, []string{"ontology", "runtime"})

	// AgentSecurityEvents counts prompt injection detections, sanitizations, HITL downgrades, and blocks.
	AgentSecurityEvents = prometheus.NewCounterVec(prometheus.CounterOpts{
		Name: "onto_agent_security_events_total",
		Help: "Agent prompt injection guardrail detections and enforcement actions, by category, severity, and action.",
	}, []string{"category", "severity", "action"})

	// AgentModelFailovers counts automatic multi-provider LLM failovers triggered by errors or open circuits.
	AgentModelFailovers = prometheus.NewCounterVec(prometheus.CounterOpts{
		Name: "onto_agent_model_failovers_total",
		Help: "Automatic LLM model failovers across ordered provider chains, by from/to provider and reason.",
	}, []string{"from_provider", "from_model", "to_provider", "to_model", "reason"})

	// AgentOnlineEvalScore reports the latest sampled LLM-as-a-Judge quality score for online evaluations.
	AgentOnlineEvalScore = prometheus.NewGaugeVec(prometheus.GaugeOpts{
		Name: "onto_agent_online_eval_score",
		Help: "Latest online LLM-as-a-Judge evaluation score (0..1), by ontology, target kind, and target name.",
	}, []string{"ontology", "target_kind", "target_name"})

	// AgentOnlineEvalRuns counts online evaluation executions and budget-capped skips.
	AgentOnlineEvalRuns = prometheus.NewCounterVec(prometheus.CounterOpts{
		Name: "onto_agent_online_eval_runs_total",
		Help: "Online evaluation outcomes (passed|failed|error|skipped_budget), by ontology and target kind.",
	}, []string{"ontology", "target_kind", "result"})

	// NotifyDeliveries counts outbound notification delivery outcomes by channel kind and outcome.
	NotifyDeliveries = prometheus.NewCounterVec(prometheus.CounterOpts{
		Name: "onto_notify_deliveries_total",
		Help: "Outbound notification delivery outcomes, by channel kind (EMAIL_SMTP|FEISHU|DINGTALK) and outcome (sent|retry|dead_letter).",
	}, []string{"channel_kind", "outcome"})

	// NotifyDeadLetters reports the current count of dead-lettered notification deliveries per organization.
	NotifyDeadLetters = prometheus.NewGaugeVec(prometheus.GaugeOpts{
		Name: "onto_notify_dead_letters",
		Help: "Current number of dead-lettered outbound notification deliveries, by organization.",
	}, []string{"org"})

	// AuditArchiveRuns counts audit cold-archive table/day operations by organization, table, and outcome (archived|pruned|failed).
	AuditArchiveRuns = prometheus.NewCounterVec(prometheus.CounterOpts{
		Name: "onto_audit_archive_runs_total",
		Help: "Audit cold-archive outcomes, by organization, audit table, and outcome (archived|pruned|failed).",
	}, []string{"org", "table", "outcome"})

	// AuditArchiveRows counts compliance audit rows exported to Parquet or pruned after verification.
	AuditArchiveRows = prometheus.NewCounterVec(prometheus.CounterOpts{
		Name: "onto_audit_archive_rows_total",
		Help: "Audit rows exported to cold Parquet archive or pruned after verification, by organization, table, and outcome.",
	}, []string{"org", "table", "outcome"})

	// AuditArchiveBytes counts Parquet bytes written and read-back verified in S3 cold storage.
	AuditArchiveBytes = prometheus.NewCounterVec(prometheus.CounterOpts{
		Name: "onto_audit_archive_bytes_total",
		Help: "Parquet bytes archived and SHA-256 verified in S3 cold storage, by organization and audit table.",
	}, []string{"org", "table"})

	// AuditSIEMDeliveries counts real-time audit SIEM delivery outcomes by organization, sink kind, and outcome (ok|failed).
	AuditSIEMDeliveries = prometheus.NewCounterVec(prometheus.CounterOpts{
		Name: "onto_audit_siem_deliveries_total",
		Help: "Real-time audit SIEM batch delivery outcomes, by organization, kind (SYSLOG_TLS|WEBHOOK), and outcome (ok|failed).",
	}, []string{"org", "kind", "outcome"})

	// AuditSIEMLagSeconds reports the age in seconds of the oldest pending or last-streamed event per SIEM sink.
	AuditSIEMLagSeconds = prometheus.NewGaugeVec(prometheus.GaugeOpts{
		Name: "onto_audit_siem_lag_seconds",
		Help: "Real-time audit SIEM delivery lag in seconds, by organization and sink ID.",
	}, []string{"org", "sink_id"})

	// TenantRateLimited counts API requests rejected with 429 TENANT_RATE_LIMITED by organization.
	TenantRateLimited = prometheus.NewCounterVec(prometheus.CounterOpts{
		Name: "onto_tenant_rate_limited_total",
		Help: "Requests rejected by per-organization QPS rate limits, by organization.",
	}, []string{"org"})

	// TenantQuotaExceeded counts requests rejected with 402 TENANT_QUOTA_EXCEEDED by organization and quota dimension.
	TenantQuotaExceeded = prometheus.NewCounterVec(prometheus.CounterOpts{
		Name: "onto_tenant_quota_exceeded_total",
		Help: "Requests rejected by per-organization hard quotas, by organization and dimension.",
	}, []string{"org", "dimension"})

	// TenantSuspendedBlocked counts requests rejected with 403 ORGANIZATION_SUSPENDED by organization.
	TenantSuspendedBlocked = prometheus.NewCounterVec(prometheus.CounterOpts{
		Name: "onto_tenant_suspended_blocked_total",
		Help: "Requests blocked because the target organization is suspended or offboarded, by organization.",
	}, []string{"org"})

	// IAMEmergencyAccessActivations counts Break-Glass emergency access activations by organization.
	IAMEmergencyAccessActivations = prometheus.NewCounterVec(prometheus.CounterOpts{
		Name: "onto_iam_emergency_access_activations_total",
		Help: "Total number of Break-Glass emergency access sessions activated, by organization.",
	}, []string{"org"})
)

func init() {
	Registry.MustRegister(
		collectors.NewGoCollector(),
		collectors.NewProcessCollector(collectors.ProcessCollectorOpts{}),
		HTTPRequests, HTTPDuration, HTTPClientRequests, HTTPClientDuration, DBQueryDuration,
		ActionRuns, ActionDuration, EffectDuration, SweeperItems, RateLimited,
		IndexerSyncDuration, IndexerRows, IndexerCursorLag, IndexerLastSuccess, WorkLeaseHeld,
		FGACheckDuration, QueryScanned,
		QueryVisibility, QueryPushdownFallbacks, FGAListDuration, FGAListResults, FGAListCache,
		RateLimitStoreErrors, RuntimeCallDuration, RuntimeRejections, RuntimeCircuitOpen,
		SearchDuration, EmbeddingDuration, AutomateCycleBreaks,
		IAMAuthAttempts, IAMAccountLockouts, IAMMFAVerifications, IAMTokensIssued, IAMTokensRevoked, IAMEmergencyAccessActivations,
		WorkbenchOperations, WorkbenchDuration,
		AgentLLMRequests, AgentLLMDuration, AgentQuotaRejections, AgentWorkflowRuns,
		AutomateRuns, AutomateDeadLetters, WritebackDeadLetters,
		PipelineRuns, PipelineQuarantinedRows, PipelineCircuitOpenBlocks, DataHealthInvariantViolations, QuarantineBacklogRows, FinOpsBudgetUtilization,
		FGASyncErrors, FGASyncUnconfirmed,
		CryptoLegacyDecrypts,
		FunctionReleaseCalls, FunctionCanaryRollbacks,
		AgentSecurityEvents, AgentModelFailovers, AgentOnlineEvalScore, AgentOnlineEvalRuns,
		NotifyDeliveries, NotifyDeadLetters,
		AuditArchiveRuns, AuditArchiveRows, AuditArchiveBytes,
		AuditSIEMDeliveries, AuditSIEMLagSeconds,
		TenantRateLimited, TenantQuotaExceeded, TenantSuspendedBlocked,
	)
}

// maxLabelValues bounds the distinct values of a caller-influenced label (action types, object
// types); further values are reported as "other".
const maxLabelValues = 200

type labelSet struct {
	mu   sync.Mutex
	seen map[string]bool
}

func (s *labelSet) bound(v string) string {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.seen == nil {
		s.seen = map[string]bool{}
	}
	if s.seen[v] {
		return v
	}
	if len(s.seen) >= maxLabelValues {
		return "other"
	}
	s.seen[v] = true
	return v
}

var (
	actionTypes labelSet
	objectTypes labelSet
)

func result(err error) string {
	if err != nil {
		return "error"
	}
	return "ok"
}

// ObserveHTTP records one served request.
func ObserveHTTP(method, route string, status int, d time.Duration) {
	HTTPRequests.WithLabelValues(method, route, strconv.Itoa(status)).Inc()
	HTTPDuration.WithLabelValues(method, route).Observe(d.Seconds())
}

// CountTenantRateLimited increments the per-tenant QPS rate-limit counter.
func CountTenantRateLimited(orgID string) {
	if orgID == "" {
		orgID = "default"
	}
	TenantRateLimited.WithLabelValues(orgID).Inc()
}

// CountTenantQuotaExceeded increments the per-tenant quota-exceeded counter.
func CountTenantQuotaExceeded(orgID, dimension string) {
	if orgID == "" {
		orgID = "default"
	}
	TenantQuotaExceeded.WithLabelValues(orgID, dimension).Inc()
}

// CountTenantSuspendedBlocked increments the suspended-organization block counter.
func CountTenantSuspendedBlocked(orgID string) {
	if orgID == "" {
		orgID = "default"
	}
	TenantSuspendedBlocked.WithLabelValues(orgID).Inc()
}

// ObserveHTTPClient records one outgoing request; status 0 means no response was received.
func ObserveHTTPClient(host, method string, status int, d time.Duration) {
	code := "error"
	if status > 0 {
		code = strconv.Itoa(status)
	}
	HTTPClientRequests.WithLabelValues(host, method, code).Inc()
	HTTPClientDuration.WithLabelValues(host).Observe(d.Seconds())
}

// ObserveDBQuery records one PostgreSQL statement.
func ObserveDBQuery(operation string, err error, d time.Duration) {
	DBQueryDuration.WithLabelValues(operation, result(err)).Observe(d.Seconds())
}

// ObserveAction records one engine invocation.
func ObserveAction(actionType, mode, outcome string, d time.Duration) {
	actionType = actionTypes.bound(actionType)
	ActionRuns.WithLabelValues(actionType, mode, outcome).Inc()
	ActionDuration.WithLabelValues(actionType, mode).Observe(d.Seconds())
}

// ObserveEffect records one effect attempt.
func ObserveEffect(kind, mode string, err error, d time.Duration) {
	EffectDuration.WithLabelValues(kind, mode, result(err)).Observe(d.Seconds())
}

// AddSweep records one sweep's counts.
func AddSweep(writebacks, resolved, sideEffects, errs int) {
	SweeperItems.WithLabelValues("writeback").Add(float64(writebacks))
	SweeperItems.WithLabelValues("resolved").Add(float64(resolved))
	SweeperItems.WithLabelValues("side_effects").Add(float64(sideEffects))
	SweeperItems.WithLabelValues("error").Add(float64(errs))
}

// IndexerRowCounts is the subset of objstore.SyncStats the indexer reports (kept here so this
// package does not import objstore).
type IndexerRowCounts struct {
	Inserted, Updated, Unchanged, Skipped, Deleted int
}

// IndexerSource names what the indexer keeps in sync: a source of an ontology, for one organization.
type IndexerSource struct {
	Org, Ontology, Source string
}

// ObserveIndexerSync records one source sync.
func ObserveIndexerSync(src IndexerSource, mode string, rows IndexerRowCounts, err error, d time.Duration) {
	IndexerSyncDuration.WithLabelValues(src.Org, src.Ontology, src.Source, mode, result(err)).Observe(d.Seconds())
	add := func(op string, n int) {
		if n > 0 {
			IndexerRows.WithLabelValues(src.Org, src.Ontology, src.Source, op).Add(float64(n))
		}
	}
	add("inserted", rows.Inserted)
	add("updated", rows.Updated)
	add("unchanged", rows.Unchanged)
	add("skipped", rows.Skipped)
	add("deleted", rows.Deleted)
	if err == nil {
		IndexerLastSuccess.WithLabelValues(src.Org, src.Ontology, src.Source).SetToCurrentTime()
	}
}

// SetIndexerLag sets the cursor lag of src (0 when caught up).
func SetIndexerLag(src IndexerSource, lag time.Duration) {
	if lag < 0 {
		lag = 0
	}
	IndexerCursorLag.WithLabelValues(src.Org, src.Ontology, src.Source).Set(lag.Seconds())
}

// ForgetIndexer drops the gauges of an ontology that is no longer synchronized for an organization, which would
// otherwise look like one that has stopped working.
func ForgetIndexer(org, ontology string) {
	labels := prometheus.Labels{"org": org, "ontology": ontology}
	IndexerCursorLag.DeletePartialMatch(labels)
	IndexerLastSuccess.DeletePartialMatch(labels)
}

// SetWorkLease records whether this replica does the work of a background service for an ontology.
func SetWorkLease(worker, org, ontology string, held bool) {
	v := 0.0
	if held {
		v = 1
	}
	WorkLeaseHeld.WithLabelValues(worker, org, ontology).Set(v)
}

// ForgetWorkLease drops an ontology that the service no longer works on.
func ForgetWorkLease(worker, org, ontology string) {
	WorkLeaseHeld.DeleteLabelValues(worker, org, ontology)
}

// CountRateLimited records one rejected request.
func CountRateLimited(actionType string) {
	RateLimited.WithLabelValues(actionTypes.bound(actionType)).Inc()
}

// ObserveFGACheck records one OpenFGA Check.
func ObserveFGACheck(allowed bool, err error, d time.Duration) {
	label := "denied"
	switch {
	case err != nil:
		label = "error"
	case allowed:
		label = "allowed"
	}
	FGACheckDuration.WithLabelValues(label).Observe(d.Seconds())
}

// ObserveQueryScan records how many candidates one query read.
func ObserveQueryScan(operation, objectType string, scanned int) {
	QueryScanned.WithLabelValues(operation, objectTypes.bound(objectType)).Observe(float64(scanned))
}

// CountQueryVisibility records the permission-filtering strategy of one read.
func CountQueryVisibility(operation, strategy string) {
	QueryVisibility.WithLabelValues(operation, strategy).Inc()
}

// CountPushdownFallback records one read that could not use push-down.
func CountPushdownFallback(reason string) {
	QueryPushdownFallbacks.WithLabelValues(reason).Inc()
}

// ObserveFGAList records one OpenFGA ListObjects call.
func ObserveFGAList(results int, complete bool, err error, d time.Duration) {
	label := "complete"
	switch {
	case err != nil:
		label = "error"
	case !complete:
		label = "incomplete"
	}
	FGAListDuration.WithLabelValues(label).Observe(d.Seconds())
	if err == nil {
		FGAListResults.Observe(float64(results))
	}
}

// CountFGAListCache records one visible-set cache lookup.
func CountFGAListCache(hit bool) {
	if hit {
		FGAListCache.WithLabelValues("hit").Inc()
		return
	}
	FGAListCache.WithLabelValues("miss").Inc()
}

// CountRateLimitStoreError records a shared rate limit store failure.
func CountRateLimitStoreError(store, outcome string) {
	RateLimitStoreErrors.WithLabelValues(store, outcome).Inc()
}

// ObserveRuntimeCall records one out-of-process function call that was actually sent.
func ObserveRuntimeCall(runtime string, err error, d time.Duration) {
	RuntimeCallDuration.WithLabelValues(runtime, result(err)).Observe(d.Seconds())
}

// CountRuntimeRejection records one call turned away before it was sent.
func CountRuntimeRejection(runtime, reason string) {
	RuntimeRejections.WithLabelValues(runtime, reason).Inc()
}

// SetRuntimeCircuitOpen sets whether a runtime's circuit breaker is open.
func SetRuntimeCircuitOpen(runtime string, open bool) {
	v := 0.0
	if open {
		v = 1
	}
	RuntimeCircuitOpen.WithLabelValues(runtime).Set(v)
}

// ObserveSearch records one OpenSearch query.
func ObserveSearch(mode string, err error, d time.Duration) {
	SearchDuration.WithLabelValues(mode, result(err)).Observe(d.Seconds())
}

// ObserveEmbedding records one embedding provider call.
func ObserveEmbedding(err error, d time.Duration) {
	EmbeddingDuration.WithLabelValues(result(err)).Observe(d.Seconds())
}

// CountAutomateCycleBreak records one automation trigger halted by the recursion depth guard.
func CountAutomateCycleBreak(automation string) {
	AutomateCycleBreaks.WithLabelValues(actionTypes.bound(automation)).Inc()
}

// CountIAMAuthAttempt records one IAM credential verification attempt.
func CountIAMAuthAttempt(method, outcome string) {
	IAMAuthAttempts.WithLabelValues(method, outcome).Inc()
}

// CountIAMAccountLockout records one account lockout triggered by repeated failures.
func CountIAMAccountLockout() {
	IAMAccountLockouts.Inc()
}

// CountIAMMFAVerification records one TOTP / recovery-code check outcome.
func CountIAMMFAVerification(ok bool) {
	if ok {
		IAMMFAVerifications.WithLabelValues("success").Inc()
		return
	}
	IAMMFAVerifications.WithLabelValues("failed").Inc()
}

// CountIAMTokenIssued records one minted access token.
func CountIAMTokenIssued(kind string) {
	IAMTokensIssued.WithLabelValues(kind).Inc()
}

// CountIAMTokenRevoked records one revoked session or token.
func CountIAMTokenRevoked(reason string) {
	IAMTokensRevoked.WithLabelValues(reason).Inc()
}

// ObserveWorkbenchOperation records one workbench-service business operation.
func ObserveWorkbenchOperation(operation string, err error, d time.Duration) {
	WorkbenchOperations.WithLabelValues(operation, result(err)).Inc()
	WorkbenchDuration.WithLabelValues(operation).Observe(d.Seconds())
}

// ObserveAgentLLM records one Agent/Logic/Workflow LLM provider call.
func ObserveAgentLLM(provider, mode string, err error, d time.Duration) {
	if provider == "" {
		provider = "unknown"
	}
	if mode == "" {
		mode = "live"
	}
	AgentLLMRequests.WithLabelValues(provider, mode, result(err)).Inc()
	AgentLLMDuration.WithLabelValues(provider, mode).Observe(d.Seconds())
}

// CountAgentQuotaRejection records one HTTP 429 AI quota rejection.
func CountAgentQuotaRejection(scope string) {
	if scope == "" {
		scope = "default"
	}
	AgentQuotaRejections.WithLabelValues(scope).Inc()
}

// CountAgentWorkflowRun records one Agent workflow terminal or paused transition.
func CountAgentWorkflowRun(status string) {
	AgentWorkflowRuns.WithLabelValues(status).Inc()
}

// CountAgentSecurityEvent records one prompt injection guardrail security event.
func CountAgentSecurityEvent(category, severity, action string) {
	AgentSecurityEvents.WithLabelValues(category, severity, action).Inc()
}

// CountAgentModelFailover records one automatic LLM failover between primary and backup models.
func CountAgentModelFailover(fromProvider, fromModel, toProvider, toModel, reason string) {
	if reason == "" {
		reason = "provider_error"
	}
	AgentModelFailovers.WithLabelValues(fromProvider, fromModel, toProvider, toModel, reason).Inc()
}

// ObserveAgentOnlineEval records one online evaluation score and outcome.
func ObserveAgentOnlineEval(ontology, targetKind, targetName string, score float64, passed bool, err error) {
	ontLabel := actionTypes.bound(ontology)
	tgtLabel := objectTypes.bound(targetName)
	if err != nil {
		AgentOnlineEvalRuns.WithLabelValues(ontLabel, targetKind, "error").Inc()
		return
	}
	AgentOnlineEvalScore.WithLabelValues(ontLabel, targetKind, tgtLabel).Set(score)
	if passed {
		AgentOnlineEvalRuns.WithLabelValues(ontLabel, targetKind, "passed").Inc()
	} else {
		AgentOnlineEvalRuns.WithLabelValues(ontLabel, targetKind, "failed").Inc()
	}
}

// CountAgentOnlineEvalSkipped records an online eval sample skipped due to daily count or cost limits.
func CountAgentOnlineEvalSkipped(ontology, targetKind string) {
	AgentOnlineEvalRuns.WithLabelValues(actionTypes.bound(ontology), targetKind, "skipped_budget").Inc()
}

// CountAutomateRun records one automation run history status.
func CountAutomateRun(status string) {
	AutomateRuns.WithLabelValues(status).Inc()
}

// CountAutomateDLQ records one automation dead-letter entry.
func CountAutomateDLQ() {
	AutomateDeadLetters.Inc()
}

// CountWritebackDLQ records one external writeback dead-letter entry.
func CountWritebackDLQ(sink string) {
	WritebackDeadLetters.WithLabelValues(actionTypes.bound(sink)).Inc()
}

// CountPipelineRun records one executed pipeline run and any quarantined rows.
func CountPipelineRun(status string, quarantined int) {
	PipelineRuns.WithLabelValues(status).Inc()
	if quarantined > 0 {
		PipelineQuarantinedRows.Add(float64(quarantined))
	}
}

// CountPipelineCircuitOpenBlock increments onto_pipeline_circuit_open_blocks_total when an open
// Data Health BLOCK_DOWNSTREAM circuit breaker stops a downstream dispatch.
func CountPipelineCircuitOpenBlock(org, ontology, targetKind, target, objectType string) {
	if org == "" {
		org = "default"
	}
	PipelineCircuitOpenBlocks.WithLabelValues(org, ontology, targetKind, target, objectType).Inc()
}

// SetDataHealthInvariantViolations records the latest violating object count for one cross-object
// semantic invariant check (HC006) onto onto_data_health_invariant_violations.
func SetDataHealthInvariantViolations(org, ontology, objectType, checkName, invariantKind, severity string, violations int64) {
	if org == "" {
		org = "default"
	}
	if violations < 0 {
		violations = 0
	}
	DataHealthInvariantViolations.WithLabelValues(
		org,
		actionTypes.bound(ontology),
		objectTypes.bound(objectType),
		actionTypes.bound(checkName),
		invariantKind,
		severity,
	).Set(float64(violations))
}

// CountFGASyncError records one OpenFGA synchronization failure.
func CountFGASyncError(stage string) {
	FGASyncErrors.WithLabelValues(stage).Inc()
}

// SetFGASyncUnconfirmed sets the unconfirmed derived tuple backlog gauge.
func SetFGASyncUnconfirmed(org, ontology string, count int) {
	if count < 0 {
		count = 0
	}
	FGASyncUnconfirmed.WithLabelValues(org, ontology).Set(float64(count))
}

// ForgetFGASync removes the FGA sync backlog gauge when a replica drops an ontology lease.
func ForgetFGASync(org, ontology string) {
	FGASyncUnconfirmed.DeleteLabelValues(org, ontology)
}

// CountCryptoLegacyDecrypt records one decryption served by a rotated previous master key.
func CountCryptoLegacyDecrypt(scope string) {
	CryptoLegacyDecrypts.WithLabelValues(scope).Inc()
}

// ObserveFunctionReleaseCall records one hosted function invocation tagged with its release version.
func ObserveFunctionReleaseCall(runtime, version string, err error) {
	if version == "" {
		version = "default"
	}
	FunctionReleaseCalls.WithLabelValues(runtime, actionTypes.bound(version), result(err)).Inc()
}

// CountFunctionCanaryRollback increments the automatic canary rollback counter.
func CountFunctionCanaryRollback(ontology, runtime string) {
	FunctionCanaryRollbacks.WithLabelValues(actionTypes.bound(ontology), actionTypes.bound(runtime)).Inc()
}

// RecordNotifyDelivery records one outbound notification delivery attempt outcome.
func RecordNotifyDelivery(channelKind, outcome string) {
	NotifyDeliveries.WithLabelValues(channelKind, outcome).Inc()
}

// SetNotifyDeadLetters updates the dead-letter backlog gauge for an organization.
func SetNotifyDeadLetters(org string, count int64) {
	if org == "" {
		org = "default"
	}
	if count < 0 {
		count = 0
	}
	NotifyDeadLetters.WithLabelValues(org).Set(float64(count))
}

// ObserveAuditArchive records one audit cold-archive export, prune, or failure outcome.
func ObserveAuditArchive(org, table, outcome string, rows, byteSize int64) {
	if org == "" {
		org = "default"
	}
	AuditArchiveRuns.WithLabelValues(org, table, outcome).Inc()
	if rows > 0 {
		AuditArchiveRows.WithLabelValues(org, table, outcome).Add(float64(rows))
	}
	if byteSize > 0 && outcome == "archived" {
		AuditArchiveBytes.WithLabelValues(org, table).Add(float64(byteSize))
	}
}

// ObserveAuditSIEMDelivery records one real-time audit SIEM delivery outcome (ok|failed).
func ObserveAuditSIEMDelivery(org, kind, outcome string) {
	if org == "" {
		org = "default"
	}
	AuditSIEMDeliveries.WithLabelValues(org, kind, outcome).Inc()
}

// SetAuditSIEMLag sets the delivery lag gauge in seconds for one SIEM sink.
func SetAuditSIEMLag(org, sinkID string, lagSeconds float64) {
	if org == "" {
		org = "default"
	}
	if lagSeconds < 0 {
		lagSeconds = 0
	}
	AuditSIEMLagSeconds.WithLabelValues(org, sinkID).Set(lagSeconds)
}

// SetQuarantineBacklogRows updates the live unresolved quarantine row backlog gauge.
func SetQuarantineBacklogRows(org, ontology, source string, count int64) {
	if org == "" {
		org = "default"
	}
	if count < 0 {
		count = 0
	}
	QuarantineBacklogRows.WithLabelValues(
		org,
		actionTypes.bound(ontology),
		source,
	).Set(float64(count))
}

// CountEmergencyAccessActivated records one Break-Glass emergency access session activation.
func CountEmergencyAccessActivated(org string) {
	if org == "" {
		org = "default"
	}
	IAMEmergencyAccessActivations.WithLabelValues(org).Inc()
}

// SetFinOpsBudgetUtilization updates the live utilization ratio gauge for one FinOps budget.
func SetFinOpsBudgetUtilization(orgID, budgetID, scopeKind, scopeID, metric, period string, ratio float64) {
	if orgID == "" {
		orgID = "default"
	}
	if ratio < 0 {
		ratio = 0
	}
	FinOpsBudgetUtilization.WithLabelValues(orgID, budgetID, scopeKind, scopeID, metric, period).Set(ratio)
}

// DeleteFinOpsBudgetUtilization removes the utilization gauge series for a deleted or disabled budget.
func DeleteFinOpsBudgetUtilization(orgID, budgetID, scopeKind, scopeID, metric, period string) {
	if orgID == "" {
		orgID = "default"
	}
	FinOpsBudgetUtilization.DeleteLabelValues(orgID, budgetID, scopeKind, scopeID, metric, period)
}
