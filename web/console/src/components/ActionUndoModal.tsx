import { AlertTriangle, RotateCcw } from "lucide-react";
import { useEffect, useState } from "react";
import { useTranslation } from "react-i18next";
import { ApiError, undoActionRun, type SessionConfig } from "../api";
import { Badge, Button, Callout, FieldLabel, Input, Modal, useToast } from "../design-system";
import { getCurrentLocale } from "../i18n";
import { resolveLabel, translateApiError } from "../i18n/ontology";
import type { ActionRunRecord, CompiledOntology, UndoConflict } from "../types";

interface ActionUndoModalProps {
  open: boolean;
  run: ActionRunRecord | null;
  ontology: CompiledOntology;
  session: SessionConfig;
  onClose: () => void;
  onUndone: () => void;
}

export function ActionUndoModal({ open, run, ontology, session, onClose, onUndone }: ActionUndoModalProps) {
  const { t } = useTranslation();
  const locale = getCurrentLocale();
  const { toast } = useToast();

  const [reason, setReason] = useState("");
  const [busy, setBusy] = useState(false);
  const [errorText, setErrorText] = useState("");
  const [conflicts, setConflicts] = useState<UndoConflict[]>([]);
  const [writebackBlocked, setWritebackBlocked] = useState(false);

  useEffect(() => {
    if (open) {
      setReason("");
      setErrorText("");
      setConflicts([]);
      setWritebackBlocked(false);
    }
  }, [open, run?.actionRid]);

  if (!run) return null;

  const actSpec = ontology.actionTypes?.[run.actionType];
  const actLabel = resolveLabel(actSpec, locale, run.actionType);

  const executeUndo = async (opts: { force?: boolean; skipWriteback?: boolean } = {}) => {
    setBusy(true);
    setErrorText("");
    try {
      const res = await undoActionRun(session, run.actionRid, {
        reason: reason.trim() || undefined,
        force: opts.force,
        skipWriteback: opts.skipWriteback,
      });
      toast(
        t("actionUndo.successToast", {
          reverted: res.revertedActionRid.slice(0, 14),
          undo: res.undoActionRid.slice(0, 14),
        }),
        { tone: "success" },
      );
      onUndone();
      onClose();
    } catch (e) {
      if (e instanceof ApiError) {
        if (e.errorCode === "UNDO_CONFLICT") {
          const list = Array.isArray(e.details?.conflicts) ? (e.details?.conflicts as UndoConflict[]) : [];
          setConflicts(list);
        }
        if (e.errorCode === "UNDO_WRITEBACK_UNSUPPORTED") {
          setWritebackBlocked(true);
        }
      }
      setErrorText(translateApiError(e, t));
    } finally {
      setBusy(false);
    }
  };

  return (
    <Modal
      open={open}
      onClose={onClose}
      title={t("actionUndo.modalTitle")}
      width={620}
      footer={
        <>
          <Button onClick={onClose} disabled={busy}>
            {t("common.cancel")}
          </Button>
          {conflicts.length > 0 && (
            <Button
              variant="danger"
              icon={<RotateCcw size={13} />}
              loading={busy}
              onClick={() => void executeUndo({ force: true, skipWriteback: writebackBlocked })}
            >
              {t("actionUndo.btnForceConfirm")}
            </Button>
          )}
          {writebackBlocked && (
            <Button
              variant="danger"
              icon={<RotateCcw size={13} />}
              loading={busy}
              onClick={() => void executeUndo({ force: conflicts.length > 0, skipWriteback: true })}
            >
              {t("actionUndo.btnSkipWritebackConfirm")}
            </Button>
          )}
          <Button
            variant="primary"
            icon={<RotateCcw size={13} />}
            loading={busy}
            onClick={() => void executeUndo()}
          >
            {t("actionUndo.btnConfirm")}
          </Button>
        </>
      }
    >
      <div className="flex flex-col gap-3.5">
        <div
          className="rounded-lg border p-3 flex items-center justify-between gap-3 flex-wrap"
          style={{ borderColor: "var(--border-subtle)", background: "var(--bg-subtle)" }}
        >
          <div className="min-w-0">
            <div className="text-[13.5px] font-semibold truncate">{actLabel}</div>
            <div className="font-mono-num text-[11.5px] mt-0.5" style={{ color: "var(--text-muted)" }}>
              {run.actionRid} · {run.actorId}
            </div>
          </div>
          <Badge tone="blue" mono>
            {new Date(run.createdAt).toLocaleString(locale)}
          </Badge>
        </div>

        <p className="text-[12.5px] m-0" style={{ color: "var(--text-secondary)" }}>
          {t("actionUndo.modalDesc")}
        </p>

        <div>
          <FieldLabel>{t("actionUndo.reasonLabel")}</FieldLabel>
          <Input
            value={reason}
            onChange={(e) => setReason(e.target.value)}
            placeholder={t("actionUndo.reasonPlaceholder")}
          />
        </div>

        {errorText && (
          <Callout tone="danger" title={conflicts.length > 0 ? t("actionUndo.conflictTitle") : undefined}>
            {errorText}
          </Callout>
        )}

        {conflicts.length > 0 && (
          <div className="rounded-lg border overflow-hidden" style={{ borderColor: "var(--danger-border, var(--border-subtle))" }}>
            <div
              className="px-3 py-2 text-[12px] font-medium flex items-center gap-1.5"
              style={{ background: "var(--danger-soft, rgba(239,68,68,0.08))", color: "var(--danger-text)" }}
            >
              <AlertTriangle size={13} />
              <span>{t("actionUndo.conflictDesc")}</span>
            </div>
            <div className="overflow-x-auto">
              <table className="console-table compact">
                <thead>
                  <tr>
                    <th>{t("actionUndo.colObject")}</th>
                    <th>{t("actionUndo.colExpectedVer")}</th>
                    <th>{t("actionUndo.colCurrentVer")}</th>
                    <th>{t("actionUndo.colReason")}</th>
                  </tr>
                </thead>
                <tbody>
                  {conflicts.map((c, idx) => (
                    <tr key={`${c.objectType}:${c.pk}:${idx}`}>
                      <td className="font-mono-num font-semibold">
                        {c.objectType}/{c.pk}
                      </td>
                      <td className="font-mono-num">v{c.expectedVersion}</td>
                      <td className="font-mono-num">
                        v{c.currentVersion}
                        {c.currentDeleted ? (locale === "en-US" ? " (Deleted)" : "（已删除）") : ""}
                      </td>
                      <td className="text-[12px]">{c.reason}</td>
                    </tr>
                  ))}
                </tbody>
              </table>
            </div>
          </div>
        )}
      </div>
    </Modal>
  );
}
