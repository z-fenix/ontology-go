import React, { useCallback, useEffect, useState } from "react";
import {
  Building2,
  Gauge,
  PauseCircle,
  PlayCircle,
  Plus,
  RefreshCw,
  ShieldCheck,
  Trash2,
} from "lucide-react";
import { useTranslation } from "react-i18next";
import {
  getOrganizationQuota,
  listOrganizationLifecycleReceipts,
  offboardOrganization,
  onboardOrganization,
  resumeOrganization,
  suspendOrganization,
  updateOrganizationQuota,
  type SessionConfig,
} from "../api";
import type { OrganizationLifecycleReceipt, OrganizationQuota, OrganizationUsage } from "../types";
import {
  Badge,
  Button,
  Callout,
  Card,
  CardBody,
  CardHeader,
  EmptyState,
  Input,
  Modal,
  Textarea,
  useToast,
} from "../design-system";
import { translateApiError } from "../i18n/ontology";

export interface TenantOrgSummary {
  id: string;
  name: string;
  displayName: string;
  status: string;
  allowedOntologies?: string[];
  suspendedReason?: string;
}

export const TenantGovernancePanel: React.FC<{
  session: SessionConfig;
  orgs: TenantOrgSummary[];
  onChanged: () => void;
}> = ({ session, orgs, onChanged }) => {
  const { t } = useTranslation();
  const { toast } = useToast();

  const [selectedOrgId, setSelectedOrgId] = useState<string>(orgs[0]?.id || "default");
  const [quota, setQuota] = useState<OrganizationQuota | null>(null);
  const [usage, setUsage] = useState<OrganizationUsage | null>(null);
  const [warnings, setWarnings] = useState<string[]>([]);
  const [receipts, setReceipts] = useState<OrganizationLifecycleReceipt[]>([]);
  const [loading, setLoading] = useState(false);

  // Onboard modal state
  const [onboardOpen, setOnboardOpen] = useState(false);
  const [obForm, setObForm] = useState({
    id: "",
    name: "",
    displayName: "",
    allowedOntologies: "supply_chain",
    adminUsername: "",
    adminEmail: "",
    adminPassword: "",
    retentionDays: "180",
    justification: "",
  });
  const [obBusy, setObBusy] = useState(false);

  // Quota edit form state
  const [qEdit, setQEdit] = useState({
    maxObjects: "1000000",
    maxStorageMB: "10240",
    maxApiQps: "200",
    maxUsers: "500",
    maxDailyLlmCostCny: "500",
    warnThresholdPct: "80",
  });
  const [qBusy, setQBusy] = useState(false);

  // Suspend modal state
  const [suspendTarget, setSuspendTarget] = useState<string | null>(null);
  const [suspendReason, setSuspendReason] = useState("");
  const [lcBusy, setLcBusy] = useState(false);

  // HTTP 428 Offboard modal state
  const [offboardTarget, setOffboardTarget] = useState<string | null>(null);
  const [offboardConfirmId, setOffboardConfirmId] = useState("");
  const [offboardReason, setOffboardReason] = useState("");

  useEffect(() => {
    if (orgs.length > 0 && !orgs.some((o) => o.id === selectedOrgId)) {
      setSelectedOrgId(orgs[0].id);
    }
  }, [orgs, selectedOrgId]);

  const loadGovernance = useCallback(async () => {
    if (!selectedOrgId) return;
    setLoading(true);
    try {
      const [qRes, rRes] = await Promise.all([
        getOrganizationQuota(session, selectedOrgId),
        listOrganizationLifecycleReceipts(session, selectedOrgId),
      ]);
      setQuota(qRes.quota);
      setUsage(qRes.usage);
      setWarnings(qRes.warnings || []);
      setReceipts(rRes);
      setQEdit({
        maxObjects: String(qRes.quota.maxObjects),
        maxStorageMB: String(Math.round(qRes.quota.maxStorageBytes / (1024 * 1024))),
        maxApiQps: String(qRes.quota.maxApiQps),
        maxUsers: String(qRes.quota.maxUsers),
        maxDailyLlmCostCny: String(qRes.quota.maxDailyLlmCostCny),
        warnThresholdPct: String(qRes.quota.warnThresholdPct),
      });
    } catch {
      // Non-fatal: tenant org admin or uninitialized org
    } finally {
      setLoading(false);
    }
  }, [session, selectedOrgId]);

  useEffect(() => {
    void loadGovernance();
  }, [loadGovernance]);

  const statusTone = (st?: string): "green" | "amber" | "red" | "neutral" => {
    switch ((st || "ACTIVE").toUpperCase()) {
      case "ACTIVE":
        return "green";
      case "SUSPENDED":
        return "amber";
      case "OFFBOARDED":
        return "red";
      default:
        return "neutral";
    }
  };

  const statusText = (st?: string): string => {
    switch ((st || "ACTIVE").toUpperCase()) {
      case "ACTIVE":
        return t("tenantLifecycle.statusActive");
      case "SUSPENDED":
        return t("tenantLifecycle.statusSuspended");
      case "OFFBOARDED":
        return t("tenantLifecycle.statusOffboarded");
      case "DISABLED":
        return t("tenantLifecycle.statusDisabled");
      default:
        return st || "ACTIVE";
    }
  };

  const actionText = (act: string): string => {
    switch (act.toUpperCase()) {
      case "ONBOARD":
        return t("tenantLifecycle.actionOnboard");
      case "SUSPEND":
        return t("tenantLifecycle.actionSuspend");
      case "RESUME":
        return t("tenantLifecycle.actionResume");
      case "OFFBOARD":
        return t("tenantLifecycle.actionOffboard");
      default:
        return act;
    }
  };

  const handleOnboard = async () => {
    setObBusy(true);
    try {
      const id = obForm.id.trim() || obForm.name.trim();
      const onts = obForm.allowedOntologies
        .split(",")
        .map((s) => s.trim())
        .filter(Boolean);
      await onboardOrganization(session, {
        id,
        name: obForm.name.trim() || id,
        displayName: obForm.displayName.trim() || id,
        allowedOntologies: onts,
        adminUsername: obForm.adminUsername.trim(),
        adminEmail: obForm.adminEmail.trim() || undefined,
        adminPassword: obForm.adminPassword,
        retentionDays: Math.max(180, Number(obForm.retentionDays) || 180),
        justification: obForm.justification.trim() || undefined,
      });
      toast(t("tenantLifecycle.toastOnboarded", { id }), { tone: "success" });
      setOnboardOpen(false);
      setObForm({
        id: "",
        name: "",
        displayName: "",
        allowedOntologies: "supply_chain",
        adminUsername: "",
        adminEmail: "",
        adminPassword: "",
        retentionDays: "180",
        justification: "",
      });
      setSelectedOrgId(id);
      onChanged();
      void loadGovernance();
    } catch (e) {
      toast(translateApiError(e, t), { tone: "danger" });
    } finally {
      setObBusy(false);
    }
  };

  const handleSaveQuota = async () => {
    setQBusy(true);
    try {
      await updateOrganizationQuota(session, selectedOrgId, {
        maxObjects: Math.max(0, Number(qEdit.maxObjects) || 0),
        maxStorageBytes: Math.max(0, Number(qEdit.maxStorageMB) || 0) * 1024 * 1024,
        maxApiQps: Math.max(0, Number(qEdit.maxApiQps) || 0),
        maxUsers: Math.max(0, Number(qEdit.maxUsers) || 0),
        maxDailyLlmCostCny: Math.max(0, Number(qEdit.maxDailyLlmCostCny) || 0),
        warnThresholdPct: Math.min(100, Math.max(1, Number(qEdit.warnThresholdPct) || 80)),
      });
      toast(t("tenantLifecycle.toastQuotaSaved", { orgId: selectedOrgId }), { tone: "success" });
      void loadGovernance();
    } catch (e) {
      toast(translateApiError(e, t), { tone: "danger" });
    } finally {
      setQBusy(false);
    }
  };

  const handleSuspend = async () => {
    if (!suspendTarget) return;
    setLcBusy(true);
    try {
      const res = await suspendOrganization(session, suspendTarget, suspendReason.trim());
      toast(
        t("tenantLifecycle.toastSuspended", {
          orgId: suspendTarget,
          sessions: res.revoked?.sessions ?? 0,
          pats: res.revoked?.pats ?? 0,
        }),
        { tone: "warning" },
      );
      setSuspendTarget(null);
      setSuspendReason("");
      onChanged();
      void loadGovernance();
    } catch (e) {
      toast(translateApiError(e, t), { tone: "danger" });
    } finally {
      setLcBusy(false);
    }
  };

  const handleResume = async (orgId: string) => {
    setLcBusy(true);
    try {
      await resumeOrganization(session, orgId, "resumed via console");
      toast(t("tenantLifecycle.toastResumed", { orgId }), { tone: "success" });
      onChanged();
      void loadGovernance();
    } catch (e) {
      toast(translateApiError(e, t), { tone: "danger" });
    } finally {
      setLcBusy(false);
    }
  };

  const handleOffboard = async () => {
    if (!offboardTarget) return;
    setLcBusy(true);
    try {
      await offboardOrganization(session, offboardTarget, offboardConfirmId.trim(), offboardReason.trim());
      toast(t("tenantLifecycle.toastOffboarded", { orgId: offboardTarget }), { tone: "success" });
      setOffboardTarget(null);
      setOffboardConfirmId("");
      setOffboardReason("");
      onChanged();
      void loadGovernance();
    } catch (e) {
      toast(translateApiError(e, t), { tone: "danger" });
    } finally {
      setLcBusy(false);
    }
  };

  return (
    <div className="space-y-4" data-testid="tenant-governance-panel">
      {/* Header & Org Lifecycle Actions */}
      <Card>
        <CardHeader
          title={
            <>
              <Building2 size={14} style={{ color: "var(--accent)" }} />
              {t("tenantLifecycle.panelTitle")}
            </>
          }
          subtitle={t("tenantLifecycle.panelSubtitle")}
          action={
            <div className="flex items-center gap-2">
              <Button size="xs" icon={<RefreshCw size={11} />} loading={loading} onClick={() => void loadGovernance()}>
                {t("common.refresh")}
              </Button>
              <Button
                size="xs"
                variant="primary"
                icon={<Plus size={11} />}
                onClick={() => setOnboardOpen(true)}
                data-testid="tenant-onboard-open-btn"
              >
                {t("tenantLifecycle.btnOnboard")}
              </Button>
            </div>
          }
        />
        <CardBody className="space-y-3">
          <div className="grid grid-cols-1 md:grid-cols-2 lg:grid-cols-3 gap-2.5">
            {orgs.map((o) => {
              const active = o.id === selectedOrgId;
              const st = (o.status || "ACTIVE").toUpperCase();
              return (
                <div
                  key={o.id}
                  onClick={() => setSelectedOrgId(o.id)}
                  className="rounded-lg border p-3 space-y-2 cursor-pointer transition-colors"
                  style={{
                    borderColor: active ? "var(--accent)" : "var(--border-subtle)",
                    background: active ? "var(--accent-bg, rgba(37, 99, 235, 0.05))" : "var(--bg-surface-muted)",
                  }}
                  data-testid={`tenant-org-card-${o.id}`}
                >
                  <div className="flex items-center justify-between gap-2">
                    <div className="min-w-0">
                      <div className="font-semibold text-[13px] truncate">{o.displayName || o.name}</div>
                      <div className="font-mono-num text-[11px]" style={{ color: "var(--text-muted)" }}>
                        org:{o.id}
                      </div>
                    </div>
                    <Badge tone={statusTone(st)}>{statusText(st)}</Badge>
                  </div>
                  {o.id !== "default" && st !== "OFFBOARDED" && (
                    <div className="flex items-center gap-1.5 flex-wrap pt-1" onClick={(e) => e.stopPropagation()}>
                      {st === "SUSPENDED" ? (
                        <Button
                          size="xs"
                          icon={<PlayCircle size={11} />}
                          loading={lcBusy}
                          onClick={() => void handleResume(o.id)}
                          data-testid={`tenant-resume-btn-${o.id}`}
                        >
                          {t("tenantLifecycle.btnResume")}
                        </Button>
                      ) : (
                        <Button
                          size="xs"
                          icon={<PauseCircle size={11} />}
                          onClick={() => {
                            setSuspendTarget(o.id);
                            setSuspendReason("");
                          }}
                          data-testid={`tenant-suspend-btn-${o.id}`}
                        >
                          {t("tenantLifecycle.btnSuspend")}
                        </Button>
                      )}
                      <Button
                        size="xs"
                        variant="danger"
                        icon={<Trash2 size={11} />}
                        onClick={() => {
                          setOffboardTarget(o.id);
                          setOffboardConfirmId("");
                          setOffboardReason("");
                        }}
                        data-testid={`tenant-offboard-btn-${o.id}`}
                      >
                        {t("tenantLifecycle.btnOffboard")}
                      </Button>
                    </div>
                  )}
                </div>
              );
            })}
          </div>
        </CardBody>
      </Card>

      {/* Quota Ceilings & Live Usage Metering */}
      {quota && usage && (
        <Card data-testid="tenant-quota-card">
          <CardHeader
            title={
              <>
                <Gauge size={14} style={{ color: "var(--accent)" }} />
                {t("tenantLifecycle.quotaCardTitle", { orgId: selectedOrgId })}
              </>
            }
            action={
              warnings.length > 0 ? (
                <Badge tone="amber">{warnings.join(", ")}</Badge>
              ) : (
                <Badge tone="green">{t("tenantLifecycle.statusActive")}</Badge>
              )
            }
          />
          <CardBody className="space-y-3">
            <div className="grid grid-cols-2 md:grid-cols-5 gap-2.5">
              <div className="rounded-lg border p-2.5" style={{ borderColor: "var(--border-subtle)" }}>
                <div className="text-[11px]" style={{ color: "var(--text-muted)" }}>{t("tenantLifecycle.usageObjects")}</div>
                <div className="text-[15px] font-bold font-mono-num mt-0.5">
                  {usage.objects} / {quota.maxObjects || "∞"}
                </div>
              </div>
              <div className="rounded-lg border p-2.5" style={{ borderColor: "var(--border-subtle)" }}>
                <div className="text-[11px]" style={{ color: "var(--text-muted)" }}>{t("tenantLifecycle.usageStorage")}</div>
                <div className="text-[15px] font-bold font-mono-num mt-0.5">
                  {(usage.storageBytes / (1024 * 1024)).toFixed(1)} / {Math.round(quota.maxStorageBytes / (1024 * 1024))} MB
                </div>
              </div>
              <div className="rounded-lg border p-2.5" style={{ borderColor: "var(--border-subtle)" }}>
                <div className="text-[11px]" style={{ color: "var(--text-muted)" }}>{t("tenantLifecycle.usageUsers")}</div>
                <div className="text-[15px] font-bold font-mono-num mt-0.5">
                  {usage.users} / {quota.maxUsers || "∞"}
                </div>
              </div>
              <div className="rounded-lg border p-2.5" style={{ borderColor: "var(--border-subtle)" }}>
                <div className="text-[11px]" style={{ color: "var(--text-muted)" }}>{t("tenantLifecycle.usageLlmCost")}</div>
                <div className="text-[15px] font-bold font-mono-num mt-0.5">
                  ¥{usage.dailyLlmCostCny.toFixed(2)} / ¥{quota.maxDailyLlmCostCny}
                </div>
              </div>
              <div className="rounded-lg border p-2.5" style={{ borderColor: "var(--border-subtle)" }}>
                <div className="text-[11px]" style={{ color: "var(--text-muted)" }}>{t("tenantLifecycle.usageSessions")}</div>
                <div className="text-[15px] font-bold font-mono-num mt-0.5">
                  {usage.activeSessions} / {usage.activePats}
                </div>
              </div>
            </div>

            <div className="grid grid-cols-2 md:grid-cols-6 gap-2 pt-1 items-end">
              <div>
                <div className="text-[11px] mb-1" style={{ color: "var(--text-muted)" }}>{t("tenantLifecycle.quotaMaxObjects")}</div>
                <Input value={qEdit.maxObjects} onChange={(e) => setQEdit({ ...qEdit, maxObjects: e.target.value })} />
              </div>
              <div>
                <div className="text-[11px] mb-1" style={{ color: "var(--text-muted)" }}>{t("tenantLifecycle.quotaMaxStorage")}</div>
                <Input value={qEdit.maxStorageMB} onChange={(e) => setQEdit({ ...qEdit, maxStorageMB: e.target.value })} />
              </div>
              <div>
                <div className="text-[11px] mb-1" style={{ color: "var(--text-muted)" }}>{t("tenantLifecycle.quotaMaxQps")}</div>
                <Input value={qEdit.maxApiQps} onChange={(e) => setQEdit({ ...qEdit, maxApiQps: e.target.value })} />
              </div>
              <div>
                <div className="text-[11px] mb-1" style={{ color: "var(--text-muted)" }}>{t("tenantLifecycle.quotaMaxUsers")}</div>
                <Input value={qEdit.maxUsers} onChange={(e) => setQEdit({ ...qEdit, maxUsers: e.target.value })} />
              </div>
              <div>
                <div className="text-[11px] mb-1" style={{ color: "var(--text-muted)" }}>{t("tenantLifecycle.quotaMaxLlmCost")}</div>
                <Input value={qEdit.maxDailyLlmCostCny} onChange={(e) => setQEdit({ ...qEdit, maxDailyLlmCostCny: e.target.value })} />
              </div>
              <div>
                <Button size="sm" variant="primary" loading={qBusy} onClick={() => void handleSaveQuota()} data-testid="tenant-save-quota-btn">
                  {t("tenantLifecycle.btnSaveQuota")}
                </Button>
              </div>
            </div>
          </CardBody>
        </Card>
      )}

      {/* Immutable Organization Lifecycle Receipts */}
      <Card data-testid="tenant-receipts-card">
        <CardHeader
          title={
            <>
              <ShieldCheck size={14} style={{ color: "var(--accent)" }} />
              {t("tenantLifecycle.receiptsTitle")}
            </>
          }
          action={<Badge mono>{receipts.length}</Badge>}
        />
        <CardBody>
          {receipts.length === 0 ? (
            <EmptyState
              icon={<ShieldCheck size={18} style={{ color: "var(--text-muted)" }} />}
              title={t("tenantLifecycle.receiptsTitle")}
              description={t("tenantLifecycle.receiptsEmpty")}
            />
          ) : (
            <div className="overflow-x-auto rounded-lg border" style={{ borderColor: "var(--border-subtle)" }}>
              <table className="w-full text-[12px]">
                <thead>
                  <tr className="border-b text-left" style={{ background: "var(--bg-surface-muted)", borderColor: "var(--border-subtle)" }}>
                    <th className="px-3 py-2 whitespace-nowrap">{t("tenantLifecycle.colReceiptAction")}</th>
                    <th className="px-3 py-2 whitespace-nowrap">{t("tenantLifecycle.colReceiptOrg")}</th>
                    <th className="px-3 py-2 whitespace-nowrap">{t("tenantLifecycle.colReceiptActor")}</th>
                    <th className="px-3 py-2 whitespace-nowrap">{t("tenantLifecycle.colReceiptReason")}</th>
                    <th className="px-3 py-2 whitespace-nowrap">{t("tenantLifecycle.colReceiptHash")}</th>
                  </tr>
                </thead>
                <tbody>
                  {receipts.map((rec) => (
                    <tr key={rec.id} className="border-b last:border-b-0" style={{ borderColor: "var(--border-subtle)" }}>
                      <td className="px-3 py-2 whitespace-nowrap">
                        <Badge tone={rec.action === "OFFBOARD" ? "red" : rec.action === "SUSPEND" ? "amber" : "green"}>
                          {actionText(rec.action)}
                        </Badge>
                      </td>
                      <td className="px-3 py-2 font-mono-num whitespace-nowrap">{rec.orgId}</td>
                      <td className="px-3 py-2 font-mono-num whitespace-nowrap">{rec.actorId}</td>
                      <td className="px-3 py-2">{rec.justification}</td>
                      <td className="px-3 py-2 font-mono-num text-[11px]">{rec.receiptHash.slice(0, 16)}…</td>
                    </tr>
                  ))}
                </tbody>
              </table>
            </div>
          )}
        </CardBody>
      </Card>

      {/* Atomic Onboard Modal */}
      <Modal
        open={onboardOpen}
        onClose={() => setOnboardOpen(false)}
        title={t("tenantLifecycle.onboardModalTitle")}
        footer={
          <>
            <Button onClick={() => setOnboardOpen(false)}>{t("common.cancel")}</Button>
            <Button
              variant="primary"
              loading={obBusy}
              disabled={!obForm.id.trim() || !obForm.adminUsername.trim() || obForm.adminPassword.length < 8}
              onClick={() => void handleOnboard()}
              data-testid="tenant-onboard-submit-btn"
            >
              {t("tenantLifecycle.btnConfirmOnboard")}
            </Button>
          </>
        }
      >
        <div className="grid grid-cols-1 md:grid-cols-2 gap-3">
          <div>
            <div className="text-[12px] font-medium mb-1">{t("tenantLifecycle.fieldOrgId")}</div>
            <Input value={obForm.id} onChange={(e) => setObForm({ ...obForm, id: e.target.value })} placeholder="org-acme" data-testid="onboard-org-id" />
          </div>
          <div>
            <div className="text-[12px] font-medium mb-1">{t("tenantLifecycle.fieldOrgDisplay")}</div>
            <Input value={obForm.displayName} onChange={(e) => setObForm({ ...obForm, displayName: e.target.value })} placeholder="Acme Corp" data-testid="onboard-org-display" />
          </div>
          <div>
            <div className="text-[12px] font-medium mb-1">{t("tenantLifecycle.fieldAdminUser")}</div>
            <Input value={obForm.adminUsername} onChange={(e) => setObForm({ ...obForm, adminUsername: e.target.value })} placeholder="acme_admin" data-testid="onboard-admin-user" />
          </div>
          <div>
            <div className="text-[12px] font-medium mb-1">{t("tenantLifecycle.fieldAdminEmail")}</div>
            <Input value={obForm.adminEmail} onChange={(e) => setObForm({ ...obForm, adminEmail: e.target.value })} placeholder="admin@acme.com" />
          </div>
          <div>
            <div className="text-[12px] font-medium mb-1">{t("tenantLifecycle.fieldAdminPassword")}</div>
            <Input type="password" value={obForm.adminPassword} onChange={(e) => setObForm({ ...obForm, adminPassword: e.target.value })} data-testid="onboard-admin-pass" />
          </div>
          <div>
            <div className="text-[12px] font-medium mb-1">{t("tenantLifecycle.fieldRetentionDays")}</div>
            <Input value={obForm.retentionDays} onChange={(e) => setObForm({ ...obForm, retentionDays: e.target.value })} />
          </div>
          <div className="md:col-span-2">
            <div className="text-[12px] font-medium mb-1">{t("tenantLifecycle.fieldOntologies")}</div>
            <Input value={obForm.allowedOntologies} onChange={(e) => setObForm({ ...obForm, allowedOntologies: e.target.value })} />
          </div>
          <div className="md:col-span-2">
            <div className="text-[12px] font-medium mb-1">{t("tenantLifecycle.fieldJustification")}</div>
            <Input value={obForm.justification} onChange={(e) => setObForm({ ...obForm, justification: e.target.value })} />
          </div>
        </div>
      </Modal>

      {/* Suspend Modal */}
      <Modal
        open={Boolean(suspendTarget)}
        onClose={() => setSuspendTarget(null)}
        title={t("tenantLifecycle.suspendModalTitle", { orgId: suspendTarget || "" })}
        footer={
          <>
            <Button onClick={() => setSuspendTarget(null)}>{t("common.cancel")}</Button>
            <Button variant="danger" loading={lcBusy} onClick={() => void handleSuspend()} data-testid="tenant-suspend-confirm-btn">
              {t("tenantLifecycle.btnConfirmSuspend")}
            </Button>
          </>
        }
      >
        <div className="space-y-3">
          <Callout tone="warning">{t("tenantLifecycle.suspendModalWarning")}</Callout>
          <div>
            <div className="text-[12px] font-medium mb-1">{t("tenantLifecycle.suspendReasonLabel")}</div>
            <Input value={suspendReason} onChange={(e) => setSuspendReason(e.target.value)} data-testid="tenant-suspend-reason-input" />
          </div>
        </div>
      </Modal>

      {/* HTTP 428 Offboard Modal */}
      <Modal
        open={Boolean(offboardTarget)}
        onClose={() => setOffboardTarget(null)}
        title={t("tenantLifecycle.offboardModalTitle")}
        footer={
          <>
            <Button onClick={() => setOffboardTarget(null)}>{t("common.cancel")}</Button>
            <Button
              variant="danger"
              loading={lcBusy}
              disabled={offboardConfirmId.trim() !== offboardTarget || !offboardReason.trim()}
              onClick={() => void handleOffboard()}
              data-testid="tenant-offboard-confirm-btn"
            >
              {t("tenantLifecycle.btnConfirmOffboard")}
            </Button>
          </>
        }
      >
        <div className="space-y-3">
          <Callout tone="danger">{t("tenantLifecycle.offboardModalWarning")}</Callout>
          <div>
            <div className="text-[12px] font-medium mb-1">
              {t("tenantLifecycle.offboardConfirmIdLabel", { orgId: offboardTarget || "" })}
            </div>
            <Input value={offboardConfirmId} onChange={(e) => setOffboardConfirmId(e.target.value)} data-testid="tenant-offboard-id-input" />
          </div>
          <div>
            <div className="text-[12px] font-medium mb-1">{t("tenantLifecycle.offboardJustificationLabel")}</div>
            <Textarea rows={3} value={offboardReason} onChange={(e) => setOffboardReason(e.target.value)} data-testid="tenant-offboard-reason-input" />
          </div>
        </div>
      </Modal>
    </div>
  );
};
