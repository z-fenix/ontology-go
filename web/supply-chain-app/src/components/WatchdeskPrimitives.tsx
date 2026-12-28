import {
  Children,
  isValidElement,
  useState,
  type ChangeEvent,
  type CSSProperties,
  type InputHTMLAttributes,
  type ReactElement,
  type ReactNode,
  type SelectHTMLAttributes,
} from "react";
import {
  Button as AriaButton,
  Dialog as AriaDialog,
  Heading as AriaHeading,
  Modal as AriaModal,
  ModalOverlay as AriaModalOverlay,
} from "react-aria-components";
import {
  Activity,
  AlertCircle,
  AlertTriangle,
  ArrowRight,
  ArrowUp,
  Bell,
  Box,
  Check,
  Crosshair,
  ExternalLink,
  GitBranch,
  GitCompare,
  Globe,
  Inbox,
  Layers,
  Lightbulb,
  List,
  Loader2,
  Lock,
  LogIn,
  LogOut,
  Maximize2,
  Network,
  Plane,
  Play,
  RefreshCw,
  Search,
  ShieldCheck,
  Sparkles,
  Trash2,
  Wrench,
  X,
} from "lucide-react";
import type { ResilienceKpisOutput } from "../types";

export enum Intent {
  NONE = "none",
  PRIMARY = "primary",
  SANDBOX = "sandbox",
  SUCCESS = "success",
  WARNING = "warning",
  DANGER = "danger",
}

export function Icon({
  icon,
  size = 14,
  color,
  style,
}: {
  icon?: string | ReactNode;
  size?: number;
  color?: string;
  style?: CSSProperties;
}) {
  if (!icon) return null;
  if (typeof icon !== "string") return <span style={style}>{icon}</span>;
  const props = { size, color, style, "aria-hidden": true as const };
  switch (icon) {
    case "inbox":
      return <Inbox {...props} />;
    case "globe-network":
      return <Globe {...props} />;
    case "graph":
      return <Network {...props} />;
    case "th-list":
      return <List {...props} />;
    case "predictive-analysis":
      return <Sparkles {...props} />;
    case "cube":
    case "cube-add":
      return <Box {...props} />;
    case "wrench":
      return <Wrench {...props} />;
    case "share":
      return <ExternalLink {...props} />;
    case "log-out":
      return <LogOut {...props} />;
    case "log-in":
      return <LogIn {...props} />;
    case "refresh":
      return <RefreshCw {...props} />;
    case "git-branch":
      return <GitBranch {...props} />;
    case "cross":
      return <X {...props} />;
    case "search":
      return <Search {...props} />;
    case "notifications":
      return <Bell {...props} />;
    case "function":
      return <Activity {...props} />;
    case "lightbulb":
      return <Lightbulb {...props} />;
    case "swap-horizontal":
      return <Layers {...props} />;
    case "airplane":
      return <Plane {...props} />;
    case "endorsed":
      return <ShieldCheck {...props} />;
    case "tick":
      return <Check {...props} />;
    case "arrow-up":
      return <ArrowUp {...props} />;
    case "locate":
      return <Crosshair {...props} />;
    case "maximize":
      return <Maximize2 {...props} />;
    case "play":
      return <Play {...props} />;
    case "lock":
      return <Lock {...props} />;
    case "comparison":
      return <GitCompare {...props} />;
    case "trash":
      return <Trash2 {...props} />;
    default:
      return <AlertCircle {...props} />;
  }
}

export function Button({
  children,
  text,
  intent,
  small,
  minimal,
  outlined,
  fill,
  loading,
  disabled,
  icon,
  onClick,
  type = "button",
  className = "",
  style,
  title,
  "data-testid": testId,
}: {
  children?: ReactNode;
  text?: ReactNode;
  intent?: Intent | string;
  small?: boolean;
  minimal?: boolean;
  outlined?: boolean;
  fill?: boolean;
  loading?: boolean;
  disabled?: boolean;
  icon?: string | ReactNode;
  onClick?: () => void;
  type?: "button" | "submit" | "reset";
  className?: string;
  style?: CSSProperties;
  title?: string;
  "data-testid"?: string;
}) {
  const intentCls = intent && intent !== Intent.NONE ? String(intent) : "";
  const cls = [
    "sc-btn",
    intentCls,
    small ? "small" : "",
    minimal ? "minimal" : "",
    outlined ? "outlined" : "",
    className,
  ]
    .filter(Boolean)
    .join(" ");

  return (
    <AriaButton
      type={type}
      isDisabled={Boolean(disabled || loading)}
      onPress={() => onClick?.()}
      className={cls}
      style={{ width: fill ? "100%" : undefined, ...style }}
      aria-label={title}
      data-testid={testId}
    >
      {loading ? <Loader2 size={13} aria-hidden="true" /> : <Icon icon={icon} size={13} />}
      {text ?? children}
    </AriaButton>
  );
}

