import { Clock } from "lucide-react";
import { ModernButton } from "./Button";

export interface TemporalHistoryBannerProps {
  timestampIso: string;
  timezoneLabel?: string;
  readOnlyHint?: string;
  returnLabel?: string;
  onReturnToCurrent: () => void;
  "data-testid"?: string;
}

export function TemporalHistoryBanner({
  timestampIso,
  timezoneLabel,
  readOnlyHint = "历史时间点整页只读，写入类操作已停用。",
  returnLabel = "回到当前",
  onReturnToCurrent,
  "data-testid": testId = "temporal-history-banner",
}: TemporalHistoryBannerProps) {
  const tz = timezoneLabel || Intl.DateTimeFormat().resolvedOptions().timeZone || "UTC";
  const formatted = Number.isNaN(Date.parse(timestampIso))
    ? timestampIso
    : new Date(timestampIso).toLocaleString();

  return (
    <div
      role="status"
      data-testid={testId}
      className="h-10 px-4 border-b flex items-center justify-between gap-3 shrink-0 text-[12px]"
      style={{
        background: "var(--er-warn-bg)",
        borderColor: "var(--er-warn-mark)",
        color: "var(--er-warn)",
      }}
    >
      <div className="flex items-center gap-2 min-w-0">
        <Clock size={14} className="shrink-0" aria-hidden="true" />
        <span className="font-semibold er-mono shrink-0">
          {formatted} ({tz})
        </span>
        <span className="truncate">{readOnlyHint}</span>
      </div>
      <ModernButton
        size="sm"
        variant="secondary"
        onPress={onReturnToCurrent}
        data-testid="temporal-return-current-btn"
      >
        {returnLabel}
      </ModernButton>
    </div>
  );
}
