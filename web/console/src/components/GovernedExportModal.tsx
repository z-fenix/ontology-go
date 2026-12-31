import { Download, FileSpreadsheet } from "lucide-react";
import { useEffect, useState } from "react";
import { useTranslation } from "react-i18next";
import {
  ApiError,
  exportObjectSetFile,
  exportObjectTypeFile,
  exportSavedObjectSetFile,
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
import type { GovernedExportFormat, GovernedExportResult } from "../types";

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
  const [maxRows, setMaxRows] = useState<string>("5000");
  const [justification, setJustification] = useState<string>("");
  const [busy, setBusy] = useState<boolean>(false);
  const [needs428, setNeeds428] = useState<boolean>(false);
  const [errorMsg, setErrorMsg] = useState<string>("");
  const [result, setResult] = useState<GovernedExportResult | null>(null);

  useEffect(() => {
    if (open) {
      setErrorMsg("");
      setNeeds428(false);
      setResult(null);
    }
  }, [open]);

  const handleExport = async () => {
    setBusy(true);
    setErrorMsg("");
    setResult(null);
    try {
      const parsedMax = Math.max(1, Math.min(50000, parseInt(maxRows, 10) || 5000));
      let res: GovernedExportResult;
      if (savedObjectSetId) {
        res = await exportSavedObjectSetFile(session, savedObjectSetId, {
          format,
          maxRows: parsedMax,
          justification: justification.trim() || undefined,
        });
      } else if (objectSet) {
        res = await exportObjectSetFile(session, {
          format,
          objectSet,
          maxRows: parsedMax,
          justification: justification.trim() || undefined,
        });
      } else if (objectType) {
        res = await exportObjectTypeFile(session, objectType, {
          format,
          where,
          maxRows: parsedMax,
          justification: justification.trim() || undefined,
        });
      } else {
        throw new Error("missing export target");
      }

      setNeeds428(false);
      setResult(res);
      if (res.mode === "DOWNLOADED" && res.blob && res.filename) {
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
              max={50000}
              value={maxRows}
              onChange={(e) => setMaxRows(e.target.value)}
              data-testid="governed-export-max-rows"
            />
          </div>
        </div>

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
