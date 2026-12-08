import { useCallback, useEffect, useMemo, useRef, useState, type DragEvent } from "react";
import type { Page, WorkOrder, WorkOrderStatus } from "../types";
import { gql } from "../api";
import AssignDialog from "../components/AssignDialog.tsx";
import GroundAircraftDialog from "../components/GroundAircraftDialog.tsx";
import CardDetail from "./CardDetail.tsx";
import FilterBar from "./FilterBar.tsx";
import List from "./List.tsx";
import { ToastStack, useToasts } from "./Toasts.tsx";
import { BOARD_QUERY, UPDATE_STATUS_MUTATION } from "./queries";
import { LISTS, NO_FILTERS, STATUS_TITLE, errorText, matches, moveKind, type Filters } from "./model";

// The board polls (REFRESH_MS) rather than subscribing to a push channel; polling pauses while a
// card is being dragged or an action is in flight, so a refresh never snaps a card back mid-move.
const REFRESH_MS = 8000;

export default function Board() {
  const [orders, setOrders] = useState<WorkOrder[] | null>(null);
  const [visibility, setVisibility] = useState<string | null>(null);
  const [loadError, setLoadError] = useState<string | null>(null);
  const [filters, setFilters] = useState<Filters>(NO_FILTERS);
  const [dragging, setDragging] = useState<WorkOrder | null>(null);
  const [pending, setPending] = useState<Set<string>>(new Set());
  const [detailId, setDetailId] = useState<string | null>(null);
  const [assign, setAssign] = useState<WorkOrder | null>(null);
  const [ground, setGround] = useState<string | null>(null);
  const [now, setNow] = useState(() => Date.now());
  const [lastSync, setLastSync] = useState<number | null>(null);
  const busy = useRef(false);
  const { toasts, push, dismiss } = useToasts();

  const load = useCallback(async (force = false) => {
    if (busy.current && !force) return;
    try {
      const data = await gql<{ workOrderSearch: Page<WorkOrder> }>(BOARD_QUERY, { pageSize: 200 });
      setOrders(data.workOrderSearch.data);
      setVisibility(data.workOrderSearch.visibility);
      setLoadError(null);
      setNow(Date.now());
      setLastSync(Date.now());
    } catch (e) {
      setLoadError(errorText(e));
    }
  }, []);

  useEffect(() => {
    void load(true);
    const id = window.setInterval(() => void load(), REFRESH_MS);
    return () => window.clearInterval(id);
  }, [load]);

  const visible = useMemo(() => (orders ?? []).filter((o) => matches(o, filters)), [orders, filters]);
  const detail = useMemo(() => orders?.find((o) => o.workOrderId === detailId) ?? null, [orders, detailId]);

  function setPendingId(id: string, on: boolean) {
    setPending((cur) => {
      const next = new Set(cur);
      if (on) next.add(id);
      else next.delete(id);
      return next;
    });
  }

  async function move(o: WorkOrder, to: WorkOrderStatus) {
    const kind = moveKind(o.status, to);
    if (kind === "same") return;
    if (kind === "assign") {
      setAssign(o);
      return;
    }
    if (kind === "forbidden") {
      push("error", `不能把工单从「${STATUS_TITLE[o.status]}」移到「${STATUS_TITLE[to]}」`);
      return;
    }
    const from = o.status;
    busy.current = true;
    setPendingId(o.workOrderId, true);
    // Optimistic: move the card now, roll back if the action is rejected.
    setOrders((cur) => cur?.map((x) => (x.workOrderId === o.workOrderId ? { ...x, status: to } : x)) ?? cur);
    try {
      await gql(UPDATE_STATUS_MUTATION, { params: { workOrder: o.workOrderId, status: to } });
      push("success", `${o.workOrderId} 已移到「${STATUS_TITLE[to]}」`);
    } catch (e) {
      setOrders((cur) => cur?.map((x) => (x.workOrderId === o.workOrderId ? { ...x, status: from } : x)) ?? cur);
      push("error", errorText(e));
    } finally {
      setPendingId(o.workOrderId, false);
      busy.current = false;
      void load(true);
    }
  }

  function onDragStart(o: WorkOrder, e: DragEvent<HTMLDivElement>) {
    busy.current = true;
    e.dataTransfer.effectAllowed = "move";
    e.dataTransfer.setData("text/plain", o.workOrderId);
    // Let the browser take its drag snapshot before the card is styled as a placeholder.
    window.requestAnimationFrame(() => setDragging(o));
  }

  function onDragEnd() {
    setDragging(null);
    busy.current = false;
  }

  function afterDialog(message: string) {
    setAssign(null);
    setGround(null);
    push("success", message);
    void load(true);
  }

  const total = orders?.length ?? 0;
  const groundedCount = new Set((orders ?? []).filter((o) => o.aircraft?.status === "GROUNDED").map((o) => o.tailNumber)).size;
  const urgentCount = (orders ?? []).filter((o) => o.priority === 1 && o.status !== "DONE" && o.status !== "CANCELLED").length;

  return (
    <div className="board-page">
      <div className="board-bar">
        <div className="board-title">
          <h1>维修工单看板</h1>
          <div className="board-stats">
            <span>{total} 张工单</span>
            {urgentCount > 0 && <span className="stat-hot">{urgentCount} 张紧急</span>}
            {groundedCount > 0 && <span className="stat-hot">{groundedCount} 架停场</span>}
          </div>
        </div>
        <div className="board-sync">
          {visibility && (
            <span className="sync-pill" title="查询服务本次使用的可见性策略">
              权限：{visibility}
            </span>
          )}
          <button className="icon-btn" onClick={() => void load(true)} title="立即刷新">
            ⟳
          </button>
          {lastSync && <span className="sync-time">{new Date(lastSync).toLocaleTimeString()} 同步</span>}
        </div>
      </div>

      <FilterBar filters={filters} onChange={setFilters} shown={visible.length} total={total} />

      {loadError && (
        <div className="banner-error">
          <strong>加载失败：</strong>
          {loadError}
        </div>
      )}

      {orders === null && !loadError ? (
        <div className="lists">
          {LISTS.map((l) => (
            <section className="list" key={l.status}>
              <header className="list-header" style={{ borderTopColor: l.accent }}>
                <span className="list-title">{l.title}</span>
              </header>
              <div className="list-cards">
                {[0, 1, 2].map((i) => (
                  <div className="card skeleton" key={i} />
                ))}
              </div>
            </section>
          ))}
        </div>
      ) : (
        <div className="lists">
          {LISTS.map((l) => (
            <List
              key={l.status}
              def={l}
              orders={visible.filter((o) => o.status === l.status)}
              total={(orders ?? []).filter((o) => o.status === l.status).length}
              now={now}
              draggingId={dragging?.workOrderId ?? null}
              pendingIds={pending}
              dropKind={dragging ? moveKind(dragging.status, l.status) : null}
              onOpen={(o) => setDetailId(o.workOrderId)}
              onDragStart={onDragStart}
              onDragEnd={onDragEnd}
              onDrop={() => {
                const o = dragging;
                onDragEnd();
                if (o) void move(o, l.status);
              }}
            />
          ))}
        </div>
      )}

      {detail && !assign && !ground && (
        <CardDetail
          order={detail}
          now={now}
          onClose={() => setDetailId(null)}
          onMove={(to) => {
            setDetailId(null);
            void move(detail, to);
          }}
          onAssign={() => setAssign(detail)}
          onGround={() => setGround(detail.tailNumber)}
        />
      )}
      {assign && (
        <AssignDialog
          workOrder={assign}
          onClose={() => setAssign(null)}
          onDone={() => {
            setDetailId(null);
            afterDialog(`${assign.workOrderId} 已指派并开始处理`);
          }}
        />
      )}
      {ground && (
        <GroundAircraftDialog
          tailNumber={ground}
          onClose={() => setGround(null)}
          onDone={() => {
            setDetailId(null);
            afterDialog(`${ground} 已停场，相关工单已提升优先级`);
          }}
        />
      )}
      <ToastStack toasts={toasts} onDismiss={dismiss} />
    </div>
  );
}
