import { fireEvent, render, screen, waitFor } from "@testing-library/react";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import * as api from "./api";
import { GovernedActionForm } from "./components/GovernedActionForm";
import { ToastProvider } from "./design-system";
import "./i18n";
import { setAppLocale } from "./i18n";
import { WorkshopAppsView } from "./modules/WorkshopAppsView";
import type { ActionType, CompiledOntology, ObjectView, WorkshopAppSpec } from "./types";
import { WorkshopTreeTableWidget } from "./views/WorkshopTreeTableWidget";

const session: api.SessionConfig = {
  actor: "alice",
  groups: "admins,supply_chain",
  token: "jwt-test-token",
  ontology: "supply_chain",
  scenarioId: "",
  branch: "main",
};

const reallocateAction: ActionType = {
  apiName: "reallocateWarehouseStock",
  displayName: "Reallocate Warehouse Stock",
  paramOrder: ["order", "sourcePosition", "quantity", "note"],
  parameters: {
    order: {
      apiName: "order",
      displayName: "Target Order",
      type: { kind: "objectRef", objectType: "SupplyOrder" },
      required: true,
      optionsFrom: {
        objectType: "SupplyOrder",
        valueField: "orderId",
        labelField: "orderNumber",
      },
    },
    sourcePosition: {
      apiName: "sourcePosition",
      displayName: "Source Inventory Position",
      type: { kind: "objectRef", objectType: "InventoryPosition" },
      required: true,
      optionsFrom: {
        objectType: "InventoryPosition",
        valueField: "positionId",
        labelField: "positionId",
        filter: {
          materialId: "{{order.materialId}}",
        },
      },
    },
    quantity: {
      apiName: "quantity",
      displayName: "Quantity",
      type: { kind: "primitive", base: "integer" },
      required: true,
      defaultFromFunction: {
        function: "recommendTransferQuantity",
        params: {
          order: "{{order}}",
          sourcePosition: "{{sourcePosition}}",
        },
      },
    },
    note: {
      apiName: "note",
      displayName: "Note",
      type: { kind: "primitive", base: "string" },
      required: false,
    },
  },
  sections: [
    {
      id: "stockSource",
      title: "Order & Backup Stock Source",
      description: "Choose an order to cascade-filter backup positions",
      parameters: ["order", "sourcePosition"],
    },
    {
      id: "transferPlan",
      title: "Transfer Plan",
      description: "Review recommended quantity and submit",
      parameters: ["quantity", "note"],
    },
  ],
};

const controlTowerApp: WorkshopAppSpec = {
  apiName: "supplyChainControlTower",
  displayName: "Control Tower",
  variables: [
    { name: "ordersSet", kind: "objectSet", objectType: "SupplyOrder" },
    { name: "selectedOrder", kind: "selectedObject", objectType: "SupplyOrder" },
  ],
  pages: [
    {
      id: "overview",
      title: "Overview",
      widgets: [
        {
          id: "navGroup",
          kind: "button_group",
          title: "Navigation",
          buttons: [
            {
              id: "goWarehouseTree",
              label: "Open Warehouse Workbench",
              variant: "primary",
              events: [
                {
                  kind: "navigateApp",
                  targetApp: "warehouseNetworkWorkbench",
                  pageId: "hierarchyTree",
                  variableBindings: {
                    targetOrder: "{{vars.selectedOrder}}",
                  },
                },
              ],
            },
            {
              id: "goRestrictedApp",
              label: "Open Restricted App",
              variant: "default",
              events: [
                {
                  kind: "navigateApp",
                  targetApp: "secretExecApp",
                },
              ],
            },
          ],
        },
        {
          id: "ordersTbl",
          kind: "object_table",
          title: "Orders",
          inputVariable: "ordersSet",
          outputVariable: "selectedOrder",
          columns: ["orderId", "orderNumber"],
        },
      ],
    },
  ],
};

