import { AlertTriangle, CheckCircle2, Download, FileSpreadsheet, Play, RefreshCw, Upload, XCircle } from "lucide-react";
import { useEffect, useMemo, useRef, useState } from "react";
import { useTranslation } from "react-i18next";
import {
  ApiError,
  cancelActionJob,
  commitBulkImport,
  createBulkImportJob,
  getActionJob,
  getActionJobErrorsCsv,
  previewBulkImport,
  type SessionConfig,
} from "../api";
import { Badge, Button, Callout, FieldLabel, Modal, Select, Switch, useToast } from "../design-system";
import { resolveLabel, translateApiError } from "../i18n/ontology";
import type { ActionJob, BulkImportCommitResponse, BulkImportPreviewResponse, CompiledOntology } from "../types";

export interface BulkImportWizardModalProps {
  open: boolean;
  onClose: () => void;
  ontology: CompiledOntology;
  session: SessionConfig;
  preferredObjectType?: string;
  onImported?: () => void;
}

const SYNC_IMPORT_ROW_LIMIT = 10000;

function downloadTextCsv(filename: string, csvText: string) {
  const blob = new Blob(["\uFEFF" + csvText], { type: "text/csv;charset=utf-8;" });
  const url = URL.createObjectURL(blob);
  const a = document.createElement("a");
  a.href = url;
  a.download = filename;
  document.body.appendChild(a);
  a.click();
  document.body.removeChild(a);
  URL.revokeObjectURL(url);
}

function isTerminalJobStatus(status?: string): boolean {
  return (
    status === "SUCCEEDED" ||
    status === "PARTIAL_FAILED" ||
    status === "FAILED" ||
    status === "CANCELLED"
  );
}

