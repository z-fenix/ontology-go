import { fireEvent, render, screen, waitFor } from "@testing-library/react";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { NL2QueryBar } from "./components/NL2QueryBar";
import { PdfCitationViewer } from "./components/PdfCitationViewer";
import { ToastProvider } from "./design-system";
import { setAppLocale } from "./i18n";
import type { CompiledOntology, WorkshopAppSpec } from "./types";
import { evaluateVisibilityRule, WorkshopAppRenderer } from "./views/ViewEngine";
import type { SessionConfig } from "./api";

// Mock pdfjs-dist locally so jsdom tests exercise both native bbox and text-layer highlight logic without worker threads.
vi.mock("pdfjs-dist/legacy/build/pdf.min.mjs", () => ({
  GlobalWorkerOptions: { workerSrc: "" },
  getDocument: vi.fn(() => ({
    promise: Promise.resolve({
      numPages: 3,
      destroy: vi.fn(() => Promise.resolve()),
      getPage: vi.fn(async (pageNum: number) => ({
        getViewport: () => ({
          width: 600,
          height: 800,
          convertToViewportPoint: (x: number, y: number) => [x, 800 - y],
        }),
        render: () => ({ promise: Promise.resolve() }),
        getTextContent: async () => ({
          items:
            pageNum === 2
              ? [{ str: "EGT temperature exceeded 650C threshold", transform: [1, 0, 0, 12, 72, 620], width: 220, height: 14 }]
              : [{ str: "Cover Page", transform: [1, 0, 0, 14, 72, 700], width: 100, height: 14 }],
        }),
      })),
    }),
    destroy: vi.fn(() => Promise.resolve()),
  })),
}));

vi.mock("./pdf/worker?worker&url", () => ({ default: "/assets/worker.js" }));

const baseSession: SessionConfig = {
  actor: "alice",
  groups: "sys_admin",
  token: "jwt-test-token",
  ontology: "supply_chain",
  scenarioId: "scen-42",
  branch: "feat/workshop-enhancements",
};

const demoOntology: CompiledOntology = {
  apiName: "supply_chain",
  displayName: "Supply Chain",
  version: 5,
  objectTypes: {
    SupplyOrder: {
      apiName: "SupplyOrder",
      displayName: "Supply Order",
      primaryKey: "orderId",
      titleProperty: "customerName",
      propertyOrder: ["orderId", "customerName", "region", "status", "totalValueUsd"],
      properties: {
        orderId: { apiName: "orderId", type: { base: "string" }, required: true },
        customerName: { apiName: "customerName", type: { base: "string" }, required: true },
        region: { apiName: "region", type: { base: "string" }, required: true },
        status: {
          apiName: "status",
          type: { base: "string" },
          required: true,
          constraints: { enum: ["OPEN", "DELAYED", "FULFILLED"] },
        },
        totalValueUsd: { apiName: "totalValueUsd", type: { base: "double" }, required: false },
      },
    },
  },
  linkTypes: {},
  actionTypes: {},
  functionTypes: {
    computeRiskScore: {
      apiName: "computeRiskScore",
      kind: "runtime",
      displayName: "Compute Risk Score",
      parameters: {
        orderId: { apiName: "orderId", type: { kind: "value", value: { base: "string" } }, required: true },
      },
      paramOrder: ["orderId"],
      output: { type: { kind: "value", value: { base: "double" } } },
    },
  },
  agentTypes: {
    supplyChainCopilot: {
      apiName: "supplyChainCopilot",
      displayName: "Supply Chain Copilot",
      permissionMode: "default",
    },
  },
};

