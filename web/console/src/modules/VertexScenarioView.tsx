import {
  Background,
  Controls,
  MarkerType,
  MiniMap,
  Position,
  ReactFlow,
  ReactFlowProvider,
  useReactFlow,
  type Edge,
  type Node,
} from "@xyflow/react";
import {
  AlertTriangle,
  ArrowRight,
  CheckCircle2,
  Copy,
  GitBranch,
  GitCompare,
  GitMerge,
  Layers,
  Maximize2,
  Play,
  Plus,
  RefreshCw,
  RotateCcw,
  Send,
  Share2,
  Sparkles,
  Trash2,
  X,
} from "lucide-react";
import { useCallback, useEffect, useMemo, useState } from "react";
import { useTranslation } from "react-i18next";
import {
  ApiError,
  createScenario,
  forkScenario,
  getLinkedObjects,
  getObject,
  getScenarioDetail,
  listScenarios,
  searchObjects,
  transitionScenario,
  validateAction,
  type SessionConfig,
} from "../api";
import { ActionApprovalCenter } from "../components/ActionApprovalCenter";
import { ScenarioRebaseModal, ScenarioShareModal } from "../components/ScenarioCollabModals";
import { ScenarioCompareModal } from "../components/ScenarioCompareModal";
import { ScenarioComposeAndSweepDrawer } from "../components/ScenarioComposeAndSweepDrawer";
import { VertexGraphAnalyticsBar } from "../components/VertexGraphAnalyticsBar";
import {
  Badge,
  Button,
  Callout,
  EmptyState,
  FieldLabel,
  Input,
  Modal,
  SegmentedControl,
  Select,
  useToast,
  type BadgeTone,
} from "../design-system";
import { getCurrentLocale } from "../i18n";
import { resolveEnumLabel, resolveLabel, resolveOntologyName, translateApiError } from "../i18n/ontology";
import type { ActionParam, ApplyResult, CompiledOntology, GraphPropagateResult, ObjectView, PropagatedNodeImpact, ScenarioDetail, ScenarioMeta, ScenarioObjectOverlay } from "../types";
import { useRepeatableApply } from "../utils/repeatableApply";

interface VertexScenarioViewProps {
  ontology: CompiledOntology;
  session: SessionConfig;
  initialSeed?: ObjectView | null;
  onActivateScenario: (scenarioId: string) => void;
  onScenariosChanged?: (list: ScenarioMeta[]) => void;
  /** The action approval somebody followed a link to. */
  linkedApprovalId?: string;
  onLinkFollowed?: () => void;
  onApprovalsChanged?: () => void;
}

interface GraphEdgeData {
  id: string;
  source: string;
  target: string;
  label: string;
  isOverlay?: boolean;
}

function scenarioStatusTone(st?: string): BadgeTone {
  switch (st) {
    case "OPEN":
      return "blue";
    case "PENDING_APPROVAL":
    case "BRANCH_MERGED":
      return "amber";
    case "COMMITTED":
      return "green";
    case "SCHEMA_OUTDATED":
      return "red";
    default:
      return "neutral";
  }
}

function formatVal(v: unknown): string {
  if (v === null || v === undefined) return "—";
  if (typeof v === "object") {
    const o = v as Record<string, unknown>;
    if (typeof o.lat === "number" && typeof o.lon === "number") {
      return `${o.lat.toFixed(2)}°, ${o.lon.toFixed(2)}°`;
    }
    return JSON.stringify(v);
  }
  return String(v);
}

function enumOptionsForParam(param: ActionParam, ontology: CompiledOntology): string[] | undefined {
  if (param.constraints?.enum?.length) return param.constraints.enum;
  if (param.valueType && ontology.valueTypes?.[param.valueType]?.constraints?.enum?.length) {
    return ontology.valueTypes[param.valueType].constraints?.enum;
  }
  return undefined;
}

function hasDraftCode(obj: ObjectView): boolean {
  if (obj.pk.startsWith("SIM-")) return true;
  for (const v of Object.values(obj.properties ?? {})) {
    if (typeof v === "string" && v.startsWith("SIM-")) return true;
  }
  return false;
}

/**
 * Deterministic layered left-to-right graph layout so expanded instances & CoW sandbox objects never overlap.
 */
function computeObjectGraphLayout(
  nodeKeys: string[],
  edges: GraphEdgeData[],
  overlayMap: Map<string, ScenarioObjectOverlay>,
): Map<string, { x: number; y: number }> {
  const pos = new Map<string, { x: number; y: number }>();
  if (nodeKeys.length === 0) return pos;

  const keySet = new Set(nodeKeys);
  const outAdj = new Map<string, Set<string>>();
  const inAdj = new Map<string, Set<string>>();
  for (const k of nodeKeys) {
    outAdj.set(k, new Set());
    inAdj.set(k, new Set());
  }
  for (const e of edges) {
    if (!keySet.has(e.source) || !keySet.has(e.target) || e.source === e.target) continue;
    outAdj.get(e.source)!.add(e.target);
    inAdj.get(e.target)!.add(e.source);
  }

  const connected = nodeKeys.filter((k) => outAdj.get(k)!.size > 0 || inAdj.get(k)!.size > 0);
  const isolated = nodeKeys.filter((k) => outAdj.get(k)!.size === 0 && inAdj.get(k)!.size === 0);

  const layerOf = new Map<string, number>();
  const rem = new Set(connected);
  const inDeg = new Map<string, number>();
  for (const k of rem) inDeg.set(k, inAdj.get(k)!.size);

  while (rem.size > 0) {
    let batch = [...rem]
      .filter((k) => (inDeg.get(k) ?? 0) === 0)
      .sort((a, b) => Number(overlayMap.has(b)) - Number(overlayMap.has(a)) || a.localeCompare(b));
    if (batch.length === 0) {
      batch = [[...rem].sort((a, b) => outAdj.get(b)!.size - outAdj.get(a)!.size || a.localeCompare(b))[0]];
    }
    for (const k of batch) {
      rem.delete(k);
      let maxPred = -1;
      for (const p of inAdj.get(k)!) {
        const pl = layerOf.get(p);
        if (pl !== undefined && pl > maxPred) maxPred = pl;
      }
      layerOf.set(k, maxPred + 1);
      for (const nxt of outAdj.get(k)!) {
        if (rem.has(nxt)) inDeg.set(nxt, Math.max(0, (inDeg.get(nxt) ?? 0) - 1));
      }
    }
  }

  const rawLayers = new Map<number, string[]>();
  for (const k of connected) {
    const l = layerOf.get(k) ?? 0;
    if (!rawLayers.has(l)) rawLayers.set(l, []);
    rawLayers.get(l)!.push(k);
  }
  const layerKeys = [...rawLayers.keys()].sort((a, b) => a - b);
  const layers = layerKeys.map((l) => rawLayers.get(l)!);

  const visualLayers: string[][] = [];
  for (const arr of layers) {
    if (arr.length <= 5) {
      visualLayers.push(arr);
    } else {
      for (let i = 0; i < arr.length; i += 4) visualLayers.push(arr.slice(i, i + 4));
    }
  }

  const COL_STEP = 400;
  const ROW_STEP = 176;
  const maxRows = Math.max(1, ...visualLayers.map((l) => l.length));

  visualLayers.forEach((arr, colIdx) => {
    const totalH = (maxRows - 1) * ROW_STEP;
    const curH = (arr.length - 1) * ROW_STEP;
    const startY = 64 + (totalH - curH) / 2;
    arr.forEach((k, rowIdx) => {
      pos.set(k, { x: 48 + colIdx * COL_STEP, y: Math.round(startY + rowIdx * ROW_STEP) });
    });
  });

  if (isolated.length > 0) {
    const sortedIso = [...isolated].sort((a, b) => Number(overlayMap.has(b)) - Number(overlayMap.has(a)) || a.localeCompare(b));
    const baseY = visualLayers.length > 0 ? 64 + maxRows * ROW_STEP + 36 : 80;
    const perRow = Math.min(3, Math.max(2, sortedIso.length));
    sortedIso.forEach((k, i) => {
      const c = i % perRow;
      const r = Math.floor(i / perRow);
      pos.set(k, { x: 48 + c * 290, y: Math.round(baseY + r * 144) });
    });
  }

  return pos;
}

function AutoFitController({ triggerKey }: { triggerKey: string }) {
  const { fitView } = useReactFlow();
  useEffect(() => {
    const t = window.setTimeout(() => {
      void fitView({ padding: 0.2, duration: 260, maxZoom: 1.05 });
    }, 50);
    return () => window.clearTimeout(t);
  }, [triggerKey, fitView]);
  return null;
}

function CanvasFitBtn() {
  const { t } = useTranslation();
  const { fitView } = useReactFlow();
  return (
    <Button size="xs" icon={<Maximize2 size={11} />} onClick={() => void fitView({ padding: 0.2, duration: 240, maxZoom: 1.05 })}>
      {t("graph.btnAutoLayout")}
    </Button>
  );
}

