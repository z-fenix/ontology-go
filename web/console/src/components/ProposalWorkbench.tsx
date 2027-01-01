import {
  AlertTriangle,
  CheckCircle2,
  Eye,
  GitBranch,
  GitMerge,
  GitPullRequest,
  MessageSquare,
  Plus,
  RefreshCw,
  Send,
  ShieldAlert,
  XCircle,
} from "lucide-react";
import type { TFunction } from "i18next";
import { useCallback, useEffect, useMemo, useState } from "react";
import { useTranslation } from "react-i18next";
import {
  addProposalComment,
  ApiError,
  closeProposal,
  createProposal,
  dismissProposalReview,
  getProposalDetail,
  listProposals,
  mergeProposal,
  previewOntologyMigrations,
  promoteProposalIceberg,
  resolveProposalComment,
  reviewProposal,
  submitProposal,
  syncBranchFromMain,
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
  Modal,
  SegmentedControl,
  Spinner,
  Textarea,
  useToast,
  type BadgeTone,
} from "../design-system";
import { translateApiError } from "../i18n/ontology";
import type {
  BranchRecord,
  ChangeProposal,
  CommentAnchorKind,
  MergeConflict,
  MigrationPreviewResult,
  PersistedAssetBreakage,
  ProposalCheck,
  ProposalDetail,
  ReviewDecision,
} from "../types";
import { ConflictResolverModal } from "./ConflictResolverModal";

export interface ProposalWorkbenchProps {
  session: SessionConfig;
  branches: BranchRecord[];
  defaultCreateBranch?: string;
  autoOpenCreateSignal?: number;
  onMerged?: () => void;
  onProposalsChanged?: () => void;
}

function proposalStatusTone(status: string): BadgeTone {
  switch (status) {
    case "APPROVED":
    case "MERGED":
      return "green";
    case "IN_REVIEW":
      return "blue";
    case "CHANGES_REQUESTED":
      return "amber";
    case "CLOSED":
      return "neutral";
    default:
      return "neutral";
  }
}

function checkStatusTone(status: string): BadgeTone {
  if (status === "PASS") return "green";
  if (status === "WARN") return "amber";
  return "red";
}

function decisionTone(decision: string): BadgeTone {
  if (decision === "APPROVE") return "green";
  if (decision === "REQUEST_CHANGES") return "amber";
  return "blue";
}

function changeKindTone(kind: string): BadgeTone {
  if (kind === "ADDED") return "green";
  if (kind === "DELETED") return "red";
  return "blue";
}

function formatCheckSummary(ck: ProposalCheck, t: TFunction): string {
  const details = (ck.details ?? {}) as Record<string, unknown>;
  switch (ck.name) {
    case "compile_diagnostics": {
      if (ck.status === "PASS") return t("governance.checkSummary.compilePass");
      const m = ck.summary.match(/(\d+)\s+compiler error.*?(\d+)\s+warning/i);
      return t("governance.checkSummary.compileFail", {
        errors: Number(details.errors ?? (m ? m[1] : 1)),
        warnings: Number(details.warnings ?? (m ? m[2] : 0)),
      });
    }
    case "merge_conflicts": {
      if (ck.status === "PASS") return t("governance.checkSummary.conflictsPass");
      return t("governance.checkSummary.conflictsFail", {
        files: Number(details.count ?? 0),
        assets: Number(details.crossAssetCount ?? 0),
      });
    }
    case "blast_radius": {
      const rawRisk = String(details.riskLevel ?? "LOW").toUpperCase();
      const risk = t(`governance.risk.${rawRisk}`, { defaultValue: rawRisk });
      return ck.status === "PASS"
        ? t("governance.checkSummary.blastPass", { risk })
        : t("governance.checkSummary.blastWarn", { risk });
    }
    case "sdk_consumer_compatibility": {
      const total = Number(details.totalApps ?? 0);
      const impacted = Number(details.impactedCount ?? 0);
      return impacted === 0
        ? t("governance.checkSummary.sdkCompatPass", { total })
        : t("governance.checkSummary.sdkCompatFail", { impacted, total });
    }
    case "cross_ontology_consumers": {
      const total = Number(details.totalConsumers ?? 0);
      const impacted = Number(details.impactedCount ?? 0);
      if (total === 0) return t("governance.checkSummary.federationNone");
      return impacted === 0
        ? t("governance.checkSummary.federationPass", { total })
        : t("governance.checkSummary.federationFail", { impacted, total });
    }
    case "active_usage_sunset": {
      const days = Number(details.lookbackDays ?? 14);
      const count = Number(details.violationCount ?? 0);
      if (count === 0 || ck.status === "PASS") {
        return t("governance.checkSummary.activeUsageSunsetPass", { days });
      }
      if (ck.status === "FAIL") {
        return t("governance.checkSummary.activeUsageSunsetFail", { count, days });
      }
      return t("governance.checkSummary.activeUsageSunsetWarn", { count, days });
    }
    case "aip_eval_regression": {
      const mode = String(details.mode ?? "replay");
      if (details.skipped || mode === "off") return t("governance.checkSummary.evalGateOff");
      const errCode = String(details.errorCode ?? "");
      if (errCode === "LLM_PROVIDER_NOT_CONFIGURED") {
        return t("governance.checkSummary.evalGateProviderMissing");
      }
      if (errCode === "AGENT_EVAL_UNAVAILABLE") {
        return t("governance.checkSummary.evalGateUnavailable");
      }
      const matched = Number(details.matchedSuites ?? 0);
      if (matched === 0) return t("governance.checkSummary.evalGateNoTargets");
      const passRate = Math.round(Number(details.passRate ?? 0) * 100);
      const score = Number(details.avgScore ?? 0).toFixed(2);
      const failed = Number(details.failedSuites ?? 0);
      if (failed > 0 || ck.status === "FAIL") {
        return t("governance.checkSummary.evalGateFail", { failed: Math.max(failed, 1), total: matched, mode, passRate, score });
      }
      return t("governance.checkSummary.evalGatePass", { count: matched, mode, passRate, score });
    }
    case "function_contract_tests": {
      const mode = String(details.mode ?? "WARN").toUpperCase();
      if (mode === "OFF") return t("governance.checkSummary.functionTestsOff");
      const total = Number(details.total ?? 0);
      if (total === 0) return t("governance.checkSummary.functionTestsNone");
      const passed = Number(details.passed ?? 0);
      const failed = Number(details.failed ?? 0);
      if (failed > 0) {
        return ck.status === "FAIL"
          ? t("governance.checkSummary.functionTestsFail", { failed, total })
          : t("governance.checkSummary.functionTestsWarn", { failed, total });
      }
      return t("governance.checkSummary.functionTestsPass", { passed, total, mode });
    }
    case "persisted_asset_compatibility": {
      const mode = String(details.mode ?? "WARN").toUpperCase();
      if (mode === "OFF") return t("governance.checkSummary.persistedAssetOff");
      const brokenCount = Number(details.brokenCount ?? 0);
      if (brokenCount === 0 || ck.status === "PASS") {
        return t("governance.checkSummary.persistedAssetPass");
      }
      return ck.status === "FAIL"
        ? t("governance.checkSummary.persistedAssetFail", { count: brokenCount })
        : t("governance.checkSummary.persistedAssetWarn", { count: brokenCount });
    }
    case "approvals": {
      const cr = Number(details.changeRequests ?? 0);
      if (cr > 0) return t("governance.checkSummary.approvalsChangesRequested", { count: cr });
      const current = Number(details.approvals ?? 0);
      const required = Number(details.required ?? 0);
      return ck.status === "PASS"
        ? t("governance.checkSummary.approvalsPass", { current, required })
        : t("governance.checkSummary.approvalsPending", { current, required });
    }
    default:
      return ck.summary;
  }
}

