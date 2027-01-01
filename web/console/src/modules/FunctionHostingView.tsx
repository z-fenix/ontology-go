import {
  Activity,
  ArrowUpCircle,
  Box,
  Clock,
  Cpu,
  Globe,
  KeyRound,
  Plus,
  RefreshCw,
  Rocket,
  RotateCcw,
  Save,
  ShieldAlert,
  SlidersHorizontal,
  Terminal,
  Trash2,
} from "lucide-react";
import { useCallback, useEffect, useMemo, useState } from "react";
import { useTranslation } from "react-i18next";
import {
  ApiError,
  deployFunctionRelease,
  getFunctionPackage,
  getFunctionReleaseLogs,
  listFunctionPackages,
  promoteFunctionRelease,
  retireFunctionRelease,
  rollbackFunctionPackage,
  rotateFunctionPackageToken,
  updateFunctionRollout,
  upsertFunctionPackage,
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
  SegmentedControl,
  Select,
  Spinner,
  Switch,
  Textarea,
  useToast,
  type BadgeTone,
} from "../design-system";
import { translateApiError } from "../i18n/ontology";
import { ComputeModulesPanel } from "./ComputeModulesPanel";
import type {
  CompiledOntology,
  FunctionHostAuditEvent,
  FunctionHostDriver,
  FunctionPackage,
  FunctionRelease,
  FunctionRolloutRule,
} from "../types";

export interface FunctionHostingViewProps {
  ontology: CompiledOntology;
  session: SessionConfig;
}

type DetailTab = "releases" | "rollout" | "policy" | "audit";

function statusTone(status: string): BadgeTone {
  switch (status) {
    case "ACTIVE":
      return "green";
    case "CANARY":
      return "amber";
    case "READY":
      return "blue";
    case "STANDBY":
      return "ai";
    case "DEPLOYING":
      return "blue";
    case "FAILED":
      return "red";
    default:
      return "neutral";
  }
}

function isContainerDriver(driver: string): boolean {
  return driver === "DOCKER" || driver === "KUBERNETES";
}

function driverTone(driver: string): BadgeTone {
  if (driver === "DOCKER") return "blue";
  if (driver === "KUBERNETES") return "green";
  return "ai";
}

function auditTone(action: string): BadgeTone {
  switch (action) {
    case "RELEASE_PROMOTE":
    case "RELEASE_DEPLOY":
      return "green";
    case "ROLLOUT_UPDATE":
    case "TOKEN_ROTATE":
      return "blue";
    case "RELEASE_ROLLBACK":
    case "AUTO_ROLLBACK":
      return "amber";
    case "RELEASE_FAILED":
      return "red";
    default:
      return "neutral";
  }
}

function formatShortTime(ts?: string): string {
  if (!ts) return "—";
  const d = new Date(ts);
  if (Number.isNaN(d.getTime())) return ts;
  return d.toLocaleString(undefined, {
    month: "2-digit",
    day: "2-digit",
    hour: "2-digit",
    minute: "2-digit",
    second: "2-digit",
  });
}

function shortenDigest(digest?: string): string {
  if (!digest) return "";
  if (digest.length <= 22) return digest;
  return `${digest.slice(0, 19)}…`;
}

