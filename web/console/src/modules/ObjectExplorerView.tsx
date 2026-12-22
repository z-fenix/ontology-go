import {
  BarChart3,
  Bookmark,
  Download,
  ExternalLink,
  Filter,
  GitBranch,
  Lock,
  MapPin,
  Play,
  Plus,
  Radio,
  Search,
  Sparkles,
  Table2,
  X,
} from "lucide-react";
import { useCallback, useEffect, useMemo, useState } from "react";
import { useTranslation } from "react-i18next";
import { Bar, BarChart, Cell, ResponsiveContainer, Tooltip as ReTooltip, XAxis, YAxis } from "recharts";
import {
  aggregateObjects,
  applyAction,
  assembleObjectsContext,
  downloadAttachmentUrl,
  getLinkedObjects,
  searchByMode,
  searchObjects,
  searchSavedObjectSet,
  validateAction,
  watchObjectSetStream,
  type SessionConfig,
} from "../api";
import { GeoMapCanvas, type GeoMapMarker, type GeoSpatialQuery } from "../components/GeoMapCanvas";
import { MarkdownContent } from "../components/MarkdownContent";
import { ObjectTimeTravelPanel } from "../components/ObjectTimeTravelPanel";
import { SavedObjectSetsDrawer } from "../components/SavedObjectSetsDrawer";
import { TimeSeriesInlineChart } from "../components/TimeSeriesInlineChart";
import { ObjectViewRenderer } from "../views/ViewEngine";
import {
  Badge,
  Button,
  Callout,
  Card,
  CardBody,
  CardHeader,
  Drawer,
  EmptyState,
  FieldLabel,
  Input,
  Modal,
  SegmentedControl,
  Select,
  Spinner,
  useToast,
  type BadgeTone,
} from "../design-system";
import { getCurrentLocale } from "../i18n";
import { resolveEnumLabel, resolveLabel, resolveSensitivityLabel, translateApiError } from "../i18n/ontology";
import type { ActionParam, ActionType, CompiledOntology, ContextResult, ObjectView, SavedObjectSet } from "../types";

interface FilterPill {
  id: string;
  field: string;
  op: "eq" | "contains" | "gte" | "lte";
  value: string;
}

interface ObjectExplorerViewProps {
  ontology: CompiledOntology;
  session: SessionConfig;
  initialObjectType?: string;
  onOpenInVertex?: (obj: ObjectView) => void;
}

function coerceFilterVal(raw: string, baseType?: string): unknown {
  if (baseType === "integer" || baseType === "long") {
    const n = parseInt(raw, 10);
    return Number.isNaN(n) ? raw : n;
  }
  if (baseType === "double" || baseType === "decimal") {
    const n = parseFloat(raw);
    return Number.isNaN(n) ? raw : n;
  }
  if (baseType === "boolean") return raw === "true";
  return raw;
}

function buildWhereClause(
  pills: FilterPill[],
  spatial: GeoSpatialQuery | null,
  geoField: string | undefined,
  otProps: Record<string, { type: { base: string } }>,
): Record<string, unknown> | undefined {
  const clauses: Record<string, unknown>[] = [];
  for (const p of pills) {
    if (!otProps[p.field]) continue;
    clauses.push({ [p.op]: { field: p.field, value: coerceFilterVal(p.value, otProps[p.field]?.type?.base) } });
  }
  if (spatial && geoField) {
    if (spatial.kind === "radius" && spatial.center && spatial.radiusKm) {
      clauses.push({
        withinDistance: { field: geoField, center: spatial.center, distanceMeters: spatial.radiusKm * 1000 },
      });
    } else if (spatial.kind === "bbox" && spatial.topLeft && spatial.bottomRight) {
      clauses.push({
        withinBoundingBox: { field: geoField, topLeft: spatial.topLeft, bottomRight: spatial.bottomRight },
      });
    }
  }
  if (clauses.length === 0) return undefined;
  if (clauses.length === 1) return clauses[0];
  return { and: clauses };
}

function extractGeo(props: Record<string, unknown>, field?: string): { lat: number; lon: number } | null {
  if (!field) return null;
  const v = props[field];
  if (v && typeof v === "object") {
    const o = v as Record<string, unknown>;
    if (typeof o.lat === "number" && typeof o.lon === "number") return { lat: o.lat, lon: o.lon };
  }
  return null;
}

function markerColorFor(obj: ObjectView): string {
  const sev = String(obj.properties.severity ?? "");
  const st = String(obj.properties.status ?? "");
  if (sev === "CRITICAL" || st === "HALTED" || st === "AT_RISK" || st === "DELAYED") return "#e11d48";
  if (sev === "HIGH" || st === "CONSTRAINED" || st === "CUSTOMS_HOLD") return "#d97706";
  if (st === "REROUTED" || st === "EXPEDITED" || st === "MITIGATING") return "#2563eb";
  if (st === "OPERATIONAL" || st === "ON_TRACK" || st === "RESOLVED") return "#059669";
  return "#2563eb";
}

function statusBadgeTone(raw: string): BadgeTone {
  const s = raw.toUpperCase();
  if (
    s.includes("DELAY") ||
    s === "CRITICAL" ||
    s === "HALTED" ||
    s === "AT_RISK" ||
    s === "URGENT" ||
    s === "GROUNDED" ||
    s === "ESCALATED"
  ) {
    return "red";
  }
  if (s === "HIGH" || s.includes("HOLD") || s === "PENDING" || s === "CONSTRAINED" || s === "IN_PROGRESS" || s === "MITIGATING") {
    return "amber";
  }
  if (s === "OPERATIONAL" || s === "ON_TRACK" || s === "ACTIVE" || s === "RESOLVED" || s === "DONE" || s === "COMPLETED" || s === "DELIVERED" || s === "FULFILLED") {
    return "green";
  }
  return "blue";
}

function formatCellValue(v: unknown): string {
  if (v === null || v === undefined) return "—";
  if (typeof v === "object") {
    const o = v as Record<string, unknown>;
    if (typeof o.lat === "number" && typeof o.lon === "number") {
      return `${o.lat.toFixed(4)}°, ${o.lon.toFixed(4)}°`;
    }
    if (typeof o.filename === "string") return `📎 ${o.filename}`;
    return JSON.stringify(v);
  }
  return String(v);
}

function actionCreatesObjectType(act: ActionType, objectTypeApiName: string): boolean {
  if (!Array.isArray(act.rules)) return false;
  return act.rules.some((r) => {
    if (!r || typeof r !== "object") return false;
    const rec = r as Record<string, unknown>;
    const cr = rec.createObject as Record<string, unknown> | undefined;
    if (cr && cr.type === objectTypeApiName) return true;
    if (rec.kind === "createObject" && rec.type === objectTypeApiName) return true;
    return false;
  });
}

function enumOptionsForParam(param: ActionParam, ontology: CompiledOntology): string[] | undefined {
  if (param.constraints?.enum?.length) return param.constraints.enum;
  if (param.valueType && ontology.valueTypes?.[param.valueType]?.constraints?.enum?.length) {
    return ontology.valueTypes[param.valueType].constraints?.enum;
  }
  return undefined;
}