export function ProposalWorkbench({
  session,
  branches,
  defaultCreateBranch = "",
  autoOpenCreateSignal = 0,
  onMerged,
  onProposalsChanged,
}: ProposalWorkbenchProps) {
  const { t } = useTranslation();
  const { toast } = useToast();

  const [filter, setFilter] = useState<"ALL" | "ACTIVE" | "MERGED" | "CLOSED">("ALL");
  const [proposals, setProposals] = useState<ChangeProposal[]>([]);
  const [listLoading, setListLoading] = useState(false);
  const [selectedId, setSelectedId] = useState<string>("");
  const [detail, setDetail] = useState<ProposalDetail | null>(null);
  const [detailLoading, setDetailLoading] = useState(false);
  const [busyAction, setBusyAction] = useState<string>("");

  // Create modal
  const openBranches = useMemo(() => branches.filter((b) => b.status === "OPEN"), [branches]);
  const [createOpen, setCreateOpen] = useState(false);
  const [createBranch, setCreateBranch] = useState("");
  const [createTitle, setCreateTitle] = useState("");
  const [createDesc, setCreateDesc] = useState("");
  const [createSubmit, setCreateSubmit] = useState(true);
  const [createPromoteIceberg, setCreatePromoteIceberg] = useState(false);

  // Review & comment inputs
  const [reviewBody, setReviewBody] = useState("");
  const [commentAnchor, setCommentAnchor] = useState<CommentAnchorKind>("GENERAL");
  const [commentFilePath, setCommentFilePath] = useState("");
  const [commentLine, setCommentLine] = useState("");
  const [commentAssetRef, setCommentAssetRef] = useState("");
  const [commentBody, setCommentBody] = useState("");
  const [replyTo, setReplyTo] = useState<{ id: string; author: string } | null>(null);

  // Breaking-change acknowledgement modal & partial warnings
  const [breakingModalOpen, setBreakingModalOpen] = useState(false);
  const [breakingAckChecked, setBreakingAckChecked] = useState(false);
  const [breakingJustification, setBreakingJustification] = useState("");
  const [partialWarnings, setPartialWarnings] = useState<string[]>([]);
  const [migrationPreview, setMigrationPreview] = useState<MigrationPreviewResult | null>(null);

  // Conflict resolver modal
  const [conflictState, setConflictState] = useState<{
    branch: string;
    mainVersion: number;
    conflicts: MergeConflict[];
  } | null>(null);

  const loadList = useCallback(async () => {
    setListLoading(true);
    try {
      const list = await listProposals(session);
      setProposals(list);
      setSelectedId((prev) => {
        if (prev && list.some((p) => p.id === prev)) return prev;
        return list[0]?.id ?? "";
      });
    } catch (e) {
      toast(translateApiError(e, t), { tone: "danger" });
    } finally {
      setListLoading(false);
    }
  }, [session, toast, t]);

  useEffect(() => {
    void loadList();
  }, [loadList]);

  const loadDetail = useCallback(
    async (id: string) => {
      if (!id) {
        setDetail(null);
        return;
      }
      setDetailLoading(true);
      try {
        const d = await getProposalDetail(session, id);
        setDetail(d);
      } catch (e) {
        toast(translateApiError(e, t), { tone: "danger" });
      } finally {
        setDetailLoading(false);
      }
    },
    [session, toast, t],
  );

  useEffect(() => {
    setPartialWarnings([]);
    setMigrationPreview(null);
    void loadDetail(selectedId);
  }, [selectedId, loadDetail]);

  useEffect(() => {
    if (autoOpenCreateSignal > 0) {
      setCreateBranch(defaultCreateBranch || openBranches[0]?.name || "");
      setCreateTitle("");
      setCreateDesc("");
      setCreateSubmit(true);
      setCreatePromoteIceberg(false);
      setCreateOpen(true);
    }
  }, [autoOpenCreateSignal, defaultCreateBranch, openBranches]);

  const visibleProposals = useMemo(() => {
    return proposals.filter((p) => {
      if (filter === "ACTIVE") {
        return p.status === "DRAFT" || p.status === "IN_REVIEW" || p.status === "CHANGES_REQUESTED" || p.status === "APPROVED";
      }
      if (filter === "MERGED") return p.status === "MERGED";
      if (filter === "CLOSED") return p.status === "CLOSED";
      return true;
    });
  }, [proposals, filter]);

  const handleCreateProposal = async () => {
    const branch = createBranch.trim();
    const title = createTitle.trim();
    if (!branch || !title) return;
    setBusyAction("create");
    try {
      const created = await createProposal(session, {
        title,
        description: createDesc.trim(),
        sourceBranch: branch,
        submitImmediately: createSubmit,
        promoteIcebergBranches: createPromoteIceberg,
      });
      toast(t("governance.proposalCreatedToast", { number: created.number }), { tone: "success" });
      setCreateOpen(false);
      await loadList();
      setSelectedId(created.id);
      onProposalsChanged?.();
    } catch (e) {
      toast(translateApiError(e, t), { tone: "danger" });
    } finally {
      setBusyAction("");
    }
  };

  const handleSubmitProposal = async () => {
    if (!detail) return;
    setBusyAction("submit");
    try {
      await submitProposal(session, detail.proposal.id);
      toast(t("governance.proposalSubmittedToast"), { tone: "success" });
      await Promise.all([loadList(), loadDetail(detail.proposal.id)]);
      onProposalsChanged?.();
    } catch (e) {
      toast(translateApiError(e, t), { tone: "danger" });
    } finally {
      setBusyAction("");
    }
  };

  const handleSyncMain = async () => {
    if (!detail) return;
    setBusyAction("sync");
    try {
      const res = await syncBranchFromMain(session, detail.proposal.sourceBranch);
      if (res.conflicts && res.conflicts.length > 0) {
        toast(t("governance.toastSyncConflicts", { count: res.conflicts.length }), { tone: "warning" });
        setConflictState({
          branch: detail.proposal.sourceBranch,
          mainVersion: res.mainVersion,
          conflicts: res.conflicts,
        });
      } else if (res.alreadyUpToDate) {
        toast(t("governance.toastSyncUpToDate", { branch: detail.proposal.sourceBranch, version: res.mainVersion }), {
          tone: "info",
        });
      } else {
        toast(
          t("governance.toastSyncSuccess", {
            branch: detail.proposal.sourceBranch,
            version: res.mainVersion,
            head: res.headVersion,
          }),
          { tone: "success" },
        );
        await loadDetail(detail.proposal.id);
      }
    } catch (e) {
      toast(translateApiError(e, t), { tone: "danger" });
    } finally {
      setBusyAction("");
    }
  };

  const handleReview = async (decision: ReviewDecision) => {
    if (!detail) return;
    setBusyAction(`review-${decision}`);
    try {
      const updated = await reviewProposal(session, detail.proposal.id, decision, reviewBody.trim());
      setDetail(updated);
      setReviewBody("");
      toast(t("governance.proposalReviewedToast"), { tone: "success" });
      await loadList();
      onProposalsChanged?.();
    } catch (e) {
      toast(translateApiError(e, t), { tone: "danger" });
    } finally {
      setBusyAction("");
    }
  };

  const handleDismissReview = async (reviewId: string) => {
    if (!detail) return;
    setBusyAction(`dismiss-${reviewId}`);
    try {
      await dismissProposalReview(session, detail.proposal.id, reviewId);
      toast(t("governance.proposalDismissedToast"), { tone: "info" });
      await Promise.all([loadList(), loadDetail(detail.proposal.id)]);
      onProposalsChanged?.();
    } catch (e) {
      toast(translateApiError(e, t), { tone: "danger" });
    } finally {
      setBusyAction("");
    }
  };

  const handleAddComment = async () => {
    if (!detail || !commentBody.trim()) return;
    setBusyAction("comment");
    try {
      await addProposalComment(session, detail.proposal.id, {
        parentCommentId: replyTo?.id,
        anchorKind: commentAnchor,
        filePath: commentAnchor === "FILE" ? commentFilePath.trim() : undefined,
        lineNumber: commentAnchor === "FILE" && commentLine ? Number(commentLine) : undefined,
        assetRef: commentAnchor === "ASSET" ? commentAssetRef.trim() : undefined,
        body: commentBody.trim(),
      });
      setCommentBody("");
      setReplyTo(null);
      toast(t("governance.proposalCommentAddedToast"), { tone: "success" });
      await loadDetail(detail.proposal.id);
    } catch (e) {
      toast(translateApiError(e, t), { tone: "danger" });
    } finally {
      setBusyAction("");
    }
  };

  const handleResolveComment = async (commentId: string) => {
    if (!detail) return;
    setBusyAction(`resolve-${commentId}`);
    try {
      await resolveProposalComment(session, detail.proposal.id, commentId);
      toast(t("governance.proposalCommentResolvedToast"), { tone: "success" });
      await loadDetail(detail.proposal.id);
    } catch (e) {
      toast(translateApiError(e, t), { tone: "danger" });
    } finally {
      setBusyAction("");
    }
  };

  const executeMerge = async (acknowledgeBreaking: boolean, justification: string) => {
    if (!detail) return;
    setBusyAction("merge");
    try {
      const outcome = await mergeProposal(session, detail.proposal.id, {
        acknowledgeBreaking,
        justification,
      });
      setBreakingModalOpen(false);
      setBreakingAckChecked(false);
      setBreakingJustification("");
      setPartialWarnings(outcome.partialWarnings ?? []);
      toast(
        t("governance.proposalMergedToast", {
          number: outcome.proposal.number,
          version: outcome.publish?.version ?? outcome.proposal.mergedVersion ?? "",
        }),
        {
          tone: "success",
          detail: outcome.checkpointId ? t("governance.proposalMergeCheckpoint", { id: outcome.checkpointId }) : undefined,
        },
      );
      await Promise.all([loadList(), loadDetail(detail.proposal.id)]);
      onProposalsChanged?.();
      onMerged?.();
    } catch (e) {
      if (e instanceof ApiError && (e.status === 428 || e.errorCode === "BREAKING_CHANGE_ACK_REQUIRED")) {
        setBreakingAckChecked(false);
        setBreakingJustification("");
        setBreakingModalOpen(true);
      } else {
        toast(translateApiError(e, t), { tone: "danger" });
      }
    } finally {
      setBusyAction("");
    }
  };

  const handleMergeClick = () => {
    if (!detail) return;
    const needsAck =
      (detail.protection.requireBreakingAck ||
        detail.protection.requireSdkCompat !== false ||
        Boolean(detail.protection.requireCleanSunset)) &&
      (detail.hasBreakingChanges ||
        detail.impact?.riskLevel === "HIGH" ||
        detail.impact?.riskLevel === "CRITICAL");
    if (needsAck) {
      setBreakingAckChecked(false);
      setBreakingJustification("");
      setBreakingModalOpen(true);
      return;
    }
    void executeMerge(false, "");
  };

  const handleCloseProposal = async () => {
    if (!detail) return;
    setBusyAction("close");
    try {
      await closeProposal(session, detail.proposal.id);
      toast(t("governance.proposalClosedToast"), { tone: "info" });
      await Promise.all([loadList(), loadDetail(detail.proposal.id)]);
      onProposalsChanged?.();
    } catch (e) {
      toast(translateApiError(e, t), { tone: "danger" });
    } finally {
      setBusyAction("");
    }
  };

  const handleRetryIceberg = async () => {
    if (!detail) return;
    setBusyAction("promote-iceberg");
    try {
      const res = await promoteProposalIceberg(session, detail.proposal.id);
      setPartialWarnings(res.partialWarnings ?? []);
      toast(t("governance.proposalIcebergPromotedToast", { count: res.promoted.length }), {
        tone: res.partialWarnings?.length ? "warning" : "success",
      });
    } catch (e) {
      toast(translateApiError(e, t), { tone: "danger" });
    } finally {
      setBusyAction("");
    }
  };

  const handlePreviewMigrations = async () => {
    if (!detail) return;
    setBusyAction("preview-migrations");
    try {
      const res = await previewOntologyMigrations(session, {
        proposalId: detail.proposal.id,
        branch: detail.proposal.sourceBranch,
        sampleLimit: 20,
      });
      setMigrationPreview(res);
    } catch (e) {
      toast(translateApiError(e, t), { tone: "danger" });
    } finally {
      setBusyAction("");
    }
  };

  const isTerminal = detail?.proposal.status === "MERGED" || detail?.proposal.status === "CLOSED";

  return (
    <div className="grid grid-cols-12 gap-4 items-start" data-testid="proposal-workbench">
      {/* Left rail: proposal list */}
      <div className="col-span-12 lg:col-span-4 flex flex-col gap-3">
        <Card>
          <CardHeader
            title={
              <span className="flex items-center gap-1.5">
                <GitPullRequest size={14} style={{ color: "var(--accent)" }} />
                {t("governance.proposalsTitle")}
              </span>
            }
            action={
              <div className="flex items-center gap-1.5">
                <Button size="xs" icon={<RefreshCw size={11} />} loading={listLoading} onClick={() => void loadList()} />
                <Button
                  size="xs"
                  variant="primary"
                  icon={<Plus size={12} />}
                  data-testid="proposal-open-create-btn"
                  onClick={() => {
                    setCreateBranch(defaultCreateBranch || openBranches[0]?.name || "");
                    setCreateTitle("");
                    setCreateDesc("");
                    setCreateSubmit(true);
                    setCreatePromoteIceberg(false);
                    setCreateOpen(true);
                  }}
                >
                  {t("governance.proposalNewBtn")}
                </Button>
              </div>
            }
          />
          <CardBody className="flex flex-col gap-3">
            <SegmentedControl
              value={filter}
              onChange={(v) => setFilter(v as "ALL" | "ACTIVE" | "MERGED" | "CLOSED")}
              options={[
                { value: "ALL", label: t("governance.proposalFilterAll") },
                { value: "ACTIVE", label: t("governance.proposalFilterActive") },
                { value: "MERGED", label: t("governance.proposalFilterMerged") },
                { value: "CLOSED", label: t("governance.proposalFilterClosed") },
              ]}
            />

            {listLoading && proposals.length === 0 ? (
              <div className="py-6 text-center">
                <Spinner />
              </div>
            ) : visibleProposals.length === 0 ? (
              <div className="text-[12px] py-4 text-center" style={{ color: "var(--text-muted)" }}>
                {t("governance.proposalEmptyList")}
              </div>
            ) : (
              <div className="flex flex-col gap-1.5 max-h-[560px] overflow-y-auto">
                {visibleProposals.map((p) => {
                  const active = p.id === selectedId;
                  return (
                    <button
                      key={p.id}
                      type="button"
                      onClick={() => setSelectedId(p.id)}
                      data-testid={`proposal-item-${p.number}`}
                      className="w-full text-left rounded-lg border px-3 py-2.5 flex flex-col gap-1 cursor-pointer transition-colors"
                      style={{
                        borderColor: active ? "var(--accent)" : "var(--border-subtle)",
                        background: active ? "var(--accent-soft)" : "transparent",
                      }}
                    >
                      <div className="flex items-center justify-between gap-2">
                        <span className="font-semibold text-[12.5px] truncate">
                          #{p.number} {p.title}
                        </span>
                        <Badge tone={proposalStatusTone(p.status)} className="text-[10px] shrink-0">
                          {t(`governance.status.${p.status}`, { defaultValue: p.status })}
                        </Badge>
                      </div>
                      <div className="flex items-center justify-between gap-2 text-[11px]" style={{ color: "var(--text-muted)" }}>
                        <span className="font-mono-num truncate">
                          <GitBranch size={10} className="inline mr-1" />
                          {p.sourceBranch}
                        </span>
                        <span className="shrink-0">{p.authorId}</span>
                      </div>
                    </button>
                  );
                })}
              </div>
            )}
          </CardBody>
        </Card>
      </div>

      {/* Right pane: proposal detail, checks, global diff, reviews, comments */}
      <div className="col-span-12 lg:col-span-8 flex flex-col gap-3">
        {detailLoading && !detail ? (
          <Card>
            <CardBody className="py-12 text-center">
              <Spinner />
            </CardBody>
          </Card>
        ) : !detail ? (
          <Card>
            <CardBody>
              <EmptyState title={t("governance.proposalEmptySelect")} />
            </CardBody>
          </Card>
        ) : (
          <div className="flex flex-col gap-3" data-testid="proposal-detail-card">
            {/* Proposal Header & Action Toolbar */}
            <Card>
              <CardHeader
                title={
                  <div className="flex items-center gap-2 min-w-0">
                    <span className="truncate font-bold">
                      #{detail.proposal.number} {detail.proposal.title}
                    </span>
                    <Badge tone={proposalStatusTone(detail.proposal.status)}>
                      {t(`governance.status.${detail.proposal.status}`, { defaultValue: detail.proposal.status })}
                    </Badge>
                  </div>
                }
                action={
                  <Badge tone={detail.approvalsCount >= detail.requiredApprovals ? "green" : "amber"}>
                    {t("governance.proposalApprovalMeter", {
                      current: detail.approvalsCount,
                      required: detail.requiredApprovals,
                    })}
                  </Badge>
                }
              />
              <CardBody className="flex flex-col gap-3">
                {detail.proposal.description && (
                  <p className="m-0 text-[12.5px]" style={{ color: "var(--text-secondary)" }}>
                    {detail.proposal.description}
                  </p>
                )}
                <div className="flex flex-wrap items-center gap-3 text-[11.5px]" style={{ color: "var(--text-muted)" }}>
                  <span className="font-mono-num">
                    {t("governance.proposalMetaBranch", {
                      source: detail.proposal.sourceBranch,
                      head: detail.proposal.sourceHeadVersion,
                      target: detail.proposal.targetBranch,
                      base: detail.proposal.baseMainVersion,
                    })}
                  </span>
                  <span>·</span>
                  <span>{t("governance.proposalMetaAuthor", { author: detail.proposal.authorId })}</span>
                  {detail.staleApprovalsCount > 0 && (
                    <Badge tone="amber">{t("governance.proposalStaleCount", { count: detail.staleApprovalsCount })}</Badge>
                  )}
                </div>

                {/* Primary governance buttons */}
                <div className="flex flex-wrap items-center gap-2 pt-2 border-t" style={{ borderColor: "var(--border-subtle)" }}>
                  {detail.proposal.status === "DRAFT" && (
                    <Button
                      size="xs"
                      variant="primary"
                      icon={<Send size={12} />}
                      loading={busyAction === "submit"}
                      onClick={() => void handleSubmitProposal()}
                      data-testid="proposal-submit-btn"
                    >
                      {t("governance.proposalBtnSubmit")}
                    </Button>
                  )}
                  {!isTerminal && (
                    <>
                      <Button
                        size="xs"
                        icon={<RefreshCw size={12} />}
                        loading={busyAction === "sync"}
                        onClick={() => void handleSyncMain()}
                        data-testid="proposal-sync-main-btn"
                      >
                        {t("governance.proposalBtnSync")}
                      </Button>
                      {detail.conflicts && detail.conflicts.length > 0 && (
                        <Button
                          size="xs"
                          variant="primary"
                          icon={<AlertTriangle size={12} />}
                          onClick={() =>
                            setConflictState({
                              branch: detail.proposal.sourceBranch,
                              mainVersion: detail.globalDiff?.mainVersion ?? detail.proposal.baseMainVersion,
                              conflicts: detail.conflicts ?? [],
                            })
                          }
                          data-testid="proposal-resolve-conflicts-btn"
                        >
                          {t("governance.proposalBtnResolveConflicts")}
                        </Button>
                      )}
                      <Button
                        size="xs"
                        icon={<Eye size={12} />}
                        loading={busyAction === "preview-migrations"}
                        onClick={() => void handlePreviewMigrations()}
                        data-testid="proposal-preview-migrations-btn"
                      >
                        {t("governance.proposalPreviewMigrationsBtn")}
                      </Button>
                      <Button
                        size="xs"
                        variant="success"
                        icon={<GitMerge size={12} />}
                        loading={busyAction === "merge"}
                        onClick={handleMergeClick}
                        data-testid="proposal-merge-btn"
                      >
                        {t("governance.proposalBtnMerge")}
                      </Button>
                      <Button
                        size="xs"
                        variant="danger"
                        icon={<XCircle size={12} />}
                        loading={busyAction === "close"}
                        onClick={() => void handleCloseProposal()}
                        data-testid="proposal-close-btn"
                      >
                        {t("governance.proposalBtnClose")}
                      </Button>
                    </>
                  )}
                  {detail.proposal.status === "MERGED" &&
                    (detail.proposal.linkedIcebergDatasets?.length > 0 || detail.proposal.promoteIcebergBranches) && (
                      <Button
                        size="xs"
                        icon={<RefreshCw size={12} />}
                        loading={busyAction === "promote-iceberg"}
                        onClick={() => void handleRetryIceberg()}
                        data-testid="proposal-retry-iceberg-btn"
                      >
                        {t("governance.proposalBtnRetryIceberg")}
                      </Button>
                    )}
                </div>

                {partialWarnings.length > 0 && (
                  <Callout tone="warning" title={t("governance.proposalPartialWarningsTitle")}>
                    <ul className="m-0 pl-4 text-[12px]">
                      {partialWarnings.map((w, i) => (
                        <li key={i}>{w}</li>
                      ))}
                    </ul>
                  </Callout>
                )}

                {detail.blockingReasons.length > 0 && !isTerminal && (
                  <Callout tone="warning" title={t("governance.proposalBlockingTitle")}>
                    <ul className="m-0 pl-4 text-[12px]">
                      {detail.blockingReasons.map((r, i) => (
                        <li key={i}>{t(`governance.blockingReason.${r}`, { defaultValue: r })}</li>
                      ))}
                    </ul>
                  </Callout>
                )}

                {/* Pre-Merge Gate Check Cards */}
                <div className="flex flex-col gap-1.5">
                  <div className="text-[11.5px] font-semibold" style={{ color: "var(--text-secondary)" }}>
                    {t("governance.proposalChecksTitle")}
                  </div>
                  <div className="grid grid-cols-1 md:grid-cols-2 gap-2" data-testid="proposal-checks-grid">
                    {detail.checks.map((ck) => (
                      <div
                        key={ck.name}
                        data-testid={`proposal-check-${ck.name}`}
                        className="rounded-lg border px-3 py-2 flex items-start justify-between gap-2"
                        style={{ borderColor: "var(--border-subtle)", background: "var(--bg-surface-muted)" }}
                      >
                        <div className="min-w-0">
                          <div className="text-[12px] font-semibold">
                            {t(`governance.checkName.${ck.name}`, { defaultValue: ck.name })}
                          </div>
                          <div className="text-[11px] mt-0.5 break-words" style={{ color: "var(--text-muted)" }}>
                            {formatCheckSummary(ck, t)}
                          </div>
                        </div>
                        <Badge tone={checkStatusTone(ck.status)} className="shrink-0">
                          {t(`governance.checkStatus.${ck.status}`, { defaultValue: ck.status })}
                        </Badge>
                      </div>
                    ))}
                  </div>
                </div>

                {/* Gate 10: Broken Persisted Tenant Assets Breakdown */}
                {(() => {
                  const gate10 = detail.checks.find((c) => c.name === "persisted_asset_compatibility");
                  const broken = (gate10?.details?.brokenAssets as PersistedAssetBreakage[] | undefined) ?? [];
                  if (broken.length === 0) return null;
                  return (
                    <div
                      className="rounded-lg border p-3 flex flex-col gap-2"
                      style={{ borderColor: "var(--danger-border, var(--border-subtle))", background: "var(--bg-surface-muted)" }}
                      data-testid="proposal-persisted-asset-impact-panel"
                    >
                      <div className="text-[12px] font-semibold flex items-center gap-1.5" style={{ color: "var(--text-primary)" }}>
                        <AlertTriangle size={13} style={{ color: "var(--danger, var(--accent))" }} />
                        {t("governance.persistedAssetImpactTitle", { count: broken.length })}
                      </div>
                      <ul className="m-0 pl-4 list-disc text-[11.5px] flex flex-col gap-1" style={{ color: "var(--text-secondary)" }}>
                        {broken.map((item, idx) => (
                          <li key={`${item.assetKind}-${item.assetId}-${idx}`} className="font-mono-num">
                            <Badge tone="red" className="mr-1.5 text-[10px]">{item.assetKind}</Badge>
                            <strong>{item.assetName || item.assetId}</strong> ({item.reference}) — {item.reason}
                          </li>
                        ))}
                      </ul>
                    </div>
                  );
                })()}

                {/* Zero-Side-Effect Migration Sample Preview (SAVEPOINT rollback) */}
                {migrationPreview && (
                  <div
                    className="rounded-lg border p-3 flex flex-col gap-2.5"
                    style={{ borderColor: "var(--border-subtle)", background: "var(--bg-surface-muted)" }}
                    data-testid="migration-preview-panel"
                  >
                    <div className="flex flex-wrap items-center justify-between gap-2">
                      <span className="text-[12px] font-semibold">{t("governance.proposalMigrationPreviewTitle")}</span>
                      <Badge tone="green">{t("governance.proposalMigrationZeroEffectBadge")}</Badge>
                    </div>
                    {migrationPreview.steps.length === 0 ? (
                      <div className="text-[12px]" style={{ color: "var(--text-muted)" }}>
                        {t("governance.proposalMigrationPreviewEmpty")}
                      </div>
                    ) : (
                      migrationPreview.steps.map((step) => (
                        <div
                          key={step.key}
                          className="rounded-md border p-2.5 flex flex-col gap-2"
                          style={{ borderColor: "var(--border-subtle)", background: "var(--bg-surface)" }}
                        >
                          <div className="flex flex-wrap items-center justify-between gap-2 text-[11.5px]">
                            <span className="font-mono-num font-semibold">
                              [{step.type}] {step.objectType}{step.property ? `.${step.property}` : step.from ? `.${step.from} -> ${step.to}` : ""}
                            </span>
                            <Badge tone={step.errorRows > 0 ? "red" : "blue"} mono>
                              {t("governance.proposalMigrationSummary", {
                                sampled: step.sampledRows,
                                changed: step.changedRows,
                                errors: step.errorRows,
                              })}
                            </Badge>
                          </div>
                          {step.skipped ? (
                            <div className="text-[11.5px]" style={{ color: "var(--text-muted)" }}>
                              {step.skipReason}
                            </div>
                          ) : (
                            <div className="overflow-x-auto">
                              <table className="w-full text-[11.5px] border-collapse" data-testid="migration-preview-table">
                                <thead>
                                  <tr style={{ borderBottom: "1px solid var(--border-subtle)" }}>
                                    <th className="text-left py-1 px-2">{t("governance.proposalMigrationColPk")}</th>
                                    <th className="text-left py-1 px-2">{t("governance.proposalMigrationColBefore")}</th>
                                    <th className="text-left py-1 px-2">{t("governance.proposalMigrationColAfter")}</th>
                                    <th className="text-left py-1 px-2">{t("governance.proposalMigrationColStatus")}</th>
                                  </tr>
                                </thead>
                                <tbody>
                                  {step.samples.map((row, rIdx) => (
                                    <tr key={`${row.pk}-${rIdx}`} style={{ borderBottom: "1px solid var(--border-subtle)" }}>
                                      <td className="py-1 px-2 font-mono-num">{row.pk}</td>
                                      <td className="py-1 px-2 font-mono-num">{row.before === undefined || row.before === null ? "null" : String(row.before)}</td>
                                      <td className="py-1 px-2 font-mono-num">{row.after === undefined || row.after === null ? "null" : String(row.after)}</td>
                                      <td className="py-1 px-2">
                                        {row.error ? (
                                          <Badge tone="red">{row.error}</Badge>
                                        ) : (
                                          <Badge tone="green">OK</Badge>
                                        )}
                                      </td>
                                    </tr>
                                  ))}
                                </tbody>
                              </table>
                            </div>
                          )}
                        </div>
                      ))
                    )}
                  </div>
                )}

                {/* Gate 5: Impacted OSDK Consumer Applications Drilldown */}
                {(() => {
                  const sdkCk = detail.checks.find((c) => c.name === "sdk_consumer_compatibility");
                  const impacted = (sdkCk?.details?.impactedApps as Array<{
                    appId: string;
                    apiName: string;
                    displayName?: string;
                    latestSdkVersion?: string;
                    issues?: Array<{ kind: string; assetKind: string; assetName: string; field?: string; message: string }>;
                  }> | undefined) ?? [];
                  if (impacted.length === 0) return null;
                  return (
                    <div
                      className="rounded-lg border p-3 flex flex-col gap-2"
                      style={{ borderColor: "var(--danger-border, var(--border-subtle))", background: "var(--bg-surface-muted)" }}
                      data-testid="proposal-sdk-impact-panel"
                    >
                      <div className="text-[12px] font-semibold flex items-center gap-1.5" style={{ color: "var(--text-primary)" }}>
                        <AlertTriangle size={13} style={{ color: "var(--danger, var(--accent))" }} />
                        {t("governance.sdkImpactTitle", { count: impacted.length })}
                      </div>
                      <div className="flex flex-col gap-2">
                        {impacted.map((app) => (
                          <div key={app.appId || app.apiName} className="rounded-md border p-2 text-[11.5px]" style={{ borderColor: "var(--border-subtle)", background: "var(--bg-surface)" }}>
                            <div className="flex items-center justify-between gap-2 mb-1">
                              <span className="font-mono-num font-semibold">{app.apiName}</span>
                              {app.latestSdkVersion && <Badge tone="blue" mono>v{app.latestSdkVersion}</Badge>}
                            </div>
                            <ul className="m-0 pl-4 list-disc text-[11px]" style={{ color: "var(--text-muted)" }}>
                              {(app.issues ?? []).map((iss, idx) => (
                                <li key={`${iss.assetKind}-${iss.assetName}-${iss.field ?? idx}`} className="font-mono-num">
                                  [{iss.assetKind}] {iss.assetName}{iss.field ? `.${iss.field}` : ""} — {iss.message}
                                </li>
                              ))}
                            </ul>
                          </div>
                        ))}
                      </div>
                    </div>
                  );
                })()}

                {/* Gate 7: Impacted Cross-Ontology Consumer Breakdown */}
                {(() => {
                  const sunsetCk = detail.checks.find((c) => c.name === "active_usage_sunset");
                  const lookbackDays = Number(sunsetCk?.details?.lookbackDays ?? detail.protection.usageLookbackDays ?? 14);
                  const violations = (sunsetCk?.details?.violations as Array<{
                    assetKind: string;
                    assetName: string;
                    propertyName?: string;
                    changeKind: string;
                    violationType: string;
                    sunsetAt?: string;
                    totalCalls?: number;
                    consumers?: Array<{ consumerId: string; totalCalls: number }>;
                  }> | undefined) ?? [];
                  if (violations.length === 0) return null;
                  return (
                    <div
                      className="rounded-lg border p-3 flex flex-col gap-2"
                      style={{ borderColor: "var(--warning-border, var(--border-subtle))", background: "var(--bg-surface-muted)" }}
                      data-testid="proposal-sunset-impact-panel"
                    >
                      <div className="text-[12px] font-semibold flex items-center gap-1.5" style={{ color: "var(--text-primary)" }}>
                        <AlertTriangle size={13} style={{ color: "var(--warning-text, var(--accent))" }} />
                        {t("governance.activeUsageSunsetImpactTitle", { count: violations.length })}
                      </div>
                      <div className="flex flex-col gap-2">
                        {violations.map((v, idx) => (
                          <div
                            key={`${v.assetKind}-${v.assetName}-${v.propertyName ?? ""}-${v.violationType}-${idx}`}
                            className="rounded-md border p-2 text-[11.5px]"
                            style={{ borderColor: "var(--border-subtle)", background: "var(--bg-surface)" }}
                          >
                            <div className="flex items-center justify-between gap-2 flex-wrap">
                              <span className="font-mono-num font-semibold">
                                [{v.assetKind}] {v.assetName}
                                {v.propertyName ? `.${v.propertyName}` : ""}
                              </span>
                              <Badge tone={v.violationType === "SUNSET_NOT_REACHED" ? "red" : "amber"} mono>
                                {v.violationType}
                              </Badge>
                            </div>
                            <div className="mt-1 text-[11px]" style={{ color: "var(--text-muted)" }}>
                              {v.violationType === "SUNSET_NOT_REACHED"
                                ? t("governance.sunsetViolationNotReached", { sunsetAt: v.sunsetAt ?? "" })
                                : t("governance.sunsetViolationActiveUsage", { calls: v.totalCalls ?? 0, days: lookbackDays })}
                            </div>
                            {v.consumers && v.consumers.length > 0 && (
                              <div className="mt-1.5 flex items-center gap-1 flex-wrap">
                                {v.consumers.map((c) => (
                                  <Badge key={c.consumerId} tone="blue" mono>
                                    {c.consumerId} ({c.totalCalls})
                                  </Badge>
                                ))}
                              </div>
                            )}
                          </div>
                        ))}
                      </div>
                    </div>
                  );
                })()}

                {/* Gate 7: Impacted Cross-Ontology Consumer Breakdown */}
                {(() => {
                  const fedCk = detail.checks.find((c) => c.name === "cross_ontology_consumers");
                  const consumers = (fedCk?.details?.impactedConsumers as Array<{
                    consumerOntology: string;
                    consumerVersion: number;
                    alias: string;
                    minVersion?: number;
                    reasons?: string[];
                  }> | undefined) ?? [];
                  if (consumers.length === 0) return null;
                  return (
                    <div
                      className="rounded-lg border p-3 flex flex-col gap-2"
                      style={{ borderColor: "var(--danger-border, var(--border-subtle))", background: "var(--bg-surface-muted)" }}
                      data-testid="proposal-federation-impact-panel"
                    >
                      <div className="text-[12px] font-semibold flex items-center gap-1.5" style={{ color: "var(--text-primary)" }}>
                        <AlertTriangle size={13} style={{ color: "var(--danger, var(--accent))" }} />
                        {t("governance.federationImpactTitle", { count: consumers.length })}
                      </div>
                      <div className="flex flex-col gap-2">
                        {consumers.map((c) => (
                          <div
                            key={`${c.consumerOntology}-${c.alias}`}
                            className="rounded-md border p-2 text-[11.5px]"
                            style={{ borderColor: "var(--border-subtle)", background: "var(--bg-surface)" }}
                          >
                            <div className="flex items-center justify-between gap-2 mb-1">
                              <span className="font-mono-num font-semibold">{c.consumerOntology}</span>
                              <div className="flex items-center gap-1.5">
                                <Badge tone="ai" mono>{c.alias}</Badge>
                                <Badge tone="blue" mono>v{c.consumerVersion}</Badge>
                              </div>
                            </div>
                            <ul className="m-0 pl-4 list-disc text-[11px]" style={{ color: "var(--text-muted)" }}>
                              {(c.reasons ?? []).map((reason, idx) => (
                                <li key={`${c.consumerOntology}-${idx}`} className="font-mono-num">
                                  {reason}
                                </li>
                              ))}
                            </ul>
                          </div>
                        ))}
                      </div>
                    </div>
                  );
                })()}

                {/* Gate 6: AIP EvalSuite Regression Runs Drilldown */}
                {(() => {
                  const evalCk = detail.checks.find((c) => c.name === "aip_eval_regression");
                  const runs = (evalCk?.details?.runs as Array<{
                    suiteId?: string;
                    suiteName: string;
                    targetName: string;
                    providerMode: string;
                    status: string;
                    passedCases: number;
                    totalCases: number;
                    passRate: number;
                    avgScore: number;
                  }> | undefined) ?? [];
                  const errCode = String(evalCk?.details?.errorCode ?? "");
                  if (runs.length === 0 && !errCode) return null;
                  return (
                    <div
                      className="rounded-lg border p-3 flex flex-col gap-2"
                      style={{ borderColor: "var(--border-subtle)", background: "var(--bg-surface-muted)" }}
                      data-testid="proposal-eval-gate-details"
                    >
                      <div className="flex items-center justify-between gap-2">
                        <span className="text-[12px] font-semibold" style={{ color: "var(--text-primary)" }}>
                          {t("governance.evalGateDetailsTitle")}
                        </span>
                        <Badge tone="neutral" mono>
                          {String(evalCk?.details?.mode ?? "replay")}
                        </Badge>
                      </div>
                      {errCode && (
                        <div className="text-[11.5px] font-mono-num" style={{ color: "var(--danger, var(--text-primary))" }}>
                          {errCode}
                        </div>
                      )}
                      {runs.length > 0 && (
                        <div className="flex flex-col gap-1.5">
                          {runs.map((r, idx) => (
                            <div key={r.suiteId || `${r.suiteName}-${idx}`} className="flex items-center justify-between gap-2 text-[11.5px] rounded-md border px-2.5 py-1.5" style={{ borderColor: "var(--border-subtle)", background: "var(--bg-surface)" }}>
                              <span className="truncate font-mono-num">
                                {t("governance.evalGateSuiteLine", {
                                  suite: r.suiteName,
                                  target: r.targetName,
                                  passed: r.passedCases,
                                  total: r.totalCases,
                                  score: Number(r.avgScore ?? 0).toFixed(2),
                                })}
                              </span>
                              <Badge tone={r.status === "PASSED" ? "green" : "red"} className="shrink-0">
                                {t(`governance.checkStatus.${r.status === "PASSED" ? "PASS" : "FAIL"}`, { defaultValue: r.status })}
                              </Badge>
                            </div>
                          ))}
                        </div>
                      )}
                    </div>
                  );
                })()}
              </CardBody>
            </Card>

            {/* Unified Cross-Asset Diff */}
            {detail.globalDiff && (
              <Card>
                <CardHeader
                  title={t("governance.globalDiffTitle")}
                  action={
                    <Badge tone="blue" mono>
                      {t("governance.globalDiffHeader", {
                        head: detail.globalDiff.headVersion,
                        main: detail.globalDiff.mainVersion,
                      })}
                    </Badge>
                  }
                />
                <CardBody className="flex flex-col gap-3">
                  {(detail.globalDiff.conflicts?.length ?? 0) > 0 && (
                    <Callout
                      tone="danger"
                      title={t("governance.globalDiffConflictsTitle", { count: detail.globalDiff.conflicts?.length ?? 0 })}
                    >
                      <ul className="m-0 pl-4 text-[12px]">
                        {(detail.globalDiff.conflicts ?? []).map((cf, i) => (
                          <li key={i}>
                            {t(`governance.assetKind.${cf.assetKind}`, { defaultValue: cf.assetKind })} ·{" "}
                            <span className="font-mono-num">{cf.name}</span>: {cf.reason}
                          </li>
                        ))}
                      </ul>
                    </Callout>
                  )}

                  <div className="grid grid-cols-1 md:grid-cols-2 gap-3 text-[12px]">
                    {/* Schema */}
                    <div className="rounded-lg border p-2.5 flex flex-col gap-1.5" style={{ borderColor: "var(--border-subtle)" }}>
                      <div className="font-semibold">
                        {t("governance.globalDiffSchema", { count: detail.globalDiff.changeset?.changes?.length ?? 0 })}
                      </div>
                      {(detail.globalDiff.changeset?.changes ?? []).length === 0 ? (
                        <div style={{ color: "var(--text-muted)" }}>{t("common.empty")}</div>
                      ) : (
                        <div className="flex flex-col gap-1 max-h-[150px] overflow-y-auto">
                          {(detail.globalDiff.changeset?.changes ?? []).map((c, idx) => (
                            <div key={idx} className="flex items-center justify-between gap-2 text-[11px]">
                              <span className="font-mono-num truncate">{c.path}</span>
                              <Badge tone={c.breaking ? "red" : "blue"}>
                                {t(`governance.schemaChangeKind.${c.kind}`, { defaultValue: c.kind })}
                              </Badge>
                            </div>
                          ))}
                        </div>
                      )}
                    </div>

                    {/* Non-YAML overlays */}
                    <div className="rounded-lg border p-2.5 flex flex-col gap-2" style={{ borderColor: "var(--border-subtle)" }}>
                      {[
                        {
                          label: t("governance.globalDiffPipelines", { count: detail.globalDiff.pipelines?.length ?? 0 }),
                          items: detail.globalDiff.pipelines ?? [],
                        },
                        {
                          label: t("governance.globalDiffRuntimes", { count: detail.globalDiff.runtimes?.length ?? 0 }),
                          items: detail.globalDiff.runtimes ?? [],
                        },
                        {
                          label: t("governance.globalDiffCodeRules", { count: detail.globalDiff.codeRules?.length ?? 0 }),
                          items: detail.globalDiff.codeRules ?? [],
                        },
                      ].map((sec) => (
                        <div key={sec.label} className="flex flex-col gap-1">
                          <div className="font-semibold text-[11.5px]">{sec.label}</div>
                          {sec.items.length === 0 ? (
                            <div className="text-[11px]" style={{ color: "var(--text-muted)" }}>
                              {t("common.empty")}
                            </div>
                          ) : (
                            sec.items.map((it) => (
                              <div key={`${it.assetKind}:${it.name}`} className="flex items-center justify-between gap-2 text-[11px]">
                                <span className="font-mono-num truncate">
                                  {it.displayName ? `${it.displayName} (${it.name})` : it.name}
                                </span>
                                <Badge tone={it.conflict ? "red" : changeKindTone(it.changeKind)}>
                                  {t(`governance.changeKind.${it.changeKind}`, { defaultValue: it.changeKind })}
                                </Badge>
                              </div>
                            ))
                          )}
                        </div>
                      ))}

                      {(detail.globalDiff.linkedIcebergDatasets?.length ?? 0) > 0 && (
                        <div className="pt-1 border-t" style={{ borderColor: "var(--border-subtle)" }}>
                          <div className="font-semibold text-[11.5px] mb-1">
                            {t("governance.globalDiffIceberg", {
                              count: detail.globalDiff.linkedIcebergDatasets.length,
                            })}
                          </div>
                          <div className="flex flex-wrap gap-1">
                            {detail.globalDiff.linkedIcebergDatasets.map((ds) => (
                              <Badge key={ds} tone="ai" mono>
                                {ds}
                              </Badge>
                            ))}
                          </div>
                        </div>
                      )}
                    </div>
                  </div>
                </CardBody>
              </Card>
            )}

            {/* Reviews & Threaded Comments */}
            <div className="grid grid-cols-1 xl:grid-cols-2 gap-3">
              {/* Reviews Card */}
              <Card>
                <CardHeader title={t("governance.proposalReviewTitle")} />
                <CardBody className="flex flex-col gap-3">
                  {!isTerminal && (
                    <div className="flex flex-col gap-2">
                      <Textarea
                        value={reviewBody}
                        onChange={(e) => setReviewBody(e.target.value)}
                        placeholder={t("governance.proposalReviewPlaceholder")}
                        className="text-[12px] min-h-[72px]"
                        data-testid="proposal-review-body"
                      />
                      <div className="flex flex-wrap items-center gap-1.5">
                        <Button
                          size="xs"
                          variant="success"
                          icon={<CheckCircle2 size={12} />}
                          loading={busyAction === "review-APPROVE"}
                          onClick={() => void handleReview("APPROVE")}
                          data-testid="proposal-approve-btn"
                        >
                          {t("governance.proposalBtnApprove")}
                        </Button>
                        <Button
                          size="xs"
                          variant="danger"
                          icon={<AlertTriangle size={12} />}
                          loading={busyAction === "review-REQUEST_CHANGES"}
                          onClick={() => void handleReview("REQUEST_CHANGES")}
                          data-testid="proposal-request-changes-btn"
                        >
                          {t("governance.proposalBtnRequestChanges")}
                        </Button>
                        <Button
                          size="xs"
                          loading={busyAction === "review-COMMENT"}
                          onClick={() => void handleReview("COMMENT")}
                        >
                          {t("governance.proposalBtnCommentOnly")}
                        </Button>
                      </div>
                    </div>
                  )}

                  <div className="text-[11.5px] font-semibold pt-1 border-t" style={{ borderColor: "var(--border-subtle)" }}>
                    {t("governance.proposalReviewHistory", { count: detail.reviews.length })}
                  </div>
                  {detail.reviews.length === 0 ? (
                    <div className="text-[12px]" style={{ color: "var(--text-muted)" }}>
                      {t("governance.proposalNoReviews")}
                    </div>
                  ) : (
                    <div className="flex flex-col gap-2 max-h-[260px] overflow-y-auto">
                      {detail.reviews.map((rv) => (
                        <div
                          key={rv.id}
                          className="rounded-lg border p-2.5 text-[12px] flex flex-col gap-1"
                          style={{ borderColor: "var(--border-subtle)" }}
                        >
                          <div className="flex items-center justify-between gap-2">
                            <div className="flex items-center gap-1.5 flex-wrap">
                              <strong className="font-semibold">{rv.reviewerId}</strong>
                              <Badge tone={decisionTone(rv.decision)}>
                                {t(`governance.decision.${rv.decision}`, { defaultValue: rv.decision })}
                              </Badge>
                              {rv.stale && <Badge tone="amber">{t("governance.proposalStaleBadge")}</Badge>}
                              {rv.dismissed && <Badge tone="neutral">{t("governance.proposalDismissedBadge")}</Badge>}
                            </div>
                            {!isTerminal && !rv.dismissed && rv.decision === "APPROVE" && (
                              <Button
                                size="xs"
                                loading={busyAction === `dismiss-${rv.id}`}
                                onClick={() => void handleDismissReview(rv.id)}
                              >
                                {t("governance.proposalBtnDismiss")}
                              </Button>
                            )}
                          </div>
                          {rv.body && <div style={{ color: "var(--text-secondary)" }}>{rv.body}</div>}
                        </div>
                      ))}
                    </div>
                  )}
                </CardBody>
              </Card>

              {/* Comments Card */}
              <Card>
                <CardHeader
                  title={
                    <span className="flex items-center gap-1.5">
                      <MessageSquare size={13} />
                      {t("governance.proposalCommentsTitle", { count: detail.comments.length })}
                    </span>
                  }
                />
                <CardBody className="flex flex-col gap-3">
                  {detail.comments.length === 0 ? (
                    <div className="text-[12px]" style={{ color: "var(--text-muted)" }}>
                      {t("governance.proposalNoComments")}
                    </div>
                  ) : (
                    <div className="flex flex-col gap-2 max-h-[220px] overflow-y-auto">
                      {detail.comments.map((cm) => (
                        <div
                          key={cm.id}
                          className={`rounded-lg border p-2.5 text-[12px] flex flex-col gap-1 ${cm.parentCommentId ? "ml-4" : ""}`}
                          style={{ borderColor: "var(--border-subtle)" }}
                        >
                          <div className="flex items-center justify-between gap-2">
                            <div className="flex items-center gap-1.5 flex-wrap">
                              <strong className="font-semibold">{cm.authorId}</strong>
                              {cm.anchorKind === "FILE" && cm.filePath && (
                                <Badge tone="blue" mono>
                                  {cm.filePath}
                                  {cm.lineNumber ? `:${cm.lineNumber}` : ""}
                                </Badge>
                              )}
                              {cm.anchorKind === "ASSET" && cm.assetRef && (
                                <Badge tone="ai" mono>
                                  {cm.assetRef}
                                </Badge>
                              )}
                              {cm.status === "RESOLVED" && (
                                <Badge tone="green">{t("governance.proposalCommentResolved")}</Badge>
                              )}
                            </div>
                            <div className="flex items-center gap-1">
                              {!isTerminal && (
                                <Button
                                  size="xs"
                                  onClick={() => setReplyTo({ id: cm.id, author: cm.authorId })}
                                >
                                  {t("governance.proposalCommentReply")}
                                </Button>
                              )}
                              {!isTerminal && cm.status !== "RESOLVED" && (
                                <Button
                                  size="xs"
                                  loading={busyAction === `resolve-${cm.id}`}
                                  onClick={() => void handleResolveComment(cm.id)}
                                >
                                  {t("governance.proposalCommentResolve")}
                                </Button>
                              )}
                            </div>
                          </div>
                          <div style={{ color: "var(--text-secondary)" }}>{cm.body}</div>
                        </div>
                      ))}
                    </div>
                  )}

                  {!isTerminal && (
                    <div className="flex flex-col gap-2 pt-2 border-t" style={{ borderColor: "var(--border-subtle)" }}>
                      {replyTo && (
                        <div className="flex items-center justify-between text-[11px]" style={{ color: "var(--accent-text)" }}>
                          <span>{t("governance.proposalReplyingTo", { author: replyTo.author })}</span>
                          <button
                            type="button"
                            className="underline cursor-pointer bg-transparent border-0"
                            onClick={() => setReplyTo(null)}
                          >
                            {t("common.cancel")}
                          </button>
                        </div>
                      )}
                      <SegmentedControl
                        value={commentAnchor}
                        onChange={(v) => setCommentAnchor(v as CommentAnchorKind)}
                        options={[
                          { value: "GENERAL", label: t("governance.proposalAnchorGeneral") },
                          { value: "FILE", label: t("governance.proposalAnchorFile") },
                          { value: "ASSET", label: t("governance.proposalAnchorAsset") },
                        ]}
                      />
                      {commentAnchor === "FILE" && (
                        <div className="grid grid-cols-4 gap-1.5">
                          <Input
                            value={commentFilePath}
                            onChange={(e) => setCommentFilePath(e.target.value)}
                            placeholder={t("governance.proposalCommentFilePlaceholder")}
                            className="col-span-3 font-mono-num text-[11.5px] h-8"
                          />
                          <Input
                            type="number"
                            min={1}
                            value={commentLine}
                            onChange={(e) => setCommentLine(e.target.value)}
                            placeholder={t("governance.proposalCommentLinePlaceholder")}
                            className="col-span-1 font-mono-num text-[11.5px] h-8"
                          />
                        </div>
                      )}
                      {commentAnchor === "ASSET" && (
                        <Input
                          value={commentAssetRef}
                          onChange={(e) => setCommentAssetRef(e.target.value)}
                          placeholder={t("governance.proposalCommentAssetPlaceholder")}
                          className="font-mono-num text-[11.5px] h-8"
                        />
                      )}
                      <Textarea
                        value={commentBody}
                        onChange={(e) => setCommentBody(e.target.value)}
                        placeholder={t("governance.proposalCommentBodyPlaceholder")}
                        className="text-[12px] min-h-[60px]"
                        data-testid="proposal-comment-body"
                      />
                      <div className="flex justify-end">
                        <Button
                          size="xs"
                          variant="primary"
                          icon={<Send size={12} />}
                          disabled={!commentBody.trim()}
                          loading={busyAction === "comment"}
                          onClick={() => void handleAddComment()}
                          data-testid="proposal-comment-submit-btn"
                        >
                          {t("governance.proposalCommentSend")}
                        </Button>
                      </div>
                    </div>
                  )}
                </CardBody>
              </Card>
            </div>
          </div>
        )}
      </div>

      {/* Create Proposal Modal */}
      <Modal
        open={createOpen}
        onClose={() => setCreateOpen(false)}
        title={t("governance.proposalCreateTitle")}
        footer={
          <>
            <Button onClick={() => setCreateOpen(false)}>{t("common.cancel")}</Button>
            <Button
              variant="primary"
              loading={busyAction === "create"}
              disabled={!createBranch.trim() || !createTitle.trim()}
              onClick={() => void handleCreateProposal()}
              data-testid="proposal-create-confirm-btn"
            >
              {t("governance.proposalCreateConfirm")}
            </Button>
          </>
        }
      >
        <div className="flex flex-col gap-3">
          {openBranches.length === 0 ? (
            <Callout tone="warning">{t("governance.proposalNoOpenBranch")}</Callout>
          ) : (
            <div>
              <FieldLabel required>{t("governance.proposalBranchLabel")}</FieldLabel>
              <select
                value={createBranch}
                onChange={(e) => setCreateBranch(e.target.value)}
                data-testid="proposal-create-branch-select"
                className="w-full h-9 rounded-lg border px-2.5 text-[12.5px] font-mono-num"
                style={{
                  background: "var(--bg-surface)",
                  borderColor: "var(--border-subtle)",
                  color: "var(--text-primary)",
                }}
              >
                {openBranches.map((b) => (
                  <option key={b.name} value={b.name}>
                    {b.name}
                  </option>
                ))}
              </select>
            </div>
          )}
          <div>
            <FieldLabel required>{t("governance.proposalTitleLabel")}</FieldLabel>
            <Input
              value={createTitle}
              onChange={(e) => setCreateTitle(e.target.value)}
              placeholder={t("governance.proposalTitlePlaceholder")}
              data-testid="proposal-create-title-input"
            />
          </div>
          <div>
            <FieldLabel>{t("governance.proposalDescLabel")}</FieldLabel>
            <Textarea
              value={createDesc}
              onChange={(e) => setCreateDesc(e.target.value)}
              placeholder={t("governance.proposalDescPlaceholder")}
              className="min-h-[80px] text-[12px]"
            />
          </div>
          <label className="flex items-center gap-2 text-[12.5px] cursor-pointer">
            <input
              type="checkbox"
              checked={createSubmit}
              onChange={(e) => setCreateSubmit(e.target.checked)}
            />
            <span>{t("governance.proposalSubmitImmediately")}</span>
          </label>
          <label className="flex items-center gap-2 text-[12.5px] cursor-pointer">
            <input
              type="checkbox"
              checked={createPromoteIceberg}
              onChange={(e) => setCreatePromoteIceberg(e.target.checked)}
            />
            <span>{t("governance.proposalPromoteIcebergToggle")}</span>
          </label>
        </div>
      </Modal>

      {/* Breaking Change Acknowledgement Modal */}
      <Modal
        open={breakingModalOpen}
        onClose={() => setBreakingModalOpen(false)}
        title={t("governance.proposalBreakingModalTitle")}
        footer={
          <>
            <Button onClick={() => setBreakingModalOpen(false)}>{t("common.cancel")}</Button>
            <Button
              variant="danger"
              icon={<ShieldAlert size={13} />}
              loading={busyAction === "merge"}
              disabled={!breakingAckChecked || !breakingJustification.trim()}
              onClick={() => void executeMerge(true, breakingJustification.trim())}
              data-testid="proposal-breaking-confirm-btn"
            >
              {t("governance.proposalBreakingConfirmBtn")}
            </Button>
          </>
        }
      >
        <div className="flex flex-col gap-3">
          <Callout tone="danger">{t("governance.proposalBreakingModalDesc")}</Callout>
          <label className="flex items-start gap-2 text-[12.5px] cursor-pointer">
            <input
              type="checkbox"
              checked={breakingAckChecked}
              onChange={(e) => setBreakingAckChecked(e.target.checked)}
              data-testid="proposal-breaking-checkbox"
            />
            <span>{t("governance.proposalBreakingCheckbox")}</span>
          </label>
          <div>
            <FieldLabel required>{t("governance.proposalBreakingJustificationLabel")}</FieldLabel>
            <Textarea
              value={breakingJustification}
              onChange={(e) => setBreakingJustification(e.target.value)}
              placeholder={t("governance.proposalBreakingJustificationPlaceholder")}
              className="min-h-[85px] text-[12px]"
              data-testid="proposal-breaking-justification"
            />
          </div>
        </div>
      </Modal>

      {/* 3-Pane Conflict Resolver Modal */}
      {conflictState && (
        <ConflictResolverModal
          open={Boolean(conflictState)}
          onClose={() => setConflictState(null)}
          session={session}
          branch={conflictState.branch}
          mainVersion={conflictState.mainVersion}
          conflicts={conflictState.conflicts}
          onResolved={() => {
            if (detail) void loadDetail(detail.proposal.id);
            void loadList();
          }}
        />
      )}
    </div>
  );
}
