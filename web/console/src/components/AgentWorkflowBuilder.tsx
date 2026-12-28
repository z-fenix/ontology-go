import {
  Background,
  Controls,
  Handle,
  MarkerType,
  MiniMap,
  Position,
  ReactFlow,
  type Connection,
  type Edge,
  type Node,
  type NodeProps,
} from "@xyflow/react";
import {
  Ban,
  CheckCircle2,
  GitBranch,
  Play,
  Plus,
  RefreshCw,
  RotateCcw,
  Save,
  ShieldCheck,
  Sparkles,
  Trash2,
  Workflow,
  XCircle,
} from "lucide-react";
import { useCallback, useEffect, useMemo, useState } from "react";
import { useTranslation } from "react-i18next";
import {
  cancelAgentWorkflowRun,
  deleteAgentWorkflow,
  listAgentWorkflowRuns,
  listAgentWorkflows,
  continueAgentWorkflowRun,
  resumeAgentWorkflowRun,
  retryAgentWorkflowStep,
  runAgentWorkflow,
  upsertAgentWorkflow,
  type SessionConfig,
} from "../api";
import {
  Badge,
  Button,
  Callout,
  Card,
  CardBody,
  CardHeader,
  EmptyState,
  FieldLabel,
  Input,
  Select,
  Spinner,
  Textarea,
  useToast,
  type BadgeTone,
} from "../design-system";
import { getCurrentLocale } from "../i18n";
import { resolveEnumLabel, resolveLabel, translateApiError } from "../i18n/ontology";
import type {
  AgentWorkflowDef,
  AgentWorkflowEdge,
  AgentWorkflowNode,
  AgentWorkflowNodeKind,
  AgentWorkflowNodeState,
  AgentWorkflowRun,
  CompiledOntology,
} from "../types";

export interface AgentWorkflowBuilderProps {
  ontology: CompiledOntology;
  session: SessionConfig;
}

const WF_NODE_META: Record<
  AgentWorkflowNodeKind,
  { border: string; bg: string; badge: BadgeTone; labelZh: string; labelEn: string }
> = {
  START: { border: "#2563eb", bg: "#eff6ff", badge: "blue", labelZh: "流程起点", labelEn: "Start" },
  AGENT_STEP: { border: "#7c3aed", bg: "#f5f3ff", badge: "ai", labelZh: "智能体推理", labelEn: "Agent Step" },
  LOGIC_FN: { border: "#4f46e5", bg: "#eef2ff", badge: "blue", labelZh: "AIP Logic 函数", labelEn: "Logic Fn" },
  CONDITION: { border: "#d97706", bg: "#fffbeb", badge: "amber", labelZh: "条件路由", labelEn: "Condition" },
  PARALLEL: { border: "#0891b2", bg: "#ecfeff", badge: "blue", labelZh: "并行扇出", labelEn: "Parallel" },
  HUMAN_APPROVAL: { border: "#ea580c", bg: "#fff7ed", badge: "amber", labelZh: "人工审批挂起", labelEn: "Human Approval" },
  ACTION_EXEC: { border: "#059669", bg: "#ecfdf5", badge: "green", labelZh: "受控 Action 执行", labelEn: "Action Exec" },
};

type WFRFData = {
  spec: AgentWorkflowNode;
  state?: AgentWorkflowNodeState;
  selected: boolean;
};

/** States in which a run, or a step of it, waits for somebody. */
const WAITING = new Set(["WAITING_APPROVAL", "WAITING_FOR_REQUESTER"]);

function WorkflowDAGNode({ data }: NodeProps<Node<WFRFData>>) {
  const { spec, state, selected } = data;
  const meta = WF_NODE_META[spec.kind] || WF_NODE_META.AGENT_STEP;
  const st = state?.status || "";
  const stTone: BadgeTone =
    st === "SUCCEEDED"
      ? "green"
      : st === "FAILED" || st === "REJECTED"
        ? "red"
        : WAITING.has(st)
          ? "amber"
          : st === "RUNNING"
            ? "blue"
            : "neutral";

  const borderColor =
    WAITING.has(st)
      ? "#ea580c"
      : st === "FAILED"
        ? "#dc2626"
        : st === "SUCCEEDED"
          ? "#059669"
          : meta.border;

  const subtitle = useMemo(() => {
    switch (spec.kind) {
      case "AGENT_STEP":
        return spec.config.promptTemplate ? spec.config.promptTemplate.slice(0, 34) : "LLM Reasoning";
      case "LOGIC_FN":
        return spec.config.logicFunction || "Select Logic Fn";
      case "CONDITION":
        return spec.config.expression || `${spec.config.field || "?"} ${spec.config.op || "eq"} ${spec.config.value || "?"}`;
      case "HUMAN_APPROVAL":
        return spec.config.approverRole ? `Role: ${spec.config.approverRole}` : "Checkpoint Pause";
      case "ACTION_EXEC":
        return spec.config.actionType ? `${spec.config.actionType}${spec.config.validateOnly ? " (validate)" : ""}` : "Select Action";
      case "PARALLEL":
        return "Concurrent Fan-out";
      default:
        return "Entry Point";
    }
  }, [spec]);

  return (
    <div
      className="rounded-xl px-3 py-2.5 shadow-sm transition-all min-w-[185px] max-w-[225px]"
      style={{
        background: "var(--bg-surface)",
        border: `${selected ? "2px" : "1.5px"} solid ${borderColor}`,
        boxShadow: selected ? `0 0 0 3px ${borderColor}26` : undefined,
      }}
    >
      {spec.kind !== "START" && <Handle type="target" position={Position.Left} style={{ background: borderColor }} />}
      <div className="flex items-center justify-between gap-1.5 mb-1">
        <Badge tone={meta.badge} mono>
          {spec.kind}
        </Badge>
        {st && (
          <Badge tone={stTone} mono>
            {st}
          </Badge>
        )}
      </div>
      <div className="text-[12.5px] font-semibold truncate" style={{ color: "var(--text-primary)" }}>
        {spec.label || spec.id}
      </div>
      <div className="text-[11px] font-mono truncate mt-0.5" style={{ color: "var(--text-muted)" }}>
        {subtitle}
      </div>
      <Handle type="source" position={Position.Right} style={{ background: borderColor }} />
    </div>
  );
}

