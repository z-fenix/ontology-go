import type {
  ActionRunRecord,
  AssetUsageResponse,
  AgentWorkflowDef,
  CitationVerification,
  AgentWorkflowRun,
  AggregateResult,
  AppliedMigration,
  MigrationBackfillJob,
  ApplyBatchResponse,
  ApplyResult,
  ApprovalDelegation,
  ApprovalRequest,
  CreateApprovalDelegationRequest,
  AuditArchiveDownloadInfo,
  AuditArchiveReceipt,
  AuditArchiveRunSummary,
  AuditIntegrityReport,
  AuditRetentionPolicy,
  AuditSIEMSink,
  AuditSIEMTestResult,
  CryptoProfileBaseline,
  UpsertAuditSIEMSinkRequest,
  EvaluatedLiveReport,
  GenerateReportDossiersRequest,
  GraphNodeRef,
  GraphPropagateResult,
  GraphTimelineResult,
  LiveReport,
  LiveReportDossierJob,
  LiveReportParameter,
  LiveReportSection,
  LiveReportSnapshot,
  LiveReportSubscription,
  CreateLiveReportSubscriptionInput,
  ReportDossierExportResult,
  ReportPDFExportResult,
  ReportSubscriptionRunResult,
  SCIMCreateTokenResponse,
  SCIMTokensResponse,
  ShortestPathRequest,
  ShortestPathResult,
  VertexGraphView,
  AutonomousRun,
  BranchRecord,
  BulkImportCommitResponse,
  BulkImportPreviewResponse,
  CatalogSearchResponse,
  CheckpointEvent,
  CheckpointPolicy,
  CodeAllocateResult,
  CodeRule,
  CodeRuleView,
  CompassProject,
  CompassProjectResource,
  CompassTrashListResponse,
  CompiledOntology,
  ContextResult,
  CreateSavedObjectSetRequest,
  FederationDependenciesResponse,
  DomainMemory,
  EpisodicMemory,
  ErasedTombstone,
  ErasureReceipt,
  HealthAlert,
  HealthCircuitOverride,
  ImpactReport,
  JITElevation,
  LineageResponse,
  MediaExtractionEvalCase,
  MediaExtractionEvalRun,
  MediaExtractionEvalSuite,
  MediaExtractionPipeline,
  MediaExtractionPipelineInput,
  EvalMatrixModelSpec,
  EvalMatrixPromptSpec,
  EvalMatrixRun,
  PendingClarification,
  SubgraphBlueprint,
  SubgraphExtractionPayload,
  MediaPipelineRunResult,
  MediaReferenceMetaResponse,
  ScheduledAction,
  ObjectComment,
  ObjectCommentMutationResult,
  ObjectRef,
  ObjectView,
  ProcessAnalyzeRequest,
  ProcessAnalyzeResponse,
  OntologyHealthReport,
  OntologySummary,
  OpsStatus,
  Page,
  DatasetBranch,
  DatasetDetailResponse,
  DatasetPreviewResult,
  DatasetRecord,
  DatasetSchemaField,
  DatasetSnapshot,
  MaterializationJob,
  MaterializationRun,
  NL2QueryRequest,
  NL2QueryResult,
  PushIngestReceipt,
  OrchestrationGraph,
  OrchestrationEventRecord,
  OrganizationLifecycleReceipt,
  OrganizationQuota,
  OrganizationUsage,
  BackfillPlan,
  BackfillJobRecord,
  PortalMeResponse,
  PortalWorkspace,
  PropagationRule,
  PropagationSeedOverride,
  ProviderDiscoveryMatch,
  ProviderFailoverHealth,
  SAMLMetadataImportResult,
  PipelineDefinition,
  PipelinePreviewResult,
  PipelineQuarantineRow,
  PipelineRunOutputRecord,
  PipelineRunRecord,
  PromptABCompareResult,
  PromptVersion,
  PurgeResult,
  ReadAuditEvent,
  RebaseResolution,
  RebaseScenarioResult,
  SavedObjectSet,
  SavedObjectSetShare,
  ScenarioDetail,
  ScenarioMeta,
  ScenarioShare,
  ScenarioShareRole,
  ScenarioVisibility,
  SequenceWatermark,
  SpecChange,
  UndoActionRequest,
  UndoActionResult,
  UpdateSavedObjectSetRequest,
  CreateWorkshopSavedViewRequest,
  UpdateWorkshopSavedViewRequest,
  WorkshopSavedView,
  WorkshopSavedViewShare,
  VersionDiffResult,
  VersionRecord,
  WatchDeltaEvent,
} from "./types";
import { getCurrentLocale } from "./i18n";
import { authorizedFetch, renewedToken } from "./oidc";

const OMS_URL = import.meta.env.VITE_OMS_URL || "/oms";
const ACTION_URL = import.meta.env.VITE_ACTION_URL || "/action";
const QUERY_URL = import.meta.env.VITE_QUERY_URL || "/query";
const GRAPHQL_URL = import.meta.env.VITE_GRAPHQL_URL || "/graphql";
const MCP_URL = import.meta.env.VITE_MCP_URL || "/mcp";
const WORKBENCH_URL = import.meta.env.VITE_WORKBENCH_URL || "/workbench";
const AGENT_URL = import.meta.env.VITE_AGENT_URL || "/agent";
const IAM_URL = import.meta.env.VITE_IAM_URL || "/iam";

export interface SessionConfig {
  actor: string;
  groups: string;
  token: string;
  ontology: string;
  scenarioId: string;
  branch?: string;
  purpose?: string;
}

export class ApiError extends Error {
  readonly status: number;
  readonly errorCode: string;
  readonly details?: Record<string, unknown>;

  constructor(status: number, errorCode: string, message: string, details?: Record<string, unknown>) {
    super(`${errorCode}: ${message}`);
    this.status = status;
    this.errorCode = errorCode;
    this.details = details;
  }
}

/** The server refused the request for lack of rights, as opposed to a failed or unreachable service. */
export function isForbidden(err: unknown): boolean {
  return err instanceof ApiError && err.status === 403;
}

/** Rows of a list that only ontology owners may read. */
export interface OwnerRows<T> {
  rows: T[];
  forbidden: boolean;
}

/** Keeps a refused owner-only list apart from an empty one, so that the rest of the page still loads. */
export function ownerRows<T>(request: Promise<T[]>): Promise<OwnerRows<T>> {
  return request.then(
    (rows) => ({ rows, forbidden: false }),
    (err) => ({ rows: [], forbidden: isForbidden(err) }),
  );
}

function buildHeaders(cfg: SessionConfig, includeScenario: boolean, extra?: Record<string, string>): Record<string, string> {
  const h: Record<string, string> = {
    Accept: "application/json",
    "Accept-Language": getCurrentLocale(),
    "X-Onto-Client": "web-console",
  };
  if (cfg.token.trim()) {
    h["Authorization"] = `Bearer ${cfg.token.trim()}`;
  } else {
    if (cfg.actor.trim()) h["X-Actor"] = cfg.actor.trim();
    if (cfg.groups.trim()) h["X-Actor-Groups"] = cfg.groups.trim();
  }
  if (includeScenario && cfg.scenarioId.trim()) {
    h["X-Onto-Scenario"] = cfg.scenarioId.trim();
  }
  const activeBranch = cfg.branch?.trim();
  if (activeBranch && activeBranch !== "main") {
    h["X-Onto-Branch"] = activeBranch;
  }
  const activePurpose = cfg.purpose?.trim();
  if (activePurpose) {
    h["X-Onto-Purpose"] = activePurpose;
  }
  if (extra) Object.assign(h, extra);
  return h;
}

async function requestJson<T>(
  base: string,
  path: string,
  cfg: SessionConfig,
  opts: { method?: string; body?: unknown; includeScenario?: boolean; headers?: Record<string, string>; signal?: AbortSignal } = {},
): Promise<T> {
  const headers = buildHeaders(cfg, opts.includeScenario ?? false, opts.headers);
  if (opts.body !== undefined) {
    headers["Content-Type"] = "application/json";
  }
  const resp = await authorizedFetch(`${base}${path}`, {
    method: opts.method ?? "GET",
    headers,
    body: opts.body === undefined ? undefined : JSON.stringify(opts.body),
    signal: opts.signal,
  });
  const text = await resp.text();
  let parsed: Record<string, unknown> | undefined;
  if (text) {
    try {
      parsed = JSON.parse(text) as Record<string, unknown>;
    } catch {
      parsed = undefined;
    }
  }
  if (!resp.ok) {
    const code = typeof parsed?.errorCode === "string" ? parsed.errorCode : `HTTP_${resp.status}`;
    const msg = typeof parsed?.message === "string" ? parsed.message : text || resp.statusText;
    const details = (parsed?.details as Record<string, unknown> | undefined) ?? undefined;
    throw new ApiError(resp.status, code, msg, details);
  }
  return (parsed ?? ({} as unknown)) as T;
}

const enc = encodeURIComponent;

// ---------- OMS Metadata & Ops ----------

export async function listOntologies(cfg: SessionConfig): Promise<OntologySummary[]> {
  const res = await requestJson<{ ontologies?: OntologySummary[] }>(OMS_URL, `/api/v1/ontologies`, cfg);
  return res.ontologies ?? [];
}

export function getCompiledOntology(cfg: SessionConfig, version?: number): Promise<CompiledOntology> {
  const params = new URLSearchParams();
  if (version) params.set("version", String(version));
  const activeBranch = cfg.branch?.trim();
  if (!version && activeBranch && activeBranch !== "main") {
    params.set("branch", activeBranch);
  }
  const qs = params.toString();
  const q = qs ? `?${qs}` : "";
  return requestJson<CompiledOntology>(OMS_URL, `/api/v1/ontologies/${enc(cfg.ontology)}/compiled${q}`, cfg);
}

export async function listVersions(cfg: SessionConfig): Promise<VersionRecord[]> {
  const res = await requestJson<{ versions?: VersionRecord[] }>(OMS_URL, `/api/v1/ontologies/${enc(cfg.ontology)}/versions`, cfg);
  return res.versions ?? [];
}

export function getFederationDependencies(
  cfg: SessionConfig,
  ontology?: string,
): Promise<FederationDependenciesResponse> {
  const target = ontology || cfg.ontology;
  return requestJson<FederationDependenciesResponse>(
    OMS_URL,
    `/api/v1/ontologies/${enc(target)}/federation`,
    cfg,
  );
}

export function deleteOntology(
  cfg: SessionConfig,
  ontology?: string,
): Promise<{ ontology: string; deleted: boolean }> {
  const target = ontology || cfg.ontology;
  return requestJson<{ ontology: string; deleted: boolean }>(
    OMS_URL,
    `/api/v1/ontologies/${enc(target)}`,
    cfg,
    { method: "DELETE" },
  );
}

export function diffVersions(cfg: SessionConfig, targetVer: number, baseVer: number): Promise<VersionDiffResult> {
  return requestJson<VersionDiffResult>(
    OMS_URL,
    `/api/v1/ontologies/${enc(cfg.ontology)}/versions/${targetVer}/diff?against=${baseVer}`,
    cfg,
  );
}

export async function listBranches(cfg: SessionConfig): Promise<BranchRecord[]> {
  const res = await requestJson<{ branches?: BranchRecord[] }>(OMS_URL, `/api/v1/ontologies/${enc(cfg.ontology)}/branches`, cfg);
  return res.branches ?? [];
}

export async function diffBranch(cfg: SessionConfig, branch: string): Promise<SpecChange[]> {
  const res = await requestJson<{ changes?: SpecChange[] | null }>(
    OMS_URL,
    `/api/v1/ontologies/${enc(cfg.ontology)}/branches/${enc(branch)}/diff`,
    cfg,
  );
  return res.changes ?? [];
}

export async function listMigrations(cfg: SessionConfig): Promise<AppliedMigration[]> {
  const res = await requestJson<{ migrations?: AppliedMigration[] }>(OMS_URL, `/api/v1/ontologies/${enc(cfg.ontology)}/migrations`, cfg);
  return res.migrations ?? [];
}

export async function listMigrationBackfills(cfg: SessionConfig): Promise<MigrationBackfillJob[]> {
  const res = await requestJson<{ jobs?: MigrationBackfillJob[] }>(
    OMS_URL,
    `/api/v1/ontologies/${enc(cfg.ontology)}/migrations/backfills`,
    cfg,
  );
  return res.jobs ?? [];
}

export async function resumeMigrationBackfill(cfg: SessionConfig, jobId: string): Promise<MigrationBackfillJob> {
  const res = await requestJson<{ job: MigrationBackfillJob }>(
    OMS_URL,
    `/api/v1/ontologies/${enc(cfg.ontology)}/migrations/backfills/${enc(jobId)}/resume`,
    cfg,
    { method: "POST" },
  );
  return res.job;
}

export interface FunctionRuntimeRecord {
  ontology: string;
  runtimeName: string;
  baseUrl: string;
  timeoutMs: number;
  maxConcurrency: number;
  status: string;
  healthStatus?: string;
  discoveredFunctions?: Array<{ ref: string; kind: string; description?: string }>;
  manifest?: Array<{ ref: string; kind: string; description?: string }>;
  updatedAt?: string;
}

export async function listFunctionRuntimes(cfg: SessionConfig, all = false): Promise<FunctionRuntimeRecord[]> {
  const path = all ? `/api/v1/runtimes` : `/api/v1/ontologies/${enc(cfg.ontology)}/runtimes`;
  const res = await requestJson<{ runtimes?: FunctionRuntimeRecord[] }>(OMS_URL, path, cfg);
  return res.runtimes ?? [];
}

export function getOpsStatus(cfg: SessionConfig): Promise<OpsStatus> {
  return requestJson<OpsStatus>(OMS_URL, `/api/v1/ontologies/${enc(cfg.ontology)}/ops/status`, cfg);
}

export async function listCodeRules(
  cfg: SessionConfig,
): Promise<{ codeRules: CodeRuleView[]; watermarks: SequenceWatermark[] }> {
  const res = await requestJson<{ codeRules?: CodeRuleView[]; watermarks?: SequenceWatermark[] }>(
    OMS_URL,
    `/api/v1/ontologies/${enc(cfg.ontology)}/code-rules`,
    cfg,
  );
  return { codeRules: res.codeRules ?? [], watermarks: res.watermarks ?? [] };
}

export function previewCodeRule(
  cfg: SessionConfig,
  ruleName: string,
  vars: Record<string, unknown> = {},
): Promise<CodeAllocateResult> {
  return requestJson<CodeAllocateResult>(
    OMS_URL,
    `/api/v1/ontologies/${enc(cfg.ontology)}/code-rules/${enc(ruleName)}/preview`,
    cfg,
    { method: "POST", body: { vars } },
  );
}

export function allocateCodeRule(
  cfg: SessionConfig,
  ruleName: string,
  vars: Record<string, unknown> = {},
): Promise<CodeAllocateResult> {
  return requestJson<CodeAllocateResult>(
    OMS_URL,
    `/api/v1/ontologies/${enc(cfg.ontology)}/code-rules/${enc(ruleName)}/allocate`,
    cfg,
    { method: "POST", body: { vars } },
  );
}

export function upsertCodeRule(cfg: SessionConfig, ruleName: string, rule: Partial<CodeRule>): Promise<CodeRule> {
  return requestJson<CodeRule>(
    OMS_URL,
    `/api/v1/ontologies/${enc(cfg.ontology)}/code-rules/${enc(ruleName)}`,
    cfg,
    { method: "PUT", body: rule },
  );
}

// ---------- Query Service ----------

export function searchObjects(
  cfg: SessionConfig,
  objectType: string,
  body: Record<string, unknown>,
  useScenario = true,
): Promise<Page<ObjectView>> {
  const hasAsOf = typeof body.asOf === "string" && body.asOf.trim().length > 0;
  return requestJson<Page<ObjectView>>(
    QUERY_URL,
    `/api/v1/ontologies/${enc(cfg.ontology)}/objects/${enc(objectType)}/search`,
    cfg,
    { method: "POST", body, includeScenario: hasAsOf ? false : useScenario },
  );
}

export function searchByMode(
  cfg: SessionConfig,
  objectType: string,
  mode: "text" | "semantic" | "hybrid",
  body: Record<string, unknown>,
): Promise<Page<ObjectView>> {
  return requestJson<Page<ObjectView>>(
    QUERY_URL,
    `/api/v1/ontologies/${enc(cfg.ontology)}/objects/${enc(objectType)}/search/${mode}`,
    cfg,
    { method: "POST", body, includeScenario: true },
  );
}

export function aggregateObjects(
  cfg: SessionConfig,
  objectType: string,
  body: Record<string, unknown>,
  opts: { signal?: AbortSignal } = {},
): Promise<AggregateResult> {
  const hasAsOf = typeof body.asOf === "string" && body.asOf.trim().length > 0;
  return requestJson<AggregateResult>(
    QUERY_URL,
    `/api/v1/ontologies/${enc(cfg.ontology)}/objects/${enc(objectType)}/aggregate`,
    cfg,
    { method: "POST", body, includeScenario: !hasAsOf, signal: opts.signal },
  );
}

export function searchInterface(
  cfg: SessionConfig,
  iface: string,
  body: Record<string, unknown>,
  opts?: { targetBranch?: string },
): Promise<Page<ObjectView>> {
  const headers: Record<string, string> = {};
  if (opts?.targetBranch?.trim()) {
    headers["X-Onto-Target-Branch"] = opts.targetBranch.trim();
  }
  return requestJson<Page<ObjectView>>(
    QUERY_URL,
    `/api/v1/ontologies/${enc(cfg.ontology)}/interfaces/${enc(iface)}/search`,
    cfg,
    { method: "POST", body, includeScenario: true, headers: Object.keys(headers).length ? headers : undefined },
  );
}

export function aggregateInterface(
  cfg: SessionConfig,
  iface: string,
  body: Record<string, unknown>,
  opts?: { targetBranch?: string },
): Promise<AggregateResult> {
  const headers: Record<string, string> = {};
  if (opts?.targetBranch?.trim()) {
    headers["X-Onto-Target-Branch"] = opts.targetBranch.trim();
  }
  return requestJson<AggregateResult>(
    QUERY_URL,
    `/api/v1/ontologies/${enc(cfg.ontology)}/interfaces/${enc(iface)}/aggregate`,
    cfg,
    { method: "POST", body, includeScenario: true, headers: Object.keys(headers).length ? headers : undefined },
  );
}

export function searchObjectSet(
  cfg: SessionConfig,
  body: Record<string, unknown>,
): Promise<Page<ObjectView>> {
  return requestJson<Page<ObjectView>>(
    QUERY_URL,
    `/api/v1/ontologies/${enc(cfg.ontology)}/objectSets/search`,
    cfg,
    { method: "POST", body, includeScenario: true },
  );
}

export function aggregateObjectSet(
  cfg: SessionConfig,
  body: Record<string, unknown>,
): Promise<AggregateResult> {
  return requestJson<AggregateResult>(
    QUERY_URL,
    `/api/v1/ontologies/${enc(cfg.ontology)}/objectSets/aggregate`,
    cfg,
    { method: "POST", body, includeScenario: true },
  );
}

export function getObject(
  cfg: SessionConfig,
  objectType: string,
  pk: string,
  useScenario = true,
  opts: { asOf?: string; followMerge?: boolean } = {},
): Promise<ObjectView> {
  const params = new URLSearchParams();
  if (opts.asOf?.trim()) params.set("asOf", opts.asOf.trim());
  if (opts.followMerge) params.set("followMerge", "true");
  const qs = params.toString();
  return requestJson<ObjectView>(
    QUERY_URL,
    `/api/v1/ontologies/${enc(cfg.ontology)}/objects/${enc(objectType)}/${enc(pk)}${qs ? `?${qs}` : ""}`,
    cfg,
    { includeScenario: opts.asOf?.trim() ? false : useScenario },
  );
}

export function getLinkedObjects(
  cfg: SessionConfig,
  objectType: string,
  pk: string,
  link: string,
  pageSize = 25,
  asOf?: string,
): Promise<Page<ObjectView>> {
  const params = new URLSearchParams({ pageSize: String(pageSize) });
  if (asOf?.trim()) params.set("asOf", asOf.trim());
  return requestJson<Page<ObjectView>>(
    QUERY_URL,
    `/api/v1/ontologies/${enc(cfg.ontology)}/objects/${enc(objectType)}/${enc(pk)}/links/${enc(link)}?${params.toString()}`,
    cfg,
    { includeScenario: !asOf?.trim() },
  );
}

export function findDuplicateObjects(
  cfg: SessionConfig,
  objectType: string,
  body: { minScore?: number; maxObjects?: number; limit?: number; where?: Record<string, unknown> } = {},
): Promise<import("./types").DuplicateSearchResult> {
  return requestJson<import("./types").DuplicateSearchResult>(
    QUERY_URL,
    `/api/v1/ontologies/${enc(cfg.ontology)}/objects/${enc(objectType)}/duplicates`,
    cfg,
    { method: "POST", body },
  );
}

export function scanDuplicateCandidates(
  cfg: SessionConfig,
  objectType: string,
  body: { maxObjects?: number; minScore?: number } = {},
): Promise<import("./types").DuplicateScanResult> {
  return requestJson<import("./types").DuplicateScanResult>(
    QUERY_URL,
    `/api/v1/ontologies/${enc(cfg.ontology)}/objects/${enc(objectType)}/duplicates/scan`,
    cfg,
    { method: "POST", body },
  );
}

export function listDuplicateCandidates(
  cfg: SessionConfig,
  objectType: string,
  opts: { status?: string; minScore?: number; limit?: number; offset?: number } = {},
): Promise<import("./types").DuplicateCandidateListResult> {
  const params = new URLSearchParams();
  if (opts.status) params.set("status", opts.status);
  if (opts.minScore !== undefined) params.set("minScore", String(opts.minScore));
  if (opts.limit !== undefined) params.set("limit", String(opts.limit));
  if (opts.offset !== undefined) params.set("offset", String(opts.offset));
  const qs = params.toString();
  return requestJson<import("./types").DuplicateCandidateListResult>(
    QUERY_URL,
    `/api/v1/ontologies/${enc(cfg.ontology)}/objects/${enc(objectType)}/duplicates/candidates${qs ? `?${qs}` : ""}`,
    cfg,
  );
}

export function dismissDuplicateCandidate(
  cfg: SessionConfig,
  objectType: string,
  body: { leftPk: string; rightPk: string; reason?: string },
): Promise<import("./types").DismissDuplicateCandidateResult> {
  return requestJson<import("./types").DismissDuplicateCandidateResult>(
    QUERY_URL,
    `/api/v1/ontologies/${enc(cfg.ontology)}/objects/${enc(objectType)}/duplicates/candidates/dismiss`,
    cfg,
    { method: "POST", body },
  );
}

export function previewEntityMerge(
  cfg: SessionConfig,
  objectType: string,
  body: {
    targetPk: string;
    sourcePks: string[];
    fieldResolutions?: Record<string, unknown>;
    fieldWinners?: Record<string, string>;
  },
): Promise<import("./types").DuplicateMergePreviewResult> {
  return requestJson<import("./types").DuplicateMergePreviewResult>(
    QUERY_URL,
    `/api/v1/ontologies/${enc(cfg.ontology)}/objects/${enc(objectType)}/duplicates/preview-merge`,
    cfg,
    { method: "POST", body },
  );
}

export function proposeEntityMerges(
  cfg: SessionConfig,
  objectType: string,
  body: {
    minScore?: number;
    maxPairs?: number;
    scenarioName?: string;
    reason?: string;
  } = {},
): Promise<import("./types").ProposeEntityMergesResult> {
  return requestJson<import("./types").ProposeEntityMergesResult>(
    QUERY_URL,
    `/api/v1/ontologies/${enc(cfg.ontology)}/objects/${enc(objectType)}/duplicates/propose-merges`,
    cfg,
    { method: "POST", body },
  );
}

export async function listEntityMerges(
  cfg: SessionConfig,
  opts: { objectType?: string; status?: string; limit?: number } = {},
): Promise<import("./types").MergeLedgerRecord[]> {
  const params = new URLSearchParams();
  if (opts.objectType) params.set("objectType", opts.objectType);
  if (opts.status) params.set("status", opts.status);
  if (opts.limit) params.set("limit", String(opts.limit));
  const qs = params.toString();
  const res = await requestJson<{ merges?: import("./types").MergeLedgerRecord[] }>(
    ACTION_URL,
    `/api/v1/ontologies/${enc(cfg.ontology)}/merges${qs ? `?${qs}` : ""}`,
    cfg,
  );
  return res.merges ?? [];
}

export function mergeObjects(
  cfg: SessionConfig,
  objectType: string,
  body: {
    targetPk: string;
    sourcePks: string[];
    fieldResolutions?: Record<string, unknown>;
    fieldWinners?: Record<string, string>;
    reason: string;
  },
): Promise<import("./types").MergeLedgerRecord> {
  return requestJson<import("./types").MergeLedgerRecord>(
    ACTION_URL,
    `/api/v1/ontologies/${enc(cfg.ontology)}/objects/${enc(objectType)}/merge`,
    cfg,
    { method: "POST", body },
  );
}

export function unmergeObjects(
  cfg: SessionConfig,
  mergeId: string,
  body: { reason?: string; force?: boolean } = {},
): Promise<import("./types").MergeLedgerRecord> {
  return requestJson<import("./types").MergeLedgerRecord>(
    ACTION_URL,
    `/api/v1/ontologies/${enc(cfg.ontology)}/merges/${enc(mergeId)}/unmerge`,
    cfg,
    { method: "POST", body },
  );
}

export function assembleObjectsContext(
  cfg: SessionConfig,
  body: { seeds: ObjectRef[]; maxHops: number; maxTokens: number; includeLogs: boolean; includeAttachments: boolean },
): Promise<ContextResult> {
  return requestJson<ContextResult>(
    QUERY_URL,
    `/api/v1/ontologies/${enc(cfg.ontology)}/objects/context`,
    cfg,
    { method: "POST", body, includeScenario: true },
  );
}

export function downloadAttachmentUrl(
  cfg: SessionConfig,
  attachmentId: string,
): Promise<{ attachmentId: string; filename: string; downloadUrl: string; expiresAt: string }> {
  return requestJson(
    QUERY_URL,
    `/api/v1/ontologies/${enc(cfg.ontology)}/attachments/${enc(attachmentId)}/download`,
    cfg,
  );
}

export function executeFunction(
  cfg: SessionConfig,
  fnName: string,
  parameters: Record<string, unknown>,
  opts: { signal?: AbortSignal } = {},
): Promise<{ function: string; output: unknown; ontologyVersion: number }> {
  return requestJson(
    QUERY_URL,
    `/api/v1/ontologies/${enc(cfg.ontology)}/functions/${enc(fnName)}/execute`,
    cfg,
    { method: "POST", body: { parameters }, includeScenario: true, signal: opts.signal },
  );
}

export function nl2query(
  cfg: SessionConfig,
  req: NL2QueryRequest,
  opts: { signal?: AbortSignal } = {},
): Promise<NL2QueryResult> {
  const extra: Record<string, string> = {};
  if (req.mode) extra["X-AI-Provider-Mode"] = req.mode;
  return requestJson<NL2QueryResult>(AGENT_URL, `/api/v1/agent/nl2query`, cfg, {
    method: "POST",
    body: {
      ontology: req.ontology || cfg.ontology,
      objectType: req.objectType || undefined,
      query: req.query,
      mode: req.mode || "live",
      provider: req.provider || undefined,
      model: req.model || undefined,
      locale: req.locale || getCurrentLocale(),
    },
    includeScenario: true,
    headers: extra,
    signal: opts.signal,
  });
}

// ---------- Action Service & Scenarios ----------

export function validateAction(
  cfg: SessionConfig,
  actionName: string,
  parameters: Record<string, unknown>,
): Promise<ApplyResult> {
  return requestJson<ApplyResult>(
    ACTION_URL,
    `/api/v1/ontologies/${enc(cfg.ontology)}/actions/${enc(actionName)}/validate`,
    cfg,
    { method: "POST", body: { parameters }, includeScenario: true },
  );
}

export function applyAction(
  cfg: SessionConfig,
  actionName: string,
  parameters: Record<string, unknown>,
  opts: { scenarioId?: string; idempotencyKey?: string; scheduledAt?: string; returnEdits?: boolean } = {},
): Promise<ApplyResult> {
  const headers: Record<string, string> = {};
  if (opts.idempotencyKey) headers["Idempotency-Key"] = opts.idempotencyKey;
  if (opts.scenarioId !== undefined) {
    if (opts.scenarioId) headers["X-Onto-Scenario"] = opts.scenarioId;
  }
  const body: Record<string, unknown> = { parameters };
  if (opts.scheduledAt) body.scheduledAt = opts.scheduledAt;
  if (opts.returnEdits) body.returnEdits = true;
  return requestJson<ApplyResult>(
    ACTION_URL,
    `/api/v1/ontologies/${enc(cfg.ontology)}/actions/${enc(actionName)}/apply`,
    cfg,
    {
      method: "POST",
      body,
      includeScenario: opts.scenarioId === undefined,
      headers,
    },
  );
}

export function submitActionJob(
  cfg: SessionConfig,
  actionType: string,
  req: import("./types").SubmitActionJobRequest,
): Promise<import("./types").ActionJob> {
  return requestJson<import("./types").ActionJob>(
    ACTION_URL,
    `/api/v1/ontologies/${enc(cfg.ontology)}/actions/${enc(actionType)}/jobs`,
    cfg,
    {
      method: "POST",
      body: req,
    },
  );
}

export async function listActionJobs(
  cfg: SessionConfig,
  opts: { status?: string; limit?: number } = {},
): Promise<import("./types").ActionJob[]> {
  const qs = new URLSearchParams();
  if (opts.status) qs.set("status", opts.status);
  if (opts.limit && opts.limit > 0) qs.set("limit", String(opts.limit));
  const q = qs.toString() ? `?${qs.toString()}` : "";
  const res = await requestJson<{ jobs?: import("./types").ActionJob[]; data?: import("./types").ActionJob[] }>(
    ACTION_URL,
    `/api/v1/ontologies/${enc(cfg.ontology)}/actionJobs${q}`,
    cfg,
  );
  return res.jobs ?? res.data ?? [];
}

export function getActionJob(cfg: SessionConfig, jobId: string): Promise<import("./types").ActionJob> {
  return requestJson<import("./types").ActionJob>(
    ACTION_URL,
    `/api/v1/ontologies/${enc(cfg.ontology)}/actionJobs/${enc(jobId)}`,
    cfg,
  );
}

export async function getActionJobErrorsCsv(cfg: SessionConfig, jobId: string): Promise<string> {
  const headers = buildHeaders(cfg, false);
  headers["Accept"] = "text/csv, text/plain, */*";
  const resp = await authorizedFetch(
    `${ACTION_URL}/api/v1/ontologies/${enc(cfg.ontology)}/actionJobs/${enc(jobId)}/errors.csv`,
    { method: "GET", headers },
  );
  const text = await resp.text();
  if (!resp.ok) {
    throw new ApiError(resp.status, "HTTP_" + resp.status, text || resp.statusText);
  }
  return text;
}

export function cancelActionJob(cfg: SessionConfig, jobId: string): Promise<import("./types").ActionJob> {
  return requestJson<import("./types").ActionJob>(
    ACTION_URL,
    `/api/v1/ontologies/${enc(cfg.ontology)}/actionJobs/${enc(jobId)}/cancel`,
    cfg,
    { method: "POST", body: {} },
  );
}

export async function listScheduledActions(cfg: SessionConfig, status?: string): Promise<ScheduledAction[]> {
  const qs = status ? `?status=${encodeURIComponent(status)}` : "";
  const res = await requestJson<{ scheduledActions?: ScheduledAction[] }>(
    ACTION_URL,
    `/api/v1/ontologies/${enc(cfg.ontology)}/scheduled-actions${qs}`,
    cfg,
  );
  return res.scheduledActions ?? [];
}

export function cancelScheduledAction(cfg: SessionConfig, id: string, reason?: string): Promise<ScheduledAction> {
  return requestJson<ScheduledAction>(
    ACTION_URL,
    `/api/v1/ontologies/${enc(cfg.ontology)}/scheduled-actions/${enc(id)}/cancel`,
    cfg,
    { method: "POST", body: reason ? { reason } : {} },
  );
}

export async function listScenarios(cfg: SessionConfig): Promise<ScenarioMeta[]> {
  const res = await requestJson<{ data?: ScenarioMeta[]; scenarios?: ScenarioMeta[] }>(
    ACTION_URL,
    `/api/v1/ontologies/${enc(cfg.ontology)}/scenarios`,
    cfg,
  );
  return res.data ?? res.scenarios ?? [];
}

export function createScenario(cfg: SessionConfig, name: string, description: string): Promise<ScenarioMeta> {
  return requestJson<ScenarioMeta>(
    ACTION_URL,
    `/api/v1/ontologies/${enc(cfg.ontology)}/scenarios`,
    cfg,
    { method: "POST", body: { name, description } },
  );
}

export function getScenarioDetail(cfg: SessionConfig, scenarioId: string): Promise<ScenarioDetail> {
  return requestJson<ScenarioDetail>(
    ACTION_URL,
    `/api/v1/ontologies/${enc(cfg.ontology)}/scenarios/${enc(scenarioId)}`,
    cfg,
  );
}

export function transitionScenario(
  cfg: SessionConfig,
  scenarioId: string,
  op: "propose" | "commit" | "discard" | "upgrade",
): Promise<Record<string, unknown>> {
  return requestJson<Record<string, unknown>>(
    ACTION_URL,
    `/api/v1/ontologies/${enc(cfg.ontology)}/scenarios/${enc(scenarioId)}/${op}`,
    cfg,
    { method: "POST", body: {} },
  );
}

export function listScenarioShares(
  cfg: SessionConfig,
  scenarioId: string,
): Promise<{ visibility: ScenarioVisibility; shares: ScenarioShare[] }> {
  return requestJson<{ visibility: ScenarioVisibility; shares: ScenarioShare[] }>(
    ACTION_URL,
    `/api/v1/ontologies/${enc(cfg.ontology)}/scenarios/${enc(scenarioId)}/shares`,
    cfg,
  );
}

export function upsertScenarioShare(
  cfg: SessionConfig,
  scenarioId: string,
  body: {
    subjectType?: "USER" | "GROUP";
    subjectId?: string;
    role?: ScenarioShareRole;
    visibility?: ScenarioVisibility;
  },
): Promise<{ scenario?: ScenarioMeta; visibility: ScenarioVisibility; shares: ScenarioShare[] }> {
  return requestJson<{ scenario?: ScenarioMeta; visibility: ScenarioVisibility; shares: ScenarioShare[] }>(
    ACTION_URL,
    `/api/v1/ontologies/${enc(cfg.ontology)}/scenarios/${enc(scenarioId)}/shares`,
    cfg,
    { method: "POST", body },
  );
}

export function deleteScenarioShare(
  cfg: SessionConfig,
  scenarioId: string,
  shareId: string,
): Promise<{ deleted: boolean }> {
  return requestJson<{ deleted: boolean }>(
    ACTION_URL,
    `/api/v1/ontologies/${enc(cfg.ontology)}/scenarios/${enc(scenarioId)}/shares/${enc(shareId)}`,
    cfg,
    { method: "DELETE" },
  );
}

export function forkScenario(
  cfg: SessionConfig,
  scenarioId: string,
  body: { name?: string; description?: string; visibility?: ScenarioVisibility } = {},
): Promise<ScenarioMeta> {
  return requestJson<ScenarioMeta>(
    ACTION_URL,
    `/api/v1/ontologies/${enc(cfg.ontology)}/scenarios/${enc(scenarioId)}/fork`,
    cfg,
    { method: "POST", body },
  );
}

export function rebaseScenario(
  cfg: SessionConfig,
  scenarioId: string,
  resolutions: RebaseResolution[] = [],
): Promise<RebaseScenarioResult> {
  return requestJson<RebaseScenarioResult>(
    ACTION_URL,
    `/api/v1/ontologies/${enc(cfg.ontology)}/scenarios/${enc(scenarioId)}/rebase`,
    cfg,
    { method: "POST", body: resolutions.length > 0 ? { resolutions } : {} },
  );
}

export async function listActionRuns(cfg: SessionConfig, limit = 25): Promise<ActionRunRecord[]> {
  const res = await requestJson<{ runs?: ActionRunRecord[]; data?: ActionRunRecord[] }>(
    ACTION_URL,
    `/api/v1/ontologies/${enc(cfg.ontology)}/actionRuns?pageSize=${limit}`,
    cfg,
  );
  return res.runs ?? res.data ?? [];
}

export async function undoActionRun(
  cfg: SessionConfig,
  actionRid: string,
  body: UndoActionRequest = {},
): Promise<UndoActionResult> {
  return requestJson<UndoActionResult>(
    ACTION_URL,
    `/api/v1/ontologies/${enc(cfg.ontology)}/actionRuns/${enc(actionRid)}/undo`,
    cfg,
    { method: "POST", body },
  );
}

// ---------- Saved & Shared ObjectSets (:8082) ----------

export async function listSavedObjectSets(
  cfg: SessionConfig,
  params?: { q?: string; kind?: string; visibility?: string; projectId?: string },
): Promise<SavedObjectSet[]> {
  const qs = new URLSearchParams();
  if (params?.q) qs.set("q", params.q);
  if (params?.kind) qs.set("kind", params.kind);
  if (params?.visibility) qs.set("visibility", params.visibility);
  if (params?.projectId) qs.set("projectId", params.projectId);
  const suffix = qs.toString() ? `?${qs.toString()}` : "";
  const res = await requestJson<{ data?: SavedObjectSet[] }>(
    QUERY_URL,
    `/api/v1/ontologies/${enc(cfg.ontology)}/savedObjectSets${suffix}`,
    cfg,
  );
  return res.data ?? [];
}

export async function createSavedObjectSet(
  cfg: SessionConfig,
  req: CreateSavedObjectSetRequest,
): Promise<SavedObjectSet> {
  return requestJson<SavedObjectSet>(
    QUERY_URL,
    `/api/v1/ontologies/${enc(cfg.ontology)}/savedObjectSets`,
    cfg,
    { method: "POST", body: req },
  );
}

