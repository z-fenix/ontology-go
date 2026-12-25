import {
  ArrowRight,
  Database,
  GitBranch,
  History,
  Layers,
  Play,
  RefreshCw,
  RotateCcw,
  Square,
  Workflow,
} from "lucide-react";
import { useCallback, useEffect, useState } from "react";
import { useTranslation } from "react-i18next";
import {
  cancelPipelineBackfill,
  dispatchOrchestrationEvents,
  getOrchestrationGraph,
  listOrchestrationEvents,
  listPipelineBackfills,
  planPipelineBackfill,
  resumePipelineBackfill,
  runPipelineBackfill,
  type SessionConfig,
} from "../api";
import {
  Badge,
  Button,
  Callout,
  Card,
  CardBody,
  CardHeader,
  EmptyState,
  FieldLabel,
  Input,
  Modal,
  Select,
  useToast,
  type BadgeTone,
} from "../design-system";
import { translateApiError } from "../i18n/ontology";
import type {
  BackfillJobRecord,
  BackfillPlan,
  DatasetRecord,
  OrchestrationEventRecord,
  OrchestrationGraph,
  PipelineDefinition,
} from "../types";

interface Props {
  session: SessionConfig;
  datasets: DatasetRecord[];
  pipelines: PipelineDefinition[];
}

function statusBadgeTone(status: string): BadgeTone {
  switch (status.toUpperCase()) {
    case "DISPATCHED":
    case "SUCCEEDED":
      return "green";
    case "PENDING":
    case "PLANNED":
    case "RUNNING":
      return "blue";
    case "SKIPPED_COOLDOWN":
    case "SKIPPED_MAX_DEPTH":
    case "CANCELLED":
      return "amber";
    case "SKIPPED_CIRCUIT_OPEN":
    case "FAILED":
      return "red";
    default:
      return "neutral";
  }
}

