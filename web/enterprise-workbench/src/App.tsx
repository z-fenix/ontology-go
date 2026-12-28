import { useCallback, useEffect, useMemo, useState } from "react";
import {
  Bell,
  BookOpen,
  ClipboardCheck,
  ExternalLink,
  Globe,
  Home,
  LayoutGrid,
  LogIn,
  LogOut,
  Moon,
  RefreshCw,
  Scale,
  Settings,
  Shield,
  Sun,
} from "lucide-react";
import { applyAction, getObject, searchObjects } from "./api";
import {
  Button,
  Callout,
  EmptyStateView,
  Intent,
  Popover,
  SessionExpiredDialog,
  Tag,
} from "./components/LedgerPrimitives";
import { RoleBadge } from "./components/StatusTags";
import { deployment } from "./deployment";
import {
  demoQuickLogin,
  ensureValidSession,
  logoutSSO,
  OIDC_CLIENT_ID,
  onSessionEnded,
  startPKCELogin,
} from "./oidc";
import type {
  CollaborationProps,
  KnowledgeBaseProps,
  KnowledgeEntryProps,
  NotificationProps,
  ObjectView,
  Persona,
  ProposalProps,
  WorkbenchAppProps,
  WorkbenchTaskProps,
} from "./types";
import { AdminConsoleView } from "./views/AdminConsoleView";
import { AppCenterView } from "./views/AppCenterView";
import { FinanceReviewView } from "./views/FinanceReviewView";
import { KnowledgeCenterView } from "./views/KnowledgeCenterView";
import { QuestionnaireReviewView } from "./views/QuestionnaireReviewView";
import { TaskCenterView } from "./views/TaskCenterView";
import { TodoCollabView } from "./views/TodoCollabView";
import { WorkbenchHomeView } from "./views/WorkbenchHomeView";

function derivePersonaFromSession(
  username: string,
  displayName: string,
  accessToken: string,
  groups: string[],
): Persona {
  const gSet = new Set(groups.map((g) => g.trim().toLowerCase()));
  const role: Persona["role"] = gSet.has("sys_admin")
    ? "SYS_ADMIN"
    : gSet.has("app_admin")
      ? "APP_ADMIN"
      : gSet.has("kb_admin")
        ? "KNOWLEDGE_ADMIN"
        : gSet.has("approvers")
          ? "REVIEWER"
          : gSet.has("finance") || gSet.has("sales")
            ? "BUSINESS_USER"
            : "COLLABORATOR";
  const canAccessAdmin =
    role === "SYS_ADMIN" ||
    role === "APP_ADMIN" ||
    role === "KNOWLEDGE_ADMIN" ||
    role === "REVIEWER";

  return {
    userId: username,
    displayName: displayName || username,
    department: "Ontology IAM",
    role,
    groups: groups.join(","),
    canAccessAdmin,
    summary: "",
    accessToken,
  };
}

type NavKey = "home" | "apps" | "tasks" | "knowledge" | "todo" | "admin";

