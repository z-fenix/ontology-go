import type {
  ActionRunRecord,
  AggregateResult,
  AppliedMigration,
  ApplyResult,
  BranchRecord,
  CodeAllocateResult,
  CodeRule,
  CodeRuleView,
  CompiledOntology,
  ContextResult,
  ObjectRef,
  ObjectView,
  OntologySummary,
  OpsStatus,
  Page,
  ScenarioDetail,
  ScenarioMeta,
  SequenceWatermark,
  SpecChange,
  VersionDiffResult,
  VersionRecord,
} from "./types";
import { getCurrentLocale } from "./i18n";

const OMS_URL = import.meta.env.VITE_OMS_URL || "/oms";
const ACTION_URL = import.meta.env.VITE_ACTION_URL || "/action";
const QUERY_URL = import.meta.env.VITE_QUERY_URL || "/query";
const GRAPHQL_URL = import.meta.env.VITE_GRAPHQL_URL || "/graphql";
const AGENT_URL = import.meta.env.VITE_AGENT_URL || "/agent";
const IAM_URL = import.meta.env.VITE_IAM_URL || "/iam";

export interface SessionConfig {
  actor: string;
  groups: string;
  token: string;
  ontology: string;
  scenarioId: string;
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

function buildHeaders(cfg: SessionConfig, includeScenario: boolean, extra?: Record<string, string>): Record<string, string> {
  const h: Record<string, string> = {
    Accept: "application/json",
    "Accept-Language": getCurrentLocale(),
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
  if (extra) Object.assign(h, extra);
  return h;
}

async function requestJson<T>(
  base: string,
  path: string,
  cfg: SessionConfig,
  opts: { method?: string; body?: unknown; includeScenario?: boolean; headers?: Record<string, string> } = {},
): Promise<T> {
  const headers = buildHeaders(cfg, opts.includeScenario ?? false, opts.headers);
  if (opts.body !== undefined) {
    headers["Content-Type"] = "application/json";
  }
  const resp = await fetch(`${base}${path}`, {
    method: opts.method ?? "GET",
    headers,
    body: opts.body === undefined ? undefined : JSON.stringify(opts.body),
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
  const q = version ? `?version=${version}` : "";
  return requestJson<CompiledOntology>(OMS_URL, `/api/v1/ontologies/${enc(cfg.ontology)}/compiled${q}`, cfg);
}

export async function listVersions(cfg: SessionConfig): Promise<VersionRecord[]> {
  const res = await requestJson<{ versions?: VersionRecord[] }>(OMS_URL, `/api/v1/ontologies/${enc(cfg.ontology)}/versions`, cfg);
  return res.versions ?? [];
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
  return requestJson<Page<ObjectView>>(
    QUERY_URL,
    `/api/v1/ontologies/${enc(cfg.ontology)}/objects/${enc(objectType)}/search`,
    cfg,
    { method: "POST", body, includeScenario: useScenario },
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
): Promise<AggregateResult> {
  return requestJson<AggregateResult>(
    QUERY_URL,
    `/api/v1/ontologies/${enc(cfg.ontology)}/objects/${enc(objectType)}/aggregate`,
    cfg,
    { method: "POST", body, includeScenario: true },
  );
}

export function searchInterface(
  cfg: SessionConfig,
  iface: string,
  body: Record<string, unknown>,
): Promise<Page<ObjectView>> {
  return requestJson<Page<ObjectView>>(
    QUERY_URL,
    `/api/v1/ontologies/${enc(cfg.ontology)}/interfaces/${enc(iface)}/search`,
    cfg,
    { method: "POST", body, includeScenario: true },
  );
}

export function aggregateInterface(
  cfg: SessionConfig,
  iface: string,
  body: Record<string, unknown>,
): Promise<AggregateResult> {
  return requestJson<AggregateResult>(
    QUERY_URL,
    `/api/v1/ontologies/${enc(cfg.ontology)}/interfaces/${enc(iface)}/aggregate`,
    cfg,
    { method: "POST", body, includeScenario: true },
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

export function getObject(
  cfg: SessionConfig,
  objectType: string,
  pk: string,
  useScenario = true,
): Promise<ObjectView> {
  return requestJson<ObjectView>(
    QUERY_URL,
    `/api/v1/ontologies/${enc(cfg.ontology)}/objects/${enc(objectType)}/${enc(pk)}`,
    cfg,
    { includeScenario: useScenario },
  );
}

export function getLinkedObjects(
  cfg: SessionConfig,
  objectType: string,
  pk: string,
  link: string,
  pageSize = 25,
): Promise<Page<ObjectView>> {
  return requestJson<Page<ObjectView>>(
    QUERY_URL,
    `/api/v1/ontologies/${enc(cfg.ontology)}/objects/${enc(objectType)}/${enc(pk)}/links/${enc(link)}?pageSize=${pageSize}`,
    cfg,
    { includeScenario: true },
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
): Promise<{ function: string; output: unknown; ontologyVersion: number }> {
  return requestJson(
    QUERY_URL,
    `/api/v1/ontologies/${enc(cfg.ontology)}/functions/${enc(fnName)}/execute`,
    cfg,
    { method: "POST", body: { parameters }, includeScenario: true },
  );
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
  opts: { scenarioId?: string; idempotencyKey?: string } = {},
): Promise<ApplyResult> {
  const headers: Record<string, string> = {};
  if (opts.idempotencyKey) headers["Idempotency-Key"] = opts.idempotencyKey;
  if (opts.scenarioId !== undefined) {
    if (opts.scenarioId) headers["X-Onto-Scenario"] = opts.scenarioId;
  }
  return requestJson<ApplyResult>(
    ACTION_URL,
    `/api/v1/ontologies/${enc(cfg.ontology)}/actions/${enc(actionName)}/apply`,
    cfg,
    {
      method: "POST",
      body: { parameters },
      includeScenario: opts.scenarioId === undefined,
      headers,
    },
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

export async function listActionRuns(cfg: SessionConfig, limit = 25): Promise<ActionRunRecord[]> {
  const res = await requestJson<{ runs?: ActionRunRecord[]; data?: ActionRunRecord[] }>(
    ACTION_URL,
    `/api/v1/ontologies/${enc(cfg.ontology)}/actionRuns?pageSize=${limit}`,
    cfg,
  );
  return res.runs ?? res.data ?? [];
}

// ---------- AIP Agent Studio (:8086) ----------

export interface AgentSession {
  sessionId: string;
  parentSessionId?: string;
  forkedFromSessionId?: string;
  ontology: string;
  taskId?: string;
  actorId: string;
  permissionMode: "plan" | "default" | "auto_safe";
  subagentRole?: string;
  providerName?: string;
  modelName?: string;
  activeScenarioId?: string;
  status: string;
  title: string;
  totalInputTokens: number;
  totalOutputTokens: number;
  totalCacheReadTokens: number;
  totalCostCny: number;
  updatedAt: string;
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
  }>;
  isCompactionBoundary?: boolean;
  createdAt: string;
}

export interface AgentApproval {
  approvalId: string;
  sessionId: string;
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
}

export interface AgentCapabilities {
  actor: string;
  groups: string[];
  models: Array<{ provider: string; model: string; isCloud: boolean; available: boolean; label: string }>;
  skills: Array<{ name: string; description: string; ontologies?: string[] }>;
  hooks: string[];
  mcpServers: string[];
  devWorkspace: boolean;
  maxTurns: number;
  maxCostCny: number;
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
  opts: { permissionMode: "plan" | "default" | "auto_safe"; provider?: string; model?: string; title?: string },
): Promise<AgentSession> {
  return requestJson<AgentSession>(AGENT_URL, `/api/v1/agent/sessions`, cfg, {
    method: "POST",
    body: {
      ontology: cfg.ontology,
      surface: "web_console",
      toolDomain: "business",
      permissionMode: opts.permissionMode,
      provider: opts.provider ?? "",
      model: opts.model ?? "",
      title: opts.title ?? "",
    },
  });
}

export function getAgentSession(cfg: SessionConfig, sessionId: string) {
  return requestJson<{
    session: AgentSession;
    messages: AgentMessage[];
    toolCalls: Array<Record<string, unknown>>;
    approvals: AgentApproval[];
    subagents: AgentSession[];
  }>(AGENT_URL, `/api/v1/agent/sessions/${enc(sessionId)}`, cfg);
}

export function sendAgentMessage(
  cfg: SessionConfig,
  sessionId: string,
  text: string,
  permissionMode: "plan" | "default" | "auto_safe",
  provider = "",
  model = "",
) {
  return requestJson<{ session: AgentSession; status: string }>(
    AGENT_URL,
    `/api/v1/agent/sessions/${enc(sessionId)}/messages`,
    cfg,
    { method: "POST", body: { text, permissionMode, provider, model, sync: false } },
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

export function streamAgentEvents(
  cfg: SessionConfig,
  sessionId: string,
  onEvent: (ev: AgentStreamEvent) => void,
): AbortController {
  const ctrl = new AbortController();
  const headers = buildHeaders(cfg, false, { Accept: "text/event-stream" });
  void (async () => {
    try {
      const resp = await fetch(`${AGENT_URL}/api/v1/agent/sessions/${enc(sessionId)}/events`, {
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
  "Agent (:8086)",
  "IAM (:8087)",
] as const;

export async function probeServiceHealth(cfg?: SessionConfig): Promise<Record<string, { ok: boolean; latencyMs: number }>> {
  const targets: Array<[string, string]> = [
    ["OMS (:8080)", `${OMS_URL}/healthz`],
    ["Action (:8081)", `${ACTION_URL}/healthz`],
    ["Query (:8082)", `${QUERY_URL}/healthz`],
    ["GraphQL (:8084)", GRAPHQL_URL],
    ["Agent (:8086)", `${AGENT_URL}/healthz`],
    ["IAM (:8087)", `${IAM_URL}/healthz`],
  ];
  const results = await Promise.all(
    targets.map(async ([name, url]): Promise<[string, { ok: boolean; latencyMs: number }]> => {
      const start = performance.now();
      try {
        const resp =
          url === GRAPHQL_URL
            ? await fetch(url, {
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
