import { Download, FileSpreadsheet, RefreshCw } from "lucide-react";
import { useEffect, useState } from "react";
import { useTranslation } from "react-i18next";
import {
  ApiError,
  downloadExportJobFile,
  exportObjectSetFile,
  exportObjectTypeFile,
  exportSavedObjectSetFile,
  getExportJob,
  type SessionConfig,
} from "../api";
import {
  Badge,
  Button,
  Callout,
  FieldLabel,
  Input,
  Modal,
  Select,
  Textarea,
  useToast,
} from "../design-system";
import { translateApiError } from "../i18n/ontology";
import type { GovernedExportFormat, GovernedExportJob, GovernedExportResult } from "../types";

export interface GovernedExportModalProps {
  open: boolean;
  onClose: () => void;
  session: SessionConfig;
  /** Either objectType (+ optional where), objectSet AST, or savedObjectSetId */
  objectType?: string;
  where?: Record<string, unknown>;
  objectSet?: Record<string, unknown>;
  savedObjectSetId?: string;
  targetLabel?: string;
}

function triggerBlobDownload(blob: Blob, filename: string) {
  const url = URL.createObjectURL(blob);
  const a = document.createElement("a");
  a.href = url;
  a.download = filename;
  document.body.appendChild(a);
  a.click();
  document.body.removeChild(a);
  URL.revokeObjectURL(url);
}