const warehouseWorkbenchApp: WorkshopAppSpec = {
  apiName: "warehouseNetworkWorkbench",
  displayName: "Warehouse Workbench",
  variables: [
    { name: "warehouseSet", kind: "objectSet", objectType: "Warehouse" },
    { name: "selectedWarehouse", kind: "selectedObject", objectType: "Warehouse" },
    { name: "targetOrder", kind: "selectedObject", objectType: "SupplyOrder" },
  ],
  pages: [
    {
      id: "hierarchyTree",
      title: "Warehouse Hierarchy",
      widgets: [
        {
          id: "actionsBar",
          kind: "button_group",
          title: "Dispatch Actions",
          buttons: [
            {
              id: "openReallocateBtn",
              label: "Open Stock Reallocation",
              variant: "primary",
              events: [
                {
                  kind: "openActionDrawer",
                  actionType: "reallocateWarehouseStock",
                  title: "Reallocate Stock Drawer",
                  paramBindings: {
                    order: "{{vars.targetOrder}}",
                  },
                },
              ],
            },
          ],
        },
        {
          id: "whTree",
          kind: "tree_table",
          title: "Warehouse Hierarchy Tree",
          inputVariable: "warehouseSet",
          outputVariable: "selectedWarehouse",
          parentProperty: "parentWarehouseId",
          maxDepth: 3,
          columns: ["warehouseId", "facilityName", "region"],
        },
      ],
    },
  ],
};

const sampleOntology: CompiledOntology = {
  apiName: "supply_chain",
  version: 2,
  objectTypes: {
    SupplyOrder: {
      apiName: "SupplyOrder",
      primaryKey: "orderId",
      titleProperty: "orderNumber",
      propertyOrder: ["orderId", "orderNumber", "materialId", "requestedQty"],
      properties: {
        orderId: { apiName: "orderId", type: { base: "string" }, required: true },
        orderNumber: { apiName: "orderNumber", type: { base: "string" }, required: true },
        materialId: { apiName: "materialId", type: { base: "string" } },
        requestedQty: { apiName: "requestedQty", type: { base: "integer" } },
      },
    },
    InventoryPosition: {
      apiName: "InventoryPosition",
      primaryKey: "positionId",
      titleProperty: "positionId",
      propertyOrder: ["positionId", "materialId", "availableQty"],
      properties: {
        positionId: { apiName: "positionId", type: { base: "string" }, required: true },
        materialId: { apiName: "materialId", type: { base: "string" } },
        availableQty: { apiName: "availableQty", type: { base: "integer" } },
      },
    },
    Warehouse: {
      apiName: "Warehouse",
      primaryKey: "warehouseId",
      titleProperty: "facilityName",
      propertyOrder: ["warehouseId", "facilityName", "region", "parentWarehouseId"],
      properties: {
        warehouseId: { apiName: "warehouseId", type: { base: "string" }, required: true },
        facilityName: { apiName: "facilityName", type: { base: "string" }, required: true },
        region: { apiName: "region", type: { base: "string" } },
        parentWarehouseId: { apiName: "parentWarehouseId", type: { base: "string" } },
      },
    },
  },
  linkTypes: {},
  actionTypes: {
    reallocateWarehouseStock: reallocateAction,
  },
  functionTypes: {
    recommendTransferQuantity: {
      apiName: "recommendTransferQuantity",
      kind: "runtime",
      paramOrder: ["order", "sourcePosition"],
      parameters: {
        order: { apiName: "order", type: { kind: "objectRef", objectType: "SupplyOrder" }, required: true },
        sourcePosition: { apiName: "sourcePosition", type: { kind: "objectRef", objectType: "InventoryPosition" }, required: true },
      },
      output: { type: { kind: "value", value: { base: "integer" } } },
    },
  },
  workshopApps: {
    supplyChainControlTower: controlTowerApp,
    warehouseNetworkWorkbench: warehouseWorkbenchApp,
  },
};

function wrap(ui: React.ReactNode) {
  return <ToastProvider>{ui}</ToastProvider>;
}

