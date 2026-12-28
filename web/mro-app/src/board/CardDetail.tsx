import { Dialog, Heading, Modal, ModalOverlay } from "react-aria-components";
import { Clock, Plane, UserCheck, X } from "lucide-react";
import type { WorkOrder, WorkOrderStatus } from "../types";
import Avatar from "./Avatar.tsx";
import { LISTS, STATUS_TITLE, dueState, formatDue, formatRemaining, moveKind, priorityOf } from "./model";

export default function CardDetail(props: {
  order: WorkOrder;
  now: number;
  onClose: () => void;
  onMove: (to: WorkOrderStatus) => void;
  onAssign: () => void;
  onGround: () => void;
}) {
  const o = props.order;
  const pr = priorityOf(o);
  const due = dueState(o, props.now);

  const targets = LISTS.filter((l) => {
    const k = moveKind(o.status, l.status);
    return k === "update" || k === "assign";
  });

  return (
    <ModalOverlay
      isOpen
      isDismissable
      onOpenChange={(open) => {
        if (!open) props.onClose();
      }}
      className="mro-modal-overlay"
    >
      <Modal className="mro-modal mro-modal-wide">
        <Dialog className="mro-dialog" aria-label={o.summary}>
          <div className="mro-dialog-head">
            <div>
              <Heading slot="title" className="mro-dialog-title">
                {o.summary}
              </Heading>
              <div className="muted" style={{ marginTop: 4 }}>
                状态 <strong>{STATUS_TITLE[o.status]}</strong> · <span className="mro-mono">{o.workOrderId}</span>
              </div>
            </div>
            <button type="button" className="btn" onClick={props.onClose} aria-label="关闭工单详情">
              <X size={15} />
            </button>
          </div>

          <div className="detail-body">
            <div>
              <div className="detail-row">
                {pr && (
                  <div>
                    <div className="field-label">优先级</div>
                    <span className="label label-lg" style={{ background: pr.color }}>
                      P{pr.level} {pr.name}
                    </span>
                  </div>
                )}
                <div>
                  <div className="field-label">执勤技师</div>
                  {o.technician ? (
                    <span style={{ display: "inline-flex", alignItems: "center", gap: 8 }}>
                      <Avatar id={o.technician.technicianId} name={o.technician.name} size={28} />
                      <span>
                        {o.technician.name} <span className="muted">{o.technician.email}</span>
                      </span>
                    </span>
                  ) : (
                    <span className="muted">未指派</span>
                  )}
                </div>
                {o.dueAt && (
                  <div>
                    <div className="field-label">截止时间</div>
                    <span className={`badge badge-due due-${due ?? "later"} ${due === "overdue" ? "mro-due-overdue" : ""}`}>
                      <Clock size={12} aria-hidden="true" /> {formatRemaining(o.dueAt, props.now, due)} ({formatDue(o.dueAt)})
                    </span>
                  </div>
                )}
              </div>

              <h3 className="section-title">工单描述</h3>
              <div className={o.description ? "description" : "description muted"}>{o.description || "暂无描述信息。"}</div>

              <h3 className="section-title">关联航空器</h3>
              <div className="aircraft">
                <div>
                  <div className="field-label">注册号</div>
                  <strong className="mro-mono">{o.tailNumber}</strong>
                </div>
                <div>
                  <div className="field-label">机型</div>
                  {o.aircraft?.model ?? "—"}
                </div>
                <div>
                  <div className="field-label">航站 / 基地</div>
                  {o.aircraft?.baseAirport ?? "—"}
                </div>
                <div>
                  <div className="field-label">累计飞行小时</div>
                  <span className="mro-mono">{o.aircraft?.flightHours ?? "—"}</span>
                </div>
                <div>
                  <div className="field-label">适航状态</div>
                  <span className={o.aircraft?.status === "GROUNDED" ? "pill pill-red" : "pill pill-green"}>
                    {o.aircraft?.status === "GROUNDED" ? "已停场 (GROUNDED)" : o.aircraft?.status ?? "未知"}
                  </span>
                </div>
              </div>
            </div>

            <aside className="detail-side">
              <div className="side-title">调度操作</div>
              {o.status === "OPEN" && (
                <button type="button" className="side-btn side-primary" onClick={props.onAssign}>
                  <UserCheck size={14} aria-hidden="true" /> 指派技师并开工
                </button>
              )}
              {o.aircraft?.status !== "GROUNDED" && (
                <button type="button" className="side-btn side-danger" onClick={props.onGround}>
                  <Plane size={14} aria-hidden="true" /> 停场该飞机
                </button>
              )}
              <div className="side-title">流转状态</div>
              {targets.length === 0 && <div className="muted">当前状态无可用流转</div>}
              {targets.map((l) => (
                <button
                  key={l.status}
                  type="button"
                  className="side-btn"
                  onClick={() => (moveKind(o.status, l.status) === "assign" ? props.onAssign() : props.onMove(l.status))}
                >
                  <span className="list-dot" style={{ background: l.accent }} /> 移动到：{l.title}
                </button>
              ))}
            </aside>
          </div>
        </Dialog>
      </Modal>
    </ModalOverlay>
  );
}
