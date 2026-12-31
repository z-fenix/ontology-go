import {
  Bot,
  CalendarRange,
  Check,
  CheckCircle2,
  Edit3,
  Eye,
  FileText,
  FlaskConical,
  Grid3X3,
  GripVertical,
  Kanban,
  List,
  Lock,
  RotateCcw,
  Save,
  Send,
  Table2,
} from "lucide-react";
import { useCallback, useEffect, useMemo, useRef, useState } from "react";
import { useTranslation } from "react-i18next";
import {
  aggregateObjects,
  answerAgentClarification,
  createAgentSession,
  fetchMediaDocumentContent,
  getAgentSession,
  listMediaChunks,
  listMediaDocuments,
  listMediaSets,
  sendAgentMessage,
  transitionScenario,
  type AgentMessage,
  type AgentMessageFeedback,
  type ScenarioKPIMetricSpec,
  type ScenarioProposal,
  type SessionConfig,
} from "../api";
import { AgentClarificationCard } from "../components/AgentClarificationCard";
import { AgentMessageFeedbackBar } from "../components/AgentMessageFeedbackBar";
import { MarkdownContent } from "../components/MarkdownContent";
import { PdfCitationViewer } from "../components/PdfCitationViewer";
import {
  Badge,
  Button,
  Callout,
  Card,
  CardBody,
  CardHeader,
  EmptyState,
  FieldLabel,
  Input,
  Modal,
  Select,
  Spinner,
  useToast,
  type BadgeTone,
} from "../design-system";
import { getCurrentLocale } from "../i18n";
import type {
  CompiledOntology,
  MediaChunk,
  MediaDocument,
  ObjectView,
  PendingClarification,
  Property,
  WorkshopWidgetSpec,
} from "../types";
import { resolveEnumLabel, resolveLabel } from "../i18n/ontology";
import { bindRowToAction } from "../utils/objectReferences";
import { useRepeatableApply } from "../utils/repeatableApply";

export interface ObjectSetViewState {
  objectType: string;
  filters: Record<string, string>;
  searchText: string;
  rows: ObjectView[];
  loading: boolean;
  error?: string;
}

function statusTone(raw: string): BadgeTone {
  const s = raw.toUpperCase();
  if (["ACTIVE", "ONLINE", "COMPLETED", "DONE", "APPROVED", "READY", "HEALTHY", "OK"].includes(s)) return "green";
  if (["IN_PROGRESS", "PROCESSING", "PENDING", "OPEN", "IN_MAINTENANCE", "SCHEDULED", "WARNING"].includes(s))
    return "amber";
  if (["GROUNDED", "CANCELLED", "CRITICAL", "FAILED", "ERROR", "BLOCKED", "REJECTED", "OFFLINE"].includes(s))
    return "red";
  return "blue";
}

function barColor(raw: string): string {
  const tone = statusTone(raw);
  switch (tone) {
    case "green":
      return "#16a34a";
    case "amber":
      return "#d97706";
    case "red":
      return "#dc2626";
    default:
      return "#2563eb";
  }
}

function formatCompact(v: unknown): string {
  if (v === null || v === undefined || v === "") return "—";
  if (typeof v === "boolean") return v ? "true" : "false";
  if (typeof v === "object") return JSON.stringify(v);
  return String(v);
}

function enumOptionsFor(prop: Property | undefined, ontology: CompiledOntology): string[] {
  if (!prop) return [];
  return (
    prop.constraints?.enum ??
    (prop.valueType ? ontology.valueTypes?.[prop.valueType]?.constraints?.enum : undefined) ??
    []
  );
}

function coerceFieldValue(raw: string, prop: Property | undefined): unknown {
  const base = prop?.type?.base;
  if (base === "integer" || base === "long") {
    const n = Number(raw);
    return Number.isNaN(n) ? raw : Math.trunc(n);
  }
  if (base === "double" || base === "decimal") {
    const n = Number(raw);
    return Number.isNaN(n) ? raw : n;
  }
  if (base === "boolean") {
    return raw === "true" || raw === "1";
  }
  return raw;
}

// ============================================================================
// 1. Kanban Board Widget (drag-and-drop & quick move -> Action Service)
// ============================================================================

export function WorkshopKanbanWidget({
  ontology,
  session,
  widget,
  title,
  setState,
  selected,
  onSelect,
  onRefresh,
  onActionSuccess,
}: {
  ontology: CompiledOntology;
  session: SessionConfig;
  widget: WorkshopWidgetSpec;
  title: string;
  setState?: ObjectSetViewState;
  selected: ObjectView | null;
  onSelect: (obj: ObjectView) => void;
  onRefresh: () => void;
  onActionSuccess?: (obj: ObjectView) => void;
}) {
  const { t } = useTranslation();
  const locale = getCurrentLocale();
  const isEn = locale === "en-US";
  const { toast } = useToast();

  const otName = widget.objectType || setState?.objectType || "";
  const ot = ontology.objectTypes[otName];
  const groupPropName = widget.groupByProperty || "status";
  const groupProp = ot?.properties?.[groupPropName];
  const rows = setState?.rows ?? [];

  const [draggingPk, setDraggingPk] = useState<string | null>(null);
  const [dragOverCol, setDragOverCol] = useState<string | null>(null);
  const [movingPk, setMovingPk] = useState<string | null>(null);
  const submitAction = useRepeatableApply();
  const [actionErr, setActionErr] = useState<string | null>(null);

  const columns = useMemo(() => {
    const ordered: string[] = [];
    const seen = new Set<string>();
    for (const ev of enumOptionsFor(groupProp, ontology)) {
      if (!seen.has(ev)) {
        seen.add(ev);
        ordered.push(ev);
      }
    }
    for (const r of rows) {
      const val = String(r.properties?.[groupPropName] ?? "UNASSIGNED");
      if (!seen.has(val)) {
        seen.add(val);
        ordered.push(val);
      }
    }
    return ordered.length > 0 ? ordered : ["OPEN", "IN_PROGRESS", "DONE"];
  }, [groupProp, ontology, rows, groupPropName]);

  const cardFields = useMemo(() => {
    if (widget.columns && widget.columns.length > 0) {
      return widget.columns.filter((c) => c !== groupPropName).slice(0, 4);
    }
    return (ot?.propertyOrder ?? [])
      .filter((p) => p !== groupPropName && p !== ot?.primaryKey && ot?.properties?.[p]?.type?.base !== "vector")
      .slice(0, 3);
  }, [widget.columns, ot, groupPropName]);

  const moveCardToColumn = async (row: ObjectView, targetCol: string) => {
    const currentCol = String(row.properties?.[groupPropName] ?? "");
    if (currentCol === targetCol) return;
    if (!widget.actionType) {
      setActionErr(
        isEn
          ? "No actionType bound on this Kanban widget. Bind an ActionType to persist transitions."
          : "当前看板组件未绑定 actionType，请绑定动作类型以通过 Action Service 受控回写状态。",
      );
      return;
    }
    const bound = bindRowToAction(ontology, ontology.actionTypes?.[widget.actionType], widget.objectParam, row, t);
    if (bound.rejected) {
      setActionErr(bound.rejected);
      return;
    }
    setActionErr(null);
    setMovingPk(row.pk);
    try {
      const statusParam = widget.statusParam || groupPropName;
      const payload: Record<string, unknown> = { ...bound.params, [statusParam]: targetCol };
      const res = await submitAction(session, widget.actionType, payload, { objects: [row] });
      if (res.status === "PENDING_APPROVAL") {
        toast(
          isEn
            ? `Transition queued for approval (${res.approvalId || res.actionRid || "pending"})`
            : `状态流转已触发审批流程（${res.approvalId || res.actionRid || "待审批"}）`,
          { tone: "warning" },
        );
      } else {
        toast(
          isEn ? `${row.pk} moved to ${targetCol}` : `已通过动作回写将 ${row.pk} 流转至 ${targetCol}`,
          { tone: "success" },
        );
      }
      onRefresh();
      onActionSuccess?.(row);
    } catch (e) {
      const msg = (e as Error).message;
      setActionErr(`${row.pk} → ${targetCol}: ${msg}`);
    } finally {
      setMovingPk(null);
      setDraggingPk(null);
      setDragOverCol(null);
    }
  };

  return (
    <Card className="overflow-hidden h-full" data-testid={`workshop-kanban-${widget.id}`}>
      <CardHeader
        title={
          <span className="flex items-center gap-1.5">
            <Kanban size={14} style={{ color: "var(--accent)" }} />
            {title}
          </span>
        }
        action={
          <div className="flex items-center gap-1.5">
            <Badge tone="neutral" mono>
              group:{groupPropName}
            </Badge>
            {widget.actionType && (
              <Badge tone="blue" mono>
                ⚡ {widget.actionType}
              </Badge>
            )}
            <Badge mono>{rows.length}</Badge>
          </div>
        }
      />
      <CardBody className="flex flex-col gap-3">
        {actionErr && <Callout tone="warning">{actionErr}</Callout>}
        {setState?.error ? (
          <Callout tone="danger">{setState.error}</Callout>
        ) : setState?.loading ? (
          <div className="py-10 text-center">
            <Spinner label={isEn ? "Loading board..." : "正在加载看板泳道..."} />
          </div>
        ) : (
          <div
            className="grid gap-3 overflow-x-auto pb-1"
            style={{ gridTemplateColumns: `repeat(${Math.max(1, columns.length)}, minmax(220px, 1fr))` }}
          >
            {columns.map((colVal) => {
              const colRows = rows.filter((r) => String(r.properties?.[groupPropName] ?? "UNASSIGNED") === colVal);
              const colLabel = resolveEnumLabel(colVal, groupProp, ontology, locale);
              const isDropTarget = dragOverCol === colVal;
              return (
                <div
                  key={colVal}
                  data-testid={`kanban-col-${colVal}`}
                  onDragOver={(e) => {
                    e.preventDefault();
                    setDragOverCol(colVal);
                  }}
                  onDragLeave={() => {
                    if (dragOverCol === colVal) setDragOverCol(null);
                  }}
                  onDrop={(e) => {
                    e.preventDefault();
                    setDragOverCol(null);
                    const pk = e.dataTransfer.getData("text/plain") || draggingPk;
                    const found = rows.find((r) => r.pk === pk);
                    if (found) void moveCardToColumn(found, colVal);
                  }}
                  className="rounded-xl border p-2.5 flex flex-col gap-2 min-h-[240px] transition-colors"
                  style={{
                    borderColor: isDropTarget ? "var(--accent)" : "var(--border-subtle)",
                    background: isDropTarget ? "var(--accent-soft)" : "var(--bg-subtle)",
                  }}
                >
                  <div className="flex items-center justify-between gap-2 pb-1 border-b" style={{ borderColor: "var(--border-subtle)" }}>
                    <div className="flex items-center gap-1.5 min-w-0">
                      <Badge tone={statusTone(colVal)}>{colLabel.label}</Badge>
                      <span className="text-[10.5px] font-mono truncate" style={{ color: "var(--text-muted)" }}>
                        {colVal}
                      </span>
                    </div>
                    <Badge tone="neutral" mono>
                      {colRows.length}
                    </Badge>
                  </div>

                  <div className="flex flex-col gap-2 flex-1">
                    {colRows.map((row) => {
                      const isSel = selected?.pk === row.pk && selected?.type === row.type;
                      const isMoving = movingPk === row.pk;
                      const cardTitle = ot?.titleProperty
                        ? String(row.properties?.[ot.titleProperty] ?? row.pk)
                        : row.pk;
                      return (
                        <div
                          key={row.rid || row.pk}
                          draggable={Boolean(widget.actionType) && !isMoving}
                          onDragStart={(e) => {
                            setDraggingPk(row.pk);
                            e.dataTransfer.setData("text/plain", row.pk);
                            e.dataTransfer.effectAllowed = "move";
                          }}
                          onDragEnd={() => {
                            setDraggingPk(null);
                            setDragOverCol(null);
                          }}
                          onClick={() => onSelect(row)}
                          data-testid={`kanban-card-${row.pk}`}
                          className="rounded-lg border p-2.5 cursor-pointer transition-all flex flex-col gap-1.5"
                          style={{
                            borderColor: isSel ? "var(--accent)" : "var(--border-subtle)",
                            background: "var(--bg-surface)",
                            opacity: isMoving ? 0.6 : 1,
                          }}
                        >
                          <div className="flex items-start justify-between gap-1.5">
                            <div className="flex items-center gap-1 min-w-0">
                              <GripVertical size={12} style={{ color: "var(--text-muted)" }} className="shrink-0" />
                              <span className="text-[11px] font-mono font-semibold truncate" style={{ color: "var(--accent)" }}>
                                {row.pk}
                              </span>
                            </div>
                            {isMoving && <Badge tone="amber">...</Badge>}
                          </div>
                          <div className="text-[12.5px] font-medium leading-snug" style={{ color: "var(--text-primary)" }}>
                            {cardTitle}
                          </div>
                          <div className="flex flex-wrap gap-x-2.5 gap-y-1 text-[11px]" style={{ color: "var(--text-muted)" }}>
                            {cardFields.map((f) => {
                              if (f === ot?.titleProperty) return null;
                              const isR = (row.__redacted ?? []).includes(f);
                              return (
                                <span key={f} className="truncate max-w-[160px]">
                                  <span className="opacity-70">{resolveLabel(ot?.properties?.[f], locale, f)}: </span>
                                  <span className="font-mono-num" style={{ color: "var(--text-secondary)" }}>
                                    {isR ? "•••" : formatCompact(row.properties?.[f])}
                                  </span>
                                </span>
                              );
                            })}
                          </div>
                          {widget.actionType && (
                            <div className="pt-1 mt-0.5 border-t flex items-center gap-1.5" style={{ borderColor: "var(--border-subtle)" }} onClick={(e) => e.stopPropagation()}>
                              <span className="text-[10px] shrink-0" style={{ color: "var(--text-muted)" }}>
                                {isEn ? "Move:" : "流转:"}
                              </span>
                              <Select
                                className="h-6 text-[11px] flex-1"
                                value={colVal}
                                disabled={isMoving}
                                data-testid={`kanban-move-${row.pk}`}
                                onChange={(e) => void moveCardToColumn(row, e.target.value)}
                              >
                                {columns.map((target) => (
                                  <option key={target} value={target}>
                                    {resolveEnumLabel(target, groupProp, ontology, locale).label} ({target})
                                  </option>
                                ))}
                              </Select>
                            </div>
                          )}
                        </div>
                      );
                    })}
                    {colRows.length === 0 && (
                      <div className="text-[11px] text-center py-6 opacity-60" style={{ color: "var(--text-muted)" }}>
                        {isEn ? "Drop cards here" : "拖拽卡片至此泳道"}
                      </div>
                    )}
                  </div>
                </div>
              );
            })}
          </div>
        )}
      </CardBody>
    </Card>
  );
}

