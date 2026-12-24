import { fireEvent, render, screen, waitFor } from "@testing-library/react";
import { beforeEach, describe, expect, it, vi } from "vitest";
import { ToastProvider } from "./design-system";
import i18n from "./i18n";
import type { CompiledOntology } from "./types";
import type { SessionConfig } from "./api";

const mockCallMCP = vi.fn();
const mockCloseMCPSession = vi.fn();
const mockSubmitFeedback = vi.fn();
const mockListFeedback = vi.fn();
const mockPromoteFeedback = vi.fn();
const mockListEvalSuites = vi.fn();
const mockListEvalRuns = vi.fn();
const mockListOnlinePolicies = vi.fn();
const mockListOnlineResults = vi.fn();
const mockListPipelineDefs = vi.fn();
const mockListDatasets = vi.fn();
const mockListRuntimes = vi.fn();
const mockListQuarantine = vi.fn();

vi.mock("./api", async (importOriginal) => {
  const actual = await importOriginal<typeof import("./api")>();
  return {
    ...actual,
    callPlaygroundMCP: (...args: unknown[]) => mockCallMCP(...args),
    closePlaygroundMCPSession: (...args: unknown[]) => mockCloseMCPSession(...args),
    submitAgentMessageFeedback: (...args: unknown[]) => mockSubmitFeedback(...args),
    listAgentFeedback: (...args: unknown[]) => mockListFeedback(...args),
    promoteAgentFeedback: (...args: unknown[]) => mockPromoteFeedback(...args),
    listEvalSuites: (...args: unknown[]) => mockListEvalSuites(...args),
    listEvalRuns: (...args: unknown[]) => mockListEvalRuns(...args),
    listOnlineEvalPolicies: (...args: unknown[]) => mockListOnlinePolicies(...args),
    listOnlineEvalResults: (...args: unknown[]) => mockListOnlineResults(...args),
    listPipelineDefs: (...args: unknown[]) => mockListPipelineDefs(...args),
    listDatasets: (...args: unknown[]) => mockListDatasets(...args),
    listFunctionRuntimes: (...args: unknown[]) => mockListRuntimes(...args),
    listPipelineQuarantine: (...args: unknown[]) => mockListQuarantine(...args),
    listPipelineDAGRuns: vi.fn().mockResolvedValue([]),
  };
});

import { ProtocolPlaygroundPanel } from "./components/ProtocolPlaygroundPanel";
import { AgentMessageFeedbackBar } from "./components/AgentMessageFeedbackBar";
import { AIEngineeringPanel } from "./components/AIEngineeringPanel";
import { PipelineBuilderView } from "./modules/PipelineBuilderView";

const SESSION: SessionConfig = {
  actor: "alice",
  groups: "sys_admin,analysts",
  token: "test-jwt",
  ontology: "supply_chain",
  scenarioId: "",
  branch: "main",
};

const ONTOLOGY = {
  apiName: "supply_chain",
  displayName: "Supply Chain",
  version: 6,
  objectTypes: {
    SupplyOrder: {
      apiName: "SupplyOrder",
      displayName: "Supply Order",
      primaryKey: "orderId",
      titleProperty: "orderId",
      propertyOrder: ["orderId", "customerName"],
      properties: {
        orderId: { apiName: "orderId", type: { base: "string" } },
        customerName: { apiName: "customerName", type: { base: "string" } },
      },
    },
  },
  linkTypes: {},
  actionTypes: {},
  interfaceTypes: {},
  functionTypes: {
    assessDisruptionLogic: {
      apiName: "assessDisruptionLogic",
      kind: "llm",
      displayName: "Assess Disruption",
      paramOrder: ["order"],
      parameters: {
        order: { apiName: "order", required: true, type: { kind: "objectRef", objectType: "SupplyOrder" } },
      },
      output: {
        type: { kind: "value", value: { base: "struct" } },
        fields: {
          severity: { apiName: "severity", required: true, type: { base: "string" } },
          recommendedLane: { apiName: "recommendedLane", required: true, type: { base: "string" } },
        },
      },
      llm: {
        model: { provider: "openai", name: "gpt-4o-mini" },
        prompt: { template: "Assess {{order}}" },
      },
      ai: { exposeToAgents: true },
    },
  },
  agentTypes: {
    supplyCopilot: {
      apiName: "supplyCopilot",
      displayName: "Supply Chain Copilot",
      permissionMode: "default",
    },
  },
} as unknown as CompiledOntology;