export async function getSavedObjectSet(cfg: SessionConfig, id: string): Promise<SavedObjectSet> {
  return requestJson<SavedObjectSet>(
    QUERY_URL,
    `/api/v1/ontologies/${enc(cfg.ontology)}/savedObjectSets/${enc(id)}`,
    cfg,
  );
}

export async function updateSavedObjectSet(
  cfg: SessionConfig,
  id: string,
  req: UpdateSavedObjectSetRequest,
): Promise<SavedObjectSet> {
  return requestJson<SavedObjectSet>(
    QUERY_URL,
    `/api/v1/ontologies/${enc(cfg.ontology)}/savedObjectSets/${enc(id)}`,
    cfg,
    { method: "PUT", body: req },
  );
}

export async function deleteSavedObjectSet(cfg: SessionConfig, id: string): Promise<void> {
  await requestJson<void>(
    QUERY_URL,
    `/api/v1/ontologies/${enc(cfg.ontology)}/savedObjectSets/${enc(id)}`,
    cfg,
    { method: "DELETE" },
  );
}

export async function listSavedObjectSetShares(cfg: SessionConfig, id: string): Promise<SavedObjectSetShare[]> {
  const res = await requestJson<{ data?: SavedObjectSetShare[] }>(
    QUERY_URL,
    `/api/v1/ontologies/${enc(cfg.ontology)}/savedObjectSets/${enc(id)}/shares`,
    cfg,
  );
  return res.data ?? [];
}

export async function replaceSavedObjectSetShares(
  cfg: SessionConfig,
  id: string,
  shares: SavedObjectSetShare[],
  visibility?: "PRIVATE" | "SHARED" | "ORG",
): Promise<SavedObjectSetShare[]> {
  const res = await requestJson<{ data?: SavedObjectSetShare[] }>(
    QUERY_URL,
    `/api/v1/ontologies/${enc(cfg.ontology)}/savedObjectSets/${enc(id)}/shares`,
    cfg,
    { method: "PUT", body: { shares, visibility } },
  );
  return res.data ?? [];
}

export async function searchSavedObjectSet(
  cfg: SessionConfig,
  id: string,
  body: { pageSize?: number; pageToken?: string; orderBy?: Array<{ field: string; direction?: string }>; asOf?: string } = {},
): Promise<Page> {
  return requestJson<Page>(
    QUERY_URL,
    `/api/v1/ontologies/${enc(cfg.ontology)}/savedObjectSets/${enc(id)}/search`,
    cfg,
    { method: "POST", body, includeScenario: !body.asOf?.trim() },
  );
}

export async function aggregateSavedObjectSet(
  cfg: SessionConfig,
  id: string,
  body: { groupBy?: string[]; metrics?: Array<{ op: string; field?: string; name?: string }>; limit?: number; asOf?: string } = {},
): Promise<AggregateResult> {
  return requestJson<AggregateResult>(
    QUERY_URL,
    `/api/v1/ontologies/${enc(cfg.ontology)}/savedObjectSets/${enc(id)}/aggregate`,
    cfg,
    { method: "POST", body, includeScenario: !body.asOf?.trim() },
  );
}

// ---------- AIP Agent Studio (:8086) ----------

export interface AgentSession {
  sessionId: string;
  parentSessionId?: string;
  forkedFromSessionId?: string;
  ontology: string;
  agentType?: string;
  agentVersion?: number;
  tainted?: boolean;
  taintReason?: string;
  taskId?: string;
  actorId: string;
  permissionMode: "plan" | "default" | "auto_safe";
  subagentRole?: string;
  providerName?: string;
  modelName?: string;
  activeScenarioId?: string;
  status: string;
  pendingClarification?: PendingClarification;
  title: string;
  totalInputTokens: number;
  totalOutputTokens: number;
  totalCacheReadTokens: number;
  totalCostCny: number;
  updatedAt: string;
}

export interface ScenarioKPIMetricSpec {
  id: string;
  label?: string;
  objectType: string;
  property: string;
  op: string;
}

export interface ScenarioProposalMetricDelta {
  metricId: string;
  label: string;
  objectType: string;
  property: string;
  op: string;
  baseline: number;
  scenarioValue: number;
  delta: number;
  deltaPercent?: number;
}

export interface ScenarioProposal {
  scenarioId: string;
  scenarioName: string;
  status: string;
  stepCount: number;
  editSummary: Record<string, number>;
  approvalId?: string;
  kpiDeltas?: ScenarioProposalMetricDelta[];
}

export interface AgentMessage {
  messageId: string;
  seq: number;
  role: string;
  content: Array<{
    type: string;
    text?: string;
    thinking?: string;
    toolUseId?: string;
    toolName?: string;
    toolInput?: Record<string, unknown>;
    toolOutput?: string;
    isError?: boolean;
    scenarioProposal?: ScenarioProposal;
    citationVerification?: CitationVerification;
  }>;
  scenarioProposal?: ScenarioProposal;
  citationVerification?: CitationVerification;
  isCompactionBoundary?: boolean;
  createdAt: string;
}

export interface AgentApproval {
  approvalId: string;
  sessionId: string;
  callId?: string;
  ontology: string;
  taskId?: string;
  requesterId: string;
  requiredApproverRole?: string;
  kind: string;
  title: string;
  summary: string;
  payload: Record<string, unknown>;
  diff?: Record<string, unknown>;
  status: string;
  decidedBy?: string;
  decisionNote?: string;
  createdAt: string;
  /** What came of an approved request. */
  executionStatus?: "SUCCEEDED" | "FAILED" | "WAITING_FOR_REQUESTER";
  /** Why an approved request could not be carried out. */
  executionError?: string;
  canDecide?: boolean;
  cannotDecideCode?: string;
  cannotDecideReasons?: string[];
  currentStageAssignees?: string[];
  expiresAt?: string;
}

export interface AgentCapabilities {
  actor: string;
  groups: string[];
  models: Array<{ provider: string; model: string; isCloud: boolean; available: boolean; label: string }>;
  providerHealth?: ProviderFailoverHealth;
  skills: Array<{ name: string; displayName?: string; description: string; source?: "ontology" | "disk" | string; ontologies?: string[]; actionTypes?: string[]; functionTypes?: string[] }>;
  hooks: string[];
  mcpServers: string[];
  devWorkspace: boolean;
  maxTurns: number;
  maxCostCny: number;
}

export function getAgentProviderHealth(
  cfg: SessionConfig,
): Promise<{ models: AgentCapabilities["models"]; health: ProviderFailoverHealth }> {
  return requestJson(AGENT_URL, `/api/v1/agent/providers/health`, cfg);
}

export interface AgentStreamEvent {
  eventId: number;
  sessionId: string;
  type: string;
  payload: Record<string, unknown>;
}

export function getAgentCapabilities(cfg: SessionConfig): Promise<AgentCapabilities> {
  return requestJson<AgentCapabilities>(AGENT_URL, `/api/v1/agent/capabilities?ontology=${enc(cfg.ontology)}`, cfg);
}

export async function listAgentSessions(cfg: SessionConfig): Promise<AgentSession[]> {
  const res = await requestJson<{ sessions?: AgentSession[] }>(
    AGENT_URL,
    `/api/v1/agent/sessions?ontology=${enc(cfg.ontology)}&all=true`,
    cfg,
  );
  return res.sessions ?? [];
}

export function createAgentSession(
  cfg: SessionConfig,
  opts: {
    permissionMode: "plan" | "default" | "auto_safe";
    agentType?: string;
    agentVersion?: number;
    provider?: string;
    model?: string;
    title?: string;
    surface?: "web_console" | "web_workbench" | "workshop" | string;
    activeScenarioId?: string;
    kpiMetrics?: ScenarioKPIMetricSpec[];
  },
): Promise<AgentSession> {
  return requestJson<AgentSession>(AGENT_URL, `/api/v1/agent/sessions`, cfg, {
    method: "POST",
    body: {
      ontology: cfg.ontology,
      agentType: opts.agentType || undefined,
      agentVersion: opts.agentVersion || undefined,
      surface: opts.surface || "web_console",
      toolDomain: "business",
      permissionMode: opts.permissionMode,
      provider: opts.provider ?? "",
      model: opts.model ?? "",
      title: opts.title ?? "",
      activeScenarioId: opts.activeScenarioId || undefined,
      kpiMetrics: opts.kpiMetrics && opts.kpiMetrics.length > 0 ? opts.kpiMetrics.slice(0, 4) : undefined,
    },
  });
}

export interface AgentMessageFeedback {
  id: string;
  orgId?: string;
  ontology: string;
  sessionId: string;
  messageId: string;
  agentType?: string;
  actor: string;
  rating: "UP" | "DOWN";
  reasonTags: string[];
  comment?: string;
  goldenCorrection?: string;
  redactedInput: string;
  redactedOutput: string;
  piiSummary: {
    totalReplaced: number;
    byCategory: Record<string, number>;
    mode?: string;
  };
  status: "PENDING" | "PROMOTED" | "DISMISSED";
  promotedSuite?: string;
  promotedCaseId?: string;
  reviewedBy?: string;
  reviewedAt?: string;
  createdAt: string;
  updatedAt: string;
  unredactedAccessible?: boolean;
  unredactedInputPreview?: string;
  unredactedOutputPreview?: string;
}

export function getAgentSession(cfg: SessionConfig, sessionId: string) {
  return requestJson<{
    session: AgentSession;
    messages: AgentMessage[];
    toolCalls: Array<Record<string, unknown>>;
    approvals: AgentApproval[];
    subagents: AgentSession[];
    feedback?: AgentMessageFeedback[];
    scenarioProposal?: ScenarioProposal;
    pendingClarification?: PendingClarification;
  }>(AGENT_URL, `/api/v1/agent/sessions/${enc(sessionId)}`, cfg);
}

export function answerAgentClarification(
  cfg: SessionConfig,
  sessionId: string,
  payload: { clarificationId: string; answers: Record<string, unknown>; sync?: boolean },
) {
  return requestJson<{
    session: AgentSession;
    clarification?: Record<string, unknown>;
    answer?: string;
    messages?: AgentMessage[];
    approvals?: AgentApproval[];
    pendingClarification?: PendingClarification;
    status?: string;
  }>(AGENT_URL, `/api/v1/agent/sessions/${enc(sessionId)}/clarify`, cfg, {
    method: "POST",
    body: payload,
  });
}

export function submitAgentMessageFeedback(
  cfg: SessionConfig,
  sessionId: string,
  messageId: string,
  input: {
    rating: "UP" | "DOWN";
    reasonTags?: string[];
    comment?: string;
    goldenCorrection?: string;
  },
) {
  return requestJson<AgentMessageFeedback>(
    AGENT_URL,
    `/api/v1/agent/sessions/${enc(sessionId)}/messages/${enc(messageId)}/feedback`,
    cfg,
    { method: "POST", body: input },
  );
}

export async function listAgentFeedback(
  cfg: SessionConfig,
  params?: { ontology?: string; status?: string; rating?: string; agentType?: string; limit?: number },
): Promise<AgentMessageFeedback[]> {
  const q = new URLSearchParams();
  const ont = params?.ontology ?? cfg.ontology;
  if (ont) q.set("ontology", ont);
  if (params?.status) q.set("status", params.status);
  if (params?.rating) q.set("rating", params.rating);
  if (params?.agentType) q.set("agentType", params.agentType);
  if (params?.limit) q.set("limit", String(params.limit));
  const qs = q.toString() ? `?${q.toString()}` : "";
  const res = await requestJson<{ feedback: AgentMessageFeedback[] }>(
    AGENT_URL,
    `/api/v1/agent/feedback${qs}`,
    cfg,
  );
  return res.feedback ?? [];
}

export function promoteAgentFeedback(
  cfg: SessionConfig,
  feedbackId: string,
  input: {
    action?: "PROMOTE" | "DISMISS";
    suiteId?: string;
    suiteName?: string;
    targetAgentType?: string;
    caseId?: string;
    description?: string;
    expectedContains?: string;
    useLLMJudge?: boolean;
  },
) {
  return requestJson<{
    feedback: AgentMessageFeedback;
    suite?: EvalSuite;
    case?: Record<string, unknown>;
  }>(AGENT_URL, `/api/v1/agent/feedback/${enc(feedbackId)}/promote`, cfg, {
    method: "POST",
    body: input,
  });
}

export function sendAgentMessage(
  cfg: SessionConfig,
  sessionId: string,
  text: string,
  permissionMode: "plan" | "default" | "auto_safe",
  provider = "",
  model = "",
  extra?: { activeScenarioId?: string; kpiMetrics?: ScenarioKPIMetricSpec[]; sync?: boolean },
) {
  return requestJson<{ session: AgentSession; status: string }>(
    AGENT_URL,
    `/api/v1/agent/sessions/${enc(sessionId)}/messages`,
    cfg,
    {
      method: "POST",
      body: {
        text,
        permissionMode,
        provider,
        model,
        sync: Boolean(extra?.sync),
        activeScenarioId: extra?.activeScenarioId || undefined,
        kpiMetrics: extra?.kpiMetrics && extra.kpiMetrics.length > 0 ? extra.kpiMetrics.slice(0, 4) : undefined,
      },
    },
  );
}

export function abortAgentSession(cfg: SessionConfig, sessionId: string) {
  return requestJson<Record<string, unknown>>(AGENT_URL, `/api/v1/agent/sessions/${enc(sessionId)}/abort`, cfg, {
    method: "POST",
    body: {},
  });
}

export function compactAgentSession(cfg: SessionConfig, sessionId: string) {
  return requestJson<Record<string, unknown>>(AGENT_URL, `/api/v1/agent/sessions/${enc(sessionId)}/compact`, cfg, {
    method: "POST",
    body: {},
  });
}

export function forkAgentSession(cfg: SessionConfig, sessionId: string): Promise<AgentSession> {
  return requestJson<AgentSession>(AGENT_URL, `/api/v1/agent/sessions/${enc(sessionId)}/fork`, cfg, {
    method: "POST",
    body: {},
  });
}

export async function listAgentApprovals(cfg: SessionConfig, status = "PENDING"): Promise<AgentApproval[]> {
  const q = new URLSearchParams({ ontology: cfg.ontology });
  if (status) q.set("status", status);
  const res = await requestJson<{ approvals?: AgentApproval[] }>(AGENT_URL, `/api/v1/agent/approvals?${q.toString()}`, cfg);
  return res.approvals ?? [];
}

export function decideAgentApproval(cfg: SessionConfig, approvalId: string, approve: boolean, note = "") {
  return requestJson<{ approval: AgentApproval; execution?: Record<string, unknown> }>(
    AGENT_URL,
    `/api/v1/agent/approvals/${enc(approvalId)}/decide`,
    cfg,
    { method: "POST", body: { approve, note, sync: false } },
  );
}

/** Carries out an approved request that has been waiting for its requester to be signed in. */
export function executeAgentApproval(cfg: SessionConfig, approvalId: string) {
  return requestJson<{ approval: AgentApproval; execution?: Record<string, unknown> }>(
    AGENT_URL,
    `/api/v1/agent/approvals/${enc(approvalId)}/execute`,
    cfg,
    { method: "POST", body: {} },
  );
}

export function streamAgentEvents(
  cfg: SessionConfig,
  sessionId: string,
  onEvent: (ev: AgentStreamEvent) => void,
): AbortController {
  const ctrl = new AbortController();
  const headers = buildHeaders(cfg, false, { Accept: "text/event-stream" });
  void (async () => {
    try {
      const resp = await authorizedFetch(`${AGENT_URL}/api/v1/agent/sessions/${enc(sessionId)}/events`, {
        headers,
        signal: ctrl.signal,
      });
      if (!resp.ok || !resp.body) return;
      const reader = resp.body.getReader();
      const dec = new TextDecoder();
      let buf = "";
      while (true) {
        const { done, value } = await reader.read();
        if (done) break;
        buf += dec.decode(value, { stream: true });
        const lines = buf.split("\n");
        buf = lines.pop() ?? "";
        for (const line of lines) {
          if (!line.startsWith("data:")) continue;
          const raw = line.slice(5).trim();
          if (!raw) continue;
          try {
            onEvent(JSON.parse(raw) as AgentStreamEvent);
          } catch {
            // ignore
          }
        }
      }
    } catch {
      // closed
    }
  })();
  return ctrl;
}

// ---------- Service Liveness Probes ----------

export const CORE_SERVICE_ORDER = [
  "OMS (:8080)",
  "Action (:8081)",
  "Query (:8082)",
  "GraphQL (:8084)",
  "Workbench (:8085)",
  "Agent (:8086)",
  "IAM (:8087)",
] as const;

export async function probeServiceHealth(cfg?: SessionConfig): Promise<Record<string, { ok: boolean; latencyMs: number }>> {
  const targets: Array<[string, string]> = [
    ["OMS (:8080)", `${OMS_URL}/healthz`],
    ["Action (:8081)", `${ACTION_URL}/healthz`],
    ["Query (:8082)", `${QUERY_URL}/healthz`],
    ["GraphQL (:8084)", GRAPHQL_URL],
    ["Workbench (:8085)", `${WORKBENCH_URL}/healthz`],
    ["Agent (:8086)", `${AGENT_URL}/healthz`],
    ["IAM (:8087)", `${IAM_URL}/healthz`],
  ];
  const results = await Promise.all(
    targets.map(async ([name, url]): Promise<[string, { ok: boolean; latencyMs: number }]> => {
      const start = performance.now();
      try {
        const resp =
          url === GRAPHQL_URL
            ? await authorizedFetch(url, {
                method: "POST",
                headers: cfg ? buildHeaders(cfg, false, { "Content-Type": "application/json" }) : { "Content-Type": "application/json" },
                body: JSON.stringify({ query: "{ __typename }" }),
              })
            : await fetch(url);
        return [name, { ok: resp.ok, latencyMs: Math.round(performance.now() - start) }];
      } catch {
        return [name, { ok: false, latencyMs: Math.round(performance.now() - start) }];
      }
    }),
  );
  const out: Record<string, { ok: boolean; latencyMs: number }> = {};
  for (const [name, status] of results) {
    out[name] = status;
  }
  return out;
}

// ---------- Built-in IAM & Pure-OpenFGA Governance API (:8087) ----------

export async function iamRequest<T>(
  cfg: SessionConfig,
  path: string,
  opts: { method?: string; body?: unknown } = {},
): Promise<T> {
  return requestJson<T>(IAM_URL, `/api/v1/iam${path}`, cfg, opts);
}

// ---------- Data Lineage, Impact Blast Radius & Data Health (OMS) ----------

export function getLineage(
  cfg: SessionConfig,
  opts: {
    node?: string;
    direction?: "upstream" | "downstream" | "both";
    depth?: number;
    version?: number;
    scope?: "static" | "full";
    granularity?: "asset" | "property";
  } = {},
): Promise<LineageResponse> {
  const params = new URLSearchParams();
  if (opts.node) params.set("node", opts.node);
  if (opts.direction) params.set("direction", opts.direction);
  if (opts.depth) params.set("depth", String(opts.depth));
  if (opts.version) params.set("version", String(opts.version));
  if (opts.scope) params.set("scope", opts.scope);
  if (opts.granularity) params.set("granularity", opts.granularity);
  const qs = params.toString() ? `?${params.toString()}` : "";
  return requestJson<LineageResponse>(OMS_URL, `/api/v1/ontologies/${enc(cfg.ontology)}/lineage${qs}`, cfg);
}

export function analyzeOntologyImpact(
  cfg: SessionConfig,
  body: {
    node?: string;
    scope?: "static" | "full";
    granularity?: "asset" | "property";
    againstVersion?: number;
    targetVersion?: number;
    branch?: string;
  },
): Promise<ImpactReport> {
  return requestJson<ImpactReport>(OMS_URL, `/api/v1/ontologies/${enc(cfg.ontology)}/impact`, cfg, {
    method: "POST",
    body,
  });
}

export function analyzeVersionImpact(
  cfg: SessionConfig,
  version: number,
  body?: { againstVersion?: number; targetVersion?: number; branch?: string; scope?: "static" | "full"; granularity?: "asset" | "property" },
): Promise<ImpactReport> {
  return requestJson<ImpactReport>(OMS_URL, `/api/v1/ontologies/${enc(cfg.ontology)}/versions/${version}/impact`, cfg, {
    method: "POST",
    body: body ?? {},
  });
}

export function getOntologyHealth(cfg: SessionConfig): Promise<OntologyHealthReport> {
  return requestJson<OntologyHealthReport>(OMS_URL, `/api/v1/ontologies/${enc(cfg.ontology)}/health`, cfg);
}

export function runOntologyHealth(cfg: SessionConfig, objectType?: string): Promise<OntologyHealthReport> {
  const qs = objectType ? `?objectType=${enc(objectType)}` : "";
  return requestJson<OntologyHealthReport>(OMS_URL, `/api/v1/ontologies/${enc(cfg.ontology)}/health/run${qs}`, cfg, {
    method: "POST",
  });
}

export function overrideHealthCircuit(
  cfg: SessionConfig,
  body: {
    objectType: string;
    checkName?: string;
    targetKind?: "PIPELINE" | "MATERIALIZATION" | "";
    targetId?: string;
    justification: string;
    expiresInMinutes?: number;
  },
): Promise<{ override: HealthCircuitOverride; checkpointId: string; reopenedEvents: number }> {
  return requestJson<{ override: HealthCircuitOverride; checkpointId: string; reopenedEvents: number }>(
    OMS_URL,
    `/api/v1/ontologies/${enc(cfg.ontology)}/health/circuit-override`,
    cfg,
    {
      method: "POST",
      body,
      headers: { "X-Justification": body.justification },
    },
  );
}

export function ackHealthAlert(cfg: SessionConfig, alertId: string): Promise<HealthAlert> {
  return requestJson<HealthAlert>(
    OMS_URL,
    `/api/v1/ontologies/${enc(cfg.ontology)}/health/alerts/${enc(alertId)}/ack`,
    cfg,
    { method: "POST" },
  );
}

export function resolveHealthAlert(cfg: SessionConfig, alertId: string): Promise<HealthAlert> {
  return requestJson<HealthAlert>(
    OMS_URL,
    `/api/v1/ontologies/${enc(cfg.ontology)}/health/alerts/${enc(alertId)}/resolve`,
    cfg,
    { method: "POST" },
  );
}

// ---------- Native Multi-Stage Action Approvals (Action Service) ----------

export async function listActionApprovals(cfg: SessionConfig, status?: string): Promise<ApprovalRequest[]> {
  const qs = status ? `?status=${enc(status)}` : "";
  const res = await requestJson<{ approvals?: ApprovalRequest[] }>(
    ACTION_URL,
    `/api/v1/ontologies/${enc(cfg.ontology)}/approvals${qs}`,
    cfg,
  );
  return res.approvals ?? [];
}

export async function listAllActionApprovals(
  cfg: SessionConfig,
  status?: string,
): Promise<{ approvals: ApprovalRequest[]; total: number }> {
  const qs = status ? `?status=${enc(status)}` : "";
  const res = await requestJson<{ approvals?: ApprovalRequest[]; total?: number }>(
    ACTION_URL,
    `/api/v1/approvals${qs}`,
    cfg,
  );
  const approvals = res.approvals ?? [];
  return { approvals, total: res.total ?? approvals.length };
}

export function getActionApproval(cfg: SessionConfig, id: string): Promise<ApprovalRequest> {
  return requestJson<ApprovalRequest>(ACTION_URL, `/api/v1/ontologies/${enc(cfg.ontology)}/approvals/${enc(id)}`, cfg);
}

export function approveActionRequest(
  cfg: SessionConfig,
  id: string,
  comment = "",
): Promise<{ request: ApprovalRequest; applyResult?: ApplyResult }> {
  return requestJson<{ request: ApprovalRequest; applyResult?: ApplyResult }>(
    ACTION_URL,
    `/api/v1/ontologies/${enc(cfg.ontology)}/approvals/${enc(id)}/approve`,
    cfg,
    { method: "POST", body: { comment } },
  );
}

/** Carries out an approved request that has been waiting for its requester to be signed in. */
export function executeApprovedRequest(
  cfg: SessionConfig,
  id: string,
): Promise<{ request: ApprovalRequest; applyResult?: ApplyResult }> {
  return requestJson<{ request: ApprovalRequest; applyResult?: ApplyResult }>(
    ACTION_URL,
    `/api/v1/ontologies/${enc(cfg.ontology)}/approvals/${enc(id)}/execute`,
    cfg,
    { method: "POST", body: {} },
  );
}

export function rejectActionRequest(
  cfg: SessionConfig,
  id: string,
  comment = "",
): Promise<{ request: ApprovalRequest }> {
  return requestJson<{ request: ApprovalRequest }>(
    ACTION_URL,
    `/api/v1/ontologies/${enc(cfg.ontology)}/approvals/${enc(id)}/reject`,
    cfg,
    { method: "POST", body: { comment } },
  );
}

export async function listApprovalDelegations(cfg: SessionConfig): Promise<ApprovalDelegation[]> {
  const res = await requestJson<{ delegations?: ApprovalDelegation[] }>(
    ACTION_URL,
    `/api/v1/approvals/delegations`,
    cfg,
  );
  return res.delegations ?? [];
}

export function createApprovalDelegation(
  cfg: SessionConfig,
  body: CreateApprovalDelegationRequest,
): Promise<ApprovalDelegation> {
  return requestJson<ApprovalDelegation>(
    ACTION_URL,
    `/api/v1/approvals/delegations`,
    cfg,
    { method: "POST", body },
  );
}

export function revokeApprovalDelegation(
  cfg: SessionConfig,
  id: string,
): Promise<ApprovalDelegation> {
  return requestJson<ApprovalDelegation>(
    ACTION_URL,
    `/api/v1/approvals/delegations/${enc(id)}`,
    cfg,
    { method: "DELETE" },
  );
}

// ---------- Live ObjectSet SSE Watch (Query Service) ----------

/**
 * Streams the changes of an object set. The service ends the stream when the access token expires; it then goes on
 * with a renewed token from the last event received. onError means that it has ended for good.
 */
export function watchObjectSetStream(
  cfg: SessionConfig,
  objectSet: Record<string, unknown>,
  handlers: {
    onReady?: (cursor: number) => void;
    onDelta: (ev: WatchDeltaEvent) => void;
    onError?: (err: Error) => void;
  },
  lastEventId?: number,
): AbortController {
  const ctrl = new AbortController();
  let token = cfg.token;
  let cursor = lastEventId ?? 0;
  /** Resolves to the reason when the service has ended the stream. */
  const stream = async (): Promise<string> => {
    const headers = buildHeaders({ ...cfg, token }, true, {
      Accept: "text/event-stream",
      "Content-Type": "application/json",
    });
    if (cursor > 0) {
      headers["Last-Event-ID"] = String(cursor);
    }
    const resp = await authorizedFetch(`${QUERY_URL}/api/v1/ontologies/${enc(cfg.ontology)}/objectSets/watch`, {
      method: "POST",
      headers,
      body: JSON.stringify({ objectSet, lastEventId: cursor || undefined }),
      signal: ctrl.signal,
    });
    if (!resp.ok || !resp.body) {
      throw new Error(`Watch HTTP ${resp.status}`);
    }
    const reader = resp.body.getReader();
    const decoder = new TextDecoder();
    let buf = "";
    let curEvent = "";
    let curData = "";
    let closed = "";
    while (true) {
      const { done, value } = await reader.read();
      if (done) throw new Error("the stream broke off");
      buf += decoder.decode(value, { stream: true });
      let idx = buf.indexOf("\n");
      while (idx !== -1) {
        const line = buf.slice(0, idx).replace(/\r$/, "");
        buf = buf.slice(idx + 1);
        if (line === "") {
          if (curData) {
            try {
              const parsed = JSON.parse(curData);
              if (curEvent === "ready") {
                cursor = Math.max(cursor, Number(parsed.cursor || 0));
                handlers.onReady?.(cursor);
              } else if (curEvent === "CREATED" || curEvent === "UPDATED" || curEvent === "DELETED") {
                cursor = Math.max(cursor, Number(parsed.seq || 0));
                handlers.onDelta(parsed as WatchDeltaEvent);
              } else if (curEvent === "closed") {
                closed = String(parsed.message || parsed.code || "closed");
              }
            } catch {
              // Ignore malformed SSE frame.
            }
            if (closed) return closed;
          }
          curEvent = "";
          curData = "";
        } else if (line.startsWith("event:")) {
          curEvent = line.slice(6).trim();
        } else if (line.startsWith("data:")) {
          curData += (curData ? "\n" : "") + line.slice(5).trim();
        }
        idx = buf.indexOf("\n");
      }
    }
  };
  void (async () => {
    try {
      let brief = 0;
      while (true) {
        const started = Date.now();
        const reason = await stream();
        brief = Date.now() - started < 5_000 ? brief + 1 : 0;
        const renewed = token ? await renewedToken(token) : "";
        if (ctrl.signal.aborted) return;
        // If a renewed token is refused at once too, another one will not help.
        if (!renewed || renewed === token || brief > 1) throw new Error(reason);
        token = renewed;
      }
    } catch (e) {
      if (!ctrl.signal.aborted) {
        handlers.onError?.(e as Error);
      }
    }
  })();
  return ctrl;
}

// ---------- AIP Logic, AIP Evals, Quotas & External Timeseries Federation ----------

import type {
  EvalRun,
  EvalSuite,
  LogicExecuteResult,
  QuotaPolicy,
  TimeSeriesFormulaRef,
  TimeSeriesFormulaResult,
  TimeSeriesFormulaStep,
  TimeSeriesPointsResult,
  TimeSeriesRollupRequest,
  TimeSeriesRollupResult,
  UsageSummary,
} from "./types";

export type { EvalRun, EvalSuite, LogicExecuteResult, QuotaPolicy, TimeSeriesPointsResult, UsageSummary };

export async function executeLogicFunction(
  cfg: SessionConfig,
  fnName: string,
  parameters: Record<string, unknown>,
  opts: { providerMode?: "live" | "replay"; model?: string; signal?: AbortSignal } = {},
): Promise<{ result: LogicExecuteResult; headerMode: string }> {
  const extra: Record<string, string> = {};
  if (opts.providerMode) extra["X-AI-Provider-Mode"] = opts.providerMode;
  const headers = buildHeaders(cfg, true, extra);
  const resp = await authorizedFetch(
    `${AGENT_URL}/api/v1/agent/logic/${enc(cfg.ontology)}/${enc(fnName)}/execute`,
    {
      method: "POST",
      headers,
      signal: opts.signal,
      body: JSON.stringify({
        parameters,
        providerMode: opts.providerMode,
        model: opts.model || undefined,
      }),
    },
  );
  const text = await resp.text();
  let parsed: unknown = null;
  if (text) {
    try {
      parsed = JSON.parse(text);
    } catch {
      parsed = text;
    }
  }
  if (!resp.ok) {
    const errObj = parsed && typeof parsed === "object" ? (parsed as Record<string, unknown>) : {};
    const code = String(errObj.errorCode ?? `HTTP_${resp.status}`);
    const msg = String(errObj.message ?? resp.statusText);
    throw new ApiError(resp.status, code, msg, parsed && typeof parsed === "object" ? (parsed as Record<string, unknown>) : undefined);
  }
  return {
    result: parsed as LogicExecuteResult,
    headerMode: resp.headers.get("X-AI-Provider-Mode") || (parsed as LogicExecuteResult).providerMode || "",
  };
}

export async function listEvalSuites(cfg: SessionConfig): Promise<EvalSuite[]> {
  const q = new URLSearchParams({ ontology: cfg.ontology });
  const res = await requestJson<{ suites?: EvalSuite[] }>(AGENT_URL, `/api/v1/agent/evals/suites?${q.toString()}`, cfg);
  return res.suites ?? [];
}

export function runEvalSuiteApi(
  cfg: SessionConfig,
  opts: { suiteId?: string; suiteName?: string; providerMode: "live" | "replay"; judgeMode?: "live" | "replay"; model?: string },
): Promise<EvalRun> {
  return requestJson<EvalRun>(AGENT_URL, `/api/v1/agent/evals/run`, cfg, {
    method: "POST",
    body: {
      ontology: cfg.ontology,
      suiteId: opts.suiteId,
      suiteName: opts.suiteName,
      providerMode: opts.providerMode,
      judgeMode: opts.judgeMode || undefined,
      model: opts.model || undefined,
    },
  });
}

export async function listEvalRuns(cfg: SessionConfig, limit = 20): Promise<EvalRun[]> {
  const q = new URLSearchParams({ ontology: cfg.ontology, limit: String(limit) });
  const res = await requestJson<{ runs?: EvalRun[] }>(AGENT_URL, `/api/v1/agent/evals/runs?${q.toString()}`, cfg);
  return res.runs ?? [];
}

export function runEvalMatrixApi(
  cfg: SessionConfig,
  suiteId: string,
  opts: {
    models: EvalMatrixModelSpec[];
    promptVersions: EvalMatrixPromptSpec[];
    providerMode: "live" | "replay";
    judgeMode?: "live" | "replay";
  },
): Promise<EvalMatrixRun> {
  return requestJson<EvalMatrixRun>(
    AGENT_URL,
    `/api/v1/agent/evals/suites/${enc(suiteId)}/matrix`,
    cfg,
    {
      method: "POST",
      headers: { "X-AI-Provider-Mode": opts.providerMode },
      body: {
        ontology: cfg.ontology,
        models: opts.models,
        promptVersions: opts.promptVersions,
        providerMode: opts.providerMode,
        judgeMode: opts.judgeMode || undefined,
      },
    },
  );
}

export async function listEvalMatrixRuns(
  cfg: SessionConfig,
  opts: { suiteId?: string; limit?: number } = {},
): Promise<EvalMatrixRun[]> {
  const q = new URLSearchParams({ ontology: cfg.ontology, limit: String(opts.limit ?? 20) });
  if (opts.suiteId) q.set("suiteId", opts.suiteId);
  const res = await requestJson<{ runs?: EvalMatrixRun[] }>(
    AGENT_URL,
    `/api/v1/agent/evals/matrix-runs?${q.toString()}`,
    cfg,
  );
  return res.runs ?? [];
}

export function getEvalMatrixRun(cfg: SessionConfig, runId: string): Promise<EvalMatrixRun> {
  return requestJson<EvalMatrixRun>(AGENT_URL, `/api/v1/agent/evals/matrix-runs/${enc(runId)}`, cfg);
}

export async function listQuotaPolicies(cfg: SessionConfig): Promise<QuotaPolicy[]> {
  const res = await requestJson<{ policies?: QuotaPolicy[] }>(AGENT_URL, `/api/v1/agent/quotas`, cfg);
  return res.policies ?? [];
}

export function upsertQuotaPolicy(
  cfg: SessionConfig,
  policy: Omit<QuotaPolicy, "id" | "orgId" | "updatedAt"> & { id?: string },
): Promise<QuotaPolicy> {
  return requestJson<QuotaPolicy>(AGENT_URL, `/api/v1/agent/quotas`, cfg, {
    method: "PUT",
    body: policy,
  });
}

export function deleteQuotaPolicy(cfg: SessionConfig, id: string): Promise<{ deleted: boolean }> {
  return requestJson<{ deleted: boolean }>(AGENT_URL, `/api/v1/agent/quotas/${enc(id)}`, cfg, {
    method: "DELETE",
  });
}

export function getUsageSummary(cfg: SessionConfig, days = 30, limit = 30): Promise<UsageSummary> {
  return requestJson<UsageSummary>(AGENT_URL, `/api/v1/agent/usage?days=${days}&limit=${limit}`, cfg);
}

export function getTimeSeriesPoints(
  cfg: SessionConfig,
  objectType: string,
  pk: string,
  property: string,
  opts: { from?: string; to?: string; interval?: string; agg?: string; limit?: number } = {},
): Promise<TimeSeriesPointsResult> {
  const q = new URLSearchParams();
  if (opts.from) q.set("from", opts.from);
  if (opts.to) q.set("to", opts.to);
  if (opts.interval) q.set("interval", opts.interval);
  if (opts.agg) q.set("agg", opts.agg);
  if (opts.limit) q.set("limit", String(opts.limit));
  const qs = q.toString() ? `?${q.toString()}` : "";
  return requestJson<TimeSeriesPointsResult>(
    QUERY_URL,
    `/api/v1/ontologies/${enc(cfg.ontology)}/objects/${enc(objectType)}/${enc(pk)}/timeseries/${enc(property)}/points${qs}`,
    cfg,
  );
}

export function objectMediaReferenceUrl(
  cfg: SessionConfig,
  objectType: string,
  pk: string,
  property: string,
): string {
  return `${QUERY_URL}/api/v1/ontologies/${enc(cfg.ontology)}/objects/${enc(objectType)}/${enc(pk)}/media/${enc(property)}`;
}

export function getObjectMediaReferenceMeta(
  cfg: SessionConfig,
  objectType: string,
  pk: string,
  property: string,
): Promise<MediaReferenceMetaResponse> {
  return requestJson<MediaReferenceMetaResponse>(
    QUERY_URL,
    `/api/v1/ontologies/${enc(cfg.ontology)}/objects/${enc(objectType)}/${enc(pk)}/media/${enc(property)}?meta=true`,
    cfg,
  );
}

export async function fetchObjectMediaReferenceContent(
  cfg: SessionConfig,
  objectType: string,
  pk: string,
  property: string,
): Promise<{ blob: Blob; contentType: string }> {
  const headers = buildHeaders(cfg, true);
  const res = await authorizedFetch(objectMediaReferenceUrl(cfg, objectType, pk, property), {
    method: "GET",
    headers,
  });
  if (!res.ok) {
    let code = `HTTP_${res.status}`;
    let msg = res.statusText;
    try {
      const data = (await res.json()) as { errorCode?: string; message?: string };
      if (data.errorCode) code = data.errorCode;
      if (data.message) msg = data.message;
    } catch {
      msg = (await res.text()) || msg;
    }
    throw new ApiError(res.status, code, msg);
  }
  const contentType = res.headers.get("Content-Type") || "application/octet-stream";
  const blob = await res.blob();
  return { blob, contentType };
}

