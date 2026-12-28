import { AlertCircle, AlertTriangle, CheckCircle2, Info, Loader2, X } from "lucide-react";
import {
  Dialog as AriaDialog,
  Heading as AriaHeading,
  Modal as AriaModal,
  ModalOverlay as AriaModalOverlay,
} from "react-aria-components";
import {
  createContext,
  useCallback,
  useContext,
  useEffect,
  useMemo,
  useState,
  type ButtonHTMLAttributes,
  type CSSProperties,
  type InputHTMLAttributes,
  type ReactNode,
  type SelectHTMLAttributes,
  type TextareaHTMLAttributes,
} from "react";

// ============================================================================
// Edition Context (Legacy Slate & Cobalt vs Modern Environment-Rail)
// ============================================================================

export type DesignEdition = "legacy" | "modern";

const ConsoleEditionContext = createContext<DesignEdition>("legacy");

export function ConsoleEditionProvider({
  edition,
  children,
}: {
  edition: DesignEdition;
  children: ReactNode;
}) {
  return <ConsoleEditionContext.Provider value={edition}>{children}</ConsoleEditionContext.Provider>;
}

export function useConsoleEdition(): DesignEdition {
  return useContext(ConsoleEditionContext);
}

// ============================================================================
// Theme Context (Light default + Dark mode persisted in localStorage)
// ============================================================================

export type ThemeMode = "light" | "dark";

interface ThemeContextValue {
  theme: ThemeMode;
  setTheme: (t: ThemeMode) => void;
  toggleTheme: () => void;
}

const ThemeContext = createContext<ThemeContextValue>({
  theme: "light",
  setTheme: () => {},
  toggleTheme: () => {},
});

const THEME_STORAGE_KEY = "onto_console_theme";

export function ThemeProvider({ children }: { children: ReactNode }) {
  const [theme, setThemeState] = useState<ThemeMode>(() => {
    try {
      const saved = localStorage.getItem(THEME_STORAGE_KEY);
      return saved === "dark" ? "dark" : "light";
    } catch {
      return "light";
    }
  });

  useEffect(() => {
    document.documentElement.setAttribute("data-theme", theme);
    try {
      localStorage.setItem(THEME_STORAGE_KEY, theme);
    } catch {
      // ignore storage quota errors
    }
  }, [theme]);

  const setTheme = useCallback((t: ThemeMode) => setThemeState(t), []);
  const toggleTheme = useCallback(() => setThemeState((cur) => (cur === "dark" ? "light" : "dark")), []);

  const val = useMemo(() => ({ theme, setTheme, toggleTheme }), [theme, setTheme, toggleTheme]);
  return <ThemeContext.Provider value={val}>{children}</ThemeContext.Provider>;
}

export function useTheme() {
  return useContext(ThemeContext);
}

// ============================================================================
// Toast Notifications
// ============================================================================

export type ToastTone = "info" | "success" | "warning" | "danger";

interface ToastItem {
  id: number;
  tone: ToastTone;
  title: string;
  detail?: string;
}

interface ToastContextValue {
  toast: (title: string, opts?: { tone?: ToastTone; detail?: string }) => void;
}

const ToastContext = createContext<ToastContextValue>({ toast: () => {} });