export function ButtonGroup({ children, style }: { children?: ReactNode; style?: CSSProperties }) {
  return (
    <div style={{ display: "inline-flex", gap: 4, ...style }} role="group">
      {children}
    </div>
  );
}

export function Tag({
  children,
  intent,
  minimal,
  icon,
  onRemove,
  className = "",
  style,
  "data-testid": testId,
}: {
  children?: ReactNode;
  intent?: Intent | string;
  minimal?: boolean;
  icon?: string | ReactNode;
  onRemove?: () => void;
  className?: string;
  style?: CSSProperties;
  "data-testid"?: string;
}) {
  void minimal;
  const intentCls = intent && intent !== Intent.NONE ? String(intent) : "";
  return (
    <span className={`sc-tag ${intentCls} ${className}`} style={style} data-testid={testId}>
      {icon && <Icon icon={icon} size={11} />}
      {children}
      {onRemove && (
        <button
          type="button"
          aria-label="移除标签"
          onClick={onRemove}
          style={{ border: 0, background: "transparent", color: "inherit", cursor: "pointer", padding: 0, display: "inline-flex" }}
        >
          <X size={11} />
        </button>
      )}
    </span>
  );
}

export function Callout({
  title,
  intent,
  icon,
  children,
  style,
}: {
  title?: ReactNode;
  intent?: Intent | string;
  icon?: string | ReactNode;
  children?: ReactNode;
  style?: CSSProperties;
}) {
  const intentCls = intent && intent !== Intent.NONE ? String(intent) : "";
  return (
    <div
      role={intent === Intent.DANGER || intent === Intent.WARNING ? "alert" : "status"}
      className={`sc-callout ${intentCls}`}
      style={style}
    >
      {title && (
        <div style={{ fontWeight: 700, marginBottom: children ? 3 : 0, display: "flex", alignItems: "center", gap: 6 }}>
          {icon && <Icon icon={icon} size={13} />}
          <span>{title}</span>
        </div>
      )}
      <div>{children}</div>
    </div>
  );
}

export function Checkbox({
  label,
  checked,
  onChange,
  style,
}: {
  label?: ReactNode;
  checked?: boolean;
  onChange?: (e: ChangeEvent<HTMLInputElement>) => void;
  style?: CSSProperties;
}) {
  return (
    <label style={{ display: "flex", alignItems: "center", gap: 6, fontSize: 12.5, cursor: "pointer", ...style }}>
      <input
        type="checkbox"
        checked={Boolean(checked)}
        onChange={onChange}
        style={{ width: 14, height: 14, accentColor: "var(--sc-accent)" }}
      />
      <span>{label}</span>
    </label>
  );
}

export function Divider({ style }: { style?: CSSProperties }) {
  return <hr style={{ border: 0, borderTop: "1px solid var(--sc-line)", margin: "8px 0", ...style }} />;
}

export function InputGroup({
  leftIcon,
  fill,
  small,
  style,
  ...rest
}: InputHTMLAttributes<HTMLInputElement> & { leftIcon?: string; fill?: boolean; small?: boolean }) {
  return (
    <div style={{ position: "relative", display: "inline-flex", alignItems: "center", width: fill ? "100%" : undefined }}>
      {leftIcon && (
        <span style={{ position: "absolute", left: 7, color: "var(--sc-text-3)", pointerEvents: "none", display: "inline-flex" }}>
          <Icon icon={leftIcon} size={13} />
        </span>
      )}
      <input
        {...rest}
        className="sc-input"
        style={{
          width: fill ? "100%" : undefined,
          paddingLeft: leftIcon ? 24 : 8,
          height: small ? 26 : 28,
          ...style,
        }}
      />
    </div>
  );
}

export function NumericInput({
  value,
  min,
  max,
  stepSize,
  onValueChange,
  style,
  "aria-label": ariaLabel,
}: {
  value: number;
  min?: number;
  max?: number;
  stepSize?: number;
  majorStepSize?: number;
  size?: string;
  onValueChange: (val: number) => void;
  style?: CSSProperties;
  "aria-label"?: string;
}) {
  return (
    <input
      type="number"
      className="sc-input ct-mono"
      value={value}
      min={min}
      max={max}
      step={stepSize}
      aria-label={ariaLabel}
      onChange={(e) => onValueChange(Number(e.target.value))}
      style={style}
    />
  );
}

