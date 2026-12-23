import React, { useState } from "react";
import { ShieldAlert, KeyRound, Clock } from "lucide-react";
import { useTranslation } from "react-i18next";
import { ApiError, createJITElevation, type SessionConfig } from "../api";
import { Badge, Button, Modal, Select, Textarea, useToast } from "../design-system";
import { translateApiError } from "../i18n/ontology";

export interface MissingMarkingContext {
  errorCode: string;
  message: string;
  missingMarkings: string[];
  objectType?: string;
  primaryKey?: string;
}

const MARKING_ERROR_CODES = new Set([
  "MARKING_REQUIRED",
  "MARKING_INHERITANCE_FORBIDDEN",
  "FIELD_NOT_PERMITTED",
  "MARKING_NOT_HELD",
]);

/**
 * Extracts structured CBAC missing-marking details from a 403 ApiError so any Console view
 * can offer a one-click Self-Service JIT Elevation Request pre-filled with targetMarkings.
 */
export function extractMissingMarkingContext(err: unknown): MissingMarkingContext | null {
  if (!err || typeof err !== "object") return null;
  const e = err as Partial<ApiError> & { details?: Record<string, unknown> };
  const code = typeof e.errorCode === "string" ? e.errorCode : "";
  if (!MARKING_ERROR_CODES.has(code)) return null;
  const rawMissing = e.details?.missingMarkings;
  let missingMarkings: string[] = [];
  if (Array.isArray(rawMissing)) {
    missingMarkings = rawMissing.map((x) => String(x).trim()).filter(Boolean);
  }
  if (missingMarkings.length === 0 && typeof e.message === "string") {
    const matches = e.message.match(/(?:CLASSIFICATION|COMPARTMENT|EXPORT_CONTROL|ORGANIZATION):[A-Z0-9_-]+/g);
    if (matches) {
      missingMarkings = Array.from(new Set(matches));
    }
  }
  return {
    errorCode: code,
    message: typeof e.message === "string" ? e.message : code,
    missingMarkings,
    objectType: typeof e.details?.objectType === "string" ? e.details.objectType : undefined,
    primaryKey: typeof e.details?.primaryKey === "string" ? e.details.primaryKey : undefined,
  };
}