export function ToastProvider({ children }: { children: ReactNode }) {
  const edition = useConsoleEdition();
  const [items, setItems] = useState<ToastItem[]>([]);

  const toast = useCallback(
    (title: string, opts?: { tone?: ToastTone; detail?: string }) => {
      const tone = opts?.tone ?? "info";
      const id = Date.now() + Math.random();
      setItems((prev) => [...prev.slice(-3), { id, tone, title, detail: opts?.detail }]);
      const autoClose = edition === "modern" ? tone === "success" || tone === "info" : true;
      if (autoClose) {
        window.setTimeout(() => {
          setItems((prev) => prev.filter((item) => item.id !== id));
        }, edition === "modern" ? 5000 : 4000);
      }
    },
    [edition],
  );

  useEffect(() => {
    if (edition !== "modern" || items.length === 0) return;
    const onKey = (e: KeyboardEvent) => {
      if (e.key === "Escape") setItems((prev) => prev.slice(0, -1));
    };
    window.addEventListener("keydown", onKey);
    return () => window.removeEventListener("keydown", onKey);
  }, [edition, items.length]);

  return (
    <ToastContext.Provider value={{ toast }}>
      {children}
      <div className="fixed bottom-4 right-5 z-[90] flex flex-col gap-2 max-w-sm pointer-events-none">
        {items.map((item) => {
          const toneStyle: Record<ToastTone, { border: string; icon: ReactNode }> = {
            info: { border: "var(--accent-border)", icon: <Info size={15} style={{ color: "var(--accent)" }} /> },
            success: { border: "var(--success-border)", icon: <CheckCircle2 size={15} style={{ color: "var(--success)" }} /> },
            warning: { border: "var(--warning-border)", icon: <AlertTriangle size={15} style={{ color: "var(--warning)" }} /> },
            danger: { border: "var(--danger-border)", icon: <AlertCircle size={15} style={{ color: "var(--danger)" }} /> },
          };
          const meta = toneStyle[item.tone];
          return (
            <div
              key={item.id}
              className="pointer-events-auto flex items-start gap-2.5 rounded-lg px-3.5 py-2.5 text-xs"
              style={{
                background: "var(--bg-surface)",
                border: `1px solid ${meta.border}`,
                boxShadow: "var(--shadow-md)",
                color: "var(--text-primary)",
              }}
            >
              <span className="mt-0.5 shrink-0">{meta.icon}</span>
              <div className="min-w-0 flex-1">
                <div className="font-semibold leading-snug">{item.title}</div>
                {item.detail && (
                  <div className="mt-0.5 break-words" style={{ color: "var(--text-muted)" }}>
                    {item.detail}
                  </div>
                )}
              </div>
              <button
                type="button"
                onClick={() => setItems((prev) => prev.filter((x) => x.id !== item.id))}
                className="shrink-0 opacity-60 hover:opacity-100 cursor-pointer"
                style={{ color: "var(--text-muted)" }}
              >
                <X size={13} />
              </button>
            </div>
          );
        })}
      </div>
    </ToastContext.Provider>
  );
}

export function useToast() {
  return useContext(ToastContext);
}

// ============================================================================
// Card & KPI Card
// ============================================================================

export function Card({
  children,
  className = "",
  style,
  "data-testid": testId,
}: {
  children: ReactNode;
  className?: string;
  style?: CSSProperties;
  "data-testid"?: string;
}) {
  const edition = useConsoleEdition();
  if (edition === "modern") {
    return (
      <div
        data-testid={testId}
        className={`rounded-[4px] shrink-0 ${className}`}
        style={{
          background: "var(--er-canvas)",
          border: "1px solid var(--er-line)",
          ...style,
        }}
      >
        {children}
      </div>
    );
  }
  return (
    <div
      data-testid={testId}
      className={`rounded-[10px] shrink-0 ${className}`}
      style={{
        background: "var(--bg-surface)",
        border: "1px solid var(--border-subtle)",
        boxShadow: "var(--shadow-xs)",
        ...style,
      }}
    >
      {children}
    </div>
  );
}

export function CardHeader({
  title,
  subtitle,
  action,
  className = "",
}: {
  title: ReactNode;
  subtitle?: ReactNode;
  action?: ReactNode;
  className?: string;
}) {
  return (
    <div
      className={`flex flex-wrap items-center justify-between gap-2.5 px-4 py-3 ${className}`}
      style={{ borderBottom: "1px solid var(--border-subtle)" }}
    >
      <div className="min-w-0 flex-1 basis-[220px]">
        <div className="flex items-center gap-2 text-[13.5px] font-semibold" style={{ color: "var(--text-primary)" }}>
          {title}
        </div>
        {subtitle && (
          <div className="mt-0.5 text-[11.5px]" style={{ color: "var(--text-muted)" }}>
            {subtitle}
          </div>
        )}
      </div>
      {action && <div className="flex flex-wrap items-center gap-1.5 max-w-full">{action}</div>}
    </div>
  );
}

