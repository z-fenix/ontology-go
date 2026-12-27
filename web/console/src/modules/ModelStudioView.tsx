import {
  AlertTriangle,
  CheckCircle2,
  Database,
  Download,
  FileCode2,
  FileDiff,
  FilePlus2,
  GitBranch,
  GitMerge,
  GitPullRequest,
  History,
  LayoutGrid,
  Lock,
  Plus,
  RefreshCw,
  Save,
  ShieldAlert,
  Sparkles,
  Trash2,
  XCircle,
} from "lucide-react";
import { useCallback, useEffect, useMemo, useState } from "react";
import { useTranslation } from "react-i18next";
import {
  closeBranch,
  createBranch,
  exportBranchBlob,
  getBranchFiles,
  getGlobalBranchDiff,
  listBranches,
  listStudioAudit,
  mergeBranch,
  publishBranchFiles,
  syncBranchFromMain,
  validateBranchFiles,
  type SessionConfig,
} from "../api";
import { BranchHyperAutoModal } from "../components/BranchHyperAutoModal";
import { BranchModelingCopilotModal } from "../components/BranchModelingCopilotModal";
import { BranchProtectionPanel } from "../components/BranchProtectionPanel";
import { ConflictResolverModal } from "../components/ConflictResolverModal";
import { ProposalWorkbench } from "../components/ProposalWorkbench";
import { VisualWorkshopBuilder } from "../components/VisualWorkshopBuilder";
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
  BranchValidateResult,
  CompiledOntology,
  GlobalBranchDiff,
  MergeConflict,
  SourceFile,
  StudioAuditEntry,
} from "../types";
import { isWorkshopAppYaml } from "../utils/workshopYaml";

