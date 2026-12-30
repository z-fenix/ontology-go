import {
  CheckCircle2,
  ChevronDown,
  ChevronRight,
  GitBranch,
  GitFork,
  Minimize2,
  Plus,
  Send,
  ShieldAlert,
  ShieldCheck,
  Sparkles,
  Square,
  Wrench,
  XCircle,
} from "lucide-react";
import { useCallback, useEffect, useRef, useState } from "react";
import { useTranslation } from "react-i18next";
import {
  abortAgentSession,
  answerAgentClarification,
  compactAgentSession,
  createAgentSession,
  decideAgentApproval,
  executeAgentApproval,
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
  type AgentMessageFeedback,
  type AgentSession,
  type SessionConfig,
} from "../api";
import { AIEngineeringPanel } from "../components/AIEngineeringPanel";
import { AgentClarificationCard } from "../components/AgentClarificationCard";
import { AgentGuardrailsPanel } from "../components/AgentGuardrailsPanel";
import { AgentMemoryPromptEvalPanel } from "../components/AgentMemoryPromptEvalPanel";
import { AgentMessageFeedbackBar } from "../components/AgentMessageFeedbackBar";
import { AgentTraceDebuggerPanel } from "../components/AgentTraceDebuggerPanel";
import { AgentWorkflowBuilder } from "../components/AgentWorkflowBuilder";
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
import { getCurrentLocale } from "../i18n";
import { resolveEnumLabel, resolveLabel, resolveOntologyName, translateApiError } from "../i18n/ontology";
import type { CompiledOntology } from "../types";

interface Props {
  ontology: CompiledOntology;
  session: SessionConfig;
  onActivateScenario?: (scenarioId: string) => void;
}

