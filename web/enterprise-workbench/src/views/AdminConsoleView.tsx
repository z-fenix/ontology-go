import { useEffect, useState } from "react";
import {
  Button,
  Callout,
  HTMLSelect,
  HTMLTable,
  Intent,
  Tab,
  Tabs,
  Tag,
} from "../components/LedgerPrimitives";
import { Bar, BarChart, CartesianGrid, ResponsiveContainer, Tooltip, XAxis, YAxis } from "recharts";
import {
  applyAction,
  authHeaders,
  checkLivePermissions,
  executePlatformMetrics,
  listActionRuns,
  mutatePermission,
  searchObjects,
} from "../api";
import { DataLevelTag, RoleBadge } from "../components/StatusTags";
import { deployment } from "../deployment";
import { authorizedFetch, IAM_API_BASE } from "../oidc";
import type {
  ObjectView,
  Persona,
  PlatformMetricsOutput,
  ProposalProps,
  WorkbenchAppProps,
} from "../types";

interface Props {
  persona: Persona;
  apps: ObjectView<WorkbenchAppProps>[];
  rules: ObjectView<Record<string, unknown>>[];
  proposals: ObjectView<ProposalProps>[];
  onRefresh: () => Promise<void>;
  onNotice: (msg: string, intent?: Intent) => void;
}

