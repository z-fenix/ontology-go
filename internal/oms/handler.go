package oms

import (
	"context"
	"errors"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/go-chi/chi/v5"

	"github.com/acme/ontology/internal/audit"
	"github.com/acme/ontology/internal/auth"
	"github.com/acme/ontology/internal/compassguard"
	"github.com/acme/ontology/internal/eventsub"
	"github.com/acme/ontology/internal/fnhost"
	"github.com/acme/ontology/internal/idgen"
	"github.com/acme/ontology/internal/notify"
	"github.com/acme/ontology/internal/pipeline"
	"github.com/acme/ontology/internal/platform/apperr"
	"github.com/acme/ontology/internal/platform/httpx"
	"github.com/acme/ontology/internal/secrets"
	"github.com/acme/ontology/internal/spec"
	"github.com/acme/ontology/internal/tenant"
)

// Handler exposes the OMS HTTP API (Spec §5.5).
type Handler struct {
	svc         *Service
	store       *Store
	auth        auth.Authenticator
	ownerGroups []string
	// dropEditsGroups, when set, may confirm dropAllEdits migrations (see SetDropEditsGroups).
	dropEditsGroups    []string
	codeGen            *idgen.Engine
	vault              *secrets.Store
	secrets            *secrets.Provider
	egress             *secrets.EgressStore
	pipelines          *pipeline.Executor
	materializations   *pipeline.MaterializationExecutor
	orchestrator       *pipeline.Orchestrator
	compass            *CompassStore
	portal             PortalStore
	portalOntologiesFn func(ctx context.Context) ([]*spec.CompiledOntology, error)
	readAudit          audit.ReadAuditStore
	runnerToken        string
	fnhost             *fnhost.Service
	serviceToken       string
	notifySvc          *notify.Service
	notifyHub          *NotifyHub
	eventSubs          *eventsub.Engine
	nowFn              func() time.Time
}

// SetDropEditsGroups restricts confirming dropAllEdits migrations (which discard user edits) to
// members of groups, on top of the owner groups needed to publish at all. Empty: any publisher.
func (h *Handler) SetDropEditsGroups(groups []string) { h.dropEditsGroups = groups }

// SetCodeEngine attaches the business code rule engine powering /code-rules endpoints.
func (h *Handler) SetCodeEngine(eng *idgen.Engine) { h.codeGen = eng }

// NewHandler builds the OMS handler. Every /api/v1 call must authenticate; publishing and
// activating versions additionally require membership in one of ownerGroups. An empty
// ownerGroups leaves that to DefaultOwnerGroups.
func NewHandler(svc *Service, store *Store, a auth.Authenticator, ownerGroups []string) *Handler {
	ownerGroups = auth.SplitList(strings.Join(ownerGroups, ","))
	if len(ownerGroups) == 0 {
		ownerGroups = DefaultOwnerGroups
	}
	return &Handler{svc: svc, store: store, auth: a, ownerGroups: ownerGroups, secrets: &secrets.Provider{}}
}

// DefaultOwnerGroups publish and activate versions when no owner groups are configured.
var DefaultOwnerGroups = []string{"sys_admin", "platform_admin"}

type principalKey struct{}
type branchNameKey struct{}

var branchSubRoutes = []string{"/versions", "/diff", "/global-diff", "/impact", "/files", "/validate", "/export", "/merge", "/sync-main", "/resolve-conflicts", "/copilot/propose", "/hyperauto/bootstrap"}

// branchSlashMiddleware allows Git-style branch names containing "/" (e.g. "feat/studio-e2e")
// to route cleanly through single-segment /branches/{branch}/... chi routes even after Nginx
// or net/http decodes "%2F" to "/".
func branchSlashMiddleware(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		p := r.URL.Path
		const marker = "/branches/"
		if idx := strings.Index(p, marker); idx >= 0 {
			prefix := p[:idx+len(marker)]
			rest := p[idx+len(marker):]
			suffix := ""
			for _, s := range branchSubRoutes {
				if strings.HasSuffix(rest, s) {
					suffix = s
					rest = strings.TrimSuffix(rest, s)
					break
				}
			}
			if strings.Contains(rest, "/") {
				r2 := r.Clone(context.WithValue(r.Context(), branchNameKey{}, rest))
				r2.URL.Path = prefix + "_slash_branch_" + suffix
				r2.URL.RawPath = ""
				next.ServeHTTP(w, r2)
				return
			}
		}
		next.ServeHTTP(w, r)
	})
}

func branchParam(r *http.Request) string {
	if v, ok := r.Context().Value(branchNameKey{}).(string); ok && v != "" {
		return v
	}
	return chi.URLParam(r, "branch")
}

func principalFrom(r *http.Request) auth.Principal {
	p, _ := r.Context().Value(principalKey{}).(auth.Principal)
	return p
}

func (h *Handler) authenticate(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		p, err := h.auth.Authenticate(r)
		if err != nil {
			httpx.WriteError(w, r, err)
			return
		}
		ctx := tenant.WithOrg(context.WithValue(r.Context(), principalKey{}, p), p.OrgID)
		next.ServeHTTP(w, r.WithContext(ctx))
	})
}

// isOwner reports whether the caller belongs to a group that administers the ontologies.
func (h *Handler) isOwner(r *http.Request) bool {
	return auth.HasAnyGroup(principalFrom(r), h.ownerGroups)
}

