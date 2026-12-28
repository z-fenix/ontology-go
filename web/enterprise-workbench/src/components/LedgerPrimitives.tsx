import {
  Children,
  isValidElement,
  useEffect,
  useRef,
  useState,
  type ChangeEvent,
  type CSSProperties,
  type InputHTMLAttributes,
  type MouseEvent as ReactMouseEvent,
  type ReactElement,
  type ReactNode,
  type SelectHTMLAttributes,
  type TextareaHTMLAttributes,
} from "react";
import {
  Button as AriaButton,
  Dialog as AriaDialog,
  Heading as AriaHeading,
  Modal as AriaModal,
  ModalOverlay as AriaModalOverlay,
} from "react-aria-components";
import {
  AlertCircle,
  AlertTriangle,
  ArrowLeft,
  ArrowRight,
  Bell,
  BookOpen,
  Calculator,
  Check,
  CheckCircle2,
  ClipboardCheck,
  Download,
  Edit3,
  Eye,
  ExternalLink,
  FileSpreadsheet,
  FileText,
  Folder,
  History,
  Home,
  Inbox,
  Info,
  LayoutGrid,
  Loader2,
  Lock,
  LogOut,
  MessageSquare,
  Minimize2,
  Play,
  Plus,
  RefreshCw,
  RotateCcw,
  Search,
  Send,
  Settings,
  Shield,
  ShieldCheck,
  Sparkles,
  Square,
  Trash2,
  Unlock,
  User,
  Users,
  X,
} from "lucide-react";

export enum Intent {
  NONE = "none",
  PRIMARY = "primary",
  SUCCESS = "success",
  WARNING = "warning",
  DANGER = "danger",
}

export function Icon({
  icon,
  size = 15,
  style,
}: {
  icon?: string | ReactNode;
  size?: number;
  style?: CSSProperties;
}) {
  if (!icon) return null;
  if (typeof icon !== "string") return <span style={style}>{icon}</span>;
  const props = { size, style, "aria-hidden": true as const };
  switch (icon) {
    case "home":
      return <Home {...props} />;
    case "applications":
    case "grid-view":
      return <LayoutGrid {...props} />;
    case "th-list":
    case "projects":
    case "list":
      return <ClipboardCheck {...props} />;
    case "book":
    case "manual":
      return <BookOpen {...props} />;
    case "notifications":
      return <Bell {...props} />;
    case "cog":
    case "settings":
      return <Settings {...props} />;
    case "shield":
      return <Shield {...props} />;
    case "user":
      return <User {...props} />;
    case "people":
      return <Users {...props} />;
    case "refresh":
      return <RefreshCw {...props} />;
    case "search":
      return <Search {...props} />;
    case "plus":
    case "add":
      return <Plus {...props} />;
    case "tick":
    case "tick-circle":
    case "confirm":
      return <CheckCircle2 {...props} />;
    case "warning-sign":
      return <AlertTriangle {...props} />;
    case "error":
    case "ban-circle":
      return <AlertCircle {...props} />;
    case "download":
    case "export":
      return <Download {...props} />;
    case "document":
    case "document-open":
      return <FileText {...props} />;
    case "th":
    case "spreadsheet":
      return <FileSpreadsheet {...props} />;
    case "send-message":
      return <Send {...props} />;
    case "arrow-left":
    case "chevron-left":
      return <ArrowLeft {...props} />;
    case "arrow-right":
    case "chevron-right":
      return <ArrowRight {...props} />;
    case "trash":
      return <Trash2 {...props} />;
    case "log-out":
      return <LogOut {...props} />;
    case "share":
    case "link":
      return <ExternalLink {...props} />;
    case "lock":
      return <Lock {...props} />;
    case "unlock":
      return <Unlock {...props} />;
    case "predictive-analysis":
    case "clean":
    case "spark":
      return <Sparkles {...props} />;
    case "folder-open":
      return <Folder {...props} />;
    case "compressed":
      return <Minimize2 {...props} />;
    case "endorsed":
      return <ShieldCheck {...props} />;
    case "cross":
      return <X {...props} />;
    case "stop":
      return <Square {...props} />;
    case "info-sign":
      return <Info {...props} />;
    case "undo":
      return <RotateCcw {...props} />;
    case "chat":
      return <MessageSquare {...props} />;
    case "edit":
      return <Edit3 {...props} />;
    case "eye-open":
      return <Eye {...props} />;
    case "play":
      return <Play {...props} />;
    case "calculator":
      return <Calculator {...props} />;
    case "history":
      return <History {...props} />;
    case "inbox":
      return <Inbox {...props} />;
    default:
      return <FileText {...props} />;
  }
}

