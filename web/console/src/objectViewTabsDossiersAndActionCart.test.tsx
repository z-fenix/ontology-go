import { cleanup, fireEvent, render, screen, waitFor } from "@testing-library/react";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import "./i18n";
import { ToastProvider } from "./design-system";
import type { CompiledOntology, ObjectView, ObjectViewSpec, WorkshopAppSpec } from "./types";
import { ObjectViewRenderer, WorkshopAppRenderer } from "./views/ViewEngine";
import { ReportDossiersModal } from "./components/ReportDossiersModal";
import { VisualWorkshopBuilder } from "./components/VisualWorkshopBuilder";

const mockValidateAction = vi.fn();
const mockApplyHeterogeneousActionBatch = vi.fn();
const mockCreateScenario = vi.fn();
const mockGenerateLiveReportDossiers = vi.fn();
const mockListLiveReportDossierJobs = vi.fn();
const mockListSavedObjectSets = vi.fn();

vi.mock("./api", async (importOriginal) => {
  const actual = (await importOriginal()) as Record<string, unknown>;
  return {
    ...actual,
    applyAction: (...args: unknown[]) => mockValidateAction(...args),
    validateAction: (...args: unknown[]) => mockValidateAction(...args),
    applyHeterogeneousActionBatch: (...args: unknown[]) => mockApplyHeterogeneousActionBatch(...args),
    createScenario: (...args: unknown[]) => mockCreateScenario(...args),
    generateLiveReportDossiers: (...args: unknown[]) => mockGenerateLiveReportDossiers(...args),
    listLiveReportDossierJobs: (...args: unknown[]) => mockListLiveReportDossierJobs(...args),
    listSavedObjectSets: (...args: unknown[]) => mockListSavedObjectSets(...args),
    listWorkshopSavedViews: vi.fn().mockResolvedValue([]),
    listScenarios: vi.fn().mockResolvedValue([]),
    searchObjects: vi.fn().mockResolvedValue({ data: [], nextPageToken: "" }),
    getLinkedObjects: vi.fn().mockResolvedValue({ data: [] }),
    aggregateObjects: vi.fn().mockResolvedValue({ groups: [] }),
    analyzeProcessFlow: vi.fn().mockResolvedValue({
      objectType: "Asset",
      stateProperty: "status",
      nodes: [],
      edges: [],
      topVariants: [],
      summary: { totalCases: 2, violatedCases: 0, medianCycleSeconds: 45 },
    }),
    getWorkshopApp: vi.fn().mockRejectedValue(new Error("403 APP_ACCESS_DENIED")),
  };
});

const session = {
  ontology: "ops_views",
  token: "",
  actor: "alice",
  groups: "ops_leads",
  roles: "admin",
  branch: "main",
  scenarioId: "",
  orgId: "default",
};

const baseOntology: CompiledOntology = {
  apiName: "ops_views",
  displayName: "Ops Views",
  version: 1,
  checksum: "chk1",
  objectTypes: {
    Asset: {
      apiName: "Asset",
      displayName: "Asset",
      primaryKey: "assetId",
      titleProperty: "name",
      propertyOrder: ["assetId", "name", "status", "location"],
      properties: {
        assetId: { apiName: "assetId", displayName: "Asset ID", type: { base: "string" }, required: true },
        name: { apiName: "name", displayName: "Name", type: { base: "string" } },
        status: {
          apiName: "status",
          displayName: "Status",
          type: { base: "string" },
          constraints: { enum: ["ACTIVE", "MAINTENANCE"] },
        },
        location: { apiName: "location", displayName: "Location", type: { base: "geopoint" } },
      },
    },
  },
  linkTypes: {},
  actionTypes: {
    updateAssetStatus: {
      apiName: "updateAssetStatus",
      displayName: "Update Status",
      parameters: {
        asset: { name: "asset", type: { kind: "objectRef", objectType: "Asset" }, required: true },
        status: { name: "status", type: { kind: "primitive", primitive: { base: "string" } }, required: true },
      },
    },
  },
  functionTypes: {},
  workshopApps: {
    childInspector: {
      apiName: "childInspector",
      displayName: "Child Inspector",
      variables: [{ name: "note", kind: "scalar", defaultValue: "initial" }],
      widgets: [{ id: "md1", kind: "markdown_card", title: "Child Note", markdownTemplate: "Note: {{vars.note}}" }],
    },
  },
} as unknown as CompiledOntology;