const WF_NODE_TYPES = { wfNode: WorkflowDAGNode };

function buildApprovalWorkflowTemplate(ontology: CompiledOntology, isEn: boolean): AgentWorkflowDef {
  const firstAction = Object.values(ontology.actionTypes || {})[0];
  const isMro = ontology.apiName === "mro";
  const actionName = isMro && ontology.actionTypes?.["updateWorkOrderStatus"] ? "updateWorkOrderStatus" : firstAction?.apiName || "";
  const actionParams =
    actionName === "updateWorkOrderStatus"
      ? { workOrder: "{{workOrder}}", status: "DONE" }
      : {};

  const nodes: AgentWorkflowNode[] = [
    {
      id: "start",
      kind: "START",
      label: isEn ? "Trigger Input" : "事件触发入口",
      position: { x: 20, y: 120 },
      config: {},
    },
    {
      id: "parallel_check",
      kind: "PARALLEL",
      label: isEn ? "Parallel Triage" : "多路并行研判",
      position: { x: 240, y: 120 },
      config: {},
    },
    {
      id: "agent_diag",
      kind: "AGENT_STEP",
      label: isEn ? "Root-Cause Agent" : "根因诊断智能体",
      position: { x: 470, y: 30 },
      config: {
        promptTemplate: isEn
          ? "Diagnose root cause for {{workOrder}} (priority={{priority}})"
          : "针对工单 {{workOrder}}（优先级 {{priority}}）进行故障根因与风险评估",
      },
    },
    {
      id: "agent_compliance",
      kind: "AGENT_STEP",
      label: isEn ? "Compliance Check Agent" : "合规影响评估智能体",
      position: { x: 470, y: 200 },
      config: {
        promptTemplate: isEn
          ? "Verify maintenance compliance & spares readiness for {{workOrder}}"
          : "核查 {{workOrder}} 的航材备件与适航合规检查项",
      },
    },
    {
      id: "cond_high_risk",
      kind: "CONDITION",
      label: isEn ? "High Priority Gate" : "高风险优先级路由",
      position: { x: 720, y: 120 },
      config: { expression: "priority <= 2" },
    },
    {
      id: "approve_lead",
      kind: "HUMAN_APPROVAL",
      label: isEn ? "Human Approval Checkpoint" : "人工审批 Checkpoint",
      position: { x: 960, y: 50 },
      config: {
        approverRole: "ops_manager",
        approvalPrompt: isEn
          ? "Review parallel agent diagnostics and approve governed Action execution for {{workOrder}}."
          : "请核对并行智能体研判报告，批准后将通过标准 Action 执行 {{workOrder}} 状态变更。",
      },
    },
    {
      id: "exec_action",
      kind: "ACTION_EXEC",
      label: isEn ? `Action: ${actionName || "Validate"}` : `受控 Action：${actionName || "校验"}`,
      position: { x: 1210, y: 50 },
      config: {
        actionType: actionName,
        actionParams,
        validateOnly: true,
      },
    },
  ];

  const edges: AgentWorkflowEdge[] = [
    { id: "e1", source: "start", target: "parallel_check" },
    { id: "e2", source: "parallel_check", target: "agent_diag" },
    { id: "e3", source: "parallel_check", target: "agent_compliance" },
    { id: "e4", source: "agent_diag", target: "cond_high_risk" },
    { id: "e5", source: "agent_compliance", target: "cond_high_risk" },
    { id: "e6", source: "cond_high_risk", target: "approve_lead", branch: "true" },
    { id: "e7", source: "approve_lead", target: "exec_action", branch: "approved" },
  ];

  return {
    id: "",
    ontology: ontology.apiName,
    apiName: `${ontology.apiName}MultiAgentApprovalFlow`,
    displayName: isEn ? "Multi-Agent Triage & Checkpoint Approval" : "多智能体并行研判与人工审批编排流",
    description: isEn
      ? "Fans out parallel diagnostic agents, routes by priority condition, pauses at a durable HUMAN_APPROVAL checkpoint, then runs governed ACTION_EXEC."
      : "并行扇出诊断与合规两个智能体节点，经条件路由进入人工审批 Checkpoint 挂起等待，批准后断点恢复执行受控 Action。",
    nodes,
    edges,
    defaultInputs: { workOrder: "WO-20261201-0001", priority: 1 },
    status: "ACTIVE",
  };
}

