import { cleanup, fireEvent, render, screen, waitFor } from "@testing-library/react";
import { afterEach, beforeEach, describe, expect, it, vi, type MockInstance } from "vitest";
import * as api from "./api";
import { ToastProvider } from "./design-system";
import "./i18n";
import { setAppLocale } from "./i18n";
import { WorkshopAppsView } from "./modules/WorkshopAppsView";
import type { CompiledOntology, ObjectView, WorkshopAppSpec, WorkshopWidgetSpec } from "./types";
import { WorkshopAppRenderer } from "./views/ViewEngine";

vi.mock("./components/GeoMapCanvas", () => ({
  GeoMapCanvas: ({
    markers,
    onSelectMarker,
  }: {
    markers: Array<{ id: string; objectType: string; label: string }>;
    onSelectMarker?: (m: { id: string }) => void;
  }) => (
    <div data-testid="geo-map">
      {markers.map((m) => (
        <button key={m.id} type="button" data-testid={`marker-${m.id}`} onClick={() => onSelectMarker?.(m)}>
          {m.label}
        </button>
      ))}
    </div>
  ),
}));

const session: api.SessionConfig = {
  actor: "alice",
  groups: "supply_chain",
  token: "",
  ontology: "supply_chain",
  scenarioId: "",
  branch: "main",
};

const str = (apiName: string) => ({ apiName, displayName: apiName, type: { base: "string" as const } });
const facilityProps = {
  facilityName: str("facilityName"),
  status: str("status"),
  location: { apiName: "location", displayName: "location", type: { base: "geopoint" as const } },
  openedAt: { apiName: "openedAt", displayName: "openedAt", type: { base: "date" as const } },
};

function facilityType(apiName: string, displayName: string) {
  return {
    apiName,
    displayName,
    primaryKey: "facilityId",
    titleProperty: "facilityName",
    implements: ["SupplyFacility"],
    properties: { facilityId: str("facilityId"), ...facilityProps },
    propertyOrder: ["facilityId", "facilityName", "status", "location", "openedAt"],
  };
}

// A factory and a warehouse that share primary key 100: the pair that a bare key cannot tell apart.
const factory: ObjectView = {
  type: "Factory",
  pk: "100",
  rid: "ri.obj.Factory.100",
  version: 1,
  properties: { facilityId: "100", facilityName: "Shenzhen Plant", status: "ACTIVE", location: { lat: 22, lon: 114 }, openedAt: "2024-03-01" },
};
const warehouse: ObjectView = {
  type: "Warehouse",
  pk: "100",
  rid: "ri.obj.Warehouse.100",
  version: 1,
  properties: { facilityId: "100", facilityName: "Singapore Hub", status: "ACTIVE", location: { lat: 1, lon: 103 }, openedAt: "2024-04-01" },
};
const order: ObjectView = {
  type: "SupplyOrder",
  pk: "SO-1",
  rid: "ri.obj.SupplyOrder.SO-1",
  version: 1,
  properties: { orderId: "SO-1" },
};

function ontologyWith(...apps: WorkshopAppSpec[]): CompiledOntology {
  return {
    apiName: "supply_chain",
    displayName: "Supply Chain",
    version: 1,
    interfaceTypes: {
      SupplyFacility: {
        apiName: "SupplyFacility",
        displayName: "Facility",
        properties: facilityProps,
        propertyOrder: ["facilityName", "status", "location", "openedAt"],
      },
    },
    objectTypes: {
      Factory: facilityType("Factory", "Factory"),
      Warehouse: facilityType("Warehouse", "Warehouse"),
      SupplyOrder: {
        apiName: "SupplyOrder",
        displayName: "Supply Order",
        primaryKey: "orderId",
        properties: { orderId: str("orderId") },
        propertyOrder: ["orderId"],
      },
    },
    linkTypes: {},
    actionTypes: {
      rebalanceStock: {
        apiName: "rebalanceStock",
        displayName: "Rebalance Stock",
        paramOrder: ["warehouse", "status"],
        parameters: {
          warehouse: { apiName: "warehouse", displayName: "Target Warehouse", type: { kind: "objectRef", objectType: "Warehouse" }, required: true },
          status: { apiName: "status", displayName: "Status", type: { kind: "primitive", base: "string" }, required: false },
        },
      },
      inspectFacility: {
        apiName: "inspectFacility",
        displayName: "Inspect Facility",
        paramOrder: ["facility", "status"],
        parameters: {
          facility: { apiName: "facility", displayName: "Facility", type: { kind: "objectRef", interface: "SupplyFacility" }, required: true },
          status: { apiName: "status", displayName: "Status", type: { kind: "primitive", base: "string" }, required: false },
        },
      },
    },
    workshopApps: Object.fromEntries(apps.map((a) => [a.apiName, a])),
  } as unknown as CompiledOntology;
}

