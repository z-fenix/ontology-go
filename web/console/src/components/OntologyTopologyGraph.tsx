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
import { ArrowDown, ArrowRight, Eye, EyeOff, Focus, Maximize2, Network, Tag } from "lucide-react";
import { useEffect, useMemo, useState } from "react";
import { useTranslation } from "react-i18next";
import { Badge, Button, SegmentedControl } from "../design-system";
import { getCurrentLocale } from "../i18n";
import { resolveLabel } from "../i18n/ontology";
import type { CompiledOntology, LinkType, ObjectType } from "../types";

interface OntologyTopologyGraphProps {
  ontology: CompiledOntology;
  selectedObjectType: string;
  onSelectObjectType: (apiName: string) => void;
}

type ScopeMode = "full" | "focus";
type DirectionMode = "LR" | "TB";

function isLogObjectType(ot: ObjectType): boolean {
  return ot.apiName.endsWith("Log");
}

function cardinalityTag(lt: LinkType): string {
  const f = lt.from.cardinality === "ONE" ? "1" : "N";
  const t = lt.to.cardinality === "ONE" ? "1" : "N";
  return `${f}:${t}`;
}

/**
 * Compute a layered Sugiyama-style DAG layout with barycenter crossing minimization.
 * Keeps every ontology (4 nodes up to 35+ nodes) clean, balanced, and non-overlapping.
 */
