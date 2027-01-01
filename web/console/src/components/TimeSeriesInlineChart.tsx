import { Activity, RefreshCw, Sparkles } from "lucide-react";
import { useCallback, useEffect, useState } from "react";
import { useTranslation } from "react-i18next";
import { getTimeSeriesPoints, type SessionConfig, type TimeSeriesPointsResult } from "../api";
import { Badge, Button, Callout, Select } from "../design-system";
import { getCurrentLocale } from "../i18n";

interface Props {
  session: SessionConfig;
  objectType: string;
  pk: string;
  property: string;
  defaultUnit?: string;
  defaultInterval?: string;
  formulaSummary?: string;
}

export function TimeSeriesInlineChart({
  session,
  objectType,
  pk,
  property,
  defaultUnit,
  defaultInterval,
  formulaSummary,
}: Props) {
  const { t } = useTranslation();
  const isEn = getCurrentLocale() === "en-US";
  const [interval, setInterval] = useState(defaultInterval || "15m");
  const [agg, setAgg] = useState("avg");
  const [data, setData] = useState<TimeSeriesPointsResult | null>(null);
  const [loading, setLoading] = useState(false);
  const [err, setErr] = useState("");

  const load = useCallback(async () => {
    setLoading(true);
    setErr("");
    try {
      const res = await getTimeSeriesPoints(session, objectType, pk, property, {
        interval: interval === "raw" ? "" : interval,
        agg: interval === "raw" ? "raw" : agg,
        limit: 120,
      });
      setData(res);
    } catch (e) {
      setErr((e as Error).message);
      setData(null);
    } finally {
      setLoading(false);
    }
  }, [session, objectType, pk, property, interval, agg]);

  useEffect(() => {
    void load();
  }, [load]);

  const pts = data?.points ?? [];
  const vals = pts.map((p) => p.value);
  const minVal = vals.length > 0 ? Math.min(...vals) : 0;
  const maxVal = vals.length > 0 ? Math.max(...vals) : 0;
  const latestVal = vals.length > 0 ? vals[vals.length - 1] : 0;
  const avgVal = vals.length > 0 ? vals.reduce((a, b) => a + b, 0) / vals.length : 0;
  const unit = data?.unit || defaultUnit || "";

  // Build crisp responsive SVG polyline + gradient area.
  const W = 420;
  const H = 96;
  const padX = 8;
  const padY = 10;
  const span = Math.max(maxVal - minVal, 1e-6);
  const coords = pts.map((p, i) => {
    const x = pts.length === 1 ? W / 2 : padX + (i / (pts.length - 1)) * (W - padX * 2);
    const y = H - padY - ((p.value - minVal) / span) * (H - padY * 2);
    return { x, y, p };
  });
  const linePath = coords.map((c, i) => `${i === 0 ? "M" : "L"}${c.x.toFixed(1)},${c.y.toFixed(1)}`).join(" ");
  const areaPath =
    coords.length > 1
      ? `${linePath} L${coords[coords.length - 1].x.toFixed(1)},${H - padY} L${coords[0].x.toFixed(1)},${H - padY} Z`
      : "";

  return (
    <div
      className="mt-1.5 rounded-lg border p-2.5 flex flex-col gap-2"
      style={{ background: "var(--bg-surface-muted)", borderColor: "var(--border-subtle)" }}
    >
      <div className="flex flex-wrap items-center justify-between gap-2">
        <div className="flex flex-wrap items-center gap-1.5 text-[12px] font-medium min-w-0">
          <Activity size={13} className="shrink-0" style={{ color: "var(--accent)" }} />
          <span className="whitespace-nowrap">{isEn ? "Federated Timeseries" : "外接时序联邦流"}</span>
          {data?.seriesId && (
            <Badge tone="blue" mono className="max-w-[180px] truncate" title={data.seriesId}>
              {data.seriesId}
            </Badge>
          )}
          {data?.source && <Badge tone="neutral" mono>{data.source}</Badge>}
          {(Boolean(formulaSummary) || Boolean(data?.source?.startsWith("formula:"))) && (
            <span
              className="inline-flex items-center gap-1 rounded px-1.5 py-0.5 text-[10.5px] font-medium border"
              style={{
                background: "var(--ai-soft)",
                color: "var(--ai-text)",
                borderColor: "var(--ai-border)",
              }}
              title={formulaSummary || t("timeseriesSpatialSuggestExports.derivedFormulaTooltip")}
              data-testid="derived-timeseries-formula-badge"
            >
              <Sparkles size={10} />
              <span>{t("timeseriesSpatialSuggestExports.derivedFormulaBadge")}</span>
            </span>
          )}
        </div>
        <div className="flex items-center gap-1.5">
          <Select value={interval} onChange={(e) => setInterval(e.target.value)} className="h-7 text-[11px] w-[76px]">
            <option value="raw">{isEn ? "Raw" : "原始"}</option>
            <option value="15m">15m</option>
            <option value="30m">30m</option>
            <option value="1h">1h</option>
          </Select>
          {interval !== "raw" && (
            <Select value={agg} onChange={(e) => setAgg(e.target.value)} className="h-7 text-[11px] w-[72px]">
              <option value="avg">AVG</option>
              <option value="max">MAX</option>
              <option value="min">MIN</option>
              <option value="last">LAST</option>
            </Select>
          )}
          <Button size="xs" icon={<RefreshCw size={11} />} onClick={() => void load()} loading={loading}>
            {isEn ? "Sync" : "刷新"}
          </Button>
        </div>
      </div>

      {err ? (
        <Callout tone="danger">{err}</Callout>
      ) : pts.length === 0 ? (
        <div className="text-[11.5px] py-3 text-center" style={{ color: "var(--text-muted)" }}>
          {loading ? (isEn ? "Loading external points..." : "正在联邦拉取时序点位...") : isEn ? "No telemetry points in window" : "当前时间窗口暂无遥测点位"}
        </div>
      ) : (
        <>
          <div className="grid grid-cols-4 gap-1.5 text-[11px]">
            <div className="rounded px-2 py-1" style={{ background: "var(--bg-surface)" }}>
              <div style={{ color: "var(--text-muted)" }}>{isEn ? "Latest" : "最新值"}</div>
              <div className="font-mono-num font-bold">{latestVal.toFixed(1)} {unit}</div>
            </div>
            <div className="rounded px-2 py-1" style={{ background: "var(--bg-surface)" }}>
              <div style={{ color: "var(--text-muted)" }}>{isEn ? "Avg" : "均值"}</div>
              <div className="font-mono-num font-semibold">{avgVal.toFixed(1)} {unit}</div>
            </div>
            <div className="rounded px-2 py-1" style={{ background: "var(--bg-surface)" }}>
              <div style={{ color: "var(--text-muted)" }}>{isEn ? "Max" : "峰值"}</div>
              <div className="font-mono-num font-semibold">{maxVal.toFixed(1)} {unit}</div>
            </div>
            <div className="rounded px-2 py-1" style={{ background: "var(--bg-surface)" }}>
              <div style={{ color: "var(--text-muted)" }}>{isEn ? "Points" : "点数"}</div>
              <div className="font-mono-num font-semibold">{pts.length}</div>
            </div>
          </div>

          <svg viewBox={`0 0 ${W} ${H}`} className="w-full h-[96px] overflow-visible">
            <defs>
              <linearGradient id={`ts-grad-${property}`} x1="0" y1="0" x2="0" y2="1">
                <stop offset="0%" stopColor="var(--accent)" stopOpacity="0.28" />
                <stop offset="100%" stopColor="var(--accent)" stopOpacity="0.02" />
              </linearGradient>
            </defs>
            {areaPath && <path d={areaPath} fill={`url(#ts-grad-${property})`} />}
            {linePath && <path d={linePath} fill="none" stroke="var(--accent)" strokeWidth="2" strokeLinecap="round" strokeLinejoin="round" />}
            {coords.map((c, idx) => (
              <circle key={idx} cx={c.x} cy={c.y} r="2.2" fill="var(--accent)">
                <title>{`${new Date(c.p.ts).toLocaleTimeString()} · ${c.p.value} ${unit}`}</title>
              </circle>
            ))}
          </svg>
          <div className="flex items-center justify-between text-[10.5px] font-mono-num" style={{ color: "var(--text-muted)" }}>
            <span>{new Date(pts[0].ts).toLocaleTimeString()}</span>
            <span>{new Date(pts[pts.length - 1].ts).toLocaleTimeString()}</span>
          </div>
        </>
      )}
    </div>
  );
}