// ---------- Branch-Only Model Studio ----------

import type {
  BranchFilesResponse,
  BranchProtection,
  BranchSyncResult,
  BranchValidateResult,
  ChangeProposal,
  CommentAnchorKind,
  GitOpsConfig,
  GlobalBranchDiff,
  InspectPackageResult,
  InstallPackageResult,
  MergeBranchResult,
  MigrationPreviewRequest,
  MigrationPreviewResult,
  PackageInstallRecord,
  PortalSearchHit,
  ProposalComment,
  ProposalDetail,
  ProposalMergeOutcome,
  ProposalReview,
  ReviewDecision,
  SourceFile,
  StudioAuditEntry,
} from "./types";

export function createBranch(cfg: SessionConfig, name: string): Promise<BranchRecord> {
  return requestJson<BranchRecord>(OMS_URL, `/api/v1/ontologies/${enc(cfg.ontology)}/branches`, cfg, {
    method: "POST",
    body: { name },
  });
}

export function closeBranch(cfg: SessionConfig, branch: string): Promise<BranchRecord> {
  return requestJson<BranchRecord>(
    OMS_URL,
    `/api/v1/ontologies/${enc(cfg.ontology)}/branches/${enc(branch)}`,
    cfg,
    { method: "DELETE" },
  );
}

export function getBranchFiles(cfg: SessionConfig, branch: string): Promise<BranchFilesResponse> {
  return requestJson<BranchFilesResponse>(
    OMS_URL,
    `/api/v1/ontologies/${enc(cfg.ontology)}/branches/${enc(branch)}/files`,
    cfg,
  );
}

export function validateBranchFiles(
  cfg: SessionConfig,
  branch: string,
  files: SourceFile[],
): Promise<BranchValidateResult> {
  return requestJson<BranchValidateResult>(
    OMS_URL,
    `/api/v1/ontologies/${enc(cfg.ontology)}/branches/${enc(branch)}/validate`,
    cfg,
    { method: "POST", body: { files } },
  );
}

export function publishBranchFiles(
  cfg: SessionConfig,
  branch: string,
  files: SourceFile[],
): Promise<{ version: number; status: string; changeset?: { changes?: SpecChange[] | null } }> {
  return requestJson<{ version: number; status: string; changeset?: { changes?: SpecChange[] | null } }>(
    OMS_URL,
    `/api/v1/ontologies/${enc(cfg.ontology)}/branches/${enc(branch)}/versions`,
    cfg,
    { method: "POST", body: { files } },
  );
}

export function mergeBranch(cfg: SessionConfig, branch: string): Promise<MergeBranchResult> {
  return requestJson<MergeBranchResult>(
    OMS_URL,
    `/api/v1/ontologies/${enc(cfg.ontology)}/branches/${enc(branch)}/merge`,
    cfg,
    { method: "POST" },
  );
}

export async function exportBranchBlob(
  cfg: SessionConfig,
  branch: string,
  format: "patch" | "tar.gz" = "patch",
): Promise<{ blob: Blob; filename: string; text?: string }> {
  const headers = buildHeaders(cfg, false);
  const resp = await authorizedFetch(
    `${OMS_URL}/api/v1/ontologies/${enc(cfg.ontology)}/branches/${enc(branch)}/export?format=${enc(format)}`,
    { headers },
  );
  if (!resp.ok) {
    const msg = await resp.text();
    throw new ApiError(resp.status, `HTTP_${resp.status}`, msg || resp.statusText);
  }
  const cd = resp.headers.get("Content-Disposition") || "";
  const m = cd.match(/filename="?([^"]+)"?/i);
  const filename = m?.[1] || `${cfg.ontology}-${branch}.${format}`;
  const blob = await resp.blob();
  const text = format === "patch" ? await blob.text() : undefined;
  return { blob, filename, text };
}

export async function listStudioAudit(cfg: SessionConfig, limit = 50): Promise<StudioAuditEntry[]> {
  const res = await requestJson<{ entries?: StudioAuditEntry[] }>(
    OMS_URL,
    `/api/v1/ontologies/${enc(cfg.ontology)}/studio/audit?limit=${limit}`,
    cfg,
  );
  return res.entries ?? [];
}

// ---------- Change Proposals, Global Branch Diff, Sync & Branch Protection ----------

export function getBranchProtection(cfg: SessionConfig): Promise<BranchProtection> {
  return requestJson<BranchProtection>(
    OMS_URL,
    `/api/v1/ontologies/${enc(cfg.ontology)}/branch-protection`,
    cfg,
  );
}

export function getOntologyAssetUsage(
  cfg: SessionConfig,
  opts?: { days?: number; assetKind?: string; consumerId?: string },
): Promise<AssetUsageResponse> {
  const params = new URLSearchParams();
  if (opts?.days) params.set("days", String(opts.days));
  if (opts?.assetKind) params.set("assetKind", opts.assetKind);
  if (opts?.consumerId) params.set("consumerId", opts.consumerId);
  const qs = params.toString() ? `?${params.toString()}` : "";
  return requestJson<AssetUsageResponse>(
    OMS_URL,
    `/api/v1/ontologies/${enc(cfg.ontology)}/usage${qs}`,
    cfg,
  );
}

export function updateBranchProtection(
  cfg: SessionConfig,
  policy: Omit<BranchProtection, "orgId" | "ontology" | "updatedBy" | "updatedAt">,
): Promise<BranchProtection> {
  return requestJson<BranchProtection>(
    OMS_URL,
    `/api/v1/ontologies/${enc(cfg.ontology)}/branch-protection`,
    cfg,
    { method: "PUT", body: policy },
  );
}

export function previewOntologyMigrations(
  cfg: SessionConfig,
  req: MigrationPreviewRequest,
): Promise<MigrationPreviewResult> {
  return requestJson<MigrationPreviewResult>(
    OMS_URL,
    `/api/v1/ontologies/${enc(cfg.ontology)}/migrations/preview`,
    cfg,
    { method: "POST", body: req },
  );
}

export function getOntologyGitOpsConfig(cfg: SessionConfig): Promise<GitOpsConfig> {
  return requestJson<GitOpsConfig>(
    OMS_URL,
    `/api/v1/ontologies/${enc(cfg.ontology)}/gitops/config`,
    cfg,
  );
}

export function putOntologyGitOpsConfig(
  cfg: SessionConfig,
  config: Omit<GitOpsConfig, "ontology" | "updatedBy" | "updatedAt">,
): Promise<GitOpsConfig> {
  return requestJson<GitOpsConfig>(
    OMS_URL,
    `/api/v1/ontologies/${enc(cfg.ontology)}/gitops/config`,
    cfg,
    { method: "PUT", body: config },
  );
}

export function getGlobalBranchDiff(cfg: SessionConfig, branch: string): Promise<GlobalBranchDiff> {
  return requestJson<GlobalBranchDiff>(
    OMS_URL,
    `/api/v1/ontologies/${enc(cfg.ontology)}/branches/${enc(branch)}/global-diff`,
    cfg,
  );
}

export async function syncBranchFromMain(cfg: SessionConfig, branch: string): Promise<BranchSyncResult> {
  const headers = buildHeaders(cfg, false);
  const resp = await authorizedFetch(
    `${OMS_URL}/api/v1/ontologies/${enc(cfg.ontology)}/branches/${enc(branch)}/sync-main`,
    { method: "POST", headers },
  );
  const text = await resp.text();
  const parsed = text ? (JSON.parse(text) as Record<string, unknown>) : {};
  if (resp.status === 409 && Array.isArray(parsed.conflicts)) {
    return parsed as unknown as BranchSyncResult;
  }
  if (!resp.ok) {
    const code = typeof parsed.errorCode === "string" ? parsed.errorCode : `HTTP_${resp.status}`;
    const msg = typeof parsed.message === "string" ? parsed.message : text || resp.statusText;
    throw new ApiError(resp.status, code, msg, parsed.details as Record<string, unknown> | undefined);
  }
  return parsed as unknown as BranchSyncResult;
}

export function resolveBranchConflicts(
  cfg: SessionConfig,
  branch: string,
  expectedMainVersion: number,
  files: SourceFile[],
): Promise<BranchSyncResult> {
  return requestJson<BranchSyncResult>(
    OMS_URL,
    `/api/v1/ontologies/${enc(cfg.ontology)}/branches/${enc(branch)}/resolve-conflicts`,
    cfg,
    { method: "POST", body: { expectedMainVersion, files } },
  );
}

export async function listProposals(
  cfg: SessionConfig,
  filters: { status?: string; branch?: string; author?: string; limit?: number } = {},
): Promise<ChangeProposal[]> {
  const params = new URLSearchParams();
  if (filters.status) params.set("status", filters.status);
  if (filters.branch) params.set("branch", filters.branch);
  if (filters.author) params.set("author", filters.author);
  if (filters.limit) params.set("limit", String(filters.limit));
  const qs = params.toString();
  const res = await requestJson<{ proposals?: ChangeProposal[] }>(
    OMS_URL,
    `/api/v1/ontologies/${enc(cfg.ontology)}/proposals${qs ? `?${qs}` : ""}`,
    cfg,
  );
  return res.proposals ?? [];
}

export function createProposal(
  cfg: SessionConfig,
  input: {
    title: string;
    description?: string;
    sourceBranch: string;
    submitImmediately?: boolean;
    promoteIcebergBranches?: boolean;
    linkedIcebergDatasets?: string[];
  },
): Promise<ChangeProposal> {
  return requestJson<ChangeProposal>(
    OMS_URL,
    `/api/v1/ontologies/${enc(cfg.ontology)}/proposals`,
    cfg,
    { method: "POST", body: input },
  );
}

export function getProposalDetail(cfg: SessionConfig, proposalId: string): Promise<ProposalDetail> {
  return requestJson<ProposalDetail>(
    OMS_URL,
    `/api/v1/ontologies/${enc(cfg.ontology)}/proposals/${enc(proposalId)}`,
    cfg,
  );
}

export function submitProposal(cfg: SessionConfig, proposalId: string): Promise<ChangeProposal> {
  return requestJson<ChangeProposal>(
    OMS_URL,
    `/api/v1/ontologies/${enc(cfg.ontology)}/proposals/${enc(proposalId)}/submit`,
    cfg,
    { method: "POST" },
  );
}

export function reviewProposal(
  cfg: SessionConfig,
  proposalId: string,
  decision: ReviewDecision,
  body = "",
): Promise<ProposalDetail> {
  return requestJson<ProposalDetail>(
    OMS_URL,
    `/api/v1/ontologies/${enc(cfg.ontology)}/proposals/${enc(proposalId)}/reviews`,
    cfg,
    { method: "POST", body: { decision, body } },
  );
}

export function dismissProposalReview(
  cfg: SessionConfig,
  proposalId: string,
  reviewId: string,
  reason = "",
): Promise<ProposalReview> {
  return requestJson<ProposalReview>(
    OMS_URL,
    `/api/v1/ontologies/${enc(cfg.ontology)}/proposals/${enc(proposalId)}/reviews/${enc(reviewId)}/dismiss`,
    cfg,
    { method: "POST", body: { reason } },
  );
}

export function addProposalComment(
  cfg: SessionConfig,
  proposalId: string,
  input: {
    parentCommentId?: string;
    anchorKind?: CommentAnchorKind;
    filePath?: string;
    lineNumber?: number;
    assetRef?: string;
    body: string;
  },
): Promise<ProposalComment> {
  return requestJson<ProposalComment>(
    OMS_URL,
    `/api/v1/ontologies/${enc(cfg.ontology)}/proposals/${enc(proposalId)}/comments`,
    cfg,
    { method: "POST", body: input },
  );
}

export function resolveProposalComment(
  cfg: SessionConfig,
  proposalId: string,
  commentId: string,
): Promise<ProposalComment> {
  return requestJson<ProposalComment>(
    OMS_URL,
    `/api/v1/ontologies/${enc(cfg.ontology)}/proposals/${enc(proposalId)}/comments/${enc(commentId)}/resolve`,
    cfg,
    { method: "POST" },
  );
}

export function mergeProposal(
  cfg: SessionConfig,
  proposalId: string,
  input: {
    acknowledgeBreaking?: boolean;
    justification?: string;
    allowConstraintTightening?: boolean;
    confirmDropAllEdits?: string[];
  } = {},
): Promise<ProposalMergeOutcome> {
  return requestJson<ProposalMergeOutcome>(
    OMS_URL,
    `/api/v1/ontologies/${enc(cfg.ontology)}/proposals/${enc(proposalId)}/merge`,
    cfg,
    { method: "POST", body: input },
  );
}

export function promoteProposalIceberg(
  cfg: SessionConfig,
  proposalId: string,
): Promise<{ promoted: string[]; partialWarnings?: string[] }> {
  return requestJson<{ promoted: string[]; partialWarnings?: string[] }>(
    OMS_URL,
    `/api/v1/ontologies/${enc(cfg.ontology)}/proposals/${enc(proposalId)}/promote-iceberg`,
    cfg,
    { method: "POST" },
  );
}

export function closeProposal(cfg: SessionConfig, proposalId: string): Promise<ChangeProposal> {
  return requestJson<ChangeProposal>(
    OMS_URL,
    `/api/v1/ontologies/${enc(cfg.ontology)}/proposals/${enc(proposalId)}/close`,
    cfg,
    { method: "POST" },
  );
}

// ---------- Ontology Package Marketplace ----------

export async function listPackages(cfg: SessionConfig, targetOntology?: string): Promise<PackageInstallRecord[]> {
  const qs = targetOntology ? `?targetOntology=${enc(targetOntology)}` : "";
  const res = await requestJson<{ packages?: PackageInstallRecord[] }>(OMS_URL, `/api/v1/packages${qs}`, cfg);
  return res.packages ?? [];
}

export async function exportPackageBlob(
  cfg: SessionConfig,
  input: {
    ontology: string;
    packageName?: string;
    packageVersion?: string;
    description?: string;
    minPlatformVersion?: string;
    dependencies?: PackageDependency[];
  },
): Promise<{ blob: Blob; filename: string; checksum: string; base64: string }> {
  const headers = buildHeaders(cfg, true);
  const resp = await authorizedFetch(`${OMS_URL}/api/v1/packages/export`, {
    method: "POST",
    headers,
    body: JSON.stringify(input),
  });
  if (!resp.ok) {
    const msg = await resp.text();
    throw new ApiError(resp.status, `HTTP_${resp.status}`, msg || resp.statusText);
  }
  const cd = resp.headers.get("Content-Disposition") || "";
  const m = cd.match(/filename="?([^"]+)"?/i);
  const filename = m?.[1] || `${input.ontology}.ontopkg.tar.gz`;
  const checksum = resp.headers.get("X-Package-Checksum") || "";
  const blob = await resp.blob();
  const buf = await blob.arrayBuffer();
  const bytes = new Uint8Array(buf);
  let bin = "";
  for (let i = 0; i < bytes.length; i++) bin += String.fromCharCode(bytes[i]);
  const base64 = btoa(bin);
  return { blob, filename, checksum, base64 };
}

export function inspectPackageArchive(
  cfg: SessionConfig,
  archiveBase64: string,
  targetOntology?: string,
): Promise<InspectPackageResult> {
  return requestJson<InspectPackageResult>(OMS_URL, `/api/v1/packages/inspect`, cfg, {
    method: "POST",
    body: { archiveBase64, targetOntology: targetOntology || undefined },
  });
}

export function installPackageArchive(
  cfg: SessionConfig,
  input: {
    archiveBase64?: string;
    packageName?: string;
    packageVersion?: string;
    targetOntology?: string;
    bindings?: Record<string, string>;
    installDependencies?: boolean;
    dryRun?: boolean;
    allowConstraintTightening?: boolean;
  },
): Promise<InstallPackageResult> {
  return requestJson<InstallPackageResult>(OMS_URL, `/api/v1/packages/install`, cfg, {
    method: "POST",
    body: input,
  });
}

export async function listPackageReleases(
  cfg: SessionConfig,
  opts?: { packageName?: string; includeYanked?: boolean },
): Promise<PackageReleaseRecord[]> {
  const qs = new URLSearchParams();
  if (opts?.packageName) qs.set("packageName", opts.packageName);
  if (opts?.includeYanked) qs.set("includeYanked", "true");
  const suffix = qs.toString() ? `?${qs.toString()}` : "";
  const res = await requestJson<{ releases?: PackageReleaseRecord[] }>(OMS_URL, `/api/v1/packages/releases${suffix}`, cfg);
  return res.releases ?? [];
}

export function publishPackageRelease(
  cfg: SessionConfig,
  archiveBase64: string,
): Promise<PackageReleaseRecord> {
  return requestJson<PackageReleaseRecord>(OMS_URL, `/api/v1/packages/releases`, cfg, {
    method: "POST",
    body: { archiveBase64 },
  });
}

export async function downloadPackageReleaseBlob(
  cfg: SessionConfig,
  name: string,
  version: string,
): Promise<{ blob: Blob; filename: string; checksum: string }> {
  const headers = buildHeaders(cfg, false);
  const resp = await authorizedFetch(`${OMS_URL}/api/v1/packages/releases/${enc(name)}/${enc(version)}/download`, {
    method: "GET",
    headers,
  });
  if (!resp.ok) {
    const msg = await resp.text();
    throw new ApiError(resp.status, `HTTP_${resp.status}`, msg || resp.statusText);
  }
  const cd = resp.headers.get("Content-Disposition") || "";
  const m = cd.match(/filename="?([^"]+)"?/i);
  const filename = m?.[1] || `${name}-${version}.ontopkg.tar.gz`;
  const checksum = resp.headers.get("X-Package-Checksum") || "";
  const blob = await resp.blob();
  return { blob, filename, checksum };
}

export function yankPackageRelease(
  cfg: SessionConfig,
  name: string,
  version: string,
  yanked: boolean,
): Promise<PackageReleaseRecord> {
  return requestJson<PackageReleaseRecord>(OMS_URL, `/api/v1/packages/releases/${enc(name)}/${enc(version)}/yank`, cfg, {
    method: "POST",
    body: { yanked },
  });
}

export function planPackageInstall(
  cfg: SessionConfig,
  input: { archiveBase64?: string; packageName?: string; packageVersion?: string; targetOntology?: string },
): Promise<PackagePlanResult> {
  return requestJson<PackagePlanResult>(OMS_URL, `/api/v1/packages/plan`, cfg, {
    method: "POST",
    body: input,
  });
}

export function preflightPackage(
  cfg: SessionConfig,
  targetOntology: string,
  input: {
    archiveBase64?: string;
    packageName?: string;
    packageVersion?: string;
    bindings?: Record<string, string>;
  },
): Promise<PackagePreflightResult> {
  return requestJson<PackagePreflightResult>(OMS_URL, `/api/v1/ontologies/${enc(targetOntology)}/packages/preflight`, cfg, {
    method: "POST",
    body: input,
  });
}

export function upgradePackage(
  cfg: SessionConfig,
  input: {
    packageName: string;
    targetOntology: string;
    targetVersion?: string;
    bindings?: Record<string, string>;
    installDependencies?: boolean;
    allowConstraintTightening?: boolean;
  },
): Promise<PackageLifecycleResult> {
  return requestJson<PackageLifecycleResult>(OMS_URL, `/api/v1/packages/upgrade`, cfg, {
    method: "POST",
    body: input,
  });
}

export function rollbackPackage(
  cfg: SessionConfig,
  input: {
    packageName: string;
    targetOntology: string;
    targetVersion?: string;
    bindings?: Record<string, string>;
  },
): Promise<PackageLifecycleResult> {
  return requestJson<PackageLifecycleResult>(OMS_URL, `/api/v1/packages/rollback`, cfg, {
    method: "POST",
    body: input,
  });
}

export function uninstallPackage(
  cfg: SessionConfig,
  input: { packageName: string; targetOntology: string; allowBreaking?: boolean },
): Promise<PackageLifecycleResult> {
  return requestJson<PackageLifecycleResult>(OMS_URL, `/api/v1/packages/uninstall`, cfg, {
    method: "POST",
    body: input,
  });
}

// ---------- Time-Travel History, Scenario Compare & Pipeline/Automate Ops ----------

import type {
  AutomationDeadLetterEntry,
  AutomationDryRunResult,
  AutomationRunHistoryEntry,
  AutomationType,
  EgressCheckResult,
  EgressPolicy,
  MediaChunk,
  MediaCommitDraftResult,
  MediaDocument,
  MediaDocumentDiffResult,
  MediaDocumentVersion,
  MediaExtractionDraft,
  MediaSearchResponse,
  MediaSet,
  RestrictedViewPolicy,
  RestrictedViewSimulateResult,
  SecretAuditEntry,
  SecretMeta,
  CompareScenariosResult,
  ComposeScenariosRequest,
  ComposeScenariosResult,
  MaterializeScenarioSweepRequest,
  ObjectHistoryResult,
  PipelineConfigSummary,
  ScenarioCompareMetricSpec,
  ScenarioSweepRequest,
  ScenarioSweepResult,
  SyncRunRecord,
  WritebackDLQEntry,
  WritebackFlushResult,
  WritebackSinkStatus,
  EventSubscriptionStatus,
  EventSubscriptionDLQEntry,
  EventSubscriptionRunResult,
} from "./types";

export function getObjectHistory(
  cfg: SessionConfig,
  objectType: string,
  pk: string,
  limit = 50,
): Promise<ObjectHistoryResult> {
  return requestJson<ObjectHistoryResult>(
    QUERY_URL,
    `/api/v1/ontologies/${enc(cfg.ontology)}/objects/${enc(objectType)}/${enc(pk)}/history?limit=${limit}`,
    cfg,
  );
}

export function getObjectAtTimestamp(
  cfg: SessionConfig,
  objectType: string,
  pk: string,
  asOf: string,
): Promise<ObjectView> {
  return requestJson<ObjectView>(
    QUERY_URL,
    `/api/v1/ontologies/${enc(cfg.ontology)}/objects/${enc(objectType)}/${enc(pk)}?asOf=${enc(asOf)}`,
    cfg,
  );
}

export function compareScenarios(
  cfg: SessionConfig,
  scenarioIds: string[],
  metrics?: ScenarioCompareMetricSpec[],
): Promise<CompareScenariosResult> {
  return requestJson<CompareScenariosResult>(
    ACTION_URL,
    `/api/v1/ontologies/${enc(cfg.ontology)}/scenarios/compare`,
    cfg,
    { method: "POST", body: { scenarioIds, metrics: metrics?.length ? metrics : undefined } },
  );
}

export function composeScenarios(
  cfg: SessionConfig,
  body: ComposeScenariosRequest,
): Promise<ComposeScenariosResult> {
  return requestJson<ComposeScenariosResult>(
    ACTION_URL,
    `/api/v1/ontologies/${enc(cfg.ontology)}/scenarios/compose`,
    cfg,
    { method: "POST", body },
  );
}

export function sweepScenarioParameters(
  cfg: SessionConfig,
  body: ScenarioSweepRequest,
): Promise<ScenarioSweepResult> {
  return requestJson<ScenarioSweepResult>(
    ACTION_URL,
    `/api/v1/ontologies/${enc(cfg.ontology)}/scenarios/sweep`,
    cfg,
    { method: "POST", body },
  );
}

export function materializeScenarioSweep(
  cfg: SessionConfig,
  body: MaterializeScenarioSweepRequest,
): Promise<ScenarioDetail> {
  return requestJson<ScenarioDetail>(
    ACTION_URL,
    `/api/v1/ontologies/${enc(cfg.ontology)}/scenarios/sweep/materialize`,
    cfg,
    { method: "POST", body },
  );
}

export async function listPipelineRuns(
  cfg: SessionConfig,
  objectType?: string,
  limit = 50,
): Promise<{ pipelines: PipelineConfigSummary[]; runs: SyncRunRecord[] }> {
  const q = new URLSearchParams({ limit: String(limit) });
  if (objectType) q.set("objectType", objectType);
  const res = await requestJson<{ pipelines?: PipelineConfigSummary[]; runs?: SyncRunRecord[] }>(
    OMS_URL,
    `/api/v1/ontologies/${enc(cfg.ontology)}/pipelines/runs?${q.toString()}`,
    cfg,
  );
  return { pipelines: res.pipelines ?? [], runs: res.runs ?? [] };
}

export async function runPipelineDriftCheck(cfg: SessionConfig, objectType?: string): Promise<SyncRunRecord[]> {
  const qs = objectType ? `?objectType=${enc(objectType)}` : "";
  const res = await requestJson<{ runs?: SyncRunRecord[] }>(
    OMS_URL,
    `/api/v1/ontologies/${enc(cfg.ontology)}/pipelines/drift-check${qs}`,
    cfg,
    { method: "POST" },
  );
  return res.runs ?? [];
}

export async function listWritebackStatus(cfg: SessionConfig): Promise<WritebackSinkStatus[]> {
  const res = await requestJson<{ sinks?: WritebackSinkStatus[] }>(
    OMS_URL,
    `/api/v1/ontologies/${enc(cfg.ontology)}/writeback/status`,
    cfg,
  );
  return res.sinks ?? [];
}

export function runWritebackFlush(cfg: SessionConfig): Promise<WritebackFlushResult> {
  return requestJson<WritebackFlushResult>(OMS_URL, `/api/v1/ontologies/${enc(cfg.ontology)}/writeback/run`, cfg, {
    method: "POST",
  });
}

export function backfillWritebackSink(cfg: SessionConfig, sink: string): Promise<{ sinkName: string; changes: number }> {
  return requestJson<{ sinkName: string; changes: number }>(
    OMS_URL,
    `/api/v1/ontologies/${enc(cfg.ontology)}/writeback/sinks/${enc(sink)}/backfill`,
    cfg,
    { method: "POST" },
  );
}

export async function listWritebackDLQ(cfg: SessionConfig, status?: string): Promise<WritebackDLQEntry[]> {
  const qs = status ? `?status=${enc(status)}` : "";
  const res = await requestJson<{ entries?: WritebackDLQEntry[] }>(
    OMS_URL,
    `/api/v1/ontologies/${enc(cfg.ontology)}/writeback/dlq${qs}`,
    cfg,
  );
  return res.entries ?? [];
}

export function replayWritebackDLQ(cfg: SessionConfig, id: string): Promise<{ status: string; error?: string }> {
  return requestJson<{ status: string; error?: string }>(
    OMS_URL,
    `/api/v1/ontologies/${enc(cfg.ontology)}/writeback/dlq/${enc(id)}/replay`,
    cfg,
    { method: "POST" },
  );
}

export function discardWritebackDLQ(cfg: SessionConfig, id: string): Promise<{ discarded: boolean }> {
  return requestJson<{ discarded: boolean }>(
    OMS_URL,
    `/api/v1/ontologies/${enc(cfg.ontology)}/writeback/dlq/${enc(id)}/discard`,
    cfg,
    { method: "POST" },
  );
}

export function reconcileWritebackSink(
  cfg: SessionConfig,
  sink: string,
  opts: { pks?: string[]; limit?: number } = {},
): Promise<import("./types").WritebackDriftReport> {
  return requestJson<import("./types").WritebackDriftReport>(
    OMS_URL,
    `/api/v1/ontologies/${enc(cfg.ontology)}/writeback/sinks/${enc(sink)}/reconcile`,
    cfg,
    { method: "POST", body: opts },
  );
}

export async function listWritebackDriftReports(
  cfg: SessionConfig,
  sink?: string,
  limit?: number,
): Promise<import("./types").WritebackDriftReport[]> {
  const qs = new URLSearchParams();
  if (sink) qs.set("sink", sink);
  if (limit && limit > 0) qs.set("limit", String(limit));
  const q = qs.toString() ? `?${qs.toString()}` : "";
  const res = await requestJson<{ reports?: import("./types").WritebackDriftReport[] }>(
    OMS_URL,
    `/api/v1/ontologies/${enc(cfg.ontology)}/writeback/drift-reports${q}`,
    cfg,
  );
  return res.reports ?? [];
}

export async function listEventSubscriptions(cfg: SessionConfig): Promise<EventSubscriptionStatus[]> {
  const res = await requestJson<{ subscriptions?: EventSubscriptionStatus[] }>(
    OMS_URL,
    `/api/v1/ontologies/${enc(cfg.ontology)}/event-subscriptions`,
    cfg,
  );
  return res.subscriptions ?? [];
}

export function pullEventSubscription(
  cfg: SessionConfig,
  subscriptionName: string,
  req: { consumerGroup?: string; afterOutboxId?: number; limit?: number } = {},
): Promise<EventSubscriptionPullResponse> {
  return requestJson<EventSubscriptionPullResponse>(
    QUERY_URL,
    `/api/v1/ontologies/${enc(cfg.ontology)}/event-subscriptions/${enc(subscriptionName)}/pull`,
    cfg,
    { method: "POST", body: req },
  );
}

export function ackEventSubscription(
  cfg: SessionConfig,
  subscriptionName: string,
  req: { consumerGroup?: string; lastOutboxId: number; deliveredCount?: number },
): Promise<EventSubscriptionConsumerCursor> {
  return requestJson<EventSubscriptionConsumerCursor>(
    QUERY_URL,
    `/api/v1/ontologies/${enc(cfg.ontology)}/event-subscriptions/${enc(subscriptionName)}/ack`,
    cfg,
    { method: "POST", body: req },
  );
}

export function runEventSubscriptions(cfg: SessionConfig): Promise<EventSubscriptionRunResult> {
  return requestJson<EventSubscriptionRunResult>(
    OMS_URL,
    `/api/v1/ontologies/${enc(cfg.ontology)}/event-subscriptions/run`,
    cfg,
    { method: "POST" },
  );
}

export async function listEventSubscriptionDLQ(cfg: SessionConfig, status?: string): Promise<EventSubscriptionDLQEntry[]> {
  const qs = status ? `?status=${enc(status)}` : "";
  const res = await requestJson<{ entries?: EventSubscriptionDLQEntry[] }>(
    OMS_URL,
    `/api/v1/ontologies/${enc(cfg.ontology)}/event-subscriptions/dlq${qs}`,
    cfg,
  );
  return res.entries ?? [];
}

export function replayEventSubscriptionDLQ(
  cfg: SessionConfig,
  id: number | string,
): Promise<{ status: string; queuedForReplay?: boolean; entry: EventSubscriptionDLQEntry }> {
  return requestJson<{ status: string; queuedForReplay?: boolean; entry: EventSubscriptionDLQEntry }>(
    OMS_URL,
    `/api/v1/ontologies/${enc(cfg.ontology)}/event-subscriptions/dlq/${enc(String(id))}/replay`,
    cfg,
    { method: "POST" },
  );
}

export function discardEventSubscriptionDLQ(
  cfg: SessionConfig,
  id: number | string,
): Promise<{ status: string; entry: EventSubscriptionDLQEntry }> {
  return requestJson<{ status: string; entry: EventSubscriptionDLQEntry }>(
    OMS_URL,
    `/api/v1/ontologies/${enc(cfg.ontology)}/event-subscriptions/dlq/${enc(String(id))}/discard`,
    cfg,
    { method: "POST" },
  );
}

export async function listAutomationRuns(
  cfg: SessionConfig,
  automation?: string,
  limit = 50,
): Promise<{ automations: AutomationType[]; runs: AutomationRunHistoryEntry[] }> {
  const q = new URLSearchParams({ limit: String(limit) });
  if (automation) q.set("automation", automation);
  const res = await requestJson<{ automations?: AutomationType[]; runs?: AutomationRunHistoryEntry[] }>(
    OMS_URL,
    `/api/v1/ontologies/${enc(cfg.ontology)}/automations/runs?${q.toString()}`,
    cfg,
  );
  return { automations: res.automations ?? [], runs: res.runs ?? [] };
}

export function dryRunAutomation(cfg: SessionConfig, name: string): Promise<AutomationDryRunResult> {
  return requestJson<AutomationDryRunResult>(
    OMS_URL,
    `/api/v1/ontologies/${enc(cfg.ontology)}/automations/${enc(name)}/dry-run`,
    cfg,
    { method: "POST" },
  );
}

export async function listAutomationDLQ(cfg: SessionConfig, status?: string): Promise<AutomationDeadLetterEntry[]> {
  const qs = status ? `?status=${enc(status)}` : "";
  const res = await requestJson<{ entries?: AutomationDeadLetterEntry[] }>(
    OMS_URL,
    `/api/v1/ontologies/${enc(cfg.ontology)}/automations/dlq${qs}`,
    cfg,
  );
  return res.entries ?? [];
}

export interface AutomationReplay {
  replayed: boolean;
  actionRid?: string;
  error?: string;
  /** PENDING_APPROVAL: the action waits for the approval request and has changed nothing yet. */
  status?: string;
  approvalId?: string;
}

export function replayAutomationDLQ(cfg: SessionConfig, id: string): Promise<AutomationReplay> {
  return requestJson<AutomationReplay>(
    OMS_URL,
    `/api/v1/ontologies/${enc(cfg.ontology)}/automations/dlq/${enc(id)}/replay`,
    cfg,
    { method: "POST" },
  );
}

export function discardAutomationDLQ(cfg: SessionConfig, id: string): Promise<{ discarded: boolean }> {
  return requestJson<{ discarded: boolean }>(
    OMS_URL,
    `/api/v1/ontologies/${enc(cfg.ontology)}/automations/dlq/${enc(id)}/discard`,
    cfg,
    { method: "POST" },
  );
}

// ---------- Secrets Vault, Egress Policy & Restricted View ABAC Simulator ----------

export async function listSecrets(cfg: SessionConfig): Promise<{ enabled: boolean; secrets: SecretMeta[] }> {
  const res = await requestJson<{ enabled?: boolean; secrets?: SecretMeta[] }>(OMS_URL, "/api/v1/secrets", cfg);
  return { enabled: Boolean(res.enabled), secrets: res.secrets ?? [] };
}

export function upsertSecret(
  cfg: SessionConfig,
  name: string,
  payload: { value: string; scope?: string; description?: string },
): Promise<SecretMeta> {
  return requestJson<SecretMeta>(OMS_URL, `/api/v1/secrets/${enc(name)}`, cfg, {
    method: "PUT",
    body: { name, ...payload },
  });
}

export function deleteSecret(cfg: SessionConfig, name: string): Promise<{ deleted: string }> {
  return requestJson<{ deleted: string }>(OMS_URL, `/api/v1/secrets/${enc(name)}`, cfg, {
    method: "DELETE",
  });
}

export async function listSecretAudit(cfg: SessionConfig, limit = 80): Promise<SecretAuditEntry[]> {
  const res = await requestJson<{ audit?: SecretAuditEntry[] }>(OMS_URL, `/api/v1/secrets/audit?limit=${limit}`, cfg);
  return res.audit ?? [];
}

export function getEgressPolicy(cfg: SessionConfig): Promise<EgressPolicy> {
  return requestJson<EgressPolicy>(OMS_URL, "/api/v1/security/egress", cfg);
}

export function updateEgressPolicy(cfg: SessionConfig, policy: EgressPolicy): Promise<EgressPolicy> {
  return requestJson<EgressPolicy>(OMS_URL, "/api/v1/security/egress", cfg, {
    method: "PUT",
    body: policy,
  });
}

export function checkEgressUrl(cfg: SessionConfig, url: string): Promise<EgressCheckResult> {
  return requestJson<EgressCheckResult>(OMS_URL, "/api/v1/security/egress/check", cfg, {
    method: "POST",
    body: { url },
  });
}

export function simulateRestrictedView(
  cfg: SessionConfig,
  payload: {
    objectType: string;
    actor: {
      id: string;
      orgId?: string;
      email?: string;
      department?: string;
      groups?: string[];
      roles?: string[];
      attributes?: Record<string, unknown>;
    };
    customPolicy?: RestrictedViewPolicy;
    limit?: number;
  },
): Promise<RestrictedViewSimulateResult> {
  return requestJson<RestrictedViewSimulateResult>(
    QUERY_URL,
    `/api/v1/ontologies/${enc(cfg.ontology)}/restricted-views/simulate`,
    cfg,
    {
      method: "POST",
      body: payload,
    },
  );
}

// ---------- Media Sets & PgVector Document RAG ----------

export async function listMediaSets(cfg: SessionConfig): Promise<MediaSet[]> {
  const res = await requestJson<{ mediaSets?: MediaSet[] }>(
    QUERY_URL,
    `/api/v1/ontologies/${enc(cfg.ontology)}/media-sets`,
    cfg,
  );
  return res.mediaSets ?? [];
}

export function createMediaSet(
  cfg: SessionConfig,
  payload: {
    apiName: string;
    displayName?: string;
    description?: string;
    markings?: string[];
    s3Watch?: import("./types").MediaS3WatchConfig;
    redactionPolicy?: import("./types").MediaRedactionPolicy;
  },
): Promise<MediaSet> {
  return requestJson<MediaSet>(QUERY_URL, `/api/v1/ontologies/${enc(cfg.ontology)}/media-sets`, cfg, {
    method: "POST",
    body: payload,
  });
}

export function updateMediaSetPolicy(
  cfg: SessionConfig,
  mediaSetId: string,
  payload: {
    displayName?: string;
    description?: string;
    s3Watch?: import("./types").MediaS3WatchConfig;
    clearS3Watch?: boolean;
    redactionPolicy?: import("./types").MediaRedactionPolicy;
    clearRedactionPolicy?: boolean;
  },
): Promise<MediaSet> {
  return requestJson<MediaSet>(
    QUERY_URL,
    `/api/v1/ontologies/${enc(cfg.ontology)}/media-sets/${enc(mediaSetId)}`,
    cfg,
    { method: "PUT", body: payload },
  );
}

export async function listMediaS3WatchCursors(
  cfg: SessionConfig,
  mediaSetId: string,
  limit = 100,
): Promise<import("./types").MediaS3WatchCursor[]> {
  const res = await requestJson<{ cursors?: import("./types").MediaS3WatchCursor[] }>(
    QUERY_URL,
    `/api/v1/ontologies/${enc(cfg.ontology)}/media-sets/${enc(mediaSetId)}/s3-watch/cursors?limit=${limit}`,
    cfg,
  );
  return res.cursors ?? [];
}

