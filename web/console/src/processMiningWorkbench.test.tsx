import { fireEvent, render, screen, waitFor } from "@testing-library/react";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import type { SessionConfig } from "./api";
import { ProcessFlowDiagram } from "./components/ProcessFlowDiagram";
import { VisualWorkshopBuilder } from "./components/VisualWorkshopBuilder";
import { ToastProvider } from "./design-system";
import i18n from "./i18n";
import { enUS } from "./i18n/en-US";
import type { CompiledOntology, ProcessAnalyzeResponse, WorkshopAppSpec } from "./types";
import { WorkshopAppRenderer } from "./views/ViewEngine";

const mockOntology: CompiledOntology = {
  apiName: "mro_ops",
  displayName: "MRO Ops",
  version: 2,
  objectTypes: {
    WorkOrder: {
      apiName: "WorkOrder",
      displayName: "Work Order",
      primaryKey: "orderId",
      titleProperty: "title",
      propertyOrder: ["orderId", "title", "status", "priority"],
      properties: {
        orderId: { apiName: "orderId", displayName: "Order ID", type: { base: "string" }, required: true },
        title: { apiName: "title", displayName: "Title", type: { base: "string" }, required: true },
        status: {
          apiName: "status",
          displayName: "Status",
          type: { base: "string" },
          required: true,
          constraints: { enum: ["OPEN", "IN_PROGRESS", "REVIEW", "CLOSED"] },
        },
        priority: { apiName: "priority", displayName: "Priority", type: { base: "integer" } },
      },
      stateMachine: {
        property: "status",
        initial: "OPEN",
        terminalStates: ["CLOSED"],
        transitions: [
          { from: ["OPEN"], to: "IN_PROGRESS" },
          { from: ["IN_PROGRESS"], to: "REVIEW" },
          { from: ["REVIEW"], to: "IN_PROGRESS" },
          { from: ["REVIEW"], to: "CLOSED" },
        ],
      },
    },
  },
  linkTypes: {},
  actionTypes: {},
  objectViews: {},
  workshopApps: {},
};

const mockSession: SessionConfig = {
  ontology: "mro_ops",
  actor: "alice",
  groups: "ops",
  token: "",
  scenarioId: "",
};

const sampleProcessData: ProcessAnalyzeResponse = {
  objectType: "WorkOrder",
  stateProperty: "status",
  from: "2026-01-01T00:00:00Z",
  to: "2026-03-31T00:00:00Z",
  slaThresholdSeconds: 3600,
  nodes: [
    {
      state: "OPEN",
      enteredCount: 10,
      currentWipCount: 2,
      avgDwellSeconds: 1200,
      p50DwellSeconds: 1000,
      p90DwellSeconds: 2000,
      p95DwellSeconds: 2200,
      slaBreachCount: 0,
      slaBreachRate: 0,
      isTerminal: false,
    },
    {
      state: "IN_PROGRESS",
      enteredCount: 11,
      currentWipCount: 3,
      avgDwellSeconds: 5400,
      p50DwellSeconds: 4200,
      p90DwellSeconds: 8200,
      p95DwellSeconds: 9600,
      slaBreachCount: 4,
      slaBreachRate: 0.36,
      isTerminal: false,
    },
    {
      state: "REVIEW",
      enteredCount: 8,
      currentWipCount: 1,
      avgDwellSeconds: 1800,
      p50DwellSeconds: 1500,
      p90DwellSeconds: 3000,
      p95DwellSeconds: 3200,
      slaBreachCount: 0,
      slaBreachRate: 0,
      isTerminal: false,
    },
    {
      state: "CLOSED",
      enteredCount: 4,
      currentWipCount: 0,
      avgDwellSeconds: 0,
      p50DwellSeconds: 0,
      p90DwellSeconds: 0,
      p95DwellSeconds: 0,
      slaBreachCount: 0,
      slaBreachRate: 0,
      isTerminal: true,
    },
  ],
  edges: [
    { fromState: "OPEN", toState: "IN_PROGRESS", count: 8, ratio: 1, medianTransitionSeconds: 1000, isRework: false },
    { fromState: "IN_PROGRESS", toState: "REVIEW", count: 8, ratio: 1, medianTransitionSeconds: 4200, isRework: false },
    { fromState: "REVIEW", toState: "IN_PROGRESS", count: 3, ratio: 0.375, medianTransitionSeconds: 1200, isRework: true },
    { fromState: "REVIEW", toState: "CLOSED", count: 4, ratio: 0.5, medianTransitionSeconds: 1500, isRework: false },
  ],
  topVariants: [
    {
      path: ["OPEN", "IN_PROGRESS", "REVIEW", "CLOSED"],
      caseCount: 4,
      share: 0.4,
      medianEndToEndSeconds: 7200,
      samplePks: ["WO-1", "WO-2"],
    },
    {
      path: ["OPEN", "IN_PROGRESS", "REVIEW", "IN_PROGRESS"],
      caseCount: 3,
      share: 0.3,
      medianEndToEndSeconds: 14400,
      samplePks: ["WO-3"],
    },
  ],
  summary: {
    totalCases: 10,
    totalTransitions: 23,
    reworkRate: 0.3,
    medianCycleSeconds: 9000,
    scenarioId: "sc-whatif-1",
  },
  ontologyVersion: 2,
  visibility: "pushdown",
};

