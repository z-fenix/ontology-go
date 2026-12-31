import {
  Bookmark,
  Clock,
  Network,
  Pause,
  Play,
  Plus,
  Route,
  Save,
  Search,
  Sparkles,
  Trash2,
} from "lucide-react";
import { useCallback, useEffect, useMemo, useState } from "react";
import { useTranslation } from "react-i18next";
import {
  analyzeGraphTopology,
  createVertexGraphView,
  deleteVertexGraphView,
  findGraphShortestPath,
  getGraphTimeline,
  listVertexGraphViews,
  matchGraphMotifs,
  propagateGraph,
  type SessionConfig,
} from "../api";
import {
  Badge,
  Button,
  Callout,
  Input,
  SegmentedControl,
  Select,
  useToast,
} from "../design-system";
import { getCurrentLocale } from "../i18n";
import { resolveLabel, translateApiError } from "../i18n/ontology";
import type {
  CompiledOntology,
  GraphAnalyticsResult,
  GraphMotifHop,
  GraphMotifResult,
  GraphPropagateResult,
  GraphTimelineResult,
  ObjectView,
  ShortestPathResult,
  VertexGraphView,
} from "../types";

export interface VertexGraphAnalyticsBarProps {
  ontology: CompiledOntology;
  session: SessionConfig;
  graphObjects: Record<string, ObjectView>;
  graphEdges: Array<{ id: string; source: string; target: string; label: string; isOverlay?: boolean }>;
  onLoadPathToCanvas: (res: ShortestPathResult) => void;
  onRestoreGraphView: (view: VertexGraphView) => void;
  onPropagationResult?: (res: GraphPropagateResult) => void;
}