// ============================================================================
// 2. Gantt Timeline Widget (editable drag/resize + exact modal -> Action Service)
// ============================================================================

function formatTimestampForAction(ms: number, base?: string): string {
  const d = new Date(ms);
  if (base === "date") {
    return d.toISOString().slice(0, 10);
  }
  return d.toISOString();
}

function formatTimestampForInput(ms: number, base?: string): string {
  const d = new Date(ms);
  if (Number.isNaN(d.getTime())) return "";
  if (base === "date") {
    return d.toISOString().slice(0, 10);
  }
  const pad = (n: number) => String(n).padStart(2, "0");
  return `${d.getFullYear()}-${pad(d.getMonth() + 1)}-${pad(d.getDate())}T${pad(d.getHours())}:${pad(d.getMinutes())}`;
}

function formatShortDateTime(ms: number, isDateOnly: boolean): string {
  const d = new Date(ms);
  if (Number.isNaN(d.getTime())) return "—";
  if (isDateOnly) return d.toISOString().slice(0, 10);
  const pad = (n: number) => String(n).padStart(2, "0");
  return `${d.getFullYear()}-${pad(d.getMonth() + 1)}-${pad(d.getDate())} ${pad(d.getHours())}:${pad(d.getMinutes())}`;
}

interface GanttDragState {
  pk: string;
  row: ObjectView;
  mode: "move" | "resize-start" | "resize-end";
  originX: number;
  trackWidth: number;
  origStartMs: number;
  origEndMs: number;
  previewStartMs: number;
  previewEndMs: number;
  moved: boolean;
}

