import {
  Button,
  Classes,
  HTMLSelect,
  Icon,
  InputGroup,
  Intent,
  Popover,
  Tag,
  Tooltip,
} from "@blueprintjs/core";
import type { IconName } from "@blueprintjs/icons";
import { useState, type ReactNode } from "react";
import type { SessionConfig } from "../api";
import type { CompiledOntology, OntologySummary, ScenarioMeta } from "../types";

export type FoundryAppKey = "ontology-manager" | "object-explorer" | "vertex" | "agent-studio" | "platform-monitor";

interface FoundryShellProps {
  activeApp: FoundryAppKey;
  onSelectApp: (app: FoundryAppKey) => void;
  session: SessionConfig;
  onUpdateSession: (next: SessionConfig) => void;
  ontologies: OntologySummary[];
  compiled: CompiledOntology | null;
  scenarios: ScenarioMeta[];
  pendingApprovals: number;
  loading: boolean;
  onReload: () => void;
  children: ReactNode;
}

const APP_META: Record<FoundryAppKey, { label: string; short: string; icon: IconName; subtitle: string }> = {
  "ontology-manager": {
    label: "Ontology Manager",
    short: "OMA",
    icon: "cube",
    subtitle: "Read-Only GitOps Schema · Graph · Versions",
  },
  "object-explorer": {
    label: "Object Explorer",
    short: "Explorer",
    icon: "search-around",
    subtitle: "Filter Charts · PostGIS Map · Object View 360°",
  },
  vertex: {
    label: "Vertex & Scenarios",
    short: "Vertex",
    icon: "graph",
    subtitle: "Object Graph · CoW What-If · AIP Approvals",
  },
  "agent-studio": {
    label: "AIP Agent Studio",
    short: "AIP Agent",
    icon: "predictive-analysis",
    subtitle: "Multi-Turn SSE · Subagents · Skills · Hooks · CoW Sandbox",
  },
  "platform-monitor": {
    label: "Platform Monitor",
    short: "Monitor",
    icon: "pulse",
    subtitle: "Outbox · Indexer · Automate · Temporal",
  },
};

const SUPPLY_CHAIN_APP_URL = import.meta.env.VITE_SUPPLY_CHAIN_APP_URL || "http://127.0.0.1:5175/";
const ENTERPRISE_WORKBENCH_URL = import.meta.env.VITE_ENTERPRISE_WORKBENCH_URL || "http://127.0.0.1:5176/";
const MRO_APP_URL = import.meta.env.VITE_MRO_APP_URL || "http://127.0.0.1:5173/";

