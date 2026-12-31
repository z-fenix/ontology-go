import { Activity, GitCommitHorizontal } from "lucide-react";
import { useState } from "react";
import { useTranslation } from "react-i18next";
import {
  CartesianGrid,
  Legend,
  Line,
  LineChart,
  ReferenceLine,
  ResponsiveContainer,
  Tooltip,
  XAxis,
  YAxis,
} from "recharts";
import { getTimeSeriesEventsOverlay, type SessionConfig } from "../api";
import { Badge, Button, Callout } from "../design-system";
import { getCurrentLocale } from "../i18n";
import { translateApiError } from "../i18n/ontology";
import type {
  TimeSeriesCorrelateResult,
  TimeSeriesEventsOverlayResult,
} from "../types";

interface QuiverCorrelateCardViewProps {
  result?: TimeSeriesCorrelateResult;
  cardId: string;
}

export function QuiverCorrelateCardView({ result, cardId }: QuiverCorrelateCardViewProps) {
  const { t } = useTranslation();

  if (!result || result.lags.length === 0) {
    return (
      <div
        className="h-[220px] flex items-center justify-center text-[12px] rounded-lg border"
        style={{ borderColor: "var(--border-subtle)", color: "var(--text-muted)", background: "var(--bg-subtle)" }}
        data-testid="quiver-correlate-panel"
      >
        {t("quiverAdvanced.correlateEmpty")}
      </div>
    );
  }

  const chartData = result.lags.map((l) => ({
    lag: l.lagSteps,
    pearson: Number(l.pearson.toFixed(4)),
    spearman: Number(l.spearman.toFixed(4)),
    overlap: l.overlapCount,
  }));

  return (
    <div className="flex flex-col gap-2" data-testid="quiver-correlate-panel" data-card-id={cardId}>
      <div className="flex flex-wrap items-center gap-2">
        <Badge tone="blue" mono data-testid="quiver-correlate-best-pearson">
          {t("quiverAdvanced.correlateBestPearson", {
            value: result.bestPearson.toFixed(3),
            lag: result.bestPearsonLag,
          })}
        </Badge>
        <Badge tone="ai" mono data-testid="quiver-correlate-best-spearman">
          {t("quiverAdvanced.correlateBestSpearman", {
            value: result.bestSpearman.toFixed(3),
            lag: result.bestSpearmanLag,
          })}
        </Badge>
        <Badge tone="neutral" mono>
          {t("quiverAdvanced.correlateAlignedBadge", {
            count: result.alignedPointCount,
            interval: result.interval,
          })}
        </Badge>
        {(result.unitConverted || result.dimension || result.leftUnit || result.rightUnit) && (
          <Badge tone={result.unitConverted ? "green" : "neutral"} mono data-testid="quiver-correlate-unit-badge">
            {result.unitConverted
              ? t("quiverAdvanced.correlateUnitAlignedBadge", {
                  left: result.leftUnit || "-",
                  right: result.rightUnit || "-",
                  dimension: result.dimension || "",
                })
              : t("quiverAdvanced.correlateUnitBadge", {
                  left: result.leftUnit || "-",
                  right: result.rightUnit || "-",
                })}
          </Badge>
        )}
      </div>
      <div className="h-[220px] w-full">
        <ResponsiveContainer width="100%" height="100%">
          <LineChart data={chartData}>
            <CartesianGrid strokeDasharray="3 3" stroke="var(--border-subtle)" />
            <XAxis dataKey="lag" tick={{ fontSize: 11 }} />
            <YAxis domain={[-1, 1]} tick={{ fontSize: 11 }} />
            <Tooltip />
            <Legend />
            <ReferenceLine x={0} stroke="var(--border-strong)" strokeDasharray="3 3" />
            <ReferenceLine y={0} stroke="var(--border-subtle)" />
            <Line type="monotone" dataKey="pearson" name="Pearson r" stroke="#2563eb" strokeWidth={2} dot={{ r: 2.5 }} />
            <Line type="monotone" dataKey="spearman" name="Spearman ρ" stroke="#10b981" strokeWidth={2} dot={{ r: 2.5 }} />
          </LineChart>
        </ResponsiveContainer>
      </div>
    </div>
  );
}

interface QuiverEventsOverlayPanelProps {
  session: SessionConfig;
  objectType?: string;
  pk?: string;
  from?: string;
  to?: string;
  initialOverlay?: TimeSeriesEventsOverlayResult | null;
}

