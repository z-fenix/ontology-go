import {
  ArrowLeft,
  Bell,
  BookOpen,
  ClipboardCheck,
  Download,
  Edit3,
  Globe,
  Home,
  LayoutDashboard,
  LayoutGrid,
  LogOut,
  Moon,
  Plus,
  RefreshCw,
  Search,
  Settings2,
  ShieldCheck,
  Sparkles,
  Sun,
  Trash2,
  UserCheck,
} from "lucide-react";
import { useCallback, useEffect, useMemo, useRef, useState } from "react";
import { useTranslation } from "react-i18next";
import {
  ApiError,
  createPortalWorkspace,
  deletePortalWorkspace,
  exportLiveReportPDF,
  getCompiledOntology,
  getWorkshopApp,
  listLiveReports,
  listPortalWorkspaces,
  renderLiveReport,
  updatePortalWorkspace,
  type SessionConfig,
} from "../api";
import { MarkdownContent } from "../components/MarkdownContent";
import {
  Badge,
  Button,
  Callout,
  Card,
  CardBody,
  CardHeader,
  Drawer,
  EmptyState,
  FieldLabel,
  Input,
  Select,
  Spinner,
  Switch,
  Textarea,
  useToast,
} from "../design-system";
import { getCurrentLocale, setAppLocale } from "../i18n";
import { resolveSensitivityLabel, translateApiError } from "../i18n/ontology";
import type {
  CompiledOntology,
  EvaluatedLiveReport,
  I18nMap,
  LiveReport,
  NotificationInboxItem,
  OntologySummary,
  PortalMeResponse,
  PortalPinnedAgent,
  PortalPinnedApp,
  PortalPinnedReport,
  PortalWorkspace,
} from "../types";
import { resolvePortalLink, type ApprovalTarget, type ConsolePage } from "../utils/portalLink";
import { WorkshopAipAgentWidget } from "../views/AdvancedWorkshopWidgets";
import { WorkshopAppRenderer } from "../views/ViewEngine";
import { NotificationsView } from "./NotificationsView";
import { PortalApprovalsView } from "./PortalApprovalsView";

const DEMO_PERSONAS = [
  { username: "alice", zh: "Alice · 平台管理员", en: "Alice · Platform Admin", clearance: "RESTRICTED" },
  { username: "bob", zh: "Bob · 供应链运营", en: "Bob · Supply Chain Ops", clearance: "CONFIDENTIAL" },
  { username: "finance_zhang", zh: "张敏 · 财务审批", en: "Zhang Min · Finance Approver", clearance: "CONFIDENTIAL" },
  { username: "engineer_li", zh: "李工 · 航材工程师", en: "Engineer Li · MRO Specialist", clearance: "INTERNAL" },
  { username: "li_wen", zh: "李文 · 企业工作台", en: "Li Wen · Workbench User", clearance: "INTERNAL" },
];

type PortalStage =
  | { kind: "home" }
  | { kind: "app"; ontology: string; appName: string; pageId?: string; savedViewId?: string; varParams?: Record<string, string>; label?: string }
  | { kind: "report"; ontology: string; reportId: string; label?: string }
  | { kind: "inbox" }
  | { kind: "approvals"; target?: ApprovalTarget };

/** Says that a link leads to the console, on the stage where it was opened. */
interface ConsoleOnlyNotice {
  page: ConsolePage;
  stage: PortalStage;
}

/** Follows a link from the given stage. */
function followLink(
  link: string,
  ontology: string,
  from: PortalStage,
  apps: PortalMeResponse["accessibleApps"],
): { stage: PortalStage; notice: ConsoleOnlyNotice | null } {
  const to = resolvePortalLink(link, ontology, apps);
  return to.kind === "console" ? { stage: from, notice: { page: to.page, stage: from } } : { stage: to, notice: null };
}

function localizedLabel(i18n: I18nMap | undefined, fallback: string, locale: string): string {
  const entry = i18n?.[locale] ?? i18n?.[locale.startsWith("en") ? "en-US" : "zh-CN"];
  return entry?.displayName || fallback;
}

function localizedDesc(i18n: I18nMap | undefined, fallback: string | undefined, locale: string): string {
  const entry = i18n?.[locale] ?? i18n?.[locale.startsWith("en") ? "en-US" : "zh-CN"];
  return entry?.description || fallback || "";
}

export interface PortalWorkspaceViewProps {
  session: SessionConfig;
  portalMe: PortalMeResponse;
  ontologies: OntologySummary[];
  /** The link ("?page=…") that the user came with, if the portal has to answer it. */
  initialLink?: string;
  userDisplayName?: string;
  userClearance?: string;
  userOrgId?: string;
  unreadNotifications: number;
  notifyLiveConnected: boolean;
  onInboxChanged: (items: NotificationInboxItem[], unread: number) => void;
  /** Called for every opened notification. Without onSwitchToConsole the portal then follows its link itself. */
  onOpenNotification: (item: NotificationInboxItem) => void;
  onSessionChange: (patch: Partial<SessionConfig>) => void;
  onSwitchToConsole?: () => void;
  /** Missing where the demo accounts cannot be used. */
  onSwitchDemoUser?: (username: string) => void;
  /** Present only when the signed-in user is eligible for the redesigned edition. */
  onSwitchToModern?: () => void;
  onLogoutSSO: () => void;
  onRefreshPortal: () => Promise<void> | void;
  theme: "light" | "dark";
  onToggleTheme: () => void;
}

