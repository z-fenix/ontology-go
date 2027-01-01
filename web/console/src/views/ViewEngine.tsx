import {
  Activity,
  BarChart3,
  Filter,
  GitBranch,
  History,
  Layers,
  Link2,
  Lock,
  Play,
  RefreshCw,
  RotateCcw,
  Search,
  ShoppingCart,
  Sparkles,
} from "lucide-react";
import { type ComponentType, useCallback, useEffect, useMemo, useRef, useState } from "react";
import { useTranslation } from "react-i18next";
import {
  Area,
  AreaChart,
  Bar,
  BarChart,
  CartesianGrid,
  Cell,
  Line,
  LineChart,
  Pie,
  PieChart,
  ResponsiveContainer,
  Tooltip,
  XAxis,
  YAxis,
} from "recharts";
import {
  ApiError,
  aggregateObjects,
  aggregateObjectSet,
  analyzeProcessFlow,
  executeFunction,
  executeLogicFunction,
  generateLiveReportDossiers,
  getLinkedObjects,
  getObject,
  getWorkshopActionCart,
  getWorkshopApp,
  listScenarios,
  saveWorkshopActionCart,
  searchByMode,
  searchObjects,
  searchObjectSet,
  validateAction,
  watchObjectSetStream,
  type SessionConfig,
} from "../api";
import {
  acceptsObjectType,
  boundObject,
  boundParamObject,
  initialValuesForObject,
  objectParamText,
  objectParamValue,
  objectTypeMismatch,
  rejectedObjectReason,
} from "../utils/objectReferences";
import { FormattedPropertyValue } from "../utils/propertyRender";
import { useRepeatableApply } from "../utils/repeatableApply";
import { ActionWhyDisabledPopover } from "../components/ActionWhyDisabledPopover";
import { ObjectWritebackStatusHeaderBadge } from "../components/WritebackStatusBadge";
import { CipherFieldBadgeAndModal } from "../components/CipherFieldBadgeAndModal";
import { ComputeErrorBadge } from "../components/ComputeErrorBadge";
import { MediaReferenceBadge, isMediaReferenceValue } from "../components/MediaReferencePreview";
import { WorkshopObjectTableWidget } from "./WorkshopTableOps";
import { WorkshopTreeTableWidget } from "./WorkshopTreeTableWidget";
import { WorkshopMarkdownCardWidget, WorkshopObjectDiffWidget } from "./WorkshopMarkdownAndDiffWidgets";
import { WorkshopOperationalQueueWidget, WorkshopSpatialMapWidget } from "./WorkshopSpatialAndQueueWidgets";
import { WorkshopQuiverCardWidget, WorkshopSavedViewsBar } from "./WorkshopSavedViewsAndQuiverWidget";
import { SandboxedCustomIframeWidget, ScenarioMatrixWidget } from "./WorkshopMatrixAndIframeWidgets";
import { GeoMapCanvas, type GeoMapMarker, type GeoMapShape, type GeoSpatialQuery } from "../components/GeoMapCanvas";
import { GovernedActionForm } from "../components/GovernedActionForm";
import { NL2QueryBar } from "../components/NL2QueryBar";
import { ProcessFlowDiagram, type ProcessFlowCohortSelection } from "../components/ProcessFlowDiagram";
import { TimeSeriesInlineChart } from "../components/TimeSeriesInlineChart";
import {
  WorkshopActionCartDrawer,
  type PartialStaging,
  type StagedActionCartItem,
} from "../components/WorkshopActionCartDrawer";
import {
  WorkshopAipAgentWidget,
  WorkshopDocumentPreviewWidget,
  WorkshopEditableGridWidget,
  WorkshopGanttWidget,
  WorkshopKanbanWidget,
  WorkshopObjectListWidget,
  WorkshopPivotTableWidget,
} from "./AdvancedWorkshopWidgets";
import {
  Badge,
  Button,
  Callout,
  Card,
  CardBody,
  CardHeader,
  Drawer,
  EmptyState,
  Input,
  SegmentedControl,
  Select,
  Spinner,
  useToast,
  type BadgeTone,
} from "../design-system";
import { getCurrentLocale } from "../i18n";
import { resolveEnumLabel, resolveLabel, resolveSensitivityLabel, translateApiError } from "../i18n/ontology";
import type {
  ActionParam,
  CompiledOntology,
  I18nMap,
  ObjectView,
  ObjectViewSpec,
  ObjectViewTabSpec,
  ObjectViewVisibilityRuleSpec,
  ProcessAnalyzeResponse,
  ScenarioMeta,
  WorkshopActionCartRecord,
  WorkshopAppSpec,
  WorkshopCartSummary,
  WorkshopEventActionSpec,
  WorkshopPageSpec,
  WorkshopSavedViewState,
  WorkshopVariableSpec,
  WorkshopVisibilityRule,
  WorkshopWidgetSpec,
} from "../types";

// ============================================================================
// 1. Custom React Widget Extension Registry
// ============================================================================

export interface ObjectSetState {
  objectType: string;
  interfaceType?: string;
  narrowToObjectType?: string;
  filters: Record<string, string>;
  searchText: string;
  spatial?: GeoSpatialQuery | null;
  spatialField?: string;
  extraWhere?: Record<string, unknown> | null;
  nlSummary?: string;
  rows: ObjectView[];
  loading: boolean;
  error?: string;
}

/**
 * Resolves the 360° ObjectView for a concrete ObjectType:
 * 1. Explicit preferredViewName (if present);
 * 2. Concrete default ObjectView (v.objectType === objectTypeName && v.isDefault);
 * 3. First concrete ObjectView for objectTypeName;
 * 4. Default interface ObjectView implemented by objectTypeName;
 * 5. First interface ObjectView implemented by objectTypeName.
 */
export function resolveObjectViewForObject(
  ontology: CompiledOntology,
  objectTypeName: string | undefined,
  preferredViewName?: string,
): ObjectViewSpec | undefined {
  if (preferredViewName && ontology.objectViews?.[preferredViewName]) {
    return ontology.objectViews[preferredViewName];
  }
  if (!objectTypeName) return undefined;
  const allViews = Object.values(ontology.objectViews ?? {});
  const concreteDefault = allViews.find((v) => v.objectType === objectTypeName && v.isDefault);
  if (concreteDefault) return concreteDefault;
  const concreteFirst = allViews.find((v) => v.objectType === objectTypeName);
  if (concreteFirst) return concreteFirst;
  const impls = ontology.objectTypes?.[objectTypeName]?.implements ?? [];
  for (const iface of impls) {
    const ifDefault = allViews.find((v) => v.interfaceType === iface && v.isDefault);
    if (ifDefault) return ifDefault;
  }
  for (const iface of impls) {
    const ifFirst = allViews.find((v) => v.interfaceType === iface);
    if (ifFirst) return ifFirst;
  }
  return undefined;
}

function propertiesForObjectSet(
  ontology: CompiledOntology,
  objectType: string,
  interfaceType?: string,
): Record<string, CompiledOntology["objectTypes"][string]["properties"][string]> {
  if (interfaceType && ontology.interfaceTypes?.[interfaceType]) {
    return ontology.interfaceTypes[interfaceType].properties ?? {};
  }
  return ontology.objectTypes?.[objectType]?.properties ?? {};
}

function buildWorkshopObjectSetAST(
  ontology: CompiledOntology,
  st: Pick<ObjectSetState, "objectType" | "interfaceType" | "narrowToObjectType" | "filters" | "spatial" | "spatialField" | "extraWhere">,
): Record<string, unknown> {
  let ast: Record<string, unknown> = st.interfaceType
    ? { base: { interfaceType: st.interfaceType } }
    : { base: { objectType: st.objectType } };
  const where = objectSetWhere(
    ontology,
    st.objectType,
    st.filters,
    st.spatial,
    st.spatialField,
    st.extraWhere,
    st.interfaceType,
  );
  if (where) {
    ast = { filter: { from: ast, where } };
  }
  if (st.interfaceType && st.narrowToObjectType) {
    ast = { narrowTo: { from: ast, objectType: st.narrowToObjectType } };
  }
  return ast;
}

interface MetricState {
  value: number | null;
  truncated?: boolean;
  error?: string;
}

/** The server-side condition for the filters, spatial geofence, and NL2Query AST a user set on an object set. */
function objectSetWhere(
  ontology: CompiledOntology,
  objectType: string,
  filters: Record<string, string>,
  spatial?: GeoSpatialQuery | null,
  spatialField?: string,
  extraWhere?: Record<string, unknown> | null,
  interfaceType?: string,
): Record<string, unknown> | undefined {
  const properties = propertiesForObjectSet(ontology, objectType, interfaceType);
  const clauses: Record<string, unknown>[] = [];
  for (const [field, value] of Object.entries(filters)) {
    if (!value.trim()) continue;
    const prop = properties[field];
    const base = prop?.type?.base;
    if (base === "integer" || base === "long" || base === "double" || base === "decimal") {
      const num = Number(value);
      if (Number.isFinite(num)) {
        clauses.push({ eq: { field, value: num } });
      }
      continue;
    }
    if (base === "boolean") {
      clauses.push({ eq: { field, value: value.trim().toLowerCase() === "true" } });
      continue;
    }
    const hasEnum = Boolean(
      prop?.constraints?.enum?.length ||
        (prop?.valueType && ontology.valueTypes?.[prop.valueType]?.constraints?.enum?.length),
    );
    clauses.push(hasEnum ? { eq: { field, value } } : { contains: { field, value } });
  }
  if (spatial) {
    const geoProp =
      spatialField ||
      Object.keys(properties).find((k) => properties[k]?.type?.base === "geopoint") ||
      Object.keys(properties).find((k) => properties[k]?.type?.base === "geoshape");
    if (geoProp) {
      if (spatial.kind === "polygon" && spatial.polygon) {
        clauses.push({ withinPolygon: { field: geoProp, shape: spatial.polygon } });
      } else if (spatial.kind === "radius" && spatial.center && spatial.radiusKm) {
        clauses.push({
          withinDistance: { field: geoProp, center: spatial.center, distanceMeters: spatial.radiusKm * 1000 },
        });
      } else if (spatial.kind === "bbox" && spatial.topLeft && spatial.bottomRight) {
        clauses.push({
          withinBoundingBox: { field: geoProp, topLeft: spatial.topLeft, bottomRight: spatial.bottomRight },
        });
      }
    }
  }
  if (extraWhere && Object.keys(extraWhere).length > 0) {
    clauses.push(extraWhere);
  }
  return clauses.length > 1 ? { and: clauses } : clauses[0];
}

/** Zero-eval declarative visibility evaluator for Workshop widgets and pages (VW010). */
export function evaluateVisibilityRule(
  rule: WorkshopVisibilityRule | undefined,
  variables: Record<string, unknown>,
  objectSets: Record<string, ObjectSetState>,
): boolean {
  if (!rule || !rule.variable) return true;
  const parts = rule.variable.split(".");
  const root = parts[0];
  let actual: unknown;
  if (objectSets[root]) {
    const os = objectSets[root];
    actual = parts[1] === "count" ? os.rows.length : os.rows;
  } else {
    actual = variables[root];
    if (parts.length > 1 && actual && typeof actual === "object") {
      const rec = actual as Record<string, unknown>;
      if ("properties" in rec && rec.properties && typeof rec.properties === "object") {
        actual = parts[1] === "pk" ? rec.pk : (rec.properties as Record<string, unknown>)[parts[1]];
      } else {
        actual = rec[parts[1]];
      }
    }
  }

  const op = (rule.op || "truthy").trim();
  const isEmpty =
    actual === null ||
    actual === undefined ||
    actual === "" ||
    (Array.isArray(actual) && actual.length === 0);

  switch (op) {
    case "truthy":
      return Boolean(actual) && (!Array.isArray(actual) || actual.length > 0);
    case "falsy":
      return !actual || (Array.isArray(actual) && actual.length === 0);
    case "isEmpty":
      return isEmpty;
    case "isNotEmpty":
      return !isEmpty;
    case "eq":
      return String(actual ?? "") === String(rule.value ?? "");
    case "neq":
      return String(actual ?? "") !== String(rule.value ?? "");
    case "gt":
      return Number(actual) > Number(rule.value);
    case "gte":
      return Number(actual) >= Number(rule.value);
    case "lt":
      return Number(actual) < Number(rule.value);
    case "lte":
      return Number(actual) <= Number(rule.value);
    case "in":
      return Array.isArray(rule.value) && rule.value.map(String).includes(String(actual ?? ""));
    case "contains":
      return String(actual ?? "").toLowerCase().includes(String(rule.value ?? "").toLowerCase());
    default:
      return true;
  }
}

function resolveDerivedParamExpr(
  rawExpr: string,
  variables: Record<string, unknown>,
  objectSets: Record<string, ObjectSetState>,
): unknown {
  const resolveSingle = (expr: string): unknown => {
    const cleaned = expr.trim().replace(/^vars?\./, "");
    const parts = cleaned.split(".");
    const head = parts[0];
    if (objectSets[head]) {
      const os = objectSets[head];
      if (parts[1] === "count") return os.rows.length;
      if (parts[1] === "pks") return os.rows.map((r) => r.pk);
      return os.rows;
    }
    const v = variables[head];
    if (v && typeof v === "object" && "pk" in (v as Record<string, unknown>)) {
      const obj = v as ObjectView;
      if (!parts[1] || parts[1] === "pk") return obj.pk;
      return obj.properties?.[parts[1]];
    }
    return v;
  };

  const trimmed = rawExpr.trim();
  const exactMatch = trimmed.match(/^\{\{([^}]+)\}\}$/);
  if (exactMatch) {
    return resolveSingle(exactMatch[1]);
  }
  if (trimmed.includes("{{")) {
    return trimmed.replace(/\{\{([^}]+)\}\}/g, (_, inner: string) => {
      const val = resolveSingle(inner);
      return val === undefined || val === null ? "" : String(val);
    });
  }
  return trimmed;
}

export interface CustomWidgetProps {
  ontology: CompiledOntology;
  session: SessionConfig;
  widget: WorkshopWidgetSpec;
  variables: Record<string, unknown>;
  objectSets: Record<string, ObjectSetState>;
  setVariable: (name: string, value: unknown) => void;
  refreshAll: () => void;
}

export type CustomWidgetComponent = ComponentType<CustomWidgetProps>;

const customWidgetRegistry = new Map<string, CustomWidgetComponent>();

export function registerCustomWidget(name: string, component: CustomWidgetComponent): void {
  customWidgetRegistry.set(name, component);
}

export function getCustomWidget(name: string): CustomWidgetComponent | undefined {
  return customWidgetRegistry.get(name);
}

export function listCustomWidgets(): string[] {
  return Array.from(customWidgetRegistry.keys()).sort();
}

// ============================================================================
// Shared formatting helpers
// ============================================================================

function localizeText(i18n: I18nMap | undefined, fallback: string, locale: string): string {
  const entry = i18n?.[locale] ?? i18n?.[locale.startsWith("en") ? "en-US" : "zh-CN"];
  return entry?.displayName || fallback;
}

function statusTone(raw: string): BadgeTone {
  const s = raw.toUpperCase();
  if (
    s.includes("DELAY") ||
    s === "CRITICAL" ||
    s === "HALTED" ||
    s === "AT_RISK" ||
    s === "GROUNDED" ||
    s === "URGENT" ||
    s === "ESCALATED"
  ) {
    return "red";
  }
  if (s === "HIGH" || s === "CONSTRAINED" || s === "OPEN" || s === "PENDING" || s === "WARNING") {
    return "amber";
  }
  if (s === "EXPEDITED" || s === "REROUTED" || s === "IN_PROGRESS" || s === "MITIGATING") {
    return "blue";
  }
  if (s === "ACTIVE" || s === "OPERATIONAL" || s === "ON_TRACK" || s === "FULFILLED" || s === "RESOLVED" || s === "CLOSED") {
    return "green";
  }
  return "neutral";
}

function formatVal(v: unknown, format?: string, unit?: string): string {
  if (v === null || v === undefined || v === "") return "—";
  if (typeof v === "object") {
    const o = v as Record<string, unknown>;
    if (typeof o.seriesId === "string") return o.seriesId;
    if (typeof o.lat === "number" && typeof o.lon === "number") return `${o.lat.toFixed(3)}, ${o.lon.toFixed(3)}`;
    return JSON.stringify(v);
  }
  if (format === "currency" && typeof v === "number") {
    return `$${v.toLocaleString(undefined, { maximumFractionDigits: 2 })}`;
  }
  if (format === "number" && typeof v === "number") {
    return `${v.toLocaleString(undefined, { maximumFractionDigits: 2 })}${unit ? ` ${unit}` : ""}`;
  }
  if (format === "datetime") {
    const d = new Date(String(v));
    if (!Number.isNaN(d.getTime())) return d.toLocaleString();
  }
  return unit ? `${String(v)} ${unit}` : String(v);
}

function coerceActionParam(raw: string, param: ActionParam): unknown {
  if (raw === "") return undefined;
  const base = param.type.base;
  if (base === "integer" || base === "long") {
    const n = parseInt(raw, 10);
    return Number.isNaN(n) ? raw : n;
  }
  if (base === "double" || base === "decimal") {
    const n = parseFloat(raw);
    return Number.isNaN(n) ? raw : n;
  }
  if (base === "boolean") return raw === "true";
  return raw;
}

// ============================================================================
// 2. ObjectViewRenderer — Declarative 360° Object View Engine
// ============================================================================

export interface ObjectViewRendererProps {
  ontology: CompiledOntology;
  session: SessionConfig;
  viewSpec: ObjectViewSpec;
  object: ObjectView;
  onTriggerAction?: (actionApiName: string, obj: ObjectView) => void;
  onSelectLinked?: (obj: ObjectView) => void;
  compact?: boolean;
}

function evaluateObjectViewVisibilityRule(
  rule: ObjectViewVisibilityRuleSpec | undefined,
  object: ObjectView,
  primaryKey?: string,
): boolean {
  if (!rule || !rule.property) return true;
  const actual = rule.property === primaryKey ? object.pk : object.properties?.[rule.property];
  const op = (rule.op || "truthy").trim();
  const isEmpty =
    actual === null ||
    actual === undefined ||
    actual === "" ||
    (Array.isArray(actual) && actual.length === 0);
  switch (op) {
    case "truthy":
      return Boolean(actual) && (!Array.isArray(actual) || actual.length > 0);
    case "falsy":
      return !actual || (Array.isArray(actual) && actual.length === 0);
    case "isEmpty":
      return isEmpty;
    case "isNotEmpty":
      return !isEmpty;
    case "eq":
      return String(actual ?? "") === String(rule.value ?? "");
    case "ne":
    case "neq":
      return String(actual ?? "") !== String(rule.value ?? "");
    case "gt":
      return Number(actual) > Number(rule.value);
    case "gte":
      return Number(actual) >= Number(rule.value);
    case "lt":
      return Number(actual) < Number(rule.value);
    case "lte":
      return Number(actual) <= Number(rule.value);
    case "contains":
      return Array.isArray(actual)
        ? actual.map(String).includes(String(rule.value ?? ""))
        : String(actual ?? "").toLowerCase().includes(String(rule.value ?? "").toLowerCase());
    case "in":
      return Array.isArray(rule.value)
        ? rule.value.map(String).includes(String(actual ?? ""))
        : String(rule.value ?? "")
            .split(",")
            .map((s) => s.trim())
            .includes(String(actual ?? ""));
    default:
      return true;
  }
}

function parseGeoPointValue(val: unknown): { lat: number; lon: number } | null {
  if (!val) return null;
  if (typeof val === "object") {
    const rec = val as Record<string, unknown>;
    if (typeof rec.lat === "number" && typeof rec.lon === "number") return { lat: rec.lat, lon: rec.lon };
    if (typeof rec.latitude === "number" && typeof rec.longitude === "number") return { lat: rec.latitude, lon: rec.longitude };
    if (rec.type === "Point" && Array.isArray(rec.coordinates) && rec.coordinates.length >= 2) {
      const lon = Number(rec.coordinates[0]);
      const lat = Number(rec.coordinates[1]);
      if (Number.isFinite(lat) && Number.isFinite(lon)) return { lat, lon };
    }
  }
  if (typeof val === "string") {
    const parts = val.split(",").map((s) => Number(s.trim()));
    if (parts.length === 2 && Number.isFinite(parts[0]) && Number.isFinite(parts[1])) {
      return { lat: parts[0], lon: parts[1] };
    }
  }
  return null;
}

