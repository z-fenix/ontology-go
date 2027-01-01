import {
  ArrowLeft,
  BarChart3,
  Bell,
  BookOpen,
  ClipboardCheck,
  Download,
  ExternalLink,
  Globe,
  Home,
  LayoutDashboard,
  LogOut,
  Moon,
  Plus,
  Search,
  Sparkles,
  Sun,
  X,
} from "lucide-react";
import { Suspense, lazy, useCallback, useEffect, useMemo, useRef, useState } from "react";
import { useTranslation } from "react-i18next";
import {
  createPortalWorkspace,
  downloadLiveReportSnapshot,
  exportLiveReportPDF,
  getCompiledOntology,
  getQuiverBoard,
  getWorkshopApp,
  renderLiveReport,
  searchPortalAssets,
  type SessionConfig,
} from "../api";
import { deployment } from "../deployment";
import { Spinner, useTheme } from "../design-system";
import { getCurrentLocale, setAppLocale } from "../i18n";
import { resolvePurposeName, translateApiError } from "../i18n/ontology";
import type {
  AccessPurpose,
  CompiledOntology,
  EvaluatedLiveReport,
  NotificationInboxItem,
  OntologySummary,
  PortalMeResponse,
  PortalSearchHit,
  QuiverBoard,
  WorkshopAppSpec,
} from "../types";
import { resolvePortalLink, type ConsolePage } from "../utils/portalLink";
import { saveBlob } from "../utils/saveBlob";
import {
  EmptyStateView,
  ModernButton,
  NoticeBanner,
  OverlayDrawer,
  TextField,
  useModernToast,
} from "../primitives";
import { NotificationBellPopover } from "./NotificationBellPopover";
import { NotificationsHubPage } from "./NotificationsHubPage";
import { UnifiedApprovalsPage } from "./UnifiedApprovalsPage";

const WorkshopAppRenderer = lazy(() =>
  import("../views/ViewEngine").then((m) => ({ default: m.WorkshopAppRenderer })),
);

export type PortalStageKey = "home" | "approvals" | "notifications" | "reports" | "app" | "report-detail" | "board-detail";

export interface BusinessPortalShellProps {
  session: SessionConfig;
  portalMe: PortalMeResponse;
  ontologies: OntologySummary[];
  availablePurposes?: AccessPurpose[];
  onChangePurpose?: (purposeCode: string) => void;
  userDisplayName: string;
  unreadNotifications: number;
  recentNotifications: NotificationInboxItem[];
  notifyLiveConnected: boolean;
  initialStage?: PortalStageKey;
  initialApprovalId?: string;
  initialLink?: string;
  /** Called once initialLink has been followed, so that the portal does not follow it again when it is mounted anew. */
  onInitialLinkFollowed?: () => void;
  onInboxChanged: (items: NotificationInboxItem[], unread: number) => void;
  onOpenNotification: (item: NotificationInboxItem) => void;
  onMarkAllNotificationsRead: () => void;
  onSwitchToConsole?: () => void;
  onOpenConsoleLink?: (link: string) => void;
  onSignOut: () => void;
  onRefreshPortal?: () => void;
  onOpenWorkshopApp?: (ontology: string, appName: string) => void;
}

const SLUG_RE = /^[a-zA-Z][a-zA-Z0-9_-]{1,63}$/;

