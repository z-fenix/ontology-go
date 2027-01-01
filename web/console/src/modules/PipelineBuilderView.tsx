import {
  Background,
  Controls,
  Handle,
  MarkerType,
  MiniMap,
  Position,
  ReactFlow,
  type Connection,
  type Edge,
  type Node,
  type NodeProps,
} from "@xyflow/react";
import {
  CheckCircle2,
  Code2,
  Database,
  Eye,
  GitMerge,
  Play,
  Plus,
  RefreshCw,
  RotateCcw,
  Save,
  ShieldAlert,
  ShieldCheck,
  Sparkles,
  Square,
  Trash2,
  Workflow,
  XCircle,
} from "lucide-react";
import { useCallback, useEffect, useMemo, useState } from "react";
import { useTranslation } from "react-i18next";
import {
  cancelPipelineDAGRun,
  deletePipelineDef,
  discardPipelineQuarantine,
  getPipelineDAGRun,
  listDatasets,
  listFunctionRuntimes,
  listPipelineDAGRunOutputs,
  listPipelineDAGRuns,
  listPipelineDefs,
  listPipelineQuarantine,
  listPipelineRuns,
  ownerRows,
  previewPipelineDAG,
  replayPipelineQuarantine,
  runPipelineDAG,
  runPipelineDriftCheck,
  upsertPipelineDef,
  type FunctionRuntimeRecord,
  type SessionConfig,
} from "../api";
import { IcebergDatasetCenter } from "./IcebergDatasetCenter";
import { DatasetOrchestrationPanel } from "../components/DatasetOrchestrationPanel";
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
  Textarea,
  useToast,
  type BadgeTone,
} from "../design-system";
import { getCurrentLocale } from "../i18n";
import { translateApiError } from "../i18n/ontology";
import { OwnerOnlyNotice } from "../components/OwnerOnlyNotice";
import type {
  CompiledOntology,
  DatasetRecord,
  PipelineAggregateExpr,
  PipelineDefinition,
  PipelineDeriveExpr,
  PipelineEdgeSpec,
  PipelineNodeKind,
  PipelineNodeMetric,
  PipelineNodeSpec,
  PipelinePreviewResult,
  PipelineQualityRule,
  PipelineQualitySeverity,
  PipelineQuarantineRow,
  PipelineRuleKind,
  PipelineRunOutputRecord,
  PipelineRunRecord,
  PipelineWindowExpr,
  PipelineWindowOrderField,
  SyncRunRecord,
} from "../types";

interface PipelineBuilderViewProps {
  ontology: CompiledOntology;
  session: SessionConfig;
}

const NODE_COLORS: Record<PipelineNodeKind, { bg: string; border: string; badge: BadgeTone; labelZh: string; labelEn: string }> = {
  SOURCE: { bg: "rgba(37,99,235,0.08)", border: "#2563eb", badge: "blue", labelZh: "数据源", labelEn: "Source" },
  FILTER: { bg: "rgba(14,165,233,0.08)", border: "#0284c7", badge: "blue", labelZh: "过滤", labelEn: "Filter" },
  JOIN: { bg: "rgba(124,58,237,0.08)", border: "#7c3aed", badge: "ai", labelZh: "多源关联", labelEn: "Join" },
  UNION: { bg: "rgba(99,102,241,0.08)", border: "#4f46e5", badge: "ai", labelZh: "多源合并", labelEn: "Union" },
  DERIVE: { bg: "rgba(245,158,11,0.08)", border: "#d97706", badge: "amber", labelZh: "派生变换", labelEn: "Derive" },
  AGGREGATE: { bg: "rgba(234,88,12,0.08)", border: "#ea580c", badge: "amber", labelZh: "分组聚合", labelEn: "Aggregate" },
  WINDOW: { bg: "rgba(20,184,166,0.08)", border: "#0d9488", badge: "blue", labelZh: "窗口与去重", labelEn: "Window" },
  PIVOT: { bg: "rgba(217,119,6,0.08)", border: "#b45309", badge: "amber", labelZh: "行转列透视", labelEn: "Pivot" },
  UNPIVOT: { bg: "rgba(180,83,9,0.08)", border: "#92400e", badge: "amber", labelZh: "列转行逆透视", labelEn: "Unpivot" },
  SQL: { bg: "rgba(8,145,178,0.08)", border: "#0891b2", badge: "blue", labelZh: "SQL 查询", labelEn: "DuckDB SQL" },
  PYTHON: { bg: "rgba(147,51,234,0.08)", border: "#9333ea", badge: "ai", labelZh: "Python 容器", labelEn: "Python Container" },
  TRANSFORM: { bg: "rgba(192,38,211,0.08)", border: "#a21caf", badge: "ai", labelZh: "多语言转换", labelEn: "Polyglot Transform" },
  AIP_LOGIC: { bg: "rgba(168,85,247,0.10)", border: "#7c3aed", badge: "ai", labelZh: "AI 逻辑算子", labelEn: "AIP Logic" },
  EXPECTATIONS: { bg: "rgba(220,38,38,0.08)", border: "#dc2626", badge: "red", labelZh: "质量门禁", labelEn: "Expectations" },
  OUTPUT: { bg: "rgba(16,185,129,0.08)", border: "#059669", badge: "green", labelZh: "目标落库", labelEn: "Output" },
};

interface DAGNodeData extends Record<string, unknown> {
  spec: PipelineNodeSpec;
  metric?: PipelineNodeMetric;
  selected: boolean;
  isEn: boolean;
}

function PipelineDAGNode({ data }: NodeProps<Node<DAGNodeData>>) {
  const { spec, metric, selected, isEn } = data;
  const meta = NODE_COLORS[spec.kind] ?? NODE_COLORS.SOURCE;
  const statusTone: BadgeTone =
    metric?.status === "BLOCKED"
      ? "red"
      : metric?.status === "QUARANTINE"
        ? "amber"
        : metric?.status === "WARN"
          ? "amber"
          : "green";

  const subtitle = (() => {
    const c = spec.config;
    if (spec.kind === "SOURCE") {
      if (c.sourceKind === "INLINE") {
        const n = c.inlineRows?.length ?? 0;
        return isEn ? `INLINE (${n} rows)` : `内联批次（${n} 行）`;
      }
      if (c.sourceKind === "PG_TABLE") return c.tableName || (isEn ? "PG Table" : "数据库表");
      if (c.sourceKind === "CONNECTOR") return `${c.connectorName || (isEn ? "connector" : "连接器")}:${c.resourcePath || "*"}`;
      if (c.sourceKind === "ICEBERG_DATASET") return `iceberg://${c.datasetName || "?"}@${c.datasetBranch || "main"}`;
      return c.objectType || (isEn ? "ObjectType" : "本体对象类型");
    }
    if (spec.kind === "FILTER") return `${c.field || "?"} ${c.op || "eq"} ${c.value || ""}`;
    if (spec.kind === "JOIN") return `${c.joinType || "LEFT"} ON ${c.leftKey || "?"}=${c.rightKey || "?"}`;
    if (spec.kind === "UNION") return c.unionMode === "UNION" ? (isEn ? "UNION (dedup)" : "合并去重") : (isEn ? "UNION ALL" : "合并全部");
    if (spec.kind === "DERIVE") return `${c.expressions?.length ?? 0} ${isEn ? "exprs" : "个派生列"}`;
    if (spec.kind === "AGGREGATE") return `GROUP(${(c.groupBy ?? []).join(",") || "*"}) · ${c.aggregations?.length ?? 0}`;
    if (spec.kind === "WINDOW") {
      const wm = (c.windowMode || "COMPUTE").toUpperCase();
      return wm === "DEDUPLICATE" ? `DEDUP(${(c.partitionBy ?? []).join(",") || "?"})` : `WIN(${c.windows?.length ?? 0})`;
    }
    if (spec.kind === "PIVOT") return `PIVOT ${c.pivotOnField || "?"} (${c.pivotValues?.length ?? 0})`;
    if (spec.kind === "UNPIVOT") return `UNPIVOT (${c.unpivotValueColumns?.length ?? 0} cols)`;
    if (spec.kind === "SQL") return (c.sql || "SELECT * FROM ...").replace(/\s+/g, " ").slice(0, 32);
    if (spec.kind === "PYTHON" || spec.kind === "TRANSFORM") return `${c.runtimeName || "runtime"}::${c.functionRef || "?"}`;
    if (spec.kind === "AIP_LOGIC") return `ai::${c.logicFunction || "?"} (${c.onError || "FAIL"})`;
    if (spec.kind === "EXPECTATIONS") return `${c.rules?.length ?? 0} ${isEn ? "rules" : "条质量规则"}`;
    if (c.targetKind === "ICEBERG_DATASET" || (c.datasetName && !c.targetObjectType)) {
      return `→ iceberg://${c.datasetName || "?"}@${c.datasetBranch || "main"}`;
    }
    return c.targetObjectType ? `→ ${c.targetObjectType}` : isEn ? "Output" : "目标落库";
  })();

  return (
    <div
      className="rounded-xl px-3 py-2 shadow-sm min-w-[185px] max-w-[230px] transition-all"
      style={{
        background: "var(--bg-surface)",
        border: `2px solid ${selected ? "var(--accent)" : meta.border}`,
        boxShadow: selected ? "0 0 0 3px var(--accent-soft)" : undefined,
      }}
    >
      {spec.kind !== "SOURCE" && <Handle type="target" position={Position.Left} style={{ background: meta.border }} />}
      <div className="flex items-center justify-between gap-1.5 mb-1">
        <Badge tone={meta.badge} mono={isEn}>
          {isEn ? spec.kind : meta.labelZh}
        </Badge>
        {metric && (
          <Badge tone={statusTone} mono={isEn}>
            {isEn ? `${metric.outputRows}r` : `${metric.outputRows} 行`}
          </Badge>
        )}
      </div>
      <div className="text-[12.5px] font-semibold truncate" style={{ color: "var(--text-primary)" }}>
        {spec.label || spec.id}
      </div>
      <div className="text-[11px] font-mono truncate mt-0.5" style={{ color: "var(--text-muted)" }}>
        {subtitle}
      </div>
      {metric && (metric.quarantinedRows || metric.failedRows) ? (
        <div className="mt-1 flex items-center gap-1 text-[10.5px] text-red-600 font-medium">
          <ShieldAlert size={11} />
          {metric.failedRows
            ? isEn
              ? `${metric.failedRows} FAIL`
              : `${metric.failedRows} 条阻断`
            : isEn
              ? `${metric.quarantinedRows} QUAR`
              : `${metric.quarantinedRows} 条隔离`}
        </div>
      ) : null}
      {spec.kind !== "OUTPUT" && <Handle type="source" position={Position.Right} style={{ background: meta.border }} />}
    </div>
  );
}

const NODE_TYPES = { pipelineNode: PipelineDAGNode };

function buildSampleMultiSourcePipeline(ontology: CompiledOntology, isEn: boolean): PipelineDefinition {
  const types = Object.values(ontology.objectTypes ?? {}).filter((o) => !o.virtual);
  const links = Object.values(ontology.linkTypes ?? {});

  // Try to find a natural FK join pair in the active ontology (e.g. WorkOrder + Aircraft on tailNumber)
  let leftOT = types[0];
  let rightOT = types[1] ?? types[0];
  let leftKey = leftOT?.primaryKey || "id";
  let rightKey = rightOT?.primaryKey || "id";

  for (const lt of links) {
    if (lt.foreignKey?.property) {
      const fromOT = ontology.objectTypes?.[lt.from.objectType];
      const toOT = ontology.objectTypes?.[lt.to.objectType];
      if (fromOT && toOT && !fromOT.virtual && !toOT.virtual) {
        if (lt.foreignKey.on === "from" || lt.foreignKey.on === fromOT.apiName) {
          leftOT = fromOT;
          rightOT = toOT;
          leftKey = lt.foreignKey.property;
          rightKey = toOT.primaryKey;
          break;
        } else if (lt.foreignKey.on === "to" || lt.foreignKey.on === toOT.apiName) {
          leftOT = toOT;
          rightOT = fromOT;
          leftKey = lt.foreignKey.property;
          rightKey = fromOT.primaryKey;
          break;
        }
      }
    }
  }

  const leftName = leftOT?.apiName || "ObjectA";
  const rightName = rightOT?.apiName || leftName;
  const numProp = (leftOT?.propertyOrder ?? []).find((pn) => {
    const b = leftOT?.properties[pn]?.type?.base;
    return b === "integer" || b === "long" || b === "double";
  });
  const statusProp = (leftOT?.propertyOrder ?? []).find((pn) => pn.toLowerCase().includes("status")) || leftOT?.primaryKey || "id";
  const enumVals = leftOT?.properties[statusProp]?.constraints?.enum;

  const rules: PipelineQualityRule[] = [
    {
      name: `${leftOT?.primaryKey || "pk"}_not_null`,
      kind: "NOT_NULL",
      field: leftOT?.primaryKey || "id",
      severity: "QUARANTINE",
      message: isEn ? "Primary key cannot be null" : "主键不能为空",
    },
    {
      name: `${leftOT?.primaryKey || "pk"}_unique`,
      kind: "UNIQUE",
      field: leftOT?.primaryKey || "id",
      severity: "QUARANTINE",
      message: isEn ? "Primary key must be unique" : "主键必须唯一",
    },
  ];
  if (enumVals && enumVals.length > 0) {
    rules.push({
      name: `${statusProp}_enum_check`,
      kind: "ENUM",
      field: statusProp,
      allowedValues: enumVals,
      severity: "WARN",
      message: isEn ? "Status should match allowed enum" : "状态字段需匹配合法枚举值",
    });
  }
  if (leftName !== rightName) {
    rules.push({
      name: `${leftKey}_ref_integrity`,
      kind: "REF_INTEGRITY",
      field: leftKey,
      refObjectType: rightName,
      severity: "QUARANTINE",
      message: isEn ? `Foreign key must reference valid ${rightName}` : `外键必须指向存在的 ${rightName} 对象`,
    });
  }

  const nodes: PipelineNodeSpec[] = [
    {
      id: "src_left",
      kind: "SOURCE",
      label: isEn ? `Source: ${leftName}` : `主数据源：${leftName}`,
      position: { x: 40, y: 40 },
      config: { sourceKind: "OBJECT_TYPE", objectType: leftName },
    },
    {
      id: "src_right",
      kind: "SOURCE",
      label: isEn ? `Lookup: ${rightName}` : `关联维表：${rightName}`,
      position: { x: 40, y: 190 },
      config: { sourceKind: "OBJECT_TYPE", objectType: rightName },
    },
    {
      id: "join_main",
      kind: "JOIN",
      label: isEn ? "Multi-Source Join" : "多源宽表关联",
      position: { x: 300, y: 110 },
      config: {
        joinType: "LEFT",
        leftNodeId: "src_left",
        rightNodeId: "src_right",
        leftKey,
        rightKey,
        rightPrefix: "ref_",
      },
    },
    {
      id: "derive_clean",
      kind: "DERIVE",
      label: isEn ? "Derived Cleanse" : "字段清洗与派生",
      position: { x: 560, y: 110 },
      config: {
        expressions: numProp
          ? [{ outputField: `${numProp}_scaled`, op: "MUL", leftField: numProp, literal: "1" }]
          : [{ outputField: "normalizedKey", op: "UPPER", leftField: leftOT?.primaryKey || "id" }],
      },
    },
    {
      id: "quality_gate",
      kind: "EXPECTATIONS",
      label: isEn ? "Data Quality Gate" : "数据质量门禁",
      position: { x: 820, y: 110 },
      config: { rules },
    },
    {
      id: "out_target",
      kind: "OUTPUT",
      label: isEn ? `Output: ${leftName}` : `物化落库：${leftName}`,
      position: { x: 1080, y: 110 },
      config: { targetObjectType: leftName, pkField: leftOT?.primaryKey || "id", writeMode: "UPSERT" },
    },
  ];
  const edges: PipelineEdgeSpec[] = [
    { id: "e1", source: "src_left", target: "join_main" },
    { id: "e2", source: "src_right", target: "join_main" },
    { id: "e3", source: "join_main", target: "derive_clean" },
    { id: "e4", source: "derive_clean", target: "quality_gate" },
    { id: "e5", source: "quality_gate", target: "out_target" },
  ];

  return {
    id: "",
    ontology: ontology.apiName,
    apiName: `${ontology.apiName}MultiSourceEnrichment`,
    displayName: isEn ? `${leftName} Multi-Source Pipeline` : `${leftName} 多源宽表融合与质量门禁管道`,
    description: isEn
      ? "Joins primary ontology table with lookup table via safe read-only CTE SQL and enforces Expectations rules."
      : "基于只读 PostgreSQL CTE 下推完成多源关联清洗，并在落库前执行非空/唯一/引用完整性质量门禁拦截。",
    targetObjectType: leftName,
    nodes,
    edges,
    status: "ACTIVE",
  };
}

