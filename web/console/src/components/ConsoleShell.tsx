import {
  Activity,
  BarChart3,
  Bell,
  BookOpen,
  Box,
  CheckCheck,
  Code2,
  Compass,
  Database,
  ExternalLink,
  FileText,
  GitBranch,
  GitPullRequestDraft,
  Globe,
  Layers,
  LayoutDashboard,
  LayoutGrid,
  LogIn,
  LogOut,
  Moon,
  Package,
  RefreshCw,
  Search,
  Share2,
  ShieldCheck,
  Sparkles,
  Sun,
  UserCheck,
  Workflow,
} from "lucide-react";
import { useEffect, useMemo, useRef, useState, type ReactNode } from "react";
import { useTranslation } from "react-i18next";
import type { SessionConfig } from "../api";
import { Badge, Button, useTheme } from "../design-system";
import { getCurrentLocale, setAppLocale } from "../i18n";
import { resolveLabel, resolveOntologyName, resolveSensitivityLabel } from "../i18n/ontology";
import { IAM_PUBLIC_URL } from "../oidc";
import type { BranchRecord, CompiledOntology, NotificationInboxItem, OntologySummary, ScenarioMeta } from "../types";

export type ConsolePageKey =
  | "overview"
  | "ontology-manager"
  | "model-studio"
  | "pipeline-builder"
  | "function-hosting"
  | "workshop"
  | "quiver"
  | "reports"
  | "packages"
  | "developer-console"
  | "object-explorer"
  | "media-sets"
  | "vertex"
  | "agent-studio"
  | "compliance-governance"
  | "iam-console"
  | "notifications"
  | "platform-monitor";

interface NavMeta {
  key: ConsolePageKey;
  domainKey: "groupOverview" | "groupModeling" | "groupStudio";
  labelKey: string;
  descKey: string;
  icon: ReactNode;
}

const NAV_ITEMS: NavMeta[] = [
  { key: "overview", domainKey: "groupOverview", labelKey: "nav.overview", descKey: "nav.overviewDesc", icon: <LayoutGrid size={16} /> },
  { key: "workshop", domainKey: "groupOverview", labelKey: "nav.workshop", descKey: "nav.workshopDesc", icon: <LayoutDashboard size={16} /> },
  { key: "quiver", domainKey: "groupOverview", labelKey: "nav.quiver", descKey: "nav.quiverDesc", icon: <BarChart3 size={16} /> },
  { key: "reports", domainKey: "groupOverview", labelKey: "nav.reports", descKey: "nav.reportsDesc", icon: <BookOpen size={16} /> },
  { key: "ontology-manager", domainKey: "groupModeling", labelKey: "nav.ontology", descKey: "nav.ontologyDesc", icon: <Share2 size={16} /> },
  { key: "model-studio", domainKey: "groupModeling", labelKey: "nav.studio", descKey: "nav.studioDesc", icon: <GitPullRequestDraft size={16} /> },
  { key: "pipeline-builder", domainKey: "groupModeling", labelKey: "nav.pipelineBuilder", descKey: "nav.pipelineBuilderDesc", icon: <Workflow size={16} /> },
  { key: "function-hosting", domainKey: "groupModeling", labelKey: "nav.functionHosting", descKey: "nav.functionHostingDesc", icon: <Box size={16} /> },
  { key: "packages", domainKey: "groupModeling", labelKey: "nav.packages", descKey: "nav.packagesDesc", icon: <Package size={16} /> },
  { key: "developer-console", domainKey: "groupModeling", labelKey: "nav.developer", descKey: "nav.developerDesc", icon: <Code2 size={16} /> },
  { key: "object-explorer", domainKey: "groupModeling", labelKey: "nav.explorer", descKey: "nav.explorerDesc", icon: <Database size={16} /> },
  { key: "media-sets", domainKey: "groupModeling", labelKey: "nav.mediaSets", descKey: "nav.mediaSetsDesc", icon: <FileText size={16} /> },
  { key: "vertex", domainKey: "groupModeling", labelKey: "nav.graph", descKey: "nav.graphDesc", icon: <GitBranch size={16} /> },
  { key: "agent-studio", domainKey: "groupStudio", labelKey: "nav.agent", descKey: "nav.agentDesc", icon: <Sparkles size={16} /> },
  { key: "compliance-governance", domainKey: "groupStudio", labelKey: "nav.compliance", descKey: "nav.complianceDesc", icon: <Compass size={16} /> },
  { key: "iam-console", domainKey: "groupStudio", labelKey: "nav.iam", descKey: "nav.iamDesc", icon: <ShieldCheck size={16} /> },
  { key: "notifications", domainKey: "groupStudio", labelKey: "nav.notifications", descKey: "nav.notificationsDesc", icon: <Bell size={16} /> },
  { key: "platform-monitor", domainKey: "groupStudio", labelKey: "nav.monitor", descKey: "nav.monitorDesc", icon: <Activity size={16} /> },
];

const DEMO_PERSONAS = [
  { username: "alice", zh: "Alice · 平台管理员", en: "Alice · Platform Admin", clearance: "RESTRICTED" },
  { username: "bob", zh: "Bob · 供应链运营", en: "Bob · Supply Chain Ops", clearance: "CONFIDENTIAL" },
  { username: "finance_zhang", zh: "张敏 · 财务审批", en: "Zhang Min · Finance Approver", clearance: "CONFIDENTIAL" },
  { username: "engineer_li", zh: "李工 · 航材工程师", en: "Engineer Li · MRO Specialist", clearance: "INTERNAL" },
  { username: "li_wen", zh: "李文 · 企业工作台", en: "Li Wen · Workbench User", clearance: "INTERNAL" },
];

