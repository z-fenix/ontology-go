import {
  AlertTriangle,
  ArrowUpRight,
  Clock,
  Database,
  GitBranch,
  History,
  Play,
  RefreshCw,
  RotateCcw,
  ShieldCheck,
  Trash2,
  XCircle,
  Zap,
} from "lucide-react";
import { useCallback, useEffect, useState } from "react";
import type { TFunction } from "i18next";
import { useTranslation } from "react-i18next";
import {
  ackEventSubscription,
  backfillWritebackSink,
  cancelActionJob,
  cancelScheduledAction,
  discardAutomationDLQ,
  discardEventSubscriptionDLQ,
  discardWritebackDLQ,
  dryRunAutomation,
  getActionJobErrorsCsv,
  listActionJobs,
  listAutomationDLQ,
  listAutomationRuns,
  listEventSubscriptionDLQ,
  listEventSubscriptions,
  listPipelineRuns,
  listScheduledActions,
  listWritebackDLQ,
  listWritebackDriftReports,
  listWritebackStatus,
  ownerRows,
  proposeSchemaDrift,
  pullEventSubscription,
  reconcileWritebackSink,
  replayAutomationDLQ,
  replayEventSubscriptionDLQ,
  replayWritebackDLQ,
  runEventSubscriptions,
  runPipelineDriftCheck,
  runWritebackFlush,
  submitActionJob,
  type OwnerRows,
  type SessionConfig,
} from "../api";
import { Badge, Button, Callout, Card, CardBody, CardHeader, EmptyState, FieldLabel, Input, Select, Spinner, Textarea, useToast, type BadgeTone } from "../design-system";
import { getCurrentLocale } from "../i18n";
import { resolveDescription, resolveLabel, translateApiError } from "../i18n/ontology";
import { OwnerOnlyNotice } from "./OwnerOnlyNotice";
import { AutomationBacktestDrawer } from "./AutomationBacktestDrawer";
import type {
  ActionJob,
  AutomationDeadLetterEntry,
  AutomationDryRunResult,
  AutomationRunHistoryEntry,
  AutomationType,
  EventSubscriptionDLQEntry,
  EventSubscriptionPullResponse,
  EventSubscriptionStatus,
  ExcludedObjectType,
  PipelineConfigSummary,
  ScheduledAction,
  SyncRunRecord,
  WritebackDLQEntry,
  WritebackDriftReport,
  WritebackSinkStatus,
} from "../types";

function statusTone(st: string): BadgeTone {
  switch (st.toUpperCase()) {
    case "SUCCEEDED":
    case "REPLAYED":
      return "green";
    case "RETRYING":
    case "REPLAY_REQUESTED":
      return "blue";
    case "DRIFT_DETECTED":
    case "PENDING":
    case "PENDING_APPROVAL":
    case "DRY_RUN":
      return "amber";
    case "FAILED":
    case "DROPPED_UNAUTHORIZED":
      return "red";
    default:
      return "neutral";
  }
}

function localizedEventSubStatus(st: string, t: TFunction): string {
  switch (st.toUpperCase()) {
    case "PENDING":
      return t("eventSubOps.statusPending");
    case "REPLAY_REQUESTED":
      return t("eventSubOps.statusReplayRequested");
    case "REPLAYED":
      return t("eventSubOps.statusReplayed");
    case "DROPPED_UNAUTHORIZED":
      return t("eventSubOps.statusDroppedUnauthorized");
    case "DISCARDED":
      return t("eventSubOps.statusDiscarded");
    default:
      return st;
  }
}

function localizedTriggerKind(kind: string, t: (k: string) => string): string {
  switch (kind.toUpperCase()) {
    case "EVENT":
      return t("automateOps.triggerEvent");
    case "SCHEDULE":
      return t("automateOps.triggerSchedule");
    case "OBJECT_SET":
      return t("automateOps.triggerObjectSet");
    case "TIMESERIES":
      return t("automateOps.triggerTimeseries");
    case "GEOFENCE":
      return t("automateOps.triggerGeofence");
    case "SCHEDULE_OBJECT_SET":
      return t("automateOps.triggerScheduleObjectSet");
    case "PLATFORM_EVENT":
      return t("automateOps.triggerPlatformEvent");
    default:
      return kind;
  }
}

function localizedAutomateStatus(st: string, t: (k: string) => string): string {
  switch (st.toUpperCase()) {
    case "SUCCEEDED":
      return t("automateOps.statusSucceeded");
    case "FAILED":
      return t("automateOps.statusFailed");
    case "SKIPPED":
      return t("automateOps.statusSkipped");
    case "DRY_RUN":
      return t("automateOps.statusDryRun");
    case "PENDING_APPROVAL":
      return t("automateOps.statusPendingApproval");
    case "PENDING":
      return t("automateOps.statusPending");
    case "RETRYING":
      return t("automateOps.statusRetrying");
    case "REPLAYED":
      return t("automateOps.statusReplayed");
    case "DISCARDED":
      return t("automateOps.statusDiscarded");
    default:
      return st;
  }
}

function triggerLabel(at: AutomationType, t: TFunction): { kind: string; detail: string } {
  const subject = (tr: { objectType?: string; interfaceType?: string }) =>
    tr.interfaceType ? t("automateOps.interfaceSubject", { name: tr.interfaceType }) : tr.objectType;
  if (at.trigger.event) {
    return { kind: "EVENT", detail: `${subject(at.trigger.event)} · ${at.trigger.event.on}` };
  }
  if (at.trigger.schedule) {
    if (at.trigger.schedule.objectSet) {
      const target =
        at.trigger.schedule.objectSet.objectType ||
        (at.trigger.schedule.objectSet.interfaceType
          ? t("automateOps.interfaceSubject", { name: at.trigger.schedule.objectSet.interfaceType })
          : at.trigger.schedule.objectSet.savedObjectSetId || "");
      const mode = at.trigger.schedule.executionMode || "FOR_EACH_OBJECT";
      return { kind: "SCHEDULE_OBJECT_SET", detail: `${at.trigger.schedule.cron} · ${target} [${mode}]` };
    }
    return { kind: "SCHEDULE", detail: at.trigger.schedule.cron };
  }
  if (at.trigger.objectSet) {
    return {
      kind: "OBJECT_SET",
      detail: `${subject(at.trigger.objectSet)} · ${at.trigger.objectSet.mode}`,
    };
  }
  if (at.trigger.timeseries) {
    return {
      kind: "TIMESERIES",
      detail: `${at.trigger.timeseries.objectType}.${at.trigger.timeseries.property} ${at.trigger.timeseries.op} ${at.trigger.timeseries.threshold}`,
    };
  }
  if (at.trigger.geofence) {
    const gf = at.trigger.geofence;
    const buf = gf.bufferMeters && gf.bufferMeters > 0 ? ` · ${t("automateOps.geofenceBuffer", { meters: gf.bufferMeters })}` : "";
    return {
      kind: "GEOFENCE",
      detail: `${gf.objectType}.${gf.geometryProperty} [${gf.transition}] → ${gf.zoneObjectType}.${gf.zoneGeometryProperty}${buf}`,
    };
  }
  if (at.trigger.platformEvent) {
    const pe = at.trigger.platformEvent;
    const sev = pe.minSeverity ? ` · >=${pe.minSeverity}` : "";
    return {
      kind: "PLATFORM_EVENT",
      detail: `${(pe.kinds ?? []).join(", ")}${sev}`,
    };
  }
  return { kind: "EVENT", detail: "" };
}

/** Names the object types that a trigger covers although their objects cannot trigger anything, and why. */
function ExcludedTypes({ types, testId }: { types?: ExcludedObjectType[]; testId: string }) {
  const { t } = useTranslation();
  if (!types?.length) return null;
  const reason = (code: string) => {
    if (code === "VIRTUAL_TABLE") return t("automateOps.excludedReasonVirtualTable");
    if (code === "ACTION_LOG") return t("automateOps.excludedReasonActionLog");
    return code;
  };
  return (
    <div className="flex flex-wrap items-center gap-1.5 text-[11.5px]" style={{ color: "var(--text-secondary)" }} data-testid={testId}>
      <span>{t("automateOps.excludedTypes")}</span>
      {types.map((x) => (
        <Badge key={x.objectType} tone="amber">
          <span className="font-mono-num">{x.objectType}</span> · {reason(x.reason)}
        </Badge>
      ))}
    </div>
  );
}

function paramText(value: unknown): string {
  if (value === null || value === undefined) return "—";
  if (typeof value !== "object") return String(value);
  const ref = value as { objectType?: unknown; pk?: unknown };
  return typeof ref.objectType === "string" && typeof ref.pk === "string" ? `${ref.objectType}/${ref.pk}` : JSON.stringify(value);
}

