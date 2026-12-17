import {
  BarChart3,
  Download,
  ExternalLink,
  Filter,
  GitBranch,
  Lock,
  MapPin,
  Play,
  Plus,
  Search,
  Table2,
  X,
} from "lucide-react";
import { useCallback, useEffect, useMemo, useState } from "react";
import { Bar, BarChart, Cell, ResponsiveContainer, Tooltip as ReTooltip, XAxis, YAxis } from "recharts";
import {
  aggregateObjects,
  applyAction,
  assembleObjectsContext,
  downloadAttachmentUrl,
  getLinkedObjects,
  searchByMode,
  searchObjects,
  validateAction,
  type SessionConfig,
} from "../api";
import { GeoMapCanvas, type GeoMapMarker, type GeoSpatialQuery } from "../components/GeoMapCanvas";
import { MarkdownContent } from "../components/MarkdownContent";
import {
  Badge,
  Button,
  Callout,
  Card,
  CardBody,
  CardHeader,
  Drawer,
  EmptyState,
  FieldLabel,
  Input,
  SegmentedControl,
  Select,
  Spinner,
  useToast,
} from "../design-system";
import type { CompiledOntology, ContextResult, ObjectView } from "../types";

interface FilterPill {
  id: string;
  field: string;
  op: "eq" | "contains" | "gte" | "lte";
  value: string;
}

interface ObjectExplorerViewProps {
  ontology: CompiledOntology;
  session: SessionConfig;
  initialObjectType?: string;
  onOpenInVertex?: (obj: ObjectView) => void;
}

function coerceFilterVal(raw: string, baseType?: string): unknown {
  if (baseType === "integer" || baseType === "long") {
    const n = parseInt(raw, 10);
    return Number.isNaN(n) ? raw : n;
  }
  if (baseType === "double" || baseType === "decimal") {
    const n = parseFloat(raw);
    return Number.isNaN(n) ? raw : n;
  }
  if (baseType === "boolean") return raw === "true";
  return raw;
}

function buildWhereClause(
  pills: FilterPill[],
  spatial: GeoSpatialQuery | null,
  geoField: string | undefined,
  otProps: Record<string, { type: { base: string } }>,
): Record<string, unknown> | undefined {
  const clauses: Record<string, unknown>[] = [];
  for (const p of pills) {
    if (!otProps[p.field]) continue;
    clauses.push({ [p.op]: { field: p.field, value: coerceFilterVal(p.value, otProps[p.field]?.type?.base) } });
  }
  if (spatial && geoField) {
    if (spatial.kind === "radius" && spatial.center && spatial.radiusKm) {
      clauses.push({
        withinDistance: { field: geoField, center: spatial.center, distanceMeters: spatial.radiusKm * 1000 },
      });
    } else if (spatial.kind === "bbox" && spatial.topLeft && spatial.bottomRight) {
      clauses.push({
        withinBoundingBox: { field: geoField, topLeft: spatial.topLeft, bottomRight: spatial.bottomRight },
      });
    }
  }
  if (clauses.length === 0) return undefined;
  if (clauses.length === 1) return clauses[0];
  return { and: clauses };
}

function extractGeo(props: Record<string, unknown>, field?: string): { lat: number; lon: number } | null {
  if (!field) return null;
  const v = props[field];
  if (v && typeof v === "object") {
    const o = v as Record<string, unknown>;
    if (typeof o.lat === "number" && typeof o.lon === "number") return { lat: o.lat, lon: o.lon };
  }
  return null;
}

function markerColorFor(obj: ObjectView): string {
  const sev = String(obj.properties.severity ?? "");
  const st = String(obj.properties.status ?? "");
  if (sev === "CRITICAL" || st === "HALTED" || st === "AT_RISK" || st === "DELAYED") return "#e11d48";
  if (sev === "HIGH" || st === "CONSTRAINED" || st === "CUSTOMS_HOLD") return "#d97706";
  if (st === "REROUTED" || st === "EXPEDITED" || st === "MITIGATING") return "#2563eb";
  if (st === "OPERATIONAL" || st === "ON_TRACK" || st === "RESOLVED") return "#059669";
  return "#2563eb";
}

function formatCellValue(v: unknown): string {
  if (v === null || v === undefined) return "—";
  if (typeof v === "object") {
    const o = v as Record<string, unknown>;
    if (typeof o.lat === "number" && typeof o.lon === "number") {
      return `${o.lat.toFixed(4)}°, ${o.lon.toFixed(4)}°`;
    }
    if (typeof o.filename === "string") return `📎 ${o.filename}`;
    return JSON.stringify(v);
  }
  return String(v);
}

const CHART_COLORS = ["#2563eb", "#059669", "#d97706", "#4f46e5", "#e11d48", "#0284c7", "#64748b"];

