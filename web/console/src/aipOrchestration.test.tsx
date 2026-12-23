import { cleanup, fireEvent, render, screen, waitFor } from "@testing-library/react";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import type { SessionConfig } from "./api";
import { AgentGuardrailsPanel } from "./components/AgentGuardrailsPanel";
import { DatasetOrchestrationPanel } from "./components/DatasetOrchestrationPanel";
import { ToastProvider } from "./design-system";
import i18n from "./i18n";
import { AipAgentStudioView } from "./modules/AipAgentStudioView";
import type { CompiledOntology } from "./types";

const sampleSession: SessionConfig = {
  ontology: "supply_chain",
  actor: "alice",
  groups: "sys_admin,ops",
  token: "test-token",
  scenarioId: "",
  branch: "main",
};

const sampleOntology: CompiledOntology = {
  apiName: "supply_chain",
  displayName: "Global Supply Chain",
  version: 4,
  objectTypes: {},
  linkTypes: {},
  actionTypes: {},
  functionTypes: {},
  agentTypes: {
    supplyChainCopilot: {
      apiName: "supplyChainCopilot",
      displayName: "Supply Chain Copilot",
      permissionMode: "default",
      model: {
        provider: "anthropic",
        name: "claude-sonnet-5-5",
        fallbacks: [{ provider: "openai", name: "gpt-4o-mini" }],
      },
      capabilities: {
        knowledgeSources: [{ mediaSet: "supply_chain_sops", topK: 5, minScore: 0.35, mode: "hybrid" }],
        subAgents: ["disruptionAuditor"],
        allowReadTools: true,
      },
      guardrails: {
        directInjection: "BLOCK",
        indirectInjection: "SANITIZE",
        taintDowngradeToApproval: true,
        canaryProtection: true,
      },
    },
    disruptionAuditor: {
      apiName: "disruptionAuditor",
      displayName: "Disruption Auditor",
      permissionMode: "plan",
      capabilities: { allowReadTools: true },
    },
  },
};

beforeEach(async () => {
  await i18n.changeLanguage("en-US");
});

afterEach(() => {
  cleanup();
  vi.restoreAllMocks();
});

