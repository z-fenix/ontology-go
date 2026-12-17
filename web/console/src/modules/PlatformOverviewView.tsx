import { ArrowRight, ExternalLink, GitBranch, Layers, RefreshCw, ShieldCheck, Sparkles } from "lucide-react";
import { useCallback, useEffect, useState } from "react";
import {
  CORE_SERVICE_ORDER,
  getCompiledOntology,
  iamRequest,
  listAgentApprovals,
  listFunctionRuntimes,
  probeServiceHealth,
  type AgentApproval,
  type FunctionRuntimeRecord,
  type SessionConfig,
} from "../api";
import type { ConsolePageKey } from "../components/ConsoleShell";
import { Badge, Button, Card, CardBody, CardHeader, KpiCard, Spinner } from "../design-system";
import { IAM_PUBLIC_URL } from "../oidc";
import type { CompiledOntology, OntologySummary, ScenarioMeta } from "../types";

interface OverviewProps {
  session: SessionConfig;
  ontologies: OntologySummary[];
  compiled: CompiledOntology | null;
  scenarios: ScenarioMeta[];
  onNavigate: (page: ConsolePageKey) => void;
  onSelectOntology: (apiName: string, targetPage?: ConsolePageKey) => void;
  onHealthUpdate?: (healthy: number, total: number) => void;
}

interface OntologyMetaRow {
  summary: OntologySummary;
  objectCount: number;
  linkCount: number;
  actionCount: number;
  functionCount: number;
  runtime?: FunctionRuntimeRecord;
}

interface IamAuditItem {
  id: number | string;
  actorId?: string;
  actorUsername?: string;
  action: string;
  targetType?: string;
  targetId?: string;
  outcome?: string;
  createdAt: string;
}

const PORTAL_LINKS = [
  { name: "MRO 航材驾驶舱", port: ":5173", domain: "mro", url: "http://127.0.0.1:5173/" },
  { name: "供应链控制塔", port: ":5175", domain: "supply_chain", url: "http://127.0.0.1:5175/" },
  { name: "企业治理工作台", port: ":5176", domain: "enterprise_agent", url: "http://127.0.0.1:5176/" },
  { name: "统一身份账户中心", port: ":8087", domain: "OIDC SSO", url: `${IAM_PUBLIC_URL}/account`, highlight: true },
];

