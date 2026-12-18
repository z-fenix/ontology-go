import {
  AlertTriangle,
  CheckCircle2,
  Download,
  FileCode2,
  FileDiff,
  FilePlus2,
  GitBranch,
  GitMerge,
  History,
  LayoutGrid,
  Lock,
  Plus,
  RefreshCw,
  Save,
  ShieldAlert,
  Trash2,
  XCircle,
} from "lucide-react";
import { useCallback, useEffect, useMemo, useState } from "react";
import {
  closeBranch,
  createBranch,
  exportBranchBlob,
  getBranchFiles,
  listBranches,
  listStudioAudit,
  mergeBranch,
  publishBranchFiles,
  validateBranchFiles,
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
  SegmentedControl,
  Spinner,
  Textarea,
  useToast,
  type BadgeTone,
} from "../design-system";
import { getCurrentLocale } from "../i18n";
import { VisualWorkshopBuilder } from "../components/VisualWorkshopBuilder";
import { isWorkshopAppYaml } from "../utils/workshopYaml";
import type {
  BranchRecord,
  BranchValidateResult,
  CompiledOntology,
  SourceFile,
  StudioAuditEntry,
} from "../types";

interface ModelStudioViewProps {
  ontology: CompiledOntology;
  session: SessionConfig;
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
      return "green";
    case "BRANCH_EXPORT":
      return "ai";
    case "BRANCH_CLOSE":
      return "amber";
    case "BRANCH_SAVE":
      return "blue";
    default:
      return "neutral";
  }
}

