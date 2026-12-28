import {
  createContext,
  useCallback,
  useContext,
  useEffect,
  useMemo,
  useState,
  type ReactNode,
} from "react";
import {
  Dialog as AriaDialog,
  Heading as AriaHeading,
  Modal as AriaModal,
  ModalOverlay as AriaModalOverlay,
} from "react-aria-components";
import {
  AlertCircle,
  AlertTriangle,
  CheckCircle2,
  Inbox,
  Info,
  Lock,
  SearchX,
  X,
} from "lucide-react";
import { ModernButton } from "./Button";
import { countTrimmedRunes, TextAreaField, TextField } from "./FormFields";

export type BannerTone = "neutral" | "warn" | "danger" | "ok";

export interface NoticeBannerProps {
  tone?: BannerTone;
  title?: string;
  children: ReactNode;
  action?: ReactNode;
  onDismiss?: () => void;
  className?: string;
  "data-testid"?: string;
}

function bannerStyle(tone: BannerTone): { bg: string; color: string; border: string } {
  switch (tone) {
    case "danger":
      return { bg: "var(--er-danger-bg)", color: "var(--er-danger)", border: "var(--er-danger)" };
    case "warn":
      return { bg: "var(--er-warn-bg)", color: "var(--er-warn)", border: "var(--er-warn-mark)" };
    case "ok":
      return { bg: "var(--er-ok-bg)", color: "var(--er-ok)", border: "var(--er-ok)" };
    case "neutral":
    default:
      return { bg: "var(--er-subtle)", color: "var(--er-text)", border: "var(--er-line)" };
  }
}

export function NoticeBanner({
  tone = "neutral",
  title,
  children,
  action,
  onDismiss,
  className = "",
  "data-testid": testId,
}: NoticeBannerProps) {
  const palette = bannerStyle(tone);
  const icon =
    tone === "danger" ? (
      <AlertCircle size={16} aria-hidden="true" />
    ) : tone === "warn" ? (
      <AlertTriangle size={16} aria-hidden="true" />
    ) : tone === "ok" ? (
      <CheckCircle2 size={16} aria-hidden="true" />
    ) : (
      <Info size={16} aria-hidden="true" />
    );

  return (
    <div
      role={tone === "danger" || tone === "warn" ? "alert" : "status"}
      data-testid={testId}
      className={`min-h-10 px-3.5 py-2.5 rounded-[4px] border flex items-start justify-between gap-3 text-[13px] ${className}`}
      style={{
        background: palette.bg,
        borderColor: palette.border,
        color: palette.color,
      }}
    >
      <div className="flex items-start gap-2.5 min-w-0 flex-1">
        <span className="mt-0.5 shrink-0">{icon}</span>
        <div className="min-w-0 flex-1 leading-[20px]">
          {title && <div className="font-semibold">{title}</div>}
          <div>{children}</div>
        </div>
      </div>
      <div className="flex items-center gap-2 shrink-0">
        {action}
        {onDismiss && (
          <button
            type="button"
            onClick={onDismiss}
            aria-label="关闭提示"
            className="h-6 w-6 inline-flex items-center justify-center rounded-[4px] border-0 bg-transparent cursor-pointer"
            style={{ color: palette.color }}
          >
            <X size={14} />
          </button>
        )}
      </div>
    </div>
  );
}

export interface ModernToastItem {
  id: string;
  tone: "success" | "error";
  title: string;
  detail?: string;
}

interface ModernToastContextValue {
  pushToast: (title: string, options?: { tone?: "success" | "error"; detail?: string }) => void;
  dismissToast: (id: string) => void;
}

const ModernToastContext = createContext<ModernToastContextValue | null>(null);

