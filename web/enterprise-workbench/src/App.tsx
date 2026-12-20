import { useCallback, useEffect, useState } from "react";
import {
  Button,
  Callout,
  HTMLSelect,
  Icon,
  Intent,
  Popover,
  Tag,
} from "@blueprintjs/core";
import { applyAction, getObject, searchObjects } from "./api";
import { RoleBadge } from "./components/StatusTags";
import { deployment } from "./deployment";
import { demoQuickLogin, ensureValidSession, IAM_PUBLIC_URL, impersonateSession, logoutSSO, OIDC_CLIENT_ID, onSessionEnded, startPKCELogin } from "./oidc";
import { PERSONAS } from "./types";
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

const CONSOLE_URL = deployment.consoleUrl || import.meta.env.VITE_CONSOLE_URL || "http://127.0.0.1:5174/";
const SUPPLY_CHAIN_URL = deployment.supplyChainUrl || import.meta.env.VITE_SUPPLY_CHAIN_URL || "http://127.0.0.1:5175/";
function bindSessionToPersona(username: string, accessToken: string, groups: string[]): Persona {
  const matched = PERSONAS.find((p) => p.userId === username);
  if (matched) {
    return { ...matched, accessToken, groups: groups.join(",") || matched.groups };
  }
  const isAdmin = groups.includes("sys_admin") || groups.includes("approvers") || groups.includes("kb_admin");
  return {
    userId: username,
    displayName: username,
    department: "Ontology IAM",
    role: groups.includes("sys_admin") ? "SYS_ADMIN" : groups.includes("approvers") ? "REVIEWER" : "BUSINESS_USER",
    groups: groups.join(","),
    canAccessAdmin: isAdmin,
    summary: "已通过内置 OIDC SSO (RS256 JWT) 登录认证。",
    accessToken,
  };
}

type NavKey = "home" | "apps" | "tasks" | "knowledge" | "todo";