function facilityApp(...widgets: WorkshopWidgetSpec[]): WorkshopAppSpec {
  return {
    apiName: "facilityDesk",
    displayName: "Facility Desk",
    variables: [
      { name: "facilities", kind: "objectSet", interfaceType: "SupplyFacility" },
      { name: "selected", kind: "selectedObject", interfaceType: "SupplyFacility" },
      { name: "copied", kind: "selectedObject", objectType: "Warehouse" },
    ],
    widgets,
  };
}

const facilityTable: WorkshopWidgetSpec = {
  id: "tbl",
  kind: "object_table",
  title: "Facilities",
  inputVariable: "facilities",
  outputVariable: "selected",
  columns: ["facilityName"],
};

const APPLIED = { status: "APPLIED", actionRid: "ri.action.1" } as unknown as Awaited<ReturnType<typeof api.applyAction>>;
const typedRef = (obj: ObjectView) => expect.objectContaining({ type: obj.type, pk: obj.pk });
const REJECTED = /only accepts Warehouse.*Factory 100/;

let applySpy: MockInstance<typeof api.applyAction>;
let batchSpy: MockInstance<typeof api.applyActionBatch>;

function renderApp(app: WorkshopAppSpec, ontology = ontologyWith(app)) {
  return render(
    <ToastProvider>
      <WorkshopAppRenderer ontology={ontology} session={session} appSpec={app} />
    </ToastProvider>,
  );
}

/** Waits until the action either ran or was refused, then requires the refusal. */
async function expectRefused(spy: { mock: { calls: unknown[][] } } = applySpy, refusals = 1) {
  await waitFor(() => expect(spy.mock.calls.length > 0 || screen.queryAllByText(REJECTED).length >= refusals).toBe(true));
  expect(spy.mock.calls.map((call) => call.slice(1, 3))).toEqual([]);
  expect(screen.getAllByText(REJECTED).length).toBe(refusals);
}

async function clickRow(obj: ObjectView) {
  const cell = await screen.findByTestId(`workshop-row-type-${obj.type}-${obj.pk}`);
  fireEvent.click(cell.closest("tr")!);
}

beforeEach(() => {
  setAppLocale("en-US");
  vi.restoreAllMocks();
  window.history.replaceState(null, "", "/?ontology=supply_chain");
  vi.spyOn(api, "searchObjectSet").mockResolvedValue({ data: [factory, warehouse], ontologyVersion: 1 });
  vi.spyOn(api, "searchObjects").mockImplementation(async (_cfg, ot) => ({
    data: ot === "SupplyOrder" ? [order] : ot === "Warehouse" ? [warehouse] : [],
    ontologyVersion: 1,
  }));
  vi.spyOn(api, "getObject").mockImplementation(async (_cfg, ot) =>
    ot === "Factory" ? factory : ot === "Warehouse" ? warehouse : order,
  );
  applySpy = vi.spyOn(api, "applyAction").mockResolvedValue(APPLIED);
  batchSpy = vi.spyOn(api, "applyActionBatch").mockResolvedValue({ results: [] } as unknown as Awaited<ReturnType<typeof api.applyActionBatch>>);
  vi.spyOn(api, "validateAction").mockResolvedValue({ status: "VALID", validation: { result: "VALID" } } as unknown as Awaited<ReturnType<typeof api.validateAction>>);
});

