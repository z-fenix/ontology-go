import { Cpu, Database, History, RefreshCw } from "lucide-react";
import { useCallback, useEffect, useState } from "react";
import {
  CORE_SERVICE_ORDER,
  getOpsStatus,
  listActionRuns,
  listFunctionRuntimes,
  probeServiceHealth,
  type FunctionRuntimeRecord,
  type SessionConfig,
} from "../api";
import { Badge, Button, Callout, Card, CardBody, CardHeader, KpiCard, Spinner } from "../design-system";
import type { ActionRunRecord, CompiledOntology, OpsStatus } from "../types";

interface PlatformMonitorViewProps {
  ontology: CompiledOntology;
  session: SessionConfig;
  onHealthUpdate?: (healthy: number, total: number) => void;
}

const SERVICE_META: Record<string, { title: string; subtitle: string }> = {
  "OMS (:8080)": { title: "OMS 元数据服务", subtitle: "127.0.0.1:8080 · OIDC RS256" },
  "Action (:8081)": { title: "Action 执行引擎", subtitle: "127.0.0.1:8081 · Temporal + CoW" },
  "Query (:8082)": { title: "Query 检索与空间引擎", subtitle: "127.0.0.1:8082 · PostGIS + OpenFGA" },
  "GraphQL (:8084)": { title: "GraphQL 统一网关", subtitle: "127.0.0.1:8084 · Dynamic Schema" },
  "Agent (:8086)": { title: "AIP Agent 编排引擎", subtitle: "127.0.0.1:8086 · SSE + MCP" },
  "IAM (:8087)": { title: "IAM 统一身份中心", subtitle: "127.0.0.1:8087 · OIDC + OpenFGA" },
};

