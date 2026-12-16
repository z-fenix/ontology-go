import { useCallback, useEffect, useMemo, useState } from "react";
import {
  aggregateInterface,
  aggregateObjects,
  assembleObjectsContext,
  downloadAttachmentUrl,
  executeFunction,
  getLinkedObjects,
  searchByMode,
  searchInterface,
  searchObjects,
  type SessionConfig,
} from "../api";
import type {
  AggregateResult,
  CompiledOntology,
  ContextResult,
  FunctionType,
  ObjectType,
  ObjectView,
  Property,
} from "../types";

interface Props {
  ontology: CompiledOntology;
  session: SessionConfig;
}

interface GraphEdge {
  fromKey: string;
  toKey: string;
  label: string;
}

function nodeKey(o: { type: string; pk: string }): string {
  return `${o.type}:${o.pk}`;
}

function collectFilterFields(props: Record<string, Property>, order: string[]): string[] {
  const out: string[] = [];
  const walk = (prefix: string, fields?: Record<string, import("../types").StructField>) => {
    if (!fields) return;
    for (const [k, sf] of Object.entries(fields)) {
      const path = `${prefix}.${k}`;
      out.push(path);
      if (sf.type.base === "struct" && sf.fields) walk(path, sf.fields);
    }
  };
  for (const pn of order) {
    const p = props[pn];
    if (!p || p.type.base === "vector") continue;
    out.push(pn);
    if (p.type.base === "struct" && p.fields) walk(pn, p.fields);
  }
  return out;
}