describe("Process Mining & Workshop process_flow Workbench", () => {
  beforeEach(async () => {
    await i18n.changeLanguage("en-US");
  });

  afterEach(() => {
    vi.restoreAllMocks();
  });

  it("renders ProcessFlowDiagram KPIs, SVG nodes, rework edge, scenario badge, and interactive click callbacks", () => {
    const onNodeClick = vi.fn();
    const onEdgeClick = vi.fn();
    const onVariantClick = vi.fn();
    const onClearCohort = vi.fn();

    render(
      <ProcessFlowDiagram
        ontology={mockOntology}
        data={sampleProcessData}
        activeCohort={{ kind: "node", key: "IN_PROGRESS", label: "State = IN_PROGRESS" }}
        onNodeClick={onNodeClick}
        onEdgeClick={onEdgeClick}
        onVariantClick={onVariantClick}
        onClearCohort={onClearCohort}
      />,
    );

    expect(screen.getByTestId("process-flow-kpis").textContent).toContain("10");
    expect(screen.getByTestId("process-flow-kpis").textContent).toContain("30.0%");
    expect(screen.getByTestId("process-flow-scenario-badge").textContent).toContain("sc-whatif-1");
    expect(screen.getByTestId("process-flow-svg")).toBeTruthy();

    fireEvent.click(screen.getByTestId("process-node-IN_PROGRESS"));
    expect(onNodeClick).toHaveBeenCalledWith(expect.objectContaining({ state: "IN_PROGRESS", currentWipCount: 3 }));

    fireEvent.click(screen.getByTestId("process-edge-REVIEW-IN_PROGRESS"));
    expect(onEdgeClick).toHaveBeenCalledWith(expect.objectContaining({ fromState: "REVIEW", toState: "IN_PROGRESS", isRework: true }));

    fireEvent.click(screen.getByTestId("process-variant-row-0"));
    expect(onVariantClick).toHaveBeenCalledWith(expect.objectContaining({ caseCount: 4, samplePks: ["WO-1", "WO-2"] }), 0);

    fireEvent.click(screen.getByTestId("process-clear-cohort"));
    expect(onClearCohort).toHaveBeenCalledTimes(1);
  });

  it("writes back node cohort filter onto bound ObjectSet in WorkshopAppRenderer", async () => {
    const searchBodies: Array<Record<string, unknown>> = [];
    const fetchMock = vi.spyOn(globalThis, "fetch").mockImplementation(async (input, init) => {
      const url = String(input);
      if (url.includes("/process/analyze")) {
        return new Response(JSON.stringify(sampleProcessData), {
          status: 200,
          headers: { "Content-Type": "application/json" },
        });
      }
      if (url.includes("/objects/WorkOrder/search")) {
        const body = init?.body ? JSON.parse(String(init.body)) : {};
        searchBodies.push(body);
        return new Response(
          JSON.stringify({
            data: [
              { type: "WorkOrder", pk: "WO-1", rid: "ri.wo.1", version: 1, properties: { orderId: "WO-1", title: "Valve Check", status: "IN_PROGRESS" } },
            ],
            ontologyVersion: 2,
          }),
          { status: 200, headers: { "Content-Type": "application/json" } },
        );
      }
      return new Response(JSON.stringify({ data: [], scenarios: [] }), {
        status: 200,
        headers: { "Content-Type": "application/json" },
      });
    });

    const app: WorkshopAppSpec = {
      apiName: "procFlowApp",
      displayName: "Process Flow Ops",
      variables: [{ name: "orders", kind: "objectSet", objectType: "WorkOrder" }],
      widgets: [
        {
          id: "pf1",
          kind: "process_flow",
          title: "WorkOrder Bottlenecks",
          colSpan: 12,
          inputVariable: "orders",
          processFlow: {
            stateProperty: "status",
            slaThresholdSeconds: 3600,
            windowDays: 30,
            topVariantsLimit: 5,
            targetVariable: "orders",
          },
        },
        {
          id: "tbl1",
          kind: "object_table",
          title: "Orders Queue",
          colSpan: 12,
          inputVariable: "orders",
          columns: ["orderId", "title", "status"],
        },
      ],
    };

    render(
      <ToastProvider>
        <WorkshopAppRenderer ontology={mockOntology} session={mockSession} appSpec={app} />
      </ToastProvider>,
    );

    await waitFor(() => {
      expect(screen.getByTestId("process-node-IN_PROGRESS")).toBeTruthy();
    });

    fireEvent.click(screen.getByTestId("process-node-IN_PROGRESS"));

    await waitFor(() => {
      expect(
        searchBodies.some((b) => JSON.stringify(b.where ?? {}).includes('"IN_PROGRESS"')),
      ).toBe(true);
    });
    expect(fetchMock).toHaveBeenCalled();
  });

  it("edits process_flow widget config in VisualWorkshopBuilder and serializes YAML", () => {
    const initialYaml = `workshopApp:
  apiName: flowBuilderTest
  displayName: Flow Builder Test
  variables:
    - name: orders
      kind: objectSet
      objectType: WorkOrder
  widgets:
    - id: pf_main
      kind: process_flow
      title: Bottleneck Graph
      colSpan: 12
      inputVariable: orders
      processFlow:
        stateProperty: status
        slaThresholdSeconds: 3600
        windowDays: 90
        topVariantsLimit: 8
        targetVariable: orders
`;
    const onChangeYaml = vi.fn();
    render(
      <ToastProvider>
        <VisualWorkshopBuilder
          yamlText={initialYaml}
          readOnly={false}
          ontology={mockOntology}
          session={mockSession}
          onChangeYaml={onChangeYaml}
        />
      </ToastProvider>,
    );

    expect(screen.getByTestId("inspector-process-flow")).toBeTruthy();
    fireEvent.change(screen.getByTestId("inspector-process-flow-sla"), { target: { value: "7200" } });
    expect(onChangeYaml).toHaveBeenCalled();
    const updatedYaml = onChangeYaml.mock.calls[onChangeYaml.mock.calls.length - 1][0] as string;
    expect(updatedYaml).toContain("slaThresholdSeconds: 7200");
    expect(updatedYaml).toContain("kind: process_flow");
  });

  it("keeps en-US processFlow and error keys completely free of CJK characters", () => {
    const cjk = /[\u4e00-\u9fff]/;
    for (const [k, v] of Object.entries(enUS.processFlow)) {
      expect(cjk.test(String(v)), `enUS.processFlow.${k} leaked CJK: ${String(v)}`).toBe(false);
    }
    expect(cjk.test(enUS.errors.PROCESS_QUERY_WINDOW_TOO_LARGE)).toBe(false);
    expect(cjk.test(enUS.errors.VIRTUAL_OBJECT_TYPE_UNSUPPORTED)).toBe(false);
    expect(cjk.test(enUS.appBuilder.builderProcessFlowSla)).toBe(false);
    expect(cjk.test(enUS.appBuilder.quiverAddProcessFlow)).toBe(false);
  });
});
