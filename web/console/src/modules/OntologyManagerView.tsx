import {
  Button,
  Callout,
  HTMLSelect,
  HTMLTable,
  Icon,
  InputGroup,
  Intent,
  NonIdealState,
  Tab,
  Tabs,
  Tag,
} from "@blueprintjs/core";
import {
  Background,
  Controls,
  MarkerType,
  MiniMap,
  ReactFlow,
  type Edge,
  type Node,
} from "@xyflow/react";
import { useEffect, useMemo, useState } from "react";
import { diffBranch, diffVersions, listBranches, listMigrations, listVersions, type SessionConfig } from "../api";
import type {
  AppliedMigration,
  BranchRecord,
  CompiledOntology,
  ObjectType,
  Property,
  SpecChange,
  VersionDiffResult,
  VersionRecord,
} from "../types";

type SectionKey =
  | "discover"
  | "objects"
  | "interfaces"
  | "shared"
  | "links"
  | "actions"
  | "functions"
  | "values"
  | "automations"
  | "graph"
  | "versions";

interface OntologyManagerViewProps {
  ontology: CompiledOntology;
  session: SessionConfig;
  onExploreType?: (objectType: string) => void;
}

function formatTypeRef(p: Property): string {
  const t = p.type;
  if (!t) return "unknown";
  if (t.base === "array" && t.elem) return `array<${t.elem.base}>`;
  if (t.base === "vector" && t.dim) return `vector(${t.dim})`;
  if (t.base === "decimal" && t.precision) return `decimal(${t.precision},${t.scale ?? 0})`;
  return t.base;
}

function sensitivityIntent(s?: string): Intent {
  switch (s) {
    case "RESTRICTED":
      return Intent.DANGER;
    case "CONFIDENTIAL":
      return Intent.WARNING;
    case "INTERNAL":
      return Intent.PRIMARY;
    default:
      return Intent.NONE;
  }
}