export function DatasetOrchestrationPanel({ session, datasets, pipelines }: Props) {
  const { t } = useTranslation();
  const { toast } = useToast();

  const [graph, setGraph] = useState<OrchestrationGraph | null>(null);
  const [events, setEvents] = useState<OrchestrationEventRecord[]>([]);
  const [backfills, setBackfills] = useState<BackfillJobRecord[]>([]);
  const [loading, setLoading] = useState(false);
  const [dispatching, setDispatching] = useState(false);
  const [err, setErr] = useState("");

  // Backfill modal state
  const [bfOpen, setBfOpen] = useState(false);
  const [bfRootDataset, setBfRootDataset] = useState("");
  const [bfTargetPipeline, setBfTargetPipeline] = useState("");
  const [bfFromSnap, setBfFromSnap] = useState("");
  const [bfToSnap, setBfToSnap] = useState("");
  const [bfPlan, setBfPlan] = useState<BackfillPlan | null>(null);
  const [bfBusy, setBfBusy] = useState(false);
  const [bfErr, setBfErr] = useState("");

  const loadAll = useCallback(async () => {
    setLoading(true);
    setErr("");
    try {
      const [g, evs, bfs] = await Promise.all([
        getOrchestrationGraph(session),
        listOrchestrationEvents(session, { limit: 50 }),
        listPipelineBackfills(session, 30),
      ]);
      setGraph(g);
      setEvents(evs);
      setBackfills(bfs);
    } catch (e) {
      setErr(translateApiError(e, t));
    } finally {
      setLoading(false);
    }
  }, [session, t]);

  useEffect(() => {
    void loadAll();
  }, [loadAll]);

  const statusLabel = (st: string) => {
    switch (st.toUpperCase()) {
      case "PENDING":
        return t("orchestration.statusPending");
      case "DISPATCHED":
        return t("orchestration.statusDispatched");
      case "SKIPPED_COOLDOWN":
        return t("orchestration.statusSkippedCooldown");
      case "SKIPPED_MAX_DEPTH":
        return t("orchestration.statusSkippedMaxDepth");
      case "FAILED":
        return t("orchestration.statusFailed");
      case "RUNNING":
        return t("orchestration.statusRunning");
      case "SUCCEEDED":
        return t("orchestration.statusSucceeded");
      case "CANCELLED":
        return t("orchestration.statusCancelled");
      case "PLANNED":
        return t("orchestration.statusPlanned");
      case "ACTIVE":
        return t("orchestration.statusActive");
      case "PAUSED":
        return t("orchestration.statusPaused");
      case "DRAFT":
        return t("orchestration.statusDraft");
      default:
        return st;
    }
  };

  const kindLabel = (k: string) => {
    switch (k.toUpperCase()) {
      case "DATASET":
        return t("orchestration.nodeKindDataset");
      case "PIPELINE":
        return t("orchestration.nodeKindPipeline");
      case "OBJECT_TYPE":
        return t("orchestration.nodeKindObjectType");
      case "MATERIALIZATION":
        return t("orchestration.nodeKindMaterialization");
      default:
        return k;
    }
  };

  const handleDispatchNow = async () => {
    setDispatching(true);
    try {
      const res = await dispatchOrchestrationEvents(session);
      toast(t("orchestration.toastDispatched", { count: res.dispatched }), { tone: "success" });
      await loadAll();
    } catch (e) {
      toast(translateApiError(e, t), { tone: "danger" });
    } finally {
      setDispatching(false);
    }
  };

  const handlePreviewBackfill = async () => {
    setBfBusy(true);
    setBfErr("");
    try {
      const p = await planPipelineBackfill(session, {
        rootDataset: bfRootDataset.trim() || undefined,
        targetPipelineId: bfTargetPipeline.trim() || undefined,
        fromSnapshotId: bfFromSnap.trim() || undefined,
        toSnapshotId: bfToSnap.trim() || undefined,
      });
      setBfPlan(p);
    } catch (e) {
      setBfErr(translateApiError(e, t));
    } finally {
      setBfBusy(false);
    }
  };

  const handleRunBackfill = async () => {
    setBfBusy(true);
    setBfErr("");
    try {
      const job = await runPipelineBackfill(session, {
        rootDataset: bfRootDataset.trim() || undefined,
        targetPipelineId: bfTargetPipeline.trim() || undefined,
        fromSnapshotId: bfFromSnap.trim() || undefined,
        toSnapshotId: bfToSnap.trim() || undefined,
      });
      toast(t("orchestration.toastBackfillStarted", { status: statusLabel(job.status) }), {
        tone: job.status === "FAILED" ? "warning" : "success",
      });
      setBfOpen(false);
      setBfPlan(null);
      await loadAll();
    } catch (e) {
      setBfErr(translateApiError(e, t));
    } finally {
      setBfBusy(false);
    }
  };

  const handleCancelBackfill = async (jobId: string) => {
    try {
      await cancelPipelineBackfill(session, jobId);
      toast(t("orchestration.toastBackfillCancelled"), { tone: "warning" });
      await loadAll();
    } catch (e) {
      toast(translateApiError(e, t), { tone: "danger" });
    }
  };

  const handleResumeBackfill = async (jobId: string) => {
    try {
      await resumePipelineBackfill(session, jobId);
      toast(t("orchestration.toastBackfillResumed"), { tone: "success" });
      await loadAll();
    } catch (e) {
      toast(translateApiError(e, t), { tone: "danger" });
    }
  };

  const datasetNames = Array.from(
    new Set([
      ...datasets.map((d) => d.name),
      ...(graph?.nodes.filter((n) => n.kind === "DATASET").map((n) => n.name) ?? []),
    ]),
  ).sort();

  return (
    <div className="space-y-4" data-testid="dataset-orchestration-panel">
      {/* Header Toolbar */}
      <Card>
        <CardBody className="py-3.5 flex flex-wrap items-center justify-between gap-3">
          <div className="min-w-0">
            <div className="flex items-center gap-2 flex-wrap">
              <GitBranch size={16} style={{ color: "var(--accent)" }} />
              <h3 className="text-[15px] font-semibold m-0" style={{ color: "var(--text-primary)" }}>
                {t("orchestration.pageTitle")}
              </h3>
              <Badge tone="blue" mono>
                {t("orchestration.maxCascadeDepth", { depth: graph?.maxCascadeDepth ?? 8 })}
              </Badge>
            </div>
            <p className="text-[12px] mt-1 mb-0" style={{ color: "var(--text-muted)" }}>
              {t("orchestration.pageSubtitle")}
            </p>
          </div>
          <div className="flex items-center gap-2 flex-wrap">
            <Button size="sm" icon={<RefreshCw size={13} />} loading={loading} onClick={() => void loadAll()}>
              {t("common.refresh")}
            </Button>
            <Button
              size="sm"
              icon={<Play size={13} />}
              loading={dispatching}
              onClick={() => void handleDispatchNow()}
              data-testid="orchestration-dispatch-btn"
            >
              {t("orchestration.btnDispatchNow")}
            </Button>
            <Button
              size="sm"
              variant="primary"
              icon={<History size={13} />}
              onClick={() => {
                setBfPlan(null);
                setBfErr("");
                if (!bfRootDataset && datasetNames.length > 0) setBfRootDataset(datasetNames[0]);
                setBfOpen(true);
              }}
              data-testid="orchestration-open-backfill-btn"
            >
              {t("orchestration.btnOpenBackfill")}
            </Button>
          </div>
        </CardBody>
      </Card>

      {err && <Callout tone="danger">{err}</Callout>}

      {/* Cross-Asset Orchestration DAG Overview */}
      <Card data-testid="orchestration-graph-card">
        <CardHeader
          title={
            <>
              <Layers size={14} style={{ color: "var(--accent)" }} />
              {t("orchestration.graphTitle")}
            </>
          }
          action={
            <Badge mono>
              {t("liveReports.graphNodesEdges", {
                nodes: graph?.nodes.length ?? 0,
                edges: graph?.edges.length ?? 0,
              })}
            </Badge>
          }
        />
        <CardBody className="space-y-3">
          {!graph || graph.nodes.length === 0 ? (
            <EmptyState
              icon={<Database size={18} style={{ color: "var(--text-muted)" }} />}
              title={t("orchestration.graphTitle")}
              description={t("orchestration.graphEmpty")}
            />
          ) : (
            <>
              <div className="grid grid-cols-1 md:grid-cols-2 lg:grid-cols-4 gap-2.5">
                {graph.nodes.map((n) => (
                  <div
                    key={n.id}
                    className="rounded-lg border p-2.5 space-y-1.5"
                    style={{ borderColor: "var(--border-subtle)", background: "var(--bg-surface-muted)" }}
                  >
                    <div className="flex items-center justify-between gap-1.5">
                      <Badge tone={n.kind === "DATASET" ? "blue" : n.kind === "PIPELINE" ? "ai" : n.kind === "MATERIALIZATION" ? "green" : "neutral"}>
                        {kindLabel(n.kind)}
                      </Badge>
                      {n.status && <Badge tone={n.status === "ACTIVE" ? "green" : "neutral"}>{statusLabel(n.status)}</Badge>}
                    </div>
                    <div className="text-[12.5px] font-semibold truncate" title={n.label || n.name}>
                      {n.label || n.name}
                    </div>
                    <div className="text-[11px] font-mono-num flex flex-wrap gap-1.5" style={{ color: "var(--text-muted)" }}>
                      {n.lastSnapshotId ? <span>{t("orchestration.nodeSnapshot", { id: n.lastSnapshotId })}</span> : null}
                      {n.cooldownSeconds ? <span>{t("orchestration.nodeCooldown", { seconds: n.cooldownSeconds })}</span> : null}
                    </div>
                  </div>
                ))}
              </div>

              {graph.edges.length > 0 && (
                <div className="flex flex-wrap gap-1.5 pt-1">
                  {graph.edges.map((e, i) => (
                    <span
                      key={`${e.from}-${e.to}-${i}`}
                      className="inline-flex items-center gap-1 rounded-md border px-2 py-0.5 text-[11px] font-mono-num"
                      style={{ borderColor: "var(--border-subtle)", background: "var(--bg-surface)", color: "var(--text-secondary)" }}
                    >
                      <span>{e.from}</span>
                      <ArrowRight size={11} style={{ color: "var(--accent)" }} />
                      <span>{e.to}</span>
                    </span>
                  ))}
                </div>
              )}
            </>
          )}
        </CardBody>
      </Card>

      <div className="space-y-4">
        {/* Idempotent Cascade Event Ledger */}
        <Card data-testid="orchestration-events-card">
          <CardHeader
            title={
              <>
                <Workflow size={14} style={{ color: "var(--accent)" }} />
                {t("orchestration.eventsTitle")}
              </>
            }
            action={<Badge mono>{events.length}</Badge>}
          />
          <CardBody>
            {events.length === 0 ? (
              <EmptyState
                icon={<Workflow size={18} style={{ color: "var(--text-muted)" }} />}
                title={t("orchestration.eventsTitle")}
                description={t("orchestration.eventsEmpty")}
              />
            ) : (
              <div className="overflow-x-auto rounded-lg border" style={{ borderColor: "var(--border-subtle)" }}>
                <table className="w-full text-[12px]">
                  <thead>
                    <tr className="border-b text-left" style={{ background: "var(--bg-surface-muted)", borderColor: "var(--border-subtle)" }}>
                      <th className="px-3 py-2 whitespace-nowrap">{t("orchestration.colUpstream")}</th>
                      <th className="px-3 py-2 whitespace-nowrap">{t("orchestration.colTarget")}</th>
                      <th className="px-3 py-2 whitespace-nowrap">{t("orchestration.colDepth")}</th>
                      <th className="px-3 py-2 whitespace-nowrap">{t("orchestration.colStatus")}</th>
                      <th className="px-3 py-2 whitespace-nowrap">{t("orchestration.colRunId")}</th>
                    </tr>
                  </thead>
                  <tbody>
                    {events.map((ev) => (
                      <tr key={ev.id} className="border-b last:border-b-0" style={{ borderColor: "var(--border-subtle)" }}>
                        <td className="px-3 py-2 font-mono-num text-[11.5px] whitespace-nowrap">
                          {ev.upstreamDataset} #{ev.upstreamSnapshotId}
                        </td>
                        <td className="px-3 py-2 whitespace-nowrap">
                          <span className="font-medium">{ev.targetName || ev.targetId}</span>
                        </td>
                        <td className="px-3 py-2 font-mono-num whitespace-nowrap">{ev.cascadeDepth}</td>
                        <td className="px-3 py-2 whitespace-nowrap">
                          <Badge tone={statusBadgeTone(ev.status)}>{statusLabel(ev.status)}</Badge>
                        </td>
                        <td className="px-3 py-2 font-mono-num text-[11.5px]" title={ev.triggeredRunId || ev.reason}>
                          {ev.triggeredRunId || ev.reason || "—"}
                        </td>
                      </tr>
                    ))}
                  </tbody>
                </table>
              </div>
            )}
          </CardBody>
        </Card>

        {/* Controlled Topological Backfill Jobs */}
        <Card data-testid="orchestration-backfills-card">
          <CardHeader
            title={
              <>
                <History size={14} style={{ color: "var(--ai)" }} />
                {t("orchestration.backfillTitle")}
              </>
            }
            action={<Badge mono>{backfills.length}</Badge>}
          />
          <CardBody className="space-y-2.5">
            {backfills.length === 0 ? (
              <EmptyState
                icon={<History size={18} style={{ color: "var(--text-muted)" }} />}
                title={t("orchestration.backfillTitle")}
                description={t("orchestration.backfillEmpty")}
              />
            ) : (
              backfills.map((bf) => (
                <div
                  key={bf.id}
                  className="rounded-lg border p-3 space-y-2"
                  style={{ borderColor: "var(--border-subtle)", background: "var(--bg-surface-muted)" }}
                >
                  <div className="flex items-center justify-between gap-2 flex-wrap">
                    <div className="flex items-center gap-2">
                      <span className="font-mono-num text-[12px] font-semibold">{bf.id}</span>
                      <Badge tone={statusBadgeTone(bf.status)}>{statusLabel(bf.status)}</Badge>
                      <Badge tone="neutral" mono>
                        {bf.progressPct}%
                      </Badge>
                    </div>
                    <div className="flex items-center gap-1.5">
                      {(bf.status === "RUNNING" || bf.status === "PLANNED") && (
                        <Button size="xs" variant="danger" icon={<Square size={10} />} onClick={() => void handleCancelBackfill(bf.id)}>
                          {t("orchestration.btnCancelBackfill")}
                        </Button>
                      )}
                      {bf.status === "FAILED" && (
                        <Button size="xs" variant="primary" icon={<RotateCcw size={10} />} onClick={() => void handleResumeBackfill(bf.id)}>
                          {t("orchestration.btnResumeBackfill")}
                        </Button>
                      )}
                    </div>
                  </div>
                  <div className="text-[11.5px]" style={{ color: "var(--text-secondary)" }}>
                    {bf.rootDataset ? `${t("orchestration.nodeKindDataset")}: ${bf.rootDataset}` : bf.targetPipelineId}
                    {" · "}
                    {bf.completedNodes.length}/{bf.planNodes.length}
                  </div>
                  {bf.errorMessage && (
                    <div className="text-[11px]" style={{ color: "var(--danger-text)" }}>
                      {bf.errorMessage}
                    </div>
                  )}
                </div>
              ))
            )}
          </CardBody>
        </Card>
      </div>

      {/* Backfill Plan & Run Modal */}
      <Modal
        open={bfOpen}
        onClose={() => setBfOpen(false)}
        title={t("orchestration.backfillModalTitle")}
      >
        <div className="space-y-3" data-testid="backfill-modal-body">
          <div className="grid grid-cols-1 sm:grid-cols-2 gap-3">
            <div>
              <FieldLabel>{t("orchestration.backfillRootDataset")}</FieldLabel>
              <Select
                className="w-full"
                value={bfRootDataset}
                onChange={(e) => {
                  setBfRootDataset(e.target.value);
                  if (e.target.value) setBfTargetPipeline("");
                }}
                data-testid="backfill-root-dataset-select"
              >
                <option value="">—</option>
                {datasetNames.map((dn) => (
                  <option key={dn} value={dn}>
                    {dn}
                  </option>
                ))}
              </Select>
            </div>
            <div>
              <FieldLabel>{t("orchestration.backfillTargetPipeline")}</FieldLabel>
              <Select
                className="w-full"
                value={bfTargetPipeline}
                onChange={(e) => {
                  setBfTargetPipeline(e.target.value);
                  if (e.target.value) setBfRootDataset("");
                }}
                data-testid="backfill-target-pipeline-select"
              >
                <option value="">—</option>
                {pipelines.map((p) => (
                  <option key={p.id} value={p.id}>
                    {p.displayName || p.apiName}
                  </option>
                ))}
              </Select>
            </div>
          </div>

          <div className="grid grid-cols-2 gap-3">
            <div>
              <FieldLabel>{t("orchestration.backfillFromSnapshot")}</FieldLabel>
              <Input
                className="w-full"
                value={bfFromSnap}
                onChange={(e) => setBfFromSnap(e.target.value)}
                placeholder="1001"
              />
            </div>
            <div>
              <FieldLabel>{t("orchestration.backfillToSnapshot")}</FieldLabel>
              <Input
                className="w-full"
                value={bfToSnap}
                onChange={(e) => setBfToSnap(e.target.value)}
                placeholder="1005"
              />
            </div>
          </div>

          {bfErr && <Callout tone="danger">{bfErr}</Callout>}

          {bfPlan && (
            <div
              className="rounded-lg border p-3 space-y-2"
              style={{ borderColor: "var(--border-subtle)", background: "var(--bg-surface-muted)" }}
              data-testid="backfill-plan-preview"
            >
              <div className="text-[12px] font-semibold">
                {t("orchestration.planSummary", { count: bfPlan.estimatedTasks })}
              </div>
              <div className="space-y-1">
                {bfPlan.nodes.map((n) => (
                  <div key={`${n.targetKind}-${n.targetId}`} className="flex items-center gap-2 text-[12px]">
                    <Badge tone="blue" mono>
                      #{n.order}
                    </Badge>
                    <Badge tone="neutral">{kindLabel(n.targetKind)}</Badge>
                    <span className="font-medium">{n.targetName}</span>
                  </div>
                ))}
              </div>
            </div>
          )}

          <div className="flex justify-end gap-2 pt-2">
            <Button size="sm" onClick={() => setBfOpen(false)}>
              {t("common.cancel")}
            </Button>
            <Button
              size="sm"
              loading={bfBusy}
              disabled={!bfRootDataset && !bfTargetPipeline}
              onClick={() => void handlePreviewBackfill()}
              data-testid="backfill-preview-plan-btn"
            >
              {t("orchestration.btnPreviewPlan")}
            </Button>
            <Button
              size="sm"
              variant="primary"
              loading={bfBusy}
              disabled={!bfRootDataset && !bfTargetPipeline}
              onClick={() => void handleRunBackfill()}
              data-testid="backfill-run-btn"
            >
              {t("orchestration.btnStartBackfill")}
            </Button>
          </div>
        </div>
      </Modal>
    </div>
  );
}
