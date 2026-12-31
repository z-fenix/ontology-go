import {
  Activity,
  BarChart3,
  Bell,
  BookOpen,
  Box,
  CheckCircle2,
  ClipboardCheck,
  Code2,
  Compass,
  Database,
  FileText,
  FlaskConical,
  GitBranch,
  GitPullRequestDraft,
  Globe,
  LayoutDashboard,
  LayoutGrid,
  Lock,
  LogOut,
  Moon,
  Package,
  PanelLeftClose,
  PanelLeftOpen,
  Search,
  Share2,
  Shield,
  ShieldAlert,
  ShieldCheck,
  Sparkles,
  Sun,
  Workflow,
} from "lucide-react";
import { useEffect, useRef, useState, type ReactNode } from "react";
import { useTranslation } from "react-i18next";
import type { SessionConfig } from "../api";
import { useTheme } from "../design-system";
import { getCurrentLocale, setAppLocale } from "../i18n";
import { resolveOntologyName, resolvePurposeName, resolveSensitivityLabel } from "../i18n/ontology";
import type {
  AccessPurpose,
  EmergencyAccessSession,
  NotificationInboxItem,
  OntologySummary,
  SavedObjectSet,
  ScenarioMeta,
} from "../types";
import { EmptyStateView, ModernButton, NoticeBanner } from "../primitives";
import { NotificationBellPopover } from "./NotificationBellPopover";
import {
  WORKSPACE_GROUPS,
  findModuleDef,
  modulesForGroup,
  type WorkspaceGroupKey,
  type WorkspaceModuleKey,
} from "./navigation";

export interface EnvironmentRailShellProps {
  session: SessionConfig;
  activeModule: WorkspaceModuleKey;
  onSelectModule: (mod: WorkspaceModuleKey) => void;
  userDisplayName: string;
  userOrgId: string;
  userClearance: string;
  userMarkings: string[];
  userRoles: string[];
  userGroups: string[];
  ontologies: OntologySummary[];
  scenarios: ScenarioMeta[];
  savedObjectSets: SavedObjectSet[];
  availablePurposes?: AccessPurpose[];
  activeEmergency?: EmergencyAccessSession | null;
  pendingApprovalsCount: number;
  unreadNotifications: number;
  recentNotifications: NotificationInboxItem[];
  notifyLiveConnected: boolean;
  lastSyncedAt: string;
  ontologyLoadError?: string;
  onRetryLoadOntology: () => void;
  onRefreshNow: () => void;
  onChangeOntology: (apiName: string) => void;
  onChangePurpose?: (purposeCode: string) => void;
  onOpenBreakGlass?: () => void;
  onReturnToMain: () => void;
  onExitSandbox: () => void;
  onOpenSearch: () => void;
  onOpenNotification: (item: NotificationInboxItem) => void;
  onMarkAllNotificationsRead: () => void;
  onOpenSavedObjectSet?: (setId: string) => void;
  canOpenPortal?: boolean;
  onOpenPortal?: () => void;
  onSignOut: () => void;
  children: ReactNode;
}

function groupIcon(key: WorkspaceGroupKey): ReactNode {
  switch (key) {
    case "daily":
      return <LayoutGrid size={18} />;
    case "modeling":
      return <Share2 size={18} />;
    case "data":
      return <Database size={18} />;
    case "agents":
      return <Sparkles size={18} />;
    case "governance":
      return <ShieldCheck size={18} />;
  }
}

function moduleIcon(key: WorkspaceModuleKey): ReactNode {
  switch (key) {
    case "overview":
      return <LayoutGrid size={15} />;
    case "approvals":
      return <ClipboardCheck size={15} />;
    case "object-explorer":
      return <Database size={15} />;
    case "workshop":
      return <LayoutDashboard size={15} />;
    case "quiver":
      return <BarChart3 size={15} />;
    case "reports":
      return <BookOpen size={15} />;
    case "ontology-manager":
      return <Share2 size={15} />;
    case "model-studio":
      return <GitPullRequestDraft size={15} />;
    case "function-hosting":
      return <Box size={15} />;
    case "packages":
      return <Package size={15} />;
    case "developer-console":
      return <Code2 size={15} />;
    case "pipeline-builder":
      return <Workflow size={15} />;
    case "media-sets":
      return <FileText size={15} />;
    case "vertex":
      return <GitBranch size={15} />;
    case "agent-studio":
      return <Sparkles size={15} />;
    case "iam-console":
      return <Shield size={15} />;
    case "compliance-governance":
      return <Compass size={15} />;
    case "notifications":
      return <Bell size={15} />;
    case "platform-monitor":
      return <Activity size={15} />;
  }
}

