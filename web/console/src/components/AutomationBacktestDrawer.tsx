import { Activity, ChevronRight, Clock, History, RotateCcw, ShieldCheck } from "lucide-react";
import { useEffect, useMemo, useState } from "react";
import { useTranslation } from "react-i18next";
import { backtestAutomation, type SessionConfig } from "../api";
import {
  Badge,
  Button,
  Callout,
  Card,
  CardBody,
  CardHeader,
  Drawer,
  EmptyState,
  FieldLabel,
  Input,
  Spinner,
  type BadgeTone,
} from "../design-system";
import { translateApiError } from "../i18n/ontology";
import type { AutomationBacktestResponse } from "../types";

export interface AutomationBacktestDrawerProps {
  open: boolean;
  onClose: () => void;
  session: SessionConfig;
  automationName: string;
}

function outcomeTone(outcome: string): BadgeTone {
  switch (outcome) {
    case "WOULD_TRIGGER":
      return "green";
    case "SUPPRESSED_MUTE":
      return "amber";
    case "COALESCED_DIGEST":
      return "blue";
    default:
      return "red";
  }
}

function triggerTone(kind: string, mode?: string): BadgeTone {
  if (kind === "TIME_SERIES") return "amber";
  if (kind === "GEOFENCE") return "blue";
  if (kind === "OBJECT_SET" && mode === "THRESHOLD") return "green";
  return "neutral";
}

