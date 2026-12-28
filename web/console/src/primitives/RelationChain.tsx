import { useRef, useState } from "react";
import { ArrowRight, ChevronDown, Lock } from "lucide-react";
import { ObjectIdentity } from "./ObjectIdentity";

export interface RelationChainNode {
  id: string;
  title: string;
  typeLabel: string;
  relationLabel?: string;
  summary?: string;
  current?: boolean;
  unauthorized?: boolean;
  masked?: boolean;
}

export interface RelationChainProps {
  nodes: RelationChainNode[];
  orientation?: "horizontal" | "vertical";
  maxVisible?: number;
  onSelectNode?: (node: RelationChainNode) => void;
  moreLabel?: (remaining: number) => string;
  className?: string;
}

export function RelationChain({
  nodes,
  orientation = "horizontal",
  maxVisible = 5,
  onSelectNode,
  moreLabel = (n) => `还有 ${n} 个`,
  className = "",
}: RelationChainProps) {
  const [expanded, setExpanded] = useState(false);
  const itemRefs = useRef<Array<HTMLButtonElement | null>>([]);
  const visible = expanded ? nodes : nodes.slice(0, maxVisible);
  const hiddenCount = Math.max(0, nodes.length - visible.length);

  const handleKeyDown = (index: number, e: React.KeyboardEvent<HTMLButtonElement>) => {
    const prevKey = orientation === "horizontal" ? "ArrowLeft" : "ArrowUp";
    const nextKey = orientation === "horizontal" ? "ArrowRight" : "ArrowDown";
    if (e.key === nextKey && index < visible.length - 1) {
      e.preventDefault();
      itemRefs.current[index + 1]?.focus();
    } else if (e.key === prevKey && index > 0) {
      e.preventDefault();
      itemRefs.current[index - 1]?.focus();
    }
  };

  if (orientation === "vertical") {
    return (
      <div className={`flex flex-col gap-2 ${className}`} role="list" aria-label="Relation chain">
        {visible.map((node, idx) => (
          <div key={node.id} role="listitem" className="flex flex-col gap-1">
            {idx > 0 && node.relationLabel && (
              <div className="flex items-center gap-1 pl-2 text-[11px]" style={{ color: "var(--er-text-3)" }}>
                <ChevronDown size={12} aria-hidden="true" />
                <span>{node.relationLabel}</span>
              </div>
            )}
            <button
              ref={(el) => {
                itemRefs.current[idx] = el;
              }}
              type="button"
              disabled={node.unauthorized}
              onKeyDown={(e) => handleKeyDown(idx, e)}
              onClick={() => !node.unauthorized && onSelectNode?.(node)}
              className="w-full text-left rounded-[6px] p-2.5 border cursor-pointer disabled:cursor-not-allowed"
              style={{
                background: node.current ? "var(--er-accent-bg)" : "var(--er-canvas)",
                borderColor: node.current ? "var(--er-accent)" : "var(--er-line)",
                borderWidth: node.current ? "2px" : "1px",
              }}
            >
              <ObjectIdentity
                id={node.id}
                title={node.title}
                typeLabel={node.typeLabel}
                layout="stacked"
                state={node.unauthorized ? "unauthorized" : node.masked ? "masked" : "default"}
              />
              {node.summary && !node.unauthorized && (
                <div className="mt-1 text-[12px] truncate" style={{ color: "var(--er-text-2)" }}>
                  {node.summary}
                </div>
              )}
            </button>
          </div>
        ))}
        {hiddenCount > 0 && (
          <button
            type="button"
            onClick={() => setExpanded(true)}
            className="h-8 px-3 rounded-[4px] border text-[12px] font-medium cursor-pointer self-start"
            style={{
              background: "var(--er-subtle)",
              borderColor: "var(--er-line)",
              color: "var(--er-accent)",
            }}
          >
            {moreLabel(hiddenCount)}
          </button>
        )}
      </div>
    );
  }

  return (
    <div className={`flex items-center gap-0 overflow-x-auto py-1 ${className}`} role="list" aria-label="Relation chain">
      {visible.map((node, idx) => (
        <div key={node.id} role="listitem" className="flex items-center shrink-0">
          {idx > 0 && (
            <div className="w-[28px] flex flex-col items-center justify-center shrink-0" style={{ color: "var(--er-text-3)" }}>
              <ArrowRight size={15} aria-hidden="true" />
            </div>
          )}
          <button
            ref={(el) => {
              itemRefs.current[idx] = el;
            }}
            type="button"
            disabled={node.unauthorized}
            onKeyDown={(e) => handleKeyDown(idx, e)}
            onClick={() => !node.unauthorized && onSelectNode?.(node)}
            className="min-w-[200px] max-w-[240px] h-[116px] rounded-[6px] p-3 border text-left flex flex-col justify-between cursor-pointer disabled:cursor-not-allowed"
            style={{
              background: node.current ? "var(--er-accent-bg)" : "var(--er-canvas)",
              borderColor: node.current ? "var(--er-accent)" : "var(--er-line)",
              borderWidth: node.current ? "2px" : "1px",
            }}
          >
            <div className="flex items-center justify-between gap-2 text-[11px]" style={{ color: "var(--er-text-3)" }}>
              <span className="truncate">{node.typeLabel}</span>
              {node.unauthorized && <Lock size={12} aria-hidden="true" />}
            </div>
            <ObjectIdentity
              id={node.id}
              title={node.title}
              layout="stacked"
              state={node.unauthorized ? "unauthorized" : node.masked ? "masked" : "default"}
            />
            <div className="text-[12px] truncate" style={{ color: "var(--er-text-2)" }}>
              {node.unauthorized ? "无权查看" : node.summary || node.relationLabel || "—"}
            </div>
          </button>
        </div>
      ))}
      {hiddenCount > 0 && (
        <div className="flex items-center shrink-0 pl-2">
          <button
            type="button"
            onClick={() => setExpanded(true)}
            className="h-9 px-3 rounded-[4px] border text-[12px] font-medium cursor-pointer whitespace-nowrap"
            style={{
              background: "var(--er-subtle)",
              borderColor: "var(--er-line)",
              color: "var(--er-accent)",
            }}
          >
            {moreLabel(hiddenCount)}
          </button>
        </div>
      )}
    </div>
  );
}
