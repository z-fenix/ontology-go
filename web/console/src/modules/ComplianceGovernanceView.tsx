import {
  CheckCircle2,
  ChevronDown,
  ChevronRight,
  Clock,
  Compass,
  Download,
  Eraser,
  Eye,
  FileArchive,
  Folder,
  FolderOpen,
  FolderPlus,
  KeyRound,
  Link2,
  Pencil,
  Plus,
  RefreshCw,
  RotateCcw,
  ShieldAlert,
  ShieldCheck,
  Sparkles,
  Trash2,
  XCircle,
} from "lucide-react";
import { useCallback, useEffect, useMemo, useState, type ReactNode } from "react";
import { useTranslation } from "react-i18next";
import {
  clearErasureTombstone,
  createJITElevation,
  decideJITElevation,
  eraseIAMUser,
  eraseOntologyObject,
  exportComplianceBundleZIP,
  getAuditArchiveDownloadUrl,
  getAuditIntegrity,
  getAuditRetentionPolicy,
  getCompassProject,
  getCryptoProfileBaseline,
  listAuditArchiveReceipts,
  listCheckpointEvents,
  listCheckpointPolicies,
  listCompassProjects,
  listErasureReceipts,
  listErasureTombstones,
  listJITElevations,
  listReadAudits,
  listTrashedCompassProjects,
  mountCompassResource,
  purgeCompassProject,
  purgeExpiredAudits,
  restoreCompassProject,
  restoreCompassResource,
  revokeJITElevation,
  runAuditColdArchive,
  trashCompassProject,
  trashCompassResource,
  unmountCompassResource,
  updateAuditRetentionPolicy,
  updateCompassProject,
  upsertCheckpointPolicy,
  upsertCompassProject,
  verifyCheckpointJustification,
  type SessionConfig,
} from "../api";
import { AccessWhatIfSimulatorPanel } from "../components/AccessWhatIfSimulatorPanel";
import { AuditSiemPanel } from "../components/AuditSiemPanel";
import { CryptoBaselineCard } from "../components/CryptoBaselineCard";
import { PurposeAndEmergencyAccessPanel } from "../components/PurposeAndEmergencyAccessPanel";
import { SecurityAccessDebuggerPanel } from "../components/SecurityAccessDebuggerPanel";
import { SecurityFourEyesPanel } from "../components/SecurityFourEyesPanel";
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
  Switch,
  Textarea,
  useToast,
  type BadgeTone,
} from "../design-system";
import { getCurrentLocale } from "../i18n";
import { translateApiError } from "../i18n/ontology";
import type {
  AuditArchiveReceipt,
  AuditArchiveRunSummary,
  AuditIntegrityReport,
  AuditRetentionPolicy,
  CheckpointEvent,
  CheckpointPolicy,
  CompassProject,
  CompassProjectResource,
  CompiledOntology,
  CryptoProfileBaseline,
  ErasedTombstone,
  ErasureReceipt,
  JITElevation,
  OntologySummary,
  PurgeResult,
  ReadAuditEvent,
} from "../types";

interface ComplianceGovernanceViewProps {
  session: SessionConfig;
  ontology?: CompiledOntology | null;
  ontologies?: OntologySummary[];
}

type ComplianceTab = "compass" | "checkpoints" | "purpose-breakglass" | "four-eyes" | "what-if" | "access-debugger" | "read-audit" | "erasure" | "jit" | "export";

