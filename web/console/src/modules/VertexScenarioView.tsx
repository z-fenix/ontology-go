import {
  Button,
  ButtonGroup,
  Callout,
  FormGroup,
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
import { useCallback, useEffect, useMemo, useState } from "react";
import {
  ApiError,
  applyAction,
  createScenario,
  getLinkedObjects,
  getObject,
  getScenarioDetail,
  listScenarios,
  searchObjects,
  transitionScenario,
  validateAction,
  type SessionConfig,
} from "../api";
import type { ApplyResult, CompiledOntology, ObjectView, ScenarioDetail, ScenarioMeta } from "../types";

interface VertexScenarioViewProps {
  ontology: CompiledOntology;
  session: SessionConfig;
  initialSeed?: ObjectView | null;
  onActivateScenario: (scenarioId: string) => void;
  onScenariosChanged?: (list: ScenarioMeta[]) => void;
}

interface GraphNodeData {
  obj: ObjectView;
  x: number;
  y: number;
}

interface GraphEdgeData {
  id: string;
  source: string;
  target: string;
  label: string;
}

function statusIntent(st?: string): Intent {
  switch (st) {
    case "OPEN":
      return Intent.PRIMARY;
    case "PENDING_APPROVAL":
      return Intent.WARNING;
    case "COMMITTED":
      return Intent.SUCCESS;
    case "DISCARDED":
      return Intent.NONE;
    default:
      return Intent.NONE;
  }
}

function formatVal(v: unknown): string {
  if (v === null || v === undefined) return "—";
  if (typeof v === "object") return JSON.stringify(v);
  return String(v);
}

export function VertexScenarioView({
  ontology,
  session,
  initialSeed,
  onActivateScenario,
  onScenariosChanged,
}: VertexScenarioViewProps) {
  const [workspaceTab, setWorkspaceTab] = useState<string>("vertex");

  // ---------- Scenario & Action State ----------
  const [scenarios, setScenarios] = useState<ScenarioMeta[]>([]);
  const [selectedScnId, setSelectedScnId] = useState<string>(session.scenarioId || "");
  const [detail, setDetail] = useState<ScenarioDetail | null>(null);
  const [baselineMap, setBaselineMap] = useState<Record<string, ObjectView | null>>({});
  const [newScnName, setNewScnName] = useState("");
  const [newScnDesc, setNewScnDesc] = useState("");
  const [versionMismatch, setVersionMismatch] = useState<{ scenarioVer: number; activeVer: number; msg: string } | null>(
    null,
  );
  const [scnMsg, setScnMsg] = useState<{ intent: Intent; text: string } | null>(null);

  // Dynamic Action Form
  const actions = useMemo(() => Object.values(ontology.actionTypes ?? {}), [ontology]);
  const [selectedAction, setSelectedAction] = useState<string>(actions[0]?.apiName ?? "");
  const [paramValues, setParamValues] = useState<Record<string, string>>({});
  const [refOptions, setRefOptions] = useState<Record<string, ObjectView[]>>({});
  const [actionResult, setActionResult] = useState<ApplyResult | null>(null);
  const [actionErr, setActionErr] = useState<string>("");
  const [submitting, setSubmitting] = useState(false);

  // ---------- Vertex Interactive Object Graph State ----------
  const physicalTypes = useMemo(() => Object.values(ontology.objectTypes ?? {}).filter((o) => !o.virtual), [ontology]);
  const [seedType, setSeedType] = useState<string>(initialSeed?.type || physicalTypes[0]?.apiName || "");
  const [seedCandidates, setSeedCandidates] = useState<ObjectView[]>([]);
  const [graphNodes, setGraphNodes] = useState<Record<string, GraphNodeData>>({});
  const [graphEdges, setGraphEdges] = useState<GraphEdgeData[]>([]);
  const [selectedNodeKey, setSelectedNodeKey] = useState<string>("");
  const [expanding, setExpanding] = useState(false);

  const loadScenarios = useCallback(async () => {
    try {
      const list = await listScenarios(session);
      setScenarios(list);
      onScenariosChanged?.(list);
      if (selectedScnId && !list.some((s) => s.scenarioId === selectedScnId)) {
        setSelectedScnId(list[0]?.scenarioId ?? "");
      } else if (!selectedScnId && session.scenarioId) {
        setSelectedScnId(session.scenarioId);
      } else if (!selectedScnId && list.length > 0) {
        setSelectedScnId(list[0].scenarioId);
      }
    } catch {
      setScenarios([]);
    }
  }, [session, selectedScnId, onScenariosChanged]);

  useEffect(() => {
    void loadScenarios();
  }, [session.ontology, session.actor, session.groups, session.token]);

  useEffect(() => {
    if (session.scenarioId && session.scenarioId !== selectedScnId) {
      setSelectedScnId(session.scenarioId);
    }
  }, [session.scenarioId]);

  const loadScenarioDetail = useCallback(
    async (scnId: string) => {
      if (!scnId) {
        setDetail(null);
        setBaselineMap({});
        return;
      }
      setVersionMismatch(null);
      try {
        const d = await getScenarioDetail(session, scnId);
        setDetail(d);
        if (d.baseOntologyVersion !== ontology.version && (d.status === "OPEN" || d.status === "PENDING_APPROVAL")) {
          setVersionMismatch({
            scenarioVer: d.baseOntologyVersion,
            activeVer: ontology.version,
            msg: `Scenario was created on ontology v${d.baseOntologyVersion}, while active ontology is v${ontology.version}. Explicit user confirmation is required before upgrading.`,
          });
        }
        // Fetch baseline snapshots for side-by-side property diff
        const baseEntries = await Promise.all(
          (d.objects ?? []).slice(0, 20).map(async (ov) => {
            if (ov.op === "CREATE") {
              return [`${ov.objectType}:${ov.objectPk}`, null] as const;
            }
            try {
              const b = await getObject({ ...session, scenarioId: "" }, ov.objectType, ov.objectPk, false);
              return [`${ov.objectType}:${ov.objectPk}`, b] as const;
            } catch {
              return [`${ov.objectType}:${ov.objectPk}`, null] as const;
            }
          }),
        );
        const bm: Record<string, ObjectView | null> = {};
        for (const [k, v] of baseEntries) bm[k] = v;
        setBaselineMap(bm);
      } catch (e) {
        if (e instanceof ApiError && e.status === 409) {
          setVersionMismatch({
            scenarioVer: Number(e.details?.scenarioOntologyVersion ?? 0),
            activeVer: Number(e.details?.activeOntologyVersion ?? ontology.version),
            msg: e.message,
          });
        }
        setDetail(null);
      }
    },
    [session, ontology.version],
  );

  useEffect(() => {
    void loadScenarioDetail(selectedScnId);
  }, [selectedScnId, loadScenarioDetail]);

  // Pre-load objectRef dropdown options for active ActionType
  useEffect(() => {
    if (!actions.some((a) => a.apiName === selectedAction)) {
      setSelectedAction(actions[0]?.apiName ?? "");
    }
  }, [actions, selectedAction]);

  const activeAction = ontology.actionTypes?.[selectedAction];

  useEffect(() => {
    if (!activeAction) return;
    const defaults: Record<string, string> = {};
    const typesToFetch = new Set<string>();
    for (const pn of activeAction.paramOrder) {
      const p = activeAction.parameters[pn];
      if (p.default !== undefined) defaults[pn] = String(p.default);
      else if (p.constraints?.enum?.length) defaults[pn] = p.constraints.enum[0];
      else defaults[pn] = "";
      if (p.type.objectType) typesToFetch.add(p.type.objectType);
    }
    setParamValues(defaults);
    setActionResult(null);
    setActionErr("");

    Promise.all(
      Array.from(typesToFetch).map(async (ot) => {
        try {
          const res = await searchObjects(session, ot, { pageSize: 50 }, true);
          return [ot, res.data ?? []] as const;
        } catch {
          return [ot, [] as ObjectView[]] as const;
        }
      }),
    ).then((pairs) => {
      const map: Record<string, ObjectView[]> = {};
      for (const [k, v] of pairs) map[k] = v;
      setRefOptions(map);
      setParamValues((prev) => {
        const next = { ...prev };
        for (const pn of activeAction.paramOrder) {
          const ot = activeAction.parameters[pn]?.type.objectType;
          if (ot && !next[pn] && map[ot]?.length) {
            next[pn] = map[ot][0].pk;
          }
        }
        return next;
      });
    });
  }, [activeAction, session.ontology, session.scenarioId]);

  // ---------- Vertex Graph Seed & Expansion ----------
  useEffect(() => {
    if (!ontology.objectTypes[seedType]) {
      setSeedType(physicalTypes[0]?.apiName || "");
    }
  }, [ontology, physicalTypes, seedType]);

  useEffect(() => {
    if (!seedType) return;
    searchObjects(session, seedType, { pageSize: 30 }, true)
      .then((p) => {
        const list = p.data ?? [];
        setSeedCandidates(list);
        if (Object.keys(graphNodes).length === 0 && list.length > 0 && !initialSeed) {
          const first = list[0];
          const k = `${first.type}:${first.pk}`;
          setGraphNodes({ [k]: { obj: first, x: 320, y: 190 } });
          setSelectedNodeKey(k);
        }
      })
      .catch(() => setSeedCandidates([]));
  }, [seedType, session.ontology, session.scenarioId]);

  useEffect(() => {
    if (initialSeed) {
      const k = `${initialSeed.type}:${initialSeed.pk}`;
      setGraphNodes({ [k]: { obj: initialSeed, x: 320, y: 190 } });
      setGraphEdges([]);
      setSelectedNodeKey(k);
      setWorkspaceTab("vertex");
    }
  }, [initialSeed]);

  const addSeedToGraph = (obj: ObjectView) => {
    const k = `${obj.type}:${obj.pk}`;
    setGraphNodes((prev) => {
      if (prev[k]) return prev;
      const idx = Object.keys(prev).length;
      return { ...prev, [k]: { obj, x: 120 + (idx % 4) * 240, y: 80 + Math.floor(idx / 4) * 160 } };
    });
    setSelectedNodeKey(k);
  };

  const expandNodeLink = async (nodeKey: string, nav: string) => {
    const parent = graphNodes[nodeKey];
    if (!parent) return;
    setExpanding(true);
    try {
      const res = await getLinkedObjects(session, parent.obj.type, parent.obj.pk, nav, 15);
      const children = res.data ?? [];
      if (children.length === 0) return;

      setGraphNodes((prev) => {
        const next = { ...prev };
        children.forEach((child, idx) => {
          const ck = `${child.type}:${child.pk}`;
          if (!next[ck]) {
            const angle = (idx / Math.max(children.length, 1)) * Math.PI * 1.4 - Math.PI * 0.7;
            next[ck] = {
              obj: child,
              x: Math.round(parent.x + Math.cos(angle) * 280),
              y: Math.round(parent.y + Math.sin(angle) * 170),
            };
          } else {
            next[ck] = { ...next[ck], obj: child };
          }
        });
        return next;
      });
      setGraphEdges((prev) => {
        const existing = new Set(prev.map((e) => e.id));
        const added: GraphEdgeData[] = [];
        for (const child of children) {
          const ck = `${child.type}:${child.pk}`;
          const eid = `${nodeKey}->${nav}->${ck}`;
          if (!existing.has(eid)) {
            added.push({ id: eid, source: nodeKey, target: ck, label: nav });
          }
        }
        return [...prev, ...added];
      });
    } finally {
      setExpanding(false);
    }
  };

  const dirtySet = useMemo(() => {
    const s = new Set<string>();
    for (const o of detail?.objects ?? []) {
      s.add(`${o.objectType}:${o.objectPk}`);
    }
    return s;
  }, [detail]);

  const { rfNodes, rfEdges } = useMemo(() => {
    const nodes: Node[] = Object.entries(graphNodes).map(([k, data]) => {
      const ot = ontology.objectTypes[data.obj.type];
      const title = String(data.obj.properties[ot?.titleProperty ?? ""] ?? data.obj.pk);
      const st = data.obj.properties.status ? String(data.obj.properties.status) : undefined;
      const sev = data.obj.properties.severity ? String(data.obj.properties.severity) : undefined;
      const isDirty = dirtySet.has(k);
      const isSelected = k === selectedNodeKey;
      return {
        id: k,
        position: { x: data.x, y: data.y },
        data: {
          label: (
            <div className={`rf-node-card ${isSelected ? "selected" : ""} ${isDirty ? "scenario-dirty" : ""}`}>
              <div className="rf-node-head">
                <Tag minimal intent={isDirty ? Intent.WARNING : Intent.PRIMARY} style={{ fontSize: 9.5 }}>
                  {data.obj.type}
                </Tag>
                <span className="f-mono" style={{ fontSize: 10.5, fontWeight: 600 }}>
                  {data.obj.pk}
                </span>
              </div>
              <div className="rf-node-body">
                <div style={{ fontWeight: 600, fontSize: 12 }}>{title}</div>
                <div style={{ display: "flex", gap: 4, flexWrap: "wrap", marginTop: 2 }}>
                  {sev && (
                    <Tag minimal intent={sev === "CRITICAL" ? Intent.DANGER : Intent.WARNING} style={{ fontSize: 9.5 }}>
                      {sev}
                    </Tag>
                  )}
                  {st && (
                    <Tag minimal style={{ fontSize: 9.5 }}>
                      {st}
                    </Tag>
                  )}
                  {isDirty && (
                    <Tag intent={Intent.WARNING} style={{ fontSize: 9.5 }}>
                      Scenario Delta
                    </Tag>
                  )}
                </div>
              </div>
            </div>
          ),
        },
        style: { background: "transparent", border: "none", padding: 0, width: "auto" },
      };
    });

    const edges: Edge[] = graphEdges.map((e) => ({
      id: e.id,
      source: e.source,
      target: e.target,
      label: e.label,
      animated: dirtySet.has(e.source) || dirtySet.has(e.target),
      markerEnd: { type: MarkerType.ArrowClosed, width: 14, height: 14, color: "#5f6b7c" },
      style: { stroke: "#5f6b7c", strokeWidth: 1.5 },
      labelStyle: { fontSize: 10, fill: "#1c2127", fontWeight: 500 },
      labelBgStyle: { fill: "#ffffff", fillOpacity: 0.9 },
    }));
    return { rfNodes: nodes, rfEdges: edges };
  }, [graphNodes, graphEdges, ontology, dirtySet, selectedNodeKey]);

  const selectedGraphObj = selectedNodeKey ? graphNodes[selectedNodeKey]?.obj : null;
  const selectedNodeLinks = useMemo(() => {
    if (!selectedGraphObj) return [];
    const out: Array<{ nav: string; target: string }> = [];
    for (const lt of Object.values(ontology.linkTypes ?? {})) {
      if (lt.from.objectType === selectedGraphObj.type) out.push({ nav: lt.from.apiName, target: lt.to.objectType });
      if (lt.to.objectType === selectedGraphObj.type && lt.from.objectType !== selectedGraphObj.type) {
        out.push({ nav: lt.to.apiName, target: lt.from.objectType });
      }
    }
    return out;
  }, [selectedGraphObj, ontology]);

  // ---------- Action Execution & Scenario Transitions ----------
  const buildCoercedParams = (): Record<string, unknown> => {
    const out: Record<string, unknown> = {};
    if (!activeAction) return out;
    for (const pn of activeAction.paramOrder) {
      const raw = (paramValues[pn] ?? "").trim();
      const p = activeAction.parameters[pn];
      if (!raw && !p.required) continue;
      if (p.type.kind === "primitive" || p.type.kind === "scalar") {
        if (p.type.base === "integer" || p.type.base === "long") out[pn] = parseInt(raw, 10);
        else if (p.type.base === "double" || p.type.base === "decimal") out[pn] = parseFloat(raw);
        else if (p.type.base === "boolean") out[pn] = raw === "true";
        else out[pn] = raw;
      } else {
        out[pn] = raw;
      }
    }
    return out;
  };

  const runAction = async (mode: "validate" | "scenario" | "baseline") => {
    if (!activeAction) return;
    setSubmitting(true);
    setActionErr("");
    setActionResult(null);
    setVersionMismatch(null);
    try {
      const params = buildCoercedParams();
      if (mode === "validate") {
        const res = await validateAction({ ...session, scenarioId: selectedScnId }, activeAction.apiName, params);
        setActionResult(res);
      } else if (mode === "scenario") {
        if (!selectedScnId) throw new Error("Select or create an OPEN Scenario first.");
        const res = await applyAction(session, activeAction.apiName, params, { scenarioId: selectedScnId });
        setActionResult(res);
        await loadScenarioDetail(selectedScnId);
      } else {
        const res = await applyAction(session, activeAction.apiName, params, { scenarioId: "" });
        setActionResult(res);
      }
    } catch (e) {
      if (e instanceof ApiError && e.status === 409) {
        setVersionMismatch({
          scenarioVer: Number(e.details?.scenarioOntologyVersion ?? detail?.baseOntologyVersion ?? 0),
          activeVer: Number(e.details?.activeOntologyVersion ?? ontology.version),
          msg: e.message,
        });
      }
      setActionErr((e as Error).message);
    } finally {
      setSubmitting(false);
    }
  };

  const handleCreateScenario = async () => {
    if (!newScnName.trim()) return;
    setScnMsg(null);
    try {
      const meta = await createScenario(session, newScnName.trim(), newScnDesc.trim());
      setNewScnName("");
      setNewScnDesc("");
      setSelectedScnId(meta.scenarioId);
      onActivateScenario(meta.scenarioId);
      await loadScenarios();
      await loadScenarioDetail(meta.scenarioId);
      setScnMsg({ intent: Intent.SUCCESS, text: `Created CoW Scenario "${meta.name}" (${meta.scenarioId}).` });
    } catch (e) {
      setScnMsg({ intent: Intent.DANGER, text: (e as Error).message });
    }
  };

  const handleTransition = async (op: "propose" | "commit" | "discard" | "upgrade") => {
    if (!selectedScnId) return;
    setScnMsg(null);
    try {
      await transitionScenario(session, selectedScnId, op);
      setVersionMismatch(null);
      await loadScenarios();
      await loadScenarioDetail(selectedScnId);
      if (op === "commit" || op === "discard") {
        onActivateScenario("");
      }
      setScnMsg({ intent: Intent.SUCCESS, text: `Scenario transition "${op}" completed.` });
    } catch (e) {
      if (e instanceof ApiError && e.status === 409) {
        setVersionMismatch({
          scenarioVer: Number(e.details?.scenarioOntologyVersion ?? detail?.baseOntologyVersion ?? 0),
          activeVer: Number(e.details?.activeOntologyVersion ?? ontology.version),
          msg: e.message,
        });
      }
      setScnMsg({ intent: Intent.DANGER, text: (e as Error).message });
    }
  };

  return (
    <div className="pane-layout">
      {/* Left Scenario Sandboxes & Approvals Rail */}
      <aside className="pane-sidebar pane-sidebar-wide">
        <div className="f-section-header">CoW Scenarios &amp; AIP Proposals</div>
        <div style={{ padding: 10, borderBottom: "1px solid #edeff2", display: "flex", flexDirection: "column", gap: 6 }}>
          <InputGroup
            small
            placeholder="New What-If Scenario name…"
            value={newScnName}
            onChange={(e) => setNewScnName(e.target.value)}
          />
          <InputGroup
            small
            placeholder="Hypothesis / disruption note…"
            value={newScnDesc}
            onChange={(e) => setNewScnDesc(e.target.value)}
          />
          <Button small intent={Intent.PRIMARY} icon="git-branch" onClick={() => void handleCreateScenario()}>
            Create CoW Scenario
          </Button>
        </div>

        <div style={{ flex: 1, overflowY: "auto" }}>
          {scenarios.length === 0 ? (
            <div style={{ padding: 14 }} className="f-muted">
              No Scenarios yet for <code>{ontology.apiName}</code>. Create one above to simulate Actions safely.
            </div>
          ) : (
            scenarios.map((s) => {
              const activeOverlay = session.scenarioId === s.scenarioId;
              const isSelected = selectedScnId === s.scenarioId;
              return (
                <div
                  key={s.scenarioId}
                  className={`f-list-item ${isSelected ? "active" : ""}`}
                  onClick={() => setSelectedScnId(s.scenarioId)}
                  role="button"
                  tabIndex={0}
                >
                  <div style={{ display: "flex", justifyContent: "space-between", alignItems: "center", gap: 6 }}>
                    <strong style={{ fontSize: 12.5 }}>{s.name}</strong>
                    <Tag minimal intent={statusIntent(s.status)} style={{ fontSize: 9.5 }}>
                      {s.status}
                    </Tag>
                  </div>
                  <div className="f-mono f-muted" style={{ fontSize: 10.5 }}>
                    {s.scenarioId} · v{s.baseOntologyVersion} · by {s.createdBy}
                  </div>
                  <div style={{ display: "flex", gap: 4, marginTop: 4 }}>
                    {(s.status === "OPEN" || s.status === "PENDING_APPROVAL") && (
                      <Button
                        small
                        minimal
                        outlined
                        intent={activeOverlay ? Intent.WARNING : Intent.PRIMARY}
                        onClick={(e) => {
                          e.stopPropagation();
                          setSelectedScnId(s.scenarioId);
                          onActivateScenario(activeOverlay ? "" : s.scenarioId);
                        }}
                        style={{ fontSize: 10.5 }}
                      >
                        {activeOverlay ? "Exit Overlay" : "Mount Overlay"}
                      </Button>
                    )}
                  </div>
                </div>
              );
            })
          )}
        </div>
      </aside>

      {/* Main Vertex Graph + Action Execution + Scenario Diff Area */}
      <div className="pane-content-flush">
        <div
          style={{
            padding: "6px 14px",
            background: "#ffffff",
            borderBottom: "1px solid #d3d8de",
            display: "flex",
            alignItems: "center",
            justifyContent: "space-between",
          }}
        >
          <Tabs id="vertex-workspace-tabs" selectedTabId={workspaceTab} onChange={(id) => setWorkspaceTab(String(id))}>
            <Tab id="vertex" title="Vertex Object Graph" />
            <Tab id="actions" title="Execute Action (What-If / Baseline)" />
            <Tab
              id="diff"
              title={`Scenario Diff & Approval (${detail?.objects?.length ?? 0} modified)`}
            />
          </Tabs>

          {detail && (
            <div style={{ display: "flex", alignItems: "center", gap: 6 }}>
              <Tag intent={statusIntent(detail.status)}>{detail.status}</Tag>
              {detail.status === "OPEN" && (
                <Button small intent={Intent.WARNING} outlined onClick={() => void handleTransition("propose")}>
                  Propose for Approval
                </Button>
              )}
              {(detail.status === "OPEN" || detail.status === "PENDING_APPROVAL") && (
                <>
                  <Button small intent={Intent.SUCCESS} icon="tick" onClick={() => void handleTransition("commit")}>
                    Approve &amp; Commit
                  </Button>
                  <Button small intent={Intent.DANGER} minimal icon="trash" onClick={() => void handleTransition("discard")}>
                    Discard
                  </Button>
                </>
              )}
            </div>
          )}
        </div>

        {/* Explicit Ontology Version Mismatch Upgrade Confirmation Banner (AGENTS.md Rule #2) */}
        {versionMismatch && (
          <Callout intent={Intent.WARNING} icon="warning-sign" style={{ borderRadius: 0 }}>
            <div style={{ display: "flex", justifyContent: "space-between", alignItems: "center", gap: 12 }}>
              <div>
                <strong>Ontology Version Changed (409 SCENARIO_VERSION_CHANGED):</strong> {versionMismatch.msg}
              </div>
              <Button small intent={Intent.WARNING} onClick={() => void handleTransition("upgrade")}>
                Confirm Upgrade to v{versionMismatch.activeVer}
              </Button>
            </div>
          </Callout>
        )}

        {scnMsg && (
          <Callout intent={scnMsg.intent} style={{ borderRadius: 0, padding: "6px 14px" }}>
            {scnMsg.text}
          </Callout>
        )}

        {/* TAB 1: Palantir Vertex Interactive Object Graph */}
        {workspaceTab === "vertex" && (
          <div style={{ display: "flex", flex: 1, minHeight: 0 }}>
            <div style={{ flex: 1, display: "flex", flexDirection: "column", minWidth: 0 }}>
              <div className="f-filter-bar">
                <Icon icon="graph" color="#2d72d2" />
                <strong style={{ fontSize: 12 }}>Seed Node:</strong>
                <HTMLSelect value={seedType} onChange={(e) => setSeedType(e.target.value)}>
                  {physicalTypes.map((o) => (
                    <option key={o.apiName} value={o.apiName}>
                      {o.apiName}
                    </option>
                  ))}
                </HTMLSelect>
                <HTMLSelect
                  onChange={(e) => {
                    const found = seedCandidates.find((c) => c.pk === e.target.value);
                    if (found) addSeedToGraph(found);
                  }}
                  defaultValue=""
                >
                  <option value="" disabled>
                    + Add object to canvas…
                  </option>
                  {seedCandidates.map((c) => (
                    <option key={c.pk} value={c.pk}>
                      {c.pk} — {String(c.properties[ontology.objectTypes[c.type]?.titleProperty ?? ""] ?? c.pk)}
                    </option>
                  ))}
                </HTMLSelect>
                <Button
                  small
                  minimal
                  icon="eraser"
                  onClick={() => {
                    setGraphNodes({});
                    setGraphEdges([]);
                    setSelectedNodeKey("");
                  }}
                >
                  Clear Canvas
                </Button>
                <span className="f-muted" style={{ marginLeft: "auto", fontSize: 11.5 }}>
                  {Object.keys(graphNodes).length} nodes · {graphEdges.length} edges
                </span>
              </div>

              <div style={{ flex: 1, minHeight: 420, background: "#f6f7f9" }}>
                <ReactFlow
                  nodes={rfNodes}
                  edges={rfEdges}
                  fitView
                  onNodeClick={(_, n) => setSelectedNodeKey(n.id)}
                >
                  <Background color="#d3d8de" gap={18} />
                  <Controls />
                  <MiniMap nodeColor="#2d72d2" />
                </ReactFlow>
              </div>
            </div>

            {/* Vertex Right Object Selection & Search Around Expansion Panel */}
            <aside className="pane-inspector" style={{ width: 320, minWidth: 300 }}>
              <div className="f-section-header">Vertex Selection &amp; Search Around</div>
              {selectedGraphObj ? (
                <div style={{ padding: 12, display: "flex", flexDirection: "column", gap: 10 }}>
                  <div>
                    <Tag intent={Intent.PRIMARY}>{selectedGraphObj.type}</Tag>{" "}
                    <strong className="f-mono">{selectedGraphObj.pk}</strong>
                    {dirtySet.has(selectedNodeKey) && (
                      <Tag intent={Intent.WARNING} style={{ marginLeft: 6 }}>
                        Modified in Scenario
                      </Tag>
                    )}
                  </div>

                  <div>
                    <div style={{ fontWeight: 600, fontSize: 11.5, marginBottom: 6 }}>
                      Expand Relationships (Search Around)
                    </div>
                    <div style={{ display: "flex", flexWrap: "wrap", gap: 5 }}>
                      {selectedNodeLinks.map((lk) => (
                        <Button
                          key={lk.nav}
                          small
                          outlined
                          icon="plus"
                          loading={expanding}
                          onClick={() => void expandNodeLink(selectedNodeKey, lk.nav)}
                        >
                          {lk.nav} → {lk.target}
                        </Button>
                      ))}
                    </div>
                  </div>

                  <div style={{ borderTop: "1px solid #edeff2", paddingTop: 8 }}>
                    <div style={{ fontWeight: 600, fontSize: 11.5, marginBottom: 6 }}>Properties</div>
                    <div className="f-prop-grid" style={{ gridTemplateColumns: "110px 1fr" }}>
                      {Object.entries(selectedGraphObj.properties)
                        .slice(0, 14)
                        .map(([k, v]) => (
                          <div key={k} style={{ display: "contents" }}>
                            <div className="f-prop-key">{k}</div>
                            <div className="f-mono" style={{ fontSize: 11, wordBreak: "break-word" }}>
                              {formatVal(v)}
                            </div>
                          </div>
                        ))}
                    </div>
                  </div>
                </div>
              ) : (
                <div style={{ padding: 20 }}>
                  <NonIdealState
                    icon="graph"
                    title="Select a Graph Node"
                    description="Click any object node on the Vertex canvas to inspect properties and expand linked objects."
                  />
                </div>
              )}
            </aside>
          </div>
        )}

        {/* TAB 2: Dynamic Metadata-Driven Action Execution */}
        {workspaceTab === "actions" && (
          <div className="pane-content">
            <div style={{ display: "grid", gridTemplateColumns: "1fr 1fr", gap: 14, alignItems: "start" }}>
              <div className="f-panel">
                <div className="f-panel-header">
                  <div className="f-panel-title">
                    <Icon icon="play" color="#2d72d2" /> Action Runner
                  </div>
                  <HTMLSelect value={selectedAction} onChange={(e) => setSelectedAction(e.target.value)}>
                    {actions.map((a) => (
                      <option key={a.apiName} value={a.apiName}>
                        {a.displayName || a.apiName} ({a.apiName})
                      </option>
                    ))}
                  </HTMLSelect>
                </div>

                {activeAction ? (
                  <>
                    {activeAction.description && (
                      <p className="f-muted" style={{ marginTop: 0, fontSize: 12 }}>
                        {activeAction.description}
                      </p>
                    )}
                    <div style={{ display: "flex", gap: 6, flexWrap: "wrap", marginBottom: 12 }}>
                      {activeAction.actionLog && (
                        <Tag minimal intent={Intent.SUCCESS}>
                          Virtual [Log] Recorded
                        </Tag>
                      )}
                      {activeAction.ai?.exposeToAgents && (
                        <Tag minimal intent={Intent.PRIMARY}>
                          MCP Agent Tool
                        </Tag>
                      )}
                      {activeAction.ai?.requireHumanConfirmation && (
                        <Tag minimal intent={Intent.WARNING}>
                          Human Approval Required
                        </Tag>
                      )}
                    </div>

                    {activeAction.paramOrder.map((pn) => {
                      const p = activeAction.parameters[pn];
                      const typeLabel =
                        p.type.kind === "scalar" || p.type.kind === "primitive"
                          ? p.type.base ?? "string"
                          : `objectRef<${p.type.objectType}>`;
                      const opts = p.type.objectType ? refOptions[p.type.objectType] ?? [] : [];
                      return (
                        <FormGroup
                          key={pn}
                          label={
                            <span>
                              <strong>{pn}</strong> <span className="f-mono f-muted">({typeLabel})</span>
                            </span>
                          }
                          labelInfo={p.required ? "(required)" : "(optional)"}
                        >
                          {p.type.objectType && opts.length > 0 ? (
                            <HTMLSelect
                              fill
                              value={paramValues[pn] ?? ""}
                              onChange={(e) => setParamValues({ ...paramValues, [pn]: e.target.value })}
                            >
                              {!p.required && <option value="">— none —</option>}
                              {opts.map((o) => (
                                <option key={o.pk} value={o.pk}>
                                  {o.pk} —{" "}
                                  {String(o.properties[ontology.objectTypes[o.type]?.titleProperty ?? ""] ?? o.pk)}
                                </option>
                              ))}
                            </HTMLSelect>
                          ) : p.constraints?.enum?.length ? (
                            <HTMLSelect
                              fill
                              value={paramValues[pn] ?? ""}
                              onChange={(e) => setParamValues({ ...paramValues, [pn]: e.target.value })}
                            >
                              {p.constraints.enum.map((ev) => (
                                <option key={ev} value={ev}>
                                  {ev}
                                </option>
                              ))}
                            </HTMLSelect>
                          ) : (
                            <InputGroup
                              value={paramValues[pn] ?? ""}
                              onChange={(e) => setParamValues({ ...paramValues, [pn]: e.target.value })}
                            />
                          )}
                        </FormGroup>
                      );
                    })}

                    <ButtonGroup>
                      <Button icon="tick-circle" loading={submitting} onClick={() => void runAction("validate")}>
                        Validate (Dry-Run)
                      </Button>
                      <Button
                        intent={Intent.WARNING}
                        icon="git-branch"
                        loading={submitting}
                        disabled={!selectedScnId}
                        onClick={() => void runAction("scenario")}
                      >
                        Simulate in Scenario
                      </Button>
                      <Button
                        intent={Intent.PRIMARY}
                        icon="floppy-disk"
                        loading={submitting}
                        onClick={() => void runAction("baseline")}
                      >
                        Commit to Baseline
                      </Button>
                    </ButtonGroup>
                  </>
                ) : (
                  <NonIdealState icon="play" title="No ActionTypes available" />
                )}
              </div>

              <div className="f-panel">
                <div className="f-panel-header">
                  <div className="f-panel-title">
                    <Icon icon="code-block" /> Validation &amp; Execution Output
                  </div>
                </div>
                {actionErr && (
                  <Callout intent={Intent.DANGER} style={{ marginBottom: 10 }}>
                    {actionErr}
                  </Callout>
                )}
                {actionResult ? (
                  <>
                    <div style={{ display: "flex", gap: 6, marginBottom: 10 }}>
                      <Tag intent={actionResult.validation?.result === "INVALID" ? Intent.DANGER : Intent.SUCCESS}>
                        {actionResult.status}
                      </Tag>
                      {actionResult.actionRid && <Tag minimal className="f-mono">{actionResult.actionRid}</Tag>}
                      {actionResult.scenarioId && (
                        <Tag minimal intent={Intent.WARNING} className="f-mono">
                          Scenario: {actionResult.scenarioId}
                        </Tag>
                      )}
                    </div>
                    <pre className="f-code-box">{JSON.stringify(actionResult, null, 2)}</pre>
                  </>
                ) : (
                  <div className="f-muted">Run Validate, Simulate in Scenario, or Commit to Baseline to inspect the result.</div>
                )}
              </div>
            </div>
          </div>
        )}

        {/* TAB 3: Baseline vs Scenario Diff & AIP Approval Desk */}
        {workspaceTab === "diff" && (
          <div className="pane-content">
            {!detail ? (
              <NonIdealState
                icon="git-branch"
                title="No Scenario Selected"
                description="Select or create a Copy-on-Write Scenario on the left to inspect Baseline vs Scenario diffs."
              />
            ) : (
              <>
                <div className="f-kpi-grid">
                  <div className="f-kpi-card">
                    <div className="f-kpi-label">Scenario Status</div>
                    <div className="f-kpi-value" style={{ fontSize: 17 }}>
                      <Tag intent={statusIntent(detail.status)}>{detail.status}</Tag>
                    </div>
                    <div className="f-kpi-sub">Pinned to ontology v{detail.baseOntologyVersion}</div>
                  </div>
                  <div className="f-kpi-card">
                    <div className="f-kpi-label">Simulated Action Steps</div>
                    <div className="f-kpi-value">{detail.steps?.length ?? 0}</div>
                    <div className="f-kpi-sub">Isolated in Copy-on-Write overlay</div>
                  </div>
                  <div className="f-kpi-card">
                    <div className="f-kpi-label">Modified Objects</div>
                    <div className="f-kpi-value">{detail.objects?.length ?? 0}</div>
                    <div className="f-kpi-sub">
                      +{detail.summary?.created?.length ?? 0} created · ~{detail.summary?.modified?.length ?? 0} updated
                    </div>
                  </div>
                  <div className="f-kpi-card">
                    <div className="f-kpi-label">Queued Side Effects</div>
                    <div className="f-kpi-value">{detail.pendingEffects?.length ?? 0}</div>
                    <div className="f-kpi-sub">Replayed atomically on Commit</div>
                  </div>
                </div>

                <div className="f-panel">
                  <div className="f-panel-header">
                    <div className="f-panel-title">
                      <Icon icon="comparison" color="#c87619" /> Baseline vs Scenario Property Diff
                    </div>
                  </div>
                  {(detail.objects?.length ?? 0) === 0 ? (
                    <div className="f-muted">No object deltas yet. Simulate an Action inside this Scenario to compare changes.</div>
                  ) : (
                    <div className="f-table-wrap">
                      <HTMLTable compact striped>
                        <thead>
                          <tr>
                            <th>Object</th>
                            <th>Operation</th>
                            <th>Property Deltas (Baseline → Scenario)</th>
                          </tr>
                        </thead>
                        <tbody>
                          {detail.objects.map((ov) => {
                            const baseObj = baselineMap[`${ov.objectType}:${ov.objectPk}`];
                            const entries = Object.entries(ov.propsDelta ?? ov.fullProps ?? {});
                            return (
                              <tr key={`${ov.objectType}:${ov.objectPk}`}>
                                <td className="f-mono" style={{ fontWeight: 600 }}>
                                  {ov.objectType}/{ov.objectPk}
                                </td>
                                <td>
                                  <Tag
                                    minimal
                                    intent={ov.op === "CREATE" ? Intent.SUCCESS : ov.op === "DELETE" ? Intent.DANGER : Intent.WARNING}
                                  >
                                    {ov.op}
                                  </Tag>
                                </td>
                                <td>
                                  <div style={{ display: "flex", flexDirection: "column", gap: 3 }}>
                                    {entries
                                      .filter(([k, v]) => !baseObj || JSON.stringify(baseObj.properties[k]) !== JSON.stringify(v))
                                      .slice(0, 8)
                                      .map(([k, v]) => (
                                        <div key={k} className="f-mono" style={{ fontSize: 11 }}>
                                          <strong>{k}:</strong>{" "}
                                          {baseObj && (
                                            <>
                                              <span className="diff-old">{formatVal(baseObj.properties[k])}</span> →{" "}
                                            </>
                                          )}
                                          <span className="diff-new">{formatVal(v)}</span>
                                        </div>
                                      ))}
                                  </div>
                                </td>
                              </tr>
                            );
                          })}
                        </tbody>
                      </HTMLTable>
                    </div>
                  )}
                </div>

                {(detail.pendingEffects?.length ?? 0) > 0 && (
                  <div className="f-panel">
                    <div className="f-panel-header">
                      <div className="f-panel-title">
                        <Icon icon="notifications" /> Queued External Side Effects (Suppressed During Simulation)
                      </div>
                    </div>
                    <div className="f-table-wrap">
                      <HTMLTable compact striped>
                        <thead>
                          <tr>
                            <th>Name</th>
                            <th>Kind</th>
                            <th>Mode</th>
                            <th>Target / Template</th>
                          </tr>
                        </thead>
                        <tbody>
                          {detail.pendingEffects!.map((ef, idx) => (
                            <tr key={idx}>
                              <td className="f-mono">{ef.name}</td>
                              <td>{ef.kind}</td>
                              <td>
                                <Tag minimal intent={ef.mode === "WRITEBACK" ? Intent.WARNING : Intent.PRIMARY}>
                                  {ef.mode}
                                </Tag>
                              </td>
                              <td className="f-mono">
                                {ef.url
                                  ? `${ef.method ?? "POST"} ${ef.url}`
                                  : Array.isArray(ef.notifyTo)
                                    ? ef.notifyTo.join(", ")
                                    : ef.notifyTo ?? "—"}
                              </td>
                            </tr>
                          ))}
                        </tbody>
                      </HTMLTable>
                    </div>
                  </div>
                )}
              </>
            )}
          </div>
        )}
      </div>
    </div>
  );
}
