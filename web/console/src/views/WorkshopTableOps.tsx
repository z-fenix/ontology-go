import { Check, CheckSquare, Edit3, Lock, Play, Table2, X } from "lucide-react";
import { useEffect, useMemo, useState } from "react";
import { useTranslation } from "react-i18next";
import {
  applyActionBatch,
  batchObjectWritebackStatus,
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
import { resolveEnumLabel, resolveLabel, translateApiError } from "../i18n/ontology";
import type { AppLocale } from "../i18n";
import type {
  ActionParam,
  ApplyBatchItemResult,
  CompiledOntology,
  I18nMap,
  ObjectView,
  ObjectWritebackStatus,
  WorkshopBulkActionSpec,
  WorkshopInlineEditColumnSpec,
  WorkshopWidgetSpec,
} from "../types";
import { bindRowToAction } from "../utils/objectReferences";
import { FormattedPropertyValue } from "../utils/propertyRender";
import { useRepeatableApply } from "../utils/repeatableApply";
import { MediaReferenceBadge, isMediaReferenceValue } from "../components/MediaReferencePreview";
import { ComputeErrorBadge } from "../components/ComputeErrorBadge";
import { WritebackStatusBadge } from "../components/WritebackStatusBadge";

function localize(i18n: I18nMap | undefined, fallback: string, locale: string): string {
  const entry = i18n?.[locale] ?? i18n?.[locale.startsWith("en") ? "en-US" : "zh-CN"];
  return entry?.displayName || fallback;
}

function defaultStatusTone(raw: string): BadgeTone {
  const s = raw.toUpperCase();
  if (s.includes("DELAY") || s === "CRITICAL" || s === "HALTED" || s === "AT_RISK" || s === "GROUNDED" || s === "URGENT" || s === "ESCALATED") {
    return "red";
  }
  if (s === "HIGH" || s === "CONSTRAINED" || s === "OPEN" || s === "PENDING" || s === "WARNING") return "amber";
  if (s === "EXPEDITED" || s === "REROUTED" || s === "IN_PROGRESS" || s === "MITIGATING") return "blue";
  if (s === "ACTIVE" || s === "OPERATIONAL" || s === "ON_TRACK" || s === "FULFILLED" || s === "RESOLVED" || s === "CLOSED") return "green";
  return "neutral";
}

function plainFormat(val: unknown): string {
  if (val === null || val === undefined) return "—";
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

export interface WorkshopObjectTableWidgetProps {
  widget: WorkshopWidgetSpec;
  title: string;
  ontology: CompiledOntology;
  session: SessionConfig;
  locale: AppLocale;
  interfaceType?: string;
  rows: ObjectView[];
  loading: boolean;
  error?: string;
  selectedRow: ObjectView | null;
  onSelectRow: (row: ObjectView) => void;
  onRefresh: () => void;
}

export function WorkshopObjectTableWidget({
  widget: w,
  title,
  ontology,
  session,
  locale,
  interfaceType,
  rows,
  loading,
  error,
  selectedRow,
  onSelectRow,
  onRefresh,
}: WorkshopObjectTableWidgetProps) {
  const { t } = useTranslation();
  const { toast } = useToast();
  const isEn = locale.startsWith("en");

  const it = interfaceType ? ontology.interfaceTypes?.[interfaceType] : undefined;
  const distinctTypes = useMemo(() => new Set(rows.map((r) => r.type).filter(Boolean)), [rows]);
  const isPolymorphic = Boolean(interfaceType) || distinctTypes.size > 1;
  const otName = isPolymorphic ? "" : w.objectType || rows[0]?.type || "";
  const ot = otName ? ontology.objectTypes[otName] : undefined;
  const cols =
    w.columns && w.columns.length > 0
      ? w.columns
      : it
        ? it.propertyOrder.slice(0, 6)
        : ot?.propertyOrder?.slice(0, 6) ?? [];

  const rowKey = (r: ObjectView) => (isPolymorphic ? `${r.type}:${r.pk}` : r.pk);

  const bulkActions = w.bulkActions ?? [];
  const enableMultiSelect = Boolean(w.multiSelect || bulkActions.length > 0);
  const inlineMap = useMemo(() => {
    const m = new Map<string, WorkshopInlineEditColumnSpec>();
    for (const ie of w.inlineEdit ?? []) {
      m.set(ie.property, ie);
    }
    return m;
  }, [w.inlineEdit]);

  // Multi-select state
  const [selectedPks, setSelectedPks] = useState<string[]>([]);
  const selectedSet = useMemo(() => new Set(selectedPks), [selectedPks]);
  const selectedRows = useMemo(() => rows.filter((r) => selectedSet.has(rowKey(r))), [rows, selectedSet, isPolymorphic]);

  // Bulk Action Modal state
  const [activeBulk, setActiveBulk] = useState<WorkshopBulkActionSpec | null>(null);
  const [bulkAtomic, setBulkAtomic] = useState(false);
  const [bulkParams, setBulkParams] = useState<Record<string, string>>({});
  const [bulkRunning, setBulkRunning] = useState(false);
  const [bulkResults, setBulkResults] = useState<ApplyBatchItemResult[] | null>(null);

  // Governed Inline Edit state
  const [editingCell, setEditingCell] = useState<{ pk: string; col: string } | null>(null);
  const [editDraft, setEditDraft] = useState<string>("");
  const [editBusy, setEditBusy] = useState(false);
  const submitEdit = useRepeatableApply();

  // Optional external writeback synchronization status column
  const hasDeclaredWritebackSinks = useMemo(() => {
    if (!otName) return false;
    return Object.values(ontology.writebackSinks ?? {}).some(
      (s) => s && s.enabled !== false && s.objectType === otName,
    );
  }, [ontology.writebackSinks, otName]);
  const [showWritebackCol, setShowWritebackCol] = useState<boolean>(
    () => w.config?.showWritebackStatus === true || (w.config?.showWritebackStatus !== false && hasDeclaredWritebackSinks),
  );
  const [wbStatusMap, setWbStatusMap] = useState<Record<string, ObjectWritebackStatus>>({});

  useEffect(() => {
    if (w.config?.showWritebackStatus === true) {
      setShowWritebackCol(true);
    } else if (w.config?.showWritebackStatus === false) {
      setShowWritebackCol(false);
    } else if (hasDeclaredWritebackSinks) {
      setShowWritebackCol(true);
    }
  }, [w.config?.showWritebackStatus, hasDeclaredWritebackSinks]);

  const rowPksKey = useMemo(() => rows.map((r) => r.pk).join("\u001f"), [rows]);
  useEffect(() => {
    if (!showWritebackCol || isPolymorphic || !otName || rows.length === 0) {
      setWbStatusMap({});
      return;
    }
    let active = true;
    const pks = rows.slice(0, 200).map((r) => r.pk);
    batchObjectWritebackStatus(session, otName, pks)
      .then((res) => {
        if (active) setWbStatusMap(res.results ?? {});
      })
      .catch(() => {
        if (active) setWbStatusMap({});
      });
    return () => {
      active = false;
    };
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [showWritebackCol, isPolymorphic, otName, rowPksKey, session.ontology, session.token, session.actor, session.scenarioId, session.branch]);

  const toggleRow = (pk: string) => {
    setSelectedPks((prev) => (prev.includes(pk) ? prev.filter((x) => x !== pk) : [...prev, pk]));
  };

  const toggleAll = () => {
    if (rows.length > 0 && rows.every((r) => selectedSet.has(rowKey(r)))) {
      setSelectedPks([]);
    } else {
      setSelectedPks(rows.map((r) => rowKey(r)));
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
    const bound = selectedRows.map((row) => bindRowToAction(ontology, at, activeBulk.objectParam, row, t));
    const rejected = bound.find((b) => b.rejected)?.rejected;
    if (rejected) {
      toast(rejected, { tone: "warning" });
      return;
    }
    setBulkRunning(true);
    try {
      const requests = bound.map(({ params }) => {
        const parameters: Record<string, unknown> = { ...params };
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
        if (it.error) {
          failed++;
        } else if (it.result?.status === "PENDING_APPROVAL") {
          pending++;
        } else {
          ok++;
        }
      }
      toast(t("workshopOps.bulkSummarySuccess", { ok, pending, failed }), {
        tone: failed > 0 ? "warning" : "success",
      });
      if (failed === 0) {
        setSelectedPks([]);
      }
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
    const bound = bindRowToAction(ontology, at, ie.objectParam, row, t);
    if (bound.rejected) {
      toast(bound.rejected, { tone: "warning" });
      return;
    }
    const valParamSpec = at.parameters?.[ie.valueParam];
    const parameters: Record<string, unknown> = { ...bound.params };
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
    <Card className="overflow-hidden h-full">
      <CardHeader
        title={
          <span className="flex items-center gap-1.5">
            <Table2 size={14} style={{ color: "var(--accent)" }} />
            {title}
          </span>
        }
        action={
          <div className="flex items-center gap-1.5">
            {!isPolymorphic && otName && (
              <Button
                size="xs"
                variant={showWritebackCol ? "primary" : "ghost"}
                onClick={() => setShowWritebackCol((v) => !v)}
                data-testid={`workshop-toggle-writeback-col-${w.id}`}
              >
                {t("writebackStatus.toggleColumnBtn")}
              </Button>
            )}
            {w.outputVariable && (
              <Badge tone="ai" mono>
                → {w.outputVariable}
              </Badge>
            )}
            <Badge mono>{rows.length}</Badge>
          </div>
        }
      />

      {/* Sticky Bulk Action Bar when rows are selected */}
      {enableMultiSelect && selectedRows.length > 0 && (
        <div
          className="px-3.5 py-2 border-b flex items-center justify-between gap-2 flex-wrap"
          style={{ background: "var(--accent-soft)", borderColor: "var(--border-subtle)" }}
          data-testid={`workshop-bulk-bar-${w.id}`}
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
                data-testid={`workshop-bulk-btn-${ba.id}`}
              >
                {localize(ba.i18n, ba.label, locale)}
              </Button>
            ))}
          </div>
        </div>
      )}

      {error ? (
        <CardBody>
          <Callout tone="danger">{error}</Callout>
        </CardBody>
      ) : loading ? (
        <CardBody className="py-10 text-center">
          <Spinner label={isEn ? "Querying object set..." : "正在查询对象集合..."} />
        </CardBody>
      ) : rows.length === 0 ? (
        <CardBody className="py-8">
          <EmptyState title={isEn ? "No matching objects" : "没有匹配条件的对象"} />
        </CardBody>
      ) : (
        <div className="overflow-x-auto max-h-[460px]">
          <table className="console-table compact">
            <thead>
              <tr>
                {enableMultiSelect && (
                  <th className="w-8">
                    <input
                      type="checkbox"
                      aria-label={isEn ? "Select all rows" : "全选当前页"}
                      checked={rows.length > 0 && rows.every((r) => selectedSet.has(rowKey(r)))}
                      onChange={toggleAll}
                      data-testid={`workshop-select-all-${w.id}`}
                    />
                  </th>
                )}
                {isPolymorphic && (
                  <th data-testid={`workshop-col-object-type-${w.id}`}>{t("polymorphic.objectTypeColumn")}</th>
                )}
                {isPolymorphic && <th>PK</th>}
                {cols.map((c) => {
                  const hasInline = inlineMap.has(c);
                  const colProp = ot?.properties?.[c] ?? it?.properties?.[c];
                  return (
                    <th key={c}>
                      <span className="inline-flex items-center gap-1">
                        {resolveLabel(colProp, locale, c)}
                        {hasInline && (
                          <span title={t("workshopOps.inlineEditHint")} style={{ color: "var(--accent)" }}>
                            <Edit3 size={10} />
                          </span>
                        )}
                      </span>
                    </th>
                  );
                })}
                {showWritebackCol && !isPolymorphic && (
                  <th data-testid={`workshop-col-writeback-${w.id}`}>{t("writebackStatus.columnTitle")}</th>
                )}
              </tr>
            </thead>
            <tbody>
              {rows.map((row) => {
                const rk = rowKey(row);
                const rowOT = ontology.objectTypes[row.type];
                const isSelected = selectedRow?.pk === row.pk && selectedRow?.type === row.type;
                const isChecked = selectedSet.has(rk);
                return (
                  <tr
                    key={row.rid || rk}
                    className="cursor-pointer transition-colors"
                    style={isSelected || isChecked ? { background: "var(--accent-soft)" } : undefined}
                    data-testid={`workshop-row-${row.pk}`}
                    onClick={() => onSelectRow(row)}
                  >
                    {enableMultiSelect && (
                      <td onClick={(e) => e.stopPropagation()}>
                        <input
                          type="checkbox"
                          aria-label={row.pk}
                          checked={isChecked}
                          onChange={() => toggleRow(rk)}
                          data-testid={`workshop-check-${row.pk}`}
                        />
                      </td>
                    )}
                    {isPolymorphic && (
                      <td>
                        <Badge tone="blue" data-testid={`workshop-row-type-${row.type}-${row.pk}`}>
                          {resolveLabel(rowOT, locale, row.type)}
                        </Badge>
                      </td>
                    )}
                    {isPolymorphic && (
                      <td className="font-mono-num text-[12px]" style={{ color: "var(--text-secondary)" }}>
                        {row.pk}
                      </td>
                    )}
                    {cols.map((c) => {
                      const prop = rowOT?.properties?.[c] ?? ot?.properties?.[c] ?? it?.properties?.[c];
                      const val = c === rowOT?.primaryKey ? row.pk : row.properties?.[c];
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
                          data-testid={ie ? `workshop-inline-cell-${row.pk}-${c}` : undefined}
                        >
                          {isR ? (
                            <Badge tone="amber">
                              <Lock size={9} />
                            </Badge>
                          ) : row.__computeErrors?.[c] ? (
                            <ComputeErrorBadge property={c} code={row.__computeErrors[c]} compact />
                          ) : isEditing && ie ? (
                            <div className="flex items-center gap-1" onClick={(e) => e.stopPropagation()}>
                              {inlineEnumOpts && inlineEnumOpts.length > 0 ? (
                                <Select
                                  value={editDraft}
                                  onChange={(e) => setEditDraft(e.target.value)}
                                  className="h-7 text-[11.5px] min-w-[110px]"
                                  data-testid={`workshop-inline-input-${row.pk}-${c}`}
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
                                  data-testid={`workshop-inline-input-${row.pk}-${c}`}
                                />
                              )}
                              <Button
                                size="xs"
                                variant="primary"
                                icon={<Check size={11} />}
                                loading={editBusy}
                                onClick={() => void commitInlineEdit(row, ie)}
                                data-testid={`workshop-inline-save-${row.pk}-${c}`}
                              />
                              <Button
                                size="xs"
                                variant="ghost"
                                icon={<X size={11} />}
                                onClick={() => setEditingCell(null)}
                              />
                            </div>
                          ) : prop?.type?.base === "mediaReference" && isMediaReferenceValue(val) ? (
                            <MediaReferenceBadge
                              session={session}
                              objectType={row.type}
                              pk={row.pk}
                              property={c}
                              value={val}
                              compact
                            />
                          ) : prop?.renderHints ? (
                            <span className="inline-flex items-center gap-1">
                              <FormattedPropertyValue
                                value={val}
                                property={prop}
                                ontology={ontology}
                                locale={locale}
                              />
                              {ie && <Edit3 size={10} className="opacity-45" />}
                            </span>
                          ) : enumRes?.isLocalized ? (
                            <span className="inline-flex items-center gap-1">
                              <Badge tone={defaultStatusTone(enumRes.raw)}>{enumRes.label}</Badge>
                              {ie && <Edit3 size={10} className="opacity-45" />}
                            </span>
                          ) : (
                            <span className="inline-flex items-center gap-1">
                              <span>{plainFormat(val)}</span>
                              {ie && <Edit3 size={10} className="opacity-45" />}
                            </span>
                          )}
                        </td>
                      );
                    })}
                    {showWritebackCol && !isPolymorphic && (
                      <td data-testid={`workshop-writeback-cell-${row.pk}`}>
                        <WritebackStatusBadge status={wbStatusMap[row.pk]} compact />
                      </td>
                    )}
                  </tr>
                );
              })}
            </tbody>
          </table>
        </div>
      )}

      {/* Governed Bulk Action Modal */}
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
              <input
                type="checkbox"
                checked={bulkAtomic}
                onChange={(e) => setBulkAtomic(e.target.checked)}
              />
              <span>{t("workshopOps.bulkAtomicLabel")}</span>
            </label>

            {bulkResults && (
              <div className="max-h-40 overflow-y-auto rounded border p-2 text-[11.5px] flex flex-col gap-1" style={{ borderColor: "var(--border-subtle)" }}>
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
                data-testid="workshop-bulk-submit-btn"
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