export function AutomationBacktestDrawer({
  open,
  onClose,
  session,
  automationName,
}: AutomationBacktestDrawerProps) {
  const { t } = useTranslation();

  const [windowDays, setWindowDays] = useState("7");
  const [pageNumber, setPageNumber] = useState(1);
  const [loading, setLoading] = useState(false);
  const [result, setResult] = useState<AutomationBacktestResponse | null>(null);
  const [err, setErr] = useState("");

  const runBacktest = async (pageToken?: string, nextPageNum = 1) => {
    if (!automationName) return;
    setLoading(true);
    setErr("");
    try {
      const parsed = Number.parseInt(windowDays, 10);
      const clamped = Number.isFinite(parsed) ? Math.min(30, Math.max(1, parsed)) : 7;
      const res = await backtestAutomation(session, automationName, {
        windowDays: clamped,
        ...(pageToken ? { pageToken } : {}),
      });
      setResult(res);
      setPageNumber(nextPageNum);
    } catch (e) {
      setErr(translateApiError(e, t));
    } finally {
      setLoading(false);
    }
  };

  useEffect(() => {
    if (open && automationName) {
      setResult(null);
      setErr("");
      setPageNumber(1);
      void runBacktest(undefined, 1);
    }
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [open, automationName, session.ontology]);

  const maxBucketValue = useMemo(() => {
    if (!result?.hourlyHistogram?.length) return 1;
    return Math.max(
      1,
      ...result.hourlyHistogram.map((b) =>
        Math.max(b.matched, b.wouldTrigger + b.suppressedMute + b.coalescedDigest + b.suppressedDepth),
      ),
    );
  }, [result]);

  const outcomeLabel = (outcome: string) => {
    switch (outcome) {
      case "WOULD_TRIGGER":
        return t("lakehouseDagDriftBacktest.backtestOutcomeTrigger");
      case "SUPPRESSED_MUTE":
        return t("lakehouseDagDriftBacktest.backtestOutcomeMuted");
      case "COALESCED_DIGEST":
        return t("lakehouseDagDriftBacktest.backtestOutcomeCoalesced");
      default:
        return t("lakehouseDagDriftBacktest.backtestOutcomeCausal");
    }
  };

  const triggerDisplay = result
    ? result.triggerMode
      ? `${result.triggerKind} · ${result.triggerMode}`
      : result.triggerKind
    : "";

  return (
    <Drawer
      open={open}
      onClose={onClose}
      title={`${t("lakehouseDagDriftBacktest.backtestDrawerTitle")} · ${automationName}`}
      width={780}
    >
      <div className="flex flex-col gap-4" data-testid="automation-backtest-drawer">
        <div className="flex items-center justify-between gap-2 flex-wrap">
          <div className="flex items-center gap-2 flex-wrap">
            <Badge tone="green">
              <ShieldCheck size={11} />
              {t("lakehouseDagDriftBacktest.backtestZeroSideEffectBadge")}
            </Badge>
            {result?.triggerKind && (
              <Badge
                tone={triggerTone(result.triggerKind, result.triggerMode)}
                mono
                data-testid="automation-backtest-trigger-badge"
              >
                {t("lakehouseDagDriftBacktest.backtestTriggerBadge", { kind: triggerDisplay })}
              </Badge>
            )}
          </div>
          <span className="font-mono-num text-[11.5px]" style={{ color: "var(--text-muted)" }}>
            {automationName}
          </span>
        </div>

        <p className="m-0 text-[12.5px]" style={{ color: "var(--text-secondary)" }}>
          {t("lakehouseDagDriftBacktest.backtestSubtitle")}
        </p>

        <div
          className="flex items-end justify-between gap-3 flex-wrap rounded-lg border p-3"
          style={{ background: "var(--bg-surface-muted)", borderColor: "var(--border-subtle)" }}
        >
          <div className="flex items-end gap-3 flex-wrap">
            <div className="w-[180px]">
              <FieldLabel>{t("lakehouseDagDriftBacktest.backtestWindowLabel")}</FieldLabel>
              <Input
                type="number"
                min={1}
                max={30}
                className="w-full font-mono-num"
                value={windowDays}
                onChange={(e) => setWindowDays(e.target.value)}
                data-testid="automation-backtest-window-input"
              />
            </div>
            <Button
              variant="primary"
              icon={<History size={13} />}
              loading={loading}
              onClick={() => void runBacktest(undefined, 1)}
              data-testid="automation-backtest-run-btn"
            >
              {t("lakehouseDagDriftBacktest.backtestRunBtn")}
            </Button>
          </div>
          <div className="flex items-center gap-2">
            {pageNumber > 1 && (
              <Button
                variant="default"
                size="sm"
                icon={<RotateCcw size={12} />}
                disabled={loading}
                onClick={() => void runBacktest(undefined, 1)}
                data-testid="automation-backtest-reset-page-btn"
              >
                {t("lakehouseDagDriftBacktest.backtestResetPageBtn")}
              </Button>
            )}
            <Badge mono data-testid="automation-backtest-page-indicator">
              {t("lakehouseDagDriftBacktest.backtestPageIndicator", { page: pageNumber })}
            </Badge>
            {result?.nextPageToken && (
              <Button
                variant="default"
                size="sm"
                icon={<ChevronRight size={12} />}
                loading={loading}
                onClick={() => void runBacktest(result.nextPageToken, pageNumber + 1)}
                data-testid="automation-backtest-next-page-btn"
              >
                {t("lakehouseDagDriftBacktest.backtestNextPageBtn")}
              </Button>
            )}
          </div>
        </div>

        {err && <Callout tone="danger" title={err} />}

        {loading && !result ? (
          <div className="py-10 text-center">
            <Spinner />
          </div>
        ) : result ? (
          <>
            <div className="grid grid-cols-2 md:grid-cols-3 gap-2.5" data-testid="automation-backtest-kpis">
              {[
                { label: t("lakehouseDagDriftBacktest.backtestKpiScanned"), val: result.scannedEvents, tone: "var(--text-primary)" },
                { label: t("lakehouseDagDriftBacktest.backtestKpiMatched"), val: result.matchedCount, tone: "var(--accent)" },
                { label: t("lakehouseDagDriftBacktest.backtestKpiWouldTrigger"), val: result.wouldTriggerCount, tone: "var(--success)" },
                { label: t("lakehouseDagDriftBacktest.backtestKpiMuted"), val: result.suppressedByMuteCount, tone: "var(--warning-text, #f59e0b)" },
                { label: t("lakehouseDagDriftBacktest.backtestKpiCoalesced"), val: result.coalescedByDigestCount, tone: "var(--accent)" },
                { label: t("lakehouseDagDriftBacktest.backtestKpiCausalDepth"), val: result.suppressedByCausalDepthCount, tone: "var(--danger-text, #ef4444)" },
              ].map((kpi) => (
                <div
                  key={kpi.label}
                  className="rounded-lg border p-3"
                  style={{ background: "var(--bg-surface-muted)", borderColor: "var(--border-subtle)" }}
                >
                  <div className="text-[11px]" style={{ color: "var(--text-muted)" }}>
                    {kpi.label}
                  </div>
                  <div className="text-[20px] font-bold font-mono-num mt-0.5" style={{ color: kpi.tone }}>
                    {kpi.val}
                  </div>
                </div>
              ))}
            </div>

            {result.truncated && (
              <Callout tone="warning">
                <div className="flex items-center justify-between gap-2 flex-wrap">
                  <span>{t("lakehouseDagDriftBacktest.backtestTruncatedNotice", { count: result.scannedEvents })}</span>
                  {result.nextPageToken && (
                    <Button
                      variant="default"
                      size="sm"
                      icon={<ChevronRight size={12} />}
                      loading={loading}
                      onClick={() => void runBacktest(result.nextPageToken, pageNumber + 1)}
                    >
                      {t("lakehouseDagDriftBacktest.backtestNextPageBtn")}
                    </Button>
                  )}
                </div>
              </Callout>
            )}

            {result.hiddenHitsCount > 0 && (
              <Callout tone="info">
                {t("lakehouseDagDriftBacktest.backtestHiddenNotice", { count: result.hiddenHitsCount })}
              </Callout>
            )}

            {/* Hourly UTC Bar Histogram */}
            <Card>
              <CardHeader
                title={
                  <span className="flex items-center gap-1.5">
                    <Activity size={13} style={{ color: "var(--accent)" }} />
                    {t("lakehouseDagDriftBacktest.backtestHistogramTitle")}
                  </span>
                }
                action={<Badge mono>{result.hourlyHistogram.length}</Badge>}
              />
              <CardBody>
                {result.hourlyHistogram.length === 0 ? (
                  <EmptyState title={t("lakehouseDagDriftBacktest.backtestHistogramEmpty")} />
                ) : (
                  <div className="flex flex-col gap-2" data-testid="automation-backtest-histogram">
                    {result.hourlyHistogram.map((b) => {
                      const suppressed = b.suppressedMute + b.coalescedDigest + b.suppressedDepth;
                      const trigPct = Math.round((b.wouldTrigger / maxBucketValue) * 100);
                      const supPct = Math.round((suppressed / maxBucketValue) * 100);
                      return (
                        <div key={b.hour} className="grid grid-cols-12 items-center gap-2 text-[11.5px]">
                          <span className="col-span-4 font-mono-num truncate" style={{ color: "var(--text-secondary)" }}>
                            <Clock size={10} className="inline mr-1 opacity-70" />
                            {b.hour.replace("T", " ").replace(":00Z", "Z")}
                          </span>
                          <div
                            className="col-span-6 h-3 rounded overflow-hidden flex"
                            style={{ background: "var(--bg-subtle)" }}
                          >
                            <div
                              style={{
                                width: `${trigPct}%`,
                                background: "var(--success)",
                              }}
                              title={`wouldTrigger=${b.wouldTrigger}`}
                            />
                            <div
                              style={{
                                width: `${supPct}%`,
                                background: "var(--warning-text, #f59e0b)",
                              }}
                              title={`suppressed=${suppressed}`}
                            />
                          </div>
                          <span className="col-span-2 text-right font-mono-num" style={{ color: "var(--text-muted)" }}>
                            {b.wouldTrigger}/{b.matched}
                          </span>
                        </div>
                      );
                    })}
                  </div>
                )}
              </CardBody>
            </Card>

            {/* Caller-Trimmed Sample Hits */}
            <Card className="overflow-hidden">
              <CardHeader
                title={t("lakehouseDagDriftBacktest.backtestSamplesTitle")}
                action={<Badge mono>{result.sampleHits.length}</Badge>}
              />
              {result.sampleHits.length === 0 ? (
                <CardBody>
                  <EmptyState title={t("lakehouseDagDriftBacktest.backtestSamplesEmpty")} />
                </CardBody>
              ) : (
                <div className="overflow-x-auto max-h-[260px]">
                  <table className="console-table compact" data-testid="automation-backtest-samples">
                    <thead>
                      <tr>
                        <th>{t("lakehouseDagDriftBacktest.backtestColTime")}</th>
                        <th>{t("lakehouseDagDriftBacktest.backtestColObject")}</th>
                        <th>{t("lakehouseDagDriftBacktest.backtestColOp")}</th>
                        <th>{t("lakehouseDagDriftBacktest.backtestColOutcome")}</th>
                        <th>{t("lakehouseDagDriftBacktest.backtestColParams")}</th>
                      </tr>
                    </thead>
                    <tbody>
                      {result.sampleHits.map((hit, idx) => (
                        <tr key={`${hit.outboxId ?? 0}-${hit.pk}-${hit.occurredAt}-${idx}`}>
                          <td className="font-mono-num text-[11px] whitespace-nowrap" style={{ color: "var(--text-muted)" }}>
                            {new Date(hit.occurredAt).toLocaleString()}
                          </td>
                          <td className="font-mono-num text-[12px] font-medium">
                            <div>{hit.objectType}:{hit.pk}</div>
                            {(hit.metricValue !== undefined || hit.transition) && (
                              <div className="flex items-center gap-1 mt-0.5 flex-wrap">
                                {hit.metricValue !== undefined && (
                                  <Badge tone="amber" mono>
                                    {t("lakehouseDagDriftBacktest.backtestMetricLabel", { value: hit.metricValue })}
                                  </Badge>
                                )}
                                {hit.transition && (
                                  <Badge tone="blue" mono>
                                    {t("lakehouseDagDriftBacktest.backtestZoneLabel", {
                                      transition: hit.transition,
                                      zone: hit.zoneKey ?? "—",
                                    })}
                                  </Badge>
                                )}
                              </div>
                            )}
                          </td>
                          <td>
                            <Badge tone="neutral" mono>{hit.op}</Badge>
                          </td>
                          <td>
                            <Badge tone={outcomeTone(hit.outcome)}>{outcomeLabel(hit.outcome)}</Badge>
                          </td>
                          <td className="font-mono-num text-[11px] max-w-[240px] truncate" title={JSON.stringify(hit.renderedParams ?? {})}>
                            {hit.renderedParams ? JSON.stringify(hit.renderedParams) : "—"}
                          </td>
                        </tr>
                      ))}
                    </tbody>
                  </table>
                </div>
              )}
            </Card>
          </>
        ) : null}
      </div>
    </Drawer>
  );
}
