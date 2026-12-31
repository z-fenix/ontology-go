import { authorizedFetch } from "./oidc";
import type { ObjectView, Persona, PlatformMetricsOutput } from "./types";

const QUERY_URL = "/query";
const ACTION_URL = "/action";
const WB_URL = "/wb";
const AGENT_URL = "/agent";
export const ONTOLOGY = "enterprise_agent";

export function authHeaders(persona: Persona, extra?: Record<string, string>): Record<string, string> {
  const h: Record<string, string> = {
    Accept: "application/json",
  };
  if (persona.accessToken) {
    h["Authorization"] = `Bearer ${persona.accessToken}`;
  } else {
    h["X-Actor"] = persona.userId;
    if (persona.groups) h["X-Actor-Groups"] = persona.groups;
  }
  if (extra) Object.assign(h, extra);
  return h;
}

async function reqJson<T>(
  base: string,
  path: string,
  persona: Persona,
  opts: { method?: string; body?: unknown; headers?: Record<string, string> } = {},
): Promise<T> {
  const headers = authHeaders(persona, opts.headers);
  if (opts.body !== undefined) headers["Content-Type"] = "application/json";
  const resp = await authorizedFetch(`${base}${path}`, {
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
    throw new Error(`${code}: ${msg}`);
  }
  return (parsed ?? ({} as unknown)) as T;
}

export async function searchObjects<P>(
  persona: Persona,
  objectType: string,
  where?: Record<string, unknown>,
): Promise<ObjectView<P>[]> {
  const res = await reqJson<{ data?: ObjectView<P>[] }>(
    QUERY_URL,
    `/api/v1/ontologies/${ONTOLOGY}/objects/${encodeURIComponent(objectType)}/search`,
    persona,
    { method: "POST", body: { where, pageSize: 200 } },
  );
  return res.data ?? [];
}

export function getObject<P>(persona: Persona, objectType: string, pk: string): Promise<ObjectView<P>> {
  return reqJson<ObjectView<P>>(
    QUERY_URL,
    `/api/v1/ontologies/${ONTOLOGY}/objects/${encodeURIComponent(objectType)}/${encodeURIComponent(pk)}`,
    persona,
  );
}

export function applyAction(
  persona: Persona,
  actionName: string,
  parameters: Record<string, unknown>,
  idempotencyKey?: string,
) {
  const headers: Record<string, string> = {};
  if (idempotencyKey) headers["Idempotency-Key"] = idempotencyKey;
  return reqJson<Record<string, unknown>>(
    ACTION_URL,
    `/api/v1/ontologies/${ONTOLOGY}/actions/${encodeURIComponent(actionName)}/apply`,
    persona,
    { method: "POST", body: { parameters }, headers },
  );
}

export async function listActionRuns(persona: Persona, limit = 30) {
  const res = await reqJson<{ runs?: Array<Record<string, unknown>>; data?: Array<Record<string, unknown>> }>(
    ACTION_URL,
    `/api/v1/ontologies/${ONTOLOGY}/actionRuns?pageSize=${limit}`,
    persona,
  );
  return res.runs ?? res.data ?? [];
}

export async function getAttachmentDownloadUrl(persona: Persona, attachmentId: string) {
  return reqJson<{ attachmentId: string; filename: string; downloadUrl: string; expiresAt: string }>(
    QUERY_URL,
    `/api/v1/ontologies/${ONTOLOGY}/attachments/${encodeURIComponent(attachmentId)}/download`,
    persona,
  );
}

function parseContentDispositionFilename(header: string | null): string | null {
  if (!header) return null;
  const star = /filename\*\s*=\s*UTF-8''([^;]+)/i.exec(header);
  if (star?.[1]) {
    try {
      return decodeURIComponent(star[1].trim());
    } catch {
      return star[1].trim();
    }
  }
  const plain = /filename\s*=\s*"?([^";]+)"?/i.exec(header);
  return plain?.[1]?.trim() || null;
}

/**
 * Downloads an authorized attachment same-origin via workbench-service, which delegates live
 * OpenFGA + RESTRICTED clearance + BOUND checks to query-service and streams the MinIO S3 payload.
 * Avoids browser cross-origin popup blocking and surfaces structured error codes directly in the UI.
 */
