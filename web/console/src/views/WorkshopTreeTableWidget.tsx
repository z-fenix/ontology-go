import {
  AlertTriangle,
  Check,
  CheckSquare,
  ChevronDown,
  ChevronRight,
  Edit3,
  GitBranch,
  Loader2,
  Lock,
  Play,
  X,
} from "lucide-react";
import { useCallback, useEffect, useMemo, useState } from "react";
import { useTranslation } from "react-i18next";
import {
  applyActionBatch,
  searchObjects,
  validateAction,
  type SessionConfig,
} from "../api";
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
import type { AppLocale } from "../i18n";
import { resolveEnumLabel, resolveLabel, translateApiError } from "../i18n/ontology";
import type {
  ActionParam,
  ApplyBatchItemResult,
  CompiledOntology,
  I18nMap,
  ObjectView,
  WorkshopBulkActionSpec,
  WorkshopInlineEditColumnSpec,
  WorkshopWidgetSpec,
} from "../types";
import { FormattedPropertyValue } from "../utils/propertyRender";
import { useRepeatableApply } from "../utils/repeatableApply";

function localize(i18n: I18nMap | undefined, fallback: string, locale: string): string {
  const entry = i18n?.[locale] ?? i18n?.[locale.startsWith("en") ? "en-US" : "zh-CN"];
  return entry?.displayName || fallback;
}

function defaultStatusTone(raw: string): BadgeTone {
  const s = raw.toUpperCase();
  if (
    s.includes("DELAY") ||
    s === "CRITICAL" ||
    s === "HALTED" ||
    s === "AT_RISK" ||
    s === "GROUNDED" ||
    s === "URGENT" ||
    s === "ESCALATED"
  ) {
    return "red";
  }
  if (s === "HIGH" || s === "CONSTRAINED" || s === "OPEN" || s === "PENDING" || s === "WARNING") return "amber";
  if (s === "EXPEDITED" || s === "REROUTED" || s === "IN_PROGRESS" || s === "MITIGATING") return "blue";
  if (
    s === "ACTIVE" ||
    s === "OPERATIONAL" ||
    s === "ON_TRACK" ||
    s === "FULFILLED" ||
    s === "RESOLVED" ||
    s === "CLOSED"
  ) {
    return "green";
  }
  return "neutral";
}

function plainFormat(val: unknown): string {
  if (val === null || val === undefined || val === "") return "—";
  if (typeof val === "object") return JSON.stringify(val);
  return String(val);
}

function enumValuesForParam(param: ActionParam, ontology: CompiledOntology): string[] | undefined {
  if (param.constraints?.enum?.length) return param.constraints.enum;
  if (param.valueType && ontology.valueTypes?.[param.valueType]?.constraints?.enum?.length) {
    return ontology.valueTypes[param.valueType].constraints?.enum;
  }
  return undefined;
}

function evalLiteralBinding(raw: string): unknown {
  const t = raw.trim();
  if ((t.startsWith("'") && t.endsWith("'")) || (t.startsWith('"') && t.endsWith('"'))) {
    return t.slice(1, -1);
  }
  if (t === "true") return true;
  if (t === "false") return false;
  if (t !== "" && !Number.isNaN(Number(t))) return Number(t);
  return t;
}

export interface FlattenedTreeRow {
  key: string;
  row: ObjectView;
  depth: number;
  cycleDetected: boolean;
  canExpand: boolean;
  isExpanded: boolean;
  isLoading: boolean;
  reachedMaxDepth: boolean;
}

