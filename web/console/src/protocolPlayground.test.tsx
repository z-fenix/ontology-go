import { cleanup, fireEvent, render, screen, waitFor } from "@testing-library/react";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import type { SessionConfig } from "./api";
import { ProtocolPlaygroundPanel } from "./components/ProtocolPlaygroundPanel";
import { ToastProvider } from "./design-system";
import i18n from "./i18n";
import type { CompiledOntology } from "./types";

const mockExecRest = vi.fn();
const mockExecGraphQL = vi.fn();
const mockCallMCP = vi.fn();

vi.mock("./api", async (importOriginal) => {
  const actual = await importOriginal<typeof import("./api")>();
  return {
    ...actual,
    executePlaygroundRest: (...args: unknown[]) => mockExecRest(...args),
    executePlaygroundGraphQL: (...args: unknown[]) => mockExecGraphQL(...args),
    callPlaygroundMCP: (...args: unknown[]) => mockCallMCP(...args),
  };
});

const SESSION: SessionConfig = {
  actor: "alice",
  groups: "sys_admin",
  token: "live-jwt",
  ontology: "mro",
  scenarioId: "sc-dev-1",
  branch: "feat/playground",
};

const ONTOLOGY: CompiledOntology = {
  apiName: "mro",
  displayName: "Aviation MRO",
  version: 2,
  objectTypes: {
    Aircraft: {
      apiName: "Aircraft",
      displayName: "Aircraft",
      primaryKey: "tailNumber",
      titleProperty: "tailNumber",
      propertyOrder: ["tailNumber", "baseAirport"],
      properties: {
        tailNumber: { apiName: "tailNumber", type: { base: "string" }, required: true, sensitivity: "INTERNAL" },
        baseAirport: { apiName: "baseAirport", type: { base: "string" }, required: false, sensitivity: "INTERNAL" },
      },
    },
    WorkOrder: {
      apiName: "WorkOrder",
      displayName: "Work Order",
      primaryKey: "workOrderId",
      titleProperty: "summary",
      propertyOrder: ["workOrderId", "status", "summary"],
      properties: {
        workOrderId: { apiName: "workOrderId", type: { base: "string" }, required: true, sensitivity: "INTERNAL" },
        status: { apiName: "status", type: { base: "string" }, required: true, sensitivity: "INTERNAL" },
        summary: { apiName: "summary", type: { base: "string" }, required: false, sensitivity: "INTERNAL" },
      },
    },
  },
  linkTypes: {
    aircraftWorkOrders: {
      apiName: "aircraftWorkOrders",
      from: { objectType: "Aircraft", apiName: "workOrders", cardinality: "MANY" },
      to: { objectType: "WorkOrder", apiName: "aircraft", cardinality: "ONE" },
      foreignKey: { on: "WorkOrder", property: "tailNumber" },
    },
  },
  actionTypes: {
    groundAircraft: {
      apiName: "groundAircraft",
      displayName: "Ground Aircraft",
      paramOrder: ["aircraft", "reason"],
      parameters: {
        aircraft: { apiName: "aircraft", type: { kind: "objectRef", objectType: "Aircraft" }, required: true },
        reason: { apiName: "reason", type: { kind: "primitive", base: "string" }, required: true },
      },
      rules: [],
    },
  },
};

beforeEach(() => {
  vi.clearAllMocks();
});

afterEach(() => {
  cleanup();
});

