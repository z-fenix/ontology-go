import {
  Clock,
  Database,
  Eye,
  GitBranch,
  GitMerge,
  Layers,
  Lock,
  Plus,
  RefreshCw,
  RotateCcw,
  Trash2,
} from "lucide-react";
import { useCallback, useEffect, useState } from "react";
import { useTranslation } from "react-i18next";
import {
  createDataset,
  createDatasetBranch,
  deleteDataset,
  getDatasetDetail,
  listDatasets,
  mergeDatasetBranch,
  previewDataset,
  rollbackDataset,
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
  Select,
  Spinner,
  useToast,
} from "../design-system";
import { MaterializationAndTTLPanel } from "../components/MaterializationAndTTLPanel";
import { getCurrentLocale } from "../i18n";
import { translateApiError } from "../i18n/ontology";
import type {
  CompiledOntology,
  DatasetBranch,
  DatasetDetailResponse,
  DatasetPreviewResult,
  DatasetRecord,
  DatasetSnapshot,
} from "../types";

interface IcebergDatasetCenterProps {
  session: SessionConfig;
  ontology?: CompiledOntology;
  onDatasetsChanged?: (datasets: DatasetRecord[]) => void;
}

export function IcebergDatasetCenter({ session, ontology, onDatasetsChanged }: IcebergDatasetCenterProps) {
  const { t, i18n } = useTranslation();
  const isEn = (i18n.language || getCurrentLocale()) === "en-US";
  const { toast } = useToast();
  const [centerTab, setCenterTab] = useState<"datasets" | "materializations">("datasets");

  const fmtPolicy = (p?: string) => {
    if (isEn) return p || "STRICT";
    return p === "ADD_COLUMNS" ? "自动加列" : "严格校验";
  };
  const fmtRefType = (refType?: string) => {
    if (isEn) return refType || "branch";
    return refType === "tag" ? "标签" : "分支";
  };
  const fmtOperation = (op?: string) => {
    const v = (op || "append").toLowerCase();
    if (isEn) return v;
    if (v === "overwrite") return "覆写";
    if (v === "replace") return "替换";
    if (v === "delete") return "删除";
    return "追加";
  };

  const [datasets, setDatasets] = useState<DatasetRecord[]>([]);
  const [loading, setLoading] = useState(false);
  const [selectedName, setSelectedName] = useState<string>("");
  const [detail, setDetail] = useState<DatasetDetailResponse | null>(null);
  const [loadingDetail, setLoadingDetail] = useState(false);

  const [activeBranch, setActiveBranch] = useState<string>("main");
  const [preview, setPreview] = useState<DatasetPreviewResult | null>(null);
  const [previewError, setPreviewError] = useState<string>("");
  const [loadingPreview, setLoadingPreview] = useState(false);

  // Create dataset modal
  const [createOpen, setCreateOpen] = useState(false);
  const [newName, setNewName] = useState("");
  const [newDisplay, setNewDisplay] = useState("");
  const [newDesc, setNewDesc] = useState("");
  const [newPolicy, setNewPolicy] = useState<"STRICT" | "ADD_COLUMNS">("ADD_COLUMNS");
  const [newMarkings, setNewMarkings] = useState("");
  const [creating, setCreating] = useState(false);

  // Branch create modal
  const [branchModalOpen, setBranchModalOpen] = useState(false);
  const [newBranchName, setNewBranchName] = useState("");
  const [newBranchSnapId, setNewBranchSnapId] = useState<string>("");
  const [branchBusy, setBranchBusy] = useState(false);

  // Rollback confirm modal
  const [rollbackTarget, setRollbackTarget] = useState<DatasetSnapshot | null>(null);
  const [rollingBack, setRollingBack] = useState(false);

  const loadList = useCallback(async () => {
    setLoading(true);
    try {
      const items = await listDatasets(session);
      setDatasets(items);
      onDatasetsChanged?.(items);
      if (items.length > 0) {
        setSelectedName((prev) => (prev && items.some((d) => d.name === prev) ? prev : items[0].name));
      } else {
        setSelectedName("");
        setDetail(null);
      }
    } catch (e) {
      toast(isEn ? "Failed to load Iceberg datasets" : "加载数据集列表失败", {
        tone: "danger",
        detail: translateApiError(e, t),
      });
    } finally {
      setLoading(false);
    }
  }, [session, isEn, onDatasetsChanged, t, toast]);

  const loadDetail = useCallback(
    async (name: string) => {
      if (!name) return;
      setLoadingDetail(true);
      setPreviewError("");
      try {
        const res = await getDatasetDetail(session, name);
        setDetail(res);
        setActiveBranch(res.dataset.defaultBranch || "main");
      } catch (e) {
        toast(isEn ? "Failed to inspect dataset" : "读取数据集元数据失败", {
          tone: "danger",
          detail: translateApiError(e, t),
        });
      } finally {
        setLoadingDetail(false);
      }
    },
    [session, isEn, t, toast],
  );

  useEffect(() => {
    void loadList();
  }, [session.ontology]);

  useEffect(() => {
    if (selectedName) {
      setPreview(null);
      void loadDetail(selectedName);
    }
  }, [selectedName, loadDetail]);

  const handlePreview = async (opts: { branch?: string; snapshotId?: string } = {}) => {
    if (!selectedName) return;
    setLoadingPreview(true);
    setPreviewError("");
    try {
      const res = await previewDataset(session, selectedName, {
        branch: opts.snapshotId ? undefined : opts.branch ?? activeBranch,
        snapshotId: opts.snapshotId,
        limit: 50,
      });
      setPreview(res);
    } catch (e) {
      const msg = translateApiError(e, t);
      setPreviewError(msg);
      toast(isEn ? "Dataset preview denied or failed" : "数据集预览失败或权限受限", {
        tone: "danger",
        detail: msg,
      });
    } finally {
      setLoadingPreview(false);
    }
  };

  const handleCreateDataset = async () => {
    if (!newName.trim()) return;
    setCreating(true);
    try {
      const markings = newMarkings
        .split(",")
        .map((s) => s.trim())
        .filter(Boolean);
      const created = await createDataset(session, {
        name: newName.trim(),
        displayName: newDisplay.trim() || newName.trim(),
        description: newDesc.trim(),
        markings,
        schemaEvolutionPolicy: newPolicy,
      });
      setCreateOpen(false);
      setNewName("");
      setNewDisplay("");
      setNewDesc("");
      setNewMarkings("");
      await loadList();
      setSelectedName(created.name);
      toast(isEn ? `Created Iceberg dataset "${created.name}"` : `已创建数据集「${created.name}」`, {
        tone: "success",
      });
    } catch (e) {
      toast(isEn ? "Create dataset failed" : "创建数据集失败", {
        tone: "danger",
        detail: translateApiError(e, t),
      });
    } finally {
      setCreating(false);
    }
  };

  const handleCreateBranch = async () => {
    if (!selectedName || !newBranchName.trim()) return;
    setBranchBusy(true);
    try {
      const snapId = newBranchSnapId.trim() || undefined;
      await createDatasetBranch(session, selectedName, { branch: newBranchName.trim(), snapshotId: snapId });
      setBranchModalOpen(false);
      setNewBranchName("");
      setNewBranchSnapId("");
      await loadDetail(selectedName);
      toast(isEn ? "Iceberg branch created" : "已创建数据集分支", { tone: "success" });
    } catch (e) {
      toast(isEn ? "Create branch failed" : "创建分支失败", {
        tone: "danger",
        detail: translateApiError(e, t),
      });
    } finally {
      setBranchBusy(false);
    }
  };

  const handleMergeBranch = async (fromBranch: string) => {
    if (!selectedName) return;
    setBranchBusy(true);
    try {
      const res = await mergeDatasetBranch(session, selectedName, fromBranch, detail?.dataset.defaultBranch || "main");
      await loadDetail(selectedName);
      toast(
        isEn
          ? `Fast-Forward merged "${fromBranch}" → "${res.targetBranch}" (snapshot #${res.snapshotId})`
          : `已快进合并分支「${fromBranch}」→「${res.targetBranch}」（快照 #${res.snapshotId}）`,
        { tone: "success" },
      );
    } catch (e) {
      toast(isEn ? "Fast-Forward merge refused" : "快进合并被拒绝", {
        tone: "danger",
        detail: translateApiError(e, t),
      });
    } finally {
      setBranchBusy(false);
    }
  };

  const handleConfirmRollback = async () => {
    if (!selectedName || !rollbackTarget) return;
    setRollingBack(true);
    try {
      await rollbackDataset(session, selectedName, {
        snapshotId: rollbackTarget.snapshotId,
        targetBranch: activeBranch || "main",
      });
      setRollbackTarget(null);
      await loadDetail(selectedName);
      await handlePreview({ branch: activeBranch });
      toast(
        isEn
          ? `Rolled back "${activeBranch}" to snapshot #${rollbackTarget.snapshotId}`
          : `已将分支「${activeBranch}」回滚至快照 #${rollbackTarget.snapshotId}`,
        { tone: "success" },
      );
    } catch (e) {
      toast(isEn ? "Rollback failed" : "快照回滚失败", {
        tone: "danger",
        detail: translateApiError(e, t),
      });
    } finally {
      setRollingBack(false);
    }
  };

  const branches: DatasetBranch[] = detail?.branches ?? [];
  const snapshots: DatasetSnapshot[] = detail?.snapshots ?? [];

  return (
    <div className="flex flex-col gap-4" data-testid="iceberg-dataset-center">
      <div className="flex items-center justify-between gap-2 flex-wrap">
        <SegmentedControl
          value={centerTab}
          onChange={setCenterTab}
          options={[
            { value: "datasets", label: t("materialization.tabDatasets") },
            { value: "materializations", label: t("materialization.tabMaterializations") },
          ]}
        />
      </div>

      {centerTab === "materializations" ? (
        <MaterializationAndTTLPanel
          session={session}
          ontology={ontology}
          onDatasetsChanged={() => void loadList()}
        />
      ) : (
      <div className="grid grid-cols-12 gap-4">
      {/* Left: Registered Iceberg Datasets */}
      <div className="col-span-12 lg:col-span-3 flex flex-col gap-3">
        <Card>
          <CardHeader
            title={isEn ? `Iceberg Datasets (${datasets.length})` : `版本化数据集 (${datasets.length})`}
            action={
              <div className="flex items-center gap-1">
                <Button size="xs" icon={<RefreshCw size={11} />} onClick={() => void loadList()} />
                <Button
                  size="xs"
                  variant="primary"
                  icon={<Plus size={11} />}
                  onClick={() => setCreateOpen(true)}
                  data-testid="dataset-create-open-btn"
                >
                  {isEn ? "New" : "新建"}
                </Button>
              </div>
            }
          />
          <CardBody className="flex flex-col gap-2 max-h-[540px] overflow-y-auto">
            {loading ? (
              <Spinner />
            ) : datasets.length === 0 ? (
              <EmptyState
                icon={<Database size={22} />}
                title={isEn ? "No Iceberg datasets" : "暂无版本化数据集"}
                description={
                  isEn
                    ? "Create a dataset here or run a pipeline with an ICEBERG_DATASET output node."
                    : "可点击右上角新建，或在管道中配置版本化数据集目标节点自动创建。"
                }
              />
            ) : (
              datasets.map((d) => (
                <div
                  key={d.id}
                  onClick={() => setSelectedName(d.name)}
                  className="rounded-lg border px-2.5 py-2 cursor-pointer flex items-start justify-between gap-1.5"
                  style={{
                    borderColor: selectedName === d.name ? "var(--accent)" : "var(--border-subtle)",
                    background: selectedName === d.name ? "var(--accent-soft)" : "var(--bg-subtle)",
                  }}
                  data-testid={`dataset-item-${d.name}`}
                >
                  <div className="min-w-0 flex-1">
                    <div className="text-[12.5px] font-semibold truncate">{d.displayName || d.name}</div>
                    <div className="text-[10.5px] font-mono truncate mt-0.5" style={{ color: "var(--text-muted)" }}>
                      {d.name} · {fmtPolicy(d.schemaEvolutionPolicy)}
                    </div>
                    <div className="flex flex-wrap gap-1 mt-1">
                      {d.lastSnapshotId && d.lastSnapshotId !== "0" && (
                        <Badge tone="blue" mono>
                          #{String(d.lastSnapshotId).slice(-6)}
                        </Badge>
                      )}
                      {(d.markings ?? []).map((m) => (
                        <Badge key={m} tone="amber" mono>
                          {m}
                        </Badge>
                      ))}
                    </div>
                  </div>
                  <Button
                    size="xs"
                    variant="ghost"
                    icon={<Trash2 size={11} />}
                    onClick={async (e) => {
                      e.stopPropagation();
                      try {
                        await deleteDataset(session, d.name);
                        await loadList();
                        toast(isEn ? `Deleted "${d.name}"` : `已删除数据集「${d.name}」`, { tone: "success" });
                      } catch (err) {
                        toast(isEn ? "Delete failed" : "删除失败", {
                          tone: "danger",
                          detail: translateApiError(err, t),
                        });
                      }
                    }}
                  />
                </div>
              ))
            )}
          </CardBody>
        </Card>
      </div>

      {/* Right: Dataset Metadata, Branches, Snapshots & Time-Travel Preview */}
      <div className="col-span-12 lg:col-span-9 flex flex-col gap-4">
        {!detail ? (
          <Card>
            <CardBody className="py-10">
              {loadingDetail ? (
                <Spinner />
              ) : (
                <EmptyState
                  icon={<Layers size={26} />}
                  title={isEn ? "Select an Apache Iceberg dataset" : "选择左侧版本化数据集查看详情"}
                  description={
                    isEn
                      ? "Inspect table schema, snapshot timeline, isolated branches, Fast-Forward merges, rollback, and audited Time-Travel previews."
                      : "查看表结构、不可变快照时间轴、命名分支隔离与快进合并、一键回滚，以及受密级标记管控与等保读审计的历史回溯预览。"
                  }
                />
              )}
            </CardBody>
          </Card>
        ) : (
          <>
            {/* Overview & Branch Toolbar */}
            <Card>
              <CardBody className="py-3.5 flex flex-wrap items-center justify-between gap-3">
                <div className="min-w-0">
                  <div className="flex items-center gap-2 flex-wrap">
                    <h3 className="text-[15px] font-semibold m-0">{detail.dataset.displayName || detail.dataset.name}</h3>
                    <Badge tone="blue" mono>Iceberg v2</Badge>
                    <Badge tone="neutral" mono>{detail.dataset.catalogNamespace}.{detail.dataset.tableName}</Badge>
                    <Badge tone="green" mono={isEn}>{fmtPolicy(detail.dataset.schemaEvolutionPolicy)}</Badge>
                    {(detail.dataset.markings ?? []).map((m) => (
                      <Badge key={m} tone="amber" mono>
                        <Lock size={10} className="inline mr-1" />
                        {m}
                      </Badge>
                    ))}
                  </div>
                  {detail.dataset.warehouseLocation && (
                    <div className="text-[11px] font-mono mt-1 truncate" style={{ color: "var(--text-muted)" }}>
                      {detail.dataset.warehouseLocation}
                    </div>
                  )}
                </div>

                <div className="flex flex-wrap items-center gap-2">
                  <div className="flex items-center gap-1.5">
                    <GitBranch size={13} style={{ color: "var(--accent)" }} />
                    <Select
                      className="h-8 text-[12px] font-mono"
                      value={activeBranch}
                      onChange={(e) => setActiveBranch(e.target.value)}
                      data-testid="dataset-branch-select"
                    >
                      {branches.length === 0 ? (
                        <option value="main">main</option>
                      ) : (
                        branches.map((b) => (
                          <option key={b.name} value={b.name}>
                            {b.name}（{fmtRefType(b.type)}）· #{String(b.snapshotId).slice(-6)}
                          </option>
                        ))
                      )}
                    </Select>
                  </div>
                  <Button
                    size="sm"
                    icon={<GitBranch size={12} />}
                    onClick={() => setBranchModalOpen(true)}
                    data-testid="dataset-new-branch-btn"
                  >
                    {isEn ? "New Branch" : "新建分支"}
                  </Button>
                  {activeBranch && activeBranch !== (detail.dataset.defaultBranch || "main") && (
                    <Button
                      size="sm"
                      variant="primary"
                      icon={<GitMerge size={12} />}
                      loading={branchBusy}
                      onClick={() => void handleMergeBranch(activeBranch)}
                      data-testid="dataset-merge-branch-btn"
                    >
                      {isEn ? `Fast-Forward → ${detail.dataset.defaultBranch || "main"}` : `快进合并 → ${detail.dataset.defaultBranch || "main"}`}
                    </Button>
                  )}
                  <Button
                    size="sm"
                    variant="primary"
                    icon={<Eye size={12} />}
                    loading={loadingPreview}
                    onClick={() => void handlePreview({ branch: activeBranch })}
                    data-testid="dataset-preview-btn"
                  >
                    {isEn ? "Preview Data" : "预览数据"}
                  </Button>
                </div>
              </CardBody>
            </Card>

            {/* Schema & Snapshot Timeline */}
            <div className="grid grid-cols-12 gap-4">
              <div className="col-span-12 xl:col-span-4">
                <Card className="h-full">
                  <CardHeader title={isEn ? `Schema (${detail.schema?.length ?? 0} cols)` : `表结构（${detail.schema?.length ?? 0} 列）`} />
                  <CardBody className="max-h-[300px] overflow-y-auto p-0">
                    <table className="w-full text-[12px] border-collapse">
                      <thead>
                        <tr style={{ background: "var(--bg-subtle)", color: "var(--text-muted)" }}>
                          <th className="text-left px-3 py-2 font-mono">{isEn ? "ID" : "列号"}</th>
                          <th className="text-left px-3 py-2">{isEn ? "Column" : "字段名"}</th>
                          <th className="text-left px-3 py-2">{isEn ? "Type" : "数据类型"}</th>
                        </tr>
                      </thead>
                      <tbody>
                        {(detail.schema ?? []).map((f) => (
                          <tr key={f.id} className="border-t" style={{ borderColor: "var(--border-subtle)" }}>
                            <td className="px-3 py-1.5 font-mono text-[11px]" style={{ color: "var(--text-muted)" }}>{f.id}</td>
                            <td className="px-3 py-1.5 font-mono font-medium">{f.name}</td>
                            <td className="px-3 py-1.5 font-mono text-[11px]">{f.type}</td>
                          </tr>
                        ))}
                        {(detail.schema ?? []).length === 0 && (
                          <tr>
                            <td colSpan={3} className="px-3 py-5 text-center text-[12px]" style={{ color: "var(--text-muted)" }}>
                              {isEn ? "Schema will be inferred on first write." : "首次管道写入时自动推导并注册表结构。"}
                            </td>
                          </tr>
                        )}
                      </tbody>
                    </table>
                  </CardBody>
                </Card>
              </div>

              <div className="col-span-12 xl:col-span-8">
                <Card className="h-full">
                  <CardHeader
                    title={
                      <div className="flex items-center gap-1.5">
                        <Clock size={14} style={{ color: "var(--accent)" }} />
                        <span>{isEn ? `Snapshot Timeline (${snapshots.length})` : `不可变快照时间轴 (${snapshots.length})`}</span>
                      </div>
                    }
                  />
                  <CardBody className="max-h-[300px] overflow-y-auto p-0">
                    <table className="w-full text-[12px] border-collapse" data-testid="dataset-snapshots-table">
                      <thead>
                        <tr style={{ background: "var(--bg-subtle)", color: "var(--text-muted)" }}>
                          <th className="text-left px-3 py-2">{isEn ? "Snapshot ID" : "快照编号"}</th>
                          <th className="text-left px-3 py-2">{isEn ? "Operation" : "提交操作"}</th>
                          <th className="text-left px-3 py-2">{isEn ? "Committed At" : "提交时间"}</th>
                          <th className="text-right px-3 py-2">{isEn ? "Time-Travel / Rollback" : "历史回溯 / 回滚"}</th>
                        </tr>
                      </thead>
                      <tbody>
                        {snapshots.map((s) => {
                          const isHead = s.snapshotId === detail.currentSnapshotId;
                          return (
                            <tr key={s.snapshotId} className="border-t" style={{ borderColor: "var(--border-subtle)" }}>
                              <td className="px-3 py-2 font-mono text-[11.5px]">
                                <div className="flex items-center gap-1.5">
                                  <span>{s.snapshotId}</span>
                                  {isHead && <Badge tone="green">{isEn ? "HEAD" : "当前最新"}</Badge>}
                                </div>
                                {s.summary?.["ontology.run_id"] && (
                                  <div className="text-[10.5px]" style={{ color: "var(--text-muted)" }}>
                                    {isEn ? "run" : "作业"}: {s.summary["ontology.run_id"]}
                                  </div>
                                )}
                              </td>
                              <td className="px-3 py-2">
                                <Badge tone={s.operation === "overwrite" ? "amber" : "blue"} mono={isEn}>
                                  {fmtOperation(s.operation)}
                                </Badge>
                              </td>
                              <td className="px-3 py-2 text-[11px]" style={{ color: "var(--text-muted)" }}>
                                {new Date(s.timestampMs).toISOString().slice(0, 19).replace("T", " ")}
                              </td>
                              <td className="px-3 py-2 text-right">
                                <div className="flex justify-end gap-1.5">
                                  <Button
                                    size="xs"
                                    icon={<Eye size={11} />}
                                    onClick={() => void handlePreview({ snapshotId: s.snapshotId })}
                                  >
                                    {isEn ? "Time-Travel" : "回溯预览"}
                                  </Button>
                                  <Button
                                    size="xs"
                                    icon={<RotateCcw size={11} />}
                                    disabled={isHead}
                                    onClick={() => setRollbackTarget(s)}
                                    data-testid={`dataset-rollback-btn-${s.snapshotId}`}
                                  >
                                    {isEn ? "Rollback" : "回滚"}
                                  </Button>
                                </div>
                              </td>
                            </tr>
                          );
                        })}
                        {snapshots.length === 0 && (
                          <tr>
                            <td colSpan={4} className="px-3 py-6 text-center text-[12px]" style={{ color: "var(--text-muted)" }}>
                              {isEn ? "No snapshots committed yet." : "尚无已提交的快照。"}
                            </td>
                          </tr>
                        )}
                      </tbody>
                    </table>
                  </CardBody>
                </Card>
              </div>
            </div>

            {/* Audited Time-Travel Data Preview */}
            <Card>
              <CardHeader
                title={
                  <div className="flex items-center gap-2">
                    <span>{isEn ? "Time-Travel Data Preview (Audited)" : "历史回溯样本预览（受密级标记与等保读审计管控）"}</span>
                    {preview && (
                      <>
                        <Badge tone="blue" mono>
                          {preview.branch ? `${preview.branch} · ` : ""}#{preview.snapshotId}
                        </Badge>
                        <Badge tone="neutral" mono={isEn}>
                          {isEn ? `${preview.rows.length} rows · ${preview.durationMs} ms` : `${preview.rows.length} 行 · ${preview.durationMs} 毫秒`}
                        </Badge>
                      </>
                    )}
                  </div>
                }
              />
              <CardBody>
                {previewError && (
                  <Callout tone="danger" className="mb-3">
                    <span className="text-[12px]">{previewError}</span>
                  </Callout>
                )}
                {!preview ? (
                  <EmptyState
                    icon={<Eye size={22} />}
                    title={isEn ? "Click Preview Data or Time-Travel on any snapshot" : "点击「预览数据」或任意快照行的「回溯预览」"}
                    description={
                      isEn
                        ? "Every preview enforces dataset CBAC Markings intersection and appends a tamper-evident entry to audit.read_log."
                        : "每次预览均实时校验调用者密级标记交集，并自动向等保读审计账本写入防篡改流水。"
                    }
                  />
                ) : (
                  <div className="overflow-x-auto border rounded-lg" style={{ borderColor: "var(--border-subtle)" }}>
                    <table className="w-full text-[12px] border-collapse">
                      <thead>
                        <tr style={{ background: "var(--bg-subtle)", color: "var(--text-muted)" }}>
                          {(preview.columns ?? []).map((c) => (
                            <th key={c} className="text-left px-3 py-2 font-mono whitespace-nowrap">{c}</th>
                          ))}
                        </tr>
                      </thead>
                      <tbody>
                        {(preview.rows ?? []).map((row, ri) => (
                          <tr key={ri} className="border-t" style={{ borderColor: "var(--border-subtle)" }}>
                            {(preview.columns ?? []).map((c) => (
                              <td key={c} className="px-3 py-1.5 max-w-[200px] truncate whitespace-nowrap">
                                {row[c] === null || row[c] === undefined
                                  ? "—"
                                  : typeof row[c] === "object"
                                    ? JSON.stringify(row[c])
                                    : String(row[c])}
                              </td>
                            ))}
                          </tr>
                        ))}
                        {preview.rows.length === 0 && (
                          <tr>
                            <td colSpan={Math.max(1, preview.columns.length)} className="px-3 py-6 text-center" style={{ color: "var(--text-muted)" }}>
                              {isEn ? "0 rows in this snapshot" : "该快照包含 0 行数据"}
                            </td>
                          </tr>
                        )}
                      </tbody>
                    </table>
                  </div>
                )}
              </CardBody>
            </Card>
          </>
        )}
      </div>

      {/* Create Dataset Modal */}
      <Modal
        open={createOpen}
        onClose={() => setCreateOpen(false)}
        title={isEn ? "Create Managed Apache Iceberg Dataset" : "新建版本化托管数据集"}
        width={520}
      >
        <div className="flex flex-col gap-3">
          <div>
            <FieldLabel>{isEn ? "Dataset Identifier (lowercase_snake)" : "数据集标识（小写字母与下划线）"}</FieldLabel>
            <Input
              className="w-full font-mono"
              value={newName}
              onChange={(e) => setNewName(e.target.value)}
              placeholder="work_order_metrics"
              data-testid="dataset-name-input"
            />
          </div>
          <div>
            <FieldLabel>{isEn ? "Display Name" : "显示名称"}</FieldLabel>
            <Input className="w-full" value={newDisplay} onChange={(e) => setNewDisplay(e.target.value)} />
          </div>
          <div>
            <FieldLabel>{isEn ? "Schema Evolution Policy" : "表结构演化策略"}</FieldLabel>
            <Select
              className="w-full"
              value={newPolicy}
              onChange={(e) => setNewPolicy(e.target.value as "STRICT" | "ADD_COLUMNS")}
            >
              <option value="STRICT">{isEn ? "STRICT (Reject incompatible drift)" : "严格校验（拒绝未知新增列与不兼容变更）"}</option>
              <option value="ADD_COLUMNS">{isEn ? "ADD_COLUMNS (Allow additive nullable columns)" : "自动加列（允许安全新增可空列）"}</option>
            </Select>
          </div>
          <div>
            <FieldLabel>{isEn ? "CBAC Markings (comma-separated, optional)" : "密级标记（逗号分隔，可选）"}</FieldLabel>
            <Input
              className="w-full font-mono"
              value={newMarkings}
              onChange={(e) => setNewMarkings(e.target.value)}
              placeholder="COMPARTMENT:FINANCE, EXPORT_CONTROL:CN_ONLY"
            />
          </div>
          <div>
            <FieldLabel>{isEn ? "Description" : "说明"}</FieldLabel>
            <Input className="w-full" value={newDesc} onChange={(e) => setNewDesc(e.target.value)} />
          </div>
          <div className="flex justify-end gap-2 pt-2">
            <Button onClick={() => setCreateOpen(false)}>{isEn ? "Cancel" : "取消"}</Button>
            <Button
              variant="primary"
              loading={creating}
              onClick={() => void handleCreateDataset()}
              data-testid="dataset-create-confirm-btn"
            >
              {isEn ? "Create Dataset" : "创建数据集"}
            </Button>
          </div>
        </div>
      </Modal>

      {/* Create Branch Modal */}
      <Modal
        open={branchModalOpen}
        onClose={() => setBranchModalOpen(false)}
        title={isEn ? `Create Iceberg Branch on "${selectedName}"` : `在数据集「${selectedName}」上新建分支`}
        width={460}
      >
        <div className="flex flex-col gap-3">
          <div>
            <FieldLabel>{isEn ? "Branch Name" : "分支名称"}</FieldLabel>
            <Input
              className="w-full font-mono"
              value={newBranchName}
              onChange={(e) => setNewBranchName(e.target.value)}
              placeholder="feat/pricing-v2"
            />
          </div>
          <div>
            <FieldLabel>{isEn ? "Anchor Snapshot ID (leave empty for current HEAD)" : "基线快照编号（留空默认当前最新）"}</FieldLabel>
            <Input
              className="w-full font-mono"
              value={newBranchSnapId}
              onChange={(e) => setNewBranchSnapId(e.target.value)}
              placeholder={String(detail?.currentSnapshotId || "")}
            />
          </div>
          <div className="flex justify-end gap-2 pt-2">
            <Button onClick={() => setBranchModalOpen(false)}>{isEn ? "Cancel" : "取消"}</Button>
            <Button variant="primary" loading={branchBusy} onClick={() => void handleCreateBranch()}>
              {isEn ? "Create Branch" : "创建分支"}
            </Button>
          </div>
        </div>
      </Modal>

      {/* Confirmed Rollback Modal */}
      <Modal
        open={Boolean(rollbackTarget)}
        onClose={() => setRollbackTarget(null)}
        title={isEn ? "Confirm Iceberg Snapshot Rollback" : "确认回滚数据集快照"}
        width={480}
      >
        {rollbackTarget && (
          <div className="flex flex-col gap-3">
            <Callout tone="warning">
              <span className="text-[12px]">
                {isEn
                  ? `Rolling back branch "${activeBranch}" of "${selectedName}" to snapshot #${rollbackTarget.snapshotId}. Historical snapshots remain immutable and recoverable.`
                  : `即将把数据集「${selectedName}」的「${activeBranch}」分支回滚至快照 #${rollbackTarget.snapshotId}。历史快照保持不可变，随时可再次前滚或回溯。`}
              </span>
            </Callout>
            <div className="flex justify-end gap-2 pt-2">
              <Button onClick={() => setRollbackTarget(null)}>{isEn ? "Cancel" : "取消"}</Button>
              <Button
                variant="danger"
                icon={<RotateCcw size={12} />}
                loading={rollingBack}
                onClick={() => void handleConfirmRollback()}
              >
                {isEn ? "Confirm Rollback" : "确认回滚"}
              </Button>
            </div>
          </div>
        )}
      </Modal>
      </div>
      )}
    </div>
  );
}