// requireOwner guards routes that change shared state, and routes that return source rows, rejected
// records or secret metadata without applying the caller's object permissions.
func (h *Handler) requireOwner(next http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if !h.isOwner(r) {
			httpx.WriteError(w, r, apperr.New(http.StatusForbidden, "PERMISSION_DENIED",
				"this operation requires membership in one of %v", h.ownerGroups))
			return
		}
		next(w, r)
	}
}

// Routes mounts the OMS endpoints under /api/v1.
func (h *Handler) Routes() http.Handler {
	r := chi.NewRouter()
	r.Use(branchSlashMiddleware)
	r.Get("/healthz", func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusOK) })
	r.Post("/internal/pipelines/runs/{runId}/materialize", h.materializePipelineRun)
	r.Post("/internal/pipelines/egress/check", h.checkPipelineEgress)
	r.Get("/api/v1/internal/runtimes/routing", h.getInternalRuntimeRouting)
	r.Post("/api/v1/internal/runtimes/auto-rollback", h.postInternalRuntimeAutoRollback)
	r.Post("/api/v1/ingest/{ont}/{objectType}", h.pushIngest)
	r.Post("/api/v1/ontologies/{ont}/gitops/webhook", h.handleGitOpsWebhook)
	r.With(h.authenticate).Get("/api/v1/ontologies", h.listOntologies)
	r.With(h.authenticate).Get("/api/v1/runtimes", h.listAllRuntimes)
	r.With(h.authenticate).Get("/api/v1/search/catalog", h.searchCatalog)
	r.With(h.authenticate).Get("/api/v1/finops/summary", h.requireOwner(h.getFinOpsSummary))
	r.With(h.authenticate).Get("/api/v1/finops/budgets", h.requireOwner(h.listFinOpsBudgets))
	r.With(h.authenticate).Post("/api/v1/finops/budgets", h.requireOwner(h.upsertFinOpsBudget))
	r.With(h.authenticate).Put("/api/v1/finops/budgets/{id}", h.requireOwner(h.updateFinOpsBudget))
	r.With(h.authenticate).Delete("/api/v1/finops/budgets/{id}", h.requireOwner(h.deleteFinOpsBudget))
	r.With(h.authenticate).Get("/api/v1/finops/budgets/alerts", h.requireOwner(h.listFinOpsBudgetAlerts))
	r.With(h.authenticate).Post("/api/v1/finops/budgets/evaluate", h.requireOwner(h.evaluateFinOpsBudgets))
	r.Route("/api/v1/packages", func(r chi.Router) {
		r.Use(h.authenticate)
		r.Get("/", h.listPackages)
		r.Post("/export", h.exportPackage)
		r.Post("/inspect", h.inspectPackage)
		r.Post("/plan", h.planPackageInstall)
		r.Post("/preflight-diff", h.requireOwner(h.preflightPackageDiff))
		r.Post("/install", h.requireOwner(h.installPackage))
		r.Post("/upgrade", h.requireOwner(h.upgradePackage))
		r.Post("/rollback", h.requireOwner(h.rollbackPackage))
		r.Post("/uninstall", h.requireOwner(h.uninstallPackage))
		r.Get("/releases", h.listPackageReleases)
		r.Post("/releases", h.requireOwner(h.publishPackageRelease))
		r.Get("/releases/{name}/{version}/download", h.downloadPackageRelease)
		r.Post("/releases/{name}/{version}/yank", h.requireOwner(h.yankPackageRelease))
	})
	r.Route("/api/v1/secrets", func(r chi.Router) {
		r.Use(h.authenticate)
		r.Get("/", h.requireOwner(h.listSecrets))
		r.Get("/audit", h.requireOwner(h.listSecretAudit))
		for _, name := range []string{"/{name}", "/{name}/*"} {
			r.Put(name, h.requireOwner(h.putSecret))
			r.Delete(name, h.requireOwner(h.deleteSecret))
		}
	})
	r.Route("/api/v1/security/egress", func(r chi.Router) {
		r.Use(h.authenticate)
		r.Get("/", h.getEgressPolicy)
		r.Put("/", h.requireOwner(h.putEgressPolicy))
		r.Post("/check", h.checkEgressURL)
	})
	r.Route("/api/v1/notifications", func(r chi.Router) {
		r.Use(h.authenticate)
		r.Get("/inbox", h.listNotificationInbox)
		r.Get("/stream", h.streamNotificationInbox)
		r.Post("/inbox/read-all", h.markAllNotificationsRead)
		r.Post("/inbox/{id}/read", h.markNotificationRead)
		r.Get("/preferences", h.getNotificationPreferences)
		r.Put("/preferences", h.putNotificationPreferences)
		r.Get("/channels", h.requireOwner(h.listNotificationChannels))
		r.Post("/channels", h.requireOwner(h.createNotificationChannel))
		r.Put("/channels/{channelId}", h.requireOwner(h.updateNotificationChannel))
		r.Delete("/channels/{channelId}", h.requireOwner(h.deleteNotificationChannel))
		r.Post("/channels/{channelId}/test", h.requireOwner(h.testNotificationChannel))
		r.Get("/deliveries", h.requireOwner(h.listNotificationDeliveries))
		r.Post("/deliveries/{deliveryId}/retry", h.requireOwner(h.retryNotificationDelivery))
	})
	r.Route("/api/v1/projects", func(r chi.Router) {
		r.Use(h.authenticate)
		r.Get("/", h.listProjects)
		r.Get("/trash", h.listTrashedProjects)
		r.Post("/", h.requireOwner(h.upsertProject))
		r.Get("/{projectId}", h.getProject)
		r.Put("/{projectId}", h.requireOwner(h.updateProject))
		r.Delete("/{projectId}", h.requireOwner(h.deleteProject))
		r.Post("/{projectId}/trash", h.requireOwner(h.trashProject))
		r.Post("/{projectId}/restore", h.requireOwner(h.restoreProject))
		r.Get("/{projectId}/resources", h.listProjectResources)
		r.Post("/{projectId}/resources", h.requireOwner(h.mountProjectResource))
		r.Delete("/{projectId}/resources/{resourceRowId}", h.requireOwner(h.unmountProjectResource))
		r.Post("/{projectId}/resources/{resourceRowId}/trash", h.requireOwner(h.trashProjectResource))
		r.Post("/{projectId}/resources/{resourceRowId}/restore", h.requireOwner(h.restoreProjectResource))
	})
	r.Route("/api/v1/portal", func(r chi.Router) {
		r.Use(h.authenticate)
		r.Get("/me", h.getPortalMe)
		r.Get("/search", h.searchPortal)
		r.Get("/workspaces", h.requireOwner(h.listPortalWorkspaces))
		r.Post("/workspaces", h.requireOwner(h.createPortalWorkspace))
		r.Put("/workspaces/{id}", h.requireOwner(h.updatePortalWorkspace))
		r.Delete("/workspaces/{id}", h.requireOwner(h.deletePortalWorkspace))
	})
	r.Route("/api/v1/ontologies/{ont}", func(r chi.Router) {
		r.Use(h.authenticate)
		r.Delete("/", h.requireOwner(h.deleteOntology))
		r.Get("/federation", h.getFederationDependencies)
		r.Get("/runtimes", h.listOntologyRuntimes)
		r.Put("/runtimes/{name}", h.requireOwner(h.upsertRuntime))
		r.Delete("/runtimes/{name}", h.requireOwner(h.deleteRuntime))
		r.Get("/functions/packages", h.listFunctionPackages)
		r.Get("/functions/audit", h.listFunctionHostAudit)
		r.Post("/functions/tests/run", h.requireContributor(h.runFunctionContractTests))
		r.Get("/functions/packages/{name}", h.getFunctionPackage)
		r.Put("/functions/packages/{name}", h.requireOwner(h.upsertFunctionPackage))
		r.Post("/functions/packages/{name}/rotate-token", h.requireOwner(h.rotateFunctionPackageToken))
		r.Get("/functions/packages/{name}/releases", h.listFunctionReleases)
		r.Post("/functions/packages/{name}/releases", h.requireOwner(h.deployFunctionRelease))
		r.Put("/functions/packages/{name}/rollout", h.requireOwner(h.updateFunctionRollout))
		r.Post("/functions/packages/{name}/promote", h.requireOwner(h.promoteFunctionRelease))
		r.Post("/functions/packages/{name}/rollback", h.requireOwner(h.rollbackFunctionPackage))
		r.Post("/functions/packages/{name}/releases/{version}/retire", h.requireOwner(h.retireFunctionRelease))
		r.Get("/functions/packages/{name}/releases/{version}/logs", h.requireOwner(h.getFunctionReleaseLogs))
		r.Get("/compute-modules", h.listComputeModules)
		r.Get("/compute-modules/{name}", h.getComputeModule)
		r.Put("/compute-modules/{name}", h.requireOwner(h.upsertComputeModule))
		r.Delete("/compute-modules/{name}", h.requireOwner(h.deleteComputeModule))
		r.Post("/compute-modules/{name}/start", h.requireOwner(h.startComputeModule))
		r.Post("/compute-modules/{name}/stop", h.requireOwner(h.stopComputeModule))
		r.Post("/compute-modules/{name}/scale", h.requireOwner(h.scaleComputeModule))
		r.Post("/compute-modules/{name}/restart", h.requireOwner(h.restartComputeModule))
		r.Post("/compute-modules/{name}/rotate-token", h.requireOwner(h.rotateComputeModuleToken))
		r.Get("/compute-modules/{name}/logs", h.requireOwner(h.getComputeModuleLogs))
		r.Get("/code-rules", h.listCodeRules)
		r.Put("/code-rules/{rule}", h.requireOwner(h.upsertCodeRule))
		r.Post("/code-rules/{rule}/preview", h.previewCodeRule)
		r.Post("/code-rules/{rule}/allocate", h.requireOwner(h.allocateCodeRule))
		r.Post("/versions", h.requireOwner(h.publish))
		r.Get("/versions", h.listVersions)
		r.Get("/versions/{v}", h.getVersion)
		r.Get("/versions/{v}/diff", h.diffVersion)
		r.Post("/versions/{v}/impact", h.versionImpact)
		r.Post("/versions/{v}/activate", h.requireOwner(h.activate))
		r.Get("/lineage", h.getLineage)
		r.Post("/impact", h.diffImpact)
		r.Post("/diff/impact", h.diffImpact)
		r.Get("/compiled", h.getCompiled)
		r.Get("/objectTypes", h.listObjectTypes)
		r.Get("/objectTypes/{apiName}", h.getObjectType)
		r.Get("/actionTypes", h.listActionTypes)
		r.Get("/actionTypes/{apiName}", h.getActionType)
		r.Get("/workshopApps", h.listWorkshopApps)
		r.Get("/workshopApps/{appName}", h.getWorkshopApp)
		r.Get("/sdkApps", h.listSDKApps)
		r.Post("/sdkApps", h.requireOwner(h.createSDKApp))
		r.Get("/sdkApps/{appId}", h.getSDKApp)
		r.Put("/sdkApps/{appId}", h.requireOwner(h.updateSDKApp))
		r.Delete("/sdkApps/{appId}", h.requireOwner(h.deleteSDKApp))
		r.Post("/sdkApps/{appId}/generate", h.generateSDKApp)
		r.Get("/sdkApps/{appId}/releases", h.listSDKAppReleases)
		r.Post("/sdkApps/{appId}/releases", h.requireOwner(h.publishSDKAppRelease))
		r.Post("/packages/preflight", h.requireOwner(h.preflightPackage))
		r.Get("/migrations", h.listMigrations)
		r.Post("/migrations/preview", h.requireContributor(h.previewMigrations))
		r.Get("/migrations/backfills", h.listMigrationBackfills)
		r.Get("/gitops/config", h.requireOwner(h.getGitOpsConfig))
		r.Put("/gitops/config", h.requireOwner(h.putGitOpsConfig))
		r.Post("/migrations/backfills/{jobId}/resume", h.requireOwner(h.resumeMigrationBackfill))
		r.Get("/indexes", h.listIndexes)
		r.Post("/indexes/{index}/retry", h.requireOwner(h.retryIndex))
		r.Post("/indexes/vector-backfill", h.requireOwner(h.startVectorBackfill))
		r.Get("/indexes/vector-backfill", h.listVectorBackfills)
		r.Get("/indexes/vector-backfill/{jobId}", h.getVectorBackfill)
		r.Post("/indexes/vector-backfill/{jobId}/pause", h.requireOwner(h.pauseVectorBackfill))
		r.Post("/indexes/vector-backfill/{jobId}/resume", h.requireOwner(h.resumeVectorBackfill))
		r.Post("/indexes/vector-backfill/{jobId}/cancel", h.requireOwner(h.cancelVectorBackfill))
		r.Get("/ops/status", h.getOpsStatus)
		r.Get("/usage", h.requireContributor(h.getAssetUsage))
		r.Get("/health", h.getHealth)
		r.Post("/health/run", h.requireOwner(h.runHealthChecks))
		r.Post("/health/circuit-override", h.requireOwner(h.overrideHealthCircuit))
		r.Post("/health/alerts/{id}/ack", h.requireOwner(h.ackHealthAlert))
		r.Post("/health/alerts/{id}/resolve", h.requireOwner(h.resolveHealthAlert))
		r.Get("/quarantine", h.listQuarantineTriage)
		r.Post("/quarantine/replay-batch", h.requireContributor(h.replayQuarantineTriageBatch))
		r.Post("/quarantine/{id}/replay", h.requireContributor(h.replayQuarantineTriage))
		r.Post("/quarantine/{id}/discard", h.requireContributor(h.discardQuarantineTriage))
		r.Get("/pipelines", h.listPipelineDefs)
		r.Post("/pipelines", h.requireOwner(h.upsertPipelineDef))
		r.Get("/pipelines/runs", h.listPipelineRuns)
		r.Get("/pipelines/runs/{runId}", h.getPipelineDAGRun)
		r.Get("/pipelines/runs/{runId}/outputs", h.listPipelineDAGRunOutputs)
		r.Post("/pipelines/runs/{runId}/cancel", h.requireOwner(h.cancelPipelineDAGRun))
		r.Post("/pipelines/drift-check", h.requireOwner(h.runPipelineDriftCheck))
		r.Post("/drift/propose", h.requireContributor(h.proposeDriftPatch))
		r.Post("/storage/reclaim-columns", h.requireOwner(h.reclaimStorageColumns))
		r.Post("/storage/reconcile-schema", h.requireOwner(h.reconcileStorageSchema))
		r.Get("/pipelines/quarantine", h.requireOwner(h.listPipelineQuarantine))
		r.Post("/pipelines/quarantine/{rowId}/replay", h.requireOwner(h.replayPipelineQuarantine))
		r.Post("/pipelines/quarantine/{rowId}/discard", h.requireOwner(h.discardPipelineQuarantine))
		r.Get("/pipelines/orchestration/graph", h.getOrchestrationGraph)
		r.Get("/pipelines/orchestration/events", h.listOrchestrationEvents)
		r.Post("/pipelines/orchestration/dispatch", h.requireOwner(h.dispatchOrchestrationEvents))
		r.Post("/pipelines/backfill/plan", h.requireOwner(h.planPipelineBackfill))
		r.Post("/pipelines/backfill/run", h.requireOwner(h.runPipelineBackfill))
		r.Get("/pipelines/backfill", h.listPipelineBackfills)
		r.Get("/pipelines/backfill/{jobId}", h.getPipelineBackfill)
		r.Post("/pipelines/backfill/{jobId}/cancel", h.requireOwner(h.cancelPipelineBackfill))
		r.Post("/pipelines/backfill/{jobId}/resume", h.requireOwner(h.resumePipelineBackfill))
		r.Get("/pipelines/{id}", h.getPipelineDef)
		r.Delete("/pipelines/{id}", h.requireOwner(h.deletePipelineDef))
		r.Post("/pipelines/{id}/preview", h.requireOwner(h.previewPipelineDAG))
		r.Post("/pipelines/{id}/run", h.requireOwner(h.runPipelineDAG))
		r.Get("/pipelines/{id}/runs", h.listPipelineDAGRuns)
		r.Get("/ingest/receipts", h.requireOwner(h.listPushIngestReceipts))
		r.Get("/datasets", h.listDatasets)
		r.Post("/datasets", h.requireOwner(h.createDataset))
		r.Get("/datasets/{dataset}", h.getDataset)
		r.Delete("/datasets/{dataset}", h.requireOwner(h.deleteDataset))
		r.Get("/datasets/{dataset}/snapshots", h.listDatasetSnapshots)
		r.Get("/datasets/{dataset}/preview", h.previewDataset)
		r.Get("/datasets/{dataset}/branches", h.listDatasetBranches)
		r.Post("/datasets/{dataset}/branches", h.requireOwner(h.createDatasetBranch))
		r.Post("/datasets/{dataset}/branches/{branch}/merge", h.requireOwner(h.mergeDatasetBranch))
		r.Post("/datasets/{dataset}/rollback", h.requireOwner(h.rollbackDataset))
		r.Get("/materializations", h.listMaterializations)
		r.Post("/materializations", h.requireOwner(h.upsertMaterialization))
		r.Get("/materializations/runs", h.listMaterializationRuns)
		r.Get("/materializations/{jobId}", h.getMaterialization)
		r.Put("/materializations/{jobId}", h.requireOwner(h.upsertMaterialization))
		r.Delete("/materializations/{jobId}", h.requireOwner(h.deleteMaterialization))
		r.Post("/materializations/{jobId}/run", h.requireOwner(h.runMaterialization))
		r.Post("/objectTypes/{objectType}/ttl-archive/run", h.requireOwner(h.runObjectTypeTTLArchive))
		r.Get("/writeback/status", h.listWritebackStatus)
		r.Post("/writeback/run", h.requireOwner(h.runWritebackFlush))
		r.Post("/writeback/sinks/{sink}/backfill", h.requireOwner(h.backfillWritebackSink))
		r.Post("/writeback/sinks/{sink}/reconcile", h.requireOwner(h.reconcileWritebackSink))
		r.Post("/writeback/{sink}/reconcile", h.requireOwner(h.reconcileWritebackSink))
		r.Get("/writeback/drift-reports", h.requireOwner(h.listWritebackDriftReports))
		r.Get("/writeback/dlq", h.requireOwner(h.listWritebackDLQ))
		r.Post("/writeback/dlq/{id}/replay", h.requireOwner(h.replayWritebackDLQ))
		r.Post("/writeback/dlq/{id}/discard", h.requireOwner(h.discardWritebackDLQ))
		r.Get("/event-subscriptions", h.listEventSubscriptions)
		r.Get("/event-subscriptions/{name}/schema", h.getEventSubscriptionSchema)
		r.Post("/event-subscriptions/run", h.requireOwner(h.runEventSubscriptions))
		r.Get("/event-subscriptions/dlq", h.requireOwner(h.listEventSubscriptionDLQ))
		r.Post("/event-subscriptions/dlq/{id}/replay", h.requireOwner(h.replayEventSubscriptionDLQ))
		r.Post("/event-subscriptions/dlq/{id}/discard", h.requireOwner(h.discardEventSubscriptionDLQ))
		r.Get("/automations/runs", h.listAutomationRuns)
		r.Post("/automations/{name}/dry-run", h.requireOwner(h.dryRunAutomation))
		r.Post("/automations/{name}/backtest", h.requireOwner(h.backtestAutomation))
		r.Get("/automations/dlq", h.requireOwner(h.listAutomationDLQ))
		r.Post("/automations/dlq/{id}/replay", h.requireOwner(h.replayAutomationDLQ))
		r.Post("/automations/dlq/{id}/discard", h.requireOwner(h.discardAutomationDLQ))
		r.Get("/branch-protection", h.getBranchProtection)
		r.Put("/branch-protection", h.requireOwner(h.putBranchProtection))
		r.Post("/branches", h.requireContributor(h.createBranch))
		r.Get("/branches", h.listBranches)
		r.Get("/branches/{branch}", h.getBranch)
		r.Delete("/branches/{branch}", h.requireContributor(h.closeBranch))
		r.Post("/branches/{branch}/versions", h.requireContributor(h.publishBranch))
		r.Get("/branches/{branch}/diff", h.diffBranch)
		r.Get("/branches/{branch}/global-diff", h.globalDiffBranch)
		r.Get("/branches/{branch}/impact", h.branchImpact)
		r.Post("/connectors/{conn}/discover", h.requireContributor(h.discoverConnector))
		r.Get("/branches/{branch}/files", h.getBranchFiles)
		r.Post("/branches/{branch}/validate", h.validateBranch)
		r.Post("/branches/{branch}/copilot/propose", h.requireContributor(h.proposeBranchCopilot))
		r.Post("/branches/{branch}/hyperauto/bootstrap", h.requireContributor(h.bootstrapBranchHyperAuto))
		r.Get("/branches/{branch}/export", h.exportBranch)
		r.Post("/branches/{branch}/sync-main", h.requireContributor(h.syncBranchFromMain))
		r.Post("/branches/{branch}/resolve-conflicts", h.requireContributor(h.resolveBranchConflicts))
		r.Post("/branches/{branch}/merge", h.requireMerger(h.mergeBranch))
		r.Get("/proposals", h.listProposals)
		r.Post("/proposals", h.requireContributor(h.createProposal))
		r.Get("/proposals/{proposalId}", h.getProposal)
		r.Post("/proposals/{proposalId}/submit", h.requireContributor(h.submitProposal))
		r.Post("/proposals/{proposalId}/reviews", h.requireReviewer(h.reviewProposal))
		r.Post("/proposals/{proposalId}/reviews/{reviewId}/dismiss", h.requireReviewer(h.dismissProposalReview))
		r.Post("/proposals/{proposalId}/comments", h.requireContributor(h.addProposalComment))
		r.Post("/proposals/{proposalId}/comments/{commentId}/resolve", h.requireContributor(h.resolveProposalComment))
		r.Post("/proposals/{proposalId}/merge", h.requireMerger(h.mergeProposal))
		r.Post("/proposals/{proposalId}/promote-iceberg", h.requireMerger(h.promoteProposalIceberg))
		r.Post("/proposals/{proposalId}/close", h.requireContributor(h.closeProposal))
		r.Get("/studio/audit", h.listStudioAudit)
	})
	return r
}

