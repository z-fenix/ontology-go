import { cleanup, fireEvent, render, screen, waitFor } from "@testing-library/react";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import i18n from "./i18n";
import { ToastProvider } from "./design-system";
import { LiveReportsView } from "./modules/LiveReportsView";
import { WorkshopOperationalQueueWidget, WorkshopSpatialMapWidget } from "./views/WorkshopSpatialAndQueueWidgets";
import type { CompiledOntology, ObjectView, WorkshopWidgetSpec } from "./types";

vi.mock("./components/GeoMapCanvas", () => ({
  GeoMapCanvas: ({
    markers,
    shapes,
    onSpatialFilter,
  }: {
    markers: Array<{ id: string; color: string; label: string }>;
    shapes?: Array<{ id: string; color: string; label: string }>;
    onSpatialFilter?: (q: unknown) => void;
  }) => (
    <div data-testid="mock-geo-map-canvas">
      <span data-testid="mock-marker-count">{markers.length}</span>
      <span data-testid="mock-shape-count">{shapes?.length ?? 0}</span>
      {markers.map((m) => (
        <span key={m.id} data-testid={`marker-${m.id}`} data-color={m.color}>
          {m.label}
        </span>
      ))}
      <button
        type="button"
        data-testid="mock-lasso-btn"
        onClick={() =>
          onSpatialFilter?.({
            kind: "bbox",
            topLeft: { lat: 40, lon: 110 },
            bottomRight: { lat: 20, lon: 130 },
          })
        }
      >
        Apply BBox
      </button>
    </div>
  ),
}));

const mockOntology: CompiledOntology = {
  apiName: "supply_chain",
  displayName: "Supply Chain",
  version: 10,
  objectTypes: {
    Warehouse: {
      apiName: "Warehouse",
      displayName: "Warehouse",
      primaryKey: "warehouseId",
      titleProperty: "facilityName",
      properties: {
        warehouseId: { apiName: "warehouseId", type: { base: "string" }, required: true },
        facilityName: { apiName: "facilityName", type: { base: "string" }, required: true },
        location: { apiName: "location", type: { base: "geopoint" } },
        serviceZone: { apiName: "serviceZone", type: { base: "geoshape" } },
        status: { apiName: "status", type: { base: "string" } },
      },
      propertyOrder: ["warehouseId", "facilityName", "location", "serviceZone", "status"],
    },
    WorkOrder: {
      apiName: "WorkOrder",
      displayName: "Work Order",
      primaryKey: "workOrderId",
      titleProperty: "summary",
      properties: {
        workOrderId: { apiName: "workOrderId", type: { base: "string" }, required: true },
        summary: { apiName: "summary", type: { base: "string" }, required: true },
        priority: { apiName: "priority", type: { base: "integer" } },
        status: { apiName: "status", type: { base: "string" } },
        technicianId: { apiName: "technicianId", type: { base: "string" } },
        dueAt: { apiName: "dueAt", type: { base: "timestamp" } },
      },
      propertyOrder: ["workOrderId", "summary", "priority", "status", "technicianId", "dueAt"],
    },
  },
  linkTypes: {},
  actionTypes: {
    assignWorkOrder: {
      apiName: "assignWorkOrder",
      displayName: "Assign Work Order",
      parameters: {},
      paramOrder: [],
    },
    updateWorkOrderStatus: {
      apiName: "updateWorkOrderStatus",
      displayName: "Update Work Order Status",
      parameters: {},
      paramOrder: [],
    },
  },
  interfaceTypes: {},
  functionTypes: {},
  valueTypes: {},
  codeRules: {},
  objectViews: {},
  workshopApps: {},
  automations: {},
  agentTypes: {},
  writebackSinks: {},
};

const mockSession = {
  ontology: "supply_chain",
  actor: "alice",
  groups: "sys_admin",
  token: "test-token",
  scenarioId: "",
  orgId: "default",
};

