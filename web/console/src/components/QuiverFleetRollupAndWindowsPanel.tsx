import { Clock, Layers, Search } from "lucide-react";
import { useState } from "react";
import { useTranslation } from "react-i18next";
import {
  CartesianGrid,
  Legend,
  Line,
  LineChart,
  ResponsiveContainer,
  Tooltip,
  XAxis,
  YAxis,
} from "recharts";
import { getObject, type SessionConfig } from "../api";
import { Badge, Button, Callout, Modal, Spinner } from "../design-system";
import { translateApiError } from "../i18n/ontology";
import type { ObjectView, TimeSeriesRollupResult, TimeWindow } from "../types";

const COHORT_COLORS = ["#3b82f6", "#10b981", "#f59e0b", "#ef4444", "#a855f7", "#06b6d4"];

function formatDurationCompact(seconds: number): string {
  if (!Number.isFinite(seconds) || seconds <= 0) return "0s";
  if (seconds < 60) return `${Math.round(seconds)}s`;
  if (seconds < 3600) {
    const m = Math.floor(seconds / 60);
    const s = Math.round(seconds % 60);
    return s > 0 ? `${m}m ${s}s` : `${m}m`;
  }
  const h = Math.floor(seconds / 3600);
  const m = Math.round((seconds % 3600) / 60);
  return m > 0 ? `${h}h ${m}m` : `${h}h`;
}