export function ModernToastProvider({ children }: { children: ReactNode }) {
  const [items, setItems] = useState<ModernToastItem[]>([]);

  const dismissToast = useCallback((id: string) => {
    setItems((prev) => prev.filter((item) => item.id !== id));
  }, []);

  const pushToast = useCallback(
    (title: string, options?: { tone?: "success" | "error"; detail?: string }) => {
      const tone = options?.tone ?? "success";
      const id = `er-toast-${Date.now()}-${Math.random().toString(36).slice(2, 7)}`;
      setItems((prev) => [...prev, { id, tone, title, detail: options?.detail }]);
      if (tone === "success") {
        window.setTimeout(() => {
          setItems((prev) => prev.filter((item) => item.id !== id));
        }, 5000);
      }
    },
    [],
  );

  useEffect(() => {
    if (items.length === 0) return;
    const onKeyDown = (e: KeyboardEvent) => {
      if (e.key === "Escape") {
        setItems((prev) => prev.slice(0, -1));
      }
    };
    window.addEventListener("keydown", onKeyDown);
    return () => window.removeEventListener("keydown", onKeyDown);
  }, [items.length]);

  const value = useMemo(() => ({ pushToast, dismissToast }), [pushToast, dismissToast]);

  return (
    <ModernToastContext.Provider value={value}>
      {children}
      <div
        aria-live="polite"
        className="fixed bottom-4 right-4 z-[90] flex flex-col gap-2 w-[360px] max-w-[calc(100vw-32px)] pointer-events-none"
      >
        {items.map((item) => {
          const isErr = item.tone === "error";
          return (
            <div
              key={item.id}
              role={isErr ? "alert" : "status"}
              data-testid={`modern-toast-${item.tone}`}
              className="pointer-events-auto rounded-[6px] border p-3 flex items-start gap-2.5 text-[13px]"
              style={{
                background: isErr ? "var(--er-danger-bg)" : "var(--er-canvas)",
                borderColor: isErr ? "var(--er-danger)" : "var(--er-line)",
                color: isErr ? "var(--er-danger)" : "var(--er-text)",
                boxShadow: "var(--er-shadow-overlay)",
              }}
            >
              <span className="mt-0.5 shrink-0" style={{ color: isErr ? "var(--er-danger)" : "var(--er-ok)" }}>
                {isErr ? <AlertCircle size={16} /> : <CheckCircle2 size={16} />}
              </span>
              <div className="min-w-0 flex-1">
                <div className="font-semibold leading-[20px]">{item.title}</div>
                {item.detail && (
                  <div className="mt-0.5 text-[12px] leading-[18px]" style={{ color: isErr ? "var(--er-danger)" : "var(--er-text-2)" }}>
                    {item.detail}
                  </div>
                )}
              </div>
              <button
                type="button"
                onClick={() => dismissToast(item.id)}
                aria-label="关闭通知"
                className="h-6 w-6 inline-flex items-center justify-center rounded-[4px] border-0 bg-transparent cursor-pointer shrink-0"
                style={{ color: isErr ? "var(--er-danger)" : "var(--er-text-3)" }}
              >
                <X size={14} />
              </button>
            </div>
          );
        })}
      </div>
    </ModernToastContext.Provider>
  );
}

export function useModernToast(): ModernToastContextValue {
  const ctx = useContext(ModernToastContext);
  if (!ctx) {
    return {
      pushToast: () => {},
      dismissToast: () => {},
    };
  }
  return ctx;
}

export interface OverlayDrawerProps {
  open: boolean;
  onClose: () => void;
  title: string;
  subtitle?: string;
  hasUnsavedChanges?: boolean;
  unsavedSummary?: string;
  stayLabel?: string;
  discardLabel?: string;
  footer?: ReactNode;
  children: ReactNode;
  "data-testid"?: string;
}

export function OverlayDrawer({
  open,
  onClose,
  title,
  subtitle,
  hasUnsavedChanges = false,
  unsavedSummary = "当前表单有未保存的修改，关闭后将丢失。",
  stayLabel = "留在此页",
  discardLabel = "放弃修改",
  footer,
  children,
  "data-testid": testId,
}: OverlayDrawerProps) {
  const [confirmDiscard, setConfirmDiscard] = useState(false);

  const attemptClose = () => {
    if (hasUnsavedChanges && !confirmDiscard) {
      setConfirmDiscard(true);
      return;
    }
    setConfirmDiscard(false);
    onClose();
  };

  useEffect(() => {
    if (!open) setConfirmDiscard(false);
  }, [open]);

  return (
    <AriaModalOverlay
      isOpen={open}
      isDismissable
      onOpenChange={(nextOpen) => {
        if (!nextOpen) attemptClose();
      }}
      className="fixed inset-0 z-[70] flex justify-end bg-black/35"
    >
      <AriaModal
        className="h-full w-[480px] max-w-full flex flex-col border-l outline-none"
        style={{
          background: "var(--er-canvas)",
          borderColor: "var(--er-line)",
          boxShadow: "var(--er-shadow-overlay)",
        }}
      >
        <AriaDialog className="h-full flex flex-col outline-none" data-testid={testId}>
          <div
            className="px-5 py-4 border-b flex items-start justify-between gap-3 shrink-0"
            style={{ borderColor: "var(--er-line)" }}
          >
            <div className="min-w-0">
              <AriaHeading slot="title" className="text-[18px] leading-[26px] font-semibold m-0">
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
              onClick={attemptClose}
              aria-label="关闭抽屉"
              className="h-7 w-7 inline-flex items-center justify-center rounded-[4px] border-0 bg-transparent cursor-pointer shrink-0"
              style={{ color: "var(--er-text-2)" }}
            >
              <X size={16} />
            </button>
          </div>

          {confirmDiscard && (
            <div className="px-5 pt-3 shrink-0" data-testid="drawer-unsaved-guard">
              <NoticeBanner
                tone="warn"
                action={
                  <div className="flex items-center gap-1.5">
                    <ModernButton size="sm" variant="secondary" onPress={() => setConfirmDiscard(false)}>
                      {stayLabel}
                    </ModernButton>
                    <ModernButton
                      size="sm"
                      variant="danger"
                      onPress={() => {
                        setConfirmDiscard(false);
                        onClose();
                      }}
                    >
                      {discardLabel}
                    </ModernButton>
                  </div>
                }
              >
                {unsavedSummary}
              </NoticeBanner>
            </div>
          )}

          <div className="flex-1 min-h-0 overflow-y-auto px-5 py-4">{children}</div>

          {footer && (
            <div
              className="px-5 py-3 border-t flex items-center justify-end gap-2 shrink-0"
              style={{ borderColor: "var(--er-line)", background: "var(--er-subtle)" }}
            >
              {footer}
            </div>
          )}
        </AriaDialog>
      </AriaModal>
    </AriaModalOverlay>
  );
}