afterEach(() => {
  cleanup();
});

describe("an action with a concrete object parameter", () => {
  it("does not run from a button on an object of another type with the same key", async () => {
    renderApp(
      facilityApp(facilityTable, {
        id: "ops",
        kind: "button_group",
        buttons: [{ id: "rebalance", label: "Rebalance", events: [{ kind: "runAction", actionType: "rebalanceStock", paramBindings: { warehouse: "{{vars.selected}}" } }] }],
      }),
    );
    await clickRow(factory);
    fireEvent.click(screen.getByTestId("workshop-btn-rebalance"));
    await expectRefused();

    await clickRow(warehouse);
    fireEvent.click(screen.getByTestId("workshop-btn-rebalance"));
    await waitFor(() => expect(applySpy).toHaveBeenCalledTimes(1));
    expect(applySpy.mock.calls[0][2]).toEqual({ warehouse: "100" });
  });

  it.each(["{{row.pk}}", "{{row}}", "row", "row.pk"])("does not run from a row click bound with %s", async (binding) => {
    renderApp(
      facilityApp({ ...facilityTable, events: { onRowClick: [{ kind: "runAction", actionType: "rebalanceStock", paramBindings: { warehouse: binding } }] } }),
    );
    await clickRow(factory);
    await expectRefused();

    await clickRow(warehouse);
    await waitFor(() => expect(applySpy).toHaveBeenCalledTimes(1));
    expect(applySpy.mock.calls[0][2]).toEqual({ warehouse: "100" });
  });

  it.each(["openDrawer", "openActionDrawer"])("does not open its form through %s", async (kind) => {
    renderApp(
      facilityApp({ ...facilityTable, events: { onRowClick: [{ kind, actionType: "rebalanceStock", paramBindings: { warehouse: "{{row.pk}}" } }] } }),
    );
    await clickRow(factory);
    expect(await screen.findByText(REJECTED)).toBeTruthy();
    expect(screen.queryByTestId("workshop-drawer-action")).toBeNull();

    await clickRow(warehouse);
    await screen.findByTestId("workshop-drawer-action");
    expect((screen.getByTestId("action-param-rebalanceStock-warehouse") as HTMLInputElement).value).toBe("100");
  });

  it("does not run from a click on a map feature of another type", async () => {
    renderApp(
      facilityApp({
        id: "smap",
        kind: "spatial_map",
        layers: [{ id: "all", inputVariable: "facilities", geoProperty: "location" }],
        events: { onRowClick: [{ kind: "runAction", actionType: "rebalanceStock", paramBindings: { warehouse: "{{row.pk}}" } }] },
      }),
    );
    fireEvent.click(await screen.findByTestId("marker-all:Factory:100"));
    await expectRefused();
  });

  it("runs the click event of the map layer that was clicked, and that of the widget for the other layers", async () => {
    const event = (actionType: string, param: string) => ({ onRowClick: [{ kind: "runAction", actionType, paramBindings: { [param]: "{{row.pk}}" } }] });
    const app = facilityApp({
      id: "smap",
      kind: "spatial_map",
      layers: [
        { id: "hubs", inputVariable: "warehouses", geoProperty: "location", events: event("rebalanceStock", "warehouse") },
        { id: "plants", inputVariable: "factories", geoProperty: "location" },
      ],
      events: event("inspectFacility", "facility"),
    });
    app.variables!.push({ name: "warehouses", kind: "objectSet", objectType: "Warehouse" }, { name: "factories", kind: "objectSet", objectType: "Factory" });
    vi.mocked(api.searchObjects).mockImplementation(async (_cfg, ot) => ({ data: [ot === "Factory" ? factory : warehouse], ontologyVersion: 1 }));
    renderApp(app);

    fireEvent.click(await screen.findByTestId("marker-hubs:100"));
    await waitFor(() => expect(applySpy).toHaveBeenCalledTimes(1));
    fireEvent.click(screen.getByTestId("marker-plants:100"));
    await waitFor(() => expect(applySpy).toHaveBeenCalledTimes(2));
    expect(applySpy.mock.calls.map((call) => call.slice(1, 3))).toEqual([
      ["rebalanceStock", { warehouse: "100" }],
      ["inspectFacility", { facility: typedRef(factory) }],
    ]);
  });

  it("clears and locks an action panel while the selected object has another type", async () => {
    renderApp(
      facilityApp(facilityTable, { id: "panel", kind: "action_panel", actionType: "rebalanceStock", paramBindings: { warehouse: "selected" } }),
    );
    const input = () => screen.getByTestId("action-param-rebalanceStock-warehouse") as HTMLInputElement;
    const apply = () => screen.getByTestId("action-apply-rebalanceStock") as HTMLButtonElement;

    await clickRow(warehouse);
    await waitFor(() => expect(input().value).toBe("100"));
    expect(apply().disabled).toBe(false);

    await clickRow(factory);
    expect((await screen.findByTestId("action-binding-rejected-warehouse")).textContent).toMatch(REJECTED);
    expect(input().value).toBe("");
    expect(apply().disabled).toBe(true);
    fireEvent.click(apply());
    expect(applySpy).not.toHaveBeenCalled();

    // Choosing the object by hand is the user's own decision.
    fireEvent.change(input(), { target: { value: "W-7" } });
    expect(screen.queryByTestId("action-binding-rejected-warehouse")).toBeNull();
    fireEvent.click(apply());
    await waitFor(() => expect(applySpy).toHaveBeenCalledTimes(1));
    expect(applySpy.mock.calls[0][2]).toEqual({ warehouse: "W-7" });
  });

  it("does not run as a bulk action, an inline edit or a queue action on a row of another type", async () => {
    renderApp(
      facilityApp(
        {
          ...facilityTable,
          columns: ["status"],
          bulkActions: [{ id: "bulk", label: "Bulk", actionType: "rebalanceStock", objectParam: "warehouse" }],
          inlineEdit: [{ property: "status", actionType: "rebalanceStock", objectParam: "warehouse", valueParam: "status" }],
        },
        {
          id: "queue",
          kind: "operational_queue",
          inputVariable: "facilities",
          queue: { slaDueProperty: "openedAt", resolveAction: { actionType: "rebalanceStock", objectParam: "warehouse" } },
        },
      ),
    );
    await screen.findByTestId("workshop-row-type-Factory-100");

    fireEvent.click(screen.getAllByTestId("queue-resolve-btn-100")[0]);
    await expectRefused(applySpy, 1);

    fireEvent.click(screen.getAllByTestId("workshop-inline-cell-100-status")[0]);
    fireEvent.click(screen.getAllByTestId("workshop-inline-save-100-status")[0]);
    await expectRefused(applySpy, 2);

    fireEvent.click(screen.getByTestId("workshop-select-all-tbl"));
    fireEvent.click(screen.getByTestId("workshop-bulk-btn-bulk"));
    fireEvent.click(await screen.findByTestId("workshop-bulk-submit-btn"));
    await expectRefused(batchSpy, 3);
  });

  it("keeps the type of an object that a click copies into another variable", async () => {
    renderApp(
      facilityApp(
        { ...facilityTable, events: { onRowClick: [{ kind: "setVariable", targetVariable: "copied", value: "{{row.pk}}" }] } },
        {
          id: "ops",
          kind: "button_group",
          buttons: [{ id: "rebalance", label: "Rebalance", events: [{ kind: "runAction", actionType: "rebalanceStock", paramBindings: { warehouse: "{{vars.copied}}" } }] }],
        },
      ),
    );
    await clickRow(factory);
    fireEvent.click(screen.getByTestId("workshop-btn-rebalance"));
    await expectRefused();
  });
});

