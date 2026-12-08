import { useState } from "react";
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

// groundAircraft is function-backed: it also raises the priority of the aircraft's open work
// orders and opens an inspection work order, all in one transaction (acceptance case E14).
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
      setError(errorText(e));
    } finally {
      setBusy(false);
    }
  }

  return (
    <div className="modal-backdrop" onClick={busy ? undefined : props.onClose}>
      <div className="modal modal-danger" role="dialog" aria-modal="true" onClick={(e) => e.stopPropagation()}>
        <h3>✈ 停场飞机 {props.tailNumber}</h3>
        {error && <div className="err">{error}</div>}
        <label>停场原因</label>
        <textarea value={reason} onChange={(e) => setReason(e.target.value)} rows={3} placeholder="例如：鸟击" autoFocus />
        <ul className="consequences">
          <li>飞机状态改为 GROUNDED</li>
          <li>该飞机所有待处理工单的优先级提到最高</li>
          <li>新建一张停场检查工单</li>
        </ul>
        <div className="actions">
          <button className="btn" onClick={props.onClose} disabled={busy}>
            取消
          </button>
          <button className="btn btn-danger" onClick={submit} disabled={busy}>
            {busy ? "提交中…" : "确认停场"}
          </button>
        </div>
      </div>
    </div>
  );
}