export const MissingMarkingCallout: React.FC<{
  session: SessionConfig;
  error: unknown;
  className?: string;
}> = ({ session, error, className }) => {
  const { t } = useTranslation();
  const { toast } = useToast();
  const ctx = extractMissingMarkingContext(error);
  const [open, setOpen] = useState(false);
  const [durationMinutes, setDurationMinutes] = useState(60);
  const [justification, setJustification] = useState("");
  const [busy, setBusy] = useState(false);
  const [submitErr, setSubmitErr] = useState("");

  if (!ctx) return null;

  const handleSubmit = async () => {
    const reason = justification.trim();
    if (!reason) return;
    setBusy(true);
    setSubmitErr("");
    try {
      const targetContext =
        ctx.objectType && ctx.primaryKey ? ` [${ctx.objectType}/${ctx.primaryKey}]` : ctx.objectType ? ` [${ctx.objectType}]` : "";
      const res = await createJITElevation(session, {
        targetMarkings: ctx.missingMarkings,
        durationMinutes,
        justification: `${reason}${targetContext}`,
      });
      toast(t("markingJit.toastSubmitted", { id: res.id }), { tone: "success" });
      setOpen(false);
      setJustification("");
    } catch (e) {
      setSubmitErr(translateApiError(e, t));
    } finally {
      setBusy(false);
    }
  };

  return (
    <>
      <div
        className={`rounded-lg border px-3.5 py-3 flex flex-wrap items-start justify-between gap-3 ${className ?? ""}`}
        style={{
          borderColor: "var(--warning-border, #f59e0b)",
          background: "var(--warning-bg, rgba(245, 158, 11, 0.08))",
        }}
        data-testid="missing-marking-jit-callout"
      >
        <div className="space-y-1.5 min-w-0 flex-1">
          <div className="flex items-center gap-2 font-semibold text-[13px]" style={{ color: "var(--warning-text, #b45309)" }}>
            <ShieldAlert size={15} />
            <span>{t("markingJit.bannerTitle")}</span>
            <Badge tone="amber" mono>{ctx.errorCode}</Badge>
          </div>
          <div className="text-[12px]" style={{ color: "var(--text-secondary)" }}>
            {translateApiError(error, t)}
          </div>
          <div className="flex flex-wrap items-center gap-1.5 pt-0.5">
            {ctx.missingMarkings.length > 0 && (
              <>
                <span className="text-[11px] font-medium" style={{ color: "var(--text-muted)" }}>
                  {t("markingJit.missingLabel")}:
                </span>
                {ctx.missingMarkings.map((m) => (
                  <Badge key={m} tone="red" mono>
                    {m}
                  </Badge>
                ))}
              </>
            )}
            {ctx.objectType && (
              <Badge tone="neutral" mono>
                {t("markingJit.objectContext")}: {ctx.objectType}
                {ctx.primaryKey ? `/${ctx.primaryKey}` : ""}
              </Badge>
            )}
          </div>
        </div>
        <Button
          size="sm"
          variant="primary"
          icon={<KeyRound size={13} />}
          onClick={() => {
            setSubmitErr("");
            setOpen(true);
          }}
          data-testid="open-jit-elevation-btn"
        >
          {t("markingJit.btnRequestJit")}
        </Button>
      </div>

      <Modal
        open={open}
        onClose={() => setOpen(false)}
        title={t("markingJit.modalTitle")}
        footer={
          <>
            <Button onClick={() => setOpen(false)}>{t("common.cancel")}</Button>
            <Button
              variant="primary"
              loading={busy}
              disabled={!justification.trim() || ctx.missingMarkings.length === 0}
              onClick={() => void handleSubmit()}
              data-testid="submit-jit-elevation-btn"
            >
              {t("markingJit.btnSubmitJit")}
            </Button>
          </>
        }
      >
        <div className="space-y-3">
          <p className="text-[12px] m-0" style={{ color: "var(--text-muted)" }}>
            {t("markingJit.modalSubtitle")}
          </p>
          <div className="space-y-1">
            <div className="text-[12px] font-medium">{t("markingJit.missingLabel")}</div>
            <div className="flex flex-wrap gap-1.5">
              {ctx.missingMarkings.map((m) => (
                <Badge key={m} tone="red" mono>
                  {m}
                </Badge>
              ))}
            </div>
          </div>
          {ctx.objectType && (
            <div className="text-[12px] font-mono-num" style={{ color: "var(--text-secondary)" }}>
              {t("markingJit.objectContext")}: {ctx.objectType}
              {ctx.primaryKey ? ` / ${ctx.primaryKey}` : ""}
            </div>
          )}
          <div className="space-y-1">
            <label className="text-[12px] font-medium flex items-center gap-1.5">
              <Clock size={12} />
              {t("markingJit.durationLabel")}
            </label>
            <Select
              value={String(durationMinutes)}
              onChange={(e) => setDurationMinutes(Number(e.target.value))}
              data-testid="jit-duration-select"
            >
              <option value="15">{t("markingJit.duration15m")}</option>
              <option value="60">{t("markingJit.duration60m")}</option>
              <option value="240">{t("markingJit.duration240m")}</option>
              <option value="1440">{t("markingJit.duration1440m")}</option>
            </Select>
          </div>
          <div className="space-y-1">
            <label className="text-[12px] font-medium">{t("markingJit.justificationLabel")}</label>
            <Textarea
              rows={3}
              value={justification}
              onChange={(e) => setJustification(e.target.value)}
              placeholder={t("markingJit.justificationPlaceholder")}
              data-testid="jit-justification-input"
            />
          </div>
          {submitErr && (
            <div className="text-[12px]" style={{ color: "var(--danger-text, #dc2626)" }}>
              {submitErr}
            </div>
          )}
        </div>
      </Modal>
    </>
  );
};
