// ---------------------------------------------------------------------------
// Governed AI Agents Runtime (emitted only when AgentTypes are in SDK scope)
// ---------------------------------------------------------------------------

export interface AgentContentBlock {
  type: "text" | "thinking" | "tool_use" | "tool_result" | string;
  text?: string;
  thinking?: string;
  toolUseId?: string;
  toolName?: string;
  toolInput?: Record<string, unknown>;
  toolOutput?: string;
  isError?: boolean;
}

export interface AgentSession {
  sessionId: string;
  orgId?: string;
  ontology: string;
  agentType?: string;
  agentVersion?: number;
  taskId?: string;
  actorId: string;
  permissionMode: "plan" | "default" | "auto_safe" | string;
  providerName?: string;
  modelName?: string;
  activeScenarioId?: string;
  status: string;
  title: string;
  totalInputTokens?: number;
  totalOutputTokens?: number;
  totalCostCny?: number;
  createdAt: string;
  updatedAt: string;
}

export interface AgentMessage {
  messageId: string;
  sessionId: string;
  turnId?: string;
  seq: number;
  role: "system" | "user" | "assistant" | "tool" | "compaction" | string;
  content: AgentContentBlock[];
  createdAt: string;
}

export interface AgentSessionCreateOptions {
  title?: string;
  permissionMode?: "plan" | "default" | "auto_safe" | string;
  provider?: string;
  model?: string;
  taskId?: string;
  agentVersion?: number;
}

export interface AgentSendOptions {
  /** Defaults to true so the call waits for the assistant response and returns answer/messages. */
  sync?: boolean;
  permissionMode?: "plan" | "default" | "auto_safe" | string;
  provider?: string;
  model?: string;
}

export interface AgentSendResult {
  session: AgentSession;
  answer?: string;
  status?: string;
  messages?: AgentMessage[];
  approvals?: Array<Record<string, unknown>>;
}

export interface AgentFeedbackInput {
  rating: "UP" | "DOWN";
  reasonTags?: string[];
  comment?: string;
  goldenCorrection?: string;
}

export interface AgentFeedback {
  id: string;
  ontology: string;
  sessionId: string;
  messageId: string;
  agentType?: string;
  actor: string;
  rating: "UP" | "DOWN" | string;
  reasonTags: string[];
  comment?: string;
  goldenCorrection?: string;
  redactedInput: string;
  redactedOutput: string;
  status: "PENDING" | "PROMOTED" | "DISMISSED" | string;
  createdAt: string;
  updatedAt: string;
}

export interface AgentSessionDetail {
  session: AgentSession;
  messages: AgentMessage[];
  feedback?: AgentFeedback[];
}

/** Strongly-typed client bound to one declared AgentType on agent-service (/api/v1/agent). */
export class TypedAgentClient {
  constructor(
    private readonly t: Transport,
    readonly apiName: string,
  ) {}

  /** Creates a governed session bound to this ontology and AgentType. */
  createSession(opts: AgentSessionCreateOptions = {}): Promise<AgentSession> {
    const body: Record<string, unknown> = {
      ontology: this.t.ontology,
      agentType: this.apiName,
    };
    if (opts.title) body.title = opts.title;
    if (opts.permissionMode) body.permissionMode = opts.permissionMode;
    if (opts.provider) body.provider = opts.provider;
    if (opts.model) body.model = opts.model;
    if (opts.taskId) body.taskId = opts.taskId;
    if (opts.agentVersion !== undefined) body.agentVersion = opts.agentVersion;
    return this.t.request("agent", "POST", "/sessions", body);
  }

  /** Reads session metadata, message history, and recorded feedback. */
  getSession(sessionId: string): Promise<AgentSessionDetail> {
    return this.t.request("agent", "GET", `/sessions/${encodeURIComponent(sessionId)}`);
  }

  /** Sends a user message to the session (sync: true by default). */
  sendMessage(sessionId: string, text: string, opts: AgentSendOptions = {}): Promise<AgentSendResult> {
    const body: Record<string, unknown> = {
      text,
      sync: opts.sync ?? true,
    };
    if (opts.permissionMode) body.permissionMode = opts.permissionMode;
    if (opts.provider) body.provider = opts.provider;
    if (opts.model) body.model = opts.model;
    return this.t.request("agent", "POST", `/sessions/${encodeURIComponent(sessionId)}/messages`, body);
  }

  /** Submits thumbs up/down feedback and optional golden correction for PII-redacted EvalSuite promotion. */
  submitFeedback(sessionId: string, messageId: string, feedback: AgentFeedbackInput): Promise<AgentFeedback> {
    return this.t.request(
      "agent",
      "POST",
      `/sessions/${encodeURIComponent(sessionId)}/messages/${encodeURIComponent(messageId)}/feedback`,
      feedback,
    );
  }

  /** Submits structured clarification answers to resume a WAITING_CLARIFICATION session. */
  clarify(
    sessionId: string,
    clarificationId: string,
    answers: Record<string, unknown>,
    opts: { sync?: boolean } = {},
  ): Promise<AgentSendResult> {
    return this.t.request("agent", "POST", `/sessions/${encodeURIComponent(sessionId)}/clarify`, {
      clarificationId,
      answers,
      sync: opts.sync ?? true,
    });
  }
}