interface ModelStudioViewProps {
  ontology: CompiledOntology;
  session: SessionConfig;
  onOntologyUpdated?: () => void;
  onSwitchGlobalBranch?: (branch: string) => void;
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

function branchTone(status: string): BadgeTone {
  if (status === "OPEN") return "blue";
  if (status === "MERGED") return "green";
  return "neutral";
}

function riskTone(level?: string): BadgeTone {
  if (level === "CRITICAL" || level === "HIGH") return "red";
  if (level === "MEDIUM") return "amber";
  return "green";
}

function auditActionTone(action: string): BadgeTone {
  switch (action) {
    case "BRANCH_MERGE":
    case "PROPOSAL_MERGE":
      return "green";
    case "BRANCH_EXPORT":
      return "ai";
    case "BRANCH_CLOSE":
    case "PROPOSAL_CLOSE":
      return "amber";
    case "BRANCH_SAVE":
    case "HYPERAUTO_BOOTSTRAP":
    case "PROPOSAL_CREATE":
    case "PROPOSAL_SUBMIT":
    case "PROPOSAL_REVIEW":
      return "blue";
    case "HYPERAUTO_DISCOVER":
      return "ai";
    default:
      return "neutral";
  }
}

function changeKindTone(kind: string): BadgeTone {
  if (kind === "ADDED") return "green";
  if (kind === "DELETED") return "red";
  return "blue";
}

export function ModelStudioView({
  ontology,
  session,
  onOntologyUpdated,
  onSwitchGlobalBranch,
}: ModelStudioViewProps) {
  const { t } = useTranslation();
  const { toast } = useToast();

  const [studioTab, setStudioTab] = useState<"workspace" | "proposals" | "protection">("workspace");
  const [proposalCreateSignal, setProposalCreateSignal] = useState(0);
  const [copilotOpen, setCopilotOpen] = useState(false);
  const [hyperAutoOpen, setHyperAutoOpen] = useState(false);

  const [branches, setBranches] = useState<BranchRecord[]>([]);
  const [auditEntries, setAuditEntries] = useState<StudioAuditEntry[]>([]);
  const [loading, setLoading] = useState(false);

  const [newBranchName, setNewBranchName] = useState("");
  const [creatingBranch, setCreatingBranch] = useState(false);

  const [selectedBranch, setSelectedBranch] = useState<string>(() =>
    session.branch && session.branch !== "main" ? session.branch : "",
  );
  const [files, setFiles] = useState<SourceFile[]>([]);
  const [originalMap, setOriginalMap] = useState<Record<string, string>>({});
  const [selectedPath, setSelectedPath] = useState<string>("");
  const [filesLoading, setFilesLoading] = useState(false);

  const [rightTab, setRightTab] = useState<"validate" | "global-diff" | "audit">("validate");
  const [editorMode, setEditorMode] = useState<"source" | "visual">("source");
  const [validation, setValidation] = useState<BranchValidateResult | null>(null);
  const [globalDiff, setGlobalDiff] = useState<GlobalBranchDiff | null>(null);
  const [globalDiffLoading, setGlobalDiffLoading] = useState(false);
  const [busyAction, setBusyAction] = useState<string>("");

  // Conflict resolver modal state
  const [conflictModal, setConflictModal] = useState<{
    branch: string;
    mainVersion: number;
    conflicts: MergeConflict[];
  } | null>(null);

  // New file scaffold modal
  const [scaffoldOpen, setScaffoldOpen] = useState(false);
  const [scaffoldKind, setScaffoldKind] = useState<"objectView" | "workshopApp" | "objectType" | "blank">("objectView");
  const [scaffoldPath, setScaffoldPath] = useState("views/custom-view.yaml");
  const [scaffoldApiName, setScaffoldApiName] = useState("customObjectView");
  const [scaffoldTargetOT, setScaffoldTargetOT] = useState(() => Object.keys(ontology.objectTypes ?? {})[0] || "Aircraft");

  // Patch preview modal
  const [patchModal, setPatchModal] = useState<{ filename: string; text: string; blob: Blob } | null>(null);

  const activeGlobalBranch = (session.branch || "main").trim() || "main";
  const activeBranchObj = useMemo(
    () => branches.find((b) => b.name === selectedBranch) ?? null,
    [branches, selectedBranch],
  );
  const isReadOnly = !activeBranchObj || activeBranchObj.status !== "OPEN";

  const dirtyCount = useMemo(() => {
    let count = 0;
    const curPaths = new Set(files.map((f) => f.path));
    for (const f of files) {
      if (originalMap[f.path] !== f.content) count++;
    }
    for (const p of Object.keys(originalMap)) {
      if (!curPaths.has(p)) count++;
    }
    return count;
  }, [files, originalMap]);

  const loadWorkspaceMeta = useCallback(async () => {
    setLoading(true);
    try {
      const [bs, audit] = await Promise.all([
        listBranches(session).catch(() => []),
        listStudioAudit(session, 50).catch(() => []),
      ]);
      setBranches(bs);
      setAuditEntries(audit);
      setSelectedBranch((prev) => {
        if (activeGlobalBranch !== "main" && bs.some((b) => b.name === activeGlobalBranch)) {
          return activeGlobalBranch;
        }
        if (prev && bs.some((b) => b.name === prev)) return prev;
        const firstOpen = bs.find((b) => b.status === "OPEN");
        return firstOpen?.name ?? bs[0]?.name ?? "";
      });
    } finally {
      setLoading(false);
    }
  }, [session, activeGlobalBranch]);

  useEffect(() => {
    void loadWorkspaceMeta();
  }, [loadWorkspaceMeta]);

  const loadGlobalDiffForBranch = useCallback(
    async (branchName: string) => {
      if (!branchName) {
        setGlobalDiff(null);
        return;
      }
      setGlobalDiffLoading(true);
      try {
        const gd = await getGlobalBranchDiff(session, branchName);
        setGlobalDiff(gd);
      } catch {
        setGlobalDiff(null);
      } finally {
        setGlobalDiffLoading(false);
      }
    },
    [session],
  );

  const loadFilesForBranch = useCallback(
    async (branchName: string) => {
      if (!branchName) {
        setFiles([]);
        setOriginalMap({});
        setSelectedPath("");
        setValidation(null);
        setGlobalDiff(null);
        return;
      }
      setFilesLoading(true);
      setValidation(null);
      try {
        const res = await getBranchFiles(session, branchName);
        const list = res.files ?? [];
        setFiles(list);
        const orig: Record<string, string> = {};
        for (const f of list) orig[f.path] = f.content;
        setOriginalMap(orig);
        setSelectedPath((prev) => (list.some((f) => f.path === prev) ? prev : list[0]?.path ?? ""));
        void loadGlobalDiffForBranch(branchName);
      } catch (e) {
        toast(t("governance.toastLoadFilesFailed"), {
          tone: "danger",
          detail: translateApiError(e, t),
        });
      } finally {
        setFilesLoading(false);
      }
    },
    [session, toast, t, loadGlobalDiffForBranch],
  );

  useEffect(() => {
    void loadFilesForBranch(selectedBranch);
  }, [selectedBranch, loadFilesForBranch]);

  const handleCreateBranch = async () => {
    const name = newBranchName.trim();
    if (!name) return;
    setCreatingBranch(true);
    try {
      const created = await createBranch(session, name);
      setNewBranchName("");
      toast(t("governance.toastBranchCreated", { name: created.name }), { tone: "success" });
      await loadWorkspaceMeta();
      setSelectedBranch(created.name);
      onOntologyUpdated?.();
    } catch (e) {
      toast(t("governance.toastBranchCreateFailed"), { tone: "danger", detail: translateApiError(e, t) });
    } finally {
      setCreatingBranch(false);
    }
  };

  const activeFile = files.find((f) => f.path === selectedPath) ?? null;

  const updateActiveContent = (content: string) => {
    if (!activeFile || isReadOnly) return;
    setFiles((prev) => prev.map((f) => (f.path === activeFile.path ? { ...f, content } : f)));
  };

  const handleValidate = async () => {
    if (!selectedBranch) return;
    setBusyAction("validate");
    setRightTab("validate");
    try {
      const res = await validateBranchFiles(session, selectedBranch, files);
      setValidation(res);
      if (res.valid) {
        toast(t("governance.toastValidatePassed"), { tone: "success" });
      } else {
        toast(t("governance.toastValidateIssues"), { tone: "warning" });
      }
    } catch (e) {
      toast(t("governance.toastValidateFailed"), { tone: "danger", detail: translateApiError(e, t) });
    } finally {
      setBusyAction("");
    }
  };

  const handleSaveDraft = async () => {
    if (!selectedBranch || isReadOnly) return;
    setBusyAction("save");
    try {
      const res = await publishBranchFiles(session, selectedBranch, files);
      const orig: Record<string, string> = {};
      for (const f of files) orig[f.path] = f.content;
      setOriginalMap(orig);
      toast(t("governance.toastDraftSaved", { branch: selectedBranch, version: res.version }), { tone: "success" });
      await loadWorkspaceMeta();
      void loadGlobalDiffForBranch(selectedBranch);
      const v = await validateBranchFiles(session, selectedBranch, files).catch(() => null);
      if (v) setValidation(v);
      if (activeGlobalBranch === selectedBranch) {
        onOntologyUpdated?.();
      }
    } catch (e) {
      toast(t("governance.toastDraftSaveFailed"), { tone: "danger", detail: translateApiError(e, t) });
    } finally {
      setBusyAction("");
    }
  };

  const handleSyncMain = async () => {
    if (!selectedBranch || isReadOnly) return;
    setBusyAction("sync");
    try {
      const res = await syncBranchFromMain(session, selectedBranch);
      if (res.conflicts && res.conflicts.length > 0) {
        toast(t("governance.toastSyncConflicts", { count: res.conflicts.length }), { tone: "warning" });
        setConflictModal({
          branch: selectedBranch,
          mainVersion: res.mainVersion,
          conflicts: res.conflicts,
        });
      } else if (res.alreadyUpToDate) {
        toast(t("governance.toastSyncUpToDate", { branch: selectedBranch, version: res.mainVersion }), { tone: "info" });
      } else {
        toast(
          t("governance.toastSyncSuccess", {
            branch: selectedBranch,
            version: res.mainVersion,
            head: res.headVersion,
          }),
          { tone: "success" },
        );
        await loadWorkspaceMeta();
        await loadFilesForBranch(selectedBranch);
      }
    } catch (e) {
      toast(t("governance.toastSyncFailed"), { tone: "danger", detail: translateApiError(e, t) });
    } finally {
      setBusyAction("");
    }
  };

  const handleExport = async (format: "patch" | "tar.gz") => {
    if (!selectedBranch) return;
    setBusyAction(`export-${format}`);
    try {
      const res = await exportBranchBlob(session, selectedBranch, format);
      if (format === "patch") {
        setPatchModal({ filename: res.filename, text: res.text || "", blob: res.blob });
      } else {
        triggerDownload(res.blob, res.filename);
        toast(t("governance.toastExportDone", { filename: res.filename }), { tone: "success" });
      }
      await loadWorkspaceMeta();
    } catch (e) {
      toast(t("governance.toastExportFailed"), { tone: "danger", detail: translateApiError(e, t) });
    } finally {
      setBusyAction("");
    }
  };

  const handleMerge = async () => {
    if (!selectedBranch || isReadOnly) return;
    if (dirtyCount > 0) {
      toast(t("governance.toastSaveBeforeMerge"), { tone: "warning" });
      return;
    }
    setBusyAction("merge");
    try {
      const res = await mergeBranch(session, selectedBranch);
      if (res.conflicts && res.conflicts.length > 0) {
        toast(t("governance.toastMergeConflicts", { count: res.conflicts.length }), { tone: "danger" });
        setConflictModal({
          branch: selectedBranch,
          mainVersion: globalDiff?.mainVersion ?? ontology.version,
          conflicts: res.conflicts,
        });
      } else {
        toast(t("governance.toastMergeSuccess", { branch: selectedBranch, version: res.publish?.version ?? "" }), {
          tone: "success",
        });
        await loadWorkspaceMeta();
        onOntologyUpdated?.();
      }
    } catch (e) {
      toast(t("governance.toastMergeFailed"), { tone: "danger", detail: translateApiError(e, t) });
    } finally {
      setBusyAction("");
    }
  };

  const handleCloseBranch = async () => {
    if (!selectedBranch || isReadOnly) return;
    setBusyAction("close");
    try {
      await closeBranch(session, selectedBranch);
      toast(t("governance.toastBranchClosed", { branch: selectedBranch }), { tone: "info" });
      if (activeGlobalBranch === selectedBranch) {
        onSwitchGlobalBranch?.("main");
      }
      await loadWorkspaceMeta();
      onOntologyUpdated?.();
    } catch (e) {
      toast(t("governance.toastBranchCloseFailed"), { tone: "danger", detail: translateApiError(e, t) });
    } finally {
      setBusyAction("");
    }
  };

  const handleAddScaffoldFile = () => {
    const cleanPath = scaffoldPath.trim().replace(/^\/+/, "");
    if (!cleanPath || files.some((f) => f.path === cleanPath)) {
      toast(t("governance.toastInvalidPath"), { tone: "warning" });
      return;
    }
    const ot = ontology.objectTypes[scaffoldTargetOT];
    const pkProp = ot?.primaryKey || "id";
    const sampleProps = (ot?.propertyOrder ?? [pkProp]).slice(0, 4);
    let template = "";
    if (scaffoldKind === "objectView") {
      template = `objectViews:
  - apiName: ${scaffoldApiName}
    displayName: ${scaffoldTargetOT} View
    objectType: ${scaffoldTargetOT}
    isDefault: false
    headerKpis:
      - label: PK
        property: ${pkProp}
        format: text
    propertyGroups:
      - title: Core Properties
        columns: 2
        properties: [${sampleProps.join(", ")}]
    includeActionLogs: true
`;
    } else if (scaffoldKind === "workshopApp") {
      template = `workshopApps:
  - apiName: ${scaffoldApiName}
    displayName: ${scaffoldTargetOT} Workbench
    icon: layout-dashboard
    variables:
      - name: itemsSet
        kind: objectSet
        objectType: ${scaffoldTargetOT}
      - name: selectedItem
        kind: selectedObject
        objectType: ${scaffoldTargetOT}
    widgets:
      - id: countKpi
        kind: metric_card
        title: Total
        colSpan: 12
        inputVariable: itemsSet
        metric: { op: count, tone: blue }
      - id: itemsTable
        kind: object_table
        title: ${scaffoldTargetOT}
        colSpan: 7
        inputVariable: itemsSet
        outputVariable: selectedItem
        columns: [${sampleProps.join(", ")}]
      - id: itemInspector
        kind: object_view
        title: Details
        colSpan: 5
        inputVariable: selectedItem
`;
    } else if (scaffoldKind === "objectType") {
      template = `objectType:
  apiName: ${scaffoldApiName}
  displayName: ${scaffoldApiName}
  primaryKey: id
  titleProperty: name
  properties:
    id:
      type: string
      required: true
    name:
      type: string
      required: true
    status:
      type: string
      constraints:
        enum: [DRAFT, ACTIVE, ARCHIVED]
`;
    } else {
      template = `# Declarative YAML\n`;
    }
    setFiles((prev) => [...prev, { path: cleanPath, content: template }].sort((a, b) => a.path.localeCompare(b.path)));
    setSelectedPath(cleanPath);
    setScaffoldOpen(false);
  };

  return (
    <div className="flex flex-col gap-4" data-testid="model-studio-view">
      {/* Main-trunk protection & top-level governance mode switcher */}
      <Callout
        tone="info"
        title={t("governance.studioBannerTitle", { ontology: ontology.apiName, version: ontology.version })}
      >
        <div className="flex flex-wrap items-center justify-between gap-2 text-[12px]">
          <span>{t("governance.studioBannerDesc")}</span>
          <div className="flex items-center gap-2 flex-wrap">
            <Badge tone="blue" mono>
              <Lock size={10} /> {t("governance.mainReadOnlyBadge", { version: ontology.version })}
            </Badge>
            {activeGlobalBranch !== "main" && (
              <Badge tone="amber" mono>
                <GitBranch size={10} /> {t("governance.activeBranchBadge", { branch: activeGlobalBranch })}
              </Badge>
            )}
          </div>
        </div>
      </Callout>

      <div className="flex flex-wrap items-center justify-between gap-2">
        <SegmentedControl
          value={studioTab}
          onChange={(v) => setStudioTab(v as "workspace" | "proposals" | "protection")}
          options={[
            { value: "workspace", label: t("governance.tabWorkspace") },
            { value: "proposals", label: t("governance.tabProposals") },
            { value: "protection", label: t("governance.tabProtection") },
          ]}
        />
        {studioTab === "workspace" && selectedBranch && !isReadOnly && (
          <div className="flex items-center gap-2">
            {onSwitchGlobalBranch && (
              <Button
                size="xs"
                variant={activeGlobalBranch === selectedBranch ? "primary" : undefined}
                icon={<GitBranch size={12} />}
                data-testid="studio-activate-global-branch-btn"
                onClick={() => {
                  onSwitchGlobalBranch(selectedBranch);
                  toast(t("governance.toastSwitchedGlobalBranch", { branch: selectedBranch }), { tone: "info" });
                }}
              >
                {activeGlobalBranch === selectedBranch
                  ? t("governance.alreadyGlobalBranch")
                  : t("governance.activateGlobalBranch")}
              </Button>
            )}
            <Button
              size="xs"
              icon={<Database size={12} />}
              data-testid="studio-open-hyperauto-btn"
              disabled={!selectedBranch || selectedBranch === "main" || isReadOnly}
              title={t("hyperAuto.branchOnlyHint")}
              onClick={() => setHyperAutoOpen(true)}
            >
              {t("hyperAuto.toolbarBtn")}
            </Button>
            <Button
              size="xs"
              icon={<Sparkles size={12} />}
              data-testid="studio-open-copilot-btn"
              disabled={!selectedBranch || selectedBranch === "main" || isReadOnly}
              title={t("modelingCopilot.branchOnlyHint")}
              onClick={() => setCopilotOpen(true)}
            >
              {t("modelingCopilot.toolbarBtn")}
            </Button>
            <Button
              size="xs"
              variant="primary"
              icon={<GitPullRequest size={12} />}
              data-testid="studio-create-proposal-shortcut"
              onClick={() => {
                setStudioTab("proposals");
                setProposalCreateSignal((n) => n + 1);
              }}
            >
              {t("governance.btnCreateProposal")}
            </Button>
          </div>
        )}
      </div>

      {/* Tab 2: Change Proposal Workbench */}
      {studioTab === "proposals" && (
        <ProposalWorkbench
          session={session}
          branches={branches}
          defaultCreateBranch={selectedBranch}
          autoOpenCreateSignal={proposalCreateSignal}
          onMerged={() => {
            void loadWorkspaceMeta();
            onOntologyUpdated?.();
          }}
          onProposalsChanged={() => onOntologyUpdated?.()}
        />
      )}

      {/* Tab 3: Main Branch Protection Panel */}
      {studioTab === "protection" && (
        <BranchProtectionPanel session={session} onUpdated={() => void loadWorkspaceMeta()} />
      )}

      {/* Tab 1: 3-column Branch Modeling Workspace */}
      {studioTab === "workspace" && (
        <div className="grid grid-cols-12 gap-4 items-start">
          {/* Column 1: Branches & File Explorer */}
          <div className="col-span-12 lg:col-span-3 flex flex-col gap-3">
            <Card>
              <CardHeader
                title={
                  <span className="flex items-center gap-1.5">
                    <GitBranch size={14} style={{ color: "var(--accent)" }} />
                    {t("governance.draftBranches")}
                  </span>
                }
                action={
                  <Button size="xs" icon={<RefreshCw size={11} />} onClick={() => void loadWorkspaceMeta()} loading={loading} />
                }
              />
              <CardBody className="flex flex-col gap-2.5">
                <div className="flex items-center gap-1.5">
                  <Input
                    value={newBranchName}
                    onChange={(e) => setNewBranchName(e.target.value)}
                    placeholder={t("governance.newBranchPlaceholder")}
                    className="h-8 text-[12px] font-mono-num"
                    data-testid="studio-new-branch-input"
                    onKeyDown={(e) => {
                      if (e.key === "Enter") void handleCreateBranch();
                    }}
                  />
                  <Button
                    size="xs"
                    variant="primary"
                    icon={<Plus size={12} />}
                    onClick={() => void handleCreateBranch()}
                    loading={creatingBranch}
                    data-testid="studio-create-branch-btn"
                  >
                    {t("governance.forkBranch")}
                  </Button>
                </div>

                {branches.length === 0 ? (
                  <div className="text-[12px] py-3 text-center" style={{ color: "var(--text-muted)" }}>
                    {t("governance.noBranches")}
                  </div>
                ) : (
                  <div className="flex flex-col gap-1 max-h-[210px] overflow-y-auto">
                    {branches.map((b) => {
                      const active = b.name === selectedBranch;
                      return (
                        <button
                          key={b.name}
                          type="button"
                          onClick={() => setSelectedBranch(b.name)}
                          data-testid={`studio-branch-${b.name}`}
                          className="w-full text-left rounded-lg border px-2.5 py-2 transition-colors flex items-center justify-between gap-2 cursor-pointer"
                          style={{
                            borderColor: active ? "var(--accent)" : "var(--border-subtle)",
                            background: active ? "var(--accent-soft)" : "transparent",
                          }}
                        >
                          <div className="min-w-0">
                            <div className="font-mono-num text-[12px] font-semibold truncate">{b.name}</div>
                            <div className="text-[10.5px]" style={{ color: "var(--text-muted)" }}>
                              {t("governance.branchVersionMeta", { base: b.baseVersion, head: b.headVersion })}
                            </div>
                          </div>
                          <Badge tone={branchTone(b.status)} className="text-[10px]">
                            {t(`governance.status.${b.status}`, { defaultValue: b.status })}
                          </Badge>
                        </button>
                      );
                    })}
                  </div>
                )}
              </CardBody>
            </Card>

            {/* Branch File Tree */}
            <Card>
              <CardHeader
                title={
                  <span className="flex items-center gap-1.5">
                    <FileCode2 size={14} style={{ color: "var(--accent)" }} />
                    {t("governance.branchFilesTitle")}
                  </span>
                }
                action={
                  !isReadOnly && (
                    <Button
                      size="xs"
                      icon={<FilePlus2 size={11} />}
                      onClick={() => {
                        setScaffoldKind("objectView");
                        setScaffoldPath("views/studio-view.yaml");
                        setScaffoldApiName("studioCustomView");
                        setScaffoldOpen(true);
                      }}
                      data-testid="studio-new-file-btn"
                    >
                      {t("governance.newFile")}
                    </Button>
                  )
                }
              />
              <CardBody className="py-2">
                {filesLoading ? (
                  <div className="py-6 text-center">
                    <Spinner />
                  </div>
                ) : files.length === 0 ? (
                  <div className="text-[12px] py-4 text-center" style={{ color: "var(--text-muted)" }}>
                    {t("governance.selectBranchHint")}
                  </div>
                ) : (
                  <div className="flex flex-col gap-0.5 max-h-[340px] overflow-y-auto">
                    {files.map((f) => {
                      const active = f.path === selectedPath;
                      const dirty = originalMap[f.path] !== f.content;
                      return (
                        <div
                          key={f.path}
                          className="flex items-center justify-between gap-1 rounded-md px-2 py-1.5 cursor-pointer text-[12px] font-mono-num"
                          style={{
                            background: active ? "var(--accent-soft)" : "transparent",
                            color: active ? "var(--accent)" : "var(--text-secondary)",
                          }}
                          onClick={() => setSelectedPath(f.path)}
                        >
                          <span className="truncate flex-1" title={f.path}>
                            {f.path}
                          </span>
                          <div className="flex items-center gap-1 shrink-0">
                            {dirty && (
                              <span
                                className="h-2 w-2 rounded-full bg-amber-500"
                                title={t("governance.modifiedTip")}
                              />
                            )}
                            {!isReadOnly && f.path !== "ontology.yaml" && (
                              <button
                                type="button"
                                className="opacity-60 hover:opacity-100 p-0.5"
                                title={t("governance.removeFile")}
                                onClick={(e) => {
                                  e.stopPropagation();
                                  setFiles((prev) => prev.filter((x) => x.path !== f.path));
                                  if (selectedPath === f.path) setSelectedPath("ontology.yaml");
                                }}
                              >
                                <Trash2 size={11} />
                              </button>
                            )}
                          </div>
                        </div>
                      );
                    })}
                  </div>
                )}
              </CardBody>
            </Card>
          </div>

          {/* Column 2: YAML Editor / Visual Workshop Builder & Branch Governance Toolbar */}
          <div
            className={
              editorMode === "visual" && activeFile && isWorkshopAppYaml(activeFile.content)
                ? "col-span-12 lg:col-span-9 flex flex-col gap-3"
                : "col-span-12 lg:col-span-5 flex flex-col gap-3"
            }
          >
            <Card>
              <CardHeader
                title={
                  <div className="flex items-center gap-2 min-w-0">
                    <span className="font-mono-num text-[12.5px] truncate">
                      {activeFile ? activeFile.path : t("governance.noFileSelected")}
                    </span>
                    {dirtyCount > 0 && (
                      <Badge tone="amber">{t("governance.unsavedBadge", { count: dirtyCount })}</Badge>
                    )}
                    {isReadOnly && activeBranchObj && (
                      <Badge tone="neutral">
                        <Lock size={10} /> {t(`governance.status.${activeBranchObj.status}`, { defaultValue: activeBranchObj.status })}
                      </Badge>
                    )}
                  </div>
                }
                action={
                  activeFile && isWorkshopAppYaml(activeFile.content) ? (
                    <SegmentedControl
                      value={editorMode}
                      onChange={(v) => setEditorMode(v as "source" | "visual")}
                      options={[
                        { value: "source", label: t("governance.modeYamlSource") },
                        { value: "visual", label: t("governance.modeVisualBuilder") },
                      ]}
                    />
                  ) : undefined
                }
              />
              <CardBody className="flex flex-col gap-3">
                {/* Governance Action Bar */}
                <div className="flex flex-wrap items-center gap-2 pb-2 border-b" style={{ borderColor: "var(--border-subtle)" }}>
                  <Button
                    size="xs"
                    icon={<CheckCircle2 size={12} />}
                    disabled={!selectedBranch}
                    loading={busyAction === "validate"}
                    onClick={() => void handleValidate()}
                    data-testid="studio-validate-btn"
                  >
                    {t("governance.btnValidate")}
                  </Button>
                  <Button
                    size="xs"
                    variant="primary"
                    icon={<Save size={12} />}
                    disabled={isReadOnly}
                    loading={busyAction === "save"}
                    onClick={() => void handleSaveDraft()}
                    data-testid="studio-save-btn"
                  >
                    {t("governance.btnSaveDraft")}
                  </Button>
                  <Button
                    size="xs"
                    icon={<RefreshCw size={12} />}
                    disabled={isReadOnly}
                    loading={busyAction === "sync"}
                    onClick={() => void handleSyncMain()}
                    data-testid="studio-sync-main-btn"
                  >
                    {t("governance.btnSyncMain")}
                  </Button>
                  <Button
                    size="xs"
                    icon={<FileDiff size={12} />}
                    disabled={!selectedBranch}
                    loading={busyAction === "export-patch"}
                    onClick={() => void handleExport("patch")}
                    data-testid="studio-export-patch-btn"
                  >
                    {t("governance.btnExportPatch")}
                  </Button>
                  <Button
                    size="xs"
                    icon={<Download size={12} />}
                    disabled={!selectedBranch}
                    loading={busyAction === "export-tar.gz"}
                    onClick={() => void handleExport("tar.gz")}
                  >
                    {t("governance.btnExportArchive")}
                  </Button>
                  <Button
                    size="xs"
                    variant="success"
                    icon={<GitMerge size={12} />}
                    disabled={isReadOnly}
                    loading={busyAction === "merge"}
                    onClick={() => void handleMerge()}
                    data-testid="studio-merge-btn"
                  >
                    {t("governance.btnDirectMerge")}
                  </Button>
                  {!isReadOnly && (
                    <Button
                      size="xs"
                      variant="danger"
                      icon={<XCircle size={12} />}
                      loading={busyAction === "close"}
                      onClick={() => void handleCloseBranch()}
                    >
                      {t("governance.btnCloseBranch")}
                    </Button>
                  )}
                  {activeFile && isWorkshopAppYaml(activeFile.content) && (
                    <Badge tone="ai">
                      <LayoutGrid size={10} /> {t("governance.visualSyncBadge")}
                    </Badge>
                  )}
                </div>

                {activeFile ? (
                  editorMode === "visual" && isWorkshopAppYaml(activeFile.content) ? (
                    <VisualWorkshopBuilder
                      yamlText={activeFile.content}
                      readOnly={isReadOnly}
                      ontology={ontology}
                      session={session}
                      onChangeYaml={updateActiveContent}
                    />
                  ) : (
                    <Textarea
                      value={activeFile.content}
                      readOnly={isReadOnly}
                      onChange={(e) => updateActiveContent(e.target.value)}
                      className="font-mono-num text-[12px] leading-relaxed min-h-[460px]"
                      spellCheck={false}
                      data-testid="studio-yaml-editor"
                    />
                  )
                ) : (
                  <EmptyState
                    title={t("governance.emptyWorkspaceTitle")}
                    description={t("governance.emptyWorkspaceDesc")}
                  />
                )}
              </CardBody>
            </Card>
          </div>

          {/* Column 3: Live Diagnostics, Global Cross-Asset Diff & Governance Audit */}
          <div
            className={
              editorMode === "visual" && activeFile && isWorkshopAppYaml(activeFile.content)
                ? "col-span-12 flex flex-col gap-3"
                : "col-span-12 lg:col-span-4 flex flex-col gap-3"
            }
          >
            <SegmentedControl
              value={rightTab}
              onChange={(v) => setRightTab(v as "validate" | "global-diff" | "audit")}
              options={[
                { value: "validate", label: t("governance.rightTabValidate") },
                { value: "global-diff", label: t("governance.rightTabGlobalDiff") },
                { value: "audit", label: t("governance.rightTabAudit", { count: auditEntries.length }) },
              ]}
            />

            {rightTab === "validate" && (
              <Card>
                <CardHeader
                  title={t("governance.compilerCardTitle")}
                  action={
                    validation ? (
                      <Badge tone={validation.valid ? "green" : "red"}>
                        {validation.valid ? t("governance.validationPassed") : t("governance.validationErrors")}
                      </Badge>
                    ) : undefined
                  }
                />
                <CardBody className="flex flex-col gap-3">
                  {!validation ? (
                    <EmptyState
                      title={t("governance.runValidateTitle")}
                      description={t("governance.runValidateDesc")}
                    />
                  ) : (
                    <>
                      {validation.summary && (
                        <div className="grid grid-cols-3 gap-2 text-center">
                          {Object.entries(validation.summary).map(([k, v]) => (
                            <div
                              key={k}
                              className="rounded-lg border px-2 py-1.5"
                              style={{ borderColor: "var(--border-subtle)", background: "var(--bg-surface-muted)" }}
                            >
                              <div className="text-[10px] truncate" style={{ color: "var(--text-muted)" }}>
                                {k}
                              </div>
                              <div className="font-mono-num font-bold text-[14px]">{v}</div>
                            </div>
                          ))}
                        </div>
                      )}

                      <div>
                        <div className="text-[11.5px] font-semibold mb-1.5 flex items-center gap-1.5">
                          <AlertTriangle size={12} />
                          {t("governance.diagnosticsTitle", { count: validation.diagnostics?.length ?? 0 })}
                        </div>
                        {(validation.diagnostics?.length ?? 0) === 0 ? (
                          <Callout tone="success">{t("governance.diagnosticsClean")}</Callout>
                        ) : (
                          <div className="flex flex-col gap-1.5 max-h-[180px] overflow-y-auto">
                            {(validation.diagnostics ?? []).map((d, idx) => (
                              <div
                                key={idx}
                                className="rounded-lg border p-2 text-[11.5px]"
                                style={{ borderColor: "var(--border-subtle)" }}
                              >
                                <div className="flex items-center gap-1.5 mb-0.5">
                                  <Badge tone={d.severity === "error" ? "red" : "amber"} mono>
                                    {d.code}
                                  </Badge>
                                  <span className="font-mono-num text-[10.5px] truncate" style={{ color: "var(--text-muted)" }}>
                                    {d.pos?.file ? `${d.pos.file}:${d.pos.line ?? 0}` : d.path}
                                  </span>
                                </div>
                                <div>{d.message}</div>
                              </div>
                            ))}
                          </div>
                        )}
                      </div>

                      {validation.impact && (
                        <div className="border-t pt-3 flex flex-col gap-2" style={{ borderColor: "var(--border-subtle)" }}>
                          <div className="flex items-center justify-between">
                            <span className="text-[11.5px] font-semibold flex items-center gap-1.5">
                              <ShieldAlert size={13} />
                              {t("governance.blastRadiusTitle")}
                            </span>
                            <Badge tone={riskTone(validation.impact.riskLevel)}>
                              {t("governance.riskBadge", {
                                level: t(`governance.risk.${validation.impact.riskLevel}`, {
                                  defaultValue: validation.impact.riskLevel,
                                }),
                              })}
                            </Badge>
                          </div>
                          <div className="text-[11.5px]" style={{ color: "var(--text-muted)" }}>
                            {t("governance.blastRadiusStats", {
                              changes: validation.impact.changes?.length ?? 0,
                              breaking: validation.impact.breakingCount,
                              impacted: validation.impact.impacted?.length ?? 0,
                            })}
                          </div>
                          {validation.impact.changes && validation.impact.changes.length > 0 && (
                            <div className="flex flex-col gap-1 max-h-[140px] overflow-y-auto">
                              {validation.impact.changes.map((c, idx) => (
                                <div
                                  key={idx}
                                  className="flex items-center justify-between gap-2 rounded border px-2 py-1 text-[11px]"
                                  style={{ borderColor: "var(--border-subtle)" }}
                                >
                                  <span className="font-mono-num truncate">{c.path}</span>
                                  <Badge tone={c.breaking ? "red" : "blue"}>
                                    {t(`governance.schemaChangeKind.${c.kind}`, { defaultValue: c.kind })}
                                  </Badge>
                                </div>
                              ))}
                            </div>
                          )}
                        </div>
                      )}
                    </>
                  )}
                </CardBody>
              </Card>
            )}

            {rightTab === "global-diff" && (
              <Card>
                <CardHeader
                  title={t("governance.globalDiffTitle")}
                  action={
                    <Button
                      size="xs"
                      icon={<RefreshCw size={11} />}
                      loading={globalDiffLoading}
                      onClick={() => void loadGlobalDiffForBranch(selectedBranch)}
                    />
                  }
                />
                <CardBody className="flex flex-col gap-3 text-[12px]">
                  {globalDiffLoading && !globalDiff ? (
                    <div className="py-6 text-center">
                      <Spinner />
                    </div>
                  ) : !globalDiff ? (
                    <EmptyState title={t("governance.globalDiffEmpty")} />
                  ) : (
                    <>
                      <div className="flex items-center justify-between">
                        <Badge tone="blue" mono>
                          {t("governance.globalDiffHeader", {
                            head: globalDiff.headVersion,
                            main: globalDiff.mainVersion,
                          })}
                        </Badge>
                      </div>
                      {(globalDiff.conflicts?.length ?? 0) > 0 && (
                        <Callout
                          tone="danger"
                          title={t("governance.globalDiffConflictsTitle", { count: globalDiff.conflicts?.length ?? 0 })}
                        >
                          {(globalDiff.conflicts ?? []).map((cf, i) => (
                            <div key={i}>
                              {t(`governance.assetKind.${cf.assetKind}`, { defaultValue: cf.assetKind })} ·{" "}
                              <span className="font-mono-num">{cf.name}</span>: {cf.reason}
                            </div>
                          ))}
                        </Callout>
                      )}
                      <div>
                        <div className="font-semibold mb-1">
                          {t("governance.globalDiffSchema", { count: globalDiff.changeset?.changes?.length ?? 0 })}
                        </div>
                        {(globalDiff.changeset?.changes ?? []).length === 0 ? (
                          <div className="text-[11.5px]" style={{ color: "var(--text-muted)" }}>
                            {t("common.empty")}
                          </div>
                        ) : (
                          <div className="flex flex-col gap-1 max-h-[120px] overflow-y-auto">
                            {(globalDiff.changeset?.changes ?? []).map((c, i) => (
                              <div key={i} className="flex items-center justify-between gap-2 text-[11px]">
                                <span className="font-mono-num truncate">{c.path}</span>
                                <Badge tone={c.breaking ? "red" : "blue"}>
                                  {t(`governance.schemaChangeKind.${c.kind}`, { defaultValue: c.kind })}
                                </Badge>
                              </div>
                            ))}
                          </div>
                        )}
                      </div>
                      {[
                        {
                          title: t("governance.globalDiffPipelines", { count: globalDiff.pipelines?.length ?? 0 }),
                          items: globalDiff.pipelines ?? [],
                        },
                        {
                          title: t("governance.globalDiffRuntimes", { count: globalDiff.runtimes?.length ?? 0 }),
                          items: globalDiff.runtimes ?? [],
                        },
                        {
                          title: t("governance.globalDiffCodeRules", { count: globalDiff.codeRules?.length ?? 0 }),
                          items: globalDiff.codeRules ?? [],
                        },
                      ].map((group) => (
                        <div key={group.title} className="pt-2 border-t" style={{ borderColor: "var(--border-subtle)" }}>
                          <div className="font-semibold mb-1">{group.title}</div>
                          {group.items.length === 0 ? (
                            <div className="text-[11.5px]" style={{ color: "var(--text-muted)" }}>
                              {t("common.empty")}
                            </div>
                          ) : (
                            group.items.map((it) => (
                              <div key={`${it.assetKind}:${it.name}`} className="flex items-center justify-between gap-2 text-[11px]">
                                <span className="font-mono-num truncate">{it.displayName || it.name}</span>
                                <Badge tone={it.conflict ? "red" : changeKindTone(it.changeKind)}>
                                  {t(`governance.changeKind.${it.changeKind}`, { defaultValue: it.changeKind })}
                                </Badge>
                              </div>
                            ))
                          )}
                        </div>
                      ))}
                      {(globalDiff.linkedIcebergDatasets?.length ?? 0) > 0 && (
                        <div className="pt-2 border-t" style={{ borderColor: "var(--border-subtle)" }}>
                          <div className="font-semibold mb-1">
                            {t("governance.globalDiffIceberg", { count: globalDiff.linkedIcebergDatasets.length })}
                          </div>
                          <div className="flex flex-wrap gap-1">
                            {globalDiff.linkedIcebergDatasets.map((ds) => (
                              <Badge key={ds} tone="ai" mono>
                                {ds}
                              </Badge>
                            ))}
                          </div>
                        </div>
                      )}
                    </>
                  )}
                </CardBody>
              </Card>
            )}

            {rightTab === "audit" && (
              <Card>
                <CardHeader
                  title={
                    <span className="flex items-center gap-1.5">
                      <History size={13} />
                      {t("governance.auditCardTitle")}
                    </span>
                  }
                />
                <CardBody className="py-2">
                  {auditEntries.length === 0 ? (
                    <EmptyState title={t("governance.auditEmpty")} />
                  ) : (
                    <div className="flex flex-col gap-2 max-h-[460px] overflow-y-auto">
                      {auditEntries.map((e) => (
                        <div
                          key={e.id}
                          className="rounded-lg border p-2.5 text-[11.5px] flex flex-col gap-1"
                          style={{ borderColor: "var(--border-subtle)" }}
                        >
                          <div className="flex items-center justify-between gap-2">
                            <div className="flex items-center gap-1.5 min-w-0">
                              <Badge tone={auditActionTone(e.action)}>
                                {t(`governance.auditAction.${e.action}`, { defaultValue: e.action })}
                              </Badge>
                              <span className="font-mono-num font-semibold truncate">{e.branch}</span>
                            </div>
                            <span className="text-[10.5px] font-mono-num" style={{ color: "var(--text-muted)" }}>
                              {e.actor || "system"}
                            </span>
                          </div>
                          <div style={{ color: "var(--text-secondary)" }}>{e.summary}</div>
                          <div className="text-[10px] font-mono-num" style={{ color: "var(--text-muted)" }}>
                            {new Date(e.createdAt).toLocaleString()}
                          </div>
                        </div>
                      ))}
                    </div>
                  )}
                </CardBody>
              </Card>
            )}
          </div>
        </div>
      )}

      {/* Quick YAML Scaffold Modal */}
      <Modal
        open={scaffoldOpen}
        onClose={() => setScaffoldOpen(false)}
        title={t("governance.scaffoldModalTitle")}
        footer={
          <>
            <Button onClick={() => setScaffoldOpen(false)}>{t("common.cancel")}</Button>
            <Button variant="primary" onClick={handleAddScaffoldFile} data-testid="studio-scaffold-confirm">
              {t("governance.scaffoldConfirm")}
            </Button>
          </>
        }
      >
        <div className="flex flex-col gap-3">
          <div>
            <FieldLabel>{t("governance.scaffoldTemplateKind")}</FieldLabel>
            <SegmentedControl
              value={scaffoldKind}
              onChange={(k) => {
                setScaffoldKind(k);
                if (k === "objectView") setScaffoldPath("views/studio-view.yaml");
                else if (k === "workshopApp") setScaffoldPath("views/studio-workbench.yaml");
                else if (k === "objectType") setScaffoldPath("object-types/new-entity.yaml");
                else setScaffoldPath("views/custom.yaml");
              }}
              options={[
                { value: "objectView", label: t("governance.scaffoldKindObjectView") },
                { value: "workshopApp", label: t("governance.scaffoldKindWorkshopApp") },
                { value: "objectType", label: t("governance.scaffoldKindObjectType") },
                { value: "blank", label: t("governance.scaffoldKindBlank") },
              ]}
            />
          </div>
          <div>
            <FieldLabel required>{t("governance.scaffoldFilePath")}</FieldLabel>
            <Input value={scaffoldPath} onChange={(e) => setScaffoldPath(e.target.value)} className="font-mono-num" />
          </div>
          {scaffoldKind !== "blank" && (
            <div>
              <FieldLabel required>{t("governance.scaffoldApiName")}</FieldLabel>
              <Input value={scaffoldApiName} onChange={(e) => setScaffoldApiName(e.target.value)} className="font-mono-num" />
            </div>
          )}
          {(scaffoldKind === "objectView" || scaffoldKind === "workshopApp") && (
            <div>
              <FieldLabel>{t("governance.scaffoldTargetType")}</FieldLabel>
              <Input value={scaffoldTargetOT} onChange={(e) => setScaffoldTargetOT(e.target.value)} className="font-mono-num" />
            </div>
          )}
        </div>
      </Modal>

      {/* Git Patch Preview Modal */}
      <Modal
        open={Boolean(patchModal)}
        onClose={() => setPatchModal(null)}
        title={patchModal ? t("governance.patchModalTitle", { filename: patchModal.filename }) : t("governance.btnExportPatch")}
        width={760}
        footer={
          patchModal && (
            <>
              <Button
                onClick={() => {
                  void navigator.clipboard?.writeText(patchModal.text);
                  toast(t("governance.patchCopied"), { tone: "success" });
                }}
              >
                {t("governance.copyPatch")}
              </Button>
              <Button
                variant="primary"
                icon={<Download size={13} />}
                onClick={() => triggerDownload(patchModal.blob, patchModal.filename)}
              >
                {t("governance.downloadPatch")}
              </Button>
            </>
          )
        }
      >
        <pre
          className="rounded-lg border p-3 font-mono-num text-[11.5px] overflow-auto max-h-[440px] whitespace-pre"
          style={{ background: "var(--bg-surface-muted)", borderColor: "var(--border-subtle)" }}
        >
          {patchModal?.text || t("governance.patchEmpty")}
        </pre>
      </Modal>

      {/* Draft-Branch-Only HyperAuto Discovery & Bootstrap Modal */}
      {selectedBranch && selectedBranch !== "main" && (
        <BranchHyperAutoModal
          open={hyperAutoOpen}
          onClose={() => setHyperAutoOpen(false)}
          session={session}
          ontology={ontology}
          branch={selectedBranch}
          branchFiles={files}
          onBootstrapped={(resp) => {
            toast(
              t("hyperAuto.appliedToast", { branch: selectedBranch, version: resp.savedVersion ?? 0 }),
              { tone: "success" },
            );
            void loadWorkspaceMeta();
            void loadFilesForBranch(selectedBranch);
            void loadGlobalDiffForBranch(selectedBranch);
            if (activeGlobalBranch === selectedBranch) {
              onOntologyUpdated?.();
            }
          }}
        />
      )}

      {/* Draft-Branch-Only YAML Modeling Copilot Modal */}
      {selectedBranch && selectedBranch !== "main" && (
        <BranchModelingCopilotModal
          open={copilotOpen}
          onClose={() => setCopilotOpen(false)}
          session={session}
          branch={selectedBranch}
          onApplyToEditor={(proposedFiles, changedFiles) => {
            setFiles(proposedFiles);
            if (changedFiles.length > 0) {
              setSelectedPath(changedFiles[0]);
            }
            toast(t("modelingCopilot.appliedToast"), { tone: "success" });
          }}
        />
      )}

      {/* 3-Pane Conflict Resolver Modal */}
      {conflictModal && (
        <ConflictResolverModal
          open={Boolean(conflictModal)}
          onClose={() => setConflictModal(null)}
          session={session}
          branch={conflictModal.branch}
          mainVersion={conflictModal.mainVersion}
          conflicts={conflictModal.conflicts}
          onResolved={() => {
            void loadWorkspaceMeta();
            void loadFilesForBranch(selectedBranch);
          }}
        />
      )}
    </div>
  );
}