function computeLayeredPositions(
  objects: ObjectType[],
  links: LinkType[],
  direction: DirectionMode,
): Map<string, { x: number; y: number }> {
  const pos = new Map<string, { x: number; y: number }>();
  const idSet = new Set(objects.map((o) => o.apiName));
  const outAdj = new Map<string, Set<string>>();
  const inAdj = new Map<string, Set<string>>();
  for (const o of objects) {
    outAdj.set(o.apiName, new Set());
    inAdj.set(o.apiName, new Set());
  }

  for (const l of links) {
    const u = l.from.objectType;
    const v = l.to.objectType;
    if (!idSet.has(u) || !idSet.has(v) || u === v) continue;
    outAdj.get(u)!.add(v);
    inAdj.get(v)!.add(u);
  }

  const connected = objects.filter((o) => outAdj.get(o.apiName)!.size > 0 || inAdj.get(o.apiName)!.size > 0);
  const isolated = objects.filter((o) => outAdj.get(o.apiName)!.size === 0 && inAdj.get(o.apiName)!.size === 0);

  // Assign topological layers via iterative Kahn longest-path with cycle breaking
  const layerOf = new Map<string, number>();
  const remaining = new Set(connected.map((o) => o.apiName));
  const inDeg = new Map<string, number>();
  for (const id of remaining) inDeg.set(id, inAdj.get(id)!.size);

  const topoOrder: string[] = [];
  while (remaining.size > 0) {
    const zeros = [...remaining]
      .filter((id) => (inDeg.get(id) ?? 0) === 0)
      .sort((a, b) => (outAdj.get(b)!.size - outAdj.get(a)!.size) || a.localeCompare(b));

    let batch = zeros;
    if (batch.length === 0) {
      // Break cycle deterministically by selecting highest out-degree node
      const pick = [...remaining].sort(
        (a, b) => (outAdj.get(b)!.size - inAdj.get(b)!.size) - (outAdj.get(a)!.size - inAdj.get(a)!.size) || a.localeCompare(b),
      )[0];
      batch = [pick];
    }

    for (const id of batch) {
      remaining.delete(id);
      topoOrder.push(id);
      // Compute longest predecessor layer + 1
      let maxPred = -1;
      for (const pred of inAdj.get(id)!) {
        const pl = layerOf.get(pred);
        if (pl !== undefined && pl > maxPred) maxPred = pl;
      }
      layerOf.set(id, maxPred + 1);
      for (const nxt of outAdj.get(id)!) {
        if (remaining.has(nxt)) {
          inDeg.set(nxt, Math.max(0, (inDeg.get(nxt) ?? 0) - 1));
        }
      }
    }
  }

  // Group into layers; split very tall layers (> 6 nodes) into sub-columns so the diagram stays compact
  const rawLayers = new Map<number, string[]>();
  for (const id of topoOrder) {
    const l = layerOf.get(id) ?? 0;
    if (!rawLayers.has(l)) rawLayers.set(l, []);
    rawLayers.get(l)!.push(id);
  }
  const layerKeys = [...rawLayers.keys()].sort((a, b) => a - b);
  const layers: string[][] = layerKeys.map((k) => rawLayers.get(k)!);

  // Two passes of barycenter ordering to minimize edge crossings
  const rankInLayer = new Map<string, number>();
  const refreshRanks = () => {
    layers.forEach((arr) => arr.forEach((id, idx) => rankInLayer.set(id, idx)));
  };
  refreshRanks();

  for (let pass = 0; pass < 3; pass++) {
    // Forward pass (sort by average predecessor position)
    for (let li = 1; li < layers.length; li++) {
      layers[li].sort((a, b) => {
        const avg = (id: string) => {
          const preds = [...inAdj.get(id)!].filter((p) => rankInLayer.has(p));
          if (preds.length === 0) return rankInLayer.get(id) ?? 0;
          return preds.reduce((s, p) => s + (rankInLayer.get(p) ?? 0), 0) / preds.length;
        };
        return avg(a) - avg(b) || a.localeCompare(b);
      });
      refreshRanks();
    }
    // Backward pass (sort by average successor position)
    for (let li = layers.length - 2; li >= 0; li--) {
      layers[li].sort((a, b) => {
        const avg = (id: string) => {
          const succs = [...outAdj.get(id)!].filter((s) => rankInLayer.has(s));
          if (succs.length === 0) return rankInLayer.get(id) ?? 0;
          return succs.reduce((s, c) => s + (rankInLayer.get(c) ?? 0), 0) / succs.length;
        };
        return avg(a) - avg(b) || a.localeCompare(b);
      });
      refreshRanks();
    }
  }

  // Split overly crowded layers (> 6 items) into clean adjacent visual columns
  const visualLayers: string[][] = [];
  for (const arr of layers) {
    if (arr.length <= 6) {
      visualLayers.push(arr);
    } else {
      const chunks = Math.ceil(arr.length / 5);
      const perChunk = Math.ceil(arr.length / chunks);
      for (let i = 0; i < arr.length; i += perChunk) {
        visualLayers.push(arr.slice(i, i + perChunk));
      }
    }
  }

  const maxLayerHeight = Math.max(1, ...visualLayers.map((l) => l.length));
  const COL_STEP_LR = 400;
  const ROW_STEP_LR = 148;
  const COL_STEP_TB = 280;
  const ROW_STEP_TB = 184;

  visualLayers.forEach((arr, li) => {
    if (direction === "LR") {
      const totalH = (maxLayerHeight - 1) * ROW_STEP_LR;
      const curH = (arr.length - 1) * ROW_STEP_LR;
      const startY = 48 + (totalH - curH) / 2;
      arr.forEach((id, ri) => {
        pos.set(id, { x: 48 + li * COL_STEP_LR, y: Math.round(startY + ri * ROW_STEP_LR) });
      });
    } else {
      const totalW = (maxLayerHeight - 1) * COL_STEP_TB;
      const curW = (arr.length - 1) * COL_STEP_TB;
      const startX = 48 + (totalW - curW) / 2;
      arr.forEach((id, ri) => {
        pos.set(id, { x: Math.round(startX + ri * COL_STEP_TB), y: 48 + li * ROW_STEP_TB });
      });
    }
  });

  // Place isolated entities cleanly in a dedicated bottom row
  if (isolated.length > 0) {
    const baseY =
      direction === "LR"
        ? 48 + maxLayerHeight * ROW_STEP_LR + 48
        : 48 + visualLayers.length * ROW_STEP_TB + 48;
    const perRow = Math.max(3, Math.min(5, visualLayers.length || 4));
    isolated.forEach((o, idx) => {
      const c = idx % perRow;
      const r = Math.floor(idx / perRow);
      pos.set(o.apiName, { x: 48 + c * 268, y: Math.round(baseY + r * 124) });
    });
  }

  return pos;
}

/**
 * Compute a zero-crossing 3-column hub-and-spoke layout focused on the selected entity:
 * Incoming upstream on the left, focus entity centered, outgoing downstream on the right.
 */