export function QuiverFleetRollupCardView({
  result,
  cardId,
}: {
  result?: TimeSeriesRollupResult;
  cardId: string;
}) {
  const { t } = useTranslation();

  if (!result) {
    return (
      <div
        className="h-[220px] flex items-center justify-center text-[12px]"
        style={{ color: "var(--text-muted)" }}
        data-testid={`quiver-fleet-rollup-empty-${cardId}`}
      >
        {t("quiverRollup.emptyHint")}
      </div>
    );
  }

  const hasGroups = Boolean(result.groupBy && result.groups && result.groups.length > 0);
  const cohortGroups = hasGroups ? result.groups ?? [] : [];

  const chartRows: Array<Record<string, string | number | undefined>> = hasGroups
    ? (() => {
        const byTs = new Map<string, Record<string, string | number | undefined>>();
        for (const g of cohortGroups) {
          for (const b of g.buckets) {
            const label = b.ts.slice(5, 16).replace("T", " ");
            let row = byTs.get(b.ts);
            if (!row) {
              row = { ts: label, _rawTs: b.ts };
              byTs.set(b.ts, row);
            }
            const val = b.metrics.mean ?? b.metrics.p50 ?? b.metrics.max;
            if (val !== undefined) {
              row[`grp:${g.groupKey}`] = Number(val.toFixed(4));
            }
          }
        }
        return Array.from(byTs.values()).sort((a, b) =>
          String(a._rawTs ?? "").localeCompare(String(b._rawTs ?? "")),
        );
      })()
    : (result.buckets ?? []).map((b) => ({
        ts: b.ts.slice(5, 16).replace("T", " "),
        mean: b.metrics.mean !== undefined ? Number(b.metrics.mean.toFixed(4)) : undefined,
        p50: b.metrics.p50 !== undefined ? Number(b.metrics.p50.toFixed(4)) : undefined,
        p95: b.metrics.p95 !== undefined ? Number(b.metrics.p95.toFixed(4)) : undefined,
        min: b.metrics.min !== undefined ? Number(b.metrics.min.toFixed(4)) : undefined,
        max: b.metrics.max !== undefined ? Number(b.metrics.max.toFixed(4)) : undefined,
        count: b.count,
      }));

  return (
    <div className="flex flex-col gap-2.5" data-testid={`quiver-fleet-rollup-view-${cardId}`}>
      <div className="flex flex-wrap items-center gap-1.5" data-testid="quiver-fleet-rollup-badges">
        <Badge tone="blue" mono data-testid="quiver-rollup-evaluated-badge">
          {t("quiverRollup.evaluatedBadge", { count: result.evaluatedObjects })}
        </Badge>
        <Badge tone="green" mono data-testid="quiver-rollup-withdata-badge">
          {t("quiverRollup.withDataBadge", { count: result.seriesWithData })}
        </Badge>
        <Badge tone={result.emptySeriesCount > 0 ? "amber" : "neutral"} mono data-testid="quiver-rollup-empty-badge">
          {t("quiverRollup.emptySeriesBadge", { count: result.emptySeriesCount })}
        </Badge>
        <Badge tone="neutral" mono>
          {result.interval} · {result.perObjectAgg}
        </Badge>
        {result.unit && (
          <Badge tone="neutral" mono>
            {result.unit}
          </Badge>
        )}
        <Badge tone="ai">{t("quiverRollup.zeroPersistenceBadge")}</Badge>
      </div>

      <div className="h-[230px] w-full">
        {chartRows.length === 0 ? (
          <div className="h-full flex items-center justify-center text-[12px]" style={{ color: "var(--text-muted)" }}>
            {t("quiverRollup.emptyHint")}
          </div>
        ) : (
          <ResponsiveContainer width="100%" height="100%">
            <LineChart data={chartRows}>
              <CartesianGrid strokeDasharray="3 3" stroke="var(--border-subtle)" />
              <XAxis dataKey="ts" tick={{ fontSize: 10, fill: "var(--text-muted)" }} />
              <YAxis tick={{ fontSize: 11, fill: "var(--text-muted)" }} />
              <Tooltip
                contentStyle={{
                  background: "var(--bg-surface)",
                  border: "1px solid var(--border-subtle)",
                  borderRadius: 8,
                  color: "var(--text-primary)",
                  fontSize: 12,
                }}
              />
              <Legend />
              {hasGroups ? (
                cohortGroups.map((g, idx) => (
                  <Line
                    key={g.groupKey}
                    type="monotone"
                    dataKey={`grp:${g.groupKey}`}
                    name={`${result.groupBy}=${g.groupKey} (${g.seriesWithData}/${g.objectCount})`}
                    stroke={COHORT_COLORS[idx % COHORT_COLORS.length]}
                    strokeWidth={2}
                    dot={false}
                  />
                ))
              ) : (
                <>
                  <Line type="monotone" dataKey="mean" name={t("quiverRollup.metricMean")} stroke="#3b82f6" strokeWidth={2.2} dot={false} />
                  <Line type="monotone" dataKey="p50" name={t("quiverRollup.metricP50")} stroke="#10b981" strokeWidth={1.8} dot={false} />
                  <Line type="monotone" dataKey="p95" name={t("quiverRollup.metricP95")} stroke="#f59e0b" strokeDasharray="4 3" strokeWidth={1.8} dot={false} />
                  <Line type="monotone" dataKey="max" name={t("quiverRollup.metricMax")} stroke="#ef4444" strokeDasharray="2 3" strokeWidth={1.3} dot={false} />
                  <Line type="monotone" dataKey="min" name={t("quiverRollup.metricMin")} stroke="#06b6d4" strokeDasharray="2 3" strokeWidth={1.3} dot={false} />
                </>
              )}
            </LineChart>
          </ResponsiveContainer>
        )}
      </div>

      {hasGroups && (
        <div
          className="rounded-lg border p-2.5 flex flex-col gap-1.5"
          style={{ borderColor: "var(--border-subtle)", background: "var(--bg-surface-muted)" }}
          data-testid="quiver-rollup-cohort-summary"
        >
          <div className="flex items-center gap-1.5 text-[11px] font-semibold" style={{ color: "var(--text-secondary)" }}>
            <Layers size={12} />
            <span>
              {t("quiverRollup.cohortHeader")} ({result.groupBy})
            </span>
          </div>
          <div className="flex flex-wrap gap-1.5">
            {cohortGroups.map((g, idx) => (
              <span
                key={g.groupKey}
                className="inline-flex items-center gap-1.5 rounded-md border px-2 py-0.5 text-[11px] font-mono-num"
                style={{ borderColor: "var(--border-subtle)", background: "var(--bg-surface)", color: "var(--text-primary)" }}
              >
                <span
                  className="inline-block w-2 h-2 rounded-full"
                  style={{ background: COHORT_COLORS[idx % COHORT_COLORS.length] }}
                />
                <span>{g.groupKey}</span>
                <span style={{ color: "var(--text-muted)" }}>
                  {g.seriesWithData}/{g.objectCount}
                </span>
              </span>
            ))}
          </div>
        </div>
      )}
    </div>
  );
}

