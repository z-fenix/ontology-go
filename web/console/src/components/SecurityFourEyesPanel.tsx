import {
  CheckCircle2,
  Download,
  RefreshCw,
  ShieldCheck,
  XCircle,
} from "lucide-react";
import { useCallback, useEffect, useState } from "react";
import { useTranslation } from "react-i18next";
import {
  ApiError,
  cancelSecurityChangeRequest,
  decideExportJob,
  decideSecurityChangeRequest,
  downloadExportJobFile,
  getSecurityGovernancePolicy,
  listExportJobs,
  listSecurityChangeRequests,
  updateSecurityGovernancePolicy,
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
  Switch,
  Textarea,
  useToast,
  type BadgeTone,
} from "../design-system";
import { translateApiError } from "../i18n/ontology";
import type {
  GovernedExportJob,
  SecurityChangeKind,
  SecurityChangeRequest,
  SecurityGovernancePolicy,
} from "../types";

interface SecurityFourEyesPanelProps {
  session: SessionConfig;
}

function statusTone(status: string): BadgeTone {
  switch (status.toUpperCase()) {
    case "EXECUTED":
    case "COMPLETED":
    case "APPROVED":
      return "green";
    case "PENDING":
    case "PENDING_APPROVAL":
      return "amber";
    case "REJECTED":
      return "red";
    default:
      return "neutral";
  }
}