function VertexScenarioInner({
  ontology,
  session,
  initialSeed,
  onActivateScenario,
  onScenariosChanged,
  linkedApprovalId = "",
  onLinkFollowed,
  onApprovalsChanged,
}: VertexScenarioViewProps) {
  const { t } = useTranslation();
  const locale = getCurrentLocale();
  const { toast } = useToast();

  const statusText = useCallback(
    (st?: string) => {
      if (!st) return t("graph.status_UNKNOWN");
      return t(`graph.status_${st}`, { defaultValue: st });
    },
    [t],
  );

  const physicalTypes = useMemo(() => {
    const all = Object.values(ontology.objectTypes ?? {}).filter((o) => !o.virtual);
    return [...all].sort((a, b) => {
      const aLog = a.apiName.endsWith("Log") ? 1 : 0;
      const bLog = b.apiName.endsWith("Log") ? 1 : 0;
      return aLog - bLog || a.apiName.localeCompare(b.apiName);
    });
  }, [ontology]);

  const actions = useMemo(() => Object.values(ontology.actionTypes ?? {}), [ontology]);

  // Scenarios
  const [scenarios, setScenarios] = useState<ScenarioMeta[]>([]);
  const [selectedScnId, setSelectedScnId] = useState<string>(session.scenarioId || "");
  const [detail, setDetail] = useState<ScenarioDetail | null>(null);
  const [baselineMap, setBaselineMap] = useState<Record<string, ObjectView | null>>({});
  const [createOpen, setCreateOpen] = useState(false);
  const [compareOpen, setCompareOpen] = useState(false);
  const [composeSweepOpen, setComposeSweepOpen] = useState(false);
  const [shareOpen, setShareOpen] = useState(false);
  const [rebaseOpen, setRebaseOpen] = useState(false);
  const [staleConflictBanner, setStaleConflictBanner] = useState(false);
  const [propagationMap, setPropagationMap] = useState<Map<string, PropagatedNodeImpact>>(() => new Map());
  const [newScnName, setNewScnName] = useState("");
  const [newScnDesc, setNewScnDesc] = useState("");
  const [versionMismatch, setVersionMismatch] = useState<{ msg: string } | null>(null);
  const [promotedCodes, setPromotedCodes] = useState<Record<string, string> | null>(null);
  const [rightTab, setRightTab] = useState<"diff" | "simulate" | "list" | "approvals">(linkedApprovalId ? "approvals" : "diff");
  const [shownApprovalId, setShownApprovalId] = useState(linkedApprovalId);
  useEffect(() => {
    if (!linkedApprovalId) return;
    setShownApprovalId(linkedApprovalId);
    setRightTab("approvals");
    onLinkFollowed?.();
  }, [linkedApprovalId, onLinkFollowed]);

  // Interactive Object Graph state
  const [seedType, setSeedType] = useState<string>(initialSeed?.type || physicalTypes[0]?.apiName || "");
  const [seedCandidates, setSeedCandidates] = useState<ObjectView[]>([]);
  const [graphObjects, setGraphObjects] = useState<Record<string, ObjectView>>({});
  const [graphEdges, setGraphEdges] = useState<GraphEdgeData[]>([]);
  const [selectedNodeKey, setSelectedNodeKey] = useState<string>("");
  const [expanding, setExpanding] = useState(false);
  const [highlightDiffOnly, setHighlightDiffOnly] = useState(false);
  const [showAllEdgeLabels, setShowAllEdgeLabels] = useState(false);
  const [fitVersion, setFitVersion] = useState(0);

  // Action Simulator Form
  const [selectedAction, setSelectedAction] = useState<string>(actions[0]?.apiName ?? "");
  const [paramValues, setParamValues] = useState<Record<string, string>>({});
  const submitAction = useRepeatableApply();
  const [actionResult, setActionResult] = useState<ApplyResult | null>(null);
  const [actionErr, setActionErr] = useState("");
  const [submitting, setSubmitting] = useState(false);

  useEffect(() => {
    setSeedType(initialSeed?.type || physicalTypes[0]?.apiName || "");
    if (!ontology.actionTypes[selectedAction] && actions.length > 0) {
      setSelectedAction(actions[0].apiName);
      setParamValues({});
    }
  }, [ontology.apiName, ontology.actionTypes, physicalTypes, initialSeed, actions, selectedAction]);

  const loadScenarios = useCallback(async () => {
    try {
      const list = await listScenarios(session);
      setScenarios(list);
      onScenariosChanged?.(list);
      if (!selectedScnId && list.length > 0) {
        const preferred = list.find((s) => s.status === "PENDING_APPROVAL" || s.status === "OPEN");
        if (preferred) {
          setSelectedScnId(preferred.scenarioId);
        }
      }
    } catch {
      setScenarios([]);
    }
  }, [session, onScenariosChanged, selectedScnId]);

  useEffect(() => {
    void loadScenarios();
  }, [ontology.apiName, session.token]);

  useEffect(() => {
    if (session.scenarioId && session.scenarioId !== selectedScnId) {
      setSelectedScnId(session.scenarioId);
    }
  }, [session.scenarioId, selectedScnId]);

  const expandFromObjects = useCallback(
    async (seeds: ObjectView[], scenarioOverride?: string) => {
      if (seeds.length === 0) return;
      setExpanding(true);
      try {
        const effectiveSession = scenarioOverride !== undefined ? { ...session, scenarioId: scenarioOverride } : session;
        const addedObjs: Record<string, ObjectView> = {};
        const addedEdges: GraphEdgeData[] = [];

        for (const seed of seeds) {
          addedObjs[`${seed.type}:${seed.pk}`] = seed;
        }

        await Promise.all(
          seeds.slice(0, 6).map(async (seed) => {
            if (seed.type.endsWith("Log")) return;
            const key = `${seed.type}:${seed.pk}`;
            const relLinks = Object.values(ontology.linkTypes ?? {}).filter(
              (l) => l.from.objectType === seed.type || l.to.objectType === seed.type,
            );
            for (const lt of relLinks) {
              const targetType = lt.from.objectType === seed.type ? lt.to.objectType : lt.from.objectType;
              if (targetType.endsWith("Log")) continue;
              const linkSlug = (lt.from.objectType === seed.type ? lt.from.apiName : lt.to.apiName) || lt.apiName;
              try {
                const page = await getLinkedObjects(effectiveSession, seed.type, seed.pk, linkSlug, 5);
                for (const target of page.data ?? []) {
                  const tKey = `${target.type}:${target.pk}`;
                  addedObjs[tKey] = target;
                  const isForward = lt.from.objectType === seed.type;
                  const src = isForward ? key : tKey;
                  const dst = isForward ? tKey : key;
                  addedEdges.push({
                    id: `${src}->${lt.apiName}->${dst}`,
                    source: src,
                    target: dst,
                    label: resolveLabel(lt, locale, lt.from.apiName || lt.apiName),
                  });
                }
              } catch {
                // ignore unavailable links on synthetic objects
              }
            }
          }),
        );

        setGraphObjects((prev) => ({ ...prev, ...addedObjs }));
        setGraphEdges((prev) => {
          const map = new Map<string, GraphEdgeData>();
          for (const e of prev) map.set(e.id, e);
          for (const e of addedEdges) {
            if (!map.has(e.id)) map.set(e.id, e);
          }
          return [...map.values()];
        });
        setFitVersion((v) => v + 1);
      } finally {
        setExpanding(false);
      }
    },
    [ontology, session, locale],
  );

  const projectScenarioToGraph = useCallback(
    async (d: ScenarioDetail, base: Record<string, ObjectView | null>) => {
      const overlayObjs: ObjectView[] = [];
      const liveOverlayObjs: ObjectView[] = [];
      const deletedOverlayObjs: ObjectView[] = [];
      for (const ov of d.objects ?? []) {
        if (ov.objectType.endsWith("Log")) continue;
        const key = `${ov.objectType}:${ov.objectPk}`;
        const baseObj = base[key];
        const mergedProps: Record<string, unknown> = {
          ...(baseObj?.properties ?? {}),
          ...(ov.fullProps ?? {}),
          ...(ov.propsDelta ?? {}),
        };
        const view: ObjectView = {
          type: ov.objectType,
          pk: ov.objectPk,
          rid: baseObj?.rid || `scenario:${ov.objectType}:${ov.objectPk}`,
          version: ov.simVersion || (baseObj?.version ?? 1),
          properties: mergedProps,
        };
        overlayObjs.push(view);
        if (ov.op === "DELETE") {
          deletedOverlayObjs.push(view);
        } else {
          liveOverlayObjs.push(view);
        }
      }

      if (overlayObjs.length === 0) return;

      const overlayEdges: GraphEdgeData[] = [];
      for (const lk of d.links ?? []) {
        const lt = ontology.linkTypes[lk.linkType];
        if (!lt) continue;
        const src = `${lt.from.objectType}:${lk.fromPk}`;
        const dst = `${lt.to.objectType}:${lk.toPk}`;
        overlayEdges.push({
          id: `overlay:${src}->${lk.linkType}->${dst}`,
          source: src,
          target: dst,
          label: `${lk.op} · ${resolveLabel(lt, locale, lt.from.apiName || lk.linkType)}`,
          isOverlay: true,
        });
      }

      const initMap: Record<string, ObjectView> = {};
      for (const o of overlayObjs) initMap[`${o.type}:${o.pk}`] = o;
      setGraphObjects(initMap);
      setGraphEdges(overlayEdges);
      setSelectedNodeKey(`${overlayObjs[0].type}:${overlayObjs[0].pk}`);
      if (liveOverlayObjs.length > 0) {
        await expandFromObjects(liveOverlayObjs, d.scenarioId);
      }
      if (deletedOverlayObjs.length > 0) {
        await expandFromObjects(deletedOverlayObjs, "");
      }
    },
    [ontology, expandFromObjects, locale],
  );

  const loadScenarioDetail = useCallback(
    async (scnId: string) => {
      if (!scnId) {
        setDetail(null);
        setBaselineMap({});
        return;
      }
      setVersionMismatch(null);
      try {
        const d = await getScenarioDetail(session, scnId);
        setDetail(d);

        const base: Record<string, ObjectView | null> = {};
        await Promise.all(
          (d.objects ?? []).slice(0, 12).map(async (ov) => {
            const key = `${ov.objectType}:${ov.objectPk}`;
            if (ov.op === "CREATE") {
              base[key] = null;
              return;
            }
            try {
              base[key] = await getObject({ ...session, scenarioId: "" }, ov.objectType, ov.objectPk, false);
            } catch {
              base[key] = null;
            }
          }),
        );
        setBaselineMap(base);

        if (!initialSeed && (d.objects ?? []).length > 0) {
          void projectScenarioToGraph(d, base);
        }
      } catch (e) {
        if (e instanceof ApiError && e.errorCode === "SCENARIO_VERSION_CHANGED") {
          setVersionMismatch({ msg: translateApiError(e, t) });
        }
        setDetail(null);
      }
    },
    [session, initialSeed, projectScenarioToGraph, t],
  );

  useEffect(() => {
    if (selectedScnId) {
      void loadScenarioDetail(selectedScnId);
    } else {
      setDetail(null);
      setBaselineMap({});
      setVersionMismatch(null);
      setPropagationMap(new Map());
    }
  }, [selectedScnId, loadScenarioDetail]);

  useEffect(() => {
    if (initialSeed) {
      setGraphObjects({ [`${initialSeed.type}:${initialSeed.pk}`]: initialSeed });
      setGraphEdges([]);
      setSelectedNodeKey(`${initialSeed.type}:${initialSeed.pk}`);
      void expandFromObjects([initialSeed]);
    }
  }, [initialSeed, expandFromObjects]);

  useEffect(() => {
    const tType = seedType || physicalTypes[0]?.apiName;
    if (!tType) return;
    void (async () => {
      try {
        const page = await searchObjects(session, tType, { pageSize: 12 });
        const list = page.data ?? [];
        setSeedCandidates(list);
        if (Object.keys(graphObjects).length === 0 && list.length > 0 && !initialSeed && !selectedScnId) {
          setSelectedNodeKey(`${list[0].type}:${list[0].pk}`);
          void expandFromObjects([list[0]]);
        }
      } catch {
        setSeedCandidates([]);
      }
    })();
  }, [seedType, ontology.apiName, session.token]);

  const overlayMap = useMemo(() => {
    const m = new Map<string, ScenarioObjectOverlay>();
    for (const ov of detail?.objects ?? []) {
      m.set(`${ov.objectType}:${ov.objectPk}`, ov);
    }
    return m;
  }, [detail]);

  const visibleEntries = useMemo(() => {
    const all = Object.entries(graphObjects);
    if (!highlightDiffOnly || overlayMap.size === 0) return all;
    return all.filter(([k]) => overlayMap.has(k) || k === selectedNodeKey);
  }, [graphObjects, highlightDiffOnly, overlayMap, selectedNodeKey]);

  const { rfNodes, rfEdges } = useMemo(() => {
    const visibleKeys = visibleEntries.map(([k]) => k);
    const visibleSet = new Set(visibleKeys);
    const visibleEdges = graphEdges.filter((e) => visibleSet.has(e.source) && visibleSet.has(e.target));
    const positions = computeObjectGraphLayout(visibleKeys, visibleEdges, overlayMap);

    const nodes: Node[] = visibleEntries.map(([key, obj]) => {
      const ov = overlayMap.get(key);
      const propImpact = propagationMap.get(key);
      const isSelected = key === selectedNodeKey;
      const ot = ontology.objectTypes[obj.type];
      const otLabel = resolveLabel(ot, locale, obj.type);
      const titleProp = ot?.titleProperty;
      const title = String((titleProp && obj.properties[titleProp]) || obj.pk);
      const stRaw = obj.properties.status ? String(obj.properties.status) : "";
      const stLabel = stRaw ? resolveEnumLabel(stRaw, ot?.properties.status, ontology, locale).label : "";
      const baseObj = baselineMap[key];
      const isDraft = hasDraftCode(obj);

      const deltaLines: string[] = [];
      if (propImpact?.delta) {
        for (const [dk, dv] of Object.entries(propImpact.delta).slice(0, 2)) {
          const propLabel = resolveLabel(ot?.properties[dk], locale, dk);
          deltaLines.push(`Δ ${propLabel}: ${formatVal(propImpact.before?.[dk])} → ${formatVal(dv)}`);
        }
      } else if (ov?.propsDelta) {
        for (const [dk, dv] of Object.entries(ov.propsDelta).slice(0, 2)) {
          const propLabel = resolveLabel(ot?.properties[dk], locale, dk);
          const dvRes = resolveEnumLabel(dv, ot?.properties[dk], ontology, locale);
          const dvText = dvRes.isLocalized ? dvRes.label : formatVal(dv);
          if (ov.op === "CREATE") {
            deltaLines.push(`+ ${propLabel}: ${dvText}`);
          } else {
            const bvRes = resolveEnumLabel(baseObj?.properties?.[dk], ot?.properties[dk], ontology, locale);
            const bvText = bvRes.isLocalized ? bvRes.label : formatVal(baseObj?.properties?.[dk]);
            deltaLines.push(`${propLabel}: ${bvText} → ${dvText}`);
          }
        }
      }

      const borderTopColor = propImpact
        ? "var(--danger)"
        : ov?.op === "CREATE"
          ? "var(--success)"
          : ov?.op === "DELETE"
            ? "var(--danger)"
            : ov
              ? "var(--warning)"
              : isSelected
                ? "var(--accent)"
                : "var(--border-strong)";

      return {
        id: key,
        position: positions.get(key) ?? { x: 48, y: 48 },
        sourcePosition: Position.Right,
        targetPosition: Position.Left,
        data: {
          label: (
            <div className="text-left select-none" onClick={() => setSelectedNodeKey(key)}>
              <div className="flex items-center justify-between gap-1.5 mb-0.5">
                <strong className="font-mono-num text-[12px] truncate" style={{ color: "var(--text-primary)" }}>
                  {obj.pk}
                </strong>
                {ov ? (
                  <span
                    className="rounded-full px-1.5 py-0 text-[10px] font-semibold shrink-0"
                    style={
                      ov.op === "CREATE"
                        ? { background: "var(--success-soft)", color: "var(--success-text)" }
                        : ov.op === "DELETE"
                          ? { background: "var(--danger-soft)", color: "var(--danger-text)" }
                          : { background: "var(--warning-soft)", color: "var(--warning-text)" }
                    }
                  >
                    {ov.op === "CREATE" ? t("graph.legendCreate") : ov.op === "DELETE" ? t("graph.legendDelete") : t("graph.legendModify")}
                  </span>
                ) : stLabel ? (
                  <span
                    className="rounded-full px-1.5 py-0 text-[10px] shrink-0"
                    style={{ background: "var(--accent-soft)", color: "var(--accent-text)" }}
                    title={stRaw}
                  >
                    {stLabel}
                  </span>
                ) : null}
              </div>

              <div className="text-[12px] font-semibold truncate" style={{ color: "var(--text-primary)" }}>
                {title !== obj.pk ? title : otLabel}
              </div>

              <div className="flex items-center justify-between gap-1.5 text-[10.5px] mt-0.5" style={{ color: "var(--text-muted)" }}>
                <span className="truncate" title={obj.type}>
                  {otLabel} · v{obj.version}
                </span>
                {isDraft && (
                  <span
                    className="rounded px-1 py-0 text-[9.5px] font-semibold shrink-0"
                    style={{ background: "var(--warning-soft)", color: "var(--warning-text)" }}
                  >
                    {t("graph.draftBadge")}
                  </span>
                )}
              </div>

              {deltaLines.length > 0 && (
                <div
                  className="mt-1.5 pt-1.5 text-[10.5px] flex flex-col gap-0.5"
                  style={{
                    borderTop: "1px dashed var(--border-subtle)",
                    color: ov?.op === "CREATE" ? "var(--success-text)" : "var(--warning-text)",
                  }}
                >
                  {deltaLines.map((line, i) => (
                    <div key={i} className="truncate">
                      {line}
                    </div>
                  ))}
                </div>
              )}
            </div>
          ),
        },
        style: {
          width: 242,
          background: "var(--bg-surface)",
          color: "var(--text-primary)",
          border: isSelected
            ? "1.5px solid var(--accent)"
            : ov
              ? `1.5px solid ${borderTopColor}`
              : "1px solid var(--border-subtle)",
          borderTop: `3px solid ${borderTopColor}`,
          borderRadius: 10,
          boxShadow: isSelected
            ? "0 0 0 3px var(--accent-soft), var(--shadow-sm)"
            : ov
              ? `0 0 0 3px ${ov.op === "CREATE" ? "var(--success-soft)" : "var(--warning-soft)"}, var(--shadow-xs)`
              : "var(--shadow-xs)",
          padding: "8px 11px",
          cursor: "pointer",
        },
      };
    });

    const edges: Edge[] = visibleEdges.map((e) => {
      const touched = Boolean(e.isOverlay) || overlayMap.has(e.source) || overlayMap.has(e.target);
      const focused = Boolean(selectedNodeKey) && (e.source === selectedNodeKey || e.target === selectedNodeKey);
      const shouldShowLabel = showAllEdgeLabels || Boolean(e.isOverlay) || focused || visibleEdges.length <= 6;
      const strokeColor = e.isOverlay
        ? "var(--warning)"
        : focused
          ? touched
            ? "var(--warning)"
            : "var(--accent)"
          : touched
            ? "var(--warning)"
            : "var(--border-strong)";

      return {
        id: e.id,
        source: e.source,
        target: e.target,
        type: "smoothstep",
        label: shouldShowLabel ? e.label : undefined,
        animated: Boolean(e.isOverlay || focused),
        zIndex: focused || e.isOverlay ? 10 : 1,
        style: {
          stroke: strokeColor,
          strokeWidth: focused || e.isOverlay ? 2.1 : 1.3,
          opacity: selectedNodeKey && !focused && !e.isOverlay && visibleEdges.length > 6 ? 0.34 : 0.92,
        },
        labelStyle: {
          fill: touched ? "var(--warning-text)" : focused ? "var(--accent-text)" : "var(--text-secondary)",
          fontSize: 10.5,
          fontWeight: focused || touched ? 600 : 500,
        },
        labelBgStyle: {
          fill: touched ? "var(--warning-soft)" : "var(--bg-surface)",
          fillOpacity: 0.96,
          stroke: touched ? "var(--warning-border)" : "var(--border-subtle)",
          strokeWidth: 1,
        },
        labelBgPadding: [6, 3] as [number, number],
        labelBgBorderRadius: 6,
        markerEnd: { type: MarkerType.ArrowClosed, width: 15, height: 15, color: strokeColor },
      };
    });

    return { rfNodes: nodes, rfEdges: edges };
  }, [visibleEntries, graphEdges, overlayMap, propagationMap, selectedNodeKey, ontology, baselineMap, showAllEdgeLabels, locale, t]);

  const handleCreateScenario = async () => {
    if (!newScnName.trim()) return;
    try {
      const created = await createScenario(session, newScnName.trim(), newScnDesc.trim());
      toast(t("graph.toastCreated"), { tone: "success", detail: created.scenarioId });
      setCreateOpen(false);
      setNewScnName("");
      setNewScnDesc("");
      setSelectedScnId(created.scenarioId);
      onActivateScenario(created.scenarioId);
      void loadScenarios();
    } catch (e) {
      toast(t("graph.toastCreateFailed"), { tone: "danger", detail: translateApiError(e, t) });
    }
  };

  const handleTransition = async (op: "propose" | "commit" | "discard" | "upgrade") => {
    if (!selectedScnId) return;
    try {
      const res = await transitionScenario(session, selectedScnId, op);
      const labelMap = {
        propose: t("graph.toastProposed"),
        commit: t("graph.toastCommitted"),
        discard: t("graph.toastDiscarded"),
        upgrade: t("graph.toastUpgraded"),
      };
      // Inspect Q7 CoW SIM- -> Formal Code promotion mapping from CommitScenarioResult
      const commitRes = (res as { commit?: ApplyResult })?.commit;
      const promoted = commitRes?.promotedCodes;
      if (commitRes?.status === "PENDING_APPROVAL") {
        toast(t("graph.toastAwaitingApproval"), { tone: "warning", detail: commitRes.approvalId });
      } else if (op === "commit" && promoted && Object.keys(promoted).length > 0) {
        setPromotedCodes(promoted);
        const summary = Object.entries(promoted)
          .map(([draft, formal]) => `${draft} → ${formal}`)
          .join(", ");
        toast(labelMap[op], { tone: "success", detail: summary });
      } else {
        toast(labelMap[op], { tone: op === "discard" ? "warning" : "success" });
      }
      if (op === "commit" || op === "discard") onActivateScenario("");
      setStaleConflictBanner(false);
      void loadScenarios();
      void loadScenarioDetail(selectedScnId);
    } catch (e) {
      if (e instanceof ApiError && e.errorCode === "SCENARIO_VERSION_CHANGED") {
        setVersionMismatch({ msg: translateApiError(e, t) });
      }
      if (e instanceof ApiError && e.errorCode === "STALE_OBJECT") {
        setStaleConflictBanner(true);
      }
      toast(t("graph.toastTransitionFailed"), { tone: "danger", detail: translateApiError(e, t) });
    }
  };

  const handleForkScenario = async () => {
    if (!selectedScnId) return;
    try {
      const forked = await forkScenario(session, selectedScnId, {});
      toast(t("scenarioCollab.toastForked"), { tone: "success", detail: forked.name });
      setSelectedScnId(forked.scenarioId);
      onActivateScenario(forked.scenarioId);
      void loadScenarios();
      void loadScenarioDetail(forked.scenarioId);
    } catch (e) {
      toast(t("graph.toastTransitionFailed"), { tone: "danger", detail: translateApiError(e, t) });
    }
  };

  const handleSimulateAction = async (mode: "validate" | "apply") => {
    if (!selectedAction) return;
    const act = ontology.actionTypes[selectedAction];
    if (!act) return;
    setSubmitting(true);
    setActionErr("");
    setActionResult(null);
    try {
      const payload: Record<string, unknown> = {};
      for (const [k, p] of Object.entries(act.parameters ?? {})) {
        const raw = paramValues[k];
        if (raw === undefined || raw === "") continue;
        const isPrim = p.type.kind === "primitive" || p.type.kind === "scalar";
        if (isPrim && (p.type.base === "integer" || p.type.base === "long")) {
          payload[k] = parseInt(raw, 10);
        } else if (isPrim && (p.type.base === "double" || p.type.base === "decimal")) {
          payload[k] = parseFloat(raw);
        } else if (isPrim && p.type.base === "boolean") {
          payload[k] = raw === "true";
        } else {
          payload[k] = raw;
        }
      }
      const res =
        mode === "validate"
          ? await validateAction({ ...session, scenarioId: selectedScnId }, selectedAction, payload)
          : await submitAction(session, selectedAction, payload, { scenarioId: selectedScnId });
      setActionResult(res);
      if (mode === "apply" && selectedScnId) {
        const created = (res.edits?.created ?? []).map((c) => c.pk).join(", ");
        toast(t("graph.simToastApplied"), {
          tone: "success",
          detail: created ? `${resolveLabel(act, locale, selectedAction)} → ${created}` : `${resolveLabel(act, locale, selectedAction)} → ${res.status}`,
        });
        void loadScenarioDetail(selectedScnId);
      }
    } catch (e) {
      setActionErr(translateApiError(e, t));
    } finally {
      setSubmitting(false);
    }
  };

  const currentScn = scenarios.find((s) => s.scenarioId === selectedScnId) ?? detail;
  const isActiveOverlay = Boolean(selectedScnId && (session.scenarioId === selectedScnId || detail));
  const selectedObj = selectedNodeKey ? graphObjects[selectedNodeKey] : null;
  const fitTrigger = `${ontology.apiName}:${selectedScnId}:${highlightDiffOnly}:${fitVersion}:${rfNodes.length}`;
  const ontDisplayName = resolveOntologyName(ontology.apiName, ontology.displayName, ontology.i18n, locale);

  return (
    <div className="flex flex-1 flex-col min-h-0 overflow-hidden">
      {/* ====================================================================
          TOP CoW SCENARIO CONTEXT BANNER
          ==================================================================== */}
      <div
        className="px-5 py-2.5 flex items-center justify-between gap-3 flex-wrap shrink-0"
        style={{
          background: isActiveOverlay ? "var(--warning-soft)" : "var(--bg-surface)",
          borderBottom: `1px solid ${isActiveOverlay ? "var(--warning-border)" : "var(--border-subtle)"}`,
        }}
      >
        <div className="flex items-center gap-2.5 flex-wrap">
          <span className={`pulse-dot ${isActiveOverlay ? "pulse-dot-amber" : ""}`} />
          <strong className="text-[13px]" style={{ color: isActiveOverlay ? "var(--warning-text)" : "var(--text-primary)" }}>
            {isActiveOverlay ? t("graph.titleIsolated") : t("graph.titleBaseline")}
          </strong>

          <Select
            aria-label={t("graph.selectScenarioAria")}
            value={selectedScnId}
            onChange={(e) => {
              const id = e.target.value;
              setSelectedScnId(id);
              onActivateScenario(id);
            }}
            className="h-7 text-[12px] min-w-[220px]"
          >
            <option value="">{t("graph.baselineOnly")}</option>
            {scenarios.map((s) => (
              <option key={s.scenarioId} value={s.scenarioId}>
                {s.name} ({statusText(s.status)})
              </option>
            ))}
          </Select>

          {currentScn && (
            <>
              <Badge tone={scenarioStatusTone(currentScn.status)}>
                {statusText(currentScn.status)}
              </Badge>
              {currentScn.branchName && currentScn.branchName !== "main" && (
                <Badge tone="blue" mono>
                  {currentScn.branchName}
                </Badge>
              )}
              {currentScn.parentScenarioId && (
                <Badge tone="neutral" mono>
                  {t("scenarioCollab.forkedFrom", { parent: currentScn.parentScenarioId.slice(-8) })}
                </Badge>
              )}
              {detail?.callerRole && (
                <Badge tone={detail.callerRole === "OWNER" ? "blue" : detail.callerRole === "CONTRIBUTOR" ? "amber" : "neutral"}>
                  {detail.callerRole === "OWNER"
                    ? t("scenarioCollab.roleOwner")
                    : detail.callerRole === "CONTRIBUTOR"
                      ? t("scenarioCollab.roleContributor")
                      : t("scenarioCollab.roleViewer")}
                </Badge>
              )}
              <span className="text-[12px]" style={{ color: "var(--text-secondary)" }}>
                {t("graph.metaSummary", {
                  version: currentScn.baseOntologyVersion,
                  objects: detail?.objects?.length ?? 0,
                  steps: detail?.steps?.length ?? 0,
                })}
              </span>
            </>
          )}
        </div>

        <div className="flex items-center gap-1.5 flex-wrap">
          <Button size="xs" icon={<Plus size={11} />} onClick={() => setCreateOpen(true)}>
            {t("graph.btnNewScenario")}
          </Button>
          <Button
            size="xs"
            icon={<GitCompare size={11} />}
            disabled={scenarios.length === 0}
            onClick={() => setCompareOpen(true)}
            data-testid="vertex-compare-scenarios-btn"
          >
            {locale === "en-US" ? "Compare Scenarios" : "多沙箱对比"}
          </Button>
          <Button
            size="xs"
            icon={<Layers size={11} />}
            onClick={() => setComposeSweepOpen(true)}
            data-testid="vertex-compose-sweep-btn"
          >
            {t("scenarioComposeSweep.toolbarBtn")}
          </Button>
          {currentScn && (
            <>
              <Button
                size="xs"
                icon={<Share2 size={11} />}
                onClick={() => setShareOpen(true)}
                data-testid="vertex-share-scenario-btn"
              >
                {t("scenarioCollab.btnShare")}
              </Button>
              <Button
                size="xs"
                icon={<Copy size={11} />}
                onClick={() => void handleForkScenario()}
                data-testid="vertex-fork-scenario-btn"
              >
                {t("scenarioCollab.btnFork")}
              </Button>
            </>
          )}
          {currentScn?.status === "OPEN" && (
            <Button size="xs" variant="warning" icon={<Send size={11} />} onClick={() => void handleTransition("propose")}>
              {t("graph.btnPropose")}
            </Button>
          )}
          {(currentScn?.status === "OPEN" || currentScn?.status === "PENDING_APPROVAL") && (
            <>
              <Button
                size="xs"
                icon={<GitMerge size={11} />}
                onClick={() => setRebaseOpen(true)}
                data-testid="vertex-rebase-scenario-btn"
              >
                {t("scenarioCollab.btnRebase")}
              </Button>
              <Button size="xs" variant="success" icon={<CheckCircle2 size={11} />} onClick={() => void handleTransition("commit")}>
                {t("graph.btnCommit")}
              </Button>
              <Button size="xs" variant="danger" icon={<Trash2 size={11} />} onClick={() => void handleTransition("discard")}>
                {t("graph.btnDiscard")}
              </Button>
            </>
          )}
        </div>
      </div>

      {staleConflictBanner && currentScn && (
        <div className="px-5 pt-2 shrink-0">
          <Callout tone="warning">
            <div className="flex items-center justify-between gap-3 flex-wrap">
              <span className="text-[12px]">{t("scenarioCollab.staleBanner")}</span>
              <Button size="xs" variant="primary" icon={<GitMerge size={11} />} onClick={() => setRebaseOpen(true)}>
                {t("scenarioCollab.btnRebase")}
              </Button>
            </div>
          </Callout>
        </div>
      )}

      {/* Deep Graph Analytics Toolbar (Shortest Path, Timeline Playback, Persisted Views) */}
      <VertexGraphAnalyticsBar
        ontology={ontology}
        session={{ ...session, scenarioId: selectedScnId }}
        graphObjects={graphObjects}
        graphEdges={graphEdges}
        onLoadPathToCanvas={(res) => {
          setGraphObjects((prev) => {
            const next = { ...prev };
            for (const n of res.path) {
              const key = `${n.objectType}:${n.pk}`;
              next[key] = {
                type: n.objectType,
                pk: n.pk,
                rid: prev[key]?.rid || `path:${key}`,
                version: prev[key]?.version || 1,
                properties: n.properties ?? prev[key]?.properties ?? {},
                __redacted: n.__redacted,
                markings: n.markings,
              };
            }
            return next;
          });
          setGraphEdges((prev) => {
            const seen = new Set(prev.map((e) => e.id));
            const added = [...prev];
            for (const e of res.edges) {
              const id = `${e.fromObjectType}:${e.fromPk}--${e.navName}-->${e.toObjectType}:${e.toPk}`;
              if (!seen.has(id)) {
                seen.add(id);
                added.push({
                  id,
                  source: `${e.fromObjectType}:${e.fromPk}`,
                  target: `${e.toObjectType}:${e.toPk}`,
                  label: e.navName,
                });
              }
            }
            return added;
          });
          if (res.path[0]) {
            setSelectedNodeKey(`${res.path[0].objectType}:${res.path[0].pk}`);
          }
          setFitVersion((v) => v + 1);
        }}
        onRestoreGraphView={(view) => {
          const rawNodes = Array.isArray(view.state?.nodes) ? (view.state.nodes as Array<{ objectType?: string; pk?: string }>) : [];
          const rawEdges = Array.isArray(view.state?.edges) ? (view.state.edges as GraphEdgeData[]) : [];
          void (async () => {
            const loaded: Record<string, ObjectView> = {};
            for (const n of rawNodes) {
              if (!n.objectType || !n.pk) continue;
              try {
                const obj = await getObject({ ...session, scenarioId: selectedScnId }, n.objectType, n.pk);
                loaded[`${obj.type}:${obj.pk}`] = obj;
              } catch {
                // Skip nodes hidden from the current viewer under real-time permissions.
              }
            }
            setGraphObjects(loaded);
            setGraphEdges(rawEdges.filter((e) => loaded[e.source] && loaded[e.target]));
            setFitVersion((v) => v + 1);
          })();
        }}
        onPropagationResult={(res: GraphPropagateResult) => {
          const nextMap = new Map<string, PropagatedNodeImpact>();
          for (const n of res.affectedNodes) {
            nextMap.set(`${n.objectType}:${n.pk}`, n);
          }
          setPropagationMap(nextMap);
          setGraphObjects((prev) => {
            const next = { ...prev };
            for (const n of res.affectedNodes) {
              const key = `${n.objectType}:${n.pk}`;
              next[key] = {
                type: n.objectType,
                pk: n.pk,
                rid: prev[key]?.rid || `prop:${key}`,
                version: prev[key]?.version || 1,
                properties: { ...(prev[key]?.properties ?? {}), ...n.after },
                __redacted: n.__redacted,
              };
            }
            return next;
          });
          if (res.appliedToScenario && selectedScnId) {
            void loadScenarioDetail(selectedScnId);
          }
          setFitVersion((v) => v + 1);
        }}
      />

      {/* Q7 SIM- -> Formal Code Promotion Callout */}
      {promotedCodes && Object.keys(promotedCodes).length > 0 && (
        <div className="px-5 pt-3 shrink-0">
          <Callout
            tone="success"
            title={t("graph.promotedBanner", { count: Object.keys(promotedCodes).length })}
            action={
              <Button size="xs" icon={<X size={11} />} onClick={() => setPromotedCodes(null)}>
                {t("common.close")}
              </Button>
            }
          >
            <div className="flex flex-wrap gap-2 mt-1">
              {Object.entries(promotedCodes).map(([draft, formal]) => (
                <span
                  key={draft}
                  className="inline-flex items-center gap-1.5 rounded-md border px-2 py-0.5 font-mono-num text-[11.5px]"
                  style={{ background: "var(--bg-surface)", borderColor: "var(--success-border)" }}
                >
                  <span className="opacity-70">{draft}</span>
                  <ArrowRight size={11} />
                  <strong style={{ color: "var(--success-text)" }}>{formal}</strong>
                </span>
              ))}
            </div>
          </Callout>
        </div>
      )}

      {versionMismatch && (
        <div className="px-5 pt-3 shrink-0">
          <Callout
            tone="warning"
            title={t("graph.versionChangedTitle")}
            action={
              <Button size="xs" variant="warning" onClick={() => void handleTransition("upgrade")}>
                {t("graph.btnUpgrade", { version: ontology.version })}
              </Button>
            }
          >
            {versionMismatch.msg} — {t("graph.versionChangedHint")}
          </Callout>
        </div>
      )}

      {/* ====================================================================
          MAIN SPLIT: Layered Object Graph Canvas + Right 376px Diff Inspector
          ==================================================================== */}
      <div className="flex flex-1 min-h-0 overflow-hidden">
        {/* Interactive Layered Graph Canvas */}
        <div className="flex-1 min-w-0 relative dot-grid-canvas">
          {/* Floating Clean Canvas Toolbar */}
          <div className="absolute top-3 left-3 right-3 z-10 flex items-center justify-between gap-2 flex-wrap pointer-events-none">
            <div
              className="pointer-events-auto flex items-center gap-1.5 flex-wrap rounded-[10px] border px-2.5 py-1.5"
              style={{ background: "var(--bg-surface)", borderColor: "var(--border-subtle)", boxShadow: "var(--shadow-sm)" }}
            >
              <Select value={seedType} onChange={(e) => setSeedType(e.target.value)} className="h-7 text-[12px]">
                {physicalTypes.map((ot) => (
                  <option key={ot.apiName} value={ot.apiName}>
                    {resolveLabel(ot, locale, ot.apiName)}
                  </option>
                ))}
              </Select>
              <Select
                value=""
                onChange={(e) => {
                  const found = seedCandidates.find((c) => c.pk === e.target.value);
                  if (found) {
                    setSelectedNodeKey(`${found.type}:${found.pk}`);
                    void expandFromObjects([found]);
                  }
                }}
                className="h-7 text-[12px] max-w-[175px]"
              >
                <option value="">{t("graph.addNodePlaceholder")}</option>
                {seedCandidates.map((c) => (
                  <option key={c.pk} value={c.pk}>
                    {c.pk}
                  </option>
                ))}
              </Select>

              {selectedObj && (
                <Button
                  size="xs"
                  variant="primary"
                  loading={expanding}
                  icon={<GitBranch size={11} />}
                  onClick={() => void expandFromObjects([selectedObj])}
                >
                  {t("graph.btnExpand1Hop")}
                </Button>
              )}

              {overlayMap.size > 0 && (
                <Button
                  size="xs"
                  variant={highlightDiffOnly ? "warning" : "default"}
                  icon={<Sparkles size={11} />}
                  onClick={() => setHighlightDiffOnly((v) => !v)}
                >
                  {highlightDiffOnly ? t("graph.btnDiffOnly") : t("graph.btnAllTopology")}
                </Button>
              )}

              {rfEdges.length > 6 && (
                <Button
                  size="xs"
                  variant={showAllEdgeLabels ? "primary" : "default"}
                  onClick={() => setShowAllEdgeLabels((v) => !v)}
                >
                  {showAllEdgeLabels ? t("graph.btnAllEdgeLabels") : t("graph.btnSelectedEdgeLabels")}
                </Button>
              )}

              {detail && (detail.objects ?? []).length > 0 && (
                <Button
                  size="xs"
                  icon={<RotateCcw size={11} />}
                  onClick={() => void projectScenarioToGraph(detail, baselineMap)}
                  title={t("graph.btnFocusScenarioTip")}
                >
                  {t("graph.btnFocusScenario")}
                </Button>
              )}
            </div>

            <div
              className="pointer-events-auto flex items-center gap-2 rounded-[10px] border px-2.5 py-1.5"
              style={{ background: "var(--bg-surface)", borderColor: "var(--border-subtle)", boxShadow: "var(--shadow-sm)" }}
            >
              <Badge tone="blue" mono>
                {t("graph.canvasStats", { nodes: rfNodes.length, edges: rfEdges.length })}
              </Badge>
              <CanvasFitBtn />
            </div>
          </div>

          {/* Bottom-Left Compact Semantic Legend */}
          <div
            className="absolute bottom-3 left-14 z-10 flex items-center gap-3 rounded-[8px] border px-3 py-1.5 text-[11px]"
            style={{
              background: "var(--bg-surface)",
              borderColor: "var(--border-subtle)",
              color: "var(--text-secondary)",
              boxShadow: "var(--shadow-xs)",
            }}
          >
            <span className="flex items-center gap-1.5">
              <span className="inline-block h-2 w-2 rounded-full" style={{ background: "var(--warning)" }} />
              {t("graph.legendModify")}
            </span>
            <span className="flex items-center gap-1.5">
              <span className="inline-block h-2 w-2 rounded-full" style={{ background: "var(--success)" }} />
              {t("graph.legendCreate")}
            </span>
            <span className="flex items-center gap-1.5">
              <span className="inline-block h-2 w-2 rounded-full" style={{ background: "var(--accent)" }} />
              {t("graph.legendSelected")}
            </span>
            <span className="flex items-center gap-1.5">
              <span className="inline-block h-2 w-2 rounded-full" style={{ background: "var(--border-strong)" }} />
              {t("graph.legendBaseline")}
            </span>
          </div>

          {rfNodes.length === 0 ? (
            <div className="h-full flex items-center justify-center">
              <EmptyState
                icon={<Layers size={20} />}
                title={t("graph.emptyCanvasTitle")}
                description={t("graph.emptyCanvasDesc")}
              />
            </div>
          ) : (
            <ReactFlow
              nodes={rfNodes}
              edges={rfEdges}
              fitView
              fitViewOptions={{ padding: 0.2, maxZoom: 1.05 }}
              minZoom={0.25}
              maxZoom={1.8}
              onNodeClick={(_, n) => setSelectedNodeKey(n.id)}
            >
              <AutoFitController triggerKey={fitTrigger} />
              <Background gap={20} size={1} />
              <Controls showInteractive={false} />
              <MiniMap
                pannable
                zoomable
                nodeColor={(n) => {
                  const ov = overlayMap.get(n.id);
                  if (ov?.op === "CREATE") return "#059669";
                  if (ov) return "#d97706";
                  return n.id === selectedNodeKey ? "#2563eb" : "#94a3b8";
                }}
                maskColor="rgba(15, 23, 42, 0.06)"
              />
            </ReactFlow>
          )}
        </div>

        {/* ==================================================================
            RIGHT 376px SCENARIO DIFF / ACTION SIMULATOR INSPECTOR
            ================================================================== */}
        <aside
          className="w-[376px] shrink-0 flex flex-col overflow-hidden"
          style={{ background: "var(--bg-surface)", borderLeft: "1px solid var(--border-subtle)" }}
        >
          <div className="px-4 py-3 flex items-center justify-between gap-2 shrink-0" style={{ borderBottom: "1px solid var(--border-subtle)" }}>
            <SegmentedControl
              value={rightTab}
              onChange={setRightTab}
              options={[
                { value: "diff", label: t("graph.tabDiff", { count: detail?.objects?.length ?? 0 }) },
                { value: "simulate", label: t("graph.tabSimulate") },
                { value: "list", label: t("graph.tabList", { count: scenarios.length }) },
                { value: "approvals", label: locale === "en-US" ? "Approvals" : "动作审批" },
              ]}
            />
            <Button size="xs" icon={<RefreshCw size={11} />} onClick={() => void loadScenarios()} />
          </div>

          <div className="flex-1 overflow-y-auto p-4">
            <div className="flex flex-col gap-3 pb-4">
              {rightTab === "diff" && (
                <>
                  {!detail ? (
                    <EmptyState
                      icon={<AlertTriangle size={18} />}
                      title={t("graph.noScenarioTitle")}
                      description={t("graph.noScenarioDesc")}
                    />
                  ) : (
                    <>
                      {/* Compact Impact KPIs */}
                      <div
                        className="rounded-lg border p-3 grid grid-cols-3 gap-2 text-center"
                        style={{ background: "var(--bg-surface-muted)", borderColor: "var(--border-subtle)" }}
                      >
                        <div>
                          <div className="text-[11px]" style={{ color: "var(--text-muted)" }}>{t("graph.kpiModifyCreate")}</div>
                          <div className="font-mono-num text-[17px] font-bold" style={{ color: "var(--warning-text)" }}>
                            {detail.objects?.filter((o) => o.op === "MODIFY").length ?? 0} /{" "}
                            <span style={{ color: "var(--success-text)" }}>
                              {detail.objects?.filter((o) => o.op === "CREATE").length ?? 0}
                            </span>
                          </div>
                        </div>
                        <div>
                          <div className="text-[11px]" style={{ color: "var(--text-muted)" }}>{t("graph.kpiLinks")}</div>
                          <div className="font-mono-num text-[17px] font-bold" style={{ color: "var(--accent-text)" }}>
                            {detail.links?.length ?? 0}
                          </div>
                        </div>
                        <div>
                          <div className="text-[11px]" style={{ color: "var(--text-muted)" }}>{t("graph.kpiSteps")}</div>
                          <div className="font-mono-num text-[17px] font-bold">{detail.steps?.length ?? 0}</div>
                        </div>
                      </div>

                      {/* Linked Cross-Ontology Child Scenarios */}
                      {(detail.linkedScenarios ?? []).length > 0 && (
                        <div
                          className="rounded-lg border p-3 flex flex-col gap-2"
                          style={{ background: "var(--bg-surface-muted)", borderColor: "var(--border-subtle)" }}
                          data-testid="linked-cross-ontology-scenarios-panel"
                        >
                          <div className="flex items-center justify-between gap-2 flex-wrap">
                            <span className="text-[11.5px] font-semibold" style={{ color: "var(--text-primary)" }}>
                              {t("kineticFederationAndParams.linkedScenariosTitle")}
                            </span>
                            <Badge tone="ai" mono className="text-[10px]">
                              {t("kineticFederationAndParams.linkedAtomicCommitBadge")}
                            </Badge>
                          </div>
                          <div className="text-[11px] leading-snug" style={{ color: "var(--text-muted)" }}>
                            {t("kineticFederationAndParams.linkedScenariosHint")}
                          </div>
                          <div className="flex flex-col gap-1.5">
                            {(detail.linkedScenarios ?? []).map((child) => (
                              <div
                                key={child.scenarioId}
                                className="rounded-md border px-2.5 py-2 flex flex-col gap-1 text-[11px]"
                                style={{ background: "var(--bg-surface)", borderColor: "var(--border-subtle)" }}
                                data-testid={`linked-child-scenario-${child.ontology}`}
                              >
                                <div className="flex items-center justify-between gap-2 flex-wrap">
                                  <strong className="font-mono-num" style={{ color: "var(--accent-text)" }}>
                                    {child.ontology}
                                  </strong>
                                  <div className="flex items-center gap-1">
                                    <Badge tone="neutral" mono className="text-[10px]">
                                      {t("kineticFederationAndParams.linkedChildBaseVersion", {
                                        version: child.baseOntologyVersion,
                                      })}
                                    </Badge>
                                    <Badge
                                      tone={
                                        child.status === "COMMITTED"
                                          ? "green"
                                          : child.status === "PENDING_APPROVAL"
                                            ? "amber"
                                            : "blue"
                                      }
                                      mono
                                      className="text-[10px]"
                                    >
                                      {child.status}
                                    </Badge>
                                  </div>
                                </div>
                                <div className="font-mono-num text-[10.5px] truncate" style={{ color: "var(--text-muted)" }}>
                                  {child.scenarioId}
                                </div>
                              </div>
                            ))}
                          </div>
                        </div>
                      )}

                      {/* Execution Steps Summary */}
                      {(detail.steps ?? []).length > 0 && (
                        <div>
                          <div className="text-[11.5px] font-semibold mb-1.5" style={{ color: "var(--text-muted)" }}>
                            {t("graph.stepsTitle")}
                          </div>
                          <div className="flex flex-col gap-1.5">
                            {detail.steps.map((st) => {
                              const act = ontology.actionTypes[st.actionType];
                              return (
                                <div
                                  key={st.seq}
                                  className="rounded-lg border px-3 py-2 text-[11.5px]"
                                  style={{ background: "var(--bg-surface-muted)", borderColor: "var(--border-subtle)" }}
                                >
                                  <div className="flex items-center justify-between gap-2 flex-wrap">
                                    <span className="flex items-center gap-1.5 flex-wrap">
                                      <strong style={{ color: "var(--accent-text)" }} title={st.actionType}>
                                        #{st.seq} {resolveLabel(act, locale, st.actionType)}
                                      </strong>
                                      {st.sourceScenarioId && (
                                        <Badge tone="neutral" mono className="text-[10px]" data-testid={`step-provenance-${st.seq}`}>
                                          {t("scenarioComposeSweep.provenanceBadge", { source: st.sourceScenarioId.slice(-8) })}
                                        </Badge>
                                      )}
                                    </span>
                                    <span className="font-mono-num text-[10.5px]" style={{ color: "var(--text-muted)" }}>
                                      {st.actorId}
                                    </span>
                                  </div>
                                </div>
                              );
                            })}
                          </div>
                        </div>
                      )}

                      {/* Object Field-Level Deltas */}
                      <div className="text-[11.5px] font-semibold" style={{ color: "var(--text-muted)" }}>
                        {t("graph.diffTitle")}
                      </div>
                      {(detail.objects ?? []).length === 0 ? (
                        <div className="text-[12px]" style={{ color: "var(--text-muted)" }}>
                          {t("graph.diffEmpty")}
                        </div>
                      ) : (
                        detail.objects.map((ov) => {
                          const key = `${ov.objectType}:${ov.objectPk}`;
                          const ot = ontology.objectTypes[ov.objectType];
                          const otLabel = resolveLabel(ot, locale, ov.objectType);
                          const baseObj = baselineMap[key];
                          const isSelected = key === selectedNodeKey;
                          const deltaEntries = Object.entries(ov.propsDelta ?? {});
                          const isCreate = ov.op === "CREATE";
                          const isDraftOv =
                            ov.objectPk.startsWith("SIM-") ||
                            deltaEntries.some(([, v]) => typeof v === "string" && v.startsWith("SIM-"));
                          return (
                            <div
                              key={key}
                              onClick={() => {
                                setSelectedNodeKey(key);
                                if (!graphObjects[key] && !ov.objectType.endsWith("Log")) {
                                  const synth: ObjectView = {
                                    type: ov.objectType,
                                    pk: ov.objectPk,
                                    rid: baseObj?.rid || `scenario:${key}`,
                                    version: ov.simVersion || 1,
                                    properties: { ...(baseObj?.properties ?? {}), ...(ov.fullProps ?? {}), ...(ov.propsDelta ?? {}) },
                                  };
                                  setGraphObjects((prev) => ({ ...prev, [key]: synth }));
                                  setFitVersion((v) => v + 1);
                                }
                              }}
                              className="rounded-lg border p-3 cursor-pointer transition-all"
                              style={{
                                background: isCreate ? "var(--success-soft)" : "var(--warning-soft)",
                                borderColor: isSelected
                                  ? "var(--accent)"
                                  : isCreate
                                    ? "var(--success-border)"
                                    : "var(--warning-border)",
                                boxShadow: isSelected ? "0 0 0 2px var(--accent-soft)" : "none",
                              }}
                            >
                              <div className="flex items-center justify-between gap-2 mb-1.5">
                                <strong
                                  className="text-[12px] truncate"
                                  style={{ color: isCreate ? "var(--success-text)" : "var(--warning-text)" }}
                                  title={`${ov.objectType}/${ov.objectPk}`}
                                >
                                  {otLabel} / <span className="font-mono-num">{ov.objectPk}</span>
                                </strong>
                                <div className="flex items-center gap-1 shrink-0">
                                  {isDraftOv && <Badge tone="amber">{t("graph.draftBadge")}</Badge>}
                                  <Badge tone={isCreate ? "green" : ov.op === "DELETE" ? "red" : "amber"}>
                                    {isCreate ? t("graph.legendCreate") : ov.op === "DELETE" ? t("graph.legendDelete") : t("graph.legendModify")}
                                  </Badge>
                                </div>
                              </div>
                              <div className="flex flex-col gap-1 text-[11px]">
                                {deltaEntries.slice(0, 6).map(([k, v]) => {
                                  const prop = ot?.properties[k];
                                  const propLabel = resolveLabel(prop, locale, k);
                                  const vRes = resolveEnumLabel(v, prop, ontology, locale);
                                  const bRes = resolveEnumLabel(baseObj?.properties?.[k], prop, ontology, locale);
                                  return (
                                    <div key={k} className="flex items-baseline justify-between gap-2">
                                      <span style={{ color: "var(--text-muted)" }} title={k}>{propLabel}</span>
                                      <span className="font-mono-num truncate text-right" style={{ color: "var(--text-primary)" }}>
                                        {!isCreate && baseObj?.properties?.[k] !== undefined && (
                                          <span className="line-through opacity-60 mr-1.5">
                                            {bRes.isLocalized ? bRes.label : formatVal(baseObj.properties[k])}
                                          </span>
                                        )}
                                        <strong>{vRes.isLocalized ? vRes.label : formatVal(v)}</strong>
                                      </span>
                                    </div>
                                  );
                                })}
                                {deltaEntries.length > 6 && (
                                  <div className="text-[10.5px]" style={{ color: "var(--text-muted)" }}>
                                    {t("graph.diffMoreFields", { count: deltaEntries.length - 6 })}
                                  </div>
                                )}
                              </div>
                            </div>
                          );
                        })
                      )}
                    </>
                  )}
                </>
              )}

              {rightTab === "simulate" && (
                <div className="flex flex-col gap-3">
                  <Callout tone={selectedScnId ? "warning" : "info"}>
                    {selectedScnId
                      ? t("graph.simBannerIsolated", { id: selectedScnId.slice(0, 14) })
                      : t("graph.simBannerMain")}
                  </Callout>

                  <div>
                    <FieldLabel>{t("graph.simChooseAction")}</FieldLabel>
                    <Select
                      value={selectedAction}
                      onChange={(e) => {
                        setSelectedAction(e.target.value);
                        setParamValues({});
                        setActionResult(null);
                        setActionErr("");
                      }}
                      className="w-full"
                    >
                      {actions.map((a) => (
                        <option key={a.apiName} value={a.apiName}>
                          {resolveLabel(a, locale, a.apiName)} ({a.apiName})
                        </option>
                      ))}
                    </Select>
                  </div>

                  {selectedAction && ontology.actionTypes[selectedAction] && (
                    <div className="flex flex-col gap-2.5">
                      {(ontology.actionTypes[selectedAction].paramOrder ?? Object.keys(ontology.actionTypes[selectedAction].parameters ?? {})).map(
                        (pk) => {
                          const p = ontology.actionTypes[selectedAction].parameters[pk];
                          if (!p) return null;
                          const enumVals = enumOptionsForParam(p, ontology);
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
                                  value={paramValues[pk] ?? ""}
                                  onChange={(e) => setParamValues((prev) => ({ ...prev, [pk]: e.target.value }))}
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
                                  value={paramValues[pk] ?? ""}
                                  onChange={(e) => setParamValues((prev) => ({ ...prev, [pk]: e.target.value }))}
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
                        },
                      )}

                      {actionErr && <Callout tone="danger">{actionErr}</Callout>}
                      {actionResult && (
                        <Callout tone="success" title={t("graph.simResultStatus", { status: actionResult.status })}>
                          {(actionResult.edits?.created?.length ?? 0) > 0 ? (
                            <span className="font-mono-num">
                              {t("explorer.actionSuccessCreated", {
                                pks: actionResult.edits!.created.map((c) => c.pk).join(", "),
                              })}
                            </span>
                          ) : (
                            <span className="font-mono-num">{actionResult.actionRid || t("graph.simBtnValidate")}</span>
                          )}
                        </Callout>
                      )}

                      <div className="flex gap-2 pt-1">
                        <Button loading={submitting} className="flex-1" onClick={() => void handleSimulateAction("validate")}>
                          {t("graph.simBtnValidate")}
                        </Button>
                        <Button
                          variant="primary"
                          icon={<Play size={12} />}
                          loading={submitting}
                          className="flex-1"
                          onClick={() => void handleSimulateAction("apply")}
                        >
                          {selectedScnId ? t("graph.simBtnApplyScenario") : t("graph.simBtnApplyMain")}
                        </Button>
                      </div>
                    </div>
                  )}
                </div>
              )}

              {rightTab === "list" && (
                <div className="flex flex-col gap-2">
                  {scenarios.length === 0 ? (
                    <EmptyState title={t("graph.listEmpty")} />
                  ) : (
                    scenarios.map((s) => {
                      const active = s.scenarioId === selectedScnId;
                      return (
                        <div
                          key={s.scenarioId}
                          onClick={() => {
                            setSelectedScnId(s.scenarioId);
                            onActivateScenario(s.scenarioId);
                            setRightTab("diff");
                          }}
                          className="rounded-lg border p-3 cursor-pointer transition-colors"
                          style={{
                            background: active ? "var(--accent-soft)" : "var(--bg-surface-muted)",
                            borderColor: active ? "var(--accent-border)" : "var(--border-subtle)",
                          }}
                        >
                          <div className="flex items-center justify-between gap-2">
                            <strong className="text-[12.5px] truncate">{s.name}</strong>
                            <Badge tone={scenarioStatusTone(s.status)}>
                              {statusText(s.status)}
                            </Badge>
                          </div>
                          <div className="font-mono-num text-[11px] mt-1" style={{ color: "var(--text-muted)" }}>
                            {t("graph.listItemMeta", { creator: s.createdBy, version: s.baseOntologyVersion })}
                          </div>
                        </div>
                      );
                    })
                  )}
                </div>
              )}

              {rightTab === "approvals" && (
                <ActionApprovalCenter session={session} linkedId={shownApprovalId || undefined} onApprovalsChanged={onApprovalsChanged} />
              )}
            </div>
          </div>
        </aside>
      </div>

      {/* Create CoW Scenario Modal */}
      <Modal
        open={createOpen}
        onClose={() => setCreateOpen(false)}
        title={t("graph.createModalTitle")}
        subtitle={t("graph.createModalSubtitle", { name: ontDisplayName, version: ontology.version })}
        footer={
          <>
            <Button onClick={() => setCreateOpen(false)}>{t("common.cancel")}</Button>
            <Button variant="primary" onClick={() => void handleCreateScenario()}>
              {t("graph.btnCreateAndActivate")}
            </Button>
          </>
        }
      >
        <div className="flex flex-col gap-3">
          <div>
            <FieldLabel required>{t("graph.scenarioNameLabel")}</FieldLabel>
            <Input
              value={newScnName}
              onChange={(e) => setNewScnName(e.target.value)}
              placeholder={t("graph.scenarioNamePlaceholder")}
              className="w-full"
            />
          </div>
          <div>
            <FieldLabel>{t("graph.scenarioDescLabel")}</FieldLabel>
            <Input
              value={newScnDesc}
              onChange={(e) => setNewScnDesc(e.target.value)}
              placeholder={t("graph.scenarioDescPlaceholder")}
              className="w-full"
            />
          </div>
        </div>
      </Modal>

      <ScenarioCompareModal
        open={compareOpen}
        onClose={() => setCompareOpen(false)}
        session={session}
        scenarios={scenarios}
        onCommitWinner={(scnId) => {
          setSelectedScnId(scnId);
          onActivateScenario(scnId);
        }}
      />

      <ScenarioComposeAndSweepDrawer
        open={composeSweepOpen}
        onClose={() => setComposeSweepOpen(false)}
        ontology={ontology}
        session={session}
        scenarios={scenarios}
        activeScenarioId={selectedScnId || undefined}
        onScenarioCreated={(det) => {
          setSelectedScnId(det.scenarioId);
          setDetail(det);
          onActivateScenario(det.scenarioId);
          void loadScenarios();
        }}
      />

      {selectedScnId && (
        <>
          <ScenarioShareModal
            open={shareOpen}
            onClose={() => setShareOpen(false)}
            session={session}
            scenarioId={selectedScnId}
            initialVisibility={currentScn?.visibility}
            onUpdated={() => {
              void loadScenarios();
              void loadScenarioDetail(selectedScnId);
            }}
          />
          <ScenarioRebaseModal
            open={rebaseOpen}
            onClose={() => setRebaseOpen(false)}
            session={session}
            scenarioId={selectedScnId}
            onRebased={(updated) => {
              setStaleConflictBanner(false);
              setDetail(updated);
              void loadScenarios();
            }}
          />
        </>
      )}
    </div>
  );
}

export function VertexScenarioView(props: VertexScenarioViewProps) {
  return (
    <ReactFlowProvider>
      <VertexScenarioInner {...props} />
    </ReactFlowProvider>
  );
}
