import {
  Activity,
  CheckCircle2,
  Filter,
  GitBranch,
  History,
  Layers,
  Lock,
  Play,
  RefreshCw,
  RotateCcw,
  Sparkles,
  Table2,
} from "lucide-react";
import { type ComponentType, useCallback, useEffect, useMemo, useState } from "react";
import {
  aggregateObjects,
  applyAction,
  getLinkedObjects,
  listScenarios,
  searchObjects,
  validateAction,
  type SessionConfig,
} from "../api";
import { GeoMapCanvas, type GeoMapMarker } from "../components/GeoMapCanvas";
import { TimeSeriesInlineChart } from "../components/TimeSeriesInlineChart";
import {
  WorkshopDocumentPreviewWidget,
  WorkshopEditableGridWidget,
  WorkshopGanttWidget,
  WorkshopKanbanWidget,
} from "./AdvancedWorkshopWidgets";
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
  Select,
  Spinner,
  useToast,
  type BadgeTone,
} from "../design-system";
import { getCurrentLocale } from "../i18n";
import { resolveEnumLabel, resolveLabel, resolveSensitivityLabel } from "../i18n/ontology";
import type {
  ActionParam,
  CompiledOntology,
  I18nMap,
  ObjectView,
  ObjectViewSpec,
  ScenarioMeta,
  WorkshopAppSpec,
  WorkshopWidgetSpec,
} from "../types";

// ============================================================================
// 1. Custom React Widget Extension Registry
// ============================================================================

export interface ObjectSetState {
  objectType: string;
  filters: Record<string, string>;
  searchText: string;
  rows: ObjectView[];
  loading: boolean;
  error?: string;
}

interface MetricState {
  value: number | null;
  truncated?: boolean;
  error?: string;
}

/** The server-side condition for the filters a user set on an object set. */
function objectSetWhere(
  ontology: CompiledOntology,
  objectType: string,
  filters: Record<string, string>,
): Record<string, unknown> | undefined {
  const properties = ontology.objectTypes[objectType]?.properties ?? {};
  const clauses: Record<string, unknown>[] = [];
  for (const [field, value] of Object.entries(filters)) {
    if (!value.trim()) continue;
    const prop = properties[field];
    const hasEnum = Boolean(
      prop?.constraints?.enum?.length ||
        (prop?.valueType && ontology.valueTypes?.[prop.valueType]?.constraints?.enum?.length),
    );
    clauses.push(hasEnum ? { eq: { field, value } } : { contains: { field, value } });
  }
  return clauses.length > 1 ? { and: clauses } : clauses[0];
}

export interface CustomWidgetProps {
  ontology: CompiledOntology;
  session: SessionConfig;
  widget: WorkshopWidgetSpec;
  variables: Record<string, unknown>;
  objectSets: Record<string, ObjectSetState>;
  setVariable: (name: string, value: unknown) => void;
  refreshAll: () => void;
}

export type CustomWidgetComponent = ComponentType<CustomWidgetProps>;

const customWidgetRegistry = new Map<string, CustomWidgetComponent>();

export function registerCustomWidget(name: string, component: CustomWidgetComponent): void {
  customWidgetRegistry.set(name, component);
}

export function getCustomWidget(name: string): CustomWidgetComponent | undefined {
  return customWidgetRegistry.get(name);
}

export function listCustomWidgets(): string[] {
  return Array.from(customWidgetRegistry.keys()).sort();
}

// ============================================================================
// Shared formatting helpers
// ============================================================================

function localizeText(i18n: I18nMap | undefined, fallback: string, locale: string): string {
  const entry = i18n?.[locale] ?? i18n?.[locale.startsWith("en") ? "en-US" : "zh-CN"];
  return entry?.displayName || fallback;
}

function statusTone(raw: string): BadgeTone {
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
  if (s === "HIGH" || s === "CONSTRAINED" || s === "OPEN" || s === "PENDING" || s === "WARNING") {
    return "amber";
  }
  if (s === "EXPEDITED" || s === "REROUTED" || s === "IN_PROGRESS" || s === "MITIGATING") {
    return "blue";
  }
  if (s === "ACTIVE" || s === "OPERATIONAL" || s === "ON_TRACK" || s === "FULFILLED" || s === "RESOLVED" || s === "CLOSED") {
    return "green";
  }
  return "neutral";
}

function formatVal(v: unknown, format?: string, unit?: string): string {
  if (v === null || v === undefined || v === "") return "—";
  if (typeof v === "object") {
    const o = v as Record<string, unknown>;
    if (typeof o.seriesId === "string") return o.seriesId;
    if (typeof o.lat === "number" && typeof o.lon === "number") return `${o.lat.toFixed(3)}, ${o.lon.toFixed(3)}`;
    return JSON.stringify(v);
  }
  if (format === "currency" && typeof v === "number") {
    return `$${v.toLocaleString(undefined, { maximumFractionDigits: 2 })}`;
  }
  if (format === "number" && typeof v === "number") {
    return `${v.toLocaleString(undefined, { maximumFractionDigits: 2 })}${unit ? ` ${unit}` : ""}`;
  }
  if (format === "datetime") {
    const d = new Date(String(v));
    if (!Number.isNaN(d.getTime())) return d.toLocaleString();
  }
  return unit ? `${String(v)} ${unit}` : String(v);
}

