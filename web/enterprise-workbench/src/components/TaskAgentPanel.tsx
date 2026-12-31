import { useCallback, useEffect, useRef, useState } from "react";
import { Button, Callout, HTMLSelect, InputGroup, Intent, Tag } from "./LedgerPrimitives";
import {
  abortAgentSession,
  compactAgentSession,
  createAgentSession,
  decideAgentApproval,
  getAgentSession,
  listAgentSessions,
  sendAgentMessage,
  streamAgentEvents,
  submitAgentClarification,
  type AgentApproval,
  type AgentClarificationField,
  type AgentMessage,
  type AgentPendingClarification,
  type AgentSession,
} from "../api";
import type { Persona } from "../types";

interface Props {
  persona: Persona;
  taskId: string;
  taskType: "FINANCE_RECON" | "QUESTIONNAIRE";
  selectedItemLabel?: string;
  onApplySuggestedNote?: (note: string) => void;
  onDataMutated?: () => Promise<void>;
  onNotice: (msg: string, intent?: Intent) => void;
}

export function TaskAgentPanel({
  persona,
  taskId,
  taskType,
  selectedItemLabel,
  onApplySuggestedNote,
  onDataMutated,
  onNotice,
}: Props) {
  const [sessions, setSessions] = useState<AgentSession[]>([]);
  const [session, setSession] = useState<AgentSession | null>(null);
  const [messages, setMessages] = useState<AgentMessage[]>([]);
  const [approvals, setApprovals] = useState<AgentApproval[]>([]);
  const [subagents, setSubagents] = useState<AgentSession[]>([]);
  const [mode, setMode] = useState<"plan" | "default" | "auto_safe">("default");
  const [prompt, setPrompt] = useState("");
  const [streamingText, setStreamingText] = useState("");
  const [thinkingText, setThinkingText] = useState("");
  const [showThinking, setShowThinking] = useState(false);
  const [liveTools, setLiveTools] = useState<Array<{ callId: string; toolName: string; done?: boolean; isError?: boolean; ms?: number }>>([]);
  const [approvalReasons, setApprovalReasons] = useState<Record<string, string>>({});
  const [pendingClarification, setPendingClarification] = useState<AgentPendingClarification | null>(null);
  const [clarifyValues, setClarifyValues] = useState<Record<string, unknown>>({});
  const [clarifyError, setClarifyError] = useState<string>("");
  const [busy, setBusy] = useState(false);
  const streamCtrlRef = useRef<AbortController | null>(null);

  const seedClarifyValues = (pc: AgentPendingClarification | null) => {
    setPendingClarification(pc);
    setClarifyError("");
    if (!pc) {
      setClarifyValues({});
      return;
    }
    const init: Record<string, unknown> = {};
    for (const f of pc.fields ?? []) {
      if (f.default !== undefined && f.default !== null) init[f.name] = f.default;
      else if (f.type === "boolean") init[f.name] = false;
      else init[f.name] = "";
    }
    setClarifyValues(init);
  };

  const loadSessionDetail = useCallback(
    async (sid: string) => {
      try {
        const d = await getAgentSession(persona, sid);
        setSession(d.session);
        setMode(d.session.permissionMode);
        setMessages(d.messages ?? []);
        setApprovals(d.approvals ?? []);
        setSubagents(d.subagents ?? []);
        seedClarifyValues(d.session.pendingClarification ?? null);
        if (d.session.status !== "RUNNING") setBusy(false);
      } catch {
        // ignore if unreachable
      }
    },
    [persona],
  );

  const refreshSessions = useCallback(async () => {
    try {
      const list = await listAgentSessions(persona, taskId);
      setSessions(list);
      if (list.length > 0) {
        await loadSessionDetail(list[0].sessionId);
      } else {
        setSession(null);
        setMessages([]);
        setApprovals([]);
        setSubagents([]);
      }
    } catch {
      // agent-service optional
    }
  }, [persona, taskId, loadSessionDetail]);

  useEffect(() => {
    void refreshSessions();
    return () => {
      streamCtrlRef.current?.abort();
    };
  }, [refreshSessions]);

  const attachStream = useCallback(
    (sid: string) => {
      streamCtrlRef.current?.abort();
      streamCtrlRef.current = streamAgentEvents(persona, sid, (ev) => {
        if (ev.type === "thinking.delta") {
          setThinkingText((prev) => prev + String(ev.payload.delta ?? ""));
        } else if (ev.type === "text.delta") {
          setStreamingText((prev) => prev + String(ev.payload.delta ?? ""));
        } else if (ev.type === "tool.started") {
          setLiveTools((prev) => [
            ...prev,
            { callId: String(ev.payload.callId ?? ""), toolName: String(ev.payload.toolName ?? "") },
          ]);
        } else if (ev.type === "tool.finished") {
          const cid = String(ev.payload.callId ?? "");
          setLiveTools((prev) =>
            prev.map((t) =>
              t.callId === cid
                ? { ...t, done: true, isError: Boolean(ev.payload.isError), ms: Number(ev.payload.durationMs ?? 0) }
                : t,
            ),
          );
        } else if (
          ev.type === "session.completed" ||
          ev.type === "approval.requested" ||
          ev.type === "approval.resolved" ||
          ev.type === "clarification.requested" ||
          ev.type === "clarification.answered" ||
          ev.type === "session.aborted" ||
          ev.type === "session.error" ||
          ev.type === "turn.completed"
        ) {
          if (ev.type !== "turn.completed") {
            setStreamingText("");
            setBusy(false);
          }
          void loadSessionDetail(sid);
          if (ev.type === "approval.resolved" && onDataMutated) {
            void onDataMutated();
          }
        }
      });
    },
    [persona, loadSessionDetail, onDataMutated],
  );

  async function ensureSession(): Promise<AgentSession> {
    if (session) return session;
    const created = await createAgentSession(persona, {
      taskId,
      permissionMode: mode,
      title: `${taskId} 任务智能助手`,
    });
    setSession(created);
    setSessions((prev) => [created, ...prev]);
    return created;
  }

  async function handleSend(overrideText?: string) {
    const text = (overrideText ?? prompt).trim();
    if (!text) return;
    setBusy(true);
    setStreamingText("");
    setThinkingText("");
    setLiveTools([]);
    if (!overrideText) setPrompt("");
    try {
      const s = await ensureSession();
      attachStream(s.sessionId);
      await sendAgentMessage(persona, s.sessionId, text, mode);
    } catch (e) {
      setBusy(false);
      onNotice(e instanceof Error ? e.message : String(e), Intent.DANGER);
    }
  }

  async function handleDecide(app: AgentApproval, approve: boolean) {
    if (app.requesterId === persona.userId) {
      onNotice("职责分离：发起人不可审批本人提交的智能体动作单。", Intent.WARNING);
      return;
    }
    const reason = (approvalReasons[app.approvalId] ?? "").trim();
    if (!approve && (reason.length < 1 || reason.length > 500)) {
      onNotice("拒绝操作必须填写 1–500 字的原因说明。", Intent.WARNING);
      return;
    }
    try {
      setBusy(true);
      await decideAgentApproval(persona, app.approvalId, approve, reason || "任务工作区确认通过");
      onNotice(approve ? "已审批通过，正在执行受控动作并恢复智能体推理" : "已拒绝该审批单", approve ? Intent.SUCCESS : Intent.WARNING);
      if (session) await loadSessionDetail(session.sessionId);
      if (onDataMutated) await onDataMutated();
    } catch (e) {
      setBusy(false);
      onNotice(e instanceof Error ? e.message : String(e), Intent.DANGER);
    }
  }

  function coerceClarifyAnswer(field: AgentClarificationField, raw: unknown): unknown {
    if (field.type === "boolean") return Boolean(raw);
    const s = raw == null ? "" : String(raw).trim();
    if (s === "") return "";
    if (field.type === "integer") {
      const n = Number(s);
      return Number.isFinite(n) ? Math.trunc(n) : s;
    }
    if (field.type === "number") {
      const n = Number(s);
      return Number.isFinite(n) ? n : s;
    }
    return s;
  }

  async function handleSubmitClarification() {
    if (!session || !pendingClarification) return;
    const answers: Record<string, unknown> = {};
    for (const f of pendingClarification.fields ?? []) {
      const val = coerceClarifyAnswer(f, clarifyValues[f.name]);
      if (f.required && (val === "" || val === null || val === undefined)) {
        setClarifyError(`请填写必填字段：${f.label}`);
        return;
      }
      if (val !== "") answers[f.name] = val;
    }
    setClarifyError("");
    setBusy(true);
    try {
      await submitAgentClarification(persona, session.sessionId, pendingClarification.clarificationId, answers, false);
      onNotice("已提交补充参数，正在恢复智能体推理", Intent.PRIMARY);
      attachStream(session.sessionId);
      await loadSessionDetail(session.sessionId);
    } catch (e) {
      setBusy(false);
      setClarifyError(e instanceof Error ? e.message : String(e));
    }
  }

  const quickPrompts =
    taskType === "FINANCE_RECON"
      ? [
          selectedItemLabel ? `解释 ${selectedItemLabel} 差异依据与源行定位` : "汇总本任务异常、漏填与无法核对项",
          "沙箱推演切换容差规则 v2 重核并提交审批",
          "派发子代理深度审计当前核对合规边界",
        ]
      : [
          selectedItemLabel ? `解释 ${selectedItemLabel} 匹配状态与知识出处` : "汇总本问卷需人工与跨部门协作题目",
          "对过期题 Q03 发起单题跨部门分派协作审批",
          "派发子代理深度审计当前问卷合规风险",
        ];

  const pendingApprovals = approvals.filter((a) => a.status === "PENDING");

  return (
    <div className="ea-card" style={{ borderColor: "#bfd3f2", background: "#fbfdff" }}>
      <div className="ea-card-title" style={{ marginBottom: 6 }}>
        <span style={{ display: "flex", alignItems: "center", gap: 6 }}>
          <strong>任务智能体 Agent (多轮 SSE · CoW 沙箱)</strong>
          {session && <Tag minimal intent={session.status === "WAITING_APPROVAL" ? Intent.WARNING : Intent.PRIMARY}>{session.status}</Tag>}
        </span>
        <div style={{ display: "flex", gap: 4, alignItems: "center" }}>
          <HTMLSelect
            minimal
            value={mode}
            onChange={(e) => setMode(e.target.value as "plan" | "default" | "auto_safe")}
            style={{ fontSize: 11 }}
          >
            <option value="plan">Plan (只读)</option>
            <option value="default">Default (沙箱+审批)</option>
            <option value="auto_safe">Auto-Safe</option>
          </HTMLSelect>
          {session && (
            <Button
              small
              minimal
              title="上下文压缩 /compact"
              icon="compressed"
              onClick={async () => {
                await compactAgentSession(persona, session.sessionId);
                await loadSessionDetail(session.sessionId);
                onNotice("已完成会话上下文压缩 (/compact)", Intent.PRIMARY);
              }}
            />
          )}
          <Button
            small
            minimal
            title="新建任务会话"
            icon="plus"
            onClick={async () => {
              streamCtrlRef.current?.abort();
              const created = await createAgentSession(persona, { taskId, permissionMode: mode });
              setSession(created);
              setSessions((prev) => [created, ...prev]);
              setMessages([]);
              setApprovals([]);
              setSubagents([]);
              setStreamingText("");
              setThinkingText("");
              setLiveTools([]);
            }}
          />
        </div>
      </div>

      {sessions.length > 1 && (
        <div style={{ marginBottom: 6, display: "flex", alignItems: "center", gap: 6, fontSize: 11 }}>
          <span className="ea-muted">历史会话:</span>
          <HTMLSelect
            minimal
            value={session?.sessionId ?? ""}
            onChange={(e) => {
              void loadSessionDetail(e.target.value);
              attachStream(e.target.value);
            }}
            style={{ fontSize: 11 }}
          >
            {sessions.map((s) => (
              <option key={s.sessionId} value={s.sessionId}>
                {s.sessionId} ({s.status})
              </option>
            ))}
          </HTMLSelect>
        </div>
      )}

      {/* Quick Prompt Chips */}
      <div style={{ display: "flex", gap: 4, flexWrap: "wrap", marginBottom: 8 }}>
        {quickPrompts.map((qp) => (
          <Button key={qp} small outlined style={{ fontSize: 11 }} disabled={busy} onClick={() => void handleSend(qp)}>
            {qp}
          </Button>
        ))}
      </div>

      {/* Live Tool Calls & Thinking Collapse */}
      {(thinkingText || liveTools.length > 0) && (
        <div style={{ background: "#f2f6fc", border: "1px solid #d5e3f7", borderRadius: 4, padding: "6px 8px", marginBottom: 8, fontSize: 11.5 }}>
          <div style={{ display: "flex", justifyContent: "space-between", alignItems: "center" }}>
            <span className="ea-muted">
              工具调用 ({liveTools.length}) {subagents.length > 0 ? `· 子代理 (${subagents.length})` : ""}
            </span>
            {thinkingText && (
              <Button small minimal style={{ fontSize: 11 }} onClick={() => setShowThinking((v) => !v)}>
                {showThinking ? "收起思考" : "展开思考"}
              </Button>
            )}
          </div>
          {liveTools.length > 0 && (
            <div style={{ display: "flex", gap: 4, flexWrap: "wrap", marginTop: 4 }}>
              {liveTools.map((t, i) => (
                <Tag key={`${t.callId}-${i}`} minimal intent={t.isError ? Intent.DANGER : t.done ? Intent.SUCCESS : Intent.PRIMARY} style={{ fontSize: 10.5 }}>
                  {t.done ? (t.isError ? "✗ " : "✓ ") : "⚙ "}
                  {t.toolName}
                  {t.ms ? ` (${t.ms}ms)` : ""}
                </Tag>
              ))}
            </div>
          )}
          {showThinking && thinkingText && (
            <div style={{ marginTop: 6, color: "#4f5f75", fontStyle: "italic", whiteSpace: "pre-wrap" }}>{thinkingText}</div>
          )}
        </div>
      )}

      {/* Conversation Transcript */}
      <div style={{ maxHeight: 260, overflowY: "auto", marginBottom: 8, display: "flex", flexDirection: "column", gap: 6 }}>
        {messages
          .filter((m) => m.role === "user" || m.role === "assistant" || m.role === "compaction")
          .map((m) => {
            const text = m.content
              .filter((b) => b.type === "text" && b.text)
              .map((b) => b.text)
              .join("\n");
            if (!text) return null;
            return (
              <div
                key={m.messageId}
                style={{
                  background: m.role === "user" ? "#e9f2ff" : m.role === "compaction" ? "#fff8e6" : "#fff",
                  border: "1px solid #e1e8f0",
                  borderRadius: 4,
                  padding: "7px 9px",
                  fontSize: 12,
                  lineHeight: 1.5,
                  whiteSpace: "pre-wrap",
                }}
              >
                <div style={{ fontSize: 10.5, fontWeight: 700, color: "#5c7080", marginBottom: 2 }}>
                  {m.role === "user" ? persona.displayName : m.role === "compaction" ? "上下文压缩检查点" : "Ontology AI Agent"}
                </div>
                <div>{text}</div>
                {m.role === "assistant" && onApplySuggestedNote && (
                  <Button
                    small
                    minimal
                    intent={Intent.PRIMARY}
                    style={{ marginTop: 4, fontSize: 11 }}
                    onClick={() => onApplySuggestedNote(text.slice(0, 200))}
                  >
                    采纳摘要至审核意见框
                  </Button>
                )}
              </div>
            );
          })}
        {streamingText && (
          <div style={{ background: "#fff", border: "1px solid #8abbff", borderRadius: 4, padding: "7px 9px", fontSize: 12, whiteSpace: "pre-wrap" }}>
            <div style={{ fontSize: 10.5, fontWeight: 700, color: "#2d72d2", marginBottom: 2 }}>Ontology AI Agent (流式输出中…)</div>
            {streamingText}
          </div>
        )}
      </div>

      {/* Inline Pending Structured Clarification Form (ask_clarification) */}
      {pendingClarification && (
        <div data-testid="workbench-agent-clarification-card">
          <Callout
            intent={Intent.PRIMARY}
            icon="help"
            style={{ marginBottom: 8, fontSize: 12 }}
          >
          <div style={{ fontWeight: 700, marginBottom: 3 }}>
            需要补充业务参数{pendingClarification.targetActionType ? ` · ${pendingClarification.targetActionType}` : ""}
          </div>
          <div style={{ marginBottom: 6 }}>{pendingClarification.question}</div>
          <div style={{ display: "flex", flexDirection: "column", gap: 6, marginBottom: 8 }}>
            {(pendingClarification.fields ?? []).map((f) => {
              const cur = clarifyValues[f.name];
              return (
                <label key={f.name} style={{ display: "flex", flexDirection: "column", gap: 2, fontSize: 11.5 }}>
                  <span>
                    {f.label}
                    {f.required ? " *" : ""}
                  </span>
                  {f.type === "enum" && f.enum && f.enum.length > 0 ? (
                    <HTMLSelect
                      minimal
                      value={String(cur ?? "")}
                      data-testid={`workbench-clarify-field-${f.name}`}
                      onChange={(e) => setClarifyValues((prev) => ({ ...prev, [f.name]: e.target.value }))}
                    >
                      <option value="">请选择...</option>
                      {f.enum.map((opt) => (
                        <option key={opt} value={opt}>
                          {opt}
                        </option>
                      ))}
                    </HTMLSelect>
                  ) : f.type === "objectRef" && f.options && f.options.length > 0 ? (
                    <HTMLSelect
                      minimal
                      value={String(cur ?? "")}
                      data-testid={`workbench-clarify-field-${f.name}`}
                      onChange={(e) => setClarifyValues((prev) => ({ ...prev, [f.name]: e.target.value }))}
                    >
                      <option value="">请选择...</option>
                      {f.options.map((opt) => (
                        <option key={opt.value} value={opt.value}>
                          {opt.label}
                        </option>
                      ))}
                    </HTMLSelect>
                  ) : f.type === "boolean" ? (
                    <input
                      type="checkbox"
                      checked={Boolean(cur)}
                      data-testid={`workbench-clarify-field-${f.name}`}
                      onChange={(e) => setClarifyValues((prev) => ({ ...prev, [f.name]: e.target.checked }))}
                    />
                  ) : (
                    <InputGroup
                      small
                      fill
                      type={f.type === "integer" || f.type === "number" ? "number" : f.type === "date" ? "date" : "text"}
                      value={String(cur ?? "")}
                      placeholder={f.description || f.label}
                      data-testid={`workbench-clarify-field-${f.name}`}
                      onChange={(e) => setClarifyValues((prev) => ({ ...prev, [f.name]: e.target.value }))}
                    />
                  )}
                </label>
              );
            })}
          </div>
          {clarifyError && (
            <div style={{ color: "#c23030", fontSize: 11.5, marginBottom: 6 }} data-testid="workbench-clarify-error">
              {clarifyError}
            </div>
          )}
          <Button
            small
            intent={Intent.PRIMARY}
            icon="send-message"
            loading={busy}
            data-testid="workbench-clarify-submit-btn"
            onClick={() => void handleSubmitClarification()}
          >
            提交参数并继续
          </Button>
          </Callout>
        </div>
      )}

      {/* Inline Pending Approvals (CoW Scenario Diff / Action Gate) */}
      {pendingApprovals.map((app) => {
        const isSelf = app.requesterId === persona.userId;
        return (
          <Callout key={app.approvalId} intent={Intent.WARNING} icon="endorsed" style={{ marginBottom: 8, fontSize: 12 }}>
            <div style={{ fontWeight: 700 }}>{app.title}</div>
            <div style={{ margin: "3px 0" }}>{app.summary}</div>
            <div className="ea-muted" style={{ fontSize: 11, marginBottom: 6 }}>
              审批单：<span className="ea-mono">{app.approvalId}</span> · 类型：{app.kind}
              {app.requiredApproverRole ? ` · 要求角色组：${app.requiredApproverRole}` : ""}
            </div>
            {isSelf ? (
              <div className="ea-muted" style={{ fontSize: 11.5 }}>
                发起人不可自行审批，请等待授权审核人处理。
              </div>
            ) : (
              <>
                <InputGroup
                  small
                  fill
                  placeholder="填写审批或拒绝原因（拒绝时必填 1–500 字）..."
                  value={approvalReasons[app.approvalId] ?? ""}
                  onChange={(e) =>
                    setApprovalReasons((prev) => ({ ...prev, [app.approvalId]: e.target.value }))
                  }
                  style={{ marginBottom: 6 }}
                />
                <div style={{ display: "flex", gap: 6 }}>
                  <Button small intent={Intent.SUCCESS} icon="tick" loading={busy} onClick={() => void handleDecide(app, true)}>
                    批准并落地
                  </Button>
                  <Button small intent={Intent.DANGER} outlined icon="cross" loading={busy} onClick={() => void handleDecide(app, false)}>
                    拒绝
                  </Button>
                </div>
              </>
            )}
          </Callout>
        );
      })}

      {/* Input Bar */}
      <div style={{ display: "flex", gap: 6 }}>
        <InputGroup
          small
          fill
          placeholder="输入问题，或要求沙箱推演/派发子代理审计..."
          value={prompt}
          onChange={(e) => setPrompt(e.target.value)}
          onKeyDown={(e) => {
            if (e.key === "Enter" && !busy) void handleSend();
          }}
        />
        {busy && session ? (
          <Button small intent={Intent.DANGER} icon="stop" onClick={() => void abortAgentSession(persona, session.sessionId)}>
            中止
          </Button>
        ) : (
          <Button small intent={Intent.PRIMARY} icon="send-message" loading={busy} onClick={() => void handleSend()}>
            发送
          </Button>
        )}
      </div>

      {session && (
        <div className="ea-muted ea-mono" style={{ fontSize: 10.5, marginTop: 6, display: "flex", justifyContent: "space-between" }}>
          <span>
            {session.providerName} / {session.modelName}
          </span>
          <span>
            in:{session.totalInputTokens} out:{session.totalOutputTokens} ¥{session.totalCostCny.toFixed(4)}
          </span>
        </div>
      )}
    </div>
  );
}