export function CardBody({
  children,
  className = "",
  style,
}: {
  children: ReactNode;
  className?: string;
  style?: CSSProperties;
}) {
  return (
    <div className={`p-4 ${className}`} style={style}>
      {children}
    </div>
  );
}

export function KpiCard({
  label,
  value,
  badge,
  meta,
  rightSlot,
  valueColor,
}: {
  label: string;
  value: ReactNode;
  badge?: ReactNode;
  meta?: ReactNode;
  rightSlot?: ReactNode;
  valueColor?: string;
}) {
  return (
    <Card className="p-4 flex flex-col gap-2.5">
      <div className="flex items-center justify-between gap-2 text-[12px] font-medium" style={{ color: "var(--text-muted)" }}>
        <span>{label}</span>
        {badge}
      </div>
      <div className="flex items-end justify-between gap-2">
        <div
          className="text-[24px] font-bold leading-none tracking-tight tabular-nums"
          style={{ color: valueColor || "var(--text-primary)" }}
        >
          {value}
        </div>
        {rightSlot}
      </div>
      {meta && (
        <div className="text-[11.5px] flex items-center gap-1.5 flex-wrap" style={{ color: "var(--text-muted)" }}>
          {meta}
        </div>
      )}
    </Card>
  );
}

// ============================================================================
// Button
// ============================================================================

export type ButtonVariant = "default" | "primary" | "success" | "warning" | "danger" | "ghost";
export type ButtonSize = "xs" | "sm" | "md";

export interface ButtonProps extends ButtonHTMLAttributes<HTMLButtonElement> {
  variant?: ButtonVariant;
  size?: ButtonSize;
  loading?: boolean;
  icon?: ReactNode;
}

export function Button({
  variant = "default",
  size = "md",
  loading = false,
  icon,
  children,
  className = "",
  disabled,
  style,
  type = "button",
  ...rest
}: ButtonProps) {
  const edition = useConsoleEdition();
  const sizeCls: Record<ButtonSize, string> =
    edition === "modern"
      ? {
          xs: "h-7 px-2 text-[12px] gap-1 rounded-[4px]",
          sm: "h-7 px-2.5 text-[12px] gap-1.5 rounded-[4px]",
          md: "h-8 px-3 text-[13px] gap-1.5 rounded-[4px]",
        }
      : {
          xs: "h-6 px-2 text-[11.5px] gap-1 rounded-[6px]",
          sm: "h-7 px-2.5 text-[12px] gap-1.5 rounded-[7px]",
          md: "h-8 px-3 text-[12.5px] gap-1.5 rounded-[8px]",
        };

  const variantStyle: Record<ButtonVariant, CSSProperties> = {
    default: {
      background: "var(--bg-surface)",
      borderColor: "var(--border-subtle)",
      color: "var(--text-primary)",
    },
    primary: {
      background: "var(--accent)",
      borderColor: "var(--accent)",
      color: "#ffffff",
      fontWeight: 600,
    },
    success: {
      background: "var(--success)",
      borderColor: "var(--success)",
      color: "#ffffff",
      fontWeight: 600,
    },
    warning: {
      background: "var(--warning-soft)",
      borderColor: "var(--warning-border)",
      color: "var(--warning-text)",
      fontWeight: 600,
    },
    danger: {
      background: "var(--danger-soft)",
      borderColor: "var(--danger-border)",
      color: "var(--danger-text)",
      fontWeight: 600,
    },
    ghost: {
      background: "transparent",
      borderColor: "transparent",
      color: "var(--text-secondary)",
    },
  };

  const isDisabled = disabled || loading;

  return (
    <button
      type={type}
      disabled={isDisabled}
      className={`inline-flex items-center justify-center whitespace-nowrap border font-medium transition-opacity cursor-pointer disabled:opacity-50 disabled:cursor-not-allowed hover:opacity-90 ${sizeCls[size]} ${className}`}
      style={{ ...variantStyle[variant], ...style }}
      {...rest}
    >
      {loading ? <Loader2 size={13} className="animate-spin shrink-0" /> : icon && <span className="shrink-0 flex">{icon}</span>}
      {children}
    </button>
  );
}

