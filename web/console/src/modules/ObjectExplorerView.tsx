import {
  Button,
  ButtonGroup,
  Callout,
  HTMLSelect,
  HTMLTable,
  Icon,
  InputGroup,
  Intent,
  NonIdealState,
  NumericInput,
  Spinner,
  Switch,
  Tab,
  Tabs,
  Tag,
} from "@blueprintjs/core";
import { useCallback, useEffect, useMemo, useState } from "react";
import { Bar, BarChart, Cell, ResponsiveContainer, Tooltip as ReTooltip, XAxis, YAxis } from "recharts";
import {
  aggregateObjects,
  assembleObjectsContext,
  downloadAttachmentUrl,
  executeFunction,
  getLinkedObjects,
  searchByMode,
  searchInterface,
  searchObjectSet,
  searchObjects,
  type SessionConfig,
} from "../api";
import { GeoMapCanvas, type GeoMapMarker, type GeoSpatialQuery } from "../components/GeoMapCanvas";
import type { CompiledOntology, ContextResult, ObjectView } from "../types";

interface FilterPill {
  id: string;
  field: string;
  op: "eq" | "contains" | "gte" | "lte";
  value: string;
}

interface HistogramCard {
  field: string;
  buckets: Array<{ name: string; count: number }>;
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
    const val = coerceFilterVal(p.value, otProps[p.field]?.type?.base);
    clauses.push({ [p.op]: { field: p.field, value: val } });
  }
  if (spatial && geoField) {
    if (spatial.kind === "radius" && spatial.center && spatial.radiusKm) {
      clauses.push({
        withinDistance: {
          field: geoField,
          center: spatial.center,
          distanceMeters: spatial.radiusKm * 1000,
        },
      });
    } else if (spatial.kind === "bbox" && spatial.topLeft && spatial.bottomRight) {
      clauses.push({
        withinBoundingBox: {
          field: geoField,
          topLeft: spatial.topLeft,
          bottomRight: spatial.bottomRight,
        },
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
  if (sev === "CRITICAL" || st === "HALTED" || st === "AT_RISK" || st === "DELAYED") return "#cd4246";
  if (sev === "HIGH" || st === "CONSTRAINED" || st === "CUSTOMS_HOLD") return "#c87619";
  if (st === "REROUTED" || st === "EXPEDITED" || st === "MITIGATING") return "#2d72d2";
  if (st === "OPERATIONAL" || st === "ON_TRACK" || st === "RESOLVED") return "#238551";
  return "#2d72d2";
}

function formatCellValue(v: unknown): string {
  if (v === null || v === undefined) return "—";
  if (typeof v === "object") {
    const o = v as Record<string, unknown>;
    if (typeof o.lat === "number" && typeof o.lon === "number") {
      return `${o.lat.toFixed(2)}, ${o.lon.toFixed(2)}`;
    }
    return JSON.stringify(v);
  }
  return String(v);
}

const CHART_PALETTE = ["#2d72d2", "#1c6e42", "#c87619", "#cd4246", "#7157d9", "#008075"];

export function ObjectExplorerView({ ontology, session, initialObjectType, onOpenInVertex }: ObjectExplorerViewProps) {
  const physicalTypes = useMemo(() => Object.values(ontology.objectTypes ?? {}).filter((o) => !o.virtual), [ontology]);
  const virtualTypes = useMemo(() => Object.values(ontology.objectTypes ?? {}).filter((o) => Boolean(o.virtual)), [ontology]);
  const interfaces = useMemo(() => Object.values(ontology.interfaceTypes ?? {}), [ontology]);

  const [targetKind, setTargetKind] = useState<"object" | "interface">("object");
  const [selectedType, setSelectedType] = useState<string>(initialObjectType || physicalTypes[0]?.apiName || "");
  const [selectedIface, setSelectedIface] = useState<string>(interfaces[0]?.apiName || "");

  // Search, Filter Pills & Histograms
  const [viewMode, setViewMode] = useState<"table" | "map">("table");
  const [searchMode, setSearchMode] = useState<"structured" | "text" | "hybrid">("structured");
  const [textQuery, setTextQuery] = useState("");
  const [pills, setPills] = useState<FilterPill[]>([]);
  const [draftField, setDraftField] = useState("");
  const [draftOp, setDraftOp] = useState<FilterPill["op"]>("eq");
  const [draftValue, setDraftValue] = useState("");
  const [spatialFilter, setSpatialFilter] = useState<GeoSpatialQuery | null>(null);
  const [pivotLabel, setPivotLabel] = useState<string>("");

  const [rows, setRows] = useState<ObjectView[]>([]);
  const [loading, setLoading] = useState(false);
  const [err, setErr] = useState("");
  const [histograms, setHistograms] = useState<HistogramCard[]>([]);

  // Object View 360°
  const [selectedObj, setSelectedObj] = useState<ObjectView | null>(null);
  const [objTab, setObjTab] = useState("properties");
  const [linkedByNav, setLinkedByNav] = useState<Record<string, ObjectView[]>>({});
  const [loadingLinks, setLoadingLinks] = useState(false);

  // Function execution inside Object View
  const [fnName, setFnName] = useState("");
  const [fnOutput, setFnOutput] = useState<unknown>(null);
  const [fnRunning, setFnRunning] = useState(false);
  const [fnErr, setFnErr] = useState("");

  // AIP Subgraph Context
  const [ctxHops, setCtxHops] = useState(2);
  const [ctxTokens, setCtxTokens] = useState(4096);
  const [ctxLogs, setCtxLogs] = useState(true);
  const [ctxResult, setCtxResult] = useState<ContextResult | null>(null);
  const [ctxLoading, setCtxLoading] = useState(false);

  useEffect(() => {
    if (initialObjectType && ontology.objectTypes[initialObjectType]) {
      setTargetKind("object");
      setSelectedType(initialObjectType);
    } else if (!ontology.objectTypes[selectedType]) {
      setSelectedType(physicalTypes[0]?.apiName || "");
    }
    if (!ontology.interfaceTypes?.[selectedIface]) {
      setSelectedIface(interfaces[0]?.apiName || "");
    }
  }, [ontology, initialObjectType, physicalTypes, interfaces, selectedType, selectedIface]);

  const activeOT = targetKind === "object" ? ontology.objectTypes[selectedType] : undefined;
  const activeIF = targetKind === "interface" ? ontology.interfaceTypes?.[selectedIface] : undefined;

  const geoPropName = useMemo(() => {
    if (activeOT) {
      return activeOT.propertyOrder.find((k) => activeOT.properties[k]?.type?.base === "geopoint");
    }
    if (activeIF) {
      return activeIF.propertyOrder.find((k) => activeIF.properties[k]?.type?.base === "geopoint");
    }
    return undefined;
  }, [activeOT, activeIF]);

  const facetFields = useMemo(() => {
    if (!activeOT || activeOT.virtual) return [];
    const candidates = activeOT.propertyOrder.filter((k) => {
      const p = activeOT.properties[k];
      if (!p || p.derived || p.apiName === activeOT.primaryKey) return false;
      if (p.sensitivity === "CONFIDENTIAL" || p.sensitivity === "RESTRICTED") return false;
      return Boolean(p.valueType || p.constraints?.enum?.length || ["status", "severity", "region", "priority", "category", "disruptionType", "transportMode"].includes(p.apiName));
    });
    return candidates.slice(0, 3);
  }, [activeOT]);

  const outgoingLinks = useMemo(() => {
    if (!activeOT) return [];
    const out: Array<{ nav: string; target: string; cardinality: string; virtual?: boolean }> = [];
    for (const lt of Object.values(ontology.linkTypes ?? {})) {
      if (lt.from.objectType === activeOT.apiName) {
        out.push({ nav: lt.from.apiName, target: lt.to.objectType, cardinality: lt.from.cardinality, virtual: Boolean(lt.virtual) });
      }
      if (lt.to.objectType === activeOT.apiName && lt.from.objectType !== activeOT.apiName) {
        out.push({ nav: lt.to.apiName, target: lt.from.objectType, cardinality: lt.to.cardinality, virtual: Boolean(lt.virtual) });
      }
    }
    return out;
  }, [ontology, activeOT]);

  useEffect(() => {
    setPills([]);
    setSpatialFilter(null);
    setPivotLabel("");
    setSelectedObj(null);
    setViewMode("table");
    const firstField = activeOT?.propertyOrder.find((k) => !activeOT.properties[k]?.derived) ?? activeIF?.propertyOrder[0] ?? "";
    setDraftField(firstField);
  }, [targetKind, selectedType, selectedIface, session.ontology]);

  const runQuery = useCallback(async () => {
    setLoading(true);
    setErr("");
    setPivotLabel("");
    try {
      const propsMap = (activeOT?.properties ?? activeIF?.properties ?? {}) as Record<string, { type: { base: string } }>;
      const where = buildWhereClause(pills, spatialFilter, geoPropName, propsMap);

      if (targetKind === "interface" && selectedIface) {
        const res = await searchInterface(session, selectedIface, { where, pageSize: 100 });
        setRows(res.data ?? []);
        setHistograms([]);
        return;
      }

      if (!selectedType) return;
      let page;
      if (searchMode !== "structured" && textQuery.trim()) {
        page = await searchByMode(session, selectedType, searchMode, { query: textQuery.trim(), where, pageSize: 100 });
      } else {
        page = await searchObjects(session, selectedType, { where, pageSize: 100 });
      }
      setRows(page.data ?? []);

      // Load Recharts live distribution histograms via POST /aggregate
      if (facetFields.length > 0) {
        const hists = await Promise.all(
          facetFields.map(async (field) => {
            try {
              const agg = await aggregateObjects(session, selectedType, {
                where,
                groupBy: [field],
                metrics: [{ op: "count", name: "cnt" }],
                limit: 8,
              });
              const buckets = (agg.groups ?? []).map((r) => ({
                name: String(r.group?.[field] ?? "null"),
                count: Number(r.metrics?.cnt ?? 0),
              }));
              return { field, buckets };
            } catch {
              return { field, buckets: [] };
            }
          }),
        );
        setHistograms(hists.filter((h) => h.buckets.length > 0));
      } else {
        setHistograms([]);
      }
    } catch (e) {
      setErr((e as Error).message);
      setRows([]);
    } finally {
      setLoading(false);
    }
  }, [session, targetKind, selectedType, selectedIface, pills, spatialFilter, geoPropName, searchMode, textQuery, activeOT, activeIF, facetFields]);

  useEffect(() => {
    void runQuery();
  }, [runQuery]);

  // Execute Search Around ObjectSet pivot
  const runSearchAround = async (nav: string, targetType: string) => {
    if (!activeOT) return;
    setLoading(true);
    setErr("");
    try {
      const propsMap = activeOT.properties as Record<string, { type: { base: string } }>;
      const where = buildWhereClause(pills, spatialFilter, geoPropName, propsMap);
      const baseDef = where
        ? { filter: { base: { base: { objectType: activeOT.apiName } }, where } }
        : { base: { objectType: activeOT.apiName } };
      const page = await searchObjectSet(session, {
        objectSet: { searchAround: { base: baseDef, link: nav } },
        pageSize: 100,
      });
      setTargetKind("object");
      setSelectedType(targetType);
      setRows(page.data ?? []);
      setPivotLabel(`Search Around: ${activeOT.apiName} → ${nav} (${targetType})`);
    } catch (e) {
      setErr((e as Error).message);
    } finally {
      setLoading(false);
    }
  };

  // Load 360° Linked Objects when an object is selected
  useEffect(() => {
    if (!selectedObj) {
      setLinkedByNav({});
      setCtxResult(null);
      setFnOutput(null);
      return;
    }
    const ot = ontology.objectTypes[selectedObj.type];
    if (!ot) return;
    const navs: string[] = [];
    for (const lt of Object.values(ontology.linkTypes ?? {})) {
      if (lt.from.objectType === ot.apiName) navs.push(lt.from.apiName);
      if (lt.to.objectType === ot.apiName && lt.from.objectType !== ot.apiName) navs.push(lt.to.apiName);
    }
    setLoadingLinks(true);
    Promise.all(
      navs.map(async (nav) => {
        try {
          const p = await getLinkedObjects(session, selectedObj.type, selectedObj.pk, nav, 20);
          return [nav, p.data ?? []] as const;
        } catch {
          return [nav, [] as ObjectView[]] as const;
        }
      }),
    )
      .then((entries) => {
        const next: Record<string, ObjectView[]> = {};
        for (const [k, v] of entries) {
          if (v.length > 0) next[k] = v;
        }
        setLinkedByNav(next);
      })
      .finally(() => setLoadingLinks(false));

    // Pre-select matching FunctionType if one takes this ObjectType
    const matchingFn = Object.values(ontology.functionTypes ?? {}).find((f) =>
      Object.values(f.parameters ?? {}).some((p) => p.type.objectType === selectedObj.type),
    );
    setFnName(matchingFn?.apiName || Object.keys(ontology.functionTypes ?? {})[0] || "");
  }, [selectedObj, ontology, session]);

  const addFilterPill = (field = draftField, op = draftOp, value = draftValue) => {
    if (!field || !value.trim()) return;
    setPills((prev) => [
      ...prev.filter((p) => !(p.field === field && p.op === op && p.value === value.trim())),
      { id: `${field}:${op}:${value}:${Date.now()}`, field, op, value: value.trim() },
    ]);
    setDraftValue("");
  };

  const runSelectedFunction = async () => {
    if (!fnName) return;
    const ft = ontology.functionTypes?.[fnName];
    if (!ft) return;
    setFnRunning(true);
    setFnErr("");
    setFnOutput(null);
    try {
      const params: Record<string, unknown> = {};
      for (const pn of ft.paramOrder) {
        const p = ft.parameters[pn];
        if (p.type.kind === "objectRef" && selectedObj && p.type.objectType === selectedObj.type) {
          params[pn] = selectedObj.pk;
        } else if (p.default !== undefined) {
          params[pn] = p.default;
        }
      }
      const res = await executeFunction(session, fnName, params);
      setFnOutput(res.output);
    } catch (e) {
      setFnErr((e as Error).message);
    } finally {
      setFnRunning(false);
    }
  };

  const runContextPackager = async () => {
    if (!selectedObj) return;
    setCtxLoading(true);
    try {
      const res = await assembleObjectsContext(session, {
        seeds: [{ type: selectedObj.type, pk: selectedObj.pk }],
        maxHops: ctxHops,
        maxTokens: ctxTokens,
        includeLogs: ctxLogs,
        includeAttachments: false,
      });
      setCtxResult(res);
    } catch (e) {
      setErr((e as Error).message);
    } finally {
      setCtxLoading(false);
    }
  };

  const visibleColumns = useMemo(() => {
    if (activeOT) return activeOT.propertyOrder.slice(0, 7);
    if (activeIF) return activeIF.propertyOrder.slice(0, 6);
    return rows[0] ? Object.keys(rows[0].properties).slice(0, 6) : [];
  }, [activeOT, activeIF, rows]);

  const mapMarkers: GeoMapMarker[] = useMemo(() => {
    if (!geoPropName) return [];
    return rows
      .map((obj) => {
        const g = extractGeo(obj.properties, geoPropName);
        if (!g) return null;
        const ot = ontology.objectTypes[obj.type];
        const title = String(obj.properties[ot?.titleProperty ?? ""] ?? obj.pk);
        return {
          id: obj.pk,
          objectType: obj.type,
          label: title,
          sublabel: obj.properties.city ? `${obj.properties.city}, ${obj.properties.country ?? ""}` : undefined,
          lat: g.lat,
          lon: g.lon,
          color: markerColorFor(obj),
          status: String(obj.properties.status ?? obj.properties.severity ?? ""),
          selected: selectedObj?.pk === obj.pk && selectedObj?.type === obj.type,
        } as GeoMapMarker;
      })
      .filter((x): x is GeoMapMarker => x !== null);
  }, [rows, geoPropName, ontology, selectedObj]);

  const spatialLabel = spatialFilter
    ? spatialFilter.kind === "radius"
      ? `ST_DWithin(${spatialFilter.center?.lat}, ${spatialFilter.center?.lon}, ${spatialFilter.radiusKm}km)`
      : `ST_MakeEnvelope([${spatialFilter.topLeft?.lat},${spatialFilter.topLeft?.lon}]..[${spatialFilter.bottomRight?.lat},${spatialFilter.bottomRight?.lon}])`
    : undefined;

  return (
    <div className="pane-layout">
      {/* Main Exploration Column */}
      <div className="pane-content-flush">
        {/* Palantir Object Explorer Top Search & Filter Bar */}
        <div className="f-filter-bar">
          <ButtonGroup>
            <Button
              small
              active={targetKind === "object"}
              onClick={() => setTargetKind("object")}
              icon="cube"
            >
              Object Type
            </Button>
            {interfaces.length > 0 && (
              <Button
                small
                active={targetKind === "interface"}
                onClick={() => setTargetKind("interface")}
                icon="layers"
              >
                Interface
              </Button>
            )}
          </ButtonGroup>

          {targetKind === "object" ? (
            <HTMLSelect
              value={selectedType}
              onChange={(e) => setSelectedType(e.target.value)}
              style={{ fontWeight: 600 }}
            >
              <optgroup label="Object Types">
                {physicalTypes.map((o) => (
                  <option key={o.apiName} value={o.apiName}>
                    {o.displayName || o.apiName} ({o.apiName})
                  </option>
                ))}
              </optgroup>
              {virtualTypes.length > 0 && (
                <optgroup label="Virtual [Log] Audit Types">
                  {virtualTypes.map((o) => (
                    <option key={o.apiName} value={o.apiName}>
                      [Log] {o.apiName}
                    </option>
                  ))}
                </optgroup>
              )}
            </HTMLSelect>
          ) : (
            <HTMLSelect
              value={selectedIface}
              onChange={(e) => setSelectedIface(e.target.value)}
              style={{ fontWeight: 600 }}
            >
              {interfaces.map((inf) => (
                <option key={inf.apiName} value={inf.apiName}>
                  @{inf.apiName} ({inf.displayName || inf.apiName})
                </option>
              ))}
            </HTMLSelect>
          )}

          <div style={{ display: "flex", alignItems: "center", gap: 4 }}>
            <HTMLSelect value={draftField} onChange={(e) => setDraftField(e.target.value)}>
              {(activeOT?.propertyOrder ?? activeIF?.propertyOrder ?? []).map((k) => (
                <option key={k} value={k}>
                  {k}
                </option>
              ))}
            </HTMLSelect>
            <HTMLSelect value={draftOp} onChange={(e) => setDraftOp(e.target.value as FilterPill["op"])}>
              <option value="eq">=</option>
              <option value="contains">contains</option>
              <option value="gte">&gt;=</option>
              <option value="lte">&lt;=</option>
            </HTMLSelect>
            <InputGroup
              small
              placeholder="Filter value…"
              value={draftValue}
              onChange={(e) => setDraftValue(e.target.value)}
              onKeyDown={(e) => e.key === "Enter" && addFilterPill()}
              style={{ width: 145 }}
            />
            <Button small icon="plus" intent={Intent.PRIMARY} onClick={() => addFilterPill()}>
              Add Filter
            </Button>
          </div>

          <div style={{ marginLeft: "auto", display: "flex", alignItems: "center", gap: 6 }}>
            {activeOT?.search?.enabled && (
              <div style={{ display: "flex", gap: 4 }}>
                <HTMLSelect value={searchMode} onChange={(e) => setSearchMode(e.target.value as any)}>
                  <option value="structured">SQL</option>
                  <option value="text">Text</option>
                  <option value="hybrid">Hybrid</option>
                </HTMLSelect>
                {searchMode !== "structured" && (
                  <InputGroup
                    small
                    placeholder="Full-text / hybrid query…"
                    value={textQuery}
                    onChange={(e) => setTextQuery(e.target.value)}
                    onKeyDown={(e) => e.key === "Enter" && void runQuery()}
                  />
                )}
              </div>
            )}

            <ButtonGroup>
              <Button small icon="th" active={viewMode === "table"} onClick={() => setViewMode("table")}>
                Table
              </Button>
              {geoPropName && (
                <Button small icon="map" active={viewMode === "map"} onClick={() => setViewMode("map")}>
                  PostGIS Map
                </Button>
              )}
            </ButtonGroup>

            <Button small minimal icon="refresh" loading={loading} onClick={() => void runQuery()} />
          </div>
        </div>

        {/* Active Filter Pills & Search Around Pivot Bar */}
        {(pills.length > 0 || spatialLabel || pivotLabel || outgoingLinks.length > 0) && (
          <div
            style={{
              padding: "6px 14px",
              background: "#fafbfc",
              borderBottom: "1px solid #e5e8eb",
              display: "flex",
              alignItems: "center",
              justifyContent: "space-between",
              flexWrap: "wrap",
              gap: 8,
            }}
          >
            <div style={{ display: "flex", alignItems: "center", gap: 6, flexWrap: "wrap" }}>
              <Tag minimal style={{ fontWeight: 600 }}>
                {rows.length} objects
              </Tag>
              {pivotLabel && (
                <Tag intent={Intent.PRIMARY} onRemove={() => void runQuery()}>
                  {pivotLabel}
                </Tag>
              )}
              {pills.map((p) => (
                <Tag
                  key={p.id}
                  intent={Intent.PRIMARY}
                  minimal
                  onRemove={() => setPills((prev) => prev.filter((x) => x.id !== p.id))}
                >
                  {p.field} {p.op} &quot;{p.value}&quot;
                </Tag>
              ))}
              {spatialLabel && (
                <Tag intent={Intent.SUCCESS} minimal onRemove={() => setSpatialFilter(null)}>
                  {spatialLabel}
                </Tag>
              )}
              {(pills.length > 0 || spatialFilter) && (
                <Button
                  small
                  minimal
                  onClick={() => {
                    setPills([]);
                    setSpatialFilter(null);
                  }}
                >
                  Clear all
                </Button>
              )}
            </div>

            {targetKind === "object" && outgoingLinks.length > 0 && (
              <div style={{ display: "flex", alignItems: "center", gap: 4, flexWrap: "wrap" }}>
                <span className="f-muted" style={{ fontSize: 11, fontWeight: 600 }}>
                  Search Around:
                </span>
                {outgoingLinks.slice(0, 5).map((lk) => (
                  <Button
                    key={lk.nav}
                    small
                    minimal
                    outlined
                    icon="arrow-right"
                    onClick={() => void runSearchAround(lk.nav, lk.target)}
                    style={{ fontSize: 11 }}
                  >
                    {lk.nav} ({lk.target})
                  </Button>
                ))}
              </div>
            )}
          </div>
        )}

        {/* Scrollable Exploration Canvas */}
        <div className="pane-content">
          {err && (
            <Callout intent={Intent.DANGER} style={{ marginBottom: 10 }}>
              {err}
            </Callout>
          )}

          {/* Palantir Object Explorer Filter Distribution Histograms (Recharts) */}
          {histograms.length > 0 && (
            <div className="f-histogram-grid">
              {histograms.map((h) => (
                <div key={h.field} className="f-panel" style={{ padding: "10px 12px", marginBottom: 0 }}>
                  <div style={{ display: "flex", justifyContent: "space-between", alignItems: "center", marginBottom: 6 }}>
                    <span style={{ fontWeight: 600, fontSize: 12 }}>
                      <Icon icon="chart" size={12} color="#2d72d2" style={{ marginRight: 5 }} />
                      {h.field} distribution
                    </span>
                    <span className="f-muted" style={{ fontSize: 10.5 }}>
                      Click bar to filter
                    </span>
                  </div>
                  <div style={{ width: "100%", height: 115 }}>
                    <ResponsiveContainer width="100%" height="100%">
                      <BarChart data={h.buckets} margin={{ top: 4, right: 6, left: -22, bottom: 0 }}>
                        <XAxis dataKey="name" tick={{ fontSize: 10 }} interval={0} />
                        <YAxis allowDecimals={false} tick={{ fontSize: 10 }} />
                        <ReTooltip contentStyle={{ fontSize: 11.5, padding: "4px 8px" }} />
                        <Bar
                          dataKey="count"
                          radius={[2, 2, 0, 0]}
                          cursor="pointer"
                          onClick={(entry) => {
                            if (entry && entry.name && entry.name !== "null") {
                              addFilterPill(h.field, "eq", String(entry.name));
                            }
                          }}
                        >
                          {h.buckets.map((b, idx) => (
                            <Cell key={b.name} fill={CHART_PALETTE[idx % CHART_PALETTE.length]} />
                          ))}
                        </Bar>
                      </BarChart>
                    </ResponsiveContainer>
                  </div>
                </div>
              ))}
            </div>
          )}

          {/* PostGIS Map View vs Dense Object Table */}
          {viewMode === "map" && geoPropName ? (
            <GeoMapCanvas
              markers={mapMarkers}
              height={460}
              selectedId={selectedObj?.pk}
              activeSpatialLabel={spatialLabel}
              onSpatialFilter={(q) => setSpatialFilter(q)}
              onSelectMarker={(m) => {
                const found = rows.find((r) => r.pk === m.id && r.type === m.objectType);
                if (found) setSelectedObj(found);
              }}
            />
          ) : loading ? (
            <div style={{ padding: 40, textAlign: "center" }}>
              <Spinner size={28} />
            </div>
          ) : rows.length === 0 ? (
            <NonIdealState
              icon="search"
              title="No matching objects"
              description="Adjust filters or switch ontology to inspect live objects."
            />
          ) : (
            <div className="f-table-wrap">
              <HTMLTable compact striped interactive>
                <thead>
                  <tr>
                    {targetKind === "interface" && <th>Type</th>}
                    <th>PK</th>
                    {visibleColumns.map((col) => {
                      const isDerived = Boolean(activeOT?.properties[col]?.derived);
                      return (
                        <th key={col}>
                          {col}
                          {isDerived && (
                            <Tag minimal intent={Intent.PRIMARY} style={{ marginLeft: 4, fontSize: 9 }}>
                              derived
                            </Tag>
                          )}
                        </th>
                      );
                    })}
                    <th>Ver</th>
                  </tr>
                </thead>
                <tbody>
                  {rows.map((obj) => {
                    const isSel = selectedObj?.type === obj.type && selectedObj?.pk === obj.pk;
                    const redacted = new Set(obj.__redacted ?? []);
                    return (
                      <tr
                        key={`${obj.type}:${obj.pk}`}
                        onClick={() => setSelectedObj(obj)}
                        style={{ background: isSel ? "#ebf3fc" : undefined }}
                      >
                        {targetKind === "interface" && (
                          <td>
                            <Tag minimal>{obj.type}</Tag>
                          </td>
                        )}
                        <td className="f-mono" style={{ fontWeight: 600, color: "#2d72d2" }}>
                          {obj.pk}
                        </td>
                        {visibleColumns.map((col) => (
                          <td key={col}>
                            {redacted.has(col) ? (
                              <Tag minimal intent={Intent.WARNING} icon="lock" style={{ fontSize: 10.5 }}>
                                REDACTED
                              </Tag>
                            ) : (
                              formatCellValue(obj.properties[col])
                            )}
                          </td>
                        ))}
                        <td className="f-mono">v{obj.version}</td>
                      </tr>
                    );
                  })}
                </tbody>
              </HTMLTable>
            </div>
          )}
        </div>
      </div>

      {/* Palantir Object View 360° Right Inspector */}
      {selectedObj && (
        <aside className="pane-inspector">
          <div style={{ padding: "12px 14px", borderBottom: "1px solid #d3d8de", background: "#f6f7f9" }}>
            <div style={{ display: "flex", justifyContent: "space-between", alignItems: "flex-start", gap: 8 }}>
              <div>
                <div style={{ display: "flex", alignItems: "center", gap: 6 }}>
                  <Tag intent={Intent.PRIMARY} style={{ fontSize: 10.5 }}>
                    {selectedObj.type}
                  </Tag>
                  <span className="f-mono" style={{ fontWeight: 700, fontSize: 13 }}>
                    {selectedObj.pk}
                  </span>
                  <Tag minimal style={{ fontSize: 10 }}>
                    v{selectedObj.version}
                  </Tag>
                </div>
                <div style={{ fontWeight: 600, fontSize: 14, marginTop: 4 }}>
                  {String(
                    selectedObj.properties[ontology.objectTypes[selectedObj.type]?.titleProperty ?? ""] ?? selectedObj.pk,
                  )}
                </div>
                <div className="f-mono f-muted" style={{ fontSize: 10.5, marginTop: 2 }}>
                  {selectedObj.rid}
                </div>
              </div>
              <Button small minimal icon="cross" onClick={() => setSelectedObj(null)} />
            </div>

            <div style={{ display: "flex", gap: 6, marginTop: 8 }}>
              {onOpenInVertex && (
                <Button small intent={Intent.PRIMARY} icon="graph" onClick={() => onOpenInVertex(selectedObj)}>
                  Open in Vertex Graph
                </Button>
              )}
              <Button small outlined icon="flows" onClick={() => setObjTab("context")}>
                AIP Context
              </Button>
            </div>
          </div>

          <div style={{ padding: "10px 14px", flex: 1, overflowY: "auto" }}>
            <Tabs id="object-360-tabs" selectedTabId={objTab} onChange={(id) => setObjTab(String(id))}>
              <Tab
                id="properties"
                title="Properties"
                panel={
                  <div className="f-prop-grid">
                    {(ontology.objectTypes[selectedObj.type]?.propertyOrder ?? Object.keys(selectedObj.properties)).map(
                      (k) => {
                        const propMeta = ontology.objectTypes[selectedObj.type]?.properties[k];
                        const isRedacted = (selectedObj.__redacted ?? []).includes(k);
                        const val = selectedObj.properties[k];
                        return (
                          <div key={k} style={{ display: "contents" }}>
                            <div className="f-prop-key" title={k}>
                              {k}
                              {propMeta?.derived && (
                                <Tag minimal intent={Intent.PRIMARY} style={{ marginLeft: 4, fontSize: 9 }}>
                                  derived
                                </Tag>
                              )}
                            </div>
                            <div>
                              {isRedacted ? (
                                <Tag minimal intent={Intent.WARNING} icon="lock">
                                  REDACTED ({propMeta?.sensitivity})
                                </Tag>
                              ) : propMeta?.type?.base === "attachment" && typeof val === "string" && val ? (
                                <Button
                                  small
                                  minimal
                                  icon="download"
                                  onClick={() =>
                                    void downloadAttachmentUrl(session, val).then((r) => window.open(r.downloadUrl, "_blank"))
                                  }
                                >
                                  {val}
                                </Button>
                              ) : val && typeof val === "object" ? (
                                <pre className="f-code-box" style={{ padding: "6px 8px", maxHeight: 140 }}>
                                  {JSON.stringify(val, null, 2)}
                                </pre>
                              ) : (
                                <span className="f-mono">{val === null || val === undefined ? "—" : String(val)}</span>
                              )}
                            </div>
                          </div>
                        );
                      },
                    )}
                  </div>
                }
              />

              <Tab
                id="links"
                title={`Links (${Object.values(linkedByNav).reduce((a, b) => a + b.length, 0)})`}
                panel={
                  loadingLinks ? (
                    <Spinner size={20} />
                  ) : Object.keys(linkedByNav).length === 0 ? (
                    <div className="f-muted">No linked objects found.</div>
                  ) : (
                    <div style={{ display: "flex", flexDirection: "column", gap: 10 }}>
                      {Object.entries(linkedByNav).map(([nav, list]) => (
                        <div key={nav}>
                          <div style={{ fontWeight: 600, fontSize: 11.5, marginBottom: 4 }}>
                            <Icon icon="link" size={11} style={{ marginRight: 4 }} />
                            {nav} ({list.length})
                          </div>
                          {list.map((child) => (
                            <button
                              key={`${child.type}:${child.pk}`}
                              type="button"
                              className="f-list-item"
                              style={{ border: "1px solid #e5e8eb", borderRadius: 3, marginBottom: 4 }}
                              onClick={() => setSelectedObj(child)}
                            >
                              <div style={{ display: "flex", justifyContent: "space-between" }}>
                                <span className="f-mono" style={{ fontWeight: 600, color: "#2d72d2" }}>
                                  {child.pk}
                                </span>
                                <Tag minimal style={{ fontSize: 10 }}>
                                  {child.type}
                                </Tag>
                              </div>
                              <span className="f-muted" style={{ fontSize: 11 }}>
                                {String(
                                  child.properties[ontology.objectTypes[child.type]?.titleProperty ?? ""] ??
                                    child.properties.actionType ??
                                    child.pk,
                                )}
                              </span>
                            </button>
                          ))}
                        </div>
                      ))}
                    </div>
                  )
                }
              />

              <Tab
                id="functions"
                title="Functions"
                panel={
                  Object.keys(ontology.functionTypes ?? {}).length === 0 ? (
                    <div className="f-muted">No FunctionTypes defined on this ontology.</div>
                  ) : (
                    <div style={{ display: "flex", flexDirection: "column", gap: 8 }}>
                      <HTMLSelect fill value={fnName} onChange={(e) => setFnName(e.target.value)}>
                        {Object.values(ontology.functionTypes ?? {}).map((f) => (
                          <option key={f.apiName} value={f.apiName}>
                            {f.displayName || f.apiName} ({f.apiName})
                          </option>
                        ))}
                      </HTMLSelect>
                      <Button
                        small
                        intent={Intent.PRIMARY}
                        icon="play"
                        loading={fnRunning}
                        onClick={() => void runSelectedFunction()}
                      >
                        Execute Function (Scenario-Aware)
                      </Button>
                      {fnErr && <Callout intent={Intent.DANGER}>{fnErr}</Callout>}
                      {fnOutput !== null && (
                        <pre className="f-code-box">{JSON.stringify(fnOutput, null, 2)}</pre>
                      )}
                    </div>
                  )
                }
              />

              <Tab
                id="context"
                title="AIP Context"
                panel={
                  <div style={{ display: "flex", flexDirection: "column", gap: 8 }}>
                    <div className="f-muted" style={{ fontSize: 11.5 }}>
                      Deterministic subgraph packaging via <code>POST /objects/context</code> (permission-filtered &amp;
                      redacted).
                    </div>
                    <div style={{ display: "flex", gap: 8, alignItems: "center" }}>
                      <label style={{ fontSize: 11.5 }}>
                        Max Hops
                        <NumericInput
                          size="small"
                          min={0}
                          max={3}
                          value={ctxHops}
                          onValueChange={(v) => Number.isFinite(v) && setCtxHops(v)}
                          style={{ width: 65 }}
                        />
                      </label>
                      <label style={{ fontSize: 11.5 }}>
                        Token Budget
                        <NumericInput
                          size="small"
                          min={256}
                          max={32000}
                          stepSize={512}
                          majorStepSize={2048}
                          value={ctxTokens}
                          onValueChange={(v) => Number.isFinite(v) && setCtxTokens(v)}
                          style={{ width: 95 }}
                        />
                      </label>
                    </div>
                    <Switch
                      checked={ctxLogs}
                      label="Include virtual [Log] history"
                      onChange={(e) => setCtxLogs(e.currentTarget.checked)}
                    />
                    <Button
                      small
                      intent={Intent.PRIMARY}
                      icon="cube-add"
                      loading={ctxLoading}
                      onClick={() => void runContextPackager()}
                    >
                      Assemble Deterministic Context
                    </Button>
                    {ctxResult && (
                      <>
                        <div style={{ display: "flex", gap: 6, flexWrap: "wrap" }}>
                          <Tag minimal intent={Intent.PRIMARY}>
                            {ctxResult.nodes.length} nodes
                          </Tag>
                          <Tag minimal>{ctxResult.edges.length} edges</Tag>
                          <Tag minimal intent={ctxResult.truncated ? Intent.WARNING : Intent.SUCCESS}>
                            ~{ctxResult.usedTokens} / {ctxResult.maxTokens} tokens{ctxResult.truncated ? " (truncated)" : ""}
                          </Tag>
                        </div>
                        <pre className="f-code-box">{JSON.stringify(ctxResult, null, 2)}</pre>
                      </>
                    )}
                  </div>
                }
              />
            </Tabs>
          </div>
        </aside>
      )}
    </div>
  );
}
