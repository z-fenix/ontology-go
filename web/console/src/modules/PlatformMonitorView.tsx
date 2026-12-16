import { Button, Callout, HTMLTable, Icon, Intent, Spinner, Tag } from "@blueprintjs/core";
import { useCallback, useEffect, useState } from "react";
import { getOpsStatus, listActionRuns, listFunctionRuntimes, probeServiceHealth, type FunctionRuntimeRecord, type SessionConfig } from "../api";
import type { ActionRunRecord, CompiledOntology, OpsStatus } from "../types";

interface PlatformMonitorViewProps {
  ontology: CompiledOntology;
  session: SessionConfig;
}

export function PlatformMonitorView({ ontology, session }: PlatformMonitorViewProps) {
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
        probeServiceHealth(),
        listActionRuns(session, 25).catch(() => [] as ActionRunRecord[]),
        listFunctionRuntimes(session, true).catch(() => [] as FunctionRuntimeRecord[]),
      ]);
      setOps(status);
      setProbes(health);
      setRuns(runList);
      setRuntimes(rtList);
    } catch (e) {
      setErr((e as Error).message);
    } finally {
      setLoading(false);
    }
  }, [session]);

  useEffect(() => {
    void refresh();
  }, [refresh]);

  const activeLeases = ops ? ops.automate.partitions.filter((p) => Boolean(p.leaseOwner)).length : 0;
  const fgaMaxLag = ops ? ops.fga.cursors.reduce((m, c) => Math.max(m, c.lag), 0) : 0;
  const openScn = ops ? (ops.scenarios["OPEN"] ?? 0) + (ops.scenarios["PENDING_APPROVAL"] ?? 0) : 0;

  return (
    <div className="pane-content">
      <div className="f-panel">
        <div className="f-panel-header">
          <div className="f-panel-title">
            <Icon icon="pulse" color="#2d72d2" /> Platform Runtime &amp; Data Pipeline Health
            <Tag minimal className="f-mono">
              {ontology.apiName} · v{ontology.version}
            </Tag>
          </div>
          <Button small icon="refresh" loading={loading} onClick={() => void refresh()}>
            Refresh Telemetry
          </Button>
        </div>

        {err && (
          <Callout intent={Intent.DANGER} style={{ marginBottom: 10 }}>
            {err}
          </Callout>
        )}

        <div className="f-kpi-grid" style={{ marginBottom: 0 }}>
          {Object.entries(probes).map(([name, info]) => (
            <div key={name} className="f-kpi-card">
              <div className="f-kpi-label">{name}</div>
              <div className="f-kpi-value" style={{ fontSize: 16 }}>
                <Tag intent={info.ok ? Intent.SUCCESS : Intent.DANGER}>{info.ok ? "HEALTHY" : "UNREACHABLE"}</Tag>
              </div>
              <div className="f-kpi-sub">RTT: {info.latencyMs} ms</div>
            </div>
          ))}
        </div>
      </div>

      {loading && !ops ? (
        <div style={{ padding: 40, textAlign: "center" }}>
          <Spinner size={28} />
        </div>
      ) : (
        ops && (
          <>
            <div className="f-kpi-grid">
              <div className="f-kpi-card">
                <div className="f-kpi-label">Outbox Stream</div>
                <div className="f-kpi-value">{ops.outbox.totalEvents}</div>
                <div className="f-kpi-sub">Head ID: #{ops.outbox.headId}</div>
              </div>
              <div className="f-kpi-card">
                <div className="f-kpi-label">OpenFGA Derived Tuples</div>
                <div className="f-kpi-value">{ops.fga.totalTuples}</div>
                <div className="f-kpi-sub">Max sync cursor lag: {fgaMaxLag}</div>
              </div>
              <div className="f-kpi-card">
                <div className="f-kpi-label">Automate Partitions</div>
                <div className="f-kpi-value">
                  {activeLeases} / {ops.automate.partitions.length}
                </div>
                <div className="f-kpi-sub">Failed runs: {ops.automate.statusCounts["FAILED"] ?? 0}</div>
              </div>
              <div className="f-kpi-card">
                <div className="f-kpi-label">CoW Scenarios</div>
                <div className="f-kpi-value">{openScn}</div>
                <div className="f-kpi-sub">
                  Open: {ops.scenarios["OPEN"] ?? 0} · Pending: {ops.scenarios["PENDING_APPROVAL"] ?? 0} · Committed:{" "}
                  {ops.scenarios["COMMITTED"] ?? 0}
                </div>
              </div>
            </div>

            <div style={{ display: "grid", gridTemplateColumns: "1fr 1fr", gap: 12 }}>
              <div className="f-panel">
                <div className="f-panel-header">
                  <div className="f-panel-title">
                    <Icon icon="flow-linear" /> Datasource Indexer Watermarks ({ops.indexer.sources.length})
                  </div>
                </div>
                {ops.indexer.sources.length === 0 ? (
                  <div className="f-muted">No active CDC/batch sync watermarks recorded yet.</div>
                ) : (
                  <div className="f-table-wrap">
                    <HTMLTable compact striped>
                      <thead>
                        <tr>
                          <th>Source</th>
                          <th>Cursor PK</th>
                          <th>Last Run</th>
                          <th>Status</th>
                        </tr>
                      </thead>
                      <tbody>
                        {ops.indexer.sources.map((ix, i) => (
                          <tr key={i}>
                            <td className="f-mono">{ix.source}</td>
                            <td className="f-mono">{ix.cursorPk || "—"}</td>
                            <td className="f-mono">{ix.lastRunAt ? new Date(ix.lastRunAt).toLocaleString() : "—"}</td>
                            <td>
                              {ix.lastError ? (
                                <Tag intent={Intent.DANGER}>ERROR</Tag>
                              ) : (
                                <Tag minimal intent={Intent.SUCCESS}>
                                  OK
                                </Tag>
                              )}
                            </td>
                          </tr>
                        ))}
                      </tbody>
                    </HTMLTable>
                  </div>
                )}
              </div>

              <div className="f-panel">
                <div className="f-panel-header">
                  <div className="f-panel-title">
                    <Icon icon="history" /> Recent Action Runs &amp; Writebacks ({runs.length})
                  </div>
                </div>
                {runs.length === 0 ? (
                  <div className="f-muted">
                    No committed baseline Action runs recorded yet for <code>{ontology.apiName}</code>.
                  </div>
                ) : (
                  <div className="f-table-wrap">
                    <HTMLTable compact striped>
                      <thead>
                        <tr>
                          <th>Action Type</th>
                          <th>Status</th>
                          <th>Actor</th>
                          <th>Time</th>
                        </tr>
                      </thead>
                      <tbody>
                        {runs.slice(0, 12).map((r) => (
                          <tr key={r.actionRid}>
                            <td className="f-mono" style={{ fontWeight: 600 }}>
                              {r.actionType}
                            </td>
                            <td>
                              <Tag minimal intent={r.status === "COMMITTED" ? Intent.SUCCESS : Intent.WARNING}>
                                {r.status}
                              </Tag>
                            </td>
                            <td className="f-mono">{r.actorId}</td>
                            <td className="f-mono">{new Date(r.createdAt).toLocaleTimeString()}</td>
                          </tr>
                        ))}
                      </tbody>
                    </HTMLTable>
                  </div>
                )}
              </div>
            </div>
            <div className="f-panel" style={{ marginTop: 12 }}>
              <div className="f-panel-header">
                <div className="f-panel-title">
                  <Icon icon="code-block" color="#2d72d2" /> Pluggable Function Runtime Registry ({runtimes.length})
                </div>
                <Tag minimal intent={Intent.PRIMARY}>OMS Dynamic Routing · Zero Core Domain Coupling</Tag>
              </div>
              {runtimes.length === 0 ? (
                <div className="f-muted">No dynamic function runtimes registered in OMS yet (use <code>ontoctl runtime register</code>).</div>
              ) : (
                <div className="f-table-wrap">
                  <HTMLTable compact striped style={{ width: "100%" }}>
                    <thead>
                      <tr>
                        <th>Ontology</th>
                        <th>Runtime Name</th>
                        <th>Endpoint URL</th>
                        <th>Status</th>
                        <th>Timeout / Max Conc.</th>
                        <th>Registered Functions (Manifest)</th>
                      </tr>
                    </thead>
                    <tbody>
                      {runtimes.map((rt) => {
                        const fns = rt.discoveredFunctions ?? rt.manifest ?? [];
                        return (
                          <tr key={`${rt.ontology}:${rt.runtimeName}`}>
                            <td className="f-mono">{rt.ontology}</td>
                            <td className="f-mono" style={{ fontWeight: 700 }}>{rt.runtimeName}</td>
                            <td className="f-mono">{rt.baseUrl}</td>
                            <td>
                              <Tag minimal intent={rt.status === "ACTIVE" ? Intent.SUCCESS : Intent.WARNING}>
                                {rt.status}{rt.healthStatus ? ` · ${rt.healthStatus}` : ""}
                              </Tag>
                            </td>
                            <td className="f-mono">{rt.timeoutMs}ms / {rt.maxConcurrency || "∞"}</td>
                            <td>
                              {fns.length} fn(s):{" "}
                              <span className="f-mono f-muted" style={{ fontSize: 11 }}>
                                {fns.slice(0, 4).map((f) => f.ref).join(", ")}
                                {fns.length > 4 ? "…" : ""}
                              </span>
                            </td>
                          </tr>
                        );
                      })}
                    </tbody>
                  </HTMLTable>
                </div>
              )}
            </div>
          </>
        )
      )}
    </div>
  );
}