export interface ButtonProps {
  children?: ReactNode;
  text?: ReactNode;
  intent?: Intent | string;
  small?: boolean;
  minimal?: boolean;
  outlined?: boolean;
  active?: boolean;
  fill?: boolean;
  loading?: boolean;
  disabled?: boolean;
  icon?: string | ReactNode;
  rightIcon?: string | ReactNode;
  onClick?: () => void;
  type?: "button" | "submit" | "reset";
  className?: string;
  style?: CSSProperties;
  title?: string;
  "data-testid"?: string;
}

export function Button({
  children,
  text,
  intent,
  small,
  minimal,
  outlined,
  active,
  fill,
  loading,
  disabled,
  icon,
  rightIcon,
  onClick,
  type = "button",
  className = "",
  style,
  title,
  "data-testid": testId,
}: ButtonProps) {
  const intentCls = intent && intent !== Intent.NONE ? String(intent) : "";
  const classes = [
    "wb-btn",
    intentCls,
    small ? "small" : "",
    minimal ? "minimal" : "",
    outlined ? "outlined" : "",
    active ? "active" : "",
    className,
  ]
    .filter(Boolean)
    .join(" ");

  return (
    <AriaButton
      type={type}
      isDisabled={Boolean(disabled || loading)}
      onPress={() => onClick?.()}
      className={classes}
      style={{ width: fill ? "100%" : undefined, ...style }}
      aria-label={title}
      data-testid={testId}
    >
      {loading ? <Loader2 size={13} className="animate-spin" aria-hidden="true" /> : <Icon icon={icon} size={14} />}
      {text ?? children}
      {rightIcon && <Icon icon={rightIcon} size={13} />}
    </AriaButton>
  );
}

export function Tag({
  children,
  intent,
  minimal,
  round,
  icon,
  className = "",
  style,
  title,
}: {
  children?: ReactNode;
  intent?: Intent | string;
  minimal?: boolean;
  round?: boolean;
  large?: boolean;
  icon?: string | ReactNode;
  className?: string;
  style?: CSSProperties;
  title?: string;
}) {
  void minimal;
  const intentCls = intent && intent !== Intent.NONE ? String(intent) : "";
  return (
    <span
      title={title}
      className={`wb-tag ${intentCls} ${className}`}
      style={{ borderRadius: round ? "999px" : undefined, ...style }}
    >
      {icon && <Icon icon={icon} size={12} />}
      {children}
    </span>
  );
}

export function Callout({
  title,
  intent,
  icon,
  children,
  className = "",
  style,
}: {
  title?: ReactNode;
  intent?: Intent | string;
  icon?: string | ReactNode | null;
  children?: ReactNode;
  className?: string;
  style?: CSSProperties;
}) {
  const intentCls = intent && intent !== Intent.NONE ? String(intent) : "";
  return (
    <div
      role={intent === Intent.DANGER || intent === Intent.WARNING ? "alert" : "status"}
      className={`wb-callout ${intentCls} ${className}`}
      style={style}
    >
      {title && (
        <div style={{ fontWeight: 600, marginBottom: children ? 4 : 0, display: "flex", alignItems: "center", gap: 6 }}>
          {icon !== null && <Icon icon={icon || (intent === Intent.DANGER ? "error" : intent === Intent.WARNING ? "warning-sign" : "document")} size={14} />}
          <span>{title}</span>
        </div>
      )}
      <div>{children}</div>
    </div>
  );
}