export function syncMediaS3Watch(
  cfg: SessionConfig,
  mediaSetId: string,
): Promise<import("./types").MediaS3WatchSyncResult> {
  return requestJson<import("./types").MediaS3WatchSyncResult>(
    QUERY_URL,
    `/api/v1/ontologies/${enc(cfg.ontology)}/media-sets/${enc(mediaSetId)}/s3-watch/sync`,
    cfg,
    { method: "POST", body: {} },
  );
}

export function deleteMediaSet(cfg: SessionConfig, mediaSetId: string): Promise<{ deleted: string }> {
  return requestJson<{ deleted: string }>(
    QUERY_URL,
    `/api/v1/ontologies/${enc(cfg.ontology)}/media-sets/${enc(mediaSetId)}`,
    cfg,
    { method: "DELETE" },
  );
}

export async function listMediaDocuments(
  cfg: SessionConfig,
  mediaSetId: string,
  objectType?: string,
  objectPk?: string,
): Promise<MediaDocument[]> {
  const q = new URLSearchParams();
  if (objectType) q.set("objectType", objectType);
  if (objectPk) q.set("objectPk", objectPk);
  const qs = q.toString() ? `?${q.toString()}` : "";
  const res = await requestJson<{ documents?: MediaDocument[] }>(
    QUERY_URL,
    `/api/v1/ontologies/${enc(cfg.ontology)}/media-sets/${enc(mediaSetId)}/documents${qs}`,
    cfg,
  );
  return res.documents ?? [];
}

export async function uploadMediaFile(
  cfg: SessionConfig,
  mediaSetId: string,
  file: File,
  opts?: {
    logicalDocKey?: string;
    changeSummary?: string;
    objectType?: string;
    objectPk?: string;
    markings?: string[];
    embeddingMode?: string;
  },
): Promise<MediaDocument> {
  const form = new FormData();
  form.append("file", file);
  if (opts?.logicalDocKey) form.append("logicalDocKey", opts.logicalDocKey);
  if (opts?.changeSummary) form.append("changeSummary", opts.changeSummary);
  if (opts?.objectType) form.append("objectType", opts.objectType);
  if (opts?.objectPk) form.append("objectPk", opts.objectPk);
  if (opts?.markings && opts.markings.length > 0) form.append("markings", opts.markings.join(","));
  if (opts?.embeddingMode) form.append("embeddingMode", opts.embeddingMode);

  const extra: Record<string, string> = {};
  if (opts?.embeddingMode) extra["X-Embedding-Mode"] = opts.embeddingMode;
  const headers = buildHeaders(cfg, false, extra);
  delete headers["Content-Type"];

  const res = await authorizedFetch(
    `${QUERY_URL}/api/v1/ontologies/${enc(cfg.ontology)}/media-sets/${enc(mediaSetId)}/documents`,
    { method: "POST", headers, body: form },
  );
  const text = await res.text();
  let parsed: unknown = {};
  try {
    parsed = text ? JSON.parse(text) : {};
  } catch {
    parsed = { message: text };
  }
  if (!res.ok) {
    const obj = parsed as { errorCode?: string; message?: string; details?: Record<string, unknown> };
    throw new ApiError(res.status, obj.errorCode || `HTTP_${res.status}`, obj.message || text || res.statusText, obj.details);
  }
  return parsed as MediaDocument;
}

export function ingestMediaText(
  cfg: SessionConfig,
  mediaSetId: string,
  payload: {
    filename: string;
    logicalDocKey?: string;
    changeSummary?: string;
    textContent: string;
    objectType?: string;
    objectPk?: string;
    markings?: string[];
    embeddingMode?: string;
  },
): Promise<MediaDocument> {
  const headers: Record<string, string> = {};
  if (payload.embeddingMode) headers["X-Embedding-Mode"] = payload.embeddingMode;
  return requestJson<MediaDocument>(
    QUERY_URL,
    `/api/v1/ontologies/${enc(cfg.ontology)}/media-sets/${enc(mediaSetId)}/documents`,
    cfg,
    { method: "POST", headers, body: payload },
  );
}

export async function fetchMediaDocumentContent(
  cfg: SessionConfig,
  mediaSetId: string,
  docId: string,
): Promise<{ blobUrl: string; contentType: string; text?: string }> {
  const headers = buildHeaders(cfg, false);
  const res = await authorizedFetch(
    `${QUERY_URL}/api/v1/ontologies/${enc(cfg.ontology)}/media-sets/${enc(mediaSetId)}/documents/${enc(docId)}/content`,
    { method: "GET", headers },
  );
  if (!res.ok) {
    const msg = await res.text();
    throw new ApiError(res.status, `HTTP_${res.status}`, msg || res.statusText);
  }
  const contentType = res.headers.get("Content-Type") || "application/octet-stream";
  const blob = await res.blob();
  const blobUrl = URL.createObjectURL(blob);
  let text: string | undefined;
  if (
    contentType.startsWith("text/") ||
    contentType.includes("json") ||
    contentType.includes("yaml") ||
    contentType.includes("markdown")
  ) {
    text = await blob.text();
  }
  return { blobUrl, contentType, text };
}

export async function listMediaDocumentVersions(
  cfg: SessionConfig,
  mediaSetId: string,
  docId: string,
): Promise<MediaDocumentVersion[]> {
  const res = await requestJson<{ versions?: MediaDocumentVersion[] }>(
    QUERY_URL,
    `/api/v1/ontologies/${enc(cfg.ontology)}/media-sets/${enc(mediaSetId)}/documents/${enc(docId)}/versions`,
    cfg,
  );
  return res.versions ?? [];
}

export function diffMediaDocumentVersions(
  cfg: SessionConfig,
  mediaSetId: string,
  docId: string,
  fromVer?: number,
  toVer?: number,
): Promise<MediaDocumentDiffResult> {
  const q = new URLSearchParams();
  if (fromVer && fromVer > 0) q.set("from", String(fromVer));
  if (toVer && toVer > 0) q.set("to", String(toVer));
  const qs = q.toString() ? `?${q.toString()}` : "";
  return requestJson<MediaDocumentDiffResult>(
    QUERY_URL,
    `/api/v1/ontologies/${enc(cfg.ontology)}/media-sets/${enc(mediaSetId)}/documents/${enc(docId)}/diff${qs}`,
    cfg,
  );
}

export function extractMediaDraft(
  cfg: SessionConfig,
  payload: {
    mediaSetId?: string;
    documentId: string;
    targetObjectType?: string;
    targetActionType: string;
    extractionMode?: "SINGLE" | "SUBGRAPH";
    subgraphBlueprint?: SubgraphBlueprint;
    providerMode?: "live" | "replay";
    model?: string;
    instructions?: string;
  },
): Promise<MediaExtractionDraft> {
  const headers: Record<string, string> = {};
  if (payload.providerMode) headers["X-AI-Provider-Mode"] = payload.providerMode;
  return requestJson<MediaExtractionDraft>(
    QUERY_URL,
    `/api/v1/ontologies/${enc(cfg.ontology)}/media-sets/extract`,
    cfg,
    { method: "POST", headers, body: payload },
  );
}

export async function listMediaDrafts(
  cfg: SessionConfig,
  opts: { mediaSetId?: string; documentId?: string; status?: string; limit?: number } = {},
): Promise<MediaExtractionDraft[]> {
  const q = new URLSearchParams();
  if (opts.mediaSetId) q.set("mediaSetId", opts.mediaSetId);
  if (opts.documentId) q.set("documentId", opts.documentId);
  if (opts.status) q.set("status", opts.status);
  if (opts.limit) q.set("limit", String(opts.limit));
  const qs = q.toString() ? `?${q.toString()}` : "";
  const res = await requestJson<{ drafts?: MediaExtractionDraft[] }>(
    QUERY_URL,
    `/api/v1/ontologies/${enc(cfg.ontology)}/media-sets/drafts${qs}`,
    cfg,
  );
  return res.drafts ?? [];
}

export function updateMediaDraft(
  cfg: SessionConfig,
  draftId: string,
  payload: {
    extractedFields?: Record<string, unknown>;
    subgraphPayload?: SubgraphExtractionPayload;
    targetActionType?: string;
    reviewNotes?: string;
    status?: "PENDING_REVIEW" | "REJECTED";
  },
): Promise<MediaExtractionDraft> {
  return requestJson<MediaExtractionDraft>(
    QUERY_URL,
    `/api/v1/ontologies/${enc(cfg.ontology)}/media-sets/drafts/${enc(draftId)}`,
    cfg,
    { method: "PATCH", body: payload },
  );
}

export function commitMediaDraft(
  cfg: SessionConfig,
  draftId: string,
  payload?: {
    parameters?: Record<string, unknown>;
    subgraphPayload?: SubgraphExtractionPayload;
    stageInScenario?: boolean;
    scenarioId?: string;
    scenarioName?: string;
    reviewNotes?: string;
  },
): Promise<MediaCommitDraftResult> {
  return requestJson<MediaCommitDraftResult>(
    QUERY_URL,
    `/api/v1/ontologies/${enc(cfg.ontology)}/media-sets/drafts/${enc(draftId)}/commit`,
    cfg,
    { method: "POST", body: payload ?? {} },
  );
}

export async function listMediaPipelines(cfg: SessionConfig, mediaSetId: string): Promise<MediaExtractionPipeline[]> {
  const res = await requestJson<{ pipelines?: MediaExtractionPipeline[] }>(
    QUERY_URL,
    `/api/v1/ontologies/${enc(cfg.ontology)}/media-sets/${enc(mediaSetId)}/pipelines`,
    cfg,
  );
  return res.pipelines ?? [];
}

export function createMediaPipeline(
  cfg: SessionConfig,
  mediaSetId: string,
  payload: MediaExtractionPipelineInput,
): Promise<MediaExtractionPipeline> {
  return requestJson<MediaExtractionPipeline>(
    QUERY_URL,
    `/api/v1/ontologies/${enc(cfg.ontology)}/media-sets/${enc(mediaSetId)}/pipelines`,
    cfg,
    { method: "POST", body: payload },
  );
}

export function updateMediaPipeline(
  cfg: SessionConfig,
  mediaSetId: string,
  pipelineId: string,
  payload: MediaExtractionPipelineInput,
): Promise<MediaExtractionPipeline> {
  return requestJson<MediaExtractionPipeline>(
    QUERY_URL,
    `/api/v1/ontologies/${enc(cfg.ontology)}/media-sets/${enc(mediaSetId)}/pipelines/${enc(pipelineId)}`,
    cfg,
    { method: "PUT", body: payload },
  );
}

export function deleteMediaPipeline(
  cfg: SessionConfig,
  mediaSetId: string,
  pipelineId: string,
): Promise<{ deleted: string }> {
  return requestJson<{ deleted: string }>(
    QUERY_URL,
    `/api/v1/ontologies/${enc(cfg.ontology)}/media-sets/${enc(mediaSetId)}/pipelines/${enc(pipelineId)}`,
    cfg,
    { method: "DELETE" },
  );
}

export function runMediaPipeline(
  cfg: SessionConfig,
  mediaSetId: string,
  pipelineId: string,
  payload: { documentId: string; providerMode?: "live" | "replay" },
): Promise<MediaPipelineRunResult> {
  const headers: Record<string, string> = {};
  if (payload.providerMode) {
    headers["X-AI-Provider-Mode"] = payload.providerMode;
  }
  return requestJson<MediaPipelineRunResult>(
    QUERY_URL,
    `/api/v1/ontologies/${enc(cfg.ontology)}/media-sets/${enc(mediaSetId)}/pipelines/${enc(pipelineId)}/run`,
    cfg,
    { method: "POST", headers, body: payload },
  );
}

// ---------- Media Extraction Golden Evals (MediaEval) ----------

export async function listMediaEvalSuites(
  cfg: SessionConfig,
  mediaSetId: string,
): Promise<MediaExtractionEvalSuite[]> {
  const res = await requestJson<{ suites?: MediaExtractionEvalSuite[] }>(
    QUERY_URL,
    `/api/v1/ontologies/${enc(cfg.ontology)}/media-sets/${enc(mediaSetId)}/evals/suites`,
    cfg,
  );
  return res.suites ?? [];
}

export function createMediaEvalSuite(
  cfg: SessionConfig,
  mediaSetId: string,
  payload: {
    name: string;
    description?: string;
    pipelineId?: string;
    extractionMode?: "SINGLE" | "SUBGRAPH";
    targetActionType: string;
    subgraphBlueprint?: SubgraphBlueprint;
    numericTolerance?: number;
    childMatchKeys?: Record<string, string[]>;
  },
): Promise<MediaExtractionEvalSuite> {
  return requestJson<MediaExtractionEvalSuite>(
    QUERY_URL,
    `/api/v1/ontologies/${enc(cfg.ontology)}/media-sets/${enc(mediaSetId)}/evals/suites`,
    cfg,
    { method: "POST", body: payload },
  );
}

export function deleteMediaEvalSuite(
  cfg: SessionConfig,
  mediaSetId: string,
  suiteId: string,
): Promise<{ deleted: boolean; id: string }> {
  return requestJson<{ deleted: boolean; id: string }>(
    QUERY_URL,
    `/api/v1/ontologies/${enc(cfg.ontology)}/media-sets/${enc(mediaSetId)}/evals/suites/${enc(suiteId)}`,
    cfg,
    { method: "DELETE" },
  );
}

export async function listMediaEvalCases(
  cfg: SessionConfig,
  mediaSetId: string,
  suiteId: string,
): Promise<MediaExtractionEvalCase[]> {
  const res = await requestJson<{ cases?: MediaExtractionEvalCase[] }>(
    QUERY_URL,
    `/api/v1/ontologies/${enc(cfg.ontology)}/media-sets/${enc(mediaSetId)}/evals/suites/${enc(suiteId)}/cases`,
    cfg,
  );
  return res.cases ?? [];
}

export function createMediaEvalCase(
  cfg: SessionConfig,
  mediaSetId: string,
  suiteId: string,
  payload: {
    documentId: string;
    name: string;
    expectedFields: Record<string, unknown>;
    expectedChildren?: Array<{ targetActionType?: string; fields: Record<string, unknown> }>;
    replayFixture?: Record<string, unknown>;
  },
): Promise<MediaExtractionEvalCase> {
  return requestJson<MediaExtractionEvalCase>(
    QUERY_URL,
    `/api/v1/ontologies/${enc(cfg.ontology)}/media-sets/${enc(mediaSetId)}/evals/suites/${enc(suiteId)}/cases`,
    cfg,
    { method: "POST", body: payload },
  );
}

export function deleteMediaEvalCase(
  cfg: SessionConfig,
  mediaSetId: string,
  suiteId: string,
  caseId: string,
): Promise<{ deleted: boolean; id: string }> {
  return requestJson<{ deleted: boolean; id: string }>(
    QUERY_URL,
    `/api/v1/ontologies/${enc(cfg.ontology)}/media-sets/${enc(mediaSetId)}/evals/suites/${enc(suiteId)}/cases/${enc(caseId)}`,
    cfg,
    { method: "DELETE" },
  );
}

export function runMediaEvalSuite(
  cfg: SessionConfig,
  mediaSetId: string,
  suiteId: string,
  payload: {
    pipelineId?: string;
    providerMode?: "live" | "replay";
    models?: string[];
    promptVariants?: Array<{ name: string; instructions?: string }>;
  },
): Promise<MediaExtractionEvalRun> {
  const headers: Record<string, string> = {};
  if (payload.providerMode) {
    headers["X-AI-Provider-Mode"] = payload.providerMode;
  }
  return requestJson<MediaExtractionEvalRun>(
    QUERY_URL,
    `/api/v1/ontologies/${enc(cfg.ontology)}/media-sets/${enc(mediaSetId)}/evals/suites/${enc(suiteId)}/run`,
    cfg,
    { method: "POST", headers, body: payload },
  );
}

export async function listMediaEvalRuns(
  cfg: SessionConfig,
  mediaSetId: string,
  opts: { suiteId?: string; limit?: number } = {},
): Promise<MediaExtractionEvalRun[]> {
  const qs = new URLSearchParams();
  if (opts.suiteId) qs.set("suiteId", opts.suiteId);
  if (opts.limit) qs.set("limit", String(opts.limit));
  const suffix = qs.toString() ? `?${qs.toString()}` : "";
  const res = await requestJson<{ runs?: MediaExtractionEvalRun[] }>(
    QUERY_URL,
    `/api/v1/ontologies/${enc(cfg.ontology)}/media-sets/${enc(mediaSetId)}/evals/runs${suffix}`,
    cfg,
  );
  return res.runs ?? [];
}

// ---------- Controlled Excel/CSV Bulk Import (Action Service) ----------

async function postBulkImportMultipart<T>(
  cfg: SessionConfig,
  path: string,
  file: File,
  opts: {
    actionType: string;
    sheet?: string;
    headerRow?: number;
    columnMapping?: Record<string, string>;
    defaults?: Record<string, unknown>;
    atomic?: boolean;
    chunkSize?: number;
  },
): Promise<T> {
  const fd = new FormData();
  fd.append("file", file, file.name);
  fd.append("actionType", opts.actionType);
  if (opts.sheet) fd.append("sheet", opts.sheet);
  if (opts.headerRow && opts.headerRow > 0) fd.append("headerRow", String(opts.headerRow));
  if (opts.columnMapping && Object.keys(opts.columnMapping).length > 0) {
    fd.append("columnMapping", JSON.stringify(opts.columnMapping));
  }
  if (opts.defaults && Object.keys(opts.defaults).length > 0) {
    fd.append("defaults", JSON.stringify(opts.defaults));
  }
  if (opts.atomic !== undefined) {
    fd.append("atomic", String(opts.atomic));
  }
  if (opts.chunkSize && opts.chunkSize > 0) {
    fd.append("chunkSize", String(opts.chunkSize));
  }
  const headers = buildHeaders(cfg, true);
  delete headers["Content-Type"];
  const res = await authorizedFetch(`${ACTION_URL}${path}`, {
    method: "POST",
    headers,
    body: fd,
  });
  const text = await res.text();
  let parsed: unknown = null;
  try {
    parsed = text ? JSON.parse(text) : null;
  } catch {
    parsed = null;
  }
  if (!res.ok) {
    const errObj = (parsed as { errorCode?: string; message?: string; details?: Record<string, unknown> } | null) || {};
    throw new ApiError(res.status, errObj.errorCode || `HTTP_${res.status}`, errObj.message || text || res.statusText, errObj.details);
  }
  return parsed as T;
}

export function previewBulkImport(
  cfg: SessionConfig,
  file: File,
  opts: {
    actionType: string;
    sheet?: string;
    headerRow?: number;
    columnMapping?: Record<string, string>;
    defaults?: Record<string, unknown>;
    async?: boolean;
  },
): Promise<BulkImportPreviewResponse> {
  const qs = opts.async ? "?async=true" : "";
  return postBulkImportMultipart<BulkImportPreviewResponse>(
    cfg,
    `/api/v1/ontologies/${enc(cfg.ontology)}/import/preview${qs}`,
    file,
    opts,
  );
}

export function createBulkImportJob(
  cfg: SessionConfig,
  actionType: string,
  file: File,
  opts: {
    sheet?: string;
    headerRow?: number;
    columnMapping?: Record<string, string>;
    defaults?: Record<string, unknown>;
    atomic?: boolean;
    chunkSize?: number;
  } = {},
): Promise<import("./types").ActionJob> {
  return postBulkImportMultipart<import("./types").ActionJob>(
    cfg,
    `/api/v1/ontologies/${enc(cfg.ontology)}/actions/${enc(actionType)}/import/jobs`,
    file,
    { ...opts, actionType },
  );
}

export function validateScenarioInvariants(
  cfg: SessionConfig,
  scenarioId: string,
): Promise<import("./types").ValidateScenarioInvariantsResult> {
  return requestJson<import("./types").ValidateScenarioInvariantsResult>(
    ACTION_URL,
    `/api/v1/ontologies/${enc(cfg.ontology)}/scenarios/${enc(scenarioId)}/validate-invariants`,
    cfg,
    { method: "POST", body: {} },
  );
}

export function getWorkshopActionCart(
  cfg: SessionConfig,
  appApiName: string,
  opts: { scenarioId?: string; cartId?: string } = {},
): Promise<import("./types").WorkshopCartResponse> {
  const qs = new URLSearchParams();
  if (opts.scenarioId !== undefined) qs.set("scenarioId", opts.scenarioId);
  if (opts.cartId) qs.set("cartId", opts.cartId);
  const q = qs.toString() ? `?${qs.toString()}` : "";
  return requestJson<import("./types").WorkshopCartResponse>(
    ACTION_URL,
    `/api/v1/ontologies/${enc(cfg.ontology)}/workshop-apps/${enc(appApiName)}/cart${q}`,
    cfg,
  );
}

export function saveWorkshopActionCart(
  cfg: SessionConfig,
  appApiName: string,
  payload: {
    cartId?: string;
    scenarioId?: string;
    items: import("./types").WorkshopCartItemRecord[];
    collaborators?: string[];
    expectedVersion?: number;
  },
): Promise<import("./types").WorkshopCartResponse> {
  return requestJson<import("./types").WorkshopCartResponse>(
    ACTION_URL,
    `/api/v1/ontologies/${enc(cfg.ontology)}/workshop-apps/${enc(appApiName)}/cart`,
    cfg,
    { method: "PUT", body: payload },
  );
}

export function deleteWorkshopActionCart(
  cfg: SessionConfig,
  appApiName: string,
  opts: { scenarioId?: string; cartId?: string } = {},
): Promise<{ cleared: boolean }> {
  const qs = new URLSearchParams();
  if (opts.scenarioId !== undefined) qs.set("scenarioId", opts.scenarioId);
  if (opts.cartId) qs.set("cartId", opts.cartId);
  const q = qs.toString() ? `?${qs.toString()}` : "";
  return requestJson<{ cleared: boolean }>(
    ACTION_URL,
    `/api/v1/ontologies/${enc(cfg.ontology)}/workshop-apps/${enc(appApiName)}/cart${q}`,
    cfg,
    { method: "DELETE" },
  );
}

export function submitWorkshopActionCart(
  cfg: SessionConfig,
  appApiName: string,
  payload: {
    cartId?: string;
    scenarioId?: string;
    expectedVersion?: number;
    targetScenarioId?: string;
    createScenarioName?: string;
    returnEdits?: boolean;
  } = {},
): Promise<{
  cartId: string;
  atomic: boolean;
  scenarioId?: string;
  total: number;
  succeeded: number;
  failed: number;
  results: Array<{ index: number; stepId?: string; actionType?: string; createdPrimaryKey?: string; result?: unknown; error?: unknown }>;
}> {
  return requestJson(
    ACTION_URL,
    `/api/v1/ontologies/${enc(cfg.ontology)}/workshop-apps/${enc(appApiName)}/cart/submit`,
    cfg,
    { method: "POST", body: payload },
  );
}

export function commitBulkImport(
  cfg: SessionConfig,
  file: File,
  opts: {
    actionType: string;
    sheet?: string;
    headerRow?: number;
    columnMapping?: Record<string, string>;
    defaults?: Record<string, unknown>;
    atomic?: boolean;
  },
): Promise<BulkImportCommitResponse> {
  return postBulkImportMultipart<BulkImportCommitResponse>(
    cfg,
    `/api/v1/ontologies/${enc(cfg.ontology)}/import/commit`,
    file,
    opts,
  );
}

// ---------- Object-Level Collaboration Comments & @Mentions (Query Service) ----------

export async function listObjectComments(
  cfg: SessionConfig,
  objectType: string,
  objectPk: string,
): Promise<ObjectComment[]> {
  const res = await requestJson<{ comments?: ObjectComment[] }>(
    QUERY_URL,
    `/api/v1/ontologies/${enc(cfg.ontology)}/objects/${enc(objectType)}/${enc(objectPk)}/comments`,
    cfg,
  );
  return res.comments ?? [];
}

export function createObjectComment(
  cfg: SessionConfig,
  objectType: string,
  objectPk: string,
  payload: { body: string; parentId?: string },
): Promise<ObjectCommentMutationResult> {
  return requestJson<ObjectCommentMutationResult>(
    QUERY_URL,
    `/api/v1/ontologies/${enc(cfg.ontology)}/objects/${enc(objectType)}/${enc(objectPk)}/comments`,
    cfg,
    { method: "POST", body: payload },
  );
}

export function updateObjectComment(
  cfg: SessionConfig,
  objectType: string,
  objectPk: string,
  commentId: string,
  payload: { body: string },
): Promise<ObjectCommentMutationResult> {
  return requestJson<ObjectCommentMutationResult>(
    QUERY_URL,
    `/api/v1/ontologies/${enc(cfg.ontology)}/objects/${enc(objectType)}/${enc(objectPk)}/comments/${enc(commentId)}`,
    cfg,
    { method: "PATCH", body: payload },
  );
}

export function deleteObjectComment(
  cfg: SessionConfig,
  objectType: string,
  objectPk: string,
  commentId: string,
): Promise<{ deleted: string }> {
  return requestJson<{ deleted: string }>(
    QUERY_URL,
    `/api/v1/ontologies/${enc(cfg.ontology)}/objects/${enc(objectType)}/${enc(objectPk)}/comments/${enc(commentId)}`,
    cfg,
    { method: "DELETE" },
  );
}

export async function listMediaChunks(
  cfg: SessionConfig,
  mediaSetId: string,
  docId: string,
): Promise<MediaChunk[]> {
  const res = await requestJson<{ chunks?: MediaChunk[] }>(
    QUERY_URL,
    `/api/v1/ontologies/${enc(cfg.ontology)}/media-sets/${enc(mediaSetId)}/documents/${enc(docId)}/chunks`,
    cfg,
  );
  return res.chunks ?? [];
}

export function deleteMediaDocument(
  cfg: SessionConfig,
  mediaSetId: string,
  docId: string,
): Promise<{ deleted: string }> {
  return requestJson<{ deleted: string }>(
    QUERY_URL,
    `/api/v1/ontologies/${enc(cfg.ontology)}/media-sets/${enc(mediaSetId)}/documents/${enc(docId)}`,
    cfg,
    { method: "DELETE" },
  );
}

export function searchMediaSets(
  cfg: SessionConfig,
  payload: {
    query: string;
    mediaSetId?: string;
    objectType?: string;
    objectPk?: string;
    mode?: "hybrid" | "semantic" | "keyword";
    embeddingMode?: "live" | "deterministic";
    topK?: number;
  },
): Promise<MediaSearchResponse> {
  const headers: Record<string, string> = {};
  if (payload.embeddingMode) headers["X-Embedding-Mode"] = payload.embeddingMode;
  return requestJson<MediaSearchResponse>(
    QUERY_URL,
    `/api/v1/ontologies/${enc(cfg.ontology)}/media-sets/search`,
    cfg,
    { method: "POST", headers, body: payload },
  );
}

// ---------- Domain Memory, Prompt A/B Eval & Autonomous Agent ----------

export async function listDomainMemories(
  cfg: SessionConfig,
  opts: {
    ontology?: string;
    objectType?: string;
    objectPk?: string;
    status?: string;
    includeExpired?: boolean;
    limit?: number;
  } = {},
): Promise<DomainMemory[]> {
  const qs = new URLSearchParams();
  if (opts.ontology ?? cfg.ontology) qs.set("ontology", opts.ontology ?? cfg.ontology);
  if (opts.objectType) qs.set("objectType", opts.objectType);
  if (opts.objectPk) qs.set("objectPk", opts.objectPk);
  if (opts.status) qs.set("status", opts.status);
  if (opts.includeExpired) qs.set("includeExpired", "true");
  if (opts.limit) qs.set("limit", String(opts.limit));
  const res = await requestJson<{ memories?: DomainMemory[] }>(
    AGENT_URL,
    `/api/v1/agent/domain-memory?${qs.toString()}`,
    cfg,
  );
  return res.memories ?? [];
}

export function createDomainMemory(
  cfg: SessionConfig,
  payload: {
    id?: string;
    ontology?: string;
    scope?: string;
    objectType?: string;
    objectPk?: string;
    title: string;
    content: string;
    tags?: string[];
    markings?: string[];
    verificationStatus?: "PROPOSED" | "VERIFIED";
    ttlDays?: number;
    expiresAt?: string;
    confidence?: number;
    embeddingMode?: "live" | "deterministic";
  },
): Promise<DomainMemory> {
  const headers: Record<string, string> = {};
  if (payload.embeddingMode) headers["X-Embedding-Mode"] = payload.embeddingMode;
  return requestJson<DomainMemory>(AGENT_URL, `/api/v1/agent/domain-memory`, cfg, {
    method: "POST",
    headers,
    body: { ...payload, ontology: payload.ontology ?? cfg.ontology },
  });
}

export async function searchDomainMemories(
  cfg: SessionConfig,
  payload: {
    query: string;
    ontology?: string;
    objectType?: string;
    objectPk?: string;
    topK?: number;
    embeddingMode?: "live" | "deterministic";
    includeProposed?: boolean;
  },
): Promise<DomainMemory[]> {
  const headers: Record<string, string> = {};
  if (payload.embeddingMode) headers["X-Embedding-Mode"] = payload.embeddingMode;
  const res = await requestJson<{ hits?: DomainMemory[] }>(AGENT_URL, `/api/v1/agent/domain-memory/search`, cfg, {
    method: "POST",
    headers,
    body: { ...payload, ontology: payload.ontology ?? cfg.ontology },
  });
  return res.hits ?? [];
}

export function verifyDomainMemory(
  cfg: SessionConfig,
  id: string,
  decision: "APPROVE" | "REJECT",
): Promise<DomainMemory> {
  return requestJson<DomainMemory>(AGENT_URL, `/api/v1/agent/domain-memory/${enc(id)}/verify`, cfg, {
    method: "POST",
    body: { decision },
  });
}

// ---------- Monotonic Marking-Inheriting Episodic Memory ----------

export async function listEpisodicMemories(
  cfg: SessionConfig,
  opts: {
    ontology?: string;
    anchorObjectType?: string;
    anchorObjectPk?: string;
    limit?: number;
  } = {},
): Promise<EpisodicMemory[]> {
  const qs = new URLSearchParams();
  if (opts.ontology ?? cfg.ontology) qs.set("ontology", opts.ontology ?? cfg.ontology);
  if (opts.anchorObjectType) qs.set("anchorObjectType", opts.anchorObjectType);
  if (opts.anchorObjectPk) qs.set("anchorObjectPk", opts.anchorObjectPk);
  if (opts.limit) qs.set("limit", String(opts.limit));
  const res = await requestJson<{ memories?: EpisodicMemory[] }>(
    AGENT_URL,
    `/api/v1/agent/episodic-memory?${qs.toString()}`,
    cfg,
  );
  return res.memories ?? [];
}

export function upsertEpisodicMemory(
  cfg: SessionConfig,
  payload: {
    ontology?: string;
    scope?: string;
    sourceSessionId?: string;
    anchorObjectType?: string;
    anchorObjectPk?: string;
    summary: string;
    content: string;
    tags?: string[];
    markings?: string[];
    importance?: number;
    ttlHours?: number;
  },
): Promise<EpisodicMemory> {
  return requestJson<EpisodicMemory>(AGENT_URL, `/api/v1/agent/episodic-memory`, cfg, {
    method: "POST",
    body: { ...payload, ontology: payload.ontology ?? cfg.ontology },
  });
}

export function updateEpisodicMemory(
  cfg: SessionConfig,
  id: string,
  payload: {
    summary?: string;
    content?: string;
    tags?: string[];
    markings?: string[];
    importance?: number;
    ttlHours?: number;
  },
): Promise<EpisodicMemory> {
  return requestJson<EpisodicMemory>(AGENT_URL, `/api/v1/agent/episodic-memory/${enc(id)}`, cfg, {
    method: "PUT",
    body: payload,
  });
}

export function eraseEpisodicMemory(
  cfg: SessionConfig,
  id: string,
  justification: string,
): Promise<{ deleted: boolean; id: string; physicalErase?: boolean }> {
  return requestJson<{ deleted: boolean; id: string; physicalErase?: boolean }>(
    AGENT_URL,
    `/api/v1/agent/episodic-memory/${enc(id)}?physicalErase=true`,
    cfg,
    {
      method: "DELETE",
      headers: { "X-Justification": justification },
    },
  );
}

export function eraseDomainMemory(
  cfg: SessionConfig,
  id: string,
  justification: string,
): Promise<ErasureReceipt> {
  return requestJson<ErasureReceipt>(AGENT_URL, `/api/v1/agent/domain-memory/${enc(id)}/erase`, cfg, {
    method: "DELETE",
    headers: { "X-Justification": `uri:${encodeURIComponent(justification)}` },
    body: { justification },
  });
}

export function deleteDomainMemory(cfg: SessionConfig, id: string): Promise<{ deleted: string }> {
  return requestJson<{ deleted: string }>(AGENT_URL, `/api/v1/agent/domain-memory/${enc(id)}`, cfg, {
    method: "DELETE",
  });
}

export async function listPromptVersions(
  cfg: SessionConfig,
  opts: { ontology?: string; functionName?: string } = {},
): Promise<PromptVersion[]> {
  const qs = new URLSearchParams();
  if (opts.ontology ?? cfg.ontology) qs.set("ontology", opts.ontology ?? cfg.ontology);
  if (opts.functionName) qs.set("functionName", opts.functionName);
  const res = await requestJson<{ prompts?: PromptVersion[] }>(
    AGENT_URL,
    `/api/v1/agent/prompts?${qs.toString()}`,
    cfg,
  );
  return res.prompts ?? [];
}

export function upsertPromptVersion(
  cfg: SessionConfig,
  payload: {
    id?: string;
    ontology?: string;
    functionName: string;
    versionTag: string;
    description?: string;
    systemPrompt?: string;
    promptTemplate: string;
    model?: string;
    temperature?: number;
    isActive?: boolean;
  },
): Promise<PromptVersion> {
  return requestJson<PromptVersion>(AGENT_URL, `/api/v1/agent/prompts`, cfg, {
    method: "POST",
    body: { ...payload, ontology: payload.ontology ?? cfg.ontology },
  });
}

export function activatePromptVersion(cfg: SessionConfig, id: string): Promise<PromptVersion> {
  return requestJson<PromptVersion>(AGENT_URL, `/api/v1/agent/prompts/${enc(id)}/activate`, cfg, {
    method: "POST",
    body: {},
  });
}

export function deletePromptVersion(cfg: SessionConfig, id: string): Promise<{ deleted: string }> {
  return requestJson<{ deleted: string }>(AGENT_URL, `/api/v1/agent/prompts/${enc(id)}`, cfg, {
    method: "DELETE",
  });
}

export function comparePromptVersions(
  cfg: SessionConfig,
  payload: {
    suiteId?: string;
    suiteName?: string;
    ontology?: string;
    promptAId?: string;
    promptBId?: string;
    promptA?: Partial<PromptVersion>;
    promptB?: Partial<PromptVersion>;
    providerMode?: "replay" | "live";
    model?: string;
  },
): Promise<PromptABCompareResult> {
  return requestJson<PromptABCompareResult>(AGENT_URL, `/api/v1/agent/prompts/compare`, cfg, {
    method: "POST",
    body: { ...payload, ontology: payload.ontology ?? cfg.ontology },
  });
}

export function runAutonomousTask(
  cfg: SessionConfig,
  payload: {
    ontology?: string;
    automationName: string;
    triggerKind?: string;
    objectType?: string;
    objectPk?: string;
    guardrailMode: "READ_ONLY" | "APPROVAL_REQUIRED";
    prompt: string;
    maxTurns?: number;
    provider?: string;
    model?: string;
    saveMemory?: boolean;
  },
): Promise<AutonomousRun> {
  return requestJson<AutonomousRun>(AGENT_URL, `/api/v1/agent/autonomous/run`, cfg, {
    method: "POST",
    body: { ...payload, ontology: payload.ontology ?? cfg.ontology },
  });
}

export async function listAutonomousRuns(
  cfg: SessionConfig,
  opts: { ontology?: string; automation?: string; limit?: number } = {},
): Promise<{ runs: AutonomousRun[]; ownOnly: boolean }> {
  const qs = new URLSearchParams();
  if (opts.ontology ?? cfg.ontology) qs.set("ontology", opts.ontology ?? cfg.ontology);
  if (opts.automation) qs.set("automation", opts.automation);
  if (opts.limit) qs.set("limit", String(opts.limit));
  const res = await requestJson<{ runs?: AutonomousRun[]; ownOnly?: boolean }>(
    AGENT_URL,
    `/api/v1/agent/autonomous/runs?${qs.toString()}`,
    cfg,
  );
  return { runs: res.runs ?? [], ownOnly: res.ownOnly ?? false };
}

// ---------- Visual Multi-Source Pipeline Builder & Data Quality ----------

export async function listPipelineDefs(cfg: SessionConfig): Promise<PipelineDefinition[]> {
  const res = await requestJson<{ pipelines?: PipelineDefinition[] }>(
    OMS_URL,
    `/api/v1/ontologies/${enc(cfg.ontology)}/pipelines`,
    cfg,
  );
  return res.pipelines ?? [];
}

export function upsertPipelineDef(
  cfg: SessionConfig,
  def: Omit<PipelineDefinition, "id" | "ontology"> & { id?: string; ontology?: string },
): Promise<PipelineDefinition> {
  return requestJson<PipelineDefinition>(OMS_URL, `/api/v1/ontologies/${enc(cfg.ontology)}/pipelines`, cfg, {
    method: "POST",
    body: { ...def, ontology: def.ontology ?? cfg.ontology },
  });
}

export function deletePipelineDef(cfg: SessionConfig, id: string): Promise<{ deleted: string }> {
  return requestJson<{ deleted: string }>(
    OMS_URL,
    `/api/v1/ontologies/${enc(cfg.ontology)}/pipelines/${enc(id)}`,
    cfg,
    { method: "DELETE" },
  );
}

export function previewPipelineDAG(
  cfg: SessionConfig,
  id: string,
  draft?: PipelineDefinition,
): Promise<PipelinePreviewResult> {
  return requestJson<PipelinePreviewResult>(
    OMS_URL,
    `/api/v1/ontologies/${enc(cfg.ontology)}/pipelines/${enc(id)}/preview`,
    cfg,
    { method: "POST", body: draft },
  );
}

