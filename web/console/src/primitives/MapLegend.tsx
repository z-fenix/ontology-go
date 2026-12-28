import { AlertCircle, Eye, EyeOff } from "lucide-react";

export interface MapLegendLayer {
  id: string;
  label: string;
  color: string;
  visible: boolean;
  count?: number;
  errorText?: string;
}

export interface MapLegendProps {
  title?: string;
  layers: MapLegendLayer[];
  statusItems?: Array<{ label: string; color: string }>;
  onToggleLayer: (layerId: string) => void;
  className?: string;
  "data-testid"?: string;
}

export function MapLegend({
  title = "地图图层",
  layers,
  statusItems = [],
  onToggleLayer,
  className = "",
  "data-testid": testId,
}: MapLegendProps) {
  return (
    <aside
      aria-label={title}
      data-testid={testId}
      className={`w-[240px] rounded-[6px] border p-2.5 flex flex-col gap-2 text-[12px] ${className}`}
      style={{
        background: "var(--er-canvas)",
        borderColor: "var(--er-line)",
        boxShadow: "var(--er-shadow-overlay)",
      }}
    >
      <div className="font-semibold" style={{ color: "var(--er-text)" }}>
        {title}
      </div>
      <div className="flex flex-col gap-1">
        {layers.map((layer) => (
          <button
            key={layer.id}
            type="button"
            aria-pressed={layer.visible}
            onClick={() => onToggleLayer(layer.id)}
            onKeyDown={(e) => {
              if (e.key === " ") {
                e.preventDefault();
                onToggleLayer(layer.id);
              }
            }}
            data-testid={`map-legend-layer-${layer.id}`}
            className="h-7 px-2 rounded-[4px] border-0 bg-transparent hover:bg-[var(--er-subtle)] flex items-center justify-between gap-2 text-left cursor-pointer"
            style={{ color: layer.visible ? "var(--er-text)" : "var(--er-text-3)" }}
          >
            <span className="flex items-center gap-2 min-w-0">
              <span
                className="h-2.5 w-2.5 rounded-full shrink-0"
                style={{ background: layer.color, opacity: layer.visible ? 1 : 0.35 }}
                aria-hidden="true"
              />
              <span className="truncate">{layer.label}</span>
              {layer.count !== undefined && (
                <span className="er-mono text-[11px]" style={{ color: "var(--er-text-3)" }}>
                  ({layer.count})
                </span>
              )}
            </span>
            <span className="shrink-0 flex items-center gap-1">
              {layer.errorText && (
                <AlertCircle size={12} style={{ color: "var(--er-danger)" }} aria-label={layer.errorText} />
              )}
              {layer.visible ? <Eye size={13} /> : <EyeOff size={13} />}
            </span>
          </button>
        ))}
      </div>

      {statusItems.length > 0 && (
        <div className="pt-2 border-t flex flex-wrap gap-2" style={{ borderColor: "var(--er-line)" }}>
          {statusItems.map((st) => (
            <span key={st.label} className="inline-flex items-center gap-1 text-[11px]" style={{ color: "var(--er-text-2)" }}>
              <span className="h-2 w-2 rounded-full inline-block" style={{ background: st.color }} />
              {st.label}
            </span>
          ))}
        </div>
      )}
    </aside>
  );
}
