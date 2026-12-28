import {
  ArrowLeft,
  Bell,
  BookOpen,
  ClipboardCheck,
  Globe,
  Home,
  Layers,
  LayoutDashboard,
  LogOut,
  Moon,
  Sparkles,
  Sun,
} from "lucide-react";
import { useEffect, useRef, useState } from "react";
import { useTranslation } from "react-i18next";
import type { SessionConfig } from "../api";
import { useTheme } from "../design-system";
import { getCurrentLocale, setAppLocale } from "../i18n";
import type { NotificationInboxItem, OntologySummary, PortalMeResponse } from "../types";
import { EmptyStateView, ModernButton, OverlayDrawer } from "../primitives";
import { NotificationBellPopover } from "./NotificationBellPopover";
import { NotificationsHubPage } from "./NotificationsHubPage";
import { UnifiedApprovalsPage } from "./UnifiedApprovalsPage";

export type PortalStageKey = "home" | "approvals" | "notifications" | "reports";

export interface BusinessPortalShellProps {
  session: SessionConfig;
  portalMe: PortalMeResponse;
  ontologies: OntologySummary[];
  userDisplayName: string;
  unreadNotifications: number;
  recentNotifications: NotificationInboxItem[];
  notifyLiveConnected: boolean;
  initialStage?: PortalStageKey;
  initialApprovalId?: string;
  onInboxChanged: (items: NotificationInboxItem[], unread: number) => void;
  onOpenNotification: (item: NotificationInboxItem) => void;
  onMarkAllNotificationsRead: () => void;
  onSwitchToConsole?: () => void;
  onSwitchToLegacy: () => void;
  onSignOut: () => void;
  onOpenWorkshopApp?: (ontology: string, appName: string) => void;
}