export async function downloadAuthorizedAttachment(
  persona: Persona,
  attachmentId: string,
  fallbackFilename?: string,
): Promise<{ filename: string; sizeBytes: number }> {
  const resp = await authorizedFetch(`${WB_URL}/api/workbench/attachments/${encodeURIComponent(attachmentId)}/content`, {
    method: "GET",
    headers: authHeaders(persona, { Accept: "*/*" }),
  });
  if (!resp.ok) {
    const text = await resp.text();
    let parsed: Record<string, unknown> | undefined;
    if (text) {
      try {
        parsed = JSON.parse(text) as Record<string, unknown>;
      } catch {
        parsed = undefined;
      }
    }
    const code = typeof parsed?.errorCode === "string" ? parsed.errorCode : `HTTP_${resp.status}`;
    const msg = typeof parsed?.message === "string" ? parsed.message : text || resp.statusText;
    throw new Error(`${code}: ${msg}`);
  }
  const filename = parseContentDispositionFilename(resp.headers.get("Content-Disposition")) || fallbackFilename || attachmentId;
  const blob = await resp.blob();
  const objUrl = URL.createObjectURL(blob);
  const a = document.createElement("a");
  a.href = objUrl;
  a.download = filename;
  a.style.display = "none";
  document.body.appendChild(a);
  a.click();
  a.remove();
  window.setTimeout(() => URL.revokeObjectURL(objUrl), 2000);
  return { filename, sizeBytes: blob.size };
}

export async function executePlatformMetrics(persona: Persona): Promise<PlatformMetricsOutput> {
  const res = await reqJson<{ output: PlatformMetricsOutput }>(
    QUERY_URL,
    `/api/v1/ontologies/${ONTOLOGY}/functions/computePlatformMetrics/execute`,
    persona,
    { method: "POST", body: { parameters: { department: "ALL" } } },
  );
  return res.output;
}

// ---------- Companion Workbench Service (.xlsx, R07 Assistant, Live OpenFGA Admin) ----------

export async function parseReconExcel(persona: Persona, file: File, side: "INBOUND" | "CONSUMPTION", headerRow?: number) {
  const fd = new FormData();
  fd.append("file", file);
  fd.append("side", side);
  if (headerRow && headerRow > 0) fd.append("headerRow", String(headerRow));
  const resp = await authorizedFetch(`${WB_URL}/api/workbench/recon/parse`, {
    method: "POST",
    headers: authHeaders(persona),
    body: fd,
  });
  const data = await resp.json();
  if (!resp.ok) throw new Error(`${data.errorCode || resp.status}: ${data.message || resp.statusText}`);
  return data;
}

export function computeRecon(persona: Persona, body: Record<string, unknown>) {
  return reqJson<Record<string, unknown>>(WB_URL, `/api/workbench/recon/compute`, persona, { method: "POST", body });
}

export function exportReconReport(
  persona: Persona,
  taskId: string,
  deliveryKind: "DRAFT" | "OFFICIAL",
  allowGapException = false,
  exceptionNote = "",
) {
  return reqJson<{ fileName: string; attachmentId: string; reportBanner: string; sizeBytes: number }>(
    WB_URL,
    `/api/workbench/recon/export`,
    persona,
    { method: "POST", body: { taskId, deliveryKind, allowGapException, exceptionNote } },
  );
}

export async function parseQuestionnaireExcel(
  persona: Persona,
  opts: { file?: File; useSample?: boolean; entityCode: string; targetLang: string; taskId?: string },
) {
  const fd = new FormData();
  if (opts.file) fd.append("file", opts.file);
  if (opts.useSample) fd.append("useSample", "true");
  fd.append("entityCode", opts.entityCode);
  fd.append("targetLang", opts.targetLang);
  if (opts.taskId) fd.append("taskId", opts.taskId);
  const resp = await authorizedFetch(`${WB_URL}/api/workbench/questionnaire/parse`, {
    method: "POST",
    headers: authHeaders(persona),
    body: fd,
  });
  const data = await resp.json();
  if (!resp.ok) throw new Error(`${data.errorCode || resp.status}: ${data.message || resp.statusText}`);
  return data;
}

