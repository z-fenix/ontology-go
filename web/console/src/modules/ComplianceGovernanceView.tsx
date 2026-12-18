import {
  CheckCircle2,
  Clock,
  Compass,
  Download,
  FileArchive,
  FolderPlus,
  KeyRound,
  Link2,
  Plus,
  RefreshCw,
  ShieldAlert,
  ShieldCheck,
  Trash2,
  XCircle,
} from "lucide-react";
import { useCallback, useEffect, useState } from "react";
import { useTranslation } from "react-i18next";
import {
  createJITElevation,
  decideJITElevation,
  deleteCompassProject,
  exportComplianceBundleZIP,
  getCompassProject,
  listCheckpointEvents,
  listCheckpointPolicies,
  listCompassProjects,
  listJITElevations,
  mountCompassResource,
  revokeJITElevation,
  unmountCompassResource,
  upsertCheckpointPolicy,
  upsertCompassProject,
  verifyCheckpointJustification,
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
  Textarea,
  useToast,
  type BadgeTone,
} from "../design-system";
import { getCurrentLocale } from "../i18n";
import { translateApiError } from "../i18n/ontology";
import type {
  CheckpointEvent,
  CheckpointPolicy,
  CompassProject,
  CompassProjectResource,
  CompiledOntology,
  JITElevation,
  OntologySummary,
} from "../types";

interface ComplianceGovernanceViewProps {
  session: SessionConfig;
  ontology?: CompiledOntology | null;
  ontologies?: OntologySummary[];
}

type ComplianceTab = "compass" | "checkpoints" | "jit" | "export";

const RESOURCE_KINDS = [
  { value: "ONTOLOGY", zh: "本体域 (ONTOLOGY)", en: "Ontology (ONTOLOGY)" },
  { value: "PIPELINE", zh: "数据管道 (PIPELINE)", en: "Pipeline (PIPELINE)" },
  { value: "WORKSHOP_APP", zh: "声明式工作台 (WORKSHOP_APP)", en: "Workshop App (WORKSHOP_APP)" },
  { value: "AGENT_WORKFLOW", zh: "智能体工作流 (AGENT_WORKFLOW)", en: "Agent Workflow (AGENT_WORKFLOW)" },
  { value: "MEDIA_SET", zh: "非结构化媒体集 (MEDIA_SET)", en: "Media Set (MEDIA_SET)" },
  { value: "QUIVER_ANALYSIS", zh: "Quiver 分析画板 (QUIVER_ANALYSIS)", en: "Quiver Analysis (QUIVER_ANALYSIS)" },
];

function jitStatusTone(status: string): BadgeTone {
  switch (status.toUpperCase()) {
    case "ACTIVE":
      return "green";
    case "PENDING":
      return "amber";
    case "REVOKED":
    case "REJECTED":
      return "red";
    default:
      return "neutral";
  }
}

function classificationTone(cls: string): BadgeTone {
  switch (cls.toUpperCase()) {
    case "RESTRICTED":
      return "red";
    case "CONFIDENTIAL":
      return "amber";
    case "INTERNAL":
      return "blue";
    default:
      return "neutral";
  }
}

function formatRemaining(sec?: number, isEn?: boolean): string {
  if (!sec || sec <= 0) return isEn ? "Expired" : "已到期";
  const m = Math.floor(sec / 60);
  const s = sec % 60;
  if (m >= 60) {
    const h = Math.floor(m / 60);
    return isEn ? `${h}h ${m % 60}m` : `${h} 小时 ${m % 60} 分`;
  }
  return isEn ? `${m}m ${s}s` : `${m} 分 ${s} 秒`;
}

