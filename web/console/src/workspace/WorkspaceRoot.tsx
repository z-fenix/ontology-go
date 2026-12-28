import { Suspense, lazy, useCallback, useEffect, useState } from "react";
import { useTranslation } from "react-i18next";
import {
  getCompiledOntology,
  getMyPortal,
  listAllActionApprovals,
  listNotificationInbox,
  listOntologies,
  listSavedObjectSets,
  listScenarios,
  markAllNotificationsRead,
  markNotificationRead,
  streamNotifications,
  type SessionConfig,
} from "../api";
import { ConsoleEditionProvider, Spinner } from "../design-system";
import { requestSwitchToLegacyEdition } from "../edition/rollout";
import {
  ensureValidSession,
  initialSearch,
  logoutSSO,
  OIDC_CLIENT_ID,
  onSessionEnded,
  type StoredOidcSession,
} from "../oidc";
import type {
  CompiledOntology,
  NotificationInboxItem,
  ObjectView,
  OntologySummary,
  PortalMeResponse,
  SavedObjectSet,
  ScenarioMeta,
} from "../types";
import { ModernToastProvider } from "../primitives";
import { BusinessPortalShell, type PortalStageKey } from "./BusinessPortalShell";
import { EnvironmentRailShell } from "./EnvironmentRailShell";
import { GlobalSearchDialog } from "./GlobalSearchDialog";
import { LoginLandingView } from "./LoginLandingView";
import { NotificationsHubPage } from "./NotificationsHubPage";
import { OverviewPage } from "./OverviewPage";
import { SessionExpiredDialog } from "./SessionExpiredDialog";
import { UnifiedApprovalsPage } from "./UnifiedApprovalsPage";
import { parseWorkspaceLink, type WorkspaceModuleKey } from "./navigation";

// Lazily bridged domain modules rendered inside the redesigned Environment-Rail shell.
const AipAgentStudioView = lazy(() => import("../modules/AipAgentStudioView").then((m) => ({ default: m.AipAgentStudioView })));
const ComplianceGovernanceView = lazy(() => import("../modules/ComplianceGovernanceView").then((m) => ({ default: m.ComplianceGovernanceView })));
const DeveloperConsoleView = lazy(() => import("../modules/DeveloperConsoleView").then((m) => ({ default: m.DeveloperConsoleView })));
const FunctionHostingView = lazy(() => import("../modules/FunctionHostingView").then((m) => ({ default: m.FunctionHostingView })));
const IamConsoleView = lazy(() => import("../modules/IamConsoleView").then((m) => ({ default: m.IamConsoleView })));
const LiveReportsView = lazy(() => import("../modules/LiveReportsView").then((m) => ({ default: m.LiveReportsView })));
const MediaSetsView = lazy(() => import("../modules/MediaSetsView").then((m) => ({ default: m.MediaSetsView })));
const ModelStudioView = lazy(() => import("../modules/ModelStudioView").then((m) => ({ default: m.ModelStudioView })));
const ObjectExplorerView = lazy(() => import("../modules/ObjectExplorerView").then((m) => ({ default: m.ObjectExplorerView })));
const OntologyManagerView = lazy(() => import("../modules/OntologyManagerView").then((m) => ({ default: m.OntologyManagerView })));
const PackageMarketplaceView = lazy(() => import("../modules/PackageMarketplaceView").then((m) => ({ default: m.PackageMarketplaceView })));
const PipelineBuilderView = lazy(() => import("../modules/PipelineBuilderView").then((m) => ({ default: m.PipelineBuilderView })));
const PlatformMonitorView = lazy(() => import("../modules/PlatformMonitorView").then((m) => ({ default: m.PlatformMonitorView })));
const QuiverAnalysisView = lazy(() => import("../modules/QuiverAnalysisView").then((m) => ({ default: m.QuiverAnalysisView })));
const VertexScenarioView = lazy(() => import("../modules/VertexScenarioView").then((m) => ({ default: m.VertexScenarioView })));
const WorkshopAppsView = lazy(() => import("../modules/WorkshopAppsView").then((m) => ({ default: m.WorkshopAppsView })));

export interface WorkspaceRootProps {
  initialSession?: StoredOidcSession | null;
  initialAuthError?: string;
  demoLoginEnabled?: boolean;
  onSessionUpdated?: (session: StoredOidcSession | null) => void;
}

