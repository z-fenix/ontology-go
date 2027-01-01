import {
  BarChart3,
  Bookmark,
  Clock,
  Download,
  ExternalLink,
  FileSpreadsheet,
  Filter,
  GitBranch,
  GitMerge,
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
  assembleObjectsContext,
  downloadAttachmentUrl,
  fetchObjectProvenance,
  getFederationDependencies,
  getLinkedObjects,
  getObject,
  interfaceHybridSearch,
  searchByMode,
  searchInterface,
  searchObjects,
  searchObjectSet,
  searchSavedObjectSet,
  watchObjectSetStream,
  type SessionConfig,
} from "../api";
import { ActionWhyDisabledPopover } from "../components/ActionWhyDisabledPopover";
import { ObjectWritebackStatusHeaderBadge } from "../components/WritebackStatusBadge";
import { BulkImportWizardModal } from "../components/BulkImportWizardModal";
import { CipherFieldBadgeAndModal } from "../components/CipherFieldBadgeAndModal";
import { ComputeErrorBadge } from "../components/ComputeErrorBadge";
import { EntityResolutionDrawer } from "../components/EntityResolutionDrawer";
import { GeoMapCanvas, type GeoMapMarker, type GeoMapShape, type GeoSpatialQuery } from "../components/GeoMapCanvas";
import { GovernedActionForm } from "../components/GovernedActionForm";
import { GovernedExportModal } from "../components/GovernedExportModal";
import { FormattedPropertyValue } from "../utils/propertyRender";
import { renderSafeHighlightSnippet } from "../utils/safeHighlight";
import { convertUnit, formatConvertedNumber, unitsForDimension } from "../utils/units";
import { useRepeatableApply } from "../utils/repeatableApply";
import { MediaReferenceBadge, isMediaReferenceValue } from "../components/MediaReferencePreview";
import { MarkdownContent } from "../components/MarkdownContent";
import { MissingMarkingCallout } from "../components/MissingMarkingJitModal";
import { NL2QueryBar } from "../components/NL2QueryBar";
import { ObjectCommentsPanel } from "../components/ObjectCommentsPanel";
import { ObjectTimeTravelPanel } from "../components/ObjectTimeTravelPanel";
import { SavedObjectSetsDrawer } from "../components/SavedObjectSetsDrawer";
import { ObjectLifecycleStateBar } from "../components/StateMachineCard";
import { TimeSeriesInlineChart } from "../components/TimeSeriesInlineChart";
import { ObjectViewRenderer, resolveObjectViewForObject } from "../views/ViewEngine";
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
import type { ActionParam, ActionType, AggregateMetricOp, CompiledOntology, ContextResult, FacetBucket, ObjectView, SavedObjectSet } from "../types";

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
  initialFocusObject?: { type: string; pk: string; tab?: string } | null;
  onFocusConsumed?: () => void;
  onOpenInVertex?: (obj: ObjectView) => void;
  onJumpToFederatedObject?: (targetOntology: string, objectType: string, pk: string) => void;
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
  extraWhere?: Record<string, unknown> | null,
): Record<string, unknown> | undefined {
  const clauses: Record<string, unknown>[] = [];
  for (const p of pills) {
    if (!otProps[p.field]) continue;
    clauses.push({ [p.op]: { field: p.field, value: coerceFilterVal(p.value, otProps[p.field]?.type?.base) } });
  }
  if (spatial && geoField) {
    if (spatial.kind === "polygon" && spatial.polygon) {
      clauses.push({ withinPolygon: { field: geoField, shape: spatial.polygon } });
    } else if (spatial.kind === "radius" && spatial.center && spatial.radiusKm) {
      clauses.push({
        withinDistance: { field: geoField, center: spatial.center, distanceMeters: spatial.radiusKm * 1000 },
      });
    } else if (spatial.kind === "bbox" && spatial.topLeft && spatial.bottomRight) {
      clauses.push({
        withinBoundingBox: { field: geoField, topLeft: spatial.topLeft, bottomRight: spatial.bottomRight },
      });
    }
  }
  if (extraWhere && Object.keys(extraWhere).length > 0) {
    clauses.push(extraWhere);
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
    if (cr && (cr.objectType === objectTypeApiName || cr.type === objectTypeApiName)) return true;
    if (rec.kind === "createObject" && (rec.objectType === objectTypeApiName || rec.type === objectTypeApiName)) return true;
    return false;
  });
}

function buildDrawerActionPrefill(
  act: ActionType | undefined,
  obj: ObjectView,
  ontology: CompiledOntology,
): Record<string, string> {
  const objOT = ontology.objectTypes[obj.type];
  const pkField = objOT?.primaryKey || "id";
  const objImpls = new Set(objOT?.implements ?? []);
  const prefill: Record<string, string> = {};
  for (const [pk, param] of Object.entries(act?.parameters ?? {})) {
    if (param.type.kind === "objectSet") {
      if (param.type.objectType === obj.type) {
        prefill[pk] = JSON.stringify(
          { base: { objectType: obj.type }, where: { field: pkField, op: "eq", value: obj.pk } },
          null,
          2,
        );
      } else if (param.type.interface && objImpls.has(param.type.interface)) {
        prefill[pk] = JSON.stringify(
          { base: { interfaceType: param.type.interface }, where: { field: pkField, op: "eq", value: obj.pk } },
          null,
          2,
        );
      }
    } else if (param.type.objectType === obj.type) {
      prefill[pk] = obj.pk;
    } else if (param.type.interface && objImpls.has(param.type.interface)) {
      prefill[pk] = JSON.stringify({ objectType: obj.type, primaryKey: obj.pk, type: obj.type, pk: obj.pk });
    }
  }
  return prefill;
}

function enumOptionsForParam(param: ActionParam, ontology: CompiledOntology): string[] | undefined {
  if (param.constraints?.enum?.length) return param.constraints.enum;
  if (param.valueType && ontology.valueTypes?.[param.valueType]?.constraints?.enum?.length) {
    return ontology.valueTypes[param.valueType].constraints?.enum;
  }
  return undefined;
}

const CHART_COLORS = ["#2563eb", "#059669", "#d97706", "#4f46e5", "#e11d48", "#0284c7", "#64748b"];

