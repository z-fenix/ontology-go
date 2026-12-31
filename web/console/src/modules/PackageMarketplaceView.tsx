import {
  Archive,
  ArrowRight,
  ArrowUpCircle,
  CheckCircle2,
  Download,
  ExternalLink,
  GitBranch,
  Layers,
  Package,
  Plus,
  RefreshCw,
  RotateCcw,
  ShieldAlert,
  ShieldCheck,
  SlidersHorizontal,
  Trash2,
  Upload,
} from "lucide-react";
import { useCallback, useEffect, useMemo, useState } from "react";
import { useTranslation } from "react-i18next";
import {
  downloadPackageReleaseBlob,
  exportPackageBlob,
  inspectPackageArchive,
  installPackageArchive,
  listPackageReleases,
  listPackages,
  planPackageInstall,
  preflightPackage,
  publishPackageRelease,
  rollbackPackage,
  uninstallPackage,
  upgradePackage,
  yankPackageRelease,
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
  Select,
  Spinner,
  useToast,
  type BadgeTone,
} from "../design-system";
import { resolveOntologyName } from "../i18n/ontology";
import type {
  InspectPackageResult,
  OntologySummary,
  PackageDependency,
  PackageInstallRecord,
  PackagePlanResult,
  PackagePreflightResult,
  PackageReleaseRecord,
} from "../types";

interface PackageMarketplaceViewProps {
  session: SessionConfig;
  ontologies: OntologySummary[];
  onSwitchOntology?: (apiName: string) => void;
  onOntologyUpdated?: () => void;
}

type PackageTab = "registry" | "workflow" | "installed";

function triggerDownload(blob: Blob, filename: string) {
  const url = URL.createObjectURL(blob);
  const a = document.createElement("a");
  a.href = url;
  a.download = filename;
  document.body.appendChild(a);
  a.click();
  a.remove();
  window.setTimeout(() => URL.revokeObjectURL(url), 1000);
}

function formatBytes(n: number): string {
  if (n < 1024) return `${n} B`;
  if (n < 1024 * 1024) return `${(n / 1024).toFixed(1)} KB`;
  return `${(n / (1024 * 1024)).toFixed(2)} MB`;
}