export function ObjectExplorerView({ ontology, session, initialObjectType, onOpenInVertex }: ObjectExplorerViewProps) {
  const { toast } = useToast();
  const objectTypes = useMemo(() => {
    const all = Object.values(ontology.objectTypes ?? {});
    return [...all].sort((a, b) => {
      const aScore = (a.virtual ? 2 : 0) + (a.apiName.endsWith("Log") ? 1 : 0);
      const bScore = (b.virtual ? 2 : 0) + (b.apiName.endsWith("Log") ? 1 : 0);
      return aScore - bScore || a.apiName.localeCompare(b.apiName);
    });
  }, [ontology]);
  const [selectedOTName, setSelectedOTName] = useState<string>(
    () => (initialObjectType && ontology.objectTypes[initialObjectType] ? initialObjectType : objectTypes[0]?.apiName ?? ""),
  );

  useEffect(() => {
    if (initialObjectType && ontology.objectTypes[initialObjectType]) {
      setSelectedOTName(initialObjectType);
    } else if (!ontology.objectTypes[selectedOTName]) {
      setSelectedOTName(objectTypes[0]?.apiName ?? "");
    }
  }, [initialObjectType, ontology, objectTypes, selectedOTName]);

  const currentOT = ontology.objectTypes[selectedOTName] ?? objectTypes[0];
  const propOrder = useMemo(
    () => (currentOT ? (currentOT.propertyOrder?.length ? currentOT.propertyOrder : Object.keys(currentOT.properties ?? {})) : []),
    [currentOT],
  );
  const geoField = useMemo(
    () => propOrder.find((k) => currentOT?.properties[k]?.type?.base === "geopoint"),
    [currentOT, propOrder],
  );

  const [viewMode, setViewMode] = useState<"table" | "map" | "aggregate">("table");
  const [compact, setCompact] = useState(false);
  const [searchText, setSearchText] = useState("");
  const [searchMode, setSearchMode] = useState<"filter" | "text" | "hybrid">("filter");
  const [pills, setPills] = useState<FilterPill[]>([]);
  const [addingFilter, setAddingFilter] = useState(false);
  const [newField, setNewField] = useState("");
  const [newOp, setNewOp] = useState<FilterPill["op"]>("eq");
  const [newVal, setNewVal] = useState("");
  const [spatialQuery, setSpatialQuery] = useState<GeoSpatialQuery | null>(null);

  const [rows, setRows] = useState<ObjectView[]>([]);
  const [loading, setLoading] = useState(false);
  const [err, setErr] = useState("");
  const [aggBuckets, setAggBuckets] = useState<Array<{ name: string; count: number }>>([]);
  const [aggField, setAggField] = useState<string>("");

  // 520px Object 360° Slide-over Drawer state
  const [selectedObj, setSelectedObj] = useState<ObjectView | null>(null);
  const [drawerTab, setDrawerTab] = useState<"props" | "links" | "actions" | "context">("props");
  const [linkedMap, setLinkedMap] = useState<Record<string, ObjectView[]>>({});
  const [linksLoading, setLinksLoading] = useState(false);
  const [contextRes, setContextRes] = useState<ContextResult | null>(null);
  const [contextLoading, setContextLoading] = useState(false);

  // Inline Action execution inside 360° Drawer
  const applicableActions = useMemo(() => {
    if (!currentOT) return [];
    return Object.values(ontology.actionTypes ?? {}).filter((a) =>
      Object.values(a.parameters ?? {}).some((p) => p.type.objectType === currentOT.apiName),
    );
  }, [ontology, currentOT]);
  const [chosenAction, setChosenAction] = useState<string>("");
  const [actionParams, setActionParams] = useState<Record<string, string>>({});
  const [actionBusy, setActionBusy] = useState(false);
  const [actionMsg, setActionMsg] = useState<{ tone: "success" | "danger" | "warning"; text: string } | null>(null);

  useEffect(() => {
    setPills([]);
    setSpatialQuery(null);
    setSearchText("");
    setSelectedObj(null);
    setViewMode("table");
    const defaultField = propOrder.find((k) => currentOT?.properties[k]?.type?.base === "string") ?? propOrder[0] ?? "";
    setNewField(defaultField);
    const enumOrStatus = propOrder.find((k) => k === "status" || k === "severity" || Boolean(currentOT?.properties[k]?.constraints?.enum)) ?? defaultField;
    setAggField(enumOrStatus);
  }, [selectedOTName, currentOT, propOrder]);

  const fetchObjects = useCallback(async () => {
    if (!currentOT) return;
    setLoading(true);
    setErr("");
    try {
      const where = buildWhereClause(pills, spatialQuery, geoField, currentOT.properties ?? {});
      let page;
      if (searchText.trim() && searchMode !== "filter") {
        page = await searchByMode(session, currentOT.apiName, searchMode, {
          query: searchText.trim(),
          where,
          pageSize: 60,
        });
      } else if (searchText.trim() && currentOT.search?.enabled) {
        page = await searchByMode(session, currentOT.apiName, "text", {
          query: searchText.trim(),
          where,
          pageSize: 60,
        });
      } else {
        page = await searchObjects(session, currentOT.apiName, { where, pageSize: 60 });
      }
      setRows(page.data ?? []);
    } catch (e) {
      setErr((e as Error).message);
      setRows([]);
    } finally {
      setLoading(false);
    }
  }, [currentOT, pills, spatialQuery, geoField, searchText, searchMode, session]);

  useEffect(() => {
    void fetchObjects();
  }, [fetchObjects]);

  useEffect(() => {
    if (viewMode !== "aggregate" || !currentOT || !aggField) return;
    void (async () => {
      try {
        const res = await aggregateObjects(session, currentOT.apiName, {
          groupBy: [aggField],
          metrics: [{ name: "count", op: "count" }],
        });
        const buckets = (res.groups ?? []).map((g) => ({
          name: String(g.group?.[aggField] ?? "未分类"),
          count: Number(g.metrics?.count ?? 0),
        }));
        setAggBuckets(buckets);
      } catch {
        setAggBuckets([]);
      }
    })();
  }, [viewMode, currentOT, aggField, session]);

  const open360Drawer = async (obj: ObjectView) => {
    setSelectedObj(obj);
    setDrawerTab("props");
    setActionMsg(null);
    setContextRes(null);
    setLinkedMap({});

    if (applicableActions.length > 0) {
      const firstAct = applicableActions[0];
      setChosenAction(firstAct.apiName);
      const prefill: Record<string, string> = {};
      for (const [pk, param] of Object.entries(firstAct.parameters ?? {})) {
        if (param.type.objectType === obj.type) prefill[pk] = obj.pk;
      }
      setActionParams(prefill);
    } else {
      setChosenAction("");
    }

    // Load linked objects asynchronously using the link side apiName (outgoing or incoming)
    const outLinks = Object.values(ontology.linkTypes ?? []).filter(
      (l) => l.from.objectType === obj.type || l.to.objectType === obj.type,
    );
    if (outLinks.length > 0) {
      setLinksLoading(true);
      try {
        const entries = await Promise.all(
          outLinks.map(async (l) => {
            const sideApi = l.from.objectType === obj.type ? l.from.apiName : l.to.apiName;
            const linkSlug = sideApi || l.apiName;
            try {
              const p = await getLinkedObjects(session, obj.type, obj.pk, linkSlug, 12);
              return [linkSlug, p.data ?? ([] as ObjectView[])] as [string, ObjectView[]];
            } catch {
              return [linkSlug, [] as ObjectView[]] as [string, ObjectView[]];
            }
          }),
        );
        const map: Record<string, ObjectView[]> = {};
        for (const [k, v] of entries) map[k] = v;
        setLinkedMap(map);
      } finally {
        setLinksLoading(false);
      }
    }
  };

  const loadObjectContext = async () => {
    if (!selectedObj) return;
    setContextLoading(true);
    try {
      const res = await assembleObjectsContext(session, {
        seeds: [{ type: selectedObj.type, pk: selectedObj.pk }],
        maxHops: 2,
        maxTokens: 2048,
        includeLogs: true,
        includeAttachments: true,
      });
      setContextRes(res);
    } catch (e) {
      toast("上下文组装失败", { tone: "danger", detail: (e as Error).message });
    } finally {
      setContextLoading(false);
    }
  };

  const handleRunAction = async (mode: "validate" | "apply") => {
    if (!chosenAction || !selectedObj) return;
    const act = ontology.actionTypes[chosenAction];
    if (!act) return;
    setActionBusy(true);
    setActionMsg(null);
    try {
      const payload: Record<string, unknown> = {};
      for (const [k, p] of Object.entries(act.parameters ?? {})) {
        const raw = actionParams[k];
        if (raw === undefined || raw === "") continue;
        payload[k] = p.type.kind === "scalar" ? coerceFilterVal(raw, p.type.base) : raw;
      }
      const res = mode === "validate" ? await validateAction(session, chosenAction, payload) : await applyAction(session, chosenAction, payload);
      setActionMsg({
        tone: "success",
        text: mode === "validate" ? `预校验通过 (${res.status})` : `动作已执行 (${res.actionRid || res.status})`,
      });
      if (mode === "apply") {
        toast("动作执行成功", { tone: "success", detail: `${chosenAction} → ${res.status}` });
        void fetchObjects();
      }
    } catch (e) {
      setActionMsg({ tone: "danger", text: (e as Error).message });
    } finally {
      setActionBusy(false);
    }
  };

  const visibleCols = useMemo(() => {
    if (!currentOT) return [];
    const cols: string[] = [currentOT.primaryKey];
    if (currentOT.titleProperty && !cols.includes(currentOT.titleProperty)) cols.push(currentOT.titleProperty);
    for (const k of propOrder) {
      if (cols.length >= 6) break;
      if (!cols.includes(k)) cols.push(k);
    }
    return cols;
  }, [currentOT, propOrder]);

  const mapMarkers = useMemo<GeoMapMarker[]>(() => {
    if (!geoField) return [];
    const out: GeoMapMarker[] = [];
    for (const obj of rows) {
      const pt = extractGeo(obj.properties, geoField);
      if (!pt) continue;
      const titleProp = currentOT?.titleProperty;
      out.push({
        id: obj.pk,
        objectType: obj.type,
        label: String((titleProp && obj.properties[titleProp]) || obj.pk),
        status: obj.properties.status ? String(obj.properties.status) : undefined,
        lat: pt.lat,
        lon: pt.lon,
        color: markerColorFor(obj),
      });
    }
    return out;
  }, [rows, geoField, currentOT]);

  const redactedCount = useMemo(() => rows.filter((r) => (r.__redacted?.length ?? 0) > 0).length, [rows]);
  const activeSpatialLabel = spatialQuery
    ? spatialQuery.kind === "radius"
      ? `ST_DWithin(${spatialQuery.center?.lat}, ${spatialQuery.center?.lon}, ${spatialQuery.radiusKm}km)`
      : `ST_MakeEnvelope 视口范围`
    : undefined;

  if (!currentOT) {
    return <EmptyState title="当前本体尚未定义对象类型" />;
  }

  return (
    <div className="flex-1 overflow-y-auto px-6 py-5 flex flex-col gap-3.5">
      {/* Top ObjectType Selector Strip + View Switcher */}
      <div className="flex items-center justify-between gap-3 flex-wrap">
        <div className="flex items-center gap-1.5 flex-wrap">
          {objectTypes.map((ot) => {
            const active = ot.apiName === currentOT.apiName;
            return (
              <Button
                key={ot.apiName}
                size="sm"
                variant={active ? "primary" : "default"}
                onClick={() => setSelectedOTName(ot.apiName)}
              >
                <span className="font-mono-num">{ot.apiName}</span>
                {ot.displayName && ot.displayName !== ot.apiName && (
                  <span className="opacity-80 text-[11.5px]">{ot.displayName}</span>
                )}
              </Button>
            );
          })}
        </div>

        <div className="flex items-center gap-2">
          <SegmentedControl
            value={viewMode}
            onChange={setViewMode}
            options={[
              { value: "table", label: "数据表格", icon: <Table2 size={13} /> },
              ...(geoField ? [{ value: "map" as const, label: "PostGIS 地图", icon: <MapPin size={13} /> }] : []),
              { value: "aggregate", label: "聚合分布", icon: <BarChart3 size={13} /> },
            ]}
          />
          {viewMode === "table" && (
            <Button size="sm" onClick={() => setCompact((c) => !c)}>
              行高: {compact ? "紧凑" : "舒适"}
            </Button>
          )}
        </div>
      </div>

      {/* Compact 4-KPI Bar */}
      <div className="grid grid-cols-2 lg:grid-cols-4 gap-3">
        <Card className="px-3.5 py-2.5 flex items-center justify-between">
          <div>
            <div className="text-[11.5px]" style={{ color: "var(--text-muted)" }}>当前筛选命中</div>
            <div className="font-mono-num text-[20px] font-bold">{rows.length}</div>
          </div>
          <Badge tone="blue">实时检索</Badge>
        </Card>
        <Card className="px-3.5 py-2.5 flex items-center justify-between">
          <div>
            <div className="text-[11.5px]" style={{ color: "var(--text-muted)" }}>对象类型契约</div>
            <div className="font-mono-num text-[15px] font-bold">{currentOT.apiName}</div>
          </div>
          <Badge mono>{propOrder.length} 字段</Badge>
        </Card>
        <Card className="px-3.5 py-2.5 flex items-center justify-between">
          <div>
            <div className="text-[11.5px]" style={{ color: "var(--text-muted)" }}>空间坐标图层</div>
            <div className="font-mono-num text-[15px] font-bold">{geoField ? `${mapMarkers.length} 点位` : "非空间对象"}</div>
          </div>
          <Badge tone={geoField ? "green" : "neutral"} mono>{geoField ? "PostGIS" : "N/A"}</Badge>
        </Card>
        <Card className="px-3.5 py-2.5 flex items-center justify-between">
          <div>
            <div className="text-[11.5px]" style={{ color: "var(--text-muted)" }}>列级脱敏策略</div>
            <div className="font-mono-num text-[14px] font-bold" style={{ color: redactedCount > 0 ? "var(--warning-text)" : "var(--success-text)" }}>
              {redactedCount > 0 ? `${redactedCount} 条含脱敏列` : "OpenFGA 已放行"}
            </div>
          </div>
          <Badge tone={redactedCount > 0 ? "amber" : "green"} mono>ReBAC</Badge>
        </Card>
      </div>

      {/* Filter Pill & Search Bar */}
      <Card className="px-3.5 py-2.5 flex items-center gap-2 flex-wrap">
        <div className="relative">
          <Search size={13} className="absolute left-2.5 top-2.5" style={{ color: "var(--text-muted)" }} />
          <Input
            value={searchText}
            onChange={(e) => setSearchText(e.target.value)}
            onKeyDown={(e) => e.key === "Enter" && void fetchObjects()}
            placeholder={`搜索 ${currentOT.displayName || currentOT.apiName} 关键字...`}
            className="w-[240px] pl-8"
          />
        </div>
        <Select value={searchMode} onChange={(e) => setSearchMode(e.target.value as typeof searchMode)} className="w-[110px]">
          <option value="filter">属性过滤</option>
          <option value="text">全文检索</option>
          <option value="hybrid">混合检索</option>
        </Select>

        {pills.map((p) => (
          <Badge key={p.id} tone="blue" mono className="gap-1.5">
            <span>
              {p.field} {p.op} {p.value}
            </span>
            <button type="button" onClick={() => setPills((prev) => prev.filter((x) => x.id !== p.id))} className="cursor-pointer">
              <X size={11} />
            </button>
          </Badge>
        ))}

        {addingFilter ? (
          <div className="flex items-center gap-1.5 flex-wrap">
            <Select value={newField} onChange={(e) => setNewField(e.target.value)} className="h-7 text-[12px]">
              {propOrder.map((k) => (
                <option key={k} value={k}>{k}</option>
              ))}
            </Select>
            <Select value={newOp} onChange={(e) => setNewOp(e.target.value as FilterPill["op"])} className="h-7 text-[12px]">
              <option value="eq">=</option>
              <option value="contains">包含</option>
              <option value="gte">≥</option>
              <option value="lte">≤</option>
            </Select>
            <Input
              value={newVal}
              onChange={(e) => setNewVal(e.target.value)}
              placeholder="值..."
              className="h-7 w-[120px]"
              onKeyDown={(e) => {
                if (e.key === "Enter" && newField && newVal.trim()) {
                  setPills((prev) => [...prev, { id: String(Date.now()), field: newField, op: newOp, value: newVal.trim() }]);
                  setNewVal("");
                  setAddingFilter(false);
                }
              }}
            />
            <Button
              size="xs"
              variant="primary"
              onClick={() => {
                if (!newField || !newVal.trim()) return;
                setPills((prev) => [...prev, { id: String(Date.now()), field: newField, op: newOp, value: newVal.trim() }]);
                setNewVal("");
                setAddingFilter(false);
              }}
            >
              添加
            </Button>
            <Button size="xs" onClick={() => setAddingFilter(false)}>取消</Button>
          </div>
        ) : (
          <Button size="xs" icon={<Plus size={12} />} onClick={() => setAddingFilter(true)}>
            添加属性筛选
          </Button>
        )}

        <div className="ml-auto flex items-center gap-2">
          <Button size="sm" variant="primary" icon={<Filter size={12} />} loading={loading} onClick={() => void fetchObjects()}>
            执行查询
          </Button>
        </div>
      </Card>

      {err && <Callout tone="danger" title="对象检索失败">{err}</Callout>}

      {/* View Mode 1: Data Table */}
      {viewMode === "table" && (
        <Card className="overflow-hidden">
          {loading ? (
            <CardBody className="py-12 text-center">
              <Spinner label={`正在查询 ${currentOT.apiName} 对象实例...`} />
            </CardBody>
          ) : rows.length === 0 ? (
            <EmptyState
              icon={<Table2 size={20} />}
              title="暂无匹配的对象实例"
              description="尝试清空筛选条件、切换本体域，或确认当前角色拥有 OpenFGA 查看权限。"
            />
          ) : (
            <div className="overflow-x-auto">
              <table className={`console-table ${compact ? "compact" : ""}`}>
                <thead>
                  <tr>
                    {visibleCols.map((col) => (
                      <th key={col}>
                        {currentOT.properties[col]?.displayName || col}
                        {col === currentOT.primaryKey && <span className="ml-1 font-mono-num opacity-70">(PK)</span>}
                      </th>
                    ))}
                    <th>操作</th>
                  </tr>
                </thead>
                <tbody>
                  {rows.map((obj) => {
                    const redactedSet = new Set(obj.__redacted ?? []);
                    return (
                      <tr key={obj.rid || obj.pk} className="cursor-pointer" onClick={() => void open360Drawer(obj)}>
                        {visibleCols.map((col, idx) => {
                          const isRedacted = redactedSet.has(col);
                          const val = col === currentOT.primaryKey ? obj.pk : obj.properties[col];
                          if (isRedacted) {
                            return (
                              <td key={col}>
                                <Badge tone="neutral" mono>
                                  <Lock size={10} /> [已脱敏 · RESTRICTED]
                                </Badge>
                              </td>
                            );
                          }
                          if (idx === 0) {
                            return (
                              <td key={col} className="font-mono-num font-semibold" style={{ color: "var(--accent-text)" }}>
                                {String(val)}
                              </td>
                            );
                          }
                          if (col === "status" || col === "severity") {
                            const s = String(val ?? "");
                            const tone =
                              s.includes("DELAY") || s === "CRITICAL" || s === "HALTED" || s === "AT_RISK"
                                ? "red"
                                : s === "HIGH" || s.includes("HOLD") || s === "PENDING"
                                  ? "amber"
                                  : s === "OPERATIONAL" || s === "ON_TRACK" || s === "ACTIVE" || s === "RESOLVED"
                                    ? "green"
                                    : "blue";
                            return (
                              <td key={col}>
                                <Badge tone={tone} mono>{s || "—"}</Badge>
                              </td>
                            );
                          }
                          return (
                            <td key={col} className={typeof val === "number" ? "font-mono-num" : "max-w-[260px] truncate"}>
                              {formatCellValue(val)}
                            </td>
                          );
                        })}
                        <td>
                          <div className="flex items-center gap-1.5 whitespace-nowrap">
                            <Button
                              size="xs"
                              variant="primary"
                              onClick={(e) => {
                                e.stopPropagation();
                                void open360Drawer(obj);
                              }}
                            >
                              360° 详情
                            </Button>
                            {onOpenInVertex && (
                              <Button
                                size="xs"
                                icon={<GitBranch size={11} />}
                                onClick={(e) => {
                                  e.stopPropagation();
                                  onOpenInVertex(obj);
                                }}
                              >
                                图谱
                              </Button>
                            )}
                          </div>
                        </td>
                      </tr>
                    );
                  })}
                </tbody>
              </table>
            </div>
          )}
        </Card>
      )}

      {/* View Mode 2: PostGIS Geo Map */}
      {viewMode === "map" && geoField && (
        <GeoMapCanvas
          markers={mapMarkers}
          height={460}
          selectedId={selectedObj?.pk}
          onSelectMarker={(m) => {
            const found = rows.find((r) => r.pk === m.id);
            if (found) void open360Drawer(found);
          }}
          onSpatialFilter={(q) => setSpatialQuery(q)}
          activeSpatialLabel={activeSpatialLabel}
        />
      )}

      {/* View Mode 3: Recharts Aggregation */}
      {viewMode === "aggregate" && (
        <Card>
          <CardHeader
            title={`按属性分组聚合统计 (${currentOT.apiName})`}
            action={
              <Select value={aggField} onChange={(e) => setAggField(e.target.value)} className="h-7 text-[12px]">
                {propOrder.map((k) => (
                  <option key={k} value={k}>分组字段: {k}</option>
                ))}
              </Select>
            }
          />
          <CardBody style={{ height: 340 }}>
            {aggBuckets.length === 0 ? (
              <EmptyState title="当前分组字段无聚合数据" />
            ) : (
              <ResponsiveContainer width="100%" height="100%">
                <BarChart data={aggBuckets} margin={{ top: 10, right: 20, left: 0, bottom: 20 }}>
                  <XAxis dataKey="name" tick={{ fill: "var(--text-muted)", fontSize: 12 }} />
                  <YAxis tick={{ fill: "var(--text-muted)", fontSize: 12 }} />
                  <ReTooltip
                    contentStyle={{
                      background: "var(--bg-surface)",
                      border: "1px solid var(--border-subtle)",
                      borderRadius: 8,
                      fontSize: 12,
                    }}
                  />
                  <Bar dataKey="count" radius={[6, 6, 0, 0]}>
                    {aggBuckets.map((_, idx) => (
                      <Cell key={idx} fill={CHART_COLORS[idx % CHART_COLORS.length]} />
                    ))}
                  </Bar>
                </BarChart>
              </ResponsiveContainer>
            )}
          </CardBody>
        </Card>
      )}

      {/* ====================================================================
          520px SLIDE-OVER OBJECT 360° DRAWER
          ==================================================================== */}
      <Drawer
        open={Boolean(selectedObj)}
        onClose={() => setSelectedObj(null)}
        width={520}
        title={
          selectedObj && (
            <>
              <Badge tone="blue" mono>{selectedObj.type}</Badge>
              <span className="font-mono-num">{selectedObj.pk}</span>
            </>
          )
        }
        subtitle={
          selectedObj &&
          `rid: ${selectedObj.rid} · version: ${selectedObj.version}${(selectedObj.__redacted?.length ?? 0) > 0 ? ` · 已脱敏 ${selectedObj.__redacted?.length} 列` : " · OpenFGA 权限已核验"}`
        }
        footer={
          selectedObj && (
            <>
              {onOpenInVertex && (
                <Button
                  icon={<GitBranch size={13} />}
                  onClick={() => {
                    const obj = selectedObj;
                    setSelectedObj(null);
                    onOpenInVertex(obj);
                  }}
                >
                  在关系图谱中展开
                </Button>
              )}
              <Button variant="primary" onClick={() => setSelectedObj(null)}>
                关闭
              </Button>
            </>
          )
        }
      >
        {selectedObj && (
          <div className="flex flex-col gap-4">
            <SegmentedControl
              value={drawerTab}
              onChange={(t) => {
                setDrawerTab(t);
                if (t === "context" && !contextRes) void loadObjectContext();
              }}
              options={[
                { value: "props", label: "属性与脱敏" },
                { value: "links", label: "关联对象" },
                { value: "actions", label: `执行动作 (${applicableActions.length})` },
                { value: "context", label: "AI 上下文" },
              ]}
            />

            {drawerTab === "props" && (
              <Card className="overflow-hidden">
                <table className="console-table compact">
                  <tbody>
                    {propOrder.map((k) => {
                      const prop = currentOT.properties[k];
                      const isRedacted = (selectedObj.__redacted ?? []).includes(k);
                      const val = k === currentOT.primaryKey ? selectedObj.pk : selectedObj.properties[k];
                      const attObj =
                        prop?.type?.base === "attachment" && val && typeof val === "object"
                          ? (val as { attachmentId?: string; filename?: string })
                          : null;

                      return (
                        <tr key={k}>
                          <td className="w-[155px]" style={{ color: "var(--text-muted)" }}>
                            <div className="font-medium" style={{ color: "var(--text-secondary)" }}>
                              {prop?.displayName || k}
                            </div>
                            <div className="font-mono-num text-[10.5px]">{k}</div>
                          </td>
                          <td>
                            {isRedacted ? (
                              <Badge tone="amber" mono>
                                <Lock size={10} /> [REDACTED · {prop?.sensitivity || "RESTRICTED"}]
                              </Badge>
                            ) : attObj?.attachmentId ? (
                              <Button
                                size="xs"
                                icon={<Download size={11} />}
                                onClick={async () => {
                                  try {
                                    const res = await downloadAttachmentUrl(session, attObj.attachmentId!);
                                    window.open(res.downloadUrl, "_blank", "noopener,noreferrer");
                                  } catch (e) {
                                    toast("附件下载失败", { tone: "danger", detail: (e as Error).message });
                                  }
                                }}
                              >
                                {attObj.filename || attObj.attachmentId}
                              </Button>
                            ) : (
                              <div className="font-mono-num text-[12px] break-all">
                                {formatCellValue(val)}
                                {prop?.sensitivity && prop.sensitivity !== "PUBLIC" && (
                                  <Badge tone={prop.sensitivity === "RESTRICTED" ? "red" : "amber"} mono className="ml-1.5 text-[9.5px] px-1.5 py-0">
                                    {prop.sensitivity}
                                  </Badge>
                                )}
                              </div>
                            )}
                          </td>
                        </tr>
                      );
                    })}
                  </tbody>
                </table>
              </Card>
            )}

            {drawerTab === "links" && (
              <div className="flex flex-col gap-3">
                {linksLoading ? (
                  <div className="py-8 text-center"><Spinner label="正在加载关联拓扑对象..." /></div>
                ) : Object.keys(linkedMap).length === 0 ? (
                  <EmptyState title="暂无关联出边对象" />
                ) : (
                  Object.entries(linkedMap).map(([linkName, items]) => (
                    <Card key={linkName}>
                      <CardHeader title={<span className="font-mono-num">{linkName}</span>} action={<Badge mono>{items.length}</Badge>} />
                      <CardBody className="py-2 flex flex-col gap-1.5">
                        {items.length === 0 ? (
                          <span className="text-[12px]" style={{ color: "var(--text-muted)" }}>无关联实例</span>
                        ) : (
                          items.map((item) => (
                            <div
                              key={item.rid || item.pk}
                              className="flex items-center justify-between gap-2 rounded-md border px-2.5 py-1.5 text-[12px]"
                              style={{ borderColor: "var(--border-subtle)" }}
                            >
                              <div className="flex items-center gap-2 min-w-0">
                                <Badge tone="blue" mono>{item.type}</Badge>
                                <strong className="font-mono-num truncate">{item.pk}</strong>
                              </div>
                              {onOpenInVertex && (
                                <Button size="xs" icon={<ExternalLink size={11} />} onClick={() => onOpenInVertex(item)}>
                                  图谱
                                </Button>
                              )}
                            </div>
                          ))
                        )}
                      </CardBody>
                    </Card>
                  ))
                )}
              </div>
            )}

            {drawerTab === "actions" && (
              <div className="flex flex-col gap-3">
                {applicableActions.length === 0 ? (
                  <EmptyState title="该对象类型暂无绑定的快捷写动作" />
                ) : (
                  <>
                    <div>
                      <FieldLabel>选择动作契约</FieldLabel>
                      <Select
                        value={chosenAction}
                        onChange={(e) => {
                          const nextName = e.target.value;
                          setChosenAction(nextName);
                          const act = ontology.actionTypes[nextName];
                          const prefill: Record<string, string> = {};
                          for (const [pk, param] of Object.entries(act?.parameters ?? {})) {
                            if (param.type.objectType === selectedObj.type) prefill[pk] = selectedObj.pk;
                          }
                          setActionParams(prefill);
                          setActionMsg(null);
                        }}
                        className="w-full"
                      >
                        {applicableActions.map((a) => (
                          <option key={a.apiName} value={a.apiName}>
                            {a.apiName} {a.displayName ? `· ${a.displayName}` : ""}
                          </option>
                        ))}
                      </Select>
                    </div>

                    {chosenAction && ontology.actionTypes[chosenAction] && (
                      <Card style={{ background: "var(--bg-surface-muted)" }}>
                        <CardBody className="flex flex-col gap-3">
                          {(ontology.actionTypes[chosenAction].paramOrder ?? Object.keys(ontology.actionTypes[chosenAction].parameters ?? {})).map((pk) => {
                            const p = ontology.actionTypes[chosenAction].parameters[pk];
                            if (!p) return null;
                            return (
                              <div key={pk}>
                                <FieldLabel required={p.required}>
                                  <span className="font-mono-num">{p.apiName}</span>{" "}
                                  <span className="font-normal opacity-75">
                                    ({p.type.kind === "scalar" ? p.type.base : p.type.objectType})
                                  </span>
                                </FieldLabel>
                                <Input
                                  value={actionParams[pk] ?? ""}
                                  onChange={(e) => setActionParams((prev) => ({ ...prev, [pk]: e.target.value }))}
                                  className="w-full font-mono-num"
                                  placeholder={p.default !== undefined ? String(p.default) : ""}
                                />
                              </div>
                            );
                          })}
                          {actionMsg && <Callout tone={actionMsg.tone}>{actionMsg.text}</Callout>}
                          <div className="flex items-center gap-2 pt-1">
                            <Button loading={actionBusy} className="flex-1" onClick={() => void handleRunAction("validate")}>
                              预校验 (Validate)
                            </Button>
                            <Button variant="primary" icon={<Play size={12} />} loading={actionBusy} className="flex-1" onClick={() => void handleRunAction("apply")}>
                              {session.scenarioId ? "在当前沙箱执行" : "提交执行"}
                            </Button>
                          </div>
                        </CardBody>
                      </Card>
                    )}
                  </>
                )}
              </div>
            )}

            {drawerTab === "context" && (
              <div className="flex flex-col gap-3">
                {contextLoading ? (
                  <div className="py-8 text-center"><Spinner label="正在组装 2 跳上下文与审计摘要..." /></div>
                ) : contextRes ? (
                  <>
                    <div className="flex items-center gap-2 flex-wrap">
                      <Badge tone="blue" mono>{contextRes.nodes.length} 节点</Badge>
                      <Badge tone="green" mono>{contextRes.edges.length} 关联边</Badge>
                      <Badge tone="ai" mono>{contextRes.usedTokens} / {contextRes.maxTokens} tokens</Badge>
                    </div>
                    <div
                      className="rounded-lg border p-3.5 overflow-x-auto"
                      style={{ background: "var(--bg-surface-muted)", borderColor: "var(--border-subtle)" }}
                    >
                      <MarkdownContent content={contextRes.markdown} />
                    </div>
                  </>
                ) : (
                  <Button onClick={() => void loadObjectContext()}>组装 2 跳 AI 上下文</Button>
                )}
              </div>
            )}
          </div>
        )}
      </Drawer>
    </div>
  );
}
