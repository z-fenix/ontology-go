import { CalendarClock, CheckCircle2, Clock, Plus, RefreshCw, ShieldCheck, Trash2, UserCheck, XCircle } from "lucide-react";
import { useCallback, useEffect, useState } from "react";
import { useTranslation } from "react-i18next";
import {
  approveActionRequest,
  createApprovalDelegation,
  executeApprovedRequest,
  getActionApproval,
  listActionApprovals,
  listApprovalDelegations,
  rejectActionRequest,
  revokeApprovalDelegation,
  type SessionConfig,
} from "../api";
import { Badge, Button, Callout, Card, CardBody, CardHeader, EmptyState, FieldLabel, Input, SegmentedControl, useToast, type BadgeTone } from "../design-system";
import { getCurrentLocale } from "../i18n";
import { translateApiError } from "../i18n/ontology";
import type { ApprovalDelegation, ApprovalRequest } from "../types";

interface ActionApprovalCenterProps {
  session: SessionConfig;
  /** The request somebody followed a link to: it comes first and is marked. */
  linkedId?: string;
  onApprovalsChanged?: () => void;
}

function approvalTone(status: string): BadgeTone {
  switch (status) {
    case "PENDING_APPROVAL":
      return "amber";
    case "APPLIED":
    case "APPROVED":
      return "green";
    case "REJECTED":
    case "CONFLICT":
    case "FAILED":
    case "EXPIRED":
      return "red";
    default:
      return "neutral";
  }
}