export function PackageMarketplaceView({
  session,
  ontologies,
  onSwitchOntology,
  onOntologyUpdated,
}: PackageMarketplaceViewProps) {
  const { t } = useTranslation();
  const { toast } = useToast();

  const [tab, setTab] = useState<PackageTab>("workflow");

  // Registry state
  const [releases, setReleases] = useState<PackageReleaseRecord[]>([]);
  const [loadingReleases, setLoadingReleases] = useState(false);
  const [filterPkg, setFilterPkg] = useState("");
  const [showYanked, setShowYanked] = useState(false);
  const [publishing, setPublishing] = useState(false);

  // Export form state
  const [exportOnt, setExportOnt] = useState(session.ontology);
  const [pkgName, setPkgName] = useState(`${session.ontology}-package`);
  const [pkgVersion, setPkgVersion] = useState("1.0.0");
  const [pkgDesc, setPkgDesc] = useState("");
  const [exportDeps, setExportDeps] = useState<PackageDependency[]>([]);
  const [exporting, setExporting] = useState(false);
  const [lastExport, setLastExport] = useState<{
    filename: string;
    checksum: string;
    base64: string;
    blob: Blob;
  } | null>(null);

  // Inspect / Plan & Install state
  const [archiveBase64, setArchiveBase64] = useState("");
  const [archiveFilename, setArchiveFilename] = useState("");
  const [selectedReleaseRef, setSelectedReleaseRef] = useState<{ name: string; version: string } | null>(null);
  const [targetOntology, setTargetOntology] = useState("");
  const [inspectRes, setInspectRes] = useState<InspectPackageResult | null>(null);
  const [planRes, setPlanRes] = useState<PackagePlanResult | null>(null);
  const [planError, setPlanError] = useState("");
  const [bindings, setBindings] = useState<Record<string, string>>({});
  const [installDeps, setInstallDeps] = useState(true);
  const [inspecting, setInspecting] = useState(false);
  const [installing, setInstalling] = useState(false);
  const [installMsg, setInstallMsg] = useState<{ tone: "success" | "info" | "danger"; text: string } | null>(null);

  // Installed ledger state
  const [installed, setInstalled] = useState<PackageInstallRecord[]>([]);
  const [loadingList, setLoadingList] = useState(false);
  const [busyInstallId, setBusyInstallId] = useState("");

  // Zero-side-effect Promotion Preflight Drawer state
  const [preflightOpen, setPreflightOpen] = useState(false);
  const [preflighting, setPreflighting] = useState(false);
  const [preflightRes, setPreflightRes] = useState<PackagePreflightResult | null>(null);
  const [preflightErr, setPreflightErr] = useState("");

  const signatureTone = (status?: string): BadgeTone => {
    switch ((status || "UNSIGNED").toUpperCase()) {
      case "VERIFIED":
        return "green";
      case "UNTRUSTED":
        return "amber";
      case "INVALID":
        return "red";
      default:
        return "neutral";
    }
  };

  const renderSignatureBadge = (status?: string, alg?: string, keyId?: string) => {
    const norm = (status || "UNSIGNED").toUpperCase();
    const label = t(`packages.sig_${norm}`, norm);
    const algTag = alg ? ` · ${alg}` : "";
    const keyTag = keyId ? ` · ${keyId.slice(0, 8)}` : "";
    return (
      <Badge tone={signatureTone(norm)} mono title={keyId ? `${alg || ""} keyId=${keyId}` : label}>
        {norm === "VERIFIED" ? <ShieldCheck size={11} /> : norm === "INVALID" || norm === "UNTRUSTED" ? <ShieldAlert size={11} /> : null}
        {label}
        {algTag}
        {keyTag}
      </Badge>
    );
  };

  const runPromotionPreflight = async (opts?: {
    targetOnt?: string;
    packageName?: string;
    packageVersion?: string;
    archiveB64?: string;
  }) => {
    const tOnt = (opts?.targetOnt || targetOntology || activeManifest?.sourceOntology || session.ontology || "mro").trim();
    setPreflightOpen(true);
    setPreflighting(true);
    setPreflightErr("");
    setPreflightRes(null);
    try {
      const payload: {
        archiveBase64?: string;
        packageName?: string;
        packageVersion?: string;
        bindings?: Record<string, string>;
      } = { bindings };
      if (opts?.archiveB64) {
        payload.archiveBase64 = opts.archiveB64;
      } else if (opts?.packageName) {
        payload.packageName = opts.packageName;
        payload.packageVersion = opts.packageVersion;
      } else if (archiveBase64) {
        payload.archiveBase64 = archiveBase64;
      } else if (selectedReleaseRef) {
        payload.packageName = selectedReleaseRef.name;
        payload.packageVersion = selectedReleaseRef.version;
      }
      const res = await preflightPackage(session, tOnt, payload);
      setPreflightRes(res);
    } catch (e) {
      setPreflightErr((e as Error).message);
    } finally {
      setPreflighting(false);
    }
  };

  useEffect(() => {
    setExportOnt(session.ontology);
    setPkgName(`${session.ontology}-package`);
  }, [session.ontology]);

  const loadReleases = useCallback(async () => {
    setLoadingReleases(true);
    try {
      const list = await listPackageReleases(session, { includeYanked: showYanked });
      setReleases(list);
    } catch {
      setReleases([]);
    } finally {
      setLoadingReleases(false);
    }
  }, [session, showYanked]);

  const loadInstalled = useCallback(async () => {
    setLoadingList(true);
    try {
      const list = await listPackages(session);
      setInstalled(list);
    } catch {
      setInstalled([]);
    } finally {
      setLoadingList(false);
    }
  }, [session]);

  useEffect(() => {
    void loadReleases();
    void loadInstalled();
  }, [loadReleases, loadInstalled]);

  // Map latest non-yanked release per packageName so Installed table can offer 1-click Upgrade.
  const latestReleaseByPkg = useMemo(() => {
    const map = new Map<string, PackageReleaseRecord>();
    for (const rel of releases) {
      if (rel.yanked) continue;
      if (!map.has(rel.packageName)) {
        map.set(rel.packageName, rel);
      }
    }
    return map;
  }, [releases]);

  const filteredReleases = useMemo(() => {
    const q = filterPkg.trim().toLowerCase();
    if (!q) return releases;
    return releases.filter((r) => r.packageName.toLowerCase().includes(q) || r.packageVersion.toLowerCase().includes(q));
  }, [releases, filterPkg]);

  const runPlanFromArchive = async (b64: string, nextTarget?: string) => {
    if (!b64) return;
    setInspecting(true);
    setInstallMsg(null);
    setPlanError("");
    setSelectedReleaseRef(null);
    try {
      const res = await inspectPackageArchive(session, b64, nextTarget);
      setInspectRes(res);
      const tOnt = nextTarget ?? res.targetOntology;
      setTargetOntology(tOnt);
      const initBindings: Record<string, string> = {};
      for (const slot of res.bindings ?? []) {
        initBindings[slot.key] = slot.defaultValue || "";
      }
      setBindings(initBindings);
      if (res.dependencyError) {
        setPlanError(res.dependencyError);
        setPlanRes(null);
      } else {
        setPlanRes({
          packageName: res.manifest.name,
          packageVersion: res.manifest.version,
          targetOntology: tOnt,
          steps: res.dependencyPlan ?? [],
          ownershipConflicts: res.ownershipConflicts ?? [],
          bindings: res.bindings ?? [],
          manifest: res.manifest,
        });
      }
    } catch (e) {
      setInspectRes(null);
      setPlanRes(null);
      toast(t("packages.installFailedToast"), { tone: "danger", detail: (e as Error).message });
    } finally {
      setInspecting(false);
    }
  };

  const runPlanFromRegistry = async (name: string, version: string, nextTarget?: string) => {
    setTab("workflow");
    setInspecting(true);
    setInstallMsg(null);
    setPlanError("");
    setArchiveBase64("");
    setArchiveFilename("");
    setInspectRes(null);
    setSelectedReleaseRef({ name, version });
    try {
      const plan = await planPackageInstall(session, {
        packageName: name,
        packageVersion: version,
        targetOntology: nextTarget || undefined,
      });
      setPlanRes(plan);
      setTargetOntology(plan.targetOntology);
      const initBindings: Record<string, string> = {};
      for (const slot of plan.bindings ?? []) {
        initBindings[slot.key] = slot.defaultValue || "";
      }
      setBindings(initBindings);
    } catch (e) {
      setPlanRes(null);
      setPlanError((e as Error).message);
    } finally {
      setInspecting(false);
    }
  };

  const handleExport = async (mode: "download" | "publish" | "inspect") => {
    setExporting(true);
    try {
      const cleanDeps = exportDeps.filter((d) => d.name.trim() && d.versionRange.trim());
      const res = await exportPackageBlob(session, {
        ontology: exportOnt,
        packageName: pkgName.trim() || undefined,
        packageVersion: pkgVersion.trim() || undefined,
        description: pkgDesc.trim() || undefined,
        dependencies: cleanDeps.length > 0 ? cleanDeps : undefined,
      });
      setLastExport(res);
      if (mode === "download") {
        triggerDownload(res.blob, res.filename);
        toast(t("packages.exportBuiltToast", { filename: res.filename }), { tone: "success" });
      } else if (mode === "publish") {
        const rel = await publishPackageRelease(session, res.base64);
        toast(t("packages.releasePublishedToast", { name: rel.packageName, version: rel.packageVersion }), { tone: "success" });
        await loadReleases();
        setTab("registry");
      } else {
        toast(t("packages.exportBuiltToast", { filename: res.filename }), { tone: "success" });
        setArchiveBase64(res.base64);
        setArchiveFilename(res.filename);
        await runPlanFromArchive(res.base64, `${exportOnt}_pkg_demo`);
      }
    } catch (e) {
      toast(t("packages.exportFailedToast"), { tone: "danger", detail: (e as Error).message });
    } finally {
      setExporting(false);
    }
  };

  const handleUploadFile = (file: File | undefined, publishDirectly: boolean) => {
    if (!file) return;
    const reader = new FileReader();
    reader.onload = async () => {
      const dataUrl = String(reader.result || "");
      const idx = dataUrl.indexOf(",");
      const b64 = idx >= 0 ? dataUrl.slice(idx + 1) : dataUrl;
      if (publishDirectly) {
        setPublishing(true);
        try {
          const rel = await publishPackageRelease(session, b64);
          toast(t("packages.releasePublishedToast", { name: rel.packageName, version: rel.packageVersion }), { tone: "success" });
          await loadReleases();
        } catch (e) {
          toast((e as Error).message, { tone: "danger" });
        } finally {
          setPublishing(false);
        }
      } else {
        setArchiveBase64(b64);
        setArchiveFilename(file.name);
        await runPlanFromArchive(b64, targetOntology || undefined);
      }
    };
    reader.readAsDataURL(file);
  };

  const handleInstall = async (dryRun: boolean) => {
    if (!archiveBase64 && !selectedReleaseRef) return;
    setInstalling(true);
    setInstallMsg(null);
    try {
      const hasExternalDeps =
        (activeManifest?.dependencies?.length ?? 0) > 0 ||
        activeSteps.some((s) => s.packageName !== activeManifest?.name && s.action !== "SATISFIED");
      const payload: {
        archiveBase64?: string;
        packageName?: string;
        packageVersion?: string;
        targetOntology?: string;
        bindings?: Record<string, string>;
        installDependencies?: boolean;
        dryRun?: boolean;
      } = {
        targetOntology: targetOntology.trim() || undefined,
        bindings,
        dryRun,
      };
      if (archiveBase64) payload.archiveBase64 = archiveBase64;
      if (selectedReleaseRef) {
        payload.packageName = selectedReleaseRef.name;
        payload.packageVersion = selectedReleaseRef.version;
      }
      if (installDeps && hasExternalDeps) {
        payload.installDependencies = true;
      }
      const res = await installPackageArchive(session, payload);
      if (dryRun) {
        setInstallMsg({
          tone: "info",
          text: t("packages.dryRunPassedMsg", {
            name: res.manifest.name,
            version: res.manifest.version,
            target: targetOntology || res.manifest.sourceOntology,
            status: res.publish.status,
          }),
        });
      } else {
        setInstallMsg({
          tone: "success",
          text: t("packages.installSuccessMsg", {
            name: res.manifest.name,
            version: res.manifest.version,
            steps: res.installedSteps?.length || 1,
            target: res.install?.targetOntology || targetOntology,
            ontVersion: res.publish.version,
          }),
        });
        toast(t("packages.installSuccessToast"), { tone: "success" });
        await loadInstalled();
        onOntologyUpdated?.();
      }
    } catch (e) {
      setInstallMsg({ tone: "danger", text: (e as Error).message });
      toast(t("packages.installFailedToast"), { tone: "danger", detail: (e as Error).message });
    } finally {
      setInstalling(false);
    }
  };

  const handleYankToggle = async (rel: PackageReleaseRecord) => {
    try {
      await yankPackageRelease(session, rel.packageName, rel.packageVersion, !rel.yanked);
      toast(t("packages.yankUpdatedToast", { name: rel.packageName, version: rel.packageVersion }), { tone: "success" });
      await loadReleases();
    } catch (e) {
      toast((e as Error).message, { tone: "danger" });
    }
  };

  const handleDownloadRelease = async (rel: PackageReleaseRecord) => {
    try {
      const res = await downloadPackageReleaseBlob(session, rel.packageName, rel.packageVersion);
      triggerDownload(res.blob, res.filename);
    } catch (e) {
      toast((e as Error).message, { tone: "danger" });
    }
  };

  const handleUpgrade = async (rec: PackageInstallRecord, targetVer: string) => {
    setBusyInstallId(rec.id);
    try {
      const res = await upgradePackage(session, {
        packageName: rec.packageName,
        targetOntology: rec.targetOntology,
        targetVersion: targetVer,
        installDependencies: true,
      });
      toast(t("packages.upgradeSuccessToast", { name: res.packageName, from: res.fromVersion, to: res.toVersion }), { tone: "success" });
      await loadInstalled();
      onOntologyUpdated?.();
    } catch (e) {
      toast((e as Error).message, { tone: "danger" });
    } finally {
      setBusyInstallId("");
    }
  };

  const handleRollback = async (rec: PackageInstallRecord) => {
    setBusyInstallId(rec.id);
    try {
      const res = await rollbackPackage(session, {
        packageName: rec.packageName,
        targetOntology: rec.targetOntology,
      });
      toast(t("packages.rollbackSuccessToast", { name: res.packageName, from: res.fromVersion, to: res.toVersion }), { tone: "success" });
      await loadInstalled();
      onOntologyUpdated?.();
    } catch (e) {
      toast((e as Error).message, { tone: "danger" });
    } finally {
      setBusyInstallId("");
    }
  };

  const handleUninstall = async (rec: PackageInstallRecord) => {
    setBusyInstallId(rec.id);
    try {
      await uninstallPackage(session, {
        packageName: rec.packageName,
        targetOntology: rec.targetOntology,
      });
      toast(t("packages.uninstallSuccessToast", { name: rec.packageName, version: rec.packageVersion }), { tone: "success" });
      await loadInstalled();
      onOntologyUpdated?.();
    } catch (e) {
      toast((e as Error).message, { tone: "danger" });
    } finally {
      setBusyInstallId("");
    }
  };

  const activeManifest = inspectRes?.manifest ?? planRes?.manifest ?? null;
  const activeSignature = inspectRes?.signature ?? planRes?.signature ?? null;
  const activeBindings = inspectRes?.bindings ?? planRes?.bindings ?? [];
  const activeSteps = planRes?.steps ?? inspectRes?.dependencyPlan ?? [];
  const activeConflicts = planRes?.ownershipConflicts ?? inspectRes?.ownershipConflicts ?? [];

  return (
    <div className="flex flex-col gap-4" data-testid="package-marketplace-view">
      {/* Tab Strip */}
      <div className="flex flex-wrap items-center justify-between gap-2 border-b pb-2" style={{ borderColor: "var(--border-subtle)" }}>
        <div className="flex flex-wrap items-center gap-2">
          <Button
            size="sm"
            variant={tab === "registry" ? "primary" : "default"}
            icon={<Archive size={13} />}
            onClick={() => setTab("registry")}
            data-testid="pkg-tab-registry"
          >
            {t("packages.tabRegistry")} ({releases.length})
          </Button>
          <Button
            size="sm"
            variant={tab === "workflow" ? "primary" : "default"}
            icon={<GitBranch size={13} />}
            onClick={() => setTab("workflow")}
            data-testid="pkg-tab-workflow"
          >
            {t("packages.tabWorkflow")}
          </Button>
          <Button
            size="sm"
            variant={tab === "installed" ? "primary" : "default"}
            icon={<ShieldCheck size={13} />}
            onClick={() => setTab("installed")}
            data-testid="pkg-tab-installed"
          >
            {t("packages.tabInstalled")} ({installed.length})
          </Button>
        </div>
        <Button
          size="xs"
          icon={<RefreshCw size={11} />}
          onClick={() => {
            void loadReleases();
            void loadInstalled();
          }}
        >
          {t("packages.refreshBtn")}
        </Button>
      </div>

      {/* TAB 1: TENANT IMMUTABLE RELEASE REGISTRY */}
      {tab === "registry" && (
        <Card className="overflow-hidden">
          <CardHeader
            title={
              <span className="flex items-center gap-1.5">
                <Archive size={15} style={{ color: "var(--accent)" }} />
                {t("packages.registryTitle")}
              </span>
            }
            action={
              <div className="flex flex-wrap items-center gap-2">
                <Input
                  value={filterPkg}
                  onChange={(e) => setFilterPkg(e.target.value)}
                  placeholder={t("packages.filterPackagePlaceholder")}
                  className="h-7 w-44 text-[12px]"
                />
                <label className="inline-flex items-center gap-1.5 text-[12px] cursor-pointer" style={{ color: "var(--text-muted)" }}>
                  <input
                    type="checkbox"
                    checked={showYanked}
                    onChange={(e) => setShowYanked(e.target.checked)}
                  />
                  {t("packages.showYankedLabel")}
                </label>
                <label className="cursor-pointer">
                  <input
                    type="file"
                    accept=".gz,.tar.gz,.ontopkg.tar.gz"
                    className="hidden"
                    onChange={(e) => handleUploadFile(e.target.files?.[0], true)}
                  />
                  <span
                    className="inline-flex items-center gap-1.5 rounded-lg border px-2.5 py-1 text-[12px] font-medium"
                    style={{ borderColor: "var(--accent)", background: "var(--bg-surface-muted)", color: "var(--text-primary)" }}
                  >
                    <Upload size={12} /> {publishing ? "..." : t("packages.uploadReleaseBtn")}
                  </span>
                </label>
              </div>
            }
          />
          <CardBody className="pb-2 pt-2">
            <p className="text-[12px] m-0" style={{ color: "var(--text-muted)" }}>
              {t("packages.registrySubtitle")}
            </p>
          </CardBody>
          {loadingReleases ? (
            <CardBody className="py-8 text-center"><Spinner /></CardBody>
          ) : filteredReleases.length === 0 ? (
            <CardBody className="py-8">
              <EmptyState title={t("packages.emptyReleasesTitle")} description={t("packages.emptyReleasesDesc")} />
            </CardBody>
          ) : (
            <div className="overflow-x-auto">
              <table className="console-table compact">
                <thead>
                  <tr>
                    <th>{t("packages.colPkgVer")}</th>
                    <th>{t("packages.colSignature")}</th>
                    <th>{t("packages.colDeps")}</th>
                    <th>{t("packages.colOwned")}</th>
                    <th>{t("packages.colStatus")}</th>
                    <th className="text-right whitespace-nowrap">{t("packages.colActions")}</th>
                  </tr>
                </thead>
                <tbody>
                  {filteredReleases.map((rel) => (
                    <tr key={rel.id} data-testid={`pkg-release-${rel.packageName}-${rel.packageVersion}`}>
                      <td className="font-mono-num text-[12px]">
                        <div className="flex flex-wrap items-center gap-1.5">
                          <strong>{rel.packageName}</strong>
                          <Badge tone="blue" mono>v{rel.packageVersion}</Badge>
                          <span className="text-[11px]" style={{ color: "var(--text-muted)" }}>
                            {rel.sourceOntology || "—"} · {formatBytes(rel.archiveSize)}
                          </span>
                        </div>
                        {rel.description && (
                          <div className="text-[11px] font-sans mt-0.5 truncate max-w-[340px]" style={{ color: "var(--text-muted)" }}>
                            {rel.description}
                          </div>
                        )}
                      </td>
                      <td className="whitespace-nowrap">
                        {renderSignatureBadge(rel.signatureStatus, rel.signatureAlg, rel.signerKeyId)}
                      </td>
                      <td>
                        {(rel.dependencies ?? []).length === 0 ? (
                          <span className="text-[11.5px]" style={{ color: "var(--text-muted)" }}>{t("packages.noDepsLabel")}</span>
                        ) : (
                          <div className="flex flex-wrap gap-1">
                            {rel.dependencies.map((d) => (
                              <Badge key={`${d.name}-${d.versionRange}`} tone="neutral" mono>
                                {d.name} {d.versionRange}
                              </Badge>
                            ))}
                          </div>
                        )}
                      </td>
                      <td className="text-[11.5px] whitespace-nowrap" style={{ color: "var(--text-muted)" }}>
                        {t("packages.ownedSummary", {
                          objects: rel.ownedAssets?.objectTypes?.length ?? 0,
                          actions: rel.ownedAssets?.actionTypes?.length ?? 0,
                          links: rel.ownedAssets?.linkTypes?.length ?? 0,
                        })}
                      </td>
                      <td className="whitespace-nowrap">
                        <Badge tone={rel.yanked ? "amber" : "green"}>
                          {rel.yanked ? t("packages.statusYanked") : t("packages.statusPublished")}
                        </Badge>
                      </td>
                      <td className="text-right whitespace-nowrap">
                        <div className="inline-flex items-center gap-1.5">
                          <Button
                            size="xs"
                            icon={<ShieldCheck size={11} />}
                            onClick={() =>
                              void runPromotionPreflight({
                                targetOnt: rel.sourceOntology || session.ontology,
                                packageName: rel.packageName,
                                packageVersion: rel.packageVersion,
                              })
                            }
                            data-testid={`pkg-preflight-rel-${rel.packageName}-${rel.packageVersion}`}
                          >
                            {t("packages.preflightBtn")}
                          </Button>
                          <Button
                            size="xs"
                            variant="primary"
                            icon={<ArrowRight size={11} />}
                            onClick={() => void runPlanFromRegistry(rel.packageName, rel.packageVersion)}
                            data-testid={`pkg-plan-rel-${rel.packageName}-${rel.packageVersion}`}
                          >
                            {t("packages.planInstallBtn")}
                          </Button>
                          <Button size="xs" icon={<Download size={11} />} onClick={() => void handleDownloadRelease(rel)}>
                            {t("packages.downloadBtn")}
                          </Button>
                          <Button size="xs" onClick={() => void handleYankToggle(rel)}>
                            {rel.yanked ? t("packages.unyankBtn") : t("packages.yankBtn")}
                          </Button>
                        </div>
                      </td>
                    </tr>
                  ))}
                </tbody>
              </table>
            </div>
          )}
          {installed.some((r) => (r.status || "ACTIVE") === "ACTIVE") && (
            <div
              className="border-t px-4 py-3 flex flex-col gap-2"
              style={{ borderColor: "var(--border-subtle)" }}
              data-testid="pkg-dependency-topology-panel"
            >
              <div className="text-[12px] font-semibold flex items-center gap-1.5" style={{ color: "var(--text-primary)" }}>
                <GitBranch size={13} style={{ color: "var(--accent)" }} />
                {t("packages.topologyTreeHeading")}
              </div>
              <div className="flex flex-wrap gap-2">
                {installed
                  .filter((r) => (r.status || "ACTIVE") === "ACTIVE")
                  .map((r) => {
                    const deps = r.manifest?.dependencies || [];
                    return (
                      <div
                        key={`topo-${r.id}`}
                        className="rounded-md border px-2.5 py-1.5 text-[11.5px] font-mono-num flex flex-wrap items-center gap-1.5"
                        style={{ borderColor: "var(--border-subtle)", background: "var(--bg-subtle)" }}
                      >
                        <strong style={{ color: "var(--text-primary)" }}>
                          {r.packageName}@{r.packageVersion}
                        </strong>
                        <Badge tone="neutral" mono>{r.targetOntology}</Badge>
                        {deps.length === 0 ? (
                          <span style={{ color: "var(--text-muted)" }}>· {t("packages.rootPackageTag")}</span>
                        ) : (
                          deps.map((d) => (
                            <Badge key={d.name} tone="blue" mono>
                              → {d.name} {d.versionRange}
                            </Badge>
                          ))
                        )}
                      </div>
                    );
                  })}
              </div>
            </div>
          )}
        </Card>
      )}

      {/* TAB 2: EXPORT, DEPENDENCY PLAN & PARAMETERIZED INSTALL */}
      {tab === "workflow" && (
        <div className="grid grid-cols-12 gap-4 items-start">
          {/* Left: Export with SemVer Dependencies */}
          <Card className="col-span-12 lg:col-span-5">
            <CardHeader
              title={
                <span className="flex items-center gap-1.5">
                  <Package size={15} style={{ color: "var(--accent)" }} />
                  {t("packages.exportCardTitle")}
                </span>
              }
            />
            <CardBody className="flex flex-col gap-3">
              <p className="text-[12px] m-0" style={{ color: "var(--text-muted)" }}>
                {t("packages.exportCardDesc")}
              </p>
              <div>
                <FieldLabel required>{t("packages.sourceOntLabel")}</FieldLabel>
                <Select
                  value={exportOnt}
                  onChange={(e) => {
                    setExportOnt(e.target.value);
                    setPkgName(`${e.target.value}-package`);
                  }}
                >
                  {ontologies.map((o) => (
                    <option key={o.apiName} value={o.apiName}>
                      {resolveOntologyName(o.apiName, o.displayName)} ({o.apiName} · v{o.activeVersion ?? 0})
                    </option>
                  ))}
                </Select>
              </div>
              <div className="grid grid-cols-2 gap-2.5">
                <div>
                  <FieldLabel>{t("packages.pkgNameLabel")}</FieldLabel>
                  <Input value={pkgName} onChange={(e) => setPkgName(e.target.value)} className="font-mono-num text-[12px]" />
                </div>
                <div>
                  <FieldLabel>{t("packages.pkgVersionLabel")}</FieldLabel>
                  <Input value={pkgVersion} onChange={(e) => setPkgVersion(e.target.value)} className="font-mono-num text-[12px]" />
                </div>
              </div>
              <div>
                <FieldLabel>{t("packages.pkgDescLabel")}</FieldLabel>
                <Input
                  value={pkgDesc}
                  onChange={(e) => setPkgDesc(e.target.value)}
                  placeholder={t("packages.pkgDescPlaceholder")}
                />
              </div>

              {/* SemVer Dependencies Builder */}
              <div className="border-t pt-2.5 flex flex-col gap-2" style={{ borderColor: "var(--border-subtle)" }}>
                <div className="flex items-center justify-between gap-2">
                  <FieldLabel>{t("packages.depsEditorLabel")}</FieldLabel>
                  <Button
                    size="xs"
                    icon={<Plus size={11} />}
                    onClick={() => setExportDeps((prev) => [...prev, { name: "", versionRange: "^1.0.0" }])}
                  >
                    {t("packages.addDepBtn")}
                  </Button>
                </div>
                {exportDeps.map((dep, idx) => (
                  <div key={idx} className="flex items-center gap-1.5">
                    <Input
                      value={dep.name}
                      onChange={(e) =>
                        setExportDeps((prev) => prev.map((it, i) => (i === idx ? { ...it, name: e.target.value } : it)))
                      }
                      placeholder={t("packages.depNamePlaceholder")}
                      className="h-8 text-[12px] font-mono-num"
                    />
                    <Input
                      value={dep.versionRange}
                      onChange={(e) =>
                        setExportDeps((prev) => prev.map((it, i) => (i === idx ? { ...it, versionRange: e.target.value } : it)))
                      }
                      placeholder={t("packages.depRangePlaceholder")}
                      className="h-8 w-28 text-[12px] font-mono-num"
                    />
                    <Button
                      size="xs"
                      onClick={() => setExportDeps((prev) => prev.filter((_, i) => i !== idx))}
                    >
                      {t("packages.removeDepBtn")}
                    </Button>
                  </div>
                ))}
              </div>

              <div className="flex flex-wrap items-center gap-2 pt-1">
                <Button
                  variant="primary"
                  size="sm"
                  icon={<Upload size={13} />}
                  loading={exporting}
                  onClick={() => void handleExport("publish")}
                  data-testid="pkg-export-publish-btn"
                >
                  {t("packages.exportPublishBtn")}
                </Button>
                <Button
                  size="sm"
                  icon={<ArrowRight size={13} />}
                  loading={exporting}
                  onClick={() => void handleExport("inspect")}
                  data-testid="pkg-export-inspect-btn"
                >
                  {t("packages.exportInspectBtn")}
                </Button>
                <Button
                  size="sm"
                  icon={<Download size={13} />}
                  loading={exporting}
                  onClick={() => void handleExport("download")}
                  data-testid="pkg-export-download-btn"
                >
                  {t("packages.exportDownloadBtn")}
                </Button>
              </div>

              {lastExport && (
                <Callout tone="success" title={lastExport.filename}>
                  <div className="flex items-center justify-between gap-2 text-[11.5px] font-mono-num">
                    <span className="truncate">SHA-256: {lastExport.checksum}</span>
                    <Button size="xs" icon={<Download size={11} />} onClick={() => triggerDownload(lastExport.blob, lastExport.filename)}>
                      {t("packages.saveBtn")}
                    </Button>
                  </div>
                </Callout>
              )}
            </CardBody>
          </Card>

          {/* Right: Plan, Ownership Conflicts, Bindings & Install */}
          <Card className="col-span-12 lg:col-span-7">
            <CardHeader
              title={
                <span className="flex items-center gap-1.5">
                  <Layers size={15} style={{ color: "var(--accent)" }} />
                  {t("packages.inspectCardTitle")}
                </span>
              }
              action={
                activeManifest ? (
                  <Badge tone="green">
                    <ShieldCheck size={11} /> {t("packages.verifiedBadge")}
                  </Badge>
                ) : undefined
              }
            />
            <CardBody className="flex flex-col gap-3">
              <div className="flex flex-wrap items-center justify-between gap-2 rounded-lg border border-dashed p-3" style={{ borderColor: "var(--border-strong)" }}>
                <div className="text-[12px]">
                  <div className="font-medium" style={{ color: "var(--text-primary)" }}>
                    {selectedReleaseRef
                      ? t("packages.registrySourceBadge", { name: selectedReleaseRef.name, version: selectedReleaseRef.version })
                      : archiveFilename || t("packages.uploadPromptTitle")}
                  </div>
                  <div className="text-[11px]" style={{ color: "var(--text-muted)" }}>
                    {t("packages.uploadPromptDesc")}
                  </div>
                </div>
                <label className="cursor-pointer">
                  <input
                    type="file"
                    accept=".gz,.tar.gz,.ontopkg.tar.gz"
                    className="hidden"
                    onChange={(e) => handleUploadFile(e.target.files?.[0], false)}
                  />
                  <span
                    className="inline-flex items-center gap-1.5 rounded-lg border px-3 py-1.5 text-[12px] font-medium"
                    style={{ borderColor: "var(--border-subtle)", background: "var(--bg-surface-muted)" }}
                  >
                    <Upload size={12} /> {t("packages.chooseFileBtn")}
                  </span>
                </label>
              </div>

              {inspecting ? (
                <div className="py-8 text-center">
                  <Spinner label={t("packages.inspectingLabel")} />
                </div>
              ) : planError && !activeManifest ? (
                <Callout tone="danger" title={t("packages.dependencyErrorTitle")}>
                  {planError}
                </Callout>
              ) : !activeManifest ? (
                <EmptyState title={t("packages.noPackageTitle")} description={t("packages.noPackageDesc")} />
              ) : (
                <>
                  {/* Verified Manifest Overview */}
                  <div
                    className="rounded-lg border p-3 flex flex-col gap-2"
                    style={{ background: "var(--bg-surface-muted)", borderColor: "var(--border-subtle)" }}
                  >
                    <div className="flex flex-wrap items-center justify-between gap-2">
                      <div className="flex items-center gap-2">
                        <strong className="font-mono-num text-[13px]">{activeManifest.name}</strong>
                        <Badge tone="blue" mono>v{activeManifest.version}</Badge>
                        <Badge tone="neutral" mono>
                          {t("packages.filesCount", { count: activeManifest.files?.length ?? 0 })}
                        </Badge>
                      </div>
                      {inspectRes && (
                        <Badge tone={inspectRes.targetExists ? "amber" : "green"}>
                          {inspectRes.targetExists
                            ? t("packages.targetExistsBadge", { version: inspectRes.existingVersion ?? 0 })
                            : t("packages.cleanTargetBadge")}
                        </Badge>
                      )}
                    </div>
                    <div className="text-[11px] font-mono-num truncate" style={{ color: "var(--text-muted)" }}>
                      SHA-256: {activeManifest.checksumSha256}
                    </div>
                    {activeSignature && (
                      <div className="flex flex-wrap items-center gap-2 pt-1 text-[11.5px]" data-testid="pkg-workflow-signature">
                        {renderSignatureBadge(activeSignature.status, activeSignature.algorithm, activeSignature.keyId)}
                        <Badge tone={activeSignature.trusted ? "green" : "neutral"}>
                          {activeSignature.trusted ? t("packages.sigTrustedBadge") : t("packages.sigUntrustedBadge")}
                        </Badge>
                        {activeSignature.signedBy && (
                          <span className="font-mono-num" style={{ color: "var(--text-muted)" }}>
                            {t("packages.sigSignedByLabel")}: {activeSignature.signedBy}
                          </span>
                        )}
                      </div>
                    )}
                  </div>

                  {/* Target Ontology & Re-check */}
                  <div className="grid grid-cols-1 sm:grid-cols-2 gap-3 items-end">
                    <div>
                      <FieldLabel required>{t("packages.targetOntLabel")}</FieldLabel>
                      <Input
                        value={targetOntology}
                        onChange={(e) => setTargetOntology(e.target.value)}
                        className="font-mono-num text-[12px]"
                        data-testid="pkg-target-ontology-input"
                      />
                    </div>
                    <Button
                      size="sm"
                      icon={<RefreshCw size={12} />}
                      onClick={() => {
                        if (selectedReleaseRef) {
                          void runPlanFromRegistry(selectedReleaseRef.name, selectedReleaseRef.version, targetOntology);
                        } else if (archiveBase64) {
                          void runPlanFromArchive(archiveBase64, targetOntology);
                        }
                      }}
                    >
                      {t("packages.recheckPlanBtn")}
                    </Button>
                  </div>

                  {/* Dependency Resolution Error */}
                  {planError && (
                    <Callout tone="danger" title={t("packages.dependencyErrorTitle")}>
                      {planError}
                    </Callout>
                  )}

                  {/* Ownership Conflicts */}
                  {activeConflicts.length > 0 && (
                    <Callout tone="danger" title={t("packages.ownershipConflictTitle")}>
                      <ul className="m-0 pl-4 list-disc text-[12px]">
                        {activeConflicts.map((c, idx) => (
                          <li key={idx}>
                            {t("packages.ownershipConflictItem", { kind: c.assetKind, name: c.assetName, owner: c.ownerPackage })}
                          </li>
                        ))}
                      </ul>
                    </Callout>
                  )}

                  {/* Topological Execution Plan */}
                  {activeSteps.length > 0 && (
                    <div
                      className="rounded-lg border p-3 flex flex-col gap-2"
                      style={{ borderColor: "var(--border-subtle)" }}
                      data-testid="pkg-plan-topology-tree"
                    >
                      <div className="text-[12px] font-semibold flex items-center gap-1.5" style={{ color: "var(--text-primary)" }}>
                        <GitBranch size={13} style={{ color: "var(--accent)" }} />
                        {t("packages.planHeading")}
                      </div>
                      <ol className="m-0 pl-5 flex flex-col gap-1.5 text-[12px]">
                        {activeSteps.map((st, idx) => (
                          <li key={`${st.packageName}-${idx}`} className="flex flex-wrap items-center gap-2">
                            <Badge
                              tone={st.action === "SATISFIED" ? "green" : st.action === "UPGRADE" ? "amber" : "blue"}
                              mono
                            >
                              {t(`packages.planStep_${st.action}`, st.action)}
                            </Badge>
                            <span className="font-mono-num font-medium">
                              {st.packageName}@{st.version}
                            </span>
                            {st.requiredBy && (
                              <span className="text-[11px] font-mono-num" style={{ color: "var(--text-muted)" }}>
                                ← {t("packages.requiredByLabel", { pkg: st.requiredBy })}
                              </span>
                            )}
                            <Badge tone="neutral" mono>
                              {t(`packages.planSource_${st.source}`, st.source)}
                            </Badge>
                          </li>
                        ))}
                      </ol>
                    </div>
                  )}

                  {/* Bindings */}
                  {activeBindings.length > 0 && (
                    <div className="border-t pt-3 flex flex-col gap-2" style={{ borderColor: "var(--border-subtle)" }}>
                      <div className="text-[12px] font-semibold flex items-center gap-1.5">
                        <SlidersHorizontal size={13} style={{ color: "var(--accent)" }} />
                        {t("packages.bindingsHeading")}
                      </div>
                      <div className="grid grid-cols-1 md:grid-cols-2 gap-2.5">
                        {activeBindings.map((slot) => (
                          <div key={slot.key}>
                            <div className="flex items-center justify-between gap-1 mb-1">
                              <FieldLabel required={slot.required}>{slot.label}</FieldLabel>
                              <Badge tone={slot.required ? "amber" : "neutral"} mono className="text-[10px]">
                                {slot.kind}
                              </Badge>
                            </div>
                            <Input
                              value={bindings[slot.key] ?? ""}
                              onChange={(e) => setBindings((prev) => ({ ...prev, [slot.key]: e.target.value }))}
                              placeholder={slot.defaultValue || slot.key}
                              className="h-8 text-[12px] font-mono-num"
                            />
                          </div>
                        ))}
                      </div>
                    </div>
                  )}

                  {/* Install Options & CTA */}
                  <label className="inline-flex items-center gap-2 text-[12px] cursor-pointer" style={{ color: "var(--text-primary)" }}>
                    <input
                      type="checkbox"
                      checked={installDeps}
                      onChange={(e) => setInstallDeps(e.target.checked)}
                      data-testid="pkg-install-deps-toggle"
                    />
                    {t("packages.installDepsToggle")}
                  </label>

                  <div className="flex flex-wrap items-center gap-2 pt-1">
                    <Button
                      size="sm"
                      icon={<ShieldCheck size={13} />}
                      loading={preflighting}
                      onClick={() => void runPromotionPreflight()}
                      data-testid="pkg-preflight-btn"
                    >
                      {t("packages.preflightBtn")}
                    </Button>
                    <Button
                      size="sm"
                      icon={<CheckCircle2 size={13} />}
                      loading={installing}
                      onClick={() => void handleInstall(true)}
                    >
                      {t("packages.dryRunBtn")}
                    </Button>
                    <Button
                      size="sm"
                      variant="primary"
                      icon={<Package size={13} />}
                      loading={installing}
                      disabled={activeConflicts.length > 0}
                      onClick={() => void handleInstall(false)}
                      data-testid="pkg-install-btn"
                    >
                      {t("packages.installBtn")}
                    </Button>
                  </div>

                  {installMsg && <Callout tone={installMsg.tone}>{installMsg.text}</Callout>}
                </>
              )}
            </CardBody>
          </Card>
        </div>
      )}

      {/* TAB 3: INSTALLED LIFECYCLE LEDGER (UPGRADE / ROLLBACK / UNINSTALL) */}
      {tab === "installed" && (
        <Card className="overflow-hidden">
          <CardHeader
            title={
              <span className="flex items-center gap-1.5">
                <ShieldCheck size={15} style={{ color: "var(--accent)" }} />
                {t("packages.installedTitle")}
              </span>
            }
            action={<Badge mono>{installed.length}</Badge>}
          />
          {loadingList ? (
            <CardBody className="py-8 text-center"><Spinner /></CardBody>
          ) : installed.length === 0 ? (
            <CardBody className="py-8">
              <EmptyState title={t("packages.installedEmptyTitle")} description={t("packages.installedEmptyDesc")} />
            </CardBody>
          ) : (
            <div className="overflow-x-auto">
              <table className="console-table compact">
                <thead>
                  <tr>
                    <th>{t("packages.colPkgVer")}</th>
                    <th>{t("packages.colSignature")}</th>
                    <th>{t("packages.colTarget")}</th>
                    <th>{t("packages.colDepsAndLocks")}</th>
                    <th>{t("packages.colActiveVer")}</th>
                    <th>{t("packages.colStatus")}</th>
                    <th>{t("packages.colInstalledBy")}</th>
                    <th>{t("packages.colInstalledAt")}</th>
                    <th className="text-right">{t("packages.colActions")}</th>
                  </tr>
                </thead>
                <tbody>
                  {installed.map((rec) => {
                    const status = rec.status || "ACTIVE";
                    const isActive = status === "ACTIVE";
                    const latestRel = latestReleaseByPkg.get(rec.packageName);
                    const canUpgrade = isActive && latestRel && latestRel.packageVersion !== rec.packageVersion;
                    const busy = busyInstallId === rec.id;
                    return (
                      <tr key={rec.id} data-testid={`pkg-installed-${rec.targetOntology}`}>
                        <td className="font-mono-num text-[12px]">
                          <strong>{rec.packageName}</strong>{" "}
                          <Badge tone="blue" mono>v{rec.packageVersion}</Badge>
                        </td>
                        <td className="whitespace-nowrap">
                          {renderSignatureBadge(rec.signatureStatus, rec.signatureAlg, rec.signerKeyId)}
                        </td>
                        <td className="font-mono-num text-[12px]">
                          {rec.sourceOntology} → <strong>{rec.targetOntology}</strong>
                        </td>
                        <td className="text-[11.5px]" data-testid={`pkg-deps-locks-${rec.packageName}`}>
                          {(() => {
                            const own = rec.ownedAssets || {};
                            const lockCount =
                              (own.objectTypes?.length || 0) +
                              (own.interfaces?.length || 0) +
                              (own.sharedProperties?.length || 0) +
                              (own.linkTypes?.length || 0) +
                              (own.actionTypes?.length || 0) +
                              (own.functionTypes?.length || 0) +
                              (own.objectViews?.length || 0) +
                              (own.workshopApps?.length || 0) +
                              (own.skillTypes?.length || 0) +
                              (own.agentTypes?.length || 0) +
                              (own.codeRules?.length || 0);
                            const deps = rec.manifest?.dependencies || [];
                            const resolved = rec.resolvedDependencies || [];
                            return (
                              <div className="flex flex-col gap-1">
                                <div className="flex flex-wrap items-center gap-1">
                                  <Badge tone="blue" mono>
                                    {t("packages.assetLockCount", { count: lockCount })}
                                  </Badge>
                                  {deps.length > 0 && (
                                    <Badge tone="ai" mono>
                                      {t("packages.depEdgeCount", { count: deps.length })}
                                    </Badge>
                                  )}
                                </div>
                                {deps.length > 0 && (
                                  <div className="flex flex-wrap items-center gap-1 font-mono-num text-[10.5px]" style={{ color: "var(--text-muted)" }}>
                                    {deps.map((d) => {
                                      const matched = resolved.find((s) => s.packageName === d.name);
                                      return (
                                        <span key={d.name}>
                                          ↳ {d.name} {d.versionRange}
                                          {matched ? ` (${matched.version})` : ""}
                                        </span>
                                      );
                                    })}
                                  </div>
                                )}
                              </div>
                            );
                          })()}
                        </td>
                        <td>
                          <Badge tone="green" mono>v{rec.installedVersion}</Badge>
                        </td>
                        <td>
                          <Badge tone={isActive ? "green" : status === "ROLLED_BACK" ? "amber" : "neutral"}>
                            {t(`packages.status_${status}`, status)}
                          </Badge>
                        </td>
                        <td className="text-[12px]">{rec.installedBy || "—"}</td>
                        <td className="font-mono-num text-[11.5px]" style={{ color: "var(--text-muted)" }}>
                          {new Date(rec.installedAt).toLocaleString()}
                        </td>
                        <td className="text-right">
                          <div className="inline-flex flex-wrap items-center justify-end gap-1.5">
                            {canUpgrade && latestRel && (
                              <Button
                                size="xs"
                                variant="primary"
                                icon={<ArrowUpCircle size={11} />}
                                loading={busy}
                                onClick={() => void handleUpgrade(rec, latestRel.packageVersion)}
                                data-testid={`pkg-upgrade-${rec.packageName}`}
                              >
                                {t("packages.upgradeBtn", { version: latestRel.packageVersion })}
                              </Button>
                            )}
                            {isActive && rec.previousInstallId && (
                              <Button
                                size="xs"
                                icon={<RotateCcw size={11} />}
                                loading={busy}
                                onClick={() => void handleRollback(rec)}
                                data-testid={`pkg-rollback-${rec.packageName}`}
                              >
                                {t("packages.rollbackBtn")}
                              </Button>
                            )}
                            {isActive && (
                              <Button
                                size="xs"
                                variant="danger"
                                icon={<Trash2 size={11} />}
                                loading={busy}
                                onClick={() => void handleUninstall(rec)}
                                data-testid={`pkg-uninstall-${rec.packageName}`}
                              >
                                {t("packages.uninstallBtn")}
                              </Button>
                            )}
                            {onSwitchOntology && (
                              <Button size="xs" icon={<ExternalLink size={11} />} onClick={() => onSwitchOntology(rec.targetOntology)}>
                                {t("packages.openOntBtn")}
                              </Button>
                            )}
                          </div>
                        </td>
                      </tr>
                    );
                  })}
                </tbody>
              </table>
            </div>
          )}
          {installed.some((r) => (r.status || "ACTIVE") === "ACTIVE") && (
            <div
              className="border-t px-4 py-3 flex flex-col gap-2"
              style={{ borderColor: "var(--border-subtle)" }}
              data-testid="pkg-dependency-topology-panel"
            >
              <div className="text-[12px] font-semibold flex items-center gap-1.5" style={{ color: "var(--text-primary)" }}>
                <GitBranch size={13} style={{ color: "var(--accent)" }} />
                {t("packages.topologyTreeHeading")}
              </div>
              <div className="flex flex-wrap gap-2">
                {installed
                  .filter((r) => (r.status || "ACTIVE") === "ACTIVE")
                  .map((r) => {
                    const deps = r.manifest?.dependencies || [];
                    return (
                      <div
                        key={`topo-${r.id}`}
                        className="rounded-md border px-2.5 py-1.5 text-[11.5px] font-mono-num flex flex-wrap items-center gap-1.5"
                        style={{ borderColor: "var(--border-subtle)", background: "var(--bg-subtle)" }}
                      >
                        <strong style={{ color: "var(--text-primary)" }}>
                          {r.packageName}@{r.packageVersion}
                        </strong>
                        <Badge tone="neutral" mono>{r.targetOntology}</Badge>
                        {deps.length === 0 ? (
                          <span style={{ color: "var(--text-muted)" }}>· {t("packages.rootPackageTag")}</span>
                        ) : (
                          deps.map((d) => (
                            <Badge key={d.name} tone="blue" mono>
                              → {d.name} {d.versionRange}
                            </Badge>
                          ))
                        )}
                      </div>
                    );
                  })}
              </div>
            </div>
          )}
        </Card>
      )}

      {/* ZERO-SIDE-EFFECT PROMOTION PREFLIGHT DRAWER / MODAL */}
      <Modal
        open={preflightOpen}
        onClose={() => setPreflightOpen(false)}
        title={t("packages.preflightTitle")}
        width={720}
      >
        <div className="flex flex-col gap-3" data-testid="pkg-preflight-drawer">
          <p className="text-[12px] m-0" style={{ color: "var(--text-muted)" }}>
            {t("packages.preflightSubtitle")}
          </p>

          {preflighting ? (
            <div className="py-10 text-center">
              <Spinner label={t("packages.preflightLoading")} />
            </div>
          ) : preflightErr ? (
            <Callout tone="danger">{preflightErr}</Callout>
          ) : preflightRes ? (
            <>
              {/* Overall Ready / Blocked Verdict */}
              <Callout
                tone={preflightRes.readyToInstall ? "success" : "danger"}
                title={preflightRes.readyToInstall ? t("packages.preflightReady") : t("packages.preflightBlocked")}
              >
                <div className="flex flex-wrap items-center gap-2 text-[12px]">
                  <strong className="font-mono-num">
                    {preflightRes.manifest.name}@{preflightRes.manifest.version}
                  </strong>
                  <span>→</span>
                  <span className="font-mono-num">
                    {preflightRes.targetExists
                      ? t("packages.preflightTargetUpgrade", {
                          target: preflightRes.targetOntology,
                          version: preflightRes.existingVersion ?? 0,
                        })
                      : t("packages.preflightTargetNew", { target: preflightRes.targetOntology })}
                  </span>
                </div>
              </Callout>

              {/* 1. Digital Signature */}
              <div className="rounded-lg border p-3 flex flex-col gap-1.5" style={{ borderColor: "var(--border-subtle)" }}>
                <div className="text-[12px] font-semibold">{t("packages.preflightSigSection")}</div>
                <div className="flex flex-wrap items-center gap-2 text-[12px]">
                  {renderSignatureBadge(
                    preflightRes.signature.status,
                    preflightRes.signature.algorithm,
                    preflightRes.signature.keyId,
                  )}
                  <Badge tone={preflightRes.signature.trusted ? "green" : "neutral"}>
                    {preflightRes.signature.trusted ? t("packages.sigTrustedBadge") : t("packages.sigUntrustedBadge")}
                  </Badge>
                  <Badge tone="neutral" mono>
                    {t("packages.sigModeLabel")}: {t(`packages.sigMode_${preflightRes.signature.verifyMode}`, preflightRes.signature.verifyMode)}
                  </Badge>
                </div>
                {preflightRes.signature.reason && (
                  <div className="text-[11.5px]" style={{ color: preflightRes.signature.allowed ? "var(--text-muted)" : "var(--danger-text)" }}>
                    {preflightRes.signature.reason}
                  </div>
                )}
              </div>

              {/* 2. Dependencies */}
              <div className="rounded-lg border p-3 flex flex-col gap-1.5" style={{ borderColor: "var(--border-subtle)" }}>
                <div className="text-[12px] font-semibold">{t("packages.preflightDepsSection")}</div>
                {preflightRes.dependencyError ? (
                  <div className="text-[12px]" style={{ color: "var(--danger-text)" }}>
                    {preflightRes.dependencyError}
                  </div>
                ) : preflightRes.missingDependencies.length === 0 ? (
                  <div className="text-[12px]" style={{ color: "var(--text-muted)" }}>
                    {t("packages.preflightDepsAllSatisfied")}
                  </div>
                ) : (
                  <div className="flex flex-wrap gap-1.5">
                    {preflightRes.missingDependencies.map((dep) => (
                      <Badge key={dep} tone="amber" mono>
                        {dep}
                      </Badge>
                    ))}
                  </div>
                )}
              </div>

              {/* 3. Required Bindings */}
              <div className="rounded-lg border p-3 flex flex-col gap-1.5" style={{ borderColor: "var(--border-subtle)" }}>
                <div className="text-[12px] font-semibold">{t("packages.preflightBindingsSection")}</div>
                {preflightRes.missingRequiredBindings.length === 0 ? (
                  <div className="text-[12px]" style={{ color: "var(--text-muted)" }}>
                    {t("packages.preflightBindingsComplete")}
                  </div>
                ) : (
                  <div className="flex flex-col gap-1 text-[12px]" style={{ color: "var(--danger-text)" }}>
                    <span>{t("packages.preflightMissingBindingsLabel")}</span>
                    <div className="flex flex-wrap gap-1.5">
                      {preflightRes.missingRequiredBindings.map((k) => (
                        <Badge key={k} tone="red" mono>
                          {k}
                        </Badge>
                      ))}
                    </div>
                  </div>
                )}
              </div>

              {/* 4. Ownership Conflicts */}
              <div className="rounded-lg border p-3 flex flex-col gap-1.5" style={{ borderColor: "var(--border-subtle)" }}>
                <div className="text-[12px] font-semibold">{t("packages.preflightConflictsSection")}</div>
                {preflightRes.ownershipConflicts.length === 0 ? (
                  <div className="text-[12px]" style={{ color: "var(--text-muted)" }}>
                    {t("packages.preflightNoConflicts")}
                  </div>
                ) : (
                  <ul className="m-0 pl-4 list-disc text-[12px]" style={{ color: "var(--danger-text)" }}>
                    {preflightRes.ownershipConflicts.map((c, idx) => (
                      <li key={idx}>
                        {t("packages.ownershipConflictItem", { kind: c.assetKind, name: c.assetName, owner: c.ownerPackage })}
                      </li>
                    ))}
                  </ul>
                )}
              </div>

              {/* 5. Target Environment Slots (Connectors, Secrets, Webhooks) */}
              <div
                className="rounded-lg border p-3 flex flex-col gap-2"
                style={{ borderColor: "var(--border-subtle)" }}
                data-testid="preflight-env-slots"
              >
                <div className="text-[12px] font-semibold">{t("preflightExt.envSlotsSection")}</div>
                <div className="flex flex-wrap gap-1.5">
                  <Badge tone="neutral" mono>
                    {t("preflightExt.connectorsCount", { count: preflightRes.requiredConnectors?.length ?? 0 })}
                  </Badge>
                  <Badge tone="neutral" mono>
                    {t("preflightExt.webhooksCount", { count: preflightRes.requiredWebhooks?.length ?? 0 })}
                  </Badge>
                  <Badge tone="neutral" mono>
                    {t("preflightExt.secretsCount", { count: preflightRes.requiredSecretRefs?.length ?? 0 })}
                  </Badge>
                </div>
                {(preflightRes.missingSecrets?.length ?? 0) > 0 ? (
                  <div className="flex flex-col gap-1 text-[12px]" style={{ color: "var(--danger-text)" }}>
                    <span>{t("preflightExt.missingSecretsAlert")}</span>
                    <div className="flex flex-wrap gap-1.5">
                      {preflightRes.missingSecrets!.map((s) => (
                        <Badge key={s} tone="red" mono>
                          {s}
                        </Badge>
                      ))}
                    </div>
                  </div>
                ) : (
                  <div className="text-[12px]" style={{ color: "var(--text-muted)" }}>
                    {t("preflightExt.allSecretsReady")}
                  </div>
                )}
              </div>

              {/* 6. Downstream Compatibility (OSDK Apps & Federated Ontologies) */}
              <div
                className="rounded-lg border p-3 flex flex-col gap-2"
                style={{ borderColor: "var(--border-subtle)" }}
                data-testid="preflight-compat-section"
              >
                <div className="text-[12px] font-semibold">{t("preflightExt.compatSection")}</div>
                <div className="flex flex-wrap gap-2">
                  <Badge tone={preflightRes.sdkCompatible === false ? "amber" : "green"}>
                    {preflightRes.sdkCompatible === false
                      ? t("preflightExt.sdkDrifted", { count: preflightRes.impactedSdkApps?.length ?? 0 })
                      : t("preflightExt.sdkCompatible")}
                  </Badge>
                  <Badge tone={preflightRes.federationCompatible === false ? "red" : "green"}>
                    {preflightRes.federationCompatible === false
                      ? t("preflightExt.fedBroken", { count: preflightRes.impactedFederatedConsumers?.length ?? 0 })
                      : t("preflightExt.fedCompatible")}
                  </Badge>
                </div>
                {(preflightRes.impactedSdkApps?.length ?? 0) > 0 && (
                  <ul className="m-0 pl-4 list-disc text-[11.5px] font-mono" style={{ color: "var(--warning-text)" }}>
                    {preflightRes.impactedSdkApps!.map((app) => (
                      <li key={app.appId}>
                        {app.apiName} ({app.latestSdkVersion}) — {app.driftCount} drift issue(s)
                      </li>
                    ))}
                  </ul>
                )}
                {(preflightRes.impactedFederatedConsumers?.length ?? 0) > 0 && (
                  <ul className="m-0 pl-4 list-disc text-[11.5px] font-mono" style={{ color: "var(--danger-text)" }}>
                    {preflightRes.impactedFederatedConsumers!.map((fc) => (
                      <li key={fc.consumerOntology}>
                        {fc.consumerOntology} (v{fc.consumerVersion}): {fc.reasons.join("; ")}
                      </li>
                    ))}
                  </ul>
                )}
              </div>

              {/* 7. Schema Diff & Breaking Changes */}
              <div className="rounded-lg border p-3 flex flex-col gap-1.5" style={{ borderColor: "var(--border-subtle)" }}>
                <div className="flex items-center justify-between gap-2">
                  <span className="text-[12px] font-semibold">{t("packages.preflightSchemaSection")}</span>
                  {preflightRes.semanticDiffSummary ? (
                    <Badge tone={preflightRes.semanticDiffSummary.breakingChanges > 0 ? "amber" : "neutral"} mono>
                      {t("preflightExt.diffTotalBadge", {
                        total: preflightRes.semanticDiffSummary.totalChanges,
                        breaking: preflightRes.semanticDiffSummary.breakingChanges,
                      })}
                    </Badge>
                  ) : preflightRes.changeset?.changes ? (
                    <Badge tone="neutral" mono>
                      {t("packages.preflightChangesCount", { count: preflightRes.changeset.changes.length })}
                    </Badge>
                  ) : null}
                </div>
                {preflightRes.compileErrors.length > 0 && (
                  <Callout tone="danger" title={t("packages.preflightCompileErrorsTitle")}>
                    <ul className="m-0 pl-4 list-disc text-[11.5px] font-mono">
                      {preflightRes.compileErrors.map((err, i) => (
                        <li key={i}>{err}</li>
                      ))}
                    </ul>
                  </Callout>
                )}
                {preflightRes.breakingChanges.length === 0 ? (
                  <div className="text-[12px]" style={{ color: "var(--text-muted)" }}>
                    {t("packages.preflightNoBreaking")}
                  </div>
                ) : (
                  <div className="flex flex-col gap-1 text-[12px]" style={{ color: "var(--danger-text)" }}>
                    <strong>{t("packages.preflightBreakingCount", { count: preflightRes.breakingChanges.length })}</strong>
                    <ul className="m-0 pl-4 list-disc font-mono text-[11.5px]">
                      {preflightRes.breakingChanges.map((ch, idx) => (
                        <li key={idx}>
                          {ch.kind}: {ch.path} — {ch.detail}
                        </li>
                      ))}
                    </ul>
                  </div>
                )}
              </div>
            </>
          ) : null}

          <div className="flex justify-end gap-2 pt-2">
            <Button onClick={() => setPreflightOpen(false)} data-testid="pkg-preflight-close-btn">
              {t("packages.preflightCloseBtn")}
            </Button>
            {preflightRes?.readyToInstall && (archiveBase64 || selectedReleaseRef) && (
              <Button
                variant="primary"
                icon={<Package size={13} />}
                onClick={() => {
                  setPreflightOpen(false);
                  void handleInstall(false);
                }}
              >
                {t("packages.preflightProceedBtn")}
              </Button>
            )}
          </div>
        </div>
      </Modal>
    </div>
  );
}