export function exportQuestionnaire(
  persona: Persona,
  taskId: string,
  deliveryKind: "DRAFT" | "OFFICIAL",
  allowGapException = false,
  exceptionNote = "",
) {
  return reqJson<{ fileName: string; attachmentId: string; directWritten: number; fallbackCount: number }>(
    WB_URL,
    `/api/workbench/questionnaire/export`,
    persona,
    { method: "POST", body: { taskId, deliveryKind, allowGapException, exceptionNote } },
  );
}

export function askInTaskAssistant(persona: Persona, taskId: string, prompt: string, itemId = "") {
  return reqJson<{
    assistant: {
      mode: string;
      dataLevel: string;
      externalAllowed: boolean;
      summary: string;
      suggestedNote?: string;
      evidenceCount: number;
      degradedNotice?: string;
    };
    llmEnhancement?: string;
    contextTokens?: number;
    contextNodes?: number;
  }>(WB_URL, `/api/workbench/assistant/ask`, persona, {
    method: "POST",
    body: { taskId, prompt, itemId },
  });
}

export function checkLivePermissions(persona: Persona, userId: string) {
  return reqJson<{
    fgaEnabled: boolean;
    userId: string;
    checks: Array<{ label: string; relation: string; object: string; allowed: boolean }>;
  }>(WB_URL, `/api/workbench/admin/permissions/check?userId=${encodeURIComponent(userId)}`, persona);
}

export function mutatePermission(
  persona: Persona,
  op: "grant" | "revoke",
  userId: string,
  relation: string,
  object: string,
) {
  return reqJson<Record<string, unknown>>(WB_URL, `/api/workbench/admin/permissions`, persona, {
    method: "POST",
    body: { op, userId, relation, object },
  });
}

// ---------- Unified AI Agent Runtime (:8086 — Multi-Turn SSE, CoW Scenario, Cross-Role Approvals) ----------

export interface AgentClarificationOption {
  value: string;
  label: string;
}

export interface AgentClarificationField {
  name: string;
  label: string;
  description?: string;
  type: "string" | "integer" | "number" | "boolean" | "date" | "timestamp" | "enum" | "objectRef";
  required: boolean;
  default?: unknown;
  enum?: string[];
  options?: AgentClarificationOption[];
}

export interface AgentPendingClarification {
  clarificationId: string;
  sessionId: string;
  turnId: string;
  callId: string;
  targetActionType?: string;
  targetToolName?: string;
  question: string;
  fields: AgentClarificationField[];
  createdAt: string;
}

export interface AgentSession {
  sessionId: string;
  parentSessionId?: string;
  forkedFromSessionId?: string;
  ontology: string;
  taskId?: string;
  actorId: string;
  permissionMode: "plan" | "default" | "auto_safe";
  providerName?: string;
  modelName?: string;
  activeScenarioId?: string;
  status: string;
  title: string;
  pendingClarification?: AgentPendingClarification | null;
  totalInputTokens: number;
  totalOutputTokens: number;
  totalCacheReadTokens: number;
  totalCostCny: number;
  updatedAt: string;
}

export interface AgentContentBlock {
  type: "text" | "thinking" | "tool_use" | "tool_result";
  text?: string;
  thinking?: string;
  toolUseId?: string;
  toolName?: string;
  toolInput?: Record<string, unknown>;
  toolOutput?: string;
  isError?: boolean;
  spillRef?: string;
}

export interface AgentMessage {
  messageId: string;
  seq: number;
  role: string;
  content: AgentContentBlock[];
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
  status: "PENDING" | "APPROVED" | "REJECTED" | "EXPIRED";
  decidedBy?: string;
  decisionNote?: string;
  createdAt: string;
}

export interface AgentStreamEvent {
  eventId: number;
  sessionId: string;
  type: string;
  payload: Record<string, unknown>;
}

