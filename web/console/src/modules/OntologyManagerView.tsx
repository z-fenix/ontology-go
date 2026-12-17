import {
  ArrowRight,
  Box,
  Database,
  FileCode2,
  GitBranch,
  GitCompare,
  Layers,
  Link2,
  Search,
  Sparkles,
  Workflow,
  Zap,
} from "lucide-react";
import { useEffect, useMemo, useState } from "react";
import { diffBranch, diffVersions, listBranches, listMigrations, listVersions, type SessionConfig } from "../api";
import { OntologyTopologyGraph } from "../components/OntologyTopologyGraph";
import {
  Badge,
  Button,
  Callout,
  Card,
  CardBody,
  CardHeader,
  Drawer,
  EmptyState,
  Input,
  SegmentedControl,
  Select,
  type BadgeTone,
} from "../design-system";
import type {
  AppliedMigration,
  BranchRecord,
  CompiledOntology,
  Property,
  SpecChange,
  VersionDiffResult,
  VersionRecord,
} from "../types";

type AssetKind = "object" | "link" | "action" | "function" | "interface" | "automation" | "connector";

interface SelectedAsset {
  kind: AssetKind;
  id: string;
}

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

function sensitivityTone(s?: string): BadgeTone {
  switch (s) {
    case "RESTRICTED":
      return "red";
    case "CONFIDENTIAL":
      return "amber";
    case "INTERNAL":
      return "blue";
    default:
      return "neutral";
  }
}

