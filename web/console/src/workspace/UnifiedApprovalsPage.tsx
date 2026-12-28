import { Clock, Play, RefreshCw, ShieldAlert, UserCheck } from "lucide-react";
import { useCallback, useEffect, useMemo, useState } from "react";
import { useTranslation } from "react-i18next";
import {
  approveActionRequest,
  cancelAgentWorkflowRun,
  cancelSecurityChangeRequest,
  continueAgentWorkflowRun,
  decideAgentApproval,
  decideExportJob,
  decideJITElevation,
  decideSecurityChangeRequest,
  executeAgentApproval,
  executeApprovedRequest,
  getActionApproval,
  listAgentApprovals,
  listAgentWorkflowRuns,
  listAllActionApprovals,
  listAllExportJobs,
  listJITElevations,
  listSecurityChangeRequests,
  rejectActionRequest,
  resumeAgentWorkflowRun,
  revokeJITElevation,
  type AgentApproval,
  type SessionConfig,
} from "../api";
import { translateApiError } from "../i18n/ontology";
import type {
  AgentWorkflowRun,
  ApprovalRequest,
  GovernedExportJob,
  JITElevation,
  OntologySummary,
  SecurityChangeRequest,
} from "../types";
import {
  ApprovalActionBar,
  EmptyStateView,
  ModernButton,
  NoticeBanner,
  ObjectIdentity,
  SelectField,
  StatusIndicator,
  TabsBar,
  useModernToast,
} from "../primitives";
import { ApprovalDelegationDrawer } from "./ApprovalDelegationDrawer";

export type UnifiedApprovalKind = "ACTION" | "AGENT" | "WORKFLOW" | "SECURITY" | "JIT" | "EXPORT";

export interface UnifiedApprovalItem {
  id: string;
  kind: UnifiedApprovalKind;
  ontology: string;
  title: string;
  summary: string;
  requester: string;
  status: string;
  pending: boolean;
  canDecide: boolean;
  canExecute?: boolean;
  canWithdraw: boolean;
  isSelfConfirm: boolean;
  cannotDecideCode?: string;
  cannotDecideReasons: string[];
  currentStageAssignees: string[];
  actingFor?: string;
  expiresAt?: string | null;
  createdAt: string;
  landingText?: string;
  stageProgress?: { approved: number; required: number };
  diff?: unknown;
  affectedObjects: Array<{ id: string; title?: string; typeLabel?: string; erased?: boolean }>;
  history: Array<{ actor: string; decision: string; comment?: string; at?: string }>;
  errorMessage?: string;
  raw: ApprovalRequest | AgentApproval | AgentWorkflowRun | SecurityChangeRequest | JITElevation | GovernedExportJob;
}

export interface UnifiedApprovalsPageProps {
  session: SessionConfig;
  ontologies: OntologySummary[];
  initialApprovalId?: string;
  onApprovalsCountChange?: (actionableCount: number) => void;
  onOpenObject?: (ontology: string, objectType: string, pk: string) => void;
}

function isErasedValue(v: unknown): boolean {
  if (typeof v !== "string") return false;
  return v.includes("[ERASED") || v.includes("已擦除");
}

function sortByDeadlineFirst(items: UnifiedApprovalItem[]): UnifiedApprovalItem[] {
  return [...items].sort((a, b) => {
    const aDue = a.expiresAt ? Date.parse(a.expiresAt) : Number.POSITIVE_INFINITY;
    const bDue = b.expiresAt ? Date.parse(b.expiresAt) : Number.POSITIVE_INFINITY;
    const aHas = Number.isFinite(aDue);
    const bHas = Number.isFinite(bDue);
    if (aHas && bHas && aDue !== bDue) return aDue - bDue;
    if (aHas !== bHas) return aHas ? -1 : 1;
    return b.createdAt.localeCompare(a.createdAt);
  });
}