function ObjectViewProcessSlotCard({
  session,
  objectType,
  stateProperty,
  slaThresholdSeconds,
  windowDays,
  title,
}: {
  session: SessionConfig;
  objectType: string;
  stateProperty?: string;
  slaThresholdSeconds?: number;
  windowDays?: number;
  title: string;
}) {
  const { t } = useTranslation();
  const [data, setData] = useState<ProcessAnalyzeResponse | null>(null);
  const [loading, setLoading] = useState(false);

  useEffect(() => {
    let cancelled = false;
    setLoading(true);
    const to = new Date();
    const from = new Date(to.getTime() - (windowDays && windowDays > 0 ? windowDays : 90) * 24 * 3600 * 1000);
    analyzeProcessFlow(session, {
      objectType,
      ...(stateProperty ? { stateProperty } : {}),
      ...(slaThresholdSeconds && slaThresholdSeconds > 0 ? { slaThresholdSeconds } : {}),
      from: from.toISOString(),
      to: to.toISOString(),
      topVariants: 5,
    })
      .then((res) => {
        if (!cancelled) setData(res);
      })
      .catch(() => {
        if (!cancelled) setData(null);
      })
      .finally(() => {
        if (!cancelled) setLoading(false);
      });
    return () => {
      cancelled = true;
    };
  }, [objectType, session, slaThresholdSeconds, stateProperty, windowDays]);

  return (
    <Card data-testid="object-view-process-slot">
      <CardHeader title={title || t("viewsDossiersWorkshop.objectViewProcessSlot")} />
      <CardBody>
        {loading ? (
          <Spinner />
        ) : !data ? (
          <div className="text-[12px]" style={{ color: "var(--text-muted)" }}>
            {t("viewsDossiersWorkshop.objectViewProcessSlot")}
          </div>
        ) : (
          <ProcessFlowDiagram data={data} />
        )}
      </CardBody>
    </Card>
  );
}

export function ObjectViewRenderer({
  ontology,
  session,
  viewSpec,
  object,
  onTriggerAction,
  onSelectLinked,
  compact = false,
}: ObjectViewRendererProps) {
  const { t } = useTranslation();
  const locale = getCurrentLocale();
  const isEn = locale === "en-US";
  const ot = (viewSpec.objectType ? ontology.objectTypes[viewSpec.objectType] : undefined) ?? ontology.objectTypes[object.type];
  const it = viewSpec.interfaceType ? ontology.interfaceTypes?.[viewSpec.interfaceType] : undefined;
  const resolvePropSpec = (propName: string) => ot?.properties?.[propName] ?? it?.properties?.[propName];
  const redactedSet = useMemo(() => new Set(object.__redacted ?? []), [object.__redacted]);

  const hasDeclaredTabs = Boolean(viewSpec.tabs && viewSpec.tabs.length > 0);
  const visibleTabs = useMemo<ObjectViewTabSpec[]>(
    () => (viewSpec.tabs ?? []).filter((tb) => evaluateObjectViewVisibilityRule(tb.visibleWhen, object, ot?.primaryKey)),
    [viewSpec.tabs, object, ot?.primaryKey],
  );
  const [activeTabId, setActiveTabId] = useState<string>(() => visibleTabs[0]?.id ?? "");

  useEffect(() => {
    if (visibleTabs.length > 0 && !visibleTabs.some((tb) => tb.id === activeTabId)) {
      setActiveTabId(visibleTabs[0].id);
    }
  }, [visibleTabs, activeTabId]);

  const activeTab = useMemo(
    () => (hasDeclaredTabs ? visibleTabs.find((tb) => tb.id === activeTabId) ?? visibleTabs[0] : undefined),
    [hasDeclaredTabs, visibleTabs, activeTabId],
  );

  const [linkedRows, setLinkedRows] = useState<Record<string, ObjectView[]>>({});
  const [linksLoading, setLinksLoading] = useState(false);
  const [actionLogs, setActionLogs] = useState<ObjectView[]>([]);

  const allLinkedTables = useMemo(() => {
    const map = new Map<string, NonNullable<ObjectViewSpec["linkedTables"]>[number]>();
    for (const lt of viewSpec.linkedTables ?? []) map.set(lt.link, lt);
    for (const tb of visibleTabs) {
      for (const lt of tb.linkedTables ?? []) map.set(lt.link, lt);
    }
    return Array.from(map.values());
  }, [viewSpec.linkedTables, visibleTabs]);

  const needsActionLogs = useMemo(
    () => Boolean(viewSpec.includeActionLogs || visibleTabs.some((tb) => tb.includeActionLogs)),
    [viewSpec.includeActionLogs, visibleTabs],
  );

  const loadLinked = useCallback(async () => {
    if (allLinkedTables.length === 0 && !needsActionLogs) {
      setLinkedRows({});
      setActionLogs([]);
      return;
    }
    setLinksLoading(true);
    try {
      const next: Record<string, ObjectView[]> = {};
      await Promise.all(
        allLinkedTables.map(async (lt) => {
          try {
            const page = await getLinkedObjects(session, object.type, object.pk, lt.link);
            next[lt.link] = page.data ?? [];
          } catch {
            next[lt.link] = [];
          }
        }),
      );
      setLinkedRows(next);

      if (needsActionLogs) {
        // Discover virtual ActionLog link(s) targeting this ObjectType, if compiled.
        const logLinks = Object.values(ontology.linkTypes ?? {}).filter(
          (l) => l.virtual?.kind === "action_log" && (l.from.objectType === object.type || l.to.objectType === object.type),
        );
        const collected: ObjectView[] = [];
        for (const ll of logLinks.slice(0, 3)) {
          const nav = ll.from.objectType === object.type ? ll.from.apiName : ll.to.apiName;
          try {
            const p = await getLinkedObjects(session, object.type, object.pk, nav);
            collected.push(...(p.data ?? []));
          } catch {
            // ignore missing logs
          }
        }
        setActionLogs(collected.slice(0, 12));
      }
    } finally {
      setLinksLoading(false);
    }
  }, [allLinkedTables, needsActionLogs, ontology.linkTypes, object.pk, object.type, session]);

  useEffect(() => {
    void loadLinked();
  }, [loadLinked]);

  const titleProp = ot?.titleProperty;
  const headline = (titleProp && object.properties?.[titleProp] ? String(object.properties[titleProp]) : object.pk) || object.pk;

  return (
    <div className="flex flex-col gap-3.5" data-testid={`object-view-${viewSpec.apiName}`}>
      {/* Declarative View Header + Bound Action Buttons */}
      <div
        className="rounded-xl border p-3.5 flex flex-col gap-3"
        style={{ background: "var(--bg-surface-muted)", borderColor: "var(--border-subtle)" }}
      >
        <div className="flex flex-wrap items-start justify-between gap-2">
          <div className="min-w-0">
            <div className="flex items-center gap-2 flex-wrap">
              <Badge tone="blue">{resolveLabel(ot, locale, object.type)}</Badge>
              <span className="font-mono-num text-[11px]" style={{ color: "var(--text-muted)" }}>
                {object.pk}
              </span>
              <Badge tone="ai" className="text-[10px]">
                <Layers size={10} /> {localizeText(viewSpec.i18n, viewSpec.displayName || viewSpec.apiName, locale)}
              </Badge>
              {viewSpec.interfaceType && (
                <Badge tone="neutral" className="text-[10px]" data-testid="object-view-inherited-interface-badge">
                  {t("polymorphic.inheritedViewBadge")} · @{viewSpec.interfaceType}
                </Badge>
              )}
              <ObjectWritebackStatusHeaderBadge
                session={session}
                ontology={ontology}
                objectType={object.type}
                pk={object.pk}
              />
            </div>
            <h3 className="text-[16px] font-semibold mt-1 truncate" style={{ color: "var(--text-primary)" }}>
              {headline}
            </h3>
          </div>
          {(viewSpec.actions ?? []).length > 0 && onTriggerAction && (
            <div className="flex flex-wrap items-center gap-1.5">
              {(viewSpec.actions ?? []).map((actName) => {
                const act = ontology.actionTypes?.[actName];
                return (
                  <div key={actName} className="inline-flex items-center gap-1">
                    <Button
                      size="xs"
                      variant="primary"
                      icon={<Play size={11} />}
                      onClick={() => onTriggerAction(actName, object)}
                    >
                      {resolveLabel(act, locale, actName)}
                    </Button>
                    <ActionWhyDisabledPopover
                      session={session}
                      objectType={object.type}
                      pk={object.pk}
                      actionType={actName}
                    />
                  </div>
                );
              })}
            </div>
          )}
        </div>

        {/* Header KPIs */}
        {(viewSpec.headerKpis ?? []).length > 0 && (
          <div className={`grid gap-2 ${compact ? "grid-cols-2" : "grid-cols-2 sm:grid-cols-4"}`}>
            {(viewSpec.headerKpis ?? []).map((kpi) => {
              const prop = resolvePropSpec(kpi.property);
              const isRedacted = redactedSet.has(kpi.property);
              const val = kpi.property === ot?.primaryKey ? object.pk : object.properties?.[kpi.property];
              const enumRes =
                !isRedacted && val !== null && val !== undefined && typeof val !== "object"
                  ? resolveEnumLabel(val, prop, ontology, locale)
                  : null;
              return (
                <div
                  key={kpi.property}
                  className="rounded-lg border px-2.5 py-2"
                  style={{ background: "var(--bg-surface)", borderColor: "var(--border-subtle)" }}
                >
                  <div className="text-[11px] truncate" style={{ color: "var(--text-muted)" }}>
                    {localizeText(kpi.i18n, kpi.label, locale)}
                  </div>
                  <div className="mt-1 font-semibold text-[13.5px] font-mono-num flex items-center gap-1">
                    {isRedacted ? (
                      <Badge tone="amber">
                        <Lock size={10} /> {isEn ? "Redacted" : "已脱敏"}
                      </Badge>
                    ) : prop?.renderHints ? (
                      <FormattedPropertyValue
                        value={val}
                        property={prop}
                        ontology={ontology}
                        locale={locale}
                        overrideHints={{ format: kpi.format, unit: kpi.unit }}
                      />
                    ) : kpi.format === "badge" || enumRes?.isLocalized ? (
                      <Badge tone={statusTone(String(val ?? ""))}>{enumRes?.isLocalized ? enumRes.label : String(val ?? "—")}</Badge>
                    ) : (
                      <span>{formatVal(val, kpi.format, kpi.unit)}</span>
                    )}
                  </div>
                </div>
              );
            })}
          </div>
        )}
      </div>

      {/* Declarative 360° Controlled Multi-Tab Strip (VW017) */}
      {hasDeclaredTabs && (
        visibleTabs.length === 0 ? (
          <Callout tone="warning">{t("viewsDossiersWorkshop.objectViewTabsEmpty")}</Callout>
        ) : (
          <div
            className="flex flex-wrap items-center gap-1.5 rounded-xl border p-1.5"
            style={{ background: "var(--bg-surface-muted)", borderColor: "var(--border-subtle)" }}
            data-testid="object-view-tabs"
          >
            {visibleTabs.map((tb) => {
              const isAct = tb.id === activeTab?.id;
              const restricted = isPolicyRestricted(tb.access);
              return (
                <button
                  key={tb.id}
                  type="button"
                  data-testid={`object-view-tab-${tb.id}`}
                  onClick={() => setActiveTabId(tb.id)}
                  className="inline-flex items-center gap-1.5 rounded-lg px-3 py-1.5 text-[12px] font-medium transition-colors cursor-pointer"
                  style={
                    isAct
                      ? { background: "var(--accent)", color: "#fff" }
                      : { color: "var(--text-secondary)", background: "transparent" }
                  }
                >
                  <span>{localizeText(tb.i18n, tb.title, locale)}</span>
                  {restricted && <Lock size={10} />}
                </button>
              );
            })}
          </div>
        )
      )}

      {/* Tab-scoped action triggers */}
      {activeTab && (activeTab.actions ?? []).length > 0 && onTriggerAction && (
        <div className="flex flex-wrap items-center gap-1.5">
          {(activeTab.actions ?? []).map((actName) => {
            const act = ontology.actionTypes?.[actName];
            return (
              <Button
                key={actName}
                size="xs"
                variant="default"
                icon={<Play size={11} />}
                onClick={() => onTriggerAction(actName, object)}
              >
                {resolveLabel(act, locale, actName)}
              </Button>
            );
          })}
        </div>
      )}

      {/* Property Groups */}
      {(hasDeclaredTabs ? (activeTab?.propertyGroups ?? []) : (viewSpec.propertyGroups ?? [])).map((grp, idx) => (
        <Card key={`${grp.title}-${idx}`}>
          <CardHeader title={localizeText(grp.i18n, grp.title, locale)} />
          <CardBody>
            <div className={`grid gap-x-4 gap-y-2.5 ${grp.columns === 1 || compact ? "grid-cols-1 sm:grid-cols-2" : "grid-cols-1 sm:grid-cols-2"}`}>
              {grp.properties.map((propName) => {
                const prop = resolvePropSpec(propName);
                const isRedacted = redactedSet.has(propName);
                const val = propName === ot?.primaryKey ? object.pk : object.properties?.[propName];
                const cipherMeta =
                  object.__cipherFields?.[propName] ??
                  (prop?.cipher ? { channel: prop.cipher.channel, masked: true, canDecrypt: false } : undefined);
                const computeErr = object.__computeErrors?.[propName];
                const enumRes =
                  !isRedacted && !cipherMeta && !computeErr && val !== null && val !== undefined && typeof val !== "object"
                    ? resolveEnumLabel(val, prop, ontology, locale)
                    : null;
                return (
                  <div
                    key={propName}
                    className="flex flex-col gap-0.5 border-b pb-2"
                    style={{ borderColor: "var(--border-subtle)" }}
                  >
                    <div className="flex items-center justify-between gap-1 text-[11px]" style={{ color: "var(--text-muted)" }}>
                      <span>{resolveLabel(prop, locale, propName)}</span>
                      <span className="font-mono-num text-[10px] opacity-75">{propName}</span>
                    </div>
                    <div className="text-[12.5px] font-medium flex items-center gap-1.5 flex-wrap">
                      {isRedacted ? (
                        <Badge tone="amber">
                          <Lock size={10} /> {resolveSensitivityLabel(prop?.sensitivity, locale)}
                        </Badge>
                      ) : cipherMeta ? (
                        <CipherFieldBadgeAndModal
                          session={session}
                          objectType={object.type}
                          pk={object.pk}
                          property={propName}
                          maskedValue={val}
                          meta={cipherMeta}
                        />
                      ) : computeErr ? (
                        <ComputeErrorBadge property={propName} code={computeErr} />
                      ) : prop?.type?.base === "mediaReference" && isMediaReferenceValue(val) ? (
                        <MediaReferenceBadge
                          session={session}
                          objectType={object.type}
                          pk={object.pk}
                          property={propName}
                          value={val}
                        />
                      ) : enumRes?.isLocalized ? (
                        <Badge tone={statusTone(enumRes.raw)}>{enumRes.label}</Badge>
                      ) : (
                        <span className="font-mono-num break-all">{formatVal(val)}</span>
                      )}
                    </div>
                  </div>
                );
              })}
            </div>
          </CardBody>
        </Card>
      ))}

      {/* Federated TimeSeries Slots */}
      {(hasDeclaredTabs ? (activeTab?.timeseriesCharts ?? []) : (viewSpec.timeseriesCharts ?? [])).map((slot) => {
        const prop = ot?.properties?.[slot.property];
        const isRedacted = redactedSet.has(slot.property);
        return (
          <Card key={slot.property}>
            <CardHeader
              title={localizeText(slot.i18n, slot.title || resolveLabel(prop, locale, slot.property), locale)}
              action={<Badge tone="blue" mono>{slot.property}</Badge>}
            />
            <CardBody>
              {isRedacted ? (
                <Callout tone="warning">
                  {isEn ? "Timeseries property is redacted by marking policy." : "该时序属性已被安全密级策略脱敏保护。"}
                </Callout>
              ) : (
                <TimeSeriesInlineChart
                  session={session}
                  objectType={object.type}
                  pk={object.pk}
                  property={slot.property}
                  defaultUnit={prop?.timeseries?.defaultUnit}
                  defaultInterval={slot.defaultInterval || prop?.timeseries?.defaultInterval}
                />
              )}
            </CardBody>
          </Card>
        );
      })}

      {/* Tab Embedded Rich Slots: Spatial Maps, Process Flows, Media Previews, Quiver Cards */}
      {(activeTab?.spatialMaps ?? []).map((sm, si) => {
        const pt = parseGeoPointValue(object.properties?.[sm.geoProperty]);
        const markers: GeoMapMarker[] = pt
          ? [{ id: object.pk, objectType: object.type, label: headline, lat: pt.lat, lon: pt.lon, color: "#10b981" }]
          : [];
        const fenceVal = sm.fenceProperty ? object.properties?.[sm.fenceProperty] : undefined;
        const shapes: GeoMapShape[] =
          fenceVal && typeof fenceVal === "object"
            ? [{ id: `${object.pk}-fence`, objectType: object.type, label: sm.fenceProperty || "fence", geometry: fenceVal as Record<string, unknown>, color: "#3b82f6" }]
            : [];
        return (
          <Card key={`sm-${si}`} data-testid="object-view-spatial-slot">
            <CardHeader title={localizeText(sm.i18n, sm.title || t("viewsDossiersWorkshop.objectViewSpatialSlot"), locale)} />
            <CardBody>
              {markers.length === 0 && shapes.length === 0 ? (
                <div className="text-[12px]" style={{ color: "var(--text-muted)" }}>
                  {t("viewsDossiersWorkshop.objectViewNoGeoPoint")}
                </div>
              ) : (
                <GeoMapCanvas markers={markers} shapes={shapes} height={240} />
              )}
            </CardBody>
          </Card>
        );
      })}

      {(activeTab?.processFlows ?? []).map((pf, pi) => (
        <ObjectViewProcessSlotCard
          key={`pf-${pi}`}
          session={session}
          objectType={object.type}
          stateProperty={pf.stateProperty}
          slaThresholdSeconds={pf.slaThresholdSeconds}
          windowDays={pf.windowDays}
          title={localizeText(pf.i18n, pf.title || t("viewsDossiersWorkshop.objectViewProcessSlot"), locale)}
        />
      ))}

      {(activeTab?.mediaPreviews ?? []).map((mp, mi) => {
        const propVal = mp.property ? object.properties?.[mp.property] : undefined;
        return (
          <Card key={`mp-${mi}`} data-testid="object-view-media-slot">
            <CardHeader
              title={localizeText(mp.i18n, mp.title || t("viewsDossiersWorkshop.objectViewMediaSlot"), locale)}
              action={mp.mediaSet ? <Badge tone="blue" mono>{mp.mediaSet}</Badge> : undefined}
            />
            <CardBody>
              {mp.property && isMediaReferenceValue(propVal) ? (
                <MediaReferenceBadge
                  session={session}
                  objectType={object.type}
                  pk={object.pk}
                  property={mp.property}
                  value={propVal}
                />
              ) : (
                <div className="text-[12px] font-mono-num" style={{ color: "var(--text-secondary)" }}>
                  {propVal ? formatVal(propVal) : mp.mediaSet ? `MediaSet: ${mp.mediaSet}` : "—"}
                </div>
              )}
            </CardBody>
          </Card>
        );
      })}

      {(activeTab?.quiverCards ?? []).map((qc, qi) => (
        <div key={`qc-${qi}`} data-testid="object-view-quiver-slot">
          <WorkshopQuiverCardWidget
            ontology={ontology}
            session={session}
            widget={{
              id: `ov_qc_${qi}`,
              kind: "quiver_card",
              title: localizeText(qc.i18n, qc.title || t("viewsDossiersWorkshop.objectViewQuiverSlot"), locale),
              quiverCard: {
                boardId: qc.boardId,
                cardId: qc.cardId,
                cardKind: qc.cardKind,
                objectType: object.type,
                chartType: qc.chartType,
                groupBy: qc.groupBy,
                metricOp: qc.metricOp,
                metricField: qc.metricField,
                formula: qc.formula,
                unit: qc.unit,
              },
            }}
            title={localizeText(qc.i18n, qc.title || t("viewsDossiersWorkshop.objectViewQuiverSlot"), locale)}
            variables={{}}
            objectSets={{}}
            refreshTick={0}
            onChartClick={() => {}}
          />
        </div>
      ))}

      {/* Linked Object Tables (with optional LinkType Edge Properties) */}
      {(hasDeclaredTabs ? (activeTab?.linkedTables ?? []) : (viewSpec.linkedTables ?? [])).map((lt) => {
        const rows = linkedRows[lt.link] ?? [];
        const linkMeta = Object.values(ontology.linkTypes ?? {}).find(
          (l) =>
            (l.from.objectType === object.type && l.from.apiName === lt.link) ||
            (l.to.objectType === object.type && l.to.apiName === lt.link),
        );
        const targetOTName =
          linkMeta?.from.objectType === object.type ? linkMeta?.to.objectType : linkMeta?.from.objectType;
        const targetOT = targetOTName ? ontology.objectTypes[targetOTName] : undefined;
        const cols = lt.columns && lt.columns.length > 0 ? lt.columns : targetOT?.propertyOrder?.slice(0, 4) ?? [];
        const edgePropKeys = lt.showEdgeProperties ? linkMeta?.propertyOrder ?? Object.keys(linkMeta?.properties ?? {}) : [];

        return (
          <Card key={lt.link} className="overflow-hidden">
            <CardHeader
              title={localizeText(lt.i18n, lt.title || lt.link, locale)}
              action={
                <div className="flex items-center gap-1.5">
                  {lt.showEdgeProperties && edgePropKeys.length > 0 && (
                    <Badge tone="ai">{isEn ? "Edge Props" : "含边属性"}</Badge>
                  )}
                  <Badge mono>{rows.length}</Badge>
                </div>
              }
            />
            {linksLoading ? (
              <CardBody className="py-5 text-center">
                <Spinner label={isEn ? "Loading linked records..." : "加载关联对象..."} />
              </CardBody>
            ) : rows.length === 0 ? (
              <CardBody className="py-4 text-[12px]" style={{ color: "var(--text-muted)" }}>
                {isEn ? "No linked records." : "暂无关联对象记录。"}
              </CardBody>
            ) : (
              <div className="overflow-x-auto">
                <table className="console-table compact">
                  <thead>
                    <tr>
                      {cols.map((c) => (
                        <th key={c}>{resolveLabel(targetOT?.properties?.[c], locale, c)}</th>
                      ))}
                      {edgePropKeys.map((ep) => (
                        <th key={`edge-${ep}`}>
                          <span className="text-[11px]" style={{ color: "var(--accent)" }}>
                            {resolveLabel(linkMeta?.properties?.[ep], locale, ep)}
                          </span>
                        </th>
                      ))}
                    </tr>
                  </thead>
                  <tbody>
                    {rows.map((r) => (
                      <tr
                        key={r.rid || r.pk}
                        className={onSelectLinked ? "cursor-pointer" : ""}
                        onClick={() => onSelectLinked?.(r)}
                      >
                        {cols.map((c) => {
                          const val = c === targetOT?.primaryKey ? r.pk : r.properties?.[c];
                          const isR = (r.__redacted ?? []).includes(c);
                          return (
                            <td key={c} className="font-mono-num text-[12px]">
                              {isR ? (
                                <Badge tone="amber"><Lock size={9} /></Badge>
                              ) : (
                                formatVal(val)
                              )}
                            </td>
                          );
                        })}
                        {edgePropKeys.map((ep) => {
                          const isER = (r.__linkRedacted ?? []).includes(ep);
                          const eVal = r.linkProperties?.[ep];
                          return (
                            <td key={`edge-${ep}`} className="font-mono-num text-[12px]">
                              {isER ? (
                                <Badge tone="amber">
                                  <Lock size={9} /> {isEn ? "Redacted" : "脱敏"}
                                </Badge>
                              ) : (
                                <Badge tone="neutral" mono>{formatVal(eVal)}</Badge>
                              )}
                            </td>
                          );
                        })}
                      </tr>
                    ))}
                  </tbody>
                </table>
              </div>
            )}
          </Card>
        );
      })}

      {/* ActionLog Audit Timeline */}
      {(hasDeclaredTabs ? Boolean(activeTab?.includeActionLogs) : Boolean(viewSpec.includeActionLogs)) && (
        <Card>
          <CardHeader
            title={
              <span className="flex items-center gap-1.5">
                <History size={13} />
                {isEn ? "Action Audit Timeline" : "动作审计日志时间线"}
              </span>
            }
            action={<Badge mono>{actionLogs.length}</Badge>}
          />
          <CardBody className="py-2.5">
            {actionLogs.length === 0 ? (
              <div className="text-[12px]" style={{ color: "var(--text-muted)" }}>
                {isEn ? "No action audit logs recorded for this object yet." : "该对象暂无已记录的动作回写审计日志。"}
              </div>
            ) : (
              <div className="flex flex-col gap-2">
                {actionLogs.map((log) => (
                  <div
                    key={log.rid || log.pk}
                    className="flex flex-wrap items-center justify-between gap-2 rounded-lg border px-2.5 py-1.5 text-[11.5px]"
                    style={{ borderColor: "var(--border-subtle)" }}
                  >
                    <div className="flex items-center gap-2">
                      <Badge tone="blue" mono>{String(log.properties?.actionType ?? log.type)}</Badge>
                      <span className="font-mono-num">{String(log.properties?.actor ?? "—")}</span>
                    </div>
                    <span className="font-mono-num" style={{ color: "var(--text-muted)" }}>
                      {formatVal(log.properties?.executedAt ?? log.properties?.createdAt, "datetime")}
                    </span>
                  </div>
                ))}
              </div>
            )}
          </CardBody>
        </Card>
      )}
    </div>
  );
}

