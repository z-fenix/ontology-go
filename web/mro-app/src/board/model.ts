import type { WorkOrder, WorkOrderStatus } from "../types";
import { ApiError } from "../api";

export interface ListDef {
  status: WorkOrderStatus;
  title: string;
  accent: string;
}

export const LISTS: ListDef[] = [
  { status: "OPEN", title: "待处理", accent: "#0a55c4" },
  { status: "IN_PROGRESS", title: "处理中", accent: "#b7791f" },
  { status: "DONE", title: "已完成", accent: "#216e4e" },
  { status: "CANCELLED", title: "已取消", accent: "#6b778c" },
];

export const STATUS_TITLE: Record<WorkOrderStatus, string> = {
  OPEN: "待处理",
  IN_PROGRESS: "处理中",
  DONE: "已完成",
  CANCELLED: "已取消",
};

export interface PriorityDef {
  level: number;
  name: string;
  color: string;
}

export const PRIORITIES: PriorityDef[] = [
  { level: 1, name: "紧急", color: "#ae2e24" },
  { level: 2, name: "高", color: "#b65c02" },
  { level: 3, name: "标准", color: "#7f5f01" },
  { level: 4, name: "低", color: "#216e4e" },
  { level: 5, name: "最低", color: "#0a55c4" },
];

export function priorityOf(o: WorkOrder): PriorityDef | null {
  return PRIORITIES.find((p) => p.level === o.priority) ?? null;
}

export type Move = "same" | "assign" | "update" | "forbidden";

export function moveKind(from: WorkOrderStatus, to: WorkOrderStatus): Move {
  if (from === to) return "same";
  if (from === "OPEN" && to === "IN_PROGRESS") return "assign";
  const allowed: Record<WorkOrderStatus, WorkOrderStatus[]> = {
    OPEN: ["CANCELLED"],
    IN_PROGRESS: ["OPEN", "DONE", "CANCELLED"],
    DONE: ["IN_PROGRESS"],
    CANCELLED: ["OPEN"],
  };
  return allowed[from].includes(to) ? "update" : "forbidden";
}

export type DueState = "overdue" | "soon" | "later" | "done";

export function dueState(o: WorkOrder, now: number): DueState | null {
  if (!o.dueAt) return null;
  if (o.status === "DONE" || o.status === "CANCELLED") return "done";
  const t = Date.parse(o.dueAt);
  if (Number.isNaN(t)) return null;
  if (t < now) return "overdue";
  if (t - now < 24 * 3600 * 1000) return "soon";
  return "later";
}

export function formatDue(iso: string): string {
  const d = new Date(iso);
  if (Number.isNaN(d.getTime())) return iso;
  return `${d.getMonth() + 1}月${d.getDate()}日 ${String(d.getHours()).padStart(2, "0")}:${String(d.getMinutes()).padStart(2, "0")}`;
}

export function formatRemaining(iso: string, now: number, state: DueState | null): string {
  const t = Date.parse(iso);
  if (Number.isNaN(t)) return formatDue(iso);
  if (state === "done") return formatDue(iso);
  const diffMs = t - now;
  const absHours = Math.max(1, Math.round(Math.abs(diffMs) / 3600_000));
  if (diffMs < 0) {
    return absHours >= 24 ? `已超期 ${Math.round(absHours / 24)}天` : `已超期 ${absHours}h`;
  }
  return absHours >= 24 ? `剩余 ${Math.round(absHours / 24)}天` : `剩余 ${absHours}h`;
}

const AVATAR_COLORS = ["#1f845a", "#0a55c4", "#206a83", "#ae2e24", "#9a5b13", "#385a7c", "#216e4e", "#4b5d78"];

export function avatarColor(key: string): string {
  let h = 0;
  for (let i = 0; i < key.length; i++) h = (h * 31 + key.charCodeAt(i)) >>> 0;
  return AVATAR_COLORS[h % AVATAR_COLORS.length];
}

export function initials(name: string): string {
  const parts = name.trim().split(/\s+/);
  if (parts.length >= 2) return (parts[0][0] + parts[1][0]).toUpperCase();
  return name.slice(0, 2).toUpperCase();
}

export function errorText(e: unknown): string {
  if (e instanceof ApiError) return `${e.code ? `[${e.code}] ` : ""}${e.message}`;
  return e instanceof Error ? e.message : String(e);
}

export interface Filters {
  text: string;
  priorities: number[];
  groundedOnly: boolean;
  unassignedOnly: boolean;
}

export const NO_FILTERS: Filters = { text: "", priorities: [], groundedOnly: false, unassignedOnly: false };

export function matches(o: WorkOrder, f: Filters): boolean {
  if (f.priorities.length > 0 && !f.priorities.includes(o.priority ?? 0)) return false;
  if (f.groundedOnly && o.aircraft?.status !== "GROUNDED") return false;
  if (f.unassignedOnly && o.technicianId) return false;
  const q = f.text.trim().toLowerCase();
  if (!q) return true;
  return [o.workOrderId, o.summary, o.description ?? "", o.tailNumber, o.aircraft?.baseAirport ?? "", o.technician?.name ?? ""]
    .some((s) => s.toLowerCase().includes(q));
}

export function isFiltered(f: Filters): boolean {
  return f.text.trim() !== "" || f.priorities.length > 0 || f.groundedOnly || f.unassignedOnly;
}