func (h *Handler) listOntologies(w http.ResponseWriter, r *http.Request) {
	list, err := h.store.ListOntologies(r.Context())
	if err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	p := principalFrom(r)
	list = slices.DeleteFunc(list, func(o OntologySummary) bool { return !p.MayUseOntology(o.APIName) })
	if !strings.EqualFold(p.Kind, "SERVICE") {
		if g := h.compassGuard(); g != nil {
			if snap, serr := g.LoadSnapshot(r.Context(), compassguard.KindOntology); serr == nil {
				subj := h.compassSubject(r)
				list = slices.DeleteFunc(list, func(o OntologySummary) bool {
					return !snap.Evaluate(subj, compassguard.KindOntology, o.APIName, o.APIName, "").Allowed
				})
			}
		}
	}
	httpx.WriteJSON(w, http.StatusOK, map[string]any{"ontologies": list})
}

func (h *Handler) diffVersion(w http.ResponseWriter, r *http.Request) {
	targetVer, err := parseVersion(r)
	if err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	baseVer := targetVer - 1
	if baseVer < 0 {
		baseVer = 0
	}
	if s := r.URL.Query().Get("against"); s != "" {
		parsed, perr := strconv.ParseInt(s, 10, 64)
		if perr != nil || parsed < 0 {
			httpx.WriteError(w, r, apperr.BadRequest("INVALID_VERSION", "against must be a non-negative integer"))
			return
		}
		baseVer = parsed
	}
	res, err := h.svc.DiffVersions(r.Context(), chi.URLParam(r, "ont"), baseVer, targetVer)
	if err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	httpx.WriteJSON(w, http.StatusOK, res)
}