export function HTMLSelect({
  fill,
  minimal,
  children,
  style,
  ...rest
}: SelectHTMLAttributes<HTMLSelectElement> & { fill?: boolean; minimal?: boolean }) {
  return (
    <select
      {...rest}
      className="sc-select"
      style={{
        width: fill ? "100%" : undefined,
        height: minimal ? 26 : 28,
        ...style,
      }}
    >
      {children}
    </select>
  );
}

export function HTMLTable({
  children,
  style,
}: {
  children?: ReactNode;
  compact?: boolean;
  striped?: boolean;
  interactive?: boolean;
  style?: CSSProperties;
}) {
  return (
    <table className="sc-table" style={style}>
      {children}
    </table>
  );
}

export function ProgressBar({ value, intent }: { value: number; intent?: Intent; stripes?: boolean; animate?: boolean }) {
  const pct = Math.max(0, Math.min(100, Math.round(value * 100)));
  const bg =
    intent === Intent.DANGER
      ? "var(--sc-danger)"
      : intent === Intent.WARNING
        ? "var(--sc-warn)"
        : intent === Intent.SUCCESS
          ? "var(--sc-ok)"
          : "var(--sc-accent)";
  return (
    <div
      role="progressbar"
      aria-valuenow={pct}
      aria-valuemin={0}
      aria-valuemax={100}
      style={{ height: 6, borderRadius: 2, background: "var(--sc-inset)", overflow: "hidden" }}
    >
      <div style={{ width: `${pct}%`, height: "100%", background: bg }} />
    </div>
  );
}

export function Spinner({ size = 20 }: { size?: number }) {
  return <Loader2 size={size} aria-label="加载中" style={{ color: "var(--sc-accent)" }} />;
}

export function NonIdealState({
  icon,
  title,
  description,
  action,
}: {
  icon?: string;
  title: ReactNode;
  description?: ReactNode;
  action?: ReactNode;
}) {
  return (
    <div style={{ padding: 28, textAlign: "center", color: "var(--sc-text-2)", display: "flex", flexDirection: "column", alignItems: "center", gap: 8 }}>
      {icon && <Icon icon={icon} size={24} />}
      <div style={{ fontWeight: 700, color: "var(--sc-text)" }}>{title}</div>
      {description && <div style={{ fontSize: 12, maxWidth: 380 }}>{description}</div>}
      {action}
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
  children,
}: {
  id?: string;
  selectedTabId?: string;
  onChange?: (next: string) => void;
  children?: ReactNode;
}) {
  const tabs: TabProps[] = [];
  Children.forEach(children, (child) => {
    if (isValidElement(child)) {
      const p = (child as ReactElement<TabProps>).props;
      if (p && p.id) tabs.push(p);
    }
  });
  const [internal, setInternal] = useState(tabs[0]?.id ?? "");
  const activeId = selectedTabId ?? internal;
  const active = tabs.find((t) => t.id === activeId) ?? tabs[0];

  return (
    <div data-tabs-id={id}>
      <div role="tablist" style={{ display: "flex", gap: 14, borderBottom: "1px solid var(--sc-line)", marginBottom: 10 }}>
        {tabs.map((t) => {
          const isAct = t.id === active?.id;
          return (
            <button
              key={t.id}
              type="button"
              role="tab"
              aria-selected={isAct}
              onClick={() => {
                setInternal(t.id);
                onChange?.(t.id);
              }}
              style={{
                height: 32,
                border: 0,
                borderBottom: isAct ? "2px solid var(--sc-accent)" : "2px solid transparent",
                background: "transparent",
                color: isAct ? "var(--sc-accent)" : "var(--sc-text-2)",
                fontWeight: isAct ? 700 : 500,
                fontSize: 12.5,
                cursor: "pointer",
                marginBottom: -1,
              }}
            >
              {t.title}
            </button>
          );
        })}
      </div>
      {active?.panel && <div role="tabpanel">{active.panel}</div>}
    </div>
  );
}

/* ============================================================================
   Signature Operations Watchdesk Components
   ============================================================================ */

