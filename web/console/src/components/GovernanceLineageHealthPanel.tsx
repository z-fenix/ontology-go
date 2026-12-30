import {
  Activity,
  AlertTriangle,
  ArrowRight,
  CheckCircle2,
  GitBranch,
  KeyRound,
  Layers,
  Play,
  RefreshCw,
  ShieldAlert,
  SlidersHorizontal,
  X,
} from "lucide-react";
import { useCallback, useEffect, useMemo, useState } from "react";
import { useTranslation } from "react-i18next";
import {
  ackHealthAlert,
  analyzeOntologyImpact,
  analyzeVersionImpact,
  getLineage,
  getOntologyHealth,
  overrideHealthCircuit,
  resolveHealthAlert,
  runOntologyHealth,
  type SessionConfig,
} from "../api";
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
  SegmentedControl,
  Select,
  Textarea,
  type BadgeTone,
} from "../design-system";
import { getCurrentLocale, type AppLocale } from "../i18n";
import { resolveLabel, translateApiError } from "../i18n/ontology";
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
    case "PIPELINE_COLUMN":
    case "MATERIALIZATION":
      return 2;
    case "ICEBERG_DATASET":
    case "DATASET_COLUMN":
      return 3;
    case "OBJECT_TYPE":
    case "SHARED_PROPERTY":
    case "INTERFACE_TYPE":
    case "LINK_TYPE":
    case "PROPERTY":
    case "LINK_PROPERTY":
    case "CODE_RULE":
      return 4;
    case "ACTION_TYPE":
    case "ACTION_PARAMETER":
    case "ACTION_WRITE":
    case "FUNCTION_TYPE":
    case "AUTOMATION_TYPE":
    case "WRITEBACK_SINK":
    case "WEBHOOK":
      return 5;
    case "OBJECT_VIEW":
    case "WORKSHOP_APP":
    case "WORKSHOP_WIDGET":
    case "QUIVER_BOARD":
    case "LIVE_REPORT":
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
    case "PIPELINE_COLUMN":
    case "MATERIALIZATION":
    case "ICEBERG_DATASET":
    case "DATASET_COLUMN":
      return "amber";
    case "OBJECT_TYPE":
    case "SHARED_PROPERTY":
    case "INTERFACE_TYPE":
    case "PROPERTY":
    case "LINK_PROPERTY":
      return "blue";
    case "LINK_TYPE":
    case "CODE_RULE":
      return "amber";
    case "ACTION_TYPE":
    case "ACTION_PARAMETER":
    case "ACTION_WRITE":
    case "AUTOMATION_TYPE":
    case "WRITEBACK_SINK":
      return "green";
    case "FUNCTION_TYPE":
    case "WEBHOOK":
    case "OBJECT_VIEW":
    case "WORKSHOP_APP":
    case "WORKSHOP_WIDGET":
    case "QUIVER_BOARD":
    case "LIVE_REPORT":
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

