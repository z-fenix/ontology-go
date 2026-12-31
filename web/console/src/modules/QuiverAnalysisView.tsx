import {
  Activity,
  BarChart3,
  Bookmark,
  Check,
  Copy,
  Database,
  Download,
  Filter,
  GitBranch,
  Globe2,
  Layers,
  Lock,
  Play,
  Plus,
  Save,
  Share2,
  Sparkles,
  Trash2,
  Users,
} from "lucide-react";
import { useCallback, useEffect, useMemo, useState } from "react";
import { useTranslation } from "react-i18next";
import {
  Area,
  AreaChart,
  Bar,
  BarChart,
  CartesianGrid,
  Legend,
  Line,
  LineChart,
  ResponsiveContainer,
  Tooltip,
  XAxis,
  YAxis,
} from "recharts";
import {
  aggregateObjectSet,
  analyzeProcessFlow,
  correlateTimeSeries,
  createBranch,
  createQuiverBoard,
  deleteQuiverBoard,
  evaluateTimeSeriesFormula,
  getBranchFiles,
  getTimeSeriesPoints,
  listBranches,
  listQuiverBoards,
  listQuiverBoardShares,
  publishBranchFiles,
  replaceQuiverBoardShares,
  rollupTimeSeries,
  searchObjects,
  searchObjectSet,
  updateQuiverBoard,
  type SessionConfig,
} from "../api";
import { GovernedExportModal } from "../components/GovernedExportModal";
import {
  QuiverCorrelateCardView,
  QuiverEventsOverlayPanel,
} from "../components/QuiverCorrelateAndOverlayPanel";
import {
  QuiverDetectedWindowsTable,
  QuiverFleetRollupCardView,
} from "../components/QuiverFleetRollupAndWindowsPanel";
import { FormattedPropertyValue } from "../utils/propertyRender";
import { NL2QueryBar } from "../components/NL2QueryBar";
import { ProcessFlowDiagram } from "../components/ProcessFlowDiagram";
import { SavedObjectSetsDrawer } from "../components/SavedObjectSetsDrawer";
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
} from "../design-system";
import { getCurrentLocale, type AppLocale } from "../i18n";
import { resolveEnumLabel, resolveLabel, translateApiError } from "../i18n/ontology";
import type {
  AggregateResult,
  BranchRecord,
  CompiledOntology,
  ObjectType,
  ObjectView,
  ProcessAnalyzeResponse,
  ProcessStageSpec,
  QuiverBoard,
  QuiverBoardShare,
  TimeSeriesCorrelateResult,
  TimeSeriesFormulaResult,
  TimeSeriesFormulaStep,
  TimeSeriesPointsResult,
  TimeSeriesRollupResult,
  WorkshopAppSpec,
  WorkshopWidgetSpec,
} from "../types";
import { serializeWorkshopAppYaml } from "../utils/workshopYaml";

export type QuiverCardKind =
  | "base"
  | "filter"
  | "traverse"
  | "set_op"
  | "aggregate"
  | "timeseries"
  | "timeseries_formula"
  | "timeseries_rollup"
  | "timeseries_correlate"
  | "process_flow";

export interface QuiverCardConfig {
  id: string;
  kind: QuiverCardKind;
  title: string;
  // base
  objectType?: string;
  savedObjectSetId?: string;
  savedObjectSetName?: string;
  // filter / traverse / aggregate
  sourceCardId?: string;
  // filter
  filterField?: string;
  filterOp?: "eq" | "contains" | "startsWith" | "gt" | "gte" | "lt" | "lte" | "isNull";
  filterValue?: string;
  // traverse
  linkName?: string;
  // set_op
  setOp?: "intersect" | "union" | "subtract";
  leftCardId?: string;
  rightCardId?: string;
  // aggregate
  groupBy?: string;
  dateInterval?: "" | "hour" | "day" | "week" | "month";
  metricOp?: "count" | "countDistinct" | "sum" | "avg" | "min" | "max" | "p50" | "p90" | "p95" | "p99";
  metricField?: string;
  chartType?: "bar" | "line" | "area";
  // timeseries overlay & formula
  tsObjectType?: string;
  tsProperty?: string;
  tsObjectPks?: string[];
  tsInterval?: string;
  tsAgg?: "raw" | "avg" | "min" | "max" | "last";
  formulaOp?: TimeSeriesFormulaStep["op"];
  formulaWindow?: number;
  formulaSigma?: number;
  formulaShift?: string;
  formulaBinaryOp?: "add" | "sub" | "mul" | "div";
  formulaSecondPk?: string;
  formulaDetectMode?: "threshold" | "zscore";
  formulaAnomalyMethod?: "rolling_zscore" | "rolling_mad";
  formulaThresholdOp?: "gt" | "gte" | "lt" | "lte";
  formulaThresholdValue?: number;
  formulaMinDuration?: string;
  formulaMaxGap?: string;
  formulaFromUnit?: string;
  formulaToUnit?: string;
  formulaForecastMethod?: "linear" | "holt_winters";
  formulaHorizonSteps?: number;
  formulaPeriodSteps?: number;
  formulaDamping?: number;
  // correlate
  correlateRightObjectType?: string;
  correlateRightProperty?: string;
  correlateRightPk?: string;
  correlateMaxLag?: number;
  correlateAllowCrossDimension?: boolean;
  // fleet timeseries rollup
  rollupPerObjectAgg?: "avg" | "min" | "max" | "sum" | "last";
  rollupGroupBy?: string;
  // process_flow
  processStateProperty?: string;
  processSlaSeconds?: number;
  processWindowDays?: number;
  processStage2Link?: string;
  processStage2ObjectType?: string;
  processStage2StateProperty?: string;
  processRootCauseDims?: string;
}

interface CardRuntimeState {
  loading: boolean;
  error?: string;
  objects?: ObjectView[];
  totalSampled?: number;
  aggregate?: AggregateResult;
  tsSeries?: Array<{ pk: string; label: string; result: TimeSeriesPointsResult }>;
  tsFormula?: TimeSeriesFormulaResult;
  tsRollup?: TimeSeriesRollupResult;
  tsCorrelate?: TimeSeriesCorrelateResult;
  processFlow?: ProcessAnalyzeResponse;
}

interface QuiverAnalysisViewProps {
  ontology: CompiledOntology;
  session: SessionConfig;
  onOpenModelStudio?: () => void;
}

const CHART_COLORS = ["#2563eb", "#10b981", "#f59e0b", "#ef4444", "#8b5cf6", "#06b6d4"];

function getNavOptions(ontology: CompiledOntology, objectType: string): Array<{ nav: string; target: string; label: string }> {
  const out: Array<{ nav: string; target: string; label: string }> = [];
  for (const lt of Object.values(ontology.linkTypes ?? {})) {
    if (lt.from.objectType === objectType) {
      out.push({ nav: lt.from.apiName, target: lt.to.objectType, label: `${lt.from.apiName} → ${lt.to.objectType}` });
    }
    if (lt.to.objectType === objectType) {
      out.push({ nav: lt.to.apiName, target: lt.from.objectType, label: `${lt.to.apiName} → ${lt.from.objectType}` });
    }
  }
  return out.sort((a, b) => a.nav.localeCompare(b.nav));
}

const LINKED_SCALAR_BASES = new Set(["string", "uuid", "integer", "long", "double", "decimal", "boolean", "date", "timestamp"]);

function getLinkedGroupByOptions(
  ontology: CompiledOntology,
  objectType: string,
  locale: AppLocale,
): Array<{ value: string; label: string }> {
  const out: Array<{ value: string; label: string }> = [];
  for (const lt of Object.values(ontology.linkTypes ?? {})) {
    if (lt.virtual || !lt.foreignKey) continue;
    let nav = "";
    let targetType = "";
    if (lt.from.objectType === objectType && lt.from.cardinality === "ONE") {
      nav = lt.from.apiName;
      targetType = lt.to.objectType;
    } else if (lt.to.objectType === objectType && lt.to.cardinality === "ONE") {
      nav = lt.to.apiName;
      targetType = lt.from.objectType;
    }
    if (!nav || !targetType) continue;
    const tgtOT = ontology.objectTypes?.[targetType];
    if (!tgtOT) continue;
    for (const propName of tgtOT.propertyOrder ?? Object.keys(tgtOT.properties ?? {})) {
      const prop = tgtOT.properties?.[propName];
      if (!prop || prop.derived || !LINKED_SCALAR_BASES.has(prop.type.base)) continue;
      out.push({
        value: `${nav}.${propName}`,
        label: `${nav}.${resolveLabel(prop, locale, propName)} (${targetType})`,
      });
    }
  }
  return out.sort((a, b) => a.value.localeCompare(b.value));
}

function getTimeSeriesProps(ontology: CompiledOntology): Array<{ objectType: string; property: string; label: string }> {
  const out: Array<{ objectType: string; property: string; label: string }> = [];
  for (const ot of Object.values(ontology.objectTypes ?? {})) {
    for (const pn of ot.propertyOrder ?? Object.keys(ot.properties ?? {})) {
      const p = ot.properties[pn];
      if (p?.type?.base === "timeseries") {
        out.push({ objectType: ot.apiName, property: pn, label: `${ot.apiName}.${pn}` });
      }
    }
  }
  return out;
}

function coerceScalar(raw: string, propBase?: string): string | number | boolean {
  if (propBase === "integer" || propBase === "long" || propBase === "double") {
    const n = Number(raw);
    if (!Number.isNaN(n)) return n;
  }
  if (propBase === "boolean") {
    if (raw.toLowerCase() === "true") return true;
    if (raw.toLowerCase() === "false") return false;
  }
  return raw;
}

function isObjectSetCard(kind: QuiverCardKind): boolean {
  return kind === "base" || kind === "filter" || kind === "traverse" || kind === "set_op";
}

function makeDefaultCards(ontology: CompiledOntology, isEn: boolean): QuiverCardConfig[] {
  const types = Object.values(ontology.objectTypes ?? {})
    .filter((o) => !o.virtual)
    .sort((a, b) => a.apiName.localeCompare(b.apiName));
  const primary = types[0];
  if (!primary) return [];

  const scalarProps = (primary.propertyOrder ?? Object.keys(primary.properties ?? {})).filter((pn) => {
    const b = primary.properties[pn]?.type?.base;
    return b && b !== "vector" && b !== "struct" && b !== "array" && b !== "timeseries";
  });
  const enumOrStatusProp =
    scalarProps.find((p) => p.toLowerCase().includes("status") || p.toLowerCase().includes("tier") || p.toLowerCase().includes("category")) ??
    scalarProps[1] ??
    scalarProps[0] ??
    primary.primaryKey;
  const numericProp = scalarProps.find((p) => {
    const b = primary.properties[p]?.type?.base;
    return b === "integer" || b === "long" || b === "double";
  });

  const cards: QuiverCardConfig[] = [
    {
      id: "c_base_1",
      kind: "base",
      title: isEn ? `Base: ${primary.apiName}` : `基础对象集：${primary.displayName || primary.apiName}`,
      objectType: primary.apiName,
    },
    {
      id: "c_filter_1",
      kind: "filter",
      title: isEn ? `Filter ${primary.apiName}` : `条件过滤`,
      sourceCardId: "c_base_1",
      filterField: enumOrStatusProp,
      filterOp: "contains",
      filterValue: "",
    },
    {
      id: "c_agg_1",
      kind: "aggregate",
      title: isEn ? `Aggregate by ${enumOrStatusProp}` : `按 ${enumOrStatusProp} 聚合统计`,
      sourceCardId: "c_filter_1",
      groupBy: enumOrStatusProp,
      metricOp: numericProp ? "avg" : "count",
      metricField: numericProp,
      chartType: "bar",
    },
  ];

  const tsProps = getTimeSeriesProps(ontology);
  if (tsProps.length > 0) {
    cards.push({
      id: "c_ts_1",
      kind: "timeseries",
      title: isEn ? `TimeSeries Overlay: ${tsProps[0].label}` : `多对象时序叠加：${tsProps[0].label}`,
      tsObjectType: tsProps[0].objectType,
      tsProperty: tsProps[0].property,
      tsObjectPks: [],
      tsInterval: "1h",
      tsAgg: "avg",
    });
  }
  return cards;
}

