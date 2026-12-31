import { cleanup, fireEvent, render, screen, waitFor } from "@testing-library/react";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import "./i18n";
import { ApiError } from "./api";
import { BulkImportWizardModal } from "./components/BulkImportWizardModal";
import { EntityResolutionDrawer } from "./components/EntityResolutionDrawer";
import { WritebackStatusBadge } from "./components/WritebackStatusBadge";
import { ToastProvider } from "./design-system";
import type { CompiledOntology, ObjectType, WorkshopAppSpec } from "./types";
import { WorkshopAppRenderer } from "./views/ViewEngine";

const mockGetObject = vi.fn();
const mockGetWorkshopActionCart = vi.fn();
const mockSaveWorkshopActionCart = vi.fn();
const mockValidateAction = vi.fn();
const mockPreviewBulkImport = vi.fn();
const mockCreateBulkImportJob = vi.fn();
const mockGetActionJob = vi.fn();
const mockGetActionJobErrorsCsv = vi.fn();
const mockProposeEntityMerges = vi.fn();
const mockListDuplicateCandidates = vi.fn();
const mockFindDuplicateObjects = vi.fn();

vi.mock("./api", async (importOriginal) => {
  const actual = (await importOriginal()) as Record<string, unknown>;
  return {
    ...actual,
    getObject: (...args: unknown[]) => mockGetObject(...args),
    getWorkshopActionCart: (...args: unknown[]) => mockGetWorkshopActionCart(...args),
    saveWorkshopActionCart: (...args: unknown[]) => mockSaveWorkshopActionCart(...args),
    validateAction: (...args: unknown[]) => mockValidateAction(...args),
    previewBulkImport: (...args: unknown[]) => mockPreviewBulkImport(...args),
    createBulkImportJob: (...args: unknown[]) => mockCreateBulkImportJob(...args),
    getActionJob: (...args: unknown[]) => mockGetActionJob(...args),
    getActionJobErrorsCsv: (...args: unknown[]) => mockGetActionJobErrorsCsv(...args),
    proposeEntityMerges: (...args: unknown[]) => mockProposeEntityMerges(...args),
    listDuplicateCandidates: (...args: unknown[]) => mockListDuplicateCandidates(...args),
    findDuplicateObjects: (...args: unknown[]) => mockFindDuplicateObjects(...args),
    listEntityMerges: vi.fn().mockResolvedValue([]),
    listWorkshopSavedViews: vi.fn().mockResolvedValue([]),
    listScenarios: vi.fn().mockResolvedValue([]),
    searchObjects: vi.fn().mockResolvedValue({ data: [], nextPageToken: "" }),
    getLinkedObjects: vi.fn().mockResolvedValue({ data: [] }),
    aggregateObjects: vi.fn().mockResolvedValue({ groups: [] }),
  };
});

const session = {
  ontology: "ops_suite",
  token: "",
  actor: "alice",
  groups: "ops_leads",
  roles: "admin",
  branch: "main",
  scenarioId: "",
  orgId: "default",
};

const supplierType: ObjectType = {
  apiName: "Supplier",
  displayName: "Supplier",
  primaryKey: "id",
  titleProperty: "name",
  propertyOrder: ["id", "name"],
  properties: {
    id: { apiName: "id", displayName: "ID", type: { base: "string" }, required: true },
    name: { apiName: "name", displayName: "Name", type: { base: "string" }, required: true },
  },
  entityResolution: {
    enabled: true,
    threshold: 0.7,
    autoProposeThreshold: 0.92,
    matchFields: [{ property: "name", weight: 1, matcher: "trigram" }],
  },
};

const ontology: CompiledOntology = {
  apiName: "ops_suite",
  displayName: "Ops Suite",
  version: 1,
  checksum: "c1",
  objectTypes: { Supplier: supplierType },
  linkTypes: {},
  actionTypes: {
    createSupplier: {
      apiName: "createSupplier",
      displayName: "Create Supplier",
      paramOrder: ["id", "name"],
      parameters: {
        id: { name: "id", type: { kind: "primitive", primitive: { base: "string" } }, required: true },
        name: { name: "name", type: { kind: "primitive", primitive: { base: "string" } }, required: true },
      },
    },
  },
  functionTypes: {},
} as unknown as CompiledOntology;

