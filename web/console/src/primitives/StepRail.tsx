import { useRef } from "react";
import { Check, Loader2, Minus, X } from "lucide-react";

export type StepRailStatus = "waiting" | "running" | "ok" | "danger" | "skipped";

export interface StepRailItem {
  id: string;
  label: string;
  detail?: string;
  status: StepRailStatus;
  durationText?: string;
}

export interface StepRailProps {
  items: StepRailItem[];
  orientation?: "horizontal" | "vertical";
  selectedId?: string;
  onSelect?: (item: StepRailItem) => void;
  className?: string;
  "data-testid"?: string;
}

function stepDotStyle(status: StepRailStatus): { bg: string; border: string; text: string } {
  switch (status) {
    case "ok":
      return { bg: "var(--er-ok)", border: "var(--er-ok)", text: "#ffffff" };
    case "danger":
      return { bg: "var(--er-danger)", border: "var(--er-danger)", text: "#ffffff" };
    case "running":
      return { bg: "var(--er-accent)", border: "var(--er-accent)", text: "var(--er-on-accent)" };
    case "skipped":
      return { bg: "var(--er-inset)", border: "var(--er-control)", text: "var(--er-text-3)" };
    case "waiting":
    default:
      return { bg: "var(--er-canvas)", border: "var(--er-control)", text: "var(--er-text-3)" };
  }
}

export function StepRail({
  items,
  orientation = "horizontal",
  selectedId,
  onSelect,
  className = "",
  "data-testid": testId,
}: StepRailProps) {
  const btnRefs = useRef<Array<HTMLButtonElement | null>>([]);

  const handleKeyDown = (index: number, e: React.KeyboardEvent<HTMLButtonElement>) => {
    const prevKey = orientation === "horizontal" ? "ArrowLeft" : "ArrowUp";
    const nextKey = orientation === "horizontal" ? "ArrowRight" : "ArrowDown";
    if (e.key === nextKey && index < items.length - 1) {
      e.preventDefault();
      btnRefs.current[index + 1]?.focus();
    } else if (e.key === prevKey && index > 0) {
      e.preventDefault();
      btnRefs.current[index - 1]?.focus();
    }
  };

  if (orientation === "vertical") {
    return (
      <ol
        data-testid={testId}
        className={`m-0 p-0 list-none flex flex-col ${className}`}
        aria-label="Execution steps"
      >
        {items.map((item, idx) => {
          const dot = stepDotStyle(item.status);
          const active = selectedId === item.id;
          return (
            <li key={item.id} className="relative flex items-start gap-3">
              <div className="flex flex-col items-center pt-1.5 shrink-0">
                <span
                  className="h-[10px] w-[10px] rounded-full border inline-flex items-center justify-center"
                  style={{ background: dot.bg, borderColor: dot.border, color: dot.text }}
                  aria-hidden="true"
                >
                  {item.status === "running" && <Loader2 size={8} className="animate-spin" />}
                </span>
                {idx < items.length - 1 && (
                  <span className="w-[1px] flex-1 min-h-[24px] my-1" style={{ background: "var(--er-line)" }} />
                )}
              </div>
              <button
                ref={(el) => {
                  btnRefs.current[idx] = el;
                }}
                type="button"
                onClick={() => onSelect?.(item)}
                onKeyDown={(e) => handleKeyDown(idx, e)}
                className="flex-1 min-w-0 text-left px-2.5 py-1.5 rounded-[4px] border-0 cursor-pointer mb-1"
                style={{
                  background: active ? "var(--er-accent-bg)" : "transparent",
                  color: "var(--er-text)",
                }}
              >
                <div className="flex items-center justify-between gap-2 text-[13px] font-medium">
                  <span className="truncate">{item.label}</span>
                  {item.durationText && (
                    <span className="text-[11px] er-mono shrink-0" style={{ color: "var(--er-text-3)" }}>
                      {item.durationText}
                    </span>
                  )}
                </div>
                {item.detail && (
                  <div className="text-[12px] truncate" style={{ color: "var(--er-text-2)" }}>
                    {item.detail}
                  </div>
                )}
              </button>
            </li>
          );
        })}
      </ol>
    );
  }

  return (
    <ol
      data-testid={testId}
      className={`m-0 p-0 list-none flex items-center overflow-x-auto gap-0 ${className}`}
      aria-label="Execution steps"
    >
      {items.map((item, idx) => {
        const dot = stepDotStyle(item.status);
        const active = selectedId === item.id;
        return (
          <li key={item.id} className="flex items-center shrink-0">
            {idx > 0 && <span className="w-6 h-[1px] shrink-0" style={{ background: "var(--er-line)" }} />}
            <button
              ref={(el) => {
                btnRefs.current[idx] = el;
              }}
              type="button"
              onClick={() => onSelect?.(item)}
              onKeyDown={(e) => handleKeyDown(idx, e)}
              className="px-2.5 py-1.5 rounded-[4px] border inline-flex items-center gap-2 cursor-pointer text-left"
              style={{
                background: active ? "var(--er-accent-bg)" : "var(--er-canvas)",
                borderColor: active ? "var(--er-accent)" : "var(--er-line)",
                color: "var(--er-text)",
              }}
            >
              <span
                className="h-[10px] w-[10px] rounded-full border inline-flex items-center justify-center shrink-0"
                style={{ background: dot.bg, borderColor: dot.border, color: dot.text }}
                aria-hidden="true"
              >
                {item.status === "ok" ? (
                  <Check size={7} strokeWidth={3} />
                ) : item.status === "danger" ? (
                  <X size={7} strokeWidth={3} />
                ) : item.status === "skipped" ? (
                  <Minus size={7} strokeWidth={3} />
                ) : null}
              </span>
              <span className="text-[12px] font-medium whitespace-nowrap">{item.label}</span>
              {item.durationText && (
                <span className="text-[11px] er-mono" style={{ color: "var(--er-text-3)" }}>
                  {item.durationText}
                </span>
              )}
            </button>
          </li>
        );
      })}
    </ol>
  );
}