export function runPipelineDAG(cfg: SessionConfig, id: string): Promise<PipelineRunRecord> {
  return requestJson<PipelineRunRecord>(
    OMS_URL,
    `/api/v1/ontologies/${enc(cfg.ontology)}/pipelines/${enc(id)}/run`,
    cfg,
    { method: "POST", body: {} },
  );
}

export async function listPipelineDAGRuns(
  cfg: SessionConfig,
  id: string,
  limit = 30,
): Promise<PipelineRunRecord[]> {
  const res = await requestJson<{ runs?: PipelineRunRecord[] }>(
    OMS_URL,
    `/api/v1/ontologies/${enc(cfg.ontology)}/pipelines/${enc(id)}/runs?limit=${limit}`,
    cfg,
  );
  return res.runs ?? [];
}

export function getPipelineDAGRun(cfg: SessionConfig, runId: string): Promise<PipelineRunRecord> {
  return requestJson<PipelineRunRecord>(
    OMS_URL,
    `/api/v1/ontologies/${enc(cfg.ontology)}/pipelines/runs/${enc(runId)}`,
    cfg,
  );
}

export async function listPipelineDAGRunOutputs(
  cfg: SessionConfig,
  runId: string,
): Promise<PipelineRunOutputRecord[]> {
  const res = await requestJson<{ runId?: string; outputs?: PipelineRunOutputRecord[] }>(
    OMS_URL,
    `/api/v1/ontologies/${enc(cfg.ontology)}/pipelines/runs/${enc(runId)}/outputs`,
    cfg,
  );
  return res.outputs ?? [];
}

export function cancelPipelineDAGRun(cfg: SessionConfig, runId: string): Promise<PipelineRunRecord> {
  return requestJson<PipelineRunRecord>(
    OMS_URL,
    `/api/v1/ontologies/${enc(cfg.ontology)}/pipelines/runs/${enc(runId)}/cancel`,
    cfg,
    { method: "POST", body: {} },
  );
}

// ---------- Apache Iceberg Managed Datasets ----------

export async function listDatasets(cfg: SessionConfig): Promise<DatasetRecord[]> {
  const res = await requestJson<{ datasets?: DatasetRecord[] }>(
    OMS_URL,
    `/api/v1/ontologies/${enc(cfg.ontology)}/datasets`,
    cfg,
  );
  return res.datasets ?? [];
}

export function createDataset(
  cfg: SessionConfig,
  body: {
    name: string;
    displayName?: string;
    description?: string;
    defaultBranch?: string;
    markings?: string[];
    schemaEvolutionPolicy?: "STRICT" | "ADD_COLUMNS";
    schema?: DatasetSchemaField[];
  },
): Promise<DatasetRecord> {
  return requestJson<DatasetRecord>(OMS_URL, `/api/v1/ontologies/${enc(cfg.ontology)}/datasets`, cfg, {
    method: "POST",
    body,
  });
}

export function getDatasetDetail(cfg: SessionConfig, name: string): Promise<DatasetDetailResponse> {
  return requestJson<DatasetDetailResponse>(
    OMS_URL,
    `/api/v1/ontologies/${enc(cfg.ontology)}/datasets/${enc(name)}`,
    cfg,
  );
}

export function deleteDataset(cfg: SessionConfig, name: string): Promise<{ deleted: string }> {
  return requestJson<{ deleted: string }>(
    OMS_URL,
    `/api/v1/ontologies/${enc(cfg.ontology)}/datasets/${enc(name)}`,
    cfg,
    { method: "DELETE" },
  );
}

export async function listDatasetSnapshots(
  cfg: SessionConfig,
  name: string,
): Promise<{ currentSnapshotId: string; snapshots: DatasetSnapshot[] }> {
  const res = await requestJson<{ currentSnapshotId?: string; snapshots?: DatasetSnapshot[] }>(
    OMS_URL,
    `/api/v1/ontologies/${enc(cfg.ontology)}/datasets/${enc(name)}/snapshots`,
    cfg,
  );
  return { currentSnapshotId: res.currentSnapshotId ?? "0", snapshots: res.snapshots ?? [] };
}

export function previewDataset(
  cfg: SessionConfig,
  name: string,
  opts: { branch?: string; snapshotId?: string; limit?: number } = {},
): Promise<DatasetPreviewResult> {
  const qs = new URLSearchParams();
  if (opts.branch) qs.set("branch", opts.branch);
  if (opts.snapshotId) qs.set("snapshotId", opts.snapshotId);
  if (opts.limit) qs.set("limit", String(opts.limit));
  const q = qs.toString() ? `?${qs.toString()}` : "";
  return requestJson<DatasetPreviewResult>(
    OMS_URL,
    `/api/v1/ontologies/${enc(cfg.ontology)}/datasets/${enc(name)}/preview${q}`,
    cfg,
  );
}

export function createDatasetBranch(
  cfg: SessionConfig,
  name: string,
  body: { branch: string; snapshotId?: string },
): Promise<DatasetBranch> {
  return requestJson<DatasetBranch>(
    OMS_URL,
    `/api/v1/ontologies/${enc(cfg.ontology)}/datasets/${enc(name)}/branches`,
    cfg,
    { method: "POST", body },
  );
}

// ---------- Ontology -> Iceberg Materializations, TTL Archiver & Push Ingest ----------

export async function listMaterializations(cfg: SessionConfig): Promise<MaterializationJob[]> {
  const res = await requestJson<{ materializations?: MaterializationJob[] }>(
    OMS_URL,
    `/api/v1/ontologies/${enc(cfg.ontology)}/materializations`,
    cfg,
  );
  return res.materializations ?? [];
}

export function upsertMaterialization(
  cfg: SessionConfig,
  body: {
    id?: string;
    objectType: string;
    datasetName: string;
    mode: "FULL" | "INCREMENTAL";
    scheduleCron?: string;
    includeSensitive?: boolean;
    includeSystemCols?: boolean;
    status?: "ACTIVE" | "PAUSED";
  },
): Promise<MaterializationJob> {
  const path = body.id
    ? `/api/v1/ontologies/${enc(cfg.ontology)}/materializations/${enc(body.id)}`
    : `/api/v1/ontologies/${enc(cfg.ontology)}/materializations`;
  return requestJson<MaterializationJob>(OMS_URL, path, cfg, {
    method: body.id ? "PUT" : "POST",
    body,
  });
}

export function deleteMaterialization(cfg: SessionConfig, jobId: string): Promise<{ deleted: string }> {
  return requestJson<{ deleted: string }>(
    OMS_URL,
    `/api/v1/ontologies/${enc(cfg.ontology)}/materializations/${enc(jobId)}`,
    cfg,
    { method: "DELETE" },
  );
}

export function runMaterialization(cfg: SessionConfig, jobId: string): Promise<MaterializationRun> {
  return requestJson<MaterializationRun>(
    OMS_URL,
    `/api/v1/ontologies/${enc(cfg.ontology)}/materializations/${enc(jobId)}/run`,
    cfg,
    { method: "POST", body: {} },
  );
}

export async function listMaterializationRuns(
  cfg: SessionConfig,
  opts: { objectType?: string; kind?: string; limit?: number } = {},
): Promise<MaterializationRun[]> {
  const qs = new URLSearchParams();
  if (opts.objectType) qs.set("objectType", opts.objectType);
  if (opts.kind) qs.set("kind", opts.kind);
  if (opts.limit) qs.set("limit", String(opts.limit));
  const q = qs.toString() ? `?${qs.toString()}` : "";
  const res = await requestJson<{ runs?: MaterializationRun[] }>(
    OMS_URL,
    `/api/v1/ontologies/${enc(cfg.ontology)}/materializations/runs${q}`,
    cfg,
  );
  return res.runs ?? [];
}

export function runObjectTypeTTLArchive(cfg: SessionConfig, objectType: string): Promise<MaterializationRun> {
  return requestJson<MaterializationRun>(
    OMS_URL,
    `/api/v1/ontologies/${enc(cfg.ontology)}/objectTypes/${enc(objectType)}/ttl-archive/run`,
    cfg,
    { method: "POST", body: {} },
  );
}

export async function listPushIngestReceipts(
  cfg: SessionConfig,
  opts: { objectType?: string; limit?: number } = {},
): Promise<PushIngestReceipt[]> {
  const qs = new URLSearchParams();
  if (opts.objectType) qs.set("objectType", opts.objectType);
  if (opts.limit) qs.set("limit", String(opts.limit));
  const q = qs.toString() ? `?${qs.toString()}` : "";
  const res = await requestJson<{ receipts?: PushIngestReceipt[] }>(
    OMS_URL,
    `/api/v1/ontologies/${enc(cfg.ontology)}/ingest/receipts${q}`,
    cfg,
  );
  return res.receipts ?? [];
}

export function mergeDatasetBranch(
  cfg: SessionConfig,
  name: string,
  fromBranch: string,
  targetBranch = "main",
): Promise<{ dataset: string; fromBranch: string; targetBranch: string; snapshotId: string; strategy: string }> {
  return requestJson(
    OMS_URL,
    `/api/v1/ontologies/${enc(cfg.ontology)}/datasets/${enc(name)}/branches/${enc(fromBranch)}/merge`,
    cfg,
    { method: "POST", body: { targetBranch } },
  );
}

export function rollbackDataset(
  cfg: SessionConfig,
  name: string,
  body: { snapshotId: string; targetBranch?: string },
): Promise<{ dataset: string; targetBranch: string; snapshotId: string }> {
  return requestJson(
    OMS_URL,
    `/api/v1/ontologies/${enc(cfg.ontology)}/datasets/${enc(name)}/rollback`,
    cfg,
    { method: "POST", body },
  );
}

export async function listPipelineQuarantine(
  cfg: SessionConfig,
  opts: { pipelineId?: string; status?: string; limit?: number } = {},
): Promise<PipelineQuarantineRow[]> {
  const qs = new URLSearchParams();
  if (opts.pipelineId) qs.set("pipelineId", opts.pipelineId);
  if (opts.status) qs.set("status", opts.status);
  if (opts.limit) qs.set("limit", String(opts.limit));
  const q = qs.toString() ? `?${qs.toString()}` : "";
  const res = await requestJson<{ rows?: PipelineQuarantineRow[] }>(
    OMS_URL,
    `/api/v1/ontologies/${enc(cfg.ontology)}/pipelines/quarantine${q}`,
    cfg,
  );
  return res.rows ?? [];
}

export async function listOntologyQuarantine(
  cfg: SessionConfig,
  opts: { source?: "all" | "indexer" | "pipeline"; objectType?: string; status?: string; limit?: number } = {},
): Promise<import("./types").QuarantineTriageListResponse> {
  const qs = new URLSearchParams();
  if (opts.source) qs.set("source", opts.source);
  if (opts.objectType) qs.set("objectType", opts.objectType);
  if (opts.status) qs.set("status", opts.status);
  if (opts.limit) qs.set("limit", String(opts.limit));
  const q = qs.toString() ? `?${qs.toString()}` : "";
  return requestJson<import("./types").QuarantineTriageListResponse>(
    OMS_URL,
    `/api/v1/ontologies/${enc(cfg.ontology)}/quarantine${q}`,
    cfg,
  );
}

export async function replayOntologyQuarantine(
  cfg: SessionConfig,
  id: string,
  body: { source?: "indexer" | "pipeline"; patch?: Record<string, unknown>; reason?: string },
): Promise<{ item: import("./types").QuarantineTriageItem }> {
  return requestJson<{ item: import("./types").QuarantineTriageItem }>(
    OMS_URL,
    `/api/v1/ontologies/${enc(cfg.ontology)}/quarantine/${enc(id)}/replay`,
    cfg,
    { method: "POST", body },
  );
}

export async function replayOntologyQuarantineBatch(
  cfg: SessionConfig,
  body: { items: Array<{ id: string; source?: "indexer" | "pipeline"; patch?: Record<string, unknown> }>; reason?: string },
): Promise<import("./types").QuarantineBatchReplayResponse> {
  return requestJson<import("./types").QuarantineBatchReplayResponse>(
    OMS_URL,
    `/api/v1/ontologies/${enc(cfg.ontology)}/quarantine/replay-batch`,
    cfg,
    { method: "POST", body },
  );
}

export async function discardOntologyQuarantine(
  cfg: SessionConfig,
  id: string,
  body: { source?: "indexer" | "pipeline"; reason: string },
): Promise<{ item: import("./types").QuarantineTriageItem }> {
  return requestJson<{ item: import("./types").QuarantineTriageItem }>(
    OMS_URL,
    `/api/v1/ontologies/${enc(cfg.ontology)}/quarantine/${enc(id)}/discard`,
    cfg,
    { method: "POST", body },
  );
}

export function replayPipelineQuarantine(
  cfg: SessionConfig,
  rowId: string,
  rowPayload: Record<string, unknown>,
): Promise<PipelineQuarantineRow> {
  return requestJson<PipelineQuarantineRow>(
    OMS_URL,
    `/api/v1/ontologies/${enc(cfg.ontology)}/pipelines/quarantine/${enc(rowId)}/replay`,
    cfg,
    { method: "POST", body: { rowPayload } },
  );
}

export function discardPipelineQuarantine(
  cfg: SessionConfig,
  rowId: string,
): Promise<PipelineQuarantineRow> {
  return requestJson<PipelineQuarantineRow>(
    OMS_URL,
    `/api/v1/ontologies/${enc(cfg.ontology)}/pipelines/quarantine/${enc(rowId)}/discard`,
    cfg,
    { method: "POST", body: {} },
  );
}

// ---------- Visual Agent Workflow DAG Orchestrator ----------

export async function listAgentWorkflows(cfg: SessionConfig): Promise<AgentWorkflowDef[]> {
  const res = await requestJson<{ workflows?: AgentWorkflowDef[] }>(
    AGENT_URL,
    `/api/v1/agent/workflows?ontology=${enc(cfg.ontology)}`,
    cfg,
  );
  return res.workflows ?? [];
}

export function upsertAgentWorkflow(cfg: SessionConfig, def: AgentWorkflowDef): Promise<AgentWorkflowDef> {
  return requestJson<AgentWorkflowDef>(AGENT_URL, `/api/v1/agent/workflows`, cfg, {
    method: "POST",
    body: { ...def, ontology: cfg.ontology },
  });
}

export function deleteAgentWorkflow(cfg: SessionConfig, id: string): Promise<{ deleted: string }> {
  return requestJson<{ deleted: string }>(AGENT_URL, `/api/v1/agent/workflows/${enc(id)}`, cfg, { method: "DELETE" });
}

export function runAgentWorkflow(
  cfg: SessionConfig,
  id: string,
  opts: { inputs?: Record<string, unknown>; providerMode: "live" | "replay" },
): Promise<AgentWorkflowRun> {
  const headers: Record<string, string> = { "X-AI-Provider-Mode": opts.providerMode };
  return requestJson<AgentWorkflowRun>(AGENT_URL, `/api/v1/agent/workflows/${enc(id)}/run`, cfg, {
    method: "POST",
    headers,
    body: { inputs: opts.inputs ?? {}, providerMode: opts.providerMode },
  });
}

export async function listAgentWorkflowRuns(
  cfg: SessionConfig,
  opts: { workflowId?: string; status?: string; mine?: boolean; limit?: number } = {},
): Promise<AgentWorkflowRun[]> {
  const qs = new URLSearchParams({ ontology: cfg.ontology });
  if (opts.workflowId) qs.set("workflowId", opts.workflowId);
  if (opts.status) qs.set("status", opts.status);
  if (opts.mine) qs.set("mine", "true");
  if (opts.limit) qs.set("limit", String(opts.limit));
  const res = await requestJson<{ runs?: AgentWorkflowRun[] }>(
    AGENT_URL,
    `/api/v1/agent/workflows/runs?${qs.toString()}`,
    cfg,
  );
  return res.runs ?? [];
}

export function resumeAgentWorkflowRun(
  cfg: SessionConfig,
  runId: string,
  payload: { decision: "APPROVE" | "REJECT"; comment?: string; overrides?: Record<string, unknown> },
): Promise<AgentWorkflowRun> {
  return requestJson<AgentWorkflowRun>(AGENT_URL, `/api/v1/agent/workflows/runs/${enc(runId)}/resume`, cfg, {
    method: "POST",
    body: payload,
  });
}

/** Goes on with a run that waits for the signed-in user, who started it. */
export function continueAgentWorkflowRun(cfg: SessionConfig, runId: string): Promise<AgentWorkflowRun> {
  return requestJson<AgentWorkflowRun>(AGENT_URL, `/api/v1/agent/workflows/runs/${enc(runId)}/continue`, cfg, { method: "POST" });
}

export function retryAgentWorkflowStep(
  cfg: SessionConfig,
  runId: string,
  payload: { nodeId?: string; inputOverrides?: Record<string, unknown> } = {},
): Promise<AgentWorkflowRun> {
  return requestJson<AgentWorkflowRun>(AGENT_URL, `/api/v1/agent/workflows/runs/${enc(runId)}/retry-step`, cfg, {
    method: "POST",
    body: payload,
  });
}

export function cancelAgentWorkflowRun(
  cfg: SessionConfig,
  runId: string,
  reason?: string,
): Promise<AgentWorkflowRun> {
  return requestJson<AgentWorkflowRun>(AGENT_URL, `/api/v1/agent/workflows/runs/${enc(runId)}/cancel`, cfg, {
    method: "POST",
    body: reason ? { reason } : {},
  });
}

// ---------- Versioned Agent Types, Guardrails & Online Evals ----------

import type {
  AgentType,
  LLMJudgeReplayFixture,
  OnlineEvalPolicy,
  OnlineEvalResult,
  OnlineEvalSummary,
  PromptInjectionProbeResult,
  SecurityEvent,
} from "./types";

export async function listAgentTypes(
  cfg: SessionConfig,
  version?: number,
): Promise<{ ontology: string; version: number; agentTypes: AgentType[] }> {
  const qs = new URLSearchParams({ ontology: cfg.ontology });
  if (version && version > 0) qs.set("version", String(version));
  const res = await requestJson<{ ontology?: string; version?: number; agentTypes?: AgentType[] }>(
    AGENT_URL,
    `/api/v1/agent/types?${qs.toString()}`,
    cfg,
  );
  return {
    ontology: res.ontology ?? cfg.ontology,
    version: res.version ?? 0,
    agentTypes: res.agentTypes ?? [],
  };
}

export async function getAgentType(
  cfg: SessionConfig,
  name: string,
  version?: number,
): Promise<{ ontology: string; version: number; agentType: AgentType }> {
  const qs = new URLSearchParams({ ontology: cfg.ontology });
  if (version && version > 0) qs.set("version", String(version));
  return requestJson<{ ontology: string; version: number; agentType: AgentType }>(
    AGENT_URL,
    `/api/v1/agent/types/${enc(name)}?${qs.toString()}`,
    cfg,
  );
}

export async function listSecurityEvents(
  cfg: SessionConfig,
  opts: { sessionId?: string; category?: string; severity?: string; limit?: number } = {},
): Promise<SecurityEvent[]> {
  const qs = new URLSearchParams({ ontology: cfg.ontology });
  if (opts.sessionId) qs.set("sessionId", opts.sessionId);
  if (opts.category) qs.set("category", opts.category);
  if (opts.severity) qs.set("severity", opts.severity);
  if (opts.limit) qs.set("limit", String(opts.limit));
  const res = await requestJson<{ events?: SecurityEvent[] }>(
    AGENT_URL,
    `/api/v1/agent/security/events?${qs.toString()}`,
    cfg,
  );
  return res.events ?? [];
}

export function probePromptInjection(
  cfg: SessionConfig,
  payload: { mode: "direct" | "indirect"; text: string; agentType?: string },
): Promise<PromptInjectionProbeResult> {
  return requestJson<PromptInjectionProbeResult>(AGENT_URL, `/api/v1/agent/security/probe`, cfg, {
    method: "POST",
    body: {
      ontology: cfg.ontology,
      mode: payload.mode,
      text: payload.text,
      agentType: payload.agentType || undefined,
    },
  });
}

export async function listOnlineEvalPolicies(cfg: SessionConfig): Promise<OnlineEvalPolicy[]> {
  const qs = new URLSearchParams({ ontology: cfg.ontology });
  const res = await requestJson<{ policies?: OnlineEvalPolicy[] }>(
    AGENT_URL,
    `/api/v1/agent/evals/online-policies?${qs.toString()}`,
    cfg,
  );
  return res.policies ?? [];
}

export function upsertOnlineEvalPolicy(
  cfg: SessionConfig,
  policy: Partial<OnlineEvalPolicy> & { name: string; targetKind: string; targetName: string },
): Promise<OnlineEvalPolicy> {
  const hasId = Boolean(policy.id);
  const path = hasId
    ? `/api/v1/agent/evals/online-policies/${enc(policy.id!)}`
    : `/api/v1/agent/evals/online-policies`;
  return requestJson<OnlineEvalPolicy>(AGENT_URL, path, cfg, {
    method: hasId ? "PUT" : "POST",
    body: { ...policy, ontology: policy.ontology ?? cfg.ontology },
  });
}

export function deleteOnlineEvalPolicy(cfg: SessionConfig, id: string): Promise<{ deleted: boolean; id: string }> {
  return requestJson<{ deleted: boolean; id: string }>(
    AGENT_URL,
    `/api/v1/agent/evals/online-policies/${enc(id)}`,
    cfg,
    { method: "DELETE" },
  );
}

export function sampleOnlineEvalNow(
  cfg: SessionConfig,
  policyId: string,
  payload: {
    sourceId?: string;
    inputPayload: unknown;
    outputPayload: unknown;
    replayFixture?: LLMJudgeReplayFixture;
  },
): Promise<OnlineEvalResult> {
  return requestJson<OnlineEvalResult>(
    AGENT_URL,
    `/api/v1/agent/evals/online-policies/${enc(policyId)}/sample-now`,
    cfg,
    { method: "POST", body: payload },
  );
}

export async function listOnlineEvalResults(
  cfg: SessionConfig,
  opts: { policyId?: string; targetKind?: string; targetName?: string; onlyFailed?: boolean; limit?: number } = {},
): Promise<{ results: OnlineEvalResult[]; summary: OnlineEvalSummary }> {
  const qs = new URLSearchParams({ ontology: cfg.ontology });
  if (opts.policyId) qs.set("policyId", opts.policyId);
  if (opts.targetKind) qs.set("targetKind", opts.targetKind);
  if (opts.targetName) qs.set("targetName", opts.targetName);
  if (opts.onlyFailed) qs.set("onlyFailed", "true");
  if (opts.limit) qs.set("limit", String(opts.limit));
  const res = await requestJson<{ results?: OnlineEvalResult[]; summary?: OnlineEvalSummary }>(
    AGENT_URL,
    `/api/v1/agent/evals/online-results?${qs.toString()}`,
    cfg,
  );
  return {
    results: res.results ?? [],
    summary: res.summary ?? {
      totalSamples: 0,
      passedSamples: 0,
      passRate: 0,
      avgScore: 0,
      totalCostCny: 0,
      alertTriggered: false,
    },
  };
}

// ---------- Enterprise Compliance Governance Center (Compass / Checkpoints / JIT / Export) ----------

export async function listCompassProjects(cfg: SessionConfig): Promise<CompassProject[]> {
  const res = await requestJson<{ projects?: CompassProject[] }>(OMS_URL, `/api/v1/projects`, cfg);
  return res.projects ?? [];
}

export function upsertCompassProject(
  cfg: SessionConfig,
  payload: Partial<CompassProject> & { slug: string; displayName: string },
): Promise<CompassProject> {
  return requestJson<CompassProject>(OMS_URL, `/api/v1/projects`, cfg, { method: "POST", body: payload });
}

export function updateCompassProject(
  cfg: SessionConfig,
  projectId: string,
  payload: Partial<CompassProject>,
): Promise<CompassProject> {
  return requestJson<CompassProject>(OMS_URL, `/api/v1/projects/${enc(projectId)}`, cfg, {
    method: "PUT",
    body: payload,
  });
}

export function searchGlobalCatalog(
  cfg: SessionConfig,
  query: string,
  opts?: { limit?: number; kinds?: string[] },
): Promise<CatalogSearchResponse> {
  const qs = new URLSearchParams();
  if (query.trim()) qs.set("q", query.trim());
  if (opts?.limit) qs.set("limit", String(opts.limit));
  if (opts?.kinds && opts.kinds.length > 0) qs.set("kinds", opts.kinds.join(","));
  const suffix = qs.toString() ? `?${qs.toString()}` : "";
  return requestJson<CatalogSearchResponse>(OMS_URL, `/api/v1/search/catalog${suffix}`, cfg);
}

export function getCompassProject(cfg: SessionConfig, projectId: string): Promise<CompassProject> {
  return requestJson<CompassProject>(OMS_URL, `/api/v1/projects/${enc(projectId)}`, cfg);
}

export function deleteCompassProject(cfg: SessionConfig, projectId: string): Promise<{ deleted: string }> {
  return requestJson<{ deleted: string }>(OMS_URL, `/api/v1/projects/${enc(projectId)}`, cfg, { method: "DELETE" });
}

export async function listTrashedCompassProjects(cfg: SessionConfig): Promise<CompassTrashListResponse> {
  const res = await requestJson<{ projects?: CompassProject[]; resources?: CompassProjectResource[] }>(
    OMS_URL,
    `/api/v1/projects/trash`,
    cfg,
  );
  return { projects: res.projects ?? [], resources: res.resources ?? [] };
}

export function trashCompassProject(
  cfg: SessionConfig,
  projectId: string,
): Promise<{ trashed: boolean; projectIds: string[]; purgeAfter: string }> {
  return requestJson<{ trashed: boolean; projectIds: string[]; purgeAfter: string }>(
    OMS_URL,
    `/api/v1/projects/${enc(projectId)}/trash`,
    cfg,
    { method: "POST" },
  );
}

export function restoreCompassProject(cfg: SessionConfig, projectId: string): Promise<CompassProject> {
  return requestJson<CompassProject>(OMS_URL, `/api/v1/projects/${enc(projectId)}/restore`, cfg, {
    method: "POST",
  });
}

export function purgeCompassProject(
  cfg: SessionConfig,
  projectId: string,
  justification: string,
): Promise<{ deleted: string; permanent: boolean }> {
  return requestJson<{ deleted: string; permanent: boolean }>(
    OMS_URL,
    `/api/v1/projects/${enc(projectId)}?permanent=true`,
    cfg,
    {
      method: "DELETE",
      headers: { "X-Justification": `uri:${encodeURIComponent(justification)}` },
    },
  );
}

export function trashCompassResource(
  cfg: SessionConfig,
  projectId: string,
  rowId: string,
): Promise<{ trashed: boolean; id: string; purgeAfter: string }> {
  return requestJson<{ trashed: boolean; id: string; purgeAfter: string }>(
    OMS_URL,
    `/api/v1/projects/${enc(projectId)}/resources/${enc(rowId)}/trash`,
    cfg,
    { method: "POST" },
  );
}

export function restoreCompassResource(
  cfg: SessionConfig,
  projectId: string,
  rowId: string,
): Promise<CompassProjectResource> {
  return requestJson<CompassProjectResource>(
    OMS_URL,
    `/api/v1/projects/${enc(projectId)}/resources/${enc(rowId)}/restore`,
    cfg,
    { method: "POST" },
  );
}

export function mountCompassResource(
  cfg: SessionConfig,
  projectId: string,
  payload: { resourceKind: string; ontology?: string; resourceId: string; displayName?: string },
): Promise<CompassProjectResource> {
  return requestJson<CompassProjectResource>(OMS_URL, `/api/v1/projects/${enc(projectId)}/resources`, cfg, {
    method: "POST",
    body: payload,
  });
}

export function unmountCompassResource(cfg: SessionConfig, projectId: string, rowId: string): Promise<{ deleted: string }> {
  return requestJson<{ deleted: string }>(
    OMS_URL,
    `/api/v1/projects/${enc(projectId)}/resources/${enc(rowId)}`,
    cfg,
    { method: "DELETE" },
  );
}

export async function listCheckpointPolicies(cfg: SessionConfig): Promise<CheckpointPolicy[]> {
  const res = await requestJson<{ policies?: CheckpointPolicy[] }>(
    IAM_URL,
    `/api/v1/iam/compliance/checkpoints/policies`,
    cfg,
  );
  return res.policies ?? [];
}

export function upsertCheckpointPolicy(cfg: SessionConfig, payload: Partial<CheckpointPolicy>): Promise<CheckpointPolicy> {
  return requestJson<CheckpointPolicy>(IAM_URL, `/api/v1/iam/compliance/checkpoints/policies`, cfg, {
    method: "POST",
    body: payload,
  });
}

export function deleteCheckpointPolicy(cfg: SessionConfig, id: string): Promise<{ deleted: string }> {
  return requestJson<{ deleted: string }>(IAM_URL, `/api/v1/iam/compliance/checkpoints/policies/${enc(id)}`, cfg, {
    method: "DELETE",
  });
}

export function verifyCheckpointJustification(
  cfg: SessionConfig,
  payload: { scopeKind: string; resourceType?: string; resourceId?: string; actionName?: string; justification: string },
): Promise<CheckpointEvent> {
  return requestJson<CheckpointEvent>(IAM_URL, `/api/v1/iam/compliance/checkpoints/verify`, cfg, {
    method: "POST",
    headers: { "X-Justification": payload.justification },
    body: payload,
  });
}

export async function listCheckpointEvents(
  cfg: SessionConfig,
  limit = 100,
): Promise<{ events: CheckpointEvent[]; chainVerified: boolean }> {
  const res = await requestJson<{ events?: CheckpointEvent[]; chainVerified?: boolean }>(
    IAM_URL,
    `/api/v1/iam/compliance/checkpoints/events?limit=${limit}`,
    cfg,
  );
  return { events: res.events ?? [], chainVerified: Boolean(res.chainVerified) };
}

export async function listJITElevations(cfg: SessionConfig, status?: string): Promise<JITElevation[]> {
  const qs = status ? `?status=${enc(status)}` : "";
  const res = await requestJson<{ elevations?: JITElevation[] }>(IAM_URL, `/api/v1/iam/compliance/jit${qs}`, cfg);
  return res.elevations ?? [];
}

export function createJITElevation(
  cfg: SessionConfig,
  payload: {
    targetRoles?: string[];
    targetClearance?: string;
    targetMarkings?: string[];
    durationMinutes: number;
    justification: string;
  },
): Promise<JITElevation> {
  return requestJson<JITElevation>(IAM_URL, `/api/v1/iam/compliance/jit`, cfg, {
    method: "POST",
    headers: { "X-Justification": payload.justification },
    body: payload,
  });
}

export function decideJITElevation(
  cfg: SessionConfig,
  id: string,
  decision: "APPROVE" | "REJECT",
  note?: string,
): Promise<JITElevation> {
  return requestJson<JITElevation>(IAM_URL, `/api/v1/iam/compliance/jit/${enc(id)}/decide`, cfg, {
    method: "POST",
    body: { decision, note: note ?? "" },
  });
}

export function revokeJITElevation(cfg: SessionConfig, id: string, note?: string): Promise<JITElevation> {
  return requestJson<JITElevation>(IAM_URL, `/api/v1/iam/compliance/jit/${enc(id)}/revoke`, cfg, {
    method: "POST",
    body: { note: note ?? "" },
  });
}

export async function exportComplianceBundleZIP(
  cfg: SessionConfig,
  payload: { from?: string; to?: string; justification: string },
): Promise<{ blob: Blob; filename: string; sha256: string; watermark: string; hashAlg: string; signatureAlg: string }> {
  const headers = buildHeaders(cfg, false, {
    "Content-Type": "application/json",
    "X-Justification": payload.justification,
  });
  const res = await authorizedFetch(`${IAM_URL}/api/v1/iam/compliance/export`, {
    method: "POST",
    headers,
    body: JSON.stringify(payload),
  });
  if (!res.ok) {
    const text = await res.text();
    let parsed: { errorCode?: string; message?: string } = {};
    try {
      parsed = JSON.parse(text);
    } catch {
      parsed = { message: text };
    }
    throw new ApiError(res.status, parsed.errorCode || `HTTP_${res.status}`, parsed.message || text || res.statusText);
  }
  const cd = res.headers.get("Content-Disposition") || "";
  const m = cd.match(/filename="?([^"]+)"?/i);
  const filename = m?.[1] || `compliance-audit-${Date.now()}.zip`;
  const sha256 = res.headers.get("X-Compliance-Bundle-SHA256") || "";
  const watermark = res.headers.get("X-Compliance-Watermark") || "";
  const hashAlg = res.headers.get("X-Compliance-Hash-Alg") || "SHA256";
  const signatureAlg = res.headers.get("X-Compliance-Signature-Alg") || "RS256";
  const blob = await res.blob();
  return { blob, filename, sha256, watermark, hashAlg, signatureAlg };
}

export async function listReadAudits(
  cfg: SessionConfig,
  params?: {
    ontology?: string;
    actor?: string;
    objectType?: string;
    operation?: string;
    outcome?: string;
    limit?: number;
  },
): Promise<{ events: ReadAuditEvent[]; chainVerified: boolean }> {
  const sp = new URLSearchParams();
  if (params?.ontology) sp.set("ontology", params.ontology);
  if (params?.actor) sp.set("actor", params.actor);
  if (params?.objectType) sp.set("objectType", params.objectType);
  if (params?.operation) sp.set("operation", params.operation);
  if (params?.outcome) sp.set("outcome", params.outcome);
  if (params?.limit) sp.set("limit", String(params.limit));
  const qs = sp.toString() ? `?${sp.toString()}` : "";
  const res = await requestJson<{ events?: ReadAuditEvent[]; chainVerified?: boolean }>(
    IAM_URL,
    `/api/v1/iam/compliance/read-audits${qs}`,
    cfg,
  );
  return { events: res.events ?? [], chainVerified: Boolean(res.chainVerified) };
}

export function getAuditIntegrity(cfg: SessionConfig): Promise<AuditIntegrityReport> {
  return requestJson<AuditIntegrityReport>(IAM_URL, `/api/v1/iam/compliance/integrity`, cfg);
}

export function getCryptoProfileBaseline(cfg: SessionConfig): Promise<CryptoProfileBaseline> {
  return requestJson<CryptoProfileBaseline>(IAM_URL, `/api/v1/iam/compliance/crypto-profile`, cfg);
}

export async function listAuditSIEMSinks(
  cfg: SessionConfig,
): Promise<{ sinks: AuditSIEMSink[]; supportedTables: string[] }> {
  const res = await requestJson<{ sinks?: AuditSIEMSink[]; supportedTables?: string[] }>(
    IAM_URL,
    `/api/v1/iam/compliance/siem-sinks`,
    cfg,
  );
  return { sinks: res.sinks ?? [], supportedTables: res.supportedTables ?? [] };
}

export function createAuditSIEMSink(
  cfg: SessionConfig,
  payload: UpsertAuditSIEMSinkRequest,
): Promise<AuditSIEMSink> {
  return requestJson<AuditSIEMSink>(IAM_URL, `/api/v1/iam/compliance/siem-sinks`, cfg, {
    method: "POST",
    body: payload,
  });
}

export function updateAuditSIEMSink(
  cfg: SessionConfig,
  id: string,
  payload: UpsertAuditSIEMSinkRequest,
): Promise<AuditSIEMSink> {
  return requestJson<AuditSIEMSink>(IAM_URL, `/api/v1/iam/compliance/siem-sinks/${encodeURIComponent(id)}`, cfg, {
    method: "PUT",
    body: payload,
  });
}

export function deleteAuditSIEMSink(cfg: SessionConfig, id: string): Promise<{ deleted: boolean; id: string }> {
  return requestJson<{ deleted: boolean; id: string }>(
    IAM_URL,
    `/api/v1/iam/compliance/siem-sinks/${encodeURIComponent(id)}`,
    cfg,
    { method: "DELETE" },
  );
}

export function testAuditSIEMSink(cfg: SessionConfig, id: string): Promise<AuditSIEMTestResult> {
  return requestJson<AuditSIEMTestResult>(
    IAM_URL,
    `/api/v1/iam/compliance/siem-sinks/${encodeURIComponent(id)}/test`,
    cfg,
    { method: "POST" },
  );
}

export function getAuditRetentionPolicy(cfg: SessionConfig): Promise<AuditRetentionPolicy> {
  return requestJson<AuditRetentionPolicy>(IAM_URL, `/api/v1/iam/compliance/retention`, cfg);
}

export function updateAuditRetentionPolicy(
  cfg: SessionConfig,
  payload: {
    retentionDays: number;
    readAuditMode: string;
    archiveS3Prefix?: string;
    autoArchiveEnabled?: boolean;
    archiveCron?: string;
    pruneAfterArchive?: boolean;
  },
): Promise<AuditRetentionPolicy> {
  return requestJson<AuditRetentionPolicy>(IAM_URL, `/api/v1/iam/compliance/retention`, cfg, {
    method: "PUT",
    body: payload,
  });
}

export async function listAuditArchiveReceipts(
  cfg: SessionConfig,
  opts?: { table?: string; status?: string; limit?: number },
): Promise<{ receipts: AuditArchiveReceipt[]; storageReady: boolean }> {
  const params = new URLSearchParams();
  if (opts?.table) params.set("table", opts.table);
  if (opts?.status) params.set("status", opts.status);
  if (opts?.limit) params.set("limit", String(opts.limit));
  const qs = params.toString() ? `?${params.toString()}` : "";
  const res = await requestJson<{ receipts?: AuditArchiveReceipt[]; storageReady?: boolean }>(
    IAM_URL,
    `/api/v1/iam/compliance/archive/receipts${qs}`,
    cfg,
  );
  return { receipts: res.receipts ?? [], storageReady: Boolean(res.storageReady) };
}

export function runAuditColdArchive(
  cfg: SessionConfig,
  payload: {
    tables?: string[];
    beforeDate?: string;
    prune?: boolean;
    dryRun?: boolean;
    justification?: string;
  },
): Promise<AuditArchiveRunSummary> {
  const headers: Record<string, string> = {};
  if (payload.justification) {
    headers["X-Justification"] = payload.justification;
  }
  return requestJson<AuditArchiveRunSummary>(IAM_URL, `/api/v1/iam/compliance/archive/run`, cfg, {
    method: "POST",
    headers,
    body: payload,
  });
}