describe("AIP Knowledge/Delegation/PII/Failover & Dataset Cascade Orchestration UI", () => {
  it("displays AgentType knowledgeSources, subAgents, model fallbacks and provider failover health with PII_REDACTED audit filter", async () => {
    const fetchMock = vi.fn(async (input: RequestInfo | URL) => {
      const url = typeof input === "string" ? input : input instanceof URL ? input.toString() : input.url;
      if (url.includes("/agent/capabilities")) {
        return new Response(
          JSON.stringify({
            actor: "alice",
            groups: ["sys_admin"],
            models: [{ provider: "openai", model: "gpt-4o-mini", isCloud: true, available: true, label: "OpenAI gpt-4o-mini" }],
            skills: [],
            hooks: [],
            mcpServers: [],
            devWorkspace: false,
            maxTurns: 10,
            maxCostCny: 20,
          }),
          { status: 200, headers: { "Content-Type": "application/json" } },
        );
      }
      if (url.includes("/agent/sessions") || url.includes("/agent/approvals")) {
        return new Response(JSON.stringify({ sessions: [], approvals: [] }), {
          status: 200,
          headers: { "Content-Type": "application/json" },
        });
      }
      if (url.includes("/agent/providers/health")) {
        return new Response(
          JSON.stringify({
            models: [],
            health: {
              fallbackChain: [{ provider: "openai", name: "gpt-4o-mini" }],
              endpoints: [
                { provider: "anthropic", model: "claude-sonnet-5-5", state: "OPEN", consecutiveErrors: 3, cooldownRemainingSec: 42 },
              ],
            },
          }),
          { status: 200, headers: { "Content-Type": "application/json" } },
        );
      }
      if (url.includes("/agent/security/events")) {
        return new Response(
          JSON.stringify({
            events: [
              {
                id: "sec-pii-1",
                ontology: "supply_chain",
                category: "PII_REDACTED",
                severity: "MEDIUM",
                actionTaken: "SANITIZED",
                detectorRule: "external_llm_pii_tokenizer",
                actorId: "alice",
                excerptRedacted: "tokenized 3 PII/sensitive values before external LLM egress",
                createdAt: "2026-12-23T16:00:00Z",
              },
            ],
          }),
          { status: 200, headers: { "Content-Type": "application/json" } },
        );
      }
      return new Response("{}", { status: 200, headers: { "Content-Type": "application/json" } });
    });
    vi.stubGlobal("fetch", fetchMock);

    render(
      <ToastProvider>
        <AipAgentStudioView ontology={sampleOntology} session={sampleSession} />
        <AgentGuardrailsPanel ontology={sampleOntology} session={sampleSession} />
      </ToastProvider>,
    );

    // Select supplyChainCopilot -> verifies knowledgeSources, subAgents, and model fallbacks badges render.
    const sel = screen.getByTestId("agent-type-selector");
    fireEvent.change(sel, { target: { value: "supplyChainCopilot" } });
    await waitFor(() => expect(screen.getByTestId("agent-type-advanced-caps")).toBeTruthy());
    const capsText = screen.getByTestId("agent-type-advanced-caps").textContent || "";
    expect(capsText).toContain("supply_chain_sops");
    expect(capsText).toContain("disruptionAuditor");
    expect(capsText).toContain("openai:gpt-4o-mini");

    // Verify Provider Failover Health card & PII_REDACTED audit event.
    await waitFor(() => {
      const cardText = screen.getByTestId("provider-failover-health-card").textContent || "";
      expect(cardText).toContain("anthropic:claude-sonnet-5-5");
      expect(cardText).toContain("42s");
    });
    await waitFor(() => {
      expect(screen.getByTestId("guardrail-audit-card").textContent).toContain("external_llm_pii_tokenizer");
    });
  });

  it("renders cross-asset dataset orchestration DAG, dispatches cascades, and previews/runs topological backfill", async () => {
    let dispatched = false;
    let backfillStarted = false;
    const fetchMock = vi.fn(async (input: RequestInfo | URL) => {
      const url = typeof input === "string" ? input : input instanceof URL ? input.toString() : input.url;
      if (url.includes("/orchestration/graph")) {
        return new Response(
          JSON.stringify({
            ontology: "supply_chain",
            maxCascadeDepth: 8,
            nodes: [
              { id: "dataset:raw_orders", kind: "DATASET", name: "raw_orders", label: "raw_orders", lastSnapshotId: 1001 },
              { id: "pipeline:pipe_1", kind: "PIPELINE", name: "buildOrders", label: "Build Orders", status: "ACTIVE", cascadeEnabled: true, cooldownSeconds: 30 },
            ],
            edges: [{ from: "dataset:raw_orders", to: "pipeline:pipe_1", kind: "DEPENDS_ON" }],
          }),
          { status: 200, headers: { "Content-Type": "application/json" } },
        );
      }
      if (url.includes("/orchestration/events")) {
        return new Response(
          JSON.stringify({
            events: [
              {
                id: "oev_1",
                ontology: "supply_chain",
                upstreamDataset: "raw_orders",
                upstreamSnapshotId: "1001",
                targetKind: "PIPELINE",
                targetId: "pipe_1",
                targetName: "buildOrders",
                cascadeDepth: 0,
                status: dispatched ? "DISPATCHED" : "PENDING",
                triggeredRunId: dispatched ? "prun_99" : "",
                createdAt: "2026-12-23T16:00:00Z",
              },
            ],
          }),
          { status: 200, headers: { "Content-Type": "application/json" } },
        );
      }
      if (url.includes("/orchestration/dispatch")) {
        dispatched = true;
        return new Response(JSON.stringify({ ontology: "supply_chain", enqueued: 0, dispatched: 1 }), {
          status: 200,
          headers: { "Content-Type": "application/json" },
        });
      }
      if (url.includes("/backfill/plan")) {
        return new Response(
          JSON.stringify({
            ontology: "supply_chain",
            rootDataset: "raw_orders",
            estimatedTasks: 1,
            nodes: [{ order: 1, targetKind: "PIPELINE", targetId: "pipe_1", targetName: "buildOrders", status: "PENDING" }],
          }),
          { status: 200, headers: { "Content-Type": "application/json" } },
        );
      }
      if (url.includes("/backfill/run")) {
        backfillStarted = true;
        return new Response(
          JSON.stringify({
            id: "bfj_100",
            ontology: "supply_chain",
            rootDataset: "raw_orders",
            planNodes: [{ order: 1, targetKind: "PIPELINE", targetId: "pipe_1", targetName: "buildOrders", status: "SUCCEEDED" }],
            completedNodes: ["PIPELINE:pipe_1"],
            status: "SUCCEEDED",
            progressPct: 100,
            createdAt: "2026-12-23T16:00:00Z",
            updatedAt: "2026-12-23T16:00:01Z",
          }),
          { status: 200, headers: { "Content-Type": "application/json" } },
        );
      }
      if (url.includes("/pipelines/backfill")) {
        return new Response(
          JSON.stringify({
            jobs: backfillStarted
              ? [
                  {
                    id: "bfj_100",
                    ontology: "supply_chain",
                    rootDataset: "raw_orders",
                    planNodes: [{ order: 1, targetKind: "PIPELINE", targetId: "pipe_1", targetName: "buildOrders", status: "SUCCEEDED" }],
                    completedNodes: ["PIPELINE:pipe_1"],
                    status: "SUCCEEDED",
                    progressPct: 100,
                    createdAt: "2026-12-23T16:00:00Z",
                    updatedAt: "2026-12-23T16:00:01Z",
                  },
                ]
              : [],
          }),
          { status: 200, headers: { "Content-Type": "application/json" } },
        );
      }
      return new Response("{}", { status: 200, headers: { "Content-Type": "application/json" } });
    });
    vi.stubGlobal("fetch", fetchMock);

    render(
      <ToastProvider>
        <DatasetOrchestrationPanel
          session={sampleSession}
          datasets={[
            {
              id: "dset_1",
              orgId: "default",
              ontology: "supply_chain",
              name: "raw_orders",
              displayName: "raw_orders",
              catalogNamespace: "default__supply_chain",
              tableName: "raw_orders",
              defaultBranch: "main",
              markings: [],
              schemaEvolutionPolicy: "STRICT",
              lastSnapshotId: "1001",
              createdAt: "2026-12-23T00:00:00Z",
              updatedAt: "2026-12-23T00:00:00Z",
            },
          ]}
          pipelines={[]}
        />
      </ToastProvider>,
    );

    await waitFor(() => expect(screen.getByTestId("orchestration-graph-card").textContent).toContain("Build Orders"));
    fireEvent.click(screen.getByTestId("orchestration-dispatch-btn"));
    await waitFor(() => expect(screen.getByTestId("orchestration-events-card").textContent).toContain("prun_99"));

    // Open Backfill modal -> Preview Plan -> Execute Topological Backfill
    fireEvent.click(screen.getByTestId("orchestration-open-backfill-btn"));
    await waitFor(() => expect(screen.getByTestId("backfill-modal-body")).toBeTruthy());
    fireEvent.click(screen.getByTestId("backfill-preview-plan-btn"));
    await waitFor(() => expect(screen.getByTestId("backfill-plan-preview").textContent).toContain("buildOrders"));
    fireEvent.click(screen.getByTestId("backfill-run-btn"));
    await waitFor(() => expect(screen.getByTestId("orchestration-backfills-card").textContent).toContain("bfj_100"));
  });
});