export function UnifiedApprovalsPage({
  session,
  ontologies,
  initialApprovalId = "",
  onApprovalsCountChange,
  onOpenObject,
}: UnifiedApprovalsPageProps) {
  const { t, i18n } = useTranslation();
  const isEn = i18n.language.startsWith("en");
  const { pushToast } = useModernToast();

  const [tab, setTab] = useState<string>("pending");
  const [kindFilter, setKindFilter] = useState<string>("ALL");
  const [ontologyFilter, setOntologyFilter] = useState<string>("ALL");
  const [items, setItems] = useState<UnifiedApprovalItem[]>([]);
  const [selectedId, setSelectedId] = useState<string>(initialApprovalId);
  const [loading, setLoading] = useState<boolean>(false);
  const [busy, setBusy] = useState<boolean>(false);
  const [loadError, setLoadError] = useState<string>("");
  const [decisionError, setDecisionError] = useState<string>("");
  const [missingLinkedId, setMissingLinkedId] = useState<string>("");
  const [delegationOpen, setDelegationOpen] = useState<boolean>(false);

  const actor = session.actor;

  const normalizeAction = useCallback(
    (req: ApprovalRequest): UnifiedApprovalItem => {
      const requester = req.actor?.ID || req.actor?.id || "";
      const stage = req.stages?.[req.currentStage];
      const stageVotes = (req.decisions ?? []).filter(
        (d) => d.stageIndex === req.currentStage && d.decision === "APPROVE",
      ).length;
      const scenarioId = typeof req.parameters?.scenarioId === "string" ? req.parameters.scenarioId : "";
      const affected: UnifiedApprovalItem["affectedObjects"] = [];
      if (req.parameters) {
        for (const [k, v] of Object.entries(req.parameters)) {
          if (typeof v === "string" && (k.toLowerCase().includes("id") || k.toLowerCase().includes("pk"))) {
            affected.push({ id: v, typeLabel: k, erased: isErasedValue(v) });
          }
        }
      }
      const landingText = scenarioId
        ? t("workspace.approvals.landingSandbox", { sandbox: scenarioId, ontology: req.ontology })
        : t("workspace.approvals.landingMain", { ontology: req.ontology });

      return {
        id: req.id,
        kind: "ACTION",
        ontology: req.ontology,
        title: `${req.actionType} (${req.id})`,
        summary: req.summary || req.actionType,
        requester,
        status: req.status,
        pending: req.status === "PENDING_APPROVAL",
        canDecide: Boolean(req.canDecide),
        canExecute: Boolean(req.canExecute),
        canWithdraw: false,
        isSelfConfirm: false,
        cannotDecideCode: req.cannotDecideCode,
        cannotDecideReasons: req.cannotDecideReasons ?? (req.cannotDecideCode ? [req.cannotDecideCode] : []),
        currentStageAssignees: req.currentStageAssignees ?? stage?.approverGroups ?? [],
        actingFor: req.actingFor,
        expiresAt: req.expiresAt,
        createdAt: req.createdAt,
        landingText,
        stageProgress: stage ? { approved: stageVotes, required: stage.requiredApprovals || 1 } : undefined,
        diff: req.parameters,
        affectedObjects: affected,
        history: (req.decisions ?? []).map((d) => ({
          actor: d.approverId,
          decision: d.decision,
          comment: d.comment,
          at: d.createdAt,
        })),
        errorMessage: req.errorMessage,
        raw: req,
      };
    },
    [t],
  );

  const normalizeAgent = useCallback(
    (ap: AgentApproval): UnifiedApprovalItem => {
      const isPending = ap.status === "PENDING";
      const isSelf = ap.requesterId === actor;
      const waitingRequester =
        ap.executionStatus === "WAITING_FOR_REQUESTER" ||
        (ap.status === "APPROVED" && isSelf && !ap.executionStatus);
      const status =
        ap.executionStatus === "FAILED"
          ? "EXECUTION_FAILED"
          : waitingRequester
            ? "WAITING_FOR_REQUESTER"
            : ap.status;
      return {
        id: ap.approvalId,
        kind: "AGENT",
        ontology: ap.ontology,
        title: ap.title || ap.kind,
        summary: ap.summary || "",
        requester: ap.requesterId,
        status,
        pending: isPending,
        canDecide: ap.canDecide ?? (isPending && (!isSelf || !ap.requiredApproverRole)),
        canExecute: waitingRequester && isSelf,
        canWithdraw: isPending && isSelf,
        isSelfConfirm: isPending && isSelf && !ap.requiredApproverRole,
        cannotDecideCode:
          ap.cannotDecideCode ?? (isPending && isSelf && ap.requiredApproverRole ? "SELF_APPROVAL_FORBIDDEN" : undefined),
        cannotDecideReasons:
          ap.cannotDecideReasons ??
          (ap.cannotDecideCode
            ? [ap.cannotDecideCode]
            : isPending && isSelf && ap.requiredApproverRole
              ? ["SELF_APPROVAL_FORBIDDEN"]
              : []),
        currentStageAssignees: ap.currentStageAssignees ?? (ap.requiredApproverRole ? [ap.requiredApproverRole] : []),
        expiresAt: ap.expiresAt,
        createdAt: ap.createdAt,
        // External commands/tools omit main-branch landing per design brief
        landingText:
          ap.kind === "ACTION_WRITE" || ap.kind === "SCENARIO_COMMIT"
            ? t("workspace.approvals.landingMain", { ontology: ap.ontology })
            : undefined,
        diff: ap.diff ?? ap.payload,
        affectedObjects: [],
        history: ap.decidedBy
          ? [{ actor: ap.decidedBy, decision: ap.status, comment: ap.decisionNote }]
          : [],
        errorMessage: ap.executionError,
        raw: ap,
      };
    },
    [actor, t],
  );

  const normalizeWorkflow = useCallback(
    (run: AgentWorkflowRun): UnifiedApprovalItem => {
      const isPending = run.status === "WAITING_APPROVAL";
      const requester = run.triggeredBy || "";
      const isSelf = requester === actor;
      const role = String(run.checkpointPayload?.approverRole ?? "");
      return {
        id: run.id,
        kind: "WORKFLOW",
        ontology: run.ontology,
        title: [run.workflowName, run.checkpointPayload?.label].filter(Boolean).join(" / "),
        summary: String(run.checkpointPayload?.prompt ?? ""),
        requester,
        status: run.status,
        pending: isPending,
        canDecide: run.canDecide ?? isPending,
        canExecute: run.status === "WAITING_FOR_REQUESTER" && isSelf,
        canWithdraw: isPending && isSelf,
        isSelfConfirm: isPending && isSelf && !role,
        cannotDecideCode: run.cannotDecideCode,
        cannotDecideReasons: run.cannotDecideReasons ?? (run.cannotDecideCode ? [run.cannotDecideCode] : []),
        currentStageAssignees: run.currentStageAssignees ?? (role ? [role] : []),
        expiresAt: run.expiresAt,
        createdAt: run.startedAt,
        diff: run.checkpointPayload?.context,
        affectedObjects: [],
        history: run.resumedBy ? [{ actor: run.resumedBy, decision: run.status }] : [],
        errorMessage: run.errorMessage,
        raw: run,
      };
    },
    [actor],
  );

  const normalizeSecurity = useCallback(
    (req: SecurityChangeRequest): UnifiedApprovalItem => {
      const isPending = req.status === "PENDING";
      const isSelf = req.requestedBy.toLowerCase() === actor.toLowerCase();
      return {
        id: req.id,
        kind: "SECURITY",
        ontology: "platform",
        title: `${req.changeKind} · ${req.targetId}`,
        summary: req.diffSummary || req.justification,
        requester: req.requestedBy,
        status: req.status,
        pending: isPending,
        canDecide: req.canDecide ?? (isPending && !isSelf),
        canWithdraw: isPending && isSelf,
        isSelfConfirm: false,
        cannotDecideCode: req.cannotDecideCode ?? (isSelf ? "SELF_APPROVAL_FORBIDDEN" : undefined),
        cannotDecideReasons:
          req.cannotDecideReasons ?? (isPending && isSelf ? ["SELF_APPROVAL_FORBIDDEN"] : []),
        currentStageAssignees: req.currentStageAssignees ?? ["platform_admin", "org_admin"],
        expiresAt: req.expiresAt,
        createdAt: req.createdAt,
        diff: req.payload,
        affectedObjects: [{ id: req.targetId, typeLabel: req.changeKind }],
        history: req.decidedBy
          ? [{ actor: req.decidedBy, decision: req.status, comment: req.decisionNote, at: req.decidedAt }]
          : [],
        errorMessage: req.errorMessage,
        raw: req,
      };
    },
    [actor],
  );

  const normalizeJIT = useCallback(
    (el: JITElevation): UnifiedApprovalItem => {
      const isPending = el.status === "PENDING";
      const isSelf = el.requesterId.toLowerCase() === actor.toLowerCase();
      return {
        id: el.id,
        kind: "JIT",
        ontology: "platform",
        title: `${el.requesterName || el.requesterId} · ${(el.targetRoles ?? []).join(", ") || el.targetClearance || "JIT"}`,
        summary: el.justification,
        requester: el.requesterId,
        status: el.status,
        pending: isPending,
        canDecide: el.canDecide ?? (isPending && !isSelf),
        canWithdraw: isPending && isSelf,
        isSelfConfirm: false,
        cannotDecideCode: el.cannotDecideCode ?? (isSelf ? "SELF_APPROVAL_FORBIDDEN" : undefined),
        cannotDecideReasons:
          el.cannotDecideReasons ?? (isPending && isSelf ? ["SELF_APPROVAL_FORBIDDEN"] : []),
        currentStageAssignees: el.currentStageAssignees ?? ["platform_admin", "org_admin"],
        expiresAt: el.expiresAt,
        createdAt: el.createdAt,
        diff: {
          targetRoles: el.targetRoles,
          targetClearance: el.targetClearance,
          targetMarkings: el.targetMarkings,
          durationMinutes: el.durationMinutes,
        },
        affectedObjects: [],
        history: el.approverId
          ? [{ actor: el.approverId, decision: el.status, comment: el.decisionNote }]
          : [],
        raw: el,
      };
    },
    [actor],
  );

  const normalizeExport = useCallback(
    (job: GovernedExportJob): UnifiedApprovalItem => {
      const isPending = job.status === "PENDING_APPROVAL";
      const isSelf = job.requestedBy.toLowerCase() === actor.toLowerCase();
      return {
        id: job.id,
        kind: "EXPORT",
        ontology: job.ontology,
        title: `${job.objectType} (${job.format.toUpperCase()} · ${job.rowCount} rows)`,
        summary: job.justification || `${job.objectType} governed export`,
        requester: job.requestedBy,
        status: job.status,
        pending: isPending,
        canDecide: job.canDecide ?? (isPending && !isSelf),
        canWithdraw: false,
        isSelfConfirm: false,
        cannotDecideCode: job.cannotDecideCode ?? (isSelf ? "SELF_APPROVAL_FORBIDDEN" : undefined),
        cannotDecideReasons:
          job.cannotDecideReasons ?? (isPending && isSelf ? ["SELF_APPROVAL_FORBIDDEN"] : []),
        currentStageAssignees: job.currentStageAssignees ?? ["platform_admin", "org_admin"],
        expiresAt: job.expiresAt,
        createdAt: job.createdAt,
        diff: {
          objectType: job.objectType,
          format: job.format,
          rowCount: job.rowCount,
          redactedColumns: job.redactedColumns,
        },
        affectedObjects: [],
        history: job.approvedBy
          ? [{ actor: job.approvedBy, decision: job.status, comment: job.decisionNote }]
          : [],
        raw: job,
      };
    },
    [actor],
  );

  const loadAll = useCallback(async () => {
    setLoading(true);
    setLoadError("");
    try {
      const ontNames = ontologies.length > 0 ? ontologies.map((o) => o.apiName) : [session.ontology];
      const [actionRes, exportRes, secList, jitList, ...agentPacks] = await Promise.all([
        listAllActionApprovals(session).catch(() => ({ approvals: [] as ApprovalRequest[], total: 0 })),
        listAllExportJobs(session).catch(() => ({ jobs: [] as GovernedExportJob[], total: 0 })),
        listSecurityChangeRequests(session).catch(() => [] as SecurityChangeRequest[]),
        listJITElevations(session).catch(() => [] as JITElevation[]),
        ...ontNames.map(async (ont) => {
          const ontCfg: SessionConfig = { ...session, ontology: ont };
          const [aps, runs] = await Promise.all([
            listAgentApprovals(ontCfg, "").catch(() => [] as AgentApproval[]),
            listAgentWorkflowRuns(ontCfg, { limit: 100 }).catch(() => [] as AgentWorkflowRun[]),
          ]);
          const humanRuns = runs.filter(
            (r) =>
              r.status === "WAITING_APPROVAL" ||
              r.status === "WAITING_FOR_REQUESTER" ||
              Object.values(r.nodeStates ?? {}).some((st) => st.kind === "HUMAN_APPROVAL"),
          );
          return { aps, runs: humanRuns };
        }),
      ]);

      const rawMerged: UnifiedApprovalItem[] = [
        ...actionRes.approvals.map(normalizeAction),
        ...exportRes.jobs.map(normalizeExport),
        ...secList.map(normalizeSecurity),
        ...jitList.map(normalizeJIT),
        ...agentPacks.flatMap((pack) => [
          ...pack.aps.map(normalizeAgent),
          ...pack.runs.map(normalizeWorkflow),
        ]),
      ];
      const seenKeys = new Set<string>();
      const merged: UnifiedApprovalItem[] = [];
      for (const item of rawMerged) {
        const key = `${item.kind}:${item.id}`;
        if (seenKeys.has(key)) continue;
        seenKeys.add(key);
        merged.push(item);
      }

      if (initialApprovalId && !merged.some((i) => i.id === initialApprovalId)) {
        const fetched = await getActionApproval(
          { ...session, ontology: session.ontology },
          initialApprovalId,
        ).catch(() => null);
        if (fetched && fetched.id) {
          merged.unshift(normalizeAction(fetched));
          setMissingLinkedId("");
        } else {
          setMissingLinkedId(initialApprovalId);
        }
      } else {
        setMissingLinkedId("");
      }

      const sorted = sortByDeadlineFirst(merged);
      setItems(sorted);

      const actionable = sorted.filter((it) => (it.pending && it.canDecide) || it.canExecute).length;
      onApprovalsCountChange?.(actionable);

      setSelectedId((prev) => {
        if (initialApprovalId && sorted.some((i) => i.id === initialApprovalId)) return initialApprovalId;
        if (prev && sorted.some((i) => i.id === prev)) return prev;
        return sorted[0]?.id || "";
      });
    } catch (e) {
      setLoadError(translateApiError(e, t));
    } finally {
      setLoading(false);
    }
  }, [
    ontologies,
    session,
    normalizeAction,
    normalizeExport,
    normalizeSecurity,
    normalizeJIT,
    normalizeAgent,
    normalizeWorkflow,
    onApprovalsCountChange,
    initialApprovalId,
    t,
  ]);

  useEffect(() => {
    void loadAll();
  }, [loadAll]);

  useEffect(() => {
    if (initialApprovalId) {
      setSelectedId(initialApprovalId);
    }
  }, [initialApprovalId]);

  const tabCounts = useMemo(() => {
    const pending = items.filter((it) => (it.pending && it.canDecide) || it.canExecute).length;
    const mine = items.filter((it) => it.requester.toLowerCase() === actor.toLowerCase()).length;
    const processed = items.filter((it) => !it.pending && !it.canExecute).length;
    return { pending, mine, processed };
  }, [items, actor]);

  const filteredItems = useMemo(() => {
    const byTab = items.filter((it) => {
      if (tab === "pending") return it.pending || it.canExecute;
      if (tab === "mine") return it.requester.toLowerCase() === actor.toLowerCase();
      return !it.pending && !it.canExecute;
    });
    return byTab.filter((it) => {
      if (kindFilter !== "ALL") {
        if (kindFilter === "AGENT" && it.kind !== "AGENT" && it.kind !== "WORKFLOW") return false;
        if (kindFilter !== "AGENT" && it.kind !== kindFilter) return false;
      }
      if (ontologyFilter !== "ALL" && it.ontology !== ontologyFilter) return false;
      return true;
    });
  }, [items, tab, actor, kindFilter, ontologyFilter]);

  const selectedItem =
    filteredItems.find((i) => i.id === selectedId) ??
    items.find((i) => i.id === selectedId) ??
    filteredItems[0] ??
    null;

  const humanizeCannotReason = (code: string, item: UnifiedApprovalItem): string => {
    switch (code) {
      case "SELF_APPROVAL_FORBIDDEN":
        return t("workspace.approvals.reasonSelfApproval");
      case "APPROVAL_FORBIDDEN":
        return item.currentStageAssignees.length > 0
          ? t("workspace.approvals.stageAssignees", { assignees: item.currentStageAssignees.join(", ") })
          : t("workspace.approvals.reasonNotStageAssignee");
      case "ALREADY_DECIDED":
        return t("workspace.approvals.reasonAlreadyVoted");
      case "DELEGATOR_ALREADY_VOTED":
        return t("workspace.approvals.reasonDelegatorVoted");
      case "FORBIDDEN":
        return t("workspace.approvals.reasonNotAdmin");
      default:
        return code;
    }
  };

  const handleDecision = async (item: UnifiedApprovalItem, approve: boolean, comment: string) => {
    setBusy(true);
    setDecisionError("");
    try {
      const targetCfg: SessionConfig = { ...session, ontology: item.ontology || session.ontology };
      if (item.kind === "ACTION") {
        if (approve) await approveActionRequest(targetCfg, item.id, comment);
        else await rejectActionRequest(targetCfg, item.id, comment);
      } else if (item.kind === "AGENT") {
        const res = await decideAgentApproval(targetCfg, item.id, approve, comment);
        if (res?.execution?.approvalStatus === "FAILED") {
          const execErr = String(res.execution.error || "Execution failed");
          setDecisionError(
            isEn
              ? `Approved, but it could not be carried out: ${execErr}`
              : `已批准，但未能自动执行：${execErr}`,
          );
          pushToast(execErr, { tone: "error" });
          await loadAll();
          return;
        }
      } else if (item.kind === "WORKFLOW") {
        await resumeAgentWorkflowRun(targetCfg, item.id, {
          decision: approve ? "APPROVE" : "REJECT",
          comment,
        });
      } else if (item.kind === "SECURITY") {
        await decideSecurityChangeRequest(targetCfg, item.id, approve, comment);
      } else if (item.kind === "JIT") {
        await decideJITElevation(targetCfg, item.id, approve ? "APPROVE" : "REJECT", comment);
      } else if (item.kind === "EXPORT") {
        await decideExportJob(targetCfg, item.id, approve, comment);
      }
      pushToast(approve ? t("workspace.approvals.approvedToast") : t("workspace.approvals.rejectedToast"), {
        tone: "success",
      });
      await loadAll();
    } catch (e) {
      const msg = translateApiError(e, t);
      setDecisionError(msg);
      pushToast(msg, { tone: "error" });
      await loadAll();
    } finally {
      setBusy(false);
    }
  };

  const handleWithdraw = async (item: UnifiedApprovalItem) => {
    setBusy(true);
    try {
      const targetCfg: SessionConfig = { ...session, ontology: item.ontology || session.ontology };
      if (item.kind === "SECURITY") {
        await cancelSecurityChangeRequest(targetCfg, item.id);
      } else if (item.kind === "JIT") {
        await revokeJITElevation(targetCfg, item.id, "Withdrawn by requester");
      } else if (item.kind === "WORKFLOW") {
        await cancelAgentWorkflowRun(targetCfg, item.id);
      } else if (item.kind === "AGENT") {
        await decideAgentApproval(targetCfg, item.id, false, "");
      }
      pushToast(t("workspace.approvals.withdrawnToast"), { tone: "success" });
      await loadAll();
    } catch (e) {
      pushToast(translateApiError(e, t), { tone: "error" });
    } finally {
      setBusy(false);
    }
  };

  const handleExecute = async (item: UnifiedApprovalItem) => {
    setBusy(true);
    try {
      const targetCfg: SessionConfig = { ...session, ontology: item.ontology || session.ontology };
      if (item.kind === "ACTION") {
        await executeApprovedRequest(targetCfg, item.id);
      } else if (item.kind === "AGENT") {
        await executeAgentApproval(targetCfg, item.id);
      } else if (item.kind === "WORKFLOW") {
        await continueAgentWorkflowRun(targetCfg, item.id);
      }
      pushToast(t("workspace.approvals.executedToast"), { tone: "success" });
      await loadAll();
    } catch (e) {
      pushToast(translateApiError(e, t), { tone: "error" });
      await loadAll();
    } finally {
      setBusy(false);
    }
  };

  const kindLabel = (kind: UnifiedApprovalKind): string => {
    switch (kind) {
      case "ACTION":
        return t("workspace.approvals.typeAction");
      case "AGENT":
      case "WORKFLOW":
        return t("workspace.approvals.typeAgent");
      case "SECURITY":
        return t("workspace.approvals.typeSecurity");
      case "JIT":
        return t("workspace.approvals.typeJit");
      case "EXPORT":
        return t("workspace.approvals.typeExport");
    }
  };

  const statusTone = (status: string): "ok" | "warn" | "danger" | "neutral" => {
    if (["APPLIED", "APPROVED", "EXECUTED", "SUCCEEDED", "ACTIVE", "COMPLETED"].includes(status)) return "ok";
    if (["PENDING_APPROVAL", "PENDING", "WAITING_APPROVAL", "WAITING_FOR_REQUESTER"].includes(status)) return "warn";
    if (["REJECTED", "CONFLICT", "FAILED", "EXECUTION_FAILED", "EXPIRED"].includes(status)) return "danger";
    return "neutral";
  };

  const resolvedSummary = (item: UnifiedApprovalItem): string => {
    if (item.status === "EXPIRED") return t("workspace.approvals.resolvedExpired");
    if (item.status === "CONFLICT") return t("workspace.approvals.resolvedConflict");
    if (item.status === "FAILED" || item.status === "EXECUTION_FAILED") {
      return t("workspace.approvals.resolvedExecutionFailed", { reason: item.errorMessage || "unknown" });
    }
    if (item.status === "WAITING_FOR_REQUESTER" || (item.status === "APPROVED" && item.canExecute)) {
      return t("workspace.approvals.resolvedApprovedWaiting");
    }
    if (item.status === "INVALIDATED" || item.status === "DISCARDED") {
      return t("workspace.approvals.resolvedSandboxInvalidated");
    }
    return t("workspace.approvals.resolvedProcessed", { status: item.status });
  };

  const hasFilters = kindFilter !== "ALL" || ontologyFilter !== "ALL";

  return (
    <div className="flex-1 min-h-0 flex flex-col overflow-hidden" data-testid="unified-approvals-page">
      {/* Title Row (56px) */}
      <div
        className="h-14 px-5 border-b flex items-center justify-between gap-3 shrink-0"
        style={{ borderColor: "var(--er-line)" }}
      >
        <div className="min-w-0">
          <h1 className="text-[20px] leading-[28px] font-semibold m-0">
            {t("workspace.approvals.title")}
          </h1>
        </div>
        <div className="flex items-center gap-2 shrink-0">
          <ModernButton
            size="sm"
            variant="secondary"
            icon={<UserCheck size={13} />}
            onPress={() => setDelegationOpen(true)}
            data-testid="open-delegation-drawer-btn"
          >
            {t("workspace.approvals.manageDelegations")}
          </ModernButton>
          <ModernButton
            size="sm"
            variant="secondary"
            icon={<RefreshCw size={13} />}
            loading={loading}
            onPress={() => void loadAll()}
          >
            {t("workspace.env.manualRefresh")}
          </ModernButton>
        </div>
      </div>

      {/* Tabs + Filter Row */}
      <div
        className="px-5 pt-2 border-b flex flex-wrap items-center justify-between gap-3 shrink-0"
        style={{ borderColor: "var(--er-line)" }}
      >
        <TabsBar
          aria-label={t("workspace.approvals.title")}
          selectedKey={tab}
          onSelectionChange={setTab}
          items={[
            { id: "pending", label: t("workspace.approvals.tabPending"), count: tabCounts.pending },
            { id: "mine", label: t("workspace.approvals.tabMine"), count: tabCounts.mine },
            { id: "processed", label: t("workspace.approvals.tabProcessed"), count: tabCounts.processed },
          ]}
        />
        <div className="flex items-center gap-2 pb-1.5">
          <SelectField
            aria-label={t("workspace.approvals.filterAllTypes")}
            value={kindFilter}
            onChange={setKindFilter}
            className="w-[160px]"
            options={[
              { value: "ALL", label: t("workspace.approvals.filterAllTypes") },
              { value: "ACTION", label: t("workspace.approvals.typeAction") },
              { value: "AGENT", label: t("workspace.approvals.typeAgent") },
              { value: "SECURITY", label: t("workspace.approvals.typeSecurity") },
              { value: "JIT", label: t("workspace.approvals.typeJit") },
              { value: "EXPORT", label: t("workspace.approvals.typeExport") },
            ]}
          />
          <SelectField
            aria-label={t("workspace.approvals.filterAllOntologies")}
            value={ontologyFilter}
            onChange={setOntologyFilter}
            className="w-[160px]"
            options={[
              { value: "ALL", label: t("workspace.approvals.filterAllOntologies") },
              { value: "platform", label: isEn ? "Platform" : "平台级" },
              ...ontologies.map((o) => ({ value: o.apiName, label: o.displayName || o.apiName })),
            ]}
          />
        </div>
      </div>

      {loadError && (
        <div className="px-5 pt-3 shrink-0">
          <NoticeBanner
            tone="danger"
            action={
              <ModernButton size="sm" variant="secondary" onPress={() => void loadAll()}>
                {t("workspace.env.retry")}
              </ModernButton>
            }
          >
            {loadError}
          </NoticeBanner>
        </div>
      )}

      {missingLinkedId && (
        <div className="px-5 pt-3 shrink-0">
          <NoticeBanner
            tone="warn"
            data-testid="linked-approval-missing-banner"
            onDismiss={() => setMissingLinkedId("")}
          >
            {t("agentApprovals.linkedMissing", { id: missingLinkedId })}
          </NoticeBanner>
        </div>
      )}

      {/* Master-detail split: 360px queue + detail pane */}
      <div className="flex-1 min-h-0 flex overflow-hidden">
        {/* Left Queue (360px) */}
        <aside
          className="w-[360px] shrink-0 border-r overflow-y-auto flex flex-col divide-y"
          style={{ borderColor: "var(--er-line)", background: "var(--er-subtle)" }}
          data-testid="approvals-queue"
        >
          {filteredItems.length === 0 ? (
            <EmptyStateView
              kind={hasFilters ? "no-results" : "empty"}
              title={
                hasFilters
                  ? t("workspace.approvals.emptyFilteredTitle")
                  : t("workspace.approvals.emptyPendingTitle")
              }
              description={
                hasFilters
                  ? t("workspace.approvals.emptyFilteredDesc")
                  : t("workspace.approvals.emptyPendingDesc")
              }
              action={
                hasFilters ? (
                  <ModernButton
                    variant="secondary"
                    onPress={() => {
                      setKindFilter("ALL");
                      setOntologyFilter("ALL");
                    }}
                  >
                    {t("workspace.approvals.clearFilters")}
                  </ModernButton>
                ) : undefined
              }
            />
          ) : (
            filteredItems.map((item) => {
              const active = selectedItem?.id === item.id;
              return (
                <button
                  key={`${item.kind}:${item.id}`}
                  type="button"
                  aria-current={active ? "true" : undefined}
                  data-testid={`approval-queue-item-${item.id}`}
                  onClick={() => {
                    setDecisionError("");
                    setSelectedId(item.id);
                  }}
                  className="w-full text-left px-4 py-3 border-0 cursor-pointer flex flex-col gap-1.5 transition-colors"
                  style={{
                    background: active ? "var(--er-canvas)" : "transparent",
                    borderLeft: active ? "3px solid var(--er-accent)" : "3px solid transparent",
                    color: "var(--er-text)",
                  }}
                >
                  <div className="flex items-center justify-between gap-2">
                    <span className="text-[11px] font-medium" style={{ color: "var(--er-text-2)" }}>
                      {kindLabel(item.kind)} · <span className="er-mono">{item.ontology}</span>
                    </span>
                    <StatusIndicator tone={statusTone(item.status)} label={item.status} />
                  </div>
                  <div className="text-[13px] font-semibold truncate">{item.title}</div>
                  <div className="flex items-center justify-between gap-2 text-[12px]" style={{ color: "var(--er-text-2)" }}>
                    <span className="truncate er-mono">{item.requester || "—"}</span>
                    <span className="inline-flex items-center gap-1 er-mono shrink-0" style={{ color: item.expiresAt ? "var(--er-warn)" : "var(--er-text-3)" }}>
                      <Clock size={11} aria-hidden="true" />
                      {item.expiresAt
                        ? t("workspace.approvals.dueAt", { time: new Date(item.expiresAt).toLocaleString() })
                        : t("workspace.approvals.noDeadline")}
                    </span>
                  </div>
                  {item.actingFor && (
                    <span
                      data-testid={`acting-for-badge-${item.id}`}
                      className="self-start px-1.5 py-0.5 rounded-[4px] text-[11px] font-medium"
                      style={{ background: "var(--er-accent-bg)", color: "var(--er-accent)" }}
                    >
                      {t("workspace.approvals.actingForBadge", { delegator: item.actingFor })}
                    </span>
                  )}
                </button>
              );
            })
          )}
        </aside>

        {/* Right Detail Pane */}
        <section className="flex-1 min-w-0 flex flex-col overflow-hidden" data-testid="approval-detail-pane">
          {!selectedItem ? (
            <EmptyStateView
              kind="empty"
              title={t("workspace.approvals.emptyPendingTitle")}
              description={t("workspace.approvals.emptyPendingDesc")}
            />
          ) : (
            <>
              <div className="flex-1 min-h-0 overflow-y-auto px-6 py-5 flex flex-col gap-5">
                {/* 1. Target landing & header */}
                <div className="flex flex-col gap-2 pb-4 border-b" style={{ borderColor: "var(--er-line)" }}>
                  <div className="flex items-center justify-between gap-3 flex-wrap">
                    <div className="flex items-center gap-2 flex-wrap">
                      {selectedItem.landingText && (
                        <span
                          className="px-2 py-0.5 rounded-[4px] text-[12px] font-medium"
                          style={{ background: "var(--er-accent-bg)", color: "var(--er-accent)" }}
                          data-testid="approval-landing-text"
                        >
                          {selectedItem.landingText}
                        </span>
                      )}
                      {selectedItem.actingFor && (
                        <span
                          className="px-2 py-0.5 rounded-[4px] text-[12px] font-medium"
                          style={{ background: "var(--er-warn-bg)", color: "var(--er-warn)" }}
                        >
                          {t("workspace.approvals.actingForBadge", { delegator: selectedItem.actingFor })}
                        </span>
                      )}
                    </div>
                    <StatusIndicator tone={statusTone(selectedItem.status)} label={selectedItem.status} showIcon />
                  </div>
                  <h2 className="text-[18px] leading-[26px] font-semibold m-0">{selectedItem.title}</h2>
                  <div className="text-[12px] er-mono flex flex-wrap gap-4" style={{ color: "var(--er-text-2)" }}>
                    <span>ID: {selectedItem.id}</span>
                    <span>{isEn ? "Requester" : "发起人"}: {selectedItem.requester || "—"}</span>
                    <span>
                      {selectedItem.expiresAt
                        ? t("workspace.approvals.dueAt", { time: new Date(selectedItem.expiresAt).toLocaleString() })
                        : t("workspace.approvals.noDeadline")}
                    </span>
                  </div>
                </div>

                {decisionError && (
                  <NoticeBanner
                    tone="danger"
                    data-testid="approval-decision-error"
                    onDismiss={() => setDecisionError("")}
                  >
                    {decisionError}
                  </NoticeBanner>
                )}

                {selectedItem.errorMessage && (
                  <NoticeBanner tone="danger" title={selectedItem.status}>
                    {selectedItem.errorMessage}
                  </NoticeBanner>
                )}

                {/* 2. Request Summary */}
                <div className="flex flex-col gap-1.5">
                  <h3 className="text-[14px] font-semibold m-0">{t("workspace.approvals.sectionRequest")}</h3>
                  <p className="text-[13px] leading-[20px] m-0" style={{ color: "var(--er-text)" }}>
                    {isErasedValue(selectedItem.summary) ? (
                      <span className="inline-flex items-center gap-1.5" style={{ color: "var(--er-text-3)" }}>
                        <ShieldAlert size={14} aria-hidden="true" />
                        {t("workspace.approvals.erasedContentNotice")}
                      </span>
                    ) : (
                      selectedItem.summary || "—"
                    )}
                  </p>
                </div>

                {/* 3. What Will Change */}
                <div className="flex flex-col gap-1.5">
                  <h3 className="text-[14px] font-semibold m-0">{t("workspace.approvals.sectionDiff")}</h3>
                  <pre
                    className="m-0 p-3 rounded-[4px] border text-[12px] leading-[18px] er-mono overflow-x-auto"
                    style={{
                      background: "var(--er-subtle)",
                      borderColor: "var(--er-line)",
                      color: "var(--er-text)",
                    }}
                  >
                    {selectedItem.diff ? JSON.stringify(selectedItem.diff, null, 2) : "—"}
                  </pre>
                </div>

                {/* 4. Affected Objects */}
                <div className="flex flex-col gap-2">
                  <h3 className="text-[14px] font-semibold m-0">{t("workspace.approvals.sectionObjects")}</h3>
                  {selectedItem.affectedObjects.length === 0 ? (
                    <span className="text-[12px]" style={{ color: "var(--er-text-3)" }}>—</span>
                  ) : (
                    <div className="flex flex-wrap gap-3">
                      {selectedItem.affectedObjects.map((obj) =>
                        obj.erased ? (
                          <span
                            key={obj.id}
                            className="text-[12px] px-2 py-1 rounded-[4px]"
                            style={{ background: "var(--er-subtle)", color: "var(--er-text-3)" }}
                          >
                            {t("workspace.approvals.erasedContentNotice")}
                          </span>
                        ) : (
                          <ObjectIdentity
                            key={`${obj.typeLabel}:${obj.id}`}
                            id={obj.id}
                            title={obj.title}
                            typeLabel={obj.typeLabel}
                            onOpen={
                              onOpenObject && selectedItem.ontology !== "platform"
                                ? () => onOpenObject(selectedItem.ontology, obj.typeLabel || "", obj.id)
                                : undefined
                            }
                          />
                        ),
                      )}
                    </div>
                  )}
                </div>

                {/* 5. Approval Stage & History */}
                <div className="flex flex-col gap-2">
                  <div className="flex items-center justify-between gap-2 flex-wrap">
                    <h3 className="text-[14px] font-semibold m-0">{t("workspace.approvals.sectionHistory")}</h3>
                    {selectedItem.stageProgress && (
                      <span className="text-[12px] er-mono" style={{ color: "var(--er-accent)" }}>
                        {t("workspace.approvals.stageProgress", selectedItem.stageProgress)}
                      </span>
                    )}
                  </div>
                  {selectedItem.currentStageAssignees.length > 0 && selectedItem.pending && (
                    <div className="text-[12px]" style={{ color: "var(--er-text-2)" }}>
                      {t("workspace.approvals.stageAssignees", {
                        assignees: selectedItem.currentStageAssignees.join(", "),
                      })}
                    </div>
                  )}
                  {selectedItem.history.length === 0 ? (
                    <span className="text-[12px]" style={{ color: "var(--er-text-3)" }}>—</span>
                  ) : (
                    <div className="flex flex-col gap-2">
                      {selectedItem.history.map((h, idx) => (
                        <div
                          key={idx}
                          className="px-3 py-2 rounded-[4px] border flex items-center justify-between gap-3 text-[12px]"
                          style={{ borderColor: "var(--er-line)", background: "var(--er-subtle)" }}
                        >
                          <div className="min-w-0">
                            <span className="er-mono font-medium">{h.actor}</span>{" "}
                            <span>· {h.decision}</span>
                            {h.comment && (
                              <div className="mt-0.5" style={{ color: "var(--er-text-2)" }}>
                                {h.comment}
                              </div>
                            )}
                          </div>
                          {h.at && (
                            <span className="er-mono shrink-0" style={{ color: "var(--er-text-3)" }}>
                              {new Date(h.at).toLocaleString()}
                            </span>
                          )}
                        </div>
                      ))}
                    </div>
                  )}
                </div>
              </div>

              {/* 6. Sticky Approval Action Bar */}
              <ApprovalActionBar
                key={selectedItem.id}
                data-testid="unified-approval-action-bar"
                busy={busy}
                mode={
                  !selectedItem.pending
                    ? "resolved"
                    : selectedItem.canDecide
                      ? selectedItem.isSelfConfirm
                        ? "self-confirm"
                        : "approve"
                      : "disabled"
                }
                disabledReasons={selectedItem.cannotDecideReasons.map((code) =>
                  humanizeCannotReason(code, selectedItem),
                )}
                resolvedMessage={resolvedSummary(selectedItem)}
                canWithdraw={selectedItem.canWithdraw}
                nonWithdrawableHint={
                  selectedItem.pending &&
                  selectedItem.requester.toLowerCase() === actor.toLowerCase() &&
                  !selectedItem.canWithdraw
                    ? t("workspace.approvals.nonWithdrawableHint")
                    : undefined
                }
                approveLabel={
                  selectedItem.isSelfConfirm
                    ? t("workspace.approvals.selfConfirmBtn")
                    : t("workspace.approvals.approveBtn")
                }
                rejectLabel={t("workspace.approvals.rejectBtn")}
                withdrawLabel={t("workspace.approvals.withdrawBtn")}
                commentPlaceholder={t("workspace.approvals.commentPlaceholder")}
                emptyRejectError={t("workspace.approvals.emptyRejectError")}
                tooLongError={t("workspace.approvals.tooLongError")}
                onApprove={(comment) => void handleDecision(selectedItem, true, comment)}
                onReject={(comment) => void handleDecision(selectedItem, false, comment)}
                onWithdraw={() => void handleWithdraw(selectedItem)}
                extraAction={
                  selectedItem.canExecute ? (
                    <ModernButton
                      variant="primary"
                      icon={<Play size={13} />}
                      loading={busy}
                      onPress={() => void handleExecute(selectedItem)}
                      data-testid="approval-execute-btn"
                    >
                      {selectedItem.kind === "ACTION"
                        ? t("workspace.approvals.executeBtn")
                        : t("workspace.approvals.continueBtn")}
                    </ModernButton>
                  ) : undefined
                }
              />
            </>
          )}
        </section>
      </div>

      <ApprovalDelegationDrawer
        open={delegationOpen}
        onClose={() => setDelegationOpen(false)}
        session={session}
        ontologies={ontologies}
        onChanged={() => void loadAll()}
      />
    </div>
  );
}