// ============================================================================
// Badge
// ============================================================================

export type BadgeTone = "neutral" | "blue" | "green" | "amber" | "red" | "ai";

export function Badge({
  children,
  tone = "neutral",
  mono = false,
  className = "",
  style,
  title,
  "data-testid": testId,
}: {
  children: ReactNode;
  tone?: BadgeTone;
  mono?: boolean;
  className?: string;
  style?: CSSProperties;
  title?: string;
  "data-testid"?: string;
}) {
  const toneStyles: Record<BadgeTone, CSSProperties> = {
    neutral: { background: "var(--bg-surface-muted)", color: "var(--text-secondary)", borderColor: "var(--border-subtle)" },
    blue: { background: "var(--accent-soft)", color: "var(--accent-text)", borderColor: "var(--accent-border)" },
    green: { background: "var(--success-soft)", color: "var(--success-text)", borderColor: "var(--success-border)" },
    amber: { background: "var(--warning-soft)", color: "var(--warning-text)", borderColor: "var(--warning-border)" },
    red: { background: "var(--danger-soft)", color: "var(--danger-text)", borderColor: "var(--danger-border)" },
    ai: { background: "var(--ai-soft)", color: "var(--ai-text)", borderColor: "var(--ai-border)" },
  };

  return (
    <span
      data-testid={testId}
      title={title}
      className={`inline-flex items-center gap-1 rounded-full border px-2 py-0.5 text-[11px] font-semibold leading-snug whitespace-nowrap ${
        mono ? "font-mono-num" : ""
      } ${className}`}
      style={{ ...toneStyles[tone], ...style }}
    >
      {children}
    </span>
  );
}

// ============================================================================
// Segmented Control
// ============================================================================

export function SegmentedControl<T extends string>({
  options,
  value,
  onChange,
  className = "",
}: {
  options: Array<{ value: T; label: ReactNode; icon?: ReactNode; testId?: string }>;
  value: T;
  onChange: (val: T) => void;
  className?: string;
}) {
  return (
    <div
      className={`inline-flex items-center gap-0.5 rounded-[8px] p-0.5 border ${className}`}
      style={{ background: "var(--bg-surface-subtle)", borderColor: "var(--border-subtle)" }}
    >
      {options.map((opt) => {
        const active = opt.value === value;
        return (
          <button
            key={opt.value}
            type="button"
            data-testid={opt.testId}
            onClick={() => onChange(opt.value)}
            className="inline-flex items-center gap-1.5 rounded-[6px] px-2.5 py-1 text-[12px] cursor-pointer transition-all whitespace-nowrap"
            style={
              active
                ? {
                    background: "var(--bg-surface)",
                    color: "var(--text-primary)",
                    fontWeight: 600,
                    boxShadow: "var(--shadow-xs)",
                  }
                : {
                    background: "transparent",
                    color: "var(--text-secondary)",
                    fontWeight: 500,
                  }
            }
          >
            {opt.icon}
            {opt.label}
          </button>
        );
      })}
    </div>
  );
}

// ============================================================================
// Form Inputs
// ============================================================================