describe("Workshop spatial_map, operational_queue & Live Report subscriptions UI", () => {
  beforeEach(async () => {
    await i18n.changeLanguage("zh-CN");
  });

  afterEach(() => {
    cleanup();
    vi.restoreAllMocks();
  });

  it("renders multi-layer spatial_map, toggles layers, and applies spatial lasso filter", () => {
    const onSpatialFilter = vi.fn();
    const widget: WorkshopWidgetSpec = {
      id: "geoMap1",
      kind: "spatial_map",
      title: "多图层空间态势",
      geofenceTargetVariable: "warehouses",
      layers: [
        { id: "zones", label: "服务围栏", inputVariable: "warehouses", geoProperty: "serviceZone", colorProperty: "status" },
        { id: "hubs", label: "枢纽点位", inputVariable: "warehouses", geoProperty: "location", colorProperty: "status" },
      ],
    };
    const whRow: ObjectView = {
      type: "Warehouse",
      pk: "WH-1",
      rid: "ri.wh.1",
      version: 1,
      properties: {
        warehouseId: "WH-1",
        facilityName: "Shanghai Hub",
        status: "CRITICAL",
        location: { lat: 31.23, lon: 121.47 },
        serviceZone: { type: "Polygon", coordinates: [[[121, 31], [122, 31], [122, 32], [121, 31]]] },
      },
    };
    render(
      <ToastProvider>
        <WorkshopSpatialMapWidget
          ontology={mockOntology}
          widget={widget}
          title="多图层空间态势"
          objectSets={{ warehouses: { objectType: "Warehouse", rows: [whRow] } }}
          onSpatialFilter={onSpatialFilter}
        />
      </ToastProvider>,
    );

    expect(screen.getByTestId("mock-marker-count").textContent).toBe("1");
    expect(screen.getByTestId("mock-shape-count").textContent).toBe("1");
    expect(screen.getByTestId("marker-hubs:WH-1").getAttribute("data-color")).toBe("#dc2626");

    // Toggle polygon layer off -> shape count drops to 0.
    fireEvent.click(screen.getByTestId("spatial-layer-toggle-zones"));
    expect(screen.getByTestId("mock-shape-count").textContent).toBe("0");

    // Trigger spatial lasso -> propagates bbox query to target objectSet variable.
    fireEvent.click(screen.getByTestId("mock-lasso-btn"));
    expect(onSpatialFilter).toHaveBeenCalledWith(
      "warehouses",
      expect.objectContaining({ kind: "bbox" }),
      "serviceZone",
    );
  });

  it("classifies SLA overdue/at-risk lanes and dispatches governed claim action on operational_queue", async () => {
    const fetchMock = vi.fn(async (_input: RequestInfo | URL, _init?: RequestInit) =>
      new Response(JSON.stringify({ rid: "ri.act.1", status: "COMPLETED" }), {
        status: 200,
        headers: { "Content-Type": "application/json" },
      }),
    );
    vi.stubGlobal("fetch", fetchMock);

    const onRefresh = vi.fn();
    const pastIso = new Date(Date.now() - 2 * 3600 * 1000).toISOString();
    const soonIso = new Date(Date.now() + 30 * 60 * 1000).toISOString();
    const widget: WorkshopWidgetSpec = {
      id: "triage1",
      kind: "operational_queue",
      title: "工单分诊队列",
      inputVariable: "woSet",
      queue: {
        priorityProperty: "priority",
        slaDueProperty: "dueAt",
        assigneeProperty: "technicianId",
        statusProperty: "status",
        atRiskMinutes: 120,
        completedValues: ["DONE"],
        claimAction: { actionType: "assignWorkOrder", objectParam: "workOrder", assigneeParam: "technician" },
        resolveAction: { actionType: "updateWorkOrderStatus", objectParam: "workOrder", paramBindings: { status: "DONE" } },
      },
    };
    const rows: ObjectView[] = [
      {
        type: "WorkOrder",
        pk: "WO-1",
        rid: "ri.wo.1",
        version: 1,
        properties: { workOrderId: "WO-1", summary: "Engine vibration", priority: 5, status: "OPEN", technicianId: "", dueAt: pastIso },
      },
      {
        type: "WorkOrder",
        pk: "WO-2",
        rid: "ri.wo.2",
        version: 1,
        properties: { workOrderId: "WO-2", summary: "Brake check", priority: 3, status: "IN_PROGRESS", technicianId: "alice", dueAt: soonIso },
      },
    ];

    render(
      <ToastProvider>
        <WorkshopOperationalQueueWidget
          ontology={mockOntology}
          session={mockSession}
          widget={widget}
          title="工单分诊队列"
          objectType={mockOntology.objectTypes.WorkOrder}
          rows={rows}
          onRefresh={onRefresh}
        />
      </ToastProvider>,
    );

    expect(screen.getByTestId("queue-overdue-count-triage1")).toBeTruthy();
    fireEvent.click(screen.getByTestId("queue-lane-overdue"));
    expect(screen.getByTestId("queue-item-WO-1")).toBeTruthy();
    expect(screen.queryByTestId("queue-item-WO-2")).toBeNull();

    // Claim WO-1 via governed action-service POST.
    fireEvent.click(screen.getByTestId("queue-claim-btn-WO-1"));
    await waitFor(() => expect(onRefresh).toHaveBeenCalledTimes(1));
    const applyCall = fetchMock.mock.calls.find(([u]) => String(u).includes("/actions/assignWorkOrder/apply"));
    expect(applyCall).toBeTruthy();
  });

  it("creates scheduled Live Report subscription, triggers Run Now, and shows personal watermarked snapshot in en-US", async () => {
    await i18n.changeLanguage("en-US");
    let createdSubs: Array<Record<string, unknown>> = [];
    let createdSnaps: Array<Record<string, unknown>> = [];

    const fetchMock = vi.fn(async (input: RequestInfo | URL, init?: RequestInit) => {
      const url = String(input);
      const method = init?.method || "GET";
      if (url.includes("/graphViews")) {
        return new Response(JSON.stringify({ data: [] }), { status: 200, headers: { "Content-Type": "application/json" } });
      }
      if (url.endsWith("/reports") && method === "GET") {
        return new Response(
          JSON.stringify({
            data: [
              {
                reportId: "rpt_1",
                ontology: "supply_chain",
                title: "Executive Supply Risk",
                visibility: "ORG",
                sections: [],
                createdBy: "alice",
                createdAt: new Date().toISOString(),
                updatedAt: new Date().toISOString(),
                myRole: "OWNER",
              },
            ],
          }),
          { status: 200, headers: { "Content-Type": "application/json" } },
        );
      }
      if (url.includes("/reports/rpt_1/render")) {
        return new Response(
          JSON.stringify({
            reportId: "rpt_1",
            ontology: "supply_chain",
            ontologyVersion: 10,
            title: "Executive Supply Risk",
            actor: "alice",
            orgId: "default",
            branch: "main",
            evaluatedAt: new Date().toISOString(),
            totalRows: 4,
            sensitivity: "INTERNAL",
            redactedColumns: [],
            markingsSeen: [],
            sections: [],
          }),
          { status: 200, headers: { "Content-Type": "application/json" } },
        );
      }
      if (url.includes("/reports/rpt_1/subscriptions") && method === "GET") {
        return new Response(JSON.stringify({ data: createdSubs }), { status: 200, headers: { "Content-Type": "application/json" } });
      }
      if (url.includes("/reports/rpt_1/subscriptions") && method === "POST" && !url.endsWith("/run")) {
        const sub = {
          subscriptionId: "rsub_1",
          reportId: "rpt_1",
          ontology: "supply_chain",
          name: "Monday Exec Brief",
          cronExpr: "0 8 * * 1",
          timezone: "Asia/Shanghai",
          recipientUsers: ["alice"],
          recipientGroups: [],
          channelIds: [],
          attachPdfOnDirectEmail: false,
          snapshotTtlHours: 168,
          enabled: true,
          nextRunAt: new Date(Date.now() + 3600000).toISOString(),
          createdBy: "alice",
          createdAt: new Date().toISOString(),
          updatedAt: new Date().toISOString(),
        };
        createdSubs = [sub];
        return new Response(JSON.stringify(sub), { status: 201, headers: { "Content-Type": "application/json" } });
      }
      if (url.includes("/subscriptions/rsub_1/run") && method === "POST") {
        createdSnaps = [
          {
            snapshotId: "rsnp_alice",
            subscriptionId: "rsub_1",
            reportId: "rpt_1",
            ontology: "supply_chain",
            recipientId: "alice",
            filename: "Executive_Supply_Risk_alice.pdf",
            watermarkText: "recipient=alice | org=default | report=rpt_1 | snap=rsnp_alice",
            sha256: "deadbeef1234",
            sizeBytes: 4096,
            renderedAt: new Date().toISOString(),
            expiresAt: new Date(Date.now() + 86400000).toISOString(),
          },
        ];
        return new Response(
          JSON.stringify({
            subscriptionId: "rsub_1",
            reportId: "rpt_1",
            ontology: "supply_chain",
            tickMinute: new Date().toISOString(),
            recipientsResolved: 1,
            snapshotsCreated: 1,
            groupNoticesQueued: 0,
            snapshots: createdSnaps,
          }),
          { status: 200, headers: { "Content-Type": "application/json" } },
        );
      }
      if (url.includes("/reports/rpt_1/snapshots") && method === "GET") {
        return new Response(JSON.stringify({ data: createdSnaps }), { status: 200, headers: { "Content-Type": "application/json" } });
      }
      return new Response(JSON.stringify({}), { status: 200, headers: { "Content-Type": "application/json" } });
    });
    vi.stubGlobal("fetch", fetchMock);

    render(
      <ToastProvider>
        <LiveReportsView ontology={mockOntology} session={mockSession} />
      </ToastProvider>,
    );

    const reportBtn = await screen.findByText("Executive Supply Risk");
    fireEvent.click(reportBtn);

    const subBtn = await screen.findByTestId("live-reports-subscriptions-btn");
    fireEvent.click(subBtn);
    await screen.findByTestId("live-report-subscriptions-modal");

    fireEvent.change(screen.getByTestId("report-sub-name-input"), { target: { value: "Monday Exec Brief" } });
    fireEvent.click(screen.getByTestId("report-sub-create-btn"));

    const runBtn = await screen.findByTestId("report-sub-run-btn-rsub_1");
    fireEvent.click(runBtn);

    await screen.findByTestId("report-snap-row-rsnp_alice");
    expect(screen.getByText(/recipient=alice/)).toBeTruthy();
  });
});