describe("GovernedActionForm cascading optionsFrom, defaultFromFunction, and sections", () => {
  beforeEach(() => {
    setAppLocale("en-US");
    vi.restoreAllMocks();
  });

  afterEach(() => {
    vi.restoreAllMocks();
  });

  it("cascades optionsFrom.filter by {{order.materialId}}, pre-fills quantity via defaultFromFunction, and respects user edits across steps", async () => {
    const searchSpy = vi.spyOn(api, "searchObjects").mockImplementation(async (_cfg, ot, body) => {
      if (ot === "SupplyOrder") {
        return {
          data: [
            { rid: "ri.obj.SupplyOrder.ORD-8801", version: 1, type: "SupplyOrder", pk: "ORD-8801", properties: { orderId: "ORD-8801", orderNumber: "SO-2026-8801", materialId: "MAT-MCU-7NM" } },
          ],
          ontologyVersion: 2,
          totalCount: 1,
        };
      }
      if (ot === "InventoryPosition") {
        const where = body?.where as { eq?: { field: string; value: string } } | undefined;
        if (where?.eq?.field === "materialId" && where?.eq?.value === "MAT-MCU-7NM") {
          return {
            data: [
              { rid: "ri.obj.InventoryPosition.INV-SG-MCU", version: 1, type: "InventoryPosition", pk: "INV-SG-MCU", properties: { positionId: "INV-SG-MCU", materialId: "MAT-MCU-7NM" } },
            ],
            ontologyVersion: 2,
            totalCount: 1,
          };
        }
        return { data: [], ontologyVersion: 2, totalCount: 0 };
      }
      return { data: [], ontologyVersion: 2, totalCount: 0 };
    });

    vi.spyOn(api, "getObject").mockResolvedValue({
      rid: "ri.obj.SupplyOrder.ORD-8801",
      version: 1,
      type: "SupplyOrder",
      pk: "ORD-8801",
      properties: { orderId: "ORD-8801", orderNumber: "SO-2026-8801", materialId: "MAT-MCU-7NM", requestedQty: 1800 },
    });

    const execFnSpy = vi.spyOn(api, "executeFunction").mockResolvedValue({
      function: "recommendTransferQuantity",
      output: 1800,
      ontologyVersion: 2,
    });

    render(
      wrap(
        <GovernedActionForm
          ontology={sampleOntology}
          session={session}
          action={reallocateAction}
          initialValues={{ order: "ORD-8801" }}
        />,
      ),
    );

    // Step 1 renders order & sourcePosition, and cascades InventoryPosition filtered by MAT-MCU-7NM
    expect(screen.getByTestId("action-section-panel-stockSource")).toBeTruthy();
    await waitFor(() => {
      const selectEl = screen.getByTestId("action-param-reallocateWarehouseStock-sourcePosition") as HTMLSelectElement;
      expect(Array.from(selectEl.options).some((o) => o.value === "INV-SG-MCU")).toBe(true);
    });
    expect(searchSpy).toHaveBeenCalledWith(
      session,
      "InventoryPosition",
      expect.objectContaining({ where: { eq: { field: "materialId", value: "MAT-MCU-7NM" } } }),
      true,
    );

    // Select sourcePosition and advance to Step 2
    fireEvent.change(screen.getByTestId("action-param-reallocateWarehouseStock-sourcePosition"), {
      target: { value: "INV-SG-MCU" },
    });
    fireEvent.click(screen.getByTestId("action-section-next"));

    expect(screen.getByTestId("action-section-panel-transferPlan")).toBeTruthy();

    // defaultFromFunction calls recommendTransferQuantity and prefills quantity = 1800
    await waitFor(() => {
      expect(execFnSpy).toHaveBeenCalledWith(
        session,
        "recommendTransferQuantity",
        { order: "ORD-8801", sourcePosition: "INV-SG-MCU" },
        expect.objectContaining({ signal: expect.any(AbortSignal) }),
      );
      expect((screen.getByTestId("action-param-reallocateWarehouseStock-quantity") as HTMLInputElement).value).toBe("1800");
    });
    expect(screen.getByTestId("action-default-fn-badge-quantity")).toBeTruthy();

    // Manual edit marks field touched and offers "Apply suggested" recovery
    fireEvent.change(screen.getByTestId("action-param-reallocateWarehouseStock-quantity"), {
      target: { value: "950" },
    });
    expect((screen.getByTestId("action-param-reallocateWarehouseStock-quantity") as HTMLInputElement).value).toBe("950");
    expect(screen.getByTestId("action-apply-suggested-quantity")).toBeTruthy();
  });
});