export function FormGroup({
  label,
  labelInfo,
  helperText,
  children,
  style,
}: {
  label?: ReactNode;
  labelInfo?: ReactNode;
  helperText?: ReactNode;
  children?: ReactNode;
  style?: CSSProperties;
}) {
  return (
    <div style={{ display: "flex", flexDirection: "column", gap: 4, marginBottom: 10, ...style }}>
      {label && (
        <label style={{ fontSize: 12, fontWeight: 500, color: "var(--wb-text-2)", display: "flex", gap: 6 }}>
          <span>{label}</span>
          {labelInfo && <span style={{ color: "var(--wb-danger)", fontSize: 11 }}>{labelInfo}</span>}
        </label>
      )}
      {children}
      {helperText && <div style={{ fontSize: 12, color: "var(--wb-text-3)" }}>{helperText}</div>}
    </div>
  );
}

export function InputGroup({
  leftIcon,
  fill,
  small,
  style,
  className = "",
  ...rest
}: InputHTMLAttributes<HTMLInputElement> & {
  leftIcon?: string | ReactNode;
  fill?: boolean;
  small?: boolean;
}) {
  return (
    <div style={{ position: "relative", display: "inline-flex", alignItems: "center", width: fill ? "100%" : undefined }}>
      {leftIcon && (
        <span style={{ position: "absolute", left: 8, color: "var(--wb-text-3)", pointerEvents: "none", display: "inline-flex" }}>
          <Icon icon={leftIcon} size={14} />
        </span>
      )}
      <input
        {...rest}
        className={`wb-input ${className}`}
        style={{
          paddingLeft: leftIcon ? 28 : 10,
          height: small ? 28 : 32,
          ...style,
        }}
      />
    </div>
  );
}

export function TextArea({
  fill,
  growVertically,
  style,
  className = "",
  ...rest
}: TextareaHTMLAttributes<HTMLTextAreaElement> & { fill?: boolean; growVertically?: boolean }) {
  void growVertically;
  return (
    <textarea
      {...rest}
      className={`wb-textarea ${className}`}
      style={{ width: fill ? "100%" : undefined, ...style }}
    />
  );
}

export function HTMLSelect({
  options,
  fill,
  minimal,
  children,
  style,
  className = "",
  ...rest
}: SelectHTMLAttributes<HTMLSelectElement> & {
  options?: Array<string | { label: string; value: string; disabled?: boolean }>;
  fill?: boolean;
  minimal?: boolean;
}) {
  return (
    <select
      {...rest}
      className={`wb-select ${className}`}
      style={{
        width: fill ? "100%" : undefined,
        height: minimal ? 26 : undefined,
        borderColor: minimal ? "var(--wb-line)" : undefined,
        ...style,
      }}
    >
      {options
        ? options.map((opt) =>
            typeof opt === "string" ? (
              <option key={opt} value={opt}>
                {opt}
              </option>
            ) : (
              <option key={opt.value} value={opt.value} disabled={opt.disabled}>
                {opt.label}
              </option>
            ),
          )
        : children}
    </select>
  );
}

export function Checkbox({
  label,
  checked,
  disabled,
  onChange,
  onClick,
  style,
}: {
  label?: ReactNode;
  checked?: boolean;
  disabled?: boolean;
  onChange?: (e: ChangeEvent<HTMLInputElement>) => void;
  onClick?: (e: ReactMouseEvent<HTMLLabelElement>) => void;
  style?: CSSProperties;
}) {
  return (
    <label
      onClick={onClick}
      style={{
        display: "inline-flex",
        alignItems: "center",
        gap: 6,
        fontSize: 13,
        cursor: disabled ? "not-allowed" : "pointer",
        opacity: disabled ? 0.6 : 1,
        ...style,
      }}
    >
      <input
        type="checkbox"
        checked={Boolean(checked)}
        disabled={disabled}
        onChange={onChange}
        style={{ width: 14, height: 14, accentColor: "var(--wb-accent)" }}
      />
      {label && <span>{label}</span>}
    </label>
  );
}

export function HTMLTable({
  children,
  className = "",
  style,
}: {
  children?: ReactNode;
  bordered?: boolean;
  compact?: boolean;
  interactive?: boolean;
  striped?: boolean;
  className?: string;
  style?: CSSProperties;
}) {
  return (
    <table className={`wb-table ${className}`} style={style}>
      {children}
    </table>
  );
}