export function QuiverEventsOverlayPanel({
  session,
  objectType,
  pk,
  from,
  to,
  initialOverlay = null,
}: QuiverEventsOverlayPanelProps) {
  const { t } = useTranslation();
  const locale = getCurrentLocale();
  const [open, setOpen] = useState(Boolean(initialOverlay));
  const [loading, setLoading] = useState(false);
  const [error, setError] = useState<string | null>(null);
  const [overlay, setOverlay] = useState<TimeSeriesEventsOverlayResult | null>(initialOverlay);

  const handleLoad = async () => {
    if (!objectType || !pk) return;
    setOpen(true);
    setLoading(true);
    setError(null);
    try {
      const res = await getTimeSeriesEventsOverlay(session, {
        objectType,
        pk,
        ...(from ? { from } : {}),
        ...(to ? { to } : {}),
        includeActions: true,
        limit: 50,
      });
      setOverlay(res);
    } catch (e) {
      setError(translateApiError(e, t));
    } finally {
      setLoading(false);
    }
  };

  if (!objectType || !pk) return null;

  return (
    <div
      className="rounded-lg border p-2.5 flex flex-col gap-2"
      style={{ borderColor: "var(--border-subtle)", background: "var(--bg-subtle)" }}
      data-testid="quiver-events-overlay-panel"
    >
      <div className="flex items-center justify-between gap-2 flex-wrap">
        <div className="inline-flex items-center gap-1.5 text-[11.5px] font-semibold" style={{ color: "var(--text-secondary)" }}>
          <GitCommitHorizontal size={13} style={{ color: "var(--accent)" }} />
          <span>{t("quiverAdvanced.eventsOverlayTitle")}</span>
          <Badge tone="neutral" mono>{objectType}/{pk}</Badge>
          {overlay && (
            <Badge tone="blue" mono>
              {t("quiverAdvanced.eventsOverlayCount", { count: overlay.events.length })}
            </Badge>
          )}
        </div>
        <div className="flex items-center gap-1.5">
          <Button
            size="xs"
            variant="primary"
            icon={<Activity size={11} />}
            loading={loading}
            onClick={() => void handleLoad()}
            data-testid="quiver-events-overlay-load-btn"
          >
            {t("quiverAdvanced.eventsOverlayLoadBtn")}
          </Button>
          {open && (
            <Button size="xs" variant="ghost" onClick={() => setOpen(false)}>
              {t("quiverAdvanced.eventsOverlayHideBtn")}
            </Button>
          )}
        </div>
      </div>

      {error && <Callout tone="danger">{error}</Callout>}

      {open && overlay && (
        overlay.events.length === 0 ? (
          <div className="text-[11.5px]" style={{ color: "var(--text-muted)" }}>
            {t("quiverAdvanced.eventsOverlayEmpty")}
          </div>
        ) : (
          <div className="overflow-x-auto rounded border" style={{ borderColor: "var(--border-subtle)", background: "var(--bg-surface)" }}>
            <table className="w-full text-left text-[11.5px]" data-testid="quiver-events-overlay-table">
              <thead>
                <tr className="border-b" style={{ borderColor: "var(--border-subtle)", color: "var(--text-muted)" }}>
                  <th className="px-2.5 py-1 font-medium">{t("quiverAdvanced.colEventTs")}</th>
                  <th className="px-2.5 py-1 font-medium">{t("quiverAdvanced.colEventKind")}</th>
                  <th className="px-2.5 py-1 font-medium">{t("quiverAdvanced.colEventActor")}</th>
                  <th className="px-2.5 py-1 font-medium">{t("quiverAdvanced.colEventSummary")}</th>
                </tr>
              </thead>
              <tbody>
                {overlay.events.slice(0, 20).map((ev, idx) => (
                  <tr key={`${ev.ts}:${idx}`} className="border-b" style={{ borderColor: "var(--border-subtle)" }}>
                    <td className="px-2.5 py-1.5 font-mono whitespace-nowrap" style={{ color: "var(--text-secondary)" }}>
                      {new Date(ev.ts).toLocaleString(locale === "en-US" ? "en-US" : "zh-CN")}
                    </td>
                    <td className="px-2.5 py-1.5">
                      <Badge
                        tone={ev.kind === "STATE_TRANSITION" ? "amber" : ev.kind === "ACTION_EXECUTED" ? "ai" : "blue"}
                        mono
                      >
                        {ev.kind}
                      </Badge>
                    </td>
                    <td className="px-2.5 py-1.5 font-mono" style={{ color: "var(--text-muted)" }}>
                      {ev.actor || "—"}
                    </td>
                    <td className="px-2.5 py-1.5" style={{ color: "var(--text-primary)" }}>
                      {ev.summary}
                    </td>
                  </tr>
                ))}
              </tbody>
            </table>
          </div>
        )
      )}
    </div>
  );
}