describe("an action with an interface object parameter", () => {
  it.each(["{{row}}", "{{row.pk}}", "{{row.facilityId}}"])("submits the type and key of the clicked row bound with %s", async (binding) => {
    renderApp(
      facilityApp({ ...facilityTable, events: { onRowClick: [{ kind: "runAction", actionType: "inspectFacility", paramBindings: { facility: binding, status: "{{row.status}}" } }] } }),
    );
    await clickRow(factory);
    await waitFor(() => expect(applySpy).toHaveBeenCalledTimes(1));
    expect(applySpy.mock.calls[0][2]).toEqual({ facility: typedRef(factory), status: "ACTIVE" });
  });

  it.each(["openDrawer", "openActionDrawer"])("submits the type and key from the form opened by %s", async (kind) => {
    renderApp(
      facilityApp({ ...facilityTable, events: { onRowClick: [{ kind, actionType: "inspectFacility", paramBindings: { facility: "{{row.pk}}" } }] } }),
    );
    await clickRow(warehouse);
    fireEvent.click(await screen.findByTestId("action-apply-inspectFacility"));
    await waitFor(() => expect(applySpy).toHaveBeenCalledTimes(1));
    expect(applySpy.mock.calls[0][2]).toEqual({ facility: typedRef(warehouse) });
  });

  it("submits the type and key from an action of the 360° view in a drawer", async () => {
    const app = facilityApp({ ...facilityTable, events: { onRowClick: [{ kind: "openDrawer", objectView: "facility360" }] } });
    const ontology = ontologyWith(app);
    ontology.objectViews = {
      facility360: { apiName: "facility360", displayName: "Facility 360", interfaceType: "SupplyFacility", actions: ["inspectFacility"] },
    };
    renderApp(app, ontology);
    await clickRow(factory);
    fireEvent.click(await screen.findByRole("button", { name: /Inspect Facility/ }));
    fireEvent.click(await screen.findByTestId("action-apply-inspectFacility"));
    await waitFor(() => expect(applySpy).toHaveBeenCalledTimes(1));
    expect(applySpy.mock.calls[0][2]).toEqual({ facility: typedRef(factory) });
  });
});

