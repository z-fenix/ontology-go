import {
  CheckCircle2,
  Download,
  KeyRound,
  RefreshCw,
  ShieldCheck,
  Trash2,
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
  grantCipherLicense,
  listCipherLicenses,
  listExportJobs,
  listSecurityChangeRequests,
  revokeCipherLicense,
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
  useConsoleEdition,
  useToast,
  type BadgeTone,
} from "../design-system";
import { translateApiError } from "../i18n/ontology";
import type {
  CipherLicense,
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
  const edition = useConsoleEdition();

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
  const [rejectingKey, setRejectingKey] = useState("");
  const [rejectReason, setRejectReason] = useState("");

  const [cipherLicenses, setCipherLicenses] = useState<CipherLicense[]>([]);
  const [licOntology, setLicOntology] = useState(session.ontology || "mro");
  const [licChannel, setLicChannel] = useState("");
  const [licPrincipalKind, setLicPrincipalKind] = useState<"USER" | "GROUP">("USER");
  const [licPrincipalId, setLicPrincipalId] = useState("");
  const [licPermEncrypt, setLicPermEncrypt] = useState(true);
  const [licPermDecrypt, setLicPermDecrypt] = useState(true);
  const [licExpiresAt, setLicExpiresAt] = useState("");
  const [licJustification, setLicJustification] = useState("");
  const [grantingLic, setGrantingLic] = useState(false);
  const [busyLicId, setBusyLicId] = useState("");

  const loadAll = useCallback(async () => {
    setLoading(true);
    setError("");
    try {
      const [pol, reqs, jobs, lics] = await Promise.all([
        getSecurityGovernancePolicy(session),
        listSecurityChangeRequests(session, { status: statusFilter, changeKind: kindFilter }),
        listExportJobs(session).catch(() => [] as GovernedExportJob[]),
        listCipherLicenses(session).catch(() => [] as CipherLicense[]),
      ]);
      setPolicy(pol);
      setSavedDual(pol.requireDualApprovalForSecurity);
      setSaved428(pol.exportRequire428OnSensitive);
      setRequests(reqs);
      setExportJobs(jobs);
      setCipherLicenses(lics);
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

  const handleDecideRequest = async (req: SecurityChangeRequest, approve: boolean, explicitReason?: string) => {
    const reason = (explicitReason ?? "").trim();
    if (!approve) {
      const count = Array.from(reason).length;
      if (count === 0) {
        setError("驳回他人申请前请填写驳回原因 / Please provide a rejection reason.");
        return;
      }
      if (count > 500) {
        setError("驳回原因不能超过 500 字 / Rejection reason cannot exceed 500 characters.");
        return;
      }
    }
    setBusyReqId(req.id);
    setError("");
    try {
      await decideSecurityChangeRequest(
        session,
        req.id,
        approve,
        approve ? "Approved via Security Governance Console" : reason,
      );
      setRejectingKey("");
      setRejectReason("");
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

  const handleDecideExport = async (job: GovernedExportJob, approve: boolean, explicitReason?: string) => {
    const reason = (explicitReason ?? "").trim();
    if (!approve) {
      const count = Array.from(reason).length;
      if (count === 0) {
        setError("驳回导出申请前请填写驳回原因 / Please provide a rejection reason.");
        return;
      }
      if (count > 500) {
        setError("驳回原因不能超过 500 字 / Rejection reason cannot exceed 500 characters.");
        return;
      }
    }
    setBusyExportId(job.id);
    setError("");
    try {
      await decideExportJob(
        session,
        job.id,
        approve,
        approve ? "Approved via Security Governance Console" : reason,
      );
      setRejectingKey("");
      setRejectReason("");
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

  const handleGrantCipherLicense = async () => {
    const perms: ("ENCRYPT" | "DECRYPT")[] = [];
    if (licPermEncrypt) perms.push("ENCRYPT");
    if (licPermDecrypt) perms.push("DECRYPT");
    if (!licOntology.trim() || !licChannel.trim() || !licPrincipalId.trim() || perms.length === 0) {
      return;
    }
    setGrantingLic(true);
    setError("");
    try {
      const res = await grantCipherLicense(session, {
        ontology: licOntology.trim(),
        channel: licChannel.trim(),
        principalKind: licPrincipalKind,
        principalId: licPrincipalId.trim(),
        permissions: perms,
        expiresAt: licExpiresAt.trim() || undefined,
        justification: licJustification.trim() || undefined,
      });
      if (res.changeRequest || res.status === "PENDING_APPROVAL") {
        toast(t("securityGovernance.cipherToastQueued"), { tone: "info" });
      } else {
        toast(t("securityGovernance.cipherToastGranted"), { tone: "success" });
      }
      setLicChannel("");
      setLicPrincipalId("");
      setLicExpiresAt("");
      setLicJustification("");
      await loadAll();
    } catch (e) {
      setError(translateApiError(e, t));
    } finally {
      setGrantingLic(false);
    }
  };

  const handleRevokeCipherLicense = async (lic: CipherLicense) => {
    setBusyLicId(lic.id);
    setError("");
    try {
      const res = await revokeCipherLicense(
        session,
        lic.id,
        licJustification.trim() || `Revoke Cipher license ${lic.channel} for ${lic.principalId}`,
      );
      if (res && (res.changeRequest || res.status === "PENDING_APPROVAL")) {
        toast(t("securityGovernance.cipherToastRevokeQueued"), { tone: "info" });
      } else {
        toast(t("securityGovernance.cipherToastRevoked"), { tone: "warning" });
      }
      await loadAll();
    } catch (e) {
      setError(translateApiError(e, t));
    } finally {
      setBusyLicId("");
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
      case "CIPHER_LICENSE":
        return t("securityGovernance.kindCipherLicense");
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
                {edition !== "modern" && (
                  <option value="RESTRICTED_VIEW">{t("securityGovernance.kindRestrictedView")}</option>
                )}
                <option value="EGRESS_POLICY">{t("securityGovernance.kindEgress")}</option>
                <option value="SCIM_TOKEN">{t("securityGovernance.kindScim")}</option>
                <option value="AUDIT_RETENTION">{t("securityGovernance.kindRetention")}</option>
                <option value="ROLE_BINDING">{t("securityGovernance.kindRoleBinding")}</option>
                <option value="CIPHER_LICENSE">{t("securityGovernance.kindCipherLicense")}</option>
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
                                {rejectingKey === `sec:${req.id}` ? (
                                  <div className="inline-flex items-center gap-1">
                                    <Input
                                      value={rejectReason}
                                      onChange={(e) => setRejectReason(e.target.value)}
                                      placeholder="填写驳回原因 (1–500字)"
                                      className="h-7 w-[180px] text-[11.5px]"
                                      data-testid={`input-reject-secchg-${req.id}`}
                                    />
                                    <Button
                                      size="xs"
                                      variant="danger"
                                      loading={busyReqId === req.id}
                                      onClick={() => void handleDecideRequest(req, false, rejectReason)}
                                      data-testid={`confirm-reject-secchg-${req.id}`}
                                    >
                                      {t("securityGovernance.btnReject")}
                                    </Button>
                                    <Button
                                      size="xs"
                                      onClick={() => {
                                        setRejectingKey("");
                                        setRejectReason("");
                                      }}
                                    >
                                      ×
                                    </Button>
                                  </div>
                                ) : (
                                  <Button
                                    size="xs"
                                    icon={<XCircle size={11} />}
                                    loading={busyReqId === req.id}
                                    onClick={() => {
                                      setRejectingKey(`sec:${req.id}`);
                                      setRejectReason("");
                                    }}
                                    data-testid={`btn-reject-secchg-${req.id}`}
                                  >
                                    {t("securityGovernance.btnReject")}
                                  </Button>
                                )}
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
                            {rejectingKey === `exp:${job.id}` ? (
                              <div className="inline-flex items-center gap-1">
                                <Input
                                  value={rejectReason}
                                  onChange={(e) => setRejectReason(e.target.value)}
                                  placeholder="填写驳回原因 (1–500字)"
                                  className="h-7 w-[180px] text-[11.5px]"
                                  data-testid={`input-reject-export-${job.id}`}
                                />
                                <Button
                                  size="xs"
                                  variant="danger"
                                  loading={busyExportId === job.id}
                                  onClick={() => void handleDecideExport(job, false, rejectReason)}
                                >
                                  {t("governedExport.btnReject")}
                                </Button>
                                <Button
                                  size="xs"
                                  onClick={() => {
                                    setRejectingKey("");
                                    setRejectReason("");
                                  }}
                                >
                                  ×
                                </Button>
                              </div>
                            ) : (
                              <Button
                                size="xs"
                                loading={busyExportId === job.id}
                                onClick={() => {
                                  setRejectingKey(`exp:${job.id}`);
                                  setRejectReason("");
                                }}
                              >
                                {t("governedExport.btnReject")}
                              </Button>
                            )}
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
      {/* 4. Cipher Column Encryption & Decryption Channel Licenses */}
      <Card data-testid="cipher-licenses-panel">
        <CardHeader
          title={
            <div className="flex items-center gap-2">
              <KeyRound size={15} />
              <span>{t("securityGovernance.cipherLicensesTitle", { count: cipherLicenses.length })}</span>
            </div>
          }
          subtitle={t("securityGovernance.cipherLicensesSubtitle")}
        />
        <CardBody className="flex flex-col gap-4">
          <div
            className="rounded-xl border p-3.5 flex flex-col gap-3"
            style={{ background: "var(--bg-surface-muted)", borderColor: "var(--border-subtle)" }}
          >
            <div className="grid grid-cols-1 md:grid-cols-4 gap-3">
              <div>
                <FieldLabel required>{t("securityGovernance.cipherOntologyLabel")}</FieldLabel>
                <Input
                  className="w-full"
                  value={licOntology}
                  onChange={(e) => setLicOntology(e.target.value)}
                  data-testid="input-cipher-lic-ontology"
                />
              </div>
              <div>
                <FieldLabel required>{t("securityGovernance.cipherChannelLabel")}</FieldLabel>
                <Input
                  className="w-full"
                  value={licChannel}
                  onChange={(e) => setLicChannel(e.target.value)}
                  placeholder="pii_channel"
                  data-testid="input-cipher-lic-channel"
                />
              </div>
              <div>
                <FieldLabel required>{t("securityGovernance.cipherPrincipalKindLabel")}</FieldLabel>
                <Select
                  className="w-full"
                  value={licPrincipalKind}
                  onChange={(e) => setLicPrincipalKind(e.target.value as "USER" | "GROUP")}
                  data-testid="select-cipher-lic-kind"
                >
                  <option value="USER">{t("securityGovernance.cipherPrincipalUser")}</option>
                  <option value="GROUP">{t("securityGovernance.cipherPrincipalGroup")}</option>
                </Select>
              </div>
              <div>
                <FieldLabel required>{t("securityGovernance.cipherPrincipalIdLabel")}</FieldLabel>
                <Input
                  className="w-full"
                  value={licPrincipalId}
                  onChange={(e) => setLicPrincipalId(e.target.value)}
                  placeholder="alice"
                  data-testid="input-cipher-lic-principal"
                />
              </div>
            </div>

            <div className="grid grid-cols-1 md:grid-cols-3 gap-3 items-end">
              <div>
                <FieldLabel required>{t("securityGovernance.cipherPermissionsLabel")}</FieldLabel>
                <div className="flex items-center gap-4 pt-1.5">
                  <label className="inline-flex items-center gap-2 text-[12px] cursor-pointer">
                    <Switch
                      checked={licPermEncrypt}
                      onChange={setLicPermEncrypt}
                      data-testid="toggle-cipher-perm-encrypt"
                    />
                    <span>{t("securityGovernance.cipherPermEncrypt")}</span>
                  </label>
                  <label className="inline-flex items-center gap-2 text-[12px] cursor-pointer">
                    <Switch
                      checked={licPermDecrypt}
                      onChange={setLicPermDecrypt}
                      data-testid="toggle-cipher-perm-decrypt"
                    />
                    <span>{t("securityGovernance.cipherPermDecrypt")}</span>
                  </label>
                </div>
              </div>
              <div>
                <FieldLabel>{t("securityGovernance.cipherExpiresAtLabel")}</FieldLabel>
                <Input
                  className="w-full"
                  value={licExpiresAt}
                  onChange={(e) => setLicExpiresAt(e.target.value)}
                  placeholder="2027-01-01T00:00:00Z"
                  data-testid="input-cipher-lic-expires"
                />
              </div>
              <div>
                <FieldLabel>{t("securityGovernance.cipherJustificationLabel")}</FieldLabel>
                <Input
                  className="w-full"
                  value={licJustification}
                  onChange={(e) => setLicJustification(e.target.value)}
                  placeholder={t("securityGovernance.cipherJustificationPlaceholder")}
                  data-testid="input-cipher-lic-justification"
                />
              </div>
            </div>

            <div className="flex justify-end">
              <Button
                variant="primary"
                size="sm"
                icon={<KeyRound size={12} />}
                loading={grantingLic}
                disabled={
                  !licOntology.trim() ||
                  !licChannel.trim() ||
                  !licPrincipalId.trim() ||
                  (!licPermEncrypt && !licPermDecrypt)
                }
                onClick={() => void handleGrantCipherLicense()}
                data-testid="btn-grant-cipher-license"
              >
                {t("securityGovernance.cipherBtnGrant")}
              </Button>
            </div>
          </div>

          {cipherLicenses.length === 0 ? (
            <EmptyState title={t("securityGovernance.cipherLicensesEmpty")} />
          ) : (
            <div className="overflow-x-auto">
              <table className="w-full text-left border-collapse text-[12px]">
                <thead>
                  <tr
                    className="border-b"
                    style={{ borderColor: "var(--border-subtle)", color: "var(--text-muted)" }}
                  >
                    <th className="py-2 px-3">{t("securityGovernance.cipherColChannel")}</th>
                    <th className="py-2 px-3">{t("securityGovernance.cipherColPrincipal")}</th>
                    <th className="py-2 px-3">{t("securityGovernance.cipherColPerms")}</th>
                    <th className="py-2 px-3">{t("securityGovernance.cipherColExpires")}</th>
                    <th className="py-2 px-3">{t("securityGovernance.cipherColGrantedBy")}</th>
                    <th className="py-2 px-3 text-right">{t("securityGovernance.colActions")}</th>
                  </tr>
                </thead>
                <tbody>
                  {cipherLicenses.map((lic) => (
                    <tr
                      key={lic.id}
                      className="border-b"
                      style={{ borderColor: "var(--border-subtle)" }}
                      data-testid={`cipher-lic-row-${lic.id}`}
                    >
                      <td className="py-2.5 px-3 font-mono text-[11.5px]">
                        {lic.ontology} / <strong>{lic.channel}</strong>
                      </td>
                      <td className="py-2.5 px-3 font-mono text-[11.5px]">
                        <Badge tone="neutral">{lic.principalKind}</Badge> {lic.principalId}
                      </td>
                      <td className="py-2.5 px-3">
                        <div className="flex items-center gap-1 flex-wrap">
                          {(lic.permissions ?? []).map((p) => (
                            <Badge key={p} tone={p === "DECRYPT" ? "amber" : "blue"}>
                              {p === "DECRYPT"
                                ? t("securityGovernance.cipherPermDecrypt")
                                : t("securityGovernance.cipherPermEncrypt")}
                            </Badge>
                          ))}
                        </div>
                      </td>
                      <td className="py-2.5 px-3 font-mono text-[11px]" style={{ color: "var(--text-muted)" }}>
                        {lic.expiresAt ? lic.expiresAt.slice(0, 19).replace("T", " ") : t("securityGovernance.cipherNeverExpires")}
                      </td>
                      <td className="py-2.5 px-3 font-mono text-[11px]">{lic.grantedBy}</td>
                      <td className="py-2.5 px-3 text-right whitespace-nowrap">
                        <Button
                          size="xs"
                          icon={<Trash2 size={11} />}
                          loading={busyLicId === lic.id}
                          onClick={() => void handleRevokeCipherLicense(lic)}
                          data-testid={`btn-revoke-cipher-lic-${lic.id}`}
                        >
                          {t("securityGovernance.cipherBtnRevoke")}
                        </Button>
                      </td>
                    </tr>
                  ))}
                </tbody>
              </table>
            </div>
          )}
        </CardBody>
      </Card>
    </div>
  );
}
