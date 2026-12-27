import { cleanup, fireEvent, render, screen, waitFor } from "@testing-library/react";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import i18n from "./i18n";
import type { CompiledOntology, WorkshopWidgetSpec } from "./types";
import type { SessionConfig } from "./api";
import { WorkshopAipAgentWidget } from "./views/AdvancedWorkshopWidgets";
import { ToastProvider } from "./design-system";

const mockCreateAgentSession = vi.fn();
const mockSendAgentMessage = vi.fn();
const mockGetAgentSession = vi.fn();
const mockTransitionScenario = vi.fn();

vi.mock("./api", async (importOriginal) => {
  const actual = await importOriginal<typeof import("./api")>();
  return {
    ...actual,
    createAgentSession: (...args: unknown[]) => mockCreateAgentSession(...args),
    sendAgentMessage: (...args: unknown[]) => mockSendAgentMessage(...args),
    getAgentSession: (...args: unknown[]) => mockGetAgentSession(...args),
    transitionScenario: (...args: unknown[]) => mockTransitionScenario(...args),
  };
});

const baseSession: SessionConfig = {
  ontology: "mro",
  actor: "alice",
  groups: "org_admin",
  token: "",
  scenarioId: "",
  branch: "main",
};

const sampleOntology = {
  apiName: "mro",
  displayName: "MRO",
  version: 10,
  objectTypes: {
    WorkOrder: {
      apiName: "WorkOrder",
      displayName: "Work Order",
      primaryKey: "id",
      propertyOrder: ["id", "status"],
      properties: {
        id: { apiName: "id", type: { base: "string" } },
        status: { apiName: "status", type: { base: "string" } },
      },
    },
  },
  agentTypes: {
    mroCopilot: {
      apiName: "mroCopilot",
      displayName: "MRO Copilot",
      permissionMode: "auto_safe",
    },
  },
  linkTypes: {},
  actionTypes: {},
} as unknown as CompiledOntology;

describe("Workshop embedded aip_agent Scenario-First Proposal Card", () => {
  beforeEach(async () => {
    vi.clearAllMocks();
    await i18n.changeLanguage("zh-CN");
  });

  afterEach(() => {
    cleanup();
  });

  it("sends workshop surface + bound KPI metrics and renders interactive Scenario Proposal Card in zh-CN and en-US", async () => {
    const onSelectScenario = vi.fn();
    const onScenarioApplied = vi.fn();

    mockCreateAgentSession.mockResolvedValue({ sessionId: "ags-ws-1234", status: "IDLE" });
    mockSendAgentMessage.mockResolvedValue({ session: { sessionId: "ags-ws-1234" }, status: "RUNNING" });
    mockGetAgentSession.mockResolvedValue({
      session: { sessionId: "ags-ws-1234", status: "WAITING_APPROVAL", activeScenarioId: "sc-proposal-1" },
      messages: [
        {
          messageId: "m-1",
          seq: 1,
          role: "user",
          content: [{ type: "text", text: "Reschedule urgent work orders" }],
          createdAt: "2026-12-26T10:00:00Z",
        },
        {
          messageId: "m-2",
          seq: 2,
          role: "assistant",
          content: [
            {
              type: "scenario_proposal",
              text: "Staged rescheduleWorkOrder in CoW Scenario sc-proposal-1.",
              scenarioProposal: {
                scenarioId: "sc-proposal-1",
                scenarioName: "Workshop Proposal (rescheduleWorkOrder)",
                status: "OPEN",
                stepCount: 1,
                editSummary: { created: 0, modified: 2, deleted: 0, links: 0 },
                kpiDeltas: [
                  {
                    metricId: "kpi_open",
                    label: "Open Orders",
                    objectType: "WorkOrder",
                    property: "id",
                    op: "count",
                    baseline: 12,
                    scenarioValue: 10,
                    delta: -2,
                    deltaPercent: -16.7,
                  },
                ],
              },
            },
          ],
          createdAt: "2026-12-26T10:00:02Z",
        },
      ],
      toolCalls: [],
      approvals: [],
      subagents: [],
    });
    mockTransitionScenario.mockResolvedValue({ scenarioId: "sc-proposal-1", status: "PENDING_APPROVAL" });

    const widget: WorkshopWidgetSpec = {
      id: "agent_1",
      kind: "aip_agent",
      title: "MRO Assistant",
      agentType: "mroCopilot",
      contextVariables: ["orders"],
    };
    const pageWidgets: WorkshopWidgetSpec[] = [
      {
        id: "kpi_open",
        kind: "metric_card",
        title: "Open Orders",
        inputVariable: "orders",
        metric: { op: "count" },
      },
      widget,
    ];

    render(
      <ToastProvider>
        <WorkshopAipAgentWidget
          ontology={sampleOntology}
          session={baseSession}
          widget={widget}
          title="MRO Assistant"
          variables={{}}
          objectSets={{
            orders: {
              objectType: "WorkOrder",
              filters: {},
              searchText: "",
              rows: [],
              loading: false,
            },
          }}
          activeScenarioId=""
          pageWidgets={pageWidgets}
          onSelectScenario={onSelectScenario}
          onScenarioApplied={onScenarioApplied}
        />
      </ToastProvider>,
    );

    fireEvent.change(screen.getByTestId("workshop-agent-input-agent_1"), {
      target: { value: "Reschedule urgent work orders" },
    });
    fireEvent.click(screen.getByTestId("workshop-agent-send-agent_1"));

    await waitFor(() => {
      expect(screen.getByTestId("workshop-scenario-proposal-card")).toBeTruthy();
    });

    // Verified Workshop surface + KPI metric extraction passed to createAgentSession
    expect(mockCreateAgentSession).toHaveBeenCalledWith(
      baseSession,
      expect.objectContaining({
        surface: "workshop",
        agentType: "mroCopilot",
        kpiMetrics: [expect.objectContaining({ id: "kpi_open", objectType: "WorkOrder", op: "count" })],
      }),
    );

    const card = screen.getByTestId("workshop-scenario-proposal-card");
    expect(card.textContent).toContain("沙箱方案预览卡");
    expect(card.textContent).toContain("修改 2");
    expect(screen.getByTestId("proposal-kpi-delta-kpi_open").textContent).toContain("12 → 10");

    // Click "Preview Full Page in Scenario"
    fireEvent.click(screen.getByTestId("proposal-preview-scenario-sc-proposal-1"));
    expect(onSelectScenario).toHaveBeenCalledWith("sc-proposal-1");

    // Switch to en-US and verify pure English chrome
    await i18n.changeLanguage("en-US");
    await waitFor(() => {
      expect(screen.getByTestId("workshop-scenario-proposal-card").textContent).toContain("Scenario Proposal Preview");
      expect(screen.getByTestId("proposal-submit-scenario-sc-proposal-1").textContent).toContain("Submit for Approval / Apply");
    });

    // Click "Submit for Approval / Apply"
    fireEvent.click(screen.getByTestId("proposal-submit-scenario-sc-proposal-1"));
    await waitFor(() => {
      expect(mockTransitionScenario).toHaveBeenCalledWith(baseSession, "sc-proposal-1", "propose");
      expect(onScenarioApplied).toHaveBeenCalled();
    });
  });
});
