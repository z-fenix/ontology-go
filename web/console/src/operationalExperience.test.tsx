import { cleanup, fireEvent, render, screen, waitFor } from "@testing-library/react";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { ToastProvider } from "./design-system";
import i18n, { setAppLocale } from "./i18n";
import { LiveReportsView } from "./modules/LiveReportsView";
import { VertexGraphAnalyticsBar } from "./components/VertexGraphAnalyticsBar";
import { WorkshopObjectTableWidget } from "./views/WorkshopTableOps";
import { FormattedPropertyValue } from "./utils/propertyRender";
import type { CompiledOntology, ObjectView, WorkshopWidgetSpec } from "./types";

const sampleOntology: CompiledOntology = {
  apiName: "mro",
  displayName: "Aviation MRO",
  version: 3,
  objectTypes: {
    WorkOrder: {
      apiName: "WorkOrder",
      displayName: "Work Order",
      primaryKey: "workOrderId",
      titleProperty: "summary",
      propertyOrder: ["workOrderId", "summary", "status", "estimatedCost"],
      properties: {
        workOrderId: { apiName: "workOrderId", type: { base: "string" }, required: true },
        summary: { apiName: "summary", type: { base: "string" }, required: true },
        status: {
          apiName: "status",
          type: { base: "string" },
          constraints: { enum: ["OPEN", "IN_PROGRESS", "CLOSED"] },
          renderHints: {
            format: "badge",
            conditionalFormatting: [
              { op: "eq", value: "OPEN", tone: "warning", bold: true, badgeText: "Action Needed" },
              { op: "eq", value: "CLOSED", tone: "success" },
            ],
          },
        },
        estimatedCost: {
          apiName: "estimatedCost",
          type: { base: "double" },
          renderHints: {
            format: "currency",
            currencyCode: "CNY",
            precision: 2,
            thousandsSeparator: true,
            conditionalFormatting: [
              { op: "gte", value: 10000, tone: "danger", bold: true, badgeText: "Over Budget" },
            ],
          },
        },
      },
    },
    Aircraft: {
      apiName: "Aircraft",
      displayName: "Aircraft",
      primaryKey: "tailNumber",
      titleProperty: "tailNumber",
      propertyOrder: ["tailNumber", "status"],
      properties: {
        tailNumber: { apiName: "tailNumber", type: { base: "string" }, required: true },
        status: { apiName: "status", type: { base: "string" } },
      },
    },
  },
  linkTypes: {},
  actionTypes: {
    updateWorkOrderStatus: {
      apiName: "updateWorkOrderStatus",
      displayName: "Update Work Order Status",
      paramOrder: ["workOrder", "status"],
      parameters: {
        workOrder: { apiName: "workOrder", type: { kind: "objectRef", objectType: "WorkOrder" }, required: true },
        status: {
          apiName: "status",
          type: { kind: "primitive", base: "string" },
          required: true,
          constraints: { enum: ["OPEN", "IN_PROGRESS", "CLOSED"] },
        },
      },
    },
  },
};

const sampleSession = {
  actor: "alice",
  groups: "sys_admin",
  token: "test-jwt",
  ontology: "mro",
  scenarioId: "",
  branch: "main",
};

const sampleRows: ObjectView[] = [
  {
    type: "WorkOrder",
    pk: "WO-101",
    rid: "rid:wo:101",
    version: 2,
    properties: { workOrderId: "WO-101", summary: "Blade Inspection", status: "OPEN", estimatedCost: 15800 },
  },
  {
    type: "WorkOrder",
    pk: "WO-102",
    rid: "rid:wo:102",
    version: 1,
    properties: { workOrderId: "WO-102", summary: "Cabin Seal Check", status: "CLOSED", estimatedCost: 2400 },
  },
];

