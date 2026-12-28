import { CheckCircle2, Play, RefreshCw, Sparkles, XCircle } from "lucide-react";
import { useCallback, useEffect, useState } from "react";
import { useTranslation } from "react-i18next";
import {
  continueAgentWorkflowRun,
  decideAgentApproval,
  executeAgentApproval,
  listAgentApprovals,
  listAgentWorkflowRuns,
  resumeAgentWorkflowRun,
  type AgentApproval,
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
  Input,
  SegmentedControl,
  Spinner,
  useToast,
  type BadgeTone,
} from "../design-system";
import { resolveEnumLabel, translateApiError } from "../i18n/ontology";
import type { AgentWorkflowRun } from "../types";
import { MarkdownContent } from "./MarkdownContent";

interface AgentApprovalCenterProps {
  session: SessionConfig;
  /** The request or workflow run somebody followed a link to: it comes first and is marked. */
  linkedId?: string;
  onApprovalsChanged?: () => void;
}

/** A request of an agent or a workflow run that stops for a human, in the terms that human needs. */
interface Item {
  id: string;
  source: "agent" | "workflow";
  title: string;
  summary: string;
  /** What the decision is about: the arguments of the tool, or what the workflow has produced so far. */
  details: unknown;
  requester: string;
  /** The agent that started the workflow for the requester, if any. */
  startedVia?: string;
  role: string;
  status: string;
  /** What the user can do about it: decide, or go on with their own request after its approval. */
  open?: "decide" | "continue";
  /** Why it could not be carried out after its approval. */
  failure?: string;
  createdAt: string;
}

const fromAgent = (a: AgentApproval): Item => ({
  id: a.approvalId,
  source: "agent",
  title: a.title,
  summary: a.summary,
  details: a.payload,
  requester: a.requesterId,
  role: a.requiredApproverRole ?? "",
  // "Approved" alone would read as if it had been carried out.
  status: a.executionStatus === "FAILED" ? "EXECUTION_FAILED" : a.executionStatus === "WAITING_FOR_REQUESTER" ? a.executionStatus : a.status,
  open: a.status === "PENDING" ? "decide" : undefined,
  failure: a.executionError,
  createdAt: a.createdAt,
});

const fromWorkflow = (r: AgentWorkflowRun): Item => ({
  id: r.id,
  source: "workflow",
  title: [r.workflowName, r.checkpointPayload?.label].filter(Boolean).join(" / "),
  summary: String(r.checkpointPayload?.prompt ?? ""),
  details: r.checkpointPayload?.context,
  requester: r.triggeredBy ?? "",
  startedVia: r.startedVia,
  role: String(r.checkpointPayload?.approverRole ?? ""),
  status: r.status,
  open: r.status === "WAITING_APPROVAL" ? "decide" : undefined,
  failure: r.status === "FAILED" ? r.errorMessage : undefined,
  createdAt: r.startedAt,
});

/** Lists what waits for a decision or for the user themself ("pending"), or also what is settled ("all"). */
export async function listAgentItems(session: SessionConfig, scope: "pending" | "all"): Promise<Item[]> {
  const [approvals, runs, ownApprovals, ownRuns] = await Promise.all([
    listAgentApprovals(session, scope === "pending" ? "PENDING" : ""),
    listAgentWorkflowRuns(session, { status: scope === "pending" ? "WAITING_APPROVAL" : undefined, limit: 100 }),
    listAgentApprovals(session, "WAITING_FOR_REQUESTER"),
    listAgentWorkflowRuns(session, { status: "WAITING_FOR_REQUESTER", mine: true, limit: 100 }),
  ]);
  const withHumanStep = runs.filter((r) => Object.values(r.nodeStates ?? {}).some((st) => st.kind === "HUMAN_APPROVAL"));
  const waiting = [...ownApprovals.map(fromAgent), ...ownRuns.map(fromWorkflow)].map(
    (item): Item => ({ ...item, status: "WAITING_FOR_REQUESTER", open: "continue" }),
  );
  const byId = new Map([...approvals.map(fromAgent), ...withHumanStep.map(fromWorkflow), ...waiting].map((item) => [item.id, item]));
  return [...byId.values()].sort((a, b) => b.createdAt.localeCompare(a.createdAt));
}

function statusTone(item: Item): BadgeTone {
  if (item.open || item.status === "WAITING_FOR_REQUESTER") return "amber";
  if (item.status === "APPROVED" || item.status === "SUCCEEDED") return "green";
  return ["REJECTED", "FAILED", "EXECUTION_FAILED", "EXPIRED", "CANCELLED"].includes(item.status) ? "red" : "neutral";
}

