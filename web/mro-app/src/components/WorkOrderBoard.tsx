import { useCallback, useEffect, useState } from "react";
import type { Page, WorkOrder, WorkOrderStatus } from "../types";
import { gql, ApiError } from "../api";
import AssignDialog from "./AssignDialog.tsx";
import GroundAircraftDialog from "./GroundAircraftDialog.tsx";

const BOARD_QUERY = `
query Board($pageSize: Int!) {
  workOrderSearch(pageSize: $pageSize, orderBy: [{ field: priority, direction: ASC }]) {
    data {
      workOrderId
      summary
      status
      priority
      tailNumber
      technicianId
      aircraft { tailNumber status }
      technician { name }
    }
    visibility
    scanLimited
  }
}`;

const STATUSES: WorkOrderStatus[] = ["OPEN", "IN_PROGRESS", "DONE", "CANCELLED"];
const STATUS_LABEL: Record<WorkOrderStatus, string> = {
  OPEN: "待处理",
  IN_PROGRESS: "处理中",
  DONE: "已完成",
  CANCELLED: "已取消",
};

// REFRESH_MS: the board polls instead of subscribing to a push channel — the simplest way to show
// "near real-time" without a new transport. A true push model exists at the MCP layer
// (subscriptions/listen, Spec 3.4) but is not wired to a plain HTTP/GraphQL client here.
const REFRESH_MS = 8000;

export default function WorkOrderBoard() {
  const [orders, setOrders] = useState<WorkOrder[] | null>(null);
  const [visibility, setVisibility] = useState<string | null>(null);
  const [error, setError] = useState<string | null>(null);
  const [assign, setAssign] = useState<WorkOrder | null>(null);
  const [ground, setGround] = useState<string | null>(null);

  const load = useCallback(async () => {
    try {
      const data = await gql<{ workOrderSearch: Page<WorkOrder> }>(BOARD_QUERY, { pageSize: 100 });
      setOrders(data.workOrderSearch.data);
      setVisibility(data.workOrderSearch.visibility);
      setError(null);
    } catch (e) {
      setError(e instanceof ApiError ? `${e.code ? `[${e.code}] ` : ""}${e.message}` : String(e));
    }
  }, []);

  useEffect(() => {
    load();
    const id = setInterval(load, REFRESH_MS);
    return () => clearInterval(id);
  }, [load]);

  function closeDialogs() {
    setAssign(null);
    setGround(null);
  }
  function afterAction() {
    closeDialogs();
    load();
  }

  return (
    <div>
      {error && <div className="err">{error}</div>}
      {visibility && (
        <p className="hint">
          可见性策略：{visibility}（每 {REFRESH_MS / 1000}s 自动刷新一次 — 轮询，不是推送）
        </p>
      )}
      <div className="board">
        {STATUSES.map((status) => (
          <div className="column" key={status}>
            <h3>
              {STATUS_LABEL[status]} ({(orders ?? []).filter((o) => o.status === status).length})
            </h3>
            {(orders ?? [])
              .filter((o) => o.status === status)
              .map((o) => (
                <div className="card" key={o.workOrderId}>
                  <div className="id">{o.workOrderId}</div>
                  <div className="summary">{o.summary}</div>
                  <div className="meta">
                    <span>优先级 {o.priority ?? "—"}</span>
                    <span>
                      {o.tailNumber}
                      {o.aircraft?.status === "GROUNDED" ? "（已停场）" : ""}
                    </span>
                  </div>
                  <div className="meta">
                    <span>{o.technician ? `技师：${o.technician.name}` : "未指派"}</span>
                  </div>
                  {status === "OPEN" && <button onClick={() => setAssign(o)}>指派技师</button>}{" "}
                  <button onClick={() => setGround(o.tailNumber)}>停场该飞机</button>
                </div>
              ))}
          </div>
        ))}
      </div>
      {assign && <AssignDialog workOrder={assign} onClose={closeDialogs} onDone={afterAction} />}
      {ground && <GroundAircraftDialog tailNumber={ground} onClose={closeDialogs} onDone={afterAction} />}
    </div>
  );
}