export function ExplorerView({ ontology, session }: Props) {
  const objectNames = useMemo(
    () => Object.keys(ontology.objectTypes ?? {}).sort((a, b) => a.localeCompare(b)),
    [ontology],
  );
  const ifaceNames = useMemo(
    () => Object.keys(ontology.interfaceTypes ?? {}).sort((a, b) => a.localeCompare(b)),
    [ontology],
  );
  const fnList = useMemo(
    () => Object.values(ontology.functionTypes ?? {}).sort((a, b) => a.apiName.localeCompare(b.apiName)),
    [ontology],
  );

  const [targetKind, setTargetKind] = useState<"object" | "interface" | "function">("object");
  const [targetName, setTargetName] = useState<string>(objectNames[0] ?? "");

  // Filter & Search state
  const [searchMode, setSearchMode] = useState<"structured" | "text" | "semantic" | "hybrid">("structured");
  const [keyword, setKeyword] = useState<string>("");
  const [filterField, setFilterField] = useState<string>("");
  const [filterOp, setFilterOp] = useState<string>("eq");
  const [filterVal, setFilterVal] = useState<string>("");
  const [geoRadiusM, setGeoRadiusM] = useState<number>(5000);
  const [sortField, setSortField] = useState<string>("");
  const [sortDir, setSortDir] = useState<"asc" | "desc">("asc");

  const [items, setItems] = useState<ObjectView[]>([]);
  const [nextToken, setNextToken] = useState<string | undefined>();
  const [visibility, setVisibility] = useState<string>("");
  const [loading, setLoading] = useState(false);
  const [err, setErr] = useState<string>("");

  // Aggregation state
  const [groupByField, setGroupByField] = useState<string>("");
  const [metricOp, setMetricOp] = useState<string>("count");
  const [metricField, setMetricField] = useState<string>("");
  const [aggResult, setAggResult] = useState<AggregateResult | null>(null);

  // 360° Inspector + Multi-hop Graph + Context Packager
  const [selected, setSelected] = useState<ObjectView | null>(null);
  const [detailTab, setDetailTab] = useState<"props" | "graph" | "context">("props");
  const [graphNodes, setGraphNodes] = useState<Record<string, ObjectView>>({});
  const [graphEdges, setGraphEdges] = useState<GraphEdge[]>([]);
  const [ctxHops, setCtxHops] = useState<number>(1);
  const [ctxTokens, setCtxTokens] = useState<number>(2000);
  const [ctxPack, setCtxPack] = useState<ContextResult | null>(null);

  // Function runner state
  const [selectedFn, setSelectedFn] = useState<string>(fnList[0]?.apiName ?? "");
  const [fnInputs, setFnInputs] = useState<Record<string, string>>({});
  const [fnOutput, setFnOutput] = useState<unknown>(undefined);

  useEffect(() => {
    if (targetKind === "object" && !ontology.objectTypes?.[targetName] && objectNames.length > 0) {
      setTargetName(objectNames[0]);
    } else if (targetKind === "interface" && !ontology.interfaceTypes?.[targetName] && ifaceNames.length > 0) {
      setTargetName(ifaceNames[0]);
    }
  }, [targetKind, targetName, ontology, objectNames, ifaceNames]);

  const activeOT: ObjectType | undefined = targetKind === "object" ? ontology.objectTypes?.[targetName] : undefined;
  const activeIF = targetKind === "interface" ? ontology.interfaceTypes?.[targetName] : undefined;

  const availableFields = useMemo(() => {
    if (activeOT) return collectFilterFields(activeOT.properties, activeOT.propertyOrder ?? Object.keys(activeOT.properties));
    if (activeIF) return collectFilterFields(activeIF.properties, activeIF.propertyOrder ?? Object.keys(activeIF.properties));
    return [];
  }, [activeOT, activeIF]);

  const buildWhere = useCallback((): Record<string, unknown> | undefined => {
    if (!filterField) return undefined;
    if (filterOp === "isNull") return { isNull: { field: filterField } };
    if (filterOp === "withinDistance") {
      const [latStr, lonStr] = filterVal.split(",").map((s) => s.trim());
      const lat = Number(latStr);
      const lon = Number(lonStr);
      if (Number.isFinite(lat) && Number.isFinite(lon)) {
        return { withinDistance: { field: filterField, center: { lat, lon }, distanceMeters: geoRadiusM } };
      }
      return undefined;
    }
    if (!filterVal.trim()) return undefined;
    if (filterOp === "in") {
      return { in: { field: filterField, values: filterVal.split(",").map((s) => coerceScalar(s.trim())) } };
    }
    return { [filterOp]: { field: filterField, value: coerceScalar(filterVal.trim()) } };
  }, [filterField, filterOp, filterVal, geoRadiusM]);

  const runSearch = useCallback(
    async (pageToken?: string) => {
      if (targetKind === "function" || !targetName) return;
      setLoading(true);
      setErr("");
      try {
        const where = buildWhere();
        const orderBy = sortField ? [{ field: sortField, direction: sortDir }] : undefined;
        let page;
        if (targetKind === "interface") {
          page = await searchInterface(session, targetName, { where, orderBy, pageSize: 25, pageToken });
        } else if (searchMode !== "structured") {
          page = await searchByMode(session, targetName, searchMode, { query: keyword, where, pageSize: 20, k: 20 });
        } else {
          page = await searchObjects(session, targetName, { where, orderBy, pageSize: 25, pageToken });
        }
        setItems((prev) => (pageToken ? [...prev, ...(page.data ?? [])] : page.data ?? []));
        setNextToken(page.nextPageToken);
        setVisibility(page.visibility ?? "");
        if (!pageToken && (page.data?.length ?? 0) > 0) {
          selectObject(page.data[0]);
        }
      } catch (e) {
        setErr((e as Error).message);
      } finally {
        setLoading(false);
      }
    },
    [targetKind, targetName, searchMode, keyword, sortField, sortDir, buildWhere, session],
  );

  const runAggregate = useCallback(async () => {
    if (targetKind === "function" || !targetName) return;
    setErr("");
    try {
      const where = buildWhere();
      const groupBy = groupByField ? [groupByField] : undefined;
      const metrics = metricOp === "count" ? [{ op: "count" }] : [{ op: metricOp, field: metricField }];
      const res =
        targetKind === "interface"
          ? await aggregateInterface(session, targetName, { where, groupBy, metrics, limit: 20 })
          : await aggregateObjects(session, targetName, { where, groupBy, metrics, limit: 20 });
      setAggResult(res);
    } catch (e) {
      setErr((e as Error).message);
    }
  }, [targetKind, targetName, groupByField, metricOp, metricField, buildWhere, session]);

  useEffect(() => {
    if (targetKind !== "function" && targetName) {
      void runSearch();
      void runAggregate();
    }
  }, [targetKind, targetName, session.ontology, session.scenarioId]);

  const selectObject = (obj: ObjectView) => {
    setSelected(obj);
    setGraphNodes({ [nodeKey(obj)]: obj });
    setGraphEdges([]);
    setCtxPack(null);
  };

  // Discover navigations available on a concrete ObjectType.
  const navigationsFor = useCallback(
    (typeName: string): Array<{ nav: string; target: string; virtual: boolean }> => {
      const out: Array<{ nav: string; target: string; virtual: boolean }> = [];
      for (const lt of Object.values(ontology.linkTypes ?? {})) {
        if (lt.from.objectType === typeName) {
          out.push({ nav: lt.from.apiName, target: lt.to.objectType, virtual: Boolean(lt.virtual) });
        }
        if (lt.to.objectType === typeName) {
          out.push({ nav: lt.to.apiName, target: lt.from.objectType, virtual: Boolean(lt.virtual) });
        }
      }
      return out.sort((a, b) => a.nav.localeCompare(b.nav));
    },
    [ontology],
  );

  const expandNeighbors = async (center: ObjectView, navFilter?: string) => {
    const navs = navigationsFor(center.type).filter((n) => !n.virtual && (!navFilter || n.nav === navFilter));
    const newNodes: Record<string, ObjectView> = { ...graphNodes, [nodeKey(center)]: center };
    const newEdges: GraphEdge[] = [...graphEdges];
    const edgeSeen = new Set(newEdges.map((e) => `${e.fromKey}|${e.label}|${e.toKey}`));
    for (const n of navs) {
      try {
        const page = await getLinkedObjects(session, center.type, center.pk, n.nav, 10);
        for (const target of page.data ?? []) {
          const fk = nodeKey(center);
          const tk = nodeKey(target);
          newNodes[tk] = target;
          const ek = `${fk}|${n.nav}|${tk}`;
          if (!edgeSeen.has(ek)) {
            edgeSeen.add(ek);
            newEdges.push({ fromKey: fk, toKey: tk, label: n.nav });
          }
        }
      } catch (e) {
        setErr((e as Error).message);
      }
    }
    setGraphNodes(newNodes);
    setGraphEdges(newEdges);
  };

  const loadContextPack = async () => {
    if (!selected) return;
    setErr("");
    try {
      const pack = await assembleObjectsContext(session, {
        seeds: [{ type: selected.type, pk: selected.pk }],
        maxHops: ctxHops,
        maxTokens: ctxTokens,
        includeLogs: true,
        includeAttachments: true,
      });
      setCtxPack(pack);
    } catch (e) {
      setErr((e as Error).message);
    }
  };

  const handleDownloadAttachment = async (attId: string) => {
    try {
      const dl = await downloadAttachmentUrl(session, attId);
      window.open(dl.downloadUrl, "_blank", "noopener,noreferrer");
    } catch (e) {
      setErr((e as Error).message);
    }
  };

  const runFunction = async (ft: FunctionType) => {
    setErr("");
    try {
      const params: Record<string, unknown> = {};
      for (const pn of ft.paramOrder ?? Object.keys(ft.parameters)) {
        const raw = fnInputs[pn];
        if (raw === undefined || raw.trim() === "") continue;
        const fp = ft.parameters[pn];
        if (fp.type.kind === "objectSet" || fp.type.kind === "objectRefList" || fp.type.value?.base === "struct" || fp.type.value?.base === "geopoint" || fp.type.value?.base === "array") {
          params[pn] = JSON.parse(raw);
        } else {
          params[pn] = coerceScalar(raw.trim());
        }
      }
      const res = await executeFunction(session, ft.apiName, params);
      setFnOutput(res);
    } catch (e) {
      setErr((e as Error).message);
    }
  };

  const graphNodeList = Object.values(graphNodes);

  return (
    <div className="module-layout">
      <div className="subbar">
        <div className="pill-tabs">
          <button className={targetKind === "object" ? "active" : ""} onClick={() => setTargetKind("object")}>
            对象类型探索 ({objectNames.length})
          </button>
          {ifaceNames.length > 0 && (
            <button className={targetKind === "interface" ? "active" : ""} onClick={() => setTargetKind("interface")}>
              多态接口查询 ({ifaceNames.length})
            </button>
          )}
          <button className={targetKind === "function" ? "active" : ""} onClick={() => setTargetKind("function")}>
            只读 FunctionType 计算 ({fnList.length})
          </button>
        </div>

        {targetKind !== "function" && (
          <div className="inline-controls">
            <select
              value={targetName}
              onChange={(e) => {
                setTargetName(e.target.value);
                setFilterField("");
                setSortField("");
                setGroupByField("");
              }}
            >
              {(targetKind === "object" ? objectNames : ifaceNames).map((n) => (
                <option key={n} value={n}>
                  {targetKind === "interface" ? `@${n}` : n}
                </option>
              ))}
            </select>

            {activeOT?.search?.enabled && (
              <select value={searchMode} onChange={(e) => setSearchMode(e.target.value as typeof searchMode)}>
                <option value="structured">SQL 结构化查询</option>
                <option value="text">BM25 全文检索</option>
                <option value="semantic">k-NN 向量语义检索</option>
                <option value="hybrid">Hybrid RRF 混合检索</option>
              </select>
            )}
          </div>
        )}
      </div>

      {err && <div className="alert-error">{err}</div>}

      {targetKind === "function" ? (
        <div className="split-pane">
          <div className="panel">
            <h3>只读计算函数 (FunctionTypes)</h3>
            {fnList.length === 0 ? (
              <div className="empty-box">当前本体未声明 functionTypes</div>
            ) : (
              <>
                <div className="form-row">
                  <label>选择函数</label>
                  <select value={selectedFn} onChange={(e) => setSelectedFn(e.target.value)}>
                    {fnList.map((f) => (
                      <option key={f.apiName} value={f.apiName}>
                        {f.displayName || f.apiName} ({f.function.runtime})
                      </option>
                    ))}
                  </select>
                </div>
                {(() => {
                  const ft = ontology.functionTypes?.[selectedFn] ?? fnList[0];
                  if (!ft) return null;
                  return (
                    <div className="dynamic-form">
                      {ft.description && <p className="desc-text">{ft.description}</p>}
                      {(ft.paramOrder ?? Object.keys(ft.parameters)).map((pn) => {
                        const fp = ft.parameters[pn];
                        return (
                          <div key={pn} className="form-row">
                            <label>
                              <code>{pn}</code> ({fp.type.kind === "value" ? fp.type.value?.base : `${fp.type.kind}<${fp.type.objectType || `@${fp.type.interface}`}>`})
                              {fp.required && <span className="req-star">*</span>}
                            </label>
                            <input
                              placeholder={fp.type.kind === "objectSet" ? '{"base":{"objectType":"..."}}' : "输入参数值或 JSON"}
                              value={fnInputs[pn] ?? ""}
                              onChange={(e) => setFnInputs({ ...fnInputs, [pn]: e.target.value })}
                            />
                          </div>
                        );
                      })}
                      <button className="btn-primary" onClick={() => void runFunction(ft)}>
                        执行只读计算函数 {session.scenarioId ? `(沙箱 ${session.scenarioId.slice(0, 16)}…)` : ""}
                      </button>
                    </div>
                  );
                })()}
              </>
            )}
          </div>
          <div className="panel">
            <h3>计算输出</h3>
            <pre className="code-block">{fnOutput !== undefined ? JSON.stringify(fnOutput, null, 2) : "点击左侧执行查看计算结果"}</pre>
          </div>
        </div>
      ) : (
        <div className="split-pane">
          {/* Left: Dynamic Search + Aggregation */}
          <div className="panel">
            <div className="filter-box">
              {searchMode !== "structured" && (
                <input
                  className="grow-input"
                  placeholder="输入关键词或自然语言语义查询…"
                  value={keyword}
                  onChange={(e) => setKeyword(e.target.value)}
                />
              )}
              <select value={filterField} onChange={(e) => setFilterField(e.target.value)}>
                <option value="">(全部属性 — 无过滤)</option>
                {availableFields.map((f) => (
                  <option key={f} value={f}>{f}</option>
                ))}
              </select>
              <select value={filterOp} onChange={(e) => setFilterOp(e.target.value)}>
                <option value="eq">=</option>
                <option value="contains">contains</option>
                <option value="startsWith">startsWith</option>
                <option value="in">in (逗号分隔)</option>
                <option value="gt">&gt;</option>
                <option value="gte">&gt;=</option>
                <option value="lt">&lt;</option>
                <option value="lte">&lt;=</option>
                <option value="isNull">isNull</option>
                <option value="withinDistance">withinDistance (lat,lon)</option>
              </select>
              {filterOp !== "isNull" && (
                <input
                  placeholder={filterOp === "withinDistance" ? "31.14, 121.80" : "过滤值"}
                  value={filterVal}
                  onChange={(e) => setFilterVal(e.target.value)}
                />
              )}
              {filterOp === "withinDistance" && (
                <input
                  type="number"
                  className="small-input"
                  value={geoRadiusM}
                  onChange={(e) => setGeoRadiusM(Number(e.target.value))}
                  title="半径（米）"
                />
              )}
              <select value={sortField} onChange={(e) => setSortField(e.target.value)}>
                <option value="">默认主键排序</option>
                {availableFields.map((f) => (
                  <option key={f} value={f}>排序: {f}</option>
                ))}
              </select>
              {sortField && (
                <button className="btn-secondary" onClick={() => setSortDir(sortDir === "asc" ? "desc" : "asc")}>
                  {sortDir.toUpperCase()}
                </button>
              )}
              <button className="btn-primary" onClick={() => void runSearch()} disabled={loading}>
                {loading ? "查询中…" : "查询"}
              </button>
            </div>

            {/* Dynamic Group-By Aggregation Bar */}
            <div className="agg-bar">
              <span className="muted">分组聚合:</span>
              <select value={groupByField} onChange={(e) => setGroupByField(e.target.value)}>
                <option value="">(全局汇总)</option>
                {availableFields.map((f) => (
                  <option key={f} value={f}>按 {f} 分组</option>
                ))}
              </select>
              <select value={metricOp} onChange={(e) => setMetricOp(e.target.value)}>
                <option value="count">COUNT</option>
                <option value="sum">SUM</option>
                <option value="avg">AVG</option>
                <option value="min">MIN</option>
                <option value="max">MAX</option>
              </select>
              {metricOp !== "count" && (
                <select value={metricField} onChange={(e) => setMetricField(e.target.value)}>
                  <option value="">选择数值属性</option>
                  {availableFields.map((f) => (
                    <option key={f} value={f}>{f}</option>
                  ))}
                </select>
              )}
              <button className="btn-secondary" onClick={() => void runAggregate()}>统计</button>
              {visibility && <span className="badge badge-gray">visibility: {visibility}</span>}
            </div>

            {aggResult && aggResult.groups.length > 0 && (
              <div className="agg-chart">
                {aggResult.groups.slice(0, 6).map((g, i) => {
                  const label = g.group ? Object.values(g.group).join(" / ") : "Total";
                  const val = Number(Object.values(g.metrics)[0] ?? 0);
                  const maxVal = Math.max(1, ...aggResult.groups.map((x) => Number(Object.values(x.metrics)[0] ?? 0)));
                  return (
                    <div key={i} className="agg-row">
                      <span className="agg-label">{label || "(null)"}</span>
                      <div className="agg-track">
                        <div className="agg-fill" style={{ width: `${Math.max(4, Math.round((val / maxVal) * 100))}%` }} />
                      </div>
                      <span className="agg-val">{Number.isFinite(val) ? val.toLocaleString() : "-"}</span>
                    </div>
                  );
                })}
              </div>
            )}

            <table className="data-table">
              <thead>
                <tr>
                  <th>类型</th>
                  <th>主键 (PK)</th>
                  <th>标题 / 核心属性摘要</th>
                  <th>版本</th>
                </tr>
              </thead>
              <tbody>
                {items.map((o) => {
                  const ot = ontology.objectTypes?.[o.type];
                  const titleVal = ot?.titleProperty ? o.properties[ot.titleProperty] : undefined;
                  return (
                    <tr
                      key={nodeKey(o)}
                      onClick={() => selectObject(o)}
                      className={selected && nodeKey(selected) === nodeKey(o) ? "row-selected" : ""}
                    >
                      <td><span className="badge badge-blue">{o.type}</span></td>
                      <td><code>{o.pk}</code></td>
                      <td>
                        {titleVal ? <strong>{String(titleVal)}</strong> : null}
                        {o.score !== undefined && <span className="badge badge-teal">score {o.score.toFixed(3)}</span>}
                        {(o.__redacted?.length ?? 0) > 0 && (
                          <span className="badge sens-confidential">{o.__redacted!.length} 项脱敏</span>
                        )}
                      </td>
                      <td>v{o.version}</td>
                    </tr>
                  );
                })}
                {items.length === 0 && (
                  <tr><td colSpan={4} className="empty-cell">未找到匹配的可见对象</td></tr>
                )}
              </tbody>
            </table>
            {nextToken && (
              <button className="btn-secondary full-width" onClick={() => void runSearch(nextToken)}>
                加载下一页
              </button>
            )}
          </div>

          {/* Right: Object 360° Inspector + Multi-Hop Graph + AI Context Pack */}
          <div className="panel inspector-panel">
            {!selected ? (
              <div className="empty-box">点击左侧任意业务对象打开 360° 详情、多跳关系图谱与 AI 子图打包器</div>
            ) : (
              <>
                <div className="inspector-header">
                  <div>
                    <span className="badge badge-blue">{selected.type}</span>
                    <h3>{selected.pk}</h3>
                    <div className="muted mono">{selected.rid} · _version={selected.version}</div>
                  </div>
                  <div className="pill-tabs">
                    <button className={detailTab === "props" ? "active" : ""} onClick={() => setDetailTab("props")}>
                      360° 属性与关联
                    </button>
                    <button
                      className={detailTab === "graph" ? "active" : ""}
                      onClick={() => {
                        setDetailTab("graph");
                        void expandNeighbors(selected);
                      }}
                    >
                      多跳图谱 ({graphNodeList.length})
                    </button>
                    <button
                      className={detailTab === "context" ? "active" : ""}
                      onClick={() => {
                        setDetailTab("context");
                        void loadContextPack();
                      }}
                    >
                      objects_context 子图打包
                    </button>
                  </div>
                </div>

                {detailTab === "props" && (
                  <>
                    <table className="data-table compact">
                      <thead>
                        <tr><th>属性</th><th>当前值</th><th>状态</th></tr>
                      </thead>
                      <tbody>
                        {Object.entries(selected.properties).map(([k, v]) => {
                          const isRedacted = selected.__redacted?.includes(k);
                          const propDef = ontology.objectTypes?.[selected.type]?.properties?.[k];
                          const isAttachment = propDef?.type.base === "attachment" && typeof v === "string" && v.length > 0;
                          return (
                            <tr key={k}>
                              <td><code>{k}</code></td>
                              <td className="mono">
                                {isRedacted ? (
                                  <span className="redacted-pill">REDACTED (无密级或关系权限)</span>
                                ) : isAttachment ? (
                                  <button className="btn-link" onClick={() => void handleDownloadAttachment(v as string)}>
                                    下载附件 ({String(v).slice(0, 14)}…)
                                  </button>
                                ) : typeof v === "object" && v !== null ? (
                                  JSON.stringify(v)
                                ) : v === null || v === undefined ? (
                                  <span className="muted">null</span>
                                ) : (
                                  String(v)
                                )}
                              </td>
                              <td>
                                {propDef?.derived && <span className="badge badge-teal">Derived</span>}
                                {isRedacted && <span className="badge sens-restricted">脱敏</span>}
                              </td>
                            </tr>
                          );
                        })}
                      </tbody>
                    </table>

                    <h4>关系导航与零拷贝动作日志</h4>
                    <div className="tag-row">
                      {navigationsFor(selected.type).map((n) => (
                        <button
                          key={n.nav}
                          className="btn-secondary"
                          onClick={async () => {
                            setDetailTab("graph");
                            await expandNeighbors(selected, n.nav);
                          }}
                        >
                          {n.virtual ? `[Log] ${n.nav}` : `→ ${n.nav} (${n.target})`}
                        </button>
                      ))}
                    </div>
                  </>
                )}

                {detailTab === "graph" && (
                  <div>
                    <div className="muted" style={{ marginBottom: 8 }}>
                      点击任意节点可继续向外展开下一跳关联对象并切换 360° 锚点：
                    </div>
                    <svg viewBox="0 0 640 380" className="topology-svg">
                      {(() => {
                        const pos: Record<string, { x: number; y: number }> = {};
                        const centerK = nodeKey(selected);
                        pos[centerK] = { x: 320, y: 190 };
                        const others = graphNodeList.filter((n) => nodeKey(n) !== centerK);
                        others.forEach((n, idx) => {
                          const ang = (2 * Math.PI * idx) / Math.max(1, others.length) - Math.PI / 2;
                          pos[nodeKey(n)] = {
                            x: Math.round(320 + 145 * Math.cos(ang)),
                            y: Math.round(190 + 135 * Math.sin(ang)),
                          };
                        });
                        return (
                          <>
                            {graphEdges.map((e, i) => {
                              const a = pos[e.fromKey];
                              const b = pos[e.toKey];
                              if (!a || !b) return null;
                              return (
                                <g key={i}>
                                  <line x1={a.x} y1={a.y} x2={b.x} y2={b.y} stroke="#64748b" strokeWidth={1.6} />
                                  <text x={(a.x + b.x) / 2} y={(a.y + b.y) / 2 - 5} textAnchor="middle" className="svg-edge-label">
                                    {e.label}
                                  </text>
                                </g>
                              );
                            })}
                            {graphNodeList.map((n) => {
                              const k = nodeKey(n);
                              const p = pos[k] ?? { x: 80, y: 80 };
                              const isCenter = k === centerK;
                              return (
                                <g
                                  key={k}
                                  transform={`translate(${p.x - 62}, ${p.y - 22})`}
                                  className="svg-node"
                                  onClick={() => {
                                    setSelected(n);
                                    void expandNeighbors(n);
                                  }}
                                >
                                  <rect
                                    width="124"
                                    height="44"
                                    rx="10"
                                    fill={isCenter ? "#dbeafe" : "#ffffff"}
                                    stroke={isCenter ? "#0284c7" : "#334155"}
                                    strokeWidth={isCenter ? 2.5 : 1.5}
                                  />
                                  <text x="62" y="18" textAnchor="middle" className="svg-node-kicker">
                                    {n.type}
                                  </text>
                                  <text x="62" y="34" textAnchor="middle" className="svg-node-title">
                                    {n.pk}
                                  </text>
                                </g>
                              );
                            })}
                          </>
                        );
                      })()}
                    </svg>
                  </div>
                )}

                {detailTab === "context" && (
                  <div>
                    <div className="toolbar-row">
                      <div className="inline-controls">
                        <label>maxHops</label>
                        <select value={ctxHops} onChange={(e) => setCtxHops(Number(e.target.value))}>
                          <option value={0}>0 (仅锚点)</option>
                          <option value={1}>1 跳</option>
                          <option value={2}>2 跳</option>
                          <option value={3}>3 跳</option>
                        </select>
                        <label>maxTokens</label>
                        <input
                          type="number"
                          min={64}
                          max={32768}
                          step={100}
                          className="small-input"
                          value={ctxTokens}
                          onChange={(e) => setCtxTokens(Number(e.target.value))}
                        />
                        <button className="btn-primary" onClick={() => void loadContextPack()}>
                          重新组装
                        </button>
                      </div>
                    </div>
                    {ctxPack && (
                      <>
                        <div className="summary-strip">
                          <span>Tokens: <strong>{ctxPack.usedTokens}</strong> / {ctxPack.maxTokens}</span>
                          <span>节点: {ctxPack.nodes.length}</span>
                          <span>关系边: {ctxPack.edges.length}</span>
                          <span>RID 引用: {ctxPack.citations.length}</span>
                          {ctxPack.truncated && <span className="badge sens-confidential">预算截断 (Truncated)</span>}
                        </div>
                        <pre className="code-block">{ctxPack.markdown}</pre>
                      </>
                    )}
                  </div>
                )}
              </>
            )}
          </div>
        </div>
      )}
    </div>
  );
}

function coerceScalar(s: string): unknown {
  if (s === "true") return true;
  if (s === "false") return false;
  if (s !== "" && !Number.isNaN(Number(s)) && /^-?\d+(\.\d+)?$/.test(s)) return Number(s);
  return s;
}
