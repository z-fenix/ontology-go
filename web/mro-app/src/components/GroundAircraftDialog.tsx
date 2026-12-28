import { useState } from "react";
import { Dialog, Heading, Modal, ModalOverlay } from "react-aria-components";
import { Plane } from "lucide-react";
import { gql } from "../api";
import type { ActionResult } from "../types";
import { errorText } from "../board/model";

const GROUND_MUTATION = `
mutation Ground($params: GroundAircraftInput!) {
  groundAircraft(parameters: $params) {
    actionRid
    status
    edits
  }
}`;

export default function GroundAircraftDialog(props: { tailNumber: string; onClose: () => void; onDone: () => void }) {
  const [reason, setReason] = useState("");
  const [busy, setBusy] = useState(false);
  const [error, setError] = useState<string | null>(null);

  async function submit() {
    const trimmed = reason.trim();
    if (trimmed.length < 1 || trimmed.length > 500) {
      setError("停场原因必填（1–500 字），请补充后重试。");
      return;
    }
    setBusy(true);
    setError(null);
    try {
      await gql<{ groundAircraft: ActionResult }>(GROUND_MUTATION, {
        params: { aircraft: props.tailNumber, reason: trimmed },
      });
      props.onDone();
    } catch (e) {
      // Keep dialog open and preserve reason input on failure.
      setError(errorText(e));
    } finally {
      setBusy(false);
    }
  }

  return (
    <ModalOverlay
      isOpen
      isDismissable={!busy}
      onOpenChange={(open) => {
        if (!open && !busy) props.onClose();
      }}
      className="mro-modal-overlay"
    >
      <Modal className="mro-modal mro-modal-danger" data-testid="ground-aircraft-dialog">
        <Dialog className="mro-dialog" role="alertdialog">
          <Heading slot="title" className="mro-dialog-title" style={{ display: "flex", alignItems: "center", gap: 8 }}>
            <Plane size={17} aria-hidden="true" />
            <span>
              停场航空器 <span className="mro-mono">{props.tailNumber}</span>
            </span>
          </Heading>
          {error && (
            <div className="err" role="alert" data-testid="ground-error">
              {error}
            </div>
          )}
          <label className="field-label" htmlFor="ground-reason-input">
            停场原因 <span style={{ color: "var(--mro-danger)" }}>必填 (1–500 字)</span>
          </label>
          <textarea
            id="ground-reason-input"
            className="mro-textarea"
            value={reason}
            onChange={(e) => setReason(e.target.value)}
            rows={3}
            maxLength={500}
            placeholder="例如：鸟击导致左发叶片损伤，需停场探伤检查"
            autoFocus
          />
          <ul className="consequences">
            <li>航空器适航状态更新为 GROUNDED（已停场）</li>
            <li>该航空器所有待处理工单自动提升至最高优先级 P1 紧急</li>
            <li>自动创建一张停场适航检查工单</li>
          </ul>
          <div className="actions">
            <button type="button" className="btn" onClick={props.onClose} disabled={busy}>
              取消
            </button>
            <button type="button" className="btn btn-danger" onClick={() => void submit()} disabled={busy}>
              {busy ? "提交中…" : "确认停场"}
            </button>
          </div>
        </Dialog>
      </Modal>
    </ModalOverlay>
  );
}