export function WatchdeskKpiStrip({
  kpis,
  baselineKpis,
  sandboxActive,
  isEn = false,
}: {
  kpis: ResilienceKpisOutput;
  baselineKpis: ResilienceKpisOutput | null;
  sandboxActive: boolean;
  isEn?: boolean;
}) {
  function renderDelta(base: number, cur: number, unit: string, lowerIsBetter: boolean) {
    if (!sandboxActive || !baselineKpis) return null;
    const diff = Number((cur - base).toFixed(1));
    if (diff === 0) {
      return <span className="ct-kpi-delta flat">{isEn ? "Unchanged" : "持平"}</span>;
    }
    const improved = lowerIsBetter ? diff < 0 : diff > 0;
    const semantic = improved ? (isEn ? "Better" : "变好") : isEn ? "Worse" : "变差";
    const arrow = diff > 0 ? "↑" : "↓";
    return (
      <span className={`ct-kpi-delta ${improved ? "good" : "bad"}`} data-testid="kpi-delta-badge">
        {arrow} {diff > 0 ? `+${diff}` : diff}
        {unit} {semantic}
      </span>
    );
  }

  return (
    <div className="ct-kpi-strip" data-testid="watchdesk-kpi-strip">
      <div className="ct-kpi">
        <div className="ct-kpi-label">{isEn ? "Network Fill Rate" : "网络履约率"}</div>
        <div className="ct-kpi-val">
          <span>{kpis.networkFillRatePct.toFixed(1)}%</span>
          {baselineKpis && renderDelta(baselineKpis.networkFillRatePct, kpis.networkFillRatePct, "%", false)}
        </div>
      </div>

      <div className="ct-kpi">
        <div className="ct-kpi-label">{isEn ? "Orders At Risk" : "风险订单"}</div>
        <div className="ct-kpi-val" style={{ color: kpis.atRiskOrders > 0 ? "var(--sc-danger)" : "var(--sc-ok)" }}>
          <span>
            {kpis.atRiskOrders} / {kpis.totalOrders}
          </span>
          {baselineKpis && renderDelta(baselineKpis.atRiskOrders, kpis.atRiskOrders, "", true)}
        </div>
      </div>

      <div className="ct-kpi">
        <div className="ct-kpi-label">{isEn ? "Open / Critical Alerts" : "待处 / 严重告警"}</div>
        <div className="ct-kpi-val">
          <span>
            {kpis.openAlerts} ({kpis.criticalAlerts})
          </span>
          {baselineKpis && renderDelta(baselineKpis.openAlerts, kpis.openAlerts, "", true)}
        </div>
      </div>

      <div className="ct-kpi">
        <div className="ct-kpi-label">{isEn ? "Avg Shipment Delay" : "平均运单延误"}</div>
        <div className="ct-kpi-val">
          <span>{kpis.avgDelayHours.toFixed(1)}h</span>
          {baselineKpis && renderDelta(baselineKpis.avgDelayHours, kpis.avgDelayHours, "h", true)}
        </div>
      </div>

      <div className="ct-kpi">
        <div className="ct-kpi-label">{isEn ? "Revenue At Risk" : "受影响金额"}</div>
        <div className="ct-kpi-val" style={{ color: kpis.totalRevenueAtRiskUsd > 0 ? "var(--sc-warn)" : "var(--sc-ok)" }}>
          <span>${(kpis.totalRevenueAtRiskUsd / 1_000_000).toFixed(2)}M</span>
          {baselineKpis &&
            renderDelta(
              Number((baselineKpis.totalRevenueAtRiskUsd / 1_000_000).toFixed(2)),
              Number((kpis.totalRevenueAtRiskUsd / 1_000_000).toFixed(2)),
              "M",
              true,
            )}
        </div>
      </div>
    </div>
  );
}

export function SandboxComparisonValue({
  baselineValue,
  sandboxValue,
  redacted = false,
}: {
  baselineValue: string;
  sandboxValue?: string;
  redacted?: boolean;
}) {
  if (redacted) {
    return (
      <Tag intent={Intent.WARNING} icon="lock" data-testid="redacted-value">
        已脱敏
      </Tag>
    );
  }
  if (sandboxValue !== undefined && sandboxValue !== baselineValue) {
    return (
      <span className="sc-sandbox-val" data-testid="sandbox-comparison-value">
        <span style={{ color: "var(--sc-text-3)", textDecoration: "line-through" }}>{baselineValue}</span>
        <span aria-hidden="true">→</span>
        <strong style={{ color: "var(--sc-sandbox)" }}>{sandboxValue}</strong>
      </span>
    );
  }
  return <span className="ct-mono">{baselineValue}</span>;
}

export interface DisruptionChainNode {
  id: string;
  kindLabel: string;
  title: string;
  delayHours?: number;
  bottleneck?: boolean;
  restricted?: boolean;
}

