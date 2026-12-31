import { Cpu, Database, History, RefreshCw, RotateCcw, ShieldAlert } from "lucide-react";
import { useCallback, useEffect, useState } from "react";
import { useTranslation } from "react-i18next";
import {
  CORE_SERVICE_ORDER,
  getOpsStatus,
  listActionRuns,
  listFunctionRuntimes,
  probeServiceHealth,
  type FunctionRuntimeRecord,
  type SessionConfig,
} from "../api";
import { Badge, Button, Callout, Card, CardBody, CardHeader, KpiCard, SegmentedControl, Spinner } from "../design-system";
import { ActionUndoModal } from "../components/ActionUndoModal";
import { FinOpsAttributionPanel } from "../components/FinOpsAttributionPanel";
import { FinOpsBudgetsPanel } from "../components/FinOpsBudgetsPanel";
import { AutomateOpsPanel, PipelineWritebackOpsPanel } from "../components/PipelineAndAutomateOpsPanel";
import { QuarantineTriageDrawer } from "../components/QuarantineTriageDrawer";
import { getCurrentLocale } from "../i18n";
import { resolveEnumLabel, resolveLabel, resolveOntologyName, translateApiError } from "../i18n/ontology";
import type { ActionRunRecord, CompiledOntology, OpsStatus } from "../types";

interface PlatformMonitorViewProps {
  ontology: CompiledOntology;
  session: SessionConfig;
  onHealthUpdate?: (healthy: number, total: number) => void;
}

const SERVICE_META: Record<string, { titleKey: string; subtitle: string }> = {
  "OMS (:8080)": { titleKey: "monitor.svc_oms", subtitle: "127.0.0.1:8080 · OIDC RS256 · /metrics" },
  "Action (:8081)": { titleKey: "monitor.svc_action", subtitle: "127.0.0.1:8081 · Temporal + CoW · /metrics" },
  "Query (:8082)": { titleKey: "monitor.svc_query", subtitle: "127.0.0.1:8082 · PostGIS + OpenFGA · /metrics" },
  "GraphQL (:8084)": { titleKey: "monitor.svc_graphql", subtitle: "127.0.0.1:8084 · Dynamic Schema · /metrics" },
  "Workbench (:8085)": { titleKey: "monitor.svc_workbench", subtitle: "127.0.0.1:8085 · Excel + Assistant · /metrics" },
  "Agent (:8086)": { titleKey: "monitor.svc_agent", subtitle: "127.0.0.1:8086 · SSE + MCP · /metrics" },
  "IAM (:8087)": { titleKey: "monitor.svc_iam", subtitle: "127.0.0.1:8087 · OIDC + OpenFGA · /metrics" },
};