export function WorkshopGanttWidget({
  ontology,
  session,
  widget,
  title,
  setState,
  selected,
  onSelect,
  onRefresh,
  onActionSuccess,
}: {
  ontology: CompiledOntology;
  session?: SessionConfig;
  widget: WorkshopWidgetSpec;
  title: string;
  setState?: ObjectSetViewState;
  selected: ObjectView | null;
  onSelect: (obj: ObjectView) => void;
  onRefresh?: () => void;
  onActionSuccess?: (obj: ObjectView) => void;
}) {
  const { t } = useTranslation();
  const locale = getCurrentLocale();
  const isEn = locale === "en-US";
  const { toast } = useToast();
  const otName = widget.objectType || setState?.objectType || "";
  const ot = ontology.objectTypes[otName];
  const rows = setState?.rows ?? [];

  const startProp = widget.startProperty || "dueAt";
  const endProp = widget.endProperty || startProp;
  const groupProp = widget.groupByProperty || "";
  const startBase = ot?.properties?.[startProp]?.type?.base;
  const endBase = ot?.properties?.[endProp]?.type?.base;
  const isDateOnly = startBase === "date" || endBase === "date";
  const isSingleDeadline = startProp === endProp && (!widget.endParam || widget.endParam === widget.startParam);
  const isEditable = Boolean(widget.editable && widget.actionType && session);
  const actionSpec = widget.actionType ? ontology.actionTypes?.[widget.actionType] : undefined;
  const stepMs =
    (widget.stepHours && widget.stepHours > 0 ? widget.stepHours : isDateOnly ? 24 : 6) * 3600 * 1000;

  const [dragState, setDragState] = useState<GanttDragState | null>(null);
  const dragRef = useRef<GanttDragState | null>(null);
  const [committingPk, setCommittingPk] = useState<string | null>(null);
  const submitAction = useRepeatableApply();
  const [ganttErr, setGanttErr] = useState<string | null>(null);

  const [editTarget, setEditTarget] = useState<{
    row: ObjectView;
    label: string;
    startVal: string;
    endVal: string;
    laneVal: string;
  } | null>(null);

  const parsedItems = useMemo(() => {
    const now = Date.now();
    const dayMs = 24 * 3600 * 1000;
    const rawItems = rows.map((row, idx) => {
      const sRaw = row.properties?.[startProp];
      const eRaw = row.properties?.[endProp];
      let sMs = sRaw ? Date.parse(String(sRaw)) : Number.NaN;
      let eMs = eRaw ? Date.parse(String(eRaw)) : Number.NaN;
      if (Number.isNaN(sMs) && Number.isNaN(eMs)) {
        sMs = now + idx * dayMs;
        eMs = sMs + 2 * dayMs;
      } else if (Number.isNaN(sMs)) {
        sMs = eMs - 2 * dayMs;
      } else if (Number.isNaN(eMs) || eMs <= sMs) {
        if (startProp === endProp) {
          eMs = sMs;
          sMs = eMs - 36 * 3600 * 1000;
        } else {
          eMs = sMs + 24 * 3600 * 1000;
        }
      }
      const lane = groupProp ? String(row.properties?.[groupProp] ?? "—") : ot?.displayName || otName || "Timeline";
      const label = ot?.titleProperty ? String(row.properties?.[ot.titleProperty] ?? row.pk) : row.pk;
      const status = String(row.properties?.status ?? "");
      return { row, sMs, eMs, lane, label, status };
    });

    if (rawItems.length === 0) {
      return { items: [], minMs: now, maxMs: now + 7 * dayMs, lanes: [] as string[] };
    }
    let minMs = Math.min(...rawItems.map((x) => x.sMs));
    let maxMs = Math.max(...rawItems.map((x) => x.eMs));
    const pad = Math.max(12 * 3600 * 1000, (maxMs - minMs) * 0.12);
    minMs -= pad;
    maxMs += pad;
    const lanes = Array.from(new Set(rawItems.map((x) => x.lane)));
    return { items: rawItems, minMs, maxMs, lanes };
  }, [rows, startProp, endProp, groupProp, ot, otName]);

  const spanMs = Math.max(1, parsedItems.maxMs - parsedItems.minMs);
  const ticks = useMemo(() => {
    const out: Array<{ pct: number; label: string }> = [];
    for (let i = 0; i <= 4; i++) {
      const ts = parsedItems.minMs + (spanMs * i) / 4;
      const d = new Date(ts);
      out.push({
        pct: i * 25,
        label: isDateOnly
          ? `${String(d.getMonth() + 1).padStart(2, "0")}-${String(d.getDate()).padStart(2, "0")}`
          : `${String(d.getMonth() + 1).padStart(2, "0")}-${String(d.getDate()).padStart(2, "0")} ${String(d.getHours()).padStart(2, "0")}:00`,
      });
    }
    return out;
  }, [parsedItems.minMs, spanMs, isDateOnly]);

  const commitReschedule = useCallback(
    async (row: ObjectView, nextStartMs: number, nextEndMs: number, nextLane?: string) => {
      if (!widget.actionType || !session) {
        setGanttErr(t("appBuilder.ganttNoActionHint"));
        return false;
      }
      const bound = bindRowToAction(ontology, actionSpec, widget.objectParam, row, t);
      if (bound.rejected) {
        setGanttErr(bound.rejected);
        return false;
      }
      setGanttErr(null);
      setCommittingPk(row.pk);
      try {
        const payload: Record<string, unknown> = { ...bound.params };
        if (widget.startParam) {
          const pBase = actionSpec?.parameters?.[widget.startParam]?.type?.base ?? startBase;
          const targetMs = isSingleDeadline ? nextEndMs : nextStartMs;
          payload[widget.startParam] = formatTimestampForAction(targetMs, pBase);
        }
        if (widget.endParam && widget.endParam !== widget.startParam) {
          const pBase = actionSpec?.parameters?.[widget.endParam]?.type?.base ?? endBase;
          payload[widget.endParam] = formatTimestampForAction(nextEndMs, pBase);
        }
        if (widget.laneParam && nextLane !== undefined && nextLane.trim() !== "") {
          payload[widget.laneParam] = coerceFieldValue(nextLane.trim(), ot?.properties?.[groupProp]);
        }
        const res = await submitAction(session, widget.actionType, payload, { objects: [row] });
        if (res.status === "PENDING_APPROVAL") {
          toast(
            t("appBuilder.ganttPendingApprovalToast", {
              pk: row.pk,
              id: res.approvalId || res.actionRid || "pending",
            }),
            { tone: "warning" },
          );
        } else {
          toast(t("appBuilder.ganttSavedToast", { pk: row.pk }), { tone: "success" });
        }
        onRefresh?.();
        onActionSuccess?.(row);
        return true;
      } catch (e) {
        setGanttErr(`${row.pk}: ${(e as Error).message}`);
        return false;
      } finally {
        setCommittingPk(null);
      }
    },
    [
      actionSpec,
      endBase,
      groupProp,
      isSingleDeadline,
      onActionSuccess,
      onRefresh,
      ontology,
      ot,
      session,
      startBase,
      submitAction,
      t,
      toast,
      widget.actionType,
      widget.endParam,
      widget.laneParam,
      widget.objectParam,
      widget.startParam,
    ],
  );

  const isDragging = dragState !== null;
  useEffect(() => {
    if (!isDragging) return;
    const onMove = (e: PointerEvent) => {
      const cur = dragRef.current;
      if (!cur) return;
      const dx = e.clientX - cur.originX;
      if (Math.abs(dx) < 3 && !cur.moved) return;
      const rawDeltaMs = (dx / Math.max(120, cur.trackWidth)) * spanMs;
      const snappedDelta = Math.round(rawDeltaMs / stepMs) * stepMs;
      let nextStart = cur.origStartMs;
      let nextEnd = cur.origEndMs;
      if (cur.mode === "move") {
        nextStart = cur.origStartMs + snappedDelta;
        nextEnd = cur.origEndMs + snappedDelta;
      } else if (cur.mode === "resize-start") {
        nextStart = Math.min(cur.origEndMs - stepMs, cur.origStartMs + snappedDelta);
      } else {
        nextEnd = Math.max(cur.origStartMs + stepMs, cur.origEndMs + snappedDelta);
      }
      const next: GanttDragState = {
        ...cur,
        previewStartMs: nextStart,
        previewEndMs: nextEnd,
        moved: true,
      };
      dragRef.current = next;
      setDragState(next);
    };
    const onUp = () => {
      const cur = dragRef.current;
      dragRef.current = null;
      setDragState(null);
      if (cur && cur.moved && (cur.previewStartMs !== cur.origStartMs || cur.previewEndMs !== cur.origEndMs)) {
        void commitReschedule(cur.row, cur.previewStartMs, cur.previewEndMs);
      }
    };
    window.addEventListener("pointermove", onMove);
    window.addEventListener("pointerup", onUp);
    return () => {
      window.removeEventListener("pointermove", onMove);
      window.removeEventListener("pointerup", onUp);
    };
  }, [isDragging, spanMs, stepMs, commitReschedule]);

  const startDrag = (
    e: React.PointerEvent,
    row: ObjectView,
    mode: "move" | "resize-start" | "resize-end",
    sMs: number,
    eMs: number,
  ) => {
    if (!isEditable || committingPk) return;
    e.stopPropagation();
    const trackEl = (e.currentTarget as HTMLElement).closest("[data-gantt-track]") as HTMLElement | null;
    const trackWidth = trackEl?.getBoundingClientRect().width || 480;
    const next: GanttDragState = {
      pk: row.pk,
      row,
      mode,
      originX: e.clientX,
      trackWidth,
      origStartMs: sMs,
      origEndMs: eMs,
      previewStartMs: sMs,
      previewEndMs: eMs,
      moved: false,
    };
    dragRef.current = next;
    setDragState(next);
  };

  const openEditModal = (row: ObjectView, label: string, sMs: number, eMs: number, lane: string) => {
    if (!isEditable) return;
    const sBase = widget.startParam ? actionSpec?.parameters?.[widget.startParam]?.type?.base ?? startBase : startBase;
    const eBase = widget.endParam ? actionSpec?.parameters?.[widget.endParam]?.type?.base ?? endBase : endBase;
    setEditTarget({
      row,
      label,
      startVal: formatTimestampForInput(isSingleDeadline ? eMs : sMs, sBase),
      endVal: formatTimestampForInput(eMs, eBase),
      laneVal: groupProp ? String(row.properties?.[groupProp] ?? "") : lane,
    });
  };

  const submitEditModal = async () => {
    if (!editTarget) return;
    const sBase = widget.startParam ? actionSpec?.parameters?.[widget.startParam]?.type?.base ?? startBase : startBase;
    const eBase = widget.endParam ? actionSpec?.parameters?.[widget.endParam]?.type?.base ?? endBase : endBase;
    const parseInputMs = (raw: string, base?: string): number => {
      if (!raw) return Number.NaN;
      if (base === "date") return Date.parse(`${raw}T00:00:00.000Z`);
      return new Date(raw).getTime();
    };
    const nextStart = parseInputMs(editTarget.startVal, sBase);
    const nextEnd =
      widget.endParam && widget.endParam !== widget.startParam
        ? parseInputMs(editTarget.endVal, eBase)
        : nextStart;
    if (Number.isNaN(nextStart) && Number.isNaN(nextEnd)) return;
    const ok = await commitReschedule(
      editTarget.row,
      Number.isNaN(nextStart) ? nextEnd : nextStart,
      Number.isNaN(nextEnd) ? nextStart : nextEnd,
      widget.laneParam ? editTarget.laneVal : undefined,
    );
    if (ok) setEditTarget(null);
  };

  const laneEnumOpts = groupProp ? enumOptionsFor(ot?.properties?.[groupProp], ontology) : [];

  return (
    <Card className="overflow-hidden h-full" data-testid={`workshop-gantt-${widget.id}`}>
      <CardHeader
        title={
          <span className="flex items-center gap-1.5">
            <CalendarRange size={14} style={{ color: "var(--accent)" }} />
            {title}
          </span>
        }
        action={
          <div className="flex items-center gap-1.5 flex-wrap">
            {isEditable && <Badge tone="green">{t("appBuilder.ganttEditableBadge")}</Badge>}
            <Badge tone="neutral" mono>
              {startProp} → {endProp}
            </Badge>
            {groupProp && (
              <Badge tone="blue" mono>
                {groupProp}
              </Badge>
            )}
            <Badge mono>{rows.length}</Badge>
          </div>
        }
      />
      <CardBody className="flex flex-col gap-2.5">
        {isEditable && (
          <div className="flex flex-wrap items-center justify-between gap-2 text-[11.5px]" style={{ color: "var(--text-muted)" }}>
            <span>{t("appBuilder.ganttDragHint")}</span>
            {dragState && (
              <Badge tone="amber" mono>
                {t("appBuilder.ganttPreviewRange", {
                  start: formatShortDateTime(dragState.previewStartMs, isDateOnly),
                  end: formatShortDateTime(dragState.previewEndMs, isDateOnly),
                })}
              </Badge>
            )}
          </div>
        )}
        {ganttErr && <Callout tone="danger">{ganttErr}</Callout>}
        {setState?.error ? (
          <Callout tone="danger">{setState.error}</Callout>
        ) : setState?.loading ? (
          <div className="py-10 text-center">
            <Spinner label={isEn ? "Building schedule..." : "正在渲染甘特时间轴..."} />
          </div>
        ) : parsedItems.items.length === 0 ? (
          <EmptyState title={isEn ? "No scheduled objects" : "暂无排程对象"} />
        ) : (
          <div className="flex flex-col gap-2 overflow-x-auto">
            {/* Time axis header */}
            <div className="grid grid-cols-12 items-center pb-1.5 border-b text-[10.5px] font-mono" style={{ borderColor: "var(--border-subtle)", color: "var(--text-muted)" }}>
              <div className="col-span-3 font-sans font-semibold">
                {groupProp ? resolveLabel(ot?.properties?.[groupProp], locale, groupProp) : isEn ? "Item" : "对象排程"}
              </div>
              <div className="col-span-9 relative h-4">
                {ticks.map((tk, i) => (
                  <span
                    key={i}
                    className="absolute -translate-x-1/2 whitespace-nowrap"
                    style={{ left: `${Math.min(94, Math.max(6, tk.pct))}%` }}
                  >
                    {tk.label}
                  </span>
                ))}
              </div>
            </div>

            {/* Swimlanes */}
            {parsedItems.lanes.map((lane) => {
              const laneItems = parsedItems.items.filter((x) => x.lane === lane);
              return (
                <div key={lane} className="flex flex-col gap-1.5 py-1 border-b last:border-b-0" style={{ borderColor: "var(--border-subtle)" }}>
                  {laneItems.map(({ row, sMs, eMs, label, status }, rowIdx) => {
                    const isDraggingThis = dragState?.pk === row.pk;
                    const effStartMs = isDraggingThis ? dragState.previewStartMs : sMs;
                    const effEndMs = isDraggingThis ? dragState.previewEndMs : eMs;
                    const leftPct = Math.max(0, Math.min(92, ((effStartMs - parsedItems.minMs) / spanMs) * 100));
                    const widthPct = Math.max(6, Math.min(100 - leftPct, ((effEndMs - effStartMs) / spanMs) * 100));
                    const isSel = selected?.pk === row.pk && selected?.type === row.type;
                    const isBusy = committingPk === row.pk;
                    const color = barColor(status);
                    return (
                      <div
                        key={row.rid || row.pk}
                        onClick={() => onSelect(row)}
                        data-testid={`gantt-bar-${row.pk}`}
                        className="grid grid-cols-12 items-center gap-2 rounded-md px-1.5 py-1 cursor-pointer transition-colors"
                        style={isSel ? { background: "var(--accent-soft)" } : undefined}
                      >
                        <div className="col-span-3 min-w-0 flex items-center justify-between gap-1">
                          <div className="min-w-0 flex items-center gap-1.5">
                            {rowIdx === 0 ? (
                              <Badge tone="neutral" mono className="shrink-0">
                                {lane}
                              </Badge>
                            ) : (
                              <span className="w-2 shrink-0" />
                            )}
                            <span className="text-[11.5px] truncate" style={{ color: "var(--text-primary)" }} title={`${row.pk} · ${label}`}>
                              {row.pk}
                            </span>
                          </div>
                          {isEditable && (
                            <button
                              type="button"
                              data-testid={`gantt-edit-${row.pk}`}
                              title={t("appBuilder.ganttEditBtn")}
                              onClick={(e) => {
                                e.stopPropagation();
                                openEditModal(row, label, sMs, eMs, lane);
                              }}
                              className="shrink-0 rounded p-1 hover:bg-black/10 transition-colors cursor-pointer"
                              style={{ color: "var(--accent)" }}
                            >
                              <Edit3 size={12} />
                            </button>
                          )}
                        </div>
                        <div
                          data-gantt-track
                          className="col-span-9 relative h-7 rounded select-none"
                          style={{ background: "var(--bg-subtle)" }}
                        >
                          <div
                            onPointerDown={isEditable ? (e) => startDrag(e, row, "move", sMs, eMs) : undefined}
                            onDoubleClick={
                              isEditable
                                ? (e) => {
                                    e.stopPropagation();
                                    openEditModal(row, label, sMs, eMs, lane);
                                  }
                                : undefined
                            }
                            className={`absolute top-0.5 bottom-0.5 rounded px-2 flex items-center gap-1.5 text-[11px] font-medium text-white shadow-xs overflow-hidden whitespace-nowrap ${
                              isEditable ? "cursor-grab active:cursor-grabbing" : ""
                            }`}
                            style={{
                              left: `${leftPct}%`,
                              width: `${widthPct}%`,
                              background: color,
                              opacity: isBusy ? 0.55 : isDraggingThis ? 0.9 : 1,
                              outline: isSel || isDraggingThis ? "2px solid var(--text-primary)" : undefined,
                            }}
                            title={`${row.pk} · ${label} (${formatShortDateTime(effStartMs, isDateOnly)} → ${formatShortDateTime(effEndMs, isDateOnly)})`}
                          >
                            {isEditable && !isSingleDeadline && (
                              <span
                                data-testid={`gantt-resize-start-${row.pk}`}
                                onPointerDown={(e) => startDrag(e, row, "resize-start", sMs, eMs)}
                                className="absolute left-0 top-0 bottom-0 w-1.5 cursor-ew-resize bg-white/30 hover:bg-white/60"
                              />
                            )}
                            <span className="truncate px-0.5">{label}</span>
                            {isEditable && (
                              <span
                                data-testid={`gantt-resize-end-${row.pk}`}
                                onPointerDown={(e) => startDrag(e, row, "resize-end", sMs, eMs)}
                                className="absolute right-0 top-0 bottom-0 w-1.5 cursor-ew-resize bg-white/30 hover:bg-white/60"
                              />
                            )}
                          </div>
                        </div>
                      </div>
                    );
                  })}
                </div>
              );
            })}
          </div>
        )}
      </CardBody>

      {/* Exact Schedule Reschedule Modal */}
      <Modal
        open={editTarget !== null}
        onClose={() => setEditTarget(null)}
        title={t("appBuilder.ganttModalTitle")}
        subtitle={editTarget ? `${editTarget.row.pk} · ${editTarget.label}` : undefined}
        width={460}
        footer={
          <>
            <Button size="sm" onClick={() => setEditTarget(null)}>
              {t("common.cancel")}
            </Button>
            <Button
              size="sm"
              variant="primary"
              icon={<Save size={13} />}
              loading={committingPk !== null}
              onClick={() => void submitEditModal()}
              data-testid="gantt-edit-save-btn"
            >
              {t("appBuilder.ganttSaveBtn")}
            </Button>
          </>
        }
      >
        {editTarget && (
          <div className="flex flex-col gap-3" data-testid="gantt-edit-modal">
            {widget.startParam && (
              <div>
                <FieldLabel required>
                  {isSingleDeadline ? t("appBuilder.ganttEndLabel") : t("appBuilder.ganttStartLabel")}
                </FieldLabel>
                <Input
                  type={
                    (actionSpec?.parameters?.[widget.startParam]?.type?.base ?? startBase) === "date"
                      ? "date"
                      : "datetime-local"
                  }
                  value={editTarget.startVal}
                  onChange={(e) => setEditTarget((prev) => (prev ? { ...prev, startVal: e.target.value } : prev))}
                  className="w-full"
                  data-testid="gantt-edit-start-input"
                />
              </div>
            )}
            {widget.endParam && widget.endParam !== widget.startParam && (
              <div>
                <FieldLabel required>{t("appBuilder.ganttEndLabel")}</FieldLabel>
                <Input
                  type={
                    (actionSpec?.parameters?.[widget.endParam]?.type?.base ?? endBase) === "date"
                      ? "date"
                      : "datetime-local"
                  }
                  value={editTarget.endVal}
                  onChange={(e) => setEditTarget((prev) => (prev ? { ...prev, endVal: e.target.value } : prev))}
                  className="w-full"
                  data-testid="gantt-edit-end-input"
                />
              </div>
            )}
            {widget.laneParam && (
              <div>
                <FieldLabel>{t("appBuilder.ganttLaneLabel")}</FieldLabel>
                {laneEnumOpts.length > 0 ? (
                  <Select
                    value={editTarget.laneVal}
                    onChange={(e) => setEditTarget((prev) => (prev ? { ...prev, laneVal: e.target.value } : prev))}
                    className="w-full"
                    data-testid="gantt-edit-lane-input"
                  >
                    {laneEnumOpts.map((opt) => (
                      <option key={opt} value={opt}>
                        {resolveEnumLabel(opt, ot?.properties?.[groupProp], ontology, locale).label} ({opt})
                      </option>
                    ))}
                  </Select>
                ) : (
                  <Input
                    value={editTarget.laneVal}
                    onChange={(e) => setEditTarget((prev) => (prev ? { ...prev, laneVal: e.target.value } : prev))}
                    className="w-full"
                    data-testid="gantt-edit-lane-input"
                  />
                )}
              </div>
            )}
          </div>
        )}
      </Modal>
    </Card>
  );
}

