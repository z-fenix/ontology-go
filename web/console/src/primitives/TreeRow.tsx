import type { ReactNode } from "react";
import { AlertCircle, ChevronDown, ChevronRight, Loader2 } from "lucide-react";

export interface TreeRowProps {
  id: string;
  depth: number;
  maxDepth?: number;
  hasChildren: boolean;
  expanded: boolean;
  selected?: boolean;
  loading?: boolean;
  errorText?: string;
  onToggleExpand?: () => void;
  onSelect?: () => void;
  onMovePrev?: () => void;
  onMoveNext?: () => void;
  label: ReactNode;
  trailing?: ReactNode;
  "data-testid"?: string;
}

export function TreeRow({
  depth,
  maxDepth = 8,
  hasChildren,
  expanded,
  selected = false,
  loading = false,
  errorText,
  onToggleExpand,
  onSelect,
  onMovePrev,
  onMoveNext,
  label,
  trailing,
  "data-testid": testId,
}: TreeRowProps) {
  const atMaxDepth = depth >= maxDepth;

  const handleKeyDown = (e: React.KeyboardEvent<HTMLDivElement>) => {
    if (e.key === "ArrowRight" && hasChildren && !expanded && !atMaxDepth) {
      e.preventDefault();
      onToggleExpand?.();
    } else if (e.key === "ArrowLeft" && expanded) {
      e.preventDefault();
      onToggleExpand?.();
    } else if (e.key === "ArrowUp") {
      e.preventDefault();
      onMovePrev?.();
    } else if (e.key === "ArrowDown") {
      e.preventDefault();
      onMoveNext?.();
    } else if (e.key === "Enter" || e.key === " ") {
      e.preventDefault();
      onSelect?.();
    }
  };

  return (
    <div
      role="treeitem"
      aria-expanded={hasChildren && !atMaxDepth ? expanded : undefined}
      aria-selected={selected}
      aria-level={depth + 1}
      tabIndex={0}
      data-testid={testId}
      onClick={() => onSelect?.()}
      onKeyDown={handleKeyDown}
      className="h-9 px-2 border-b flex items-center justify-between gap-2 text-[13px] cursor-pointer outline-none hover:bg-[var(--er-subtle)]"
      style={{
        paddingLeft: `${8 + depth * 20}px`,
        borderColor: "var(--er-line)",
        background: selected ? "var(--er-accent-bg)" : "transparent",
        color: selected ? "var(--er-accent)" : "var(--er-text)",
        fontWeight: selected ? 600 : 400,
      }}
    >
      <div className="flex items-center gap-1.5 min-w-0 flex-1">
        {hasChildren && !atMaxDepth ? (
          <button
            type="button"
            onClick={(e) => {
              e.stopPropagation();
              onToggleExpand?.();
            }}
            aria-label={expanded ? "收起下级" : "展开下级"}
            className="h-4 w-4 inline-flex items-center justify-center border-0 bg-transparent p-0 cursor-pointer shrink-0"
            style={{ color: "var(--er-text-2)" }}
          >
            {loading ? (
              <Loader2 size={13} className="animate-spin" />
            ) : expanded ? (
              <ChevronDown size={14} />
            ) : (
              <ChevronRight size={14} />
            )}
          </button>
        ) : (
          <span className="inline-block w-4 shrink-0" aria-hidden="true" />
        )}
        <div className="min-w-0 flex-1 truncate">{label}</div>
        {atMaxDepth && hasChildren && (
          <span className="text-[11px] shrink-0" style={{ color: "var(--er-text-3)" }}>
            已达最大层级
          </span>
        )}
        {errorText && (
          <span className="inline-flex items-center gap-1 text-[11px] shrink-0" style={{ color: "var(--er-danger)" }}>
            <AlertCircle size={12} />
            {errorText}
          </span>
        )}
      </div>
      {trailing && <div className="shrink-0 flex items-center gap-2">{trailing}</div>}
    </div>
  );
}