function buildDirtyQuarantineDemoPipeline(ontology: CompiledOntology, isEn: boolean): PipelineDefinition {
  const ot =
    ontology.objectTypes?.["WorkOrder"] ??
    Object.values(ontology.objectTypes ?? {}).find((o) => !o.virtual);
  const otName = ot?.apiName || "WorkOrder";
  const pk = ot?.primaryKey || "workOrderId";
  const isMroWO = otName === "WorkOrder" && Boolean(ot?.properties?.priority);

  const inlineRows: Array<Record<string, unknown>> = isMroWO
    ? [
        { workOrderId: "WO-PIPE-VALID-1", summary: "Hydraulic check (clean)", status: "OPEN", priority: 3, tailNumber: "9V-SKA", batchSeq: "2026-12-18T10:00:00Z" },
        { workOrderId: "WO-PIPE-DIRTY-2", summary: "Corrupted telemetry import", status: "OPEN", priority: 99, tailNumber: "9V-SKA", batchSeq: "2026-12-18T10:05:00Z" },
      ]
    : [
        { [pk]: `PIPE-VALID-1`, qualityScore: 85, batchSeq: "2026-12-18T10:00:00Z" },
        { [pk]: `PIPE-DIRTY-2`, qualityScore: 999, batchSeq: "2026-12-18T10:05:00Z" },
      ];

  const rules: PipelineQualityRule[] = isMroWO
    ? [
        { name: "pk_not_null", kind: "NOT_NULL", field: "workOrderId", severity: "QUARANTINE" },
        { name: "priority_bounds", kind: "RANGE", field: "priority", min: 1, max: 5, severity: "QUARANTINE", message: isEn ? "Priority must be between 1 and 5" : "优先级必须在 1 到 5 之间" },
        { name: "aircraft_exists", kind: "REF_INTEGRITY", field: "tailNumber", refObjectType: "Aircraft", severity: "QUARANTINE" },
      ]
    : [
        { name: "pk_not_null", kind: "NOT_NULL", field: pk, severity: "QUARANTINE" },
        { name: "score_bounds", kind: "RANGE", field: "qualityScore", min: 0, max: 100, severity: "QUARANTINE", message: isEn ? "Score must be 0..100" : "质量分必须在 0..100 范围内" },
      ];

  return {
    id: "",
    ontology: ontology.apiName,
    apiName: `${ontology.apiName}QualityQuarantineDemo`,
    displayName: isEn ? "Dirty-Data Quarantine & Replay Demo" : "脏数据质量拦截与隔离重放演练",
    description: isEn
      ? "Stages 1 clean row and 1 out-of-range dirty row so you can verify QUARANTINE isolation and online repair replay."
      : "内置 1 条合规数据与 1 条超范围脏数据，用于一键验证质量自动隔离与在线修正重放闭环。",
    targetObjectType: otName,
    watermarkColumn: "batchSeq",
    nodes: [
      {
        id: "src_staging",
        kind: "SOURCE",
        label: isEn ? "Staging Batch (Inline)" : "外部暂存批次",
        position: { x: 60, y: 100 },
        config: { sourceKind: "INLINE", inlineRows, watermarkColumn: "batchSeq" },
      },
      {
        id: "gate_quality",
        kind: "EXPECTATIONS",
        label: isEn ? "Expectations Gate" : "数据质量阻断门禁",
        position: { x: 360, y: 100 },
        config: { rules },
      },
      {
        id: "out_obj",
        kind: "OUTPUT",
        label: isEn ? `Materialize: ${otName}` : `落库目标：${otName}`,
        position: { x: 680, y: 100 },
        config: { targetObjectType: otName, pkField: pk, writeMode: "UPSERT" },
      },
    ],
    edges: [
      { id: "e1", source: "src_staging", target: "gate_quality" },
      { id: "e2", source: "gate_quality", target: "out_obj" },
    ],
    status: "ACTIVE",
  };
}