export function SupplyDisruptionChain({
  nodes,
  upstreamRestricted = false,
}: {
  nodes: DisruptionChainNode[];
  upstreamRestricted?: boolean;
}) {
  const [expanded, setExpanded] = useState(false);

  const effectiveNodes: DisruptionChainNode[] = upstreamRestricted
    ? [{ id: "restricted-upstream", kindLabel: "上游节点", title: "无权查看上游", restricted: true }, ...nodes]
    : nodes;

  const shouldCollapse = !expanded && effectiveNodes.length > 6;
  const visibleNodes = shouldCollapse
    ? [...effectiveNodes.slice(0, 2), ...effectiveNodes.slice(-2)]
    : effectiveNodes;
  const hiddenCount = shouldCollapse ? effectiveNodes.length - 4 : 0;

  return (
    <div className="sc-chain-strip" data-testid="supply-disruption-chain">
      {visibleNodes.map((node, idx) => (
        <div key={node.id} style={{ display: "inline-flex", alignItems: "center", gap: 6 }}>
          {shouldCollapse && idx === 2 && (
            <>
              <button
                type="button"
                className="sc-btn small"
                onClick={() => setExpanded(true)}
                data-testid="expand-chain-btn"
              >
                +{hiddenCount} 个中间节点
              </button>
              <ArrowRight size={13} aria-hidden="true" style={{ color: "var(--sc-text-3)" }} />
            </>
          )}
          <div
            className={`sc-chain-node ${node.bottleneck ? "bottleneck" : ""} ${node.restricted ? "restricted" : ""}`}
            data-testid={`chain-node-${node.id}`}
          >
            <div style={{ display: "flex", justifyContent: "space-between", alignItems: "center", gap: 6 }}>
              <span style={{ fontSize: 10.5, fontWeight: 700, color: "var(--sc-text-2)" }}>{node.kindLabel}</span>
              {node.delayHours !== undefined && node.delayHours > 0 && (
                <span className="ct-mono" style={{ fontSize: 10.5, fontWeight: 700, color: "var(--sc-danger)" }}>
                  +{node.delayHours}h
                </span>
              )}
            </div>
            <div style={{ fontSize: 12, fontWeight: 600, whiteSpace: "nowrap" }}>{node.title}</div>
          </div>
          {idx < visibleNodes.length - 1 && (
            <ArrowRight size={13} aria-hidden="true" style={{ color: "var(--sc-text-3)", flexShrink: 0 }} />
          )}
        </div>
      ))}
    </div>
  );
}

export function InventorySafetyBar({ available, safetyStock }: { available: number; safetyStock: number }) {
  const ratio = safetyStock > 0 ? available / safetyStock : 1;
  const pct = Math.min(100, Math.max(4, Math.round(ratio * 100)));
  const color = ratio < 0.4 ? "var(--sc-danger)" : ratio < 1 ? "var(--sc-warn)" : "var(--sc-ok)";
  const label = ratio < 0.4 ? "严重告急" : ratio < 1 ? "低于安全线" : "安全充足";

  return (
    <div style={{ display: "flex", alignItems: "center", gap: 8, minWidth: 150 }}>
      <div style={{ flex: 1, height: 6, background: "var(--sc-inset)", borderRadius: 2, overflow: "hidden" }}>
        <div style={{ width: `${pct}%`, height: "100%", background: color }} />
      </div>
      <span className="ct-mono" style={{ fontSize: 11, color, fontWeight: 600 }}>
        {label}
      </span>
    </div>
  );
}

export function SessionExpiredDialog({ open, onSignIn }: { open: boolean; onSignIn: () => void }) {
  return (
    <AriaModalOverlay isOpen={open} className="sc-modal-overlay">
      <AriaModal className="sc-modal" data-testid="sc-session-expired-dialog">
        <AriaDialog className="sc-dialog" role="alertdialog">
          <AriaHeading slot="title" style={{ margin: 0, fontSize: 16, fontWeight: 700, display: "flex", alignItems: "center", gap: 8 }}>
            <AlertTriangle size={16} style={{ color: "var(--sc-warn)" }} />
            <span>登录会话已过期 / Session Expired</span>
          </AriaHeading>
          <p className="ct-muted" style={{ margin: 0 }}>
            当前认证会话已结束。页面中的沙箱状态与筛选条件已原地保留，重新登录后即可继续操作。
          </p>
          <div style={{ display: "flex", justifyContent: "flex-end" }}>
            <Button intent={Intent.PRIMARY} icon="log-in" onClick={onSignIn}>
              重新登录 SSO
            </Button>
          </div>
        </AriaDialog>
      </AriaModal>
    </AriaModalOverlay>
  );
}