// ============================================================================
// 3. Editable Grid Widget (inline edits -> controlled Action Service batch submit)
// ============================================================================

export function WorkshopEditableGridWidget({
  ontology,
  session,
  widget,
  title,
  setState,
  selected,
  onSelect,
  onRefresh,
  onActionSuccess,
}: {
  ontology: CompiledOntology;
  session: SessionConfig;
  widget: WorkshopWidgetSpec;
  title: string;
  setState?: ObjectSetViewState;
  selected: ObjectView | null;
  onSelect: (obj: ObjectView) => void;
  onRefresh: () => void;
  onActionSuccess?: (obj?: ObjectView) => void;
}) {
  const { t } = useTranslation();
  const locale = getCurrentLocale();
  const isEn = locale === "en-US";
  const { toast } = useToast();

  const otName = widget.objectType || setState?.objectType || "";
  const ot = ontology.objectTypes[otName];
  const rows = setState?.rows ?? [];
  const cols =
    widget.columns && widget.columns.length > 0
      ? widget.columns
      : (ot?.propertyOrder ?? []).filter((p) => ot?.properties?.[p]?.type?.base !== "vector").slice(0, 6);
  const editableSet = useMemo(() => new Set(widget.editableColumns ?? []), [widget.editableColumns]);

  const [dirtyMap, setDirtyMap] = useState<Record<string, Record<string, string>>>({});
  const [submitting, setSubmitting] = useState<string | null>(null);
  const submitAction = useRepeatableApply();
  const [gridMsg, setGridMsg] = useState<{ tone: "success" | "warning" | "danger"; text: string } | null>(null);

  const dirtyRowPks = Object.keys(dirtyMap).filter((pk) => Object.keys(dirtyMap[pk] ?? {}).length > 0);

  const setCell = (pk: string, col: string, origVal: string, nextVal: string) => {
    setDirtyMap((prev) => {
      const rowPatch = { ...(prev[pk] ?? {}) };
      if (nextVal === origVal) {
        delete rowPatch[col];
      } else {
        rowPatch[col] = nextVal;
      }
      const next = { ...prev };
      if (Object.keys(rowPatch).length === 0) delete next[pk];
      else next[pk] = rowPatch;
      return next;
    });
  };

  const commitRow = async (row: ObjectView) => {
    const patch = dirtyMap[row.pk];
    if (!patch || Object.keys(patch).length === 0) return;
    if (!widget.actionType) {
      setGridMsg({
        tone: "warning",
        text: isEn ? "Bind an actionType on editable_grid to commit inline edits." : "请为可编辑表格绑定 actionType 以执行受控回写。",
      });
      return;
    }
    const bound = bindRowToAction(ontology, ontology.actionTypes?.[widget.actionType], widget.objectParam, row, t);
    if (bound.rejected) {
      setGridMsg({ tone: "danger", text: bound.rejected });
      return;
    }
    setSubmitting(row.pk);
    setGridMsg(null);
    try {
      const payload: Record<string, unknown> = { ...bound.params };
      for (const [col, val] of Object.entries(patch)) {
        const targetParam = col === "status" && widget.statusParam ? widget.statusParam : col;
        payload[targetParam] = coerceFieldValue(val, ot?.properties?.[col]);
      }
      await submitAction(session, widget.actionType, payload, { objects: [row] });
      setDirtyMap((prev) => {
        const next = { ...prev };
        delete next[row.pk];
        return next;
      });
      toast(isEn ? `Committed changes for ${row.pk}` : `已通过动作回写提交 ${row.pk} 的行内编辑`, { tone: "success" });
      onRefresh();
      onActionSuccess?.(row);
    } catch (e) {
      setGridMsg({ tone: "danger", text: `${row.pk}: ${(e as Error).message}` });
    } finally {
      setSubmitting(null);
    }
  };

  const commitBatch = async () => {
    if (dirtyRowPks.length === 0) return;
    setSubmitting("__batch__");
    setGridMsg(null);
    let ok = 0;
    const errs: string[] = [];
    for (const pk of dirtyRowPks) {
      const row = rows.find((r) => r.pk === pk);
      if (!row) continue;
      try {
        const actionSpec = widget.actionType ? ontology.actionTypes?.[widget.actionType] : undefined;
        const bound = bindRowToAction(ontology, actionSpec, widget.objectParam, row, t);
        if (bound.rejected) throw new Error(bound.rejected);
        const payload: Record<string, unknown> = { ...bound.params };
        for (const [col, val] of Object.entries(dirtyMap[pk] ?? {})) {
          const targetParam = col === "status" && widget.statusParam ? widget.statusParam : col;
          payload[targetParam] = coerceFieldValue(val, ot?.properties?.[col]);
        }
        await submitAction(session, widget.actionType || "", payload, { objects: [row] });
        ok++;
        setDirtyMap((prev) => {
          const next = { ...prev };
          delete next[pk];
          return next;
        });
      } catch (e) {
        errs.push(`${pk}: ${(e as Error).message}`);
      }
    }
    setSubmitting(null);
    if (ok > 0) {
      onRefresh();
      onActionSuccess?.();
    }
    if (errs.length > 0) {
      setGridMsg({
        tone: "warning",
        text: isEn
          ? `${ok} succeeded, ${errs.length} failed: ${errs.join(" | ")}`
          : `批量提交完成：成功 ${ok} 条，拦截 ${errs.length} 条（${errs.join("；")}）`,
      });
    } else if (ok > 0) {
      setGridMsg({
        tone: "success",
        text: isEn ? `Batch committed ${ok} rows cleanly.` : `批量动作回写成功提交 ${ok} 条记录。`,
      });
    }
  };

  return (
    <Card className="overflow-hidden h-full" data-testid={`workshop-editable-grid-${widget.id}`}>
      <CardHeader
        title={
          <span className="flex items-center gap-1.5">
            <Table2 size={14} style={{ color: "var(--accent)" }} />
            {title}
          </span>
        }
        action={
          <div className="flex items-center gap-1.5">
            {widget.actionType && (
              <Badge tone="blue" mono>
                ⚡ {widget.actionType}
              </Badge>
            )}
            {dirtyRowPks.length > 0 && (
              <>
                <Button size="xs" icon={<RotateCcw size={11} />} onClick={() => setDirtyMap({})}>
                  {isEn ? "Discard" : "撤销"}
                </Button>
                <Button
                  size="xs"
                  variant="primary"
                  icon={<Save size={11} />}
                  loading={submitting === "__batch__"}
                  onClick={() => void commitBatch()}
                >
                  {isEn ? `Batch Commit (${dirtyRowPks.length})` : `批量提交 (${dirtyRowPks.length})`}
                </Button>
              </>
            )}
          </div>
        }
      />
      {gridMsg && (
        <div className="px-4 pt-3">
          <Callout tone={gridMsg.tone}>{gridMsg.text}</Callout>
        </div>
      )}
      {setState?.error ? (
        <CardBody>
          <Callout tone="danger">{setState.error}</Callout>
        </CardBody>
      ) : setState?.loading ? (
        <CardBody className="py-10 text-center">
          <Spinner label={isEn ? "Loading editable grid..." : "正在加载可编辑表格..."} />
        </CardBody>
      ) : rows.length === 0 ? (
        <CardBody className="py-8">
          <EmptyState title={isEn ? "No matching objects" : "没有匹配对象"} />
        </CardBody>
      ) : (
        <div className="overflow-x-auto max-h-[420px]">
          <table className="console-table compact">
            <thead>
              <tr>
                {cols.map((c) => (
                  <th key={c}>
                    <span className="inline-flex items-center gap-1">
                      {resolveLabel(ot?.properties?.[c], locale, c)}
                      {editableSet.has(c) && <Edit3 size={10} style={{ color: "var(--accent)" }} />}
                    </span>
                  </th>
                ))}
                <th className="w-[88px] text-right">{isEn ? "Action" : "提交"}</th>
              </tr>
            </thead>
            <tbody>
              {rows.map((row) => {
                const isSel = selected?.pk === row.pk && selected?.type === row.type;
                const rowDirty = dirtyMap[row.pk] ?? {};
                const hasDirty = Object.keys(rowDirty).length > 0;
                return (
                  <tr
                    key={row.rid || row.pk}
                    onClick={() => onSelect(row)}
                    style={isSel ? { background: "var(--accent-soft)" } : undefined}
                  >
                    {cols.map((c) => {
                      const prop = ot?.properties?.[c];
                      const origRaw = c === ot?.primaryKey ? row.pk : row.properties?.[c];
                      const origStr = origRaw === null || origRaw === undefined ? "" : String(origRaw);
                      const isR = (row.__redacted ?? []).includes(c);
                      const isEditable = editableSet.has(c) && !isR;
                      const currentStr = rowDirty[c] !== undefined ? rowDirty[c] : origStr;
                      const isCellDirty = rowDirty[c] !== undefined;
                      const enumOpts = enumOptionsFor(prop, ontology);

                      if (isR) {
                        return (
                          <td key={c}>
                            <Badge tone="amber">
                              <Lock size={9} />
                            </Badge>
                          </td>
                        );
                      }

                      if (isEditable) {
                        return (
                          <td key={c} onClick={(e) => e.stopPropagation()} className="min-w-[130px]">
                            {enumOpts.length > 0 ? (
                              <Select
                                className="h-7 text-[11.5px] w-full"
                                style={isCellDirty ? { borderColor: "#d97706" } : undefined}
                                value={currentStr}
                                data-testid={`editable-cell-${row.pk}-${c}`}
                                onChange={(e) => setCell(row.pk, c, origStr, e.target.value)}
                              >
                                {enumOpts.map((ev) => (
                                  <option key={ev} value={ev}>
                                    {resolveEnumLabel(ev, prop, ontology, locale).label} ({ev})
                                  </option>
                                ))}
                              </Select>
                            ) : (
                              <Input
                                className="h-7 text-[11.5px] w-full font-mono-num"
                                style={isCellDirty ? { borderColor: "#d97706" } : undefined}
                                value={currentStr}
                                data-testid={`editable-cell-${row.pk}-${c}`}
                                onChange={(e) => setCell(row.pk, c, origStr, e.target.value)}
                              />
                            )}
                          </td>
                        );
                      }

                      const enumRes =
                        origRaw !== null && origRaw !== undefined && typeof origRaw !== "object"
                          ? resolveEnumLabel(origRaw, prop, ontology, locale)
                          : null;
                      return (
                        <td key={c} className="font-mono-num text-[12px]">
                          {enumRes?.isLocalized ? (
                            <Badge tone={statusTone(enumRes.raw)}>{enumRes.label}</Badge>
                          ) : (
                            formatCompact(origRaw)
                          )}
                        </td>
                      );
                    })}
                    <td className="text-right" onClick={(e) => e.stopPropagation()}>
                      {hasDirty ? (
                        <Button
                          size="xs"
                          variant="primary"
                          icon={<Check size={11} />}
                          loading={submitting === row.pk}
                          data-testid={`editable-save-${row.pk}`}
                          onClick={() => void commitRow(row)}
                        >
                          {isEn ? "Save" : "保存"}
                        </Button>
                      ) : (
                        <span className="text-[11px]" style={{ color: "var(--text-muted)" }}>
                          —
                        </span>
                      )}
                    </td>
                  </tr>
                );
              })}
            </tbody>
          </table>
        </div>
      )}
    </Card>
  );
}