// ============================================================================
// 3. WorkshopAppRenderer — Multi-Page Reactive Low-Code Workbench Engine
// ============================================================================

const WORKSHOP_CHART_PALETTE = [
  "#2563eb",
  "#10b981",
  "#f59e0b",
  "#ef4444",
  "#8b5cf6",
  "#06b6d4",
  "#ec4899",
  "#14b8a6",
];

function toneColor(tone?: string): string {
  switch (tone) {
    case "green":
      return "#10b981";
    case "amber":
      return "#f59e0b";
    case "red":
      return "#ef4444";
    case "ai":
      return "#8b5cf6";
    case "neutral":
      return "#64748b";
    default:
      return "#2563eb";
  }
}

function isPolicyRestricted(pol?: { allowedGroups?: string[]; allowedRoles?: string[]; requiredMarkings?: string[] }): boolean {
  return Boolean(
    pol && ((pol.allowedGroups?.length ?? 0) > 0 || (pol.allowedRoles?.length ?? 0) > 0 || (pol.requiredMarkings?.length ?? 0) > 0),
  );
}

interface EventContext {
  row?: ObjectView | null;
  clickedGroup?: string;
  clickedValue?: string | number;
}

type WorkshopDrawerState =
  | {
      kind: "objectView";
      title: string;
      object: ObjectView;
      viewSpecName?: string;
    }
  | {
      kind: "action";
      title: string;
      actionType: string;
      paramBindings?: Record<string, string>;
      initialValues?: Record<string, string>;
      onSuccessEvents?: WorkshopEventActionSpec[];
      contextRow?: ObjectView | null;
    };

function resolveEventTemplate(
  raw: string | undefined,
  ctx: EventContext,
  variables: Record<string, unknown>,
): string {
  if (!raw) return "";
  const lookupToken = (expr: string): string => {
    const trimmed = expr.trim();
    if (trimmed === "row.pk") return ctx.row?.pk ?? "";
    if (trimmed.startsWith("row.")) {
      const prop = trimmed.slice(4);
      const val = ctx.row?.properties?.[prop];
      return val === undefined || val === null ? "" : String(val);
    }
    if (trimmed === "clicked.group" || trimmed === "clicked.key") return ctx.clickedGroup ?? "";
    if (trimmed === "clicked.value") return ctx.clickedValue !== undefined && ctx.clickedValue !== null ? String(ctx.clickedValue) : "";
    if (trimmed.startsWith("vars.")) {
      const parts = trimmed.slice(5).split(".");
      const v = variables[parts[0]];
      if (v && typeof v === "object" && "pk" in (v as Record<string, unknown>)) {
        const obj = v as ObjectView;
        if (!parts[1] || parts[1] === "pk") return obj.pk;
        const pv = obj.properties?.[parts[1]];
        return pv === undefined || pv === null ? "" : String(pv);
      }
      return v === undefined || v === null ? "" : String(v);
    }
    return "";
  };
  if (raw.includes("{{")) {
    return raw.replace(/\{\{([^}]+)\}\}/g, (_, expr: string) => lookupToken(expr));
  }
  return raw;
}

function resolveBindingValue(
  bindExpr: string,
  ctx: EventContext,
  variables: Record<string, unknown>,
): string {
  if (bindExpr.includes("{{")) {
    return resolveEventTemplate(bindExpr, ctx, variables);
  }
  const [head, fieldPath] = bindExpr.split(".");
  if (head === "row" && ctx.row) {
    if (!fieldPath || fieldPath === "pk") return ctx.row.pk;
    return String(ctx.row.properties?.[fieldPath] ?? "");
  }
  if (head === "clicked" && (fieldPath === "group" || fieldPath === "key")) {
    return ctx.clickedGroup ?? "";
  }
  if (head === "clicked" && fieldPath === "value") {
    return ctx.clickedValue !== undefined && ctx.clickedValue !== null ? String(ctx.clickedValue) : "";
  }
  const raw = variables[head];
  if (raw && typeof raw === "object" && "pk" in (raw as Record<string, unknown>)) {
    const obj = raw as ObjectView;
    if (!fieldPath || fieldPath === "pk") return obj.pk;
    return String(obj.properties?.[fieldPath] ?? "");
  }
  return raw !== null && raw !== undefined ? String(raw) : bindExpr;
}

export interface WorkshopNavigateAppRequest {
  targetApp: string;
  pageId?: string;
  /** Values by variable name. An object is its key plus its type under "<name>.type"; both also go into the URL as var_<name>. */
  variableBindings: Record<string, string>;
}

export interface WorkshopAppRendererProps {
  ontology: CompiledOntology;
  session: SessionConfig;
  appSpec: WorkshopAppSpec;
  initialPageId?: string;
  initialSavedViewId?: string;
  initialVarParams?: Record<string, string>;
  syncUrl?: boolean;
  onPageChange?: (pageId: string) => void;
  onNavigateApp?: (req: WorkshopNavigateAppRequest) => void;
  onSessionChange?: (patch: Partial<SessionConfig>) => void;
  embedDepth?: number;
  boundInputVars?: Record<string, unknown>;
  onEmitVariableChange?: (varName: string, value: unknown) => void;
  /** Set for an embedded app. */
  outerCart?: WorkshopActionCartHost;
}

/** The cart of the outermost app. It also holds what the apps embedded in it stage, so that all of it is in one place. */
interface WorkshopActionCartHost {
  stage: (actionType: string, parameters: Record<string, unknown>, label?: string) => void;
  open: () => void;
  /** Shows the cart while an embedded app can stage actions. Returns the function that ends this. */
  attach: () => () => void;
  /** How often the cart has written actions. All apps on the page then reload their data. */
  commits: number;
}

function EmbeddedWorkshopModuleCard({
  ontology,
  session,
  widget,
  title,
  parentVariables,
  embedDepth,
  onEmitParentVar,
  onSessionChange,
  cart,
}: {
  ontology: CompiledOntology;
  session: SessionConfig;
  widget: WorkshopWidgetSpec;
  title: string;
  parentVariables: Record<string, unknown>;
  embedDepth: number;
  onEmitParentVar: (parentVar: string, val: unknown) => void;
  onSessionChange?: (patch: Partial<SessionConfig>) => void;
  cart: WorkshopActionCartHost;
}) {
  const { t } = useTranslation();
  const cfg = widget.embeddedModule;
  const targetAppName = cfg?.targetApp || "";
  const [probedApp, setProbedApp] = useState<WorkshopAppSpec | null>(null);
  const [denied, setDenied] = useState(false);

  const compiledChild = targetAppName ? ontology.workshopApps?.[targetAppName] : undefined;
  const resolvedChild = compiledChild ?? probedApp;

  useEffect(() => {
    if (!targetAppName || compiledChild || embedDepth >= 3) {
      setDenied(false);
      return;
    }
    let cancelled = false;
    getWorkshopApp(session, targetAppName)
      .then((app) => {
        if (!cancelled) {
          setProbedApp(app);
          setDenied(false);
        }
      })
      .catch(() => {
        if (!cancelled) {
          setProbedApp(null);
          setDenied(true);
        }
      });
    return () => {
      cancelled = true;
    };
  }, [compiledChild, embedDepth, session, targetAppName]);

  const boundInputs = useMemo(() => {
    const out: Record<string, unknown> = {};
    for (const [childVar, parentVar] of Object.entries(cfg?.inputBindings ?? {})) {
      if (parentVar in parentVariables) {
        out[childVar] = parentVariables[parentVar];
      }
    }
    return out;
  }, [cfg?.inputBindings, parentVariables]);

  const handleChildVarChange = useCallback(
    (childVar: string, val: unknown) => {
      const parentVar = cfg?.outputBindings?.[childVar];
      if (parentVar) {
        onEmitParentVar(parentVar, val);
      }
    },
    [cfg?.outputBindings, onEmitParentVar],
  );

  return (
    <Card data-testid={`workshop-embedded-module-${widget.id}`}>
      <CardHeader
        title={title}
        action={
          <div className="flex items-center gap-1.5">
            <Badge tone="ai">{t("viewsDossiersWorkshop.workshopEmbeddedBadge")}</Badge>
            {targetAppName && <Badge tone="neutral" mono>{targetAppName}</Badge>}
          </div>
        }
      />
      <CardBody>
        {embedDepth >= 3 ? (
          <Callout tone="warning">{t("viewsDossiersWorkshop.workshopEmbeddedDepthLimit")}</Callout>
        ) : denied || !resolvedChild ? (
          <Callout tone="warning">
            {t("viewsDossiersWorkshop.workshopEmbeddedDenied", { app: targetAppName || widget.id })}
          </Callout>
        ) : (
          <WorkshopAppRenderer
            ontology={ontology}
            session={session}
            appSpec={resolvedChild}
            initialPageId={cfg?.pageId}
            syncUrl={false}
            embedDepth={embedDepth + 1}
            boundInputVars={boundInputs}
            onEmitVariableChange={handleChildVarChange}
            onSessionChange={onSessionChange}
            outerCart={cart}
          />
        )}
      </CardBody>
    </Card>
  );
}

