import { cleanup, fireEvent, render, screen, waitFor } from "@testing-library/react";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import "./i18n";
import i18n from "./i18n";
import type { SessionConfig } from "./api";
import * as api from "./api";
import { ToastProvider } from "./design-system";
import { ObjectExplorerView } from "./modules/ObjectExplorerView";
import type { CompiledOntology } from "./types";
import { resolveObjectViewForObject, WorkshopAppRenderer } from "./views/ViewEngine";

const SESSION: SessionConfig = {
  ontology: "mro",
  actor: "alice",
  groups: "eng",
  token: "",
  branch: "main",
  scenarioId: "",
};

const ONTOLOGY: CompiledOntology = {
  apiName: "mro",
  displayName: "Aviation MRO",
  version: 1,
  interfaceTypes: {
    StatusTracked: {
      apiName: "StatusTracked",
      displayName: "状态追踪接口",
      i18n: {
        "zh-CN": { displayName: "状态追踪接口" },
        "en-US": { displayName: "Status Tracked" },
      },
      properties: {
        status: {
          apiName: "status",
          displayName: "状态",
          i18n: { "zh-CN": { displayName: "状态" }, "en-US": { displayName: "Status" } },
          type: { base: "string" },
        },
      },
      propertyOrder: ["status"],
      links: [{ apiName: "homeBase", target: "Facility", cardinality: "ONE" }],
    },
  },
  objectTypes: {
    Aircraft: {
      apiName: "Aircraft",
      displayName: "飞机",
      i18n: { "zh-CN": { displayName: "飞机" }, "en-US": { displayName: "Aircraft" } },
      primaryKey: "tailNumber",
      titleProperty: "tailNumber",
      implements: ["StatusTracked"],
      properties: {
        tailNumber: { apiName: "tailNumber", displayName: "机号", type: { base: "string" } },
        status: { apiName: "status", displayName: "状态", type: { base: "string" } },
      },
      propertyOrder: ["tailNumber", "status"],
    },
    WorkOrder: {
      apiName: "WorkOrder",
      displayName: "维修工单",
      i18n: { "zh-CN": { displayName: "维修工单" }, "en-US": { displayName: "Work Order" } },
      primaryKey: "workOrderId",
      titleProperty: "workOrderId",
      implements: ["StatusTracked"],
      properties: {
        workOrderId: { apiName: "workOrderId", displayName: "工单号", type: { base: "string" } },
        status: { apiName: "status", displayName: "状态", type: { base: "string" } },
      },
      propertyOrder: ["workOrderId", "status"],
    },
  },
  linkTypes: {},
  actionTypes: {},
  objectViews: {
    aircraft360: {
      apiName: "aircraft360",
      displayName: "Aircraft 360",
      objectType: "Aircraft",
      isDefault: true,
      propertyGroups: [{ title: "Core", properties: ["tailNumber", "status"] }],
    },
    statusTracked360: {
      apiName: "statusTracked360",
      displayName: "Status Tracked 360",
      interfaceType: "StatusTracked",
      isDefault: true,
      propertyGroups: [{ title: "Status", properties: ["status"] }],
    },
  },
  workshopApps: {
    polyApp: {
      apiName: "polyApp",
      displayName: "Polymorphic Ops",
      variables: [
        { name: "trackedSet", kind: "objectSet", interfaceType: "StatusTracked" },
        { name: "selectedTracked", kind: "selectedObject", interfaceType: "StatusTracked" },
      ],
      widgets: [
        {
          id: "flt",
          kind: "filter_bar",
          title: "Filter",
          inputVariable: "trackedSet",
          outputVariable: "trackedSet",
          filterFields: ["status"],
        },
        {
          id: "tbl",
          kind: "object_table",
          title: "Tracked Entities",
          inputVariable: "trackedSet",
          outputVariable: "selectedTracked",
          columns: ["status"],
        },
        {
          id: "insp",
          kind: "object_view",
          title: "Inspector",
          inputVariable: "selectedTracked",
        },
      ],
    },
  },
};