function evalVisibleWhen(expr: string | undefined, values: Record<string, string>, act: ActionType): boolean {
  if (!expr || !expr.trim()) return true;
  const m = expr.trim().match(/^([a-zA-Z_][a-zA-Z0-9_]*)\s*(<=|>=|==|!=|<|>)\s*(.+)$/);
  if (!m) return true;
  const [, field, op, rawRight] = m;
  const param = act.parameters?.[field];
  const rawLeft = values[field] !== undefined && values[field] !== "" ? values[field] : param?.default !== undefined ? String(param.default) : "";
  const rightClean = rawRight.trim().replace(/^["']|["']$/g, "");
  const leftNum = Number(rawLeft);
  const rightNum = Number(rightClean);
  const numeric = rawLeft !== "" && !Number.isNaN(leftNum) && !Number.isNaN(rightNum);
  switch (op) {
    case "<=":
      return numeric ? leftNum <= rightNum : rawLeft <= rightClean;
    case ">=":
      return numeric ? leftNum >= rightNum : rawLeft >= rightClean;
    case "<":
      return numeric ? leftNum < rightNum : rawLeft < rightClean;
    case ">":
      return numeric ? leftNum > rightNum : rawLeft > rightClean;
    case "==":
      return numeric ? leftNum === rightNum : rawLeft === rightClean;
    case "!=":
      return numeric ? leftNum !== rightNum : rawLeft !== rightClean;
    default:
      return true;
  }
}

const CHART_COLORS = ["#2563eb", "#059669", "#d97706", "#4f46e5", "#e11d48", "#0284c7", "#64748b"];

export function ObjectExplorerView({ ontology, session, initialObjectType, onOpenInVertex }: ObjectExplorerViewProps) {
  const { t, i18n } = useTranslation();
  const locale = getCurrentLocale();
  const { toast } = useToast();

  const objectTypes = useMemo(() => {
    const all = Object.values(ontology.objectTypes ?? {});
    return [...all].sort((a, b) => {
      const aScore = (a.virtual ? 2 : 0) + (a.apiName.endsWith("Log") ? 1 : 0);
      const bScore = (b.virtual ? 2 : 0) + (b.apiName.endsWith("Log") ? 1 : 0);
      return aScore - bScore || a.apiName.localeCompare(b.apiName);
    });
  }, [ontology]);

  const [selectedOTName, setSelectedOTName] = useState<string>(
    () => (initialObjectType && ontology.objectTypes[initialObjectType] ? initialObjectType : objectTypes[0]?.apiName ?? ""),
  );

  useEffect(() => {
    if (initialObjectType && ontology.objectTypes[initialObjectType]) {
      setSelectedOTName(initialObjectType);
    } else if (!ontology.objectTypes[selectedOTName]) {
      setSelectedOTName(objectTypes[0]?.apiName ?? "");
    }
  }, [initialObjectType, ontology, objectTypes, selectedOTName]);

  const currentOT = ontology.objectTypes[selectedOTName] ?? objectTypes[0];
  const currentOTLabel = currentOT ? resolveLabel(currentOT, locale, currentOT.apiName) : "";

  const propOrder = useMemo(
    () => (currentOT ? (currentOT.propertyOrder?.length ? currentOT.propertyOrder : Object.keys(currentOT.properties ?? {})) : []),
    [currentOT],
  );
  const geoField = useMemo(
    () => propOrder.find((k) => currentOT?.properties[k]?.type?.base === "geopoint"),
    [currentOT, propOrder],
  );

  const [viewMode, setViewMode] = useState<"table" | "map" | "aggregate">("table");
  const [compact, setCompact] = useState(false);
  const [searchText, setSearchText] = useState("");
  const [searchMode, setSearchMode] = useState<"filter" | "text" | "hybrid">("filter");
  const [pills, setPills] = useState<FilterPill[]>([]);
  const [addingFilter, setAddingFilter] = useState(false);
  const [newField, setNewField] = useState("");
  const [newOp, setNewOp] = useState<FilterPill["op"]>("eq");
  const [newVal, setNewVal] = useState("");
  const [spatialQuery, setSpatialQuery] = useState<GeoSpatialQuery | null>(null);

  const [rows, setRows] = useState<ObjectView[]>([]);
  const [loading, setLoading] = useState(false);
  const [err, setErr] = useState("");
  const [savedDrawerOpen, setSavedDrawerOpen] = useState(false);
  const [activeSavedSet, setActiveSavedSet] = useState<SavedObjectSet | null>(null);
  const [aggBuckets, setAggBuckets] = useState<Array<{ name: string; raw: string; count: number }>>([]);
  const [aggField, setAggField] = useState<string>("");

  // 520px Object 360° Slide-over Drawer state
  const declaredObjectView = useMemo(() => {
    if (!currentOT) return undefined;
    const matching = Object.values(ontology.objectViews ?? {}).filter((v) => v.objectType === currentOT.apiName);
    return matching.find((v) => v.isDefault) ?? matching[0];
  }, [currentOT, ontology.objectViews]);

  const [selectedObj, setSelectedObj] = useState<ObjectView | null>(null);
  const [drawerTab, setDrawerTab] = useState<"view" | "props" | "links" | "actions" | "history" | "context">("props");
  const [linkedMap, setLinkedMap] = useState<Record<string, ObjectView[]>>({});
  const [linksLoading, setLinksLoading] = useState(false);
  const [contextRes, setContextRes] = useState<ContextResult | null>(null);
  const [contextLoading, setContextLoading] = useState(false);

  // Create-Object Actions targeting currentOT
  const createActions = useMemo(() => {
    if (!currentOT) return [];
    return Object.values(ontology.actionTypes ?? {}).filter((a) => actionCreatesObjectType(a, currentOT.apiName));
  }, [ontology, currentOT]);
  const [createModalOpen, setCreateModalOpen] = useState(false);
  const [createActionName, setCreateActionName] = useState("");
  const [createParams, setCreateParams] = useState<Record<string, string>>({});
  const [createBusy, setCreateBusy] = useState(false);
  const [createMsg, setCreateMsg] = useState<{ tone: "success" | "danger"; text: string } | null>(null);

  // Inline Action execution inside 360° Drawer
  const applicableActions = useMemo(() => {
    if (!currentOT) return [];
    return Object.values(ontology.actionTypes ?? {}).filter(
      (a) =>
        Object.values(a.parameters ?? {}).some((p) => p.type.objectType === currentOT.apiName) ||
        actionCreatesObjectType(a, currentOT.apiName),
    );
  }, [ontology, currentOT]);
  const [chosenAction, setChosenAction] = useState<string>("");
  const [actionParams, setActionParams] = useState<Record<string, string>>({});
  const [actionBusy, setActionBusy] = useState(false);
  const [actionMsg, setActionMsg] = useState<{ tone: "success" | "danger" | "warning"; text: string } | null>(null);
  const [paramOptions, setParamOptions] = useState<Record<string, Array<{ value: string; label: string }>>>({});

  // Live ObjectSet SSE Watch state
  const [liveWatch, setLiveWatch] = useState(false);
  const [watchConnected, setWatchConnected] = useState(false);
  const [watchEventsCount, setWatchEventsCount] = useState(0);

  useEffect(() => {
    if (!liveWatch || !currentOT || currentOT.virtual) {
      setWatchConnected(false);
      return;
    }
    const where = buildWhereClause(pills, spatialQuery, geoField, currentOT.properties ?? {});
    const objectSet: Record<string, unknown> = where
      ? { filter: { from: { base: { objectType: currentOT.apiName } }, where } }
      : { base: { objectType: currentOT.apiName } };
    const ctrl = watchObjectSetStream(session, objectSet, {
      onReady: () => setWatchConnected(true),
      onDelta: (ev) => {
        setWatchEventsCount((n) => n + 1);
        setRows((prev) => {
          if (ev.op === "DELETED") {
            return prev.filter((r) => r.pk !== ev.pk);
          }
          if (!ev.object) return prev;
          const idx = prev.findIndex((r) => r.pk === ev.pk);
          if (idx >= 0) {
            const next = [...prev];
            next[idx] = ev.object;
            return next;
          }
          return [ev.object, ...prev];
        });
      },
      onError: () => setWatchConnected(false),
    });
    return () => {
      ctrl.abort();
      setWatchConnected(false);
    };
  }, [liveWatch, currentOT, pills, spatialQuery, geoField, session]);

  useEffect(() => {
    const act = chosenAction ? ontology.actionTypes[chosenAction] : undefined;
    if (!act) return;
    const withOpts = Object.values(act.parameters ?? {}).filter((p) => p.optionsFrom?.objectType);
    if (withOpts.length === 0) return;
    let cancelled = false;
    void (async () => {
      const next: Record<string, Array<{ value: string; label: string }>> = {};
      for (const p of withOpts) {
        const of = p.optionsFrom!;
        try {
          const page = await searchObjects(session, of.objectType, { pageSize: 50 });
          const targetOT = ontology.objectTypes[of.objectType];
          const valKey = of.valueField || targetOT?.primaryKey || "";
          const lblKey = of.labelField || targetOT?.titleProperty || valKey;
          next[p.apiName] = page.data.map((o) => ({
            value: valKey === targetOT?.primaryKey ? o.pk : String(o.properties[valKey] ?? o.pk),
            label: String(o.properties[lblKey] ?? o.pk),
          }));
        } catch {
          // Fallback to manual text input on lookup failure.
        }
      }
      if (!cancelled) setParamOptions(next);
    })();
    return () => {
      cancelled = true;
    };
  }, [chosenAction, ontology, session]);

  useEffect(() => {
    setPills([]);
    setSpatialQuery(null);
    setSearchText("");
    setSelectedObj(null);
    setActiveSavedSet((prev) => (prev && prev.resultType === selectedOTName ? prev : null));
    setViewMode("table");
    const defaultField = propOrder.find((k) => currentOT?.properties[k]?.type?.base === "string") ?? propOrder[0] ?? "";
    setNewField(defaultField);
    const enumOrStatus =
      propOrder.find((k) => k === "status" || k === "severity" || Boolean(currentOT?.properties[k]?.constraints?.enum)) ?? defaultField;
    setAggField(enumOrStatus);
  }, [selectedOTName, currentOT, propOrder]);

  const fetchObjects = useCallback(async () => {
    if (!currentOT) return;
    setLoading(true);
    setErr("");
    try {
      if (activeSavedSet) {
        const page = await searchSavedObjectSet(session, activeSavedSet.objectSetId, { pageSize: 60 });
        setRows(page.data ?? []);
        return;
      }
      const where = buildWhereClause(pills, spatialQuery, geoField, currentOT.properties ?? {});
      let page;
      if (searchText.trim() && searchMode !== "filter") {
        page = await searchByMode(session, currentOT.apiName, searchMode, {
          query: searchText.trim(),
          where,
          pageSize: 60,
        });
      } else if (searchText.trim() && currentOT.search?.enabled) {
        page = await searchByMode(session, currentOT.apiName, "text", {
          query: searchText.trim(),
          where,
          pageSize: 60,
        });
      } else {
        page = await searchObjects(session, currentOT.apiName, { where, pageSize: 60 });
      }
      setRows(page.data ?? []);
    } catch (e) {
      setErr(translateApiError(e, t));
      setRows([]);
    } finally {
      setLoading(false);
    }
  }, [activeSavedSet, currentOT, pills, spatialQuery, geoField, searchText, searchMode, session, t]);

  useEffect(() => {
    void fetchObjects();
  }, [fetchObjects]);

  useEffect(() => {
    if (viewMode !== "aggregate" || !currentOT || !aggField) return;
    void (async () => {
      try {
        const res = await aggregateObjects(session, currentOT.apiName, {
          groupBy: [aggField],
          metrics: [{ name: "count", op: "count" }],
        });
        const prop = currentOT.properties[aggField];
        const buckets = (res.groups ?? []).map((g) => {
          const rawVal = g.group?.[aggField];
          const rawStr = rawVal == null ? "" : String(rawVal);
          const resolved = rawStr ? resolveEnumLabel(rawStr, prop, ontology, locale).label : t("explorer.aggUncategorized");
          return {
            name: resolved,
            raw: rawStr,
            count: Number(g.metrics?.count ?? 0),
          };
        });
        setAggBuckets(buckets);
      } catch {
        setAggBuckets([]);
      }
    })();
  }, [viewMode, currentOT, aggField, session, ontology, locale, i18n.language, t]);

  const open360Drawer = async (obj: ObjectView) => {
    setSelectedObj(obj);
    const matchedView = Object.values(ontology.objectViews ?? {}).find((v) => v.objectType === obj.type && v.isDefault) ??
      Object.values(ontology.objectViews ?? {}).find((v) => v.objectType === obj.type);
    setDrawerTab(matchedView ? "view" : "props");
    setActionMsg(null);
    setContextRes(null);
    setLinkedMap({});

    if (applicableActions.length > 0) {
      const firstAct = applicableActions[0];
      setChosenAction(firstAct.apiName);
      const prefill: Record<string, string> = {};
      for (const [pk, param] of Object.entries(firstAct.parameters ?? {})) {
        if (param.type.objectType === obj.type) prefill[pk] = obj.pk;
      }
      setActionParams(prefill);
    } else {
      setChosenAction("");
    }

    const outLinks = Object.values(ontology.linkTypes ?? []).filter(
      (l) => l.from.objectType === obj.type || l.to.objectType === obj.type,
    );
    if (outLinks.length > 0) {
      setLinksLoading(true);
      try {
        const entries = await Promise.all(
          outLinks.map(async (l) => {
            const sideApi = l.from.objectType === obj.type ? l.from.apiName : l.to.apiName;
            const linkSlug = sideApi || l.apiName;
            try {
              const p = await getLinkedObjects(session, obj.type, obj.pk, linkSlug, 12);
              return [linkSlug, p.data ?? ([] as ObjectView[])] as [string, ObjectView[]];
            } catch {
              return [linkSlug, [] as ObjectView[]] as [string, ObjectView[]];
            }
          }),
        );
        const map: Record<string, ObjectView[]> = {};
        for (const [k, v] of entries) map[k] = v;
        setLinkedMap(map);
      } finally {
        setLinksLoading(false);
      }
    }
  };

  const loadObjectContext = async () => {
    if (!selectedObj) return;
    setContextLoading(true);
    try {
      const res = await assembleObjectsContext(session, {
        seeds: [{ type: selectedObj.type, pk: selectedObj.pk }],
        maxHops: 2,
        maxTokens: 2048,
        includeLogs: true,
        includeAttachments: true,
      });
      setContextRes(res);
    } catch (e) {
      toast(t("explorer.contextAssembleFailed"), { tone: "danger", detail: translateApiError(e, t) });
    } finally {
      setContextLoading(false);
    }
  };

  const buildPayloadFromForm = (act: ActionType, form: Record<string, string>): Record<string, unknown> => {
    const payload: Record<string, unknown> = {};
    for (const [k, p] of Object.entries(act.parameters ?? {})) {
      const raw = form[k];
      if (raw === undefined || raw === "") continue;
      const isPrim = p.type.kind === "primitive" || p.type.kind === "scalar";
      payload[k] = isPrim ? coerceFilterVal(raw, p.type.base) : raw;
    }
    return payload;
  };

  const handleRunAction = async (mode: "validate" | "apply") => {
    if (!chosenAction || !selectedObj) return;
    const act = ontology.actionTypes[chosenAction];
    if (!act) return;
    setActionBusy(true);
    setActionMsg(null);
    try {
      const payload = buildPayloadFromForm(act, actionParams);
      const res = mode === "validate" ? await validateAction(session, chosenAction, payload) : await applyAction(session, chosenAction, payload);
      const createdPks = (res.edits?.created ?? []).map((c) => `${c.type}/${c.pk}`).join(", ");
      const isPendingApproval = res.status === "PENDING_APPROVAL";
      setActionMsg({
        tone: isPendingApproval ? "warning" : "success",
        text: isPendingApproval
          ? locale === "en-US"
            ? `Queued for multi-stage approval (${res.approvalId || res.approvalRid}). Open Graph & Sandbox → Approvals to review.`
            : `已命中多级审批策略并挂起（审批单 ${res.approvalId || res.approvalRid}），请前往「关系图谱与沙箱 → 动作审批」审批。`
          : mode === "validate"
            ? t("explorer.validatePassed", { status: res.status })
            : createdPks
              ? t("explorer.actionSuccessCreated", { pks: createdPks })
              : t("explorer.actionApplied", { id: res.actionRid || res.status }),
      });
      if (mode === "apply") {
        toast(isPendingApproval ? (locale === "en-US" ? "Action Pending Approval" : "动作已进入多级审批") : t("explorer.actionSuccess"), {
          tone: isPendingApproval ? "warning" : "success",
          detail: isPendingApproval ? res.approvalId || res.approvalRid : createdPks || `${resolveLabel(act, locale, chosenAction)} → ${res.status}`,
        });
        if (!isPendingApproval) void fetchObjects();
      }
    } catch (e) {
      setActionMsg({ tone: "danger", text: translateApiError(e, t) });
    } finally {
      setActionBusy(false);
    }
  };

  const openCreateModal = () => {
    if (createActions.length === 0) return;
    const first = createActions[0];
    setCreateActionName(first.apiName);
    const defaults: Record<string, string> = {};
    for (const [k, p] of Object.entries(first.parameters ?? {})) {
      if (p.default !== undefined && p.default !== null) defaults[k] = String(p.default);
    }
    setCreateParams(defaults);
    setCreateMsg(null);
    setCreateModalOpen(true);
  };

  const handleCreateObject = async () => {
    const act = ontology.actionTypes[createActionName];
    if (!act) return;
    setCreateBusy(true);
    setCreateMsg(null);
    try {
      const payload = buildPayloadFromForm(act, createParams);
      const res = await applyAction(session, createActionName, payload);
      const createdPks = (res.edits?.created ?? []).map((c) => c.pk).join(", ");
      toast(t("explorer.actionSuccess"), {
        tone: "success",
        detail: createdPks ? t("explorer.actionSuccessCreated", { pks: createdPks }) : res.status,
      });
      setCreateModalOpen(false);
      void fetchObjects();
    } catch (e) {
      setCreateMsg({ tone: "danger", text: translateApiError(e, t) });
    } finally {
      setCreateBusy(false);
    }
  };

  const visibleCols = useMemo(() => {
    if (!currentOT) return [];
    const cols: string[] = [currentOT.primaryKey];
    if (currentOT.titleProperty && !cols.includes(currentOT.titleProperty)) cols.push(currentOT.titleProperty);
    // Surface codeRule business numbers early in table columns!
    for (const k of propOrder) {
      if (currentOT.properties[k]?.codeRule && !cols.includes(k)) cols.push(k);
    }
    for (const k of propOrder) {
      if (cols.length >= 6) break;
      if (!cols.includes(k)) cols.push(k);
    }
    return cols;
  }, [currentOT, propOrder]);

  const mapMarkers = useMemo<GeoMapMarker[]>(() => {
    if (!geoField) return [];
    const out: GeoMapMarker[] = [];
    for (const obj of rows) {
      const pt = extractGeo(obj.properties, geoField);
      if (!pt) continue;
      const titleProp = currentOT?.titleProperty;
      const stRaw = obj.properties.status ? String(obj.properties.status) : undefined;
      const stLabel = stRaw ? resolveEnumLabel(stRaw, currentOT?.properties.status, ontology, locale).label : undefined;
      out.push({
        id: obj.pk,
        objectType: currentOTLabel,
        label: String((titleProp && obj.properties[titleProp]) || obj.pk),
        status: stLabel,
        lat: pt.lat,
        lon: pt.lon,
        color: markerColorFor(obj),
      });
    }
    return out;
  }, [rows, geoField, currentOT, currentOTLabel, ontology, locale]);

  const redactedCount = useMemo(() => rows.filter((r) => (r.__redacted?.length ?? 0) > 0).length, [rows]);
  const activeSpatialLabel = spatialQuery
    ? spatialQuery.kind === "radius"
      ? `ST_DWithin(${spatialQuery.center?.lat}, ${spatialQuery.center?.lon}, ${spatialQuery.radiusKm}km)`
      : `ST_MakeEnvelope · ${t("explorer.spatialViewportLabel")}`
    : undefined;

  if (!currentOT) {
    return <EmptyState title={t("explorer.emptyNoTypes")} />;
  }

  return (
    <div className="flex-1 overflow-y-auto px-6 py-5 flex flex-col gap-3.5">
      {/* Scenario Mode Notice */}
      {session.scenarioId && (
        <Callout tone="warning">
          {t("explorer.scenarioModeBanner")} (<span className="font-mono-num">{session.scenarioId.slice(0, 14)}</span>)
        </Callout>
      )}

      {activeSavedSet && (
        <Callout tone="info">
          <div className="flex items-center justify-between gap-3 flex-wrap">
            <span>{t("savedSets.loadedBanner", { name: activeSavedSet.name })}</span>
            <Button size="xs" onClick={() => setActiveSavedSet(null)}>
              {t("savedSets.btnClearLoaded")}
            </Button>
          </div>
        </Callout>
      )}

      {/* Top ObjectType Selector Strip + View Switcher */}
      <div className="flex items-center justify-between gap-3 flex-wrap">
        <div className="flex items-center gap-1.5 flex-wrap">
          {objectTypes.map((ot) => {
            const active = ot.apiName === currentOT.apiName;
            const label = resolveLabel(ot, locale, ot.apiName);
            const isVirtualTable = ot.datasource?.mode === "VIRTUAL";
            return (
              <Button
                key={ot.apiName}
                size="sm"
                variant={active ? "primary" : "default"}
                onClick={() => setSelectedOTName(ot.apiName)}
                title={ot.apiName}
              >
                <span>{label}</span>
                {isVirtualTable && (
                  <span className="ml-1 rounded px-1 py-0 text-[9.5px] font-mono-num bg-indigo-500/20 text-indigo-700 dark:text-indigo-200">
                    VIRTUAL
                  </span>
                )}
              </Button>
            );
          })}
        </div>

        <div className="flex items-center gap-2">
          <Button
            size="sm"
            variant={activeSavedSet ? "primary" : "default"}
            icon={<Bookmark size={13} />}
            onClick={() => setSavedDrawerOpen(true)}
            data-testid="open-saved-sets-btn"
          >
            {t("savedSets.btnOpen")}
          </Button>
          <SegmentedControl
            value={viewMode}
            onChange={setViewMode}
            options={[
              { value: "table", label: t("explorer.viewTable"), icon: <Table2 size={13} /> },
              ...(geoField ? [{ value: "map" as const, label: t("explorer.viewMap"), icon: <MapPin size={13} /> }] : []),
              { value: "aggregate", label: t("explorer.viewAggregate"), icon: <BarChart3 size={13} /> },
            ]}
          />
          {viewMode === "table" && (
            <>
              {!currentOT.virtual && currentOT.datasource?.mode !== "VIRTUAL" && (
                <Button
                  size="sm"
                  variant={liveWatch ? "primary" : "default"}
                  icon={<Radio size={13} />}
                  onClick={() => setLiveWatch((w) => !w)}
                  title={locale === "en-US" ? "Live ObjectSet SSE Watch" : "开启 ObjectSet SSE 实时变更推送"}
                >
                  {locale === "en-US" ? "Live SSE" : "实时订阅"}
                  {liveWatch && (
                    <span className="ml-1 font-mono-num text-[10.5px]">
                      {watchConnected ? `● ${watchEventsCount}` : "..."}
                    </span>
                  )}
                </Button>
              )}
              <Button size="sm" onClick={() => setCompact((c) => !c)}>
                {t("explorer.densityLabel")}: {compact ? t("explorer.densityCompact") : t("explorer.densityComfortable")}
              </Button>
            </>
          )}
        </div>
      </div>

      {/* Compact 4-KPI Bar */}
      <div className="grid grid-cols-2 lg:grid-cols-4 gap-3">
        <Card className="px-3.5 py-2.5 flex items-center justify-between">
          <div>
            <div className="text-[11.5px]" style={{ color: "var(--text-muted)" }}>{t("explorer.kpiHits")}</div>
            <div className="font-mono-num text-[20px] font-bold">{rows.length}</div>
          </div>
          <Badge tone="blue">{t("explorer.kpiLiveSearch")}</Badge>
        </Card>
        <Card className="px-3.5 py-2.5 flex items-center justify-between">
          <div className="min-w-0">
            <div className="text-[11.5px]" style={{ color: "var(--text-muted)" }}>{t("explorer.kpiContract")}</div>
            <div className="text-[14.5px] font-bold truncate flex items-center gap-1.5" title={currentOT.apiName}>
              <span>{currentOTLabel}</span>
              {currentOT.datasource?.mode === "VIRTUAL" && (
                <Badge tone="ai" mono>
                  {locale === "en-US" ? "VIRTUAL · Zero-Copy" : "VIRTUAL · 零拷贝"}
                </Badge>
              )}
            </div>
          </div>
          <Badge mono>{t("explorer.kpiFieldsCount", { count: propOrder.length })}</Badge>
        </Card>
        <Card className="px-3.5 py-2.5 flex items-center justify-between">
          <div>
            <div className="text-[11.5px]" style={{ color: "var(--text-muted)" }}>{t("explorer.kpiSpatial")}</div>
            <div className="text-[14.5px] font-bold">
              {geoField ? t("explorer.kpiSpatialPoints", { count: mapMarkers.length }) : t("explorer.kpiNonSpatial")}
            </div>
          </div>
          <Badge tone={geoField ? "green" : "neutral"} mono>{geoField ? "PostGIS" : "—"}</Badge>
        </Card>
        <Card className="px-3.5 py-2.5 flex items-center justify-between">
          <div>
            <div className="text-[11.5px]" style={{ color: "var(--text-muted)" }}>{t("explorer.kpiRedaction")}</div>
            <div className="text-[14px] font-bold" style={{ color: redactedCount > 0 ? "var(--warning-text)" : "var(--success-text)" }}>
              {redactedCount > 0 ? t("explorer.kpiRedactedRows", { count: redactedCount }) : t("explorer.kpiFgaCleared")}
            </div>
          </div>
          <Badge tone={redactedCount > 0 ? "amber" : "green"} mono>ReBAC</Badge>
        </Card>
      </div>

      {/* Filter Pill & Search Bar */}
      <Card className="px-3.5 py-2.5 flex items-center gap-2 flex-wrap">
        <div className="relative">
          <Search size={13} className="absolute left-2.5 top-2.5" style={{ color: "var(--text-muted)" }} />
          <Input
            value={searchText}
            onChange={(e) => setSearchText(e.target.value)}
            onKeyDown={(e) => e.key === "Enter" && void fetchObjects()}
            placeholder={t("explorer.searchPlaceholder", { name: currentOTLabel })}
            className="w-[240px] pl-8"
          />
        </div>
        <Select value={searchMode} onChange={(e) => setSearchMode(e.target.value as typeof searchMode)} className="w-[116px]">
          <option value="filter">{t("explorer.modeFilter")}</option>
          <option value="text">{t("explorer.modeText")}</option>
          <option value="hybrid">{t("explorer.modeHybrid")}</option>
        </Select>

        {pills.map((p) => {
          const propLabel = resolveLabel(currentOT.properties[p.field], locale, p.field);
          return (
            <Badge key={p.id} tone="blue" className="gap-1.5">
              <span>
                {propLabel} {p.op === "contains" ? t("explorer.opContains") : p.op === "eq" ? "=" : p.op === "gte" ? "≥" : "≤"} {p.value}
              </span>
              <button type="button" onClick={() => setPills((prev) => prev.filter((x) => x.id !== p.id))} className="cursor-pointer">
                <X size={11} />
              </button>
            </Badge>
          );
        })}

        {addingFilter ? (
          <div className="flex items-center gap-1.5 flex-wrap">
            <Select value={newField} onChange={(e) => setNewField(e.target.value)} className="h-7 text-[12px]">
              {propOrder.map((k) => (
                <option key={k} value={k}>{resolveLabel(currentOT.properties[k], locale, k)}</option>
              ))}
            </Select>
            <Select value={newOp} onChange={(e) => setNewOp(e.target.value as FilterPill["op"])} className="h-7 text-[12px]">
              <option value="eq">=</option>
              <option value="contains">{t("explorer.opContains")}</option>
              <option value="gte">≥</option>
              <option value="lte">≤</option>
            </Select>
            <Input
              value={newVal}
              onChange={(e) => setNewVal(e.target.value)}
              placeholder={t("explorer.valPlaceholder")}
              className="h-7 w-[120px]"
              onKeyDown={(e) => {
                if (e.key === "Enter" && newField && newVal.trim()) {
                  setPills((prev) => [...prev, { id: String(Date.now()), field: newField, op: newOp, value: newVal.trim() }]);
                  setNewVal("");
                  setAddingFilter(false);
                }
              }}
            />
            <Button
              size="xs"
              variant="primary"
              onClick={() => {
                if (!newField || !newVal.trim()) return;
                setPills((prev) => [...prev, { id: String(Date.now()), field: newField, op: newOp, value: newVal.trim() }]);
                setNewVal("");
                setAddingFilter(false);
              }}
            >
              {t("explorer.btnAdd")}
            </Button>
            <Button size="xs" onClick={() => setAddingFilter(false)}>{t("common.cancel")}</Button>
          </div>
        ) : (
          <Button size="xs" icon={<Plus size={12} />} onClick={() => setAddingFilter(true)}>
            {t("explorer.btnAddFilter")}
          </Button>
        )}

        <div className="ml-auto flex items-center gap-2">
          {createActions.length > 0 && (
            <Button size="sm" icon={<Sparkles size={12} />} onClick={openCreateModal}>
              {t("explorer.btnNewObject")}
            </Button>
          )}
          <Button size="sm" variant="primary" icon={<Filter size={12} />} loading={loading} onClick={() => void fetchObjects()}>
            {t("explorer.btnQuery")}
          </Button>
        </div>
      </Card>

      {err && <Callout tone="danger" title={t("explorer.queryFailed")}>{err}</Callout>}

      {/* View Mode 1: Data Table */}
      {viewMode === "table" && (
        <Card className="overflow-hidden">
          {loading ? (
            <CardBody className="py-12 text-center">
              <Spinner label={t("explorer.queryLoading", { name: currentOTLabel })} />
            </CardBody>
          ) : rows.length === 0 ? (
            <EmptyState
              icon={<Table2 size={20} />}
              title={t("explorer.emptyObjects")}
              description={t("explorer.emptyObjectsDesc")}
            />
          ) : (
            <div className="overflow-x-auto">
              <table className={`console-table ${compact ? "compact" : ""}`}>
                <thead>
                  <tr>
                    {visibleCols.map((col) => {
                      const prop = currentOT.properties[col];
                      const colLabel = resolveLabel(prop, locale, col);
                      return (
                        <th key={col} title={col}>
                          {colLabel}
                          {col === currentOT.primaryKey && (
                            <span className="ml-1 text-[10.5px] opacity-65">({t("common.primaryKey")})</span>
                          )}
                        </th>
                      );
                    })}
                    <th>{t("common.actions")}</th>
                  </tr>
                </thead>
                <tbody>
                  {rows.map((obj) => {
                    const redactedSet = new Set(obj.__redacted ?? []);
                    return (
                      <tr key={obj.rid || obj.pk} className="cursor-pointer" onClick={() => void open360Drawer(obj)}>
                        {visibleCols.map((col, idx) => {
                          const prop = currentOT.properties[col];
                          const isRedacted = redactedSet.has(col);
                          const val = col === currentOT.primaryKey ? obj.pk : obj.properties[col];
                          if (isRedacted) {
                            return (
                              <td key={col}>
                                <Badge tone="neutral">
                                  <Lock size={10} /> {t("explorer.redactedBadge")}
                                </Badge>
                              </td>
                            );
                          }
                          if (idx === 0) {
                            const isSim = String(val).startsWith("SIM-");
                            return (
                              <td key={col} className="font-mono-num font-semibold" style={{ color: "var(--accent-text)" }}>
                                <span className="inline-flex items-center gap-1.5">
                                  <span>{String(val)}</span>
                                  {isSim && <Badge tone="amber">{t("graph.draftBadge")}</Badge>}
                                </span>
                              </td>
                            );
                          }
                          const isEnumOrStatus =
                            col === "status" ||
                            col === "severity" ||
                            col === "priority" ||
                            col === "visibility" ||
                            Boolean(prop?.constraints?.enum?.length) ||
                            Boolean(prop?.valueType && ontology.valueTypes?.[prop.valueType]?.constraints?.enum?.length);
                          if (isEnumOrStatus && val !== null && val !== undefined && val !== "") {
                            const resolved = resolveEnumLabel(val, prop, ontology, locale);
                            return (
                              <td key={col}>
                                <Badge tone={statusBadgeTone(resolved.raw)} title={resolved.raw}>
                                  {resolved.label || "—"}
                                </Badge>
                              </td>
                            );
                          }
                          if (prop?.codeRule && typeof val === "string") {
                            const isSim = val.startsWith("SIM-");
                            return (
                              <td key={col} className="font-mono-num font-medium">
                                <span className="inline-flex items-center gap-1.5">
                                  <span>{val}</span>
                                  {isSim && <Badge tone="amber">{t("graph.draftBadge")}</Badge>}
                                </span>
                              </td>
                            );
                          }
                          return (
                            <td key={col} className={typeof val === "number" ? "font-mono-num" : "max-w-[260px] truncate"}>
                              {formatCellValue(val)}
                            </td>
                          );
                        })}
                        <td>
                          <div className="flex items-center gap-1.5 whitespace-nowrap">
                            <Button
                              size="xs"
                              variant="primary"
                              onClick={(e) => {
                                e.stopPropagation();
                                void open360Drawer(obj);
                              }}
                            >
                              {t("explorer.btnDetail360")}
                            </Button>
                            {onOpenInVertex && (
                              <Button
                                size="xs"
                                icon={<GitBranch size={11} />}
                                onClick={(e) => {
                                  e.stopPropagation();
                                  onOpenInVertex(obj);
                                }}
                              >
                                {t("explorer.btnGraph")}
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
        </Card>
      )}

      {/* View Mode 2: PostGIS Geo Map */}
      {viewMode === "map" && geoField && (
        <GeoMapCanvas
          markers={mapMarkers}
          height={460}
          selectedId={selectedObj?.pk}
          onSelectMarker={(m) => {
            const found = rows.find((r) => r.pk === m.id);
            if (found) void open360Drawer(found);
          }}
          onSpatialFilter={(q) => setSpatialQuery(q)}
          activeSpatialLabel={activeSpatialLabel}
        />
      )}

      {/* View Mode 3: Recharts Aggregation */}
      {viewMode === "aggregate" && (
        <Card>
          <CardHeader
            title={t("explorer.aggTitle", { name: currentOTLabel })}
            action={
              <Select value={aggField} onChange={(e) => setAggField(e.target.value)} className="h-7 text-[12px]">
                {propOrder.map((k) => (
                  <option key={k} value={k}>
                    {t("explorer.aggGroupBy")}: {resolveLabel(currentOT.properties[k], locale, k)}
                  </option>
                ))}
              </Select>
            }
          />
          <CardBody style={{ height: 340 }}>
            {aggBuckets.length === 0 ? (
              <EmptyState title={t("explorer.aggEmpty")} />
            ) : (
              <ResponsiveContainer width="100%" height="100%">
                <BarChart data={aggBuckets} margin={{ top: 10, right: 20, left: 0, bottom: 20 }}>
                  <XAxis dataKey="name" tick={{ fill: "var(--text-muted)", fontSize: 12 }} />
                  <YAxis tick={{ fill: "var(--text-muted)", fontSize: 12 }} />
                  <ReTooltip
                    contentStyle={{
                      background: "var(--bg-surface)",
                      border: "1px solid var(--border-subtle)",
                      borderRadius: 8,
                      fontSize: 12,
                    }}
                  />
                  <Bar dataKey="count" radius={[6, 6, 0, 0]}>
                    {aggBuckets.map((_, idx) => (
                      <Cell key={idx} fill={CHART_COLORS[idx % CHART_COLORS.length]} />
                    ))}
                  </Bar>
                </BarChart>
              </ResponsiveContainer>
            )}
          </CardBody>
        </Card>
      )}

      {/* ====================================================================
          CREATE OBJECT MODAL (Declarative createObject actions with @auto PK / CodeRule)
          ==================================================================== */}
      <Modal
        open={createModalOpen}
        onClose={() => setCreateModalOpen(false)}
        title={t("explorer.createDrawerTitle", { name: currentOTLabel })}
        subtitle={t("explorer.actionAutoHint")}
        footer={
          <>
            <Button onClick={() => setCreateModalOpen(false)}>{t("common.cancel")}</Button>
            <Button variant="primary" icon={<Play size={12} />} loading={createBusy} onClick={() => void handleCreateObject()}>
              {session.scenarioId ? t("explorer.btnApplyScenario") : t("common.create")}
            </Button>
          </>
        }
      >
        <div className="flex flex-col gap-3">
          {createActions.length > 1 && (
            <div>
              <FieldLabel>{t("explorer.chooseAction")}</FieldLabel>
              <Select value={createActionName} onChange={(e) => setCreateActionName(e.target.value)} className="w-full">
                {createActions.map((a) => (
                  <option key={a.apiName} value={a.apiName}>
                    {resolveLabel(a, locale, a.apiName)}
                  </option>
                ))}
              </Select>
            </div>
          )}
          {createActionName &&
            ontology.actionTypes[createActionName] &&
            (ontology.actionTypes[createActionName].paramOrder ?? Object.keys(ontology.actionTypes[createActionName].parameters ?? {})).map((pk) => {
              const p = ontology.actionTypes[createActionName].parameters[pk];
              if (!p) return null;
              const enumVals = enumOptionsForParam(p, ontology);
              return (
                <div key={pk}>
                  <FieldLabel required={p.required}>
                    <span>{resolveLabel(p, locale, p.apiName)}</span>{" "}
                    <span className="font-mono-num font-normal opacity-65 text-[11px]">({p.apiName})</span>
                  </FieldLabel>
                  {enumVals ? (
                    <Select
                      value={createParams[pk] ?? ""}
                      onChange={(e) => setCreateParams((prev) => ({ ...prev, [pk]: e.target.value }))}
                      className="w-full"
                    >
                      <option value="">—</option>
                      {enumVals.map((ev) => (
                        <option key={ev} value={ev}>
                          {resolveEnumLabel(ev, undefined, ontology, locale).label} ({ev})
                        </option>
                      ))}
                    </Select>
                  ) : (
                    <Input
                      value={createParams[pk] ?? ""}
                      onChange={(e) => setCreateParams((prev) => ({ ...prev, [pk]: e.target.value }))}
                      className="w-full"
                      placeholder={
                        p.default !== undefined && p.default !== null
                          ? String(p.default)
                          : !p.required
                            ? t("explorer.actionAutoHint")
                            : ""
                      }
                    />
                  )}
                </div>
              );
            })}
          {createMsg && <Callout tone={createMsg.tone}>{createMsg.text}</Callout>}
        </div>
      </Modal>

      {/* ====================================================================
          520px SLIDE-OVER OBJECT 360° DRAWER
          ==================================================================== */}
      <Drawer
        open={Boolean(selectedObj)}
        onClose={() => setSelectedObj(null)}
        width={520}
        title={
          selectedObj && (
            <>
              <Badge tone="blue">{resolveLabel(ontology.objectTypes[selectedObj.type], locale, selectedObj.type)}</Badge>
              <span className="font-mono-num">{selectedObj.pk}</span>
            </>
          )
        }
        subtitle={
          selectedObj &&
          `${t("explorer.drawerSubtitleMeta", { version: selectedObj.version })} · ${
            (selectedObj.__redacted?.length ?? 0) > 0
              ? t("explorer.drawerSubtitleRedacted", { count: selectedObj.__redacted?.length ?? 0 })
              : t("explorer.drawerSubtitleCleared")
          }`
        }
        footer={
          selectedObj && (
            <>
              {onOpenInVertex && (
                <Button
                  icon={<GitBranch size={13} />}
                  onClick={() => {
                    const obj = selectedObj;
                    setSelectedObj(null);
                    onOpenInVertex(obj);
                  }}
                >
                  {t("explorer.btnExpandInGraph")}
                </Button>
              )}
              <Button variant="primary" onClick={() => setSelectedObj(null)}>
                {t("common.close")}
              </Button>
            </>
          )
        }
      >
        {selectedObj && (
          <div className="flex flex-col gap-4">
            <SegmentedControl
              value={drawerTab}
              onChange={(tab) => {
                setDrawerTab(tab);
                if (tab === "context" && !contextRes) void loadObjectContext();
              }}
              options={[
                ...(declaredObjectView
                  ? [{ value: "view" as const, label: locale === "en-US" ? "360° View" : "声明式视图" }]
                  : []),
                { value: "props" as const, label: t("explorer.tabProps") },
                { value: "links" as const, label: t("explorer.tabLinks") },
                { value: "actions" as const, label: t("explorer.tabActions", { count: applicableActions.length }) },
                { value: "history" as const, label: locale === "en-US" ? "Time-Travel" : "时间旅行" },
                { value: "context" as const, label: t("explorer.tabContext") },
              ]}
            />

            {drawerTab === "history" && (
              <ObjectTimeTravelPanel ontology={ontology} session={session} object={selectedObj} />
            )}

            {drawerTab === "view" && declaredObjectView && (
              <ObjectViewRenderer
                ontology={ontology}
                session={session}
                viewSpec={declaredObjectView}
                object={selectedObj}
                compact
                onTriggerAction={(actName, obj) => {
                  setChosenAction(actName);
                  const act = ontology.actionTypes[actName];
                  const prefill: Record<string, string> = {};
                  for (const [pk, param] of Object.entries(act?.parameters ?? {})) {
                    if (param.type.objectType === obj.type) prefill[pk] = obj.pk;
                    else if (param.default !== undefined && param.default !== null) prefill[pk] = String(param.default);
                  }
                  setActionParams(prefill);
                  setDrawerTab("actions");
                }}
              />
            )}

            {drawerTab === "props" && (
              <>
              <Card className="overflow-hidden">
                <table className="console-table compact">
                  <tbody>
                    {propOrder.map((k) => {
                      const prop = currentOT.properties[k];
                      const isRedacted = (selectedObj.__redacted ?? []).includes(k);
                      const val = k === currentOT.primaryKey ? selectedObj.pk : selectedObj.properties[k];
                      const attObj =
                        prop?.type?.base === "attachment" && val && typeof val === "object"
                          ? (val as { attachmentId?: string; filename?: string })
                          : null;
                      const enumRes =
                        val !== null && val !== undefined && typeof val !== "object"
                          ? resolveEnumLabel(val, prop, ontology, locale)
                          : null;

                      return (
                        <tr key={k}>
                          <td className="w-[165px]" style={{ color: "var(--text-muted)" }}>
                            <div className="font-medium" style={{ color: "var(--text-secondary)" }} title={k}>
                              {resolveLabel(prop, locale, k)}
                            </div>
                            <div className="font-mono-num text-[10.5px] opacity-75">{k}</div>
                          </td>
                          <td>
                            {isRedacted ? (
                              <Badge tone="amber">
                                <Lock size={10} /> {t("explorer.redactedLabel")} · {resolveSensitivityLabel(prop?.sensitivity, locale)}
                              </Badge>
                            ) : attObj?.attachmentId ? (
                              <Button
                                size="xs"
                                icon={<Download size={11} />}
                                onClick={async () => {
                                  try {
                                    const res = await downloadAttachmentUrl(session, attObj.attachmentId!);
                                    window.open(res.downloadUrl, "_blank", "noopener,noreferrer");
                                  } catch (e) {
                                    toast(t("explorer.downloadFailed"), { tone: "danger", detail: translateApiError(e, t) });
                                  }
                                }}
                              >
                                {attObj.filename || attObj.attachmentId}
                              </Button>
                            ) : (
                              <div className="text-[12px] break-all flex items-center gap-1.5 flex-wrap">
                                {enumRes?.isLocalized ? (
                                  <Badge tone={statusBadgeTone(enumRes.raw)} title={enumRes.raw}>
                                    {enumRes.label}
                                  </Badge>
                                ) : prop?.type?.base === "timeseries" && val && typeof val === "object" ? (
                                  <Badge tone="blue" mono>
                                    {String((val as Record<string, unknown>).seriesId ?? k)}
                                    {(val as Record<string, unknown>).unit ? ` · ${String((val as Record<string, unknown>).unit)}` : ""}
                                  </Badge>
                                ) : (
                                  <span className="font-mono-num">{formatCellValue(val)}</span>
                                )}
                                {prop?.sensitivity && prop.sensitivity !== "PUBLIC" && (
                                  <Badge tone={prop.sensitivity === "RESTRICTED" ? "red" : "amber"} className="text-[9.5px] px-1.5 py-0">
                                    {resolveSensitivityLabel(prop.sensitivity, locale)}
                                  </Badge>
                                )}
                              </div>
                            )}
                          </td>
                        </tr>
                      );
                    })}
                  </tbody>
                </table>
              </Card>
              {propOrder
                .filter((k) => currentOT.properties[k]?.type?.base === "timeseries" && !(selectedObj.__redacted ?? []).includes(k))
                .map((k) => {
                  const prop = currentOT.properties[k];
                  return (
                    <Card key={`ts-${k}`} className="mt-3 p-3">
                      <div className="text-[12.5px] font-semibold mb-1">
                        {resolveLabel(prop, locale, k)}{" "}
                        <span className="font-mono-num text-[11px] font-normal" style={{ color: "var(--text-muted)" }}>
                          ({k})
                        </span>
                      </div>
                      <TimeSeriesInlineChart
                        session={session}
                        objectType={selectedObj.type}
                        pk={selectedObj.pk}
                        property={k}
                        defaultUnit={prop?.timeseries?.defaultUnit}
                        defaultInterval={prop?.timeseries?.defaultInterval}
                      />
                    </Card>
                  );
                })}
              </>
            )}

            {drawerTab === "links" && (
              <div className="flex flex-col gap-3">
                {linksLoading ? (
                  <div className="py-8 text-center"><Spinner label={t("explorer.linksLoading")} /></div>
                ) : Object.keys(linkedMap).length === 0 ? (
                  <EmptyState title={t("explorer.noLinkedObjects")} />
                ) : (
                  Object.entries(linkedMap).map(([linkName, items]) => {
                    const lt = Object.values(ontology.linkTypes ?? {}).find(
                      (l) => l.apiName === linkName || l.from.apiName === linkName || l.to.apiName === linkName,
                    );
                    const linkLabel = lt ? resolveLabel(lt, locale, linkName) : linkName;
                    return (
                      <Card key={linkName}>
                        <CardHeader title={<span title={linkName}>{linkLabel}</span>} action={<Badge mono>{items.length}</Badge>} />
                        <CardBody className="py-2 flex flex-col gap-1.5">
                          {items.length === 0 ? (
                            <span className="text-[12px]" style={{ color: "var(--text-muted)" }}>{t("explorer.noLinkedItems")}</span>
                          ) : (
                            items.map((item) => (
                              <div
                                key={item.rid || item.pk}
                                className="flex flex-col gap-1.5 rounded-md border px-2.5 py-1.5 text-[12px]"
                                style={{ borderColor: "var(--border-subtle)" }}
                              >
                                <div className="flex items-center justify-between gap-2">
                                  <div className="flex items-center gap-2 min-w-0">
                                    <Badge tone="blue">{resolveLabel(ontology.objectTypes[item.type], locale, item.type)}</Badge>
                                    <strong className="font-mono-num truncate">{item.pk}</strong>
                                  </div>
                                  {onOpenInVertex && (
                                    <Button size="xs" icon={<ExternalLink size={11} />} onClick={() => onOpenInVertex(item)}>
                                      {t("explorer.btnGraph")}
                                    </Button>
                                  )}
                                </div>
                                {item.linkProperties && Object.keys(item.linkProperties).length > 0 && (
                                  <div className="flex flex-wrap items-center gap-1.5 pt-0.5 text-[11px]">
                                    {Object.entries(item.linkProperties).map(([epKey, epVal]) => {
                                      const epRedacted = (item.__linkRedacted ?? []).includes(epKey);
                                      const epDef = lt?.properties?.[epKey];
                                      const epLbl = resolveLabel(epDef, locale, epKey);
                                      return epRedacted ? (
                                        <Badge key={epKey} tone="amber">
                                          <Lock size={9} /> {epLbl}
                                        </Badge>
                                      ) : (
                                        <Badge key={epKey} tone="neutral" mono>
                                          {epLbl}: {formatCellValue(epVal)}
                                        </Badge>
                                      );
                                    })}
                                  </div>
                                )}
                              </div>
                            ))
                          )}
                        </CardBody>
                      </Card>
                    );
                  })
                )}
              </div>
            )}

            {drawerTab === "actions" && (
              <div className="flex flex-col gap-3">
                {applicableActions.length === 0 ? (
                  <EmptyState title={t("explorer.noActionsBound")} />
                ) : (
                  <>
                    <div>
                      <FieldLabel>{t("explorer.chooseAction")}</FieldLabel>
                      <Select
                        value={chosenAction}
                        onChange={(e) => {
                          const nextName = e.target.value;
                          setChosenAction(nextName);
                          const act = ontology.actionTypes[nextName];
                          const prefill: Record<string, string> = {};
                          for (const [pk, param] of Object.entries(act?.parameters ?? {})) {
                            if (param.type.objectType === selectedObj.type) prefill[pk] = selectedObj.pk;
                          }
                          setActionParams(prefill);
                          setActionMsg(null);
                        }}
                        className="w-full"
                      >
                        {applicableActions.map((a) => (
                          <option key={a.apiName} value={a.apiName}>
                            {resolveLabel(a, locale, a.apiName)} ({a.apiName})
                          </option>
                        ))}
                      </Select>
                    </div>

                    {chosenAction && ontology.actionTypes[chosenAction] && (
                      <Card style={{ background: "var(--bg-surface-muted)" }}>
                        <CardBody className="flex flex-col gap-3">
                          {ontology.actionTypes[chosenAction].approval && ontology.actionTypes[chosenAction].approval!.stages?.length > 0 && (
                            <Callout tone="info">
                              {locale === "en-US"
                                ? `Approval policy active (${ontology.actionTypes[chosenAction].approval!.stages.length} stage(s)${
                                    ontology.actionTypes[chosenAction].approval!.when ? ` when ${ontology.actionTypes[chosenAction].approval!.when}` : ""
                                  })`
                                : `已启用多级审批策略（${ontology.actionTypes[chosenAction].approval!.stages.length} 阶段${
                                    ontology.actionTypes[chosenAction].approval!.when ? `，触发条件: ${ontology.actionTypes[chosenAction].approval!.when}` : ""
                                  }）`}
                            </Callout>
                          )}
                          {(ontology.actionTypes[chosenAction].paramOrder ?? Object.keys(ontology.actionTypes[chosenAction].parameters ?? {})).map((pk) => {
                            const actObj = ontology.actionTypes[chosenAction];
                            const p = actObj.parameters[pk];
                            if (!p) return null;
                            if (!evalVisibleWhen(p.visibleWhen, actionParams, actObj)) return null;
                            const enumVals = enumOptionsForParam(p, ontology);
                            const dynamicOpts = paramOptions[pk];
                            return (
                              <div key={pk}>
                                <FieldLabel required={p.required}>
                                  <span>{resolveLabel(p, locale, p.apiName)}</span>{" "}
                                  <span className="font-mono-num font-normal opacity-70 text-[11px]">
                                    ({p.type.kind === "primitive" || p.type.kind === "scalar" ? p.type.base : p.type.objectType || p.type.interface || p.type.kind})
                                  </span>
                                </FieldLabel>
                                {enumVals ? (
                                  <Select
                                    value={actionParams[pk] ?? ""}
                                    onChange={(e) => setActionParams((prev) => ({ ...prev, [pk]: e.target.value }))}
                                    className="w-full"
                                  >
                                    <option value="">—</option>
                                    {enumVals.map((ev) => (
                                      <option key={ev} value={ev}>
                                        {resolveEnumLabel(ev, undefined, ontology, locale).label} ({ev})
                                      </option>
                                    ))}
                                  </Select>
                                ) : dynamicOpts && dynamicOpts.length > 0 ? (
                                  <Select
                                    value={actionParams[pk] ?? ""}
                                    onChange={(e) => setActionParams((prev) => ({ ...prev, [pk]: e.target.value }))}
                                    className="w-full"
                                  >
                                    <option value="">—</option>
                                    {dynamicOpts.map((opt) => (
                                      <option key={opt.value} value={opt.value}>
                                        {opt.label} ({opt.value})
                                      </option>
                                    ))}
                                  </Select>
                                ) : (
                                  <Input
                                    type={
                                      (p.type.kind === "primitive" || p.type.kind === "scalar") &&
                                      (p.type.base === "integer" || p.type.base === "long" || p.type.base === "double" || p.type.base === "decimal")
                                        ? "number"
                                        : "text"
                                    }
                                    value={actionParams[pk] ?? ""}
                                    onChange={(e) => setActionParams((prev) => ({ ...prev, [pk]: e.target.value }))}
                                    className="w-full font-mono-num"
                                    placeholder={
                                      p.default !== undefined && p.default !== null
                                        ? String(p.default)
                                        : !p.required
                                          ? t("explorer.actionAutoHint")
                                          : ""
                                    }
                                  />
                                )}
                              </div>
                            );
                          })}
                          {actionMsg && <Callout tone={actionMsg.tone}>{actionMsg.text}</Callout>}
                          <div className="flex items-center gap-2 pt-1">
                            <Button loading={actionBusy} className="flex-1" onClick={() => void handleRunAction("validate")}>
                              {t("explorer.btnValidate")}
                            </Button>
                            <Button variant="primary" icon={<Play size={12} />} loading={actionBusy} className="flex-1" onClick={() => void handleRunAction("apply")}>
                              {session.scenarioId ? t("explorer.btnApplyScenario") : t("explorer.btnApplyMain")}
                            </Button>
                          </div>
                        </CardBody>
                      </Card>
                    )}
                  </>
                )}
              </div>
            )}

            {drawerTab === "context" && (
              <div className="flex flex-col gap-3">
                {contextLoading ? (
                  <div className="py-8 text-center"><Spinner label={t("explorer.contextLoading")} /></div>
                ) : contextRes ? (
                  <>
                    <div className="flex items-center gap-2 flex-wrap">
                      <Badge tone="blue" mono>{t("explorer.contextNodes", { count: contextRes.nodes.length })}</Badge>
                      <Badge tone="green" mono>{t("explorer.contextEdges", { count: contextRes.edges.length })}</Badge>
                      <Badge tone="ai" mono>{contextRes.usedTokens} / {contextRes.maxTokens} tokens</Badge>
                    </div>
                    <div
                      className="rounded-lg border p-3.5 overflow-x-auto"
                      style={{ background: "var(--bg-surface-muted)", borderColor: "var(--border-subtle)" }}
                    >
                      <MarkdownContent content={contextRes.markdown} />
                    </div>
                  </>
                ) : (
                  <Button onClick={() => void loadObjectContext()}>{t("explorer.btnAssembleContext")}</Button>
                )}
              </div>
            )}
          </div>
        )}
      </Drawer>

      <SavedObjectSetsDrawer
        open={savedDrawerOpen}
        onClose={() => setSavedDrawerOpen(false)}
        ontology={ontology}
        session={session}
        currentObjectType={currentOT?.apiName}
        currentAst={
          currentOT
            ? (() => {
                const where = buildWhereClause(pills, spatialQuery, geoField, currentOT.properties ?? {});
                return where
                  ? { filter: { from: { base: { objectType: currentOT.apiName } }, where } }
                  : { base: { objectType: currentOT.apiName } };
              })()
            : null
        }
        currentStaticPks={rows.map((r) => r.pk)}
        onLoadSavedSet={(saved) => {
          setActiveSavedSet(saved);
          if (saved.resultType && ontology.objectTypes[saved.resultType] && saved.resultType !== selectedOTName) {
            setSelectedOTName(saved.resultType);
          }
        }}
      />
    </div>
  );
}