function evalSimpleVisibleWhen(expr: string | undefined, values: Record<string, string>): boolean {
  if (!expr || !expr.trim()) return true;
  // Support common expressions like "riskScore <= 10", "status == 'CRITICAL'", "flag == true".
  const m = expr.trim().match(/^([a-zA-Z_][a-zA-Z0-9_]*)\s*(<=|>=|==|!=|<|>)\s*(.+)$/);
  if (!m) return true;
  const [, field, op, rawRhs] = m;
  const lhsRaw = values[field] ?? "";
  const rhsClean = rawRhs.trim().replace(/^['"]|['"]$/g, "");
  const lhsNum = Number(lhsRaw);
  const rhsNum = Number(rhsClean);
  const bothNum = lhsRaw !== "" && !Number.isNaN(lhsNum) && !Number.isNaN(rhsNum);
  switch (op) {
    case "<=":
      return bothNum ? lhsNum <= rhsNum : lhsRaw <= rhsClean;
    case ">=":
      return bothNum ? lhsNum >= rhsNum : lhsRaw >= rhsClean;
    case "<":
      return bothNum ? lhsNum < rhsNum : lhsRaw < rhsClean;
    case ">":
      return bothNum ? lhsNum > rhsNum : lhsRaw > rhsClean;
    case "==":
      return bothNum ? lhsNum === rhsNum : lhsRaw === rhsClean;
    case "!=":
      return bothNum ? lhsNum !== rhsNum : lhsRaw !== rhsClean;
    default:
      return true;
  }
}

function coerceActionParam(raw: string, param: ActionParam): unknown {
  if (raw === "") return undefined;
  const base = param.type.base;
  if (base === "integer" || base === "long") {
    const n = parseInt(raw, 10);
    return Number.isNaN(n) ? raw : n;
  }
  if (base === "double" || base === "decimal") {
    const n = parseFloat(raw);
    return Number.isNaN(n) ? raw : n;
  }
  if (base === "boolean") return raw === "true";
  return raw;
}

// ============================================================================
// 2. ObjectViewRenderer — Declarative 360° Object View Engine
// ============================================================================

export interface ObjectViewRendererProps {
  ontology: CompiledOntology;
  session: SessionConfig;
  viewSpec: ObjectViewSpec;
  object: ObjectView;
  onTriggerAction?: (actionApiName: string, obj: ObjectView) => void;
  onSelectLinked?: (obj: ObjectView) => void;
  compact?: boolean;
}

export function ObjectViewRenderer({
  ontology,
  session,
  viewSpec,
  object,
  onTriggerAction,
  onSelectLinked,
  compact = false,
}: ObjectViewRendererProps) {
  const locale = getCurrentLocale();
  const isEn = locale === "en-US";
  const ot = ontology.objectTypes[viewSpec.objectType] ?? ontology.objectTypes[object.type];
  const redactedSet = useMemo(() => new Set(object.__redacted ?? []), [object.__redacted]);

  const [linkedRows, setLinkedRows] = useState<Record<string, ObjectView[]>>({});
  const [linksLoading, setLinksLoading] = useState(false);
  const [actionLogs, setActionLogs] = useState<ObjectView[]>([]);

  const loadLinked = useCallback(async () => {
    const tables = viewSpec.linkedTables ?? [];
    if (tables.length === 0 && !viewSpec.includeActionLogs) {
      setLinkedRows({});
      setActionLogs([]);
      return;
    }
    setLinksLoading(true);
    try {
      const next: Record<string, ObjectView[]> = {};
      await Promise.all(
        tables.map(async (lt) => {
          try {
            const page = await getLinkedObjects(session, object.type, object.pk, lt.link);
            next[lt.link] = page.data ?? [];
          } catch {
            next[lt.link] = [];
          }
        }),
      );
      setLinkedRows(next);

      if (viewSpec.includeActionLogs) {
        // Discover virtual ActionLog link(s) targeting this ObjectType, if compiled.
        const logLinks = Object.values(ontology.linkTypes ?? {}).filter(
          (l) => l.virtual?.kind === "action_log" && (l.from.objectType === object.type || l.to.objectType === object.type),
        );
        const collected: ObjectView[] = [];
        for (const ll of logLinks.slice(0, 3)) {
          const nav = ll.from.objectType === object.type ? ll.from.apiName : ll.to.apiName;
          try {
            const p = await getLinkedObjects(session, object.type, object.pk, nav);
            collected.push(...(p.data ?? []));
          } catch {
            // ignore missing logs
          }
        }
        setActionLogs(collected.slice(0, 12));
      }
    } finally {
      setLinksLoading(false);
    }
  }, [ontology.linkTypes, object.pk, object.type, session, viewSpec.includeActionLogs, viewSpec.linkedTables]);

  useEffect(() => {
    void loadLinked();
  }, [loadLinked]);

  const titleProp = ot?.titleProperty;
  const headline = (titleProp && object.properties?.[titleProp] ? String(object.properties[titleProp]) : object.pk) || object.pk;

  return (
    <div className="flex flex-col gap-3.5" data-testid={`object-view-${viewSpec.apiName}`}>
      {/* Declarative View Header + Bound Action Buttons */}
      <div
        className="rounded-xl border p-3.5 flex flex-col gap-3"
        style={{ background: "var(--bg-surface-muted)", borderColor: "var(--border-subtle)" }}
      >
        <div className="flex flex-wrap items-start justify-between gap-2">
          <div className="min-w-0">
            <div className="flex items-center gap-2 flex-wrap">
              <Badge tone="blue">{resolveLabel(ot, locale, object.type)}</Badge>
              <span className="font-mono-num text-[11px]" style={{ color: "var(--text-muted)" }}>
                {object.pk}
              </span>
              <Badge tone="ai" className="text-[10px]">
                <Layers size={10} /> {localizeText(viewSpec.i18n, viewSpec.displayName || viewSpec.apiName, locale)}
              </Badge>
            </div>
            <h3 className="text-[16px] font-semibold mt-1 truncate" style={{ color: "var(--text-primary)" }}>
              {headline}
            </h3>
          </div>
          {(viewSpec.actions ?? []).length > 0 && onTriggerAction && (
            <div className="flex flex-wrap items-center gap-1.5">
              {(viewSpec.actions ?? []).map((actName) => {
                const act = ontology.actionTypes?.[actName];
                return (
                  <Button
                    key={actName}
                    size="xs"
                    variant="primary"
                    icon={<Play size={11} />}
                    onClick={() => onTriggerAction(actName, object)}
                  >
                    {resolveLabel(act, locale, actName)}
                  </Button>
                );
              })}
            </div>
          )}
        </div>

        {/* Header KPIs */}
        {(viewSpec.headerKpis ?? []).length > 0 && (
          <div className={`grid gap-2 ${compact ? "grid-cols-2" : "grid-cols-2 sm:grid-cols-4"}`}>
            {(viewSpec.headerKpis ?? []).map((kpi) => {
              const prop = ot?.properties?.[kpi.property];
              const isRedacted = redactedSet.has(kpi.property);
              const val = kpi.property === ot?.primaryKey ? object.pk : object.properties?.[kpi.property];
              const enumRes =
                !isRedacted && val !== null && val !== undefined && typeof val !== "object"
                  ? resolveEnumLabel(val, prop, ontology, locale)
                  : null;
              return (
                <div
                  key={kpi.property}
                  className="rounded-lg border px-2.5 py-2"
                  style={{ background: "var(--bg-surface)", borderColor: "var(--border-subtle)" }}
                >
                  <div className="text-[11px] truncate" style={{ color: "var(--text-muted)" }}>
                    {localizeText(kpi.i18n, kpi.label, locale)}
                  </div>
                  <div className="mt-1 font-semibold text-[13.5px] font-mono-num flex items-center gap-1">
                    {isRedacted ? (
                      <Badge tone="amber">
                        <Lock size={10} /> {isEn ? "Redacted" : "已脱敏"}
                      </Badge>
                    ) : kpi.format === "badge" || enumRes?.isLocalized ? (
                      <Badge tone={statusTone(String(val ?? ""))}>{enumRes?.isLocalized ? enumRes.label : String(val ?? "—")}</Badge>
                    ) : (
                      <span>{formatVal(val, kpi.format, kpi.unit)}</span>
                    )}
                  </div>
                </div>
              );
            })}
          </div>
        )}
      </div>

      {/* Property Groups */}
      {(viewSpec.propertyGroups ?? []).map((grp, idx) => (
        <Card key={`${grp.title}-${idx}`}>
          <CardHeader title={localizeText(grp.i18n, grp.title, locale)} />
          <CardBody>
            <div className={`grid gap-x-4 gap-y-2.5 ${grp.columns === 1 || compact ? "grid-cols-1 sm:grid-cols-2" : "grid-cols-1 sm:grid-cols-2"}`}>
              {grp.properties.map((propName) => {
                const prop = ot?.properties?.[propName];
                const isRedacted = redactedSet.has(propName);
                const val = propName === ot?.primaryKey ? object.pk : object.properties?.[propName];
                const enumRes =
                  !isRedacted && val !== null && val !== undefined && typeof val !== "object"
                    ? resolveEnumLabel(val, prop, ontology, locale)
                    : null;
                return (
                  <div
                    key={propName}
                    className="flex flex-col gap-0.5 border-b pb-2"
                    style={{ borderColor: "var(--border-subtle)" }}
                  >
                    <div className="flex items-center justify-between gap-1 text-[11px]" style={{ color: "var(--text-muted)" }}>
                      <span>{resolveLabel(prop, locale, propName)}</span>
                      <span className="font-mono-num text-[10px] opacity-75">{propName}</span>
                    </div>
                    <div className="text-[12.5px] font-medium flex items-center gap-1.5 flex-wrap">
                      {isRedacted ? (
                        <Badge tone="amber">
                          <Lock size={10} /> {resolveSensitivityLabel(prop?.sensitivity, locale)}
                        </Badge>
                      ) : enumRes?.isLocalized ? (
                        <Badge tone={statusTone(enumRes.raw)}>{enumRes.label}</Badge>
                      ) : (
                        <span className="font-mono-num break-all">{formatVal(val)}</span>
                      )}
                    </div>
                  </div>
                );
              })}
            </div>
          </CardBody>
        </Card>
      ))}

      {/* Federated TimeSeries Slots */}
      {(viewSpec.timeseriesCharts ?? []).map((slot) => {
        const prop = ot?.properties?.[slot.property];
        const isRedacted = redactedSet.has(slot.property);
        return (
          <Card key={slot.property}>
            <CardHeader
              title={localizeText(slot.i18n, slot.title || resolveLabel(prop, locale, slot.property), locale)}
              action={<Badge tone="blue" mono>{slot.property}</Badge>}
            />
            <CardBody>
              {isRedacted ? (
                <Callout tone="warning">
                  {isEn ? "Timeseries property is redacted by marking policy." : "该时序属性已被安全密级策略脱敏保护。"}
                </Callout>
              ) : (
                <TimeSeriesInlineChart
                  session={session}
                  objectType={object.type}
                  pk={object.pk}
                  property={slot.property}
                  defaultUnit={prop?.timeseries?.defaultUnit}
                  defaultInterval={slot.defaultInterval || prop?.timeseries?.defaultInterval}
                />
              )}
            </CardBody>
          </Card>
        );
      })}

      {/* Linked Object Tables (with optional LinkType Edge Properties) */}
      {(viewSpec.linkedTables ?? []).map((lt) => {
        const rows = linkedRows[lt.link] ?? [];
        const linkMeta = Object.values(ontology.linkTypes ?? {}).find(
          (l) =>
            (l.from.objectType === object.type && l.from.apiName === lt.link) ||
            (l.to.objectType === object.type && l.to.apiName === lt.link),
        );
        const targetOTName =
          linkMeta?.from.objectType === object.type ? linkMeta?.to.objectType : linkMeta?.from.objectType;
        const targetOT = targetOTName ? ontology.objectTypes[targetOTName] : undefined;
        const cols = lt.columns && lt.columns.length > 0 ? lt.columns : targetOT?.propertyOrder?.slice(0, 4) ?? [];
        const edgePropKeys = lt.showEdgeProperties ? linkMeta?.propertyOrder ?? Object.keys(linkMeta?.properties ?? {}) : [];

        return (
          <Card key={lt.link} className="overflow-hidden">
            <CardHeader
              title={localizeText(lt.i18n, lt.title || lt.link, locale)}
              action={
                <div className="flex items-center gap-1.5">
                  {lt.showEdgeProperties && edgePropKeys.length > 0 && (
                    <Badge tone="ai">{isEn ? "Edge Props" : "含边属性"}</Badge>
                  )}
                  <Badge mono>{rows.length}</Badge>
                </div>
              }
            />
            {linksLoading ? (
              <CardBody className="py-5 text-center">
                <Spinner label={isEn ? "Loading linked records..." : "加载关联对象..."} />
              </CardBody>
            ) : rows.length === 0 ? (
              <CardBody className="py-4 text-[12px]" style={{ color: "var(--text-muted)" }}>
                {isEn ? "No linked records." : "暂无关联对象记录。"}
              </CardBody>
            ) : (
              <div className="overflow-x-auto">
                <table className="console-table compact">
                  <thead>
                    <tr>
                      {cols.map((c) => (
                        <th key={c}>{resolveLabel(targetOT?.properties?.[c], locale, c)}</th>
                      ))}
                      {edgePropKeys.map((ep) => (
                        <th key={`edge-${ep}`}>
                          <span className="text-[11px]" style={{ color: "var(--accent)" }}>
                            {resolveLabel(linkMeta?.properties?.[ep], locale, ep)}
                          </span>
                        </th>
                      ))}
                    </tr>
                  </thead>
                  <tbody>
                    {rows.map((r) => (
                      <tr
                        key={r.rid || r.pk}
                        className={onSelectLinked ? "cursor-pointer" : ""}
                        onClick={() => onSelectLinked?.(r)}
                      >
                        {cols.map((c) => {
                          const val = c === targetOT?.primaryKey ? r.pk : r.properties?.[c];
                          const isR = (r.__redacted ?? []).includes(c);
                          return (
                            <td key={c} className="font-mono-num text-[12px]">
                              {isR ? (
                                <Badge tone="amber"><Lock size={9} /></Badge>
                              ) : (
                                formatVal(val)
                              )}
                            </td>
                          );
                        })}
                        {edgePropKeys.map((ep) => {
                          const isER = (r.__linkRedacted ?? []).includes(ep);
                          const eVal = r.linkProperties?.[ep];
                          return (
                            <td key={`edge-${ep}`} className="font-mono-num text-[12px]">
                              {isER ? (
                                <Badge tone="amber">
                                  <Lock size={9} /> {isEn ? "Redacted" : "脱敏"}
                                </Badge>
                              ) : (
                                <Badge tone="neutral" mono>{formatVal(eVal)}</Badge>
                              )}
                            </td>
                          );
                        })}
                      </tr>
                    ))}
                  </tbody>
                </table>
              </div>
            )}
          </Card>
        );
      })}

      {/* ActionLog Audit Timeline */}
      {viewSpec.includeActionLogs && (
        <Card>
          <CardHeader
            title={
              <span className="flex items-center gap-1.5">
                <History size={13} />
                {isEn ? "Action Audit Timeline" : "动作审计日志时间线"}
              </span>
            }
            action={<Badge mono>{actionLogs.length}</Badge>}
          />
          <CardBody className="py-2.5">
            {actionLogs.length === 0 ? (
              <div className="text-[12px]" style={{ color: "var(--text-muted)" }}>
                {isEn ? "No action audit logs recorded for this object yet." : "该对象暂无已记录的动作回写审计日志。"}
              </div>
            ) : (
              <div className="flex flex-col gap-2">
                {actionLogs.map((log) => (
                  <div
                    key={log.rid || log.pk}
                    className="flex flex-wrap items-center justify-between gap-2 rounded-lg border px-2.5 py-1.5 text-[11.5px]"
                    style={{ borderColor: "var(--border-subtle)" }}
                  >
                    <div className="flex items-center gap-2">
                      <Badge tone="blue" mono>{String(log.properties?.actionType ?? log.type)}</Badge>
                      <span className="font-mono-num">{String(log.properties?.actor ?? "—")}</span>
                    </div>
                    <span className="font-mono-num" style={{ color: "var(--text-muted)" }}>
                      {formatVal(log.properties?.executedAt ?? log.properties?.createdAt, "datetime")}
                    </span>
                  </div>
                ))}
              </div>
            )}
          </CardBody>
        </Card>
      )}
    </div>
  );
}

// ============================================================================
// 3. WorkshopAppRenderer — Reactive Low-Code Workbench Engine
// ============================================================================

export interface WorkshopAppRendererProps {
  ontology: CompiledOntology;
  session: SessionConfig;
  appSpec: WorkshopAppSpec;
  onSessionChange?: (patch: Partial<SessionConfig>) => void;
}

export function WorkshopAppRenderer({
  ontology,
  session,
  appSpec,
  onSessionChange,
}: WorkshopAppRendererProps) {
  const locale = getCurrentLocale();
  const isEn = locale === "en-US";
  const { toast } = useToast();

  // Reactive variable store: selectedObject & scalar variables live in `variables`;
  // objectSet variables live in `objectSets`.
  const [variables, setVariables] = useState<Record<string, unknown>>({});
  const [objectSets, setObjectSets] = useState<Record<string, ObjectSetState>>({});
  const [metrics, setMetrics] = useState<Record<string, MetricState>>({});
  const [refreshTick, setRefreshTick] = useState(0);
  const [localScenarioId, setLocalScenarioId] = useState<string>(session.scenarioId || "");
  const [scenarios, setScenarios] = useState<ScenarioMeta[]>([]);

  const effectiveSession = useMemo<SessionConfig>(
    () => ({ ...session, scenarioId: localScenarioId }),
    [session, localScenarioId],
  );

  // Sync local scenario when parent session changes.
  useEffect(() => {
    setLocalScenarioId(session.scenarioId || "");
  }, [session.scenarioId]);

  // Initialize variable slots whenever appSpec or ontology changes.
  useEffect(() => {
    const initVars: Record<string, unknown> = {};
    const initSets: Record<string, ObjectSetState> = {};
    for (const v of appSpec.variables ?? []) {
      if (v.kind === "objectSet" && v.objectType) {
        initSets[v.name] = {
          objectType: v.objectType,
          filters: {},
          searchText: "",
          rows: [],
          loading: true,
        };
      } else if (v.kind === "scalar") {
        initVars[v.name] = v.defaultValue ?? "";
      } else {
        initVars[v.name] = null;
      }
    }
    setVariables(initVars);
    setObjectSets(initSets);
  }, [appSpec, ontology.apiName]);

  // Load scenarios when app includes a scenario_bar widget.
  useEffect(() => {
    const hasScenarioBar = (appSpec.widgets ?? []).some((w) => w.kind === "scenario_bar");
    if (!hasScenarioBar) return;
    listScenarios(session)
      .then((list) => setScenarios(list))
      .catch(() => setScenarios([]));
  }, [appSpec.widgets, session]);

  const setVariable = useCallback((name: string, value: unknown) => {
    setVariables((prev) => ({ ...prev, [name]: value }));
  }, []);

  const refreshAll = useCallback(() => {
    setRefreshTick((t) => t + 1);
  }, []);

  // Fetch every declared objectSet variable whenever its filters, scenario, or refreshTick change.
  const objectSetFilterSignature = useMemo(() => {
    return Object.entries(objectSets)
      .map(([k, s]) => `${k}:${s.objectType}:${JSON.stringify(s.filters)}:${s.searchText}`)
      .join("|");
  }, [objectSets]);

  useEffect(() => {
    let cancelled = false;
    const entries = Object.entries(objectSets);
    if (entries.length === 0) return;

    for (const [varName, st] of entries) {
      if (!ontology.objectTypes[st.objectType]) continue;
      const where = objectSetWhere(ontology, st.objectType, st.filters);

      // A metric covers the whole object set, so the server computes it; the rows below are only its first page.
      for (const w of appSpec.widgets) {
        if (w.kind !== "metric_card" || w.inputVariable !== varName) continue;
        const op = w.metric?.op || "count";
        const field = w.metric?.field;
        const show = (state: MetricState) => {
          if (!cancelled) setMetrics((prev) => ({ ...prev, [w.id]: state }));
        };
        if (op !== "count" && !field) {
          show({ value: null, error: isEn ? `Metric ${op} needs a field` : `指标 ${op} 缺少字段` });
          continue;
        }
        show({ value: null });
        aggregateObjects(effectiveSession, st.objectType, {
          where,
          metrics: [{ name: "value", op, ...(op === "count" ? {} : { field }) }],
        })
          .then((res) => {
            const value = res.groups?.[0]?.metrics?.value;
            show({ value: value == null ? (op === "count" ? 0 : null) : Number(value), truncated: res.truncated });
          })
          .catch((err) => show({ value: null, error: (err as Error).message }));
      }

      searchObjects(effectiveSession, st.objectType, { where, pageSize: 50 }, true)
        .then((page) => {
          if (cancelled) return;
          const rows = page.data ?? [];
          setObjectSets((prev) => {
            const cur = prev[varName];
            if (!cur) return prev;
            return {
              ...prev,
              [varName]: { ...cur, rows, loading: false, error: undefined },
            };
          });
          // Auto-select first row for any selectedObject variable bound to an interactive set widget reading this objectSet.
          for (const w of appSpec.widgets) {
            if (
              (w.kind === "object_table" ||
                w.kind === "kanban_board" ||
                w.kind === "gantt_timeline" ||
                w.kind === "editable_grid") &&
              w.inputVariable === varName &&
              w.outputVariable
            ) {
              setVariables((prev) => {
                const existing = prev[w.outputVariable!] as ObjectView | null | undefined;
                if (existing) {
                  const updated = rows.find((r) => r.pk === existing.pk);
                  if (updated) return { ...prev, [w.outputVariable!]: updated };
                }
                return rows.length > 0 ? { ...prev, [w.outputVariable!]: rows[0] } : prev;
              });
            }
          }
        })
        .catch((err) => {
          if (cancelled) return;
          setObjectSets((prev) => {
            const cur = prev[varName];
            if (!cur) return prev;
            return { ...prev, [varName]: { ...cur, loading: false, error: (err as Error).message } };
          });
        });
    }
    return () => {
      cancelled = true;
    };
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [objectSetFilterSignature, effectiveSession.scenarioId, effectiveSession.ontology, refreshTick]);

  const updateFilter = useCallback((varName: string, field: string, value: string) => {
    setObjectSets((prev) => {
      const cur = prev[varName];
      if (!cur) return prev;
      return {
        ...prev,
        [varName]: { ...cur, loading: true, filters: { ...cur.filters, [field]: value } },
      };
    });
  }, []);

  const resetFilters = useCallback((varName: string) => {
    setObjectSets((prev) => {
      const cur = prev[varName];
      if (!cur) return prev;
      return {
        ...prev,
        [varName]: { ...cur, loading: true, filters: {}, searchText: "" },
      };
    });
  }, []);

  const colSpanClass = (span?: number) => {
    switch (span) {
      case 3:
        return "col-span-12 sm:col-span-6 lg:col-span-3";
      case 4:
        return "col-span-12 md:col-span-4";
      case 5:
        return "col-span-12 lg:col-span-5";
      case 6:
        return "col-span-12 lg:col-span-6";
      case 7:
        return "col-span-12 lg:col-span-7";
      case 8:
        return "col-span-12 lg:col-span-8";
      default:
        return "col-span-12";
    }
  };

  return (
    <div className="grid grid-cols-12 gap-4" data-testid={`workshop-app-${appSpec.apiName}`}>
      {(appSpec.widgets ?? []).map((w) => {
        const title = localizeText(w.i18n, w.title || w.id, locale);
        const spanCls = colSpanClass(w.colSpan);

        if (w.kind === "scenario_bar") {
          return (
            <div key={w.id} className={spanCls}>
              <Card>
                <CardBody className="py-2.5 flex flex-wrap items-center justify-between gap-2">
                  <div className="flex items-center gap-2 text-[12.5px] font-medium">
                    <GitBranch size={14} style={{ color: "var(--accent)" }} />
                    <span>{title}</span>
                    {localScenarioId ? (
                      <Badge tone="amber" mono>Sandbox: {localScenarioId}</Badge>
                    ) : (
                      <Badge tone="green">Production · Live</Badge>
                    )}
                  </div>
                  <div className="flex items-center gap-2">
                    <Select
                      value={localScenarioId}
                      onChange={(e) => {
                        const next = e.target.value;
                        setLocalScenarioId(next);
                        onSessionChange?.({ scenarioId: next });
                      }}
                      className="h-8 text-[12px] min-w-[200px]"
                    >
                      <option value="">{isEn ? "Production Trunk (Live)" : "生产主干 (Live)"}</option>
                      {scenarios.map((sc) => (
                        <option key={sc.scenarioId} value={sc.scenarioId}>
                          {sc.name} ({sc.status})
                        </option>
                      ))}
                    </Select>
                    <Button size="xs" icon={<RefreshCw size={12} />} onClick={refreshAll}>
                      {isEn ? "Refresh" : "刷新数据"}
                    </Button>
                  </div>
                </CardBody>
              </Card>
            </div>
          );
        }

        if (w.kind === "filter_bar") {
          const targetVar = w.outputVariable || w.inputVariable || "";
          const setState = objectSets[targetVar];
          const ot = setState ? ontology.objectTypes[setState.objectType] : undefined;
          return (
            <div key={w.id} className={spanCls}>
              <Card>
                <CardBody className="py-2.5 flex flex-wrap items-end gap-3">
                  <div className="flex items-center gap-1.5 text-[12px] font-semibold self-center mr-1" style={{ color: "var(--text-secondary)" }}>
                    <Filter size={13} style={{ color: "var(--accent)" }} />
                    <span>{title}</span>
                  </div>
                  {(w.filterFields ?? []).map((ff) => {
                    const prop = ot?.properties?.[ff];
                    const enumOpts =
                      prop?.constraints?.enum ??
                      (prop?.valueType ? ontology.valueTypes?.[prop.valueType]?.constraints?.enum : undefined);
                    const curVal = setState?.filters?.[ff] ?? "";
                    return (
                      <div key={ff} className="min-w-[160px] flex-1 max-w-[240px]">
                        <div className="text-[10.5px] mb-1 font-medium" style={{ color: "var(--text-muted)" }}>
                          {resolveLabel(prop, locale, ff)}
                        </div>
                        {enumOpts && enumOpts.length > 0 ? (
                          <Select
                            value={curVal}
                            onChange={(e) => updateFilter(targetVar, ff, e.target.value)}
                            className="h-8 text-[12px]"
                            data-testid={`filter-${w.id}-${ff}`}
                          >
                            <option value="">{isEn ? "All" : "全部"}</option>
                            {enumOpts.map((ev) => {
                              const lbl = resolveEnumLabel(ev, prop, ontology, locale);
                              return (
                                <option key={ev} value={ev}>
                                  {lbl.label} ({ev})
                                </option>
                              );
                            })}
                          </Select>
                        ) : (
                          <Input
                            value={curVal}
                            onChange={(e) => updateFilter(targetVar, ff, e.target.value)}
                            placeholder={isEn ? `Filter ${ff}...` : `搜索 ${resolveLabel(prop, locale, ff)}...`}
                            className="h-8 text-[12px]"
                            data-testid={`filter-${w.id}-${ff}`}
                          />
                        )}
                      </div>
                    );
                  })}
                  <Button size="xs" icon={<RotateCcw size={11} />} onClick={() => resetFilters(targetVar)}>
                    {isEn ? "Reset" : "重置"}
                  </Button>
                </CardBody>
              </Card>
            </div>
          );
        }

        if (w.kind === "metric_card") {
          const op = w.metric?.op || "count";
          const field = w.metric?.field;
          const metric: MetricState = metrics[w.id] ?? { value: null };
          const tone = (w.metric?.tone as BadgeTone) || "blue";
          return (
            <div key={w.id} className={spanCls}>
              <Card>
                <CardBody className="py-3.5 flex items-center justify-between gap-3">
                  <div>
                    <div className="text-[11.5px]" style={{ color: "var(--text-muted)" }}>
                      {title}
                    </div>
                    <div className="text-[22px] font-bold font-mono-num mt-1" style={{ color: "var(--text-primary)" }}>
                      {metric.value === null
                        ? "—"
                        : metric.value.toLocaleString(undefined, { maximumFractionDigits: op === "count" ? 0 : 1 })}
                      {metric.truncated && "+"}
                      {w.metric?.unit && (
                        <span className="text-[12px] font-normal ml-1.5" style={{ color: "var(--text-muted)" }}>
                          {w.metric.unit}
                        </span>
                      )}
                    </div>
                    {(metric.error || metric.truncated) && (
                      <div className="text-[11px] mt-0.5" style={{ color: "var(--danger-text, var(--text-muted))" }}>
                        {metric.error ||
                          (isEn ? "Too many objects: only part of them is counted" : "对象过多，只统计了一部分")}
                      </div>
                    )}
                  </div>
                  <Badge tone={tone} mono>
                    {op.toUpperCase()}
                    {field ? `(${field})` : ""}
                  </Badge>
                </CardBody>
              </Card>
            </div>
          );
        }

        if (w.kind === "object_table") {
          const setState = w.inputVariable ? objectSets[w.inputVariable] : undefined;
          const otName = w.objectType || setState?.objectType || "";
          const ot = ontology.objectTypes[otName];
          const cols = w.columns && w.columns.length > 0 ? w.columns : ot?.propertyOrder?.slice(0, 6) ?? [];
          const selected = (w.outputVariable ? variables[w.outputVariable] : null) as ObjectView | null;
          return (
            <div key={w.id} className={spanCls}>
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
                      {w.outputVariable && <Badge tone="ai" mono>→ {w.outputVariable}</Badge>}
                      <Badge mono>{setState?.rows.length ?? 0}</Badge>
                    </div>
                  }
                />
                {setState?.error ? (
                  <CardBody>
                    <Callout tone="danger">{setState.error}</Callout>
                  </CardBody>
                ) : setState?.loading ? (
                  <CardBody className="py-10 text-center">
                    <Spinner label={isEn ? "Querying object set..." : "正在查询对象集合..."} />
                  </CardBody>
                ) : (setState?.rows.length ?? 0) === 0 ? (
                  <CardBody className="py-8">
                    <EmptyState title={isEn ? "No matching objects" : "没有匹配条件的对象"} />
                  </CardBody>
                ) : (
                  <div className="overflow-x-auto max-h-[460px]">
                    <table className="console-table compact">
                      <thead>
                        <tr>
                          {cols.map((c) => (
                            <th key={c}>{resolveLabel(ot?.properties?.[c], locale, c)}</th>
                          ))}
                        </tr>
                      </thead>
                      <tbody>
                        {(setState?.rows ?? []).map((row) => {
                          const isSelected = selected?.pk === row.pk && selected?.type === row.type;
                          return (
                            <tr
                              key={row.rid || row.pk}
                              className="cursor-pointer transition-colors"
                              style={isSelected ? { background: "var(--accent-soft)" } : undefined}
                              data-testid={`workshop-row-${row.pk}`}
                              onClick={() => {
                                if (w.outputVariable) setVariable(w.outputVariable, row);
                              }}
                            >
                              {cols.map((c) => {
                                const prop = ot?.properties?.[c];
                                const val = c === ot?.primaryKey ? row.pk : row.properties?.[c];
                                const isR = (row.__redacted ?? []).includes(c);
                                const enumRes =
                                  !isR && val !== null && val !== undefined && typeof val !== "object"
                                    ? resolveEnumLabel(val, prop, ontology, locale)
                                    : null;
                                return (
                                  <td key={c} className="font-mono-num text-[12px]">
                                    {isR ? (
                                      <Badge tone="amber"><Lock size={9} /></Badge>
                                    ) : enumRes?.isLocalized ? (
                                      <Badge tone={statusTone(enumRes.raw)}>{enumRes.label}</Badge>
                                    ) : (
                                      formatVal(val)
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
              </Card>
            </div>
          );
        }

        if (w.kind === "object_view") {
          const obj = (w.inputVariable ? variables[w.inputVariable] : null) as ObjectView | null;
          const preferredName = typeof w.config?.objectView === "string" ? w.config.objectView : "";
          const viewSpec =
            (preferredName ? ontology.objectViews?.[preferredName] : undefined) ??
            Object.values(ontology.objectViews ?? {}).find((v) => v.objectType === obj?.type && v.isDefault) ??
            Object.values(ontology.objectViews ?? {}).find((v) => v.objectType === obj?.type);

          return (
            <div key={w.id} className={spanCls}>
              <Card className="h-full">
                <CardHeader
                  title={title}
                  action={w.inputVariable ? <Badge tone="neutral" mono>← {w.inputVariable}</Badge> : undefined}
                />
                <CardBody>
                  {!obj ? (
                    <EmptyState
                      title={isEn ? "Select a row to inspect" : "点击左侧列表中的任意对象行"}
                      description={isEn ? "This 360° inspector binds reactively to the selected object." : "该 360° 对象视图面板会随选中对象实时联动刷新。"}
                    />
                  ) : viewSpec ? (
                    <ObjectViewRenderer ontology={ontology} session={effectiveSession} viewSpec={viewSpec} object={obj} compact />
                  ) : (
                    <div className="text-[12px] font-mono-num">
                      <pre className="whitespace-pre-wrap">{JSON.stringify(obj.properties, null, 2)}</pre>
                    </div>
                  )}
                </CardBody>
              </Card>
            </div>
          );
        }

        if (w.kind === "timeseries_chart") {
          const obj = (w.inputVariable ? variables[w.inputVariable] : null) as ObjectView | null;
          const propName = w.timeseriesProperty || "";
          const ot = obj ? ontology.objectTypes[obj.type] : undefined;
          const prop = ot?.properties?.[propName];
          return (
            <div key={w.id} className={spanCls}>
              <Card className="h-full">
                <CardHeader
                  title={
                    <span className="flex items-center gap-1.5">
                      <Activity size={14} style={{ color: "var(--accent)" }} />
                      {title}
                    </span>
                  }
                  action={obj ? <Badge tone="blue" mono>{obj.pk}</Badge> : undefined}
                />
                <CardBody>
                  {!obj || !propName ? (
                    <EmptyState title={isEn ? "Select an object with timeseries telemetry" : "请选择带有时序遥测属性的对象"} />
                  ) : (
                    <TimeSeriesInlineChart
                      session={effectiveSession}
                      objectType={obj.type}
                      pk={obj.pk}
                      property={propName}
                      defaultUnit={prop?.timeseries?.defaultUnit}
                      defaultInterval={prop?.timeseries?.defaultInterval}
                    />
                  )}
                </CardBody>
              </Card>
            </div>
          );
        }

        if (w.kind === "map") {
          const setState = w.inputVariable ? objectSets[w.inputVariable] : undefined;
          const ot = setState ? ontology.objectTypes[setState.objectType] : undefined;
          const geoField = ot?.propertyOrder.find((p) => ot.properties[p]?.type?.base === "geopoint");
          const markers: GeoMapMarker[] = (setState?.rows ?? [])
            .map((r): GeoMapMarker | null => {
              const g = geoField ? (r.properties?.[geoField] as { lat?: number; lon?: number } | undefined) : undefined;
              if (!g || typeof g.lat !== "number" || typeof g.lon !== "number") return null;
              return {
                id: r.pk,
                objectType: r.type,
                label: ot?.titleProperty ? String(r.properties?.[ot.titleProperty] ?? r.pk) : r.pk,
                sublabel: String(r.properties?.status ?? r.type),
                lat: g.lat,
                lon: g.lon,
                color: "#2563eb",
                status: String(r.properties?.status ?? ""),
              };
            })
            .filter((m): m is GeoMapMarker => m !== null);
          return (
            <div key={w.id} className={spanCls}>
              <Card>
                <CardHeader title={title} action={<Badge mono>{markers.length}</Badge>} />
                <CardBody>
                  <GeoMapCanvas
                    markers={markers}
                    onSelectMarker={(marker) => {
                      const found = setState?.rows.find((r) => r.pk === marker.id);
                      if (found && w.outputVariable) setVariable(w.outputVariable, found);
                    }}
                  />
                </CardBody>
              </Card>
            </div>
          );
        }

        if (w.kind === "kanban_board") {
          const setState = w.inputVariable ? objectSets[w.inputVariable] : undefined;
          const selected = (w.outputVariable ? variables[w.outputVariable] : null) as ObjectView | null;
          return (
            <div key={w.id} className={spanCls}>
              <WorkshopKanbanWidget
                ontology={ontology}
                session={effectiveSession}
                widget={w}
                title={title}
                setState={setState}
                selected={selected}
                onSelect={(obj) => {
                  if (w.outputVariable) setVariable(w.outputVariable, obj);
                }}
                onRefresh={refreshAll}
              />
            </div>
          );
        }

        if (w.kind === "gantt_timeline") {
          const setState = w.inputVariable ? objectSets[w.inputVariable] : undefined;
          const selected = (w.outputVariable ? variables[w.outputVariable] : null) as ObjectView | null;
          return (
            <div key={w.id} className={spanCls}>
              <WorkshopGanttWidget
                ontology={ontology}
                widget={w}
                title={title}
                setState={setState}
                selected={selected}
                onSelect={(obj) => {
                  if (w.outputVariable) setVariable(w.outputVariable, obj);
                }}
              />
            </div>
          );
        }

        if (w.kind === "editable_grid") {
          const setState = w.inputVariable ? objectSets[w.inputVariable] : undefined;
          const selected = (w.outputVariable ? variables[w.outputVariable] : null) as ObjectView | null;
          return (
            <div key={w.id} className={spanCls}>
              <WorkshopEditableGridWidget
                ontology={ontology}
                session={effectiveSession}
                widget={w}
                title={title}
                setState={setState}
                selected={selected}
                onSelect={(obj) => {
                  if (w.outputVariable) setVariable(w.outputVariable, obj);
                }}
                onRefresh={refreshAll}
              />
            </div>
          );
        }

        if (w.kind === "document_preview") {
          const selected = (w.inputVariable ? variables[w.inputVariable] : null) as ObjectView | null;
          return (
            <div key={w.id} className={spanCls}>
              <WorkshopDocumentPreviewWidget
                session={effectiveSession}
                widget={w}
                title={title}
                selected={selected}
              />
            </div>
          );
        }

        if (w.kind === "action_panel") {
          return (
            <div key={w.id} className={spanCls}>
              <WorkshopActionPanelWidget
                ontology={ontology}
                session={effectiveSession}
                widget={w}
                title={title}
                variables={variables}
                onApplied={() => {
                  toast(isEn ? "Action executed" : "动作回写已执行", { tone: "success" });
                  refreshAll();
                }}
              />
            </div>
          );
        }

        if (w.kind === "custom") {
          const Comp = w.customComponent ? getCustomWidget(w.customComponent) : undefined;
          return (
            <div key={w.id} className={spanCls}>
              <Card>
                <CardHeader
                  title={title}
                  action={<Badge tone="ai" mono>{w.customComponent || "custom"}</Badge>}
                />
                <CardBody>
                  {Comp ? (
                    <Comp
                      ontology={ontology}
                      session={effectiveSession}
                      widget={w}
                      variables={variables}
                      objectSets={objectSets}
                      setVariable={setVariable}
                      refreshAll={refreshAll}
                    />
                  ) : (
                    <Callout tone="info">
                      {isEn
                        ? `Custom widget "${w.customComponent}" is not registered. Call registerCustomWidget("${w.customComponent}", Component).`
                        : `自定义组件 "${w.customComponent}" 尚未注册，可通过 registerCustomWidget("${w.customComponent}", Component) 扩展接入。`}
                    </Callout>
                  )}
                </CardBody>
              </Card>
            </div>
          );
        }

        return null;
      })}
    </div>
  );
}

// ============================================================================
// 4. Reactive Action Panel Widget (with automatic paramBindings prefill)
// ============================================================================

function WorkshopActionPanelWidget({
  ontology,
  session,
  widget,
  title,
  variables,
  onApplied,
}: {
  ontology: CompiledOntology;
  session: SessionConfig;
  widget: WorkshopWidgetSpec;
  title: string;
  variables: Record<string, unknown>;
  onApplied: () => void;
}) {
  const locale = getCurrentLocale();
  const isEn = locale === "en-US";
  const action = widget.actionType ? ontology.actionTypes?.[widget.actionType] : undefined;

  const [values, setValues] = useState<Record<string, string>>({});
  const [busy, setBusy] = useState(false);
  const [statusMsg, setStatusMsg] = useState<{ tone: "success" | "warning" | "danger" | "info"; text: string } | null>(null);

  // Reactively sync bound parameters from Workshop variables (e.g. order: selectedOrder -> selectedOrder.pk).
  useEffect(() => {
    if (!action) return;
    setValues((prev) => {
      const next = { ...prev };
      for (const pn of action.paramOrder ?? Object.keys(action.parameters ?? {})) {
        const param = action.parameters[pn];
        if (next[pn] === undefined && param?.default !== undefined && param?.default !== null) {
          next[pn] = String(param.default);
        }
      }
      for (const [paramName, bindExpr] of Object.entries(widget.paramBindings ?? {})) {
        const [varName, fieldPath] = bindExpr.split(".");
        const raw = variables[varName];
        if (raw && typeof raw === "object" && "pk" in (raw as Record<string, unknown>)) {
          const obj = raw as ObjectView;
          if (!fieldPath || fieldPath === "pk") {
            next[paramName] = obj.pk;
          } else {
            next[paramName] = String(obj.properties?.[fieldPath] ?? "");
          }
        } else if (raw !== null && raw !== undefined) {
          next[paramName] = String(raw);
        }
      }
      return next;
    });
  }, [action, variables, widget.paramBindings]);

  if (!action) {
    return (
      <Card>
        <CardHeader title={title} />
        <CardBody>
          <Callout tone="warning">
            {isEn ? `Unknown actionType "${widget.actionType}".` : `未找到动作定义 "${widget.actionType}"。`}
          </Callout>
        </CardBody>
      </Card>
    );
  }

  const paramNames = action.paramOrder ?? Object.keys(action.parameters ?? {});

  const buildPayload = () => {
    const out: Record<string, unknown> = {};
    for (const pn of paramNames) {
      const p = action.parameters[pn];
      if (!evalSimpleVisibleWhen(p.visibleWhen, values)) continue;
      const coerced = coerceActionParam(values[pn] ?? "", p);
      if (coerced !== undefined) out[pn] = coerced;
    }
    return out;
  };

  const runValidate = async () => {
    setBusy(true);
    setStatusMsg(null);
    try {
      const res = await validateAction(session, action.apiName, buildPayload());
      const passed = res.validation?.result === "VALID" || res.status === "VALID";
      if (passed) {
        setStatusMsg({
          tone: "info",
          text: isEn ? "Dry-run validation passed. Ready to execute." : "预校验通过，所有前置条件与权限检查均满足，可执行回写。",
        });
      } else {
        const failedMsgs = (res.validation?.criteria ?? [])
          .filter((c) => !c.passed)
          .map((c) => c.message || `criteria[${c.index}] failed`);
        setStatusMsg({
          tone: "warning",
          text: failedMsgs.join("; ") || (isEn ? "Validation failed" : "预校验未通过"),
        });
      }
    } catch (e) {
      setStatusMsg({ tone: "danger", text: (e as Error).message });
    } finally {
      setBusy(false);
    }
  };

  const runApply = async () => {
    setBusy(true);
    setStatusMsg(null);
    try {
      const res = await applyAction(session, action.apiName, buildPayload());
      if (res.status === "PENDING_APPROVAL") {
        setStatusMsg({
          tone: "warning",
          text: isEn
            ? `Submitted for multi-stage approval (approvalId: ${res.approvalId || res.actionRid || "pending"}).`
            : `已触发多级审批流，进入待审批队列（审批单号：${res.approvalId || res.actionRid || "pending"}）。`,
        });
      } else {
        setStatusMsg({
          tone: "success",
          text: isEn
            ? `Action committed cleanly (${res.actionRid || res.status}).`
            : `动作回写成功提交（执行标识：${res.actionRid || res.status}）。`,
        });
      }
      onApplied();
    } catch (e) {
      setStatusMsg({ tone: "danger", text: (e as Error).message });
    } finally {
      setBusy(false);
    }
  };

  return (
    <Card data-testid={`workshop-action-${action.apiName}`}>
      <CardHeader
        title={
          <span className="flex items-center gap-1.5">
            <Sparkles size={14} style={{ color: "var(--accent)" }} />
            {title}
          </span>
        }
        action={
          <div className="flex items-center gap-1.5">
            <Badge tone="blue" mono>{action.apiName}</Badge>
            {action.approval?.stages?.length ? (
              <Badge tone="amber">{isEn ? `${action.approval.stages.length}-Stage Approval` : `${action.approval.stages.length} 级审批护栏`}</Badge>
            ) : null}
          </div>
        }
      />
      <CardBody className="flex flex-col gap-3">
        <div className="grid grid-cols-1 md:grid-cols-3 gap-3">
          {paramNames.map((pn) => {
            const p = action.parameters[pn];
            if (!evalSimpleVisibleWhen(p.visibleWhen, values)) return null;
            const boundVar = widget.paramBindings?.[pn];
            const enumOpts =
              p.constraints?.enum ?? (p.valueType ? ontology.valueTypes?.[p.valueType]?.constraints?.enum : undefined);
            return (
              <div key={pn}>
                <div className="flex items-center justify-between gap-1 mb-1">
                  <FieldLabel required={p.required}>{resolveLabel(p, locale, pn)}</FieldLabel>
                  {boundVar && (
                    <Badge tone="ai" mono className="text-[10px]">
                      ← {boundVar}
                    </Badge>
                  )}
                </div>
                {enumOpts && enumOpts.length > 0 ? (
                  <Select
                    value={values[pn] ?? ""}
                    onChange={(e) => setValues((prev) => ({ ...prev, [pn]: e.target.value }))}
                    className="h-8 text-[12px]"
                  >
                    <option value="">{isEn ? "Select..." : "请选择..."}</option>
                    {enumOpts.map((ev) => (
                      <option key={ev} value={ev}>{ev}</option>
                    ))}
                  </Select>
                ) : (
                  <Input
                    value={values[pn] ?? ""}
                    onChange={(e) => setValues((prev) => ({ ...prev, [pn]: e.target.value }))}
                    placeholder={p.type.objectType ? `<${p.type.objectType} PK>` : pn}
                    className="h-8 text-[12px] font-mono-num"
                    data-testid={`action-param-${action.apiName}-${pn}`}
                  />
                )}
              </div>
            );
          })}
        </div>

        <div className="flex flex-wrap items-center justify-between gap-2 pt-1">
          <div className="text-[11.5px]" style={{ color: "var(--text-muted)" }}>
            {resolveLabel(action, locale, action.apiName)}
            {action.description ? ` · ${action.description}` : ""}
          </div>
          <div className="flex items-center gap-2">
            <Button size="sm" icon={<CheckCircle2 size={13} />} onClick={() => void runValidate()} loading={busy}>
              {isEn ? "Validate (Dry Run)" : "前置预校验"}
            </Button>
            <Button size="sm" variant="primary" icon={<Play size={13} />} onClick={() => void runApply()} loading={busy}>
              {isEn ? "Execute Action" : "执行动作回写"}
            </Button>
          </div>
        </div>

        {statusMsg && <Callout tone={statusMsg.tone}>{statusMsg.text}</Callout>}
      </CardBody>
    </Card>
  );
}