export function ComplianceGovernanceView({
  session,
  ontology,
  ontologies = [],
}: ComplianceGovernanceViewProps) {
  const { t } = useTranslation();
  const locale = getCurrentLocale();
  const isEn = locale === "en-US";
  const { toast } = useToast();

  const [activeTab, setActiveTab] = useState<ComplianceTab>("compass");
  const [loading, setLoading] = useState<boolean>(true);
  const [error, setError] = useState<string>("");

  // Compass Projects state
  const [projects, setProjects] = useState<CompassProject[]>([]);
  const [selectedProjectId, setSelectedProjectId] = useState<string>("");
  const [selectedProject, setSelectedProject] = useState<CompassProject | null>(null);
  const [projectResources, setProjectResources] = useState<CompassProjectResource[]>([]);
  const [createProjOpen, setCreateProjOpen] = useState(false);
  const [projSlug, setProjSlug] = useState("");
  const [projName, setProjName] = useState("");
  const [projDesc, setProjDesc] = useState("");
  const [projClass, setProjClass] = useState("INTERNAL");
  const [projMarkings, setProjMarkings] = useState("");
  const [mountKind, setMountKind] = useState("ONTOLOGY");
  const [mountRef, setMountRef] = useState(ontology?.apiName || ontologies[0]?.apiName || "mro");
  const [mountName, setMountName] = useState("");
  const [busyCompass, setBusyCompass] = useState(false);

  // Checkpoints state
  const [policies, setPolicies] = useState<CheckpointPolicy[]>([]);
  const [events, setEvents] = useState<CheckpointEvent[]>([]);
  const [chainVerified, setChainVerified] = useState<boolean>(true);
  const [verifyModalOpen, setVerifyModalOpen] = useState(false);
  const [verifyScope, setVerifyScope] = useState("SENSITIVE_READ");
  const [verifyTarget, setVerifyTarget] = useState("ontology:mro/WorkOrder");
  const [verifyJust, setVerifyJust] = useState("");
  const [verifyErr, setVerifyErr] = useState("");
  const [verifyBusy, setVerifyBusy] = useState(false);
  const [policyModalOpen, setPolicyModalOpen] = useState(false);
  const [polApiName, setPolApiName] = useState("high_risk_action_gate");
  const [polDisplayName, setPolDisplayName] = useState("高危动作执行事由门禁");
  const [polScope, setPolScope] = useState("ACTION_HIGH_RISK");
  const [polMinLen, setPolMinLen] = useState("10");
  const [polPattern, setPolPattern] = useState("*");

  // JIT Elevation state
  const [elevations, setElevations] = useState<JITElevation[]>([]);
  const [jitModalOpen, setJitModalOpen] = useState(false);
  const [jitRoles, setJitRoles] = useState("approvers,compliance_auditor");
  const [jitClearance, setJitClearance] = useState("RESTRICTED");
  const [jitMarkings, setJitMarkings] = useState("EXPORT_CONTROL");
  const [jitDuration, setJitDuration] = useState("60");
  const [jitJust, setJitJust] = useState("");
  const [jitErr, setJitErr] = useState("");
  const [jitBusy, setJitBusy] = useState(false);

  // Compliance Export state
  const [exportFrom, setExportFrom] = useState("");
  const [exportTo, setExportTo] = useState("");
  const [exportModalOpen, setExportModalOpen] = useState(false);
  const [exportJust, setExportJust] = useState("");
  const [exportErr, setExportErr] = useState("");
  const [exportBusy, setExportBusy] = useState(false);
  const [lastExportReceipt, setLastExportReceipt] = useState<{
    filename: string;
    sha256: string;
    watermark: string;
    sizeBytes: number;
    exportedAt: string;
  } | null>(null);

  const loadAll = useCallback(async () => {
    setLoading(true);
    setError("");
    try {
      const [projList, polList, evRes, jitList] = await Promise.all([
        listCompassProjects(session).catch(() => []),
        listCheckpointPolicies(session).catch(() => []),
        listCheckpointEvents(session, 100).catch(() => ({
          events: [],
          chainVerified: true,
        })),
        listJITElevations(session).catch(() => []),
      ]);
      setProjects(projList);
      setPolicies(polList);
      setEvents(evRes.events ?? []);
      setChainVerified(evRes.chainVerified);
      setElevations(jitList);

      if (projList.length > 0) {
        setSelectedProjectId((prev) => (prev && projList.some((p) => p.id === prev) ? prev : projList[0].id));
      } else {
        setSelectedProjectId("");
        setSelectedProject(null);
        setProjectResources([]);
      }
    } catch (e) {
      setError(translateApiError(e, t));
    } finally {
      setLoading(false);
    }
  }, [session, t]);

  useEffect(() => {
    void loadAll();
  }, [loadAll]);

  useEffect(() => {
    if (!selectedProjectId) {
      setSelectedProject(null);
      setProjectResources([]);
      return;
    }
    let cancelled = false;
    getCompassProject(session, selectedProjectId)
      .then((proj) => {
        if (cancelled) return;
        setSelectedProject(proj);
        setProjectResources(proj.resources ?? []);
      })
      .catch(() => {
        if (!cancelled) {
          setSelectedProject(null);
          setProjectResources([]);
        }
      });
    return () => {
      cancelled = true;
    };
  }, [session, selectedProjectId]);

  const handleCreateProject = async () => {
    if (!projSlug.trim() || !projName.trim()) return;
    setBusyCompass(true);
    try {
      const created = await upsertCompassProject(session, {
        slug: projSlug.trim(),
        displayName: projName.trim(),
        description: projDesc.trim(),
        classification: projClass,
        markings: projMarkings
          .split(",")
          .map((s) => s.trim())
          .filter(Boolean),
      });
      setCreateProjOpen(false);
      setProjSlug("");
      setProjName("");
      setProjDesc("");
      setProjMarkings("");
      toast(isEn ? `Project "${created.displayName}" created` : `已创建 Compass 项目空间「${created.displayName}」`, {
        tone: "success",
      });
      await loadAll();
      setSelectedProjectId(created.id);
    } catch (e) {
      toast(translateApiError(e, t), { tone: "danger" });
    } finally {
      setBusyCompass(false);
    }
  };

  const handleDeleteProject = async (projectId: string) => {
    setBusyCompass(true);
    try {
      await deleteCompassProject(session, projectId);
      toast(isEn ? "Project deleted" : "项目空间已删除", { tone: "info" });
      await loadAll();
    } catch (e) {
      toast(translateApiError(e, t), { tone: "danger" });
    } finally {
      setBusyCompass(false);
    }
  };

  const handleMountResource = async () => {
    if (!selectedProjectId || !mountRef.trim()) return;
    setBusyCompass(true);
    try {
      await mountCompassResource(session, selectedProjectId, {
        resourceKind: mountKind,
        ontology: ontology?.apiName || session.ontology,
        resourceId: mountRef.trim(),
        displayName: mountName.trim() || mountRef.trim(),
      });
      setMountName("");
      const proj = await getCompassProject(session, selectedProjectId);
      setSelectedProject(proj);
      setProjectResources(proj.resources ?? []);
      toast(isEn ? "Resource mounted to project space" : "资源已挂载至当前项目空间", { tone: "success" });
      void loadAll();
    } catch (e) {
      toast(translateApiError(e, t), { tone: "danger" });
    } finally {
      setBusyCompass(false);
    }
  };

  const handleUnmountResource = async (rowId: string) => {
    if (!selectedProjectId) return;
    setBusyCompass(true);
    try {
      await unmountCompassResource(session, selectedProjectId, rowId);
      const proj = await getCompassProject(session, selectedProjectId);
      setSelectedProject(proj);
      setProjectResources(proj.resources ?? []);
      toast(isEn ? "Resource unmounted" : "已解除资源挂载", { tone: "info" });
    } catch (e) {
      toast(translateApiError(e, t), { tone: "danger" });
    } finally {
      setBusyCompass(false);
    }
  };

  const handleVerifyCheckpoint = async () => {
    setVerifyBusy(true);
    setVerifyErr("");
    try {
      const ev = await verifyCheckpointJustification(session, {
        scopeKind: verifyScope,
        resourceType: verifyScope,
        resourceId: verifyTarget.trim() || "ontology:mro",
        actionName: verifyScope,
        justification: verifyJust,
      });
      setVerifyModalOpen(false);
      setVerifyJust("");
      toast(
        isEn
          ? `Checkpoint recorded (${ev.entryHash.slice(0, 12)}...)`
          : `事由校验通过并已上链（SHA-256: ${ev.entryHash.slice(0, 12)}...）`,
        { tone: "success" },
      );
      await loadAll();
    } catch (e) {
      setVerifyErr(translateApiError(e, t));
    } finally {
      setVerifyBusy(false);
    }
  };

  const handleSavePolicy = async () => {
    if (!polApiName.trim()) return;
    try {
      await upsertCheckpointPolicy(session, {
        apiName: polApiName.trim(),
        displayName: polDisplayName.trim() || polApiName.trim(),
        scopeKind: polScope.trim().toUpperCase(),
        targetPattern: polPattern.trim() || "*",
        requireJustification: true,
        minLength: Math.max(4, Number(polMinLen) || 10),
        enabled: true,
      });
      setPolicyModalOpen(false);
      toast(isEn ? "Checkpoint policy saved" : "事由门禁策略已更新", { tone: "success" });
      await loadAll();
    } catch (e) {
      toast(translateApiError(e, t), { tone: "danger" });
    }
  };

  const handleTogglePolicy = async (p: CheckpointPolicy) => {
    try {
      await upsertCheckpointPolicy(session, {
        ...p,
        enabled: !p.enabled,
      });
      await loadAll();
    } catch (e) {
      toast(translateApiError(e, t), { tone: "danger" });
    }
  };

  const handleCreateJIT = async () => {
    setJitBusy(true);
    setJitErr("");
    try {
      await createJITElevation(session, {
        targetRoles: jitRoles
          .split(",")
          .map((s) => s.trim())
          .filter(Boolean),
        targetClearance: jitClearance,
        targetMarkings: jitMarkings
          .split(",")
          .map((s) => s.trim())
          .filter(Boolean),
        durationMinutes: Math.max(5, Number(jitDuration) || 60),
        justification: jitJust,
      });
      setJitModalOpen(false);
      setJitJust("");
      toast(isEn ? "JIT elevation request submitted" : "临时提权申请已提交并写入 Checkpoints 审计链", {
        tone: "success",
      });
      await loadAll();
    } catch (e) {
      setJitErr(translateApiError(e, t));
    } finally {
      setJitBusy(false);
    }
  };

  const handleDecideJIT = async (id: string, approve: boolean) => {
    try {
      await decideJITElevation(
        session,
        id,
        approve ? "APPROVE" : "REJECT",
        approve ? "Approved via Compliance Governance Center" : "Rejected via Compliance Governance Center",
      );
      toast(
        approve
          ? isEn
            ? "JIT elevation approved & active"
            : "临时提权已审批激活，将在 TTL 到期后自动回收"
          : isEn
            ? "JIT request rejected"
            : "临时提权申请已驳回",
        { tone: approve ? "success" : "info" },
      );
      await loadAll();
    } catch (e) {
      toast(translateApiError(e, t), { tone: "danger" });
    }
  };

  const handleRevokeJIT = async (id: string) => {
    try {
      await revokeJITElevation(session, id, "Manually revoked via Compliance Governance Center");
      toast(isEn ? "JIT elevation revoked immediately" : "已立即吊销该临时提权授权", { tone: "warning" });
      await loadAll();
    } catch (e) {
      toast(translateApiError(e, t), { tone: "danger" });
    }
  };

  const handleExportBundle = async () => {
    setExportBusy(true);
    setExportErr("");
    try {
      const res = await exportComplianceBundleZIP(session, {
        justification: exportJust,
        from: exportFrom.trim() || undefined,
        to: exportTo.trim() || undefined,
      });
      const url = URL.createObjectURL(res.blob);
      const a = document.createElement("a");
      a.href = url;
      a.download = res.filename;
      document.body.appendChild(a);
      a.click();
      a.remove();
      window.setTimeout(() => URL.revokeObjectURL(url), 1500);

      setLastExportReceipt({
        filename: res.filename,
        sha256: res.sha256,
        watermark: res.watermark,
        sizeBytes: res.blob.size,
        exportedAt: new Date().toLocaleString(),
      });
      setExportModalOpen(false);
      setExportJust("");
      toast(
        isEn ? `Watermarked audit bundle downloaded (${res.filename})` : `已生成并下载水印合规审计包：${res.filename}`,
        { tone: "success" },
      );
      await loadAll();
    } catch (e) {
      setExportErr(translateApiError(e, t));
    } finally {
      setExportBusy(false);
    }
  };

  const activeJitCount = elevations.filter((e) => e.status === "ACTIVE").length;
  const enabledPoliciesCount = policies.filter((p) => p.enabled).length;

  const tabs: Array<{ key: ComplianceTab; label: string; icon: typeof Compass; count?: number }> = [
    {
      key: "compass",
      label: isEn ? "Compass Project Spaces" : "Compass 项目空间",
      icon: Compass,
      count: projects.length,
    },
    {
      key: "checkpoints",
      label: isEn ? "Checkpoints Audit Chain" : "Checkpoints 事由强审计",
      icon: ShieldCheck,
      count: events.length,
    },
    {
      key: "jit",
      label: isEn ? "JIT Privilege Elevation" : "JIT 临时提权",
      icon: KeyRound,
      count: elevations.length,
    },
    {
      key: "export",
      label: isEn ? "Watermarked Audit Export" : "合规水印审计导出",
      icon: FileArchive,
    },
  ];

  return (
    <div className="p-5 flex flex-col gap-4 max-w-[1520px] mx-auto" data-testid="compliance-governance-view">
      {/* Header Banner */}
      <Card>
        <CardBody className="py-3.5 flex flex-wrap items-center justify-between gap-3">
          <div className="flex items-center gap-3 min-w-0">
            <div
              className="flex h-10 w-10 shrink-0 items-center justify-center rounded-xl"
              style={{ background: "var(--accent-soft)", color: "var(--accent)" }}
            >
              <Compass size={20} />
            </div>
            <div className="min-w-0">
              <div className="flex items-center gap-2 flex-wrap">
                <h2 className="text-[16px] font-bold m-0" style={{ color: "var(--text-primary)" }}>
                  {isEn ? "Enterprise Compliance Governance & Project Spaces" : "企业级合规治理与项目空间中心"}
                </h2>
                <Badge tone="blue" mono>
                  Compass · Checkpoints · JIT
                </Badge>
              </div>
              <p className="text-[12px] mt-0.5 mb-0" style={{ color: "var(--text-muted)" }}>
                {isEn
                  ? "Project space isolation, mandatory Checkpoints justification hash chains (HTTP 428), Just-in-Time elevation with auto-expiry, and SHA-256 watermarked audit ZIP export."
                  : "提供 Compass 项目资源空间隔离、敏感操作事由强审计链（HTTP 428 门禁 + SHA-256 防篡改）、JIT 临时提权自动回收与带数字水印离线合规审计包导出。"}
              </p>
            </div>
          </div>

          <div className="flex items-center gap-2">
            <Button size="sm" icon={<RefreshCw size={13} />} onClick={() => void loadAll()} loading={loading}>
              {isEn ? "Refresh" : "刷新"}
            </Button>
            <Button
              size="sm"
              variant="primary"
              icon={<Download size={13} />}
              onClick={() => {
                setActiveTab("export");
                setExportErr("");
                setExportModalOpen(true);
              }}
            >
              {isEn ? "Export Audit ZIP" : "导出水印审计包"}
            </Button>
          </div>
        </CardBody>
      </Card>

      {error && <Callout tone="danger">{error}</Callout>}

      {/* KPI Strip */}
      <div className="grid grid-cols-1 sm:grid-cols-2 lg:grid-cols-4 gap-3">
        <Card>
          <CardBody className="py-3 flex items-center justify-between">
            <div>
              <div className="text-[11.5px]" style={{ color: "var(--text-muted)" }}>
                {isEn ? "Compass Project Spaces" : "Compass 项目空间"}
              </div>
              <div className="text-[22px] font-bold font-mono-num mt-0.5">{projects.length}</div>
            </div>
            <Badge tone="blue">
              <Compass size={12} /> {isEn ? "Isolated" : "空间隔离"}
            </Badge>
          </CardBody>
        </Card>

        <Card>
          <CardBody className="py-3 flex items-center justify-between">
            <div>
              <div className="text-[11.5px]" style={{ color: "var(--text-muted)" }}>
                {isEn ? "Checkpoints Hash Chain" : "Checkpoints 哈希审计链"}
              </div>
              <div className="text-[22px] font-bold font-mono-num mt-0.5">{events.length}</div>
            </div>
            <Badge tone={chainVerified ? "green" : "red"} data-testid="checkpoint-chain-badge">
              {chainVerified ? (
                <>
                  <ShieldCheck size={12} /> {isEn ? "SHA-256 Verified" : "哈希链完整"}
                </>
              ) : (
                <>
                  <ShieldAlert size={12} /> {isEn ? "Tamper Detected" : "链校验异常"}
                </>
              )}
            </Badge>
          </CardBody>
        </Card>

        <Card>
          <CardBody className="py-3 flex items-center justify-between">
            <div>
              <div className="text-[11.5px]" style={{ color: "var(--text-muted)" }}>
                {isEn ? "Active JIT Elevations" : "生效中 JIT 临时提权"}
              </div>
              <div className="text-[22px] font-bold font-mono-num mt-0.5">
                {activeJitCount}
                <span className="text-[12px] font-normal ml-1.5" style={{ color: "var(--text-muted)" }}>
                  / {elevations.length}
                </span>
              </div>
            </div>
            <Badge tone={activeJitCount > 0 ? "amber" : "neutral"}>
              <KeyRound size={12} /> {isEn ? "Auto-Expiry" : "到期自动回收"}
            </Badge>
          </CardBody>
        </Card>

        <Card>
          <CardBody className="py-3 flex items-center justify-between">
            <div>
              <div className="text-[11.5px]" style={{ color: "var(--text-muted)" }}>
                {isEn ? "Mandatory Checkpoint Gates" : "启用中的强制事由门禁"}
              </div>
              <div className="text-[22px] font-bold font-mono-num mt-0.5">
                {enabledPoliciesCount}
                <span className="text-[12px] font-normal ml-1.5" style={{ color: "var(--text-muted)" }}>
                  / {policies.length}
                </span>
              </div>
            </div>
            <Badge tone="ai">HTTP 428</Badge>
          </CardBody>
        </Card>
      </div>

      {/* Segmented Tab Bar */}
      <div className="flex flex-wrap items-center gap-1.5 border-b pb-2.5" style={{ borderColor: "var(--border-subtle)" }}>
        {tabs.map((tb) => {
          const Icon = tb.icon;
          const isActive = activeTab === tb.key;
          return (
            <button
              key={tb.key}
              type="button"
              data-testid={`compliance-tab-${tb.key}`}
              onClick={() => setActiveTab(tb.key)}
              className="flex items-center gap-1.5 rounded-lg px-3 py-1.5 text-[12.5px] font-medium transition-colors"
              style={
                isActive
                  ? { background: "var(--accent)", color: "#fff" }
                  : { background: "var(--bg-subtle)", color: "var(--text-secondary)" }
              }
            >
              <Icon size={14} />
              <span>{tb.label}</span>
              {tb.count !== undefined && (
                <span
                  className="rounded-full px-1.5 py-0.2 text-[10.5px] font-mono"
                  style={
                    isActive
                      ? { background: "rgba(255,255,255,0.22)", color: "#fff" }
                      : { background: "var(--bg-surface)", color: "var(--text-muted)" }
                  }
                >
                  {tb.count}
                </span>
              )}
            </button>
          );
        })}
      </div>

      {loading && projects.length === 0 && policies.length === 0 ? (
        <div className="py-16 text-center">
          <Spinner label={isEn ? "Loading compliance governance data..." : "正在加载合规治理与空间目录..."} />
        </div>
      ) : (
        <>
          {/* TAB 1: COMPASS PROJECT SPACES */}
          {activeTab === "compass" && (
            <div className="grid grid-cols-1 lg:grid-cols-12 gap-4">
              <Card className="lg:col-span-5">
                <CardHeader
                  title={isEn ? "Project Spaces" : "项目空间目录"}
                  action={
                    <Button
                      size="xs"
                      variant="primary"
                      icon={<FolderPlus size={12} />}
                      onClick={() => setCreateProjOpen(true)}
                      data-testid="btn-create-compass-project"
                    >
                      {isEn ? "New Project" : "新建项目空间"}
                    </Button>
                  }
                />
                <CardBody className="flex flex-col gap-2">
                  {projects.length === 0 ? (
                    <EmptyState
                      title={isEn ? "No Compass projects yet" : "尚未创建 Compass 项目空间"}
                      description={
                        isEn
                          ? "Create a project space to group ontologies, pipelines, Workshop apps, and Agent workflows with CBAC markings."
                          : "创建项目空间，以统一聚合与隔离本体域、数据管道、Workshop 应用、媒体集和智能体工作流。"
                      }
                    />
                  ) : (
                    projects.map((p) => {
                      const active = p.id === selectedProjectId;
                      return (
                        <div
                          key={p.id}
                          onClick={() => setSelectedProjectId(p.id)}
                          data-testid={`compass-project-${p.slug}`}
                          className="rounded-xl border p-3 cursor-pointer transition-all flex flex-col gap-1.5"
                          style={{
                            borderColor: active ? "var(--accent)" : "var(--border-subtle)",
                            background: active ? "var(--accent-soft)" : "var(--bg-subtle)",
                          }}
                        >
                          <div className="flex items-center justify-between gap-2">
                            <span className="text-[13.5px] font-semibold truncate" style={{ color: "var(--text-primary)" }}>
                              {p.displayName}
                            </span>
                            <Badge tone={classificationTone(p.classification)} mono>
                              {p.classification}
                            </Badge>
                          </div>
                          <div className="flex items-center gap-1.5 flex-wrap text-[11px]">
                            <Badge tone="neutral" mono>
                              {p.slug}
                            </Badge>
                            <Badge tone="blue" mono>
                              {p.resourceCount ?? 0} {isEn ? "resources" : "项资源"}
                            </Badge>
                            {(p.markings ?? []).map((m) => (
                              <Badge key={m} tone="amber" mono>
                                CBAC:{m}
                              </Badge>
                            ))}
                          </div>
                          {p.description && (
                            <p className="text-[11.5px] m-0 line-clamp-2" style={{ color: "var(--text-muted)" }}>
                              {p.description}
                            </p>
                          )}
                        </div>
                      );
                    })
                  )}
                </CardBody>
              </Card>

              <Card className="lg:col-span-7">
                <CardHeader
                  title={
                    selectedProject
                      ? `${selectedProject.displayName} (${selectedProject.slug})`
                      : isEn
                        ? "Mounted Resources"
                        : "项目挂载资源"
                  }
                  action={
                    selectedProject ? (
                      <Button
                        size="xs"
                        variant="ghost"
                        icon={<Trash2 size={12} />}
                        onClick={() => void handleDeleteProject(selectedProject.id)}
                        disabled={busyCompass}
                      >
                        {isEn ? "Delete Project" : "删除空间"}
                      </Button>
                    ) : undefined
                  }
                />
                <CardBody className="flex flex-col gap-4">
                  {!selectedProject ? (
                    <EmptyState title={isEn ? "Select or create a project space" : "请在左侧选择或新建一个项目空间"} />
                  ) : (
                    <>
                      <div className="rounded-xl border p-3 flex flex-col gap-2.5" style={{ borderColor: "var(--border-subtle)", background: "var(--bg-subtle)" }}>
                        <div className="text-[12px] font-semibold flex items-center gap-1.5" style={{ color: "var(--text-primary)" }}>
                          <Link2 size={13} style={{ color: "var(--accent)" }} />
                          {isEn ? "Mount Platform Asset into Project" : "挂载平台资源至当前项目"}
                        </div>
                        <div className="grid grid-cols-1 md:grid-cols-12 gap-2 items-end">
                          <div className="md:col-span-4">
                            <FieldLabel>{isEn ? "Resource Kind" : "资源类型"}</FieldLabel>
                            <Select className="w-full" value={mountKind} onChange={(e) => setMountKind(e.target.value)}>
                              {RESOURCE_KINDS.map((rk) => (
                                <option key={rk.value} value={rk.value}>
                                  {isEn ? rk.en : rk.zh}
                                </option>
                              ))}
                            </Select>
                          </div>
                          <div className="md:col-span-4">
                            <FieldLabel>{isEn ? "Resource ID / Ref" : "资源标识 (ID)"}</FieldLabel>
                            <Input
                              className="w-full font-mono"
                              value={mountRef}
                              onChange={(e) => setMountRef(e.target.value)}
                              placeholder="mro / mro_vision_manuals"
                            />
                          </div>
                          <div className="md:col-span-3">
                            <FieldLabel>{isEn ? "Display Name" : "展示名称"}</FieldLabel>
                            <Input
                              className="w-full"
                              value={mountName}
                              onChange={(e) => setMountName(e.target.value)}
                              placeholder={isEn ? "Optional alias" : "可选显示名称"}
                            />
                          </div>
                          <div className="md:col-span-1 flex justify-end">
                            <Button
                              size="sm"
                              variant="primary"
                              icon={<Plus size={13} />}
                              onClick={() => void handleMountResource()}
                              loading={busyCompass}
                              data-testid="btn-mount-compass-resource"
                            >
                              {isEn ? "Add" : "挂载"}
                            </Button>
                          </div>
                        </div>
                      </div>

                      {projectResources.length === 0 ? (
                        <EmptyState
                          title={isEn ? "No resources mounted yet" : "当前项目空间尚未挂载资源"}
                          description={isEn ? "Mount ontologies, pipelines, Workshop apps, or media sets above." : "通过上方表单将本体、管道、工作台或媒体集纳入该项目目录。"}
                        />
                      ) : (
                        <div className="overflow-x-auto">
                          <table className="console-table compact">
                            <thead>
                              <tr>
                                <th>{isEn ? "Kind" : "资源类型"}</th>
                                <th>{isEn ? "Resource ID" : "资源标识"}</th>
                                <th>{isEn ? "Display Name" : "名称"}</th>
                                <th>{isEn ? "Added By" : "挂载人"}</th>
                                <th className="text-right">{isEn ? "Action" : "操作"}</th>
                              </tr>
                            </thead>
                            <tbody>
                              {projectResources.map((r) => (
                                <tr key={r.id}>
                                  <td>
                                    <Badge tone="blue" mono>
                                      {r.resourceKind}
                                    </Badge>
                                  </td>
                                  <td className="font-mono text-[12px]">{r.resourceId}</td>
                                  <td className="text-[12.5px] font-medium">{r.displayName}</td>
                                  <td className="font-mono text-[11.5px]">{r.addedBy || "—"}</td>
                                  <td className="text-right">
                                    <Button
                                      size="xs"
                                      variant="ghost"
                                      icon={<Trash2 size={11} />}
                                      onClick={() => void handleUnmountResource(r.id)}
                                      disabled={busyCompass}
                                    />
                                  </td>
                                </tr>
                              ))}
                            </tbody>
                          </table>
                        </div>
                      )}
                    </>
                  )}
                </CardBody>
              </Card>
            </div>
          )}

          {/* TAB 2: CHECKPOINTS AUDIT CHAIN */}
          {activeTab === "checkpoints" && (
            <div className="flex flex-col gap-4">
              <Card>
                <CardHeader
                  title={isEn ? "Mandatory Justification Policies (HTTP 428 Gate)" : "强制事由门禁策略（HTTP 428 JUSTIFICATION_REQUIRED）"}
                  action={
                    <div className="flex items-center gap-2">
                      <Button
                        size="xs"
                        icon={<ShieldCheck size={12} />}
                        onClick={() => {
                          setVerifyErr("");
                          setVerifyModalOpen(true);
                        }}
                        data-testid="btn-open-checkpoint-verify"
                      >
                        {isEn ? "Test Checkpoint Gate" : "事由门禁校验测试"}
                      </Button>
                      <Button
                        size="xs"
                        variant="primary"
                        icon={<Plus size={12} />}
                        onClick={() => setPolicyModalOpen(true)}
                      >
                        {isEn ? "Upsert Policy" : "新增/编辑策略"}
                      </Button>
                    </div>
                  }
                />
                <div className="overflow-x-auto">
                  <table className="console-table compact">
                    <thead>
                      <tr>
                        <th>{isEn ? "Policy" : "策略名称"}</th>
                        <th>{isEn ? "Scope Kind" : "受控范围"}</th>
                        <th>{isEn ? "Target Pattern" : "匹配模式"}</th>
                        <th>{isEn ? "Min Length" : "最小字数"}</th>
                        <th>{isEn ? "Status" : "状态"}</th>
                        <th className="text-right">{isEn ? "Toggle" : "启停"}</th>
                      </tr>
                    </thead>
                    <tbody>
                      {policies.map((p) => (
                        <tr key={p.id || p.apiName}>
                          <td>
                            <div className="text-[12.5px] font-medium">{p.displayName}</div>
                            <div className="text-[10.5px] font-mono" style={{ color: "var(--text-muted)" }}>
                              {p.apiName}
                            </div>
                          </td>
                          <td>
                            <Badge tone="blue" mono>
                              {p.scopeKind}
                            </Badge>
                          </td>
                          <td className="font-mono text-[11.5px]">{p.targetPattern || "*"}</td>
                          <td className="font-mono-num">{p.minLength} chars</td>
                          <td>
                            <Badge tone={p.enabled ? "green" : "neutral"}>
                              {p.enabled ? (isEn ? "Enforced" : "强制拦截中") : isEn ? "Disabled" : "已停用"}
                            </Badge>
                          </td>
                          <td className="text-right">
                            <Button size="xs" onClick={() => void handleTogglePolicy(p)}>
                              {p.enabled ? (isEn ? "Disable" : "停用") : isEn ? "Enable" : "启用"}
                            </Button>
                          </td>
                        </tr>
                      ))}
                    </tbody>
                  </table>
                </div>
              </Card>

              <Card>
                <CardHeader
                  title={isEn ? "Immutable Checkpoint Audit Ledger (SHA-256 Hash Chain)" : "不可篡改事由审计台账（SHA-256 哈希链）"}
                  action={
                    <Badge tone={chainVerified ? "green" : "red"}>
                      {chainVerified
                        ? isEn
                          ? `Verified (${events.length} links intact)`
                          : `哈希链校验通过（共 ${events.length} 条连续链路）`
                        : isEn
                          ? "Chain integrity mismatch"
                          : "检测到链条哈希不一致"}
                    </Badge>
                  }
                />
                {events.length === 0 ? (
                  <CardBody className="py-8">
                    <EmptyState
                      title={isEn ? "No checkpoint events recorded yet" : "暂无事由审计上链记录"}
                      description={isEn ? "Run a Checkpoint Gate Test, request JIT elevation, or export a compliance bundle." : "点击上方「事由门禁校验测试」、发起 JIT 提权或导出合规审计包即可生成首条防篡改链记录。"}
                    />
                  </CardBody>
                ) : (
                  <div className="overflow-x-auto max-h-[380px]">
                    <table className="console-table compact">
                      <thead>
                        <tr>
                          <th>{isEn ? "Recorded At" : "记录时间"}</th>
                          <th>{isEn ? "Actor" : "操作人"}</th>
                          <th>{isEn ? "Scope" : "受控范围"}</th>
                          <th>{isEn ? "Resource" : "目标对象"}</th>
                          <th>{isEn ? "Justification" : "合规事由"}</th>
                          <th>{isEn ? "SHA-256 Chain" : "防篡改哈希链"}</th>
                        </tr>
                      </thead>
                      <tbody>
                        {events.map((ev) => (
                          <tr key={ev.id}>
                            <td className="font-mono-num text-[11.5px] whitespace-nowrap">
                              {new Date(ev.recordedAt).toLocaleString()}
                            </td>
                            <td className="font-mono text-[12px]">{ev.actor}</td>
                            <td>
                              <Badge tone="blue" mono>
                                {ev.scopeKind}
                              </Badge>
                            </td>
                            <td className="font-mono text-[11.5px]">{ev.resourceId || ev.actionName || "—"}</td>
                            <td className="text-[12px] max-w-[300px]">{ev.justification}</td>
                            <td className="font-mono text-[10.5px] whitespace-nowrap" title={`prev: ${ev.prevHash}\nentry: ${ev.entryHash}`}>
                              <span style={{ color: "var(--text-muted)" }}>{ev.prevHash.slice(0, 8)}</span>
                              <span className="mx-1">→</span>
                              <span style={{ color: "var(--accent)" }}>{ev.entryHash.slice(0, 12)}</span>
                            </td>
                          </tr>
                        ))}
                      </tbody>
                    </table>
                  </div>
                )}
              </Card>
            </div>
          )}

          {/* TAB 3: JIT TEMPORARY PRIVILEGE ELEVATION */}
          {activeTab === "jit" && (
            <Card>
              <CardHeader
                title={isEn ? "Just-in-Time (JIT) Privilege Elevations" : "JIT 临时提权与自动回收台账"}
                action={
                  <Button
                    size="xs"
                    variant="primary"
                    icon={<KeyRound size={12} />}
                    onClick={() => {
                      setJitErr("");
                      setJitModalOpen(true);
                    }}
                    data-testid="btn-request-jit"
                  >
                    {isEn ? "Request JIT Elevation" : "发起临时提权申请"}
                  </Button>
                }
              />
              {elevations.length === 0 ? (
                <CardBody className="py-10">
                  <EmptyState
                    title={isEn ? "No JIT privilege elevation records" : "暂无 JIT 临时提权记录"}
                    description={
                      isEn
                        ? "Submit a time-boxed privilege elevation request with mandatory justification. Approved grants inject dynamically into ResolveIdentity and expire automatically."
                        : "提交有时限的临时提权申请（需强制填写合规事由），审批激活后实时注入身份令牌，TTL 到期自动回收权限。"
                    }
                  />
                </CardBody>
              ) : (
                <div className="overflow-x-auto">
                  <table className="console-table compact">
                    <thead>
                      <tr>
                        <th>{isEn ? "Requester" : "提权申请人"}</th>
                        <th>{isEn ? "Granted Scope" : "临时权限范围"}</th>
                        <th>{isEn ? "Status / TTL" : "状态与剩余有效期"}</th>
                        <th>{isEn ? "Justification" : "审批事由"}</th>
                        <th>{isEn ? "Approver" : "审批人"}</th>
                        <th className="text-right">{isEn ? "Actions" : "操作"}</th>
                      </tr>
                    </thead>
                    <tbody>
                      {elevations.map((el) => (
                        <tr key={el.id} data-testid={`jit-row-${el.id}`}>
                          <td className="font-mono text-[12px] font-semibold">
                            {el.requesterName || el.requesterId}
                          </td>
                          <td>
                            <div className="flex flex-wrap gap-1">
                              {(el.targetRoles ?? []).map((r) => (
                                <Badge key={r} tone="blue" mono>
                                  role:{r}
                                </Badge>
                              ))}
                              {el.targetClearance && (
                                <Badge tone={classificationTone(el.targetClearance)} mono>
                                  {el.targetClearance}
                                </Badge>
                              )}
                              {(el.targetMarkings ?? []).map((m) => (
                                <Badge key={m} tone="amber" mono>
                                  CBAC:{m}
                                </Badge>
                              ))}
                            </div>
                          </td>
                          <td>
                            <div className="flex items-center gap-1.5">
                              <Badge tone={jitStatusTone(el.status)}>{el.status}</Badge>
                              {el.status === "ACTIVE" && (
                                <span className="text-[11px] font-mono inline-flex items-center gap-1" style={{ color: "var(--text-muted)" }}>
                                  <Clock size={11} />
                                  {formatRemaining(el.remainingSeconds, isEn)}
                                </span>
                              )}
                            </div>
                          </td>
                          <td className="text-[12px] max-w-[260px]">{el.justification}</td>
                          <td className="font-mono text-[11.5px]">{el.approverId || "—"}</td>
                          <td className="text-right whitespace-nowrap">
                            {el.status === "PENDING" && (
                              <div className="inline-flex items-center gap-1">
                                <Button
                                  size="xs"
                                  variant="primary"
                                  icon={<CheckCircle2 size={11} />}
                                  onClick={() => void handleDecideJIT(el.id, true)}
                                  data-testid={`btn-approve-jit-${el.id}`}
                                >
                                  {isEn ? "Approve" : "批准"}
                                </Button>
                                <Button
                                  size="xs"
                                  variant="ghost"
                                  icon={<XCircle size={11} />}
                                  onClick={() => void handleDecideJIT(el.id, false)}
                                >
                                  {isEn ? "Reject" : "驳回"}
                                </Button>
                              </div>
                            )}
                            {el.status === "ACTIVE" && (
                              <Button
                                size="xs"
                                variant="danger"
                                onClick={() => void handleRevokeJIT(el.id)}
                                data-testid={`btn-revoke-jit-${el.id}`}
                              >
                                {isEn ? "Revoke Now" : "立即吊销"}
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
          )}

          {/* TAB 4: WATERMARKED COMPLIANCE AUDIT EXPORT */}
          {activeTab === "export" && (
            <div className="grid grid-cols-1 lg:grid-cols-12 gap-4">
              <Card className="lg:col-span-7">
                <CardHeader
                  title={isEn ? "Generate Watermarked Compliance Audit Bundle (ZIP)" : "生成带数字水印的离线合规审计包 (ZIP)"}
                />
                <CardBody className="flex flex-col gap-4">
                  <Callout tone="info">
                    {isEn
                      ? "Every export enforces the COMPLIANCE_EXPORT Checkpoint gate (HTTP 428 if justification is missing), logs an immutable SHA-256 chain entry, and packages 5 tamper-evident files: iam_audit_log.jsonl, checkpoint_events.jsonl, jit_elevations.jsonl, secret_audit.jsonl, and manifest.json."
                      : "每次导出均受 COMPLIANCE_EXPORT 事由门禁强约束（未填事由将返回 HTTP 428 阻断），自动写入 SHA-256 防篡改审计链，并打包输出 5 份带导出人/组织/时间戳数字水印的证据文件：iam_audit_log.jsonl、checkpoint_events.jsonl、jit_elevations.jsonl、secret_audit.jsonl 与 manifest.json。"}
                  </Callout>

                  <div className="grid grid-cols-1 sm:grid-cols-2 gap-3">
                    <div>
                      <FieldLabel>{isEn ? "From Timestamp (Optional RFC3339)" : "起始时间（可选，RFC3339）"}</FieldLabel>
                      <Input
                        className="w-full font-mono"
                        value={exportFrom}
                        onChange={(e) => setExportFrom(e.target.value)}
                        placeholder="2026-01-01T00:00:00Z"
                      />
                    </div>
                    <div>
                      <FieldLabel>{isEn ? "To Timestamp (Optional RFC3339)" : "截止时间（可选，RFC3339）"}</FieldLabel>
                      <Input
                        className="w-full font-mono"
                        value={exportTo}
                        onChange={(e) => setExportTo(e.target.value)}
                        placeholder="2026-12-31T23:59:59Z"
                      />
                    </div>
                  </div>

                  <div className="flex justify-end">
                    <Button
                      variant="primary"
                      icon={<Download size={14} />}
                      onClick={() => {
                        setExportErr("");
                        setExportModalOpen(true);
                      }}
                      data-testid="btn-open-export-zip-modal"
                    >
                      {isEn ? "Proceed to Justification & Export ZIP" : "填写合规事由并导出水印 ZIP"}
                    </Button>
                  </div>
                </CardBody>
              </Card>

              <Card className="lg:col-span-5">
                <CardHeader title={isEn ? "Latest Bundle Integrity Receipt" : "最近一次导出完整性回执"} />
                <CardBody>
                  {lastExportReceipt ? (
                    <div className="flex flex-col gap-2.5 text-[12px]" data-testid="export-bundle-receipt">
                      <div className="flex items-center justify-between">
                        <span style={{ color: "var(--text-muted)" }}>{isEn ? "Filename" : "归档文件名"}</span>
                        <Badge tone="green" mono>
                          {lastExportReceipt.filename}
                        </Badge>
                      </div>
                      <div>
                        <div className="text-[11px] mb-0.5" style={{ color: "var(--text-muted)" }}>
                          X-Compliance-Bundle-SHA256
                        </div>
                        <div className="rounded-md border p-2 font-mono text-[11px] break-all" style={{ borderColor: "var(--border-subtle)", background: "var(--bg-subtle)" }}>
                          {lastExportReceipt.sha256}
                        </div>
                      </div>
                      <div>
                        <div className="text-[11px] mb-0.5" style={{ color: "var(--text-muted)" }}>
                          X-Compliance-Watermark
                        </div>
                        <div className="rounded-md border p-2 font-mono text-[11px] break-all" style={{ borderColor: "var(--border-subtle)", background: "var(--bg-subtle)" }}>
                          {lastExportReceipt.watermark}
                        </div>
                      </div>
                      <div className="flex items-center justify-between text-[11.5px]" style={{ color: "var(--text-muted)" }}>
                        <span>{isEn ? "Archive Size" : "归档体积"}: {(lastExportReceipt.sizeBytes / 1024).toFixed(1)} KB</span>
                        <span>{lastExportReceipt.exportedAt}</span>
                      </div>
                    </div>
                  ) : (
                    <EmptyState
                      title={isEn ? "No bundle exported in this session" : "当前会话尚未执行合规包导出"}
                      description={isEn ? "SHA-256 digest and watermark metadata will appear here after export." : "执行导出后，将在此展示响应头返回的 SHA-256 摘要与数字水印核验回执。"}
                    />
                  )}
                </CardBody>
              </Card>
            </div>
          )}
        </>
      )}

      {/* MODAL 1: Create Compass Project */}
      <Modal
        open={createProjOpen}
        onClose={() => setCreateProjOpen(false)}
        title={isEn ? "Create Compass Project Space" : "新建 Compass 项目空间"}
        width={520}
      >
        <div className="flex flex-col gap-3">
          <div className="grid grid-cols-2 gap-3">
            <div>
              <FieldLabel required>Slug</FieldLabel>
              <Input
                className="w-full font-mono"
                value={projSlug}
                onChange={(e) => setProjSlug(e.target.value)}
                placeholder="mro_airworthiness"
              />
            </div>
            <div>
              <FieldLabel required>{isEn ? "Classification" : "默认密级"}</FieldLabel>
              <Select className="w-full" value={projClass} onChange={(e) => setProjClass(e.target.value)}>
                <option value="PUBLIC">PUBLIC</option>
                <option value="INTERNAL">INTERNAL</option>
                <option value="CONFIDENTIAL">CONFIDENTIAL</option>
                <option value="RESTRICTED">RESTRICTED</option>
              </Select>
            </div>
          </div>
          <div>
            <FieldLabel required>{isEn ? "Display Name" : "项目显示名称"}</FieldLabel>
            <Input
              className="w-full"
              value={projName}
              onChange={(e) => setProjName(e.target.value)}
              placeholder={isEn ? "Aviation MRO Airworthiness Space" : "航材适航与机队维修工作空间"}
            />
          </div>
          <div>
            <FieldLabel>{isEn ? "CBAC Markings (comma-separated)" : "强制 CBAC 标记（逗号分隔，可选）"}</FieldLabel>
            <Input
              className="w-full font-mono"
              value={projMarkings}
              onChange={(e) => setProjMarkings(e.target.value)}
              placeholder="AVIATION_MRO, EXPORT_CONTROL"
            />
          </div>
          <div>
            <FieldLabel>{isEn ? "Description" : "空间说明"}</FieldLabel>
            <Textarea className="w-full" rows={2} value={projDesc} onChange={(e) => setProjDesc(e.target.value)} />
          </div>
          <div className="flex justify-end gap-2 pt-2">
            <Button onClick={() => setCreateProjOpen(false)}>{isEn ? "Cancel" : "取消"}</Button>
            <Button variant="primary" onClick={() => void handleCreateProject()} loading={busyCompass}>
              {isEn ? "Create Project" : "确认创建"}
            </Button>
          </div>
        </div>
      </Modal>

      {/* MODAL 2: Checkpoint Gate Verification */}
      <Modal
        open={verifyModalOpen}
        onClose={() => setVerifyModalOpen(false)}
        title={isEn ? "Checkpoint Justification Gate Verification" : "Checkpoints 强制事由门禁校验"}
        width={520}
      >
        <div className="flex flex-col gap-3">
          {verifyErr && <Callout tone="danger">{verifyErr}</Callout>}
          <div className="grid grid-cols-2 gap-3">
            <div>
              <FieldLabel required>{isEn ? "Scope Kind" : "门禁范围"}</FieldLabel>
              <Select className="w-full" value={verifyScope} onChange={(e) => setVerifyScope(e.target.value)}>
                {Array.from(new Set([...policies.map((p) => p.scopeKind), "SENSITIVE_READ", "COMPLIANCE_EXPORT", "JIT_ELEVATION"])).map(
                  (op) => (
                    <option key={op} value={op}>
                      {op}
                    </option>
                  ),
                )}
              </Select>
            </div>
            <div>
              <FieldLabel>{isEn ? "Resource ID" : "目标资源标识"}</FieldLabel>
              <Input className="w-full font-mono" value={verifyTarget} onChange={(e) => setVerifyTarget(e.target.value)} />
            </div>
          </div>
          <div>
            <FieldLabel required>{isEn ? "Compliance Justification (X-Justification)" : "操作合规事由 (X-Justification)"}</FieldLabel>
            <Textarea
              className="w-full"
              rows={3}
              value={verifyJust}
              onChange={(e) => setVerifyJust(e.target.value)}
              placeholder={isEn ? "Enter detailed operational justification (too short triggers HTTP 428)..." : "输入详细合规操作理由（过短或留空将触发真实 HTTP 428 阻断）..."}
              data-testid="input-checkpoint-justification"
            />
          </div>
          <div className="flex justify-end gap-2 pt-2">
            <Button onClick={() => setVerifyModalOpen(false)}>{isEn ? "Cancel" : "取消"}</Button>
            <Button variant="primary" onClick={() => void handleVerifyCheckpoint()} loading={verifyBusy} data-testid="btn-submit-checkpoint-verify">
              {isEn ? "Verify & Record to Chain" : "校验并写入哈希链"}
            </Button>
          </div>
        </div>
      </Modal>

      {/* MODAL 3: Upsert Checkpoint Policy */}
      <Modal
        open={policyModalOpen}
        onClose={() => setPolicyModalOpen(false)}
        title={isEn ? "Configure Checkpoint Policy" : "配置 Checkpoints 强制事由策略"}
        width={480}
      >
        <div className="flex flex-col gap-3">
          <div className="grid grid-cols-2 gap-3">
            <div>
              <FieldLabel required>apiName</FieldLabel>
              <Input className="w-full font-mono" value={polApiName} onChange={(e) => setPolApiName(e.target.value)} />
            </div>
            <div>
              <FieldLabel required>{isEn ? "Scope Kind" : "受控范围"}</FieldLabel>
              <Select className="w-full" value={polScope} onChange={(e) => setPolScope(e.target.value)}>
                <option value="ACTION_HIGH_RISK">ACTION_HIGH_RISK</option>
                <option value="COMPLIANCE_EXPORT">COMPLIANCE_EXPORT</option>
                <option value="JIT_ELEVATION">JIT_ELEVATION</option>
                <option value="SENSITIVE_READ">SENSITIVE_READ</option>
                <option value="SECRET_ACCESS">SECRET_ACCESS</option>
              </Select>
            </div>
          </div>
          <div>
            <FieldLabel required>{isEn ? "Display Name" : "策略显示名"}</FieldLabel>
            <Input className="w-full" value={polDisplayName} onChange={(e) => setPolDisplayName(e.target.value)} />
          </div>
          <div className="grid grid-cols-2 gap-3">
            <div>
              <FieldLabel required>{isEn ? "Min Justification Length" : "最小事由字数"}</FieldLabel>
              <Input className="w-full font-mono" type="number" value={polMinLen} onChange={(e) => setPolMinLen(e.target.value)} />
            </div>
            <div>
              <FieldLabel>{isEn ? "Target Pattern" : "目标匹配通配符"}</FieldLabel>
              <Input className="w-full font-mono" value={polPattern} onChange={(e) => setPolPattern(e.target.value)} />
            </div>
          </div>
          <div className="flex justify-end gap-2 pt-2">
            <Button onClick={() => setPolicyModalOpen(false)}>{isEn ? "Cancel" : "取消"}</Button>
            <Button variant="primary" onClick={() => void handleSavePolicy()}>
              {isEn ? "Save Policy" : "保存策略"}
            </Button>
          </div>
        </div>
      </Modal>

      {/* MODAL 4: Request JIT Elevation */}
      <Modal
        open={jitModalOpen}
        onClose={() => setJitModalOpen(false)}
        title={isEn ? "Request Just-in-Time Privilege Elevation" : "发起 JIT 临时提权申请"}
        width={540}
      >
        <div className="flex flex-col gap-3">
          {jitErr && <Callout tone="danger">{jitErr}</Callout>}
          <div className="grid grid-cols-2 gap-3">
            <div>
              <FieldLabel>{isEn ? "Target Roles (comma-separated)" : "临时角色/分组（逗号分隔）"}</FieldLabel>
              <Input className="w-full font-mono" value={jitRoles} onChange={(e) => setJitRoles(e.target.value)} />
            </div>
            <div>
              <FieldLabel required>{isEn ? "TTL Duration (Minutes)" : "提权有效时长（分钟）"}</FieldLabel>
              <Input className="w-full font-mono" type="number" value={jitDuration} onChange={(e) => setJitDuration(e.target.value)} />
            </div>
          </div>
          <div className="grid grid-cols-2 gap-3">
            <div>
              <FieldLabel>{isEn ? "Target Clearance" : "临时数据密级"}</FieldLabel>
              <Select className="w-full" value={jitClearance} onChange={(e) => setJitClearance(e.target.value)}>
                <option value="INTERNAL">INTERNAL</option>
                <option value="CONFIDENTIAL">CONFIDENTIAL</option>
                <option value="RESTRICTED">RESTRICTED</option>
              </Select>
            </div>
            <div>
              <FieldLabel>{isEn ? "CBAC Markings" : "临时 CBAC 标记"}</FieldLabel>
              <Input className="w-full font-mono" value={jitMarkings} onChange={(e) => setJitMarkings(e.target.value)} />
            </div>
          </div>
          <div>
            <FieldLabel required>{isEn ? "Mandatory Justification (X-Justification)" : "强制提权事由 (X-Justification)"}</FieldLabel>
            <Textarea
              className="w-full"
              rows={2}
              value={jitJust}
              onChange={(e) => setJitJust(e.target.value)}
              placeholder={isEn ? "Emergency AOG audit review for fleet B-9001..." : "例：航线突发 AOG 故障应急排故与合规审查需要临时查阅机密工单..."}
              data-testid="input-jit-justification"
            />
          </div>
          <div className="flex justify-end gap-2 pt-2">
            <Button onClick={() => setJitModalOpen(false)}>{isEn ? "Cancel" : "取消"}</Button>
            <Button variant="primary" onClick={() => void handleCreateJIT()} loading={jitBusy} data-testid="btn-submit-jit-request">
              {isEn ? "Submit Request" : "提交提权申请"}
            </Button>
          </div>
        </div>
      </Modal>

      {/* MODAL 5: Mandatory Justification Gate for Compliance ZIP Export */}
      <Modal
        open={exportModalOpen}
        onClose={() => setExportModalOpen(false)}
        title={isEn ? "Compliance Justification Required — Audit Export" : "合规事由确认 — 导出水印审计包"}
        width={520}
      >
        <div className="flex flex-col gap-3">
          {exportErr && <Callout tone="danger">{exportErr}</Callout>}
          <p className="text-[12.5px] m-0" style={{ color: "var(--text-secondary)" }}>
            {isEn
              ? "COMPLIANCE_EXPORT is protected by an active Checkpoint gate. Your justification and watermark will be cryptographically hashed into the audit chain."
              : "合规审计包导出受 COMPLIANCE_EXPORT 门禁强控。您的导出事由与操作人水印将被不可篡改地写入 SHA-256 哈希审计链。"}
          </p>
          <div>
            <FieldLabel required>{isEn ? "Export Justification (min 12 chars)" : "导出合规事由（至少 12 字）"}</FieldLabel>
            <Textarea
              className="w-full"
              rows={3}
              value={exportJust}
              onChange={(e) => setExportJust(e.target.value)}
              placeholder={isEn ? "Quarterly external regulatory compliance audit package for Q4 2026..." : "例：2026 Q4 民航适航与内控合规外部审计归档调阅..."}
              data-testid="input-export-justification"
            />
          </div>
          <div className="flex justify-end gap-2 pt-2">
            <Button onClick={() => setExportModalOpen(false)}>{isEn ? "Cancel" : "取消"}</Button>
            <Button variant="primary" icon={<Download size={13} />} onClick={() => void handleExportBundle()} loading={exportBusy} data-testid="btn-confirm-export-zip">
              {isEn ? "Sign & Download ZIP" : "签发水印并下载 ZIP"}
            </Button>
          </div>
        </div>
      </Modal>
    </div>
  );
}
