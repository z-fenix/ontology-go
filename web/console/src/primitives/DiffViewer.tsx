import { useMemo, useRef, useState } from "react";
import { AlertTriangle } from "lucide-react";
import { ViewSwitch } from "./NavigationControls";

export type DiffLineKind = "context" | "added" | "removed" | "modified" | "breaking";

export interface DiffLineItem {
  id: string;
  kind: DiffLineKind;
  path?: string;
  leftLine?: number;
  rightLine?: number;
  before?: string;
  after?: string;
  breakingReason?: string;
}

export interface DiffViewerProps {
  lines: DiffLineItem[];
  defaultMode?: "split" | "unified";
  title?: string;
  emptyLabel?: string;
  className?: string;
  "data-testid"?: string;
}

function linePalette(kind: DiffLineKind): { bg: string; color: string; prefix: string } {
  switch (kind) {
    case "added":
      return { bg: "var(--er-ok-bg)", color: "var(--er-ok)", prefix: "+" };
    case "removed":
      return { bg: "var(--er-danger-bg)", color: "var(--er-danger)", prefix: "-" };
    case "breaking":
      return { bg: "var(--er-danger-bg)", color: "var(--er-danger)", prefix: "!" };
    case "modified":
      return { bg: "var(--er-warn-bg)", color: "var(--er-warn)", prefix: "~" };
    case "context":
    default:
      return { bg: "transparent", color: "var(--er-text-2)", prefix: " " };
  }
}

export function DiffViewer({
  lines,
  defaultMode = "split",
  title,
  emptyLabel = "没有差异",
  className = "",
  "data-testid": testId,
}: DiffViewerProps) {
  const [mode, setMode] = useState<"split" | "unified">(defaultMode);
  const [activeChangeIdx, setActiveChangeIdx] = useState<number>(0);
  const rowRefs = useRef<Record<string, HTMLDivElement | null>>({});

  const changeIndices = useMemo(
    () => lines.map((l, idx) => (l.kind !== "context" ? idx : -1)).filter((idx) => idx >= 0),
    [lines],
  );

  const jumpToChange = (nextPos: number) => {
    if (changeIndices.length === 0) return;
    const clamped = Math.max(0, Math.min(changeIndices.length - 1, nextPos));
    setActiveChangeIdx(clamped);
    const targetLine = lines[changeIndices[clamped]];
    if (targetLine) {
      rowRefs.current[targetLine.id]?.focus();
    }
  };

  const handleKeyDown = (e: React.KeyboardEvent<HTMLDivElement>) => {
    if (e.key === "ArrowDown") {
      e.preventDefault();
      jumpToChange(activeChangeIdx + 1);
    } else if (e.key === "ArrowUp") {
      e.preventDefault();
      jumpToChange(activeChangeIdx - 1);
    }
  };

  return (
    <div
      data-testid={testId}
      className={`rounded-[4px] border overflow-hidden flex flex-col ${className}`}
      style={{ borderColor: "var(--er-line)", background: "var(--er-canvas)" }}
      onKeyDown={handleKeyDown}
    >
      <div
        className="px-3 h-10 border-b flex items-center justify-between gap-3 shrink-0"
        style={{ background: "var(--er-subtle)", borderColor: "var(--er-line)" }}
      >
        <div className="flex items-center gap-2 min-w-0">
          {title && <span className="text-[13px] font-semibold truncate">{title}</span>}
          <span className="text-[12px] er-mono" style={{ color: "var(--er-text-3)" }}>
            {changeIndices.length} changes
          </span>
        </div>
        <ViewSwitch
          aria-label="Diff layout mode"
          value={mode}
          onChange={(v) => setMode(v as "split" | "unified")}
          options={[
            { value: "split", label: "并排" },
            { value: "unified", label: "合并" },
          ]}
        />
      </div>

      {lines.length === 0 ? (
        <div className="py-8 text-center text-[13px]" style={{ color: "var(--er-text-2)" }}>
          {emptyLabel}
        </div>
      ) : (
        <div className="overflow-auto divide-y" style={{ borderColor: "var(--er-line)" }}>
          {lines.map((line) => {
            const palette = linePalette(line.kind);
            const isChange = line.kind !== "context";
            return (
              <div
                key={line.id}
                ref={(el) => {
                  rowRefs.current[line.id] = el;
                }}
                tabIndex={isChange ? 0 : undefined}
                data-diff-kind={line.kind}
                className="er-mono text-[12px] leading-[22px] min-h-[22px] outline-none"
                style={{ background: palette.bg, color: palette.color }}
              >
                {mode === "split" ? (
                  <div className="grid grid-cols-2 divide-x" style={{ borderColor: "var(--er-line)" }}>
                    <div className="px-2.5 flex items-start gap-2 min-w-0">
                      <span className="w-7 shrink-0 text-right opacity-60">{line.leftLine ?? ""}</span>
                      <span className="truncate flex-1">{line.before ?? ""}</span>
                    </div>
                    <div className="px-2.5 flex items-start gap-2 min-w-0">
                      <span className="w-7 shrink-0 text-right opacity-60">{line.rightLine ?? ""}</span>
                      <span className="truncate flex-1">
                        {line.kind === "breaking" && (
                          <AlertTriangle size={12} className="inline mr-1 align-middle" aria-hidden="true" />
                        )}
                        {line.after ?? ""}
                        {line.breakingReason ? ` (${line.breakingReason})` : ""}
                      </span>
                    </div>
                  </div>
                ) : (
                  <div className="px-2.5 flex items-start gap-2 min-w-0">
                    <span className="w-4 shrink-0 font-semibold">{palette.prefix}</span>
                    {line.path && <span className="opacity-75 shrink-0">{line.path}:</span>}
                    <span className="truncate flex-1">
                      {line.kind === "removed"
                        ? line.before
                        : line.kind === "added"
                          ? line.after
                          : `${line.before ?? ""} → ${line.after ?? ""}`}
                      {line.breakingReason ? ` · ${line.breakingReason}` : ""}
                    </span>
                  </div>
                )}
              </div>
            );
          })}
        </div>
      )}
    </div>
  );
}