export function getAuditArchiveDownloadUrl(
  cfg: SessionConfig,
  receiptId: string,
  kind: "parquet" | "manifest" = "parquet",
): Promise<AuditArchiveDownloadInfo> {
  return requestJson<AuditArchiveDownloadInfo>(
    IAM_URL,
    `/api/v1/iam/compliance/archive/receipts/${enc(receiptId)}/download?kind=${enc(kind)}`,
    cfg,
  );
}

export function listSCIMTokens(cfg: SessionConfig, orgId?: string): Promise<SCIMTokensResponse> {
  const qs = orgId ? `?orgId=${enc(orgId)}` : "";
  return requestJson<SCIMTokensResponse>(IAM_URL, `/api/v1/iam/scim/tokens${qs}`, cfg);
}

export function createSCIMToken(
  cfg: SessionConfig,
  payload: { orgId?: string; name: string; description?: string; expiresInDays?: number },
): Promise<SCIMCreateTokenResponse> {
  return requestJson<SCIMCreateTokenResponse>(IAM_URL, `/api/v1/iam/scim/tokens`, cfg, {
    method: "POST",
    body: payload,
  });
}

export function revokeSCIMToken(cfg: SessionConfig, id: string, orgId?: string): Promise<{ status: string; id: string }> {
  const qs = orgId ? `?orgId=${enc(orgId)}` : "";
  return requestJson<{ status: string; id: string }>(IAM_URL, `/api/v1/iam/scim/tokens/${enc(id)}${qs}`, cfg, {
    method: "DELETE",
  });
}

export function purgeExpiredAudits(
  cfg: SessionConfig,
  payload: { dryRun: boolean; justification?: string },
): Promise<PurgeResult> {
  const headers: Record<string, string> = {};
  if (payload.justification) {
    headers["X-Justification"] = payload.justification;
  }
  return requestJson<PurgeResult>(IAM_URL, `/api/v1/iam/compliance/retention/purge`, cfg, {
    method: "POST",
    headers,
    body: payload,
  });
}

export async function listErasureReceipts(cfg: SessionConfig, limit = 100): Promise<ErasureReceipt[]> {
  const res = await requestJson<{ receipts?: ErasureReceipt[] }>(
    IAM_URL,
    `/api/v1/iam/compliance/erasure/receipts?limit=${limit}`,
    cfg,
  );
  return res.receipts ?? [];
}

export function eraseIAMUser(cfg: SessionConfig, userId: string, justification: string): Promise<ErasureReceipt> {
  return requestJson<ErasureReceipt>(IAM_URL, `/api/v1/iam/compliance/erasure/users/${enc(userId)}`, cfg, {
    method: "POST",
    headers: { "X-Justification": justification },
    body: { justification },
  });
}

export function eraseOntologyObject(
  cfg: SessionConfig,
  ontology: string,
  objectType: string,
  pk: string,
  justification: string,
  suppressResync = true,
): Promise<ErasureReceipt> {
  return requestJson<ErasureReceipt>(
    ACTION_URL,
    `/api/v1/ontologies/${enc(ontology)}/objects/${enc(objectType)}/${enc(pk)}/erase`,
    cfg,
    {
      method: "POST",
      headers: { "X-Justification": justification },
      body: { justification, suppressResync },
    },
  );
}

export async function listErasureTombstones(
  cfg: SessionConfig,
  ontology: string,
  objectType?: string,
): Promise<ErasedTombstone[]> {
  const qs = objectType ? `?objectType=${enc(objectType)}` : "";
  const res = await requestJson<{ tombstones?: ErasedTombstone[] }>(
    ACTION_URL,
    `/api/v1/ontologies/${enc(ontology)}/erasure/tombstones${qs}`,
    cfg,
  );
  return res.tombstones ?? [];
}

export function clearErasureTombstone(
  cfg: SessionConfig,
  ontology: string,
  objectType: string,
  pk: string,
): Promise<{ cleared: string }> {
  return requestJson<{ cleared: string }>(
    ACTION_URL,
    `/api/v1/ontologies/${enc(ontology)}/erasure/tombstones/${enc(objectType)}/${enc(pk)}`,
    cfg,
    { method: "DELETE" },
  );
}

// ---------- Lightweight Container Function Hosting ----------

import type {
  CreateFunctionReleaseInput,
  FunctionHostAuditEvent,
  FunctionPackage,
  FunctionPackageDetailResponse,
  FunctionPackageListResponse,
  FunctionRelease,
  ComputeModule,
  ComputeModuleDetailResponse,
  ComputeModuleListResponse,
  ComputeModuleLogsResponse,
  EventSubscriptionConsumerCursor,
  EventSubscriptionPullResponse,
  FunctionReleaseLogsResponse,
  FunctionRolloutUpdateInput,
  UpdateFunctionPackageInput,
  UpsertComputeModuleInput,
} from "./types";

export async function listComputeModules(cfg: SessionConfig): Promise<ComputeModuleListResponse> {
  const res = await requestJson<Partial<ComputeModuleListResponse>>(
    OMS_URL,
    `/api/v1/ontologies/${enc(cfg.ontology)}/compute-modules`,
    cfg,
  );
  return {
    ontology: res.ontology ?? cfg.ontology,
    availableDrivers: res.availableDrivers ?? [],
    modules: res.modules ?? [],
  };
}

export async function getComputeModule(cfg: SessionConfig, moduleName: string): Promise<ComputeModuleDetailResponse> {
  const res = await requestJson<Partial<ComputeModuleDetailResponse>>(
    OMS_URL,
    `/api/v1/ontologies/${enc(cfg.ontology)}/compute-modules/${enc(moduleName)}`,
    cfg,
  );
  return {
    module: res.module as ComputeModule,
    audit: res.audit ?? [],
    availableDrivers: res.availableDrivers ?? [],
  };
}

export function upsertComputeModule(
  cfg: SessionConfig,
  moduleName: string,
  input: UpsertComputeModuleInput,
): Promise<ComputeModule> {
  return requestJson<ComputeModule>(
    OMS_URL,
    `/api/v1/ontologies/${enc(cfg.ontology)}/compute-modules/${enc(moduleName)}`,
    cfg,
    { method: "PUT", body: input },
  );
}

export function deleteComputeModule(
  cfg: SessionConfig,
  moduleName: string,
): Promise<{ deleted: boolean; ontology: string; moduleName: string }> {
  return requestJson<{ deleted: boolean; ontology: string; moduleName: string }>(
    OMS_URL,
    `/api/v1/ontologies/${enc(cfg.ontology)}/compute-modules/${enc(moduleName)}`,
    cfg,
    { method: "DELETE" },
  );
}

export function startComputeModule(cfg: SessionConfig, moduleName: string): Promise<ComputeModule> {
  return requestJson<ComputeModule>(
    OMS_URL,
    `/api/v1/ontologies/${enc(cfg.ontology)}/compute-modules/${enc(moduleName)}/start`,
    cfg,
    { method: "POST" },
  );
}

export function stopComputeModule(cfg: SessionConfig, moduleName: string): Promise<ComputeModule> {
  return requestJson<ComputeModule>(
    OMS_URL,
    `/api/v1/ontologies/${enc(cfg.ontology)}/compute-modules/${enc(moduleName)}/stop`,
    cfg,
    { method: "POST" },
  );
}

export function scaleComputeModule(
  cfg: SessionConfig,
  moduleName: string,
  replicas: number,
  startIfStopped = false,
): Promise<ComputeModule> {
  return requestJson<ComputeModule>(
    OMS_URL,
    `/api/v1/ontologies/${enc(cfg.ontology)}/compute-modules/${enc(moduleName)}/scale`,
    cfg,
    { method: "POST", body: { replicas, startIfStopped } },
  );
}

export function restartComputeModule(cfg: SessionConfig, moduleName: string): Promise<ComputeModule> {
  return requestJson<ComputeModule>(
    OMS_URL,
    `/api/v1/ontologies/${enc(cfg.ontology)}/compute-modules/${enc(moduleName)}/restart`,
    cfg,
    { method: "POST" },
  );
}

export function rotateComputeModuleToken(cfg: SessionConfig, moduleName: string): Promise<ComputeModule> {
  return requestJson<ComputeModule>(
    OMS_URL,
    `/api/v1/ontologies/${enc(cfg.ontology)}/compute-modules/${enc(moduleName)}/rotate-token`,
    cfg,
    { method: "POST" },
  );
}

export function getComputeModuleLogs(
  cfg: SessionConfig,
  moduleName: string,
  tail = 200,
): Promise<ComputeModuleLogsResponse> {
  return requestJson<ComputeModuleLogsResponse>(
    OMS_URL,
    `/api/v1/ontologies/${enc(cfg.ontology)}/compute-modules/${enc(moduleName)}/logs?tail=${tail}`,
    cfg,
  );
}

export async function listFunctionPackages(cfg: SessionConfig): Promise<FunctionPackageListResponse> {
  const res = await requestJson<Partial<FunctionPackageListResponse>>(
    OMS_URL,
    `/api/v1/ontologies/${enc(cfg.ontology)}/functions/packages`,
    cfg,
  );
  return {
    ontology: res.ontology ?? cfg.ontology,
    availableDrivers: res.availableDrivers ?? [],
    packages: res.packages ?? [],
  };
}

export async function getFunctionPackage(
  cfg: SessionConfig,
  runtimeName: string,
): Promise<FunctionPackageDetailResponse> {
  const res = await requestJson<Partial<FunctionPackageDetailResponse>>(
    OMS_URL,
    `/api/v1/ontologies/${enc(cfg.ontology)}/functions/packages/${enc(runtimeName)}`,
    cfg,
  );
  return {
    package: res.package as FunctionPackage,
    releases: res.releases ?? [],
    audit: res.audit ?? [],
    availableDrivers: res.availableDrivers ?? [],
  };
}

export function upsertFunctionPackage(
  cfg: SessionConfig,
  runtimeName: string,
  input: UpdateFunctionPackageInput,
): Promise<FunctionPackage> {
  return requestJson<FunctionPackage>(
    OMS_URL,
    `/api/v1/ontologies/${enc(cfg.ontology)}/functions/packages/${enc(runtimeName)}`,
    cfg,
    { method: "PUT", body: input },
  );
}

export function rotateFunctionPackageToken(cfg: SessionConfig, runtimeName: string): Promise<FunctionPackage> {
  return requestJson<FunctionPackage>(
    OMS_URL,
    `/api/v1/ontologies/${enc(cfg.ontology)}/functions/packages/${enc(runtimeName)}/rotate-token`,
    cfg,
    { method: "POST" },
  );
}

export async function listFunctionReleases(cfg: SessionConfig, runtimeName: string): Promise<FunctionRelease[]> {
  const res = await requestJson<{ releases?: FunctionRelease[] }>(
    OMS_URL,
    `/api/v1/ontologies/${enc(cfg.ontology)}/functions/packages/${enc(runtimeName)}/releases`,
    cfg,
  );
  return res.releases ?? [];
}

export function deployFunctionRelease(
  cfg: SessionConfig,
  runtimeName: string,
  input: CreateFunctionReleaseInput,
): Promise<FunctionRelease> {
  return requestJson<FunctionRelease>(
    OMS_URL,
    `/api/v1/ontologies/${enc(cfg.ontology)}/functions/packages/${enc(runtimeName)}/releases`,
    cfg,
    { method: "POST", body: input },
  );
}

export function updateFunctionRollout(
  cfg: SessionConfig,
  runtimeName: string,
  input: FunctionRolloutUpdateInput,
): Promise<FunctionPackage> {
  return requestJson<FunctionPackage>(
    OMS_URL,
    `/api/v1/ontologies/${enc(cfg.ontology)}/functions/packages/${enc(runtimeName)}/rollout`,
    cfg,
    { method: "PUT", body: input },
  );
}

export function promoteFunctionRelease(
  cfg: SessionConfig,
  runtimeName: string,
  version: string,
): Promise<FunctionRelease> {
  return requestJson<FunctionRelease>(
    OMS_URL,
    `/api/v1/ontologies/${enc(cfg.ontology)}/functions/packages/${enc(runtimeName)}/promote`,
    cfg,
    { method: "POST", body: { version } },
  );
}

export function rollbackFunctionPackage(
  cfg: SessionConfig,
  runtimeName: string,
  input: { targetVersion?: string; reason?: string } = {},
): Promise<FunctionPackage> {
  return requestJson<FunctionPackage>(
    OMS_URL,
    `/api/v1/ontologies/${enc(cfg.ontology)}/functions/packages/${enc(runtimeName)}/rollback`,
    cfg,
    { method: "POST", body: input },
  );
}

export function retireFunctionRelease(
  cfg: SessionConfig,
  runtimeName: string,
  version: string,
): Promise<FunctionRelease> {
  return requestJson<FunctionRelease>(
    OMS_URL,
    `/api/v1/ontologies/${enc(cfg.ontology)}/functions/packages/${enc(runtimeName)}/releases/${enc(version)}/retire`,
    cfg,
    { method: "POST" },
  );
}

export function getFunctionReleaseLogs(
  cfg: SessionConfig,
  runtimeName: string,
  version: string,
  tail = 200,
): Promise<FunctionReleaseLogsResponse> {
  return requestJson<FunctionReleaseLogsResponse>(
    OMS_URL,
    `/api/v1/ontologies/${enc(cfg.ontology)}/functions/packages/${enc(runtimeName)}/releases/${enc(version)}/logs?tail=${tail}`,
    cfg,
  );
}

export async function listFunctionHostAudit(
  cfg: SessionConfig,
  runtimeName?: string,
  limit = 50,
): Promise<FunctionHostAuditEvent[]> {
  const sp = new URLSearchParams({ limit: String(limit) });
  if (runtimeName) sp.set("runtime", runtimeName);
  const res = await requestJson<{ events?: FunctionHostAuditEvent[] }>(
    OMS_URL,
    `/api/v1/ontologies/${enc(cfg.ontology)}/functions/audit?${sp.toString()}`,
    cfg,
  );
  return res.events ?? [];
}

// ---------- Server-Enforced Workshop Apps & Shared Quiver Boards ----------

import type {
  CreateQuiverBoardRequest,
  QuiverBoard,
  QuiverBoardShare,
  UpdateQuiverBoardRequest,
  WorkshopAppSpec,
} from "./types";

export async function listWorkshopApps(
  cfg: SessionConfig,
  includeRestrictedApps = false,
): Promise<{ ontology: string; ontologyVersion: number; workshopApps: WorkshopAppSpec[] }> {
  const qs = includeRestrictedApps ? "?includeRestrictedApps=true" : "";
  const res = await requestJson<{
    ontology?: string;
    ontologyVersion?: number;
    workshopApps?: WorkshopAppSpec[];
  }>(OMS_URL, `/api/v1/ontologies/${enc(cfg.ontology)}/workshopApps${qs}`, cfg);
  return {
    ontology: res.ontology ?? cfg.ontology,
    ontologyVersion: res.ontologyVersion ?? 0,
    workshopApps: res.workshopApps ?? [],
  };
}

export function getWorkshopApp(
  cfg: SessionConfig,
  appName: string,
  includeRestrictedApps = false,
): Promise<WorkshopAppSpec> {
  const qs = includeRestrictedApps ? "?includeRestrictedApps=true" : "";
  return requestJson<WorkshopAppSpec>(
    OMS_URL,
    `/api/v1/ontologies/${enc(cfg.ontology)}/workshopApps/${enc(appName)}${qs}`,
    cfg,
  );
}

export async function listQuiverBoards(
  cfg: SessionConfig,
  filters: { q?: string; visibility?: string } = {},
): Promise<QuiverBoard[]> {
  const sp = new URLSearchParams();
  if (filters.q) sp.set("q", filters.q);
  if (filters.visibility) sp.set("visibility", filters.visibility);
  const qs = sp.toString() ? `?${sp.toString()}` : "";
  const res = await requestJson<{ data?: QuiverBoard[] }>(
    QUERY_URL,
    `/api/v1/ontologies/${enc(cfg.ontology)}/quiverBoards${qs}`,
    cfg,
  );
  return res.data ?? [];
}

export function createQuiverBoard(cfg: SessionConfig, req: CreateQuiverBoardRequest): Promise<QuiverBoard> {
  return requestJson<QuiverBoard>(
    QUERY_URL,
    `/api/v1/ontologies/${enc(cfg.ontology)}/quiverBoards`,
    cfg,
    { method: "POST", body: req },
  );
}

export function getQuiverBoard(cfg: SessionConfig, boardId: string): Promise<QuiverBoard> {
  return requestJson<QuiverBoard>(
    QUERY_URL,
    `/api/v1/ontologies/${enc(cfg.ontology)}/quiverBoards/${enc(boardId)}`,
    cfg,
  );
}

export function updateQuiverBoard(
  cfg: SessionConfig,
  boardId: string,
  req: UpdateQuiverBoardRequest,
): Promise<QuiverBoard> {
  return requestJson<QuiverBoard>(
    QUERY_URL,
    `/api/v1/ontologies/${enc(cfg.ontology)}/quiverBoards/${enc(boardId)}`,
    cfg,
    { method: "PUT", body: req },
  );
}

export async function deleteQuiverBoard(cfg: SessionConfig, boardId: string): Promise<void> {
  await requestJson<unknown>(
    QUERY_URL,
    `/api/v1/ontologies/${enc(cfg.ontology)}/quiverBoards/${enc(boardId)}`,
    cfg,
    { method: "DELETE" },
  );
}

export async function listQuiverBoardShares(cfg: SessionConfig, boardId: string): Promise<QuiverBoardShare[]> {
  const res = await requestJson<{ data?: QuiverBoardShare[] }>(
    QUERY_URL,
    `/api/v1/ontologies/${enc(cfg.ontology)}/quiverBoards/${enc(boardId)}/shares`,
    cfg,
  );
  return res.data ?? [];
}

export async function replaceQuiverBoardShares(
  cfg: SessionConfig,
  boardId: string,
  shares: QuiverBoardShare[],
  visibility?: "PRIVATE" | "SHARED" | "ORG",
): Promise<QuiverBoardShare[]> {
  const res = await requestJson<{ data?: QuiverBoardShare[] }>(
    QUERY_URL,
    `/api/v1/ontologies/${enc(cfg.ontology)}/quiverBoards/${enc(boardId)}/shares`,
    cfg,
    { method: "PUT", body: { shares, ...(visibility ? { visibility } : {}) } },
  );
  return res.data ?? [];
}

// ---------- Notification Center & Delivery Channels ----------

import type {
  NotificationChannel,
  NotificationChannelInput,
  NotificationDeliveriesResponse,
  NotificationDelivery,
  NotificationInboxItem,
  NotificationInboxResponse,
  NotificationPreference,
  NotificationStreamEvent,
  NotificationTestResult,
} from "./types";

export async function listNotificationInbox(
  cfg: SessionConfig,
  filters: { unreadOnly?: boolean; category?: string; ontology?: string; limit?: number } = {},
): Promise<NotificationInboxResponse> {
  const sp = new URLSearchParams();
  if (filters.unreadOnly) sp.set("unreadOnly", "true");
  if (filters.category) sp.set("category", filters.category);
  if (filters.ontology) sp.set("ontology", filters.ontology);
  if (filters.limit) sp.set("limit", String(filters.limit));
  const qs = sp.toString() ? `?${sp.toString()}` : "";
  const res = await requestJson<NotificationInboxResponse>(OMS_URL, `/api/v1/notifications/inbox${qs}`, cfg);
  return { data: res.data ?? [], unreadCount: res.unreadCount ?? 0 };
}

export function markNotificationRead(cfg: SessionConfig, id: string): Promise<NotificationInboxItem> {
  return requestJson<NotificationInboxItem>(OMS_URL, `/api/v1/notifications/inbox/${enc(id)}/read`, cfg, {
    method: "POST",
  });
}

export function markAllNotificationsRead(cfg: SessionConfig): Promise<{ updated: number }> {
  return requestJson<{ updated: number }>(OMS_URL, `/api/v1/notifications/inbox/read-all`, cfg, {
    method: "POST",
  });
}

export async function getNotificationPreferences(cfg: SessionConfig): Promise<NotificationPreference[]> {
  const res = await requestJson<{ data?: NotificationPreference[] }>(OMS_URL, `/api/v1/notifications/preferences`, cfg);
  return res.data ?? [];
}

export async function updateNotificationPreferences(
  cfg: SessionConfig,
  preferences: NotificationPreference[],
): Promise<NotificationPreference[]> {
  const res = await requestJson<{ data?: NotificationPreference[] }>(OMS_URL, `/api/v1/notifications/preferences`, cfg, {
    method: "PUT",
    body: { preferences },
  });
  return res.data ?? [];
}

export async function listNotificationChannels(cfg: SessionConfig): Promise<NotificationChannel[]> {
  const res = await requestJson<{ data?: NotificationChannel[] }>(OMS_URL, `/api/v1/notifications/channels`, cfg);
  return res.data ?? [];
}

export function createNotificationChannel(
  cfg: SessionConfig,
  input: NotificationChannelInput,
): Promise<NotificationChannel> {
  return requestJson<NotificationChannel>(OMS_URL, `/api/v1/notifications/channels`, cfg, {
    method: "POST",
    body: input,
  });
}

export function updateNotificationChannel(
  cfg: SessionConfig,
  channelId: string,
  input: NotificationChannelInput,
): Promise<NotificationChannel> {
  return requestJson<NotificationChannel>(OMS_URL, `/api/v1/notifications/channels/${enc(channelId)}`, cfg, {
    method: "PUT",
    body: input,
  });
}

export async function deleteNotificationChannel(cfg: SessionConfig, channelId: string): Promise<void> {
  await requestJson<unknown>(OMS_URL, `/api/v1/notifications/channels/${enc(channelId)}`, cfg, {
    method: "DELETE",
  });
}

export function testNotificationChannel(
  cfg: SessionConfig,
  channelId: string,
  targetEmail?: string,
): Promise<NotificationTestResult> {
  return requestJson<NotificationTestResult>(OMS_URL, `/api/v1/notifications/channels/${enc(channelId)}/test`, cfg, {
    method: "POST",
    body: targetEmail ? { targetEmail } : {},
  });
}

export async function listNotificationDeliveries(
  cfg: SessionConfig,
  filters: { status?: string; channelId?: string; limit?: number } = {},
): Promise<NotificationDeliveriesResponse> {
  const sp = new URLSearchParams();
  if (filters.status) sp.set("status", filters.status);
  if (filters.channelId) sp.set("channelId", filters.channelId);
  if (filters.limit) sp.set("limit", String(filters.limit));
  const qs = sp.toString() ? `?${sp.toString()}` : "";
  const res = await requestJson<NotificationDeliveriesResponse>(OMS_URL, `/api/v1/notifications/deliveries${qs}`, cfg);
  return { data: res.data ?? [], deadLetterCount: res.deadLetterCount ?? 0 };
}

export function retryNotificationDelivery(cfg: SessionConfig, deliveryId: string): Promise<NotificationDelivery> {
  return requestJson<NotificationDelivery>(OMS_URL, `/api/v1/notifications/deliveries/${enc(deliveryId)}/retry`, cfg, {
    method: "POST",
  });
}

export function streamNotifications(
  cfg: SessionConfig,
  handlers: {
    onReady?: (payload: { unreadCount: number; recipientId: string }) => void;
    onNotification?: (event: NotificationStreamEvent) => void;
    onError?: (err: Error) => void;
  },
): AbortController {
  const ctrl = new AbortController();
  void (async () => {
    let retryMs = 1500;
    while (!ctrl.signal.aborted) {
      try {
        const headers = buildHeaders(cfg, false);
        headers.Accept = "text/event-stream";
        const resp = await authorizedFetch(`${OMS_URL}/api/v1/notifications/stream`, {
          method: "GET",
          headers,
          signal: ctrl.signal,
        });
        if (!resp.ok || !resp.body) {
          if (resp.status === 401 || resp.status === 403 || resp.status === 501) {
            return;
          }
          throw new Error(`HTTP ${resp.status}`);
        }
        retryMs = 1500;
        const reader = resp.body.getReader();
        const decoder = new TextDecoder();
        let buffer = "";
        let eventName = "message";
        while (!ctrl.signal.aborted) {
          const { value, done } = await reader.read();
          if (done) break;
          buffer += decoder.decode(value, { stream: true });
          let idx: number;
          while ((idx = buffer.indexOf("\n\n")) !== -1) {
            const rawBlock = buffer.slice(0, idx);
            buffer = buffer.slice(idx + 2);
            eventName = "message";
            const dataLines: string[] = [];
            for (const line of rawBlock.split(/\r?\n/)) {
              if (line.startsWith("event:")) {
                eventName = line.slice(6).trim();
              } else if (line.startsWith("data:")) {
                dataLines.push(line.slice(5).trim());
              }
            }
            if (dataLines.length === 0) continue;
            const rawData = dataLines.join("\n");
            try {
              const parsed = JSON.parse(rawData);
              if (eventName === "ready") {
                handlers.onReady?.(parsed);
              } else if (eventName === "notification") {
                handlers.onNotification?.(parsed as NotificationStreamEvent);
              }
            } catch {
              // Ignore non-JSON SSE keepalive or malformed frame.
            }
          }
        }
      } catch (e) {
        if (ctrl.signal.aborted) return;
        handlers.onError?.(e as Error);
      }
      if (!ctrl.signal.aborted) {
        await new Promise((r) => window.setTimeout(r, retryMs));
        retryMs = Math.min(retryMs * 2, 15000);
      }
    }
  })();
  return ctrl;
}

// ---------- Developer Ecosystem (Per-App SDKs & Releases) ----------

import type {
  GeneratedSDKPreview,
  PackageDependency,
  PackageLifecycleResult,
  PackagePlanResult,
  PackagePreflightResult,
  PackageReleaseRecord,
  SDKApplication,
  SDKApplicationInput,
  SDKApplicationRelease,
  SDKLanguage,
} from "./types";

export async function listSDKApps(cfg: SessionConfig, branch?: string): Promise<SDKApplication[]> {
  const qs = branch && branch !== "main" ? `?branch=${enc(branch)}` : "";
  const res = await requestJson<{ applications?: SDKApplication[] }>(
    OMS_URL,
    `/api/v1/ontologies/${enc(cfg.ontology)}/sdkApps${qs}`,
    cfg,
  );
  return res.applications ?? [];
}

export function getSDKApp(cfg: SessionConfig, appId: string, branch?: string): Promise<SDKApplication> {
  const qs = branch && branch !== "main" ? `?branch=${enc(branch)}` : "";
  return requestJson<SDKApplication>(
    OMS_URL,
    `/api/v1/ontologies/${enc(cfg.ontology)}/sdkApps/${enc(appId)}${qs}`,
    cfg,
  );
}

export function createSDKApp(cfg: SessionConfig, input: SDKApplicationInput): Promise<SDKApplication> {
  return requestJson<SDKApplication>(
    OMS_URL,
    `/api/v1/ontologies/${enc(cfg.ontology)}/sdkApps`,
    cfg,
    { method: "POST", body: input },
  );
}

export function updateSDKApp(cfg: SessionConfig, appId: string, input: SDKApplicationInput): Promise<SDKApplication> {
  return requestJson<SDKApplication>(
    OMS_URL,
    `/api/v1/ontologies/${enc(cfg.ontology)}/sdkApps/${enc(appId)}`,
    cfg,
    { method: "PUT", body: input },
  );
}

export async function deleteSDKApp(cfg: SessionConfig, appId: string): Promise<void> {
  await requestJson<unknown>(
    OMS_URL,
    `/api/v1/ontologies/${enc(cfg.ontology)}/sdkApps/${enc(appId)}`,
    cfg,
    { method: "DELETE" },
  );
}

export function previewGeneratedSDK(
  cfg: SessionConfig,
  appId: string,
  input: { lang: SDKLanguage; branch?: string; sdkVersion?: string; javaPackage?: string; javaClass?: string; goPackage?: string },
): Promise<GeneratedSDKPreview> {
  const qs = input.branch && input.branch !== "main" ? `?format=json&branch=${enc(input.branch)}` : "?format=json";
  return requestJson<GeneratedSDKPreview>(
    OMS_URL,
    `/api/v1/ontologies/${enc(cfg.ontology)}/sdkApps/${enc(appId)}/generate${qs}`,
    cfg,
    { method: "POST", body: input },
  );
}

export async function downloadGeneratedSDKBlob(
  cfg: SessionConfig,
  appId: string,
  input: { lang: SDKLanguage; branch?: string; sdkVersion?: string; javaPackage?: string; javaClass?: string; goPackage?: string },
): Promise<{ blob: Blob; filename: string; checksum: string }> {
  const headers = buildHeaders(cfg, true);
  if (input.branch && input.branch !== "main") {
    headers["X-Onto-Branch"] = input.branch;
  }
  const resp = await authorizedFetch(
    `${OMS_URL}/api/v1/ontologies/${enc(cfg.ontology)}/sdkApps/${enc(appId)}/generate`,
    { method: "POST", headers, body: JSON.stringify(input) },
  );
  if (!resp.ok) {
    const msg = await resp.text();
    throw new ApiError(resp.status, `HTTP_${resp.status}`, msg || resp.statusText);
  }
  const cd = resp.headers.get("Content-Disposition") || "";
  const m = cd.match(/filename="?([^"]+)"?/i);
  const filename = m?.[1] || `${appId}-sdk`;
  const checksum = resp.headers.get("X-SDK-Checksum") || "";
  const blob = await resp.blob();
  return { blob, filename, checksum };
}

export async function listSDKAppReleases(cfg: SessionConfig, appId: string): Promise<SDKApplicationRelease[]> {
  const res = await requestJson<{ releases?: SDKApplicationRelease[] }>(
    OMS_URL,
    `/api/v1/ontologies/${enc(cfg.ontology)}/sdkApps/${enc(appId)}/releases`,
    cfg,
  );
  return res.releases ?? [];
}

export function publishSDKAppRelease(
  cfg: SessionConfig,
  appId: string,
  input: { sdkVersion: string; branch?: string; languages?: string[]; notes?: string },
): Promise<SDKApplicationRelease> {
  return requestJson<SDKApplicationRelease>(
    OMS_URL,
    `/api/v1/ontologies/${enc(cfg.ontology)}/sdkApps/${enc(appId)}/releases`,
    cfg,
    { method: "POST", body: input },
  );
}

// ---------- Governed Watermarked CSV/Excel Export, Four-Eyes Security Governance & What-If Simulator ----------

import type {
  AccessSimulateRequest,
  AccessSimulateResult,
  GovernedExportFormat,
  GovernedExportJob,
  GovernedExportResult,
  SecurityChangeKind,
  SecurityChangeRequest,
  SecurityGovernancePolicy,
} from "./types";

async function parseExportResponse(resp: Response, fallbackFilename: string): Promise<GovernedExportResult> {
  if (resp.status === 202) {
    const data = (await resp.json().catch(() => ({}))) as {
      status?: string;
      exportId?: string;
      job?: GovernedExportJob;
    };
    const status = data.status || data.job?.status || "PENDING_APPROVAL";
    return {
      mode: status === "RUNNING" || status === "COMPLETED" ? "ASYNC_RUNNING" : "PENDING_APPROVAL",
      exportId: data.exportId || data.job?.id,
      job: data.job,
    };
  }
  if (!resp.ok) {
    const text = await resp.text();
    let code = `HTTP_${resp.status}`;
    let message = text || resp.statusText;
    try {
      const parsed = JSON.parse(text) as { errorCode?: string; message?: string };
      if (parsed.errorCode) code = parsed.errorCode;
      if (parsed.message) message = parsed.message;
    } catch {
      // keep raw message
    }
    throw new ApiError(resp.status, code, message);
  }
  const cd = resp.headers.get("Content-Disposition") || "";
  const m = cd.match(/filename="?([^"]+)"?/i);
  const filename = m?.[1] || fallbackFilename;
  const watermark = resp.headers.get("X-Onto-Export-Watermark") || "";
  const exportId = resp.headers.get("X-Onto-Export-Id") || "";
  const rowCountRaw = resp.headers.get("X-Onto-Export-Row-Count") || "0";
  const redactedRaw = resp.headers.get("X-Onto-Export-Redacted-Columns") || "";
  const redactedColumns = redactedRaw
    .split(",")
    .map((s) => s.trim())
    .filter(Boolean);
  const blob = await resp.blob();
  return {
    mode: "DOWNLOADED",
    blob,
    filename,
    watermark,
    exportId,
    rowCount: parseInt(rowCountRaw, 10) || 0,
    redactedColumns,
  };
}

function encodeHeaderJustification(raw: string): string {
  const trimmed = raw.trim();
  if (!trimmed) return "";
  // HTTP fetch headers only permit ISO-8859-1 code points; percent-encode Unicode (e.g. zh-CN) safely.
  return /^[\x20-\x7E]+$/.test(trimmed) ? trimmed : `uri:${encodeURIComponent(trimmed)}`;
}

export async function exportObjectTypeFile(
  cfg: SessionConfig,
  objectType: string,
  input: {
    format: GovernedExportFormat;
    mode?: "sync" | "async_stream";
    where?: Record<string, unknown>;
    orderBy?: Array<{ field: string; direction: "asc" | "desc" }>;
    select?: string[];
    maxRows?: number;
    justification?: string;
  },
): Promise<GovernedExportResult> {
  const headers = buildHeaders(cfg, true);
  headers["Content-Type"] = "application/json";
  if (input.justification?.trim()) {
    headers["X-Onto-Checkpoint-Justification"] = encodeHeaderJustification(input.justification);
  }
  const resp = await authorizedFetch(
    `${QUERY_URL}/api/v1/ontologies/${enc(cfg.ontology)}/objects/${enc(objectType)}/export`,
    { method: "POST", headers, body: JSON.stringify(input) },
  );
  return parseExportResponse(resp, `${objectType}.${input.format}`);
}

export async function exportObjectSetFile(
  cfg: SessionConfig,
  input: {
    format: GovernedExportFormat;
    mode?: "sync" | "async_stream";
    objectSet: Record<string, unknown>;
    orderBy?: Array<{ field: string; direction: "asc" | "desc" }>;
    select?: string[];
    maxRows?: number;
    justification?: string;
  },
): Promise<GovernedExportResult> {
  const headers = buildHeaders(cfg, true);
  headers["Content-Type"] = "application/json";
  if (input.justification?.trim()) {
    headers["X-Onto-Checkpoint-Justification"] = encodeHeaderJustification(input.justification);
  }
  const resp = await authorizedFetch(
    `${QUERY_URL}/api/v1/ontologies/${enc(cfg.ontology)}/objectSets/export`,
    { method: "POST", headers, body: JSON.stringify(input) },
  );
  return parseExportResponse(resp, `object-set.${input.format}`);
}

export async function exportSavedObjectSetFile(
  cfg: SessionConfig,
  objectSetId: string,
  input: {
    format: GovernedExportFormat;
    mode?: "sync" | "async_stream";
    select?: string[];
    maxRows?: number;
    justification?: string;
  },
): Promise<GovernedExportResult> {
  const headers = buildHeaders(cfg, true);
  headers["Content-Type"] = "application/json";
  if (input.justification?.trim()) {
    headers["X-Onto-Checkpoint-Justification"] = encodeHeaderJustification(input.justification);
  }
  const resp = await authorizedFetch(
    `${QUERY_URL}/api/v1/ontologies/${enc(cfg.ontology)}/savedObjectSets/${enc(objectSetId)}/export`,
    { method: "POST", headers, body: JSON.stringify(input) },
  );
  return parseExportResponse(resp, `${objectSetId}.${input.format}`);
}

export async function listExportJobs(cfg: SessionConfig): Promise<GovernedExportJob[]> {
  const res = await requestJson<{ jobs?: GovernedExportJob[] }>(
    QUERY_URL,
    `/api/v1/ontologies/${enc(cfg.ontology)}/exports`,
    cfg,
  );
  return res.jobs ?? [];
}

export async function listAllExportJobs(
  cfg: SessionConfig,
  status?: string,
): Promise<{ jobs: GovernedExportJob[]; total: number }> {
  const qs = status ? `?status=${enc(status)}` : "";
  const res = await requestJson<{ jobs?: GovernedExportJob[]; total?: number }>(
    QUERY_URL,
    `/api/v1/exports${qs}`,
    cfg,
  );
  const jobs = res.jobs ?? [];
  return { jobs, total: res.total ?? jobs.length };
}

export async function decideExportJob(
  cfg: SessionConfig,
  jobId: string,
  approve: boolean,
  note = "",
): Promise<GovernedExportJob> {
  const res = await requestJson<{ job: GovernedExportJob }>(
    QUERY_URL,
    `/api/v1/ontologies/${enc(cfg.ontology)}/exports/${enc(jobId)}/decide`,
    cfg,
    { method: "POST", body: { approve, note } },
  );
  return res.job;
}

export async function downloadExportJobFile(
  cfg: SessionConfig,
  jobId: string,
  fallbackFilename?: string,
): Promise<GovernedExportResult> {
  const headers = buildHeaders(cfg, false);
  const resp = await authorizedFetch(
    `${QUERY_URL}/api/v1/ontologies/${enc(cfg.ontology)}/exports/${enc(jobId)}/download`,
    { method: "GET", headers },
  );
  return parseExportResponse(resp, fallbackFilename || `${jobId}.csv`);
}

export async function getSecurityGovernancePolicy(cfg: SessionConfig): Promise<SecurityGovernancePolicy> {
  const res = await requestJson<{ policy: SecurityGovernancePolicy }>(
    IAM_URL,
    `/api/v1/iam/security/governance/policy`,
    cfg,
  );
  return res.policy;
}

export async function updateSecurityGovernancePolicy(
  cfg: SessionConfig,
  input: Partial<SecurityGovernancePolicy> & { justification?: string },
): Promise<SecurityGovernancePolicy> {
  const extraHeaders: Record<string, string> = {};
  if (input.justification?.trim()) {
    extraHeaders["X-Onto-Checkpoint-Justification"] = encodeHeaderJustification(input.justification);
  }
  const res = await requestJson<{ policy: SecurityGovernancePolicy }>(
    IAM_URL,
    `/api/v1/iam/security/governance/policy`,
    cfg,
    { method: "PUT", body: input, headers: extraHeaders },
  );
  return res.policy;
}