export function QuiverDetectedWindowsTable({
  session,
  windows,
  truncated,
  unit,
}: {
  session: SessionConfig;
  windows: TimeWindow[];
  truncated?: boolean;
  unit?: string;
}) {
  const { t } = useTranslation();
  const [inspecting, setInspecting] = useState<TimeWindow | null>(null);
  const [snapshot, setSnapshot] = useState<ObjectView | null>(null);
  const [snapLoading, setSnapLoading] = useState(false);
  const [snapErr, setSnapErr] = useState("");

  const openAsOfSnapshot = async (win: TimeWindow) => {
    if (!win.objectType || !win.pk) return;
    setInspecting(win);
    setSnapshot(null);
    setSnapErr("");
    setSnapLoading(true);
    try {
      const obj = await getObject(session, win.objectType, win.pk, false, { asOf: win.start });
      setSnapshot(obj);
    } catch (e) {
      setSnapErr(translateApiError(e, t));
    } finally {
      setSnapLoading(false);
    }
  };

  return (
    <div className="flex flex-col gap-2" data-testid="quiver-detected-windows-section">
      <div className="flex flex-wrap items-center gap-2">
        <Badge tone={windows.length > 0 ? "red" : "green"} mono data-testid="quiver-detected-windows-badge">
          {t("quiverFormula.windowsBadge", { count: windows.length })}
        </Badge>
        {truncated && (
          <Badge tone="amber">{t("quiverFormula.windowsTruncatedBadge")}</Badge>
        )}
      </div>

      {windows.length === 0 ? (
        <div
          className="rounded-lg border px-3 py-2 text-[12px]"
          style={{ borderColor: "var(--border-subtle)", background: "var(--bg-surface-muted)", color: "var(--text-muted)" }}
        >
          {t("quiverFormula.windowNoMatches")}
        </div>
      ) : (
        <div
          className="rounded-lg border overflow-x-auto"
          style={{ borderColor: "var(--border-subtle)", background: "var(--bg-surface-muted)" }}
          data-testid="quiver-detected-windows-table"
        >
          <table className="w-full text-left border-collapse text-[11.5px]">
            <thead>
              <tr className="border-b" style={{ borderColor: "var(--border-subtle)", color: "var(--text-muted)" }}>
                <th className="py-1.5 px-2.5 font-medium">{t("quiverFormula.windowColStart")}</th>
                <th className="py-1.5 px-2.5 font-medium">{t("quiverFormula.windowColEnd")}</th>
                <th className="py-1.5 px-2.5 font-medium">{t("quiverFormula.windowColDuration")}</th>
                <th className="py-1.5 px-2.5 font-medium">{t("quiverFormula.windowColPoints")}</th>
                <th className="py-1.5 px-2.5 font-medium">{t("quiverFormula.windowColPeak")}</th>
                <th className="py-1.5 px-2.5 font-medium">{t("quiverFormula.windowColMean")}</th>
                <th className="py-1.5 px-2.5 font-medium">{t("quiverFormula.windowColStatus")}</th>
                <th className="py-1.5 px-2.5 font-medium">{t("quiverFormula.windowColAction")}</th>
              </tr>
            </thead>
            <tbody>
              {windows.slice(0, 25).map((w, idx) => (
                <tr
                  key={`${w.start}-${w.end}-${idx}`}
                  className="border-b last:border-b-0"
                  style={{ borderColor: "var(--border-subtle)", color: "var(--text-primary)" }}
                  data-testid={`quiver-window-row-${idx}`}
                >
                  <td className="py-1.5 px-2.5 font-mono-num whitespace-nowrap">{w.start.slice(0, 19).replace("T", " ")}</td>
                  <td className="py-1.5 px-2.5 font-mono-num whitespace-nowrap">{w.end.slice(0, 19).replace("T", " ")}</td>
                  <td className="py-1.5 px-2.5 font-mono-num whitespace-nowrap">{formatDurationCompact(w.durationSeconds)}</td>
                  <td className="py-1.5 px-2.5 font-mono-num">{w.pointCount}</td>
                  <td className="py-1.5 px-2.5 font-mono-num">
                    {w.peakValue.toFixed(2)}
                    {unit ? ` ${unit}` : ""}
                  </td>
                  <td className="py-1.5 px-2.5 font-mono-num">
                    {w.meanValue.toFixed(2)}
                    {unit ? ` ${unit}` : ""}
                  </td>
                  <td className="py-1.5 px-2.5">
                    <Badge tone={w.ongoing ? "red" : "neutral"}>
                      {w.ongoing ? t("quiverFormula.windowStatusOngoing") : t("quiverFormula.windowStatusResolved")}
                    </Badge>
                  </td>
                  <td className="py-1.5 px-2.5">
                    {w.objectType && w.pk ? (
                      <Button
                        size="xs"
                        icon={<Clock size={11} />}
                        onClick={() => void openAsOfSnapshot(w)}
                        data-testid={`quiver-window-asof-btn-${idx}`}
                      >
                        {t("quiverFormula.windowInspectAsOfBtn")}
                      </Button>
                    ) : (
                      <span style={{ color: "var(--text-muted)" }}>—</span>
                    )}
                  </td>
                </tr>
              ))}
            </tbody>
          </table>
        </div>
      )}

      <Modal
        open={Boolean(inspecting)}
        onClose={() => setInspecting(null)}
        title={t("quiverFormula.snapshotModalTitle")}
        subtitle={
          inspecting
            ? t("quiverFormula.snapshotModalSubtitle", {
                type: inspecting.objectType ?? "",
                pk: inspecting.pk ?? "",
                ts: inspecting.start,
              })
            : ""
        }
        width={620}
      >
        <div className="flex flex-col gap-3" data-testid="quiver-window-asof-modal">
          {snapLoading && (
            <div className="flex items-center gap-2 py-4 text-[12px]" style={{ color: "var(--text-muted)" }}>
              <Spinner />
              <span>{t("quiverFormula.snapshotLoading")}</span>
            </div>
          )}
          {snapErr && (
            <Callout tone="danger" title={t("quiverFormula.snapshotError")}>
              {snapErr}
            </Callout>
          )}
          {!snapLoading && !snapErr && snapshot && (
            <div
              className="rounded-lg border p-3 flex flex-col gap-1.5"
              style={{ borderColor: "var(--border-subtle)", background: "var(--bg-surface-muted)" }}
            >
              <div className="flex items-center gap-2 pb-1.5 border-b" style={{ borderColor: "var(--border-subtle)" }}>
                <Search size={13} style={{ color: "var(--accent)" }} />
                <strong className="text-[12.5px] font-mono-num">
                  {snapshot.type} / {snapshot.pk}
                </strong>
                <Badge tone="blue" mono>
                  v{snapshot.version}
                </Badge>
              </div>
              <div className="grid grid-cols-1 sm:grid-cols-2 gap-1.5 pt-1 text-[12px]">
                {Object.entries(snapshot.properties ?? {}).map(([k, v]) => (
                  <div
                    key={k}
                    className="rounded px-2 py-1 flex items-center justify-between gap-2"
                    style={{ background: "var(--bg-surface)" }}
                  >
                    <span className="font-mono text-[11px]" style={{ color: "var(--text-muted)" }}>
                      {k}
                    </span>
                    <span className="font-mono-num truncate max-w-[200px]" style={{ color: "var(--text-primary)" }}>
                      {typeof v === "object" && v !== null ? JSON.stringify(v) : String(v ?? "—")}
                    </span>
                  </div>
                ))}
              </div>
            </div>
          )}
          {!snapLoading && !snapErr && !snapshot && (
            <div className="text-[12px]" style={{ color: "var(--text-muted)" }}>
              {t("quiverFormula.snapshotNoHistory")}
            </div>
          )}
        </div>
      </Modal>
    </div>
  );
}