// ============================================================================
// 4. Document Preview Widget (inline Media Set preview + chunk viewer)
// ============================================================================

export function WorkshopDocumentPreviewWidget({
  session,
  widget,
  title,
  selected,
}: {
  session: SessionConfig;
  widget: WorkshopWidgetSpec;
  title: string;
  selected: ObjectView | null;
}) {
  const locale = getCurrentLocale();
  const isEn = locale === "en-US";

  const [docs, setDocs] = useState<MediaDocument[]>([]);
  const [matchMode, setMatchMode] = useState<"linked" | "mediaset">("linked");
  const [loading, setLoading] = useState(false);
  const [error, setError] = useState<string | null>(null);
  const [activeDocId, setActiveDocId] = useState<string>("");
  const [previewUrl, setPreviewUrl] = useState<string>("");
  const [previewText, setPreviewText] = useState<string>("");
  const [chunks, setChunks] = useState<MediaChunk[]>([]);
  const [tab, setTab] = useState<"preview" | "chunks">("preview");

  useEffect(() => {
    let cancelled = false;
    setLoading(true);
    setError(null);
    (async () => {
      try {
        const sets = await listMediaSets(session);
        const targetSets = widget.mediaSet
          ? sets.filter((s) => s.id === widget.mediaSet || s.apiName === widget.mediaSet)
          : sets;
        const scanSets = targetSets.length > 0 ? targetSets : sets;

        let linkedDocs: MediaDocument[] = [];
        if (selected && scanSets.length > 0) {
          const perSet = await Promise.all(
            scanSets.slice(0, 4).map((s) => listMediaDocuments(session, s.id, selected.type, selected.pk).catch(() => [])),
          );
          linkedDocs = perSet.flat();
        }
        if (linkedDocs.length > 0) {
          if (!cancelled) {
            setDocs(linkedDocs);
            setMatchMode("linked");
            setActiveDocId(linkedDocs[0].id);
          }
          return;
        }
        // Fallback to listing the configured mediaSet catalog so users still preview reference manuals
        const perSetAll = await Promise.all(
          scanSets.slice(0, 3).map((s) => listMediaDocuments(session, s.id).catch(() => [])),
        );
        const setList = perSetAll.flat();
        if (!cancelled) {
          setDocs(setList);
          setMatchMode("mediaset");
          setActiveDocId(setList[0]?.id || "");
        }
      } catch (e) {
        if (!cancelled) {
          setError((e as Error).message);
          setDocs([]);
        }
      } finally {
        if (!cancelled) setLoading(false);
      }
    })();
    return () => {
      cancelled = true;
    };
  }, [session, widget.mediaSet, selected?.type, selected?.pk]);

  const activeDoc = docs.find((d) => d.id === activeDocId) ?? docs[0] ?? null;

  useEffect(() => {
    let cancelled = false;
    let revokeUrl = "";
    setPreviewUrl("");
    setPreviewText("");
    setChunks([]);
    if (!activeDoc) return;

    (async () => {
      try {
        const [contentRes, chunkList] = await Promise.all([
          fetchMediaDocumentContent(session, activeDoc.mediaSetId, activeDoc.id),
          listMediaChunks(session, activeDoc.mediaSetId, activeDoc.id).catch(() => []),
        ]);
        if (cancelled) {
          if (contentRes.blobUrl) URL.revokeObjectURL(contentRes.blobUrl);
          return;
        }
        setChunks(chunkList);
        if (contentRes.text !== undefined) {
          if (contentRes.blobUrl) URL.revokeObjectURL(contentRes.blobUrl);
          setPreviewText(contentRes.text);
        } else if (contentRes.blobUrl) {
          revokeUrl = contentRes.blobUrl;
          setPreviewUrl(contentRes.blobUrl);
        }
      } catch (e) {
        if (!cancelled) setPreviewText(`[Preview load error: ${(e as Error).message}]`);
      }
    })();

    return () => {
      cancelled = true;
      if (revokeUrl) URL.revokeObjectURL(revokeUrl);
    };
  }, [session, activeDoc?.id, activeDoc?.mediaSetId]);

  return (
    <Card className="overflow-hidden h-full" data-testid={`workshop-doc-preview-${widget.id}`}>
      <CardHeader
        title={
          <span className="flex items-center gap-1.5">
            <FileText size={14} style={{ color: "var(--accent)" }} />
            {title}
          </span>
        }
        action={
          <div className="flex items-center gap-1.5">
            {selected && (
              <Badge tone="blue" mono>
                {selected.pk}
              </Badge>
            )}
            {widget.mediaSet && (
              <Badge tone="neutral" mono>
                {widget.mediaSet}
              </Badge>
            )}
            <Badge tone={matchMode === "linked" ? "green" : "ai"}>
              {matchMode === "linked"
                ? isEn
                  ? "Object Linked"
                  : "对象关联文档"
                : isEn
                  ? "MediaSet Library"
                  : "媒体集参考库"}
            </Badge>
          </div>
        }
      />
      <CardBody className="flex flex-col gap-3">
        {error ? (
          <Callout tone="danger">{error}</Callout>
        ) : loading ? (
          <div className="py-8 text-center">
            <Spinner label={isEn ? "Loading media documents..." : "正在检索关联文档..."} />
          </div>
        ) : docs.length === 0 ? (
          <EmptyState
            title={isEn ? "No media documents found" : "暂未检索到关联文档"}
            description={
              isEn
                ? "Upload PDF, PNG, or Markdown files in Media Sets to preview inline."
                : "请在「非结构化媒体集」上传 PDF、图纸或检修手册，即可在此实时联动预览。"
            }
          />
        ) : (
          <>
            <div className="flex flex-wrap items-center justify-between gap-2">
              <div className="flex flex-wrap items-center gap-1.5">
                {docs.slice(0, 6).map((d) => (
                  <button
                    key={d.id}
                    type="button"
                    onClick={() => setActiveDocId(d.id)}
                    className="rounded-md border px-2 py-1 text-[11.5px] transition-colors flex items-center gap-1"
                    style={
                      d.id === activeDoc?.id
                        ? { borderColor: "var(--accent)", background: "var(--accent-soft)", color: "var(--accent)" }
                        : { borderColor: "var(--border-subtle)", color: "var(--text-secondary)" }
                    }
                  >
                    <FileText size={11} />
                    <span className="max-w-[160px] truncate">{d.filename}</span>
                    <span className="font-mono text-[10px] opacity-75">v{d.versionNum ?? 1}</span>
                  </button>
                ))}
              </div>
              <div className="flex items-center gap-1">
                <Button size="xs" variant={tab === "preview" ? "primary" : "default"} onClick={() => setTab("preview")}>
                  {isEn ? "Inline Preview" : "文档预览"}
                </Button>
                <Button size="xs" variant={tab === "chunks" ? "primary" : "default"} onClick={() => setTab("chunks")}>
                  {isEn ? `Chunks (${chunks.length})` : `解析切片 (${chunks.length})`}
                </Button>
              </div>
            </div>

            {activeDoc && tab === "preview" && (
              <div className="rounded-lg border overflow-hidden" style={{ borderColor: "var(--border-subtle)", background: "var(--bg-subtle)" }}>
                <div className="px-3 py-1.5 border-b flex items-center justify-between text-[11px]" style={{ borderColor: "var(--border-subtle)", color: "var(--text-muted)" }}>
                  <span className="font-mono truncate">{activeDoc.filename}</span>
                  <span className="font-mono">{activeDoc.contentType} · {Math.max(1, Math.round(activeDoc.byteSize / 1024))} KB</span>
                </div>
                {previewText ? (
                  <pre className="p-3 text-[11.5px] font-mono whitespace-pre-wrap max-h-[300px] overflow-y-auto" style={{ color: "var(--text-primary)" }}>
                    {previewText}
                  </pre>
                ) : previewUrl && activeDoc.contentType.startsWith("image/") ? (
                  <div className="p-3 flex justify-center bg-black/5">
                    <img src={previewUrl} alt={activeDoc.filename} className="max-h-[300px] rounded object-contain" />
                  </div>
                ) : previewUrl && activeDoc.contentType.includes("pdf") ? (
                  <PdfCitationViewer
                    blobUrl={previewUrl}
                    filename={activeDoc.filename}
                    pageCountHint={activeDoc.pageCount || 1}
                    height={300}
                  />
                ) : (
                  <div className="p-6 text-center text-[12px]" style={{ color: "var(--text-muted)" }}>
                    {isEn ? "Rendering document stream..." : "正在加载文档内容流..."}
                  </div>
                )}
              </div>
            )}

            {activeDoc && tab === "chunks" && (
              <div className="flex flex-col gap-2 max-h-[300px] overflow-y-auto">
                {chunks.length === 0 ? (
                  <div className="text-[12px] py-4 text-center" style={{ color: "var(--text-muted)" }}>
                    {isEn ? "No extracted chunks for this document." : "该文档暂无文本切片。"}
                  </div>
                ) : (
                  chunks.map((c) => (
                    <div key={c.id} className="rounded-lg border p-2.5 text-[12px]" style={{ borderColor: "var(--border-subtle)", background: "var(--bg-subtle)" }}>
                      <div className="text-[10.5px] font-mono mb-1" style={{ color: "var(--text-muted)" }}>
                        #{c.chunkIndex} {c.pageNumber ? `· P${c.pageNumber}` : ""} · {c.sourceLocator}
                      </div>
                      <div className="whitespace-pre-wrap leading-relaxed" style={{ color: "var(--text-primary)" }}>
                        {c.content}
                      </div>
                    </div>
                  ))
                )}
              </div>
            )}
          </>
        )}
      </CardBody>
    </Card>
  );
}