export async function listSecurityChangeRequests(
  cfg: SessionConfig,
  filters?: { status?: string; changeKind?: SecurityChangeKind | "" },
): Promise<SecurityChangeRequest[]> {
  const qs = new URLSearchParams();
  if (filters?.status) qs.set("status", filters.status);
  if (filters?.changeKind) qs.set("changeKind", filters.changeKind);
  const suffix = qs.toString() ? `?${qs.toString()}` : "";
  const res = await requestJson<{ requests?: SecurityChangeRequest[] }>(
    IAM_URL,
    `/api/v1/iam/security/change-requests${suffix}`,
    cfg,
  );
  return res.requests ?? [];
}

export async function submitSecurityChangeRequest(
  cfg: SessionConfig,
  input: {
    changeKind: SecurityChangeKind;
    targetId: string;
    payload: Record<string, unknown>;
    diffSummary: string;
    justification: string;
  },
): Promise<{ status: string; changeRequest: SecurityChangeRequest; executionResult?: Record<string, unknown> }> {
  return requestJson(
    IAM_URL,
    `/api/v1/iam/security/change-requests`,
    cfg,
    {
      method: "POST",
      body: input,
      headers: { "X-Onto-Checkpoint-Justification": encodeHeaderJustification(input.justification) },
    },
  );
}

export async function decideSecurityChangeRequest(
  cfg: SessionConfig,
  id: string,
  approve: boolean,
  note = "",
): Promise<{ changeRequest: SecurityChangeRequest; executionResult?: Record<string, unknown> }> {
  return requestJson(
    IAM_URL,
    `/api/v1/iam/security/change-requests/${enc(id)}/decide`,
    cfg,
    { method: "POST", body: { approve, note } },
  );
}

export async function cancelSecurityChangeRequest(
  cfg: SessionConfig,
  id: string,
): Promise<SecurityChangeRequest> {
  const res = await requestJson<{ changeRequest: SecurityChangeRequest }>(
    IAM_URL,
    `/api/v1/iam/security/change-requests/${enc(id)}/cancel`,
    cfg,
    { method: "POST" },
  );
  return res.changeRequest;
}

export async function listCipherLicenses(
  cfg: SessionConfig,
  filters?: { ontology?: string; channel?: string },
): Promise<import("./types").CipherLicense[]> {
  const qs = new URLSearchParams();
  if (filters?.ontology) qs.set("ontology", filters.ontology);
  if (filters?.channel) qs.set("channel", filters.channel);
  const suffix = qs.toString() ? `?${qs.toString()}` : "";
  const res = await requestJson<{ licenses?: import("./types").CipherLicense[] }>(
    IAM_URL,
    `/api/v1/iam/cipher/licenses${suffix}`,
    cfg,
  );
  return res.licenses ?? [];
}

export async function grantCipherLicense(
  cfg: SessionConfig,
  input: {
    ontology: string;
    channel: string;
    principalKind: "USER" | "GROUP";
    principalId: string;
    permissions: ("ENCRYPT" | "DECRYPT")[];
    expiresAt?: string;
    justification?: string;
  },
): Promise<{
  status?: string;
  license?: import("./types").CipherLicense;
  changeRequest?: SecurityChangeRequest;
  id?: string;
}> {
  const extraHeaders: Record<string, string> = {};
  if (input.justification?.trim()) {
    extraHeaders["X-Onto-Checkpoint-Justification"] = encodeHeaderJustification(input.justification.trim());
  }
  return requestJson(
    IAM_URL,
    `/api/v1/iam/cipher/licenses`,
    cfg,
    { method: "POST", body: input, headers: extraHeaders },
  );
}

export async function revokeCipherLicense(
  cfg: SessionConfig,
  licenseId: string,
  justification?: string,
): Promise<{ status?: string; changeRequest?: SecurityChangeRequest } | void> {
  const qs = justification?.trim() ? `?justification=${enc(justification.trim())}` : "";
  const extraHeaders: Record<string, string> = {};
  if (justification?.trim()) {
    extraHeaders["X-Onto-Checkpoint-Justification"] = encodeHeaderJustification(justification.trim());
  }
  return requestJson(
    IAM_URL,
    `/api/v1/iam/cipher/licenses/${enc(licenseId)}${qs}`,
    cfg,
    { method: "DELETE", headers: extraHeaders },
  );
}

export async function decryptObjectCipherField(
  cfg: SessionConfig,
  objectType: string,
  pk: string,
  property: string,
  justification: string,
): Promise<import("./types").CipherDecryptResponse> {
  return requestJson<import("./types").CipherDecryptResponse>(
    QUERY_URL,
    `/api/v1/ontologies/${enc(cfg.ontology)}/objects/${enc(objectType)}/${enc(pk)}/cipher/${enc(property)}/decrypt`,
    cfg,
    { method: "POST", body: { justification } },
  );
}

export async function explainObjectSecurity(
  cfg: SessionConfig,
  req: import("./types").SecurityExplainRequest,
  ontologyOverride?: string,
): Promise<import("./types").SecurityExplainResult> {
  const ont = ontologyOverride || cfg.ontology;
  return requestJson<import("./types").SecurityExplainResult>(
    QUERY_URL,
    `/api/v1/ontologies/${enc(ont)}/security/explain`,
    cfg,
    { method: "POST", body: req },
  );
}

export async function fetchObjectProvenance(
  cfg: SessionConfig,
  objectType: string,
  pk: string,
  ontologyOverride?: string,
): Promise<import("./types").ObjectProvenanceResponse> {
  const ont = ontologyOverride || cfg.ontology;
  return requestJson<import("./types").ObjectProvenanceResponse>(
    QUERY_URL,
    `/api/v1/ontologies/${enc(ont)}/objects/${enc(objectType)}/${enc(pk)}/provenance`,
    cfg,
    { includeScenario: true },
  );
}

export async function multiObjectHybridSearch(
  cfg: SessionConfig,
  req: import("./types").MultiObjectHybridSearchRequest,
  ontologyOverride?: string,
): Promise<{
  data: import("./types").ObjectView[];
  facets?: Record<string, import("./types").FacetBucket[]>;
  nextPageToken?: string;
  ontologyVersion?: number;
  visibility?: string;
}> {
  const ont = ontologyOverride || cfg.ontology;
  return requestJson(
    QUERY_URL,
    `/api/v1/ontologies/${enc(ont)}/objects/search/hybrid`,
    cfg,
    { method: "POST", body: req, includeScenario: true },
  );
}

export async function interfaceHybridSearch(
  cfg: SessionConfig,
  interfaceType: string,
  req: {
    query: string;
    mode?: "hybrid" | "text" | "semantic";
    where?: unknown;
    highlight?: boolean;
    k?: number;
    pageSize?: number;
    pageToken?: string;
    textWeight?: number;
    vectorWeight?: number;
  },
  ontologyOverride?: string,
): Promise<{
  data: import("./types").ObjectView[];
  facets?: Record<string, import("./types").FacetBucket[]>;
  nextPageToken?: string;
  ontologyVersion?: number;
  visibility?: string;
}> {
  const ont = ontologyOverride || cfg.ontology;
  const sub = req.mode === "text" ? "text" : req.mode === "semantic" ? "semantic" : "hybrid";
  return requestJson(
    QUERY_URL,
    `/api/v1/ontologies/${enc(ont)}/interfaces/${enc(interfaceType)}/search/${sub}`,
    cfg,
    { method: "POST", body: req, includeScenario: true },
  );
}

export async function getObjectWritebackStatus(
  cfg: SessionConfig,
  objectType: string,
  pk: string,
): Promise<import("./types").ObjectWritebackStatus> {
  return requestJson<import("./types").ObjectWritebackStatus>(
    QUERY_URL,
    `/api/v1/ontologies/${enc(cfg.ontology)}/objects/${enc(objectType)}/${enc(pk)}/writeback-status`,
    cfg,
    { includeScenario: true },
  );
}

export async function batchObjectWritebackStatus(
  cfg: SessionConfig,
  objectType: string,
  pks: string[],
): Promise<import("./types").BatchWritebackStatusResult> {
  return requestJson<import("./types").BatchWritebackStatusResult>(
    QUERY_URL,
    `/api/v1/ontologies/${enc(cfg.ontology)}/writeback-status/batch`,
    cfg,
    { method: "POST", body: { objectType, pks }, includeScenario: true },
  );
}

export function simulateAccessImpact(
  cfg: SessionConfig,
  req: AccessSimulateRequest,
): Promise<AccessSimulateResult> {
  return requestJson<AccessSimulateResult>(
    IAM_URL,
    `/api/v1/iam/access/simulate`,
    cfg,
    { method: "POST", body: req },
  );
}

export async function listIAMUsersBrief(
  cfg: SessionConfig,
): Promise<Array<{ id: string; username: string; displayName?: string; groups?: string[]; roles?: string[]; markings?: string[]; effectiveClearance?: string }>> {
  const res = await requestJson<{
    users?: Array<{ id: string; username: string; displayName?: string; groups?: string[]; roles?: string[]; markings?: string[]; effectiveClearance?: string }>;
  }>(IAM_URL, `/api/v1/iam/users`, cfg);
  return res.users ?? [];
}

// ---------- Interactive Protocol Playground (Live JWT REST / GraphQL / MCP) ----------

export interface PlaygroundRestResponse {
  status: number;
  ok: boolean;
  durationMs: number;
  contentType: string;
  bodyText: string;
  bodyJson?: unknown;
  headers: Record<string, string>;
}

export async function executePlaygroundRest(
  cfg: SessionConfig,
  req: {
    service: "query" | "action" | "oms";
    method: "GET" | "POST" | "PUT" | "DELETE";
    path: string;
    body?: unknown;
    justification?: string;
  },
): Promise<PlaygroundRestResponse> {
  const base = req.service === "action" ? ACTION_URL : req.service === "oms" ? OMS_URL : QUERY_URL;
  const hasBody = req.body !== undefined && req.method !== "GET" && req.method !== "DELETE";
  const headers = buildHeaders(cfg, true);
  if (hasBody) {
    headers["Content-Type"] = "application/json";
  }
  if (req.justification?.trim()) {
    headers["X-Onto-Checkpoint-Justification"] = encodeHeaderJustification(req.justification);
  }
  const cleanPath = req.path.startsWith("/") ? req.path : `/${req.path}`;
  const t0 = performance.now();
  const resp = await authorizedFetch(`${base}${cleanPath}`, {
    method: req.method,
    headers,
    body: hasBody ? (typeof req.body === "string" ? req.body : JSON.stringify(req.body)) : undefined,
  });
  const durationMs = Math.round(performance.now() - t0);
  const contentType = resp.headers.get("Content-Type") || "";
  const bodyText = await resp.text();
  let bodyJson: unknown = undefined;
  if (bodyText && contentType.includes("json")) {
    try {
      bodyJson = JSON.parse(bodyText);
    } catch {
      bodyJson = undefined;
    }
  }
  const respHeaders: Record<string, string> = {};
  resp.headers.forEach((v, k) => {
    respHeaders[k] = v;
  });
  return { status: resp.status, ok: resp.ok, durationMs, contentType, bodyText, bodyJson, headers: respHeaders };
}

export interface PlaygroundGraphQLResponse {
  status: number;
  ok: boolean;
  durationMs: number;
  data?: unknown;
  errors?: Array<{ message: string; [k: string]: unknown }>;
  rawText: string;
}

export async function executePlaygroundGraphQL(
  cfg: SessionConfig,
  query: string,
  variables?: Record<string, unknown>,
): Promise<PlaygroundGraphQLResponse> {
  const headers = buildHeaders(cfg, true);
  headers["Content-Type"] = "application/json";
  const url = cfg.ontology
    ? `${GRAPHQL_URL}/api/v1/ontologies/${enc(cfg.ontology)}/graphql`
    : GRAPHQL_URL;
  const t0 = performance.now();
  const resp = await authorizedFetch(url, {
    method: "POST",
    headers,
    body: JSON.stringify({ query, ...(variables ? { variables } : {}) }),
  });
  const durationMs = Math.round(performance.now() - t0);
  const rawText = await resp.text();
  let parsed: { data?: unknown; errors?: Array<{ message: string }> } = {};
  try {
    parsed = JSON.parse(rawText) as { data?: unknown; errors?: Array<{ message: string }> };
  } catch {
    // non-JSON response
  }
  return {
    status: resp.status,
    ok: resp.ok && (!parsed.errors || parsed.errors.length === 0),
    durationMs,
    data: parsed.data,
    errors: parsed.errors,
    rawText,
  };
}

export interface PlaygroundGraphQLSubscriptionEvent {
  id: number;
  event: "next" | "complete" | "error";
  receivedAt: string;
  data?: unknown;
  errors?: Array<{ message: string; [k: string]: unknown }>;
}

/** Streams a W3C GraphQL-over-SSE Subscription operation until completion or AbortSignal cancellation. */
export async function subscribePlaygroundGraphQL(
  cfg: SessionConfig,
  query: string,
  variables: Record<string, unknown> | undefined,
  callbacks: {
    onEvent: (ev: PlaygroundGraphQLSubscriptionEvent) => void;
    onComplete?: () => void;
    onError?: (err: string) => void;
  },
  signal?: AbortSignal,
): Promise<void> {
  const headers = buildHeaders(cfg, true);
  headers["Content-Type"] = "application/json";
  headers["Accept"] = "text/event-stream";
  const url = cfg.ontology
    ? `${GRAPHQL_URL}/api/v1/ontologies/${enc(cfg.ontology)}/graphql`
    : GRAPHQL_URL;
  const resp = await authorizedFetch(url, {
    method: "POST",
    headers,
    body: JSON.stringify({ query, ...(variables ? { variables } : {}) }),
    signal,
  });
  const ct = resp.headers.get("content-type") || "";
  if (!resp.ok || !ct.includes("text/event-stream")) {
    const raw = await resp.text();
    let msg = raw || `HTTP ${resp.status}`;
    try {
      const parsed = JSON.parse(raw) as { errors?: Array<{ message?: string }> };
      if (parsed.errors && parsed.errors.length > 0) {
        msg = parsed.errors.map((e) => e.message || JSON.stringify(e)).join("; ");
      }
    } catch {
      // keep raw text
    }
    callbacks.onError?.(msg);
    return;
  }
  if (!resp.body) {
    callbacks.onComplete?.();
    return;
  }
  const reader = resp.body.getReader();
  const decoder = new TextDecoder("utf-8");
  let buf = "";
  let seqId = 0;
  try {
    while (true) {
      const { done, value } = await reader.read();
      if (done) break;
      buf += decoder.decode(value, { stream: true }).replace(/\r\n/g, "\n");
      let sep: number;
      while ((sep = buf.indexOf("\n\n")) !== -1) {
        const frame = buf.slice(0, sep);
        buf = buf.slice(sep + 2);
        let evName = "message";
        const dataLines: string[] = [];
        for (const line of frame.split("\n")) {
          if (!line || line.startsWith(":")) continue;
          if (line.startsWith("event:")) evName = line.slice(6).trim();
          else if (line.startsWith("data:")) {
            const val = line.slice(5);
            dataLines.push(val.startsWith(" ") ? val.slice(1) : val);
          }
        }
        if (evName === "complete") {
          callbacks.onComplete?.();
          return;
        }
        if (dataLines.length === 0) continue;
        const rawData = dataLines.join("\n");
        try {
          const parsed = JSON.parse(rawData) as { data?: unknown; errors?: Array<{ message: string; [k: string]: unknown }> };
          seqId += 1;
          callbacks.onEvent({
            id: seqId,
            event: parsed.errors && parsed.errors.length > 0 && !parsed.data ? "error" : "next",
            receivedAt: new Date().toISOString(),
            data: parsed.data,
            errors: parsed.errors,
          });
        } catch {
          // ignore malformed keepalive frame
        }
      }
    }
    callbacks.onComplete?.();
  } catch (err) {
    if ((err as Error)?.name === "AbortError") {
      callbacks.onComplete?.();
      return;
    }
    callbacks.onError?.((err as Error)?.message || String(err));
  }
}

export const MCP_PROTOCOL_VERSION = "2026-07-28";

export interface PlaygroundMCPTool {
  name: string;
  description?: string;
  inputSchema?: {
    type?: string;
    properties?: Record<string, { type?: string; description?: string; enum?: unknown[] }>;
    required?: string[];
  };
}

export type PlaygroundMCPVersion = "2026-07-28" | "2025-11-25" | "2025-03-26" | "2024-11-05";

export interface PlaygroundMCPPromptArg {
  name: string;
  description?: string;
  required?: boolean;
}

export interface PlaygroundMCPPrompt {
  name: string;
  title?: string;
  description?: string;
  arguments?: PlaygroundMCPPromptArg[];
}

export interface PlaygroundMCPResponse {
  status: number;
  ok: boolean;
  durationMs: number;
  result?: Record<string, unknown>;
  error?: { code: number; message: string; data?: unknown };
  sessionId?: string;
  protocolVersion?: string;
  rawText: string;
}

export async function callPlaygroundMCP(
  cfg: SessionConfig,
  method:
    | "initialize"
    | "notifications/initialized"
    | "ping"
    | "server/discover"
    | "tools/list"
    | "tools/call"
    | "prompts/list"
    | "prompts/get"
    | "resources/list"
    | "resources/read"
    | "resources/subscribe"
    | "resources/unsubscribe",
  params: Record<string, unknown> = {},
  opts?: { protocolVersion?: PlaygroundMCPVersion; sessionId?: string },
): Promise<PlaygroundMCPResponse> {
  const version: PlaygroundMCPVersion = opts?.protocolVersion ?? MCP_PROTOCOL_VERSION;
  const isStateless = version === "2026-07-28";
  const headers = buildHeaders(cfg, true);
  headers["Content-Type"] = "application/json";
  headers["MCP-Protocol-Version"] = version;
  if (opts?.sessionId) {
    headers["Mcp-Session-Id"] = opts.sessionId;
  }
  if (isStateless && method !== "initialize" && method !== "notifications/initialized") {
    headers["Mcp-Method"] = method;
    if ((method === "tools/call" || method === "prompts/get") && typeof params.name === "string" && params.name) {
      headers["Mcp-Name"] = params.name;
    } else if (
      (method === "resources/read" || method === "resources/subscribe" || method === "resources/unsubscribe") &&
      typeof params.uri === "string" &&
      params.uri
    ) {
      headers["Mcp-Name"] = params.uri;
    }
  }
  const url = cfg.ontology
    ? `${MCP_URL}/api/v1/ontologies/${enc(cfg.ontology)}/mcp`
    : `${MCP_URL}/mcp`;

  const isNotif = method === "notifications/initialized";
  const rpcPayload: Record<string, unknown> = {
    jsonrpc: "2.0",
    method,
  };
  if (!isNotif) {
    rpcPayload.id = `pg-${Date.now()}`;
  }
  if (method === "initialize") {
    rpcPayload.params = {
      protocolVersion: version,
      capabilities: { elicitation: {} },
      clientInfo: { name: "ontology-console-playground", version: "1.0.0" },
      ...params,
    };
  } else if (!isNotif) {
    rpcPayload.params = isStateless
      ? {
          ...params,
          _meta: {
            "io.modelcontextprotocol/protocolVersion": version,
            "io.modelcontextprotocol/clientInfo": { name: "ontology-console-playground", version: "1.0.0" },
            "io.modelcontextprotocol/clientCapabilities": { elicitation: {} },
          },
        }
      : params;
  }
  const t0 = performance.now();
  const resp = await authorizedFetch(url, {
    method: "POST",
    headers,
    body: JSON.stringify(rpcPayload),
  });
  const durationMs = Math.round(performance.now() - t0);
  const rawText = await resp.text();
  let parsed: { result?: Record<string, unknown>; error?: { code: number; message: string; data?: unknown } } = {};
  try {
    parsed = JSON.parse(rawText) as typeof parsed;
  } catch {
    // non-JSON response (e.g., 202 Accepted)
  }
  return {
    status: resp.status,
    ok: resp.ok && !parsed.error,
    durationMs,
    result: parsed.result,
    error: parsed.error,
    sessionId: resp.headers.get("Mcp-Session-Id") ?? opts?.sessionId,
    protocolVersion: resp.headers.get("MCP-Protocol-Version") ?? version,
    rawText,
  };
}

export async function closePlaygroundMCPSession(
  cfg: SessionConfig,
  sessionId: string,
): Promise<{ status: number; ok: boolean; durationMs: number }> {
  const headers = buildHeaders(cfg, true);
  headers["Mcp-Session-Id"] = sessionId;
  const url = cfg.ontology
    ? `${MCP_URL}/api/v1/ontologies/${enc(cfg.ontology)}/mcp`
    : `${MCP_URL}/mcp`;
  const t0 = performance.now();
  const resp = await authorizedFetch(url, { method: "DELETE", headers });
  const durationMs = Math.round(performance.now() - t0);
  return { status: resp.status, ok: resp.ok, durationMs };
}

// ============================================================================
// Action ApplyBatch, Vertex Graph Algorithms/Views & Live Watermarked Reports
// ============================================================================

export function applyActionBatch(
  cfg: SessionConfig,
  actionName: string,
  requests: Array<{ parameters: Record<string, unknown>; ontologyVersion?: number }>,
  options: { atomic?: boolean } = {},
): Promise<ApplyBatchResponse> {
  return requestJson<ApplyBatchResponse>(
    ACTION_URL,
    `/api/v1/ontologies/${enc(cfg.ontology)}/actions/${enc(actionName)}/applyBatch`,
    cfg,
    {
      method: "POST",
      body: { atomic: Boolean(options.atomic), requests },
      includeScenario: true,
    },
  );
}

export function findGraphShortestPath(
  cfg: SessionConfig,
  req: ShortestPathRequest,
): Promise<ShortestPathResult> {
  return requestJson<ShortestPathResult>(
    QUERY_URL,
    `/api/v1/ontologies/${enc(cfg.ontology)}/graph/shortestPath`,
    cfg,
    { method: "POST", body: req, includeScenario: true },
  );
}

export function getGraphTimeline(
  cfg: SessionConfig,
  req: { nodes: GraphNodeRef[]; from?: string; to?: string; limit?: number },
): Promise<GraphTimelineResult> {
  return requestJson<GraphTimelineResult>(
    QUERY_URL,
    `/api/v1/ontologies/${enc(cfg.ontology)}/graph/timeline`,
    cfg,
    { method: "POST", body: req, includeScenario: true },
  );
}

export async function listVertexGraphViews(
  cfg: SessionConfig,
  filter?: { q?: string; visibility?: string },
): Promise<VertexGraphView[]> {
  const params = new URLSearchParams();
  if (filter?.q) params.set("q", filter.q);
  if (filter?.visibility) params.set("visibility", filter.visibility);
  const qs = params.toString() ? `?${params.toString()}` : "";
  const res = await requestJson<{ data?: VertexGraphView[] }>(
    QUERY_URL,
    `/api/v1/ontologies/${enc(cfg.ontology)}/graphViews${qs}`,
    cfg,
  );
  return res.data ?? [];
}

export function createVertexGraphView(
  cfg: SessionConfig,
  body: {
    name: string;
    description?: string;
    tags?: string[];
    visibility?: string;
    state: Record<string, unknown>;
    shares?: SavedObjectSetShare[];
  },
): Promise<VertexGraphView> {
  return requestJson<VertexGraphView>(
    QUERY_URL,
    `/api/v1/ontologies/${enc(cfg.ontology)}/graphViews`,
    cfg,
    { method: "POST", body },
  );
}

export function getVertexGraphView(cfg: SessionConfig, viewId: string): Promise<VertexGraphView> {
  return requestJson<VertexGraphView>(
    QUERY_URL,
    `/api/v1/ontologies/${enc(cfg.ontology)}/graphViews/${enc(viewId)}`,
    cfg,
  );
}

export function updateVertexGraphView(
  cfg: SessionConfig,
  viewId: string,
  body: {
    name?: string;
    description?: string;
    tags?: string[];
    visibility?: string;
    state?: Record<string, unknown>;
  },
): Promise<VertexGraphView> {
  return requestJson<VertexGraphView>(
    QUERY_URL,
    `/api/v1/ontologies/${enc(cfg.ontology)}/graphViews/${enc(viewId)}`,
    cfg,
    { method: "PUT", body },
  );
}

export async function deleteVertexGraphView(cfg: SessionConfig, viewId: string): Promise<void> {
  await requestJson<unknown>(
    QUERY_URL,
    `/api/v1/ontologies/${enc(cfg.ontology)}/graphViews/${enc(viewId)}`,
    cfg,
    { method: "DELETE" },
  );
}

export async function replaceVertexGraphViewShares(
  cfg: SessionConfig,
  viewId: string,
  shares: SavedObjectSetShare[],
  visibility?: string,
): Promise<SavedObjectSetShare[]> {
  const res = await requestJson<{ data?: SavedObjectSetShare[] }>(
    QUERY_URL,
    `/api/v1/ontologies/${enc(cfg.ontology)}/graphViews/${enc(viewId)}/shares`,
    cfg,
    { method: "PUT", body: { shares, visibility } },
  );
  return res.data ?? [];
}

export async function listLiveReports(
  cfg: SessionConfig,
  filter?: { q?: string; visibility?: string },
): Promise<LiveReport[]> {
  const params = new URLSearchParams();
  if (filter?.q) params.set("q", filter.q);
  if (filter?.visibility) params.set("visibility", filter.visibility);
  const qs = params.toString() ? `?${params.toString()}` : "";
  const res = await requestJson<{ data?: LiveReport[] }>(
    QUERY_URL,
    `/api/v1/ontologies/${enc(cfg.ontology)}/reports${qs}`,
    cfg,
  );
  return res.data ?? [];
}

export function createLiveReport(
  cfg: SessionConfig,
  body: {
    title: string;
    description?: string;
    tags?: string[];
    visibility?: string;
    parameters?: LiveReportParameter[];
    sections: LiveReportSection[];
    shares?: SavedObjectSetShare[];
  },
): Promise<LiveReport> {
  return requestJson<LiveReport>(
    QUERY_URL,
    `/api/v1/ontologies/${enc(cfg.ontology)}/reports`,
    cfg,
    { method: "POST", body },
  );
}

export function getLiveReport(cfg: SessionConfig, reportId: string): Promise<LiveReport> {
  return requestJson<LiveReport>(
    QUERY_URL,
    `/api/v1/ontologies/${enc(cfg.ontology)}/reports/${enc(reportId)}`,
    cfg,
  );
}

export function updateLiveReport(
  cfg: SessionConfig,
  reportId: string,
  body: {
    title?: string;
    description?: string;
    tags?: string[];
    visibility?: string;
    parameters?: LiveReportParameter[];
    sections?: LiveReportSection[];
  },
): Promise<LiveReport> {
  return requestJson<LiveReport>(
    QUERY_URL,
    `/api/v1/ontologies/${enc(cfg.ontology)}/reports/${enc(reportId)}`,
    cfg,
    { method: "PUT", body },
  );
}

export async function deleteLiveReport(cfg: SessionConfig, reportId: string): Promise<void> {
  await requestJson<unknown>(
    QUERY_URL,
    `/api/v1/ontologies/${enc(cfg.ontology)}/reports/${enc(reportId)}`,
    cfg,
    { method: "DELETE" },
  );
}

export async function replaceLiveReportShares(
  cfg: SessionConfig,
  reportId: string,
  shares: SavedObjectSetShare[],
  visibility?: string,
): Promise<SavedObjectSetShare[]> {
  const res = await requestJson<{ data?: SavedObjectSetShare[] }>(
    QUERY_URL,
    `/api/v1/ontologies/${enc(cfg.ontology)}/reports/${enc(reportId)}/shares`,
    cfg,
    { method: "PUT", body: { shares, visibility } },
  );
  return res.data ?? [];
}

export function renderLiveReport(
  cfg: SessionConfig,
  reportId: string,
  parameters?: Record<string, unknown>,
): Promise<EvaluatedLiveReport> {
  return requestJson<EvaluatedLiveReport>(
    QUERY_URL,
    `/api/v1/ontologies/${enc(cfg.ontology)}/reports/${enc(reportId)}/render`,
    cfg,
    { method: "POST", body: parameters && Object.keys(parameters).length > 0 ? { parameters } : {}, includeScenario: true },
  );
}

export async function exportLiveReportPDF(
  cfg: SessionConfig,
  reportId: string,
  justification?: string,
  parameters?: Record<string, unknown>,
): Promise<ReportPDFExportResult> {
  const headers = buildHeaders(cfg, true);
  headers["Content-Type"] = "application/json";
  if (justification && justification.trim()) {
    headers["X-Onto-Checkpoint-Justification"] = encodeHeaderJustification(justification.trim());
  }
  const resp = await authorizedFetch(
    `${QUERY_URL}/api/v1/ontologies/${enc(cfg.ontology)}/reports/${enc(reportId)}/export-pdf`,
    {
      method: "POST",
      headers,
      body: JSON.stringify({
        justification: justification?.trim() || undefined,
        parameters: parameters && Object.keys(parameters).length > 0 ? parameters : undefined,
      }),
    },
  );
  if (!resp.ok) {
    let code = `HTTP_${resp.status}`;
    let msg = resp.statusText || "PDF export failed";
    try {
      const errBody = (await resp.json()) as { errorCode?: string; message?: string };
      if (errBody.errorCode) code = errBody.errorCode;
      if (errBody.message) msg = errBody.message;
    } catch {
      // ignore non-json error
    }
    throw new ApiError(resp.status, code, msg);
  }
  const blob = await resp.blob();
  const disp = resp.headers.get("Content-Disposition") || "";
  const match = disp.match(/filename="?([^"]+)"?/i);
  const filename = match?.[1] || `${reportId}.pdf`;
  const redactedRaw = resp.headers.get("X-Onto-Export-Redacted-Columns") || "";
  return {
    blob,
    filename,
    exportId: resp.headers.get("X-Onto-Export-Id") || "",
    watermark: resp.headers.get("X-Onto-Export-Watermark") || "",
    rowCount: Number(resp.headers.get("X-Onto-Export-Row-Count") || "0"),
    redactedColumns: redactedRaw ? redactedRaw.split(",").map((s) => s.trim()).filter(Boolean) : [],
  };
}

export async function generateLiveReportDossiers(
  cfg: SessionConfig,
  reportId: string,
  req: GenerateReportDossiersRequest,
  justification?: string,
): Promise<ReportDossierExportResult> {
  const headers = buildHeaders(cfg, true);
  headers["Content-Type"] = "application/json";
  const effectiveJust = (justification || req.justification || "").trim();
  if (effectiveJust) {
    headers["X-Onto-Checkpoint-Justification"] = encodeHeaderJustification(effectiveJust);
  }
  const resp = await authorizedFetch(
    `${QUERY_URL}/api/v1/ontologies/${enc(cfg.ontology)}/reports/${enc(reportId)}/generate-dossiers`,
    {
      method: "POST",
      headers,
      body: JSON.stringify({ ...req, justification: effectiveJust || undefined }),
    },
  );
  if (!resp.ok) {
    let code = `HTTP_${resp.status}`;
    let msg = resp.statusText || "Dossier export failed";
    try {
      const errBody = (await resp.json()) as { errorCode?: string; message?: string };
      if (errBody.errorCode) code = errBody.errorCode;
      if (errBody.message) msg = errBody.message;
    } catch {
      // ignore
    }
    throw new ApiError(resp.status, code, msg);
  }
  const blob = await resp.blob();
  const disp = resp.headers.get("Content-Disposition") || "";
  const match = disp.match(/filename="?([^"]+)"?/i);
  const contentType = resp.headers.get("Content-Type") || "application/pdf";
  const ext = contentType.includes("zip") ? "zip" : "pdf";
  const filename = match?.[1] || `${reportId}_dossier.${ext}`;
  const redactedRaw = resp.headers.get("X-Onto-Export-Redacted-Columns") || "";
  return {
    blob,
    filename,
    contentType,
    dossierJobId: resp.headers.get("X-Onto-Dossier-Job-Id") || "",
    exportId: resp.headers.get("X-Onto-Export-Id") || "",
    watermark: resp.headers.get("X-Onto-Export-Watermark") || "",
    objectCount: Number(resp.headers.get("X-Onto-Export-Row-Count") || "1"),
    redactedColumns: redactedRaw ? redactedRaw.split(",").map((s) => s.trim()).filter(Boolean) : [],
  };
}

export async function listLiveReportDossierJobs(
  cfg: SessionConfig,
  reportId: string,
): Promise<LiveReportDossierJob[]> {
  const res = await requestJson<{ data?: LiveReportDossierJob[] }>(
    QUERY_URL,
    `/api/v1/ontologies/${enc(cfg.ontology)}/reports/${enc(reportId)}/dossier-jobs`,
    cfg,
  );
  return res.data ?? [];
}

export async function applyHeterogeneousActionBatch(
  cfg: SessionConfig,
  requests: Array<{
    actionType: string;
    stepId?: string;
    parameters: Record<string, unknown>;
    idempotencyKey?: string;
  }>,
  options?: { atomic?: boolean; returnEdits?: boolean; scenarioId?: string },
): Promise<{
  atomic: boolean;
  succeeded: number;
  failed: number;
  results: Array<{
    index: number;
    stepId?: string;
    status?: string;
    actionRid?: string;
    errorCode?: string;
    message?: string;
  }>;
}> {
  const effectiveCfg = options?.scenarioId ? { ...cfg, scenarioId: options.scenarioId } : cfg;
  const atomic = effectiveCfg.scenarioId ? false : (options?.atomic ?? true);
  const raw = await requestJson<{
    atomic?: boolean;
    succeeded?: number;
    failed?: number;
    results?: Array<{
      index: number;
      stepId?: string;
      status?: string;
      actionRid?: string;
      errorCode?: string;
      message?: string;
      result?: { actionRid?: string; status?: string };
      error?: { errorCode?: string; message?: string };
    }>;
  }>(
    ACTION_URL,
    `/api/v1/ontologies/${enc(cfg.ontology)}/actions/applyBatch`,
    effectiveCfg,
    {
      method: "POST",
      body: {
        atomic,
        returnEdits: options?.returnEdits ?? false,
        requests,
      },
      includeScenario: true,
    },
  );
  const list = (raw.results ?? []).map((item) => ({
    index: item.index,
    stepId: item.stepId,
    status: item.status ?? item.result?.status,
    actionRid: item.actionRid ?? item.result?.actionRid,
    errorCode: item.errorCode ?? item.error?.errorCode,
    message: item.message ?? item.error?.message,
  }));
  const failed = typeof raw.failed === "number" ? raw.failed : list.filter((r) => Boolean(r.errorCode || r.message)).length;
  const succeeded = typeof raw.succeeded === "number" ? raw.succeeded : list.length - failed;
  return {
    atomic: Boolean(raw.atomic ?? atomic),
    succeeded,
    failed,
    results: list,
  };
}

export async function listLiveReportSubscriptions(
  cfg: SessionConfig,
  reportId: string,
): Promise<LiveReportSubscription[]> {
  const res = await requestJson<{ data?: LiveReportSubscription[] }>(
    QUERY_URL,
    `/api/v1/ontologies/${enc(cfg.ontology)}/reports/${enc(reportId)}/subscriptions`,
    cfg,
  );
  return res.data ?? [];
}

export function createLiveReportSubscription(
  cfg: SessionConfig,
  reportId: string,
  body: CreateLiveReportSubscriptionInput,
): Promise<LiveReportSubscription> {
  return requestJson<LiveReportSubscription>(
    QUERY_URL,
    `/api/v1/ontologies/${enc(cfg.ontology)}/reports/${enc(reportId)}/subscriptions`,
    cfg,
    { method: "POST", body },
  );
}

export function updateLiveReportSubscription(
  cfg: SessionConfig,
  reportId: string,
  subscriptionId: string,
  body: Partial<CreateLiveReportSubscriptionInput>,
): Promise<LiveReportSubscription> {
  return requestJson<LiveReportSubscription>(
    QUERY_URL,
    `/api/v1/ontologies/${enc(cfg.ontology)}/reports/${enc(reportId)}/subscriptions/${enc(subscriptionId)}`,
    cfg,
    { method: "PUT", body },
  );
}

export function deleteLiveReportSubscription(
  cfg: SessionConfig,
  reportId: string,
  subscriptionId: string,
): Promise<{ deleted: boolean }> {
  return requestJson<{ deleted: boolean }>(
    QUERY_URL,
    `/api/v1/ontologies/${enc(cfg.ontology)}/reports/${enc(reportId)}/subscriptions/${enc(subscriptionId)}`,
    cfg,
    { method: "DELETE" },
  );
}

export function runLiveReportSubscription(
  cfg: SessionConfig,
  reportId: string,
  subscriptionId: string,
): Promise<ReportSubscriptionRunResult> {
  return requestJson<ReportSubscriptionRunResult>(
    QUERY_URL,
    `/api/v1/ontologies/${enc(cfg.ontology)}/reports/${enc(reportId)}/subscriptions/${enc(subscriptionId)}/run`,
    cfg,
    { method: "POST", body: {} },
  );
}

export async function listLiveReportSnapshots(
  cfg: SessionConfig,
  reportId: string,
): Promise<LiveReportSnapshot[]> {
  const res = await requestJson<{ data?: LiveReportSnapshot[] }>(
    QUERY_URL,
    `/api/v1/ontologies/${enc(cfg.ontology)}/reports/${enc(reportId)}/snapshots`,
    cfg,
  );
  return res.data ?? [];
}