func (h *Handler) getOpsStatus(w http.ResponseWriter, r *http.Request) {
	res, err := h.store.GetOpsStatus(r.Context(), chi.URLParam(r, "ont"))
	if err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	if !h.isOwner(r) {
		res.withoutData()
	}
	httpx.WriteJSON(w, http.StatusOK, res)
}

func (h *Handler) createBranch(w http.ResponseWriter, r *http.Request) {
	var in struct {
		Name string `json:"name"`
	}
	if err := httpx.DecodeJSON(r, &in); err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	b, err := h.svc.CreateBranch(r.Context(), chi.URLParam(r, "ont"), in.Name, principalFrom(r).ID)
	if err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	httpx.WriteJSON(w, http.StatusCreated, b)
}

func (h *Handler) listBranches(w http.ResponseWriter, r *http.Request) {
	bs, err := h.store.ListBranches(r.Context(), chi.URLParam(r, "ont"))
	if err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	httpx.WriteJSON(w, http.StatusOK, map[string]any{"branches": bs})
}

func (h *Handler) getBranch(w http.ResponseWriter, r *http.Request) {
	b, err := h.svc.GetBranch(r.Context(), chi.URLParam(r, "ont"), branchParam(r))
	if err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	httpx.WriteJSON(w, http.StatusOK, b)
}