describe("boards, timelines and grids of one object type", () => {
  const edits: Array<[string, Partial<WorkshopWidgetSpec>, () => Promise<void>]> = [
    [
      "kanban_board",
      { groupByProperty: "status", statusParam: "status" },
      async () => {
        fireEvent.change(await screen.findByTestId("kanban-move-100"), { target: { value: "CLOSED" } });
      },
    ],
    [
      "gantt_timeline",
      { startProperty: "openedAt", editable: true, startParam: "status" },
      async () => {
        fireEvent.click(await screen.findByTestId("gantt-edit-100"));
        fireEvent.click(await screen.findByTestId("gantt-edit-save-btn"));
      },
    ],
    [
      "editable_grid",
      { columns: ["status"], editableColumns: ["status"] },
      async () => {
        fireEvent.change(await screen.findByTestId("editable-cell-100-status"), { target: { value: "CLOSED" } });
        fireEvent.click(screen.getByTestId("editable-save-100"));
      },
    ],
  ];

  const boardApp = (kind: string, config: Partial<WorkshopWidgetSpec>, objectType: string): [WorkshopAppSpec, CompiledOntology] => {
    const app = facilityApp({ id: "board", kind, inputVariable: "ofOneType", ...config });
    app.variables!.push({ name: "ofOneType", kind: "objectSet", objectType });
    const ontology = ontologyWith(app);
    ontology.objectTypes[objectType].properties.status = { ...str("status"), constraints: { enum: ["ACTIVE", "CLOSED"] } };
    vi.mocked(api.searchObjects).mockResolvedValue({ data: [objectType === "Factory" ? factory : warehouse], ontologyVersion: 1 });
    return [app, ontology];
  };

  it.each(edits)("%s submits the type and key to an interface parameter", async (kind, config, edit) => {
    const [app, ontology] = boardApp(kind, { ...config, actionType: "inspectFacility" }, "Warehouse");
    renderApp(app, ontology);
    await edit();
    await waitFor(() => expect(applySpy).toHaveBeenCalledTimes(1));
    expect(applySpy.mock.calls[0][2]).toEqual({ facility: typedRef(warehouse), status: expect.any(String) });
  });

  it.each(edits)("%s does not run an action for another object type", async (kind, config, edit) => {
    const [app, ontology] = boardApp(kind, { ...config, actionType: "rebalanceStock" }, "Factory");
    renderApp(app, ontology);
    await edit();
    await expectRefused();
  });
});

