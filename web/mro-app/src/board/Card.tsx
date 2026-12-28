import type { DragEvent } from "react";
import { Button as AriaButton, Menu, MenuItem, MenuTrigger, Popover } from "react-aria-components";
import { ArrowRightLeft, Clock, MapPin, Plane } from "lucide-react";
import type { WorkOrder, WorkOrderStatus } from "../types";
import Avatar from "./Avatar.tsx";
import { LISTS, dueState, formatDue, formatRemaining, priorityOf } from "./model";

export default function Card(props: {
  order: WorkOrder;
  now: number;
  dragging: boolean;
  pending: boolean;
  onOpen: () => void;
  onMove: (to: WorkOrderStatus) => void;
  onDragStart: (e: DragEvent<HTMLDivElement>) => void;
  onDragEnd: () => void;
}) {
  const o = props.order;
  const pr = priorityOf(o);
  const due = dueState(o, props.now);
  const grounded = o.aircraft?.status === "GROUNDED";
  const moveTargets = LISTS.filter((l) => l.status !== o.status);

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
        if (e.target !== e.currentTarget) return;
        if (e.key === "Enter" || e.key === " ") {
          e.preventDefault();
          props.onOpen();
        }
      }}
      role="button"
      tabIndex={0}
      aria-label={`${o.workOrderId} ${o.summary}`}
      data-testid={`mro-card-${o.workOrderId}`}
    >
      {grounded && <div className="mro-grounded-stripe" data-testid={`grounded-stripe-${o.workOrderId}`} aria-hidden="true" />}

      <div className="card-top-row">
        <div className="card-labels">
          {pr && (
            <span className="label" style={{ background: pr.color }} title={`优先级 P${pr.level} ${pr.name}`}>
              P{pr.level} {pr.name}
            </span>
          )}
          {grounded && (
            <span className="label label-grounded" data-testid={`grounded-badge-${o.workOrderId}`}>
              <Plane size={11} aria-hidden="true" /> 已停场
            </span>
          )}
        </div>

        {/* Keyboard-accessible move menu sharing the exact transition handler as drag-and-drop */}
        <div onClick={(e) => e.stopPropagation()} onKeyDown={(e) => e.stopPropagation()}>
          <MenuTrigger>
            <AriaButton
              className="card-move-btn"
              isDisabled={props.pending}
              aria-label={`移动工单 ${o.workOrderId}`}
              data-testid={`move-menu-trigger-${o.workOrderId}`}
            >
              <ArrowRightLeft size={11} aria-hidden="true" /> 移动到...
            </AriaButton>
            <Popover className="mro-popover" placement="bottom end">
              <Menu
                className="mro-menu"
                aria-label={`选择 ${o.workOrderId} 目标状态`}
                onAction={(key) => props.onMove(String(key) as WorkOrderStatus)}
              >
                {moveTargets.map((target) => (
                  <MenuItem key={target.status} id={target.status} className="mro-menu-item">
                    <span style={{ display: "inline-flex", alignItems: "center", gap: 6 }}>
                      <span className="list-dot" style={{ background: target.accent }} />
                      移动到：{target.title}
                    </span>
                  </MenuItem>
                ))}
              </Menu>
            </Popover>
          </MenuTrigger>
        </div>
      </div>

      <div className="card-title">{o.summary}</div>

      <div className="card-badges">
        <span className="badge badge-tail" title={o.aircraft?.model ?? undefined}>
          <Plane size={11} aria-hidden="true" /> {o.tailNumber}
        </span>
        <span className="badge badge-id">{o.workOrderId}</span>
        {o.aircraft?.baseAirport && (
          <span className="badge">
            <MapPin size={11} aria-hidden="true" /> {o.aircraft.baseAirport}
          </span>
        )}
        {o.dueAt && due && (
          <span
            className={`badge badge-due due-${due} ${due === "overdue" ? "mro-due-overdue" : ""}`}
            title={`截止时间：${formatDue(o.dueAt)}`}
            data-testid={`remaining-chip-${o.workOrderId}`}
          >
            <Clock size={11} aria-hidden="true" /> {formatRemaining(o.dueAt, props.now, due)}
          </span>
        )}
        <span className="card-spacer" />
        {o.technician ? (
          <Avatar id={o.technician.technicianId} name={o.technician.name} size={26} />
        ) : (
          <span className="badge" title="尚未指派技师">
            未指派
          </span>
        )}
      </div>
      {props.pending && <div className="card-pending">状态更新中…</div>}
    </div>
  );
}
