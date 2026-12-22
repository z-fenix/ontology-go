import {
  Activity,
  AlertTriangle,
  ArrowRight,
  CheckCircle2,
  GitBranch,
  Layers,
  Play,
  RefreshCw,
  ShieldAlert,
  X,
} from "lucide-react";
import { useCallback, useEffect, useMemo, useState } from "react";
import { useTranslation } from "react-i18next";
import {
  ackHealthAlert,
  analyzeVersionImpact,
  getLineage,
  getOntologyHealth,
  resolveHealthAlert,
  runOntologyHealth,
  type SessionConfig,
} from "../api";
import { Badge, Button, Callout, Card, CardBody, CardHeader, EmptyState, SegmentedControl, Select, type BadgeTone } from "../design-system";
import { getCurrentLocale } from "../i18n";
import { translateApiError } from "../i18n/ontology";
import type { CompiledOntology, ImpactReport, LineageNode, LineageResponse, OntologyHealthReport } from "../types";

interface GovernanceLineageHealthPanelProps {
  mode: "lineage" | "health";
  ontology: CompiledOntology;
  session: SessionConfig;
}

const LAYER_ORDER = [1, 2, 3, 4, 5, 6, 7] as const;

function layerForNode(n: LineageNode): number {
  if (n.layer && n.layer >= 1 && n.layer <= 7) return n.layer;
  switch (n.kind) {
    case "CONNECTOR":
    case "DATASOURCE_COLUMN":
      return 1;
    case "PIPELINE":
      return 2;
    case "ICEBERG_DATASET":
      return 3;
    case "OBJECT_TYPE":
    case "INTERFACE_TYPE":
    case "LINK_TYPE":
    case "PROPERTY":
    case "LINK_PROPERTY":
    case "CODE_RULE":
      return 4;
    case "ACTION_TYPE":
    case "FUNCTION_TYPE":
    case "AUTOMATION_TYPE":
    case "WRITEBACK_SINK":
    case "WEBHOOK":
      return 5;
    case "OBJECT_VIEW":
    case "WORKSHOP_APP":
    case "QUIVER_BOARD":
      return 6;
    case "AGENT_TYPE":
    case "SDK_APPLICATION":
      return 7;
    default:
      return 4;
  }
}

function kindTone(kind: string): BadgeTone {
  switch (kind) {
    case "CONNECTOR":
    case "DATASOURCE_COLUMN":
      return "neutral";
    case "PIPELINE":
    case "ICEBERG_DATASET":
      return "amber";
    case "OBJECT_TYPE":
    case "INTERFACE_TYPE":
    case "PROPERTY":
    case "LINK_PROPERTY":
      return "blue";
    case "LINK_TYPE":
    case "CODE_RULE":
      return "amber";
    case "ACTION_TYPE":
    case "AUTOMATION_TYPE":
    case "WRITEBACK_SINK":
      return "green";
    case "FUNCTION_TYPE":
    case "WEBHOOK":
    case "OBJECT_VIEW":
    case "WORKSHOP_APP":
    case "QUIVER_BOARD":
    case "AGENT_TYPE":
    case "SDK_APPLICATION":
      return "ai";
    default:
      return "neutral";
  }
}

function healthTone(status?: string): BadgeTone {
  switch (status) {
    case "HEALTHY":
    case "RESOLVED":
    case "LOW":
      return "green";
    case "WARNING":
    case "ACKNOWLEDGED":
    case "MEDIUM":
      return "amber";
    case "UNHEALTHY":
    case "ERROR":
    case "OPEN":
    case "HIGH":
    case "CRITICAL":
      return "red";
    default:
      return "neutral";
  }
}

/** Sample objects and the error behind a check; the server sends them to ontology owners only. */
function HealthDetails({ details }: { details?: Record<string, unknown> }) {
  const { t } = useTranslation();
  const samples = Array.isArray(details?.samplePKs) ? details.samplePKs.map(String) : [];
  const error = typeof details?.error === "string" ? details.error : "";
  if (!samples.length && !error) return null;
  return (
    <p className="mt-0.5 break-words font-mono text-[11px] text-slate-500 dark:text-slate-400">
      {error || `${t("common.sampleObjects")}: ${samples.join(", ")}`}
    </p>
  );
}