export function AgentWorkflowBuilder({ ontology, session }: AgentWorkflowBuilderProps) {
  const { t } = useTranslation();
  const locale = getCurrentLocale();
  const isEn = locale === "en-US";
  const { toast } = useToast();

  const [defs, setDefs] = useState<AgentWorkflowDef[]>([]);
  const [runs, setRuns] = useState<AgentWorkflowRun[]>([]);
  const [activeDef, setActiveDef] = useState<AgentWorkflowDef>(() => buildApprovalWorkflowTemplate(ontology, isEn));
  const [activeRun, setActiveRun] = useState<AgentWorkflowRun | null>(null);
  const [selectedNodeId, setSelectedNodeId] = useState<string>("approve_lead");
  const [providerMode, setProviderMode] = useState<"live" | "replay">("live");
  const [inputsJson, setInputsJson] = useState<string>(() => JSON.stringify({ workOrder: "WO-20261201-0001", priority: 1 }, null, 2));
  const [approvalComment, setApprovalComment] = useState<string>("");
  const [loading, setLoading] = useState(false);
  const [busy, setBusy] = useState<string>("");

  const actionTypes = useMemo(() => Object.values(ontology.actionTypes || {}).sort((a, b) => a.apiName.localeCompare(b.apiName)), [ontology.actionTypes]);
  const agentTypes = useMemo(
    () => Object.values(ontology.agentTypes || {}).sort((a, b) => a.apiName.localeCompare(b.apiName)),
    [ontology.agentTypes],
  );
  const logicFns = useMemo(
    () => Object.values(ontology.functionTypes || {}).filter((f) => f.kind === "llm" || Boolean(f.llm)),
    [ontology.functionTypes],
  );

  const loadAll = useCallback(async () => {
    setLoading(true);
    try {
      const [wfList, runList] = await Promise.all([
        listAgentWorkflows(session),
        listAgentWorkflowRuns(session, { limit: 25 }),
      ]);
      setDefs(wfList);
      setRuns(runList);
    } catch (e) {
      toast(isEn ? "Failed to load workflows" : "加载工作流失败", { tone: "danger", detail: (e as Error).message });
    } finally {
      setLoading(false);
    }
  }, [session, isEn, toast]);

  const showRun = useCallback((run: AgentWorkflowRun) => {
    setRuns((prev) => (prev.some((r) => r.id === run.id) ? prev.map((r) => (r.id === run.id ? run : r)) : [run, ...prev]));
    setActiveRun((prev) => (prev?.id === run.id ? run : prev));
  }, []);

  const continueRun = useCallback(
    async (waiting: AgentWorkflowRun) => {
      setBusy("continue");
      try {
        const run = await continueAgentWorkflowRun(session, waiting.id);
        showRun(run);
        toast(
          isEn ? `Approved workflow ${run.workflowName} went on: ${run.status}` : `已获批的工作流 ${run.workflowName} 已继续执行：${run.status}`,
          { tone: run.status === "SUCCEEDED" ? "success" : WAITING.has(run.status) ? "warning" : "danger", detail: run.errorMessage },
        );
      } catch (e) {
        toast(isEn ? "Could not continue the workflow" : "工作流继续执行失败", { tone: "danger", detail: (e as Error).message });
      } finally {
        setBusy("");
      }
    },
    [session, isEn, toast, showRun],
  );

  // Approved runs of the user go on as soon as they are back. Those that an agent started for them had only the
  // rights of the agent, so the user decides about these.
  const continueOwnRuns = useCallback(async () => {
    let waiting: AgentWorkflowRun[];
    try {
      waiting = await listAgentWorkflowRuns(session, { status: "WAITING_FOR_REQUESTER", mine: true, limit: 100 });
    } catch {
      return; // loadAll reports that the service does not answer
    }
    waiting.forEach(showRun);
    for (const run of waiting) if (!run.startedVia) await continueRun(run);
  }, [session, showRun, continueRun]);

  useEffect(() => {
    setActiveDef(buildApprovalWorkflowTemplate(ontology, isEn));
    setActiveRun(null);
    void loadAll().then(continueOwnRuns);
  }, [ontology.apiName, isEn, loadAll, continueOwnRuns]);

  const selectedNode = useMemo(
    () => activeDef.nodes.find((n) => n.id === selectedNodeId) || null,
    [activeDef.nodes, selectedNodeId],
  );

  const rfNodes: Node<WFRFData>[] = useMemo(
    () =>
      activeDef.nodes.map((n) => ({
        id: n.id,
        type: "wfNode",
        position: n.position,
        data: {
          spec: n,
          state: activeRun?.nodeStates?.[n.id],
          selected: n.id === selectedNodeId,
        },
      })),
    [activeDef.nodes, activeRun, selectedNodeId],
  );

  const rfEdges: Edge[] = useMemo(
    () =>
      activeDef.edges.map((e) => ({
        id: e.id,
        source: e.source,
        target: e.target,
        label: e.branch || undefined,
        animated: activeRun?.status === "WAITING_APPROVAL" && e.source === activeRun.pendingApprovalNodeId,
        markerEnd: { type: MarkerType.ArrowClosed },
        style: { stroke: e.branch === "false" || e.branch === "rejected" ? "#dc2626" : "#64748b", strokeWidth: 1.75 },
      })),
    [activeDef.edges, activeRun],
  );

  const updateNode = (id: string, patch: Partial<AgentWorkflowNode>) => {
    setActiveDef((prev) => ({
      ...prev,
      nodes: prev.nodes.map((n) => (n.id === id ? { ...n, ...patch } : n)),
    }));
  };

  const updateNodeConfig = (id: string, patch: Partial<AgentWorkflowNode["config"]>) => {
    setActiveDef((prev) => ({
      ...prev,
      nodes: prev.nodes.map((n) => (n.id === id ? { ...n, config: { ...n.config, ...patch } } : n)),
    }));
  };

  const addNode = (kind: AgentWorkflowNodeKind) => {
    const idx = activeDef.nodes.length + 1;
    const id = `${kind.toLowerCase()}_${idx}`;
    const last = activeDef.nodes[activeDef.nodes.length - 1];
    const newNode: AgentWorkflowNode = {
      id,
      kind,
      label: isEn ? WF_NODE_META[kind].labelEn : WF_NODE_META[kind].labelZh,
      position: { x: (last?.position.x ?? 40) + 230, y: last?.position.y ?? 120 },
      config: {},
    };
    setActiveDef((prev) => ({
      ...prev,
      nodes: [...prev.nodes, newNode],
      edges: last ? [...prev.edges, { id: `e_${last.id}_${id}`, source: last.id, target: id }] : prev.edges,
    }));
    setSelectedNodeId(id);
  };

  const onConnect = (conn: Connection) => {
    if (!conn.source || !conn.target) return;
    setActiveDef((prev) => ({
      ...prev,
      edges: [
        ...prev.edges,
        { id: `e_${conn.source}_${conn.target}_${Date.now()}`, source: conn.source!, target: conn.target! },
      ],
    }));
  };

  const handleSave = async (): Promise<AgentWorkflowDef | null> => {
    setBusy("save");
    try {
      let parsedInputs: Record<string, unknown> = {};
      try {
        parsedInputs = JSON.parse(inputsJson || "{}");
      } catch {
        // keep empty default
      }
      const saved = await upsertAgentWorkflow(session, { ...activeDef, defaultInputs: parsedInputs });
      setActiveDef(saved);
      setDefs((prev) => [saved, ...prev.filter((d) => d.id !== saved.id)]);
      toast(isEn ? `Saved workflow ${saved.apiName}` : `已保存工作流 ${saved.apiName}`, { tone: "success" });
      return saved;
    } catch (e) {
      toast(isEn ? "Save failed" : "保存工作流失败", { tone: "danger", detail: (e as Error).message });
      return null;
    } finally {
      setBusy("");
    }
  };

  const handleRun = async () => {
    setBusy("run");
    try {
      let target = activeDef;
      if (!target.id) {
        const saved = await handleSave();
        if (!saved) return;
        target = saved;
      }
      let parsedInputs: Record<string, unknown> = {};
      try {
        parsedInputs = JSON.parse(inputsJson || "{}");
      } catch {
        toast(isEn ? "Invalid inputs JSON" : "运行输入 JSON 格式错误", { tone: "danger" });
        return;
      }
      const run = await runAgentWorkflow(session, target.id, { inputs: parsedInputs, providerMode });
      setActiveRun(run);
      setRuns((prev) => [run, ...prev.filter((r) => r.id !== run.id)]);
      toast(
        run.status === "WAITING_APPROVAL"
          ? isEn
            ? `Paused at HUMAN_APPROVAL checkpoint (${run.pendingApprovalNodeId})`
            : `已在人工审批节点挂起等待（${run.pendingApprovalNodeId}），可审批后恢复执行`
          : run.status === "SUCCEEDED"
            ? isEn
              ? "Workflow completed successfully"
              : "工作流已全部执行成功"
            : isEn
              ? `Workflow ended with ${run.status}`
              : `工作流执行状态：${run.status}`,
        { tone: run.status === "SUCCEEDED" ? "success" : WAITING.has(run.status) ? "warning" : "danger" },
      );
    } catch (e) {
      toast(isEn ? "Workflow run failed" : "工作流执行失败", { tone: "danger", detail: (e as Error).message });
    } finally {
      setBusy("");
    }
  };

  const handleResume = async (decision: "APPROVE" | "REJECT") => {
    if (!activeRun) return;
    const trimmed = approvalComment.trim();
    const isSelf = activeRun.triggeredBy === session.actor;
    if (decision === "REJECT" && !isSelf) {
      const count = Array.from(trimmed).length;
      if (count === 0) {
        toast(isEn ? "Please enter a rejection reason." : "请填写驳回原因。", { tone: "danger" });
        return;
      }
      if (count > 500) {
        toast(isEn ? "Rejection reason cannot exceed 500 characters." : "驳回原因不能超过 500 字。", { tone: "danger" });
        return;
      }
    }
    setBusy("resume");
    try {
      const updated = await resumeAgentWorkflowRun(session, activeRun.id, {
        decision,
        comment: trimmed || (decision === "APPROVE" ? "Approved in AIP Studio" : ""),
      });
      setActiveRun(updated);
      setRuns((prev) => prev.map((r) => (r.id === updated.id ? updated : r)));
      setApprovalComment("");
      toast(
        updated.status === "SUCCEEDED"
          ? isEn
            ? "Checkpoint approved & workflow resumed to SUCCEEDED"
            : "已批准审批断点并恢复执行完成（SUCCEEDED）"
          : updated.status === "WAITING_FOR_REQUESTER"
            ? isEn
              ? `Approved; the workflow goes on when ${updated.triggeredBy} is back`
              : `已批准，等 ${updated.triggeredBy} 回来后继续执行`
          : isEn
            ? `Workflow status: ${updated.status}`
            : `工作流状态已更新为 ${updated.status}`,
        { tone: updated.status === "SUCCEEDED" ? "success" : "warning" },
      );
    } catch (e) {
      toast(isEn ? "Resume failed" : "断点恢复失败", { tone: "danger", detail: (e as Error).message });
    } finally {
      setBusy("");
    }
  };

  const handleRetryStep = async (nodeId: string, runIdOverride?: string) => {
    const targetRunId = runIdOverride || activeRun?.id;
    if (!targetRunId) return;
    setBusy("retry");
    try {
      const updated = await retryAgentWorkflowStep(session, targetRunId, { nodeId });
      setActiveRun(updated);
      setRuns((prev) => prev.map((r) => (r.id === updated.id ? updated : r)));
      toast(isEn ? `Retried step ${nodeId} -> ${updated.status}` : `单步重试 ${nodeId} 完成 -> ${updated.status}`, {
        tone: updated.status === "SUCCEEDED" ? "success" : "warning",
      });
    } catch (e) {
      toast(isEn ? "Step retry failed" : "单步重试失败", { tone: "danger", detail: translateApiError(e, t) });
    } finally {
      setBusy("");
    }
  };

  const handleCancelRun = async (runId: string) => {
    setBusy("cancel");
    try {
      const updated = await cancelAgentWorkflowRun(session, runId);
      setActiveRun((prev) => (prev?.id === updated.id ? updated : prev));
      setRuns((prev) => prev.map((r) => (r.id === updated.id ? updated : r)));
      toast(t("agentPlatform.wfCancelSuccess"), { tone: "info" });
    } catch (e) {
      toast(t("agentPlatform.wfCancelFailed"), { tone: "danger", detail: translateApiError(e, t) });
    } finally {
      setBusy("");
    }
  };

  const selectedState = selectedNode && activeRun ? activeRun.nodeStates?.[selectedNode.id] : undefined;

  return (
    <div className="p-4 flex flex-col gap-3.5 overflow-y-auto flex-1 min-h-0" data-testid="agent-workflow-builder">
      {/* Top Toolbar */}
      <div className="flex items-center justify-between gap-2 flex-wrap">
        <div className="flex items-center gap-2 flex-wrap">
          <Workflow size={16} style={{ color: "var(--accent)" }} />
          <span className="text-[14px] font-bold">
            {isEn ? "Visual Agent Workflow DAG Orchestrator" : "可视化多智能体工作流编排器"}
          </span>
          <Badge tone="ai">{t("agentPlatform.wfTemporalBadge")}</Badge>
        </div>
        <div className="flex items-center gap-2 flex-wrap">
          <Button
            size="sm"
            icon={<Sparkles size={13} />}
            onClick={() => {
              setActiveDef(buildApprovalWorkflowTemplate(ontology, isEn));
              setActiveRun(null);
              setSelectedNodeId("approve_lead");
            }}
          >
            {isEn ? "Approval Template" : "加载审批编排模板"}
          </Button>
          <Button size="sm" icon={<Save size={13} />} loading={busy === "save"} onClick={() => void handleSave()} data-testid="wf-save-btn">
            {isEn ? "Save DAG" : "保存工作流"}
          </Button>
          <Button
            size="sm"
            variant="primary"
            icon={<Play size={13} />}
            loading={busy === "run"}
            onClick={() => void handleRun()}
            data-testid="wf-run-btn"
          >
            {isEn ? "Run Workflow" : "运行工作流"}
          </Button>
        </div>
      </div>

      {/* Checkpoint Approval Pause Banner */}
      {activeRun?.status === "WAITING_APPROVAL" && (
        <Callout
          tone="warning"
          title={
            isEn
              ? `Checkpoint Paused · Waiting Human Approval (${activeRun.pendingApprovalNodeId})`
              : `人工审批 Checkpoint 已挂起等待恢复（节点：${activeRun.pendingApprovalNodeId}）`
          }
        >
          <div className="flex flex-col gap-2 mt-1" data-testid="wf-checkpoint-banner">
            <div className="text-[12.5px]">
              {String(activeRun.checkpointPayload?.prompt || (isEn ? "Approve to continue downstream Action execution." : "请核对上游智能体研判输出后决定批准继续或驳回中止。"))}
            </div>
            <div className="flex items-center gap-2 flex-wrap">
              <Input
                className="flex-1 min-w-[220px]"
                value={approvalComment}
                onChange={(e) => setApprovalComment(e.target.value)}
                placeholder={isEn ? "Approval decision comment..." : "输入审批确认意见（记入断点恢复审计）..."}
              />
              <Button
                size="sm"
                variant="primary"
                icon={<CheckCircle2 size={13} />}
                loading={busy === "resume"}
                onClick={() => void handleResume("APPROVE")}
                data-testid="wf-resume-approve-btn"
              >
                {isEn ? "Approve & Resume" : "批准并恢复执行"}
              </Button>
              <Button
                size="sm"
                variant="danger"
                icon={<XCircle size={13} />}
                disabled={busy === "resume"}
                onClick={() => void handleResume("REJECT")}
                data-testid="wf-resume-reject-btn"
              >
                {isEn ? "Reject & Cancel" : "驳回中止"}
              </Button>
            </div>
          </div>
        </Callout>
      )}

      {activeRun?.status === "WAITING_FOR_REQUESTER" && (
        <Callout
          tone="warning"
          title={isEn ? `Waiting for ${activeRun.triggeredBy}, who started the run` : `等待发起人 ${activeRun.triggeredBy} 回来后继续`}
        >
          <div className="flex items-center gap-2 flex-wrap mt-1 text-[12.5px]" data-testid="wf-requester-banner">
            <span className="flex-1 min-w-[220px]">
              {activeRun.startedVia
                ? isEn
                  ? `The next step needs new credentials. ${activeRun.startedVia} started the run for ${activeRun.triggeredBy}; from here on it has all the rights of ${activeRun.triggeredBy}.`
                  : `下一步需要新的登录凭据。本次运行由 ${activeRun.startedVia} 代 ${activeRun.triggeredBy} 发起，继续后将以 ${activeRun.triggeredBy} 的全部权限执行。`
                : isEn
                  ? "The next step needs new credentials. It goes on by itself when they open this page."
                  : "下一步需要新的登录凭据。发起人打开本页面时会自动继续。"}
            </span>
            {activeRun.triggeredBy === session.actor && (
              <Button
                size="sm"
                variant="primary"
                icon={<Play size={13} />}
                loading={busy === "continue"}
                onClick={() => void continueRun(activeRun)}
                data-testid="wf-continue-btn"
              >
                {isEn ? "Continue as me" : "以我的身份继续"}
              </Button>
            )}
          </div>
        </Callout>
      )}

      {/* Main 3-Column Builder Grid */}
      <div className="grid grid-cols-12 gap-3.5 items-stretch">
        {/* Left: Saved Workflows & Toolbox */}
        <div className="col-span-12 lg:col-span-3 flex flex-col gap-3">
          <Card>
            <CardHeader
              title={isEn ? `Workflows (${defs.length})` : `已保存工作流 (${defs.length})`}
              action={
                <Button size="xs" icon={<RefreshCw size={11} />} onClick={() => void loadAll().then(continueOwnRuns)}>
                  {isEn ? "Refresh" : "刷新"}
                </Button>
              }
            />
            <CardBody className="flex flex-col gap-1.5 max-h-[160px] overflow-y-auto">
              {loading ? (
                <Spinner />
              ) : defs.length === 0 ? (
                <div className="text-[12px]" style={{ color: "var(--text-muted)" }}>
                  {isEn ? "Click Save DAG to persist this workflow." : "点击右上角「保存工作流」持久化 DAG 定义。"}
                </div>
              ) : (
                defs.map((d) => (
                  <div
                    key={d.id}
                    onClick={() => {
                      setActiveDef(d);
                      setInputsJson(JSON.stringify(d.defaultInputs || {}, null, 2));
                      setSelectedNodeId(d.nodes[0]?.id || "");
                    }}
                    className="rounded-lg border px-2.5 py-1.5 cursor-pointer flex items-center justify-between gap-1.5"
                    style={{
                      borderColor: activeDef.id === d.id ? "var(--accent)" : "var(--border-subtle)",
                      background: activeDef.id === d.id ? "var(--accent-soft)" : "var(--bg-surface-muted)",
                    }}
                  >
                    <div className="min-w-0">
                      <div className="text-[12px] font-semibold truncate">{d.displayName || d.apiName}</div>
                      <div className="text-[10.5px] font-mono truncate" style={{ color: "var(--text-muted)" }}>
                        {d.nodes.length} {isEn ? "nodes" : "节点"}
                      </div>
                    </div>
                    <Button
                      size="xs"
                      variant="ghost"
                      icon={<Trash2 size={11} />}
                      onClick={async (e) => {
                        e.stopPropagation();
                        await deleteAgentWorkflow(session, d.id);
                        setDefs((prev) => prev.filter((x) => x.id !== d.id));
                      }}
                    />
                  </div>
                ))
              )}
            </CardBody>
          </Card>

          <Card>
            <CardHeader title={isEn ? "Config & Node Palette" : "配置与节点工具箱"} />
            <CardBody className="flex flex-col gap-2">
              <div>
                <FieldLabel>{isEn ? "API Name" : "工作流标识"}</FieldLabel>
                <Input className="w-full font-mono" value={activeDef.apiName} onChange={(e) => setActiveDef((p) => ({ ...p, apiName: e.target.value }))} />
              </div>
              <div>
                <FieldLabel>{isEn ? "Provider Mode" : "模型执行模式"}</FieldLabel>
                <Select className="w-full" value={providerMode} onChange={(e) => setProviderMode(e.target.value as "live" | "replay")}>
                  <option value="replay">{isEn ? "replay (Deterministic Replay)" : "回放演练（确定性模拟）"}</option>
                  <option value="live">{isEn ? "live (Live LLM / Strict Guard)" : "真实模型（未配置显式阻断）"}</option>
                </Select>
              </div>
              <div>
                <FieldLabel>{isEn ? "Run Inputs (JSON)" : "运行输入参数 (JSON)"}</FieldLabel>
                <Textarea className="w-full font-mono text-[11px]" rows={3} value={inputsJson} onChange={(e) => setInputsJson(e.target.value)} />
              </div>
              <div className="pt-1 border-t" style={{ borderColor: "var(--border-subtle)" }}>
                <FieldLabel>{isEn ? "Add Workflow Node" : "追加工作流节点"}</FieldLabel>
                <div className="grid grid-cols-2 gap-1.5 mt-1">
                  {(["START", "AGENT_STEP", "LOGIC_FN", "CONDITION", "PARALLEL", "HUMAN_APPROVAL", "ACTION_EXEC"] as AgentWorkflowNodeKind[]).map((k) => (
                    <Button key={k} size="xs" icon={<Plus size={11} />} onClick={() => addNode(k)}>
                      {isEn ? WF_NODE_META[k].labelEn : WF_NODE_META[k].labelZh}
                    </Button>
                  ))}
                </div>
              </div>
            </CardBody>
          </Card>
        </div>

        {/* Center: ReactFlow Canvas */}
        <div className="col-span-12 lg:col-span-5">
          <Card className="h-full flex flex-col">
            <CardHeader
              title={
                <div className="flex items-center gap-2 text-[13px] flex-wrap">
                  <GitBranch size={14} style={{ color: "var(--accent)" }} />
                  {isEn ? "Workflow DAG Canvas" : "智能体工作流编排画布"}
                  {activeRun && (
                    <>
                      <Badge
                        tone={
                          activeRun.status === "SUCCEEDED"
                            ? "green"
                            : WAITING.has(activeRun.status)
                              ? "amber"
                              : activeRun.status === "FAILED"
                                ? "red"
                                : "blue"
                        }
                        data-testid="wf-active-run-status"
                      >
                        {resolveEnumLabel(activeRun.status, undefined, ontology, locale).label}
                      </Badge>
                      {activeRun.executionEngine && (
                        <Badge tone={activeRun.executionEngine === "TEMPORAL" ? "ai" : "neutral"} mono>
                          {resolveEnumLabel(activeRun.executionEngine, undefined, ontology, locale).label}
                        </Badge>
                      )}
                    </>
                  )}
                </div>
              }
              action={
                activeRun && (activeRun.status === "RUNNING" || WAITING.has(activeRun.status)) ? (
                  <Button
                    size="xs"
                    variant="danger"
                    icon={<Ban size={11} />}
                    loading={busy === "cancel"}
                    onClick={() => void handleCancelRun(activeRun.id)}
                    data-testid="wf-cancel-run-btn"
                  >
                    {t("agentPlatform.wfCancelRun")}
                  </Button>
                ) : undefined
              }
            />
            <div className="h-[430px] w-full" data-testid="wf-dag-canvas">
              <ReactFlow
                key={`${activeDef.apiName}-${activeDef.nodes.length}`}
                nodes={rfNodes}
                edges={rfEdges}
                nodeTypes={WF_NODE_TYPES}
                onNodeClick={(_, n) => setSelectedNodeId(n.id)}
                onNodeDragStop={(_, n) => updateNode(n.id, { position: n.position })}
                onConnect={onConnect}
                minZoom={0.35}
                fitView
                fitViewOptions={{ padding: 0.2 }}
              >
                <Background gap={16} size={1} />
                <Controls />
                <MiniMap zoomable pannable />
              </ReactFlow>
            </div>
          </Card>
        </div>

        {/* Right: Node Inspector & Runtime Output */}
        <div className="col-span-12 lg:col-span-4">
          <Card className="h-full">
            <CardHeader
              title={selectedNode ? `${selectedNode.kind}: ${selectedNode.label}` : isEn ? "Node Inspector" : "节点参数与运行输出"}
              action={
                selectedState?.status === "FAILED" ? (
                  <Button size="xs" variant="primary" icon={<RotateCcw size={11} />} onClick={() => void handleRetryStep(selectedNode!.id)}>
                    {isEn ? "Retry Step" : "单步重试"}
                  </Button>
                ) : undefined
              }
            />
            <CardBody className="flex flex-col gap-2.5 max-h-[420px] overflow-y-auto">
              {!selectedNode ? (
                <EmptyState icon={<Workflow size={20} />} title={isEn ? "Select a node" : "点击画布节点配置参数"} />
              ) : (
                <>
                  <div className="grid grid-cols-2 gap-2">
                    <div>
                      <FieldLabel>{isEn ? "Node ID" : "节点编号"}</FieldLabel>
                      <Input className="w-full font-mono" value={selectedNode.id} disabled />
                    </div>
                    <div>
                      <FieldLabel>{isEn ? "Label" : "节点名称"}</FieldLabel>
                      <Input className="w-full" value={selectedNode.label} onChange={(e) => updateNode(selectedNode.id, { label: e.target.value })} />
                    </div>
                  </div>

                  {selectedNode.kind === "AGENT_STEP" && (
                    <div className="flex flex-col gap-2">
                      {agentTypes.length > 0 && (
                        <div>
                          <FieldLabel>{t("agentPlatform.wfBoundAgentType")}</FieldLabel>
                          <Select
                            className="w-full"
                            value={selectedNode.config.agentType || ""}
                            onChange={(e) => updateNodeConfig(selectedNode.id, { agentType: e.target.value || undefined })}
                          >
                            <option value="">{t("agentPlatform.wfBoundAgentNone")}</option>
                            {agentTypes.map((ag) => (
                              <option key={ag.apiName} value={ag.apiName}>
                                {resolveLabel(ag, locale, ag.apiName)} ({ag.apiName})
                              </option>
                            ))}
                          </Select>
                        </div>
                      )}
                      <div>
                        <FieldLabel>{isEn ? "Prompt Template ({{var}})" : "提示词模板（支持 {{变量}} 插值）"}</FieldLabel>
                        <Textarea
                          className="w-full font-mono text-[11.5px]"
                          rows={4}
                          value={selectedNode.config.promptTemplate || ""}
                          onChange={(e) => updateNodeConfig(selectedNode.id, { promptTemplate: e.target.value })}
                        />
                      </div>
                      <div className="grid grid-cols-2 gap-2 pt-1 border-t" style={{ borderColor: "var(--border-subtle)" }}>
                        <div>
                          <FieldLabel>{t("agentPlatform.wfRetryMaxAttempts")}</FieldLabel>
                          <Input
                            type="number"
                            min={1}
                            max={10}
                            className="w-full font-mono-num"
                            value={selectedNode.config.retryPolicy?.maxAttempts ?? 1}
                            onChange={(e) =>
                              updateNodeConfig(selectedNode.id, {
                                retryPolicy: { ...selectedNode.config.retryPolicy, maxAttempts: Number(e.target.value) || 1 },
                              })
                            }
                          />
                        </div>
                        <div>
                          <FieldLabel>{t("agentPlatform.wfRetryTimeoutSec")}</FieldLabel>
                          <Input
                            type="number"
                            min={5}
                            max={600}
                            className="w-full font-mono-num"
                            value={selectedNode.config.retryPolicy?.timeoutSec ?? 60}
                            onChange={(e) =>
                              updateNodeConfig(selectedNode.id, {
                                retryPolicy: { ...selectedNode.config.retryPolicy, timeoutSec: Number(e.target.value) || 60 },
                              })
                            }
                          />
                        </div>
                      </div>
                    </div>
                  )}

                  {selectedNode.kind === "LOGIC_FN" && (
                    <div>
                      <FieldLabel>{isEn ? "AIP Logic Function" : "绑定 AIP Logic 函数"}</FieldLabel>
                      <Select
                        className="w-full"
                        value={selectedNode.config.logicFunction || ""}
                        onChange={(e) => updateNodeConfig(selectedNode.id, { logicFunction: e.target.value })}
                      >
                        <option value="">--</option>
                        {logicFns.map((f) => (
                          <option key={f.apiName} value={f.apiName}>{f.apiName}</option>
                        ))}
                      </Select>
                    </div>
                  )}

                  {selectedNode.kind === "CONDITION" && (
                    <div>
                      <FieldLabel>{isEn ? "Condition Expression" : "路由条件表达式"}</FieldLabel>
                      <Input
                        className="w-full font-mono"
                        value={selectedNode.config.expression || ""}
                        onChange={(e) => updateNodeConfig(selectedNode.id, { expression: e.target.value })}
                        placeholder="priority <= 2"
                      />
                    </div>
                  )}

                  {selectedNode.kind === "HUMAN_APPROVAL" && (
                    <div className="flex flex-col gap-2">
                      <div>
                        <FieldLabel>{isEn ? "Approver Role" : "审批角色"}</FieldLabel>
                        <Input
                          className="w-full font-mono"
                          value={selectedNode.config.approverRole || ""}
                          onChange={(e) => updateNodeConfig(selectedNode.id, { approverRole: e.target.value })}
                        />
                      </div>
                      <div>
                        <FieldLabel>{t("agentPlatform.wfApprovalTimeoutHours")}</FieldLabel>
                        <Input
                          type="number"
                          min={1}
                          max={720}
                          className="w-full font-mono-num"
                          value={selectedNode.config.approvalTimeoutHours ?? 24}
                          onChange={(e) => updateNodeConfig(selectedNode.id, { approvalTimeoutHours: Number(e.target.value) || 24 })}
                        />
                      </div>
                      <div>
                        <FieldLabel>{isEn ? "Approval Checkpoint Prompt" : "审批检查点提示语"}</FieldLabel>
                        <Textarea
                          className="w-full text-[12px]"
                          rows={3}
                          value={selectedNode.config.approvalPrompt || ""}
                          onChange={(e) => updateNodeConfig(selectedNode.id, { approvalPrompt: e.target.value })}
                        />
                      </div>
                    </div>
                  )}

                  {selectedNode.kind === "ACTION_EXEC" && (
                    <div className="flex flex-col gap-2">
                      <div>
                        <FieldLabel>{isEn ? "Target ActionType" : "目标受控 ActionType"}</FieldLabel>
                        <Select
                          className="w-full"
                          value={selectedNode.config.actionType || ""}
                          onChange={(e) => updateNodeConfig(selectedNode.id, { actionType: e.target.value })}
                        >
                          <option value="">--</option>
                          {actionTypes.map((a) => (
                            <option key={a.apiName} value={a.apiName}>{a.apiName}</option>
                          ))}
                        </Select>
                      </div>
                      <label className="inline-flex items-center gap-2 text-[12px]">
                        <input
                          type="checkbox"
                          checked={Boolean(selectedNode.config.validateOnly)}
                          onChange={(e) => updateNodeConfig(selectedNode.id, { validateOnly: e.target.checked })}
                        />
                        {isEn ? "Validate Only (Dry Run)" : "仅前置校验（Validate 模式，不改写业务表）"}
                      </label>
                    </div>
                  )}

                  {selectedState && (
                    <div className="pt-2 border-t flex flex-col gap-1.5" style={{ borderColor: "var(--border-subtle)" }}>
                      <div className="flex items-center justify-between text-[11.5px]">
                        <span className="font-semibold">{isEn ? "Latest Node Telemetry" : "节点执行输出"}</span>
                        <Badge tone={selectedState.status === "SUCCEEDED" ? "green" : selectedState.status === "FAILED" ? "red" : "amber"}>
                          {selectedState.status} · {selectedState.durationMs}ms · #{selectedState.attempts}
                        </Badge>
                      </div>
                      {selectedState.error && <Callout tone="danger">{selectedState.error}</Callout>}
                      {selectedState.output !== undefined && (
                        <pre
                          className="m-0 rounded-lg border p-2 text-[11px] font-mono overflow-auto max-h-40"
                          style={{ background: "var(--bg-surface-muted)", borderColor: "var(--border-subtle)" }}
                        >
                          {JSON.stringify(selectedState.output, null, 2)}
                        </pre>
                      )}
                    </div>
                  )}
                </>
              )}
            </CardBody>
          </Card>
        </div>
      </div>

      {/* Bottom: Workflow Run History */}
      <Card>
        <CardHeader
          title={
            <div className="flex items-center gap-2 text-[13px]">
              <ShieldCheck size={14} style={{ color: "var(--accent)" }} />
              {isEn ? `Workflow Runs & Checkpoints (${runs.length})` : `工作流运行记录与审批断点 (${runs.length})`}
            </div>
          }
        />
        <CardBody className="p-0 overflow-x-auto">
          <table className="w-full text-[11.5px] border-collapse table-auto">
            <thead>
              <tr style={{ background: "var(--bg-surface-muted)", color: "var(--text-muted)" }}>
                <th className="text-left px-2.5 py-2">{isEn ? "Run ID" : "运行编号"}</th>
                <th className="text-left px-2.5 py-2">{isEn ? "Workflow" : "工作流"}</th>
                <th className="text-left px-2.5 py-2">{isEn ? "Status" : "状态"}</th>
                <th className="text-left px-2.5 py-2">{isEn ? "Checkpoint / Mode" : "断点 / 模式"}</th>
                <th className="text-left px-2.5 py-2">{isEn ? "Operator" : "发起 / 审批人"}</th>
                <th className="text-right px-2.5 py-2">{isEn ? "Actions" : "操作"}</th>
              </tr>
            </thead>
            <tbody>
              {runs.map((r) => (
                <tr
                  key={r.id}
                  onClick={() => setActiveRun(r)}
                  className="border-t cursor-pointer"
                  style={{
                    borderColor: "var(--border-subtle)",
                    background: activeRun?.id === r.id ? "var(--accent-soft)" : "transparent",
                  }}
                >
                  <td className="px-2.5 py-2 font-mono max-w-[130px] truncate" title={r.id}>{r.id}</td>
                  <td className="px-2.5 py-2 font-medium max-w-[155px] truncate" title={r.workflowName}>{r.workflowName}</td>
                  <td className="px-2.5 py-2">
                    <div className="flex items-center gap-1 flex-wrap">
                      <Badge tone={r.status === "SUCCEEDED" ? "green" : WAITING.has(r.status) ? "amber" : r.status === "FAILED" ? "red" : "neutral"}>
                        {isEn ? r.status : resolveEnumLabel(r.status, undefined, ontology, locale).label}
                      </Badge>
                      {r.executionEngine && (
                        <Badge tone={r.executionEngine === "TEMPORAL" ? "ai" : "neutral"} mono>
                          {resolveEnumLabel(r.executionEngine, undefined, ontology, locale).label}
                        </Badge>
                      )}
                    </div>
                  </td>
                  <td className="px-2.5 py-2 font-mono text-[10.5px] max-w-[135px] truncate" title={r.temporalWorkflowId || r.providerMode}>
                    {r.pendingApprovalNodeId ? `WAIT:${r.pendingApprovalNodeId}` : r.providerMode}
                  </td>
                  <td className="px-2.5 py-2 text-[11px] whitespace-nowrap">
                    {r.triggeredBy || "—"}
                    {r.resumedBy ? ` → ${r.resumedBy}` : ""}
                  </td>
                  <td className="px-2.5 py-2 text-right whitespace-nowrap">
                    <div className="inline-flex items-center gap-1.5">
                      {(r.status === "RUNNING" || WAITING.has(r.status)) && (
                        <Button
                          size="xs"
                          variant="danger"
                          icon={<Ban size={11} />}
                          onClick={(e) => {
                            e.stopPropagation();
                            void handleCancelRun(r.id);
                          }}
                        >
                          {t("agentPlatform.wfCancelRun")}
                        </Button>
                      )}
                      {r.status === "FAILED" && (
                        <Button
                          size="xs"
                          icon={<RotateCcw size={11} />}
                          onClick={(e) => {
                            e.stopPropagation();
                            setActiveRun(r);
                            void handleRetryStep("", r.id);
                          }}
                        >
                          {isEn ? "Retry" : "重试失败步"}
                        </Button>
                      )}
                    </div>
                  </td>
                </tr>
              ))}
              {runs.length === 0 && (
                <tr>
                  <td colSpan={6} className="px-3 py-6 text-center" style={{ color: "var(--text-muted)" }}>
                    {isEn ? "No workflow runs yet." : "暂无工作流运行记录，点击右上角「运行工作流」启动编排。"}
                  </td>
                </tr>
              )}
            </tbody>
          </table>
        </CardBody>
      </Card>
    </div>
  );
}