export function FieldLabel({ children, required }: { children: ReactNode; required?: boolean }) {
  const edition = useConsoleEdition();
  return (
    <label className="block text-[12px] font-medium mb-1" style={{ color: "var(--text-secondary)" }}>
      {children}
      {required &&
        (edition === "modern" ? (
          <span className="ml-1.5 text-[11px] font-medium" style={{ color: "var(--er-danger, var(--danger))" }}>
            必填
          </span>
        ) : (
          <span className="ml-0.5" style={{ color: "var(--danger)" }}>
            *
          </span>
        ))}
    </label>
  );
}

export function Input({ className = "", style, ...rest }: InputHTMLAttributes<HTMLInputElement>) {
  const edition = useConsoleEdition();
  return (
    <input
      className={`h-8 min-w-0 max-w-full ${edition === "modern" ? "rounded-[4px] text-[13px]" : "rounded-[8px] text-[12.5px] focus:ring-2 focus:ring-blue-500/20"} border px-2.5 outline-none transition-colors ${className}`}
      style={{
        background: "var(--bg-surface)",
        borderColor: edition === "modern" ? "var(--er-control, var(--border-subtle))" : "var(--border-subtle)",
        color: "var(--text-primary)",
        ...style,
      }}
      {...rest}
    />
  );
}

export function Select({ className = "", style, children, ...rest }: SelectHTMLAttributes<HTMLSelectElement>) {
  const edition = useConsoleEdition();
  return (
    <select
      className={`h-8 min-w-0 max-w-full truncate whitespace-nowrap ${edition === "modern" ? "rounded-[4px] text-[13px]" : "rounded-[8px] text-[12.5px]"} border px-2.5 outline-none transition-colors cursor-pointer ${className}`}
      style={{
        background: "var(--bg-surface)",
        borderColor: edition === "modern" ? "var(--er-control, var(--border-subtle))" : "var(--border-subtle)",
        color: "var(--text-primary)",
        ...style,
      }}
      {...rest}
    >
      {children}
    </select>
  );
}

export function Textarea({ className = "", style, ...rest }: TextareaHTMLAttributes<HTMLTextAreaElement>) {
  const edition = useConsoleEdition();
  return (
    <textarea
      className={`${edition === "modern" ? "rounded-[4px] text-[13px]" : "rounded-[8px] text-[12.5px] focus:ring-2 focus:ring-blue-500/20"} border px-2.5 py-2 outline-none transition-colors ${className}`}
      style={{
        background: "var(--bg-surface)",
        borderColor: edition === "modern" ? "var(--er-control, var(--border-subtle))" : "var(--border-subtle)",
        color: "var(--text-primary)",
        ...style,
      }}
      {...rest}
    />
  );
}

export function Switch({
  checked,
  onChange,
  label,
}: {
  checked: boolean;
  onChange: (next: boolean) => void;
  label?: ReactNode;
}) {
  return (
    <label className="inline-flex items-center gap-2 cursor-pointer select-none whitespace-nowrap text-[12.5px]" style={{ color: "var(--text-primary)" }}>
      <button
        type="button"
        role="switch"
        aria-checked={checked}
        onClick={() => onChange(!checked)}
        className="relative inline-flex h-5 w-9 shrink-0 rounded-full border transition-colors cursor-pointer"
        style={{
          background: checked ? "var(--accent)" : "var(--bg-surface-subtle)",
          borderColor: checked ? "var(--accent)" : "var(--border-strong)",
        }}
      >
        <span
          className="inline-block h-4 w-4 rounded-full bg-white shadow transition-transform mt-[1px]"
          style={{ transform: checked ? "translateX(17px)" : "translateX(1px)" }}
        />
      </button>
      {label}
    </label>
  );
}

// ============================================================================
// Callout / Spinner / EmptyState
// ============================================================================

