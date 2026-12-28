import type { ReactNode } from "react";
import { Box, EyeOff, Lock } from "lucide-react";

export interface ObjectIdentityProps {
  id: string;
  title?: string;
  typeLabel?: string;
  icon?: ReactNode;
  layout?: "inline" | "stacked";
  state?: "default" | "masked" | "unauthorized";
  onOpen?: () => void;
  className?: string;
  "data-testid"?: string;
}

export function ObjectIdentity({
  id,
  title,
  typeLabel,
  icon,
  layout = "inline",
  state = "default",
  onOpen,
  className = "",
  "data-testid": testId,
}: ObjectIdentityProps) {
  if (state === "unauthorized") {
    return (
      <span
        data-testid={testId}
        className={`inline-flex items-center gap-1.5 text-[12px] ${className}`}
        style={{ color: "var(--er-text-3)" }}
      >
        <Lock size={14} className="shrink-0" aria-hidden="true" />
        <span className="er-mono">{id}</span>
        <span>无权查看</span>
      </span>
    );
  }

  const displayIcon =
    state === "masked" ? (
      <EyeOff size={15} className="shrink-0" style={{ color: "var(--er-text-3)" }} aria-hidden="true" />
    ) : (
      <span className="inline-flex items-center shrink-0" style={{ color: "var(--er-text-2)" }} aria-hidden="true">
        {icon ?? <Box size={16} />}
      </span>
    );

  const idNode = onOpen ? (
    <button
      type="button"
      onClick={onOpen}
      className="er-mono text-[12px] font-medium border-0 bg-transparent p-0 cursor-pointer hover:underline text-left shrink-0"
      style={{ color: "var(--er-accent)" }}
    >
      {id}
    </button>
  ) : (
    <span className="er-mono text-[12px] font-medium shrink-0" style={{ color: "var(--er-accent)" }}>
      {id}
    </span>
  );

  if (layout === "stacked") {
    return (
      <div data-testid={testId} className={`flex items-start gap-2 min-w-0 ${className}`}>
        <div className="mt-0.5">{displayIcon}</div>
        <div className="min-w-0 flex-1">
          <div className="flex items-center gap-1.5 min-w-0">
            {idNode}
            {typeLabel && (
              <span className="text-[11px] truncate" style={{ color: "var(--er-text-3)" }}>
                {typeLabel}
              </span>
            )}
          </div>
          {title && (
            <div className="text-[13px] truncate" style={{ color: state === "masked" ? "var(--er-text-3)" : "var(--er-text)" }}>
              {state === "masked" ? `${title}（已脱敏）` : title}
            </div>
          )}
        </div>
      </div>
    );
  }

  return (
    <span data-testid={testId} className={`inline-flex items-center gap-1.5 min-w-0 ${className}`}>
      {displayIcon}
      {idNode}
      {title && (
        <span className="text-[13px] truncate" style={{ color: state === "masked" ? "var(--er-text-3)" : "var(--er-text)" }}>
          {state === "masked" ? `${title}（已脱敏）` : title}
        </span>
      )}
    </span>
  );
}
