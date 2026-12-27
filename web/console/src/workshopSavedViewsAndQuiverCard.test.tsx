import { cleanup, fireEvent, render, screen, waitFor } from "@testing-library/react";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import type { SessionConfig } from "./api";
import { ToastProvider } from "./design-system";
import "./i18n";
import { setAppLocale } from "./i18n";
import type { CompiledOntology, WorkshopAppSpec, WorkshopSavedView } from "./types";
import { WorkshopAppRenderer } from "./views/ViewEngine";

const SESSION: SessionConfig = {
  ontology: "mro",
  actor: "alice",
  groups: "ops-lead",
  token: "test-token",
  scenarioId: "",
  branch: "main",
};

const ONTOLOGY: CompiledOntology = {
  apiName: "mro",
  displayName: "MRO Operations",
  version: 5,
  objectTypes: {
    WorkOrder: {
      apiName: "WorkOrder",
      displayName: "Work Order",
      primaryKey: "wo_id",
      titleProperty: "title",
      propertyOrder: ["wo_id", "title", "status", "priority", "cost"],
      properties: {
        wo_id: { apiName: "wo_id", type: { kind: "primitive", base: "string" } },
        title: { apiName: "title", type: { kind: "primitive", base: "string" } },
        status: {
          apiName: "status",
          type: { kind: "primitive", base: "string" },
          constraints: { enum: ["OPEN", "CLOSED"] },
        },
        priority: {
          apiName: "priority",
          type: { kind: "primitive", base: "string" },
          constraints: { enum: ["HIGH", "LOW"] },
        },
        cost: { apiName: "cost", type: { kind: "primitive", base: "double" } },
      },
    },
  },
  interfaceTypes: {},
  linkTypes: {},
  actionTypes: {},
  functionTypes: {},
  valueTypes: {},
  objectViews: {},
  workshopApps: {},
} as unknown as CompiledOntology;