export function GovernedExportModal({
  open,
  onClose,
  session,
  objectType,
  where,
  objectSet,
  savedObjectSetId,
  targetLabel,
}: GovernedExportModalProps) {
  const { t } = useTranslation();
  const { toast } = useToast();

  const [format, setFormat] = useState<GovernedExportFormat>("csv");
  const [asyncStream, setAsyncStream] = useState<boolean>(false);
  const [maxRows, setMaxRows] = useState<string>("5000");
  const [justification, setJustification] = useState<string>("");
  const [busy, setBusy] = useState<boolean>(false);
  const [needs428, setNeeds428] = useState<boolean>(false);
  const [errorMsg, setErrorMsg] = useState<string>("");
  const [result, setResult] = useState<GovernedExportResult | null>(null);
  const [asyncJob, setAsyncJob] = useState<GovernedExportJob | null>(null);
  const [downloadingAsync, setDownloadingAsync] = useState<boolean>(false);

  useEffect(() => {
    if (open) {
      setErrorMsg("");
      setNeeds428(false);
      setResult(null);
      setAsyncJob(null);
    }
  }, [open]);

  const refreshAsyncJob = async (jobId: string) => {
    try {
      const updated = await getExportJob(session, jobId);
      setAsyncJob(updated);
    } catch {
      // keep current state on transient poll error
    }
  };

  useEffect(() => {
    if (!open || !asyncJob || asyncJob.status !== "RUNNING") return;
    const timer = window.setInterval(() => {
      void refreshAsyncJob(asyncJob.id);
    }, 1500);
    return () => window.clearInterval(timer);
  }, [open, asyncJob?.id, asyncJob?.status]);

  const handleDownloadAsync = async () => {
    if (!asyncJob) return;
    setDownloadingAsync(true);
    setErrorMsg("");
    try {
      const res = await downloadExportJobFile(
        session,
        asyncJob.id,
        `${asyncJob.objectType || "export"}_${asyncJob.id}.${asyncJob.format}`,
      );
      if (res.blob && res.filename) {
        triggerBlobDownload(res.blob, res.filename);
        toast(t("governedExport.toastDownloaded", { count: asyncJob.rowCount || asyncJob.processedRows || 0 }), {
          tone: "success",
        });
      }
    } catch (e) {
      setErrorMsg(translateApiError(e, t));
    } finally {
      setDownloadingAsync(false);
    }
  };

  const handleExport = async () => {
    setBusy(true);
    setErrorMsg("");
    setResult(null);
    setAsyncJob(null);
    try {
      const rowCeiling = asyncStream ? 5000000 : 50000;
      const parsedMax = Math.max(1, Math.min(rowCeiling, parseInt(maxRows, 10) || 5000));
      const exportMode = asyncStream ? "async_stream" : "sync";
      let res: GovernedExportResult;
      if (savedObjectSetId) {
        res = await exportSavedObjectSetFile(session, savedObjectSetId, {
          format,
          mode: exportMode,
          maxRows: parsedMax,
          justification: justification.trim() || undefined,
        });
      } else if (objectSet) {
        res = await exportObjectSetFile(session, {
          format,
          mode: exportMode,
          objectSet,
          maxRows: parsedMax,
          justification: justification.trim() || undefined,
        });
      } else if (objectType) {
        res = await exportObjectTypeFile(session, objectType, {
          format,
          mode: exportMode,
          where,
          maxRows: parsedMax,
          justification: justification.trim() || undefined,
        });
      } else {
        throw new Error("missing export target");
      }

      setNeeds428(false);
      setResult(res);
      if (res.mode === "ASYNC_RUNNING" && res.job) {
        setAsyncJob(res.job);
      } else if (res.mode === "DOWNLOADED" && res.blob && res.filename) {
        triggerBlobDownload(res.blob, res.filename);
        toast(t("governedExport.toastDownloaded", { count: res.rowCount ?? 0 }), { tone: "success" });
      } else if (res.mode === "PENDING_APPROVAL") {
        toast(t("governedExport.toastPending", { jobId: res.exportId || "" }), { tone: "warning" });
      }
    } catch (e) {
      if (e instanceof ApiError && e.status === 428) {
        setNeeds428(true);
        setErrorMsg(t("governedExport.justificationRequiredHint"));
      } else {
        setErrorMsg(translateApiError(e, t));
      }
    } finally {
      setBusy(false);
    }
  };

  return (
    <Modal
      open={open}
      onClose={onClose}
      title={
        <div className="flex items-center gap-2">
          <FileSpreadsheet size={16} />
          <span>{t("governedExport.modalTitle")}</span>
          {targetLabel && (
            <Badge tone="blue" mono>
              {targetLabel}
            </Badge>
          )}
        </div>
      }
      width={560}
    >
      <div className="flex flex-col gap-3.5" data-testid="governed-export-modal">
        <p className="m-0 text-[12px] leading-relaxed" style={{ color: "var(--text-secondary)" }}>
          {t("governedExport.subtitle")}
        </p>

        {errorMsg && (
          <Callout tone={needs428 ? "warning" : "danger"}>
            {errorMsg}
          </Callout>
        )}

        <div className="grid grid-cols-1 sm:grid-cols-2 gap-3">
          <div>
            <FieldLabel required>{t("governedExport.formatLabel")}</FieldLabel>
            <Select
              className="w-full"
              value={format}
              onChange={(e) => setFormat(e.target.value as GovernedExportFormat)}
              data-testid="governed-export-format"
            >
              <option value="csv">{t("governedExport.formatCsv")}</option>
              <option value="xlsx">{t("governedExport.formatXlsx")}</option>
              <option value="parquet">{t("governedExport.formatParquet")}</option>
            </Select>
          </div>
          <div>
            <FieldLabel required>{t("governedExport.maxRowsLabel")}</FieldLabel>
            <Input
              className="w-full font-mono"
              type="number"
              min={1}
              max={asyncStream ? 5000000 : 50000}
              value={maxRows}
              onChange={(e) => setMaxRows(e.target.value)}
              data-testid="governed-export-max-rows"
            />
          </div>
        </div>

        <label
          className="flex items-start gap-2 rounded-md border p-2.5 cursor-pointer text-[12px]"
          style={{ borderColor: "var(--border-subtle)", background: "var(--bg-surface-muted)" }}
        >
          <input
            type="checkbox"
            checked={asyncStream}
            onChange={(e) => {
              const checked = e.target.checked;
              setAsyncStream(checked);
              if (checked && (parseInt(maxRows, 10) || 0) <= 50000) {
                setMaxRows("1000000");
              }
            }}
            className="mt-0.5"
            data-testid="export-async-stream-toggle"
          />
          <span className="flex flex-col gap-0.5">
            <span className="font-medium" style={{ color: "var(--text-primary)" }}>
              {t("timeseriesSpatialSuggestExports.exportAsyncToggle")}
            </span>
            <span className="text-[11px]" style={{ color: "var(--text-muted)" }}>
              {t("timeseriesSpatialSuggestExports.exportAsyncHint")}
            </span>
          </span>
        </label>

        {format === "parquet" && (
          <Callout tone="info">
            <span className="text-[11.5px]" data-testid="governed-export-parquet-hint">
              {t("governedExport.parquetFooterHint")}
            </span>
          </Callout>
        )}

        <div>
          <FieldLabel required={needs428}>{t("governedExport.justificationLabel")}</FieldLabel>
          <Textarea
            className="w-full"
            rows={3}
            value={justification}
            onChange={(e) => setJustification(e.target.value)}
            placeholder={t("governedExport.justificationPlaceholder")}
            data-testid="governed-export-justification"
          />
        </div>

        {result?.mode === "DOWNLOADED" && (
          <Callout tone="success">
            <div className="flex flex-col gap-1 text-[12px]" data-testid="governed-export-receipt">
              <div className="font-semibold">{t("governedExport.successBanner")}</div>
              <div className="flex flex-wrap gap-3 font-mono text-[11px]">
                <span>
                  {t("governedExport.rowCountLabel")}: {result.rowCount ?? 0}
                </span>
                {result.exportId && (
                  <span>
                    {t("governedExport.exportIdLabel")}: {result.exportId}
                  </span>
                )}
              </div>
              {result.watermark && (
                <div className="font-mono text-[11px] break-all">
                  {t("governedExport.watermarkLabel")}: {result.watermark}
                </div>
              )}
              {result.redactedColumns && result.redactedColumns.length > 0 && (
                <div className="text-[11px]" style={{ color: "var(--amber)" }}>
                  {t("governedExport.redactedNotice", { columns: result.redactedColumns.join(", ") })}
                </div>
              )}
            </div>
          </Callout>
        )}

        {asyncJob && (
          <Callout tone={asyncJob.status === "FAILED" ? "danger" : asyncJob.status === "COMPLETED" ? "success" : "info"}>
            <div className="flex flex-col gap-2 text-[12px]" data-testid="export-async-progress">
              <div className="flex items-center justify-between gap-2">
                <span className="font-semibold">
                  {asyncJob.status === "COMPLETED"
                    ? t("timeseriesSpatialSuggestExports.exportAsyncCompletedTitle")
                    : asyncJob.status === "FAILED"
                      ? t("timeseriesSpatialSuggestExports.exportAsyncFailedTitle")
                      : t("timeseriesSpatialSuggestExports.exportAsyncRunningTitle")}
                </span>
                <Badge tone={asyncJob.status === "COMPLETED" ? "green" : asyncJob.status === "FAILED" ? "red" : "blue"} mono>
                  {asyncJob.status}
                </Badge>
              </div>
              <div className="flex flex-wrap gap-3 font-mono text-[11px]">
                <span>
                  {t("timeseriesSpatialSuggestExports.exportAsyncProgress", {
                    processed: (asyncJob.processedRows ?? asyncJob.rowCount ?? 0).toLocaleString(),
                  })}
                </span>
                {(asyncJob.byteSize ?? 0) > 0 && (
                  <span>
                    {t("timeseriesSpatialSuggestExports.exportAsyncBytes", {
                      bytes: `${((asyncJob.byteSize ?? 0) / 1024).toFixed(1)} KB`,
                    })}
                  </span>
                )}
              </div>
              {asyncJob.errorSummary && <div className="text-[11px]">{asyncJob.errorSummary}</div>}
              <div className="flex items-center gap-2 pt-0.5">
                {asyncJob.status === "RUNNING" && (
                  <Button
                    size="xs"
                    icon={<RefreshCw size={11} />}
                    onClick={() => void refreshAsyncJob(asyncJob.id)}
                  >
                    {t("timeseriesSpatialSuggestExports.exportAsyncRefreshBtn")}
                  </Button>
                )}
                {asyncJob.status === "COMPLETED" && (
                  <Button
                    size="xs"
                    variant="primary"
                    icon={<Download size={11} />}
                    loading={downloadingAsync}
                    onClick={() => void handleDownloadAsync()}
                    data-testid="export-async-download-btn"
                  >
                    {t("timeseriesSpatialSuggestExports.exportAsyncDownloadBtn")}
                  </Button>
                )}
              </div>
            </div>
          </Callout>
        )}

        {result?.mode === "PENDING_APPROVAL" && (
          <Callout tone="warning">
            <div className="flex flex-col gap-1 text-[12px]" data-testid="governed-export-pending">
              <div className="font-semibold">{t("governedExport.pendingTitle")}</div>
              <div>{t("governedExport.pendingDesc", { jobId: result.exportId || result.job?.id || "" })}</div>
            </div>
          </Callout>
        )}

        <div className="flex justify-end gap-2 pt-1">
          <Button onClick={onClose}>{t("governedExport.btnCancel")}</Button>
          <Button
            variant="primary"
            icon={<Download size={13} />}
            loading={busy}
            onClick={() => void handleExport()}
            data-testid="governed-export-submit"
          >
            {t("governedExport.btnExport")}
          </Button>
        </div>
      </div>
    </Modal>
  );
}