export function WorkspaceRoot({
  initialSession = null,
  initialAuthError = "",
  demoLoginEnabled = false,
  onSessionUpdated,
}: WorkspaceRootProps) {
  const { i18n } = useTranslation();
  const isEn = i18n.language.startsWith("en");

  const [parsedInitial] = useState(() => parseWorkspaceLink(initialSearch(OIDC_CLIENT_ID)));
  const [authReady, setAuthReady] = useState<boolean>(initialSession !== null);
  const [authError, setAuthError] = useState<string>(initialAuthError);
  const [sessionExpired, setSessionExpired] = useState<boolean>(false);

  const [userDisplayName, setUserDisplayName] = useState<string>(
    initialSession?.user.name || initialSession?.user.sub || "",
  );
  const [userOrgId, setUserOrgId] = useState<string>(
    initialSession?.user.org_id || initialSession?.user.org || "default",
  );
  const [userClearance, setUserClearance] = useState<string>(initialSession?.user.clearance || "INTERNAL");
  const [userMarkings, setUserMarkings] = useState<string[]>(initialSession?.user.markings ?? []);
  const [userRoles, setUserRoles] = useState<string[]>(initialSession?.user.roles ?? []);
  const [userGroups, setUserGroups] = useState<string[]>(initialSession?.user.groups ?? []);

  const [session, setSession] = useState<SessionConfig>(() => ({
    actor: initialSession?.user.sub || import.meta.env.VITE_ACTOR || "",
    groups: initialSession?.user.groups?.join(",") || "",
    token: initialSession?.accessToken || "",
    ontology: parsedInitial.ontology || import.meta.env.VITE_ONTOLOGY || "supply_chain",
    scenarioId: "",
    branch: parsedInitial.branch || "main",
  }));

  const [uiMode, setUiMode] = useState<"console" | "portal">(
    parsedInitial.uiMode === "portal" ? "portal" : "console",
  );
  const [userChoseMode, setUserChoseMode] = useState<boolean>(
    parsedInitial.uiMode !== null || parsedInitial.recognized,
  );
  const [activeModule, setActiveModule] = useState<WorkspaceModuleKey>(
    parsedInitial.module || "overview",
  );
  const [portalInitialStage, setPortalInitialStage] = useState<PortalStageKey>(
    parsedInitial.module === "approvals"
      ? "approvals"
      : parsedInitial.module === "notifications"
        ? "notifications"
        : parsedInitial.module === "reports"
          ? "reports"
          : "home",
  );

  const [portalMe, setPortalMe] = useState<PortalMeResponse | null>(null);
  const [ontologies, setOntologies] = useState<OntologySummary[]>([]);
  const [compiled, setCompiled] = useState<CompiledOntology | null>(null);
  const [ontologyError, setOntologyError] = useState<string>("");
  const [scenarios, setScenarios] = useState<ScenarioMeta[]>([]);
  const [savedObjectSets, setSavedObjectSets] = useState<SavedObjectSet[]>([]);
  const [pendingApprovalsCount, setPendingApprovalsCount] = useState<number>(0);
  const [recentNotifications, setRecentNotifications] = useState<NotificationInboxItem[]>([]);
  const [unreadNotifications, setUnreadNotifications] = useState<number>(0);
  const [notifyLiveConnected, setNotifyLiveConnected] = useState<boolean>(true);
  const [lastSyncedAt, setLastSyncedAt] = useState<string>("");
  const [searchOpen, setSearchOpen] = useState<boolean>(false);

  const [linkedApprovalId, setLinkedApprovalId] = useState<string>(parsedInitial.approvalId || "");
  const [explorerTypeHint, setExplorerTypeHint] = useState<string>(parsedInitial.objectType || "");
  const [explorerFocusHint, setExplorerFocusHint] = useState<{ type: string; pk: string; tab?: string } | null>(
    parsedInitial.objectType && parsedInitial.objectPk
      ? { type: parsedInitial.objectType, pk: parsedInitial.objectPk, tab: parsedInitial.tab }
      : null,
  );
  const [vertexSeedHint, setVertexSeedHint] = useState<ObjectView | null>(null);

  const applyStoredSession = useCallback(
    (s: StoredOidcSession) => {
      setSessionExpired(false);
      setAuthError("");
      setUserDisplayName(s.user.name || s.user.sub);
      setUserOrgId(s.user.org_id || s.user.org || "default");
      setUserClearance(s.user.clearance || "INTERNAL");
      setUserMarkings(s.user.markings ?? []);
      setUserRoles(s.user.roles ?? []);
      setUserGroups(s.user.groups ?? []);
      setSession((prev) => ({
        ...prev,
        actor: s.user.sub,
        groups: (s.user.groups ?? []).join(","),
        token: s.accessToken,
      }));
      onSessionUpdated?.(s);
    },
    [onSessionUpdated],
  );

  // Resolve stored session if WorkspaceRoot was mounted directly without initialSession.
  useEffect(() => {
    if (initialSession?.accessToken) {
      setAuthReady(true);
      return;
    }
    let cancelled = false;
    void (async () => {
      try {
        const s = await ensureValidSession(OIDC_CLIENT_ID);
        if (!cancelled && s) applyStoredSession(s);
      } catch (e) {
        if (!cancelled) setAuthError((e as Error).message);
      } finally {
        if (!cancelled) setAuthReady(true);
      }
    })();
    return () => {
      cancelled = true;
    };
  }, [initialSession, applyStoredSession]);

  // Show in-place SessionExpiredDialog without unmounting active page or wiping user inputs.
  useEffect(
    () =>
      onSessionEnded(() => {
        setSessionExpired(true);
      }),
    [],
  );

  const loadMetadata = useCallback(async () => {
    if (!session.token) return;
    setOntologyError("");
    try {
      let targetOnt = session.ontology;
      try {
        const list = await listOntologies(session);
        setOntologies(list);
        if (list.length > 0 && !list.some((o) => o.apiName === targetOnt)) {
          targetOnt = list.some((o) => o.apiName === "supply_chain") ? "supply_chain" : list[0].apiName;
          setSession((prev) => ({ ...prev, ontology: targetOnt, branch: "main", scenarioId: "" }));
        }
      } catch {
        // Keep current ontology if discovery fails.
      }
      const nextCfg: SessionConfig = { ...session, ontology: targetOnt };
      const c = await getCompiledOntology(nextCfg);
      setCompiled(c);
      setLastSyncedAt(new Date().toLocaleTimeString());
      void listScenarios(nextCfg).then(setScenarios).catch(() => setScenarios([]));
      void listSavedObjectSets(nextCfg).then(setSavedObjectSets).catch(() => setSavedObjectSets([]));
    } catch (e) {
      setCompiled(null);
      setOntologyError((e as Error).message || "Failed to load ontology metadata");
    }
  }, [session]);

  const loadPortalAndInbox = useCallback(async () => {
    if (!session.token) return;
    try {
      const [pm, inboxRes, apprRes] = await Promise.all([
        getMyPortal(session).catch(() => null),
        listNotificationInbox(session, { limit: 20 }).catch(() => ({ data: [], unreadCount: 0 })),
        listAllActionApprovals(session, "PENDING_APPROVAL").catch(() => ({ approvals: [], total: 0 })),
      ]);
      setPortalMe(pm);
      if (pm && !pm.canSwitchConsole) {
        setUiMode("portal");
      } else if (pm && !userChoseMode && pm.defaultMode === "portal") {
        setUiMode("portal");
      }
      setRecentNotifications(inboxRes.data);
      setUnreadNotifications(inboxRes.unreadCount);
      setPendingApprovalsCount(apprRes.approvals.filter((a) => a.canDecide || a.canExecute).length);
      setLastSyncedAt(new Date().toLocaleTimeString());
    } catch {
      // Non-fatal auxiliary refresh
    }
  }, [session, userChoseMode]);

  useEffect(() => {
    if (!session.token) return;
    void loadMetadata();
  }, [session.token, session.ontology, session.branch, loadMetadata]);

  useEffect(() => {
    if (!session.token) return;
    void loadPortalAndInbox();
  }, [session.token, loadPortalAndInbox]);

  // Live SSE notification stream with disconnect detection.
  useEffect(() => {
    if (!session.token) return;
    const ctrl = streamNotifications(session, {
      onReady: (payload) => {
        setNotifyLiveConnected(true);
        setUnreadNotifications(payload.unreadCount);
        setLastSyncedAt(new Date().toLocaleTimeString());
      },
      onNotification: () => {
        setNotifyLiveConnected(true);
        setLastSyncedAt(new Date().toLocaleTimeString());
        void listNotificationInbox(session, { limit: 20 })
          .then((res) => {
            setRecentNotifications(res.data);
            setUnreadNotifications(res.unreadCount);
          })
          .catch(() => {});
      },
      onError: () => {
        setNotifyLiveConnected(false);
      },
    });
    return () => ctrl.abort();
  }, [session.token, session]);

  const handleOpenNotification = useCallback(
    (item: NotificationInboxItem) => {
      if (!item.readAt) {
        void markNotificationRead(session, item.id)
          .then(() => {
            setRecentNotifications((prev) =>
              prev.map((x) => (x.id === item.id ? { ...x, readAt: new Date().toISOString() } : x)),
            );
            setUnreadNotifications((n) => Math.max(0, n - 1));
          })
          .catch(() => {});
      }
      if (!item.deepLink) {
        setActiveModule("notifications");
        return;
      }
      const parsed = parseWorkspaceLink(item.deepLink, true);
      if (parsed.ontology && parsed.ontology !== session.ontology) {
        setSession((prev) => ({
          ...prev,
          ontology: parsed.ontology!,
          branch: parsed.branch || "main",
          scenarioId: "",
        }));
      }
      if (parsed.approvalId) setLinkedApprovalId(parsed.approvalId);
      if (parsed.objectType) setExplorerTypeHint(parsed.objectType);
      if (parsed.objectType && parsed.objectPk) {
        setExplorerFocusHint({ type: parsed.objectType, pk: parsed.objectPk, tab: parsed.tab });
      }
      if (parsed.module) setActiveModule(parsed.module);
    },
    [session],
  );

  const handleMarkAllRead = useCallback(() => {
    void markAllNotificationsRead(session)
      .then(() => {
        const nowIso = new Date().toISOString();
        setRecentNotifications((prev) => prev.map((it) => (it.readAt ? it : { ...it, readAt: nowIso })));
        setUnreadNotifications(0);
      })
      .catch(() => {});
  }, [session]);

  const handleNavigateModule = useCallback(
    (
      mod: WorkspaceModuleKey,
      opts?: { ontology?: string; objectType?: string; approvalId?: string; branchMain?: boolean },
    ) => {
      if (opts?.ontology && opts.ontology !== session.ontology) {
        setSession((prev) => ({
          ...prev,
          ontology: opts.ontology!,
          branch: "main",
          scenarioId: "",
        }));
      } else if (opts?.branchMain && (session.branch !== "main" || session.scenarioId)) {
        setSession((prev) => ({ ...prev, branch: "main", scenarioId: "" }));
      }
      if (opts?.objectType) setExplorerTypeHint(opts.objectType);
      if (opts?.approvalId) setLinkedApprovalId(opts.approvalId);
      setActiveModule(mod);
    },
    [session.ontology, session.branch, session.scenarioId],
  );

  if (authReady && !session.token && !sessionExpired) {
    return (
      <ConsoleEditionProvider edition="modern">
        <ModernToastProvider>
          <LoginLandingView
            authError={authError}
            demoLoginEnabled={demoLoginEnabled}
            onDemoSignedIn={applyStoredSession}
          />
        </ModernToastProvider>
      </ConsoleEditionProvider>
    );
  }

  const activeCompiled = compiled && compiled.apiName === session.ontology ? compiled : null;

  return (
    <ConsoleEditionProvider edition="modern">
      <ModernToastProvider>
      {uiMode === "portal" && portalMe ? (
        <BusinessPortalShell
          session={session}
          portalMe={portalMe}
          ontologies={ontologies}
          userDisplayName={userDisplayName}
          unreadNotifications={unreadNotifications}
          recentNotifications={recentNotifications}
          notifyLiveConnected={notifyLiveConnected}
          initialStage={portalInitialStage}
          initialApprovalId={linkedApprovalId}
          onInboxChanged={(items, unread) => {
            setRecentNotifications(items.slice(0, 20));
            setUnreadNotifications(unread);
          }}
          onOpenNotification={handleOpenNotification}
          onMarkAllNotificationsRead={handleMarkAllRead}
          onSwitchToConsole={
            portalMe.canSwitchConsole
              ? () => {
                  setUserChoseMode(true);
                  setUiMode("console");
                }
              : undefined
          }
          onSwitchToLegacy={() => requestSwitchToLegacyEdition()}
          onSignOut={() => void logoutSSO(OIDC_CLIENT_ID)}
          onOpenWorkshopApp={
            portalMe.canSwitchConsole
              ? (ont, appName) => {
                  setSession((prev) => ({ ...prev, ontology: ont, branch: "main", scenarioId: "" }));
                  setPortalInitialStage("home");
                  setUserChoseMode(true);
                  setUiMode("console");
                  setActiveModule("workshop");
                  void appName;
                }
              : undefined
          }
        />
      ) : (
        <EnvironmentRailShell
          session={session}
          activeModule={activeModule}
          onSelectModule={setActiveModule}
          userDisplayName={userDisplayName}
          userOrgId={userOrgId}
          userClearance={userClearance}
          userMarkings={userMarkings}
          userRoles={userRoles}
          userGroups={userGroups}
          ontologies={ontologies}
          scenarios={scenarios}
          savedObjectSets={savedObjectSets}
          pendingApprovalsCount={pendingApprovalsCount}
          unreadNotifications={unreadNotifications}
          recentNotifications={recentNotifications}
          notifyLiveConnected={notifyLiveConnected}
          lastSyncedAt={lastSyncedAt}
          ontologyLoadError={ontologyError}
          onRetryLoadOntology={() => void loadMetadata()}
          onRefreshNow={() => {
            void loadMetadata();
            void loadPortalAndInbox();
          }}
          onChangeOntology={(apiName) => {
            setExplorerTypeHint("");
            setVertexSeedHint(null);
            setSession((prev) => ({ ...prev, ontology: apiName, branch: "main", scenarioId: "" }));
          }}
          onReturnToMain={() => setSession((prev) => ({ ...prev, branch: "main", scenarioId: "" }))}
          onExitSandbox={() => setSession((prev) => ({ ...prev, scenarioId: "" }))}
          onOpenSearch={() => setSearchOpen(true)}
          onOpenNotification={handleOpenNotification}
          onMarkAllNotificationsRead={handleMarkAllRead}
          canOpenPortal={Boolean(portalMe)}
          onOpenPortal={() => {
            setUserChoseMode(true);
            setUiMode("portal");
          }}
          onSwitchToLegacy={() => requestSwitchToLegacyEdition()}
          onSignOut={() => void logoutSSO(OIDC_CLIENT_ID)}
        >
          {activeModule === "overview" && (
            <OverviewPage
              session={session}
              ontologies={ontologies}
              onNavigateModule={handleNavigateModule}
            />
          )}

          {activeModule === "approvals" && (
            <UnifiedApprovalsPage
              session={session}
              ontologies={ontologies}
              initialApprovalId={linkedApprovalId}
              onApprovalsCountChange={setPendingApprovalsCount}
              onOpenObject={(ont, objectType, pk) => {
                setSession((prev) => ({ ...prev, ontology: ont, branch: "main", scenarioId: "" }));
                setExplorerTypeHint(objectType);
                setExplorerFocusHint({ type: objectType, pk });
                setActiveModule("object-explorer");
              }}
            />
          )}

          {activeModule === "notifications" && (
            <NotificationsHubPage
              session={session}
              liveConnected={notifyLiveConnected}
              onInboxChanged={(items, unread) => {
                setRecentNotifications(items.slice(0, 20));
                setUnreadNotifications(unread);
              }}
              onOpenNotification={handleOpenNotification}
            />
          )}

          {activeModule !== "overview" && activeModule !== "approvals" && activeModule !== "notifications" && (
            <Suspense
              fallback={
                <div className="flex-1 flex items-center justify-center">
                  <Spinner label={isEn ? "Loading module..." : "正在加载模块..."} />
                </div>
              }
            >
              {activeModule === "iam-console" && <IamConsoleView session={session} ontology={activeCompiled} />}
              {activeModule === "compliance-governance" && (
                <ComplianceGovernanceView session={session} ontology={activeCompiled} ontologies={ontologies} />
              )}
              {activeModule === "packages" && (
                <div className="p-5 overflow-y-auto flex-1">
                  <PackageMarketplaceView
                    session={session}
                    ontologies={ontologies}
                    onSwitchOntology={(apiName) => {
                      setSession((prev) => ({ ...prev, ontology: apiName, branch: "main", scenarioId: "" }));
                      setActiveModule("ontology-manager");
                    }}
                    onOntologyUpdated={() => void loadMetadata()}
                  />
                </div>
              )}
              {activeModule === "developer-console" && (
                <DeveloperConsoleView session={session} ontology={activeCompiled} />
              )}
              {activeCompiled && activeModule === "workshop" && (
                <div className="p-5 overflow-y-auto flex-1">
                  <WorkshopAppsView
                    ontology={activeCompiled}
                    session={session}
                    initialAppName={parsedInitial.appName || ""}
                    initialPageId={parsedInitial.pageId || ""}
                    initialSavedViewId={parsedInitial.savedViewId || ""}
                    onSessionChange={(patch) => setSession((prev) => ({ ...prev, ...patch }))}
                    onOpenStudio={() => setActiveModule("model-studio")}
                  />
                </div>
              )}
              {activeCompiled && activeModule === "quiver" && (
                <QuiverAnalysisView
                  ontology={activeCompiled}
                  session={session}
                  onOpenModelStudio={() => setActiveModule("model-studio")}
                />
              )}
              {activeCompiled && activeModule === "reports" && (
                <LiveReportsView ontology={activeCompiled} session={session} />
              )}
              {activeCompiled && activeModule === "model-studio" && (
                <div className="p-5 overflow-y-auto flex-1">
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
              {activeCompiled && activeModule === "pipeline-builder" && (
                <PipelineBuilderView ontology={activeCompiled} session={session} />
              )}
              {activeCompiled && activeModule === "function-hosting" && (
                <FunctionHostingView ontology={activeCompiled} session={session} />
              )}
              {activeCompiled && activeModule === "ontology-manager" && (
                <OntologyManagerView
                  ontology={activeCompiled}
                  session={session}
                  onExploreType={(ot) => {
                    setExplorerTypeHint(ot);
                    setActiveModule("object-explorer");
                  }}
                />
              )}
              {activeCompiled && activeModule === "object-explorer" && (
                <ObjectExplorerView
                  ontology={activeCompiled}
                  session={session}
                  initialObjectType={explorerTypeHint}
                  initialFocusObject={explorerFocusHint}
                  onFocusConsumed={() => setExplorerFocusHint(null)}
                  onOpenInVertex={(obj) => {
                    setVertexSeedHint(obj);
                    setActiveModule("vertex");
                  }}
                  onJumpToFederatedObject={(targetOntology, objectType, pk) => {
                    setSession((prev) => ({ ...prev, ontology: targetOntology, branch: "main", scenarioId: "" }));
                    setExplorerTypeHint(objectType);
                    setExplorerFocusHint({ type: objectType, pk });
                    setActiveModule("object-explorer");
                  }}
                />
              )}
              {activeCompiled && activeModule === "media-sets" && (
                <MediaSetsView ontology={activeCompiled} session={session} />
              )}
              {activeCompiled && activeModule === "vertex" && (
                <VertexScenarioView
                  ontology={activeCompiled}
                  session={session}
                  initialSeed={vertexSeedHint}
                  onActivateScenario={(scnId) => setSession((prev) => ({ ...prev, scenarioId: scnId }))}
                  onScenariosChanged={setScenarios}
                  linkedApprovalId={linkedApprovalId}
                  onLinkFollowed={() => setLinkedApprovalId("")}
                />
              )}
              {activeCompiled && activeModule === "agent-studio" && (
                <AipAgentStudioView
                  ontology={activeCompiled}
                  session={session}
                  onActivateScenario={(scnId) => {
                    setSession((prev) => ({ ...prev, scenarioId: scnId }));
                    setActiveModule("vertex");
                  }}
                />
              )}
              {activeCompiled && activeModule === "platform-monitor" && (
                <PlatformMonitorView ontology={activeCompiled} session={session} />
              )}
            </Suspense>
          )}
        </EnvironmentRailShell>
      )}

      <GlobalSearchDialog
        open={searchOpen}
        onClose={() => setSearchOpen(false)}
        session={session}
        ontologies={ontologies}
        onNavigateModule={handleNavigateModule}
      />

      <SessionExpiredDialog
        open={sessionExpired}
        onRestored={applyStoredSession}
      />
      </ModernToastProvider>
    </ConsoleEditionProvider>
  );
}
