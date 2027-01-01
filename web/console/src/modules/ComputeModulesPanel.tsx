import {
  Activity,
  Box,
  Cpu,
  KeyRound,
  Play,
  Plus,
  RefreshCw,
  RotateCcw,
  Server,
  Square,
  Terminal,
  Trash2,
} from "lucide-react";
import { useCallback, useEffect, useMemo, useState } from "react";
import { useTranslation } from "react-i18next";
import {
  deleteComputeModule,
  getComputeModule,
  getComputeModuleLogs,
  listComputeModules,
  restartComputeModule,
  rotateComputeModuleToken,
  scaleComputeModule,
  startComputeModule,
  stopComputeModule,
  upsertComputeModule,
  type SessionConfig,
} from "../api";
import {
  Badge,
  Button,
  Callout,
  Card,
  CardBody,
  CardHeader,
  Drawer,
  EmptyState,
  FieldLabel,
  Input,
  KpiCard,
  Modal,
  Select,
  Spinner,
  Switch,
  Textarea,
  useToast,
  type BadgeTone,
} from "../design-system";
import { translateApiError } from "../i18n/ontology";
import type {
  ComputeModule,
  FunctionHostAuditEvent,
  FunctionHostDriver,
} from "../types";

export interface ComputeModulesPanelProps {
  session: SessionConfig;
}

function moduleStatusTone(status: string): BadgeTone {
  switch (status.toUpperCase()) {
    case "RUNNING":
      return "green";
    case "DEGRADED":
    case "DEPLOYING":
      return "amber";
    case "FAILED":
      return "red";
    default:
      return "neutral";
  }
}

function replicaStatusTone(status: string): BadgeTone {
  switch (status.toUpperCase()) {
    case "HEALTHY":
      return "green";
    case "STARTING":
    case "RESTARTING":
      return "amber";
    case "UNHEALTHY":
      return "red";
    default:
      return "neutral";
  }
}

function formatTs(ts?: string): string {
  if (!ts) return "—";
  const d = new Date(ts);
  if (Number.isNaN(d.getTime())) return ts;
  return d.toLocaleString();
}

