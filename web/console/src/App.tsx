import { useCallback, useEffect, useState } from "react";
import { getCompiledOntology, listOntologies, listScenarios, type SessionConfig } from "./api";
import { ExplorerView } from "./modules/ExplorerView";
import { OpsMonitorView } from "./modules/OpsMonitorView";
import { ScenarioActionView } from "./modules/ScenarioActionView";
import { TopologyView } from "./modules/TopologyView";
import type { CompiledOntology, OntologySummary } from "./types";

type ModuleKey = "topology" | "explorer" | "scenarios" | "ops";

export function App() {
  const [moduleKey, setModuleKey] = useState<ModuleKey>("topology");
  const [session, setSession] = useState<SessionConfig>(() => ({
    actor: import.meta.env.VITE_ACTOR || "alice",
    groups: import.meta.env.VITE_ACTOR_GROUPS || "",
    token: import.meta.env.VITE_TOKEN || "",
    ontology: import.meta.env.VITE_ONTOLOGY || "mro",
    scenarioId: "",
  }));

  const [ontologies, setOntologies] = useState<OntologySummary[]>([]);
  const [compiled, setCompiled] = useState<CompiledOntology | null>(null);
  const [pendingApprovals, setPendingApprovals] = useState<number>(0);
  const [loading, setLoading] = useState<boolean>(false);
  const [err, setErr] = useState<string>("");

  const loadMetadata = useCallback(async () => {
    setLoading(true);
    setErr("");
    try {
      let targetOnt = session.ontology;
      try {
        const list = await listOntologies(session);
        setOntologies(list);
        if (list.length > 0 && !list.some((o) => o.apiName === targetOnt)) {
          targetOnt = list[0].apiName;
          setSession((prev) => ({ ...prev, ontology: targetOnt }));
        }
      } catch {
        // Fallback to configured ontology name when discovery endpoint is unavailable.
      }
      const c = await getCompiledOntology({ ...session, ontology: targetOnt });
      setCompiled(c);
      listScenarios({ ...session, ontology: targetOnt })
        .then((scns) => setPendingApprovals(scns.filter((s) => s.status === "PENDING_APPROVAL").length))
        .catch(() => undefined);
    } catch (e) {
      setErr((e as Error).message);
      setCompiled(null);
    } finally {
      setLoading(false);
    }
  }, [session]);

  useEffect(() => {
    void loadMetadata();
  }, [session.ontology, session.actor, session.groups, session.token]);

  return (
    <div className="console-shell">
      <header className="topbar">
        <div className="brand-block">
          <span className="brand-logo">◎</span>
          <div>
            <div className="brand-title">Ontology Console</div>
            <div className="brand-sub">零代码元数据驱动运行时工作台</div>
          </div>
        </div>

        <nav className="main-nav">
          <button className={moduleKey === "topology" ? "active" : ""} onClick={() => setModuleKey("topology")}>
            1. Schema 拓扑与 Diff
          </button>
          <button className={moduleKey === "explorer" ? "active" : ""} onClick={() => setModuleKey("explorer")}>
            2. Object 360° 与图谱探索
          </button>
          <button className={moduleKey === "scenarios" ? "active" : ""} onClick={() => setModuleKey("scenarios")}>
            3. Action 与推演审批台
            {pendingApprovals > 0 && <span className="nav-badge">{pendingApprovals}</span>}
          </button>
          <button className={moduleKey === "ops" ? "active" : ""} onClick={() => setModuleKey("ops")}>
            4. 基础设施健康监控
          </button>
        </nav>

        <div className="session-controls">
          <label title="切换已发布的任意 YAML 本体">
            本体:
            {ontologies.length > 0 ? (
              <select
                value={session.ontology}
                onChange={(e) => setSession({ ...session, ontology: e.target.value, scenarioId: "" })}
              >
                {ontologies.map((o) => (
                  <option key={o.apiName} value={o.apiName}>
                    {o.apiName} (v{o.activeVersion ?? "-"})
                  </option>
                ))}
              </select>
            ) : (
              <input
                className="small-input"
                value={session.ontology}
                onChange={(e) => setSession({ ...session, ontology: e.target.value })}
              />
            )}
          </label>

          <label title="开发模式 X-Actor 身份">
            Actor:
            <input
              className="small-input"
              value={session.actor}
              onChange={(e) => setSession({ ...session, actor: e.target.value })}
            />
          </label>

          <label title="用户组 X-Actor-Groups（如 finance,approvers）">
            Groups:
            <input
              className="small-input"
              placeholder="finance,approvers"
              value={session.groups}
              onChange={(e) => setSession({ ...session, groups: e.target.value })}
            />
          </label>

          <button className="btn-ghost" onClick={() => void loadMetadata()} disabled={loading}>
            {loading ? "加载中…" : "重载元数据"}
          </button>
        </div>
      </header>

      {session.scenarioId && (
        <div className="scenario-banner">
          <span>
            当前处于 Copy-on-Write 推演沙箱覆盖视图：<code>X-Onto-Scenario: {session.scenarioId}</code>
            （所有查询、聚合、图谱、只读函数均实时融合沙箱增量，外部写回已隔离）
          </span>
          <button className="btn-secondary" onClick={() => setSession({ ...session, scenarioId: "" })}>
            退出沙箱视图（回到主库基线）
          </button>
        </div>
      )}

      <main className="console-main">
        {err && (
          <div className="alert-error">
            <strong>无法从 OMS 加载编译后本体元数据 ({session.ontology})：</strong> {err}
            <div className="muted" style={{ marginTop: 4 }}>
              请确认已启动 <code>make run-oms</code> 并通过 <code>ontoctl publish</code> 发布了任意 YAML 本体。
            </div>
          </div>
        )}

        {compiled && moduleKey === "topology" && <TopologyView ontology={compiled} session={session} />}
        {compiled && moduleKey === "explorer" && <ExplorerView ontology={compiled} session={session} />}
        {compiled && moduleKey === "scenarios" && (
          <ScenarioActionView
            ontology={compiled}
            session={session}
            onPinScenario={(id) => setSession((prev) => ({ ...prev, scenarioId: id }))}
            onRefreshScenariosCount={setPendingApprovals}
          />
        )}
        {moduleKey === "ops" && <OpsMonitorView session={session} />}
      </main>
    </div>
  );
}