/** What a dry run found: the counts cover all objects, the list only those that the caller may view. */
function DryRunObjects({ result }: { result: AutomationDryRunResult }) {
  const { t } = useTranslation();
  const types = result.objectTypes ?? [];
  const hidden = result.hiddenCount ?? 0;
  const unlisted = result.unlistedCount ?? 0;
  return (
    <>
      {types.length > 0 && (
        <div className="flex flex-col gap-1.5" data-testid="automate-dryrun-counts">
          <strong>
            {t(result.interfaceType ? "automateOps.dryRunCountsInterface" : "automateOps.dryRunCounts", {
              name: result.interfaceType,
              evaluated: result.evaluatedCount,
              matched: result.matchedCount,
            })}
          </strong>
          {types.length > 1 && (
            <div className="flex flex-wrap gap-1.5">
              {types.map((c) => (
                <Badge key={c.objectType} tone={c.matchedCount > 0 ? "blue" : "neutral"}>
                  {t(c.partial ? "automateOps.dryRunTypePartial" : "automateOps.dryRunTypeCounts", {
                    type: c.objectType,
                    evaluated: c.evaluatedCount,
                    matched: c.matchedCount,
                  })}
                </Badge>
              ))}
            </div>
          )}
          {result.partial && <span style={{ color: "var(--warning-text)" }}>{t("automateOps.dryRunPartial")}</span>}
        </div>
      )}
      <ExcludedTypes types={result.excludedObjectTypes} testId="automate-dryrun-excluded" />
      {result.matches.filter((m) => !m.pk && m.note).map((m) => <Badge key={m.note} tone="blue" mono>{m.note}</Badge>)}
      {result.matches.some((m) => m.pk) && (
        <div className="overflow-x-auto max-h-[320px]">
          <table className="console-table compact" data-testid="automate-dryrun-matches">
            <thead>
              <tr>
                <th>{t("automateOps.colObjectType")}</th>
                <th>{t("automateOps.colObject")}</th>
                <th>{t("automateOps.colParams")}</th>
              </tr>
            </thead>
            <tbody>
              {result.matches.map((m) => (
                <tr key={`${m.objectType}/${m.pk}`}>
                  <td className="font-mono-num text-[11.5px] whitespace-nowrap">{m.objectType}</td>
                  <td className="font-mono-num text-[11.5px] whitespace-nowrap">
                    {m.pk}
                    {result.triggerKind === "TIMESERIES" && ` (${m.metricValue ?? t("automateOps.redactedValue")})`}
                  </td>
                  <td className="text-[11.5px]">
                    <div className="flex flex-wrap gap-x-3 gap-y-0.5">
                      {Object.entries(m.renderedParams ?? {}).map(([name, value]) => (
                        <span key={name}>
                          <span style={{ color: "var(--text-muted)" }}>{name}: </span>
                          {m.redactedParams?.includes(name) ? (
                            <Badge tone="neutral">{t("automateOps.redactedValue")}</Badge>
                          ) : (
                            <span className="font-mono-num break-all">{paramText(value)}</span>
                          )}
                        </span>
                      ))}
                    </div>
                  </td>
                </tr>
              ))}
            </tbody>
          </table>
        </div>
      )}
      {(hidden > 0 || unlisted > 0) && (
        <div className="flex flex-col gap-0.5" style={{ color: "var(--text-secondary)" }} data-testid="automate-dryrun-rest">
          {hidden > 0 && <span>{t("automateOps.dryRunHidden", { count: hidden })}</span>}
          {unlisted > 0 && <span>{t("automateOps.dryRunUnlisted", { count: unlisted })}</span>}
        </div>
      )}
    </>
  );
}

// ============================================================================
// Pipeline Sync, Schema Drift & Writeback Sink DLQ Panel
// ============================================================================