export function FoundryShell({
  activeApp,
  onSelectApp,
  session,
  onUpdateSession,
  ontologies,
  compiled,
  scenarios,
  pendingApprovals,
  loading,
  onReload,
  children,
}: FoundryShellProps) {
  const [collapsed, setCollapsed] = useState(false);

  const activeScenario = scenarios.find((s) => s.scenarioId === session.scenarioId);
  const openScenarios = scenarios.filter((s) => s.status === "OPEN" || s.status === "PENDING_APPROVAL");
  const currentMeta = APP_META[activeApp];

  return (
    <div className="foundry-layout">
      {/* Persistent Dark Palantir Foundry Left Rail */}
      <aside className={`foundry-rail ${Classes.DARK} ${collapsed ? "collapsed" : ""}`}>
        <div className="foundry-rail-brand">
          <div className="foundry-brand-mark" title="Foundry Ontology Suite">
            <span className="foundry-hex">O</span>
            {!collapsed && <span>Foundry Suite</span>}
          </div>
          <Button
            minimal
            small
            icon={collapsed ? "chevron-right" : "chevron-left"}
            onClick={() => setCollapsed((c) => !c)}
            title={collapsed ? "Expand sidebar" : "Collapse sidebar"}
          />
        </div>

        <div className="foundry-rail-section">
          {!collapsed && <div className="foundry-rail-label">Ontology Platform</div>}
          {(Object.keys(APP_META) as FoundryAppKey[]).map((key) => {
            const item = APP_META[key];
            const btn = (
              <button
                key={key}
                type="button"
                className={`foundry-nav-btn ${activeApp === key ? "active" : ""}`}
                onClick={() => onSelectApp(key)}
              >
                <Icon icon={item.icon} size={15} />
                {!collapsed && <span>{item.label}</span>}
                {!collapsed && key === "vertex" && pendingApprovals > 0 && (
                  <span className="foundry-nav-badge" title="Pending AIP / Scenario Approvals">
                    {pendingApprovals}
                  </span>
                )}
              </button>
            );
            return collapsed ? (
              <Tooltip key={key} content={item.label} placement="right">
                {btn}
              </Tooltip>
            ) : (
              btn
            );
          })}
        </div>

        <div className="foundry-rail-section" style={{ marginTop: 8 }}>
          {!collapsed && <div className="foundry-rail-label">Workshop Applications</div>}
          <a
            className="foundry-nav-btn"
            href={SUPPLY_CHAIN_APP_URL}
            target="_blank"
            rel="noreferrer"
            title="Open Supply Chain Control Tower Workshop App"
          >
            <Icon icon="globe-network" size={15} color="#4c90f0" />
            {!collapsed && <span>Supply Chain Tower</span>}
            {!collapsed && <Icon icon="share" size={11} style={{ marginLeft: "auto", opacity: 0.6 }} />}
          </a>
          <a
            className="foundry-nav-btn"
            href={ENTERPRISE_WORKBENCH_URL}
            target="_blank"
            rel="noreferrer"
            title="Open Enterprise Agent Workbench (Finance Recon & Customer Questionnaire)"
          >
            <Icon icon="briefcase" size={15} color="#72ca9b" />
            {!collapsed && <span>Enterprise Workbench</span>}
            {!collapsed && <Icon icon="share" size={11} style={{ marginLeft: "auto", opacity: 0.6 }} />}
          </a>
          <a
            className="foundry-nav-btn"
            href={MRO_APP_URL}
            target="_blank"
            rel="noreferrer"
            title="Open MRO Work Order Board"
          >
            <Icon icon="wrench" size={15} color="#8abbff" />
            {!collapsed && <span>MRO Dispatch Board</span>}
            {!collapsed && <Icon icon="share" size={11} style={{ marginLeft: "auto", opacity: 0.6 }} />}
          </a>
        </div>

        {!collapsed && (
          <div className="foundry-rail-footer">
            <div style={{ display: "flex", alignItems: "center", justifyContent: "space-between" }}>
              <span>Kernel</span>
              <Tag minimal intent={Intent.SUCCESS} style={{ fontSize: 10 }}>
                PostGIS 19 · GitOps
              </Tag>
            </div>
            <div className="f-mono" style={{ fontSize: 10.5, color: "#abb3bf" }}>
              {compiled ? `${compiled.apiName} @ v${compiled.version}` : session.ontology}
            </div>
          </div>
        )}
      </aside>

      {/* Main Content Area */}
      <div className="foundry-main-col">
        <header className="foundry-topbar">
          <div className="foundry-breadcrumbs">
            <Icon icon={currentMeta.icon} size={15} color="#2d72d2" style={{ flexShrink: 0 }} />
            <span className="foundry-crumb-title">{currentMeta.label}</span>
            <span className="foundry-crumb-sep">/</span>
            <span className="f-mono" style={{ color: "#2d72d2", fontWeight: 600, whiteSpace: "nowrap" }}>
              {compiled?.apiName || session.ontology}
            </span>
            {compiled && (
              <Tag minimal style={{ fontSize: 11, flexShrink: 0 }}>
                v{compiled.version}
              </Tag>
            )}
          </div>

          <div className="foundry-topbar-controls">
            {/* Global Ontology Switcher */}
            <div className="foundry-inline-field" title="Switch active Ontology served by OMS + Query + Action">
              <Icon icon="database" size={12} />
              <HTMLSelect
                minimal
                value={session.ontology}
                onChange={(e) => onUpdateSession({ ...session, ontology: e.target.value, scenarioId: "" })}
                style={{ fontWeight: 600, fontSize: 12 }}
              >
                {ontologies.length > 0 ? (
                  ontologies.map((o) => (
                    <option key={o.apiName} value={o.apiName}>
                      {o.apiName} (v{o.activeVersion ?? "-"})
                    </option>
                  ))
                ) : (
                  <option value={session.ontology}>{session.ontology}</option>
                )}
              </HTMLSelect>
            </div>

            {/* Scenario Quick Switcher */}
            <div className="foundry-inline-field" title="Switch Baseline vs Copy-on-Write Scenario overlay">
              <Icon icon="git-branch" size={12} color={session.scenarioId ? "#c87619" : undefined} />
              <HTMLSelect
                minimal
                value={session.scenarioId}
                onChange={(e) => onUpdateSession({ ...session, scenarioId: e.target.value })}
                style={{
                  fontSize: 12,
                  fontWeight: session.scenarioId ? 600 : 400,
                  color: session.scenarioId ? "#935610" : undefined,
                }}
              >
                <option value="">Baseline (Production)</option>
                {openScenarios.map((s) => (
                  <option key={s.scenarioId} value={s.scenarioId}>
                    Scenario: {s.name} [{s.status}]
                  </option>
                ))}
              </HTMLSelect>
            </div>

            {/* Identity & Clearance Popover */}
            <Popover
              placement="bottom-end"
              content={
                <div style={{ padding: 14, width: 280 }}>
                  <div style={{ fontWeight: 600, marginBottom: 8 }}>Principal &amp; Clearance Identity</div>
                  <div style={{ display: "flex", flexDirection: "column", gap: 8 }}>
                    <label style={{ fontSize: 11.5 }}>
                      X-Actor (Principal ID)
                      <InputGroup
                        small
                        leftIcon="user"
                        value={session.actor}
                        onChange={(e) => onUpdateSession({ ...session, actor: e.target.value })}
                      />
                    </label>
                    <label style={{ fontSize: 11.5 }}>
                      X-Actor-Groups (Clearance / Approvers)
                      <InputGroup
                        small
                        leftIcon="shield"
                        placeholder="finance,approvers"
                        value={session.groups}
                        onChange={(e) => onUpdateSession({ ...session, groups: e.target.value })}
                      />
                    </label>
                    <div className="f-muted" style={{ fontSize: 11 }}>
                      Tip: Toggle <code>finance</code> group to test live CONFIDENTIAL property redaction.
                    </div>
                  </div>
                </div>
              }
            >
              <Button small minimal icon="user" rightIcon="caret-down">
                <span className="f-mono">{session.actor}</span>
                {session.groups && (
                  <Tag minimal intent={Intent.PRIMARY} style={{ marginLeft: 5, fontSize: 10 }}>
                    {session.groups}
                  </Tag>
                )}
              </Button>
            </Popover>

            <Button small minimal icon="refresh" loading={loading} onClick={onReload} title="Reload metadata from OMS" />
          </div>
        </header>

        {/* Active Copy-on-Write Scenario Banner */}
        {session.scenarioId && (
          <div className="foundry-scenario-banner">
            <div style={{ display: "flex", alignItems: "center", gap: 8 }}>
              <Icon icon="git-branch" size={14} color="#c87619" />
              <strong>Copy-on-Write Scenario Active:</strong>
              <span>{activeScenario?.name || session.scenarioId}</span>
              <Tag minimal intent={Intent.WARNING} className="f-mono">
                X-Onto-Scenario: {session.scenarioId}
              </Tag>
              <span className="f-muted">
                All queries, aggregations, PostGIS maps, functions &amp; Vertex graphs reflect sandbox deltas.
              </span>
            </div>
            <div style={{ display: "flex", gap: 6 }}>
              <Button small intent={Intent.WARNING} outlined onClick={() => onSelectApp("vertex")}>
                Inspect Diff &amp; Commit
              </Button>
              <Button small minimal icon="cross" onClick={() => onUpdateSession({ ...session, scenarioId: "" })}>
                Exit to Baseline
              </Button>
            </div>
          </div>
        )}

        <main className="foundry-body">{children}</main>
      </div>
    </div>
  );
}
