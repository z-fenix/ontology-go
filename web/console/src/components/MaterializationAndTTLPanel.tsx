import { Archive, ArrowRight, Database, Lock, Pause, Play, Plus, RefreshCw, Trash2, Webhook } from "lucide-react";
import { useCallback, useEffect, useMemo, useState } from "react";
import { useTranslation } from "react-i18next";
import {
  deleteMaterialization,
  listMaterializationRuns,
  listMaterializations,
  listPushIngestReceipts,
  runMaterialization,
  runObjectTypeTTLArchive,
  upsertMaterialization,
  type SessionConfig,
} from "../api";
import {
  Badge,
  Button,
  Card,
  CardBody,
  CardHeader,
  EmptyState,
  FieldLabel,
  Input,
  Modal,
  Select,
  Spinner,
  useToast,
} from "../design-system";
import { translateApiError } from "../i18n/ontology";
import type { CompiledOntology, MaterializationJob, MaterializationRun, PushIngestReceipt } from "../types";

interface MaterializationAndTTLPanelProps {
  session: SessionConfig;
  ontology?: CompiledOntology;
  onDatasetsChanged?: () => void;
}

export function MaterializationAndTTLPanel({
  session,
  ontology,
  onDatasetsChanged,
}: MaterializationAndTTLPanelProps) {
  const { t } = useTranslation();
  const { toast } = useToast();

  const [jobs, setJobs] = useState<MaterializationJob[]>([]);
  const [runs, setRuns] = useState<MaterializationRun[]>([]);
  const [receipts, setReceipts] = useState<PushIngestReceipt[]>([]);
  const [loading, setLoading] = useState(false);
  const [busyId, setBusyId] = useState<string>("");

  const [modalOpen, setModalOpen] = useState(false);
  const [formObjectType, setFormObjectType] = useState("");
  const [formDataset, setFormDataset] = useState("");
  const [formMode, setFormMode] = useState<"INCREMENTAL" | "FULL">("INCREMENTAL");
  const [formCron, setFormCron] = useState("");
  const [formIncludeSensitive, setFormIncludeSensitive] = useState(false);
  const [formIncludeSystemCols, setFormIncludeSystemCols] = useState(true);
  const [saving, setSaving] = useState(false);

  const objectTypes = useMemo(() => {
    return Object.values(ontology?.objectTypes ?? {})
      .filter((ot) => ot && !ot.virtual)
      .sort((a, b) => a.apiName.localeCompare(b.apiName));
  }, [ontology]);

  const retentionObjectTypes = useMemo(() => {
    return objectTypes.filter((ot) => ot.retention && ot.retention.ttlDays > 0 && ot.retention.archiveDataset);
  }, [objectTypes]);

  const loadAll = useCallback(async () => {
    setLoading(true);
    try {
      const [j, r, p] = await Promise.all([
        listMaterializations(session).catch(() => []),
        listMaterializationRuns(session, { limit: 50 }).catch(() => []),
        listPushIngestReceipts(session, { limit: 30 }).catch(() => []),
      ]);
      setJobs(j);
      setRuns(r);
      setReceipts(p);
    } finally {
      setLoading(false);
    }
  }, [session]);

  useEffect(() => {
    void loadAll();
  }, [loadAll]);

  const openCreateModal = () => {
    const firstOT = objectTypes[0]?.apiName ?? "";
    setFormObjectType(firstOT);
    setFormDataset(firstOT ? `${firstOT.toLowerCase()}_lake` : "");
    setFormMode("INCREMENTAL");
    setFormCron("");
    setFormIncludeSensitive(false);
    setFormIncludeSystemCols(true);
    setModalOpen(true);
  };

  const handleSaveJob = async () => {
    if (!formObjectType.trim() || !formDataset.trim()) return;
    setSaving(true);
    try {
      await upsertMaterialization(session, {
        objectType: formObjectType.trim(),
        datasetName: formDataset.trim(),
        mode: formMode,
        scheduleCron: formCron.trim(),
        includeSensitive: formIncludeSensitive,
        includeSystemCols: formIncludeSystemCols,
        status: "ACTIVE",
      });
      setModalOpen(false);
      await loadAll();
      toast(t("materialization.toastSaved"), { tone: "success" });
    } catch (e) {
      toast(t("materialization.toastError"), { tone: "danger", detail: translateApiError(e, t) });
    } finally {
      setSaving(false);
    }
  };

  const handleRunJob = async (job: MaterializationJob) => {
    setBusyId(job.id);
    try {
      const res = await runMaterialization(session, job.id);
      await loadAll();
      onDatasetsChanged?.();
      toast(
        t("materialization.toastRunSuccess", {
          exported: res.exportedRows,
          snapshot: res.snapshotId,
        }),
        { tone: "success" },
      );
    } catch (e) {
      toast(t("materialization.toastError"), { tone: "danger", detail: translateApiError(e, t) });
    } finally {
      setBusyId("");
    }
  };

  const handleToggleJob = async (job: MaterializationJob) => {
    setBusyId(job.id);
    try {
      await upsertMaterialization(session, {
        id: job.id,
        objectType: job.objectType,
        datasetName: job.datasetName,
        mode: job.mode === "FULL" ? "FULL" : "INCREMENTAL",
        scheduleCron: job.scheduleCron,
        includeSensitive: job.includeSensitive,
        includeSystemCols: job.includeSystemCols,
        status: job.status === "ACTIVE" ? "PAUSED" : "ACTIVE",
      });
      await loadAll();
    } catch (e) {
      toast(t("materialization.toastError"), { tone: "danger", detail: translateApiError(e, t) });
    } finally {
      setBusyId("");
    }
  };

  const handleDeleteJob = async (job: MaterializationJob) => {
    setBusyId(job.id);
    try {
      await deleteMaterialization(session, job.id);
      await loadAll();
      toast(t("materialization.toastDeleted"), { tone: "success" });
    } catch (e) {
      toast(t("materialization.toastError"), { tone: "danger", detail: translateApiError(e, t) });
    } finally {
      setBusyId("");
    }
  };

  const handleRunTTL = async (objectType: string) => {
    setBusyId(`ttl:${objectType}`);
    try {
      const res = await runObjectTypeTTLArchive(session, objectType);
      await loadAll();
      onDatasetsChanged?.();
      toast(
        t("materialization.toastTTLSuccess", {
          exported: res.exportedRows,
          pruned: res.prunedRows,
          skippedRef: res.skippedReferencedRows,
        }),
        { tone: "success" },
      );
    } catch (e) {
      toast(t("materialization.toastError"), { tone: "danger", detail: translateApiError(e, t) });
    } finally {
      setBusyId("");
    }
  };

  return (
    <div className="flex flex-col gap-4" data-testid="materialization-ttl-panel">
      {/* Section 1: Ontology -> Iceberg Materialization Jobs */}
      <Card>
        <CardHeader
          title={
            <span className="flex items-center gap-2">
              <Database size={14} style={{ color: "var(--accent)" }} />
              {t("materialization.jobsTitle", { count: jobs.length })}
            </span>
          }
          subtitle={t("materialization.jobsSubtitle")}
          action={
            <div className="flex items-center gap-2">
              <Button size="xs" icon={<RefreshCw size={12} />} onClick={() => void loadAll()} />
              <Button
                size="xs"
                variant="primary"
                icon={<Plus size={12} />}
                onClick={openCreateModal}
                data-testid="mat-create-btn"
              >
                {t("materialization.btnNewJob")}
              </Button>
            </div>
          }
        />
        <CardBody>
          {loading ? (
            <Spinner />
          ) : jobs.length === 0 ? (
            <EmptyState
              icon={<Database size={22} />}
              title={t("materialization.emptyJobsTitle")}
              description={t("materialization.emptyJobsDesc")}
            />
          ) : (
            <div className="grid grid-cols-1 md:grid-cols-2 gap-3">
              {jobs.map((job) => (
                <div
                  key={job.id}
                  className="rounded-lg border p-3 flex flex-col gap-2"
                  style={{ borderColor: "var(--border-subtle)", background: "var(--bg-subtle)" }}
                  data-testid={`mat-job-${job.datasetName}`}
                >
                  <div className="flex items-center justify-between gap-2 flex-wrap">
                    <div className="flex items-center gap-1.5 font-semibold text-[13px]">
                      <span className="font-mono">{job.objectType}</span>
                      <ArrowRight size={12} style={{ color: "var(--text-muted)" }} />
                      <span className="font-mono" style={{ color: "var(--accent-text)" }}>
                        {job.datasetName}
                      </span>
                    </div>
                    <div className="flex items-center gap-1">
                      <Badge tone={job.status === "ACTIVE" ? "green" : "neutral"}>
                        {job.status === "ACTIVE"
                          ? t("materialization.statusActive")
                          : t("materialization.statusPaused")}
                      </Badge>
                      <Badge tone="blue">
                        {job.mode === "FULL"
                          ? t("materialization.modeFull")
                          : t("materialization.modeIncremental")}
                      </Badge>
                    </div>
                  </div>
                  <div className="flex items-center gap-2 flex-wrap text-[11.5px]" style={{ color: "var(--text-muted)" }}>
                    <span>
                      {job.includeSensitive
                        ? t("materialization.sensitiveIncluded")
                        : t("materialization.sensitiveStripped")}
                    </span>
                    {job.scheduleCron && (
                      <Badge tone="neutral" mono>
                        Cron: {job.scheduleCron}
                      </Badge>
                    )}
                    {job.lastSnapshotId && job.lastSnapshotId !== "0" && (
                      <Badge tone="blue" mono>
                        #{String(job.lastSnapshotId).slice(-8)} · {job.lastRowCount}
                      </Badge>
                    )}
                  </div>
                  {job.lastError && (
                    <div className="text-[11px]" style={{ color: "var(--danger-text)" }}>
                      {job.lastError}
                    </div>
                  )}
                  <div className="flex items-center justify-end gap-1.5 pt-1">
                    <Button
                      size="xs"
                      variant="primary"
                      icon={<Play size={11} />}
                      loading={busyId === job.id}
                      onClick={() => void handleRunJob(job)}
                      data-testid={`mat-run-${job.datasetName}`}
                    >
                      {t("materialization.btnRunNow")}
                    </Button>
                    <Button
                      size="xs"
                      icon={job.status === "ACTIVE" ? <Pause size={11} /> : <Play size={11} />}
                      onClick={() => void handleToggleJob(job)}
                    >
                      {job.status === "ACTIVE" ? t("materialization.btnPause") : t("materialization.btnResume")}
                    </Button>
                    <Button
                      size="xs"
                      variant="ghost"
                      icon={<Trash2 size={11} />}
                      onClick={() => void handleDeleteJob(job)}
                    >
                      {t("materialization.btnDelete")}
                    </Button>
                  </div>
                </div>
              ))}
            </div>
          )}
        </CardBody>
      </Card>

      {/* Section 2: Declarative Object TTL Cold Archiving */}
      <Card>
        <CardHeader
          title={
            <span className="flex items-center gap-2">
              <Archive size={14} style={{ color: "var(--warning-text)" }} />
              {t("materialization.ttlTitle", { count: retentionObjectTypes.length })}
            </span>
          }
          subtitle={t("materialization.ttlSubtitle")}
        />
        <CardBody>
          {retentionObjectTypes.length === 0 ? (
            <EmptyState
              icon={<Archive size={22} />}
              title={t("materialization.emptyTTLTitle")}
              description={t("materialization.emptyTTLDesc")}
            />
          ) : (
            <div className="grid grid-cols-1 md:grid-cols-2 gap-3">
              {retentionObjectTypes.map((ot) => (
                <div
                  key={ot.apiName}
                  className="rounded-lg border p-3 flex items-center justify-between gap-3"
                  style={{ borderColor: "var(--border-subtle)", background: "var(--bg-subtle)" }}
                >
                  <div className="min-w-0">
                    <div className="font-mono font-semibold text-[13px]">{ot.apiName}</div>
                    <div className="text-[11.5px] mt-0.5" style={{ color: "var(--text-muted)" }}>
                      {t("semanticLifecycle.retentionSummary", {
                        days: ot.retention!.ttlDays,
                        dataset: ot.retention!.archiveDataset,
                        mode:
                          ot.retention!.mode === "HARD_DELETE"
                            ? t("semanticLifecycle.retentionModeHard")
                            : t("semanticLifecycle.retentionModeSoft"),
                      })}
                    </div>
                  </div>
                  <Button
                    size="xs"
                    variant="primary"
                    icon={<Archive size={11} />}
                    loading={busyId === `ttl:${ot.apiName}`}
                    onClick={() => void handleRunTTL(ot.apiName)}
                    data-testid={`ttl-run-${ot.apiName}`}
                  >
                    {t("materialization.btnRunTTL")}
                  </Button>
                </div>
              ))}
            </div>
          )}
        </CardBody>
      </Card>

      {/* Section 3: Immutable Execution Ledger */}
      <Card className="overflow-hidden">
        <CardHeader title={t("materialization.runsTitle", { count: runs.length })} />
        <div className="overflow-x-auto">
          {runs.length === 0 ? (
            <div className="p-4 text-[12px]" style={{ color: "var(--text-muted)" }}>
              {t("materialization.emptyRuns")}
            </div>
          ) : (
            <table className="console-table">
              <thead>
                <tr>
                  <th>{t("materialization.colKind")}</th>
                  <th>{t("materialization.colTarget")}</th>
                  <th>{t("materialization.colSnapshot")}</th>
                  <th>{t("materialization.colCounts")}</th>
                  <th>{t("materialization.colMarkings")}</th>
                  <th>{t("materialization.colStatus")}</th>
                  <th>{t("materialization.colTime")}</th>
                </tr>
              </thead>
              <tbody>
                {runs.map((r) => (
                  <tr key={r.id}>
                    <td>
                      <Badge tone={r.kind === "TTL_ARCHIVE" ? "amber" : "blue"}>
                        {r.kind === "TTL_ARCHIVE"
                          ? t("materialization.kindTTL")
                          : t("materialization.kindMaterialize")}
                      </Badge>
                    </td>
                    <td className="font-mono text-[12px]">
                      {r.objectType} → {r.datasetName}
                    </td>
                    <td className="font-mono text-[12px]">
                      {r.snapshotId && r.snapshotId !== "0" ? `#${String(r.snapshotId).slice(-8)}` : "—"}
                    </td>
                    <td className="font-mono text-[12px]">
                      {r.exportedRows} / {r.prunedRows} / {r.skippedReferencedRows + r.skippedActiveRows}
                    </td>
                    <td>
                      <div className="flex items-center gap-1 flex-wrap">
                        {(r.markingsInherited ?? []).length > 0 ? (
                          r.markingsInherited.map((m) => (
                            <Badge key={m} tone="amber" mono>
                              <Lock size={9} className="inline mr-0.5" />
                              {m}
                            </Badge>
                          ))
                        ) : (
                          <span style={{ color: "var(--text-faint)" }}>—</span>
                        )}
                      </div>
                    </td>
                    <td>
                      <Badge
                        tone={
                          r.status === "SUCCEEDED" ? "green" : r.status === "FAILED" ? "red" : "blue"
                        }
                        title={r.errorMessage}
                      >
                        {r.status === "SUCCEEDED"
                          ? t("materialization.statusSucceeded")
                          : r.status === "FAILED"
                            ? t("materialization.statusFailed")
                            : t("materialization.statusRunning")}
                      </Badge>
                    </td>
                    <td className="font-mono text-[11.5px]" style={{ color: "var(--text-muted)" }}>
                      {new Date(r.startedAt).toLocaleString()}
                    </td>
                  </tr>
                ))}
              </tbody>
            </table>
          )}
        </div>
      </Card>

      {/* Section 4: Webhook Push Ingest Receipts */}
      <Card className="overflow-hidden">
        <CardHeader
          title={
            <span className="flex items-center gap-2">
              <Webhook size={14} style={{ color: "var(--accent)" }} />
              {t("materialization.pushTitle", { count: receipts.length })}
            </span>
          }
          subtitle={t("materialization.pushSubtitle")}
        />
        <div className="overflow-x-auto">
          {receipts.length === 0 ? (
            <div className="p-4 text-[12px]" style={{ color: "var(--text-muted)" }}>
              {t("materialization.emptyPush")}
            </div>
          ) : (
            <table className="console-table">
              <thead>
                <tr>
                  <th>{t("materialization.colIdemKey")}</th>
                  <th>{t("materialization.fieldObjectType")}</th>
                  <th>{t("materialization.colConnector")}</th>
                  <th>{t("materialization.colPushStats")}</th>
                  <th>{t("materialization.colTime")}</th>
                </tr>
              </thead>
              <tbody>
                {receipts.map((rec) => (
                  <tr key={rec.id}>
                    <td className="font-mono text-[12px]">{rec.idempotencyKey}</td>
                    <td className="font-mono text-[12px]">{rec.objectType}</td>
                    <td className="font-mono text-[12px]">{rec.connector}</td>
                    <td className="font-mono text-[12px]">
                      {rec.acceptedRows} / +{rec.insertedRows} / ~{rec.updatedRows} / ={rec.unchangedRows}
                    </td>
                    <td className="font-mono text-[11.5px]" style={{ color: "var(--text-muted)" }}>
                      {new Date(rec.receivedAt).toLocaleString()}
                    </td>
                  </tr>
                ))}
              </tbody>
            </table>
          )}
        </div>
      </Card>

      {/* Create Materialization Job Modal */}
      <Modal
        open={modalOpen}
        onClose={() => setModalOpen(false)}
        title={t("materialization.modalTitle")}
        footer={
          <div className="flex justify-end gap-2">
            <Button onClick={() => setModalOpen(false)}>{t("common.cancel")}</Button>
            <Button
              variant="primary"
              loading={saving}
              disabled={!formObjectType.trim() || !formDataset.trim()}
              onClick={() => void handleSaveJob()}
              data-testid="mat-save-btn"
            >
              {t("materialization.btnSaveJob")}
            </Button>
          </div>
        }
      >
        <div className="flex flex-col gap-3">
          <div>
            <FieldLabel>{t("materialization.fieldObjectType")}</FieldLabel>
            {objectTypes.length > 0 ? (
              <Select
                value={formObjectType}
                onChange={(e) => setFormObjectType(e.target.value)}
                data-testid="mat-object-type-select"
              >
                {objectTypes.map((ot) => (
                  <option key={ot.apiName} value={ot.apiName}>
                    {ot.apiName}
                  </option>
                ))}
              </Select>
            ) : (
              <Input value={formObjectType} onChange={(e) => setFormObjectType(e.target.value)} />
            )}
          </div>
          <div>
            <FieldLabel>{t("materialization.fieldDataset")}</FieldLabel>
            <Input
              value={formDataset}
              onChange={(e) => setFormDataset(e.target.value)}
              placeholder={t("materialization.fieldDatasetPlaceholder")}
              data-testid="mat-dataset-input"
            />
          </div>
          <div className="grid grid-cols-2 gap-3">
            <div>
              <FieldLabel>{t("materialization.fieldMode")}</FieldLabel>
              <Select
                value={formMode}
                onChange={(e) => setFormMode(e.target.value === "FULL" ? "FULL" : "INCREMENTAL")}
              >
                <option value="INCREMENTAL">{t("materialization.modeIncremental")}</option>
                <option value="FULL">{t("materialization.modeFull")}</option>
              </Select>
            </div>
            <div>
              <FieldLabel>{t("materialization.fieldCron")}</FieldLabel>
              <Input
                value={formCron}
                onChange={(e) => setFormCron(e.target.value)}
                placeholder={t("materialization.fieldCronPlaceholder")}
              />
            </div>
          </div>
          <label className="flex items-start gap-2 text-[12px] cursor-pointer">
            <input
              type="checkbox"
              checked={formIncludeSensitive}
              onChange={(e) => setFormIncludeSensitive(e.target.checked)}
              className="mt-0.5"
            />
            <span>{t("materialization.fieldIncludeSensitive")}</span>
          </label>
          <label className="flex items-start gap-2 text-[12px] cursor-pointer">
            <input
              type="checkbox"
              checked={formIncludeSystemCols}
              onChange={(e) => setFormIncludeSystemCols(e.target.checked)}
              className="mt-0.5"
            />
            <span>{t("materialization.fieldIncludeSystemCols")}</span>
          </label>
        </div>
      </Modal>
    </div>
  );
}
