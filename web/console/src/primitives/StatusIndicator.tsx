import { AlertCircle, AlertTriangle, CheckCircle2, Circle, Loader2 } from "lucide-react";

export type StatusTone = "danger" | "warn" | "ok" | "neutral" | "running";

export interface StatusIndicatorProps {
  tone: StatusTone;
  label: string;
  showIcon?: boolean;
  className?: string;
  "data-testid"?: string;
}

function tonePalette(tone: StatusTone): { dot: string; text: string; bg: string } {
  switch (tone) {
    case "danger":
      return { dot: "var(--er-danger)", text: "var(--er-danger)", bg: "var(--er-danger-bg)" };
    case "warn":
      return { dot: "var(--er-warn-mark)", text: "var(--er-warn)", bg: "var(--er-warn-bg)" };
    case "ok":
      return { dot: "var(--er-ok)", text: "var(--er-ok)", bg: "var(--er-ok-bg)" };
    case "running":
      return { dot: "var(--er-accent)", text: "var(--er-accent)", bg: "var(--er-accent-bg)" };
    case "neutral":
    default:
      return { dot: "var(--er-control)", text: "var(--er-text-2)", bg: "var(--er-subtle)" };
  }
}

export function StatusIndicator({ tone, label, showIcon = false, className = "", "data-testid": testId }: StatusIndicatorProps) {
  const palette = tonePalette(tone);
  return (
    <span
      data-testid={testId}
      className={`inline-flex items-center gap-1.5 text-[12px] font-medium whitespace-nowrap ${className}`}
      style={{ color: palette.text }}
    >
      {showIcon ? (
        tone === "danger" ? (
          <AlertCircle size={13} aria-hidden="true" />
        ) : tone === "warn" ? (
          <AlertTriangle size={13} aria-hidden="true" />
        ) : tone === "ok" ? (
          <CheckCircle2 size={13} aria-hidden="true" />
        ) : tone === "running" ? (
          <Loader2 size={13} className="animate-spin" aria-hidden="true" />
        ) : (
          <Circle size={10} aria-hidden="true" />
        )
      ) : (
        <span
          className="inline-block h-[7px] w-[7px] rounded-full shrink-0"
          style={{ background: palette.dot }}
          aria-hidden="true"
        />
      )}
      <span>{label}</span>
    </span>
  );
}