export function flattenTreeRows(
  roots: ObjectView[],
  childrenByParent: Record<string, ObjectView[]>,
  expandedPks: Record<string, boolean>,
  loadingParents: Record<string, boolean>,
  knownEmptyParents: Record<string, boolean>,
  maxDepth: number,
): FlattenedTreeRow[] {
  const out: FlattenedTreeRow[] = [];

  const visit = (nodes: ObjectView[], depth: number, ancestorPath: Set<string>, keyPrefix: string) => {
    for (const row of nodes) {
      const nodeKey = `${keyPrefix}/${row.pk}`;
      const cycleDetected = ancestorPath.has(row.pk);
      const reachedMaxDepth = !cycleDetected && depth >= maxDepth;
      const isLoading = Boolean(loadingParents[row.pk]);
      const canExpand = !cycleDetected && !reachedMaxDepth && !knownEmptyParents[row.pk];
      const isExpanded = !cycleDetected && !reachedMaxDepth && Boolean(expandedPks[row.pk]);

      out.push({
        key: nodeKey,
        row,
        depth,
        cycleDetected,
        canExpand,
        isExpanded,
        isLoading,
        reachedMaxDepth,
      });

      if (isExpanded && !isLoading) {
        const nextAncestors = new Set(ancestorPath);
        nextAncestors.add(row.pk);
        const kids = childrenByParent[row.pk] ?? [];
        visit(kids, depth + 1, nextAncestors, nodeKey);
      }
    }
  };

  visit(roots, 1, new Set<string>(), "root");
  return out;
}

export interface WorkshopTreeTableWidgetProps {
  widget: WorkshopWidgetSpec;
  title: string;
  ontology: CompiledOntology;
  session: SessionConfig;
  locale: AppLocale;
  objectType: string;
  baseWhere?: Record<string, unknown>;
  refreshTick: number;
  selectedRow: ObjectView | null;
  onSelectRow: (row: ObjectView) => void;
  onRefresh: () => void;
}