export interface ConsoleShellProps {
  activePage: ConsolePageKey;
  onSelectPage: (page: ConsolePageKey) => void;
  session: SessionConfig;
  userClearance?: string;
  userDisplayName?: string;
  userOrgId?: string;
  userMarkings?: string[];
  onUpdateSession: (next: SessionConfig) => void;
  onSignInSSO: () => void;
  onLogoutSSO: () => void;
  /** Missing where the demo accounts cannot be used. */
  onSwitchDemoUser?: (username: string) => void;
  ontologies: OntologySummary[];
  branches?: BranchRecord[];
  openProposalsCount?: number;
  compiled: CompiledOntology | null;
  scenarios: ScenarioMeta[];
  pendingApprovals: number;
  unreadNotifications?: number;
  recentNotifications?: NotificationInboxItem[];
  onOpenNotification?: (item: NotificationInboxItem) => void;
  onMarkAllNotificationsRead?: () => void;
  /** How many services answered the last health probe; null until there has been one. */
  serviceHealth: { ok: number; total: number } | null;
  loading: boolean;
  onReload: () => void;
  onQuickSelectObjectType?: (otApiName: string) => void;
  canOpenPortal?: boolean;
  onOpenPortal?: () => void;
  children: ReactNode;
}

export function ConsoleShell({
  activePage,
  onSelectPage,
  session,
  userClearance,
  userDisplayName,
  userOrgId = "default",
  userMarkings = [],
  onUpdateSession,
  onSignInSSO,
  onLogoutSSO,
  onSwitchDemoUser,
  ontologies,
  branches = [],
  openProposalsCount = 0,
  compiled,
  scenarios,
  pendingApprovals,
  unreadNotifications = 0,
  recentNotifications = [],
  onOpenNotification,
  onMarkAllNotificationsRead,
  serviceHealth,
  loading,
  onReload,
  onQuickSelectObjectType,
  canOpenPortal,
  onOpenPortal,
  children,
}: ConsoleShellProps) {
  const { t } = useTranslation();
  const locale = getCurrentLocale();
  const isEn = locale === "en-US";
  const { theme, toggleTheme } = useTheme();
  const [cmdkOpen, setCmdkOpen] = useState(false);
  const [cmdkQuery, setCmdkQuery] = useState("");
  const [userMenuOpen, setUserMenuOpen] = useState(false);
  const [bellOpen, setBellOpen] = useState(false);
  const userMenuRef = useRef<HTMLDivElement>(null);
  const bellRef = useRef<HTMLDivElement>(null);
  const cmdkInputRef = useRef<HTMLInputElement>(null);

  const currentNav = NAV_ITEMS.find((n) => n.key === activePage) ?? NAV_ITEMS[0];
  const activeScenario = scenarios.find((s) => s.scenarioId === session.scenarioId) ?? null;
  const activeBranch = (session.branch || "main").trim() || "main";
  const isNonMainBranch = activeBranch !== "main";
  const openBranches = useMemo(() => branches.filter((b) => b.status === "OPEN"), [branches]);

  useEffect(() => {
    const onKeyDown = (e: KeyboardEvent) => {
      if ((e.metaKey || e.ctrlKey) && e.key.toLowerCase() === "k") {
        e.preventDefault();
        setCmdkOpen((open) => !open);
      } else if (e.key === "Escape") {
        setCmdkOpen(false);
        setUserMenuOpen(false);
        setBellOpen(false);
      }
    };
    window.addEventListener("keydown", onKeyDown);
    return () => window.removeEventListener("keydown", onKeyDown);
  }, []);

  useEffect(() => {
    if (cmdkOpen) {
      setCmdkQuery("");
      window.setTimeout(() => cmdkInputRef.current?.focus(), 30);
    }
  }, [cmdkOpen]);

  useEffect(() => {
    if (!userMenuOpen && !bellOpen) return;
    const onDocClick = (e: MouseEvent) => {
      if (userMenuRef.current && !userMenuRef.current.contains(e.target as Node)) {
        setUserMenuOpen(false);
      }
      if (bellRef.current && !bellRef.current.contains(e.target as Node)) {
        setBellOpen(false);
      }
    };
    document.addEventListener("mousedown", onDocClick);
    return () => document.removeEventListener("mousedown", onDocClick);
  }, [userMenuOpen, bellOpen]);

  const cmdkResults = useMemo(() => {
    const q = cmdkQuery.trim().toLowerCase();
    const entries: Array<{
      id: string;
      group: string;
      badge: string;
      badgeTone: "blue" | "green" | "amber" | "ai" | "neutral";
      title: string;
      subtitle: string;
      run: () => void;
    }> = [];

    for (const item of NAV_ITEMS) {
      const lbl = t(item.labelKey);
      const desc = t(item.descKey);
      if (!q || lbl.toLowerCase().includes(q) || desc.toLowerCase().includes(q) || item.key.includes(q)) {
        entries.push({
          id: `page:${item.key}`,
          group: t("nav.commandHintNavigate"),
          badge: isEn ? "Page" : "页面",
          badgeTone: "blue",
          title: lbl,
          subtitle: desc,
          run: () => onSelectPage(item.key),
        });
      }
    }

    for (const ont of ontologies) {
      const display = resolveOntologyName(ont.apiName, ont.displayName, compiled?.apiName === ont.apiName ? compiled.i18n : undefined, locale);
      if (!q || ont.apiName.toLowerCase().includes(q) || display.toLowerCase().includes(q)) {
        entries.push({
          id: `ont:${ont.apiName}`,
          group: t("nav.commandHintOntology"),
          badge: `v${ont.activeVersion ?? "?"}`,
          badgeTone: "ai",
          title: display,
          subtitle: isEn ? `Switch workspace domain to ${ont.apiName}` : `切换当前控制台治理域至 ${ont.apiName}`,
          run: () => onUpdateSession({ ...session, ontology: ont.apiName, scenarioId: "" }),
        });
      }
    }

    if (compiled) {
      for (const ot of Object.values(compiled.objectTypes)) {
        if (ot.virtual) continue;
        const lbl = resolveLabel(ot, locale, ot.apiName);
        if (!q || ot.apiName.toLowerCase().includes(q) || lbl.toLowerCase().includes(q)) {
          entries.push({
            id: `ot:${ot.apiName}`,
            group: t("nav.commandHintObject"),
            badge: isEn ? "Object" : "对象",
            badgeTone: "green",
            title: lbl,
            subtitle: isEn ? `${ot.apiName} · PK ${ot.primaryKey}` : `${ot.apiName} · 主键 ${ot.primaryKey} · 在数据浏览器打开`,
            run: () => {
              onQuickSelectObjectType?.(ot.apiName);
              onSelectPage("object-explorer");
            },
          });
        }
      }
    }

    if (!q || "language lang 中文 english 切换语言".includes(q)) {
      entries.push({
        id: "cmd:lang",
        group: isEn ? "System" : "系统指令",
        badge: isEn ? "中文" : "EN",
        badgeTone: "blue",
        title: isEn ? "Switch Language to 简体中文" : "Switch Language to English (en-US)",
        subtitle: isEn ? "Live bilingual toggle for console & ontology metadata" : "实时切换控制台与本体元数据语言并同步后端请求头",
        run: () => setAppLocale(isEn ? "zh-CN" : "en-US"),
      });
    }

    if (!q || "深色浅色主题theme dark light".includes(q)) {
      entries.push({
        id: "cmd:theme",
        group: isEn ? "System" : "系统指令",
        badge: isEn ? "Theme" : "主题",
        badgeTone: "neutral",
        title: theme === "dark" ? (isEn ? "Switch to Light Theme" : "切换至浅色主题") : isEn ? "Switch to Dark Theme" : "切换至深色主题",
        subtitle: isEn ? "Toggle console appearance and remember preference" : "实时切换控制台视觉主题并记住偏好",
        run: toggleTheme,
      });
    }

    if (!q || "sso iam 账户登录8087 account".includes(q)) {
      entries.push({
        id: "cmd:sso",
        group: isEn ? "System" : "系统指令",
        badge: "SSO",
        badgeTone: "amber",
        title: `${t("nav.accountCenter")} (:8087)`,
        subtitle: isEn ? "Manage OIDC sessions, TOTP MFA, and Personal Access Tokens" : "管理 OIDC 会话、MFA 绑定与个人访问令牌",
        run: () => window.open(`${IAM_PUBLIC_URL}/account?lang=${locale}`, "_blank", "noopener,noreferrer"),
      });
    }

    return entries.slice(0, 14);
  }, [cmdkQuery, ontologies, compiled, session, theme, toggleTheme, onSelectPage, onUpdateSession, onQuickSelectObjectType, t, locale, isEn]);

  const domainKeys: Array<"groupOverview" | "groupModeling" | "groupStudio"> = [
    "groupOverview",
    "groupModeling",
    "groupStudio",
  ];
  const initials = (session.actor || "U").slice(0, 2).toUpperCase();
  const clearanceTone =
    userClearance === "RESTRICTED" || userClearance === "TOP_SECRET"
      ? "red"
      : userClearance === "CONFIDENTIAL"
        ? "amber"
        : "blue";
  const localizedClearance = resolveSensitivityLabel(userClearance || "INTERNAL", locale);

  return (
    <div className="flex h-screen overflow-hidden" style={{ background: "var(--bg-canvas)", color: "var(--text-primary)" }}>
      {/* LEFT SIDEBAR */}
      <aside
        className="w-[232px] shrink-0 flex flex-col select-none"
        style={{ background: "var(--bg-sidebar)", borderRight: "1px solid var(--border-subtle)" }}
      >
        <div
          className="h-[52px] px-4 flex items-center gap-2.5 shrink-0"
          style={{ borderBottom: "1px solid var(--border-subtle)" }}
        >
          <div
            className="flex h-7 w-7 items-center justify-center rounded-[7px] text-white shrink-0"
            style={{ background: "var(--accent)", boxShadow: "0 2px 6px rgba(37, 99, 235, 0.28)" }}
          >
            <Layers size={15} strokeWidth={2.2} />
          </div>
          <div className="min-w-0">
            <div className="text-[14px] font-bold tracking-tight leading-tight truncate">
              {isEn ? "Ontology Console" : "Ontology 控制台"}
            </div>
            <div className="text-[10.5px] font-mono-num truncate" style={{ color: "var(--text-muted)" }}>
              {t("common.brandSub")} · v1.0
            </div>
          </div>
        </div>

        <nav className="flex-1 overflow-y-auto px-2.5 py-3 flex flex-col gap-4">
          {domainKeys.map((dk) => (
            <div key={dk}>
              <div className="px-2.5 pb-1.5 text-[11px] font-semibold tracking-wide" style={{ color: "var(--text-faint)" }}>
                {t(`nav.${dk}`)}
              </div>
              <div className="flex flex-col gap-0.5">
                {NAV_ITEMS.filter((n) => n.domainKey === dk).map((item) => {
                  const active = item.key === activePage;
                  return (
                    <button
                      key={item.key}
                      type="button"
                      onClick={() => onSelectPage(item.key)}
                      className="flex items-center gap-2.5 w-full rounded-[8px] px-2.5 py-2 text-[13px] border text-left transition-colors cursor-pointer"
                      style={
                        active
                          ? {
                              background: "var(--accent-soft)",
                              color: "var(--accent-text)",
                              borderColor: "var(--accent-border)",
                              fontWeight: 600,
                            }
                          : {
                              background: "transparent",
                              color: "var(--text-secondary)",
                              borderColor: "transparent",
                              fontWeight: 500,
                            }
                      }
                    >
                      <span style={{ color: active ? "var(--accent)" : "var(--text-muted)" }}>{item.icon}</span>
                      <span className="truncate">{t(item.labelKey)}</span>
                      {item.key === "model-studio" && openProposalsCount > 0 && (
                        <span className="ml-auto">
                          <Badge tone="blue" mono className="px-1.5 py-0 text-[10.5px]">
                            {openProposalsCount}
                          </Badge>
                        </span>
                      )}
                      {item.key === "vertex" && pendingApprovals > 0 && (
                        <span className="ml-auto">
                          <Badge tone="amber" mono className="px-1.5 py-0 text-[10.5px]">
                            {pendingApprovals}
                          </Badge>
                        </span>
                      )}
                      {item.key === "notifications" && unreadNotifications > 0 && (
                        <span className="ml-auto">
                          <Badge tone="red" mono className="px-1.5 py-0 text-[10.5px]">
                            {unreadNotifications > 99 ? "99+" : unreadNotifications}
                          </Badge>
                        </span>
                      )}
                      {item.key === "platform-monitor" && (
                        <span className="ml-auto">
                          <Badge
                            tone={!serviceHealth ? "neutral" : serviceHealth.ok === serviceHealth.total ? "green" : "amber"}
                            mono
                            className="px-1.5 py-0 text-[10.5px]"
                          >
                            {serviceHealth ? `${serviceHealth.ok}/${serviceHealth.total}` : "—"}
                          </Badge>
                        </span>
                      )}
                    </button>
                  );
                })}
              </div>
            </div>
          ))}
        </nav>

        <div className="p-3 flex flex-col gap-2 shrink-0" style={{ borderTop: "1px solid var(--border-subtle)" }}>
          <div
            className="rounded-[8px] border px-2.5 py-2 text-[11.5px]"
            style={{ background: "var(--bg-surface-muted)", borderColor: "var(--border-subtle)" }}
          >
            <div className="flex items-center gap-2 font-semibold" style={{ color: "var(--text-primary)" }}>
              <span className={`pulse-dot ${session.token ? "" : "pulse-dot-amber"}`} />
              <span>
                {session.token
                  ? isEn
                    ? "OpenFGA · OIDC Online"
                    : "OpenFGA · OIDC 运行中"
                  : isEn
                    ? "OIDC SSO Signed Out"
                    : "未登录 OIDC SSO"}
              </span>
            </div>
            <div className="mt-0.5 text-[10.5px] font-mono-num truncate" style={{ color: "var(--text-muted)" }}>
              {isEn ? "RS256 · Unified ReBAC Engine" : "RS256 · 统一关系鉴权底座"}
            </div>
          </div>
          <a
            href={`${IAM_PUBLIC_URL}/account?lang=${locale}`}
            target="_blank"
            rel="noreferrer"
            className="flex items-center justify-between rounded-[8px] border px-2.5 py-1.5 text-[12px] font-medium no-underline transition-colors"
            style={{
              background: "var(--bg-surface)",
              borderColor: "var(--border-subtle)",
              color: "var(--text-secondary)",
            }}
          >
            <span>{t("nav.accountCenter")} (:8087)</span>
            <ExternalLink size={12} style={{ color: "var(--text-muted)" }} />
          </a>
        </div>
      </aside>

      {/* MAIN COLUMN */}
      <div className="flex-1 min-w-0 flex flex-col overflow-hidden">
        <header
          className="h-[52px] px-4 flex items-center justify-between gap-2.5 shrink-0"
          style={{ background: "var(--bg-surface)", borderBottom: "1px solid var(--border-subtle)" }}
        >
          {/* Left: Breadcrumb + Ontology Switcher */}
          <div className="flex items-center gap-2 min-w-0 shrink">
            <div className="flex items-center gap-1.5 text-[13px] min-w-0" style={{ color: "var(--text-muted)" }}>
              <span className="hidden 2xl:inline shrink-0">{t(`nav.${currentNav.domainKey}`)}</span>
              <span className="hidden 2xl:inline shrink-0">/</span>
              <strong className="font-semibold truncate" style={{ color: "var(--text-primary)" }}>
                {t(currentNav.labelKey)}
              </strong>
            </div>

            <div className="h-4 w-px shrink-0" style={{ background: "var(--border-subtle)" }} />

            <div
              className="relative inline-flex items-center gap-1.5 h-[30px] px-2 rounded-[8px] border shrink-0 overflow-hidden max-w-[155px] xl:max-w-[195px]"
              style={{ background: "var(--bg-surface-muted)", borderColor: "var(--border-subtle)" }}
              title={t("nav.switchOntology")}
            >
              <span className="h-2 w-2 rounded-[2px] shrink-0" style={{ background: "var(--accent)" }} />
              <select
                aria-label={t("nav.switchOntology")}
                value={session.ontology}
                onChange={(e) => onUpdateSession({ ...session, ontology: e.target.value, scenarioId: "" })}
                className="bg-transparent border-0 outline-none text-[12px] font-semibold pr-1 cursor-pointer min-w-0 w-full truncate"
                style={{ color: "var(--text-primary)" }}
              >
                {ontologies.length === 0 && (
                  <option value={session.ontology}>
                    {resolveOntologyName(session.ontology, compiled?.displayName, compiled?.i18n, locale)}
                    {compiled ? ` · v${compiled.version}` : ""}
                  </option>
                )}
                {ontologies.map((ont) => {
                  const label = resolveOntologyName(
                    ont.apiName,
                    ont.displayName,
                    compiled?.apiName === ont.apiName ? compiled.i18n : undefined,
                    locale,
                  );
                  const ver = ont.activeVersion ?? (compiled?.apiName === ont.apiName ? compiled.version : 1);
                  return (
                    <option key={ont.apiName} value={ont.apiName}>
                      {label} · v{ver}
                    </option>
                  );
                })}
              </select>
            </div>

            {/* Compact Global Branch Switcher */}
            <div
              className="relative inline-flex items-center gap-1 h-[30px] px-2 rounded-[8px] border shrink-0 overflow-hidden max-w-[175px] xl:max-w-[205px]"
              style={
                isNonMainBranch
                  ? {
                      background: "var(--warning-soft)",
                      borderColor: "var(--warning-border)",
                      color: "var(--warning-text)",
                    }
                  : {
                      background: "var(--bg-surface-muted)",
                      borderColor: "var(--border-subtle)",
                      color: "var(--text-primary)",
                    }
              }
              title={t("nav.switchBranch")}
              data-testid="global-branch-switcher"
            >
              <GitBranch
                size={12}
                className="shrink-0"
                style={{ color: isNonMainBranch ? "var(--warning-text)" : "var(--accent)" }}
              />
              <select
                aria-label={t("nav.switchBranch")}
                data-testid="global-branch-select"
                value={activeBranch}
                onChange={(e) => onUpdateSession({ ...session, branch: e.target.value, scenarioId: "" })}
                className="bg-transparent border-0 outline-none text-[12px] font-semibold font-mono-num pr-1 cursor-pointer min-w-0 w-full truncate"
                style={{ color: isNonMainBranch ? "var(--warning-text)" : "var(--text-primary)" }}
              >
                <option value="main">{t("nav.branchMainOption")}</option>
                {openBranches.map((b) => (
                  <option key={b.name} value={b.name}>
                    {b.name}
                  </option>
                ))}
                {isNonMainBranch && !openBranches.some((b) => b.name === activeBranch) && (
                  <option value={activeBranch}>{activeBranch}</option>
                )}
              </select>
            </div>
          </div>

          {/* Center: Fluid ⌘K Command Palette Trigger on >= xl */}
          <div className="hidden xl:flex flex-1 justify-center min-w-0 px-1">
            <button
              type="button"
              onClick={() => setCmdkOpen(true)}
              className="flex items-center gap-2 w-full max-w-[280px] min-w-[130px] h-8 px-2.5 rounded-[8px] border text-[12.5px] cursor-pointer transition-colors"
              style={{
                background: "var(--bg-surface-muted)",
                borderColor: "var(--border-subtle)",
                color: "var(--text-muted)",
              }}
            >
              <Search size={14} className="shrink-0" />
              <span className="truncate">{t("nav.searchPlaceholder")}</span>
              <span
                className="ml-auto shrink-0 rounded px-1.5 py-0.5 text-[10.5px] font-mono-num border"
                style={{ background: "var(--bg-surface)", borderColor: "var(--border-subtle)" }}
              >
                ⌘K
              </span>
            </button>
          </div>

          {/* Right: Compact ⌘K (< xl) + Scenario Pill + Lang Toggle + Reload + Theme + User Popover */}
          <div className="flex items-center gap-1.5 shrink-0">
            <button
              type="button"
              onClick={() => setCmdkOpen(true)}
              title={`${t("common.search")} (⌘K)`}
              className="flex xl:hidden items-center gap-1 h-8 px-2 rounded-[8px] border text-[12px] cursor-pointer transition-colors shrink-0"
              style={{
                background: "var(--bg-surface-muted)",
                borderColor: "var(--border-subtle)",
                color: "var(--text-secondary)",
              }}
            >
              <Search size={13} />
              <span className="font-mono-num text-[10.5px]">⌘K</span>
            </button>

            <button
              type="button"
              onClick={() => onSelectPage("vertex")}
              className="hidden lg:inline-flex items-center gap-1.5 h-[30px] px-2.5 rounded-full border text-[12px] font-medium cursor-pointer transition-colors whitespace-nowrap shrink-0"
              style={
                activeScenario
                  ? {
                      background: "var(--warning-soft)",
                      borderColor: "var(--warning-border)",
                      color: "var(--warning-text)",
                      fontWeight: 600,
                    }
                  : {
                      background: "var(--bg-surface-muted)",
                      borderColor: "var(--border-subtle)",
                      color: "var(--text-secondary)",
                    }
              }
              title={activeScenario ? `${t("common.scenarioTag")}: ${activeScenario.name}` : t("common.live")}
            >
              <span className={`pulse-dot ${activeScenario ? "pulse-dot-amber" : ""}`} />
              <span className="max-w-[110px] truncate">
                {activeScenario ? `${t("common.scenarioTag")}: ${activeScenario.name}` : t("nav.branchMain")}
              </span>
            </button>

            {canOpenPortal && onOpenPortal && (
              <button
                type="button"
                data-testid="switch-to-portal-btn"
                onClick={onOpenPortal}
                title={t("portal.switchToPortalTitle")}
                className="inline-flex items-center gap-1.5 h-8 px-2.5 rounded-[8px] border text-[12px] font-semibold cursor-pointer transition-colors shrink-0 whitespace-nowrap"
                style={{
                  background: "var(--accent-soft)",
                  borderColor: "var(--accent-border)",
                  color: "var(--accent-text)",
                }}
              >
                <LayoutGrid size={13} />
                <span>{t("portal.switchToPortal")}</span>
              </button>
            )}

            {/* Top-Bar Notification Bell + Live Dropdown */}
            <div className="relative shrink-0" ref={bellRef}>
              <button
                type="button"
                data-testid="notification-bell-btn"
                onClick={() => setBellOpen((v) => !v)}
                title={t("nav.bellTitle")}
                className="relative flex h-8 w-8 items-center justify-center rounded-[8px] border cursor-pointer transition-colors shrink-0"
                style={{
                  background: bellOpen ? "var(--accent-soft)" : "var(--bg-surface)",
                  borderColor: bellOpen ? "var(--accent-border)" : "var(--border-subtle)",
                  color: bellOpen ? "var(--accent-text)" : "var(--text-secondary)",
                }}
              >
                <Bell size={14} />
                {unreadNotifications > 0 && (
                  <span
                    data-testid="notification-bell-badge"
                    className="absolute -top-1 -right-1 min-w-[16px] h-[16px] px-1 rounded-full text-[9.5px] font-bold font-mono-num text-white flex items-center justify-center leading-none"
                    style={{ background: "#dc2626" }}
                  >
                    {unreadNotifications > 99 ? "99+" : unreadNotifications}
                  </span>
                )}
              </button>

              {bellOpen && (
                <div
                  data-testid="notification-bell-popover"
                  className="absolute right-0 mt-1.5 w-[370px] max-w-[90vw] rounded-[12px] border overflow-hidden z-50"
                  style={{
                    background: "var(--bg-surface)",
                    borderColor: "var(--border-subtle)",
                    boxShadow: "var(--shadow-lg)",
                  }}
                >
                  <div
                    className="px-3.5 py-2.5 flex items-center justify-between gap-2"
                    style={{ borderBottom: "1px solid var(--border-subtle)" }}
                  >
                    <div className="flex items-center gap-2 min-w-0">
                      <span className="text-[13px] font-semibold" style={{ color: "var(--text-primary)" }}>
                        {t("nav.bellTitle")}
                      </span>
                      {unreadNotifications > 0 && (
                        <Badge tone="red" mono>
                          {unreadNotifications}
                        </Badge>
                      )}
                    </div>
                    {unreadNotifications > 0 && onMarkAllNotificationsRead && (
                      <button
                        type="button"
                        data-testid="bell-mark-all-read"
                        onClick={() => onMarkAllNotificationsRead()}
                        className="inline-flex items-center gap-1 text-[11.5px] font-medium cursor-pointer bg-transparent border-0"
                        style={{ color: "var(--accent-text)" }}
                      >
                        <CheckCheck size={12} />
                        {t("notifications.markAllRead")}
                      </button>
                    )}
                  </div>

                  <div className="max-h-[340px] overflow-y-auto divide-y" style={{ borderColor: "var(--border-subtle)" }}>
                    {recentNotifications.length === 0 ? (
                      <div className="py-8 px-4 text-center text-[12px]" style={{ color: "var(--text-muted)" }}>
                        {t("notifications.emptyInbox")}
                      </div>
                    ) : (
                      recentNotifications.slice(0, 8).map((item) => {
                        const isUnread = !item.readAt;
                        return (
                          <button
                            key={item.id}
                            type="button"
                            onClick={() => {
                              setBellOpen(false);
                              onOpenNotification?.(item);
                            }}
                            className="w-full text-left px-3.5 py-2.5 cursor-pointer border-0 transition-colors block"
                            style={{
                              background: isUnread ? "var(--accent-soft)" : "transparent",
                            }}
                          >
                            <div className="flex items-center justify-between gap-2">
                              <span className="text-[11px] font-semibold" style={{ color: "var(--accent-text)" }}>
                                {t(`notifications.category_${item.category}`)}
                              </span>
                              <span className="text-[10.5px] font-mono-num" style={{ color: "var(--text-muted)" }}>
                                {new Date(item.createdAt).toLocaleTimeString()}
                              </span>
                            </div>
                            <div className="mt-0.5 text-[12.5px] font-semibold truncate" style={{ color: "var(--text-primary)" }}>
                              {item.title}
                            </div>
                            {item.body && (
                              <div className="mt-0.5 text-[11.5px] line-clamp-2" style={{ color: "var(--text-secondary)" }}>
                                {item.body}
                              </div>
                            )}
                          </button>
                        );
                      })
                    )}
                  </div>

                  <div
                    className="px-3.5 py-2 flex items-center justify-center"
                    style={{ borderTop: "1px solid var(--border-subtle)", background: "var(--bg-surface-muted)" }}
                  >
                    <button
                      type="button"
                      data-testid="bell-open-center"
                      onClick={() => {
                        setBellOpen(false);
                        onSelectPage("notifications");
                      }}
                      className="text-[12px] font-semibold cursor-pointer bg-transparent border-0"
                      style={{ color: "var(--accent-text)" }}
                    >
                      {t("notifications.openCenter")}
                    </button>
                  </div>
                </div>
              )}
            </div>

            {/* Compact Bilingual Toggle (中 / EN) */}
            <button
              type="button"
              data-testid="lang-toggle"
              onClick={() => setAppLocale(isEn ? "zh-CN" : "en-US")}
              title={isEn ? t("common.switchToZh") : t("common.switchToEn")}
              className="inline-flex items-center gap-1 h-8 px-2 rounded-[8px] border text-[11.5px] font-semibold cursor-pointer transition-colors shrink-0 whitespace-nowrap"
              style={{
                background: "var(--bg-surface)",
                borderColor: "var(--border-subtle)",
                color: "var(--text-secondary)",
              }}
            >
              <Globe size={13} style={{ color: "var(--accent)" }} />
              <span className="font-mono-num">{isEn ? "EN" : "中"}</span>
            </button>

            <button
              type="button"
              onClick={onReload}
              title={t("common.refresh")}
              className="flex h-8 w-8 items-center justify-center rounded-[8px] border cursor-pointer transition-colors shrink-0"
              style={{
                background: "var(--bg-surface)",
                borderColor: "var(--border-subtle)",
                color: "var(--text-secondary)",
              }}
            >
              <RefreshCw size={14} className={loading ? "animate-spin" : ""} />
            </button>

            <button
              type="button"
              onClick={toggleTheme}
              title={theme === "dark" ? t("common.lightMode") : t("common.darkMode")}
              className="flex h-8 w-8 items-center justify-center rounded-[8px] border cursor-pointer transition-colors shrink-0"
              style={{
                background: "var(--bg-surface)",
                borderColor: "var(--border-subtle)",
                color: "var(--text-secondary)",
              }}
            >
              {theme === "dark" ? <Sun size={15} /> : <Moon size={15} />}
            </button>

            {/* User Pill + Popover */}
            <div className="relative shrink-0" ref={userMenuRef}>
              <button
                type="button"
                onClick={() => setUserMenuOpen((v) => !v)}
                className="inline-flex items-center gap-1.5 h-8 pl-1 pr-2 rounded-full border text-[12.5px] font-medium cursor-pointer whitespace-nowrap"
                style={{
                  background: "var(--bg-surface)",
                  borderColor: "var(--border-subtle)",
                  color: "var(--text-primary)",
                }}
              >
                <span
                  className="flex h-6 w-6 items-center justify-center rounded-full text-[11px] font-bold text-white shrink-0"
                  style={{ background: "var(--accent)" }}
                >
                  {initials}
                </span>
                <span className="hidden sm:inline max-w-[78px] truncate">
                  {isEn && userDisplayName && /[\u4e00-\u9fff]/.test(userDisplayName)
                    ? userDisplayName.split("·")[0]?.trim() || session.actor
                    : userDisplayName || session.actor}
                </span>
                {userClearance && (
                  <span className="hidden 2xl:inline-flex">
                    <Badge tone={clearanceTone} className="px-1.5 py-0 text-[10px]" title={userClearance}>
                      {localizedClearance}
                    </Badge>
                  </span>
                )}
              </button>

              {userMenuOpen && (
                <div
                  className="absolute right-0 mt-2 w-[280px] rounded-[10px] border overflow-hidden z-50"
                  style={{
                    background: "var(--bg-surface)",
                    borderColor: "var(--border-subtle)",
                    boxShadow: "var(--shadow-md)",
                  }}
                >
                  <div className="px-3.5 py-3" style={{ borderBottom: "1px solid var(--border-subtle)" }}>
                    <div className="flex items-center justify-between gap-2">
                      <strong className="text-[13.5px] truncate">{userDisplayName || session.actor}</strong>
                      <span className="text-[11px] font-mono-num" style={{ color: "var(--text-muted)" }}>
                        {session.actor}
                      </span>
                    </div>
                    <div className="mt-1 text-[11.5px] truncate" style={{ color: "var(--text-muted)" }}>
                      {t("nav.orgLabel")}: <span className="font-mono-num">{userOrgId}</span> · {isEn ? "Groups:" : "用户组:"} {session.groups || (isEn ? "None" : "无")}
                    </div>
                    <div className="mt-2 flex items-center gap-1.5 flex-wrap">
                      <Badge tone={clearanceTone} title={userClearance || "INTERNAL"}>
                        {t("nav.securityClearance")}: {localizedClearance}
                      </Badge>
                      <Badge tone={session.token ? "green" : "amber"}>
                        {session.token ? (isEn ? "OIDC Verified" : "OIDC 已验证") : isEn ? "Signed Out" : "未登录"}
                      </Badge>
                    </div>
                    {userMarkings.length > 0 && (
                      <div className="mt-2 flex items-center gap-1 flex-wrap">
                        <span className="text-[10.5px] font-semibold" style={{ color: "var(--text-faint)" }}>
                          {t("nav.markingsLabel")}:
                        </span>
                        {userMarkings.map((mk) => (
                          <Badge key={mk} tone="blue" mono className="px-1.5 py-0 text-[10px]">
                            {mk}
                          </Badge>
                        ))}
                      </div>
                    )}
                  </div>

                  {onSwitchDemoUser && (
                    <div className="p-2">
                      <div className="px-2 py-1 text-[11px] font-semibold" style={{ color: "var(--text-faint)" }}>
                        {isEn ? "Audited Persona Impersonation" : "审计留痕切换演示身份"}
                      </div>
                      {DEMO_PERSONAS.map((p) => {
                        const isMe = session.actor === p.username;
                        return (
                          <button
                            key={p.username}
                            type="button"
                            onClick={() => {
                              setUserMenuOpen(false);
                              onSwitchDemoUser(p.username);
                            }}
                            className="flex items-center justify-between w-full rounded-[7px] px-2.5 py-1.5 text-[12px] text-left cursor-pointer transition-colors"
                            style={{
                              background: isMe ? "var(--accent-soft)" : "transparent",
                              color: isMe ? "var(--accent-text)" : "var(--text-secondary)",
                              fontWeight: isMe ? 600 : 500,
                            }}
                          >
                            <span className="flex items-center gap-1.5 truncate">
                              <UserCheck size={13} />
                              {isEn ? p.en : p.zh}
                            </span>
                            <span className="text-[10.5px] opacity-80">{resolveSensitivityLabel(p.clearance, locale)}</span>
                          </button>
                        );
                      })}
                    </div>
                  )}

                  <div
                    className="p-2 flex items-center gap-1.5"
                    style={{ borderTop: "1px solid var(--border-subtle)", background: "var(--bg-surface-muted)" }}
                  >
                    <Button
                      size="sm"
                      className="flex-1"
                      icon={<LogIn size={13} />}
                      onClick={() => {
                        setUserMenuOpen(false);
                        onSignInSSO();
                      }}
                    >
                      {isEn ? "SSO Login" : "SSO 登录"}
                    </Button>
                    <Button
                      size="sm"
                      variant="danger"
                      className="flex-1"
                      icon={<LogOut size={13} />}
                      onClick={() => {
                        setUserMenuOpen(false);
                        onLogoutSSO();
                      }}
                    >
                      {t("nav.signOut")}
                    </Button>
                  </div>
                </div>
              )}
            </div>
          </div>
        </header>

        {/* Non-Main Global Branch Context Strip */}
        {isNonMainBranch && (
          <div
            className="px-4 py-1.5 flex flex-wrap items-center justify-between gap-2 text-[12px] shrink-0"
            data-testid="global-branch-banner"
            style={{
              background: "var(--warning-soft)",
              borderBottom: "1px solid var(--warning-border)",
              color: "var(--warning-text)",
            }}
          >
            <div className="flex items-center gap-2 min-w-0 flex-1">
              <GitBranch size={13} className="shrink-0" />
              <strong className="font-semibold shrink-0">{t("nav.branchBannerTitle", { branch: activeBranch })}</strong>
              <span className="hidden md:inline truncate opacity-90">{t("nav.branchBannerDesc")}</span>
              {activeScenario && (
                <Badge tone="amber" className="text-[10.5px] shrink-0">
                  {t("nav.branchBannerScenarioActive", { name: activeScenario.name })}
                </Badge>
              )}
            </div>
            <div className="flex items-center gap-1.5 shrink-0">
              <Button size="xs" onClick={() => onSelectPage("vertex")}>
                {t("nav.branchBannerOpenSandbox")}
              </Button>
              <Button size="xs" onClick={() => onSelectPage("model-studio")}>
                {t("nav.branchBannerOpenGovernance")}
              </Button>
              <Button
                size="xs"
                variant="primary"
                data-testid="global-branch-return-main"
                onClick={() => onUpdateSession({ ...session, branch: "main", scenarioId: "" })}
              >
                {t("nav.branchBannerReturnMain")}
              </Button>
            </div>
          </div>
        )}

        {/* Active Workspace */}
        <main className="flex-1 min-h-0 flex flex-col overflow-hidden">{children}</main>
      </div>

      {/* ⌘K GLOBAL COMMAND PALETTE */}
      {cmdkOpen && (
        <div
          className="fixed inset-0 z-[70] flex items-start justify-center pt-[11vh] px-4"
          style={{ background: "rgba(15, 23, 42, 0.36)", backdropFilter: "blur(3px)" }}
          onClick={(e) => {
            if (e.target === e.currentTarget) setCmdkOpen(false);
          }}
        >
          <div
            className="w-[580px] max-w-full rounded-xl border overflow-hidden"
            style={{
              background: "var(--bg-surface)",
              borderColor: "var(--border-subtle)",
              boxShadow: "var(--shadow-lg)",
            }}
          >
            <div className="flex items-center gap-2.5 px-4 py-3" style={{ borderBottom: "1px solid var(--border-subtle)" }}>
              <Search size={16} style={{ color: "var(--accent)" }} />
              <input
                ref={cmdkInputRef}
                value={cmdkQuery}
                onChange={(e) => setCmdkQuery(e.target.value)}
                placeholder={t("nav.commandPlaceholder")}
                className="flex-1 bg-transparent border-0 outline-none text-[14px]"
                style={{ color: "var(--text-primary)" }}
              />
              <button
                type="button"
                onClick={() => setCmdkOpen(false)}
                className="rounded border px-1.5 py-0.5 text-[10.5px] font-mono-num cursor-pointer"
                style={{ borderColor: "var(--border-subtle)", color: "var(--text-muted)" }}
              >
                ESC
              </button>
            </div>
            <div className="max-h-[380px] overflow-y-auto p-2">
              {cmdkResults.length === 0 ? (
                <div className="py-8 text-center text-[12.5px]" style={{ color: "var(--text-muted)" }}>
                  {t("nav.commandEmpty")}
                </div>
              ) : (
                cmdkResults.map((entry, idx) => (
                  <button
                    key={entry.id}
                    type="button"
                    onClick={() => {
                      setCmdkOpen(false);
                      entry.run();
                    }}
                    className="flex items-center gap-2.5 w-full rounded-[8px] px-3 py-2 text-left cursor-pointer transition-colors"
                    style={{
                      background: idx === 0 ? "var(--accent-soft)" : "transparent",
                      color: idx === 0 ? "var(--accent-text)" : "var(--text-primary)",
                    }}
                  >
                    <Badge tone={entry.badgeTone} mono>
                      {entry.badge}
                    </Badge>
                    <span className="font-semibold text-[13px] shrink-0">{entry.title}</span>
                    <span className="text-[12px] truncate" style={{ color: "var(--text-muted)" }}>
                      {entry.subtitle}
                    </span>
                  </button>
                ))
              )}
            </div>
            <div
              className="px-4 py-2 flex items-center justify-between text-[11px]"
              style={{
                background: "var(--bg-surface-muted)",
                borderTop: "1px solid var(--border-subtle)",
                color: "var(--text-muted)",
              }}
            >
              <span>{isEn ? "Global Command Palette · All 7 views & published object types" : "全局快捷搜索 · 覆盖全部 7 大控制台页面与已发布对象类型"}</span>
              <span className="font-mono-num">{t("nav.commandHintEsc")}</span>
            </div>
          </div>
        </div>
      )}
    </div>
  );
}