export function PipelineWritebackOpsPanel({ session }: { session: SessionConfig }) {
  const { t } = useTranslation();
  const isEn = getCurrentLocale() === "en-US";
  const { toast } = useToast();

  const [pipelines, setPipelines] = useState<PipelineConfigSummary[]>([]);
  const [runs, setRuns] = useState<SyncRunRecord[]>([]);
  const [sinks, setSinks] = useState<WritebackSinkStatus[]>([]);
  const [dlq, setDlq] = useState<OwnerRows<WritebackDLQEntry>>({ rows: [], forbidden: false });
  const [driftReports, setDriftReports] = useState<OwnerRows<WritebackDriftReport>>({ rows: [], forbidden: false });
  const [eventSubs, setEventSubs] = useState<EventSubscriptionStatus[]>([]);
  const [eventSubDlq, setEventSubDlq] = useState<OwnerRows<EventSubscriptionDLQEntry>>({ rows: [], forbidden: false });
  const [inspectSubName, setInspectSubName] = useState<string>("");
  const [streamConsumerGroup, setStreamConsumerGroup] = useState<string>("console-inspector");
  const [streamPullRes, setStreamPullRes] = useState<EventSubscriptionPullResponse | null>(null);
  const [loading, setLoading] = useState(false);
  const [busy, setBusy] = useState("");

  const handlePullEventStream = async (subName: string) => {
    setInspectSubName(subName);
    setBusy(`stream-pull-${subName}`);
    try {
      const res = await pullEventSubscription(session, subName, {
        consumerGroup: streamConsumerGroup.trim() || "default",
        limit: 25,
      });
      setStreamPullRes(res);
      toast(t("eventSubOps.streamPulled", { count: res.events.length, cursor: res.nextCursor }), { tone: "success" });
    } catch (e) {
      toast(translateApiError(e, t), { tone: "danger" });
    } finally {
      setBusy("");
    }
  };

  const handleAckEventStream = async () => {
    if (!inspectSubName || !streamPullRes) return;
    setBusy(`stream-ack-${inspectSubName}`);
    try {
      const cur = await ackEventSubscription(session, inspectSubName, {
        consumerGroup: streamConsumerGroup.trim() || "default",
        lastOutboxId: streamPullRes.nextCursor,
        deliveredCount: streamPullRes.events.length,
      });
      setStreamPullRes((prev) => (prev ? { ...prev, ackedCursor: cur.lastOutboxId } : prev));
      toast(t("eventSubOps.streamAcked", { group: cur.consumerGroup, cursor: cur.lastOutboxId }), { tone: "success" });
      await load();
    } catch (e) {
      toast(translateApiError(e, t), { tone: "danger" });
    } finally {
      setBusy("");
    }
  };

  const load = useCallback(async () => {
    setLoading(true);
    try {
      const [pRes, sList, dList, drList, esList, esDlq] = await Promise.all([
        listPipelineRuns(session),
        listWritebackStatus(session).catch(() => [] as WritebackSinkStatus[]),
        ownerRows(listWritebackDLQ(session)),
        ownerRows(listWritebackDriftReports(session).catch(() => [] as WritebackDriftReport[])),
        listEventSubscriptions(session).catch(() => [] as EventSubscriptionStatus[]),
        ownerRows(listEventSubscriptionDLQ(session)),
      ]);
      setPipelines(pRes.pipelines);
      setRuns(pRes.runs);
      setSinks(sList);
      setDlq(dList);
      setDriftReports(drList);
      setEventSubs(esList);
      setEventSubDlq(esDlq);
    } finally {
      setLoading(false);
    }
  }, [session]);

  useEffect(() => {
    void load();
  }, [load]);

  const handleDriftCheck = async () => {
    setBusy("drift");
    try {
      const created = await runPipelineDriftCheck(session);
      toast(
        isEn ? `Schema drift scan finished (${created.length} tables)` : `Schema Drift 巡检完成（共扫描 ${created.length} 张源表）`,
        { tone: "success" },
      );
      await load();
    } catch (e) {
      toast(isEn ? "Drift check failed" : "巡检失败", { tone: "danger", detail: translateApiError(e, t) });
    } finally {
      setBusy("");
    }
  };

  const handleProposeDrift = async (objectType: string, extraColumns?: string[]) => {
    setBusy(`propose:${objectType}`);
    try {
      const matchedPipeline = pipelines.find((p) => p.objectType === objectType);
      const res = await proposeSchemaDrift(session, {
        objectType,
        connector: matchedPipeline?.connector,
        extraColumns: extraColumns && extraColumns.length > 0 ? extraColumns : undefined,
        submitImmediately: true,
      });
      toast(
        t("lakehouseDagDriftBacktest.driftProposeSuccess", {
          branch: res.branch?.name || "",
          number: res.proposal?.number ?? "",
        }),
        { tone: "success" },
      );
      const unproposed = res.unproposedColumns ?? [];
      if (unproposed.length > 0) {
        toast(t("lakehouseDagDriftBacktest.driftUnproposedColumns"), {
          tone: "warning",
          detail: unproposed.map((c) => `${c.column}: ${c.fromType} → ${c.toType}`).join(", "),
        });
      }
    } catch (e) {
      toast(t("lakehouseDagDriftBacktest.driftProposeError"), {
        tone: "danger",
        detail: translateApiError(e, t),
      });
    } finally {
      setBusy("");
    }
  };

  const handleFlush = async () => {
    setBusy("flush");
    try {
      const res = await runWritebackFlush(session);
      const held = res.held ?? [];
      toast(
        isEn
          ? `Writeback flush: processed=${res.processed}, delivered=${res.delivered}, failed=${res.failed}, sinks on hold=${held.length}`
          : `Writeback 写回刷新完成：处理 ${res.processed} 条，成功 ${res.delivered} 条，死信 ${res.failed} 条，暂停通道 ${held.length} 个`,
        {
          tone: res.failed > 0 || held.length > 0 ? "warning" : "success",
          detail: held.map((h) => `${h.sinkName}: ${h.reason}`).join("\n") || undefined,
        },
      );
      await load();
    } catch (e) {
      toast(isEn ? "Writeback flush failed" : "Writeback 执行失败", { tone: "danger", detail: translateApiError(e, t) });
    } finally {
      setBusy("");
    }
  };

  const handleBackfill = async (sink: string) => {
    const question = isEn
      ? `Send every recorded change to "${sink}" again? The external system receives all objects that ever changed, in their current state.`
      : `确定要向“${sink}”补发全部历史变更吗？外部系统会收到所有曾变更过的对象（按当前状态发送）。`;
    if (!window.confirm(question)) return;
    setBusy(`backfill:${sink}`);
    try {
      const res = await backfillWritebackSink(session, sink);
      toast(
        isEn ? `${res.changes} recorded changes will be sent in the background` : `已安排补发 ${res.changes} 条历史变更，将在后台发送`,
        { tone: "success" },
      );
      await load();
    } catch (e) {
      toast(isEn ? "Backfill failed" : "补发失败", { tone: "danger", detail: translateApiError(e, t) });
    } finally {
      setBusy("");
    }
  };

  const handleReconcile = async (sink: string) => {
    setBusy(`reconcile:${sink}`);
    try {
      const rep = await reconcileWritebackSink(session, sink);
      toast(
        t("kineticOps.reconcileSuccessToast", {
          checked: rep.checkedCount,
          matched: rep.matchedCount,
          drifted: rep.driftedCount,
          missing: rep.missingExternalCount,
        }),
        { tone: rep.driftedCount > 0 || rep.missingExternalCount > 0 ? "warning" : "success" },
      );
      await load();
    } catch (e) {
      toast(t("kineticOps.reconcileFailedToast"), { tone: "danger", detail: translateApiError(e, t) });
    } finally {
      setBusy("");
    }
  };

  const handleEventSubFlush = async () => {
    setBusy("eventsub-flush");
    try {
      const res = await runEventSubscriptions(session);
      toast(res.caughtUp ? t("eventSubOps.flushSuccess") : t("eventSubOps.flushQueued"), {
        tone: res.caughtUp ? "success" : "info",
      });
      await load();
    } catch (e) {
      toast(t("eventSubOps.flushFailed"), { tone: "danger", detail: translateApiError(e, t) });
    } finally {
      setBusy("");
    }
  };

  const handleEventSubReplay = async (id: number) => {
    setBusy(`eventsub-replay:${id}`);
    try {
      const res = await replayEventSubscriptionDLQ(session, id);
      if (res.status === "DROPPED_UNAUTHORIZED") {
        toast(t("eventSubOps.replayDroppedUnauth", { id }), { tone: "warning" });
      } else if (res.queuedForReplay || res.status === "REPLAY_REQUESTED") {
        toast(t("eventSubOps.replayQueued", { id }), { tone: "info" });
      } else {
        toast(t("eventSubOps.replaySuccess", { id, status: localizedEventSubStatus(res.status, t) }), {
          tone: res.status === "REPLAYED" ? "success" : "warning",
        });
      }
      await load();
    } catch (e) {
      toast(t("eventSubOps.replayFailed"), { tone: "danger", detail: translateApiError(e, t) });
    } finally {
      setBusy("");
    }
  };

  const handleEventSubDiscard = async (id: number) => {
    setBusy(`eventsub-discard:${id}`);
    try {
      await discardEventSubscriptionDLQ(session, id);
      toast(t("eventSubOps.discardSuccess", { id }), { tone: "success" });
      await load();
    } catch (e) {
      toast(t("eventSubOps.discardFailed"), { tone: "danger", detail: translateApiError(e, t) });
    } finally {
      setBusy("");
    }
  };

  return (
    <div className="flex flex-col gap-4" data-testid="pipeline-writeback-ops">
      {/* Declarative Pipeline Transforms & Drift Check */}
      <Card className="overflow-hidden">
        <CardHeader
          title={
            <span className="flex items-center gap-1.5">
              <Database size={14} style={{ color: "var(--accent)" }} />
              {isEn ? "Declarative Pipeline Transforms & Schema Drift" : "声明式数据管道变换（transformSql）与 Schema Drift 巡检"}
            </span>
          }
          action={
            <div className="flex items-center gap-2">
              <Button
                size="xs"
                variant="primary"
                icon={<ShieldCheck size={12} />}
                loading={busy === "drift"}
                onClick={() => void handleDriftCheck()}
                data-testid="pipeline-drift-check-btn"
              >
                {isEn ? "Run Schema Drift Scan" : "立即执行 Schema Drift 巡检"}
              </Button>
              <Button size="xs" icon={<RefreshCw size={11} />} loading={loading} onClick={() => void load()} />
            </div>
          }
        />
        {pipelines.length === 0 ? (
          <CardBody className="py-6"><EmptyState title={isEn ? "No materialized datasources" : "当前本体暂无物化同步源"} /></CardBody>
        ) : (
          <div className="overflow-x-auto">
            <table className="console-table compact">
              <thead>
                <tr>
                  <th>{isEn ? "ObjectType" : "对象类型"}</th>
                  <th>{isEn ? "Connector / Source" : "连接器与源表"}</th>
                  <th>{isEn ? "Drift Policy" : "漂移策略"}</th>
                  <th>{isEn ? "SQL Transform" : "声明式 SQL 变换"}</th>
                </tr>
              </thead>
              <tbody>
                {pipelines.map((p) => (
                  <tr key={`${p.objectType}-${p.sourceId || p.connector}`}>
                    <td className="font-mono-num font-semibold text-[12px]">{p.objectType}</td>
                    <td className="font-mono-num text-[12px]">
                      <div className="flex flex-wrap items-center gap-1">
                        <Badge tone="blue" mono>{p.connector}</Badge>
                        {p.connectorKind && <Badge tone="neutral" mono>{p.connectorKind}</Badge>}
                        <span>{p.table}</span>
                      </div>
                    </td>
                    <td>
                      <Badge tone={p.schemaDriftPolicy === "BLOCK" ? "red" : "amber"} mono>
                        {p.schemaDriftPolicy || "WARN"}
                      </Badge>
                    </td>
                    <td className="font-mono-num text-[11px] max-w-[380px] truncate" title={p.transformSql || ""}>
                      {p.transformSql ? (
                        <Badge tone="ai" mono className="max-w-[360px] truncate">{p.transformSql}</Badge>
                      ) : (
                        <span style={{ color: "var(--text-muted)" }}>{isEn ? "Direct table mapping" : "直连表列映射"}</span>
                      )}
                    </td>
                  </tr>
                ))}
              </tbody>
            </table>
          </div>
        )}
      </Card>

      {/* Sync Run History */}
      <Card className="overflow-hidden">
        <CardHeader
          title={isEn ? "Pipeline Sync & Drift Run History" : "管道同步与漂移检测运行历史（oms.sync_run）"}
          action={<Badge mono>{runs.length}</Badge>}
        />
        {loading ? (
          <CardBody className="py-6 text-center"><Spinner /></CardBody>
        ) : runs.length === 0 ? (
          <CardBody className="py-5 text-[12px]" style={{ color: "var(--text-muted)" }}>
            {isEn ? "Click 'Run Schema Drift Scan' above or run indexer to record sync runs." : "点击上方「立即执行 Schema Drift 巡检」即可生成实时检测记录。"}
          </CardBody>
        ) : (
          <div className="overflow-x-auto max-h-[260px]">
            <table className="console-table compact">
              <thead>
                <tr>
                  <th>{isEn ? "ObjectType" : "对象类型"}</th>
                  <th>{isEn ? "Mode" : "模式"}</th>
                  <th>{isEn ? "Status" : "状态"}</th>
                  <th>{isEn ? "Rows" : "行数"}</th>
                  <th>{isEn ? "Drift Detail" : "漂移明细"}</th>
                  <th>{isEn ? "Time" : "执行时间"}</th>
                </tr>
              </thead>
              <tbody>
                {runs.map((r) => (
                  <tr key={r.id}>
                    <td className="font-mono-num text-[12px] font-medium">{r.objectType}</td>
                    <td><Badge tone="neutral" mono>{r.mode}</Badge></td>
                    <td><Badge tone={statusTone(r.status)} mono>{r.status}</Badge></td>
                    <td className="font-mono-num text-[12px]">+{r.rowsSynced} / -{r.rowsDeleted}</td>
                    <td className="text-[11.5px] font-mono-num">
                      {r.errorMessage || r.status === "FAILED" ? (
                        <span className="text-rose-600">{r.errorMessage || t("common.errorForOwners")}</span>
                      ) : r.schemaDrift?.detected ? (
                        <div className="flex flex-wrap items-center gap-1.5">
                          {r.schemaDrift.connectorKind && <Badge tone="neutral" mono>{r.schemaDrift.connectorKind}</Badge>}
                          <Badge tone="amber">{t("dataHealth.driftDetected")}</Badge>
                          <span>
                            {r.schemaDrift.missingColumns?.length ? `${t("dataHealth.driftMissing")}:[${r.schemaDrift.missingColumns.join(",")}] ` : ""}
                            {r.schemaDrift.extraColumns?.length ? `${t("dataHealth.driftExtra")}:[${r.schemaDrift.extraColumns.join(",")}]` : ""}
                          </span>
                          <Button
                            size="xs"
                            variant="default"
                            icon={<GitBranch size={11} />}
                            loading={busy === `propose:${r.objectType}`}
                            onClick={() => void handleProposeDrift(r.objectType, r.schemaDrift?.extraColumns)}
                            data-testid={`drift-propose-btn-${r.objectType}`}
                          >
                            {t("lakehouseDagDriftBacktest.driftProposeBtn")}
                          </Button>
                        </div>
                      ) : (
                        <div className="flex items-center gap-1">
                          {r.schemaDrift?.connectorKind && <Badge tone="neutral" mono>{r.schemaDrift.connectorKind}</Badge>}
                          <Badge tone="green">{t("dataHealth.driftClean")}</Badge>
                        </div>
                      )}
                    </td>
                    <td className="font-mono-num text-[11px]" style={{ color: "var(--text-muted)" }}>
                      {new Date(r.startedAt).toLocaleString()}
                    </td>
                  </tr>
                ))}
              </tbody>
            </table>
          </div>
        )}
      </Card>

      {/* Writeback Sinks & DLQ */}
      <div className="grid grid-cols-12 gap-4">
        <Card className="col-span-12 lg:col-span-6 overflow-hidden">
          <CardHeader
            title={
              <span className="flex items-center gap-1.5">
                <ArrowUpRight size={14} style={{ color: "var(--accent)" }} />
                {isEn ? "Outbound Writeback Sinks" : "外部反向写回通道（Writeback Sinks）"}
              </span>
            }
            action={
              <Button
                size="xs"
                variant="primary"
                icon={<Play size={11} />}
                loading={busy === "flush"}
                onClick={() => void handleFlush()}
                data-testid="writeback-flush-btn"
              >
                {isEn ? "Flush Outbox" : "立即刷出写回"}
              </Button>
            }
          />
          {sinks.length === 0 ? (
            <CardBody className="py-6">
              <EmptyState title={isEn ? "No writebackSinks declared" : "当前本体未配置 writebackSinks"} />
            </CardBody>
          ) : (
            <div className="overflow-x-auto">
              <table className="console-table compact">
                <thead>
                  <tr>
                    <th>Sink</th>
                    <th>{isEn ? "Target" : "目标系统"}</th>
                    <th>{isEn ? "Delivered / DLQ" : "已投递 / 死信"}</th>
                    <th />
                  </tr>
                </thead>
                <tbody>
                  {sinks.map((sv) => (
                    <tr key={sv.sink.apiName}>
                      <td className="font-mono-num text-[12px]">
                        <strong>{sv.sink.apiName}</strong>
                        <div className="text-[10.5px]" style={{ color: "var(--text-muted)" }}>{sv.sink.objectType}</div>
                      </td>
                      <td className="font-mono-num text-[11.5px]">
                        {sv.sink.webhook
                          ? `webhook:${sv.sink.webhook}`
                          : `${sv.sink.connector}/${sv.sink.endpoint || sv.sink.targetTable || sv.sink.topic || ""}`}
                        {(sv.lastError || sv.failing) && (
                          <div className="text-[10.5px] max-w-[260px] break-words" style={{ color: "var(--danger)" }} data-testid={`writeback-error-${sv.sink.apiName}`}>
                            {sv.lastError || t("common.errorForOwners")}
                          </div>
                        )}
                      </td>
                      <td className="font-mono-num text-[12px]">
                        <Badge tone="green">{sv.deliveredCount}</Badge>{" "}
                        <Badge tone={sv.pendingDlq > 0 ? "red" : "neutral"}>{sv.pendingDlq} DLQ</Badge>
                      </td>
                      <td className="text-right whitespace-nowrap">
                        <div className="flex items-center gap-1.5 justify-end">
                          {Boolean(sv.sink.reconcile?.endpoint || sv.sink.targetTable) && (
                            <Button
                              size="xs"
                              variant="primary"
                              icon={<ShieldCheck size={10} />}
                              loading={busy === `reconcile:${sv.sink.apiName}`}
                              onClick={() => void handleReconcile(sv.sink.apiName)}
                              data-testid={`writeback-reconcile-${sv.sink.apiName}`}
                            >
                              {t("kineticOps.reconcileBtn")}
                            </Button>
                          )}
                          <Button
                            size="xs"
                            icon={<History size={10} />}
                            loading={busy === `backfill:${sv.sink.apiName}`}
                            onClick={() => void handleBackfill(sv.sink.apiName)}
                            data-testid={`writeback-backfill-${sv.sink.apiName}`}
                          >
                            {isEn ? "Backfill" : "补发历史"}
                          </Button>
                        </div>
                      </td>
                    </tr>
                  ))}
                </tbody>
              </table>
            </div>
          )}
        </Card>

        <Card className="col-span-12 lg:col-span-6 overflow-hidden">
          <CardHeader
            title={
              <span className="flex items-center gap-1.5">
                <AlertTriangle size={14} className="text-amber-500" />
                {isEn ? "Writeback Dead-Letter Queue (DLQ)" : "Writeback 写回死信队列（支持重放）"}
              </span>
            }
            action={<Badge mono>{dlq.forbidden ? "—" : dlq.rows.length}</Badge>}
          />
          {dlq.forbidden ? (
            <OwnerOnlyNotice />
          ) : dlq.rows.length === 0 ? (
            <CardBody className="py-6">
              <EmptyState title={isEn ? "Writeback DLQ is empty" : "写回死信队列为空，投递全部健康"} />
            </CardBody>
          ) : (
            <div className="overflow-x-auto">
              <table className="console-table compact">
                <thead>
                  <tr>
                    <th>Sink / PK</th>
                    <th>{isEn ? "Status" : "状态"}</th>
                    <th>{isEn ? "Error" : "错误原因"}</th>
                    <th />
                  </tr>
                </thead>
                <tbody>
                  {dlq.rows.map((d) => (
                    <tr key={d.id}>
                      <td className="font-mono-num text-[11.5px]">
                        <strong>{d.sinkName}</strong> · {d.pk}
                      </td>
                      <td><Badge tone={statusTone(d.status)} mono>{d.status}</Badge></td>
                      <td className="text-[11px] max-w-[180px] truncate" title={d.errorMessage}>{d.errorMessage || "—"}</td>
                      <td className="text-right whitespace-nowrap">
                        {d.status === "PENDING" && (
                          <div className="flex items-center gap-1 justify-end">
                            <Button
                              size="xs"
                              variant="primary"
                              icon={<RotateCcw size={10} />}
                              onClick={async () => {
                                await replayWritebackDLQ(session, d.id);
                                await load();
                              }}
                            >
                              {isEn ? "Replay" : "重放"}
                            </Button>
                            <Button
                              size="xs"
                              variant="danger"
                              icon={<Trash2 size={10} />}
                              onClick={async () => {
                                await discardWritebackDLQ(session, d.id);
                                await load();
                              }}
                            />
                          </div>
                        )}
                      </td>
                    </tr>
                  ))}
                </tbody>
              </table>
            </div>
          )}
        </Card>
      </div>

      {/* Writeback External Drift Reconciliation Reports */}
      <Card className="overflow-hidden" data-testid="writeback-drift-reports-panel">
        <CardHeader
          title={
            <span className="flex items-center gap-1.5">
              <ShieldCheck size={14} style={{ color: "var(--accent)" }} />
              {t("kineticOps.driftReportsTitle")}
            </span>
          }
          action={<Badge mono>{driftReports.forbidden ? "—" : driftReports.rows.length}</Badge>}
        />
        {driftReports.forbidden ? (
          <OwnerOnlyNotice />
        ) : driftReports.rows.length === 0 ? (
          <CardBody className="py-5 text-[12px]" style={{ color: "var(--text-muted)" }}>
            {t("kineticOps.driftReportsEmpty")}
          </CardBody>
        ) : (
          <div className="overflow-x-auto max-h-[280px]">
            <table className="console-table compact" data-testid="writeback-drift-reports-table">
              <thead>
                <tr>
                  <th>{t("kineticOps.colSink")}</th>
                  <th>{t("kineticOps.colStatus")}</th>
                  <th>{t("kineticOps.colCounts")}</th>
                  <th>{t("kineticOps.colDrifts")}</th>
                  <th>{t("kineticOps.colTime")}</th>
                </tr>
              </thead>
              <tbody>
                {driftReports.rows.map((rep) => {
                  const stLabel =
                    rep.status === "CLEAN"
                      ? t("kineticOps.driftStatusClean")
                      : rep.status === "DRIFT_DETECTED"
                        ? t("kineticOps.driftStatusDetected")
                        : t("kineticOps.driftStatusError");
                  const stTone: BadgeTone =
                    rep.status === "CLEAN"
                      ? "green"
                      : rep.status === "DRIFT_DETECTED"
                        ? "amber"
                        : "red";
                  return (
                    <tr key={rep.id} data-testid={`writeback-drift-row-${rep.id}`}>
                      <td className="font-mono-num text-[11.5px]">
                        <strong>{rep.sinkName}</strong>
                        <div className="text-[10.5px]" style={{ color: "var(--text-muted)" }}>
                          {rep.objectType}
                        </div>
                      </td>
                      <td>
                        <Badge tone={stTone}>{stLabel}</Badge>
                      </td>
                      <td className="font-mono-num text-[11.5px] whitespace-nowrap">
                        {rep.checkedCount} / {rep.matchedCount} / {rep.driftedCount} / {rep.missingExternalCount}
                      </td>
                      <td className="text-[11px] font-mono-num max-w-[340px]">
                        {rep.drifts && rep.drifts.length > 0 ? (
                          <div className="flex flex-col gap-0.5">
                            {rep.drifts.slice(0, 3).map((item) => (
                              <div key={item.pk} className="truncate">
                                <strong>{item.pk}</strong>:{" "}
                                {item.kind === "MISSING_EXTERNAL"
                                  ? t("kineticOps.driftMissingExternal")
                                  : (item.diffs ?? [])
                                      .map((d) => `${d.column}(${JSON.stringify(d.ontologyValue)}→${JSON.stringify(d.externalValue)})`)
                                      .join(", ")}
                              </div>
                            ))}
                          </div>
                        ) : (
                          "—"
                        )}
                      </td>
                      <td className="font-mono-num text-[11px] whitespace-nowrap" style={{ color: "var(--text-muted)" }}>
                        {new Date(rep.createdAt).toLocaleString()}
                      </td>
                    </tr>
                  );
                })}
              </tbody>
            </table>
          </div>
        )}
      </Card>

      {/* Governed Real-Time Security-Trimmed Event Subscriptions & DLQ */}
      <div className="grid grid-cols-12 gap-4" data-testid="event-subscriptions-section">
        <Card className="col-span-12 overflow-hidden" data-testid="event-subscriptions-panel">
          <CardHeader
            title={
              <span className="flex items-center gap-1.5">
                <ShieldCheck size={14} style={{ color: "var(--accent)" }} />
                {t("eventSubOps.title")}
              </span>
            }
            action={
              <Button
                size="xs"
                variant="primary"
                icon={<Play size={11} />}
                loading={busy === "eventsub-flush"}
                onClick={() => void handleEventSubFlush()}
                data-testid="eventsub-flush-btn"
              >
                {t("eventSubOps.btnFlush")}
              </Button>
            }
          />
          {eventSubs.length === 0 ? (
            <CardBody className="py-6">
              <EmptyState title={t("eventSubOps.emptySubs")} />
            </CardBody>
          ) : (
            <div className="overflow-x-auto">
              <table className="console-table compact">
                <thead>
                  <tr>
                    <th>{t("eventSubOps.colSubscription")}</th>
                    <th>{t("eventSubOps.colPrincipal")}</th>
                    <th>{t("eventSubOps.colTarget")}</th>
                    <th>{t("eventSubOps.colMetrics")}</th>
                  </tr>
                </thead>
                <tbody>
                  {eventSubs.map((sub) => (
                    <tr key={sub.apiName} data-testid={`eventsub-row-${sub.apiName}`}>
                      <td className="font-mono-num text-[12px]">
                        <strong>{sub.apiName}</strong>
                        <div className="text-[10.5px]" style={{ color: "var(--text-muted)" }}>
                          {sub.objectType}
                        </div>
                      </td>
                      <td className="font-mono-num text-[11.5px]">
                        <Badge tone="blue" mono>{sub.principalId}</Badge>
                      </td>
                      <td className="font-mono-num text-[11px]">
                        <div className="flex items-center gap-1.5 flex-wrap">
                          {sub.targetKind === "stream" ? (
                            <Badge tone="green" mono>{t("eventSubOps.targetStream")}</Badge>
                          ) : null}
                          <span>{sub.targetKind}:{sub.targetRef}</span>
                        </div>
                        <div className="flex flex-wrap gap-1 mt-0.5">
                          {(sub.events ?? []).map((ev) => (
                            <Badge key={ev} tone="neutral" mono>{ev}</Badge>
                          ))}
                        </div>
                        {sub.lastError && (
                          <div className="text-[10.5px] max-w-[240px] break-words mt-0.5" style={{ color: "var(--danger)" }}>
                            {sub.lastError}
                          </div>
                        )}
                      </td>
                      <td className="font-mono-num text-[11.5px]">
                        <div className="flex flex-wrap items-center gap-1">
                          <Badge tone={sub.lag > 0 ? "amber" : "neutral"}>{t("eventSubOps.lagLabel", { lag: sub.lag })}</Badge>
                          <Badge tone="green">{t("eventSubOps.deliveredLabel", { count: sub.deliveredCount })}</Badge>
                          <Badge tone="neutral">{t("eventSubOps.droppedLabel", { count: sub.droppedCount })}</Badge>
                          <Badge tone={sub.pendingDlq > 0 ? "red" : "neutral"}>{t("eventSubOps.dlqLabel", { count: sub.pendingDlq })}</Badge>
                          <Button
                            size="xs"
                            variant="default"
                            loading={busy === `stream-pull-${sub.apiName}`}
                            onClick={() => void handlePullEventStream(sub.apiName)}
                            data-testid={`eventsub-inspect-btn-${sub.apiName}`}
                          >
                            {t("eventSubOps.btnInspectStream")}
                          </Button>
                        </div>
                      </td>
                    </tr>
                  ))}
                </tbody>
              </table>
            </div>
          )}
          {eventSubs.length > 0 && (
            <div
              className="p-3 border-t flex flex-col gap-2.5"
              style={{ borderColor: "var(--border-subtle)", background: "var(--bg-elevated)" }}
              data-testid="eventsub-stream-inspector"
            >
              <div className="flex flex-wrap items-center justify-between gap-2">
                <span className="text-[12px] font-semibold" style={{ color: "var(--text-primary)" }}>
                  {t("eventSubOps.streamInspectorTitle")}
                </span>
                <div className="flex flex-wrap items-center gap-2">
                  <span className="text-[11px]" style={{ color: "var(--text-muted)" }}>
                    {t("eventSubOps.consumerGroupLabel")}:
                  </span>
                  <Input
                    value={streamConsumerGroup}
                    onChange={(e) => setStreamConsumerGroup(e.target.value)}
                    className="w-40"
                    data-testid="eventsub-stream-group-input"
                  />
                  <Button
                    size="xs"
                    variant="primary"
                    icon={<Play size={11} />}
                    loading={busy.startsWith("stream-pull-")}
                    onClick={() => void handlePullEventStream(inspectSubName || eventSubs[0].apiName)}
                    data-testid="eventsub-stream-pull-btn"
                  >
                    {t("eventSubOps.btnPullStream")}
                  </Button>
                  <Button
                    size="xs"
                    variant="default"
                    disabled={!streamPullRes}
                    loading={busy.startsWith("stream-ack-")}
                    onClick={() => void handleAckEventStream()}
                    data-testid="eventsub-stream-ack-btn"
                  >
                    {t("eventSubOps.btnAckCursor")}
                  </Button>
                </div>
              </div>
              {streamPullRes ? (
                <div className="flex flex-col gap-2">
                  <div className="text-[11px] font-mono-num" style={{ color: "var(--text-secondary)" }} data-testid="eventsub-stream-cursor-summary">
                    <strong>{streamPullRes.subscription}</strong> ·{" "}
                    {t("eventSubOps.cursorSummary", {
                      acked: streamPullRes.ackedCursor,
                      next: streamPullRes.nextCursor,
                    })}
                  </div>
                  {streamPullRes.events.length === 0 ? (
                    <div className="text-[11.5px]" style={{ color: "var(--text-muted)" }}>
                      {t("eventSubOps.streamEmpty")}
                    </div>
                  ) : (
                    <div className="flex flex-col gap-1.5 max-h-[240px] overflow-auto">
                      {streamPullRes.events.map((ev) => (
                        <div
                          key={ev.id}
                          className="rounded-[7px] border p-2 font-mono-num text-[11px]"
                          style={{ background: "var(--bg-surface)", borderColor: "var(--border-subtle)", color: "var(--text-primary)" }}
                        >
                          <div className="flex items-center justify-between gap-2">
                            <span className="font-semibold">{ev.type}</span>
                            <Badge tone="blue" mono>outbox #{ev.outboxId}</Badge>
                          </div>
                          <div className="text-[10.5px] mt-1 break-all" style={{ color: "var(--text-secondary)" }}>
                            {JSON.stringify(ev.data)}
                          </div>
                        </div>
                      ))}
                    </div>
                  )}
                </div>
              ) : (
                <div className="text-[11.5px]" style={{ color: "var(--text-muted)" }}>
                  {t("eventSubOps.streamEmpty")}
                </div>
              )}
            </div>
          )}
        </Card>

        <Card className="col-span-12 overflow-hidden" data-testid="event-subscriptions-dlq-panel">
          <CardHeader
            title={
              <span className="flex items-center gap-1.5">
                <AlertTriangle size={14} className="text-amber-500" />
                {t("eventSubOps.dlqTitle")}
              </span>
            }
            action={<Badge mono>{eventSubDlq.forbidden ? "—" : eventSubDlq.rows.length}</Badge>}
          />
          {eventSubDlq.forbidden ? (
            <OwnerOnlyNotice />
          ) : eventSubDlq.rows.length === 0 ? (
            <CardBody className="py-6">
              <EmptyState title={t("eventSubOps.emptyDlq")} />
            </CardBody>
          ) : (
            <div className="overflow-x-auto">
              <table className="console-table compact">
                <thead>
                  <tr>
                    <th>{t("eventSubOps.colEntry")}</th>
                    <th>{t("eventSubOps.colStatus")}</th>
                    <th>{t("eventSubOps.colError")}</th>
                    <th />
                  </tr>
                </thead>
                <tbody>
                  {eventSubDlq.rows.map((d) => (
                    <tr key={d.id} data-testid={`eventsub-dlq-row-${d.id}`}>
                      <td className="font-mono-num text-[11.5px]">
                        <strong>{d.subscriptionName}</strong> · {d.objectType}/{d.pk}
                        <div className="text-[10.5px]" style={{ color: "var(--text-muted)" }}>{d.principalId}</div>
                      </td>
                      <td>
                        <Badge tone={statusTone(d.status)} mono>
                          {localizedEventSubStatus(d.status, t)}
                        </Badge>
                      </td>
                      <td className="text-[11px] max-w-[420px] truncate" title={d.lastError || ""}>
                        {d.lastError || "—"}
                      </td>
                      <td className="text-right whitespace-nowrap">
                        {d.status === "PENDING" && (
                          <div className="flex items-center gap-1 justify-end">
                            <Button
                              size="xs"
                              variant="primary"
                              icon={<RotateCcw size={10} />}
                              loading={busy === `eventsub-replay:${d.id}`}
                              onClick={() => void handleEventSubReplay(d.id)}
                              data-testid={`eventsub-dlq-replay-${d.id}`}
                            >
                              {t("eventSubOps.btnReplay")}
                            </Button>
                            <Button
                              size="xs"
                              variant="danger"
                              icon={<Trash2 size={10} />}
                              loading={busy === `eventsub-discard:${d.id}`}
                              onClick={() => void handleEventSubDiscard(d.id)}
                              data-testid={`eventsub-dlq-discard-${d.id}`}
                            />
                          </div>
                        )}
                      </td>
                    </tr>
                  ))}
                </tbody>
              </table>
            </div>
          )}
        </Card>
      </div>
    </div>
  );
}