export function EnvironmentRailShell({
  session,
  activeModule,
  onSelectModule,
  userDisplayName,
  userOrgId,
  userClearance,
  userMarkings,
  userRoles,
  userGroups,
  ontologies,
  scenarios,
  savedObjectSets,
  availablePurposes = [],
  activeEmergency = null,
  pendingApprovalsCount,
  unreadNotifications,
  recentNotifications,
  notifyLiveConnected,
  lastSyncedAt,
  ontologyLoadError,
  onRetryLoadOntology,
  onRefreshNow,
  onChangeOntology,
  onChangePurpose,
  onOpenBreakGlass,
  onReturnToMain,
  onExitSandbox,
  onOpenSearch,
  onOpenNotification,
  onMarkAllNotificationsRead,
  onOpenSavedObjectSet,
  canOpenPortal,
  onOpenPortal,
  onSignOut,
  children,
}: EnvironmentRailShellProps) {
  const { t } = useTranslation();
  const locale = getCurrentLocale();
  const { theme, toggleTheme } = useTheme();

  const activeDef = findModuleDef(activeModule);
  const [selectedGroup, setSelectedGroup] = useState<WorkspaceGroupKey>(activeDef.group);
  const [columnCollapsed, setColumnCollapsed] = useState(false);
  const [avatarOpen, setAvatarOpen] = useState(false);
  const avatarRef = useRef<HTMLDivElement>(null);

  useEffect(() => {
    setSelectedGroup(activeDef.group);
  }, [activeDef.group]);

  useEffect(() => {
    const onKeyDown = (e: KeyboardEvent) => {
      if ((e.metaKey || e.ctrlKey) && e.key.toLowerCase() === "k") {
        e.preventDefault();
        onOpenSearch();
      }
    };
    window.addEventListener("keydown", onKeyDown);
    return () => window.removeEventListener("keydown", onKeyDown);
  }, [onOpenSearch]);

  useEffect(() => {
    if (!avatarOpen) return;
    const onDocClick = (e: MouseEvent) => {
      if (avatarRef.current && !avatarRef.current.contains(e.target as Node)) {
        setAvatarOpen(false);
      }
    };
    const onKey = (e: KeyboardEvent) => {
      if (e.key === "Escape") setAvatarOpen(false);
    };
    document.addEventListener("mousedown", onDocClick);
    document.addEventListener("keydown", onKey);
    return () => {
      document.removeEventListener("mousedown", onDocClick);
      document.removeEventListener("keydown", onKey);
    };
  }, [avatarOpen]);

  const accessCtx = { roles: userRoles, groups: userGroups };
  const activeModuleLocked = activeDef.checkAccess ? !activeDef.checkAccess(accessCtx) : false;

  const activeBranch = session.branch || "main";
  const isNonMainBranch = activeBranch !== "main";
  const activeScenario = session.scenarioId
    ? scenarios.find((s) => s.scenarioId === session.scenarioId)
    : undefined;
  const isSandbox = Boolean(session.scenarioId);
  const isModelingReadOnly = !isNonMainBranch && !isSandbox && Boolean(activeDef.modelingReadOnlyOnMain);

  const envBarBackground = isSandbox
    ? "var(--er-sandbox-bg)"
    : isNonMainBranch
      ? "var(--er-branch-bg)"
      : "var(--er-canvas)";

  const envToneColor = isSandbox
    ? "var(--er-sandbox)"
    : isNonMainBranch
      ? "var(--er-branch)"
      : "var(--er-accent)";

  const envText = isSandbox
    ? t("workspace.env.sandboxActive", { sandbox: activeScenario?.name || session.scenarioId })
    : isNonMainBranch
      ? t("workspace.env.branchActive", { branch: activeBranch })
      : isModelingReadOnly
        ? t("workspace.env.mainReadOnly")
        : t("workspace.env.mainLive");

  const initials = (userDisplayName || session.actor || "U").slice(0, 2).toUpperCase();
  const groupModules = modulesForGroup(selectedGroup);

  return (
    <div data-edition="modern" className="h-full w-full overflow-x-auto overflow-y-hidden" data-testid="environment-rail-shell">
      <a href="#workspace-main" className="er-skip-link">
        {t("workspace.skipToContent")}
      </a>

      <div className="er-shell-viewport">
        {/* 56px Fixed Group Rail */}
        <nav
          aria-label="Primary navigation groups"
          className="er-rail w-[56px] shrink-0 flex flex-col items-center justify-between py-2.5 select-none"
          style={{ background: "var(--er-rail)", color: "var(--er-rail-text)" }}
        >
          <div className="flex flex-col items-center gap-1.5 w-full px-1">
            {WORKSPACE_GROUPS.map((grp) => {
              const active = selectedGroup === grp.key;
              return (
                <button
                  key={grp.key}
                  type="button"
                  data-testid={`group-rail-${grp.key}`}
                  onClick={() => {
                    setSelectedGroup(grp.key);
                    if (columnCollapsed) setColumnCollapsed(false);
                    const firstMod = modulesForGroup(grp.key)[0];
                    if (firstMod && activeDef.group !== grp.key) {
                      onSelectModule(firstMod.key);
                    }
                  }}
                  aria-current={active ? "true" : undefined}
                  className="w-12 py-1.5 rounded-[6px] border-0 flex flex-col items-center gap-1 cursor-pointer transition-colors"
                  style={{
                    background: active ? "var(--er-rail-active-bg)" : "transparent",
                    color: active ? "#ffffff" : "var(--er-rail-muted)",
                  }}
                >
                  {groupIcon(grp.key)}
                  <span className="text-[11px] leading-[14px] font-medium">{t(grp.labelKey)}</span>
                </button>
              );
            })}
          </div>

          {/* Bottom Avatar & Popover */}
          <div ref={avatarRef} className="relative">
            <button
              type="button"
              onClick={() => setAvatarOpen((v) => !v)}
              aria-label={userDisplayName || session.actor}
              aria-expanded={avatarOpen}
              data-testid="rail-avatar-button"
              className="h-9 w-9 rounded-full border-0 font-semibold text-[12px] cursor-pointer flex items-center justify-center"
              style={{
                background: "var(--er-accent)",
                color: "var(--er-on-accent)",
              }}
            >
              {initials}
            </button>

            {avatarOpen && (
              <div
                role="dialog"
                aria-label={userDisplayName || session.actor}
                data-testid="rail-avatar-popover"
                className="absolute left-12 bottom-0 w-[280px] rounded-[6px] border z-[75] overflow-hidden text-left"
                style={{
                  background: "var(--er-canvas)",
                  borderColor: "var(--er-line)",
                  color: "var(--er-text)",
                  boxShadow: "var(--er-shadow-overlay)",
                }}
              >
                <div className="p-3.5 border-b" style={{ borderColor: "var(--er-line)" }}>
                  <div className="flex items-center justify-between gap-2">
                    <strong className="text-[13px] font-semibold truncate">{userDisplayName || session.actor}</strong>
                    <span className="text-[12px] er-mono" style={{ color: "var(--er-text-3)" }}>
                      {session.actor}
                    </span>
                  </div>
                  <div className="mt-1 text-[12px]" style={{ color: "var(--er-text-2)" }}>
                    {t("workspace.avatar.org")}: <span className="er-mono">{userOrgId}</span> ·{" "}
                    {t("workspace.avatar.clearance")}: {resolveSensitivityLabel(userClearance, locale)}
                  </div>
                  {userMarkings.length > 0 && (
                    <div className="mt-2 flex flex-wrap gap-1">
                      {userMarkings.map((mk) => (
                        <span
                          key={mk}
                          className="px-1.5 py-0.5 rounded-[4px] text-[11px] er-mono"
                          style={{ background: "var(--er-subtle)", color: "var(--er-text-2)" }}
                        >
                          {mk}
                        </span>
                      ))}
                    </div>
                  )}
                </div>

                <div className="p-2 flex flex-col gap-1 border-b" style={{ borderColor: "var(--er-line)" }}>
                  <button
                    type="button"
                    onClick={() => setAppLocale(locale === "en-US" ? "zh-CN" : "en-US")}
                    data-testid="avatar-toggle-lang"
                    className="h-8 px-2.5 rounded-[4px] border-0 bg-transparent hover:bg-[var(--er-subtle)] flex items-center justify-between text-[13px] cursor-pointer"
                    style={{ color: "var(--er-text)" }}
                  >
                    <span className="flex items-center gap-2">
                      <Globe size={14} aria-hidden="true" />
                      {t("workspace.avatar.language")}
                    </span>
                    <span className="text-[12px]" style={{ color: "var(--er-text-2)" }}>
                      {locale === "en-US" ? "English" : "中文"}
                    </span>
                  </button>

                  <button
                    type="button"
                    onClick={toggleTheme}
                    data-testid="avatar-toggle-theme"
                    className="h-8 px-2.5 rounded-[4px] border-0 bg-transparent hover:bg-[var(--er-subtle)] flex items-center justify-between text-[13px] cursor-pointer"
                    style={{ color: "var(--er-text)" }}
                  >
                    <span className="flex items-center gap-2">
                      {theme === "dark" ? <Sun size={14} aria-hidden="true" /> : <Moon size={14} aria-hidden="true" />}
                      {t("workspace.avatar.theme")}
                    </span>
                    <span className="text-[12px]" style={{ color: "var(--er-text-2)" }}>
                      {theme === "dark" ? t("workspace.avatar.themeDark") : t("workspace.avatar.themeLight")}
                    </span>
                  </button>

                  <button
                    type="button"
                    onClick={() => {
                      setAvatarOpen(false);
                      onSelectModule("approvals");
                    }}
                    className="h-8 px-2.5 rounded-[4px] border-0 bg-transparent hover:bg-[var(--er-subtle)] flex items-center gap-2 text-[13px] cursor-pointer"
                    style={{ color: "var(--er-text)" }}
                  >
                    <ClipboardCheck size={14} aria-hidden="true" />
                    {t("workspace.avatar.myExports")}
                  </button>

                  {canOpenPortal && onOpenPortal && (
                    <button
                      type="button"
                      onClick={() => {
                        setAvatarOpen(false);
                        onOpenPortal();
                      }}
                      data-testid="avatar-open-portal"
                      className="h-8 px-2.5 rounded-[4px] border-0 bg-transparent hover:bg-[var(--er-subtle)] flex items-center gap-2 text-[13px] cursor-pointer"
                      style={{ color: "var(--er-text)" }}
                    >
                      <LayoutDashboard size={14} aria-hidden="true" />
                      {t("workspace.avatar.switchToPortal")}
                    </button>
                  )}
                </div>

                <div className="p-2" style={{ background: "var(--er-subtle)" }}>
                  <ModernButton
                    variant="danger"
                    className="w-full"
                    icon={<LogOut size={13} />}
                    onPress={() => {
                      setAvatarOpen(false);
                      onSignOut();
                    }}
                    data-testid="avatar-sign-out"
                  >
                    {t("workspace.avatar.signOut")}
                  </ModernButton>
                </div>
              </div>
            )}
          </div>
        </nav>

        {/* 184px Collapsible Module Column */}
        {!columnCollapsed && (
          <aside
            aria-label="Modules"
            data-testid="module-column"
            className="w-[184px] shrink-0 border-r flex flex-col justify-between overflow-y-auto"
            style={{
              background: "var(--er-subtle)",
              borderColor: "var(--er-line)",
            }}
          >
            <div className="p-2 flex flex-col gap-1">
              <div className="h-7 px-2 flex items-center justify-between">
                <span className="text-[12px] font-semibold" style={{ color: "var(--er-text-2)" }}>
                  {t(`workspace.groups.${selectedGroup}`)}
                </span>
                <button
                  type="button"
                  onClick={() => setColumnCollapsed(true)}
                  aria-label={t("workspace.env.collapseSidebar")}
                  className="h-6 w-6 inline-flex items-center justify-center rounded-[4px] border-0 bg-transparent cursor-pointer"
                  style={{ color: "var(--er-text-3)" }}
                >
                  <PanelLeftClose size={14} />
                </button>
              </div>

              {groupModules.map((mod) => {
                const active = activeModule === mod.key;
                const locked = mod.checkAccess ? !mod.checkAccess(accessCtx) : false;
                return (
                  <button
                    key={mod.key}
                    type="button"
                    data-testid={`module-nav-${mod.key}`}
                    onClick={() => onSelectModule(mod.key)}
                    aria-current={active ? "page" : undefined}
                    className="h-9 px-2.5 rounded-[6px] border-0 flex items-center justify-between gap-2 text-left text-[13px] cursor-pointer transition-colors"
                    style={{
                      background: active ? "var(--er-accent-bg)" : "transparent",
                      color: active ? "var(--er-accent)" : locked ? "var(--er-text-3)" : "var(--er-text)",
                      fontWeight: active ? 600 : 400,
                    }}
                  >
                    <span className="flex items-center gap-2 min-w-0">
                      <span className="shrink-0">{moduleIcon(mod.key)}</span>
                      <span className="truncate">{t(mod.labelKey)}</span>
                    </span>
                    {locked ? (
                      <Lock size={12} className="shrink-0" aria-hidden="true" />
                    ) : mod.key === "approvals" && pendingApprovalsCount > 0 ? (
                      <span
                        className="px-1.5 py-0.5 rounded-full text-[11px] er-mono leading-none shrink-0"
                        style={{ background: "var(--er-warn-bg)", color: "var(--er-warn)" }}
                      >
                        {pendingApprovalsCount}
                      </span>
                    ) : null}
                  </button>
                );
              })}
            </div>

            {/* Saved Object Sets Quick Shortcuts */}
            <div className="p-2 border-t flex flex-col gap-1" style={{ borderColor: "var(--er-line)" }}>
              <div className="px-2 py-1 text-[11px] font-semibold" style={{ color: "var(--er-text-3)" }}>
                {t("workspace.env.myObjectSets")}
              </div>
              {savedObjectSets.length === 0 ? (
                <div className="px-2 py-1 text-[12px]" style={{ color: "var(--er-text-3)" }}>
                  {t("workspace.env.noSavedObjectSets")}
                </div>
              ) : (
                savedObjectSets.slice(0, 5).map((setItem) => (
                  <button
                    key={setItem.objectSetId}
                    type="button"
                    onClick={() => {
                      onOpenSavedObjectSet?.(setItem.objectSetId);
                      onSelectModule("object-explorer");
                    }}
                    className="h-7 px-2 rounded-[4px] border-0 bg-transparent hover:bg-[var(--er-inset)] text-left text-[12px] truncate cursor-pointer"
                    style={{ color: "var(--er-text-2)" }}
                  >
                    {setItem.name}
                  </button>
                ))
              )}
            </div>
          </aside>
        )}

        {/* Right Workspace Column */}
        <div className="flex-1 min-w-0 flex flex-col overflow-hidden">
          {/* 44px Fixed Environment Bar */}
          <header
            data-testid="environment-bar"
            data-env-kind={isSandbox ? "sandbox" : isNonMainBranch ? "branch" : "main"}
            className="h-[44px] px-3 border-b flex items-center justify-between gap-3 shrink-0"
            style={{
              background: envBarBackground,
              borderColor: "var(--er-line)",
            }}
          >
            <div className="flex items-center gap-2.5 min-w-0">
              {columnCollapsed && (
                <button
                  type="button"
                  onClick={() => setColumnCollapsed(false)}
                  aria-label={t("workspace.env.expandSidebar")}
                  className="h-7 w-7 inline-flex items-center justify-center rounded-[4px] border bg-transparent cursor-pointer"
                  style={{ borderColor: "var(--er-line)", color: "var(--er-text)" }}
                >
                  <PanelLeftOpen size={14} />
                </button>
              )}

              {/* Ontology Selector */}
              <label className="sr-only" htmlFor="env-ontology-select">
                {t("workspace.env.ontologyLabel")}
              </label>
              <select
                id="env-ontology-select"
                data-testid="env-ontology-select"
                value={session.ontology}
                onChange={(e) => onChangeOntology(e.target.value)}
                className="h-8 px-2.5 rounded-[4px] border text-[13px] font-medium cursor-pointer max-w-[200px]"
                style={{
                  background: "var(--er-canvas)",
                  borderColor: "var(--er-control)",
                  color: "var(--er-text)",
                }}
              >
                {ontologies.length === 0 ? (
                  <option value={session.ontology}>{session.ontology}</option>
                ) : (
                  ontologies.map((ont) => (
                    <option key={ont.apiName} value={ont.apiName}>
                      {resolveOntologyName(ont.apiName, ont.displayName, undefined, locale)}
                    </option>
                  ))
                )}
              </select>

              {/* Global PBAC Compliance Purpose Switcher */}
              {onChangePurpose && (
                <>
                  <label className="sr-only" htmlFor="env-purpose-select">
                    {t("workspace.env.purposeLabel")}
                  </label>
                  <select
                    id="env-purpose-select"
                    data-testid="env-purpose-select"
                    aria-label={t("workspace.env.purposeLabel")}
                    value={session.purpose || ""}
                    onChange={(e) => onChangePurpose(e.target.value)}
                    className="h-8 px-2 rounded-[4px] border text-[12px] font-medium cursor-pointer max-w-[190px]"
                    style={{
                      background: session.purpose ? "var(--er-accent-bg)" : "var(--er-canvas)",
                      borderColor: session.purpose ? "var(--er-accent)" : "var(--er-control)",
                      color: session.purpose ? "var(--er-accent)" : "var(--er-text-2)",
                    }}
                  >
                    <option value="">{t("workspace.env.purposeNone")}</option>
                    {availablePurposes
                      .filter(
                        (p) =>
                          p.status !== "DISABLED" &&
                          (p.allowedOntologies.length === 0 || p.allowedOntologies.includes(session.ontology)),
                      )
                      .map((p) => (
                        <option key={p.code} value={p.code}>
                          {p.code} · {resolvePurposeName(p.code, p.displayName, locale)}
                        </option>
                      ))}
                  </select>
                </>
              )}

              {/* Live Break-Glass Active Emergency Indicator */}
              {activeEmergency && activeEmergency.status === "ACTIVE" && (
                <button
                  type="button"
                  data-testid="env-breakglass-badge"
                  onClick={() => (onOpenBreakGlass ? onOpenBreakGlass() : onSelectModule("compliance-governance"))}
                  className="h-7 px-2.5 rounded-[4px] border inline-flex items-center gap-1.5 text-[11.5px] font-semibold cursor-pointer shrink-0"
                  style={{
                    background: "var(--er-danger-bg, rgba(239, 68, 68, 0.14))",
                    borderColor: "var(--er-danger, #ef4444)",
                    color: "var(--er-danger, #ef4444)",
                  }}
                >
                  <ShieldAlert size={13} aria-hidden="true" />
                  <span>
                    {t("workspace.env.breakGlassActiveBadge", {
                      ticket: activeEmergency.incidentTicket,
                      mins: Math.max(
                        1,
                        Math.ceil(
                          (activeEmergency.remainingSeconds ??
                            Math.max(0, (new Date(activeEmergency.expiresAt).getTime() - Date.now()) / 1000)) / 60,
                        ),
                      ),
                    })}
                  </span>
                </button>
              )}

              {/* Environment Indicator: color + icon + text */}
              <div
                data-testid="env-status-indicator"
                className="inline-flex items-center gap-1.5 text-[12px] font-semibold truncate"
                style={{ color: envToneColor }}
              >
                {isSandbox ? (
                  <FlaskConical size={14} className="shrink-0" aria-hidden="true" />
                ) : isNonMainBranch ? (
                  <GitBranch size={14} className="shrink-0" aria-hidden="true" />
                ) : isModelingReadOnly ? (
                  <Lock size={14} className="shrink-0" aria-hidden="true" />
                ) : (
                  <CheckCircle2 size={14} className="shrink-0" aria-hidden="true" />
                )}
                <span className="truncate">{envText}</span>
              </div>

              {isNonMainBranch && (
                <div className="flex items-center gap-1.5 shrink-0">
                  <ModernButton
                    size="sm"
                    variant="secondary"
                    onPress={() => onSelectModule("vertex")}
                    data-testid="env-open-branch-sandbox"
                  >
                    {t("workspace.env.openBranchSandbox")}
                  </ModernButton>
                  <ModernButton
                    size="sm"
                    variant="primary"
                    onPress={onReturnToMain}
                    data-testid="env-return-main"
                  >
                    {t("workspace.env.returnMain")}
                  </ModernButton>
                </div>
              )}

              {isSandbox && !isNonMainBranch && (
                <ModernButton
                  size="sm"
                  variant="secondary"
                  onPress={onExitSandbox}
                  data-testid="env-exit-sandbox"
                >
                  {t("workspace.env.exitSandbox")}
                </ModernButton>
              )}
            </div>

            {/* Right controls: Global Search (Ctrl/⌘ K), Pending Approvals, Notification Bell */}
            <div className="flex items-center gap-2 shrink-0">
              <button
                type="button"
                onClick={onOpenSearch}
                data-testid="env-global-search-trigger"
                className="h-8 px-2.5 rounded-[4px] border flex items-center gap-2 text-[12px] cursor-pointer min-w-[190px] justify-between"
                style={{
                  background: "var(--er-canvas)",
                  borderColor: "var(--er-line)",
                  color: "var(--er-text-3)",
                }}
              >
                <span className="flex items-center gap-1.5 truncate">
                  <Search size={13} aria-hidden="true" />
                  <span className="truncate">{t("workspace.env.searchPlaceholder")}</span>
                </span>
                <kbd className="er-mono text-[11px] px-1 rounded-[3px]" style={{ background: "var(--er-subtle)" }}>
                  ⌘K
                </kbd>
              </button>

              <button
                type="button"
                onClick={() => onSelectModule("approvals")}
                aria-label={t("workspace.env.pendingApprovalsAria", { count: pendingApprovalsCount })}
                data-testid="env-pending-approvals-btn"
                className="h-8 px-2.5 rounded-[4px] border inline-flex items-center gap-1.5 text-[12px] font-medium cursor-pointer"
                style={{
                  background: activeModule === "approvals" ? "var(--er-accent-bg)" : "var(--er-canvas)",
                  borderColor: activeModule === "approvals" ? "var(--er-accent)" : "var(--er-line)",
                  color: activeModule === "approvals" ? "var(--er-accent)" : "var(--er-text)",
                }}
              >
                <ClipboardCheck size={14} aria-hidden="true" />
                <span>{t("workspace.env.pendingApprovals")}</span>
                {pendingApprovalsCount > 0 && (
                  <span
                    className="min-w-[18px] h-[18px] px-1 rounded-full text-[11px] er-mono inline-flex items-center justify-center"
                    style={{ background: "var(--er-warn-bg)", color: "var(--er-warn)" }}
                  >
                    {pendingApprovalsCount}
                  </span>
                )}
              </button>

              <NotificationBellPopover
                unreadCount={unreadNotifications}
                items={recentNotifications}
                onOpenNotification={onOpenNotification}
                onMarkAllRead={onMarkAllNotificationsRead}
                onOpenInbox={() => onSelectModule("notifications")}
              />
            </div>
          </header>

          {/* SSE Disconnection Warning Banner */}
          {!notifyLiveConnected && lastSyncedAt && (
            <div className="px-4 py-2 border-b shrink-0" style={{ borderColor: "var(--er-line)" }}>
              <NoticeBanner
                tone="warn"
                title={t("workspace.env.sseDisconnectedTitle")}
                data-testid="sse-disconnected-banner"
                action={
                  <ModernButton size="sm" variant="secondary" onPress={onRefreshNow}>
                    {t("workspace.env.manualRefresh")}
                  </ModernButton>
                }
              >
                {t("workspace.env.sseDisconnectedDesc", { time: lastSyncedAt })}
              </NoticeBanner>
            </div>
          )}

          {/* Main Content Area */}
          <main id="workspace-main" className="flex-1 min-h-0 flex flex-col overflow-hidden">
            {activeModuleLocked ? (
              <EmptyStateView
                kind="forbidden"
                title={t("workspace.forbidden.title")}
                description={t("workspace.forbidden.description", { module: t(activeDef.labelKey) })}
                missingRequirement={
                  activeDef.requiredRoleHint
                    ? t("workspace.forbidden.requiredRole", { role: activeDef.requiredRoleHint })
                    : undefined
                }
                action={
                  <ModernButton variant="primary" onPress={() => onSelectModule("overview")}>
                    {t("workspace.forbidden.goOverview")}
                  </ModernButton>
                }
                data-testid="module-forbidden-state"
              />
            ) : ontologyLoadError && activeDef.needsCompiledOntology ? (
              <EmptyStateView
                kind="error"
                title={t("workspace.env.ontologyLoadFailedTitle", { ontology: session.ontology })}
                description={ontologyLoadError}
                action={
                  <ModernButton variant="primary" onPress={onRetryLoadOntology} data-testid="retry-ontology-load-btn">
                    {t("workspace.env.retry")}
                  </ModernButton>
                }
                secondaryAction={
                  <ModernButton variant="secondary" onPress={() => onSelectModule("overview")}>
                    {t("workspace.forbidden.goOverview")}
                  </ModernButton>
                }
                data-testid="ontology-load-error-state"
              />
            ) : (
              children
            )}
          </main>
        </div>
      </div>
    </div>
  );
}