describe("Polymorphic Interfaces UI & 360° Fallback Inheritance", () => {
  beforeEach(async () => {
    await i18n.changeLanguage("en-US");
    vi.restoreAllMocks();
  });

  afterEach(() => {
    cleanup();
  });

  it("prioritizes concrete ObjectView and falls back to implemented interface ObjectView", () => {
    expect(resolveObjectViewForObject(ONTOLOGY, "Aircraft")?.apiName).toBe("aircraft360");
    // WorkOrder has no dedicated ObjectView -> inherits statusTracked360 from StatusTracked!
    expect(resolveObjectViewForObject(ONTOLOGY, "WorkOrder")?.apiName).toBe("statusTracked360");
    // Explicit preference wins
    expect(resolveObjectViewForObject(ONTOLOGY, "Aircraft", "statusTracked360")?.apiName).toBe("statusTracked360");
  });

  it("renders polymorphic Workshop table with __objectType badges and sends narrowTo AST", async () => {
    const searchOSSpy = vi.spyOn(api, "searchObjectSet").mockResolvedValue({
      data: [
        { type: "Aircraft", pk: "B-6088", rid: "ri.o.ac.1", version: 1, properties: { tailNumber: "B-6088", status: "ACTIVE" } },
        { type: "WorkOrder", pk: "WO-100", rid: "ri.o.wo.1", version: 1, properties: { workOrderId: "WO-100", status: "OPEN" } },
      ],
      ontologyVersion: 1,
    });
    vi.spyOn(api, "aggregateObjectSet").mockResolvedValue({
      groups: [{ group: {}, metrics: { value: 2 } }],
      truncated: false,
      ontologyVersion: 1,
    });

    render(
      <ToastProvider>
        <WorkshopAppRenderer ontology={ONTOLOGY} session={SESSION} appSpec={ONTOLOGY.workshopApps!.polyApp} />
      </ToastProvider>,
    );

    await waitFor(() => {
      expect(screen.getByTestId("workshop-row-type-Aircraft-B-6088")).toBeTruthy();
      expect(screen.getByTestId("workshop-row-type-WorkOrder-WO-100")).toBeTruthy();
    });

    // Click the WorkOrder row -> Inspector falls back to inherited statusTracked360 interface view!
    fireEvent.click(screen.getByTestId("workshop-row-WO-100"));
    await waitFor(() => {
      expect(screen.getByTestId("object-view-inherited-interface-badge")).toBeTruthy();
    });

    // Narrow to Aircraft via the filter_bar narrowTo selector
    const narrowSelect = screen.getByTestId("filter-narrow-flt") as HTMLSelectElement;
    fireEvent.change(narrowSelect, { target: { value: "Aircraft" } });
    await waitFor(() => {
      const lastCall = searchOSSpy.mock.calls.at(-1);
      expect(lastCall?.[1]).toMatchObject({
        objectSet: {
          narrowTo: {
            from: { base: { interfaceType: "StatusTracked" } },
            objectType: "Aircraft",
          },
        },
      });
    });
  });

  it("supports Interfaces mode with searchAround and narrowTo in ObjectExplorerView", async () => {
    vi.spyOn(api, "searchObjects").mockResolvedValue({ data: [], ontologyVersion: 1 });
    const searchOSSpy = vi.spyOn(api, "searchObjectSet").mockResolvedValue({
      data: [
        { type: "WorkOrder", pk: "WO-100", rid: "ri.o.wo.1", version: 1, properties: { workOrderId: "WO-100", status: "OPEN" } },
      ],
      ontologyVersion: 1,
    });

    render(
      <ToastProvider>
        <ObjectExplorerView ontology={ONTOLOGY} session={SESSION} />
      </ToastProvider>,
    );

    // Switch to Interfaces mode
    fireEvent.click(screen.getByText("Interfaces"));
    await waitFor(() => {
      expect(screen.getByTestId("explorer-interface-panel")).toBeTruthy();
      expect(screen.getByTestId("explorer-iface-row-WorkOrder-WO-100")).toBeTruthy();
    });

    // Select searchAround link
    fireEvent.change(screen.getByTestId("explorer-iface-search-around"), { target: { value: "homeBase" } });
    await waitFor(() => {
      const lastCall = searchOSSpy.mock.calls.at(-1);
      expect(lastCall?.[1]).toMatchObject({
        objectSet: {
          searchAround: {
            from: { base: { interfaceType: "StatusTracked" } },
            link: "homeBase",
          },
        },
      });
    });
  });
});