export function BusinessPortalShell({
  session,
  portalMe,
  ontologies,
  userDisplayName,
  unreadNotifications,
  recentNotifications,
  notifyLiveConnected,
  initialStage = "home",
  initialApprovalId = "",
  onInboxChanged,
  onOpenNotification,
  onMarkAllNotificationsRead,
  onSwitchToConsole,
  onSwitchToLegacy,
  onSignOut,
  onOpenWorkshopApp,
}: BusinessPortalShellProps) {
  const { t } = useTranslation();
  const locale = getCurrentLocale();
  const { theme, toggleTheme } = useTheme();

  const [selectedWsId, setSelectedWsId] = useState<string>(portalMe.workspaces[0]?.id || "");
  const [stage, setStage] = useState<PortalStageKey>(initialStage);
  const [copilotOpen, setCopilotOpen] = useState(false);
  const [avatarOpen, setAvatarOpen] = useState(false);
  const avatarRef = useRef<HTMLDivElement>(null);

  useEffect(() => {
    if (!avatarOpen) return;
    const onDocClick = (e: MouseEvent) => {
      if (avatarRef.current && !avatarRef.current.contains(e.target as Node)) setAvatarOpen(false);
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

  const activeWorkspace = portalMe.workspaces.find((w) => w.id === selectedWsId) ?? portalMe.workspaces[0];
  const initials = (userDisplayName || session.actor || "U").slice(0, 2).toUpperCase();

  return (
    <div
      data-edition="modern"
      data-testid="business-portal-shell"
      className="h-full w-full flex flex-col overflow-hidden"
      style={{ background: "var(--er-canvas)", color: "var(--er-text)" }}
    >
      {/* 56px Portal Top Bar (no group rail or module column) */}
      <header
        className="h-14 px-5 border-b flex items-center justify-between gap-4 shrink-0"
        style={{ background: "var(--er-canvas)", borderColor: "var(--er-line)" }}
      >
        <div className="flex items-center gap-4 min-w-0">
          <div className="flex items-center gap-2 shrink-0">
            <span
              className="h-7 w-7 rounded-[6px] inline-flex items-center justify-center"
              style={{ background: "var(--er-accent)", color: "var(--er-on-accent)" }}
            >
              <LayoutDashboard size={15} aria-hidden="true" />
            </span>
            <strong className="text-[14px] font-semibold">{t("workspace.portal.brand")}</strong>
          </div>

          {portalMe.workspaces.length > 0 && (
            <select
              aria-label={t("workspace.portal.workspaceSelector")}
              value={activeWorkspace?.id || ""}
              onChange={(e) => setSelectedWsId(e.target.value)}
              className="h-8 px-2.5 rounded-[4px] border text-[13px] max-w-[200px]"
              style={{
                background: "var(--er-canvas)",
                borderColor: "var(--er-control)",
                color: "var(--er-text)",
              }}
            >
              {portalMe.workspaces.map((ws) => (
                <option key={ws.id} value={ws.id}>
                  {ws.displayName}
                </option>
              ))}
            </select>
          )}

          <nav aria-label="Portal navigation" className="flex items-center gap-1">
            {(
              [
                { key: "home", label: t("workspace.portal.navHome"), icon: <Home size={14} /> },
                { key: "approvals", label: t("workspace.portal.navApprovals"), icon: <ClipboardCheck size={14} /> },
                { key: "notifications", label: t("workspace.portal.navNotifications"), icon: <Bell size={14} /> },
                { key: "reports", label: t("workspace.portal.navReports"), icon: <BookOpen size={14} /> },
              ] as Array<{ key: PortalStageKey; label: string; icon: React.ReactNode }>
            ).map((item) => {
              const active = stage === item.key;
              return (
                <button
                  key={item.key}
                  type="button"
                  data-testid={`portal-tab-${item.key}`}
                  onClick={() => setStage(item.key)}
                  aria-current={active ? "page" : undefined}
                  className="h-8 px-3 rounded-[4px] border-0 inline-flex items-center gap-1.5 text-[13px] cursor-pointer"
                  style={{
                    background: active ? "var(--er-accent-bg)" : "transparent",
                    color: active ? "var(--er-accent)" : "var(--er-text-2)",
                    fontWeight: active ? 600 : 400,
                  }}
                >
                  {item.icon}
                  <span>{item.label}</span>
                </button>
              );
            })}
          </nav>
        </div>

        <div className="flex items-center gap-2 shrink-0">
          <ModernButton
            size="sm"
            variant="secondary"
            icon={<Sparkles size={13} />}
            onPress={() => setCopilotOpen(true)}
            data-testid="portal-copilot-btn"
          >
            {t("workspace.portal.copilotButton")}
          </ModernButton>

          <NotificationBellPopover
            unreadCount={unreadNotifications}
            items={recentNotifications}
            onOpenNotification={onOpenNotification}
            onMarkAllRead={onMarkAllNotificationsRead}
            onOpenInbox={() => setStage("notifications")}
          />

          <div ref={avatarRef} className="relative">
            <button
              type="button"
              onClick={() => setAvatarOpen((v) => !v)}
              aria-label={userDisplayName || session.actor}
              data-testid="portal-avatar-btn"
              className="h-8 px-2 rounded-[4px] border inline-flex items-center gap-2 text-[13px] cursor-pointer"
              style={{
                background: "var(--er-canvas)",
                borderColor: "var(--er-line)",
                color: "var(--er-text)",
              }}
            >
              <span
                className="h-6 w-6 rounded-full inline-flex items-center justify-center text-[11px] font-semibold"
                style={{ background: "var(--er-accent)", color: "var(--er-on-accent)" }}
              >
                {initials}
              </span>
              <span className="max-w-[110px] truncate">{userDisplayName || session.actor}</span>
            </button>

            {avatarOpen && (
              <div
                role="dialog"
                data-testid="portal-avatar-menu"
                className="absolute right-0 mt-1.5 w-[240px] rounded-[6px] border z-[75] overflow-hidden p-2 flex flex-col gap-1"
                style={{
                  background: "var(--er-canvas)",
                  borderColor: "var(--er-line)",
                  boxShadow: "var(--er-shadow-overlay)",
                }}
              >
                <button
                  type="button"
                  onClick={() => setAppLocale(locale === "en-US" ? "zh-CN" : "en-US")}
                  className="h-8 px-2.5 rounded-[4px] border-0 bg-transparent hover:bg-[var(--er-subtle)] flex items-center justify-between text-[13px] cursor-pointer"
                  style={{ color: "var(--er-text)" }}
                >
                  <span className="flex items-center gap-2">
                    <Globe size={14} />
                    {t("workspace.avatar.language")}
                  </span>
                  <span className="text-[12px]" style={{ color: "var(--er-text-2)" }}>
                    {locale === "en-US" ? "English" : "中文"}
                  </span>
                </button>
                <button
                  type="button"
                  onClick={toggleTheme}
                  className="h-8 px-2.5 rounded-[4px] border-0 bg-transparent hover:bg-[var(--er-subtle)] flex items-center justify-between text-[13px] cursor-pointer"
                  style={{ color: "var(--er-text)" }}
                >
                  <span className="flex items-center gap-2">
                    {theme === "dark" ? <Sun size={14} /> : <Moon size={14} />}
                    {t("workspace.avatar.theme")}
                  </span>
                </button>
                {portalMe.canSwitchConsole && onSwitchToConsole && (
                  <button
                    type="button"
                    data-testid="portal-switch-console-btn"
                    onClick={() => {
                      setAvatarOpen(false);
                      onSwitchToConsole();
                    }}
                    className="h-8 px-2.5 rounded-[4px] border-0 bg-transparent hover:bg-[var(--er-subtle)] flex items-center gap-2 text-[13px] cursor-pointer"
                    style={{ color: "var(--er-accent)", fontWeight: 600 }}
                  >
                    <ArrowLeft size={14} />
                    {t("workspace.avatar.switchToConsole")}
                  </button>
                )}
                <button
                  type="button"
                  data-testid="portal-switch-legacy-btn"
                  onClick={() => {
                    setAvatarOpen(false);
                    onSwitchToLegacy();
                  }}
                  className="h-8 px-2.5 rounded-[4px] border-0 bg-transparent hover:bg-[var(--er-subtle)] flex items-center gap-2 text-[13px] cursor-pointer"
                  style={{ color: "var(--er-text)" }}
                >
                  <Layers size={14} />
                  {t("workspace.avatar.switchToLegacy")}
                </button>
                <div className="pt-1 mt-1 border-t" style={{ borderColor: "var(--er-line)" }}>
                  <ModernButton
                    variant="danger"
                    className="w-full"
                    icon={<LogOut size={13} />}
                    onPress={() => {
                      setAvatarOpen(false);
                      onSignOut();
                    }}
                  >
                    {t("workspace.avatar.signOut")}
                  </ModernButton>
                </div>
              </div>
            )}
          </div>
        </div>
      </header>

      {/* Portal Stage Content */}
      <main className="flex-1 min-h-0 flex flex-col overflow-hidden">
        {stage === "approvals" && (
          <UnifiedApprovalsPage
            session={session}
            ontologies={ontologies}
            initialApprovalId={initialApprovalId}
          />
        )}

        {stage === "notifications" && (
          <NotificationsHubPage
            session={session}
            liveConnected={notifyLiveConnected}
            onInboxChanged={onInboxChanged}
            onOpenNotification={onOpenNotification}
          />
        )}

        {(stage === "home" || stage === "reports") && (
          <div className="flex-1 min-h-0 overflow-y-auto p-6">
            <div className="max-w-[1200px] mx-auto flex flex-col gap-6">
              {stage === "home" && (
                <section className="flex flex-col gap-3">
                  <h2 className="text-[16px] font-semibold m-0">{t("workspace.portal.appsSection")}</h2>
                  {(activeWorkspace?.pinnedApps?.length ?? 0) === 0 && portalMe.accessibleApps.length === 0 ? (
                    <EmptyStateView
                      kind="empty"
                      title={t("workspace.portal.noWorkspace")}
                      description={t("workspace.portal.brand")}
                    />
                  ) : (
                    <div className="grid grid-cols-1 md:grid-cols-3 gap-4">
                      {portalMe.accessibleApps.map((app) => (
                        <div
                          key={`${app.ontology}:${app.appName}`}
                          className="p-4 rounded-[6px] border flex flex-col justify-between gap-3"
                          style={{ background: "var(--er-subtle)", borderColor: "var(--er-line)" }}
                        >
                          <div>
                            <div className="text-[14px] font-semibold">{app.displayName || app.appName}</div>
                            <div className="text-[12px] er-mono mt-0.5" style={{ color: "var(--er-text-3)" }}>
                              {app.ontology}
                            </div>
                          </div>
                          {onOpenWorkshopApp && (
                            <div className="flex justify-end">
                              <ModernButton
                                size="sm"
                                variant="primary"
                                onPress={() => onOpenWorkshopApp(app.ontology, app.appName)}
                              >
                                {t("workspace.portal.openApp")}
                              </ModernButton>
                            </div>
                          )}
                        </div>
                      ))}
                    </div>
                  )}
                </section>
              )}

              <section className="flex flex-col gap-3">
                <h2 className="text-[16px] font-semibold m-0">{t("workspace.portal.reportsSection")}</h2>
                {(activeWorkspace?.pinnedReports?.length ?? 0) === 0 ? (
                  <div className="text-[13px]" style={{ color: "var(--er-text-2)" }}>
                    —
                  </div>
                ) : (
                  <div className="grid grid-cols-1 md:grid-cols-3 gap-4">
                    {(activeWorkspace?.pinnedReports ?? []).map((rep) => (
                      <div
                        key={`${rep.ontology}:${rep.reportId}`}
                        className="p-4 rounded-[6px] border flex flex-col justify-between gap-2"
                        style={{ background: "var(--er-subtle)", borderColor: "var(--er-line)" }}
                      >
                        <div className="text-[14px] font-semibold">{rep.label || rep.reportId}</div>
                        <div className="text-[12px] er-mono" style={{ color: "var(--er-text-3)" }}>
                          {rep.ontology}
                        </div>
                      </div>
                    ))}
                  </div>
                )}
              </section>
            </div>
          </div>
        )}
      </main>

      <OverlayDrawer
        open={copilotOpen}
        onClose={() => setCopilotOpen(false)}
        title={t("workspace.portal.copilotButton")}
        subtitle={activeWorkspace?.displayName}
      >
        <div className="text-[13px]" style={{ color: "var(--er-text-2)" }}>
          {activeWorkspace?.pinnedAgents?.length
            ? activeWorkspace.pinnedAgents.map((a) => (
                <div key={`${a.ontology}:${a.agentName}`} className="py-2 border-b" style={{ borderColor: "var(--er-line)" }}>
                  <div className="font-medium" style={{ color: "var(--er-text)" }}>
                    {a.label || a.agentName}
                  </div>
                  <div className="text-[12px] er-mono">{a.ontology}</div>
                </div>
              ))
            : "—"}
        </div>
      </OverlayDrawer>
    </div>
  );
}