describe("Collaborative Action Cart, VW019 URL Variable Sync, Async 100k Import, MDM Auto-Propose & Saga Badges", () => {
  beforeEach(() => {
    vi.clearAllMocks();
    window.history.replaceState(null, "", "/?page=workshop&ontology=ops_suite&region=EMEA&sup_pk=SUP-9");
    mockGetObject.mockResolvedValue({
      rid: "ri.obj.SUP-9",
      type: "Supplier",
      pk: "SUP-9",
      version: 1,
      properties: { id: "SUP-9", name: "Acme EMEA" },
    });
    mockValidateAction.mockResolvedValue({ status: "VALID" });
    mockGetWorkshopActionCart.mockResolvedValue({
      cart: {
        id: "cart_shared_1",
        ontology: "ops_suite",
        branch: "main",
        appApiName: "deepLinkApp",
        scenarioId: "",
        ownerId: "alice",
        collaborators: ["bob"],
        items: [
          {
            id: "i1",
            actionType: "createSupplier",
            parameters: { id: "SUP-NEW", name: "Delta Parts" },
            addedBy: "bob",
          },
        ],
        version: 3,
      },
      sharedCarts: [
        { id: "cart_shared_1", ownerId: "alice", collaborators: ["bob"], itemCount: 1, version: 3 },
      ],
    });
    mockSaveWorkshopActionCart.mockRejectedValue(
      new ApiError(409, "CART_VERSION_CONFLICT", "cart changed concurrently"),
    );
    mockListDuplicateCandidates.mockResolvedValue({
      objectType: "Supplier",
      ontologyVersion: 1,
      status: "PENDING_REVIEW",
      candidates: [],
    });
    mockFindDuplicateObjects.mockResolvedValue({
      objectType: "Supplier",
      ontologyVersion: 1,
      threshold: 0.7,
      scannedObjects: 2,
      candidates: [],
    });
    mockProposeEntityMerges.mockResolvedValue({
      objectType: "Supplier",
      ontologyVersion: 1,
      threshold: 0.92,
      scenarioId: "scn_mdm_42",
      scenarioName: "MDM Merge Proposal (Supplier, 2 pairs)",
      scenarioStatus: "PENDING_APPROVAL",
      approvalId: "apr_mdm_42",
      stagedPairs: 2,
      pairs: [],
    });
  });

  afterEach(() => {
    cleanup();
    window.history.replaceState(null, "", "/");
  });

  it("hydrates VW019 syncToUrl scalar & selectedObject variables from URL and persists collaborative cart", async () => {
    const appSpec: WorkshopAppSpec = {
      apiName: "deepLinkApp",
      displayName: "Deep Link App",
      enableActionCart: true,
      variables: [
        { name: "regionVar", kind: "scalar", defaultValue: "APAC", syncToUrl: true, urlParam: "region" },
        { name: "activeSupplier", kind: "selectedObject", objectType: "Supplier", syncToUrl: true, urlParam: "sup_pk" },
      ],
      widgets: [
        {
          id: "md1",
          kind: "markdown_card",
          title: "Header",
          markdownTemplate: "Region: {{vars.regionVar}} | Supplier: {{vars.activeSupplier.name}}",
        },
        {
          id: "btns",
          kind: "button_group",
          title: "Actions",
          buttons: [
            {
              id: "setApac",
              label: "Switch APAC",
              events: [{ kind: "setVariable", targetVariable: "regionVar", value: "APAC" }],
            },
          ],
        },
      ],
    };

    render(
      <ToastProvider>
        <WorkshopAppRenderer ontology={ontology} session={session} appSpec={appSpec} syncUrl />
      </ToastProvider>,
    );

    await waitFor(() => {
      expect(mockGetObject).toHaveBeenCalledWith(expect.objectContaining({ ontology: "ops_suite" }), "Supplier", "SUP-9");
      expect(screen.getByText(/Region: EMEA/)).toBeTruthy();
      expect(screen.getByText(/Supplier: Acme EMEA/)).toBeTruthy();
    });

    // Copy deep link button is rendered for apps with syncToUrl variables.
    expect(screen.getByTestId("workshop-copy-deep-link")).toBeTruthy();

    // Mutating scalar variable syncs back to window.location.search while preserving page & ontology params.
    fireEvent.click(screen.getByText("Switch APAC"));
    await waitFor(() => {
      const sp = new URLSearchParams(window.location.search);
      expect(sp.get("region")).toBe("APAC");
      expect(sp.get("page")).toBe("workshop");
      expect(sp.get("ontology")).toBe("ops_suite");
    });

    // Hydrated persistent collaborative cart shows version v3 badge and collaborator panel.
    await waitFor(() => {
      expect(screen.getByTestId("workshop-action-cart-trigger").textContent).toContain("(1)");
    });
    fireEvent.click(screen.getByTestId("workshop-action-cart-trigger"));
    expect(await screen.findByTestId("action-cart-version-badge")).toBeTruthy();
    expect(screen.getByTestId("action-cart-collaborators-panel")).toBeTruthy();
  });

  it("auto-switches BulkImportWizardModal to async streaming job when totalRows > 10,000", async () => {
    mockPreviewBulkImport.mockResolvedValue({
      actionType: "createSupplier",
      filename: "big.csv",
      format: "csv",
      sheets: [],
      headerRow: 1,
      headers: ["id", "name"],
      suggestedMapping: { id: "id", name: "name" },
      appliedMapping: { id: "id", name: "name" },
      totalRows: 12500,
      validRows: 12498,
      invalidRows: 2,
      previewRows: [],
      rowErrors: [],
    });
    mockCreateBulkImportJob.mockResolvedValue({
      id: "ajob_big_1",
      ontology: "ops_suite",
      actionType: "createSupplier",
      actorId: "alice",
      mode: "CHUNKED",
      chunkSize: 500,
      status: "PARTIAL_FAILED",
      totalItems: 12500,
      processedItems: 12500,
      succeededItems: 12498,
      failedItems: 2,
      createdAt: "2026-12-31T00:00:00Z",
    });
    mockGetActionJobErrorsCsv.mockResolvedValue("id,name,_row_number,_error_code,_error_message\nBAD,,12,INVALID,missing\n");

    render(
      <ToastProvider>
        <BulkImportWizardModal open onClose={() => {}} ontology={ontology} session={session} />
      </ToastProvider>,
    );

    const fileInput = screen.getByTestId("bulk-import-file-input");
    fireEvent.change(fileInput, {
      target: { files: [new File(["id,name\nS1,Acme\n"], "big.csv", { type: "text/csv" })] },
    });
    fireEvent.click(screen.getByTestId("bulk-import-preview-btn"));

    await waitFor(() => {
      expect(mockPreviewBulkImport).toHaveBeenCalledWith(
        session,
        expect.any(File),
        expect.objectContaining({ async: true }),
      );
      expect(screen.getByTestId("bulk-import-preview-panel")).toBeTruthy();
    });

    fireEvent.click(screen.getByTestId("bulk-import-commit-btn"));
    await waitFor(() => {
      expect(mockCreateBulkImportJob).toHaveBeenCalledWith(
        session,
        "createSupplier",
        expect.any(File),
        expect.objectContaining({ chunkSize: 500 }),
      );
      expect(screen.getByTestId("bulk-import-async-job-card")).toBeTruthy();
      expect(screen.getByTestId("bulk-import-reupload-fixed-btn")).toBeTruthy();
    });
  });

  it("triggers MDM high-confidence auto-propose merges into a PENDING_APPROVAL Scenario", async () => {
    render(
      <ToastProvider>
        <EntityResolutionDrawer
          open
          onClose={() => {}}
          session={session}
          objectType={supplierType}
          onChanged={() => {}}
        />
      </ToastProvider>,
    );

    fireEvent.click(screen.getByTestId("entity-resolution-tab-triage"));
    const btn = await screen.findByTestId("mdm-auto-propose-merges-btn");
    fireEvent.click(btn);

    await waitFor(() => {
      expect(mockProposeEntityMerges).toHaveBeenCalledWith(session, "Supplier", { minScore: 0.92 });
      const banner = screen.getByTestId("mdm-auto-propose-result");
      expect(banner.textContent).toContain("scn_mdm_42");
      expect(banner.textContent).toContain("apr_mdm_42");
    });
  });

  it("renders COMPENSATED and FAILED writeback saga statuses in WritebackStatusBadge", () => {
    const { rerender } = render(
      <WritebackStatusBadge
        status={{
          ontology: "ops_suite",
          objectType: "Supplier",
          pk: "SUP-1",
          overallStatus: "COMPENSATED",
          sinks: [{ sinkName: "webhook:erp", status: "COMPENSATED", lastOutboxId: 0, attempts: 1, updatedAt: "" }],
        }}
      />,
    );
    expect(screen.getByTestId("writeback-status-badge-COMPENSATED")).toBeTruthy();

    rerender(
      <WritebackStatusBadge
        status={{
          ontology: "ops_suite",
          objectType: "Supplier",
          pk: "SUP-1",
          overallStatus: "FAILED",
          sinks: [{ sinkName: "webhook:erp", status: "FAILED", lastOutboxId: 0, attempts: 1, updatedAt: "" }],
        }}
      />,
    );
    expect(screen.getByTestId("writeback-status-badge-FAILED")).toBeTruthy();
  });
});
