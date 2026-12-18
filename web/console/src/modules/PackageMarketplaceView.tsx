import {
  ArrowRight,
  CheckCircle2,
  Download,
  ExternalLink,
  Package,
  RefreshCw,
  ShieldCheck,
  SlidersHorizontal,
  Upload,
} from "lucide-react";
import { useCallback, useEffect, useState } from "react";
import {
  exportPackageBlob,
  inspectPackageArchive,
  installPackageArchive,
  listPackages,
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
  useToast,
} from "../design-system";
import { getCurrentLocale } from "../i18n";
import type { InspectPackageResult, OntologySummary, PackageInstallRecord } from "../types";

interface PackageMarketplaceViewProps {
  session: SessionConfig;
  ontologies: OntologySummary[];
  onSwitchOntology?: (apiName: string) => void;
  onOntologyUpdated?: () => void;
}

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

export function PackageMarketplaceView({
  session,
  ontologies,
  onSwitchOntology,
  onOntologyUpdated,
}: PackageMarketplaceViewProps) {
  const locale = getCurrentLocale();
  const isEn = locale === "en-US";
  const { toast } = useToast();

  // Export form state
  const [exportOnt, setExportOnt] = useState(session.ontology);
  const [pkgName, setPkgName] = useState(`${session.ontology}-package`);
  const [pkgVersion, setPkgVersion] = useState("1.0.0");
  const [pkgDesc, setPkgDesc] = useState("");
  const [exporting, setExporting] = useState(false);
  const [lastExport, setLastExport] = useState<{
    filename: string;
    checksum: string;
    base64: string;
    blob: Blob;
  } | null>(null);

  // Inspect & Install state
  const [archiveBase64, setArchiveBase64] = useState("");
  const [archiveFilename, setArchiveFilename] = useState("");
  const [targetOntology, setTargetOntology] = useState("");
  const [inspectRes, setInspectRes] = useState<InspectPackageResult | null>(null);
  const [bindings, setBindings] = useState<Record<string, string>>({});
  const [inspecting, setInspecting] = useState(false);
  const [installing, setInstalling] = useState(false);
  const [installMsg, setInstallMsg] = useState<{ tone: "success" | "info" | "danger"; text: string } | null>(null);

  // Installed ledger state
  const [installed, setInstalled] = useState<PackageInstallRecord[]>([]);
  const [loadingList, setLoadingList] = useState(false);

  useEffect(() => {
    setExportOnt(session.ontology);
    setPkgName(`${session.ontology}-package`);
  }, [session.ontology]);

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
    void loadInstalled();
  }, [loadInstalled]);

  const handleExport = async (autoInspect: boolean) => {
    setExporting(true);
    try {
      const res = await exportPackageBlob(session, {
        ontology: exportOnt,
        packageName: pkgName.trim() || undefined,
        packageVersion: pkgVersion.trim() || undefined,
        description: pkgDesc.trim() || undefined,
      });
      setLastExport(res);
      if (!autoInspect) {
        triggerDownload(res.blob, res.filename);
      }
      toast(
        isEn ? `Built package ${res.filename} (SHA-256 verified)` : `已构建本体包 ${res.filename}（含 SHA-256 完整性摘要）`,
        { tone: "success" },
      );
      if (autoInspect) {
        setArchiveBase64(res.base64);
        setArchiveFilename(res.filename);
        await runInspect(res.base64, `${exportOnt}_pkg_demo`);
      }
    } catch (e) {
      toast(isEn ? "Export package failed" : "导出本体包失败", { tone: "danger", detail: (e as Error).message });
    } finally {
      setExporting(false);
    }
  };

  const runInspect = async (b64: string, nextTarget?: string) => {
    if (!b64) return;
    setInspecting(true);
    setInstallMsg(null);
    try {
      const res = await inspectPackageArchive(session, b64, nextTarget);
      setInspectRes(res);
      const t = nextTarget ?? res.targetOntology;
      setTargetOntology(t);
      const initBindings: Record<string, string> = {};
      for (const slot of res.bindings ?? []) {
        initBindings[slot.key] = slot.defaultValue || "";
      }
      setBindings(initBindings);
    } catch (e) {
      setInspectRes(null);
      toast(isEn ? "Package inspection failed" : "本体包校验与解析失败", {
        tone: "danger",
        detail: (e as Error).message,
      });
    } finally {
      setInspecting(false);
    }
  };

  const handleFileUpload = (file: File | undefined) => {
    if (!file) return;
    const reader = new FileReader();
    reader.onload = () => {
      const dataUrl = String(reader.result || "");
      const idx = dataUrl.indexOf(",");
      const b64 = idx >= 0 ? dataUrl.slice(idx + 1) : dataUrl;
      setArchiveBase64(b64);
      setArchiveFilename(file.name);
      void runInspect(b64, targetOntology || undefined);
    };
    reader.readAsDataURL(file);
  };

  const handleInstall = async (dryRun: boolean) => {
    if (!archiveBase64) return;
    setInstalling(true);
    setInstallMsg(null);
    try {
      const res = await installPackageArchive(session, {
        archiveBase64,
        targetOntology: targetOntology.trim() || undefined,
        bindings,
        dryRun,
      });
      if (dryRun) {
        setInstallMsg({
          tone: "info",
          text: isEn
            ? `Dry-run passed for ${res.manifest.name}@${res.manifest.version} -> ${targetOntology || res.manifest.sourceOntology} (${res.publish.status}).`
            : `预检通过：${res.manifest.name}@${res.manifest.version} 可安全安装至目标本体「${targetOntology || res.manifest.sourceOntology}」。`,
        });
      } else {
        setInstallMsg({
          tone: "success",
          text: isEn
            ? `Installed ${res.manifest.name}@${res.manifest.version} -> ${res.install?.targetOntology} v${res.publish.version} (ID: ${res.install?.id}).`
            : `安装成功！已将 ${res.manifest.name}@${res.manifest.version} 发布为目标本体「${res.install?.targetOntology}」v${res.publish.version}（安装单号：${res.install?.id}）。`,
        });
        toast(isEn ? "Ontology package installed" : "本体包安装并发布成功", { tone: "success" });
        await loadInstalled();
        onOntologyUpdated?.();
      }
    } catch (e) {
      setInstallMsg({ tone: "danger", text: (e as Error).message });
      toast(isEn ? "Package install failed" : "安装失败", { tone: "danger", detail: (e as Error).message });
    } finally {
      setInstalling(false);
    }
  };

  return (
    <div className="flex flex-col gap-4" data-testid="package-marketplace-view">
      {/* Top 2-column Export & Install workflow */}
      <div className="grid grid-cols-12 gap-4 items-start">
        {/* Left: Export Active Ontology Package */}
        <Card className="col-span-12 lg:col-span-5">
          <CardHeader
            title={
              <span className="flex items-center gap-1.5">
                <Package size={15} style={{ color: "var(--accent)" }} />
                {isEn ? "Export Portable Ontology Package" : "打包导出本体应用包 (.ontopkg.tar.gz)"}
              </span>
            }
          />
          <CardBody className="flex flex-col gap-3">
            <p className="text-[12px] m-0" style={{ color: "var(--text-muted)" }}>
              {isEn
                ? "Bundle an active ontology (ObjectTypes, LinkTypes, ActionTypes, Logic Functions, Views, Workshop Apps, and Runtime slots) into a SHA-256 verified archive."
                : "将在线本体（含对象/关系/动作/AI 逻辑函数/声明式视图/工作台与运行时槽位）打包为带 SHA-256 完整性清单的可移植归档包，支持跨租户参数化安装。"}
            </p>
            <div>
              <FieldLabel required>{isEn ? "Source Ontology" : "源本体域"}</FieldLabel>
              <Select
                value={exportOnt}
                onChange={(e) => {
                  setExportOnt(e.target.value);
                  setPkgName(`${e.target.value}-package`);
                }}
              >
                {ontologies.map((o) => (
                  <option key={o.apiName} value={o.apiName}>
                    {o.displayName} ({o.apiName} · v{o.activeVersion ?? 0})
                  </option>
                ))}
              </Select>
            </div>
            <div className="grid grid-cols-2 gap-2.5">
              <div>
                <FieldLabel>{isEn ? "Package Name" : "包名称"}</FieldLabel>
                <Input value={pkgName} onChange={(e) => setPkgName(e.target.value)} className="font-mono-num text-[12px]" />
              </div>
              <div>
                <FieldLabel>{isEn ? "SemVer Version" : "语义版本号"}</FieldLabel>
                <Input value={pkgVersion} onChange={(e) => setPkgVersion(e.target.value)} className="font-mono-num text-[12px]" />
              </div>
            </div>
            <div>
              <FieldLabel>{isEn ? "Release Notes" : "版本说明"}</FieldLabel>
              <Input
                value={pkgDesc}
                onChange={(e) => setPkgDesc(e.target.value)}
                placeholder={isEn ? "Optional package summary..." : "可选：记录发布内容或依赖说明..."}
              />
            </div>

            <div className="flex flex-wrap items-center gap-2 pt-1">
              <Button
                variant="primary"
                icon={<Download size={13} />}
                loading={exporting}
                onClick={() => void handleExport(false)}
                data-testid="pkg-export-download-btn"
              >
                {isEn ? "Export & Download" : "导出并下载归档"}
              </Button>
              <Button
                icon={<ArrowRight size={13} />}
                loading={exporting}
                onClick={() => void handleExport(true)}
                data-testid="pkg-export-inspect-btn"
              >
                {isEn ? "Build & Inspect Install" : "打包并送入右侧检视"}
              </Button>
            </div>

            {lastExport && (
              <Callout tone="success" title={lastExport.filename}>
                <div className="flex items-center justify-between gap-2 text-[11.5px] font-mono-num">
                  <span className="truncate">SHA-256: {lastExport.checksum}</span>
                  <Button size="xs" icon={<Download size={11} />} onClick={() => triggerDownload(lastExport.blob, lastExport.filename)}>
                    {isEn ? "Save" : "下载"}
                  </Button>
                </div>
              </Callout>
            )}
          </CardBody>
        </Card>

        {/* Right: Inspect, Parameterize Bindings & Install */}
        <Card className="col-span-12 lg:col-span-7">
          <CardHeader
            title={
              <span className="flex items-center gap-1.5">
                <Upload size={15} style={{ color: "var(--accent)" }} />
                {isEn ? "Inspect & Parameterized Install" : "本体包校验、参数化绑定与安装"}
              </span>
            }
            action={
              inspectRes?.checksumVerified ? (
                <Badge tone="green">
                  <ShieldCheck size={11} /> SHA-256 Verified
                </Badge>
              ) : undefined
            }
          />
          <CardBody className="flex flex-col gap-3">
            <div className="flex flex-wrap items-center justify-between gap-2 rounded-lg border border-dashed p-3" style={{ borderColor: "var(--border-strong)" }}>
              <div className="text-[12px]">
                <div className="font-medium" style={{ color: "var(--text-primary)" }}>
                  {archiveFilename || (isEn ? "Upload .ontopkg.tar.gz archive" : "上传 .ontopkg.tar.gz 本体归档包")}
                </div>
                <div className="text-[11px]" style={{ color: "var(--text-muted)" }}>
                  {isEn ? "Or click 'Build & Inspect Install' on the left to test immediately." : "或直接点击左侧「打包并送入右侧检视」进行一站式验证安装。"}
                </div>
              </div>
              <label className="cursor-pointer">
                <input
                  type="file"
                  accept=".gz,.tar.gz,.ontopkg.tar.gz"
                  className="hidden"
                  onChange={(e) => handleFileUpload(e.target.files?.[0])}
                />
                <span
                  className="inline-flex items-center gap-1.5 rounded-lg border px-3 py-1.5 text-[12px] font-medium"
                  style={{ borderColor: "var(--border-subtle)", background: "var(--bg-surface-muted)" }}
                >
                  <Upload size={12} /> {isEn ? "Choose File" : "选择归档文件"}
                </span>
              </label>
            </div>

            {inspecting ? (
              <div className="py-8 text-center">
                <Spinner label={isEn ? "Verifying SHA-256 digests and parsing manifest..." : "正在校验 SHA-256 摘要并解析包清单..."} />
              </div>
            ) : !inspectRes ? (
              <EmptyState
                title={isEn ? "No package loaded" : "尚未加载待安装本体包"}
                description={
                  isEn
                    ? "Upload a .ontopkg.tar.gz file or export one from the left panel to inspect contents, conflicts, and binding slots."
                    : "上传归档包或从左侧导出后，此处将展示完整性校验、冲突检测与连接器/运行时参数绑定表单。"
                }
              />
            ) : (
              <>
                {/* Verified Manifest Overview */}
                <div
                  className="rounded-lg border p-3 flex flex-col gap-2"
                  style={{ background: "var(--bg-surface-muted)", borderColor: "var(--border-subtle)" }}
                >
                  <div className="flex flex-wrap items-center justify-between gap-2">
                    <div className="flex items-center gap-2">
                      <strong className="font-mono-num text-[13px]">{inspectRes.manifest.name}</strong>
                      <Badge tone="blue" mono>v{inspectRes.manifest.version}</Badge>
                      <Badge tone="neutral" mono>{inspectRes.filePaths.length} files</Badge>
                    </div>
                    <Badge tone={inspectRes.targetExists ? "amber" : "green"}>
                      {inspectRes.targetExists
                        ? isEn
                          ? `Target exists (v${inspectRes.existingVersion})`
                          : `目标已存在 (v${inspectRes.existingVersion}，将升级)`
                        : isEn
                          ? "Clean New Ontology"
                          : "全新目标本体（无冲突）"}
                    </Badge>
                  </div>
                  <div className="text-[11px] font-mono-num truncate" style={{ color: "var(--text-muted)" }}>
                    SHA-256: {inspectRes.manifest.checksumSha256}
                  </div>
                  {inspectRes.manifest.counts && (
                    <div className="flex flex-wrap gap-1.5">
                      {Object.entries(inspectRes.manifest.counts).map(([k, v]) => (
                        <Badge key={k} tone="neutral" mono>
                          {k}: {v}
                        </Badge>
                      ))}
                    </div>
                  )}
                </div>

                {/* Target Ontology Rename Input */}
                <div className="grid grid-cols-1 sm:grid-cols-2 gap-3 items-end">
                  <div>
                    <FieldLabel required>{isEn ? "Target Ontology apiName" : "安装目标本体 apiName"}</FieldLabel>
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
                    onClick={() => void runInspect(archiveBase64, targetOntology)}
                  >
                    {isEn ? "Re-check Conflicts" : "重新检测目标冲突"}
                  </Button>
                </div>

                {/* Dynamic Parameterized Bindings */}
                {(inspectRes.bindings ?? []).length > 0 && (
                  <div className="border-t pt-3 flex flex-col gap-2" style={{ borderColor: "var(--border-subtle)" }}>
                    <div className="text-[12px] font-semibold flex items-center gap-1.5">
                      <SlidersHorizontal size={13} style={{ color: "var(--accent)" }} />
                      {isEn ? "Target Environment Bindings" : "目标环境参数化绑定槽位"}
                    </div>
                    <div className="grid grid-cols-1 md:grid-cols-2 gap-2.5">
                      {inspectRes.bindings.map((slot) => (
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

                <div className="flex flex-wrap items-center gap-2 pt-1">
                  <Button
                    size="sm"
                    icon={<CheckCircle2 size={13} />}
                    loading={installing}
                    onClick={() => void handleInstall(true)}
                  >
                    {isEn ? "Dry-Run Verify" : "安装前预检 (Dry Run)"}
                  </Button>
                  <Button
                    size="sm"
                    variant="primary"
                    icon={<Package size={13} />}
                    loading={installing}
                    onClick={() => void handleInstall(false)}
                    data-testid="pkg-install-btn"
                  >
                    {isEn ? "Install & Activate Package" : "确认安装并激活目标本体"}
                  </Button>
                </div>

                {installMsg && <Callout tone={installMsg.tone}>{installMsg.text}</Callout>}
              </>
            )}
          </CardBody>
        </Card>
      </div>

      {/* Bottom: Installed Packages Table (PG RLS isolated by tenant) */}
      <Card className="overflow-hidden">
        <CardHeader
          title={
            <span className="flex items-center gap-1.5">
              <ShieldCheck size={15} style={{ color: "var(--accent)" }} />
              {isEn ? "Installed Packages Registry (Tenant Isolated)" : "当前租户已安装本体包台账（PG RLS 隔离）"}
            </span>
          }
          action={
            <div className="flex items-center gap-2">
              <Badge mono>{installed.length}</Badge>
              <Button size="xs" icon={<RefreshCw size={11} />} onClick={() => void loadInstalled()} loading={loadingList} />
            </div>
          }
        />
        {loadingList ? (
          <CardBody className="py-8 text-center"><Spinner /></CardBody>
        ) : installed.length === 0 ? (
          <CardBody className="py-8">
            <EmptyState
              title={isEn ? "No packages installed in this tenant yet" : "当前租户尚无通过本体包市场安装的记录"}
              description={
                isEn
                  ? "Use the export & install workflow above or run `ontoctl package import` to deploy portable packages."
                  : "可通过上方导出并检视安装，或在 CI/CD 中运行 `ontoctl package import` 跨租户一键交付。"
              }
            />
          </CardBody>
        ) : (
          <div className="overflow-x-auto">
            <table className="console-table compact">
              <thead>
                <tr>
                  <th>{isEn ? "Package" : "包名称与版本"}</th>
                  <th>{isEn ? "Source → Target" : "源本体 → 目标本体"}</th>
                  <th>{isEn ? "Active Ver" : "安装版本"}</th>
                  <th>SHA-256</th>
                  <th>{isEn ? "Installed By" : "安装人"}</th>
                  <th>{isEn ? "Installed At" : "安装时间"}</th>
                  <th />
                </tr>
              </thead>
              <tbody>
                {installed.map((rec) => (
                  <tr key={rec.id} data-testid={`pkg-installed-${rec.targetOntology}`}>
                    <td className="font-mono-num text-[12px]">
                      <strong>{rec.packageName}</strong> <Badge tone="blue" mono>v{rec.packageVersion}</Badge>
                    </td>
                    <td className="font-mono-num text-[12px]">
                      {rec.sourceOntology} → <strong>{rec.targetOntology}</strong>
                    </td>
                    <td>
                      <Badge tone="green" mono>v{rec.installedVersion}</Badge>
                    </td>
                    <td className="font-mono-num text-[11px]" style={{ color: "var(--text-muted)" }}>
                      {rec.checksumSha256.slice(0, 14)}…
                    </td>
                    <td className="text-[12px]">{rec.installedBy || "—"}</td>
                    <td className="font-mono-num text-[11.5px]" style={{ color: "var(--text-muted)" }}>
                      {new Date(rec.installedAt).toLocaleString()}
                    </td>
                    <td className="text-right">
                      {onSwitchOntology && (
                        <Button size="xs" icon={<ExternalLink size={11} />} onClick={() => onSwitchOntology(rec.targetOntology)}>
                          {isEn ? "Open" : "切换进入"}
                        </Button>
                      )}
                    </td>
                  </tr>
                ))}
              </tbody>
            </table>
          </div>
        )}
      </Card>
    </div>
  );
}