export function FunctionHostingView({ ontology, session }: FunctionHostingViewProps) {
  const { t } = useTranslation();
  const { toast } = useToast();

  const [packages, setPackages] = useState<FunctionPackage[]>([]);
  const [availableDrivers, setAvailableDrivers] = useState<FunctionHostDriver[]>([]);
  const [selectedName, setSelectedName] = useState<string>("");
  const [selectedPkg, setSelectedPkg] = useState<FunctionPackage | null>(null);
  const [releases, setReleases] = useState<FunctionRelease[]>([]);
  const [auditEvents, setAuditEvents] = useState<FunctionHostAuditEvent[]>([]);
  const [detailTab, setDetailTab] = useState<DetailTab>("releases");
  const [hostMode, setHostMode] = useState<"serverless" | "compute">("serverless");

  const [loadingList, setLoadingList] = useState<boolean>(false);
  const [loadingDetail, setLoadingDetail] = useState<boolean>(false);
  const [busyAction, setBusyAction] = useState<string>("");
  const [pageError, setPageError] = useState<string>("");

  // Rollout editor state
  const [canaryVersion, setCanaryVersion] = useState<string>("");
  const [canaryWeight, setCanaryWeight] = useState<number>(0);
  const [rolloutRules, setRolloutRules] = useState<FunctionRolloutRule[]>([]);
  const [rollbackTarget, setRollbackTarget] = useState<string>("");
  const [rollbackReason, setRollbackReason] = useState<string>("");

  // Policy editor state
  const [policyDriver, setPolicyDriver] = useState<FunctionHostDriver>("DOCKER");
  const [policyLanguage, setPolicyLanguage] = useState<string>("go");
  const [policyDesc, setPolicyDesc] = useState<string>("");
  const [policyTimeout, setPolicyTimeout] = useState<number>(10000);
  const [policyConcurrency, setPolicyConcurrency] = useState<number>(16);
  const [policyStandby, setPolicyStandby] = useState<number>(2);
  const [policyAutoRb, setPolicyAutoRb] = useState<boolean>(true);
  const [policyErrRatePct, setPolicyErrRatePct] = useState<number>(20);
  const [policyMinSamples, setPolicyMinSamples] = useState<number>(10);

  // Deploy modal state
  const [deployOpen, setDeployOpen] = useState<boolean>(false);
  const [deployRuntime, setDeployRuntime] = useState<string>("");
  const [deployVersion, setDeployVersion] = useState<string>("");
  const [deployDriver, setDeployDriver] = useState<FunctionHostDriver>("DOCKER");
  const [deployLanguage, setDeployLanguage] = useState<string>("go");
  const [deployImageRef, setDeployImageRef] = useState<string>("");
  const [deployExternalUrl, setDeployExternalUrl] = useState<string>("");
  const [deployPort, setDeployPort] = useState<number>(9100);
  const [deployReplicas, setDeployReplicas] = useState<number>(1);
  const [deployCpu, setDeployCpu] = useState<number>(500);
  const [deployMem, setDeployMem] = useState<number>(256);
  const [deployPids, setDeployPids] = useState<number>(128);
  const [deployNotes, setDeployNotes] = useState<string>("");
  const [deployPromoteNow, setDeployPromoteNow] = useState<boolean>(false);
  const [deploySkipContract, setDeploySkipContract] = useState<boolean>(false);
  const [deployErr, setDeployErr] = useState<string>("");
  const [deployMissingRefs, setDeployMissingRefs] = useState<string[]>([]);

  // Logs drawer state
  const [logsOpen, setLogsOpen] = useState<boolean>(false);
  const [logsTarget, setLogsTarget] = useState<{ runtimeName: string; version: string } | null>(null);
  const [logsTail, setLogsTail] = useState<number>(200);
  const [logsContent, setLogsContent] = useState<string>("");
  const [logsLoading, setLogsLoading] = useState<boolean>(false);
  const [logsErr, setLogsErr] = useState<string>("");

  const dockerEnabled = availableDrivers.includes("DOCKER");
  const k8sEnabled = availableDrivers.includes("KUBERNETES");
  const containerDriverEnabled = dockerEnabled || k8sEnabled;

  const labelDriver = useCallback(
    (drv: string) => t(`functionHosting.driver.${drv}`, { defaultValue: drv }),
    [t],
  );
  const labelLanguage = useCallback(
    (lang: string) => t(`functionHosting.language.${lang}`, { defaultValue: lang }),
    [t],
  );
  const labelStatus = useCallback(
    (st: string) => t(`functionHosting.status.${st}`, { defaultValue: st }),
    [t],
  );
  const labelHealth = useCallback(
    (hl: string) => t(`functionHosting.health.${hl}`, { defaultValue: hl }),
    [t],
  );
  const labelAuditAction = useCallback(
    (act: string) => t(`functionHosting.auditAction.${act}`, { defaultValue: act }),
    [t],
  );

  const hydrateDetailEditors = useCallback((pkg: FunctionPackage, rels: FunctionRelease[]) => {
    const canaryRel = rels.find((r) => r.id === pkg.canaryReleaseId);
    setCanaryVersion(canaryRel?.version ?? pkg.canaryRelease?.version ?? "");
    setCanaryWeight(pkg.canaryWeight ?? 0);
    setRolloutRules(Array.isArray(pkg.rolloutRules) ? pkg.rolloutRules.map((r) => ({ ...r })) : []);
    setRollbackTarget("");
    setRollbackReason("");

    setPolicyDriver(pkg.driver || "DOCKER");
    setPolicyLanguage(pkg.language || "go");
    setPolicyDesc(pkg.description || "");
    setPolicyTimeout(pkg.defaultTimeoutMs || 10000);
    setPolicyConcurrency(pkg.defaultMaxConcurrency ?? 16);
    setPolicyStandby(pkg.maxStandbyReleases ?? 2);
    setPolicyAutoRb(Boolean(pkg.autoRollbackEnabled));
    setPolicyErrRatePct(Math.round((pkg.autoRollbackErrorRate ?? 0.2) * 100));
    setPolicyMinSamples(pkg.autoRollbackMinSamples ?? 10);
  }, []);

  const loadDetail = useCallback(
    async (runtimeName: string) => {
      if (!runtimeName) {
        setSelectedPkg(null);
        setReleases([]);
        setAuditEvents([]);
        return;
      }
      setLoadingDetail(true);
      try {
        const res = await getFunctionPackage(session, runtimeName);
        setSelectedPkg(res.package);
        setReleases(res.releases);
        setAuditEvents(res.audit);
        if (res.availableDrivers.length > 0) {
          setAvailableDrivers(res.availableDrivers);
        }
        hydrateDetailEditors(res.package, res.releases);
      } catch (e) {
        setPageError(translateApiError(e, t));
      } finally {
        setLoadingDetail(false);
      }
    },
    [session, t, hydrateDetailEditors],
  );

  const loadList = useCallback(
    async (preferSelect?: string) => {
      setLoadingList(true);
      setPageError("");
      try {
        const res = await listFunctionPackages(session);
        setPackages(res.packages);
        setAvailableDrivers(res.availableDrivers);
        const nextName =
          preferSelect && res.packages.some((p) => p.runtimeName === preferSelect)
            ? preferSelect
            : selectedName && res.packages.some((p) => p.runtimeName === selectedName)
              ? selectedName
              : res.packages[0]?.runtimeName || "";
        setSelectedName(nextName);
        if (nextName) {
          await loadDetail(nextName);
        } else {
          setSelectedPkg(null);
          setReleases([]);
          setAuditEvents([]);
        }
      } catch (e) {
        setPageError(translateApiError(e, t));
      } finally {
        setLoadingList(false);
      }
    },
    [session, selectedName, t, loadDetail],
  );

  useEffect(() => {
    void loadList();
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [ontology.apiName, session.ontology, session.branch, session.actor, session.token]);

  const handleSelectPackage = (name: string) => {
    setSelectedName(name);
    void loadDetail(name);
  };

  const openDeployModal = (presetRuntime?: string) => {
    const existing = packages.find((p) => p.runtimeName === presetRuntime);
    const defaultDrv: FunctionHostDriver =
      existing?.driver || (dockerEnabled ? "DOCKER" : k8sEnabled ? "KUBERNETES" : "EXTERNAL");
    setDeployRuntime(presetRuntime || "");
    setDeployVersion("");
    setDeployDriver(defaultDrv);
    setDeployLanguage(existing?.language || "go");
    setDeployImageRef("");
    setDeployExternalUrl("");
    setDeployPort(9100);
    setDeployReplicas(1);
    setDeployCpu(500);
    setDeployMem(256);
    setDeployPids(128);
    setDeployNotes("");
    setDeployPromoteNow(!existing?.activeReleaseId);
    setDeploySkipContract(false);
    setDeployErr("");
    setDeployMissingRefs([]);
    setDeployOpen(true);
  };

  const handleDeploySubmit = async () => {
    const targetRuntime = deployRuntime.trim();
    if (!targetRuntime) {
      setDeployErr(t("errors.INVALID_RUNTIME_NAME"));
      return;
    }
    setBusyAction("deploy");
    setDeployErr("");
    setDeployMissingRefs([]);
    try {
      const rel = await deployFunctionRelease(session, targetRuntime, {
        version: deployVersion.trim() || undefined,
        driver: deployDriver,
        language: deployLanguage,
        imageRef: isContainerDriver(deployDriver) ? deployImageRef.trim() : undefined,
        externalUrl: deployDriver === "EXTERNAL" ? deployExternalUrl.trim() : undefined,
        containerPort: deployPort,
        replicas: deployReplicas,
        cpuMillicores: deployCpu,
        memoryMb: deployMem,
        pidsLimit: deployPids,
        notes: deployNotes.trim() || undefined,
        promoteImmediately: deployPromoteNow,
        skipContractCheck: deploySkipContract,
        branch: session.branch || "main",
      });
      toast(t("functionHosting.deploySuccessToast", { version: rel.version }), { tone: "success" });
      setDeployOpen(false);
      await loadList(targetRuntime);
    } catch (e) {
      setDeployErr(translateApiError(e, t));
      if (e instanceof ApiError && e.details && Array.isArray(e.details.missingRefs)) {
        setDeployMissingRefs(e.details.missingRefs.map(String));
      }
    } finally {
      setBusyAction("");
    }
  };

  const handlePromote = async (runtimeName: string, version: string) => {
    setBusyAction(`promote:${version}`);
    try {
      await promoteFunctionRelease(session, runtimeName, version);
      toast(t("functionHosting.promoteDoneToast", { name: runtimeName, version }), { tone: "success" });
      await loadList(runtimeName);
    } catch (e) {
      toast(translateApiError(e, t), { tone: "danger" });
    } finally {
      setBusyAction("");
    }
  };

  const handleRetire = async (runtimeName: string, version: string) => {
    setBusyAction(`retire:${version}`);
    try {
      await retireFunctionRelease(session, runtimeName, version);
      toast(t("functionHosting.retireDoneToast", { name: runtimeName, version }), { tone: "success" });
      await loadList(runtimeName);
    } catch (e) {
      toast(translateApiError(e, t), { tone: "danger" });
    } finally {
      setBusyAction("");
    }
  };

  const handleRotateToken = async (runtimeName: string) => {
    setBusyAction("rotate");
    try {
      await rotateFunctionPackageToken(session, runtimeName);
      toast(t("functionHosting.tokenRotatedToast", { name: runtimeName }), { tone: "success" });
      await loadList(runtimeName);
    } catch (e) {
      toast(translateApiError(e, t), { tone: "danger" });
    } finally {
      setBusyAction("");
    }
  };

  const handleSaveRollout = async () => {
    if (!selectedPkg) return;
    setBusyAction("rollout");
    try {
      const cleanedRules = rolloutRules
        .filter((r) => r.matchValue.trim() && r.targetVersion.trim())
        .map((r, i) => ({
          ...r,
          id: r.id || `rule-${i + 1}`,
          matchValue: r.matchValue.trim(),
          targetVersion: r.targetVersion.trim(),
          description: r.description?.trim() || "",
        }));
      await updateFunctionRollout(session, selectedPkg.runtimeName, {
        canaryVersion: canaryVersion.trim(),
        canaryWeight: canaryVersion.trim() ? canaryWeight : 0,
        rolloutRules: cleanedRules,
      });
      toast(t("functionHosting.rolloutSavedToast", { name: selectedPkg.runtimeName }), { tone: "success" });
      await loadList(selectedPkg.runtimeName);
    } catch (e) {
      toast(translateApiError(e, t), { tone: "danger" });
    } finally {
      setBusyAction("");
    }
  };

  const handleRollback = async () => {
    if (!selectedPkg) return;
    setBusyAction("rollback");
    try {
      await rollbackFunctionPackage(session, selectedPkg.runtimeName, {
        targetVersion: rollbackTarget.trim() || undefined,
        reason: rollbackReason.trim() || undefined,
      });
      toast(t("functionHosting.rollbackDoneToast", { name: selectedPkg.runtimeName }), { tone: "warning" });
      await loadList(selectedPkg.runtimeName);
    } catch (e) {
      toast(translateApiError(e, t), { tone: "danger" });
    } finally {
      setBusyAction("");
    }
  };

  const handleSavePolicy = async () => {
    if (!selectedPkg) return;
    setBusyAction("policy");
    try {
      await upsertFunctionPackage(session, selectedPkg.runtimeName, {
        driver: policyDriver,
        language: policyLanguage,
        description: policyDesc,
        defaultTimeoutMs: policyTimeout,
        defaultMaxConcurrency: policyConcurrency,
        maxStandbyReleases: policyStandby,
        autoRollbackEnabled: policyAutoRb,
        autoRollbackErrorRate: Math.max(0.01, Math.min(1, policyErrRatePct / 100)),
        autoRollbackMinSamples: policyMinSamples,
      });
      toast(t("functionHosting.policySavedToast", { name: selectedPkg.runtimeName }), { tone: "success" });
      await loadList(selectedPkg.runtimeName);
    } catch (e) {
      toast(translateApiError(e, t), { tone: "danger" });
    } finally {
      setBusyAction("");
    }
  };

  const openLogs = async (runtimeName: string, version: string, tail = logsTail) => {
    setLogsTarget({ runtimeName, version });
    setLogsTail(tail);
    setLogsOpen(true);
    setLogsLoading(true);
    setLogsErr("");
    setLogsContent("");
    try {
      const res = await getFunctionReleaseLogs(session, runtimeName, version, tail);
      setLogsContent(res.logs || "");
    } catch (e) {
      setLogsErr(translateApiError(e, t));
    } finally {
      setLogsLoading(false);
    }
  };

  const kpis = useMemo(() => {
    const activeCount = packages.filter((p) => Boolean(p.activeReleaseId)).length;
    const canaryCount = packages.filter((p) => Boolean(p.canaryReleaseId) && (p.canaryWeight > 0 || p.rolloutRules?.length > 0)).length;
    const standbyCount = releases.filter((r) => r.status === "STANDBY").length;
    return {
      totalPackages: packages.length,
      activeCount,
      canaryCount,
      standbyCount,
    };
  }, [packages, releases]);

  const routableReleases = useMemo(
    () => releases.filter((r) => r.status === "ACTIVE" || r.status === "CANARY" || r.status === "READY" || r.status === "STANDBY"),
    [releases],
  );

  const canaryCandidates = useMemo(
    () => routableReleases.filter((r) => r.id !== selectedPkg?.activeReleaseId),
    [routableReleases, selectedPkg],
  );

  const standbyCandidates = useMemo(
    () => releases.filter((r) => (r.status === "STANDBY" || r.status === "READY") && r.id !== selectedPkg?.activeReleaseId),
    [releases, selectedPkg],
  );

  const stablePct = selectedPkg?.activeReleaseId
    ? selectedPkg.canaryReleaseId
      ? Math.max(0, 100 - (selectedPkg.canaryWeight ?? 0))
      : 100
    : 0;
  const canaryPct = selectedPkg?.canaryReleaseId ? Math.max(0, Math.min(100, selectedPkg.canaryWeight ?? 0)) : 0;

  return (
    <div className="p-5 flex flex-col gap-4 max-w-[1600px] mx-auto w-full" data-testid="function-hosting-view">
      {/* Top Header & Actions */}
      <div className="flex flex-wrap items-start justify-between gap-3">
        <div className="min-w-0">
          <div className="flex items-center gap-2.5 flex-wrap">
            <h1 className="text-[18px] font-bold tracking-tight m-0" style={{ color: "var(--text-primary)" }}>
              {t("functionHosting.pageTitle")}
            </h1>
            <Badge tone="blue" mono>
              {ontology.apiName}
            </Badge>
          </div>
          <p className="mt-1 text-[12.5px] m-0" style={{ color: "var(--text-muted)" }}>
            {t("functionHosting.pageSubtitle")}
          </p>
        </div>

        <div className="flex items-center gap-2 shrink-0 flex-wrap">
          <div data-testid="fnhost-mode-switcher">
            <SegmentedControl<"serverless" | "compute">
              value={hostMode}
              onChange={setHostMode}
              options={[
                { value: "serverless", label: t("functionHosting.tabServerless") },
                { value: "compute", label: t("functionHosting.tabComputeModules") },
              ]}
            />
          </div>
          {hostMode === "serverless" && (
            <>
              <Button
                variant="default"
                size="md"
                icon={<RefreshCw size={13} />}
                loading={loadingList || loadingDetail}
                onClick={() => void loadList(selectedName)}
                data-testid="fn-refresh-btn"
              >
                {t("functionHosting.btnRefresh")}
              </Button>
              <Button
                variant="primary"
                size="md"
                icon={<Rocket size={13} />}
                onClick={() => openDeployModal(selectedPkg?.runtimeName)}
                data-testid="fn-deploy-btn"
              >
                {t("functionHosting.btnDeployRelease")}
              </Button>
            </>
          )}
        </div>
      </div>

      {hostMode === "compute" ? (
        <ComputeModulesPanel session={session} />
      ) : (
        <>

      {/* Active Hosting Drivers Banner */}
      <Callout
        tone={containerDriverEnabled ? "info" : "warning"}
        title={
          <div className="flex items-center gap-2 flex-wrap">
            <span>{t("functionHosting.availableDriversLabel")}:</span>
            {availableDrivers.length > 0 ? (
              availableDrivers.map((drv) => (
                <Badge key={drv} tone={driverTone(drv)} data-testid={`fn-driver-badge-${drv}`}>
                  {isContainerDriver(drv) ? <Box size={11} /> : <Globe size={11} />}
                  {labelDriver(drv)}
                </Badge>
              ))
            ) : (
              <Badge tone="neutral">{t("functionHosting.noDriversActive")}</Badge>
            )}
          </div>
        }
      >
        {containerDriverEnabled ? t("functionHosting.driverDockerOnlyHint") : t("functionHosting.driverExternalOnlyHint")}
      </Callout>

      {pageError && <Callout tone="danger">{pageError}</Callout>}

      {/* KPI Strip */}
      <div className="grid grid-cols-2 lg:grid-cols-4 gap-3">
        <KpiCard
          label={t("functionHosting.kpiPackages")}
          value={kpis.totalPackages}
          badge={<Cpu size={14} style={{ color: "var(--accent)" }} />}
        />
        <KpiCard
          label={t("functionHosting.kpiActiveReleases")}
          value={kpis.activeCount}
          valueColor="var(--success)"
          badge={<Activity size={14} style={{ color: "var(--success)" }} />}
        />
        <KpiCard
          label={t("functionHosting.kpiCanaryPackages")}
          value={kpis.canaryCount}
          valueColor={kpis.canaryCount > 0 ? "var(--warning)" : undefined}
          badge={<SlidersHorizontal size={14} style={{ color: "var(--warning)" }} />}
        />
        <KpiCard
          label={t("functionHosting.kpiStandbyReleases")}
          value={kpis.standbyCount}
          badge={<RotateCcw size={14} style={{ color: "var(--ai-text)" }} />}
        />
      </div>

      {/* Main Split Workspace */}
      <div className="grid grid-cols-1 lg:grid-cols-12 gap-4 items-start">
        {/* Left: Function Packages List */}
        <Card className="lg:col-span-4">
          <CardHeader
            title={
              <>
                <Box size={15} style={{ color: "var(--accent)" }} />
                <span>{t("functionHosting.packagesTitle")}</span>
                <Badge tone="neutral" mono>
                  {packages.length}
                </Badge>
              </>
            }
            action={
              <Button
                variant="default"
                size="xs"
                icon={<Plus size={12} />}
                onClick={() => openDeployModal("")}
                data-testid="fn-new-package-btn"
              >
                {t("functionHosting.btnCreatePackage")}
              </Button>
            }
          />
          <CardBody className="p-2.5 grid grid-cols-1 sm:grid-cols-2 lg:grid-cols-1 gap-2">
            {loadingList && packages.length === 0 ? (
              <div className="py-8 flex justify-center">
                <Spinner label={t("common.loading")} />
              </div>
            ) : packages.length === 0 ? (
              <EmptyState
                icon={<Box size={20} />}
                title={t("functionHosting.packagesEmptyTitle")}
                description={t("functionHosting.packagesEmptyDesc")}
                action={
                  <Button variant="primary" size="sm" icon={<Rocket size={13} />} onClick={() => openDeployModal("")}>
                    {t("functionHosting.btnDeployRelease")}
                  </Button>
                }
              />
            ) : (
              packages.map((pkg) => {
                const isSelected = pkg.runtimeName === selectedName;
                const pStable = pkg.activeReleaseId ? (pkg.canaryReleaseId ? Math.max(0, 100 - pkg.canaryWeight) : 100) : 0;
                const pCanary = pkg.canaryReleaseId ? Math.max(0, Math.min(100, pkg.canaryWeight)) : 0;
                return (
                  <button
                    key={pkg.id}
                    type="button"
                    onClick={() => handleSelectPackage(pkg.runtimeName)}
                    data-testid={`fn-package-item-${pkg.runtimeName}`}
                    className="w-full text-left rounded-[9px] border p-3 transition-all cursor-pointer flex flex-col gap-2"
                    style={{
                      background: isSelected ? "var(--accent-soft)" : "var(--bg-surface)",
                      borderColor: isSelected ? "var(--accent-border)" : "var(--border-subtle)",
                    }}
                  >
                    <div className="flex items-center justify-between gap-2">
                      <span className="font-mono-num text-[13px] font-bold truncate" style={{ color: "var(--text-primary)" }}>
                        {pkg.runtimeName}
                      </span>
                      <div className="flex items-center gap-1 shrink-0">
                        <Badge tone={driverTone(pkg.driver)}>{labelDriver(pkg.driver)}</Badge>
                        <Badge tone="neutral">{labelLanguage(pkg.language)}</Badge>
                      </div>
                    </div>

                    <div className="flex items-center justify-between gap-2 text-[11.5px]" style={{ color: "var(--text-secondary)" }}>
                      <div className="flex items-center gap-1.5 flex-wrap">
                        {pkg.activeRelease ? (
                          <Badge tone="green" mono>
                            {t("functionHosting.trafficStable")} {pkg.activeRelease.version}
                          </Badge>
                        ) : (
                          <span style={{ color: "var(--text-muted)" }}>{t("functionHosting.trafficNoActive")}</span>
                        )}
                        {pkg.canaryRelease && (
                          <Badge tone="amber" mono>
                            {t("functionHosting.trafficCanary")} {pkg.canaryRelease.version} · {pCanary}%
                          </Badge>
                        )}
                      </div>
                      <span className="font-mono-num text-[11px]" style={{ color: "var(--text-muted)" }}>
                        {t("common.items", { count: pkg.releaseCount ?? 0 })}
                      </span>
                    </div>

                    {/* Mini Live Traffic Split Bar */}
                    <div
                      className="h-1.5 w-full rounded-full overflow-hidden flex"
                      style={{ background: "var(--bg-surface-subtle)" }}
                    >
                      {pStable > 0 && (
                        <div style={{ width: `${pStable}%`, background: "var(--success)" }} />
                      )}
                      {pCanary > 0 && (
                        <div style={{ width: `${pCanary}%`, background: "var(--warning)" }} />
                      )}
                    </div>
                  </button>
                );
              })
            )}
          </CardBody>
        </Card>

        {/* Right: Selected Package Detail Workbench */}
        <div className="lg:col-span-8 flex flex-col gap-4">
          {!selectedPkg ? (
            <Card>
              <CardBody>
                <EmptyState
                  icon={<Cpu size={20} />}
                  title={t("functionHosting.packagesTitle")}
                  description={t("functionHosting.selectPackageHint")}
                />
              </CardBody>
            </Card>
          ) : (
            <>
              {/* Package Overview & Live Traffic Bar Card */}
              <Card data-testid="fn-package-detail">
                <CardHeader
                  title={
                    <div className="flex items-center gap-2 flex-wrap">
                      <span className="font-mono-num text-[15px]">{selectedPkg.runtimeName}</span>
                      <Badge tone={driverTone(selectedPkg.driver)}>{labelDriver(selectedPkg.driver)}</Badge>
                      <Badge tone="neutral">{labelLanguage(selectedPkg.language)}</Badge>
                    </div>
                  }
                  subtitle={
                    <div className="flex items-center gap-3 flex-wrap mt-1">
                      <span>
                        {t("functionHosting.tokenHintLabel")}:{" "}
                        <code className="font-mono-num">
                          {selectedPkg.runtimeTokenHint || t("functionHosting.tokenUnset")}
                        </code>
                      </span>
                      {selectedPkg.description && <span>· {selectedPkg.description}</span>}
                    </div>
                  }
                  action={
                    <div className="flex items-center gap-2 flex-wrap">
                      <Button
                        variant="default"
                        size="sm"
                        icon={<KeyRound size={12} />}
                        loading={busyAction === "rotate"}
                        onClick={() => void handleRotateToken(selectedPkg.runtimeName)}
                        data-testid="fn-rotate-token-btn"
                      >
                        {t("functionHosting.btnRotateToken")}
                      </Button>
                      <Button
                        variant="primary"
                        size="sm"
                        icon={<Rocket size={12} />}
                        onClick={() => openDeployModal(selectedPkg.runtimeName)}
                      >
                        {t("functionHosting.btnDeployRelease")}
                      </Button>
                    </div>
                  }
                />
                <CardBody className="flex flex-col gap-3">
                  {/* Traffic Split Meter */}
                  <div className="flex flex-col gap-1.5" data-testid="fn-traffic-split-bar">
                    <div className="flex items-center justify-between text-[12px]">
                      <span className="font-semibold" style={{ color: "var(--text-secondary)" }}>
                        {t("functionHosting.trafficSplitTitle")}
                      </span>
                      <div className="flex items-center gap-3 font-mono-num text-[12px]">
                        {selectedPkg.activeRelease ? (
                          <span style={{ color: "var(--success-text)" }}>
                            {t("functionHosting.trafficStable")} {selectedPkg.activeRelease.version}: {stablePct}%
                          </span>
                        ) : (
                          <span style={{ color: "var(--text-muted)" }}>{t("functionHosting.trafficNoActive")}</span>
                        )}
                        {selectedPkg.canaryRelease && (
                          <span style={{ color: "var(--warning-text)" }}>
                            {t("functionHosting.trafficCanary")} {selectedPkg.canaryRelease.version}: {canaryPct}%
                          </span>
                        )}
                      </div>
                    </div>
                    <div
                      className="h-2.5 w-full rounded-full overflow-hidden flex"
                      style={{ background: "var(--bg-surface-subtle)" }}
                    >
                      {stablePct > 0 && (
                        <div className="transition-all" style={{ width: `${stablePct}%`, background: "var(--success)" }} />
                      )}
                      {canaryPct > 0 && (
                        <div className="transition-all" style={{ width: `${canaryPct}%`, background: "var(--warning)" }} />
                      )}
                    </div>
                  </div>

                  {/* Detail Tabs */}
                  <div className="pt-1">
                    <SegmentedControl<DetailTab>
                      value={detailTab}
                      onChange={setDetailTab}
                      options={[
                        {
                          value: "releases",
                          label: `${t("functionHosting.tabReleases")} (${releases.length})`,
                          icon: <Box size={13} />,
                        },
                        {
                          value: "rollout",
                          label: t("functionHosting.tabRollout"),
                          icon: <SlidersHorizontal size={13} />,
                        },
                        {
                          value: "policy",
                          label: t("functionHosting.tabPolicy"),
                          icon: <ShieldAlert size={13} />,
                        },
                        {
                          value: "audit",
                          label: `${t("functionHosting.tabAudit")} (${auditEvents.length})`,
                          icon: <Clock size={13} />,
                        },
                      ]}
                    />
                  </div>
                </CardBody>
              </Card>

              {/* Tab 1: Immutable Releases Table */}
              {detailTab === "releases" && (
                <Card data-testid="fn-releases-card">
                  <CardBody className="p-0 overflow-x-auto">
                    {releases.length === 0 ? (
                      <EmptyState
                        icon={<Rocket size={20} />}
                        title={t("functionHosting.noReleasesTitle")}
                        description={t("functionHosting.noReleasesDesc")}
                      />
                    ) : (
                      <table className="w-full text-left border-collapse text-[12.5px]">
                        <thead>
                          <tr
                            className="text-[11.5px] font-semibold"
                            style={{
                              background: "var(--bg-surface-muted)",
                              color: "var(--text-secondary)",
                              borderBottom: "1px solid var(--border-subtle)",
                            }}
                          >
                            <th className="py-2.5 px-3">{t("functionHosting.colVersion")}</th>
                            <th className="py-2.5 px-3">{t("functionHosting.colStatus")}</th>
                            <th className="py-2.5 px-3">{t("functionHosting.colArtifact")}</th>
                            <th className="py-2.5 px-3">{t("functionHosting.colFunctions")}</th>
                            <th className="py-2.5 px-3 text-right">{t("functionHosting.colActions")}</th>
                          </tr>
                        </thead>
                        <tbody>
                          {releases.map((rel) => {
                            const canPromote =
                              rel.status === "READY" || rel.status === "CANARY" || rel.status === "STANDBY";
                            const canRetire =
                              rel.status !== "ACTIVE" && rel.status !== "CANARY" && rel.status !== "RETIRED";
                            const hasLogs = isContainerDriver(rel.driver) && rel.containerIds && rel.containerIds.length > 0;
                            return (
                              <tr
                                key={rel.id}
                                data-testid={`fn-release-row-${rel.version}`}
                                style={{ borderBottom: "1px solid var(--border-subtle)" }}
                              >
                                <td className="py-2.5 px-3 font-mono-num font-semibold align-top" style={{ color: "var(--text-primary)" }}>
                                  <div className="flex items-center gap-1.5 flex-wrap">
                                    <span>{rel.version}</span>
                                    <Badge tone={driverTone(rel.driver)}>{labelDriver(rel.driver)}</Badge>
                                  </div>
                                  {rel.notes && (
                                    <div className="text-[11px] font-normal truncate max-w-[170px] mt-0.5" style={{ color: "var(--text-muted)" }} title={rel.notes}>
                                      {rel.notes}
                                    </div>
                                  )}
                                </td>
                                <td className="py-2.5 px-3 align-top">
                                  <div className="flex flex-col gap-0.5 items-start">
                                    <Badge tone={statusTone(rel.status)}>{labelStatus(rel.status)}</Badge>
                                    <span className="text-[11px]" style={{ color: "var(--text-muted)" }}>
                                      {labelHealth(rel.healthStatus || "UNKNOWN")} · {formatShortTime(rel.createdAt)}
                                    </span>
                                  </div>
                                </td>
                                <td className="py-2.5 px-3 font-mono-num text-[11.5px] max-w-[240px] align-top">
                                  {isContainerDriver(rel.driver) ? (
                                    <div title={rel.imageRef || rel.imageDigest}>
                                      <div className="truncate font-medium" style={{ color: "var(--text-primary)" }}>
                                        {rel.imageRef || "—"}
                                      </div>
                                      <div className="text-[10.5px] flex items-center gap-1.5 flex-wrap mt-0.5" style={{ color: "var(--text-muted)" }}>
                                        <span>{t("functionHosting.replicasUnit", { count: rel.replicas || 1 })}</span>
                                        <span>· {rel.cpuMillicores}m · {rel.memoryMb}MB</span>
                                        {rel.imageDigest && <span>· {shortenDigest(rel.imageDigest)}</span>}
                                      </div>
                                    </div>
                                  ) : (
                                    <div className="truncate" title={rel.externalUrl} style={{ color: "var(--text-primary)" }}>
                                      {rel.externalUrl || rel.endpoints?.[0] || "—"}
                                    </div>
                                  )}
                                </td>
                                <td className="py-2.5 px-3 align-top">
                                  <div className="flex flex-col gap-1">
                                    <span className="text-[11.5px] font-medium">
                                      {t("functionHosting.discoveredCount", { count: rel.discoveredFunctions?.length ?? 0 })}
                                    </span>
                                    {rel.discoveredFunctions?.length > 0 && (
                                      <div className="flex flex-wrap gap-1 max-w-[170px]">
                                        {rel.discoveredFunctions.slice(0, 2).map((fn) => (
                                          <Badge key={fn.ref} tone="neutral" mono>
                                            {fn.ref}
                                          </Badge>
                                        ))}
                                      </div>
                                    )}
                                  </div>
                                </td>
                                <td className="py-2.5 px-3 align-top">
                                  <div className="flex items-center justify-end gap-1.5 flex-wrap">
                                    {hasLogs && (
                                      <Button
                                        variant="default"
                                        size="xs"
                                        icon={<Terminal size={11} />}
                                        onClick={() => void openLogs(rel.runtimeName, rel.version)}
                                        data-testid={`fn-logs-btn-${rel.version}`}
                                      >
                                        {t("functionHosting.btnViewLogs")}
                                      </Button>
                                    )}
                                    {canPromote && (
                                      <Button
                                        variant="success"
                                        size="xs"
                                        icon={<ArrowUpCircle size={11} />}
                                        loading={busyAction === `promote:${rel.version}`}
                                        onClick={() => void handlePromote(rel.runtimeName, rel.version)}
                                        data-testid={`fn-promote-btn-${rel.version}`}
                                      >
                                        {t("functionHosting.btnPromote")}
                                      </Button>
                                    )}
                                    {canRetire && (
                                      <Button
                                        variant="danger"
                                        size="xs"
                                        icon={<Trash2 size={11} />}
                                        loading={busyAction === `retire:${rel.version}`}
                                        onClick={() => void handleRetire(rel.runtimeName, rel.version)}
                                        data-testid={`fn-retire-btn-${rel.version}`}
                                      >
                                        {t("functionHosting.btnRetire")}
                                      </Button>
                                    )}
                                  </div>
                                </td>
                              </tr>
                            );
                          })}
                        </tbody>
                      </table>
                    )}
                  </CardBody>
                </Card>
              )}

              {/* Tab 2: Canary Traffic & Targeted Rules + Instant Rollback */}
              {detailTab === "rollout" && (
                <div className="flex flex-col gap-4" data-testid="fn-rollout-panel">
                  <Card>
                    <CardHeader
                      title={t("functionHosting.tabRollout")}
                      action={
                        <Button
                          variant="primary"
                          size="sm"
                          icon={<Save size={12} />}
                          loading={busyAction === "rollout"}
                          onClick={() => void handleSaveRollout()}
                          data-testid="fn-apply-rollout-btn"
                        >
                          {t("functionHosting.btnApplyRollout")}
                        </Button>
                      }
                    />
                    <CardBody className="flex flex-col gap-4">
                      <div className="grid grid-cols-1 md:grid-cols-2 gap-4">
                        <div>
                          <FieldLabel>{t("functionHosting.rolloutCanaryVersionLabel")}</FieldLabel>
                          <Select
                            className="w-full"
                            value={canaryVersion}
                            onChange={(e) => {
                              const next = e.target.value;
                              setCanaryVersion(next);
                              if (!next) setCanaryWeight(0);
                            }}
                            data-testid="fn-canary-version-select"
                          >
                            <option value="">{t("functionHosting.rolloutNoneOption")}</option>
                            {canaryCandidates.map((r) => (
                              <option key={r.id} value={r.version}>
                                {r.version} ({labelStatus(r.status)})
                              </option>
                            ))}
                          </Select>
                        </div>

                        <div>
                          <div className="flex items-center justify-between mb-1">
                            <FieldLabel>{t("functionHosting.rolloutWeightLabel")}</FieldLabel>
                            <Badge tone={canaryVersion && canaryWeight > 0 ? "amber" : "neutral"} mono>
                              {canaryVersion ? `${canaryWeight}%` : "0%"}
                            </Badge>
                          </div>
                          <input
                            type="range"
                            min={0}
                            max={100}
                            step={1}
                            disabled={!canaryVersion}
                            value={canaryVersion ? canaryWeight : 0}
                            onChange={(e) => setCanaryWeight(Number(e.target.value))}
                            className="w-full accent-amber-500 cursor-pointer disabled:opacity-40"
                            data-testid="fn-canary-weight-slider"
                          />
                          <div className="text-[11.5px] mt-1" style={{ color: "var(--text-muted)" }}>
                            {t("functionHosting.rolloutWeightDesc")}
                          </div>
                        </div>
                      </div>

                      {/* Targeted Routing Rules */}
                      <div className="flex flex-col gap-2 pt-2" style={{ borderTop: "1px solid var(--border-subtle)" }}>
                        <div className="flex items-center justify-between">
                          <span className="text-[12.5px] font-semibold" style={{ color: "var(--text-primary)" }}>
                            {t("functionHosting.rolloutRulesTitle")}
                          </span>
                          <Button
                            variant="default"
                            size="xs"
                            icon={<Plus size={12} />}
                            onClick={() =>
                              setRolloutRules((prev) => [
                                ...prev,
                                {
                                  id: `rule-${prev.length + 1}`,
                                  kind: "GROUP",
                                  matchValue: "",
                                  targetVersion: canaryVersion || routableReleases[0]?.version || "",
                                  description: "",
                                },
                              ])
                            }
                            data-testid="fn-add-rule-btn"
                          >
                            {t("functionHosting.btnAddRule")}
                          </Button>
                        </div>

                        {rolloutRules.length === 0 ? (
                          <div className="text-[12px] py-3" style={{ color: "var(--text-muted)" }}>
                            {t("functionHosting.rolloutRulesEmpty")}
                          </div>
                        ) : (
                          <div className="flex flex-col gap-2">
                            {rolloutRules.map((rule, idx) => (
                              <div
                                key={`${rule.id}-${idx}`}
                                className="grid grid-cols-1 md:grid-cols-12 gap-2 items-center p-2.5 rounded-[8px] border"
                                style={{ background: "var(--bg-surface-muted)", borderColor: "var(--border-subtle)" }}
                              >
                                <div className="md:col-span-3">
                                  <Select
                                    className="w-full"
                                    value={rule.kind}
                                    onChange={(e) =>
                                      setRolloutRules((prev) =>
                                        prev.map((item, i) => (i === idx ? { ...item, kind: e.target.value } : item)),
                                      )
                                    }
                                  >
                                    <option value="GROUP">{t("functionHosting.ruleKindGroup")}</option>
                                    <option value="BRANCH">{t("functionHosting.ruleKindBranch")}</option>
                                    <option value="HEADER">{t("functionHosting.ruleKindHeader")}</option>
                                  </Select>
                                </div>
                                <div className="md:col-span-3">
                                  <Input
                                    className="w-full"
                                    placeholder={t("functionHosting.ruleMatchPlaceholder")}
                                    value={rule.matchValue}
                                    onChange={(e) =>
                                      setRolloutRules((prev) =>
                                        prev.map((item, i) => (i === idx ? { ...item, matchValue: e.target.value } : item)),
                                      )
                                    }
                                  />
                                </div>
                                <div className="md:col-span-2">
                                  <Select
                                    className="w-full"
                                    value={rule.targetVersion}
                                    onChange={(e) =>
                                      setRolloutRules((prev) =>
                                        prev.map((item, i) => (i === idx ? { ...item, targetVersion: e.target.value } : item)),
                                      )
                                    }
                                  >
                                    {routableReleases.map((r) => (
                                      <option key={r.id} value={r.version}>
                                        {r.version}
                                      </option>
                                    ))}
                                  </Select>
                                </div>
                                <div className="md:col-span-3">
                                  <Input
                                    className="w-full"
                                    placeholder={t("functionHosting.ruleDescPlaceholder")}
                                    value={rule.description || ""}
                                    onChange={(e) =>
                                      setRolloutRules((prev) =>
                                        prev.map((item, i) => (i === idx ? { ...item, description: e.target.value } : item)),
                                      )
                                    }
                                  />
                                </div>
                                <div className="md:col-span-1 flex justify-end">
                                  <Button
                                    variant="danger"
                                    size="xs"
                                    onClick={() => setRolloutRules((prev) => prev.filter((_, i) => i !== idx))}
                                  >
                                    {t("functionHosting.btnRemoveRule")}
                                  </Button>
                                </div>
                              </div>
                            ))}
                          </div>
                        )}
                      </div>
                    </CardBody>
                  </Card>

                  {/* Instant Rollback Card */}
                  <Card>
                    <CardHeader
                      title={
                        <>
                          <RotateCcw size={14} style={{ color: "var(--warning)" }} />
                          <span>{t("functionHosting.rollbackTitle")}</span>
                        </>
                      }
                      subtitle={t("functionHosting.rollbackDesc")}
                    />
                    <CardBody className="grid grid-cols-1 md:grid-cols-12 gap-3 items-end">
                      <div className="md:col-span-4">
                        <FieldLabel>{t("functionHosting.rollbackTargetLabel")}</FieldLabel>
                        <Select
                          className="w-full"
                          value={rollbackTarget}
                          onChange={(e) => setRollbackTarget(e.target.value)}
                          data-testid="fn-rollback-target-select"
                        >
                          <option value="">{t("functionHosting.rollbackAutoOption")}</option>
                          {standbyCandidates.map((r) => (
                            <option key={r.id} value={r.version}>
                              {r.version} ({labelStatus(r.status)})
                            </option>
                          ))}
                        </Select>
                      </div>
                      <div className="md:col-span-5">
                        <FieldLabel>{t("functionHosting.rollbackReasonLabel")}</FieldLabel>
                        <Input
                          className="w-full"
                          placeholder={t("functionHosting.rollbackReasonPlaceholder")}
                          value={rollbackReason}
                          onChange={(e) => setRollbackReason(e.target.value)}
                          data-testid="fn-rollback-reason-input"
                        />
                      </div>
                      <div className="md:col-span-3 flex justify-end">
                        <Button
                          variant="warning"
                          size="md"
                          className="w-full"
                          icon={<RotateCcw size={13} />}
                          loading={busyAction === "rollback"}
                          onClick={() => void handleRollback()}
                          data-testid="fn-rollback-btn"
                        >
                          {t("functionHosting.rollbackConfirmBtn")}
                        </Button>
                      </div>
                    </CardBody>
                  </Card>
                </div>
              )}

              {/* Tab 3: Token & Circuit Breaker / Auto-Rollback Policy */}
              {detailTab === "policy" && (
                <Card data-testid="fn-policy-panel">
                  <CardHeader
                    title={t("functionHosting.policyTitle")}
                    action={
                      <Button
                        variant="primary"
                        size="sm"
                        icon={<Save size={12} />}
                        loading={busyAction === "policy"}
                        onClick={() => void handleSavePolicy()}
                        data-testid="fn-save-policy-btn"
                      >
                        {t("functionHosting.btnSavePolicy")}
                      </Button>
                    }
                  />
                  <CardBody className="flex flex-col gap-4">
                    <div className="grid grid-cols-1 md:grid-cols-2 gap-4">
                      <div>
                        <FieldLabel>{t("functionHosting.policyDriverLabel")}</FieldLabel>
                        <Select
                          className="w-full"
                          value={policyDriver}
                          onChange={(e) => setPolicyDriver(e.target.value)}
                        >
                          <option value="DOCKER">{labelDriver("DOCKER")}</option>
                          <option value="KUBERNETES">{labelDriver("KUBERNETES")}</option>
                          <option value="EXTERNAL">{labelDriver("EXTERNAL")}</option>
                        </Select>
                      </div>
                      <div>
                        <FieldLabel>{t("functionHosting.policyLanguageLabel")}</FieldLabel>
                        <Select
                          className="w-full"
                          value={policyLanguage}
                          onChange={(e) => setPolicyLanguage(e.target.value)}
                        >
                          <option value="go">{labelLanguage("go")}</option>
                          <option value="typescript">{labelLanguage("typescript")}</option>
                          <option value="python">{labelLanguage("python")}</option>
                          <option value="custom">{labelLanguage("custom")}</option>
                        </Select>
                      </div>
                    </div>

                    <div>
                      <FieldLabel>{t("functionHosting.policyDescLabel")}</FieldLabel>
                      <Input className="w-full" value={policyDesc} onChange={(e) => setPolicyDesc(e.target.value)} />
                    </div>

                    <div className="grid grid-cols-1 md:grid-cols-3 gap-4">
                      <div>
                        <FieldLabel>{t("functionHosting.policyTimeoutLabel")}</FieldLabel>
                        <Input
                          type="number"
                          min={100}
                          max={300000}
                          className="w-full"
                          value={policyTimeout}
                          onChange={(e) => setPolicyTimeout(Number(e.target.value))}
                        />
                      </div>
                      <div>
                        <FieldLabel>{t("functionHosting.policyConcurrencyLabel")}</FieldLabel>
                        <Input
                          type="number"
                          min={0}
                          max={1000}
                          className="w-full"
                          value={policyConcurrency}
                          onChange={(e) => setPolicyConcurrency(Number(e.target.value))}
                        />
                      </div>
                      <div>
                        <FieldLabel>{t("functionHosting.policyStandbyLabel")}</FieldLabel>
                        <Input
                          type="number"
                          min={0}
                          max={10}
                          className="w-full"
                          value={policyStandby}
                          onChange={(e) => setPolicyStandby(Number(e.target.value))}
                        />
                      </div>
                    </div>

                    <div
                      className="rounded-[9px] border p-3.5 flex flex-col gap-3"
                      style={{ background: "var(--bg-surface-muted)", borderColor: "var(--border-subtle)" }}
                    >
                      <Switch
                        checked={policyAutoRb}
                        onChange={setPolicyAutoRb}
                        label={<span className="font-semibold">{t("functionHosting.policyAutoRollbackToggle")}</span>}
                      />
                      <div className="grid grid-cols-1 md:grid-cols-2 gap-4">
                        <div>
                          <FieldLabel>{t("functionHosting.policyErrorRateLabel")}</FieldLabel>
                          <Input
                            type="number"
                            min={1}
                            max={100}
                            disabled={!policyAutoRb}
                            className="w-full"
                            value={policyErrRatePct}
                            onChange={(e) => setPolicyErrRatePct(Number(e.target.value))}
                          />
                        </div>
                        <div>
                          <FieldLabel>{t("functionHosting.policyMinSamplesLabel")}</FieldLabel>
                          <Input
                            type="number"
                            min={1}
                            max={10000}
                            disabled={!policyAutoRb}
                            className="w-full"
                            value={policyMinSamples}
                            onChange={(e) => setPolicyMinSamples(Number(e.target.value))}
                          />
                        </div>
                      </div>
                    </div>
                  </CardBody>
                </Card>
              )}

              {/* Tab 4: Hosting Audit Timeline */}
              {detailTab === "audit" && (
                <Card data-testid="fn-audit-panel">
                  <CardBody className="flex flex-col gap-2.5">
                    {auditEvents.length === 0 ? (
                      <EmptyState icon={<Clock size={18} />} title={t("functionHosting.auditEmpty")} />
                    ) : (
                      auditEvents.map((ev) => (
                        <div
                          key={ev.id}
                          className="rounded-[8px] border px-3.5 py-2.5 flex flex-wrap items-center justify-between gap-2 text-[12.5px]"
                          style={{ background: "var(--bg-surface-muted)", borderColor: "var(--border-subtle)" }}
                        >
                          <div className="flex items-center gap-2 flex-wrap min-w-0">
                            <Badge tone={auditTone(ev.action)}>{labelAuditAction(ev.action)}</Badge>
                            {(ev.fromVersion || ev.toVersion) && (
                              <Badge tone="neutral" mono>
                                {ev.fromVersion ? `${ev.fromVersion} -> ${ev.toVersion || "—"}` : ev.toVersion}
                              </Badge>
                            )}
                            <span className="truncate" style={{ color: "var(--text-primary)" }}>
                              {ev.summary}
                            </span>
                          </div>
                          <div className="flex items-center gap-2.5 text-[11.5px] shrink-0" style={{ color: "var(--text-muted)" }}>
                            <span>
                              {t("functionHosting.auditActor")}: {ev.actor}
                            </span>
                            <span className="font-mono-num">{formatShortTime(ev.createdAt)}</span>
                          </div>
                        </div>
                      ))
                    )}
                  </CardBody>
                </Card>
              )}
            </>
          )}
        </div>
      </div>

      {/* Deploy New Release Modal */}
      <Modal
        open={deployOpen}
        onClose={() => setDeployOpen(false)}
        title={t("functionHosting.deployModalTitle")}
        subtitle={t("functionHosting.deployModalSubtitle")}
        width={620}
        footer={
          <>
            <Button variant="default" onClick={() => setDeployOpen(false)}>
              {t("common.cancel")}
            </Button>
            <Button
              variant="primary"
              icon={<Rocket size={13} />}
              loading={busyAction === "deploy"}
              onClick={() => void handleDeploySubmit()}
              data-testid="fn-deploy-submit-btn"
            >
              {t("functionHosting.btnConfirmDeploy")}
            </Button>
          </>
        }
      >
        <div className="flex flex-col gap-3.5">
          {deployErr && (
            <Callout
              tone="danger"
              title={deployMissingRefs.length > 0 ? t("functionHosting.deployContractMismatchTitle") : undefined}
            >
              <div>{deployErr}</div>
              {deployMissingRefs.length > 0 && (
                <div className="mt-2">
                  <div className="text-[11.5px] font-medium mb-1">{t("functionHosting.deployContractMismatchHint")}</div>
                  <div className="flex flex-wrap gap-1.5">
                    {deployMissingRefs.map((ref) => (
                      <Badge key={ref} tone="red" mono>
                        {ref}
                      </Badge>
                    ))}
                  </div>
                </div>
              )}
            </Callout>
          )}

          <div className="grid grid-cols-1 sm:grid-cols-2 gap-3">
            <div>
              <FieldLabel required>{t("functionHosting.fieldRuntimeName")}</FieldLabel>
              <Input
                className="w-full"
                placeholder={t("functionHosting.fieldRuntimeNamePlaceholder")}
                value={deployRuntime}
                onChange={(e) => setDeployRuntime(e.target.value)}
                data-testid="fn-deploy-runtime-input"
              />
            </div>
            <div>
              <FieldLabel>{t("functionHosting.fieldVersion")}</FieldLabel>
              <Input
                className="w-full"
                placeholder={t("functionHosting.fieldVersionPlaceholder")}
                value={deployVersion}
                onChange={(e) => setDeployVersion(e.target.value)}
                data-testid="fn-deploy-version-input"
              />
            </div>
          </div>

          <div className="grid grid-cols-1 sm:grid-cols-2 gap-3">
            <div>
              <FieldLabel required>{t("functionHosting.fieldDriver")}</FieldLabel>
              <Select
                className="w-full"
                value={deployDriver}
                onChange={(e) => setDeployDriver(e.target.value)}
                data-testid="fn-deploy-driver-select"
              >
                <option value="DOCKER">{labelDriver("DOCKER")}</option>
                <option value="KUBERNETES">{labelDriver("KUBERNETES")}</option>
                <option value="EXTERNAL">{labelDriver("EXTERNAL")}</option>
              </Select>
            </div>
            <div>
              <FieldLabel>{t("functionHosting.fieldLanguage")}</FieldLabel>
              <Select
                className="w-full"
                value={deployLanguage}
                onChange={(e) => setDeployLanguage(e.target.value)}
              >
                <option value="go">{labelLanguage("go")}</option>
                <option value="typescript">{labelLanguage("typescript")}</option>
                <option value="python">{labelLanguage("python")}</option>
                <option value="custom">{labelLanguage("custom")}</option>
              </Select>
            </div>
          </div>

          {isContainerDriver(deployDriver) ? (
            <>
              <div>
                <FieldLabel required>{t("functionHosting.fieldImageRef")}</FieldLabel>
                <Input
                  className="w-full font-mono-num"
                  placeholder={t("functionHosting.fieldImageRefPlaceholder")}
                  value={deployImageRef}
                  onChange={(e) => setDeployImageRef(e.target.value)}
                  data-testid="fn-deploy-image-input"
                />
              </div>
              <div className="grid grid-cols-2 sm:grid-cols-5 gap-2.5">
                <div>
                  <FieldLabel>{t("functionHosting.fieldContainerPort")}</FieldLabel>
                  <Input
                    type="number"
                    className="w-full"
                    value={deployPort}
                    onChange={(e) => setDeployPort(Number(e.target.value))}
                  />
                </div>
                <div>
                  <FieldLabel>{t("functionHosting.fieldReplicas")}</FieldLabel>
                  <Input
                    type="number"
                    min={1}
                    max={8}
                    className="w-full"
                    value={deployReplicas}
                    onChange={(e) => setDeployReplicas(Number(e.target.value))}
                  />
                </div>
                <div>
                  <FieldLabel>{t("functionHosting.fieldCpuMillicores")}</FieldLabel>
                  <Input
                    type="number"
                    min={100}
                    max={8000}
                    className="w-full"
                    value={deployCpu}
                    onChange={(e) => setDeployCpu(Number(e.target.value))}
                  />
                </div>
                <div>
                  <FieldLabel>{t("functionHosting.fieldMemoryMb")}</FieldLabel>
                  <Input
                    type="number"
                    min={64}
                    max={8192}
                    className="w-full"
                    value={deployMem}
                    onChange={(e) => setDeployMem(Number(e.target.value))}
                  />
                </div>
                <div>
                  <FieldLabel>{t("functionHosting.fieldPidsLimit")}</FieldLabel>
                  <Input
                    type="number"
                    min={16}
                    max={2048}
                    className="w-full"
                    value={deployPids}
                    onChange={(e) => setDeployPids(Number(e.target.value))}
                  />
                </div>
              </div>
            </>
          ) : (
            <div>
              <FieldLabel required>{t("functionHosting.fieldExternalUrl")}</FieldLabel>
              <Input
                className="w-full font-mono-num"
                placeholder={t("functionHosting.fieldExternalUrlPlaceholder")}
                value={deployExternalUrl}
                onChange={(e) => setDeployExternalUrl(e.target.value)}
                data-testid="fn-deploy-url-input"
              />
            </div>
          )}

          <div>
            <FieldLabel>{t("functionHosting.fieldNotes")}</FieldLabel>
            <Textarea
              rows={2}
              className="w-full"
              placeholder={t("functionHosting.fieldNotesPlaceholder")}
              value={deployNotes}
              onChange={(e) => setDeployNotes(e.target.value)}
            />
          </div>

          <div className="flex flex-col gap-2 pt-1">
            <Switch
              checked={deployPromoteNow}
              onChange={setDeployPromoteNow}
              label={t("functionHosting.fieldPromoteNow")}
            />
            <Switch
              checked={deploySkipContract}
              onChange={setDeploySkipContract}
              label={t("functionHosting.fieldSkipContract")}
            />
          </div>
        </div>
      </Modal>

      {/* Container Logs Drawer */}
      <Drawer
        open={logsOpen}
        onClose={() => setLogsOpen(false)}
        title={
          logsTarget
            ? t("functionHosting.logsDrawerTitle", { name: logsTarget.runtimeName, version: logsTarget.version })
            : ""
        }
        subtitle={t("functionHosting.logsDrawerSubtitle", { tail: logsTail })}
        width={680}
        footer={
          <div className="flex items-center justify-between w-full gap-2">
            <div className="flex items-center gap-2">
              <span className="text-[12px]" style={{ color: "var(--text-secondary)" }}>
                {t("functionHosting.logsTailLabel")}
              </span>
              <Select
                value={String(logsTail)}
                onChange={(e) => {
                  const next = Number(e.target.value);
                  if (logsTarget) void openLogs(logsTarget.runtimeName, logsTarget.version, next);
                }}
              >
                <option value="100">100</option>
                <option value="200">200</option>
                <option value="500">500</option>
              </Select>
            </div>
            <div className="flex items-center gap-2">
              <Button
                variant="default"
                size="sm"
                icon={<RefreshCw size={12} />}
                loading={logsLoading}
                onClick={() => logsTarget && void openLogs(logsTarget.runtimeName, logsTarget.version, logsTail)}
              >
                {t("common.refresh")}
              </Button>
              <Button variant="primary" size="sm" onClick={() => setLogsOpen(false)}>
                {t("common.close")}
              </Button>
            </div>
          </div>
        }
      >
        <div className="flex flex-col gap-3 h-full" data-testid="fn-logs-drawer-body">
          {logsErr && <Callout tone="danger">{logsErr}</Callout>}
          {logsLoading ? (
            <div className="py-12 flex justify-center">
              <Spinner label={t("functionHosting.logsLoading")} />
            </div>
          ) : (
            <pre
              className="flex-1 rounded-[10px] p-4 font-mono-num text-[11.5px] leading-relaxed overflow-auto whitespace-pre-wrap break-all m-0"
              style={{
                background: "#0f172a",
                color: "#e2e8f0",
                border: "1px solid var(--border-subtle)",
                minHeight: 360,
              }}
              data-testid="fn-logs-pre"
            >
              {logsContent || t("functionHosting.logsEmpty")}
            </pre>
          )}
        </div>
      </Drawer>
        </>
      )}
    </div>
  );
}