export function ComputeModulesPanel({ session }: ComputeModulesPanelProps) {
  const { t } = useTranslation();
  const { toast } = useToast();

  const [modules, setModules] = useState<ComputeModule[]>([]);
  const [availableDrivers, setAvailableDrivers] = useState<FunctionHostDriver[]>([]);
  const [selectedName, setSelectedName] = useState<string>("");
  const [selectedMod, setSelectedMod] = useState<ComputeModule | null>(null);
  const [auditEvents, setAuditEvents] = useState<FunctionHostAuditEvent[]>([]);
  const [loading, setLoading] = useState(false);
  const [busy, setBusy] = useState<string>("");
  const [error, setError] = useState<string>("");

  // Scale control state
  const [scaleTarget, setScaleTarget] = useState<number>(1);

  // Create/Edit modal state
  const [modalOpen, setModalOpen] = useState(false);
  const [editingExisting, setEditingExisting] = useState(false);
  const [formName, setFormName] = useState("");
  const [formDisplayName, setFormDisplayName] = useState("");
  const [formDesc, setFormDesc] = useState("");
  const [formDriver, setFormDriver] = useState<FunctionHostDriver>("EXTERNAL");
  const [formImageRef, setFormImageRef] = useState("");
  const [formExternalUrl, setFormExternalUrl] = useState("");
  const [formPort, setFormPort] = useState(8080);
  const [formHealthPath, setFormHealthPath] = useState("/healthz");
  const [formReplicas, setFormReplicas] = useState(1);
  const [formPrincipal, setFormPrincipal] = useState("");
  const [formCpu, setFormCpu] = useState(500);
  const [formMemory, setFormMemory] = useState(512);
  const [formStartNow, setFormStartNow] = useState(true);

  // Logs drawer state
  const [logsOpen, setLogsOpen] = useState(false);
  const [logsContent, setLogsContent] = useState("");
  const [logsLoading, setLogsLoading] = useState(false);

  const labelModuleStatus = (st: string) => {
    switch (st.toUpperCase()) {
      case "RUNNING":
        return t("functionHosting.computeModules.statusRunning");
      case "DEGRADED":
        return t("functionHosting.computeModules.statusDegraded");
      case "STOPPED":
        return t("functionHosting.computeModules.statusStopped");
      case "FAILED":
        return t("functionHosting.computeModules.statusFailed");
      case "DEPLOYING":
        return t("functionHosting.computeModules.statusDeploying");
      default:
        return st;
    }
  };

  const labelReplicaStatus = (st: string) => {
    switch (st.toUpperCase()) {
      case "HEALTHY":
        return t("functionHosting.computeModules.replicaHealthy");
      case "UNHEALTHY":
        return t("functionHosting.computeModules.replicaUnhealthy");
      case "STARTING":
        return t("functionHosting.computeModules.replicaStarting");
      case "RESTARTING":
        return t("functionHosting.computeModules.replicaRestarting");
      case "STOPPED":
        return t("functionHosting.computeModules.replicaStopped");
      default:
        return st;
    }
  };

  const loadDetail = useCallback(
    async (name: string) => {
      if (!name) {
        setSelectedMod(null);
        setAuditEvents([]);
        return;
      }
      try {
        const res = await getComputeModule(session, name);
        setSelectedMod(res.module);
        setAuditEvents(res.audit);
        setScaleTarget(res.module.desiredReplicas);
      } catch (e) {
        setError(translateApiError(e, t));
      }
    },
    [session, t],
  );

  const loadList = useCallback(
    async (prefer?: string) => {
      setLoading(true);
      setError("");
      try {
        const res = await listComputeModules(session);
        setModules(res.modules);
        setAvailableDrivers(res.availableDrivers);
        const next =
          prefer && res.modules.some((m) => m.moduleName === prefer)
            ? prefer
            : selectedName && res.modules.some((m) => m.moduleName === selectedName)
              ? selectedName
              : res.modules[0]?.moduleName || "";
        setSelectedName(next);
        if (next) {
          await loadDetail(next);
        } else {
          setSelectedMod(null);
          setAuditEvents([]);
        }
      } catch (e) {
        setError(translateApiError(e, t));
      } finally {
        setLoading(false);
      }
    },
    [session, selectedName, loadDetail, t],
  );

  useEffect(() => {
    void loadList();
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [session.ontology, session.branch, session.actor, session.token]);

  const kpis = useMemo(() => {
    let running = 0;
    let healthyReplicas = 0;
    let totalComputeSec = 0;
    for (const m of modules) {
      if (m.status === "RUNNING" || m.status === "DEGRADED") running++;
      totalComputeSec += m.accumulatedComputeSeconds || 0;
      for (const r of m.replicas ?? []) {
        if (r.status === "HEALTHY") healthyReplicas++;
      }
    }
    return {
      total: modules.length,
      running,
      healthyReplicas,
      totalComputeSec: Math.round(totalComputeSec * 10) / 10,
    };
  }, [modules]);

  const openModal = (existing?: ComputeModule) => {
    if (existing) {
      setEditingExisting(true);
      setFormName(existing.moduleName);
      setFormDisplayName(existing.displayName || "");
      setFormDesc(existing.description || "");
      setFormDriver(existing.driver);
      setFormImageRef(existing.imageRef || "");
      setFormExternalUrl(existing.externalUrl || "");
      setFormPort(existing.containerPort || 8080);
      setFormHealthPath(existing.healthPath || "/healthz");
      setFormReplicas(existing.desiredReplicas ?? 1);
      setFormPrincipal(existing.principalId || "");
      setFormCpu(existing.cpuMillicores || 500);
      setFormMemory(existing.memoryMb || 512);
      setFormStartNow(false);
    } else {
      setEditingExisting(false);
      setFormName("");
      setFormDisplayName("");
      setFormDesc("");
      setFormDriver(availableDrivers.includes("DOCKER") ? "DOCKER" : "EXTERNAL");
      setFormImageRef("");
      setFormExternalUrl("");
      setFormPort(8080);
      setFormHealthPath("/healthz");
      setFormReplicas(1);
      setFormPrincipal("");
      setFormCpu(500);
      setFormMemory(512);
      setFormStartNow(true);
    }
    setModalOpen(true);
  };

  const handleSave = async () => {
    const name = formName.trim();
    if (!name || !formPrincipal.trim()) return;
    setBusy("save");
    try {
      const saved = await upsertComputeModule(session, name, {
        displayName: formDisplayName.trim() || name,
        description: formDesc.trim(),
        driver: formDriver,
        imageRef: formImageRef.trim(),
        externalUrl: formExternalUrl.trim(),
        containerPort: formPort,
        healthPath: formHealthPath.trim() || "/healthz",
        desiredReplicas: formReplicas,
        cpuMillicores: formCpu,
        memoryMb: formMemory,
        principalId: formPrincipal.trim(),
        startImmediately: formStartNow,
      });
      toast(t("functionHosting.computeModules.savedToast", { name: saved.moduleName }), { tone: "success" });
      setModalOpen(false);
      await loadList(saved.moduleName);
    } catch (e) {
      toast(translateApiError(e, t), { tone: "danger" });
    } finally {
      setBusy("");
    }
  };

  const runAction = async (kind: string, fn: () => Promise<ComputeModule>, toastKey: string, extra?: Record<string, unknown>) => {
    if (!selectedMod) return;
    setBusy(kind);
    try {
      const updated = await fn();
      setSelectedMod(updated);
      setScaleTarget(updated.desiredReplicas);
      toast(t(toastKey, { name: updated.moduleName, ...(extra ?? {}) }), { tone: "success" });
      await loadList(updated.moduleName);
    } catch (e) {
      toast(translateApiError(e, t), { tone: "danger" });
    } finally {
      setBusy("");
    }
  };

  const handleDelete = async () => {
    if (!selectedMod) return;
    setBusy("delete");
    try {
      await deleteComputeModule(session, selectedMod.moduleName);
      toast(t("functionHosting.computeModules.deletedToast", { name: selectedMod.moduleName }), { tone: "success" });
      await loadList("");
    } catch (e) {
      toast(translateApiError(e, t), { tone: "danger" });
    } finally {
      setBusy("");
    }
  };

  const handleOpenLogs = async () => {
    if (!selectedMod) return;
    setLogsOpen(true);
    setLogsLoading(true);
    setLogsContent("");
    try {
      const res = await getComputeModuleLogs(session, selectedMod.moduleName, 200);
      setLogsContent(res.logs || "");
    } catch (e) {
      setLogsContent(translateApiError(e, t));
    } finally {
      setLogsLoading(false);
    }
  };

  return (
    <div className="flex flex-col gap-4" data-testid="compute-modules-panel">
      {/* Header Actions */}
      <div className="flex flex-wrap items-center justify-between gap-2">
        <div>
          <h2 className="text-[15px] font-semibold m-0" style={{ color: "var(--text-primary)" }}>
            {t("functionHosting.computeModules.title")}
          </h2>
          <p className="text-[12px] mt-0.5 m-0" style={{ color: "var(--text-muted)" }}>
            {t("functionHosting.computeModules.subtitle")}
          </p>
        </div>
        <div className="flex items-center gap-2">
          <Button
            size="sm"
            variant="default"
            icon={<RefreshCw size={13} />}
            loading={loading}
            onClick={() => void loadList(selectedName)}
            data-testid="compute-refresh-btn"
          >
            {t("functionHosting.btnRefresh")}
          </Button>
          <Button
            size="sm"
            variant="primary"
            icon={<Plus size={13} />}
            onClick={() => openModal()}
            data-testid="compute-new-module-btn"
          >
            {t("functionHosting.computeModules.btnCreate")}
          </Button>
        </div>
      </div>

      {error && <Callout tone="danger">{error}</Callout>}

      {/* KPI Strip */}
      <div className="grid grid-cols-2 lg:grid-cols-4 gap-3">
        <KpiCard
          label={t("functionHosting.computeModules.kpiTotal")}
          value={kpis.total}
          badge={<Server size={14} style={{ color: "var(--accent)" }} />}
        />
        <KpiCard
          label={t("functionHosting.computeModules.kpiRunning")}
          value={kpis.running}
          valueColor="var(--success)"
          badge={<Activity size={14} style={{ color: "var(--success)" }} />}
        />
        <KpiCard
          label={t("functionHosting.computeModules.kpiHealthyReplicas")}
          value={kpis.healthyReplicas}
          badge={<Box size={14} style={{ color: "var(--accent)" }} />}
        />
        <KpiCard
          label={t("functionHosting.computeModules.kpiComputeSeconds")}
          value={kpis.totalComputeSec}
          badge={<Cpu size={14} style={{ color: "var(--warning)" }} />}
        />
      </div>

      {/* Split Workspace */}
      <div className="grid grid-cols-1 lg:grid-cols-12 gap-4 items-start">
        <Card className="lg:col-span-4">
          <CardHeader
            title={
              <span className="flex items-center gap-1.5">
                <Server size={14} style={{ color: "var(--accent)" }} />
                {t("functionHosting.computeModules.kpiTotal")}
                <Badge tone="neutral" mono>{modules.length}</Badge>
              </span>
            }
          />
          <CardBody className="p-2.5 flex flex-col gap-2">
            {loading && modules.length === 0 ? (
              <div className="py-8 flex justify-center">
                <Spinner label={t("common.loading")} />
              </div>
            ) : modules.length === 0 ? (
              <EmptyState
                icon={<Server size={20} />}
                title={t("functionHosting.computeModules.emptyTitle")}
                description={t("functionHosting.computeModules.emptyDesc")}
                action={
                  <Button variant="primary" size="sm" icon={<Plus size={13} />} onClick={() => openModal()}>
                    {t("functionHosting.computeModules.btnCreate")}
                  </Button>
                }
              />
            ) : (
              modules.map((mod) => {
                const isSelected = mod.moduleName === selectedName;
                return (
                  <button
                    key={mod.id}
                    type="button"
                    onClick={() => {
                      setSelectedName(mod.moduleName);
                      void loadDetail(mod.moduleName);
                    }}
                    data-testid={`compute-module-item-${mod.moduleName}`}
                    className="w-full text-left rounded-[9px] border p-3 transition-all cursor-pointer flex flex-col gap-1.5"
                    style={{
                      background: isSelected ? "var(--accent-soft)" : "var(--bg-surface)",
                      borderColor: isSelected ? "var(--accent-border)" : "var(--border-subtle)",
                    }}
                  >
                    <div className="flex items-center justify-between gap-2">
                      <span className="font-mono-num text-[13px] font-bold truncate" style={{ color: "var(--text-primary)" }}>
                        {mod.moduleName}
                      </span>
                      <Badge tone={moduleStatusTone(mod.status)}>{labelModuleStatus(mod.status)}</Badge>
                    </div>
                    <div className="flex items-center justify-between gap-2 text-[11.5px]" style={{ color: "var(--text-secondary)" }}>
                      <span className="font-mono-num">{mod.driver} · {mod.principalId}</span>
                      <span className="font-mono-num">{mod.replicas?.filter((r) => r.status === "HEALTHY").length ?? 0}/{mod.desiredReplicas}</span>
                    </div>
                  </button>
                );
              })
            )}
          </CardBody>
        </Card>

        <Card className="lg:col-span-8">
          {!selectedMod ? (
            <CardBody className="py-12">
              <EmptyState
                icon={<Server size={22} />}
                title={t("functionHosting.computeModules.emptyTitle")}
                description={t("functionHosting.computeModules.emptyDesc")}
              />
            </CardBody>
          ) : (
            <>
              <CardHeader
                title={
                  <div className="flex items-center gap-2 flex-wrap">
                    <span className="font-mono-num text-[14px] font-bold" style={{ color: "var(--text-primary)" }}>
                      {selectedMod.moduleName}
                    </span>
                    <Badge tone={moduleStatusTone(selectedMod.status)}>{labelModuleStatus(selectedMod.status)}</Badge>
                    <Badge tone="blue" mono>{selectedMod.driver}</Badge>
                  </div>
                }
                action={
                  <div className="flex items-center gap-1.5 flex-wrap">
                    <Button
                      size="xs"
                      variant="primary"
                      icon={<Play size={11} />}
                      loading={busy === "start"}
                      onClick={() => void runAction("start", () => startComputeModule(session, selectedMod.moduleName), "functionHosting.computeModules.startedToast")}
                      data-testid="compute-start-btn"
                    >
                      {t("functionHosting.computeModules.btnStart")}
                    </Button>
                    <Button
                      size="xs"
                      variant="default"
                      icon={<Square size={11} />}
                      loading={busy === "stop"}
                      onClick={() => void runAction("stop", () => stopComputeModule(session, selectedMod.moduleName), "functionHosting.computeModules.stoppedToast")}
                      data-testid="compute-stop-btn"
                    >
                      {t("functionHosting.computeModules.btnStop")}
                    </Button>
                    <Button
                      size="xs"
                      variant="default"
                      icon={<RotateCcw size={11} />}
                      loading={busy === "restart"}
                      onClick={() => void runAction("restart", () => restartComputeModule(session, selectedMod.moduleName), "functionHosting.computeModules.restartedToast")}
                      data-testid="compute-restart-btn"
                    >
                      {t("functionHosting.computeModules.btnRestart")}
                    </Button>
                    <Button
                      size="xs"
                      variant="default"
                      icon={<KeyRound size={11} />}
                      loading={busy === "rotate"}
                      onClick={() => void runAction("rotate", () => rotateComputeModuleToken(session, selectedMod.moduleName), "functionHosting.computeModules.rotatedToast")}
                      data-testid="compute-rotate-token-btn"
                    >
                      {t("functionHosting.computeModules.btnRotateToken")}
                    </Button>
                    {selectedMod.driver !== "EXTERNAL" && (
                      <Button
                        size="xs"
                        variant="default"
                        icon={<Terminal size={11} />}
                        onClick={() => void handleOpenLogs()}
                        data-testid="compute-logs-btn"
                      >
                        {t("functionHosting.computeModules.btnLogs")}
                      </Button>
                    )}
                    <Button
                      size="xs"
                      variant="danger"
                      icon={<Trash2 size={11} />}
                      loading={busy === "delete"}
                      onClick={() => void handleDelete()}
                      data-testid="compute-delete-btn"
                    >
                      {t("functionHosting.computeModules.btnDelete")}
                    </Button>
                  </div>
                }
              />
              <CardBody className="flex flex-col gap-4">
                {selectedMod.statusReason && (
                  <Callout tone={selectedMod.status === "FAILED" ? "danger" : "warning"}>
                    {selectedMod.statusReason}
                  </Callout>
                )}

                {/* Metadata & 15m JWT Banner */}
                <div
                  className="grid grid-cols-1 md:grid-cols-3 gap-3 p-3 rounded-[9px] border"
                  style={{ background: "var(--bg-elevated)", borderColor: "var(--border-subtle)" }}
                >
                  <div>
                    <div className="text-[11px]" style={{ color: "var(--text-muted)" }}>
                      {t("functionHosting.computeModules.principalLabel")}
                    </div>
                    <div className="font-mono-num text-[12.5px] font-semibold mt-0.5" style={{ color: "var(--text-primary)" }}>
                      {selectedMod.principalId}
                    </div>
                  </div>
                  <div>
                    <div className="text-[11px]" style={{ color: "var(--text-muted)" }}>
                      {t("functionHosting.computeModules.tokenExpiryLabel")}
                    </div>
                    <div className="font-mono-num text-[12px] mt-0.5" style={{ color: "var(--text-primary)" }} data-testid="compute-token-expiry">
                      {formatTs(selectedMod.tokenExpiresAt)}
                    </div>
                  </div>
                  <div>
                    <div className="text-[11px]" style={{ color: "var(--text-muted)" }}>
                      {t("functionHosting.computeModules.computeSecondsLabel")}
                    </div>
                    <div className="font-mono-num text-[12.5px] font-semibold mt-0.5" style={{ color: "var(--accent)" }}>
                      {Math.round((selectedMod.accumulatedComputeSeconds || 0) * 10) / 10}s
                    </div>
                  </div>
                </div>

                <div className="text-[11.5px]" style={{ color: "var(--text-muted)" }}>
                  {t("functionHosting.computeModules.tokenMountHint")}
                </div>

                {/* Scale Bar */}
                <div className="flex flex-wrap items-center gap-2">
                  <span className="text-[12px]" style={{ color: "var(--text-secondary)" }}>
                    {t("functionHosting.computeModules.fieldReplicas")}:
                  </span>
                  <Input
                    type="number"
                    min={0}
                    max={16}
                    value={String(scaleTarget)}
                    onChange={(e) => setScaleTarget(Math.max(0, Math.min(16, Number(e.target.value) || 0)))}
                    className="w-20"
                    data-testid="compute-scale-input"
                  />
                  <Button
                    size="xs"
                    variant="default"
                    loading={busy === "scale"}
                    onClick={() =>
                      void runAction(
                        "scale",
                        () => scaleComputeModule(session, selectedMod.moduleName, scaleTarget, true),
                        "functionHosting.computeModules.scaledToast",
                        { replicas: scaleTarget },
                      )
                    }
                    data-testid="compute-scale-btn"
                  >
                    {t("functionHosting.computeModules.btnScale")}
                  </Button>
                </div>

                {/* Replicas Table */}
                <div>
                  <h3 className="text-[12.5px] font-semibold mb-2 m-0" style={{ color: "var(--text-primary)" }}>
                    {t("functionHosting.computeModules.replicasTitle")}
                  </h3>
                  <div className="overflow-x-auto rounded-[8px] border" style={{ borderColor: "var(--border-subtle)" }}>
                    <table className="console-table compact">
                      <thead>
                        <tr>
                          <th>{t("functionHosting.computeModules.colReplica")}</th>
                          <th>{t("functionHosting.computeModules.colEndpoint")}</th>
                          <th>{t("functionHosting.computeModules.colStatus")}</th>
                          <th>{t("functionHosting.computeModules.colFailures")}</th>
                        </tr>
                      </thead>
                      <tbody>
                        {(selectedMod.replicas ?? []).map((rep) => (
                          <tr key={rep.id} data-testid={`compute-replica-row-${rep.replicaIndex}`}>
                            <td className="font-mono-num text-[12px]">#{rep.replicaIndex + 1}</td>
                            <td className="font-mono-num text-[11.5px]">
                              <div>{rep.endpoint || "—"}</div>
                              {rep.containerHandle && (
                                <div className="text-[10.5px]" style={{ color: "var(--text-muted)" }}>
                                  {rep.containerHandle}
                                </div>
                              )}
                            </td>
                            <td>
                              <Badge tone={replicaStatusTone(rep.status)}>{labelReplicaStatus(rep.status)}</Badge>
                            </td>
                            <td className="font-mono-num text-[11.5px]">
                              {rep.healthFailures} / {rep.restartCount}
                            </td>
                          </tr>
                        ))}
                      </tbody>
                    </table>
                  </div>
                </div>

                {auditEvents.length > 0 && (
                  <div className="text-[11px] flex flex-col gap-1" style={{ color: "var(--text-muted)" }}>
                    {auditEvents.slice(0, 5).map((ev) => (
                      <div key={ev.id} className="flex items-center justify-between gap-2">
                        <span className="truncate">{ev.action}: {ev.summary}</span>
                        <span className="font-mono-num shrink-0">{formatTs(ev.createdAt)}</span>
                      </div>
                    ))}
                  </div>
                )}
              </CardBody>
            </>
          )}
        </Card>
      </div>

      {/* Create / Edit Modal */}
      <Modal
        open={modalOpen}
        onClose={() => setModalOpen(false)}
        title={
          editingExisting
            ? t("functionHosting.computeModules.modalTitleEdit")
            : t("functionHosting.computeModules.modalTitleCreate")
        }
        footer={
          <div className="flex justify-end gap-2">
            <Button variant="default" size="sm" onClick={() => setModalOpen(false)}>
              {t("common.cancel")}
            </Button>
            <Button variant="primary" size="sm" loading={busy === "save"} onClick={() => void handleSave()} data-testid="compute-modal-save-btn">
              {t("functionHosting.computeModules.btnSave")}
            </Button>
          </div>
        }
      >
        <div className="grid grid-cols-1 sm:grid-cols-2 gap-3">
          <div>
            <FieldLabel>{t("functionHosting.computeModules.fieldModuleName")}</FieldLabel>
            <Input
              value={formName}
              disabled={editingExisting}
              onChange={(e) => setFormName(e.target.value)}
              placeholder="route-optimizer"
              data-testid="compute-form-name"
            />
          </div>
          <div>
            <FieldLabel>{t("functionHosting.computeModules.fieldPrincipal")}</FieldLabel>
            <Input
              value={formPrincipal}
              onChange={(e) => setFormPrincipal(e.target.value)}
              placeholder="svc_optimizer"
              data-testid="compute-form-principal"
            />
          </div>
          <div>
            <FieldLabel>{t("functionHosting.computeModules.fieldDriver")}</FieldLabel>
            <Select
              className="w-full"
              value={formDriver}
              onChange={(e) => setFormDriver(e.target.value as FunctionHostDriver)}
            >
              <option value="DOCKER">DOCKER</option>
              <option value="KUBERNETES">KUBERNETES</option>
              <option value="EXTERNAL">EXTERNAL</option>
            </Select>
          </div>
          <div>
            <FieldLabel>{t("functionHosting.computeModules.fieldReplicas")}</FieldLabel>
            <Input type="number" min={0} max={16} value={String(formReplicas)} onChange={(e) => setFormReplicas(Number(e.target.value) || 0)} />
          </div>
          {formDriver === "EXTERNAL" ? (
            <div className="sm:col-span-2">
              <FieldLabel>{t("functionHosting.computeModules.fieldExternalUrl")}</FieldLabel>
              <Input value={formExternalUrl} onChange={(e) => setFormExternalUrl(e.target.value)} placeholder="http://mock-mro:1080" />
            </div>
          ) : (
            <div className="sm:col-span-2">
              <FieldLabel>{t("functionHosting.computeModules.fieldImageRef")}</FieldLabel>
              <Input value={formImageRef} onChange={(e) => setFormImageRef(e.target.value)} placeholder="ghcr.io/z-fenix/solver:v1" />
            </div>
          )}
          <div>
            <FieldLabel>{t("functionHosting.computeModules.fieldPort")}</FieldLabel>
            <Input type="number" value={String(formPort)} onChange={(e) => setFormPort(Number(e.target.value) || 8080)} />
          </div>
          <div>
            <FieldLabel>{t("functionHosting.computeModules.fieldHealthPath")}</FieldLabel>
            <Input value={formHealthPath} onChange={(e) => setFormHealthPath(e.target.value)} />
          </div>
          <div>
            <FieldLabel>{t("functionHosting.computeModules.fieldCpu")}</FieldLabel>
            <Input type="number" value={String(formCpu)} onChange={(e) => setFormCpu(Number(e.target.value) || 500)} />
          </div>
          <div>
            <FieldLabel>{t("functionHosting.computeModules.fieldMemory")}</FieldLabel>
            <Input type="number" value={String(formMemory)} onChange={(e) => setFormMemory(Number(e.target.value) || 512)} />
          </div>
          <div className="sm:col-span-2">
            <FieldLabel>{t("functionHosting.computeModules.fieldDescription")}</FieldLabel>
            <Textarea rows={2} value={formDesc} onChange={(e) => setFormDesc(e.target.value)} />
          </div>
          <div className="sm:col-span-2 flex items-center gap-2">
            <Switch checked={formStartNow} onChange={setFormStartNow} />
            <span className="text-[12px]" style={{ color: "var(--text-secondary)" }}>
              {t("functionHosting.computeModules.fieldStartNow")}
            </span>
          </div>
        </div>
      </Modal>

      {/* Replica Logs Drawer */}
      <Drawer
        open={logsOpen}
        onClose={() => setLogsOpen(false)}
        title={t("functionHosting.computeModules.logsDrawerTitle", { name: selectedMod?.moduleName || "" })}
      >
        {logsLoading ? (
          <div className="py-8 flex justify-center">
            <Spinner label={t("common.loading")} />
          </div>
        ) : (
          <pre
            className="text-[11.5px] font-mono-num p-3 rounded-[8px] border overflow-auto max-h-[70vh] whitespace-pre-wrap"
            style={{ background: "var(--bg-elevated)", borderColor: "var(--border-subtle)", color: "var(--text-primary)" }}
          >
            {logsContent || t("functionHosting.computeModules.logsEmpty")}
          </pre>
        )}
      </Drawer>
    </div>
  );
}
