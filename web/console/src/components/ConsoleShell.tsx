import {
  Activity,
  Database,
  ExternalLink,
  GitBranch,
  Layers,
  LayoutGrid,
  LogIn,
  LogOut,
  Moon,
  RefreshCw,
  Search,
  Share2,
  ShieldCheck,
  Sparkles,
  Sun,
  UserCheck,
} from "lucide-react";
import { useEffect, useMemo, useRef, useState, type ReactNode } from "react";
import type { SessionConfig } from "../api";
import { Badge, Button, useTheme } from "../design-system";
import { IAM_PUBLIC_URL } from "../oidc";
import type { CompiledOntology, OntologySummary, ScenarioMeta } from "../types";

export type ConsolePageKey =
  | "overview"
  | "ontology-manager"
  | "object-explorer"
  | "vertex"
  | "agent-studio"
  | "iam-console"
  | "platform-monitor";

interface NavMeta {
  key: ConsolePageKey;
  domain: string;
  label: string;
  desc: string;
  icon: ReactNode;
}

const NAV_ITEMS: NavMeta[] = [
  { key: "overview", domain: "概览", label: "平台总览", desc: "多本体资产、服务健康与待审沙箱总览", icon: <LayoutGrid size={16} /> },
  { key: "ontology-manager", domain: "本体与数据资产", label: "本体建模中心", desc: "对象契约、ER 拓扑与 GitOps 分支对比", icon: <Share2 size={16} /> },
  { key: "object-explorer", domain: "本体与数据资产", label: "对象数据探索", desc: "多维检索、PostGIS 地图与 360° 对象抽屉", icon: <Database size={16} /> },
  { key: "vertex", domain: "本体与数据资产", label: "关系图谱与沙箱", desc: "多跳关系拓扑与 CoW 隔离沙箱审批", icon: <GitBranch size={16} /> },
  { key: "agent-studio", domain: "智能体与平台治理", label: "AIP 智能体工作室", desc: "受治理 AI 对话、工具轨迹与人工审批门禁", icon: <Sparkles size={16} /> },
  { key: "iam-console", domain: "智能体与平台治理", label: "统一身份与权限", desc: "用户目录、组织树、OIDC 应用与 OpenFGA 调试器", icon: <ShieldCheck size={16} /> },
  { key: "platform-monitor", domain: "智能体与平台治理", label: "平台运行监控", desc: "6 大核心服务探活、可插拔函数运行时与审计", icon: <Activity size={16} /> },
];

const DEMO_PERSONAS = [
  { username: "alice", label: "Alice · 平台管理员", clearance: "TOP_SECRET" },
  { username: "bob", label: "Bob · 供应链运营", clearance: "CONFIDENTIAL" },
  { username: "finance_zhang", label: "张敏 · 财务审批", clearance: "CONFIDENTIAL" },
  { username: "engineer_li", label: "李工 · 航材工程师", clearance: "INTERNAL" },
  { username: "li_wen", label: "李文 · 企业工作台", clearance: "INTERNAL" },
];

export interface ConsoleShellProps {
  activePage: ConsolePageKey;
  onSelectPage: (page: ConsolePageKey) => void;
  session: SessionConfig;
  userClearance?: string;
  userDisplayName?: string;
  onUpdateSession: (next: SessionConfig) => void;
  onSignInSSO: () => void;
  onLogoutSSO: () => void;
  onSwitchDemoUser: (username: string) => void;
  ontologies: OntologySummary[];
  compiled: CompiledOntology | null;
  scenarios: ScenarioMeta[];
  pendingApprovals: number;
  healthyServiceCount?: number;
  totalServiceCount?: number;
  loading: boolean;
  onReload: () => void;
  onQuickSelectObjectType?: (otApiName: string) => void;
  children: ReactNode;
}