const RESOURCE_KINDS = [
  { value: "ONTOLOGY", zh: "本体域", en: "Ontology" },
  { value: "PIPELINE", zh: "数据管道", en: "Pipeline" },
  { value: "WORKSHOP_APP", zh: "声明式工作台", en: "Workshop App" },
  { value: "AGENT_WORKFLOW", zh: "智能体工作流", en: "Agent Workflow" },
  { value: "MEDIA_SET", zh: "非结构化媒体集", en: "Media Set" },
  { value: "QUIVER_ANALYSIS", zh: "多维分析画板", en: "Quiver Analysis" },
  { value: "LIVE_REPORT", zh: "动态运营简报", en: "Live Report" },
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

  // Compass Projects state (8-level hierarchy, monotonic CBAC markings & 30-day Trash)
  const [projects, setProjects] = useState<CompassProject[]>([]);
  const [compassViewMode, setCompassViewMode] = useState<"active" | "trash">("active");
  const [trashedProjects, setTrashedProjects] = useState<CompassProject[]>([]);
  const [trashedResources, setTrashedResources] = useState<CompassProjectResource[]>([]);
  const [purgeTargetProject, setPurgeTargetProject] = useState<CompassProject | null>(null);
  const [purgeJust, setPurgeJust] = useState("");
  const [purgeErr, setPurgeErr] = useState("");
  const [selectedProjectId, setSelectedProjectId] = useState<string>("");
  const [selectedProject, setSelectedProject] = useState<CompassProject | null>(null);
  const [projectResources, setProjectResources] = useState<CompassProjectResource[]>([]);
  const [collapsedFolders, setCollapsedFolders] = useState<Record<string, boolean>>({});
  const [createProjOpen, setCreateProjOpen] = useState(false);
  const [editingProjectId, setEditingProjectId] = useState<string>("");
  const [projParentId, setProjParentId] = useState<string>("");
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
  const [rejectingJitId, setRejectingJitId] = useState("");
  const [jitRejectReason, setJitRejectReason] = useState("");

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

  // Read-Access Audit, 4-Ledger Integrity & >=180-day Retention state
  const [readAudits, setReadAudits] = useState<ReadAuditEvent[]>([]);
  const [readChainVerified, setReadChainVerified] = useState<boolean>(true);
  const [readActorFilter, setReadActorFilter] = useState("");
  const [readTypeFilter, setReadTypeFilter] = useState("");
  const [readOpFilter, setReadOpFilter] = useState("");
  const [readOutcomeFilter, setReadOutcomeFilter] = useState("");
  const [integrityReport, setIntegrityReport] = useState<AuditIntegrityReport | null>(null);
  const [cryptoBaseline, setCryptoBaseline] = useState<CryptoProfileBaseline | null>(null);
  const [retentionPolicy, setRetentionPolicy] = useState<AuditRetentionPolicy | null>(null);
  const [retentionDaysInput, setRetentionDaysInput] = useState("180");
  const [readAuditModeInput, setReadAuditModeInput] = useState("sensitive");
  const [archivePrefixInput, setArchivePrefixInput] = useState("");
  const [autoArchiveEnabledInput, setAutoArchiveEnabledInput] = useState(false);
  const [archiveCronInput, setArchiveCronInput] = useState("30 2 * * *");
  const [pruneAfterArchiveInput, setPruneAfterArchiveInput] = useState(true);
  const [archiveStorageReady, setArchiveStorageReady] = useState(false);
  const [archiveReceipts, setArchiveReceipts] = useState<AuditArchiveReceipt[]>([]);
  const [archiveTableFilter, setArchiveTableFilter] = useState("");
  const [archiveStatusFilter, setArchiveStatusFilter] = useState("");
  const [archiveBusy, setArchiveBusy] = useState(false);
  const [lastArchiveSummary, setLastArchiveSummary] = useState<AuditArchiveRunSummary | null>(null);
  const [pruneArchiveModalOpen, setPruneArchiveModalOpen] = useState(false);
  const [pruneArchiveJust, setPruneArchiveJust] = useState("");
  const [retentionBusy, setRetentionBusy] = useState(false);
  const [purgeBusy, setPurgeBusy] = useState(false);
  const [lastPurgeResult, setLastPurgeResult] = useState<PurgeResult | null>(null);

  // Physical Data Erasure & Tombstones state
  const [erasureReceipts, setErasureReceipts] = useState<ErasureReceipt[]>([]);
  const [tombstones, setTombstones] = useState<ErasedTombstone[]>([]);
  const [eraseOnt, setEraseOnt] = useState(ontology?.apiName || session.ontology || "mro");
  const [eraseType, setEraseType] = useState("WorkOrder");
  const [erasePk, setErasePk] = useState("");
  const [eraseJust, setEraseJust] = useState("");
  const [eraseSuppressResync, setEraseSuppressResync] = useState(true);
  const [eraseObjBusy, setEraseObjBusy] = useState(false);
  const [eraseObjErr, setEraseObjErr] = useState("");
  const [eraseUserId, setEraseUserId] = useState("");
  const [eraseUserJust, setEraseUserJust] = useState("");
  const [eraseUserBusy, setEraseUserBusy] = useState(false);
  const [eraseUserErr, setEraseUserErr] = useState("");

  const activeOntName = eraseOnt || ontology?.apiName || session.ontology || "mro";

  const loadAll = useCallback(async () => {
    setLoading(true);
    setError("");
    try {
      const [projList, trashRes, polList, evRes, jitList, readRes, integrity, cryptoProf, retPol, archiveRes, receipts, tbList] = await Promise.all([
        listCompassProjects(session).catch(() => []),
        listTrashedCompassProjects(session).catch(() => ({ projects: [], resources: [] })),
        listCheckpointPolicies(session).catch(() => []),
        listCheckpointEvents(session, 100).catch(() => ({
          events: [],
          chainVerified: true,
        })),
        listJITElevations(session).catch(() => []),
        listReadAudits(session, {
          actor: readActorFilter.trim() || undefined,
          objectType: readTypeFilter.trim() || undefined,
          operation: readOpFilter || undefined,
          outcome: readOutcomeFilter || undefined,
          limit: 100,
        }).catch(() => ({ events: [], chainVerified: true })),
        getAuditIntegrity(session).catch(() => null),
        getCryptoProfileBaseline(session).catch(() => null),
        getAuditRetentionPolicy(session).catch(() => null),
        listAuditArchiveReceipts(session, {
          table: archiveTableFilter || undefined,
          status: archiveStatusFilter || undefined,
          limit: 100,
        }).catch(() => ({ receipts: [], storageReady: false })),
        listErasureReceipts(session, 100).catch(() => []),
        listErasureTombstones(session, activeOntName).catch(() => []),
      ]);
      setProjects(projList);
      setTrashedProjects(trashRes.projects ?? []);
      setTrashedResources(trashRes.resources ?? []);
      setPolicies(polList);
      setEvents(evRes.events ?? []);
      setChainVerified(evRes.chainVerified);
      setElevations(jitList);
      setReadAudits(readRes.events ?? []);
      setReadChainVerified(readRes.chainVerified);
      setIntegrityReport(integrity);
      setCryptoBaseline(cryptoProf);
      setArchiveReceipts(archiveRes.receipts ?? []);
      setArchiveStorageReady(Boolean(archiveRes.storageReady || retPol?.archiveStorageReady));
      if (retPol) {
        setRetentionPolicy(retPol);
        setRetentionDaysInput(String(retPol.retentionDays));
        setReadAuditModeInput(retPol.readAuditMode || "sensitive");
        setArchivePrefixInput(retPol.archiveS3Prefix || "");
        setAutoArchiveEnabledInput(Boolean(retPol.autoArchiveEnabled));
        setArchiveCronInput(retPol.archiveCron || "30 2 * * *");
        setPruneAfterArchiveInput(retPol.pruneAfterArchive !== false);
      }
      setErasureReceipts(receipts);
      setTombstones(tbList);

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
  }, [session, t, readActorFilter, readTypeFilter, readOpFilter, readOutcomeFilter, archiveTableFilter, archiveStatusFilter, activeOntName]);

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

  const compassTree = useMemo(() => {
    const byId = new Map<string, CompassProject>();
    const childrenByParent = new Map<string, CompassProject[]>();
    for (const p of projects) {
      byId.set(p.id, p);
    }
    const roots: CompassProject[] = [];
    for (const p of projects) {
      const pid = p.parentId || "";
      if (pid && byId.has(pid)) {
        const list = childrenByParent.get(pid) ?? [];
        list.push(p);
        childrenByParent.set(pid, list);
      } else {
        roots.push(p);
      }
    }
    const sortNodes = (arr: CompassProject[]) =>
      arr.sort((a, b) => (a.displayName || a.slug).localeCompare(b.displayName || b.slug));
    sortNodes(roots);
    for (const list of childrenByParent.values()) {
      sortNodes(list);
    }
    return { byId, childrenByParent, roots };
  }, [projects]);

  const forbiddenParentIds = useMemo(() => {
    const blocked = new Set<string>();
    if (!editingProjectId) return blocked;
    const walk = (id: string) => {
      blocked.add(id);
      for (const ch of compassTree.childrenByParent.get(id) ?? []) {
        if (!blocked.has(ch.id)) walk(ch.id);
      }
    };
    walk(editingProjectId);
    return blocked;
  }, [editingProjectId, compassTree]);

  const openCreateFolderModal = (parentId = "") => {
    setEditingProjectId("");
    setProjParentId(parentId);
    setProjSlug("");
    setProjName("");
    setProjDesc("");
    setProjClass("INTERNAL");
    setProjMarkings("");
    setCreateProjOpen(true);
  };

  const openEditFolderModal = (p: CompassProject) => {
    setEditingProjectId(p.id);
    setProjParentId(p.parentId || "");
    setProjSlug(p.slug);
    setProjName(p.displayName);
    setProjDesc(p.description || "");
    setProjClass(p.classification || "INTERNAL");
    setProjMarkings((p.markings ?? []).join(", "));
    setCreateProjOpen(true);
  };

  const handleSaveProject = async () => {
    if (!projName.trim()) return;
    if (!editingProjectId && !projSlug.trim()) return;
    const markings = projMarkings
      .split(",")
      .map((s) => s.trim())
      .filter(Boolean);
    setBusyCompass(true);
    try {
      let saved: CompassProject;
      if (editingProjectId) {
        saved = await updateCompassProject(session, editingProjectId, {
          parentId: projParentId,
          displayName: projName.trim(),
          description: projDesc.trim(),
          classification: projClass,
          markings,
        });
        toast(t("compassHierarchy.updatedToast", { name: saved.displayName }), { tone: "success" });
      } else {
        saved = await upsertCompassProject(session, {
          parentId: projParentId || undefined,
          slug: projSlug.trim(),
          displayName: projName.trim(),
          description: projDesc.trim(),
          classification: projClass,
          markings,
        });
        toast(isEn ? `Folder "${saved.displayName}" created` : `已创建 Compass 目录「${saved.displayName}」`, {
          tone: "success",
        });
      }
      setCreateProjOpen(false);
      setEditingProjectId("");
      setProjParentId("");
      setProjSlug("");
      setProjName("");
      setProjDesc("");
      setProjMarkings("");
      await loadAll();
      setSelectedProjectId(saved.id);
    } catch (e) {
      toast(translateApiError(e, t), { tone: "danger" });
    } finally {
      setBusyCompass(false);
    }
  };

  const handleTrashProject = async (projectId: string) => {
    setBusyCompass(true);
    try {
      await trashCompassProject(session, projectId);
      toast(t("compassHierarchy.trashedToast"), { tone: "info" });
      setSelectedProjectId("");
      setSelectedProject(null);
      await loadAll();
    } catch (e) {
      toast(translateApiError(e, t), { tone: "danger" });
    } finally {
      setBusyCompass(false);
    }
  };

  const handleRestoreProject = async (project: CompassProject) => {
    setBusyCompass(true);
    try {
      const restored = await restoreCompassProject(session, project.id);
      toast(t("compassHierarchy.restoredToast", { name: restored.displayName || project.displayName }), { tone: "success" });
      await loadAll();
      setCompassViewMode("active");
      setSelectedProjectId(restored.id);
    } catch (e) {
      toast(translateApiError(e, t), { tone: "danger" });
    } finally {
      setBusyCompass(false);
    }
  };

  const handleConfirmPermanentPurge = async () => {
    if (!purgeTargetProject) return;
    if (purgeJust.trim().length < 12) {
      setPurgeErr(t("compassHierarchy.justificationTooShort"));
      return;
    }
    setBusyCompass(true);
    setPurgeErr("");
    try {
      await purgeCompassProject(session, purgeTargetProject.id, purgeJust.trim());
      toast(t("compassHierarchy.purgedToast"), { tone: "success" });
      setPurgeTargetProject(null);
      setPurgeJust("");
      await loadAll();
    } catch (e) {
      setPurgeErr(translateApiError(e, t));
    } finally {
      setBusyCompass(false);
    }
  };

  const handleTrashResource = async (rowId: string) => {
    if (!selectedProjectId) return;
    setBusyCompass(true);
    try {
      await trashCompassResource(session, selectedProjectId, rowId);
      const proj = await getCompassProject(session, selectedProjectId);
      setSelectedProject(proj);
      setProjectResources(proj.resources ?? []);
      await loadAll();
    } catch (e) {
      toast(translateApiError(e, t), { tone: "danger" });
    } finally {
      setBusyCompass(false);
    }
  };

  const handleRestoreResource = async (res: CompassProjectResource) => {
    setBusyCompass(true);
    try {
      await restoreCompassResource(session, res.projectId, res.id);
      toast(t("compassHierarchy.resourceRestoredToast"), { tone: "success" });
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

  const handleDecideJIT = async (id: string, approve: boolean, explicitReason?: string) => {
    const reason = (explicitReason ?? "").trim();
    if (!approve) {
      const count = Array.from(reason).length;
      if (count === 0) {
        toast(isEn ? "Please enter a rejection reason." : "请填写驳回原因。", { tone: "danger" });
        return;
      }
      if (count > 500) {
        toast(isEn ? "Rejection reason cannot exceed 500 characters." : "驳回原因不能超过 500 字。", { tone: "danger" });
        return;
      }
    }
    try {
      await decideJITElevation(
        session,
        id,
        approve ? "APPROVE" : "REJECT",
        approve ? "Approved via Compliance Governance Center" : reason,
      );
      setRejectingJitId("");
      setJitRejectReason("");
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

  const handleSaveRetention = async () => {
    const days = Number(retentionDaysInput);
    if (!Number.isFinite(days) || days < 180) {
      toast(
        isEn
          ? "Retention period must be at least 180 days (6-month statutory compliance floor)"
          : "审计留存期不得低于 180 天（等保三级 6 个月法定下限）",
        { tone: "danger" },
      );
      return;
    }
    setRetentionBusy(true);
    try {
      const saved = await updateAuditRetentionPolicy(session, {
        retentionDays: Math.floor(days),
        readAuditMode: readAuditModeInput,
        archiveS3Prefix: archivePrefixInput.trim(),
        autoArchiveEnabled: autoArchiveEnabledInput,
        archiveCron: archiveCronInput.trim() || "30 2 * * *",
        pruneAfterArchive: pruneAfterArchiveInput,
      });
      setRetentionPolicy(saved);
      toast(
        isEn
          ? `Retention policy updated (${saved.retentionDays}d, mode=${saved.readAuditMode})`
          : `审计留存策略已更新（${saved.retentionDays} 天，读审计模式：${saved.readAuditMode}）`,
        { tone: "success" },
      );
      await loadAll();
    } catch (e) {
      toast(translateApiError(e, t), { tone: "danger" });
    } finally {
      setRetentionBusy(false);
    }
  };

  const formatArchiveBytes = (bytes: number): string => {
    if (!bytes || bytes <= 0) return "0 B";
    if (bytes < 1024) return `${bytes} B`;
    if (bytes < 1024 * 1024) return `${(bytes / 1024).toFixed(1)} KB`;
    return `${(bytes / (1024 * 1024)).toFixed(2)} MB`;
  };

  const handleRunColdArchive = async (opts: { dryRun: boolean; prune: boolean; justification?: string }) => {
    setArchiveBusy(true);
    try {
      const summary = await runAuditColdArchive(session, {
        dryRun: opts.dryRun,
        prune: opts.prune,
        justification: opts.justification,
      });
      setLastArchiveSummary(summary);
      setPruneArchiveModalOpen(false);
      setPruneArchiveJust("");
      toast(
        opts.dryRun
          ? t("auditArchive.toastDryRunDone")
          : opts.prune
            ? t("auditArchive.toastPruneDone")
            : t("auditArchive.toastBackupDone"),
        { tone: summary.failures > 0 ? "warning" : "success" },
      );
      if (!opts.dryRun) {
        await loadAll();
      }
    } catch (e) {
      toast(translateApiError(e, t), { tone: "danger" });
    } finally {
      setArchiveBusy(false);
    }
  };

  const handleDownloadArchiveArtifact = async (receiptId: string, kind: "parquet" | "manifest") => {
    try {
      const info = await getAuditArchiveDownloadUrl(session, receiptId, kind);
      toast(t("auditArchive.toastDownloadReady"), { tone: "info" });
      window.open(info.downloadUrl, "_blank", "noopener,noreferrer");
    } catch (e) {
      toast(translateApiError(e, t), { tone: "danger" });
    }
  };

  const handlePurgeAudits = async (dryRun: boolean) => {
    setPurgeBusy(true);
    try {
      const res = await purgeExpiredAudits(session, {
        dryRun,
        justification: dryRun ? undefined : "Scheduled compliance retention cleanup beyond statutory window",
      });
      setLastPurgeResult(res);
      toast(
        dryRun
          ? isEn
            ? `Dry-run complete: ${res.totalDeleted} expired rows eligible before ${res.cutoff.slice(0, 10)}`
            : `预检完成：${res.cutoff.slice(0, 10)} 之前共有 ${res.totalDeleted} 条超期记录可清理`
          : isEn
            ? `Purged ${res.totalDeleted} expired audit rows safely`
            : `已受控清理 ${res.totalDeleted} 条超期审计记录`,
        { tone: "info" },
      );
      if (!dryRun) await loadAll();
    } catch (e) {
      toast(translateApiError(e, t), { tone: "danger" });
    } finally {
      setPurgeBusy(false);
    }
  };

  const handleEraseObject = async () => {
    if (!eraseType.trim() || !erasePk.trim()) return;
    setEraseObjBusy(true);
    setEraseObjErr("");
    try {
      const receipt = await eraseOntologyObject(
        session,
        activeOntName,
        eraseType.trim(),
        erasePk.trim(),
        eraseJust,
        eraseSuppressResync,
      );
      setErasePk("");
      setEraseJust("");
      toast(
        isEn
          ? `Object physically erased (receipt ${receipt.id}, SHA-256 ${receipt.receiptSha256.slice(0, 12)}...)`
          : `对象已物理擦除（回执 ${receipt.id}，SHA-256: ${receipt.receiptSha256.slice(0, 12)}...）`,
        { tone: "success" },
      );
      await loadAll();
    } catch (e) {
      setEraseObjErr(translateApiError(e, t));
    } finally {
      setEraseObjBusy(false);
    }
  };

  const handleEraseUser = async () => {
    if (!eraseUserId.trim()) return;
    setEraseUserBusy(true);
    setEraseUserErr("");
    try {
      const receipt = await eraseIAMUser(session, eraseUserId.trim(), eraseUserJust);
      setEraseUserId("");
      setEraseUserJust("");
      toast(
        isEn
          ? `IAM user erased & anonymized (receipt ${receipt.id})`
          : `IAM 用户已脱敏擦除（回执 ${receipt.id}，历史审计链路保持完整）`,
        { tone: "success" },
      );
      await loadAll();
    } catch (e) {
      setEraseUserErr(translateApiError(e, t));
    } finally {
      setEraseUserBusy(false);
    }
  };

  const handleClearTombstone = async (tb: ErasedTombstone) => {
    try {
      await clearErasureTombstone(session, tb.ontology, tb.objectType, tb.pk);
      toast(
        isEn ? `Tombstone cleared: ${tb.objectType}/${tb.pk}` : `已解除防回灌墓碑：${tb.objectType}/${tb.pk}`,
        { tone: "info" },
      );
      await loadAll();
    } catch (e) {
      toast(translateApiError(e, t), { tone: "danger" });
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
      key: "purpose-breakglass",
      label: t("securityGovernance.tabPurposeBreakGlass"),
      icon: KeyRound,
    },
    {
      key: "four-eyes",
      label: t("securityGovernance.tabFourEyes"),
      icon: ShieldAlert,
    },
    {
      key: "what-if",
      label: t("securityGovernance.tabWhatIf"),
      icon: Sparkles,
    },
    {
      key: "access-debugger",
      label: t("securityGovernance.tabAccessDebugger"),
      icon: ShieldCheck,
    },
    {
      key: "read-audit",
      label: isEn ? "Read Audit & Retention" : "读操作审计与留存",
      icon: Eye,
      count: readAudits.length,
    },
    {
      key: "erasure",
      label: isEn ? "Data Erasure & Key Health" : "数据擦除与密钥健康",
      icon: Eraser,
      count: erasureReceipts.length,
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
    <div className="p-5 flex flex-col gap-4 max-w-[1520px] mx-auto w-full min-w-0" data-testid="compliance-governance-view">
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
          {/* TAB 1: COMPASS PROJECT SPACES (8-LEVEL FOLDER TREE, RUNTIME ENFORCEMENT & 30-DAY TRASH) */}
          {activeTab === "compass" && (
            <div className="flex flex-col gap-4">
              <div data-testid="compass-runtime-enforcement-banner">
                <Callout tone="info">
                  <div className="flex flex-wrap items-center justify-between gap-2">
                    <span className="inline-flex items-center gap-1.5 text-[12px]">
                      <ShieldCheck size={14} />
                      {t("compassHierarchy.runtimeEnforcementBanner")}
                    </span>
                    <div className="flex items-center gap-1.5 shrink-0">
                      <Button
                        size="xs"
                        variant={compassViewMode === "active" ? "primary" : "default"}
                        icon={<Folder size={12} />}
                        onClick={() => setCompassViewMode("active")}
                        data-testid="btn-compass-view-active"
                      >
                        {t("compassHierarchy.activeViewBtn")}
                      </Button>
                      <Button
                        size="xs"
                        variant={compassViewMode === "trash" ? "primary" : "default"}
                        icon={<Trash2 size={12} />}
                        onClick={() => setCompassViewMode("trash")}
                        data-testid="btn-compass-view-trash"
                      >
                        {t("compassHierarchy.trashViewBtn", { count: trashedProjects.length })}
                      </Button>
                    </div>
                  </div>
                </Callout>
              </div>

              {compassViewMode === "trash" ? (
                <Card data-testid="compass-trash-panel">
                  <CardHeader
                    title={t("compassHierarchy.trashViewBtn", { count: trashedProjects.length })}
                    action={
                      <Button size="xs" icon={<RefreshCw size={12} />} onClick={() => void loadAll()}>
                        {isEn ? "Refresh" : "刷新"}
                      </Button>
                    }
                  />
                  <CardBody className="flex flex-col gap-4">
                    {trashedProjects.length === 0 && trashedResources.length === 0 ? (
                      <EmptyState
                        icon={<Trash2 size={24} />}
                        title={t("compassHierarchy.trashEmptyTitle")}
                        description={t("compassHierarchy.trashEmptyDesc")}
                      />
                    ) : (
                      <>
                        {trashedProjects.length > 0 && (
                          <div className="flex flex-col gap-2" data-testid="compass-trashed-folders-list">
                            {trashedProjects.map((tp) => (
                              <div
                                key={tp.id}
                                data-testid={`compass-trashed-project-${tp.slug}`}
                                className="rounded-xl border p-3 flex flex-wrap items-center justify-between gap-3"
                                style={{ borderColor: "var(--border-subtle)", background: "var(--bg-subtle)" }}
                              >
                                <div className="flex flex-col gap-1 min-w-0">
                                  <div className="flex items-center gap-2 flex-wrap">
                                    <Folder size={14} style={{ color: "var(--text-muted)" }} />
                                    <span className="text-[13px] font-semibold" style={{ color: "var(--text-primary)" }}>
                                      {tp.displayName}
                                    </span>
                                    <Badge tone="neutral" mono>{tp.slug}</Badge>
                                    <Badge tone="amber" mono>
                                      {t("compassHierarchy.daysRemainingBadge", { days: tp.daysRemaining ?? 30 })}
                                    </Badge>
                                  </div>
                                  <div className="flex items-center gap-2 flex-wrap text-[11.5px]" style={{ color: "var(--text-muted)" }}>
                                    <span>{t("compassHierarchy.trashedByLabel")}: {tp.trashedBy || "—"}</span>
                                    {(tp.effectiveMarkings ?? []).map((m) => (
                                      <Badge key={m} tone="red" mono>{m}</Badge>
                                    ))}
                                  </div>
                                </div>
                                <div className="flex items-center gap-1.5 shrink-0">
                                  <Button
                                    size="xs"
                                    variant="primary"
                                    icon={<RotateCcw size={12} />}
                                    loading={busyCompass}
                                    onClick={() => void handleRestoreProject(tp)}
                                    data-testid={`btn-restore-compass-${tp.slug}`}
                                  >
                                    {t("compassHierarchy.restoreBtn")}
                                  </Button>
                                  <Button
                                    size="xs"
                                    variant="danger"
                                    icon={<Eraser size={12} />}
                                    disabled={busyCompass}
                                    onClick={() => {
                                      setPurgeTargetProject(tp);
                                      setPurgeJust("");
                                      setPurgeErr("");
                                    }}
                                    data-testid={`btn-purge-compass-${tp.slug}`}
                                  >
                                    {t("compassHierarchy.permanentPurgeBtn")}
                                  </Button>
                                </div>
                              </div>
                            ))}
                          </div>
                        )}
                        {trashedResources.length > 0 && (
                          <div className="flex flex-col gap-2">
                            <div className="text-[12px] font-semibold" style={{ color: "var(--text-primary)" }}>
                              {t("compassHierarchy.trashedResourcesTitle")} ({trashedResources.length})
                            </div>
                            <div className="overflow-x-auto">
                              <table className="console-table compact">
                                <thead>
                                  <tr>
                                    <th>{isEn ? "Kind" : "资源类型"}</th>
                                    <th>{isEn ? "Resource ID" : "资源标识"}</th>
                                    <th>{isEn ? "Name" : "名称"}</th>
                                    <th className="text-right">{isEn ? "Action" : "操作"}</th>
                                  </tr>
                                </thead>
                                <tbody>
                                  {trashedResources.map((tr) => (
                                    <tr key={tr.id}>
                                      <td><Badge tone="blue" mono>{tr.resourceKind}</Badge></td>
                                      <td className="font-mono text-[12px]">{tr.resourceId}</td>
                                      <td className="text-[12px]">{tr.displayName}</td>
                                      <td className="text-right">
                                        <Button
                                          size="xs"
                                          icon={<RotateCcw size={11} />}
                                          disabled={busyCompass}
                                          onClick={() => void handleRestoreResource(tr)}
                                        >
                                          {t("compassHierarchy.restoreResourceBtn")}
                                        </Button>
                                      </td>
                                    </tr>
                                  ))}
                                </tbody>
                              </table>
                            </div>
                          </div>
                        )}
                      </>
                    )}
                  </CardBody>
                </Card>
              ) : (
            <div className="grid grid-cols-1 lg:grid-cols-12 gap-4">
              <Card className="lg:col-span-5">
                <CardHeader
                  title={t("compassHierarchy.treeTitle")}
                  action={
                    <Button
                      size="xs"
                      variant="primary"
                      icon={<FolderPlus size={12} />}
                      onClick={() => openCreateFolderModal("")}
                      data-testid="btn-create-compass-project"
                    >
                      {t("compassHierarchy.newRootBtn")}
                    </Button>
                  }
                />
                <CardBody className="flex flex-col gap-2">
                  <div className="text-[11.5px]" style={{ color: "var(--text-muted)" }}>
                    {t("compassHierarchy.depthLimitHint")}
                  </div>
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
                    <div className="flex flex-col gap-1.5" data-testid="compass-folder-tree">
                      {(() => {
                        const renderNode = (p: CompassProject, visualLevel: number): ReactNode => {
                          const active = p.id === selectedProjectId;
                          const children = compassTree.childrenByParent.get(p.id) ?? [];
                          const hasChildren = children.length > 0;
                          const isCollapsed = Boolean(collapsedFolders[p.id]);
                          const depth = p.depth ?? visualLevel + 1;
                          const effClass = p.effectiveClassification || p.classification;
                          const ownMarkings = p.markings ?? [];
                          const inheritedMarkings = p.inheritedMarkings ?? [];
                          return (
                            <div key={p.id} className="flex flex-col gap-1.5">
                              <div
                                onClick={() => setSelectedProjectId(p.id)}
                                data-testid={`compass-project-${p.slug}`}
                                className="rounded-xl border p-2.5 cursor-pointer transition-all flex flex-col gap-1.5"
                                style={{
                                  marginLeft: `${Math.min(visualLevel, 7) * 16}px`,
                                  borderColor: active ? "var(--accent)" : "var(--border-subtle)",
                                  background: active ? "var(--accent-soft)" : "var(--bg-subtle)",
                                }}
                              >
                                <div className="flex items-center justify-between gap-1.5">
                                  <div className="flex items-center gap-1.5 min-w-0">
                                    {hasChildren ? (
                                      <button
                                        type="button"
                                        aria-label="Toggle folder"
                                        onClick={(e) => {
                                          e.stopPropagation();
                                          setCollapsedFolders((prev) => ({ ...prev, [p.id]: !prev[p.id] }));
                                        }}
                                        className="p-0.5 rounded bg-transparent border-0 cursor-pointer flex items-center"
                                        style={{ color: "var(--text-muted)" }}
                                      >
                                        {isCollapsed ? <ChevronRight size={13} /> : <ChevronDown size={13} />}
                                      </button>
                                    ) : (
                                      <span className="w-[17px] inline-block shrink-0" />
                                    )}
                                    <span style={{ color: active ? "var(--accent)" : "var(--text-muted)" }}>
                                      {hasChildren && !isCollapsed ? <FolderOpen size={14} /> : <Folder size={14} />}
                                    </span>
                                    <span className="text-[13px] font-semibold truncate" style={{ color: "var(--text-primary)" }}>
                                      {p.displayName}
                                    </span>
                                    <Badge tone="neutral" mono className="text-[10px] shrink-0">
                                      {t("compassHierarchy.depthBadge", { depth })}
                                    </Badge>
                                  </div>
                                  <div className="flex items-center gap-1 shrink-0">
                                    <Badge tone={classificationTone(effClass)} mono className="text-[10px]">
                                      {effClass}
                                    </Badge>
                                    {depth < 8 && (
                                      <button
                                        type="button"
                                        title={t("compassHierarchy.newSubfolderBtn")}
                                        data-testid={`btn-create-subfolder-${p.slug}`}
                                        onClick={(e) => {
                                          e.stopPropagation();
                                          openCreateFolderModal(p.id);
                                        }}
                                        className="p-1 rounded border bg-transparent cursor-pointer flex items-center"
                                        style={{ borderColor: "var(--border-subtle)", color: "var(--accent)" }}
                                      >
                                        <FolderPlus size={11} />
                                      </button>
                                    )}
                                  </div>
                                </div>

                                <div className="flex items-center gap-1.5 flex-wrap text-[11px] pl-5">
                                  <Badge tone="neutral" mono>
                                    {p.slug}
                                  </Badge>
                                  <Badge tone="blue" mono>
                                    {p.resourceCount ?? 0} {isEn ? "resources" : "项资源"}
                                  </Badge>
                                  {hasChildren && (
                                    <Badge tone="neutral" mono>
                                      {t("compassHierarchy.subfoldersCount", { count: children.length })}
                                    </Badge>
                                  )}
                                  {inheritedMarkings.map((m) => (
                                    <Badge key={`inh-${m}`} tone="blue" mono title={t("compassHierarchy.inheritedMarkingsLabel")}>
                                      ↑ {m}
                                    </Badge>
                                  ))}
                                  {ownMarkings.map((m) => (
                                    <Badge key={`own-${m}`} tone="amber" mono title={t("compassHierarchy.ownMarkingsLabel")}>
                                      CBAC:{m}
                                    </Badge>
                                  ))}
                                </div>
                                {p.description && (
                                  <p className="text-[11.5px] m-0 pl-5 line-clamp-1" style={{ color: "var(--text-muted)" }}>
                                    {p.description}
                                  </p>
                                )}
                              </div>
                              {hasChildren && !isCollapsed && children.map((ch) => renderNode(ch, visualLevel + 1))}
                            </div>
                          );
                        };
                        return compassTree.roots.map((root) => renderNode(root, 0));
                      })()}
                    </div>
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
                      <div className="flex items-center gap-1.5">
                        {(selectedProject.depth ?? 1) < 8 && (
                          <Button
                            size="xs"
                            icon={<FolderPlus size={12} />}
                            onClick={() => openCreateFolderModal(selectedProject.id)}
                            data-testid="btn-selected-add-subfolder"
                          >
                            {t("compassHierarchy.newSubfolderBtn")}
                          </Button>
                        )}
                        <Button
                          size="xs"
                          icon={<Pencil size={12} />}
                          onClick={() => openEditFolderModal(selectedProject)}
                          data-testid="btn-edit-compass-project"
                        >
                          {t("compassHierarchy.editFolderBtn")}
                        </Button>
                        <Button
                          size="xs"
                          variant="ghost"
                          icon={<Trash2 size={12} />}
                          onClick={() => void handleTrashProject(selectedProject.id)}
                          disabled={busyCompass}
                          data-testid="btn-trash-compass-project"
                        >
                          {t("compassHierarchy.moveToTrashBtn")}
                        </Button>
                      </div>
                    ) : undefined
                  }
                />
                <CardBody className="flex flex-col gap-4">
                  {!selectedProject ? (
                    <EmptyState title={isEn ? "Select or create a project space" : "请在左侧选择或新建一个项目空间"} />
                  ) : (
                    <>
                      {/* Hierarchy Path & Monotonic CBAC Markings Inheritance Card */}
                      <div
                        data-testid="compass-inheritance-summary"
                        className="rounded-xl border p-3 flex flex-col gap-2"
                        style={{ borderColor: "var(--border-subtle)", background: "var(--bg-surface-muted)" }}
                      >
                        <div className="flex flex-wrap items-center justify-between gap-2">
                          <div className="flex items-center gap-1.5 flex-wrap text-[12px]">
                            <span className="font-semibold" style={{ color: "var(--text-muted)" }}>
                              {t("compassHierarchy.pathLabel")}:
                            </span>
                            <span className="font-mono font-semibold" style={{ color: "var(--text-primary)" }}>
                              {(selectedProject.pathSlugs && selectedProject.pathSlugs.length > 0
                                ? selectedProject.pathSlugs
                                : [selectedProject.slug]
                              ).join(" / ")}
                            </span>
                            <Badge tone="neutral" mono>
                              {t("compassHierarchy.depthBadge", { depth: selectedProject.depth ?? 1 })}
                            </Badge>
                          </div>
                          <div className="flex items-center gap-1.5 text-[11.5px]">
                            <span style={{ color: "var(--text-muted)" }}>{t("compassHierarchy.effectiveClassLabel")}:</span>
                            <Badge tone={classificationTone(selectedProject.effectiveClassification || selectedProject.classification)} mono>
                              {selectedProject.effectiveClassification || selectedProject.classification}
                            </Badge>
                          </div>
                        </div>

                        <div className="grid grid-cols-1 md:grid-cols-3 gap-2 pt-1 text-[11.5px]">
                          <div className="rounded-lg border p-2" style={{ borderColor: "var(--border-subtle)", background: "var(--bg-surface)" }}>
                            <div className="text-[10.5px] font-semibold mb-1" style={{ color: "var(--text-muted)" }}>
                              {t("compassHierarchy.ownMarkingsLabel")}
                            </div>
                            <div className="flex flex-wrap gap-1">
                              {(selectedProject.markings ?? []).length === 0 ? (
                                <span style={{ color: "var(--text-faint)" }}>{t("compassHierarchy.noMarkingsLabel")}</span>
                              ) : (
                                (selectedProject.markings ?? []).map((m) => (
                                  <Badge key={m} tone="amber" mono>
                                    CBAC:{m}
                                  </Badge>
                                ))
                              )}
                            </div>
                          </div>

                          <div className="rounded-lg border p-2" style={{ borderColor: "var(--border-subtle)", background: "var(--bg-surface)" }}>
                            <div className="text-[10.5px] font-semibold mb-1" style={{ color: "var(--text-muted)" }}>
                              {t("compassHierarchy.inheritedMarkingsLabel")}
                            </div>
                            <div className="flex flex-wrap gap-1" data-testid="compass-inherited-markings">
                              {(selectedProject.inheritedMarkings ?? []).length === 0 ? (
                                <span style={{ color: "var(--text-faint)" }}>{t("compassHierarchy.noMarkingsLabel")}</span>
                              ) : (
                                (selectedProject.inheritedMarkings ?? []).map((m) => (
                                  <Badge key={m} tone="blue" mono>
                                    ↑ {m}
                                  </Badge>
                                ))
                              )}
                            </div>
                          </div>

                          <div className="rounded-lg border p-2" style={{ borderColor: "var(--border-subtle)", background: "var(--bg-surface)" }}>
                            <div className="text-[10.5px] font-semibold mb-1" style={{ color: "var(--text-muted)" }}>
                              {t("compassHierarchy.effectiveMarkingsLabel")}
                            </div>
                            <div className="flex flex-wrap gap-1" data-testid="compass-effective-markings">
                              {(selectedProject.effectiveMarkings ?? selectedProject.markings ?? []).length === 0 ? (
                                <span style={{ color: "var(--text-faint)" }}>{t("compassHierarchy.noMarkingsLabel")}</span>
                              ) : (
                                (selectedProject.effectiveMarkings ?? selectedProject.markings ?? []).map((m) => (
                                  <Badge key={m} tone="red" mono>
                                    {m}
                                  </Badge>
                                ))
                              )}
                            </div>
                          </div>
                        </div>

                        <div className="text-[11px]" style={{ color: "var(--text-muted)" }}>
                          {t("compassHierarchy.monotonicHint")}
                        </div>
                      </div>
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
                                    <div className="flex items-center justify-end gap-1">
                                      <Button
                                        size="xs"
                                        variant="ghost"
                                        title={t("compassHierarchy.moveToTrashBtn")}
                                        icon={<Trash2 size={11} />}
                                        onClick={() => void handleTrashResource(r.id)}
                                        disabled={busyCompass}
                                      />
                                      <Button
                                        size="xs"
                                        variant="ghost"
                                        title={isEn ? "Unmount" : "解除挂载"}
                                        icon={<XCircle size={11} />}
                                        onClick={() => void handleUnmountResource(r.id)}
                                        disabled={busyCompass}
                                      />
                                    </div>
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
                                {rejectingJitId === el.id ? (
                                  <div className="inline-flex items-center gap-1">
                                    <Input
                                      value={jitRejectReason}
                                      onChange={(e) => setJitRejectReason(e.target.value)}
                                      placeholder={isEn ? "Rejection reason (1–500 chars)" : "填写驳回原因（1–500 字）"}
                                      className="h-7 w-[170px] text-[11.5px]"
                                    />
                                    <Button
                                      size="xs"
                                      variant="danger"
                                      onClick={() => void handleDecideJIT(el.id, false, jitRejectReason)}
                                    >
                                      {isEn ? "Reject" : "确认驳回"}
                                    </Button>
                                    <Button
                                      size="xs"
                                      variant="ghost"
                                      onClick={() => {
                                        setRejectingJitId("");
                                        setJitRejectReason("");
                                      }}
                                    >
                                      ×
                                    </Button>
                                  </div>
                                ) : (
                                  <Button
                                    size="xs"
                                    variant="ghost"
                                    icon={<XCircle size={11} />}
                                    onClick={() => {
                                      setRejectingJitId(el.id);
                                      setJitRejectReason("");
                                    }}
                                  >
                                    {isEn ? "Reject" : "驳回"}
                                  </Button>
                                )}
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
                      ? "Every export enforces the COMPLIANCE_EXPORT Checkpoint gate (HTTP 428 if justification is missing), logs an immutable SHA-256 chain entry, and packages 6 tamper-evident files: iam_audit_log.jsonl, checkpoint_events.jsonl, jit_elevations.jsonl, secret_audit.jsonl, read_audit_log.jsonl, and manifest.json."
                      : "每次导出均受 COMPLIANCE_EXPORT 事由门禁强约束（未填事由将返回 HTTP 428 阻断），自动写入 SHA-256 防篡改审计链，并打包输出 6 份带导出人/组织/时间戳数字水印的证据文件：iam_audit_log.jsonl、checkpoint_events.jsonl、jit_elevations.jsonl、secret_audit.jsonl、read_audit_log.jsonl 与 manifest.json。"}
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

          {/* TAB: READ-ACCESS AUDIT, CRYPTO BASELINE, 4-LEDGER INTEGRITY & >=180-DAY RETENTION */}
          {activeTab === "read-audit" && (
            <div className="flex flex-col gap-4 min-w-0" data-testid="compliance-read-audit-tab">
              {/* Dual-Mode Cryptographic Profile Baseline & Envelope KMS/HSM Status */}
              <CryptoBaselineCard baseline={cryptoBaseline} onRefresh={() => void loadAll()} />

              {/* Real-Time Audit SIEM Streaming Sinks (RFC 5424 Syslog TLS / HMAC-SHA256 & SM3 Webhook) */}
              <AuditSiemPanel session={session} />

              {/* 4-Ledger Integrity Strip */}
              <Card>
                <CardHeader
                  title={
                    isEn
                      ? "4-Ledger Hash-Chain Tamper-Evidence Verification (SHA-256 / SM3)"
                      : "4 张等保合规账本哈希链核验（SHA-256 / SM3）"
                  }
                  subtitle={
                    isEn
                      ? "PostgreSQL BEFORE UPDATE/DELETE triggers reject direct tampering across all compliance ledgers"
                      : "PostgreSQL 行级 BEFORE UPDATE/DELETE 触发器阻断一切绕过接口的篡改或提前删除"
                  }
                  action={
                    <div className="flex items-center gap-2">
                      <Badge tone={integrityReport?.allChainsValid !== false ? "green" : "red"} data-testid="all-chains-status-badge">
                        {integrityReport?.allChainsValid !== false ? (
                          <>
                            <ShieldCheck size={12} /> {isEn ? "All 4 Chains Intact" : "全部 4 条哈希链完整"}
                          </>
                        ) : (
                          <>
                            <ShieldAlert size={12} /> {isEn ? "Chain Anomaly" : "检测到链校验异常"}
                          </>
                        )}
                      </Badge>
                      <Button size="sm" icon={<RefreshCw size={12} />} onClick={() => void loadAll()}>
                        {isEn ? "Re-verify" : "重新核验"}
                      </Button>
                    </div>
                  }
                />
                <CardBody>
                  <div className="grid grid-cols-1 sm:grid-cols-2 lg:grid-cols-4 gap-3">
                    {(integrityReport?.ledgers ?? [
                      { table: "iam.audit_log", totalRows: 0, hashedRows: 0, chainVerified: true },
                      { table: "oms.secret_audit", totalRows: 0, hashedRows: 0, chainVerified: true },
                      { table: "iam.checkpoint_event", totalRows: 0, hashedRows: 0, chainVerified: true },
                      { table: "audit.read_log", totalRows: readAudits.length, hashedRows: readAudits.length, chainVerified: readChainVerified },
                    ]).map((lg) => (
                      <div
                        key={lg.table}
                        className="rounded-lg border p-3 flex flex-col gap-1.5"
                        style={{ borderColor: "var(--border-subtle)", background: "var(--bg-subtle)" }}
                      >
                        <div className="flex items-center justify-between gap-2">
                          <span className="font-mono text-[12px] font-semibold">{lg.table}</span>
                          <Badge tone={lg.chainVerified ? "green" : "red"}>
                            {lg.chainVerified ? (isEn ? "VALID" : "完整") : (isEn ? "TAMPERED" : "异常")}
                          </Badge>
                        </div>
                        <div className="text-[11.5px] font-mono-num" style={{ color: "var(--text-muted)" }}>
                          {isEn ? "Rows" : "记录数"}: {lg.totalRows} · {isEn ? "Chained" : "已上链"}: {lg.hashedRows}
                        </div>
                        {lg.latestHash && (
                          <div className="text-[10.5px] font-mono truncate" style={{ color: "var(--text-muted)" }}>
                            HEAD: {lg.latestHash.slice(0, 16)}…
                          </div>
                        )}
                      </div>
                    ))}
                  </div>
                </CardBody>
              </Card>

              {/* >=180-Day Retention Policy & Controlled Purge */}
              <div className="grid grid-cols-1 xl:grid-cols-12 gap-4 min-w-0">
                <Card className="xl:col-span-7 min-w-0 overflow-hidden">
                  <CardHeader
                    title={isEn ? "Audit Retention Policy (≥ 180-Day Statutory Floor)" : "审计留存策略与读审计模式（法定 ≥180 天下限）"}
                    subtitle={
                      retentionPolicy?.updatedBy
                        ? `${isEn ? "Last updated by" : "最近更新"}: ${retentionPolicy.updatedBy}`
                        : undefined
                    }
                    action={
                      <Badge tone={archiveStorageReady ? "green" : "amber"} data-testid="archive-storage-badge">
                        {archiveStorageReady ? t("auditArchive.storageReady") : t("auditArchive.storageNotReady")}
                      </Badge>
                    }
                  />
                  <CardBody className="flex flex-col gap-3">
                    <div className="grid grid-cols-1 sm:grid-cols-3 gap-3">
                      <div>
                        <FieldLabel required>{isEn ? "Retention Days (min 180)" : "留存天数（≥180 天）"}</FieldLabel>
                        <Input
                          className="w-full font-mono"
                          type="number"
                          min={180}
                          value={retentionDaysInput}
                          onChange={(e) => setRetentionDaysInput(e.target.value)}
                          data-testid="input-retention-days"
                        />
                      </div>
                      <div>
                        <FieldLabel required>{isEn ? "Read Audit Strictness" : "读操作审计模式"}</FieldLabel>
                        <Select
                          className="w-full"
                          value={readAuditModeInput}
                          onChange={(e) => setReadAuditModeInput(e.target.value)}
                          data-testid="select-read-audit-mode"
                        >
                          <option value="sensitive">
                            {isEn ? "sensitive (Sensitive fail-closed)" : "sensitive（敏感数据同步 fail-closed）"}
                          </option>
                          <option value="all_sync">
                            {isEn ? "all_sync (All reads fail-closed)" : "all_sync（全量读操作同步 fail-closed）"}
                          </option>
                        </Select>
                      </div>
                      <div>
                        <FieldLabel>{t("auditArchive.prefixLabel")}</FieldLabel>
                        <Input
                          className="w-full font-mono"
                          value={archivePrefixInput}
                          onChange={(e) => setArchivePrefixInput(e.target.value)}
                          placeholder={t("auditArchive.prefixPlaceholder")}
                          data-testid="input-archive-prefix"
                        />
                      </div>
                    </div>

                    {/* Automatic Cold-Archive Scheduling Controls */}
                    <div
                      className="rounded-lg border p-3 flex flex-col gap-2.5"
                      style={{ borderColor: "var(--border-subtle)", background: "var(--bg-subtle)" }}
                      data-testid="cold-archive-policy-box"
                    >
                      <div className="text-[12px] font-semibold">{t("auditArchive.sectionTitle")}</div>
                      <div className="grid grid-cols-1 sm:grid-cols-3 gap-3 items-center">
                        <div className="flex flex-col gap-1">
                          <Switch
                            checked={autoArchiveEnabledInput}
                            onChange={setAutoArchiveEnabledInput}
                            label={t("auditArchive.autoArchiveLabel")}
                          />
                          <span className="text-[11px]" style={{ color: "var(--text-muted)" }}>
                            {t("auditArchive.autoArchiveHint")}
                          </span>
                        </div>
                        <div>
                          <FieldLabel>{t("auditArchive.cronLabel")}</FieldLabel>
                          <Input
                            className="w-full font-mono"
                            value={archiveCronInput}
                            onChange={(e) => setArchiveCronInput(e.target.value)}
                            placeholder={t("auditArchive.cronPlaceholder")}
                            data-testid="input-archive-cron"
                          />
                        </div>
                        <div className="flex flex-col gap-1">
                          <Switch
                            checked={pruneAfterArchiveInput}
                            onChange={setPruneAfterArchiveInput}
                            label={t("auditArchive.pruneAfterLabel")}
                          />
                          <span className="text-[11px]" style={{ color: "var(--text-muted)" }}>
                            {t("auditArchive.pruneAfterHint")}
                          </span>
                        </div>
                      </div>
                      <div className="flex flex-wrap items-center gap-2 pt-1">
                        <Button
                          size="xs"
                          icon={<FileArchive size={12} />}
                          onClick={() => void handleRunColdArchive({ dryRun: true, prune: false })}
                          loading={archiveBusy}
                          data-testid="btn-archive-dryrun"
                        >
                          {t("auditArchive.btnDryRun")}
                        </Button>
                        <Button
                          size="xs"
                          variant="primary"
                          icon={<FileArchive size={12} />}
                          onClick={() => void handleRunColdArchive({ dryRun: false, prune: false })}
                          loading={archiveBusy}
                          data-testid="btn-archive-backup-now"
                        >
                          {t("auditArchive.btnBackupOnly")}
                        </Button>
                        <Button
                          size="xs"
                          variant="danger"
                          icon={<Trash2 size={12} />}
                          onClick={() => setPruneArchiveModalOpen(true)}
                          loading={archiveBusy}
                          data-testid="btn-archive-prune-now"
                        >
                          {t("auditArchive.btnArchivePrune")}
                        </Button>
                      </div>
                    </div>

                    <div className="flex flex-wrap items-center justify-between gap-2 pt-1">
                      <div className="flex items-center gap-2">
                        <Button size="sm" onClick={() => void handlePurgeAudits(true)} loading={purgeBusy}>
                          {isEn ? "Dry-Run Expired Purge" : "预检超期可清理行数"}
                        </Button>
                        <Button size="sm" variant="danger" onClick={() => void handlePurgeAudits(false)} loading={purgeBusy}>
                          {isEn ? "Purge Expired (>Retention)" : "受控清理超期日志"}
                        </Button>
                      </div>
                      <Button size="sm" variant="primary" onClick={() => void handleSaveRetention()} loading={retentionBusy} data-testid="btn-save-retention">
                        {isEn ? "Save Policy" : "保存留存策略"}
                      </Button>
                    </div>
                    {lastArchiveSummary && (
                      <div data-testid="archive-run-summary">
                        <Callout tone={lastArchiveSummary.failures > 0 ? "warning" : "info"}>
                          {lastArchiveSummary.dryRun
                            ? t("auditArchive.runSummaryDryRun", {
                                beforeDate: lastArchiveSummary.beforeDate,
                                cutoff: lastArchiveSummary.pruneCutoffDate,
                                tables: lastArchiveSummary.tables.length,
                              })
                            : t("auditArchive.runSummaryExecuted", {
                                rows: lastArchiveSummary.totalArchivedRows,
                                bytes: formatArchiveBytes(lastArchiveSummary.totalArchivedBytes),
                                pruned: lastArchiveSummary.totalPrunedRows,
                                failures: lastArchiveSummary.failures,
                              })}
                        </Callout>
                      </div>
                    )}
                    {lastPurgeResult && (
                      <Callout tone="info">
                        {isEn
                          ? `${lastPurgeResult.dryRun ? "[DRY-RUN]" : "[EXECUTED]"} Cutoff ${lastPurgeResult.cutoff.slice(0, 10)} (${lastPurgeResult.retentionDays}d) — Total: ${lastPurgeResult.totalDeleted} rows`
                          : `${lastPurgeResult.dryRun ? "【预检结果】" : "【执行结果】"}清理截止日 ${lastPurgeResult.cutoff.slice(0, 10)}（留存 ${lastPurgeResult.retentionDays} 天）— 合计 ${lastPurgeResult.totalDeleted} 条`}
                      </Callout>
                    )}
                  </CardBody>
                </Card>

                <Card className="xl:col-span-5 min-w-0 overflow-hidden">
                  <CardHeader title={isEn ? "Read Audit Filters" : "读操作审计检索筛选"} />
                  <CardBody className="grid grid-cols-2 gap-2.5">
                    <div>
                      <FieldLabel>{isEn ? "Actor" : "操作人"}</FieldLabel>
                      <Input
                        className="w-full font-mono"
                        value={readActorFilter}
                        onChange={(e) => setReadActorFilter(e.target.value)}
                        placeholder="alice"
                      />
                    </div>
                    <div>
                      <FieldLabel>{isEn ? "Object Type" : "对象类型"}</FieldLabel>
                      <Input
                        className="w-full font-mono"
                        value={readTypeFilter}
                        onChange={(e) => setReadTypeFilter(e.target.value)}
                        placeholder="WorkOrder"
                      />
                    </div>
                    <div>
                      <FieldLabel>{isEn ? "Operation" : "读操作类型"}</FieldLabel>
                      <Select className="w-full" value={readOpFilter} onChange={(e) => setReadOpFilter(e.target.value)}>
                        <option value="">{isEn ? "All" : "全部"}</option>
                        <option value="GET">GET</option>
                        <option value="SEARCH">SEARCH</option>
                        <option value="AGGREGATE">AGGREGATE</option>
                        <option value="OBJECT_SET">OBJECT_SET</option>
                        <option value="HISTORY">HISTORY</option>
                        <option value="ATTACHMENT_DOWNLOAD">ATTACHMENT_DOWNLOAD</option>
                        <option value="MEDIA_DOWNLOAD">MEDIA_DOWNLOAD</option>
                      </Select>
                    </div>
                    <div>
                      <FieldLabel>{isEn ? "Outcome" : "访问结果"}</FieldLabel>
                      <Select className="w-full" value={readOutcomeFilter} onChange={(e) => setReadOutcomeFilter(e.target.value)}>
                        <option value="">{isEn ? "All" : "全部"}</option>
                        <option value="ALLOWED">ALLOWED</option>
                        <option value="DENIED">DENIED</option>
                      </Select>
                    </div>
                  </CardBody>
                </Card>
              </div>

              {/* Audit Cold-Archive Receipts Ledger */}
              <Card className="min-w-0 overflow-hidden" data-testid="cold-archive-receipts-card">
                <CardHeader
                  title={t("auditArchive.receiptsTitle")}
                  subtitle={t("auditArchive.receiptsSubtitle")}
                  action={
                    <div className="flex items-center gap-2 flex-wrap">
                      <Select
                        className="w-[190px]"
                        value={archiveTableFilter}
                        onChange={(e) => setArchiveTableFilter(e.target.value)}
                      >
                        <option value="">{t("auditArchive.filterAllTables")}</option>
                        <option value="iam.audit_log">{t("auditArchive.tableIamAudit")}</option>
                        <option value="oms.secret_audit">{t("auditArchive.tableSecretAudit")}</option>
                        <option value="iam.checkpoint_event">{t("auditArchive.tableCheckpoint")}</option>
                        <option value="audit.read_log">{t("auditArchive.tableReadAudit")}</option>
                      </Select>
                      <Select
                        className="w-[130px]"
                        value={archiveStatusFilter}
                        onChange={(e) => setArchiveStatusFilter(e.target.value)}
                      >
                        <option value="">{t("auditArchive.filterAllStatuses")}</option>
                        <option value="ARCHIVED">{t("auditArchive.statusArchived")}</option>
                        <option value="PRUNED">{t("auditArchive.statusPruned")}</option>
                        <option value="FAILED">{t("auditArchive.statusFailed")}</option>
                      </Select>
                    </div>
                  }
                />
                <CardBody className="p-0 overflow-x-auto">
                  {archiveReceipts.length === 0 ? (
                    <div className="p-6">
                      <EmptyState title={t("auditArchive.emptyTitle")} description={t("auditArchive.emptyDesc")} />
                    </div>
                  ) : (
                    <table className="w-full text-left border-collapse text-[12px]" data-testid="archive-receipts-table">
                      <thead>
                        <tr className="border-b" style={{ borderColor: "var(--border-subtle)", color: "var(--text-muted)" }}>
                          <th className="py-2 px-3">{t("auditArchive.colDate")}</th>
                          <th className="py-2 px-3">{t("auditArchive.colTable")}</th>
                          <th className="py-2 px-3">{t("auditArchive.colRowsBytes")}</th>
                          <th className="py-2 px-3">{t("auditArchive.colIntegrity")}</th>
                          <th className="py-2 px-3">{t("auditArchive.colStatus")}</th>
                          <th className="py-2 px-3">{t("auditArchive.colTrigger")}</th>
                          <th className="py-2 px-3 text-right">{t("auditArchive.colDownload")}</th>
                        </tr>
                      </thead>
                      <tbody>
                        {archiveReceipts.map((rec) => (
                          <tr key={rec.id} className="border-b" style={{ borderColor: "var(--border-subtle)" }}>
                            <td className="py-2 px-3 font-mono whitespace-nowrap">{rec.archiveDate}</td>
                            <td className="py-2 px-3 font-mono">{rec.tableName}</td>
                            <td className="py-2 px-3 font-mono-num whitespace-nowrap">
                              {rec.rowCount} / {formatArchiveBytes(rec.byteSize)}
                            </td>
                            <td className="py-2 px-3">
                              <div className="flex items-center gap-1.5">
                                <Badge tone={rec.chainVerified ? "green" : "red"}>
                                  {rec.chainVerified ? t("auditArchive.chainValid") : t("auditArchive.chainBroken")}
                                </Badge>
                                {rec.parquetSha256 && (
                                  <span className="font-mono text-[10.5px]" style={{ color: "var(--text-muted)" }}>
                                    {rec.parquetSha256.slice(0, 12)}…
                                  </span>
                                )}
                              </div>
                            </td>
                            <td className="py-2 px-3">
                              <Badge
                                tone={
                                  rec.status === "PRUNED" ? "blue" : rec.status === "ARCHIVED" ? "green" : "red"
                                }
                              >
                                {rec.status === "PRUNED"
                                  ? t("auditArchive.statusPruned")
                                  : rec.status === "ARCHIVED"
                                    ? t("auditArchive.statusArchived")
                                    : t("auditArchive.statusFailed")}
                              </Badge>
                            </td>
                            <td className="py-2 px-3 font-mono text-[11px]">{rec.triggeredBy || "-"}</td>
                            <td className="py-2 px-3 text-right whitespace-nowrap">
                              {rec.status !== "FAILED" && (
                                <div className="inline-flex items-center gap-1.5">
                                  <Button
                                    size="xs"
                                    icon={<Download size={11} />}
                                    onClick={() => void handleDownloadArchiveArtifact(rec.id, "parquet")}
                                    data-testid={`btn-dl-parquet-${rec.id}`}
                                  >
                                    {t("auditArchive.btnParquet")}
                                  </Button>
                                  <Button
                                    size="xs"
                                    icon={<Download size={11} />}
                                    onClick={() => void handleDownloadArchiveArtifact(rec.id, "manifest")}
                                    data-testid={`btn-dl-manifest-${rec.id}`}
                                  >
                                    {t("auditArchive.btnManifest")}
                                  </Button>
                                </div>
                              )}
                            </td>
                          </tr>
                        ))}
                      </tbody>
                    </table>
                  )}
                </CardBody>
              </Card>

              <Modal
                open={pruneArchiveModalOpen}
                onClose={() => setPruneArchiveModalOpen(false)}
                title={t("auditArchive.btnArchivePrune")}
                footer={
                  <div className="flex justify-end gap-2">
                    <Button onClick={() => setPruneArchiveModalOpen(false)}>{t("common.cancel")}</Button>
                    <Button
                      variant="danger"
                      loading={archiveBusy}
                      disabled={pruneArchiveJust.trim().length < 6}
                      onClick={() =>
                        void handleRunColdArchive({
                          dryRun: false,
                          prune: true,
                          justification: pruneArchiveJust.trim(),
                        })
                      }
                    >
                      {t("auditArchive.btnArchivePrune")}
                    </Button>
                  </div>
                }
              >
                <div className="flex flex-col gap-3">
                  <FieldLabel required>{t("auditArchive.pruneJustificationPrompt")}</FieldLabel>
                  <Textarea
                    rows={3}
                    className="w-full"
                    value={pruneArchiveJust}
                    onChange={(e) => setPruneArchiveJust(e.target.value)}
                    placeholder={t("auditArchive.pruneJustificationPlaceholder")}
                  />
                </div>
              </Modal>

              {/* Read Audit Table */}
              <Card className="min-w-0 overflow-hidden">
                <CardHeader
                  title={isEn ? "Read-Access Audit Ledger (audit.read_log)" : "敏感与全渠道读操作审计账本（audit.read_log）"}
                  action={
                    <Badge tone={readChainVerified ? "green" : "red"}>
                      {readChainVerified ? (isEn ? "SHA-256 Chain OK" : "哈希链校验通过") : (isEn ? "Chain Broken" : "哈希链异常")}
                    </Badge>
                  }
                />
                <CardBody className="p-0 overflow-x-auto">
                  {readAudits.length === 0 ? (
                    <div className="p-6">
                      <EmptyState
                        title={isEn ? "No read-access audit records yet" : "暂无读操作审计记录"}
                        description={
                          isEn
                            ? "Reads via REST, GraphQL, MCP, and Workbench automatically append tamper-evident SHA-256 records here."
                            : "通过 REST、GraphQL、MCP 或 Workbench 执行对象查询、历史溯源、附件/媒体下载时将自动上链记账。"
                        }
                      />
                    </div>
                  ) : (
                    <table className="w-full text-left border-collapse text-[12px]">
                      <thead>
                        <tr className="border-b" style={{ borderColor: "var(--border-subtle)", color: "var(--text-muted)" }}>
                          <th className="py-2 px-3">{isEn ? "Time" : "时间"}</th>
                          <th className="py-2 px-3">{isEn ? "Actor / Channel" : "主体 / 渠道"}</th>
                          <th className="py-2 px-3">{isEn ? "Operation" : "操作"}</th>
                          <th className="py-2 px-3">{isEn ? "Target" : "目标对象"}</th>
                          <th className="py-2 px-3">{isEn ? "Sensitivity / Markings" : "密级 / 标记"}</th>
                          <th className="py-2 px-3">{isEn ? "Rows / Outcome" : "返回行数 / 结果"}</th>
                          <th className="py-2 px-3">SHA-256</th>
                        </tr>
                      </thead>
                      <tbody>
                        {readAudits.map((ev) => (
                          <tr key={ev.id} className="border-b" style={{ borderColor: "var(--border-subtle)" }}>
                            <td className="py-2 px-3 font-mono text-[11px] whitespace-nowrap">
                              {new Date(ev.recordedAt).toLocaleString()}
                            </td>
                            <td className="py-2 px-3">
                              <span className="font-mono font-medium">{ev.actor || "-"}</span>{" "}
                              <Badge tone="blue" mono>
                                {ev.channel}
                              </Badge>
                            </td>
                            <td className="py-2 px-3 font-mono">{ev.operation}</td>
                            <td className="py-2 px-3 font-mono">
                              {ev.ontology ? `${ev.ontology}/` : ""}
                              {ev.objectType || "-"}
                              {ev.objectPk ? `/${ev.objectPk}` : ""}
                            </td>
                            <td className="py-2 px-3">
                              <div className="flex flex-wrap gap-1">
                                {ev.sensitivity && <Badge tone={classificationTone(ev.sensitivity)}>{ev.sensitivity}</Badge>}
                                {(ev.markings ?? []).map((m) => (
                                  <Badge key={m} tone="amber" mono>
                                    {m}
                                  </Badge>
                                ))}
                              </div>
                            </td>
                            <td className="py-2 px-3 whitespace-nowrap">
                              <span className="font-mono-num mr-1.5">{ev.returnedCount}</span>
                              <Badge tone={ev.outcome === "DENIED" ? "red" : "green"}>{ev.outcome}</Badge>
                            </td>
                            <td className="py-2 px-3 font-mono text-[11px]" style={{ color: "var(--text-muted)" }}>
                              {ev.entryHash.slice(0, 12)}…
                            </td>
                          </tr>
                        ))}
                      </tbody>
                    </table>
                  )}
                </CardBody>
              </Card>
            </div>
          )}

          {/* TAB: PHYSICAL DATA ERASURE, ANTI-RESYNC TOMBSTONES & MASTER KEY ROTATION */}
          {activeTab === "erasure" && (
            <div className="flex flex-col gap-4" data-testid="compliance-erasure-tab">
              <div className="grid grid-cols-1 lg:grid-cols-12 gap-4">
                {/* Object Physical Erasure */}
                <Card className="lg:col-span-6">
                  <CardHeader
                    title={isEn ? "Physical Object Erasure (DATA_ERASURE Gate)" : "对象物理彻底擦除（DATA_ERASURE 门禁）"}
                    subtitle={
                      isEn
                        ? "Hard-deletes obj.*, links, history, S3 attachments, media, search, OpenFGA & scrubs edit/outbox payloads"
                        : "级联硬删对象、链接、历史快照、S3 附件、媒体、搜索与 OpenFGA 权限，并脱敏编辑/出箱日志"
                    }
                  />
                  <CardBody className="flex flex-col gap-3">
                    {eraseObjErr && <Callout tone="danger">{eraseObjErr}</Callout>}
                    <div className="grid grid-cols-1 sm:grid-cols-3 gap-2.5">
                      <div>
                        <FieldLabel required>{isEn ? "Ontology" : "本体域"}</FieldLabel>
                        <Input
                          className="w-full font-mono"
                          value={eraseOnt}
                          onChange={(e) => setEraseOnt(e.target.value)}
                          placeholder="mro"
                        />
                      </div>
                      <div>
                        <FieldLabel required>{isEn ? "Object Type" : "对象类型"}</FieldLabel>
                        <Input
                          className="w-full font-mono"
                          value={eraseType}
                          onChange={(e) => setEraseType(e.target.value)}
                          placeholder="WorkOrder"
                        />
                      </div>
                      <div>
                        <FieldLabel required>{isEn ? "Primary Key" : "对象主键"}</FieldLabel>
                        <Input
                          className="w-full font-mono"
                          value={erasePk}
                          onChange={(e) => setErasePk(e.target.value)}
                          placeholder="WO-9999"
                          data-testid="input-erase-object-pk"
                        />
                      </div>
                    </div>
                    <div>
                      <FieldLabel required>{isEn ? "Mandatory Justification (min 12 chars)" : "强制擦除事由（至少 12 字，触发 428 门禁）"}</FieldLabel>
                      <Textarea
                        className="w-full"
                        rows={2}
                        value={eraseJust}
                        onChange={(e) => setEraseJust(e.target.value)}
                        placeholder={isEn ? "Data subject deletion request ticket #DSR-2026-001..." : "例：依据个人信息保护法工单 #DSR-2026-001 执行不可逆物理擦除..."}
                        data-testid="input-erase-object-justification"
                      />
                    </div>
                    <div className="flex flex-wrap items-center justify-between gap-2">
                      <label className="flex items-center gap-2 text-[12px] cursor-pointer">
                        <input
                          type="checkbox"
                          checked={eraseSuppressResync}
                          onChange={(e) => setEraseSuppressResync(e.target.checked)}
                        />
                        <span>
                          {isEn ? "Write anti-resync tombstone (edits.erased_object)" : "写入防索引回灌墓碑（edits.erased_object）"}
                        </span>
                      </label>
                      <Button
                        size="sm"
                        variant="danger"
                        icon={<Eraser size={13} />}
                        onClick={() => void handleEraseObject()}
                        loading={eraseObjBusy}
                        data-testid="btn-execute-object-erasure"
                      >
                        {isEn ? "Physically Erase Object" : "执行物理彻底擦除"}
                      </Button>
                    </div>
                  </CardBody>
                </Card>

                {/* IAM User Erasure / Anonymization */}
                <Card className="lg:col-span-6">
                  <CardHeader
                    title={isEn ? "IAM User Erasure & Anonymization" : "IAM 用户主体物理擦除与匿名化"}
                    subtitle={
                      isEn
                        ? "Scrubs PII/MFA/credentials, revokes sessions/PATs/JITs, marks ERASED while keeping audit chains unbroken"
                        : "彻底清除 PII/密码/MFA 并吊销全部会话/PAT/JIT，标记为 ERASED 且保持历史审计链完整"
                    }
                  />
                  <CardBody className="flex flex-col gap-3">
                    {eraseUserErr && <Callout tone="danger">{eraseUserErr}</Callout>}
                    <div>
                      <FieldLabel required>{isEn ? "Target IAM User ID" : "目标用户 ID"}</FieldLabel>
                      <Input
                        className="w-full font-mono"
                        value={eraseUserId}
                        onChange={(e) => setEraseUserId(e.target.value)}
                        placeholder="usr-temp-demo"
                        data-testid="input-erase-user-id"
                      />
                    </div>
                    <div>
                      <FieldLabel required>{isEn ? "Mandatory Justification (min 12 chars)" : "强制擦除事由（至少 12 字）"}</FieldLabel>
                      <Textarea
                        className="w-full"
                        rows={2}
                        value={eraseUserJust}
                        onChange={(e) => setEraseUserJust(e.target.value)}
                        placeholder={isEn ? "Offboarding & right-to-erasure ticket #HR-2026-088..." : "例：员工离职合规清退工单 #HR-2026-088 执行个人身份信息脱敏擦除..."}
                        data-testid="input-erase-user-justification"
                      />
                    </div>
                    <div className="flex justify-end">
                      <Button
                        size="sm"
                        variant="danger"
                        icon={<Trash2 size={13} />}
                        onClick={() => void handleEraseUser()}
                        loading={eraseUserBusy}
                        data-testid="btn-execute-user-erasure"
                      >
                        {isEn ? "Erase & Anonymize User" : "擦除并匿名化用户"}
                      </Button>
                    </div>
                  </CardBody>
                </Card>
              </div>

              {/* Anti-Resync Tombstones & Master Key Rotation Health */}
              <div className="grid grid-cols-1 lg:grid-cols-12 gap-4">
                <Card className="lg:col-span-7">
                  <CardHeader
                    title={isEn ? `Anti-Resync Tombstones (${activeOntName})` : `防数据源回灌墓碑（${activeOntName}）`}
                    subtitle={isEn ? "Indexer, Kafka CDC & Pipelines skip tombstoned PKs until explicitly cleared" : "Indexer、Kafka CDC 与数据管道将自动跳过墓碑主键，直至管理员显式解除"}
                  />
                  <CardBody className="p-0 overflow-x-auto">
                    {tombstones.length === 0 ? (
                      <div className="p-5">
                        <EmptyState
                          title={isEn ? "No active erasure tombstones" : "当前本体域暂无防回灌墓碑"}
                          description={isEn ? "Objects erased with suppressResync=true will be protected here." : "启用防回灌开关执行物理擦除后，墓碑记录将在此展示。"}
                        />
                      </div>
                    ) : (
                      <table className="w-full text-left border-collapse text-[12px]">
                        <thead>
                          <tr className="border-b" style={{ borderColor: "var(--border-subtle)", color: "var(--text-muted)" }}>
                            <th className="py-2 px-3">{isEn ? "Object" : "对象"}</th>
                            <th className="py-2 px-3">{isEn ? "Receipt" : "回执"}</th>
                            <th className="py-2 px-3">{isEn ? "Erased By" : "执行人"}</th>
                            <th className="py-2 px-3">{isEn ? "Erased At" : "擦除时间"}</th>
                            <th className="py-2 px-3 text-right">{isEn ? "Action" : "操作"}</th>
                          </tr>
                        </thead>
                        <tbody>
                          {tombstones.map((tb) => (
                            <tr key={`${tb.ontology}:${tb.objectType}:${tb.pk}`} className="border-b" style={{ borderColor: "var(--border-subtle)" }}>
                              <td className="py-2 px-3 font-mono font-medium">
                                {tb.objectType}/{tb.pk}
                              </td>
                              <td className="py-2 px-3 font-mono text-[11px]">{tb.receiptId || "-"}</td>
                              <td className="py-2 px-3 font-mono">{tb.erasedBy || "-"}</td>
                              <td className="py-2 px-3 font-mono text-[11px]">{new Date(tb.erasedAt).toLocaleString()}</td>
                              <td className="py-2 px-3 text-right">
                                <Button size="sm" onClick={() => void handleClearTombstone(tb)}>
                                  {isEn ? "Clear" : "解除墓碑"}
                                </Button>
                              </td>
                            </tr>
                          ))}
                        </tbody>
                      </table>
                    )}
                  </CardBody>
                </Card>

                <Card className="lg:col-span-5">
                  <CardHeader
                    title={isEn ? "Zero-Downtime Master Key Rotation SOP" : "双主密钥零停机轮换（KEK Rotation）"}
                    subtitle="ONTO_IAM_MASTER_KEY · ONTO_SECRETS_MASTER_KEY"
                  />
                  <CardBody className="flex flex-col gap-2 text-[12px]">
                    <p className="m-0" style={{ color: "var(--text-secondary)" }}>
                      {isEn
                        ? "Rotate AES-256-GCM master keys without service downtime using *_PREVIOUS keyrings and the recovery CLI:"
                        : "支持 IAM 签名/MFA/IdP 密钥与租户 Secrets Vault 双主密钥零停机轮换，全流程可观测、可回滚："}
                    </p>
                    <pre
                      className="rounded-lg border p-2.5 text-[11px] font-mono overflow-x-auto m-0"
                      style={{ borderColor: "var(--border-subtle)", background: "var(--bg-subtle)" }}
                    >{`# 1. Roll out new primary + *_PREVIOUS keys
# 2. Dry-run legacy ciphertext counts
recovery rotate-keys --scope all --dry-run
# 3. Transactional idempotent re-encryption
recovery rotate-keys --scope all
# 4. Confirm legacyEncrypted.total == 0
recovery check`}</pre>
                    <div className="text-[11px]" style={{ color: "var(--text-muted)" }}>
                      {isEn
                        ? "Monitor metric: onto_crypto_legacy_key_decrypts_total{scope} (alert fires when legacy key remains > 7d)."
                        : "监控指标：onto_crypto_legacy_key_decrypts_total{scope}（Prometheus 告警规则已覆盖旧密钥残留检测）。"}
                    </div>
                  </CardBody>
                </Card>
              </div>

              {/* Immutable Erasure Receipts Table */}
              <Card>
                <CardHeader
                  title={isEn ? "Immutable Erasure Receipts (iam.erasure_receipt)" : "不可篡改物理擦除回执账本（iam.erasure_receipt）"}
                />
                <CardBody className="p-0 overflow-x-auto">
                  {erasureReceipts.length === 0 ? (
                    <div className="p-5">
                      <EmptyState
                        title={isEn ? "No erasure receipts recorded yet" : "暂无物理擦除回执"}
                        description={isEn ? "Every completed object or IAM user erasure emits a SHA-256 receipt here." : "每次对象或用户物理擦除完成后，将生成永久不可删除的 SHA-256 存证回执。"}
                      />
                    </div>
                  ) : (
                    <table className="w-full text-left border-collapse text-[12px]">
                      <thead>
                        <tr className="border-b" style={{ borderColor: "var(--border-subtle)", color: "var(--text-muted)" }}>
                          <th className="py-2 px-3">{isEn ? "Time" : "时间"}</th>
                          <th className="py-2 px-3">{isEn ? "Kind" : "类型"}</th>
                          <th className="py-2 px-3">{isEn ? "Target" : "擦除目标"}</th>
                          <th className="py-2 px-3">{isEn ? "Actor" : "执行人"}</th>
                          <th className="py-2 px-3">{isEn ? "Justification" : "合规事由"}</th>
                          <th className="py-2 px-3">Receipt SHA-256</th>
                        </tr>
                      </thead>
                      <tbody>
                        {erasureReceipts.map((rc) => (
                          <tr key={rc.id} className="border-b" style={{ borderColor: "var(--border-subtle)" }}>
                            <td className="py-2 px-3 font-mono text-[11px] whitespace-nowrap">
                              {new Date(rc.recordedAt).toLocaleString()}
                            </td>
                            <td className="py-2 px-3">
                              <Badge tone={rc.targetKind === "USER" ? "amber" : "red"} mono>
                                {rc.targetKind}
                              </Badge>
                            </td>
                            <td className="py-2 px-3 font-mono">
                              {rc.targetKind === "OBJECT" ? `${rc.ontology}/${rc.objectType}/${rc.targetId}` : rc.targetId}
                            </td>
                            <td className="py-2 px-3 font-mono">{rc.actor}</td>
                            <td className="py-2 px-3 max-w-[280px] truncate" title={rc.justification}>
                              {rc.justification}
                            </td>
                            <td className="py-2 px-3 font-mono text-[11px]" style={{ color: "var(--text-muted)" }}>
                              {rc.receiptSha256.slice(0, 16)}…
                            </td>
                          </tr>
                        ))}
                      </tbody>
                    </table>
                  )}
                </CardBody>
              </Card>
            </div>
          )}

          {activeTab === "purpose-breakglass" && (
            <PurposeAndEmergencyAccessPanel session={session} ontologies={ontologies} />
          )}
          {activeTab === "four-eyes" && <SecurityFourEyesPanel session={session} />}
          {activeTab === "what-if" && (
            <AccessWhatIfSimulatorPanel session={session} ontologies={ontologies} />
          )}
          {activeTab === "access-debugger" && (
            <SecurityAccessDebuggerPanel
              session={session}
              ontology={ontology ?? null}
              ontologies={ontologies}
            />
          )}
        </>
      )}

      {/* MODAL 1: Create / Edit Compass Folder */}
      <Modal
        open={createProjOpen}
        onClose={() => setCreateProjOpen(false)}
        title={
          editingProjectId
            ? t("compassHierarchy.editFolderTitle")
            : projParentId
              ? t("compassHierarchy.createSubfolderTitle")
              : isEn
                ? "Create Compass Project Space"
                : "新建 Compass 项目空间"
        }
        width={540}
      >
        <div className="flex flex-col gap-3">
          <div>
            <FieldLabel>{t("compassHierarchy.parentLabel")}</FieldLabel>
            <Select
              className="w-full font-mono"
              data-testid="select-compass-parent"
              value={projParentId}
              onChange={(e) => setProjParentId(e.target.value)}
            >
              <option value="">{t("compassHierarchy.rootOption")}</option>
              {projects
                .filter((cand) => !forbiddenParentIds.has(cand.id) && (cand.depth ?? 1) < 8)
                .map((cand) => (
                  <option key={cand.id} value={cand.id}>
                    {(cand.pathSlugs && cand.pathSlugs.length > 0 ? cand.pathSlugs.join(" / ") : cand.slug)} ({t("compassHierarchy.depthBadge", { depth: cand.depth ?? 1 })})
                  </option>
                ))}
            </Select>
          </div>
          <div className="grid grid-cols-2 gap-3">
            <div>
              <FieldLabel required>Slug</FieldLabel>
              <Input
                className="w-full font-mono"
                value={projSlug}
                disabled={Boolean(editingProjectId)}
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
            <Button variant="primary" onClick={() => void handleSaveProject()} loading={busyCompass} data-testid="btn-save-compass-project">
              {editingProjectId ? t("compassHierarchy.saveChangesBtn") : isEn ? "Create Project" : "确认创建"}
            </Button>
          </div>
        </div>
      </Modal>

      {/* MODAL 1B: Permanent Purge Compass Folder (HTTP 428 Checkpoints Gate) */}
      <Modal
        open={Boolean(purgeTargetProject)}
        onClose={() => setPurgeTargetProject(null)}
        title={t("compassHierarchy.permanentPurgeTitle")}
        width={520}
      >
        <div className="flex flex-col gap-3" data-testid="modal-compass-permanent-purge">
          <Callout tone="danger">
            <span className="inline-flex items-center gap-1.5">
              <ShieldAlert size={14} />
              {t("compassHierarchy.permanentPurgeWarning")}
            </span>
          </Callout>
          {purgeTargetProject && (
            <div className="text-[12.5px] font-semibold" style={{ color: "var(--text-primary)" }}>
              {purgeTargetProject.displayName} ({purgeTargetProject.slug})
            </div>
          )}
          {purgeErr && <Callout tone="danger">{purgeErr}</Callout>}
          <div>
            <FieldLabel required>{t("compassHierarchy.justificationLabel")}</FieldLabel>
            <Textarea
              className="w-full"
              rows={3}
              value={purgeJust}
              onChange={(e) => setPurgeJust(e.target.value)}
              placeholder={t("compassHierarchy.justificationPlaceholder")}
              data-testid="input-compass-purge-justification"
            />
          </div>
          <div className="flex justify-end gap-2 pt-2">
            <Button onClick={() => setPurgeTargetProject(null)}>{isEn ? "Cancel" : "取消"}</Button>
            <Button
              variant="danger"
              icon={<Eraser size={13} />}
              loading={busyCompass}
              onClick={() => void handleConfirmPermanentPurge()}
              data-testid="btn-confirm-compass-permanent-purge"
            >
              {t("compassHierarchy.confirmPurgeBtn")}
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
                <option value="DATA_ERASURE">DATA_ERASURE</option>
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