// closeBranch abandons a branch: it is marked CLOSED, its versions are kept.
func (h *Handler) closeBranch(w http.ResponseWriter, r *http.Request) {
	b, err := h.svc.CloseBranchBy(r.Context(), chi.URLParam(r, "ont"), branchParam(r), principalFrom(r).ID)
	if err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	httpx.WriteJSON(w, http.StatusOK, b)
}

func (h *Handler) publishBranch(w http.ResponseWriter, r *http.Request) {
	var in PublishInput
	if err := httpx.DecodeJSON(r, &in); err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	res, err := h.svc.PublishBranchWithExpectedHead(r.Context(), chi.URLParam(r, "ont"), branchParam(r), in.Files, principalFrom(r).ID, in.ExpectedHeadVersion)
	if err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	httpx.WriteJSON(w, http.StatusCreated, res)
}

func (h *Handler) diffBranch(w http.ResponseWriter, r *http.Request) {
	cs, err := h.svc.DiffBranch(r.Context(), chi.URLParam(r, "ont"), branchParam(r))
	if err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	httpx.WriteJSON(w, http.StatusOK, cs)
}

func (h *Handler) mergeBranch(w http.ResponseWriter, r *http.Request) {
	prot := h.loadProtection(r)
	if prot.Mode == ProtectionProtected && !prot.CanBypassMain(principalFrom(r)) {
		httpx.WriteError(w, r, apperr.Conflict("PROPOSAL_REQUIRED",
			"main branch is protected; open and merge an approved change proposal instead"))
		return
	}
	res, err := h.svc.MergeBranch(r.Context(), chi.URLParam(r, "ont"), branchParam(r), principalFrom(r).ID)
	if err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	status := http.StatusOK
	if len(res.Conflicts) > 0 {
		status = http.StatusConflict
	}
	httpx.WriteJSON(w, status, res)
}

