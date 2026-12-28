import { useCallback, useEffect, useMemo, useRef, useState, type DragEvent } from "react";
import { AlertTriangle, RefreshCw } from "lucide-react";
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

const REFRESH_MS = 8000;
const BOARD_PAGE_CAP = 200;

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
  const busyRef = useRef(false);
  const dialogOpenRef = useRef(false);
  const { toasts, push, dismiss } = useToasts();

  const dialogOpen = Boolean(detailId || assign || ground);
  dialogOpenRef.current = dialogOpen;

  const load = useCallback(async (force = false) => {
    if (!force && (busyRef.current || dialogOpenRef.current)) return;
    try {
      const data = await gql<{ workOrderSearch: Page<WorkOrder> }>(BOARD_QUERY, { pageSize: BOARD_PAGE_CAP });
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
    const id = window.setInterval(() => void load(false), REFRESH_MS);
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

  // Shared state-transition handler used by both drag-and-drop and keyboard "移动到..." menu.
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
    busyRef.current = true;
    setPendingId(o.workOrderId, true);
    setOrders((cur) => cur?.map((x) => (x.workOrderId === o.workOrderId ? { ...x, status: to } : x)) ?? cur);
    try {
      await gql(UPDATE_STATUS_MUTATION, { params: { workOrder: o.workOrderId, status: to } });
      push("success", `${o.workOrderId} 已移到「${STATUS_TITLE[to]}」`);
      void load(true);
    } catch (e) {
      // Failed transition strictly rolls back to original column and alerts user.
      setOrders((cur) => cur?.map((x) => (x.workOrderId === o.workOrderId ? { ...x, status: from } : x)) ?? cur);
      push("error", `流转失败，工单保留在原列：${errorText(e)}`);
    } finally {
      setPendingId(o.workOrderId, false);
      busyRef.current = false;
    }
  }

  function onDragStart(o: WorkOrder, e: DragEvent<HTMLDivElement>) {
    busyRef.current = true;
    e.dataTransfer.effectAllowed = "move";
    e.dataTransfer.setData("text/plain", o.workOrderId);
    window.requestAnimationFrame(() => setDragging(o));
  }

  function onDragEnd() {
    setDragging(null);
    busyRef.current = false;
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
  const pollingPaused = Boolean(dragging || pending.size > 0 || dialogOpen);

  return (
    <div className="board-page" data-testid="mro-hangar-board">
      <div className="board-bar">
        <div className="board-title">
          <h1>机库调度工单看板</h1>
          <div className="board-stats">
            <span className="stat-pill mro-mono">{total} 张工单</span>
            {urgentCount > 0 && <span className="stat-hot">{urgentCount} 张 P1 紧急</span>}
            {groundedCount > 0 && <span className="stat-hot">{groundedCount} 架停场飞机</span>}
          </div>
        </div>
        <div className="board-sync">
          {pollingPaused && <span className="sync-paused" data-testid="polling-paused-indicator">轮询已暂停</span>}
          {visibility && (
            <span className="sync-pill" title="查询服务当前应用的可见性策略">
              权限：{visibility}
            </span>
          )}
          <button type="button" className="mro-top-btn" onClick={() => void load(true)} title="立即同步">
            <RefreshCw size={13} aria-hidden="true" /> 刷新
          </button>
          {lastSync && <span className="mro-mono">{new Date(lastSync).toLocaleTimeString()} 同步</span>}
        </div>
      </div>

      <FilterBar filters={filters} onChange={setFilters} shown={visible.length} total={total} />

      {total >= BOARD_PAGE_CAP && (
        <div className="banner-warn" role="status" data-testid="board-cap-banner">
          <AlertTriangle size={15} aria-hidden="true" />
          <span>当前看板已达到单次加载上限（200 张工单）。如需查找其他工单，请使用上方筛选条件或切换到语义搜索。</span>
        </div>
      )}

      {loadError && (
        <div className="banner-error" role="alert">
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
              onMove={(o, to) => void move(o, to)}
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
            afterDialog(`${assign.workOrderId} 已指派技师并开始处理`);
          }}
        />
      )}
      {ground && (
        <GroundAircraftDialog
          tailNumber={ground}
          onClose={() => setGround(null)}
          onDone={() => {
            setDetailId(null);
            afterDialog(`${ground} 已执行停场并提升关联工单优先级`);
          }}
        />
      )}
      <ToastStack toasts={toasts} onDismiss={dismiss} />
    </div>
  );
}