export function PipelineBuilderView({ ontology, session }: PipelineBuilderViewProps) {
  const { t, i18n } = useTranslation();
  const locale = i18n.language || getCurrentLocale();
  const isEn = locale === "en-US";
  const { toast } = useToast();

  const fmtRunStatus = (st: string) => {
    if (isEn) return st;
    const map: Record<string, string> = {
      QUEUED: "排队中",
      RUNNING: "运行中",
      SUCCEEDED: "成功",
      FAILED: "失败",
      CANCELLED: "已取消",
      BLOCKED_BY_QUALITY: "质量阻断",
    };
    return map[st] ?? st;
  };
  const fmtQuarStatus = (st: string) => {
    if (isEn) return st;
    const map: Record<string, string> = {
      QUARANTINED: "待修复",
      REPLAYED: "已重放",
      DISCARDED: "已丢弃",
    };
    return map[st] ?? st;
  };
  const fmtSeverity = (sv: string) => {
    if (isEn) return sv;
    const map: Record<string, string> = { WARN: "告警", QUARANTINE: "隔离", FAIL: "阻断" };
    return map[sv] ?? sv;
  };
  const fmtRuleKind = (rk: string) => {
    if (isEn) return rk;
    const map: Record<string, string> = {
      NOT_NULL: "非空校验",
      UNIQUE: "唯一性",
      RANGE: "数值范围",
      REGEX: "正则匹配",
      ENUM: "枚举值",
      REF_INTEGRITY: "引用完整性",
    };
    return map[rk] ?? rk;
  };

  const objectTypes = useMemo(
    () => Object.values(ontology.objectTypes ?? {}).filter((o) => !o.virtual).sort((a, b) => a.apiName.localeCompare(b.apiName)),
    [ontology.objectTypes],
  );
  const batchConnectors = useMemo(
    () =>
      Object.entries(ontology.connectors ?? {})
        .filter(([, c]) => (c.kind || "postgres").toLowerCase() !== "kafka")
        .sort(([a], [b]) => a.localeCompare(b)),
    [ontology.connectors],
  );

  const [workspaceTab, setWorkspaceTab] = useState<"builder" | "datasets" | "orchestration">("builder");
  const [datasets, setDatasets] = useState<DatasetRecord[]>([]);
  const [runtimes, setRuntimes] = useState<FunctionRuntimeRecord[]>([]);
  const [defs, setDefs] = useState<PipelineDefinition[]>([]);
  const [loadingDefs, setLoadingDefs] = useState(false);
  const [activeDef, setActiveDef] = useState<PipelineDefinition>(() => buildSampleMultiSourcePipeline(ontology, isEn));
  const [selectedNodeId, setSelectedNodeId] = useState<string>("quality_gate");

  const [preview, setPreview] = useState<PipelinePreviewResult | null>(null);
  const [runs, setRuns] = useState<PipelineRunRecord[]>([]);
  const [quarantine, setQuarantine] = useState<PipelineQuarantineRow[]>([]);
  const [syncDriftRuns, setSyncDriftRuns] = useState<SyncRunRecord[]>([]);
  const [quarantineForbidden, setQuarantineForbidden] = useState(false);
  const [bottomTab, setBottomTab] = useState<"preview" | "quality" | "quarantine" | "runs">("preview");
  const [busy, setBusy] = useState<string>("");
  const [showSQL, setShowSQL] = useState(false);
  const [activeAsyncRunId, setActiveAsyncRunId] = useState<string>("");
  const [selectedPreviewOutputId, setSelectedPreviewOutputId] = useState<string>("");
  const [runOutputsByRunId, setRunOutputsByRunId] = useState<Record<string, PipelineRunOutputRecord[]>>({});

  // Inline Quarantine Repair & Replay Modal
  const [repairRow, setRepairRow] = useState<PipelineQuarantineRow | null>(null);
  const [repairJson, setRepairJson] = useState("");
  const [replaying, setReplaying] = useState(false);

  const loadAll = useCallback(async () => {
    setLoadingDefs(true);
    try {
      const [list, qRows, dsList, rtList, pRuns] = await Promise.all([
        listPipelineDefs(session).catch(() => []),
        ownerRows(listPipelineQuarantine(session, { limit: 100 })),
        listDatasets(session).catch(() => []),
        listFunctionRuntimes(session).catch(() => []),
        ownerRows(listPipelineRuns(session).then((r) => r.runs)).catch(() => ({ rows: [] as SyncRunRecord[], forbidden: false })),
      ]);
      setDefs(list);
      setDatasets(dsList);
      setRuntimes(rtList);
      setQuarantine(qRows.rows);
      setQuarantineForbidden(qRows.forbidden);
      setSyncDriftRuns(pRuns.rows);
      if (list.length > 0) {
        setActiveDef((prev) => {
          const matched = prev.id ? list.find((d) => d.id === prev.id) : null;
          return matched ?? list[0];
        });
      }
    } finally {
      setLoadingDefs(false);
    }
  }, [session]);

  useEffect(() => {
    setActiveDef(buildSampleMultiSourcePipeline(ontology, isEn));
    setPreview(null);
    setRuns([]);
    void loadAll();
  }, [ontology.apiName]);

  useEffect(() => {
    if (!activeDef.id) {
      setRuns([]);
      return;
    }
    void listPipelineDAGRuns(session, activeDef.id, 30)
      .then(setRuns)
      .catch(() => setRuns([]));
  }, [activeDef.id, session]);

  useEffect(() => {
    if (!activeAsyncRunId) return;
    const timer = window.setInterval(async () => {
      try {
        const latest = await getPipelineDAGRun(session, activeAsyncRunId);
        setRuns((prev) => [latest, ...prev.filter((r) => r.id !== latest.id)]);
        if (latest.status !== "QUEUED" && latest.status !== "RUNNING") {
          setActiveAsyncRunId("");
          const [qRows, dsList] = await Promise.all([
            ownerRows(listPipelineQuarantine(session, { limit: 100 })),
            listDatasets(session).catch(() => []),
          ]);
          setQuarantine(qRows.rows);
          setQuarantineForbidden(qRows.forbidden);
          setDatasets(dsList);
          toast(
            isEn
              ? `Run ${latest.id} finished (${latest.status}): ${latest.outputRows} rows`
              : `异步作业 ${latest.id} 已结束（${fmtRunStatus(latest.status)}）：产出 ${latest.outputRows} 行`,
            { tone: latest.status === "SUCCEEDED" ? "success" : latest.status === "CANCELLED" ? "warning" : "danger" },
          );
        }
      } catch {
        // transient poll error; keep polling
      }
    }, 1500);
    return () => window.clearInterval(timer);
  }, [activeAsyncRunId, session, isEn, toast]);

  const metricByNode = useMemo(() => {
    const map = new Map<string, PipelineNodeMetric>();
    for (const m of preview?.nodeMetrics ?? runs[0]?.nodeMetrics ?? []) {
      map.set(m.nodeId, m);
    }
    return map;
  }, [preview, runs]);

  const rfNodes: Node<DAGNodeData>[] = useMemo(
    () =>
      (activeDef.nodes ?? []).map((n) => ({
        id: n.id,
        type: "pipelineNode",
        position: n.position ?? { x: 80, y: 80 },
        data: { spec: n, metric: metricByNode.get(n.id), selected: n.id === selectedNodeId, isEn },
      })),
    [activeDef.nodes, metricByNode, selectedNodeId, isEn],
  );

  const rfEdges: Edge[] = useMemo(
    () =>
      (activeDef.edges ?? []).map((e) => ({
        id: e.id,
        source: e.source,
        target: e.target,
        animated: true,
        markerEnd: { type: MarkerType.ArrowClosed },
        style: { strokeWidth: 2, stroke: "var(--accent)" },
      })),
    [activeDef.edges],
  );

  const selectedNode = useMemo(
    () => activeDef.nodes.find((n) => n.id === selectedNodeId) ?? activeDef.nodes[0] ?? null,
    [activeDef.nodes, selectedNodeId],
  );

  const updateNode = (id: string, patch: Partial<PipelineNodeSpec>) => {
    setActiveDef((prev) => ({
      ...prev,
      nodes: prev.nodes.map((n) => (n.id === id ? { ...n, ...patch } : n)),
    }));
  };

  const updateNodeConfig = (id: string, patch: Partial<PipelineNodeSpec["config"]>) => {
    setActiveDef((prev) => ({
      ...prev,
      nodes: prev.nodes.map((n) => (n.id === id ? { ...n, config: { ...n.config, ...patch } } : n)),
    }));
  };

  const llmFunctions = useMemo(
    () =>
      Object.values(ontology.functionTypes ?? {})
        .filter((f) => f.kind === "llm" || Boolean(f.llm))
        .sort((a, b) => a.apiName.localeCompare(b.apiName)),
    [ontology.functionTypes],
  );

  const buildDefaultAIPLogicConfig = (fnName: string) => {
    const fn = llmFunctions.find((f) => f.apiName === fnName);
    const inputMapping: Record<string, string> = {};
    for (const pn of fn?.paramOrder ?? Object.keys(fn?.parameters ?? {})) {
      inputMapping[pn] = pn;
    }
    const outputColumns: Record<string, string> = {};
    const fields = fn?.output?.fields ?? {};
    for (const fieldName of Object.keys(fields)) {
      outputColumns[fieldName] = `ai_${fieldName}`;
    }
    if (Object.keys(outputColumns).length === 0) {
      const props = (fn?.llm?.outputSchema as { properties?: Record<string, unknown> } | undefined)?.properties ?? {};
      for (const fieldName of Object.keys(props)) {
        outputColumns[fieldName] = `ai_${fieldName}`;
      }
    }
    if (Object.keys(outputColumns).length === 0) {
      outputColumns.value = "ai_output";
    }
    return {
      logicFunction: fn?.apiName || fnName,
      inputMapping,
      outputColumns,
      maxRows: 5000,
      concurrency: 4,
      onError: "QUARANTINE" as const,
      providerMode: "live" as const,
    };
  };

  const addNode = (kind: PipelineNodeKind) => {
    const id = `${kind.toLowerCase()}_${Date.now().toString(36).slice(-4)}`;
    const x = 80 + (activeDef.nodes.length % 4) * 240;
    const y = 60 + Math.floor(activeDef.nodes.length / 4) * 150;
    const firstOT = objectTypes[0]?.apiName || "";
    const meta = NODE_COLORS[kind];
    const nextNode: PipelineNodeSpec = {
      id,
      kind,
      label: isEn ? `${meta.labelEn} ${activeDef.nodes.length + 1}` : `${meta.labelZh} ${activeDef.nodes.length + 1}`,
      position: { x, y },
      config:
        kind === "SOURCE"
          ? { sourceKind: "OBJECT_TYPE", objectType: firstOT }
          : kind === "FILTER"
            ? { field: objectTypes[0]?.primaryKey || "id", op: "not_null", value: "" }
            : kind === "JOIN"
              ? { joinType: "LEFT", leftKey: "id", rightKey: "id", rightPrefix: "r_" }
              : kind === "UNION"
                ? { unionMode: "UNION_ALL" }
                  : kind === "DERIVE"
                    ? { expressions: [{ outputField: "derivedCol", op: "LITERAL", literal: "ok" }] }
                    : kind === "AGGREGATE"
                      ? { groupBy: [objectTypes[0]?.primaryKey || "category"], aggregations: [{ outputField: "row_count", op: "COUNT" }] }
                      : kind === "WINDOW"
                        ? { windowMode: "DEDUPLICATE", partitionBy: [objectTypes[0]?.primaryKey || "id"], windowOrderBy: [{ field: "updatedAt", direction: "DESC" }], windows: [] }
                        : kind === "PIVOT"
                          ? { pivotMode: "PIVOT", pivotGroupBy: ["site"], pivotOnField: "category", pivotValueField: "amount", pivotValues: ["A", "B"], pivotAgg: "SUM" }
                          : kind === "UNPIVOT"
                            ? { pivotMode: "UNPIVOT", unpivotKeepColumns: ["id"], unpivotValueColumns: ["col_a", "col_b"], unpivotNameColumn: "metric_name", unpivotValueColumn: "metric_value" }
                            : kind === "SQL"
                              ? { sql: `SELECT * FROM ${activeDef.nodes[activeDef.nodes.length - 1]?.id || "src"}` }
                              : kind === "PYTHON" || kind === "TRANSFORM"
                                ? { runtimeName: runtimes[0]?.runtimeName || "python", functionRef: "enrichWorkOrderCost", transferMode: "AUTO", batchSize: 5000, inputAliases: {} }
                                : kind === "AIP_LOGIC"
                                  ? buildDefaultAIPLogicConfig(llmFunctions[0]?.apiName || "")
                                  : kind === "EXPECTATIONS"
                                    ? { rules: [{ name: "not_null_check", kind: "NOT_NULL", field: objectTypes[0]?.primaryKey || "id", severity: "QUARANTINE" }] }
                                    : { targetKind: "OBJECT_TYPE", targetObjectType: firstOT, pkField: objectTypes[0]?.primaryKey || "id", writeMode: "UPSERT" },
    };
    const prevLast = activeDef.nodes[activeDef.nodes.length - 1];
    const nextEdges =
      prevLast && kind !== "SOURCE" && prevLast.kind !== "OUTPUT"
        ? [...activeDef.edges, { id: `e_${prevLast.id}_${id}`, source: prevLast.id, target: id }]
        : activeDef.edges;
    setActiveDef((prev) => ({ ...prev, nodes: [...prev.nodes, nextNode], edges: nextEdges }));
    setSelectedNodeId(id);
  };

  const removeNode = (id: string) => {
    setActiveDef((prev) => ({
      ...prev,
      nodes: prev.nodes.filter((n) => n.id !== id),
      edges: prev.edges.filter((e) => e.source !== id && e.target !== id),
    }));
  };

  const onConnect = (conn: Connection) => {
    if (!conn.source || !conn.target || conn.source === conn.target) return;
    const exists = activeDef.edges.some((e) => e.source === conn.source && e.target === conn.target);
    if (exists) return;
    setActiveDef((prev) => ({
      ...prev,
      edges: [...prev.edges, { id: `e_${conn.source}_${conn.target}`, source: conn.source!, target: conn.target! }],
    }));
  };

  const handleSave = async (): Promise<PipelineDefinition | null> => {
    setBusy("save");
    try {
      const saved = await upsertPipelineDef(session, activeDef);
      setActiveDef(saved);
      setDefs((prev) => [saved, ...prev.filter((d) => d.id !== saved.id)]);
      toast(isEn ? `Saved pipeline "${saved.apiName}"` : `已保存多源管道「${saved.apiName}」`, { tone: "success" });
      return saved;
    } catch (e) {
      toast(isEn ? "Pipeline validation/save failed" : "管道校验或保存失败", {
        tone: "danger",
        detail: translateApiError(e, t),
      });
      return null;
    } finally {
      setBusy("");
    }
  };

  const handlePreview = async () => {
    setBusy("preview");
    try {
      const res = await previewPipelineDAG(session, activeDef.id || activeDef.apiName || "draft", activeDef);
      setPreview(res);
      const outKeys = Object.keys(res.outputPreviews ?? {});
      setSelectedPreviewOutputId(outKeys[0] ?? "");
      setBottomTab(res.qualityReport.quarantinedRows > 0 || res.qualityReport.blocked ? "quality" : "preview");
      toast(
        isEn
          ? `Preview ready: ${res.qualityReport.validRows} valid, ${res.qualityReport.quarantinedRows} quarantined`
          : `只读试运行完成：合规 ${res.qualityReport.validRows} 行，隔离 ${res.qualityReport.quarantinedRows} 行`,
        { tone: res.qualityReport.blocked ? "warning" : "success" },
      );
    } catch (e) {
      toast(isEn ? "Preview failed" : "试运行预览失败", {
        tone: "danger",
        detail: translateApiError(e, t),
      });
    } finally {
      setBusy("");
    }
  };

  const handleRun = async () => {
    setBusy("run");
    try {
      let current = activeDef;
      if (!current.id) {
        const saved = await handleSave();
        if (!saved) return;
        current = saved;
      } else {
        const saved = await upsertPipelineDef(session, current);
        setActiveDef(saved);
        current = saved;
      }
      const run = await runPipelineDAG(session, current.id);
      setRuns((prev) => [run, ...prev.filter((r) => r.id !== run.id)]);
      if (run.status === "QUEUED" || run.status === "RUNNING") {
        setActiveAsyncRunId(run.id);
        setBottomTab("runs");
        toast(
          isEn
            ? `Dispatched async DuckDB job ${run.id} (${run.status})`
            : `已提交独立异步作业 ${run.id}（${fmtRunStatus(run.status)}），正在实时轮询进度`,
          { tone: "success" },
        );
        return;
      }
      const qRows = await ownerRows(listPipelineQuarantine(session, { limit: 100 }));
      setQuarantine(qRows.rows);
      setQuarantineForbidden(qRows.forbidden);
      setBottomTab(run.quarantinedRows > 0 ? "quarantine" : "runs");
      toast(
        run.status === "BLOCKED_BY_QUALITY"
          ? isEn
            ? `Blocked by FAIL quality rule (0 rows written)`
            : `已触发质量阻断规则（0 行脏数据入库）`
          : isEn
            ? `Run ${run.status}: +${run.insertedRows} ins, ${run.updatedRows} upd, ${run.quarantinedRows} quarantined`
            : `管道执行完成：新增 ${run.insertedRows} / 更新 ${run.updatedRows} / 隔离 ${run.quarantinedRows} 行`,
        { tone: run.status === "SUCCEEDED" ? "success" : "danger" },
      );
    } catch (e) {
      toast(isEn ? "Pipeline execution failed" : "管道物化运行失败", {
        tone: "danger",
        detail: translateApiError(e, t),
      });
    } finally {
      setBusy("");
    }
  };

  const handleReplayQuarantine = async () => {
    if (!repairRow) return;
    setReplaying(true);
    try {
      const parsed = JSON.parse(repairJson) as Record<string, unknown>;
      const updated = await replayPipelineQuarantine(session, repairRow.id, parsed);
      setQuarantine((prev) => prev.map((q) => (q.id === updated.id ? updated : q)));
      setRepairRow(null);
      toast(isEn ? "Quarantined row passed quality gate and replayed into ObjectStore" : "修正数据通过质量门禁校验并成功重放入库", {
        tone: "success",
      });
    } catch (e) {
      toast(isEn ? "Replay rejected" : "重放被质量门禁拦截", {
        tone: "danger",
        detail: translateApiError(e, t),
      });
    } finally {
      setReplaying(false);
    }
  };

  const handleCancelRun = async (runId: string) => {
    try {
      const updated = await cancelPipelineDAGRun(session, runId);
      setRuns((prev) => prev.map((r) => (r.id === updated.id ? updated : r)));
      if (updated.status === "CANCELLED" && activeAsyncRunId === runId) {
        setActiveAsyncRunId("");
      }
      toast(isEn ? `Cancel requested for ${runId}` : `已向作业 ${runId} 发送取消中断信号`, { tone: "warning" });
    } catch (e) {
      toast(isEn ? "Cancel failed" : "取消作业失败", { tone: "danger", detail: translateApiError(e, t) });
    }
  };

  const activeQualityReport = preview?.qualityReport ?? runs[0]?.qualityReport ?? null;
  const openQuarantineCount = quarantine.filter((q) => q.status === "QUARANTINED").length;
  const driftedSyncCount = useMemo(
    () => syncDriftRuns.filter((r) => r.schemaDrift?.detected).length,
    [syncDriftRuns],
  );

  const handleQuickDriftScan = async () => {
    setBusy("drift");
    try {
      const res = await runPipelineDriftCheck(session);
      setSyncDriftRuns(res);
      const drifted = res.filter((r) => r.schemaDrift?.detected).length;
      toast(
        drifted > 0
          ? `${t("dataHealth.driftDetected")} (${drifted}/${res.length})`
          : `${t("dataHealth.driftClean")} (${res.length})`,
        { tone: drifted > 0 ? "warning" : "success" },
      );
    } catch (err) {
      toast(translateApiError(err, t), { tone: "danger" });
    } finally {
      setBusy("");
    }
  };
  const upstreamForSelected = useMemo(
    () => (selectedNode ? activeDef.edges.filter((e) => e.target === selectedNode.id).map((e) => e.source) : []),
    [activeDef.edges, selectedNode],
  );

  return (
    <div className="p-5 flex flex-col gap-4">
      {/* Top Workspace Switch: Visual Pipeline Builder | Apache Iceberg Dataset Center */}
      <div className="flex flex-wrap items-center justify-between gap-3">
        <SegmentedControl
          value={workspaceTab}
          onChange={(v) => setWorkspaceTab(v as "builder" | "datasets" | "orchestration")}
          options={[
            {
              value: "builder",
              label: isEn ? "Pipeline Builder" : "可视化管道编排",
            },
            {
              value: "datasets",
              label: isEn ? `Iceberg Datasets (${datasets.length})` : `版本化数据集中心 (${datasets.length})`,
            },
            {
              value: "orchestration",
              label: t("orchestration.tabTitle"),
            },
          ]}
        />
        {activeAsyncRunId && (
          <div className="flex items-center gap-2 rounded-lg border px-3 py-1.5" style={{ borderColor: "var(--accent)", background: "var(--accent-soft)" }}>
            <Badge tone="blue" mono={isEn}>{isEn ? `RUNNING · ${activeAsyncRunId}` : `运行中 · ${activeAsyncRunId}`}</Badge>
            <Button size="xs" variant="danger" icon={<Square size={10} />} onClick={() => void handleCancelRun(activeAsyncRunId)}>
              {isEn ? "Cancel Run" : "取消作业"}
            </Button>
          </div>
        )}
      </div>

      {workspaceTab === "datasets" ? (
        <IcebergDatasetCenter session={session} ontology={ontology} onDatasetsChanged={setDatasets} />
      ) : workspaceTab === "orchestration" ? (
        <DatasetOrchestrationPanel session={session} datasets={datasets} pipelines={defs} />
      ) : (
      <>
      {/* Top Header & Governance Toolbar */}
      <Card>
        <CardBody className="py-3.5 flex flex-wrap items-center justify-between gap-3">
          <div className="flex items-center gap-3 min-w-0">
            <div
              className="flex h-9 w-9 shrink-0 items-center justify-center rounded-xl"
              style={{ background: "var(--accent-soft)", color: "var(--accent)" }}
            >
              <Workflow size={18} />
            </div>
            <div className="min-w-0">
              <div className="flex items-center gap-2 flex-wrap">
                <h2 className="text-[15px] font-semibold m-0" style={{ color: "var(--text-primary)" }}>
                  {isEn ? "Pipeline Builder" : "数据管道编排中心"}
                </h2>
                <Badge tone="blue" mono>DuckDB · Iceberg v2</Badge>
                {!quarantineForbidden && (
                  <Badge tone={openQuarantineCount > 0 ? "amber" : "green"}>
                    {isEn ? `${openQuarantineCount} Quarantined` : `${openQuarantineCount} 条待修复隔离行`}
                  </Badge>
                )}
                {syncDriftRuns.length > 0 && (
                  <Badge tone={driftedSyncCount > 0 ? "red" : "green"} data-testid="pipeline-builder-drift-badge">
                    {driftedSyncCount > 0
                      ? `${t("dataHealth.driftDetected")} (${driftedSyncCount})`
                      : t("dataHealth.driftClean")}
                  </Badge>
                )}
              </div>
              <p className="text-[12px] mt-0.5 mb-0" style={{ color: "var(--text-muted)" }}>
                {isEn
                  ? "Execute visual, read-only DuckDB SQL, and Python container nodes in an isolated runner; read connectors directly and commit versioned Apache Iceberg datasets or Ontology objects."
                  : "在独立管道引擎中执行可视化算子、受沙箱保护的 SQL 与 Python 容器节点；直读外部连接器并原子提交支持分支与回滚的版本化数据集或本体对象表。"}
              </p>
            </div>
          </div>

          <div className="flex flex-wrap items-center gap-2">
            <Button
              size="sm"
              icon={<Database size={13} />}
              onClick={() => {
                setActiveDef({
                  id: "",
                  ontology: ontology.apiName,
                  apiName: `${ontology.apiName}IcebergSqlPipeline`,
                  displayName: isEn ? "DuckDB SQL → Iceberg Dataset" : "DuckDB SQL → Iceberg 版本化数据集模板",
                  description: isEn
                    ? "Computes metrics in a sandboxed DuckDB SQL node and commits an atomic Apache Iceberg v2 snapshot."
                    : "在 DuckDB 只读沙箱 SQL 节点中聚合清洗，并原子提交至 Apache Iceberg v2 数据集（支持分支/回滚/时间旅行）。",
                  nodes: [
                    {
                      id: "src_batch",
                      kind: "SOURCE",
                      label: isEn ? "Inline Batch" : "样例输入批次",
                      position: { x: 40, y: 100 },
                      config: {
                        sourceKind: "INLINE",
                        inlineRows: [
                          { id: "REC-1", category: "ENGINE", cost: 1200 },
                          { id: "REC-2", category: "AVIONICS", cost: 850 },
                          { id: "REC-3", category: "ENGINE", cost: 2400 },
                        ],
                      },
                    },
                    {
                      id: "sql_agg",
                      kind: "SQL",
                      label: isEn ? "DuckDB SQL Aggregate" : "DuckDB 只读 SQL 聚合",
                      position: { x: 340, y: 100 },
                      config: {
                        sql: "SELECT category, COUNT(*) AS order_count, SUM(cost) AS total_cost FROM src_batch GROUP BY category",
                      },
                    },
                    {
                      id: "out_iceberg",
                      kind: "OUTPUT",
                      label: isEn ? "Iceberg Dataset" : "写入 Iceberg 数据集",
                      position: { x: 660, y: 100 },
                      config: {
                        targetKind: "ICEBERG_DATASET",
                        datasetName: `${ontology.apiName}_category_metrics`,
                        datasetBranch: "main",
                        datasetWriteMode: "OVERWRITE",
                        schemaEvolution: "ADD_COLUMNS",
                      },
                    },
                  ],
                  edges: [
                    { id: "e1", source: "src_batch", target: "sql_agg" },
                    { id: "e2", source: "sql_agg", target: "out_iceberg" },
                  ],
                  status: "ACTIVE",
                });
                setSelectedNodeId("sql_agg");
                setPreview(null);
              }}
              data-testid="pipeline-load-iceberg-template-btn"
            >
              {isEn ? "SQL → Iceberg Template" : "SQL 入湖模板"}
            </Button>
            <Button
              size="sm"
              icon={<Sparkles size={13} />}
              onClick={() => {
                setActiveDef(buildSampleMultiSourcePipeline(ontology, isEn));
                setSelectedNodeId("join_main");
                setPreview(null);
              }}
              data-testid="pipeline-load-multisource-btn"
            >
              {isEn ? "Multi-Source Join Template" : "多源关联模板"}
            </Button>
            <Button
              size="sm"
              icon={<ShieldAlert size={13} />}
              onClick={() => {
                setActiveDef(buildDirtyQuarantineDemoPipeline(ontology, isEn));
                setSelectedNodeId("gate_quality");
                setPreview(null);
              }}
              data-testid="pipeline-load-quarantine-demo-btn"
            >
              {isEn ? "Dirty-Data Quarantine Demo" : "脏数据隔离演练"}
            </Button>
            <Button
              size="sm"
              icon={<ShieldCheck size={13} />}
              loading={busy === "drift"}
              onClick={() => void handleQuickDriftScan()}
              data-testid="pipeline-drift-scan-btn"
            >
              {isEn ? "Zero-Row Drift Scan" : "零行结构漂移巡检"}
            </Button>
            <Button
              size="sm"
              icon={<Eye size={13} />}
              loading={busy === "preview"}
              onClick={() => void handlePreview()}
              data-testid="pipeline-preview-btn"
            >
              {isEn ? "Read-Only Preview" : "只读试运行预览"}
            </Button>
            <Button
              size="sm"
              icon={<Save size={13} />}
              loading={busy === "save"}
              onClick={() => void handleSave()}
              data-testid="pipeline-save-btn"
            >
              {isEn ? "Save DAG" : "保存管道"}
            </Button>
            <Button
              size="sm"
              variant="primary"
              icon={<Play size={13} />}
              loading={busy === "run"}
              onClick={() => void handleRun()}
              data-testid="pipeline-run-btn"
            >
              {isEn ? "Run & Materialize" : "执行并物化入库"}
            </Button>
          </div>
        </CardBody>
      </Card>

      {/* Main 3-Column Studio: Catalog + Palette | ReactFlow DAG Canvas | Node Inspector */}
      <div className="grid grid-cols-12 gap-4">
        {/* Left: Saved Pipelines & Node Palette */}
        <div className="col-span-12 lg:col-span-3 flex flex-col gap-3">
          <Card>
            <CardHeader
              title={isEn ? `Pipelines (${defs.length})` : `管道列表 (${defs.length})`}
              action={
                <Button size="xs" icon={<RefreshCw size={11} />} onClick={() => void loadAll()}>
                  {isEn ? "Refresh" : "刷新"}
                </Button>
              }
            />
            <CardBody className="flex flex-col gap-2 max-h-[220px] overflow-y-auto">
              {loadingDefs ? (
                <Spinner />
              ) : defs.length === 0 ? (
                <div className="text-[12px] py-2" style={{ color: "var(--text-muted)" }}>
                  {isEn ? "No saved pipelines yet. Click Save DAG to persist the active draft." : "尚未保存管道，点击右上角「保存管道」落库。"}
                </div>
              ) : (
                defs.map((d) => (
                  <div
                    key={d.id}
                    onClick={() => {
                      setActiveDef(d);
                      setSelectedNodeId(d.nodes[0]?.id || "");
                      setPreview(null);
                    }}
                    className="rounded-lg border px-2.5 py-2 cursor-pointer flex items-center justify-between gap-1.5"
                    style={{
                      borderColor: activeDef.id === d.id ? "var(--accent)" : "var(--border-subtle)",
                      background: activeDef.id === d.id ? "var(--accent-soft)" : "var(--bg-subtle)",
                    }}
                  >
                    <div className="min-w-0">
                      <div className="text-[12.5px] font-semibold truncate">{d.displayName || d.apiName}</div>
                      <div className="text-[10.5px] font-mono truncate" style={{ color: "var(--text-muted)" }}>
                        {isEn ? `${d.nodes.length} nodes` : `${d.nodes.length} 个节点`} · {d.targetObjectType || "-"}
                      </div>
                    </div>
                    <Button
                      size="xs"
                      variant="ghost"
                      icon={<Trash2 size={11} />}
                      onClick={async (e) => {
                        e.stopPropagation();
                        await deletePipelineDef(session, d.id);
                        setDefs((prev) => prev.filter((x) => x.id !== d.id));
                        if (activeDef.id === d.id) {
                          setActiveDef(buildSampleMultiSourcePipeline(ontology, isEn));
                        }
                      }}
                    />
                  </div>
                ))
              )}
            </CardBody>
          </Card>

          <Card>
            <CardHeader title={isEn ? "Pipeline Metadata & Add Nodes" : "管道配置与节点工具箱"} />
            <CardBody className="flex flex-col gap-2.5">
              <div>
                <FieldLabel>{isEn ? "API Name" : "管道标识"}</FieldLabel>
                <Input
                  className="w-full font-mono"
                  value={activeDef.apiName}
                  onChange={(e) => setActiveDef((p) => ({ ...p, apiName: e.target.value }))}
                  data-testid="pipeline-apiname-input"
                />
              </div>
              <div>
                <FieldLabel>{isEn ? "Display Name" : "显示名称"}</FieldLabel>
                <Input
                  className="w-full"
                  value={activeDef.displayName}
                  onChange={(e) => setActiveDef((p) => ({ ...p, displayName: e.target.value }))}
                />
              </div>
              <div className="grid grid-cols-2 gap-1.5">
                <div>
                  <FieldLabel>{isEn ? "Watermark Col" : "增量水位列"}</FieldLabel>
                  <Input
                    className="w-full font-mono"
                    value={activeDef.watermarkColumn || ""}
                    onChange={(e) => setActiveDef((p) => ({ ...p, watermarkColumn: e.target.value }))}
                    placeholder={isEn ? "e.g. batchSeq" : "如 batchSeq"}
                  />
                </div>
                <div>
                  <FieldLabel>{isEn ? "Watermark Val" : "当前水位值"}</FieldLabel>
                  <Input
                    className="w-full font-mono"
                    value={activeDef.watermarkValue || ""}
                    onChange={(e) => setActiveDef((p) => ({ ...p, watermarkValue: e.target.value }))}
                    placeholder={isEn ? "(empty = full)" : "留空表示全量"}
                  />
                </div>
              </div>
              <div>
                <FieldLabel>{isEn ? "Late-Row Look-Back" : "迟到行回看范围"}</FieldLabel>
                <Input
                  className="w-full font-mono"
                  value={activeDef.watermarkLookback || ""}
                  onChange={(e) => setActiveDef((p) => ({ ...p, watermarkLookback: e.target.value }))}
                  placeholder={isEn ? "24h / 7d for times, 1000 for numbers (empty = off)" : "时间列填 24h、7d，数字列填 1000；留空不回看"}
                  data-testid="pipeline-lookback-input"
                />
              </div>
              <div className="pt-1 border-t space-y-2" style={{ borderColor: "var(--border-subtle)" }}>
                <div>
                  <FieldLabel>{t("orchestration.dependsOnLabel")}</FieldLabel>
                  <Input
                    className="w-full font-mono"
                    value={(activeDef.dependsOnDatasets ?? []).join(", ")}
                    onChange={(e) =>
                      setActiveDef((p) => ({
                        ...p,
                        dependsOnDatasets: e.target.value
                          .split(",")
                          .map((s) => s.trim())
                          .filter(Boolean),
                      }))
                    }
                    placeholder={t("orchestration.dependsOnPlaceholder")}
                    data-testid="pipeline-depends-on-input"
                  />
                </div>
                <div className="grid grid-cols-2 gap-1.5 items-end">
                  <label className="flex items-center gap-1.5 text-[11.5px] cursor-pointer py-1">
                    <input
                      type="checkbox"
                      checked={activeDef.cascadeEnabled !== false}
                      onChange={(e) => setActiveDef((p) => ({ ...p, cascadeEnabled: e.target.checked }))}
                    />
                    <span>{t("orchestration.cascadeEnabledLabel")}</span>
                  </label>
                  <div>
                    <FieldLabel>{t("orchestration.cooldownSecondsLabel")}</FieldLabel>
                    <Input
                      type="number"
                      min={0}
                      className="w-full font-mono"
                      value={String(activeDef.cooldownSeconds ?? 0)}
                      onChange={(e) => setActiveDef((p) => ({ ...p, cooldownSeconds: Math.max(0, Number(e.target.value) || 0) }))}
                    />
                  </div>
                </div>
                <div className="pt-2 border-t space-y-2" style={{ borderColor: "var(--border-subtle)" }} data-testid="pipeline-triggers-section">
                  <div className="flex items-center justify-between gap-1">
                    <FieldLabel>{t("lakehouseDagDriftBacktest.triggersSectionTitle")}</FieldLabel>
                    <Button
                      size="xs"
                      icon={<Plus size={11} />}
                      onClick={() =>
                        setActiveDef((p) => ({
                          ...p,
                          triggers: {
                            upstreams: [
                              ...(p.triggers?.upstreams ?? []),
                              { kind: "ICEBERG_DATASET", name: "", branch: "main", debounceSeconds: 0 },
                            ],
                          },
                        }))
                      }
                      data-testid="pipeline-add-upstream-trigger-btn"
                    >
                      {t("lakehouseDagDriftBacktest.triggersAddBtn")}
                    </Button>
                  </div>
                  {(activeDef.triggers?.upstreams ?? []).length === 0 ? (
                    <div className="text-[11px]" style={{ color: "var(--text-muted)" }}>
                      {t("lakehouseDagDriftBacktest.triggersEmpty")}
                    </div>
                  ) : (
                    <div className="flex flex-col gap-2">
                      {(activeDef.triggers?.upstreams ?? []).map((u, idx) => (
                        <div
                          key={idx}
                          className="rounded border p-2 flex flex-col gap-1.5"
                          style={{ borderColor: "var(--border-subtle)", background: "var(--bg-surface-muted)" }}
                          data-testid={`pipeline-upstream-trigger-row-${idx}`}
                        >
                          <div className="grid grid-cols-2 gap-1.5">
                            <Select
                              className="w-full"
                              value={u.kind}
                              onChange={(e) =>
                                setActiveDef((p) => ({
                                  ...p,
                                  triggers: {
                                    upstreams: (p.triggers?.upstreams ?? []).map((item, i) =>
                                      i === idx ? { ...item, kind: e.target.value } : item,
                                    ),
                                  },
                                }))
                              }
                            >
                              <option value="ICEBERG_DATASET">{t("lakehouseDagDriftBacktest.triggerKindIceberg")}</option>
                              <option value="OBJECT_TYPE">{t("lakehouseDagDriftBacktest.triggerKindObjectType")}</option>
                            </Select>
                            <Input
                              className="w-full font-mono"
                              value={u.name}
                              onChange={(e) =>
                                setActiveDef((p) => ({
                                  ...p,
                                  triggers: {
                                    upstreams: (p.triggers?.upstreams ?? []).map((item, i) =>
                                      i === idx ? { ...item, name: e.target.value } : item,
                                    ),
                                  },
                                }))
                              }
                              placeholder={t("lakehouseDagDriftBacktest.triggerNamePlaceholder")}
                              data-testid={`pipeline-upstream-trigger-name-${idx}`}
                            />
                          </div>
                          <div className="grid grid-cols-12 gap-1.5 items-center">
                            <Input
                              className="col-span-5 font-mono"
                              value={u.branch || ""}
                              onChange={(e) =>
                                setActiveDef((p) => ({
                                  ...p,
                                  triggers: {
                                    upstreams: (p.triggers?.upstreams ?? []).map((item, i) =>
                                      i === idx ? { ...item, branch: e.target.value } : item,
                                    ),
                                  },
                                }))
                              }
                              placeholder={t("lakehouseDagDriftBacktest.triggerBranchPlaceholder")}
                            />
                            <Input
                              type="number"
                              min={0}
                              className="col-span-4 font-mono"
                              value={String(u.debounceSeconds ?? 0)}
                              onChange={(e) =>
                                setActiveDef((p) => ({
                                  ...p,
                                  triggers: {
                                    upstreams: (p.triggers?.upstreams ?? []).map((item, i) =>
                                      i === idx ? { ...item, debounceSeconds: Math.max(0, Number(e.target.value) || 0) } : item,
                                    ),
                                  },
                                }))
                              }
                              title={t("lakehouseDagDriftBacktest.triggerDebounceLabel")}
                            />
                            <Button
                              size="xs"
                              variant="ghost"
                              className="col-span-3"
                              onClick={() =>
                                setActiveDef((p) => ({
                                  ...p,
                                  triggers: {
                                    upstreams: (p.triggers?.upstreams ?? []).filter((_, i) => i !== idx),
                                  },
                                }))
                              }
                            >
                              {t("lakehouseDagDriftBacktest.triggerRemoveBtn")}
                            </Button>
                          </div>
                        </div>
                      ))}
                    </div>
                  )}
                </div>
              </div>
              <div className="pt-1 border-t" style={{ borderColor: "var(--border-subtle)" }}>
                <FieldLabel>{isEn ? "Append DAG Node" : "添加算子节点"}</FieldLabel>
                <div className="grid grid-cols-2 gap-1.5 mt-1">
                  {(
                    [
                      "SOURCE",
                      "FILTER",
                      "JOIN",
                      "UNION",
                      "DERIVE",
                      "AGGREGATE",
                      "WINDOW",
                      "PIVOT",
                      "UNPIVOT",
                      "SQL",
                      "PYTHON",
                      "TRANSFORM",
                      "AIP_LOGIC",
                      "EXPECTATIONS",
                      "OUTPUT",
                    ] as PipelineNodeKind[]
                  ).map((k) => (
                    <Button key={k} size="xs" icon={<Plus size={11} />} onClick={() => addNode(k)} data-testid={`pipeline-add-node-${k.toLowerCase()}`}>
                      {isEn ? NODE_COLORS[k].labelEn : NODE_COLORS[k].labelZh}
                    </Button>
                  ))}
                </div>
              </div>
            </CardBody>
          </Card>
        </div>

        {/* Center: ReactFlow Interactive DAG Canvas */}
        <div className="col-span-12 lg:col-span-5">
          <Card className="h-full flex flex-col">
            <CardHeader
              title={
                <div className="flex items-center gap-2 text-[13px]">
                  <GitMerge size={14} style={{ color: "var(--accent)" }} />
                  {isEn ? "Interactive DAG Canvas" : "可视化编排画布"}
                  <Badge tone="neutral" mono>
                    {isEn
                      ? `${activeDef.nodes.length} nodes / ${activeDef.edges.length} edges`
                      : `${activeDef.nodes.length} 节点 / ${activeDef.edges.length} 连线`}
                  </Badge>
                </div>
              }
            />
            <div className="h-[460px] w-full" data-testid="pipeline-dag-canvas">
              <ReactFlow
                key={`${activeDef.apiName}-${activeDef.nodes.length}`}
                nodes={rfNodes}
                edges={rfEdges}
                nodeTypes={NODE_TYPES}
                onNodeClick={(_, n) => setSelectedNodeId(n.id)}
                onNodeDragStop={(_, n) => updateNode(n.id, { position: n.position })}
                onConnect={onConnect}
                minZoom={0.35}
                fitView
                fitViewOptions={{ padding: 0.2 }}
              >
                <Background gap={16} size={1} />
                <Controls />
                <MiniMap zoomable pannable />
              </ReactFlow>
            </div>
          </Card>
        </div>

        {/* Right: Context-Sensitive Node Inspector */}
        <div className="col-span-12 lg:col-span-4">
          <Card className="h-full">
            <CardHeader
              title={
                <div className="flex items-center gap-2 text-[13px]">
                  <span>
                    {selectedNode
                      ? `${isEn ? selectedNode.kind : (NODE_COLORS[selectedNode.kind]?.labelZh ?? selectedNode.kind)}${isEn ? ": " : "："}${selectedNode.label || selectedNode.id}`
                      : isEn
                        ? "Select a DAG node"
                        : "点击画布节点配置参数"}
                  </span>
                </div>
              }
              action={
                selectedNode && activeDef.nodes.length > 1 ? (
                  <Button size="xs" variant="danger" icon={<Trash2 size={11} />} onClick={() => removeNode(selectedNode.id)}>
                    {isEn ? "Delete" : "删除节点"}
                  </Button>
                ) : undefined
              }
            />
            <CardBody className="flex flex-col gap-3 max-h-[450px] overflow-y-auto">
              {!selectedNode ? (
                <EmptyState
                  icon={<Workflow size={22} />}
                  title={isEn ? "No node selected" : "未选中节点"}
                  description={isEn ? "Click any node on the DAG canvas to configure its parameters." : "点击左侧 DAG 画布上的任意节点即可编辑算子配置。"}
                />
              ) : (
                <>
                  <div className="grid grid-cols-2 gap-2">
                    <div>
                      <FieldLabel>{isEn ? "Node ID" : "节点编号"}</FieldLabel>
                      <Input className="w-full font-mono" value={selectedNode.id} disabled />
                    </div>
                    <div>
                      <FieldLabel>{isEn ? "Label" : "节点名称"}</FieldLabel>
                      <Input
                        className="w-full"
                        value={selectedNode.label}
                        onChange={(e) => updateNode(selectedNode.id, { label: e.target.value })}
                      />
                    </div>
                  </div>

                  {/* SOURCE config */}
                  {selectedNode.kind === "SOURCE" && (
                    <div className="flex flex-col gap-2">
                      <div>
                        <FieldLabel>{isEn ? "Source Kind" : "数据源类型"}</FieldLabel>
                        <Select
                          className="w-full"
                          value={selectedNode.config.sourceKind || "OBJECT_TYPE"}
                          onChange={(e) => updateNodeConfig(selectedNode.id, { sourceKind: e.target.value })}
                        >
                          <option value="OBJECT_TYPE">{isEn ? "OBJECT_TYPE (Materialized Ontology Table)" : "本体物化对象表"}</option>
                          <option value="CONNECTOR">{isEn ? "CONNECTOR (External PG / MySQL / S3 / REST)" : "外部连接器（PG / MySQL / S3 / REST）"}</option>
                          <option value="ICEBERG_DATASET">{isEn ? "ICEBERG_DATASET (Managed Iceberg Dataset)" : "版本化数据集（Iceberg）"}</option>
                          <option value="INLINE">{isEn ? "INLINE (Staging JSON Batch)" : "在线暂存批次（JSON）"}</option>
                          <option value="PG_TABLE">{isEn ? "PG_TABLE (PostgreSQL Table)" : "PostgreSQL 只读表"}</option>
                        </Select>
                      </div>
                      {selectedNode.config.sourceKind === "CONNECTOR" && (
                        <>
                          <div>
                            <FieldLabel>{isEn ? "Connector (from Ontology YAML)" : "外部连接器（本体已声明）"}</FieldLabel>
                            <Select
                              className="w-full font-mono"
                              value={selectedNode.config.connectorName || ""}
                              onChange={(e) => updateNodeConfig(selectedNode.id, { connectorName: e.target.value })}
                            >
                              <option value="">-- {isEn ? "Select connector" : "选择连接器"} --</option>
                              {batchConnectors.map(([name, c]) => (
                                <option key={name} value={name}>
                                  {name} ({c.kind || "postgres"})
                                </option>
                              ))}
                            </Select>
                          </div>
                          <div className="grid grid-cols-2 gap-2">
                            <div>
                              <FieldLabel>{isEn ? "Table / S3 Path / Endpoint" : "表名 / S3 路径 / 接口路径"}</FieldLabel>
                              <Input
                                className="w-full font-mono"
                                value={selectedNode.config.resourcePath || ""}
                                onChange={(e) => updateNodeConfig(selectedNode.id, { resourcePath: e.target.value })}
                                placeholder="public.orders or raw/*.parquet"
                              />
                            </div>
                            <div>
                              <FieldLabel>{isEn ? "File Format (S3)" : "文件格式（S3）"}</FieldLabel>
                              <Select
                                className="w-full"
                                value={selectedNode.config.connectorFormat || "parquet"}
                                onChange={(e) => updateNodeConfig(selectedNode.id, { connectorFormat: e.target.value })}
                              >
                                <option value="parquet">Parquet</option>
                                <option value="csv">CSV</option>
                                <option value="json">JSON / NDJSON</option>
                              </Select>
                            </div>
                          </div>
                        </>
                      )}
                      {selectedNode.config.sourceKind === "ICEBERG_DATASET" && (
                        <>
                          <div>
                            <FieldLabel>{isEn ? "Iceberg Dataset" : "版本化数据集"}</FieldLabel>
                            <Select
                              className="w-full font-mono"
                              value={selectedNode.config.datasetName || ""}
                              onChange={(e) => updateNodeConfig(selectedNode.id, { datasetName: e.target.value })}
                            >
                              <option value="">-- {isEn ? "Select dataset" : "选择数据集"} --</option>
                              {datasets.map((d) => (
                                <option key={d.id} value={d.name}>
                                  {d.name} ({d.defaultBranch || "main"})
                                </option>
                              ))}
                            </Select>
                          </div>
                          <div className="grid grid-cols-2 gap-2">
                            <div>
                              <FieldLabel>{isEn ? "Branch / Tag" : "分支 / 标签"}</FieldLabel>
                              <Input
                                className="w-full font-mono"
                                value={selectedNode.config.datasetBranch || "main"}
                                onChange={(e) => updateNodeConfig(selectedNode.id, { datasetBranch: e.target.value })}
                              />
                            </div>
                            <div>
                              <FieldLabel>{isEn ? "Incremental Mode" : "增量消费模式"}</FieldLabel>
                              <Select
                                className="w-full"
                                value={selectedNode.config.incrementalMode || "FULL"}
                                onChange={(e) => updateNodeConfig(selectedNode.id, { incrementalMode: e.target.value })}
                              >
                                <option value="FULL">{isEn ? "FULL (Full snapshot)" : "全量读取"}</option>
                                <option value="SNAPSHOT">{isEn ? "SNAPSHOT (Iceberg snapshot delta)" : "快照增量消费"}</option>
                                <option value="WATERMARK">{isEn ? "WATERMARK (Watermark column)" : "水位列增量消费"}</option>
                              </Select>
                            </div>
                          </div>
                          <div>
                            <FieldLabel>{isEn ? "Pin Snapshot ID (optional Time-Travel)" : "固定快照编号（可选历史回溯）"}</FieldLabel>
                            <Input
                              className="w-full font-mono"
                              value={selectedNode.config.datasetSnapshotId || ""}
                              onChange={(e) =>
                                updateNodeConfig(selectedNode.id, {
                                  datasetSnapshotId: e.target.value.trim() || undefined,
                                })
                              }
                            />
                          </div>
                        </>
                      )}
                      {(selectedNode.config.sourceKind || "OBJECT_TYPE") === "OBJECT_TYPE" && (
                        <div>
                          <FieldLabel>{isEn ? "Object Type" : "对象类型"}</FieldLabel>
                          <Select
                            className="w-full"
                            value={selectedNode.config.objectType || ""}
                            onChange={(e) => updateNodeConfig(selectedNode.id, { objectType: e.target.value })}
                          >
                            {objectTypes.map((ot) => (
                              <option key={ot.apiName} value={ot.apiName}>{ot.apiName}</option>
                            ))}
                          </Select>
                        </div>
                      )}
                      {selectedNode.config.sourceKind === "PG_TABLE" && (
                        <div>
                          <FieldLabel>{isEn ? "Table Name (schema.table)" : "数据库表名 (schema.table)"}</FieldLabel>
                          <Input
                            className="w-full font-mono"
                            value={selectedNode.config.tableName || ""}
                            onChange={(e) => updateNodeConfig(selectedNode.id, { tableName: e.target.value })}
                            placeholder="staging.raw_orders"
                          />
                        </div>
                      )}
                      {selectedNode.config.sourceKind === "INLINE" && (
                        <div>
                          <FieldLabel>{isEn ? "Inline Rows (JSON Array)" : "内联批次数据 (JSON 数组)"}</FieldLabel>
                          <Textarea
                            rows={6}
                            className="w-full font-mono text-[11px]"
                            value={JSON.stringify(selectedNode.config.inlineRows ?? [], null, 2)}
                            onChange={(e) => {
                              try {
                                const parsed = JSON.parse(e.target.value);
                                if (Array.isArray(parsed)) {
                                  updateNodeConfig(selectedNode.id, { inlineRows: parsed });
                                }
                              } catch {
                                // ignore transient invalid JSON while typing
                              }
                            }}
                          />
                        </div>
                      )}
                    </div>
                  )}

                  {/* FILTER config */}
                  {selectedNode.kind === "FILTER" && (
                    <div className="grid grid-cols-3 gap-2">
                      <div>
                        <FieldLabel>{isEn ? "Field" : "字段"}</FieldLabel>
                        <Input
                          className="w-full font-mono"
                          value={selectedNode.config.field || ""}
                          onChange={(e) => updateNodeConfig(selectedNode.id, { field: e.target.value })}
                        />
                      </div>
                      <div>
                        <FieldLabel>{isEn ? "Operator" : "操作符"}</FieldLabel>
                        <Select
                          className="w-full"
                          value={selectedNode.config.op || "eq"}
                          onChange={(e) => updateNodeConfig(selectedNode.id, { op: e.target.value })}
                        >
                          {["eq", "neq", "gt", "gte", "lt", "lte", "contains", "starts_with", "is_null", "not_null", "in"].map((op) => (
                            <option key={op} value={op}>{op}</option>
                          ))}
                        </Select>
                      </div>
                      <div>
                        <FieldLabel>{isEn ? "Value" : "值"}</FieldLabel>
                        <Input
                          className="w-full"
                          value={selectedNode.config.value || ""}
                          onChange={(e) => updateNodeConfig(selectedNode.id, { value: e.target.value })}
                        />
                      </div>
                    </div>
                  )}

                  {/* JOIN config */}
                  {selectedNode.kind === "JOIN" && (
                    <div className="flex flex-col gap-2">
                      <div className="grid grid-cols-2 gap-2">
                        <div>
                          <FieldLabel>{isEn ? "Join Type" : "关联方式"}</FieldLabel>
                          <Select
                            className="w-full"
                            value={selectedNode.config.joinType || "LEFT"}
                            onChange={(e) => updateNodeConfig(selectedNode.id, { joinType: e.target.value })}
                            data-testid="pipeline-join-type-select"
                          >
                            <option value="LEFT">{t("pipelineAdvancedOps.joinLeft")}</option>
                            <option value="INNER">{t("pipelineAdvancedOps.joinInner")}</option>
                            <option value="RIGHT">{t("pipelineAdvancedOps.joinRight")}</option>
                            <option value="FULL">{t("pipelineAdvancedOps.joinFull")}</option>
                            <option value="SEMI">{t("pipelineAdvancedOps.joinSemi")}</option>
                            <option value="ANTI">{t("pipelineAdvancedOps.joinAnti")}</option>
                          </Select>
                        </div>
                        <div>
                          <FieldLabel>{isEn ? "Right Column Prefix" : "右表列前缀"}</FieldLabel>
                          <Input
                            className="w-full font-mono"
                            value={selectedNode.config.rightPrefix || "ref_"}
                            onChange={(e) => updateNodeConfig(selectedNode.id, { rightPrefix: e.target.value })}
                          />
                        </div>
                      </div>
                      <div className="grid grid-cols-2 gap-2">
                        <div>
                          <FieldLabel>{isEn ? "Left Key" : "左表关联键"}</FieldLabel>
                          <Input
                            className="w-full font-mono"
                            value={selectedNode.config.leftKey || ""}
                            onChange={(e) => updateNodeConfig(selectedNode.id, { leftKey: e.target.value })}
                          />
                        </div>
                        <div>
                          <FieldLabel>{isEn ? "Right Key" : "右表关联键"}</FieldLabel>
                          <Input
                            className="w-full font-mono"
                            value={selectedNode.config.rightKey || ""}
                            onChange={(e) => updateNodeConfig(selectedNode.id, { rightKey: e.target.value })}
                          />
                        </div>
                      </div>
                    </div>
                  )}

                  {/* UNION config */}
                  {selectedNode.kind === "UNION" && (
                    <div>
                      <FieldLabel>{isEn ? "Union Mode" : "合并模式"}</FieldLabel>
                      <Select
                        className="w-full"
                        value={selectedNode.config.unionMode || "UNION_ALL"}
                        onChange={(e) => updateNodeConfig(selectedNode.id, { unionMode: e.target.value })}
                      >
                        <option value="UNION_ALL">{isEn ? "UNION ALL (Keep All)" : "保留全部（不去重）"}</option>
                        <option value="UNION">{isEn ? "UNION (Deduplicate)" : "合并去重"}</option>
                      </Select>
                    </div>
                  )}

                  {/* DERIVE config */}
                  {selectedNode.kind === "DERIVE" && (
                    <div className="flex flex-col gap-2">
                      <div className="flex items-center justify-between">
                        <FieldLabel>{isEn ? "Safe Derived Expressions" : "安全派生列表达式"}</FieldLabel>
                        <Button
                          size="xs"
                          icon={<Plus size={11} />}
                          onClick={() =>
                            updateNodeConfig(selectedNode.id, {
                              expressions: [
                                ...(selectedNode.config.expressions ?? []),
                                { outputField: `col_${(selectedNode.config.expressions?.length ?? 0) + 1}`, op: "UPPER", leftField: "" },
                              ],
                            })
                          }
                        >
                          {isEn ? "Expr" : "新增表达式"}
                        </Button>
                      </div>
                      {(selectedNode.config.expressions ?? []).map((ex, i) => (
                        <div key={i} className="rounded-lg border p-2 flex flex-col gap-1.5" style={{ borderColor: "var(--border-subtle)" }}>
                          <div className="grid grid-cols-2 gap-1.5">
                            <Input
                              placeholder="outputField"
                              value={ex.outputField}
                              onChange={(e) => {
                                const next = [...(selectedNode.config.expressions ?? [])];
                                next[i] = { ...ex, outputField: e.target.value };
                                updateNodeConfig(selectedNode.id, { expressions: next });
                              }}
                            />
                            <Select
                              value={ex.op}
                              onChange={(e) => {
                                const next = [...(selectedNode.config.expressions ?? [])];
                                next[i] = { ...ex, op: e.target.value as PipelineDeriveExpr["op"] };
                                updateNodeConfig(selectedNode.id, { expressions: next });
                              }}
                            >
                              {["COALESCE", "CONCAT", "UPPER", "LOWER", "ADD", "SUB", "MUL", "DIV", "LITERAL", "RENAME", "CAST_TEXT", "CAST_NUM"].map((o) => (
                                <option key={o} value={o}>{o}</option>
                              ))}
                            </Select>
                          </div>
                          <div className="grid grid-cols-3 gap-1.5">
                            <Input
                              placeholder="leftField"
                              value={ex.leftField || ""}
                              onChange={(e) => {
                                const next = [...(selectedNode.config.expressions ?? [])];
                                next[i] = { ...ex, leftField: e.target.value };
                                updateNodeConfig(selectedNode.id, { expressions: next });
                              }}
                            />
                            <Input
                              placeholder="rightField"
                              value={ex.rightField || ""}
                              onChange={(e) => {
                                const next = [...(selectedNode.config.expressions ?? [])];
                                next[i] = { ...ex, rightField: e.target.value };
                                updateNodeConfig(selectedNode.id, { expressions: next });
                              }}
                            />
                            <Input
                              placeholder="literal"
                              value={ex.literal || ""}
                              onChange={(e) => {
                                const next = [...(selectedNode.config.expressions ?? [])];
                                next[i] = { ...ex, literal: e.target.value };
                                updateNodeConfig(selectedNode.id, { expressions: next });
                              }}
                            />
                          </div>
                        </div>
                      ))}
                    </div>
                  )}

                  {/* AGGREGATE config */}
                  {selectedNode.kind === "AGGREGATE" && (
                    <div className="flex flex-col gap-2.5" data-testid="pipeline-aggregate-inspector">
                      <div>
                        <FieldLabel>{t("pipelineAdvancedOps.groupByLabel")}</FieldLabel>
                        <Input
                          className="w-full font-mono"
                          value={(selectedNode.config.groupBy ?? []).join(", ")}
                          placeholder={t("pipelineAdvancedOps.groupByPlaceholder")}
                          onChange={(e) =>
                            updateNodeConfig(selectedNode.id, {
                              groupBy: e.target.value.split(",").map((s) => s.trim()).filter(Boolean),
                            })
                          }
                          data-testid="pipeline-aggregate-groupby"
                        />
                      </div>
                      <div className="flex items-center justify-between">
                        <FieldLabel>{t("pipelineAdvancedOps.aggregationsLabel")}</FieldLabel>
                        <Button
                          size="xs"
                          icon={<Plus size={11} />}
                          onClick={() =>
                            updateNodeConfig(selectedNode.id, {
                              aggregations: [
                                ...(selectedNode.config.aggregations ?? []),
                                { outputField: `metric_${(selectedNode.config.aggregations?.length ?? 0) + 1}`, op: "COUNT" },
                              ],
                            })
                          }
                        >
                          {t("pipelineAdvancedOps.addAggBtn")}
                        </Button>
                      </div>
                      {(selectedNode.config.aggregations ?? []).map((ag, i) => (
                        <div key={i} className="rounded-lg border p-2 flex flex-col gap-1.5" style={{ borderColor: "var(--border-subtle)", background: "var(--bg-subtle)" }}>
                          <div className="grid grid-cols-2 gap-1.5">
                            <Input
                              className="font-mono"
                              placeholder="outputField"
                              value={ag.outputField}
                              onChange={(e) => {
                                const next = [...(selectedNode.config.aggregations ?? [])];
                                next[i] = { ...ag, outputField: e.target.value };
                                updateNodeConfig(selectedNode.id, { aggregations: next });
                              }}
                            />
                            <Select
                              value={ag.op}
                              onChange={(e) => {
                                const next = [...(selectedNode.config.aggregations ?? [])];
                                next[i] = { ...ag, op: e.target.value as PipelineAggregateExpr["op"] };
                                updateNodeConfig(selectedNode.id, { aggregations: next });
                              }}
                            >
                              {["COUNT", "SUM", "AVG", "MIN", "MAX", "COUNT_DISTINCT", "PERCENTILE"].map((op) => (
                                <option key={op} value={op}>{op}</option>
                              ))}
                            </Select>
                          </div>
                          <div className="grid grid-cols-2 gap-1.5">
                            <Input
                              className="font-mono"
                              placeholder="field"
                              value={ag.field || ""}
                              onChange={(e) => {
                                const next = [...(selectedNode.config.aggregations ?? [])];
                                next[i] = { ...ag, field: e.target.value };
                                updateNodeConfig(selectedNode.id, { aggregations: next });
                              }}
                            />
                            {ag.op === "PERCENTILE" ? (
                              <Input
                                type="number"
                                step="0.05"
                                min={0}
                                max={1}
                                className="font-mono"
                                placeholder={t("pipelineAdvancedOps.percentileLabel")}
                                value={ag.percentile ?? 0.5}
                                onChange={(e) => {
                                  const next = [...(selectedNode.config.aggregations ?? [])];
                                  next[i] = { ...ag, percentile: Number(e.target.value) };
                                  updateNodeConfig(selectedNode.id, { aggregations: next });
                                }}
                              />
                            ) : (
                              <Button
                                size="xs"
                                variant="ghost"
                                icon={<Trash2 size={11} />}
                                onClick={() =>
                                  updateNodeConfig(selectedNode.id, {
                                    aggregations: (selectedNode.config.aggregations ?? []).filter((_, idx) => idx !== i),
                                  })
                                }
                              >
                                {isEn ? "Remove" : "移除"}
                              </Button>
                            )}
                          </div>
                        </div>
                      ))}
                    </div>
                  )}

                  {/* WINDOW config */}
                  {selectedNode.kind === "WINDOW" && (
                    <div className="flex flex-col gap-2.5" data-testid="pipeline-window-inspector">
                      <div>
                        <FieldLabel>{t("pipelineAdvancedOps.windowModeLabel")}</FieldLabel>
                        <Select
                          className="w-full"
                          value={selectedNode.config.windowMode || "DEDUPLICATE"}
                          onChange={(e) => updateNodeConfig(selectedNode.id, { windowMode: e.target.value })}
                          data-testid="pipeline-window-mode"
                        >
                          <option value="DEDUPLICATE">{t("pipelineAdvancedOps.windowModeDeduplicate")}</option>
                          <option value="COMPUTE">{t("pipelineAdvancedOps.windowModeCompute")}</option>
                        </Select>
                      </div>
                      <div>
                        <FieldLabel>{t("pipelineAdvancedOps.partitionByLabel")}</FieldLabel>
                        <Input
                          className="w-full font-mono"
                          value={(selectedNode.config.partitionBy ?? []).join(", ")}
                          onChange={(e) =>
                            updateNodeConfig(selectedNode.id, {
                              partitionBy: e.target.value.split(",").map((s) => s.trim()).filter(Boolean),
                            })
                          }
                        />
                      </div>
                      <div className="space-y-1.5">
                        <div className="flex items-center justify-between">
                          <FieldLabel>{t("pipelineAdvancedOps.windowOrderByLabel")}</FieldLabel>
                          <Button
                            size="xs"
                            icon={<Plus size={11} />}
                            onClick={() =>
                              updateNodeConfig(selectedNode.id, {
                                windowOrderBy: [...(selectedNode.config.windowOrderBy ?? []), { field: "ts", direction: "DESC" }],
                              })
                            }
                          >
                            {t("pipelineAdvancedOps.addOrderBtn")}
                          </Button>
                        </div>
                        {(selectedNode.config.windowOrderBy ?? []).map((ob, i) => (
                          <div key={i} className="grid grid-cols-12 gap-1.5 items-center">
                            <Input
                              className="col-span-6 font-mono"
                              value={ob.field}
                              onChange={(e) => {
                                const next: PipelineWindowOrderField[] = [...(selectedNode.config.windowOrderBy ?? [])];
                                next[i] = { ...ob, field: e.target.value };
                                updateNodeConfig(selectedNode.id, { windowOrderBy: next });
                              }}
                            />
                            <Select
                              className="col-span-4"
                              value={ob.direction || "ASC"}
                              onChange={(e) => {
                                const next: PipelineWindowOrderField[] = [...(selectedNode.config.windowOrderBy ?? [])];
                                next[i] = { ...ob, direction: e.target.value };
                                updateNodeConfig(selectedNode.id, { windowOrderBy: next });
                              }}
                            >
                              <option value="ASC">ASC</option>
                              <option value="DESC">DESC</option>
                            </Select>
                            <Button
                              size="xs"
                              variant="ghost"
                              className="col-span-2"
                              icon={<Trash2 size={11} />}
                              onClick={() =>
                                updateNodeConfig(selectedNode.id, {
                                  windowOrderBy: (selectedNode.config.windowOrderBy ?? []).filter((_, idx) => idx !== i),
                                })
                              }
                            />
                          </div>
                        ))}
                      </div>
                      {(selectedNode.config.windowMode || "DEDUPLICATE") === "COMPUTE" && (
                        <div className="space-y-1.5">
                          <div className="flex items-center justify-between">
                            <FieldLabel>{t("pipelineAdvancedOps.windowsLabel")}</FieldLabel>
                            <Button
                              size="xs"
                              icon={<Plus size={11} />}
                              onClick={() =>
                                updateNodeConfig(selectedNode.id, {
                                  windows: [
                                    ...(selectedNode.config.windows ?? []),
                                    { outputField: `win_${(selectedNode.config.windows?.length ?? 0) + 1}`, fn: "ROW_NUMBER" },
                                  ],
                                })
                              }
                            >
                              {t("pipelineAdvancedOps.addWindowBtn")}
                            </Button>
                          </div>
                          {(selectedNode.config.windows ?? []).map((wx, i) => (
                            <div key={i} className="rounded-lg border p-2 flex flex-col gap-1.5" style={{ borderColor: "var(--border-subtle)", background: "var(--bg-subtle)" }}>
                              <div className="grid grid-cols-2 gap-1.5">
                                <Input
                                  className="font-mono"
                                  placeholder="outputField"
                                  value={wx.outputField}
                                  onChange={(e) => {
                                    const next: PipelineWindowExpr[] = [...(selectedNode.config.windows ?? [])];
                                    next[i] = { ...wx, outputField: e.target.value };
                                    updateNodeConfig(selectedNode.id, { windows: next });
                                  }}
                                />
                                <Select
                                  value={wx.fn}
                                  onChange={(e) => {
                                    const next: PipelineWindowExpr[] = [...(selectedNode.config.windows ?? [])];
                                    next[i] = { ...wx, fn: e.target.value };
                                    updateNodeConfig(selectedNode.id, { windows: next });
                                  }}
                                >
                                  {["ROW_NUMBER", "RANK", "DENSE_RANK", "LAG", "LEAD", "SUM", "AVG", "MIN", "MAX", "COUNT"].map((f) => (
                                    <option key={f} value={f}>{f}</option>
                                  ))}
                                </Select>
                              </div>
                              <div className="grid grid-cols-3 gap-1.5">
                                <Input
                                  className="font-mono"
                                  placeholder="field"
                                  value={wx.field || ""}
                                  onChange={(e) => {
                                    const next: PipelineWindowExpr[] = [...(selectedNode.config.windows ?? [])];
                                    next[i] = { ...wx, field: e.target.value };
                                    updateNodeConfig(selectedNode.id, { windows: next });
                                  }}
                                />
                                <Input
                                  type="number"
                                  className="font-mono"
                                  placeholder={t("pipelineAdvancedOps.framePrecedingLabel")}
                                  value={wx.framePreceding ?? ""}
                                  onChange={(e) => {
                                    const next: PipelineWindowExpr[] = [...(selectedNode.config.windows ?? [])];
                                    next[i] = { ...wx, framePreceding: e.target.value === "" ? undefined : Number(e.target.value) };
                                    updateNodeConfig(selectedNode.id, { windows: next });
                                  }}
                                />
                                <Input
                                  type="number"
                                  className="font-mono"
                                  placeholder={t("pipelineAdvancedOps.frameFollowingLabel")}
                                  value={wx.frameFollowing ?? ""}
                                  onChange={(e) => {
                                    const next: PipelineWindowExpr[] = [...(selectedNode.config.windows ?? [])];
                                    next[i] = { ...wx, frameFollowing: e.target.value === "" ? undefined : Number(e.target.value) };
                                    updateNodeConfig(selectedNode.id, { windows: next });
                                  }}
                                />
                              </div>
                            </div>
                          ))}
                        </div>
                      )}
                    </div>
                  )}

                  {/* PIVOT / UNPIVOT config */}
                  {(selectedNode.kind === "PIVOT" || selectedNode.kind === "UNPIVOT") && (
                    <div className="flex flex-col gap-2.5" data-testid="pipeline-pivot-inspector">
                      {selectedNode.kind === "PIVOT" ? (
                        <>
                          <div>
                            <FieldLabel>{t("pipelineAdvancedOps.pivotGroupByLabel")}</FieldLabel>
                            <Input
                              className="w-full font-mono"
                              value={(selectedNode.config.pivotGroupBy ?? []).join(", ")}
                              onChange={(e) =>
                                updateNodeConfig(selectedNode.id, {
                                  pivotGroupBy: e.target.value.split(",").map((s) => s.trim()).filter(Boolean),
                                })
                              }
                            />
                          </div>
                          <div className="grid grid-cols-2 gap-2">
                            <div>
                              <FieldLabel>{t("pipelineAdvancedOps.pivotOnFieldLabel")}</FieldLabel>
                              <Input
                                className="w-full font-mono"
                                value={selectedNode.config.pivotOnField || ""}
                                onChange={(e) => updateNodeConfig(selectedNode.id, { pivotOnField: e.target.value })}
                              />
                            </div>
                            <div>
                              <FieldLabel>{t("pipelineAdvancedOps.pivotValueFieldLabel")}</FieldLabel>
                              <Input
                                className="w-full font-mono"
                                value={selectedNode.config.pivotValueField || ""}
                                onChange={(e) => updateNodeConfig(selectedNode.id, { pivotValueField: e.target.value })}
                              />
                            </div>
                          </div>
                          <div className="grid grid-cols-2 gap-2">
                            <div>
                              <FieldLabel>{t("pipelineAdvancedOps.pivotValuesLabel")}</FieldLabel>
                              <Input
                                className="w-full font-mono"
                                value={(selectedNode.config.pivotValues ?? []).join(", ")}
                                onChange={(e) =>
                                  updateNodeConfig(selectedNode.id, {
                                    pivotValues: e.target.value.split(",").map((s) => s.trim()).filter(Boolean),
                                  })
                                }
                              />
                            </div>
                            <div>
                              <FieldLabel>{t("pipelineAdvancedOps.pivotAggLabel")}</FieldLabel>
                              <Select
                                className="w-full"
                                value={selectedNode.config.pivotAgg || "SUM"}
                                onChange={(e) => updateNodeConfig(selectedNode.id, { pivotAgg: e.target.value })}
                              >
                                {["SUM", "AVG", "MIN", "MAX", "COUNT", "FIRST"].map((a) => (
                                  <option key={a} value={a}>{a}</option>
                                ))}
                              </Select>
                            </div>
                          </div>
                        </>
                      ) : (
                        <>
                          <div>
                            <FieldLabel>{t("pipelineAdvancedOps.unpivotKeepLabel")}</FieldLabel>
                            <Input
                              className="w-full font-mono"
                              value={(selectedNode.config.unpivotKeepColumns ?? []).join(", ")}
                              onChange={(e) =>
                                updateNodeConfig(selectedNode.id, {
                                  unpivotKeepColumns: e.target.value.split(",").map((s) => s.trim()).filter(Boolean),
                                })
                              }
                            />
                          </div>
                          <div>
                            <FieldLabel>{t("pipelineAdvancedOps.unpivotValueColsLabel")}</FieldLabel>
                            <Input
                              className="w-full font-mono"
                              value={(selectedNode.config.unpivotValueColumns ?? []).join(", ")}
                              onChange={(e) =>
                                updateNodeConfig(selectedNode.id, {
                                  unpivotValueColumns: e.target.value.split(",").map((s) => s.trim()).filter(Boolean),
                                })
                              }
                            />
                          </div>
                          <div className="grid grid-cols-2 gap-2">
                            <div>
                              <FieldLabel>{t("pipelineAdvancedOps.unpivotNameColLabel")}</FieldLabel>
                              <Input
                                className="w-full font-mono"
                                value={selectedNode.config.unpivotNameColumn || "metric_name"}
                                onChange={(e) => updateNodeConfig(selectedNode.id, { unpivotNameColumn: e.target.value })}
                              />
                            </div>
                            <div>
                              <FieldLabel>{t("pipelineAdvancedOps.unpivotValueColLabel")}</FieldLabel>
                              <Input
                                className="w-full font-mono"
                                value={selectedNode.config.unpivotValueColumn || "metric_value"}
                                onChange={(e) => updateNodeConfig(selectedNode.id, { unpivotValueColumn: e.target.value })}
                              />
                            </div>
                          </div>
                        </>
                      )}
                    </div>
                  )}

                  {/* EXPECTATIONS config */}
                  {selectedNode.kind === "EXPECTATIONS" && (
                    <div className="flex flex-col gap-2">
                      <div className="flex items-center justify-between">
                        <FieldLabel>{isEn ? "Data Quality Expectations" : "数据质量门禁规则"}</FieldLabel>
                        <Button
                          size="xs"
                          icon={<Plus size={11} />}
                          onClick={() =>
                            updateNodeConfig(selectedNode.id, {
                              rules: [
                                ...(selectedNode.config.rules ?? []),
                                {
                                  name: `rule_${(selectedNode.config.rules?.length ?? 0) + 1}`,
                                  kind: "NOT_NULL",
                                  field: objectTypes[0]?.primaryKey || "id",
                                  severity: "QUARANTINE",
                                },
                              ],
                            })
                          }
                        >
                          {isEn ? "Add Rule" : "新增规则"}
                        </Button>
                      </div>
                      {(selectedNode.config.rules ?? []).map((r, i) => (
                        <div
                          key={`${r.name}-${i}`}
                          className="rounded-lg border p-2 flex flex-col gap-1.5"
                          style={{ borderColor: "var(--border-subtle)", background: "var(--bg-subtle)" }}
                        >
                          <div className="flex items-center justify-between gap-1.5">
                            <Input
                              className="h-7 text-[11.5px] font-mono"
                              value={r.name}
                              onChange={(e) => {
                                const next = [...(selectedNode.config.rules ?? [])];
                                next[i] = { ...r, name: e.target.value };
                                updateNodeConfig(selectedNode.id, { rules: next });
                              }}
                            />
                            <Select
                              className="h-7 text-[11px] w-32"
                              value={r.severity}
                              onChange={(e) => {
                                const next = [...(selectedNode.config.rules ?? [])];
                                next[i] = { ...r, severity: e.target.value as PipelineQualitySeverity };
                                updateNodeConfig(selectedNode.id, { rules: next });
                              }}
                            >
                              <option value="WARN">{isEn ? "WARN" : "告警"}</option>
                              <option value="QUARANTINE">{isEn ? "QUARANTINE" : "隔离"}</option>
                              <option value="FAIL">{isEn ? "FAIL (Block)" : "阻断"}</option>
                            </Select>
                            <Button
                              size="xs"
                              variant="ghost"
                              icon={<Trash2 size={11} />}
                              onClick={() =>
                                updateNodeConfig(selectedNode.id, {
                                  rules: (selectedNode.config.rules ?? []).filter((_, idx) => idx !== i),
                                })
                              }
                            />
                          </div>
                          <div className="grid grid-cols-2 gap-1.5">
                            <Select
                              className="h-7 text-[11px]"
                              value={r.kind}
                              onChange={(e) => {
                                const next = [...(selectedNode.config.rules ?? [])];
                                next[i] = { ...r, kind: e.target.value as PipelineRuleKind };
                                updateNodeConfig(selectedNode.id, { rules: next });
                              }}
                            >
                              {["NOT_NULL", "UNIQUE", "RANGE", "REGEX", "ENUM", "REF_INTEGRITY"].map((rk) => (
                                <option key={rk} value={rk}>{fmtRuleKind(rk)}</option>
                              ))}
                            </Select>
                            <Input
                              className="h-7 text-[11.5px] font-mono"
                              placeholder="field"
                              value={r.field}
                              onChange={(e) => {
                                const next = [...(selectedNode.config.rules ?? [])];
                                next[i] = { ...r, field: e.target.value };
                                updateNodeConfig(selectedNode.id, { rules: next });
                              }}
                            />
                          </div>
                          {r.kind === "RANGE" && (
                            <div className="grid grid-cols-2 gap-1.5">
                              <Input
                                className="h-7 text-[11.5px]"
                                type="number"
                                placeholder="min"
                                value={r.min ?? ""}
                                onChange={(e) => {
                                  const next = [...(selectedNode.config.rules ?? [])];
                                  next[i] = { ...r, min: e.target.value === "" ? undefined : Number(e.target.value) };
                                  updateNodeConfig(selectedNode.id, { rules: next });
                                }}
                              />
                              <Input
                                className="h-7 text-[11.5px]"
                                type="number"
                                placeholder="max"
                                value={r.max ?? ""}
                                onChange={(e) => {
                                  const next = [...(selectedNode.config.rules ?? [])];
                                  next[i] = { ...r, max: e.target.value === "" ? undefined : Number(e.target.value) };
                                  updateNodeConfig(selectedNode.id, { rules: next });
                                }}
                              />
                            </div>
                          )}
                          {r.kind === "REGEX" && (
                            <Input
                              className="h-7 text-[11.5px] font-mono"
                              placeholder="regex pattern e.g. ^WO-"
                              value={r.pattern || ""}
                              onChange={(e) => {
                                const next = [...(selectedNode.config.rules ?? [])];
                                next[i] = { ...r, pattern: e.target.value };
                                updateNodeConfig(selectedNode.id, { rules: next });
                              }}
                            />
                          )}
                          {r.kind === "ENUM" && (
                            <Input
                              className="h-7 text-[11.5px]"
                              placeholder="comma values e.g. OPEN,DONE"
                              value={(r.allowedValues ?? []).join(",")}
                              onChange={(e) => {
                                const next = [...(selectedNode.config.rules ?? [])];
                                next[i] = { ...r, allowedValues: e.target.value.split(",").map((s) => s.trim()).filter(Boolean) };
                                updateNodeConfig(selectedNode.id, { rules: next });
                              }}
                            />
                          )}
                          {r.kind === "REF_INTEGRITY" && (
                            <Select
                              className="h-7 text-[11px]"
                              value={r.refObjectType || ""}
                              onChange={(e) => {
                                const next = [...(selectedNode.config.rules ?? [])];
                                next[i] = { ...r, refObjectType: e.target.value };
                                updateNodeConfig(selectedNode.id, { rules: next });
                              }}
                            >
                              <option value="">-- refObjectType --</option>
                              {objectTypes.map((ot) => (
                                <option key={ot.apiName} value={ot.apiName}>{ot.apiName}</option>
                              ))}
                            </Select>
                          )}
                        </div>
                      ))}
                    </div>
                  )}

                  {/* SQL node config */}
                  {selectedNode.kind === "SQL" && (
                    <div className="flex flex-col gap-2.5">
                      <Callout tone="info">
                        <div className="text-[11.5px]">
                          {isEn
                            ? "Executes read-only DuckDB SQL with enable_external_access=false. Reference upstream nodes directly as views:"
                            : "在禁止外部访问的安全沙箱内执行只读 SQL，可直接以表名引用上游节点："}
                          <div className="flex flex-wrap gap-1 mt-1">
                            {upstreamForSelected.length > 0 ? (
                              upstreamForSelected.map((u) => (
                                <Badge key={u} tone="blue" mono>{u}</Badge>
                              ))
                            ) : (
                              <span style={{ color: "var(--text-muted)" }}>{isEn ? "(connect an upstream node)" : "（请先从上游节点连线）"}</span>
                            )}
                          </div>
                        </div>
                      </Callout>
                      <div>
                        <FieldLabel>{isEn ? "DuckDB Read-Only SQL (SELECT / WITH)" : "只读 SQL 查询（仅限 SELECT / WITH）"}</FieldLabel>
                        <Textarea
                          rows={8}
                          className="w-full font-mono text-[11.5px]"
                          value={selectedNode.config.sql || ""}
                          onChange={(e) => updateNodeConfig(selectedNode.id, { sql: e.target.value })}
                          placeholder="SELECT * FROM src_node WHERE cost > 0"
                          data-testid="pipeline-sql-editor"
                        />
                      </div>
                    </div>
                  )}

                  {/* PYTHON / TRANSFORM polyglot container node config */}
                  {(selectedNode.kind === "PYTHON" || selectedNode.kind === "TRANSFORM") && (
                    <div className="flex flex-col gap-2.5" data-testid="pipeline-transform-inspector">
                      <div>
                        <FieldLabel>{t("pipelineAdvancedOps.transformRuntimeLabel")}</FieldLabel>
                        <Select
                          className="w-full font-mono"
                          value={selectedNode.config.runtimeName || ""}
                          onChange={(e) => updateNodeConfig(selectedNode.id, { runtimeName: e.target.value })}
                        >
                          <option value="">-- {isEn ? "Select runtime or type below" : "选择运行时"} --</option>
                          {runtimes.map((rt) => (
                            <option key={rt.runtimeName} value={rt.runtimeName}>
                              {rt.runtimeName} ({rt.baseUrl})
                            </option>
                          ))}
                          {selectedNode.config.runtimeName &&
                            !runtimes.some((r) => r.runtimeName === selectedNode.config.runtimeName) && (
                              <option value={selectedNode.config.runtimeName}>{selectedNode.config.runtimeName}</option>
                            )}
                        </Select>
                      </div>
                      <div>
                        <FieldLabel>{isEn ? "@transform Function Ref" : "转换函数标识"}</FieldLabel>
                        <Input
                          className="w-full font-mono"
                          value={selectedNode.config.functionRef || ""}
                          onChange={(e) => updateNodeConfig(selectedNode.id, { functionRef: e.target.value })}
                          placeholder="enrichWorkOrderCost"
                        />
                      </div>
                      <div className="space-y-1.5 rounded-lg border p-2" style={{ borderColor: "var(--border-subtle)", background: "var(--bg-subtle)" }} data-testid="pipeline-transform-input-aliases">
                        <FieldLabel>{t("pipelineAdvancedOps.inputAliasesLabel")}</FieldLabel>
                        {upstreamForSelected.length === 0 ? (
                          <div className="text-[11px]" style={{ color: "var(--text-muted)" }}>
                            {t("pipelineAdvancedOps.inputAliasesEmpty")}
                          </div>
                        ) : (
                          upstreamForSelected.map((upId) => (
                            <div key={upId} className="grid grid-cols-2 gap-1.5 items-center">
                              <Badge tone="blue" mono className="justify-center truncate">
                                {upId}
                              </Badge>
                              <Input
                                className="h-7 text-[11.5px] font-mono w-full"
                                value={selectedNode.config.inputAliases?.[upId] ?? ""}
                                placeholder={upId.toLowerCase()}
                                onChange={(e) => {
                                  const next = { ...(selectedNode.config.inputAliases ?? {}) };
                                  if (e.target.value.trim()) {
                                    next[upId] = e.target.value.trim();
                                  } else {
                                    delete next[upId];
                                  }
                                  updateNodeConfig(selectedNode.id, { inputAliases: next });
                                }}
                                data-testid={`pipeline-transform-alias-${upId}`}
                              />
                            </div>
                          ))
                        )}
                      </div>
                      <div className="grid grid-cols-2 gap-2">
                        <div>
                          <FieldLabel>{isEn ? "Data Exchange Mode" : "数据交换协议"}</FieldLabel>
                          <Select
                            className="w-full"
                            value={selectedNode.config.transferMode || "AUTO"}
                            onChange={(e) => updateNodeConfig(selectedNode.id, { transferMode: e.target.value })}
                          >
                            <option value="AUTO">{isEn ? "AUTO (JSON <10k / Parquet ≥10k)" : "自动切换（<1万行 JSON / ≥1万行 Parquet）"}</option>
                            <option value="JSON_BATCH">{isEn ? "JSON_BATCH (Chunked HTTP JSON)" : "分块 JSON 传输"}</option>
                            <option value="S3_PARQUET">{isEn ? "S3_PARQUET (Presigned S3 Parquet)" : "对象存储 Parquet 预签名直传"}</option>
                          </Select>
                        </div>
                        <div>
                          <FieldLabel>{isEn ? "Batch Size" : "单批行数"}</FieldLabel>
                          <Input
                            className="w-full font-mono"
                            type="number"
                            value={selectedNode.config.batchSize || 5000}
                            onChange={(e) => updateNodeConfig(selectedNode.id, { batchSize: Number(e.target.value) || 5000 })}
                          />
                        </div>
                      </div>
                      <div>
                        <FieldLabel>{isEn ? "Transform Params (JSON)" : "透传参数 (JSON)"}</FieldLabel>
                        <Textarea
                          rows={4}
                          className="w-full font-mono text-[11px]"
                          value={JSON.stringify(selectedNode.config.params ?? {}, null, 2)}
                          onChange={(e) => {
                            try {
                              const parsed = JSON.parse(e.target.value);
                              if (parsed && typeof parsed === "object" && !Array.isArray(parsed)) {
                                updateNodeConfig(selectedNode.id, { params: parsed });
                              }
                            } catch {
                              // ignore transient invalid JSON while typing
                            }
                          }}
                        />
                      </div>
                    </div>
                  )}

                  {/* AIP_LOGIC read-only LLM batch transform node config */}
                  {selectedNode.kind === "AIP_LOGIC" && (() => {
                    const boundFn = llmFunctions.find((f) => f.apiName === selectedNode.config.logicFunction);
                    const paramNames = boundFn?.paramOrder ?? Object.keys(boundFn?.parameters ?? {});
                    const outputEntries = Object.entries(selectedNode.config.outputColumns ?? {});
                    return (
                      <div className="flex flex-col gap-2.5" data-testid="pipeline-aip-logic-inspector">
                        <Callout tone="info">
                          <div className="text-[11px]">{t("pipelineAi.governanceHint")}</div>
                        </Callout>

                        <div>
                          <FieldLabel>{t("pipelineAi.functionLabel")}</FieldLabel>
                          {llmFunctions.length === 0 ? (
                            <div className="text-[11.5px] rounded-md border p-2" style={{ borderColor: "var(--border-subtle)", color: "var(--text-muted)" }}>
                              {t("pipelineAi.noFunctionsHint")}
                            </div>
                          ) : (
                            <Select
                              className="w-full font-mono"
                              value={selectedNode.config.logicFunction || ""}
                              onChange={(e) => {
                                const defaults = buildDefaultAIPLogicConfig(e.target.value);
                                updateNodeConfig(selectedNode.id, {
                                  logicFunction: defaults.logicFunction,
                                  inputMapping: defaults.inputMapping,
                                  outputColumns: defaults.outputColumns,
                                });
                              }}
                              data-testid="pipeline-aip-logic-fn-select"
                            >
                              <option value="">-- {t("pipelineAi.functionPlaceholder")} --</option>
                              {llmFunctions.map((fn) => (
                                <option key={fn.apiName} value={fn.apiName}>
                                  {fn.apiName}
                                </option>
                              ))}
                            </Select>
                          )}
                        </div>

                        {paramNames.length > 0 && (
                          <div className="space-y-1.5">
                            <FieldLabel>{t("pipelineAi.inputMappingLabel")}</FieldLabel>
                            {paramNames.map((pn) => (
                              <div key={pn} className="grid grid-cols-2 gap-1.5 items-center">
                                <Badge tone="blue" mono className="justify-center">
                                  {pn}
                                </Badge>
                                <Input
                                  className="h-7 text-[11.5px] font-mono w-full"
                                  value={selectedNode.config.inputMapping?.[pn] ?? ""}
                                  placeholder={t("pipelineAi.inputColPlaceholder")}
                                  onChange={(e) => {
                                    const next = { ...(selectedNode.config.inputMapping ?? {}) };
                                    if (e.target.value.trim()) {
                                      next[pn] = e.target.value.trim();
                                    } else {
                                      delete next[pn];
                                    }
                                    updateNodeConfig(selectedNode.id, { inputMapping: next });
                                  }}
                                />
                              </div>
                            ))}
                          </div>
                        )}

                        <div className="space-y-1.5">
                          <div className="flex items-center justify-between gap-2">
                            <FieldLabel>{t("pipelineAi.outputColumnsLabel")}</FieldLabel>
                            <Button
                              size="xs"
                              icon={<Plus size={11} />}
                              onClick={() => {
                                const next = { ...(selectedNode.config.outputColumns ?? {}) };
                                const idx = Object.keys(next).length + 1;
                                next[`field_${idx}`] = `ai_col_${idx}`;
                                updateNodeConfig(selectedNode.id, { outputColumns: next });
                              }}
                            >
                              {t("pipelineAi.addOutputColBtn")}
                            </Button>
                          </div>
                          {outputEntries.map(([jsonField, colName], idx) => (
                            <div key={`${jsonField}-${idx}`} className="flex items-center gap-1.5">
                              <Input
                                className="h-7 text-[11.5px] font-mono flex-1"
                                value={jsonField}
                                placeholder={t("pipelineAi.outputFieldPlaceholder")}
                                onChange={(e) => {
                                  const next: Record<string, string> = {};
                                  for (const [k, v] of outputEntries) {
                                    next[k === jsonField ? e.target.value : k] = v;
                                  }
                                  updateNodeConfig(selectedNode.id, { outputColumns: next });
                                }}
                              />
                              <span className="text-[11px]" style={{ color: "var(--text-muted)" }}>→</span>
                              <Input
                                className="h-7 text-[11.5px] font-mono flex-1"
                                value={colName}
                                placeholder={t("pipelineAi.outputColPlaceholder")}
                                onChange={(e) => {
                                  const next = { ...(selectedNode.config.outputColumns ?? {}) };
                                  next[jsonField] = e.target.value;
                                  updateNodeConfig(selectedNode.id, { outputColumns: next });
                                }}
                              />
                              <Button
                                size="xs"
                                variant="danger"
                                icon={<Trash2 size={11} />}
                                onClick={() => {
                                  const next = { ...(selectedNode.config.outputColumns ?? {}) };
                                  delete next[jsonField];
                                  updateNodeConfig(selectedNode.id, { outputColumns: next });
                                }}
                              />
                            </div>
                          ))}
                        </div>

                        <div className="grid grid-cols-2 gap-2">
                          <div>
                            <FieldLabel>{t("pipelineAi.maxRowsLabel")}</FieldLabel>
                            <Input
                              className="w-full font-mono"
                              type="number"
                              min={1}
                              max={5000}
                              value={selectedNode.config.maxRows ?? 5000}
                              onChange={(e) =>
                                updateNodeConfig(selectedNode.id, {
                                  maxRows: Math.max(1, Math.min(5000, Number(e.target.value) || 5000)),
                                })
                              }
                              data-testid="pipeline-aip-logic-max-rows"
                            />
                          </div>
                          <div>
                            <FieldLabel>{t("pipelineAi.concurrencyLabel")}</FieldLabel>
                            <Input
                              className="w-full font-mono"
                              type="number"
                              min={1}
                              max={16}
                              value={selectedNode.config.concurrency ?? 4}
                              onChange={(e) =>
                                updateNodeConfig(selectedNode.id, {
                                  concurrency: Math.max(1, Math.min(16, Number(e.target.value) || 4)),
                                })
                              }
                              data-testid="pipeline-aip-logic-concurrency"
                            />
                          </div>
                        </div>

                        <div>
                          <FieldLabel>{t("pipelineAi.onErrorLabel")}</FieldLabel>
                          <Select
                            className="w-full"
                            value={selectedNode.config.onError || "FAIL"}
                            onChange={(e) => updateNodeConfig(selectedNode.id, { onError: e.target.value })}
                            data-testid="pipeline-aip-logic-onerror"
                          >
                            <option value="FAIL">{t("pipelineAi.onErrorFail")}</option>
                            <option value="QUARANTINE">{t("pipelineAi.onErrorQuarantine")}</option>
                          </Select>
                        </div>

                        <div>
                          <FieldLabel>{t("pipelineAi.providerModeLabel")}</FieldLabel>
                          <Select
                            className="w-full"
                            value={selectedNode.config.providerMode || "live"}
                            onChange={(e) => updateNodeConfig(selectedNode.id, { providerMode: e.target.value })}
                            data-testid="pipeline-aip-logic-provider-mode"
                          >
                            <option value="live">{t("pipelineAi.modeLive")}</option>
                            <option value="replay">{t("pipelineAi.modeReplay")}</option>
                          </Select>
                        </div>
                      </div>
                    );
                  })()}

                  {/* OUTPUT config */}
                  {selectedNode.kind === "OUTPUT" && (
                    <div className="flex flex-col gap-2">
                      <div>
                        <FieldLabel>{isEn ? "Output Target Kind" : "输出目标类型"}</FieldLabel>
                        <Select
                          className="w-full"
                          value={
                            selectedNode.config.targetKind ||
                            (selectedNode.config.datasetName && !selectedNode.config.targetObjectType
                              ? "ICEBERG_DATASET"
                              : "OBJECT_TYPE")
                          }
                          onChange={(e) => updateNodeConfig(selectedNode.id, { targetKind: e.target.value })}
                        >
                          <option value="OBJECT_TYPE">{isEn ? "OBJECT_TYPE (Materialize to Ontology Objects)" : "物化到本体对象表"}</option>
                          <option value="ICEBERG_DATASET">{isEn ? "ICEBERG_DATASET (Commit to Apache Iceberg Dataset)" : "提交至版本化数据集（Iceberg）"}</option>
                        </Select>
                      </div>
                      {(selectedNode.config.targetKind ||
                        (selectedNode.config.datasetName && !selectedNode.config.targetObjectType
                          ? "ICEBERG_DATASET"
                          : "OBJECT_TYPE")) === "ICEBERG_DATASET" ? (
                        <>
                          <div>
                            <FieldLabel>{isEn ? "Dataset Name (lowercase_snake)" : "目标数据集标识"}</FieldLabel>
                            <Input
                              className="w-full font-mono"
                              value={selectedNode.config.datasetName || ""}
                              onChange={(e) => updateNodeConfig(selectedNode.id, { datasetName: e.target.value })}
                              placeholder="work_order_metrics"
                            />
                          </div>
                          <div className="grid grid-cols-2 gap-2">
                            <div>
                              <FieldLabel>{isEn ? "Target Branch" : "写入分支"}</FieldLabel>
                              <Input
                                className="w-full font-mono"
                                value={selectedNode.config.datasetBranch || "main"}
                                onChange={(e) => updateNodeConfig(selectedNode.id, { datasetBranch: e.target.value })}
                              />
                            </div>
                            <div>
                              <FieldLabel>{isEn ? "Write Mode" : "提交模式"}</FieldLabel>
                              <Select
                                className="w-full"
                                value={selectedNode.config.datasetWriteMode || "APPEND"}
                                onChange={(e) => updateNodeConfig(selectedNode.id, { datasetWriteMode: e.target.value })}
                                data-testid="pipeline-iceberg-write-mode"
                              >
                                <option value="APPEND">{isEn ? "APPEND (Append snapshot)" : "追加快照"}</option>
                                <option value="OVERWRITE">{isEn ? "OVERWRITE (Atomic overwrite)" : "原子覆写"}</option>
                                <option value="MERGE">{t("lakehouseDagDriftBacktest.icebergModeMerge")}</option>
                                <option value="SCD_TYPE_2">{t("lakehouseDagDriftBacktest.icebergModeScd2")}</option>
                              </Select>
                            </div>
                          </div>
                          {selectedNode.config.datasetWriteMode === "MERGE" && (
                            <div className="space-y-2 rounded border p-2" style={{ borderColor: "var(--border-subtle)", background: "var(--bg-surface-muted)" }}>
                              <div>
                                <FieldLabel>{t("lakehouseDagDriftBacktest.mergeKeysLabel")}</FieldLabel>
                                <Input
                                  className="w-full font-mono"
                                  value={(selectedNode.config.mergeKeys ?? []).join(", ")}
                                  onChange={(e) =>
                                    updateNodeConfig(selectedNode.id, {
                                      mergeKeys: e.target.value.split(",").map((s) => s.trim()).filter(Boolean),
                                    })
                                  }
                                  placeholder={t("lakehouseDagDriftBacktest.mergeKeysPlaceholder")}
                                  data-testid="pipeline-iceberg-merge-keys"
                                />
                              </div>
                              <div>
                                <FieldLabel>{t("lakehouseDagDriftBacktest.deleteWhenLabel")}</FieldLabel>
                                <Input
                                  className="w-full font-mono"
                                  value={selectedNode.config.deleteWhen || ""}
                                  onChange={(e) => updateNodeConfig(selectedNode.id, { deleteWhen: e.target.value })}
                                  placeholder={t("lakehouseDagDriftBacktest.deleteWhenPlaceholder")}
                                  data-testid="pipeline-iceberg-delete-when"
                                />
                              </div>
                              <label className="flex items-center gap-1.5 text-[11.5px] cursor-pointer pt-0.5">
                                <input
                                  type="checkbox"
                                  checked={Boolean(selectedNode.config.partialUpdate)}
                                  onChange={(e) => updateNodeConfig(selectedNode.id, { partialUpdate: e.target.checked })}
                                  data-testid="pipeline-iceberg-partial-update"
                                />
                                <span>{t("pipelineAdvancedOps.partialUpdateLabel")}</span>
                              </label>
                            </div>
                          )}
                          {selectedNode.config.datasetWriteMode === "SCD_TYPE_2" && (
                            <div className="space-y-2 rounded border p-2" style={{ borderColor: "var(--border-subtle)", background: "var(--bg-surface-muted)" }}>
                              <div>
                                <FieldLabel>{t("lakehouseDagDriftBacktest.businessKeysLabel")}</FieldLabel>
                                <Input
                                  className="w-full font-mono"
                                  value={(selectedNode.config.businessKeys ?? []).join(", ")}
                                  onChange={(e) =>
                                    updateNodeConfig(selectedNode.id, {
                                      businessKeys: e.target.value.split(",").map((s) => s.trim()).filter(Boolean),
                                    })
                                  }
                                  placeholder={t("lakehouseDagDriftBacktest.businessKeysPlaceholder")}
                                  data-testid="pipeline-iceberg-business-keys"
                                />
                              </div>
                              <div>
                                <FieldLabel>{t("lakehouseDagDriftBacktest.orderByColumnLabel")}</FieldLabel>
                                <Input
                                  className="w-full font-mono"
                                  value={selectedNode.config.orderByColumn || ""}
                                  onChange={(e) => updateNodeConfig(selectedNode.id, { orderByColumn: e.target.value })}
                                  placeholder={t("lakehouseDagDriftBacktest.orderByColumnPlaceholder")}
                                  data-testid="pipeline-iceberg-order-by"
                                />
                              </div>
                              <label className="flex items-center gap-1.5 text-[11.5px] cursor-pointer pt-0.5">
                                <input
                                  type="checkbox"
                                  checked={Boolean(selectedNode.config.closeDeletedRows)}
                                  onChange={(e) => updateNodeConfig(selectedNode.id, { closeDeletedRows: e.target.checked })}
                                  data-testid="pipeline-iceberg-close-deleted"
                                />
                                <span>{t("pipelineAdvancedOps.closeDeletedRowsLabel")}</span>
                              </label>
                            </div>
                          )}
                          <div>
                            <FieldLabel>{isEn ? "Schema Evolution Policy" : "表结构演化策略"}</FieldLabel>
                            <Select
                              className="w-full"
                              value={selectedNode.config.schemaEvolution || "STRICT"}
                              onChange={(e) => updateNodeConfig(selectedNode.id, { schemaEvolution: e.target.value })}
                            >
                              <option value="STRICT">{isEn ? "STRICT (Reject drift)" : "严格校验"}</option>
                              <option value="ADD_COLUMNS">{isEn ? "ADD_COLUMNS (Auto-add nullable columns)" : "自动加列（允许新增可空列）"}</option>
                            </Select>
                          </div>
                          <div>
                            <FieldLabel>{isEn ? "Dataset Markings (comma-separated)" : "数据集密级标记"}</FieldLabel>
                            <Input
                              className="w-full font-mono"
                              value={(selectedNode.config.datasetMarkings ?? []).join(", ")}
                              onChange={(e) =>
                                updateNodeConfig(selectedNode.id, {
                                  datasetMarkings: e.target.value.split(",").map((s) => s.trim()).filter(Boolean),
                                })
                              }
                              placeholder="COMPARTMENT:FINANCE"
                            />
                          </div>
                        </>
                      ) : (
                        <>
                          <div>
                            <FieldLabel>{isEn ? "Target ObjectType" : "目标落库对象类型"}</FieldLabel>
                            <Select
                              className="w-full"
                              value={selectedNode.config.targetObjectType || ""}
                              onChange={(e) => {
                                const otName = e.target.value;
                                const pk = ontology.objectTypes?.[otName]?.primaryKey || "id";
                                updateNodeConfig(selectedNode.id, { targetObjectType: otName, pkField: pk });
                                setActiveDef((p) => {
                                  const firstObjOut = p.nodes.find((n) => n.kind === "OUTPUT" && (n.config.targetKind || "OBJECT_TYPE") !== "ICEBERG_DATASET");
                                  if (!p.targetObjectType || firstObjOut?.id === selectedNode.id) {
                                    return { ...p, targetObjectType: otName };
                                  }
                                  return p;
                                });
                              }}
                            >
                              <option value="">({isEn ? "Preview Only" : "仅只读分析"})</option>
                              {objectTypes.map((ot) => (
                                <option key={ot.apiName} value={ot.apiName}>{ot.apiName}</option>
                              ))}
                            </Select>
                          </div>
                          <div>
                            <FieldLabel>{isEn ? "Primary Key Field" : "主键字段"}</FieldLabel>
                            <Input
                              className="w-full font-mono"
                              value={selectedNode.config.pkField || ""}
                              onChange={(e) => updateNodeConfig(selectedNode.id, { pkField: e.target.value })}
                            />
                          </div>
                        </>
                      )}
                    </div>
                  )}
                </>
              )}
            </CardBody>
          </Card>
        </div>
      </div>

      {/* Bottom 4-Tab Workbench: Data Preview & CTE SQL | Quality Report | Quarantine Replay | Run History */}
      <Card>
        <div
          className="px-4 py-3 border-b flex flex-wrap items-center justify-between gap-2"
          style={{ borderColor: "var(--border-subtle)" }}
        >
          <SegmentedControl
            value={bottomTab}
            onChange={(v) => setBottomTab(v as "preview" | "quality" | "quarantine" | "runs")}
            options={[
              { value: "preview", label: isEn ? `Data Preview (${preview?.previewRows.length ?? 0})` : `数据预览 (${preview?.previewRows.length ?? 0})` },
              { value: "quality", label: isEn ? "Quality Report" : "质量门禁报告" },
              { value: "quarantine", label: `${isEn ? "Quarantine Queue" : "脏数据隔离队列"} (${quarantineForbidden ? "—" : openQuarantineCount})` },
              { value: "runs", label: isEn ? `Run History (${runs.length})` : `运行与水位历史 (${runs.length})` },
            ]}
          />
          {preview?.compiledSql && (
            <Button size="xs" icon={<Code2 size={12} />} onClick={() => setShowSQL((v) => !v)}>
              {showSQL ? (isEn ? "Hide SQL" : "收起编译 SQL") : (isEn ? "Inspect SQL" : "查看编译 SQL")}
            </Button>
          )}
        </div>
        <CardBody className="flex flex-col gap-3">
          {showSQL && preview?.compiledSql && (
            <pre
              className="rounded-lg border p-3 text-[11px] font-mono overflow-auto max-h-56"
              style={{ borderColor: "var(--border-subtle)", background: "var(--bg-subtle)" }}
              data-testid="pipeline-compiled-sql"
            >
              {preview.compiledSql}
            </pre>
          )}

          {bottomTab === "preview" && (() => {
            const outPreviewKeys = Object.keys(preview?.outputPreviews ?? {});
            const activeBranchId =
              selectedPreviewOutputId && preview?.outputPreviews?.[selectedPreviewOutputId]
                ? selectedPreviewOutputId
                : outPreviewKeys[0] || "";
            const activeRows =
              activeBranchId && preview?.outputPreviews?.[activeBranchId]
                ? preview.outputPreviews[activeBranchId]
                : (preview?.previewRows ?? []);
            const activeCols =
              activeBranchId && activeRows.length > 0
                ? Object.keys(activeRows[0])
                : (preview?.columns ?? []);
            return (
              <>
                {!preview ? (
                  <EmptyState
                    icon={<Eye size={24} />}
                    title={isEn ? "Run a Read-Only Preview to inspect output rows" : "点击「只读试运行预览」实时查看管道输出与编译 SQL"}
                    description={isEn ? "Executes inside an isolated read-only sandbox without modifying target datasets or ontology objects." : "在独立沙箱中只读执行管道逻辑，不会修改目标数据集或业务对象表。"}
                  />
                ) : (
                  <div className="flex flex-col gap-2">
                    {outPreviewKeys.length > 0 && (
                      <div className="flex flex-wrap items-center gap-1.5" data-testid="pipeline-preview-output-selector">
                        <span className="text-[11.5px] font-medium" style={{ color: "var(--text-muted)" }}>
                          {t("pipelineAdvancedOps.outputPreviewLabel")}:
                        </span>
                        {outPreviewKeys.map((oid) => {
                          const nodeLabel = activeDef.nodes.find((n) => n.id === oid)?.label || oid;
                          const isSelected = oid === activeBranchId;
                          return (
                            <Button
                              key={oid}
                              size="xs"
                              variant={isSelected ? "primary" : "ghost"}
                              onClick={() => setSelectedPreviewOutputId(oid)}
                              data-testid={`pipeline-preview-branch-${oid}`}
                            >
                              {nodeLabel} ({preview.outputPreviews?.[oid]?.length ?? 0})
                            </Button>
                          );
                        })}
                      </div>
                    )}
                    <div className="overflow-x-auto border rounded-lg" style={{ borderColor: "var(--border-subtle)" }}>
                      <table className="w-full text-[12px] border-collapse">
                        <thead>
                          <tr style={{ background: "var(--bg-subtle)", color: "var(--text-muted)" }}>
                            {activeCols.map((c) => (
                              <th key={c} className="text-left px-3 py-2 font-mono whitespace-nowrap">{c}</th>
                            ))}
                          </tr>
                        </thead>
                        <tbody>
                          {activeRows.slice(0, 20).map((row, ri) => (
                            <tr key={ri} className="border-t" style={{ borderColor: "var(--border-subtle)" }}>
                              {activeCols.map((c) => (
                                <td key={c} className="px-3 py-1.5 max-w-[180px] truncate whitespace-nowrap">
                                  {row[c] === null || row[c] === undefined ? "—" : typeof row[c] === "object" ? JSON.stringify(row[c]) : String(row[c])}
                                </td>
                              ))}
                            </tr>
                          ))}
                          {activeRows.length === 0 && (
                            <tr>
                              <td colSpan={Math.max(1, activeCols.length)} className="px-3 py-6 text-center" style={{ color: "var(--text-muted)" }}>
                                {isEn ? "0 valid output rows" : "0 条合规输出行"}
                              </td>
                            </tr>
                          )}
                        </tbody>
                      </table>
                    </div>
                  </div>
                )}
              </>
            );
          })()}

          {bottomTab === "quality" && (
            <>
              {!activeQualityReport ? (
                <EmptyState
                  icon={<ShieldCheck size={24} />}
                  title={isEn ? "No quality evaluation yet" : "暂无质量门禁评估结果"}
                  description={isEn ? "Click Preview or Run & Materialize to evaluate Expectations rules." : "点击「只读试运行预览」或「执行并物化入库」即可生成质量门禁评估报告。"}
                />
              ) : (
                <div className="flex flex-col gap-3" data-testid="pipeline-quality-report">
                  <div className="grid grid-cols-2 sm:grid-cols-5 gap-2.5">
                    <div className="rounded-lg border p-2.5" style={{ borderColor: "var(--border-subtle)" }}>
                      <div className="text-[11px]" style={{ color: "var(--text-muted)" }}>{isEn ? "Input Rows" : "输入总行数"}</div>
                      <div className="text-[18px] font-bold font-mono">{activeQualityReport.totalInputRows}</div>
                    </div>
                    <div className="rounded-lg border p-2.5" style={{ borderColor: "var(--border-subtle)" }}>
                      <div className="text-[11px]" style={{ color: "var(--text-muted)" }}>{isEn ? "Valid Rows" : "合规通过"}</div>
                      <div className="text-[18px] font-bold font-mono text-emerald-600">{activeQualityReport.validRows}</div>
                    </div>
                    <div className="rounded-lg border p-2.5" style={{ borderColor: "var(--border-subtle)" }}>
                      <div className="text-[11px]" style={{ color: "var(--text-muted)" }}>{isEn ? "Warnings" : "告警行数"}</div>
                      <div className="text-[18px] font-bold font-mono text-amber-600">{activeQualityReport.warningRows}</div>
                    </div>
                    <div className="rounded-lg border p-2.5" style={{ borderColor: "var(--border-subtle)" }}>
                      <div className="text-[11px]" style={{ color: "var(--text-muted)" }}>{isEn ? "Quarantined" : "隔离行数"}</div>
                      <div className="text-[18px] font-bold font-mono text-orange-600">{activeQualityReport.quarantinedRows}</div>
                    </div>
                    <div className="rounded-lg border p-2.5" style={{ borderColor: "var(--border-subtle)" }}>
                      <div className="text-[11px]" style={{ color: "var(--text-muted)" }}>{isEn ? "Blocking Errors" : "阻断错误"}</div>
                      <div className="text-[18px] font-bold font-mono text-red-600">{activeQualityReport.blockingErrors}</div>
                    </div>
                  </div>
                  <div className="overflow-x-auto border rounded-lg" style={{ borderColor: "var(--border-subtle)" }}>
                    <table className="w-full text-[12px] border-collapse">
                      <thead>
                        <tr style={{ background: "var(--bg-subtle)", color: "var(--text-muted)" }}>
                          <th className="text-left px-3 py-2">{isEn ? "Rule" : "规则名称"}</th>
                          <th className="text-left px-3 py-2">{isEn ? "Kind / Field" : "校验类型 / 字段"}</th>
                          <th className="text-left px-3 py-2">{isEn ? "Severity" : "拦截级别"}</th>
                          <th className="text-left px-3 py-2">{isEn ? "Pass / Fail" : "通过 / 失败"}</th>
                          <th className="text-left px-3 py-2">{isEn ? "Sample Reason" : "失败原因样例"}</th>
                        </tr>
                      </thead>
                      <tbody>
                        {(activeQualityReport.rules ?? []).map((r, i) => (
                          <tr key={`${r.ruleName}-${i}`} className="border-t" style={{ borderColor: "var(--border-subtle)" }}>
                            <td className="px-3 py-2 font-mono font-medium">{r.ruleName}</td>
                            <td className="px-3 py-2 font-mono">{fmtRuleKind(r.kind)} · {r.field}</td>
                            <td className="px-3 py-2">
                              <Badge tone={r.severity === "FAIL" ? "red" : r.severity === "QUARANTINE" ? "amber" : "blue"}>
                                {fmtSeverity(r.severity)}
                              </Badge>
                            </td>
                            <td className="px-3 py-2 font-mono">
                              <span className="text-emerald-600">{r.passedRows}</span> /{" "}
                              <span className={r.failedRows > 0 ? "text-red-600 font-bold" : ""}>{r.failedRows}</span>
                            </td>
                            <td className="px-3 py-2 text-[11.5px]" style={{ color: "var(--text-muted)" }}>
                              {r.sampleReasons?.[0] || "—"}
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

          {bottomTab === "quarantine" && (
            <div className="flex flex-col gap-2" data-testid="pipeline-quarantine-table">
              {quarantineForbidden ? (
                <OwnerOnlyNotice />
              ) : quarantine.length === 0 ? (
                <EmptyState
                  icon={<CheckCircle2 size={24} />}
                  title={isEn ? "Quarantine queue is clean" : "脏数据隔离队列为空"}
                  description={isEn ? "Any row violating a QUARANTINE or FAIL expectation will appear here for online repair and replay." : "当管道运行命中隔离或阻断质量门禁时，脏数据将自动隔离在此支持在线修复与重放。"}
                />
              ) : (
                <div className="overflow-x-auto border rounded-lg" style={{ borderColor: "var(--border-subtle)" }}>
                  <table className="w-full text-[12px] border-collapse">
                    <thead>
                      <tr style={{ background: "var(--bg-subtle)", color: "var(--text-muted)" }}>
                        <th className="text-left px-3 py-2">{isEn ? "PK / Pipeline" : "主键值 / 来源管道"}</th>
                        <th className="text-left px-3 py-2">{isEn ? "Rule & Severity" : "命中规则与级别"}</th>
                        <th className="text-left px-3 py-2">{isEn ? "Failure Reason" : "拦截原因"}</th>
                        <th className="text-left px-3 py-2">{isEn ? "Status" : "处理状态"}</th>
                        <th className="text-right px-3 py-2">{isEn ? "Actions" : "操作"}</th>
                      </tr>
                    </thead>
                    <tbody>
                      {quarantine.map((q) => (
                        <tr key={q.id} className="border-t" style={{ borderColor: "var(--border-subtle)" }}>
                          <td className="px-3 py-2">
                            <div className="font-mono font-semibold">{q.rowPk || q.id}</div>
                            <div className="text-[11px]" style={{ color: "var(--text-muted)" }}>{q.pipelineName} → {q.targetObjectType}</div>
                          </td>
                          <td className="px-3 py-2">
                            <div className="font-mono">{q.ruleName}</div>
                            <Badge tone={q.severity === "FAIL" ? "red" : "amber"}>{fmtSeverity(q.severity)}</Badge>
                          </td>
                          <td className="px-3 py-2 max-w-[300px] text-[11.5px] text-red-600">{q.failureReason}</td>
                          <td className="px-3 py-2">
                            <Badge tone={q.status === "REPLAYED" ? "green" : q.status === "DISCARDED" ? "neutral" : "amber"}>
                              {fmtQuarStatus(q.status)}
                            </Badge>
                          </td>
                          <td className="px-3 py-2 text-right">
                            {q.status === "QUARANTINED" && (
                              <div className="flex justify-end gap-1.5">
                                <Button
                                  size="xs"
                                  variant="primary"
                                  icon={<RotateCcw size={11} />}
                                  onClick={() => {
                                    setRepairRow(q);
                                    setRepairJson(JSON.stringify(q.rowPayload, null, 2));
                                  }}
                                  data-testid={`quarantine-repair-btn-${q.rowPk || q.id}`}
                                >
                                  {isEn ? "Fix & Replay" : "修复并重放"}
                                </Button>
                                <Button
                                  size="xs"
                                  icon={<XCircle size={11} />}
                                  onClick={async () => {
                                    const upd = await discardPipelineQuarantine(session, q.id);
                                    setQuarantine((prev) => prev.map((x) => (x.id === upd.id ? upd : x)));
                                  }}
                                >
                                  {isEn ? "Discard" : "丢弃"}
                                </Button>
                              </div>
                            )}
                          </td>
                        </tr>
                      ))}
                    </tbody>
                  </table>
                </div>
              )}
            </div>
          )}

          {bottomTab === "runs" && (
            <div className="overflow-x-auto border rounded-lg" style={{ borderColor: "var(--border-subtle)" }}>
              <table className="w-full text-[12px] border-collapse">
                <thead>
                  <tr style={{ background: "var(--bg-subtle)", color: "var(--text-muted)" }}>
                    <th className="text-left px-3 py-2">{isEn ? "Run ID" : "运行编号"}</th>
                    <th className="text-left px-3 py-2">{isEn ? "Status" : "执行状态"}</th>
                    <th className="text-left px-3 py-2">{isEn ? "In / Valid / Ins / Upd / Quar" : "输入 / 有效 / 新增 / 更新 / 隔离"}</th>
                    <th className="text-left px-3 py-2">{isEn ? "Watermark" : "增量水位变化"}</th>
                    <th className="text-left px-3 py-2">{isEn ? "Duration / Time" : "耗时与时间"}</th>
                  </tr>
                </thead>
                <tbody>
                  {runs.map((r) => {
                    const branchOutputs = r.outputs && r.outputs.length > 0 ? r.outputs : (runOutputsByRunId[r.id] ?? []);
                    return (
                    <tr key={r.id} className="border-t" style={{ borderColor: "var(--border-subtle)" }}>
                      <td className="px-3 py-2 font-mono">
                        <div>{r.id}</div>
                        {r.icebergCommits && r.icebergCommits.length > 0 && (
                          <div className="flex flex-wrap gap-1 mt-1">
                            {r.icebergCommits.map((c, idx) => (
                              <Badge key={`${c.dataset}-${idx}`} tone="blue" mono>
                                {c.dataset}@{c.branch} #{String(c.snapshotId).slice(-6)}
                              </Badge>
                            ))}
                          </div>
                        )}
                        {branchOutputs.length > 0 ? (
                          <div className="flex flex-col gap-1 mt-1.5" data-testid="pipeline-run-outputs-panel">
                            <div className="text-[10px] font-sans font-semibold" style={{ color: "var(--text-muted)" }}>
                              {t("pipelineAdvancedOps.runOutputsTitle")} ({branchOutputs.length})
                            </div>
                            {branchOutputs.map((bo) => (
                              <div
                                key={`${bo.runId}-${bo.nodeId}`}
                                className="flex flex-wrap items-center gap-1.5 rounded border px-1.5 py-0.5 text-[10.5px]"
                                style={{ borderColor: "var(--border-subtle)", background: "var(--bg-subtle)" }}
                              >
                                <Badge tone={bo.targetKind === "ICEBERG_DATASET" ? "blue" : "green"} mono>
                                  {bo.targetKind === "ICEBERG_DATASET" ? `${bo.targetName}@${bo.datasetBranch || "main"}` : bo.targetName}
                                </Badge>
                                <span style={{ color: "var(--text-muted)" }}>
                                  {bo.writeMode || "-"} · {t("pipelineAdvancedOps.branchOutputRows", { rows: bo.outputRows })}
                                </span>
                                {bo.snapshotId && String(bo.snapshotId) !== "0" && (
                                  <Badge tone="neutral" mono>#{String(bo.snapshotId).slice(-6)}</Badge>
                                )}
                                <Badge tone={bo.status === "SUCCEEDED" ? "green" : "red"}>
                                  {fmtRunStatus(bo.status)}
                                </Badge>
                              </div>
                            ))}
                          </div>
                        ) : (
                          <div className="mt-1">
                            <Button
                              size="xs"
                              variant="ghost"
                              onClick={async () => {
                                try {
                                  const outs = await listPipelineDAGRunOutputs(session, r.id);
                                  setRunOutputsByRunId((prev) => ({ ...prev, [r.id]: outs }));
                                } catch {
                                  // ignore transient fetch errors
                                }
                              }}
                              data-testid={`pipeline-load-run-outputs-${r.id}`}
                            >
                              {t("pipelineAdvancedOps.loadOutputsBtn")}
                            </Button>
                          </div>
                        )}
                      </td>
                      <td className="px-3 py-2">
                        <div className="flex items-center gap-1.5">
                          <Badge tone={r.status === "SUCCEEDED" ? "green" : r.status === "BLOCKED_BY_QUALITY" || r.status === "FAILED" ? "red" : r.status === "RUNNING" || r.status === "QUEUED" ? "blue" : "amber"}>
                            {fmtRunStatus(r.status)}
                          </Badge>
                          {(r.status === "QUEUED" || r.status === "RUNNING") && (
                            <Button size="xs" variant="danger" icon={<Square size={9} />} onClick={() => void handleCancelRun(r.id)}>
                              {isEn ? "Cancel" : "取消"}
                            </Button>
                          )}
                        </div>
                      </td>
                      <td className="px-3 py-2 font-mono">
                        {r.inputRows} / {r.outputRows} / +{r.insertedRows} / ~{r.updatedRows} / Q:{r.quarantinedRows}
                      </td>
                      <td className="px-3 py-2 font-mono text-[11px]">
                        {r.watermarkBefore || "—"} → {r.watermarkAfter || "—"}
                      </td>
                      <td className="px-3 py-2 text-[11px]" style={{ color: "var(--text-muted)" }}>
                        {isEn ? `${r.durationMs} ms` : `${r.durationMs} 毫秒`} · {r.startedAt?.slice(0, 19).replace("T", " ")}
                      </td>
                    </tr>
                    );
                  })}
                  {runs.length === 0 && (
                    <tr>
                      <td colSpan={5} className="px-3 py-6 text-center" style={{ color: "var(--text-muted)" }}>
                        {isEn ? "No execution runs recorded yet." : "暂无管道运行历史。"}
                      </td>
                    </tr>
                  )}
                </tbody>
              </table>
            </div>
          )}
        </CardBody>
      </Card>

      {/* Online Quarantine Row Repair & Replay Modal */}
      <Modal
        open={Boolean(repairRow)}
        onClose={() => setRepairRow(null)}
        title={isEn ? `Repair & Replay Quarantined Row (${repairRow?.rowPk || repairRow?.id})` : `在线修复并重放隔离行（${repairRow?.rowPk || repairRow?.id}）`}
        width={640}
      >
        {repairRow && (
          <div className="flex flex-col gap-3">
            <Callout tone="warning">
              <span className="text-[12px]">{repairRow.failureReason}</span>
            </Callout>
            <div>
              <FieldLabel>{isEn ? "Editable Row Payload (re-validated against all Expectations before write)" : "可编辑行载荷 JSON（提交前将重新执行全量质量门禁校验）"}</FieldLabel>
              <Textarea
                rows={9}
                className="w-full font-mono text-[12px]"
                value={repairJson}
                onChange={(e) => setRepairJson(e.target.value)}
                data-testid="quarantine-repair-textarea"
              />
            </div>
            <div className="flex justify-end gap-2">
              <Button onClick={() => setRepairRow(null)}>{isEn ? "Cancel" : "取消"}</Button>
              <Button
                variant="primary"
                icon={<RotateCcw size={13} />}
                loading={replaying}
                onClick={() => void handleReplayQuarantine()}
                data-testid="quarantine-confirm-replay-btn"
              >
                {isEn ? "Validate & Replay to ObjectStore" : "校验通过并重放入库"}
              </Button>
            </div>
          </div>
        )}
      </Modal>
      </>
      )}
    </div>
  );
}