const APP_SPEC: WorkshopAppSpec = {
  apiName: "mro_dispatch",
  displayName: "MRO Dispatch",
  variables: [
    { name: "workOrders", kind: "objectSet", objectType: "WorkOrder" },
    { name: "selectedPriority", kind: "scalar", defaultValue: "" },
  ],
  pages: [
    {
      id: "overview",
      title: "Overview",
      widgets: [
        {
          id: "filters",
          kind: "filter_bar",
          title: "Filters",
          outputVariable: "workOrders",
          filterFields: ["status", "priority"],
        },
        {
          id: "quiver_priority_chart",
          kind: "quiver_card",
          title: "Work Orders by Priority",
          colSpan: 6,
          inputVariable: "workOrders",
          quiverCard: {
            cardKind: "aggregate_chart",
            objectType: "WorkOrder",
            chartType: "bar",
            groupBy: "priority",
            metricOp: "count",
            parameterBindings: {
              status: "workOrders",
            },
          },
          events: {
            onChartClick: [
              {
                kind: "setVariable",
                targetVariable: "selectedPriority",
                value: "{{clicked.key}}",
              },
            ],
          },
        },
        {
          id: "selected_priority_kpi",
          kind: "metric_card",
          title: "Selected Priority",
          colSpan: 6,
          inputVariable: "selectedPriority",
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

describe("Workshop Zero-Cache Saved Views & Parameterized quiver_card Embed", () => {
  beforeEach(() => {
    setAppLocale("en-US");
  });

  afterEach(() => {
    cleanup();
    vi.restoreAllMocks();
  });

  it("saves strictly declarative state (zero cached rows/PKs) and applies deep-linked saved view", async () => {
    const createdPayloads: Array<Record<string, unknown>> = [];
    const existingView: WorkshopSavedView = {
      viewId: "wsview_existing_1",
      ontology: "mro",
      appName: "mro_dispatch",
      pageId: "overview",
      name: "Open Priority View",
      visibility: "ORG",
      ownerId: "alice",
      isDefault: false,
      ontologyVersion: 5,
      currentOntologyVersion: 5,
      state: {
        filters: { workOrders: { status: "OPEN" } },
        scalarVariables: { selectedPriority: "HIGH" },
      },
      myRole: "OWNER",
      createdAt: "2026-12-25T00:00:00Z",
      updatedAt: "2026-12-25T00:00:00Z",
    };

    const fetchSpy = vi.spyOn(globalThis, "fetch").mockImplementation(async (input, init) => {
      const url = typeof input === "string" ? input : input instanceof URL ? input.toString() : input.url;
      const method = (init?.method ?? "GET").toUpperCase();

      if (url.includes("/workshopSavedViews") && method === "GET") {
        return jsonResp({ data: [existingView] });
      }
      if (url.includes("/workshopSavedViews") && method === "POST") {
        const parsed = JSON.parse(String(init?.body ?? "{}")) as Record<string, unknown>;
        createdPayloads.push(parsed);
        return jsonResp(
          {
            ...existingView,
            viewId: "wsview_created_2",
            name: String(parsed.name ?? "Saved"),
            visibility: String(parsed.visibility ?? "PRIVATE"),
            state: parsed.state ?? {},
          },
          201,
        );
      }
      if (url.includes("/objects/WorkOrder/search")) {
        return jsonResp({
          data: [
            {
              type: "WorkOrder",
              pk: "WO-100",
              rid: "ri.onto.object.mro.WorkOrder.WO-100",
              version: 1,
              properties: { wo_id: "WO-100", title: "Blade check", status: "OPEN", priority: "HIGH", cost: 420 },
            },
          ],
          ontologyVersion: 5,
        });
      }
      if (url.includes("/objects/WorkOrder/aggregate")) {
        return jsonResp({
          groups: [
            { group: { priority: "HIGH" }, metrics: { value: 4 } },
            { group: { priority: "LOW" }, metrics: { value: 2 } },
          ],
          truncated: false,
          ontologyVersion: 5,
        });
      }
      return jsonResp({});
    });

    render(
      <ToastProvider>
        <WorkshopAppRenderer
          ontology={ONTOLOGY}
          session={SESSION}
          appSpec={APP_SPEC}
          initialPageId="overview"
          initialSavedViewId="wsview_existing_1"
        />
      </ToastProvider>,
    );

    // Wait for deep-linked saved view to apply filter & scalar variable
    await waitFor(() => {
      const statusSel = screen.getByTestId("filter-filters-status") as HTMLSelectElement;
      expect(statusSel.value).toBe("OPEN");
    });
    expect(screen.getByTestId("workshop-metric-selected_priority_kpi").textContent).toContain("HIGH");

    // Save a new view and verify zero row/PK caching in serialized POST payload
    fireEvent.click(screen.getByTestId("saved-view-open-save-btn"));
    fireEvent.change(screen.getByTestId("saved-view-name-input"), { target: { value: "Escalated Queue" } });
    fireEvent.click(screen.getByTestId("saved-view-save-submit-btn"));

    await waitFor(() => {
      expect(createdPayloads.length).toBe(1);
    });
    const rawJson = JSON.stringify(createdPayloads[0]);
    expect(rawJson).not.toContain('"rows"');
    expect(rawJson).not.toContain('"pks"');
    expect(rawJson).not.toContain('"items"');
    expect(rawJson).not.toContain('"objects"');
    expect(rawJson).not.toContain("WO-100");
    expect((createdPayloads[0].state as Record<string, unknown>).filters).toEqual({ workOrders: { status: "OPEN" } });
    expect(fetchSpy).toHaveBeenCalled();
  });

  it("shows non-blocking stale-property banner across schema evolution and clears it on one-click refresh", async () => {
    const staleView: WorkshopSavedView = {
      viewId: "wsview_stale_1",
      ontology: "mro",
      appName: "mro_dispatch",
      pageId: "overview",
      name: "Legacy Schema View",
      visibility: "PRIVATE",
      ownerId: "alice",
      isDefault: true,
      ontologyVersion: 3,
      currentOntologyVersion: 5,
      state: { filters: { workOrders: { status: "OPEN" } } },
      staleProperties: ["workOrders.legacy_code"],
      schemaOutdated: true,
      myRole: "OWNER",
      createdAt: "2026-12-25T00:00:00Z",
      updatedAt: "2026-12-25T00:00:00Z",
    };
    let putCount = 0;

    vi.spyOn(globalThis, "fetch").mockImplementation(async (input, init) => {
      const url = typeof input === "string" ? input : input instanceof URL ? input.toString() : input.url;
      const method = (init?.method ?? "GET").toUpperCase();
      if (url.includes("/workshopSavedViews") && method === "GET") {
        return jsonResp({ data: [staleView] });
      }
      if (url.includes("/workshopSavedViews/wsview_stale_1") && method === "PUT") {
        putCount += 1;
        return jsonResp({
          ...staleView,
          ontologyVersion: 5,
          staleProperties: [],
          schemaOutdated: false,
        });
      }
      if (url.includes("/objects/WorkOrder/search")) {
        return jsonResp({ data: [], ontologyVersion: 5 });
      }
      if (url.includes("/objects/WorkOrder/aggregate")) {
        return jsonResp({ groups: [], truncated: false, ontologyVersion: 5 });
      }
      return jsonResp({});
    });

    render(
      <ToastProvider>
        <WorkshopAppRenderer ontology={ONTOLOGY} session={SESSION} appSpec={APP_SPEC} initialPageId="overview" />
      </ToastProvider>,
    );

    await waitFor(() => {
      expect(screen.getByTestId("saved-view-stale-banner")).toBeTruthy();
    });
    expect(screen.getByTestId("saved-view-stale-banner").textContent).toContain("workOrders.legacy_code");

    fireEvent.click(screen.getByTestId("saved-view-refresh-schema-btn"));
    await waitFor(() => {
      expect(putCount).toBe(1);
      expect(screen.queryByTestId("saved-view-stale-banner")).toBeNull();
    });
  });

  it("renders parameterized quiver_card widget and writes back variable on chart bucket click", async () => {
    const aggregateBodies: Array<Record<string, unknown>> = [];

    vi.spyOn(globalThis, "fetch").mockImplementation(async (input, init) => {
      const url = typeof input === "string" ? input : input instanceof URL ? input.toString() : input.url;
      const method = (init?.method ?? "GET").toUpperCase();
      if (url.includes("/workshopSavedViews") && method === "GET") {
        return jsonResp({ data: [] });
      }
      if (url.includes("/objects/WorkOrder/search")) {
        return jsonResp({ data: [], ontologyVersion: 5 });
      }
      if (url.includes("/objects/WorkOrder/aggregate")) {
        aggregateBodies.push(JSON.parse(String(init?.body ?? "{}")) as Record<string, unknown>);
        return jsonResp({
          groups: [
            { group: { priority: "HIGH" }, metrics: { value: 7 } },
            { group: { priority: "LOW" }, metrics: { value: 3 } },
          ],
          truncated: false,
          ontologyVersion: 5,
        });
      }
      return jsonResp({});
    });

    render(
      <ToastProvider>
        <WorkshopAppRenderer ontology={ONTOLOGY} session={SESSION} appSpec={APP_SPEC} initialPageId="overview" />
      </ToastProvider>,
    );

    await waitFor(() => {
      expect(screen.getByTestId("workshop-quiver-card")).toBeTruthy();
      expect(screen.getByTestId("quiver-card-bucket-HIGH")).toBeTruthy();
    });

    // Click HIGH bucket and confirm onChartClick setVariable wrote back to selectedPriority KPI card
    fireEvent.click(screen.getByTestId("quiver-card-bucket-HIGH"));
    await waitFor(() => {
      expect(screen.getByTestId("workshop-metric-selected_priority_kpi").textContent).toContain("HIGH");
    });

    // Updating objectSet filter triggers re-aggregation carrying where clause
    fireEvent.change(screen.getByTestId("filter-filters-status"), { target: { value: "OPEN" } });
    await waitFor(() => {
      const withWhere = aggregateBodies.some((b) => JSON.stringify(b.where ?? {}).includes('"OPEN"'));
      expect(withWhere).toBe(true);
    });
  });
});