describe("Render Hints, Workshop Bulk/Inline Ops, Vertex Graph Analytics & Live Reports", () => {
  beforeEach(async () => {
    setAppLocale("zh-CN");
    await i18n.changeLanguage("zh-CN");
    vi.restoreAllMocks();
  });

  afterEach(() => {
    cleanup();
  });

  it("renders ontology PropertyRenderHints currency and conditional formatting badges", () => {
    const { container } = render(
      <div>
        <FormattedPropertyValue
          value={15800}
          property={sampleOntology.objectTypes.WorkOrder.properties.estimatedCost}
          ontology={sampleOntology}
          locale="zh-CN"
        />
        <FormattedPropertyValue
          value="OPEN"
          property={sampleOntology.objectTypes.WorkOrder.properties.status}
          ontology={sampleOntology}
          locale="en-US"
        />
      </div>,
    );
    expect(container.textContent).toContain("15,800.00");
    expect(container.textContent).toContain("Over Budget");
    expect(container.textContent).toContain("Action Needed");
  });

  it("executes Workshop multi-select bulk actions via applyBatch and inline cell edits via validate+apply", async () => {
    const fetchMock = vi.fn(async (input: RequestInfo | URL, init?: RequestInit) => {
      const url = String(input);
      if (url.includes("/actions/updateWorkOrderStatus/applyBatch")) {
        const body = JSON.parse(String(init?.body || "{}")) as { atomic?: boolean; requests?: unknown[] };
        expect(body.requests?.length).toBe(2);
        return new Response(
          JSON.stringify({
            atomic: body.atomic,
            results: [
              { index: 0, result: { actionRid: "act_1", status: "APPLIED" } },
              { index: 1, result: { actionRid: "act_2", status: "APPLIED" } },
            ],
          }),
          { status: 200, headers: { "Content-Type": "application/json" } },
        );
      }
      if (url.includes("/actions/updateWorkOrderStatus/validate")) {
        return new Response(JSON.stringify({ valid: true, errors: [] }), {
          status: 200,
          headers: { "Content-Type": "application/json" },
        });
      }
      if (url.includes("/actions/updateWorkOrderStatus/apply")) {
        return new Response(JSON.stringify({ actionRid: "act_inline", status: "APPLIED" }), {
          status: 200,
          headers: { "Content-Type": "application/json" },
        });
      }
      return new Response("{}", { status: 200, headers: { "Content-Type": "application/json" } });
    });
    vi.stubGlobal("fetch", fetchMock);

    const onRefresh = vi.fn();
    const widget: WorkshopWidgetSpec = {
      id: "woTbl",
      kind: "object_table",
      objectType: "WorkOrder",
      columns: ["workOrderId", "summary", "status", "estimatedCost"],
      multiSelect: true,
      bulkActions: [
        {
          id: "bulkClose",
          label: "批量关闭工单",
          actionType: "updateWorkOrderStatus",
          objectParam: "workOrder",
          atomic: true,
          paramBindings: { status: "'CLOSED'" },
        },
      ],
      inlineEdit: [
        {
          property: "status",
          actionType: "updateWorkOrderStatus",
          objectParam: "workOrder",
          valueParam: "status",
        },
      ],
    };

    render(
      <ToastProvider>
        <WorkshopObjectTableWidget
          widget={widget}
          title="维修工单"
          ontology={sampleOntology}
          session={sampleSession}
          locale="zh-CN"
          rows={sampleRows}
          loading={false}
          selectedRow={null}
          onSelectRow={vi.fn()}
          onRefresh={onRefresh}
        />
      </ToastProvider>,
    );

    // 1. Select all rows -> open bulk modal -> submit batch action.
    fireEvent.click(screen.getByTestId("workshop-select-all-woTbl"));
    expect(screen.getByTestId("workshop-bulk-bar-woTbl")).toBeTruthy();
    fireEvent.click(screen.getByTestId("workshop-bulk-btn-bulkClose"));
    fireEvent.click(screen.getByTestId("workshop-bulk-submit-btn"));
    await waitFor(() => expect(onRefresh).toHaveBeenCalledTimes(1));

    // 2. Click inline-editable cell -> select new value -> save via validate + apply.
    fireEvent.click(screen.getByTestId("workshop-inline-cell-WO-101-status"));
    fireEvent.change(screen.getByTestId("workshop-inline-input-WO-101-status"), { target: { value: "IN_PROGRESS" } });
    fireEvent.click(screen.getByTestId("workshop-inline-save-WO-101-status"));
    await waitFor(() => expect(onRefresh).toHaveBeenCalledTimes(2));
  });

  it("queries Vertex shortest path and timeline and exports watermarked PDF after HTTP 428 gate", async () => {
    setAppLocale("en-US");
    await i18n.changeLanguage("en-US");
    let pdfAttempt = 0;
    const fetchMock = vi.fn(async (input: RequestInfo | URL) => {
      const url = String(input);
      if (url.endsWith("/graph/shortestPath")) {
        return new Response(
          JSON.stringify({
            found: true,
            hops: 1,
            visitedCount: 2,
            path: [
              { objectType: "Aircraft", pk: "B-1001", title: "B-1001", properties: { tailNumber: "B-1001" } },
              { objectType: "WorkOrder", pk: "WO-101", title: "Blade Inspection", properties: { workOrderId: "WO-101" } },
            ],
            edges: [
              { fromObjectType: "Aircraft", fromPk: "B-1001", toObjectType: "WorkOrder", toPk: "WO-101", linkType: "AircraftWorkOrders", navName: "workOrders" },
            ],
            ontologyVersion: 3,
          }),
          { status: 200, headers: { "Content-Type": "application/json" } },
        );
      }
      if (url.includes("/graphViews")) {
        return new Response(JSON.stringify({ data: [] }), { status: 200, headers: { "Content-Type": "application/json" } });
      }
      if (url.endsWith("/reports") || url.includes("/reports?")) {
        return new Response(
          JSON.stringify({
            data: [
              {
                reportId: "rpt_1",
                ontology: "mro",
                title: "Weekly MRO Briefing",
                visibility: "ORG",
                sections: [{ id: "s1", kind: "kpi", title: "Open WorkOrders", objectType: "WorkOrder", op: "count" }],
                createdBy: "alice",
                createdAt: "2026-12-23T00:00:00Z",
                updatedAt: "2026-12-23T00:00:00Z",
                myRole: "OWNER",
              },
            ],
          }),
          { status: 200, headers: { "Content-Type": "application/json" } },
        );
      }
      if (url.endsWith("/reports/rpt_1/render")) {
        return new Response(
          JSON.stringify({
            reportId: "rpt_1",
            ontology: "mro",
            ontologyVersion: 3,
            title: "Weekly MRO Briefing",
            actor: "alice",
            orgId: "default",
            branch: "main",
            evaluatedAt: "2026-12-23T15:00:00Z",
            totalRows: 2,
            sensitivity: "RESTRICTED",
            redactedColumns: ["Aircraft.secretNote"],
            markingsSeen: ["CLASSIFICATION:SECRET"],
            sections: [{ id: "s1", kind: "kpi", title: "Open WorkOrders", objectType: "WorkOrder", metricValue: 5 }],
          }),
          { status: 200, headers: { "Content-Type": "application/json" } },
        );
      }
      if (url.endsWith("/reports/rpt_1/export-pdf")) {
        pdfAttempt++;
        if (pdfAttempt === 1) {
          return new Response(
            JSON.stringify({ errorCode: "EXPORT_JUSTIFICATION_REQUIRED", message: "justification required" }),
            { status: 428, headers: { "Content-Type": "application/json" } },
          );
        }
        return new Response(new Blob(["%PDF-1.4 mock"], { type: "application/pdf" }), {
          status: 200,
          headers: {
            "Content-Type": "application/pdf",
            "Content-Disposition": 'attachment; filename="Weekly_MRO_Briefing.pdf"',
            "X-Onto-Export-Id": "pdf_abc123",
            "X-Onto-Export-Watermark": "actor=alice | report=rpt_1",
            "X-Onto-Export-Row-Count": "2",
            "X-Onto-Export-Redacted-Columns": "Aircraft.secretNote",
          },
        });
      }
      return new Response("{}", { status: 200, headers: { "Content-Type": "application/json" } });
    });
    vi.stubGlobal("fetch", fetchMock);
    const origCreateObjectURL = URL.createObjectURL;
    const origRevokeObjectURL = URL.revokeObjectURL;
    Object.defineProperty(URL, "createObjectURL", {
      configurable: true,
      writable: true,
      value: vi.fn(() => "blob:mock"),
    });
    Object.defineProperty(URL, "revokeObjectURL", {
      configurable: true,
      writable: true,
      value: vi.fn(),
    });
    const clickSpy = vi.spyOn(HTMLAnchorElement.prototype, "click").mockImplementation(() => {});
    try {

    const onLoadPath = vi.fn();
    render(
      <ToastProvider>
        <VertexGraphAnalyticsBar
          ontology={sampleOntology}
          session={sampleSession}
          graphObjects={{ "Aircraft:B-1001": { type: "Aircraft", pk: "B-1001", rid: "r1", version: 1, properties: {} } }}
          graphEdges={[]}
          onLoadPathToCanvas={onLoadPath}
          onRestoreGraphView={vi.fn()}
        />
        <LiveReportsView ontology={sampleOntology} session={sampleSession} />
      </ToastProvider>,
    );

    // 1. Shortest path
    fireEvent.click(screen.getByText("Shortest Path"));
    fireEvent.change(screen.getByTestId("vertex-path-from-pk"), { target: { value: "B-1001" } });
    fireEvent.change(screen.getByTestId("vertex-path-to-pk"), { target: { value: "WO-101" } });
    fireEvent.click(screen.getByTestId("vertex-path-run-btn"));
    await waitFor(() => expect(screen.getByTestId("vertex-path-load-btn")).toBeTruthy());
    fireEvent.click(screen.getByTestId("vertex-path-load-btn"));
    expect(onLoadPath).toHaveBeenCalledTimes(1);

    // 2. Live Report -> HTTP 428 justification -> Watermarked PDF receipt
    await waitFor(() => expect(screen.getByText("Weekly MRO Briefing")).toBeTruthy());
    fireEvent.click(screen.getByText("Weekly MRO Briefing"));
    await waitFor(() => expect(screen.getByTestId("live-reports-preview")).toBeTruthy());
    fireEvent.click(screen.getByTestId("live-reports-export-pdf-btn"));
    await waitFor(() => expect(screen.getByTestId("live-reports-428-input")).toBeTruthy());
    fireEvent.change(screen.getByTestId("live-reports-428-input"), {
      target: { value: "Executive safety review weekly archive" },
    });
    fireEvent.click(screen.getByTestId("live-reports-428-confirm"));
    await waitFor(() => expect(screen.getByTestId("live-reports-pdf-receipt")).toBeTruthy());
    expect(screen.getByTestId("live-reports-pdf-receipt").textContent).toContain("pdf_abc123");
    } finally {
      clickSpy.mockRestore();
      Object.defineProperty(URL, "createObjectURL", { configurable: true, writable: true, value: origCreateObjectURL });
      Object.defineProperty(URL, "revokeObjectURL", { configurable: true, writable: true, value: origRevokeObjectURL });
    }
  });
});
