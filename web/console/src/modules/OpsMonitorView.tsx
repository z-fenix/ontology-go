import { useCallback, useEffect, useState } from "react";
import { getOpsStatus, listActionRuns, probeServiceHealth, type SessionConfig } from "../api";
import type { ActionRunRecord, OpsStatus } from "../types";

interface Props {
  session: SessionConfig;
}

export function OpsMonitorView({ session }: Props) {
  const [ops, setOps] = useState<OpsStatus | null>(null);
  const [probes, setProbes] = useState<Record<string, { ok: boolean; latencyMs: number }>>({});
  const [runs, setRuns] = useState<ActionRunRecord[]>([]);
  const [autoRefresh, setAutoRefresh] = useState<boolean>(true);
  const [err, setErr] = useState<string>("");

  const refresh = useCallback(async () => {
    setErr("");
    try {
      const [opsRes, probeRes] = await Promise.all([getOpsStatus(session), probeServiceHealth()]);
      setOps(opsRes);
      setProbes(probeRes);
      listActionRuns(session, 15)
        .then(setRuns)
        .catch(() => undefined);
    } catch (e) {
      setErr((e as Error).message);
    }
  }, [session]);

  useEffect(() => {
    void refresh();
  }, [refresh]);

  useEffect(() => {
    if (!autoRefresh) return;
    const t = window.setInterval(() => void refresh(), 10000);
    return () => window.clearInterval(t);
  }, [autoRefresh, refresh]);

  return (
    <div className="module-layout">
      <div className="subbar">
        <div className="inline-controls">
          <strong>运行时基础设施健康监控</strong>
          {ops && <span className="muted">更新于 {new Date(ops.generatedAt).toLocaleTimeString()}</span>}
        </div>
        <div className="inline-controls">
          <label className="checkbox-inline">
            <input type="checkbox" checked={autoRefresh} onChange={(e) => setAutoRefresh(e.target.checked)} />
            每 10 秒自动刷新
          </label>
          <button className="btn-secondary" onClick={() => void refresh()}>立即刷新</button>
        </div>
      </div>

      {err && <div className="alert-error">{err}</div>}

      {/* Top KPI Cards */}
      <div className="kpi-grid">
        {Object.entries(probes).map(([svc, p]) => (
          <div key={svc} className="kpi-card">
            <div className="kpi-title">{svc}</div>
            <div className="kpi-value">
              <span className={`badge ${p.ok ? "badge-teal" : "sens-restricted"}`}>
                {p.ok ? "HEALTHY" : "UNREACHABLE"}
              </span>{" "}
              <span className="muted">{p.latencyMs} ms</span>
            </div>
          </div>
        ))}
        {ops && (
          <>
            <div className="kpi-card">
              <div className="kpi-title">统一变更总线 (edits.outbox)</div>
              <div className="kpi-value">Head #{ops.outbox.headId}</div>
              <div className="muted">累计 {ops.outbox.totalEvents.toLocaleString()} 条事件</div>
            </div>
            <div className="kpi-card">
              <div className="kpi-title">OpenFGA 派生关系元组</div>
              <div className="kpi-value">{ops.fga.totalTuples.toLocaleString()}</div>
              <div className="muted">
                最大同步延迟: {Math.max(0, ...ops.fga.cursors.map((c) => c.lag))} 事件
              </div>
            </div>
          </>
        )}
      </div>

      {ops && (
        <div className="split-pane">
          {/* Left column: Indexer + OpenFGA */}
          <div className="panel">
            <h3>1. Indexer 多源数据漏斗与检索同步</h3>
            <table className="data-table compact">
              <thead>
                <tr><th>同步源</th><th>游标水位</th><th>最近运行</th><th>状态 / 错误</th></tr>
              </thead>
              <tbody>
                {ops.indexer.sources.map((s) => (
                  <tr key={s.source}>
                    <td><code>{s.source}</code></td>
                    <td className="mono">{s.cursorTs ? new Date(s.cursorTs).toLocaleTimeString() : s.cursorPk || "-"}</td>
                    <td>{s.lastRunAt ? new Date(s.lastRunAt).toLocaleTimeString() : "-"}</td>
                    <td>
                      {s.lastError ? (
                        <span className="badge sens-restricted" title={s.lastError}>ERROR</span>
                      ) : (
                        <span className="badge badge-teal">SYNCED</span>
                      )}
                    </td>
                  </tr>
                ))}
                {ops.indexer.sources.length === 0 && (
                  <tr><td colSpan={4} className="empty-cell">尚无轮询数据源同步游标</td></tr>
                )}
              </tbody>
            </table>

            {ops.indexer.kafkaOffsets.length > 0 && (
              <>
                <h4>Kafka / Debezium CDC 分区位点</h4>
                <table className="data-table compact">
                  <thead>
                    <tr><th>连接器</th><th>Topic [Partition]</th><th>Next Offset</th><th>更新时间</th></tr>
                  </thead>
                  <tbody>
                    {ops.indexer.kafkaOffsets.map((k) => (
                      <tr key={`${k.connector}:${k.topic}:${k.partition}`}>
                        <td><code>{k.connector}</code></td>
                        <td className="mono">{k.topic} [{k.partition}]</td>
                        <td className="mono">{k.nextOffset}</td>
                        <td>{new Date(k.updatedAt).toLocaleTimeString()}</td>
                      </tr>
                    ))}
                  </tbody>
                </table>
              </>
            )}

            {ops.indexer.search.length > 0 && (
              <>
                <h4>OpenSearch 混合检索索引状态</h4>
                <table className="data-table compact">
                  <thead>
                    <tr><th>对象类型</th><th>Mapping Hash</th><th>最近同步</th><th>状态</th></tr>
                  </thead>
                  <tbody>
                    {ops.indexer.search.map((s) => (
                      <tr key={s.objectType}>
                        <td><code>{s.objectType}</code></td>
                        <td className="mono">{s.mappingHash?.slice(0, 12) || "-"}</td>
                        <td>{s.lastRunAt ? new Date(s.lastRunAt).toLocaleTimeString() : "-"}</td>
                        <td>
                          {s.lastError ? <span className="badge sens-restricted">{s.lastError}</span> : <span className="badge badge-teal">OK</span>}
                        </td>
                      </tr>
                    ))}
                  </tbody>
                </table>
              </>
            )}

            <h3>2. OpenFGA 关系鉴权同步 (fga-sync)</h3>
            <table className="data-table compact">
              <thead>
                <tr><th>消费游标</th><th>已消费 Outbox ID</th><th>Lag</th><th>更新时间</th></tr>
              </thead>
              <tbody>
                {ops.fga.cursors.map((c) => (
                  <tr key={c.name}>
                    <td><code>{c.name}</code></td>
                    <td className="mono">#{c.lastId}</td>
                    <td>
                      <span className={`badge ${c.lag > 50 ? "sens-confidential" : "badge-teal"}`}>
                        {c.lag}
                      </span>
                    </td>
                    <td>{new Date(c.updatedAt).toLocaleTimeString()}</td>
                  </tr>
                ))}
                {ops.fga.cursors.length === 0 && (
                  <tr><td colSpan={4} className="empty-cell">fga-sync 尚未初始化游标</td></tr>
                )}
              </tbody>
            </table>
          </div>

          {/* Right column: Automate + Temporal Writebacks */}
          <div className="panel">
            <h3>3. Automate 分片租约与防环执行面板</h3>
            <div className="summary-strip">
              {Object.entries(ops.automate.statusCounts).map(([st, cnt]) => (
                <span key={st}>{st}: <strong>{cnt}</strong></span>
              ))}
              <span>活跃分区游标: <strong>{ops.automate.partitions.length}</strong></span>
            </div>

            {ops.automate.partitions.length > 0 && (
              <div className="partition-grid">
                {ops.automate.partitions.map((p) => (
                  <div key={p.partitionId} className="partition-chip" title={`owner: ${p.leaseOwner || "idle"}`}>
                    <strong>P{p.partitionId}</strong> #{p.lastOutboxId} (lag {p.lag})
                  </div>
                ))}
              </div>
            )}

            <table className="data-table compact">
              <thead>
                <tr><th>规则</th><th>触发源</th><th>状态</th><th>耗时/时间</th><th>错误 / 熔断</th></tr>
              </thead>
              <tbody>
                {ops.automate.recentRuns.slice(0, 8).map((r) => (
                  <tr key={r.id}>
                    <td><code>{r.automation}</code></td>
                    <td>{r.trigger}</td>
                    <td><span className={`badge status-${r.status.toLowerCase()}`}>{r.status}</span></td>
                    <td>{new Date(r.ranAt).toLocaleTimeString()}</td>
                    <td className="mono">{r.error || "-"}</td>
                  </tr>
                ))}
                {ops.automate.recentRuns.length === 0 && (
                  <tr><td colSpan={5} className="empty-cell">暂无自动化触发记录</td></tr>
                )}
              </tbody>
            </table>

            <h3>4. Action 事务与 Temporal 外部写回健康</h3>
            <div className="summary-strip">
              {Object.entries(ops.writebacks.actionStatusCounts).map(([st, cnt]) => (
                <span key={st}>{st}: <strong>{cnt}</strong></span>
              ))}
              {Object.entries(ops.writebacks.sideEffectCounts).map(([k, cnt]) => (
                <span key={k} className="mono">{k}={cnt}</span>
              ))}
            </div>

            {ops.writebacks.recentAttention.length > 0 && (
              <>
                <h4>在途写回 / 失败 / 逆向补偿关注队列</h4>
                <table className="data-table compact">
                  <thead>
                    <tr><th>Action RID</th><th>动作</th><th>状态</th><th>Workflow ID</th></tr>
                  </thead>
                  <tbody>
                    {ops.writebacks.recentAttention.map((a) => (
                      <tr key={a.actionRid}>
                        <td className="mono">{a.actionRid.slice(0, 20)}…</td>
                        <td><code>{a.actionType}</code></td>
                        <td><span className="badge sens-confidential">{a.status}</span></td>
                        <td className="mono">{a.workflowId || "-"}</td>
                      </tr>
                    ))}
                  </tbody>
                </table>
              </>
            )}

            {runs.length > 0 && (
              <>
                <h4>最近 Action 执行流水</h4>
                <table className="data-table compact">
                  <thead>
                    <tr><th>RID</th><th>动作</th><th>发起人</th><th>状态</th><th>时间</th></tr>
                  </thead>
                  <tbody>
                    {runs.slice(0, 8).map((r) => (
                      <tr key={r.actionRid}>
                        <td className="mono">{r.actionRid.slice(0, 18)}…</td>
                        <td><code>{r.actionType}</code></td>
                        <td>{r.actorId} ({r.actorKind})</td>
                        <td><span className={`badge status-${r.status.toLowerCase()}`}>{r.status}</span></td>
                        <td>{new Date(r.createdAt).toLocaleTimeString()}</td>
                      </tr>
                    ))}
                  </tbody>
                </table>
              </>
            )}
          </div>
        </div>
      )}
    </div>
  );
}