describe.each(["zh-CN", "en-US"] as const)("Live Multi-Protocol Interactive Playground (%s)", (locale) => {
  beforeEach(async () => {
    await i18n.changeLanguage(locale);
  });

  it("executes live REST search, GraphQL introspection + query, and MCP tools/call with Elicitation confirmation", async () => {
    mockExecRest.mockResolvedValue({
      status: 200,
      ok: true,
      durationMs: 18,
      contentType: "application/json",
      bodyText: JSON.stringify({ data: [{ pk: "WO-1", type: "WorkOrder" }], ontologyVersion: 2 }),
      bodyJson: { data: [{ pk: "WO-1", type: "WorkOrder" }], ontologyVersion: 2 },
      headers: {},
    });
    mockExecGraphQL
      .mockResolvedValueOnce({
        status: 200,
        ok: true,
        durationMs: 12,
        data: {
          __schema: {
            queryType: { fields: [{ name: "ontology" }, { name: "WorkOrderList" }] },
            mutationType: { fields: [{ name: "groundAircraft" }] },
          },
        },
        rawText: "{}",
      })
      .mockResolvedValueOnce({
        status: 200,
        ok: true,
        durationMs: 14,
        data: { ontology: { apiName: "mro", version: 2 } },
        rawText: "{}",
      });
    mockCallMCP
      .mockResolvedValueOnce({
        status: 200,
        ok: true,
        durationMs: 9,
        result: {
          resultType: "complete",
          tools: [
            {
              name: "action_groundAircraft",
              description: "Ground an aircraft (requires human confirmation)",
              inputSchema: {
                type: "object",
                properties: { aircraft: { type: "string" }, reason: { type: "string" } },
                required: ["aircraft", "reason"],
              },
            },
          ],
        },
        rawText: "{}",
      })
      .mockResolvedValueOnce({
        status: 200,
        ok: true,
        durationMs: 22,
        result: {
          resultType: "input_required",
          requestState: "state-token-99",
          inputRequests: {
            confirm: {
              method: "elicitation/create",
              params: { message: 'An AI agent wants to run "Ground Aircraft".' },
            },
          },
        },
        rawText: "{}",
      })
      .mockResolvedValueOnce({
        status: 200,
        ok: true,
        durationMs: 31,
        result: {
          resultType: "complete",
          structuredContent: { status: "COMMITTED" },
        },
        rawText: "{}",
      });

    render(
      <ToastProvider>
        <ProtocolPlaygroundPanel session={SESSION} ontology={ONTOLOGY} />
      </ToastProvider>,
    );

    // 1. Live identity context badges (actor, ontology, branch, scenario)
    expect(screen.getByText(/feat\/playground/)).toBeTruthy();
    expect(screen.getByText(/sc-dev-1/)).toBeTruthy();

    // 2. REST execution
    fireEvent.click(screen.getByTestId("playground-rest-send"));
    await waitFor(() => {
      expect(screen.getByTestId("playground-rest-status").textContent).toContain("HTTP 200");
    });
    expect(screen.getByTestId("playground-rest-output").textContent).toContain("WO-1");

    // 3. Switch to GraphQL -> introspection populates fields -> click presets -> execute query
    fireEvent.click(screen.getByText(locale === "zh-CN" ? "GraphQL 调试器" : "GraphQL Debugger"));
    await waitFor(() => {
      expect(screen.getByText("WorkOrderList")).toBeTruthy();
    });
    fireEvent.click(screen.getByTestId("gql-preset-linked-agg"));
    const linkedDoc = (screen.getByTestId("playground-graphql-query") as HTMLTextAreaElement).value;
    expect(linkedDoc).toContain("aircraft_baseAirport");
    expect(linkedDoc).toContain("COUNT_DISTINCT");
    fireEvent.click(screen.getByTestId("gql-preset-as-of"));
    expect((screen.getByTestId("playground-graphql-query") as HTMLTextAreaElement).value).toContain("asOf:");
    fireEvent.click(screen.getByTestId("gql-preset-saved-sets"));
    expect((screen.getByTestId("playground-graphql-query") as HTMLTextAreaElement).value).toContain("savedObjectSets");
    fireEvent.click(screen.getByTestId("gql-preset-ts-formula"));
    expect((screen.getByTestId("playground-graphql-query") as HTMLTextAreaElement).value).toContain("timeseriesFormula");
    fireEvent.click(screen.getByTestId("gql-preset-batch-action"));
    expect((screen.getByTestId("playground-graphql-query") as HTMLTextAreaElement).value).toContain("atomic: true");
    fireEvent.click(screen.getByTestId("gql-preset-undo-action"));
    expect((screen.getByTestId("playground-graphql-query") as HTMLTextAreaElement).value).toContain("undoAction");
    fireEvent.click(screen.getByTestId("gql-preset-ontology"));
    fireEvent.click(screen.getByTestId("playground-graphql-run"));
    await waitFor(() => {
      expect(screen.getByTestId("playground-graphql-output").textContent).toContain('"apiName": "mro"');
    });

    // 4. Switch to MCP -> tools/list loads -> tools/call triggers Elicitation -> Confirm executes
    fireEvent.click(screen.getByText(locale === "zh-CN" ? "MCP 工具调试器" : "MCP Tool Debugger"));
    await waitFor(() => {
      expect(screen.getByTestId("mcp-tool-item-action_groundAircraft")).toBeTruthy();
    });
    fireEvent.click(screen.getByTestId("playground-mcp-call"));
    await waitFor(() => {
      expect(screen.getByTestId("playground-mcp-elicitation")).toBeTruthy();
    });
    fireEvent.click(screen.getByTestId("playground-mcp-confirm-elicit"));
    await waitFor(() => {
      expect(screen.getByTestId("playground-mcp-output").textContent).toContain("COMMITTED");
    });
    expect(mockCallMCP).toHaveBeenLastCalledWith(
      SESSION,
      "tools/call",
      expect.objectContaining({
        name: "action_groundAircraft",
        requestState: "state-token-99",
        inputResponses: { confirm: { action: "accept", content: { confirm: true } } },
      }),
    );
  });
});