export function GovernanceLineageHealthPanel({ mode, ontology, session }: GovernanceLineageHealthPanelProps) {
  const isEn = getCurrentLocale() === "en-US";
  const { t } = useTranslation();

  // Lineage & Blast Radius state
  const [scope, setScope] = useState<"full" | "static">("full");
  const [fullLineage, setFullLineage] = useState<LineageResponse | null>(null);
  const [lineage, setLineage] = useState<LineageResponse | null>(null);
  const [selectedNode, setSelectedNode] = useState<string>("");
  const [direction, setDirection] = useState<"both" | "upstream" | "downstream">("both");
  const [depth, setDepth] = useState<number>(6);
  const [impact, setImpact] = useState<ImpactReport | null>(null);
  const [lineageBusy, setLineageBusy] = useState(false);
  const [lineageErr, setLineageErr] = useState("");

  // Data Health state
  const [health, setHealth] = useState<OntologyHealthReport | null>(null);
  const [healthBusy, setHealthBusy] = useState(false);
  const [healthErr, setHealthErr] = useState("");

  const loadLineage = useCallback(async () => {
    setLineageBusy(true);
    setLineageErr("");
    try {
      const full = await getLineage(session, { version: ontology.version, scope });
      setFullLineage(full);
      if (selectedNode) {
        const sub = await getLineage(session, { node: selectedNode, direction, depth, version: ontology.version, scope });
        setLineage(sub);
      } else {
        setLineage(full);
      }
    } catch (e) {
      setLineageErr(translateApiError(e, t));
    } finally {
      setLineageBusy(false);
    }
  }, [session, ontology.version, scope, selectedNode, direction, depth, t]);

  const runImpact = useCallback(async () => {
    setLineageBusy(true);
    setLineageErr("");
    try {
      const rep = await analyzeVersionImpact(session, ontology.version);
      setImpact(rep);
    } catch (e) {
      setLineageErr(translateApiError(e, t));
    } finally {
      setLineageBusy(false);
    }
  }, [session, ontology.version, t]);

  const loadHealth = useCallback(async () => {
    setHealthBusy(true);
    setHealthErr("");
    try {
      const rep = await getOntologyHealth(session);
      setHealth(rep);
    } catch (e) {
      setHealthErr(translateApiError(e, t));
    } finally {
      setHealthBusy(false);
    }
  }, [session, t]);

  const triggerHealthRun = useCallback(async () => {
    setHealthBusy(true);
    setHealthErr("");
    try {
      const rep = await runOntologyHealth(session);
      setHealth(rep);
    } catch (e) {
      setHealthErr(translateApiError(e, t));
    } finally {
      setHealthBusy(false);
    }
  }, [session, t]);

  const handleAlertAction = useCallback(
    async (id: string, kind: "ack" | "resolve") => {
      setHealthBusy(true);
      try {
        if (kind === "ack") {
          await ackHealthAlert(session, id);
        } else {
          await resolveHealthAlert(session, id);
        }
        await loadHealth();
      } catch (e) {
        setHealthErr(translateApiError(e, t));
      } finally {
        setHealthBusy(false);
      }
    },
    [session, loadHealth, t],
  );

  useEffect(() => {
    if (mode === "lineage") {
      void loadLineage();
    } else {
      void loadHealth();
    }
  }, [mode, loadLineage, loadHealth]);

  const groupedByLayer = useMemo(() => {
    const map = new Map<number, LineageNode[]>();
    for (const layer of LAYER_ORDER) map.set(layer, []);
    for (const n of lineage?.nodes ?? []) {
      const l = layerForNode(n);
      map.get(l)?.push(n);
    }
    return LAYER_ORDER.map((layer) => ({
      layer,
      title: t(`globalLineage.layer${layer}`),
      nodes: map.get(layer) ?? [],
    }));
  }, [lineage, t]);

  const impactedNodeSet = useMemo(() => {
    const s = new Set<string>();
    for (const it of impact?.impacted ?? []) s.add(it.node.id);
    return s;
  }, [impact]);

  const focusCounts = useMemo(() => {
    if (!selectedNode || !lineage) return null;
    const up = new Set<string>();
    const down = new Set<string>();
    for (const e of lineage.edges) {
      if (e.to === selectedNode) up.add(e.from);
      if (e.from === selectedNode) down.add(e.to);
    }
    const focused = lineage.nodes.find((n) => n.id === selectedNode);
    return focused ? { label: focused.label, up: up.size, down: down.size } : null;
  }, [selectedNode, lineage]);

  const kindLabel = useCallback(
    (kind: string) => {
      const key = `globalLineage.kind_${kind}`;
      const translated = t(key);
      return translated === key ? kind : translated;
    },
    [t],
  );

  if (mode === "lineage") {
    const allNodes = fullLineage?.nodes ?? [];
    return (
      <div className="space-y-4" data-testid="seven-layer-lineage-panel">
        <Card>
          <CardHeader
            title={t("globalLineage.title")}
            subtitle={t("globalLineage.subtitle", {
              nodes: lineage?.nodes.length ?? 0,
              edges: lineage?.edges.length ?? 0,
            })}
            action={
              <div className="flex flex-wrap items-center gap-2">
                <SegmentedControl
                  value={scope}
                  onChange={(val) => {
                    setScope(val);
                    setSelectedNode("");
                  }}
                  options={[
                    { value: "full", label: t("globalLineage.scopeFull"), icon: <Layers size={12} /> },
                    { value: "static", label: t("globalLineage.scopeStatic") },
                  ]}
                />
                <Button size="sm" variant="default" icon={<GitBranch size={13} />} onClick={() => void runImpact()} disabled={lineageBusy}>
                  {t("globalLineage.analyzeImpactBtn")}
                </Button>
                <Button size="sm" variant="default" icon={<RefreshCw size={13} />} onClick={() => void loadLineage()} disabled={lineageBusy}>
                  {t("globalLineage.refreshBtn")}
                </Button>
              </div>
            }
          />
          <CardBody className="space-y-4">
            {lineageErr && <Callout tone="danger">{lineageErr}</Callout>}
            <div className="grid grid-cols-1 gap-3 md:grid-cols-4">
              <div className="md:col-span-2">
                <Select
                  value={selectedNode}
                  onChange={(e) => setSelectedNode(e.target.value)}
                  aria-label="Focus Lineage Node"
                  data-testid="lineage-node-select"
                >
                  <option value="">{t("globalLineage.allNodesOption")}</option>
                  {allNodes.map((n) => (
                    <option key={n.id} value={n.id}>
                      L{layerForNode(n)} · [{kindLabel(n.kind)}] {n.label}
                    </option>
                  ))}
                </Select>
              </div>
              <Select
                value={direction}
                onChange={(e) => setDirection(e.target.value as "both" | "upstream" | "downstream")}
                disabled={!selectedNode}
              >
                <option value="both">{t("globalLineage.directionBoth")}</option>
                <option value="upstream">{t("globalLineage.directionUpstream")}</option>
                <option value="downstream">{t("globalLineage.directionDownstream")}</option>
              </Select>
              <Select value={String(depth)} onChange={(e) => setDepth(Number(e.target.value))} disabled={!selectedNode}>
                {[1, 2, 3, 4, 6, 8].map((d) => (
                  <option key={d} value={d}>
                    {t("globalLineage.depthLabel", { hops: d })}
                  </option>
                ))}
              </Select>
            </div>

            {focusCounts && (
              <div className="flex flex-wrap items-center justify-between gap-2 rounded-lg border border-blue-200 bg-blue-50/70 px-3 py-2 text-xs dark:border-blue-900 dark:bg-blue-950/40">
                <span className="font-medium text-blue-900 dark:text-blue-100">
                  {t("globalLineage.focusSummary", focusCounts)}
                </span>
                <Button size="xs" icon={<X size={11} />} onClick={() => setSelectedNode("")}>
                  {t("globalLineage.clearFocusBtn")}
                </Button>
              </div>
            )}

            {impact && (
              <div className="rounded-lg border border-slate-200 bg-slate-50/80 p-3 dark:border-slate-700 dark:bg-slate-800/60">
                <div className="flex flex-wrap items-center justify-between gap-2">
                  <div className="flex items-center gap-2 text-sm font-medium text-slate-800 dark:text-slate-100">
                    <ShieldAlert size={15} className="text-amber-600" />
                    <span>
                      {isEn
                        ? `Version v${impact.fromVersion} -> v${impact.toVersion ?? impact.fromVersion} Blast Radius`
                        : `版本 v${impact.fromVersion} -> v${impact.toVersion ?? impact.fromVersion} 发布爆炸半径报告`}
                    </span>
                  </div>
                  <div className="flex flex-wrap items-center gap-2">
                    <Badge tone={healthTone(impact.riskLevel)}>{impact.riskLevel}</Badge>
                    <Badge tone="neutral">
                      {isEn ? `${impact.changes?.length ?? 0} changes` : `${impact.changes?.length ?? 0} 项契约变更`}
                    </Badge>
                    <Badge tone={impact.breakingCount > 0 ? "red" : "neutral"}>
                      {isEn ? `${impact.breakingCount} breaking` : `${impact.breakingCount} 项破坏性变更`}
                    </Badge>
                    <Badge tone="blue">
                      {isEn ? `${impact.impacted?.length ?? 0} downstream impacted` : `${impact.impacted?.length ?? 0} 个下游受影响`}
                    </Badge>
                  </div>
                </div>
                {impact.changes && impact.changes.length > 0 && (
                  <div className="mt-2.5 space-y-1.5 border-t border-slate-200/80 pt-2.5 dark:border-slate-700/80">
                    <div className="text-[11px] font-semibold uppercase tracking-wide text-slate-500">
                      {isEn ? "Detected Schema Changes" : "变更契约明细"}
                    </div>
                    <div className="flex flex-col gap-1">
                      {impact.changes.map((chg, idx) => (
                        <div
                          key={`${chg.kind}-${chg.path}-${idx}`}
                          className="flex flex-wrap items-center gap-2 rounded border border-slate-200 bg-white px-2.5 py-1 text-xs dark:border-slate-700 dark:bg-slate-900"
                        >
                          <Badge tone={chg.breaking ? "red" : "blue"} mono>
                            {chg.kind}
                          </Badge>
                          <span className="font-mono text-slate-800 dark:text-slate-100">{chg.path}</span>
                          {chg.detail && <span className="text-slate-500">— {chg.detail}</span>}
                        </div>
                      ))}
                    </div>
                  </div>
                )}
                {impact.impacted && impact.impacted.length > 0 && (
                  <div className="mt-2 flex flex-wrap gap-1.5">
                    {impact.impacted.slice(0, 12).map((item) => (
                      <button
                        key={item.node.id}
                        type="button"
                        onClick={() => setSelectedNode(item.node.id)}
                        className="rounded border border-slate-200 bg-white px-2 py-0.5 text-xs text-slate-700 hover:border-blue-400 dark:border-slate-700 dark:bg-slate-900 dark:text-slate-200"
                      >
                        [{kindLabel(item.node.kind)}] {item.node.label} (d={item.depth})
                      </button>
                    ))}
                  </div>
                )}
              </div>
            )}

            {(lineage?.nodes.length ?? 0) === 0 ? (
              <EmptyState title={t("globalLineage.emptyTitle")} description={t("globalLineage.emptyDesc")} />
            ) : (
              <div className="grid grid-cols-1 gap-3 md:grid-cols-2 xl:grid-cols-3" data-testid="lineage-seven-layers-grid">
                {groupedByLayer.map((col) => (
                  <div
                    key={col.layer}
                    className="rounded-lg border border-slate-200 bg-slate-50/50 p-3 dark:border-slate-700/80 dark:bg-slate-900/40"
                    data-testid={`lineage-layer-${col.layer}`}
                  >
                    <div className="mb-2 flex items-center justify-between gap-2">
                      <span className="text-[11.5px] font-semibold text-slate-700 dark:text-slate-200 truncate">
                        {col.title}
                      </span>
                      <Badge tone={col.nodes.length > 0 ? "blue" : "neutral"}>{col.nodes.length}</Badge>
                    </div>
                    <div className="max-h-72 space-y-1.5 overflow-y-auto pr-1">
                      {col.nodes.length === 0 ? (
                        <div className="py-4 text-center text-[11.5px] text-slate-400">—</div>
                      ) : (
                        col.nodes.map((n) => {
                          const active = selectedNode === n.id;
                          const blasted = impactedNodeSet.has(n.id);
                          return (
                            <button
                              key={n.id}
                              type="button"
                              onClick={() => setSelectedNode(active ? "" : n.id)}
                              className={`w-full rounded-md border px-2.5 py-1.5 text-left text-xs transition ${
                                active
                                  ? "border-blue-500 bg-blue-50 text-blue-900 dark:bg-blue-950/60 dark:text-blue-100"
                                  : blasted
                                    ? "border-amber-400 bg-amber-50/80 text-amber-950 dark:border-amber-600 dark:bg-amber-950/40 dark:text-amber-100"
                                    : "border-slate-200 bg-white text-slate-700 hover:border-blue-300 dark:border-slate-700 dark:bg-slate-800 dark:text-slate-200"
                              }`}
                            >
                              <div className="flex items-center justify-between gap-1.5">
                                <span className="truncate font-mono font-medium">{n.label}</span>
                                <Badge tone={kindTone(n.kind)}>{kindLabel(n.kind)}</Badge>
                              </div>
                            </button>
                          );
                        })
                      )}
                    </div>
                  </div>
                ))}
              </div>
            )}

            {(lineage?.edges.length ?? 0) > 0 && (
              <div className="rounded-lg border border-slate-200 dark:border-slate-700">
                <div className="border-b border-slate-200 bg-slate-50 px-3 py-2 text-xs font-medium text-slate-600 dark:border-slate-700 dark:bg-slate-800/70 dark:text-slate-300">
                  {t("globalLineage.edgesHeading")} ({lineage!.edges.length})
                </div>
                <div className="max-h-56 divide-y divide-slate-100 overflow-y-auto text-xs dark:divide-slate-800">
                  {lineage!.edges.slice(0, 80).map((e, idx) => (
                    <div key={`${e.from}-${e.to}-${idx}`} className="flex items-center gap-2 px-3 py-1.5 font-mono">
                      <span className="truncate text-slate-700 dark:text-slate-200">{e.from}</span>
                      <ArrowRight size={12} className="shrink-0 text-slate-400" />
                      <Badge tone="neutral">{e.relation}</Badge>
                      <ArrowRight size={12} className="shrink-0 text-slate-400" />
                      <span className="truncate text-blue-700 dark:text-blue-300">{e.to}</span>
                    </div>
                  ))}
                </div>
              </div>
            )}
          </CardBody>
        </Card>
      </div>
    );
  }

  // Data Health Mode
  return (
    <div className="space-y-4">
      <Card>
        <CardHeader
          title={isEn ? "Declarative Data Health & Quality Alerts" : "声明式数据健康质检与告警 (Data Health)"}
          subtitle={
            health
              ? isEn
                ? `${health.healthyCount}/${health.totalChecks} healthy · ${health.alerts.filter((a) => a.status === "OPEN").length} open alerts`
                : `${health.healthyCount}/${health.totalChecks} 项健康 · ${health.alerts.filter((a) => a.status === "OPEN").length} 条未闭环告警`
              : isEn
                ? "Freshness, completeness, referential integrity, and uniqueness"
                : "覆盖数据新鲜度、空值完整度、外键引用完整性与唯一性监控"
          }
          action={
            <div className="flex items-center gap-2">
              {health && <Badge tone={healthTone(health.overallStatus)}>{health.overallStatus}</Badge>}
              <Button size="sm" variant="primary" icon={<Play size={13} />} onClick={() => void triggerHealthRun()} disabled={healthBusy}>
                {isEn ? "Run Health Checks" : "立即执行巡检"}
              </Button>
              <Button size="sm" variant="default" icon={<RefreshCw size={13} />} onClick={() => void loadHealth()} disabled={healthBusy}>
                {isEn ? "Refresh" : "刷新"}
              </Button>
            </div>
          }
        />
        <CardBody className="space-y-4">
          {healthErr && <Callout tone="danger">{healthErr}</Callout>}

          {!health || health.objects.length === 0 ? (
            <EmptyState
              title={isEn ? "No Data Health checks configured yet" : "当前本体域尚未声明或执行健康质检"}
              description={
                isEn
                  ? "Declare healthChecks on ObjectTypes (freshness, completeness, referentialIntegrity, uniqueness) and click Run Health Checks."
                  : "可在 ObjectType 中声明 healthChecks（新鲜度/完整度/引用完整性/唯一性），或点击右上角「立即执行巡检」。"
              }
            />
          ) : (
            <div className="grid grid-cols-1 gap-3 lg:grid-cols-2">
              {health.objects.map((obj) => (
                <div
                  key={obj.objectType}
                  className="rounded-lg border border-slate-200 bg-white p-3.5 dark:border-slate-700 dark:bg-slate-900/50"
                >
                  <div className="mb-2.5 flex items-center justify-between">
                    <div className="flex items-center gap-2">
                      <Activity size={14} className="text-blue-600" />
                      <span className="font-semibold text-slate-900 dark:text-slate-100">{obj.displayName || obj.objectType}</span>
                      <span className="font-mono text-xs text-slate-400">{obj.objectType}</span>
                    </div>
                    <Badge tone={healthTone(obj.status)}>{obj.status}</Badge>
                  </div>
                  {obj.checks.length === 0 ? (
                    <p className="text-xs text-slate-500">
                      {isEn ? "Checks declared — click Run Health Checks to collect baseline." : "已声明质检规则，点击「立即执行巡检」生成基线。"}
                    </p>
                  ) : (
                    <div className="space-y-2">
                      {obj.checks.map((chk) => (
                        <div
                          key={chk.checkName}
                          className="flex items-start justify-between gap-2 rounded border border-slate-100 bg-slate-50/70 px-2.5 py-2 text-xs dark:border-slate-800 dark:bg-slate-800/50"
                        >
                          <div className="min-w-0">
                            <div className="flex items-center gap-1.5 font-medium text-slate-800 dark:text-slate-100">
                              <span className="font-mono">{chk.checkName}</span>
                              <Badge tone="neutral">{chk.checkKind}</Badge>
                            </div>
                            <p className="mt-0.5 text-slate-600 dark:text-slate-300">{chk.message}</p>
                            <HealthDetails details={chk.details} />
                          </div>
                          <Badge tone={healthTone(chk.status)}>{chk.status}</Badge>
                        </div>
                      ))}
                    </div>
                  )}
                </div>
              ))}
            </div>
          )}

          {health && health.alerts.length > 0 && (
            <div className="rounded-lg border border-slate-200 dark:border-slate-700">
              <div className="flex items-center gap-2 border-b border-slate-200 bg-slate-50 px-3 py-2 text-xs font-semibold text-slate-700 dark:border-slate-700 dark:bg-slate-800/70 dark:text-slate-200">
                <AlertTriangle size={14} className="text-amber-600" />
                <span>{isEn ? "Data Health Alerts" : "数据质量告警列表"} ({health.alerts.length})</span>
              </div>
              <div className="divide-y divide-slate-100 dark:divide-slate-800">
                {health.alerts.map((al) => (
                  <div key={al.id} className="flex flex-wrap items-center justify-between gap-2 px-3 py-2 text-xs">
                    <div className="min-w-0">
                      <div className="flex items-center gap-2">
                        <Badge tone={healthTone(al.status)}>{al.status}</Badge>
                        <Badge tone={healthTone(al.severity)}>{al.severity}</Badge>
                        <span className="font-mono font-medium text-slate-800 dark:text-slate-100">
                          {al.objectType} · {al.checkName}
                        </span>
                      </div>
                      <p className="mt-0.5 text-slate-600 dark:text-slate-300">{al.message}</p>
                      <HealthDetails details={al.details} />
                    </div>
                    {al.status !== "RESOLVED" && (
                      <div className="flex items-center gap-1.5">
                        {al.status === "OPEN" && (
                          <Button size="sm" variant="default" onClick={() => void handleAlertAction(al.id, "ack")}>
                            {isEn ? "Ack" : "确认"}
                          </Button>
                        )}
                        <Button
                          size="sm"
                          variant="primary"
                          icon={<CheckCircle2 size={12} />}
                          onClick={() => void handleAlertAction(al.id, "resolve")}
                        >
                          {isEn ? "Resolve" : "闭环"}
                        </Button>
                      </div>
                    )}
                  </div>
                ))}
              </div>
            </div>
          )}
        </CardBody>
      </Card>
    </div>
  );
}