export function BusinessPortalShell({
  session,
  portalMe,
  ontologies,
  availablePurposes = [],
  onChangePurpose,
  userDisplayName,
  unreadNotifications,
  recentNotifications,
  notifyLiveConnected,
  initialStage = "home",
  initialApprovalId = "",
  initialLink = "",
  onInitialLinkFollowed,
  onInboxChanged,
  onOpenNotification,
  onMarkAllNotificationsRead,
  onSwitchToConsole,
  onOpenConsoleLink,
  onSignOut,
  onRefreshPortal,
  onOpenWorkshopApp,
}: BusinessPortalShellProps) {
  const { t, i18n } = useTranslation();
  const isEn = i18n.language.startsWith("en");
  const locale = getCurrentLocale();
  const { theme, toggleTheme } = useTheme();
  const { pushToast } = useModernToast();

  const [selectedWsId, setSelectedWsId] = useState<string>(portalMe.workspaces[0]?.id || "");
  const [stage, setStage] = useState<PortalStageKey>(initialStage);
  const [focusedApprovalId, setFocusedApprovalId] = useState<string>(initialApprovalId);
  const [consoleOnlyNotice, setConsoleOnlyNotice] = useState<ConsolePage | null>(null);
  const [appAccessDenied, setAppAccessDenied] = useState<string>("");
  const [copilotOpen, setCopilotOpen] = useState(false);
  const [avatarOpen, setAvatarOpen] = useState(false);
  const avatarRef = useRef<HTMLDivElement>(null);

  // Embedded Workshop app & Live Report state
  const [embeddedApp, setEmbeddedApp] = useState<{
    ontology: CompiledOntology;
    app: WorkshopAppSpec;
    pageId?: string;
    savedViewId?: string;
  } | null>(null);
  const [embeddedReport, setEmbeddedReport] = useState<{
    ontology: string;
    reportId: string;
    evaluated: EvaluatedLiveReport;
  } | null>(null);
  const [embeddedBoard, setEmbeddedBoard] = useState<{
    ontology: string;
    board: QuiverBoard;
  } | null>(null);
  const [stageLoading, setStageLoading] = useState(false);
  const [stageError, setStageError] = useState("");

  // Portal-scoped Cmd+K search dialog (strictly operational assets; zero admin console routes)
  const [cmdkOpen, setCmdkOpen] = useState(false);
  const [cmdkQuery, setCmdkQuery] = useState("");
  const [cmdkHits, setCmdkHits] = useState<PortalSearchHit[]>([]);
  const [cmdkLoading, setCmdkLoading] = useState(false);

  // Workspace orchestration drawer (admin/owner)
  const [wsDrawerOpen, setWsDrawerOpen] = useState(false);
  const [wsSlug, setWsSlug] = useState("");
  const [wsName, setWsName] = useState("");
  const [wsErr, setWsErr] = useState("");
  const [wsSaving, setWsSaving] = useState(false);

  useEffect(() => {
    if (initialApprovalId) setFocusedApprovalId(initialApprovalId);
  }, [initialApprovalId]);

  const standaloneApps = useMemo(() => {
    const list: Array<{ id: string; label: string; url: string; desc: string }> = [];
    const ewUrl = deployment.enterpriseWorkbenchUrl || import.meta.env.VITE_ENTERPRISE_WORKBENCH_URL || "";
    const mroUrl = deployment.mroUrl || import.meta.env.VITE_MRO_URL || "";
    const scUrl = deployment.supplyChainUrl || import.meta.env.VITE_SUPPLY_CHAIN_URL || "";
    if (ewUrl) {
      list.push({
        id: "enterprise-workbench",
        label: isEn ? "Enterprise Agent Workbench" : "企业智能体工作台",
        url: ewUrl,
        desc: isEn ? "Financial reconciliation & questionnaire review" : "财务核对与客户问卷审核",
      });
    }
    if (mroUrl) {
      list.push({
        id: "mro-board",
        label: isEn ? "Aviation MRO Board" : "航空维修看板",
        url: mroUrl,
        desc: isEn ? "Work-order dispatch & AOG tracking" : "航材维修派工与停场管理",
      });
    }
    if (scUrl) {
      list.push({
        id: "supply-chain-tower",
        label: isEn ? "Supply Chain Control Tower" : "供应链控制塔",
        url: scUrl,
        desc: isEn ? "Disruption triage, inventory & sandbox playbooks" : "断链预警、库存调拨与沙箱推演",
      });
    }
    return list;
  }, [isEn]);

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

  const openEmbeddedApp = useCallback(
    async (ontologyName: string, appName: string, pageId?: string, savedViewId?: string) => {
      setStageLoading(true);
      setStageError("");
      setAppAccessDenied("");
      setConsoleOnlyNotice(null);
      try {
        const cfg: SessionConfig = { ...session, ontology: ontologyName, branch: "main", scenarioId: "" };
        const [ont, fetchedApp] = await Promise.all([
          getCompiledOntology(cfg),
          getWorkshopApp(cfg, appName).catch(() => null),
        ]);
        const appSpec = fetchedApp ?? ont.workshopApps?.[appName] ?? null;
        if (!appSpec) {
          setAppAccessDenied(appName);
          return;
        }
        setEmbeddedApp({ ontology: ont, app: appSpec, pageId, savedViewId });
        setStage("app");
      } catch (e) {
        setStageError((e as Error).message || "Failed to load app");
        onOpenWorkshopApp?.(ontologyName, appName);
      } finally {
        setStageLoading(false);
      }
    },
    [session, onOpenWorkshopApp],
  );

  const openEmbeddedReport = useCallback(
    async (ontologyName: string, reportId: string) => {
      setStageLoading(true);
      setStageError("");
      try {
        const cfg: SessionConfig = { ...session, ontology: ontologyName, branch: "main", scenarioId: "" };
        const evaluated = await renderLiveReport(cfg, reportId);
        setEmbeddedReport({ ontology: ontologyName, reportId, evaluated });
        setStage("report-detail");
      } catch (e) {
        setStageError((e as Error).message || "Failed to load report");
      } finally {
        setStageLoading(false);
      }
    },
    [session],
  );

  const openEmbeddedBoard = useCallback(
    async (ontologyName: string, boardId: string) => {
      setStageLoading(true);
      setStageError("");
      try {
        const cfg: SessionConfig = { ...session, ontology: ontologyName, branch: "main", scenarioId: "" };
        const board = await getQuiverBoard(cfg, boardId);
        setEmbeddedBoard({ ontology: ontologyName, board });
        setStage("board-detail");
      } catch (e) {
        setStageError((e as Error).message || "Failed to load board");
      } finally {
        setStageLoading(false);
      }
    },
    [session],
  );

  useEffect(() => {
    const onGlobalKey = (e: KeyboardEvent) => {
      if ((e.metaKey || e.ctrlKey) && e.key.toLowerCase() === "k") {
        e.preventDefault();
        setCmdkOpen((open) => !open);
      } else if (e.key === "Escape") {
        setCmdkOpen(false);
      }
    };
    window.addEventListener("keydown", onGlobalKey);
    return () => window.removeEventListener("keydown", onGlobalKey);
  }, []);

  useEffect(() => {
    if (!cmdkOpen) return;
    let cancelled = false;
    setCmdkLoading(true);
    void searchPortalAssets(session, cmdkQuery)
      .then((res) => {
        if (!cancelled) setCmdkHits(res.hits);
      })
      .catch(() => {
        if (!cancelled) setCmdkHits([]);
      })
      .finally(() => {
        if (!cancelled) setCmdkLoading(false);
      });
    return () => {
      cancelled = true;
    };
  }, [cmdkOpen, cmdkQuery, session]);

  const handleSelectSearchHit = (hit: PortalSearchHit) => {
    setCmdkOpen(false);
    if (hit.kind === "app") {
      void openEmbeddedApp(hit.ontology, hit.resourceId, hit.pageId);
    } else if (hit.kind === "report") {
      void openEmbeddedReport(hit.ontology, hit.resourceId);
    } else if (hit.kind === "board") {
      void openEmbeddedBoard(hit.ontology, hit.resourceId);
    } else if (hit.kind === "agent") {
      setCopilotOpen(true);
    }
  };

  const downloadSnapshot = useCallback(
    async (ontologyName: string, snapshotId: string) => {
      try {
        const res = await downloadLiveReportSnapshot({ ...session, ontology: ontologyName }, snapshotId);
        saveBlob(res.blob, res.filename);
        pushToast(t("liveReports.snapDownloadedToast", { filename: res.filename }), { tone: "success" });
      } catch (e) {
        pushToast(translateApiError(e, t), { tone: "error" });
      }
    },
    [session, pushToast, t],
  );

  const applyPortalLink = useCallback(
    (link: string, fallbackOntology?: string) => {
      if (!link) return;
      const resolved = resolvePortalLink(
        link,
        fallbackOntology || session.ontology,
        portalMe.accessibleApps,
      );
      if (resolved.kind === "home") {
        setConsoleOnlyNotice(null);
        setAppAccessDenied("");
        setStage("home");
        return;
      }
      if (resolved.kind === "inbox") {
        setConsoleOnlyNotice(null);
        setAppAccessDenied("");
        setStage("notifications");
        return;
      }
      if (resolved.kind === "approvals") {
        setConsoleOnlyNotice(null);
        setAppAccessDenied("");
        setFocusedApprovalId(resolved.target.id);
        setStage("approvals");
        return;
      }
      if (resolved.kind === "report") {
        setConsoleOnlyNotice(null);
        setAppAccessDenied("");
        setStage("reports");
        if (resolved.snapshotId) {
          void downloadSnapshot(resolved.ontology, resolved.snapshotId);
        } else if (resolved.reportId) {
          void openEmbeddedReport(resolved.ontology, resolved.reportId);
        }
        return;
      }
      if (resolved.kind === "app") {
        setConsoleOnlyNotice(null);
        const accessible = portalMe.accessibleApps.find(
          (a) =>
            a.appName === resolved.appName &&
            (!resolved.ontology || a.ontology === resolved.ontology),
        );
        if (!accessible) {
          setAppAccessDenied(resolved.appName);
          setStage("home");
          return;
        }
        void openEmbeddedApp(accessible.ontology, accessible.appName, resolved.pageId, resolved.savedViewId);
        return;
      }
      // Console-only destination
      if (portalMe.canSwitchConsole && onOpenConsoleLink) {
        onOpenConsoleLink(link);
        return;
      }
      setAppAccessDenied("");
      setConsoleOnlyNotice(resolved.page);
    },
    [session.ontology, portalMe.accessibleApps, portalMe.canSwitchConsole, onOpenConsoleLink, openEmbeddedApp, openEmbeddedReport, downloadSnapshot],
  );

  const appliedInitialLinkRef = useRef<string>("");
  useEffect(() => {
    if (!initialLink || appliedInitialLinkRef.current === initialLink) return;
    appliedInitialLinkRef.current = initialLink;
    applyPortalLink(initialLink);
    onInitialLinkFollowed?.();
  }, [initialLink, applyPortalLink, onInitialLinkFollowed]);

  const handlePortalNotificationOpen = useCallback(
    (item: NotificationInboxItem) => {
      onOpenNotification(item);
      if (item.deepLink) {
        applyPortalLink(item.deepLink, item.ontology);
      } else {
        setStage("notifications");
      }
    },
    [onOpenNotification, applyPortalLink],
  );

  const handleExportReportPdf = async () => {
    if (!embeddedReport) return;
    try {
      const cfg: SessionConfig = { ...session, ontology: embeddedReport.ontology };
      const res = await exportLiveReportPDF(cfg, embeddedReport.reportId);
      if (res.blob) saveBlob(res.blob, res.filename || `${embeddedReport.reportId}.pdf`);
      pushToast(isEn ? "Report PDF exported" : "简报 PDF 已导出", { tone: "success" });
    } catch (e) {
      pushToast((e as Error).message || "PDF export failed", { tone: "error" });
    }
  };

  const handleCreateWorkspace = async () => {
    const cleanSlug = wsSlug.trim();
    if (!SLUG_RE.test(cleanSlug)) {
      setWsErr(
        isEn
          ? "Slug must be 2–64 chars, starting with a letter (letters, digits, _, -)."
          : "工作空间标识需 2–64 字符，以字母开头，仅含字母、数字、下划线或短横线。",
      );
      return;
    }
    setWsSaving(true);
    setWsErr("");
    try {
      await createPortalWorkspace(session, {
        slug: cleanSlug,
        displayName: wsName.trim() || cleanSlug,
      });
      pushToast(isEn ? "Workspace created" : "工作空间已创建", { tone: "success" });
      setWsSlug("");
      setWsName("");
      setWsDrawerOpen(false);
      onRefreshPortal?.();
    } catch (e) {
      setWsErr((e as Error).message || "Failed to create workspace");
    } finally {
      setWsSaving(false);
    }
  };

  return (
    <div
      data-edition="modern"
      data-testid="business-portal-shell"
      className="h-full w-full flex flex-col overflow-hidden"
      style={{ background: "var(--er-canvas)", color: "var(--er-text)" }}
    >
      {/* 56px Portal Top Bar */}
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
                  onClick={() => {
                    setConsoleOnlyNotice(null);
                    setAppAccessDenied("");
                    setStage(item.key);
                  }}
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
          <button
            type="button"
            onClick={() => setCmdkOpen(true)}
            data-testid="portal-cmdk-trigger"
            className="h-8 px-2.5 rounded-[4px] border inline-flex items-center gap-1.5 text-[12.5px] cursor-pointer"
            style={{
              background: "var(--er-subtle)",
              borderColor: "var(--er-control)",
              color: "var(--er-text-2)",
            }}
          >
            <Search size={13} aria-hidden="true" />
            <span>{t("workspace.portal.searchShortcut")}</span>
          </button>
          {onChangePurpose && (availablePurposes.length > 0 || Boolean(session.purpose)) && (
            <>
              <label className="sr-only" htmlFor="portal-purpose-selector">
                {t("portalPurpose.selectorLabel")}
              </label>
              <select
                id="portal-purpose-selector"
                data-testid="portal-purpose-selector"
                aria-label={t("portalPurpose.selectorLabel")}
                value={session.purpose || ""}
                onChange={(e) => onChangePurpose(e.target.value)}
                className="h-8 px-2 rounded-[4px] border text-[12px] font-medium cursor-pointer max-w-[200px]"
                style={{
                  background: session.purpose ? "var(--er-accent-bg)" : "var(--er-canvas)",
                  borderColor: session.purpose ? "var(--er-accent)" : "var(--er-control)",
                  color: session.purpose ? "var(--er-accent)" : "var(--er-text-2)",
                }}
              >
                <option value="">{t("portalPurpose.noneOption")}</option>
                {availablePurposes
                  .filter((p) => p.status !== "DISABLED")
                  .map((p) => (
                    <option key={p.code} value={p.code}>
                      {p.code} · {resolvePurposeName(p.code, p.displayName, locale)}
                    </option>
                  ))}
              </select>
            </>
          )}
          {portalMe.isAdmin && (
            <ModernButton
              size="sm"
              variant="secondary"
              icon={<Plus size={13} />}
              onPress={() => setWsDrawerOpen(true)}
              data-testid="portal-new-workspace-btn"
            >
              {isEn ? "New Workspace" : "新建工作空间"}
            </ModernButton>
          )}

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
            onOpenNotification={handlePortalNotificationOpen}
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
        {consoleOnlyNotice && (
          <div className="px-6 pt-4 shrink-0">
            <NoticeBanner
              tone="warn"
              title={t(`portal.consoleOnly_${consoleOnlyNotice}`)}
              data-testid="portal-console-only-banner"
              onDismiss={() => setConsoleOnlyNotice(null)}
            >
              {isEn
                ? `Contact your workspace administrator (${activeWorkspace?.displayName || "platform_admin"}) to open this page in Console.`
                : `请联系工作空间管理员（${activeWorkspace?.displayName || "平台管理员"}）在控制台处理。`}
            </NoticeBanner>
          </div>
        )}

        {appAccessDenied && (
          <div className="px-6 pt-4 shrink-0">
            <NoticeBanner
              tone="warn"
              title={appAccessDenied}
              data-testid="portal-app-access-denied"
              onDismiss={() => setAppAccessDenied("")}
            >
              {t("appBuilder.accessDeniedDesc")}
            </NoticeBanner>
          </div>
        )}

        {stageError && (
          <div className="px-6 pt-4 shrink-0">
            <NoticeBanner tone="danger" onDismiss={() => setStageError("")}>
              {stageError}
            </NoticeBanner>
          </div>
        )}

        {stage === "approvals" && (
          <UnifiedApprovalsPage
            session={session}
            ontologies={ontologies}
            initialApprovalId={focusedApprovalId}
          />
        )}

        {stage === "notifications" && (
          <NotificationsHubPage
            session={session}
            liveConnected={notifyLiveConnected}
            onInboxChanged={onInboxChanged}
            onOpenNotification={handlePortalNotificationOpen}
          />
        )}

        {stage === "app" && embeddedApp && (
          <div
            className="flex-1 min-h-0 flex flex-col overflow-hidden"
            data-testid="portal-embedded-app"
            data-app-name={embeddedApp.app.apiName}
          >
            <div
              className="h-11 px-5 border-b flex items-center justify-between gap-2 shrink-0"
              style={{ borderColor: "var(--er-line)", background: "var(--er-subtle)" }}
            >
              <div className="flex items-center gap-2">
                <ModernButton
                  size="sm"
                  variant="ghost"
                  icon={<ArrowLeft size={13} />}
                  onPress={() => setStage("home")}
                >
                  {t("workspace.portal.backToHome")}
                </ModernButton>
                <span className="text-[13px] font-semibold">
                  {embeddedApp.app.displayName || embeddedApp.app.apiName}
                </span>
              </div>
            </div>
            <div className="flex-1 min-h-0 overflow-y-auto p-5">
              <Suspense fallback={<Spinner label="Loading app..." />}>
                <WorkshopAppRenderer
                  appSpec={embeddedApp.app}
                  ontology={embeddedApp.ontology}
                  session={{ ...session, ontology: embeddedApp.ontology.apiName }}
                  initialPageId={embeddedApp.pageId}
                  initialSavedViewId={embeddedApp.savedViewId}
                />
              </Suspense>
            </div>
          </div>
        )}

        {stage === "board-detail" && embeddedBoard && (
          <div className="flex-1 min-h-0 flex flex-col overflow-hidden" data-testid="portal-embedded-board">
            <div
              className="h-11 px-5 border-b flex items-center justify-between gap-2 shrink-0"
              style={{ borderColor: "var(--er-line)", background: "var(--er-subtle)" }}
            >
              <div className="flex items-center gap-2">
                <ModernButton
                  size="sm"
                  variant="ghost"
                  icon={<ArrowLeft size={13} />}
                  onPress={() => setStage("home")}
                >
                  {t("workspace.portal.backToHome")}
                </ModernButton>
                <BarChart3 size={14} style={{ color: "var(--er-accent)" }} aria-hidden="true" />
                <span className="text-[13px] font-semibold">{embeddedBoard.board.name}</span>
              </div>
              <span className="text-[12px] er-mono" style={{ color: "var(--er-text-3)" }}>
                {embeddedBoard.ontology} · {embeddedBoard.board.cards.length} cards
              </span>
            </div>
            <div className="flex-1 min-h-0 overflow-y-auto p-6">
              <div className="max-w-[1080px] mx-auto grid grid-cols-1 md:grid-cols-2 gap-4">
                {embeddedBoard.board.cards.map((card, idx) => (
                  <div
                    key={String(card.id ?? idx)}
                    className="p-4 rounded-[6px] border flex flex-col gap-2"
                    style={{ borderColor: "var(--er-line)", background: "var(--er-subtle)" }}
                  >
                    <div className="flex items-center justify-between gap-2">
                      <strong className="text-[14px]">{String(card.title || card.id || `Card ${idx + 1}`)}</strong>
                      <span className="text-[11px] er-mono px-1.5 py-0.5 rounded" style={{ background: "var(--er-canvas)", color: "var(--er-text-2)" }}>
                        {String(card.kind || card.cardKind || "card")}
                      </span>
                    </div>
                    <div className="text-[12px]" style={{ color: "var(--er-text-2)" }}>
                      {String(card.objectType || "—")}
                      {card.groupBy ? ` · groupBy: ${String(card.groupBy)}` : ""}
                      {card.metricOp ? ` · ${String(card.metricOp)}` : ""}
                    </div>
                  </div>
                ))}
              </div>
            </div>
          </div>
        )}

        {stage === "report-detail" && embeddedReport && (
          <div className="flex-1 min-h-0 flex flex-col overflow-hidden" data-testid="portal-embedded-report">
            <div
              className="h-11 px-5 border-b flex items-center justify-between gap-2 shrink-0"
              style={{ borderColor: "var(--er-line)", background: "var(--er-subtle)" }}
            >
              <div className="flex items-center gap-2">
                <ModernButton
                  size="sm"
                  variant="ghost"
                  icon={<ArrowLeft size={13} />}
                  onPress={() => setStage("reports")}
                >
                  {t("workspace.portal.backToHome")}
                </ModernButton>
                <span className="text-[13px] font-semibold">{embeddedReport.evaluated.title}</span>
              </div>
              <ModernButton
                size="sm"
                variant="secondary"
                icon={<Download size={13} />}
                isDisabled={embeddedReport.evaluated.preview}
                onPress={() => void handleExportReportPdf()}
              >
                PDF
              </ModernButton>
            </div>
            <div className="flex-1 min-h-0 overflow-y-auto p-6">
              <div className="max-w-[960px] mx-auto flex flex-col gap-4">
                {embeddedReport.evaluated.preview && (
                  <div
                    role="status"
                    className="p-3 rounded-[6px] border text-[13px]"
                    style={{ borderColor: "var(--er-line)", background: "var(--er-subtle)" }}
                    data-testid="report-preview-notice"
                  >
                    <strong>{t("liveReports.previewIncompleteTitle")}</strong>{" "}
                    {t("liveReports.previewIncompleteDesc", { params: (embeddedReport.evaluated.missingParameters ?? []).join(", ") })}
                  </div>
                )}
                {(embeddedReport.evaluated.sections ?? []).map((sec, idx) => (
                  <section
                    key={idx}
                    className="p-4 rounded-[6px] border"
                    style={{ borderColor: "var(--er-line)", background: "var(--er-canvas)" }}
                  >
                    <h3 className="text-[14px] font-semibold m-0 mb-2">{sec.title || `Section ${idx + 1}`}</h3>
                    <div className="text-[13px] whitespace-pre-wrap" style={{ color: "var(--er-text-2)" }}>
                      {sec.error ||
                        sec.markdown ||
                        (sec.timeseriesStats
                          ? `Points: ${sec.timeseriesStats.count} · Min ${sec.timeseriesStats.min.toFixed(2)} · Avg ${sec.timeseriesStats.avg.toFixed(2)} · Max ${sec.timeseriesStats.max.toFixed(2)}`
                          : sec.spatialFeatures
                            ? `${sec.spatialFeatures.length} geospatial features`
                            : sec.quiverCard
                              ? `${sec.quiverCard.boardName || sec.quiverCard.boardId}: ${sec.quiverCard.metricValue ?? `${sec.quiverCard.buckets?.length ?? 0} buckets`}`
                              : sec.scenarioSummary
                                ? `${sec.scenarioSummary.title || sec.scenarioSummary.scenarioId}: +${sec.scenarioSummary.createdCount} / ~${sec.scenarioSummary.modifiedCount} / -${sec.scenarioSummary.deletedCount}`
                                : sec.metricValue !== undefined && sec.metricValue !== null
                                  ? `${sec.metricValue}${sec.unit ? ` ${sec.unit}` : ""}`
                                  : sec.rowCount !== undefined
                                    ? `${sec.rowCount} rows`
                                    : "—")}
                    </div>
                  </section>
                ))}
              </div>
            </div>
          </div>
        )}

        {(stage === "home" || stage === "reports") && (
          <div className="flex-1 min-h-0 overflow-y-auto p-6">
            <div className="max-w-[1200px] mx-auto flex flex-col gap-6">
              {stage === "home" && (
                <section className="flex flex-col gap-3">
                  <h2 className="text-[16px] font-semibold m-0">{t("workspace.portal.appsSection")}</h2>
                  {portalMe.accessibleApps.length === 0 ? (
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
                          <div className="flex justify-end">
                            <ModernButton
                              size="sm"
                              variant="primary"
                              loading={stageLoading}
                              onPress={() => void openEmbeddedApp(app.ontology, app.appName)}
                            >
                              {t("workspace.portal.openApp")}
                            </ModernButton>
                          </div>
                        </div>
                      ))}
                    </div>
                  )}
                </section>
              )}

              {/* Standalone external apps shown ONLY when deployment URLs are configured */}
              {stage === "home" && standaloneApps.length > 0 && (
                <section className="flex flex-col gap-3" data-testid="portal-standalone-apps">
                  <h2 className="text-[16px] font-semibold m-0">
                    {isEn ? "Standalone Applications" : "独立应用"}
                  </h2>
                  <div className="grid grid-cols-1 md:grid-cols-3 gap-4">
                    {standaloneApps.map((ext) => (
                      <a
                        key={ext.id}
                        href={ext.url}
                        className="p-4 rounded-[6px] border flex flex-col justify-between gap-2 no-underline hover:bg-[var(--er-subtle)]"
                        style={{ borderColor: "var(--er-line)", color: "var(--er-text)" }}
                      >
                        <div className="flex items-center justify-between gap-2">
                          <span className="text-[14px] font-semibold">{ext.label}</span>
                          <ExternalLink size={14} style={{ color: "var(--er-accent)" }} aria-hidden="true" />
                        </div>
                        <span className="text-[12px]" style={{ color: "var(--er-text-2)" }}>
                          {ext.desc}
                        </span>
                      </a>
                    ))}
                  </div>
                </section>
              )}

              {stage === "home" && (activeWorkspace?.pinnedBoards?.length ?? 0) > 0 && (
                <section className="flex flex-col gap-3" data-testid="portal-pinned-boards">
                  <h2 className="text-[16px] font-semibold m-0">{t("workspace.portal.boardsSection")}</h2>
                  <div className="grid grid-cols-1 md:grid-cols-3 gap-4">
                    {(activeWorkspace?.pinnedBoards ?? []).map((pb) => (
                      <div
                        key={`${pb.ontology}:${pb.boardId}`}
                        className="p-4 rounded-[6px] border flex flex-col justify-between gap-2"
                        style={{ background: "var(--er-subtle)", borderColor: "var(--er-line)" }}
                      >
                        <div>
                          <div className="text-[14px] font-semibold flex items-center gap-1.5">
                            <BarChart3 size={14} style={{ color: "var(--er-accent)" }} aria-hidden="true" />
                            <span>{pb.label || pb.boardId}</span>
                          </div>
                          {pb.description && (
                            <div className="text-[12px] mt-1" style={{ color: "var(--er-text-2)" }}>
                              {pb.description}
                            </div>
                          )}
                          <div className="text-[12px] er-mono mt-0.5" style={{ color: "var(--er-text-3)" }}>
                            {pb.ontology}
                          </div>
                        </div>
                        <div className="flex justify-end">
                          <ModernButton
                            size="sm"
                            variant="secondary"
                            loading={stageLoading}
                            onPress={() => void openEmbeddedBoard(pb.ontology, pb.boardId)}
                          >
                            {t("workspace.portal.openBoard")}
                          </ModernButton>
                        </div>
                      </div>
                    ))}
                  </div>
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
                        <div>
                          <div className="text-[14px] font-semibold">{rep.label || rep.reportId}</div>
                          <div className="text-[12px] er-mono mt-0.5" style={{ color: "var(--er-text-3)" }}>
                            {rep.ontology}
                          </div>
                        </div>
                        <div className="flex justify-end">
                          <ModernButton
                            size="sm"
                            variant="secondary"
                            loading={stageLoading}
                            onPress={() => void openEmbeddedReport(rep.ontology, rep.reportId)}
                          >
                            {t("workspace.portal.openReport")}
                          </ModernButton>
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

      {cmdkOpen && (
        <div
          className="fixed inset-0 z-[90] flex items-start justify-center pt-20 px-4"
          style={{ background: "rgba(2, 6, 23, 0.72)" }}
          onClick={() => setCmdkOpen(false)}
        >
          <div
            role="dialog"
            aria-modal="true"
            data-testid="portal-cmdk-dialog"
            className="w-full max-w-[560px] rounded-[8px] border overflow-hidden flex flex-col"
            style={{
              background: "var(--er-canvas)",
              borderColor: "var(--er-line)",
              boxShadow: "var(--er-shadow-overlay)",
            }}
            onClick={(e) => e.stopPropagation()}
          >
            <div className="flex items-center gap-2 px-3 py-2.5 border-b" style={{ borderColor: "var(--er-line)" }}>
              <Search size={15} style={{ color: "var(--er-text-2)" }} aria-hidden="true" />
              <input
                type="text"
                autoFocus
                value={cmdkQuery}
                onChange={(e) => setCmdkQuery(e.target.value)}
                placeholder={t("workspace.portal.searchPlaceholder")}
                data-testid="portal-cmdk-input"
                className="flex-1 bg-transparent border-0 outline-none text-[13.5px]"
                style={{ color: "var(--er-text)" }}
              />
              <button
                type="button"
                aria-label="Close"
                onClick={() => setCmdkOpen(false)}
                className="p-1 rounded border-0 bg-transparent cursor-pointer"
                style={{ color: "var(--er-text-2)" }}
              >
                <X size={14} />
              </button>
            </div>
            <div className="max-h-[340px] overflow-y-auto p-2 flex flex-col gap-1">
              {cmdkLoading ? (
                <div className="py-6 text-center">
                  <Spinner />
                </div>
              ) : cmdkHits.length === 0 ? (
                <div className="py-6 text-center text-[12.5px]" style={{ color: "var(--er-text-2)" }}>
                  {t("workspace.portal.searchEmpty")}
                </div>
              ) : (
                cmdkHits.map((hit) => (
                  <button
                    key={`${hit.kind}:${hit.ontology}:${hit.resourceId}:${hit.pageId ?? ""}`}
                    type="button"
                    data-testid={`portal-cmdk-hit-${hit.kind}-${hit.resourceId}`}
                    onClick={() => handleSelectSearchHit(hit)}
                    className="w-full text-left px-3 py-2 rounded-[5px] border-0 bg-transparent hover:bg-[var(--er-subtle)] flex items-center justify-between gap-3 cursor-pointer"
                    style={{ color: "var(--er-text)" }}
                  >
                    <div className="min-w-0">
                      <div className="text-[13px] font-medium truncate">{hit.title}</div>
                      <div className="text-[11.5px] er-mono truncate" style={{ color: "var(--er-text-3)" }}>
                        {hit.ontology} · {hit.resourceId}
                      </div>
                    </div>
                    <span
                      className="text-[11px] px-1.5 py-0.5 rounded shrink-0"
                      style={{ background: "var(--er-accent-bg)", color: "var(--er-accent)" }}
                    >
                      {hit.kind === "app"
                        ? t("workspace.portal.searchKindApp")
                        : hit.kind === "report"
                          ? t("workspace.portal.searchKindReport")
                          : hit.kind === "board"
                            ? t("workspace.portal.searchKindBoard")
                            : t("workspace.portal.searchKindAgent")}
                    </span>
                  </button>
                ))
              )}
            </div>
          </div>
        </div>
      )}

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

      <OverlayDrawer
        open={wsDrawerOpen}
        onClose={() => setWsDrawerOpen(false)}
        title={isEn ? "Create Portal Workspace" : "新建业务工作空间"}
        hasUnsavedChanges={Boolean(wsSlug || wsName)}
        footer={
          <>
            <ModernButton variant="secondary" onPress={() => setWsDrawerOpen(false)}>
              {isEn ? "Cancel" : "取消"}
            </ModernButton>
            <ModernButton
              variant="primary"
              loading={wsSaving}
              onPress={() => void handleCreateWorkspace()}
              data-testid="portal-save-workspace-btn"
            >
              {isEn ? "Create" : "创建"}
            </ModernButton>
          </>
        }
      >
        <div className="flex flex-col gap-3">
          {wsErr && <NoticeBanner tone="danger">{wsErr}</NoticeBanner>}
          <TextField
            label={isEn ? "Workspace Slug" : "工作空间标识"}
            required
            value={wsSlug}
            onChange={setWsSlug}
            placeholder="supply_ops_desk"
            data-testid="portal-ws-slug-input"
          />
          <TextField
            label={isEn ? "Display Name" : "工作空间名称"}
            value={wsName}
            onChange={setWsName}
            placeholder={isEn ? "Supply Ops Desk" : "供应链运营工作台"}
            data-testid="portal-ws-name-input"
          />
        </div>
      </OverlayDrawer>
    </div>
  );
}
