import { LogIn, ShieldCheck } from "lucide-react";
import { useCallback, useEffect, useState } from "react";
import { useTranslation } from "react-i18next";
import {
  getCompiledOntology,
  getMyPortal,
  listActionApprovals,
  listBranches,
  listNotificationInbox,
  listOntologies,
  listProposals,
  listScenarios,
  markAllNotificationsRead,
  markNotificationRead,
  streamNotifications,
  type SessionConfig,
} from "./api";
import { ConsoleShell, type ConsolePageKey } from "./components/ConsoleShell";
import { Button, Callout, Card, CardBody, Spinner, useTheme, useToast } from "./design-system";
import { getCurrentLocale } from "./i18n";
import { resolveSensitivityLabel, translateApiError } from "./i18n/ontology";
import { AipAgentStudioView } from "./modules/AipAgentStudioView";
import { ComplianceGovernanceView } from "./modules/ComplianceGovernanceView";
import { FunctionHostingView } from "./modules/FunctionHostingView";
import { IamConsoleView } from "./modules/IamConsoleView";
import { DeveloperConsoleView } from "./modules/DeveloperConsoleView";
import { MediaSetsView } from "./modules/MediaSetsView";
import { ModelStudioView } from "./modules/ModelStudioView";
import { NotificationsView } from "./modules/NotificationsView";
import { ObjectExplorerView } from "./modules/ObjectExplorerView";
import { OntologyManagerView } from "./modules/OntologyManagerView";
import { PackageMarketplaceView } from "./modules/PackageMarketplaceView";
import { PipelineBuilderView } from "./modules/PipelineBuilderView";
import { PlatformMonitorView } from "./modules/PlatformMonitorView";
import { PlatformOverviewView } from "./modules/PlatformOverviewView";
import { PortalWorkspaceView } from "./modules/PortalWorkspaceView";
import { QuiverAnalysisView } from "./modules/QuiverAnalysisView";
import { LiveReportsView } from "./modules/LiveReportsView";
import { VertexScenarioView } from "./modules/VertexScenarioView";
import { WorkshopAppsView } from "./modules/WorkshopAppsView";
import { demoQuickLogin, ensureValidSession, impersonateSession, initialSearch, isDemoLoginEnabled, logoutSSO, OIDC_CLIENT_ID, onSessionEnded, startPKCELogin } from "./oidc";
import { fetchUserRolloutEligibility, requestSwitchToModernEdition } from "./edition/rollout";
import type { ApprovalRequest, BranchRecord, CompiledOntology, NotificationInboxItem, ObjectView, OntologySummary, PortalMeResponse, ScenarioMeta } from "./types";