describe("navigation between apps", () => {
  const sourceApp = (binding: string, target: string): WorkshopAppSpec => ({
    ...facilityApp({
      ...facilityTable,
      events: { onRowClick: [{ kind: "navigateApp", targetApp: "inspectionDesk", variableBindings: { [target]: binding } }] },
    }),
    apiName: "facilityDesk",
  });
  const targetApp: WorkshopAppSpec = {
    apiName: "inspectionDesk",
    displayName: "Inspection Desk",
    variables: [
      { name: "facility", kind: "selectedObject", interfaceType: "SupplyFacility" },
      { name: "warehouse", kind: "selectedObject", objectType: "Warehouse" },
      { name: "keyword", kind: "scalar", defaultValue: "" },
    ],
    widgets: [
      { id: "facilityCard", kind: "markdown_card", markdownTemplate: "facility={{facility.type}}/{{facility.pk}}/{{facility.facilityName}}" },
      { id: "warehouseCard", kind: "markdown_card", markdownTemplate: "warehouse={{warehouse.type}}/{{warehouse.pk}}/{{warehouse.facilityName}}" },
      { id: "keywordCard", kind: "markdown_card", markdownTemplate: "keyword={{keyword}}" },
    ],
  };
  const renderApps = (source: WorkshopAppSpec, initialAppName = "facilityDesk") =>
    render(
      <ToastProvider>
        <WorkshopAppsView ontology={ontologyWith(source, targetApp)} session={session} initialAppName={initialAppName} />
      </ToastProvider>,
    );
  const app = () => screen.getByTestId("workshop-app-inspectionDesk").textContent ?? "";

  it("carries the type and key to an interface variable", async () => {
    renderApps(sourceApp("{{row.pk}}", "facility"));
    await clickRow(factory);
    await screen.findByTestId("workshop-app-inspectionDesk");
    await waitFor(() => expect(app()).toContain("facility=Factory/100/Shenzhen Plant"));
    const url = new URLSearchParams(window.location.search);
    expect(url.get("var_facility")).toBe("100");
    expect(url.get("var_facility.type")).toBe("Factory");
  });

  it("leaves a variable empty when the object has another type, and says why", async () => {
    renderApps(sourceApp("{{row}}", "warehouse"));
    await clickRow(factory);
    await screen.findByTestId("workshop-app-inspectionDesk");
    expect(await screen.findByText(REJECTED)).toBeTruthy();
    expect(app()).not.toContain("Singapore Hub");
  });

  it("passes only the key to a text variable", async () => {
    renderApps(sourceApp("{{row.pk}}", "keyword"));
    await clickRow(factory);
    await screen.findByTestId("workshop-app-inspectionDesk");
    await waitFor(() => expect(app()).toContain("keyword=100"));
    expect(window.location.search).not.toContain("keyword.type");
  });

  it("restores an interface variable from a link, and keeps links that carry only a key working", async () => {
    window.history.replaceState(null, "", "/?ontology=supply_chain&var_facility=100&var_facility.type=Warehouse&var_warehouse=100");
    renderApps(sourceApp("{{row.pk}}", "facility"), "inspectionDesk");
    await waitFor(() => expect(app()).toContain("facility=Warehouse/100/Singapore Hub"));
    expect(app()).toContain("warehouse=Warehouse/100/Singapore Hub");
  });

  it.each([
    ["no type", "var_facility=100", /does not say which object type/],
    ["a type without the interface", "var_facility=SO-1&var_facility.type=SupplyOrder", /only accepts Facility.*Supply Order SO-1/],
    ["an unknown type", "var_facility=100&var_facility.type=Ghost", /only accepts Facility.*Ghost 100/],
  ])("ignores a link with %s, and says why", async (_name, query, reason) => {
    window.history.replaceState(null, "", `/?ontology=supply_chain&${query}`);
    renderApps(sourceApp("{{row.pk}}", "facility"), "inspectionDesk");
    expect(await screen.findByText(reason)).toBeTruthy();
    expect(api.getObject).not.toHaveBeenCalled();
  });
});