export function PlatformMonitorView({ ontology, session, onHealthUpdate }: PlatformMonitorViewProps) {
  const { t } = useTranslation();
  const locale = getCurrentLocale();
  const ontDisplayName = resolveOntologyName(ontology.apiName, ontology.displayName, ontology.i18n, locale);

  const [ops, setOps] = useState<OpsStatus | null>(null);
  const [probes, setProbes] = useState<Record<string, { ok: boolean; latencyMs: number }>>({});
  const [runs, setRuns] = useState<ActionRunRecord[]>([]);
  const [runtimes, setRuntimes] = useState<FunctionRuntimeRecord[]>([]);
  const [loading, setLoading] = useState(false);
  const [err, setErr] = useState("");
  const [tab, setTab] = useState<"telemetry" | "pipelines" | "automations" | "finops">("telemetry");
  const [undoTarget, setUndoTarget] = useState<ActionRunRecord | null>(null);
  const [quarantineOpen, setQuarantineOpen] = useState(false);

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
      setErr(translateApiError(e, t));
    } finally {
      setLoading(false);
    }
  }, [session, onHealthUpdate, t]);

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
          <h1 className="text-[18px] font-bold tracking-tight m-0">{t("monitor.title")}</h1>
          <p className="text-[12.5px] mt-1 mb-0" style={{ color: "var(--text-muted)" }}>
            {t("monitor.subtitle")}{" "}
            <strong style={{ color: "var(--text-secondary)" }}>{ontDisplayName}</strong>{" "}
            <span className="font-mono-num">v{ontology.version}</span>
          </p>
        </div>
        <div className="flex items-center gap-2">
          <Badge tone="green">
            <span className="pulse-dot" style={{ width: 6, height: 6, boxShadow: "none" }} />
            {t("monitor.badgeLiveProbe")}
          </Badge>
          <Button
            icon={<ShieldAlert size={13} />}
            onClick={() => setQuarantineOpen(true)}
            data-testid="open-quarantine-triage-btn"
          >
            {t("monitor.btnQuarantineTriage")}
          </Button>
          <Button icon={<RefreshCw size={13} className={loading ? "animate-spin" : ""} />} loading={loading} onClick={() => void refresh()}>
            {t("monitor.btnRefreshAll")}
          </Button>
        </div>
      </div>

      {err && <Callout tone="danger" title={t("monitor.errTitle")}>{err}</Callout>}

      <div>
        <SegmentedControl
          value={tab}
          onChange={setTab}
          options={[
            { value: "telemetry", label: t("monitor.tabTelemetry") },
            { value: "pipelines", label: t("monitor.tabPipelines") },
            { value: "automations", label: t("monitor.tabAutomations") },
            { value: "finops", label: t("finops.tabTitle") },
          ]}
        />
      </div>

      {tab === "pipelines" && <PipelineWritebackOpsPanel session={session} />}
      {tab === "automations" && <AutomateOpsPanel session={session} actionTypes={Object.keys(ontology.actionTypes ?? {}).sort()} />}
      {tab === "finops" && (
        <div className="flex flex-col gap-4">
          <FinOpsAttributionPanel session={session} />
          <FinOpsBudgetsPanel session={session} />
        </div>
      )}

      {tab === "telemetry" && (
        <>
      {/* 6 Core Services Matrix (Fixed Canonical Order) */}
      <div className="grid grid-cols-1 md:grid-cols-2 xl:grid-cols-3 gap-3.5">
        {CORE_SERVICE_ORDER.map((name) => {
          const info = probes[name];
          const meta = SERVICE_META[name];
          const title = meta ? t(meta.titleKey) : name;
          const subtitle = meta ? meta.subtitle : "Core Microservice";
          return (
            <Card key={name} className="p-3.5">
              <div className="flex items-center justify-between gap-2 mb-1.5">
                <div className="flex items-center gap-2">
                  <span className={`pulse-dot ${!info ? "pulse-dot-amber" : info.ok ? "" : "pulse-dot-red"}`} />
                  <strong className="text-[13.5px]">{title}</strong>
                </div>
                <Badge tone={!info ? "neutral" : info.ok ? "green" : "red"} mono>
                  {!info ? t("monitor.serviceChecking") : info.ok ? t("monitor.serviceOnline") : t("monitor.serviceOffline")}
                </Badge>
              </div>
              <div className="font-mono-num text-[11.5px] mb-2.5" style={{ color: "var(--text-muted)" }}>
                {subtitle}
              </div>
              <div className="flex items-center justify-between text-[12px]" style={{ color: "var(--text-secondary)" }}>
                <span>
                  {t("monitor.latencyLabel")}{" "}
                  <strong className="font-mono-num" style={{ color: "var(--text-primary)" }}>
                    {info ? `${info.latencyMs} ms` : "—"}
                  </strong>
                </span>
                <span
                  className="font-mono-num"
                  style={{ color: !info ? "var(--text-muted)" : info.ok ? "var(--success-text)" : "var(--danger-text)" }}
                >
                  {!info ? t("monitor.stateChecking") : info.ok ? t("monitor.stateHealthy") : t("monitor.stateUnreachable")}
                </span>
              </div>
            </Card>
          );
        })}
      </div>

      {loading && !ops ? (
        <div className="py-12 text-center"><Spinner label={t("monitor.loadingTelemetry")} /></div>
      ) : (
        ops && (
          <>
            {/* 4 Pipeline KPI Cards */}
            <div className="grid grid-cols-2 lg:grid-cols-4 gap-3.5">
              <KpiCard
                label={t("monitor.kpiOutbox")}
                value={ops.outbox.totalEvents}
                badge={<Badge tone="blue" mono>Head #{ops.outbox.headId}</Badge>}
                meta={t("monitor.kpiOutboxMeta")}
              />
              <KpiCard
                label={t("monitor.kpiFgaTuples")}
                value={ops.fga.totalTuples}
                badge={<Badge tone={fgaMaxLag === 0 ? "green" : "amber"} mono>Lag {fgaMaxLag}</Badge>}
                meta={t("monitor.kpiFgaMeta")}
              />
              <KpiCard
                label={t("monitor.kpiAutomate")}
                value={`${activeLeases} / ${ops.automate.partitions.length}`}
                badge={
                  (ops.automate.deadLetterCounts?.["RETRYING"] ?? 0) > 0 ? (
                    <Badge tone="amber">
                      {t("automateOps.dlqRetryingBadge", { count: ops.automate.deadLetterCounts?.["RETRYING"] ?? 0 })}
                    </Badge>
                  ) : (
                    <Badge tone="green">{t("common.enabled")}</Badge>
                  )
                }
                meta={t("monitor.kpiAutomateMeta", {
                  failed: ops.automate.statusCounts["FAILED"] ?? 0,
                  retrying: ops.automate.deadLetterCounts?.["RETRYING"] ?? 0,
                  pending: ops.automate.deadLetterCounts?.["PENDING"] ?? 0,
                })}
              />
              <KpiCard
                label={t("monitor.kpiScenarios")}
                value={openScn}
                badge={<Badge tone="amber">{t("monitor.kpiScenariosBadge")}</Badge>}
                meta={t("monitor.kpiScenariosMeta", {
                  open: ops.scenarios["OPEN"] ?? 0,
                  pending: ops.scenarios["PENDING_APPROVAL"] ?? 0,
                  committed: ops.scenarios["COMMITTED"] ?? 0,
                })}
              />
            </div>

            {/* Pluggable Function Runtime Registry */}
            <Card className="overflow-hidden">
              <CardHeader
                title={
                  <>
                    <Cpu size={14} style={{ color: "var(--accent)" }} />
                    {t("monitor.sectionRuntimes")}
                  </>
                }
                action={<Badge tone="blue">{t("monitor.runtimesRegistered", { count: runtimes.length })}</Badge>}
              />
              {runtimes.length === 0 ? (
                <CardBody className="text-[12.5px]" style={{ color: "var(--text-muted)" }}>
                  {t("monitor.noRuntimes")}
                </CardBody>
              ) : (
                <div className="overflow-x-auto">
                  <table className="console-table">
                    <thead>
                      <tr>
                        <th>{t("monitor.colRuntime")}</th>
                        <th>{t("monitor.colDomain")}</th>
                        <th>{t("monitor.colEndpoint")}</th>
                        <th>{t("monitor.colHealth")}</th>
                        <th>{t("monitor.colTimeoutConc")}</th>
                        <th>{t("monitor.colFunctions")}</th>
                      </tr>
                    </thead>
                    <tbody>
                      {runtimes.map((rt) => {
                        const fns = rt.discoveredFunctions ?? rt.manifest ?? [];
                        return (
                          <tr key={`${rt.ontology}:${rt.runtimeName}`}>
                            <td className="font-mono-num font-bold">{rt.runtimeName}</td>
                            <td>
                              <Badge tone="blue" title={rt.ontology}>
                                {resolveOntologyName(rt.ontology, undefined, undefined, locale)}
                              </Badge>
                            </td>
                            <td className="font-mono-num text-[12px]" style={{ color: "var(--text-muted)" }}>{rt.baseUrl}</td>
                            <td>
                              <Badge tone={rt.status === "ACTIVE" ? "green" : "amber"}>
                                {resolveEnumLabel(rt.status, undefined, ontology, locale).label}
                                {rt.healthStatus ? ` · ${rt.healthStatus}` : ""}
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
            <div className="grid grid-cols-1 2xl:grid-cols-2 gap-4">
              <Card className="overflow-hidden">
                <CardHeader
                  title={
                    <>
                      <Database size={14} style={{ color: "var(--accent)" }} />
                      {t("monitor.sectionIndexer", { count: ops.indexer.sources.length })}
                    </>
                  }
                />
                {ops.indexer.sources.length === 0 ? (
                  <CardBody className="text-[12.5px]" style={{ color: "var(--text-muted)" }}>
                    {t("monitor.noIndexer")}
                  </CardBody>
                ) : (
                  <div className="overflow-x-auto">
                    <table className="console-table compact" data-testid="monitor-indexer-table">
                      <thead>
                        <tr>
                          <th>{t("monitor.colSource")}</th>
                          <th>{t("monitor.colSyncModeProgress")}</th>
                          <th>{t("monitor.colCursorPk")}</th>
                          <th>{t("monitor.colLastRun")}</th>
                          <th>{t("common.status")}</th>
                        </tr>
                      </thead>
                      <tbody>
                        {ops.indexer.sources.map((ix, i) => {
                          const chunkedInProgress = Boolean(ix.fullSyncAfterPk) || (ix.fullSyncSeen ?? 0) > 0;
                          const isMysqlGtid = ix.cdcSlot === "mysql_gtid";
                          const hasWalCdc = !isMysqlGtid && Boolean(ix.cdcSlot || ix.cdcLsn);
                          const lagSeconds =
                            ix.lastRunAt && ops.generatedAt
                              ? Math.max(0, Math.round((new Date(ops.generatedAt).getTime() - new Date(ix.lastRunAt).getTime()) / 1000))
                              : null;
                          return (
                            <tr key={i} data-testid={`monitor-indexer-row-${ix.source}`}>
                              <td className="font-mono-num">{ix.source}</td>
                              <td className="text-[11.5px]">
                                <div className="flex flex-wrap items-center gap-1">
                                  {chunkedInProgress ? (
                                    <>
                                      <Badge tone="amber" data-testid="sync-chunked-progress">
                                        {t("monitor.syncChunkedInProgress", {
                                          epoch: ix.fullSyncEpoch ?? 1,
                                          seen: ix.fullSyncSeen ?? 0,
                                        })}
                                      </Badge>
                                      {ix.fullSyncAfterPk && (
                                        <span className="font-mono-num text-[11px]" style={{ color: "var(--text-muted)" }}>
                                          {t("monitor.syncChunkedAfterPk", { pk: ix.fullSyncAfterPk })}
                                        </span>
                                      )}
                                    </>
                                  ) : isMysqlGtid ? (
                                    <>
                                      <Badge tone="blue" data-testid="sync-mysql-gtid">
                                        {t("monitor.syncMysqlGtid")}
                                      </Badge>
                                      {ix.cdcLsn && (
                                        <span
                                          className="font-mono-num text-[11px] truncate"
                                          style={{ color: "var(--text-secondary)", maxWidth: 260 }}
                                          title={ix.cdcLsn}
                                          data-testid="sync-mysql-gtid-cursor"
                                        >
                                          {t("monitor.syncMysqlGtidCursor", { gtid: ix.cdcLsn })}
                                        </span>
                                      )}
                                      {lagSeconds !== null && (
                                        <Badge tone={lagSeconds > 60 ? "amber" : "green"} mono data-testid="sync-mysql-gtid-lag">
                                          {t("monitor.syncLagSeconds", { seconds: lagSeconds })}
                                        </Badge>
                                      )}
                                    </>
                                  ) : hasWalCdc ? (
                                    <>
                                      <Badge tone="blue" data-testid="sync-wal-cdc">
                                        {t("monitor.syncWalCdc", { slot: ix.cdcSlot || "default" })}
                                      </Badge>
                                      {ix.cdcLsn && (
                                        <span className="font-mono-num text-[11px]" style={{ color: "var(--text-muted)" }}>
                                          {t("monitor.syncWalLsn", { lsn: ix.cdcLsn })}
                                        </span>
                                      )}
                                    </>
                                  ) : (ix.fullSyncEpoch ?? 0) > 0 ? (
                                    <Badge tone="neutral">
                                      {t("monitor.syncEpochDone", { epoch: ix.fullSyncEpoch })}
                                    </Badge>
                                  ) : (
                                    <span style={{ color: "var(--text-muted)" }}>{t("monitor.syncPollingReady")}</span>
                                  )}
                                </div>
                              </td>
                              <td className="font-mono-num">{ix.cursorPk || "—"}</td>
                              <td className="font-mono-num text-[11.5px]">{ix.lastRunAt ? new Date(ix.lastRunAt).toLocaleString(locale) : "—"}</td>
                              <td>
                                <Badge tone={ix.failed ? "red" : "green"} title={ix.lastError}>
                                  {ix.failed ? t("monitor.statusError") : t("monitor.statusOk")}
                                </Badge>
                              </td>
                            </tr>
                          );
                        })}
                      </tbody>
                    </table>
                  </div>
                )}
              </Card>

              <Card className="overflow-hidden">
                <CardHeader
                  title={
                    <>
                      <History size={14} style={{ color: "var(--accent)" }} />
                      {t("monitor.sectionRuns", { count: runs.length })}
                    </>
                  }
                />
                {runs.length === 0 ? (
                  <CardBody className="text-[12.5px]" style={{ color: "var(--text-muted)" }}>
                    {t("monitor.noRuns", { name: ontDisplayName })}
                  </CardBody>
                ) : (
                  <table className="console-table compact">
                    <thead>
                      <tr>
                        <th>{t("monitor.colActionContract")}</th>
                        <th>{t("common.status")}</th>
                        <th>{t("monitor.colActor")}</th>
                        <th>{t("monitor.colTime")}</th>
                        <th>{t("actionUndo.colOperations")}</th>
                      </tr>
                    </thead>
                    <tbody>
                      {runs.slice(0, 12).map((r) => {
                        const act = ontology.actionTypes[r.actionType];
                        const isUndoable = act?.undoable !== false && !r.actionType.startsWith("undo:");
                        const canUndo = r.status === "COMMITTED" && !r.undoneByRid && isUndoable;
                        return (
                          <tr key={r.actionRid}>
                            <td className="font-semibold" title={r.actionType}>{resolveLabel(act, locale, r.actionType)}</td>
                            <td>
                              <Badge tone={r.status === "COMMITTED" ? "green" : r.status === "UNDONE" ? "neutral" : "amber"} title={r.status}>
                                {resolveEnumLabel(r.status, undefined, ontology, locale).label}
                              </Badge>
                            </td>
                            <td className="font-mono-num">{r.actorId}</td>
                            <td className="font-mono-num text-[11.5px]">{new Date(r.createdAt).toLocaleTimeString(locale)}</td>
                            <td>
                              {canUndo ? (
                                <Button
                                  size="xs"
                                  icon={<RotateCcw size={11} />}
                                  onClick={() => setUndoTarget(r)}
                                  data-testid={`undo-run-${r.actionRid}`}
                                >
                                  {t("actionUndo.btnUndo")}
                                </Button>
                              ) : r.status === "UNDONE" ? (
                                <Badge tone="neutral">{t("actionUndo.undoneBadge")}</Badge>
                              ) : !isUndoable && r.status === "COMMITTED" ? (
                                <span className="text-[11px]" style={{ color: "var(--text-muted)" }}>
                                  {t("actionUndo.nonUndoable")}
                                </span>
                              ) : (
                                "—"
                              )}
                            </td>
                          </tr>
                        );
                      })}
                    </tbody>
                  </table>
                )}
              </Card>
            </div>
          </>
        )
      )}
        </>
      )}

      <ActionUndoModal
        open={Boolean(undoTarget)}
        run={undoTarget}
        ontology={ontology}
        session={session}
        onClose={() => setUndoTarget(null)}
        onUndone={() => void refresh()}
      />

      <QuarantineTriageDrawer
        open={quarantineOpen}
        onClose={() => setQuarantineOpen(false)}
        session={session}
      />
    </div>
  );
}