export function Callout({
  tone = "info",
  title,
  children,
  action,
  className = "",
}: {
  tone?: ToastTone;
  title?: ReactNode;
  children?: ReactNode;
  action?: ReactNode;
  className?: string;
}) {
  const styles: Record<ToastTone, { bg: string; border: string; text: string; icon: ReactNode }> = {
    info: { bg: "var(--accent-soft)", border: "var(--accent-border)", text: "var(--accent-text)", icon: <Info size={15} /> },
    success: { bg: "var(--success-soft)", border: "var(--success-border)", text: "var(--success-text)", icon: <CheckCircle2 size={15} /> },
    warning: { bg: "var(--warning-soft)", border: "var(--warning-border)", text: "var(--warning-text)", icon: <AlertTriangle size={15} /> },
    danger: { bg: "var(--danger-soft)", border: "var(--danger-border)", text: "var(--danger-text)", icon: <AlertCircle size={15} /> },
  };
  const s = styles[tone];
  return (
    <div
      className={`rounded-[10px] border px-3.5 py-3 flex items-start gap-2.5 text-[12.5px] ${className}`}
      style={{ background: s.bg, borderColor: s.border, color: "var(--text-primary)" }}
    >
      <span className="mt-0.5 shrink-0" style={{ color: s.text }}>
        {s.icon}
      </span>
      <div className="min-w-0 flex-1">
        {title && (
          <div className="font-semibold mb-0.5" style={{ color: s.text }}>
            {title}
          </div>
        )}
        {children && <div style={{ color: "var(--text-secondary)" }}>{children}</div>}
      </div>
      {action && <div className="shrink-0">{action}</div>}
    </div>
  );
}

export function Spinner({ label }: { label?: string }) {
  return (
    <div className="inline-flex items-center gap-2 text-[12.5px]" style={{ color: "var(--text-muted)" }}>
      <Loader2 size={16} className="animate-spin" style={{ color: "var(--accent)" }} />
      {label && <span>{label}</span>}
    </div>
  );
}

export function EmptyState({
  icon,
  title,
  description,
  action,
}: {
  icon?: ReactNode;
  title: string;
  description?: string;
  action?: ReactNode;
}) {
  return (
    <div className="flex flex-col items-center justify-center text-center py-12 px-6">
      {icon && (
        <div
          className="mb-3 flex h-10 w-10 items-center justify-center rounded-xl border"
          style={{ background: "var(--bg-surface-muted)", borderColor: "var(--border-subtle)", color: "var(--text-muted)" }}
        >
          {icon}
        </div>
      )}
      <div className="text-[14px] font-semibold" style={{ color: "var(--text-primary)" }}>
        {title}
      </div>
      {description && (
        <div className="mt-1 max-w-md text-[12.5px]" style={{ color: "var(--text-muted)" }}>
          {description}
        </div>
      )}
      {action && <div className="mt-4">{action}</div>}
    </div>
  );
}

// ============================================================================
// Slide-over Drawer & Modal
// ============================================================================