const demoAppSpec: WorkshopAppSpec = {
  apiName: "controlTowerFusion",
  displayName: "Control Tower Fusion",
  navigation: "tabs",
  variables: [
    { name: "ordersSet", kind: "objectSet", objectType: "SupplyOrder" },
    { name: "selectedOrder", kind: "selectedObject", objectType: "SupplyOrder" },
    {
      name: "totalOrderSum",
      kind: "aggregation",
      sourceVariable: "ordersSet",
      aggregation: { op: "sum", field: "totalValueUsd" },
    },
    {
      name: "selectedRisk",
      kind: "function",
      function: "computeRiskScore",
      params: { orderId: "{{selectedOrder.pk}}" },
    },
  ],
  pages: [
    {
      id: "main",
      title: "Overview",
      widgets: [
        {
          id: "metricDerivedSum",
          kind: "metric_card",
          title: "Derived Order Value",
          colSpan: 6,
          inputVariable: "totalOrderSum",
          metric: { unit: "USD", tone: "green" },
        },
        {
          id: "metricDerivedFn",
          kind: "metric_card",
          title: "Selected Risk Score",
          colSpan: 6,
          inputVariable: "selectedRisk",
          metric: { unit: "pts", tone: "amber" },
          visibleWhen: { variable: "selectedOrder", op: "isNotEmpty" },
        },
        {
          id: "ordersFeed",
          kind: "object_list",
          title: "Active Orders Feed",
          colSpan: 6,
          inputVariable: "ordersSet",
          outputVariable: "selectedOrder",
          columns: ["region", "totalValueUsd"],
        },
        {
          id: "regionStatusPivot",
          kind: "pivot_table",
          title: "Region x Status Pivot",
          colSpan: 6,
          inputVariable: "ordersSet",
          pivot: { rowProperty: "region", columnProperty: "status", metricOp: "count" },
        },
        {
          id: "embeddedCopilot",
          kind: "aip_agent",
          title: "Embedded Operations Copilot",
          colSpan: 12,
          agentType: "supplyChainCopilot",
          contextVariables: ["selectedOrder", "ordersSet"],
          visibleWhen: { variable: "ordersSet.count", op: "gt", value: 0 },
        },
      ],
    },
  ],
};

function jsonResp(body: unknown, status = 200): Response {
  return new Response(JSON.stringify(body), {
    status,
    headers: { "Content-Type": "application/json" },
  });
}