export function AipAgentStudioView({ ontology, session, onActivateScenario }: Props) {
  const { t } = useTranslation();
  const locale = getCurrentLocale();
  const { toast } = useToast();
  const ontDisplayName = resolveOntologyName(ontology.apiName, ontology.displayName, ontology.i18n, locale);

  const [caps, setCaps] = useState<AgentCapabilities | null>(null);
  const [sessions, setSessions] = useState<AgentSession[]>([]);
  const [active, setActive] = useState<AgentSession | null>(null);
  const [messages, setMessages] = useState<AgentMessage[]>([]);
  const [feedbackByMsg, setFeedbackByMsg] = useState<Record<string, AgentMessageFeedback>>({});
  const [toolCalls, setToolCalls] = useState<Array<Record<string, unknown>>>([]);
  const [subagents, setSubagents] = useState<AgentSession[]>([]);
  const [approvals, setApprovals] = useState<AgentApproval[]>([]);
  const [waiting, setWaiting] = useState<AgentApproval[]>([]);

  const [mode, setMode] = useState<"plan" | "default" | "auto_safe">("default");
  const [selectedAgentType, setSelectedAgentType] = useState<string>("");
  const [modelKey, setModelKey] = useState("");
  const [prompt, setPrompt] = useState("");
  const [streaming, setStreaming] = useState("");
  const [thinking, setThinking] = useState("");
  const [showThinking, setShowThinking] = useState(false);
  const [studioTab, setStudioTab] = useState<
    "chat" | "workflows" | "logic" | "traces" | "evals" | "security" | "quotas" | "memory" | "prompts" | "autonomous"
  >("chat");
  const [rightTab, setRightTab] = useState<"skills" | "approvals" | "hooks">("skills");
  const [busy, setBusy] = useState(false);
  const [err, setErr] = useState("");
  const streamRef = useRef<AbortController | null>(null);
  const chatEndRef = useRef<HTMLDivElement | null>(null);

  const modeLabel = (m: "plan" | "default" | "auto_safe") => t(`agent.mode_${m}`);

  const loadDetail = useCallback(
    async (sid: string) => {
      try {
        const d = await getAgentSession(session, sid);
        setActive(d.session);
        setMode(d.session.permissionMode);
        setMessages(d.messages ?? []);
        const fbMap: Record<string, AgentMessageFeedback> = {};
        for (const fb of d.feedback ?? []) {
          fbMap[fb.messageId] = fb;
        }
        setFeedbackByMsg(fbMap);
        setToolCalls(d.toolCalls ?? []);
        // Approved, but not carried out: the owner of the session was not signed in at the time.
        const open = new Set((d.toolCalls ?? []).filter((c) => c.status === "PENDING").map((c) => c.callId));
        setWaiting(
          d.session.actorId === session.actor
            ? (d.approvals ?? []).filter((a) => a.status === "APPROVED" && open.has(a.callId))
            : [],
        );
        setSubagents(d.subagents ?? []);
        if (d.session.status !== "RUNNING") setBusy(false);
      } catch (e) {
        setErr(translateApiError(e, t));
      }
    },
    [session, t],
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
      setErr(translateApiError(e, t));
    }
  }, [session, modelKey, loadDetail, t]);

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
        } else if (ev.type === "model.failover") {
          toast(
            t("aipResilience.failoverNotice", {
              from: `${String(ev.payload.fromProvider ?? "")}:${String(ev.payload.fromModel ?? "")}`,
              to: `${String(ev.payload.toProvider ?? "")}:${String(ev.payload.toModel ?? "")}`,
              reason: String(ev.payload.reason ?? ""),
            }),
            { tone: "warning" },
          );
        } else if (ev.type === "security.pii_redacted") {
          toast(
            t("aipResilience.piiAuditNotice", {
              count: Number(ev.payload.totalReplaced ?? 0),
            }),
            { tone: "info" },
          );
        } else if (
          ev.type === "session.completed" ||
          ev.type === "approval.requested" ||
          ev.type === "approval.resolved" ||
          ev.type === "clarification.requested" ||
          ev.type === "clarification.skipped" ||
          ev.type === "session.aborted" ||
          ev.type === "session.error" ||
          ev.type === "turn.completed" ||
          ev.type === "tool.finished" ||
          ev.type === "subagent.finished"
        ) {
          if (!["turn.completed", "tool.finished", "subagent.finished", "clarification.skipped"].includes(ev.type)) {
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
    const created = await createAgentSession(session, {
      permissionMode: mode,
      agentType: selectedAgentType || undefined,
      provider: prov,
      model: mod,
    });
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
      setErr(translateApiError(e, t));
    }
  }

  const [rejectingApprovalId, setRejectingApprovalId] = useState("");
  const [approvalRejectReason, setApprovalRejectReason] = useState("");

  async function handleDecide(approvalId: string, approve: boolean, requesterId?: string, explicitReason?: string) {
    const trimmed = (explicitReason ?? "").trim();
    const isSelf = Boolean(requesterId && requesterId === session.actor);
    if (!approve && !isSelf) {
      const count = Array.from(trimmed).length;
      if (count === 0) {
        toast(locale === "en-US" ? "Please enter a rejection reason." : "请填写驳回原因。", { tone: "danger" });
        return;
      }
      if (count > 500) {
        toast(locale === "en-US" ? "Rejection reason cannot exceed 500 characters." : "驳回原因不能超过 500 字。", { tone: "danger" });
        return;
      }
    }
    try {
      await decideAgentApproval(
        session,
        approvalId,
        approve,
        approve ? t("agent.approvalReasonApprove") : trimmed,
      );
      setRejectingApprovalId("");
      setApprovalRejectReason("");
      toast(approve ? t("agent.toastApproved") : t("agent.toastRejected"), { tone: approve ? "success" : "warning" });
      setApprovals((prev) => prev.filter((a) => a.approvalId !== approvalId));
      if (active) void loadDetail(active.sessionId);
    } catch (e) {
      toast(t("agent.toastApprovalFailed"), { tone: "danger", detail: translateApiError(e, t) });
    }
  }

  async function handleExecute(approvalId: string) {
    try {
      await executeAgentApproval(session, approvalId);
      toast(t("agent.toastExecuted"), { tone: "success" });
    } catch (e) {
      toast(t("agent.toastApprovalFailed"), { tone: "danger", detail: translateApiError(e, t) });
    }
    if (active) void loadDetail(active.sessionId);
  }

  const rootSessions = sessions.filter((s) => !s.parentSessionId);
  const agentTypes = Object.values(ontology.agentTypes ?? {}).sort((a, b) => a.apiName.localeCompare(b.apiName));
  const llmCount = Object.values(ontology.functionTypes ?? {}).filter((f) => f.kind === "llm" || Boolean(f.llm)).length;
  const isEn = locale === "en-US";

  return (
    <div className="flex flex-col flex-1 min-h-0 overflow-hidden">
      {/* Top Studio Mode Switcher: Conversational Agent | Workflows | AIP Logic | Evals | Guardrails | Prompts | Memory | Autonomous | Quotas */}
      <div
        className="flex flex-wrap items-center justify-between gap-2 px-5 py-2 border-b shrink-0"
        style={{ background: "var(--bg-surface)", borderColor: "var(--border-subtle)" }}
      >
        <div className="max-w-full overflow-x-auto">
          <SegmentedControl
            value={studioTab}
            onChange={(v) =>
              setStudioTab(
                v as "chat" | "workflows" | "logic" | "traces" | "evals" | "security" | "quotas" | "memory" | "prompts" | "autonomous",
              )
            }
            options={[
              { value: "chat", label: isEn ? "Agent Chat" : "智能体对话" },
              { value: "workflows", label: isEn ? "Workflows" : "工作流编排" },
              { value: "logic", label: isEn ? `AIP Logic (${llmCount})` : `AI 函数 (${llmCount})` },
              { value: "traces", label: t("traceDebugger.tabLabel") },
              { value: "evals", label: isEn ? "Evals" : "评测回归" },
              { value: "security", label: t("agentPlatform.tabSecurity") },
              { value: "prompts", label: isEn ? "Prompt A/B" : "提示词对比" },
              { value: "memory", label: isEn ? "Memory" : "领域记忆" },
              { value: "autonomous", label: isEn ? "Autonomous" : "自主智能体" },
              { value: "quotas", label: isEn ? "Quotas" : "配额账本" },
            ]}
          />
        </div>
        <span className="text-[11.5px] font-mono-num" style={{ color: "var(--text-muted)" }}>
          {ontDisplayName} · v{ontology.version}
        </span>
      </div>

      {studioTab === "workflows" ? (
        <AgentWorkflowBuilder ontology={ontology} session={session} />
      ) : studioTab === "traces" ? (
        <AgentTraceDebuggerPanel ontology={ontology} session={session} />
      ) : studioTab === "security" ? (
        <AgentGuardrailsPanel ontology={ontology} session={session} />
      ) : studioTab === "memory" || studioTab === "prompts" || studioTab === "autonomous" ? (
        <AgentMemoryPromptEvalPanel ontology={ontology} session={session} section={studioTab} />
      ) : studioTab !== "chat" ? (
        <AIEngineeringPanel ontology={ontology} session={session} section={studioTab} />
      ) : (
      <div className="grid grid-cols-1 lg:grid-cols-[240px_1fr_300px] flex-1 min-h-0 overflow-hidden">
      {/* LEFT COLUMN: Sessions & Anchored Ontology Context */}
      <aside
        className="flex flex-col p-3 gap-3 overflow-hidden"
        style={{ background: "var(--bg-surface)", borderRight: "1px solid var(--border-subtle)" }}
      >
        <Button variant="primary" icon={<Plus size={14} />} className="w-full" onClick={() => void startNewSession()}>
          {t("agent.newSession")}
        </Button>

        {agentTypes.length > 0 && (
          <div className="flex flex-col gap-1">
            <label className="text-[11px] font-semibold px-0.5" style={{ color: "var(--text-faint)" }}>
              {t("agentPlatform.agentTypeSelectorLabel")}
            </label>
            <Select
              value={selectedAgentType}
              onChange={(e) => {
                const next = e.target.value;
                setSelectedAgentType(next);
                const ag = ontology.agentTypes?.[next];
                if (ag?.permissionMode === "plan" || ag?.permissionMode === "default" || ag?.permissionMode === "auto_safe") {
                  setMode(ag.permissionMode);
                }
              }}
              className="w-full text-[12px]"
              data-testid="agent-type-selector"
            >
              <option value="">{t("agentPlatform.agentTypeGeneralExplorer")}</option>
              {agentTypes.map((ag) => (
                <option key={ag.apiName} value={ag.apiName}>
                  {resolveLabel(ag, locale, ag.apiName)} (v{ontology.version})
                </option>
              ))}
            </Select>
            {selectedAgentType &&
              (() => {
                const fedTypes = (ontology.agentTypes?.[selectedAgentType]?.capabilities?.objectTypes ?? []).filter((o) =>
                  o.includes("."),
                );
                if (fedTypes.length === 0) return null;
                return (
                  <div className="flex flex-wrap gap-1 pt-1" data-testid="agent-federated-capabilities">
                    <Badge tone="blue">{t("aipSubgraphMatrix.federatedReadOnlyBadge")}</Badge>
                    {fedTypes.map((ft) => (
                      <Badge key={ft} tone="neutral" mono>
                        {ft}
                      </Badge>
                    ))}
                  </div>
                );
              })()}
            {selectedAgentType && ontology.agentTypes?.[selectedAgentType] && (() => {
              const ag = ontology.agentTypes[selectedAgentType];
              const kSources = ag.capabilities?.knowledgeSources ?? [];
              const subAgents = ag.capabilities?.subAgents ?? [];
              const fallbacks = ag.model?.fallbacks ?? [];
              if (kSources.length === 0 && subAgents.length === 0 && fallbacks.length === 0) return null;
              return (
                <div
                  className="rounded-lg border px-2.5 py-2 space-y-1.5 text-[11px]"
                  style={{ borderColor: "var(--border-subtle)", background: "var(--bg-surface-muted)" }}
                  data-testid="agent-type-advanced-caps"
                >
                  {kSources.length > 0 && (
                    <div className="flex flex-wrap items-center gap-1">
                      <span style={{ color: "var(--text-muted)" }}>{t("aipResilience.knowledgeSourcesLabel")}:</span>
                      {kSources.map((ks) => (
                        <Badge key={ks.mediaSet} tone="blue" mono>
                          {ks.mediaSet}
                        </Badge>
                      ))}
                    </div>
                  )}
                  {subAgents.length > 0 && (
                    <div className="flex flex-wrap items-center gap-1">
                      <span style={{ color: "var(--text-muted)" }}>{t("aipResilience.subAgentsLabel")}:</span>
                      {subAgents.map((sa) => (
                        <Badge key={sa} tone="ai" mono>
                          {sa}
                        </Badge>
                      ))}
                    </div>
                  )}
                  {fallbacks.length > 0 && (
                    <div className="flex flex-wrap items-center gap-1">
                      <span style={{ color: "var(--text-muted)" }}>{t("aipResilience.fallbacksLabel")}:</span>
                      {fallbacks.map((fb, i) => (
                        <Badge key={`${fb.provider}-${fb.name}-${i}`} tone="amber" mono>
                          {fb.provider || "auto"}:{fb.name || "default"}
                        </Badge>
                      ))}
                    </div>
                  )}
                </div>
              );
            })()}
          </div>
        )}

        <div
          className="rounded-[8px] border px-3 py-2.5"
          style={{ background: "var(--accent-soft)", borderColor: "var(--accent-border)" }}
        >
          <div className="text-[11px] font-semibold mb-0.5" style={{ color: "var(--accent-text)" }}>
            {t("agent.anchoredContext")}
          </div>
          <div className="text-[12.5px] font-bold truncate" title={ontology.apiName}>
            {ontDisplayName} · v{ontology.version}
          </div>
          <div className="text-[11.5px] mt-0.5" style={{ color: "var(--text-secondary)" }}>
            {t("agent.policyLabel")}: {modeLabel(mode)}
          </div>
        </div>

        <div className="text-[11px] font-semibold px-1" style={{ color: "var(--text-faint)" }}>
          {t("agent.sessionsTitle", { count: rootSessions.length })}
        </div>

        <div className="flex-1 overflow-y-auto flex flex-col gap-1">
          {rootSessions.length === 0 ? (
            <div className="text-[12px] px-2 py-4 text-center" style={{ color: "var(--text-muted)" }}>
              {t("agent.emptySessions")}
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
                  <span className="text-[12.5px] font-semibold truncate w-full">{s.title || t("agent.untitledSession")}</span>
                  <span className="font-mono-num text-[10.5px] opacity-80 truncate w-full">
                    {s.agentType ? `${s.agentType} v${s.agentVersion || ontology.version} · ` : ""}
                    {resolveEnumLabel(s.status, undefined, ontology, locale).label} · {s.totalInputTokens + s.totalOutputTokens} tok
                  </span>
                </button>
              );
            })
          )}
        </div>
      </aside>

      {/* CENTER COLUMN: Streaming Conversation + Tool Timeline + Approval Card */}
      <section className="flex flex-col min-w-0 min-h-0 overflow-hidden" style={{ background: "var(--bg-canvas)" }}>
        <div
          className="px-5 py-2.5 flex items-center justify-between gap-3 flex-wrap shrink-0"
          style={{ background: "var(--bg-surface)", borderBottom: "1px solid var(--border-subtle)" }}
        >
          <div className="flex items-center gap-2 flex-wrap min-w-0">
            <strong className="text-[13.5px] truncate">{active?.title || t("agent.workspaceTitle")}</strong>
            <Badge tone="ai">{t("agent.delegatedIdentity", { actor: session.actor })}</Badge>
            {active?.agentType && (
              <Badge tone="blue" mono>
                {active.agentType} · {t("agentPlatform.agentTypePinnedBadge", { version: active.agentVersion || ontology.version })}
              </Badge>
            )}
            {active?.tainted && (
              <Badge
                tone="amber"
                data-testid="agent-session-tainted-badge"
                title={active.taintReason || t("multimodal.visualTaintHint")}
              >
                <ShieldAlert size={11} />
                {t("agentPlatform.taintedSessionBadge")}
              </Badge>
            )}
            {active?.activeScenarioId && onActivateScenario && (
              <Button size="xs" variant="warning" icon={<GitBranch size={11} />} onClick={() => onActivateScenario(active.activeScenarioId!)}>
                {t("agent.viewSandbox", { id: active.activeScenarioId.slice(0, 10) })}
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
                    toast(t("agent.toastCompacted"), { tone: "info" });
                    void loadDetail(active.sessionId);
                  }}
                >
                  {t("agent.btnCompact")}
                </Button>
                <Button
                  size="xs"
                  icon={<GitFork size={11} />}
                  onClick={async () => {
                    const forked = await forkAgentSession(session, active.sessionId);
                    setSessions((p) => [forked, ...p]);
                    void loadDetail(forked.sessionId);
                    toast(t("agent.toastForked"), { tone: "success" });
                  }}
                >
                  {t("agent.btnFork")}
                </Button>
              </>
            )}
            <Badge tone="green">{t("agent.sseReady")}</Badge>
          </div>
        </div>

        {/* Messages Stream */}
        <div className="flex-1 overflow-y-auto px-6 py-5 flex flex-col gap-4">
          {err && <Callout tone="danger" title={t("agent.serviceAlert")}>{err}</Callout>}
          {active?.tainted && String(active.taintReason ?? "").includes("multimodal_media_input") && (
            <div data-testid="agent-visual-taint-callout">
              <Callout tone="warning" title={t("multimodal.visualTaintGuardBadge")}>
                {t("multimodal.visualTaintHint")}
              </Callout>
            </div>
          )}

          {messages.length === 0 && !streaming && (
            <div className="my-auto">
              <EmptyState
                icon={<Sparkles size={20} style={{ color: "var(--ai)" }} />}
                title={t("agent.welcomeTitle", { name: ontDisplayName })}
                description={t("agent.promptSubtitle")}
                action={
                  <div className="flex flex-wrap gap-2 justify-center">
                    <Button
                      size="sm"
                      onClick={() => void handleSend(t("agent.quickPromptText1", { name: ontDisplayName }))}
                    >
                      {t("agent.quickPromptBtn1")}
                    </Button>
                    <Button
                      size="sm"
                      onClick={() => void handleSend(t("agent.quickPromptText2", { name: ontDisplayName }))}
                    >
                      {t("agent.quickPromptBtn2")}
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
                    <Badge tone="ai">{t("agent.badgeAgent")}</Badge>
                    {toolBlocks.length > 0 && (
                      <span className="text-[12px]" style={{ color: "var(--text-muted)" }}>
                        {t("agent.toolCallsExecuted", { count: toolBlocks.length })}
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
                      {t("agent.reasoningToggle")}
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
                    {toolBlocks.map((tb, idx) => {
                      let mediaHits: Array<{ citation?: string; filename?: string; sourceLocator?: string; score?: number; content?: string; objectType?: string; objectPk?: string }> = [];
                      if (tb.type === "tool_result" && tb.toolName === "search_media_chunks" && tb.toolOutput) {
                        try {
                          const parsed = JSON.parse(tb.toolOutput) as { hits?: typeof mediaHits };
                          if (Array.isArray(parsed.hits)) mediaHits = parsed.hits;
                        } catch {
                          // ignore non-JSON outputs
                        }
                      }
                      return (
                        <div key={idx} className="flex flex-col gap-1.5">
                          <div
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
                          {mediaHits.length > 0 && (
                            <div className="grid grid-cols-1 md:grid-cols-2 gap-2 pl-2">
                              {mediaHits.slice(0, 4).map((hit, hi) => (
                                <div
                                  key={hi}
                                  className="rounded-[8px] border px-2.5 py-2 text-[11.5px] flex flex-col gap-1"
                                  style={{ background: "var(--bg-surface)", borderColor: "var(--border-subtle)" }}
                                >
                                  <div className="flex items-center justify-between gap-1.5">
                                    <span className="font-semibold truncate" style={{ color: "var(--accent-text)" }}>
                                      {hit.citation || `[${hit.filename || "doc"} · ${hit.sourceLocator || ""}]`}
                                    </span>
                                    {typeof hit.score === "number" && (
                                      <Badge tone="green">{hit.score.toFixed(2)}</Badge>
                                    )}
                                  </div>
                                  {hit.content && (
                                    <div className="line-clamp-2" style={{ color: "var(--text-secondary)" }}>
                                      {hit.content}
                                    </div>
                                  )}
                                </div>
                              ))}
                            </div>
                          )}
                        </div>
                      );
                    })}
                  </div>
                )}

                {textBlocks.length > 0 && (
                  <MarkdownContent content={textBlocks.map((b) => b.text).join("\n\n")} />
                )}

                {(() => {
                  const cit =
                    msg.citationVerification ??
                    msg.content.find((b) => b.citationVerification)?.citationVerification;
                  if (!cit || (cit.totalCount === 0 && cit.policy === "AUDIT_ONLY")) return null;
                  const unvCount = cit.unverified?.length ?? 0;
                  const verCount = cit.verified?.length ?? 0;
                  return (
                    <div
                      className="rounded-lg border px-2.5 py-2 text-[11.5px] flex flex-col gap-1.5"
                      style={{ borderColor: "var(--border-subtle)", background: "var(--bg-surface-muted)" }}
                      data-testid="agent-citation-verification-badge"
                    >
                      <div className="flex items-center gap-2 flex-wrap">
                        <Badge tone={unvCount === 0 ? "green" : "amber"}>
                          {unvCount === 0
                            ? t("citationGuard.badgeVerifiedAll", { verified: verCount, total: cit.totalCount })
                            : t("citationGuard.badgeUnverifiedWarn", {
                                verified: verCount,
                                total: cit.totalCount,
                                unverified: unvCount,
                              })}
                        </Badge>
                        <Badge tone="neutral" mono>
                          {cit.policy}
                        </Badge>
                        {(cit.strippedCount ?? 0) > 0 && (
                          <Badge tone="amber">
                            {t("citationGuard.badgeStripped", { count: cit.strippedCount })}
                          </Badge>
                        )}
                      </div>
                      {unvCount > 0 && (
                        <div className="text-[11px]" style={{ color: "var(--text-muted)" }}>
                          <div>{t("citationGuard.unverifiedListTitle")}:</div>
                          <div className="mt-1 flex items-center gap-1 flex-wrap">
                            {cit.unverified.slice(0, 6).map((u, idx) => (
                              <Badge key={`${u.raw}-${idx}`} tone="red" mono>
                                {u.raw}
                              </Badge>
                            ))}
                          </div>
                        </div>
                      )}
                    </div>
                  );
                })()}

                {msg.role === "assistant" && active && active.actorId === session.actor && (
                  <AgentMessageFeedbackBar
                    session={session}
                    sessionId={active.sessionId}
                    messageId={msg.messageId}
                    existing={feedbackByMsg[msg.messageId]}
                    onSubmitted={(fb) => setFeedbackByMsg((prev) => ({ ...prev, [fb.messageId]: fb }))}
                  />
                )}
              </Card>
            );
          })}

          {(streaming || thinking) && (
            <Card className="max-w-[94%] p-4 flex flex-col gap-2">
              <div className="flex items-center gap-2">
                <Badge tone="ai">{t("agent.badgeGenerating")}</Badge>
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

          {/* Inline Structured Clarification Prompt Card */}
          {active?.status === "WAITING_CLARIFICATION" && active.pendingClarification && (
            <div className="max-w-[94%]">
              <AgentClarificationCard
                clarification={active.pendingClarification}
                busy={busy}
                onSubmit={async (clarificationId, answers) => {
                  await answerAgentClarification(session, active.sessionId, {
                    clarificationId,
                    answers,
                    sync: true,
                  });
                  await loadDetail(active.sessionId);
                }}
              />
            </div>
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
                  {t("agent.approvalGateTitle", { title: ap.title })}
                </strong>
                <Badge tone="green">{t("agent.approvalFgaVerified")}</Badge>
              </div>
              <div className="mb-2.5">
                <MarkdownContent content={ap.summary} className="text-[12px]" />
              </div>
              <div className="flex items-center gap-2 flex-wrap">
                <Button size="sm" variant="success" icon={<CheckCircle2 size={12} />} onClick={() => void handleDecide(ap.approvalId, true, ap.requesterId)}>
                  {t("agent.approvalApproveAndRun")}
                </Button>
                {ap.requesterId === session.actor ? (
                  <Button size="sm" variant="danger" icon={<XCircle size={12} />} onClick={() => void handleDecide(ap.approvalId, false, ap.requesterId, "")}>
                    {t("agent.approvalReject")}
                  </Button>
                ) : rejectingApprovalId === ap.approvalId ? (
                  <>
                    <Input
                      value={approvalRejectReason}
                      onChange={(e) => setApprovalRejectReason(e.target.value)}
                      placeholder={isEn ? "Rejection reason (1–500 chars)" : "请填写驳回原因（1–500 字）"}
                      className="h-8 w-[200px]"
                    />
                    <Button size="sm" variant="danger" onClick={() => void handleDecide(ap.approvalId, false, ap.requesterId, approvalRejectReason)}>
                      {t("agent.approvalReject")}
                    </Button>
                    <Button size="sm" onClick={() => { setRejectingApprovalId(""); setApprovalRejectReason(""); }}>
                      ×
                    </Button>
                  </>
                ) : (
                  <Button size="sm" variant="danger" icon={<XCircle size={12} />} onClick={() => { setRejectingApprovalId(ap.approvalId); setApprovalRejectReason(""); }}>
                    {t("agent.approvalReject")}
                  </Button>
                )}
              </div>
            </div>
          ))}

          {waiting.map((ap) => (
            <div
              key={ap.approvalId}
              className="max-w-[94%] rounded-[10px] border p-3.5 flex items-center justify-between gap-2"
              style={{ background: "var(--warning-soft)", borderColor: "var(--warning-border)" }}
            >
              <span className="text-[12.5px]" style={{ color: "var(--warning-text)" }}>
                {t("agent.approvalWaiting", { title: ap.title })}
              </span>
              <Button size="sm" variant="success" icon={<CheckCircle2 size={12} />} onClick={() => void handleExecute(ap.approvalId)}>
                {t("agent.approvalExecute")}
              </Button>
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
                <option value="plan">{t("agent.mode_plan")}</option>
                <option value="default">{t("agent.mode_default")}</option>
                <option value="auto_safe">{t("agent.mode_auto_safe")}</option>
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
              <Badge tone="amber" className="ml-auto">{t("agent.cowProtectedBadge")}</Badge>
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
                placeholder={t("agent.inputPlaceholder")}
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
                  {t("agent.btnStop")}
                </Button>
              ) : (
                <Button size="sm" variant="primary" icon={<Send size={12} />} loading={busy} onClick={() => void handleSend()}>
                  {t("agent.btnSend")}
                </Button>
              )}
            </div>
          </div>
        </div>
      </section>

      {/* RIGHT COLUMN: Skills / Approvals / Security Guardrails Inspector */}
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
              { value: "skills", label: t("agent.tabSkills", { count: caps?.skills.length ?? 0 }) },
              { value: "approvals", label: t("agent.tabApprovals", { count: approvals.length }) },
              { value: "hooks", label: t("agent.tabHooks") },
            ]}
          />
        </div>

        <div className="flex-1 overflow-y-auto p-3.5 flex flex-col gap-3">
          {rightTab === "skills" && (
            <>
              <div className="text-[11.5px] font-semibold" style={{ color: "var(--text-muted)" }}>
                {t("agent.skillsHeader")}
              </div>
              {(caps?.skills ?? []).length === 0 ? (
                <div className="text-[12px]" style={{ color: "var(--text-muted)" }}>
                  {t("agent.skillsEmpty")}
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
                      <div className="flex items-center gap-1">
                        {sk.source && (
                          <Badge tone={sk.source === "ontology" ? "blue" : "neutral"}>
                            {sk.source === "ontology"
                              ? t("aipSubgraphMatrix.skillSourceOntology")
                              : t("aipSubgraphMatrix.skillSourceDisk")}
                          </Badge>
                        )}
                        <Badge tone="green">{t("common.enabled")}</Badge>
                      </div>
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
                    {t("agent.subagentsHeader", { count: subagents.length })}
                  </div>
                  {subagents.map((sa) => (
                    <div key={sa.sessionId} className="rounded-lg border p-2.5 text-[12px]" style={{ borderColor: "var(--border-subtle)" }}>
                      <div className="font-semibold">{sa.subagentRole || sa.title}</div>
                      <div className="font-mono-num text-[11px]" style={{ color: "var(--text-muted)" }}>
                        {resolveEnumLabel(sa.status, undefined, ontology, locale).label}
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
                <EmptyState icon={<ShieldCheck size={18} />} title={t("agent.approvalsEmptyTitle")} description={t("agent.approvalsEmptyDesc")} />
              ) : (
                approvals.map((ap) => (
                  <Card key={ap.approvalId} className="p-3 flex flex-col gap-2">
                    <div className="font-semibold text-[12.5px]">{ap.title}</div>
                    <MarkdownContent content={ap.summary} className="text-[12px]" />
                    <div className="flex gap-1.5 flex-wrap">
                      <Button size="xs" variant="success" className="flex-1" onClick={() => void handleDecide(ap.approvalId, true, ap.requesterId)}>
                        {t("agent.approvalApproveShort")}
                      </Button>
                      {ap.requesterId === session.actor ? (
                        <Button size="xs" variant="danger" className="flex-1" onClick={() => void handleDecide(ap.approvalId, false, ap.requesterId, "")}>
                          {t("agent.approvalReject")}
                        </Button>
                      ) : rejectingApprovalId === ap.approvalId ? (
                        <div className="w-full flex gap-1 mt-1">
                          <Input
                            value={approvalRejectReason}
                            onChange={(e) => setApprovalRejectReason(e.target.value)}
                            placeholder={isEn ? "Rejection reason" : "驳回原因"}
                            className="h-7 flex-1 text-[11.5px]"
                          />
                          <Button size="xs" variant="danger" onClick={() => void handleDecide(ap.approvalId, false, ap.requesterId, approvalRejectReason)}>
                            {t("agent.approvalReject")}
                          </Button>
                        </div>
                      ) : (
                        <Button size="xs" variant="danger" className="flex-1" onClick={() => { setRejectingApprovalId(ap.approvalId); setApprovalRejectReason(""); }}>
                          {t("agent.approvalReject")}
                        </Button>
                      )}
                    </div>
                  </Card>
                ))
              )}
            </>
          )}

          {rightTab === "hooks" && (
            <div className="flex flex-col gap-2.5">
              <Card>
                <CardHeader title={<><Wrench size={13} /> {t("agent.hooksHeader")}</>} />
                <CardBody className="flex flex-col gap-2 text-[12px]">
                  {(caps?.hooks ?? [t("agent.hooksDefault1"), t("agent.hooksDefault2")]).map((h, i) => (
                    <div key={i} className="rounded-md border px-2.5 py-1.5 font-mono-num text-[11.5px]" style={{ borderColor: "var(--border-subtle)", background: "var(--bg-surface-muted)" }}>
                      {h}
                    </div>
                  ))}
                </CardBody>
              </Card>
              <Card>
                <CardHeader title={t("agent.budgetHeader")} />
                <CardBody className="text-[12px] flex flex-col gap-1.5 font-mono-num">
                  <div>{t("agent.budgetMaxTurns", { count: caps?.maxTurns ?? 12 })}</div>
                  <div>{t("agent.budgetMaxCost", { cost: caps?.maxCostCny ?? 5 })}</div>
                  <div>{t("agent.budgetToolCalls", { count: toolCalls.length })}</div>
                </CardBody>
              </Card>
            </div>
          )}
        </div>
      </aside>
    </div>
      )}
    </div>
  );
}