export function ActionApprovalCenter({ session, linkedId, onApprovalsChanged }: ActionApprovalCenterProps) {
  const { t } = useTranslation();
  const isEn = getCurrentLocale() === "en-US";
  const { toast } = useToast();
  const [statusFilter, setStatusFilter] = useState<string>("");
  const [items, setItems] = useState<ApprovalRequest[]>([]);
  const [commentById, setCommentById] = useState<Record<string, string>>({});
  const [busy, setBusy] = useState(false);
  /** What went wrong, and with which request; without one it concerns the list. */
  const [err, setErr] = useState<{ id?: string; text: string } | null>(null);
  const [showDelegations, setShowDelegations] = useState(false);
  const [delegations, setDelegations] = useState<ApprovalDelegation[]>([]);
  const [delBusy, setDelBusy] = useState(false);
  const [delErr, setDelErr] = useState("");
  const [delegateId, setDelegateId] = useState("");
  const [delOntologies, setDelOntologies] = useState("");
  const [delActions, setDelActions] = useState("");
  const [delStartsAt, setDelStartsAt] = useState(() => new Date().toISOString().slice(0, 16));
  const [delEndsAt, setDelEndsAt] = useState(() => new Date(Date.now() + 7 * 86400_000).toISOString().slice(0, 16));
  const [delReason, setDelReason] = useState("");

  const loadDelegations = useCallback(async () => {
    setDelBusy(true);
    setDelErr("");
    try {
      const list = await listApprovalDelegations(session);
      setDelegations(list);
    } catch (e) {
      setDelErr(translateApiError(e, t));
    } finally {
      setDelBusy(false);
    }
  }, [session, t]);

  useEffect(() => {
    if (showDelegations) void loadDelegations();
  }, [showDelegations, loadDelegations]);

  const handleCreateDelegation = async () => {
    const cleanDelegate = delegateId.trim();
    if (!cleanDelegate) return;
    setDelBusy(true);
    setDelErr("");
    try {
      const splitCSV = (raw: string) =>
        raw
          .split(",")
          .map((s) => s.trim())
          .filter(Boolean);
      await createApprovalDelegation(session, {
        delegateId: cleanDelegate,
        ontologies: splitCSV(delOntologies),
        actionTypes: splitCSV(delActions),
        startsAt: delStartsAt ? new Date(delStartsAt).toISOString() : undefined,
        endsAt: new Date(delEndsAt).toISOString(),
        reason: delReason.trim(),
      });
      setDelegateId("");
      setDelOntologies("");
      setDelActions("");
      setDelReason("");
      toast(t("approvalDelegation.toastCreated"), { tone: "success" });
      await loadDelegations();
    } catch (e) {
      setDelErr(translateApiError(e, t));
    } finally {
      setDelBusy(false);
    }
  };

  const handleRevokeDelegation = async (id: string) => {
    setDelBusy(true);
    setDelErr("");
    try {
      await revokeApprovalDelegation(session, id);
      toast(t("approvalDelegation.toastRevoked"), { tone: "warning" });
      await loadDelegations();
    } catch (e) {
      setDelErr(translateApiError(e, t));
    } finally {
      setDelBusy(false);
    }
  };

  const load = useCallback(async () => {
    setBusy(true);
    setErr(null);
    try {
      const list = await listActionApprovals(session, statusFilter || undefined);
      setItems(list);
      onApprovalsChanged?.();
      if (linkedId && !statusFilter) {
        const linked = list.find((r) => r.id === linkedId) ?? (await getActionApproval(session, linkedId).catch(() => null));
        if (linked) setItems([linked, ...list.filter((r) => r.id !== linkedId)]);
        else {
          setErr({
            text: isEn
              ? `The approval ${linkedId} that the link points to could not be opened: it may not exist, or you may not be allowed to see it.`
              : `无法打开链接指向的审批单 ${linkedId}：它可能不存在，或者您无权查看。`,
          });
        }
      }
    } catch (e) {
      setErr({ text: translateApiError(e, t) });
    } finally {
      setBusy(false);
    }
  }, [session, linkedId, statusFilter, onApprovalsChanged, isEn, t]);

  useEffect(() => {
    void load();
  }, [load]);

  const handleDecision = async (id: string, decision: "APPROVE" | "REJECT") => {
    const comment = (commentById[id] || "").trim();
    const runeCount = Array.from(comment).length;
    if (decision === "REJECT" && runeCount === 0) {
      setErr({
        id,
        text: isEn ? "Please enter a rejection reason before rejecting." : "驳回他人申请前请填写驳回原因。",
      });
      return;
    }
    if (runeCount > 500) {
      setErr({
        id,
        text: isEn ? "Comment cannot exceed 500 characters." : "审批意见不能超过 500 字。",
      });
      return;
    }
    setBusy(true);
    setErr(null);
    try {
      if (decision === "APPROVE") {
        const res = await approveActionRequest(session, id, comment);
        toast(
          res.request.status === "APPLIED"
            ? isEn
              ? "Final approval passed — Action executed & committed"
              : "终审通过 — 动作已自动复核并落盘执行"
            : res.applyResult?.status === "SCHEDULED" && res.applyResult.scheduledAt
            ? t("actionApprovals.approvedForLater", { time: new Date(res.applyResult.scheduledAt).toLocaleString(getCurrentLocale()) })
            : res.request.status === "APPROVED"
            ? isEn
              ? "Approved — runs once the requester signs in and executes it"
              : "终审通过 — 等待发起人登录后执行"
            : isEn
              ? `Approved — advanced to stage ${res.request.currentStage + 1}`
              : `审批通过 — 已流转至第 ${res.request.currentStage + 1} 阶段`,
          { tone: "success" },
        );
      } else {
        await rejectActionRequest(session, id, comment);
        toast(isEn ? "Approval request rejected" : "已驳回审批单", { tone: "warning" });
      }
      await load();
    } catch (e) {
      await load(); // an approval that could not be carried out changed the request all the same
      setErr({ id, text: translateApiError(e, t) });
    } finally {
      setBusy(false);
    }
  };

  const handleExecute = async (id: string) => {
    setBusy(true);
    setErr(null);
    try {
      await executeApprovedRequest(session, id);
      toast(isEn ? "Action executed & committed" : "动作已执行", { tone: "success" });
      await load();
    } catch (e) {
      await load();
      setErr({ id, text: translateApiError(e, t) });
    } finally {
      setBusy(false);
    }
  };

  const whyNot = (req: ApprovalRequest) => {
    switch (req.cannotDecideCode) {
      case "SELF_APPROVAL_FORBIDDEN":
        return t("actionApprovals.ownRequest");
      case "ALREADY_DECIDED":
        return t("actionApprovals.alreadyDecided");
      case "APPROVAL_FORBIDDEN": {
        const stage = req.stages[req.currentStage];
        const approvers = [...(stage?.approverGroups ?? []), ...(stage?.approverUsers ?? []), stage?.approverRelation]
          .filter(Boolean)
          .join(isEn ? ", " : "、");
        return t("actionApprovals.otherApprovers", { approvers });
      }
      default:
        return t("actionApprovals.undetermined");
    }
  };

  return (
    <div className="space-y-4">
    <Card>
      <CardHeader
        title={isEn ? "Action Approval Center" : "常规动作多级审批中心"}
        subtitle={
          isEn
            ? "Multi-stage approval queues with optimistic baseline version locking before commit"
            : "命中审批条件的动作请求会在此挂起，多阶段会签通过后自动执行基线版本乐观锁复核与写回"
        }
        action={
          <div className="flex items-center gap-2">
            <Button
              size="sm"
              variant={showDelegations ? "primary" : "default"}
              icon={<CalendarClock size={13} />}
              onClick={() => setShowDelegations((v) => !v)}
              data-testid="approval-delegations-toggle-btn"
            >
              {t("approvalDelegation.btnToggle")}
            </Button>
            <Button size="sm" variant="default" icon={<RefreshCw size={13} />} onClick={() => void load()} disabled={busy}>
              {isEn ? "Refresh" : "刷新"}
            </Button>
          </div>
        }
      />
      <CardBody className="space-y-3">
        <div className="flex flex-wrap items-center justify-between gap-2">
          <SegmentedControl
            value={statusFilter}
            onChange={setStatusFilter}
            options={[
              { value: "", label: isEn ? "All" : "全部" },
              { value: "PENDING_APPROVAL", label: isEn ? "Pending" : "待审批" },
              { value: "APPLIED", label: isEn ? "Applied" : "已执行" },
              { value: "REJECTED", label: isEn ? "Rejected" : "已驳回" },
            ]}
          />
          <span className="text-xs text-slate-500">
            {isEn ? `${items.length} request(s)` : `共 ${items.length} 条审批单`}
          </span>
        </div>
        {err && !items.some((r) => r.id === err.id) && <Callout tone="danger">{err.text}</Callout>}
        {items.length === 0 ? (
          <EmptyState
            title={isEn ? "No action approval requests" : "当前暂无动作审批单"}
            description={
              isEn
                ? "Submit an action matching its approval.when condition (for example expediteSupplyOrder with riskScore <= 10)."
                : "执行命中 approval.when 条件的动作（例如供应链加急订单 riskScore <= 10）将在此生成多级审批单。"
            }
          />
        ) : (
          items.map((req) => {
            const requester = req.actor?.ID || req.actor?.id || "—";
            return (
              <div
                key={req.id}
                aria-current={req.id === linkedId || undefined}
                className={`rounded-lg border bg-white p-4 dark:bg-slate-900/50 ${
                  req.id === linkedId ? "border-blue-400 ring-1 ring-blue-400" : "border-slate-200 dark:border-slate-700"
                }`}
              >
                <div className="flex flex-wrap items-start justify-between gap-2">
                  <div>
                    <div className="flex flex-wrap items-center gap-2">
                      <ShieldCheck size={15} className="text-blue-600" />
                      <span className="font-mono text-sm font-semibold text-slate-900 dark:text-slate-100">{req.actionType}</span>
                      <Badge tone={approvalTone(req.status)}>{req.status}</Badge>
                      <span className="font-mono text-xs text-slate-400">{req.id}</span>
                    </div>
                    <p className="mt-1 text-xs text-slate-500">
                      {isEn ? "Submitted by" : "发起人"}: <strong className="text-slate-700 dark:text-slate-200">{requester}</strong> ·{" "}
                      {new Date(req.createdAt).toLocaleString()}
                      {req.appliedActionRid && (
                        <>
                          {" "}
                          · ActionRID: <span className="font-mono">{req.appliedActionRid}</span>
                        </>
                      )}
                    </p>
                  </div>
                  {req.expiresAt && req.status === "PENDING_APPROVAL" && (
                    <span className="inline-flex items-center gap-1 rounded bg-amber-50 px-2 py-0.5 text-xs text-amber-700 dark:bg-amber-950/50 dark:text-amber-300">
                      <Clock size={12} />
                      {isEn ? "Due" : "截止"}: {new Date(req.expiresAt).toLocaleTimeString()}
                    </span>
                  )}
                </div>

                {/* Multi-stage progress bar */}
                <div className="mt-3 flex flex-wrap items-center gap-2">
                  {req.stages.map((st, idx) => {
                    const done = req.status === "APPLIED" || req.status === "APPROVED" || idx < req.currentStage;
                    const current = req.status === "PENDING_APPROVAL" && idx === req.currentStage;
                    return (
                      <div
                        key={st.name}
                        className={`rounded-md border px-2.5 py-1 text-xs ${
                          done
                            ? "border-emerald-200 bg-emerald-50 text-emerald-800 dark:border-emerald-800 dark:bg-emerald-950/40 dark:text-emerald-300"
                            : current
                              ? "border-blue-300 bg-blue-50 font-medium text-blue-800 dark:border-blue-700 dark:bg-blue-950/40 dark:text-blue-200"
                              : "border-slate-200 bg-slate-50 text-slate-500 dark:border-slate-700 dark:bg-slate-800/50"
                        }`}
                      >
                        {idx + 1}. {st.displayName || st.name} ({st.mode || "ANY"} ·{" "}
                        {[
                          ...(st.approverGroups ?? []),
                          ...(st.approverUsers ?? []),
                          st.approverRelation,
                          st.approverFromProperty ? `${t("approvalDelegation.dynamicApproverLabel")}: ${st.approverFromProperty}` : "",
                        ]
                          .filter(Boolean)
                          .join(isEn ? ", " : "、")}
                        )
                      </div>
                    );
                  })}
                </div>

                {/* Parameters preview */}
                <pre className="mt-2.5 overflow-x-auto rounded bg-slate-50 p-2 font-mono text-[11px] text-slate-700 dark:bg-slate-800/70 dark:text-slate-300">
                  {JSON.stringify(req.parameters, null, 2)}
                </pre>

                {req.errorMessage && (
                  <Callout tone={req.status === "APPROVED" ? "warning" : "danger"} className="mt-2">
                    {req.errorMessage}
                  </Callout>
                )}

                {req.decisions.length > 0 && (
                  <div className="mt-2 space-y-1 text-xs text-slate-600 dark:text-slate-300">
                    {req.decisions.map((d, i) => (
                      <div key={d.id ?? i} className="flex flex-wrap items-center gap-2">
                        <Badge tone={d.decision === "APPROVE" ? "green" : d.decision === "REJECT" ? "red" : "amber"}>
                          {d.decision}
                        </Badge>
                        <span className="font-mono">{d.approverId}</span>
                        {d.delegatedFrom && (
                          <Badge tone="blue" data-testid="approval-delegated-from-badge">
                            <UserCheck size={11} className="mr-1 inline" />
                            {t("approvalDelegation.delegatedFromBadge", { user: d.delegatedFrom })}
                          </Badge>
                        )}
                        <span>(S{d.stageIndex + 1})</span>
                        {d.comment && <span className="text-slate-500">— {d.comment}</span>}
                      </div>
                    ))}
                  </div>
                )}

                {err?.id === req.id && (
                  <div role="alert" className="mt-2">
                    <Callout tone="danger">{err.text}</Callout>
                  </div>
                )}

                {req.canExecute && (
                  <div className="mt-3">
                    <Button
                      size="sm"
                      variant="primary"
                      icon={<CheckCircle2 size={13} />}
                      onClick={() => void handleExecute(req.id)}
                      disabled={busy}
                    >
                      {isEn ? "Execute" : "执行"}
                    </Button>
                  </div>
                )}

                {req.status === "PENDING_APPROVAL" && !req.canDecide && <p className="mt-3 text-xs text-slate-500">{whyNot(req)}</p>}

                {req.status === "PENDING_APPROVAL" && req.canDecide && (
                  <div className="mt-3 flex flex-wrap items-center gap-2">
                    <div className="min-w-[200px] flex-1">
                      <Input
                        value={commentById[req.id] || ""}
                        onChange={(e) => setCommentById((prev) => ({ ...prev, [req.id]: e.target.value }))}
                        placeholder={isEn ? "Approval comment (optional)..." : "审批意见（可选）..."}
                      />
                    </div>
                    <Button
                      size="sm"
                      variant="primary"
                      icon={<CheckCircle2 size={13} />}
                      onClick={() => void handleDecision(req.id, "APPROVE")}
                      disabled={busy}
                    >
                      {isEn ? "Approve" : "同意"}
                    </Button>
                    <Button
                      size="sm"
                      variant="danger"
                      icon={<XCircle size={13} />}
                      onClick={() => void handleDecision(req.id, "REJECT")}
                      disabled={busy}
                    >
                      {isEn ? "Reject" : "驳回"}
                    </Button>
                  </div>
                )}
              </div>
            );
          })
        )}
      </CardBody>
    </Card>

    {showDelegations && (
      <Card data-testid="approval-delegations-panel">
        <CardHeader
          title={
            <>
              <CalendarClock size={14} style={{ color: "var(--accent)" }} />
              {t("approvalDelegation.panelTitle")}
            </>
          }
          subtitle={t("approvalDelegation.panelSubtitle")}
          action={
            <Button size="xs" icon={<RefreshCw size={11} />} onClick={() => void loadDelegations()} disabled={delBusy}>
              {isEn ? "Refresh" : "刷新"}
            </Button>
          }
        />
        <CardBody className="space-y-4">
          <div className="grid grid-cols-[repeat(auto-fit,minmax(210px,1fr))] gap-3">
            <div>
              <FieldLabel required>{t("approvalDelegation.delegateIdLabel")}</FieldLabel>
              <Input
                className="w-full"
                value={delegateId}
                onChange={(e) => setDelegateId(e.target.value)}
                placeholder={t("approvalDelegation.delegateIdPlaceholder")}
              />
            </div>
            <div>
              <FieldLabel>{t("approvalDelegation.startsAtLabel")}</FieldLabel>
              <Input
                type="datetime-local"
                className="w-full"
                value={delStartsAt}
                onChange={(e) => setDelStartsAt(e.target.value)}
              />
            </div>
            <div>
              <FieldLabel required>{t("approvalDelegation.endsAtLabel")}</FieldLabel>
              <Input
                type="datetime-local"
                className="w-full"
                value={delEndsAt}
                onChange={(e) => setDelEndsAt(e.target.value)}
              />
            </div>
            <div>
              <FieldLabel>{t("approvalDelegation.ontologiesLabel")}</FieldLabel>
              <Input
                className="w-full"
                value={delOntologies}
                onChange={(e) => setDelOntologies(e.target.value)}
                placeholder={session.ontology}
              />
            </div>
            <div>
              <FieldLabel>{t("approvalDelegation.actionTypesLabel")}</FieldLabel>
              <Input
                className="w-full"
                value={delActions}
                onChange={(e) => setDelActions(e.target.value)}
              />
            </div>
            <div>
              <FieldLabel>{t("approvalDelegation.reasonLabel")}</FieldLabel>
              <Input
                className="w-full"
                value={delReason}
                onChange={(e) => setDelReason(e.target.value)}
                placeholder={t("approvalDelegation.reasonPlaceholder")}
              />
            </div>
          </div>

          <div className="flex justify-end">
            <Button
              size="sm"
              variant="primary"
              icon={<Plus size={13} />}
              disabled={delBusy || !delegateId.trim() || !delEndsAt}
              onClick={() => void handleCreateDelegation()}
              data-testid="create-delegation-submit-btn"
            >
              {t("approvalDelegation.submitBtn")}
            </Button>
          </div>

          {delErr && <Callout tone="danger">{delErr}</Callout>}

          {delegations.length === 0 ? (
            <EmptyState title={t("approvalDelegation.emptyList")} />
          ) : (
            <div className="space-y-2">
              {delegations.map((d) => (
                <div
                  key={d.id}
                  className="flex flex-wrap items-center justify-between gap-2 rounded-lg border p-3 text-xs"
                  style={{ borderColor: "var(--border-subtle)", background: "var(--bg-surface-muted)" }}
                >
                  <div className="flex flex-wrap items-center gap-2">
                    <Badge tone={d.status === "ACTIVE" ? "green" : "neutral"}>
                      {d.status === "ACTIVE" ? t("approvalDelegation.statusActive") : t("approvalDelegation.statusRevoked")}
                    </Badge>
                    <span className="font-mono font-semibold">{d.delegatorId}</span>
                    <span>→</span>
                    <span className="font-mono font-semibold">{d.delegateId}</span>
                    <span style={{ color: "var(--text-muted)" }}>
                      {new Date(d.startsAt).toLocaleString()} – {new Date(d.endsAt).toLocaleString()}
                    </span>
                    <Badge tone="neutral">
                      {(d.ontologies?.length ?? 0) > 0 ? d.ontologies!.join(", ") : t("approvalDelegation.scopeAll")}
                    </Badge>
                    {d.reason && <span style={{ color: "var(--text-secondary)" }}>· {d.reason}</span>}
                  </div>
                  {d.status === "ACTIVE" && (
                    <Button
                      size="xs"
                      variant="danger"
                      icon={<Trash2 size={11} />}
                      disabled={delBusy}
                      onClick={() => void handleRevokeDelegation(d.id)}
                    >
                      {t("approvalDelegation.revokeBtn")}
                    </Button>
                  )}
                </div>
              ))}
            </div>
          )}
        </CardBody>
      </Card>
    )}
    </div>
  );
}
