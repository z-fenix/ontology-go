import { useState, type ReactNode } from "react";
import { Table as TableIcon, BarChart3 } from "lucide-react";
import { ModernButton } from "./Button";

export const ENVIRONMENT_RAIL_CHART_PALETTE_LIGHT = ["#0F766E", "#2F55A4", "#B87A14", "#7A3E8E"] as const;
export const ENVIRONMENT_RAIL_CHART_PALETTE_DARK = ["#4DB6A9", "#97B5F1", "#E3AE52", "#D6A3E6"] as const;

export interface ChartSeriesRow {
  label: string;
  values: Record<string, number>;
}

export interface ChartFrameProps {
  title: string;
  subtitle?: string;
  seriesNames: string[];
  rows: ChartSeriesRow[];
  loading?: boolean;
  emptyLabel?: string;
  tableToggleLabel?: string;
  chartToggleLabel?: string;
  otherSeriesLabel?: string;
  children?: (resolvedSeries: string[]) => ReactNode;
  className?: string;
  "data-testid"?: string;
}

/**
 * Collapses more than 4 series into a trailing "其他" bucket to keep charts readable.
 */
export function normalizeChartSeries(
  seriesNames: string[],
  rows: ChartSeriesRow[],
  otherLabel = "其他",
): { series: string[]; rows: ChartSeriesRow[] } {
  if (seriesNames.length <= 4) {
    return { series: seriesNames, rows };
  }
  const primary = seriesNames.slice(0, 4);
  const overflow = seriesNames.slice(4);
  const collapsed = rows.map((r) => {
    const nextVals: Record<string, number> = {};
    for (const key of primary) {
      nextVals[key] = r.values[key] ?? 0;
    }
    nextVals[otherLabel] = overflow.reduce((sum, key) => sum + (r.values[key] ?? 0), 0);
    return { label: r.label, values: nextVals };
  });
  return { series: [...primary, otherLabel], rows: collapsed };
}

export function ChartFrame({
  title,
  subtitle,
  seriesNames,
  rows,
  loading = false,
  emptyLabel = "暂无图表数据",
  tableToggleLabel = "查看数据表",
  chartToggleLabel = "返回图表",
  otherSeriesLabel = "其他",
  children,
  className = "",
  "data-testid": testId,
}: ChartFrameProps) {
  const [showTable, setShowTable] = useState(false);
  const normalized = normalizeChartSeries(seriesNames, rows, otherSeriesLabel);

  const maxValue = Math.max(
    1,
    ...normalized.rows.flatMap((r) => normalized.series.map((s) => Math.abs(r.values[s] ?? 0))),
  );

  return (
    <section
      data-testid={testId}
      className={`rounded-[4px] border flex flex-col overflow-hidden ${className}`}
      style={{ borderColor: "var(--er-line)", background: "var(--er-canvas)" }}
    >
      <div
        className="px-4 py-2.5 border-b flex items-center justify-between gap-2 shrink-0"
        style={{ borderColor: "var(--er-line)", background: "var(--er-subtle)" }}
      >
        <div className="min-w-0">
          <h3 className="text-[14px] font-semibold m-0 truncate">{title}</h3>
          {subtitle && (
            <div className="text-[12px] truncate" style={{ color: "var(--er-text-2)" }}>
              {subtitle}
            </div>
          )}
        </div>
        <ModernButton
          size="sm"
          variant="secondary"
          icon={showTable ? <BarChart3 size={13} /> : <TableIcon size={13} />}
          onPress={() => setShowTable((v) => !v)}
          data-testid={testId ? `${testId}-toggle-table` : undefined}
        >
          {showTable ? chartToggleLabel : tableToggleLabel}
        </ModernButton>
      </div>

      <div className="p-4">
        {loading ? (
          <div className="h-[180px] flex items-center justify-center text-[12px]" style={{ color: "var(--er-text-3)" }}>
            Loading...
          </div>
        ) : normalized.rows.length === 0 ? (
          <div className="h-[140px] flex items-center justify-center text-[13px]" style={{ color: "var(--er-text-2)" }}>
            {emptyLabel}
          </div>
        ) : showTable ? (
          <div className="overflow-x-auto">
            <table className="w-full border-collapse text-[12px]" data-testid={testId ? `${testId}-data-table` : undefined}>
              <thead>
                <tr className="h-8 border-b" style={{ background: "var(--er-subtle)", borderColor: "var(--er-line)" }}>
                  <th className="px-3 text-left font-medium" style={{ color: "var(--er-text-2)" }}>
                    维度
                  </th>
                  {normalized.series.map((s) => (
                    <th key={s} className="px-3 text-right font-medium" style={{ color: "var(--er-text-2)" }}>
                      {s}
                    </th>
                  ))}
                </tr>
              </thead>
              <tbody>
                {normalized.rows.map((r) => (
                  <tr key={r.label} className="h-9 border-b" style={{ borderColor: "var(--er-line)" }}>
                    <td className="px-3 font-medium">{r.label}</td>
                    {normalized.series.map((s) => (
                      <td key={s} className="px-3 er-num">
                        {(r.values[s] ?? 0).toLocaleString()}
                      </td>
                    ))}
                  </tr>
                ))}
              </tbody>
            </table>
          </div>
        ) : children ? (
          children(normalized.series)
        ) : (
          <div className="flex flex-col gap-2.5" role="list" aria-label={title}>
            <div className="flex flex-wrap items-center gap-3 text-[12px]">
              {normalized.series.map((s, idx) => (
                <span key={s} className="inline-flex items-center gap-1.5">
                  <span
                    className="h-2.5 w-2.5 rounded-[2px] inline-block"
                    style={{
                      background:
                        ENVIRONMENT_RAIL_CHART_PALETTE_LIGHT[idx] ?? "var(--er-control)",
                    }}
                  />
                  <span>{s}</span>
                </span>
              ))}
            </div>
            {normalized.rows.map((row) => (
              <div
                key={row.label}
                role="listitem"
                tabIndex={0}
                aria-label={`${row.label}: ${normalized.series.map((s) => `${s} ${row.values[s] ?? 0}`).join(", ")}`}
                className="flex flex-col gap-1 py-1 rounded-[4px] outline-none"
              >
                <div className="flex items-center justify-between text-[12px]">
                  <span className="truncate font-medium">{row.label}</span>
                  <span className="er-mono text-[11px]" style={{ color: "var(--er-text-2)" }}>
                    {normalized.series.map((s) => `${s}: ${(row.values[s] ?? 0).toLocaleString()}`).join(" · ")}
                  </span>
                </div>
                <div className="flex flex-col gap-1">
                  {normalized.series.map((s, idx) => {
                    const val = row.values[s] ?? 0;
                    const pct = Math.max(2, Math.round((Math.abs(val) / maxValue) * 100));
                    return (
                      <div key={s} className="h-2 w-full rounded-[2px] overflow-hidden" style={{ background: "var(--er-inset)" }}>
                        <div
                          className="h-full rounded-[2px]"
                          style={{
                            width: `${pct}%`,
                            background: ENVIRONMENT_RAIL_CHART_PALETTE_LIGHT[idx] ?? "var(--er-control)",
                          }}
                        />
                      </div>
                    );
                  })}
                </div>
              </div>
            ))}
          </div>
        )}
      </div>
    </section>
  );
}