export function createAgentSession(
  persona: Persona,
  opts: { taskId?: string; permissionMode?: "plan" | "default" | "auto_safe"; title?: string },
): Promise<AgentSession> {
  return reqJson<AgentSession>(AGENT_URL, `/api/v1/agent/sessions`, persona, {
    method: "POST",
    body: {
      ontology: ONTOLOGY,
      taskId: opts.taskId ?? "",
      surface: "web_workbench",
      toolDomain: "business",
      permissionMode: opts.permissionMode ?? "default",
      title: opts.title ?? "",
    },
  });
}

export async function listAgentSessions(persona: Persona, taskId?: string): Promise<AgentSession[]> {
  const q = new URLSearchParams({ ontology: ONTOLOGY });
  if (taskId) q.set("taskId", taskId);
  const res = await reqJson<{ sessions?: AgentSession[] }>(AGENT_URL, `/api/v1/agent/sessions?${q.toString()}`, persona);
  return res.sessions ?? [];
}

export function getAgentSession(persona: Persona, sessionId: string) {
  return reqJson<{
    session: AgentSession;
    messages: AgentMessage[];
    toolCalls: Array<Record<string, unknown>>;
    approvals: AgentApproval[];
    subagents: AgentSession[];
  }>(AGENT_URL, `/api/v1/agent/sessions/${encodeURIComponent(sessionId)}`, persona);
}

export function sendAgentMessage(
  persona: Persona,
  sessionId: string,
  text: string,
  permissionMode: "plan" | "default" | "auto_safe",
) {
  return reqJson<{ session: AgentSession; status: string }>(
    AGENT_URL,
    `/api/v1/agent/sessions/${encodeURIComponent(sessionId)}/messages`,
    persona,
    { method: "POST", body: { text, permissionMode, sync: false } },
  );
}

export function abortAgentSession(persona: Persona, sessionId: string) {
  return reqJson<Record<string, unknown>>(AGENT_URL, `/api/v1/agent/sessions/${encodeURIComponent(sessionId)}/abort`, persona, {
    method: "POST",
    body: {},
  });
}

export function compactAgentSession(persona: Persona, sessionId: string) {
  return reqJson<Record<string, unknown>>(AGENT_URL, `/api/v1/agent/sessions/${encodeURIComponent(sessionId)}/compact`, persona, {
    method: "POST",
    body: {},
  });
}

export async function listAgentApprovals(persona: Persona, status?: string): Promise<AgentApproval[]> {
  const q = new URLSearchParams({ ontology: ONTOLOGY });
  if (status) q.set("status", status);
  const res = await reqJson<{ approvals?: AgentApproval[] }>(AGENT_URL, `/api/v1/agent/approvals?${q.toString()}`, persona);
  return res.approvals ?? [];
}

export function decideAgentApproval(persona: Persona, approvalId: string, approve: boolean, note = "") {
  return reqJson<{ approval: AgentApproval; execution?: Record<string, unknown> }>(
    AGENT_URL,
    `/api/v1/agent/approvals/${encodeURIComponent(approvalId)}/decide`,
    persona,
    { method: "POST", body: { approve, note, sync: false } },
  );
}

export function submitAgentClarification(
  persona: Persona,
  sessionId: string,
  clarificationId: string,
  answers: Record<string, unknown>,
  sync = false,
) {
  return reqJson<{ session: AgentSession; clarification: Record<string, unknown> }>(
    AGENT_URL,
    `/api/v1/agent/sessions/${encodeURIComponent(sessionId)}/clarify`,
    persona,
    { method: "POST", body: { clarificationId, answers, sync } },
  );
}

export function streamAgentEvents(
  persona: Persona,
  sessionId: string,
  onEvent: (ev: AgentStreamEvent) => void,
  afterEventId = 0,
): AbortController {
  const ctrl = new AbortController();
  const headers = authHeaders(persona, { Accept: "text/event-stream" });
  if (afterEventId > 0) headers["Last-Event-ID"] = String(afterEventId);
  void (async () => {
    try {
      const resp = await authorizedFetch(`${AGENT_URL}/api/v1/agent/sessions/${encodeURIComponent(sessionId)}/events`, {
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
            // ignore malformed frame
          }
        }
      }
    } catch {
      // aborted or disconnected
    }
  })();
  return ctrl;
}