export function BulkImportWizardModal({
  open,
  onClose,
  ontology,
  session,
  preferredObjectType,
  onImported,
}: BulkImportWizardModalProps) {
  const { t } = useTranslation();
  const { toast } = useToast();
  const fileRef = useRef<HTMLInputElement>(null);

  const actions = useMemo(() => {
    const all = Object.values(ontology.actionTypes || {});
    const matchesOT = (a: (typeof all)[number]) =>
      Boolean(
        preferredObjectType &&
          Array.isArray(a.rules) &&
          a.rules.some((r) => typeof r === "object" && r !== null && (r as { objectType?: string }).objectType === preferredObjectType),
      );
    all.sort((a, b) => {
      const aMatches = matchesOT(a) ? 0 : 1;
      const bMatches = matchesOT(b) ? 0 : 1;
      if (aMatches !== bMatches) return aMatches - bMatches;
      return a.apiName.localeCompare(b.apiName);
    });
    return all;
  }, [ontology.actionTypes, preferredObjectType]);

  const [actionType, setActionType] = useState<string>("");
  const [file, setFile] = useState<File | null>(null);
  const [selectedSheet, setSelectedSheet] = useState<string>("");
  const [mapping, setMapping] = useState<Record<string, string>>({});
  const [atomic, setAtomic] = useState<boolean>(false);
  const [asyncMode, setAsyncMode] = useState<boolean>(false);
  const [preview, setPreview] = useState<BulkImportPreviewResponse | null>(null);
  const [commitRes, setCommitRes] = useState<BulkImportCommitResponse | null>(null);
  const [activeJob, setActiveJob] = useState<ActionJob | null>(null);
  const [jobErrCsv, setJobErrCsv] = useState<string>("");
  const [busyPreview, setBusyPreview] = useState(false);
  const [busyCommit, setBusyCommit] = useState(false);
  const [err, setErr] = useState<string>("");
  const [atomicErrCsv, setAtomicErrCsv] = useState<string>("");

  useEffect(() => {
    if (!open) return;
    if (!actionType && actions.length > 0) {
      setActionType(actions[0].apiName);
    }
  }, [open, actionType, actions]);

  // Poll active asynchronous import job until it reaches a terminal state.
  useEffect(() => {
    if (!open || !activeJob || isTerminalJobStatus(activeJob.status)) return;
    let cancelled = false;
    const timer = window.setInterval(() => {
      void getActionJob(session, activeJob.id)
        .then(async (latest) => {
          if (cancelled) return;
          setActiveJob(latest);
          if (isTerminalJobStatus(latest.status)) {
            onImported?.();
            if (latest.failedItems > 0) {
              try {
                const csv = await getActionJobErrorsCsv(session, latest.id);
                if (!cancelled) setJobErrCsv(csv);
              } catch {
                // Keep UI responsive even if errors.csv fetch fails.
              }
            }
          }
        })
        .catch(() => {
          // Transient poll errors are retried on the next tick.
        });
    }, 1000);
    return () => {
      cancelled = true;
      window.clearInterval(timer);
    };
  }, [open, activeJob, session, onImported]);

  const activeAction = actionType ? ontology.actionTypes?.[actionType] : undefined;
  const paramNames = useMemo(() => {
    if (!activeAction) return [] as string[];
    return activeAction.paramOrder?.length ? activeAction.paramOrder : Object.keys(activeAction.parameters || {});
  }, [activeAction]);

  const resetResults = () => {
    setPreview(null);
    setCommitRes(null);
    setActiveJob(null);
    setJobErrCsv("");
    setErr("");
    setAtomicErrCsv("");
  };

  const handleRunPreview = async (overrideMapping?: Record<string, string>, overrideSheet?: string) => {
    if (!file) {
      setErr(t("bulkImport.noFileError"));
      return;
    }
    if (!actionType) return;
    setBusyPreview(true);
    setErr("");
    setCommitRes(null);
    setActiveJob(null);
    setJobErrCsv("");
    setAtomicErrCsv("");
    try {
      const res = await previewBulkImport(session, file, {
        actionType,
        sheet: overrideSheet ?? (selectedSheet || undefined),
        columnMapping: overrideMapping,
        async: true,
      });
      setPreview(res);
      setSelectedSheet(res.selectedSheet || "");
      setMapping(res.appliedMapping || res.suggestedMapping || {});
      if (res.totalRows > SYNC_IMPORT_ROW_LIMIT) {
        setAsyncMode(true);
      }
    } catch (e) {
      setErr(translateApiError(e, t));
    } finally {
      setBusyPreview(false);
    }
  };

  const effectiveAsync = asyncMode || Boolean(preview && preview.totalRows > SYNC_IMPORT_ROW_LIMIT);

  const handleCommit = async () => {
    if (!file || !actionType) return;
    setBusyCommit(true);
    setErr("");
    setAtomicErrCsv("");
    setJobErrCsv("");
    try {
      if (effectiveAsync) {
        const job = await createBulkImportJob(session, actionType, file, {
          sheet: selectedSheet || undefined,
          columnMapping: mapping,
          atomic: false,
          chunkSize: 500,
        });
        setActiveJob(job);
        toast(t("bulkImport.asyncJobSubmittedToast", { jobId: job.id, total: job.totalItems }), { tone: "info" });
        if (isTerminalJobStatus(job.status)) {
          onImported?.();
          if (job.failedItems > 0) {
            const csv = await getActionJobErrorsCsv(session, job.id);
            setJobErrCsv(csv);
          }
        }
        return;
      }
      const res = await commitBulkImport(session, file, {
        actionType,
        sheet: selectedSheet || undefined,
        columnMapping: mapping,
        atomic,
      });
      setCommitRes(res);
      toast(t("bulkImport.commitToast"), { tone: res.failed > 0 ? "warning" : "success" });
      onImported?.();
    } catch (e) {
      setErr(translateApiError(e, t));
      if (e instanceof ApiError && typeof e.details?.errorCsv === "string") {
        setAtomicErrCsv(e.details.errorCsv);
      }
    } finally {
      setBusyCommit(false);
    }
  };

  const handleCancelJob = async () => {
    if (!activeJob) return;
    try {
      const updated = await cancelActionJob(session, activeJob.id);
      setActiveJob(updated);
      toast(t("bulkImport.asyncJobCancelled"), { tone: "info" });
    } catch (e) {
      setErr(translateApiError(e, t));
    }
  };

  const handleDownloadJobErrors = async () => {
    if (!activeJob) return;
    try {
      const csv = jobErrCsv || (await getActionJobErrorsCsv(session, activeJob.id));
      setJobErrCsv(csv);
      downloadTextCsv(`import-errors-${activeJob.id}.csv`, csv);
    } catch (e) {
      setErr(translateApiError(e, t));
    }
  };

  const errorCsvToDownload = jobErrCsv || commitRes?.errorCsv || atomicErrCsv || preview?.errorCsv || "";
  const jobPct =
    activeJob && activeJob.totalItems > 0
      ? Math.min(100, Math.round((activeJob.processedItems / activeJob.totalItems) * 100))
      : 0;

  return (
    <Modal
      open={open}
      onClose={onClose}
      title={t("bulkImport.title")}
      width={800}
      footer={
        <div className="flex items-center justify-between gap-2 w-full flex-wrap">
          <div className="flex items-center gap-2 flex-wrap">
            {(errorCsvToDownload || (activeJob && activeJob.failedItems > 0)) && (
              <>
                <Button
                  size="sm"
                  icon={<Download size={13} />}
                  onClick={() => {
                    if (activeJob && !jobErrCsv) {
                      void handleDownloadJobErrors();
                    } else {
                      downloadTextCsv(`import-errors-${activeJob?.id || actionType || "batch"}.csv`, errorCsvToDownload);
                    }
                  }}
                  data-testid="bulk-import-download-errors-btn"
                >
                  {t("bulkImport.downloadErrorCsv")}
                </Button>
                <Button
                  size="sm"
                  variant="default"
                  icon={<RefreshCw size={13} />}
                  onClick={() => fileRef.current?.click()}
                  data-testid="bulk-import-reupload-fixed-btn"
                >
                  {t("bulkImport.reuploadFixedBtn")}
                </Button>
              </>
            )}
          </div>
          <div className="flex items-center gap-2">
            <Button onClick={onClose}>{t("common.close")}</Button>
            <Button
              variant="default"
              icon={<Play size={13} />}
              disabled={!file || !actionType || busyPreview || busyCommit}
              onClick={() => void handleRunPreview(preview ? mapping : undefined)}
              data-testid="bulk-import-preview-btn"
            >
              {busyPreview ? t("bulkImport.previewingBtn") : t("bulkImport.previewBtn")}
            </Button>
            <Button
              variant="primary"
              icon={<Upload size={13} />}
              disabled={!file || !actionType || (!preview && !effectiveAsync) || busyPreview || busyCommit}
              onClick={() => void handleCommit()}
              data-testid="bulk-import-commit-btn"
            >
              {busyCommit
                ? effectiveAsync
                  ? t("bulkImport.submittingAsyncBtn")
                  : t("bulkImport.committingBtn")
                : effectiveAsync
                  ? t("bulkImport.submitAsyncBtn")
                  : t("bulkImport.commitBtn")}
            </Button>
          </div>
        </div>
      }
    >
      <div className="flex flex-col gap-4" data-testid="bulk-import-wizard-modal">
        <p className="text-[12.5px] m-0" style={{ color: "var(--text-muted)" }}>
          {t("bulkImport.subtitle")}
        </p>

        {session.scenarioId && (
          <Callout tone="warning">
            {t("bulkImport.scenarioBanner", { scenarioId: session.scenarioId })}
          </Callout>
        )}

        {err && <Callout tone="danger">{err}</Callout>}

        <div className="grid grid-cols-1 md:grid-cols-2 gap-3">
          <div>
            <FieldLabel required>{t("bulkImport.actionLabel")}</FieldLabel>
            <Select
              className="w-full"
              value={actionType}
              onChange={(e) => {
                setActionType(e.target.value);
                setMapping({});
                resetResults();
              }}
              data-testid="bulk-import-action-select"
            >
              {actions.map((a) => (
                <option key={a.apiName} value={a.apiName}>
                  {resolveLabel(a)} ({a.apiName})
                </option>
              ))}
            </Select>
          </div>

          <div>
            <FieldLabel required>{t("bulkImport.fileLabel")}</FieldLabel>
            <div className="flex items-center gap-2">
              <input
                ref={fileRef}
                type="file"
                accept=".xlsx,.csv,.xlsm"
                className="hidden"
                onChange={(e) => {
                  const chosen = e.target.files?.[0] || null;
                  setFile(chosen);
                  setSelectedSheet("");
                  setMapping({});
                  resetResults();
                }}
                data-testid="bulk-import-file-input"
              />
              <Button
                size="sm"
                icon={<FileSpreadsheet size={13} />}
                onClick={() => fileRef.current?.click()}
              >
                {t("bulkImport.chooseFile")}
              </Button>
              <span className="text-[12px] truncate" style={{ color: "var(--text-secondary)" }}>
                {file ? `${file.name} (${(file.size / 1024).toFixed(1)} KB)` : "—"}
              </span>
            </div>
          </div>
        </div>

        <div className="flex flex-col gap-2">
          <div className="flex flex-wrap items-center justify-between gap-3">
            <div className="flex items-center gap-2">
              <Switch
                checked={effectiveAsync}
                onChange={(next) => {
                  if (!preview || preview.totalRows <= SYNC_IMPORT_ROW_LIMIT) {
                    setAsyncMode(next);
                  }
                }}
              />
              <span className="text-[12.5px]" style={{ color: "var(--text-secondary)" }} data-testid="bulk-import-async-toggle">
                {t("bulkImport.asyncModeLabel")}
              </span>
            </div>

            {!effectiveAsync && (
              <div className="flex items-center gap-2">
                <Switch
                  checked={atomic}
                  onChange={(next) => setAtomic(next)}
                />
                <span className="text-[12.5px]" style={{ color: "var(--text-secondary)" }}>
                  {t("bulkImport.atomicLabel")}
                </span>
              </div>
            )}

            {preview && preview.sheets && preview.sheets.length > 1 && (
              <div className="flex items-center gap-2">
                <span className="text-[12px]" style={{ color: "var(--text-muted)" }}>
                  {t("bulkImport.sheetLabel")}
                </span>
                <Select
                  value={selectedSheet}
                  onChange={(e) => {
                    const nextSheet = e.target.value;
                    setSelectedSheet(nextSheet);
                    void handleRunPreview(undefined, nextSheet);
                  }}
                >
                  {preview.sheets.map((s) => (
                    <option key={s} value={s}>
                      {s}
                    </option>
                  ))}
                </Select>
              </div>
            )}
          </div>
          <div className="text-[11.5px]" style={{ color: "var(--text-muted)" }}>
            {t("bulkImport.asyncAutoHint")}
          </div>
        </div>

        {activeJob && (
          <div
            className="rounded-xl border p-3.5 flex flex-col gap-2.5"
            style={{ background: "var(--bg-surface-muted)", borderColor: "var(--border-subtle)" }}
            data-testid="bulk-import-async-job-card"
          >
            <div className="flex items-center justify-between gap-2 flex-wrap">
              <div className="flex items-center gap-2">
                <span className="text-[12.5px] font-semibold" style={{ color: "var(--text-primary)" }}>
                  {t("bulkImport.asyncJobTitle")}
                </span>
                <Badge tone="neutral" mono>
                  {activeJob.id}
                </Badge>
                <Badge
                  tone={
                    activeJob.status === "SUCCEEDED"
                      ? "green"
                      : activeJob.status === "FAILED" || activeJob.status === "CANCELLED"
                        ? "red"
                        : activeJob.status === "PARTIAL_FAILED"
                          ? "amber"
                          : "blue"
                  }
                >
                  {activeJob.status}
                </Badge>
              </div>
              {!isTerminalJobStatus(activeJob.status) && (
                <Button size="xs" variant="default" icon={<XCircle size={12} />} onClick={() => void handleCancelJob()}>
                  {t("bulkImport.asyncJobCancel")}
                </Button>
              )}
            </div>

            <div className="w-full h-2 rounded-full overflow-hidden" style={{ background: "var(--bg-surface)" }}>
              <div
                className="h-full transition-all"
                style={{
                  width: `${jobPct}%`,
                  background: activeJob.failedItems > 0 ? "var(--warning)" : "var(--accent-primary)",
                }}
              />
            </div>

            <div className="flex items-center justify-between gap-2 text-[12px] flex-wrap" style={{ color: "var(--text-secondary)" }}>
              <span>
                {t("bulkImport.asyncJobProgress", {
                  processed: activeJob.processedItems,
                  total: activeJob.totalItems,
                  succeeded: activeJob.succeededItems,
                  failed: activeJob.failedItems,
                })}
              </span>
              <span className="font-mono-num">{jobPct}%</span>
            </div>

            {activeJob.failedItems > 0 && (
              <div className="text-[11.5px]" style={{ color: "var(--text-muted)" }}>
                {t("bulkImport.reuploadHint")}
              </div>
            )}
          </div>
        )}

        {commitRes && (
          <Callout tone={commitRes.failed > 0 ? "warning" : "success"} title={t("bulkImport.commitDoneTitle")}>
            <div className="flex flex-wrap items-center gap-2 mt-1" data-testid="bulk-import-commit-summary">
              <Badge tone="green">{t("bulkImport.committedCount", { count: commitRes.committed })}</Badge>
              {commitRes.pendingApproval > 0 && (
                <Badge tone="amber">{t("bulkImport.pendingApprovalCount", { count: commitRes.pendingApproval })}</Badge>
              )}
              <Badge tone={commitRes.failed > 0 ? "red" : "neutral"}>
                {t("bulkImport.failedCount", { count: commitRes.failed })}
              </Badge>
            </div>
          </Callout>
        )}

        {preview && (
          <div className="flex flex-col gap-3" data-testid="bulk-import-preview-panel">
            <div className="grid grid-cols-3 gap-2.5">
              <div className="rounded-lg border p-2.5" style={{ borderColor: "var(--border-subtle)", background: "var(--bg-surface-muted)" }}>
                <div className="text-[11px]" style={{ color: "var(--text-muted)" }}>{t("bulkImport.totalRows")}</div>
                <div className="font-mono-num text-[18px] font-bold" style={{ color: "var(--text-primary)" }}>{preview.totalRows}</div>
              </div>
              <div className="rounded-lg border p-2.5" style={{ borderColor: "var(--border-subtle)", background: "var(--bg-surface-muted)" }}>
                <div className="text-[11px]" style={{ color: "var(--text-muted)" }}>{t("bulkImport.validRows")}</div>
                <div className="font-mono-num text-[18px] font-bold" style={{ color: "var(--success)" }}>{preview.validRows}</div>
              </div>
              <div className="rounded-lg border p-2.5" style={{ borderColor: "var(--border-subtle)", background: "var(--bg-surface-muted)" }}>
                <div className="text-[11px]" style={{ color: "var(--text-muted)" }}>{t("bulkImport.invalidRows")}</div>
                <div className="font-mono-num text-[18px] font-bold" style={{ color: "var(--danger)" }}>{preview.invalidRows}</div>
              </div>
            </div>

            <div className="rounded-lg border overflow-hidden" style={{ borderColor: "var(--border-subtle)" }}>
              <div className="px-3 py-2 text-[12px] font-semibold" style={{ background: "var(--bg-surface-muted)", borderBottom: "1px solid var(--border-subtle)" }}>
                {t("bulkImport.mappingTitle")}
              </div>
              <div className="max-h-40 overflow-y-auto">
                <table className="console-table compact w-full">
                  <thead>
                    <tr>
                      <th>{t("bulkImport.colSourceHeader")}</th>
                      <th>{t("bulkImport.colTargetParam")}</th>
                    </tr>
                  </thead>
                  <tbody>
                    {preview.headers.map((h) => (
                      <tr key={h}>
                        <td className="font-mono text-[12px]">{h}</td>
                        <td>
                          <Select
                            className="w-full"
                            value={mapping[h] || ""}
                            onChange={(e) => {
                              const next = { ...mapping };
                              if (e.target.value) next[h] = e.target.value;
                              else delete next[h];
                              setMapping(next);
                            }}
                          >
                            <option value="">{t("bulkImport.unmappedOption")}</option>
                            {paramNames.map((pn) => {
                              const p = activeAction?.parameters?.[pn];
                              return (
                                <option key={pn} value={pn}>
                                  {p ? `${resolveLabel(p)} (${pn})` : pn}
                                </option>
                              );
                            })}
                          </Select>
                        </td>
                      </tr>
                    ))}
                  </tbody>
                </table>
              </div>
            </div>

            <div className="rounded-lg border overflow-hidden" style={{ borderColor: "var(--border-subtle)" }}>
              <div className="px-3 py-2 text-[12px] font-semibold" style={{ background: "var(--bg-surface-muted)", borderBottom: "1px solid var(--border-subtle)" }}>
                {t("bulkImport.previewTableTitle")} ({preview.previewRows.length})
              </div>
              <div className="max-h-52 overflow-y-auto">
                <table className="console-table compact w-full">
                  <thead>
                    <tr>
                      <th className="w-16">{t("bulkImport.colRowNum")}</th>
                      <th className="w-24">{t("bulkImport.colStatus")}</th>
                      <th>{t("bulkImport.colDetail")}</th>
                    </tr>
                  </thead>
                  <tbody>
                    {preview.previewRows.map((row) => (
                      <tr key={row.rowNumber}>
                        <td className="font-mono-num text-[12px]">#{row.rowNumber}</td>
                        <td>
                          {row.valid ? (
                            <Badge tone="green">
                              <span className="inline-flex items-center gap-1">
                                <CheckCircle2 size={11} />
                                {t("bulkImport.statusValid")}
                              </span>
                            </Badge>
                          ) : (
                            <Badge tone="red">
                              <span className="inline-flex items-center gap-1">
                                <AlertTriangle size={11} />
                                {t("bulkImport.statusInvalid")}
                              </span>
                            </Badge>
                          )}
                        </td>
                        <td className="text-[12px]">
                          {row.valid ? (
                            <span className="font-mono text-[11px]" style={{ color: "var(--text-muted)" }}>
                              {JSON.stringify(row.parameters)}
                            </span>
                          ) : (
                            <span style={{ color: "var(--danger)" }}>
                              {row.errorCode ? `${row.errorCode}: ` : ""}
                              {row.errorMessage}
                            </span>
                          )}
                        </td>
                      </tr>
                    ))}
                  </tbody>
                </table>
              </div>
            </div>
          </div>
        )}
      </div>
    </Modal>
  );
}
