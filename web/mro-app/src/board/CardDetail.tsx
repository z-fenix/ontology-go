import { useEffect } from "react";
import type { WorkOrder, WorkOrderStatus } from "../types";
import Avatar from "./Avatar.tsx";
import { LISTS, STATUS_TITLE, dueState, formatDue, moveKind, priorityOf } from "./model";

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

  useEffect(() => {
    const onKey = (e: KeyboardEvent) => {
      if (e.key === "Escape") props.onClose();
    };
    window.addEventListener("keydown", onKey);
    return () => window.removeEventListener("keydown", onKey);
  }, [props]);

  const targets = LISTS.filter((l) => {
    const k = moveKind(o.status, l.status);
    return k === "update" || k === "assign";
  });

  return (
    <div className="modal-backdrop" onClick={props.onClose}>
      <div className="detail" role="dialog" aria-modal="true" aria-label={o.summary} onClick={(e) => e.stopPropagation()}>
        <button className="detail-close" onClick={props.onClose} aria-label="关闭">
          ×
        </button>
        <div className="detail-head">
          <div className="detail-icon">▤</div>
          <div>
            <h2>{o.summary}</h2>
            <div className="detail-sub">
              在列表 <strong>{STATUS_TITLE[o.status]}</strong> 中 · {o.workOrderId}
            </div>
          </div>
        </div>

        <div className="detail-body">
          <div className="detail-main">
            <div className="detail-row">
              {pr && (
                <div className="field">
                  <div className="field-label">优先级</div>
                  <span className="label label-lg" style={{ background: pr.color }}>
                    P{pr.level} · {pr.name}
                  </span>
                </div>
              )}
              <div className="field">
                <div className="field-label">负责人</div>
                {o.technician ? (
                  <span className="person">
                    <Avatar id={o.technician.technicianId} name={o.technician.name} size={32} />
                    <span>
                      {o.technician.name}
                      <span className="muted"> {o.technician.email}</span>
                    </span>
                  </span>
                ) : (
                  <span className="muted">未指派</span>
                )}
              </div>
              {o.dueAt && (
                <div className="field">
                  <div className="field-label">截止时间</div>
                  <span className={`badge badge-due badge-lg due-${due ?? "later"}`}>
                    ⏱ {formatDue(o.dueAt)}
                    {due === "overdue" ? " · 已逾期" : due === "soon" ? " · 24 小时内" : ""}
                  </span>
                </div>
              )}
            </div>

            <h3 className="section-title">≡ 描述</h3>
            <div className={o.description ? "description" : "description muted"}>{o.description || "没有描述。"}</div>

            <h3 className="section-title">✈ 飞机</h3>
            <div className="aircraft">
              <div>
                <div className="field-label">机号</div>
                <strong>{o.tailNumber}</strong>
              </div>
              <div>
                <div className="field-label">机型</div>
                {o.aircraft?.model ?? "—"}
              </div>
              <div>
                <div className="field-label">基地</div>
                {o.aircraft?.baseAirport ?? "—"}
              </div>
              <div>
                <div className="field-label">飞行小时</div>
                {o.aircraft?.flightHours ?? "—"}
              </div>
              <div>
                <div className="field-label">状态</div>
                <span className={o.aircraft?.status === "GROUNDED" ? "pill pill-red" : "pill pill-green"}>
                  {o.aircraft?.status ?? "未知"}
                </span>
              </div>
            </div>
          </div>

          <aside className="detail-side">
            <div className="side-title">操作</div>
            {o.status === "OPEN" && (
              <button className="side-btn side-primary" onClick={props.onAssign}>
                👤 指派技师并开始
              </button>
            )}
            {o.aircraft?.status !== "GROUNDED" && (
              <button className="side-btn side-danger" onClick={props.onGround}>
                ✈ 停场该飞机
              </button>
            )}
            <div className="side-title">移动到</div>
            {targets.length === 0 && <div className="muted small">当前状态没有可用的流转</div>}
            {targets.map((l) => (
              <button
                key={l.status}
                className="side-btn"
                onClick={() => (moveKind(o.status, l.status) === "assign" ? props.onAssign() : props.onMove(l.status))}
              >
                <span className="list-dot" style={{ background: l.accent }} /> {l.title}
              </button>
            ))}
          </aside>
        </div>
      </div>
    </div>
  );
}