export function ModelStudioView({ ontology, session, onOntologyUpdated }: ModelStudioViewProps) {
  const locale = getCurrentLocale();
  const isEn = locale === "en-US";
  const { toast } = useToast();

  const [branches, setBranches] = useState<BranchRecord[]>([]);
  const [auditEntries, setAuditEntries] = useState<StudioAuditEntry[]>([]);
  const [loading, setLoading] = useState(false);

  const [newBranchName, setNewBranchName] = useState("");
  const [creatingBranch, setCreatingBranch] = useState(false);

  const [selectedBranch, setSelectedBranch] = useState<string>("");
  const [files, setFiles] = useState<SourceFile[]>([]);
  const [originalMap, setOriginalMap] = useState<Record<string, string>>({});
  const [selectedPath, setSelectedPath] = useState<string>("");
  const [filesLoading, setFilesLoading] = useState(false);

  const [rightTab, setRightTab] = useState<"validate" | "audit">("validate");
  const [editorMode, setEditorMode] = useState<"source" | "visual">("source");
  const [validation, setValidation] = useState<BranchValidateResult | null>(null);
  const [busyAction, setBusyAction] = useState<string>("");

  // New file scaffold modal
  const [scaffoldOpen, setScaffoldOpen] = useState(false);
  const [scaffoldKind, setScaffoldKind] = useState<"objectView" | "workshopApp" | "objectType" | "blank">("objectView");
  const [scaffoldPath, setScaffoldPath] = useState("views/custom-view.yaml");
  const [scaffoldApiName, setScaffoldApiName] = useState("customObjectView");
  const [scaffoldTargetOT, setScaffoldTargetOT] = useState(() => Object.keys(ontology.objectTypes ?? {})[0] || "Aircraft");

  // Patch preview modal
  const [patchModal, setPatchModal] = useState<{ filename: string; text: string; blob: Blob } | null>(null);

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
        if (prev && bs.some((b) => b.name === prev)) return prev;
        const firstOpen = bs.find((b) => b.status === "OPEN");
        return firstOpen?.name ?? bs[0]?.name ?? "";
      });
    } finally {
      setLoading(false);
    }
  }, [session]);

  useEffect(() => {
    void loadWorkspaceMeta();
  }, [loadWorkspaceMeta]);

  const loadFilesForBranch = useCallback(
    async (branchName: string) => {
      if (!branchName) {
        setFiles([]);
        setOriginalMap({});
        setSelectedPath("");
        setValidation(null);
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
      } catch (e) {
        toast(isEn ? "Failed to load branch files" : "加载分支源文件失败", {
          tone: "danger",
          detail: (e as Error).message,
        });
      } finally {
        setFilesLoading(false);
      }
    },
    [isEn, session, toast],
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
      toast(isEn ? `Created draft branch "${created.name}"` : `已创建建模草稿分支「${created.name}」`, {
        tone: "success",
      });
      await loadWorkspaceMeta();
      setSelectedBranch(created.name);
    } catch (e) {
      toast(isEn ? "Create branch failed" : "创建分支失败", { tone: "danger", detail: (e as Error).message });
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
        toast(isEn ? "Schema & compiler validation passed" : "JSON Schema 与语义编译校验全部通过", { tone: "success" });
      } else {
        toast(isEn ? "Validation found issues" : "校验发现错误，请查看右侧诊断", { tone: "warning" });
      }
    } catch (e) {
      toast(isEn ? "Validation request failed" : "校验请求失败", { tone: "danger", detail: (e as Error).message });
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
      toast(
        isEn ? `Saved draft head v${res.version} on "${selectedBranch}"` : `草稿已保存至分支「${selectedBranch}」v${res.version}`,
        { tone: "success" },
      );
      await loadWorkspaceMeta();
      // Auto-run validate after save so Blast Radius stays fresh.
      const v = await validateBranchFiles(session, selectedBranch, files).catch(() => null);
      if (v) setValidation(v);
    } catch (e) {
      toast(isEn ? "Save draft failed" : "保存分支草稿失败", { tone: "danger", detail: (e as Error).message });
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
        toast(isEn ? `Downloaded ${res.filename}` : `已导出归档 ${res.filename}`, { tone: "success" });
      }
      await loadWorkspaceMeta();
    } catch (e) {
      toast(isEn ? "Export failed" : "导出失败", { tone: "danger", detail: (e as Error).message });
    } finally {
      setBusyAction("");
    }
  };

  const handleMerge = async () => {
    if (!selectedBranch || isReadOnly) return;
    if (dirtyCount > 0) {
      toast(isEn ? "Please save your draft changes before merging" : "合并前请先点击「保存到分支」提交当前草稿修改", {
        tone: "warning",
      });
      return;
    }
    setBusyAction("merge");
    try {
      const res = await mergeBranch(session, selectedBranch);
      if (res.conflicts && res.conflicts.length > 0) {
        toast(
          isEn
            ? `Merge blocked by ${res.conflicts.length} file conflict(s)`
            : `存在 ${res.conflicts.length} 个文件合并冲突，已中止发布`,
          { tone: "danger" },
        );
      } else {
        toast(
          isEn
            ? `Merged "${selectedBranch}" into main v${res.publish?.version ?? ""}`
            : `分支「${selectedBranch}」已合并发布至生产主干 v${res.publish?.version ?? ""}`,
          { tone: "success" },
        );
        await loadWorkspaceMeta();
        onOntologyUpdated?.();
      }
    } catch (e) {
      toast(isEn ? "Merge failed" : "合并主干失败", { tone: "danger", detail: (e as Error).message });
    } finally {
      setBusyAction("");
    }
  };

  const handleCloseBranch = async () => {
    if (!selectedBranch || isReadOnly) return;
    setBusyAction("close");
    try {
      await closeBranch(session, selectedBranch);
      toast(isEn ? `Closed branch "${selectedBranch}"` : `已归档关闭草稿分支「${selectedBranch}」`, { tone: "info" });
      await loadWorkspaceMeta();
    } catch (e) {
      toast(isEn ? "Close branch failed" : "关闭分支失败", { tone: "danger", detail: (e as Error).message });
    } finally {
      setBusyAction("");
    }
  };

  const handleAddScaffoldFile = () => {
    const cleanPath = scaffoldPath.trim().replace(/^\/+/, "");
    if (!cleanPath || files.some((f) => f.path === cleanPath)) {
      toast(isEn ? "Invalid or duplicate file path" : "文件路径为空或已存在", { tone: "warning" });
      return;
    }
    const ot = ontology.objectTypes[scaffoldTargetOT];
    const pkProp = ot?.primaryKey || "id";
    const sampleProps = (ot?.propertyOrder ?? [pkProp]).slice(0, 4);
    let template = "";
    if (scaffoldKind === "objectView") {
      template = `objectViews:
  - apiName: ${scaffoldApiName}
    displayName: ${scaffoldTargetOT} 自定义 360° 视图
    objectType: ${scaffoldTargetOT}
    isDefault: false
    headerKpis:
      - label: 主键标识
        property: ${pkProp}
        format: text
    propertyGroups:
      - title: 基础属性组
        columns: 2
        properties: [${sampleProps.join(", ")}]
    includeActionLogs: true
`;
    } else if (scaffoldKind === "workshopApp") {
      template = `workshopApps:
  - apiName: ${scaffoldApiName}
    displayName: ${scaffoldTargetOT} 声明式运营台
    description: 通过 Model Studio 创建的响应式低代码工作台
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
        title: 对象总数
        colSpan: 12
        inputVariable: itemsSet
        metric: { op: count, tone: blue }
      - id: itemsTable
        kind: object_table
        title: ${scaffoldTargetOT} 清单
        colSpan: 7
        inputVariable: itemsSet
        outputVariable: selectedItem
        columns: [${sampleProps.join(", ")}]
      - id: itemInspector
        kind: object_view
        title: 选中对象详情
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
      template = `# Declarative YAML file\n`;
    }
    setFiles((prev) => [...prev, { path: cleanPath, content: template }].sort((a, b) => a.path.localeCompare(b.path)));
    setSelectedPath(cleanPath);
    setScaffoldOpen(false);
  };

  return (
    <div className="flex flex-col gap-4" data-testid="model-studio-view">
      {/* Main-trunk protection guardrail banner */}
      <Callout
        tone="info"
        title={
          isEn
            ? `Branch-Only Model Studio · Main Trunk (${ontology.apiName} v${ontology.version}) is Strictly Protected`
            : `混合建模工作室（分支沙箱模式）· 生产主干 (${ontology.apiName} v${ontology.version}) 已开启写保护`
        }
      >
        <div className="flex flex-wrap items-center justify-between gap-2 text-[12px]">
          <span>
            {isEn
              ? "Production main cannot be edited directly in the browser. Create an isolated OPEN branch to author ObjectTypes, Properties, or declarative Views, verify live Blast Radius, then export a Git Patch or owner-merge into main."
              : "生产主干禁止浏览器直接修改；所有可视/YAML 建模变更均在独立 OPEN 草稿分支上执行实时编译与爆炸半径预检，可一键导出 Git Patch 提交 Code Review，或由本体所有者合并发布至主干。"}
          </span>
          <Badge tone="blue" mono>
            <Lock size={10} /> main · v{ontology.version} (RO)
          </Badge>
        </div>
      </Callout>

      {/* Main 3-column studio grid */}
      <div className="grid grid-cols-12 gap-4 items-start">
        {/* Column 1: Branches & File Explorer */}
        <div className="col-span-12 lg:col-span-3 flex flex-col gap-3">
          <Card>
            <CardHeader
              title={
                <span className="flex items-center gap-1.5">
                  <GitBranch size={14} style={{ color: "var(--accent)" }} />
                  {isEn ? "Draft Branches" : "建模草稿分支"}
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
                  placeholder={isEn ? "feat/new-view" : "输入分支名，如 feat/new-view"}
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
                  {isEn ? "Fork" : "创建"}
                </Button>
              </div>

              {branches.length === 0 ? (
                <div className="text-[12px] py-3 text-center" style={{ color: "var(--text-muted)" }}>
                  {isEn ? "No branches yet. Fork one from main above." : "暂无草稿分支，请在上方输入分支名从主干分叉。"}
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
                        className="w-full text-left rounded-lg border px-2.5 py-2 transition-colors flex items-center justify-between gap-2"
                        style={{
                          borderColor: active ? "var(--accent)" : "var(--border-subtle)",
                          background: active ? "var(--accent-soft)" : "transparent",
                        }}
                      >
                        <div className="min-w-0">
                          <div className="font-mono-num text-[12px] font-semibold truncate">{b.name}</div>
                          <div className="text-[10.5px]" style={{ color: "var(--text-muted)" }}>
                            base v{b.baseVersion} · head v{b.headVersion}
                          </div>
                        </div>
                        <Badge tone={branchTone(b.status)} className="text-[10px]">
                          {b.status}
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
                  {isEn ? "Branch YAML Files" : "分支 YAML 文件树"}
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
                    {isEn ? "New" : "新建"}
                  </Button>
                )
              }
            />
            <CardBody className="py-2">
              {filesLoading ? (
                <div className="py-6 text-center"><Spinner /></div>
              ) : files.length === 0 ? (
                <div className="text-[12px] py-4 text-center" style={{ color: "var(--text-muted)" }}>
                  {isEn ? "Select or create a branch to inspect YAML files." : "请先创建或选择一个草稿分支。"}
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
                          {dirty && <span className="h-2 w-2 rounded-full bg-amber-500" title="Modified" />}
                          {!isReadOnly && f.path !== "ontology.yaml" && (
                            <button
                              type="button"
                              className="opacity-60 hover:opacity-100 p-0.5"
                              title={isEn ? "Remove file" : "删除文件"}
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
                    {activeFile ? activeFile.path : isEn ? "No file selected" : "未选择文件"}
                  </span>
                  {dirtyCount > 0 && (
                    <Badge tone="amber">{isEn ? `${dirtyCount} unsaved` : `${dirtyCount} 处未保存`}</Badge>
                  )}
                  {isReadOnly && activeBranchObj && (
                    <Badge tone="neutral">
                      <Lock size={10} /> {activeBranchObj.status}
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
                      { value: "source", label: isEn ? "YAML Source" : "YAML 源码" },
                      { value: "visual", label: isEn ? "Visual Builder" : "可视化构建" },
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
                  {isEn ? "Validate & Blast Radius" : "实时校验 & 爆炸半径"}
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
                  {isEn ? "Save Draft" : "保存到分支"}
                </Button>
                <Button
                  size="xs"
                  icon={<FileDiff size={12} />}
                  disabled={!selectedBranch}
                  loading={busyAction === "export-patch"}
                  onClick={() => void handleExport("patch")}
                  data-testid="studio-export-patch-btn"
                >
                  {isEn ? "Git Patch" : "导出 Git Patch"}
                </Button>
                <Button
                  size="xs"
                  icon={<Download size={12} />}
                  disabled={!selectedBranch}
                  loading={busyAction === "export-tar.gz"}
                  onClick={() => void handleExport("tar.gz")}
                >
                  .tar.gz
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
                  {isEn ? "Merge to Main" : "合并发布至主干"}
                </Button>
                {!isReadOnly && (
                  <Button
                    size="xs"
                    variant="danger"
                    icon={<XCircle size={12} />}
                    loading={busyAction === "close"}
                    onClick={() => void handleCloseBranch()}
                  >
                    {isEn ? "Close" : "关闭分支"}
                  </Button>
                )}
                {activeFile && isWorkshopAppYaml(activeFile.content) && (
                  <Badge tone="ai">
                    <LayoutGrid size={10} /> {isEn ? "WorkshopApp Visual Sync" : "WorkshopApp 双向可视化"}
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
                  title={isEn ? "Create or select a draft branch" : "请创建或选择一个建模草稿分支"}
                  description={
                    isEn
                      ? "All YAML edits stay isolated on your draft branch until exported or merged."
                      : "所有编辑内容仅保存在草稿分支，不会影响线上生产主干表结构与运行态数据。"
                  }
                />
              )}
            </CardBody>
          </Card>
        </div>

        {/* Column 3: Live Diagnostics, Blast Radius & Governance Audit */}
        <div
          className={
            editorMode === "visual" && activeFile && isWorkshopAppYaml(activeFile.content)
              ? "col-span-12 flex flex-col gap-3"
              : "col-span-12 lg:col-span-4 flex flex-col gap-3"
          }
        >
          <SegmentedControl
            value={rightTab}
            onChange={setRightTab}
            options={[
              { value: "validate", label: isEn ? "Validate & Blast Radius" : "编译校验与爆炸半径" },
              { value: "audit", label: isEn ? `Studio Audit (${auditEntries.length})` : `审计日志 (${auditEntries.length})` },
            ]}
          />

          {rightTab === "validate" && (
            <Card>
              <CardHeader
                title={isEn ? "Live Compiler & Impact Report" : "实时编译器与影响面预检"}
                action={
                  validation ? (
                    <Badge tone={validation.valid ? "green" : "red"}>
                      {validation.valid ? (isEn ? "VALID" : "校验通过") : (isEn ? "ERRORS" : "存在错误")}
                    </Badge>
                  ) : undefined
                }
              />
              <CardBody className="flex flex-col gap-3">
                {!validation ? (
                  <EmptyState
                    title={isEn ? "Run live validation" : "点击「实时校验 & 爆炸半径」"}
                    description={
                      isEn
                        ? "Runs JSON Schema (SCH001), semantic compiler (VW001–VW004), diff against main, and full field-level lineage blast radius."
                        : "实时运行 JSON Schema 校验、本体语义编译、与生产主干对比 Diff 以及全链路血缘爆炸半径评估。"
                    }
                  />
                ) : (
                  <>
                    {/* Summary Chips */}
                    {validation.summary && (
                      <div className="grid grid-cols-3 gap-2 text-center">
                        {Object.entries(validation.summary).map(([k, v]) => (
                          <div
                            key={k}
                            className="rounded-lg border px-2 py-1.5"
                            style={{ borderColor: "var(--border-subtle)", background: "var(--bg-surface-muted)" }}
                          >
                            <div className="text-[10px] truncate" style={{ color: "var(--text-muted)" }}>{k}</div>
                            <div className="font-mono-num font-bold text-[14px]">{v}</div>
                          </div>
                        ))}
                      </div>
                    )}

                    {/* Diagnostics */}
                    <div>
                      <div className="text-[11.5px] font-semibold mb-1.5 flex items-center gap-1.5">
                        <AlertTriangle size={12} />
                        {isEn ? "Diagnostics" : "编译诊断"} ({validation.diagnostics?.length ?? 0})
                      </div>
                      {(validation.diagnostics?.length ?? 0) === 0 ? (
                        <Callout tone="success">
                          {isEn ? "0 errors, 0 warnings." : "0 个错误，0 个告警，结构完全合法。"}
                        </Callout>
                      ) : (
                        <div className="flex flex-col gap-1.5 max-h-[180px] overflow-y-auto">
                          {(validation.diagnostics ?? []).map((d, idx) => (
                            <div
                              key={idx}
                              className="rounded-lg border p-2 text-[11.5px]"
                              style={{ borderColor: "var(--border-subtle)" }}
                            >
                              <div className="flex items-center gap-1.5 mb-0.5">
                                <Badge tone={d.severity === "error" ? "red" : "amber"} mono>{d.code}</Badge>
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

                    {/* Blast Radius Impact */}
                    {validation.impact && (
                      <div className="border-t pt-3 flex flex-col gap-2" style={{ borderColor: "var(--border-subtle)" }}>
                        <div className="flex items-center justify-between">
                          <span className="text-[11.5px] font-semibold flex items-center gap-1.5">
                            <ShieldAlert size={13} />
                            {isEn ? "Blast Radius vs Main" : "对生产主干爆炸半径"}
                          </span>
                          <Badge tone={riskTone(validation.impact.riskLevel)} mono>
                            RISK: {validation.impact.riskLevel}
                          </Badge>
                        </div>
                        <div className="text-[11.5px]" style={{ color: "var(--text-muted)" }}>
                          {isEn
                            ? `Changes: ${validation.impact.changes?.length ?? 0} · Breaking: ${validation.impact.breakingCount} · Downstream Impacted: ${validation.impact.impacted?.length ?? 0}`
                            : `变更数：${validation.impact.changes?.length ?? 0} · 破坏性变更：${validation.impact.breakingCount} · 下游受影响节点：${validation.impact.impacted?.length ?? 0}`}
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
                                <Badge tone={c.breaking ? "red" : "blue"} mono>
                                  {c.kind}
                                </Badge>
                              </div>
                            ))}
                          </div>
                        )}
                        {validation.impact.impactedByKind && Object.keys(validation.impact.impactedByKind).length > 0 && (
                          <div className="flex flex-wrap gap-1.5 pt-1">
                            {Object.entries(validation.impact.impactedByKind).map(([kind, labels]) => (
                              <Badge key={kind} tone="amber" mono>
                                {kind}: {labels.length}
                              </Badge>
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

          {rightTab === "audit" && (
            <Card>
              <CardHeader
                title={
                  <span className="flex items-center gap-1.5">
                    <History size={13} />
                    {isEn ? "Branch Governance Audit Log" : "建模工作室治理审计日志"}
                  </span>
                }
              />
              <CardBody className="py-2">
                {auditEntries.length === 0 ? (
                  <EmptyState title={isEn ? "No audit entries yet" : "暂无建模审计记录"} />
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
                            <Badge tone={auditActionTone(e.action)} mono>{e.action}</Badge>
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

      {/* Quick YAML Scaffold Modal */}
      <Modal
        open={scaffoldOpen}
        onClose={() => setScaffoldOpen(false)}
        title={isEn ? "Add YAML File to Draft Branch" : "向草稿分支新增建模 YAML 文件"}
        footer={
          <>
            <Button onClick={() => setScaffoldOpen(false)}>{isEn ? "Cancel" : "取消"}</Button>
            <Button variant="primary" onClick={handleAddScaffoldFile} data-testid="studio-scaffold-confirm">
              {isEn ? "Create File" : "生成模板文件"}
            </Button>
          </>
        }
      >
        <div className="flex flex-col gap-3">
          <div>
            <FieldLabel>{isEn ? "Template Kind" : "模板类型"}</FieldLabel>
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
                { value: "objectView", label: "ObjectView" },
                { value: "workshopApp", label: "WorkshopApp" },
                { value: "objectType", label: "ObjectType" },
                { value: "blank", label: isEn ? "Blank" : "空白" },
              ]}
            />
          </div>
          <div>
            <FieldLabel required>{isEn ? "File Path (relative)" : "相对文件路径"}</FieldLabel>
            <Input value={scaffoldPath} onChange={(e) => setScaffoldPath(e.target.value)} className="font-mono-num" />
          </div>
          {scaffoldKind !== "blank" && (
            <div>
              <FieldLabel required>apiName</FieldLabel>
              <Input value={scaffoldApiName} onChange={(e) => setScaffoldApiName(e.target.value)} className="font-mono-num" />
            </div>
          )}
          {(scaffoldKind === "objectView" || scaffoldKind === "workshopApp") && (
            <div>
              <FieldLabel>{isEn ? "Target ObjectType" : "绑定对象类型"}</FieldLabel>
              <Input value={scaffoldTargetOT} onChange={(e) => setScaffoldTargetOT(e.target.value)} className="font-mono-num" />
            </div>
          )}
        </div>
      </Modal>

      {/* Git Patch Preview Modal */}
      <Modal
        open={Boolean(patchModal)}
        onClose={() => setPatchModal(null)}
        title={patchModal ? `Git Patch · ${patchModal.filename}` : "Git Patch"}
        width={760}
        footer={
          patchModal && (
            <>
              <Button
                onClick={() => {
                  void navigator.clipboard?.writeText(patchModal.text);
                  toast(isEn ? "Patch copied to clipboard" : "Patch 内容已复制到剪贴板", { tone: "success" });
                }}
              >
                {isEn ? "Copy Patch" : "复制 Patch"}
              </Button>
              <Button
                variant="primary"
                icon={<Download size={13} />}
                onClick={() => triggerDownload(patchModal.blob, patchModal.filename)}
              >
                {isEn ? "Download .patch" : "下载 .patch 文件"}
              </Button>
            </>
          )
        }
      >
        <pre
          className="rounded-lg border p-3 font-mono-num text-[11.5px] overflow-auto max-h-[440px] whitespace-pre"
          style={{ background: "var(--bg-surface-muted)", borderColor: "var(--border-subtle)" }}
        >
          {patchModal?.text || (isEn ? "(No textual differences vs active main)" : "（与当前生产主干无文件文本差异）")}
        </pre>
      </Modal>
    </div>
  );
}
