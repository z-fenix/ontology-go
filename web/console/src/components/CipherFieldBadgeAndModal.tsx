import { Eye, EyeOff, KeyRound, Lock, ShieldCheck } from "lucide-react";
import { useEffect, useState } from "react";
import { useTranslation } from "react-i18next";
import { decryptObjectCipherField, type SessionConfig } from "../api";
import { Badge, Button, Callout, FieldLabel, Modal, Textarea } from "../design-system";
import { translateApiError } from "../i18n/ontology";
import type { CipherFieldMeta } from "../types";

const AUTO_REMASK_SECONDS = 30;

export interface CipherFieldBadgeAndModalProps {
  session: SessionConfig;
  objectType: string;
  pk: string;
  property: string;
  maskedValue: unknown;
  meta: CipherFieldMeta;
  compact?: boolean;
}

export function CipherFieldBadgeAndModal({
  session,
  objectType,
  pk,
  property,
  maskedValue,
  meta,
  compact = false,
}: CipherFieldBadgeAndModalProps) {
  const { t } = useTranslation();
  const [modalOpen, setModalOpen] = useState(false);
  const [justification, setJustification] = useState("");
  const [busy, setBusy] = useState(false);
  const [error, setError] = useState("");
  const [revealed, setRevealed] = useState<string | null>(null);
  const [auditEventId, setAuditEventId] = useState("");
  const [secondsLeft, setSecondsLeft] = useState(0);

  // Reset revealed plaintext whenever target object/property changes.
  useEffect(() => {
    setRevealed(null);
    setAuditEventId("");
    setSecondsLeft(0);
  }, [objectType, pk, property]);

  // Auto-remask countdown timer (30s).
  useEffect(() => {
    if (revealed === null || secondsLeft <= 0) return;
    const timer = window.setTimeout(() => {
      if (secondsLeft <= 1) {
        setRevealed(null);
        setAuditEventId("");
        setSecondsLeft(0);
      } else {
        setSecondsLeft((s) => s - 1);
      }
    }, 1000);
    return () => window.clearTimeout(timer);
  }, [revealed, secondsLeft]);

  const handleHide = () => {
    setRevealed(null);
    setAuditEventId("");
    setSecondsLeft(0);
  };

  const handleConfirmDecrypt = async () => {
    const trimmed = justification.trim();
    setBusy(true);
    setError("");
    try {
      const res = await decryptObjectCipherField(session, objectType, pk, property, trimmed);
      const display =
        res.value === null || res.value === undefined || res.value === ""
          ? t("securityGovernance.cipherDecryptEmptyValue")
          : String(res.value);
      setRevealed(display);
      setAuditEventId(res.auditEventId || "");
      setSecondsLeft(AUTO_REMASK_SECONDS);
      setJustification("");
      setModalOpen(false);
    } catch (e) {
      setError(translateApiError(e, t));
    } finally {
      setBusy(false);
    }
  };

  const displayMask =
    maskedValue === null || maskedValue === undefined || maskedValue === ""
      ? "—"
      : String(maskedValue);

  return (
    <div
      className="inline-flex items-center gap-1.5 flex-wrap"
      data-testid={`cipher-field-${property}`}
      onClick={(e) => {
        if (compact) e.stopPropagation();
      }}
    >
      <Badge tone="blue" className="text-[10px]" title={`${t("securityGovernance.cipherBadgeLabel")} · ${meta.channel}`}>
        <Lock size={10} /> {t("securityGovernance.cipherBadgeLabel")} · {meta.channel}
      </Badge>

      {revealed !== null ? (
        <>
          <span
            className="font-mono-num font-semibold px-1.5 py-0.5 rounded border text-[12px]"
            style={{
              background: "var(--bg-surface-muted)",
              borderColor: "var(--border-subtle)",
              color: "var(--text-primary)",
            }}
            data-testid={`cipher-plaintext-${property}`}
          >
            {revealed}
          </span>
          <Badge tone="amber" className="text-[10px]" data-testid={`cipher-countdown-${property}`}>
            {t("securityGovernance.cipherDecryptCountdown", { seconds: secondsLeft })}
          </Badge>
          {auditEventId && !compact && (
            <Badge tone="green" className="text-[10px]" title={auditEventId}>
              <ShieldCheck size={10} /> {t("securityGovernance.cipherDecryptAuditRecorded")}
            </Badge>
          )}
          <Button
            size="xs"
            icon={<EyeOff size={11} />}
            onClick={handleHide}
            data-testid={`btn-cipher-hide-${property}`}
          >
            {t("securityGovernance.cipherBtnHide")}
          </Button>
        </>
      ) : (
        <>
          <span
            className="font-mono-num text-[12px]"
            style={{ color: "var(--text-secondary)" }}
            data-testid={`cipher-masked-${property}`}
          >
            {displayMask}
          </span>
          {meta.canDecrypt ? (
            <Button
              size="xs"
              icon={<Eye size={11} />}
              onClick={() => {
                setError("");
                setModalOpen(true);
              }}
              data-testid={`btn-cipher-decrypt-${property}`}
            >
              {t("securityGovernance.cipherBtnDecrypt")}
            </Button>
          ) : (
            !compact && (
              <span
                className="text-[10.5px]"
                style={{ color: "var(--text-muted)" }}
                title={t("securityGovernance.cipherNoLicenseHint")}
              >
                ({t("securityGovernance.cipherNoLicenseHint")})
              </span>
            )
          )}
        </>
      )}

      <Modal
        open={modalOpen}
        onClose={() => {
          if (!busy) setModalOpen(false);
        }}
        title={
          <span className="inline-flex items-center gap-2">
            <KeyRound size={15} />
            {t("securityGovernance.cipherDecryptModalTitle")}
          </span>
        }
        subtitle={t("securityGovernance.cipherDecryptModalSubtitle")}
        footer={
          <div className="flex items-center justify-end gap-2">
            <Button size="sm" disabled={busy} onClick={() => setModalOpen(false)}>
              {t("common.cancel")}
            </Button>
            <Button
              size="sm"
              variant="primary"
              loading={busy}
              onClick={() => void handleConfirmDecrypt()}
              data-testid="btn-cipher-decrypt-confirm"
            >
              {t("securityGovernance.cipherDecryptConfirm")}
            </Button>
          </div>
        }
      >
        <div className="flex flex-col gap-3" data-testid="cipher-decrypt-modal">
          <div
            className="rounded-lg border px-3 py-2 text-[12px] font-mono-num"
            style={{
              background: "var(--bg-surface-muted)",
              borderColor: "var(--border-subtle)",
              color: "var(--text-secondary)",
            }}
          >
            {t("securityGovernance.cipherDecryptFieldInfo", {
              objectType,
              pk,
              property,
              channel: meta.channel,
            })}
          </div>

          {error && <Callout tone="danger">{error}</Callout>}

          <div>
            <FieldLabel required>{t("securityGovernance.cipherDecryptJustificationLabel")}</FieldLabel>
            <Textarea
              className="w-full"
              rows={3}
              value={justification}
              onChange={(e) => setJustification(e.target.value)}
              placeholder={t("securityGovernance.cipherDecryptJustificationPlaceholder")}
              data-testid="input-cipher-decrypt-justification"
            />
          </div>
        </div>
      </Modal>
    </div>
  );
}
