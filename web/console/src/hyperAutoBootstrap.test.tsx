import { cleanup, fireEvent, render, screen, waitFor } from "@testing-library/react";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import i18n from "./i18n";
import type { CompiledOntology, HyperAutoBootstrapResponse, HyperAutoDiscoveryReport } from "./types";

const mockDiscover = vi.fn();
const mockBootstrap = vi.fn();

vi.mock("./api", async (importOriginal) => {
  const actual = await importOriginal<typeof import("./api")>();
  return {
    ...actual,
    discoverConnectorMetadata: (...args: unknown[]) => mockDiscover(...args),
    bootstrapBranchHyperAuto: (...args: unknown[]) => mockBootstrap(...args),
  };
});

import { BranchHyperAutoModal } from "./components/BranchHyperAutoModal";

const mockSession = {
  ontology: "hyper_erp",
  actor: "alice",
  groups: "sys_admin",
  token: "",
  scenarioId: "",
  branch: "feat/erp-auto",
};

const mockOntology: CompiledOntology = {
  apiName: "hyper_erp",
  displayName: "Hyper ERP",
  version: 1,
  connectors: {
    erp_pg: { kind: "postgres" },
    lake_s3: { kind: "s3_parquet", bucket: "lake" },
  },
  objectTypes: {},
  linkTypes: {},
  actionTypes: {},
};

const sampleDiscovery: HyperAutoDiscoveryReport = {
  connector: "erp_pg",
  connectorKind: "postgres",
  truncated: false,
  maxTables: 200,
  tables: [
    {
      table: "erp.customers",
      schema: "erp",
      name: "customers",
      status: "READY",
      primaryKeyColumns: ["customer_id"],
      suggestedObjectType: "Customers",
      suggestedPrimaryKeyColumn: "customer_id",
      suggestedPrimaryKeyProperty: "customerId",
      suggestedTitleProperty: "displayName",
      suggestedTimestampColumn: "updated_at",
      columns: [
        {
          name: "customer_id",
          sourceType: "uuid",
          ontologyType: "uuid",
          nullable: false,
          isPrimaryKey: true,
          validKeyCandidate: true,
          suggestedProperty: "customerId",
        },
        {
          name: "display_name",
          sourceType: "varchar",
          ontologyType: "string",
          nullable: false,
          validKeyCandidate: true,
          suggestedProperty: "displayName",
        },
      ],
    },
    {
      table: "erp.order_items",
      schema: "erp",
      name: "order_items",
      status: "COMPOSITE_PK_REQUIRES_KEY_SELECTION",
      primaryKeyColumns: ["order_id", "line_no"],
      suggestedObjectType: "OrderItems",
      columns: [
        {
          name: "order_id",
          sourceType: "bigint",
          ontologyType: "long",
          nullable: false,
          isPrimaryKey: true,
          validKeyCandidate: true,
          suggestedProperty: "orderId",
        },
        {
          name: "line_uid",
          sourceType: "uuid",
          ontologyType: "uuid",
          nullable: false,
          validKeyCandidate: true,
          suggestedProperty: "lineUid",
        },
      ],
    },
  ],
  suggestedLinks: [
    {
      apiName: "orderItemsCustomers",
      fromObjectType: "OrderItems",
      fromApiName: "customers",
      toObjectType: "Customers",
      toApiName: "orderItems",
      foreignKeyColumn: "customer_id",
      foreignKeyProperty: "customerId",
      referencedTable: "erp.customers",
      referencedColumn: "customer_id",
    },
  ],
};

const samplePreview: HyperAutoBootstrapResponse = {
  ontology: "hyper_erp",
  branch: "feat/erp-auto",
  connector: "erp_pg",
  connectorKind: "postgres",
  dryRun: true,
  valid: true,
  addedObjectTypes: ["Customers", "OrderItems"],
  updatedObjectTypes: [],
  addedProperties: [],
  addedLinkTypes: ["orderItemsCustomers"],
  skippedTables: [],
  changedFiles: ["object-types/customers.yaml", "object-types/order-items.yaml", "link-types.yaml"],
  proposedFiles: [],
  unifiedDiff: "--- /dev/null\n+++ b/object-types/customers.yaml\n+objectType:\n+  apiName: Customers\n",
};

