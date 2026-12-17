import {
  CheckCircle2,
  ChevronDown,
  ChevronRight,
  GitBranch,
  GitFork,
  Minimize2,
  Plus,
  Send,
  ShieldCheck,
  Sparkles,
  Square,
  Wrench,
  XCircle,
} from "lucide-react";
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
import { MarkdownContent } from "../components/MarkdownContent";
import {
  Badge,
  Button,
  Callout,
  Card,
  CardBody,
  CardHeader,
  EmptyState,
  Input,
  SegmentedControl,
  Select,
  useToast,
} from "../design-system";
import type { CompiledOntology } from "../types";

interface Props {
  ontology: CompiledOntology;
  session: SessionConfig;
  onActivateScenario?: (scenarioId: string) => void;
}

const MODE_LABELS: Record<"plan" | "default" | "auto_safe", string> = {
  plan: "只读规划 (Plan)",
  default: "CoW 审批确认 (Default)",
  auto_safe: "安全自动执行 (Auto Safe)",
};

export function AipAgentStudioView({ ontology, session, onActivateScenario }: Props) {
  const { toast } = useToast();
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
  const [rightTab, setRightTab] = useState<"skills" | "approvals" | "hooks">("skills");
  const [busy, setBusy] = useState(false);
  const [err, setErr] = useState("");
  const streamRef = useRef<AbortController | null>(null);
  const chatEndRef = useRef<HTMLDivElement | null>(null);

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

  useEffect(() => {
    chatEndRef.current?.scrollIntoView({ behavior: "smooth" });
  }, [messages.length, streaming]);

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

  async function handleDecide(approvalId: string, approve: boolean) {
    try {
      await decideAgentApproval(session, approvalId, approve, approve ? "控制台人工审批通过" : "控制台人工驳回");
      toast(approve ? "已批准 AIP 写操作" : "已驳回 AIP 写操作", { tone: approve ? "success" : "warning" });
      setApprovals((prev) => prev.filter((a) => a.approvalId !== approvalId));
      if (active) void loadDetail(active.sessionId);
    } catch (e) {
      toast("审批处理失败", { tone: "danger", detail: (e as Error).message });
    }
  }

  const rootSessions = sessions.filter((s) => !s.parentSessionId);

  return (
    <div className="grid grid-cols-1 lg:grid-cols-[240px_1fr_300px] flex-1 min-h-0 overflow-hidden">
      {/* ====================================================================
          LEFT COLUMN: Sessions & Anchored Ontology Context
          ==================================================================== */}
      <aside
        className="flex flex-col p-3 gap-3 overflow-hidden"
        style={{ background: "var(--bg-surface)", borderRight: "1px solid var(--border-subtle)" }}
      >
        <Button variant="primary" icon={<Plus size={14} />} className="w-full" onClick={() => void startNewSession()}>
          新建 AIP 协同会话
        </Button>

        <div
          className="rounded-[8px] border px-3 py-2.5"
          style={{ background: "var(--accent-soft)", borderColor: "var(--accent-border)" }}
        >
          <div className="text-[11px] font-semibold mb-0.5" style={{ color: "var(--accent-text)" }}>
            当前锚定本体上下文
          </div>
          <div className="font-mono-num text-[12.5px] font-bold">
            {ontology.apiName} · v{ontology.version}
          </div>
          <div className="text-[11.5px] mt-0.5" style={{ color: "var(--text-secondary)" }}>
            策略：{MODE_LABELS[mode]}
          </div>
        </div>

        <div className="text-[11px] font-semibold px-1" style={{ color: "var(--text-faint)" }}>
          历史会话 ({rootSessions.length})
        </div>

        <div className="flex-1 overflow-y-auto flex flex-col gap-1">
          {rootSessions.length === 0 ? (
            <div className="text-[12px] px-2 py-4 text-center" style={{ color: "var(--text-muted)" }}>
              暂无历史会话，点击上方按钮开启受治理 AI 对话
            </div>
          ) : (
            rootSessions.map((s) => {
              const isSelected = active?.sessionId === s.sessionId;
              return (
                <button
                  key={s.sessionId}
                  type="button"
                  onClick={() => {
                    void loadDetail(s.sessionId);
                    attachSSE(s.sessionId);
                  }}
                  className="flex flex-col items-start gap-0.5 w-full rounded-[7px] px-2.5 py-2 text-left cursor-pointer transition-colors"
                  style={
                    isSelected
                      ? { background: "var(--accent-soft)", color: "var(--accent-text)" }
                      : { background: "transparent", color: "var(--text-secondary)" }
                  }
                >
                  <span className="text-[12.5px] font-semibold truncate w-full">{s.title || "未命名业务推演"}</span>
                  <span className="font-mono-num text-[10.5px] opacity-80">
                    {s.status} · {s.totalInputTokens + s.totalOutputTokens} tok
                  </span>
                </button>
              );
            })
          )}
        </div>
      </aside>

      {/* ====================================================================
          CENTER COLUMN: Streaming Conversation + Tool Timeline + Approval Card
          ==================================================================== */}
      <section className="flex flex-col min-w-0 min-h-0 overflow-hidden" style={{ background: "var(--bg-canvas)" }}>
        {/* Chat Header */}
        <div
          className="px-5 py-2.5 flex items-center justify-between gap-3 flex-wrap shrink-0"
          style={{ background: "var(--bg-surface)", borderBottom: "1px solid var(--border-subtle)" }}
        >
          <div className="flex items-center gap-2 flex-wrap min-w-0">
            <strong className="text-[13.5px] truncate">{active?.title || "AIP 本体协同工作区"}</strong>
            <Badge tone="ai" mono>委托身份: {session.actor}</Badge>
            {active?.activeScenarioId && onActivateScenario && (
              <Button size="xs" variant="warning" icon={<GitBranch size={11} />} onClick={() => onActivateScenario(active.activeScenarioId!)}>
                查看沙箱 {active.activeScenarioId.slice(0, 10)}
              </Button>
            )}
          </div>

          <div className="flex items-center gap-1.5">
            {active && (
              <>
                <Button
                  size="xs"
                  icon={<Minimize2 size={11} />}
                  onClick={async () => {
                    await compactAgentSession(session, active.sessionId);
                    toast("已压缩对话上下文", { tone: "info" });
                    void loadDetail(active.sessionId);
                  }}
                >
                  压缩上下文
                </Button>
                <Button
                  size="xs"
                  icon={<GitFork size={11} />}
                  onClick={async () => {
                    const forked = await forkAgentSession(session, active.sessionId);
                    setSessions((p) => [forked, ...p]);
                    void loadDetail(forked.sessionId);
                    toast("已分叉新会话分支", { tone: "success" });
                  }}
                >
                  分叉
                </Button>
              </>
            )}
            <Badge tone="green" mono>SSE 就绪</Badge>
          </div>
        </div>

        {/* Messages Stream */}
        <div className="flex-1 overflow-y-auto px-6 py-5 flex flex-col gap-4">
          {err && <Callout tone="danger" title="智能体服务提示">{err}</Callout>}

          {messages.length === 0 && !streaming && (
            <div className="my-auto">
              <EmptyState
                icon={<Sparkles size={20} style={{ color: "var(--ai)" }} />}
                title={`欢迎进入 ${ontology.displayName || ontology.apiName} · AIP 智能体工作室`}
                description="智能体自动继承您的 OIDC 令牌与 OpenFGA 实时权限，支持多跳本体检索、可插拔函数仿真，所有写操作强制经由 CoW 沙箱与人工确认门禁。"
                action={
                  <div className="flex flex-wrap gap-2 justify-center">
                    <Button
                      size="sm"
                      onClick={() => void handleSend(`盘点当前 ${ontology.apiName} 本体域中核心对象类型、异常状态记录并给出治理建议。`)}
                    >
                      盘点异常对象与治理建议
                    </Button>
                    <Button
                      size="sm"
                      onClick={() => void handleSend(`列出 ${ontology.apiName} 当前可用的分析函数与动作契约。`)}
                    >
                      查看可用函数与动作契约
                    </Button>
                  </div>
                }
              />
            </div>
          )}

          {messages.map((msg) => {
            if (msg.role === "user") {
              const text = msg.content.map((c) => c.text).filter(Boolean).join("\n");
              return (
                <div
                  key={msg.messageId}
                  className="self-end max-w-[78%] rounded-[12px] rounded-br-[3px] px-4 py-2.5 text-[13px] text-white"
                  style={{ background: "var(--accent)" }}
                >
                  {text}
                </div>
              );
            }

            const toolBlocks = msg.content.filter((c) => c.type === "tool_use" || c.type === "tool_result");
            const textBlocks = msg.content.filter((c) => c.type === "text" && c.text);
            const thinkBlocks = msg.content.filter((c) => c.type === "thinking" && c.thinking);

            return (
              <Card key={msg.messageId} className="max-w-[94%] p-4 flex flex-col gap-3">
                <div className="flex items-center justify-between gap-2">
                  <div className="flex items-center gap-2">
                    <Badge tone="ai">AIP Agent</Badge>
                    {toolBlocks.length > 0 && (
                      <span className="text-[12px]" style={{ color: "var(--text-muted)" }}>
                        已执行 {toolBlocks.length} 项受治理工具调用
                      </span>
                    )}
                  </div>
                  <span className="font-mono-num text-[11px]" style={{ color: "var(--text-faint)" }}>
                    #{msg.seq}
                  </span>
                </div>

                {thinkBlocks.length > 0 && (
                  <div>
                    <button
                      type="button"
                      onClick={() => setShowThinking((v) => !v)}
                      className="inline-flex items-center gap-1 text-[11.5px] font-medium cursor-pointer"
                      style={{ color: "var(--text-muted)" }}
                    >
                      {showThinking ? <ChevronDown size={13} /> : <ChevronRight size={13} />}
                      推理思考过程
                    </button>
                    {showThinking && (
                      <div
                        className="mt-1.5 rounded-lg border px-3 py-2 text-[12px] whitespace-pre-wrap"
                        style={{ background: "var(--bg-surface-muted)", borderColor: "var(--border-subtle)", color: "var(--text-secondary)" }}
                      >
                        {thinkBlocks.map((b) => b.thinking).join("\n")}
                      </div>
                    )}
                  </div>
                )}

                {toolBlocks.length > 0 && (
                  <div className="flex flex-col gap-1.5">
                    {toolBlocks.map((tb, idx) => (
                      <div
                        key={idx}
                        className="flex items-center gap-2 rounded-[8px] border px-3 py-1.5 text-[12px]"
                        style={{ background: "var(--bg-surface-muted)", borderColor: "var(--border-subtle)" }}
                      >
                        <span style={{ color: tb.isError ? "var(--danger)" : "var(--success)" }} className="font-bold">
                          {tb.isError ? "✕" : "✓"}
                        </span>
                        <span className="font-mono-num font-semibold">{tb.toolName || tb.type}</span>
                        <span className="font-mono-num text-[11px] truncate flex-1" style={{ color: "var(--text-muted)" }}>
                          {tb.toolInput ? JSON.stringify(tb.toolInput) : tb.toolOutput?.slice(0, 120)}
                        </span>
                      </div>
                    ))}
                  </div>
                )}

                {textBlocks.length > 0 && (
                  <MarkdownContent content={textBlocks.map((b) => b.text).join("\n\n")} />
                )}
              </Card>
            );
          })}

          {(streaming || thinking) && (
            <Card className="max-w-[94%] p-4 flex flex-col gap-2">
              <div className="flex items-center gap-2">
                <Badge tone="ai">AIP Agent · 生成中</Badge>
                <span className="pulse-dot" />
              </div>
              {thinking && (
                <div className="text-[12px] italic" style={{ color: "var(--text-muted)" }}>
                  {thinking}
                </div>
              )}
              {streaming && <MarkdownContent content={streaming} />}
            </Card>
          )}

          {/* Inline CoW Human Approval Cards */}
          {approvals.map((ap) => (
            <div
              key={ap.approvalId}
              className="max-w-[94%] rounded-[10px] border p-3.5"
              style={{ background: "var(--warning-soft)", borderColor: "var(--warning-border)" }}
            >
              <div className="flex items-center justify-between gap-2 mb-1.5">
                <strong className="text-[12.5px]" style={{ color: "var(--warning-text)" }}>
                  人工确认门禁 · {ap.title}
                </strong>
                <Badge tone="green" mono>OpenFGA 鉴权核验</Badge>
              </div>
              <div className="mb-2.5">
                <MarkdownContent content={ap.summary} className="text-[12px]" />
              </div>
              <div className="flex items-center gap-2 flex-wrap">
                <Button size="sm" variant="success" icon={<CheckCircle2 size={12} />} onClick={() => void handleDecide(ap.approvalId, true)}>
                  批准并执行
                </Button>
                <Button size="sm" variant="danger" icon={<XCircle size={12} />} onClick={() => void handleDecide(ap.approvalId, false)}>
                  拒绝
                </Button>
              </div>
            </div>
          ))}

          <div ref={chatEndRef} />
        </div>

        {/* Bottom Prompt Composer */}
        <div className="px-5 py-3 shrink-0" style={{ background: "var(--bg-surface)", borderTop: "1px solid var(--border-subtle)" }}>
          <div
            className="rounded-[10px] border p-2.5 flex flex-col gap-2"
            style={{ background: "var(--bg-surface-muted)", borderColor: "var(--border-strong)" }}
          >
            <div className="flex items-center gap-2 flex-wrap">
              <Select
                value={mode}
                onChange={(e) => setMode(e.target.value as typeof mode)}
                className="h-6 text-[11.5px] px-2"
              >
                <option value="plan">只读规划 (Plan)</option>
                <option value="default">CoW 沙箱审批 (Default)</option>
                <option value="auto_safe">安全自动执行 (Auto Safe)</option>
              </Select>
              {caps && caps.models.length > 0 && (
                <Select
                  value={modelKey}
                  onChange={(e) => setModelKey(e.target.value)}
                  className="h-6 text-[11.5px] px-2 font-mono-num"
                >
                  {caps.models.map((m) => (
                    <option key={`${m.provider}:${m.model}`} value={`${m.provider}:${m.model}`}>
                      {m.label || `${m.provider}/${m.model}`}
                    </option>
                  ))}
                </Select>
              )}
              <Badge tone="amber" className="ml-auto">写操作受 CoW 保护</Badge>
            </div>

            <div className="flex items-center gap-2">
              <Input
                value={prompt}
                onChange={(e) => setPrompt(e.target.value)}
                onKeyDown={(e) => {
                  if (e.key === "Enter" && !e.shiftKey) {
                    e.preventDefault();
                    void handleSend();
                  }
                }}
                placeholder="输入业务分析指令、查询多跳本体关系或生成 CoW 沙箱改道/调度提案..."
                className="flex-1 border-0 bg-transparent focus:ring-0 px-1"
              />
              {busy && active ? (
                <Button
                  size="sm"
                  variant="danger"
                  icon={<Square size={12} />}
                  onClick={() => {
                    void abortAgentSession(session, active.sessionId);
                    setBusy(false);
                  }}
                >
                  中止
                </Button>
              ) : (
                <Button size="sm" variant="primary" icon={<Send size={12} />} loading={busy} onClick={() => void handleSend()}>
                  发送指令
                </Button>
              )}
            </div>
          </div>
        </div>
      </section>

      {/* ====================================================================
          RIGHT COLUMN: Skills / Approvals / Security Guardrails Inspector
          ==================================================================== */}
      <aside
        className="hidden lg:flex flex-col overflow-hidden"
        style={{ background: "var(--bg-surface)", borderLeft: "1px solid var(--border-subtle)" }}
      >
        <div className="px-3.5 py-3 shrink-0" style={{ borderBottom: "1px solid var(--border-subtle)" }}>
          <SegmentedControl
            value={rightTab}
            onChange={setRightTab}
            className="w-full"
            options={[
              { value: "skills", label: `技能 (${caps?.skills.length ?? 0})` },
              { value: "approvals", label: `审批 (${approvals.length})` },
              { value: "hooks", label: "护栏" },
            ]}
          />
        </div>

        <div className="flex-1 overflow-y-auto p-3.5 flex flex-col gap-3">
          {rightTab === "skills" && (
            <>
              <div className="text-[11.5px] font-semibold" style={{ color: "var(--text-muted)" }}>
                已加载业务技能 (Skills)
              </div>
              {(caps?.skills ?? []).length === 0 ? (
                <div className="text-[12px]" style={{ color: "var(--text-muted)" }}>
                  当前本体使用默认本体检索与动作工具集
                </div>
              ) : (
                caps!.skills.map((sk) => (
                  <div
                    key={sk.name}
                    className="rounded-lg border p-2.5"
                    style={{ borderColor: "var(--border-subtle)", background: "var(--bg-surface-muted)" }}
                  >
                    <div className="flex items-center justify-between gap-2">
                      <strong className="font-mono-num text-[12px] truncate">{sk.name}</strong>
                      <Badge tone="green">启用</Badge>
                    </div>
                    <div className="text-[11.5px] mt-1" style={{ color: "var(--text-muted)" }}>
                      {sk.description}
                    </div>
                  </div>
                ))
              )}

              {subagents.length > 0 && (
                <>
                  <div className="text-[11.5px] font-semibold mt-2" style={{ color: "var(--text-muted)" }}>
                    派生子智能体 ({subagents.length})
                  </div>
                  {subagents.map((sa) => (
                    <div key={sa.sessionId} className="rounded-lg border p-2.5 text-[12px]" style={{ borderColor: "var(--border-subtle)" }}>
                      <div className="font-semibold">{sa.subagentRole || sa.title}</div>
                      <div className="font-mono-num text-[11px]" style={{ color: "var(--text-muted)" }}>
                        {sa.status}
                      </div>
                    </div>
                  ))}
                </>
              )}
            </>
          )}

          {rightTab === "approvals" && (
            <>
              {approvals.length === 0 ? (
                <EmptyState icon={<ShieldCheck size={18} />} title="暂无待审批项" description="AI 触发高风险写操作时会自动挂起等待人工审批。" />
              ) : (
                approvals.map((ap) => (
                  <Card key={ap.approvalId} className="p-3 flex flex-col gap-2">
                    <div className="font-semibold text-[12.5px]">{ap.title}</div>
                    <MarkdownContent content={ap.summary} className="text-[12px]" />
                    <div className="flex gap-1.5">
                      <Button size="xs" variant="success" className="flex-1" onClick={() => void handleDecide(ap.approvalId, true)}>批准</Button>
                      <Button size="xs" variant="danger" className="flex-1" onClick={() => void handleDecide(ap.approvalId, false)}>驳回</Button>
                    </div>
                  </Card>
                ))
              )}
            </>
          )}

          {rightTab === "hooks" && (
            <div className="flex flex-col gap-2.5">
              <Card>
                <CardHeader title={<><Wrench size={13} /> 运行时治理钩子 (Hooks)</>} />
                <CardBody className="flex flex-col gap-2 text-[12px]">
                  {(caps?.hooks ?? ["PreToolUse · 写动作强制 CoW 隔离", "PostToolUse · OpenFGA 脱敏与审计落盘"]).map((h, i) => (
                    <div key={i} className="rounded-md border px-2.5 py-1.5 font-mono-num text-[11.5px]" style={{ borderColor: "var(--border-subtle)", background: "var(--bg-surface-muted)" }}>
                      {h}
                    </div>
                  ))}
                </CardBody>
              </Card>
              <Card>
                <CardHeader title="预算与并发护栏" />
                <CardBody className="text-[12px] flex flex-col gap-1.5 font-mono-num">
                  <div>最大轮次: {caps?.maxTurns ?? 12} turns</div>
                  <div>单会话成本上限: ¥{caps?.maxCostCny ?? 5}</div>
                  <div>工具调用计数: {toolCalls.length}</div>
                </CardBody>
              </Card>
            </div>
          )}
        </div>
      </aside>
    </div>
  );
}