describe("ObjectView 360° Tabs, Parameterized Dossiers, Embedded Modules & Staged Action Cart", () => {
  beforeEach(() => {
    vi.clearAllMocks();
    mockValidateAction.mockResolvedValue({ status: "VALID" });
    mockApplyHeterogeneousActionBatch.mockResolvedValue({ atomic: true, succeeded: 1, failed: 0, results: [{ index: 0, status: "COMMITTED" }] });
    mockCreateScenario.mockResolvedValue({ scenarioId: "ri.scenario.cart1", name: "Plan 1", status: "ACTIVE" });
    mockListLiveReportDossierJobs.mockResolvedValue([]);
    mockListSavedObjectSets.mockResolvedValue([]);
    mockGenerateLiveReportDossiers.mockResolvedValue({
      blob: new Blob(["%PDF-1.7"]),
      filename: "asset_A1.pdf",
      contentType: "application/pdf",
      dossierJobId: "dos_123",
      exportId: "exp_123",
      watermark: "wm",
      objectCount: 1,
      redactedColumns: [],
    });
    if (!URL.createObjectURL) {
      Object.defineProperty(URL, "createObjectURL", { value: vi.fn(() => "blob:mock"), writable: true });
      Object.defineProperty(URL, "revokeObjectURL", { value: vi.fn(), writable: true });
    }
  });

  afterEach(() => {
    cleanup();
  });

  it("renders ObjectView.tabs[] with zero-eval visibleWhen filtering and switches tabs cleanly", () => {
    const viewSpec: ObjectViewSpec = {
      apiName: "asset360",
      displayName: "Asset 360",
      objectType: "Asset",
      tabs: [
        {
          id: "overview",
          title: "Overview",
          propertyGroups: [{ title: "Core", properties: ["name", "status"] }],
        },
        {
          id: "maintenanceOnly",
          title: "Maintenance Only",
          visibleWhen: { property: "status", op: "eq", value: "MAINTENANCE" },
          propertyGroups: [{ title: "Maint", properties: ["status"] }],
        },
        {
          id: "spatialTab",
          title: "Spatial",
          visibleWhen: { property: "status", op: "eq", value: "ACTIVE" },
          spatialMaps: [{ title: "Location", geoProperty: "location" }],
        },
      ],
    };
    const obj: ObjectView = {
      rid: "ri.obj.A1",
      type: "Asset",
      pk: "A-1",
      version: 1,
      properties: { assetId: "A-1", name: "Turbine-1", status: "ACTIVE" },
    };

    render(
      <ToastProvider>
        <ObjectViewRenderer ontology={baseOntology} session={session} viewSpec={viewSpec} object={obj} />
      </ToastProvider>,
    );

    expect(screen.getByTestId("object-view-tabs")).toBeTruthy();
    expect(screen.getByTestId("object-view-tab-overview")).toBeTruthy();
    expect(screen.getByTestId("object-view-tab-spatialTab")).toBeTruthy();
    expect(screen.queryByTestId("object-view-tab-maintenanceOnly")).toBeNull();

    fireEvent.click(screen.getByTestId("object-view-tab-spatialTab"));
    expect(screen.getByTestId("object-view-spatial-slot")).toBeTruthy();
  });

  it("generates a single parameterized dossier PDF from ReportDossiersModal", async () => {
    render(
      <ToastProvider>
        <ReportDossiersModal
          open
          onClose={() => {}}
          session={session}
          report={{
            reportId: "rpt_asset",
            ontology: "ops_views",
            title: "Asset Dossier",
            tags: [],
            visibility: "ORG",
            parameters: [{ name: "asset", kind: "objectRef", objectType: "Asset", required: true }],
            sections: [],
            createdBy: "alice",
            createdAt: "2026-01-01T00:00:00Z",
            updatedAt: "2026-01-01T00:00:00Z",
          }}
        />
      </ToastProvider>,
    );

    expect(screen.getByTestId("generate-dossiers-modal")).toBeTruthy();
    fireEvent.change(screen.getByTestId("dossier-single-pk-input"), { target: { value: "A-1" } });
    fireEvent.change(screen.getByTestId("dossier-justification-input"), { target: { value: "Audit dossier export" } });
    fireEvent.click(screen.getByTestId("dossier-submit-btn"));

    await waitFor(() => {
      expect(mockGenerateLiveReportDossiers).toHaveBeenCalledWith(
        session,
        "rpt_asset",
        expect.objectContaining({ objectPk: "A-1", parameterName: "asset" }),
        "Audit dossier export",
      );
    });
  });

  it("renders embedded_module with bound variables and stages/commits actions in Staged Action Cart", async () => {
    const parentApp: WorkshopAppSpec = {
      apiName: "parentWorkbench",
      displayName: "Parent Workbench",
      enableActionCart: true,
      variables: [{ name: "parentNote", kind: "scalar", defaultValue: "HelloChild" }],
      widgets: [
        {
          id: "btnGrp",
          kind: "button_group",
          title: "Quick Actions",
          buttons: [
            {
              id: "stageBtn",
              label: "Stage Update",
              events: [
                {
                  kind: "stageAction",
                  actionType: "updateAssetStatus",
                  paramBindings: { asset: "A-1", status: "MAINTENANCE" },
                },
              ],
            },
          ],
        },
        {
          id: "em1",
          kind: "embedded_module",
          title: "Embedded Inspector",
          embeddedModule: {
            targetApp: "childInspector",
            inputBindings: { note: "parentNote" },
          },
        },
      ],
    };

    render(
      <ToastProvider>
        <WorkshopAppRenderer ontology={baseOntology} session={session} appSpec={parentApp} />
      </ToastProvider>,
    );

    expect(screen.getByTestId("workshop-embedded-module-em1")).toBeTruthy();
    expect(screen.getByTestId("workshop-action-cart-trigger")).toBeTruthy();
    await waitFor(() => {
      expect(screen.getByText(/HelloChild/)).toBeTruthy();
    });

    // Stage action via button_group stageAction event -> validates via ModeValidate -> commit atomically via applyBatch
    fireEvent.click(screen.getByText("Stage Update"));
    await waitFor(() => {
      expect(screen.getByTestId("workshop-action-cart-drawer")).toBeTruthy();
      expect(mockValidateAction).toHaveBeenCalledWith(
        expect.objectContaining({ ontology: "ops_views" }),
        "updateAssetStatus",
        expect.objectContaining({ asset: "A-1", status: "MAINTENANCE" }),
      );
    });

    const commitBtn = screen.getByTestId("action-cart-commit-batch");
    await waitFor(() => expect((commitBtn as HTMLButtonElement).disabled).toBe(false));
    fireEvent.click(commitBtn);

    await waitFor(() => {
      expect(mockApplyHeterogeneousActionBatch).toHaveBeenCalledWith(
        expect.objectContaining({ ontology: "ops_views" }),
        [expect.objectContaining({ actionType: "updateAssetStatus", parameters: { asset: "A-1", status: "MAINTENANCE" } })],
        expect.objectContaining({ atomic: true }),
      );
    });
  });

  it("round-trips enableActionCart in VisualWorkshopBuilder YAML", () => {
    const onChangeYaml = vi.fn();
    const yaml = `workshopApp:
  apiName: opsApp
  displayName: Ops App
  widgets:
    - id: em1
      kind: embedded_module
      embeddedModule:
        targetApp: childInspector
`;
    render(
      <ToastProvider>
        <VisualWorkshopBuilder
          yamlText={yaml}
          readOnly={false}
          ontology={baseOntology}
          session={session}
          onChangeYaml={onChangeYaml}
        />
      </ToastProvider>,
    );

    expect(screen.getByTestId("builder-enable-action-cart")).toBeTruthy();
    expect(screen.getByTestId("inspector-embedded-module")).toBeTruthy();
    const toggleContainer = screen.getByTestId("builder-enable-action-cart");
    const toggleBtn = toggleContainer.querySelector("button") ?? toggleContainer;
    fireEvent.click(toggleBtn);
    expect(onChangeYaml).toHaveBeenCalled();
    expect(String(onChangeYaml.mock.calls[0][0])).toContain("enableActionCart: true");
  });
});