export function PlatformOverviewView({
  session,
  ontologies,
  compiled,
  scenarios,
  onNavigate,
  onSelectOntology,
  onHealthUpdate,
}: OverviewProps) {
  const [loading, setLoading] = useState(false);
  const [syncedAt, setSyncedAt] = useState<string>(() => new Date().toLocaleTimeString("zh-CN", { hour12: false }));
  const [health, setHealth] = useState<Record<string, { ok: boolean; latencyMs: number }>>({});
  const [runtimes, setRuntimes] = useState<FunctionRuntimeRecord[]>([]);
  const [ontRows, setOntRows] = useState<OntologyMetaRow[]>([]);
  const [agentApprovals, setAgentApprovals] = useState<AgentApproval[]>([]);
  const [iamStats, setIamStats] = useState<{ users: number; orgs: number; tuples: number }>({ users: 0, orgs: 0, tuples: 0 });
  const [auditLogs, setAuditLogs] = useState<IamAuditItem[]>([]);

  const loadAll = useCallback(async () => {
    if (!session.token) return;
    setLoading(true);
    try {
      const [hRes, rtRes, apprRes, usersRes, deptsRes, fgaRes, auditRes] = await Promise.allSettled([
        probeServiceHealth(session),
        listFunctionRuntimes(session, true),
        listAgentApprovals(session, "PENDING"),
        iamRequest<{ users?: unknown[] }>(session, "/users"),
        iamRequest<{ groups?: unknown[] }>(session, "/groups"),
        iamRequest<{ tuples?: unknown[] }>(session, "/fga/tuples"),
        iamRequest<{ logs?: IamAuditItem[] }>(session, "/audit-logs?limit=6"),
      ]);

      const hMap = hRes.status === "fulfilled" ? hRes.value : {};
      setHealth(hMap);
      const entries = Object.values(hMap);
      if (entries.length > 0) {
        onHealthUpdate?.(entries.filter((x) => x.ok).length, entries.length);
      }

      const rtList = rtRes.status === "fulfilled" ? rtRes.value : [];
      setRuntimes(rtList);
      setAgentApprovals(apprRes.status === "fulfilled" ? apprRes.value : []);

      setIamStats({
        users: usersRes.status === "fulfilled" ? (usersRes.value.users ?? []).length : 0,
        orgs: deptsRes.status === "fulfilled" ? (deptsRes.value.groups ?? []).length : 0,
        tuples: fgaRes.status === "fulfilled" ? (fgaRes.value.tuples ?? []).length : 0,
      });

      if (auditRes.status === "fulfilled") {
        setAuditLogs((auditRes.value.logs ?? []).slice(0, 5));
      }

      const targetList = ontologies.length > 0 ? ontologies : compiled ? [{ apiName: compiled.apiName, displayName: compiled.displayName || compiled.apiName, activeVersion: compiled.version, createdAt: "" }] : [];
      const rows = await Promise.all(
        targetList.map(async (summary): Promise<OntologyMetaRow> => {
          const rt = rtList.find((r) => r.ontology === summary.apiName);
          if (compiled && compiled.apiName === summary.apiName) {
            return {
              summary,
              objectCount: Object.keys(compiled.objectTypes ?? {}).length,
              linkCount: Object.keys(compiled.linkTypes ?? {}).length,
              actionCount: Object.keys(compiled.actionTypes ?? {}).length,
              functionCount: Object.keys(compiled.functionTypes ?? {}).length,
              runtime: rt,
            };
          }
          try {
            const c = await getCompiledOntology({ ...session, ontology: summary.apiName });
            return {
              summary,
              objectCount: Object.keys(c.objectTypes ?? {}).length,
              linkCount: Object.keys(c.linkTypes ?? {}).length,
              actionCount: Object.keys(c.actionTypes ?? {}).length,
              functionCount: Object.keys(c.functionTypes ?? {}).length,
              runtime: rt,
            };
          } catch {
            return { summary, objectCount: 0, linkCount: 0, actionCount: 0, functionCount: 0, runtime: rt };
          }
        }),
      );
      setOntRows(rows);
      setSyncedAt(new Date().toLocaleTimeString("zh-CN", { hour12: false }));
    } finally {
      setLoading(false);
    }
  }, [session, ontologies, compiled, onHealthUpdate]);

  useEffect(() => {
    void loadAll();
  }, [loadAll]);

  const serviceList = Object.entries(health);
  const healthyCount = serviceList.filter(([, s]) => s.ok).length;
  const avgLatency =
    serviceList.length > 0
      ? (serviceList.reduce((acc, [, s]) => acc + s.latencyMs, 0) / serviceList.length).toFixed(1)
      : "—";

  const totalObjects = ontRows.reduce((s, r) => s + r.objectCount, 0);
  const totalLinks = ontRows.reduce((s, r) => s + r.linkCount, 0);
  const totalActions = ontRows.reduce((s, r) => s + r.actionCount, 0);
  const pendingScenarios = scenarios.filter((s) => s.status === "PENDING_APPROVAL");
  const totalPending = pendingScenarios.length + agentApprovals.length;

  return (
    <div className="flex-1 overflow-y-auto px-6 py-5 flex flex-col gap-4">
      {/* Page Header */}
      <div className="flex items-end justify-between gap-4 flex-wrap">
        <div>
          <h1 className="text-[18px] font-bold tracking-tight m-0">数字化本体平台总览</h1>
          <p className="text-[12.5px] mt-1 mb-0" style={{ color: "var(--text-muted)" }}>
            实时聚合多本体域数据资产、可插拔函数运行时、AIP 审批任务与 OpenFGA 统一安全态势 · 数据同步于{" "}
            <span className="font-mono-num">{syncedAt}</span>
          </p>
        </div>
        <div className="flex items-center gap-2">
          <Button icon={<RefreshCw size={13} className={loading ? "animate-spin" : ""} />} onClick={() => void loadAll()}>
            刷新态势
          </Button>
          <Button icon={<GitBranch size={13} />} onClick={() => onNavigate("ontology-manager")}>
            本体建模中心
          </Button>
          <Button variant="primary" icon={<Sparkles size={13} />} onClick={() => onNavigate("agent-studio")}>
            进入 AIP 智能体工作室
          </Button>
        </div>
      </div>

      {/* 4 Executive KPI Cards */}
      <div className="grid grid-cols-1 md:grid-cols-2 xl:grid-cols-4 gap-3.5">
        <KpiCard
          label="已发布本体域"
          value={ontRows.length || ontologies.length}
          badge={<Badge tone="blue" mono>{ontRows.length || ontologies.length} ACTIVE</Badge>}
          rightSlot={
            <svg width="70" height="24" viewBox="0 0 70 24">
              <polyline fill="none" stroke="var(--accent)" strokeWidth="1.8" points="2,20 16,17 30,15 44,12 58,8 68,5" />
            </svg>
          }
          meta={
            <>
              <span className="font-mono-num">{totalObjects}</span> 对象类型 ·{" "}
              <span className="font-mono-num">{totalLinks}</span> 关系 ·{" "}
              <span className="font-mono-num">{totalActions}</span> 动作契约
            </>
          }
        />

        <KpiCard
          label="可插拔函数运行时"
          value={runtimes.filter((r) => r.status === "ACTIVE").length}
          badge={
            <Badge tone="green" mono>
              {runtimes.length} REGISTERED
            </Badge>
          }
          rightSlot={
            <svg width="70" height="24" viewBox="0 0 70 24">
              <path d="M2,19 L16,15 L30,17 L44,11 L58,9 L68,5 L68,24 L2,24 Z" fill="var(--accent-soft)" />
              <polyline fill="none" stroke="var(--accent)" strokeWidth="1.8" points="2,19 16,15 30,17 44,11 58,9 68,5" />
            </svg>
          }
          meta={
            <>
              已接入 <span className="font-mono-num">{runtimes.reduce((n, r) => n + (r.discoveredFunctions?.length ?? r.manifest?.length ?? 0), 0)}</span> 个外部动作/查询函数
            </>
          }
        />

        <KpiCard
          label="待审 CoW 沙箱与 AI 审批"
          value={totalPending}
          valueColor={totalPending > 0 ? "var(--warning-text)" : "var(--text-primary)"}
          badge={<Badge tone={totalPending > 0 ? "amber" : "green"}>{totalPending > 0 ? "待人工审批" : "队列清空"}</Badge>}
          rightSlot={
            <Button size="xs" variant={totalPending > 0 ? "warning" : "default"} onClick={() => onNavigate("vertex")}>
              {totalPending > 0 ? "立即审阅 →" : "查看沙箱"}
            </Button>
          }
          meta={
            <>
              CoW 沙箱 <span className="font-mono-num">{pendingScenarios.length}</span> 项 · AIP 审批{" "}
              <span className="font-mono-num">{agentApprovals.length}</span> 项
            </>
          }
        />

        <KpiCard
          label="核心微服务与 OpenFGA"
          value={
            <>
              {healthyCount}
              <span className="text-[15px] font-medium" style={{ color: "var(--text-muted)" }}>
                {" "}
                / {serviceList.length || 6}
              </span>
            </>
          }
          badge={
            <Badge tone={healthyCount === (serviceList.length || 6) ? "green" : "amber"}>
              <span className={`pulse-dot ${healthyCount === (serviceList.length || 6) ? "" : "pulse-dot-amber"}`} style={{ width: 6, height: 6, boxShadow: "none" }} />
              {healthyCount === (serviceList.length || 6) ? "全部健康" : "需关注"}
            </Badge>
          }
          rightSlot={
            <span className="font-mono-num text-[12px] font-semibold" style={{ color: "var(--success-text)" }}>
              AVG {avgLatency}ms
            </span>
          }
          meta={
            <>
              IAM <span className="font-mono-num">{iamStats.users}</span> 用户 ·{" "}
              <span className="font-mono-num">{iamStats.orgs}</span> 部门 ·{" "}
              <span className="font-mono-num">{iamStats.tuples}</span> FGA 元组
            </>
          }
        />
      </div>

      {/* Main 2-Column Asymmetric Grid */}
      <div className="grid grid-cols-1 lg:grid-cols-[1.55fr_1fr] gap-4 items-start">
        <div className="flex flex-col gap-4 min-w-0">
          {/* Multi-Ontology Asset Matrix */}
          <Card className="overflow-hidden">
            <CardHeader
              title={
                <>
                  <Layers size={15} style={{ color: "var(--accent)" }} />
                  多本体域资产矩阵
                </>
              }
              action={
                <Button size="xs" onClick={() => onNavigate("ontology-manager")}>
                  进入建模中心
                </Button>
              }
            />
            {ontRows.length === 0 && loading ? (
              <CardBody className="py-10 text-center">
                <Spinner label="正在加载本体域资产..." />
              </CardBody>
            ) : (
              <div className="overflow-x-auto">
                <table className="console-table compact">
                  <thead>
                    <tr>
                      <th style={{ padding: "8px 12px" }}>本体域</th>
                      <th style={{ padding: "8px 10px" }}>版本</th>
                      <th style={{ padding: "8px 10px" }}>模型规模</th>
                      <th style={{ padding: "8px 10px" }}>绑定函数运行时</th>
                      <th style={{ padding: "8px 12px" }}>操作</th>
                    </tr>
                  </thead>
                  <tbody>
                    {ontRows.map((row) => {
                      const isCurrent = row.summary.apiName === session.ontology;
                      return (
                        <tr key={row.summary.apiName}>
                          <td style={{ padding: "9px 12px", minWidth: 168 }}>
                            <div className="flex items-center gap-1.5 flex-wrap">
                              <span className="font-semibold leading-snug">{row.summary.displayName || row.summary.apiName}</span>
                              {isCurrent && <Badge tone="blue" className="px-1.5 py-0 text-[10px]">当前</Badge>}
                            </div>
                            <div className="font-mono-num text-[11px]" style={{ color: "var(--text-muted)" }}>
                              {row.summary.apiName}
                            </div>
                          </td>
                          <td style={{ padding: "9px 10px" }}>
                            <Badge tone="blue" mono>
                              v{row.summary.activeVersion ?? "—"}
                            </Badge>
                          </td>
                          <td className="tabular-nums whitespace-nowrap text-[12px]" style={{ padding: "9px 10px" }}>
                            <span className="font-mono-num">{row.objectCount}</span> 对象 ·{" "}
                            <span className="font-mono-num">{row.linkCount}</span> 关系 ·{" "}
                            <span className="font-mono-num">{row.actionCount}</span> 动作
                          </td>
                          <td style={{ padding: "9px 10px" }}>
                            {row.runtime ? (
                              <Badge tone={row.runtime.healthStatus === "HEALTHY" || row.runtime.status === "ACTIVE" ? "green" : "amber"} mono>
                                {row.runtime.runtimeName} · {row.runtime.healthStatus || row.runtime.status}
                              </Badge>
                            ) : (
                              <Badge tone="neutral" mono>
                                无外部运行时
                              </Badge>
                            )}
                          </td>
                          <td style={{ padding: "9px 12px" }}>
                            <div className="flex items-center gap-1 whitespace-nowrap">
                              <Button size="xs" onClick={() => onSelectOntology(row.summary.apiName, "object-explorer")}>
                                探索
                              </Button>
                              <Button size="xs" onClick={() => onSelectOntology(row.summary.apiName, "ontology-manager")}>
                                契约
                              </Button>
                            </div>
                          </td>
                        </tr>
                      );
                    })}
                  </tbody>
                </table>
              </div>
            )}
          </Card>

          {/* 6 Core Services Strip */}
          <Card>
            <CardHeader
              title="实时核心服务拓扑与探活"
              action={
                <Button size="xs" onClick={() => onNavigate("platform-monitor")}>
                  查看详细监控 <ArrowRight size={11} />
                </Button>
              }
            />
            <CardBody>
              <div className="grid grid-cols-2 sm:grid-cols-3 xl:grid-cols-6 gap-2.5">
                {CORE_SERVICE_ORDER.map((label) => {
                  const [svcName, portPart] = label.split(" ");
                  const state = health[label];
                  return (
                    <div
                      key={label}
                      className="rounded-[8px] border px-3 py-2.5 flex flex-col gap-1"
                      style={{ background: "var(--bg-surface-muted)", borderColor: "var(--border-subtle)" }}
                    >
                      <div className="flex items-center justify-between gap-1">
                        <span className="font-mono-num font-bold text-[12px]">{svcName}</span>
                        <span className={`pulse-dot ${!state ? "pulse-dot-amber" : state.ok ? "" : "pulse-dot-red"}`} />
                      </div>
                      <div className="font-mono-num text-[11px]" style={{ color: "var(--text-muted)" }}>
                        {(portPart || "").replace(/[()]/g, "")}
                      </div>
                      <div
                        className="font-mono-num text-[11.5px] font-semibold"
                        style={{
                          color: !state ? "var(--text-muted)" : state.ok ? "var(--success-text)" : "var(--danger-text)",
                        }}
                      >
                        {!state ? "探活中…" : state.ok ? `${state.latencyMs} ms` : "离线"}
                      </div>
                    </div>
                  );
                })}
              </div>
            </CardBody>
          </Card>
        </div>

        {/* Right Column */}
        <div className="flex flex-col gap-4 min-w-0">
          {/* Pending CoW / Agent Approvals */}
          <Card>
            <CardHeader
              title="待审批沙箱与 AIP 提案"
              action={<Badge tone={totalPending > 0 ? "amber" : "green"} mono>{totalPending} PENDING</Badge>}
            />
            <CardBody className="flex flex-col gap-2.5">
              {pendingScenarios.length === 0 && agentApprovals.length === 0 ? (
                <div
                  className="rounded-[8px] border px-3.5 py-4 text-center text-[12.5px]"
                  style={{ background: "var(--bg-surface-muted)", borderColor: "var(--border-subtle)", color: "var(--text-muted)" }}
                >
                  当前本体域（<span className="font-mono-num">{session.ontology}</span>）无待审批 CoW 沙箱或 AIP 写操作。
                </div>
              ) : (
                <>
                  {pendingScenarios.slice(0, 2).map((scn) => (
                    <div
                      key={scn.scenarioId}
                      className="rounded-[8px] border px-3 py-2.5"
                      style={{ background: "var(--warning-soft)", borderColor: "var(--warning-border)" }}
                    >
                      <div className="flex items-center justify-between gap-2 mb-1">
                        <strong className="text-[12.5px] truncate">{scn.name}</strong>
                        <span className="font-mono-num text-[11px] shrink-0" style={{ color: "var(--warning-text)" }}>
                          {scn.scenarioId.slice(0, 14)}
                        </span>
                      </div>
                      <div className="text-[12px] mb-2" style={{ color: "var(--text-secondary)" }}>
                        提交人: <span className="font-mono-num">{scn.createdBy}</span> · 基线 v{scn.baseOntologyVersion}
                      </div>
                      <Button size="xs" variant="primary" onClick={() => onNavigate("vertex")}>
                        审阅变更 Diff
                      </Button>
                    </div>
                  ))}
                  {agentApprovals.slice(0, 2).map((ap) => (
                    <div
                      key={ap.approvalId}
                      className="rounded-[8px] border px-3 py-2.5"
                      style={{ background: "var(--bg-surface-muted)", borderColor: "var(--border-subtle)" }}
                    >
                      <div className="flex items-center justify-between gap-2 mb-1">
                        <strong className="text-[12.5px] truncate">{ap.title}</strong>
                        <Badge tone="ai" mono>AIP</Badge>
                      </div>
                      <div className="text-[12px] mb-2 truncate" style={{ color: "var(--text-muted)" }}>
                        {ap.summary}
                      </div>
                      <Button size="xs" onClick={() => onNavigate("agent-studio")}>
                        前往智能体审批
                      </Button>
                    </div>
                  ))}
                </>
              )}
            </CardBody>
          </Card>

          {/* Connected SSO Portals */}
          <Card>
            <CardHeader title="关联业务门户（SSO 单点互通）" />
            <CardBody className="grid grid-cols-2 gap-2">
              {PORTAL_LINKS.map((p) => (
                <a
                  key={p.name}
                  href={p.url}
                  target="_blank"
                  rel="noreferrer"
                  className="rounded-[8px] border px-3 py-2.5 no-underline transition-colors block"
                  style={
                    p.highlight
                      ? {
                          background: "var(--accent-soft)",
                          borderColor: "var(--accent-border)",
                          color: "var(--accent-text)",
                        }
                      : {
                          background: "var(--bg-surface-muted)",
                          borderColor: "var(--border-subtle)",
                          color: "var(--text-primary)",
                        }
                  }
                >
                  <div className="flex items-center justify-between gap-1 font-semibold text-[12.5px]">
                    <span className="truncate">{p.name}</span>
                    <ExternalLink size={12} className="shrink-0 opacity-70" />
                  </div>
                  <div className="font-mono-num text-[11px] mt-0.5 opacity-80">
                    {p.port} · {p.domain}
                  </div>
                </a>
              ))}
            </CardBody>
          </Card>

          {/* Recent IAM Security Audit Feed */}
          <Card>
            <CardHeader
              title={
                <>
                  <ShieldCheck size={14} style={{ color: "var(--accent)" }} />
                  最近安全与治理审计
                </>
              }
              action={
                <Button size="xs" onClick={() => onNavigate("iam-console")}>
                  全部日志
                </Button>
              }
            />
            <CardBody className="py-2.5 flex flex-col gap-2 text-[12px]">
              {auditLogs.length === 0 ? (
                <div className="py-3 text-center" style={{ color: "var(--text-muted)" }}>
                  暂无近期 IAM 审计事件
                </div>
              ) : (
                auditLogs.map((ev) => (
                  <div key={ev.id} className="flex items-center justify-between gap-2 py-1" style={{ borderBottom: "1px dashed var(--border-subtle)" }}>
                    <div className="truncate">
                      <strong className="font-mono-num">{ev.actorUsername || ev.actorId || "system"}</strong>{" "}
                      <span style={{ color: "var(--text-secondary)" }}>{ev.action}</span>
                      {(ev.targetType || ev.targetId) && (
                        <span className="font-mono-num ml-1" style={{ color: "var(--text-muted)" }}>
                          ({[ev.targetType, ev.targetId].filter(Boolean).join(":")})
                        </span>
                      )}
                    </div>
                    <span className="font-mono-num text-[11px] shrink-0" style={{ color: "var(--text-faint)" }}>
                      {ev.createdAt ? new Date(ev.createdAt).toLocaleTimeString("zh-CN", { hour12: false }).slice(0, 5) : ""}
                    </span>
                  </div>
                ))
              )}
            </CardBody>
          </Card>
        </div>
      </div>
    </div>
  );
}
