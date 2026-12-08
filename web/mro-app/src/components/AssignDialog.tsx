import { useState } from "react";
import type { ActionResult, Technician, WorkOrder } from "../types";
import { gql } from "../api";
import Avatar from "../board/Avatar.tsx";
import { errorText } from "../board/model";

const ASSIGN_MUTATION = `
mutation Assign($params: AssignWorkOrderInput!) {
  assignWorkOrder(parameters: $params) {
    actionRid
    status
  }
}`;

// TECHNICIANS is a small, hand-picked list rather than a live technicianSearch query: the example
// ontology's Technician type has no listing scenario of its own. Replace with technicianSearch
// once it gets one.
const TECHNICIANS: Pick<Technician, "technicianId" | "name">[] = [
  { technicianId: "T-1", name: "Lee" },
  { technicianId: "T-2", name: "Chen" },
  { technicianId: "T-3", name: "Park" },
];

export default function AssignDialog(props: { workOrder: WorkOrder; onClose: () => void; onDone: () => void }) {
  const [technicianId, setTechnicianId] = useState(props.workOrder.technicianId ?? TECHNICIANS[0].technicianId);
  const [note, setNote] = useState("");
  const [busy, setBusy] = useState(false);
  const [error, setError] = useState<string | null>(null);

  async function submit() {
    setBusy(true);
    setError(null);
    try {
      // assignWorkOrder has a WRITEBACK side effect, so a slow write-back target can make this
      // take a few seconds; onDone() refetches the board either way.
      await gql<{ assignWorkOrder: ActionResult }>(ASSIGN_MUTATION, {
        params: { workOrder: props.workOrder.workOrderId, technician: technicianId, note: note || null },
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
      <div className="modal" role="dialog" aria-modal="true" onClick={(e) => e.stopPropagation()}>
        <h3>指派技师</h3>
        <p className="modal-sub">
          {props.workOrder.workOrderId} · {props.workOrder.summary}
        </p>
        {error && <div className="err">{error}</div>}
        <div className="pick-list" role="radiogroup" aria-label="技师">
          {TECHNICIANS.map((t) => (
            <button
              key={t.technicianId}
              role="radio"
              aria-checked={technicianId === t.technicianId}
              className={technicianId === t.technicianId ? "pick pick-on" : "pick"}
              onClick={() => setTechnicianId(t.technicianId)}
            >
              <Avatar id={t.technicianId} name={t.name} size={30} />
              <span>
                {t.name}
                <span className="muted"> {t.technicianId}</span>
              </span>
            </button>
          ))}
        </div>
        <label>备注（可选）</label>
        <textarea value={note} onChange={(e) => setNote(e.target.value)} rows={3} maxLength={500} />
        <p className="hint">指派后工单进入「处理中」，并同步到维修系统、通知技师。</p>
        <div className="actions">
          <button className="btn" onClick={props.onClose} disabled={busy}>
            取消
          </button>
          <button className="btn btn-primary" onClick={submit} disabled={busy}>
            {busy ? "提交中…" : "确认指派"}
          </button>
        </div>
      </div>
    </div>
  );
}