export function VertexGraphAnalyticsBar({
  ontology,
  session,
  graphObjects,
  graphEdges,
  onLoadPathToCanvas,
  onRestoreGraphView,
  onPropagationResult,
}: VertexGraphAnalyticsBarProps) {
  const { t } = useTranslation();
  const locale = getCurrentLocale();
  const { toast } = useToast();

  const objectTypeNames = useMemo(
    () => Object.keys(ontology.objectTypes).filter((k) => !k.endsWith("Log")).sort(),
    [ontology],
  );

  const [openTab, setOpenTab] = useState<"" | "path" | "topology" | "motifs" | "timeline" | "views" | "propagate">("");

  // Graph Topology Analytics state
  const [topoSeedType, setTopoSeedType] = useState(objectTypeNames[0] || "");
  const [topoSeedPk, setTopoSeedPk] = useState("");
  const [topoMaxHops, setTopoMaxHops] = useState(3);
  const [topoWeightProperty, setTopoWeightProperty] = useState("");
  const [topoDirected, setTopoDirected] = useState(false);
  const [topoCompareBaseline, setTopoCompareBaseline] = useState(true);
  const [topoBusy, setTopoBusy] = useState(false);
  const [topoResult, setTopoResult] = useState<GraphAnalyticsResult | null>(null);

  // Structural Motif Query state
  interface MotifHopDraft {
    fromType: string;
    link: string;
    direction: "OUTBOUND" | "INBOUND" | "ANY";
    toType: string;
    filterField: string;
    filterVal: string;
  }
  const navOptionsForType = useCallback(
    (ot: string): Array<{ nav: string; targetType: string }> => {
      const out: Array<{ nav: string; targetType: string }> = [];
      for (const lt of Object.values(ontology.linkTypes ?? {})) {
        if (lt.from.objectType === ot && lt.from.apiName) {
          out.push({ nav: lt.from.apiName, targetType: lt.to.objectType });
        }
        if (lt.to.objectType === ot && lt.to.apiName) {
          out.push({ nav: lt.to.apiName, targetType: lt.from.objectType });
        }
      }
      return out.sort((a, b) => a.nav.localeCompare(b.nav));
    },
    [ontology.linkTypes],
  );
  const [motifHops, setMotifHops] = useState<MotifHopDraft[]>(() => {
    const startType = objectTypeNames[0] || "";
    const firstNav = navOptionsForType(startType)[0];
    return [
      {
        fromType: startType,
        link: firstNav?.nav || "",
        direction: "ANY",
        toType: firstNav?.targetType || objectTypeNames[Math.min(1, objectTypeNames.length - 1)] || startType,
        filterField: "",
        filterVal: "",
      },
    ];
  });
  const [motifBusy, setMotifBusy] = useState(false);
  const [motifResult, setMotifResult] = useState<GraphMotifResult | null>(null);

  // Shortest path state
  const [fromType, setFromType] = useState(objectTypeNames[0] || "");
  const [fromPk, setFromPk] = useState("");
  const [toType, setToType] = useState(objectTypeNames[Math.min(1, objectTypeNames.length - 1)] || objectTypeNames[0] || "");
  const [toPk, setToPk] = useState("");
  const [maxHops, setMaxHops] = useState(4);
  const [pathWeightProperty, setPathWeightProperty] = useState("");
  const [pathLoading, setPathLoading] = useState(false);
  const [pathResult, setPathResult] = useState<ShortestPathResult | null>(null);

  // Timeline playback state
  const [timelineLoading, setTimelineLoading] = useState(false);
  const [timeline, setTimeline] = useState<GraphTimelineResult | null>(null);
  const [frameIdx, setFrameIdx] = useState(0);
  const [playing, setPlaying] = useState(false);

  // Persisted Graph Views state
  const [views, setViews] = useState<VertexGraphView[]>([]);
  const [viewName, setViewName] = useState("");
  const [viewVis, setViewVis] = useState<"PRIVATE" | "SHARED" | "ORG">("PRIVATE");
  const [savingView, setSavingView] = useState(false);

  // CoW Scenario What-If Graph Propagation state
  const [propSeedType, setPropSeedType] = useState(objectTypeNames[0] || "");
  const [propSeedPk, setPropSeedPk] = useState("");
  const [propSeedProp, setPropSeedProp] = useState("");
  const [propSeedVal, setPropSeedVal] = useState("");
  const [propLinkNav, setPropLinkNav] = useState("");
  const [propTargetProp, setPropTargetProp] = useState("");
  const [propExpr, setPropExpr] = useState("");
  const [propCond, setPropCond] = useState("");
  const [propMaxHops, setPropMaxHops] = useState(2);
  const [propBusy, setPropBusy] = useState(false);
  const [propResult, setPropResult] = useState<GraphPropagateResult | null>(null);

  const propSeedOT = ontology.objectTypes?.[propSeedType];
  const propSeedEditableProps = useMemo(
    () =>
      (propSeedOT?.propertyOrder ?? Object.keys(propSeedOT?.properties ?? {})).filter(
        (p) => p !== propSeedOT?.primaryKey && !propSeedOT?.properties?.[p]?.derived,
      ),
    [propSeedOT],
  );
  const propNavOptions = useMemo(() => {
    const out: Array<{ nav: string; targetType: string }> = [];
    for (const lt of Object.values(ontology.linkTypes ?? {})) {
      if (lt.from.objectType === propSeedType && lt.from.apiName) {
        out.push({ nav: lt.from.apiName, targetType: lt.to.objectType });
      }
      if (lt.to.objectType === propSeedType && lt.to.apiName) {
        out.push({ nav: lt.to.apiName, targetType: lt.from.objectType });
      }
    }
    return out.sort((a, b) => a.nav.localeCompare(b.nav));
  }, [ontology.linkTypes, propSeedType]);

  const activeNavTargetType = propNavOptions.find((n) => n.nav === propLinkNav)?.targetType || "";
  const propTargetOT = activeNavTargetType ? ontology.objectTypes?.[activeNavTargetType] : undefined;
  const propTargetEditableProps = useMemo(
    () =>
      (propTargetOT?.propertyOrder ?? Object.keys(propTargetOT?.properties ?? {})).filter(
        (p) => p !== propTargetOT?.primaryKey && !propTargetOT?.properties?.[p]?.derived,
      ),
    [propTargetOT],
  );

  useEffect(() => {
    const keys = Object.keys(graphObjects);
    if (!propSeedPk && keys.length > 0) {
      const [st, sp] = keys[0].split(":");
      if (st && sp) {
        setPropSeedType(st);
        setPropSeedPk(sp);
      }
    }
  }, [graphObjects, propSeedPk]);

  useEffect(() => {
    if (!propSeedEditableProps.includes(propSeedProp)) {
      setPropSeedProp(propSeedEditableProps[0] || "");
    }
  }, [propSeedEditableProps, propSeedProp]);

  useEffect(() => {
    if (!propNavOptions.some((n) => n.nav === propLinkNav)) {
      setPropLinkNav(propNavOptions[0]?.nav || "");
    }
  }, [propNavOptions, propLinkNav]);

  useEffect(() => {
    if (!propTargetEditableProps.includes(propTargetProp)) {
      const nextProp = propTargetEditableProps[0] || "";
      setPropTargetProp(nextProp);
      if (nextProp && !propExpr) {
        const pt = propTargetOT?.properties?.[nextProp]?.type?.base;
        setPropExpr(pt === "string" ? "'AT_RISK'" : "95.0");
      }
    }
  }, [propTargetEditableProps, propTargetProp, propTargetOT, propExpr]);

  const handleRunPropagation = async (applyToScenario: boolean) => {
    if (!session.scenarioId || !propSeedType || !propSeedPk.trim() || !propSeedProp || !propLinkNav || !propTargetProp || !propExpr.trim()) {
      return;
    }
    setPropBusy(true);
    try {
      const base = propSeedOT?.properties?.[propSeedProp]?.type?.base;
      let parsedSeedVal: unknown = propSeedVal;
      if (base === "integer" || base === "long" || base === "double" || base === "decimal") {
        const n = Number(propSeedVal);
        if (!Number.isNaN(n)) parsedSeedVal = n;
      } else if (base === "boolean") {
        parsedSeedVal = propSeedVal === "true";
      }
      const res = await propagateGraph(session, {
        scenarioId: session.scenarioId,
        maxHops: propMaxHops,
        applyToScenario,
        seedOverrides: [
          {
            objectType: propSeedType,
            pk: propSeedPk.trim(),
            overrides: { [propSeedProp]: parsedSeedVal },
          },
        ],
        rules: [
          {
            fromType: propSeedType,
            linkNav: propLinkNav,
            condition: propCond.trim() || undefined,
            setExpressions: { [propTargetProp]: propExpr.trim() },
          },
        ],
      });
      setPropResult(res);
      onPropagationResult?.(res);
      toast(applyToScenario ? t("vertexPropagate.appliedToast") : t("vertexPropagate.dryRunToast"), {
        tone: "success",
      });
    } catch (e) {
      toast(translateApiError(e, t), { tone: "danger" });
    } finally {
      setPropBusy(false);
    }
  };

  useEffect(() => {
    const keys = Object.keys(graphObjects);
    if (!fromPk && keys.length > 0) {
      const [ft, fp] = keys[0].split(":");
      if (ft && fp) {
        setFromType(ft);
        setFromPk(fp);
      }
    }
    if (!toPk && keys.length > 1) {
      const [tt, tp] = keys[1].split(":");
      if (tt && tp) {
        setToType(tt);
        setToPk(tp);
      }
    }
  }, [graphObjects, fromPk, toPk]);

  const loadViews = useCallback(async () => {
    try {
      const list = await listVertexGraphViews(session);
      setViews(list);
    } catch {
      // ignore initial list failure
    }
  }, [session]);

  useEffect(() => {
    if (openTab === "views") {
      void loadViews();
    }
  }, [openTab, loadViews]);

  useEffect(() => {
    if (!playing || !timeline || timeline.events.length === 0) return;
    const timer = window.setInterval(() => {
      setFrameIdx((prev) => {
        if (prev + 1 >= timeline.events.length) {
          setPlaying(false);
          return prev;
        }
        return prev + 1;
      });
    }, 1100);
    return () => window.clearInterval(timer);
  }, [playing, timeline]);

  const handleFindPath = async () => {
    if (!fromType || !fromPk.trim() || !toType || !toPk.trim()) return;
    setPathLoading(true);
    try {
      const res = await findGraphShortestPath(session, {
        from: { objectType: fromType, pk: fromPk.trim() },
        to: { objectType: toType, pk: toPk.trim() },
        maxHops,
        ...(pathWeightProperty.trim() ? { weightProperty: pathWeightProperty.trim() } : {}),
      });
      setPathResult(res);
    } catch (e) {
      toast(translateApiError(e, t), { tone: "danger" });
    } finally {
      setPathLoading(false);
    }
  };

  const handleRunTopology = async () => {
    const canvasSeeds = Object.values(graphObjects).map((o) => ({ objectType: o.type, pk: o.pk }));
    const explicitSeed =
      topoSeedType && topoSeedPk.trim()
        ? [{ objectType: topoSeedType, pk: topoSeedPk.trim() }]
        : null;
    const useObjectSet = !explicitSeed && Boolean(topoSeedType);
    if (!explicitSeed && !useObjectSet && canvasSeeds.length === 0) return;
    setTopoBusy(true);
    try {
      const res = await analyzeGraphTopology(session, {
        ...(explicitSeed
          ? { seeds: explicitSeed }
          : useObjectSet
            ? { objectSet: { base: { objectType: topoSeedType } } }
            : { seeds: canvasSeeds.slice(0, 12) }),
        maxHops: topoMaxHops,
        algorithms: ["pagerank", "degree", "betweenness", "components"],
        directed: topoDirected,
        ...(topoWeightProperty.trim() ? { weightProperty: topoWeightProperty.trim() } : {}),
        compareBaseline: Boolean(session.scenarioId) && topoCompareBaseline,
        ...(session.scenarioId ? { scenarioId: session.scenarioId } : {}),
      });
      setTopoResult(res);
    } catch (e) {
      toast(translateApiError(e, t), { tone: "danger" });
    } finally {
      setTopoBusy(false);
    }
  };

  const handleRunMotifs = async () => {
    const validHops: GraphMotifHop[] = motifHops
      .filter((h) => h.fromType && h.link && h.toType)
      .map((h) => ({
        fromType: h.fromType,
        link: h.link,
        direction: h.direction,
        toType: h.toType,
        ...(h.filterField && h.filterVal.trim()
          ? { nodeWhere: { eq: { field: h.filterField, value: h.filterVal.trim() } } }
          : {}),
      }));
    if (validHops.length === 0) return;
    const canvasSeeds = Object.values(graphObjects)
      .filter((o) => o.type === validHops[0].fromType)
      .map((o) => ({ objectType: o.type, pk: o.pk }));
    setMotifBusy(true);
    try {
      const res = await matchGraphMotifs(session, {
        ...(canvasSeeds.length > 0 ? { seeds: canvasSeeds } : {}),
        hops: validHops,
        limit: 25,
        ...(session.scenarioId ? { scenarioId: session.scenarioId } : {}),
      });
      setMotifResult(res);
    } catch (e) {
      toast(translateApiError(e, t), { tone: "danger" });
    } finally {
      setMotifBusy(false);
    }
  };

  const handleLoadTimeline = async () => {
    const nodes = Object.values(graphObjects).map((o) => ({ objectType: o.type, pk: o.pk }));
    if (nodes.length === 0) {
      setTimeline({ events: [], nodeCount: 0, ontologyVersion: ontology.version || 1 });
      return;
    }
    setTimelineLoading(true);
    setPlaying(false);
    try {
      const res = await getGraphTimeline(session, { nodes });
      setTimeline(res);
      setFrameIdx(Math.max(0, res.events.length - 1));
    } catch (e) {
      toast(translateApiError(e, t), { tone: "danger" });
    } finally {
      setTimelineLoading(false);
    }
  };

  const handleSaveView = async () => {
    if (!viewName.trim()) return;
    setSavingView(true);
    try {
      await createVertexGraphView(session, {
        name: viewName.trim(),
        visibility: viewVis,
        state: {
          nodes: Object.values(graphObjects).map((o) => ({
            objectType: o.type,
            pk: o.pk,
            version: o.version,
          })),
          edges: graphEdges,
        },
      });
      setViewName("");
      toast(t("vertexGraph.toastViewSaved"), { tone: "success" });
      await loadViews();
    } catch (e) {
      toast(translateApiError(e, t), { tone: "danger" });
    } finally {
      setSavingView(false);
    }
  };

  const handleDeleteView = async (viewId: string) => {
    try {
      await deleteVertexGraphView(session, viewId);
      toast(t("vertexGraph.toastViewDeleted"), { tone: "success" });
      await loadViews();
    } catch (e) {
      toast(translateApiError(e, t), { tone: "danger" });
    }
  };

  const currentFrame = timeline && timeline.events.length > 0 ? timeline.events[Math.min(frameIdx, timeline.events.length - 1)] : null;

  return (
    <div
      className="px-5 py-2 border-b shrink-0 flex flex-col gap-2"
      style={{ background: "var(--bg-subtle)", borderColor: "var(--border-subtle)" }}
      data-testid="vertex-graph-analytics-bar"
    >
      <div className="flex items-center justify-between gap-2 flex-wrap">
        <span className="text-[12px] font-medium" style={{ color: "var(--text-secondary)" }}>
          {t("vertexGraph.toolbarTitle")}
        </span>
        <SegmentedControl
          value={openTab}
          onChange={(v) => setOpenTab(v === openTab ? "" : (v as "" | "path" | "topology" | "motifs" | "timeline" | "views" | "propagate"))}
          options={[
            { value: "path", label: t("vertexGraph.tabShortestPath"), icon: <Route size={12} />, testId: "vertex-analytics-tab-path" },
            { value: "topology", label: t("vertexTopology.tabTopology"), icon: <Network size={12} />, testId: "vertex-topology-tab" },
            { value: "motifs", label: t("vertexTopology.tabMotifs"), icon: <Search size={12} />, testId: "vertex-motifs-tab" },
            { value: "timeline", label: t("vertexGraph.tabTimeline"), icon: <Clock size={12} />, testId: "vertex-analytics-tab-timeline" },
            { value: "propagate", label: t("vertexPropagate.tabLabel"), icon: <Sparkles size={12} />, testId: "vertex-analytics-tab-propagate" },
            { value: "views", label: t("vertexGraph.tabSavedViews"), icon: <Bookmark size={12} />, testId: "vertex-analytics-tab-views" },
          ]}
        />
      </div>

      {openTab === "topology" && (
        <div
          className="rounded-lg border p-3 flex flex-col gap-2.5"
          style={{ background: "var(--bg-surface)", borderColor: "var(--border-subtle)" }}
          data-testid="vertex-topology-panel"
        >
          <div className="grid grid-cols-12 gap-2 items-end">
            <div className="col-span-3 min-w-0">
              <div className="text-[11px] mb-1 truncate" style={{ color: "var(--text-muted)" }}>
                {t("vertexTopology.seedTypeLabel")}
              </div>
              <Select value={topoSeedType} onChange={(e) => setTopoSeedType(e.target.value)} className="w-full h-8 text-[12px]">
                {objectTypeNames.map((n) => (
                  <option key={n} value={n}>{resolveLabel(ontology.objectTypes[n], locale, n)}</option>
                ))}
              </Select>
            </div>
            <div className="col-span-3 min-w-0">
              <div className="text-[11px] mb-1 truncate" style={{ color: "var(--text-muted)" }}>
                {t("vertexTopology.seedPkLabel")}
              </div>
              <Input
                value={topoSeedPk}
                onChange={(e) => setTopoSeedPk(e.target.value)}
                placeholder={Object.values(graphObjects)[0]?.pk || "PK"}
                className="w-full h-8 text-[12px]"
                data-testid="vertex-topology-seed-pk"
              />
            </div>
            <div className="col-span-2 min-w-0">
              <div className="text-[11px] mb-1 truncate" style={{ color: "var(--text-muted)" }}>
                {t("vertexTopology.maxHopsLabel")}
              </div>
              <Select value={String(topoMaxHops)} onChange={(e) => setTopoMaxHops(Number(e.target.value))} className="w-full h-8 text-[12px]">
                {[1, 2, 3, 4, 5].map((n) => (
                  <option key={n} value={String(n)}>{n}</option>
                ))}
              </Select>
            </div>
            <div className="col-span-2 min-w-0">
              <div className="text-[11px] mb-1 truncate" style={{ color: "var(--text-muted)" }}>
                {t("vertexTopology.weightPropertyLabel")}
              </div>
              <Input
                value={topoWeightProperty}
                onChange={(e) => setTopoWeightProperty(e.target.value)}
                placeholder={t("vertexTopology.weightPropertyPlaceholder")}
                className="w-full h-8 text-[12px]"
                data-testid="vertex-topology-weight-property"
              />
            </div>
            <div className="col-span-2 flex flex-col gap-1 text-[11px]" style={{ color: "var(--text-secondary)" }}>
              <label className="inline-flex items-center gap-1.5 cursor-pointer">
                <input type="checkbox" checked={topoDirected} onChange={(e) => setTopoDirected(e.target.checked)} />
                <span>{t("vertexTopology.directedLabel")}</span>
              </label>
              {session.scenarioId && (
                <label className="inline-flex items-center gap-1.5 cursor-pointer">
                  <input type="checkbox" checked={topoCompareBaseline} onChange={(e) => setTopoCompareBaseline(e.target.checked)} />
                  <span>{t("vertexTopology.compareBaselineLabel")}</span>
                </label>
              )}
            </div>
            <div className="col-span-2 min-w-0">
              <Button
                size="sm"
                variant="primary"
                className="w-full"
                loading={topoBusy}
                icon={<Network size={12} />}
                onClick={() => void handleRunTopology()}
                data-testid="vertex-topology-run-btn"
              >
                {t("vertexTopology.runAnalyticsBtn")}
              </Button>
            </div>
          </div>

          {topoResult ? (
            <div className="flex flex-col gap-2" data-testid="vertex-topology-results">
              <div className="flex flex-wrap items-center gap-2">
                <Badge tone="blue" mono>{t("vertexTopology.nodesBadge", { count: topoResult.nodeCount })}</Badge>
                <Badge tone="neutral" mono>{t("vertexTopology.edgesBadge", { count: topoResult.edgeCount })}</Badge>
                <Badge tone="green" mono>{t("vertexTopology.componentsBadge", { count: topoResult.componentCount })}</Badge>
                {topoResult.baselineComponentCount !== undefined && topoResult.componentSplitDelta !== undefined && (
                  <Badge
                    tone={topoResult.componentSplitDelta > 0 ? "red" : "amber"}
                    mono
                    data-testid="vertex-topology-split-delta"
                  >
                    {t("vertexTopology.splitDeltaBadge", {
                      delta: topoResult.componentSplitDelta >= 0 ? `+${topoResult.componentSplitDelta}` : String(topoResult.componentSplitDelta),
                      baseline: topoResult.baselineComponentCount,
                      current: topoResult.componentCount,
                    })}
                  </Badge>
                )}
                {topoResult.removedNodes && topoResult.removedNodes.length > 0 && (
                  <Badge tone="amber" mono>
                    {t("vertexTopology.removedNodesBadge", { count: topoResult.removedNodes.length })}
                  </Badge>
                )}
              </div>
              <div className="overflow-x-auto rounded border" style={{ borderColor: "var(--border-subtle)" }}>
                <table className="console-table compact" data-testid="vertex-topology-table">
                  <thead>
                    <tr>
                      <th>{t("vertexTopology.colNode")}</th>
                      <th className="text-right">{t("vertexTopology.colDegree")}</th>
                      <th className="text-right">{t("vertexTopology.colPageRank")}</th>
                      <th className="text-right">{t("vertexTopology.colBetweenness")}</th>
                      <th className="text-right">{t("vertexTopology.colComponent")}</th>
                    </tr>
                  </thead>
                  <tbody>
                    {topoResult.nodes.slice(0, 15).map((n) => (
                      <tr key={`${n.objectType}:${n.pk}`}>
                        <td className="font-mono-num text-[12px] font-semibold">
                          {n.objectType}/{n.pk}
                          {n.title && n.title !== n.pk && (
                            <span className="ml-1.5 font-normal text-[11px]" style={{ color: "var(--text-muted)" }}>
                              ({n.title})
                            </span>
                          )}
                        </td>
                        <td className="text-right font-mono-num text-[12px]">
                          {n.totalDegree} ({n.inDegree}/{n.outDegree})
                          {n.degreeDelta !== undefined && n.degreeDelta !== 0 && (
                            <span className="ml-1 text-[10.5px]" style={{ color: n.degreeDelta > 0 ? "#34d399" : "#f87171" }}>
                              {n.degreeDelta > 0 ? `+${n.degreeDelta}` : n.degreeDelta}
                            </span>
                          )}
                        </td>
                        <td className="text-right font-mono-num text-[12px]">{n.pageRank.toFixed(4)}</td>
                        <td className="text-right font-mono-num text-[12px]">{n.betweenness.toFixed(4)}</td>
                        <td className="text-right font-mono-num text-[12px]">
                          #{n.componentId} ({n.componentSize})
                        </td>
                      </tr>
                    ))}
                  </tbody>
                </table>
              </div>
            </div>
          ) : (
            <span className="text-[12px]" style={{ color: "var(--text-muted)" }}>
              {t("vertexTopology.emptyAnalytics")}
            </span>
          )}
        </div>
      )}

      {openTab === "motifs" && (
        <div
          className="rounded-lg border p-3 flex flex-col gap-2.5"
          style={{ background: "var(--bg-surface)", borderColor: "var(--border-subtle)" }}
          data-testid="vertex-motifs-panel"
        >
          <div className="flex flex-col gap-2">
            {motifHops.map((hop, idx) => {
              const hopNavs = navOptionsForType(hop.fromType);
              const toOT = ontology.objectTypes?.[hop.toType];
              const toFields = (toOT?.propertyOrder ?? Object.keys(toOT?.properties ?? {})).filter(
                (p) => toOT?.properties?.[p]?.type?.base !== "vector",
              );
              return (
                <div key={idx} className="grid grid-cols-12 gap-2 items-end" data-testid={`vertex-motif-hop-${idx}`}>
                  <div className="col-span-2 min-w-0">
                    <div className="text-[11px] mb-1 truncate" style={{ color: "var(--text-muted)" }}>{t("vertexTopology.motifFromType")}</div>
                    <Select
                      value={hop.fromType}
                      onChange={(e) => {
                        const nt = e.target.value;
                        const first = navOptionsForType(nt)[0];
                        setMotifHops((prev) =>
                          prev.map((item, i) =>
                            i === idx
                              ? { ...item, fromType: nt, link: first?.nav || "", toType: first?.targetType || item.toType }
                              : item,
                          ),
                        );
                      }}
                      className="w-full h-8 text-[12px]"
                    >
                      {objectTypeNames.map((n) => (
                        <option key={n} value={n}>{resolveLabel(ontology.objectTypes[n], locale, n)}</option>
                      ))}
                    </Select>
                  </div>
                  <div className="col-span-2 min-w-0">
                    <div className="text-[11px] mb-1 truncate" style={{ color: "var(--text-muted)" }}>{t("vertexTopology.motifLink")}</div>
                    <Select
                      value={hop.link}
                      onChange={(e) => {
                        const ln = e.target.value;
                        const matched = hopNavs.find((x) => x.nav === ln);
                        setMotifHops((prev) =>
                          prev.map((item, i) =>
                            i === idx ? { ...item, link: ln, toType: matched?.targetType || item.toType } : item,
                          ),
                        );
                      }}
                      className="w-full h-8 text-[12px]"
                    >
                      {hopNavs.map((x) => (
                        <option key={x.nav} value={x.nav}>{x.nav}</option>
                      ))}
                    </Select>
                  </div>
                  <div className="col-span-2 min-w-0">
                    <div className="text-[11px] mb-1 truncate" style={{ color: "var(--text-muted)" }}>{t("vertexTopology.motifToType")}</div>
                    <Select
                      value={hop.toType}
                      onChange={(e) =>
                        setMotifHops((prev) => prev.map((item, i) => (i === idx ? { ...item, toType: e.target.value } : item)))
                      }
                      className="w-full h-8 text-[12px]"
                    >
                      {objectTypeNames.map((n) => (
                        <option key={n} value={n}>{resolveLabel(ontology.objectTypes[n], locale, n)}</option>
                      ))}
                    </Select>
                  </div>
                  <div className="col-span-2 min-w-0">
                    <div className="text-[11px] mb-1 truncate" style={{ color: "var(--text-muted)" }}>{t("vertexTopology.motifFilterField")}</div>
                    <Select
                      value={hop.filterField}
                      onChange={(e) =>
                        setMotifHops((prev) => prev.map((item, i) => (i === idx ? { ...item, filterField: e.target.value } : item)))
                      }
                      className="w-full h-8 text-[12px]"
                    >
                      <option value="">--</option>
                      {toFields.map((f) => (
                        <option key={f} value={f}>{f}</option>
                      ))}
                    </Select>
                  </div>
                  <div className="col-span-2 min-w-0">
                    <div className="text-[11px] mb-1 truncate" style={{ color: "var(--text-muted)" }}>{t("vertexTopology.motifFilterVal")}</div>
                    <Input
                      value={hop.filterVal}
                      onChange={(e) =>
                        setMotifHops((prev) => prev.map((item, i) => (i === idx ? { ...item, filterVal: e.target.value } : item)))
                      }
                      className="w-full h-8 text-[12px]"
                    />
                  </div>
                  <div className="col-span-2 flex items-center justify-end gap-1.5">
                    {motifHops.length > 1 && (
                      <Button
                        size="xs"
                        variant="ghost"
                        onClick={() => setMotifHops((prev) => prev.filter((_, i) => i !== idx))}
                      >
                        {t("vertexTopology.motifRemoveHopBtn")}
                      </Button>
                    )}
                  </div>
                </div>
              );
            })}
          </div>

          <div className="flex items-center justify-between gap-2 flex-wrap">
            <Button
              size="xs"
              icon={<Plus size={12} />}
              disabled={motifHops.length >= 5}
              onClick={() => {
                const last = motifHops[motifHops.length - 1];
                const nextFrom = last?.toType || objectTypeNames[0] || "";
                const firstNav = navOptionsForType(nextFrom)[0];
                setMotifHops((prev) => [
                  ...prev,
                  {
                    fromType: nextFrom,
                    link: firstNav?.nav || "",
                    direction: "ANY",
                    toType: firstNav?.targetType || objectTypeNames[0] || nextFrom,
                    filterField: "",
                    filterVal: "",
                  },
                ]);
              }}
              data-testid="vertex-motif-add-hop-btn"
            >
              {t("vertexTopology.motifAddHopBtn")}
            </Button>
            <Button
              size="sm"
              variant="primary"
              loading={motifBusy}
              icon={<Search size={12} />}
              onClick={() => void handleRunMotifs()}
              data-testid="vertex-motif-run-btn"
            >
              {t("vertexTopology.motifRunBtn")}
            </Button>
          </div>

          {motifResult ? (
            <div className="flex flex-col gap-2" data-testid="vertex-motif-results">
              <div className="flex items-center gap-2 flex-wrap">
                <Badge tone={motifResult.matchCount > 0 ? "green" : "neutral"} mono>
                  {t("vertexTopology.motifMatchesBadge", {
                    count: motifResult.matchCount,
                    nodes: motifResult.exploredNodes,
                    edges: motifResult.exploredEdges,
                  })}
                </Badge>
                {motifResult.truncated && <Badge tone="amber">{t("vertexTopology.motifTruncatedBadge")}</Badge>}
              </div>
              {motifResult.paths.length === 0 ? (
                <span className="text-[12px]" style={{ color: "var(--text-muted)" }}>
                  {t("vertexTopology.motifNoMatches")}
                </span>
              ) : (
                <div className="flex flex-col gap-1.5">
                  {motifResult.paths.slice(0, 10).map((match, mi) => (
                    <div
                      key={mi}
                      className="flex items-center justify-between gap-2 rounded border px-2.5 py-1.5 flex-wrap"
                      style={{ borderColor: "var(--border-subtle)", background: "var(--bg-subtle)" }}
                      data-testid={`vertex-motif-match-${mi}`}
                    >
                      <div className="flex flex-wrap items-center gap-1.5">
                        {match.nodes.map((n, ni) => (
                          <span key={`${n.objectType}:${n.pk}:${ni}`} className="inline-flex items-center gap-1.5">
                            <Badge tone="blue" mono>{n.objectType}/{n.pk}</Badge>
                            {ni < match.edges.length && (
                              <span className="text-[11px] font-mono-num" style={{ color: "var(--text-muted)" }}>
                                —{match.edges[ni].navName || match.edges[ni].linkType}→
                              </span>
                            )}
                          </span>
                        ))}
                      </div>
                      <Button
                        size="xs"
                        onClick={() =>
                          onLoadPathToCanvas({
                            found: true,
                            hops: match.edges.length,
                            visitedCount: motifResult.exploredNodes,
                            path: match.nodes,
                            edges: match.edges,
                            ontologyVersion: motifResult.ontologyVersion,
                          })
                        }
                        data-testid={`vertex-motif-load-${mi}`}
                      >
                        {t("vertexTopology.motifLoadPathBtn")}
                      </Button>
                    </div>
                  ))}
                </div>
              )}
            </div>
          ) : (
            <span className="text-[12px]" style={{ color: "var(--text-muted)" }}>
              {t("vertexTopology.motifEmpty")}
            </span>
          )}
        </div>
      )}

      {openTab === "path" && (
        <div className="rounded-lg border p-3 flex flex-col gap-2.5" style={{ background: "var(--bg-surface)", borderColor: "var(--border-subtle)" }}>
          <div className="grid grid-cols-12 gap-2 items-end">
            <div className="col-span-2 min-w-0">
              <div className="text-[11px] mb-1 truncate" style={{ color: "var(--text-muted)" }}>{t("vertexGraph.fromType")}</div>
              <Select value={fromType} onChange={(e) => setFromType(e.target.value)} className="w-full h-8 text-[12px]">
                {objectTypeNames.map((n) => (
                  <option key={n} value={n}>{resolveLabel(ontology.objectTypes[n], locale, n)}</option>
                ))}
              </Select>
            </div>
            <div className="col-span-2 min-w-0">
              <div className="text-[11px] mb-1 truncate" style={{ color: "var(--text-muted)" }}>{t("vertexGraph.fromPk")}</div>
              <Input value={fromPk} onChange={(e) => setFromPk(e.target.value)} className="w-full h-8 text-[12px]" data-testid="vertex-path-from-pk" />
            </div>
            <div className="col-span-2 min-w-0">
              <div className="text-[11px] mb-1 truncate" style={{ color: "var(--text-muted)" }}>{t("vertexGraph.toType")}</div>
              <Select value={toType} onChange={(e) => setToType(e.target.value)} className="w-full h-8 text-[12px]">
                {objectTypeNames.map((n) => (
                  <option key={n} value={n}>{resolveLabel(ontology.objectTypes[n], locale, n)}</option>
                ))}
              </Select>
            </div>
            <div className="col-span-2 min-w-0">
              <div className="text-[11px] mb-1 truncate" style={{ color: "var(--text-muted)" }}>{t("vertexGraph.toPk")}</div>
              <Input value={toPk} onChange={(e) => setToPk(e.target.value)} className="w-full h-8 text-[12px]" data-testid="vertex-path-to-pk" />
            </div>
            <div className="col-span-2 min-w-0">
              <div className="text-[11px] mb-1 truncate" style={{ color: "var(--text-muted)" }}>{t("vertexGraph.maxHops")}</div>
              <Select value={String(maxHops)} onChange={(e) => setMaxHops(Number(e.target.value))} className="w-full h-8 text-[12px]">
                {[1, 2, 3, 4, 5].map((n) => (
                  <option key={n} value={String(n)}>{n}</option>
                ))}
              </Select>
            </div>
            <div className="col-span-2 min-w-0">
              <div className="text-[11px] mb-1 truncate" style={{ color: "var(--text-muted)" }}>{t("vertexGraph.weightPropertyLabel")}</div>
              <Input
                value={pathWeightProperty}
                onChange={(e) => setPathWeightProperty(e.target.value)}
                placeholder={t("vertexGraph.weightPropertyPlaceholder")}
                className="w-full h-8 text-[12px]"
                data-testid="vertex-path-weight-property"
              />
            </div>
            <div className="col-span-2 min-w-0">
              <Button
                size="sm"
                variant="primary"
                className="w-full"
                loading={pathLoading}
                icon={<Route size={12} />}
                onClick={() => void handleFindPath()}
                data-testid="vertex-path-run-btn"
              >
                {t("vertexGraph.btnFindPath")}
              </Button>
            </div>
          </div>

          {pathResult && (
            <Callout
              tone={pathResult.found ? "success" : "warning"}
              action={
                pathResult.found ? (
                  <Button size="xs" variant="primary" onClick={() => onLoadPathToCanvas(pathResult)} data-testid="vertex-path-load-btn">
                    {t("vertexGraph.btnLoadPathToCanvas")}
                  </Button>
                ) : undefined
              }
            >
              <div className="flex flex-wrap items-center gap-2 text-[12px]">
                <span>
                  {pathResult.found
                    ? t("vertexGraph.pathFound", { hops: pathResult.hops, visited: pathResult.visitedCount })
                    : t("vertexGraph.pathNotFound", { maxHops, visited: pathResult.visitedCount })}
                </span>
                {pathResult.found && pathResult.totalWeight !== undefined && (
                  <Badge tone="amber" mono data-testid="vertex-path-total-weight">
                    {t("vertexGraph.totalWeightBadge", { weight: Number(pathResult.totalWeight.toFixed(4)) })}
                  </Badge>
                )}
              </div>
              {pathResult.found && (
                <div className="flex flex-wrap items-center gap-1.5 mt-1.5">
                  {pathResult.path.map((n, idx) => (
                    <span key={`${n.objectType}:${n.pk}`} className="inline-flex items-center gap-1.5">
                      <Badge tone="blue">{n.objectType}/{n.pk}</Badge>
                      {idx < pathResult.edges.length && (
                        <span className="text-[11px] font-mono-num opacity-75">
                          —{pathResult.edges[idx].navName}
                          {pathResult.edges[idx].weight !== undefined ? ` (w=${pathResult.edges[idx].weight})` : ""}→
                        </span>
                      )}
                    </span>
                  ))}
                </div>
              )}
            </Callout>
          )}
        </div>
      )}

      {openTab === "timeline" && (
        <div className="rounded-lg border p-3 flex flex-col gap-2.5" style={{ background: "var(--bg-surface)", borderColor: "var(--border-subtle)" }}>
          <div className="flex items-center justify-between gap-2 flex-wrap">
            <div className="flex items-center gap-2">
              <Button size="xs" variant="primary" icon={<Clock size={12} />} loading={timelineLoading} onClick={() => void handleLoadTimeline()} data-testid="vertex-timeline-load-btn">
                {t("vertexGraph.btnLoadTimeline")}
              </Button>
              {timeline && timeline.events.length > 0 && (
                <>
                  <Button
                    size="xs"
                    icon={playing ? <Pause size={12} /> : <Play size={12} />}
                    onClick={() => {
                      if (!playing && frameIdx >= timeline.events.length - 1) setFrameIdx(0);
                      setPlaying((p) => !p);
                    }}
                  >
                    {playing ? t("vertexGraph.timelinePause") : t("vertexGraph.timelinePlay")}
                  </Button>
                  <Badge tone="blue">
                    {t("vertexGraph.timelineFrame", { current: frameIdx + 1, total: timeline.events.length })}
                  </Badge>
                </>
              )}
            </div>
            {currentFrame && (
              <span className="text-[11.5px] font-mono-num" style={{ color: "var(--text-secondary)" }}>
                {new Date(currentFrame.timestamp).toLocaleString(locale === "en-US" ? "en-US" : "zh-CN")} ·{" "}
                <strong>{currentFrame.objectType}/{currentFrame.pk}</strong> · {currentFrame.op} ({currentFrame.source})
              </span>
            )}
          </div>
          {timeline && timeline.events.length > 0 ? (
            <input
              type="range"
              min={0}
              max={Math.max(0, timeline.events.length - 1)}
              value={frameIdx}
              onChange={(e) => {
                setPlaying(false);
                setFrameIdx(Number(e.target.value));
              }}
              className="w-full"
            />
          ) : (
            <span className="text-[12px]" style={{ color: "var(--text-muted)" }}>
              {t("vertexGraph.timelineEmpty")}
            </span>
          )}
        </div>
      )}

      {openTab === "propagate" && (
        <div
          className="rounded-lg border p-3 flex flex-col gap-2.5"
          style={{ background: "var(--bg-surface)", borderColor: "var(--border-subtle)" }}
          data-testid="vertex-propagate-panel"
        >
          {!session.scenarioId ? (
            <div data-testid="vertex-propagate-require-scenario">
              <Callout tone="warning">{t("vertexPropagate.requireScenarioWarning")}</Callout>
            </div>
          ) : (
            <>
              <div className="grid grid-cols-12 gap-2.5 items-end">
                <div className="col-span-2 min-w-0">
                  <div className="text-[11px] mb-1 truncate" style={{ color: "var(--text-muted)" }}>{t("vertexPropagate.seedTypeLabel")}</div>
                  <Select value={propSeedType} onChange={(e) => setPropSeedType(e.target.value)} className="w-full h-8 text-[12px]">
                    {objectTypeNames.map((ot) => (
                      <option key={ot} value={ot}>{resolveLabel(ontology.objectTypes[ot], locale, ot)}</option>
                    ))}
                  </Select>
                </div>
                <div className="col-span-2 min-w-0">
                  <div className="text-[11px] mb-1 truncate" style={{ color: "var(--text-muted)" }}>{t("vertexPropagate.seedPkLabel")}</div>
                  <Input value={propSeedPk} onChange={(e) => setPropSeedPk(e.target.value)} className="w-full h-8 text-[12px]" data-testid="vertex-propagate-seed-pk" />
                </div>
                <div className="col-span-2 min-w-0">
                  <div className="text-[11px] mb-1 truncate" style={{ color: "var(--text-muted)" }}>{t("vertexPropagate.seedPropLabel")}</div>
                  <Select value={propSeedProp} onChange={(e) => setPropSeedProp(e.target.value)} className="w-full h-8 text-[12px]">
                    {propSeedEditableProps.map((p) => (
                      <option key={p} value={p}>{resolveLabel(propSeedOT?.properties?.[p], locale, p)}</option>
                    ))}
                  </Select>
                </div>
                <div className="col-span-2 min-w-0">
                  <div className="text-[11px] mb-1 truncate" style={{ color: "var(--text-muted)" }}>{t("vertexPropagate.seedValLabel")}</div>
                  <Input value={propSeedVal} onChange={(e) => setPropSeedVal(e.target.value)} placeholder="72" className="w-full h-8 text-[12px]" data-testid="vertex-propagate-seed-val" />
                </div>
                <div className="col-span-3 min-w-0">
                  <div className="text-[11px] mb-1 truncate" style={{ color: "var(--text-muted)" }}>{t("vertexPropagate.ruleLinkLabel")}</div>
                  <Select value={propLinkNav} onChange={(e) => setPropLinkNav(e.target.value)} className="w-full h-8 text-[12px]">
                    {propNavOptions.map((n) => (
                      <option key={n.nav} value={n.nav}>{n.nav} → {n.targetType}</option>
                    ))}
                  </Select>
                </div>
                <div className="col-span-1 min-w-0">
                  <div className="text-[11px] mb-1 truncate" style={{ color: "var(--text-muted)" }}>{t("vertexPropagate.maxHopsLabel")}</div>
                  <Select value={String(propMaxHops)} onChange={(e) => setPropMaxHops(Number(e.target.value))} className="w-full h-8 text-[12px]">
                    {[1, 2, 3, 4].map((n) => (
                      <option key={n} value={String(n)}>{n}</option>
                    ))}
                  </Select>
                </div>
              </div>

              <div className="grid grid-cols-12 gap-2.5 items-end">
                <div className="col-span-4 min-w-0">
                  <div className="text-[11px] mb-1 truncate" style={{ color: "var(--text-muted)" }}>{t("vertexPropagate.ruleTargetPropLabel")}</div>
                  <Select value={propTargetProp} onChange={(e) => setPropTargetProp(e.target.value)} className="w-full h-8 text-[12px]">
                    {propTargetEditableProps.map((p) => (
                      <option key={p} value={p}>{resolveLabel(propTargetOT?.properties?.[p], locale, p)}</option>
                    ))}
                  </Select>
                </div>
                <div className="col-span-4 min-w-0">
                  <div className="text-[11px] mb-1 truncate" style={{ color: "var(--text-muted)" }}>{t("vertexPropagate.ruleExprLabel")}</div>
                  <Input
                    value={propExpr}
                    onChange={(e) => setPropExpr(e.target.value)}
                    placeholder="target.shortageRiskScore + source.delayHours"
                    className="w-full h-8 text-[12px] font-mono-num"
                    data-testid="vertex-propagate-expr"
                  />
                </div>
                <div className="col-span-4 min-w-0">
                  <div className="text-[11px] mb-1 truncate" style={{ color: "var(--text-muted)" }}>{t("vertexPropagate.ruleCondLabel")}</div>
                  <Input
                    value={propCond}
                    onChange={(e) => setPropCond(e.target.value)}
                    placeholder="source.delayHours >= 24.0"
                    className="w-full h-8 text-[12px] font-mono-num"
                  />
                </div>
              </div>

              <div className="flex items-center justify-end gap-2 flex-wrap">
                <Button
                  size="sm"
                  icon={<Sparkles size={12} />}
                  loading={propBusy}
                  disabled={!propSeedPk.trim() || !propLinkNav || !propTargetProp || !propExpr.trim()}
                  onClick={() => void handleRunPropagation(false)}
                  data-testid="vertex-propagate-dryrun-btn"
                >
                  {t("vertexPropagate.btnDryRun")}
                </Button>
                <Button
                  size="sm"
                  variant="primary"
                  icon={<Save size={12} />}
                  loading={propBusy}
                  disabled={!propSeedPk.trim() || !propLinkNav || !propTargetProp || !propExpr.trim()}
                  onClick={() => void handleRunPropagation(true)}
                  data-testid="vertex-propagate-apply-btn"
                >
                  {t("vertexPropagate.btnApplyScenario")}
                </Button>
              </div>

              {propResult && (
                <div className="flex flex-col gap-2" data-testid="vertex-propagate-results">
                  <div className="flex items-center gap-2 flex-wrap">
                    <Badge tone={propResult.appliedToScenario ? "green" : "amber"}>
                      {t("vertexPropagate.summaryBadge", {
                        count: propResult.affectedNodes.length,
                        visited: propResult.visitedNodes,
                      })}
                    </Badge>
                    {propResult.actionRid && <Badge tone="blue" mono>{propResult.actionRid}</Badge>}
                  </div>
                  {propResult.affectedNodes.length === 0 ? (
                    <span className="text-[12px]" style={{ color: "var(--text-muted)" }}>
                      {t("vertexPropagate.noImpacts")}
                    </span>
                  ) : (
                    <div className="overflow-x-auto rounded border" style={{ borderColor: "var(--border-subtle)" }}>
                      <table className="console-table compact">
                        <thead>
                          <tr>
                            <th>{t("vertexPropagate.colNode")}</th>
                            <th>{t("vertexPropagate.colHop")}</th>
                            <th>{t("vertexPropagate.colSource")}</th>
                            <th>{t("vertexPropagate.colDelta")}</th>
                          </tr>
                        </thead>
                        <tbody>
                          {propResult.affectedNodes.map((n) => (
                            <tr key={`${n.objectType}:${n.pk}`}>
                              <td className="font-mono-num text-[12px] font-semibold">
                                {n.objectType}/{n.pk}
                              </td>
                              <td className="font-mono-num text-[12px]">{n.hop}</td>
                              <td className="font-mono-num text-[11.5px]" style={{ color: "var(--text-muted)" }}>
                                {n.causedBy}
                              </td>
                              <td className="font-mono-num text-[11.5px]">
                                {Object.entries(n.delta)
                                  .map(([k, v]) => `${k}: ${String(n.before?.[k] ?? "—")} → ${String(v ?? "—")}`)
                                  .join(" · ")}
                              </td>
                            </tr>
                          ))}
                        </tbody>
                      </table>
                    </div>
                  )}
                </div>
              )}
            </>
          )}
        </div>
      )}

      {openTab === "views" && (
        <div className="rounded-lg border p-3 flex flex-col gap-2.5" style={{ background: "var(--bg-surface)", borderColor: "var(--border-subtle)" }}>
          <div className="flex items-center gap-2 flex-wrap">
            <Input
              value={viewName}
              onChange={(e) => setViewName(e.target.value)}
              placeholder={t("vertexGraph.saveViewPlaceholder")}
              className="h-8 text-[12px] min-w-[220px]"
              data-testid="vertex-save-view-name"
            />
            <Select value={viewVis} onChange={(e) => setViewVis(e.target.value as "PRIVATE" | "SHARED" | "ORG")} className="h-8 text-[12px]">
              <option value="PRIVATE">{t("vertexGraph.visPrivate")}</option>
              <option value="SHARED">{t("vertexGraph.visShared")}</option>
              <option value="ORG">{t("vertexGraph.visOrg")}</option>
            </Select>
            <Button
              size="xs"
              variant="primary"
              icon={<Save size={12} />}
              loading={savingView}
              disabled={!viewName.trim()}
              onClick={() => void handleSaveView()}
              data-testid="vertex-save-view-btn"
            >
              {t("vertexGraph.btnSaveView")}
            </Button>
          </div>
          {views.length === 0 ? (
            <span className="text-[12px]" style={{ color: "var(--text-muted)" }}>
              {t("vertexGraph.savedViewsEmpty")}
            </span>
          ) : (
            <div className="flex flex-wrap gap-2">
              {views.map((v) => (
                <div
                  key={v.viewId}
                  className="inline-flex items-center gap-2 rounded-lg border px-2.5 py-1.5 text-[12px]"
                  style={{ borderColor: "var(--border-subtle)" }}
                >
                  <strong>{v.name}</strong>
                  <Badge tone="neutral">{v.visibility}</Badge>
                  <Button
                    size="xs"
                    onClick={() => {
                      onRestoreGraphView(v);
                      toast(t("vertexGraph.toastViewLoaded", { name: v.name }), { tone: "success" });
                    }}
                  >
                    {t("vertexGraph.btnLoadView")}
                  </Button>
                  {v.myRole === "OWNER" && (
                    <Button size="xs" variant="ghost" icon={<Trash2 size={11} />} onClick={() => void handleDeleteView(v.viewId)} />
                  )}
                </div>
              ))}
            </div>
          )}
        </div>
      )}
    </div>
  );
}