export interface ConfirmDialogProps {
  open: boolean;
  onClose: () => void;
  title: string;
  description?: ReactNode;
  children?: ReactNode;
  confirmLabel: string;
  cancelLabel?: string;
  tone?: "normal" | "danger";
  busy?: boolean;
  confirmDisabled?: boolean;
  dismissable?: boolean;
  onConfirm: () => void;
  "data-testid"?: string;
}

export function ConfirmDialog({
  open,
  onClose,
  title,
  description,
  children,
  confirmLabel,
  cancelLabel = "取消",
  tone = "normal",
  busy = false,
  confirmDisabled = false,
  dismissable = true,
  onConfirm,
  "data-testid": testId,
}: ConfirmDialogProps) {
  return (
    <AriaModalOverlay
      isOpen={open}
      isDismissable={dismissable && !busy}
      isKeyboardDismissDisabled={!dismissable || busy}
      onOpenChange={(nextOpen) => {
        if (!nextOpen && dismissable && !busy) onClose();
      }}
      className="fixed inset-0 z-[80] flex items-center justify-center bg-black/40 p-4"
    >
      <AriaModal
        className="w-[440px] max-w-full rounded-[6px] border outline-none overflow-hidden"
        style={{
          background: "var(--er-canvas)",
          borderColor: "var(--er-line)",
          boxShadow: "var(--er-shadow-overlay)",
        }}
      >
        <AriaDialog className="outline-none flex flex-col" data-testid={testId}>
          <div className="px-5 pt-5 pb-3">
            <AriaHeading slot="title" className="text-[16px] leading-[24px] font-semibold m-0">
              {title}
            </AriaHeading>
            {description && (
              <div className="mt-2 text-[13px] leading-[20px]" style={{ color: "var(--er-text-2)" }}>
                {description}
              </div>
            )}
            {children && <div className="mt-3">{children}</div>}
          </div>
          <div
            className="px-5 py-3 border-t flex items-center justify-end gap-2"
            style={{ borderColor: "var(--er-line)", background: "var(--er-subtle)" }}
          >
            {dismissable && (
              <ModernButton variant="secondary" isDisabled={busy} onPress={onClose}>
                {cancelLabel}
              </ModernButton>
            )}
            <ModernButton
              variant={tone === "danger" ? "danger" : "primary"}
              loading={busy}
              isDisabled={confirmDisabled || busy}
              onPress={onConfirm}
            >
              {confirmLabel}
            </ModernButton>
          </div>
        </AriaDialog>
      </AriaModal>
    </AriaModalOverlay>
  );
}

export interface CriticalConfirmPageProps {
  title: string;
  impactSummary: ReactNode;
  expectedTargetId?: string;
  targetIdLabel?: string;
  requireJustification?: boolean;
  minJustificationLength?: number;
  justificationLabel?: string;
  confirmLabel: string;
  cancelLabel?: string;
  busy?: boolean;
  onCancel: () => void;
  onConfirm: (payload: { justification: string; targetId: string }) => void;
}

