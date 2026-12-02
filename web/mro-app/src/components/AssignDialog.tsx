import { useState } from "react";
import type { Technician, WorkOrder } from "../types";
import { gql, ApiError } from "../api";
import type { ActionResult } from "../types";

const ASSIGN_MUTATION = `
mutation Assign($params: AssignWorkOrderInput!) {
  assignWorkOrder(parameters: $params) {
    actionRid
    status
  }
}`;

// TECHNICIANS is a small, hand-picked list rather than a live technicianSearch query: the example
// ontology's Technician type has no authz block of its own, so listing every technician would
// need a dedicated query — out of scope for this demo. Replace with technicianSearch once that
// object type gets one.
const TECHNICIANS: Pick<Technician, "technicianId" | "name">[] = [
  { technicianId: "T-1", name: "Lee" },
  { technicianId: "T-2", name: "Chen" },
  { technicianId: "T-3", name: "Park" },
];

export default function AssignDialog(props: { workOrder: WorkOrder; onClose: () => void; onDone: () => void }) {
  const [technicianId, setTechnicianId] = useState(TECHNICIANS[0].technicianId);
  const [note, setNote] = useState("");
  const [busy, setBusy] = useState(false);
  const [error, setError] = useState<string | null>(null);

  async function submit() {
    setBusy(true);
    setError(null);
    try {
      const data = await gql<{ assignWorkOrder: ActionResult }>(ASSIGN_MUTATION, {
        params: { workOrder: props.workOrder.workOrderId, technician: technicianId, note: note || null },
      });
      // assignWorkOrder has a WRITEBACK side effect (internal/webhook), so a slow write-back
      // target can make this take a few seconds, or the status can come back other than
      // COMMITTED while it is still in flight — onDone() just refetches the board either way.
      void data.assignWorkOrder.status;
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
        <h3>指派工单 {props.workOrder.workOrderId}</h3>
        {error && <div className="err">{error}</div>}
        <label>技师</label>
        <select value={technicianId} onChange={(e) => setTechnicianId(e.target.value)}>
          {TECHNICIANS.map((t) => (
            <option key={t.technicianId} value={t.technicianId}>
              {t.name} ({t.technicianId})
            </option>
          ))}
        </select>
        <label>备注（可选）</label>
        <textarea value={note} onChange={(e) => setNote(e.target.value)} rows={3} />
        <div className="actions">
          <button onClick={props.onClose} disabled={busy}>
            取消
          </button>
          <button onClick={submit} disabled={busy}>
            {busy ? "提交中…" : "确认指派"}
          </button>
        </div>
      </div>
    </div>
  );
}