export function Drawer({
  isOpen,
  onClose,
  title,
  size = "480px",
  children,
}: {
  isOpen: boolean;
  onClose: () => void;
  title?: ReactNode;
  size?: string | number;
  children?: ReactNode;
}) {
  return (
    <AriaModalOverlay
      isOpen={isOpen}
      isDismissable
      onOpenChange={(next) => {
        if (!next) onClose();
      }}
      style={{
        position: "fixed",
        inset: 0,
        zIndex: 80,
        display: "flex",
        justifyContent: "flex-end",
        background: "rgba(11, 17, 27, 0.42)",
      }}
    >
      <AriaModal
        style={{
          width: typeof size === "number" ? `${size}px` : size,
          maxWidth: "94vw",
          height: "100%",
          background: "var(--wb-canvas)",
          borderLeft: "1px solid var(--wb-line)",
          boxShadow: "var(--wb-shadow)",
          display: "flex",
          flexDirection: "column",
          outline: "none",
        }}
      >
        <AriaDialog style={{ display: "flex", flexDirection: "column", height: "100%", outline: "none" }}>
          <div
            style={{
              padding: "14px 18px",
              borderBottom: "1px solid var(--wb-line)",
              display: "flex",
              alignItems: "center",
              justifyContent: "space-between",
              gap: 12,
            }}
          >
            <AriaHeading slot="title" style={{ margin: 0, fontSize: 16, fontWeight: 600 }}>
              {title}
            </AriaHeading>
            <button
              type="button"
              aria-label="关闭抽屉"
              onClick={onClose}
              style={{ border: 0, background: "transparent", color: "var(--wb-text-2)", cursor: "pointer" }}
            >
              <X size={16} />
            </button>
          </div>
          <div style={{ flex: 1, overflowY: "auto", padding: 18 }}>{children}</div>
        </AriaDialog>
      </AriaModal>
    </AriaModalOverlay>
  );
}

export function Popover({
  content,
  children,
}: {
  content: ReactNode;
  children: ReactNode;
  placement?: string;
}) {
  const [open, setOpen] = useState(false);
  const ref = useRef<HTMLDivElement>(null);

  useEffect(() => {
    if (!open) return;
    const onDoc = (e: MouseEvent) => {
      if (ref.current && !ref.current.contains(e.target as Node)) setOpen(false);
    };
    const onKey = (e: KeyboardEvent) => {
      if (e.key === "Escape") setOpen(false);
    };
    document.addEventListener("mousedown", onDoc);
    document.addEventListener("keydown", onKey);
    return () => {
      document.removeEventListener("mousedown", onDoc);
      document.removeEventListener("keydown", onKey);
    };
  }, [open]);

  return (
    <div ref={ref} style={{ position: "relative", display: "inline-flex" }}>
      <div onClick={() => setOpen((v) => !v)}>{children}</div>
      {open && (
        <div
          role="dialog"
          style={{
            position: "absolute",
            right: 0,
            top: "calc(100% + 6px)",
            zIndex: 75,
            minWidth: 280,
            background: "var(--wb-canvas)",
            border: "1px solid var(--wb-line)",
            borderRadius: "var(--wb-radius-lg)",
            boxShadow: "var(--wb-shadow)",
          }}
        >
          {content}
        </div>
      )}
    </div>
  );
}

export interface TabProps {
  id: string;
  title: ReactNode;
  panel?: ReactNode;
}

export function Tab(_props: TabProps) {
  return null;
}

export function Tabs({
  id,
  selectedTabId,
  onChange,
  renderActiveTabPanelOnly,
  children,
}: {
  id?: string;
  selectedTabId?: string;
  onChange?: (next: string) => void;
  renderActiveTabPanelOnly?: boolean;
  children?: ReactNode;
  large?: boolean;
}) {
  void renderActiveTabPanelOnly;
  const tabs: TabProps[] = [];
  Children.forEach(children, (child) => {
    if (isValidElement(child)) {
      const p = (child as ReactElement<TabProps>).props;
      if (p && p.id) tabs.push(p);
    }
  });
  const [internalId, setInternalId] = useState(tabs[0]?.id || "");
  const activeId = selectedTabId ?? internalId;
  const activeTab = tabs.find((t) => t.id === activeId) ?? tabs[0];

  return (
    <div data-tabs-id={id}>
      <div
        role="tablist"
        style={{
          display: "flex",
          gap: 18,
          borderBottom: "1px solid var(--wb-line)",
          marginBottom: 14,
        }}
      >
        {tabs.map((tab) => {
          const active = tab.id === activeTab?.id;
          return (
            <button
              key={tab.id}
              type="button"
              role="tab"
              aria-selected={active}
              onClick={() => {
                setInternalId(tab.id);
                onChange?.(tab.id);
              }}
              style={{
                height: 36,
                border: 0,
                borderBottom: active ? "2px solid var(--wb-accent)" : "2px solid transparent",
                background: "transparent",
                color: active ? "var(--wb-accent)" : "var(--wb-text-2)",
                fontWeight: active ? 600 : 400,
                fontSize: 13,
                cursor: "pointer",
                marginBottom: -1,
              }}
            >
              {tab.title}
            </button>
          );
        })}
      </div>
      {activeTab?.panel && <div role="tabpanel">{activeTab.panel}</div>}
    </div>
  );
}

