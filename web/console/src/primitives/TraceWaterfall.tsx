import { useRef } from "react";

export type TraceStepKind = "LLM" | "TOOL" | "RETRIEVAL" | "ACTION" | "GUARDRAIL" | "CHECKPOINT";
export type TraceStepStatus = "ok" | "danger" | "blocked";

export interface TraceWaterfallSpan {
  id: string;
  label: string;
  kind: TraceStepKind;
  status: TraceStepStatus;
  offsetMs: number;
  durationMs: number;
  detail?: string;
}

export interface TraceWaterfallProps {
  spans: TraceWaterfallSpan[];
  selectedId?: string;
  onSelectSpan?: (span: TraceWaterfallSpan) => void;
  className?: string;
  "data-testid"?: string;
}

function spanColor(kind: TraceStepKind, status: TraceStepStatus): string {
  if (status === "danger") return "var(--er-danger)";
  if (status === "blocked") return "var(--er-warn-mark)";
  switch (kind) {
    case "LLM":
      return "var(--er-accent)";
    case "TOOL":
      return "var(--er-branch)";
    case "RETRIEVAL":
      return "var(--er-ok)";
    case "ACTION":
      return "var(--er-sandbox)";
    case "GUARDRAIL":
      return "var(--er-warn-mark)";
    case "CHECKPOINT":
    default:
      return "var(--er-text-2)";
  }
}

export function TraceWaterfall({
  spans,
  selectedId,
  onSelectSpan,
  className = "",
  "data-testid": testId,
}: TraceWaterfallProps) {
  const rowRefs = useRef<Array<HTMLButtonElement | null>>([]);
  const totalMs = Math.max(
    1,
    ...spans.map((s) => s.offsetMs + Math.max(1, s.durationMs)),
  );

  const handleKeyDown = (index: number, e: React.KeyboardEvent<HTMLButtonElement>) => {
    if (e.key === "ArrowDown" && index < spans.length - 1) {
      e.preventDefault();
      rowRefs.current[index + 1]?.focus();
    } else if (e.key === "ArrowUp" && index > 0) {
      e.preventDefault();
      rowRefs.current[index - 1]?.focus();
    }
  };

  return (
    <div
      data-testid={testId}
      className={`rounded-[4px] border overflow-hidden divide-y ${className}`}
      style={{ borderColor: "var(--er-line)", background: "var(--er-canvas)" }}
      role="list"
      aria-label="Execution trace waterfall"
    >
      {spans.length === 0 ? (
        <div className="py-8 text-center text-[13px]" style={{ color: "var(--er-text-2)" }}>
          暂无执行追踪步骤
        </div>
      ) : (
        spans.map((span, idx) => {
          const leftPct = Math.min(96, Math.max(0, (span.offsetMs / totalMs) * 100));
          const widthPct = Math.max(2, Math.min(100 - leftPct, (span.durationMs / totalMs) * 100));
          const active = selectedId === span.id;
          return (
            <button
              key={span.id}
              ref={(el) => {
                rowRefs.current[idx] = el;
              }}
              type="button"
              role="listitem"
              onClick={() => onSelectSpan?.(span)}
              onKeyDown={(e) => handleKeyDown(idx, e)}
              data-testid={`trace-span-${span.id}`}
              className="w-full h-8 px-3 border-0 flex items-center gap-3 text-left cursor-pointer outline-none hover:bg-[var(--er-subtle)]"
              style={{
                background: active ? "var(--er-accent-bg)" : "transparent",
                color: "var(--er-text)",
              }}
            >
              <span className="w-[82px] text-[11px] er-mono shrink-0" style={{ color: "var(--er-text-2)" }}>
                {span.kind}
              </span>
              <span className="w-[180px] text-[12px] font-medium truncate shrink-0">
                {span.label}
              </span>
              <div
                className="flex-1 h-3 rounded-[2px] relative overflow-hidden"
                style={{ background: "var(--er-inset)" }}
                aria-hidden="true"
              >
                <div
                  className="absolute top-0 bottom-0 rounded-[2px]"
                  style={{
                    left: `${leftPct}%`,
                    width: `${widthPct}%`,
                    background: spanColor(span.kind, span.status),
                  }}
                />
              </div>
              <span className="w-[72px] text-[11px] er-num shrink-0" style={{ color: "var(--er-text-2)" }}>
                {span.durationMs} ms
              </span>
            </button>
          );
        })
      )}
    </div>
  );
}