/** Sample objects, invariant metadata, and error details behind a check; samplePKs are sent to ontology owners only. */
function HealthDetails({ details, checkKind }: { details?: Record<string, unknown>; checkKind?: string }) {
  const { t } = useTranslation();
  const samples = Array.isArray(details?.samplePKs) ? details.samplePKs.map(String) : [];
  const error = typeof details?.error === "string" ? details.error : "";
  const isInvariant = checkKind === "CROSS_OBJECT_INVARIANT";
  const invKind = typeof details?.invariantKind === "string" ? details.invariantKind : "";
  const invLink = typeof details?.link === "string" ? details.link : "";
  const violationCount = typeof details?.violationCount === "number" ? details.violationCount : undefined;
  if (!samples.length && !error && !isInvariant) return null;
  return (
    <div className="mt-1 flex flex-col gap-1">
      {isInvariant && (
        <div className="flex flex-wrap items-center gap-1.5" data-testid="cross-object-invariant-meta">
          <Badge tone="ai">
            {invKind === "LINK_CARDINALITY"
              ? t("aipSubgraphMatrix.invariantCardinality")
              : invKind === "AGGREGATE_EQUALITY"
                ? t("aipSubgraphMatrix.invariantAggregate")
                : invKind || t("aipSubgraphMatrix.invariantBadge")}
          </Badge>
          {invLink && (
            <Badge tone="blue" mono>
              link:{invLink}
            </Badge>
          )}
          {violationCount !== undefined && (
            <Badge tone={violationCount > 0 ? "red" : "green"} mono>
              {t("aipSubgraphMatrix.invariantViolations", { count: violationCount })}
            </Badge>
          )}
        </div>
      )}
      {samples.length > 0 && (
        <div className="flex flex-wrap items-center gap-1" data-testid="invariant-sample-pks">
          <span className="text-[11px]" style={{ color: "var(--text-muted)" }}>
            {isInvariant ? t("aipSubgraphMatrix.invariantSamplePks") : t("common.sampleObjects")}:
          </span>
          {samples.map((pk) => (
            <Badge key={pk} tone="neutral" mono>
              {pk}
            </Badge>
          ))}
        </div>
      )}
      {error && (
        <p className="mt-0.5 break-words font-mono text-[11px]" style={{ color: "var(--text-muted)" }}>
          {error}
        </p>
      )}
    </div>
  );
}