/* ============================================================================
   Signature Enterprise Workbench Ledger Components
   ============================================================================ */

export interface FormulaLedgerRowProps {
  inboundQty?: number | null;
  inboundUnit?: string;
  consumptionQty?: number | null;
  consumptionUnit?: string;
  diffQty?: number | null;
  conclusion: string;
  batchNo: string;
}

function formatQtyOrBlank(val?: number | null, unit = ""): string {
  if (val === null || val === undefined || Number.isNaN(val)) return "空白";
  return `${val.toLocaleString()}${unit ? ` ${unit}` : ""}`;
}

export function FormulaLedgerRow({
  inboundQty,
  inboundUnit = "",
  consumptionQty,
  consumptionUnit = "",
  diffQty,
  conclusion,
  batchNo,
}: FormulaLedgerRowProps) {
  const isUnable = conclusion === "UNABLE_TO_RECONCILE";
  const isMatched = conclusion === "MATCHED";
  const diffDisplay = isUnable
    ? "无法核对"
    : diffQty === null || diffQty === undefined
      ? "空白"
      : `${diffQty > 0 ? "+" : ""}${diffQty.toLocaleString()}${inboundUnit ? ` ${inboundUnit}` : ""}`;

  return (
    <div className="wb-formula-row" data-testid={`formula-ledger-row-${batchNo}`}>
      <div className="wb-formula-term">
        <span className="wb-formula-label">入库合计</span>
        <span className="wb-formula-value" data-testid="formula-inbound">
          {formatQtyOrBlank(inboundQty, inboundUnit)}
        </span>
      </div>
      <span className="wb-formula-op" aria-hidden="true">
        −
      </span>
      <div className="wb-formula-term">
        <span className="wb-formula-label">耗用合计</span>
        <span className="wb-formula-value" data-testid="formula-consumption">
          {formatQtyOrBlank(consumptionQty, consumptionUnit)}
        </span>
      </div>
      <span className="wb-formula-op" aria-hidden="true">
        =
      </span>
      <div className="wb-formula-term">
        <span className="wb-formula-label">差异（批号 {batchNo}）</span>
        <span
          className={`wb-formula-value wb-formula-diff ${isMatched ? "matched" : ""}`}
          style={{
            color: isMatched ? "var(--wb-ok)" : isUnable ? "var(--wb-warn)" : "var(--wb-danger)",
          }}
          data-testid="formula-diff"
        >
          {diffDisplay}
        </span>
      </div>
    </div>
  );
}

export function CellCoordinateBadge({
  fileName,
  sheetName,
  cellRef,
  expired = false,
  onLocate,
}: {
  fileName: string;
  sheetName: string;
  cellRef: string;
  expired?: boolean;
  onLocate?: () => void;
}) {
  return (
    <button
      type="button"
      disabled={expired}
      onClick={() => !expired && onLocate?.()}
      className="wb-coord-badge"
      data-testid={`cell-coord-${cellRef}`}
      title={expired ? "源文件已清理" : `${fileName} / ${sheetName} / ${cellRef}`}
    >
      <FileSpreadsheet size={12} aria-hidden="true" />
      <span>
        {expired ? "源文件已清理" : `${fileName} / ${sheetName} / ${cellRef}`}
      </span>
    </button>
  );
}