export function QuiverAnalysisView({ ontology, session, onOpenModelStudio }: QuiverAnalysisViewProps) {
  const { t } = useTranslation();
  const locale = getCurrentLocale();
  const isEn = locale === "en-US";
  const { toast } = useToast();
  const [savedSetsOpen, setSavedSetsOpen] = useState(false);
  const [exportTarget, setExportTarget] = useState<{
    objectSet?: Record<string, unknown>;
    savedObjectSetId?: string;
    label: string;
  } | null>(null);
  const [nlBarOpen, setNlBarOpen] = useState(false);

  const objectTypes = useMemo(
    () =>
      Object.values(ontology.objectTypes ?? {})
        .filter((o) => !o.virtual)
        .sort((a, b) => a.apiName.localeCompare(b.apiName)),
    [ontology.objectTypes],
  );
  const tsProps = useMemo(() => getTimeSeriesProps(ontology), [ontology]);

  const [cards, setCards] = useState<QuiverCardConfig[]>(() => makeDefaultCards(ontology, isEn));
  const [runtime, setRuntime] = useState<Record<string, CardRuntimeState>>({});
  const [tsCandidates, setTsCandidates] = useState<Record<string, ObjectView[]>>({});
  const [serverBoards, setServerBoards] = useState<QuiverBoard[]>([]);
  const [boardsLoading, setBoardsLoading] = useState(false);
  const [activeBoard, setActiveBoard] = useState<QuiverBoard | null>(null);
  const [boardName, setBoardName] = useState("");
  const [boardDescription, setBoardDescription] = useState("");
  const [savingBoard, setSavingBoard] = useState(false);
  const [runningAll, setRunningAll] = useState(false);

  // Share & ACL Modal state
  const [shareOpen, setShareOpen] = useState(false);
  const [shareVis, setShareVis] = useState<"PRIVATE" | "SHARED" | "ORG">("PRIVATE");
  const [shares, setShares] = useState<QuiverBoardShare[]>([]);
  const [newPrincipalKind, setNewPrincipalKind] = useState<"USER" | "GROUP">("USER");
  const [newPrincipalId, setNewPrincipalId] = useState("");
  const [newRole, setNewRole] = useState<"VIEWER" | "EDITOR" | "OWNER">("VIEWER");
  const [shareBusy, setShareBusy] = useState(false);

  // Export to WorkshopApp modal state
  const [exportOpen, setExportOpen] = useState(false);
  const [exportApiName, setExportApiName] = useState("");
  const [exportDisplayName, setExportDisplayName] = useState("");
  const [exportCopied, setExportCopied] = useState(false);
  const [branches, setBranches] = useState<BranchRecord[]>([]);
  const [targetBranch, setTargetBranch] = useState("");
  const [newBranchName, setNewBranchName] = useState("");
  const [pushingBranch, setPushingBranch] = useState(false);

  const loadServerBoards = useCallback(async () => {
    setBoardsLoading(true);
    try {
      const list = await listQuiverBoards(session);
      setServerBoards(list);
    } catch {
      setServerBoards([]);
    } finally {
      setBoardsLoading(false);
    }
  }, [session]);

  useEffect(() => {
    setCards(makeDefaultCards(ontology, isEn));
    setRuntime({});
    setTsCandidates({});
    setActiveBoard(null);
    setBoardName("");
    setBoardDescription("");
    void loadServerBoards();
  }, [ontology.apiName, session.actor, session.token]);

  // Resolve each card's effective ObjectType and ObjectSet AST recursively.
  const resolved = useMemo(() => {
    const byId = new Map(cards.map((c) => [c.id, c]));
    const otMap: Record<string, string> = {};
    const astMap: Record<string, Record<string, unknown> | null> = {};

    const resolveCard = (id: string, visited = new Set<string>()): { ot: string; ast: Record<string, unknown> | null } => {
      if (id in otMap) return { ot: otMap[id], ast: astMap[id] };
      if (visited.has(id)) return { ot: "", ast: null };
      visited.add(id);
      const c = byId.get(id);
      if (!c) return { ot: "", ast: null };

      if (c.kind === "base") {
        const ot = c.objectType || objectTypes[0]?.apiName || "";
        const ast = c.savedObjectSetId
          ? { ref: { objectSetId: c.savedObjectSetId } }
          : ot
            ? { base: { objectType: ot } }
            : null;
        otMap[id] = ot;
        astMap[id] = ast;
        return { ot, ast };
      }
      if (c.kind === "filter") {
        const parent = c.sourceCardId ? resolveCard(c.sourceCardId, new Set(visited)) : { ot: "", ast: null };
        if (!parent.ast || !parent.ot) {
          otMap[id] = parent.ot;
          astMap[id] = parent.ast;
          return parent;
        }
        const field = c.filterField || "";
        const op = c.filterOp || "eq";
        const valStr = (c.filterValue ?? "").trim();
        let ast = parent.ast;
        if (field && (op === "isNull" || valStr !== "")) {
          const propBase = ontology.objectTypes?.[parent.ot]?.properties?.[field]?.type?.base;
          const where =
            op === "isNull"
              ? { isNull: { field } }
              : { [op]: { field, value: coerceScalar(valStr, propBase) } };
          ast = { filter: { from: parent.ast, where } };
        }
        otMap[id] = parent.ot;
        astMap[id] = ast;
        return { ot: parent.ot, ast };
      }
      if (c.kind === "traverse") {
        const parent = c.sourceCardId ? resolveCard(c.sourceCardId, new Set(visited)) : { ot: "", ast: null };
        if (!parent.ast || !parent.ot || !c.linkName) {
          otMap[id] = "";
          astMap[id] = null;
          return { ot: "", ast: null };
        }
        const nav = getNavOptions(ontology, parent.ot).find((n) => n.nav === c.linkName);
        const target = nav?.target || "";
        const ast = target ? { searchAround: { from: parent.ast, link: c.linkName } } : null;
        otMap[id] = target;
        astMap[id] = ast;
        return { ot: target, ast };
      }
      if (c.kind === "set_op") {
        const left = c.leftCardId ? resolveCard(c.leftCardId, new Set(visited)) : { ot: "", ast: null };
        const right = c.rightCardId ? resolveCard(c.rightCardId, new Set(visited)) : { ot: "", ast: null };
        if (!left.ast || !right.ast) {
          otMap[id] = left.ot || right.ot;
          astMap[id] = left.ast || right.ast;
          return { ot: otMap[id], ast: astMap[id] };
        }
        const op = c.setOp || "intersect";
        const ast =
          op === "subtract"
            ? { subtract: { left: left.ast, right: right.ast } }
            : { [op]: [left.ast, right.ast] };
        otMap[id] = left.ot;
        astMap[id] = ast;
        return { ot: left.ot, ast };
      }
      if (c.kind === "aggregate" || c.kind === "process_flow" || c.kind === "timeseries_rollup") {
        const parent = c.sourceCardId ? resolveCard(c.sourceCardId, new Set(visited)) : { ot: "", ast: null };
        otMap[id] = parent.ot || c.tsObjectType || "";
        astMap[id] = parent.ast || (otMap[id] ? { base: { objectType: otMap[id] } } : null);
        return { ot: otMap[id], ast: astMap[id] };
      }
      otMap[id] = c.tsObjectType || "";
      astMap[id] = null;
      return { ot: otMap[id], ast: null };
    };

    for (const c of cards) resolveCard(c.id);
    return { otMap, astMap };
  }, [cards, objectTypes, ontology]);

  const executeCard = useCallback(
    async (card: QuiverCardConfig) => {
      setRuntime((prev) => ({ ...prev, [card.id]: { ...(prev[card.id] ?? {}), loading: true, error: undefined } }));
      try {
        if (isObjectSetCard(card.kind)) {
          const ast = resolved.astMap[card.id];
          if (!ast) {
            setRuntime((prev) => ({
              ...prev,
              [card.id]: { loading: false, error: isEn ? "Connect valid upstream card(s)" : "请先配置有效的上游卡片或关系" },
            }));
            return;
          }
          const page = await searchObjectSet(session, { objectSet: ast, pageSize: 25 });
          setRuntime((prev) => ({
            ...prev,
            [card.id]: { loading: false, objects: page.data ?? [], totalSampled: (page.data ?? []).length },
          }));
          return;
        }
        if (card.kind === "aggregate") {
          const ast = resolved.astMap[card.id];
          if (!ast) {
            setRuntime((prev) => ({
              ...prev,
              [card.id]: { loading: false, error: isEn ? "Select a source ObjectSet card" : "请选择上游对象集卡片" },
            }));
            return;
          }
          const otName = resolved.otMap[card.id];
          const otDef = otName ? ontology.objectTypes[otName] : undefined;
          const groupProp = card.groupBy ? otDef?.properties[card.groupBy] : undefined;
          const isDateGroup = groupProp?.type?.base === "date" || groupProp?.type?.base === "timestamp";
          const useDateBucket = Boolean(card.groupBy && isDateGroup && card.dateInterval);
          const metric: Record<string, unknown> = { op: card.metricOp || "count", name: "value" };
          if (card.metricOp && card.metricOp !== "count" && card.metricField) {
            metric.field = card.metricField;
          }
          const tz = Intl.DateTimeFormat().resolvedOptions().timeZone || "UTC";
          const agg = await aggregateObjectSet(session, {
            objectSet: ast,
            ...(useDateBucket
              ? {
                  groupByBuckets: [
                    {
                      field: card.groupBy,
                      kind: "dateHistogram",
                      interval: card.dateInterval,
                      timeZone: tz,
                    },
                  ],
                }
              : { groupBy: card.groupBy ? [card.groupBy] : [] }),
            metrics: [metric],
            limit: 30,
          });
          setRuntime((prev) => ({ ...prev, [card.id]: { loading: false, aggregate: agg } }));
          return;
        }
        if (card.kind === "timeseries") {
          const ot = card.tsObjectType || tsProps[0]?.objectType || "";
          const prop = card.tsProperty || tsProps[0]?.property || "";
          if (!ot || !prop) {
            setRuntime((prev) => ({
              ...prev,
              [card.id]: { loading: false, error: isEn ? "No timeseries property declared in this ontology" : "当前本体未声明 timeseries 时序属性" },
            }));
            return;
          }
          let candidates = tsCandidates[ot];
          if (!candidates) {
            const p = await searchObjects(session, ot, { pageSize: 12 });
            candidates = p.data ?? [];
            setTsCandidates((prev) => ({ ...prev, [ot]: candidates }));
          }
          const pks =
            card.tsObjectPks && card.tsObjectPks.length > 0
              ? card.tsObjectPks
              : candidates.slice(0, 3).map((o) => o.pk);
          if (pks.length === 0) {
            setRuntime((prev) => ({ ...prev, [card.id]: { loading: false, tsSeries: [] } }));
            return;
          }
          const results = await Promise.all(
            pks.map(async (pk) => {
              const res = await getTimeSeriesPoints(session, ot, pk, prop, {
                interval: card.tsInterval || "1h",
                agg: card.tsAgg || "avg",
                limit: 48,
              });
              return { pk, label: pk, result: res };
            }),
          );
          setRuntime((prev) => ({ ...prev, [card.id]: { loading: false, tsSeries: results } }));
          return;
        }
        if (card.kind === "timeseries_formula") {
          const ot = card.tsObjectType || tsProps[0]?.objectType || "";
          const prop = card.tsProperty || tsProps[0]?.property || "";
          if (!ot || !prop) {
            setRuntime((prev) => ({
              ...prev,
              [card.id]: { loading: false, error: t("quiverFormula.noSeriesHint") },
            }));
            return;
          }
          let candidates = tsCandidates[ot];
          if (!candidates) {
            const p = await searchObjects(session, ot, { pageSize: 12 });
            candidates = p.data ?? [];
            setTsCandidates((prev) => ({ ...prev, [ot]: candidates }));
          }
          const pk1 = card.tsObjectPks?.[0] || candidates[0]?.pk || "";
          if (!pk1) {
            setRuntime((prev) => ({ ...prev, [card.id]: { loading: false, tsFormula: { ontologyVersion: ontology.version, series: [] } } }));
            return;
          }
          const op = card.formulaOp || "zscoreAnomaly";
          const seriesRefs = [
            {
              alias: "primary",
              objectType: ot,
              pk: pk1,
              property: prop,
              interval: card.tsInterval || "1h",
              agg: card.tsAgg || "avg",
            },
          ];
          const steps: TimeSeriesFormulaStep[] = [];
          if (op === "detectWindows") {
            const mode = card.formulaDetectMode || "threshold";
            if (mode === "zscore") {
              steps.push({
                output: "zscore_stage",
                op: "zscoreAnomaly",
                input: "primary",
                window: Math.max(2, Number(card.formulaWindow) || 5),
                sigma: Number(card.formulaSigma) > 0 ? Number(card.formulaSigma) : 2.0,
              });
              steps.push({
                output: "derived",
                op: "detectWindows",
                input: "zscore_stage",
                ...(card.formulaMinDuration ? { minDuration: card.formulaMinDuration } : {}),
                ...(card.formulaMaxGap ? { maxGap: card.formulaMaxGap } : {}),
              });
            } else {
              steps.push({
                output: "derived",
                op: "detectWindows",
                input: "primary",
                thresholdOp: card.formulaThresholdOp || "gt",
                thresholdValue: Number.isFinite(Number(card.formulaThresholdValue))
                  ? Number(card.formulaThresholdValue)
                  : 650,
                ...(card.formulaMinDuration ? { minDuration: card.formulaMinDuration } : {}),
                ...(card.formulaMaxGap ? { maxGap: card.formulaMaxGap } : {}),
              });
            }
          } else {
            const step: TimeSeriesFormulaStep = {
              output: "derived",
              op,
              input: "primary",
            };
            if (op === "rollingMean" || op === "rollingStd" || op === "rollingMin" || op === "rollingMax") {
              step.window = Math.max(2, Number(card.formulaWindow) || 4);
            } else if (op === "zscoreAnomaly") {
              step.window = Math.max(2, Number(card.formulaWindow) || 5);
              step.sigma = Number(card.formulaSigma) > 0 ? Number(card.formulaSigma) : 2.0;
            } else if (op === "detectAnomalies") {
              step.method = card.formulaAnomalyMethod || "rolling_zscore";
              step.window = Math.max(3, Number(card.formulaWindow) || 10);
              step.sigma = Number(card.formulaSigma) > 0 ? Number(card.formulaSigma) : 3.0;
              if (card.formulaMinDuration) step.minDuration = card.formulaMinDuration;
              if (card.formulaMaxGap) step.maxGap = card.formulaMaxGap;
            } else if (op === "shift") {
              step.shift = card.formulaShift || "1h";
            } else if (op === "convertUnit") {
              step.fromUnit = card.formulaFromUnit || "C";
              step.toUnit = card.formulaToUnit || "F";
            } else if (op === "forecast") {
              step.method = card.formulaForecastMethod || "linear";
              step.horizonSteps = Math.max(1, Math.min(365, Number(card.formulaHorizonSteps) || 12));
              if (card.formulaPeriodSteps && Number(card.formulaPeriodSteps) >= 2) {
                step.periodSteps = Number(card.formulaPeriodSteps);
              }
              if (card.formulaDamping && Number(card.formulaDamping) > 0 && Number(card.formulaDamping) <= 1) {
                step.damping = Number(card.formulaDamping);
              }
            } else if (op === "binaryOp") {
              const pk2 = card.formulaSecondPk || candidates[1]?.pk || pk1;
              seriesRefs.push({
                alias: "secondary",
                objectType: ot,
                pk: pk2,
                property: prop,
                interval: card.tsInterval || "1h",
                agg: card.tsAgg || "avg",
              });
              delete step.input;
              step.left = "primary";
              step.right = "secondary";
              step.binaryOp = card.formulaBinaryOp || "sub";
            }
            steps.push(step);
          }
          const fRes = await evaluateTimeSeriesFormula(session, {
            series: seriesRefs,
            limit: 120,
            steps,
          });
          setRuntime((prev) => ({ ...prev, [card.id]: { loading: false, tsFormula: fRes } }));
          return;
        }
        if (card.kind === "timeseries_rollup") {
          const ot = resolved.otMap[card.id] || card.tsObjectType || tsProps[0]?.objectType || "";
          const prop =
            card.tsProperty ||
            tsProps.find((tp) => tp.objectType === ot)?.property ||
            tsProps[0]?.property ||
            "";
          const ast = resolved.astMap[card.id] || (ot ? { base: { objectType: ot } } : null);
          if (!ast || !prop) {
            setRuntime((prev) => ({ ...prev, [card.id]: { loading: false, tsRollup: undefined } }));
            return;
          }
          const rRes = await rollupTimeSeries(session, {
            objectSet: ast,
            property: prop,
            interval: card.tsInterval || "1h",
            perObjectAgg: card.rollupPerObjectAgg || "avg",
            fleetMetrics: ["mean", "min", "max", "p50", "p95", "count"],
            ...(card.rollupGroupBy ? { groupBy: card.rollupGroupBy } : {}),
            limit: 200,
          });
          setRuntime((prev) => ({ ...prev, [card.id]: { loading: false, tsRollup: rRes } }));
          return;
        }
        if (card.kind === "timeseries_correlate") {
          const leftOT = card.tsObjectType || tsProps[0]?.objectType || "";
          const leftProp = card.tsProperty || tsProps[0]?.property || "";
          const rightOT = card.correlateRightObjectType || tsProps[1]?.objectType || leftOT;
          const rightProp = card.correlateRightProperty || tsProps[1]?.property || leftProp;
          if (!leftOT || !leftProp || !rightOT || !rightProp) {
            setRuntime((prev) => ({
              ...prev,
              [card.id]: { loading: false, error: t("quiverFormula.noSeriesHint") },
            }));
            return;
          }
          let leftCands = tsCandidates[leftOT];
          if (!leftCands) {
            const p = await searchObjects(session, leftOT, { pageSize: 12 });
            leftCands = p.data ?? [];
            setTsCandidates((prev) => ({ ...prev, [leftOT]: leftCands }));
          }
          let rightCands = tsCandidates[rightOT];
          if (!rightCands) {
            const p = await searchObjects(session, rightOT, { pageSize: 12 });
            rightCands = p.data ?? [];
            setTsCandidates((prev) => ({ ...prev, [rightOT]: rightCands }));
          }
          const leftPk = card.tsObjectPks?.[0] || leftCands[0]?.pk || "";
          const rightPk = card.correlateRightPk || rightCands[1]?.pk || rightCands[0]?.pk || leftPk;
          if (!leftPk || !rightPk) {
            setRuntime((prev) => ({ ...prev, [card.id]: { loading: false, tsCorrelate: undefined } }));
            return;
          }
          const cRes = await correlateTimeSeries(session, {
            left: { alias: "left", objectType: leftOT, pk: leftPk, property: leftProp },
            right: { alias: "right", objectType: rightOT, pk: rightPk, property: rightProp },
            interval: card.tsInterval || "1h",
            agg: card.tsAgg || "avg",
            maxLagSteps: Math.max(0, Math.min(120, Number(card.correlateMaxLag) || 12)),
            ...(card.correlateAllowCrossDimension ? { allowCrossDimension: true } : {}),
          });
          setRuntime((prev) => ({ ...prev, [card.id]: { loading: false, tsCorrelate: cRes } }));
          return;
        }
        if (card.kind === "process_flow") {
          const ast = resolved.astMap[card.id];
          const otName = resolved.otMap[card.id] || card.objectType || "";
          if (!ast && !otName) {
            setRuntime((prev) => ({
              ...prev,
              [card.id]: { loading: false, error: t("processFlow.emptyTitle") },
            }));
            return;
          }
          const winDays = card.processWindowDays && card.processWindowDays > 0 ? card.processWindowDays : 90;
          const to = new Date();
          const from = new Date(to.getTime() - winDays * 24 * 3600 * 1000);
          const stages: ProcessStageSpec[] | undefined =
            card.processStage2Link && card.processStage2ObjectType && otName
              ? [
                  {
                    objectType: otName,
                    ...(card.processStateProperty ? { stateProperty: card.processStateProperty } : {}),
                  },
                  {
                    objectType: card.processStage2ObjectType,
                    linkFromPrev: card.processStage2Link,
                    ...(card.processStage2StateProperty ? { stateProperty: card.processStage2StateProperty } : {}),
                  },
                ]
              : undefined;
          const rootCauseDimensions = (card.processRootCauseDims || "")
            .split(",")
            .map((s) => s.trim())
            .filter(Boolean);
          const pfRes = await analyzeProcessFlow(session, {
            ...(ast ? { objectSet: ast } : { objectType: otName }),
            ...(card.processStateProperty ? { stateProperty: card.processStateProperty } : {}),
            ...(stages ? { stages } : {}),
            ...(rootCauseDimensions.length > 0 ? { rootCauseDimensions } : {}),
            from: from.toISOString(),
            to: to.toISOString(),
            ...(card.processSlaSeconds && card.processSlaSeconds > 0
              ? { slaThresholdSeconds: card.processSlaSeconds }
              : {}),
            topVariants: 8,
          });
          setRuntime((prev) => ({ ...prev, [card.id]: { loading: false, processFlow: pfRes } }));
        }
      } catch (e) {
        setRuntime((prev) => ({
          ...prev,
          [card.id]: { loading: false, error: e instanceof Error ? e.message : String(e) },
        }));
      }
    },
    [resolved.astMap, resolved.otMap, ontology.objectTypes, session, isEn, tsProps, tsCandidates],
  );

  const runAllCards = useCallback(async () => {
    setRunningAll(true);
    try {
      await Promise.all(cards.map((c) => executeCard(c)));
    } finally {
      setRunningAll(false);
    }
  }, [cards, executeCard]);

  // Run initial evaluation automatically when ontology, scenario, or loaded server board changes.
  useEffect(() => {
    if (cards.length === 0) return;
    const timer = window.setTimeout(() => {
      void runAllCards();
    }, 120);
    return () => window.clearTimeout(timer);
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [ontology.apiName, session.scenarioId, activeBoard?.boardId]);

  const updateCard = (id: string, patch: Partial<QuiverCardConfig>) => {
    setCards((prev) => prev.map((c) => (c.id === id ? { ...c, ...patch } : c)));
  };

  const removeCard = (id: string) => {
    setCards((prev) => prev.filter((c) => c.id !== id));
    setRuntime((prev) => {
      const next = { ...prev };
      delete next[id];
      return next;
    });
  };

  const addCard = (kind: QuiverCardKind) => {
    const id = `c_${kind}_${Date.now().toString(36).slice(-4)}`;
    const setCardsList = cards.filter((c) => isObjectSetCard(c.kind));
    const lastSet = setCardsList[setCardsList.length - 1];
    const lastOT = (lastSet && resolved.otMap[lastSet.id]) || objectTypes[0]?.apiName || "";
    const otSpec = ontology.objectTypes?.[lastOT];
    const firstField = otSpec?.propertyOrder?.find((p) => otSpec.properties[p]?.type?.base !== "vector") || otSpec?.primaryKey || "";
    const navs = lastOT ? getNavOptions(ontology, lastOT) : [];

    let next: QuiverCardConfig;
    if (kind === "base") {
      next = {
        id,
        kind: "base",
        title: isEn ? `Base: ${lastOT}` : `基础对象集：${lastOT}`,
        objectType: lastOT,
      };
    } else if (kind === "filter") {
      next = {
        id,
        kind: "filter",
        title: isEn ? "Filter ObjectSet" : "条件过滤",
        sourceCardId: lastSet?.id,
        filterField: firstField,
        filterOp: "contains",
        filterValue: "",
      };
    } else if (kind === "traverse") {
      next = {
        id,
        kind: "traverse",
        title: isEn ? "Link Traverse" : "关系遍历 (searchAround)",
        sourceCardId: lastSet?.id,
        linkName: navs[0]?.nav || "",
      };
    } else if (kind === "set_op") {
      next = {
        id,
        kind: "set_op",
        title: isEn ? "Set Operation (Intersect / Union / Subtract)" : "集合代数运算 (交/并/差)",
        setOp: "intersect",
        leftCardId: setCardsList[0]?.id,
        rightCardId: setCardsList[1]?.id ?? setCardsList[0]?.id,
      };
    } else if (kind === "aggregate") {
      next = {
        id,
        kind: "aggregate",
        title: isEn ? "Aggregate Chart" : "聚合分析图表",
        sourceCardId: lastSet?.id,
        groupBy: firstField,
        metricOp: "count",
        chartType: "bar",
      };
    } else if (kind === "process_flow") {
      const smOT =
        (lastOT && ontology.objectTypes?.[lastOT]?.stateMachine ? lastOT : "") ||
        objectTypes.find((o) => Boolean(o.stateMachine))?.apiName ||
        lastOT;
      const smSpec = smOT ? ontology.objectTypes?.[smOT] : undefined;
      next = {
        id,
        kind: "process_flow",
        title: t("appBuilder.quiverProcessFlowTitle"),
        sourceCardId: lastSet?.id,
        objectType: smOT,
        processStateProperty: smSpec?.stateMachine?.property || "",
        processSlaSeconds: 3600,
        processWindowDays: 90,
      };
    } else if (kind === "timeseries_rollup") {
      const ts = tsProps.find((tp) => tp.objectType === lastOT) || tsProps[0];
      next = {
        id,
        kind: "timeseries_rollup",
        title: t("quiverRollup.cardTitle"),
        sourceCardId: lastSet?.id,
        tsObjectType: ts?.objectType || lastOT,
        tsProperty: ts?.property || "",
        tsInterval: "1h",
        rollupPerObjectAgg: "avg",
        rollupGroupBy: "",
      };
    } else if (kind === "timeseries_correlate") {
      const ts1 = tsProps[0];
      const ts2 = tsProps[1] || tsProps[0];
      next = {
        id,
        kind: "timeseries_correlate",
        title: t("quiverAdvanced.correlateCardTitle"),
        tsObjectType: ts1?.objectType || lastOT,
        tsProperty: ts1?.property || "",
        tsObjectPks: [],
        correlateRightObjectType: ts2?.objectType || ts1?.objectType || lastOT,
        correlateRightProperty: ts2?.property || ts1?.property || "",
        correlateRightPk: "",
        correlateMaxLag: 12,
        tsInterval: "1h",
        tsAgg: "avg",
      };
    } else if (kind === "timeseries_formula") {
      const ts = tsProps[0];
      next = {
        id,
        kind: "timeseries_formula",
        title: t("quiverFormula.cardTitle"),
        tsObjectType: ts?.objectType || lastOT,
        tsProperty: ts?.property || "",
        tsObjectPks: [],
        tsInterval: "1h",
        tsAgg: "avg",
        formulaOp: "zscoreAnomaly",
        formulaWindow: 5,
        formulaSigma: 2.0,
        formulaShift: "1h",
        formulaBinaryOp: "sub",
        formulaDetectMode: "threshold",
        formulaThresholdOp: "gt",
        formulaThresholdValue: 650,
        formulaMinDuration: "0s",
        formulaMaxGap: "0s",
        formulaForecastMethod: "linear",
        formulaHorizonSteps: 12,
      };
    } else {
      const ts = tsProps[0];
      next = {
        id,
        kind: "timeseries",
        title: isEn ? "Multi-Object TimeSeries Overlay" : "多对象时序叠加对比",
        tsObjectType: ts?.objectType || lastOT,
        tsProperty: ts?.property || "",
        tsObjectPks: [],
        tsInterval: "1h",
        tsAgg: "avg",
      };
    }
    setCards((prev) => [...prev, next]);
  };

  const canEditActiveBoard = !activeBoard || activeBoard.myRole === "EDITOR" || activeBoard.myRole === "OWNER";
  const isOwnerOfActiveBoard = Boolean(activeBoard && activeBoard.myRole === "OWNER");

  const handleSaveAsNewBoard = async () => {
    const name = boardName.trim() || `${ontology.apiName} Analysis ${new Date().toLocaleTimeString()}`;
    setSavingBoard(true);
    try {
      const created = await createQuiverBoard(session, {
        name,
        description: boardDescription.trim() || undefined,
        visibility: "PRIVATE",
        cards: cards as unknown as Array<Record<string, unknown>>,
      });
      setActiveBoard(created);
      setBoardName(created.name);
      setBoardDescription(created.description || "");
      await loadServerBoards();
      toast(t("appBuilder.quiverBoardCreatedToast", { name: created.name }), { tone: "success" });
    } catch (e) {
      toast(translateApiError(e, t), { tone: "danger" });
    } finally {
      setSavingBoard(false);
    }
  };

  const handleUpdateActiveBoard = async () => {
    if (!activeBoard) {
      await handleSaveAsNewBoard();
      return;
    }
    const name = boardName.trim() || activeBoard.name;
    setSavingBoard(true);
    try {
      const updated = await updateQuiverBoard(session, activeBoard.boardId, {
        name,
        description: boardDescription.trim(),
        cards: cards as unknown as Array<Record<string, unknown>>,
      });
      setActiveBoard(updated);
      setBoardName(updated.name);
      await loadServerBoards();
      toast(t("appBuilder.quiverBoardUpdatedToast", { name: updated.name }), { tone: "success" });
    } catch (e) {
      toast(translateApiError(e, t), { tone: "danger" });
    } finally {
      setSavingBoard(false);
    }
  };

  const handleSelectServerBoard = (boardId: string) => {
    if (!boardId) {
      setActiveBoard(null);
      setBoardName("");
      setBoardDescription("");
      setCards(makeDefaultCards(ontology, isEn));
      setRuntime({});
      return;
    }
    const found = serverBoards.find((b) => b.boardId === boardId);
    if (!found) return;
    setActiveBoard(found);
    setBoardName(found.name);
    setBoardDescription(found.description || "");
    const nextCards = Array.isArray(found.cards) ? (found.cards as unknown as QuiverCardConfig[]) : [];
    setCards(nextCards);
    setRuntime({});
    toast(t("appBuilder.quiverBoardLoadedToast", { name: found.name }), { tone: "info" });
  };

  const handleDeleteActiveBoard = async () => {
    if (!activeBoard || !isOwnerOfActiveBoard) return;
    try {
      const deletedName = activeBoard.name;
      await deleteQuiverBoard(session, activeBoard.boardId);
      setActiveBoard(null);
      setBoardName("");
      setBoardDescription("");
      await loadServerBoards();
      toast(t("appBuilder.quiverBoardDeletedToast", { name: deletedName }), { tone: "success" });
    } catch (e) {
      toast(translateApiError(e, t), { tone: "danger" });
    }
  };

  const openShareModal = async () => {
    if (!activeBoard || !isOwnerOfActiveBoard) return;
    setShareVis(activeBoard.visibility);
    setNewPrincipalId("");
    setShareOpen(true);
    setShareBusy(true);
    try {
      const list = await listQuiverBoardShares(session, activeBoard.boardId);
      setShares(list);
    } catch (e) {
      setShares(activeBoard.shares ?? []);
      toast(translateApiError(e, t), { tone: "danger" });
    } finally {
      setShareBusy(false);
    }
  };

  const addShareGrant = () => {
    const pid = newPrincipalId.trim();
    if (!pid) return;
    setShares((prev) => {
      const filtered = prev.filter((s) => !(s.principalKind === newPrincipalKind && s.principalId === pid));
      return [...filtered, { principalKind: newPrincipalKind, principalId: pid, role: newRole }];
    });
    setNewPrincipalId("");
  };

  const handleSaveShares = async () => {
    if (!activeBoard) return;
    setShareBusy(true);
    try {
      const updatedShares = await replaceQuiverBoardShares(session, activeBoard.boardId, shares, shareVis);
      setActiveBoard((prev) => (prev ? { ...prev, visibility: shareVis, shares: updatedShares } : prev));
      setShareOpen(false);
      await loadServerBoards();
      toast(t("appBuilder.quiverSharesSavedToast"), { tone: "success" });
    } catch (e) {
      toast(translateApiError(e, t), { tone: "danger" });
    } finally {
      setShareBusy(false);
    }
  };

  // Synthesize a schema-valid WorkshopAppSpec from the active Quiver analysis cards.
  const synthesizedWorkshopYaml = useMemo(() => {
    const primarySetCard = cards.find((c) => isObjectSetCard(c.kind));
    const primaryOT = (primarySetCard && resolved.otMap[primarySetCard.id]) || objectTypes[0]?.apiName || "Object";
    const otSpec: ObjectType | undefined = ontology.objectTypes?.[primaryOT];
    const displayCols = (otSpec?.propertyOrder ?? Object.keys(otSpec?.properties ?? {}))
      .filter((pn) => {
        const b = otSpec?.properties[pn]?.type?.base;
        return b && b !== "vector" && b !== "timeseries";
      })
      .slice(0, 5);

    const filterFields = Array.from(
      new Set(
        cards
          .filter((c) => c.kind === "filter" && c.filterField)
          .map((c) => c.filterField as string)
          .concat(displayCols.slice(0, 3)),
      ),
    ).slice(0, 4);

    const aggCard = cards.find((c) => c.kind === "aggregate");
    const tsCard = cards.find((c) => c.kind === "timeseries" && c.tsProperty);

    const apiName =
      (exportApiName || `quiver${primaryOT}App`).replace(/[^a-zA-Z0-9_]/g, "").replace(/^[0-9]+/, "") ||
      "quiverAnalysisApp";
    const safeApiName = apiName.charAt(0).toLowerCase() + apiName.slice(1);
    const displayName = exportDisplayName || (isEn ? `${primaryOT} Quiver Dashboard` : `${otSpec?.displayName || primaryOT} 交互式分析工作台`);

    const widgets: WorkshopWidgetSpec[] = [
      {
        id: "quiverFilter",
        kind: "filter_bar",
        title: isEn ? "Interactive Filter" : "交互式对象筛选栏",
        colSpan: 12,
        inputVariable: "analysisSet",
        outputVariable: "analysisSet",
        filterFields: filterFields.length > 0 ? filterFields : [otSpec?.primaryKey || "id"],
      },
      {
        id: "quiverCountKpi",
        kind: "metric_card",
        title: isEn ? `Total ${primaryOT}` : `${otSpec?.displayName || primaryOT} 总数`,
        colSpan: aggCard && aggCard.metricOp !== "count" && aggCard.metricField ? 6 : 12,
        inputVariable: "analysisSet",
        metric: { op: "count", tone: "blue" },
      },
    ];

    if (aggCard && aggCard.groupBy) {
      widgets.push({
        id: "quiverAggChart",
        kind: "chart",
        title: aggCard.title || `${aggCard.groupBy} Chart`,
        colSpan: 6,
        inputVariable: "analysisSet",
        chart: {
          chartType: aggCard.chartType || "bar",
          groupBy: aggCard.groupBy,
          ...(aggCard.dateInterval ? { dateInterval: aggCard.dateInterval } : {}),
          metricOp: aggCard.metricOp || "count",
          ...(aggCard.metricOp && aggCard.metricOp !== "count" && aggCard.metricField
            ? { metricField: aggCard.metricField }
            : {}),
        },
      });
    } else if (aggCard && aggCard.metricOp && aggCard.metricOp !== "count" && aggCard.metricField) {
      widgets.push({
        id: "quiverMetricKpi",
        kind: "metric_card",
        title: `${aggCard.metricOp.toUpperCase()}(${aggCard.metricField})`,
        colSpan: 6,
        inputVariable: "analysisSet",
        metric: { op: aggCard.metricOp, field: aggCard.metricField, tone: "green" },
      });
    }

    widgets.push({
      id: "quiverTable",
      kind: "object_table",
      title: isEn ? `${primaryOT} Analysis Results` : `${otSpec?.displayName || primaryOT} 分析明细表`,
      colSpan: tsCard ? 6 : 12,
      inputVariable: "analysisSet",
      outputVariable: "selectedItem",
      columns: displayCols,
    });

    if (tsCard && tsCard.tsProperty && tsCard.tsObjectType === primaryOT) {
      widgets.push({
        id: "quiverTimeseries",
        kind: "timeseries_chart",
        title: tsCard.title || (isEn ? "TimeSeries Telemetry" : "关联时序遥测曲线"),
        colSpan: 6,
        inputVariable: "selectedItem",
        timeseriesProperty: tsCard.tsProperty,
      });
    }

    const pfCard = cards.find((c) => c.kind === "process_flow");
    if (pfCard) {
      widgets.push({
        id: "quiverProcessFlow",
        kind: "process_flow",
        title: pfCard.title || t("appBuilder.quiverProcessFlowTitle"),
        colSpan: 12,
        inputVariable: "analysisSet",
        processFlow: {
          ...(pfCard.processStateProperty ? { stateProperty: pfCard.processStateProperty } : {}),
          slaThresholdSeconds: pfCard.processSlaSeconds && pfCard.processSlaSeconds > 0 ? pfCard.processSlaSeconds : 3600,
          windowDays: pfCard.processWindowDays && pfCard.processWindowDays > 0 ? pfCard.processWindowDays : 90,
          topVariantsLimit: 8,
          targetVariable: "analysisSet",
        },
      });
    }

    const appSpec: WorkshopAppSpec = {
      apiName: safeApiName,
      displayName,
      description: isEn
        ? `Exported from Quiver Visual Analysis Canvas (${cards.length} analytical cards)`
        : `由 Quiver 可视化分析画布一键导出（包含 ${cards.length} 个分析卡片编排）`,
      icon: "chart",
      variables: [
        { name: "analysisSet", kind: "objectSet", objectType: primaryOT },
        { name: "selectedItem", kind: "selectedObject", objectType: primaryOT },
      ],
      widgets,
    };
    return { yaml: serializeWorkshopAppYaml(appSpec, true), apiName: safeApiName };
  }, [cards, resolved.otMap, objectTypes, ontology.objectTypes, exportApiName, exportDisplayName, isEn]);

  const openExportModal = async () => {
    const primarySetCard = cards.find((c) => isObjectSetCard(c.kind));
    const primaryOT = (primarySetCard && resolved.otMap[primarySetCard.id]) || objectTypes[0]?.apiName || "Object";
    setExportApiName(`quiver${primaryOT}App`);
    setExportDisplayName(isEn ? `${primaryOT} Quiver Workbench` : `${primaryOT} 分析工作台`);
    setExportCopied(false);
    setNewBranchName(`quiver-${primaryOT.toLowerCase()}-${Date.now().toString(36).slice(-3)}`);
    setExportOpen(true);
    try {
      const bs = await listBranches(session);
      const openBs = bs.filter((b) => b.status === "OPEN");
      setBranches(openBs);
      setTargetBranch(openBs[0]?.name || "__new__");
    } catch {
      setBranches([]);
      setTargetBranch("__new__");
    }
  };

  const handlePushToBranch = async () => {
    setPushingBranch(true);
    try {
      let branch = targetBranch;
      if (!branch || branch === "__new__") {
        const cleanName = newBranchName.trim().replace(/[^a-zA-Z0-9._-]/g, "-") || `quiver-${Date.now().toString(36)}`;
        await createBranch(session, cleanName);
        branch = cleanName;
      }
      const existing = await getBranchFiles(session, branch);
      const filePath = `views/${synthesizedWorkshopYaml.apiName}.yaml`;
      const nextFiles = [
        ...(existing.files ?? []).filter((f) => f.path !== filePath),
        { path: filePath, content: synthesizedWorkshopYaml.yaml },
      ];
      await publishBranchFiles(session, branch, nextFiles);
      toast(
        isEn
          ? `Published ${filePath} to draft branch "${branch}"`
          : `已写入分支「${branch}」的 ${filePath}（未影响主干生产）`,
        { tone: "success" },
      );
      setExportOpen(false);
      onOpenModelStudio?.();
    } catch (e) {
      toast(isEn ? "Failed to export to branch" : "写入分支失败", {
        tone: "danger",
        detail: e instanceof Error ? e.message : String(e),
      });
    } finally {
      setPushingBranch(false);
    }
  };

  const objectSetCards = cards.filter((c) => isObjectSetCard(c.kind));

  const renderCardIcon = (kind: QuiverCardKind) => {
    switch (kind) {
      case "base":
        return <Database size={14} />;
      case "filter":
        return <Filter size={14} />;
      case "traverse":
        return <Share2 size={14} />;
      case "set_op":
        return <Layers size={14} />;
      case "aggregate":
        return <BarChart3 size={14} />;
      case "timeseries":
      case "timeseries_rollup":
      case "timeseries_correlate":
        return <Activity size={14} />;
      case "timeseries_formula":
        return <Sparkles size={14} />;
      case "process_flow":
        return <GitBranch size={14} />;
    }
  };

  return (
    <div className="p-5 flex flex-col gap-4">
      {/* Header Toolbar */}
      <Card>
        <CardBody className="py-3.5 flex flex-wrap items-center justify-between gap-3">
          <div className="flex items-center gap-3 min-w-0">
            <div
              className="flex h-9 w-9 shrink-0 items-center justify-center rounded-xl"
              style={{ background: "var(--accent-soft)", color: "var(--accent)" }}
            >
              <BarChart3 size={18} />
            </div>
            <div className="min-w-0">
              <div className="flex items-center gap-2 flex-wrap">
                <h2 className="text-[15px] font-semibold m-0" style={{ color: "var(--text-primary)" }}>
                  {isEn ? "Quiver Interactive Visual Analysis Canvas" : "Quiver 交互式可视化分析画布"}
                </h2>
                <Badge tone="blue" mono>ObjectSet AST</Badge>
                <Badge tone="ai">{cards.length} {isEn ? "cards" : "张分析卡"}</Badge>
                {session.scenarioId && <Badge tone="amber">{isEn ? "Sandbox Mode" : "沙箱推演中"}</Badge>}
              </div>
              <p className="text-[12px] mt-0.5 mb-0" style={{ color: "var(--text-muted)" }}>
                {t("appBuilder.quiverSubtitle")}
              </p>
            </div>
          </div>

          <div className="flex flex-wrap items-center gap-2">
            <Button
              size="sm"
              variant={nlBarOpen ? "primary" : "default"}
              icon={<Sparkles size={13} />}
              onClick={() => setNlBarOpen((v) => !v)}
              data-testid="quiver-nl-toggle-btn"
            >
              {t("nl2query.toggleBtn")}
            </Button>
            <Button size="sm" icon={<Bookmark size={13} />} onClick={() => setSavedSetsOpen(true)} data-testid="quiver-saved-sets-btn">
              {t("savedSets.btnOpen")}
            </Button>
            <Button size="sm" variant="primary" icon={<Play size={13} />} loading={runningAll} onClick={() => void runAllCards()}>
              {isEn ? "Run Pipeline" : "执行全部卡片"}
            </Button>
            <Button size="sm" icon={<Sparkles size={13} />} onClick={() => void openExportModal()}>
              {isEn ? "Export WorkshopApp YAML" : "一键导出 WorkshopApp"}
            </Button>
          </div>
        </CardBody>

        {/* Card Palette + Saved Boards Bar */}
        {nlBarOpen && (
          <div className="px-4 py-2.5 border-t" style={{ borderColor: "var(--border-subtle)" }}>
            <NL2QueryBar
              compact
              session={session}
              onApply={(plan, chips) => {
                const ts = Date.now().toString(36).slice(-4);
                const newCards: QuiverCardConfig[] = [];
                const baseId = `c_nl_base_${ts}`;
                newCards.push({
                  id: baseId,
                  kind: "base",
                  title: isEn ? `NL Base: ${plan.objectType}` : `自然语言对象集：${plan.objectType}`,
                  objectType: plan.objectType,
                });
                let parentId = baseId;
                for (let idx = 0; idx < chips.length; idx++) {
                  const ch = chips[idx];
                  const mappedOp: QuiverCardConfig["filterOp"] =
                    ch.op === "eq" || ch.op === "contains" || ch.op === "startsWith" || ch.op === "gt" || ch.op === "gte" || ch.op === "lt" || ch.op === "lte" || ch.op === "isNull"
                      ? ch.op
                      : "eq";
                  const fId = `c_nl_f${idx}_${ts}`;
                  newCards.push({
                    id: fId,
                    kind: "filter",
                    title: ch.summary,
                    sourceCardId: parentId,
                    filterField: ch.field,
                    filterOp: mappedOp,
                    filterValue: ch.value === undefined || ch.value === null ? "" : String(ch.value),
                  });
                  parentId = fId;
                }
                if (plan.aggregate?.groupBy && plan.aggregate.groupBy.length > 0) {
                  const firstMetric = plan.aggregate.metrics?.[0];
                  newCards.push({
                    id: `c_nl_agg_${ts}`,
                    kind: "aggregate",
                    title: isEn ? `NL Aggregate: ${plan.aggregate.groupBy[0]}` : `自然语言聚合：${plan.aggregate.groupBy[0]}`,
                    sourceCardId: parentId,
                    groupBy: plan.aggregate.groupBy[0],
                    metricOp: (firstMetric?.op as QuiverCardConfig["metricOp"]) || "count",
                    metricField: firstMetric?.field,
                    chartType: "bar",
                  });
                }
                setCards((prev) => [...prev, ...newCards]);
                toast(t("nl2query.quiverAppliedToast"), { tone: "success" });
              }}
            />
          </div>
        )}
        <div
          className="px-4 py-2.5 border-t flex flex-wrap items-center justify-between gap-2"
          style={{ borderColor: "var(--border-subtle)", background: "var(--bg-subtle)" }}
        >
          <div className="flex flex-wrap items-center gap-1.5">
            <span className="text-[11px] font-medium mr-1" style={{ color: "var(--text-muted)" }}>
              {isEn ? "Add Card:" : "添加分析卡："}
            </span>
            <Button size="xs" icon={<Plus size={12} />} onClick={() => addCard("base")}>
              {isEn ? "Base ObjectSet" : "基础对象集"}
            </Button>
            <Button size="xs" icon={<Filter size={12} />} onClick={() => addCard("filter")}>
              {isEn ? "Filter" : "条件过滤"}
            </Button>
            <Button size="xs" icon={<Share2 size={12} />} onClick={() => addCard("traverse")}>
              {isEn ? "Link Traverse" : "关系遍历"}
            </Button>
            <Button size="xs" icon={<Layers size={12} />} onClick={() => addCard("set_op")}>
              {isEn ? "Set Algebra" : "集合交/并/差"}
            </Button>
            <Button size="xs" icon={<BarChart3 size={12} />} onClick={() => addCard("aggregate")}>
              {isEn ? "Aggregate Chart" : "聚合图表"}
            </Button>
            <Button size="xs" icon={<Activity size={12} />} onClick={() => addCard("timeseries")}>
              {isEn ? "TimeSeries Overlay" : "多对象时序叠加"}
            </Button>
            <Button
              size="xs"
              variant="primary"
              icon={<Sparkles size={12} />}
              onClick={() => addCard("timeseries_formula")}
              data-testid="quiver-add-ts-formula-btn"
            >
              {t("quiverFormula.addFormulaBtn")}
            </Button>
            <Button
              size="xs"
              icon={<Activity size={12} />}
              onClick={() => addCard("timeseries_rollup")}
              data-testid="quiver-add-timeseries-rollup"
            >
              {t("quiverRollup.addRollupBtn")}
            </Button>
            <Button
              size="xs"
              icon={<Activity size={12} />}
              onClick={() => addCard("timeseries_correlate")}
              data-testid="quiver-add-ts-correlate-btn"
            >
              {t("quiverAdvanced.correlateCardBtn")}
            </Button>
            <Button
              size="xs"
              icon={<GitBranch size={12} />}
              onClick={() => addCard("process_flow")}
              data-testid="quiver-add-process-flow"
            >
              {t("appBuilder.quiverAddProcessFlow")}
            </Button>
          </div>

          <div className="flex flex-wrap items-center gap-1.5">
            <Select
              className="h-8 text-[12px] min-w-[200px] max-w-[280px] leading-normal"
              value={activeBoard?.boardId || ""}
              disabled={boardsLoading}
              onChange={(e) => handleSelectServerBoard(e.target.value)}
              data-testid="quiver-board-select"
            >
              <option value="">
                {t("appBuilder.quiverUnsavedBoard")} ({serverBoards.length})
              </option>
              {serverBoards.map((b) => (
                <option key={b.boardId} value={b.boardId}>
                  {b.name} [{resolveEnumLabel(b.visibility, undefined, ontology, locale).label}]
                </option>
              ))}
            </Select>
            {activeBoard && (
              <Badge
                tone={activeBoard.visibility === "ORG" ? "green" : activeBoard.visibility === "SHARED" ? "blue" : "neutral"}
              >
                <span className="inline-flex items-center gap-1">
                  {activeBoard.visibility === "ORG" ? (
                    <Globe2 size={10} />
                  ) : activeBoard.visibility === "SHARED" ? (
                    <Users size={10} />
                  ) : (
                    <Lock size={10} />
                  )}
                  {resolveEnumLabel(activeBoard.visibility, undefined, ontology, locale).label}
                </span>
              </Badge>
            )}
            {activeBoard?.myRole && (
              <Badge tone="neutral">{resolveEnumLabel(activeBoard.myRole, undefined, ontology, locale).label}</Badge>
            )}
            <Input
              value={boardName}
              onChange={(e) => setBoardName(e.target.value)}
              placeholder={t("appBuilder.quiverBoardNamePlaceholder")}
              className="w-40 h-7 text-[12px]"
              data-testid="quiver-board-name-input"
            />
            {activeBoard && canEditActiveBoard ? (
              <Button
                size="xs"
                variant="primary"
                icon={<Save size={12} />}
                loading={savingBoard}
                onClick={() => void handleUpdateActiveBoard()}
                data-testid="quiver-save-board-btn"
              >
                {t("appBuilder.quiverUpdateBoardBtn")}
              </Button>
            ) : null}
            <Button
              size="xs"
              icon={<Plus size={12} />}
              loading={savingBoard}
              onClick={() => void handleSaveAsNewBoard()}
              data-testid="quiver-save-new-btn"
            >
              {t("appBuilder.quiverSaveNewBtn")}
            </Button>
            {isOwnerOfActiveBoard && (
              <>
                <Button
                  size="xs"
                  icon={<Share2 size={12} />}
                  onClick={() => void openShareModal()}
                  data-testid="quiver-share-board-btn"
                >
                  {t("appBuilder.quiverShareBtn")}
                </Button>
                <Button
                  size="xs"
                  variant="ghost"
                  icon={<Trash2 size={12} />}
                  onClick={() => void handleDeleteActiveBoard()}
                  title={t("appBuilder.quiverDeleteBoardBtn")}
                  data-testid="quiver-delete-board-btn"
                />
              </>
            )}
          </div>
        </div>
      </Card>

      {activeBoard && activeBoard.myRole === "VIEWER" && (
        <div data-testid="quiver-readonly-banner">
          <Callout tone="info">{t("appBuilder.quiverReadOnlyBanner")}</Callout>
        </div>
      )}

      {cards.length === 0 ? (
        <Card>
          <CardBody className="py-12">
            <EmptyState
              icon={<BarChart3 size={28} />}
              title={isEn ? "Empty analysis canvas" : "当前画布暂无分析卡片"}
              description={isEn ? "Click any card type above to start exploring ontology objects." : "点击上方按钮添加对象集、过滤、集合运算、聚合图表或时序叠加卡片。"}
              action={
                <Button variant="primary" icon={<Plus size={14} />} onClick={() => addCard("base")}>
                  {isEn ? "Add Base ObjectSet" : "添加基础对象集"}
                </Button>
              }
            />
          </CardBody>
        </Card>
      ) : (
        <div className="grid grid-cols-1 xl:grid-cols-2 gap-4">
          {cards.map((card, idx) => {
            const st = runtime[card.id] ?? { loading: false };
            const resolvedOT = resolved.otMap[card.id] || "";
            const otSpec = ontology.objectTypes?.[resolvedOT];
            const propNames = (otSpec?.propertyOrder ?? Object.keys(otSpec?.properties ?? {})).filter(
              (pn) => otSpec?.properties[pn]?.type?.base !== "vector",
            );
            const numericProps = propNames.filter((pn) => {
              const b = otSpec?.properties[pn]?.type?.base;
              return b === "integer" || b === "long" || b === "double" || b === "decimal";
            });
            const groupPropDef = card.groupBy ? otSpec?.properties[card.groupBy] : undefined;
            const isDateGroupProp = groupPropDef?.type?.base === "date" || groupPropDef?.type?.base === "timestamp";
            const metricFieldChoices = card.metricOp === "countDistinct" ? propNames : numericProps;
            const upstreamOptions = objectSetCards.filter((c) => c.id !== card.id);
            const sourceOT = card.sourceCardId ? resolved.otMap[card.sourceCardId] : "";
            const navOptions = sourceOT ? getNavOptions(ontology, sourceOT) : [];

            // Prepare Recharts data for aggregate card
            const aggChartData =
              card.kind === "aggregate" && st.aggregate
                ? (st.aggregate.groups ?? []).map((g, gi) => {
                    const groupVal = card.groupBy ? g.group?.[card.groupBy] : undefined;
                    const rawStr = groupVal !== undefined && groupVal !== null ? String(groupVal) : "";
                    const label =
                      isDateGroupProp && card.dateInterval && rawStr
                        ? rawStr.replace("T", " ").slice(0, 16)
                        : rawStr
                          ? resolveEnumLabel(rawStr, groupPropDef, ontology, locale).label || rawStr
                          : `#${gi + 1}`;
                    const metricVal = Number(g.metrics?.value ?? Object.values(g.metrics ?? {})[0] ?? 0);
                    return { name: label, value: Number.isFinite(metricVal) ? Number(metricVal.toFixed(2)) : 0 };
                  })
                : [];

            // Merge multi-object timeseries into aligned Recharts dataset
            const tsOverlayData = (() => {
              if (card.kind !== "timeseries" || !st.tsSeries || st.tsSeries.length === 0) return [];
              const map = new Map<string, Record<string, string | number>>();
              for (const s of st.tsSeries) {
                for (const pt of s.result.points ?? []) {
                  const key = pt.ts.slice(0, 19).replace("T", " ");
                  const row = map.get(key) ?? { ts: key };
                  row[s.pk] = Number(pt.value.toFixed(2));
                  map.set(key, row);
                }
              }
              return Array.from(map.values()).sort((a, b) => String(a.ts).localeCompare(String(b.ts)));
            })();

            const tsObjList = card.tsObjectType ? tsCandidates[card.tsObjectType] ?? [] : [];

            return (
              <Card key={card.id} className={card.kind === "process_flow" ? "flex flex-col xl:col-span-2" : "flex flex-col"}>
                <CardHeader
                  title={
                    <div className="flex items-center gap-2 flex-wrap">
                      <Badge tone="neutral" mono>#{idx + 1}</Badge>
                      <span style={{ color: "var(--accent)" }}>{renderCardIcon(card.kind)}</span>
                      <input
                        value={card.title}
                        onChange={(e) => updateCard(card.id, { title: e.target.value })}
                        className="bg-transparent font-semibold text-[13px] outline-none border-b border-transparent focus:border-[var(--accent)]"
                        style={{ color: "var(--text-primary)" }}
                      />
                      {resolvedOT && <Badge tone="blue" mono>{resolvedOT}</Badge>}
                      {card.sourceCardId && (
                        <Badge tone="neutral" mono>
                          {t("quiverFormula.dagUpstreamBadge")}: {cards.find((u) => u.id === card.sourceCardId)?.title || card.sourceCardId}
                        </Badge>
                      )}
                      {card.savedObjectSetId && (
                        <Badge tone="ai" mono>
                          {card.savedObjectSetName || card.savedObjectSetId}
                        </Badge>
                      )}
                      {st.objects && (
                        <Badge tone="green">{st.objects.length} {isEn ? "rows" : "条"}</Badge>
                      )}
                    </div>
                  }
                  action={
                    <div className="flex items-center gap-1">
                      {isObjectSetCard(card.kind) && (card.savedObjectSetId || resolved.astMap[card.id]) && (
                        <Button
                          size="xs"
                          icon={<Download size={11} />}
                          onClick={() =>
                            setExportTarget({
                              savedObjectSetId: card.savedObjectSetId,
                              objectSet: card.savedObjectSetId ? undefined : (resolved.astMap[card.id] ?? undefined),
                              label: card.title || resolvedOT || card.id,
                            })
                          }
                          data-testid={`quiver-export-card-${card.id}`}
                        >
                          {t("governedExport.openBtn")}
                        </Button>
                      )}
                      <Button size="xs" icon={<Play size={11} />} loading={st.loading} onClick={() => void executeCard(card)}>
                        {isEn ? "Run" : "计算"}
                      </Button>
                      <Button size="xs" variant="ghost" icon={<Trash2 size={12} />} onClick={() => removeCard(card.id)} />
                    </div>
                  }
                />

                <CardBody className="flex flex-col gap-3">
                  {/* Card-Specific Controls */}
                  {card.kind === "base" && (
                    <div className="grid grid-cols-1 sm:grid-cols-2 gap-2">
                      <div>
                        <FieldLabel>{isEn ? "Object Type" : "对象类型"}</FieldLabel>
                        <Select
                          className="w-full"
                          value={card.objectType || ""}
                          onChange={(e) => {
                            const nextOT = e.target.value;
                            const nextProps = ontology.objectTypes[nextOT]?.properties ?? {};
                            const nextPropNames = Object.keys(nextProps);
                            const nextNumeric = nextPropNames.filter((p) => {
                              const b = nextProps[p]?.type?.base;
                              return b === "integer" || b === "long" || b === "double" || b === "decimal";
                            });
                            setCards((prev) =>
                              prev.map((c) => {
                                if (c.id === card.id) {
                                  return {
                                    ...c,
                                    objectType: nextOT,
                                    savedObjectSetId: undefined,
                                    savedObjectSetName: undefined,
                                  };
                                }
                                if (c.kind === "filter" && c.filterField && !nextProps[c.filterField]) {
                                  return { ...c, filterField: nextPropNames[0] || "", filterValue: "" };
                                }
                                if (c.kind === "aggregate") {
                                  const nextGroup = c.groupBy && !c.groupBy.includes(".") && !nextProps[c.groupBy] ? nextPropNames[0] || "" : c.groupBy;
                                  const nextMetricField =
                                    c.metricField && !nextProps[c.metricField]
                                      ? nextNumeric[0] || nextPropNames[0] || ""
                                      : c.metricField;
                                  return { ...c, groupBy: nextGroup, metricField: nextMetricField };
                                }
                                return c;
                              }),
                            );
                          }}
                        >
                          {objectTypes.map((ot) => (
                            <option key={ot.apiName} value={ot.apiName}>
                              {resolveLabel(ot, locale)} ({ot.apiName})
                            </option>
                          ))}
                        </Select>
                      </div>
                    </div>
                  )}

                  {card.kind === "filter" && (
                    <div className="grid grid-cols-1 sm:grid-cols-4 gap-2">
                      <div className="min-w-0">
                        <FieldLabel>{isEn ? "Source Card" : "上游对象集"}</FieldLabel>
                        <Select
                          className="w-full"
                          value={card.sourceCardId || ""}
                          onChange={(e) => updateCard(card.id, { sourceCardId: e.target.value })}
                        >
                          <option value="">--</option>
                          {upstreamOptions.map((u) => (
                            <option key={u.id} value={u.id}>
                              {u.title} ({resolved.otMap[u.id] || "?"})
                            </option>
                          ))}
                        </Select>
                      </div>
                      <div className="min-w-0">
                        <FieldLabel>{isEn ? "Property" : "过滤属性"}</FieldLabel>
                        <Select
                          className="w-full"
                          value={card.filterField || ""}
                          onChange={(e) => updateCard(card.id, { filterField: e.target.value })}
                        >
                          {propNames.map((p) => (
                            <option key={p} value={p}>
                              {p}
                            </option>
                          ))}
                        </Select>
                      </div>
                      <div className="min-w-0">
                        <FieldLabel>{isEn ? "Operator" : "操作符"}</FieldLabel>
                        <Select
                          className="w-full"
                          value={card.filterOp || "contains"}
                          onChange={(e) => updateCard(card.id, { filterOp: e.target.value as QuiverCardConfig["filterOp"] })}
                        >
                          <option value="eq">=</option>
                          <option value="contains">contains</option>
                          <option value="startsWith">startsWith</option>
                          <option value="gt">&gt;</option>
                          <option value="gte">&gt;=</option>
                          <option value="lt">&lt;</option>
                          <option value="lte">&lt;=</option>
                          <option value="isNull">isNull</option>
                        </Select>
                      </div>
                      <div className="min-w-0">
                        <FieldLabel>{isEn ? "Value" : "匹配值"}</FieldLabel>
                        <Input
                          className="w-full"
                          value={card.filterValue ?? ""}
                          disabled={card.filterOp === "isNull"}
                          onChange={(e) => updateCard(card.id, { filterValue: e.target.value })}
                          placeholder={isEn ? "Leave empty for all" : "留空则不过滤"}
                        />
                      </div>
                    </div>
                  )}

                  {card.kind === "traverse" && (
                    <div className="grid grid-cols-1 sm:grid-cols-2 gap-2">
                      <div>
                        <FieldLabel>{isEn ? "Source Card" : "上游对象集"}</FieldLabel>
                        <Select
                          value={card.sourceCardId || ""}
                          onChange={(e) => {
                            const nextSrc = e.target.value;
                            const nextNavs = resolved.otMap[nextSrc] ? getNavOptions(ontology, resolved.otMap[nextSrc]) : [];
                            updateCard(card.id, { sourceCardId: nextSrc, linkName: nextNavs[0]?.nav || "" });
                          }}
                        >
                          <option value="">--</option>
                          {upstreamOptions.map((u) => (
                            <option key={u.id} value={u.id}>
                              {u.title} ({resolved.otMap[u.id] || "?"})
                            </option>
                          ))}
                        </Select>
                      </div>
                      <div>
                        <FieldLabel>{isEn ? "Link Navigation" : "关系导航 (searchAround)"}</FieldLabel>
                        <Select
                          value={card.linkName || ""}
                          onChange={(e) => updateCard(card.id, { linkName: e.target.value })}
                        >
                          <option value="">--</option>
                          {navOptions.map((n) => (
                            <option key={n.nav} value={n.nav}>
                              {n.label}
                            </option>
                          ))}
                        </Select>
                      </div>
                    </div>
                  )}

                  {card.kind === "set_op" && (
                    <div className="grid grid-cols-1 sm:grid-cols-3 gap-2">
                      <div>
                        <FieldLabel>{isEn ? "Operation" : "集合运算"}</FieldLabel>
                        <Select
                          value={card.setOp || "intersect"}
                          onChange={(e) => updateCard(card.id, { setOp: e.target.value as QuiverCardConfig["setOp"] })}
                        >
                          <option value="intersect">{isEn ? "INTERSECT (∩)" : "交集 INTERSECT (∩)"}</option>
                          <option value="union">{isEn ? "UNION (∪)" : "并集 UNION (∪)"}</option>
                          <option value="subtract">{isEn ? "SUBTRACT (−)" : "差集 SUBTRACT (−)"}</option>
                        </Select>
                      </div>
                      <div>
                        <FieldLabel>{isEn ? "Left Set" : "左侧对象集"}</FieldLabel>
                        <Select
                          value={card.leftCardId || ""}
                          onChange={(e) => updateCard(card.id, { leftCardId: e.target.value })}
                        >
                          <option value="">--</option>
                          {upstreamOptions.map((u) => (
                            <option key={u.id} value={u.id}>
                              {u.title} ({resolved.otMap[u.id] || "?"})
                            </option>
                          ))}
                        </Select>
                      </div>
                      <div>
                        <FieldLabel>{isEn ? "Right Set" : "右侧对象集"}</FieldLabel>
                        <Select
                          value={card.rightCardId || ""}
                          onChange={(e) => updateCard(card.id, { rightCardId: e.target.value })}
                        >
                          <option value="">--</option>
                          {upstreamOptions.map((u) => (
                            <option key={u.id} value={u.id}>
                              {u.title} ({resolved.otMap[u.id] || "?"})
                            </option>
                          ))}
                        </Select>
                      </div>
                    </div>
                  )}

                  {card.kind === "aggregate" && (
                    <div className="grid grid-cols-2 md:grid-cols-3 gap-2">
                      <div className="min-w-0">
                        <FieldLabel>{t("quiver.sourceCard")}</FieldLabel>
                        <Select
                          className="w-full"
                          value={card.sourceCardId || ""}
                          onChange={(e) => updateCard(card.id, { sourceCardId: e.target.value })}
                        >
                          {upstreamOptions.map((u) => (
                            <option key={u.id} value={u.id}>
                              {u.title}
                            </option>
                          ))}
                        </Select>
                      </div>
                      <div className="min-w-0">
                        <FieldLabel>{t("quiver.groupBy")}</FieldLabel>
                        <Select
                          className="w-full"
                          data-testid="quiver-agg-groupby"
                          value={card.groupBy || ""}
                          onChange={(e) => {
                            const nextGroup = e.target.value;
                            const nextBase = nextGroup ? otSpec?.properties[nextGroup]?.type?.base : undefined;
                            updateCard(card.id, {
                              groupBy: nextGroup,
                              dateInterval: nextBase === "date" || nextBase === "timestamp" ? card.dateInterval || "day" : "",
                            });
                          }}
                        >
                          <option value="">({t("quiver.groupTotal")})</option>
                          <optgroup label={t("quiverFormula.ownPropsGroup")}>
                            {propNames.map((p) => (
                              <option key={p} value={p}>
                                {resolveLabel(otSpec?.properties[p], locale, p)}
                              </option>
                            ))}
                          </optgroup>
                          {resolvedOT && getLinkedGroupByOptions(ontology, resolvedOT, locale).length > 0 && (
                            <optgroup label={t("quiverFormula.linkedPropsGroup")}>
                              {getLinkedGroupByOptions(ontology, resolvedOT, locale).map((lp) => (
                                <option key={lp.value} value={lp.value}>
                                  {lp.label}
                                </option>
                              ))}
                            </optgroup>
                          )}
                        </Select>
                      </div>
                      <div>
                        <FieldLabel>{t("quiver.timeBucket")}</FieldLabel>
                        <Select
                          data-testid="quiver-agg-date-interval"
                          disabled={!isDateGroupProp}
                          value={isDateGroupProp ? card.dateInterval || "" : ""}
                          onChange={(e) => updateCard(card.id, { dateInterval: e.target.value as QuiverCardConfig["dateInterval"] })}
                        >
                          <option value="">{t("quiver.bucketExact")}</option>
                          <option value="hour">{t("quiver.bucketHour")}</option>
                          <option value="day">{t("quiver.bucketDay")}</option>
                          <option value="week">{t("quiver.bucketWeek")}</option>
                          <option value="month">{t("quiver.bucketMonth")}</option>
                        </Select>
                      </div>
                      <div>
                        <FieldLabel>{t("quiver.metricOp")}</FieldLabel>
                        <Select
                          data-testid="quiver-agg-metric-op"
                          value={card.metricOp || "count"}
                          onChange={(e) => {
                            const nextOp = e.target.value as QuiverCardConfig["metricOp"];
                            const choices = nextOp === "countDistinct" ? propNames : numericProps;
                            const nextField =
                              nextOp === "count"
                                ? card.metricField
                                : card.metricField && choices.includes(card.metricField)
                                  ? card.metricField
                                  : choices[0] || "";
                            updateCard(card.id, { metricOp: nextOp, metricField: nextField });
                          }}
                        >
                          <option value="count">{t("quiver.metricCount")}</option>
                          <option value="countDistinct">{t("quiver.metricCountDistinct")}</option>
                          <option value="sum">{t("quiver.metricSum")}</option>
                          <option value="avg">{t("quiver.metricAvg")}</option>
                          <option value="min">{t("quiver.metricMin")}</option>
                          <option value="max">{t("quiver.metricMax")}</option>
                          <option value="p50">{t("quiver.metricP50")}</option>
                          <option value="p90">{t("quiver.metricP90")}</option>
                          <option value="p95">{t("quiver.metricP95")}</option>
                          <option value="p99">{t("quiver.metricP99")}</option>
                        </Select>
                      </div>
                      <div>
                        <FieldLabel>{t("quiver.metricField")}</FieldLabel>
                        <Select
                          disabled={(card.metricOp || "count") === "count"}
                          value={card.metricField || ""}
                          onChange={(e) => updateCard(card.id, { metricField: e.target.value })}
                        >
                          <option value="">--</option>
                          {metricFieldChoices.map((p) => (
                            <option key={p} value={p}>
                              {resolveLabel(otSpec?.properties[p], locale, p)}
                            </option>
                          ))}
                        </Select>
                      </div>
                      <div>
                        <FieldLabel>{t("quiver.chartType")}</FieldLabel>
                        <Select
                          value={card.chartType || "bar"}
                          onChange={(e) => updateCard(card.id, { chartType: e.target.value as QuiverCardConfig["chartType"] })}
                        >
                          <option value="bar">{t("quiver.chartBar")}</option>
                          <option value="line">{t("quiver.chartLine")}</option>
                          <option value="area">{t("quiver.chartArea")}</option>
                        </Select>
                      </div>
                    </div>
                  )}

                  {card.kind === "timeseries_formula" && (
                    <div className="flex flex-col gap-2" data-testid={`quiver-ts-formula-card-${card.id}`}>
                      <div className="grid grid-cols-1 sm:grid-cols-3 gap-2">
                        <div className="min-w-0">
                          <FieldLabel>{isEn ? "TimeSeries Property" : "联邦时序属性"}</FieldLabel>
                          <Select
                            className="w-full"
                            value={`${card.tsObjectType || ""}.${card.tsProperty || ""}`}
                            onChange={(e) => {
                              const [ot, prop] = e.target.value.split(".");
                              updateCard(card.id, { tsObjectType: ot, tsProperty: prop, tsObjectPks: [] });
                            }}
                          >
                            {tsProps.length === 0 && (
                              <option value=".">{t("quiverFormula.noSeriesHint")}</option>
                            )}
                            {tsProps.map((tp) => (
                              <option key={tp.label} value={tp.label}>
                                {tp.label}
                              </option>
                            ))}
                          </Select>
                        </div>
                        <div className="min-w-0">
                          <FieldLabel>{t("quiverFormula.operatorLabel")}</FieldLabel>
                          <Select
                            className="w-full"
                            data-testid="quiver-formula-op-select"
                            value={card.formulaOp || "zscoreAnomaly"}
                            onChange={(e) =>
                              updateCard(card.id, { formulaOp: e.target.value as TimeSeriesFormulaStep["op"] })
                            }
                          >
                            <option value="zscoreAnomaly">{t("quiverFormula.opZscoreAnomaly")}</option>
                            <option value="detectAnomalies">{t("quiverFormula.opDetectAnomalies")}</option>
                            <option value="detectWindows">{t("quiverFormula.opDetectWindows")}</option>
                            <option value="rollingMean">{t("quiverFormula.opRollingMean")}</option>
                            <option value="rollingStd">{t("quiverFormula.opRollingStd")}</option>
                            <option value="rollingMin">{t("quiverFormula.opRollingMin")}</option>
                            <option value="rollingMax">{t("quiverFormula.opRollingMax")}</option>
                            <option value="derivative">{t("quiverFormula.opDerivative")}</option>
                            <option value="cumsum">{t("quiverFormula.opCumsum")}</option>
                            <option value="shift">{t("quiverFormula.opShift")}</option>
                            <option value="binaryOp">{t("quiverFormula.opBinaryOp")}</option>
                            <option value="convertUnit">{t("quiverFormula.opConvertUnit")}</option>
                            <option value="forecast">{t("quiverAdvanced.opForecast")}</option>
                          </Select>
                        </div>
                        {(card.formulaOp === "rollingMean" ||
                          card.formulaOp === "rollingStd" ||
                          card.formulaOp === "rollingMin" ||
                          card.formulaOp === "rollingMax" ||
                          !card.formulaOp ||
                          card.formulaOp === "zscoreAnomaly" ||
                          card.formulaOp === "detectAnomalies") && (
                          <div>
                            <FieldLabel>{t("quiverFormula.windowLabel")}</FieldLabel>
                            <Input
                              type="number"
                              min={card.formulaOp === "detectAnomalies" ? 3 : 2}
                              max={200}
                              value={String(card.formulaWindow ?? (card.formulaOp === "detectAnomalies" ? 10 : 5))}
                              onChange={(e) => updateCard(card.id, { formulaWindow: Number(e.target.value) || 5 })}
                            />
                          </div>
                        )}
                        {(!card.formulaOp ||
                          card.formulaOp === "zscoreAnomaly" ||
                          card.formulaOp === "detectAnomalies" ||
                          (card.formulaOp === "detectWindows" && card.formulaDetectMode === "zscore")) && (
                          <div>
                            <FieldLabel>{t("quiverFormula.sigmaLabel")}</FieldLabel>
                            <Input
                              type="number"
                              step="0.1"
                              min={0.5}
                              max={6}
                              value={String(card.formulaSigma ?? (card.formulaOp === "detectAnomalies" ? 3.0 : 2.0))}
                              onChange={(e) => updateCard(card.id, { formulaSigma: Number(e.target.value) || 2.0 })}
                            />
                          </div>
                        )}
                        {card.formulaOp === "detectAnomalies" && (
                          <div>
                            <FieldLabel>{t("quiverFormula.anomalyMethodLabel")}</FieldLabel>
                            <Select
                              className="w-full"
                              value={card.formulaAnomalyMethod || "rolling_zscore"}
                              onChange={(e) =>
                                updateCard(card.id, {
                                  formulaAnomalyMethod: e.target.value as "rolling_zscore" | "rolling_mad",
                                })
                              }
                              data-testid="quiver-formula-anomaly-method"
                            >
                              <option value="rolling_zscore">{t("quiverFormula.methodRollingZscore")}</option>
                              <option value="rolling_mad">{t("quiverFormula.methodRollingMad")}</option>
                            </Select>
                          </div>
                        )}
                        {card.formulaOp === "detectWindows" && (
                          <>
                            <div>
                              <FieldLabel>{t("quiverFormula.detectSourceLabel")}</FieldLabel>
                              <Select
                                value={card.formulaDetectMode || "threshold"}
                                onChange={(e) =>
                                  updateCard(card.id, { formulaDetectMode: e.target.value as "threshold" | "zscore" })
                                }
                                data-testid="quiver-detect-mode-select"
                              >
                                <option value="threshold">{t("quiverFormula.detectSourceThreshold")}</option>
                                <option value="zscore">{t("quiverFormula.detectSourceZscore")}</option>
                              </Select>
                            </div>
                            {(card.formulaDetectMode || "threshold") === "threshold" && (
                              <>
                                <div>
                                  <FieldLabel>{t("quiverFormula.thresholdOpLabel")}</FieldLabel>
                                  <Select
                                    value={card.formulaThresholdOp || "gt"}
                                    onChange={(e) =>
                                      updateCard(card.id, {
                                        formulaThresholdOp: e.target.value as "gt" | "gte" | "lt" | "lte",
                                      })
                                    }
                                    data-testid="quiver-detect-threshold-op"
                                  >
                                    <option value="gt">&gt;</option>
                                    <option value="gte">&gt;=</option>
                                    <option value="lt">&lt;</option>
                                    <option value="lte">&lt;=</option>
                                  </Select>
                                </div>
                                <div>
                                  <FieldLabel>{t("quiverFormula.thresholdValueLabel")}</FieldLabel>
                                  <Input
                                    type="number"
                                    value={String(card.formulaThresholdValue ?? 650)}
                                    onChange={(e) =>
                                      updateCard(card.id, { formulaThresholdValue: Number(e.target.value) })
                                    }
                                    data-testid="quiver-detect-threshold-val"
                                  />
                                </div>
                              </>
                            )}
                            <div>
                              <FieldLabel>{t("quiverFormula.minDurationLabel")}</FieldLabel>
                              <Input
                                value={card.formulaMinDuration ?? "0s"}
                                onChange={(e) => updateCard(card.id, { formulaMinDuration: e.target.value })}
                                placeholder="5m / 1h"
                                data-testid="quiver-detect-min-duration"
                              />
                            </div>
                            <div>
                              <FieldLabel>{t("quiverFormula.maxGapLabel")}</FieldLabel>
                              <Input
                                value={card.formulaMaxGap ?? "0s"}
                                onChange={(e) => updateCard(card.id, { formulaMaxGap: e.target.value })}
                                placeholder="15m / 1h"
                                data-testid="quiver-detect-max-gap"
                              />
                            </div>
                          </>
                        )}
                        {card.formulaOp === "shift" && (
                          <div>
                            <FieldLabel>{t("quiverFormula.shiftLabel")}</FieldLabel>
                            <Input
                              value={card.formulaShift || "1h"}
                              onChange={(e) => updateCard(card.id, { formulaShift: e.target.value })}
                              placeholder="1h / -30m / 1d"
                            />
                          </div>
                        )}
                        {card.formulaOp === "convertUnit" && (
                          <>
                            <div>
                              <FieldLabel>{t("quiverFormula.fromUnitLabel")}</FieldLabel>
                              <Input
                                value={card.formulaFromUnit || "C"}
                                onChange={(e) => updateCard(card.id, { formulaFromUnit: e.target.value })}
                                placeholder="C / m / bar / km/h"
                                data-testid="quiver-convert-from-unit"
                              />
                            </div>
                            <div>
                              <FieldLabel>{t("quiverFormula.toUnitLabel")}</FieldLabel>
                              <Input
                                value={card.formulaToUnit || "F"}
                                onChange={(e) => updateCard(card.id, { formulaToUnit: e.target.value })}
                                placeholder="F / km / psi / kt"
                                data-testid="quiver-convert-to-unit"
                              />
                            </div>
                          </>
                        )}
                        {card.formulaOp === "forecast" && (
                          <div className="col-span-1 sm:col-span-3 grid grid-cols-2 sm:grid-cols-4 gap-2" data-testid="quiver-forecast-controls">
                            <div>
                              <FieldLabel>{t("quiverAdvanced.forecastMethodLabel")}</FieldLabel>
                              <Select
                                className="w-full"
                                value={card.formulaForecastMethod || "linear"}
                                onChange={(e) =>
                                  updateCard(card.id, {
                                    formulaForecastMethod: e.target.value as "linear" | "holt_winters",
                                  })
                                }
                                data-testid="quiver-forecast-method-select"
                              >
                                <option value="linear">{t("quiverAdvanced.forecastLinear")}</option>
                                <option value="holt_winters">{t("quiverAdvanced.forecastHoltWinters")}</option>
                              </Select>
                            </div>
                            <div>
                              <FieldLabel>{t("quiverAdvanced.forecastHorizonLabel")}</FieldLabel>
                              <Input
                                type="number"
                                min={1}
                                max={365}
                                value={String(card.formulaHorizonSteps ?? 12)}
                                onChange={(e) =>
                                  updateCard(card.id, {
                                    formulaHorizonSteps: Math.max(1, Math.min(365, Number(e.target.value) || 12)),
                                  })
                                }
                                data-testid="quiver-forecast-horizon-input"
                              />
                            </div>
                            <div>
                              <FieldLabel>{t("quiverAdvanced.forecastPeriodLabel")}</FieldLabel>
                              <Input
                                type="number"
                                min={0}
                                max={168}
                                value={String(card.formulaPeriodSteps ?? 0)}
                                onChange={(e) =>
                                  updateCard(card.id, { formulaPeriodSteps: Math.max(0, Number(e.target.value) || 0) })
                                }
                              />
                            </div>
                            <div>
                              <FieldLabel>{t("quiverAdvanced.forecastDampingLabel")}</FieldLabel>
                              <Input
                                type="number"
                                step="0.05"
                                min={0}
                                max={1}
                                value={String(card.formulaDamping ?? 0)}
                                onChange={(e) => updateCard(card.id, { formulaDamping: Number(e.target.value) || 0 })}
                              />
                            </div>
                          </div>
                        )}
                        {card.formulaOp === "binaryOp" && (
                          <div>
                            <FieldLabel>{t("quiverFormula.binaryOpLabel")}</FieldLabel>
                            <Select
                              value={card.formulaBinaryOp || "sub"}
                              onChange={(e) =>
                                updateCard(card.id, {
                                  formulaBinaryOp: e.target.value as "add" | "sub" | "mul" | "div",
                                })
                              }
                            >
                              <option value="add">{t("quiverFormula.binAdd")}</option>
                              <option value="sub">{t("quiverFormula.binSub")}</option>
                              <option value="mul">{t("quiverFormula.binMul")}</option>
                              <option value="div">{t("quiverFormula.binDiv")}</option>
                            </Select>
                          </div>
                        )}
                      </div>
                    </div>
                  )}

                  {card.kind === "timeseries_rollup" && (() => {
                    const rollupOT = resolvedOT || card.tsObjectType || "";
                    const rollupOTSpec = rollupOT ? ontology.objectTypes?.[rollupOT] : undefined;
                    const rollupTsProps = Object.values(rollupOTSpec?.properties ?? {}).filter(
                      (p) => p.type?.base === "timeseries",
                    );
                    const rollupScalarProps = Object.values(rollupOTSpec?.properties ?? {}).filter(
                      (p) =>
                        !p.derived &&
                        !p.cipher &&
                        !p.type?.elem &&
                        ["string", "integer", "long", "boolean", "date"].includes(p.type?.base ?? ""),
                    );
                    return (
                      <div
                        className="grid grid-cols-1 sm:grid-cols-5 items-end gap-2"
                        data-testid={`quiver-ts-rollup-config-${card.id}`}
                      >
                        <div>
                          <FieldLabel>{t("quiverRollup.sourceObjectSetLabel")}</FieldLabel>
                          <Select
                            className="w-full"
                            value={card.sourceCardId || ""}
                            onChange={(e) => updateCard(card.id, { sourceCardId: e.target.value || undefined })}
                          >
                            <option value="">{rollupOT || "--"}</option>
                            {upstreamOptions.map((u) => (
                              <option key={u.id} value={u.id}>
                                {u.title} ({resolved.otMap[u.id] || "?"})
                              </option>
                            ))}
                          </Select>
                        </div>
                        <div>
                          <FieldLabel>{t("quiverRollup.propertyLabel")}</FieldLabel>
                          <Select
                            className="w-full"
                            value={card.tsProperty || rollupTsProps[0]?.apiName || ""}
                            onChange={(e) => updateCard(card.id, { tsProperty: e.target.value })}
                            data-testid="quiver-rollup-prop-select"
                          >
                            {rollupTsProps.length === 0 && (
                              <option value="">{t("quiverFormula.noSeriesHint")}</option>
                            )}
                            {rollupTsProps.map((p) => (
                              <option key={p.apiName} value={p.apiName}>
                                {p.apiName}
                              </option>
                            ))}
                          </Select>
                        </div>
                        <div>
                          <FieldLabel>{t("quiverRollup.intervalLabel")}</FieldLabel>
                          <Select
                            className="w-full"
                            value={card.tsInterval || "1h"}
                            onChange={(e) => updateCard(card.id, { tsInterval: e.target.value })}
                            data-testid="quiver-rollup-interval-select"
                          >
                            <option value="1m">1m</option>
                            <option value="5m">5m</option>
                            <option value="15m">15m</option>
                            <option value="1h">1h</option>
                            <option value="6h">6h</option>
                            <option value="1d">1d</option>
                          </Select>
                        </div>
                        <div>
                          <FieldLabel>{t("quiverRollup.perObjectAggLabel")}</FieldLabel>
                          <Select
                            className="w-full"
                            value={card.rollupPerObjectAgg || "avg"}
                            onChange={(e) =>
                              updateCard(card.id, {
                                rollupPerObjectAgg: e.target.value as QuiverCardConfig["rollupPerObjectAgg"],
                              })
                            }
                            data-testid="quiver-rollup-agg-select"
                          >
                            <option value="avg">avg</option>
                            <option value="min">min</option>
                            <option value="max">max</option>
                            <option value="sum">sum</option>
                            <option value="last">last</option>
                          </Select>
                        </div>
                        <div>
                          <FieldLabel>{t("quiverRollup.groupByLabel")}</FieldLabel>
                          <Select
                            className="w-full"
                            value={card.rollupGroupBy || ""}
                            onChange={(e) => updateCard(card.id, { rollupGroupBy: e.target.value })}
                            data-testid="quiver-rollup-groupby-select"
                          >
                            <option value="">{t("quiverRollup.groupByNone")}</option>
                            {rollupScalarProps.map((p) => (
                              <option key={p.apiName} value={p.apiName}>
                                {p.apiName}
                              </option>
                            ))}
                          </Select>
                        </div>
                      </div>
                    );
                  })()}

                  {card.kind === "timeseries" && (
                    <div className="flex flex-col gap-2">
                      <div className="grid grid-cols-1 sm:grid-cols-3 gap-2">
                        <div>
                          <FieldLabel>{isEn ? "TimeSeries Property" : "联邦时序属性"}</FieldLabel>
                          <Select
                            value={`${card.tsObjectType || ""}.${card.tsProperty || ""}`}
                            onChange={(e) => {
                              const [ot, prop] = e.target.value.split(".");
                              updateCard(card.id, { tsObjectType: ot, tsProperty: prop, tsObjectPks: [] });
                            }}
                          >
                            {tsProps.length === 0 && (
                              <option value=".">{isEn ? "No timeseries property" : "当前本体无时序属性"}</option>
                            )}
                            {tsProps.map((tp) => (
                              <option key={tp.label} value={tp.label}>
                                {tp.label}
                              </option>
                            ))}
                          </Select>
                        </div>
                        <div>
                          <FieldLabel>{isEn ? "Interval" : "采样窗口"}</FieldLabel>
                          <Select
                            value={card.tsInterval || "1h"}
                            onChange={(e) => updateCard(card.id, { tsInterval: e.target.value })}
                          >
                            <option value="15m">15m</option>
                            <option value="1h">1h</option>
                            <option value="6h">6h</option>
                            <option value="1d">1d</option>
                          </Select>
                        </div>
                        <div>
                          <FieldLabel>{isEn ? "Downsample Agg" : "降采样聚合"}</FieldLabel>
                          <Select
                            value={card.tsAgg || "avg"}
                            onChange={(e) => updateCard(card.id, { tsAgg: e.target.value as QuiverCardConfig["tsAgg"] })}
                          >
                            <option value="avg">avg</option>
                            <option value="max">max</option>
                            <option value="min">min</option>
                            <option value="last">last</option>
                            <option value="raw">raw</option>
                          </Select>
                        </div>
                      </div>
                      {tsObjList.length > 0 && (
                        <div className="flex flex-wrap items-center gap-1.5">
                          <span className="text-[11px]" style={{ color: "var(--text-muted)" }}>
                            {isEn ? "Overlay Objects:" : "叠加对比对象："}
                          </span>
                          {tsObjList.slice(0, 8).map((o) => {
                            const selected = (card.tsObjectPks ?? []).includes(o.pk);
                            return (
                              <button
                                key={o.pk}
                                type="button"
                                onClick={() => {
                                  const cur = card.tsObjectPks ?? [];
                                  const next = selected ? cur.filter((x) => x !== o.pk) : [...cur, o.pk].slice(0, 5);
                                  updateCard(card.id, { tsObjectPks: next });
                                }}
                                className="rounded-md px-2 py-0.5 text-[11px] font-mono border transition-colors"
                                style={
                                  selected
                                    ? { background: "var(--accent)", color: "#fff", borderColor: "var(--accent)" }
                                    : { borderColor: "var(--border-subtle)", color: "var(--text-secondary)" }
                                }
                              >
                                {o.pk}
                              </button>
                            );
                          })}
                        </div>
                      )}
                    </div>
                  )}

                  {card.kind === "timeseries_correlate" && (
                    <div className="grid grid-cols-1 sm:grid-cols-6 items-end gap-2" data-testid={`quiver-ts-correlate-config-${card.id}`}>
                      <div className="sm:col-span-2">
                        <FieldLabel>{t("quiverAdvanced.correlateLeftLabel")}</FieldLabel>
                        <Select
                          className="w-full"
                          value={`${card.tsObjectType || ""}.${card.tsProperty || ""}`}
                          onChange={(e) => {
                            const [ot, prop] = e.target.value.split(".");
                            updateCard(card.id, { tsObjectType: ot, tsProperty: prop, tsObjectPks: [] });
                          }}
                        >
                          {tsProps.map((tp) => (
                            <option key={`l-${tp.label}`} value={tp.label}>{tp.label}</option>
                          ))}
                        </Select>
                      </div>
                      <div>
                        <FieldLabel>{t("quiverAdvanced.correlateLeftPkLabel")}</FieldLabel>
                        <Input
                          value={card.tsObjectPks?.[0] || ""}
                          onChange={(e) => updateCard(card.id, { tsObjectPks: e.target.value ? [e.target.value] : [] })}
                          placeholder={tsObjList[0]?.pk || "PK"}
                          data-testid="quiver-correlate-left-pk"
                        />
                      </div>
                      <div className="sm:col-span-2">
                        <FieldLabel>{t("quiverAdvanced.correlateRightLabel")}</FieldLabel>
                        <Select
                          className="w-full"
                          value={`${card.correlateRightObjectType || ""}.${card.correlateRightProperty || ""}`}
                          onChange={(e) => {
                            const [ot, prop] = e.target.value.split(".");
                            updateCard(card.id, { correlateRightObjectType: ot, correlateRightProperty: prop });
                          }}
                        >
                          {tsProps.map((tp) => (
                            <option key={`r-${tp.label}`} value={tp.label}>{tp.label}</option>
                          ))}
                        </Select>
                      </div>
                      <div>
                        <FieldLabel>{t("quiverAdvanced.correlateMaxLagLabel")}</FieldLabel>
                        <Input
                          type="number"
                          min={0}
                          max={120}
                          value={String(card.correlateMaxLag ?? 12)}
                          onChange={(e) =>
                            updateCard(card.id, { correlateMaxLag: Math.max(0, Math.min(120, Number(e.target.value) || 0)) })
                          }
                          data-testid="quiver-correlate-max-lag"
                        />
                      </div>
                      <label className="sm:col-span-6 inline-flex items-center gap-1.5 text-[11.5px] cursor-pointer" style={{ color: "var(--text-secondary)" }}>
                        <input
                          type="checkbox"
                          checked={Boolean(card.correlateAllowCrossDimension)}
                          onChange={(e) => updateCard(card.id, { correlateAllowCrossDimension: e.target.checked })}
                          data-testid="quiver-correlate-allow-cross-dim"
                        />
                        <span>{t("quiverAdvanced.correlateAllowCrossDim")}</span>
                      </label>
                    </div>
                  )}

                  {card.kind === "process_flow" && (() => {
                    const pfOT = resolvedOT || card.objectType || "";
                    const pfOTSpec = pfOT ? ontology.objectTypes?.[pfOT] : undefined;
                    const pfNavs = pfOT ? getNavOptions(ontology, pfOT) : [];
                    const stage2OTSpec = card.processStage2ObjectType
                      ? ontology.objectTypes?.[card.processStage2ObjectType]
                      : undefined;
                    const stage2EnumProps = Object.values(stage2OTSpec?.properties ?? {}).filter((p) => {
                      if (p.derived || p.type?.base !== "string" || p.type?.elem) return false;
                      if (stage2OTSpec?.stateMachine?.property === p.apiName) return true;
                      return (p.constraints?.enum?.length ?? 0) > 0;
                    });
                    const pfEnumProps = Object.values(pfOTSpec?.properties ?? {}).filter((p) => {
                      if (p.derived || p.type?.base !== "string" || p.type?.elem) return false;
                      if (pfOTSpec?.stateMachine?.property === p.apiName) return true;
                      if ((p.constraints?.enum?.length ?? 0) > 0) return true;
                      const vt = p.valueType ? ontology.valueTypes?.[p.valueType] : undefined;
                      return (vt?.constraints?.enum?.length ?? 0) > 0;
                    });
                    return (
                      <div className="flex flex-col gap-2" data-testid={`quiver-process-flow-config-${card.id}`}>
                        <div className="grid grid-cols-1 sm:grid-cols-4 items-end gap-2">
                          <div>
                            <FieldLabel>{t("processFlow.sourceObjectSetLabel")}</FieldLabel>
                            <Select
                              className="w-full"
                              value={card.sourceCardId || ""}
                              onChange={(e) => updateCard(card.id, { sourceCardId: e.target.value || undefined })}
                            >
                              <option value="">{card.objectType || "--"}</option>
                              {upstreamOptions.map((u) => (
                                <option key={u.id} value={u.id}>
                                  {u.title} ({resolved.otMap[u.id] || "?"})
                                </option>
                              ))}
                            </Select>
                          </div>
                          <div>
                            <FieldLabel>{t("appBuilder.builderProcessFlowStateProp")}</FieldLabel>
                            <Select
                              className="w-full"
                              value={card.processStateProperty || ""}
                              onChange={(e) => updateCard(card.id, { processStateProperty: e.target.value })}
                            >
                              <option value="">{t("appBuilder.builderProcessFlowStateAuto")}</option>
                              {pfEnumProps.map((p) => (
                                <option key={p.apiName} value={p.apiName}>
                                  {p.apiName}
                                </option>
                              ))}
                            </Select>
                          </div>
                          <div>
                            <FieldLabel>{t("appBuilder.builderProcessFlowSla")}</FieldLabel>
                            <Input
                              type="number"
                              min={1}
                              className="w-full"
                              value={String(card.processSlaSeconds ?? 3600)}
                              onChange={(e) =>
                                updateCard(card.id, { processSlaSeconds: Math.max(1, Number(e.target.value) || 3600) })
                              }
                            />
                          </div>
                          <div>
                            <FieldLabel>{t("appBuilder.builderProcessFlowWindowDays")}</FieldLabel>
                            <Input
                              type="number"
                              min={1}
                              max={365}
                              className="w-full"
                              value={String(card.processWindowDays ?? 90)}
                              onChange={(e) =>
                                updateCard(card.id, { processWindowDays: Math.max(1, Number(e.target.value) || 90) })
                              }
                            />
                          </div>
                        </div>
                        <div className="grid grid-cols-1 sm:grid-cols-3 items-end gap-2">
                          <div>
                            <FieldLabel>{t("processRootCause.interlinkedStage2Label")}</FieldLabel>
                            <Select
                              className="w-full"
                              value={card.processStage2Link || ""}
                              onChange={(e) => {
                                const nav = e.target.value;
                                const match = pfNavs.find((n) => n.nav === nav);
                                updateCard(card.id, {
                                  processStage2Link: nav || undefined,
                                  processStage2ObjectType: match?.target || undefined,
                                  processStage2StateProperty:
                                    match?.target ? ontology.objectTypes?.[match.target]?.stateMachine?.property || "" : undefined,
                                });
                              }}
                              data-testid="quiver-process-stage2-select"
                            >
                              <option value="">{t("processRootCause.interlinkedNone")}</option>
                              {pfNavs.map((n) => (
                                <option key={n.nav} value={n.nav}>
                                  {n.label}
                                </option>
                              ))}
                            </Select>
                          </div>
                          {card.processStage2Link && (
                            <div>
                              <FieldLabel>{t("processRootCause.interlinkedStage2StateLabel")}</FieldLabel>
                              <Select
                                className="w-full"
                                value={card.processStage2StateProperty || ""}
                                onChange={(e) => updateCard(card.id, { processStage2StateProperty: e.target.value })}
                              >
                                <option value="">{t("appBuilder.builderProcessFlowStateAuto")}</option>
                                {stage2EnumProps.map((p) => (
                                  <option key={p.apiName} value={p.apiName}>
                                    {p.apiName}
                                  </option>
                                ))}
                              </Select>
                            </div>
                          )}
                          <div className={card.processStage2Link ? "" : "sm:col-span-2"}>
                            <FieldLabel>{t("processRootCause.rootCauseDimsLabel")}</FieldLabel>
                            <Input
                              value={card.processRootCauseDims || ""}
                              onChange={(e) => updateCard(card.id, { processRootCauseDims: e.target.value })}
                              placeholder={t("processRootCause.rootCauseDimsPlaceholder")}
                              data-testid="quiver-process-root-cause-input"
                            />
                          </div>
                        </div>
                      </div>
                    );
                  })()}

                  {st.error && <Callout tone="danger">{st.error}</Callout>}

                  {/* Live Results Renderer */}
                  {st.loading ? (
                    <div className="py-8 flex justify-center">
                      <Spinner label={isEn ? "Evaluating ObjectSet..." : "正在实时计算..."} />
                    </div>
                  ) : isObjectSetCard(card.kind) ? (
                    <div className="overflow-x-auto border rounded-lg" style={{ borderColor: "var(--border-subtle)" }}>
                      <table className="w-full text-[12px] border-collapse">
                        <thead>
                          <tr style={{ background: "var(--bg-subtle)", color: "var(--text-muted)" }}>
                            <th className="text-left px-2.5 py-1.5 font-medium">PK</th>
                            {propNames.slice(0, 4).map((col) => (
                              <th key={col} className="text-left px-2.5 py-1.5 font-medium">
                                {col}
                              </th>
                            ))}
                          </tr>
                        </thead>
                        <tbody>
                          {(st.objects ?? []).slice(0, 6).map((obj) => (
                            <tr
                              key={`${obj.type}:${obj.pk}`}
                              className="border-t"
                              style={{ borderColor: "var(--border-subtle)" }}
                            >
                              <td className="px-2.5 py-1.5 font-mono font-medium" style={{ color: "var(--accent)" }}>
                                {obj.pk}
                              </td>
                              {propNames.slice(0, 4).map((col) => {
                                const prop = card.objectType ? ontology.objectTypes[card.objectType]?.properties?.[col] : undefined;
                                const cellVal = obj.properties?.[col];
                                return (
                                  <td key={col} className="px-2.5 py-1.5 truncate max-w-[160px]" style={{ color: "var(--text-primary)" }}>
                                    {prop?.renderHints ? (
                                      <FormattedPropertyValue
                                        value={cellVal}
                                        property={prop}
                                        ontology={ontology}
                                        locale={locale}
                                      />
                                    ) : cellVal === null || cellVal === undefined ? (
                                      "—"
                                    ) : typeof cellVal === "object" ? (
                                      JSON.stringify(cellVal)
                                    ) : (
                                      String(cellVal)
                                    )}
                                  </td>
                                );
                              })}
                            </tr>
                          ))}
                          {(!st.objects || st.objects.length === 0) && (
                            <tr>
                              <td colSpan={5} className="px-3 py-5 text-center" style={{ color: "var(--text-muted)" }}>
                                {isEn ? "No matching objects (click Run to evaluate)" : "暂无匹配对象（点击「计算」实时执行）"}
                              </td>
                            </tr>
                          )}
                        </tbody>
                      </table>
                    </div>
                  ) : card.kind === "aggregate" ? (
                    <div className="h-[220px] w-full">
                      {aggChartData.length === 0 ? (
                        <div className="h-full flex items-center justify-center text-[12px]" style={{ color: "var(--text-muted)" }}>
                          {isEn ? "Click Run to compute aggregation chart" : "点击「计算」生成实时聚合图表"}
                        </div>
                      ) : (
                        <ResponsiveContainer width="100%" height="100%">
                          {card.chartType === "line" ? (
                            <LineChart data={aggChartData}>
                              <CartesianGrid strokeDasharray="3 3" stroke="var(--border-subtle)" />
                              <XAxis dataKey="name" tick={{ fontSize: 11 }} />
                              <YAxis tick={{ fontSize: 11 }} />
                              <Tooltip />
                              <Line type="monotone" dataKey="value" stroke="#2563eb" strokeWidth={2} dot={{ r: 3 }} />
                            </LineChart>
                          ) : card.chartType === "area" ? (
                            <AreaChart data={aggChartData}>
                              <CartesianGrid strokeDasharray="3 3" stroke="var(--border-subtle)" />
                              <XAxis dataKey="name" tick={{ fontSize: 11 }} />
                              <YAxis tick={{ fontSize: 11 }} />
                              <Tooltip />
                              <Area type="monotone" dataKey="value" stroke="#2563eb" fill="#2563eb" fillOpacity={0.2} />
                            </AreaChart>
                          ) : (
                            <BarChart data={aggChartData}>
                              <CartesianGrid strokeDasharray="3 3" stroke="var(--border-subtle)" />
                              <XAxis dataKey="name" tick={{ fontSize: 11 }} />
                              <YAxis tick={{ fontSize: 11 }} />
                              <Tooltip />
                              <Bar dataKey="value" fill="#2563eb" radius={[4, 4, 0, 0]} />
                            </BarChart>
                          )}
                        </ResponsiveContainer>
                      )}
                    </div>
                  ) : card.kind === "timeseries_formula" ? (
                    (() => {
                      const derived = st.tsFormula?.series?.find((s) => s.alias === "derived");
                      const primary = st.tsFormula?.series?.find((s) => s.alias === "primary");
                      const activeFormulaPk = card.tsObjectPks?.[0] || tsObjList[0]?.pk || "";
                      const chartRows = (derived?.points ?? []).map((pt, i) => ({
                        ts: pt.ts.slice(5, 16).replace("T", " "),
                        primary: primary?.points?.[i]?.value,
                        derived: pt.forecast ? undefined : Number(pt.value.toFixed(4)),
                        forecast: pt.forecast ? Number(pt.value.toFixed(4)) : undefined,
                        lower80: pt.lower80 != null ? Number(pt.lower80.toFixed(4)) : undefined,
                        upper80: pt.upper80 != null ? Number(pt.upper80.toFixed(4)) : undefined,
                        lower95: pt.lower95 != null ? Number(pt.lower95.toFixed(4)) : undefined,
                        upper95: pt.upper95 != null ? Number(pt.upper95.toFixed(4)) : undefined,
                        upperBand: pt.upperBand != null ? Number(pt.upperBand.toFixed(4)) : undefined,
                        lowerBand: pt.lowerBand != null ? Number(pt.lowerBand.toFixed(4)) : undefined,
                        anomalyValue: pt.anomaly ? Number(pt.value.toFixed(4)) : undefined,
                      }));
                      return (
                        <div className="flex flex-col gap-2">
                          {derived && (derived.op === "zscoreAnomaly" || derived.op === "detectAnomalies") && (
                            <div className="flex flex-wrap items-center gap-2">
                              <Badge tone={(derived.anomalyCount ?? 0) > 0 ? "red" : "green"} data-testid="quiver-formula-anomaly-badge">
                                {t("quiverFormula.anomaliesBadge", { count: derived.anomalyCount ?? 0 })}
                              </Badge>
                              {derived.dimension && (
                                <Badge tone="neutral" mono>
                                  {t("quiverFormula.dimensionBadge", { dimension: derived.dimension })}
                                  {derived.unit ? ` (${derived.unit})` : ""}
                                </Badge>
                              )}
                            </div>
                          )}
                          {derived && derived.op === "forecast" && (
                            <div className="flex items-center gap-2">
                              <Badge tone="ai" mono data-testid="quiver-forecast-ci-badge">
                                {t("quiverAdvanced.forecastCiBadge")}
                              </Badge>
                            </div>
                          )}
                          <div className="h-[220px] w-full">
                            {chartRows.length === 0 ? (
                              <div className="h-full flex items-center justify-center text-[12px]" style={{ color: "var(--text-muted)" }}>
                                {t("quiverFormula.emptyHint")}
                              </div>
                            ) : (
                              <ResponsiveContainer width="100%" height="100%">
                                <LineChart data={chartRows}>
                                  <CartesianGrid strokeDasharray="3 3" stroke="var(--border-subtle)" />
                                  <XAxis dataKey="ts" tick={{ fontSize: 10 }} />
                                  <YAxis tick={{ fontSize: 11 }} />
                                  <Tooltip />
                                  <Legend />
                                  {primary && card.formulaOp !== "zscoreAnomaly" && card.formulaOp !== "detectAnomalies" && card.formulaOp !== "forecast" && (
                                    <Line type="monotone" dataKey="primary" stroke="#94a3b8" strokeDasharray="4 4" strokeWidth={1.5} dot={false} />
                                  )}
                                  <Line type="monotone" dataKey="derived" stroke="#2563eb" strokeWidth={2} dot={false} connectNulls />
                                  {card.formulaOp === "forecast" && (
                                    <>
                                      <Line type="monotone" dataKey="forecast" stroke="#a855f7" strokeDasharray="5 3" strokeWidth={2.2} dot={{ r: 2.5 }} />
                                      <Line type="monotone" dataKey="upper80" stroke="#38bdf8" strokeDasharray="2 2" strokeWidth={1.2} dot={false} />
                                      <Line type="monotone" dataKey="lower80" stroke="#38bdf8" strokeDasharray="2 2" strokeWidth={1.2} dot={false} />
                                      <Line type="monotone" dataKey="upper95" stroke="#64748b" strokeDasharray="3 3" strokeWidth={1} dot={false} />
                                      <Line type="monotone" dataKey="lower95" stroke="#64748b" strokeDasharray="3 3" strokeWidth={1} dot={false} />
                                    </>
                                  )}
                                  {(card.formulaOp === "zscoreAnomaly" || card.formulaOp === "detectAnomalies" || card.formulaOp === "detectWindows") && (
                                    <>
                                      {(card.formulaOp === "zscoreAnomaly" || card.formulaOp === "detectAnomalies") && (
                                        <>
                                          <Line type="monotone" dataKey="upperBand" stroke="#f59e0b" strokeDasharray="3 3" strokeWidth={1.2} dot={false} />
                                          <Line type="monotone" dataKey="lowerBand" stroke="#f59e0b" strokeDasharray="3 3" strokeWidth={1.2} dot={false} />
                                        </>
                                      )}
                                      <Line type="monotone" dataKey="anomalyValue" stroke="#dc2626" strokeWidth={0} dot={{ r: 5, fill: "#dc2626" }} />
                                    </>
                                  )}
                                </LineChart>
                              </ResponsiveContainer>
                            )}
                          </div>
                          {derived &&
                            (derived.op === "detectWindows" ||
                              derived.op === "detectAnomalies" ||
                              ((derived.detectedWindows ?? derived.windows)?.length ?? 0) > 0) && (
                            <QuiverDetectedWindowsTable
                              session={session}
                              windows={derived.detectedWindows ?? derived.windows ?? []}
                              truncated={derived.windowsTruncated}
                              unit={derived.unit}
                            />
                          )}
                          {card.tsObjectType && activeFormulaPk && (
                            <QuiverEventsOverlayPanel
                              session={session}
                              objectType={card.tsObjectType}
                              pk={activeFormulaPk}
                            />
                          )}
                        </div>
                      );
                    })()
                  ) : card.kind === "timeseries_rollup" ? (
                    <QuiverFleetRollupCardView result={st.tsRollup} cardId={card.id} />
                  ) : card.kind === "timeseries_correlate" ? (
                    <QuiverCorrelateCardView result={st.tsCorrelate} cardId={card.id} />
                  ) : card.kind === "process_flow" ? (
                    <ProcessFlowDiagram
                      ontology={ontology}
                      data={st.processFlow ?? null}
                      loading={st.loading}
                      error={st.error ?? null}
                      compact
                    />
                  ) : (
                    <div className="flex flex-col gap-2">
                      <div className="h-[220px] w-full">
                        {tsOverlayData.length === 0 ? (
                          <div className="h-full flex items-center justify-center text-[12px]" style={{ color: "var(--text-muted)" }}>
                            {isEn
                              ? "Select 2+ objects and click Run to overlay federated timeseries curves"
                              : "点击「计算」叠加多对象联邦时序遥测曲线"}
                          </div>
                        ) : (
                          <ResponsiveContainer width="100%" height="100%">
                            <LineChart data={tsOverlayData}>
                              <CartesianGrid strokeDasharray="3 3" stroke="var(--border-subtle)" />
                              <XAxis dataKey="ts" tick={{ fontSize: 10 }} />
                              <YAxis tick={{ fontSize: 11 }} />
                              <Tooltip />
                              <Legend />
                              {(st.tsSeries ?? []).map((s, si) => (
                                <Line
                                  key={s.pk}
                                  type="monotone"
                                  dataKey={s.pk}
                                  stroke={CHART_COLORS[si % CHART_COLORS.length]}
                                  strokeWidth={2}
                                  dot={false}
                                />
                              ))}
                            </LineChart>
                          </ResponsiveContainer>
                        )}
                      </div>
                      {card.tsObjectType && (card.tsObjectPks?.[0] || st.tsSeries?.[0]?.pk) && (
                        <QuiverEventsOverlayPanel
                          session={session}
                          objectType={card.tsObjectType}
                          pk={card.tsObjectPks?.[0] || st.tsSeries?.[0]?.pk}
                        />
                      )}
                    </div>
                  )}
                </CardBody>
              </Card>
            );
          })}
        </div>
      )}

      {/* Server Board Share & ACL Modal */}
      <Modal
        open={shareOpen}
        onClose={() => setShareOpen(false)}
        title={t("appBuilder.quiverShareModalTitle")}
        subtitle={t("appBuilder.quiverShareModalSubtitle")}
        width={560}
        footer={
          <>
            <Button size="sm" onClick={() => setShareOpen(false)}>
              {t("common.cancel")}
            </Button>
            <Button
              size="sm"
              variant="primary"
              icon={<Save size={13} />}
              loading={shareBusy}
              onClick={() => void handleSaveShares()}
              data-testid="quiver-share-save-btn"
            >
              {t("appBuilder.quiverSaveSharesBtn")}
            </Button>
          </>
        }
      >
        <div className="flex flex-col gap-3.5" data-testid="quiver-share-modal">
          <div>
            <FieldLabel>{t("appBuilder.quiverVisibilityLabel")}</FieldLabel>
            <Select
              value={shareVis}
              onChange={(e) => setShareVis(e.target.value as "PRIVATE" | "SHARED" | "ORG")}
              className="w-full"
              data-testid="quiver-share-visibility"
            >
              <option value="PRIVATE">{t("appBuilder.quiverVisPrivate")}</option>
              <option value="SHARED">{t("appBuilder.quiverVisShared")}</option>
              <option value="ORG">{t("appBuilder.quiverVisOrg")}</option>
            </Select>
          </div>

          <div className="grid grid-cols-12 gap-2 items-end">
            <div className="col-span-3">
              <FieldLabel>{t("common.type")}</FieldLabel>
              <Select
                value={newPrincipalKind}
                onChange={(e) => setNewPrincipalKind(e.target.value as "USER" | "GROUP")}
                className="w-full"
              >
                <option value="USER">{t("appBuilder.quiverPrincipalKindUser")}</option>
                <option value="GROUP">{t("appBuilder.quiverPrincipalKindGroup")}</option>
              </Select>
            </div>
            <div className="col-span-5">
              <FieldLabel>{t("common.name")}</FieldLabel>
              <Input
                value={newPrincipalId}
                onChange={(e) => setNewPrincipalId(e.target.value)}
                placeholder={t("appBuilder.quiverPrincipalPlaceholder")}
                className="w-full"
                data-testid="quiver-share-principal-input"
              />
            </div>
            <div className="col-span-2">
              <FieldLabel>{t("common.status")}</FieldLabel>
              <Select
                value={newRole}
                onChange={(e) => setNewRole(e.target.value as "VIEWER" | "EDITOR" | "OWNER")}
                className="w-full"
              >
                <option value="VIEWER">{resolveEnumLabel("VIEWER", undefined, ontology, locale).label}</option>
                <option value="EDITOR">{resolveEnumLabel("EDITOR", undefined, ontology, locale).label}</option>
                <option value="OWNER">{resolveEnumLabel("OWNER", undefined, ontology, locale).label}</option>
              </Select>
            </div>
            <div className="col-span-2">
              <Button
                size="sm"
                icon={<Plus size={12} />}
                onClick={addShareGrant}
                disabled={!newPrincipalId.trim()}
                className="w-full"
                data-testid="quiver-share-add-btn"
              >
                {t("appBuilder.quiverAddGrantBtn")}
              </Button>
            </div>
          </div>

          <div className="flex flex-col gap-1.5 border rounded-lg p-2.5" style={{ borderColor: "var(--border-subtle)" }}>
            {shares.length === 0 ? (
              <div className="text-[12px] py-2 text-center" style={{ color: "var(--text-muted)" }}>
                {t("appBuilder.quiverNoSharesHint")}
              </div>
            ) : (
              shares.map((sh) => (
                <div
                  key={`${sh.principalKind}:${sh.principalId}`}
                  className="flex items-center justify-between gap-2 rounded-md px-2.5 py-1.5"
                  style={{ background: "var(--bg-subtle)" }}
                >
                  <div className="flex items-center gap-2 min-w-0">
                    <Badge tone="neutral">{sh.principalKind === "GROUP" ? t("appBuilder.quiverPrincipalKindGroup") : t("appBuilder.quiverPrincipalKindUser")}</Badge>
                    <span className="font-mono text-[12px] font-medium truncate">{sh.principalId}</span>
                    <Badge tone={sh.role === "OWNER" ? "amber" : sh.role === "EDITOR" ? "blue" : "neutral"}>
                      {resolveEnumLabel(sh.role, undefined, ontology, locale).label}
                    </Badge>
                  </div>
                  <Button
                    size="xs"
                    variant="ghost"
                    icon={<Trash2 size={12} />}
                    onClick={() =>
                      setShares((prev) =>
                        prev.filter((x) => !(x.principalKind === sh.principalKind && x.principalId === sh.principalId)),
                      )
                    }
                  />
                </div>
              ))
            )}
          </div>
        </div>
      </Modal>

      {/* Export to WorkshopApp YAML / Draft Branch Modal */}
      <Modal
        open={exportOpen}
        onClose={() => setExportOpen(false)}
        title={isEn ? "Export Quiver Analysis as WorkshopApp YAML" : "一键导出为标准 WorkshopApp YAML"}
        width={760}
      >
        <div className="flex flex-col gap-4">
          <div className="grid grid-cols-1 sm:grid-cols-2 gap-3">
            <div>
              <FieldLabel>{isEn ? "Workshop App apiName" : "应用 apiName"}</FieldLabel>
              <Input value={exportApiName} onChange={(e) => setExportApiName(e.target.value)} />
            </div>
            <div>
              <FieldLabel>{isEn ? "Display Name" : "应用显示名称"}</FieldLabel>
              <Input value={exportDisplayName} onChange={(e) => setExportDisplayName(e.target.value)} />
            </div>
          </div>

          <div>
            <div className="flex items-center justify-between mb-1.5">
              <FieldLabel>{isEn ? "Generated views/*.yaml (schemas/views.schema.json)" : "生成的标准 views/*.yaml"}</FieldLabel>
              <div className="flex items-center gap-1.5">
                <Button
                  size="xs"
                  icon={exportCopied ? <Check size={12} /> : <Copy size={12} />}
                  onClick={() => {
                    void navigator.clipboard.writeText(synthesizedWorkshopYaml.yaml);
                    setExportCopied(true);
                    window.setTimeout(() => setExportCopied(false), 1800);
                  }}
                >
                  {exportCopied ? (isEn ? "Copied" : "已复制") : (isEn ? "Copy YAML" : "复制 YAML")}
                </Button>
                <Button
                  size="xs"
                  icon={<Download size={12} />}
                  onClick={() => {
                    const blob = new Blob([synthesizedWorkshopYaml.yaml], { type: "text/yaml;charset=utf-8" });
                    const url = URL.createObjectURL(blob);
                    const a = document.createElement("a");
                    a.href = url;
                    a.download = `${synthesizedWorkshopYaml.apiName}.yaml`;
                    a.click();
                    URL.revokeObjectURL(url);
                  }}
                >
                  {isEn ? "Download" : "下载文件"}
                </Button>
              </div>
            </div>
            <pre
              className="rounded-lg border p-3 text-[11px] font-mono overflow-auto max-h-60"
              style={{ borderColor: "var(--border-subtle)", background: "var(--bg-subtle)", color: "var(--text-primary)" }}
            >
              {synthesizedWorkshopYaml.yaml}
            </pre>
          </div>

          <div
            className="rounded-xl border p-3 flex flex-col gap-2.5"
            style={{ borderColor: "var(--border-subtle)", background: "var(--bg-subtle)" }}
          >
            <div className="flex items-center gap-2 text-[12px] font-semibold" style={{ color: "var(--text-primary)" }}>
              <GitBranch size={14} />
              {isEn ? "Push Directly into a Model Studio Draft Branch (Main Protected)" : "直接写入分支建模工作室草稿分支（受主干保护）"}
            </div>
            <div className="grid grid-cols-1 sm:grid-cols-2 gap-2">
              <div>
                <FieldLabel>{isEn ? "Target Branch" : "目标草稿分支"}</FieldLabel>
                <Select value={targetBranch} onChange={(e) => setTargetBranch(e.target.value)}>
                  <option value="__new__">{isEn ? "+ Create New Draft Branch" : "+ 自动新建草稿分支"}</option>
                  {branches.map((b) => (
                    <option key={b.name} value={b.name}>
                      {b.name} (v{b.headVersion})
                    </option>
                  ))}
                </Select>
              </div>
              {targetBranch === "__new__" && (
                <div>
                  <FieldLabel>{isEn ? "New Branch Name" : "新分支名称"}</FieldLabel>
                  <Input value={newBranchName} onChange={(e) => setNewBranchName(e.target.value)} />
                </div>
              )}
            </div>
            <div className="flex justify-end gap-2 mt-1">
              <Button size="sm" onClick={() => setExportOpen(false)}>
                {isEn ? "Close" : "关闭"}
              </Button>
              <Button
                size="sm"
                variant="primary"
                icon={<GitBranch size={13} />}
                loading={pushingBranch}
                onClick={() => void handlePushToBranch()}
              >
                {isEn ? "Save to Draft Branch & Open Studio" : "保存至草稿分支并前往工作室"}
              </Button>
            </div>
          </div>
        </div>
      </Modal>

      <SavedObjectSetsDrawer
        open={savedSetsOpen}
        onClose={() => setSavedSetsOpen(false)}
        ontology={ontology}
        session={session}
        currentObjectType={(() => {
          const lastSet = [...objectSetCards].reverse()[0];
          return lastSet ? resolved.otMap[lastSet.id] : objectTypes[0]?.apiName;
        })()}
        currentAst={(() => {
          const lastSet = [...objectSetCards].reverse()[0];
          return lastSet ? resolved.astMap[lastSet.id] : null;
        })()}
        currentStaticPks={(() => {
          const lastSet = [...objectSetCards].reverse()[0];
          return lastSet ? (runtime[lastSet.id]?.objects ?? []).map((o) => o.pk) : [];
        })()}
        onLoadSavedSet={(saved) => {
          const newId = `c_saved_${Date.now()}`;
          setCards((prev) => [
            ...prev,
            {
              id: newId,
              kind: "base",
              title: saved.name,
              objectType: saved.resultType,
              savedObjectSetId: saved.objectSetId,
              savedObjectSetName: saved.name,
            },
          ]);
          toast(t("savedSets.loadedBanner", { name: saved.name }), { tone: "info" });
        }}
      />

      <GovernedExportModal
        open={exportTarget !== null}
        onClose={() => setExportTarget(null)}
        session={session}
        objectSet={exportTarget?.objectSet}
        savedObjectSetId={exportTarget?.savedObjectSetId}
        targetLabel={exportTarget?.label}
      />
    </div>
  );
}