describe("Workshop derived variables, visibleWhen, pivot/list/agent widgets, NL2QueryBar, and PDF.js bbox citations", () => {
  const fetchMock = vi.fn();

  beforeEach(() => {
    fetchMock.mockReset();
    vi.stubGlobal("fetch", fetchMock);
  });

  afterEach(() => {
    vi.unstubAllGlobals();
    void setAppLocale("zh-CN");
  });

  it("evaluates zero-eval visibleWhen rules accurately across scalar, object, and objectSet.count paths", () => {
    const vars = {
      selectedOrder: { type: "SupplyOrder", pk: "SO-1", rid: "r1", version: 1, properties: { status: "DELAYED", totalValueUsd: 12000 } },
      flag: "",
    };
    const sets = {
      ordersSet: { objectType: "SupplyOrder", filters: {}, searchText: "", rows: [vars.selectedOrder], loading: false },
    };

    expect(evaluateVisibilityRule({ variable: "selectedOrder.status", op: "eq", value: "DELAYED" }, vars, sets)).toBe(true);
    expect(evaluateVisibilityRule({ variable: "selectedOrder.status", op: "neq", value: "DELAYED" }, vars, sets)).toBe(false);
    expect(evaluateVisibilityRule({ variable: "selectedOrder.totalValueUsd", op: "gt", value: 5000 }, vars, sets)).toBe(true);
    expect(evaluateVisibilityRule({ variable: "ordersSet.count", op: "gte", value: 1 }, vars, sets)).toBe(true);
    expect(evaluateVisibilityRule({ variable: "flag", op: "isEmpty" }, vars, sets)).toBe(true);
    expect(evaluateVisibilityRule({ variable: "selectedOrder.status", op: "in", value: ["OPEN", "DELAYED"] }, vars, sets)).toBe(true);
  });

  it("computes derived function & aggregation variables with scenario/branch headers and renders pivot_table, object_list, and embedded aip_agent", async () => {
    await setAppLocale("en-US");
    let capturedFunctionHeaders: Record<string, string> = {};
    let capturedAgentMessageBody: Record<string, unknown> | null = null;

    fetchMock.mockImplementation(async (input: RequestInfo | URL, init?: RequestInit) => {
      const url = String(input);
      const headers = (init?.headers ?? {}) as Record<string, string>;

      if (url.includes("/objects/SupplyOrder/search")) {
        return jsonResp({
          data: [
            {
              type: "SupplyOrder",
              pk: "SO-1001",
              rid: "ri.obj.SO-1001",
              version: 1,
              properties: { orderId: "SO-1001", customerName: "Acme Aero", region: "APAC", status: "DELAYED", totalValueUsd: 45000 },
            },
            {
              type: "SupplyOrder",
              pk: "SO-1002",
              rid: "ri.obj.SO-1002",
              version: 1,
              properties: { orderId: "SO-1002", customerName: "Nordic Air", region: "EMEA", status: "OPEN", totalValueUsd: 30000 },
            },
          ],
          ontologyVersion: 5,
        });
      }

      if (url.includes("/objects/SupplyOrder/aggregate")) {
        const body = init?.body ? JSON.parse(String(init.body)) : {};
        if (Array.isArray(body.groupBy) && body.groupBy.length === 2) {
          return jsonResp({
            groups: [
              { group: { region: "APAC", status: "DELAYED" }, metrics: { value: 1 } },
              { group: { region: "EMEA", status: "OPEN" }, metrics: { value: 1 } },
            ],
            truncated: false,
            ontologyVersion: 5,
          });
        }
        return jsonResp({
          groups: [{ metrics: { value: 75000 } }],
          truncated: false,
          ontologyVersion: 5,
        });
      }

      if (url.includes("/functions/computeRiskScore/execute")) {
        capturedFunctionHeaders = headers;
        return jsonResp({ function: "computeRiskScore", output: 88.5, ontologyVersion: 5 });
      }

      if (url.endsWith("/api/v1/agent/sessions") && init?.method === "POST") {
        return jsonResp({ sessionId: "sess-ws-1", status: "IDLE" });
      }
      if (url.includes("/api/v1/agent/sessions/sess-ws-1/messages") && init?.method === "POST") {
        capturedAgentMessageBody = JSON.parse(String(init.body));
        return jsonResp({ session: { sessionId: "sess-ws-1", status: "IDLE" }, status: "COMPLETED" });
      }
      if (url.includes("/api/v1/agent/sessions/sess-ws-1")) {
        return jsonResp({
          session: { sessionId: "sess-ws-1", status: "IDLE" },
          messages: [
            { messageId: "m1", seq: 1, role: "user", content: [{ type: "text", text: "Summarize risk" }] },
            { messageId: "m2", seq: 2, role: "assistant", content: [{ type: "text", text: "Order SO-1001 in APAC is DELAYED with risk 88.5." }] },
          ],
          toolCalls: [],
          approvals: [],
          subagents: [],
        });
      }
      return jsonResp({});
    });

    render(
      <ToastProvider>
        <WorkshopAppRenderer ontology={demoOntology} session={baseSession} appSpec={demoAppSpec} />
      </ToastProvider>,
    );

    // Wait for object_list, pivot_table, and debounced derived variables (300ms).
    await waitFor(() => {
      expect(screen.getByTestId("workshop-list-card-SO-1001")).toBeTruthy();
      expect(screen.getByTestId("workshop-pivot-regionStatusPivot")).toBeTruthy();
      expect(screen.getByTestId("workshop-metric-metricDerivedSum").textContent).toContain("75,000");
      expect(screen.getByTestId("workshop-metric-metricDerivedFn").textContent).toContain("88.5");
    }, { timeout: 3000 });

    // Confirm derived function call forwarded Authorization, X-Onto-Scenario, and X-Onto-Branch.
    expect(capturedFunctionHeaders["Authorization"]).toBe("Bearer jwt-test-token");
    expect(capturedFunctionHeaders["X-Onto-Scenario"]).toBe("scen-42");
    expect(capturedFunctionHeaders["X-Onto-Branch"]).toBe("feat/workshop-enhancements");

    // Verify embedded aip_agent shows live bound Workshop context and injects it into agent message.
    expect(screen.getByTestId("workshop-agent-context-embeddedCopilot").textContent).toContain("SO-1001");
    fireEvent.change(screen.getByTestId("workshop-agent-input-embeddedCopilot"), { target: { value: "Summarize risk" } });
    fireEvent.click(screen.getByTestId("workshop-agent-send-embeddedCopilot"));

    await waitFor(() => {
      expect(screen.getByText(/Order SO-1001 in APAC is DELAYED/)).toBeTruthy();
    });
    const sentBody = capturedAgentMessageBody as Record<string, unknown> | null;
    expect(String(sentBody?.text || "")).toContain("[Workshop Context]");
    expect(String(sentBody?.text || "")).toContain("SO-1001");
  });

  it("translates NL2Query in zh-CN, allows chip removal before applying, and preserves strict 503 error visibility", async () => {
    await setAppLocale("zh-CN");
    const onApply = vi.fn();

    fetchMock.mockImplementationOnce(async () =>
      jsonResp({ errorCode: "LLM_PROVIDER_NOT_CONFIGURED", message: "No live provider configured" }, 503),
    );
    fetchMock.mockImplementationOnce(async () =>
      jsonResp({
        ontology: "supply_chain",
        objectType: "SupplyOrder",
        mode: "deterministic",
        where: {
          and: [
            { eq: { field: "status", value: "DELAYED" } },
            { gt: { field: "totalValueUsd", value: 10000 } },
          ],
        },
        explanation: "已解析 2 条筛选条件",
        chips: [
          { id: "c1", field: "status", fieldLabel: "状态", op: "eq", value: "DELAYED", summary: "状态 eq DELAYED" },
          { id: "c2", field: "totalValueUsd", fieldLabel: "金额", op: "gt", value: 10000, summary: "金额 gt 10000" },
        ],
      }),
    );

    render(<NL2QueryBar session={baseSession} objectType="SupplyOrder" onApply={onApply} />);

    // 1. Live mode strict 503 surfaced explicitly (never silently hidden).
    fireEvent.change(screen.getByTestId("nl2query-input"), { target: { value: "延误且金额大于10000的订单" } });
    fireEvent.click(screen.getByTestId("nl2query-translate-btn"));
    await waitFor(() => {
      expect(screen.getByTestId("nl2query-error").textContent).toContain("LLM_PROVIDER_NOT_CONFIGURED");
    });

    // 2. Switch to deterministic mode -> review chips -> remove one chip -> confirm apply!
    fireEvent.change(screen.getByTestId("nl2query-mode-select"), { target: { value: "deterministic" } });
    fireEvent.click(screen.getByTestId("nl2query-translate-btn"));
    await waitFor(() => {
      expect(screen.getByTestId("nl2query-chip-status")).toBeTruthy();
      expect(screen.getByTestId("nl2query-chip-totalValueUsd")).toBeTruthy();
    });

    fireEvent.click(screen.getByTestId("nl2query-remove-chip-totalValueUsd"));
    expect(screen.queryByTestId("nl2query-chip-totalValueUsd")).toBeNull();

    fireEvent.click(screen.getByTestId("nl2query-apply-btn"));
    expect(onApply).toHaveBeenCalledTimes(1);
    const [, remainingChips, effectiveWhere] = onApply.mock.calls[0];
    expect(remainingChips).toHaveLength(1);
    expect(effectiveWhere).toEqual({ eq: { field: "status", value: "DELAYED" } });
  });

  it("renders native bbox highlight boxes and falls back to PDF.js text-layer coordinate highlight when bbox is absent", async () => {
    await setAppLocale("en-US");
    const { rerender } = render(
      <PdfCitationViewer
        blobUrl="blob:local-test-pdf"
        filename="cfm56-manual.pdf"
        bboxes={[{ page: 2, x: 0.12, y: 0.25, w: 0.45, h: 0.08 }]}
        highlightLabel="EGT Limit"
        highlightQuote="EGT temperature exceeded 650C threshold"
      />,
    );

    await waitFor(() => {
      const box = screen.getByTestId("pdf-citation-bbox-overlay");
      expect(box.getAttribute("data-bbox-source")).toBe("native");
      expect(box.getAttribute("data-bbox-page")).toBe("2");
      expect(parseFloat(box.style.left)).toBeCloseTo(12, 1);
      expect(parseFloat(box.style.top)).toBeCloseTo(25, 1);
    });

    // Without native bboxes, PDF.js text-layer match automatically computes and overlays a highlight box on page 2.
    rerender(
      <PdfCitationViewer
        blobUrl="blob:local-test-pdf"
        filename="cfm56-manual.pdf"
        initialPage={2}
        bboxes={[]}
        highlightLabel="EGT Limit"
        highlightQuote="EGT temperature exceeded 650C"
      />,
    );

    await waitFor(() => {
      const box = screen.getByTestId("pdf-citation-bbox-overlay");
      expect(box.getAttribute("data-bbox-source")).toBe("text-layer");
      expect(box.getAttribute("data-bbox-page")).toBe("2");
    });
  });
});
