import { useState } from "react";
import { gql, ApiError } from "../api";
import type { ActionResult } from "../types";

const GROUND_MUTATION = `
mutation Ground($params: GroundAircraftInput!) {
  groundAircraft(parameters: $params) {
    actionRid
    status
    edits
  }
}`;

// groundAircraft is function-backed (internal/action/functions/ground_aircraft.go): it also
// raises the priority of the aircraft's open work orders and opens an inspection work order, all
// in one transaction (acceptance case E14) — the board refetches afterwards to show that.
export default function GroundAircraftDialog(props: { tailNumber: string; onClose: () => void; onDone: () => void }) {
  const [reason, setReason] = useState("");
  const [busy, setBusy] = useState(false);
  const [error, setError] = useState<string | null>(null);

  async function submit() {
    if (!reason.trim()) {
      setError("请填写停场原因。");
      return;
    }
    setBusy(true);
    setError(null);
    try {
      await gql<{ groundAircraft: ActionResult }>(GROUND_MUTATION, {
        params: { aircraft: props.tailNumber, reason },
      });
      props.onDone();
    } catch (e) {
      setError(e instanceof ApiError ? `${e.code ? `[${e.code}] ` : ""}${e.message}` : String(e));
    } finally {
      setBusy(false);
    }
  }

  return (
    <div className="modal-backdrop" onClick={props.onClose}>
      <div className="modal" onClick={(e) => e.stopPropagation()}>
        <h3>停场飞机 {props.tailNumber}</h3>
        {error && <div className="err">{error}</div>}
        <label>原因</label>
        <textarea value={reason} onChange={(e) => setReason(e.target.value)} rows={3} placeholder="例如：鸟击" />
        <p className="hint">会把该飞机状态置为 GROUNDED，把它所有 OPEN 工单的优先级提到最高，并新建一张检查工单。</p>
        <div className="actions">
          <button onClick={props.onClose} disabled={busy}>
            取消
          </button>
          <button onClick={submit} disabled={busy}>
            {busy ? "提交中…" : "确认停场"}
          </button>
        </div>
      </div>
    </div>
  );
}