export async function downloadLiveReportSnapshot(
  cfg: SessionConfig,
  snapshotId: string,
): Promise<{ blob: Blob; filename: string; watermark: string; sha256: string }> {
  const headers = buildHeaders(cfg, true);
  const resp = await authorizedFetch(
    `${QUERY_URL}/api/v1/ontologies/${enc(cfg.ontology)}/reports/snapshots/${enc(snapshotId)}/download`,
    { method: "GET", headers },
  );
  if (!resp.ok) {
    let code = `HTTP_${resp.status}`;
    let msg = resp.statusText || "Snapshot download failed";
    try {
      const errBody = (await resp.json()) as { errorCode?: string; message?: string };
      if (errBody.errorCode) code = errBody.errorCode;
      if (errBody.message) msg = errBody.message;
    } catch {
      // ignore non-json error
    }
    throw new ApiError(resp.status, code, msg);
  }
  const blob = await resp.blob();
  const disp = resp.headers.get("Content-Disposition") || "";
  const match = disp.match(/filename="?([^"]+)"?/i);
  const filename = match?.[1] || `${snapshotId}.pdf`;
  return {
    blob,
    filename,
    watermark: resp.headers.get("X-Onto-Export-Watermark") || "",
    sha256: resp.headers.get("X-Report-SHA256") || "",
  };
}

// ---------- Dataset Cascade Orchestration & Controlled Backfill APIs ----------

export function getOrchestrationGraph(cfg: SessionConfig): Promise<OrchestrationGraph> {
  return requestJson<OrchestrationGraph>(
    OMS_URL,
    `/api/v1/ontologies/${enc(cfg.ontology)}/pipelines/orchestration/graph`,
    cfg,
  );
}

export async function listOrchestrationEvents(
  cfg: SessionConfig,
  opts?: { status?: string; limit?: number },
): Promise<OrchestrationEventRecord[]> {
  const qs = new URLSearchParams();
  if (opts?.status) qs.set("status", opts.status);
  if (opts?.limit) qs.set("limit", String(opts.limit));
  const suffix = qs.toString() ? `?${qs.toString()}` : "";
  const res = await requestJson<{ events?: OrchestrationEventRecord[] }>(
    OMS_URL,
    `/api/v1/ontologies/${enc(cfg.ontology)}/pipelines/orchestration/events${suffix}`,
    cfg,
  );
  return res.events ?? [];
}

export function dispatchOrchestrationEvents(
  cfg: SessionConfig,
  body?: { datasetName?: string; snapshotId?: string },
): Promise<{ ontology: string; enqueued: number; dispatched: number }> {
  return requestJson(
    OMS_URL,
    `/api/v1/ontologies/${enc(cfg.ontology)}/pipelines/orchestration/dispatch`,
    cfg,
    { method: "POST", body: body ?? {} },
  );
}

export function planPipelineBackfill(
  cfg: SessionConfig,
  req: {
    rootDataset?: string;
    targetPipelineId?: string;
    fromSnapshotId?: string;
    toSnapshotId?: string;
  },
): Promise<BackfillPlan> {
  return requestJson<BackfillPlan>(
    OMS_URL,
    `/api/v1/ontologies/${enc(cfg.ontology)}/pipelines/backfill/plan`,
    cfg,
    { method: "POST", body: req },
  );
}

export function runPipelineBackfill(
  cfg: SessionConfig,
  req: {
    rootDataset?: string;
    targetPipelineId?: string;
    fromSnapshotId?: string;
    toSnapshotId?: string;
  },
): Promise<BackfillJobRecord> {
  return requestJson<BackfillJobRecord>(
    OMS_URL,
    `/api/v1/ontologies/${enc(cfg.ontology)}/pipelines/backfill/run`,
    cfg,
    { method: "POST", body: req },
  );
}

export async function listPipelineBackfills(cfg: SessionConfig, limit = 30): Promise<BackfillJobRecord[]> {
  const res = await requestJson<{ jobs?: BackfillJobRecord[] }>(
    OMS_URL,
    `/api/v1/ontologies/${enc(cfg.ontology)}/pipelines/backfill?limit=${limit}`,
    cfg,
  );
  return res.jobs ?? [];
}

export function cancelPipelineBackfill(cfg: SessionConfig, jobId: string): Promise<BackfillJobRecord> {
  return requestJson<BackfillJobRecord>(
    OMS_URL,
    `/api/v1/ontologies/${enc(cfg.ontology)}/pipelines/backfill/${enc(jobId)}/cancel`,
    cfg,
    { method: "POST", body: {} },
  );
}

export function resumePipelineBackfill(cfg: SessionConfig, jobId: string): Promise<BackfillJobRecord> {
  return requestJson<BackfillJobRecord>(
    OMS_URL,
    `/api/v1/ontologies/${enc(cfg.ontology)}/pipelines/backfill/${enc(jobId)}/resume`,
    cfg,
    { method: "POST", body: {} },
  );
}

// ---------- SAML 2.0 Enterprise SP & Multi-Tenant Lifecycle / Quota Governance ----------

export function samlMetadataUrl(providerId: string): string {
  return `${IAM_URL}/iam/saml/${enc(providerId)}/metadata`;
}

export function importSAMLMetadata(
  cfg: SessionConfig,
  providerId: string,
  payload: { metadataXml?: string; metadataUrl?: string },
): Promise<SAMLMetadataImportResult> {
  return requestJson<SAMLMetadataImportResult>(
    IAM_URL,
    `/api/v1/iam/providers/${enc(providerId)}/saml/import-metadata`,
    cfg,
    { method: "POST", body: payload },
  );
}

export async function discoverIdentityProviders(
  cfg: SessionConfig,
  payload: { email?: string; orgSlug?: string },
): Promise<ProviderDiscoveryMatch[]> {
  const res = await requestJson<{ providers?: ProviderDiscoveryMatch[] }>(
    IAM_URL,
    `/api/v1/iam/providers/discover`,
    cfg,
    { method: "POST", body: payload },
  );
  return res.providers ?? [];
}

export function onboardOrganization(
  cfg: SessionConfig,
  payload: {
    id: string;
    name: string;
    displayName: string;
    description?: string;
    allowedOntologies?: string[];
    mfaRequired?: boolean;
    adminUsername: string;
    adminEmail?: string;
    adminDisplayName?: string;
    adminPassword: string;
    retentionDays?: number;
    justification?: string;
    quota?: Partial<OrganizationQuota>;
  },
): Promise<{
  organization: Record<string, unknown>;
  quota: OrganizationQuota;
  receipt: OrganizationLifecycleReceipt;
}> {
  return requestJson(IAM_URL, `/api/v1/iam/organizations/onboard`, cfg, {
    method: "POST",
    body: payload,
  });
}

export function suspendOrganization(
  cfg: SessionConfig,
  orgId: string,
  reason: string,
): Promise<{ organization: Record<string, unknown>; receipt: OrganizationLifecycleReceipt; revoked: { sessions: number; pats: number } }> {
  return requestJson(IAM_URL, `/api/v1/iam/organizations/${enc(orgId)}/suspend`, cfg, {
    method: "POST",
    body: { reason },
  });
}

export function resumeOrganization(
  cfg: SessionConfig,
  orgId: string,
  justification: string,
): Promise<{ organization: Record<string, unknown>; receipt: OrganizationLifecycleReceipt }> {
  return requestJson(IAM_URL, `/api/v1/iam/organizations/${enc(orgId)}/resume`, cfg, {
    method: "POST",
    body: { justification },
  });
}

export function offboardOrganization(
  cfg: SessionConfig,
  orgId: string,
  confirmOrgId: string,
  justification: string,
): Promise<{ organization: Record<string, unknown>; receipt: OrganizationLifecycleReceipt }> {
  return requestJson(IAM_URL, `/api/v1/iam/organizations/${enc(orgId)}/offboard`, cfg, {
    method: "POST",
    headers: { "X-Checkpoint-Justification": justification },
    body: { confirmOrgId, justification },
  });
}

export function getOrganizationQuota(
  cfg: SessionConfig,
  orgId: string,
): Promise<{ quota: OrganizationQuota; usage: OrganizationUsage; warnings?: string[] }> {
  return requestJson(IAM_URL, `/api/v1/iam/organizations/${enc(orgId)}/quota`, cfg);
}

export function updateOrganizationQuota(
  cfg: SessionConfig,
  orgId: string,
  quota: Partial<OrganizationQuota>,
): Promise<{ quota: OrganizationQuota }> {
  return requestJson(IAM_URL, `/api/v1/iam/organizations/${enc(orgId)}/quota`, cfg, {
    method: "PUT",
    body: quota,
  });
}

export async function listOrganizationLifecycleReceipts(
  cfg: SessionConfig,
  orgId?: string,
): Promise<OrganizationLifecycleReceipt[]> {
  const path = orgId
    ? `/api/v1/iam/organizations/${enc(orgId)}/lifecycle-receipts`
    : `/api/v1/iam/organizations/lifecycle-receipts`;
  const res = await requestJson<{ receipts?: OrganizationLifecycleReceipt[] }>(IAM_URL, path, cfg);
  return res.receipts ?? [];
}

// ---------- Carbon Operational Portal APIs ----------

export function getMyPortal(cfg: SessionConfig): Promise<PortalMeResponse> {
  return requestJson<PortalMeResponse>(OMS_URL, `/api/v1/portal/me`, cfg);
}

export async function searchPortalAssets(
  cfg: SessionConfig,
  q: string,
): Promise<{ query: string; hits: PortalSearchHit[] }> {
  const qs = q.trim() ? `?q=${encodeURIComponent(q.trim())}` : "";
  const res = await requestJson<{ query?: string; hits?: PortalSearchHit[] }>(
    OMS_URL,
    `/api/v1/portal/search${qs}`,
    cfg,
  );
  return { query: res.query ?? q, hits: res.hits ?? [] };
}

export async function listPortalWorkspaces(cfg: SessionConfig): Promise<PortalWorkspace[]> {
  const res = await requestJson<{ workspaces?: PortalWorkspace[] }>(OMS_URL, `/api/v1/portal/workspaces`, cfg);
  return res.workspaces ?? [];
}

export function createPortalWorkspace(
  cfg: SessionConfig,
  payload: Partial<PortalWorkspace>,
): Promise<PortalWorkspace> {
  return requestJson<PortalWorkspace>(OMS_URL, `/api/v1/portal/workspaces`, cfg, {
    method: "POST",
    body: payload,
  });
}

export function updatePortalWorkspace(
  cfg: SessionConfig,
  id: string,
  payload: Partial<PortalWorkspace>,
): Promise<PortalWorkspace> {
  return requestJson<PortalWorkspace>(OMS_URL, `/api/v1/portal/workspaces/${enc(id)}`, cfg, {
    method: "PUT",
    body: payload,
  });
}

export function deletePortalWorkspace(
  cfg: SessionConfig,
  id: string,
): Promise<{ deleted: string }> {
  return requestJson<{ deleted: string }>(OMS_URL, `/api/v1/portal/workspaces/${enc(id)}`, cfg, {
    method: "DELETE",
  });
}

// ---------- High-Order Quiver Formula & Vertex What-If Propagation ----------

export function evaluateTimeSeriesFormula(
  cfg: SessionConfig,
  body: {
    series: TimeSeriesFormulaRef[];
    from?: string;
    to?: string;
    limit?: number;
    steps: TimeSeriesFormulaStep[];
  },
): Promise<TimeSeriesFormulaResult> {
  return requestJson<TimeSeriesFormulaResult>(
    QUERY_URL,
    `/api/v1/ontologies/${enc(cfg.ontology)}/timeseries/formula`,
    cfg,
    { method: "POST", body },
  );
}

export function rollupTimeSeries(
  cfg: SessionConfig,
  body: TimeSeriesRollupRequest,
): Promise<TimeSeriesRollupResult> {
  return requestJson<TimeSeriesRollupResult>(
    QUERY_URL,
    `/api/v1/ontologies/${enc(cfg.ontology)}/timeseries/rollup`,
    cfg,
    { method: "POST", body },
  );
}

export function analyzeProcessFlow(
  cfg: SessionConfig,
  body: ProcessAnalyzeRequest,
  scenarioOverride?: string,
): Promise<ProcessAnalyzeResponse> {
  const effectiveCfg =
    scenarioOverride !== undefined ? { ...cfg, scenarioId: scenarioOverride } : cfg;
  return requestJson<ProcessAnalyzeResponse>(
    QUERY_URL,
    `/api/v1/ontologies/${enc(effectiveCfg.ontology)}/process/analyze`,
    effectiveCfg,
    { method: "POST", body },
  );
}

export function propagateGraph(
  cfg: SessionConfig,
  body: {
    scenarioId?: string;
    seedOverrides: PropagationSeedOverride[];
    rules: PropagationRule[];
    maxHops?: number;
    maxNodes?: number;
    applyToScenario?: boolean;
  },
): Promise<GraphPropagateResult> {
  return requestJson<GraphPropagateResult>(
    QUERY_URL,
    `/api/v1/ontologies/${enc(cfg.ontology)}/graph/propagate`,
    cfg,
    { method: "POST", body },
  );
}

// ---------- AIP Execution Trace Waterfall Debugger & Branch-Only YAML Modeling Copilot ----------

export async function listOntologyTraces(
  cfg: SessionConfig,
  opts: { kind?: string; sessionId?: string; status?: string; limit?: number } = {},
): Promise<import("./types").ExecutionTrace[]> {
  const qs = new URLSearchParams();
  if (opts.kind) qs.set("kind", opts.kind);
  if (opts.sessionId) qs.set("sessionId", opts.sessionId);
  if (opts.status) qs.set("status", opts.status);
  if (opts.limit) qs.set("limit", String(opts.limit));
  const q = qs.toString() ? `?${qs.toString()}` : "";
  const res = await requestJson<{ traces?: import("./types").ExecutionTrace[] }>(
    AGENT_URL,
    `/api/v1/ontologies/${enc(cfg.ontology)}/traces${q}`,
    cfg,
  );
  return res.traces ?? [];
}

export function getOntologyTrace(
  cfg: SessionConfig,
  traceId: string,
): Promise<import("./types").TraceDetail> {
  return requestJson<import("./types").TraceDetail>(
    AGENT_URL,
    `/api/v1/ontologies/${enc(cfg.ontology)}/traces/${enc(traceId)}`,
    cfg,
  );
}

export function replayOntologyTrace(
  cfg: SessionConfig,
  traceId: string,
  body: import("./types").TraceReplayRequest,
): Promise<import("./types").TraceReplayResult> {
  return requestJson<import("./types").TraceReplayResult>(
    AGENT_URL,
    `/api/v1/ontologies/${enc(cfg.ontology)}/traces/${enc(traceId)}/replay`,
    cfg,
    { method: "POST", body },
  );
}

export function exportTraceToEvalCase(
  cfg: SessionConfig,
  traceId: string,
  body: { suiteId?: string; suiteName?: string; caseId?: string; description?: string },
): Promise<import("./types").TraceExportEvalResult> {
  return requestJson<import("./types").TraceExportEvalResult>(
    AGENT_URL,
    `/api/v1/ontologies/${enc(cfg.ontology)}/traces/${enc(traceId)}/export-eval-case`,
    cfg,
    { method: "POST", body },
  );
}

export function proposeBranchCopilot(
  cfg: SessionConfig,
  branch: string,
  body: import("./types").BranchCopilotRequest,
): Promise<import("./types").BranchCopilotResponse> {
  return requestJson<import("./types").BranchCopilotResponse>(
    OMS_URL,
    `/api/v1/ontologies/${enc(cfg.ontology)}/branches/${enc(branch)}/copilot/propose`,
    cfg,
    { method: "POST", body },
  );
}

export function discoverConnectorMetadata(
  cfg: SessionConfig,
  connector: string,
  body: import("./types").HyperAutoDiscoverRequest = {},
): Promise<import("./types").HyperAutoDiscoveryReport> {
  return requestJson<import("./types").HyperAutoDiscoveryReport>(
    OMS_URL,
    `/api/v1/ontologies/${enc(cfg.ontology)}/connectors/${enc(connector)}/discover`,
    cfg,
    { method: "POST", body },
  );
}

export function bootstrapBranchHyperAuto(
  cfg: SessionConfig,
  branch: string,
  body: import("./types").HyperAutoBootstrapRequest,
): Promise<import("./types").HyperAutoBootstrapResponse> {
  const escapedBranch = branch
    .split("/")
    .map((seg) => enc(seg))
    .join("/");
  return requestJson<import("./types").HyperAutoBootstrapResponse>(
    OMS_URL,
    `/api/v1/ontologies/${enc(cfg.ontology)}/branches/${escapedBranch}/hyperauto/bootstrap`,
    cfg,
    { method: "POST", body },
  );
}

// ---------- Workshop Zero-Cache Saved Views ----------

export async function listWorkshopSavedViews(
  cfg: SessionConfig,
  opts: { appName?: string; pageId?: string } = {},
): Promise<WorkshopSavedView[]> {
  const qs = new URLSearchParams();
  if (opts.appName) qs.set("appName", opts.appName);
  if (opts.pageId) qs.set("pageId", opts.pageId);
  const q = qs.toString() ? `?${qs.toString()}` : "";
  const res = await requestJson<{ data?: WorkshopSavedView[] }>(
    QUERY_URL,
    `/api/v1/ontologies/${enc(cfg.ontology)}/workshopSavedViews${q}`,
    cfg,
  );
  return res.data ?? [];
}

export function createWorkshopSavedView(
  cfg: SessionConfig,
  req: CreateWorkshopSavedViewRequest,
): Promise<WorkshopSavedView> {
  return requestJson<WorkshopSavedView>(
    QUERY_URL,
    `/api/v1/ontologies/${enc(cfg.ontology)}/workshopSavedViews`,
    cfg,
    { method: "POST", body: req },
  );
}

export function getWorkshopSavedView(cfg: SessionConfig, viewId: string): Promise<WorkshopSavedView> {
  return requestJson<WorkshopSavedView>(
    QUERY_URL,
    `/api/v1/ontologies/${enc(cfg.ontology)}/workshopSavedViews/${enc(viewId)}`,
    cfg,
  );
}

export function updateWorkshopSavedView(
  cfg: SessionConfig,
  viewId: string,
  req: UpdateWorkshopSavedViewRequest,
): Promise<WorkshopSavedView> {
  return requestJson<WorkshopSavedView>(
    QUERY_URL,
    `/api/v1/ontologies/${enc(cfg.ontology)}/workshopSavedViews/${enc(viewId)}`,
    cfg,
    { method: "PUT", body: req },
  );
}

export async function deleteWorkshopSavedView(cfg: SessionConfig, viewId: string): Promise<void> {
  await requestJson<unknown>(
    QUERY_URL,
    `/api/v1/ontologies/${enc(cfg.ontology)}/workshopSavedViews/${enc(viewId)}`,
    cfg,
    { method: "DELETE" },
  );
}

export async function listWorkshopSavedViewShares(
  cfg: SessionConfig,
  viewId: string,
): Promise<WorkshopSavedViewShare[]> {
  const res = await requestJson<{ data?: WorkshopSavedViewShare[] }>(
    QUERY_URL,
    `/api/v1/ontologies/${enc(cfg.ontology)}/workshopSavedViews/${enc(viewId)}/shares`,
    cfg,
  );
  return res.data ?? [];
}

export async function replaceWorkshopSavedViewShares(
  cfg: SessionConfig,
  viewId: string,
  shares: WorkshopSavedViewShare[],
  visibility?: "PRIVATE" | "SHARED" | "ORG",
): Promise<WorkshopSavedViewShare[]> {
  const res = await requestJson<{ data?: WorkshopSavedViewShare[] }>(
    QUERY_URL,
    `/api/v1/ontologies/${enc(cfg.ontology)}/workshopSavedViews/${enc(viewId)}/shares`,
    cfg,
    { method: "PUT", body: { shares, ...(visibility ? { visibility } : {}) } },
  );
  return res.data ?? [];
}

// ---------- Vertex Topology Analytics, Motifs & Quiver Time-Series 2.0 ----------

export function analyzeGraphTopology(
  cfg: SessionConfig,
  req: import("./types").GraphAnalyticsRequest,
): Promise<import("./types").GraphAnalyticsResult> {
  return requestJson<import("./types").GraphAnalyticsResult>(
    QUERY_URL,
    `/api/v1/ontologies/${enc(cfg.ontology)}/graph/analytics`,
    cfg,
    { method: "POST", body: req },
  );
}

export function matchGraphMotifs(
  cfg: SessionConfig,
  req: import("./types").GraphMotifRequest,
): Promise<import("./types").GraphMotifResult> {
  return requestJson<import("./types").GraphMotifResult>(
    QUERY_URL,
    `/api/v1/ontologies/${enc(cfg.ontology)}/graph/motifs`,
    cfg,
    { method: "POST", body: req },
  );
}

export function correlateTimeSeries(
  cfg: SessionConfig,
  req: import("./types").TimeSeriesCorrelateRequest,
): Promise<import("./types").TimeSeriesCorrelateResult> {
  return requestJson<import("./types").TimeSeriesCorrelateResult>(
    QUERY_URL,
    `/api/v1/ontologies/${enc(cfg.ontology)}/timeseries/correlate`,
    cfg,
    { method: "POST", body: req },
  );
}

export function getTimeSeriesEventsOverlay(
  cfg: SessionConfig,
  req: import("./types").TimeSeriesEventsOverlayRequest,
): Promise<import("./types").TimeSeriesEventsOverlayResult> {
  return requestJson<import("./types").TimeSeriesEventsOverlayResult>(
    QUERY_URL,
    `/api/v1/ontologies/${enc(cfg.ontology)}/timeseries/events-overlay`,
    cfg,
    { method: "POST", body: req },
  );
}

export function proposeSchemaDrift(
  cfg: SessionConfig,
  req: import("./types").DriftProposeRequest,
): Promise<import("./types").DriftProposeResponse> {
  return requestJson<import("./types").DriftProposeResponse>(
    OMS_URL,
    `/api/v1/ontologies/${enc(cfg.ontology)}/drift/propose`,
    cfg,
    { method: "POST", body: req },
  );
}

export function reclaimSoftDeletedColumns(
  cfg: SessionConfig,
  req: import("./types").StorageReclaimRequest,
): Promise<import("./types").StorageReclaimResponse> {
  return requestJson<import("./types").StorageReclaimResponse>(
    OMS_URL,
    `/api/v1/ontologies/${enc(cfg.ontology)}/storage/reclaim-columns`,
    cfg,
    { method: "POST", body: req },
  );
}

export function runFunctionContractTests(
  cfg: SessionConfig,
  req: import("./types").FunctionContractTestsRunRequest = {},
): Promise<import("./types").FunctionContractTestsRunResponse> {
  return requestJson<import("./types").FunctionContractTestsRunResponse>(
    OMS_URL,
    `/api/v1/ontologies/${enc(cfg.ontology)}/functions/tests/run`,
    cfg,
    { method: "POST", body: req },
  );
}

export function backtestAutomation(
  cfg: SessionConfig,
  automationName: string,
  req: import("./types").AutomationBacktestRequest = {},
): Promise<import("./types").AutomationBacktestResponse> {
  return requestJson<import("./types").AutomationBacktestResponse>(
    OMS_URL,
    `/api/v1/ontologies/${enc(cfg.ontology)}/automations/${enc(automationName)}/backtest`,
    cfg,
    { method: "POST", body: req },
  );
}

// ---------- IAM Expiring Grants & Access Recertification ----------

export function addGroupMemberWithExpiry(
  cfg: SessionConfig,
  groupId: string,
  userId: string,
  expiresAt?: string,
): Promise<{ status: string; groupId: string; userId: string; expiresAt?: string }> {
  return iamRequest(cfg, `/groups/${enc(groupId)}/members`, {
    method: "POST",
    body: { userId, expiresAt: expiresAt || undefined },
  });
}

export function sweepExpiredGrants(cfg: SessionConfig): Promise<import("./types").ExpiringGrantSweepResult> {
  return iamRequest<import("./types").ExpiringGrantSweepResult>(cfg, `/grants/sweep-expired`, {
    method: "POST",
  });
}

export async function listAccessReviewCampaigns(
  cfg: SessionConfig,
): Promise<import("./types").AccessReviewCampaign[]> {
  const res = await iamRequest<{ campaigns?: import("./types").AccessReviewCampaign[] }>(
    cfg,
    `/access-reviews/campaigns`,
  );
  return res.campaigns ?? [];
}

export function createAccessReviewCampaign(
  cfg: SessionConfig,
  input: {
    name: string;
    description?: string;
    scopeKind: import("./types").AccessReviewScopeKind;
    scopeTarget?: string;
    dueAt?: string;
  },
): Promise<import("./types").AccessReviewCampaignDetail> {
  return iamRequest<import("./types").AccessReviewCampaignDetail>(cfg, `/access-reviews/campaigns`, {
    method: "POST",
    body: input,
  });
}

export function getAccessReviewCampaign(
  cfg: SessionConfig,
  campaignId: string,
): Promise<import("./types").AccessReviewCampaignDetail> {
  return iamRequest<import("./types").AccessReviewCampaignDetail>(
    cfg,
    `/access-reviews/campaigns/${enc(campaignId)}`,
  );
}

export function decideAccessReviewItem(
  cfg: SessionConfig,
  campaignId: string,
  itemId: string,
  decision: "KEEP" | "REVOKE",
  note?: string,
): Promise<{ item: import("./types").AccessReviewItem }> {
  return iamRequest<{ item: import("./types").AccessReviewItem }>(
    cfg,
    `/access-reviews/campaigns/${enc(campaignId)}/items/${enc(itemId)}/decide`,
    { method: "POST", body: { decision, note: note || "" } },
  );
}

export function sealAccessReviewCampaign(
  cfg: SessionConfig,
  campaignId: string,
): Promise<import("./types").AccessReviewCampaignDetail> {
  return iamRequest<import("./types").AccessReviewCampaignDetail>(
    cfg,
    `/access-reviews/campaigns/${enc(campaignId)}/seal`,
    { method: "POST" },
  );
}

// ---------- Unified Tenant FinOps Attribution & Package Promotion Preflight ----------

export function fetchFinOpsSummary(
  cfg: SessionConfig,
  opts?: { windowDays?: number; ontology?: string },
): Promise<import("./types").FinOpsSummaryResponse> {
  const qs = new URLSearchParams();
  if (opts?.windowDays) qs.set("windowDays", String(opts.windowDays));
  if (opts?.ontology) qs.set("ontology", opts.ontology);
  const suffix = qs.toString() ? `?${qs.toString()}` : "";
  return requestJson<import("./types").FinOpsSummaryResponse>(OMS_URL, `/api/v1/finops/summary${suffix}`, cfg);
}

export function preflightPackageDiff(
  cfg: SessionConfig,
  input: {
    targetOntology?: string;
    archiveBase64?: string;
    packageName?: string;
    packageVersion?: string;
    bindings?: Record<string, string>;
  },
): Promise<PackagePreflightResult> {
  return requestJson<PackagePreflightResult>(OMS_URL, `/api/v1/packages/preflight-diff`, cfg, {
    method: "POST",
    body: input,
  });
}

// ---------- PBAC Compliance Purposes & Break-Glass Emergency Access ----------

export async function listAccessPurposes(cfg: SessionConfig): Promise<import("./types").AccessPurpose[]> {
  const res = await iamRequest<{ purposes?: import("./types").AccessPurpose[] }>(cfg, `/purposes`);
  return res.purposes ?? [];
}

export function getMyAccessPurposes(cfg: SessionConfig): Promise<import("./types").MyAccessPurposesResponse> {
  return iamRequest<import("./types").MyAccessPurposesResponse>(cfg, `/purposes/my`);
}

export async function upsertAccessPurpose(
  cfg: SessionConfig,
  input: {
    code: string;
    displayName?: string;
    description?: string;
    allowedOntologies?: string[];
    allowedMarkings?: string[];
    status?: string;
  },
): Promise<import("./types").AccessPurpose> {
  const res = await iamRequest<{ purpose: import("./types").AccessPurpose }>(cfg, `/purposes`, {
    method: "POST",
    body: input,
  });
  return res.purpose;
}

export async function deleteAccessPurpose(cfg: SessionConfig, code: string): Promise<void> {
  await iamRequest(cfg, `/purposes/${enc(code)}`, { method: "DELETE" });
}

export async function listPurposeGrants(
  cfg: SessionConfig,
  opts?: { purposeCode?: string; subjectId?: string },
): Promise<import("./types").PurposeGrant[]> {
  const qs = new URLSearchParams();
  if (opts?.purposeCode) qs.set("purposeCode", opts.purposeCode);
  if (opts?.subjectId) qs.set("subjectId", opts.subjectId);
  const suffix = qs.toString() ? `?${qs.toString()}` : "";
  const res = await iamRequest<{ grants?: import("./types").PurposeGrant[] }>(cfg, `/purpose-grants${suffix}`);
  return res.grants ?? [];
}

export async function createPurposeGrant(
  cfg: SessionConfig,
  input: {
    purposeCode: string;
    subjectType: "user" | "group";
    subjectId: string;
    expiresAt?: string;
    approvalRef?: string;
  },
): Promise<import("./types").PurposeGrant> {
  const res = await iamRequest<{ grant: import("./types").PurposeGrant }>(cfg, `/purpose-grants`, {
    method: "POST",
    body: input,
  });
  return res.grant;
}

export async function revokePurposeGrant(cfg: SessionConfig, id: string): Promise<void> {
  await iamRequest(cfg, `/purpose-grants/${enc(id)}`, { method: "DELETE" });
}

export async function listEmergencySessions(cfg: SessionConfig): Promise<import("./types").EmergencyAccessSession[]> {
  const res = await iamRequest<{ sessions?: import("./types").EmergencyAccessSession[] }>(cfg, `/emergency-access`);
  return res.sessions ?? [];
}

export function getEmergencySession(
  cfg: SessionConfig,
  id: string,
): Promise<{
  session: import("./types").EmergencyAccessSession;
  audit: import("./types").EmergencySessionAuditSummary;
}> {
  return iamRequest(cfg, `/emergency-access/${enc(id)}`);
}

export async function activateEmergencyAccess(
  cfg: SessionConfig,
  input: import("./types").ActivateEmergencyAccessRequest,
): Promise<import("./types").EmergencyAccessSession> {
  const res = await iamRequest<{ session: import("./types").EmergencyAccessSession }>(cfg, `/emergency-access/activate`, {
    method: "POST",
    body: input,
  });
  return res.session;
}

export async function revokeEmergencyAccess(
  cfg: SessionConfig,
  id: string,
  reason?: string,
): Promise<import("./types").EmergencyAccessSession> {
  const res = await iamRequest<{ session: import("./types").EmergencyAccessSession }>(cfg, `/emergency-access/${enc(id)}/revoke`, {
    method: "POST",
    body: { reason: reason || "" },
  });
  return res.session;
}

export async function reviewEmergencyAccess(
  cfg: SessionConfig,
  id: string,
  reviewNote: string,
): Promise<import("./types").EmergencyAccessSession> {
  const res = await iamRequest<{ session: import("./types").EmergencyAccessSession }>(cfg, `/emergency-access/${enc(id)}/review`, {
    method: "POST",
    body: { reviewNote },
  });
  return res.session;
}

export async function listDeclassifyGrants(
  cfg: SessionConfig,
  markingId?: string,
): Promise<import("./types").MarkingDeclassifyGrant[]> {
  const qs = markingId ? `?markingId=${enc(markingId)}` : "";
  const res = await iamRequest<{ grants?: import("./types").MarkingDeclassifyGrant[] }>(
    cfg,
    `/markings/declassify-grants${qs}`,
  );
  return res.grants ?? [];
}

export async function createDeclassifyGrant(
  cfg: SessionConfig,
  payload: {
    markingId: string;
    subjectType: "user" | "group" | "role";
    subjectId: string;
    expiresAt?: string;
  },
): Promise<import("./types").MarkingDeclassifyGrant> {
  const res = await iamRequest<{ grant: import("./types").MarkingDeclassifyGrant }>(
    cfg,
    `/markings/declassify-grants`,
    { method: "POST", body: payload },
  );
  return res.grant;
}

export async function deleteDeclassifyGrant(cfg: SessionConfig, id: string): Promise<void> {
  await iamRequest(cfg, `/markings/declassify-grants/${enc(id)}`, { method: "DELETE" });
}

export function reconcileOntologyStorageSchema(
  cfg: SessionConfig,
  payload: { objectType?: string; dryRun?: boolean },
): Promise<import("./types").StorageReconcileResponse> {
  return requestJson<import("./types").StorageReconcileResponse>(
    OMS_URL,
    `/api/v1/ontologies/${enc(cfg.ontology)}/storage/reconcile-schema`,
    cfg,
    { method: "POST", body: payload },
  );
}

export async function listFinOpsBudgets(cfg: SessionConfig): Promise<import("./types").FinOpsBudget[]> {
  const res = await requestJson<{ budgets?: import("./types").FinOpsBudget[] }>(
    OMS_URL,
    `/api/v1/finops/budgets`,
    cfg,
  );
  return res.budgets ?? [];
}

export async function upsertFinOpsBudget(
  cfg: SessionConfig,
  payload: {
    name: string;
    scopeKind: string;
    scopeId: string;
    period: string;
    metric: string;
    limitValue: number;
    warnPercent?: number;
    enforcementMode: string;
    enabled?: boolean;
  },
): Promise<import("./types").FinOpsBudget> {
  const res = await requestJson<{ budget: import("./types").FinOpsBudget }>(
    OMS_URL,
    `/api/v1/finops/budgets`,
    cfg,
    { method: "POST", body: payload },
  );
  return res.budget;
}

export async function updateFinOpsBudget(
  cfg: SessionConfig,
  id: string,
  payload: {
    name?: string;
    limitValue?: number;
    warnPercent?: number;
    enforcementMode?: string;
    enabled?: boolean;
    overrideLimitValue?: number;
    overrideExpiresAt?: string;
    overrideJustification?: string;
    clearOverride?: boolean;
  },
): Promise<import("./types").FinOpsBudget> {
  const res = await requestJson<{ budget: import("./types").FinOpsBudget }>(
    OMS_URL,
    `/api/v1/finops/budgets/${enc(id)}`,
    cfg,
    { method: "PUT", body: payload },
  );
  return res.budget;
}

export function deleteFinOpsBudget(cfg: SessionConfig, id: string): Promise<{ deleted: string }> {
  return requestJson<{ deleted: string }>(OMS_URL, `/api/v1/finops/budgets/${enc(id)}`, cfg, {
    method: "DELETE",
  });
}

export async function listFinOpsBudgetAlerts(
  cfg: SessionConfig,
  limit = 50,
): Promise<import("./types").FinOpsBudgetAlert[]> {
  const res = await requestJson<{ alerts?: import("./types").FinOpsBudgetAlert[] }>(
    OMS_URL,
    `/api/v1/finops/budgets/alerts?limit=${limit}`,
    cfg,
  );
  return res.alerts ?? [];
}

export function evaluateFinOpsBudgets(cfg: SessionConfig): Promise<import("./types").FinOpsEvaluateResult> {
  return requestJson<import("./types").FinOpsEvaluateResult>(
    OMS_URL,
    `/api/v1/finops/budgets/evaluate`,
    cfg,
    { method: "POST", body: {} },
  );
}

// ---------- Security-Trimmed /suggest, Batch TimeSeries, Resumable Vector Backfill & Async Export ----------

export function suggestObjects(
  cfg: SessionConfig,
  req: {
    prefix: string;
    objectTypes?: string[];
    interfaceType?: string;
    fuzzy?: boolean;
    limit?: number;
  },
): Promise<import("./types").SuggestObjectsResult> {
  return requestJson<import("./types").SuggestObjectsResult>(
    QUERY_URL,
    `/api/v1/ontologies/${enc(cfg.ontology)}/objects/suggest`,
    cfg,
    { method: "POST", body: req },
  );
}

export function suggestObjectsOfType(
  cfg: SessionConfig,
  objectType: string,
  req: {
    prefix: string;
    where?: Record<string, unknown>;
    fuzzy?: boolean;
    limit?: number;
  },
): Promise<import("./types").SuggestObjectsResult> {
  return requestJson<import("./types").SuggestObjectsResult>(
    QUERY_URL,
    `/api/v1/ontologies/${enc(cfg.ontology)}/objects/${enc(objectType)}/suggest`,
    cfg,
    { method: "POST", body: req },
  );
}

export function batchTimeSeriesPoints(
  cfg: SessionConfig,
  req: {
    items: import("./types").TimeSeriesBatchItemRequest[];
    from?: string;
    to?: string;
    interval?: string;
    agg?: string;
    limit?: number;
  },
): Promise<import("./types").TimeSeriesBatchPointsResult> {
  return requestJson<import("./types").TimeSeriesBatchPointsResult>(
    QUERY_URL,
    `/api/v1/ontologies/${enc(cfg.ontology)}/timeseries/batch-points`,
    cfg,
    { method: "POST", body: req },
  );
}

export async function getExportJob(cfg: SessionConfig, jobId: string): Promise<GovernedExportJob> {
  const res = await requestJson<{ job: GovernedExportJob }>(
    QUERY_URL,
    `/api/v1/ontologies/${enc(cfg.ontology)}/exports/${enc(jobId)}`,
    cfg,
  );
  return res.job;
}

export async function listVectorBackfills(cfg: SessionConfig): Promise<import("./types").VectorBackfillJob[]> {
  const res = await requestJson<{ jobs?: import("./types").VectorBackfillJob[] }>(
    OMS_URL,
    `/api/v1/ontologies/${enc(cfg.ontology)}/indexes/vector-backfill`,
    cfg,
  );
  return res.jobs ?? [];
}

export function startVectorBackfill(
  cfg: SessionConfig,
  req: {
    objectType: string;
    property?: string;
    embeddingMode?: "live" | "deterministic" | "text";
    batchSize?: number;
    rateLimitRps?: number;
  },
): Promise<import("./types").VectorBackfillJob> {
  return requestJson<import("./types").VectorBackfillJob>(
    OMS_URL,
    `/api/v1/ontologies/${enc(cfg.ontology)}/indexes/vector-backfill`,
    cfg,
    { method: "POST", body: req },
  );
}

export function transitionVectorBackfill(
  cfg: SessionConfig,
  jobId: string,
  action: "pause" | "resume" | "cancel",
): Promise<import("./types").VectorBackfillJob> {
  return requestJson<import("./types").VectorBackfillJob>(
    OMS_URL,
    `/api/v1/ontologies/${enc(cfg.ontology)}/indexes/vector-backfill/${enc(jobId)}/${action}`,
    cfg,
    { method: "POST", body: {} },
  );
}
