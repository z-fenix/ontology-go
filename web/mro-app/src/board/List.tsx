import { useState, type DragEvent } from "react";
import type { WorkOrder, WorkOrderStatus } from "../types";
import Card from "./Card.tsx";
import type { ListDef, Move } from "./model";

export default function List(props: {
  def: ListDef;
  orders: WorkOrder[];
  total: number;
  now: number;
  draggingId: string | null;
  pendingIds: Set<string>;
  dropKind: Move | null;
  onOpen: (o: WorkOrder) => void;
  onMove: (o: WorkOrder, to: WorkOrderStatus) => void;
  onDragStart: (o: WorkOrder, e: DragEvent<HTMLDivElement>) => void;
  onDragEnd: () => void;
  onDrop: () => void;
}) {
  const [over, setOver] = useState(false);
  const [collapsed, setCollapsed] = useState(false);
  const canDrop = props.dropKind === "assign" || props.dropKind === "update";
  const cls = [
    "list",
    props.draggingId && canDrop ? "drop-ok" : "",
    props.draggingId && props.dropKind === "forbidden" ? "drop-no" : "",
    over && canDrop ? "drop-over" : "",
    collapsed ? "is-collapsed" : "",
  ]
    .filter(Boolean)
    .join(" ");

  return (
    <section
      className={cls}
      data-testid={`mro-column-${props.def.status}`}
      onDragOver={(e) => {
        if (!canDrop) return;
        e.preventDefault();
        e.dataTransfer.dropEffect = "move";
        if (!over) setOver(true);
      }}
      onDragLeave={(e) => {
        if (!e.currentTarget.contains(e.relatedTarget as Node | null)) setOver(false);
      }}
      onDrop={(e) => {
        e.preventDefault();
        setOver(false);
        if (canDrop) props.onDrop();
      }}
      aria-label={props.def.title}
    >
      <header className="list-header" style={{ borderTopColor: props.def.accent }}>
        <button type="button" className="list-title" onClick={() => setCollapsed((c) => !c)} title={collapsed ? "展开" : "收起"}>
          <span className="list-dot" style={{ background: props.def.accent }} />
          {props.def.title}
        </button>
        <span className="list-count">
          {props.orders.length !== props.total ? `${props.orders.length}/${props.total}` : props.total}
        </span>
      </header>
      {!collapsed && (
        <div className="list-cards">
          {props.orders.map((o) => (
            <Card
              key={o.workOrderId}
              order={o}
              now={props.now}
              dragging={props.draggingId === o.workOrderId}
              pending={props.pendingIds.has(o.workOrderId)}
              onOpen={() => props.onOpen(o)}
              onMove={(to) => props.onMove(o, to)}
              onDragStart={(e) => props.onDragStart(o, e)}
              onDragEnd={props.onDragEnd}
            />
          ))}
          {props.orders.length === 0 && (
            <div className="list-empty">{props.draggingId && canDrop ? "松开放到此处" : "暂无工单"}</div>
          )}
          {props.draggingId && props.dropKind === "assign" && <div className="drop-hint">松开后选择执勤技师</div>}
          {props.draggingId && props.dropKind === "forbidden" && <div className="drop-hint drop-hint-no">不可流转至该状态</div>}
        </div>
      )}
    </section>
  );
}