func (h *Handler) publish(w http.ResponseWriter, r *http.Request) {
	var in PublishInput
	if err := httpx.DecodeJSON(r, &in); err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	in.Ontology = chi.URLParam(r, "ont")
	in.Actor = principalFrom(r).ID
	prot := h.loadProtection(r)
	if prot.Mode == ProtectionProtected && !in.DryRun && !prot.CanBypassMain(principalFrom(r)) && h.store != nil {
		if active, err := h.store.GetActiveCompiled(r.Context(), in.Ontology); err == nil && active != nil {
			httpx.WriteError(w, r, apperr.Conflict("MAIN_BRANCH_PROTECTED",
				"direct publish to protected main branch is forbidden; create a branch and merge via an approved change proposal"))
			return
		}
	}
	if len(in.ConfirmDropAllEdits) > 0 && len(h.dropEditsGroups) > 0 && !auth.HasAnyGroup(principalFrom(r), h.dropEditsGroups) {
		httpx.WriteError(w, r, apperr.New(http.StatusForbidden, "PERMISSION_DENIED",
			"confirming dropAllEdits requires membership in one of %v", h.dropEditsGroups))
		return
	}
	res, err := h.svc.Publish(r.Context(), in)
	if err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	status := http.StatusCreated
	if res.Reused {
		status = http.StatusOK
	}
	httpx.WriteJSON(w, status, res)
}