// ============================================================================
// 5. Two-Dimensional Server-Aggregated Pivot Table Widget
// ============================================================================

export function WorkshopPivotTableWidget({
  ontology,
  session,
  widget,
  title,
  objectType,
  where,
  refreshTick,
}: {
  ontology: CompiledOntology;
  session: SessionConfig;
  widget: WorkshopWidgetSpec;
  title: string;
  objectType: string;
  where?: Record<string, unknown>;
  refreshTick: number;
}) {
  const { t } = useTranslation();
  const locale = getCurrentLocale();
  const pivot = widget.pivot;
  const rowPropName = pivot?.rowProperty || "";
  const colPropName = pivot?.columnProperty || "";
  const metricOp = pivot?.metricOp || "count";
  const metricField = pivot?.metricField;
  const limit = pivot?.limit || 200;

  const ot = ontology.objectTypes?.[objectType];
  const rowProp = rowPropName ? ot?.properties?.[rowPropName] : undefined;
  const colProp = colPropName ? ot?.properties?.[colPropName] : undefined;

  const [loading, setLoading] = useState(true);
  const [error, setError] = useState<string | null>(null);
  const [matrix, setMatrix] = useState<{
    rows: string[];
    cols: string[];
    cells: Record<string, Record<string, number>>;
    rowTotals: Record<string, number>;
    colTotals: Record<string, number>;
    grandTotal: number;
  }>({ rows: [], cols: [], cells: {}, rowTotals: {}, colTotals: {}, grandTotal: 0 });

  const whereSig = JSON.stringify(where ?? null);

  useEffect(() => {
    if (!objectType || !rowPropName || !colPropName || !ontology.objectTypes?.[objectType]) {
      setLoading(false);
      return;
    }
    const ac = new AbortController();
    setLoading(true);
    setError(null);
    aggregateObjects(
      session,
      objectType,
      {
        where,
        groupBy: [rowPropName, colPropName],
        metrics: [
          {
            name: "value",
            op: metricOp,
            ...(metricOp === "count" ? {} : { field: metricField }),
            ...(pivot?.percentile != null ? { percentile: pivot.percentile } : {}),
          },
        ],
        limit,
      },
      { signal: ac.signal },
    )
      .then((res) => {
        if (ac.signal.aborted) return;
        const rowSet: string[] = [];
        const colSet: string[] = [];
        const cells: Record<string, Record<string, number>> = {};
        const rowTotals: Record<string, number> = {};
        const colTotals: Record<string, number> = {};
        let grandTotal = 0;

        for (const g of res.groups ?? []) {
          const gm = g.group ?? ((g as unknown as { key?: Record<string, unknown> }).key ?? {});
          const rKey = gm[rowPropName] === undefined || gm[rowPropName] === null || gm[rowPropName] === "" ? "—" : String(gm[rowPropName]);
          const cKey = gm[colPropName] === undefined || gm[colPropName] === null || gm[colPropName] === "" ? "—" : String(gm[colPropName]);
          const val = Number(g.metrics?.value ?? Object.values(g.metrics ?? {})[0] ?? 0);
          const safeVal = Number.isFinite(val) ? Number(val.toFixed(2)) : 0;
          if (!rowSet.includes(rKey)) rowSet.push(rKey);
          if (!colSet.includes(cKey)) colSet.push(cKey);
          if (!cells[rKey]) cells[rKey] = {};
          cells[rKey][cKey] = safeVal;
          rowTotals[rKey] = Number(((rowTotals[rKey] ?? 0) + safeVal).toFixed(2));
          colTotals[cKey] = Number(((colTotals[cKey] ?? 0) + safeVal).toFixed(2));
          grandTotal = Number((grandTotal + safeVal).toFixed(2));
        }
        setMatrix({ rows: rowSet, cols: colSet, cells, rowTotals, colTotals, grandTotal });
      })
      .catch((e) => {
        if (!ac.signal.aborted) setError((e as Error).message);
      })
      .finally(() => {
        if (!ac.signal.aborted) setLoading(false);
      });

    return () => ac.abort();
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [objectType, rowPropName, colPropName, metricOp, metricField, limit, whereSig, session.ontology, session.scenarioId, session.branch, refreshTick]);

  const fmtLabel = (raw: string, prop: Property | undefined) => {
    if (raw === "—") return "—";
    const resolved = resolveEnumLabel(raw, prop, ontology, locale);
    return resolved.isLocalized ? resolved.label : raw;
  };

  return (
    <Card className="overflow-hidden h-full" data-testid={`workshop-pivot-${widget.id}`}>
      <CardHeader
        title={
          <span className="flex items-center gap-1.5">
            <Grid3X3 size={14} style={{ color: "var(--accent)" }} />
            {title}
          </span>
        }
        action={
          <div className="flex items-center gap-1.5 flex-wrap">
            <Badge tone="neutral" mono>
              {metricOp.toUpperCase()}
              {metricField ? `(${metricField})` : ""}
            </Badge>
            <Badge tone="blue" mono>
              {rowPropName} × {colPropName}
            </Badge>
          </div>
        }
      />
      {error ? (
        <CardBody>
          <Callout tone="danger">{error}</Callout>
        </CardBody>
      ) : loading ? (
        <CardBody className="py-8 text-center">
          <Spinner label={t("appBuilder.pivotLoading")} />
        </CardBody>
      ) : matrix.rows.length === 0 ? (
        <CardBody className="py-6">
          <EmptyState title={t("appBuilder.pivotEmpty")} />
        </CardBody>
      ) : (
        <div className="overflow-x-auto">
          <table className="console-table compact">
            <thead>
              <tr>
                <th>
                  {resolveLabel(rowProp, locale, rowPropName)} \ {resolveLabel(colProp, locale, colPropName)}
                </th>
                {matrix.cols.map((c) => (
                  <th key={c} className="text-right">
                    {fmtLabel(c, colProp)}
                  </th>
                ))}
                <th className="text-right font-semibold">{t("appBuilder.pivotTotal")}</th>
              </tr>
            </thead>
            <tbody>
              {matrix.rows.map((r) => (
                <tr key={r}>
                  <td className="font-medium">{fmtLabel(r, rowProp)}</td>
                  {matrix.cols.map((c) => (
                    <td key={c} className="text-right font-mono-num text-[12px]">
                      {matrix.cells[r]?.[c] !== undefined
                        ? `${matrix.cells[r][c].toLocaleString()}${pivot?.unit ? ` ${pivot.unit}` : ""}`
                        : "0"}
                    </td>
                  ))}
                  <td className="text-right font-mono-num font-semibold text-[12px]">
                    {(matrix.rowTotals[r] ?? 0).toLocaleString()}
                    {pivot?.unit ? ` ${pivot.unit}` : ""}
                  </td>
                </tr>
              ))}
              <tr style={{ background: "var(--bg-surface-muted)" }}>
                <td className="font-semibold">{t("appBuilder.pivotTotal")}</td>
                {matrix.cols.map((c) => (
                  <td key={c} className="text-right font-mono-num font-semibold text-[12px]">
                    {(matrix.colTotals[c] ?? 0).toLocaleString()}
                  </td>
                ))}
                <td className="text-right font-mono-num font-bold text-[12px]" style={{ color: "var(--accent)" }}>
                  {matrix.grandTotal.toLocaleString()}
                  {pivot?.unit ? ` ${pivot.unit}` : ""}
                </td>
              </tr>
            </tbody>
          </table>
        </div>
      )}
    </Card>
  );
}

// ============================================================================
// 6. Object List Card-Feed Widget
// ============================================================================

export function WorkshopObjectListWidget({
  ontology,
  widget,
  title,
  setState,
  selected,
  onSelect,
}: {
  ontology: CompiledOntology;
  widget: WorkshopWidgetSpec;
  title: string;
  setState?: ObjectSetViewState;
  selected: ObjectView | null;
  onSelect: (obj: ObjectView) => void;
}) {
  const { t } = useTranslation();
  const locale = getCurrentLocale();
  const otName = widget.objectType || setState?.objectType || "";
  const ot = ontology.objectTypes?.[otName];
  const rows = setState?.rows ?? [];

  const fields = useMemo(() => {
    if (widget.columns && widget.columns.length > 0) return widget.columns.slice(0, 4);
    return (ot?.propertyOrder ?? [])
      .filter((p) => p !== ot?.primaryKey && p !== ot?.titleProperty && ot?.properties?.[p]?.type?.base !== "vector")
      .slice(0, 3);
  }, [widget.columns, ot]);

  return (
    <Card className="overflow-hidden h-full" data-testid={`workshop-object-list-${widget.id}`}>
      <CardHeader
        title={
          <span className="flex items-center gap-1.5">
            <List size={14} style={{ color: "var(--accent)" }} />
            {title}
          </span>
        }
        action={
          <div className="flex items-center gap-1.5">
            {widget.outputVariable && <Badge tone="ai" mono>→ {widget.outputVariable}</Badge>}
            <Badge mono>{rows.length}</Badge>
          </div>
        }
      />
      <CardBody className="flex flex-col gap-2 max-h-[460px] overflow-y-auto">
        {setState?.error ? (
          <Callout tone="danger">{setState.error}</Callout>
        ) : setState?.loading ? (
          <div className="py-8 text-center">
            <Spinner />
          </div>
        ) : rows.length === 0 ? (
          <EmptyState title={t("appBuilder.objectListEmpty")} />
        ) : (
          rows.map((row) => {
            const isSelected = selected?.pk === row.pk && selected?.type === row.type;
            const headline = ot?.titleProperty ? String(row.properties?.[ot.titleProperty] ?? row.pk) : row.pk;
            const statusVal = row.properties?.status ?? row.properties?.priority;
            const statusProp = row.properties?.status !== undefined ? ot?.properties?.status : ot?.properties?.priority;
            const statusRes =
              statusVal !== undefined && statusVal !== null && statusVal !== ""
                ? resolveEnumLabel(statusVal, statusProp, ontology, locale)
                : null;
            return (
              <button
                key={row.rid || row.pk}
                type="button"
                data-testid={`workshop-list-card-${row.pk}`}
                onClick={() => onSelect(row)}
                className="w-full text-left rounded-[10px] border p-3 transition-colors cursor-pointer flex flex-col gap-1.5"
                style={{
                  borderColor: isSelected ? "var(--accent)" : "var(--border-subtle)",
                  background: isSelected ? "var(--accent-soft)" : "var(--bg-surface-muted)",
                }}
              >
                <div className="flex items-center justify-between gap-2">
                  <div className="min-w-0 flex items-center gap-2">
                    <span className="font-mono-num text-[11.5px] font-semibold shrink-0" style={{ color: "var(--accent)" }}>
                      {row.pk}
                    </span>
                    <span className="text-[13px] font-semibold truncate" style={{ color: "var(--text-primary)" }}>
                      {headline}
                    </span>
                  </div>
                  {statusRes && (
                    <Badge tone={statusTone(statusRes.raw)}>{statusRes.label}</Badge>
                  )}
                </div>
                <div className="flex flex-wrap gap-x-3 gap-y-1 text-[11.5px]" style={{ color: "var(--text-muted)" }}>
                  {fields.map((f) => {
                    const isRedacted = (row.__redacted ?? []).includes(f);
                    const val = f === ot?.primaryKey ? row.pk : row.properties?.[f];
                    return (
                      <span key={f} className="inline-flex items-center gap-1">
                        <span>{resolveLabel(ot?.properties?.[f], locale, f)}:</span>
                        {isRedacted ? (
                          <Lock size={10} />
                        ) : (
                          <span className="font-mono-num" style={{ color: "var(--text-secondary)" }}>
                            {formatCompact(val)}
                          </span>
                        )}
                      </span>
                    );
                  })}
                </div>
              </button>
            );
          })
        )}
      </CardBody>
    </Card>
  );
}

// ============================================================================
// 7. Embedded AIP Agent Panel Widget (Context-Aware Live Agent Session)
// ============================================================================

export function WorkshopAipAgentWidget({
  ontology,
  session,
  widget,
  title,
  variables,
  objectSets,
  activeScenarioId,
  pageWidgets,
  onSelectScenario,
  onScenarioApplied,
}: {
  ontology: CompiledOntology;
  session: SessionConfig;
  widget: WorkshopWidgetSpec;
  title: string;
  variables: Record<string, unknown>;
  objectSets: Record<string, ObjectSetViewState>;
  activeScenarioId?: string;
  pageWidgets?: WorkshopWidgetSpec[];
  onSelectScenario?: (scenarioId: string) => void;
  onScenarioApplied?: () => void;
}) {
  const { t } = useTranslation();
  const locale = getCurrentLocale();
  const { toast } = useToast();
  const agentSpec = widget.agentType ? ontology.agentTypes?.[widget.agentType] : undefined;

  const [sessionId, setSessionId] = useState<string>("");
  const [messages, setMessages] = useState<AgentMessage[]>([]);
  const [pendingClarification, setPendingClarification] = useState<PendingClarification | null>(null);
  const [feedbackByMsg, setFeedbackByMsg] = useState<Record<string, AgentMessageFeedback>>({});
  const [input, setInput] = useState("");
  const [sending, setSending] = useState(false);
  const [submittingScenarioId, setSubmittingScenarioId] = useState<string>("");
  const [submittedScenarios, setSubmittedScenarios] = useState<Record<string, string>>({});
  const [errorMsg, setErrorMsg] = useState("");

  // Extract up to 4 bound KPI metrics from metric_card widgets on the active Workshop page
  const boundKPIMetrics = useMemo<ScenarioKPIMetricSpec[]>(() => {
    const out: ScenarioKPIMetricSpec[] = [];
    for (const pw of pageWidgets ?? []) {
      if (out.length >= 4) break;
      if (pw.kind !== "metric_card" || !pw.metric) continue;
      const os = pw.inputVariable ? objectSets[pw.inputVariable] : undefined;
      const otName = pw.objectType || os?.objectType || "";
      if (!otName) continue;
      const ot = ontology.objectTypes?.[otName];
      const prop = pw.metric.field || ot?.primaryKey || "id";
      out.push({
        id: pw.id,
        label: pw.i18n?.[locale]?.displayName || pw.title || pw.id,
        objectType: otName,
        property: prop,
        op: pw.metric.op || "count",
      });
    }
    return out;
  }, [pageWidgets, objectSets, ontology.objectTypes, locale]);

  const contextSummary = useMemo(() => {
    const varNames = widget.contextVariables && widget.contextVariables.length > 0
      ? widget.contextVariables
      : Object.keys(variables);
    const items: Array<{ name: string; label: string; payload: unknown }> = [];
    for (const vn of varNames) {
      if (objectSets[vn]) {
        const os = objectSets[vn];
        items.push({
          name: vn,
          label: `${vn}: ${os.objectType} (${os.rows.length})`,
          payload: {
            objectType: os.objectType,
            count: os.rows.length,
            filters: os.filters,
            samplePks: os.rows.slice(0, 8).map((r) => r.pk),
          },
        });
      } else if (variables[vn] !== undefined && variables[vn] !== null && variables[vn] !== "") {
        const val = variables[vn];
        if (typeof val === "object" && "pk" in (val as Record<string, unknown>)) {
          const obj = val as ObjectView;
          items.push({
            name: vn,
            label: `${vn}: ${obj.type}/${obj.pk}`,
            payload: { type: obj.type, pk: obj.pk, properties: obj.properties },
          });
        } else {
          items.push({
            name: vn,
            label: `${vn}: ${String(val)}`,
            payload: val,
          });
        }
      }
    }
    return items;
  }, [widget.contextVariables, variables, objectSets]);

  const effectiveActiveScenario = activeScenarioId ?? session.scenarioId ?? "";

  const handleSend = async () => {
    const userText = input.trim();
    if (!userText || !widget.agentType) return;
    setSending(true);
    setErrorMsg("");
    try {
      let sid = sessionId;
      if (!sid) {
        const created = await createAgentSession(session, {
          agentType: widget.agentType,
          permissionMode: (agentSpec?.permissionMode as "plan" | "default" | "auto_safe") || "default",
          title: `${title} (${widget.agentType})`,
          surface: "workshop",
          activeScenarioId: effectiveActiveScenario || undefined,
          kpiMetrics: boundKPIMetrics,
        });
        sid = created.sessionId;
        setSessionId(sid);
      }

      const ctxPayload =
        contextSummary.length > 0
          ? `[Workshop Context]\n${JSON.stringify(
              Object.fromEntries(contextSummary.map((c) => [c.name, c.payload])),
            )}\n\n`
          : "";
      const countRenderable = (list: AgentMessage[]) =>
        list.filter((m) => m.role === "assistant" && (Boolean(renderMessageText(m)) || Boolean(extractProposal(m)))).length;
      const prevRenderable = countRenderable(messages);

      await sendAgentMessage(
        session,
        sid,
        `${ctxPayload}${userText}`,
        (agentSpec?.permissionMode as "plan" | "default" | "auto_safe") || "default",
        "",
        "",
        {
          activeScenarioId: effectiveActiveScenario || undefined,
          kpiMetrics: boundKPIMetrics,
          sync: true,
        },
      );
      setInput("");

      // Poll until the multi-step agent turn + CoW Scenario CompareScenarios completes (up to 20s).
      for (let i = 0; i < 40; i++) {
        const detail = await getAgentSession(session, sid);
        const visibleMsgs = (detail.messages ?? []).filter((m) => m.role === "user" || m.role === "assistant");
        setMessages(visibleMsgs);
        setPendingClarification(detail.session?.pendingClarification ?? null);
        if (detail.feedback) {
          const nextFb: Record<string, AgentMessageFeedback> = {};
          for (const fb of detail.feedback) nextFb[fb.messageId] = fb;
          setFeedbackByMsg(nextFb);
        }
        const st = detail.session?.status;
        if (st === "WAITING_CLARIFICATION" || detail.session?.pendingClarification) {
          break;
        }
        if (st !== "RUNNING" && (countRenderable(visibleMsgs) > prevRenderable || st === "FAILED" || st === "ABORTED")) {
          break;
        }
        await new Promise((r) => setTimeout(r, 500));
      }
    } catch (e) {
      setErrorMsg((e as Error).message);
    } finally {
      setSending(false);
    }
  };

  const handleSubmitClarification = async (clarificationId: string, answers: Record<string, unknown>) => {
    if (!sessionId) return;
    setSending(true);
    setErrorMsg("");
    try {
      await answerAgentClarification(session, sessionId, { clarificationId, answers, sync: true });
      for (let i = 0; i < 40; i++) {
        const detail = await getAgentSession(session, sessionId);
        const visibleMsgs = (detail.messages ?? []).filter((m) => m.role === "user" || m.role === "assistant");
        setMessages(visibleMsgs);
        setPendingClarification(detail.session?.pendingClarification ?? null);
        if (detail.feedback) {
          const nextFb: Record<string, AgentMessageFeedback> = {};
          for (const fb of detail.feedback) nextFb[fb.messageId] = fb;
          setFeedbackByMsg(nextFb);
        }
        const st = detail.session?.status;
        if (st !== "RUNNING") {
          break;
        }
        await new Promise((r) => setTimeout(r, 400));
      }
    } finally {
      setSending(false);
    }
  };

  const handlePreviewScenario = (proposal: ScenarioProposal) => {
    onSelectScenario?.(proposal.scenarioId);
    toast(t("appBuilder.scenarioProposalPreviewToast", { name: proposal.scenarioName || proposal.scenarioId }), {
      tone: "info",
    });
  };

  const handleSubmitScenario = async (proposal: ScenarioProposal) => {
    setSubmittingScenarioId(proposal.scenarioId);
    setErrorMsg("");
    try {
      const res = await transitionScenario(session, proposal.scenarioId, "propose");
      const nextStatus = String(res?.status || "PENDING_APPROVAL");
      setSubmittedScenarios((prev) => ({ ...prev, [proposal.scenarioId]: nextStatus }));
      toast(t("appBuilder.scenarioProposalSubmittedToast", { name: proposal.scenarioName || proposal.scenarioId }), {
        tone: "success",
      });
      onScenarioApplied?.();
    } catch (e) {
      setErrorMsg((e as Error).message);
    } finally {
      setSubmittingScenarioId("");
    }
  };

  const extractProposal = (msg: AgentMessage): ScenarioProposal | undefined => {
    if (msg.scenarioProposal) return msg.scenarioProposal;
    for (const b of msg.content ?? []) {
      if (b.scenarioProposal) return b.scenarioProposal;
    }
    return undefined;
  };

  const renderMessageText = (msg: AgentMessage): string => {
    const blocks = msg.content ?? [];
    const txt = blocks
      .filter((b) => (b.type === "text" || b.type === "scenario_proposal") && b.text)
      .map((b) => b.text)
      .join("\n")
      .trim();
    if (msg.role === "user" && txt.startsWith("[Workshop Context]")) {
      const idx = txt.indexOf("\n\n");
      return idx >= 0 ? txt.slice(idx + 2) : txt;
    }
    return txt;
  };

  return (
    <Card className="h-full flex flex-col" data-testid={`workshop-aip-agent-${widget.id}`}>
      <CardHeader
        title={
          <span className="flex items-center gap-1.5">
            <Bot size={14} style={{ color: "var(--accent)" }} />
            {title}
          </span>
        }
        action={
          <div className="flex items-center gap-1.5 flex-wrap">
            {effectiveActiveScenario && (
              <Badge tone="amber" mono>
                <FlaskConical size={10} /> {effectiveActiveScenario.slice(0, 12)}
              </Badge>
            )}
            <Badge tone="ai" mono>
              {widget.agentType || "agent"}
            </Badge>
            {sessionId && (
              <Badge tone="green" mono>
                {sessionId.slice(0, 8)}
              </Badge>
            )}
          </div>
        }
      />
      <CardBody className="flex flex-col gap-2.5 flex-1">
        {/* Live bound Workshop context chips */}
        <div className="flex flex-wrap items-center gap-1.5" data-testid={`workshop-agent-context-${widget.id}`}>
          <span className="text-[11px] font-medium" style={{ color: "var(--text-muted)" }}>
            {t("appBuilder.agentContextLabel")}:
          </span>
          {contextSummary.length > 0 ? (
            contextSummary.map((c) => (
              <Badge key={c.name} tone="blue" mono className="text-[10.5px]">
                {c.label}
              </Badge>
            ))
          ) : (
            <span className="text-[11px]" style={{ color: "var(--text-faint)" }}>
              {t("appBuilder.agentNoContext")}
            </span>
          )}
        </div>

        {/* Message feed */}
        <div
          className="rounded-[8px] border p-2.5 flex flex-col gap-2 min-h-[160px] max-h-[340px] overflow-y-auto"
          style={{ borderColor: "var(--border-subtle)", background: "var(--bg-surface-muted)" }}
        >
          {messages.length === 0 ? (
            <div className="py-6 text-center text-[12px]" style={{ color: "var(--text-muted)" }}>
              {t("appBuilder.agentEmptyPrompt")}
            </div>
          ) : (
            messages.map((m) => {
              const text = renderMessageText(m);
              const proposal = m.role === "assistant" ? extractProposal(m) : undefined;
              if (!text && !proposal) return null;
              const propStatus = proposal ? submittedScenarios[proposal.scenarioId] || proposal.status : "";
              const isPreviewing = Boolean(proposal && effectiveActiveScenario === proposal.scenarioId);
              return (
                <div
                  key={m.messageId || `${m.seq}-${m.role}`}
                  className={`rounded-[8px] px-2.5 py-2 text-[12px] ${
                    m.role === "user" ? "ml-6 border" : "mr-2 border"
                  }`}
                  style={
                    m.role === "user"
                      ? { background: "var(--accent-soft)", borderColor: "var(--accent)" }
                      : { background: "var(--bg-surface)", borderColor: "var(--border-subtle)" }
                  }
                >
                  <div className="text-[10px] font-semibold uppercase mb-0.5" style={{ color: "var(--text-muted)" }}>
                    {m.role === "user" ? t("appBuilder.agentRoleUser") : widget.agentType || "AIP Agent"}
                  </div>
                  {m.role === "assistant" ? (
                    <>
                      {text && <MarkdownContent content={text} />}
                      {proposal && (
                        <div
                          className="mt-2 rounded-lg border p-2.5 flex flex-col gap-2"
                          style={{
                            borderColor: "var(--accent)",
                            background: "var(--bg-surface-muted)",
                          }}
                          data-testid="workshop-scenario-proposal-card"
                        >
                          <div className="flex items-center justify-between gap-2 flex-wrap">
                            <div className="flex items-center gap-1.5 min-w-0">
                              <FlaskConical size={13} style={{ color: "var(--accent)" }} />
                              <span className="font-semibold text-[12px] truncate" style={{ color: "var(--text-primary)" }}>
                                {t("appBuilder.scenarioProposalTitle")} · {proposal.scenarioName || proposal.scenarioId}
                              </span>
                            </div>
                            <Badge tone={propStatus === "PENDING_APPROVAL" ? "amber" : propStatus === "COMMITTED" ? "green" : "ai"} mono>
                              {propStatus || "OPEN"}
                            </Badge>
                          </div>

                          <div className="text-[11px]" style={{ color: "var(--text-muted)" }}>
                            {t("appBuilder.scenarioProposalProtectedHint")}
                          </div>

                          {/* Coalesced Edit Summary Chips */}
                          <div className="flex flex-wrap items-center gap-1.5">
                            <Badge tone="green" mono>
                              {t("appBuilder.scenarioProposalCreated", { count: proposal.editSummary?.created ?? 0 })}
                            </Badge>
                            <Badge tone="blue" mono>
                              {t("appBuilder.scenarioProposalModified", { count: proposal.editSummary?.modified ?? 0 })}
                            </Badge>
                            <Badge tone="red" mono>
                              {t("appBuilder.scenarioProposalDeleted", { count: proposal.editSummary?.deleted ?? 0 })}
                            </Badge>
                            {(proposal.editSummary?.links ?? 0) > 0 && (
                              <Badge tone="neutral" mono>
                                {t("appBuilder.scenarioProposalLinks", { count: proposal.editSummary?.links ?? 0 })}
                              </Badge>
                            )}
                          </div>

                          {/* KPI Before -> After Deltas (up to 4) */}
                          {proposal.kpiDeltas && proposal.kpiDeltas.length > 0 && (
                            <div className="flex flex-col gap-1">
                              <div className="text-[10.5px] font-medium" style={{ color: "var(--text-muted)" }}>
                                {t("appBuilder.scenarioProposalKpiHeading")}
                              </div>
                              <div className="grid grid-cols-2 gap-1.5">
                                {proposal.kpiDeltas.slice(0, 4).map((kpi) => {
                                  const sign = kpi.delta > 0 ? "+" : "";
                                  const deltaTone: BadgeTone =
                                    kpi.delta === 0 ? "neutral" : kpi.delta > 0 ? "green" : "amber";
                                  const kpiWidget = pageWidgets?.find((pw) => pw.id === kpi.metricId);
                                  const kpiLabel =
                                    kpiWidget?.i18n?.[locale]?.displayName ||
                                    kpi.label ||
                                    `${kpi.objectType}.${kpi.property}`;
                                  return (
                                    <div
                                      key={kpi.metricId}
                                      className="rounded border px-2 py-1.5 flex flex-col gap-0.5"
                                      style={{
                                        borderColor: "var(--border-subtle)",
                                        background: "var(--bg-surface)",
                                      }}
                                      data-testid={`proposal-kpi-delta-${kpi.metricId}`}
                                    >
                                      <div className="text-[10.5px] truncate" style={{ color: "var(--text-muted)" }}>
                                        {kpiLabel}
                                      </div>
                                      <div className="flex items-center justify-between gap-1 font-mono-num text-[11.5px]">
                                        <span style={{ color: "var(--text-secondary)" }}>
                                          {kpi.baseline.toLocaleString()} → {kpi.scenarioValue.toLocaleString()}
                                        </span>
                                        <Badge tone={deltaTone} mono>
                                          {sign}
                                          {kpi.delta.toLocaleString()}
                                          {kpi.deltaPercent !== undefined ? ` (${sign}${kpi.deltaPercent.toFixed(1)}%)` : ""}
                                        </Badge>
                                      </div>
                                    </div>
                                  );
                                })}
                              </div>
                            </div>
                          )}

                          {/* Dual Interactive Actions */}
                          <div className="flex items-center gap-2 flex-wrap pt-1">
                            <Button
                              size="xs"
                              variant={isPreviewing ? "default" : "primary"}
                              icon={<Eye size={11} />}
                              onClick={() => handlePreviewScenario(proposal)}
                              data-testid={`proposal-preview-scenario-${proposal.scenarioId}`}
                            >
                              {isPreviewing
                                ? t("appBuilder.scenarioProposalPreviewingBtn")
                                : t("appBuilder.scenarioProposalPreviewBtn")}
                            </Button>
                            <Button
                              size="xs"
                              variant="default"
                              icon={<CheckCircle2 size={11} />}
                              loading={submittingScenarioId === proposal.scenarioId}
                              disabled={propStatus === "PENDING_APPROVAL" || propStatus === "COMMITTED"}
                              onClick={() => void handleSubmitScenario(proposal)}
                              data-testid={`proposal-submit-scenario-${proposal.scenarioId}`}
                            >
                              {submittingScenarioId === proposal.scenarioId
                                ? t("appBuilder.scenarioProposalSubmittingBtn")
                                : t("appBuilder.scenarioProposalSubmitBtn")}
                            </Button>
                          </div>
                        </div>
                      )}
                      {sessionId && m.messageId && (
                        <AgentMessageFeedbackBar
                          session={session}
                          sessionId={sessionId}
                          messageId={m.messageId}
                          existing={feedbackByMsg[m.messageId]}
                          compact
                          onSubmitted={(fb) => setFeedbackByMsg((prev) => ({ ...prev, [fb.messageId]: fb }))}
                        />
                      )}
                    </>
                  ) : (
                    <div className="whitespace-pre-wrap">{text}</div>
                  )}
                </div>
              );
            })
          )}
        </div>

        {pendingClarification && (
          <div data-testid={`workshop-agent-clarification-${widget.id}`}>
            <AgentClarificationCard
              clarification={pendingClarification}
              busy={sending}
              onSubmit={handleSubmitClarification}
            />
          </div>
        )}

        {errorMsg && <Callout tone="danger">{errorMsg}</Callout>}

        <form
          className="flex items-center gap-2"
          onSubmit={(e) => {
            e.preventDefault();
            void handleSend();
          }}
        >
          <Input
            className="flex-1 h-8 text-[12px]"
            value={input}
            onChange={(e) => setInput(e.target.value)}
            placeholder={t("appBuilder.agentInputPlaceholder")}
            data-testid={`workshop-agent-input-${widget.id}`}
          />
          <Button
            type="submit"
            size="xs"
            variant="primary"
            icon={<Send size={12} />}
            loading={sending}
            disabled={!input.trim() || !widget.agentType}
            data-testid={`workshop-agent-send-${widget.id}`}
          >
            {t("appBuilder.agentSendBtn")}
          </Button>
        </form>
      </CardBody>
    </Card>
  );
}
