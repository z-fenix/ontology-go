import { cleanup, fireEvent, render, screen, waitFor } from "@testing-library/react";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { GovernedActionForm } from "./components/GovernedActionForm";
import { WorkshopActionCartDrawer, type StagedActionCartItem } from "./components/WorkshopActionCartDrawer";
import { ToastProvider } from "./design-system";
import { setAppLocale } from "./i18n";
import { VertexScenarioView } from "./modules/VertexScenarioView";
import type { SessionConfig } from "./api";
import type { ActionType, CompiledOntology, ScenarioDetail, ScenarioMeta } from "./types";

const SESSION: SessionConfig = {
  ontology: "field_ops",
  actor: "alice",
  groups: "engineers",
  token: "",
  scenarioId: "",
  branch: "main",
};

const COMPLEX_ACTION: ActionType = {
  apiName: "registerSite",
  displayName: "Register Site",
  parameters: {
    siteId: {
      apiName: "siteId",
      displayName: "Site ID",
      type: { kind: "primitive", base: "string" },
      required: true,
    },
    coords: {
      apiName: "coords",
      displayName: "Coordinates",
      type: { kind: "primitive", base: "geopoint" },
      required: true,
    },
    boundary: {
      apiName: "boundary",
      displayName: "Boundary",
      type: { kind: "primitive", base: "geoshape" },
      required: false,
    },
    tags: {
      apiName: "tags",
      displayName: "Tags",
      type: { kind: "primitive", base: "array", elem: { base: "string" } },
      required: false,
    },
    address: {
      apiName: "address",
      displayName: "Address",
      type: { kind: "primitive", base: "struct" },
      required: true,
      fieldOrder: ["city", "meta"],
      fields: {
        city: { apiName: "city", type: { base: "string" }, required: true },
        meta: {
          apiName: "meta",
          type: { base: "struct" },
          fieldOrder: ["zone"],
          fields: {
            zone: { apiName: "zone", type: { base: "string" }, required: false },
          },
        },
      },
    },
    checkpoints: {
      apiName: "checkpoints",
      displayName: "Checkpoints",
      type: { kind: "primitive", base: "array", elem: { base: "struct" } },
      required: false,
      fieldOrder: ["label", "point"],
      fields: {
        label: { apiName: "label", type: { base: "string" }, required: true },
        point: { apiName: "point", type: { base: "geopoint" }, required: false },
      },
    },
  },
  paramOrder: ["siteId", "coords", "boundary", "tags", "address", "checkpoints"],
};

const FEDERATED_ACTION: ActionType = {
  apiName: "core.escalateOrder",
  displayName: "Escalate ERP Order",
  sourceOntology: "core_erp",
  importAlias: "core",
  remoteApiName: "escalateOrder",
  parameters: {
    order: {
      apiName: "order",
      displayName: "Order",
      type: { kind: "objectRef", objectType: "core.Order" },
      required: true,
    },
    priority: {
      apiName: "priority",
      displayName: "Priority",
      type: { kind: "primitive", base: "string" },
      required: true,
    },
  },
  paramOrder: ["order", "priority"],
};

const TEST_ONTOLOGY: CompiledOntology = {
  apiName: "field_ops",
  displayName: "Field Operations",
  version: 2,
  checksum: "sha256:field_ops",
  objectTypes: {
    Site: {
      apiName: "Site",
      displayName: "Site",
      primaryKey: "siteId",
      titleProperty: "siteId",
      properties: {
        siteId: { apiName: "siteId", type: { base: "string" }, required: true },
      },
      propertyOrder: ["siteId"],
    },
  },
  linkTypes: {},
  actionTypes: {
    registerSite: COMPLEX_ACTION,
    "core.escalateOrder": FEDERATED_ACTION,
  },
};

function jsonResp(body: unknown, status = 200): Response {
  return new Response(JSON.stringify(body), {
    status,
    headers: { "Content-Type": "application/json" },
  });
}