// listMigrations returns the audit records of executed migrations (?afterVersion=N for those of
// later versions only).
func (h *Handler) listMigrations(w http.ResponseWriter, r *http.Request) {
	var after int64
	if s := r.URL.Query().Get("afterVersion"); s != "" {
		v, err := strconv.ParseInt(s, 10, 64)
		if err != nil || v < 0 {
			httpx.WriteError(w, r, apperr.BadRequest("INVALID_QUERY", "afterVersion must be a non-negative integer"))
			return
		}
		after = v
	}
	migs, err := h.store.ListMigrations(r.Context(), chi.URLParam(r, "ont"), after)
	if err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	httpx.WriteJSON(w, http.StatusOK, map[string]any{"migrations": migs})
}

func (h *Handler) listVersions(w http.ResponseWriter, r *http.Request) {
	vers, err := h.store.ListVersions(r.Context(), chi.URLParam(r, "ont"), 100)
	if err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	httpx.WriteJSON(w, http.StatusOK, map[string]any{"versions": vers})
}

func (h *Handler) getVersion(w http.ResponseWriter, r *http.Request) {
	v, err := parseVersion(r)
	if err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	ont := chi.URLParam(r, "ont")
	c, err := h.store.GetCompiled(r.Context(), ont, v)
	if err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	if c == nil {
		httpx.WriteError(w, r, apperr.NotFound("version %d not found", v))
		return
	}
	setVersionHeader(w, c.Version)
	httpx.WriteJSON(w, http.StatusOK, c)
}

func (h *Handler) activate(w http.ResponseWriter, r *http.Request) {
	v, err := parseVersion(r)
	if err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	if err := h.svc.ActivateVersion(r.Context(), chi.URLParam(r, "ont"), v); err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	httpx.WriteJSON(w, http.StatusOK, map[string]any{"ontology": chi.URLParam(r, "ont"), "activeVersion": v})
}

func (h *Handler) loadForRead(r *http.Request) (*spec.CompiledOntology, error) {
	ont := chi.URLParam(r, "ont")
	p := principalFrom(r)
	if !strings.EqualFold(p.Kind, "SERVICE") {
		if g := h.compassGuard(); g != nil {
			dec, cerr := g.Evaluate(r.Context(), h.compassSubject(r), compassguard.KindOntology, ont, ont, "")
			if cerr != nil {
				return nil, cerr
			}
			if !dec.Allowed {
				return nil, dec.Err()
			}
		}
	}
	if branch := requestBranch(r); branch != MainBranch {
		return h.loadCompiledForBranch(r.Context(), ont, branch)
	}
	if vs := r.URL.Query().Get("version"); vs != "" {
		v, err := strconv.ParseInt(vs, 10, 64)
		if err != nil {
			return nil, apperr.BadRequest("INVALID_VERSION", "version must be an integer")
		}
		c, err := h.store.GetCompiled(r.Context(), ont, v)
		if err != nil {
			return nil, err
		}
		if c == nil {
			return nil, apperr.NotFound("version %d not found", v)
		}
		return c, nil
	}
	c, err := h.store.GetActiveCompiled(r.Context(), ont)
	if errors.Is(err, ErrNoActive) {
		return nil, apperr.NotFound("ontology %q has no active version", ont)
	}
	return c, err
}

