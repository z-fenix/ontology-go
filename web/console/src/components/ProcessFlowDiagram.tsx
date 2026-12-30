import { Activity, AlertTriangle, GitBranch, RotateCcw, X } from "lucide-react";
import { useMemo } from "react";
import { useTranslation } from "react-i18next";
import { Badge, Button, Callout, Spinner } from "../design-system";
import { getCurrentLocale } from "../i18n";
import { resolveEnumLabel } from "../i18n/ontology";
import type {
  CompiledOntology,
  ProcessAnalyzeResponse,
  ProcessFlowEdge,
  ProcessFlowNode,
  ProcessFlowVariant,
} from "../types";

export interface ProcessFlowCohortSelection {
  kind: "node" | "edge" | "variant";
  key: string;
  label: string;
}

interface ProcessFlowDiagramProps {
  ontology?: CompiledOntology;
  data: ProcessAnalyzeResponse | null;
  loading?: boolean;
  error?: string | null;
  compact?: boolean;
  activeCohort?: ProcessFlowCohortSelection | null;
  onNodeClick?: (node: ProcessFlowNode) => void;
  onEdgeClick?: (edge: ProcessFlowEdge) => void;
  onVariantClick?: (variant: ProcessFlowVariant, index: number) => void;
  onClearCohort?: () => void;
}

export function formatProcessDuration(seconds: number, locale: string): string {
  if (!Number.isFinite(seconds) || seconds <= 0) {
    return locale === "en-US" ? "0s" : "0 秒";
  }
  const isEn = locale === "en-US";
  if (seconds < 60) {
    const v = Math.round(seconds);
    return isEn ? `${v}s` : `${v} 秒`;
  }
  if (seconds < 3600) {
    const v = (seconds / 60).toFixed(seconds < 600 ? 1 : 0);
    return isEn ? `${v}m` : `${v} 分`;
  }
  if (seconds < 86400) {
    const v = (seconds / 3600).toFixed(1);
    return isEn ? `${v}h` : `${v} 小时`;
  }
  const v = (seconds / 86400).toFixed(1);
  return isEn ? `${v}d` : `${v} 天`;
}

function orderProcessNodes(
  nodes: ProcessFlowNode[],
  edges: ProcessFlowEdge[],
  initialState?: string,
): ProcessFlowNode[] {
  if (nodes.length <= 1) return nodes;
  const byState = new Map(nodes.map((n) => [n.state, n]));
  const forwardAdj = new Map<string, string[]>();
  const inDegree = new Map<string, number>();
  for (const n of nodes) {
    forwardAdj.set(n.state, []);
    inDegree.set(n.state, 0);
  }
  for (const e of edges) {
    if (e.isRework || e.fromState === e.toState) continue;
    if (!byState.has(e.fromState) || !byState.has(e.toState)) continue;
    forwardAdj.get(e.fromState)!.push(e.toState);
    inDegree.set(e.toState, (inDegree.get(e.toState) ?? 0) + 1);
  }

  const visited = new Set<string>();
  const ordered: ProcessFlowNode[] = [];
  const queue: string[] = [];

  if (initialState && byState.has(initialState)) {
    queue.push(initialState);
    visited.add(initialState);
  }

  const roots = nodes
    .filter((n) => !n.isTerminal && !visited.has(n.state) && (inDegree.get(n.state) ?? 0) === 0)
    .sort((a, b) => b.enteredCount - a.enteredCount || a.state.localeCompare(b.state));
  for (const r of roots) {
    queue.push(r.state);
    visited.add(r.state);
  }

  while (queue.length > 0) {
    const cur = queue.shift()!;
    const node = byState.get(cur);
    if (node) ordered.push(node);
    const nexts = (forwardAdj.get(cur) ?? []).filter((s) => !visited.has(s));
    nexts.sort((a, b) => {
      const na = byState.get(a)!;
      const nb = byState.get(b)!;
      if (na.isTerminal !== nb.isTerminal) return na.isTerminal ? 1 : -1;
      return nb.enteredCount - na.enteredCount || a.localeCompare(b);
    });
    for (const nx of nexts) {
      visited.add(nx);
      queue.push(nx);
    }
  }

  const remaining = nodes
    .filter((n) => !visited.has(n.state))
    .sort((a, b) => {
      if (a.isTerminal !== b.isTerminal) return a.isTerminal ? 1 : -1;
      return b.enteredCount - a.enteredCount || a.state.localeCompare(b.state);
    });
  ordered.push(...remaining);

  // Keep terminal states cleanly anchored on the right side.
  const nonTerm = ordered.filter((n) => !n.isTerminal);
  const term = ordered.filter((n) => n.isTerminal);
  return [...nonTerm, ...term];
}