export function PortalWorkspaceView({
  session,
  portalMe,
  ontologies,
  initialLink = "",
  userDisplayName,
  userClearance = "INTERNAL",
  userOrgId = "default",
  unreadNotifications,
  notifyLiveConnected,
  onInboxChanged,
  onOpenNotification,
  onSessionChange,
  onSwitchToConsole,
  onSwitchDemoUser,
  onSwitchToModern,
  onLogoutSSO,
  onRefreshPortal,
  theme,
  onToggleTheme,
}: PortalWorkspaceViewProps) {
  const { t } = useTranslation();
  const locale = getCurrentLocale();
  const isEn = locale === "en-US";
  const { toast } = useToast();

  const [selectedWsId, setSelectedWsId] = useState<string>(() => portalMe.workspaces[0]?.id || "");
  const [opened] = useState(() => followLink(initialLink, session.ontology, { kind: "home" }, portalMe.accessibleApps));
  const [stage, setStage] = useState<PortalStage>(opened.stage);
  const [notice, setNotice] = useState<ConsoleOnlyNotice | null>(opened.notice);
  const noticeRef = useRef<HTMLDivElement | null>(null);
  const [searchQuery, setSearchQuery] = useState("");
  const [userMenuOpen, setUserMenuOpen] = useState(false);

  // On-demand compiled ontology cache so launching apps from any authorized ontology works smoothly.
  const [compiledCache, setCompiledCache] = useState<Record<string, CompiledOntology>>({});
  const [loadingOnt, setLoadingOnt] = useState(false);
  const [appLoadErr, setAppLoadErr] = useState("");

  // Inline Live Report evaluation state
  const [evaluatedReport, setEvaluatedReport] = useState<EvaluatedLiveReport | null>(null);
  const [loadingReport, setLoadingReport] = useState(false);
  const [reportErr, setReportErr] = useState("");
  const [exportingPdf, setExportingPdf] = useState(false);

  // AIP Copilot slide-over drawer
  const [copilotOpen, setCopilotOpen] = useState(false);
  const [selectedAgentKey, setSelectedAgentKey] = useState("");

  // Admin Workspace Manager drawer
  const [managerOpen, setManagerOpen] = useState(false);
  const [adminWorkspaces, setAdminWorkspaces] = useState<PortalWorkspace[]>([]);
  const [loadingAdminWs, setLoadingAdminWs] = useState(false);
  const [editingId, setEditingId] = useState<string | null>(null);
  const [formSlug, setFormSlug] = useState("");
  const [formDisplayName, setFormDisplayName] = useState("");
  const [formDescription, setFormDescription] = useState("");
  const [formTargetGroups, setFormTargetGroups] = useState("");
  const [formTargetRoles, setFormTargetRoles] = useState("");
  const [formSortOrder, setFormSortOrder] = useState(0);
  const [formShowInbox, setFormShowInbox] = useState(true);
  const [formAllowConsoleSwitch, setFormAllowConsoleSwitch] = useState(false);
  const [formSelectedApps, setFormSelectedApps] = useState<string[]>([]);
  const [formReportsText, setFormReportsText] = useState("");
  const [formSelectedAgents, setFormSelectedAgents] = useState<string[]>([]);
  const [savingWs, setSavingWs] = useState(false);
  const [knownReports, setKnownReports] = useState<LiveReport[]>([]);

  // Keep selected workspace synced when portalMe reloads
  useEffect(() => {
    if (portalMe.workspaces.length === 0) {
      setSelectedWsId("");
      return;
    }
    if (!portalMe.workspaces.some((w) => w.id === selectedWsId)) {
      setSelectedWsId(portalMe.workspaces[0].id);
    }
  }, [portalMe.workspaces, selectedWsId]);

  const activeWorkspace = useMemo(
    () => portalMe.workspaces.find((w) => w.id === selectedWsId) ?? portalMe.workspaces[0] ?? null,
    [portalMe.workspaces, selectedWsId],
  );

  const ensureCompiledOntology = useCallback(
    async (ontologyName: string): Promise<CompiledOntology | null> => {
      if (!ontologyName) return null;
      if (compiledCache[ontologyName]) return compiledCache[ontologyName];
      setLoadingOnt(true);
      setAppLoadErr("");
      try {
        const c = await getCompiledOntology({ ...session, ontology: ontologyName, branch: "main" });
        setCompiledCache((prev) => ({ ...prev, [ontologyName]: c }));
        return c;
      } catch (e) {
        setAppLoadErr(translateApiError(e, t));
        return null;
      } finally {
        setLoadingOnt(false);
      }
    },
    [compiledCache, session, t],
  );

  const handleOpenNotification = (item: NotificationInboxItem) => {
    onOpenNotification(item);
    if (onSwitchToConsole) return;
    const next = followLink(item.deepLink ?? "", item.ontology ?? "", stage, portalMe.accessibleApps);
    setStage(next.stage);
    setNotice(next.notice);
  };

  // The inbox can be scrolled far down when the notice appears above it.
  useEffect(() => {
    if (notice) noticeRef.current?.scrollIntoView({ block: "nearest" });
  }, [notice]);

  // Load compiled ontology whenever launching an app stage or opening Copilot
  useEffect(() => {
    if (stage.kind === "app") {
      void ensureCompiledOntology(stage.ontology);
    }
  }, [stage, ensureCompiledOntology]);

  const loadLiveReportStage = useCallback(
    async (ontologyName: string, reportId: string) => {
      setLoadingReport(true);
      setReportErr("");
      setEvaluatedReport(null);
      try {
        const ev = await renderLiveReport({ ...session, ontology: ontologyName, branch: "main" }, reportId);
        setEvaluatedReport(ev);
      } catch (e) {
        setReportErr(translateApiError(e, t));
      } finally {
        setLoadingReport(false);
      }
    },
    [session, t],
  );

  useEffect(() => {
    if (stage.kind === "report") {
      void loadLiveReportStage(stage.ontology, stage.reportId);
    }
  }, [stage, loadLiveReportStage]);

  const copilotAgents = useMemo(() => {
    if (activeWorkspace && activeWorkspace.pinnedAgents.length > 0) {
      return activeWorkspace.pinnedAgents.map((a) => ({
        key: `${a.ontology}:${a.agentName}`,
        ontology: a.ontology,
        agentName: a.agentName,
        label: a.label || a.agentName,
        description: a.description || "",
      }));
    }
    return portalMe.accessibleAgents.map((a) => ({
      key: `${a.ontology}:${a.agentName}`,
      ontology: a.ontology,
      agentName: a.agentName,
      label: a.displayName || a.agentName,
      description: a.description || "",
    }));
  }, [activeWorkspace, portalMe.accessibleAgents]);

  const activeCopilotAgent = useMemo(
    () => copilotAgents.find((a) => a.key === selectedAgentKey) ?? copilotAgents[0] ?? null,
    [copilotAgents, selectedAgentKey],
  );

  useEffect(() => {
    if (copilotOpen && activeCopilotAgent) {
      void ensureCompiledOntology(activeCopilotAgent.ontology);
    }
  }, [copilotOpen, activeCopilotAgent, ensureCompiledOntology]);

  const openWorkspaceManager = useCallback(async () => {
    setManagerOpen(true);
    setLoadingAdminWs(true);
    try {
      const [wsList, rptList] = await Promise.all([
        listPortalWorkspaces(session),
        listLiveReports(session).catch(() => [] as LiveReport[]),
      ]);
      setAdminWorkspaces(wsList);
      setKnownReports(rptList);
    } catch (e) {
      toast(translateApiError(e, t), { tone: "danger" });
    } finally {
      setLoadingAdminWs(false);
    }
  }, [session, toast, t]);

  const resetForm = () => {
    setEditingId(null);
    setFormSlug("");
    setFormDisplayName("");
    setFormDescription("");
    setFormTargetGroups("");
    setFormTargetRoles("");
    setFormSortOrder(0);
    setFormShowInbox(true);
    setFormAllowConsoleSwitch(false);
    setFormSelectedApps([]);
    setFormReportsText("");
    setFormSelectedAgents([]);
  };

  const loadWorkspaceIntoForm = (ws: PortalWorkspace) => {
    setEditingId(ws.id);
    setFormSlug(ws.slug);
    setFormDisplayName(ws.displayName);
    setFormDescription(ws.description || "");
    setFormTargetGroups((ws.targetGroups ?? []).join(", "));
    setFormTargetRoles((ws.targetRoles ?? []).join(", "));
    setFormSortOrder(ws.sortOrder ?? 0);
    setFormShowInbox(ws.showInbox);
    setFormAllowConsoleSwitch(ws.allowConsoleSwitch);
    setFormSelectedApps((ws.pinnedApps ?? []).map((a) => `${a.ontology}:${a.appName}`));
    setFormReportsText((ws.pinnedReports ?? []).map((r) => `${r.ontology}:${r.reportId}`).join("\n"));
    setFormSelectedAgents((ws.pinnedAgents ?? []).map((a) => `${a.ontology}:${a.agentName}`));
  };

  const handleSaveWorkspace = async () => {
    const pinnedApps: PortalPinnedApp[] = formSelectedApps
      .map((key) => {
        const [ontology, appName] = key.split(":");
        const found = portalMe.accessibleApps.find((a) => a.ontology === ontology && a.appName === appName);
        return {
          ontology,
          appName,
          label: found?.displayName || appName,
          description: found?.description || "",
          icon: found?.icon || "",
          i18n: found?.i18n,
        };
      })
      .filter((a) => a.ontology && a.appName);

    const pinnedReports: PortalPinnedReport[] = formReportsText
      .split("\n")
      .map((line) => line.trim())
      .filter(Boolean)
      .map((line) => {
        const [ontology, reportId] = line.split(":");
        const found = knownReports.find((r) => r.reportId === (reportId || "").trim());
        return {
          ontology: (ontology || "").trim(),
          reportId: (reportId || "").trim(),
          label: found?.title || "",
          description: found?.description || "",
        };
      })
      .filter((r) => r.ontology && r.reportId);

    const pinnedAgents: PortalPinnedAgent[] = formSelectedAgents
      .map((key) => {
        const [ontology, agentName] = key.split(":");
        const found = portalMe.accessibleAgents.find((a) => a.ontology === ontology && a.agentName === agentName);
        return {
          ontology,
          agentName,
          label: found?.displayName || agentName,
          description: found?.description || "",
        };
      })
      .filter((a) => a.ontology && a.agentName);

    const payload: Partial<PortalWorkspace> = {
      slug: formSlug.trim(),
      displayName: formDisplayName.trim() || formSlug.trim(),
      description: formDescription.trim(),
      icon: "layout-grid",
      targetGroups: formTargetGroups
        .split(",")
        .map((s) => s.trim())
        .filter(Boolean),
      targetRoles: formTargetRoles
        .split(",")
        .map((s) => s.trim())
        .filter(Boolean),
      pinnedApps,
      pinnedReports,
      pinnedAgents,
      showInbox: formShowInbox,
      allowConsoleSwitch: formAllowConsoleSwitch,
      sortOrder: Number(formSortOrder) || 0,
    };

    setSavingWs(true);
    try {
      if (editingId) {
        await updatePortalWorkspace(session, editingId, payload);
      } else {
        await createPortalWorkspace(session, payload);
      }
      toast(t("portal.savedToast"), { tone: "success" });
      resetForm();
      const refreshed = await listPortalWorkspaces(session);
      setAdminWorkspaces(refreshed);
      await onRefreshPortal();
    } catch (e) {
      toast(translateApiError(e, t), { tone: "danger" });
    } finally {
      setSavingWs(false);
    }
  };

  const handleDeleteWorkspace = async (id: string) => {
    try {
      await deletePortalWorkspace(session, id);
      toast(t("portal.deletedToast"), { tone: "success" });
      if (editingId === id) resetForm();
      const refreshed = await listPortalWorkspaces(session);
      setAdminWorkspaces(refreshed);
      await onRefreshPortal();
    } catch (e) {
      toast(translateApiError(e, t), { tone: "danger" });
    }
  };

  const handleExportPdf = async () => {
    if (stage.kind !== "report") return;
    setExportingPdf(true);
    try {
      const res = await exportLiveReportPDF({ ...session, ontology: stage.ontology, branch: "main" }, stage.reportId);
      const url = URL.createObjectURL(res.blob);
      const a = document.createElement("a");
      a.href = url;
      a.download = res.filename || `${stage.reportId}.pdf`;
      a.click();
      URL.revokeObjectURL(url);
    } catch (e) {
      toast(translateApiError(e, t), { tone: "danger" });
    } finally {
      setExportingPdf(false);
    }
  };

  const pinnedApps = activeWorkspace?.pinnedApps ?? [];
  const pinnedReports = activeWorkspace?.pinnedReports ?? [];
  const showInbox = activeWorkspace ? activeWorkspace.showInbox : true;

  const q = searchQuery.trim().toLowerCase();
  const filteredPinnedApps = useMemo(
    () =>
      pinnedApps.filter((a) => {
        if (!q) return true;
        const lbl = localizedLabel(a.i18n, a.label || a.appName, locale).toLowerCase();
        return lbl.includes(q) || a.appName.toLowerCase().includes(q) || a.ontology.toLowerCase().includes(q);
      }),
    [pinnedApps, q, locale],
  );
  const filteredPinnedReports = useMemo(
    () =>
      pinnedReports.filter((r) => {
        if (!q) return true;
        return (r.label || r.reportId).toLowerCase().includes(q) || r.ontology.toLowerCase().includes(q);
      }),
    [pinnedReports, q],
  );
  const filteredAccessibleApps = useMemo(
    () =>
      portalMe.accessibleApps.filter((a) => {
        if (!q) return true;
        const lbl = localizedLabel(a.i18n, a.displayName || a.appName, locale).toLowerCase();
        return lbl.includes(q) || a.appName.toLowerCase().includes(q) || a.ontology.toLowerCase().includes(q);
      }),
    [portalMe.accessibleApps, q, locale],
  );

  const activeAppCompiled = stage.kind === "app" ? compiledCache[stage.ontology] : undefined;
  const activeAppSpec =
    stage.kind === "app" && activeAppCompiled ? activeAppCompiled.workshopApps?.[stage.appName] : undefined;

  const initials = (session.actor || "U").slice(0, 2).toUpperCase();

  return (
    <div
      className="flex h-screen overflow-hidden"
      data-testid="carbon-operational-portal"
      style={{ background: "var(--bg-canvas)", color: "var(--text-primary)" }}
    >
      {/* STREAMLINED FRONTLINE LEFT NAVIGATION */}
      <aside
        className="w-[236px] shrink-0 flex flex-col select-none"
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
            <LayoutGrid size={15} />
          </div>
          <div className="min-w-0">
            <div className="text-[13.5px] font-bold tracking-tight truncate">{t("portal.brandTitle")}</div>
            <div className="text-[10.5px] truncate" style={{ color: "var(--text-muted)" }}>
              {activeWorkspace ? activeWorkspace.displayName : t("portal.allAccessibleWorkspace")}
            </div>
          </div>
        </div>

        <nav className="flex-1 overflow-y-auto px-2.5 py-3 flex flex-col gap-4">
          <div className="flex flex-col gap-1">
            <button
              type="button"
              data-testid="portal-nav-home"
              onClick={() => setStage({ kind: "home" })}
              className="flex items-center gap-2.5 w-full rounded-[8px] px-2.5 py-2 text-[13px] border text-left cursor-pointer transition-colors"
              style={
                stage.kind === "home"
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
              <Home size={15} />
              <span className="truncate">{t("portal.navHome")}</span>
            </button>

            {showInbox && (
              <button
                type="button"
                data-testid="portal-nav-inbox"
                onClick={() => setStage({ kind: "inbox" })}
                className="flex items-center gap-2.5 w-full rounded-[8px] px-2.5 py-2 text-[13px] border text-left cursor-pointer transition-colors"
                style={
                  stage.kind === "inbox"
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
                <Bell size={15} />
                <span className="truncate">{t("portal.navInbox")}</span>
                {unreadNotifications > 0 && (
                  <span className="ml-auto">
                    <Badge tone="red" mono className="px-1.5 py-0 text-[10.5px]">
                      {unreadNotifications > 99 ? "99+" : unreadNotifications}
                    </Badge>
                  </span>
                )}
              </button>
            )}

            <button
              type="button"
              data-testid="portal-nav-approvals"
              onClick={() => setStage({ kind: "approvals" })}
              className="flex items-center gap-2.5 w-full rounded-[8px] px-2.5 py-2 text-[13px] border text-left cursor-pointer transition-colors"
              style={
                stage.kind === "approvals"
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
              <ClipboardCheck size={15} />
              <span className="truncate">{t("portal.navApprovals")}</span>
            </button>
          </div>

          {/* Pinned Apps */}
          {pinnedApps.length > 0 && (
            <div>
              <div className="px-2.5 pb-1.5 text-[11px] font-semibold tracking-wide" style={{ color: "var(--text-faint)" }}>
                {t("portal.navPinnedApps")}
              </div>
              <div className="flex flex-col gap-0.5">
                {pinnedApps.map((app) => {
                  const active =
                    stage.kind === "app" && stage.ontology === app.ontology && stage.appName === app.appName;
                  const lbl = localizedLabel(app.i18n, app.label || app.appName, locale);
                  return (
                    <button
                      key={`${app.ontology}:${app.appName}:${app.pageId || ""}`}
                      type="button"
                      data-testid={`portal-sidebar-app-${app.appName}`}
                      onClick={() =>
                        setStage({
                          kind: "app",
                          ontology: app.ontology,
                          appName: app.appName,
                          pageId: app.pageId,
                          label: lbl,
                        })
                      }
                      className="flex items-center gap-2.5 w-full rounded-[8px] px-2.5 py-2 text-[12.5px] border text-left cursor-pointer transition-colors"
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
                      <LayoutDashboard size={14} className="shrink-0" />
                      <span className="truncate">{lbl}</span>
                    </button>
                  );
                })}
              </div>
            </div>
          )}

          {/* Pinned Live Reports */}
          {pinnedReports.length > 0 && (
            <div>
              <div className="px-2.5 pb-1.5 text-[11px] font-semibold tracking-wide" style={{ color: "var(--text-faint)" }}>
                {t("portal.navPinnedReports")}
              </div>
              <div className="flex flex-col gap-0.5">
                {pinnedReports.map((rpt) => {
                  const active =
                    stage.kind === "report" && stage.ontology === rpt.ontology && stage.reportId === rpt.reportId;
                  return (
                    <button
                      key={`${rpt.ontology}:${rpt.reportId}`}
                      type="button"
                      data-testid={`portal-sidebar-report-${rpt.reportId}`}
                      onClick={() =>
                        setStage({
                          kind: "report",
                          ontology: rpt.ontology,
                          reportId: rpt.reportId,
                          label: rpt.label || rpt.reportId,
                        })
                      }
                      className="flex items-center gap-2.5 w-full rounded-[8px] px-2.5 py-2 text-[12.5px] border text-left cursor-pointer transition-colors"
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
                      <BookOpen size={14} className="shrink-0" />
                      <span className="truncate">{rpt.label || rpt.reportId}</span>
                    </button>
                  );
                })}
              </div>
            </div>
          )}
        </nav>

        <div className="p-3 shrink-0" style={{ borderTop: "1px solid var(--border-subtle)" }}>
          <div
            className="rounded-[8px] border px-2.5 py-2 text-[11.5px]"
            style={{ background: "var(--bg-surface-muted)", borderColor: "var(--border-subtle)" }}
          >
            <div className="flex items-center gap-1.5 font-semibold" style={{ color: "var(--text-primary)" }}>
              <ShieldCheck size={13} style={{ color: "var(--accent)" }} />
              <span>{t("portal.operatorModeBadge")}</span>
            </div>
            <div className="mt-0.5 text-[10.5px] font-mono-num truncate" style={{ color: "var(--text-muted)" }}>
              {userOrgId} · {resolveSensitivityLabel(userClearance, locale)}
            </div>
          </div>
        </div>
      </aside>

      {/* MAIN COLUMN */}
      <div className="flex-1 min-w-0 flex flex-col overflow-hidden">
        <header
          className="h-[52px] px-4 flex items-center justify-between gap-2.5 shrink-0"
          style={{ background: "var(--bg-surface)", borderBottom: "1px solid var(--border-subtle)" }}
        >
          <div className="flex items-center gap-2 min-w-0">
            {stage.kind !== "home" && (
              <Button
                size="xs"
                icon={<ArrowLeft size={13} />}
                onClick={() => setStage({ kind: "home" })}
                data-testid="portal-back-home-btn"
              >
                {t("portal.backToLauncher")}
              </Button>
            )}

            {portalMe.workspaces.length > 0 && (
              <div
                className="inline-flex items-center gap-1.5 h-[30px] px-2 rounded-[8px] border shrink-0 max-w-[240px]"
                style={{ background: "var(--bg-surface-muted)", borderColor: "var(--border-subtle)" }}
              >
                <span className="text-[11px] shrink-0" style={{ color: "var(--text-muted)" }}>
                  {t("portal.workspaceLabel")}
                </span>
                <select
                  aria-label={t("portal.workspaceLabel")}
                  data-testid="portal-workspace-select"
                  value={activeWorkspace?.id || ""}
                  onChange={(e) => {
                    setSelectedWsId(e.target.value);
                    setStage({ kind: "home" });
                  }}
                  className="bg-transparent border-0 outline-none text-[12px] font-semibold cursor-pointer min-w-0 truncate"
                  style={{ color: "var(--text-primary)" }}
                >
                  {portalMe.workspaces.map((ws) => (
                    <option key={ws.id} value={ws.id}>
                      {ws.displayName}
                    </option>
                  ))}
                </select>
              </div>
            )}

            <div className="hidden md:flex items-center gap-1.5 h-8 px-2.5 rounded-[8px] border w-[220px]" style={{ background: "var(--bg-surface-muted)", borderColor: "var(--border-subtle)" }}>
              <Search size={13} style={{ color: "var(--text-muted)" }} />
              <input
                value={searchQuery}
                onChange={(e) => setSearchQuery(e.target.value)}
                placeholder={t("portal.searchPlaceholder")}
                className="bg-transparent border-0 outline-none text-[12px] w-full"
                style={{ color: "var(--text-primary)" }}
              />
            </div>
          </div>

          <div className="flex items-center gap-1.5 shrink-0">
            <Button
              size="xs"
              variant="default"
              icon={<Sparkles size={13} />}
              onClick={() => setCopilotOpen(true)}
              data-testid="portal-open-copilot-btn"
            >
              {t("portal.openCopilot")}
            </Button>

            {portalMe.isAdmin && (
              <Button
                size="xs"
                icon={<Settings2 size={13} />}
                onClick={() => void openWorkspaceManager()}
                data-testid="portal-manage-workspaces-btn"
              >
                {t("portal.manageWorkspaces")}
              </Button>
            )}

            {portalMe.canSwitchConsole && onSwitchToConsole && (
              <Button
                size="xs"
                variant="primary"
                icon={<LayoutGrid size={13} />}
                onClick={onSwitchToConsole}
                title={t("portal.switchToConsoleTitle")}
                data-testid="switch-to-console-btn"
              >
                {t("portal.switchToConsole")}
              </Button>
            )}

            <button
              type="button"
              data-testid="portal-lang-toggle"
              onClick={() => setAppLocale(isEn ? "zh-CN" : "en-US")}
              className="inline-flex items-center gap-1 h-8 px-2 rounded-[8px] border text-[11.5px] font-semibold cursor-pointer shrink-0"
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
              onClick={onToggleTheme}
              title={theme === "dark" ? t("common.lightMode") : t("common.darkMode")}
              className="flex h-8 w-8 items-center justify-center rounded-[8px] border cursor-pointer shrink-0"
              style={{
                background: "var(--bg-surface)",
                borderColor: "var(--border-subtle)",
                color: "var(--text-secondary)",
              }}
            >
              {theme === "dark" ? <Sun size={14} /> : <Moon size={14} />}
            </button>

            <div className="relative">
              <button
                type="button"
                data-testid="portal-user-menu-btn"
                onClick={() => setUserMenuOpen((v) => !v)}
                className="inline-flex items-center gap-1.5 h-8 pl-1 pr-2 rounded-full border text-[12px] font-medium cursor-pointer whitespace-nowrap"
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
                <span className="hidden sm:inline max-w-[90px] truncate">
                  {isEn && userDisplayName && /[\u4e00-\u9fff]/.test(userDisplayName)
                    ? userDisplayName.split("·")[0]?.trim() || session.actor
                    : userDisplayName || session.actor}
                </span>
              </button>

              {userMenuOpen && (
                <div
                  className="absolute right-0 mt-2 w-[260px] rounded-[10px] border overflow-hidden z-50"
                  style={{
                    background: "var(--bg-surface)",
                    borderColor: "var(--border-subtle)",
                    boxShadow: "var(--shadow-md)",
                  }}
                >
                  {onSwitchDemoUser && (
                    <div className="p-2">
                      {DEMO_PERSONAS.map((p) => (
                        <button
                          key={p.username}
                          type="button"
                          onClick={() => {
                            setUserMenuOpen(false);
                            onSwitchDemoUser(p.username);
                          }}
                          className="flex items-center justify-between w-full rounded-[7px] px-2.5 py-1.5 text-[12px] text-left cursor-pointer"
                          style={{
                            background: session.actor === p.username ? "var(--accent-soft)" : "transparent",
                            color: session.actor === p.username ? "var(--accent-text)" : "var(--text-secondary)",
                          }}
                        >
                          <span className="flex items-center gap-1.5 truncate">
                            <UserCheck size={12} />
                            {isEn ? p.en : p.zh}
                          </span>
                        </button>
                      ))}
                    </div>
                  )}
                  {onSwitchToModern && (
                    <div className="p-2" style={{ borderTop: onSwitchDemoUser ? "1px solid var(--border-subtle)" : undefined }}>
                      <Button
                        size="xs"
                        variant="primary"
                        className="w-full"
                        data-testid="legacy-portal-switch-to-modern"
                        icon={<Sparkles size={12} />}
                        onClick={() => {
                          setUserMenuOpen(false);
                          onSwitchToModern();
                        }}
                      >
                        {isEn ? "Switch to new version" : "使用新版"}
                      </Button>
                    </div>
                  )}
                  <div className="p-2" style={{ borderTop: (onSwitchDemoUser || onSwitchToModern) ? "1px solid var(--border-subtle)" : undefined }}>
                    <Button
                      size="xs"
                      variant="danger"
                      className="w-full"
                      icon={<LogOut size={12} />}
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

        {/* STAGE CONTENT */}
        <main className="flex-1 min-h-0 overflow-y-auto p-5">
          {notice?.stage === stage && (
            <div ref={noticeRef} role="alert" className="max-w-[1280px] mx-auto mb-4" data-testid="portal-console-only-notice">
              <Callout tone="warning" title={t("portal.consoleOnlyTitle")}>
                <div>{t(`portal.consoleOnly_${notice.page}`)}</div>
                <div className="mt-1">
                  {activeWorkspace
                    ? t("portal.consoleOnlyAskWorkspace", { workspace: activeWorkspace.displayName })
                    : t("portal.consoleOnlyAskNoWorkspace")}
                </div>
              </Callout>
            </div>
          )}

          {stage.kind === "home" && (
            <div className="max-w-[1280px] mx-auto flex flex-col gap-5">
              {/* Hero Welcome Card */}
              <Card>
                <CardBody className="p-5 flex flex-wrap items-center justify-between gap-4">
                  <div className="min-w-0 flex-1">
                    <div className="flex items-center gap-2 flex-wrap">
                      <Badge tone="blue">{t("portal.operatorModeBadge")}</Badge>
                      {activeWorkspace && (
                        <Badge tone="green" mono>
                          {activeWorkspace.slug}
                        </Badge>
                      )}
                    </div>
                    <h1 className="text-[19px] font-bold mt-2 m-0" style={{ color: "var(--text-primary)" }}>
                      {activeWorkspace ? activeWorkspace.displayName : t("portal.welcomeHeading")}
                    </h1>
                    <p className="text-[13px] mt-1 mb-0" style={{ color: "var(--text-secondary)" }}>
                      {activeWorkspace?.description || t("portal.welcomeSubheading")}
                    </p>
                  </div>
                  <div className="flex items-center gap-2 flex-wrap">
                    <Button
                      size="sm"
                      variant="default"
                      icon={<Sparkles size={14} />}
                      onClick={() => setCopilotOpen(true)}
                    >
                      {t("portal.openCopilot")}
                    </Button>
                    {showInbox && (
                      <Button size="sm" icon={<Bell size={14} />} onClick={() => setStage({ kind: "inbox" })}>
                        {t("portal.navInbox")}
                        {unreadNotifications > 0 ? ` (${unreadNotifications})` : ""}
                      </Button>
                    )}
                  </div>
                </CardBody>
              </Card>

              {/* Pinned Workshop Apps */}
              {activeWorkspace && (
                <section className="flex flex-col gap-3">
                  <div className="flex items-center justify-between">
                    <h2 className="text-[14px] font-semibold m-0">{t("portal.pinnedAppsSection")}</h2>
                    <Badge mono>{filteredPinnedApps.length}</Badge>
                  </div>
                  {filteredPinnedApps.length === 0 ? (
                    <Callout tone="info">{t("portal.emptyPinnedApps")}</Callout>
                  ) : (
                    <div className="grid grid-cols-1 md:grid-cols-2 lg:grid-cols-3 gap-4">
                      {filteredPinnedApps.map((app) => {
                        const lbl = localizedLabel(app.i18n, app.label || app.appName, locale);
                        const desc = localizedDesc(app.i18n, app.description, locale);
                        return (
                          <Card
                            key={`${app.ontology}:${app.appName}:${app.pageId || ""}`}
                            className="flex flex-col justify-between"
                            data-testid={`portal-pinned-app-card-${app.appName}`}
                          >
                            <CardBody className="p-4 flex flex-col gap-3 h-full justify-between">
                              <div>
                                <div className="flex items-center justify-between gap-2">
                                  <Badge tone="blue" mono>
                                    {app.ontology}
                                  </Badge>
                                  {app.pageId && (
                                    <Badge tone="neutral" mono>
                                      {app.pageId}
                                    </Badge>
                                  )}
                                </div>
                                <h3 className="text-[15px] font-semibold mt-2 mb-1">{lbl}</h3>
                                {desc && (
                                  <p className="text-[12px] m-0 line-clamp-2" style={{ color: "var(--text-muted)" }}>
                                    {desc}
                                  </p>
                                )}
                              </div>
                              <div className="pt-1">
                                <Button
                                  size="sm"
                                  variant="primary"
                                  className="w-full"
                                  icon={<LayoutDashboard size={13} />}
                                  onClick={() =>
                                    setStage({
                                      kind: "app",
                                      ontology: app.ontology,
                                      appName: app.appName,
                                      pageId: app.pageId,
                                      label: lbl,
                                    })
                                  }
                                >
                                  {t("portal.launchAppBtn")}
                                </Button>
                              </div>
                            </CardBody>
                          </Card>
                        );
                      })}
                    </div>
                  )}
                </section>
              )}

              {/* Pinned Live Reports */}
              {filteredPinnedReports.length > 0 && (
                <section className="flex flex-col gap-3">
                  <div className="flex items-center justify-between">
                    <h2 className="text-[14px] font-semibold m-0">{t("portal.pinnedReportsSection")}</h2>
                    <Badge mono>{filteredPinnedReports.length}</Badge>
                  </div>
                  <div className="grid grid-cols-1 md:grid-cols-2 lg:grid-cols-3 gap-4">
                    {filteredPinnedReports.map((rpt) => (
                      <Card key={`${rpt.ontology}:${rpt.reportId}`} data-testid={`portal-pinned-report-card-${rpt.reportId}`}>
                        <CardBody className="p-4 flex flex-col gap-3 justify-between h-full">
                          <div>
                            <Badge tone="ai" mono>
                              {rpt.ontology}
                            </Badge>
                            <h3 className="text-[14.5px] font-semibold mt-2 mb-1">{rpt.label || rpt.reportId}</h3>
                            {rpt.description && (
                              <p className="text-[12px] m-0 line-clamp-2" style={{ color: "var(--text-muted)" }}>
                                {rpt.description}
                              </p>
                            )}
                          </div>
                          <Button
                            size="sm"
                            icon={<BookOpen size={13} />}
                            onClick={() =>
                              setStage({
                                kind: "report",
                                ontology: rpt.ontology,
                                reportId: rpt.reportId,
                                label: rpt.label || rpt.reportId,
                              })
                            }
                          >
                            {t("portal.openReportBtn")}
                          </Button>
                        </CardBody>
                      </Card>
                    ))}
                  </div>
                </section>
              )}

              {/* All Authorized Workshop Apps */}
              <section className="flex flex-col gap-3">
                <div className="flex items-center justify-between">
                  <h2 className="text-[14px] font-semibold m-0">{t("portal.accessibleAppsSection")}</h2>
                  <Badge mono>{filteredAccessibleApps.length}</Badge>
                </div>
                {filteredAccessibleApps.length === 0 ? (
                  <Card>
                    <CardBody className="py-10">
                      <EmptyState icon={<LayoutDashboard size={26} />} title={t("portal.emptyAccessibleApps")} />
                    </CardBody>
                  </Card>
                ) : (
                  <div className="grid grid-cols-1 md:grid-cols-2 lg:grid-cols-3 gap-4">
                    {filteredAccessibleApps.map((app) => {
                      const lbl = localizedLabel(app.i18n, app.displayName || app.appName, locale);
                      const desc = localizedDesc(app.i18n, app.description, locale);
                      return (
                        <Card key={`${app.ontology}:${app.appName}`} data-testid={`portal-accessible-app-${app.appName}`}>
                          <CardBody className="p-4 flex flex-col gap-3 justify-between h-full">
                            <div>
                              <div className="flex items-center justify-between gap-2">
                                <Badge tone="neutral" mono>
                                  {app.ontology}
                                </Badge>
                                <Badge tone="green">
                                  {isEn && app.pageCount === 1
                                    ? "1 page"
                                    : t("portal.pagesBadge", { count: app.pageCount })}
                                </Badge>
                              </div>
                              <h3 className="text-[14.5px] font-semibold mt-2 mb-1">{lbl}</h3>
                              {desc && (
                                <p className="text-[12px] m-0 line-clamp-2" style={{ color: "var(--text-muted)" }}>
                                  {desc}
                                </p>
                              )}
                            </div>
                            <Button
                              size="sm"
                              variant="primary"
                              icon={<LayoutDashboard size={13} />}
                              onClick={() =>
                                setStage({
                                  kind: "app",
                                  ontology: app.ontology,
                                  appName: app.appName,
                                  label: lbl,
                                })
                              }
                            >
                              {t("portal.launchAppBtn")}
                            </Button>
                          </CardBody>
                        </Card>
                      );
                    })}
                  </div>
                )}
              </section>
            </div>
          )}

          {/* FULL-BLEED WORKSHOP APP STAGE */}
          {stage.kind === "app" && (
            <div className="flex flex-col gap-4" data-testid={`portal-stage-app-${stage.appName}`}>
              {!activeAppCompiled && (loadingOnt || !appLoadErr) ? (
                <div className="py-16 text-center">
                  <Spinner label={t("portal.loadingApp")} />
                </div>
              ) : appLoadErr ? (
                <Callout tone="danger">{appLoadErr}</Callout>
              ) : activeAppCompiled && activeAppSpec ? (
                <WorkshopAppRenderer
                  ontology={activeAppCompiled}
                  session={{ ...session, ontology: stage.ontology, branch: "main" }}
                  appSpec={activeAppSpec}
                  initialPageId={stage.pageId}
                  initialSavedViewId={stage.savedViewId}
                  initialVarParams={stage.varParams}
                  onNavigateApp={(req) => {
                    const targetInCompiled = activeAppCompiled.workshopApps?.[req.targetApp];
                    if (targetInCompiled) {
                      setStage({
                        kind: "app",
                        ontology: stage.ontology,
                        appName: req.targetApp,
                        pageId: req.pageId,
                        varParams: req.variableBindings,
                        label: localizedLabel(targetInCompiled.i18n, targetInCompiled.displayName || targetInCompiled.apiName, locale),
                      });
                      return;
                    }
                    void getWorkshopApp({ ...session, ontology: stage.ontology, branch: "main" }, req.targetApp)
                      .then((fetched) => {
                        setStage({
                          kind: "app",
                          ontology: stage.ontology,
                          appName: fetched.apiName,
                          pageId: req.pageId,
                          varParams: req.variableBindings,
                        });
                      })
                      .catch((err) => {
                        if (err instanceof ApiError && (err.status === 403 || err.errorCode === "APP_ACCESS_DENIED")) {
                          toast(t("workshopOps.crossAppDeniedToast", { app: req.targetApp }), { tone: "danger" });
                        } else {
                          toast(translateApiError(err, t), { tone: "danger" });
                        }
                      });
                  }}
                  onSessionChange={onSessionChange}
                />
              ) : (
                <Callout tone="warning">{t("appBuilder.accessDeniedDesc")}</Callout>
              )}
            </div>
          )}

          {/* LIVE REPORT INLINE STAGE */}
          {stage.kind === "report" && (
            <div className="max-w-[1100px] mx-auto flex flex-col gap-4" data-testid={`portal-stage-report-${stage.reportId}`}>
              {loadingReport ? (
                <div className="py-16 text-center">
                  <Spinner label={t("portal.loadingReport")} />
                </div>
              ) : reportErr ? (
                <Callout tone="danger">{reportErr}</Callout>
              ) : evaluatedReport ? (
                <>
                  <Card>
                    <CardBody className="p-4 flex flex-wrap items-center justify-between gap-3">
                      <div>
                        <h2 className="text-[17px] font-bold m-0">{evaluatedReport.title}</h2>
                        <div className="text-[12px] mt-1" style={{ color: "var(--text-muted)" }}>
                          {t("portal.reportEvaluationMeta", {
                            rows: evaluatedReport.totalRows,
                            sensitivity: resolveSensitivityLabel(evaluatedReport.sensitivity, locale),
                          })}
                        </div>
                      </div>
                      <div className="flex items-center gap-2">
                        <Button
                          size="xs"
                          icon={<RefreshCw size={12} />}
                          onClick={() => void loadLiveReportStage(stage.ontology, stage.reportId)}
                        >
                          {t("portal.refreshReportBtn")}
                        </Button>
                        <Button
                          size="xs"
                          variant="primary"
                          icon={<Download size={12} />}
                          loading={exportingPdf}
                          onClick={() => void handleExportPdf()}
                        >
                          {t("portal.exportPdfBtn")}
                        </Button>
                      </div>
                    </CardBody>
                  </Card>

                  {evaluatedReport.sections.map((sec) => (
                    <Card key={sec.id}>
                      <CardHeader title={sec.title || sec.id} action={<Badge tone="neutral" mono>{sec.kind}</Badge>} />
                      <CardBody>
                        {sec.error ? (
                          <Callout tone="warning">{sec.error}</Callout>
                        ) : sec.kind === "markdown" ? (
                          <MarkdownContent content={sec.markdown || ""} />
                        ) : sec.kind === "kpi" ? (
                          <div className="text-[28px] font-bold font-mono-num">
                            {sec.metricValue ?? "—"} {sec.unit || ""}
                          </div>
                        ) : sec.buckets && sec.buckets.length > 0 ? (
                          <div className="flex flex-wrap gap-2">
                            {sec.buckets.map((b) => (
                              <Badge key={b.key} tone="blue" mono>
                                {b.key}: {b.value}
                              </Badge>
                            ))}
                          </div>
                        ) : sec.rows && sec.rows.length > 0 ? (
                          <div className="overflow-x-auto">
                            <table className="console-table compact">
                              <thead>
                                <tr>
                                  {(sec.columns ?? Object.keys(sec.rows[0])).map((col) => (
                                    <th key={col}>{col}</th>
                                  ))}
                                </tr>
                              </thead>
                              <tbody>
                                {sec.rows.slice(0, 20).map((row, idx) => (
                                  <tr key={idx}>
                                    {(sec.columns ?? Object.keys(row)).map((col) => (
                                      <td key={col} className="font-mono-num text-[12px]">
                                        {String(row[col] ?? "—")}
                                      </td>
                                    ))}
                                  </tr>
                                ))}
                              </tbody>
                            </table>
                          </div>
                        ) : (
                          <EmptyState title="—" />
                        )}
                      </CardBody>
                    </Card>
                  ))}
                </>
              ) : null}
            </div>
          )}

          {/* INBOX STAGE */}
          {stage.kind === "inbox" && (
            <NotificationsView
              session={session}
              liveConnected={notifyLiveConnected}
              onInboxChanged={onInboxChanged}
              onOpenNotification={handleOpenNotification}
            />
          )}

          {/* APPROVALS STAGE */}
          {stage.kind === "approvals" && (
            <PortalApprovalsView
              key={stage.target ? `${stage.target.kind}:${stage.target.id}` : "all"}
              session={session}
              ontologies={ontologies}
              target={stage.target}
            />
          )}
        </main>
      </div>

      {/* AIP COPILOT DRAWER */}
      <Drawer open={copilotOpen} onClose={() => setCopilotOpen(false)} title={t("portal.copilotTitle")} width={520}>
        <div className="flex flex-col gap-3" data-testid="portal-copilot-drawer">
          {copilotAgents.length === 0 ? (
            <EmptyState icon={<Sparkles size={24} />} title={t("portal.copilotEmpty")} />
          ) : (
            <>
              <div>
                <FieldLabel>{t("portal.copilotAgentLabel")}</FieldLabel>
                <Select
                  value={activeCopilotAgent?.key || ""}
                  onChange={(e) => setSelectedAgentKey(e.target.value)}
                  className="w-full"
                >
                  {copilotAgents.map((a) => (
                    <option key={a.key} value={a.key}>
                      {a.label} ({a.ontology})
                    </option>
                  ))}
                </Select>
              </div>
              {activeCopilotAgent && compiledCache[activeCopilotAgent.ontology] ? (
                <WorkshopAipAgentWidget
                  ontology={compiledCache[activeCopilotAgent.ontology]}
                  session={{ ...session, ontology: activeCopilotAgent.ontology, branch: "main" }}
                  widget={{
                    id: `portal_copilot_${activeCopilotAgent.agentName}`,
                    kind: "aip_agent",
                    title: activeCopilotAgent.label,
                    agentType: activeCopilotAgent.agentName,
                  }}
                  title={activeCopilotAgent.label}
                  variables={{}}
                  objectSets={{}}
                />
              ) : (
                <div className="py-8 text-center">
                  <Spinner label={t("portal.loadingApp")} />
                </div>
              )}
            </>
          )}
        </div>
      </Drawer>

      {/* ADMIN WORKSPACE MANAGER DRAWER */}
      <Drawer open={managerOpen} onClose={() => setManagerOpen(false)} title={t("portal.managerTitle")} width={640}>
        <div className="flex flex-col gap-4" data-testid="portal-workspace-manager-drawer">
          <p className="text-[12.5px] m-0" style={{ color: "var(--text-secondary)" }}>
            {t("portal.managerSubtitle")}
          </p>

          {/* Existing Workspaces List */}
          {loadingAdminWs ? (
            <div className="py-6 text-center">
              <Spinner />
            </div>
          ) : adminWorkspaces.length === 0 ? (
            <Callout tone="info">{t("portal.noWorkspacesConfigured")}</Callout>
          ) : (
            <div className="flex flex-col gap-2">
              {adminWorkspaces.map((ws) => (
                <div
                  key={ws.id}
                  className="rounded-lg border p-3 flex items-center justify-between gap-2"
                  style={{ borderColor: "var(--border-subtle)", background: "var(--bg-surface-muted)" }}
                >
                  <div className="min-w-0">
                    <div className="flex items-center gap-2 flex-wrap">
                      <strong className="text-[13px]">{ws.displayName}</strong>
                      <Badge tone="blue" mono>
                        {ws.slug}
                      </Badge>
                      {ws.targetGroups.map((g) => (
                        <Badge key={g} tone="neutral">
                          {g}
                        </Badge>
                      ))}
                    </div>
                    {ws.description && (
                      <div className="text-[11.5px] mt-0.5 truncate" style={{ color: "var(--text-muted)" }}>
                        {ws.description}
                      </div>
                    )}
                  </div>
                  <div className="flex items-center gap-1.5 shrink-0">
                    <Button size="xs" icon={<Edit3 size={12} />} onClick={() => loadWorkspaceIntoForm(ws)}>
                      {t("portal.editWorkspaceBtn")}
                    </Button>
                    <Button
                      size="xs"
                      variant="danger"
                      icon={<Trash2 size={12} />}
                      onClick={() => void handleDeleteWorkspace(ws.id)}
                    >
                      {t("portal.deleteWorkspaceBtn")}
                    </Button>
                  </div>
                </div>
              ))}
            </div>
          )}

          {/* Create / Edit Workspace Form */}
          <Card>
            <CardHeader
              title={editingId ? t("portal.editWorkspaceBtn") : t("portal.newWorkspaceBtn")}
              action={
                editingId ? (
                  <Button size="xs" onClick={resetForm}>
                    {t("portal.cancelBtn")}
                  </Button>
                ) : undefined
              }
            />
            <CardBody className="flex flex-col gap-3">
              <div className="grid grid-cols-2 gap-3">
                <div>
                  <FieldLabel required>{t("portal.fieldSlug")}</FieldLabel>
                  <Input
                    value={formSlug}
                    onChange={(e) => setFormSlug(e.target.value)}
                    placeholder="supply-ops-desk"
                    data-testid="portal-form-slug"
                  />
                </div>
                <div>
                  <FieldLabel required>{t("portal.fieldDisplayName")}</FieldLabel>
                  <Input
                    value={formDisplayName}
                    onChange={(e) => setFormDisplayName(e.target.value)}
                    placeholder={isEn ? "Supply Ops Desk" : "供应链一线工作台"}
                    data-testid="portal-form-display-name"
                  />
                </div>
              </div>

              <div>
                <FieldLabel>{t("portal.fieldDescription")}</FieldLabel>
                <Input value={formDescription} onChange={(e) => setFormDescription(e.target.value)} />
              </div>

              <div className="grid grid-cols-2 gap-3">
                <div>
                  <FieldLabel>{t("portal.fieldTargetGroups")}</FieldLabel>
                  <Input
                    value={formTargetGroups}
                    onChange={(e) => setFormTargetGroups(e.target.value)}
                    placeholder="supply-ops, approvers"
                    data-testid="portal-form-target-groups"
                  />
                </div>
                <div>
                  <FieldLabel>{t("portal.fieldTargetRoles")}</FieldLabel>
                  <Input
                    value={formTargetRoles}
                    onChange={(e) => setFormTargetRoles(e.target.value)}
                    placeholder="operator"
                  />
                </div>
              </div>

              <div className="grid grid-cols-3 gap-3 items-center">
                <div>
                  <FieldLabel>{t("portal.fieldSortOrder")}</FieldLabel>
                  <Input
                    type="number"
                    value={String(formSortOrder)}
                    onChange={(e) => setFormSortOrder(Number(e.target.value) || 0)}
                  />
                </div>
                <label className="inline-flex items-center gap-2 text-[12px] cursor-pointer col-span-2 pt-4">
                  <Switch checked={formShowInbox} onChange={setFormShowInbox} />
                  <span>{t("portal.fieldShowInbox")}</span>
                </label>
              </div>

              <label className="inline-flex items-center gap-2 text-[12px] cursor-pointer">
                <Switch checked={formAllowConsoleSwitch} onChange={setFormAllowConsoleSwitch} />
                <span>{t("portal.fieldAllowConsoleSwitch")}</span>
              </label>

              {/* Pinned Apps Multi-Check */}
              {portalMe.accessibleApps.length > 0 && (
                <div>
                  <FieldLabel>{t("portal.fieldPinnedApps")}</FieldLabel>
                  <div className="flex flex-wrap gap-1.5 mt-1">
                    {portalMe.accessibleApps.map((app) => {
                      const key = `${app.ontology}:${app.appName}`;
                      const checked = formSelectedApps.includes(key);
                      return (
                        <button
                          key={key}
                          type="button"
                          onClick={() =>
                            setFormSelectedApps((prev) =>
                              prev.includes(key) ? prev.filter((x) => x !== key) : [...prev, key],
                            )
                          }
                          className="rounded-md border px-2.5 py-1 text-[11.5px] cursor-pointer transition-colors"
                          style={
                            checked
                              ? {
                                  background: "var(--accent-soft)",
                                  borderColor: "var(--accent-border)",
                                  color: "var(--accent-text)",
                                  fontWeight: 600,
                                }
                              : {
                                  background: "var(--bg-surface)",
                                  borderColor: "var(--border-subtle)",
                                  color: "var(--text-secondary)",
                                }
                          }
                        >
                          {localizedLabel(app.i18n, app.displayName || app.appName, locale)} ({app.ontology})
                        </button>
                      );
                    })}
                  </div>
                </div>
              )}

              {/* Pinned Reports */}
              <div>
                <FieldLabel>{t("portal.fieldPinnedReports")}</FieldLabel>
                <Textarea
                  rows={2}
                  value={formReportsText}
                  onChange={(e) => setFormReportsText(e.target.value)}
                  placeholder="supply_chain:rpt_daily_brief"
                />
              </div>

              {/* Pinned Agents */}
              {portalMe.accessibleAgents.length > 0 && (
                <div>
                  <FieldLabel>{t("portal.fieldPinnedAgents")}</FieldLabel>
                  <div className="flex flex-wrap gap-1.5 mt-1">
                    {portalMe.accessibleAgents.map((ag) => {
                      const key = `${ag.ontology}:${ag.agentName}`;
                      const checked = formSelectedAgents.includes(key);
                      return (
                        <button
                          key={key}
                          type="button"
                          onClick={() =>
                            setFormSelectedAgents((prev) =>
                              prev.includes(key) ? prev.filter((x) => x !== key) : [...prev, key],
                            )
                          }
                          className="rounded-md border px-2.5 py-1 text-[11.5px] cursor-pointer transition-colors"
                          style={
                            checked
                              ? {
                                  background: "var(--accent-soft)",
                                  borderColor: "var(--accent-border)",
                                  color: "var(--accent-text)",
                                  fontWeight: 600,
                                }
                              : {
                                  background: "var(--bg-surface)",
                                  borderColor: "var(--border-subtle)",
                                  color: "var(--text-secondary)",
                                }
                          }
                        >
                          {ag.displayName} ({ag.ontology})
                        </button>
                      );
                    })}
                  </div>
                </div>
              )}

              <div className="flex justify-end gap-2 pt-1">
                <Button
                  size="sm"
                  variant="primary"
                  icon={<Plus size={13} />}
                  loading={savingWs}
                  disabled={!formSlug.trim()}
                  onClick={() => void handleSaveWorkspace()}
                  data-testid="portal-form-save-btn"
                >
                  {t("portal.saveWorkspaceBtn")}
                </Button>
              </div>
            </CardBody>
          </Card>
        </div>
      </Drawer>
    </div>
  );
}