export function App() {
  const [lang, setLang] = useState<"zh-CN" | "en-US">(() =>
    localStorage.getItem("wb_lang") === "en-US" ? "en-US" : "zh-CN",
  );
  const [theme, setTheme] = useState<"light" | "dark">(() =>
    localStorage.getItem("wb_theme") === "dark" ? "dark" : "light",
  );
  const isEn = lang === "en-US";

  useEffect(() => {
    document.documentElement.setAttribute("data-theme", theme);
    localStorage.setItem("wb_theme", theme);
  }, [theme]);

  useEffect(() => {
    localStorage.setItem("wb_lang", lang);
  }, [lang]);

  const [persona, setPersona] = useState<Persona | null>(null);
  const [authReady, setAuthReady] = useState(false);
  const [sessionExpired, setSessionExpired] = useState(false);
  const [nav, setNav] = useState<NavKey>("home");
  const [activeTask, setActiveTask] = useState<ObjectView<WorkbenchTaskProps> | null>(null);
  const [wizardAppId, setWizardAppId] = useState<string | null>(null);

  const [apps, setApps] = useState<ObjectView<WorkbenchAppProps>[]>([]);
  const [tasks, setTasks] = useState<ObjectView<WorkbenchTaskProps>[]>([]);
  const [runs, setRuns] = useState<ObjectView<Record<string, unknown>>[]>([]);
  const [rules, setRules] = useState<ObjectView<Record<string, unknown>>[]>([]);
  const [kbs, setKbs] = useState<ObjectView<KnowledgeBaseProps>[]>([]);
  const [entries, setEntries] = useState<ObjectView<KnowledgeEntryProps>[]>([]);
  const [collabs, setCollabs] = useState<ObjectView<CollaborationProps>[]>([]);
  const [proposals, setProposals] = useState<ObjectView<ProposalProps>[]>([]);
  const [notices, setNotices] = useState<ObjectView<NotificationProps>[]>([]);

  const [banner, setBanner] = useState<{ msg: string; intent: Intent } | null>(null);
  const [loading, setLoading] = useState(false);

  const showNotice = useCallback((msg: string, intent: Intent = Intent.PRIMARY) => {
    setBanner({ msg, intent });
  }, []);

  const refreshAll = useCallback(async () => {
    if (!persona?.accessToken) return;
    setLoading(true);
    try {
      const [a, t, r, rl, kb, ke, co, pr, no] = await Promise.all([
        searchObjects<WorkbenchAppProps>(persona, "WorkbenchApp").catch(() => []),
        searchObjects<WorkbenchTaskProps>(persona, "WorkbenchTask").catch(() => []),
        searchObjects<Record<string, unknown>>(persona, "TaskRun").catch(() => []),
        searchObjects<Record<string, unknown>>(persona, "ReconciliationRule").catch(() => []),
        searchObjects<KnowledgeBaseProps>(persona, "KnowledgeBase").catch(() => []),
        searchObjects<KnowledgeEntryProps>(persona, "KnowledgeEntry").catch(() => []),
        searchObjects<CollaborationProps>(persona, "CollaborationRequest").catch(() => []),
        searchObjects<ProposalProps>(persona, "KnowledgeProposal").catch(() => []),
        searchObjects<NotificationProps>(persona, "WorkbenchNotification").catch(() => []),
      ]);
      setApps(a);
      setTasks(t);
      setRuns(r);
      setRules(rl);
      setKbs(kb);
      setEntries(ke);
      setCollabs(co);
      setProposals(pr);
      setNotices(no);
      setActiveTask((prev) => (prev ? t.find((x) => x.pk === prev.pk) ?? null : null));
    } finally {
      setLoading(false);
    }
  }, [persona]);

  // Always verify/refresh identity with IAM on load without prompt=login.
  useEffect(() => {
    let cancelled = false;
    void (async () => {
      try {
        let s = await ensureValidSession(OIDC_CLIENT_ID);
        if (!s && import.meta.env.VITE_DEMO_AUTO_LOGIN === "true") {
          s = await demoQuickLogin(OIDC_CLIENT_ID, import.meta.env.VITE_ACTOR || "finance_zhang").catch(() => null);
        }
        if (!cancelled && s) {
          setPersona(derivePersonaFromSession(s.user.sub, s.user.name, s.accessToken, s.user.groups));
        }
      } finally {
        if (!cancelled) setAuthReady(true);
      }
    })();
    return () => {
      cancelled = true;
    };
  }, []);

  useEffect(() => onSessionEnded(() => setSessionExpired(true)), []);

  useEffect(() => {
    if (authReady && persona?.accessToken) {
      void refreshAll();
    }
  }, [authReady, persona?.userId, persona?.accessToken, refreshAll]);

  // Switch-App menu targets configured via deployment (/config.js) with Business Portal fixed first.
  const switchAppTargets = useMemo(() => {
    const out: Array<{ id: string; label: string; url: string }> = [];
    const portalUrl = deployment.portalUrl || import.meta.env.VITE_PORTAL_URL || "";
    const mroUrl = deployment.mroUrl || import.meta.env.VITE_MRO_URL || "";
    const scUrl = deployment.supplyChainUrl || import.meta.env.VITE_SUPPLY_CHAIN_URL || "";
    if (portalUrl) out.push({ id: "portal", label: isEn ? "Business Portal" : "业务门户", url: portalUrl });
    if (mroUrl) out.push({ id: "mro", label: isEn ? "Aviation MRO Board" : "航空维修看板", url: mroUrl });
    if (scUrl) out.push({ id: "supply", label: isEn ? "Supply Chain Control Tower" : "供应链控制塔", url: scUrl });
    return out;
  }, [isEn]);

  async function handleOpenTaskById(taskPk: string) {
    if (!persona) return;
    try {
      const found = tasks.find((x) => x.pk === taskPk);
      const fresh = found ?? (await getObject<WorkbenchTaskProps>(persona, "WorkbenchTask", taskPk));
      setActiveTask(fresh);
      setNav("tasks");
    } catch (e) {
      showNotice(e instanceof Error ? e.message : String(e), Intent.DANGER);
    }
  }

  function handleOpenTask(task: ObjectView<WorkbenchTaskProps>) {
    setActiveTask(task);
    setNav("tasks");
  }

  async function handleMarkNoticeRead(noticeId: string) {
    if (!persona) return;
    try {
      await applyAction(persona, "markNotificationRead", { notificationId: noticeId });
      await refreshAll();
    } catch (e) {
      showNotice(e instanceof Error ? e.message : String(e), Intent.DANGER);
    }
  }

  const unreadNotices = notices.filter((n) => !n.properties.isRead);
  const myPendingTodos =
    (persona
      ? tasks.filter((t) => t.properties.status === "PENDING_REVIEW" && t.properties.reviewerId === persona.userId).length +
        collabs.filter((c) => c.properties.assigneeId === persona.userId && c.properties.status === "PENDING").length +
        (persona.role === "REVIEWER"
          ? proposals.filter((p) => p.properties.status === "PENDING_APPROVAL").length
          : 0)
      : 0);

  if (authReady && !persona && !sessionExpired) {
    return (
      <div
        style={{
          height: "100%",
          display: "flex",
          alignItems: "center",
          justifyContent: "center",
          background: "var(--wb-subtle)",
          padding: 24,
        }}
        data-testid="wb-login-gate"
      >
        <div className="wb-panel" style={{ width: 420, maxWidth: "100%", padding: 28, gap: 16 }}>
          <div style={{ display: "flex", alignItems: "center", gap: 10 }}>
            <Scale size={20} style={{ color: "var(--wb-accent)" }} />
            <h1 style={{ margin: 0, fontSize: 18, fontWeight: 600 }}>
              {isEn ? "Enterprise Agent Workbench" : "企业智能体工作台"}
            </h1>
          </div>
          <p style={{ margin: 0, color: "var(--wb-text-2)", fontSize: 13 }}>
            {isEn
              ? "Sign in via enterprise OIDC SSO to review reconciliations, customer questionnaires, and governed approvals."
              : "请通过企业统一身份认证（OIDC PKCE）登录，进入财务核对、客户问卷审核与受控审批工作台。"}
          </p>
          <Button intent={Intent.PRIMARY} fill onClick={() => void startPKCELogin(OIDC_CLIENT_ID)}>
            <LogIn size={14} /> {isEn ? "Sign in with SSO" : "使用 SSO 登录"}
          </Button>
        </div>
      </div>
    );
  }

  if (!persona) {
    return (
      <div style={{ height: "100%", display: "flex", alignItems: "center", justifyContent: "center", color: "var(--wb-text-2)" }}>
        {isEn ? "Verifying session..." : "正在验证企业身份..."}
      </div>
    );
  }

  const isCollaboratorOnly = persona.role === "COLLABORATOR";

  return (
    <div className="wb-shell" data-testid="enterprise-workbench-shell">
      {/* 200px Deep-Navy Left Rail */}
      <aside className="wb-rail" aria-label="Workbench navigation">
        <div>
          <div className="wb-rail-brand">
            <Scale size={18} aria-hidden="true" />
            <span>{isEn ? "Agent Workbench" : "企业智能体工作台"}</span>
          </div>

          <div className="wb-rail-group">{isEn ? "Work" : "工作"}</div>
          {!isCollaboratorOnly && (
            <>
              <button
                type="button"
                className={`wb-rail-item ${nav === "home" && !activeTask ? "active" : ""}`}
                onClick={() => {
                  setActiveTask(null);
                  setNav("home");
                }}
              >
                <span style={{ display: "inline-flex", alignItems: "center", gap: 8 }}>
                  <Home size={15} /> {isEn ? "Home" : "首页"}
                </span>
              </button>
              <button
                type="button"
                className={`wb-rail-item ${nav === "apps" ? "active" : ""}`}
                onClick={() => {
                  setActiveTask(null);
                  setNav("apps");
                }}
              >
                <span style={{ display: "inline-flex", alignItems: "center", gap: 8 }}>
                  <LayoutGrid size={15} /> {isEn ? "App Center" : "应用中心"}
                </span>
              </button>
              <button
                type="button"
                className={`wb-rail-item ${nav === "tasks" || Boolean(activeTask) ? "active" : ""}`}
                onClick={() => {
                  setActiveTask(null);
                  setNav("tasks");
                }}
              >
                <span style={{ display: "inline-flex", alignItems: "center", gap: 8 }}>
                  <ClipboardCheck size={15} /> {isEn ? "Tasks" : "任务中心"}
                </span>
              </button>
              <button
                type="button"
                className={`wb-rail-item ${nav === "knowledge" ? "active" : ""}`}
                onClick={() => {
                  setActiveTask(null);
                  setNav("knowledge");
                }}
              >
                <span style={{ display: "inline-flex", alignItems: "center", gap: 8 }}>
                  <BookOpen size={15} /> {isEn ? "Knowledge" : "知识中心"}
                </span>
              </button>
            </>
          )}

          <button
            type="button"
            className={`wb-rail-item ${nav === "todo" ? "active" : ""}`}
            onClick={() => {
              setActiveTask(null);
              setNav("todo");
            }}
            data-testid="wb-nav-todo"
          >
            <span style={{ display: "inline-flex", alignItems: "center", gap: 8 }}>
              <Shield size={15} /> {isEn ? "Todos & Collab" : "待办与协作"}
            </span>
            {myPendingTodos > 0 && (
              <span
                className="wb-mono"
                style={{
                  background: "var(--wb-accent)",
                  color: "var(--wb-on-accent)",
                  borderRadius: 999,
                  padding: "0 6px",
                  fontSize: 11,
                }}
              >
                {myPendingTodos}
              </span>
            )}
          </button>

          {persona.canAccessAdmin && (
            <>
              <div className="wb-rail-group">{isEn ? "Admin" : "管理"}</div>
              <button
                type="button"
                className={`wb-rail-item ${nav === "admin" ? "active" : ""}`}
                onClick={() => {
                  setActiveTask(null);
                  setNav("admin");
                }}
                data-testid="wb-nav-admin"
              >
                <span style={{ display: "inline-flex", alignItems: "center", gap: 8 }}>
                  <Settings size={15} /> {isEn ? "Admin Console" : "管理后台"}
                </span>
              </button>
            </>
          )}
        </div>

        {/* Bottom Switch-App entry — rendered ONLY when configured */}
        <div>
          {switchAppTargets.length > 0 && (
            <div style={{ borderTop: "1px solid rgba(255,255,255,0.12)", paddingTop: 10 }} data-testid="wb-switch-app">
              <div className="wb-rail-group">{isEn ? "Switch App" : "切换应用"}</div>
              {switchAppTargets.map((target) => (
                <a
                  key={target.id}
                  href={target.url}
                  className="wb-rail-item"
                  style={{ textDecoration: "none" }}
                >
                  <span>{target.label}</span>
                  <ExternalLink size={13} aria-hidden="true" />
                </a>
              ))}
            </div>
          )}
        </div>
      </aside>

      {/* Main Column */}
      <div className="wb-main-col">
        {/* 52px Top Bar */}
        <header className="wb-topbar">
          <div style={{ display: "flex", alignItems: "center", gap: 10, minWidth: 0 }}>
            <strong style={{ fontSize: 15, fontWeight: 600 }}>
              {activeTask
                ? `${activeTask.properties.title} (${activeTask.pk})`
                : nav === "home"
                  ? isEn
                    ? "Workbench Home"
                    : "工作台首页"
                  : nav === "apps"
                    ? isEn
                      ? "App Center"
                      : "应用中心"
                    : nav === "tasks"
                      ? isEn
                        ? "Task Center"
                        : "任务中心"
                      : nav === "knowledge"
                        ? isEn
                          ? "Knowledge Center"
                          : "知识中心"
                        : nav === "todo"
                          ? isEn
                            ? "Todos & Collaboration"
                            : "待办与协作"
                          : isEn
                            ? "Admin Console"
                            : "管理后台"}
            </strong>
            <RoleBadge role={persona.role} />
          </div>

          <div style={{ display: "flex", alignItems: "center", gap: 8 }}>
            <Button small minimal loading={loading} onClick={() => void refreshAll()}>
              <RefreshCw size={14} /> {isEn ? "Refresh" : "刷新"}
            </Button>

            <Popover
              content={
                <div style={{ padding: 12, width: 340 }}>
                  <div style={{ fontWeight: 600, marginBottom: 8 }}>
                    {isEn ? "Notifications" : "站内消息"} ({unreadNotices.length})
                  </div>
                  {notices.length === 0 ? (
                    <div style={{ color: "var(--wb-text-3)", fontSize: 12 }}>
                      {isEn ? "No messages" : "暂无消息"}
                    </div>
                  ) : (
                    notices.slice(0, 6).map((n) => (
                      <div
                        key={n.pk}
                        style={{
                          padding: "8px 0",
                          borderBottom: "1px solid var(--wb-line)",
                          display: "flex",
                          flexDirection: "column",
                          gap: 4,
                        }}
                      >
                        <div style={{ display: "flex", justifyContent: "space-between", alignItems: "center" }}>
                          <strong style={{ fontSize: 12 }}>{n.properties.title}</strong>
                          {!n.properties.isRead && (
                            <Button small minimal onClick={() => void handleMarkNoticeRead(n.pk)}>
                              {isEn ? "Read" : "标为已读"}
                            </Button>
                          )}
                        </div>
                        <div style={{ fontSize: 12, color: "var(--wb-text-2)" }}>{n.properties.body}</div>
                      </div>
                    ))
                  )}
                </div>
              }
            >
              <Button small minimal>
                <Bell size={14} />
                {unreadNotices.length > 0 && (
                  <Tag intent={Intent.DANGER} round>
                    {unreadNotices.length > 99 ? "99+" : unreadNotices.length}
                  </Tag>
                )}
              </Button>
            </Popover>

            <Button small minimal onClick={() => setLang((l) => (l === "en-US" ? "zh-CN" : "en-US"))}>
              <Globe size={14} /> {isEn ? "中文" : "EN"}
            </Button>

            <Button small minimal onClick={() => setTheme((t) => (t === "dark" ? "light" : "dark"))}>
              {theme === "dark" ? <Sun size={14} /> : <Moon size={14} />}
            </Button>

            <span className="wb-mono" style={{ fontSize: 12, color: "var(--wb-text-2)" }} data-testid="wb-signed-in-user">
              {persona.displayName}
            </span>

            <Button small intent={Intent.DANGER} onClick={() => void logoutSSO(OIDC_CLIENT_ID)}>
              <LogOut size={13} /> {isEn ? "Sign Out" : "登出"}
            </Button>
          </div>
        </header>

        <main className="wb-body">
          {banner && (
            <div style={{ marginBottom: 12 }}>
              <Callout intent={banner.intent}>
                <div style={{ display: "flex", justifyContent: "space-between", alignItems: "center", gap: 8 }}>
                  <span>{banner.msg}</span>
                  <Button small minimal onClick={() => setBanner(null)}>
                    ×
                  </Button>
                </div>
              </Callout>
            </div>
          )}

          {isCollaboratorOnly ? (
            <TodoCollabView
              persona={persona}
              tasks={[]}
              collabs={collabs}
              proposals={[]}
              onOpenTask={handleOpenTask}
              onRefresh={refreshAll}
              onNotice={showNotice}
            />
          ) : activeTask ? (
            activeTask.properties.taskType === "FINANCE_RECON" ? (
              <FinanceReviewView
                persona={persona}
                task={activeTask}
                rules={rules}
                onBack={() => setActiveTask(null)}
                onRefreshParent={refreshAll}
                onNotice={showNotice}
              />
            ) : (
              <QuestionnaireReviewView
                persona={persona}
                task={activeTask}
                onBack={() => setActiveTask(null)}
                onRefreshParent={refreshAll}
                onNotice={showNotice}
              />
            )
          ) : nav === "home" ? (
            <WorkbenchHomeView
              persona={persona}
              apps={apps}
              tasks={tasks}
              collabs={collabs}
              proposals={proposals}
              onStartApp={(appId) => {
                setWizardAppId(appId);
                setNav("apps");
              }}
              onOpenTask={handleOpenTask}
              onNavigate={(k) => setNav(k as NavKey)}
            />
          ) : nav === "apps" ? (
            <AppCenterView
              persona={persona}
              apps={apps}
              rules={rules}
              kbs={kbs}
              initialWizardAppId={wizardAppId}
              onClearInitialWizard={() => setWizardAppId(null)}
              onRefresh={refreshAll}
              onOpenTaskById={handleOpenTaskById}
              onNotice={showNotice}
            />
          ) : nav === "tasks" ? (
            <TaskCenterView
              persona={persona}
              tasks={tasks}
              runs={runs}
              onOpenTask={handleOpenTask}
              onRefresh={refreshAll}
              onNotice={showNotice}
            />
          ) : nav === "knowledge" ? (
            <KnowledgeCenterView
              persona={persona}
              kbs={kbs}
              entries={entries}
              onNotice={showNotice}
            />
          ) : nav === "todo" ? (
            <TodoCollabView
              persona={persona}
              tasks={tasks}
              collabs={collabs}
              proposals={proposals}
              onOpenTask={handleOpenTask}
              onRefresh={refreshAll}
              onNotice={showNotice}
            />
          ) : persona.canAccessAdmin ? (
            <AdminConsoleView
              persona={persona}
              apps={apps}
              rules={rules}
              proposals={proposals}
              onRefresh={refreshAll}
              onNotice={showNotice}
            />
          ) : (
            <EmptyStateView
              kind="forbidden"
              title={isEn ? "Admin Access Required" : "无权访问管理后台"}
              description={
                isEn
                  ? "Only reviewers, knowledge admins, app admins, or system admins may open the admin console."
                  : "仅审核人、知识管理员、应用管理员或系统管理员可访问管理后台。"
              }
            />
          )}
        </main>
      </div>

      <SessionExpiredDialog
        open={sessionExpired}
        onSignIn={() => void startPKCELogin(OIDC_CLIENT_ID)}
      />
    </div>
  );
}