export function AdminConsoleView({ persona, apps, rules, proposals, onRefresh, onNotice }: Props) {
  const [tab, setTab] = useState("overview");
  const [metrics, setMetrics] = useState<PlatformMetricsOutput | null>(null);
  const [users, setUsers] = useState<ObjectView<Record<string, unknown>>[]>([]);
  const [templates, setTemplates] = useState<ObjectView<Record<string, unknown>>[]>([]);
  const [models, setModels] = useState<ObjectView<Record<string, unknown>>[]>([]);
  const [policies, setPolicies] = useState<ObjectView<Record<string, unknown>>[]>([]);
  const [auditRuns, setAuditRuns] = useState<Array<Record<string, unknown>>>([]);

  // A03 / T17 Live OpenFGA Permission Matrix
  const [checkUser, setCheckUser] = useState("sales_li");
  const [fgaEnabled, setFgaEnabled] = useState(false);
  const [permChecks, setPermChecks] = useState<Array<{ label: string; relation: string; object: string; allowed: boolean }>>([]);
  const [iamUsers, setIamUsers] = useState<Array<{ id: string; username: string; displayName: string; status: string; groups?: string[]; roles?: string[]; effectiveClearance?: string; mfaEnabled?: boolean }>>([]);
  const [busy, setBusy] = useState(false);

  async function loadAdminData() {
    try {
      const [m, u, tpl, mb, pol, ar] = await Promise.all([
        executePlatformMetrics(persona).catch(() => null),
        searchObjects<Record<string, unknown>>(persona, "UserDirectory").catch(() => []),
        searchObjects<Record<string, unknown>>(persona, "TemplateMapping").catch(() => []),
        searchObjects<Record<string, unknown>>(persona, "ModelBinding").catch(() => []),
        searchObjects<Record<string, unknown>>(persona, "RetentionPolicy").catch(() => []),
        listActionRuns(persona, 25).catch(() => []),
      ]);
      setMetrics(m);
      setUsers(u);
      setTemplates(tpl);
      setModels(mb);
      setPolicies(pol);
      setAuditRuns(ar);
      authorizedFetch(`${IAM_API_BASE}/api/v1/iam/users`, { headers: authHeaders(persona) })
        .then((r) => (r.ok ? r.json() : { users: [] }))
        .then((d: { users?: typeof iamUsers }) => setIamUsers(d.users ?? []))
        .catch(() => setIamUsers([]));
    } catch (e) {
      onNotice(e instanceof Error ? e.message : String(e), Intent.DANGER);
    }
  }

  async function loadPermMatrix(uid: string) {
    try {
      const res = await checkLivePermissions(persona, uid);
      setFgaEnabled(res.fgaEnabled);
      setPermChecks(res.checks ?? []);
    } catch (e) {
      onNotice(e instanceof Error ? e.message : String(e), Intent.DANGER);
    }
  }

  useEffect(() => {
    void loadAdminData();
  }, [persona.userId]);

  useEffect(() => {
    void loadPermMatrix(checkUser);
  }, [checkUser, persona.userId]);

  async function handleToggle(targetKind: "APP" | "MODEL", targetId: string, newStatus: string) {
    setBusy(true);
    try {
      await applyAction(persona, "toggleAppOrModel", { targetKind, targetId, newStatus });
      await onRefresh();
      await loadAdminData();
      onNotice(
        targetKind === "MODEL"
          ? `A10/T18 已将模型 ${targetId} 切换为 ${newStatus}（任务内规则核对、原文查看与人工审核不受中断）`
          : `A04 已将应用 ${targetId} 切换为 ${newStatus}`,
        Intent.PRIMARY,
      );
    } catch (e) {
      onNotice(e instanceof Error ? e.message : String(e), Intent.DANGER);
    } finally {
      setBusy(false);
    }
  }

  async function handleFgaOp(op: "grant" | "revoke", userId: string, relation: string, object: string) {
    setBusy(true);
    try {
      await mutatePermission(persona, op, userId, relation, object);
      await loadPermMatrix(userId);
      onNotice(
        `T17 OpenFGA 实时${op === "revoke" ? "撤权" : "授权"}已生效：user:${userId} ${relation} ${object}（缓存已即时失效）`,
        op === "revoke" ? Intent.WARNING : Intent.SUCCESS,
      );
    } catch (e) {
      onNotice(e instanceof Error ? e.message : String(e), Intent.DANGER);
    } finally {
      setBusy(false);
    }
  }

  const chartData = metrics
    ? [
        { name: "一致项", count: metrics.reconMatchedCount },
        { name: "差异/漏填", count: metrics.reconExceptionCount },
        { name: "无法核对", count: metrics.reconUnableCount },
        { name: "自动预填题", count: metrics.questionnaireAutoFilled },
        { name: "失效知识", count: metrics.expiredKnowledgeCount },
        { name: "待审建议", count: metrics.openProposalsCount },
      ]
    : [];

  return (
    <div className="ea-scroll">
      <Callout intent={Intent.PRIMARY} icon="cog" style={{ marginBottom: 12 }}>
        <strong>管理后台 ({persona.displayName} · <RoleBadge role={persona.role} />)</strong> — 遵循 PRD P01 最小职责分离：
        系统管理员可管理 OpenFGA 实时授/撤权、审计与保留策略但不可读取业务任务正文；应用管理员维护应用/模板/规则/模型；业务审核人独立审批知识发布。
      </Callout>

      <Tabs selectedTabId={tab} onChange={(t) => setTab(String(t))} renderActiveTabPanelOnly>
        <Tab
          id="overview"
          title="运营与成本总览 (A01/A13)"
          panel={
            <div style={{ marginTop: 10 }}>
              {metrics ? (
                <>
                  <div className="ea-kpi-grid">
                    <div className="ea-kpi">
                      <div className="ea-kpi-label">平台任务总量</div>
                      <div className="ea-kpi-val">{metrics.totalTasks}</div>
                      <div className="ea-kpi-sub">已完成 {metrics.completedTasks} · 待审 {metrics.pendingReviewTasks}</div>
                    </div>
                    <div className="ea-kpi">
                      <div className="ea-kpi-label">问卷自动覆盖率</div>
                      <div className="ea-kpi-val">{metrics.questionnaireCoveragePct.toFixed(1)}%</div>
                      <div className="ea-kpi-sub">
                        {metrics.questionnaireAutoFilled} / {metrics.questionnaireTotal} 题自动匹配
                      </div>
                    </div>
                    <div className="ea-kpi">
                      <div className="ea-kpi-label">累计计算成本 (A13)</div>
                      <div className="ea-kpi-val">¥{metrics.totalCostCny.toFixed(2)}</div>
                      <div className="ea-kpi-sub">单有效任务均摊 ¥{metrics.avgCostPerEffectiveTask.toFixed(2)}</div>
                    </div>
                    <div className="ea-kpi">
                      <div className="ea-kpi-label">重试批次 / 过期知识</div>
                      <div className="ea-kpi-val">
                        {metrics.totalRetryRuns} / {metrics.expiredKnowledgeCount}
                      </div>
                      <div className="ea-kpi-sub">重试成本计入原任务不重计</div>
                    </div>
                  </div>
                  <div className="ea-card" style={{ height: 240 }}>
                    <div className="ea-card-title">试点业务指标分布 (computePlatformMetrics)</div>
                    <ResponsiveContainer width="100%" height={180}>
                      <BarChart data={chartData}>
                        <CartesianGrid strokeDasharray="3 3" stroke="#e5ebf3" />
                        <XAxis dataKey="name" tick={{ fontSize: 11 }} />
                        <YAxis allowDecimals={false} tick={{ fontSize: 11 }} />
                        <Tooltip />
                        <Bar dataKey="count" fill="#1d5bbf" radius={[3, 3, 0, 0]} />
                      </BarChart>
                    </ResponsiveContainer>
                  </div>
                </>
              ) : (
                <Callout>正在加载平台指标...</Callout>
              )}
            </div>
          }
        />

        <Tab
          id="permissions"
          title="角色与 OpenFGA 实时权控 (A02/A03/T17)"
          panel={
            <div style={{ marginTop: 10 }}>
              <div className="ea-card">
                <div className="ea-card-title">
                  <span>OpenFGA 实时权限矩阵校验与立即撤权演练 (T17 / P02 / P03)</span>
                  <Tag intent={fgaEnabled ? Intent.SUCCESS : Intent.WARNING}>
                    {fgaEnabled ? "OpenFGA 实时鉴权已连接" : "未连接 OpenFGA"}
                  </Tag>
                </div>
                <div style={{ display: "flex", gap: 10, alignItems: "center", marginBottom: 10, flexWrap: "wrap" }}>
                  <span>检测目标账号：</span>
                  <HTMLSelect value={checkUser} onChange={(e) => setCheckUser(e.target.value)}>
                    {(users.length > 0
                      ? users.map((u) => ({
                          userId: String(u.properties.userId ?? u.pk),
                          label: `${String(u.properties.displayName ?? u.pk)} (${String(u.properties.userId ?? u.pk)})`,
                        }))
                      : [
                          { userId: "sales_li", label: "sales_li" },
                          { userId: "finance_zhang", label: "finance_zhang" },
                          { userId: "collab_wang", label: "collab_wang" },
                          { userId: "reviewer_chen", label: "reviewer_chen" },
                          { userId: "kb_admin_zhao", label: "kb_admin_zhao" },
                          { userId: "app_admin_sun", label: "app_admin_sun" },
                          { userId: "sys_admin_lin", label: "sys_admin_lin" },
                        ]
                    ).map((opt) => (
                      <option key={opt.userId} value={opt.userId}>
                        {opt.label}
                      </option>
                    ))}
                  </HTMLSelect>
                  <Button small icon="refresh" onClick={() => loadPermMatrix(checkUser)}>
                    重新检测
                  </Button>
                  <Button
                    small
                    intent={Intent.DANGER}
                    outlined
                    disabled={persona.role !== "SYS_ADMIN"}
                    loading={busy}
                    onClick={() => handleFgaOp("revoke", "sales_li", "owner", "wb_task:TASK-QST-202612")}
                  >
                    T17 演练：立即撤销 sales_li 对 TASK-QST-202612 权限
                  </Button>
                  <Button
                    small
                    intent={Intent.SUCCESS}
                    outlined
                    disabled={persona.role !== "SYS_ADMIN"}
                    loading={busy}
                    onClick={() => handleFgaOp("grant", "sales_li", "owner", "wb_task:TASK-QST-202612")}
                  >
                    恢复 sales_li 对 TASK-QST-202612 权限
                  </Button>
                </div>

                <HTMLTable compact striped style={{ width: "100%" }}>
                  <thead>
                    <tr>
                      <th>受控对象与动作</th>
                      <th>OpenFGA Relation</th>
                      <th>OpenFGA Object</th>
                      <th>实时校验结果</th>
                      <th>快捷授/撤权 (仅系统管理员)</th>
                    </tr>
                  </thead>
                  <tbody>
                    {permChecks.map((c) => (
                      <tr key={`${c.relation}-${c.object}`}>
                        <td>{c.label}</td>
                        <td className="ea-mono">{c.relation}</td>
                        <td className="ea-mono">{c.object}</td>
                        <td>
                          <Tag intent={c.allowed ? Intent.SUCCESS : Intent.DANGER}>
                            {c.allowed ? "ALLOW" : "DENY"}
                          </Tag>
                        </td>
                        <td>
                          {persona.role === "SYS_ADMIN" &&
                          (c.relation === "can_view_source" || c.relation === "viewer") ? (
                            <Button
                              small
                              minimal
                              intent={c.allowed ? Intent.DANGER : Intent.SUCCESS}
                              loading={busy}
                              onClick={() =>
                                handleFgaOp(
                                  c.allowed ? "revoke" : "grant",
                                  checkUser,
                                  c.relation === "can_view_source" ? "source_owner" : "owner",
                                  c.object,
                                )
                              }
                            >
                              {c.allowed ? "立即撤权" : "授予"}
                            </Button>
                          ) : (
                            <span className="ea-muted">—</span>
                          )}
                        </td>
                      </tr>
                    ))}
                  </tbody>
                </HTMLTable>
              </div>

              <div className="ea-card">
                <div className="ea-card-title" style={{ display: "flex", justifyContent: "space-between", alignItems: "center" }}>
                  <span>统一身份中心实时目录 (OIDC + OpenFGA)</span>
                  {deployment.consoleUrl && (
                    <a href={deployment.consoleUrl} target="_blank" rel="noreferrer" style={{ fontSize: 12 }}>
                      打开完整 IAM 管理台 →
                    </a>
                  )}
                </div>
                <HTMLTable compact striped style={{ width: "100%" }}>
                  <thead>
                    <tr>
                      <th>账号</th>
                      <th>显示名称</th>
                      <th>状态 / MFA</th>
                      <th>所属部门组</th>
                      <th>实时保密级别</th>
                    </tr>
                  </thead>
                  <tbody>
                    {iamUsers.map((u) => (
                      <tr key={u.id}>
                        <td className="ea-mono">{u.username}</td>
                        <td>{u.displayName}</td>
                        <td>
                          <Tag minimal intent={u.status === "ACTIVE" ? Intent.SUCCESS : Intent.DANGER}>{u.status}</Tag>{" "}
                          {u.mfaEnabled && <Tag minimal intent={Intent.PRIMARY}>MFA</Tag>}
                        </td>
                        <td>{(u.groups ?? []).map((g) => <Tag key={g} minimal style={{ marginRight: 4 }}>{g}</Tag>)}</td>
                        <td><Tag minimal intent={u.effectiveClearance === "RESTRICTED" ? Intent.DANGER : Intent.WARNING}>{u.effectiveClearance ?? "INTERNAL"}</Tag></td>
                      </tr>
                    ))}
                  </tbody>
                </HTMLTable>
              </div>

              <div className="ea-card">
                <div className="ea-card-title">6 类治理角色目录 (A02 / P01)</div>
                <HTMLTable compact striped style={{ width: "100%" }}>
                  <thead>
                    <tr>
                      <th>账号</th>
                      <th>姓名</th>
                      <th>部门</th>
                      <th>治理角色</th>
                      <th>权限范围说明</th>
                    </tr>
                  </thead>
                  <tbody>
                    {users.map((u) => (
                      <tr key={u.pk}>
                        <td className="ea-mono">{String(u.properties.userId ?? u.pk)}</td>
                        <td>{String(u.properties.displayName ?? "—")}</td>
                        <td>{String(u.properties.department ?? "—")}</td>
                        <td>
                          <RoleBadge role={String(u.properties.role ?? "")} />
                        </td>
                        <td className="ea-muted">
                          {String(u.properties.permissionNote ?? "—")}
                          {Boolean(u.properties.canViewSource) && (
                            <>
                              {" "}
                              <Tag minimal intent={Intent.SUCCESS}>可看生产原件</Tag>
                            </>
                          )}
                        </td>
                      </tr>
                    ))}
                  </tbody>
                </HTMLTable>
              </div>
            </div>
          }
        />

        <Tab
          id="apps-rules"
          title="应用 / 规则 / 模型绑定 (A04-A06/A10/T18)"
          panel={
            <div style={{ marginTop: 10 }}>
              <div className="ea-card">
                <div className="ea-card-title">岗位应用启停控制 (A04)</div>
                <HTMLTable compact striped style={{ width: "100%" }}>
                  <thead>
                    <tr>
                      <th>应用</th>
                      <th>版本</th>
                      <th>密级</th>
                      <th>状态</th>
                      <th>操作</th>
                    </tr>
                  </thead>
                  <tbody>
                    {apps.map((a) => (
                      <tr key={a.pk}>
                        <td>
                          <strong>{a.properties.appName}</strong> <span className="ea-mono ea-muted">({a.pk})</span>
                        </td>
                        <td className="ea-mono">{a.properties.versionLabel}</td>
                        <td>
                          <DataLevelTag level={a.properties.dataClassification} />
                        </td>
                        <td>
                          <Tag intent={a.properties.status === "ACTIVE" ? Intent.SUCCESS : Intent.WARNING}>
                            {a.properties.status}
                          </Tag>
                        </td>
                        <td>
                          <Button
                            small
                            loading={busy}
                            intent={a.properties.status === "ACTIVE" ? Intent.WARNING : Intent.SUCCESS}
                            onClick={() =>
                              handleToggle("APP", a.pk, a.properties.status === "ACTIVE" ? "PAUSED" : "ACTIVE")
                            }
                          >
                            {a.properties.status === "ACTIVE" ? "暂停应用" : "恢复发布"}
                          </Button>
                        </td>
                      </tr>
                    ))}
                  </tbody>
                </HTMLTable>
              </div>

              <div className="ea-card">
                <div className="ea-card-title">
                  <span>受控模型与推理服务绑定 (A10 / D01 / T08 / T18)</span>
                  <Tag minimal intent={Intent.WARNING}>切换 UNAVAILABLE 可实测 T18 故障降级</Tag>
                </div>
                <HTMLTable compact striped style={{ width: "100%" }}>
                  <thead>
                    <tr>
                      <th>绑定 ID / 模型</th>
                      <th>部署环境</th>
                      <th>最高允许密级</th>
                      <th>状态</th>
                      <th>故障降级动作</th>
                      <th>操作</th>
                    </tr>
                  </thead>
                  <tbody>
                    {models.map((m) => {
                      const p = m.properties;
                      const active = p.status === "ACTIVE";
                      return (
                        <tr key={m.pk}>
                          <td>
                            <strong>{String(p.displayName)}</strong>
                            <div className="ea-mono ea-muted">
                              {String(p.bindingId)} · {String(p.modelVersion)}
                            </div>
                          </td>
                          <td>{String(p.deploymentEnv)}</td>
                          <td>
                            <DataLevelTag level={String(p.maxAllowedLevel)} />
                          </td>
                          <td>
                            <Tag intent={active ? Intent.SUCCESS : Intent.DANGER}>{String(p.status)}</Tag>
                          </td>
                          <td style={{ fontSize: 11.5 }}>{String(p.fallbackBehavior)}</td>
                          <td>
                            <Button
                              small
                              loading={busy}
                              intent={active ? Intent.DANGER : Intent.SUCCESS}
                              onClick={() => handleToggle("MODEL", m.pk, active ? "UNAVAILABLE" : "ACTIVE")}
                            >
                              {active ? "模拟不可用 (T18)" : "恢复可用"}
                            </Button>
                          </td>
                        </tr>
                      );
                    })}
                  </tbody>
                </HTMLTable>
              </div>

              <div className="ea-card">
                <div className="ea-card-title">受控核对规则 (A06) 与模板映射 (A05)</div>
                <HTMLTable compact striped style={{ width: "100%", marginBottom: 10 }}>
                  <thead>
                    <tr>
                      <th>规则 ID</th>
                      <th>名称</th>
                      <th>版本</th>
                      <th>同键汇总</th>
                      <th>容差</th>
                      <th>审批人</th>
                    </tr>
                  </thead>
                  <tbody>
                    {rules.map((r) => (
                      <tr key={r.pk}>
                        <td className="ea-mono">{r.pk}</td>
                        <td>{String(r.properties.ruleName)}</td>
                        <td className="ea-mono">v{String(r.properties.versionNumber)}</td>
                        <td>{r.properties.allowLineMerge ? "允许" : "禁止"}</td>
                        <td className="ea-mono">{String(r.properties.tolerance)}</td>
                        <td className="ea-mono">{String(r.properties.approvedBy)}</td>
                      </tr>
                    ))}
                  </tbody>
                </HTMLTable>
                <div style={{ fontSize: 12 }} className="ea-muted">
                  已发布模板映射：{templates.map((t) => `${String(t.properties.templateName)} (v${String(t.properties.versionNumber)})`).join("；")}
                </div>
              </div>
            </div>
          }
        />

        <Tab
          id="audit-retention"
          title="审计追溯与数据保留 (A12/A15/T20)"
          panel={
            <div style={{ marginTop: 10 }}>
              <div className="ea-card">
                <div className="ea-card-title">
                  <span>四类数据保留策略 (D03 / A15 / T20)</span>
                  <Tag minimal intent={Intent.WARNING}>
                    待审知识提案：{proposals.filter((p) => p.properties.status === "PENDING_APPROVAL").length} 条
                  </Tag>
                </div>
                <HTMLTable compact striped style={{ width: "100%" }}>
                  <thead>
                    <tr>
                      <th>策略 ID</th>
                      <th>数据类别</th>
                      <th>保留天数</th>
                      <th>归档提醒</th>
                      <th>到期清理动作</th>
                    </tr>
                  </thead>
                  <tbody>
                    {policies.map((p) => (
                      <tr key={p.pk}>
                        <td className="ea-mono">{p.pk}</td>
                        <td><strong>{String(p.properties.displayName)}</strong></td>
                        <td className="ea-mono">{String(p.properties.retentionDays)} 天</td>
                        <td>{String(p.properties.archiveReminderDays)} 天前</td>
                        <td className="ea-muted">{String(p.properties.cleanupAction)}</td>
                      </tr>
                    ))}
                  </tbody>
                </HTMLTable>
              </div>

              <div className="ea-card">
                <div className="ea-card-title">虚拟 [Log] 动作审计记录 (A12 · 最新 {auditRuns.length} 条)</div>
                <HTMLTable compact striped style={{ width: "100%" }}>
                  <thead>
                    <tr>
                      <th>Run ID</th>
                      <th>Action</th>
                      <th>执行人</th>
                      <th>状态</th>
                      <th>时间</th>
                    </tr>
                  </thead>
                  <tbody>
                    {auditRuns.map((r, i) => (
                      <tr key={String(r.runId ?? i)}>
                        <td className="ea-mono">{String(r.runId ?? "—").slice(0, 14)}</td>
                        <td className="ea-mono"><strong>{String(r.actionType ?? r.actionName ?? "—")}</strong></td>
                        <td className="ea-mono">{String(r.actor ?? "—")}</td>
                        <td>
                          <Tag minimal intent={String(r.status) === "COMMITTED" ? Intent.SUCCESS : Intent.DANGER}>
                            {String(r.status ?? "—")}
                          </Tag>
                        </td>
                        <td className="ea-mono ea-muted">{String(r.createdAt ?? r.submittedAt ?? "—")}</td>
                      </tr>
                    ))}
                  </tbody>
                </HTMLTable>
              </div>
            </div>
          }
        />
      </Tabs>
    </div>
  );
}
