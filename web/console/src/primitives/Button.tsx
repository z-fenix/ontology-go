import type { ReactNode } from "react";
import { Button as AriaButton, type ButtonProps as AriaButtonProps } from "react-aria-components";
import { Loader2 } from "lucide-react";

export type ModernButtonVariant = "primary" | "secondary" | "ghost" | "danger";
export type ModernButtonSize = "md" | "sm";

export interface ModernButtonProps extends Omit<AriaButtonProps, "children" | "className" | "style"> {
  variant?: ModernButtonVariant;
  size?: ModernButtonSize;
  loading?: boolean;
  icon?: ReactNode;
  children?: ReactNode;
  className?: string;
  title?: string;
  "data-testid"?: string;
}

function variantStyles(variant: ModernButtonVariant, disabled: boolean): React.CSSProperties {
  if (disabled) {
    return {
      background: "var(--er-inset)",
      color: "var(--er-text-3)",
      borderColor: "var(--er-line)",
      cursor: "not-allowed",
    };
  }
  switch (variant) {
    case "primary":
      return {
        background: "var(--er-accent)",
        color: "var(--er-on-accent)",
        borderColor: "var(--er-accent)",
      };
    case "danger":
      return {
        background: "var(--er-danger)",
        color: "#ffffff",
        borderColor: "var(--er-danger)",
      };
    case "ghost":
      return {
        background: "transparent",
        color: "var(--er-text-2)",
        borderColor: "transparent",
      };
    case "secondary":
    default:
      return {
        background: "var(--er-canvas)",
        color: "var(--er-text)",
        borderColor: "var(--er-control)",
      };
  }
}

export function ModernButton({
  variant = "secondary",
  size = "md",
  loading = false,
  icon,
  children,
  className = "",
  isDisabled,
  title,
  "data-testid": testId,
  ...rest
}: ModernButtonProps) {
  const disabled = Boolean(isDisabled || loading);
  const heightClass = size === "sm" ? "h-7 px-2.5 text-[12px]" : "h-8 px-3 text-[13px]";

  return (
    <AriaButton
      {...rest}
      isDisabled={disabled}
      data-testid={testId}
      className={`inline-flex items-center justify-center gap-1.5 rounded-[4px] border font-medium whitespace-nowrap select-none cursor-pointer transition-opacity ${heightClass} ${className}`}
      style={{
        ...variantStyles(variant, disabled),
        transitionDuration: "var(--er-duration-fast, 120ms)",
      }}
    >
      {loading ? (
        <Loader2 size={14} className="animate-spin shrink-0" aria-hidden="true" />
      ) : icon ? (
        <span className="inline-flex items-center shrink-0" aria-hidden="true">
          {icon}
        </span>
      ) : null}
      {children != null && <span title={title}>{children}</span>}
    </AriaButton>
  );
}