export function OntologyManagerView({ ontology, session, onExploreType }: OntologyManagerViewProps) {
  const [section, setSection] = useState<SectionKey>("discover");
  const [search, setSearch] = useState("");
  const [selectedOT, setSelectedOT] = useState<string>("");
  const [otTab, setOtTab] = useState<string>("properties");

  // Versions & Diff state
  const [versions, setVersions] = useState<VersionRecord[]>([]);
  const [branches, setBranches] = useState<BranchRecord[]>([]);
  const [migrations, setMigrations] = useState<AppliedMigration[]>([]);
  const [baseVer, setBaseVer] = useState<number>(1);
  const [targetVer, setTargetVer] = useState<number>(ontology.version);
  const [diffRes, setDiffRes] = useState<VersionDiffResult | null>(null);
  const [selectedBranch, setSelectedBranch] = useState<string>("");
  const [branchChanges, setBranchChanges] = useState<SpecChange[] | null>(null);
  const [diffErr, setDiffErr] = useState<string>("");

  const objectTypes = useMemo(() => Object.values(ontology.objectTypes ?? {}), [ontology]);
  const physicalTypes = useMemo(() => objectTypes.filter((o) => !o.virtual), [objectTypes]);
  const virtualTypes = useMemo(() => objectTypes.filter((o) => Boolean(o.virtual)), [objectTypes]);
  const linkTypes = useMemo(() => Object.values(ontology.linkTypes ?? {}), [ontology]);
  const interfaceTypes = useMemo(() => Object.values(ontology.interfaceTypes ?? {}), [ontology]);
  const sharedProperties = useMemo(() => Object.values(ontology.sharedProperties ?? {}), [ontology]);
  const actionTypes = useMemo(() => Object.values(ontology.actionTypes ?? {}), [ontology]);
  const functionTypes = useMemo(() => Object.values(ontology.functionTypes ?? {}), [ontology]);
  const valueTypes = useMemo(() => Object.values(ontology.valueTypes ?? {}), [ontology]);
  const automations = useMemo(() => Object.values(ontology.automations ?? {}), [ontology]);

  useEffect(() => {
    if (!selectedOT || !ontology.objectTypes[selectedOT]) {
      setSelectedOT(physicalTypes[0]?.apiName ?? objectTypes[0]?.apiName ?? "");
    }
  }, [ontology, physicalTypes, objectTypes, selectedOT]);

  useEffect(() => {
    setTargetVer(ontology.version);
    listVersions(session)
      .then((vs) => {
        setVersions(vs);
        if (vs.length >= 2) {
          setTargetVer(vs[0].version);
          setBaseVer(vs[1].version);
        } else if (vs.length === 1) {
          setTargetVer(vs[0].version);
          setBaseVer(vs[0].version);
        }
      })
      .catch(() => setVersions([]));
    listBranches(session)
      .then(setBranches)
      .catch(() => setBranches([]));
    listMigrations(session)
      .then(setMigrations)
      .catch(() => setMigrations([]));
  }, [session.ontology, session.actor, session.groups, session.token, ontology.version]);

  // Build React Flow Schema Graph nodes & edges
  const { rfNodes, rfEdges } = useMemo(() => {
    const ordered = [...physicalTypes, ...virtualTypes];
    const cols = Math.max(2, Math.ceil(Math.sqrt(ordered.length)));
    const nodes: Node[] = ordered.map((ot, i) => {
      const col = i % cols;
      const row = Math.floor(i / cols);
      const propCount = ot.propertyOrder.length;
      const derivedCount = ot.propertyOrder.filter((k) => Boolean(ot.properties[k]?.derived)).length;
      const hasGeo = ot.propertyOrder.some((k) => ot.properties[k]?.type?.base === "geopoint");
      const isSelected = ot.apiName === selectedOT;
      return {
        id: ot.apiName,
        position: { x: col * 310 + 24, y: row * 195 + 24 },
        data: {
          label: (
            <div className={`rf-node-card ${isSelected ? "selected" : ""}`}>
              <div className="rf-node-head">
                <span style={{ fontWeight: 600, display: "flex", alignItems: "center", gap: 5 }}>
                  <Icon icon={ot.virtual ? "history" : hasGeo ? "map-marker" : "cube"} size={12} color={ot.virtual ? "#7157d9" : "#2d72d2"} />
                  {ot.apiName}
                </span>
                {ot.virtual ? (
                  <Tag minimal intent={Intent.NONE} style={{ fontSize: 9.5 }}>
                    [Log]
                  </Tag>
                ) : (
                  <Tag minimal intent={Intent.PRIMARY} style={{ fontSize: 9.5 }}>
                    {propCount}p
                  </Tag>
                )}
              </div>
              <div className="rf-node-body">
                <div className="f-muted" style={{ fontSize: 11 }}>
                  {ot.displayName || ot.apiName}
                </div>
                <div className="f-mono" style={{ fontSize: 10.5 }}>
                  PK: {ot.primaryKey}
                </div>
                <div style={{ display: "flex", flexWrap: "wrap", gap: 4, marginTop: 2 }}>
                  {hasGeo && (
                    <Tag minimal intent={Intent.SUCCESS} style={{ fontSize: 9.5 }}>
                      PostGIS
                    </Tag>
                  )}
                  {derivedCount > 0 && (
                    <Tag minimal intent={Intent.PRIMARY} style={{ fontSize: 9.5 }}>
                      {derivedCount} derived
                    </Tag>
                  )}
                  {(ot.implements ?? []).map((inf) => (
                    <Tag key={inf} minimal style={{ fontSize: 9.5 }}>
                      @{inf}
                    </Tag>
                  ))}
                </div>
              </div>
            </div>
          ),
        },
        style: { background: "transparent", border: "none", padding: 0, width: "auto" },
      };
    });

    const edges: Edge[] = linkTypes
      .filter((lt) => !lt.virtual)
      .map((lt) => ({
        id: lt.apiName,
        source: lt.from.objectType,
        target: lt.to.objectType,
        label: `${lt.from.apiName} (${lt.from.cardinality === "MANY" ? "N" : "1"}:${lt.to.cardinality === "MANY" ? "N" : "1"})`,
        animated: lt.from.objectType === selectedOT || lt.to.objectType === selectedOT,
        markerEnd: { type: MarkerType.ArrowClosed, width: 14, height: 14, color: "#5f6b7c" },
        style: {
          stroke: lt.from.objectType === selectedOT || lt.to.objectType === selectedOT ? "#2d72d2" : "#8f99a8",
          strokeWidth: lt.from.objectType === selectedOT || lt.to.objectType === selectedOT ? 2 : 1.3,
        },
        labelStyle: { fontSize: 10, fill: "#383e47", fontWeight: 500 },
        labelBgStyle: { fill: "#ffffff", fillOpacity: 0.9 },
      }));

    return { rfNodes: nodes, rfEdges: edges };
  }, [physicalTypes, virtualTypes, linkTypes, selectedOT]);

  const activeOT: ObjectType | undefined = ontology.objectTypes[selectedOT];
  const activeOTLinks = useMemo(
    () => linkTypes.filter((l) => l.from.objectType === selectedOT || l.to.objectType === selectedOT),
    [linkTypes, selectedOT],
  );
  const activeOTActions = useMemo(
    () =>
      actionTypes.filter((a) =>
        Object.values(a.parameters ?? {}).some((p) => p.type.objectType === selectedOT),
      ),
    [actionTypes, selectedOT],
  );

  const q = search.trim().toLowerCase();
  const filteredObjectTypes = objectTypes.filter(
    (o) => !q || o.apiName.toLowerCase().includes(q) || (o.displayName ?? "").toLowerCase().includes(q),
  );

  const runVersionDiff = async () => {
    setDiffErr("");
    try {
      setDiffRes(await diffVersions(session, targetVer, baseVer));
    } catch (e) {
      setDiffErr((e as Error).message);
    }
  };

  const runBranchDiff = async (br: string) => {
    setSelectedBranch(br);
    setDiffErr("");
    try {
      setBranchChanges(await diffBranch(session, br));
    } catch (e) {
      setDiffErr((e as Error).message);
    }
  };

  const navItems: Array<{ key: SectionKey; label: string; icon: any; count?: number }> = [
    { key: "discover", label: "Discover Overview", icon: "home" },
    { key: "objects", label: "Object Types", icon: "cube", count: objectTypes.length },
    { key: "interfaces", label: "Interfaces", icon: "layers", count: interfaceTypes.length },
    { key: "shared", label: "Shared Properties", icon: "properties", count: sharedProperties.length },
    { key: "links", label: "Link Types", icon: "link", count: linkTypes.length },
    { key: "actions", label: "Action Types", icon: "play", count: actionTypes.length },
    { key: "functions", label: "Function Types", icon: "function", count: functionTypes.length },
    { key: "values", label: "Value Types", icon: "tag", count: valueTypes.length },
    { key: "automations", label: "Automations", icon: "automatic-updates", count: automations.length },
    { key: "graph", label: "Schema Graph", icon: "diagram-tree" },
    { key: "versions", label: "Versions & Branches", icon: "git-commit", count: versions.length },
  ];

  return (
    <div className="pane-layout">
      {/* OMA Left Resource Sidebar */}
      <aside className="pane-sidebar">
        <div className="f-section-header" style={{ display: "flex", justifyContent: "space-between", alignItems: "center" }}>
          <span>Ontology Resources</span>
          <Tag minimal intent={Intent.NONE} style={{ fontSize: 10 }}>
            Read-Only
          </Tag>
        </div>

        <div style={{ padding: 8, borderBottom: "1px solid #edeff2" }}>
          <InputGroup
            small
            leftIcon="search"
            placeholder="Filter object types…"
            value={search}
            onChange={(e) => setSearch(e.target.value)}
          />
        </div>

        <div>
          {navItems.map((it) => (
            <button
              key={it.key}
              type="button"
              className={`f-list-item ${section === it.key ? "active" : ""}`}
              onClick={() => setSection(it.key)}
              style={{ flexDirection: "row", alignItems: "center", justifyContent: "space-between", gap: 8 }}
            >
              <span style={{ display: "flex", alignItems: "center", gap: 7, fontWeight: section === it.key ? 600 : 500 }}>
                <Icon icon={it.icon} size={13} color={section === it.key ? "#2d72d2" : "#5f6b7c"} />
                {it.label}
              </span>
              {it.count !== undefined && (
                <Tag minimal style={{ fontSize: 10.5 }}>
                  {it.count}
                </Tag>
              )}
            </button>
          ))}
        </div>

        <div style={{ padding: 10, marginTop: "auto", borderTop: "1px solid #edeff2" }}>
          <Callout intent={Intent.NONE} icon="git-repo" compact style={{ fontSize: 11.5 }}>
            <strong>GitOps Authoring</strong>
            <div className="f-muted" style={{ marginTop: 2 }}>
              Schemas are authored in YAML and published via <code>ontoctl publish</code>.
            </div>
          </Callout>
        </div>
      </aside>

      {/* OMA Main Content Workspace */}
      <div className="pane-content">
        {section === "discover" && (
          <>
            <div className="f-panel">
              <div className="f-panel-header">
                <div className="f-panel-title">
                  <Icon icon="cube" color="#2d72d2" />
                  {ontology.displayName || ontology.apiName}
                  <Tag intent={Intent.PRIMARY} minimal className="f-mono">
                    {ontology.apiName} · v{ontology.version}
                  </Tag>
                  {ontology.actionLogs && (
                    <Tag intent={Intent.SUCCESS} minimal>
                      Virtual [Log] Enabled
                    </Tag>
                  )}
                </div>
                <div style={{ display: "flex", gap: 6 }}>
                  <Button small icon="diagram-tree" onClick={() => setSection("graph")}>
                    Open Schema Graph
                  </Button>
                  <Button small intent={Intent.PRIMARY} icon="search-around" onClick={() => onExploreType?.(physicalTypes[0]?.apiName ?? "")}>
                    Explore Objects
                  </Button>
                </div>
              </div>

              <div className="f-kpi-grid" style={{ marginBottom: 0 }}>
                <div className="f-kpi-card">
                  <div className="f-kpi-label">Object Types</div>
                  <div className="f-kpi-value">{physicalTypes.length}</div>
                  <div className="f-kpi-sub">+ {virtualTypes.length} virtual [Log] types</div>
                </div>
                <div className="f-kpi-card">
                  <div className="f-kpi-label">Link Types</div>
                  <div className="f-kpi-value">{linkTypes.length}</div>
                  <div className="f-kpi-sub">FK, Join &amp; Virtual Audit Links</div>
                </div>
                <div className="f-kpi-card">
                  <div className="f-kpi-label">Action Types</div>
                  <div className="f-kpi-value">{actionTypes.length}</div>
                  <div className="f-kpi-sub">
                    {actionTypes.filter((a) => a.ai?.exposeToAgents).length} MCP agent-exposed
                  </div>
                </div>
                <div className="f-kpi-card">
                  <div className="f-kpi-label">Function Types</div>
                  <div className="f-kpi-value">{functionTypes.length}</div>
                  <div className="f-kpi-sub">Scenario-aware read-only compute</div>
                </div>
                <div className="f-kpi-card">
                  <div className="f-kpi-label">Interfaces &amp; Shared Props</div>
                  <div className="f-kpi-value">
                    {interfaceTypes.length} / {sharedProperties.length}
                  </div>
                  <div className="f-kpi-sub">Polymorphic contracts</div>
                </div>
                <div className="f-kpi-card">
                  <div className="f-kpi-label">Automations</div>
                  <div className="f-kpi-value">{automations.length}</div>
                  <div className="f-kpi-sub">Event &amp; cron triggers</div>
                </div>
              </div>
            </div>

            <div className="f-panel">
              <div className="f-panel-header">
                <div className="f-panel-title">
                  <Icon icon="th-list" /> Object Type Catalog
                </div>
                <span className="f-muted" style={{ fontSize: 11.5 }}>
                  Click any Object Type to inspect properties, derived SQL, structs, links &amp; actions
                </span>
              </div>
              <div className="f-table-wrap">
                <HTMLTable compact striped interactive>
                  <thead>
                    <tr>
                      <th>API Name</th>
                      <th>Display Name</th>
                      <th>Primary Key</th>
                      <th>Interfaces</th>
                      <th>Properties</th>
                      <th>Capabilities</th>
                      <th>Actions</th>
                    </tr>
                  </thead>
                  <tbody>
                    {filteredObjectTypes.map((ot) => {
                      const derivedN = ot.propertyOrder.filter((k) => Boolean(ot.properties[k]?.derived)).length;
                      const structN = ot.propertyOrder.filter((k) => ot.properties[k]?.type?.base === "struct").length;
                      const geoN = ot.propertyOrder.filter((k) => ot.properties[k]?.type?.base === "geopoint").length;
                      return (
                        <tr
                          key={ot.apiName}
                          onClick={() => {
                            setSelectedOT(ot.apiName);
                            setSection("objects");
                          }}
                        >
                          <td className="f-mono" style={{ fontWeight: 600 }}>
                            {ot.apiName}
                          </td>
                          <td>{ot.displayName || "—"}</td>
                          <td className="f-mono">{ot.primaryKey}</td>
                          <td>
                            {(ot.implements ?? []).length > 0
                              ? ot.implements!.map((inf) => (
                                  <Tag key={inf} minimal style={{ marginRight: 4, fontSize: 10.5 }}>
                                    @{inf}
                                  </Tag>
                                ))
                              : "—"}
                          </td>
                          <td>{ot.propertyOrder.length}</td>
                          <td>
                            <div style={{ display: "flex", gap: 4, flexWrap: "wrap" }}>
                              {ot.virtual && <Tag minimal>Virtual [Log]</Tag>}
                              {geoN > 0 && (
                                <Tag minimal intent={Intent.SUCCESS}>
                                  PostGIS geopoint
                                </Tag>
                              )}
                              {derivedN > 0 && (
                                <Tag minimal intent={Intent.PRIMARY}>
                                  {derivedN} derived
                                </Tag>
                              )}
                              {structN > 0 && <Tag minimal>{structN} struct</Tag>}
                              {ot.datasource && (
                                <Tag minimal className="f-mono">
                                  {ot.datasource.connector}
                                </Tag>
                              )}
                            </div>
                          </td>
                          <td>
                            <Button
                              small
                              minimal
                              intent={Intent.PRIMARY}
                              icon="search-around"
                              onClick={(e) => {
                                e.stopPropagation();
                                onExploreType?.(ot.apiName);
                              }}
                            >
                              Explore
                            </Button>
                          </td>
                        </tr>
                      );
                    })}
                  </tbody>
                </HTMLTable>
              </div>
            </div>
          </>
        )}

        {section === "objects" && (
          <div style={{ display: "grid", gridTemplateColumns: "230px 1fr", gap: 12, alignItems: "start" }}>
            <div className="f-panel" style={{ padding: 0, overflow: "hidden" }}>
              <div className="f-section-header">Object Types ({filteredObjectTypes.length})</div>
              {filteredObjectTypes.map((ot) => (
                <button
                  key={ot.apiName}
                  type="button"
                  className={`f-list-item ${selectedOT === ot.apiName ? "active" : ""}`}
                  onClick={() => setSelectedOT(ot.apiName)}
                >
                  <div style={{ display: "flex", alignItems: "center", justifyContent: "space-between" }}>
                    <span className="f-mono" style={{ fontWeight: 600 }}>
                      {ot.apiName}
                    </span>
                    {ot.virtual && (
                      <Tag minimal style={{ fontSize: 9.5 }}>
                        [Log]
                      </Tag>
                    )}
                  </div>
                  <span className="f-muted" style={{ fontSize: 11 }}>
                    {ot.displayName || ot.apiName} · {ot.propertyOrder.length} props
                  </span>
                </button>
              ))}
            </div>

            {activeOT ? (
              <div className="f-panel">
                <div className="f-panel-header">
                  <div>
                    <div className="f-panel-title">
                      <Icon icon={activeOT.virtual ? "history" : "cube"} color="#2d72d2" />
                      {activeOT.displayName || activeOT.apiName}
                      <Tag minimal className="f-mono">
                        {activeOT.apiName}
                      </Tag>
                      {activeOT.rid && (
                        <Tag minimal className="f-mono" style={{ fontSize: 10 }}>
                          {activeOT.rid}
                        </Tag>
                      )}
                    </div>
                    <div className="f-muted" style={{ fontSize: 11.5, marginTop: 3 }}>
                      PK: <code>{activeOT.primaryKey}</code> · Title: <code>{activeOT.titleProperty || activeOT.primaryKey}</code>
                      {activeOT.datasource && (
                        <>
                          {" "}
                          · Datasource: <code>{activeOT.datasource.connector}/{activeOT.datasource.table}</code> (
                          {activeOT.datasource.conflictStrategy})
                        </>
                      )}
                    </div>
                  </div>
                  <Button
                    small
                    intent={Intent.PRIMARY}
                    icon="search-around"
                    onClick={() => onExploreType?.(activeOT.apiName)}
                  >
                    Open in Object Explorer
                  </Button>
                </div>

                <Tabs id="oma-ot-tabs" selectedTabId={otTab} onChange={(id) => setOtTab(String(id))}>
                  <Tab
                    id="properties"
                    title={`Properties (${activeOT.propertyOrder.length})`}
                    panel={
                      <div className="f-table-wrap">
                        <HTMLTable compact striped>
                          <thead>
                            <tr>
                              <th>Property</th>
                              <th>Type</th>
                              <th>Shared / ValueType</th>
                              <th>Derived / Struct</th>
                              <th>Sensitivity</th>
                              <th>Required</th>
                            </tr>
                          </thead>
                          <tbody>
                            {activeOT.propertyOrder.map((pk) => {
                              const p = activeOT.properties[pk];
                              return (
                                <tr key={pk}>
                                  <td className="f-mono" style={{ fontWeight: 600 }}>
                                    {p.apiName}
                                    {p.apiName === activeOT.primaryKey && (
                                      <Tag minimal intent={Intent.PRIMARY} style={{ marginLeft: 5, fontSize: 9.5 }}>
                                        PK
                                      </Tag>
                                    )}
                                  </td>
                                  <td className="f-mono">{formatTypeRef(p)}</td>
                                  <td>
                                    {p.sharedProperty && (
                                      <Tag minimal intent={Intent.PRIMARY} style={{ marginRight: 4, fontSize: 10 }}>
                                        sp:{p.sharedProperty}
                                      </Tag>
                                    )}
                                    {p.valueType && (
                                      <Tag minimal style={{ fontSize: 10 }}>
                                        vt:{p.valueType}
                                      </Tag>
                                    )}
                                    {!p.sharedProperty && !p.valueType && "—"}
                                  </td>
                                  <td className="f-mono" style={{ fontSize: 11 }}>
                                    {p.derived?.select && (
                                      <Tag minimal intent={Intent.PRIMARY}>
                                        select({p.derived.select.link}.{p.derived.select.property})
                                      </Tag>
                                    )}
                                    {p.derived?.aggregate && (
                                      <Tag minimal intent={Intent.PRIMARY}>
                                        {p.derived.aggregate.op}({p.derived.aggregate.link}
                                        {p.derived.aggregate.property ? `.${p.derived.aggregate.property}` : ""})
                                      </Tag>
                                    )}
                                    {p.derived?.expr && (
                                      <Tag minimal intent={Intent.PRIMARY}>
                                        expr({p.derived.expr.op})
                                      </Tag>
                                    )}
                                    {p.fields && (
                                      <span className="f-muted">
                                        {`{ ${(p.fieldOrder ?? Object.keys(p.fields)).join(", ")} }`}
                                      </span>
                                    )}
                                    {!p.derived && !p.fields && "—"}
                                  </td>
                                  <td>
                                    <Tag minimal intent={sensitivityIntent(p.sensitivity)} style={{ fontSize: 10.5 }}>
                                      {p.sensitivity || "INTERNAL"}
                                    </Tag>
                                  </td>
                                  <td>{p.required ? "Yes" : "No"}</td>
                                </tr>
                              );
                            })}
                          </tbody>
                        </HTMLTable>
                      </div>
                    }
                  />
                  <Tab
                    id="links"
                    title={`Links (${activeOTLinks.length})`}
                    panel={
                      <div className="f-table-wrap">
                        <HTMLTable compact striped>
                          <thead>
                            <tr>
                              <th>Link API Name</th>
                              <th>From</th>
                              <th>To</th>
                              <th>Storage</th>
                            </tr>
                          </thead>
                          <tbody>
                            {activeOTLinks.map((lt) => (
                              <tr key={lt.apiName}>
                                <td className="f-mono">{lt.apiName}</td>
                                <td className="f-mono">
                                  {lt.from.objectType}.{lt.from.apiName} ({lt.from.cardinality})
                                </td>
                                <td className="f-mono">
                                  {lt.to.objectType}.{lt.to.apiName} ({lt.to.cardinality})
                                </td>
                                <td className="f-mono">
                                  {lt.foreignKey
                                    ? `FK ${lt.foreignKey.on}.${lt.foreignKey.property}`
                                    : lt.joinTable
                                      ? `Join ${lt.joinTable.table}`
                                      : lt.virtual
                                        ? "Virtual [Log]"
                                        : "—"}
                                </td>
                              </tr>
                            ))}
                          </tbody>
                        </HTMLTable>
                      </div>
                    }
                  />
                  <Tab
                    id="actions"
                    title={`Bound Actions (${activeOTActions.length})`}
                    panel={
                      activeOTActions.length === 0 ? (
                        <NonIdealState icon="play" title="No bound actions" description="No ActionTypes take this ObjectType directly as an objectRef parameter." />
                      ) : (
                        <div className="f-table-wrap">
                          <HTMLTable compact striped>
                            <thead>
                              <tr>
                                <th>Action</th>
                                <th>Display Name</th>
                                <th>Implementation</th>
                                <th>Governance</th>
                              </tr>
                            </thead>
                            <tbody>
                              {activeOTActions.map((a) => (
                                <tr key={a.apiName}>
                                  <td className="f-mono" style={{ fontWeight: 600 }}>
                                    {a.apiName}
                                  </td>
                                  <td>{a.displayName || "—"}</td>
                                  <td className="f-mono">
                                    {a.function ? `${a.function.runtime}:${a.function.ref}` : `${(a.rules ?? []).length} declarative rules`}
                                  </td>
                                  <td>
                                    {a.actionLog && (
                                      <Tag minimal intent={Intent.SUCCESS} style={{ marginRight: 4 }}>
                                        [Log]
                                      </Tag>
                                    )}
                                    {a.ai?.exposeToAgents && (
                                      <Tag minimal intent={Intent.PRIMARY} style={{ marginRight: 4 }}>
                                        MCP
                                      </Tag>
                                    )}
                                    {a.ai?.requireHumanConfirmation && (
                                      <Tag minimal intent={Intent.WARNING}>
                                        Scenario Approval
                                      </Tag>
                                    )}
                                  </td>
                                </tr>
                              ))}
                            </tbody>
                          </HTMLTable>
                        </div>
                      )
                    }
                  />
                </Tabs>
              </div>
            ) : (
              <NonIdealState icon="cube" title="Select an Object Type" />
            )}
          </div>
        )}

        {section === "interfaces" && (
          <div className="f-panel">
            <div className="f-panel-header">
              <div className="f-panel-title">
                <Icon icon="layers" color="#2d72d2" /> Interface Types ({interfaceTypes.length})
              </div>
            </div>
            <div className="f-table-wrap">
              <HTMLTable compact striped>
                <thead>
                  <tr>
                    <th>Interface</th>
                    <th>Display Name</th>
                    <th>Properties</th>
                    <th>Implementors</th>
                  </tr>
                </thead>
                <tbody>
                  {interfaceTypes.map((inf) => {
                    const impls = objectTypes.filter((o) => (o.implements ?? []).includes(inf.apiName));
                    return (
                      <tr key={inf.apiName}>
                        <td className="f-mono" style={{ fontWeight: 600 }}>
                          @{inf.apiName}
                        </td>
                        <td>{inf.displayName || "—"}</td>
                        <td className="f-mono">{inf.propertyOrder.join(", ")}</td>
                        <td>
                          {impls.map((o) => (
                            <Tag key={o.apiName} minimal intent={Intent.PRIMARY} style={{ marginRight: 4 }}>
                              {o.apiName}
                            </Tag>
                          ))}
                        </td>
                      </tr>
                    );
                  })}
                </tbody>
              </HTMLTable>
            </div>
          </div>
        )}

        {section === "shared" && (
          <div className="f-panel">
            <div className="f-panel-header">
              <div className="f-panel-title">
                <Icon icon="properties" color="#2d72d2" /> Shared Properties ({sharedProperties.length})
              </div>
            </div>
            <div className="f-table-wrap">
              <HTMLTable compact striped>
                <thead>
                  <tr>
                    <th>API Name</th>
                    <th>Display Name</th>
                    <th>Type</th>
                    <th>ValueType</th>
                    <th>Sensitivity</th>
                    <th>Description</th>
                  </tr>
                </thead>
                <tbody>
                  {sharedProperties.map((sp) => (
                    <tr key={sp.apiName}>
                      <td className="f-mono" style={{ fontWeight: 600 }}>
                        {sp.apiName}
                      </td>
                      <td>{sp.displayName || "—"}</td>
                      <td className="f-mono">{formatTypeRef(sp)}</td>
                      <td className="f-mono">{sp.valueType || "—"}</td>
                      <td>
                        <Tag minimal intent={sensitivityIntent(sp.sensitivity)}>
                          {sp.sensitivity || "INTERNAL"}
                        </Tag>
                      </td>
                      <td className="f-muted">{sp.description || "—"}</td>
                    </tr>
                  ))}
                </tbody>
              </HTMLTable>
            </div>
          </div>
        )}

        {section === "links" && (
          <div className="f-panel">
            <div className="f-panel-header">
              <div className="f-panel-title">
                <Icon icon="link" color="#2d72d2" /> Link Types ({linkTypes.length})
              </div>
            </div>
            <div className="f-table-wrap">
              <HTMLTable compact striped>
                <thead>
                  <tr>
                    <th>API Name</th>
                    <th>From Side</th>
                    <th>To Side</th>
                    <th>Backing</th>
                  </tr>
                </thead>
                <tbody>
                  {linkTypes.map((lt) => (
                    <tr key={lt.apiName}>
                      <td className="f-mono" style={{ fontWeight: 600 }}>
                        {lt.apiName}
                      </td>
                      <td className="f-mono">
                        {lt.from.objectType}.{lt.from.apiName} ({lt.from.cardinality})
                      </td>
                      <td className="f-mono">
                        {lt.to.objectType}.{lt.to.apiName} ({lt.to.cardinality})
                      </td>
                      <td className="f-mono">
                        {lt.foreignKey
                          ? `FK ${lt.foreignKey.on}.${lt.foreignKey.property}`
                          : lt.joinTable
                            ? `Join ${lt.joinTable.table}`
                            : lt.virtual
                              ? "Virtual [Log]"
                              : "—"}
                      </td>
                    </tr>
                  ))}
                </tbody>
              </HTMLTable>
            </div>
          </div>
        )}

        {section === "actions" && (
          <div className="f-panel">
            <div className="f-panel-header">
              <div className="f-panel-title">
                <Icon icon="play" color="#2d72d2" /> Action Types ({actionTypes.length})
              </div>
            </div>
            <div className="f-table-wrap">
              <HTMLTable compact striped>
                <thead>
                  <tr>
                    <th>API Name</th>
                    <th>Display Name</th>
                    <th>Parameters</th>
                    <th>Execution</th>
                    <th>Governance / AI</th>
                  </tr>
                </thead>
                <tbody>
                  {actionTypes.map((a) => (
                    <tr key={a.apiName}>
                      <td className="f-mono" style={{ fontWeight: 600 }}>
                        {a.apiName}
                      </td>
                      <td>
                        <div>{a.displayName || "—"}</div>
                        {a.description && (
                          <div className="f-muted" style={{ fontSize: 11 }}>
                            {a.description}
                          </div>
                        )}
                      </td>
                      <td className="f-mono" style={{ fontSize: 11 }}>
                        {a.paramOrder.join(", ")}
                      </td>
                      <td className="f-mono">
                        {a.function ? `${a.function.runtime}:${a.function.ref}` : `${(a.rules ?? []).length} rules`}
                      </td>
                      <td>
                        {a.actionLog && (
                          <Tag minimal intent={Intent.SUCCESS} style={{ marginRight: 4 }}>
                            [Log]
                          </Tag>
                        )}
                        {a.ai?.exposeToAgents && (
                          <Tag minimal intent={Intent.PRIMARY} style={{ marginRight: 4 }}>
                            MCP
                          </Tag>
                        )}
                        {a.ai?.requireHumanConfirmation && (
                          <Tag minimal intent={Intent.WARNING}>
                            Human Approval
                          </Tag>
                        )}
                      </td>
                    </tr>
                  ))}
                </tbody>
              </HTMLTable>
            </div>
          </div>
        )}

        {section === "functions" && (
          <div className="f-panel">
            <div className="f-panel-header">
              <div className="f-panel-title">
                <Icon icon="function" color="#2d72d2" /> Read-Only Function Types ({functionTypes.length})
              </div>
            </div>
            {functionTypes.length === 0 ? (
              <NonIdealState icon="function" title="No FunctionTypes declared" description="Switch to supply_chain ontology to inspect assessDisruptionImpact and simulateNetworkResilience." />
            ) : (
              <div className="f-table-wrap">
                <HTMLTable compact striped>
                  <thead>
                    <tr>
                      <th>API Name</th>
                      <th>Runtime</th>
                      <th>Parameters</th>
                      <th>Output</th>
                      <th>AI Exposure</th>
                    </tr>
                  </thead>
                  <tbody>
                    {functionTypes.map((f) => (
                      <tr key={f.apiName}>
                        <td className="f-mono" style={{ fontWeight: 600 }}>
                          {f.apiName}
                          <div className="f-muted" style={{ fontFamily: "inherit", fontWeight: 400, fontSize: 11 }}>
                            {f.description}
                          </div>
                        </td>
                        <td className="f-mono">
                          {f.function.runtime}:{f.function.ref}
                        </td>
                        <td className="f-mono" style={{ fontSize: 11 }}>
                          {f.paramOrder.map((p) => `${p}: ${f.parameters[p]?.type.objectType || f.parameters[p]?.type.value?.base || f.parameters[p]?.type.kind}`).join(", ")}
                        </td>
                        <td className="f-mono" style={{ fontSize: 11 }}>
                          {f.output.type.value?.base || f.output.type.kind}
                          {f.output.fieldOrder && ` {${f.output.fieldOrder.length} fields}`}
                        </td>
                        <td>
                          {f.ai?.exposeToAgents ? (
                            <Tag minimal intent={Intent.PRIMARY}>
                              MCP Exposed
                            </Tag>
                          ) : (
                            "—"
                          )}
                        </td>
                      </tr>
                    ))}
                  </tbody>
                </HTMLTable>
              </div>
            )}
          </div>
        )}

        {section === "values" && (
          <div className="f-panel">
            <div className="f-panel-header">
              <div className="f-panel-title">
                <Icon icon="tag" color="#2d72d2" /> Value Types ({valueTypes.length})
              </div>
            </div>
            <div className="f-table-wrap">
              <HTMLTable compact striped>
                <thead>
                  <tr>
                    <th>API Name</th>
                    <th>Base Type</th>
                    <th>Constraints</th>
                  </tr>
                </thead>
                <tbody>
                  {valueTypes.map((vt) => (
                    <tr key={vt.apiName}>
                      <td className="f-mono" style={{ fontWeight: 600 }}>
                        {vt.apiName}
                      </td>
                      <td className="f-mono">{vt.baseType}</td>
                      <td className="f-mono" style={{ fontSize: 11 }}>
                        {vt.constraints?.enum ? `enum: [${vt.constraints.enum.join(", ")}]` : JSON.stringify(vt.constraints ?? {})}
                      </td>
                    </tr>
                  ))}
                </tbody>
              </HTMLTable>
            </div>
          </div>
        )}

        {section === "automations" && (
          <div className="f-panel">
            <div className="f-panel-header">
              <div className="f-panel-title">
                <Icon icon="automatic-updates" color="#2d72d2" /> Automate Rules ({automations.length})
              </div>
            </div>
            {automations.length === 0 ? (
              <NonIdealState icon="automatic-updates" title="No Automations declared" />
            ) : (
              <div className="f-table-wrap">
                <HTMLTable compact striped>
                  <thead>
                    <tr>
                      <th>API Name</th>
                      <th>Enabled</th>
                      <th>Trigger</th>
                      <th>Condition (CEL)</th>
                      <th>Target Action</th>
                    </tr>
                  </thead>
                  <tbody>
                    {automations.map((au) => (
                      <tr key={au.apiName}>
                        <td className="f-mono" style={{ fontWeight: 600 }}>
                          {au.apiName}
                        </td>
                        <td>
                          <Tag minimal intent={au.enabled ? Intent.SUCCESS : Intent.NONE}>
                            {au.enabled ? "ACTIVE" : "DISABLED"}
                          </Tag>
                        </td>
                        <td className="f-mono" style={{ fontSize: 11 }}>
                          {au.trigger.event
                            ? `${au.trigger.event.objectType} ON ${au.trigger.event.on}`
                            : `CRON ${au.trigger.schedule?.cron}`}
                        </td>
                        <td className="f-mono" style={{ fontSize: 11 }}>
                          {au.trigger.event?.condition || "—"}
                        </td>
                        <td className="f-mono">{au.action.type}</td>
                      </tr>
                    ))}
                  </tbody>
                </HTMLTable>
              </div>
            )}
          </div>
        )}

        {section === "graph" && (
          <div className="f-panel" style={{ padding: 0, overflow: "hidden" }}>
            <div className="f-panel-header" style={{ padding: "10px 14px", marginBottom: 0 }}>
              <div className="f-panel-title">
                <Icon icon="diagram-tree" color="#2d72d2" /> Interactive Ontology Schema Graph (@xyflow/react)
              </div>
              <div style={{ display: "flex", gap: 6, alignItems: "center" }}>
                <span className="f-muted" style={{ fontSize: 11.5 }}>
                  Drag nodes, zoom/pan, or click any ObjectType to highlight its links
                </span>
                {selectedOT && (
                  <Button small intent={Intent.PRIMARY} onClick={() => setSection("objects")}>
                    Inspect {selectedOT}
                  </Button>
                )}
              </div>
            </div>
            <div style={{ height: 560, width: "100%", background: "#f6f7f9" }}>
              <ReactFlow
                nodes={rfNodes}
                edges={rfEdges}
                fitView
                onNodeClick={(_, node) => setSelectedOT(node.id)}
              >
                <Background color="#d3d8de" gap={18} />
                <Controls />
                <MiniMap nodeColor="#2d72d2" maskColor="rgba(28, 33, 39, 0.08)" />
              </ReactFlow>
            </div>
          </div>
        )}

        {section === "versions" && (
          <>
            <div className="f-panel">
              <div className="f-panel-header">
                <div className="f-panel-title">
                  <Icon icon="git-commit" color="#2d72d2" /> Published Versions &amp; Schema Diff
                </div>
                <div style={{ display: "flex", gap: 8, alignItems: "center" }}>
                  <HTMLSelect value={baseVer} onChange={(e) => setBaseVer(Number(e.target.value))}>
                    {versions.map((v) => (
                      <option key={v.version} value={v.version}>
                        Base v{v.version}
                      </option>
                    ))}
                  </HTMLSelect>
                  <span>→</span>
                  <HTMLSelect value={targetVer} onChange={(e) => setTargetVer(Number(e.target.value))}>
                    {versions.map((v) => (
                      <option key={v.version} value={v.version}>
                        Target v{v.version}
                      </option>
                    ))}
                  </HTMLSelect>
                  <Button small intent={Intent.PRIMARY} onClick={() => void runVersionDiff()}>
                    Compare Versions
                  </Button>
                </div>
              </div>
              {diffErr && (
                <Callout intent={Intent.DANGER} style={{ marginBottom: 10 }}>
                  {diffErr}
                </Callout>
              )}
              <div className="f-table-wrap">
                <HTMLTable compact striped>
                  <thead>
                    <tr>
                      <th>Version</th>
                      <th>Status</th>
                      <th>Git Commit</th>
                      <th>Checksum</th>
                      <th>Published By</th>
                      <th>Published At</th>
                    </tr>
                  </thead>
                  <tbody>
                    {versions.map((v) => (
                      <tr key={v.version}>
                        <td className="f-mono" style={{ fontWeight: 600 }}>
                          v{v.version}
                        </td>
                        <td>
                          <Tag minimal intent={v.status === "ACTIVE" ? Intent.SUCCESS : Intent.NONE}>
                            {v.status}
                          </Tag>
                        </td>
                        <td className="f-mono">{v.gitCommit || "—"}</td>
                        <td className="f-mono">{(v.checksum || "").slice(0, 12)}</td>
                        <td className="f-mono">{v.publishedBy}</td>
                        <td className="f-mono">{new Date(v.publishedAt).toLocaleString()}</td>
                      </tr>
                    ))}
                  </tbody>
                </HTMLTable>
              </div>

              {diffRes && (
                <div style={{ marginTop: 12 }}>
                  {(() => {
                    const changes = diffRes.changeset?.changes ?? [];
                    return (
                      <>
                        <div style={{ fontWeight: 600, marginBottom: 6 }}>
                          Diff v{diffRes.baseVersion} → v{diffRes.targetVersion} ({changes.length} changes)
                        </div>
                        {changes.length === 0 ? (
                          <Callout intent={Intent.SUCCESS}>No schema differences between selected versions.</Callout>
                        ) : (
                          <div className="f-table-wrap">
                            <HTMLTable compact striped>
                              <thead>
                                <tr>
                                  <th>Kind</th>
                                  <th>Path</th>
                                  <th>Breaking</th>
                                  <th>Detail</th>
                                </tr>
                              </thead>
                              <tbody>
                                {changes.map((c, idx) => (
                                  <tr key={idx}>
                                    <td className="f-mono">{c.kind}</td>
                                    <td className="f-mono">{c.path}</td>
                                    <td>
                                      {c.breaking ? (
                                        <Tag intent={Intent.DANGER}>BREAKING</Tag>
                                      ) : (
                                        <Tag minimal intent={Intent.SUCCESS}>
                                          SAFE
                                        </Tag>
                                      )}
                                    </td>
                                    <td>{c.detail || "—"}</td>
                                  </tr>
                                ))}
                              </tbody>
                            </HTMLTable>
                          </div>
                        )}
                      </>
                    );
                  })()}
                </div>
              )}
            </div>

            <div style={{ display: "grid", gridTemplateColumns: "1fr 1fr", gap: 12 }}>
              <div className="f-panel">
                <div className="f-panel-header">
                  <div className="f-panel-title">
                    <Icon icon="git-branch" /> Branches ({branches.length})
                  </div>
                </div>
                {branches.length === 0 ? (
                  <div className="f-muted">No non-main draft branches published.</div>
                ) : (
                  <div style={{ display: "flex", flexDirection: "column", gap: 6 }}>
                    {branches.map((b) => (
                      <div key={b.name} style={{ display: "flex", justifyContent: "space-between", alignItems: "center" }}>
                        <span className="f-mono">
                          {b.name} (base v{b.baseVersion} → head v{b.headVersion}, {b.status})
                        </span>
                        <Button small minimal onClick={() => void runBranchDiff(b.name)}>
                          Diff vs main
                        </Button>
                      </div>
                    ))}
                    {branchChanges && (
                      <pre className="f-code-box">
                        {selectedBranch}: {JSON.stringify(branchChanges, null, 2)}
                      </pre>
                    )}
                  </div>
                )}
              </div>

              <div className="f-panel">
                <div className="f-panel-header">
                  <div className="f-panel-title">
                    <Icon icon="exchange" /> Applied Migrations ({migrations.length})
                  </div>
                </div>
                {migrations.length === 0 ? (
                  <div className="f-muted">No breaking schema migrations recorded.</div>
                ) : (
                  <div className="f-table-wrap">
                    <HTMLTable compact>
                      <thead>
                        <tr>
                          <th>Key</th>
                          <th>Version</th>
                          <th>Applied At</th>
                        </tr>
                      </thead>
                      <tbody>
                        {migrations.map((m) => (
                          <tr key={m.key}>
                            <td className="f-mono">{m.key}</td>
                            <td>v{m.version}</td>
                            <td className="f-mono">{new Date(m.appliedAt).toLocaleString()}</td>
                          </tr>
                        ))}
                      </tbody>
                    </HTMLTable>
                  </div>
                )}
              </div>
            </div>
          </>
        )}
      </div>
    </div>
  );
}
