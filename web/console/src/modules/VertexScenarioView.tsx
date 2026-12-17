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
  CheckCircle2,
  GitBranch,
  Layers,
  Maximize2,
  Play,
  Plus,
  RefreshCw,
  RotateCcw,
  Send,
  Sparkles,
  Trash2,
} from "lucide-react";
import { useCallback, useEffect, useMemo, useState } from "react";
import {
  ApiError,
  applyAction,
  createScenario,
  getLinkedObjects,
  getObject,
  getScenarioDetail,
  listScenarios,
  searchObjects,
  transitionScenario,
  validateAction,
  type SessionConfig,
} from "../api";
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
import type { ApplyResult, CompiledOntology, ObjectView, ScenarioDetail, ScenarioMeta, ScenarioObjectOverlay } from "../types";

interface VertexScenarioViewProps {
  ontology: CompiledOntology;
  session: SessionConfig;
  initialSeed?: ObjectView | null;
  onActivateScenario: (scenarioId: string) => void;
  onScenariosChanged?: (list: ScenarioMeta[]) => void;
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
      return "amber";
    case "COMMITTED":
      return "green";
    case "SCHEMA_OUTDATED":
      return "red";
    default:
      return "neutral";
  }
}

function scenarioStatusLabel(st?: string): string {
  switch (st) {
    case "OPEN":
      return "推演中 (OPEN)";
    case "PENDING_APPROVAL":
      return "待审批 (PENDING)";
    case "COMMITTED":
      return "已合并 (COMMITTED)";
    case "DISCARDED":
      return "已废弃";
    case "SCHEMA_OUTDATED":
      return "版本过期";
    default:
      return st || "未知";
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

  // Topological layered ranking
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

  // Split tall layers (> 5) neatly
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

  // Group isolated nodes cleanly by objectType in a tidy grid row below connected layers (or centered if all isolated)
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
  const { fitView } = useReactFlow();
  return (
    <Button size="xs" icon={<Maximize2 size={11} />} onClick={() => void fitView({ padding: 0.2, duration: 240, maxZoom: 1.05 })}>
      自适应居中
    </Button>
  );
}

function VertexScenarioInner({
  ontology,
  session,
  initialSeed,
  onActivateScenario,
  onScenariosChanged,
}: VertexScenarioViewProps) {
  const { toast } = useToast();

  // Sort business objects ahead of action-log objects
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
  const [newScnName, setNewScnName] = useState("");
  const [newScnDesc, setNewScnDesc] = useState("");
  const [versionMismatch, setVersionMismatch] = useState<{ msg: string } | null>(null);
  const [rightTab, setRightTab] = useState<"diff" | "simulate" | "list">("diff");

  // Interactive Object Graph state (positions computed deterministically by layout engine)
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
  const [actionResult, setActionResult] = useState<ApplyResult | null>(null);
  const [actionErr, setActionErr] = useState("");
  const [submitting, setSubmitting] = useState(false);

  useEffect(() => {
    setSeedType(initialSeed?.type || physicalTypes[0]?.apiName || "");
  }, [ontology.apiName, physicalTypes, initialSeed]);

  const loadScenarios = useCallback(async () => {
    try {
      const list = await listScenarios(session);
      setScenarios(list);
      onScenariosChanged?.(list);
      if (!selectedScnId && list.length > 0) {
        const preferred = list.find((s) => s.status === "PENDING_APPROVAL" || s.status === "OPEN") ?? list[0];
        setSelectedScnId(preferred.scenarioId);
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

        // Expand outgoing/incoming business links (skip noisy *Log link targets by default)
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
                  // Keep edge direction aligned with schema from -> to for clean left-to-right topology
                  const isForward = lt.from.objectType === seed.type;
                  const src = isForward ? key : tKey;
                  const dst = isForward ? tKey : key;
                  addedEdges.push({
                    id: `${src}->${lt.apiName}->${dst}`,
                    source: src,
                    target: dst,
                    label: lt.from.apiName || lt.apiName,
                  });
                }
              } catch {
                // ignore links unavailable for synthetic/new sandbox objects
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
    [ontology, session],
  );

  // Project a CoW Scenario's affected objects & links directly onto the graph canvas
  const projectScenarioToGraph = useCallback(
    async (d: ScenarioDetail, base: Record<string, ObjectView | null>) => {
      const overlayObjs: ObjectView[] = [];
      for (const ov of d.objects ?? []) {
        if (ov.objectType.endsWith("Log")) continue;
        const key = `${ov.objectType}:${ov.objectPk}`;
        const baseObj = base[key];
        const mergedProps: Record<string, unknown> = {
          ...(baseObj?.properties ?? {}),
          ...(ov.fullProps ?? {}),
          ...(ov.propsDelta ?? {}),
        };
        overlayObjs.push({
          type: ov.objectType,
          pk: ov.objectPk,
          rid: baseObj?.rid || `scenario:${ov.objectType}:${ov.objectPk}`,
          version: ov.simVersion || (baseObj?.version ?? 1),
          properties: mergedProps,
        });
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
          label: `${lk.op} · ${lt.from.apiName || lk.linkType}`,
          isOverlay: true,
        });
      }

      const initMap: Record<string, ObjectView> = {};
      for (const o of overlayObjs) initMap[`${o.type}:${o.pk}`] = o;
      setGraphObjects(initMap);
      setGraphEdges(overlayEdges);
      setSelectedNodeKey(`${overlayObjs[0].type}:${overlayObjs[0].pk}`);
      await expandFromObjects(overlayObjs, d.scenarioId);
    },
    [ontology, expandFromObjects],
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

        // Fetch baseline ONLY for existing modified/deleted objects (never for op === "CREATE", preventing 404!)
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

        // Automatically project CoW Scenario changes onto the graph canvas when not explicitly seeded from Explorer
        if (!initialSeed && (d.objects ?? []).length > 0) {
          void projectScenarioToGraph(d, base);
        }
      } catch (e) {
        if (e instanceof ApiError && e.errorCode === "SCENARIO_VERSION_CHANGED") {
          setVersionMismatch({ msg: e.message });
        }
        setDetail(null);
      }
    },
    [session, initialSeed, projectScenarioToGraph],
  );

  useEffect(() => {
    if (selectedScnId) void loadScenarioDetail(selectedScnId);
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
    const t = seedType || physicalTypes[0]?.apiName;
    if (!t) return;
    void (async () => {
      try {
        const page = await searchObjects(session, t, { pageSize: 12 });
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
      const isSelected = key === selectedNodeKey;
      const ot = ontology.objectTypes[obj.type];
      const titleProp = ot?.titleProperty;
      const title = String((titleProp && obj.properties[titleProp]) || obj.pk);
      const st = obj.properties.status ? String(obj.properties.status) : "";
      const baseObj = baselineMap[key];

      // Up to 2 concise inline delta preview lines right inside CoW modified/created cards
      const deltaLines: string[] = [];
      if (ov?.propsDelta) {
        for (const [dk, dv] of Object.entries(ov.propsDelta).slice(0, 2)) {
          if (ov.op === "CREATE") {
            deltaLines.push(`+ ${dk}: ${formatVal(dv)}`);
          } else {
            deltaLines.push(`${dk}: ${formatVal(baseObj?.properties?.[dk])} → ${formatVal(dv)}`);
          }
        }
      }

      const borderTopColor =
        ov?.op === "CREATE"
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
                    {ov.op === "CREATE" ? "CoW 新增" : ov.op === "DELETE" ? "CoW 删除" : "CoW 修改"}
                  </span>
                ) : st ? (
                  <span
                    className="rounded-full px-1.5 py-0 text-[10px] font-mono-num shrink-0"
                    style={{ background: "var(--accent-soft)", color: "var(--accent-text)" }}
                  >
                    {st}
                  </span>
                ) : null}
              </div>

              <div className="text-[12px] font-semibold truncate" style={{ color: "var(--text-primary)" }}>
                {title !== obj.pk ? title : ot?.displayName || obj.type}
              </div>

              <div className="font-mono-num text-[10.5px] mt-0.5" style={{ color: "var(--text-muted)" }}>
                {obj.type} · v{obj.version}
              </div>

              {deltaLines.length > 0 && (
                <div
                  className="mt-1.5 pt-1.5 font-mono-num text-[10.5px] flex flex-col gap-0.5"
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
          width: 236,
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
          fontFamily: "var(--font-mono)",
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
  }, [visibleEntries, graphEdges, overlayMap, selectedNodeKey, ontology, baselineMap, showAllEdgeLabels]);

  const handleCreateScenario = async () => {
    if (!newScnName.trim()) return;
    try {
      const created = await createScenario(session, newScnName.trim(), newScnDesc.trim());
      toast("CoW 沙箱创建成功", { tone: "success", detail: created.scenarioId });
      setCreateOpen(false);
      setNewScnName("");
      setNewScnDesc("");
      setSelectedScnId(created.scenarioId);
      onActivateScenario(created.scenarioId);
      void loadScenarios();
    } catch (e) {
      toast("创建沙箱失败", { tone: "danger", detail: (e as Error).message });
    }
  };

  const handleTransition = async (op: "propose" | "commit" | "discard" | "upgrade") => {
    if (!selectedScnId) return;
    try {
      await transitionScenario(session, selectedScnId, op);
      const labelMap = {
        propose: "已提交审批",
        commit: "已批准并原子合并至主干",
        discard: "已废弃沙箱",
        upgrade: "已按确认升级至当前本体版本",
      };
      toast(labelMap[op], { tone: op === "discard" ? "warning" : "success" });
      if (op === "commit" || op === "discard") onActivateScenario("");
      void loadScenarios();
      void loadScenarioDetail(selectedScnId);
    } catch (e) {
      if (e instanceof ApiError && e.errorCode === "SCENARIO_VERSION_CHANGED") {
        setVersionMismatch({ msg: e.message });
      }
      toast("沙箱状态流转失败", { tone: "danger", detail: (e as Error).message });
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
        if (p.type.kind === "scalar" && (p.type.base === "integer" || p.type.base === "long")) {
          payload[k] = parseInt(raw, 10);
        } else if (p.type.kind === "scalar" && (p.type.base === "double" || p.type.base === "decimal")) {
          payload[k] = parseFloat(raw);
        } else if (p.type.kind === "scalar" && p.type.base === "boolean") {
          payload[k] = raw === "true";
        } else {
          payload[k] = raw;
        }
      }
      const res =
        mode === "validate"
          ? await validateAction({ ...session, scenarioId: selectedScnId }, selectedAction, payload)
          : await applyAction(session, selectedAction, payload, { scenarioId: selectedScnId });
      setActionResult(res);
      if (mode === "apply" && selectedScnId) {
        toast("已在 CoW 沙箱执行仿真动作", { tone: "success", detail: `${selectedAction} → ${res.status}` });
        void loadScenarioDetail(selectedScnId);
      }
    } catch (e) {
      setActionErr((e as Error).message);
    } finally {
      setSubmitting(false);
    }
  };

  const currentScn = scenarios.find((s) => s.scenarioId === selectedScnId) ?? detail;
  const isActiveOverlay = Boolean(selectedScnId && (session.scenarioId === selectedScnId || detail));
  const selectedObj = selectedNodeKey ? graphObjects[selectedNodeKey] : null;
  const fitTrigger = `${ontology.apiName}:${selectedScnId}:${highlightDiffOnly}:${fitVersion}:${rfNodes.length}`;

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
            {isActiveOverlay ? "Copy-on-Write 沙箱隔离态" : "关系图谱与 CoW 沙箱"}
          </strong>

          <Select
            aria-label="选择 CoW 沙箱"
            value={selectedScnId}
            onChange={(e) => {
              const id = e.target.value;
              setSelectedScnId(id);
              onActivateScenario(id);
            }}
            className="h-7 text-[12px] font-mono-num min-w-[220px]"
          >
            <option value="">主干生产视图 (无隔离沙箱)</option>
            {scenarios.map((s) => (
              <option key={s.scenarioId} value={s.scenarioId}>
                {s.name} ({s.status})
              </option>
            ))}
          </Select>

          {currentScn && (
            <>
              <Badge tone={scenarioStatusTone(currentScn.status)} mono>
                {scenarioStatusLabel(currentScn.status)}
              </Badge>
              <span className="text-[12px]" style={{ color: "var(--text-secondary)" }}>
                基线 <span className="font-mono-num">v{currentScn.baseOntologyVersion}</span> · 隔离对象{" "}
                <strong className="font-mono-num">{detail?.objects?.length ?? 0}</strong> · 步骤{" "}
                <strong className="font-mono-num">{detail?.steps?.length ?? 0}</strong>
              </span>
            </>
          )}
        </div>

        <div className="flex items-center gap-1.5 flex-wrap">
          <Button size="xs" icon={<Plus size={11} />} onClick={() => setCreateOpen(true)}>
            新建沙箱
          </Button>
          {currentScn?.status === "OPEN" && (
            <Button size="xs" variant="warning" icon={<Send size={11} />} onClick={() => void handleTransition("propose")}>
              提交审批
            </Button>
          )}
          {(currentScn?.status === "OPEN" || currentScn?.status === "PENDING_APPROVAL") && (
            <>
              <Button size="xs" variant="success" icon={<CheckCircle2 size={11} />} onClick={() => void handleTransition("commit")}>
                批准合并
              </Button>
              <Button size="xs" variant="danger" icon={<Trash2 size={11} />} onClick={() => void handleTransition("discard")}>
                废弃
              </Button>
            </>
          )}
        </div>
      </div>

      {versionMismatch && (
        <div className="px-5 pt-3 shrink-0">
          <Callout
            tone="warning"
            title="检测到本体版本变更 (409 SCENARIO_VERSION_CHANGED)"
            action={
              <Button size="xs" variant="warning" onClick={() => void handleTransition("upgrade")}>
                确认升级沙箱基线至 v{ontology.version}
              </Button>
            }
          >
            {versionMismatch.msg} — 平台禁止静默迁移用户沙箱状态，请显式确认后升级。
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
              <Select value={seedType} onChange={(e) => setSeedType(e.target.value)} className="h-7 text-[12px] font-mono-num">
                {physicalTypes.map((ot) => (
                  <option key={ot.apiName} value={ot.apiName}>
                    {ot.apiName}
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
                className="h-7 text-[12px] max-w-[165px]"
              >
                <option value="">+ 加入实例节点…</option>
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
                  展开 1 跳
                </Button>
              )}

              {overlayMap.size > 0 && (
                <Button
                  size="xs"
                  variant={highlightDiffOnly ? "warning" : "default"}
                  icon={<Sparkles size={11} />}
                  onClick={() => setHighlightDiffOnly((v) => !v)}
                >
                  {highlightDiffOnly ? "仅看 CoW 变更" : "全部关联拓扑"}
                </Button>
              )}

              {rfEdges.length > 6 && (
                <Button
                  size="xs"
                  variant={showAllEdgeLabels ? "primary" : "default"}
                  onClick={() => setShowAllEdgeLabels((v) => !v)}
                >
                  {showAllEdgeLabels ? "全部边标签" : "仅选中边标签"}
                </Button>
              )}

              {detail && (detail.objects ?? []).length > 0 && (
                <Button
                  size="xs"
                  icon={<RotateCcw size={11} />}
                  onClick={() => void projectScenarioToGraph(detail, baselineMap)}
                  title="重新按当前沙箱全部变更对象与关联拓扑排布"
                >
                  聚焦沙箱变更
                </Button>
              )}
            </div>

            <div
              className="pointer-events-auto flex items-center gap-2 rounded-[10px] border px-2.5 py-1.5"
              style={{ background: "var(--bg-surface)", borderColor: "var(--border-subtle)", boxShadow: "var(--shadow-sm)" }}
            >
              <Badge tone="blue" mono>
                {rfNodes.length} 节点 · {rfEdges.length} 关系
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
              CoW 修改
            </span>
            <span className="flex items-center gap-1.5">
              <span className="inline-block h-2 w-2 rounded-full" style={{ background: "var(--success)" }} />
              CoW 新增
            </span>
            <span className="flex items-center gap-1.5">
              <span className="inline-block h-2 w-2 rounded-full" style={{ background: "var(--accent)" }} />
              当前选中
            </span>
            <span className="flex items-center gap-1.5">
              <span className="inline-block h-2 w-2 rounded-full" style={{ background: "var(--border-strong)" }} />
              基线关联
            </span>
          </div>

          {rfNodes.length === 0 ? (
            <div className="h-full flex items-center justify-center">
              <EmptyState
                icon={<Layers size={20} />}
                title="关系拓扑画布为空"
                description="选择顶部 CoW 沙箱自动载入变更影响图，或从左上角加入任意业务对象实例多跳展开。"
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
                { value: "diff", label: `变更 Diff (${detail?.objects?.length ?? 0})` },
                { value: "simulate", label: "沙箱推演" },
                { value: "list", label: `沙箱 (${scenarios.length})` },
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
                      title="未选中沙箱"
                      description="在顶部选择或新建一个 CoW 沙箱，即可查看隔离对象增量、执行步骤并一键合并主干。"
                    />
                  ) : (
                    <>
                      {/* Compact Impact KPIs */}
                      <div
                        className="rounded-lg border p-3 grid grid-cols-3 gap-2 text-center"
                        style={{ background: "var(--bg-surface-muted)", borderColor: "var(--border-subtle)" }}
                      >
                        <div>
                          <div className="text-[11px]" style={{ color: "var(--text-muted)" }}>修改 / 新增</div>
                          <div className="font-mono-num text-[17px] font-bold" style={{ color: "var(--warning-text)" }}>
                            {detail.objects?.filter((o) => o.op === "MODIFY").length ?? 0} /{" "}
                            <span style={{ color: "var(--success-text)" }}>
                              {detail.objects?.filter((o) => o.op === "CREATE").length ?? 0}
                            </span>
                          </div>
                        </div>
                        <div>
                          <div className="text-[11px]" style={{ color: "var(--text-muted)" }}>链接变更</div>
                          <div className="font-mono-num text-[17px] font-bold" style={{ color: "var(--accent-text)" }}>
                            {detail.links?.length ?? 0}
                          </div>
                        </div>
                        <div>
                          <div className="text-[11px]" style={{ color: "var(--text-muted)" }}>推演步骤</div>
                          <div className="font-mono-num text-[17px] font-bold">{detail.steps?.length ?? 0}</div>
                        </div>
                      </div>

                      {/* Execution Steps Summary */}
                      {(detail.steps ?? []).length > 0 && (
                        <div>
                          <div className="text-[11.5px] font-semibold mb-1.5" style={{ color: "var(--text-muted)" }}>
                            沙箱推演动作记录
                          </div>
                          <div className="flex flex-col gap-1.5">
                            {detail.steps.map((st) => (
                              <div
                                key={st.seq}
                                className="rounded-lg border px-3 py-2 text-[11.5px]"
                                style={{ background: "var(--bg-surface-muted)", borderColor: "var(--border-subtle)" }}
                              >
                                <div className="flex items-center justify-between gap-2">
                                  <strong className="font-mono-num" style={{ color: "var(--accent-text)" }}>
                                    #{st.seq} {st.actionType}
                                  </strong>
                                  <span className="font-mono-num text-[10.5px]" style={{ color: "var(--text-muted)" }}>
                                    {st.actorId}
                                  </span>
                                </div>
                              </div>
                            ))}
                          </div>
                        </div>
                      )}

                      {/* Object Field-Level Deltas (Clickable to Focus Node) */}
                      <div className="text-[11.5px] font-semibold" style={{ color: "var(--text-muted)" }}>
                        字段级增量变更（点击卡片聚焦画布节点）
                      </div>
                      {(detail.objects ?? []).length === 0 ? (
                        <div className="text-[12px]" style={{ color: "var(--text-muted)" }}>
                          该沙箱尚未记录隔离写操作，可切换至「沙箱推演」执行模拟动作。
                        </div>
                      ) : (
                        detail.objects.map((ov) => {
                          const key = `${ov.objectType}:${ov.objectPk}`;
                          const baseObj = baselineMap[key];
                          const isSelected = key === selectedNodeKey;
                          const deltaEntries = Object.entries(ov.propsDelta ?? {});
                          const isCreate = ov.op === "CREATE";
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
                                  className="font-mono-num text-[12px] truncate"
                                  style={{ color: isCreate ? "var(--success-text)" : "var(--warning-text)" }}
                                >
                                  {ov.objectType}/{ov.objectPk}
                                </strong>
                                <Badge tone={isCreate ? "green" : ov.op === "DELETE" ? "red" : "amber"} mono>
                                  {ov.op}
                                </Badge>
                              </div>
                              <div className="flex flex-col gap-1 font-mono-num text-[11px]">
                                {deltaEntries.slice(0, 6).map(([k, v]) => (
                                  <div key={k} className="flex items-baseline justify-between gap-2">
                                    <span style={{ color: "var(--text-muted)" }}>{k}</span>
                                    <span className="truncate text-right" style={{ color: "var(--text-primary)" }}>
                                      {!isCreate && baseObj?.properties?.[k] !== undefined && (
                                        <span className="line-through opacity-60 mr-1.5">{formatVal(baseObj.properties[k])}</span>
                                      )}
                                      <strong>{formatVal(v)}</strong>
                                    </span>
                                  </div>
                                ))}
                                {deltaEntries.length > 6 && (
                                  <div className="text-[10.5px]" style={{ color: "var(--text-muted)" }}>
                                    … 其余 {deltaEntries.length - 6} 个字段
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
                      ? `写动作将安全隔离写入 CoW 沙箱 (${selectedScnId.slice(0, 14)})，不会直接污染主干。`
                      : "当前未选中沙箱，提交执行将直接作用于生产主干（建议先新建 CoW 沙箱）。"}
                  </Callout>

                  <div>
                    <FieldLabel>选择写动作契约</FieldLabel>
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
                          {a.apiName} {a.displayName ? `· ${a.displayName}` : ""}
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
                          return (
                            <div key={pk}>
                              <FieldLabel required={p.required}>
                                <span className="font-mono-num">{p.apiName}</span>{" "}
                                <span className="font-normal opacity-75">
                                  ({p.type.kind === "scalar" ? p.type.base : p.type.objectType})
                                </span>
                              </FieldLabel>
                              <Input
                                value={paramValues[pk] ?? ""}
                                onChange={(e) => setParamValues((prev) => ({ ...prev, [pk]: e.target.value }))}
                                className="w-full font-mono-num"
                              />
                            </div>
                          );
                        },
                      )}

                      {actionErr && <Callout tone="danger">{actionErr}</Callout>}
                      {actionResult && (
                        <Callout tone="success" title={`状态: ${actionResult.status}`}>
                          Action RID: <span className="font-mono-num">{actionResult.actionRid || "预校验"}</span>
                        </Callout>
                      )}

                      <div className="flex gap-2 pt-1">
                        <Button loading={submitting} className="flex-1" onClick={() => void handleSimulateAction("validate")}>
                          预校验
                        </Button>
                        <Button
                          variant="primary"
                          icon={<Play size={12} />}
                          loading={submitting}
                          className="flex-1"
                          onClick={() => void handleSimulateAction("apply")}
                        >
                          {selectedScnId ? "沙箱仿真执行" : "主干执行"}
                        </Button>
                      </div>
                    </div>
                  )}
                </div>
              )}

              {rightTab === "list" && (
                <div className="flex flex-col gap-2">
                  {scenarios.length === 0 ? (
                    <EmptyState title="暂无 CoW 沙箱" />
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
                            <Badge tone={scenarioStatusTone(s.status)} mono>
                              {s.status}
                            </Badge>
                          </div>
                          <div className="font-mono-num text-[11px] mt-1" style={{ color: "var(--text-muted)" }}>
                            {s.createdBy} · 基线 v{s.baseOntologyVersion}
                          </div>
                        </div>
                      );
                    })
                  )}
                </div>
              )}
            </div>
          </div>
        </aside>
      </div>

      {/* Create CoW Scenario Modal */}
      <Modal
        open={createOpen}
        onClose={() => setCreateOpen(false)}
        title="新建 Copy-on-Write 推演沙箱"
        subtitle={`基于当前主干本体 ${ontology.apiName} (v${ontology.version}) 创建独立隔离写入空间`}
        footer={
          <>
            <Button onClick={() => setCreateOpen(false)}>取消</Button>
            <Button variant="primary" onClick={() => void handleCreateScenario()}>
              创建并激活沙箱
            </Button>
          </>
        }
      >
        <div className="flex flex-col gap-3">
          <div>
            <FieldLabel required>沙箱名称</FieldLabel>
            <Input
              value={newScnName}
              onChange={(e) => setNewScnName(e.target.value)}
              placeholder="例如：新加坡港口拥堵应急改道方案"
              className="w-full"
            />
          </div>
          <div>
            <FieldLabel>业务推演说明</FieldLabel>
            <Input
              value={newScnDesc}
              onChange={(e) => setNewScnDesc(e.target.value)}
              placeholder="描述本次隔离修改的业务目标与预期指标影响..."
              className="w-full"
            />
          </div>
        </div>
      </Modal>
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