export function OntologyManagerView({ ontology, session, onExploreType }: OntologyManagerViewProps) {
  const objectTypes = useMemo(() => {
    const all = Object.values(ontology.objectTypes ?? {});
    return [...all].sort((a, b) => {
      const aScore = (a.virtual ? 2 : 0) + (a.apiName.endsWith("Log") ? 1 : 0);
      const bScore = (b.virtual ? 2 : 0) + (b.apiName.endsWith("Log") ? 1 : 0);
      return aScore - bScore || a.apiName.localeCompare(b.apiName);
    });
  }, [ontology]);
  const linkTypes = useMemo(() => Object.values(ontology.linkTypes ?? {}), [ontology]);
  const actionTypes = useMemo(() => Object.values(ontology.actionTypes ?? {}), [ontology]);
  const functionTypes = useMemo(() => Object.values(ontology.functionTypes ?? {}), [ontology]);
  const interfaceTypes = useMemo(() => Object.values(ontology.interfaceTypes ?? {}), [ontology]);
  const automations = useMemo(() => Object.values(ontology.automations ?? {}), [ontology]);
  const connectors = useMemo(() => Object.entries(ontology.connectors ?? {}), [ontology]);

  const [search, setSearch] = useState("");
  const [selected, setSelected] = useState<SelectedAsset>(() => ({
    kind: "object",
    id: objectTypes[0]?.apiName ?? "",
  }));
  const [viewMode, setViewMode] = useState<"contract" | "er">("contract");

  // GitOps Diff / YAML / Migrations slide-over drawer
  const [drawerOpen, setDrawerOpen] = useState(false);
  const [drawerTab, setDrawerTab] = useState<"diff" | "yaml" | "migrations">("diff");
  const [versions, setVersions] = useState<VersionRecord[]>([]);
  const [branches, setBranches] = useState<BranchRecord[]>([]);
  const [migrations, setMigrations] = useState<AppliedMigration[]>([]);
  const [baseVer, setBaseVer] = useState<number>(Math.max(1, ontology.version - 1));
  const [targetVer, setTargetVer] = useState<number>(ontology.version);
  const [diffRes, setDiffRes] = useState<VersionDiffResult | null>(null);
  const [selectedBranch, setSelectedBranch] = useState<string>("");
  const [branchChanges, setBranchChanges] = useState<SpecChange[] | null>(null);
  const [diffErr, setDiffErr] = useState<string>("");

  useEffect(() => {
    const firstOT = objectTypes[0]?.apiName ?? "";
    setSelected({ kind: "object", id: firstOT });
    setTargetVer(ontology.version);
    setBaseVer(Math.max(1, ontology.version - 1));
  }, [ontology.apiName, ontology.version, objectTypes]);

  useEffect(() => {
    let cancelled = false;
    void (async () => {
      try {
        const [v, b, m] = await Promise.all([
          listVersions(session).catch(() => []),
          listBranches(session).catch(() => []),
          listMigrations(session).catch(() => []),
        ]);
        if (cancelled) return;
        setVersions(v);
        setBranches(b);
        setMigrations(m);
      } catch {
        // ignore optional metadata endpoints
      }
    })();
    return () => {
      cancelled = true;
    };
  }, [session.ontology, session.token]);

  const runVersionDiff = async (fromV: number, toV: number) => {
    setDiffErr("");
    setBranchChanges(null);
    try {
      const res = await diffVersions(session, toV, fromV);
      setDiffRes(res);
    } catch (e) {
      setDiffErr((e as Error).message);
      setDiffRes(null);
    }
  };

  const runBranchDiff = async (br: string) => {
    setSelectedBranch(br);
    setDiffErr("");
    setDiffRes(null);
    try {
      const ch = await diffBranch(session, br);
      setBranchChanges(ch);
    } catch (e) {
      setDiffErr((e as Error).message);
      setBranchChanges(null);
    }
  };

  const openGitOpsDrawer = () => {
    setDrawerOpen(true);
    if (versions.length >= 2 && !diffRes && !branchChanges) {
      void runVersionDiff(Math.max(1, ontology.version - 1), ontology.version);
    }
  };

  const q = search.trim().toLowerCase();
  const matches = (name: string, display?: string) =>
    !q || name.toLowerCase().includes(q) || (display || "").toLowerCase().includes(q);

  const filteredObjects = objectTypes.filter((o) => matches(o.apiName, o.displayName));
  const filteredLinks = linkTypes.filter((l) => matches(l.apiName));
  const filteredActions = actionTypes.filter((a) => matches(a.apiName, a.displayName));
  const filteredFunctions = functionTypes.filter((f) => matches(f.apiName, f.displayName));
  const filteredInterfaces = interfaceTypes.filter((i) => matches(i.apiName, i.displayName));
  const filteredAutomations = automations.filter((a) => matches(a.apiName, a.displayName));

  const currentOT = selected.kind === "object" ? ontology.objectTypes[selected.id] ?? objectTypes[0] : null;
  const currentLink = selected.kind === "link" ? ontology.linkTypes[selected.id] : null;
  const currentAction = selected.kind === "action" ? ontology.actionTypes[selected.id] : null;
  const currentFunction = selected.kind === "function" ? ontology.functionTypes?.[selected.id] : null;
  const currentInterface = selected.kind === "interface" ? ontology.interfaceTypes?.[selected.id] : null;
  const currentAutomation = selected.kind === "automation" ? ontology.automations?.[selected.id] : null;
  const currentConnector = selected.kind === "connector" ? ontology.connectors?.[selected.id] : null;

  const relatedLinks = useMemo(() => {
    if (!currentOT) return [];
    return linkTypes.filter((l) => l.from.objectType === currentOT.apiName || l.to.objectType === currentOT.apiName);
  }, [currentOT, linkTypes]);

  const relatedActions = useMemo(() => {
    if (!currentOT) return [];
    return actionTypes.filter((a) =>
      Object.values(a.parameters ?? {}).some((p) => p.type.objectType === currentOT.apiName),
    );
  }, [currentOT, actionTypes]);

  const renderTreeBtn = (kind: AssetKind, id: string, label: string, sub?: string, prefix?: string, prefixColor?: string) => {
    const active = selected.kind === kind && selected.id === id;
    return (
      <button
        key={`${kind}:${id}`}
        type="button"
        onClick={() => {
          setSelected({ kind, id });
          if (kind !== "object") setViewMode("contract");
        }}
        className="flex items-center gap-2 w-full rounded-[6px] px-2.5 py-1.5 text-[12.5px] text-left cursor-pointer transition-colors"
        style={
          active
            ? { background: "var(--accent-soft)", color: "var(--accent-text)", fontWeight: 600 }
            : { background: "transparent", color: "var(--text-secondary)", fontWeight: 500 }
        }
      >
        <span className="font-mono-num text-[11px] shrink-0" style={{ color: active ? "var(--accent)" : prefixColor || "var(--text-faint)" }}>
          {prefix ?? (active ? "●" : "○")}
        </span>
        <span className="truncate font-mono-num text-[12px]">{label}</span>
        {sub && (
          <span className="ml-auto text-[11px] truncate max-w-[68px]" style={{ color: "var(--text-faint)" }}>
            {sub}
          </span>
        )}
      </button>
    );
  };

  return (
    <div className="flex flex-1 min-h-0 overflow-hidden">
      {/* ====================================================================
          LEFT COLLAPSIBLE ASSET TREE (248px)
          ==================================================================== */}
      <aside
        className="w-[248px] shrink-0 flex flex-col overflow-hidden"
        style={{ background: "var(--bg-surface)", borderRight: "1px solid var(--border-subtle)" }}
      >
        <div className="p-3 shrink-0" style={{ borderBottom: "1px solid var(--border-subtle)" }}>
          <div className="relative">
            <Search size={13} className="absolute left-2.5 top-2.5" style={{ color: "var(--text-muted)" }} />
            <Input
              value={search}
              onChange={(e) => setSearch(e.target.value)}
              placeholder="筛选对象、关系、动作或函数..."
              className="w-full pl-8"
            />
          </div>
        </div>

        <div className="flex-1 overflow-y-auto p-2 flex flex-col gap-3">
          <div>
            <div className="flex items-center justify-between px-2 py-1 text-[11px] font-semibold" style={{ color: "var(--text-faint)" }}>
              <span>对象类型 (Object Types)</span>
              <span className="font-mono-num">{filteredObjects.length}</span>
            </div>
            {filteredObjects.map((o) =>
              renderTreeBtn("object", o.apiName, o.apiName, o.displayName && o.displayName !== o.apiName ? o.displayName : undefined),
            )}
          </div>

          <div>
            <div className="flex items-center justify-between px-2 py-1 text-[11px] font-semibold" style={{ color: "var(--text-faint)" }}>
              <span>关系类型 (Link Types)</span>
              <span className="font-mono-num">{filteredLinks.length}</span>
            </div>
            {filteredLinks.map((l) => renderTreeBtn("link", l.apiName, l.apiName, undefined, "↔"))}
          </div>

          <div>
            <div className="flex items-center justify-between px-2 py-1 text-[11px] font-semibold" style={{ color: "var(--text-faint)" }}>
              <span>动作契约 (Action Types)</span>
              <span className="font-mono-num">{filteredActions.length}</span>
            </div>
            {filteredActions.map((a) => renderTreeBtn("action", a.apiName, a.apiName, undefined, "⚡", "var(--warning)"))}
          </div>

          {filteredFunctions.length > 0 && (
            <div>
              <div className="flex items-center justify-between px-2 py-1 text-[11px] font-semibold" style={{ color: "var(--text-faint)" }}>
                <span>可插拔函数 (Functions)</span>
                <span className="font-mono-num">{filteredFunctions.length}</span>
              </div>
              {filteredFunctions.map((f) => renderTreeBtn("function", f.apiName, f.apiName, undefined, "ƒ", "var(--ai)"))}
            </div>
          )}

          {filteredInterfaces.length > 0 && (
            <div>
              <div className="flex items-center justify-between px-2 py-1 text-[11px] font-semibold" style={{ color: "var(--text-faint)" }}>
                <span>接口契约 (Interfaces)</span>
                <span className="font-mono-num">{filteredInterfaces.length}</span>
              </div>
              {filteredInterfaces.map((i) => renderTreeBtn("interface", i.apiName, i.apiName, undefined, "◇"))}
            </div>
          )}

          {(filteredAutomations.length > 0 || connectors.length > 0) && (
            <div>
              <div className="flex items-center justify-between px-2 py-1 text-[11px] font-semibold" style={{ color: "var(--text-faint)" }}>
                <span>自动化与连接器</span>
                <span className="font-mono-num">{filteredAutomations.length + connectors.length}</span>
              </div>
              {filteredAutomations.map((a) => renderTreeBtn("automation", a.apiName, a.apiName, a.enabled ? "启用" : "停用", "⚙"))}
              {connectors.map(([name, c]) => renderTreeBtn("connector", name, name, c.kind, "⛁"))}
            </div>
          )}

          <div>
            <div className="flex items-center justify-between px-2 py-1 text-[11px] font-semibold" style={{ color: "var(--text-faint)" }}>
              <span>版本与 GitOps 分支</span>
              <span className="font-mono-num">{branches.length + 1}</span>
            </div>
            <button
              type="button"
              onClick={openGitOpsDrawer}
              className="flex items-center gap-2 w-full rounded-[6px] px-2.5 py-1.5 text-[12px] font-mono-num text-left cursor-pointer"
              style={{ color: "var(--text-secondary)" }}
            >
              <span style={{ color: "var(--success)" }}>●</span>
              <span className="truncate">main (v{ontology.version} · 已发布)</span>
            </button>
            {branches.map((br) => (
              <button
                key={br.name}
                type="button"
                onClick={() => {
                  setDrawerOpen(true);
                  setDrawerTab("diff");
                  void runBranchDiff(br.name);
                }}
                className="flex items-center gap-2 w-full rounded-[6px] px-2.5 py-1.5 text-[12px] font-mono-num text-left cursor-pointer"
                style={{ color: "var(--text-secondary)" }}
              >
                <span style={{ color: "var(--accent)" }}>⎇</span>
                <span className="truncate">{br.name}</span>
                <span className="ml-auto text-[10px]" style={{ color: "var(--text-faint)" }}>
                  {br.status}
                </span>
              </button>
            ))}
          </div>
        </div>
      </aside>

      {/* ====================================================================
          RIGHT WORKSPACE (Contract Details OR Interactive ReactFlow ER Graph)
          ==================================================================== */}
      <div className="flex-1 min-w-0 overflow-y-auto px-6 py-5 flex flex-col gap-4">
        {/* Top Context Bar */}
        <div className="flex items-center justify-between gap-3 flex-wrap">
          <div className="min-w-0">
            <div className="flex items-center gap-2 flex-wrap">
              <h1 className="text-[17px] font-bold m-0">
                {currentOT?.displayName ||
                  currentLink?.apiName ||
                  currentAction?.displayName ||
                  currentFunction?.displayName ||
                  currentInterface?.displayName ||
                  currentAutomation?.displayName ||
                  selected.id ||
                  ontology.displayName ||
                  ontology.apiName}
              </h1>
              {currentOT && <Badge tone="blue" mono>{currentOT.apiName}</Badge>}
              {currentOT?.authz?.fgaType && <Badge tone="green" mono>OpenFGA: {currentOT.authz.fgaType}</Badge>}
              {currentOT && Object.values(currentOT.properties ?? {}).some((p) => p.type?.base === "geopoint") && (
                <Badge tone="neutral" mono>PostGIS</Badge>
              )}
              {currentOT?.virtual && <Badge tone="ai">虚拟对象 ({currentOT.virtual.kind})</Badge>}
            </div>
            <div className="font-mono-num text-[11.5px] mt-1 truncate" style={{ color: "var(--text-muted)" }}>
              {currentOT
                ? `rid: ${currentOT.rid || `onto.ot.${ontology.apiName}.${currentOT.apiName}`} · pk: ${currentOT.primaryKey}${
                    currentOT.datasource ? ` · datasource: ${currentOT.datasource.connector}.${currentOT.datasource.table}` : ""
                  }`
                : `ontology: ${ontology.apiName} · v${ontology.version}${ontology.gitCommit ? ` · commit ${ontology.gitCommit.slice(0, 8)}` : ""}`}
            </div>
          </div>

          <div className="flex items-center gap-2 flex-wrap">
            <SegmentedControl
              value={viewMode}
              onChange={setViewMode}
              options={[
                { value: "contract", label: "契约详情" },
                { value: "er", label: "ER 拓扑图谱" },
              ]}
            />
            <Button icon={<GitCompare size={13} />} onClick={openGitOpsDrawer}>
              GitOps Diff / YAML
            </Button>
            {currentOT && onExploreType && (
              <Button variant="primary" onClick={() => onExploreType(currentOT.apiName)}>
                探索对象数据 <ArrowRight size={13} />
              </Button>
            )}
          </div>
        </div>

        {/* Mode 1: Layered ER Topology Graph */}
        {viewMode === "er" ? (
          <OntologyTopologyGraph
            ontology={ontology}
            selectedObjectType={currentOT?.apiName ?? ""}
            onSelectObjectType={(apiName) => setSelected({ kind: "object", id: apiName })}
          />
        ) : currentOT ? (
          /* Mode 2A: ObjectType Contract Details */
          <>
            {(() => {
              const propOrder = currentOT.propertyOrder?.length ? currentOT.propertyOrder : Object.keys(currentOT.properties ?? {});
              const propsList = propOrder.map((k) => currentOT.properties[k]).filter(Boolean);
              const derivedCount = propsList.filter((p) => Boolean(p.derived || p.derivedFrom)).length;
              const sensitiveCount = propsList.filter((p) => p.sensitivity === "CONFIDENTIAL" || p.sensitivity === "RESTRICTED").length;
              const hasGeo = propsList.some((p) => p.type?.base === "geopoint");

              return (
                <>
                  <div className="grid grid-cols-2 lg:grid-cols-4 gap-3">
                    <Card className="px-3.5 py-3">
                      <div className="text-[11.5px]" style={{ color: "var(--text-muted)" }}>属性契约字段</div>
                      <div className="font-mono-num text-[18px] font-bold mt-0.5">
                        {propsList.length}{" "}
                        <span className="text-[11.5px] font-medium" style={{ color: "var(--text-muted)" }}>
                          含 {derivedCount} 派生
                        </span>
                      </div>
                    </Card>
                    <Card className="px-3.5 py-3">
                      <div className="text-[11.5px]" style={{ color: "var(--text-muted)" }}>密级与脱敏字段</div>
                      <div className="font-mono-num text-[18px] font-bold mt-0.5">
                        {sensitiveCount}{" "}
                        <span className="text-[11.5px] font-medium" style={{ color: sensitiveCount > 0 ? "var(--warning-text)" : "var(--text-muted)" }}>
                          {sensitiveCount > 0 ? "受控脱敏" : "全部常规"}
                        </span>
                      </div>
                    </Card>
                    <Card className="px-3.5 py-3">
                      <div className="text-[11.5px]" style={{ color: "var(--text-muted)" }}>全文检索 / 空间索引</div>
                      <div className="font-mono-num text-[13.5px] font-semibold mt-1.5" style={{ color: "var(--success-text)" }}>
                        {currentOT.search?.enabled ? "PG FTS" : "基础索引"}
                        {hasGeo ? " + PostGIS" : ""}
                      </div>
                    </Card>
                    <Card className="px-3.5 py-3">
                      <div className="text-[11.5px]" style={{ color: "var(--text-muted)" }}>关联关系 / 写动作</div>
                      <div className="font-mono-num text-[18px] font-bold mt-0.5">
                        {relatedLinks.length} / {relatedActions.length}
                      </div>
                    </Card>
                  </div>

                  <Card className="overflow-hidden">
                    <CardHeader
                      title={
                        <>
                          <Box size={14} style={{ color: "var(--accent)" }} />
                          属性契约定义 (Properties)
                        </>
                      }
                      action={
                        <span className="font-mono-num text-[11.5px]" style={{ color: "var(--text-muted)" }}>
                          Schema v{ontology.version} · 强类型契约
                        </span>
                      }
                    />
                    <div className="overflow-x-auto">
                      <table className="console-table">
                        <thead>
                          <tr>
                            <th>属性标识 (apiName)</th>
                            <th>业务显示名称</th>
                            <th>数据类型</th>
                            <th>敏感分级</th>
                            <th>派生 / 约束规则</th>
                            <th>OpenFGA 可见性</th>
                          </tr>
                        </thead>
                        <tbody>
                          {propsList.map((p) => {
                            const isPK = p.apiName === currentOT.primaryKey;
                            const isTitle = p.apiName === currentOT.titleProperty;
                            const isDerived = Boolean(p.derived || p.derivedFrom);
                            const ruleParts: string[] = [];
                            if (isTitle) ruleParts.push("标题属性");
                            if (p.required) ruleParts.push("必填");
                            if (p.constraints?.enum) ruleParts.push(`enum[${p.constraints.enum.length}]`);
                            if (p.constraints?.regex) ruleParts.push(`regex: ${p.constraints.regex}`);
                            if (p.derived?.aggregate) ruleParts.push(`${p.derived.aggregate.op}(${p.derived.aggregate.link})`);
                            if (p.derived?.select) ruleParts.push(`${p.derived.select.link}.${p.derived.select.property}`);
                            if (p.derivedFrom) ruleParts.push(p.derivedFrom);

                            return (
                              <tr key={p.apiName}>
                                <td className="font-mono-num font-semibold">
                                  {p.apiName}
                                  {isPK && (
                                    <Badge tone="blue" className="ml-1.5 px-1.5 py-0 text-[10px]">
                                      PK
                                    </Badge>
                                  )}
                                </td>
                                <td>{p.displayName || p.apiName}</td>
                                <td>
                                  <Badge tone={isDerived ? "ai" : p.type?.base === "geopoint" ? "blue" : "neutral"} mono>
                                    {isDerived ? `derived · ${formatTypeRef(p)}` : formatTypeRef(p)}
                                  </Badge>
                                </td>
                                <td>
                                  <Badge tone={sensitivityTone(p.sensitivity)} mono>
                                    {p.sensitivity || "PUBLIC"}
                                  </Badge>
                                </td>
                                <td className="font-mono-num text-[11.5px]" style={{ color: isDerived ? "var(--ai-text)" : "var(--text-muted)" }}>
                                  {ruleParts.join(" · ") || "—"}
                                </td>
                                <td className="font-mono-num text-[12px]" style={{ color: p.visibleToRelation ? "var(--warning-text)" : "var(--text-muted)" }}>
                                  {p.visibleToRelation || "viewer"}
                                </td>
                              </tr>
                            );
                          })}
                        </tbody>
                      </table>
                    </div>
                  </Card>

                  <div className="grid grid-cols-1 lg:grid-cols-2 gap-4">
                    <Card>
                      <CardHeader
                        title={
                          <>
                            <Link2 size={14} style={{ color: "var(--accent)" }} />
                            关联关系 ({relatedLinks.length})
                          </>
                        }
                      />
                      <CardBody className="flex flex-col gap-2">
                        {relatedLinks.length === 0 ? (
                          <div className="text-[12px]" style={{ color: "var(--text-muted)" }}>暂无关联关系类型</div>
                        ) : (
                          relatedLinks.map((l) => {
                            const targetType = l.from.objectType === currentOT.apiName ? l.to.objectType : l.from.objectType;
                            return (
                              <div
                                key={l.apiName}
                                className="flex items-center justify-between gap-2 rounded-[7px] border px-3 py-2 text-[12.5px]"
                                style={{ borderColor: "var(--border-subtle)" }}
                              >
                                <div className="flex items-center gap-1.5 min-w-0">
                                  <span className="font-mono-num font-semibold truncate">{l.apiName}</span>
                                  <span style={{ color: "var(--text-muted)" }}>→</span>
                                  <Badge tone="blue" mono>{targetType}</Badge>
                                </div>
                                <Badge mono>
                                  {l.from.cardinality === "ONE" ? "1" : "N"} : {l.to.cardinality === "ONE" ? "1" : "N"}
                                </Badge>
                              </div>
                            );
                          })
                        )}
                      </CardBody>
                    </Card>

                    <Card>
                      <CardHeader
                        title={
                          <>
                            <Zap size={14} style={{ color: "var(--warning)" }} />
                            关联写动作与 AIP 治理 ({relatedActions.length})
                          </>
                        }
                      />
                      <CardBody className="flex flex-col gap-2">
                        {relatedActions.length === 0 ? (
                          <div className="text-[12px]" style={{ color: "var(--text-muted)" }}>暂无直接绑定该对象类型的动作契约</div>
                        ) : (
                          relatedActions.map((a) => (
                            <div
                              key={a.apiName}
                              onClick={() => setSelected({ kind: "action", id: a.apiName })}
                              className="flex items-center justify-between gap-2 rounded-[7px] border px-3 py-2 text-[12.5px] cursor-pointer"
                              style={{ borderColor: "var(--border-subtle)" }}
                            >
                              <div className="min-w-0">
                                <div className="font-mono-num font-semibold truncate">{a.apiName}</div>
                                <div className="text-[11.5px] truncate" style={{ color: "var(--text-muted)" }}>
                                  {a.function ? `运行时: ${a.function.runtime} (${a.function.ref})` : a.displayName || "声明式规则动作"}
                                </div>
                              </div>
                              <div className="flex items-center gap-1.5 shrink-0">
                                {a.ai?.exposeToAgents && <Badge tone="ai">AIP 可调用</Badge>}
                                {a.ai?.requireHumanConfirmation && <Badge tone="amber">需人工确认</Badge>}
                              </div>
                            </div>
                          ))
                        )}
                      </CardBody>
                    </Card>
                  </div>
                </>
              );
            })()}
          </>
        ) : currentLink ? (
          <Card>
            <CardHeader title={<><Link2 size={15} /> 关系契约：{currentLink.apiName}</>} />
            <CardBody className="grid grid-cols-1 md:grid-cols-2 gap-4 text-[12.5px]">
              <div className="rounded-lg border p-3.5" style={{ borderColor: "var(--border-subtle)", background: "var(--bg-surface-muted)" }}>
                <div className="text-[11.5px]" style={{ color: "var(--text-muted)" }}>源端 (From)</div>
                <div className="mt-1 font-mono-num font-bold text-[14px]">{currentLink.from.objectType}.{currentLink.from.apiName}</div>
                <Badge tone="blue" mono className="mt-2">{currentLink.from.cardinality}</Badge>
              </div>
              <div className="rounded-lg border p-3.5" style={{ borderColor: "var(--border-subtle)", background: "var(--bg-surface-muted)" }}>
                <div className="text-[11.5px]" style={{ color: "var(--text-muted)" }}>目标端 (To)</div>
                <div className="mt-1 font-mono-num font-bold text-[14px]">{currentLink.to.objectType}.{currentLink.to.apiName}</div>
                <Badge tone="green" mono className="mt-2">{currentLink.to.cardinality}</Badge>
              </div>
              {currentLink.foreignKey && (
                <div className="md:col-span-2 font-mono-num text-[12px]" style={{ color: "var(--text-secondary)" }}>
                  外键映射: on {currentLink.foreignKey.on} → {currentLink.foreignKey.property}
                </div>
              )}
              {currentLink.joinTable && (
                <div className="md:col-span-2 font-mono-num text-[12px]" style={{ color: "var(--text-secondary)" }}>
                  关联表: {currentLink.joinTable.connector}.{currentLink.joinTable.table} ({currentLink.joinTable.fromColumn} ↔ {currentLink.joinTable.toColumn})
                </div>
              )}
            </CardBody>
          </Card>
        ) : currentAction ? (
          <Card className="overflow-hidden">
            <CardHeader
              title={<><Zap size={15} style={{ color: "var(--warning)" }} /> 动作契约：{currentAction.apiName}</>}
              subtitle={currentAction.description || currentAction.displayName}
              action={
                <div className="flex gap-1.5">
                  {currentAction.function && <Badge tone="blue" mono>{currentAction.function.runtime}:{currentAction.function.ref}</Badge>}
                  {currentAction.ai?.exposeToAgents && <Badge tone="ai">AIP 可调用</Badge>}
                  {currentAction.ai?.requireHumanConfirmation && <Badge tone="amber">强制人工确认</Badge>}
                </div>
              }
            />
            <table className="console-table">
              <thead>
                <tr><th>参数标识</th><th>参数类型</th><th>必填</th><th>约束</th></tr>
              </thead>
              <tbody>
                {(currentAction.paramOrder ?? Object.keys(currentAction.parameters ?? {})).map((pk) => {
                  const p = currentAction.parameters[pk];
                  if (!p) return null;
                  return (
                    <tr key={pk}>
                      <td className="font-mono-num font-semibold">{p.apiName}</td>
                      <td>
                        <Badge tone="blue" mono>
                          {p.type.kind === "scalar" ? p.type.base : `${p.type.kind}<${p.type.objectType}>`}
                        </Badge>
                      </td>
                      <td>{p.required ? <Badge tone="red">必填</Badge> : <Badge>可选</Badge>}</td>
                      <td className="font-mono-num text-[11.5px]" style={{ color: "var(--text-muted)" }}>
                        {p.constraints ? JSON.stringify(p.constraints) : "—"}
                      </td>
                    </tr>
                  );
                })}
              </tbody>
            </table>
          </Card>
        ) : currentFunction ? (
          <Card className="overflow-hidden">
            <CardHeader
              title={<><Sparkles size={15} style={{ color: "var(--ai)" }} /> 可插拔函数：{currentFunction.apiName}</>}
              subtitle={currentFunction.description || currentFunction.displayName}
              action={<Badge tone="green" mono>{currentFunction.function.runtime}:{currentFunction.function.ref}</Badge>}
            />
            <table className="console-table">
              <thead>
                <tr><th>入参</th><th>类型</th><th>必填</th></tr>
              </thead>
              <tbody>
                {(currentFunction.paramOrder ?? Object.keys(currentFunction.parameters ?? {})).map((k) => {
                  const p = currentFunction.parameters[k];
                  if (!p) return null;
                  return (
                    <tr key={k}>
                      <td className="font-mono-num font-semibold">{p.apiName}</td>
                      <td><Badge tone="ai" mono>{p.type.kind} {p.type.value?.base || p.type.objectType || ""}</Badge></td>
                      <td>{p.required ? <Badge tone="red">必填</Badge> : <Badge>可选</Badge>}</td>
                    </tr>
                  );
                })}
              </tbody>
            </table>
          </Card>
        ) : currentInterface ? (
          <Card>
            <CardHeader title={<><Layers size={15} /> 接口契约：{currentInterface.apiName}</>} subtitle={currentInterface.description} />
            <CardBody>
              <div className="flex flex-wrap gap-2">
                {Object.values(currentInterface.properties ?? {}).map((p) => (
                  <Badge key={p.apiName} tone="blue" mono>{p.apiName}: {formatTypeRef(p)}</Badge>
                ))}
              </div>
            </CardBody>
          </Card>
        ) : currentAutomation ? (
          <Card>
            <CardHeader
              title={<><Workflow size={15} /> 自动化规则：{currentAutomation.apiName}</>}
              action={<Badge tone={currentAutomation.enabled ? "green" : "neutral"}>{currentAutomation.enabled ? "已启用" : "已停用"}</Badge>}
            />
            <CardBody className="font-mono-num text-[12px] flex flex-col gap-2">
              <div>触发器: {JSON.stringify(currentAutomation.trigger)}</div>
              <div>目标动作: {currentAutomation.action.type}</div>
            </CardBody>
          </Card>
        ) : currentConnector ? (
          <Card>
            <CardHeader title={<><Database size={15} /> 数据源连接器：{selected.id}</>} action={<Badge tone="blue" mono>{currentConnector.kind}</Badge>} />
            <CardBody>
              <pre className="font-mono-num text-[12px] m-0 p-3 rounded-lg overflow-x-auto" style={{ background: "var(--bg-surface-muted)" }}>
                {JSON.stringify(currentConnector, null, 2)}
              </pre>
            </CardBody>
          </Card>
        ) : (
          <EmptyState icon={<FileCode2 size={20} />} title="请选择左侧本体资产" description="支持检视对象契约、ER 拓扑图谱与 GitOps 分支变更" />
        )}
      </div>

      {/* ====================================================================
          SLIDE-OVER 580px DRAWER: GitOps Diff / Compiled YAML / Migrations
          ==================================================================== */}
      <Drawer
        open={drawerOpen}
        onClose={() => setDrawerOpen(false)}
        width={580}
        title={
          <>
            <GitBranch size={16} style={{ color: "var(--accent)" }} />
            <span>GitOps 模型变更与编译规范</span>
            <Badge tone="blue" mono>v{ontology.version}</Badge>
          </>
        }
        subtitle={`本体域 ${ontology.apiName}${ontology.checksum ? ` · checksum ${ontology.checksum.slice(0, 14)}…` : ""}`}
        footer={<Button variant="primary" onClick={() => setDrawerOpen(false)}>关闭</Button>}
      >
        <div className="flex flex-col gap-4">
          <SegmentedControl
            value={drawerTab}
            onChange={setDrawerTab}
            options={[
              { value: "diff", label: "语义变更 Diff" },
              { value: "yaml", label: "编译后 Spec JSON" },
              { value: "migrations", label: `迁移记录 (${migrations.length})` },
            ]}
          />

          {drawerTab === "diff" && (
            <div className="flex flex-col gap-3">
              <div className="flex items-center gap-2 flex-wrap">
                <span className="text-[12px]" style={{ color: "var(--text-muted)" }}>版本对比:</span>
                <Select value={baseVer} onChange={(e) => setBaseVer(Number(e.target.value))}>
                  {(versions.length ? versions : [{ version: ontology.version }]).map((v) => (
                    <option key={v.version} value={v.version}>基线 v{v.version}</option>
                  ))}
                </Select>
                <span style={{ color: "var(--text-muted)" }}>→</span>
                <Select value={targetVer} onChange={(e) => setTargetVer(Number(e.target.value))}>
                  {(versions.length ? versions : [{ version: ontology.version }]).map((v) => (
                    <option key={v.version} value={v.version}>目标 v{v.version}</option>
                  ))}
                </Select>
                <Button size="sm" variant="primary" onClick={() => void runVersionDiff(baseVer, targetVer)}>
                  对比差异
                </Button>
              </div>

              {branches.length > 0 && (
                <div className="flex items-center gap-2 flex-wrap">
                  <span className="text-[12px]" style={{ color: "var(--text-muted)" }}>分支对比:</span>
                  {branches.map((br) => (
                    <Button
                      key={br.name}
                      size="xs"
                      variant={selectedBranch === br.name ? "primary" : "default"}
                      onClick={() => void runBranchDiff(br.name)}
                    >
                      ⎇ {br.name}
                    </Button>
                  ))}
                </div>
              )}

              {diffErr && <Callout tone="danger" title="差异对比失败">{diffErr}</Callout>}

              {(() => {
                const changes = branchChanges ?? diffRes?.changeset?.changes ?? [];
                if (changes.length === 0) {
                  return (
                    <Callout tone="success" title="无架构差异 / 零破坏性变更">
                      当前所选版本或分支与主干编译模型完全一致。
                    </Callout>
                  );
                }
                return (
                  <div className="flex flex-col gap-2">
                    {changes.map((c, idx) => (
                      <div
                        key={idx}
                        className="rounded-lg border px-3 py-2 font-mono-num text-[12px]"
                        style={
                          c.breaking
                            ? { background: "var(--danger-soft)", borderColor: "var(--danger-border)", color: "var(--danger-text)" }
                            : { background: "var(--success-soft)", borderColor: "var(--success-border)", color: "var(--success-text)" }
                        }
                      >
                        <div className="font-bold">
                          {c.breaking ? "! BREAKING · " : "+ "}
                          {c.kind} {c.path}
                        </div>
                        {c.detail && <div className="mt-0.5 opacity-90">{c.detail}</div>}
                      </div>
                    ))}
                  </div>
                );
              })()}
            </div>
          )}

          {drawerTab === "yaml" && (
            <pre
              className="rounded-lg border p-3.5 text-[11.5px] font-mono-num overflow-x-auto m-0 leading-relaxed"
              style={{ background: "var(--bg-surface-muted)", borderColor: "var(--border-subtle)" }}
            >
              {JSON.stringify(ontology, null, 2)}
            </pre>
          )}

          {drawerTab === "migrations" && (
            <div className="flex flex-col gap-2">
              {migrations.length === 0 ? (
                <div className="text-[12.5px] py-6 text-center" style={{ color: "var(--text-muted)" }}>
                  当前本体域暂无已执行的模型迁移记录
                </div>
              ) : (
                migrations.map((m) => (
                  <div
                    key={m.key}
                    className="rounded-lg border p-3 text-[12px]"
                    style={{ borderColor: "var(--border-subtle)", background: "var(--bg-surface-muted)" }}
                  >
                    <div className="flex items-center justify-between gap-2">
                      <strong className="font-mono-num">{m.key}</strong>
                      <Badge tone={m.status === "APPLIED" ? "green" : "amber"} mono>{m.status}</Badge>
                    </div>
                    <div className="mt-1 font-mono-num text-[11px]" style={{ color: "var(--text-muted)" }}>
                      {m.type} · v{m.version} · {m.appliedBy}
                    </div>
                  </div>
                ))
              )}
            </div>
          )}
        </div>
      </Drawer>
    </div>
  );
}