describe("MCP multi-version playground, feedback flywheel, and pipeline AIP_LOGIC UI", () => {
  beforeEach(async () => {
    vi.clearAllMocks();
    await i18n.changeLanguage("en-US");
    mockListEvalSuites.mockResolvedValue([]);
    mockListEvalRuns.mockResolvedValue([]);
    mockListOnlinePolicies.mockResolvedValue([]);
    mockListOnlineResults.mockResolvedValue({
      results: [],
      summary: { totalSamples: 0, passedSamples: 0, passRate: 0, avgScore: 0, totalCostCny: 0, alertTriggered: false },
    });
    mockListPipelineDefs.mockResolvedValue([]);
    mockListDatasets.mockResolvedValue([]);
    mockListRuntimes.mockResolvedValue([]);
    mockListQuarantine.mockResolvedValue([]);
  });

  it("supports MCP 2025-03-26 handshake session and prompts/list + prompts/get in ProtocolPlaygroundPanel", async () => {
    mockCallMCP.mockImplementation(async (_cfg, method, _params, opts) => {
      if (method === "initialize") {
        return {
          status: 200,
          ok: true,
          durationMs: 5,
          sessionId: "eyJ2IjoiMjAyNS0wMy0yNiJ9.hmacsig",
          protocolVersion: opts?.protocolVersion ?? "2025-03-26",
          result: { protocolVersion: "2025-03-26", capabilities: { tools: {}, prompts: {} } },
          rawText: "{}",
        };
      }
      if (method === "notifications/initialized") {
        return { status: 202, ok: true, durationMs: 2, sessionId: opts?.sessionId, rawText: "" };
      }
      if (method === "tools/list") {
        return {
          status: 200,
          ok: true,
          durationMs: 4,
          result: { tools: [{ name: "ontology_describe", description: "Describe ontology" }] },
          rawText: "{}",
        };
      }
      if (method === "prompts/list") {
        return {
          status: 200,
          ok: true,
          durationMs: 4,
          result: {
            prompts: [
              {
                name: "logic_assessDisruptionLogic",
                title: "Assess Disruption",
                description: "Read-only disruption assessment",
                arguments: [{ name: "order", required: true }],
              },
            ],
          },
          rawText: "{}",
        };
      }
      if (method === "prompts/get") {
        return {
          status: 200,
          ok: true,
          durationMs: 7,
          result: {
            description: "Read-only disruption assessment",
            messages: [{ role: "user", content: { type: "text", text: "Assess ORD-8801" } }],
          },
          rawText: "{}",
        };
      }
      return { status: 200, ok: true, durationMs: 1, result: {}, rawText: "{}" };
    });

    render(
      <ToastProvider>
        <ProtocolPlaygroundPanel session={SESSION} ontology={ONTOLOGY} />
      </ToastProvider>,
    );

    fireEvent.click(screen.getByText("MCP Tool Debugger"));
    await waitFor(() => expect(screen.getByTestId("playground-mcp-version")).toBeTruthy());

    fireEvent.change(screen.getByTestId("playground-mcp-version"), { target: { value: "2025-03-26" } });
    await waitFor(() => expect(screen.getByTestId("playground-mcp-session-badge").textContent).toContain("HMAC Session"));

    fireEvent.click(screen.getByText(/^Prompts/));
    await waitFor(() => expect(screen.getByTestId("mcp-prompt-item-logic_assessDisruptionLogic")).toBeTruthy());

    fireEvent.click(screen.getByTestId("playground-mcp-get-prompt"));
    await waitFor(() => expect(screen.getByTestId("playground-mcp-output").textContent).toContain("Assess ORD-8801"));
  });

  it("submits redacted message feedback and promotes it into an EvalSuite in the Feedback Flywheel tab", async () => {
    mockSubmitFeedback.mockResolvedValue({
      id: "fb_1",
      ontology: "supply_chain",
      sessionId: "sess-1",
      messageId: "msg-2",
      actor: "alice",
      rating: "DOWN",
      reasonTags: ["HALLUCINATION"],
      goldenCorrection: "Escalate ORD-8801 via <PII_PHONE_01>",
      redactedInput: "Check ORD-8801 for <PII_PHONE_01>",
      redactedOutput: "No issue found.",
      piiSummary: { totalReplaced: 2, byCategory: { PHONE: 2 } },
      status: "PENDING",
      createdAt: "2026-12-24T00:00:00Z",
      updatedAt: "2026-12-24T00:00:00Z",
    });

    const { unmount } = render(
      <ToastProvider>
        <AgentMessageFeedbackBar session={SESSION} sessionId="sess-1" messageId="msg-2" />
      </ToastProvider>,
    );

    fireEvent.click(screen.getByTestId("feedback-down-msg-2"));
    fireEvent.click(screen.getByTestId("feedback-tag-HALLUCINATION"));
    fireEvent.change(screen.getByTestId("feedback-golden-msg-2"), {
      target: { value: "Escalate ORD-8801 via 13800138000" },
    });
    fireEvent.click(screen.getByTestId("feedback-submit-msg-2"));

    await waitFor(() => expect(mockSubmitFeedback).toHaveBeenCalledTimes(1));
    unmount();

    mockListFeedback.mockResolvedValue([
      {
        id: "fb_1",
        ontology: "supply_chain",
        sessionId: "sess-1",
        messageId: "msg-2",
        agentType: "supplyCopilot",
        actor: "alice",
        rating: "DOWN",
        reasonTags: ["HALLUCINATION"],
        goldenCorrection: "Escalate ORD-8801 via <PII_PHONE_01>",
        redactedInput: "Check ORD-8801 for <PII_PHONE_01>",
        redactedOutput: "No issue found.",
        piiSummary: { totalReplaced: 2, byCategory: { PHONE: 2 } },
        status: "PENDING",
        createdAt: "2026-12-24T00:00:00Z",
        updatedAt: "2026-12-24T00:00:00Z",
        unredactedAccessible: true,
        unredactedInputPreview: "Check ORD-8801 for 13800138000",
        unredactedOutputPreview: "No issue found.",
      },
    ]);
    mockPromoteFeedback.mockResolvedValue({
      feedback: {
        id: "fb_1",
        status: "PROMOTED",
        promotedSuite: "supply_chain_flywheel",
        promotedCaseId: "fb_1",
      },
    });

    render(
      <ToastProvider>
        <AIEngineeringPanel ontology={ONTOLOGY} session={SESSION} section="evals" />
      </ToastProvider>,
    );

    fireEvent.click(screen.getByText("Production Feedback Flywheel"));
    await waitFor(() => expect(screen.getByTestId("feedback-item-fb_1")).toBeTruthy());

    fireEvent.change(screen.getByTestId("feedback-suite-input-fb_1"), {
      target: { value: "supply_chain_flywheel" },
    });
    fireEvent.click(screen.getByTestId("feedback-promote-btn-fb_1"));

    await waitFor(() =>
      expect(mockPromoteFeedback).toHaveBeenCalledWith(SESSION, "fb_1", {
        action: "PROMOTE",
        suiteName: "supply_chain_flywheel",
      }),
    );
  });

  it("adds and configures an AIP_LOGIC node in PipelineBuilderView", async () => {
    render(
      <ToastProvider>
        <PipelineBuilderView ontology={ONTOLOGY} session={SESSION} />
      </ToastProvider>,
    );

    await waitFor(() => expect(screen.getByTestId("pipeline-add-node-aip_logic")).toBeTruthy());
    fireEvent.click(screen.getByTestId("pipeline-add-node-aip_logic"));

    await waitFor(() => expect(screen.getByTestId("pipeline-aip-logic-inspector")).toBeTruthy());
    expect((screen.getByTestId("pipeline-aip-logic-fn-select") as HTMLSelectElement).value).toBe(
      "assessDisruptionLogic",
    );
    expect((screen.getByTestId("pipeline-aip-logic-max-rows") as HTMLInputElement).value).toBe("5000");
    expect((screen.getByTestId("pipeline-aip-logic-concurrency") as HTMLInputElement).value).toBe("4");
    expect((screen.getByTestId("pipeline-aip-logic-onerror") as HTMLSelectElement).value).toBe("QUARANTINE");
  });
});