export function GovernanceLineageHealthPanel({ mode, ontology, session }: GovernanceLineageHealthPanelProps) {
  const { t, i18n } = useTranslation();
  const locale = (i18n.language || getCurrentLocale()) as AppLocale;

  // Lineage & Blast Radius state
  const [scope, setScope] = useState<"full" | "static">("full");
  const [granularity, setGranularity] = useState<"property" | "asset">("property");
  const [fullLineage, setFullLineage] = useState<LineageResponse | null>(null);
  const [lineage, setLineage] = useState<LineageResponse | null>(null);
  const [selectedNode, setSelectedNode] = useState<string>("");
  const [direction, setDirection] = useState<"both" | "upstream" | "downstream">("both");
  const [depth, setDepth] = useState<number>(6);
  const [impact, setImpact] = useState<ImpactReport | null>(null);
  const [impactMode, setImpactMode] = useState<"version" | "node">("version");
  const [lineageBusy, setLineageBusy] = useState(false);
  const [lineageErr, setLineageErr] = useState("");

  // Data Health & Circuit-Breaker state
  const [health, setHealth] = useState<OntologyHealthReport | null>(null);
  const [healthBusy, setHealthBusy] = useState(false);
  const [healthErr, setHealthErr] = useState("");
  const [healthNotice, setHealthNotice] = useState("");

  // Emergency single-use circuit override modal
  const [overrideOpen, setOverrideOpen] = useState(false);
  const [ovObjectType, setOvObjectType] = useState("");
  const [ovCheckName, setOvCheckName] = useState("");
  const [ovTargetKind, setOvTargetKind] = useState<"" | "PIPELINE" | "MATERIALIZATION">("");
  const [ovExpiresMin, setOvExpiresMin] = useState("60");
  const [ovJustification, setOvJustification] = useState("");
  const [ovBusy, setOvBusy] = useState(false);
  const [ovErr, setOvErr] = useState("");

  const loadLineage = useCallback(async () => {
    setLineageBusy(true);
    setLineageErr("");
    try {
      const full = await getLineage(session, { version: ontology.version, scope, granularity });
      setFullLineage(full);
      if (selectedNode) {
        const sub = await getLineage(session, { node: selectedNode, direction, depth, version: ontology.version, scope, granularity });
        setLineage(sub);
      } else {
        setLineage(full);
      }
    } catch (e) {
      setLineageErr(translateApiError(e, t));
    } finally {
      setLineageBusy(false);
    }
  }, [session, ontology.version, scope, granularity, selectedNode, direction, depth, t]);

  const runImpact = useCallback(async () => {
    setLineageBusy(true);
    setLineageErr("");
    try {
      if (selectedNode) {
        const rep = await analyzeOntologyImpact(session, { node: selectedNode, scope, granularity });
        setImpact(rep);
        setImpactMode("node");
      } else {
        const rep = await analyzeVersionImpact(session, ontology.version, { scope, granularity });
        setImpact(rep);
        setImpactMode("version");
      }
    } catch (e) {
      setLineageErr(translateApiError(e, t));
    } finally {
      setLineageBusy(false);
    }
  }, [session, ontology.version, selectedNode, scope, granularity, t]);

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
    setHealthNotice("");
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

  const openOverrideModal = useCallback(
    (objectType?: string, checkName?: string) => {
      const fallbackOT =
        objectType ||
        health?.objects.find((o) => o.circuitOpen)?.objectType ||
        health?.objects[0]?.objectType ||
        Object.keys(ontology.objectTypes ?? {})[0] ||
        "";
      setOvObjectType(fallbackOT);
      setOvCheckName(checkName ?? "");
      setOvTargetKind("");
      setOvExpiresMin("60");
      setOvJustification("");
      setOvErr("");
      setOverrideOpen(true);
    },
    [health, ontology.objectTypes],
  );

  const submitCircuitOverride = useCallback(async () => {
    const trimmed = ovJustification.trim();
    if (trimmed.length < 10) {
      setOvErr(t("dataHealth.overrideJustificationShort"));
      return;
    }
    setOvBusy(true);
    setOvErr("");
    try {
      const res = await overrideHealthCircuit(session, {
        objectType: ovObjectType,
        checkName: ovCheckName.trim() || undefined,
        targetKind: ovTargetKind,
        justification: trimmed,
        expiresInMinutes: Math.max(1, Math.min(1440, Number(ovExpiresMin) || 60)),
      });
      setOverrideOpen(false);
      setHealthNotice(
        t("dataHealth.overrideSuccess", {
          id: res.override.id,
          reopened: res.reopenedEvents ?? 0,
        }),
      );
      await loadHealth();
    } catch (e) {
      setOvErr(translateApiError(e, t));
    } finally {
      setOvBusy(false);
    }
  }, [session, ovObjectType, ovCheckName, ovTargetKind, ovExpiresMin, ovJustification, loadHealth, t]);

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

  const checkKindLabel = useCallback(
    (kind: string) => {
      if (kind === "CROSS_OBJECT_INVARIANT") {
        return t("aipSubgraphMatrix.invariantBadge");
      }
      const key = `dataHealth.kind_${kind}`;
      const translated = t(key);
      return translated === key ? kind : translated;
    },
    [t],
  );

  const statusLabel = useCallback(
    (status: string) => {
      const key = `dataHealth.status_${status}`;
      const translated = t(key);
      return translated === key ? status : translated;
    },
    [t],
  );

  const riskLabel = useCallback(
    (risk: string) => {
      const key = `globalLineage.risk_${risk}`;
      const translated = t(key);
      return translated === key ? risk : translated;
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
                  value={granularity}
                  onChange={(val) => {
                    setGranularity(val);
                    setSelectedNode("");
                    setImpact(null);
                  }}
                  options={[
                    { value: "property", label: t("globalLineage.granularityProperty"), icon: <SlidersHorizontal size={12} /> },
                    { value: "asset", label: t("globalLineage.granularityAsset") },
                  ]}
                  data-testid="lineage-granularity-toggle"
                />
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
                <Button
                  size="sm"
                  variant="default"
                  icon={<GitBranch size={13} />}
                  onClick={() => void runImpact()}
                  disabled={lineageBusy}
                  data-testid="lineage-impact-btn"
                >
                  {selectedNode ? t("globalLineage.analyzeNodeImpactBtn") : t("globalLineage.analyzeImpactBtn")}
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
                  className="w-full"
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
                className="w-full"
                value={direction}
                onChange={(e) => setDirection(e.target.value as "both" | "upstream" | "downstream")}
                disabled={!selectedNode}
              >
                <option value="both">{t("globalLineage.directionBoth")}</option>
                <option value="upstream">{t("globalLineage.directionUpstream")}</option>
                <option value="downstream">{t("globalLineage.directionDownstream")}</option>
              </Select>
              <Select className="w-full" value={String(depth)} onChange={(e) => setDepth(Number(e.target.value))} disabled={!selectedNode}>
                {[1, 2, 3, 4, 6, 8].map((d) => (
                  <option key={d} value={d}>
                    {t("globalLineage.depthLabel", { hops: d })}
                  </option>
                ))}
              </Select>
            </div>

            {focusCounts && (
              <div
                className="flex flex-wrap items-center justify-between gap-2 rounded-lg border px-3 py-2 text-xs"
                style={{ borderColor: "var(--accent)", background: "var(--accent-soft)", color: "var(--text-primary)" }}
              >
                <span className="font-medium">
                  {t("globalLineage.focusSummary", focusCounts)}
                </span>
                <Button size="xs" icon={<X size={11} />} onClick={() => setSelectedNode("")}>
                  {t("globalLineage.clearFocusBtn")}
                </Button>
              </div>
            )}

            {impact && (
              <div
                className="rounded-lg border p-3"
                style={{ borderColor: "var(--border-subtle)", background: "var(--bg-surface-2)" }}
                data-testid="lineage-impact-report"
              >
                <div className="flex flex-wrap items-center justify-between gap-2">
                  <div className="flex items-center gap-2 text-sm font-medium" style={{ color: "var(--text-primary)" }}>
                    <ShieldAlert size={15} className="text-amber-500" />
                    <span>
                      {impactMode === "node"
                        ? `${t("globalLineage.nodeImpactHeading")}: ${impact.seedNodes?.join(", ") || selectedNode}`
                        : t("globalLineage.versionImpactHeading", {
                            from: impact.fromVersion,
                            to: impact.toVersion ?? impact.fromVersion,
                          })}
                    </span>
                  </div>
                  <div className="flex flex-wrap items-center gap-2">
                    <Badge tone={healthTone(impact.riskLevel)}>{riskLabel(impact.riskLevel)}</Badge>
                    {impactMode === "version" && (
                      <>
                        <Badge tone="neutral">{t("globalLineage.changesCount", { count: impact.changes?.length ?? 0 })}</Badge>
                        <Badge tone={impact.breakingCount > 0 ? "red" : "neutral"}>
                          {t("globalLineage.breakingCount", { count: impact.breakingCount })}
                        </Badge>
                      </>
                    )}
                    <Badge tone="blue">{t("globalLineage.downstreamImpactedCount", { count: impact.impacted?.length ?? 0 })}</Badge>
                  </div>
                </div>
                {impact.changes && impact.changes.length > 0 && (
                  <div className="mt-2.5 space-y-1.5 border-t pt-2.5" style={{ borderColor: "var(--border-subtle)" }}>
                    <div className="text-[11px] font-semibold uppercase tracking-wide" style={{ color: "var(--text-muted)" }}>
                      {t("globalLineage.detectedSchemaChanges")}
                    </div>
                    <div className="flex flex-col gap-1">
                      {impact.changes.map((chg, idx) => (
                        <div
                          key={`${chg.kind}-${chg.path}-${idx}`}
                          className="flex flex-wrap items-center gap-2 rounded border px-2.5 py-1 text-xs"
                          style={{ borderColor: "var(--border-subtle)", background: "var(--bg-surface)" }}
                        >
                          <Badge tone={chg.breaking ? "red" : "blue"} mono>
                            {chg.kind}
                          </Badge>
                          <span className="font-mono" style={{ color: "var(--text-primary)" }}>{chg.path}</span>
                          {chg.detail && <span style={{ color: "var(--text-muted)" }}>— {chg.detail}</span>}
                        </div>
                      ))}
                    </div>
                  </div>
                )}
                {impact.impacted && impact.impacted.length > 0 && (
                  <div className="mt-2 flex flex-wrap gap-1.5">
                    {impact.impacted.slice(0, 14).map((item) => (
                      <button
                        key={item.node.id}
                        type="button"
                        onClick={() => setSelectedNode(item.node.id)}
                        className="rounded border px-2 py-0.5 text-xs transition hover:border-blue-400"
                        style={{ borderColor: "var(--border-subtle)", background: "var(--bg-surface)", color: "var(--text-secondary)" }}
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
                    className="rounded-lg border p-3"
                    style={{ borderColor: "var(--border-subtle)", background: "var(--bg-surface-2)" }}
                    data-testid={`lineage-layer-${col.layer}`}
                  >
                    <div className="mb-2 flex items-center justify-between gap-2">
                      <span className="truncate text-[11.5px] font-semibold" style={{ color: "var(--text-primary)" }}>
                        {col.title}
                      </span>
                      <Badge tone={col.nodes.length > 0 ? "blue" : "neutral"}>{col.nodes.length}</Badge>
                    </div>
                    <div className="max-h-72 space-y-1.5 overflow-y-auto pr-1">
                      {col.nodes.length === 0 ? (
                        <div className="py-4 text-center text-[11.5px]" style={{ color: "var(--text-muted)" }}>—</div>
                      ) : (
                        col.nodes.map((n) => {
                          const active = selectedNode === n.id;
                          const blasted = impactedNodeSet.has(n.id);
                          return (
                            <button
                              key={n.id}
                              type="button"
                              onClick={() => setSelectedNode(active ? "" : n.id)}
                              className="w-full rounded-md border px-2.5 py-1.5 text-left text-xs transition"
                              style={{
                                borderColor: active
                                  ? "var(--accent)"
                                  : blasted
                                    ? "var(--warning, #d97706)"
                                    : "var(--border-subtle)",
                                background: active
                                  ? "var(--accent-soft)"
                                  : blasted
                                    ? "rgba(217, 119, 6, 0.14)"
                                    : "var(--bg-surface)",
                                color: "var(--text-primary)",
                              }}
                            >
                              <div className="flex items-center justify-between gap-1.5">
                                <span className="min-w-0 truncate font-mono font-medium">{n.label}</span>
                                <span className="shrink-0">
                                  <Badge tone={kindTone(n.kind)}>{kindLabel(n.kind)}</Badge>
                                </span>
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
              <div className="rounded-lg border" style={{ borderColor: "var(--border-subtle)", background: "var(--bg-surface)" }}>
                <div
                  className="border-b px-3 py-2 text-xs font-medium"
                  style={{ borderColor: "var(--border-subtle)", background: "var(--bg-surface-2)", color: "var(--text-secondary)" }}
                >
                  {t("globalLineage.edgesHeading")} ({lineage!.edges.length})
                </div>
                <div className="max-h-56 divide-y overflow-y-auto text-xs" style={{ borderColor: "var(--border-subtle)" }}>
                  {lineage!.edges.slice(0, 80).map((e, idx) => (
                    <div key={`${e.from}-${e.to}-${idx}`} className="flex items-center gap-2 px-3 py-1.5 font-mono">
                      <span className="truncate" style={{ color: "var(--text-primary)" }}>{e.from}</span>
                      <ArrowRight size={12} className="shrink-0" style={{ color: "var(--text-muted)" }} />
                      <Badge tone="neutral">{e.relation}</Badge>
                      <ArrowRight size={12} className="shrink-0" style={{ color: "var(--text-muted)" }} />
                      <span className="truncate" style={{ color: "var(--accent)" }}>{e.to}</span>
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

  // Data Health & Circuit-Breaker Mode
  const objectNames = Object.keys(ontology.objectTypes ?? {}).sort();
  return (
    <div className="space-y-4" data-testid="data-health-panel">
      <Card>
        <CardHeader
          title={t("dataHealth.title")}
          subtitle={
            health
              ? t("dataHealth.subtitleLoaded", {
                  healthy: health.healthyCount,
                  total: health.totalChecks,
                  openAlerts: health.alerts.filter((a) => a.status === "OPEN").length,
                })
              : t("dataHealth.subtitleDefault")
          }
          action={
            <div className="flex flex-wrap items-center gap-2">
              {health?.circuitOpen && (
                <Badge tone="red" data-testid="health-circuit-open-badge">
                  {t("dataHealth.circuitOpenBadge")}
                </Badge>
              )}
              {health && <Badge tone={healthTone(health.overallStatus)}>{statusLabel(health.overallStatus)}</Badge>}
              <Button
                size="sm"
                variant="default"
                icon={<KeyRound size={13} />}
                onClick={() => openOverrideModal()}
                disabled={healthBusy}
                data-testid="health-circuit-override-btn"
              >
                {t("dataHealth.overrideBtn")}
              </Button>
              <Button size="sm" variant="primary" icon={<Play size={13} />} onClick={() => void triggerHealthRun()} disabled={healthBusy}>
                {t("dataHealth.runBtn")}
              </Button>
              <Button size="sm" variant="default" icon={<RefreshCw size={13} />} onClick={() => void loadHealth()} disabled={healthBusy}>
                {t("dataHealth.refreshBtn")}
              </Button>
            </div>
          }
        />
        <CardBody className="space-y-4">
          {healthErr && <Callout tone="danger">{healthErr}</Callout>}
          {healthNotice && <Callout tone="success">{healthNotice}</Callout>}
          {health?.circuitOpen && <Callout tone="danger">{t("dataHealth.circuitOpenBanner")}</Callout>}

          {!health || health.objects.length === 0 ? (
            <EmptyState title={t("dataHealth.emptyTitle")} description={t("dataHealth.emptyDesc")} />
          ) : (
            <div className="grid grid-cols-1 gap-3 lg:grid-cols-2">
              {health.objects.map((obj) => {
                const otTitle = resolveLabel(ontology.objectTypes?.[obj.objectType], locale, obj.displayName || obj.objectType);
                return (
                <div
                  key={obj.objectType}
                  className="rounded-lg border p-3.5"
                  style={{
                    borderColor: obj.circuitOpen ? "rgba(225, 29, 72, 0.55)" : "var(--border-subtle)",
                    background: obj.circuitOpen ? "rgba(225, 29, 72, 0.08)" : "var(--bg-surface-2)",
                  }}
                >
                  <div className="mb-2.5 flex flex-wrap items-center justify-between gap-2">
                    <div className="flex min-w-0 items-center gap-2">
                      <Activity size={14} className="shrink-0" style={{ color: "var(--accent)" }} />
                      <span className="truncate font-semibold" style={{ color: "var(--text-primary)" }}>{otTitle}</span>
                      <span className="shrink-0 font-mono text-xs" style={{ color: "var(--text-muted)" }}>{obj.objectType}</span>
                    </div>
                    <div className="flex shrink-0 items-center gap-1.5">
                      {obj.circuitOpen && (
                        <>
                          <Badge tone="red">{t("dataHealth.circuitOpenBadge")}</Badge>
                          <Button size="xs" variant="default" icon={<KeyRound size={11} />} onClick={() => openOverrideModal(obj.objectType)}>
                            {t("dataHealth.overrideBtn")}
                          </Button>
                        </>
                      )}
                      <Badge tone={healthTone(obj.status)}>{statusLabel(obj.status)}</Badge>
                    </div>
                  </div>
                  {obj.checks.length === 0 ? (
                    <p className="text-xs" style={{ color: "var(--text-muted)" }}>{t("dataHealth.baselineHint")}</p>
                  ) : (
                    <div className="space-y-2">
                      {obj.checks.map((chk) => (
                        <div
                          key={chk.checkName}
                          className="flex items-start justify-between gap-2.5 rounded border px-2.5 py-2 text-xs"
                          style={{ borderColor: "var(--border-subtle)", background: "var(--bg-surface)" }}
                        >
                          <div className="min-w-0 flex-1">
                            <div className="flex flex-wrap items-center gap-1.5 font-medium" style={{ color: "var(--text-primary)" }}>
                              <span className="break-all font-mono">{chk.checkName}</span>
                              <Badge tone="neutral">{checkKindLabel(chk.checkKind)}</Badge>
                              {chk.onFailure === "BLOCK_DOWNSTREAM" && (
                                <Badge tone={chk.circuitOpen ? "red" : "amber"}>{t("dataHealth.policyBlockDownstream")}</Badge>
                              )}
                            </div>
                            <p className="mt-0.5 break-words" style={{ color: "var(--text-secondary)" }}>{chk.message}</p>
                            <HealthDetails details={chk.details} checkKind={chk.checkKind} />
                          </div>
                          <div className="flex shrink-0 flex-col items-end gap-1">
                            <Badge tone={healthTone(chk.status)}>{statusLabel(chk.status)}</Badge>
                            {chk.circuitOpen && (
                              <Button
                                size="xs"
                                variant="default"
                                onClick={() => openOverrideModal(obj.objectType, chk.checkName)}
                              >
                                {t("dataHealth.overrideBtn")}
                              </Button>
                            )}
                          </div>
                        </div>
                      ))}
                    </div>
                  )}
                </div>
                );
              })}
            </div>
          )}

          {health?.activeOverrides && health.activeOverrides.length > 0 && (
            <div
              className="rounded-lg border"
              style={{ borderColor: "rgba(217, 119, 6, 0.45)", background: "rgba(217, 119, 6, 0.08)" }}
            >
              <div
                className="flex items-center gap-2 border-b px-3 py-2 text-xs font-semibold"
                style={{ borderColor: "rgba(217, 119, 6, 0.3)", color: "var(--text-primary)" }}
              >
                <KeyRound size={13} className="text-amber-500" />
                <span>
                  {t("dataHealth.activeOverridesHeading")} ({health.activeOverrides.length})
                </span>
              </div>
              <div className="divide-y" style={{ borderColor: "rgba(217, 119, 6, 0.2)" }}>
                {health.activeOverrides.map((ov) => (
                  <div key={ov.id} className="flex flex-wrap items-center justify-between gap-2 px-3 py-2 text-xs">
                    <div className="min-w-0 flex-1">
                      <div className="flex flex-wrap items-center gap-1.5 font-mono">
                        <Badge tone="amber">{ov.objectType}</Badge>
                        {ov.checkName && <Badge tone="neutral">{ov.checkName}</Badge>}
                        {ov.targetKind && <Badge tone="blue">{ov.targetKind}</Badge>}
                        <span style={{ color: "var(--text-primary)" }}>{ov.overriddenBy}</span>
                      </div>
                      <p className="mt-0.5" style={{ color: "var(--text-secondary)" }}>{ov.justification}</p>
                    </div>
                    <span className="shrink-0 font-mono text-[11px]" style={{ color: "var(--text-muted)" }}>
                      {new Date(ov.expiresAt).toLocaleString()}
                    </span>
                  </div>
                ))}
              </div>
            </div>
          )}

          {health && health.alerts.length > 0 && (
            <div className="rounded-lg border" style={{ borderColor: "var(--border-subtle)", background: "var(--bg-surface)" }}>
              <div
                className="flex items-center gap-2 border-b px-3 py-2 text-xs font-semibold"
                style={{ borderColor: "var(--border-subtle)", background: "var(--bg-surface-2)", color: "var(--text-primary)" }}
              >
                <AlertTriangle size={14} className="text-amber-500" />
                <span>
                  {t("dataHealth.alertsHeading")} ({health.alerts.length})
                </span>
              </div>
              <div className="divide-y" style={{ borderColor: "var(--border-subtle)" }}>
                {health.alerts.map((al) => (
                  <div key={al.id} className="flex flex-wrap items-center justify-between gap-2 px-3 py-2 text-xs">
                    <div className="min-w-0 flex-1">
                      <div className="flex flex-wrap items-center gap-2">
                        <Badge tone={healthTone(al.status)}>{statusLabel(al.status)}</Badge>
                        <Badge tone={healthTone(al.severity)}>{statusLabel(al.severity)}</Badge>
                        <span className="break-all font-mono font-medium" style={{ color: "var(--text-primary)" }}>
                          {al.objectType} · {al.checkName}
                        </span>
                      </div>
                      <p className="mt-0.5" style={{ color: "var(--text-secondary)" }}>{al.message}</p>
                      <HealthDetails details={al.details} />
                    </div>
                    {al.status !== "RESOLVED" && (
                      <div className="flex shrink-0 items-center gap-1.5">
                        {al.status === "OPEN" && (
                          <Button size="sm" variant="default" onClick={() => void handleAlertAction(al.id, "ack")}>
                            {t("dataHealth.ackBtn")}
                          </Button>
                        )}
                        <Button
                          size="sm"
                          variant="primary"
                          icon={<CheckCircle2 size={12} />}
                          onClick={() => void handleAlertAction(al.id, "resolve")}
                        >
                          {t("dataHealth.resolveBtn")}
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

      <Modal
        open={overrideOpen}
        onClose={() => setOverrideOpen(false)}
        title={t("dataHealth.overrideModalTitle")}
        footer={
          <div className="flex justify-end gap-2">
            <Button size="sm" variant="default" onClick={() => setOverrideOpen(false)} disabled={ovBusy}>
              {t("dataHealth.overrideCancelBtn")}
            </Button>
            <Button
              size="sm"
              variant="primary"
              icon={<KeyRound size={13} />}
              onClick={() => void submitCircuitOverride()}
              loading={ovBusy}
              data-testid="health-override-submit-btn"
            >
              {t("dataHealth.overrideSubmitBtn")}
            </Button>
          </div>
        }
      >
        <div className="space-y-3" data-testid="health-circuit-override-modal">
          <p className="text-xs" style={{ color: "var(--text-secondary)" }}>{t("dataHealth.overrideModalDesc")}</p>
          {ovErr && <Callout tone="danger">{ovErr}</Callout>}
          <div className="grid grid-cols-1 gap-3 sm:grid-cols-2">
            <div>
              <FieldLabel>{t("dataHealth.overrideObjectTypeLabel")}</FieldLabel>
              <Select
                className="w-full"
                value={ovObjectType}
                onChange={(e) => setOvObjectType(e.target.value)}
                data-testid="health-override-ot-select"
              >
                {objectNames.map((n) => (
                  <option key={n} value={n}>
                    {n}
                  </option>
                ))}
              </Select>
            </div>
            <div>
              <FieldLabel>{t("dataHealth.overrideTargetKindLabel")}</FieldLabel>
              <Select
                className="w-full"
                value={ovTargetKind}
                onChange={(e) => setOvTargetKind(e.target.value as "" | "PIPELINE" | "MATERIALIZATION")}
              >
                <option value="">{t("dataHealth.overrideTargetAll")}</option>
                <option value="PIPELINE">{t("dataHealth.overrideTargetPipeline")}</option>
                <option value="MATERIALIZATION">{t("dataHealth.overrideTargetMat")}</option>
              </Select>
            </div>
          </div>
          <div className="grid grid-cols-1 gap-3 sm:grid-cols-2">
            <div>
              <FieldLabel>{t("dataHealth.overrideCheckLabel")}</FieldLabel>
              <Input
                className="w-full"
                value={ovCheckName}
                onChange={(e) => setOvCheckName(e.target.value)}
                placeholder={t("dataHealth.overrideCheckPlaceholder")}
              />
            </div>
            <div>
              <FieldLabel>{t("dataHealth.overrideExpiresLabel")}</FieldLabel>
              <Input
                className="w-full"
                type="number"
                min={1}
                max={1440}
                value={ovExpiresMin}
                onChange={(e) => setOvExpiresMin(e.target.value)}
              />
            </div>
          </div>
          <div>
            <FieldLabel>{t("dataHealth.overrideJustificationLabel")}</FieldLabel>
            <Textarea
              className="w-full"
              rows={3}
              value={ovJustification}
              onChange={(e) => setOvJustification(e.target.value)}
              placeholder={t("dataHealth.overrideJustificationPlaceholder")}
              data-testid="health-override-justification-input"
            />
          </div>
        </div>
      </Modal>
    </div>
  );
}