export function AnswerComparisonGrid({
  leftTitle,
  leftValue,
  rightTitle,
  rightValue,
  onAdoptRight,
  adoptLabel = "采用新答案",
}: {
  leftTitle: string;
  leftValue: string;
  rightTitle: string;
  rightValue: string;
  onAdoptRight?: () => void;
  adoptLabel?: string;
}) {
  return (
    <div
      data-testid="answer-comparison-grid"
      style={{
        display: "grid",
        gridTemplateColumns: "1fr 1fr",
        gap: 10,
      }}
    >
      <div className="wb-panel" style={{ padding: 10 }}>
        <div style={{ fontSize: 12, fontWeight: 600, color: "var(--wb-text-2)" }}>{leftTitle}</div>
        <div style={{ fontSize: 13, whiteSpace: "pre-wrap" }}>{leftValue || "—"}</div>
      </div>
      <div className="wb-panel" style={{ padding: 10, borderColor: "var(--wb-accent)" }}>
        <div style={{ display: "flex", justifyContent: "space-between", alignItems: "center", gap: 8 }}>
          <span style={{ fontSize: 12, fontWeight: 600, color: "var(--wb-accent)" }}>{rightTitle}</span>
          {onAdoptRight && (
            <Button small intent={Intent.PRIMARY} onClick={onAdoptRight}>
              {adoptLabel}
            </Button>
          )}
        </div>
        <div style={{ fontSize: 13, whiteSpace: "pre-wrap" }}>{rightValue || "—"}</div>
      </div>
    </div>
  );
}

export function EmptyStateView({
  kind,
  title,
  description,
  action,
}: {
  kind: "empty" | "no-results" | "error" | "forbidden";
  title: string;
  description: string;
  action?: ReactNode;
}) {
  const icon =
    kind === "forbidden" ? (
      <Lock size={24} style={{ color: "var(--wb-warn)" }} />
    ) : kind === "error" ? (
      <AlertCircle size={24} style={{ color: "var(--wb-danger)" }} />
    ) : (
      <Inbox size={24} style={{ color: "var(--wb-text-3)" }} />
    );

  return (
    <div style={{ display: "flex", flexDirection: "column", alignItems: "center", textAlign: "center", padding: "36px 20px", gap: 8 }}>
      {icon}
      <div style={{ fontSize: 14, fontWeight: 600 }}>{title}</div>
      <div style={{ fontSize: 13, color: "var(--wb-text-2)", maxWidth: 420 }}>{description}</div>
      {action && <div style={{ marginTop: 8 }}>{action}</div>}
    </div>
  );
}

export function SessionExpiredDialog({
  open,
  onSignIn,
}: {
  open: boolean;
  onSignIn: () => void;
}) {
  return (
    <AriaModalOverlay
      isOpen={open}
      isDismissable={false}
      isKeyboardDismissDisabled
      style={{
        position: "fixed",
        inset: 0,
        zIndex: 95,
        display: "flex",
        alignItems: "center",
        justifyContent: "center",
        background: "rgba(11, 17, 27, 0.55)",
      }}
    >
      <AriaModal
        style={{
          width: 440,
          maxWidth: "94vw",
          borderRadius: "var(--wb-radius-lg)",
          background: "var(--wb-canvas)",
          border: "1px solid var(--wb-line)",
          boxShadow: "var(--wb-shadow)",
          outline: "none",
        }}
      >
        <AriaDialog style={{ padding: 20, display: "flex", flexDirection: "column", gap: 12, outline: "none" }} data-testid="wb-session-expired-dialog">
          <AriaHeading slot="title" style={{ margin: 0, fontSize: 16, fontWeight: 600 }}>
            登录会话已过期 / Session Expired
          </AriaHeading>
          <p style={{ margin: 0, color: "var(--wb-text-2)", fontSize: 13 }}>
            您当前正在审核的条目与已填写意见均已保留。请重新登录后继续提交。
          </p>
          <div style={{ display: "flex", justifyContent: "flex-end" }}>
            <Button intent={Intent.PRIMARY} onClick={onSignIn}>
              重新登录 / Sign in again
            </Button>
          </div>
        </AriaDialog>
      </AriaModal>
    </AriaModalOverlay>
  );
}

export { Check };
