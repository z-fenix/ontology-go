import { Download, FileArchive, FileText, RefreshCw } from "lucide-react";
import { useCallback, useEffect, useState } from "react";
import { useTranslation } from "react-i18next";
import {
  ApiError,
  generateLiveReportDossiers,
  listLiveReportDossierJobs,
  listSavedObjectSets,
  type SessionConfig,
} from "../api";
import {
  Badge,
  Button,
  Callout,
  FieldLabel,
  Input,
  Modal,
  SegmentedControl,
  Select,
  Spinner,
  Textarea,
  useToast,
} from "../design-system";
import { translateApiError } from "../i18n/ontology";
import type { LiveReport, LiveReportDossierJob, SavedObjectSet } from "../types";

interface ReportDossiersModalProps {
  open: boolean;
  onClose: () => void;
  session: SessionConfig;
  report: LiveReport | null;
  initialObjectPk?: string;
  initialParameters?: Record<string, unknown>;
}

function triggerBlobDownload(blob: Blob, filename: string) {
  const url = URL.createObjectURL(blob);
  const a = document.createElement("a");
  a.href = url;
  a.download = filename;
  document.body.appendChild(a);
  a.click();
  a.remove();
  window.setTimeout(() => URL.revokeObjectURL(url), 1000);
}

export function ReportDossiersModal({
  open,
  onClose,
  session,
  report,
  initialObjectPk,
  initialParameters,
}: ReportDossiersModalProps) {
  const { t } = useTranslation();
  const { toast } = useToast();

  const [mode, setMode] = useState<"SINGLE" | "BATCH">("SINGLE");
  const [objectPk, setObjectPk] = useState(initialObjectPk || "");
  const [batchPksText, setBatchPksText] = useState("");
  const [savedSetId, setSavedSetId] = useState("");
  const [justification, setJustification] = useState("");
  const [needs428, setNeeds428] = useState(false);
  const [errorMsg, setErrorMsg] = useState("");
  const [busy, setBusy] = useState(false);
  const [jobs, setJobs] = useState<LiveReportDossierJob[]>([]);
  const [savedSets, setSavedSets] = useState<SavedObjectSet[]>([]);
  const [loadingMeta, setLoadingMeta] = useState(false);

  const primaryObjParam = (report?.parameters ?? []).find((p) => p.kind === "objectRef");

  const loadMeta = useCallback(async () => {
    if (!report) return;
    setLoadingMeta(true);
    try {
      const [jList, sets] = await Promise.all([
        listLiveReportDossierJobs(session, report.reportId).catch(() => [] as LiveReportDossierJob[]),
        listSavedObjectSets(session).catch(() => [] as SavedObjectSet[]),
      ]);
      setJobs(jList);
      setSavedSets(sets);
    } finally {
      setLoadingMeta(false);
    }
  }, [report, session]);

  useEffect(() => {
    if (open && report) {
      setErrorMsg("");
      setNeeds428(false);
      if (initialObjectPk) setObjectPk(initialObjectPk);
      void loadMeta();
    }
  }, [open, report, initialObjectPk, loadMeta]);

  const handleGenerate = async () => {
    if (!report) return;
    setBusy(true);
    setErrorMsg("");
    try {
      const req =
        mode === "SINGLE"
          ? {
              parameterName: primaryObjParam?.name,
              objectPk: objectPk.trim(),
              objectType: primaryObjParam?.objectType || undefined,
              parameters: initialParameters,
              justification: justification.trim() || undefined,
            }
          : savedSetId
            ? {
                parameterName: primaryObjParam?.name,
                savedObjectSetId: savedSetId,
                objectType: primaryObjParam?.objectType || undefined,
                parameters: initialParameters,
                justification: justification.trim() || undefined,
              }
            : {
                parameterName: primaryObjParam?.name,
                objectPks: batchPksText
                  .split(/[,\n]+/)
                  .map((s) => s.trim())
                  .filter(Boolean),
                objectType: primaryObjParam?.objectType || undefined,
                parameters: initialParameters,
                justification: justification.trim() || undefined,
              };

      const res = await generateLiveReportDossiers(session, report.reportId, req, justification);
      triggerBlobDownload(res.blob, res.filename);
      toast(t("viewsDossiersWorkshop.dossierSuccessToast", { count: res.objectCount }), { tone: "success" });
      setNeeds428(false);
      await loadMeta();
    } catch (e) {
      if (e instanceof ApiError && e.status === 428) {
        setNeeds428(true);
      }
      setErrorMsg(translateApiError(e, t));
    } finally {
      setBusy(false);
    }
  };

  return (
    <Modal open={open} onClose={onClose} title={t("viewsDossiersWorkshop.dossierModalTitle")} width={680}>
      <div className="flex flex-col gap-3.5" data-testid="generate-dossiers-modal">
        <div className="flex items-center justify-between gap-2 flex-wrap">
          <SegmentedControl
            value={mode}
            onChange={(v) => setMode(v as "SINGLE" | "BATCH")}
            options={[
              { value: "SINGLE", label: t("viewsDossiersWorkshop.dossierModeSingle") },
              { value: "BATCH", label: t("viewsDossiersWorkshop.dossierModeBatch") },
            ]}
          />
          {primaryObjParam && (
            <Badge tone="blue" mono>
              {primaryObjParam.name}: {primaryObjParam.objectType || `@${primaryObjParam.interfaceType}`}
            </Badge>
          )}
        </div>

        {mode === "SINGLE" ? (
          <div>
            <FieldLabel required>{t("viewsDossiersWorkshop.dossierObjectPkLabel")}</FieldLabel>
            <Input
              value={objectPk}
              onChange={(e) => setObjectPk(e.target.value)}
              placeholder="e.g. PO-9001"
              data-testid="dossier-single-pk-input"
            />
          </div>
        ) : (
          <div className="flex flex-col gap-2.5">
            <div>
              <FieldLabel>{t("viewsDossiersWorkshop.dossierSavedSetLabel")}</FieldLabel>
              <Select value={savedSetId} onChange={(e) => setSavedSetId(e.target.value)}>
                <option value="">—</option>
                {savedSets.map((s) => (
                  <option key={s.objectSetId} value={s.objectSetId}>
                    {s.name} ({s.resultType})
                  </option>
                ))}
              </Select>
            </div>
            {!savedSetId && (
              <div>
                <FieldLabel>{t("viewsDossiersWorkshop.dossierObjectPksLabel")}</FieldLabel>
                <Textarea
                  rows={3}
                  value={batchPksText}
                  onChange={(e) => setBatchPksText(e.target.value)}
                  placeholder="OBJ-001, OBJ-002"
                  data-testid="dossier-batch-pks-input"
                />
              </div>
            )}
          </div>
        )}

        <div>
          <FieldLabel required={needs428}>{t("viewsDossiersWorkshop.dossierJustificationLabel")}</FieldLabel>
          <Input
            value={justification}
            onChange={(e) => setJustification(e.target.value)}
            placeholder="Compliance review dossier export"
            data-testid="dossier-justification-input"
          />
        </div>

        {errorMsg && (
          <Callout tone={needs428 ? "warning" : "danger"}>
            {errorMsg}
          </Callout>
        )}

        <div className="flex items-center justify-end gap-2">
          <Button variant="default" size="sm" onClick={onClose}>
            {t("common.cancel")}
          </Button>
          <Button
            variant="primary"
            size="sm"
            icon={mode === "SINGLE" ? <FileText size={13} /> : <FileArchive size={13} />}
            disabled={busy || (mode === "SINGLE" && !objectPk.trim())}
            onClick={() => void handleGenerate()}
            data-testid="dossier-submit-btn"
          >
            {busy ? t("viewsDossiersWorkshop.dossierGenerating") : t("viewsDossiersWorkshop.dossierSubmitBtn")}
          </Button>
        </div>

        {/* Recent Dossier Job Ledger */}
        <div
          className="rounded-xl border p-3 flex flex-col gap-2"
          style={{ background: "var(--bg-surface-muted)", borderColor: "var(--border-subtle)" }}
        >
          <div className="flex items-center justify-between">
            <span className="text-[12px] font-semibold" style={{ color: "var(--text-primary)" }}>
              {t("viewsDossiersWorkshop.dossierHistoryTitle")}
            </span>
            <Button size="xs" variant="ghost" icon={<RefreshCw size={11} />} onClick={() => void loadMeta()} />
          </div>
          {loadingMeta ? (
            <Spinner />
          ) : jobs.length === 0 ? (
            <div className="text-[12px]" style={{ color: "var(--text-muted)" }}>
              {t("viewsDossiersWorkshop.dossierHistoryEmpty")}
            </div>
          ) : (
            <div className="flex flex-col gap-1.5 max-h-40 overflow-y-auto">
              {jobs.map((j) => (
                <div
                  key={j.dossierJobId}
                  className="rounded-lg border px-2.5 py-1.5 flex items-center justify-between gap-2 text-[11.5px]"
                  style={{ background: "var(--bg-surface)", borderColor: "var(--border-subtle)" }}
                >
                  <div className="flex items-center gap-1.5 min-w-0">
                    <Badge tone={j.mode === "BATCH_ZIP" ? "ai" : "blue"} mono>
                      {j.mode}
                    </Badge>
                    <span className="font-mono-num truncate" style={{ color: "var(--text-primary)" }}>
                      {j.dossierJobId}
                    </span>
                    <Badge tone="neutral" mono>
                      {j.objectCount}
                    </Badge>
                  </div>
                  <div className="flex items-center gap-1.5 shrink-0 font-mono-num text-[10.5px]" style={{ color: "var(--text-muted)" }}>
                    <Download size={10} />
                    <span>{j.watermarkDigest.slice(0, 10)}</span>
                  </div>
                </div>
              ))}
            </div>
          )}
        </div>
      </div>
    </Modal>
  );
}