export function WorkshopAppRenderer({
  ontology,
  session,
  appSpec,
  initialPageId,
  initialSavedViewId,
  initialVarParams,
  syncUrl = false,
  onPageChange,
  onNavigateApp,
  onSessionChange,
  embedDepth = 0,
  boundInputVars,
  onEmitVariableChange,
  outerCart,
}: WorkshopAppRendererProps) {
  const { t } = useTranslation();
  const locale = getCurrentLocale();
  const isEn = locale === "en-US";
  const { toast } = useToast();

  // Normalize pages: support both first-class multi-page specs and legacy single-page widgets[].
  const pages = useMemo<WorkshopPageSpec[]>(() => {
    if (appSpec.pages && appSpec.pages.length > 0) return appSpec.pages;
    return [
      {
        id: "main",
        title: localizeText(appSpec.i18n, appSpec.displayName || appSpec.apiName, locale),
        widgets: appSpec.widgets ?? [],
      },
    ];
  }, [appSpec, locale]);

  const allWidgets = useMemo(() => pages.flatMap((p) => p.widgets ?? []), [pages]);

  const [activePageId, setActivePageId] = useState<string>(() => {
    if (initialPageId && pages.some((p) => p.id === initialPageId)) return initialPageId;
    return pages[0]?.id ?? "main";
  });

  // Sync activePageId only when app changes or initialPageId explicitly changes — never fight manual tab clicks.
  useEffect(() => {
    if (initialPageId && pages.some((p) => p.id === initialPageId)) {
      setActivePageId(initialPageId);
    }
  }, [appSpec.apiName, initialPageId]);

  // Fall back to first page if current activePageId is no longer present in the new app/pages list.
  useEffect(() => {
    if (!pages.some((p) => p.id === activePageId)) {
      setActivePageId(pages[0]?.id ?? "main");
    }
  }, [pages, activePageId]);

  const selectPage = useCallback(
    (nextPageId: string) => {
      if (!pages.some((p) => p.id === nextPageId)) return;
      setActivePageId(nextPageId);
      onPageChange?.(nextPageId);
      if (syncUrl && typeof window !== "undefined") {
        const url = new URL(window.location.href);
        url.searchParams.set("page", nextPageId);
        window.history.replaceState(null, "", url.toString());
      }
    },
    [onPageChange, pages, syncUrl],
  );

  const activePage = pages.find((p) => p.id === activePageId) ?? pages[0];
  const activeWidgets = activePage?.widgets ?? [];

  // Reactive variable store: selectedObject, scalar, and derived variables live in `variables`;
  // objectSet variables live in `objectSets`.
  const [variables, setVariables] = useState<Record<string, unknown>>({});
  const [derivedMeta, setDerivedMeta] = useState<Record<string, { loading: boolean; error?: string }>>({});
  const [objectSets, setObjectSets] = useState<Record<string, ObjectSetState>>({});
  const [metrics, setMetrics] = useState<Record<string, MetricState>>({});
  const [drawerState, setDrawerState] = useState<WorkshopDrawerState | null>(null);
  const [refreshTick, setRefreshTick] = useState(0);
  const [localScenarioId, setLocalScenarioId] = useState<string>(session.scenarioId || "");
  const [scenarios, setScenarios] = useState<ScenarioMeta[]>([]);
  const [nlBarOpenByWidget, setNlBarOpenByWidget] = useState<Record<string, boolean>>({});
  const [liveStatus, setLiveStatus] = useState<"idle" | "connecting" | "connected" | "disconnected">("idle");
  const [cartItems, setCartItems] = useState<StagedActionCartItem[]>([]);
  const [cartOpen, setCartOpen] = useState(false);
  const [partialStaging, setPartialStaging] = useState<PartialStaging | null>(null);
  const [embeddedCarts, setEmbeddedCarts] = useState(0);
  const [cartCommits, setCartCommits] = useState(0);
  const [cartMeta, setCartMeta] = useState<WorkshopActionCartRecord | null>(null);
  const [sharedCarts, setSharedCarts] = useState<WorkshopCartSummary[]>([]);
  const [selectedCartId, setSelectedCartId] = useState<string>("");
  const [cartVersionConflict, setCartVersionConflict] = useState(false);
  const cartMetaRef = useRef<WorkshopActionCartRecord | null>(null);
  cartMetaRef.current = cartMeta;
  const urlHydratingRef = useRef(false);

  const visiblePages = useMemo(
    () => pages.filter((pg) => evaluateVisibilityRule(pg.visibleWhen, variables, objectSets)),
    [pages, variables, objectSets],
  );

  useEffect(() => {
    if (visiblePages.length > 0 && !visiblePages.some((p) => p.id === activePageId)) {
      setActivePageId(visiblePages[0].id);
    }
  }, [visiblePages, activePageId]);

  const effectiveActivePage = visiblePages.find((p) => p.id === activePageId) ?? visiblePages[0] ?? activePage;
  const effectiveWidgets = useMemo(
    () => (effectiveActivePage?.widgets ?? []).filter((w) => evaluateVisibilityRule(w.visibleWhen, variables, objectSets)),
    [effectiveActivePage, variables, objectSets],
  );

  const effectiveSession = useMemo<SessionConfig>(
    () => ({ ...session, scenarioId: localScenarioId }),
    [session, localScenarioId],
  );

  // An embedded app selects the scenario for all apps on the page, since they share the cart and its scenario.
  const changeSession = useCallback(
    (patch: Partial<SessionConfig>) => {
      if (patch.scenarioId !== undefined) setLocalScenarioId(patch.scenarioId);
      onSessionChange?.(patch);
    },
    [onSessionChange],
  );

  // Sync local scenario when parent session changes.
  useEffect(() => {
    setLocalScenarioId(session.scenarioId || "");
  }, [session.scenarioId]);

  const initialVarParamsKey = useMemo(() => JSON.stringify(initialVarParams ?? {}), [initialVarParams]);

  const urlSyncedVars = useMemo(
    () => (appSpec.variables ?? []).filter((v) => v.syncToUrl && (v.kind === "scalar" || v.kind === "selectedObject")),
    [appSpec.variables],
  );

  // Initialize variable slots whenever the active WorkshopApp, ontology, or deep-link initialVarParams change.
  useEffect(() => {
    urlHydratingRef.current = true;
    const incomingVars: Record<string, string> = { ...(initialVarParams ?? {}) };
    if (typeof window !== "undefined") {
      const sp = new URLSearchParams(window.location.search);
      if (Object.keys(incomingVars).length === 0 && syncUrl) {
        sp.forEach((val, key) => {
          if (key.startsWith("var_") && val) {
            incomingVars[key.slice(4)] = val;
          }
        });
      }
      // Hydrate VW019 syncToUrl variables directly from URL query parameters.
      for (const v of urlSyncedVars) {
        const paramKey = (v.urlParam || v.name).trim();
        const urlVal = sp.get(paramKey);
        if (urlVal !== null && urlVal !== "" && incomingVars[v.name] === undefined) {
          incomingVars[v.name] = urlVal;
          const typeVal = sp.get(`${paramKey}_type`);
          if (typeVal && incomingVars[`${v.name}.type`] === undefined) {
            incomingVars[`${v.name}.type`] = typeVal;
          }
        }
      }
    }
    const initVars: Record<string, unknown> = {};
    const initSets: Record<string, ObjectSetState> = {};
    const pendingSelectedFetches: Array<{ varName: string; objectType: string; pk: string }> = [];

    for (const v of appSpec.variables ?? []) {
      if (v.kind === "objectSet" && (v.objectType || v.interfaceType)) {
        initSets[v.name] = {
          objectType: v.objectType ?? "",
          interfaceType: v.interfaceType,
          narrowToObjectType: "",
          filters: {},
          searchText: "",
          rows: [],
          loading: true,
        };
      } else if (v.kind === "scalar") {
        const rawIncoming = incomingVars[v.name];
        if (rawIncoming !== undefined && rawIncoming !== "") {
          if (typeof v.defaultValue === "number" && !Number.isNaN(Number(rawIncoming))) {
            initVars[v.name] = Number(rawIncoming);
          } else if (typeof v.defaultValue === "boolean") {
            initVars[v.name] = rawIncoming === "true";
          } else {
            initVars[v.name] = rawIncoming;
          }
        } else {
          initVars[v.name] = v.defaultValue ?? "";
        }
      } else if (v.kind === "selectedObject") {
        const rawPk = (incomingVars[v.name] ?? "").trim();
        // Links made before the type was carried name only the key, which is enough for one object type.
        const incomingType = (incomingVars[`${v.name}.type`] ?? "").trim() || v.objectType || "";
        const target = { objectType: v.objectType, interface: v.interfaceType };
        initVars[v.name] = null;
        if (rawPk && acceptsObjectType(ontology, target, incomingType)) {
          // Seed placeholder so initial objectSet auto-selection never clobbers the deep-linked object.
          initVars[v.name] = { type: incomingType, pk: rawPk, properties: {} } as ObjectView;
          pendingSelectedFetches.push({ varName: v.name, objectType: incomingType, pk: rawPk });
        } else if (rawPk) {
          toast(
            incomingType
              ? t("workshopOps.crossAppObjectRejected", {
                  target: v.name,
                  ...objectTypeMismatch(ontology, target, { type: incomingType, pk: rawPk }),
                })
              : t("workshopOps.crossAppObjectWithoutType", { target: v.name, pk: rawPk }),
            { tone: "warning" },
          );
        }
      } else {
        initVars[v.name] = null;
      }
    }
    setVariables(initVars);
    setObjectSets(initSets);
    setDrawerState(null);
    setRefreshTick((t) => t + 1);
    const clearHydrate = window.setTimeout(() => {
      urlHydratingRef.current = false;
    }, 0);

    let cancelled = false;
    for (const item of pendingSelectedFetches) {
      getObject(effectiveSession, item.objectType, item.pk)
        .then((obj) => {
          if (!cancelled) {
            setVariables((prev) => ({ ...prev, [item.varName]: obj }));
          }
        })
        .catch(() => {
          // Clear unauthorized or missing deep-linked objects under the recipient's live permissions.
          if (!cancelled) {
            setVariables((prev) => ({ ...prev, [item.varName]: null }));
          }
        });
    }
    return () => {
      cancelled = true;
      window.clearTimeout(clearHydrate);
    };
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [appSpec.apiName, ontology.apiName, initialVarParamsKey]);

  // VW019: 2-way URL synchronization via history.replaceState and popstate (top-level Workshop apps).
  useEffect(() => {
    if (outerCart || !syncUrl || urlSyncedVars.length === 0 || typeof window === "undefined") return;
    if (urlHydratingRef.current) return;
    const sp = new URLSearchParams(window.location.search);
    let mutated = false;
    for (const v of urlSyncedVars) {
      const paramKey = (v.urlParam || v.name).trim();
      const val = variables[v.name];
      if (v.kind === "scalar") {
        const strVal = val === null || val === undefined ? "" : String(val);
        if (strVal !== "") {
          if (sp.get(paramKey) !== strVal) {
            sp.set(paramKey, strVal);
            mutated = true;
          }
        } else if (sp.has(paramKey)) {
          sp.delete(paramKey);
          mutated = true;
        }
      } else if (v.kind === "selectedObject") {
        const obj = val && typeof val === "object" && "pk" in (val as Record<string, unknown>) ? (val as ObjectView) : null;
        if (obj?.pk) {
          if (sp.get(paramKey) !== obj.pk) {
            sp.set(paramKey, obj.pk);
            mutated = true;
          }
          if (v.interfaceType && obj.type && sp.get(`${paramKey}_type`) !== obj.type) {
            sp.set(`${paramKey}_type`, obj.type);
            mutated = true;
          }
        } else if (sp.has(paramKey)) {
          sp.delete(paramKey);
          sp.delete(`${paramKey}_type`);
          mutated = true;
        }
      }
    }
    if (mutated) {
      const qs = sp.toString();
      const nextUrl = `${window.location.pathname}${qs ? `?${qs}` : ""}${window.location.hash}`;
      window.history.replaceState(window.history.state, "", nextUrl);
    }
  }, [outerCart, syncUrl, urlSyncedVars, variables]);

  useEffect(() => {
    if (outerCart || !syncUrl || urlSyncedVars.length === 0 || typeof window === "undefined") return;
    const onPopState = () => {
      const sp = new URLSearchParams(window.location.search);
      urlHydratingRef.current = true;
      for (const v of urlSyncedVars) {
        const paramKey = (v.urlParam || v.name).trim();
        const raw = sp.get(paramKey);
        if (v.kind === "scalar") {
          let nextVal: unknown = v.defaultValue ?? "";
          if (raw !== null && raw !== "") {
            if (typeof v.defaultValue === "number" && !Number.isNaN(Number(raw))) {
              nextVal = Number(raw);
            } else if (typeof v.defaultValue === "boolean") {
              nextVal = raw === "true";
            } else {
              nextVal = raw;
            }
          }
          setVariables((prev) => ({ ...prev, [v.name]: nextVal }));
        } else if (v.kind === "selectedObject") {
          const pk = (raw ?? "").trim();
          const objType = (sp.get(`${paramKey}_type`) ?? "").trim() || v.objectType || "";
          if (!pk || !objType) {
            setVariables((prev) => ({ ...prev, [v.name]: null }));
          } else {
            void getObject(effectiveSession, objType, pk)
              .then((obj) => setVariables((prev) => ({ ...prev, [v.name]: obj })))
              .catch(() => setVariables((prev) => ({ ...prev, [v.name]: null })));
          }
        }
      }
      window.setTimeout(() => {
        urlHydratingRef.current = false;
      }, 0);
    };
    window.addEventListener("popstate", onPopState);
    return () => window.removeEventListener("popstate", onPopState);
  }, [outerCart, syncUrl, urlSyncedVars, effectiveSession]);

  // Load scenarios when any page in the app includes a scenario_bar or scenario_matrix widget.
  useEffect(() => {
    const hasScenarioWidget = allWidgets.some((w) => w.kind === "scenario_bar" || w.kind === "scenario_matrix");
    if (!hasScenarioWidget) return;
    listScenarios(session)
      .then((list) => setScenarios(list))
      .catch(() => setScenarios([]));
  }, [allWidgets, session]);

  const setVariable = useCallback(
    (name: string, value: unknown) => {
      setVariables((prev) => ({ ...prev, [name]: value }));
      onEmitVariableChange?.(name, value);
    },
    [onEmitVariableChange],
  );

  // Sync bound input variables pushed from a parent WorkshopApp into this embedded_module.
  useEffect(() => {
    if (!boundInputVars || Object.keys(boundInputVars).length === 0) return;
    setVariables((prev) => {
      let changed = false;
      const next = { ...prev };
      for (const [k, v] of Object.entries(boundInputVars)) {
        if (prev[k] !== v) {
          next[k] = v;
          changed = true;
        }
      }
      return changed ? next : prev;
    });
  }, [boundInputVars]);

  const persistCartToServer = useCallback(
    async (nextItems: StagedActionCartItem[], nextCollaborators?: string[]) => {
      if (outerCart || !appSpec.enableActionCart) return;
      const cur = cartMetaRef.current;
      try {
        const resp = await saveWorkshopActionCart(effectiveSession, appSpec.apiName, {
          cartId: cur?.id || undefined,
          scenarioId: effectiveSession.scenarioId || "",
          items: nextItems.map((it) => ({
            id: it.id,
            actionType: it.actionType,
            label: it.label,
            parameters: it.parameters,
            addedBy: it.addedBy,
          })),
          collaborators: nextCollaborators ?? cur?.collaborators,
          expectedVersion: cur && cur.version > 0 ? cur.version : undefined,
        });
        setCartMeta(resp.cart);
        setSharedCarts(resp.sharedCarts ?? []);
        setCartVersionConflict(false);
      } catch (e) {
        if (e instanceof ApiError && e.errorCode === "CART_VERSION_CONFLICT") {
          setCartVersionConflict(true);
        }
        // Offline / unit-test mock mode without cart backend stays functional locally.
      }
    },
    [appSpec.apiName, appSpec.enableActionCart, effectiveSession, outerCart],
  );

  const loadPersistedCart = useCallback(
    async (overrideCartId?: string) => {
      if (outerCart || !appSpec.enableActionCart) return;
      try {
        const resp = await getWorkshopActionCart(effectiveSession, appSpec.apiName, {
          scenarioId: effectiveSession.scenarioId || "",
          cartId: overrideCartId ?? (selectedCartId || undefined),
        });
        setCartMeta(resp.cart);
        setSharedCarts(resp.sharedCarts ?? []);
        setCartVersionConflict(false);
        const hydrated: StagedActionCartItem[] = (resp.cart.items ?? []).map((it) => ({
          id: it.id,
          actionType: it.actionType,
          label: it.label,
          parameters: it.parameters ?? {},
          addedBy: it.addedBy,
          validationStatus: "VALIDATING",
        }));
        setCartItems(hydrated);
        await Promise.all(
          hydrated.map(async (it) => {
            try {
              await validateAction(effectiveSession, it.actionType, it.parameters);
              setCartItems((prev) =>
                prev.map((x) => (x.id === it.id ? { ...x, validationStatus: "VALID", validationError: undefined } : x)),
              );
            } catch (verr) {
              setCartItems((prev) =>
                prev.map((x) =>
                  x.id === it.id ? { ...x, validationStatus: "INVALID", validationError: translateApiError(verr, t) } : x,
                ),
              );
            }
          }),
        );
      } catch {
        // Ignore when cart service is unavailable in unit-test mock environments.
      }
    },
    [appSpec.apiName, appSpec.enableActionCart, effectiveSession, outerCart, selectedCartId, t],
  );

  useEffect(() => {
    void loadPersistedCart();
  }, [loadPersistedCart]);

  const updateCartItems = useCallback(
    (updater: (prev: StagedActionCartItem[]) => StagedActionCartItem[]) => {
      setCartItems((prev) => {
        const next = updater(prev);
        // Persist structural changes (add/remove/clear) to edits.workshop_action_cart.
        if (next.length !== prev.length || next.some((it, i) => it.id !== prev[i]?.id)) {
          void persistCartToServer(next);
        }
        return next;
      });
    },
    [persistCartToServer],
  );

  const stageActionToCart = useCallback(
    (actionType: string, parameters: Record<string, unknown>, label?: string) => {
      const id = `cart_${Date.now()}_${Math.random().toString(36).slice(2, 7)}`;
      const item: StagedActionCartItem = {
        id,
        actionType,
        label,
        parameters,
        addedBy: effectiveSession.actor || undefined,
        validationStatus: "VALIDATING",
      };
      updateCartItems((prev) => [...prev, item]);
      toast(t("viewsDossiersWorkshop.actionCartAddedToast"), { tone: "info" });
      // The rest of the cart goes to a scenario that the cart made and has not finished, if there is one.
      const target = partialStaging?.createdByCart
        ? { ...effectiveSession, scenarioId: partialStaging.scenarioId }
        : effectiveSession;
      void validateAction(target, actionType, parameters)
        .then(() => {
          setCartItems((prev) =>
            prev.map((x) => (x.id === id ? { ...x, validationStatus: "VALID", validationError: undefined } : x)),
          );
        })
        .catch((err) => {
          setCartItems((prev) =>
            prev.map((x) =>
              x.id === id ? { ...x, validationStatus: "INVALID", validationError: translateApiError(err, t) } : x,
            ),
          );
        });
    },
    [effectiveSession, partialStaging, t, toast, updateCartItems],
  );

  const attachEmbeddedCart = useCallback(() => {
    setEmbeddedCarts((n) => n + 1);
    return () => setEmbeddedCarts((n) => n - 1);
  }, []);
  const ownCart = useMemo<WorkshopActionCartHost>(
    () => ({
      stage: stageActionToCart,
      open: () => setCartOpen(true),
      attach: attachEmbeddedCart,
      commits: cartCommits,
    }),
    [attachEmbeddedCart, cartCommits, stageActionToCart],
  );
  const cart = outerCart ?? ownCart;
  const attachToOuterCart = appSpec.enableActionCart ? outerCart?.attach : undefined;
  useEffect(() => attachToOuterCart?.(), [attachToOuterCart]);
  // An embedded app may be gone, for example after a change of page, while its actions are still in the cart.
  const showCart =
    !outerCart && (appSpec.enableActionCart || embeddedCarts > 0 || cartItems.length > 0 || partialStaging !== null);

  const refreshAll = useCallback(() => {
    setRefreshTick((t) => t + 1);
  }, []);

  const seenCommits = useRef(cart.commits);
  useEffect(() => {
    if (seenCommits.current === cart.commits) return;
    seenCommits.current = cart.commits;
    refreshAll();
  }, [cart.commits, refreshAll]);

  // Live SSE streaming for objectSet variables declaring live: true (VW011).
  useEffect(() => {
    const liveVars = (appSpec.variables ?? []).filter((v) => v.kind === "objectSet" && v.live && (v.objectType || v.interfaceType));
    if (liveVars.length === 0) {
      setLiveStatus("idle");
      return;
    }
    setLiveStatus("connecting");
    const controllers: AbortController[] = [];
    const timers: number[] = [];
    let active = true;

    for (const v of liveVars) {
      const debounce = v.debounceMs && v.debounceMs >= 100 ? v.debounceMs : 800;
      let pendingTimer: number | null = null;
      const ctrl = watchObjectSetStream(
        effectiveSession,
        v.interfaceType ? { base: { interfaceType: v.interfaceType } } : { base: { objectType: v.objectType } },
        {
          onReady: () => {
            if (active) setLiveStatus("connected");
          },
          onDelta: () => {
            if (!active) return;
            if (pendingTimer !== null) window.clearTimeout(pendingTimer);
            pendingTimer = window.setTimeout(() => {
              setRefreshTick((tick) => tick + 1);
            }, debounce);
            timers.push(pendingTimer);
          },
          onError: () => {
            if (active) setLiveStatus("disconnected");
          },
        },
      );
      controllers.push(ctrl);
    }

    return () => {
      active = false;
      for (const c of controllers) c.abort();
      for (const tm of timers) window.clearTimeout(tm);
    };
  }, [appSpec.apiName, appSpec.variables, effectiveSession]);

  // Fetch every declared objectSet variable whenever its filters, geofence, NL2Query AST, scenario, active page, or refreshTick change.
  const objectSetFilterSignature = useMemo(() => {
    return Object.entries(objectSets)
      .map(
        ([k, s]) =>
          `${k}:${s.objectType}:${s.interfaceType ?? ""}:${s.narrowToObjectType ?? ""}:${JSON.stringify(s.filters)}:${s.searchText}:${JSON.stringify(s.spatial ?? null)}:${JSON.stringify(s.extraWhere ?? null)}`,
      )
      .join("|");
  }, [objectSets]);

  const derivedVars = useMemo<WorkshopVariableSpec[]>(
    () => (appSpec.variables ?? []).filter((v) => v.kind === "function" || v.kind === "aggregation"),
    [appSpec.variables],
  );

  const nonDerivedVarsSignature = useMemo(() => {
    const derivedNames = new Set(derivedVars.map((d) => d.name));
    const snap: Record<string, unknown> = {};
    for (const [k, v] of Object.entries(variables)) {
      if (derivedNames.has(k)) continue;
      if (v && typeof v === "object" && "pk" in (v as Record<string, unknown>)) {
        const obj = v as ObjectView;
        snap[k] = { pk: obj.pk, version: obj.version };
      } else {
        snap[k] = v;
      }
    }
    return JSON.stringify(snap);
  }, [variables, derivedVars]);

  // Reactive Derived Variables Engine (300ms debounce + AbortController cancelling stale in-flight requests).
  useEffect(() => {
    if (derivedVars.length === 0) return;
    const ac = new AbortController();
    const timer = setTimeout(() => {
      for (const dv of derivedVars) {
        if (dv.kind === "aggregation" && dv.sourceVariable && dv.aggregation) {
          const srcSet = objectSets[dv.sourceVariable];
          const hasValidTarget = Boolean(
            srcSet &&
              ((srcSet.interfaceType && ontology.interfaceTypes?.[srcSet.interfaceType]) ||
                (srcSet.objectType && ontology.objectTypes[srcSet.objectType])),
          );
          if (!srcSet || !hasValidTarget) continue;
          const op = dv.aggregation.op || "count";
          const metricsSpec = [
            {
              name: "value",
              op,
              ...(op === "count" ? {} : { field: dv.aggregation.field }),
              ...(dv.aggregation.percentile != null ? { percentile: dv.aggregation.percentile } : {}),
            },
          ];
          setDerivedMeta((prev) => ({ ...prev, [dv.name]: { loading: true } }));
          const aggPromise = srcSet.interfaceType
            ? aggregateObjectSet(effectiveSession, {
                objectSet: buildWorkshopObjectSetAST(ontology, srcSet),
                metrics: metricsSpec,
              })
            : aggregateObjects(
                effectiveSession,
                srcSet.objectType,
                {
                  where: objectSetWhere(
                    ontology,
                    srcSet.objectType,
                    srcSet.filters,
                    srcSet.spatial,
                    srcSet.spatialField,
                    srcSet.extraWhere,
                  ),
                  metrics: metricsSpec,
                },
                { signal: ac.signal },
              );
          aggPromise
            .then((res) => {
              if (ac.signal.aborted) return;
              const rawVal = res.groups?.[0]?.metrics?.value;
              const numVal = rawVal == null ? (op === "count" ? 0 : null) : Number(rawVal);
              setVariables((prev) => ({ ...prev, [dv.name]: numVal }));
              setDerivedMeta((prev) => ({ ...prev, [dv.name]: { loading: false } }));
            })
            .catch((err) => {
              if (ac.signal.aborted) return;
              setDerivedMeta((prev) => ({ ...prev, [dv.name]: { loading: false, error: (err as Error).message } }));
            });
        } else if (dv.kind === "function" && dv.function) {
          const fnSpec = ontology.functionTypes?.[dv.function];
          if (!fnSpec) continue;
          const params: Record<string, unknown> = {};
          let missingRequired = false;
          for (const [pKey, pExpr] of Object.entries(dv.params ?? {})) {
            const val = resolveDerivedParamExpr(pExpr, variables, objectSets);
            if (val === undefined || val === null || val === "") {
              if (fnSpec.parameters?.[pKey]?.required) missingRequired = true;
            } else {
              params[pKey] = val;
            }
          }
          if (missingRequired) continue;
          setDerivedMeta((prev) => ({ ...prev, [dv.name]: { loading: true } }));
          const execPromise =
            fnSpec.kind === "llm"
              ? executeLogicFunction(effectiveSession, dv.function, params, { signal: ac.signal }).then((r) => r.result.output)
              : executeFunction(effectiveSession, dv.function, params, { signal: ac.signal }).then((r) => r.output);
          execPromise
            .then((out) => {
              if (ac.signal.aborted) return;
              setVariables((prev) => ({ ...prev, [dv.name]: out }));
              setDerivedMeta((prev) => ({ ...prev, [dv.name]: { loading: false } }));
            })
            .catch((err) => {
              if (ac.signal.aborted) return;
              setDerivedMeta((prev) => ({ ...prev, [dv.name]: { loading: false, error: (err as Error).message } }));
            });
        }
      }
    }, 300);

    return () => {
      clearTimeout(timer);
      ac.abort();
    };
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [derivedVars, nonDerivedVarsSignature, objectSetFilterSignature, effectiveSession.ontology, effectiveSession.scenarioId, effectiveSession.branch, refreshTick]);

  useEffect(() => {
    let cancelled = false;
    const entries = Object.entries(objectSets);
    if (entries.length === 0) return;

    for (const [varName, st] of entries) {
      const isIface = Boolean(st.interfaceType && ontology.interfaceTypes?.[st.interfaceType]);
      if (!isIface && !ontology.objectTypes[st.objectType]) continue;
      const where = objectSetWhere(
        ontology,
        st.objectType,
        st.filters,
        st.spatial,
        st.spatialField,
        st.extraWhere,
        st.interfaceType,
      );
      const osAst = isIface ? buildWorkshopObjectSetAST(ontology, st) : null;

      // A metric covers the whole object set, so the server computes it; the rows below are only its first page.
      for (const w of activeWidgets) {
        if (w.kind !== "metric_card" || w.inputVariable !== varName) continue;
        const op = w.metric?.op || "count";
        const field = w.metric?.field;
        const show = (state: MetricState) => {
          if (!cancelled) setMetrics((prev) => ({ ...prev, [w.id]: state }));
        };
        if (op !== "count" && !field) {
          show({ value: null, error: isEn ? `Metric ${op} needs a field` : `指标 ${op} 缺少字段` });
          continue;
        }
        show({ value: null });
        const metricDef = [
          {
            name: "value",
            op,
            ...(op === "count" ? {} : { field }),
            ...(w.metric?.percentile != null ? { percentile: w.metric.percentile } : {}),
          },
        ];
        const metricPromise = osAst
          ? aggregateObjectSet(effectiveSession, { objectSet: osAst, metrics: metricDef })
          : aggregateObjects(effectiveSession, st.objectType, { where, metrics: metricDef });
        metricPromise
          .then((res) => {
            const value = res.groups?.[0]?.metrics?.value;
            show({ value: value == null ? (op === "count" ? 0 : null) : Number(value), truncated: res.truncated });
          })
          .catch((err) => show({ value: null, error: (err as Error).message }));
      }

      const searchPromise = osAst
        ? searchObjectSet(effectiveSession, { objectSet: osAst, pageSize: 50 })
        : searchObjects(effectiveSession, st.objectType, { where, pageSize: 50 }, true);
      searchPromise
        .then((page) => {
          if (cancelled) return;
          const rows = page.data ?? [];
          setObjectSets((prev) => {
            const cur = prev[varName];
            if (!cur) return prev;
            return {
              ...prev,
              [varName]: { ...cur, rows, loading: false, error: undefined },
            };
          });
          // Auto-select first row for any selectedObject variable bound to an interactive set widget reading this objectSet.
          for (const w of allWidgets) {
            if (
              (w.kind === "object_table" ||
                w.kind === "tree_table" ||
                w.kind === "operational_queue" ||
                w.kind === "object_list" ||
                w.kind === "kanban_board" ||
                w.kind === "gantt_timeline" ||
                w.kind === "editable_grid") &&
              w.inputVariable === varName &&
              w.outputVariable
            ) {
              setVariables((prev) => {
                const existing = prev[w.outputVariable!] as ObjectView | null | undefined;
                if (existing) {
                  const updated = rows.find((r) => r.pk === existing.pk && r.type === existing.type);
                  return updated ? { ...prev, [w.outputVariable!]: updated } : prev;
                }
                return rows.length > 0 ? { ...prev, [w.outputVariable!]: rows[0] } : prev;
              });
            }
          }
        })
        .catch((err) => {
          if (cancelled) return;
          setObjectSets((prev) => {
            const cur = prev[varName];
            if (!cur) return prev;
            return { ...prev, [varName]: { ...cur, loading: false, error: (err as Error).message } };
          });
        });
    }
    return () => {
      cancelled = true;
    };
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [objectSetFilterSignature, activePageId, effectiveSession.scenarioId, effectiveSession.ontology, refreshTick]);

  const updateFilter = useCallback((varName: string, field: string, value: string) => {
    setObjectSets((prev) => {
      const cur = prev[varName];
      if (!cur) return prev;
      return {
        ...prev,
        [varName]: { ...cur, loading: true, filters: { ...cur.filters, [field]: value } },
      };
    });
  }, []);

  const updateNarrowTo = useCallback((varName: string, narrowToObjectType: string) => {
    setObjectSets((prev) => {
      const cur = prev[varName];
      if (!cur) return prev;
      return {
        ...prev,
        [varName]: { ...cur, loading: true, narrowToObjectType },
      };
    });
  }, []);

  const updateSpatialFilter = useCallback((varName: string, spatial: GeoSpatialQuery | null, spatialField?: string) => {
    setObjectSets((prev) => {
      const cur = prev[varName];
      if (!cur) return prev;
      return {
        ...prev,
        [varName]: { ...cur, loading: true, spatial, spatialField },
      };
    });
  }, []);

  const updateExtraWhere = useCallback((varName: string, extraWhere: Record<string, unknown> | null, nlSummary?: string) => {
    setObjectSets((prev) => {
      const cur = prev[varName];
      if (!cur) return prev;
      return {
        ...prev,
        [varName]: { ...cur, loading: true, extraWhere, nlSummary },
      };
    });
  }, []);

  const resetFilters = useCallback((varName?: string) => {
    setObjectSets((prev) => {
      if (varName) {
        const cur = prev[varName];
        if (!cur) return prev;
        return {
          ...prev,
          [varName]: { ...cur, loading: true, narrowToObjectType: "", filters: {}, searchText: "", spatial: null, extraWhere: null, nlSummary: undefined },
        };
      }
      const next: Record<string, ObjectSetState> = {};
      for (const [k, v] of Object.entries(prev)) {
        next[k] = { ...v, loading: true, narrowToObjectType: "", filters: {}, searchText: "", spatial: null, extraWhere: null, nlSummary: undefined };
      }
      return next;
    });
  }, []);

  // Capture strictly declarative zero-cache saved view state (never rows, objects, or primary keys).
  const captureSavedViewState = useCallback((): WorkshopSavedViewState => {
    const filters: Record<string, Record<string, string>> = {};
    const searchTexts: Record<string, string> = {};
    const geofences: Record<string, Record<string, unknown>> = {};
    for (const [varName, st] of Object.entries(objectSets)) {
      const cleanFields: Record<string, string> = {};
      for (const [f, val] of Object.entries(st.filters ?? {})) {
        if (val && val.trim()) cleanFields[f] = val.trim();
      }
      if (Object.keys(cleanFields).length > 0) {
        filters[varName] = cleanFields;
      }
      if (st.searchText && st.searchText.trim()) {
        searchTexts[varName] = st.searchText.trim();
      }
      if (st.spatial) {
        geofences[varName] = { ...(st.spatial as unknown as Record<string, unknown>), ...(st.spatialField ? { field: st.spatialField } : {}) };
      }
    }
    const scalarVariables: Record<string, unknown> = {};
    for (const v of appSpec.variables ?? []) {
      if (v.kind !== "scalar") continue;
      const val = variables[v.name];
      if (val !== undefined && val !== null && val !== "") {
        scalarVariables[v.name] = val;
      }
    }
    const out: WorkshopSavedViewState = {};
    if (Object.keys(filters).length > 0) out.filters = filters;
    if (Object.keys(searchTexts).length > 0) out.searchTexts = searchTexts;
    if (Object.keys(geofences).length > 0) out.geofences = geofences;
    if (Object.keys(scalarVariables).length > 0) out.scalarVariables = scalarVariables;
    return out;
  }, [appSpec.variables, objectSets, variables]);

  const applySavedViewState = useCallback(
    (saved: WorkshopSavedViewState) => {
      setObjectSets((prev) => {
        const next: Record<string, ObjectSetState> = {};
        for (const [k, st] of Object.entries(prev)) {
          const gf = saved.geofences?.[k];
          next[k] = {
            ...st,
            loading: true,
            filters: { ...(saved.filters?.[k] ?? {}) },
            searchText: saved.searchTexts?.[k] ?? "",
            spatial: gf ? (gf as unknown as GeoSpatialQuery) : null,
            spatialField: gf && typeof gf.field === "string" ? gf.field : st.spatialField,
            extraWhere: null,
            nlSummary: undefined,
          };
        }
        return next;
      });
      setVariables((prev) => {
        const next = { ...prev };
        for (const v of appSpec.variables ?? []) {
          if (v.kind !== "scalar") continue;
          if (saved.scalarVariables && Object.prototype.hasOwnProperty.call(saved.scalarVariables, v.name)) {
            next[v.name] = saved.scalarVariables[v.name];
          } else {
            next[v.name] = v.defaultValue ?? "";
          }
        }
        return next;
      });
    },
    [appSpec.variables],
  );

  const submitAction = useRepeatableApply();

  // Declarative strongly-typed event pipeline runner (strictly zero eval).
  const executeEvents = useCallback(
    async (
      actions: WorkshopEventActionSpec[] | undefined,
      ctx: EventContext,
      widgetOnActionSuccess?: WorkshopEventActionSpec[],
    ) => {
      if (!actions || actions.length === 0) return;
      const lookup = (name: string) => (name === "row" && ctx.row ? ctx.row : variables[name]);
      // Resolves the parameters of an action, or says why it cannot run on the bound object.
      const bindActionParams = (act: WorkshopEventActionSpec) => {
        const objects: Record<string, ObjectView> = {};
        const texts: Record<string, string> = {};
        for (const [name, expr] of Object.entries(act.paramBindings ?? {})) {
          const param = ontology.actionTypes?.[act.actionType ?? ""]?.parameters?.[name];
          const obj = boundParamObject(ontology, param, expr, lookup);
          if (param && obj) {
            const rejected = rejectedObjectReason(ontology, param, name, obj, t);
            if (rejected) return { objects, texts, rejected };
            objects[name] = obj;
            texts[name] = objectParamText(param, obj);
          } else {
            texts[name] = resolveBindingValue(expr, ctx, variables);
          }
        }
        return { objects, texts, rejected: undefined };
      };
      for (const act of actions) {
        switch (act.kind) {
          case "navigatePage":
            if (act.pageId) selectPage(act.pageId);
            break;
          case "navigateApp": {
            if (!act.targetApp) break;
            const resolvedBindings: Record<string, string> = {};
            const targetVars = ontology.workshopApps?.[act.targetApp]?.variables;
            for (const [tv, expr] of Object.entries(act.variableBindings ?? {})) {
              const obj = boundObject(expr, lookup);
              const val = obj ? obj.pk : resolveBindingValue(expr, ctx, variables).trim();
              if (!val) continue;
              resolvedBindings[tv] = val;
              // The target app checks the type; an app the caller cannot see here gets it as well.
              const kind = targetVars?.find((v) => v.name === tv)?.kind;
              if (obj && (!kind || kind === "selectedObject")) resolvedBindings[`${tv}.type`] = obj.type;
            }
            onNavigateApp?.({
              targetApp: act.targetApp,
              pageId: act.pageId || undefined,
              variableBindings: resolvedBindings,
            });
            break;
          }
          case "setVariable": {
            if (!act.targetVariable) break;
            const targetKind = appSpec.variables?.find((v) => v.name === act.targetVariable)?.kind;
            const obj = targetKind === "selectedObject" ? boundObject(act.value, lookup) : undefined;
            if (act.filterField && objectSets[act.targetVariable]) {
              const resolved = resolveEventTemplate(act.value, ctx, variables);
              updateFilter(act.targetVariable, act.filterField, resolved);
            } else if (obj) {
              setVariable(act.targetVariable, obj);
            } else if (act.value === "{{row}}" && ctx.row) {
              setVariable(act.targetVariable, ctx.row);
            } else {
              setVariable(act.targetVariable, resolveEventTemplate(act.value, ctx, variables));
            }
            break;
          }
          case "openDrawer": {
            const drawerTitle = localizeText(act.i18n, act.title || "", locale);
            if (act.objectView) {
              const targetObj =
                ctx.row ??
                ((act.targetVariable ? variables[act.targetVariable] : null) as ObjectView | null);
              if (targetObj) {
                setDrawerState({
                  kind: "objectView",
                  title: drawerTitle || t("appBuilder.drawerObjectTitle"),
                  object: targetObj,
                  viewSpecName: act.objectView,
                });
              }
            } else if (act.actionType) {
              const bound = bindActionParams(act);
              if (bound.rejected) {
                toast(bound.rejected, { tone: "warning" });
                break;
              }
              setDrawerState({
                kind: "action",
                title: drawerTitle || resolveLabel(ontology.actionTypes?.[act.actionType], locale, act.actionType),
                actionType: act.actionType,
                paramBindings: act.paramBindings,
                initialValues: bound.texts,
                onSuccessEvents: widgetOnActionSuccess,
                contextRow: ctx.row,
              });
            }
            break;
          }
          case "openActionDrawer": {
            if (!act.actionType) break;
            const drawerTitle = localizeText(act.i18n, act.title || "", locale);
            const bound = bindActionParams(act);
            if (bound.rejected) {
              toast(bound.rejected, { tone: "warning" });
              break;
            }
            setDrawerState({
              kind: "action",
              title: drawerTitle || resolveLabel(ontology.actionTypes?.[act.actionType], locale, act.actionType),
              actionType: act.actionType,
              paramBindings: act.paramBindings,
              initialValues: bound.texts,
              onSuccessEvents: widgetOnActionSuccess,
              contextRow: ctx.row,
            });
            break;
          }
          case "closeDrawer":
            setDrawerState(null);
            break;
          case "runAction": {
            if (!act.actionType) break;
            const bound = bindActionParams(act);
            if (bound.rejected) {
              toast(bound.rejected, { tone: "warning" });
              break;
            }
            const actionSpec = ontology.actionTypes?.[act.actionType];
            const payload: Record<string, unknown> = {};
            for (const [name, text] of Object.entries(bound.texts)) {
              const param = actionSpec?.parameters?.[name];
              const obj = bound.objects[name];
              payload[name] = !param ? text : obj ? objectParamValue(param, obj) : coerceActionParam(text, param);
            }
            try {
              const objects = [...Object.values(bound.objects), ...(ctx.row ? [ctx.row] : [])];
              const res = await submitAction(effectiveSession, act.actionType, payload, { objects });
              if (res.status === "PENDING_APPROVAL") {
                toast(
                  t("appBuilder.eventActionPendingApproval", { id: res.approvalId || res.actionRid || "pending" }),
                  { tone: "warning" },
                );
              } else {
                toast(t("appBuilder.eventActionSubmitted"), { tone: "success" });
              }
              refreshAll();
            } catch (e) {
              toast((e as Error).message, { tone: "danger" });
            }
            break;
          }
          case "stageAction": {
            if (!act.actionType) break;
            if (!appSpec.enableActionCart) {
              const app = localizeText(appSpec.i18n, appSpec.displayName || appSpec.apiName, locale);
              toast(t("viewsDossiersWorkshop.actionCartUnavailable", { app }), { tone: "warning" });
              break;
            }
            const bound = bindActionParams(act);
            if (bound.rejected) {
              toast(bound.rejected, { tone: "warning" });
              break;
            }
            const actionSpec = ontology.actionTypes?.[act.actionType];
            const payload: Record<string, unknown> = {};
            for (const [name, text] of Object.entries(bound.texts)) {
              const param = actionSpec?.parameters?.[name];
              const obj = bound.objects[name];
              payload[name] = !param ? text : obj ? objectParamValue(param, obj) : coerceActionParam(text, param);
            }
            cart.stage(act.actionType, payload, resolveLabel(actionSpec, locale, act.actionType));
            cart.open();
            break;
          }
          case "generateDossier": {
            if (!act.reportId) break;
            const params: Record<string, unknown> = {};
            let firstPk = ctx.row?.pk || "";
            for (const [k, raw] of Object.entries(act.paramBindings ?? {})) {
              const resolved = resolveEventTemplate(raw, ctx, variables);
              params[k] = resolved;
              if (!firstPk && resolved) firstPk = resolved;
            }
            try {
              const res = await generateLiveReportDossiers(effectiveSession, act.reportId, {
                objectPk: firstPk || undefined,
                objectType: ctx.row?.type,
                parameters: params,
              });
              const url = URL.createObjectURL(res.blob);
              const a = document.createElement("a");
              a.href = url;
              a.download = res.filename;
              document.body.appendChild(a);
              a.click();
              a.remove();
              setTimeout(() => URL.revokeObjectURL(url), 1000);
              toast(t("viewsDossiersWorkshop.dossierSuccessToast", { count: res.objectCount }), { tone: "success" });
            } catch (e) {
              toast(translateApiError(e, t), { tone: "danger" });
            }
            break;
          }
          case "refreshObjectSet":
            refreshAll();
            break;
          case "resetFilters":
            resetFilters(act.targetVariable || undefined);
            toast(t("appBuilder.eventFiltersReset"), { tone: "info" });
            break;
          default:
            break;
        }
      }
    },
    [appSpec, cart, effectiveSession, locale, objectSets, onNavigateApp, ontology, refreshAll, resetFilters, selectPage, setVariable, submitAction, t, toast, updateFilter, variables],
  );

  const colSpanClass = (span?: number) => {
    switch (span) {
      case 3:
        return "col-span-12 sm:col-span-6 lg:col-span-3";
      case 4:
        return "col-span-12 md:col-span-4";
      case 5:
        return "col-span-12 lg:col-span-5";
      case 6:
        return "col-span-12 lg:col-span-6";
      case 7:
        return "col-span-12 lg:col-span-7";
      case 8:
        return "col-span-12 lg:col-span-8";
      default:
        return "col-span-12";
    }
  };

  const renderWidgetGrid = () => (
    <div className="grid grid-cols-12 gap-4" data-testid={`workshop-page-${effectiveActivePage?.id ?? "main"}`}>
      {effectiveWidgets.map((w) => {
        const title = localizeText(w.i18n, w.title || w.id, locale);
        const spanCls = colSpanClass(w.colSpan);

        if (w.kind === "scenario_bar") {
          return (
            <div key={w.id} className={spanCls}>
              <Card>
                <CardBody className="py-2.5 flex flex-wrap items-center justify-between gap-2">
                  <div className="flex items-center gap-2 text-[12.5px] font-medium">
                    <GitBranch size={14} style={{ color: "var(--accent)" }} />
                    <span>{title}</span>
                    {localScenarioId ? (
                      <Badge tone="amber" mono>
                        {t("appBuilder.sandboxTag")}: {localScenarioId}
                      </Badge>
                    ) : (
                      <Badge tone="green">{t("appBuilder.productionLive")}</Badge>
                    )}
                  </div>
                  <div className="flex items-center gap-2">
                    <Select
                      value={localScenarioId}
                      onChange={(e) => {
                        changeSession({ scenarioId: e.target.value });
                      }}
                      className="h-8 text-[12px] min-w-[200px]"
                    >
                      <option value="">{t("appBuilder.productionLive")}</option>
                      {scenarios.map((sc) => (
                        <option key={sc.scenarioId} value={sc.scenarioId}>
                          {sc.name} ({sc.status})
                        </option>
                      ))}
                    </Select>
                    <Button size="xs" icon={<RefreshCw size={12} />} onClick={refreshAll}>
                      {t("common.refresh")}
                    </Button>
                  </div>
                </CardBody>
              </Card>
            </div>
          );
        }

        if (w.kind === "filter_bar") {
          const targetVar = w.outputVariable || w.inputVariable || "";
          const setState = objectSets[targetVar];
          const ot = setState?.objectType ? ontology.objectTypes[setState.objectType] : undefined;
          const it = setState?.interfaceType ? ontology.interfaceTypes?.[setState.interfaceType] : undefined;
          const filterProps = ot?.properties ?? it?.properties ?? {};
          const implTypes = setState?.interfaceType
            ? Object.values(ontology.objectTypes ?? {})
                .filter((cand) => (cand.implements ?? []).includes(setState.interfaceType!))
                .sort((a, b) => a.apiName.localeCompare(b.apiName))
            : [];
          const nlOpen = Boolean(nlBarOpenByWidget[w.id]);
          return (
            <div key={w.id} className={spanCls}>
              <Card>
                <CardBody className="py-2.5 flex flex-col gap-2.5">
                  <div className="flex flex-wrap items-end gap-3">
                    <div className="flex items-center gap-1.5 text-[12px] font-semibold self-center mr-1" style={{ color: "var(--text-secondary)" }}>
                      <Filter size={13} style={{ color: "var(--accent)" }} />
                      <span>{title}</span>
                    </div>
                    {setState?.interfaceType && implTypes.length > 0 && (
                      <div className="min-w-[180px] flex-1 max-w-[240px]">
                        <div className="text-[10.5px] mb-1 font-medium" style={{ color: "var(--text-muted)" }}>
                          {t("polymorphic.narrowToLabel")}
                        </div>
                        <Select
                          value={setState.narrowToObjectType ?? ""}
                          onChange={(e) => updateNarrowTo(targetVar, e.target.value)}
                          className="h-8 text-[12px]"
                          data-testid={`filter-narrow-${w.id}`}
                        >
                          <option value="">{t("polymorphic.narrowToAll")}</option>
                          {implTypes.map((impl) => (
                            <option key={impl.apiName} value={impl.apiName}>
                              {resolveLabel(impl, locale, impl.apiName)} ({impl.apiName})
                            </option>
                          ))}
                        </Select>
                      </div>
                    )}
                    {(w.filterFields ?? []).map((ff) => {
                      const prop = filterProps[ff];
                      const enumOpts =
                        prop?.constraints?.enum ??
                        (prop?.valueType ? ontology.valueTypes?.[prop.valueType]?.constraints?.enum : undefined);
                      const curVal = setState?.filters?.[ff] ?? "";
                      return (
                        <div key={ff} className="min-w-[160px] flex-1 max-w-[240px]">
                          <div className="text-[10.5px] mb-1 font-medium" style={{ color: "var(--text-muted)" }}>
                            {resolveLabel(prop, locale, ff)}
                          </div>
                          {enumOpts && enumOpts.length > 0 ? (
                            <Select
                              value={curVal}
                              onChange={(e) => updateFilter(targetVar, ff, e.target.value)}
                              className="h-8 text-[12px]"
                              data-testid={`filter-${w.id}-${ff}`}
                            >
                              <option value="">{t("common.all")}</option>
                              {enumOpts.map((ev) => {
                                const lbl = resolveEnumLabel(ev, prop, ontology, locale);
                                return (
                                  <option key={ev} value={ev}>
                                    {lbl.label} ({ev})
                                  </option>
                                );
                              })}
                            </Select>
                          ) : (
                            <Input
                              value={curVal}
                              onChange={(e) => updateFilter(targetVar, ff, e.target.value)}
                              placeholder={isEn ? `Filter ${resolveLabel(prop, locale, ff)}...` : `搜索 ${resolveLabel(prop, locale, ff)}...`}
                              className="h-8 text-[12px]"
                              data-testid={`filter-${w.id}-${ff}`}
                            />
                          )}
                        </div>
                      );
                    })}
                    <Button
                      size="xs"
                      variant={nlOpen ? "primary" : "default"}
                      icon={<Sparkles size={11} />}
                      onClick={() => setNlBarOpenByWidget((prev) => ({ ...prev, [w.id]: !prev[w.id] }))}
                      data-testid={`filter-nl-toggle-${w.id}`}
                    >
                      {t("nl2query.toggleBtn")}
                    </Button>
                    <Button size="xs" icon={<RotateCcw size={11} />} onClick={() => resetFilters(targetVar)}>
                      {t("common.reset")}
                    </Button>
                    {setState?.nlSummary && (
                      <Badge tone="ai" className="text-[11px]">
                        {setState.nlSummary}
                      </Badge>
                    )}
                  </div>
                  {nlOpen && setState && (
                    <NL2QueryBar
                      compact
                      session={effectiveSession}
                      objectType={setState.objectType}
                      onApply={(plan, chips, effectiveWhere) => {
                        updateExtraWhere(targetVar, effectiveWhere ?? null, chips.map((c) => c.summary).join(" · ") || plan.explanation);
                      }}
                      onClear={() => updateExtraWhere(targetVar, null, undefined)}
                    />
                  )}
                </CardBody>
              </Card>
            </div>
          );
        }

        if (w.kind === "metric_card") {
          const isDerivedOrScalarVar = Boolean(w.inputVariable && !objectSets[w.inputVariable]);
          const op = w.metric?.op || (isDerivedOrScalarVar ? "derived" : "count");
          const field = w.metric?.field;
          const derivedVal = isDerivedOrScalarVar && w.inputVariable ? variables[w.inputVariable] : undefined;
          const dMeta = isDerivedOrScalarVar && w.inputVariable ? derivedMeta[w.inputVariable] : undefined;
          const metric: MetricState = isDerivedOrScalarVar
            ? {
                value: typeof derivedVal === "number" ? derivedVal : null,
                error: dMeta?.error,
              }
            : metrics[w.id] ?? { value: null };
          const displayText = isDerivedOrScalarVar
            ? dMeta?.loading
              ? "..."
              : derivedVal === null || derivedVal === undefined || derivedVal === ""
                ? "—"
                : typeof derivedVal === "number"
                  ? derivedVal.toLocaleString(undefined, { maximumFractionDigits: 2 })
                  : typeof derivedVal === "object"
                    ? JSON.stringify(derivedVal)
                    : String(derivedVal)
            : metric.value === null
              ? "—"
              : metric.value.toLocaleString(undefined, { maximumFractionDigits: op === "count" ? 0 : 1 });
          const tone = (w.metric?.tone as BadgeTone) || (isDerivedOrScalarVar ? "ai" : "blue");
          return (
            <div key={w.id} className={spanCls}>
              <Card className="overflow-hidden" data-testid={`workshop-metric-${w.id}`}>
                <CardBody className="py-3.5 flex flex-wrap items-start justify-between gap-2">
                  <div className="min-w-0 flex-1">
                    <div className="text-[11.5px]" style={{ color: "var(--text-muted)" }}>
                      {title}
                    </div>
                    <div className="text-[22px] font-bold font-mono-num mt-1" style={{ color: "var(--text-primary)" }}>
                      {displayText}
                      {metric.truncated && "+"}
                      {w.metric?.unit && (
                        <span className="text-[12px] font-normal ml-1.5" style={{ color: "var(--text-muted)" }}>
                          {w.metric.unit}
                        </span>
                      )}
                    </div>
                    {(metric.error || metric.truncated) && (
                      <div className="text-[11px] mt-0.5" style={{ color: "var(--danger-text, var(--text-muted))" }}>
                        {metric.error ||
                          (isEn ? "Too many objects: only part of them is counted" : "对象过多，只统计了一部分")}
                      </div>
                    )}
                  </div>
                  <Badge tone={tone} mono className="max-w-full truncate">
                    {isDerivedOrScalarVar
                      ? `VAR(${w.inputVariable})`
                      : `${op.toUpperCase()}${field ? `(${field})` : ""}`}
                  </Badge>
                </CardBody>
              </Card>
            </div>
          );
        }

        if (w.kind === "chart") {
          const setState = w.inputVariable ? objectSets[w.inputVariable] : undefined;
          const otName = w.objectType || setState?.objectType || "";
          return (
            <div key={w.id} className={spanCls}>
              <WorkshopChartWidget
                ontology={ontology}
                session={effectiveSession}
                widget={w}
                title={title}
                objectType={otName}
                interfaceType={setState?.interfaceType}
                narrowToObjectType={setState?.narrowToObjectType}
                filters={setState?.filters ?? {}}
                refreshTick={refreshTick}
                onGroupClick={(groupVal) => {
                  void executeEvents(w.events?.onChartClick, { clickedGroup: groupVal });
                }}
              />
            </div>
          );
        }

        if (w.kind === "quiver_card") {
          return (
            <div key={w.id} className={spanCls}>
              <WorkshopQuiverCardWidget
                ontology={ontology}
                session={effectiveSession}
                widget={w}
                title={title}
                variables={variables}
                objectSets={objectSets}
                refreshTick={refreshTick}
                onChartClick={(groupKey, value) => {
                  void executeEvents(w.events?.onChartClick, { clickedGroup: groupKey, clickedValue: value });
                }}
              />
            </div>
          );
        }

        if (w.kind === "process_flow") {
          const setState = w.inputVariable ? objectSets[w.inputVariable] : undefined;
          const otName = setState?.objectType || w.objectType || "";
          const targetVar = w.processFlow?.targetVariable || w.outputVariable || w.inputVariable || "";
          const excludeOwnExtra = Boolean(targetVar && targetVar === w.inputVariable);
          const baseWhere =
            setState && otName
              ? objectSetWhere(
                  ontology,
                  otName,
                  setState.filters,
                  setState.spatial,
                  setState.spatialField,
                  excludeOwnExtra ? null : setState.extraWhere,
                )
              : undefined;
          return (
            <div key={w.id} className={spanCls}>
              <WorkshopProcessFlowWidget
                ontology={ontology}
                session={effectiveSession}
                widget={w}
                title={title}
                objectType={otName}
                baseWhere={baseWhere}
                refreshTick={refreshTick}
                onApplyCohort={(extraWhere, summaryLabel) => {
                  if (targetVar) {
                    updateExtraWhere(targetVar, extraWhere, summaryLabel);
                  }
                }}
                onNodeEvents={(node) => {
                  void executeEvents(w.events?.onNodeClick, {
                    clickedGroup: node.state,
                    clickedValue: node.enteredCount,
                  });
                }}
                onEdgeEvents={(edge) => {
                  void executeEvents(w.events?.onEdgeClick, {
                    clickedGroup: `${edge.fromState}->${edge.toState}`,
                    clickedValue: edge.count,
                  });
                }}
              />
            </div>
          );
        }

        if (w.kind === "button_group") {
          return (
            <div key={w.id} className={spanCls}>
              <Card data-testid={`workshop-buttons-${w.id}`}>
                <CardBody className="py-2.5 flex flex-wrap items-center justify-between gap-2">
                  {w.title && (
                    <span className="text-[12.5px] font-semibold" style={{ color: "var(--text-secondary)" }}>
                      {title}
                    </span>
                  )}
                  <div className="flex flex-wrap items-center gap-2">
                    {(w.buttons ?? []).map((btn) => (
                      <Button
                        key={btn.id}
                        size="sm"
                        variant={
                          btn.variant === "primary" || btn.variant === "danger" || btn.variant === "ghost"
                            ? btn.variant
                            : "default"
                        }
                        data-testid={`workshop-btn-${btn.id}`}
                        onClick={() => void executeEvents(btn.events, {}, w.events?.onActionSuccess)}
                      >
                        {localizeText(btn.i18n, btn.label, locale)}
                      </Button>
                    ))}
                  </div>
                </CardBody>
              </Card>
            </div>
          );
        }

        if (w.kind === "semantic_search") {
          const setState = w.inputVariable ? objectSets[w.inputVariable] : undefined;
          const otName = w.objectType || setState?.objectType || "";
          return (
            <div key={w.id} className={spanCls}>
              <WorkshopSemanticSearchWidget
                ontology={ontology}
                session={effectiveSession}
                widget={w}
                title={title}
                objectType={otName}
                filters={setState?.filters ?? {}}
                onSelectRow={(row) => {
                  if (w.outputVariable) setVariable(w.outputVariable, row);
                  void executeEvents(w.events?.onRowClick, { row });
                }}
              />
            </div>
          );
        }

        if (w.kind === "object_table") {
          const setState = w.inputVariable ? objectSets[w.inputVariable] : undefined;
          const selected = (w.outputVariable ? variables[w.outputVariable] : null) as ObjectView | null;
          return (
            <div key={w.id} className={spanCls}>
              <WorkshopObjectTableWidget
                widget={{ ...w, objectType: w.objectType || setState?.objectType }}
                title={title}
                ontology={ontology}
                session={effectiveSession}
                locale={locale}
                interfaceType={setState?.interfaceType}
                rows={setState?.rows ?? []}
                loading={Boolean(setState?.loading)}
                error={setState?.error}
                selectedRow={selected}
                onSelectRow={(row) => {
                  if (w.outputVariable) setVariable(w.outputVariable, row);
                  void executeEvents(w.events?.onRowClick, { row }, w.events?.onActionSuccess);
                }}
                onRefresh={refreshAll}
              />
            </div>
          );
        }

        if (w.kind === "tree_table") {
          const setState = w.inputVariable ? objectSets[w.inputVariable] : undefined;
          const otName = w.objectType || setState?.objectType || "";
          const baseWhere = setState
            ? objectSetWhere(ontology, setState.objectType, setState.filters, setState.spatial, setState.spatialField, setState.extraWhere)
            : undefined;
          const selected = (w.outputVariable ? variables[w.outputVariable] : null) as ObjectView | null;
          return (
            <div key={w.id} className={spanCls}>
              <WorkshopTreeTableWidget
                widget={{ ...w, objectType: otName }}
                title={title}
                ontology={ontology}
                session={effectiveSession}
                locale={locale}
                objectType={otName}
                baseWhere={baseWhere}
                refreshTick={refreshTick}
                selectedRow={selected}
                onSelectRow={(row) => {
                  if (w.outputVariable) setVariable(w.outputVariable, row);
                  void executeEvents(w.events?.onRowClick, { row }, w.events?.onActionSuccess);
                }}
                onRefresh={refreshAll}
              />
            </div>
          );
        }

        if (w.kind === "object_view") {
          const obj = (w.inputVariable ? variables[w.inputVariable] : null) as ObjectView | null;
          const preferredName = w.objectView || (typeof w.config?.objectView === "string" ? w.config.objectView : "");
          const viewSpec = resolveObjectViewForObject(ontology, obj?.type, preferredName);

          return (
            <div key={w.id} className={spanCls}>
              <Card className="h-full">
                <CardHeader
                  title={title}
                  action={w.inputVariable ? <Badge tone="neutral" mono>← {w.inputVariable}</Badge> : undefined}
                />
                <CardBody>
                  {!obj ? (
                    <EmptyState
                      title={isEn ? "Select a row to inspect" : "点击左侧列表中的任意对象行"}
                      description={isEn ? "This 360° inspector binds reactively to the selected object." : "该 360° 对象视图面板会随选中对象实时联动刷新。"}
                    />
                  ) : viewSpec ? (
                    <ObjectViewRenderer
                      ontology={ontology}
                      session={effectiveSession}
                      viewSpec={viewSpec}
                      object={obj}
                      compact
                      onTriggerAction={(actName, targetObj) => {
                        const actMeta = ontology.actionTypes?.[actName];
                        setDrawerState({
                          kind: "action",
                          title: resolveLabel(actMeta, locale, actName),
                          actionType: actName,
                          initialValues: initialValuesForObject(ontology, actMeta, targetObj),
                        });
                      }}
                    />
                  ) : (
                    <div className="text-[12px] font-mono-num">
                      <pre className="whitespace-pre-wrap">{JSON.stringify(obj.properties, null, 2)}</pre>
                    </div>
                  )}
                </CardBody>
              </Card>
            </div>
          );
        }

        if (w.kind === "timeseries_chart") {
          const obj = (w.inputVariable ? variables[w.inputVariable] : null) as ObjectView | null;
          const propName = w.timeseriesProperty || "";
          const ot = obj ? ontology.objectTypes[obj.type] : undefined;
          const prop = ot?.properties?.[propName];
          return (
            <div key={w.id} className={spanCls}>
              <Card className="h-full">
                <CardHeader
                  title={
                    <span className="flex items-center gap-1.5">
                      <Activity size={14} style={{ color: "var(--accent)" }} />
                      {title}
                    </span>
                  }
                  action={obj ? <Badge tone="blue" mono>{obj.pk}</Badge> : undefined}
                />
                <CardBody>
                  {!obj || !propName ? (
                    <EmptyState title={isEn ? "Select an object with timeseries telemetry" : "请选择带有时序遥测属性的对象"} />
                  ) : (
                    <TimeSeriesInlineChart
                      session={effectiveSession}
                      objectType={obj.type}
                      pk={obj.pk}
                      property={propName}
                      defaultUnit={prop?.timeseries?.defaultUnit}
                      defaultInterval={prop?.timeseries?.defaultInterval}
                    />
                  )}
                </CardBody>
              </Card>
            </div>
          );
        }

        if (w.kind === "spatial_map") {
          return (
            <div key={w.id} className={spanCls}>
              <WorkshopSpatialMapWidget
                ontology={ontology}
                session={effectiveSession}
                widget={w}
                title={title}
                objectSets={objectSets}
                onSelectObject={(row) => {
                  if (w.outputVariable) setVariable(w.outputVariable, row);
                }}
                onExecuteEvents={(evs, ctx) => executeEvents(evs, ctx)}
                onSpatialFilter={(varName, q, spatialField) => updateSpatialFilter(varName, q, spatialField)}
              />
            </div>
          );
        }

        if (w.kind === "operational_queue") {
          const setState = w.inputVariable ? objectSets[w.inputVariable] : undefined;
          const otName = w.objectType || setState?.objectType || "";
          const ot = otName ? ontology.objectTypes[otName] : undefined;
          const selObj = w.outputVariable ? (variables[w.outputVariable] as ObjectView | null | undefined) : undefined;
          return (
            <div key={w.id} className={spanCls}>
              <WorkshopOperationalQueueWidget
                ontology={ontology}
                session={effectiveSession}
                widget={w}
                title={title}
                objectType={ot}
                interfaceType={setState?.interfaceType}
                rows={setState?.rows ?? []}
                selectedPk={selObj?.pk}
                onSelectRow={(row) => {
                  if (w.outputVariable) setVariable(w.outputVariable, row);
                }}
                onRefresh={() => setRefreshTick((n) => n + 1)}
                onExecuteEvents={(evs, ctx) => executeEvents(evs, ctx)}
              />
            </div>
          );
        }

        if (w.kind === "map") {
          const setState = w.inputVariable ? objectSets[w.inputVariable] : undefined;
          const ot = setState ? ontology.objectTypes[setState.objectType] : undefined;
          const geoPointField =
            (w.geoProperty && ot?.properties?.[w.geoProperty]?.type?.base === "geopoint" ? w.geoProperty : undefined) ||
            ot?.propertyOrder.find((p) => ot.properties[p]?.type?.base === "geopoint");
          const geoShapeField =
            (w.geoProperty && ot?.properties?.[w.geoProperty]?.type?.base === "geoshape" ? w.geoProperty : undefined) ||
            ot?.propertyOrder.find((p) => ot.properties[p]?.type?.base === "geoshape");
          const markers: GeoMapMarker[] = (setState?.rows ?? [])
            .map((r): GeoMapMarker | null => {
              const g = geoPointField ? (r.properties?.[geoPointField] as { lat?: number; lon?: number } | undefined) : undefined;
              if (!g || typeof g.lat !== "number" || typeof g.lon !== "number") return null;
              return {
                id: r.pk,
                objectType: r.type,
                label: ot?.titleProperty ? String(r.properties?.[ot.titleProperty] ?? r.pk) : r.pk,
                sublabel: String(r.properties?.status ?? r.type),
                lat: g.lat,
                lon: g.lon,
                color: "#2563eb",
                status: String(r.properties?.status ?? ""),
              };
            })
            .filter((m): m is GeoMapMarker => m !== null);
          const shapes: GeoMapShape[] = (setState?.rows ?? [])
            .map((r): GeoMapShape | null => {
              const geom = geoShapeField ? (r.properties?.[geoShapeField] as Record<string, unknown> | undefined) : undefined;
              if (!geom || typeof geom !== "object" || typeof geom.type !== "string") return null;
              return {
                id: r.pk,
                objectType: r.type,
                label: ot?.titleProperty ? String(r.properties?.[ot.titleProperty] ?? r.pk) : r.pk,
                sublabel: String(r.properties?.status ?? r.type),
                geometry: geom,
                color: "#0284c7",
                status: String(r.properties?.status ?? ""),
              };
            })
            .filter((s): s is GeoMapShape => s !== null);
          const fenceTargetVar = w.geofenceTargetVariable || w.inputVariable || "";
          const fenceTargetSet = fenceTargetVar ? objectSets[fenceTargetVar] : undefined;
          const activeFenceLabel = fenceTargetSet?.spatial
            ? fenceTargetSet.spatial.kind === "polygon"
              ? t("geo.activeFencePolygon")
              : fenceTargetSet.spatial.kind === "radius"
                ? `${fenceTargetSet.spatial.radiusKm} km`
                : t("geo.bboxBtn")
            : undefined;
          const selectRowById = (id: string) => {
            const found = setState?.rows.find((r) => r.pk === id);
            if (found) {
              if (w.outputVariable) setVariable(w.outputVariable, found);
              void executeEvents(w.events?.onRowClick, { row: found });
            }
          };
          return (
            <div key={w.id} className={spanCls}>
              <Card>
                <CardHeader
                  title={title}
                  action={
                    <div className="flex items-center gap-1.5">
                      <Badge mono>{markers.length + shapes.length}</Badge>
                      {w.geofenceTargetVariable && <Badge tone="ai" mono>→ {w.geofenceTargetVariable}</Badge>}
                    </div>
                  }
                />
                <CardBody>
                  <GeoMapCanvas
                    markers={markers}
                    shapes={shapes}
                    onSelectMarker={(marker) => selectRowById(marker.id)}
                    onSelectShape={(shape) => selectRowById(shape.id)}
                    onSpatialFilter={
                      fenceTargetVar
                        ? (q) => updateSpatialFilter(fenceTargetVar, q, w.geoProperty || geoPointField || geoShapeField)
                        : undefined
                    }
                    activeSpatialLabel={activeFenceLabel}
                  />
                </CardBody>
              </Card>
            </div>
          );
        }

        if (w.kind === "pivot_table") {
          const setState = w.inputVariable ? objectSets[w.inputVariable] : undefined;
          const otName = w.objectType || setState?.objectType || "";
          const where = setState
            ? objectSetWhere(ontology, setState.objectType, setState.filters, setState.spatial, setState.spatialField, setState.extraWhere)
            : undefined;
          return (
            <div key={w.id} className={spanCls}>
              <WorkshopPivotTableWidget
                ontology={ontology}
                session={effectiveSession}
                widget={w}
                title={title}
                objectType={otName}
                where={where}
                refreshTick={refreshTick}
              />
            </div>
          );
        }

        if (w.kind === "object_list") {
          const setState = w.inputVariable ? objectSets[w.inputVariable] : undefined;
          const selected = (w.outputVariable ? variables[w.outputVariable] : null) as ObjectView | null;
          return (
            <div key={w.id} className={spanCls}>
              <WorkshopObjectListWidget
                ontology={ontology}
                widget={w}
                title={title}
                setState={setState}
                selected={selected}
                onSelect={(obj) => {
                  if (w.outputVariable) setVariable(w.outputVariable, obj);
                  void executeEvents(w.events?.onCardClick ?? w.events?.onRowClick, { row: obj });
                }}
              />
            </div>
          );
        }

        if (w.kind === "aip_agent") {
          return (
            <div key={w.id} className={spanCls}>
              <WorkshopAipAgentWidget
                ontology={ontology}
                session={effectiveSession}
                widget={w}
                title={title}
                variables={variables}
                objectSets={objectSets}
                activeScenarioId={localScenarioId}
                pageWidgets={activeWidgets}
                onSelectScenario={(sid) => {
                  changeSession({ scenarioId: sid });
                  setRefreshTick((n) => n + 1);
                }}
                onScenarioApplied={() => setRefreshTick((n) => n + 1)}
              />
            </div>
          );
        }

        if (w.kind === "kanban_board") {
          const setState = w.inputVariable ? objectSets[w.inputVariable] : undefined;
          const selected = (w.outputVariable ? variables[w.outputVariable] : null) as ObjectView | null;
          return (
            <div key={w.id} className={spanCls}>
              <WorkshopKanbanWidget
                ontology={ontology}
                session={effectiveSession}
                widget={w}
                title={title}
                setState={setState}
                selected={selected}
                onSelect={(obj) => {
                  if (w.outputVariable) setVariable(w.outputVariable, obj);
                  void executeEvents(w.events?.onCardClick, { row: obj });
                }}
                onRefresh={refreshAll}
                onActionSuccess={(obj) => void executeEvents(w.events?.onActionSuccess, { row: obj })}
              />
            </div>
          );
        }

        if (w.kind === "gantt_timeline") {
          const setState = w.inputVariable ? objectSets[w.inputVariable] : undefined;
          const selected = (w.outputVariable ? variables[w.outputVariable] : null) as ObjectView | null;
          return (
            <div key={w.id} className={spanCls}>
              <WorkshopGanttWidget
                ontology={ontology}
                session={effectiveSession}
                widget={w}
                title={title}
                setState={setState}
                selected={selected}
                onSelect={(obj) => {
                  if (w.outputVariable) setVariable(w.outputVariable, obj);
                  void executeEvents(w.events?.onCardClick, { row: obj });
                }}
                onRefresh={refreshAll}
                onActionSuccess={(obj) => void executeEvents(w.events?.onActionSuccess, { row: obj })}
              />
            </div>
          );
        }

        if (w.kind === "editable_grid") {
          const setState = w.inputVariable ? objectSets[w.inputVariable] : undefined;
          const selected = (w.outputVariable ? variables[w.outputVariable] : null) as ObjectView | null;
          return (
            <div key={w.id} className={spanCls}>
              <WorkshopEditableGridWidget
                ontology={ontology}
                session={effectiveSession}
                widget={w}
                title={title}
                setState={setState}
                selected={selected}
                onSelect={(obj) => {
                  if (w.outputVariable) setVariable(w.outputVariable, obj);
                  void executeEvents(w.events?.onRowClick, { row: obj });
                }}
                onRefresh={refreshAll}
                onActionSuccess={(obj) => void executeEvents(w.events?.onActionSuccess, { row: obj })}
              />
            </div>
          );
        }

        if (w.kind === "document_preview") {
          const selected = (w.inputVariable ? variables[w.inputVariable] : null) as ObjectView | null;
          return (
            <div key={w.id} className={spanCls}>
              <WorkshopDocumentPreviewWidget
                session={effectiveSession}
                widget={w}
                title={title}
                selected={selected}
              />
            </div>
          );
        }

        if (w.kind === "action_panel") {
          return (
            <div key={w.id} className={spanCls}>
              <WorkshopActionPanelWidget
                ontology={ontology}
                session={effectiveSession}
                widget={w}
                title={title}
                variables={variables}
                onStageToCart={appSpec.enableActionCart ? cart.stage : undefined}
                onApplied={() => {
                  toast(isEn ? "Action executed" : "动作回写已执行", { tone: "success" });
                  refreshAll();
                  void executeEvents(w.events?.onActionSuccess, {});
                }}
              />
            </div>
          );
        }

        if (w.kind === "embedded_module") {
          return (
            <div key={w.id} className={spanCls}>
              <EmbeddedWorkshopModuleCard
                ontology={ontology}
                session={effectiveSession}
                widget={w}
                title={title}
                parentVariables={variables}
                embedDepth={embedDepth}
                onEmitParentVar={setVariable}
                onSessionChange={changeSession}
                cart={cart}
              />
            </div>
          );
        }

        if (w.kind === "markdown_card") {
          return (
            <div key={w.id} className={spanCls}>
              <WorkshopMarkdownCardWidget
                widget={w}
                title={title}
                variables={variables}
                objectSets={objectSets}
              />
            </div>
          );
        }

        if (w.kind === "object_diff") {
          return (
            <div key={w.id} className={spanCls}>
              <WorkshopObjectDiffWidget
                ontology={ontology}
                session={effectiveSession}
                widget={w}
                title={title}
                variables={variables}
                refreshTick={refreshTick}
              />
            </div>
          );
        }

        if (w.kind === "scenario_matrix") {
          return (
            <div key={w.id} className={spanCls}>
              <ScenarioMatrixWidget
                ontology={ontology}
                appSpec={appSpec}
                session={effectiveSession}
                widget={w}
                title={title}
                scenarios={scenarios}
                refreshTick={refreshTick}
                onScenarioSubmitted={() => {
                  listScenarios(session)
                    .then((list) => setScenarios(list))
                    .catch(() => {});
                }}
              />
            </div>
          );
        }

        if (w.kind === "custom") {
          if (w.customIframe?.iframeUrl) {
            return (
              <div key={w.id} className={spanCls}>
                <SandboxedCustomIframeWidget
                  ontology={ontology}
                  appSpec={appSpec}
                  session={effectiveSession}
                  widget={w}
                  title={title}
                  variables={variables}
                  setVariable={setVariable}
                  refreshAll={refreshAll}
                />
              </div>
            );
          }
          const Comp = w.customComponent ? getCustomWidget(w.customComponent) : undefined;
          return (
            <div key={w.id} className={spanCls}>
              <Card>
                <CardHeader
                  title={title}
                  action={<Badge tone="ai" mono>{w.customComponent || "custom"}</Badge>}
                />
                <CardBody>
                  {Comp ? (
                    <Comp
                      ontology={ontology}
                      session={effectiveSession}
                      widget={w}
                      variables={variables}
                      objectSets={objectSets}
                      setVariable={setVariable}
                      refreshAll={refreshAll}
                    />
                  ) : (
                    <Callout tone="info">
                      {isEn
                        ? `Custom widget "${w.customComponent}" is not registered. Call registerCustomWidget("${w.customComponent}", Component).`
                        : `自定义组件 "${w.customComponent}" 尚未注册，可通过 registerCustomWidget("${w.customComponent}", Component) 扩展接入。`}
                    </Callout>
                  )}
                </CardBody>
              </Card>
            </div>
          );
        }

        return null;
      })}
    </div>
  );

  const isSidebarNav = visiblePages.length > 1 && appSpec.navigation === "sidebar";

  // Resolve drawer view spec if objectView drawer is open (concrete view first, fallback to implemented interface view)
  const drawerViewSpec =
    drawerState?.kind === "objectView"
      ? resolveObjectViewForObject(ontology, drawerState.object.type, drawerState.viewSpecName)
      : undefined;

  return (
    <div className="flex flex-col gap-4" data-testid={`workshop-app-${appSpec.apiName}`}>
      {embedDepth === 0 && (
        <div className="flex flex-wrap items-center justify-between gap-2">
          <div className="flex-1 min-w-0">
            <WorkshopSavedViewsBar
              session={effectiveSession}
              ontologyApiName={ontology.apiName}
              appName={appSpec.apiName}
              pageId={effectiveActivePage?.id ?? ""}
              initialSavedViewId={initialSavedViewId}
              hasUrlVarOverrides={Object.keys(initialVarParams ?? {}).length > 0}
              syncUrl={syncUrl}
              onCaptureState={captureSavedViewState}
              onApplyState={applySavedViewState}
            />
          </div>
          {urlSyncedVars.length > 0 && (
            <Button
              size="sm"
              variant="default"
              icon={<Link2 size={13} />}
              onClick={() => {
                if (typeof navigator !== "undefined" && navigator.clipboard) {
                  void navigator.clipboard.writeText(window.location.href).catch(() => {});
                }
                toast(t("viewsDossiersWorkshop.deepLinkCopiedToast"), { tone: "success" });
              }}
              data-testid="workshop-copy-deep-link"
            >
              {t("viewsDossiersWorkshop.copyDeepLinkBtn")}
            </Button>
          )}
          {showCart && (
            <Button
              size="sm"
              variant={cartItems.length > 0 ? "primary" : "default"}
              icon={<ShoppingCart size={13} />}
              onClick={() => setCartOpen(true)}
              data-testid="workshop-action-cart-trigger"
            >
              {t("viewsDossiersWorkshop.actionCartTrigger")} ({cartItems.length})
            </Button>
          )}
        </div>
      )}
      {liveStatus !== "idle" && (
        <div className="flex items-center justify-between gap-2 flex-wrap" data-testid="workshop-live-status-bar">
          {liveStatus === "disconnected" ? (
            <Callout
              tone="warning"
              action={
                <Button size="xs" icon={<RefreshCw size={11} />} onClick={refreshAll}>
                  {t("common.refresh")}
                </Button>
              }
            >
              {t("workshopOps.liveDisconnected")}
            </Callout>
          ) : (
            <Badge tone={liveStatus === "connected" ? "green" : "blue"}>
              <Activity size={11} className="mr-1" />
              {liveStatus === "connected" ? t("workshopOps.liveBadge") : t("workshopOps.liveConnecting")}
            </Badge>
          )}
        </div>
      )}
      {/* Top Tabs Navigation when multi-page & tabs mode */}
      {visiblePages.length > 1 && !isSidebarNav && (
        <Card data-testid="workshop-page-nav-tabs">
          <CardBody className="py-2 px-3 flex flex-wrap items-center gap-1.5">
            {visiblePages.map((pg) => {
              const active = pg.id === effectiveActivePage?.id;
              const restricted = isPolicyRestricted(pg.access);
              return (
                <button
                  key={pg.id}
                  type="button"
                  data-testid={`workshop-page-tab-${pg.id}`}
                  onClick={() => selectPage(pg.id)}
                  className="inline-flex items-center gap-1.5 rounded-lg px-3 py-1.5 text-[12.5px] font-medium transition-colors cursor-pointer"
                  style={
                    active
                      ? { background: "var(--accent)", color: "#fff" }
                      : { color: "var(--text-secondary)", background: "transparent" }
                  }
                >
                  <span>{localizeText(pg.i18n, pg.title, locale)}</span>
                  {restricted && (
                    <span title={t("appBuilder.restrictedPageBadge")}>
                      <Lock size={11} />
                    </span>
                  )}
                </button>
              );
            })}
          </CardBody>
        </Card>
      )}

      {/* Sidebar Layout or Full-Width Content */}
      {isSidebarNav ? (
        <div className="flex flex-col lg:flex-row items-start gap-4">
          <Card className="w-full lg:w-60 shrink-0" data-testid="workshop-page-nav-sidebar">
            <CardHeader title={t("appBuilder.pageNavigationTitle")} action={<Badge mono>{visiblePages.length}</Badge>} />
            <CardBody className="p-2 flex flex-col gap-1">
              {visiblePages.map((pg) => {
                const active = pg.id === effectiveActivePage?.id;
                const restricted = isPolicyRestricted(pg.access);
                return (
                  <button
                    key={pg.id}
                    type="button"
                    data-testid={`workshop-page-tab-${pg.id}`}
                    onClick={() => selectPage(pg.id)}
                    className="w-full flex items-center justify-between gap-2 rounded-lg px-3 py-2 text-left text-[12.5px] font-medium transition-colors cursor-pointer"
                    style={
                      active
                        ? { background: "var(--accent)", color: "#fff" }
                        : { color: "var(--text-secondary)", background: "transparent" }
                    }
                  >
                    <span className="truncate">{localizeText(pg.i18n, pg.title, locale)}</span>
                    {restricted && (
                      <Lock size={12} className="shrink-0" />
                    )}
                  </button>
                );
              })}
            </CardBody>
          </Card>
          <div className="flex-1 min-w-0 w-full">{renderWidgetGrid()}</div>
        </div>
      ) : (
        renderWidgetGrid()
      )}

      {/* Declarative Event Slide-Over Drawer (Object 360° or Action Execution) */}
      <Drawer
        open={drawerState !== null}
        onClose={() => setDrawerState(null)}
        title={drawerState?.title || ""}
        width={620}
      >
        {drawerState?.kind === "objectView" && (
          <div data-testid="workshop-drawer-object-view">
            {drawerViewSpec ? (
              <ObjectViewRenderer
                ontology={ontology}
                session={effectiveSession}
                viewSpec={drawerViewSpec}
                object={drawerState.object}
                compact
                onTriggerAction={(actName, targetObj) => {
                  const actMeta = ontology.actionTypes?.[actName];
                  setDrawerState({
                    kind: "action",
                    title: resolveLabel(actMeta, locale, actName),
                    actionType: actName,
                    initialValues: initialValuesForObject(ontology, actMeta, targetObj),
                  });
                }}
              />
            ) : (
              <pre className="text-[12px] font-mono-num whitespace-pre-wrap">
                {JSON.stringify(drawerState.object.properties, null, 2)}
              </pre>
            )}
          </div>
        )}
        {drawerState?.kind === "action" && (
          <div data-testid="workshop-drawer-action">
            <WorkshopActionPanelWidget
              ontology={ontology}
              session={effectiveSession}
              widget={{
                id: `drawer_${drawerState.actionType}`,
                kind: "action_panel",
                title: drawerState.title,
                actionType: drawerState.actionType,
                paramBindings: drawerState.paramBindings,
              }}
              title={drawerState.title}
              variables={variables}
              initialValues={drawerState.initialValues}
              compact
              onStageToCart={appSpec.enableActionCart ? cart.stage : undefined}
              onApplied={() => {
                toast(isEn ? "Action executed" : "动作回写已执行", { tone: "success" });
                refreshAll();
                if (drawerState.onSuccessEvents && drawerState.onSuccessEvents.length > 0) {
                  void executeEvents(drawerState.onSuccessEvents, { row: drawerState.contextRow });
                }
              }}
            />
          </div>
        )}
      </Drawer>

      {showCart && (
        <WorkshopActionCartDrawer
          open={cartOpen}
          onClose={() => setCartOpen(false)}
          ontology={ontology}
          session={effectiveSession}
          items={cartItems}
          onUpdateItems={updateCartItems}
          partialStaging={partialStaging}
          onPartialStaging={setPartialStaging}
          cartMeta={cartMeta}
          sharedCarts={sharedCarts}
          versionConflict={cartVersionConflict}
          onSelectCart={(cid) => {
            setSelectedCartId(cid);
            void loadPersistedCart(cid);
          }}
          onSaveCollaborators={async (collaborators) => {
            await persistCartToServer(cartItems, collaborators);
          }}
          onReloadCart={() => loadPersistedCart(cartMeta?.id || selectedCartId || undefined)}
          onCommitted={() => setCartCommits((n) => n + 1)}
          onScenarioStaged={(sid) => {
            changeSession({ scenarioId: sid });
            setRefreshTick((n) => n + 1);
          }}
        />
      )}
    </div>
  );
}

// ============================================================================
// 3b. General Server-Aggregated Chart Widget (bar/line/area/pie/donut + click drilldown)
// ============================================================================

function WorkshopChartWidget({
  ontology,
  session,
  widget,
  title,
  objectType,
  interfaceType,
  narrowToObjectType,
  filters,
  refreshTick,
  onGroupClick,
}: {
  ontology: CompiledOntology;
  session: SessionConfig;
  widget: WorkshopWidgetSpec;
  title: string;
  objectType: string;
  interfaceType?: string;
  narrowToObjectType?: string;
  filters: Record<string, string>;
  refreshTick: number;
  onGroupClick: (groupValue: string) => void;
}) {
  const { t } = useTranslation();
  const locale = getCurrentLocale();
  const chart = widget.chart;
  const chartType = chart?.chartType || "bar";
  const groupBy = chart?.groupBy || "";
  const metricOp = chart?.metricOp || "count";
  const metricField = chart?.metricField;
  const dateInterval = chart?.dateInterval || "";
  const timeZone = chart?.timeZone || Intl.DateTimeFormat().resolvedOptions().timeZone || "UTC";
  const percentile = chart?.percentile;
  const limit = chart?.limit || 12;
  const sortDesc = chart?.sortDesc !== false;
  const primaryColor = toneColor(chart?.tone);
  const ot = objectType ? ontology.objectTypes?.[objectType] : undefined;
  const it = interfaceType ? ontology.interfaceTypes?.[interfaceType] : undefined;
  const groupProp = groupBy ? ot?.properties?.[groupBy] ?? it?.properties?.[groupBy] : undefined;
  const clickable = (widget.events?.onChartClick?.length ?? 0) > 0;

  const [loading, setLoading] = useState(true);
  const [error, setError] = useState<string | null>(null);
  const [truncated, setTruncated] = useState(false);
  const [data, setData] = useState<Array<{ rawKey: string; label: string; value: number }>>([]);

  const filterKey = JSON.stringify(filters);

  useEffect(() => {
    let cancelled = false;
    const isIface = Boolean(interfaceType && ontology.interfaceTypes?.[interfaceType]);
    if ((!isIface && (!objectType || !ontology.objectTypes?.[objectType])) || !groupBy) {
      setLoading(false);
      setData([]);
      return;
    }
    setLoading(true);
    setError(null);
    const isDateProp = groupProp?.type?.base === "date" || groupProp?.type?.base === "timestamp";
    const useDateBucket = Boolean(isDateProp && dateInterval);
    const aggPayload = {
      ...(useDateBucket
        ? { groupByBuckets: [{ field: groupBy, kind: "dateHistogram", interval: dateInterval, timeZone }] }
        : { groupBy: [groupBy] }),
      metrics: [
        {
          name: "value",
          op: metricOp,
          ...(metricOp === "count" ? {} : { field: metricField }),
          ...(percentile != null ? { percentile } : {}),
        },
      ],
      limit,
    };
    const promise = isIface
      ? aggregateObjectSet(session, {
          objectSet: buildWorkshopObjectSetAST(ontology, {
            objectType,
            interfaceType,
            narrowToObjectType,
            filters,
          }),
          ...aggPayload,
        })
      : aggregateObjects(session, objectType, {
          where: objectSetWhere(ontology, objectType, filters),
          ...aggPayload,
        });
    promise
      .then((res) => {
        if (cancelled) return;
        const rows = (res.groups ?? []).map((g) => {
          const groupMap = g.group ?? ((g as unknown as { key?: Record<string, unknown> }).key ?? {});
          const rawVal = groupMap[groupBy];
          const rawKey = rawVal === null || rawVal === undefined || rawVal === "" ? "" : String(rawVal);
          const enumRes = rawKey ? resolveEnumLabel(rawKey, groupProp, ontology, locale) : null;
          const label = enumRes?.isLocalized ? enumRes.label : rawKey || "—";
          const num = Number(g.metrics?.value ?? Object.values(g.metrics ?? {})[0] ?? 0);
          return {
            rawKey,
            label,
            value: Number.isFinite(num) ? Number(num.toFixed(2)) : 0,
          };
        });
        rows.sort((a, b) => (sortDesc ? b.value - a.value : a.value - b.value));
        setData(rows);
        setTruncated(Boolean(res.truncated));
      })
      .catch((e) => {
        if (!cancelled) setError((e as Error).message);
      })
      .finally(() => {
        if (!cancelled) setLoading(false);
      });
    return () => {
      cancelled = true;
    };
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [objectType, interfaceType, narrowToObjectType, groupBy, dateInterval, timeZone, metricOp, metricField, percentile, limit, sortDesc, filterKey, session.scenarioId, session.ontology, refreshTick, locale]);

  return (
    <Card className="h-full" data-testid={`workshop-chart-${widget.id}`}>
      <CardHeader
        title={
          <span className="flex items-center gap-1.5">
            <BarChart3 size={14} style={{ color: primaryColor }} />
            {title}
          </span>
        }
        action={
          <div className="flex items-center gap-1.5 flex-wrap">
            <Badge tone="neutral" mono>
              {metricOp.toUpperCase()}
              {metricField ? `(${metricField})` : ""}
            </Badge>
            {groupBy && (
              <Badge tone="blue" mono>
                {groupBy}
              </Badge>
            )}
          </div>
        }
      />
      <CardBody className="flex flex-col gap-2.5">
        {error ? (
          <Callout tone="danger">{error}</Callout>
        ) : loading ? (
          <div className="py-10 text-center">
            <Spinner label={t("appBuilder.chartLoading")} />
          </div>
        ) : data.length === 0 ? (
          <EmptyState title={t("appBuilder.chartEmpty")} />
        ) : (
          <>
            <div className="h-[220px] w-full">
              <ResponsiveContainer width="100%" height="100%">
                {chartType === "line" ? (
                  <LineChart data={data}>
                    <CartesianGrid strokeDasharray="3 3" stroke="var(--border-subtle)" />
                    <XAxis dataKey="label" tick={{ fontSize: 11 }} />
                    <YAxis tick={{ fontSize: 11 }} />
                    <Tooltip
                      contentStyle={{
                        backgroundColor: "var(--bg-elevated)",
                        border: "1px solid var(--border-default)",
                        borderRadius: 8,
                        color: "var(--text-primary)",
                        fontSize: 12,
                      }}
                      labelStyle={{ color: "var(--text-primary)", fontWeight: 600 }}
                      itemStyle={{ color: "var(--text-secondary)" }}
                    />
                    <Line
                      type="monotone"
                      dataKey="value"
                      stroke={primaryColor}
                      strokeWidth={2}
                      isAnimationActive={false}
                      dot={{ r: 4, cursor: clickable ? "pointer" : "default" }}
                      onClick={(entry) => {
                        const rawKey = (entry as unknown as { payload?: { rawKey?: string } })?.payload?.rawKey;
                        if (clickable && rawKey !== undefined) onGroupClick(rawKey);
                      }}
                    />
                  </LineChart>
                ) : chartType === "area" ? (
                  <AreaChart data={data}>
                    <CartesianGrid strokeDasharray="3 3" stroke="var(--border-subtle)" />
                    <XAxis dataKey="label" tick={{ fontSize: 11 }} />
                    <YAxis tick={{ fontSize: 11 }} />
                    <Tooltip
                      contentStyle={{
                        backgroundColor: "var(--bg-elevated)",
                        border: "1px solid var(--border-default)",
                        borderRadius: 8,
                        color: "var(--text-primary)",
                        fontSize: 12,
                      }}
                      labelStyle={{ color: "var(--text-primary)", fontWeight: 600 }}
                      itemStyle={{ color: "var(--text-secondary)" }}
                    />
                    <Area
                      type="monotone"
                      dataKey="value"
                      stroke={primaryColor}
                      fill={primaryColor}
                      fillOpacity={0.22}
                      isAnimationActive={false}
                    />
                  </AreaChart>
                ) : chartType === "pie" || chartType === "donut" ? (
                  <PieChart>
                    <Pie
                      data={data}
                      dataKey="value"
                      nameKey="label"
                      cx="50%"
                      cy="50%"
                      innerRadius={chartType === "donut" ? 46 : 0}
                      outerRadius={82}
                      paddingAngle={2}
                      isAnimationActive={false}
                      onClick={(entry) => {
                        const rawKey = (entry as { rawKey?: string })?.rawKey;
                        if (clickable && rawKey !== undefined) onGroupClick(rawKey);
                      }}
                    >
                      {data.map((entry, idx) => (
                        <Cell
                          key={`${entry.rawKey}-${idx}`}
                          fill={WORKSHOP_CHART_PALETTE[idx % WORKSHOP_CHART_PALETTE.length]}
                          style={{ cursor: clickable ? "pointer" : "default" }}
                        />
                      ))}
                    </Pie>
                    <Tooltip
                      contentStyle={{
                        backgroundColor: "var(--bg-elevated)",
                        border: "1px solid var(--border-default)",
                        borderRadius: 8,
                        color: "var(--text-primary)",
                        fontSize: 12,
                      }}
                      labelStyle={{ color: "var(--text-primary)", fontWeight: 600 }}
                      itemStyle={{ color: "var(--text-secondary)" }}
                    />
                  </PieChart>
                ) : (
                  <BarChart data={data}>
                    <CartesianGrid strokeDasharray="3 3" stroke="var(--border-subtle)" />
                    <XAxis dataKey="label" tick={{ fontSize: 11 }} />
                    <YAxis tick={{ fontSize: 11 }} />
                    <Tooltip
                      cursor={{ fill: "var(--bg-hover)" }}
                      contentStyle={{
                        backgroundColor: "var(--bg-elevated)",
                        border: "1px solid var(--border-default)",
                        borderRadius: 8,
                        color: "var(--text-primary)",
                        fontSize: 12,
                      }}
                      labelStyle={{ color: "var(--text-primary)", fontWeight: 600 }}
                      itemStyle={{ color: "var(--text-secondary)" }}
                    />
                    <Bar
                      dataKey="value"
                      fill={primaryColor}
                      radius={[4, 4, 0, 0]}
                      isAnimationActive={false}
                      onClick={(entry) => {
                        const rawKey = (entry as unknown as { rawKey?: string; payload?: { rawKey?: string } })?.rawKey ??
                          (entry as unknown as { payload?: { rawKey?: string } })?.payload?.rawKey;
                        if (clickable && rawKey !== undefined) onGroupClick(rawKey);
                      }}
                    >
                      {data.map((entry, idx) => (
                        <Cell
                          key={`${entry.rawKey}-${idx}`}
                          fill={WORKSHOP_CHART_PALETTE[idx % WORKSHOP_CHART_PALETTE.length]}
                          style={{ cursor: clickable ? "pointer" : "default" }}
                        />
                      ))}
                    </Bar>
                  </BarChart>
                )}
              </ResponsiveContainer>
            </div>

            {/* Interactive legend chips for accessible drilldown / cross-filtering */}
            <div className="flex flex-wrap items-center gap-1.5">
              {data.map((item, idx) => (
                <button
                  key={`${item.rawKey}-${idx}`}
                  type="button"
                  data-testid={`chart-group-${widget.id}-${item.rawKey || "empty"}`}
                  disabled={!clickable}
                  onClick={() => clickable && onGroupClick(item.rawKey)}
                  className={`inline-flex items-center gap-1.5 rounded-md border px-2 py-0.5 text-[11px] transition-colors ${
                    clickable ? "cursor-pointer hover:border-[var(--accent)]" : "cursor-default"
                  }`}
                  style={{ borderColor: "var(--border-subtle)", background: "var(--bg-subtle)", color: "var(--text-primary)" }}
                >
                  <span
                    className="h-2 w-2 rounded-full shrink-0"
                    style={{ background: WORKSHOP_CHART_PALETTE[idx % WORKSHOP_CHART_PALETTE.length] }}
                  />
                  <span>{item.label}</span>
                  <span className="font-mono-num font-semibold">
                    {item.value}
                    {chart?.unit ? ` ${chart.unit}` : ""}
                  </span>
                </button>
              ))}
            </div>

            {clickable && (
              <div className="text-[11px]" style={{ color: "var(--text-muted)" }}>
                {t("appBuilder.chartClickHint")}
              </div>
            )}
            {truncated && (
              <div className="text-[11px]" style={{ color: "var(--warning-text)" }}>
                {t("appBuilder.chartTruncatedNotice")}
              </div>
            )}
          </>
        )}
      </CardBody>
    </Card>
  );
}

// ============================================================================
// 3c. Semantic / Hybrid Search Widget
// ============================================================================

function WorkshopSemanticSearchWidget({
  ontology,
  session,
  widget,
  title,
  objectType,
  filters,
  onSelectRow,
}: {
  ontology: CompiledOntology;
  session: SessionConfig;
  widget: WorkshopWidgetSpec;
  title: string;
  objectType: string;
  filters: Record<string, string>;
  onSelectRow: (row: ObjectView) => void;
}) {
  const { t } = useTranslation();
  const locale = getCurrentLocale();
  const ot = ontology.objectTypes?.[objectType];
  const [mode, setMode] = useState<"hybrid" | "semantic" | "text">("hybrid");
  const [queryText, setQueryText] = useState("");
  const [loading, setLoading] = useState(false);
  const [error, setError] = useState<string | null>(null);
  const [results, setResults] = useState<ObjectView[] | null>(null);

  const runSearch = async () => {
    const q = queryText.trim();
    if (!q || !objectType) return;
    setLoading(true);
    setError(null);
    try {
      const where = objectSetWhere(ontology, objectType, filters);
      const page = await searchByMode(session, objectType, mode, {
        query: q,
        where,
        pageSize: 15,
        k: 15,
      });
      setResults(page.data ?? []);
    } catch (e) {
      setError((e as Error).message);
      setResults([]);
    } finally {
      setLoading(false);
    }
  };

  const cols =
    widget.columns && widget.columns.length > 0
      ? widget.columns
      : (ot?.propertyOrder ?? []).filter((p) => ot?.properties?.[p]?.type?.base !== "vector").slice(0, 4);

  return (
    <Card className="h-full" data-testid={`workshop-search-${widget.id}`}>
      <CardHeader
        title={
          <span className="flex items-center gap-1.5">
            <Search size={14} style={{ color: "var(--accent)" }} />
            {title}
          </span>
        }
        action={
          <div className="flex items-center gap-1.5 flex-wrap">
            <SegmentedControl
              value={mode}
              onChange={setMode}
              options={[
                { value: "hybrid", label: t("appBuilder.semanticSearchModeHybrid") },
                { value: "semantic", label: t("appBuilder.semanticSearchModeSemantic") },
                { value: "text", label: t("appBuilder.semanticSearchModeText") },
              ]}
            />
            {results !== null && (
              <Badge tone="blue">{t("appBuilder.semanticSearchCount", { count: results.length })}</Badge>
            )}
          </div>
        }
      />
      <CardBody className="flex flex-col gap-3">
        <form
          className="flex items-center gap-2"
          onSubmit={(e) => {
            e.preventDefault();
            void runSearch();
          }}
        >
          <Input
            value={queryText}
            onChange={(e) => setQueryText(e.target.value)}
            placeholder={t("appBuilder.semanticSearchPlaceholder")}
            className="flex-1"
            data-testid={`semantic-search-input-${widget.id}`}
          />
          <Button
            type="submit"
            size="sm"
            variant="primary"
            icon={<Search size={13} />}
            loading={loading}
            disabled={!queryText.trim()}
            data-testid={`semantic-search-btn-${widget.id}`}
          >
            {t("appBuilder.semanticSearchBtn")}
          </Button>
        </form>

        {error && <Callout tone="danger">{error}</Callout>}

        {results === null ? (
          <div className="text-[12px] py-4 text-center" style={{ color: "var(--text-muted)" }}>
            {t("appBuilder.semanticSearchEmpty")}
          </div>
        ) : results.length === 0 ? (
          <EmptyState title={t("appBuilder.semanticSearchNoMatch")} />
        ) : (
          <div className="flex flex-col gap-1.5 max-h-[320px] overflow-y-auto">
            {results.map((row) => {
              const titleText = ot?.titleProperty ? String(row.properties?.[ot.titleProperty] ?? row.pk) : row.pk;
              return (
                <button
                  key={row.rid || row.pk}
                  type="button"
                  onClick={() => onSelectRow(row)}
                  data-testid={`semantic-hit-${row.pk}`}
                  className="w-full text-left rounded-lg border px-3 py-2 transition-colors hover:border-[var(--accent)] cursor-pointer"
                  style={{ borderColor: "var(--border-subtle)", background: "var(--bg-subtle)" }}
                >
                  <div className="flex items-center justify-between gap-2">
                    <span className="font-mono-num text-[12px] font-semibold" style={{ color: "var(--accent)" }}>
                      {row.pk}
                    </span>
                    <span className="text-[12.5px] font-medium truncate flex-1" style={{ color: "var(--text-primary)" }}>
                      {titleText}
                    </span>
                  </div>
                  <div className="mt-1 flex flex-wrap gap-x-3 gap-y-0.5 text-[11px]" style={{ color: "var(--text-muted)" }}>
                    {cols.map((c) => {
                      if (c === ot?.primaryKey || c === ot?.titleProperty) return null;
                      const val = row.properties?.[c];
                      if (val === undefined || val === null || val === "") return null;
                      return (
                        <span key={c} className="truncate max-w-[200px]">
                          {resolveLabel(ot?.properties?.[c], locale, c)}: {formatVal(val)}
                        </span>
                      );
                    })}
                  </div>
                </button>
              );
            })}
          </div>
        )}
      </CardBody>
    </Card>
  );
}

// ============================================================================
// 4. Reactive Action Panel Widget (powered by unified GovernedActionForm)
// ============================================================================

function WorkshopActionPanelWidget({
  ontology,
  session,
  widget,
  title,
  variables,
  initialValues,
  compact = false,
  onApplied,
  onStageToCart,
}: {
  ontology: CompiledOntology;
  session: SessionConfig;
  widget: WorkshopWidgetSpec;
  title: string;
  variables: Record<string, unknown>;
  initialValues?: Record<string, string>;
  compact?: boolean;
  onApplied: () => void;
  onStageToCart?: (actionType: string, parameters: Record<string, unknown>, label?: string) => void;
}) {
  const { t } = useTranslation();
  const action = widget.actionType ? ontology.actionTypes?.[widget.actionType] : undefined;

  if (!action) {
    return (
      <Card>
        <CardHeader title={title} />
        <CardBody>
          <Callout tone="warning">
            {t("actionForm.unknownActionType", { action: widget.actionType || "" })}
          </Callout>
        </CardBody>
      </Card>
    );
  }

  return (
    <GovernedActionForm
      ontology={ontology}
      session={session}
      action={action}
      initialValues={initialValues}
      paramBindings={widget.paramBindings}
      workshopVariables={variables}
      compact={compact}
      showCardHeader
      title={title}
      onApplied={() => onApplied()}
      onStageToCart={onStageToCart}
    />
  );
}

// ============================================================================
// 5. Reactive Process Mining & Bottleneck Flow Widget (process_flow)
// ============================================================================

function WorkshopProcessFlowWidget({
  ontology,
  session,
  widget,
  title,
  objectType,
  baseWhere,
  refreshTick,
  onApplyCohort,
  onNodeEvents,
  onEdgeEvents,
}: {
  ontology: CompiledOntology;
  session: SessionConfig;
  widget: WorkshopWidgetSpec;
  title: string;
  objectType: string;
  baseWhere?: Record<string, unknown>;
  refreshTick: number;
  onApplyCohort: (extraWhere: Record<string, unknown> | null, summaryLabel?: string) => void;
  onNodeEvents: (node: { state: string; enteredCount: number }) => void;
  onEdgeEvents: (edge: { fromState: string; toState: string; count: number }) => void;
}) {
  const { t } = useTranslation();
  const locale = getCurrentLocale();
  const [data, setData] = useState<ProcessAnalyzeResponse | null>(null);
  const [loading, setLoading] = useState<boolean>(false);
  const [error, setError] = useState<string | null>(null);
  const [localTick, setLocalTick] = useState<number>(0);
  const [activeCohort, setActiveCohort] = useState<ProcessFlowCohortSelection | null>(null);

  const cfg = widget.processFlow;
  const whereKey = JSON.stringify(baseWhere ?? null);
  const stateProp = cfg?.stateProperty || "";
  const slaSec = cfg?.slaThresholdSeconds ?? 0;
  const windowDays = cfg?.windowDays && cfg.windowDays > 0 ? cfg.windowDays : 90;
  const topVariants = cfg?.topVariantsLimit && cfg.topVariantsLimit > 0 ? cfg.topVariantsLimit : 10;

  useEffect(() => {
    if (!objectType) {
      setData(null);
      return;
    }
    let cancelled = false;
    setLoading(true);
    setError(null);
    const to = new Date();
    const from = new Date(to.getTime() - windowDays * 24 * 3600 * 1000);
    const parsedWhere = whereKey !== "null" ? (JSON.parse(whereKey) as Record<string, unknown>) : undefined;
    analyzeProcessFlow(session, {
      objectType,
      ...(parsedWhere ? { where: parsedWhere } : {}),
      ...(stateProp ? { stateProperty: stateProp } : {}),
      from: from.toISOString(),
      to: to.toISOString(),
      ...(slaSec > 0 ? { slaThresholdSeconds: slaSec } : {}),
      topVariants,
    })
      .then((res) => {
        if (!cancelled) setData(res);
      })
      .catch((e) => {
        if (!cancelled) setError(translateApiError(e, t));
      })
      .finally(() => {
        if (!cancelled) setLoading(false);
      });
    return () => {
      cancelled = true;
    };
  }, [
    objectType,
    whereKey,
    stateProp,
    slaSec,
    windowDays,
    topVariants,
    refreshTick,
    localTick,
    session.ontology,
    session.scenarioId,
    session.branch,
    session.actor,
    session.groups,
    session.token,
    t,
  ]);

  const otSpec = objectType ? ontology.objectTypes?.[objectType] : undefined;
  const pkProp = otSpec?.primaryKey || "id";

  return (
    <Card data-testid={`workshop-process-flow-${widget.id}`}>
      <CardHeader
        title={title || t("processFlow.title")}
        action={
          <div className="flex items-center gap-2">
            {objectType && (
              <Badge tone="blue" mono>
                {objectType}
              </Badge>
            )}
            <Button
              size="xs"
              variant="ghost"
              icon={<RefreshCw size={12} />}
              loading={loading}
              onClick={() => setLocalTick((v) => v + 1)}
              data-testid={`workshop-process-flow-refresh-${widget.id}`}
            >
              {t("processFlow.refreshBtn")}
            </Button>
          </div>
        }
      />
      <CardBody>
        <ProcessFlowDiagram
          ontology={ontology}
          data={data}
          loading={loading}
          error={error}
          activeCohort={activeCohort}
          onNodeClick={(node) => {
            const propName = data?.stateProperty || stateProp || otSpec?.stateMachine?.property || "status";
            const stateLabel = resolveEnumLabel(node.state, otSpec?.properties?.[propName], ontology, locale).label || node.state;
            const label = t("processFlow.cohortNodeLabel", { state: stateLabel });
            setActiveCohort({ kind: "node", key: node.state, label });
            onApplyCohort({ eq: { field: propName, value: node.state } }, label);
            onNodeEvents(node);
          }}
          onEdgeClick={(edge) => {
            const propName = data?.stateProperty || stateProp || otSpec?.stateMachine?.property || "status";
            const fromLbl = resolveEnumLabel(edge.fromState, otSpec?.properties?.[propName], ontology, locale).label || edge.fromState;
            const toLbl = resolveEnumLabel(edge.toState, otSpec?.properties?.[propName], ontology, locale).label || edge.toState;
            const label = t("processFlow.cohortEdgeLabel", { from: fromLbl, to: toLbl });
            const matchingPks = Array.from(
              new Set(
                (data?.topVariants ?? [])
                  .filter((v) =>
                    v.path.some((st, i) => i < v.path.length - 1 && st === edge.fromState && v.path[i + 1] === edge.toState),
                  )
                  .flatMap((v) => v.samplePks ?? []),
              ),
            );
            setActiveCohort({ kind: "edge", key: `${edge.fromState}->${edge.toState}`, label });
            if (matchingPks.length > 0) {
              onApplyCohort({ in: { field: pkProp, values: matchingPks } }, label);
            } else {
              onApplyCohort({ eq: { field: propName, value: edge.toState } }, label);
            }
            onEdgeEvents(edge);
          }}
          onVariantClick={(variant) => {
            const vKey = variant.path.join("->");
            const label = t("processFlow.cohortVariantLabel", { count: variant.samplePks?.length || variant.caseCount });
            setActiveCohort({ kind: "variant", key: vKey, label });
            if (variant.samplePks && variant.samplePks.length > 0) {
              onApplyCohort({ in: { field: pkProp, values: variant.samplePks } }, label);
            } else if (variant.path.length > 0) {
              const propName = data?.stateProperty || stateProp || otSpec?.stateMachine?.property || "status";
              onApplyCohort({ eq: { field: propName, value: variant.path[variant.path.length - 1] } }, label);
            }
          }}
          onClearCohort={() => {
            setActiveCohort(null);
            onApplyCohort(null);
          }}
        />
      </CardBody>
    </Card>
  );
}