export function Drawer({
  open,
  onClose,
  title,
  subtitle,
  width = 520,
  children,
  footer,
}: {
  open: boolean;
  onClose: () => void;
  title: ReactNode;
  subtitle?: ReactNode;
  width?: number;
  children: ReactNode;
  footer?: ReactNode;
}) {
  const edition = useConsoleEdition();

  useEffect(() => {
    if (!open || edition === "modern") return;
    const onKey = (e: KeyboardEvent) => {
      if (e.key === "Escape") onClose();
    };
    window.addEventListener("keydown", onKey);
    return () => window.removeEventListener("keydown", onKey);
  }, [open, onClose, edition]);

  if (!open) return null;

  if (edition === "modern") {
    return (
      <AriaModalOverlay
        isOpen={open}
        isDismissable
        onOpenChange={(nextOpen) => {
          if (!nextOpen) onClose();
        }}
        className="fixed inset-0 z-[70] flex justify-end bg-black/35"
      >
        <AriaModal
          className="flex h-full flex-col max-w-[94vw] outline-none"
          style={{
            width: Math.min(width, 520),
            background: "var(--er-canvas)",
            borderLeft: "1px solid var(--er-line)",
            boxShadow: "var(--er-shadow-overlay)",
          }}
        >
          <AriaDialog className="flex h-full flex-col outline-none">
            <div
              className="flex items-start justify-between gap-3 px-5 py-4 shrink-0"
              style={{ borderBottom: "1px solid var(--er-line)" }}
            >
              <div className="min-w-0">
                <AriaHeading slot="title" className="text-[18px] leading-[26px] font-semibold m-0 flex items-center gap-2 flex-wrap" style={{ color: "var(--er-text)" }}>
                  {title}
                </AriaHeading>
                {subtitle && (
                  <div className="mt-1 text-[12px]" style={{ color: "var(--er-text-2)" }}>
                    {subtitle}
                  </div>
                )}
              </div>
              <button
                type="button"
                aria-label="关闭抽屉"
                onClick={onClose}
                className="flex h-7 w-7 items-center justify-center rounded-[4px] border-0 bg-transparent cursor-pointer shrink-0"
                style={{ color: "var(--er-text-2)" }}
              >
                <X size={15} />
              </button>
            </div>
            <div className="flex-1 overflow-y-auto px-5 py-4">{children}</div>
            {footer && (
              <div
                className="flex items-center justify-end gap-2 px-5 py-3 shrink-0"
                style={{ background: "var(--er-subtle)", borderTop: "1px solid var(--er-line)" }}
              >
                {footer}
              </div>
            )}
          </AriaDialog>
        </AriaModal>
      </AriaModalOverlay>
    );
  }

  return (
    <div
      className="fixed inset-0 z-50 flex justify-end"
      style={{ background: "rgba(15, 23, 42, 0.30)", backdropFilter: "blur(2px)" }}
      onClick={(e) => {
        if (e.target === e.currentTarget) onClose();
      }}
    >
      <div
        className="flex h-full flex-col max-w-[94vw]"
        style={{
          width,
          background: "var(--bg-surface)",
          borderLeft: "1px solid var(--border-subtle)",
          boxShadow: "var(--shadow-lg)",
        }}
      >
        <div
          className="flex items-start justify-between gap-3 px-5 py-4 shrink-0"
          style={{ borderBottom: "1px solid var(--border-subtle)" }}
        >
          <div className="min-w-0">
            <div className="text-[15px] font-bold flex items-center gap-2 flex-wrap" style={{ color: "var(--text-primary)" }}>
              {title}
            </div>
            {subtitle && (
              <div className="mt-1 text-[12px]" style={{ color: "var(--text-muted)" }}>
                {subtitle}
              </div>
            )}
          </div>
          <button
            type="button"
            onClick={onClose}
            className="flex h-7 w-7 items-center justify-center rounded-md border cursor-pointer shrink-0"
            style={{
              background: "var(--bg-surface)",
              borderColor: "var(--border-subtle)",
              color: "var(--text-secondary)",
            }}
          >
            <X size={14} />
          </button>
        </div>
        <div className="flex-1 overflow-y-auto px-5 py-4">{children}</div>
        {footer && (
          <div
            className="flex items-center justify-end gap-2 px-5 py-3 shrink-0"
            style={{ background: "var(--bg-surface-muted)", borderTop: "1px solid var(--border-subtle)" }}
          >
            {footer}
          </div>
        )}
      </div>
    </div>
  );
}