func (h *Handler) getCompiled(w http.ResponseWriter, r *http.Request) {
	branch := requestBranch(r)
	c, err := h.loadForRead(r)
	if err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	p := principalFrom(r)
	accessTag := "full"
	bypassFilter := strings.EqualFold(p.Kind, "SERVICE") ||
		(strings.EqualFold(r.URL.Query().Get("includeRestrictedApps"), "true") && h.isOwner(r))
	if !bypassFilter && (len(c.WorkshopApps) > 0 || len(c.ObjectViews) > 0) {
		var snap *compassguard.Snapshot
		if g := h.compassGuard(); g != nil && len(c.WorkshopApps) > 0 {
			snap, _ = g.LoadSnapshot(r.Context(), compassguard.KindWorkshopApp)
		}
		c, accessTag = FilterCompiledWorkshopAppsWithCompass(p, c, snap, h.compassSubject(r))
		w.Header().Add("Vary", "Authorization")
	}
	setVersionHeader(w, c.Version)
	w.Header().Set(tenant.BranchHeader, branch)
	etag := `"` + branch + ":" + c.Checksum + ":" + accessTag + `"`
	if branch == MainBranch && accessTag == "full" {
		etag = `"` + c.Checksum + `"`
	}
	w.Header().Set("ETag", etag)
	if match := r.Header.Get("If-None-Match"); match == etag {
		w.WriteHeader(http.StatusNotModified)
		return
	}
	httpx.WriteJSON(w, http.StatusOK, c)
}

func (h *Handler) listObjectTypes(w http.ResponseWriter, r *http.Request) {
	c, err := h.loadForRead(r)
	if err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	setVersionHeader(w, c.Version)
	httpx.WriteJSON(w, http.StatusOK, map[string]any{"objectTypes": c.ObjectTypes})
}

func (h *Handler) getObjectType(w http.ResponseWriter, r *http.Request) {
	c, err := h.loadForRead(r)
	if err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	ot, ok := c.ObjectTypes[chi.URLParam(r, "apiName")]
	if !ok {
		httpx.WriteError(w, r, apperr.NotFound("object type %q not found", chi.URLParam(r, "apiName")))
		return
	}
	setVersionHeader(w, c.Version)
	httpx.WriteJSON(w, http.StatusOK, ot)
}

func (h *Handler) listActionTypes(w http.ResponseWriter, r *http.Request) {
	c, err := h.loadForRead(r)
	if err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	setVersionHeader(w, c.Version)
	httpx.WriteJSON(w, http.StatusOK, map[string]any{"actionTypes": c.ActionTypes})
}

func (h *Handler) getActionType(w http.ResponseWriter, r *http.Request) {
	c, err := h.loadForRead(r)
	if err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	at, ok := c.ActionTypes[chi.URLParam(r, "apiName")]
	if !ok {
		httpx.WriteError(w, r, apperr.NotFound("action type %q not found", chi.URLParam(r, "apiName")))
		return
	}
	setVersionHeader(w, c.Version)
	httpx.WriteJSON(w, http.StatusOK, map[string]any{"actionType": at, "parametersSchema": paramsSchema(at)})
}

func parseVersion(r *http.Request) (int64, error) {
	v, err := strconv.ParseInt(chi.URLParam(r, "v"), 10, 64)
	if err != nil {
		return 0, apperr.BadRequest("INVALID_VERSION", "version must be an integer")
	}
	return v, nil
}

func setVersionHeader(w http.ResponseWriter, v int64) {
	w.Header().Set("X-Ontology-Version", strconv.FormatInt(v, 10))
}

// paramsSchema renders an action type's parameters as a JSON-Schema-ish object (Spec §5.5).
func paramsSchema(at *spec.ActionType) map[string]any {
	props := map[string]any{}
	var required []string
	for _, name := range at.ParamOrder {
		p := at.Parameters[name]
		entry := map[string]any{}
		switch p.Type.Kind {
		case spec.KindObjectRef:
			entry["type"] = "string"
			entry["x-object-type"] = p.Type.ObjectType
		case spec.KindObjectRefList:
			entry["type"] = "array"
			entry["x-object-type"] = p.Type.ObjectType
		default:
			entry["type"] = jsonType(p.Type.Base)
		}
		props[name] = entry
		if p.Required {
			required = append(required, name)
		}
	}
	return map[string]any{"type": "object", "properties": props, "required": required}
}

func jsonType(b spec.BaseType) string {
	switch b {
	case spec.TInteger, spec.TLong:
		return "integer"
	case spec.TDouble, spec.TDecimal:
		return "number"
	case spec.TBoolean:
		return "boolean"
	}
	return "string"
}