function nodeAccentColor(node: ProcessFlowNode, slaThresholdSeconds?: number): string {
  if (node.isTerminal) return "#64748b";
  if (node.slaBreachCount > 0) return "#ef4444";
  if (slaThresholdSeconds && slaThresholdSeconds > 0 && node.p95DwellSeconds >= slaThresholdSeconds * 0.7) {
    return "#f59e0b";
  }
  return "#10b981";
}

function truncateSvgText(text: string, maxChars: number): string {
  if (text.length <= maxChars) return text;
  return text.slice(0, Math.max(1, maxChars - 1)) + "…";
}

export function ProcessFlowDiagram({
  ontology,
  data,
  loading,
  error,
  compact = false,
  activeCohort,
  onNodeClick,
  onEdgeClick,
  onVariantClick,
  onClearCohort,
}: ProcessFlowDiagramProps) {
  const { t } = useTranslation();
  const locale = getCurrentLocale();

  const otSpec = data?.objectType ? ontology?.objectTypes?.[data.objectType] : undefined;
  const statePropSpec = data?.stateProperty ? otSpec?.properties?.[data.stateProperty] : undefined;
  const initialState = otSpec?.stateMachine?.initial;

  const stateLabel = (raw: string): string => {
    if (!ontology) return raw;
    return resolveEnumLabel(raw, statePropSpec, ontology, locale).label || raw;
  };

  const orderedNodes = useMemo(
    () => orderProcessNodes(data?.nodes ?? [], data?.edges ?? [], initialState),
    [data?.nodes, data?.edges, initialState],
  );

  const layout = useMemo(() => {
    const nodeW = compact ? 168 : 192;
    const nodeH = compact ? 96 : 106;
    const gapX = compact ? 64 : 78;
    const padX = 28;
    const topSpace = 66;
    const bottomSpace = 72;
    const nodeY = topSpace;

    const indexByState = new Map<string, number>();
    const posByState = new Map<string, { x: number; y: number; cx: number; cy: number }>();
    orderedNodes.forEach((n, idx) => {
      const x = padX + idx * (nodeW + gapX);
      indexByState.set(n.state, idx);
      posByState.set(n.state, { x, y: nodeY, cx: x + nodeW / 2, cy: nodeY + nodeH / 2 });
    });

    const totalWidth = Math.max(520, padX * 2 + orderedNodes.length * nodeW + Math.max(0, orderedNodes.length - 1) * gapX);
    const totalHeight = topSpace + nodeH + bottomSpace;
    return { nodeW, nodeH, gapX, nodeY, totalWidth, totalHeight, indexByState, posByState };
  }, [orderedNodes, compact]);

  if (loading && !data) {
    return (
      <div className="py-10 flex items-center justify-center gap-2 text-[12.5px]" style={{ color: "var(--text-muted)" }}>
        <Spinner label={t("processFlow.loading")} />
      </div>
    );
  }

  if (error) {
    return (
      <Callout tone="danger" title={t("processFlow.title")}>
        {error}
      </Callout>
    );
  }

  if (!data || data.nodes.length === 0) {
    return (
      <div
        className="rounded-lg border px-4 py-8 text-center"
        style={{ borderColor: "var(--border-subtle)", background: "var(--bg-subtle)" }}
        data-testid="process-flow-empty"
      >
        <div className="text-[13px] font-medium" style={{ color: "var(--text-primary)" }}>
          {t("processFlow.emptyTitle")}
        </div>
        <div className="text-[12px] mt-1" style={{ color: "var(--text-muted)" }}>
          {t("processFlow.emptyHint")}
        </div>
      </div>
    );
  }

  const slaSec = data.slaThresholdSeconds ?? 0;

  return (
    <div className="flex flex-col gap-3" data-testid="process-flow-diagram">
      {/* KPI Strip + Active Scenario / Cohort Controls */}
      <div className="flex flex-wrap items-center justify-between gap-2">
        <div className="grid grid-cols-2 sm:grid-cols-4 gap-2 flex-1 min-w-[280px]" data-testid="process-flow-kpis">
          <div
            className="rounded-lg border px-3 py-2"
            style={{ borderColor: "var(--border-subtle)", background: "var(--bg-subtle)" }}
          >
            <div className="text-[11px]" style={{ color: "var(--text-muted)" }}>
              {t("processFlow.totalCases")}
            </div>
            <div className="text-[16px] font-semibold font-mono" style={{ color: "var(--text-primary)" }}>
              {data.summary.totalCases}
            </div>
          </div>
          <div
            className="rounded-lg border px-3 py-2"
            style={{ borderColor: "var(--border-subtle)", background: "var(--bg-subtle)" }}
          >
            <div className="text-[11px]" style={{ color: "var(--text-muted)" }}>
              {t("processFlow.totalTransitions")}
            </div>
            <div className="text-[16px] font-semibold font-mono" style={{ color: "var(--text-primary)" }}>
              {data.summary.totalTransitions}
            </div>
          </div>
          <div
            className="rounded-lg border px-3 py-2"
            style={{ borderColor: "var(--border-subtle)", background: "var(--bg-subtle)" }}
          >
            <div className="text-[11px]" style={{ color: "var(--text-muted)" }}>
              {t("processFlow.reworkRate")}
            </div>
            <div
              className="text-[16px] font-semibold font-mono"
              style={{ color: data.summary.reworkRate > 0 ? "#f59e0b" : "#10b981" }}
            >
              {(data.summary.reworkRate * 100).toFixed(1)}%
            </div>
          </div>
          <div
            className="rounded-lg border px-3 py-2"
            style={{ borderColor: "var(--border-subtle)", background: "var(--bg-subtle)" }}
          >
            <div className="text-[11px]" style={{ color: "var(--text-muted)" }}>
              {t("processFlow.medianCycle")}
            </div>
            <div className="text-[16px] font-semibold font-mono" style={{ color: "var(--text-primary)" }}>
              {formatProcessDuration(data.summary.medianCycleSeconds, locale)}
            </div>
          </div>
        </div>

        <div className="flex flex-wrap items-center gap-2">
          {slaSec > 0 && (
            <Badge tone="neutral" mono>
              {t("processFlow.slaHint", { duration: formatProcessDuration(slaSec, locale) })}
            </Badge>
          )}
          {data.summary.scenarioId && (
            <Badge tone="amber" mono data-testid="process-flow-scenario-badge">
              <span className="inline-flex items-center gap-1">
                <GitBranch size={11} />
                {t("processFlow.scenarioOverlayBadge", { id: data.summary.scenarioId })}
              </span>
            </Badge>
          )}
          {activeCohort && (
            <div className="inline-flex items-center gap-1.5" data-testid="process-active-cohort">
              <Badge tone="blue">{t("processFlow.cohortActive", { label: activeCohort.label })}</Badge>
              {onClearCohort && (
                <Button
                  size="xs"
                  variant="ghost"
                  icon={<X size={12} />}
                  onClick={onClearCohort}
                  data-testid="process-clear-cohort"
                >
                  {t("processFlow.clearCohortBtn")}
                </Button>
              )}
            </div>
          )}
        </div>
      </div>

      {/* Layered Native SVG Bottleneck Flow Graph */}
      <div
        className="w-full overflow-x-auto rounded-lg border p-2"
        style={{ borderColor: "var(--border-subtle)", background: "var(--bg-subtle)" }}
      >
        <svg
          width={layout.totalWidth}
          height={layout.totalHeight}
          viewBox={`0 0 ${layout.totalWidth} ${layout.totalHeight}`}
          className="block select-none"
          data-testid="process-flow-svg"
        >
          <defs>
            <marker
              id="pf-arrow-normal"
              viewBox="0 0 10 10"
              refX="8.5"
              refY="5"
              markerWidth="6.5"
              markerHeight="6.5"
              orient="auto-start-reverse"
            >
              <path d="M 0 1.5 L 9 5 L 0 8.5 z" fill="#60a5fa" />
            </marker>
            <marker
              id="pf-arrow-rework"
              viewBox="0 0 10 10"
              refX="8.5"
              refY="5"
              markerWidth="6.5"
              markerHeight="6.5"
              orient="auto-start-reverse"
            >
              <path d="M 0 1.5 L 9 5 L 0 8.5 z" fill="#f59e0b" />
            </marker>
          </defs>

          {/* Transition Edges */}
          {data.edges.map((edge, idx) => {
            const fromPos = layout.posByState.get(edge.fromState);
            const toPos = layout.posByState.get(edge.toState);
            const fromIdx = layout.indexByState.get(edge.fromState) ?? 0;
            const toIdx = layout.indexByState.get(edge.toState) ?? 0;
            if (!fromPos || !toPos) return null;

            const isBackwardOrRework = edge.isRework || fromIdx >= toIdx;
            const isCrossObj = Boolean(edge.isCrossObject);
            const strokeWidth = Math.max(1.8, Math.min(5.2, 1.8 + edge.ratio * 3.4));
            const edgeKey = `${edge.fromState}->${edge.toState}`;
            const selected = activeCohort?.kind === "edge" && activeCohort.key === edgeKey;
            const strokeColor = selected
              ? "#38bdf8"
              : isBackwardOrRework
                ? "#f59e0b"
                : isCrossObj
                  ? "#a78bfa"
                  : "#60a5fa";

            let pathD = "";
            let labelX = 0;
            let labelY = 0;

            if (!isBackwardOrRework && toIdx === fromIdx + 1) {
              const x1 = fromPos.x + layout.nodeW;
              const y1 = fromPos.cy;
              const x2 = toPos.x - 4;
              const y2 = toPos.cy;
              pathD = `M ${x1} ${y1} L ${x2} ${y2}`;
              labelX = (x1 + x2) / 2;
              labelY = y1 - 12;
            } else if (!isBackwardOrRework) {
              const span = Math.max(1, toIdx - fromIdx);
              const x1 = fromPos.cx;
              const y1 = fromPos.y;
              const x2 = toPos.cx;
              const y2 = toPos.y - 3;
              const lift = Math.min(54, 24 + span * 12);
              const cy = y1 - lift;
              pathD = `M ${x1} ${y1} C ${x1} ${cy}, ${x2} ${cy}, ${x2} ${y2}`;
              labelX = (x1 + x2) / 2;
              labelY = cy + 6;
            } else {
              const span = Math.max(1, Math.abs(fromIdx - toIdx));
              const x1 = fromPos.cx;
              const y1 = fromPos.y + layout.nodeH;
              const x2 = toPos.cx;
              const y2 = toPos.y + layout.nodeH + 3;
              const drop = Math.min(58, 28 + span * 12 + (idx % 2) * 8);
              const cy = y1 + drop;
              pathD = `M ${x1} ${y1} C ${x1} ${cy}, ${x2} ${cy}, ${x2} ${y2}`;
              labelX = (x1 + x2) / 2;
              labelY = cy - 4;
            }

            const pillText = isBackwardOrRework
              ? `↺ ${edge.count}`
              : `${edge.count} (${Math.round(edge.ratio * 100)}%)`;
            const pillW = Math.max(46, pillText.length * 6.5 + 12);

            return (
              <g
                key={edgeKey}
                className={onEdgeClick ? "cursor-pointer" : undefined}
                data-testid={`process-edge-${edge.fromState}-${edge.toState}`}
                onClick={() => onEdgeClick?.(edge)}
              >
                <path
                  d={pathD}
                  fill="none"
                  stroke={strokeColor}
                  strokeWidth={strokeWidth}
                  strokeDasharray={isBackwardOrRework ? "6 4" : isCrossObj ? "4 3" : undefined}
                  markerEnd={isBackwardOrRework ? "url(#pf-arrow-rework)" : "url(#pf-arrow-normal)"}
                  opacity={selected ? 1 : 0.9}
                />
                <rect
                  x={labelX - pillW / 2}
                  y={labelY - 10}
                  width={pillW}
                  height={19}
                  rx={9.5}
                  fill="var(--bg-elevated)"
                  stroke={strokeColor}
                  strokeWidth={1}
                />
                <text
                  x={labelX}
                  y={labelY + 3}
                  textAnchor="middle"
                  fontSize="10.5"
                  fontWeight="600"
                  fill={isBackwardOrRework ? "#fbbf24" : "var(--text-primary)"}
                >
                  {pillText}
                </text>
                <title>
                  {`${stateLabel(edge.fromState)} → ${stateLabel(edge.toState)} · ${t("processFlow.edgeCount", { count: edge.count })} · ${formatProcessDuration(edge.medianTransitionSeconds, locale)}`}
                </title>
              </g>
            );
          })}

          {/* State Nodes */}
          {orderedNodes.map((node) => {
            const pos = layout.posByState.get(node.state);
            if (!pos) return null;
            const accent = nodeAccentColor(node, slaSec);
            const selected = activeCohort?.kind === "node" && activeCohort.key === node.state;
            const label = stateLabel(node.state);

            return (
              <g
                key={node.state}
                className={onNodeClick ? "cursor-pointer" : undefined}
                data-testid={`process-node-${node.state}`}
                onClick={() => onNodeClick?.(node)}
              >
                <rect
                  x={pos.x}
                  y={pos.y}
                  width={layout.nodeW}
                  height={layout.nodeH}
                  rx={10}
                  fill="var(--bg-surface)"
                  stroke={selected ? "#38bdf8" : accent}
                  strokeWidth={selected ? 2.5 : 1.5}
                />
                <rect
                  x={pos.x}
                  y={pos.y}
                  width={layout.nodeW}
                  height={5}
                  rx={2.5}
                  fill={accent}
                />
                <text
                  x={pos.x + 12}
                  y={pos.y + 26}
                  fontSize="12.5"
                  fontWeight="600"
                  fill="var(--text-primary)"
                >
                  {truncateSvgText(label, compact ? 15 : 18)}
                </text>
                <text
                  x={pos.x + layout.nodeW - 10}
                  y={pos.y + 25}
                  textAnchor="end"
                  fontSize="10.5"
                  fontWeight="600"
                  fill={node.isTerminal ? "#94a3b8" : accent}
                >
                  {node.isTerminal ? t("processFlow.nodeTerminal") : `WIP ${node.currentWipCount}`}
                </text>
                <line
                  x1={pos.x + 10}
                  y1={pos.y + 36}
                  x2={pos.x + layout.nodeW - 10}
                  y2={pos.y + 36}
                  stroke="var(--border-subtle)"
                  strokeWidth={1}
                />
                <text x={pos.x + 12} y={pos.y + 54} fontSize="10.5" fill="var(--text-muted)">
                  {t("processFlow.nodeEntered")}:{" "}
                  <tspan fill="var(--text-primary)" fontWeight="600">
                    {node.enteredCount}
                  </tspan>
                </text>
                <text x={pos.x + layout.nodeW - 10} y={pos.y + 54} textAnchor="end" fontSize="10.5" fill="var(--text-muted)">
                  P50:{" "}
                  <tspan fill="var(--text-primary)" fontWeight="600">
                    {formatProcessDuration(node.p50DwellSeconds, locale)}
                  </tspan>
                </text>
                <text x={pos.x + 12} y={pos.y + 74} fontSize="10.5" fill="var(--text-muted)">
                  P95:{" "}
                  <tspan fill={node.slaBreachCount > 0 ? "#f87171" : "var(--text-primary)"} fontWeight="600">
                    {formatProcessDuration(node.p95DwellSeconds, locale)}
                  </tspan>
                </text>
                <text x={pos.x + layout.nodeW - 10} y={pos.y + 74} textAnchor="end" fontSize="10.5" fill="var(--text-muted)">
                  SLA:{" "}
                  <tspan fill={node.slaBreachCount > 0 ? "#f87171" : "#34d399"} fontWeight="600">
                    {node.slaBreachCount > 0 ? `${node.slaBreachCount} (${Math.round(node.slaBreachRate * 100)}%)` : "0"}
                  </tspan>
                </text>
                {!compact && (
                  <text x={pos.x + 12} y={pos.y + 94} fontSize="10" fill="var(--text-muted)">
                    {t("processFlow.nodeAvg")}: {formatProcessDuration(node.avgDwellSeconds, locale)} · P90:{" "}
                    {formatProcessDuration(node.p90DwellSeconds, locale)}
                  </text>
                )}
                <title>
                  {`${label} | ${t("processFlow.nodeEntered")}: ${node.enteredCount} | ${t("processFlow.nodeWip")}: ${node.currentWipCount} | P95: ${formatProcessDuration(node.p95DwellSeconds, locale)} | ${t("processFlow.nodeSlaBreach")}: ${node.slaBreachCount}`}
                </title>
              </g>
            );
          })}
        </svg>
      </div>

      {/* Legend + Rework / SLA Indicators */}
      <div className="flex flex-wrap items-center gap-3 text-[11px]" style={{ color: "var(--text-muted)" }}>
        <span className="inline-flex items-center gap-1.5">
          <Activity size={12} style={{ color: "#10b981" }} />
          {t("processFlow.statePropertyLabel")}: <code className="font-mono">{data.stateProperty}</code>
        </span>
        {data.edges.some((e) => e.isRework) && (
          <span className="inline-flex items-center gap-1" style={{ color: "#fbbf24" }}>
            <RotateCcw size={12} />
            {t("processFlow.reworkBadge")}
          </span>
        )}
        {data.nodes.some((n) => n.slaBreachCount > 0) && (
          <span className="inline-flex items-center gap-1" style={{ color: "#f87171" }}>
            <AlertTriangle size={12} />
            {t("processFlow.nodeSlaBreach")}
          </span>
        )}
        {data.edges.some((e) => e.isCrossObject) && (
          <span className="inline-flex items-center gap-1" style={{ color: "#a78bfa" }}>
            <GitBranch size={12} />
            {t("processRootCause.crossObjectBadge")}
          </span>
        )}
      </div>

      {/* Interlinked Multi-Object Stage Funnel */}
      {data.stageFunnel && data.stageFunnel.length > 0 && (
        <div
          className="rounded-lg border overflow-hidden"
          style={{ borderColor: "var(--border-subtle)", background: "var(--bg-surface)" }}
          data-testid="process-stage-funnel"
        >
          <div
            className="px-3 py-2 text-[11.5px] font-semibold border-b"
            style={{
              borderColor: "var(--border-subtle)",
              background: "var(--bg-subtle)",
              color: "var(--text-secondary)",
            }}
          >
            {t("processRootCause.funnelTitle")}
          </div>
          <div className="overflow-x-auto">
            <table className="w-full text-left text-[12px]">
              <thead>
                <tr className="border-b" style={{ borderColor: "var(--border-subtle)", color: "var(--text-muted)" }}>
                  <th className="px-3 py-1.5 font-medium">{t("processRootCause.colStage")}</th>
                  <th className="px-3 py-1.5 font-medium">{t("processRootCause.colStageObject")}</th>
                  <th className="px-3 py-1.5 font-medium text-right">{t("processRootCause.colReached")}</th>
                  <th className="px-3 py-1.5 font-medium text-right">{t("processRootCause.colConvStart")}</th>
                  <th className="px-3 py-1.5 font-medium text-right">{t("processRootCause.colConvPrev")}</th>
                  <th className="px-3 py-1.5 font-medium text-right">{t("processRootCause.colHandoffMedian")}</th>
                  <th className="px-3 py-1.5 font-medium text-right">{t("processRootCause.colStageDwell")}</th>
                </tr>
              </thead>
              <tbody>
                {data.stageFunnel.map((sf) => (
                  <tr key={sf.stageIndex} className="border-b" style={{ borderColor: "var(--border-subtle)" }}>
                    <td className="px-3 py-2 font-mono font-semibold" style={{ color: "var(--accent)" }}>
                      #{sf.stageIndex + 1}
                    </td>
                    <td className="px-3 py-2" style={{ color: "var(--text-primary)" }}>
                      <span className="font-semibold">{sf.objectType}</span>
                      {sf.linkFromPrev && (
                        <span className="ml-1.5 text-[11px] font-mono" style={{ color: "#a78bfa" }}>
                          via {sf.linkFromPrev}
                        </span>
                      )}
                    </td>
                    <td className="px-3 py-2 text-right font-mono font-semibold" style={{ color: "var(--text-primary)" }}>
                      {sf.reachedCases}
                    </td>
                    <td className="px-3 py-2 text-right font-mono" style={{ color: "var(--text-secondary)" }}>
                      {(sf.conversionFromStart * 100).toFixed(1)}%
                    </td>
                    <td className="px-3 py-2 text-right font-mono" style={{ color: "var(--text-secondary)" }}>
                      {(sf.conversionFromPrev * 100).toFixed(1)}%
                    </td>
                    <td className="px-3 py-2 text-right font-mono" style={{ color: "var(--text-secondary)" }}>
                      {formatProcessDuration(sf.medianHandoffWaitSeconds, locale)} /{" "}
                      {formatProcessDuration(sf.p90HandoffWaitSeconds, locale)}
                    </td>
                    <td className="px-3 py-2 text-right font-mono" style={{ color: "var(--text-secondary)" }}>
                      {formatProcessDuration(sf.medianStageDwellSeconds, locale)}
                    </td>
                  </tr>
                ))}
              </tbody>
            </table>
          </div>
        </div>
      )}

      {/* Root-Cause SLA Violation Lift Ratio Attribution Table */}
      {data.rootCauseAttributions && data.rootCauseAttributions.length > 0 && (
        <div
          className="rounded-lg border overflow-hidden"
          style={{ borderColor: "var(--border-subtle)", background: "var(--bg-surface)" }}
          data-testid="process-root-cause-table"
        >
          <div
            className="px-3 py-2 text-[11.5px] font-semibold border-b"
            style={{
              borderColor: "var(--border-subtle)",
              background: "var(--bg-subtle)",
              color: "var(--text-secondary)",
            }}
          >
            {t("processRootCause.rootCauseTitle")}
          </div>
          <div className="overflow-x-auto">
            <table className="w-full text-left text-[12px]">
              <thead>
                <tr className="border-b" style={{ borderColor: "var(--border-subtle)", color: "var(--text-muted)" }}>
                  <th className="px-3 py-1.5 font-medium">{t("processRootCause.colDimension")}</th>
                  <th className="px-3 py-1.5 font-medium">{t("processRootCause.colDimValue")}</th>
                  <th className="px-3 py-1.5 font-medium text-right">{t("processRootCause.colSupport")}</th>
                  <th className="px-3 py-1.5 font-medium text-right">{t("processRootCause.colViolationRate")}</th>
                  <th className="px-3 py-1.5 font-medium text-right">{t("processRootCause.colLiftRatio")}</th>
                  <th className="px-3 py-1.5 font-medium text-right">{t("processRootCause.colMedianCycle")}</th>
                </tr>
              </thead>
              <tbody>
                {data.rootCauseAttributions.map((rc, idx) => (
                  <tr
                    key={`${rc.dimension}:${rc.value}:${idx}`}
                    className="border-b"
                    style={{ borderColor: "var(--border-subtle)" }}
                  >
                    <td className="px-3 py-2 font-mono text-[11.5px]" style={{ color: "var(--text-secondary)" }}>
                      {rc.dimension}
                    </td>
                    <td className="px-3 py-2 font-semibold" style={{ color: "var(--text-primary)" }}>
                      {rc.value}
                    </td>
                    <td className="px-3 py-2 text-right font-mono" style={{ color: "var(--text-secondary)" }}>
                      {rc.supportCount} ({(rc.supportShare * 100).toFixed(0)}%)
                    </td>
                    <td className="px-3 py-2 text-right font-mono" style={{ color: "var(--text-secondary)" }}>
                      {(rc.violationRate * 100).toFixed(1)}% ({(rc.baselineViolationRate * 100).toFixed(1)}%)
                    </td>
                    <td className="px-3 py-2 text-right font-mono">
                      <Badge tone={rc.liftRatio >= 1.5 ? "red" : rc.liftRatio >= 1.1 ? "amber" : "green"} mono>
                        {rc.liftRatio.toFixed(2)}x
                      </Badge>
                    </td>
                    <td className="px-3 py-2 text-right font-mono" style={{ color: "var(--text-secondary)" }}>
                      {formatProcessDuration(rc.medianCycleSeconds, locale)}
                    </td>
                  </tr>
                ))}
              </tbody>
            </table>
          </div>
        </div>
      )}

      {/* Top Path Variants Table */}
      {data.topVariants.length > 0 && (
        <div
          className="rounded-lg border overflow-hidden"
          style={{ borderColor: "var(--border-subtle)", background: "var(--bg-surface)" }}
        >
          <div
            className="px-3 py-2 text-[11.5px] font-semibold border-b"
            style={{
              borderColor: "var(--border-subtle)",
              background: "var(--bg-subtle)",
              color: "var(--text-secondary)",
            }}
          >
            {t("processFlow.variantsHeading")}
          </div>
          <div className="overflow-x-auto">
            <table className="w-full text-left text-[12px]" data-testid="process-variants-table">
              <thead>
                <tr className="border-b" style={{ borderColor: "var(--border-subtle)", color: "var(--text-muted)" }}>
                  <th className="px-3 py-1.5 font-medium">{t("processFlow.colVariantPath")}</th>
                  <th className="px-3 py-1.5 font-medium text-right">{t("processFlow.colVariantCases")}</th>
                  <th className="px-3 py-1.5 font-medium text-right">{t("processFlow.colVariantShare")}</th>
                  <th className="px-3 py-1.5 font-medium text-right">{t("processFlow.colVariantMedian")}</th>
                  <th className="px-3 py-1.5 font-medium">{t("processFlow.colVariantSamples")}</th>
                </tr>
              </thead>
              <tbody>
                {data.topVariants.map((variant, idx) => {
                  const vKey = variant.path.join("->");
                  const isSel = activeCohort?.kind === "variant" && activeCohort.key === vKey;
                  return (
                    <tr
                      key={vKey}
                      data-testid={`process-variant-row-${idx}`}
                      className={onVariantClick ? "border-b cursor-pointer transition-colors" : "border-b"}
                      style={{
                        borderColor: "var(--border-subtle)",
                        background: isSel ? "var(--accent-soft)" : "transparent",
                      }}
                      onClick={() => onVariantClick?.(variant, idx)}
                    >
                      <td className="px-3 py-2">
                        <div className="flex flex-wrap items-center gap-1">
                          {variant.path.map((st, si) => (
                            <span key={`${si}-${st}`} className="inline-flex items-center gap-1">
                              <span
                                className="rounded px-1.5 py-0.5 text-[11px] font-medium"
                                style={{ background: "var(--bg-elevated)", color: "var(--text-primary)" }}
                              >
                                {stateLabel(st)}
                              </span>
                              {si < variant.path.length - 1 && (
                                <span style={{ color: "var(--text-muted)" }}>→</span>
                              )}
                            </span>
                          ))}
                        </div>
                      </td>
                      <td className="px-3 py-2 text-right font-mono font-semibold" style={{ color: "var(--text-primary)" }}>
                        {variant.caseCount}
                      </td>
                      <td className="px-3 py-2 text-right font-mono" style={{ color: "var(--text-secondary)" }}>
                        {(variant.share * 100).toFixed(1)}%
                      </td>
                      <td className="px-3 py-2 text-right font-mono" style={{ color: "var(--text-secondary)" }}>
                        {formatProcessDuration(variant.medianEndToEndSeconds, locale)}
                      </td>
                      <td className="px-3 py-2">
                        <div className="flex flex-wrap gap-1">
                          {(variant.samplePks ?? []).slice(0, 4).map((pk) => (
                            <span
                              key={pk}
                              className="rounded px-1.5 py-0.5 text-[10.5px] font-mono"
                              style={{ background: "var(--bg-subtle)", color: "var(--accent)" }}
                            >
                              {pk}
                            </span>
                          ))}
                        </div>
                      </td>
                    </tr>
                  );
                })}
              </tbody>
            </table>
          </div>
        </div>
      )}
    </div>
  );
}
