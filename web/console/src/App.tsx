import { Callout, Intent, Spinner } from "@blueprintjs/core";
import { useCallback, useEffect, useState } from "react";
import { getCompiledOntology, listOntologies, listScenarios, type SessionConfig } from "./api";
import { FoundryShell, type FoundryAppKey } from "./components/FoundryShell";
import { AipAgentStudioView } from "./modules/AipAgentStudioView";
import { ObjectExplorerView } from "./modules/ObjectExplorerView";
import { OntologyManagerView } from "./modules/OntologyManagerView";
import { PlatformMonitorView } from "./modules/PlatformMonitorView";
import { VertexScenarioView } from "./modules/VertexScenarioView";
import type { CompiledOntology, ObjectView, OntologySummary, ScenarioMeta } from "./types";

export function App() {
  const [activeApp, setActiveApp] = useState<FoundryAppKey>("ontology-manager");
  const [session, setSession] = useState<SessionConfig>(() => ({
    actor: import.meta.env.VITE_ACTOR || "alice",
    groups: import.meta.env.VITE_ACTOR_GROUPS || "finance,approvers",
    token: import.meta.env.VITE_TOKEN || "",
    ontology: import.meta.env.VITE_ONTOLOGY || "supply_chain",
    scenarioId: "",
  }));

  const [ontologies, setOntologies] = useState<OntologySummary[]>([]);
  const [compiled, setCompiled] = useState<CompiledOntology | null>(null);
  const [scenarios, setScenarios] = useState<ScenarioMeta[]>([]);
  const [loading, setLoading] = useState<boolean>(false);
  const [err, setErr] = useState<string>("");

  // Cross-app navigation handoffs
  const [explorerTypeHint, setExplorerTypeHint] = useState<string>("");
  const [vertexSeedHint, setVertexSeedHint] = useState<ObjectView | null>(null);

  const loadMetadata = useCallback(async () => {
    setLoading(true);
    setErr("");
    try {
      let targetOnt = session.ontology;
      try {
        const list = await listOntologies(session);
        setOntologies(list);
        if (list.length > 0 && !list.some((o) => o.apiName === targetOnt)) {
          targetOnt = list.some((o) => o.apiName === "supply_chain") ? "supply_chain" : list[0].apiName;
          setSession((prev) => ({ ...prev, ontology: targetOnt, scenarioId: "" }));
        }
      } catch {
        // Use configured ontology name if OMS discovery endpoint is unavailable.
      }
      const c = await getCompiledOntology({ ...session, ontology: targetOnt });
      setCompiled(c);
      listScenarios({ ...session, ontology: targetOnt })
        .then(setScenarios)
        .catch(() => setScenarios([]));
    } catch (e) {
      setErr((e as Error).message);
      setCompiled(null);
    } finally {
      setLoading(false);
    }
  }, [session.ontology, session.actor, session.groups, session.token]);

  useEffect(() => {
    void loadMetadata();
  }, [loadMetadata]);

  const pendingApprovals = scenarios.filter((s) => s.status === "PENDING_APPROVAL").length;
  const activeCompiled = compiled && compiled.apiName === session.ontology ? compiled : null;

  return (
    <FoundryShell
      activeApp={activeApp}
      onSelectApp={setActiveApp}
      session={session}
      onUpdateSession={(next) => {
        if (next.ontology !== session.ontology) {
          setExplorerTypeHint("");
          setVertexSeedHint(null);
        }
        setSession(next);
      }}
      ontologies={ontologies}
      compiled={activeCompiled}
      scenarios={scenarios}
      pendingApprovals={pendingApprovals}
      loading={loading}
      onReload={() => void loadMetadata()}
    >
      {err && (
        <div style={{ padding: 16 }}>
          <Callout intent={Intent.DANGER} title={`Unable to load compiled ontology (${session.ontology})`}>
            {err}
          </Callout>
        </div>
      )}

      {!activeCompiled && !err && (
        <div style={{ padding: 48, textAlign: "center" }}>
          <Spinner size={28} />
        </div>
      )}

      {activeCompiled && activeApp === "ontology-manager" && (
        <OntologyManagerView
          ontology={activeCompiled}
          session={session}
          onExploreType={(ot) => {
            setExplorerTypeHint(ot);
            setActiveApp("object-explorer");
          }}
        />
      )}

      {activeCompiled && activeApp === "object-explorer" && (
        <ObjectExplorerView
          ontology={activeCompiled}
          session={session}
          initialObjectType={explorerTypeHint}
          onOpenInVertex={(obj) => {
            setVertexSeedHint(obj);
            setActiveApp("vertex");
          }}
        />
      )}

      {activeCompiled && activeApp === "vertex" && (
        <VertexScenarioView
          ontology={activeCompiled}
          session={session}
          initialSeed={vertexSeedHint}
          onActivateScenario={(scnId) => setSession((prev) => ({ ...prev, scenarioId: scnId }))}
          onScenariosChanged={setScenarios}
        />
      )}

      {activeCompiled && activeApp === "agent-studio" && (
        <AipAgentStudioView
          ontology={activeCompiled}
          session={session}
          onActivateScenario={(scnId) => {
            setSession((prev) => ({ ...prev, scenarioId: scnId }));
            setActiveApp("vertex");
          }}
        />
      )}

      {activeCompiled && activeApp === "platform-monitor" && (
        <PlatformMonitorView ontology={activeCompiled} session={session} />
      )}
    </FoundryShell>
  );
}
