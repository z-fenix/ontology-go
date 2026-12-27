import { ArrowRight, ExternalLink, GitBranch, Layers, RefreshCw, ShieldCheck, Sparkles } from "lucide-react";
import { useCallback, useEffect, useRef, useState } from "react";
import { useTranslation } from "react-i18next";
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
import { getCurrentLocale } from "../i18n";
import { resolveOntologyName } from "../i18n/ontology";
import { IAM_PUBLIC_URL } from "../oidc";
import type { CompiledOntology, I18nMap, OntologySummary, ScenarioMeta } from "../types";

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
  i18n?: I18nMap;
  objectCount: number;
  linkCount: number;
  actionCount: number;
  codeRuleCount: number;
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

export function PlatformOverviewView({
  session,
  ontologies,
  compiled,
  scenarios,
  onNavigate,
  onSelectOntology,
  onHealthUpdate,
}: OverviewProps) {
  const { t } = useTranslation();
  const locale = getCurrentLocale();
  const isEn = locale === "en-US";
  const [loading, setLoading] = useState(false);
  const [syncedAt, setSyncedAt] = useState<string>(() => new Date().toLocaleTimeString(locale, { hour12: false }));
  const [health, setHealth] = useState<Record<string, { ok: boolean; latencyMs: number }>>({});
  const [runtimes, setRuntimes] = useState<FunctionRuntimeRecord[]>([]);
  const [ontRows, setOntRows] = useState<OntologyMetaRow[]>([]);
  const [agentApprovals, setAgentApprovals] = useState<AgentApproval[]>([]);
  const [iamStats, setIamStats] = useState<{ users: number; orgs: number; tuples: number }>({ users: 0, orgs: 0, tuples: 0 });
  const [auditLogs, setAuditLogs] = useState<IamAuditItem[]>([]);
  const onHealthUpdateRef = useRef(onHealthUpdate);
  onHealthUpdateRef.current = onHealthUpdate;

  const portalLinks = [
    { name: isEn ? "Aviation MRO Cockpit" : "MRO 航材驾驶舱", port: ":5173", domain: "mro", url: "http://127.0.0.1:5173/" },
    { name: isEn ? "Supply Chain Control Tower" : "供应链控制塔", port: ":5175", domain: "supply_chain", url: "http://127.0.0.1:5175/" },
    { name: isEn ? "Enterprise Workbench" : "企业治理工作台", port: ":5176", domain: "enterprise_agent", url: "http://127.0.0.1:5176/" },
    { name: t("nav.accountCenter"), port: ":8087", domain: "OIDC SSO", url: `${IAM_PUBLIC_URL}/account?lang=${locale}`, highlight: true },
  ];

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
        onHealthUpdateRef.current?.(entries.filter((x) => x.ok).length, entries.length);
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

      const targetList =
        ontologies.length > 0
          ? ontologies
          : compiled
            ? [{ apiName: compiled.apiName, displayName: compiled.displayName || compiled.apiName, activeVersion: compiled.version, createdAt: "" }]
            : [];
      const rows = await Promise.all(
        targetList.map(async (summary): Promise<OntologyMetaRow> => {
          const rt = rtList.find((r) => r.ontology === summary.apiName);
          if (compiled && compiled.apiName === summary.apiName) {
            return {
              summary,
              i18n: compiled.i18n,
              objectCount: Object.values(compiled.objectTypes ?? {}).filter((o) => !o.virtual).length,
              linkCount: Object.values(compiled.linkTypes ?? {}).filter((l) => !l.virtual).length,
              actionCount: Object.keys(compiled.actionTypes ?? {}).length,
              codeRuleCount: Object.keys(compiled.codeRules ?? {}).length,
              functionCount: Object.keys(compiled.functionTypes ?? {}).length,
              runtime: rt,
            };
          }
          try {
            const c = await getCompiledOntology({
              ...session,
              ontology: summary.apiName,
              branch: summary.apiName === session.ontology ? session.branch : "main",
            });
            return {
              summary,
              i18n: c.i18n,
              objectCount: Object.values(c.objectTypes ?? {}).filter((o) => !o.virtual).length,
              linkCount: Object.values(c.linkTypes ?? {}).filter((l) => !l.virtual).length,
              actionCount: Object.keys(c.actionTypes ?? {}).length,
              codeRuleCount: Object.keys(c.codeRules ?? {}).length,
              functionCount: Object.keys(c.functionTypes ?? {}).length,
              runtime: rt,
            };
          } catch {
            return { summary, objectCount: 0, linkCount: 0, actionCount: 0, codeRuleCount: 0, functionCount: 0, runtime: rt };
          }
        }),
      );
      setOntRows(rows);
      setSyncedAt(new Date().toLocaleTimeString(locale, { hour12: false }));
    } finally {
      setLoading(false);
    }
  }, [session, ontologies, compiled, locale]);

  useEffect(() => {
    void loadAll();
  }, [loadAll]);

  const serviceList = Object.entries(health);
  const healthyCount = serviceList.filter(([, s]) => s.ok).length;
  const probed = serviceList.length > 0;
  const allHealthy = probed && healthyCount === serviceList.length;
  const avgLatency =
    serviceList.length > 0
      ? (serviceList.reduce((acc, [, s]) => acc + s.latencyMs, 0) / serviceList.length).toFixed(1)
      : "—";

  const totalObjects = ontRows.reduce((s, r) => s + r.objectCount, 0);
  const totalLinks = ontRows.reduce((s, r) => s + r.linkCount, 0);
  const totalCodeRules = ontRows.reduce((s, r) => s + r.codeRuleCount, 0);
  const pendingScenarios = scenarios.filter((s) => s.status === "PENDING_APPROVAL");
  const totalPending = pendingScenarios.length + agentApprovals.length;

  return (
    <div className="flex-1 overflow-y-auto px-6 py-5 flex flex-col gap-4">
      {/* Page Header */}
      <div className="flex items-end justify-between gap-4 flex-wrap">
        <div>
          <h1 className="text-[18px] font-bold tracking-tight m-0">{t("overview.heroTitle")}</h1>
          <p className="text-[12.5px] mt-1 mb-0" style={{ color: "var(--text-muted)" }}>
            {t("overview.heroDesc")} · {isEn ? "Synced at" : "同步于"}{" "}
            <span className="font-mono-num">{syncedAt}</span>
          </p>
        </div>
        <div className="flex items-center gap-2">
          <Button icon={<RefreshCw size={13} className={loading ? "animate-spin" : ""} />} onClick={() => void loadAll()}>
            {t("common.refresh")}
          </Button>
          <Button icon={<GitBranch size={13} />} onClick={() => onNavigate("ontology-manager")}>
            {t("nav.ontology")}
          </Button>
          <Button variant="primary" icon={<Sparkles size={13} />} onClick={() => onNavigate("agent-studio")}>
            {t("overview.openAgent")}
          </Button>
        </div>
      </div>

      {/* 4 Executive KPI Cards */}
      <div className="grid grid-cols-1 md:grid-cols-2 xl:grid-cols-4 gap-3.5">
        <KpiCard
          label={t("overview.kpiOntologies")}
          value={ontRows.length || ontologies.length}
          badge={
            <Badge tone="blue">
              {ontRows.length || ontologies.length} {isEn ? "Online" : "在线"}
            </Badge>
          }
          rightSlot={
            <svg width="70" height="24" viewBox="0 0 70 24">
              <polyline fill="none" stroke="var(--accent)" strokeWidth="1.8" points="2,20 16,17 30,15 44,12 58,8 68,5" />
            </svg>
          }
          meta={
            <>
              <span className="font-mono-num">{totalObjects}</span> {isEn ? "types" : "对象"} ·{" "}
              <span className="font-mono-num">{totalLinks}</span> {isEn ? "links" : "关系"} ·{" "}
              <span className="font-mono-num">{totalCodeRules}</span> {isEn ? "code rules" : "编码规则"}
            </>
          }
        />

        <KpiCard
          label={isEn ? "Pluggable Function Runtimes" : "可插拔函数运行时"}
          value={runtimes.filter((r) => r.status === "ACTIVE").length}
          badge={
            <Badge tone="green">
              {runtimes.length} {isEn ? "Registered" : "已注册"}
            </Badge>
          }
          rightSlot={
            <svg width="70" height="24" viewBox="0 0 70 24">
              <path d="M2,19 L16,15 L30,17 L44,11 L58,9 L68,5 L68,24 L2,24 Z" fill="var(--accent-soft)" />
              <polyline fill="none" stroke="var(--accent)" strokeWidth="1.8" points="2,19 16,15 30,17 44,11 58,9 68,5" />
            </svg>
          }
          meta={
            isEn ? (
              <>
                <span className="font-mono-num">
                  {runtimes.reduce((n, r) => n + (r.discoveredFunctions?.length ?? r.manifest?.length ?? 0), 0)}
                </span>{" "}
                external action & query functions
              </>
            ) : (
              <>
                已接入{" "}
                <span className="font-mono-num">
                  {runtimes.reduce((n, r) => n + (r.discoveredFunctions?.length ?? r.manifest?.length ?? 0), 0)}
                </span>{" "}
                个外部动作/查询函数
              </>
            )
          }
        />

        <KpiCard
          label={isEn ? "Pending Sandboxes & AI Approvals" : "待审 CoW 沙箱与 AI 审批"}
          value={totalPending}
          valueColor={totalPending > 0 ? "var(--warning-text)" : "var(--text-primary)"}
          badge={
            <Badge tone={totalPending > 0 ? "amber" : "green"}>
              {totalPending > 0 ? (isEn ? "Review Needed" : "待人工审批") : isEn ? "Queue Clear" : "队列清空"}
            </Badge>
          }
          rightSlot={
            <Button size="xs" variant={totalPending > 0 ? "warning" : "default"} onClick={() => onNavigate("vertex")}>
              {totalPending > 0 ? (isEn ? "Review →" : "立即审阅 →") : isEn ? "Sandboxes" : "查看沙箱"}
            </Button>
          }
          meta={
            isEn ? (
              <>
                Sandboxes <span className="font-mono-num">{pendingScenarios.length}</span> · AIP{" "}
                <span className="font-mono-num">{agentApprovals.length}</span>
              </>
            ) : (
              <>
                CoW 沙箱 <span className="font-mono-num">{pendingScenarios.length}</span> 项 · AIP 审批{" "}
                <span className="font-mono-num">{agentApprovals.length}</span> 项
              </>
            )
          }
        />

        <KpiCard
          label={t("overview.kpiHealthyServices")}
          value={
            <>
              {probed ? healthyCount : "—"}
              <span className="text-[15px] font-medium" style={{ color: "var(--text-muted)" }}>
                {" "}
                / {serviceList.length || CORE_SERVICE_ORDER.length}
              </span>
            </>
          }
          badge={
            <Badge tone={!probed ? "neutral" : allHealthy ? "green" : "amber"}>
              <span
                className={`pulse-dot ${allHealthy ? "" : "pulse-dot-amber"}`}
                style={{ width: 6, height: 6, boxShadow: "none" }}
              />
              {!probed
                ? t("overview.serviceChecking")
                : allHealthy
                  ? isEn
                    ? "All Healthy"
                    : "全部健康"
                  : isEn
                    ? "Attention"
                    : "需关注"}
            </Badge>
          }
          rightSlot={
            <span className="font-mono-num text-[12px] font-semibold" style={{ color: "var(--success-text)" }}>
              {isEn ? "Avg" : "均延"} {probed ? `${avgLatency}ms` : "—"}
            </span>
          }
          meta={
            isEn ? (
              <>
                IAM <span className="font-mono-num">{iamStats.users}</span> users ·{" "}
                <span className="font-mono-num">{iamStats.orgs}</span> groups ·{" "}
                <span className="font-mono-num">{iamStats.tuples}</span> FGA tuples
              </>
            ) : (
              <>
                IAM <span className="font-mono-num">{iamStats.users}</span> 用户 ·{" "}
                <span className="font-mono-num">{iamStats.orgs}</span> 部门 ·{" "}
                <span className="font-mono-num">{iamStats.tuples}</span> 权限元组
              </>
            )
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
                  {t("overview.sectionDomains")}
                </>
              }
              action={
                <Button size="xs" onClick={() => onNavigate("ontology-manager")}>
                  {t("nav.ontology")}
                </Button>
              }
            />
            {ontRows.length === 0 && loading ? (
              <CardBody className="py-10 text-center">
                <Spinner label={t("common.loading")} />
              </CardBody>
            ) : (
              <div className="overflow-x-auto">
                <table className="console-table compact">
                  <thead>
                    <tr>
                      <th style={{ padding: "8px 12px" }}>{isEn ? "Ontology Domain" : "本体域"}</th>
                      <th style={{ padding: "8px 10px" }}>{t("common.version")}</th>
                      <th style={{ padding: "8px 10px" }}>{isEn ? "Schema Footprint" : "模型与规则规模"}</th>
                      <th style={{ padding: "8px 10px" }}>{isEn ? "Function Runtime" : "绑定函数运行时"}</th>
                      <th style={{ padding: "8px 12px" }}>{t("common.actions")}</th>
                    </tr>
                  </thead>
                  <tbody>
                    {ontRows.map((row) => {
                      const isCurrent = row.summary.apiName === session.ontology;
                      const ontName = resolveOntologyName(row.summary.apiName, row.summary.displayName, row.i18n, locale);
                      return (
                        <tr key={row.summary.apiName}>
                          <td style={{ padding: "9px 12px", minWidth: 168 }}>
                            <div className="flex items-center gap-1.5 flex-wrap">
                              <span className="font-semibold leading-snug">{ontName}</span>
                              {isCurrent && (
                                <Badge tone="blue" className="px-1.5 py-0 text-[10px]">
                                  {isEn ? "Active" : "当前"}
                                </Badge>
                              )}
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
                            <span className="font-mono-num">{row.objectCount}</span> {isEn ? "types" : "对象"} ·{" "}
                            <span className="font-mono-num">{row.linkCount}</span> {isEn ? "links" : "关系"} ·{" "}
                            <span className="font-mono-num">{row.actionCount}</span> {isEn ? "actions" : "动作"} ·{" "}
                            <span className="font-mono-num">{row.codeRuleCount}</span> {isEn ? "rules" : "编号规则"}
                          </td>
                          <td style={{ padding: "9px 10px" }}>
                            {row.runtime ? (
                              <Badge
                                tone={row.runtime.healthStatus === "HEALTHY" || row.runtime.status === "ACTIVE" ? "green" : "amber"}
                              >
                                <span className="font-mono-num">{row.runtime.runtimeName}</span> ·{" "}
                                {row.runtime.healthStatus === "HEALTHY" || row.runtime.status === "ACTIVE"
                                  ? t("overview.serviceOnline")
                                  : t("overview.serviceDegraded")}
                              </Badge>
                            ) : (
                              <Badge tone="neutral">{isEn ? "Built-in Only" : "无外部运行时"}</Badge>
                            )}
                          </td>
                          <td style={{ padding: "9px 12px" }}>
                            <div className="flex items-center gap-1 whitespace-nowrap">
                              <Button size="xs" onClick={() => onSelectOntology(row.summary.apiName, "object-explorer")}>
                                {isEn ? "Explore" : "探索"}
                              </Button>
                              <Button size="xs" onClick={() => onSelectOntology(row.summary.apiName, "ontology-manager")}>
                                {isEn ? "Schema" : "建模"}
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

          {/* Core Services Health Strip (Strict canonical CORE_SERVICE_ORDER) */}
          <Card>
            <CardHeader
              title={t("overview.sectionServices")}
              action={
                <Button size="xs" onClick={() => onNavigate("platform-monitor")}>
                  {t("nav.monitor")} <ArrowRight size={11} />
                </Button>
              }
            />
            <CardBody>
              <div className="grid grid-cols-2 sm:grid-cols-3 lg:grid-cols-4 xl:grid-cols-7 gap-2.5">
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
                        {!state ? t("overview.serviceChecking") : state.ok ? `${state.latencyMs} ms` : t("overview.serviceDegraded")}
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
              title={isEn ? "Pending Sandboxes & AI Proposals" : "待审批沙箱与 AIP 提案"}
              action={
                <Badge tone={totalPending > 0 ? "amber" : "green"}>
                  {totalPending} {isEn ? "Pending" : "待处理"}
                </Badge>
              }
            />
            <CardBody className="flex flex-col gap-2.5">
              {pendingScenarios.length === 0 && agentApprovals.length === 0 ? (
                <div
                  className="rounded-[8px] border px-3.5 py-4 text-center text-[12.5px]"
                  style={{ background: "var(--bg-surface-muted)", borderColor: "var(--border-subtle)", color: "var(--text-muted)" }}
                >
                  {isEn ? (
                    <>
                      No pending CoW sandboxes or AI approvals in{" "}
                      <strong>{resolveOntologyName(session.ontology, compiled?.displayName, compiled?.i18n, locale)}</strong>.
                    </>
                  ) : (
                    <>
                      当前本体域（<strong>{resolveOntologyName(session.ontology, compiled?.displayName, compiled?.i18n, locale)}</strong>）暂无待审批沙箱或智能体写操作。
                    </>
                  )}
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
                        {isEn ? "Author:" : "提交人:"} <span className="font-mono-num">{scn.createdBy}</span> ·{" "}
                        {isEn ? "Base" : "基线"} v{scn.baseOntologyVersion}
                      </div>
                      <Button size="xs" variant="primary" onClick={() => onNavigate("vertex")}>
                        {isEn ? "Review Diff" : "审阅变更 Diff"}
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
                        {isEn ? "Open Approval" : "前往智能体审批"}
                      </Button>
                    </div>
                  ))}
                </>
              )}
            </CardBody>
          </Card>

          {/* Connected SSO Portals */}
          <Card>
            <CardHeader title={isEn ? "Connected SSO Applications" : "关联业务门户（SSO 单点互通）"} />
            <CardBody className="grid grid-cols-2 gap-2">
              {portalLinks.map((p) => (
                <a
                  key={p.url}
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
                  {isEn ? "Recent Security & Governance Audit" : "最近安全与治理审计"}
                </>
              }
              action={
                <Button size="xs" onClick={() => onNavigate("iam-console")}>
                  {isEn ? "All Logs" : "全部日志"}
                </Button>
              }
            />
            <CardBody className="py-2.5 flex flex-col gap-2 text-[12px]">
              {auditLogs.length === 0 ? (
                <div className="py-3 text-center" style={{ color: "var(--text-muted)" }}>
                  {isEn ? "No recent IAM audit events" : "暂无近期 IAM 审计事件"}
                </div>
              ) : (
                auditLogs.map((ev) => (
                  <div
                    key={ev.id}
                    className="flex items-center justify-between gap-2 py-1"
                    style={{ borderBottom: "1px dashed var(--border-subtle)" }}
                  >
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
                      {ev.createdAt ? new Date(ev.createdAt).toLocaleTimeString(locale, { hour12: false }).slice(0, 5) : ""}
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
