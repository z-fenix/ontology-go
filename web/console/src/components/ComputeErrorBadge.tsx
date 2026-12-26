import { AlertTriangle } from "lucide-react";
import { useTranslation } from "react-i18next";
import { Badge } from "../design-system";

export interface ComputeErrorBadgeProps {
  property: string;
  code: string;
  compact?: boolean;
}

/**
 * Explicit non-silent warning indicator rendered when a page-vectorized function-derived
 * property failed or timed out during read-time evaluation (`ObjectView.__computeErrors`).
 */
export function ComputeErrorBadge({ property, code, compact = false }: ComputeErrorBadgeProps) {
  const { t } = useTranslation();
  const tooltip = t("explorer.computeUnavailableTooltip", { code });
  return (
    <span
      className="inline-flex items-center"
      title={tooltip}
      data-testid={`compute-error-badge-${property}`}
      data-compute-error-code={code}
    >
      <Badge tone="amber">
        <AlertTriangle size={compact ? 10 : 11} />
        <span>{t("explorer.computeUnavailableBadge")}</span>
      </Badge>
    </span>
  );
}
