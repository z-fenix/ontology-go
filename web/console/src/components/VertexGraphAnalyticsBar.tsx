import {
  Bookmark,
  Clock,
  Pause,
  Play,
  Route,
  Save,
  Sparkles,
  Trash2,
} from "lucide-react";
import { useCallback, useEffect, useMemo, useState } from "react";
import { useTranslation } from "react-i18next";
import {
  createVertexGraphView,
  deleteVertexGraphView,
  findGraphShortestPath,
  getGraphTimeline,
  listVertexGraphViews,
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

  const [openTab, setOpenTab] = useState<"" | "path" | "timeline" | "views" | "propagate">("");

  // Shortest path state
  const [fromType, setFromType] = useState(objectTypeNames[0] || "");
  const [fromPk, setFromPk] = useState("");
  const [toType, setToType] = useState(objectTypeNames[Math.min(1, objectTypeNames.length - 1)] || objectTypeNames[0] || "");
  const [toPk, setToPk] = useState("");
  const [maxHops, setMaxHops] = useState(4);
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
      });
      setPathResult(res);
    } catch (e) {
      toast(translateApiError(e, t), { tone: "danger" });
    } finally {
      setPathLoading(false);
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
          onChange={(v) => setOpenTab(v === openTab ? "" : (v as "" | "path" | "timeline" | "views" | "propagate"))}
          options={[
            { value: "path", label: t("vertexGraph.tabShortestPath"), icon: <Route size={12} />, testId: "vertex-analytics-tab-path" },
            { value: "timeline", label: t("vertexGraph.tabTimeline"), icon: <Clock size={12} />, testId: "vertex-analytics-tab-timeline" },
            { value: "propagate", label: t("vertexPropagate.tabLabel"), icon: <Sparkles size={12} />, testId: "vertex-analytics-tab-propagate" },
            { value: "views", label: t("vertexGraph.tabSavedViews"), icon: <Bookmark size={12} />, testId: "vertex-analytics-tab-views" },
          ]}
        />
      </div>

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
              <div className="text-[12px]">
                {pathResult.found
                  ? t("vertexGraph.pathFound", { hops: pathResult.hops, visited: pathResult.visitedCount })
                  : t("vertexGraph.pathNotFound", { maxHops, visited: pathResult.visitedCount })}
              </div>
              {pathResult.found && (
                <div className="flex flex-wrap items-center gap-1.5 mt-1.5">
                  {pathResult.path.map((n, idx) => (
                    <span key={`${n.objectType}:${n.pk}`} className="inline-flex items-center gap-1.5">
                      <Badge tone="blue">{n.objectType}/{n.pk}</Badge>
                      {idx < pathResult.edges.length && (
                        <span className="text-[11px] font-mono-num opacity-75">
                          —{pathResult.edges[idx].navName}→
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