export function CriticalConfirmPage({
  title,
  impactSummary,
  expectedTargetId,
  targetIdLabel = "输入对象或资源编号以确认",
  requireJustification = true,
  minJustificationLength = 8,
  justificationLabel = "操作事由",
  confirmLabel,
  cancelLabel = "取消",
  busy = false,
  onCancel,
  onConfirm,
}: CriticalConfirmPageProps) {
  const [justification, setJustification] = useState("");
  const [typedId, setTypedId] = useState("");

  const justLen = countTrimmedRunes(justification);
  const needJust = requireJustification && justLen < minJustificationLength;
  const needId = Boolean(expectedTargetId && typedId.trim() !== expectedTargetId);
  const missingReasons: string[] = [];
  if (needJust) missingReasons.push(`事由还需至少 ${minJustificationLength - justLen} 个字符`);
  if (needId) missingReasons.push(`需准确输入编号 ${expectedTargetId}`);

  const canConfirm = !needJust && !needId && !busy;

  return (
    <div className="w-full h-full overflow-y-auto px-6 py-8">
      <div className="max-w-[720px] mx-auto flex flex-col gap-5">
        <div className="border-b pb-4" style={{ borderColor: "var(--er-line)" }}>
          <h1 className="text-[20px] leading-[28px] font-semibold m-0" style={{ color: "var(--er-danger)" }}>
            {title}
          </h1>
        </div>

        <NoticeBanner tone="danger" title="操作影响（不可恢复）">
          {impactSummary}
        </NoticeBanner>

        {requireJustification && (
          <TextAreaField
            label={justificationLabel}
            required
            value={justification}
            onChange={setJustification}
            rows={3}
            maxRunes={500}
            description={`至少 ${minJustificationLength} 个字符`}
          />
        )}

        {expectedTargetId && (
          <TextField
            label={targetIdLabel}
            required
            value={typedId}
            onChange={setTypedId}
            placeholder={expectedTargetId}
          />
        )}

        <div
          className="pt-4 border-t flex items-center justify-between gap-4"
          style={{ borderColor: "var(--er-line)" }}
        >
          <div className="text-[12px]" style={{ color: missingReasons.length > 0 ? "var(--er-danger)" : "var(--er-text-2)" }}>
            {missingReasons.length > 0 ? `还差：${missingReasons.join("；")}` : "已满足执行条件"}
          </div>
          <div className="flex items-center gap-2 shrink-0">
            <ModernButton variant="secondary" isDisabled={busy} onPress={onCancel}>
              {cancelLabel}
            </ModernButton>
            <ModernButton
              variant="danger"
              loading={busy}
              isDisabled={!canConfirm}
              onPress={() => onConfirm({ justification: justification.trim(), targetId: typedId.trim() })}
            >
              {confirmLabel}
            </ModernButton>
          </div>
        </div>
      </div>
    </div>
  );
}

export type EmptyStateKind = "empty" | "no-results" | "error" | "forbidden";

export interface EmptyStateViewProps {
  kind: EmptyStateKind;
  title: string;
  description: string;
  missingRequirement?: string;
  action?: ReactNode;
  secondaryAction?: ReactNode;
  className?: string;
  "data-testid"?: string;
}

export function EmptyStateView({
  kind,
  title,
  description,
  missingRequirement,
  action,
  secondaryAction,
  className = "",
  "data-testid": testId,
}: EmptyStateViewProps) {
  const icon =
    kind === "forbidden" ? (
      <Lock size={24} aria-hidden="true" />
    ) : kind === "error" ? (
      <AlertCircle size={24} aria-hidden="true" />
    ) : kind === "no-results" ? (
      <SearchX size={24} aria-hidden="true" />
    ) : (
      <Inbox size={24} aria-hidden="true" />
    );

  const iconColor =
    kind === "error"
      ? "var(--er-danger)"
      : kind === "forbidden"
        ? "var(--er-warn)"
        : "var(--er-text-3)";

  return (
    <div
      data-testid={testId}
      className={`flex flex-col items-center justify-center text-center px-6 py-12 gap-2.5 ${className}`}
    >
      <div style={{ color: iconColor }}>{icon}</div>
      <h3 className="text-[14px] leading-[20px] font-semibold m-0" style={{ color: "var(--er-text)" }}>
        {title}
      </h3>
      <p className="text-[13px] leading-[20px] max-w-[440px] m-0" style={{ color: "var(--er-text-2)" }}>
        {description}
      </p>
      {missingRequirement && (
        <div
          className="px-3 py-1.5 rounded-[4px] text-[12px] border"
          style={{
            background: "var(--er-subtle)",
            borderColor: "var(--er-line)",
            color: "var(--er-text-2)",
          }}
        >
          {missingRequirement}
        </div>
      )}
      {(action || secondaryAction) && (
        <div className="mt-2 flex items-center gap-2 flex-wrap justify-center">
          {action}
          {secondaryAction}
        </div>
      )}
    </div>
  );
}