function computeFocusPositions(
  focusId: string,
  objects: ObjectType[],
  links: LinkType[],
  direction: DirectionMode,
): Map<string, { x: number; y: number }> {
  const pos = new Map<string, { x: number; y: number }>();
  const incoming: string[] = [];
  const outgoing: string[] = [];
  const seenIn = new Set<string>();
  const seenOut = new Set<string>();

  for (const l of links) {
    if (l.to.objectType === focusId && l.from.objectType !== focusId && !seenIn.has(l.from.objectType)) {
      seenIn.add(l.from.objectType);
      incoming.push(l.from.objectType);
    }
    if (l.from.objectType === focusId && l.to.objectType !== focusId && !seenOut.has(l.to.objectType)) {
      seenOut.add(l.to.objectType);
      outgoing.push(l.to.objectType);
    }
  }
  // Avoid placing the same entity in both columns; prefer outgoing if bidirectional
  const pureIn = incoming.filter((id) => !seenOut.has(id));
  const idSet = new Set(objects.map((o) => o.apiName));
  const left = pureIn.filter((id) => idSet.has(id));
  const right = outgoing.filter((id) => idSet.has(id));

  const maxSide = Math.max(1, left.length, right.length);
  if (direction === "LR") {
    const rowStep = 132;
    const centerY = 48 + ((maxSide - 1) * rowStep) / 2;
    pos.set(focusId, { x: 410, y: Math.round(centerY) });
    const leftStart = 48 + ((maxSide - left.length) * rowStep) / 2;
    left.forEach((id, i) => pos.set(id, { x: 48, y: Math.round(leftStart + i * rowStep) }));
    const rightStart = 48 + ((maxSide - right.length) * rowStep) / 2;
    right.forEach((id, i) => pos.set(id, { x: 772, y: Math.round(rightStart + i * rowStep) }));
  } else {
    const colStep = 264;
    const centerX = 48 + ((maxSide - 1) * colStep) / 2;
    pos.set(focusId, { x: Math.round(centerX), y: 230 });
    const topStart = 48 + ((maxSide - left.length) * colStep) / 2;
    left.forEach((id, i) => pos.set(id, { x: Math.round(topStart + i * colStep), y: 40 }));
    const botStart = 48 + ((maxSide - right.length) * colStep) / 2;
    right.forEach((id, i) => pos.set(id, { x: Math.round(botStart + i * colStep), y: 420 }));
  }

  return pos;
}

function AutoFitController({ triggerKey }: { triggerKey: string }) {
  const { fitView } = useReactFlow();
  useEffect(() => {
    const timer = window.setTimeout(() => {
      void fitView({ padding: 0.16, duration: 260, maxZoom: 1.05 });
    }, 40);
    return () => window.clearTimeout(timer);
  }, [triggerKey, fitView]);
  return null;
}

function FitButton() {
  const { fitView } = useReactFlow();
  const { t } = useTranslation();
  return (
    <Button
      size="xs"
      icon={<Maximize2 size={11} />}
      onClick={() => void fitView({ padding: 0.16, duration: 240, maxZoom: 1.05 })}
    >
      {t("ontology.fitView")}
    </Button>
  );
}