describe("Complex action params, kinetic federation, and linked cross-ontology scenarios", () => {
  beforeEach(() => {
    setAppLocale("en-US");
  });

  afterEach(() => {
    cleanup();
    vi.restoreAllMocks();
  });

  it("renders recursive struct, array<struct>, array<string>, geopoint, and geoshape editors and submits structured JSON", async () => {
    const submittedBodies: Array<Record<string, unknown>> = [];
    vi.spyOn(globalThis, "fetch").mockImplementation(async (input, init) => {
      const url = typeof input === "string" ? input : input instanceof URL ? input.toString() : input.url;
      if (url.includes("/actions/registerSite/apply")) {
        submittedBodies.push(JSON.parse(String(init?.body ?? "{}")));
        return jsonResp({ status: "COMMITTED", actionRid: "ri.action.site.1" });
      }
      return jsonResp({});
    });

    render(
      <ToastProvider>
        <GovernedActionForm ontology={TEST_ONTOLOGY} session={SESSION} action={COMPLEX_ACTION} />
      </ToastProvider>,
    );

    // Scalar siteId
    fireEvent.change(screen.getByTestId("action-param-registerSite-siteId"), { target: { value: "SITE-01" } });

    // GeoPoint via lat/lon inputs
    expect(screen.getByTestId("action-param-geopoint-picker-coords")).toBeTruthy();
    fireEvent.change(screen.getByTestId("geopoint-lat-coords"), { target: { value: "31.2304" } });
    fireEvent.change(screen.getByTestId("geopoint-lon-coords"), { target: { value: "121.4737" } });

    // GeoShape via GeoJSON mode
    expect(screen.getByTestId("action-param-geoshape-editor-boundary")).toBeTruthy();
    fireEvent.click(screen.getByTestId("geoshape-json-toggle-boundary"));
    const poly = {
      type: "Polygon",
      coordinates: [[[121.4, 31.2], [121.5, 31.2], [121.5, 31.3], [121.4, 31.2]]],
    };
    fireEvent.change(screen.getByTestId("geoshape-geojson-boundary"), { target: { value: JSON.stringify(poly) } });

    // array<string>
    fireEvent.click(screen.getByTestId("action-param-array-add-tags"));
    fireEvent.change(screen.getByTestId("array-input-tags[0]"), { target: { value: "coastal" } });

    // Nested struct
    expect(screen.getByTestId("action-param-struct-editor-address")).toBeTruthy();
    fireEvent.change(screen.getByTestId("struct-field-address.city"), { target: { value: "Shanghai" } });
    fireEvent.change(screen.getByTestId("struct-field-address.meta.zone"), { target: { value: "Pudong" } });

    // array<struct>
    fireEvent.click(screen.getByTestId("action-param-array-add-checkpoints"));
    fireEvent.change(screen.getByTestId("struct-field-checkpoints[0].label"), { target: { value: "North Gate" } });
    fireEvent.change(screen.getByTestId("geopoint-lat-checkpoints[0].point"), { target: { value: "31.24" } });
    fireEvent.change(screen.getByTestId("geopoint-lon-checkpoints[0].point"), { target: { value: "121.48" } });

    // Apply action
    fireEvent.click(screen.getByTestId("action-apply-registerSite"));

    await waitFor(() => {
      expect(submittedBodies.length).toBe(1);
    });
    const params = submittedBodies[0].parameters as Record<string, unknown>;
    expect(params.siteId).toBe("SITE-01");
    expect(params.coords).toEqual({ lat: 31.2304, lon: 121.4737 });
    expect(params.boundary).toEqual(poly);
    expect(params.tags).toEqual(["coastal"]);
    expect(params.address).toEqual({ city: "Shanghai", meta: { zone: "Pudong" } });
    expect(params.checkpoints).toEqual([{ label: "North Gate", point: { lat: 31.24, lon: 121.48 } }]);
  });

  it("renders federated provider badge on imported ActionType in en-US and zh-CN", () => {
    const { rerender } = render(
      <ToastProvider>
        <GovernedActionForm ontology={TEST_ONTOLOGY} session={SESSION} action={FEDERATED_ACTION} />
      </ToastProvider>,
    );
    const enBadge = screen.getByTestId("federated-action-provider-badge");
    expect(enBadge.textContent).toContain("core_erp");
    expect(enBadge.textContent).toContain("escalateOrder");
    expect(/[\u4e00-\u9fff]/.test(enBadge.textContent ?? "")).toBe(false);

    setAppLocale("zh-CN");
    rerender(
      <ToastProvider>
        <GovernedActionForm ontology={TEST_ONTOLOGY} session={SESSION} action={FEDERATED_ACTION} />
      </ToastProvider>,
    );
    const zhBadge = screen.getByTestId("federated-action-provider-badge");
    expect(zhBadge.textContent).toContain("跨本体联邦动作");
    expect(zhBadge.textContent).toContain("core_erp");
  });

  it("renders 1,000 item capacity badge in WorkshopActionCartDrawer", () => {
    const items: StagedActionCartItem[] = [
      { id: "1", actionType: "registerSite", parameters: { siteId: "S1" }, validationStatus: "VALID" },
      { id: "2", actionType: "core.escalateOrder", parameters: { order: "O1", priority: "P0" }, validationStatus: "VALID" },
    ];
    render(
      <ToastProvider>
        <WorkshopActionCartDrawer
          open
          onClose={() => undefined}
          ontology={TEST_ONTOLOGY}
          session={SESSION}
          items={items}
          onUpdateItems={() => undefined}
          partialStaging={null}
          onPartialStaging={() => undefined}
        />
      </ToastProvider>,
    );
    const badge = screen.getByTestId("action-cart-capacity-badge");
    expect(badge.textContent).toContain("2 / 1,000");
  });

  it("displays linked cross-ontology child scenarios inside VertexScenarioView diff inspector", async () => {
    const parentMeta: ScenarioMeta = {
      scenarioId: "scn_parent_01",
      ontology: "field_ops",
      baseOntologyVersion: 2,
      name: "Cross-Ontology Dispatch Simulation",
      status: "OPEN",
      createdBy: "alice",
      createdAt: "2026-12-01T00:00:00Z",
      updatedAt: "2026-12-01T00:00:00Z",
    };
    const childMeta: ScenarioMeta = {
      scenarioId: "scn_child_core_01",
      ontology: "core_erp",
      parentScenarioId: "scn_parent_01",
      parentOntology: "field_ops",
      isCrossOntologyChild: true,
      baseOntologyVersion: 5,
      name: "Cross-Ontology Dispatch Simulation [core_erp]",
      status: "OPEN",
      createdBy: "alice",
      createdAt: "2026-12-01T00:00:00Z",
      updatedAt: "2026-12-01T00:00:00Z",
    };
    const detail: ScenarioDetail = {
      ...parentMeta,
      steps: [],
      objects: [],
      links: [],
      summary: { created: [], modified: [], deleted: [], links: [] },
      linkedScenarios: [childMeta],
    };

    vi.spyOn(globalThis, "fetch").mockImplementation(async (input) => {
      const url = typeof input === "string" ? input : input instanceof URL ? input.toString() : input.url;
      if (url.includes("/scenarios/scn_parent_01")) {
        return jsonResp(detail);
      }
      if (url.includes("/scenarios")) {
        return jsonResp({ data: [parentMeta] });
      }
      if (url.includes("/objects/Site/search")) {
        return jsonResp({ data: [], ontologyVersion: 2 });
      }
      if (url.includes("/approvals")) {
        return jsonResp({ data: [] });
      }
      return jsonResp({ data: [] });
    });

    render(
      <ToastProvider>
        <VertexScenarioView
          ontology={TEST_ONTOLOGY}
          session={{ ...SESSION, scenarioId: "scn_parent_01" }}
          onActivateScenario={() => undefined}
        />
      </ToastProvider>,
    );

    const panel = await screen.findByTestId("linked-cross-ontology-scenarios-panel");
    expect(panel.textContent).toContain("core_erp");
    expect(panel.textContent).toContain("scn_child_core_01");
    expect(panel.textContent).toContain("Base v5");
    expect(/[\u4e00-\u9fff]/.test(panel.textContent ?? "")).toBe(false);
  });
});
