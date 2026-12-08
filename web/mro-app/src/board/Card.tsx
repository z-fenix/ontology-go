import type { DragEvent } from "react";
import type { WorkOrder } from "../types";
import Avatar from "./Avatar.tsx";
import { dueState, formatDue, priorityOf } from "./model";

const DUE_LABEL = { overdue: "已逾期", soon: "即将到期", later: "", done: "" } as const;

export default function Card(props: {
  order: WorkOrder;
  now: number;
  dragging: boolean;
  pending: boolean;
  onOpen: () => void;
  onDragStart: (e: DragEvent<HTMLDivElement>) => void;
  onDragEnd: () => void;
}) {
  const o = props.order;
  const pr = priorityOf(o);
  const due = dueState(o, props.now);
  const grounded = o.aircraft?.status === "GROUNDED";
  const cls = ["card", props.dragging ? "is-dragging" : "", props.pending ? "is-pending" : "", grounded ? "is-grounded" : ""]
    .filter(Boolean)
    .join(" ");
  return (
    <div
      className={cls}
      draggable={!props.pending}
      onDragStart={props.onDragStart}
      onDragEnd={props.onDragEnd}
      onClick={props.onOpen}
      onKeyDown={(e) => {
        if (e.key === "Enter" || e.key === " ") {
          e.preventDefault();
          props.onOpen();
        }
      }}
      role="button"
      tabIndex={0}
      aria-label={`${o.workOrderId} ${o.summary}`}
    >
      <div className="card-labels">
        {pr && (
          <span className="label" style={{ background: pr.color }} title={`优先级 P${pr.level}`}>
            P{pr.level} · {pr.name}
          </span>
        )}
        {grounded && <span className="label label-grounded">✈ 已停场</span>}
      </div>
      <div className="card-title">{o.summary}</div>
      <div className="card-badges">
        <span className="badge badge-id">{o.workOrderId}</span>
        <span className="badge" title={o.aircraft?.model ?? undefined}>
          ✈ {o.tailNumber}
        </span>
        {o.dueAt && due && (
          <span className={`badge badge-due due-${due}`} title={DUE_LABEL[due] || "截止时间"}>
            ⏱ {formatDue(o.dueAt)}
          </span>
        )}
        {o.description && (
          <span className="badge" title="有描述">
            ≡
          </span>
        )}
        <span className="card-spacer" />
        {o.technician ? (
          <Avatar id={o.technician.technicianId} name={o.technician.name} size={26} />
        ) : (
          <span className="avatar avatar-empty" title="未指派">
            ?
          </span>
        )}
      </div>
      {props.pending && <div className="card-pending">更新中…</div>}
    </div>
  );
}