export function App() {
  const { t, i18n } = useTranslation();
  const locale = getCurrentLocale();
  const { toast } = useToast();
  const { theme, toggleTheme } = useTheme();
  const [{ initialAppParam, initialPageParam, initialSavedViewParam, initialModeParam, initialOntologyParam, initialBranchParam, initialTypeParam, initialPkParam, initialTabParam, initialApprovalId, initialLink }] = useState(() => {
    const search = initialSearch(OIDC_CLIENT_ID);
    const urlParams = new URLSearchParams(search);
    return {
      initialAppParam: urlParams.get("app") || "",
      initialPageParam: urlParams.get("page") || "",
      initialSavedViewParam: urlParams.get("savedView") || "",
      initialModeParam: urlParams.get("mode") || "",
      initialOntologyParam: urlParams.get("ontology") || "",
      initialBranchParam: urlParams.get("branch") || "main",
      initialTypeParam: urlParams.get("type") || "",
      initialPkParam: urlParams.get("pk") || "",
      initialTabParam: urlParams.get("tab") || "",
      initialApprovalId: urlParams.get("page") === "approvals" ? urlParams.get("id") || "" : "",
      initialLink: search,
    };
  });
  const [portalMe, setPortalMe] = useState<PortalMeResponse | null>(null);
  const [uiMode, setUiMode] = useState<"console" | "portal">(() =>
    initialModeParam === "portal" ? "portal" : "console",
  );
  const [userChoseMode, setUserChoseMode] = useState<boolean>(() =>
    initialModeParam === "portal" || initialModeParam === "console" || Boolean(initialAppParam || initialPageParam),
  );

  const [activePage, setActivePage] = useState<ConsolePageKey>(() => {
    if (initialAppParam) return "workshop";
    if (initialPageParam === "notifications") return "notifications";
    if (initialPageParam === "developer-console" || initialPageParam === "developer") return "developer-console";
    if (initialPageParam === "packages") return "packages";
    if (initialPageParam === "approvals") return "vertex";
    if (initialPageParam === "agent") return "agent-studio";
    if (initialPageParam === "ontology" || initialPageParam === "model-studio") return "model-studio";
    if (initialPageParam === "ontology-manager") return "ontology-manager";
    if (initialPageParam === "ops") return "platform-monitor";
    if (initialPageParam === "media-sets") return "media-sets";
    if (initialPageParam === "reports") return "reports";
    if (initialPageParam === "object-explorer" || initialPageParam === "explorer") return "object-explorer";
    return "overview";
  });
  const [authReady, setAuthReady] = useState<boolean>(false);
  const [authErr, setAuthErr] = useState<string>("");
  const [userClearance, setUserClearance] = useState<string>("INTERNAL");
  const [userDisplayName, setUserDisplayName] = useState<string>("");
  const [userOrgId, setUserOrgId] = useState<string>("default");
  const [userMarkings, setUserMarkings] = useState<string[]>([]);
  const [healthRatio, setHealthRatio] = useState<{ ok: number; total: number } | null>(null);

  const [session, setSession] = useState<SessionConfig>(() => ({
    actor: import.meta.env.VITE_ACTOR || "alice",
    groups: import.meta.env.VITE_ACTOR_GROUPS || "finance,approvers",
    token: import.meta.env.VITE_TOKEN || "",
    ontology: initialOntologyParam || import.meta.env.VITE_ONTOLOGY || "supply_chain",
    scenarioId: "",
    branch: initialBranchParam || "main",
  }));

  useEffect(() => {
    let cancelled = false;
    void (async () => {
      try {
        let s = await ensureValidSession(OIDC_CLIENT_ID);
        if (!s) {
          s = await demoQuickLogin(OIDC_CLIENT_ID, import.meta.env.VITE_ACTOR || "alice").catch(() => null);
        }
        if (!cancelled && s) {
          setUserClearance(s.user.clearance || "INTERNAL");
          setUserDisplayName(s.user.name || s.user.sub);
          setUserOrgId(s.user.org_id || s.user.org || "default");
          setUserMarkings(s.user.markings || []);
          setSession((prev) => ({
            ...prev,
            actor: s.user.sub,
            groups: s.user.groups.join(","),
            token: s.accessToken,
          }));
        }
      } catch (e) {
        if (!cancelled) setAuthErr((e as Error).message);
      } finally {
        if (!cancelled) setAuthReady(true);
      }
    })();
    return () => {
      cancelled = true;
    };
  }, []);

  const [demoLoginEnabled, setDemoLoginEnabled] = useState<boolean>(false);
  const [canUseNewConsole, setCanUseNewConsole] = useState<boolean>(false);
  useEffect(() => {
    void isDemoLoginEnabled().then(setDemoLoginEnabled);
  }, []);

  useEffect(() => {
    let cancelled = false;
    if (!session.token) {
      setCanUseNewConsole(false);
      return;
    }
    void fetchUserRolloutEligibility(session.token).then((ok) => {
      if (!cancelled) setCanUseNewConsole(ok);
    });
    return () => {
      cancelled = true;
    };
  }, [session.token]);

  useEffect(
    () =>
      onSessionEnded(() => {
        setAuthErr(t("auth.sessionEnded"));
        setSession((prev) => ({ ...prev, token: "" }));
      }),
    [t],
  );

  const [ontologies, setOntologies] = useState<OntologySummary[]>([]);
  const [branches, setBranches] = useState<BranchRecord[]>([]);
  const [openProposalsCount, setOpenProposalsCount] = useState<number>(0);
  const [compiled, setCompiled] = useState<CompiledOntology | null>(null);
  const [scenarios, setScenarios] = useState<ScenarioMeta[]>([]);
  const [actionApprovals, setActionApprovals] = useState<ApprovalRequest[]>([]);
  const [recentNotifications, setRecentNotifications] = useState<NotificationInboxItem[]>([]);
  const [unreadNotifications, setUnreadNotifications] = useState<number>(0);
  const [notifyLiveConnected, setNotifyLiveConnected] = useState<boolean>(false);
  const [loading, setLoading] = useState<boolean>(false);
  const [err, setErr] = useState<string>("");

  const [explorerTypeHint, setExplorerTypeHint] = useState<string>(initialTypeParam);
  const [explorerFocusHint, setExplorerFocusHint] = useState<{ type: string; pk: string; tab?: string } | null>(
    initialTypeParam && initialPkParam ? { type: initialTypeParam, pk: initialPkParam, tab: initialTabParam || undefined } : null,
  );
  const [vertexSeedHint, setVertexSeedHint] = useState<ObjectView | null>(null);
  const [linkedApprovalId, setLinkedApprovalId] = useState<string>(initialApprovalId);
  const forgetLinkedApproval = useCallback(() => setLinkedApprovalId(""), []);

  const loadMetadata = useCallback(async () => {
    setLoading(true);
    setErr("");
    try {
      let targetOnt = session.ontology;
      let targetBranch = session.branch || "main";
      try {
        const list = await listOntologies(session);
        setOntologies(list);
        if (list.length > 0 && !list.some((o) => o.apiName === targetOnt)) {
          targetOnt = list.some((o) => o.apiName === "supply_chain") ? "supply_chain" : list[0].apiName;
          targetBranch = "main";
          setSession((prev) => ({ ...prev, ontology: targetOnt, branch: "main", scenarioId: "" }));
        }
      } catch {
        // Keep current ontology name if OMS discovery endpoint is unavailable.
      }
      const nextCfg: SessionConfig = { ...session, ontology: targetOnt, branch: targetBranch };
      const branchList = await listBranches(nextCfg).catch(() => [] as BranchRecord[]);
      setBranches(branchList);
      if (targetBranch !== "main" && !branchList.some((b) => b.name === targetBranch && b.status === "OPEN")) {
        targetBranch = "main";
        nextCfg.branch = "main";
        setSession((prev) => ({ ...prev, branch: "main", scenarioId: "" }));
      }
      const c = await getCompiledOntology(nextCfg);
      setCompiled(c);
      listScenarios(nextCfg)
        .then(setScenarios)
        .catch(() => setScenarios([]));
      listActionApprovals(nextCfg, "PENDING_APPROVAL")
        .then(setActionApprovals)
        .catch(() => setActionApprovals([]));
      listProposals(nextCfg)
        .then((list) =>
          setOpenProposalsCount(
            list.filter((p) => p.status === "IN_REVIEW" || p.status === "CHANGES_REQUESTED" || p.status === "APPROVED").length,
          ),
        )
        .catch(() => setOpenProposalsCount(0));
    } catch (e) {
      setErr(translateApiError(e, t));
      setCompiled(null);
    } finally {
      setLoading(false);
    }
  }, [session.ontology, session.branch, session.actor, session.groups, session.token, t]);

  useEffect(() => {
    if (!authReady || !session.token) return;
    void loadMetadata();
  }, [authReady, session.token, loadMetadata]);

  const reloadActionApprovals = useCallback(() => {
    listActionApprovals(session, "PENDING_APPROVAL")
      .then(setActionApprovals)
      .catch(() => setActionApprovals([]));
  }, [session]);

  const loadPortalMe = useCallback(async () => {
    if (!session.token) return;
    try {
      const me = await getMyPortal(session);
      setPortalMe(me);
      if (!me.canSwitchConsole) {
        setUiMode("portal");
      } else if (!userChoseMode) {
        setUiMode(me.defaultMode === "portal" ? "portal" : "console");
      }
    } catch {
      // Keep console usable if portal endpoint is temporarily unavailable.
    }
  }, [session.token, session.actor, session.groups, userChoseMode]);

  useEffect(() => {
    if (!authReady || !session.token) return;
    void loadPortalMe();
  }, [authReady, session.token, loadPortalMe]);

  const refreshInbox = useCallback(async () => {
    if (!session.token) return;
    try {
      const res = await listNotificationInbox(session, { limit: 20 });
      setRecentNotifications(res.data);
      setUnreadNotifications(res.unreadCount);
    } catch {
      // Ignore transient inbox load errors when OMS is restarting.
    }
  }, [session]);

  useEffect(() => {
    if (!authReady || !session.token) return;
    void refreshInbox();
    const ctrl = streamNotifications(session, {
      onReady: (payload) => {
        setNotifyLiveConnected(true);
        if (typeof payload.unreadCount === "number") {
          setUnreadNotifications(payload.unreadCount);
        }
      },
      onNotification: (ev) => {
        void refreshInbox();
        toast(`${t("notifications.liveToastPrefix")}: ${ev.title}`, { tone: ev.severity === "URGENT" ? "warning" : "info" });
      },
      onError: () => {
        setNotifyLiveConnected(false);
      },
    });
    return () => {
      setNotifyLiveConnected(false);
      ctrl.abort();
    };
  }, [authReady, session.token, session.actor, session.groups, refreshInbox, toast, t]);

  const markOpenedNotificationRead = useCallback(
    (item: NotificationInboxItem) => {
      if (item.readAt) return;
      void markNotificationRead(session, item.id)
        .then(() => {
          setRecentNotifications((prev) => prev.map((it) => (it.id === item.id ? { ...it, readAt: new Date().toISOString() } : it)));
          setUnreadNotifications((c) => Math.max(0, c - 1));
        })
        .catch(() => {});
    },
    [session],
  );

  const handleOpenNotification = useCallback(
    (item: NotificationInboxItem) => {
      markOpenedNotificationRead(item);
      const raw = (item.deepLink || "").trim();
      const query = raw.startsWith("?") ? raw.slice(1) : raw.includes("?") ? raw.split("?")[1] : "";
      const params = new URLSearchParams(query);
      const targetOnt = params.get("ontology") || item.ontology || "";
      if (targetOnt && targetOnt !== "platform" && targetOnt !== session.ontology) {
        setSession((prev) => ({ ...prev, ontology: targetOnt, branch: "main", scenarioId: "" }));
      }
      const targetPage = params.get("page") || "";
      switch (targetPage) {
        case "approvals":
          setLinkedApprovalId(params.get("id") || "");
          setActivePage("vertex");
          break;
        case "ontology":
          setActivePage("model-studio");
          break;
        case "agent":
          setActivePage("agent-studio");
          break;
        case "ops":
          setActivePage("platform-monitor");
          break;
        case "media-sets":
          setActivePage("media-sets");
          break;
        case "object-explorer":
        case "explorer": {
          const objType = params.get("type") || "";
          const objPk = params.get("pk") || "";
          const tab = params.get("tab") || "";
          if (objType) setExplorerTypeHint(objType);
          if (objType && objPk) setExplorerFocusHint({ type: objType, pk: objPk, tab: tab || undefined });
          setActivePage("object-explorer");
          break;
        }
        default:
          setActivePage("notifications");
          break;
      }
    },
    [session, markOpenedNotificationRead],
  );

  const handleInboxChanged = useCallback((items: NotificationInboxItem[], unread: number) => {
    setRecentNotifications(items.slice(0, 20));
    setUnreadNotifications(unread);
  }, []);

  const handleMarkAllNotificationsRead = useCallback(() => {
    void markAllNotificationsRead(session)
      .then((res) => {
        const nowISO = new Date().toISOString();
        setRecentNotifications((prev) => prev.map((it) => (it.readAt ? it : { ...it, readAt: nowISO })));
        setUnreadNotifications(0);
        toast(t("notifications.markAllDoneToast", { count: res.updated }), { tone: "success" });
      })
      .catch(() => {});
  }, [session, toast, t]);

  // What the user can act on. The commit of a scenario with an approval request is decided there.
  const decidedByRequest = new Set(actionApprovals.map((r) => r.parameters?.scenarioId));
  const pendingApprovals =
    scenarios.filter((s) => s.status === "PENDING_APPROVAL" && !decidedByRequest.has(s.scenarioId)).length +
    actionApprovals.filter((r) => r.canDecide).length;
  const activeCompiled = compiled && compiled.apiName === session.ontology ? compiled : null;

  const handleSwitchDemoUser = useCallback(
    (username: string) => {
      void impersonateSession(OIDC_CLIENT_ID, username, session.token)
        .then((s) => {
          setAuthErr("");
          setUserChoseMode(false);
          setUserClearance(s.user.clearance || "INTERNAL");
          setUserDisplayName(s.user.name || s.user.sub);
          setUserOrgId(s.user.org_id || s.user.org || "default");
          setUserMarkings(s.user.markings || []);
          setSession((prev) => ({
            ...prev,
            actor: s.user.sub,
            groups: s.user.groups.join(","),
            token: s.accessToken,
          }));
          const clearLbl = resolveSensitivityLabel(s.user.clearance || "INTERNAL", locale);
          toast(locale === "en-US" ? `Switched identity to ${s.user.name || s.user.sub}` : `已切换身份为 ${s.user.name || s.user.sub}`, {
            tone: "success",
            detail:
              locale === "en-US"
                ? `Clearance ${clearLbl} · Recorded in IAM audit log`
                : `数据密级：${clearLbl} · 已写入 IAM 审计日志`,
          });
        })
        .catch((e) => {
          const msg = translateApiError(e, t);
          setAuthErr(msg);
          toast(locale === "en-US" ? "Identity switch failed" : "身份切换失败", { tone: "danger", detail: msg });
        });
    },
    [session.token, locale, toast, t],
  );

  if (session.token && uiMode === "portal" && portalMe) {
    return (
      <PortalWorkspaceView
        session={session}
        portalMe={portalMe}
        ontologies={ontologies}
        initialLink={portalMe.canSwitchConsole ? "" : initialLink}
        userDisplayName={userDisplayName}
        userClearance={userClearance}
        userOrgId={userOrgId}
        unreadNotifications={unreadNotifications}
        notifyLiveConnected={notifyLiveConnected}
        onInboxChanged={handleInboxChanged}
        onOpenNotification={(item) => {
          if (!portalMe.canSwitchConsole) {
            markOpenedNotificationRead(item);
            return;
          }
          handleOpenNotification(item);
          setUserChoseMode(true);
          setUiMode("console");
        }}
        onSessionChange={(patch) => setSession((prev) => ({ ...prev, ...patch }))}
        onSwitchToConsole={
          portalMe.canSwitchConsole
            ? () => {
                setUserChoseMode(true);
                setUiMode("console");
              }
            : undefined
        }
        onSwitchDemoUser={demoLoginEnabled ? handleSwitchDemoUser : undefined}
        onSwitchToModern={canUseNewConsole ? requestSwitchToModernEdition : undefined}
        onLogoutSSO={() => void logoutSSO(OIDC_CLIENT_ID)}
        onRefreshPortal={() => loadPortalMe()}
        theme={theme}
        onToggleTheme={toggleTheme}
      />
    );
  }

  return (
    <ConsoleShell
      activePage={activePage}
      onSelectPage={setActivePage}
      session={session}
      userClearance={userClearance}
      userDisplayName={userDisplayName}
      userOrgId={userOrgId}
      userMarkings={userMarkings}
      onUpdateSession={(next) => {
        if (next.ontology !== session.ontology) {
          setExplorerTypeHint("");
          setVertexSeedHint(null);
          setSession({ ...next, branch: "main", scenarioId: "" });
          return;
        }
        if ((next.branch || "main") !== (session.branch || "main")) {
          setSession({ ...next, scenarioId: "" });
          return;
        }
        setSession(next);
      }}
      onSignInSSO={() => void startPKCELogin(OIDC_CLIENT_ID, "login")}
      onLogoutSSO={() => void logoutSSO(OIDC_CLIENT_ID)}
      onSwitchDemoUser={demoLoginEnabled ? handleSwitchDemoUser : undefined}
      onSwitchToModern={canUseNewConsole ? requestSwitchToModernEdition : undefined}
      canOpenPortal={Boolean(session.token && portalMe)}
      onOpenPortal={() => {
        setUserChoseMode(true);
        setUiMode("portal");
      }}
      ontologies={ontologies}
      branches={branches}
      openProposalsCount={openProposalsCount}
      compiled={activeCompiled}
      scenarios={scenarios}
      pendingApprovals={pendingApprovals}
      unreadNotifications={unreadNotifications}
      recentNotifications={recentNotifications}
      onOpenNotification={handleOpenNotification}
      onMarkAllNotificationsRead={handleMarkAllNotificationsRead}
      serviceHealth={healthRatio}
      loading={loading}
      onReload={() => void loadMetadata()}
      onQuickSelectObjectType={(ot) => setExplorerTypeHint(ot)}
    >
      {/* Unauthenticated SSO Login Gate */}
      {authReady && !session.token && (
        <div className="flex-1 flex items-center justify-center p-6 dot-grid-canvas">
          <Card className="w-[460px] max-w-full">
            <CardBody className="p-7 flex flex-col gap-4">
              <div className="flex items-center gap-3">
                <div
                  className="flex h-10 w-10 items-center justify-center rounded-xl text-white"
                  style={{ background: "var(--accent)" }}
                >
                  <ShieldCheck size={20} />
                </div>
                <div>
                  <h2 className="text-[16px] font-bold m-0">{t("auth.signInTitle")}</h2>
                  <div className="text-[12px]" style={{ color: "var(--text-muted)" }}>
                    {locale === "en-US" ? "RS256 OIDC JWT · Live OpenFGA Authorization" : "RS256 非对称令牌验签 · OpenFGA 实时关系鉴权"}
                  </div>
                </div>
              </div>
              {authErr && <Callout tone="danger">{authErr}</Callout>}
              <p className="text-[13px] m-0" style={{ color: "var(--text-secondary)" }}>
                {t("auth.signInSubtitle")}
              </p>
              <Button variant="primary" icon={<LogIn size={14} />} className="w-full h-9" onClick={() => void startPKCELogin(OIDC_CLIENT_ID)}>
                {t("auth.signInButton")}
              </Button>
            </CardBody>
          </Card>
        </div>
      )}

      {session.token && err && activePage !== "iam-console" && activePage !== "compliance-governance" && activePage !== "overview" && activePage !== "notifications" && (
        <div className="p-5">
          <Callout tone="danger" title={i18n.language.startsWith("en") ? `Failed to load ontology (${session.ontology})` : `无法加载编译本体 (${session.ontology})`}>
            {err}
          </Callout>
        </div>
      )}

      {session.token && activePage === "overview" && (
        <PlatformOverviewView
          session={session}
          ontologies={ontologies}
          compiled={activeCompiled}
          scenarios={scenarios}
          onNavigate={setActivePage}
          onSelectOntology={(apiName, targetPage) => {
            setSession((prev) => ({ ...prev, ontology: apiName, branch: "main", scenarioId: "" }));
            setExplorerTypeHint("");
            setVertexSeedHint(null);
            if (targetPage) setActivePage(targetPage);
          }}
          onHealthUpdate={(ok, total) => setHealthRatio((prev) => (prev && prev.ok === ok && prev.total === total ? prev : { ok, total }))}
        />
      )}

      {session.token && activePage === "iam-console" && <IamConsoleView session={session} ontology={activeCompiled} />}

      {session.token && activePage === "notifications" && (
        <NotificationsView
          session={session}
          liveConnected={notifyLiveConnected}
          onInboxChanged={handleInboxChanged}
          onOpenNotification={handleOpenNotification}
        />
      )}

      {session.token && activePage === "compliance-governance" && (
        <ComplianceGovernanceView session={session} ontology={activeCompiled} ontologies={ontologies} />
      )}

      {session.token && activePage === "packages" && (
        <div className="p-5">
          <PackageMarketplaceView
            session={session}
            ontologies={ontologies}
            onSwitchOntology={(apiName) => {
              setSession((prev) => ({ ...prev, ontology: apiName, scenarioId: "" }));
              setActivePage("ontology-manager");
            }}
            onOntologyUpdated={() => void loadMetadata()}
          />
        </div>
      )}

      {session.token && activePage === "developer-console" && (
        <DeveloperConsoleView session={session} ontology={activeCompiled} />
      )}

      {session.token && !activeCompiled && !err && activePage !== "iam-console" && activePage !== "compliance-governance" && activePage !== "overview" && activePage !== "packages" && activePage !== "notifications" && (
        <div className="flex-1 flex items-center justify-center">
          <Spinner label={i18n.language.startsWith("en") ? `Loading compiled metadata for ${session.ontology}...` : `正在加载本体 ${session.ontology} 编译元数据...`} />
        </div>
      )}

      {activeCompiled && activePage === "workshop" && (
        <div className="p-5">
          <WorkshopAppsView
            ontology={activeCompiled}
            session={session}
            initialAppName={initialAppParam}
            initialPageId={initialPageParam}
            initialSavedViewId={initialSavedViewParam}
            onSessionChange={(patch) => setSession((prev) => ({ ...prev, ...patch }))}
            onOpenStudio={() => setActivePage("model-studio")}
          />
        </div>
      )}

      {activeCompiled && activePage === "quiver" && (
        <QuiverAnalysisView
          ontology={activeCompiled}
          session={session}
          onOpenModelStudio={() => setActivePage("model-studio")}
        />
      )}

      {activeCompiled && activePage === "reports" && (
        <LiveReportsView ontology={activeCompiled} session={session} />
      )}

      {activeCompiled && activePage === "model-studio" && (
        <div className="p-5">
          <ModelStudioView
            ontology={activeCompiled}
            session={session}
            onOntologyUpdated={() => void loadMetadata()}
            onSwitchGlobalBranch={(branchName) =>
              setSession((prev) => ({ ...prev, branch: branchName || "main", scenarioId: "" }))
            }
          />
        </div>
      )}

      {activeCompiled && activePage === "pipeline-builder" && (
        <PipelineBuilderView ontology={activeCompiled} session={session} />
      )}

      {activeCompiled && activePage === "function-hosting" && (
        <FunctionHostingView ontology={activeCompiled} session={session} />
      )}

      {activeCompiled && activePage === "ontology-manager" && (
        <OntologyManagerView
          ontology={activeCompiled}
          session={session}
          onExploreType={(ot) => {
            setExplorerTypeHint(ot);
            setActivePage("object-explorer");
          }}
        />
      )}

      {activeCompiled && activePage === "object-explorer" && (
        <ObjectExplorerView
          ontology={activeCompiled}
          session={session}
          initialObjectType={explorerTypeHint}
          initialFocusObject={explorerFocusHint}
          onFocusConsumed={() => setExplorerFocusHint(null)}
          onOpenInVertex={(obj) => {
            setVertexSeedHint(obj);
            setActivePage("vertex");
          }}
          onJumpToFederatedObject={(targetOntology, objectType, pk) => {
            setSession((prev) => ({ ...prev, ontology: targetOntology, branch: "main", scenarioId: "" }));
            setExplorerTypeHint(objectType);
            setExplorerFocusHint({ type: objectType, pk });
            setActivePage("object-explorer");
          }}
        />
      )}

      {activeCompiled && activePage === "media-sets" && (
        <MediaSetsView ontology={activeCompiled} session={session} />
      )}

      {activeCompiled && activePage === "vertex" && (
        <VertexScenarioView
          ontology={activeCompiled}
          session={session}
          initialSeed={vertexSeedHint}
          onActivateScenario={(scnId) => setSession((prev) => ({ ...prev, scenarioId: scnId }))}
          onScenariosChanged={setScenarios}
          linkedApprovalId={linkedApprovalId}
          onLinkFollowed={forgetLinkedApproval}
          onApprovalsChanged={reloadActionApprovals}
        />
      )}

      {activeCompiled && activePage === "agent-studio" && (
        <AipAgentStudioView
          ontology={activeCompiled}
          session={session}
          onActivateScenario={(scnId) => {
            setSession((prev) => ({ ...prev, scenarioId: scnId }));
            setActivePage("vertex");
          }}
        />
      )}

      {activeCompiled && activePage === "platform-monitor" && (
        <PlatformMonitorView
          ontology={activeCompiled}
          session={session}
          onHealthUpdate={(ok, total) => setHealthRatio((prev) => (prev && prev.ok === ok && prev.total === total ? prev : { ok, total }))}
        />
      )}
    </ConsoleShell>
  );
}