/** Lists what agents and workflows of one ontology ask a human to decide, takes the decision, and lets requesters go on. */
export function AgentApprovalCenter({ session, linkedId, onApprovalsChanged }: AgentApprovalCenterProps) {
  const { t } = useTranslation();
  const { toast } = useToast();
  const [scope, setScope] = useState<"pending" | "all">("pending");
  const [items, setItems] = useState<Item[] | null>(null);
  const [linkedMissing, setLinkedMissing] = useState(false);
  const [comments, setComments] = useState<Record<string, string>>({});
  const [busy, setBusy] = useState(false);
  const [err, setErr] = useState("");

  const load = useCallback(async () => {
    setBusy(true);
    setErr("");
    try {
      const list = await listAgentItems(session, scope);
      // A request that has been decided is no longer pending, but whoever follows a link to it still wants to see it.
      const linked = linkedId
        ? (list.find((i) => i.id === linkedId) ?? (await listAgentItems(session, "all")).find((i) => i.id === linkedId))
        : undefined;
      setLinkedMissing(Boolean(linkedId) && !linked);
      setItems(linked ? [linked, ...list.filter((i) => i.id !== linkedId)] : list);
      onApprovalsChanged?.();
    } catch (e) {
      setErr(translateApiError(e, t));
      setItems((prev) => prev ?? []);
    } finally {
      setBusy(false);
    }
  }, [session, scope, linkedId, onApprovalsChanged, t]);

  useEffect(() => {
    void load();
  }, [load]);

  const decide = async (item: Item, approve: boolean) => {
    const comment = (comments[item.id] ?? "").trim();
    const runeCount = Array.from(comment).length;
    const isSelfConfirm = item.requester === session.actor;
    if (!approve && !isSelfConfirm && runeCount === 0) {
      setErr(t("agentApprovals.rejectionReasonRequired", { defaultValue: "请填写驳回原因（1–500 字）。" }));
      return;
    }
    if (runeCount > 500) {
      setErr(t("agentApprovals.commentTooLong", { defaultValue: "审批意见不能超过 500 字。" }));
      return;
    }
    setBusy(true);
    setErr("");
    try {
      let outcome: unknown;
      let reason: unknown;
      if (item.source === "agent") {
        const { execution } = await decideAgentApproval(session, item.id, approve, comment);
        outcome = execution?.approvalStatus;
        reason = execution?.error;
      } else {
        const run = await resumeAgentWorkflowRun(session, item.id, { decision: approve ? "APPROVE" : "REJECT", comment });
        outcome = run.status;
        reason = run.errorMessage;
      }
      if (!approve) toast(t("agentApprovals.rejected"), { tone: "warning" });
      else if (outcome === "FAILED") toast(t("agentApprovals.approvedButFailed"), { tone: "danger", detail: reason ? String(reason) : undefined });
      else if (outcome === "WAITING_FOR_REQUESTER") toast(t("agentApprovals.approvedAndWaiting", { requester: item.requester }), { tone: "warning" });
      else toast(t("agentApprovals.approved"), { tone: "success" });
      await load();
    } catch (e) {
      setErr(translateApiError(e, t));
    } finally {
      setBusy(false);
    }
  };

  const goOn = async (item: Item) => {
    setBusy(true);
    setErr("");
    try {
      let outcome: unknown;
      let reason: unknown;
      if (item.source === "agent") {
        const { execution } = await executeAgentApproval(session, item.id);
        outcome = execution?.approvalStatus;
        reason = execution?.error;
      } else {
        const run = await continueAgentWorkflowRun(session, item.id);
        outcome = run.status;
        reason = run.errorMessage;
      }
      if (outcome === "FAILED") toast(t("agentApprovals.continueFailed"), { tone: "danger", detail: reason ? String(reason) : undefined });
      else toast(t("agentApprovals.continued"), { tone: "success" });
      await load();
    } catch (e) {
      setErr(translateApiError(e, t));
    } finally {
      setBusy(false);
    }
  };

  return (
    <Card data-testid="agent-approval-center">
      <CardHeader
        title={t("agentApprovals.title")}
        subtitle={t("agentApprovals.subtitle")}
        action={
          <Button size="sm" icon={<RefreshCw size={13} />} onClick={() => void load()} disabled={busy}>
            {t("common.refresh")}
          </Button>
        }
      />
      <CardBody className="flex flex-col gap-3">
        <div>
          <SegmentedControl
            value={scope}
            onChange={setScope}
            options={[
              { value: "pending", label: t("agentApprovals.scopePending") },
              { value: "all", label: t("agentApprovals.scopeAll") },
            ]}
          />
        </div>
        {err && <Callout tone="danger">{err}</Callout>}
        {linkedMissing && <Callout tone="warning">{t("agentApprovals.linkedMissing", { id: linkedId })}</Callout>}
        {items === null ? (
          <div className="py-10 text-center">
            <Spinner />
          </div>
        ) : items.length === 0 ? (
          !err && <EmptyState icon={<Sparkles size={22} />} title={t("agentApprovals.empty")} />
        ) : (
          items.map((item) => {
            const ownRequest = item.role !== "" && item.requester === session.actor;
            return (
              <div
                key={item.id}
                data-testid={`agent-approval-${item.id}`}
                aria-current={item.id === linkedId || undefined}
                className="rounded-[10px] border p-4 flex flex-col gap-2.5"
                style={{
                  background: "var(--bg-surface)",
                  borderColor: item.id === linkedId ? "var(--accent)" : "var(--border-subtle)",
                }}
              >
                <div className="flex items-center gap-2 flex-wrap">
                  <Badge tone="ai">{t(`agentApprovals.source_${item.source}`)}</Badge>
                  <strong className="text-[13.5px]">{item.title}</strong>
                  <Badge tone={statusTone(item)}>{resolveEnumLabel(item.status).label}</Badge>
                  <span className="font-mono-num text-[11px]" style={{ color: "var(--text-muted)" }}>
                    {item.id}
                  </span>
                </div>
                <div className="text-[12px]" style={{ color: "var(--text-muted)" }}>
                  {t("notifications.requesterLabel")}: <strong>{item.requester || "—"}</strong> ·{" "}
                  {new Date(item.createdAt).toLocaleString()}
                  {item.role && ` · ${t("agentApprovals.approverRole", { role: item.role })}`}
                </div>
                {item.summary && <MarkdownContent content={item.summary} className="text-[12.5px]" />}
                {item.details != null && (
                  <pre
                    className="m-0 max-h-[260px] overflow-auto rounded-[8px] p-2 font-mono text-[11px]"
                    style={{ background: "var(--bg-surface-muted)", color: "var(--text-secondary)" }}
                  >
                    {JSON.stringify(item.details, null, 2)}
                  </pre>
                )}
                {item.failure && <Callout tone="danger">{item.failure}</Callout>}
                {item.open === "continue" && (
                  <div className="flex flex-wrap items-center justify-between gap-2">
                    <div className="min-w-[200px] flex-1 text-[12px]" style={{ color: "var(--text-secondary)" }}>
                      <div>{t("agentApprovals.waitsForYou")}</div>
                      {item.startedVia && <div>{t("agentApprovals.startedVia", { agent: item.startedVia })}</div>}
                    </div>
                    <Button size="sm" variant="primary" icon={<Play size={13} />} disabled={busy} onClick={() => void goOn(item)}>
                      {t("agentApprovals.continue")}
                    </Button>
                  </div>
                )}
                {item.open === "decide" && (
                  <div className="flex flex-wrap items-center gap-2">
                    {ownRequest && (
                      <span className="text-[12px]" style={{ color: "var(--text-muted)" }}>
                        {t("agentApprovals.ownRequest")}
                      </span>
                    )}
                    <div className="min-w-[200px] flex-1">
                      <Input
                        value={comments[item.id] ?? ""}
                        onChange={(e) => setComments((prev) => ({ ...prev, [item.id]: e.target.value }))}
                        placeholder={t("agentApprovals.commentPlaceholder")}
                      />
                    </div>
                    {!ownRequest && (
                      <Button size="sm" variant="primary" icon={<CheckCircle2 size={13} />} disabled={busy} onClick={() => void decide(item, true)}>
                        {t("agent.approvalApproveShort")}
                      </Button>
                    )}
                    <Button size="sm" variant="danger" icon={<XCircle size={13} />} disabled={busy} onClick={() => void decide(item, false)}>
                      {ownRequest ? t("agentApprovals.withdraw") : t("agent.approvalReject")}
                    </Button>
                  </div>
                )}
              </div>
            );
          })
        )}
      </CardBody>
    </Card>
  );
}