describe("Workshop navigateApp, openActionDrawer, and 403 APP_ACCESS_DENIED", () => {
  beforeEach(() => {
    setAppLocale("en-US");
    vi.restoreAllMocks();
    window.history.replaceState(null, "", "/?ontology=supply_chain");
  });

  afterEach(() => {
    vi.restoreAllMocks();
  });

  it("deep-links across apps via navigateApp, hydrates targetOrder, opens contextual openActionDrawer, and blocks 403 target app", async () => {
    vi.spyOn(api, "searchObjects").mockImplementation(async (_cfg, ot, body) => {
      if (ot === "SupplyOrder") {
        return {
          data: [
            { rid: "ri.obj.SupplyOrder.ORD-8801", version: 1, type: "SupplyOrder", pk: "ORD-8801", properties: { orderId: "ORD-8801", orderNumber: "SO-2026-8801", materialId: "MAT-MCU-7NM" } },
          ],
          ontologyVersion: 2,
          totalCount: 1,
        };
      }
      if (ot === "Warehouse") {
        const where = body?.where as { or?: unknown[]; eq?: { field: string; value: string } } | undefined;
        if (where?.eq?.value === "WH-SG") {
          return {
            data: [{ rid: "ri.obj.Warehouse.WH-SHA", version: 1, type: "Warehouse", pk: "WH-SHA", properties: { warehouseId: "WH-SHA", facilityName: "Shanghai Depot", region: "APAC", parentWarehouseId: "WH-SG" } }],
            ontologyVersion: 2,
            totalCount: 1,
          };
        }
        return {
          data: [{ rid: "ri.obj.Warehouse.WH-SG", version: 1, type: "Warehouse", pk: "WH-SG", properties: { warehouseId: "WH-SG", facilityName: "Singapore Hub", region: "APAC" } }],
          ontologyVersion: 2,
          totalCount: 1,
        };
      }
      return { data: [], ontologyVersion: 2, totalCount: 0 };
    });

    vi.spyOn(api, "getObject").mockResolvedValue({
      rid: "ri.obj.SupplyOrder.ORD-8801",
      version: 1,
      type: "SupplyOrder",
      pk: "ORD-8801",
      properties: { orderId: "ORD-8801", orderNumber: "SO-2026-8801", materialId: "MAT-MCU-7NM" },
    });

    vi.spyOn(api, "getWorkshopApp").mockRejectedValue(
      new api.ApiError(403, "APP_ACCESS_DENIED", "you do not satisfy the access policy for workshop app secretExecApp"),
    );

    render(
      wrap(
        <WorkshopAppsView
          ontology={sampleOntology}
          session={session}
          initialAppName="supplyChainControlTower"
        />,
      ),
    );

    // Wait for ordersSet to auto-select ORD-8801, then click navigateApp button
    await waitFor(() => {
      expect(screen.getByTestId("workshop-row-ORD-8801")).toBeTruthy();
    });
    fireEvent.click(screen.getByTestId("workshop-btn-goWarehouseTree"));

    // Landed on warehouseNetworkWorkbench with URL synced
    await waitFor(() => {
      expect(screen.getByTestId("workshop-app-warehouseNetworkWorkbench")).toBeTruthy();
    });
    expect(window.location.search).toContain("app=warehouseNetworkWorkbench");
    expect(window.location.search).toContain("var_targetOrder=ORD-8801");

    // Click openActionDrawer button -> drawer opens with order prefilled to ORD-8801
    fireEvent.click(screen.getByTestId("workshop-btn-openReallocateBtn"));
    await waitFor(() => {
      expect(screen.getByTestId("workshop-drawer-action")).toBeTruthy();
      expect((screen.getByTestId("action-param-reallocateWarehouseStock-order") as HTMLSelectElement).value).toBe("ORD-8801");
    });

    // Switch back to supplyChainControlTower and try navigating to restricted secretExecApp -> 403 banner
    fireEvent.click(screen.getByText("Control Tower"));
    await waitFor(() => {
      expect(screen.getByTestId("workshop-btn-goRestrictedApp")).toBeTruthy();
    });
    fireEvent.click(screen.getByTestId("workshop-btn-goRestrictedApp"));
    await waitFor(() => {
      expect(screen.getByTestId("workshop-app-access-denied")).toBeTruthy();
    });
  });
});