function TopologyCanvasInner({
  ontology,
  selectedObjectType,
  onSelectObjectType,
}: OntologyTopologyGraphProps) {
  const locale = getCurrentLocale();
  const isEn = locale === "en-US";
  const allObjects = useMemo(() => Object.values(ontology.objectTypes ?? {}), [ontology]);
  const allLinks = useMemo(() => Object.values(ontology.linkTypes ?? {}), [ontology]);
  const logCount = useMemo(() => allObjects.filter(isLogObjectType).length, [allObjects]);

  const [scope, setScope] = useState<ScopeMode>("full");
  const [direction, setDirection] = useState<DirectionMode>("LR");
  const [hideLogs, setHideLogs] = useState<boolean>(true);
  const [showAllLabels, setShowAllLabels] = useState<boolean>(false);

  const activeFocusId =
    selectedObjectType && ontology.objectTypes[selectedObjectType]
      ? selectedObjectType
      : allObjects.find((o) => !isLogObjectType(o))?.apiName ?? allObjects[0]?.apiName ?? "";

  const { visibleObjects, federatedTargets, visibleLinks, neighborIds } = useMemo(() => {
    const baseObjects = hideLogs ? allObjects.filter((o) => !isLogObjectType(o) || o.apiName === activeFocusId) : allObjects;
    const baseSet = new Set(baseObjects.map((o) => o.apiName));
    const baseLinks = allLinks.filter((l) =>
      l.targetOntology
        ? baseSet.has(l.from.objectType)
        : baseSet.has(l.from.objectType) && baseSet.has(l.to.objectType),
    );

    const fedTargetId = (l: LinkType) => `${l.targetOntology}::${l.to.objectType}`;
    const neighbors = new Set<string>([activeFocusId]);
    for (const l of baseLinks) {
      if (l.targetOntology) {
        if (l.from.objectType === activeFocusId) neighbors.add(fedTargetId(l));
      } else {
        if (l.from.objectType === activeFocusId) neighbors.add(l.to.objectType);
        if (l.to.objectType === activeFocusId) neighbors.add(l.from.objectType);
      }
    }

    const activeLinks =
      scope === "focus" && activeFocusId
        ? baseLinks.filter((l) =>
            l.targetOntology
              ? l.from.objectType === activeFocusId
              : l.from.objectType === activeFocusId || l.to.objectType === activeFocusId,
          )
        : baseLinks;

    const fedMap = new Map<string, { id: string; targetOntology: string; apiName: string; displayName: string; primaryKey: string; propCount: number }>();
    for (const l of activeLinks) {
      if (!l.targetOntology) continue;
      const fid = fedTargetId(l);
      if (fedMap.has(fid)) continue;
      const meta = ontology.importedObjectTypes?.[`${l.targetOntology}.${l.to.objectType}`];
      fedMap.set(fid, {
        id: fid,
        targetOntology: l.targetOntology,
        apiName: l.to.objectType,
        displayName: meta ? resolveLabel(meta, locale, l.to.objectType) : l.to.objectType,
        primaryKey: meta?.primaryKey || "id",
        propCount: meta ? (meta.propertyOrder?.length ?? Object.keys(meta.properties ?? {}).length) : 0,
      });
    }

    if (scope === "focus" && activeFocusId) {
      return {
        visibleObjects: baseObjects.filter((o) => neighbors.has(o.apiName)),
        federatedTargets: [...fedMap.values()],
        visibleLinks: activeLinks,
        neighborIds: neighbors,
      };
    }

    return {
      visibleObjects: baseObjects,
      federatedTargets: [...fedMap.values()],
      visibleLinks: activeLinks,
      neighborIds: neighbors,
    };
  }, [allObjects, allLinks, hideLogs, scope, activeFocusId, ontology.importedObjectTypes, locale]);

  const { nodes, edges } = useMemo(() => {
    const layoutObjects: ObjectType[] = [
      ...visibleObjects,
      ...federatedTargets.map((f) => ({
        apiName: f.id,
        displayName: f.displayName,
        primaryKey: f.primaryKey,
        properties: {},
        propertyOrder: [],
      })),
    ];
    const layoutLinks: LinkType[] = visibleLinks.map((l) =>
      l.targetOntology
        ? { ...l, to: { ...l.to, objectType: `${l.targetOntology}::${l.to.objectType}` } }
        : l,
    );

    const positions =
      scope === "focus" && activeFocusId
        ? computeFocusPositions(activeFocusId, layoutObjects, layoutLinks, direction)
        : computeLayeredPositions(layoutObjects, layoutLinks, direction);

    const sourcePos = direction === "LR" ? Position.Right : Position.Bottom;
    const targetPos = direction === "LR" ? Position.Left : Position.Top;

    // Count links per entity for card metadata
    const linkCountMap = new Map<string, number>();
    for (const l of layoutLinks) {
      linkCountMap.set(l.from.objectType, (linkCountMap.get(l.from.objectType) ?? 0) + 1);
      if (l.to.objectType !== l.from.objectType) {
        linkCountMap.set(l.to.objectType, (linkCountMap.get(l.to.objectType) ?? 0) + 1);
      }
    }

    const rfNodes: Node[] = visibleObjects.map((ot) => {
      const p = positions.get(ot.apiName) ?? { x: 48, y: 48 };
      const isFocus = ot.apiName === activeFocusId;
      const isNeighbor = neighborIds.has(ot.apiName);
      const isLog = isLogObjectType(ot);
      const propCount = (ot.propertyOrder ?? Object.keys(ot.properties ?? {})).length;
      const deg = linkCountMap.get(ot.apiName) ?? 0;
      const hasGeo = Object.values(ot.properties ?? {}).some((pr) => pr.type?.base === "geopoint");
      const accentTop = isFocus
        ? "var(--accent)"
        : isLog
          ? "var(--text-faint)"
          : ot.virtual
            ? "var(--ai)"
            : "var(--success)";

      const displayName = resolveLabel(ot, locale, ot.apiName);
      return {
        id: ot.apiName,
        position: p,
        sourcePosition: sourcePos,
        targetPosition: targetPos,
        data: {
          label: (
            <div className="text-left select-none" onClick={() => onSelectObjectType(ot.apiName)}>
              <div className="flex items-center justify-between gap-1.5 mb-0.5">
                <strong className="text-[12.5px] truncate" style={{ color: "var(--text-primary)" }}>
                  {displayName}
                </strong>
                <span
                  className="rounded-full px-1.5 py-0 text-[10px] font-mono-num font-semibold shrink-0"
                  style={{
                    background: isFocus ? "var(--accent-soft)" : "var(--bg-surface-muted)",
                    color: isFocus ? "var(--accent-text)" : "var(--text-muted)",
                  }}
                >
                  {isEn ? `${propCount}p·${deg}e` : `${propCount}属性·${deg}边`}
                </span>
              </div>
              <div className="font-mono-num text-[10.5px] truncate mb-1" style={{ color: "var(--text-muted)" }}>
                {ot.apiName}
              </div>
              <div className="font-mono-num text-[10.5px] truncate" style={{ color: "var(--text-muted)" }}>
                PK {ot.primaryKey}
                {ot.primaryKeyStrategy?.strategy && ot.primaryKeyStrategy.strategy !== "manual"
                  ? ` (${ot.primaryKeyStrategy.strategy})`
                  : ""}
                {hasGeo ? " · PostGIS" : ""}
                {ot.datasources && ot.datasources.length > 1
                  ? isEn
                    ? ` · ${ot.datasources.length} sources`
                    : ` · ${ot.datasources.length}源融合`
                  : ""}
                {isLog ? (isEn ? " · Log" : " · 日志") : ot.virtual ? (isEn ? " · Virtual" : " · 虚拟") : ""}
              </div>
            </div>
          ),
        },
        style: {
          width: 220,
          background: "var(--bg-surface)",
          color: "var(--text-primary)",
          border: isFocus ? "1.5px solid var(--accent)" : "1px solid var(--border-subtle)",
          borderTop: `3px solid ${accentTop}`,
          borderRadius: 10,
          boxShadow: isFocus ? "0 0 0 3px var(--accent-soft), var(--shadow-sm)" : "var(--shadow-xs)",
          padding: "8px 11px",
          opacity: scope === "full" && activeFocusId && !isNeighbor ? 0.58 : 1,
          transition: "opacity 160ms ease, box-shadow 160ms ease, border-color 160ms ease",
          cursor: "pointer",
        },
      };
    });

    for (const fed of federatedTargets) {
      const p = positions.get(fed.id) ?? { x: 320, y: 48 };
      const isNeighbor = neighborIds.has(fed.id);
      const deg = linkCountMap.get(fed.id) ?? 1;
      rfNodes.push({
        id: fed.id,
        position: p,
        sourcePosition: sourcePos,
        targetPosition: targetPos,
        data: {
          label: (
            <div
              className="text-left select-none"
              data-testid={`federated-node-${fed.targetOntology}-${fed.apiName}`}
            >
              <div className="flex items-center justify-between gap-1.5 mb-0.5">
                <strong className="text-[12.5px] truncate" style={{ color: "var(--text-primary)" }}>
                  {fed.displayName}
                </strong>
                <span
                  className="rounded-full px-1.5 py-0 text-[10px] font-mono-num font-semibold shrink-0"
                  style={{
                    background: "var(--bg-surface)",
                    color: "var(--ai, var(--accent))",
                  }}
                >
                  {isEn ? `RO · ${fed.targetOntology}` : `联邦 · ${fed.targetOntology}`}
                </span>
              </div>
              <div className="font-mono-num text-[10.5px] truncate mb-1" style={{ color: "var(--text-muted)" }}>
                {fed.targetOntology}.{fed.apiName}
              </div>
              <div className="font-mono-num text-[10.5px] truncate" style={{ color: "var(--text-muted)" }}>
                PK {fed.primaryKey} · {isEn ? `${fed.propCount}p·${deg}e` : `${fed.propCount}属性·${deg}边`}
              </div>
            </div>
          ),
        },
        style: {
          width: 228,
          background: "var(--bg-surface-muted)",
          color: "var(--text-primary)",
          border: "1.5px dashed var(--ai, var(--accent))",
          borderTop: "3px solid var(--ai, var(--accent))",
          borderRadius: 10,
          boxShadow: "var(--shadow-xs)",
          padding: "8px 11px",
          opacity: scope === "full" && activeFocusId && !isNeighbor ? 0.65 : 1,
        },
      });
    }

    // Deduplicate parallel edge label offset / clean smoothstep routing
    const rfEdges: Edge[] = visibleLinks.map((lt) => {
      const targetNodeId = lt.targetOntology ? `${lt.targetOntology}::${lt.to.objectType}` : lt.to.objectType;
      const isConnected =
        Boolean(activeFocusId) &&
        (lt.from.objectType === activeFocusId || (!lt.targetOntology && lt.to.objectType === activeFocusId));
      const shouldShowLabel = scope === "focus" || showAllLabels || isConnected || visibleLinks.length <= 8;
      const edgeName = resolveLabel(lt, locale, lt.from.apiName || lt.apiName);
      const viaTag = lt.viaObjectType
        ? isEn
          ? ` · via ${lt.viaObjectType.objectType}`
          : ` · 经由 ${lt.viaObjectType.objectType}`
        : lt.targetOntology
          ? isEn
            ? ` · ${lt.targetOntology} (RO)`
            : ` · 联邦:${lt.targetOntology}`
          : "";
      const shortLabel = `${edgeName} (${cardinalityTag(lt)})${viaTag}`;

      return {
        id: `${lt.apiName}:${lt.from.objectType}->${targetNodeId}`,
        source: lt.from.objectType,
        target: targetNodeId,
        type: "smoothstep",
        animated: isConnected,
        label: shouldShowLabel ? shortLabel : undefined,
        zIndex: isConnected ? 10 : 1,
        style: {
          stroke: lt.targetOntology ? "var(--ai, var(--accent))" : isConnected ? "var(--accent)" : lt.viaObjectType ? "var(--ai)" : "var(--border-strong)",
          strokeWidth: isConnected ? 2.2 : lt.targetOntology || lt.viaObjectType ? 1.6 : 1.25,
          strokeDasharray: lt.targetOntology ? "5 3" : lt.viaObjectType ? "6 3" : undefined,
          opacity: scope === "full" && activeFocusId && !isConnected ? 0.35 : 0.92,
        },
        labelStyle: {
          fill: isConnected ? "var(--accent-text)" : "var(--text-secondary)",
          fontSize: 10.5,
          fontWeight: isConnected ? 600 : 500,
          fontFamily: "var(--font-mono)",
        },
        labelBgStyle: {
          fill: isConnected ? "var(--accent-soft)" : "var(--bg-surface)",
          fillOpacity: 0.95,
          stroke: isConnected ? "var(--accent-border)" : "var(--border-subtle)",
          strokeWidth: 1,
        },
        labelBgPadding: [6, 3] as [number, number],
        labelBgBorderRadius: 6,
        markerEnd: {
          type: MarkerType.ArrowClosed,
          width: 15,
          height: 15,
          color: lt.targetOntology ? "var(--ai, var(--accent))" : isConnected ? "var(--accent)" : "var(--border-strong)",
        },
      };
    });

    return { nodes: rfNodes, edges: rfEdges };
  }, [visibleObjects, federatedTargets, visibleLinks, scope, activeFocusId, direction, neighborIds, showAllLabels, onSelectObjectType, locale, isEn]);

  const fitTrigger = `${ontology.apiName}:${scope}:${direction}:${hideLogs}:${scope === "focus" ? activeFocusId : ""}`;

  return (
    <div
      className="relative dot-grid-canvas rounded-[10px] border overflow-hidden"
      style={{
        height: "calc(100vh - 178px)",
        minHeight: 520,
        borderColor: "var(--border-subtle)",
        boxShadow: "var(--shadow-xs)",
      }}
    >
      {/* Top Floating Layout & Filter Toolbar */}
      <div
        className="absolute top-3 left-3 right-3 z-10 flex items-center justify-between gap-2 flex-wrap pointer-events-none"
      >
        <div
          className="pointer-events-auto flex items-center gap-2 flex-wrap rounded-[10px] border px-2.5 py-1.5"
          style={{
            background: "var(--bg-surface)",
            borderColor: "var(--border-subtle)",
            boxShadow: "var(--shadow-sm)",
          }}
        >
          <SegmentedControl
            value={scope}
            onChange={setScope}
            options={[
              { value: "full", label: isEn ? "Full Hierarchy" : "全景层级拓扑", icon: <Network size={12} /> },
              { value: "focus", label: isEn ? "1-Hop Focus" : "聚焦当前实体", icon: <Focus size={12} /> },
            ]}
          />

          <SegmentedControl
            value={direction}
            onChange={setDirection}
            options={[
              { value: "LR", label: isEn ? "Left→Right" : "左→右", icon: <ArrowRight size={11} /> },
              { value: "TB", label: isEn ? "Top→Down" : "上→下", icon: <ArrowDown size={11} /> },
            ]}
          />

          {logCount > 0 && (
            <Button
              size="xs"
              variant={hideLogs ? "primary" : "default"}
              icon={hideLogs ? <EyeOff size={11} /> : <Eye size={11} />}
              onClick={() => setHideLogs((v) => !v)}
            >
              {hideLogs
                ? isEn
                  ? `${logCount} Logs Hidden`
                  : `已隐藏 ${logCount} 个日志对象`
                : isEn
                  ? `Showing All (${logCount} Logs)`
                  : `显示全部含日志 (${logCount})`}
            </Button>
          )}

          {scope === "full" && visibleLinks.length > 8 && (
            <Button
              size="xs"
              variant={showAllLabels ? "primary" : "default"}
              icon={<Tag size={11} />}
              onClick={() => setShowAllLabels((v) => !v)}
            >
              {showAllLabels
                ? isEn
                  ? "All Edge Labels"
                  : "全部关系标签"
                : isEn
                  ? "Selected Only"
                  : "仅选中实体标签"}
            </Button>
          )}
        </div>

        <div
          className="pointer-events-auto flex items-center gap-2 rounded-[10px] border px-2.5 py-1.5"
          style={{
            background: "var(--bg-surface)",
            borderColor: "var(--border-subtle)",
            boxShadow: "var(--shadow-sm)",
          }}
        >
          <Badge tone="blue" mono>
            {isEn
              ? `${visibleObjects.length} Entities · ${visibleLinks.length} Links`
              : `${visibleObjects.length} 实体 · ${visibleLinks.length} 关系`}
          </Badge>
          <FitButton />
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
          <span className="inline-block h-2 w-2 rounded-full" style={{ background: "var(--accent)" }} />
          {isEn ? "Selected" : "当前选中"} ({resolveLabel(ontology.objectTypes[activeFocusId], locale, activeFocusId)})
        </span>
        <span className="flex items-center gap-1.5">
          <span className="inline-block h-2 w-2 rounded-full" style={{ background: "var(--success)" }} />
          {isEn ? "Core Object" : "核心业务对象"}
        </span>
        <span className="flex items-center gap-1.5">
          <span className="inline-block h-2 w-2 rounded-full" style={{ background: "var(--ai)" }} />
          {isEn ? "Virtual" : "虚拟对象"}
        </span>
        {!hideLogs && logCount > 0 && (
          <span className="flex items-center gap-1.5">
            <span className="inline-block h-2 w-2 rounded-full" style={{ background: "var(--text-faint)" }} />
            {isEn ? "Action Log" : "日志对象"}
          </span>
        )}
      </div>

      <ReactFlow
        nodes={nodes}
        edges={edges}
        fitView
        fitViewOptions={{ padding: 0.16, maxZoom: 1.05 }}
        minZoom={0.2}
        maxZoom={1.8}
        nodesDraggable
        onNodeClick={(_, node) => onSelectObjectType(node.id)}
      >
        <AutoFitController triggerKey={fitTrigger} />
        <Background gap={20} size={1} />
        <Controls showInteractive={false} />
        <MiniMap
          pannable
          zoomable
          nodeColor={(n) => (n.id === activeFocusId ? "#2563eb" : "#94a3b8")}
          maskColor="rgba(15, 23, 42, 0.06)"
        />
      </ReactFlow>
    </div>
  );
}

export function OntologyTopologyGraph(props: OntologyTopologyGraphProps) {
  return (
    <ReactFlowProvider>
      <TopologyCanvasInner {...props} />
    </ReactFlowProvider>
  );
}