describe("BranchHyperAutoModal", () => {
  beforeEach(async () => {
    await i18n.changeLanguage("en-US");
    mockDiscover.mockReset();
    mockBootstrap.mockReset();
  });

  afterEach(() => {
    cleanup();
  });

  it("blocks preview until composite-PK table gets explicit key selection, then previews diff and applies", async () => {
    mockDiscover.mockResolvedValue(sampleDiscovery);
    mockBootstrap.mockImplementation(async (_cfg, _branch, req: { dryRun?: boolean }) => ({
      ...samplePreview,
      dryRun: Boolean(req.dryRun),
      savedVersion: req.dryRun ? undefined : 2,
    }));

    const onBootstrapped = vi.fn();
    const onClose = vi.fn();

    render(
      <BranchHyperAutoModal
        open
        onClose={onClose}
        session={mockSession}
        ontology={mockOntology}
        branch="feat/erp-auto"
        branchFiles={[]}
        onBootstrapped={onBootstrapped}
      />,
    );

    // Trigger metadata discovery.
    fireEvent.click(screen.getByTestId("hyperauto-discover-btn"));
    await waitFor(() => {
      expect(screen.getByTestId("hyperauto-table-row-erp.order_items")).toBeTruthy();
    });
    expect(mockDiscover).toHaveBeenCalledWith(mockSession, "erp_pg", expect.objectContaining({ branch: "feat/erp-auto" }));

    // Preview button must stay disabled while composite-PK table has no selectedPrimaryKey.
    const previewBtn = screen.getByTestId("hyperauto-preview-btn") as HTMLButtonElement;
    expect(previewBtn.disabled).toBe(true);

    // Explicitly select single-column primary key "line_uid".
    fireEvent.change(screen.getByTestId("hyperauto-pk-select-erp.order_items"), {
      target: { value: "line_uid" },
    });
    expect(previewBtn.disabled).toBe(false);

    // Run dry-run preview.
    fireEvent.click(previewBtn);
    await waitFor(() => {
      expect(screen.getByTestId("hyperauto-diff-preview")).toBeTruthy();
    });
    expect(mockBootstrap).toHaveBeenCalledWith(
      mockSession,
      "feat/erp-auto",
      expect.objectContaining({
        connector: "erp_pg",
        dryRun: true,
        tables: expect.arrayContaining([
          expect.objectContaining({ table: "erp.order_items", skip: false, selectedPrimaryKey: "line_uid" }),
        ]),
      }),
    );

    // Apply to draft branch.
    fireEvent.click(screen.getByTestId("hyperauto-apply-btn"));
    await waitFor(() => {
      expect(onBootstrapped).toHaveBeenCalledWith(expect.objectContaining({ savedVersion: 2 }));
      expect(onClose).toHaveBeenCalled();
    });
  });

  it("allows skipping composite-PK table to unblock dry-run preview", async () => {
    mockDiscover.mockResolvedValue(sampleDiscovery);
    mockBootstrap.mockResolvedValue({ ...samplePreview, addedObjectTypes: ["Customers"], skippedTables: ["erp.order_items"] });

    render(
      <BranchHyperAutoModal
        open
        onClose={() => undefined}
        session={mockSession}
        ontology={mockOntology}
        branch="feat/erp-auto"
        branchFiles={[]}
        onBootstrapped={() => undefined}
      />,
    );

    fireEvent.click(screen.getByTestId("hyperauto-discover-btn"));
    await waitFor(() => {
      expect(screen.getByTestId("hyperauto-skip-erp.order_items")).toBeTruthy();
    });
    const previewBtn = screen.getByTestId("hyperauto-preview-btn") as HTMLButtonElement;
    expect(previewBtn.disabled).toBe(true);

    fireEvent.click(screen.getByTestId("hyperauto-skip-erp.order_items"));
    expect(previewBtn.disabled).toBe(false);
  });
});