export function WorkshopTreeTableWidget({
  widget: w,
  title,
  ontology,
  session,
  locale,
  objectType,
  baseWhere,
  refreshTick,
  selectedRow,
  onSelectRow,
  onRefresh,
}: WorkshopTreeTableWidgetProps) {
  const { t } = useTranslation();
  const { toast } = useToast();

  const ot = ontology.objectTypes[objectType];
  const parentProperty = w.parentProperty || "";
  const effectiveMaxDepth = Math.min(10, Math.max(1, w.maxDepth ?? 5));
  const cols = w.columns && w.columns.length > 0 ? w.columns : ot?.propertyOrder?.slice(0, 6) ?? [];

  const bulkActions = w.bulkActions ?? [];
  const enableMultiSelect = Boolean(w.multiSelect || bulkActions.length > 0);
  const inlineMap = useMemo(() => {
    const m = new Map<string, WorkshopInlineEditColumnSpec>();
    for (const ie of w.inlineEdit ?? []) m.set(ie.property, ie);
    return m;
  }, [w.inlineEdit]);

  const [roots, setRoots] = useState<ObjectView[]>([]);
  const [rootsLoading, setRootsLoading] = useState(true);
  const [rootsError, setRootsError] = useState<string | undefined>(undefined);
  const [expandedPks, setExpandedPks] = useState<Record<string, boolean>>({});
  const [childrenByParent, setChildrenByParent] = useState<Record<string, ObjectView[]>>({});
  const [loadingParents, setLoadingParents] = useState<Record<string, boolean>>({});
  const [knownEmptyParents, setKnownEmptyParents] = useState<Record<string, boolean>>({});

  // Multi-select & bulk modal state
  const [selectedPks, setSelectedPks] = useState<string[]>([]);
  const selectedSet = useMemo(() => new Set(selectedPks), [selectedPks]);
  const [activeBulk, setActiveBulk] = useState<WorkshopBulkActionSpec | null>(null);
  const [bulkAtomic, setBulkAtomic] = useState(false);
  const [bulkParams, setBulkParams] = useState<Record<string, string>>({});
  const [bulkRunning, setBulkRunning] = useState(false);
  const [bulkResults, setBulkResults] = useState<ApplyBatchItemResult[] | null>(null);

  // Governed inline edit state
  const [editingCell, setEditingCell] = useState<{ pk: string; col: string } | null>(null);
  const [editDraft, setEditDraft] = useState<string>("");
  const [editBusy, setEditBusy] = useState(false);
  const submitEdit = useRepeatableApply();

  const whereSignature = useMemo(() => JSON.stringify(baseWhere ?? null), [baseWhere]);

  const loadChildrenFor = useCallback(
    async (parentPk: string) => {
      if (!objectType || !parentProperty) return;
      setLoadingParents((prev) => ({ ...prev, [parentPk]: true }));
      try {
        const eqClause = { eq: { field: parentProperty, value: parentPk } };
        const where = baseWhere ? { and: [baseWhere, eqClause] } : eqClause;
        const page = await searchObjects(session, objectType, { where, pageSize: 100 }, true);
        const kids = page.data ?? [];
        setChildrenByParent((prev) => ({ ...prev, [parentPk]: kids }));
        setKnownEmptyParents((prev) => ({ ...prev, [parentPk]: kids.length === 0 }));
      } catch (e) {
        toast(translateApiError(e, t), { tone: "danger" });
      } finally {
        setLoadingParents((prev) => ({ ...prev, [parentPk]: false }));
      }
    },
    [baseWhere, objectType, parentProperty, session, t, toast],
  );

  // Load roots (root-only query when unfiltered; filtered forest derivation when user filters are active).
  useEffect(() => {
    let cancelled = false;
    if (!objectType || !parentProperty || !ontology.objectTypes[objectType]) {
      setRoots([]);
      setRootsLoading(false);
      return;
    }
    setRootsLoading(true);
    setRootsError(undefined);

    const run = async () => {
      try {
        if (!baseWhere) {
          const rootWhere = {
            or: [{ isNull: { field: parentProperty } }, { eq: { field: parentProperty, value: "" } }],
          };
          const page = await searchObjects(session, objectType, { where: rootWhere, pageSize: 100 }, true);
          if (cancelled) return;
          setRoots(page.data ?? []);
          setChildrenByParent({});
          setKnownEmptyParents({});
          setExpandedPks({});
        } else {
          const page = await searchObjects(session, objectType, { where: baseWhere, pageSize: 100 }, true);
          if (cancelled) return;
          const matched = page.data ?? [];
          const matchedPks = new Set(matched.map((r) => r.pk));
          const derivedRoots: ObjectView[] = [];
          const groupedChildren: Record<string, ObjectView[]> = {};
          for (const row of matched) {
            const rawParent = row.properties?.[parentProperty];
            const parentPk = rawParent === null || rawParent === undefined ? "" : String(rawParent).trim();
            if (!parentPk || !matchedPks.has(parentPk) || parentPk === row.pk) {
              derivedRoots.push(row);
            } else {
              if (!groupedChildren[parentPk]) groupedChildren[parentPk] = [];
              groupedChildren[parentPk].push(row);
            }
          }
          const autoExpanded: Record<string, boolean> = {};
          const emptyMap: Record<string, boolean> = {};
          for (const r of matched) {
            const kids = groupedChildren[r.pk] ?? [];
            if (kids.length > 0) {
              autoExpanded[r.pk] = true;
            } else {
              emptyMap[r.pk] = true;
            }
          }
          setRoots(derivedRoots);
          setChildrenByParent(groupedChildren);
          setKnownEmptyParents(emptyMap);
          setExpandedPks(autoExpanded);
        }
      } catch (e) {
        if (!cancelled) setRootsError(translateApiError(e, t));
      } finally {
        if (!cancelled) setRootsLoading(false);
      }
    };

    void run();
    return () => {
      cancelled = true;
    };
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [objectType, parentProperty, whereSignature, session.ontology, session.branch, session.scenarioId, refreshTick]);

  const toggleExpand = (item: FlattenedTreeRow) => {
    if (!item.canExpand) return;
    const pk = item.row.pk;
    if (expandedPks[pk]) {
      setExpandedPks((prev) => ({ ...prev, [pk]: false }));
      return;
    }
    setExpandedPks((prev) => ({ ...prev, [pk]: true }));
    if (childrenByParent[pk] === undefined && !loadingParents[pk]) {
      void loadChildrenFor(pk);
    }
  };

  const visibleNodes = useMemo(
    () =>
      flattenTreeRows(
        roots,
        childrenByParent,
        expandedPks,
        loadingParents,
        knownEmptyParents,
        effectiveMaxDepth,
      ),
    [roots, childrenByParent, expandedPks, loadingParents, knownEmptyParents, effectiveMaxDepth],
  );

  const uniqueVisibleRows = useMemo(() => {
    const map = new Map<string, ObjectView>();
    for (const item of visibleNodes) {
      if (!map.has(item.row.pk)) map.set(item.row.pk, item.row);
    }
    return Array.from(map.values());
  }, [visibleNodes]);

  const selectedRows = useMemo(
    () => uniqueVisibleRows.filter((r) => selectedSet.has(r.pk)),
    [uniqueVisibleRows, selectedSet],
  );

  const toggleRowCheck = (pk: string) => {
    setSelectedPks((prev) => (prev.includes(pk) ? prev.filter((x) => x !== pk) : [...prev, pk]));
  };

  const toggleAllChecks = () => {
    if (uniqueVisibleRows.length > 0 && uniqueVisibleRows.every((r) => selectedSet.has(r.pk))) {
      setSelectedPks([]);
    } else {
      setSelectedPks(uniqueVisibleRows.map((r) => r.pk));
    }
  };

  const openBulkModal = (ba: WorkshopBulkActionSpec) => {
    setActiveBulk(ba);
    setBulkAtomic(Boolean(ba.atomic));
    setBulkResults(null);
    const initial: Record<string, string> = {};
    const at = ontology.actionTypes?.[ba.actionType];
    for (const [k, p] of Object.entries(at?.parameters ?? {})) {
      if (k === ba.objectParam) continue;
      if (ba.paramBindings?.[k] !== undefined) {
        initial[k] = String(evalLiteralBinding(ba.paramBindings[k]));
      } else if (p.default !== undefined) {
        initial[k] = String(p.default);
      } else {
        initial[k] = "";
      }
    }
    setBulkParams(initial);
  };

  const runBulkAction = async () => {
    if (!activeBulk || selectedRows.length === 0) return;
    const at = ontology.actionTypes?.[activeBulk.actionType];
    const objParamSpec = at?.parameters?.[activeBulk.objectParam];
    setBulkRunning(true);
    try {
      const requests = selectedRows.map((row) => {
        const parameters: Record<string, unknown> = {};
        if (objParamSpec?.type?.interface) {
          parameters[activeBulk.objectParam] = { type: row.type, pk: row.pk };
        } else {
          parameters[activeBulk.objectParam] = row.pk;
        }
        for (const [k, rawVal] of Object.entries(bulkParams)) {
          const ps = at?.parameters?.[k];
          if (!ps || rawVal === "") continue;
          if (ps.type.base === "integer" || ps.type.base === "long" || ps.type.base === "double" || ps.type.base === "decimal") {
            parameters[k] = Number(rawVal);
          } else if (ps.type.base === "boolean") {
            parameters[k] = rawVal === "true";
          } else {
            parameters[k] = rawVal;
          }
        }
        return { parameters };
      });
      const resp = await applyActionBatch(session, activeBulk.actionType, requests, { atomic: bulkAtomic });
      const items = resp.results ?? [];
      setBulkResults(items);
      let ok = 0;
      let pending = 0;
      let failed = 0;
      for (const it of items) {
        if (it.error) failed++;
        else if (it.result?.status === "PENDING_APPROVAL") pending++;
        else ok++;
      }
      toast(t("workshopOps.bulkSummarySuccess", { ok, pending, failed }), {
        tone: failed > 0 ? "warning" : "success",
      });
      if (failed === 0) setSelectedPks([]);
      onRefresh();
    } catch (e) {
      toast(translateApiError(e, t), { tone: "danger" });
    } finally {
      setBulkRunning(false);
    }
  };

  const commitInlineEdit = async (row: ObjectView, ie: WorkshopInlineEditColumnSpec) => {
    const at = ontology.actionTypes?.[ie.actionType];
    if (!at) return;
    const objParamSpec = at.parameters?.[ie.objectParam];
    const valParamSpec = at.parameters?.[ie.valueParam];
    const parameters: Record<string, unknown> = {};
    if (objParamSpec?.type?.interface) {
      parameters[ie.objectParam] = { type: row.type, pk: row.pk };
    } else {
      parameters[ie.objectParam] = row.pk;
    }
    if (
      valParamSpec?.type?.base === "integer" ||
      valParamSpec?.type?.base === "long" ||
      valParamSpec?.type?.base === "double" ||
      valParamSpec?.type?.base === "decimal"
    ) {
      parameters[ie.valueParam] = Number(editDraft);
    } else if (valParamSpec?.type?.base === "boolean") {
      parameters[ie.valueParam] = editDraft === "true";
    } else {
      parameters[ie.valueParam] = editDraft;
    }
    for (const [k, expr] of Object.entries(ie.paramBindings ?? {})) {
      if (k !== ie.objectParam && k !== ie.valueParam) {
        parameters[k] = evalLiteralBinding(expr);
      }
    }

    setEditBusy(true);
    try {
      const check = await validateAction(session, ie.actionType, parameters);
      const failedCrit = check.validation?.criteria?.find((cr) => !cr.passed);
      if (check.validation?.result === "INVALID" || failedCrit) {
        toast(failedCrit?.message || t("common.unknownError"), { tone: "danger" });
        return;
      }
      const res = await submitEdit(session, ie.actionType, parameters);
      setEditingCell(null);
      if (res.status === "PENDING_APPROVAL") {
        toast(t("workshopOps.inlinePendingApproval", { id: res.approvalId || res.actionRid || "" }), {
          tone: "warning",
        });
      } else {
        toast(t("workshopOps.inlineSaved", { action: resolveLabel(at, locale, ie.actionType) }), {
          tone: "success",
        });
      }
      onRefresh();
    } catch (e) {
      toast(translateApiError(e, t), { tone: "danger" });
    } finally {
      setEditBusy(false);
    }
  };

  const activeBulkActionDef = activeBulk ? ontology.actionTypes?.[activeBulk.actionType] : undefined;

  return (
    <Card className="overflow-hidden h-full" data-testid={`workshop-tree-table-${w.id}`}>
      <CardHeader
        title={
          <span className="flex items-center gap-1.5">
            <GitBranch size={14} style={{ color: "var(--accent)" }} />
            {title}
          </span>
        }
        action={
          <div className="flex items-center gap-1.5 flex-wrap">
            <Badge tone="neutral" mono>
              {parentProperty}
            </Badge>
            <Badge tone="blue">{t("workshopOps.treeDepthLabel", { depth: effectiveMaxDepth })}</Badge>
            {w.outputVariable && (
              <Badge tone="ai" mono>
                → {w.outputVariable}
              </Badge>
            )}
            <Badge mono>{visibleNodes.length}</Badge>
          </div>
        }
      />

      {enableMultiSelect && selectedRows.length > 0 && (
        <div
          className="px-3.5 py-2 border-b flex items-center justify-between gap-2 flex-wrap"
          style={{ background: "var(--accent-soft)", borderColor: "var(--border-subtle)" }}
          data-testid={`workshop-tree-bulk-bar-${w.id}`}
        >
          <div className="flex items-center gap-2 text-[12px] font-medium" style={{ color: "var(--accent-text)" }}>
            <CheckSquare size={14} />
            <span>{t("workshopOps.selectedCount", { count: selectedRows.length })}</span>
            <Button size="xs" variant="ghost" onClick={() => setSelectedPks([])}>
              {t("workshopOps.clearSelection")}
            </Button>
          </div>
          <div className="flex items-center gap-1.5 flex-wrap">
            {bulkActions.map((ba) => (
              <Button
                key={ba.id}
                size="xs"
                variant={(ba.variant as "default" | "primary" | "danger" | "ghost" | "success" | "warning") || "primary"}
                icon={<Play size={11} />}
                onClick={() => openBulkModal(ba)}
                data-testid={`workshop-tree-bulk-btn-${ba.id}`}
              >
                {localize(ba.i18n, ba.label, locale)}
              </Button>
            ))}
          </div>
        </div>
      )}

      {rootsError ? (
        <CardBody>
          <Callout tone="danger">{rootsError}</Callout>
        </CardBody>
      ) : rootsLoading ? (
        <CardBody className="py-10 text-center">
          <Spinner label={t("workshopOps.treeLoadingRoots")} />
        </CardBody>
      ) : visibleNodes.length === 0 ? (
        <CardBody className="py-8">
          <EmptyState title={t("workshopOps.treeEmptyRoots")} />
        </CardBody>
      ) : (
        <div className="overflow-x-auto max-h-[520px]">
          <table className="console-table compact">
            <thead>
              <tr>
                {enableMultiSelect && (
                  <th className="w-8">
                    <input
                      type="checkbox"
                      checked={uniqueVisibleRows.length > 0 && uniqueVisibleRows.every((r) => selectedSet.has(r.pk))}
                      onChange={toggleAllChecks}
                      data-testid={`workshop-tree-select-all-${w.id}`}
                    />
                  </th>
                )}
                {cols.map((c) => {
                  const hasInline = inlineMap.has(c);
                  return (
                    <th key={c}>
                      <span className="inline-flex items-center gap-1">
                        {resolveLabel(ot?.properties?.[c], locale, c)}
                        {hasInline && (
                          <span title={t("workshopOps.inlineEditHint")} style={{ color: "var(--accent)" }}>
                            <Edit3 size={10} />
                          </span>
                        )}
                      </span>
                    </th>
                  );
                })}
              </tr>
            </thead>
            <tbody>
              {visibleNodes.map((item) => {
                const { row, depth, cycleDetected, canExpand, isExpanded, isLoading, reachedMaxDepth } = item;
                const isSelected = selectedRow?.pk === row.pk && selectedRow?.type === row.type;
                const isChecked = selectedSet.has(row.pk);

                return (
                  <tr
                    key={item.key}
                    className="cursor-pointer transition-colors"
                    style={isSelected || isChecked ? { background: "var(--accent-soft)" } : undefined}
                    data-testid={`tree-row-${row.pk}`}
                    data-depth={depth}
                    onClick={() => onSelectRow(row)}
                  >
                    {enableMultiSelect && (
                      <td onClick={(e) => e.stopPropagation()}>
                        <input
                          type="checkbox"
                          aria-label={row.pk}
                          checked={isChecked}
                          onChange={() => toggleRowCheck(row.pk)}
                          data-testid={`tree-check-${row.pk}`}
                        />
                      </td>
                    )}
                    {cols.map((c, colIdx) => {
                      const prop = ot?.properties?.[c];
                      const val = c === ot?.primaryKey ? row.pk : row.properties?.[c];
                      const isR = (row.__redacted ?? []).includes(c);
                      const ie = !isR ? inlineMap.get(c) : undefined;
                      const isEditing = editingCell?.pk === row.pk && editingCell?.col === c;
                      const enumRes =
                        !isR && val !== null && val !== undefined && typeof val !== "object"
                          ? resolveEnumLabel(val, prop, ontology, locale)
                          : null;
                      const inlineEnumOpts =
                        ie && ontology.actionTypes?.[ie.actionType]?.parameters?.[ie.valueParam]
                          ? enumValuesForParam(ontology.actionTypes[ie.actionType].parameters[ie.valueParam], ontology)
                          : prop?.constraints?.enum ??
                            (prop?.valueType ? ontology.valueTypes?.[prop.valueType]?.constraints?.enum : undefined);

                      const renderedCell = isR ? (
                        <Badge tone="amber">
                          <Lock size={9} />
                        </Badge>
                      ) : isEditing && ie ? (
                        <div className="flex items-center gap-1" onClick={(e) => e.stopPropagation()}>
                          {inlineEnumOpts && inlineEnumOpts.length > 0 ? (
                            <Select
                              value={editDraft}
                              onChange={(e) => setEditDraft(e.target.value)}
                              className="h-7 text-[11.5px] min-w-[110px]"
                            >
                              {inlineEnumOpts.map((opt) => (
                                <option key={opt} value={opt}>
                                  {resolveEnumLabel(opt, prop, ontology, locale).label}
                                </option>
                              ))}
                            </Select>
                          ) : (
                            <Input
                              value={editDraft}
                              onChange={(e) => setEditDraft(e.target.value)}
                              className="h-7 text-[11.5px] w-28"
                            />
                          )}
                          <Button
                            size="xs"
                            variant="primary"
                            icon={<Check size={11} />}
                            loading={editBusy}
                            onClick={() => void commitInlineEdit(row, ie)}
                          />
                          <Button
                            size="xs"
                            variant="ghost"
                            icon={<X size={11} />}
                            onClick={() => setEditingCell(null)}
                          />
                        </div>
                      ) : prop?.renderHints ? (
                        <FormattedPropertyValue value={val} property={prop} ontology={ontology} locale={locale} />
                      ) : enumRes?.isLocalized ? (
                        <Badge tone={defaultStatusTone(enumRes.raw)}>{enumRes.label}</Badge>
                      ) : (
                        <span>{plainFormat(val)}</span>
                      );

                      return (
                        <td
                          key={c}
                          className="font-mono-num text-[12px]"
                          onClick={(e) => {
                            if (ie && !isEditing) {
                              e.stopPropagation();
                              setEditingCell({ pk: row.pk, col: c });
                              setEditDraft(val === null || val === undefined ? "" : String(val));
                            }
                          }}
                          title={ie ? t("workshopOps.inlineEditHint") : undefined}
                        >
                          {colIdx === 0 ? (
                            <div
                              className="flex items-center gap-1.5"
                              style={{ paddingLeft: `${(depth - 1) * 20}px` }}
                            >
                              {canExpand ? (
                                <button
                                  type="button"
                                  aria-label={isExpanded ? t("workshopOps.treeCollapseAria") : t("workshopOps.treeExpandAria")}
                                  data-testid={`tree-expand-${row.pk}`}
                                  onClick={(e) => {
                                    e.stopPropagation();
                                    toggleExpand(item);
                                  }}
                                  className="inline-flex h-5 w-5 shrink-0 items-center justify-center rounded hover:bg-[var(--bg-subtle)] cursor-pointer"
                                  style={{ color: "var(--text-secondary)" }}
                                >
                                  {isLoading ? (
                                    <Loader2 size={12} className="animate-spin" />
                                  ) : isExpanded ? (
                                    <ChevronDown size={13} />
                                  ) : (
                                    <ChevronRight size={13} />
                                  )}
                                </button>
                              ) : (
                                <span className="inline-flex h-5 w-5 shrink-0 items-center justify-center text-[10px] opacity-40">
                                  •
                                </span>
                              )}
                              {renderedCell}
                              {cycleDetected && (
                                <Badge tone="red" className="text-[10px]" data-testid={`tree-cycle-badge-${row.pk}`}>
                                  <AlertTriangle size={10} className="mr-0.5" />
                                  {t("workshopOps.treeCycleBadge")}
                                </Badge>
                              )}
                              {reachedMaxDepth && (
                                <Badge tone="neutral" className="text-[10px]" data-testid={`tree-maxdepth-badge-${row.pk}`}>
                                  {t("workshopOps.treeMaxDepthBadge", { depth: effectiveMaxDepth })}
                                </Badge>
                              )}
                            </div>
                          ) : (
                            <span className="inline-flex items-center gap-1">
                              {renderedCell}
                              {ie && !isEditing && <Edit3 size={10} className="opacity-45" />}
                            </span>
                          )}
                        </td>
                      );
                    })}
                  </tr>
                );
              })}
            </tbody>
          </table>
        </div>
      )}

      <Modal
        open={Boolean(activeBulk)}
        onClose={() => setActiveBulk(null)}
        title={
          activeBulk
            ? t("workshopOps.bulkModalTitle", {
                action: resolveLabel(activeBulkActionDef, locale, activeBulk.actionType),
              })
            : ""
        }
      >
        {activeBulk && activeBulkActionDef && (
          <div className="flex flex-col gap-3">
            <div className="text-[12px]" style={{ color: "var(--text-secondary)" }}>
              {t("workshopOps.selectedCount", { count: selectedRows.length })}:{" "}
              <span className="font-mono-num">
                {selectedRows.slice(0, 8).map((r) => r.pk).join(", ")}
                {selectedRows.length > 8 ? ` +${selectedRows.length - 8}` : ""}
              </span>
            </div>

            {(activeBulkActionDef.paramOrder ?? Object.keys(activeBulkActionDef.parameters ?? {}))
              .filter((k) => k !== activeBulk.objectParam)
              .map((k) => {
                const p = activeBulkActionDef.parameters[k];
                if (!p) return null;
                const enumVals = enumValuesForParam(p, ontology);
                return (
                  <div key={k}>
                    <FieldLabel required={p.required}>{resolveLabel(p, locale, p.apiName)}</FieldLabel>
                    {enumVals && enumVals.length > 0 ? (
                      <Select
                        value={bulkParams[k] ?? ""}
                        onChange={(e) => setBulkParams((prev) => ({ ...prev, [k]: e.target.value }))}
                        className="w-full"
                      >
                        <option value="">—</option>
                        {enumVals.map((opt) => (
                          <option key={opt} value={opt}>
                            {opt}
                          </option>
                        ))}
                      </Select>
                    ) : (
                      <Input
                        value={bulkParams[k] ?? ""}
                        onChange={(e) => setBulkParams((prev) => ({ ...prev, [k]: e.target.value }))}
                      />
                    )}
                  </div>
                );
              })}

            <label className="inline-flex items-center gap-2 text-[12px] cursor-pointer">
              <input type="checkbox" checked={bulkAtomic} onChange={(e) => setBulkAtomic(e.target.checked)} />
              <span>{t("workshopOps.bulkAtomicLabel")}</span>
            </label>

            {bulkResults && (
              <div
                className="max-h-40 overflow-y-auto rounded border p-2 text-[11.5px] flex flex-col gap-1"
                style={{ borderColor: "var(--border-subtle)" }}
              >
                {bulkResults.map((it) => (
                  <div key={it.index} className="flex items-center justify-between gap-2">
                    <span className="font-mono-num">{selectedRows[it.index]?.pk ?? `#${it.index + 1}`}</span>
                    {it.error ? (
                      <Badge tone="red">{it.error.errorCode || it.error.message}</Badge>
                    ) : (
                      <Badge tone={it.result?.status === "PENDING_APPROVAL" ? "amber" : "green"}>
                        {it.result?.status || "APPLIED"}
                      </Badge>
                    )}
                  </div>
                ))}
              </div>
            )}

            <div className="flex justify-end gap-2 pt-2">
              <Button size="sm" onClick={() => setActiveBulk(null)}>
                {t("common.close")}
              </Button>
              <Button
                size="sm"
                variant="primary"
                loading={bulkRunning}
                disabled={selectedRows.length === 0}
                onClick={() => void runBulkAction()}
                data-testid="workshop-tree-bulk-submit-btn"
              >
                {bulkRunning
                  ? t("workshopOps.bulkRunning")
                  : t("workshopOps.bulkRunBtn", { count: selectedRows.length })}
              </Button>
            </div>
          </div>
        )}
      </Modal>
    </Card>
  );
}