export function SecurityFourEyesPanel({ session }: SecurityFourEyesPanelProps) {
  const { t } = useTranslation();
  const { toast } = useToast();

  const [loading, setLoading] = useState(true);
  const [error, setError] = useState("");
  const [policy, setPolicy] = useState<SecurityGovernancePolicy>({
    orgId: "default",
    requireDualApprovalForSecurity: false,
    exportMaxRows: 50000,
    exportApprovalThresholdRows: 0,
    exportRequire428OnSensitive: true,
  });
  const [savedDual, setSavedDual] = useState(false);
  const [saved428, setSaved428] = useState(true);
  const [weakenJust, setWeakenJust] = useState("");
  const [savingPolicy, setSavingPolicy] = useState(false);

  const [requests, setRequests] = useState<SecurityChangeRequest[]>([]);
  const [statusFilter, setStatusFilter] = useState("");
  const [kindFilter, setKindFilter] = useState<SecurityChangeKind | "">("");
  const [busyReqId, setBusyReqId] = useState("");

  const [exportJobs, setExportJobs] = useState<GovernedExportJob[]>([]);
  const [busyExportId, setBusyExportId] = useState("");

  const loadAll = useCallback(async () => {
    setLoading(true);
    setError("");
    try {
      const [pol, reqs, jobs] = await Promise.all([
        getSecurityGovernancePolicy(session),
        listSecurityChangeRequests(session, { status: statusFilter, changeKind: kindFilter }),
        listExportJobs(session).catch(() => [] as GovernedExportJob[]),
      ]);
      setPolicy(pol);
      setSavedDual(pol.requireDualApprovalForSecurity);
      setSaved428(pol.exportRequire428OnSensitive);
      setRequests(reqs);
      setExportJobs(jobs);
    } catch (e) {
      setError(translateApiError(e, t));
    } finally {
      setLoading(false);
    }
  }, [session, statusFilter, kindFilter]);

  useEffect(() => {
    void loadAll();
  }, [loadAll]);

  const isWeakening =
    (savedDual && !policy.requireDualApprovalForSecurity) ||
    (saved428 && !policy.exportRequire428OnSensitive);

  const handleSavePolicy = async () => {
    setSavingPolicy(true);
    setError("");
    try {
      const updated = await updateSecurityGovernancePolicy(session, {
        requireDualApprovalForSecurity: policy.requireDualApprovalForSecurity,
        exportMaxRows: policy.exportMaxRows,
        exportApprovalThresholdRows: policy.exportApprovalThresholdRows,
        exportRequire428OnSensitive: policy.exportRequire428OnSensitive,
        justification: weakenJust.trim() || undefined,
      });
      setPolicy(updated);
      setSavedDual(updated.requireDualApprovalForSecurity);
      setSaved428(updated.exportRequire428OnSensitive);
      setWeakenJust("");
      toast(t("securityGovernance.toastPolicySaved"), { tone: "success" });
    } catch (e) {
      setError(translateApiError(e, t));
    } finally {
      setSavingPolicy(false);
    }
  };

  const handleDecideRequest = async (req: SecurityChangeRequest, approve: boolean) => {
    setBusyReqId(req.id);
    setError("");
    try {
      await decideSecurityChangeRequest(
        session,
        req.id,
        approve,
        approve ? "Approved via Security Governance Console" : "Rejected via Security Governance Console",
      );
      toast(
        approve ? t("securityGovernance.toastApproved") : t("securityGovernance.toastRejected"),
        { tone: approve ? "success" : "warning" },
      );
      await loadAll();
    } catch (e) {
      if (e instanceof ApiError && e.errorCode === "SELF_APPROVAL_FORBIDDEN") {
        setError(t("securityGovernance.selfApprovalHint"));
      } else {
        setError(translateApiError(e, t));
      }
    } finally {
      setBusyReqId("");
    }
  };

  const handleCancelRequest = async (id: string) => {
    setBusyReqId(id);
    setError("");
    try {
      await cancelSecurityChangeRequest(session, id);
      toast(t("securityGovernance.toastCancelled"), { tone: "info" });
      await loadAll();
    } catch (e) {
      setError(translateApiError(e, t));
    } finally {
      setBusyReqId("");
    }
  };

  const handleDecideExport = async (job: GovernedExportJob, approve: boolean) => {
    setBusyExportId(job.id);
    setError("");
    try {
      await decideExportJob(
        session,
        job.id,
        approve,
        approve ? "Approved via Security Governance Console" : "Rejected via Security Governance Console",
      );
      toast(approve ? t("governedExport.toastApproved") : t("governedExport.toastRejected"), {
        tone: approve ? "success" : "warning",
      });
      await loadAll();
    } catch (e) {
      setError(translateApiError(e, t));
    } finally {
      setBusyExportId("");
    }
  };

  const handleDownloadExport = async (job: GovernedExportJob) => {
    setBusyExportId(job.id);
    setError("");
    try {
      const res = await downloadExportJobFile(session, job.id);
      if (res.blob && res.filename) {
        const url = URL.createObjectURL(res.blob);
        const a = document.createElement("a");
        a.href = url;
        a.download = res.filename;
        document.body.appendChild(a);
        a.click();
        document.body.removeChild(a);
        URL.revokeObjectURL(url);
        toast(t("governedExport.toastDownloaded", { count: res.rowCount ?? job.rowCount }), {
          tone: "success",
        });
        await loadAll();
      }
    } catch (e) {
      setError(translateApiError(e, t));
    } finally {
      setBusyExportId("");
    }
  };

  const kindLabel = (k: string): string => {
    switch (k) {
      case "MARKING_POLICY":
        return t("securityGovernance.kindMarking");
      case "RESTRICTED_VIEW":
        return t("securityGovernance.kindRestrictedView");
      case "EGRESS_POLICY":
        return t("securityGovernance.kindEgress");
      case "SCIM_TOKEN":
        return t("securityGovernance.kindScim");
      case "AUDIT_RETENTION":
        return t("securityGovernance.kindRetention");
      case "ROLE_BINDING":
        return t("securityGovernance.kindRoleBinding");
      default:
        return k;
    }
  };

  const reqStatusLabel = (s: string): string => {
    switch (s) {
      case "PENDING":
        return t("securityGovernance.statusPending");
      case "EXECUTED":
        return t("securityGovernance.statusExecuted");
      case "REJECTED":
        return t("securityGovernance.statusRejected");
      case "CANCELLED":
        return t("securityGovernance.statusCancelled");
      case "APPROVED":
        return t("securityGovernance.statusApproved");
      default:
        return s;
    }
  };

  const exportStatusLabel = (s: string): string => {
    switch (s) {
      case "PENDING_APPROVAL":
        return t("governedExport.statusPending");
      case "APPROVED":
        return t("governedExport.statusApproved");
      case "COMPLETED":
        return t("governedExport.statusCompleted");
      case "REJECTED":
        return t("governedExport.statusRejected");
      default:
        return s;
    }
  };

  if (loading) {
    return (
      <div className="py-12 flex justify-center">
        <Spinner />
      </div>
    );
  }

  return (
    <div className="flex flex-col gap-4" data-testid="security-four-eyes-panel">
      {error && (
        <Callout tone="danger">
          {error}
        </Callout>
      )}

      {/* 1. Organization Security Governance & Export Policy */}
      <Card>
        <CardHeader
          title={
            <div className="flex items-center gap-2">
              <ShieldCheck size={15} />
              <span>{t("securityGovernance.policyTitle")}</span>
            </div>
          }
          subtitle={t("securityGovernance.policySubtitle")}
          action={
            <Button size="xs" icon={<RefreshCw size={12} />} onClick={() => void loadAll()} />
          }
        />
        <CardBody className="flex flex-col gap-4">
          <div className="grid grid-cols-1 md:grid-cols-2 gap-4">
            <div
              className="rounded-xl border p-3.5 flex items-start justify-between gap-3"
              style={{ borderColor: "var(--border-subtle)" }}
            >
              <div className="min-w-0">
                <div className="text-[13px] font-semibold">
                  {t("securityGovernance.dualApprovalLabel")}
                </div>
                <div className="text-[11px] mt-1" style={{ color: "var(--text-muted)" }}>
                  {t("securityGovernance.dualApprovalDesc")}
                </div>
              </div>
              <Switch
                checked={policy.requireDualApprovalForSecurity}
                onChange={(checked) =>
                  setPolicy((p) => ({ ...p, requireDualApprovalForSecurity: checked }))
                }
                data-testid="toggle-dual-approval"
              />
            </div>

            <div
              className="rounded-xl border p-3.5 flex items-start justify-between gap-3"
              style={{ borderColor: "var(--border-subtle)" }}
            >
              <div className="min-w-0">
                <div className="text-[13px] font-semibold">
                  {t("securityGovernance.export428Label")}
                </div>
              </div>
              <Switch
                checked={policy.exportRequire428OnSensitive}
                onChange={(checked) =>
                  setPolicy((p) => ({ ...p, exportRequire428OnSensitive: checked }))
                }
                data-testid="toggle-export-428"
              />
            </div>
          </div>

          <div className="grid grid-cols-1 md:grid-cols-2 gap-4">
            <div>
              <FieldLabel>{t("securityGovernance.exportMaxRowsLabel")}</FieldLabel>
              <Input
                className="w-full font-mono"
                type="number"
                min={1}
                max={50000}
                value={String(policy.exportMaxRows)}
                onChange={(e) =>
                  setPolicy((p) => ({
                    ...p,
                    exportMaxRows: Math.max(1, Math.min(50000, parseInt(e.target.value, 10) || 1)),
                  }))
                }
                data-testid="input-export-max-rows"
              />
            </div>
            <div>
              <FieldLabel>{t("securityGovernance.exportThresholdLabel")}</FieldLabel>
              <Input
                className="w-full font-mono"
                type="number"
                min={0}
                max={50000}
                value={String(policy.exportApprovalThresholdRows)}
                onChange={(e) =>
                  setPolicy((p) => ({
                    ...p,
                    exportApprovalThresholdRows: Math.max(0, parseInt(e.target.value, 10) || 0),
                  }))
                }
                data-testid="input-export-threshold"
              />
            </div>
          </div>

          {isWeakening && (
            <div>
              <FieldLabel required>{t("securityGovernance.weakenJustLabel")}</FieldLabel>
              <Textarea
                className="w-full"
                rows={2}
                value={weakenJust}
                onChange={(e) => setWeakenJust(e.target.value)}
                placeholder={t("securityGovernance.weakenJustPlaceholder")}
                data-testid="input-weaken-justification"
              />
            </div>
          )}

          <div className="flex justify-end">
            <Button
              variant="primary"
              loading={savingPolicy}
              onClick={() => void handleSavePolicy()}
              data-testid="btn-save-security-governance-policy"
            >
              {t("securityGovernance.btnSavePolicy")}
            </Button>
          </div>
        </CardBody>
      </Card>

      {/* 2. Four-Eyes Security Configuration Change Requests Queue */}
      <Card>
        <CardHeader
          title={t("securityGovernance.requestsTitle", { count: requests.length })}
          action={
            <div className="flex items-center gap-2">
              <Select
                value={statusFilter}
                onChange={(e) => setStatusFilter(e.target.value)}
                data-testid="filter-secchg-status"
              >
                <option value="">{t("securityGovernance.filterAllStatus")}</option>
                <option value="PENDING">{t("securityGovernance.statusPending")}</option>
                <option value="EXECUTED">{t("securityGovernance.statusExecuted")}</option>
                <option value="REJECTED">{t("securityGovernance.statusRejected")}</option>
                <option value="CANCELLED">{t("securityGovernance.statusCancelled")}</option>
              </Select>
              <Select
                value={kindFilter}
                onChange={(e) => setKindFilter(e.target.value as SecurityChangeKind | "")}
                data-testid="filter-secchg-kind"
              >
                <option value="">{t("securityGovernance.filterAllKinds")}</option>
                <option value="MARKING_POLICY">{t("securityGovernance.kindMarking")}</option>
                <option value="RESTRICTED_VIEW">{t("securityGovernance.kindRestrictedView")}</option>
                <option value="EGRESS_POLICY">{t("securityGovernance.kindEgress")}</option>
                <option value="SCIM_TOKEN">{t("securityGovernance.kindScim")}</option>
                <option value="AUDIT_RETENTION">{t("securityGovernance.kindRetention")}</option>
                <option value="ROLE_BINDING">{t("securityGovernance.kindRoleBinding")}</option>
              </Select>
            </div>
          }
        />
        <CardBody className="p-0 overflow-x-auto">
          {requests.length === 0 ? (
            <div className="p-5">
              <EmptyState title={t("securityGovernance.requestsEmpty")} />
            </div>
          ) : (
            <table className="w-full text-left border-collapse text-[12px]">
              <thead>
                <tr
                  className="border-b"
                  style={{ borderColor: "var(--border-subtle)", color: "var(--text-muted)" }}
                >
                  <th className="py-2 px-3">{t("securityGovernance.colKindTarget")}</th>
                  <th className="py-2 px-3">{t("securityGovernance.colDiff")}</th>
                  <th className="py-2 px-3">{t("securityGovernance.colRequester")}</th>
                  <th className="py-2 px-3">{t("securityGovernance.colStatus")}</th>
                  <th className="py-2 px-3 text-right">{t("securityGovernance.colActions")}</th>
                </tr>
              </thead>
              <tbody>
                {requests.map((req) => {
                  const isSelf =
                    req.requestedBy.toLowerCase() === (session.actor || "").toLowerCase();
                  return (
                    <tr
                      key={req.id}
                      className="border-b"
                      style={{ borderColor: "var(--border-subtle)" }}
                      data-testid={`secchg-row-${req.id}`}
                    >
                      <td className="py-2.5 px-3">
                        <Badge tone="blue">{kindLabel(req.changeKind)}</Badge>
                        <div className="font-mono text-[11px] mt-1">{req.targetId}</div>
                      </td>
                      <td className="py-2.5 px-3 max-w-[360px]">
                        <div className="font-medium">{req.diffSummary}</div>
                        <div className="text-[11px] mt-0.5" style={{ color: "var(--text-muted)" }}>
                          {req.justification}
                        </div>
                      </td>
                      <td className="py-2.5 px-3 font-mono text-[11px]">{req.requestedBy}</td>
                      <td className="py-2.5 px-3">
                        <Badge tone={statusTone(req.status)}>{reqStatusLabel(req.status)}</Badge>
                      </td>
                      <td className="py-2.5 px-3 text-right whitespace-nowrap">
                        {req.status === "PENDING" ? (
                          <div className="flex items-center justify-end gap-1.5">
                            {isSelf ? (
                              <>
                                <span
                                  className="text-[11px]"
                                  style={{ color: "var(--text-muted)" }}
                                  title={t("securityGovernance.selfApprovalHint")}
                                >
                                  {t("securityGovernance.selfApprovalHint")}
                                </span>
                                <Button
                                  size="xs"
                                  loading={busyReqId === req.id}
                                  onClick={() => void handleCancelRequest(req.id)}
                                >
                                  {t("securityGovernance.btnCancelReq")}
                                </Button>
                              </>
                            ) : (
                              <>
                                <Button
                                  size="xs"
                                  variant="primary"
                                  icon={<CheckCircle2 size={11} />}
                                  loading={busyReqId === req.id}
                                  onClick={() => void handleDecideRequest(req, true)}
                                  data-testid={`btn-approve-secchg-${req.id}`}
                                >
                                  {t("securityGovernance.btnApproveExec")}
                                </Button>
                                <Button
                                  size="xs"
                                  icon={<XCircle size={11} />}
                                  loading={busyReqId === req.id}
                                  onClick={() => void handleDecideRequest(req, false)}
                                  data-testid={`btn-reject-secchg-${req.id}`}
                                >
                                  {t("securityGovernance.btnReject")}
                                </Button>
                              </>
                            )}
                          </div>
                        ) : (
                          <span className="font-mono text-[11px]" style={{ color: "var(--text-muted)" }}>
                            {req.decidedBy || "—"}
                          </span>
                        )}
                      </td>
                    </tr>
                  );
                })}
              </tbody>
            </table>
          )}
        </CardBody>
      </Card>

      {/* 3. Governed Bulk Export Approval Queue */}
      <Card>
        <CardHeader title={t("governedExport.queueTitle", { count: exportJobs.length })} />
        <CardBody className="p-0 overflow-x-auto">
          {exportJobs.length === 0 ? (
            <div className="p-5">
              <EmptyState title={t("governedExport.queueEmpty")} />
            </div>
          ) : (
            <table className="w-full text-left border-collapse text-[12px]">
              <thead>
                <tr
                  className="border-b"
                  style={{ borderColor: "var(--border-subtle)", color: "var(--text-muted)" }}
                >
                  <th className="py-2 px-3">{t("governedExport.colTarget")}</th>
                  <th className="py-2 px-3">{t("governedExport.colRequester")}</th>
                  <th className="py-2 px-3">{t("governedExport.colRows")}</th>
                  <th className="py-2 px-3">{t("governedExport.colStatus")}</th>
                  <th className="py-2 px-3 text-right">{t("governedExport.colActions")}</th>
                </tr>
              </thead>
              <tbody>
                {exportJobs.map((job) => {
                  const isSelf =
                    job.requestedBy.toLowerCase() === (session.actor || "").toLowerCase();
                  return (
                    <tr
                      key={job.id}
                      className="border-b"
                      style={{ borderColor: "var(--border-subtle)" }}
                      data-testid={`export-job-row-${job.id}`}
                    >
                      <td className="py-2.5 px-3 font-mono">
                        {job.objectType} <Badge tone="neutral">{job.format.toUpperCase()}</Badge>
                      </td>
                      <td className="py-2.5 px-3 font-mono text-[11px]">{job.requestedBy}</td>
                      <td className="py-2.5 px-3 font-mono text-[11px]">
                        {job.rowCount}
                        {job.redactedColumns?.length > 0
                          ? ` (-${job.redactedColumns.length})`
                          : ""}
                      </td>
                      <td className="py-2.5 px-3">
                        <Badge tone={statusTone(job.status)}>{exportStatusLabel(job.status)}</Badge>
                      </td>
                      <td className="py-2.5 px-3 text-right whitespace-nowrap">
                        {job.status === "PENDING_APPROVAL" && !isSelf && (
                          <div className="flex items-center justify-end gap-1.5">
                            <Button
                              size="xs"
                              variant="primary"
                              loading={busyExportId === job.id}
                              onClick={() => void handleDecideExport(job, true)}
                            >
                              {t("governedExport.btnApprove")}
                            </Button>
                            <Button
                              size="xs"
                              loading={busyExportId === job.id}
                              onClick={() => void handleDecideExport(job, false)}
                            >
                              {t("governedExport.btnReject")}
                            </Button>
                          </div>
                        )}
                        {job.status === "APPROVED" && (
                          <Button
                            size="xs"
                            variant="primary"
                            icon={<Download size={11} />}
                            loading={busyExportId === job.id}
                            onClick={() => void handleDownloadExport(job)}
                          >
                            {t("governedExport.btnDownload")}
                          </Button>
                        )}
                      </td>
                    </tr>
                  );
                })}
              </tbody>
            </table>
          )}
        </CardBody>
      </Card>
    </div>
  );
}
