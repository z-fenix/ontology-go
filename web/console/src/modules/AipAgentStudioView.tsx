import { Button, Callout, HTMLSelect, Icon, InputGroup, Intent, Tag } from "@blueprintjs/core";
import { useCallback, useEffect, useRef, useState } from "react";
import {
  abortAgentSession,
  compactAgentSession,
  createAgentSession,
  decideAgentApproval,
  forkAgentSession,
  getAgentCapabilities,
  getAgentSession,
  listAgentApprovals,
  listAgentSessions,
  sendAgentMessage,
  streamAgentEvents,
  type AgentApproval,
  type AgentCapabilities,
  type AgentMessage,
  type AgentSession,
  type SessionConfig,
} from "../api";
import type { CompiledOntology } from "../types";

interface Props {
  ontology: CompiledOntology;
  session: SessionConfig;
  onActivateScenario?: (scenarioId: string) => void;
}

export function AipAgentStudioView({ ontology, session, onActivateScenario }: Props) {
  const [caps, setCaps] = useState<AgentCapabilities | null>(null);
  const [sessions, setSessions] = useState<AgentSession[]>([]);
  const [active, setActive] = useState<AgentSession | null>(null);
  const [messages, setMessages] = useState<AgentMessage[]>([]);
  const [toolCalls, setToolCalls] = useState<Array<Record<string, unknown>>>([]);
  const [subagents, setSubagents] = useState<AgentSession[]>([]);
  const [approvals, setApprovals] = useState<AgentApproval[]>([]);

  const [mode, setMode] = useState<"plan" | "default" | "auto_safe">("default");
  const [modelKey, setModelKey] = useState("");
  const [prompt, setPrompt] = useState("");
  const [streaming, setStreaming] = useState("");
  const [thinking, setThinking] = useState("");
  const [showThinking, setShowThinking] = useState(false);
  const [busy, setBusy] = useState(false);
  const [err, setErr] = useState("");
  const streamRef = useRef<AbortController | null>(null);

  const loadDetail = useCallback(
    async (sid: string) => {
      try {
        const d = await getAgentSession(session, sid);
        setActive(d.session);
        setMode(d.session.permissionMode);
        setMessages(d.messages ?? []);
        setToolCalls(d.toolCalls ?? []);
        setSubagents(d.subagents ?? []);
        if (d.session.status !== "RUNNING") setBusy(false);
      } catch (e) {
        setErr((e as Error).message);
      }
    },
    [session],
  );

  const refreshAll = useCallback(async () => {
    setErr("");
    try {
      const [c, sessList, appList] = await Promise.all([
        getAgentCapabilities(session),
        listAgentSessions(session),
        listAgentApprovals(session, "PENDING"),
      ]);
      setCaps(c);
      setSessions(sessList);
      setApprovals(appList);
      if (c.models.length > 0 && !modelKey) {
        setModelKey(`${c.models[0].provider}:${c.models[0].model}`);
      }
      if (sessList.length > 0) {
        const top = sessList.find((s) => !s.parentSessionId) ?? sessList[0];
        await loadDetail(top.sessionId);
      } else {
        setActive(null);
        setMessages([]);
        setToolCalls([]);
        setSubagents([]);
      }
    } catch (e) {
      setErr((e as Error).message);
    }
  }, [session, modelKey, loadDetail]);

  useEffect(() => {
    void refreshAll();
    return () => {
      streamRef.current?.abort();
    };
  }, [ontology.apiName, session.actor, session.groups]);

  const attachSSE = useCallback(
    (sid: string) => {
      streamRef.current?.abort();
      streamRef.current = streamAgentEvents(session, sid, (ev) => {
        if (ev.type === "thinking.delta") {
          setThinking((p) => p + String(ev.payload.delta ?? ""));
        } else if (ev.type === "text.delta") {
          setStreaming((p) => p + String(ev.payload.delta ?? ""));
        } else if (
          ev.type === "session.completed" ||
          ev.type === "approval.requested" ||
          ev.type === "approval.resolved" ||
          ev.type === "session.aborted" ||
          ev.type === "session.error" ||
          ev.type === "turn.completed" ||
          ev.type === "tool.finished" ||
          ev.type === "subagent.finished"
        ) {
          if (ev.type !== "turn.completed" && ev.type !== "tool.finished" && ev.type !== "subagent.finished") {
            setStreaming("");
            setBusy(false);
          }
          void loadDetail(sid);
          listAgentApprovals(session, "PENDING").then(setApprovals).catch(() => {});
        }
      });
    },
    [session, loadDetail],
  );

  async function startNewSession() {
    const [prov, mod] = modelKey.includes(":") ? modelKey.split(":", 2) : ["", ""];
    const created = await createAgentSession(session, { permissionMode: mode, provider: prov, model: mod });
    setActive(created);
    setSessions((prev) => [created, ...prev]);
    setMessages([]);
    setToolCalls([]);
    setSubagents([]);
    setStreaming("");
    setThinking("");
    attachSSE(created.sessionId);
    return created;
  }

  async function handleSend(textOverride?: string) {
    const txt = (textOverride ?? prompt).trim();
    if (!txt) return;
    setErr("");
    setBusy(true);
    setStreaming("");
    setThinking("");
    if (!textOverride) setPrompt("");
    try {
      const s = active ?? (await startNewSession());
      attachSSE(s.sessionId);
      const [prov, mod] = modelKey.includes(":") ? modelKey.split(":", 2) : ["", ""];
      await sendAgentMessage(session, s.sessionId, txt, mode, prov, mod);
    } catch (e) {
      setBusy(false);
      setErr((e as Error).message);
    }
  }

  async function handleApproval(app: AgentApproval, approve: boolean) {
    try {
      setBusy(true);
      await decideAgentApproval(session, app.approvalId, approve, approve ? "AIP Agent Studio approved" : "Rejected in Studio");
      await refreshAll();
    } catch (e) {
      setBusy(false);
      setErr((e as Error).message);
    }
  }

  const starterPrompts =
    ontology.apiName === "supply_chain"
      ? [
          "评估当前全球供应链高危告警与履约率基线",
          "推演执行新加坡仓库调拨并在 CoW Scenario 生成审批 Diff",
          "派发子代理深度审计当前供应链韧性风险",
        ]
      : ontology.apiName === "enterprise_agent"
        ? [
            "汇总财务核对任务 TASK-FIN-202611 异常、漏填与无法核对项",
            "分析客户问卷 TASK-QST-202612 并对过期题发起单题协作审批",
            "派发子代理深度审计当前企业工作台运营指标与合规边界",
          ]
        : [
            "汇总当前 MRO 机队状态与未闭环工单",
            "派发子代理深度审计在修航空器工单风险",
          ];

  return (
    <div className="pane-content" style={{ display: "grid", gridTemplateColumns: "270px 1fr 310px", gap: 12, height: "100%" }}>
      {/* LEFT: Sessions, Fork Tree, Skills / Hooks / MCP Inspector */}
      <div style={{ display: "flex", flexDirection: "column", gap: 10, minHeight: 0, overflowY: "auto" }}>
        <div className="f-panel">
          <div className="f-panel-header">
            <div className="f-panel-title">
              <Icon icon="chat" /> Sessions ({sessions.length})
            </div>
            <Button small intent={Intent.PRIMARY} icon="plus" onClick={() => void startNewSession()}>
              New
            </Button>
          </div>
          {sessions.length === 0 ? (
            <div className="f-muted" style={{ fontSize: 12 }}>
              No persisted sessions for <code>{ontology.apiName}</code> yet.
            </div>
          ) : (
            sessions.map((s) => (
              <div
                key={s.sessionId}
                onClick={() => {
                  void loadDetail(s.sessionId);
                  attachSSE(s.sessionId);
                }}
                style={{
                  padding: "7px 8px",
                  borderRadius: 4,
                  marginBottom: 4,
                  cursor: "pointer",
                  border: active?.sessionId === s.sessionId ? "1px solid #2d72d2" : "1px solid #e5e8eb",
                  background: active?.sessionId === s.sessionId ? "#eef5ff" : "#fff",
                  marginLeft: s.parentSessionId ? 14 : 0,
                }}
              >
                <div style={{ display: "flex", justifyContent: "space-between", alignItems: "center", fontSize: 12 }}>
                  <strong style={{ overflow: "hidden", textOverflow: "ellipsis", whiteSpace: "nowrap", maxWidth: 145 }}>
                    {s.parentSessionId ? `↳ [${s.subagentRole}] ` : s.forkedFromSessionId ? "⑂ " : ""}
                    {s.title}
                  </strong>
                  <Tag minimal style={{ fontSize: 10 }} intent={s.status === "WAITING_APPROVAL" ? Intent.WARNING : Intent.NONE}>
                    {s.status}
                  </Tag>
                </div>
                <div className="f-mono f-muted" style={{ fontSize: 10.5, marginTop: 2 }}>
                  {s.sessionId} · {s.permissionMode} · ¥{s.totalCostCny.toFixed(3)}
                </div>
              </div>
            ))
          )}
        </div>

        {caps && (
          <div className="f-panel">
            <div className="f-panel-header">
              <div className="f-panel-title">
                <Icon icon="shield" /> Runtime Capabilities
              </div>
            </div>
            <div style={{ fontSize: 11.5, marginBottom: 8 }}>
              <div style={{ fontWeight: 600, marginBottom: 4 }}>Domain Skills ({caps.skills.length})</div>
              {caps.skills.map((sk) => (
                <div key={sk.name} style={{ marginBottom: 4 }}>
                  <Tag minimal intent={Intent.PRIMARY} className="f-mono" style={{ fontSize: 10.5 }}>
                    {sk.name}
                  </Tag>
                  <div className="f-muted" style={{ fontSize: 11 }}>{sk.description}</div>
                </div>
              ))}
            </div>
            <div style={{ fontSize: 11.5, marginBottom: 8 }}>
              <div style={{ fontWeight: 600, marginBottom: 4 }}>Governance Hooks ({caps.hooks.length})</div>
              <div style={{ display: "flex", gap: 4, flexWrap: "wrap" }}>
                {caps.hooks.map((hk) => (
                  <Tag key={hk} minimal intent={Intent.SUCCESS} className="f-mono" style={{ fontSize: 10 }}>
                    {hk}
                  </Tag>
                ))}
              </div>
            </div>
            <div style={{ fontSize: 11.5 }}>
              <div style={{ fontWeight: 600, marginBottom: 4 }}>External MCP ({caps.mcpServers.length})</div>
              {caps.mcpServers.length === 0 ? (
                <span className="f-muted">None configured (set ONTO_AGENT_MCP_SERVERS)</span>
              ) : (
                caps.mcpServers.map((m) => <Tag key={m} minimal>{m}</Tag>)
              )}
            </div>
          </div>
        )}
      </div>

      {/* CENTER: Streaming Multi-Turn Agent Chat Workspace */}
      <div className="f-panel" style={{ display: "flex", flexDirection: "column", minHeight: 0 }}>
        <div className="f-panel-header" style={{ flexWrap: "wrap", gap: 6 }}>
          <div className="f-panel-title">
            <Icon icon="predictive-analysis" color="#2d72d2" /> AIP Agent Studio
            <Tag minimal className="f-mono">{ontology.apiName}</Tag>
            {active?.activeScenarioId && (
              <Tag intent={Intent.WARNING} className="f-mono" interactive onClick={() => onActivateScenario?.(active.activeScenarioId!)}>
                Scenario: {active.activeScenarioId}
              </Tag>
            )}
          </div>
          <div style={{ display: "flex", gap: 6, alignItems: "center" }}>
            <HTMLSelect minimal value={mode} onChange={(e) => setMode(e.target.value as "plan" | "default" | "auto_safe")} style={{ fontSize: 12 }}>
              <option value="plan">Mode: Plan (Read-Only)</option>
              <option value="default">Mode: Default (CoW Sandbox + Approval)</option>
              <option value="auto_safe">Mode: Auto-Safe</option>
            </HTMLSelect>
            {caps && (
              <HTMLSelect minimal value={modelKey} onChange={(e) => setModelKey(e.target.value)} style={{ fontSize: 12, maxWidth: 210 }}>
                {caps.models.map((m) => (
                  <option key={`${m.provider}:${m.model}`} value={`${m.provider}:${m.model}`}>
                    {m.label}
                  </option>
                ))}
              </HTMLSelect>
            )}
            {active && (
              <>
                <Button small minimal icon="compressed" title="/compact" onClick={() => void compactAgentSession(session, active.sessionId).then(() => loadDetail(active.sessionId))}>
                  Compact
                </Button>
                <Button small minimal icon="git-branch" title="/fork" onClick={() => void forkAgentSession(session, active.sessionId).then((f) => { setSessions((p) => [f, ...p]); void loadDetail(f.sessionId); })}>
                  Fork
                </Button>
              </>
            )}
          </div>
        </div>

        {err && <Callout intent={Intent.DANGER} style={{ marginBottom: 8 }}>{err}</Callout>}

        <div style={{ display: "flex", gap: 6, flexWrap: "wrap", marginBottom: 10 }}>
          {starterPrompts.map((p) => (
            <Button key={p} small outlined disabled={busy} onClick={() => void handleSend(p)}>
              {p}
            </Button>
          ))}
        </div>

        {thinking && (
          <div style={{ background: "#f5f8fa", border: "1px solid #d8e1e8", borderRadius: 4, padding: "6px 10px", marginBottom: 8, fontSize: 12 }}>
            <div style={{ display: "flex", justifyContent: "space-between", alignItems: "center" }}>
              <span className="f-muted">Extended Thinking / Planner Reasoning</span>
              <Button small minimal onClick={() => setShowThinking((v) => !v)}>{showThinking ? "Hide" : "Show"}</Button>
            </div>
            {showThinking && <div style={{ marginTop: 4, fontStyle: "italic", whiteSpace: "pre-wrap" }}>{thinking}</div>}
          </div>
        )}

        <div style={{ flex: 1, overflowY: "auto", display: "flex", flexDirection: "column", gap: 8, paddingRight: 4 }}>
          {messages
            .filter((m) => m.role === "user" || m.role === "assistant" || m.role === "compaction")
            .map((m) => {
              const text = m.content.filter((b) => b.type === "text" && b.text).map((b) => b.text).join("\n");
              if (!text) return null;
              return (
                <div
                  key={m.messageId}
                  style={{
                    padding: "10px 12px",
                    borderRadius: 6,
                    background: m.role === "user" ? "#ebf3ff" : m.role === "compaction" ? "#fff8e1" : "#fff",
                    border: "1px solid #dce3ea",
                    whiteSpace: "pre-wrap",
                    fontSize: 12.5,
                    lineHeight: 1.55,
                  }}
                >
                  <div style={{ fontSize: 11, fontWeight: 700, color: "#5c7080", marginBottom: 4 }}>
                    {m.role === "user" ? `${session.actor} (Prompt #${m.seq})` : m.role === "compaction" ? "Compaction Checkpoint" : "AIP Ontology Agent"}
                  </div>
                  {text}
                </div>
              );
            })}
          {streaming && (
            <div style={{ padding: "10px 12px", borderRadius: 6, background: "#fff", border: "1px solid #4c90f0", whiteSpace: "pre-wrap", fontSize: 12.5 }}>
              <div style={{ fontSize: 11, fontWeight: 700, color: "#2d72d2", marginBottom: 4 }}>AIP Ontology Agent (Streaming…)</div>
              {streaming}
            </div>
          )}
        </div>

        <div style={{ display: "flex", gap: 8, marginTop: 10, paddingTop: 10, borderTop: "1px solid #e5e8eb" }}>
          <InputGroup
            fill
            placeholder="Ask across objects, run read-only functions, stage CoW Scenario mutations, or delegate subagents..."
            value={prompt}
            onChange={(e) => setPrompt(e.target.value)}
            onKeyDown={(e) => {
              if (e.key === "Enter" && !busy) void handleSend();
            }}
          />
          {busy && active ? (
            <Button intent={Intent.DANGER} icon="stop" onClick={() => void abortAgentSession(session, active.sessionId)}>
              Abort
            </Button>
          ) : (
            <Button intent={Intent.PRIMARY} icon="send-message" loading={busy} onClick={() => void handleSend()}>
              Run
            </Button>
          )}
        </div>

        {active && (
          <div className="f-mono f-muted" style={{ fontSize: 11, marginTop: 6, display: "flex", justifyContent: "space-between" }}>
            <span>
              Session: {active.sessionId} · Provider: {active.providerName} ({active.modelName})
            </span>
            <span>
              Tokens: in={active.totalInputTokens} · out={active.totalOutputTokens} · cacheRead={active.totalCacheReadTokens} · Cost=¥{active.totalCostCny.toFixed(4)}
            </span>
          </div>
        )}
      </div>

      {/* RIGHT: Pending Approvals + Tool Execution & Subagent Audit */}
      <div style={{ display: "flex", flexDirection: "column", gap: 10, minHeight: 0, overflowY: "auto" }}>
        <div className="f-panel">
          <div className="f-panel-header">
            <div className="f-panel-title">
              <Icon icon="endorsed" color="#c87619" /> Pending Approvals ({approvals.length})
            </div>
            <Button small minimal icon="refresh" onClick={() => void listAgentApprovals(session, "PENDING").then(setApprovals)} />
          </div>
          {approvals.length === 0 ? (
            <div className="f-muted" style={{ fontSize: 12 }}>No pending Scenario or Action approvals.</div>
          ) : (
            approvals.map((app) => (
              <div key={app.approvalId} style={{ border: "1px solid #f2c97d", background: "#fffcf2", borderRadius: 4, padding: 9, marginBottom: 8, fontSize: 12 }}>
                <div style={{ fontWeight: 700, marginBottom: 2 }}>{app.title}</div>
                <div className="f-muted" style={{ fontSize: 11, marginBottom: 4 }}>{app.summary}</div>
                <div className="f-mono f-muted" style={{ fontSize: 10.5, marginBottom: 6 }}>
                  {app.approvalId} · by {app.requesterId} · {app.kind}
                </div>
                <div style={{ display: "flex", gap: 6 }}>
                  <Button small intent={Intent.SUCCESS} icon="tick" loading={busy} onClick={() => void handleApproval(app, true)}>
                    Approve &amp; Commit
                  </Button>
                  <Button small intent={Intent.DANGER} outlined icon="cross" loading={busy} onClick={() => void handleApproval(app, false)}>
                    Reject
                  </Button>
                </div>
              </div>
            ))
          )}
        </div>

        <div className="f-panel">
          <div className="f-panel-header">
            <div className="f-panel-title">
              <Icon icon="wrench" /> Tool &amp; Subagent Trace ({toolCalls.length})
            </div>
          </div>
          {subagents.length > 0 && (
            <div style={{ marginBottom: 8 }}>
              <div style={{ fontSize: 11, fontWeight: 600, marginBottom: 4 }}>Isolated Subagents ({subagents.length})</div>
              {subagents.map((sa) => (
                <Tag key={sa.sessionId} minimal intent={Intent.PRIMARY} style={{ marginRight: 4, marginBottom: 4, fontSize: 10.5 }}>
                  {sa.subagentRole} ({sa.permissionMode}) · {sa.status}
                </Tag>
              ))}
            </div>
          )}
          {toolCalls.length === 0 ? (
            <div className="f-muted" style={{ fontSize: 12 }}>No tool calls recorded in active session yet.</div>
          ) : (
            toolCalls.slice(-12).map((tc, i) => (
              <div key={String(tc.callId ?? i)} style={{ borderBottom: "1px solid #edf1f6", padding: "5px 0", fontSize: 11.5 }}>
                <div style={{ display: "flex", justifyContent: "space-between", alignItems: "center" }}>
                  <strong className="f-mono">{String(tc.toolName)}</strong>
                  <Tag minimal intent={tc.status === "FAILED" || tc.status === "DENIED" ? Intent.DANGER : tc.status === "PENDING" ? Intent.WARNING : Intent.SUCCESS} style={{ fontSize: 10 }}>
                    {String(tc.decision)} / {String(tc.status)}
                  </Tag>
                </div>
                <div className="f-muted" style={{ fontSize: 10.5, marginTop: 2, overflow: "hidden", textOverflow: "ellipsis", whiteSpace: "nowrap" }}>
                  {String(tc.resultSummary ?? "")}
                </div>
              </div>
            ))
          )}
        </div>
      </div>
    </div>
  );
}
