import { useState } from "react";
import { Lock, Sparkles } from "lucide-react";
import { ViewSwitch } from "./NavigationControls";

export type LineageLayerKey =
  | "source"
  | "pipeline"
  | "dataset"
  | "object"
  | "interface"
  | "action"
  | "consumer";

export interface LayeredLineageNode {
  id: string;
  layer: LineageLayerKey;
  label: string;
  fieldLabel?: string;
  unauthorized?: boolean;
  inferred?: boolean;
  impactLevel?: "breaking" | "warn" | "info";
}

export interface LayeredLineageProps {
  nodes: LayeredLineageNode[];
  focusedId?: string;
  onFocusNode?: (node: LayeredLineageNode) => void;
  defaultMode?: "asset" | "field";
  className?: string;
  "data-testid"?: string;
}

const LAYERS: Array<{ key: LineageLayerKey; label: string }> = [
  { key: "source", label: "数据源" },
  { key: "pipeline", label: "管道" },
  { key: "dataset", label: "数据集" },
  { key: "object", label: "对象类型" },
  { key: "interface", label: "语义接口" },
  { key: "action", label: "动作 / 函数" },
  { key: "consumer", label: "应用 / 看板 / 智能体" },
];

const MAX_NODES_PER_LAYER = 100;

export function LayeredLineage({
  nodes,
  focusedId,
  onFocusNode,
  defaultMode = "asset",
  className = "",
  "data-testid": testId,
}: LayeredLineageProps) {
  const [mode, setMode] = useState<"asset" | "field">(defaultMode);

  return (
    <div
      data-testid={testId}
      className={`rounded-[4px] border overflow-hidden flex flex-col ${className}`}
      style={{ borderColor: "var(--er-line)", background: "var(--er-canvas)" }}
    >
      <div
        className="px-3.5 h-10 border-b flex items-center justify-between gap-3 shrink-0"
        style={{ background: "var(--er-subtle)", borderColor: "var(--er-line)" }}
      >
        <span className="text-[13px] font-semibold">分层血缘与影响分析（7 层）</span>
        <ViewSwitch
          aria-label="Lineage granularity"
          value={mode}
          onChange={(v) => setMode(v as "asset" | "field")}
          options={[
            { value: "asset", label: "按资产" },
            { value: "field", label: "按字段" },
          ]}
        />
      </div>

      <div className="overflow-x-auto">
        <div className="grid grid-cols-7 min-w-[1050px] divide-x" style={{ borderColor: "var(--er-line)" }}>
          {LAYERS.map((layer) => {
            const layerNodes = nodes.filter((n) => n.layer === layer.key);
            const visible = layerNodes.slice(0, MAX_NODES_PER_LAYER);
            const overflow = Math.max(0, layerNodes.length - visible.length);
            return (
              <div key={layer.key} className="flex flex-col min-w-0">
                <div
                  className="h-8 px-2.5 border-b flex items-center justify-between text-[12px] font-medium"
                  style={{ background: "var(--er-subtle)", borderColor: "var(--er-line)", color: "var(--er-text-2)" }}
                >
                  <span className="truncate">{layer.label}</span>
                  <span className="er-mono text-[11px]">{layerNodes.length}</span>
                </div>
                <div className="p-2 flex flex-col gap-1.5 min-h-[160px] max-h-[340px] overflow-y-auto">
                  {visible.length === 0 ? (
                    <span className="text-[12px] px-1" style={{ color: "var(--er-text-3)" }}>
                      —
                    </span>
                  ) : (
                    visible.map((node) => {
                      const active = focusedId === node.id;
                      return (
                        <button
                          key={node.id}
                          type="button"
                          disabled={node.unauthorized}
                          onClick={() => !node.unauthorized && onFocusNode?.(node)}
                          data-testid={`lineage-node-${node.id}`}
                          className="min-h-8 px-2 py-1 rounded-[4px] border text-left text-[12px] flex items-center justify-between gap-1.5 cursor-pointer disabled:cursor-not-allowed"
                          style={{
                            background: active
                              ? "var(--er-accent-bg)"
                              : node.impactLevel === "breaking"
                                ? "var(--er-danger-bg)"
                                : "var(--er-canvas)",
                            borderColor: active
                              ? "var(--er-accent)"
                              : node.impactLevel === "breaking"
                                ? "var(--er-danger)"
                                : "var(--er-line)",
                            color: node.unauthorized ? "var(--er-text-3)" : "var(--er-text)",
                          }}
                        >
                          <span className="truncate">
                            {node.unauthorized
                              ? "无权查看"
                              : mode === "field" && node.fieldLabel
                                ? `${node.label}.${node.fieldLabel}`
                                : node.label}
                          </span>
                          <span className="shrink-0 inline-flex items-center gap-1">
                            {node.unauthorized && <Lock size={11} aria-hidden="true" />}
                            {node.inferred && <Sparkles size={11} style={{ color: "var(--er-warn)" }} aria-label="推断" />}
                          </span>
                        </button>
                      );
                    })
                  )}
                  {overflow > 0 && (
                    <div className="text-[11px] er-mono px-1" style={{ color: "var(--er-text-3)" }}>
                      +{overflow} 更多
                    </div>
                  )}
                </div>
              </div>
            );
          })}
        </div>
      </div>
    </div>
  );
}
