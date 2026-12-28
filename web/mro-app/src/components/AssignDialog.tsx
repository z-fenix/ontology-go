import { useEffect, useState } from "react";
import { Dialog, Heading, Modal, ModalOverlay } from "react-aria-components";
import type { ActionResult, Page, Technician, WorkOrder } from "../types";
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

const TECHNICIANS_QUERY = `
query Technicians($pageSize: Int!) {
  technicianSearch(pageSize: $pageSize, orderBy: [{ field: name, direction: ASC }]) {
    data {
      technicianId
      name
      email
      baseAirport
    }
  }
}`;

type TechnicianRow = Technician & { baseAirport: string | null };

type Loaded = { state: "loading" } | { state: "error"; message: string } | { state: "ready"; rows: TechnicianRow[] };

export default function AssignDialog(props: { workOrder: WorkOrder; onClose: () => void; onDone: () => void }) {
  const [techs, setTechs] = useState<Loaded>({ state: "loading" });
  const [technicianId, setTechnicianId] = useState<string | null>(props.workOrder.technicianId);
  const [note, setNote] = useState("");
  const [busy, setBusy] = useState(false);
  const [error, setError] = useState<string | null>(null);
  const [attempt, setAttempt] = useState(0);

  useEffect(() => {
    let cancelled = false;
    setTechs({ state: "loading" });
    gql<{ technicianSearch: Page<TechnicianRow> }>(TECHNICIANS_QUERY, { pageSize: 100 })
      .then((data) => {
        if (cancelled) return;
        const rows = data.technicianSearch.data;
        setTechs({ state: "ready", rows });
        setTechnicianId((cur) => (cur && rows.some((t) => t.technicianId === cur) ? cur : rows[0]?.technicianId ?? null));
      })
      .catch((e: unknown) => {
        if (!cancelled) setTechs({ state: "error", message: errorText(e) });
      });
    return () => {
      cancelled = true;
    };
  }, [attempt]);

  async function submit() {
    if (!technicianId) return;
    setBusy(true);
    setError(null);
    try {
      await gql<{ assignWorkOrder: ActionResult }>(ASSIGN_MUTATION, {
        params: { workOrder: props.workOrder.workOrderId, technician: technicianId, note: note || null },
      });
      props.onDone();
    } catch (e) {
      // Preserve form state on API error so dispatchers do not lose their input.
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
      <Modal className="mro-modal" data-testid="assign-technician-dialog">
        <Dialog className="mro-dialog">
          <Heading slot="title" className="mro-dialog-title">
            指派执勤技师
          </Heading>
          <p className="muted" style={{ margin: 0 }}>
            <span className="mro-mono">{props.workOrder.workOrderId}</span> · {props.workOrder.summary}
          </p>

          {error && (
            <div className="err" role="alert">
              {error}
            </div>
          )}

          {techs.state === "loading" && (
            <div className="pick-list" aria-busy="true">
              {[0, 1, 2].map((i) => (
                <div className="pick skeleton" key={i} style={{ minHeight: 46 }} />
              ))}
            </div>
          )}

          {techs.state === "error" && (
            <div className="err" role="alert">
              技师列表加载失败：{techs.message}{" "}
              <button type="button" className="btn" onClick={() => setAttempt((n) => n + 1)}>
                重试
              </button>
            </div>
          )}

          {techs.state === "ready" && techs.rows.length === 0 && (
            <div className="hint">当前没有可指派的执勤技师。</div>
          )}

          {techs.state === "ready" && techs.rows.length > 0 && (
            <div className="pick-list" role="radiogroup" aria-label="选择执勤技师">
              {techs.rows.map((t) => (
                <button
                  key={t.technicianId}
                  type="button"
                  role="radio"
                  aria-checked={technicianId === t.technicianId}
                  className={technicianId === t.technicianId ? "pick pick-on" : "pick"}
                  onClick={() => setTechnicianId(t.technicianId)}
                >
                  <Avatar id={t.technicianId} name={t.name} size={30} />
                  <span>
                    {t.name}
                    <span className="muted mro-mono">
                      {" "}
                      {t.technicianId}
                      {t.baseAirport ? ` · ${t.baseAirport}` : ""}
                    </span>
                  </span>
                </button>
              ))}
            </div>
          )}

          <label className="field-label" htmlFor="assign-note-input">
            交接备注（可选，最多 500 字）
          </label>
          <textarea
            id="assign-note-input"
            className="mro-textarea"
            value={note}
            onChange={(e) => setNote(e.target.value)}
            rows={3}
            maxLength={500}
          />
          <p className="hint" style={{ margin: 0 }}>
            指派后工单将进入「处理中」，并同步至维修系统、通知对应技师。
          </p>
          <div className="actions">
            <button type="button" className="btn" onClick={props.onClose} disabled={busy}>
              取消
            </button>
            <button type="button" className="btn btn-primary" onClick={() => void submit()} disabled={busy || !technicianId}>
              {busy ? "提交中…" : "确认指派"}
            </button>
          </div>
        </Dialog>
      </Modal>
    </ModalOverlay>
  );
}