export function App() {
  const [persona, setPersona] = useState<Persona>(PERSONAS[0]);
  const [authReady, setAuthReady] = useState(false);
  const [surface, setSurface] = useState<"WORKBENCH" | "ADMIN">("WORKBENCH");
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

  useEffect(() => {
    let cancelled = false;
    void (async () => {
      try {
        let s = await ensureValidSession(OIDC_CLIENT_ID);
        if (!s) {
          s = await demoQuickLogin(OIDC_CLIENT_ID, PERSONAS[0].userId).catch(() => null);
        }
        if (!cancelled && s) {
          setPersona(bindSessionToPersona(s.user.sub, s.accessToken, s.user.groups));
        }
      } catch (e) {
        if (!cancelled) showNotice(`SSO 登录初始化异常：${e instanceof Error ? e.message : String(e)}`, Intent.WARNING);
      } finally {
        if (!cancelled) setAuthReady(true);
      }
    })();
    return () => {
      cancelled = true;
    };
  }, [showNotice]);

  useEffect(
    () =>
      onSessionEnded(() => {
        showNotice("登录已结束，请重新登录。", Intent.WARNING);
        setPersona((prev) => ({ ...prev, accessToken: undefined }));
      }),
    [showNotice],
  );

  useEffect(() => {
    if (!authReady || !persona.accessToken) return;
    setActiveTask(null);
    setBanner(null);
    if (!persona.canAccessAdmin && surface === "ADMIN") {
      setSurface("WORKBENCH");
    }
    void refreshAll();
  }, [authReady, persona.userId, persona.accessToken]);

  async function openTaskById(taskId: string) {
    try {
      const obj = await getObject<WorkbenchTaskProps>(persona, "WorkbenchTask", taskId);
      setSurface("WORKBENCH");
      setNav("tasks");
      setActiveTask(obj);
    } catch (e) {
      showNotice(`无权访问任务 ${taskId}（OpenFGA 实时权限拦截）：${e instanceof Error ? e.message : String(e)}`, Intent.DANGER);
    }
  }

  async function handleNoticeClick(n: ObjectView<NotificationProps>) {
    try {
      if (!n.properties.isRead) {
        await applyAction(persona, "markNotificationRead", { notice: n.pk });
      }
      await refreshAll();
      if (n.properties.targetType === "WorkbenchTask") {
        await openTaskById(n.properties.targetPk);
      } else if (n.properties.targetType === "CollaborationRequest" || n.properties.targetType === "KnowledgeProposal") {
        setSurface("WORKBENCH");
        setActiveTask(null);
        setNav("todo");
      } else {
        setSurface("WORKBENCH");
        setActiveTask(null);
        setNav("knowledge");
      }
    } catch (e) {
      showNotice(e instanceof Error ? e.message : String(e), Intent.DANGER);
    }
  }

  const unreadNotices = notices.filter((n) => !n.properties.isRead).length;
  const todoCount =
    collabs.filter(
      (c) => c.properties.assigneeId === persona.userId && (c.properties.status === "OPEN" || c.properties.status === "PENDING"),
    ).length +
    (persona.role === "REVIEWER"
      ? proposals.filter((p) => p.properties.status === "PENDING_APPROVAL").length
      : 0);

  return (
    <div className="ea-layout">
      {/* Left Navigation Rail — 5 PRD Primary Front-Office Entries */}
      <aside className="ea-rail">
        <div className="ea-rail-brand">
          <div className="ea-brand-icon">智</div>
          <div>
            <div style={{ fontWeight: 700, fontSize: 13.5, lineHeight: 1.2 }}>企业智能体工作台</div>
            <div style={{ fontSize: 10.5, color: "#8ea1bd" }}>enterprise_agent · V1.0</div>
          </div>
        </div>

        <div className="ea-nav-section">
          <div className="ea-nav-label">前台工作台 (U02–U18)</div>
          <button
            className={`ea-nav-btn ${surface === "WORKBENCH" && nav === "home" && !activeTask ? "active" : ""}`}
            onClick={() => {
              setSurface("WORKBENCH");
              setActiveTask(null);
              setNav("home");
            }}
          >
            <Icon icon="home" size={14} /> 工作台首页
          </button>
          <button
            className={`ea-nav-btn ${surface === "WORKBENCH" && nav === "apps" && !activeTask ? "active" : ""}`}
            onClick={() => {
              setSurface("WORKBENCH");
              setActiveTask(null);
              setNav("apps");
            }}
          >
            <Icon icon="applications" size={14} /> 应用中心
          </button>
          <button
            className={`ea-nav-btn ${surface === "WORKBENCH" && (nav === "tasks" || Boolean(activeTask)) ? "active" : ""}`}
            onClick={() => {
              setSurface("WORKBENCH");
              setActiveTask(null);
              setNav("tasks");
            }}
          >
            <Icon icon="gantt-chart" size={14} /> 任务中心
            {tasks.length > 0 && <span className="ea-badge" style={{ background: "#2d72d2" }}>{tasks.length}</span>}
          </button>
          <button
            className={`ea-nav-btn ${surface === "WORKBENCH" && nav === "knowledge" && !activeTask ? "active" : ""}`}
            onClick={() => {
              setSurface("WORKBENCH");
              setActiveTask(null);
              setNav("knowledge");
            }}
          >
            <Icon icon="book" size={14} /> 知识中心
          </button>
          <button
            className={`ea-nav-btn ${surface === "WORKBENCH" && nav === "todo" && !activeTask ? "active" : ""}`}
            onClick={() => {
              setSurface("WORKBENCH");
              setActiveTask(null);
              setNav("todo");
            }}
          >
            <Icon icon="inbox" size={14} /> 待办与协作
            {todoCount > 0 && <span className="ea-badge">{todoCount}</span>}
          </button>
        </div>

        {persona.canAccessAdmin && (
          <div className="ea-nav-section" style={{ borderTop: "1px solid var(--ent-rail-border)", marginTop: 8 }}>
            <div className="ea-nav-label">治理与运营 (Q28 / A01–A15)</div>
            <button
              className={`ea-nav-btn ${surface === "ADMIN" ? "active" : ""}`}
              onClick={() => {
                setSurface("ADMIN");
                setActiveTask(null);
              }}
            >
              <Icon icon="cog" size={14} /> 管理后台
            </button>
          </div>
        )}

        <div style={{ marginTop: "auto", padding: "10px 8px", borderTop: "1px solid var(--ent-rail-border)" }}>
          <div className="ea-nav-label">跨应用门户</div>
          <a className="ea-nav-btn" href={CONSOLE_URL} target="_blank" rel="noreferrer">
            <Icon icon="diagram-tree" size={14} /> Foundry 本体控制台 (:5174)
          </a>
          <a className="ea-nav-btn" href={SUPPLY_CHAIN_URL} target="_blank" rel="noreferrer">
            <Icon icon="globe-network" size={14} /> 供应链控制塔 (:5175)
          </a>
        </div>
      </aside>

      {/* Main Column */}
      <div className="ea-main">
        <header className="ea-topbar">
          <div style={{ display: "flex", alignItems: "center", gap: 8 }}>
            <Tag intent={surface === "ADMIN" ? Intent.WARNING : Intent.PRIMARY} minimal>
              {surface === "ADMIN" ? "管理后台模式" : "前台工作台"}
            </Tag>
            <span className="ea-muted" style={{ fontSize: 12 }}>
              OpenFGA 实时权控 · MinIO S3 附件库 · 真实 excelize (.xlsx) 引擎
            </span>
          </div>

          <div style={{ display: "flex", alignItems: "center", gap: 8 }}>
            {/* 7-Persona Audited OIDC Identity Switcher (U01) */}
            <div style={{ display: "flex", alignItems: "center", gap: 6 }}>
              <Tag minimal intent={persona.accessToken ? Intent.SUCCESS : Intent.WARNING} style={{ fontSize: 10 }}>
                {persona.accessToken ? "OIDC JWT" : "未登录"}
              </Tag>
              <HTMLSelect
                value={persona.userId}
                onChange={(e) => {
                  const targetUser = e.target.value;
                  void impersonateSession(OIDC_CLIENT_ID, targetUser, persona.accessToken)
                    .then((s) => setPersona(bindSessionToPersona(s.user.sub, s.accessToken, s.user.groups)))
                    .catch((err) => showNotice(`身份签发失败：${err instanceof Error ? err.message : String(err)}`, Intent.DANGER));
                }}
              >
                {PERSONAS.map((p) => (
                  <option key={p.userId} value={p.userId}>
                    {p.displayName} ({p.role})
                  </option>
                ))}
                {!PERSONAS.some((p) => p.userId === persona.userId) && (
                  <option value={persona.userId}>{persona.displayName}</option>
                )}
              </HTMLSelect>
              <RoleBadge role={persona.role} />
              <Button small minimal icon="log-in" title="OIDC PKCE 单点登录" onClick={() => void startPKCELogin(OIDC_CLIENT_ID, "login")} />
              <a
                className="bp6-button bp6-small bp6-minimal"
                href={`${IAM_PUBLIC_URL}/account`}
                target="_blank"
                rel="noreferrer"
                title="个人安全中心 (改密 / TOTP MFA / PAT)"
                style={{ textDecoration: "none" }}
              >
                安全中心
              </a>
              {persona.accessToken && (
                <Button small minimal icon="log-out" title="单点登出" onClick={() => void logoutSSO(OIDC_CLIENT_ID)} />
              )}
            </div>

            {persona.canAccessAdmin && (
              <Button
                small
                intent={surface === "ADMIN" ? Intent.PRIMARY : Intent.NONE}
                icon={surface === "ADMIN" ? "desktop" : "cog"}
                onClick={() => setSurface(surface === "ADMIN" ? "WORKBENCH" : "ADMIN")}
              >
                {surface === "ADMIN" ? "切回工作台" : "进入管理后台"}
              </Button>
            )}

            {/* Notification Popover (U19) */}
            <Popover
              content={
                <div style={{ width: 340, padding: 12 }}>
                  <div style={{ fontWeight: 700, marginBottom: 8 }}>站内消息中心 (U19 · 跳转前实时验权)</div>
                  {notices.length === 0 ? (
                    <div className="ea-muted">暂无站内通知</div>
                  ) : (
                    notices.map((n) => (
                      <div
                        key={n.pk}
                        style={{
                          padding: "7px 8px",
                          borderBottom: "1px solid #edf1f6",
                          cursor: "pointer",
                          background: n.properties.isRead ? "#fff" : "#f3f8ff",
                        }}
                        onClick={() => handleNoticeClick(n)}
                      >
                        <div style={{ fontWeight: n.properties.isRead ? 500 : 700, fontSize: 12.5 }}>
                          {n.properties.title}
                        </div>
                        <div className="ea-muted" style={{ fontSize: 11.5, marginTop: 2 }}>{n.properties.body}</div>
                      </div>
                    ))
                  )}
                </div>
              }
            >
              <Button small icon="notifications" minimal>
                消息 {unreadNotices > 0 && <Tag round intent={Intent.DANGER}>{unreadNotices}</Tag>}
              </Button>
            </Popover>

            {/* Help & Sample Downloads Popover (U21) */}
            <Popover
              content={
                <div style={{ width: 310, padding: 12, fontSize: 12 }}>
                  <div style={{ fontWeight: 700, marginBottom: 6 }}>帮助与内置实测样例 (U21)</div>
                  <div className="ea-muted" style={{ marginBottom: 8 }}>
                    所有样例均为后台通过 excelize 动态生成的真实 .xlsx 工作簿，可直接下载并上传测试 T01–T20：
                  </div>
                  <div style={{ display: "flex", flexDirection: "column", gap: 6 }}>
                    <a href="/wb/api/workbench/samples/inbound.xlsx" download>
                      1. 入库明细样例 (含前导零 001/1、缺批号副表 T01/T04)
                    </a>
                    <a href="/wb/api/workbench/samples/consumption.xlsx" download>
                      2. 车间耗用产出样例 (含差异、0值、单位冲突 T02–T07)
                    </a>
                    <a href="/wb/api/workbench/samples/questionnaire.xlsx" download>
                      3. 客户双语问卷样例 (2工作表、公式/合并/已有值 T11–T13)
                    </a>
                  </div>
                </div>
              }
            >
              <Button small icon="help" minimal>
                样例
              </Button>
            </Popover>

            <Button small minimal icon="refresh" loading={loading} onClick={() => refreshAll()} />
          </div>
        </header>

        {banner && (
          <div style={{ padding: "8px 14px 0" }}>
            <Callout intent={banner.intent} style={{ padding: "7px 12px" }}>
              <div style={{ display: "flex", justifyContent: "space-between", alignItems: "center", gap: 8 }}>
                <span>{banner.msg}</span>
                <Button small minimal icon="cross" onClick={() => setBanner(null)} />
              </div>
            </Callout>
          </div>
        )}

        <main className="ea-body">
          {surface === "ADMIN" ? (
            <AdminConsoleView
              persona={persona}
              apps={apps}
              rules={rules}
              proposals={proposals}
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
              onNavigate={(k) => setNav(k as NavKey)}
              onOpenTask={(t) => setActiveTask(t)}
              onStartApp={(appId) => {
                setWizardAppId(appId);
                setNav("apps");
              }}
            />
          ) : nav === "apps" ? (
            <AppCenterView
              persona={persona}
              apps={apps}
              rules={rules}
              kbs={kbs as unknown as ObjectView<Record<string, unknown>>[]}
              initialWizardAppId={wizardAppId}
              onClearInitialWizard={() => setWizardAppId(null)}
              onRefresh={refreshAll}
              onOpenTaskById={openTaskById}
              onNotice={showNotice}
            />
          ) : nav === "tasks" ? (
            <TaskCenterView
              persona={persona}
              tasks={tasks}
              runs={runs}
              onOpenTask={(t) => setActiveTask(t)}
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
          ) : (
            <TodoCollabView
              persona={persona}
              collabs={collabs}
              proposals={proposals}
              tasks={tasks}
              onOpenTask={(t) => setActiveTask(t)}
              onRefresh={refreshAll}
              onNotice={showNotice}
            />
          )}
        </main>
      </div>
    </div>
  );
}

export default App;