export function ObjectExplorerView({
  ontology,
  session,
  initialObjectType,
  initialFocusObject,
  onFocusConsumed,
  onOpenInVertex,
  onJumpToFederatedObject,
}: ObjectExplorerViewProps) {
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

  const interfaceTypes = useMemo(
    () => Object.values(ontology.interfaceTypes ?? {}).sort((a, b) => a.apiName.localeCompare(b.apiName)),
    [ontology.interfaceTypes],
  );
  const [explorerMode, setExplorerMode] = useState<"objects" | "interfaces">("objects");
  const [selectedInterfaceName, setSelectedInterfaceName] = useState<string>(
    () => interfaceTypes[0]?.apiName ?? "",
  );
  const [ifaceSearchAroundLink, setIfaceSearchAroundLink] = useState<string>("");
  const [ifaceNarrowTarget, setIfaceNarrowTarget] = useState<string>("");
  const [ifaceIncludeFederated, setIfaceIncludeFederated] = useState<boolean>(false);
  const [ifaceHybridQuery, setIfaceHybridQuery] = useState<string>("");
  const [federationDeps, setFederationDeps] = useState<import("../types").FederationDependenciesResponse | null>(null);

  useEffect(() => {
    let cancelled = false;
    void getFederationDependencies(session)
      .then((res) => {
        if (!cancelled) setFederationDeps(res);
      })
      .catch(() => {
        if (!cancelled) setFederationDeps(null);
      });
    return () => {
      cancelled = true;
    };
  }, [session.ontology, session.actor, session.token, session.branch]);
  const [ifaceHybridActive, setIfaceHybridActive] = useState<boolean>(false);
  const [ifaceHybridMode, setIfaceHybridMode] = useState<"hybrid" | "text" | "semantic">("hybrid");
  const [ifaceTypeFacets, setIfaceTypeFacets] = useState<FacetBucket[]>([]);
  const [ifaceRows, setIfaceRows] = useState<ObjectView[]>([]);
  const [ifaceLoading, setIfaceLoading] = useState<boolean>(false);
  const [ifaceErr, setIfaceErr] = useState<string>("");

  useEffect(() => {
    if (!selectedInterfaceName || !ontology.interfaceTypes?.[selectedInterfaceName]) {
      setSelectedInterfaceName(interfaceTypes[0]?.apiName ?? "");
    }
  }, [interfaceTypes, ontology.interfaceTypes, selectedInterfaceName]);

  const currentInterface = selectedInterfaceName ? ontology.interfaceTypes?.[selectedInterfaceName] : undefined;

  const ifaceImplObjectTypes = useMemo(() => {
    if (!currentInterface) return [];
    return Object.values(ontology.objectTypes ?? {})
      .filter((ot) => (ot.implements ?? []).includes(currentInterface.apiName))
      .sort((a, b) => a.apiName.localeCompare(b.apiName));
  }, [currentInterface, ontology.objectTypes]);

  const ifaceSubInterfaces = useMemo(() => {
    if (!currentInterface) return [];
    return Object.values(ontology.interfaceTypes ?? {})
      .filter(
        (cand) =>
          cand.apiName !== currentInterface.apiName &&
          ((cand.extends ?? []).includes(currentInterface.apiName) ||
            (cand.ancestors ?? []).includes(currentInterface.apiName)),
      )
      .sort((a, b) => a.apiName.localeCompare(b.apiName));
  }, [currentInterface, ontology.interfaceTypes]);

  // Reset interface searchAround / narrowTo when switching interface.
  useEffect(() => {
    setIfaceSearchAroundLink("");
    setIfaceNarrowTarget("");
    setIfaceHybridQuery("");
    setIfaceHybridActive(false);
    setIfaceTypeFacets([]);
  }, [selectedInterfaceName]);

  const runInterfaceHybridSearch = useCallback(async () => {
    if (!currentInterface || !ifaceHybridQuery.trim()) return;
    setIfaceLoading(true);
    setIfaceErr("");
    setIfaceHybridActive(true);
    try {
      const res = await interfaceHybridSearch(session, currentInterface.apiName, {
        query: ifaceHybridQuery.trim(),
        mode: ifaceHybridMode,
        highlight: true,
        pageSize: 50,
      });
      setIfaceRows(res.data ?? []);
      setIfaceTypeFacets(res.facets?._objectType ?? []);
    } catch (e) {
      setIfaceErr(translateApiError(e, t));
      setIfaceRows([]);
      setIfaceTypeFacets([]);
    } finally {
      setIfaceLoading(false);
    }
  }, [currentInterface, ifaceHybridQuery, ifaceHybridMode, session, t]);

  const fetchInterfaceObjects = useCallback(async () => {
    if (explorerMode !== "interfaces" || !currentInterface || ifaceHybridActive) return;
    setIfaceLoading(true);
    setIfaceErr("");
    try {
      if (ifaceIncludeFederated && !ifaceSearchAroundLink && !ifaceNarrowTarget) {
        const page = await searchInterface(session, currentInterface.apiName, {
          pageSize: 50,
          includeFederated: true,
        });
        setIfaceRows(page.data ?? []);
      } else {
        let ast: Record<string, unknown> = { base: { interfaceType: currentInterface.apiName } };
        if (ifaceSearchAroundLink) {
          ast = { searchAround: { from: ast, link: ifaceSearchAroundLink } };
        }
        if (ifaceNarrowTarget) {
          if (ifaceNarrowTarget.startsWith("@")) {
            ast = { narrowTo: { from: ast, interfaceType: ifaceNarrowTarget.slice(1) } };
          } else {
            ast = { narrowTo: { from: ast, objectType: ifaceNarrowTarget } };
          }
        }
        const page = await searchObjectSet(session, { objectSet: ast, pageSize: 50 });
        setIfaceRows(page.data ?? []);
      }
    } catch (e) {
      setIfaceErr(translateApiError(e, t));
      setIfaceRows([]);
    } finally {
      setIfaceLoading(false);
    }
  }, [explorerMode, currentInterface, ifaceHybridActive, ifaceIncludeFederated, ifaceSearchAroundLink, ifaceNarrowTarget, session, t]);

  useEffect(() => {
    void fetchInterfaceObjects();
  }, [fetchInterfaceObjects]);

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

  useEffect(() => {
    if (!initialFocusObject?.type || !initialFocusObject?.pk) return;
    if (!ontology.objectTypes[initialFocusObject.type]) return;
    setSelectedOTName(initialFocusObject.type);
    const targetTab =
      initialFocusObject.tab === "comments" ||
      initialFocusObject.tab === "history" ||
      initialFocusObject.tab === "actions" ||
      initialFocusObject.tab === "links" ||
      initialFocusObject.tab === "props" ||
      initialFocusObject.tab === "context" ||
      initialFocusObject.tab === "view"
        ? initialFocusObject.tab
        : undefined;
    let cancelled = false;
    void getObject(session, initialFocusObject.type, initialFocusObject.pk)
      .then((obj) => {
        if (!cancelled) {
          void open360Drawer(obj, targetTab);
          onFocusConsumed?.();
        }
      })
      .catch(() => {
        if (!cancelled) onFocusConsumed?.();
      });
    return () => {
      cancelled = true;
    };
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [initialFocusObject, ontology, session]);

  const currentOT = ontology.objectTypes[selectedOTName] ?? objectTypes[0];
  const currentOTLabel = currentOT ? resolveLabel(currentOT, locale, currentOT.apiName) : "";

  const propOrder = useMemo(
    () => (currentOT ? (currentOT.propertyOrder?.length ? currentOT.propertyOrder : Object.keys(currentOT.properties ?? {})) : []),
    [currentOT],
  );
  const geoField = useMemo(
    () =>
      propOrder.find((k) => currentOT?.properties[k]?.type?.base === "geopoint") ??
      propOrder.find((k) => currentOT?.properties[k]?.type?.base === "geoshape"),
    [currentOT, propOrder],
  );
  const geoPointField = useMemo(
    () => propOrder.find((k) => currentOT?.properties[k]?.type?.base === "geopoint"),
    [currentOT, propOrder],
  );
  const geoShapeField = useMemo(
    () => propOrder.find((k) => currentOT?.properties[k]?.type?.base === "geoshape"),
    [currentOT, propOrder],
  );

  const [viewMode, setViewMode] = useState<"table" | "map" | "aggregate">("table");
  const [compact, setCompact] = useState(false);
  const [searchText, setSearchText] = useState("");
  const [searchMode, setSearchMode] = useState<"filter" | "text" | "semantic" | "hybrid">("filter");
  const [rerankEnabled, setRerankEnabled] = useState(false);
  const [pills, setPills] = useState<FilterPill[]>([]);
  const [nlBarOpen, setNlBarOpen] = useState(false);
  const [nlExtraWhere, setNlExtraWhere] = useState<Record<string, unknown> | null>(null);
  const [nlSummary, setNlSummary] = useState("");
  const [nlObjectSet, setNlObjectSet] = useState<Record<string, unknown> | null>(null);
  const [nlInterfaceType, setNlInterfaceType] = useState("");
  const [addingFilter, setAddingFilter] = useState(false);
  const [newField, setNewField] = useState("");
  const [newOp, setNewOp] = useState<FilterPill["op"]>("eq");
  const [newVal, setNewVal] = useState("");
  const [spatialQuery, setSpatialQuery] = useState<GeoSpatialQuery | null>(null);

  const [rows, setRows] = useState<ObjectView[]>([]);
  const [nextPageToken, setNextPageToken] = useState("");
  const [totalMatched, setTotalMatched] = useState<number | null>(null);
  const [facets, setFacets] = useState<Record<string, FacetBucket[]>>({});
  const [rerankedResult, setRerankedResult] = useState(false);
  const [loading, setLoading] = useState(false);
  const [loadingMore, setLoadingMore] = useState(false);
  const [err, setErr] = useState("");
  const [savedDrawerOpen, setSavedDrawerOpen] = useState(false);
  const [bulkImportOpen, setBulkImportOpen] = useState(false);
  const [governedExportOpen, setGovernedExportOpen] = useState(false);
  const [entityResOpen, setEntityResOpen] = useState(false);
  const [asOfInput, setAsOfInput] = useState("");
  const [asOfIso, setAsOfIso] = useState("");
  const [activeSavedSet, setActiveSavedSet] = useState<SavedObjectSet | null>(null);
  const [aggBuckets, setAggBuckets] = useState<Array<{ name: string; raw: string; value: number }>>([]);
  const [aggField, setAggField] = useState<string>("");
  const [aggDateInterval, setAggDateInterval] = useState<"" | "hour" | "day" | "week" | "month">("");
  const [aggMetricOp, setAggMetricOp] = useState<Exclude<AggregateMetricOp, "percentile">>("count");
  const [aggMetricField, setAggMetricField] = useState<string>("");

  const [selectedObj, setSelectedObj] = useState<ObjectView | null>(null);
  const [drawerTab, setDrawerTab] = useState<
    "view" | "props" | "provenance" | "links" | "actions" | "comments" | "history" | "context"
  >("props");
  const [provenanceRes, setProvenanceRes] = useState<import("../types").ObjectProvenanceResponse | null>(null);
  const [provenanceLoading, setProvenanceLoading] = useState(false);
  const [provenanceErr, setProvenanceErr] = useState("");
  const [unitOverrides, setUnitOverrides] = useState<Record<string, string>>({});
  const [linkedMap, setLinkedMap] = useState<Record<string, ObjectView[]>>({});
  const [linksLoading, setLinksLoading] = useState(false);
  const [contextRes, setContextRes] = useState<ContextResult | null>(null);
  const [contextLoading, setContextLoading] = useState(false);

  // 520px Object 360° Slide-over Drawer state (concrete ObjectView priority, fallback to implemented interface ObjectView)
  const drawerTargetOT = useMemo(
    () => (selectedObj ? ontology.objectTypes[selectedObj.type] : currentOT),
    [selectedObj, ontology.objectTypes, currentOT],
  );
  const declaredObjectView = useMemo(
    () => resolveObjectViewForObject(ontology, drawerTargetOT?.apiName),
    [drawerTargetOT?.apiName, ontology],
  );

  // Create-Object Actions targeting currentOT
  const createActions = useMemo(() => {
    if (!currentOT) return [];
    return Object.values(ontology.actionTypes ?? {}).filter((a) => actionCreatesObjectType(a, currentOT.apiName));
  }, [ontology, currentOT]);
  const [createModalOpen, setCreateModalOpen] = useState(false);
  const [createActionName, setCreateActionName] = useState("");
  const [createParams, setCreateParams] = useState<Record<string, string>>({});
  const [createBusy, setCreateBusy] = useState(false);
  const submitCreateAction = useRepeatableApply();
  const [createMsg, setCreateMsg] = useState<{ tone: "success" | "danger"; text: string; rawErr?: unknown } | null>(null);

  // Inline Action execution inside 360° Drawer (includes polymorphic objectRef<@Interface> actions)
  const applicableActions = useMemo(() => {
    if (!drawerTargetOT) return [];
    const implSet = new Set(drawerTargetOT.implements ?? []);
    return Object.values(ontology.actionTypes ?? {}).filter(
      (a) =>
        Object.values(a.parameters ?? {}).some(
          (p) =>
            p.type.objectType === drawerTargetOT.apiName ||
            (Boolean(p.type.interface) && implSet.has(p.type.interface!)),
        ) || actionCreatesObjectType(a, drawerTargetOT.apiName),
    );
  }, [ontology, drawerTargetOT]);
  const [chosenAction, setChosenAction] = useState<string>("");
  const [actionInitialValues, setActionInitialValues] = useState<Record<string, string>>({});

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

  const eligibleFacetFields = useMemo(() => {
    if (!currentOT) return [];
    const textFieldSet = new Set(currentOT.search?.textFields ?? []);
    const prioritized: string[] = [];
    const secondary: string[] = [];
    for (const k of propOrder) {
      const p = currentOT.properties[k];
      if (!p || p.derived || k === currentOT.primaryKey || k === currentOT.titleProperty) continue;
      if (textFieldSet.has(k) || /^(summary|description|notes|body|content|details|comment)$/i.test(k)) continue;
      if (p.sensitivity === "CONFIDENTIAL" || p.sensitivity === "RESTRICTED" || (p.markings && p.markings.length > 0)) continue;
      const base = p.type?.base;
      if (base === "vector" || base === "geopoint" || base === "attachment" || base === "mediaReference" || base === "timeseries" || base === "struct") continue;
      const hasEnum = Boolean(p.constraints?.enum?.length) || Boolean(p.valueType && ontology.valueTypes?.[p.valueType]?.constraints?.enum?.length);
      if (hasEnum || /^(status|severity|priority|category|type|stage|state|tier|region|fleet|department|tailNumber|aircraftType)$/i.test(k)) {
        prioritized.push(k);
      } else if (base === "boolean") {
        secondary.push(k);
      }
    }
    return [...prioritized, ...secondary].slice(0, 4);
  }, [currentOT, propOrder, ontology.valueTypes]);

  const numericAggProps = useMemo(() => {
    if (!currentOT) return [];
    return propOrder.filter((k) => {
      const b = currentOT.properties[k]?.type?.base;
      return b === "integer" || b === "long" || b === "double" || b === "decimal";
    });
  }, [currentOT, propOrder]);

  const nonVectorAggProps = useMemo(() => {
    if (!currentOT) return [];
    return propOrder.filter((k) => currentOT.properties[k]?.type?.base !== "vector");
  }, [currentOT, propOrder]);

  useEffect(() => {
    setPills([]);
    setSpatialQuery(null);
    setSearchText("");
    setRerankEnabled(false);
    setFacets({});
    setNextPageToken("");
    setTotalMatched(null);
    setRerankedResult(false);
    setSelectedObj(null);
    setActiveSavedSet((prev) => (prev && prev.resultType === selectedOTName ? prev : null));
    setViewMode("table");
    const defaultField = propOrder.find((k) => currentOT?.properties[k]?.type?.base === "string") ?? propOrder[0] ?? "";
    setNewField(defaultField);
    const enumOrStatus =
      propOrder.find((k) => k === "status" || k === "severity" || Boolean(currentOT?.properties[k]?.constraints?.enum)) ?? defaultField;
    setAggField(enumOrStatus);
    setAggDateInterval("");
    setAggMetricOp("count");
    setAggMetricField(numericAggProps[0] ?? defaultField);
  }, [selectedOTName, currentOT, propOrder, numericAggProps]);

  const isRankedSearch = Boolean(
    currentOT && !activeSavedSet && searchText.trim() && (searchMode !== "filter" || currentOT.search?.enabled),
  );
  const activeSearchMode: "text" | "semantic" | "hybrid" = searchMode === "filter" ? "text" : searchMode;

  const isVirtualCurrentOT = Boolean(currentOT?.virtual || currentOT?.datasource?.mode === "VIRTUAL");
  const scenarioActive = Boolean(session.scenarioId.trim());

  useEffect(() => {
    if (scenarioActive || isVirtualCurrentOT) {
      setAsOfIso("");
    }
  }, [scenarioActive, isVirtualCurrentOT]);

  const toLocalDateTimeInput = (d: Date) => {
    const pad = (n: number) => String(n).padStart(2, "0");
    return `${d.getFullYear()}-${pad(d.getMonth() + 1)}-${pad(d.getDate())}T${pad(d.getHours())}:${pad(d.getMinutes())}`;
  };

  const applyAsOfPreset = (hoursAgo: number) => {
    if (scenarioActive || isVirtualCurrentOT) return;
    const d = new Date(Date.now() - hoursAgo * 3600 * 1000);
    setAsOfInput(toLocalDateTimeInput(d));
    setAsOfIso(d.toISOString());
  };

  const applyAsOfInput = () => {
    if (scenarioActive || isVirtualCurrentOT) return;
    if (!asOfInput.trim()) {
      setAsOfIso("");
      return;
    }
    const parsed = new Date(asOfInput);
    if (!Number.isNaN(parsed.getTime())) {
      setAsOfIso(parsed.toISOString());
    }
  };

  const fetchObjects = useCallback(async () => {
    if (!currentOT) return;
    setLoading(true);
    setErr("");
    try {
      if (activeSavedSet) {
        const page = await searchSavedObjectSet(session, activeSavedSet.objectSetId, {
          pageSize: 25,
          ...(asOfIso ? { asOf: asOfIso } : {}),
        });
        setRows(page.data ?? []);
        setNextPageToken(page.nextPageToken ?? "");
        setTotalMatched(null);
        setFacets({});
        setRerankedResult(false);
        return;
      }
      if (nlObjectSet) {
        const page = await searchObjectSet(session, {
          objectSet: nlObjectSet,
          pageSize: 25,
          ...(asOfIso ? { asOf: asOfIso } : {}),
        });
        setRows(page.data ?? []);
        setNextPageToken(page.nextPageToken ?? "");
        setTotalMatched(null);
        setFacets({});
        setRerankedResult(false);
        return;
      }
      const where = buildWhereClause(pills, spatialQuery, geoField, currentOT.properties ?? {}, nlExtraWhere);
      if (!asOfIso && searchText.trim() && (searchMode !== "filter" || currentOT.search?.enabled)) {
        const mode: "text" | "semantic" | "hybrid" = searchMode === "filter" ? "text" : searchMode;
        const page = await searchByMode(session, currentOT.apiName, mode, {
          query: searchText.trim(),
          where,
          pageSize: 20,
          facets: eligibleFacetFields.map((field) => ({ field, size: 12 })),
          ...(rerankEnabled ? { rerank: true } : {}),
        });
        setRows(page.data ?? []);
        setNextPageToken(page.nextPageToken ?? "");
        setTotalMatched(typeof page.totalCount === "number" ? page.totalCount : (page.data ?? []).length);
        setFacets(page.facets ?? {});
        setRerankedResult(Boolean(page.reranked));
      } else {
        const page = await searchObjects(session, currentOT.apiName, {
          where,
          pageSize: 25,
          ...(asOfIso ? { asOf: asOfIso } : {}),
        });
        setRows(page.data ?? []);
        setNextPageToken(page.nextPageToken ?? "");
        setTotalMatched(null);
        setFacets({});
        setRerankedResult(false);
      }
    } catch (e) {
      setErr(translateApiError(e, t));
      setRows([]);
      setNextPageToken("");
      setTotalMatched(null);
      setFacets({});
      setRerankedResult(false);
    } finally {
      setLoading(false);
    }
  }, [activeSavedSet, asOfIso, currentOT, pills, spatialQuery, geoField, nlExtraWhere, nlObjectSet, searchText, searchMode, rerankEnabled, eligibleFacetFields, session, t]);

  const loadMoreObjects = useCallback(async () => {
    if (!currentOT || !nextPageToken || loadingMore) return;
    setLoadingMore(true);
    setErr("");
    try {
      let page;
      if (activeSavedSet) {
        page = await searchSavedObjectSet(session, activeSavedSet.objectSetId, {
          pageSize: 25,
          pageToken: nextPageToken,
          ...(asOfIso ? { asOf: asOfIso } : {}),
        });
      } else if (nlObjectSet) {
        page = await searchObjectSet(session, {
          objectSet: nlObjectSet,
          pageSize: 25,
          pageToken: nextPageToken,
          ...(asOfIso ? { asOf: asOfIso } : {}),
        });
      } else {
        const where = buildWhereClause(pills, spatialQuery, geoField, currentOT.properties ?? {}, nlExtraWhere);
        if (!asOfIso && searchText.trim() && (searchMode !== "filter" || currentOT.search?.enabled)) {
          const mode: "text" | "semantic" | "hybrid" = searchMode === "filter" ? "text" : searchMode;
          page = await searchByMode(session, currentOT.apiName, mode, {
            query: searchText.trim(),
            where,
            pageSize: 20,
            pageToken: nextPageToken,
            facets: eligibleFacetFields.map((field) => ({ field, size: 12 })),
            ...(rerankEnabled ? { rerank: true } : {}),
          });
        } else {
          page = await searchObjects(session, currentOT.apiName, {
            where,
            pageSize: 25,
            pageToken: nextPageToken,
            ...(asOfIso ? { asOf: asOfIso } : {}),
          });
        }
      }
      setRows((prev) => {
        const seen = new Set(prev.map((r) => r.pk));
        const extra = (page.data ?? []).filter((r) => !seen.has(r.pk));
        return [...prev, ...extra];
      });
      setNextPageToken(page.nextPageToken ?? "");
      if (page.facets) setFacets(page.facets);
    } catch (e) {
      setErr(translateApiError(e, t));
    } finally {
      setLoadingMore(false);
    }
  }, [activeSavedSet, asOfIso, currentOT, nextPageToken, loadingMore, pills, spatialQuery, geoField, nlExtraWhere, nlObjectSet, searchText, searchMode, rerankEnabled, eligibleFacetFields, session, t]);

  const toggleFacetValue = useCallback((field: string, value: string) => {
    setPills((prev) => {
      const exists = prev.some((p) => p.field === field && p.op === "eq" && p.value === value);
      if (exists) {
        return prev.filter((p) => !(p.field === field && p.op === "eq" && p.value === value));
      }
      const withoutSameField = prev.filter((p) => !(p.id.startsWith("facet:") && p.field === field));
      return [...withoutSameField, { id: `facet:${field}:${value}`, field, op: "eq", value }];
    });
  }, []);

  useEffect(() => {
    void fetchObjects();
  }, [fetchObjects]);

  useEffect(() => {
    if (viewMode !== "aggregate" || !currentOT || !aggField) return;
    void (async () => {
      try {
        const prop = currentOT.properties[aggField];
        const isDateProp = prop?.type?.base === "date" || prop?.type?.base === "timestamp";
        const useDateBucket = Boolean(isDateProp && aggDateInterval);
        const metricField =
          aggMetricOp === "count"
            ? undefined
            : aggMetricOp === "countDistinct"
              ? aggMetricField || nonVectorAggProps[0]
              : numericAggProps.includes(aggMetricField)
                ? aggMetricField
                : numericAggProps[0];
        const metricSpec: Record<string, unknown> = {
          name: "value",
          op: aggMetricOp !== "count" && !metricField ? "count" : aggMetricOp,
        };
        if (metricSpec.op !== "count" && metricField) {
          metricSpec.field = metricField;
        }
        const tz = Intl.DateTimeFormat().resolvedOptions().timeZone || "UTC";
        const res = await aggregateObjects(session, currentOT.apiName, {
          ...(useDateBucket
            ? { groupByBuckets: [{ field: aggField, kind: "dateHistogram", interval: aggDateInterval, timeZone: tz }] }
            : { groupBy: [aggField] }),
          metrics: [metricSpec],
          ...(asOfIso ? { asOf: asOfIso } : {}),
        });
        const buckets = (res.groups ?? []).map((g) => {
          const rawVal = g.group?.[aggField];
          const rawStr = rawVal == null ? "" : String(rawVal);
          const resolved = useDateBucket
            ? rawStr.replace("T", " ").slice(0, 16) || t("explorer.aggUncategorized")
            : rawStr
              ? resolveEnumLabel(rawStr, prop, ontology, locale).label
              : t("explorer.aggUncategorized");
          const num = Number(g.metrics?.value ?? 0);
          return {
            name: resolved,
            raw: rawStr,
            value: Number.isFinite(num) ? Number(num.toFixed(2)) : 0,
          };
        });
        setAggBuckets(buckets);
      } catch {
        setAggBuckets([]);
      }
    })();
  }, [viewMode, currentOT, aggField, aggDateInterval, aggMetricOp, aggMetricField, numericAggProps, nonVectorAggProps, asOfIso, session, ontology, locale, i18n.language, t]);

  const open360Drawer = async (
    obj: ObjectView,
    initialTab?: "view" | "props" | "provenance" | "links" | "actions" | "comments" | "history" | "context",
  ) => {
    setSelectedObj(obj);
    const matchedView = resolveObjectViewForObject(ontology, obj.type);
    setDrawerTab(initialTab ?? (matchedView ? "view" : "props"));
    setContextRes(null);
    setProvenanceRes(null);
    setProvenanceErr("");
    setUnitOverrides({});
    setLinkedMap({});

    const objOT = ontology.objectTypes[obj.type];
    const objImpls = new Set(objOT?.implements ?? []);
    const actionsForObj = Object.values(ontology.actionTypes ?? {}).filter(
      (a) =>
        Object.values(a.parameters ?? {}).some(
          (p) => p.type.objectType === obj.type || (Boolean(p.type.interface) && objImpls.has(p.type.interface!)),
        ) || actionCreatesObjectType(a, obj.type),
    );
    if (actionsForObj.length > 0) {
      const firstAct = actionsForObj[0];
      setChosenAction(firstAct.apiName);
      setActionInitialValues(buildDrawerActionPrefill(firstAct, obj, ontology));
    } else {
      setChosenAction("");
      setActionInitialValues({});
    }

    const outLinks = Object.values(ontology.linkTypes ?? []).filter(
      (l) => l.from.objectType === obj.type || (!l.targetOntology && l.to.objectType === obj.type),
    );
    const deps = federationDeps ?? (await getFederationDependencies(session).catch(() => null));
    const reverseFedSlugs: Array<{ key: string; slug: string }> = [];
    for (const cons of deps?.downstreamConsumers ?? []) {
      for (const rl of cons.referencedAssets?.reverseLinks ?? []) {
        if (rl.providerObjectType === obj.type) {
          const qualified = `${cons.consumerOntology}.${rl.reverseNavName}`;
          reverseFedSlugs.push({ key: qualified, slug: qualified });
        }
      }
    }
    if (outLinks.length > 0 || reverseFedSlugs.length > 0) {
      setLinksLoading(true);
      try {
        const localEntries = await Promise.all(
          outLinks.map(async (l) => {
            const sideApi = l.from.objectType === obj.type ? l.from.apiName : l.to.apiName;
            const linkSlug = sideApi || l.apiName;
            try {
              const p = await getLinkedObjects(session, obj.type, obj.pk, linkSlug, 12, asOfIso || undefined);
              return [linkSlug, p.data ?? ([] as ObjectView[])] as [string, ObjectView[]];
            } catch {
              return [linkSlug, [] as ObjectView[]] as [string, ObjectView[]];
            }
          }),
        );
        const revEntries = await Promise.all(
          reverseFedSlugs.map(async ({ key, slug }) => {
            try {
              const p = await getLinkedObjects(session, obj.type, obj.pk, slug, 12, asOfIso || undefined);
              return [key, p.data ?? ([] as ObjectView[])] as [string, ObjectView[]];
            } catch {
              return [key, [] as ObjectView[]] as [string, ObjectView[]];
            }
          }),
        );
        const map: Record<string, ObjectView[]> = {};
        for (const [k, v] of [...localEntries, ...revEntries]) map[k] = v;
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
      const res = await submitCreateAction(session, createActionName, payload);
      const createdPks = (res.edits?.created ?? []).map((c) => c.pk).join(", ");
      toast(t("explorer.actionSuccess"), {
        tone: "success",
        detail: createdPks ? t("explorer.actionSuccessCreated", { pks: createdPks }) : res.status,
      });
      setCreateModalOpen(false);
      void fetchObjects();
    } catch (e) {
      setCreateMsg({ tone: "danger", text: translateApiError(e, t), rawErr: e });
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
      const b = currentOT.properties[k]?.type?.base;
      if (b === "vector") continue;
      if (!cols.includes(k)) cols.push(k);
    }
    return cols;
  }, [currentOT, propOrder]);

  const mapMarkers = useMemo<GeoMapMarker[]>(() => {
    if (!geoPointField) return [];
    const out: GeoMapMarker[] = [];
    for (const obj of rows) {
      const pt = extractGeo(obj.properties, geoPointField);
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
  }, [rows, geoPointField, currentOT, currentOTLabel, ontology, locale]);

  const mapShapes = useMemo<GeoMapShape[]>(() => {
    if (!geoShapeField) return [];
    const out: GeoMapShape[] = [];
    for (const obj of rows) {
      const geom = obj.properties[geoShapeField];
      if (!geom || typeof geom !== "object" || typeof (geom as Record<string, unknown>).type !== "string") continue;
      const titleProp = currentOT?.titleProperty;
      const stRaw = obj.properties.status ? String(obj.properties.status) : undefined;
      const stLabel = stRaw ? resolveEnumLabel(stRaw, currentOT?.properties.status, ontology, locale).label : undefined;
      out.push({
        id: obj.pk,
        objectType: currentOTLabel,
        label: String((titleProp && obj.properties[titleProp]) || obj.pk),
        status: stLabel,
        geometry: geom as Record<string, unknown>,
        color: markerColorFor(obj),
      });
    }
    return out;
  }, [rows, geoShapeField, currentOT, currentOTLabel, ontology, locale]);

  const redactedCount = useMemo(() => rows.filter((r) => (r.__redacted?.length ?? 0) > 0).length, [rows]);
  const activeSpatialLabel = spatialQuery
    ? spatialQuery.kind === "polygon"
      ? `ST_Within · ${t("geo.activeFencePolygon")}`
      : spatialQuery.kind === "radius"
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

      {/* Top ObjectType / Polymorphic Interface Selector Strip + View Switcher */}
      <div className="flex items-center justify-between gap-3 flex-wrap">
        <div className="flex items-center gap-2 flex-wrap">
          {interfaceTypes.length > 0 && (
            <div data-testid="explorer-mode-switch">
              <SegmentedControl
                value={explorerMode}
                onChange={setExplorerMode}
                options={[
                  { value: "objects", label: t("polymorphic.explorerModeObjects") },
                  { value: "interfaces", label: t("polymorphic.explorerModeInterfaces") },
                ]}
              />
            </div>
          )}
          {explorerMode === "objects" ? (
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
                      <span className="ml-1 rounded px-1 py-0 text-[9.5px] font-mono-num bg-indigo-500/20 text-indigo-700">
                        VIRTUAL
                      </span>
                    )}
                  </Button>
                );
              })}
            </div>
          ) : (
            <div className="flex items-center gap-1.5 flex-wrap">
              {interfaceTypes.map((it) => {
                const active = it.apiName === currentInterface?.apiName;
                return (
                  <Button
                    key={it.apiName}
                    size="sm"
                    variant={active ? "primary" : "default"}
                    onClick={() => setSelectedInterfaceName(it.apiName)}
                    data-testid={`explorer-iface-${it.apiName}`}
                    title={`@${it.apiName}`}
                  >
                    <span>@{resolveLabel(it, locale, it.apiName)}</span>
                  </Button>
                );
              })}
            </div>
          )}
        </div>

        {explorerMode === "objects" && (
        <div className="flex items-center gap-2 flex-wrap">
          {currentOT.entityResolution?.enabled && (
            <Button
              size="sm"
              variant="default"
              icon={<GitMerge size={13} />}
              onClick={() => setEntityResOpen(true)}
              data-testid="open-entity-resolution-btn"
            >
              {t("entityResolution.openBtn")}
            </Button>
          )}
          <Button
            size="sm"
            variant="default"
            icon={<FileSpreadsheet size={13} />}
            onClick={() => setBulkImportOpen(true)}
            data-testid="open-bulk-import-btn"
          >
            {t("bulkImport.openBtn")}
          </Button>
          <Button
            size="sm"
            variant="default"
            icon={<Download size={13} />}
            onClick={() => setGovernedExportOpen(true)}
            data-testid="open-governed-export-btn"
          >
            {t("governedExport.openBtn")}
          </Button>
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
        )}
      </div>

      {/* Polymorphic Interface Explorer (searchAround + narrowTo + inherited 360° drawer) */}
      {explorerMode === "interfaces" && currentInterface && (
        <Card className="overflow-hidden" data-testid="explorer-interface-panel">
          <CardHeader
            title={
              <span className="flex items-center gap-2 flex-wrap">
                <span>@{resolveLabel(currentInterface, locale, currentInterface.apiName)}</span>
                <Badge tone="ai">
                  {t("polymorphic.interfaceRowSummary", { count: ifaceImplObjectTypes.length })}
                </Badge>
                {ifaceSearchAroundLink && (
                  <Badge tone="blue" mono>
                    {t("polymorphic.searchAroundActiveBadge", { link: ifaceSearchAroundLink })}
                  </Badge>
                )}
                {ifaceNarrowTarget && (
                  <Badge tone="amber" mono>
                    {t("polymorphic.narrowActiveBadge", { target: ifaceNarrowTarget })}
                  </Badge>
                )}
              </span>
            }
            action={<Badge mono>{ifaceRows.length}</Badge>}
          />
          <CardBody className="flex flex-col gap-3">
            {/* Polymorphic Interface Hybrid Search bar */}
            <div className="flex items-center gap-2 flex-wrap">
              <Input
                className="flex-1 min-w-[220px]"
                value={ifaceHybridQuery}
                onChange={(e) => setIfaceHybridQuery(e.target.value)}
                onKeyDown={(e) => {
                  if (e.key === "Enter" && ifaceHybridQuery.trim()) {
                    void runInterfaceHybridSearch();
                  }
                }}
                placeholder={t("workspace.search.ifaceHybridPlaceholder")}
                data-testid="explorer-iface-hybrid-input"
              />
              <Select
                value={ifaceHybridMode}
                onChange={(e) => setIfaceHybridMode(e.target.value as "hybrid" | "text" | "semantic")}
                data-testid="explorer-iface-hybrid-mode"
              >
                <option value="hybrid">{t("workspace.search.modeHybrid")}</option>
                <option value="text">{t("workspace.search.modeText")}</option>
                <option value="semantic">{t("workspace.search.modeSemantic")}</option>
              </Select>
              <Button
                size="sm"
                variant="primary"
                icon={<Sparkles size={13} />}
                disabled={!ifaceHybridQuery.trim()}
                onClick={() => void runInterfaceHybridSearch()}
                data-testid="explorer-iface-hybrid-btn"
              >
                {t("workspace.search.ifaceHybridBtn")}
              </Button>
              <Button
                size="sm"
                variant={ifaceIncludeFederated ? "primary" : "default"}
                onClick={() => {
                  setIfaceIncludeFederated((v) => !v);
                  setIfaceSearchAroundLink("");
                  setIfaceNarrowTarget("");
                }}
                data-testid="explorer-interface-include-federated"
              >
                {t("federation.explorerIncludeFederated")}
              </Button>
              {ifaceHybridActive && (
                <Button
                  size="sm"
                  onClick={() => {
                    setIfaceHybridActive(false);
                    setIfaceHybridQuery("");
                    setIfaceTypeFacets([]);
                  }}
                  data-testid="explorer-iface-hybrid-clear"
                >
                  {t("workspace.search.ifaceHybridClear")}
                </Button>
              )}
            </div>
            {ifaceTypeFacets.length > 0 && (
              <div className="flex items-center gap-1.5 flex-wrap" data-testid="explorer-iface-type-facets">
                {ifaceTypeFacets.map((fb) => (
                  <Badge key={fb.value} tone="blue" mono>
                    {fb.value}: {fb.count}
                  </Badge>
                ))}
              </div>
            )}

            <div className="grid grid-cols-1 sm:grid-cols-2 gap-3">
              <div>
                <FieldLabel>{t("polymorphic.searchAroundLabel")}</FieldLabel>
                <Select
                  className="w-full"
                  value={ifaceSearchAroundLink}
                  disabled={(currentInterface.links ?? []).length === 0}
                  onChange={(e) => {
                    setIfaceSearchAroundLink(e.target.value);
                    setIfaceNarrowTarget("");
                  }}
                  data-testid="explorer-iface-search-around"
                >
                  <option value="">
                    {(currentInterface.links ?? []).length === 0
                      ? t("polymorphic.noInterfaceLinks")
                      : t("polymorphic.searchAroundNone")}
                  </option>
                  {(currentInterface.links ?? []).map((il) => (
                    <option key={il.apiName} value={il.apiName}>
                      {il.apiName} → {il.target}
                    </option>
                  ))}
                </Select>
              </div>
              <div>
                <FieldLabel>{t("polymorphic.narrowToLabel")}</FieldLabel>
                <Select
                  className="w-full"
                  value={ifaceNarrowTarget}
                  disabled={Boolean(ifaceSearchAroundLink)}
                  onChange={(e) => setIfaceNarrowTarget(e.target.value)}
                  data-testid="explorer-iface-narrow-to"
                >
                  <option value="">{t("polymorphic.narrowToAll")}</option>
                  {ifaceImplObjectTypes.map((ot) => (
                    <option key={ot.apiName} value={ot.apiName}>
                      {resolveLabel(ot, locale, ot.apiName)} ({ot.apiName})
                    </option>
                  ))}
                  {ifaceSubInterfaces.map((sub) => (
                    <option key={`@${sub.apiName}`} value={`@${sub.apiName}`}>
                      @{resolveLabel(sub, locale, sub.apiName)} ({sub.apiName})
                    </option>
                  ))}
                </Select>
              </div>
            </div>

            {ifaceErr ? (
              <Callout tone="danger">{ifaceErr}</Callout>
            ) : ifaceLoading ? (
              <div className="py-10 text-center">
                <Spinner label={t("polymorphic.loadingInterface")} />
              </div>
            ) : ifaceRows.length === 0 ? (
              <EmptyState title={t("polymorphic.emptyInterface")} />
            ) : (
              <div className="overflow-x-auto">
                <table className="console-table compact">
                  <thead>
                    <tr>
                      <th>{t("polymorphic.objectTypeColumn")}</th>
                      <th>PK</th>
                      {(ifaceNarrowTarget && !ifaceNarrowTarget.startsWith("@") && ontology.objectTypes[ifaceNarrowTarget]
                        ? ontology.objectTypes[ifaceNarrowTarget].propertyOrder
                            .filter((p) => ontology.objectTypes[ifaceNarrowTarget].properties[p]?.type?.base !== "vector")
                            .slice(0, 5)
                        : currentInterface.propertyOrder
                      ).map((col) => {
                        const propMeta =
                          (ifaceNarrowTarget && !ifaceNarrowTarget.startsWith("@")
                            ? ontology.objectTypes[ifaceNarrowTarget]?.properties?.[col]
                            : undefined) ?? currentInterface.properties[col];
                        return <th key={col}>{resolveLabel(propMeta, locale, col)}</th>;
                      })}
                    </tr>
                  </thead>
                  <tbody>
                    {ifaceRows.map((row) => {
                      const rowOT = ontology.objectTypes[row.type];
                      const displayCols =
                        ifaceNarrowTarget && !ifaceNarrowTarget.startsWith("@") && ontology.objectTypes[ifaceNarrowTarget]
                          ? ontology.objectTypes[ifaceNarrowTarget].propertyOrder
                              .filter((p) => ontology.objectTypes[ifaceNarrowTarget].properties[p]?.type?.base !== "vector")
                              .slice(0, 5)
                          : currentInterface.propertyOrder;
                      return (
                        <tr
                          key={`${row.ontology || ontology.apiName}:${row.rid || `${row.type}:${row.pk}`}`}
                          className="cursor-pointer"
                          data-testid={`explorer-iface-row-${row.type}-${row.pk}`}
                          onClick={() => {
                            if (row.ontology && row.ontology !== ontology.apiName && onJumpToFederatedObject) {
                              onJumpToFederatedObject(row.ontology, row.type, row.pk);
                              return;
                            }
                            void open360Drawer(row);
                          }}
                        >
                          <td>
                            <div className="flex items-center gap-1.5 flex-wrap">
                              <Badge tone="blue">{resolveLabel(rowOT, locale, row.type)}</Badge>
                              {row.ontology && row.ontology !== ontology.apiName && (
                                <Badge tone="ai" mono data-testid={`explorer-iface-ont-${row.ontology}-${row.pk}`}>
                                  {row.ontology}
                                </Badge>
                              )}
                            </div>
                          </td>
                          <td className="font-mono-num text-[12px]">
                            <div>{row.pk}</div>
                            {row.highlights && Object.keys(row.highlights).length > 0 && (
                              <div
                                className="text-[11px] mt-0.5 truncate max-w-[260px]"
                                style={{ color: "var(--text-secondary)" }}
                                data-testid={`explorer-iface-highlight-${row.type}-${row.pk}`}
                              >
                                {renderSafeHighlightSnippet(Object.values(row.highlights)[0]?.[0] ?? "")}
                              </div>
                            )}
                          </td>
                          {displayCols.map((col) => {
                            const propMeta = rowOT?.properties?.[col] ?? currentInterface.properties[col];
                            const val = col === rowOT?.primaryKey ? row.pk : row.properties?.[col];
                            const enumRes =
                              val !== null && val !== undefined && typeof val !== "object"
                                ? resolveEnumLabel(val, propMeta, ontology, locale)
                                : null;
                            return (
                              <td key={col} className="text-[12px]">
                                {enumRes?.isLocalized ? (
                                  <Badge tone={statusBadgeTone(enumRes.raw)}>{enumRes.label}</Badge>
                                ) : (
                                  <span className="font-mono-num">{formatCellValue(val)}</span>
                                )}
                              </td>
                            );
                          })}
                        </tr>
                      );
                    })}
                  </tbody>
                </table>
              </div>
            )}
          </CardBody>
        </Card>
      )}

      {explorerMode === "objects" && (
      <>
      {/* Point-in-Time (asOf) Historical Slice Bar */}
      <div
        data-testid="temporal-asof-bar"
        className="flex items-center justify-between gap-2.5 flex-wrap rounded-[10px] border px-3 py-2 text-[12px]"
        style={{
          background: asOfIso ? "var(--warning-soft)" : "var(--bg-surface)",
          borderColor: asOfIso ? "var(--warning-border)" : "var(--border-subtle)",
        }}
      >
        <div className="flex items-center gap-2 flex-wrap min-w-0">
          <Clock size={14} style={{ color: asOfIso ? "var(--warning-text)" : "var(--text-muted)" }} />
          <span className="font-semibold whitespace-nowrap">{t("temporal.barLabel")}</span>
          <Badge tone={asOfIso ? "amber" : "green"}>
            {asOfIso ? t("temporal.historicalBadge") : t("temporal.liveBadge")}
          </Badge>
          {scenarioActive ? (
            <span className="text-[11.5px]" style={{ color: "var(--text-muted)" }}>
              {t("temporal.scenarioDisabledHint")}
            </span>
          ) : isVirtualCurrentOT ? (
            <span className="text-[11.5px]" style={{ color: "var(--text-muted)" }}>
              {t("temporal.virtualUnsupportedHint")}
            </span>
          ) : asOfIso ? (
            <span className="text-[11.5px] font-mono-num" style={{ color: "var(--warning-text)" }}>
              {t("temporal.activeBanner", { asOf: new Date(asOfIso).toLocaleString() })}
            </span>
          ) : null}
        </div>
        <div className="flex items-center gap-1.5 flex-wrap">
          <Button
            size="sm"
            variant="ghost"
            disabled={scenarioActive || isVirtualCurrentOT}
            onClick={() => applyAsOfPreset(1)}
            data-testid="temporal-preset-1h"
          >
            {t("temporal.preset1h")}
          </Button>
          <Button
            size="sm"
            variant="ghost"
            disabled={scenarioActive || isVirtualCurrentOT}
            onClick={() => applyAsOfPreset(24)}
            data-testid="temporal-preset-24h"
          >
            {t("temporal.preset24h")}
          </Button>
          <input
            type="datetime-local"
            value={asOfInput}
            disabled={scenarioActive || isVirtualCurrentOT}
            onChange={(e) => setAsOfInput(e.target.value)}
            data-testid="temporal-asof-input"
            className="h-7 rounded-[7px] border px-2 text-[11.5px] font-mono-num"
            style={{
              background: "var(--bg-surface)",
              borderColor: "var(--border-subtle)",
              color: "var(--text-primary)",
            }}
          />
          <Button
            size="sm"
            variant="default"
            disabled={scenarioActive || isVirtualCurrentOT || !asOfInput.trim()}
            onClick={applyAsOfInput}
            data-testid="temporal-asof-apply-btn"
          >
            {t("temporal.applyBtn")}
          </Button>
          {asOfIso && (
            <Button
              size="sm"
              variant="primary"
              onClick={() => {
                setAsOfIso("");
                setAsOfInput("");
              }}
              data-testid="temporal-asof-reset-btn"
            >
              {t("temporal.resetLiveBtn")}
            </Button>
          )}
        </div>
      </div>

      {/* Compact 4-KPI Bar */}
      <div className="grid grid-cols-2 lg:grid-cols-4 gap-3">
        <Card className="px-3.5 py-2.5 flex items-center justify-between">
          <div>
            <div className="text-[11.5px]" style={{ color: "var(--text-muted)" }}>{t("explorer.kpiHits")}</div>
            <div className="font-mono-num text-[20px] font-bold flex items-baseline gap-2">
              <span>{rows.length}</span>
              {totalMatched !== null && totalMatched > rows.length && (
                <span className="text-[11.5px] font-normal" style={{ color: "var(--text-muted)" }}>
                  {t("explorer.totalMatched", { count: totalMatched })}
                </span>
              )}
            </div>
          </div>
          <div className="flex items-center gap-1.5">
            {rerankedResult && <Badge tone="ai">{t("explorer.rerankedBadge")}</Badge>}
            <Badge tone="blue">{t("explorer.kpiLiveSearch")}</Badge>
          </div>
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
        <Select value={searchMode} onChange={(e) => setSearchMode(e.target.value as typeof searchMode)} className="w-[124px]">
          <option value="filter">{t("explorer.modeFilter")}</option>
          <option value="text">{t("explorer.modeText")}</option>
          <option value="semantic">{t("explorer.modeSemantic")}</option>
          <option value="hybrid">{t("explorer.modeHybrid")}</option>
        </Select>
        <label
          className="inline-flex items-center gap-1.5 px-2.5 py-1 rounded-md text-[12px] cursor-pointer select-none border transition-colors"
          style={{
            borderColor: rerankEnabled ? "var(--accent)" : "var(--border-subtle)",
            background: rerankEnabled ? "var(--accent-subtle)" : "var(--bg-surface)",
            color: rerankEnabled ? "var(--accent-text)" : "var(--text-secondary)",
          }}
        >
          <input
            type="checkbox"
            checked={rerankEnabled}
            onChange={(e) => {
              const checked = e.target.checked;
              setRerankEnabled(checked);
              if (checked && searchMode === "filter") {
                setSearchMode("text");
              }
            }}
            className="accent-[var(--accent)]"
          />
          <span>{t("explorer.rerankToggle")}</span>
        </label>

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
          <div className="flex items-center gap-1.5">
            <Button size="xs" icon={<Plus size={12} />} onClick={() => setAddingFilter(true)}>
              {t("explorer.btnAddFilter")}
            </Button>
            <Button
              size="xs"
              variant={nlBarOpen ? "primary" : "default"}
              icon={<Sparkles size={12} />}
              onClick={() => setNlBarOpen((v) => !v)}
              data-testid="explorer-nl-toggle-btn"
            >
              {t("nl2query.toggleBtn")}
            </Button>
          </div>
        )}

        {nlSummary && (
          <Badge tone="ai" className="gap-1.5" data-testid="explorer-nl-active-badge">
            <span>{nlSummary}</span>
            <button
              type="button"
              onClick={() => {
                setNlExtraWhere(null);
                setNlSummary("");
              }}
              className="cursor-pointer"
            >
              <X size={11} />
            </button>
          </Badge>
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

      {nlBarOpen && (
        <NL2QueryBar
          session={session}
          interfaces={Object.keys(ontology.interfaceTypes ?? {}).sort()}
          onApply={(plan, chips, effectiveWhere, effectiveObjectSet) => {
            if (plan.objectType && ontology.objectTypes[plan.objectType] && plan.objectType !== selectedOTName) {
              setSelectedOTName(plan.objectType);
            }
            setNlObjectSet(effectiveObjectSet ?? null);
            setNlInterfaceType(plan.interfaceType ?? "");
            setNlExtraWhere(effectiveObjectSet ? null : (effectiveWhere ?? null));
            const hopSummaries = (plan.hops ?? []).map((h) => h.summary);
            const chipSummaries = chips.map((c) => c.summary);
            setNlSummary([...chipSummaries, ...hopSummaries].join(" · ") || plan.explanation);
          }}
          onClear={() => {
            setNlObjectSet(null);
            setNlInterfaceType("");
            setNlExtraWhere(null);
            setNlSummary("");
          }}
        />
      )}

      {err && <Callout tone="danger" title={t("explorer.queryFailed")}>{err}</Callout>}

      {/* View Mode 1: Data Table (+ Dynamic Facets Sidebar in Ranked Search Mode) */}
      {viewMode === "table" && (
        <div className="flex flex-col md:flex-row gap-3 items-start">
          {isRankedSearch && Object.keys(facets).length > 0 && (
            <Card className="w-full md:w-[224px] shrink-0" data-testid="explorer-facets-sidebar">
              <CardHeader
                title={
                  <span className="flex items-center gap-1.5 text-[12.5px]">
                    <Filter size={13} style={{ color: "var(--accent)" }} />
                    {t("explorer.facetsTitle")}
                  </span>
                }
                action={
                  pills.some((p) => p.id.startsWith("facet:")) ? (
                    <Button
                      size="xs"
                      variant="ghost"
                      onClick={() => setPills((prev) => prev.filter((p) => !p.id.startsWith("facet:")))}
                    >
                      {t("explorer.facetsClearAll")}
                    </Button>
                  ) : (
                    <Badge tone="neutral">
                      {activeSearchMode === "semantic"
                        ? t("explorer.modeSemantic")
                        : activeSearchMode === "hybrid"
                          ? t("explorer.modeHybrid")
                          : t("explorer.modeText")}
                    </Badge>
                  )
                }
              />
              <CardBody className="flex flex-col gap-3">
                {Object.entries(facets).every(([, buckets]) => buckets.length === 0) ? (
                  <div className="text-[12px]" style={{ color: "var(--text-muted)" }}>
                    {t("explorer.facetsEmpty")}
                  </div>
                ) : (
                  Object.entries(facets).map(([field, buckets]) => {
                    if (buckets.length === 0) return null;
                    const prop = currentOT.properties[field];
                    const fieldLabel = resolveLabel(prop, locale, field);
                    return (
                      <div key={field} className="flex flex-col gap-1.5">
                        <div className="text-[11px] font-semibold uppercase tracking-wide" style={{ color: "var(--text-muted)" }}>
                          {fieldLabel}
                        </div>
                        <div className="flex flex-col gap-1">
                          {buckets.map((b) => {
                            const active = pills.some((p) => p.field === field && p.op === "eq" && p.value === b.value);
                            const label = resolveEnumLabel(b.value, prop, ontology, locale).label || b.value;
                            return (
                              <button
                                key={`${field}:${b.value}`}
                                type="button"
                                onClick={() => toggleFacetValue(field, b.value)}
                                className="flex items-center justify-between gap-2 px-2 py-1 rounded text-left text-[12px] transition-colors cursor-pointer border"
                                style={{
                                  borderColor: active ? "var(--accent)" : "var(--border-subtle)",
                                  background: active ? "var(--accent-subtle)" : "var(--bg-subtle)",
                                  color: active ? "var(--accent-text)" : "var(--text-primary)",
                                }}
                              >
                                <span className="truncate" title={label}>{label}</span>
                                <span className="font-mono-num text-[11px] px-1.5 py-0.5 rounded-full shrink-0" style={{ background: "var(--bg-surface)", color: "var(--text-muted)" }}>
                                  {b.count}
                                </span>
                              </button>
                            );
                          })}
                        </div>
                      </div>
                    );
                  })
                )}
              </CardBody>
            </Card>
          )}
          <Card className="overflow-hidden flex-1 min-w-0 w-full">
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
              <>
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
                              const cipherMeta =
                                obj.__cipherFields?.[col] ??
                                (prop?.cipher ? { channel: prop.cipher.channel, masked: true, canDecrypt: false } : undefined);
                              const computeErr = obj.__computeErrors?.[col];
                              if (isRedacted) {
                                return (
                                  <td key={col}>
                                    <Badge tone="neutral">
                                      <Lock size={10} /> {t("explorer.redactedBadge")}
                                    </Badge>
                                  </td>
                                );
                              }
                              if (cipherMeta) {
                                return (
                                  <td key={col}>
                                    <CipherFieldBadgeAndModal
                                      session={session}
                                      objectType={obj.type}
                                      pk={obj.pk}
                                      property={col}
                                      maskedValue={val}
                                      meta={cipherMeta}
                                      compact
                                    />
                                  </td>
                                );
                              }
                              if (computeErr) {
                                return (
                                  <td key={col}>
                                    <ComputeErrorBadge property={col} code={computeErr} compact />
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
                              if (prop?.renderHints) {
                                return (
                                  <td key={col} className={typeof val === "number" ? "font-mono-num" : "max-w-[260px] truncate"}>
                                    <FormattedPropertyValue
                                      value={val}
                                      property={prop}
                                      ontology={ontology}
                                      locale={locale}
                                    />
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
                <div
                  className="px-3.5 py-2 flex items-center justify-between gap-2 border-t text-[12px]"
                  style={{ borderColor: "var(--border-subtle)", color: "var(--text-muted)" }}
                >
                  <span>
                    {t("explorer.totalLoaded", { count: rows.length })}
                    {totalMatched !== null ? ` · ${t("explorer.totalMatched", { count: totalMatched })}` : ""}
                  </span>
                  {nextPageToken && (
                    <Button
                      size="xs"
                      variant="primary"
                      loading={loadingMore}
                      onClick={() => void loadMoreObjects()}
                      data-testid="explorer-next-page"
                    >
                      {loadingMore ? t("explorer.loadingMore") : t("explorer.nextPage")}
                    </Button>
                  )}
                </div>
              </>
            )}
          </Card>
        </div>
      )}

      {/* View Mode 2: PostGIS Geo Map */}
      {viewMode === "map" && geoField && (
        <GeoMapCanvas
          markers={mapMarkers}
          shapes={mapShapes}
          height={460}
          selectedId={selectedObj?.pk}
          onSelectMarker={(m) => {
            const found = rows.find((r) => r.pk === m.id);
            if (found) void open360Drawer(found);
          }}
          onSelectShape={(s) => {
            const found = rows.find((r) => r.pk === s.id);
            if (found) void open360Drawer(found);
          }}
          onSpatialFilter={(q) => setSpatialQuery(q)}
          activeSpatialLabel={activeSpatialLabel}
        />
      )}

      {/* View Mode 3: Recharts Aggregation (countDistinct / percentiles / dateHistogram) */}
      {viewMode === "aggregate" && (
        <Card>
          <CardHeader
            title={t("explorer.aggTitle", { name: currentOTLabel })}
            action={
              <div className="flex items-center gap-2 flex-wrap">
                <Select
                  value={aggField}
                  onChange={(e) => {
                    const nextField = e.target.value;
                    setAggField(nextField);
                    const nextBase = currentOT.properties[nextField]?.type?.base;
                    if (nextBase !== "date" && nextBase !== "timestamp") setAggDateInterval("");
                  }}
                  className="h-7 text-[12px]"
                >
                  {nonVectorAggProps.map((k) => (
                    <option key={k} value={k}>
                      {t("explorer.aggGroupBy")}: {resolveLabel(currentOT.properties[k], locale, k)}
                    </option>
                  ))}
                </Select>
                {(currentOT.properties[aggField]?.type?.base === "date" ||
                  currentOT.properties[aggField]?.type?.base === "timestamp") && (
                  <Select
                    value={aggDateInterval}
                    onChange={(e) => setAggDateInterval(e.target.value as typeof aggDateInterval)}
                    className="h-7 text-[12px]"
                  >
                    <option value="">{t("explorer.aggIntervalExact")}</option>
                    <option value="hour">{t("explorer.aggIntervalHour")}</option>
                    <option value="day">{t("explorer.aggIntervalDay")}</option>
                    <option value="week">{t("explorer.aggIntervalWeek")}</option>
                    <option value="month">{t("explorer.aggIntervalMonth")}</option>
                  </Select>
                )}
                <Select
                  value={aggMetricOp}
                  onChange={(e) => setAggMetricOp(e.target.value as typeof aggMetricOp)}
                  className="h-7 text-[12px]"
                >
                  <option value="count">{t("explorer.aggMetricCount")}</option>
                  <option value="countDistinct">{t("explorer.aggMetricCountDistinct")}</option>
                  <option value="sum">{t("explorer.aggMetricSum")}</option>
                  <option value="avg">{t("explorer.aggMetricAvg")}</option>
                  <option value="min">{t("explorer.aggMetricMin")}</option>
                  <option value="max">{t("explorer.aggMetricMax")}</option>
                  <option value="p50">{t("explorer.aggMetricP50")}</option>
                  <option value="p90">{t("explorer.aggMetricP90")}</option>
                  <option value="p95">{t("explorer.aggMetricP95")}</option>
                  <option value="p99">{t("explorer.aggMetricP99")}</option>
                </Select>
                {aggMetricOp !== "count" && (
                  <Select
                    value={aggMetricField}
                    onChange={(e) => setAggMetricField(e.target.value)}
                    className="h-7 text-[12px]"
                  >
                    {(aggMetricOp === "countDistinct" ? nonVectorAggProps : numericAggProps).map((k) => (
                      <option key={k} value={k}>
                        {t("explorer.aggMetricField")}: {resolveLabel(currentOT.properties[k], locale, k)}
                      </option>
                    ))}
                  </Select>
                )}
              </div>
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
                  <Bar dataKey="value" radius={[6, 6, 0, 0]}>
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
          {createMsg && (
            <>
              <Callout tone={createMsg.tone}>{createMsg.text}</Callout>
              {createMsg.rawErr ? <MissingMarkingCallout session={session} error={createMsg.rawErr} /> : null}
            </>
          )}
        </div>
      </Modal>
      </>
      )}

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
              <ObjectWritebackStatusHeaderBadge
                session={session}
                ontology={ontology}
                objectType={selectedObj.type}
                pk={selectedObj.pk}
              />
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
            {ontology.objectTypes[selectedObj.type]?.stateMachine && (
              <ObjectLifecycleStateBar
                ontology={ontology}
                objectType={ontology.objectTypes[selectedObj.type]}
                object={selectedObj}
                onTriggerTransitionAction={(actName, targetState) => {
                  setChosenAction(actName);
                  const act = ontology.actionTypes[actName];
                  const smProp = ontology.objectTypes[selectedObj.type]?.stateMachine?.property;
                  const prefill: Record<string, string> = {};
                  for (const [pk, param] of Object.entries(act?.parameters ?? {})) {
                    if (param.type.objectType === selectedObj.type) {
                      prefill[pk] = selectedObj.pk;
                    } else if (
                      pk === smProp ||
                      pk.toLowerCase().includes("status") ||
                      pk.toLowerCase().includes("state")
                    ) {
                      prefill[pk] = targetState;
                    } else if (param.default !== undefined && param.default !== null) {
                      prefill[pk] = String(param.default);
                    }
                  }
                  setActionInitialValues(prefill);
                  setDrawerTab("actions");
                }}
              />
            )}
            <div className="overflow-x-auto pb-0.5">
              <SegmentedControl
                value={drawerTab}
                onChange={(tab) => {
                  setDrawerTab(tab);
                  if (tab === "context" && !contextRes) void loadObjectContext();
                  if (tab === "provenance" && selectedObj && !provenanceRes && !provenanceLoading) {
                    setProvenanceLoading(true);
                    setProvenanceErr("");
                    void fetchObjectProvenance(session, selectedObj.type, selectedObj.pk)
                      .then((res) => setProvenanceRes(res))
                      .catch((e) => setProvenanceErr(translateApiError(e, t)))
                      .finally(() => setProvenanceLoading(false));
                  }
                }}
                options={[
                  ...(declaredObjectView
                    ? [{ value: "view" as const, label: locale === "en-US" ? "360° View" : "声明式视图" }]
                    : []),
                  { value: "props" as const, label: t("explorer.tabProps") },
                  { value: "provenance" as const, label: t("workspace.search.tabProvenance") },
                  { value: "links" as const, label: t("explorer.tabLinks") },
                  { value: "actions" as const, label: t("explorer.tabActions", { count: applicableActions.length }) },
                  { value: "comments" as const, label: t("comments.tabLabel") },
                  { value: "history" as const, label: locale === "en-US" ? "Time-Travel" : "时间旅行" },
                  { value: "context" as const, label: t("explorer.tabContext") },
                ]}
              />
            </div>

            {drawerTab === "provenance" && (
              <Card className="overflow-hidden" data-testid="object-provenance-panel">
                <CardHeader
                  title={t("workspace.search.provenanceTitle")}
                  action={
                    provenanceRes ? (
                      <Badge mono>{Object.keys(provenanceRes.properties ?? {}).length}</Badge>
                    ) : null
                  }
                />
                <CardBody className="p-0 overflow-x-auto">
                  {provenanceLoading ? (
                    <div className="py-8 text-center">
                      <Spinner label={t("common.loading")} />
                    </div>
                  ) : provenanceErr ? (
                    <div className="p-3">
                      <Callout tone="danger">{provenanceErr}</Callout>
                    </div>
                  ) : !provenanceRes || Object.keys(provenanceRes.properties ?? {}).length === 0 ? (
                    <div className="p-4">
                      <EmptyState title={t("workspace.search.provenanceEmpty")} />
                    </div>
                  ) : (
                    <table className="console-table compact">
                      <thead>
                        <tr>
                          <th>{t("workspace.search.provenanceColField")}</th>
                          <th>{t("workspace.search.provenanceColSource")}</th>
                          <th>{t("workspace.search.provenanceColActor")}</th>
                          <th>{t("workspace.search.provenanceColUpdated")}</th>
                        </tr>
                      </thead>
                      <tbody>
                        {Object.entries(provenanceRes.properties)
                          .sort(([a], [b]) => a.localeCompare(b))
                          .map(([propName, meta]) => (
                            <tr key={propName} data-testid={`provenance-row-${propName}`}>
                              <td className="font-mono-num text-[12px]">{propName}</td>
                              <td className="text-[12px]">
                                <Badge tone="blue" mono>
                                  {meta.source}
                                  {meta.sourceId ? `:${meta.sourceId}` : meta.pipelineId ? `:${meta.pipelineId}` : ""}
                                </Badge>
                              </td>
                              <td className="font-mono-num text-[11.5px]">
                                {meta.actor || meta.actionRid || meta.pipelineId || "—"}
                              </td>
                              <td className="font-mono-num text-[11.5px]" style={{ color: "var(--text-muted)" }}>
                                {meta.updatedAt || "—"}
                              </td>
                            </tr>
                          ))}
                      </tbody>
                    </table>
                  )}
                </CardBody>
              </Card>
            )}

            {drawerTab === "comments" && (
              <ObjectCommentsPanel session={session} objectType={selectedObj.type} objectPk={selectedObj.pk} />
            )}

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
                  const targetImpls = new Set(ontology.objectTypes[obj.type]?.implements ?? []);
                  const prefill: Record<string, string> = {};
                  for (const [pk, param] of Object.entries(act?.parameters ?? {})) {
                    if (param.type.objectType === obj.type) prefill[pk] = obj.pk;
                    else if (param.type.interface && targetImpls.has(param.type.interface)) {
                      prefill[pk] = JSON.stringify({ objectType: obj.type, primaryKey: obj.pk, type: obj.type, pk: obj.pk });
                    } else if (param.default !== undefined && param.default !== null) prefill[pk] = String(param.default);
                  }
                  setActionInitialValues(prefill);
                  setDrawerTab("actions");
                }}
              />
            )}

            {drawerTab === "props" && (
              <>
              <Card className="overflow-hidden">
                <table className="console-table compact">
                  <tbody>
                    {(drawerTargetOT?.propertyOrder ?? Object.keys(selectedObj.properties ?? {})).map((k) => {
                      const prop = drawerTargetOT?.properties[k];
                      const isRedacted = (selectedObj.__redacted ?? []).includes(k);
                      const val = k === drawerTargetOT?.primaryKey ? selectedObj.pk : selectedObj.properties[k];
                      const cipherMeta =
                        selectedObj.__cipherFields?.[k] ??
                        (prop?.cipher ? { channel: prop.cipher.channel, masked: true, canDecrypt: false } : undefined);
                      const computeErr = selectedObj.__computeErrors?.[k];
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
                              <Badge tone="amber" data-testid={`abac-masked-badge-${k}`}>
                                <Lock size={10} />{" "}
                                {prop?.maskingPolicy
                                  ? `${t("workspace.search.abacMaskedBadge")}${prop.maskingPolicy.maskMode ? ` · ${prop.maskingPolicy.maskMode}` : ""}`
                                  : `${t("explorer.redactedLabel")} · ${resolveSensitivityLabel(prop?.sensitivity, locale)}`}
                              </Badge>
                            ) : cipherMeta ? (
                              <CipherFieldBadgeAndModal
                                session={session}
                                objectType={selectedObj.type}
                                pk={selectedObj.pk}
                                property={k}
                                maskedValue={val}
                                meta={cipherMeta}
                              />
                            ) : computeErr ? (
                              <ComputeErrorBadge property={k} code={computeErr} />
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
                                ) : prop?.type?.base === "mediaReference" && isMediaReferenceValue(val) ? (
                                  <MediaReferenceBadge
                                    session={session}
                                    objectType={selectedObj.type}
                                    pk={selectedObj.pk}
                                    property={k}
                                    value={val}
                                  />
                                ) : prop?.type?.base === "timeseries" && val && typeof val === "object" ? (
                                  <Badge tone="blue" mono>
                                    {String((val as Record<string, unknown>).seriesId ?? k)}
                                    {(val as Record<string, unknown>).unit ? ` · ${String((val as Record<string, unknown>).unit)}` : ""}
                                  </Badge>
                                ) : (
                                  (() => {
                                    const vt = prop?.valueType ? ontology.valueTypes?.[prop.valueType] : undefined;
                                    const dimUnits =
                                      vt?.dimension && vt?.unit ? unitsForDimension(vt.dimension) : [];
                                    const numVal =
                                      typeof val === "number"
                                        ? val
                                        : typeof val === "string" && val.trim() !== "" && Number.isFinite(Number(val))
                                          ? Number(val)
                                          : null;
                                    if (vt?.unit && dimUnits.length > 1 && numVal !== null) {
                                      const activeUnit = unitOverrides[k] || vt.unit;
                                      let displayNum = numVal;
                                      try {
                                        displayNum = convertUnit(numVal, vt.unit, activeUnit);
                                      } catch {
                                        displayNum = numVal;
                                      }
                                      return (
                                        <span className="inline-flex items-center gap-1.5">
                                          <span className="font-mono-num" data-testid={`unit-value-${k}`}>
                                            {formatConvertedNumber(displayNum)} {activeUnit}
                                          </span>
                                          <select
                                            aria-label={`${t("workspace.search.unitSwitcherLabel")} ${k}`}
                                            data-testid={`unit-switcher-${k}`}
                                            value={activeUnit}
                                            onChange={(e) =>
                                              setUnitOverrides((prev) => ({ ...prev, [k]: e.target.value }))
                                            }
                                            className="h-6 px-1.5 rounded-[4px] border text-[11px] font-mono-num cursor-pointer"
                                            style={{
                                              background: "var(--er-subtle, var(--bg-surface-muted))",
                                              borderColor: "var(--er-line, var(--border-subtle))",
                                              color: "var(--er-text, var(--text-primary))",
                                            }}
                                          >
                                            {dimUnits.map((u) => (
                                              <option key={u} value={u}>
                                                {u}
                                              </option>
                                            ))}
                                          </select>
                                        </span>
                                      );
                                    }
                                    return <span className="font-mono-num">{formatCellValue(val)}</span>;
                                  })()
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
                        formulaSummary={prop?.timeseries?.formula?.expression}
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
                      (l) => l.apiName === linkName || l.from.apiName === linkName || (!l.targetOntology && l.to.apiName === linkName),
                    );
                    const dotIdx = !lt ? linkName.indexOf(".") : -1;
                    const revConsOnt = dotIdx > 0 ? linkName.slice(0, dotIdx) : "";
                    const revNav = dotIdx > 0 ? linkName.slice(dotIdx + 1) : "";
                    const linkLabel = lt ? resolveLabel(lt, locale, linkName) : revNav || linkName;
                    const federatedOnt = lt?.targetOntology || revConsOnt || items[0]?.ontology || "";
                    return (
                      <Card key={linkName}>
                        <CardHeader
                          title={
                            <span className="flex items-center gap-1.5 flex-wrap" title={linkName}>
                              <span>{linkLabel}</span>
                              {revConsOnt ? (
                                <Badge
                                  tone="ai"
                                  mono
                                  data-testid={`federated-reverse-link-badge-${revConsOnt}-${revNav}`}
                                >
                                  {t("federation.reverseReadOnlyBadge", { ontology: revConsOnt })}
                                </Badge>
                              ) : federatedOnt ? (
                                <Badge tone="ai" mono data-testid={`federated-link-badge-${linkName}`}>
                                  {t("federation.readOnlyBadge", { ontology: federatedOnt })}
                                </Badge>
                              ) : null}
                            </span>
                          }
                          action={<Badge mono>{items.length}</Badge>}
                        />
                        <CardBody className="py-2 flex flex-col gap-1.5">
                          {items.length === 0 ? (
                            <span className="text-[12px]" style={{ color: "var(--text-muted)" }}>{t("explorer.noLinkedItems")}</span>
                          ) : (
                            items.map((item) => {
                              const itemOnt = item.ontology || lt?.targetOntology || "";
                              const importedMeta = itemOnt
                                ? ontology.importedObjectTypes?.[`${itemOnt}.${item.type}`]
                                : undefined;
                              const typeLabel = importedMeta
                                ? resolveLabel(importedMeta, locale, item.type)
                                : resolveLabel(ontology.objectTypes[item.type], locale, item.type);
                              return (
                                <div
                                  key={item.rid || item.pk}
                                  className="flex flex-col gap-1.5 rounded-md border px-2.5 py-1.5 text-[12px]"
                                  style={{ borderColor: "var(--border-subtle)" }}
                                >
                                  <div className="flex items-center justify-between gap-2">
                                    <div className="flex items-center gap-2 min-w-0">
                                      <Badge tone={itemOnt ? "ai" : "blue"}>{typeLabel}</Badge>
                                      <strong className="font-mono-num truncate">{item.pk}</strong>
                                    </div>
                                    <div className="flex items-center gap-1.5 shrink-0">
                                      {itemOnt && onJumpToFederatedObject && (
                                        <Button
                                          size="xs"
                                          icon={<ExternalLink size={11} />}
                                          data-testid={`federated-open-${itemOnt}-${item.pk}`}
                                          onClick={() => onJumpToFederatedObject(itemOnt, item.type, item.pk)}
                                        >
                                          {t("federation.jumpToOntology")}
                                        </Button>
                                      )}
                                      {!itemOnt && onOpenInVertex && (
                                        <Button size="xs" icon={<ExternalLink size={11} />} onClick={() => onOpenInVertex(item)}>
                                          {t("explorer.btnGraph")}
                                        </Button>
                                      )}
                                    </div>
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
                              );
                            })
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
                      <div className="flex items-center justify-between gap-2 mb-1">
                        <FieldLabel>{t("explorer.chooseAction")}</FieldLabel>
                        {chosenAction && (
                          <ActionWhyDisabledPopover
                            session={session}
                            objectType={selectedObj.type}
                            pk={selectedObj.pk}
                            actionType={chosenAction}
                          />
                        )}
                      </div>
                      <Select
                        value={chosenAction}
                        onChange={(e) => {
                          const nextName = e.target.value;
                          setChosenAction(nextName);
                          const act = ontology.actionTypes[nextName];
                          setActionInitialValues(buildDrawerActionPrefill(act, selectedObj, ontology));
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
                        <CardBody>
                          <GovernedActionForm
                            ontology={ontology}
                            session={session}
                            action={ontology.actionTypes[chosenAction]}
                            initialValues={actionInitialValues}
                            compact
                            onApplied={(res) => {
                              const isPendingApproval = res.status === "PENDING_APPROVAL";
                              toast(
                                isPendingApproval
                                  ? t("actionForm.applyPendingApproval", { id: res.approvalId || res.actionRid || "pending" })
                                  : t("explorer.actionSuccess"),
                                { tone: isPendingApproval ? "warning" : "success" },
                              );
                              if (!isPendingApproval) void fetchObjects();
                            }}
                          />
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

      <BulkImportWizardModal
        open={bulkImportOpen}
        onClose={() => setBulkImportOpen(false)}
        ontology={ontology}
        session={session}
        preferredObjectType={currentOT?.apiName}
        onImported={() => void fetchObjects()}
      />

      <GovernedExportModal
        open={governedExportOpen}
        onClose={() => setGovernedExportOpen(false)}
        session={session}
        objectType={activeSavedSet || nlObjectSet ? undefined : currentOT?.apiName}
        where={
          activeSavedSet || nlObjectSet
            ? undefined
            : buildWhereClause(pills, spatialQuery, geoField, currentOT?.properties ?? {}, nlExtraWhere)
        }
        objectSet={activeSavedSet ? undefined : (nlObjectSet ?? undefined)}
        savedObjectSetId={activeSavedSet?.objectSetId}
        targetLabel={
          activeSavedSet
            ? activeSavedSet.name
            : nlInterfaceType
              ? `@${nlInterfaceType}`
              : currentOT?.apiName
        }
      />

      {currentOT?.entityResolution?.enabled && (
        <EntityResolutionDrawer
          open={entityResOpen}
          onClose={() => setEntityResOpen(false)}
          session={session}
          objectType={currentOT}
          onChanged={() => void fetchObjects()}
        />
      )}
    </div>
  );
}