export function Modal({
  open,
  onClose,
  title,
  subtitle,
  width = 520,
  children,
  footer,
}: {
  open: boolean;
  onClose: () => void;
  title: ReactNode;
  subtitle?: ReactNode;
  width?: number;
  children: ReactNode;
  footer?: ReactNode;
}) {
  const edition = useConsoleEdition();

  useEffect(() => {
    if (!open || edition === "modern") return;
    const onKey = (e: KeyboardEvent) => {
      if (e.key === "Escape") onClose();
    };
    window.addEventListener("keydown", onKey);
    return () => window.removeEventListener("keydown", onKey);
  }, [open, onClose, edition]);

  if (!open) return null;

  if (edition === "modern") {
    return (
      <AriaModalOverlay
        isOpen={open}
        isDismissable
        onOpenChange={(nextOpen) => {
          if (!nextOpen) onClose();
        }}
        className="fixed inset-0 z-[75] flex items-center justify-center p-4 bg-black/40"
      >
        <AriaModal
          className="flex flex-col max-w-[94vw] max-h-[88vh] rounded-[6px] overflow-hidden outline-none"
          style={{
            width,
            background: "var(--er-canvas)",
            border: "1px solid var(--er-line)",
            boxShadow: "var(--er-shadow-overlay)",
          }}
        >
          <AriaDialog className="flex flex-col max-h-[88vh] outline-none">
            <div
              className="flex items-start justify-between gap-3 px-5 py-4 shrink-0"
              style={{ borderBottom: "1px solid var(--er-line)" }}
            >
              <div className="min-w-0">
                <AriaHeading slot="title" className="text-[16px] leading-[24px] font-semibold m-0" style={{ color: "var(--er-text)" }}>
                  {title}
                </AriaHeading>
                {subtitle && (
                  <div className="mt-0.5 text-[12px]" style={{ color: "var(--er-text-2)" }}>
                    {subtitle}
                  </div>
                )}
              </div>
              <button
                type="button"
                aria-label="关闭弹窗"
                onClick={onClose}
                className="flex h-7 w-7 items-center justify-center rounded-[4px] border-0 bg-transparent cursor-pointer shrink-0"
                style={{ color: "var(--er-text-2)" }}
              >
                <X size={15} />
              </button>
            </div>
            <div className="flex-1 overflow-y-auto px-5 py-4">{children}</div>
            {footer && (
              <div
                className="flex items-center justify-end gap-2 px-5 py-3 shrink-0"
                style={{ background: "var(--er-subtle)", borderTop: "1px solid var(--er-line)" }}
              >
                {footer}
              </div>
            )}
          </AriaDialog>
        </AriaModal>
      </AriaModalOverlay>
    );
  }

  return (
    <div
      className="fixed inset-0 z-[60] flex items-center justify-center p-4"
      style={{ background: "rgba(15, 23, 42, 0.38)", backdropFilter: "blur(3px)" }}
      onClick={(e) => {
        if (e.target === e.currentTarget) onClose();
      }}
    >
      <div
        className="flex flex-col max-w-[94vw] max-h-[88vh] rounded-xl overflow-hidden"
        style={{
          width,
          background: "var(--bg-surface)",
          border: "1px solid var(--border-subtle)",
          boxShadow: "var(--shadow-lg)",
        }}
      >
        <div
          className="flex items-start justify-between gap-3 px-5 py-4 shrink-0"
          style={{ borderBottom: "1px solid var(--border-subtle)" }}
        >
          <div className="min-w-0">
            <div className="text-[15px] font-bold" style={{ color: "var(--text-primary)" }}>
              {title}
            </div>
            {subtitle && (
              <div className="mt-0.5 text-[12px]" style={{ color: "var(--text-muted)" }}>
                {subtitle}
              </div>
            )}
          </div>
          <button
            type="button"
            onClick={onClose}
            className="flex h-7 w-7 items-center justify-center rounded-md border cursor-pointer shrink-0"
            style={{
              background: "var(--bg-surface)",
              borderColor: "var(--border-subtle)",
              color: "var(--text-secondary)",
            }}
          >
            <X size={14} />
          </button>
        </div>
        <div className="flex-1 overflow-y-auto px-5 py-4">{children}</div>
        {footer && (
          <div
            className="flex items-center justify-end gap-2 px-5 py-3 shrink-0"
            style={{ background: "var(--bg-surface-muted)", borderTop: "1px solid var(--border-subtle)" }}
          >
            {footer}
          </div>
        )}
      </div>
    </div>
  );
}