export function PlatformMonitorView({ ontology, session, onHealthUpdate }: PlatformMonitorViewProps) {
  const [ops, setOps] = useState<OpsStatus | null>(null);
  const [probes, setProbes] = useState<Record<string, { ok: boolean; latencyMs: number }>>({});
  const [runs, setRuns] = useState<ActionRunRecord[]>([]);
  const [runtimes, setRuntimes] = useState<FunctionRuntimeRecord[]>([]);
  const [loading, setLoading] = useState(false);
  const [err, setErr] = useState("");

  const refresh = useCallback(async () => {
    setLoading(true);
    setErr("");
    try {
      const [status, health, runList, rtList] = await Promise.all([
        getOpsStatus(session),
        probeServiceHealth(session),
        listActionRuns(session, 25).catch(() => [] as ActionRunRecord[]),
        listFunctionRuntimes(session, true).catch(() => [] as FunctionRuntimeRecord[]),
      ]);
      setOps(status);
      setProbes(health);
      setRuns(runList);
      setRuntimes(rtList);
      const vals = Object.values(health);
      if (vals.length > 0) {
        onHealthUpdate?.(vals.filter((v) => v.ok).length, vals.length);
      }
    } catch (e) {
      setErr((e as Error).message);
    } finally {
      setLoading(false);
    }
  }, [session, onHealthUpdate]);

  useEffect(() => {
    void refresh();
  }, [refresh]);

  const activeLeases = ops ? ops.automate.partitions.filter((p) => Boolean(p.leaseOwner)).length : 0;
  const fgaMaxLag = ops ? ops.fga.cursors.reduce((m, c) => Math.max(m, c.lag), 0) : 0;
  const openScn = ops ? (ops.scenarios["OPEN"] ?? 0) + (ops.scenarios["PENDING_APPROVAL"] ?? 0) : 0;

  return (
    <div className="flex-1 overflow-y-auto px-6 py-5 flex flex-col gap-4">
      {/* Header */}
      <div className="flex items-end justify-between gap-4 flex-wrap">
        <div>
          <h1 className="text-[18px] font-bold tracking-tight m-0">平台运行监控与可插拔运行时</h1>
          <p className="text-[12.5px] mt-1 mb-0" style={{ color: "var(--text-muted)" }}>
            实时探活 6 大核心服务、可插拔函数容器、Outbox/OpenFGA 同步流水线与 Action 写回审计 · 当前域{" "}
            <span className="font-mono-num">{ontology.apiName} v{ontology.version}</span>
          </p>
        </div>
        <div className="flex items-center gap-2">
          <Badge tone="green">
            <span className="pulse-dot" style={{ width: 6, height: 6, boxShadow: "none" }} />
            实时探活
          </Badge>
          <Button icon={<RefreshCw size={13} className={loading ? "animate-spin" : ""} />} loading={loading} onClick={() => void refresh()}>
            立即全量探活
          </Button>
        </div>
      </div>

      {err && <Callout tone="danger" title="遥测数据获取失败">{err}</Callout>}

      {/* 6 Core Services Matrix (Fixed Canonical Order) */}
      <div className="grid grid-cols-1 md:grid-cols-2 xl:grid-cols-3 gap-3.5">
        {CORE_SERVICE_ORDER.map((name) => {
          const info = probes[name];
          const meta = SERVICE_META[name] ?? { title: name, subtitle: "Core Microservice" };
          return (
            <Card key={name} className="p-3.5">
              <div className="flex items-center justify-between gap-2 mb-1.5">
                <div className="flex items-center gap-2">
                  <span className={`pulse-dot ${!info ? "pulse-dot-amber" : info.ok ? "" : "pulse-dot-red"}`} />
                  <strong className="text-[13.5px]">{meta.title}</strong>
                </div>
                <Badge tone={!info ? "neutral" : info.ok ? "green" : "red"} mono>
                  {!info ? "探活中" : info.ok ? "200 OK" : "离线"}
                </Badge>
              </div>
              <div className="font-mono-num text-[11.5px] mb-2.5" style={{ color: "var(--text-muted)" }}>
                {meta.subtitle}
              </div>
              <div className="flex items-center justify-between text-[12px]" style={{ color: "var(--text-secondary)" }}>
                <span>
                  响应延迟{" "}
                  <strong className="font-mono-num" style={{ color: "var(--text-primary)" }}>
                    {info ? `${info.latencyMs} ms` : "—"}
                  </strong>
                </span>
                <span
                  className="font-mono-num"
                  style={{ color: !info ? "var(--text-muted)" : info.ok ? "var(--success-text)" : "var(--danger-text)" }}
                >
                  {!info ? "CHECKING" : info.ok ? "HEALTHY" : "UNREACHABLE"}
                </span>
              </div>
            </Card>
          );
        })}
      </div>

      {loading && !ops ? (
        <div className="py-12 text-center"><Spinner label="正在加载异步流水线与运行时遥测..." /></div>
      ) : (
        ops && (
          <>
            {/* 4 Pipeline KPI Cards */}
            <div className="grid grid-cols-2 lg:grid-cols-4 gap-3.5">
              <KpiCard
                label="Outbox 事务事件流"
                value={ops.outbox.totalEvents}
                badge={<Badge tone="blue" mono>Head #{ops.outbox.headId}</Badge>}
                meta="强一致 Outbox 事件总线"
              />
              <KpiCard
                label="OpenFGA 派生元组"
                value={ops.fga.totalTuples}
                badge={<Badge tone={fgaMaxLag === 0 ? "green" : "amber"} mono>Lag {fgaMaxLag}</Badge>}
                meta="fga-sync 实时监听游标"
              />
              <KpiCard
                label="Automate 分区租约"
                value={`${activeLeases} / ${ops.automate.partitions.length}`}
                badge={<Badge tone="green" mono>ACTIVE</Badge>}
                meta={`失败执行: ${ops.automate.statusCounts["FAILED"] ?? 0}`}
              />
              <KpiCard
                label="CoW 沙箱统计"
                value={openScn}
                badge={<Badge tone="amber" mono>活跃</Badge>}
                meta={`OPEN ${ops.scenarios["OPEN"] ?? 0} · PENDING ${ops.scenarios["PENDING_APPROVAL"] ?? 0} · COMMITTED ${ops.scenarios["COMMITTED"] ?? 0}`}
              />
            </div>

            {/* Pluggable Function Runtime Registry */}
            <Card className="overflow-hidden">
              <CardHeader
                title={
                  <>
                    <Cpu size={14} style={{ color: "var(--accent)" }} />
                    可插拔函数运行时注册表 (Function Runtimes)
                  </>
                }
                action={<Badge tone="blue" mono>{runtimes.length} REGISTERED</Badge>}
              />
              {runtimes.length === 0 ? (
                <CardBody className="text-[12.5px]" style={{ color: "var(--text-muted)" }}>
                  尚未在 OMS 中注册外部可插拔函数运行时。
                </CardBody>
              ) : (
                <div className="overflow-x-auto">
                  <table className="console-table">
                    <thead>
                      <tr>
                        <th>运行时标识</th>
                        <th>所属本体域</th>
                        <th>接入端点</th>
                        <th>健康状态</th>
                        <th>超时 / 并发</th>
                        <th>已发现函数 (Manifest)</th>
                      </tr>
                    </thead>
                    <tbody>
                      {runtimes.map((rt) => {
                        const fns = rt.discoveredFunctions ?? rt.manifest ?? [];
                        return (
                          <tr key={`${rt.ontology}:${rt.runtimeName}`}>
                            <td className="font-mono-num font-bold">{rt.runtimeName}</td>
                            <td><Badge tone="blue" mono>{rt.ontology}</Badge></td>
                            <td className="font-mono-num text-[12px]" style={{ color: "var(--text-muted)" }}>{rt.baseUrl}</td>
                            <td>
                              <Badge tone={rt.status === "ACTIVE" ? "green" : "amber"} mono>
                                {rt.status}{rt.healthStatus ? ` · ${rt.healthStatus}` : ""}
                              </Badge>
                            </td>
                            <td className="font-mono-num text-[12px]">{rt.timeoutMs}ms / {rt.maxConcurrency || "∞"}</td>
                            <td className="font-mono-num text-[11.5px]" style={{ color: "var(--text-secondary)" }}>
                              <strong>{fns.length}</strong>:{" "}
                              {fns.slice(0, 4).map((f) => f.ref).join(", ")}
                              {fns.length > 4 ? "…" : ""}
                            </td>
                          </tr>
                        );
                      })}
                    </tbody>
                  </table>
                </div>
              )}
            </Card>

            {/* Indexer Watermarks + Recent Action Runs */}
            <div className="grid grid-cols-1 lg:grid-cols-2 gap-4">
              <Card className="overflow-hidden">
                <CardHeader
                  title={
                    <>
                      <Database size={14} style={{ color: "var(--accent)" }} />
                      数据源同步水位 (Indexer Watermarks · {ops.indexer.sources.length})
                    </>
                  }
                />
                {ops.indexer.sources.length === 0 ? (
                  <CardBody className="text-[12.5px]" style={{ color: "var(--text-muted)" }}>
                    暂无活跃 CDC / 批量数据源同步水位记录。
                  </CardBody>
                ) : (
                  <table className="console-table compact">
                    <thead><tr><th>数据源</th><th>Cursor PK</th><th>最近运行</th><th>状态</th></tr></thead>
                    <tbody>
                      {ops.indexer.sources.map((ix, i) => (
                        <tr key={i}>
                          <td className="font-mono-num">{ix.source}</td>
                          <td className="font-mono-num">{ix.cursorPk || "—"}</td>
                          <td className="font-mono-num text-[11.5px]">{ix.lastRunAt ? new Date(ix.lastRunAt).toLocaleString("zh-CN") : "—"}</td>
                          <td><Badge tone={ix.lastError ? "red" : "green"} mono>{ix.lastError ? "ERROR" : "OK"}</Badge></td>
                        </tr>
                      ))}
                    </tbody>
                  </table>
                )}
              </Card>

              <Card className="overflow-hidden">
                <CardHeader
                  title={
                    <>
                      <History size={14} style={{ color: "var(--accent)" }} />
                      近期动作执行与写回记录 ({runs.length})
                    </>
                  }
                />
                {runs.length === 0 ? (
                  <CardBody className="text-[12.5px]" style={{ color: "var(--text-muted)" }}>
                    当前本体域 <span className="font-mono-num">{ontology.apiName}</span> 暂无已提交的主干 Action 记录。
                  </CardBody>
                ) : (
                  <table className="console-table compact">
                    <thead><tr><th>动作契约</th><th>状态</th><th>执行人</th><th>时间</th></tr></thead>
                    <tbody>
                      {runs.slice(0, 12).map((r) => (
                        <tr key={r.actionRid}>
                          <td className="font-mono-num font-semibold">{r.actionType}</td>
                          <td><Badge tone={r.status === "COMMITTED" ? "green" : "amber"} mono>{r.status}</Badge></td>
                          <td className="font-mono-num">{r.actorId}</td>
                          <td className="font-mono-num text-[11.5px]">{new Date(r.createdAt).toLocaleTimeString("zh-CN")}</td>
                        </tr>
                      ))}
                    </tbody>
                  </table>
                )}
              </Card>
            </div>
          </>
        )
      )}
    </div>
  );
}