export function ConsoleShell({
  activePage,
  onSelectPage,
  session,
  userClearance,
  userDisplayName,
  onUpdateSession,
  onSignInSSO,
  onLogoutSSO,
  onSwitchDemoUser,
  ontologies,
  compiled,
  scenarios,
  pendingApprovals,
  healthyServiceCount = 6,
  totalServiceCount = 6,
  loading,
  onReload,
  onQuickSelectObjectType,
  children,
}: ConsoleShellProps) {
  const { theme, toggleTheme } = useTheme();
  const [cmdkOpen, setCmdkOpen] = useState(false);
  const [cmdkQuery, setCmdkQuery] = useState("");
  const [userMenuOpen, setUserMenuOpen] = useState(false);
  const userMenuRef = useRef<HTMLDivElement>(null);
  const cmdkInputRef = useRef<HTMLInputElement>(null);

  const currentNav = NAV_ITEMS.find((n) => n.key === activePage) ?? NAV_ITEMS[0];
  const activeScenario = scenarios.find((s) => s.scenarioId === session.scenarioId) ?? null;

  useEffect(() => {
    const onKeyDown = (e: KeyboardEvent) => {
      if ((e.metaKey || e.ctrlKey) && e.key.toLowerCase() === "k") {
        e.preventDefault();
        setCmdkOpen((open) => !open);
      } else if (e.key === "Escape") {
        setCmdkOpen(false);
        setUserMenuOpen(false);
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
    if (!userMenuOpen) return;
    const onDocClick = (e: MouseEvent) => {
      if (userMenuRef.current && !userMenuRef.current.contains(e.target as Node)) {
        setUserMenuOpen(false);
      }
    };
    document.addEventListener("mousedown", onDocClick);
    return () => document.removeEventListener("mousedown", onDocClick);
  }, [userMenuOpen]);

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
      if (!q || item.label.toLowerCase().includes(q) || item.desc.toLowerCase().includes(q) || item.key.includes(q)) {
        entries.push({
          id: `page:${item.key}`,
          group: "页面导航",
          badge: "页面",
          badgeTone: "blue",
          title: item.label,
          subtitle: item.desc,
          run: () => onSelectPage(item.key),
        });
      }
    }

    for (const ont of ontologies) {
      if (!q || ont.apiName.toLowerCase().includes(q) || (ont.displayName || "").toLowerCase().includes(q)) {
        entries.push({
          id: `ont:${ont.apiName}`,
          group: "切换本体域",
          badge: `v${ont.activeVersion ?? "?"}`,
          badgeTone: "ai",
          title: ont.displayName || ont.apiName,
          subtitle: `切换当前控制台治理域至 ${ont.apiName}`,
          run: () => onUpdateSession({ ...session, ontology: ont.apiName, scenarioId: "" }),
        });
      }
    }

    if (compiled) {
      for (const ot of Object.values(compiled.objectTypes)) {
        if (!q || ot.apiName.toLowerCase().includes(q) || (ot.displayName || "").toLowerCase().includes(q)) {
          entries.push({
            id: `ot:${ot.apiName}`,
            group: "对象类型检索",
            badge: "对象",
            badgeTone: "green",
            title: ot.apiName,
            subtitle: `${ot.displayName || ot.apiName} · 主键 ${ot.primaryKey} · 在数据探索中打开`,
            run: () => {
              onQuickSelectObjectType?.(ot.apiName);
              onSelectPage("object-explorer");
            },
          });
        }
      }
    }

    if (!q || "深色浅色主题theme dark light".includes(q)) {
      entries.push({
        id: "cmd:theme",
        group: "系统指令",
        badge: "主题",
        badgeTone: "neutral",
        title: theme === "dark" ? "切换至浅色模式 (Slate & Cobalt)" : "切换至深色模式 (Deep Slate)",
        subtitle: "实时切换控制台视觉主题并记住偏好",
        run: toggleTheme,
      });
    }

    if (!q || "sso iam 账户登录8087".includes(q)) {
      entries.push({
        id: "cmd:sso",
        group: "系统指令",
        badge: "SSO",
        badgeTone: "amber",
        title: "打开统一身份账户中心 (:8087)",
        subtitle: "管理 OIDC 会话、MFA 绑定与个人访问令牌 (PAT)",
        run: () => window.open(`${IAM_PUBLIC_URL}/account`, "_blank", "noopener,noreferrer"),
      });
    }

    return entries.slice(0, 14);
  }, [cmdkQuery, ontologies, compiled, session, theme, toggleTheme, onSelectPage, onUpdateSession, onQuickSelectObjectType]);

  const domains = ["概览", "本体与数据资产", "智能体与平台治理"];
  const initials = (session.actor || "U").slice(0, 2).toUpperCase();
  const clearanceTone =
    userClearance === "TOP_SECRET" ? "red" : userClearance === "CONFIDENTIAL" ? "amber" : "blue";

  return (
    <div className="flex h-screen overflow-hidden" style={{ background: "var(--bg-canvas)", color: "var(--text-primary)" }}>
      {/* ====================================================================
          LEFT SIDEBAR (232px Minimalist Light Blended)
          ==================================================================== */}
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
            <div className="text-[14px] font-bold tracking-tight leading-tight truncate">Ontology 控制台</div>
            <div className="text-[10.5px] font-mono-num truncate" style={{ color: "var(--text-muted)" }}>
              ENTERPRISE OS · v1.0
            </div>
          </div>
        </div>

        <nav className="flex-1 overflow-y-auto px-2.5 py-3 flex flex-col gap-4">
          {domains.map((domain) => (
            <div key={domain}>
              <div className="px-2.5 pb-1.5 text-[11px] font-semibold tracking-wide" style={{ color: "var(--text-faint)" }}>
                {domain}
              </div>
              <div className="flex flex-col gap-0.5">
                {NAV_ITEMS.filter((n) => n.domain === domain).map((item) => {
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
                      <span className="truncate">{item.label}</span>
                      {item.key === "vertex" && pendingApprovals > 0 && (
                        <span className="ml-auto">
                          <Badge tone="amber" mono className="px-1.5 py-0 text-[10.5px]">
                            {pendingApprovals}
                          </Badge>
                        </span>
                      )}
                      {item.key === "platform-monitor" && (
                        <span className="ml-auto">
                          <Badge
                            tone={healthyServiceCount === totalServiceCount ? "green" : "amber"}
                            mono
                            className="px-1.5 py-0 text-[10.5px]"
                          >
                            {healthyServiceCount}/{totalServiceCount}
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
              <span>{session.token ? "OpenFGA · OIDC 运行中" : "未登录 OIDC SSO"}</span>
            </div>
            <div className="mt-0.5 text-[10.5px] font-mono-num truncate" style={{ color: "var(--text-muted)" }}>
              RS256 · 统一关系鉴权底座
            </div>
          </div>
          <a
            href={`${IAM_PUBLIC_URL}/account`}
            target="_blank"
            rel="noreferrer"
            className="flex items-center justify-between rounded-[8px] border px-2.5 py-1.5 text-[12px] font-medium no-underline transition-colors"
            style={{
              background: "var(--bg-surface)",
              borderColor: "var(--border-subtle)",
              color: "var(--text-secondary)",
            }}
          >
            <span>统一身份账户中心 (:8087)</span>
            <ExternalLink size={12} style={{ color: "var(--text-muted)" }} />
          </a>
        </div>
      </aside>

      {/* ====================================================================
          MAIN COLUMN (52px Topbar + Workspace)
          ==================================================================== */}
      <div className="flex-1 min-w-0 flex flex-col overflow-hidden">
        <header
          className="h-[52px] px-5 flex items-center justify-between gap-4 shrink-0"
          style={{ background: "var(--bg-surface)", borderBottom: "1px solid var(--border-subtle)" }}
        >
          {/* Left: Breadcrumb + Ontology Switcher */}
          <div className="flex items-center gap-3 min-w-0">
            <div className="flex items-center gap-1.5 text-[13px] whitespace-nowrap" style={{ color: "var(--text-muted)" }}>
              <span>{currentNav.domain}</span>
              <span>/</span>
              <strong className="font-semibold" style={{ color: "var(--text-primary)" }}>
                {currentNav.label}
              </strong>
            </div>

            <div className="h-4 w-px shrink-0" style={{ background: "var(--border-subtle)" }} />

            <div
              className="relative inline-flex items-center gap-2 h-[30px] px-2.5 rounded-[8px] border shrink-0 whitespace-nowrap"
              style={{ background: "var(--bg-surface-muted)", borderColor: "var(--border-subtle)" }}
              title="切换当前治理本体域"
            >
              <span className="h-2 w-2 rounded-[2px] shrink-0" style={{ background: "var(--accent)" }} />
              <select
                aria-label="切换本体域"
                value={session.ontology}
                onChange={(e) => onUpdateSession({ ...session, ontology: e.target.value, scenarioId: "" })}
                className="bg-transparent border-0 outline-none text-[12px] font-semibold font-mono-num pr-1 cursor-pointer"
                style={{ color: "var(--text-primary)" }}
              >
                {ontologies.length === 0 && (
                  <option value={session.ontology}>
                    {session.ontology}
                    {compiled ? ` · v${compiled.version}` : ""}
                  </option>
                )}
                {ontologies.map((ont) => (
                  <option key={ont.apiName} value={ont.apiName}>
                    {ont.apiName} · v{ont.activeVersion ?? (compiled?.apiName === ont.apiName ? compiled.version : 1)}
                  </option>
                ))}
              </select>
            </div>
          </div>

          {/* Center: ⌘K Command Palette Trigger */}
          <button
            type="button"
            onClick={() => setCmdkOpen(true)}
            className="hidden md:flex items-center gap-2 w-[300px] lg:w-[340px] h-8 px-2.5 rounded-[8px] border text-[12.5px] cursor-pointer transition-colors"
            style={{
              background: "var(--bg-surface-muted)",
              borderColor: "var(--border-subtle)",
              color: "var(--text-muted)",
            }}
          >
            <Search size={14} />
            <span className="truncate">搜索本体对象、页面、域或指令...</span>
            <span
              className="ml-auto rounded px-1.5 py-0.5 text-[10.5px] font-mono-num border"
              style={{ background: "var(--bg-surface)", borderColor: "var(--border-subtle)" }}
            >
              ⌘K
            </span>
          </button>

          {/* Right: Scenario Pill + Reload + Theme Toggle + User Popover */}
          <div className="flex items-center gap-2 shrink-0">
            <button
              type="button"
              onClick={() => onSelectPage("vertex")}
              className="inline-flex items-center gap-1.5 h-[30px] px-2.5 rounded-full border text-[12px] font-medium cursor-pointer transition-colors whitespace-nowrap"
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
              title={activeScenario ? `当前隔离沙箱：${activeScenario.name}` : "当前处于主干生产环境"}
            >
              <span className={`pulse-dot ${activeScenario ? "pulse-dot-amber" : ""}`} />
              <span className="max-w-[140px] truncate">
                {activeScenario ? `沙箱: ${activeScenario.name}` : "主干生产 · Live"}
              </span>
            </button>

            <button
              type="button"
              onClick={onReload}
              title="刷新元数据与平台状态"
              className="flex h-8 w-8 items-center justify-center rounded-[8px] border cursor-pointer transition-colors"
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
              title={theme === "dark" ? "切换至浅色主题" : "切换至深色主题"}
              className="flex h-8 w-8 items-center justify-center rounded-[8px] border cursor-pointer transition-colors"
              style={{
                background: "var(--bg-surface)",
                borderColor: "var(--border-subtle)",
                color: "var(--text-secondary)",
              }}
            >
              {theme === "dark" ? <Sun size={15} /> : <Moon size={15} />}
            </button>

            {/* User Pill + Popover */}
            <div className="relative" ref={userMenuRef}>
              <button
                type="button"
                onClick={() => setUserMenuOpen((v) => !v)}
                className="inline-flex items-center gap-2 h-8 pl-1 pr-2.5 rounded-full border text-[12.5px] font-medium cursor-pointer"
                style={{
                  background: "var(--bg-surface)",
                  borderColor: "var(--border-subtle)",
                  color: "var(--text-primary)",
                }}
              >
                <span
                  className="flex h-6 w-6 items-center justify-center rounded-full text-[11px] font-bold text-white"
                  style={{ background: "var(--accent)" }}
                >
                  {initials}
                </span>
                <span className="max-w-[90px] truncate">{userDisplayName || session.actor}</span>
                {userClearance && (
                  <Badge tone={clearanceTone} mono className="px-1.5 py-0 text-[10px]">
                    {userClearance}
                  </Badge>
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
                      组: {session.groups || "无"}
                    </div>
                    <div className="mt-2 flex items-center gap-1.5 flex-wrap">
                      <Badge tone={clearanceTone} mono>
                        CLEARANCE: {userClearance || "INTERNAL"}
                      </Badge>
                      <Badge tone={session.token ? "green" : "amber"}>{session.token ? "OIDC JWT 已验证" : "未登录"}</Badge>
                    </div>
                  </div>

                  <div className="p-2">
                    <div className="px-2 py-1 text-[11px] font-semibold" style={{ color: "var(--text-faint)" }}>
                      审计留痕切换演示身份 (Impersonate)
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
                            {p.label}
                          </span>
                          <span className="font-mono-num text-[10px] opacity-80">{p.clearance}</span>
                        </button>
                      );
                    })}
                  </div>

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
                      SSO 登录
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
                      退出 SSO
                    </Button>
                  </div>
                </div>
              )}
            </div>
          </div>
        </header>

        {/* Active Workspace */}
        <main className="flex-1 min-h-0 flex flex-col overflow-hidden">{children}</main>
      </div>

      {/* ====================================================================
          ⌘K GLOBAL COMMAND PALETTE
          ==================================================================== */}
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
                placeholder="输入页面名称、本体域、对象类型或指令..."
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
                  未找到匹配的页面、对象类型或系统指令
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
              <span>全局快捷搜索 · 覆盖全部 7 大控制台页面与已发布对象类型</span>
              <span className="font-mono-num">ESC 关闭</span>
            </div>
          </div>
        </div>
      )}
    </div>
  );
}