describe("WorkshopTreeTableWidget lazy expansion, maxDepth, and dirty-data cycle protection", () => {
  beforeEach(() => {
    setAppLocale("en-US");
    vi.restoreAllMocks();
  });

  afterEach(() => {
    vi.restoreAllMocks();
  });

  it("lazily loads children on expand and breaks dirty-data cycles (A -> B -> A) safely", async () => {
    const whA: ObjectView = {
      rid: "ri.obj.Warehouse.WH-A",
      version: 1,
      type: "Warehouse",
      pk: "WH-A",
      properties: { warehouseId: "WH-A", facilityName: "Root Hub A", region: "APAC" },
    };
    const whB: ObjectView = {
      rid: "ri.obj.Warehouse.WH-B",
      version: 1,
      type: "Warehouse",
      pk: "WH-B",
      properties: { warehouseId: "WH-B", facilityName: "Child Depot B", region: "APAC", parentWarehouseId: "WH-A" },
    };

    vi.spyOn(api, "searchObjects").mockImplementation(async (_cfg, _ot, body) => {
      const where = body?.where as { or?: unknown[]; eq?: { field: string; value: string } } | undefined;
      if (where?.or) {
        return { data: [whA], ontologyVersion: 2, totalCount: 1 };
      }
      if (where?.eq?.field === "parentWarehouseId" && where.eq.value === "WH-A") {
        return { data: [whB], ontologyVersion: 2, totalCount: 1 };
      }
      // Dirty cycle: WH-B points back to WH-A!
      if (where?.eq?.field === "parentWarehouseId" && where.eq.value === "WH-B") {
        return { data: [whA], ontologyVersion: 2, totalCount: 1 };
      }
      return { data: [], ontologyVersion: 2, totalCount: 0 };
    });

    render(
      wrap(
        <WorkshopTreeTableWidget
          widget={{
            id: "whTree",
            kind: "tree_table",
            title: "Warehouse Tree",
            parentProperty: "parentWarehouseId",
            maxDepth: 5,
            columns: ["warehouseId", "facilityName", "region"],
          }}
          title="Warehouse Tree"
          ontology={sampleOntology}
          session={session}
          locale="en-US"
          objectType="Warehouse"
          refreshTick={1}
          selectedRow={null}
          onSelectRow={() => {}}
          onRefresh={() => {}}
        />,
      ),
    );

    // Initially only root WH-A is rendered
    await waitFor(() => {
      expect(screen.getByTestId("tree-row-WH-A")).toBeTruthy();
    });
    expect(screen.queryByTestId("tree-row-WH-B")).toBeNull();

    // Expand WH-A -> lazily loads WH-B
    fireEvent.click(screen.getByTestId("tree-expand-WH-A"));
    await waitFor(() => {
      expect(screen.getByTestId("tree-row-WH-B")).toBeTruthy();
    });

    // Expand WH-B -> backend returns dirty cycle WH-A; widget marks cycle badge & refuses further expansion
    fireEvent.click(screen.getByTestId("tree-expand-WH-B"));
    await waitFor(() => {
      expect(screen.getByTestId("tree-cycle-badge-WH-A")).toBeTruthy();
    });
  });
});
