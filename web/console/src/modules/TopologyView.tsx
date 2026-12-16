import { useEffect, useMemo, useState } from "react";
import { diffBranch, diffVersions, listBranches, listMigrations, listVersions, type SessionConfig } from "../api";
import type {
  AppliedMigration,
  BranchRecord,
  CompiledOntology,
  InterfaceType,
  LinkType,
  ObjectType,
  Property,
  SpecChange,
  VersionDiffResult,
  VersionRecord,
} from "../types";

interface Props {
  ontology: CompiledOntology;
  session: SessionConfig;
}

type SubTab = "graph" | "versions" | "branches" | "migrations";

function formatTypeRef(p: Property): string {
  const b = p.type.base;
  if (b === "vector") return `vector(${p.type.dim ?? ""})`;
  if (b === "decimal" && p.type.precision) return `decimal(${p.type.precision},${p.type.scale ?? 0})`;
  if (b === "array" && p.type.elem) return `array<${p.type.elem.base}>`;
  if (b === "struct" && p.fields) return `struct{${Object.keys(p.fields).join(", ")}}`;
  return b;
}

export function TopologyView({ ontology, session }: Props) {
  const [subTab, setSubTab] = useState<SubTab>("graph");
  const [showVirtualLogs, setShowVirtualLogs] = useState(false);
  const [selectedKind, setSelectedKind] = useState<"object" | "interface" | "link">("object");
  const [selectedName, setSelectedName] = useState<string>("");

  const [versions, setVersions] = useState<VersionRecord[]>([]);
  const [targetVer, setTargetVer] = useState<number>(ontology.version);
  const [baseVer, setBaseVer] = useState<number>(Math.max(0, ontology.version - 1));
  const [verDiff, setVerDiff] = useState<VersionDiffResult | null>(null);

  const [branches, setBranches] = useState<BranchRecord[]>([]);
  const [selectedBranch, setSelectedBranch] = useState<string>("");
  const [branchChanges, setBranchChanges] = useState<SpecChange[]>([]);

  const [migrations, setMigrations] = useState<AppliedMigration[]>([]);
  const [err, setErr] = useState<string>("");

  const objectTypes = useMemo(() => {
    return Object.values(ontology.objectTypes ?? {})
      .filter((ot) => showVirtualLogs || !ot.virtual)
      .sort((a, b) => a.apiName.localeCompare(b.apiName));
  }, [ontology, showVirtualLogs]);

  const interfaceTypes = useMemo(() => {
    return Object.values(ontology.interfaceTypes ?? {})
      .filter((it) => showVirtualLogs || it.apiName !== "ActionLog")
      .sort((a, b) => a.apiName.localeCompare(b.apiName));
  }, [ontology, showVirtualLogs]);

  const linkTypes = useMemo(() => {
    const visibleObjects = new Set(objectTypes.map((o) => o.apiName));
    return Object.values(ontology.linkTypes ?? {})
      .filter((lt) => (showVirtualLogs || !lt.virtual) && visibleObjects.has(lt.from.objectType) && visibleObjects.has(lt.to.objectType))
      .sort((a, b) => a.apiName.localeCompare(b.apiName));
  }, [ontology, objectTypes, showVirtualLogs]);

  useEffect(() => {
    if (!selectedName && objectTypes.length > 0) {
      setSelectedKind("object");
      setSelectedName(objectTypes[0].apiName);
    }
  }, [objectTypes, selectedName]);

  useEffect(() => {
    if (subTab === "versions") {
      setErr("");
      listVersions(session)
        .then((vs) => {
          setVersions(vs);
          if (vs.length > 0) {
            const top = vs[0].version;
            setTargetVer(top);
            setBaseVer(vs.length > 1 ? vs[1].version : 0);
          }
        })
        .catch((e: Error) => setErr(e.message));
    } else if (subTab === "branches") {
      setErr("");
      listBranches(session)
        .then((bs) => {
          setBranches(bs);
          if (bs.length > 0 && !selectedBranch) setSelectedBranch(bs[0].name);
        })
        .catch((e: Error) => setErr(e.message));
    } else if (subTab === "migrations") {
      setErr("");
      listMigrations(session)
        .then(setMigrations)
        .catch((e: Error) => setErr(e.message));
    }
  }, [subTab, session, selectedBranch]);

  useEffect(() => {
    if (subTab === "versions" && targetVer > 0) {
      diffVersions(session, targetVer, baseVer)
        .then(setVerDiff)
        .catch((e: Error) => setErr(e.message));
    }
  }, [subTab, session, targetVer, baseVer]);

  useEffect(() => {
    if (subTab === "branches" && selectedBranch) {
      diffBranch(session, selectedBranch)
        .then(setBranchChanges)
        .catch((e: Error) => setErr(e.message));
    }
  }, [subTab, session, selectedBranch]);

  // Deterministic circular/layered SVG layout for ObjectTypes (outer ring) and InterfaceTypes (inner ring).
  const layout = useMemo(() => {
    const cx = 420;
    const cy = 280;
    const pos: Record<string, { x: number; y: number; kind: "object" | "interface" }> = {};
    const nObj = Math.max(1, objectTypes.length);
    const rObj = objectTypes.length <= 4 ? 175 : 215;
    objectTypes.forEach((ot, i) => {
      const angle = (2 * Math.PI * i) / nObj - Math.PI / 2;
      pos[`obj:${ot.apiName}`] = {
        x: Math.round(cx + rObj * Math.cos(angle)),
        y: Math.round(cy + rObj * Math.sin(angle)),
        kind: "object",
      };
    });
    const nIf = Math.max(1, interfaceTypes.length);
    const rIf = interfaceTypes.length === 1 ? 0 : 85;
    interfaceTypes.forEach((it, i) => {
      const angle = (2 * Math.PI * i) / nIf;
      pos[`if:${it.apiName}`] = {
        x: Math.round(cx + rIf * Math.cos(angle)),
        y: Math.round(cy + rIf * Math.sin(angle)),
        kind: "interface",
      };
    });
    return pos;
  }, [objectTypes, interfaceTypes]);

  const selectedObj: ObjectType | undefined = selectedKind === "object" ? ontology.objectTypes?.[selectedName] : undefined;
  const selectedIface: InterfaceType | undefined = selectedKind === "interface" ? ontology.interfaceTypes?.[selectedName] : undefined;
  const selectedLink: LinkType | undefined = selectedKind === "link" ? ontology.linkTypes?.[selectedName] : undefined;

  return (
    <div className="module-layout">
      <div className="subbar">
        <div className="pill-tabs">
          <button className={subTab === "graph" ? "active" : ""} onClick={() => setSubTab("graph")}>
            Schema 拓扑图 ({objectTypes.length} 对象 / {linkTypes.length} 关系)
          </button>
          <button className={subTab === "versions" ? "active" : ""} onClick={() => setSubTab("versions")}>
            版本历史与 Diff
          </button>
          <button className={subTab === "branches" ? "active" : ""} onClick={() => setSubTab("branches")}>
            草稿分支 Diff
          </button>
          <button className={subTab === "migrations" ? "active" : ""} onClick={() => setSubTab("migrations")}>
            已执行迁移审计
          </button>
        </div>
        <div className="subbar-right">
          {subTab === "graph" && (
            <label className="checkbox-inline">
              <input type="checkbox" checked={showVirtualLogs} onChange={(e) => setShowVirtualLogs(e.target.checked)} />
              显示零拷贝虚拟 [Log] 类型
            </label>
          )}
          <span className="gitops-badge" title="GitOps 单一事实源：Schema 仅通过 YAML + ontoctl 演进">
            只读拓扑 · GitOps YAML 单一事实源
          </span>
        </div>
      </div>

      {err && <div className="alert-error">{err}</div>}

      {subTab === "graph" && (
        <div className="split-pane">
          <div className="panel canvas-panel">
            <svg viewBox="0 0 840 560" className="topology-svg">
              <defs>
                <marker id="arrow-link" markerWidth="8" markerHeight="8" refX="7" refY="4" orient="auto">
                  <path d="M0,1 L7,4 L0,7 z" fill="#475569" />
                </marker>
                <marker id="arrow-iface" markerWidth="8" markerHeight="8" refX="7" refY="4" orient="auto">
                  <path d="M0,1 L7,4 L0,7 z" fill="#7c3aed" />
                </marker>
              </defs>

              {/* Implements dashed edges */}
              {objectTypes.flatMap((ot) =>
                (ot.implements ?? []).map((iname) => {
                  const a = layout[`obj:${ot.apiName}`];
                  const b = layout[`if:${iname}`];
                  if (!a || !b) return null;
                  return (
                    <line
                      key={`impl:${ot.apiName}->${iname}`}
                      x1={a.x}
                      y1={a.y}
                      x2={b.x}
                      y2={b.y}
                      stroke="#a78bfa"
                      strokeWidth={1.5}
                      strokeDasharray="4 4"
                      markerEnd="url(#arrow-iface)"
                    />
                  );
                }),
              )}

              {/* LinkType directed edges */}
              {linkTypes.map((lt, idx) => {
                const a = layout[`obj:${lt.from.objectType}`];
                const b = layout[`obj:${lt.to.objectType}`];
                if (!a || !b) return null;
                const mx = (a.x + b.x) / 2 + ((idx % 2 === 0 ? 1 : -1) * 18);
                const my = (a.y + b.y) / 2 - 14;
                const isSelected = selectedKind === "link" && selectedName === lt.apiName;
                return (
                  <g
                    key={lt.apiName}
                    className="svg-edge"
                    onClick={() => {
                      setSelectedKind("link");
                      setSelectedName(lt.apiName);
                    }}
                  >
                    <path
                      d={`M ${a.x} ${a.y} Q ${mx} ${my} ${b.x} ${b.y}`}
                      fill="none"
                      stroke={isSelected ? "#0284c7" : lt.virtual ? "#94a3b8" : "#475569"}
                      strokeWidth={isSelected ? 2.6 : 1.7}
                      strokeDasharray={lt.virtual ? "5 3" : undefined}
                      markerEnd="url(#arrow-link)"
                    />
                    <text x={mx} y={my - 4} textAnchor="middle" className="svg-edge-label">
                      {lt.from.apiName} ({lt.from.cardinality === "MANY" ? "*" : "1"}:{lt.to.cardinality === "MANY" ? "*" : "1"})
                    </text>
                  </g>
                );
              })}

              {/* Interface nodes */}
              {interfaceTypes.map((it) => {
                const p = layout[`if:${it.apiName}`];
                if (!p) return null;
                const active = selectedKind === "interface" && selectedName === it.apiName;
                return (
                  <g
                    key={`if:${it.apiName}`}
                    transform={`translate(${p.x - 72}, ${p.y - 22})`}
                    className="svg-node"
                    onClick={() => {
                      setSelectedKind("interface");
                      setSelectedName(it.apiName);
                    }}
                  >
                    <rect
                      width="144"
                      height="44"
                      rx="22"
                      fill={active ? "#ede9fe" : "#faf5ff"}
                      stroke={active ? "#6d28d9" : "#a855f7"}
                      strokeWidth={active ? 2.5 : 1.5}
                    />
                    <text x="72" y="19" textAnchor="middle" className="svg-node-kicker" fill="#6d28d9">
                      @Interface
                    </text>
                    <text x="72" y="34" textAnchor="middle" className="svg-node-title">
                      {it.apiName}
                    </text>
                  </g>
                );
              })}

              {/* ObjectType nodes */}
              {objectTypes.map((ot) => {
                const p = layout[`obj:${ot.apiName}`];
                if (!p) return null;
                const active = selectedKind === "object" && selectedName === ot.apiName;
                const isVirtual = Boolean(ot.virtual);
                return (
                  <g
                    key={`obj:${ot.apiName}`}
                    transform={`translate(${p.x - 80}, ${p.y - 28})`}
                    className="svg-node"
                    onClick={() => {
                      setSelectedKind("object");
                      setSelectedName(ot.apiName);
                    }}
                  >
                    <rect
                      width="160"
                      height="56"
                      rx="10"
                      fill={active ? "#e0f2fe" : isVirtual ? "#f8fafc" : "#ffffff"}
                      stroke={active ? "#0284c7" : isVirtual ? "#94a3b8" : "#334155"}
                      strokeWidth={active ? 2.6 : 1.6}
                    />
                    <text x="80" y="20" textAnchor="middle" className="svg-node-kicker">
                      {isVirtual ? "[Log] Virtual" : ot.datasource ? `src:${ot.datasource.connector}` : "action-only"}
                    </text>
                    <text x="80" y="37" textAnchor="middle" className="svg-node-title">
                      {ot.apiName}
                    </text>
                    <text x="80" y="50" textAnchor="middle" className="svg-node-sub">
                      PK: {ot.primaryKey} · {(ot.propertyOrder ?? Object.keys(ot.properties)).length} props
                    </text>
                  </g>
                );
              })}
            </svg>

            <div className="summary-strip">
              <span>动作类型: {Object.keys(ontology.actionTypes ?? {}).length}</span>
              <span>只读函数: {Object.keys(ontology.functionTypes ?? {}).length}</span>
              <span>自动化规则: {Object.keys(ontology.automations ?? {}).length}</span>
              <span>共享属性: {Object.keys(ontology.sharedProperties ?? {}).length}</span>
              <span>数据源连接器: {Object.keys(ontology.connectors ?? {}).length}</span>
            </div>
          </div>

          <div className="panel inspector-panel">
            {selectedObj && (
              <>
                <div className="inspector-header">
                  <div>
                    <span className="badge badge-blue">{selectedObj.virtual ? "Virtual [Log]" : "ObjectType"}</span>
                    <h3>{selectedObj.displayName || selectedObj.apiName}</h3>
                    <div className="muted mono">{selectedObj.apiName} {selectedObj.rid ? `· ${selectedObj.rid}` : ""}</div>
                  </div>
                </div>
                {selectedObj.description && <p className="desc-text">{selectedObj.description}</p>}
                <div className="kv-grid">
                  <div><span className="muted">主键</span> <code>{selectedObj.primaryKey}</code></div>
                  <div><span className="muted">标题属性</span> <code>{selectedObj.titleProperty || "-"}</code></div>
                  <div>
                    <span className="muted">数据源</span>{" "}
                    <code>{selectedObj.datasource ? `${selectedObj.datasource.connector}.${selectedObj.datasource.table}` : "仅 Action 写入"}</code>
                  </div>
                  <div>
                    <span className="muted">OpenFGA</span>{" "}
                    <code>{selectedObj.authz ? selectedObj.authz.fgaType : "公开可读"}</code>
                  </div>
                </div>
                {(selectedObj.implements?.length ?? 0) > 0 && (
                  <div className="tag-row">
                    <span className="muted">实现接口:</span>
                    {selectedObj.implements!.map((i) => (
                      <button
                        key={i}
                        className="tag-btn"
                        onClick={() => {
                          setSelectedKind("interface");
                          setSelectedName(i);
                        }}
                      >
                        @{i}
                      </button>
                    ))}
                  </div>
                )}

                <h4>属性列表 ({(selectedObj.propertyOrder ?? Object.keys(selectedObj.properties)).length})</h4>
                <table className="data-table compact">
                  <thead>
                    <tr>
                      <th>属性</th>
                      <th>类型</th>
                      <th>治理与派生</th>
                    </tr>
                  </thead>
                  <tbody>
                    {(selectedObj.propertyOrder ?? Object.keys(selectedObj.properties)).map((pn) => {
                      const p = selectedObj.properties[pn];
                      if (!p) return null;
                      return (
                        <tr key={pn}>
                          <td>
                            <code className={pn === selectedObj.primaryKey ? "pk-code" : ""}>{pn}</code>
                            {p.required && <span className="req-star">*</span>}
                          </td>
                          <td><code>{formatTypeRef(p)}</code></td>
                          <td>
                            <span className={`badge sens-${(p.sensitivity || "INTERNAL").toLowerCase()}`}>
                              {p.sensitivity || "INTERNAL"}
                            </span>
                            {p.visibleToRelation && <span className="badge badge-purple">rel:{p.visibleToRelation}</span>}
                            {p.derived && <span className="badge badge-teal">SQL Derived</span>}
                            {p.derivedFrom && <span className="badge badge-teal">embed:{p.derivedFrom}</span>}
                            {p.sharedProperty && <span className="badge badge-gray">shared:{p.sharedProperty}</span>}
                          </td>
                        </tr>
                      );
                    })}
                  </tbody>
                </table>
              </>
            )}

            {selectedIface && (
              <>
                <div className="inspector-header">
                  <div>
                    <span className="badge badge-purple">InterfaceType</span>
                    <h3>@{selectedIface.apiName}</h3>
                    <div className="muted">{selectedIface.displayName}</div>
                  </div>
                </div>
                <h4>共享属性契约</h4>
                <table className="data-table compact">
                  <thead>
                    <tr><th>属性</th><th>类型</th><th>必填</th></tr>
                  </thead>
                  <tbody>
                    {(selectedIface.propertyOrder ?? Object.keys(selectedIface.properties)).map((pn) => {
                      const p = selectedIface.properties[pn];
                      return (
                        <tr key={pn}>
                          <td><code>{pn}</code></td>
                          <td><code>{p ? formatTypeRef(p) : "-"}</code></td>
                          <td>{p?.required ? "是" : "否"}</td>
                        </tr>
                      );
                    })}
                  </tbody>
                </table>
              </>
            )}

            {selectedLink && (
              <>
                <div className="inspector-header">
                  <div>
                    <span className="badge badge-gray">LinkType</span>
                    <h3>{selectedLink.apiName}</h3>
                  </div>
                </div>
                <div className="kv-grid">
                  <div><span className="muted">起点</span> <code>{selectedLink.from.objectType}.{selectedLink.from.apiName} ({selectedLink.from.cardinality})</code></div>
                  <div><span className="muted">终点</span> <code>{selectedLink.to.objectType}.{selectedLink.to.apiName} ({selectedLink.to.cardinality})</code></div>
                  <div>
                    <span className="muted">物理存储</span>{" "}
                    <code>
                      {selectedLink.foreignKey
                        ? `FK ${selectedLink.foreignKey.on}.${selectedLink.foreignKey.property}`
                        : selectedLink.joinTable
                          ? `JoinTable ${selectedLink.joinTable.table}`
                          : "Virtual ActionLog"}
                    </code>
                  </div>
                </div>
              </>
            )}
          </div>
        </div>
      )}

      {subTab === "versions" && (
        <div className="split-pane">
          <div className="panel">
            <h3>版本发布历史</h3>
            <table className="data-table">
              <thead>
                <tr><th>版本</th><th>状态</th><th>Git Commit</th><th>发布者</th><th>时间</th></tr>
              </thead>
              <tbody>
                {versions.map((v) => (
                  <tr key={v.version} onClick={() => setTargetVer(v.version)} className={v.version === targetVer ? "row-selected" : ""}>
                    <td><strong>v{v.version}</strong></td>
                    <td><span className={`badge status-${v.status.toLowerCase()}`}>{v.status}</span></td>
                    <td className="mono">{v.gitCommit.slice(0, 10)}</td>
                    <td>{v.publishedBy}</td>
                    <td>{new Date(v.publishedAt).toLocaleString()}</td>
                  </tr>
                ))}
                {versions.length === 0 && (
                  <tr><td colSpan={5} className="empty-cell">暂无版本历史记录</td></tr>
                )}
              </tbody>
            </table>
          </div>

          <div className="panel">
            <div className="toolbar-row">
              <h3>结构 Diff 与迁移门禁 (PUB002)</h3>
              <div className="inline-controls">
                <label>基线 v</label>
                <input
                  type="number"
                  min={0}
                  value={baseVer}
                  onChange={(e) => setBaseVer(Number(e.target.value))}
                  className="small-input"
                />
                <span>→ 目标 v</span>
                <input
                  type="number"
                  min={1}
                  value={targetVer}
                  onChange={(e) => setTargetVer(Number(e.target.value))}
                  className="small-input"
                />
              </div>
            </div>
            {verDiff && (
              <>
                {(verDiff.uncovered?.length ?? 0) > 0 && (
                  <div className="alert-error">
                    检测到 {verDiff.uncovered!.length} 项未声明迁移的破坏性变更（PUB002 门禁拦截）
                  </div>
                )}
                <ChangeTable changes={verDiff.changeset.changes ?? []} />
              </>
            )}
          </div>
        </div>
      )}

      {subTab === "branches" && (
        <div className="split-pane">
          <div className="panel">
            <h3>OMS 草稿分支</h3>
            <table className="data-table">
              <thead>
                <tr><th>分支名</th><th>状态</th><th>Base → Head</th><th>创建人</th></tr>
              </thead>
              <tbody>
                {branches.map((b) => (
                  <tr key={b.name} onClick={() => setSelectedBranch(b.name)} className={b.name === selectedBranch ? "row-selected" : ""}>
                    <td><code>{b.name}</code></td>
                    <td><span className="badge badge-blue">{b.status}</span></td>
                    <td>v{b.baseVersion} → v{b.headVersion}</td>
                    <td>{b.createdBy}</td>
                  </tr>
                ))}
                {branches.length === 0 && (
                  <tr><td colSpan={4} className="empty-cell">当前没有草稿分支（可通过 ontoctl branch create 创建）</td></tr>
                )}
              </tbody>
            </table>
          </div>
          <div className="panel">
            <h3>分支相对主干激活版本的变更 {selectedBranch ? `(${selectedBranch})` : ""}</h3>
            <ChangeTable changes={branchChanges} />
          </div>
        </div>
      )}

      {subTab === "migrations" && (
        <div className="panel">
          <h3>已执行 Schema 数据迁移记录 (oms.applied_migration)</h3>
          <table className="data-table">
            <thead>
              <tr><th>版本</th><th>迁移类型</th><th>对象类型</th><th>Key</th><th>状态</th><th>执行人</th><th>执行时间</th></tr>
            </thead>
            <tbody>
              {migrations.map((m) => (
                <tr key={`${m.version}:${m.key}`}>
                  <td>v{m.version}</td>
                  <td><code>{m.type}</code></td>
                  <td><code>{m.objectType || "-"}</code></td>
                  <td className="mono">{m.key}</td>
                  <td><span className="badge badge-teal">{m.status}</span></td>
                  <td>{m.appliedBy}</td>
                  <td>{new Date(m.appliedAt).toLocaleString()}</td>
                </tr>
              ))}
              {migrations.length === 0 && (
                <tr><td colSpan={7} className="empty-cell">尚无已执行的数据迁移</td></tr>
              )}
            </tbody>
          </table>
        </div>
      )}
    </div>
  );
}

function ChangeTable({ changes }: { changes: SpecChange[] }) {
  if (changes.length === 0) {
    return <div className="empty-box">两个版本之间无结构差异</div>;
  }
  return (
    <table className="data-table compact">
      <thead>
        <tr><th>级别</th><th>变更类型</th><th>路径</th><th>说明</th></tr>
      </thead>
      <tbody>
        {changes.map((c, idx) => (
          <tr key={`${c.path}:${idx}`}>
            <td>
              <span className={`badge ${c.breaking ? "sens-restricted" : "badge-teal"}`}>
                {c.breaking ? "BREAKING" : "ADDITIVE"}
              </span>
            </td>
            <td><code>{c.kind}</code></td>
            <td><code>{c.path}</code></td>
            <td>{c.detail || "-"}</td>
          </tr>
        ))}
      </tbody>
    </table>
  );
}