// ============================================================================
// Enterprise Automate Dry-Run, Run History & DLQ Replay Panel
// ============================================================================

export function AutomateOpsPanel({ session, actionTypes = [] }: { session: SessionConfig; actionTypes?: string[] }) {
  const { t } = useTranslation();
  const locale = getCurrentLocale();
  const { toast } = useToast();

  const [automations, setAutomations] = useState<AutomationType[]>([]);
  const [runs, setRuns] = useState<AutomationRunHistoryEntry[]>([]);
  const [dlq, setDlq] = useState<OwnerRows<AutomationDeadLetterEntry>>({ rows: [], forbidden: false });
  const [scheduled, setScheduled] = useState<ScheduledAction[]>([]);
  const [jobs, setJobs] = useState<ActionJob[]>([]);
  const [jobActionType, setJobActionType] = useState<string>(actionTypes[0] || "");
  const [jobMode, setJobMode] = useState<"CHUNKED" | "ATOMIC">("CHUNKED");
  const [jobItemsText, setJobItemsText] = useState<string>(`[\n  {}\n]`);
  const [jobSubmitting, setJobSubmitting] = useState<boolean>(false);
  const [jobCancelBusy, setJobCancelBusy] = useState<string>("");
  const [jobCsvViewer, setJobCsvViewer] = useState<{ id: string; csv: string } | null>(null);
  const [cancelBusy, setCancelBusy] = useState("");
  const [loading, setLoading] = useState(false);
  const [dryBusy, setDryBusy] = useState("");
  const [dryResult, setDryResult] = useState<AutomationDryRunResult | null>(null);
  const [backtestTarget, setBacktestTarget] = useState<string>("");

  useEffect(() => {
    if (!jobActionType && actionTypes.length > 0) {
      setJobActionType(actionTypes[0]);
    }
  }, [actionTypes, jobActionType]);

  const load = useCallback(async () => {
    setLoading(true);
    try {
      const [rRes, dList, sList, jList] = await Promise.all([
        listAutomationRuns(session),
        ownerRows(listAutomationDLQ(session)),
        listScheduledActions(session).catch(() => [] as ScheduledAction[]),
        listActionJobs(session, { limit: 30 }).catch(() => [] as ActionJob[]),
      ]);
      setAutomations(rRes.automations);
      setRuns(rRes.runs);
      setDlq(dList);
      setScheduled(sList);
      setJobs(jList);
    } finally {
      setLoading(false);
    }
  }, [session]);

  const handleSubmitBulkJob = async () => {
    const act = jobActionType.trim();
    if (!act) return;
    let parsed: unknown;
    try {
      parsed = JSON.parse(jobItemsText);
    } catch {
      toast(t("kineticOps.jobInvalidItemsJson"), { tone: "warning" });
      return;
    }
    if (!Array.isArray(parsed) || parsed.length === 0 || parsed.some((x) => !x || typeof x !== "object" || Array.isArray(x))) {
      toast(t("kineticOps.jobInvalidItemsJson"), { tone: "warning" });
      return;
    }
    setJobSubmitting(true);
    try {
      const created = await submitActionJob(session, act, {
        mode: jobMode,
        items: parsed as Array<Record<string, unknown>>,
      });
      toast(t("kineticOps.jobSubmitSuccess", { id: created.id, total: created.totalItems }), { tone: "success" });
      await load();
    } catch (e) {
      toast(t("kineticOps.jobSubmitFailed"), { tone: "danger", detail: translateApiError(e, t) });
    } finally {
      setJobSubmitting(false);
    }
  };

  const handleCancelJob = async (jobId: string) => {
    setJobCancelBusy(jobId);
    try {
      await cancelActionJob(session, jobId);
      toast(t("kineticOps.jobCancelSuccess", { id: jobId }), { tone: "success" });
      await load();
    } catch (e) {
      toast(t("kineticOps.jobSubmitFailed"), { tone: "danger", detail: translateApiError(e, t) });
    } finally {
      setJobCancelBusy("");
    }
  };

  const handleViewJobCsv = async (jobId: string) => {
    try {
      const csv = await getActionJobErrorsCsv(session, jobId);
      setJobCsvViewer({ id: jobId, csv });
    } catch (e) {
      toast(t("kineticOps.jobSubmitFailed"), { tone: "danger", detail: translateApiError(e, t) });
    }
  };

  const handleCancelScheduled = async (id: string) => {
    setCancelBusy(id);
    try {
      await cancelScheduledAction(session, id);
      toast(t("scheduledActions.cancelledToast"), { tone: "success" });
      await load();
    } catch (e) {
      toast(t("scheduledActions.cancelFailedToast"), { tone: "danger", detail: translateApiError(e, t) });
    } finally {
      setCancelBusy("");
    }
  };

  const localizedScheduledStatus = (status: string): string => {
    switch (status.toUpperCase()) {
      case "PENDING_APPROVAL":
        return t("scheduledActions.statusPendingApproval");
      case "SCHEDULED":
        return t("scheduledActions.statusScheduled");
      case "EXECUTING":
        return t("scheduledActions.statusExecuting");
      case "COMMITTED":
        return t("scheduledActions.statusCommitted");
      case "CANCELLED":
        return t("scheduledActions.statusCancelled");
      case "FAILED_CONFLICT":
        return t("scheduledActions.statusFailedConflict");
      case "FAILED":
        return t("scheduledActions.statusFailed");
      default:
        return status;
    }
  };

  const scheduledTone = (status: string): BadgeTone => {
    switch (status.toUpperCase()) {
      case "COMMITTED":
        return "green";
      case "SCHEDULED":
      case "EXECUTING":
        return "blue";
      case "PENDING_APPROVAL":
        return "amber";
      case "FAILED_CONFLICT":
      case "FAILED":
        return "red";
      default:
        return "neutral";
    }
  };

  const stepKindLabel = (kind: string): string => {
    switch (kind) {
      case "functionCall":
        return t("automateEffects.stepKindFunction");
      case "action":
        return t("automateEffects.stepKindAction");
      case "notify":
        return t("automateEffects.stepKindNotify");
      case "agentTask":
        return t("automateEffects.stepKindAgent");
      default:
        return kind;
    }
  };

  useEffect(() => {
    void load();
  }, [load]);

  const handleDryRun = async (name: string) => {
    setDryBusy(name);
    try {
      const res = await dryRunAutomation(session, name);
      setDryResult(res);
      toast(t("automateOps.dryRunSuccess", { count: res.matchedCount }), {
        tone: res.wouldTrigger ? "success" : "info",
      });
      await load();
    } catch (e) {
      toast(t("automateOps.dryRunFailed"), { tone: "danger", detail: translateApiError(e, t) });
    } finally {
      setDryBusy("");
    }
  };

  const retryingCount = dlq.rows.filter((d) => d.status === "RETRYING").length;
  const pendingCount = dlq.rows.filter((d) => d.status === "PENDING").length;

  return (
    <div className="flex flex-col gap-4" data-testid="automate-ops-panel">
      {/* Declared Automation Rules with 1-Click Dry-Run */}
      <Card>
        <CardHeader
          title={
            <span className="flex items-center gap-1.5">
              <Zap size={14} style={{ color: "var(--accent)" }} />
              {t("automateOps.rulesTitle")}
            </span>
          }
          action={
            <Button size="xs" icon={<RefreshCw size={11} />} loading={loading} onClick={() => void load()} />
          }
        />
        <CardBody className="flex flex-col gap-3">
          {automations.length === 0 ? (
            <EmptyState title={t("automateOps.noRules")} />
          ) : (
            <div className="grid grid-cols-1 md:grid-cols-2 gap-3">
              {automations.map((at) => {
                const trig = triggerLabel(at, t);
                const participating = at.participatingObjectTypes ?? [];
                const watchesInterface = !!(at.trigger.event?.interfaceType || at.trigger.objectSet?.interfaceType);
                const rp = at.retryPolicy;
                const ruleTitle = resolveLabel(at, locale, at.apiName);
                const ruleDesc = resolveDescription(at, locale);
                const effectSteps = at.effects ?? [];
                const targetEffect =
                  effectSteps.length > 0
                    ? t("automateEffects.stepsBadge", { count: effectSteps.length })
                    : at.action?.type || (at.effect?.agentTask ? t("automateOps.effectAgentTask") : "—");
                return (
                  <div
                    key={at.apiName}
                    className="rounded-xl border p-3 flex flex-col gap-2"
                    style={{ borderColor: "var(--border-subtle)", background: "var(--bg-surface-muted)" }}
                  >
                    <div className="flex items-center justify-between gap-2">
                      <div className="flex items-center gap-1.5 min-w-0 flex-wrap">
                        <strong className="text-[13px] truncate">{ruleTitle}</strong>
                        <Badge tone={trig.kind === "TIMESERIES" ? "ai" : trig.kind === "OBJECT_SET" ? "amber" : "blue"}>
                          {localizedTriggerKind(trig.kind, t)}
                        </Badge>
                        {effectSteps.length > 0 && (
                          <Badge tone="ai" data-testid={`automate-effects-count-${at.apiName}`}>
                            {t("automateEffects.stepsBadge", { count: effectSteps.length })}
                          </Badge>
                        )}
                        {(at.muteWindowSeconds ?? 0) > 0 && (
                          <Badge tone="amber" data-testid={`automate-mute-${at.apiName}`}>
                            {t("automateEffects.muteWindowBadge", {
                              seconds: at.muteWindowSeconds,
                              scope:
                                at.muteScope === "AUTOMATION"
                                  ? t("automateEffects.scopeAutomation")
                                  : t("automateEffects.scopeObject"),
                            })}
                          </Badge>
                        )}
                        {(at.digestWindowSeconds ?? 0) > 0 && (
                          <Badge tone="blue" data-testid={`automate-digest-${at.apiName}`}>
                            {t("automateEffects.digestWindowBadge", { seconds: at.digestWindowSeconds })}
                          </Badge>
                        )}
                        {rp && (rp.maxAttempts ?? 1) > 1 && (
                          <Badge tone="blue" data-testid={`automate-retry-policy-${at.apiName}`}>
                            {t("automateOps.retryPolicyBadge", {
                              max: rp.maxAttempts ?? 3,
                              init: rp.initialBackoffSeconds ?? 5,
                              cap: rp.maxBackoffSeconds ?? 300,
                            })}
                          </Badge>
                        )}
                      </div>
                      <div className="flex items-center gap-1.5 shrink-0">
                        <Button
                          size="xs"
                          variant="default"
                          icon={<History size={11} />}
                          onClick={() => setBacktestTarget(at.apiName)}
                          data-testid={`open-automation-backtest-btn-${at.apiName}`}
                        >
                          {t("lakehouseDagDriftBacktest.backtestBtn")}
                        </Button>
                        <Button
                          size="xs"
                          variant="primary"
                          icon={<Play size={11} />}
                          loading={dryBusy === at.apiName}
                          onClick={() => void handleDryRun(at.apiName)}
                          data-testid={`automate-dryrun-${at.apiName}`}
                        >
                          {t("automateOps.btnDryRun")}
                        </Button>
                      </div>
                    </div>
                    <div className="text-[11.5px] font-mono-num" style={{ color: "var(--text-secondary)" }}>
                      {trig.detail} → <strong>{targetEffect}</strong>
                    </div>
                    {effectSteps.length > 0 && (
                      <div className="flex flex-wrap items-center gap-1.5 text-[11px]" data-testid={`automate-effects-chain-${at.apiName}`}>
                        {effectSteps.map((st, idx) => (
                          <span
                            key={st.id}
                            className="inline-flex items-center gap-1 rounded-md border px-1.5 py-0.5 font-mono-num"
                            style={{ borderColor: "var(--border-subtle)", background: "var(--bg-subtle)", color: "var(--text-secondary)" }}
                            title={st.when ? `when: ${st.when}` : undefined}
                          >
                            <span className="opacity-70">{idx + 1}.</span>
                            <strong>{st.id}</strong>
                            <span>({stepKindLabel(st.kind)})</span>
                            {st.onError === "CONTINUE" && <Badge tone="amber">{t("automateEffects.onErrorContinue")}</Badge>}
                          </span>
                        ))}
                      </div>
                    )}
                    {watchesInterface && (
                      <div className="flex flex-wrap items-center gap-1.5 text-[11.5px]" style={{ color: "var(--text-secondary)" }} data-testid={`automate-participating-${at.apiName}`}>
                        <span>{t("automateOps.participatingTypes", { count: participating.length })}</span>
                        {participating.map((typ) => (
                          <Badge key={typ} tone="neutral" mono>{typ}</Badge>
                        ))}
                      </div>
                    )}
                    <ExcludedTypes types={at.excludedObjectTypes} testId={`automate-excluded-${at.apiName}`} />
                    {ruleDesc && (
                      <div className="text-[11.5px]" style={{ color: "var(--text-muted)" }}>{ruleDesc}</div>
                    )}
                  </div>
                );
              })}
            </div>
          )}

          {dryResult && (
            <Callout
              tone={dryResult.wouldTrigger ? "success" : "info"}
              title={t("automateOps.dryRunTitle", {
                name: dryResult.automationName,
                kind: localizedTriggerKind(dryResult.triggerKind, t),
              })}
            >
              <div className="flex flex-col gap-2 text-[12px]" data-testid="automate-dryrun-result">
                <div className="flex items-center gap-2 flex-wrap">
                  <span>{dryResult.summary}</span>
                  {dryResult.evaluationMode && (
                    <Badge
                      tone={dryResult.evaluationMode === "SQL_AGGREGATE" ? "green" : "neutral"}
                      data-testid="automate-eval-mode"
                    >
                      {dryResult.evaluationMode === "SQL_AGGREGATE"
                        ? t("automateOps.evalModeSqlAggregate")
                        : t("automateOps.evalModeCelScan")}
                    </Badge>
                  )}
                </div>
                <DryRunObjects result={dryResult} />
              </div>
            </Callout>
          )}
        </CardBody>
      </Card>

      {/* Retry & DLQ Queue + Run History (full-width stacked cards so zero columns clip at 1440px) */}
      <div className="flex flex-col gap-4">
        <Card className="overflow-hidden">
          <CardHeader
            title={
              <span className="flex items-center gap-1.5">
                <AlertTriangle size={14} className="text-amber-500" />
                {t("automateOps.dlqTitle")}
              </span>
            }
            action={
              <div className="flex items-center gap-1.5">
                {!dlq.forbidden && retryingCount > 0 && (
                  <Badge tone="blue" data-testid="automate-dlq-retrying-count">
                    {t("automateOps.dlqRetryingBadge", { count: retryingCount })}
                  </Badge>
                )}
                {!dlq.forbidden && pendingCount > 0 && (
                  <Badge tone="amber" data-testid="automate-dlq-pending-count">
                    {t("automateOps.dlqPendingBadge", { count: pendingCount })}
                  </Badge>
                )}
                <Badge mono>{dlq.forbidden ? "—" : dlq.rows.length}</Badge>
              </div>
            }
          />
          {dlq.forbidden ? (
            <OwnerOnlyNotice />
          ) : dlq.rows.length === 0 ? (
            <CardBody className="py-6">
              <EmptyState title={t("automateOps.noDlq")} />
            </CardBody>
          ) : (
            <div className="overflow-x-auto max-h-[320px]">
              <table className="console-table compact" data-testid="automate-dlq-table">
                <thead>
                  <tr>
                    <th>{t("automateOps.colRuleTarget")}</th>
                    <th>{t("automateOps.colStatus")}</th>
                    <th>{t("automateOps.colAttempts")}</th>
                    <th>{t("automateOps.colNextRetry")}</th>
                    <th className="text-right">{t("automateOps.colActions")}</th>
                  </tr>
                </thead>
                <tbody>
                  {dlq.rows.map((d) => {
                    const maxAttempts = d.maxAttempts && d.maxAttempts > 0 ? d.maxAttempts : Math.max(d.attempts, 1);
                    const canAct = d.status === "PENDING" || d.status === "RETRYING";
                    return (
                      <tr key={d.id} data-testid={`automate-dlq-row-${d.id}`}>
                        <td className="font-mono-num text-[11.5px]">
                          <div className="flex items-center gap-1.5 flex-wrap">
                            <strong>{d.automationName}</strong> · {d.pk || d.actionType}
                            {(d.failedStepIndex ?? 0) > 0 || (d.stepOutputs && Object.keys(d.stepOutputs).length > 0) ? (
                              <Badge tone="ai" mono data-testid={`automate-dlq-step-${d.id}`}>
                                {t("automateEffects.dlqStepBadge", { index: d.failedStepIndex ?? 0 })}
                              </Badge>
                            ) : null}
                          </div>
                          <div className="text-[11px] truncate max-w-[320px]" style={{ color: "var(--status-red)" }} title={d.errorMessage}>
                            {d.errorMessage}
                          </div>
                        </td>
                        <td className="whitespace-nowrap">
                          <Badge tone={statusTone(d.status)} data-testid={`automate-dlq-status-${d.id}`}>
                            {localizedAutomateStatus(d.status, t)}
                          </Badge>
                        </td>
                        <td className="font-mono-num text-[11.5px] whitespace-nowrap">
                          {t("automateOps.attemptsProgress", { attempts: d.attempts, max: maxAttempts })}
                        </td>
                        <td className="text-[11.5px]">
                          <div className="flex items-center gap-2 flex-wrap">
                            <Badge tone={d.retryable ? "blue" : "red"} title={d.lastErrorCode || undefined}>
                              {d.retryable ? t("automateOps.errorTransient") : t("automateOps.errorPermanent")}
                            </Badge>
                            {d.lastErrorCode && (
                              <span className="font-mono-num text-[11px]" style={{ color: "var(--text-muted)" }}>
                                {d.lastErrorCode}
                              </span>
                            )}
                            {d.status === "RETRYING" && d.nextRetryAt && (
                              <span className="font-mono-num text-[11px]" style={{ color: "var(--text-secondary)" }}>
                                {t("automateOps.nextRetryAt", { time: new Date(d.nextRetryAt).toLocaleString(locale) })}
                              </span>
                            )}
                          </div>
                        </td>
                        <td className="text-right whitespace-nowrap">
                          {canAct && (
                            <div className="flex items-center gap-1.5 justify-end">
                              <Button
                                size="xs"
                                variant="primary"
                                icon={<RotateCcw size={10} />}
                                onClick={async () => {
                                  await replayAutomationDLQ(session, d.id);
                                  await load();
                                }}
                              >
                                {t("automateOps.btnReplayNow")}
                              </Button>
                              <Button
                                size="xs"
                                variant="danger"
                                icon={<Trash2 size={10} />}
                                title={t("automateOps.btnDiscard")}
                                onClick={async () => {
                                  await discardAutomationDLQ(session, d.id);
                                  await load();
                                }}
                              />
                            </div>
                          )}
                        </td>
                      </tr>
                    );
                  })}
                </tbody>
              </table>
            </div>
          )}
        </Card>

        {/* Async Bulk Action Jobs (/actionJobs) */}
        <Card className="overflow-hidden" data-testid="async-action-jobs-panel">
          <CardHeader
            title={
              <span className="flex items-center gap-1.5">
                <Database size={14} style={{ color: "var(--accent)" }} />
                {t("kineticOps.jobsTitle")}
              </span>
            }
            subtitle={t("kineticOps.jobsSubtitle")}
            action={<Badge mono>{jobs.length}</Badge>}
          />
          <CardBody className="flex flex-col gap-3">
            <div className="grid grid-cols-1 md:grid-cols-12 gap-2.5 items-end">
              <div className="md:col-span-4">
                <FieldLabel>{t("kineticOps.jobActionLabel")}</FieldLabel>
                {actionTypes.length > 0 ? (
                  <Select
                    className="w-full font-mono text-[12px]"
                    value={jobActionType}
                    onChange={(e) => setJobActionType(e.target.value)}
                    data-testid="action-job-action-select"
                  >
                    {actionTypes.map((a) => (
                      <option key={a} value={a}>{a}</option>
                    ))}
                  </Select>
                ) : (
                  <Input
                    className="w-full font-mono text-[12px]"
                    value={jobActionType}
                    onChange={(e) => setJobActionType(e.target.value)}
                    placeholder={t("kineticOps.jobActionPlaceholder")}
                    data-testid="action-job-action-input"
                  />
                )}
              </div>
              <div className="md:col-span-3">
                <FieldLabel>{t("kineticOps.jobModeLabel")}</FieldLabel>
                <Select
                  className="w-full text-[12px]"
                  value={jobMode}
                  onChange={(e) => setJobMode(e.target.value as "CHUNKED" | "ATOMIC")}
                  data-testid="action-job-mode-select"
                >
                  <option value="CHUNKED">{t("kineticOps.jobModeChunked")}</option>
                  <option value="ATOMIC">{t("kineticOps.jobModeAtomic")}</option>
                </Select>
              </div>
              <div className="md:col-span-5 flex justify-end">
                <Button
                  size="sm"
                  variant="primary"
                  icon={<Play size={12} />}
                  loading={jobSubmitting}
                  disabled={!jobActionType.trim()}
                  onClick={() => void handleSubmitBulkJob()}
                  data-testid="action-job-submit-btn"
                >
                  {t("kineticOps.jobSubmitBtn")}
                </Button>
              </div>
            </div>
            <div>
              <FieldLabel>{t("kineticOps.jobItemsLabel")}</FieldLabel>
              <Textarea
                className="w-full font-mono text-[11.5px]"
                rows={3}
                value={jobItemsText}
                onChange={(e) => setJobItemsText(e.target.value)}
                data-testid="action-job-items-input"
              />
            </div>

            {jobCsvViewer && (
              <div
                className="rounded-lg border p-3 flex flex-col gap-2"
                style={{ borderColor: "var(--border-subtle)", background: "var(--bg-subtle)" }}
                data-testid="action-job-csv-viewer"
              >
                <div className="flex items-center justify-between gap-2">
                  <strong className="text-[12px] font-mono">
                    {t("kineticOps.jobErrorsCsvTitle", { id: jobCsvViewer.id })}
                  </strong>
                  <Button size="xs" onClick={() => setJobCsvViewer(null)}>
                    {t("kineticOps.jobCloseBtn")}
                  </Button>
                </div>
                <pre className="m-0 text-[11px] font-mono overflow-x-auto max-h-[180px] whitespace-pre-wrap">
                  {jobCsvViewer.csv}
                </pre>
              </div>
            )}

            {jobs.length === 0 ? (
              <div className="text-[12px] py-2" style={{ color: "var(--text-muted)" }}>
                {t("kineticOps.jobsEmpty")}
              </div>
            ) : (
              <div className="overflow-x-auto max-h-[280px]">
                <table className="console-table compact" data-testid="action-jobs-table">
                  <thead>
                    <tr>
                      <th>{t("kineticOps.colJob")}</th>
                      <th>{t("kineticOps.colMode")}</th>
                      <th>{t("kineticOps.colStatus")}</th>
                      <th>{t("kineticOps.colProgress")}</th>
                      <th className="text-right">{t("kineticOps.colActions")}</th>
                    </tr>
                  </thead>
                  <tbody>
                    {jobs.map((job) => {
                      const canCancel = job.status === "QUEUED" || job.status === "RUNNING";
                      const jobTone: BadgeTone =
                        job.status === "SUCCEEDED"
                          ? "green"
                          : job.status === "QUEUED" || job.status === "RUNNING"
                            ? "blue"
                            : job.status === "PARTIAL_FAILED"
                              ? "amber"
                              : job.status === "FAILED"
                                ? "red"
                                : "neutral";
                      return (
                        <tr key={job.id} data-testid={`action-job-row-${job.id}`}>
                          <td className="font-mono-num text-[11.5px]">
                            <strong>{job.actionType}</strong>
                            <div className="text-[10.5px]" style={{ color: "var(--text-muted)" }}>
                              {job.id} · {job.actorId}
                            </div>
                          </td>
                          <td>
                            <Badge tone="neutral" mono>{job.mode}</Badge>
                          </td>
                          <td>
                            <Badge tone={jobTone} mono data-testid={`action-job-status-${job.id}`}>
                              {job.status}
                            </Badge>
                          </td>
                          <td className="font-mono-num text-[11.5px] whitespace-nowrap">
                            {job.processedItems}/{job.totalItems} ({job.succeededItems} / {job.failedItems})
                          </td>
                          <td className="text-right whitespace-nowrap">
                            <div className="flex items-center gap-1.5 justify-end">
                              {job.failedItems > 0 && (
                                <Button
                                  size="xs"
                                  onClick={() => void handleViewJobCsv(job.id)}
                                  data-testid={`action-job-csv-${job.id}`}
                                >
                                  {t("kineticOps.jobErrorsCsvBtn")}
                                </Button>
                              )}
                              {canCancel && (
                                <Button
                                  size="xs"
                                  variant="danger"
                                  icon={<XCircle size={11} />}
                                  loading={jobCancelBusy === job.id}
                                  onClick={() => void handleCancelJob(job.id)}
                                  data-testid={`action-job-cancel-${job.id}`}
                                >
                                  {t("kineticOps.jobCancelBtn")}
                                </Button>
                              )}
                            </div>
                          </td>
                        </tr>
                      );
                    })}
                  </tbody>
                </table>
              </div>
            )}
          </CardBody>
        </Card>

        {/* Scheduled Deferred Actions Queue */}
        <Card className="overflow-hidden" data-testid="scheduled-actions-panel">
          <CardHeader
            title={
              <span className="flex items-center gap-1.5">
                <Clock size={14} style={{ color: "var(--accent)" }} />
                {t("scheduledActions.panelTitle")}
              </span>
            }
            subtitle={t("scheduledActions.panelSubtitle")}
            action={<Badge mono>{scheduled.length}</Badge>}
          />
          {scheduled.length === 0 ? (
            <CardBody className="py-5 text-[12px]" style={{ color: "var(--text-muted)" }}>
              {t("scheduledActions.empty")}
            </CardBody>
          ) : (
            <div className="overflow-x-auto max-h-[320px]">
              <table className="console-table compact" data-testid="scheduled-actions-table">
                <thead>
                  <tr>
                    <th>{t("scheduledActions.colAction")}</th>
                    <th>{t("scheduledActions.colScheduledAt")}</th>
                    <th>{t("scheduledActions.colActor")}</th>
                    <th>{t("scheduledActions.colStatus")}</th>
                    <th className="text-right">{t("scheduledActions.colOps")}</th>
                  </tr>
                </thead>
                <tbody>
                  {scheduled.map((sa) => {
                    const canCancel = sa.status === "PENDING_APPROVAL" || sa.status === "SCHEDULED";
                    return (
                      <tr key={sa.id} data-testid={`scheduled-action-row-${sa.id}`}>
                        <td className="font-mono-num text-[12px] font-medium">
                          <div>{sa.actionType}</div>
                          <div className="text-[10.5px]" style={{ color: "var(--text-muted)" }}>
                            {sa.id}
                            {sa.errorMessage ? ` · ${translateApiError({ errorCode: sa.errorCode, message: sa.errorMessage }, t)}` : ""}
                          </div>
                        </td>
                        <td className="font-mono-num text-[11.5px] whitespace-nowrap">
                          {new Date(sa.scheduledAt).toLocaleString(locale)}
                        </td>
                        <td className="font-mono-num text-[11.5px] whitespace-nowrap">{sa.actorId}</td>
                        <td className="whitespace-nowrap">
                          <Badge tone={scheduledTone(sa.status)} data-testid={`scheduled-action-status-${sa.id}`}>
                            {localizedScheduledStatus(sa.status)}
                          </Badge>
                        </td>
                        <td className="text-right whitespace-nowrap">
                          {canCancel ? (
                            <Button
                              size="xs"
                              variant="danger"
                              icon={<XCircle size={11} />}
                              loading={cancelBusy === sa.id}
                              onClick={() => void handleCancelScheduled(sa.id)}
                              data-testid={`cancel-scheduled-${sa.id}`}
                            >
                              {t("scheduledActions.btnCancel")}
                            </Button>
                          ) : (
                            "—"
                          )}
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
            title={t("automateOps.historyTitle")}
            action={<Badge mono>{runs.length}</Badge>}
          />
          {runs.length === 0 ? (
            <CardBody className="py-5 text-[12px]" style={{ color: "var(--text-muted)" }}>
              {t("automateOps.noHistory")}
            </CardBody>
          ) : (
            <div className="overflow-x-auto max-h-[320px]">
              <table className="console-table compact">
                <thead>
                  <tr>
                    <th>{t("automateOps.colAutomation")}</th>
                    <th>{t("automateOps.colTrigger")}</th>
                    <th>{t("automateOps.colStatus")}</th>
                    <th>{t("automateOps.colSummary")}</th>
                    <th>{t("automateOps.colTime")}</th>
                  </tr>
                </thead>
                <tbody>
                  {runs.map((r) => (
                    <tr key={r.id}>
                      <td className="font-mono-num text-[12px] font-medium whitespace-nowrap">{r.automationName}</td>
                      <td className="whitespace-nowrap"><Badge tone="neutral">{localizedTriggerKind(r.triggerKind, t)}</Badge></td>
                      <td className="whitespace-nowrap"><Badge tone={statusTone(r.status)}>{localizedAutomateStatus(r.status, t)}</Badge></td>
                      <td className="text-[11.5px] max-w-[460px] truncate" title={r.errorMessage || r.summary}>
                        {r.errorMessage || (r.status === "FAILED" ? t("common.errorForOwners") : r.summary) || "—"}
                      </td>
                      <td className="font-mono-num text-[11px] whitespace-nowrap" style={{ color: "var(--text-muted)" }}>
                        {new Date(r.executedAt).toLocaleString(locale)}
                      </td>
                    </tr>
                  ))}
                </tbody>
              </table>
            </div>
          )}
        </Card>
      </div>
      <AutomationBacktestDrawer
        open={Boolean(backtestTarget)}
        onClose={() => setBacktestTarget("")}
        session={session}
        automationName={backtestTarget}
      />
    </div>
  );
}
