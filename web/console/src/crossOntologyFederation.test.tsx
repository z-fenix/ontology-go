import { fireEvent, render, screen, waitFor } from "@testing-library/react";
import { beforeEach, describe, expect, it, vi } from "vitest";
import i18n, { setAppLocale } from "./i18n";
import { ToastProvider } from "./design-system";
import type { CompiledOntology, FederationDependenciesResponse, ProposalDetail } from "./types";
import type { SessionConfig } from "./api";

vi.mock("@xyflow/react", async () => {
  const React = await import("react");
  return {
    ReactFlowProvider: ({ children }: { children: React.ReactNode }) => React.createElement("div", null, children),
    ReactFlow: ({ nodes = [], children }: { nodes?: Array<{ id: string; data?: { label?: React.ReactNode } }>; children?: React.ReactNode }) =>
      React.createElement(
        "div",
        { "data-testid": "mock-reactflow" },
        nodes.map((n) => React.createElement("div", { key: n.id, "data-node-id": n.id }, n.data?.label)),
        children,
      ),
    Background: () => null,
    Controls: () => null,
    MiniMap: () => null,
    useReactFlow: () => ({ fitView: vi.fn() }),
    MarkerType: { ArrowClosed: "arrowclosed" },
    Position: { Left: "left", Right: "right", Top: "top", Bottom: "bottom" },
  };
});

const mockGetFederationDependencies = vi.fn<() => Promise<FederationDependenciesResponse>>();
const mockSearchObjects = vi.fn();
const mockSearchInterface = vi.fn();
const mockAggregateInterface = vi.fn();
const mockSearchObjectSet = vi.fn();
const mockGetObject = vi.fn();
const mockGetLinkedObjects = vi.fn();
const mockListProposals = vi.fn();
const mockGetProposalDetail = vi.fn<() => Promise<ProposalDetail>>();

vi.mock("./api", async (importOriginal) => {
  const actual = await importOriginal<typeof import("./api")>();
  return {
    ...actual,
    listVersions: () => Promise.resolve([]),
    listBranches: () => Promise.resolve([]),
    listMigrations: () => Promise.resolve([]),
    listCodeRules: () => Promise.resolve({ codeRules: [], watermarks: [] }),
    getFederationDependencies: () => mockGetFederationDependencies(),
    searchObjects: (...args: unknown[]) => mockSearchObjects(...args),
    searchInterface: (...args: unknown[]) => mockSearchInterface(...args),
    aggregateInterface: (...args: unknown[]) => mockAggregateInterface(...args),
    searchObjectSet: (...args: unknown[]) => mockSearchObjectSet(...args),
    getObject: (...args: unknown[]) => mockGetObject(...args),
    getLinkedObjects: (...args: unknown[]) => mockGetLinkedObjects(...args),
    listSavedObjectSets: () => Promise.resolve({ data: [] }),
    listProposals: (...args: unknown[]) => mockListProposals(...args),
    getProposalDetail: () => mockGetProposalDetail(),
  };
});

import { OntologyManagerView } from "./modules/OntologyManagerView";
import { ObjectExplorerView } from "./modules/ObjectExplorerView";
import { ProposalWorkbench } from "./components/ProposalWorkbench";

const session: SessionConfig = {
  ontology: "supply_ops",
  actor: "alice",
  groups: "sys_admin",
  token: "test-token",
  branch: "main",
  scenarioId: "",
};

const opsOntology: CompiledOntology = {
  apiName: "supply_ops",
  displayName: "Supply Ops",
  version: 2,
  imports: [{ alias: "core", ontology: "enterprise_core", minVersion: 1 }],
  exports: { objectTypes: ["Warehouse"], interfaceTypes: ["CostBearing"] },
  interfaceTypes: {
    CostBearing: {
      apiName: "CostBearing",
      displayName: "Cost Bearing",
      propertyOrder: ["costCenterId"],
      properties: {
        costCenterId: { apiName: "costCenterId", type: { base: "string" }, required: true },
      },
    },
  },
  importedObjectTypes: {
    "enterprise_core.CostCenter": {
      ontology: "enterprise_core",
      alias: "core",
      apiName: "CostCenter",
      displayName: "Cost Center",
      primaryKey: "id",
      titleProperty: "name",
      propertyOrder: ["id", "name"],
      properties: {
        id: { apiName: "id", type: { base: "string" }, required: true },
        name: { apiName: "name", type: { base: "string" }, required: true },
      },
    },
  },
  objectTypes: {
    Warehouse: {
      apiName: "Warehouse",
      displayName: "Warehouse",
      primaryKey: "id",
      titleProperty: "name",
      propertyOrder: ["id", "name", "costCenterId"],
      properties: {
        id: { apiName: "id", type: { base: "string" }, required: true },
        name: { apiName: "name", type: { base: "string" }, required: true },
        costCenterId: { apiName: "costCenterId", type: { base: "string" } },
      },
    },
  },
  linkTypes: {
    warehouseCostCenter: {
      apiName: "warehouseCostCenter",
      displayName: "Warehouse Cost Center",
      targetOntology: "enterprise_core",
      from: { objectType: "Warehouse", apiName: "costCenter", cardinality: "ONE" },
      to: { objectType: "CostCenter", apiName: "", cardinality: "MANY" },
      foreignKey: { on: "Warehouse", property: "costCenterId" },
    },
  },
  actionTypes: {},
};

describe("Cross-Ontology Federation Console UI", () => {
  beforeEach(() => {
    vi.clearAllMocks();
    setAppLocale("zh-CN");
    void i18n.changeLanguage("zh-CN");
    mockGetFederationDependencies.mockResolvedValue({
      ontology: "supply_ops",
      version: 2,
      exports: { objectTypes: ["Warehouse"] },
      imports: [{ alias: "core", ontology: "enterprise_core", minVersion: 1 }],
      upstreamProviders: [
        {
          consumerOntology: "supply_ops",
          consumerVersion: 2,
          providerOntology: "enterprise_core",
          alias: "core",
          minVersion: 1,
          referencedAssets: { objectTypes: ["CostCenter"] },
        },
      ],
      downstreamConsumers: [
        {
          consumerOntology: "fleet_billing",
          consumerVersion: 1,
          providerOntology: "supply_ops",
          alias: "ops",
          minVersion: 1,
          referencedAssets: { objectTypes: ["Warehouse"] },
        },
      ],
    });
  });

  it("renders Federation panel and federated node in OntologyManagerView / OntologyTopologyGraph", async () => {
    render(
      <ToastProvider>
        <OntologyManagerView ontology={opsOntology} session={session} />
      </ToastProvider>,
    );

    // Contract view shows federated link badge on Warehouse related links.
    expect(await screen.findByTestId("federated-link-badge-warehouseCostCenter")).toBeTruthy();

    // Switch to Federation tab and verify exports, imports, upstream, and downstream cards.
    fireEvent.click(screen.getByTestId("ontology-view-federation"));
    await waitFor(() => {
      const panel = screen.getByTestId("ontology-federation-panel");
      expect(panel.textContent).toContain("enterprise_core");
      expect(panel.textContent).toContain("CostCenter");
      expect(panel.textContent).toContain("fleet_billing");
    });

    // Switch to ER Topology view and confirm federated target node renders distinctly.
    fireEvent.click(screen.getByTestId("ontology-view-er"));
    const fedNode = await screen.findByTestId("federated-node-enterprise_core-CostCenter");
    expect(fedNode.textContent).toContain("enterprise_core.CostCenter");
  });

  it("renders federated link badge and cross-ontology jump button in ObjectExplorerView Links drawer", async () => {
    const whObj = {
      type: "Warehouse",
      pk: "WH-1",
      rid: "ri.supply_ops.Warehouse.WH-1",
      version: 1,
      properties: { id: "WH-1", name: "Shanghai Hub", costCenterId: "CC-1001" },
    };
    mockSearchObjects.mockResolvedValue({
      data: [whObj],
      ontologyVersion: 2,
    });
    mockGetObject.mockResolvedValue(whObj);
    mockGetLinkedObjects.mockResolvedValue({
      data: [
        {
          ontology: "enterprise_core",
          type: "CostCenter",
          pk: "CC-1001",
          rid: "ri.enterprise_core.CostCenter.CC-1001",
          version: 3,
          properties: { id: "CC-1001", name: "APAC Ops" },
        },
      ],
      ontologyVersion: 2,
    });
    const onJump = vi.fn();

    render(
      <ToastProvider>
        <ObjectExplorerView
          ontology={opsOntology}
          session={session}
          initialObjectType="Warehouse"
          initialFocusObject={{ type: "Warehouse", pk: "WH-1", tab: "links" }}
          onJumpToFederatedObject={onJump}
        />
      </ToastProvider>,
    );

    expect(await screen.findByTestId("federated-link-badge-costCenter")).toBeTruthy();
    const jumpBtn = await screen.findByTestId("federated-open-enterprise_core-CC-1001");
    fireEvent.click(jumpBtn);
    expect(onJump).toHaveBeenCalledWith("enterprise_core", "CostCenter", "CC-1001");
  });

  it("renders Gate 7 cross_ontology_consumers and impacted downstream consumer breakdown in zh-CN and en-US", async () => {
    const proposal = {
      id: "prop-fed-1",
      ontology: "enterprise_core",
      number: 7,
      title: "Unexport CostCenter",
      sourceBranch: "feat/unexport",
      targetBranch: "main",
      sourceHeadVersion: 1,
      baseMainVersion: 3,
      status: "IN_REVIEW" as const,
      promoteIcebergBranches: false,
      linkedIcebergDatasets: [],
      authorId: "alice",
      createdAt: "2026-12-27T00:00:00Z",
      updatedAt: "2026-12-27T00:00:00Z",
    };
    mockListProposals.mockResolvedValue([proposal]);
    mockGetProposalDetail.mockResolvedValue({
      proposal,
      protection: {
        ontology: "enterprise_core",
        mode: "PROTECTED",
        minApprovals: 1,
        minApprovalsForBreaking: 1,
        requireBreakingAck: true,
        disallowSelfApproval: false,
        dismissStaleApprovals: false,
        contributorGroups: [],
        reviewerGroups: [],
        mergerGroups: [],
        bypassGroups: [],
      },
      checks: [
        { name: "compile_diagnostics", status: "PASS", summary: "ok" },
        { name: "merge_conflicts", status: "PASS", summary: "ok" },
        { name: "blast_radius", status: "PASS", summary: "ok" },
        { name: "sdk_consumer_compatibility", status: "PASS", summary: "ok", details: { totalApps: 0, impactedCount: 0 } },
        { name: "aip_eval_regression", status: "PASS", summary: "ok", details: { skipped: true } },
        {
          name: "cross_ontology_consumers",
          status: "FAIL",
          summary: "1 / 1 downstream ontology consumer(s) broken by exported contract changes",
          details: {
            totalConsumers: 1,
            impactedCount: 1,
            impactedConsumers: [
              {
                consumerOntology: "supply_ops",
                consumerVersion: 2,
                alias: "core",
                minVersion: 1,
                reasons: ['objectType "CostCenter" removed from exports'],
              },
            ],
          },
        },
        { name: "approvals", status: "PASS", summary: "ok", details: { approvals: 1, required: 1 } },
      ],
      reviews: [],
      comments: [],
      conflicts: [],
      changeset: { changes: [] },
      canMerge: false,
      blockingReasons: ["cross_ontology_consumers_broken"],
      requiredApprovals: 1,
      approvalsCount: 1,
      staleApprovalsCount: 0,
      hasBreakingChanges: false,
    });

    const { rerender } = render(
      <ToastProvider>
        <ProposalWorkbench session={{ ...session, ontology: "enterprise_core" }} branches={[]} />
      </ToastProvider>,
    );

    const gate7 = await screen.findByTestId("proposal-check-cross_ontology_consumers");
    expect(gate7.textContent).toContain("跨本体下游依赖契约保护");
    const impactPanel = await screen.findByTestId("proposal-federation-impact-panel");
    expect(impactPanel.textContent).toContain("supply_ops");
    expect(impactPanel.textContent).toContain('objectType "CostCenter" removed from exports');

    // Switch to en-US and verify pure English labels.
    setAppLocale("en-US");
    await i18n.changeLanguage("en-US");
    rerender(
      <ToastProvider>
        <ProposalWorkbench session={{ ...session, ontology: "enterprise_core" }} branches={[]} />
      </ToastProvider>,
    );
    await waitFor(() => {
      expect(screen.getByTestId("proposal-check-cross_ontology_consumers").textContent).toContain("Cross-Ontology Consumer Protection");
      expect(screen.getByTestId("proposal-federation-impact-panel").textContent).toContain("Impacted Downstream Ontologies (1)");
    });
  });

  it("renders reverse links, interface implementations, derived deps, and runs Federated Polymorphic Interface Explorer bilingually", async () => {
    mockGetFederationDependencies.mockResolvedValue({
      ontology: "supply_ops",
      version: 2,
      exports: { objectTypes: ["Warehouse"], interfaceTypes: ["CostBearing"] },
      imports: [{ alias: "core", ontology: "enterprise_core", minVersion: 1 }],
      upstreamProviders: [
        {
          consumerOntology: "supply_ops",
          consumerVersion: 2,
          providerOntology: "enterprise_core",
          alias: "core",
          minVersion: 1,
          referencedAssets: {
            objectTypes: ["CostCenter"],
            derivedDependencies: [
              {
                localType: "Warehouse",
                localProperty: "costCenterName",
                localFkField: "costCenterId",
                linkName: "costCenter",
                targetOntology: "enterprise_core",
                targetType: "CostCenter",
                targetField: "name",
              },
            ],
          },
        },
      ],
      downstreamConsumers: [
        {
          consumerOntology: "fleet_billing",
          consumerVersion: 3,
          providerOntology: "supply_ops",
          alias: "ops",
          minVersion: 1,
          referencedAssets: {
            objectTypes: ["Warehouse"],
            interfaceTypes: ["CostBearing"],
            reverseLinks: [
              {
                linkType: "invoiceWarehouse",
                consumerOntology: "fleet_billing",
                consumerObjectType: "BillingInvoice",
                consumerNavName: "warehouse",
                fkProperty: "warehouseId",
                providerObjectType: "Warehouse",
                reverseNavName: "billingInvoices",
                cardinality: "MANY",
              },
            ],
            interfaceImplementations: { CostBearing: ["BillingInvoice"] },
          },
        },
      ],
    });
    mockSearchInterface.mockResolvedValue({
      data: [
        {
          ontology: "fleet_billing",
          type: "BillingInvoice",
          pk: "INV-900",
          rid: "ri.fleet_billing.BillingInvoice.INV-900",
          version: 1,
          properties: { costCenterId: "CC-1001" },
        },
      ],
      ontologyVersion: 2,
    });
    mockAggregateInterface.mockResolvedValue({
      groups: [{ metrics: { count: 1 } }],
      truncated: false,
      ontologyVersion: 2,
      visibility: "scatter",
    });

    const { rerender } = render(
      <ToastProvider>
        <OntologyManagerView ontology={opsOntology} session={session} />
      </ToastProvider>,
    );

    fireEvent.click(screen.getByTestId("ontology-view-federation"));
    expect(await screen.findByTestId("federation-downstream-reverse-links-fleet_billing")).toBeTruthy();
    expect(screen.getByTestId("federation-downstream-impls-fleet_billing").textContent).toContain("@CostBearing ← BillingInvoice");

    fireEvent.change(screen.getByTestId("federation-target-branch-input"), { target: { value: "fleet_billing=feat/v2" } });
    fireEvent.click(screen.getByTestId("federation-interface-run-btn"));

    await waitFor(() => {
      expect(mockSearchInterface).toHaveBeenCalledWith(
        session,
        "CostBearing",
        { pageSize: 20, includeFederated: true },
        { targetBranch: "fleet_billing=feat/v2" },
      );
      expect(screen.getByTestId("federation-poly-row-fleet_billing-BillingInvoice-INV-900")).toBeTruthy();
      expect(screen.getByTestId("federation-poly-matched-count").textContent).toContain("1");
    });

    // Switch to en-US and verify English headings with zero Chinese leakage.
    setAppLocale("en-US");
    await i18n.changeLanguage("en-US");
    rerender(
      <ToastProvider>
        <OntologyManagerView ontology={opsOntology} session={session} />
      </ToastProvider>,
    );
    await waitFor(() => {
      const polyCard = screen.getByTestId("federation-polymorphic-explorer");
      expect(polyCard.textContent).toContain("Federated Polymorphic Interface Explorer");
      expect(polyCard.textContent).not.toMatch(/[\u4e00-\u9fff]/);
    });
  });

  it("supports includeFederated toggle and reverse cross-ontology links in ObjectExplorerView", async () => {
    const whObj = {
      type: "Warehouse",
      pk: "WH-1",
      rid: "ri.supply_ops.Warehouse.WH-1",
      version: 1,
      properties: { id: "WH-1", name: "Shanghai Hub", costCenterId: "CC-1001" },
    };
    mockGetFederationDependencies.mockResolvedValue({
      ontology: "supply_ops",
      version: 2,
      exports: { objectTypes: ["Warehouse"], interfaceTypes: ["CostBearing"] },
      upstreamProviders: [],
      downstreamConsumers: [
        {
          consumerOntology: "fleet_billing",
          consumerVersion: 3,
          providerOntology: "supply_ops",
          alias: "ops",
          referencedAssets: {
            reverseLinks: [
              {
                linkType: "invoiceWarehouse",
                consumerOntology: "fleet_billing",
                consumerObjectType: "BillingInvoice",
                consumerNavName: "warehouse",
                fkProperty: "warehouseId",
                providerObjectType: "Warehouse",
                reverseNavName: "billingInvoices",
                cardinality: "MANY",
              },
            ],
          },
        },
      ],
    });
    mockSearchObjects.mockResolvedValue({ data: [whObj], ontologyVersion: 2 });
    mockGetObject.mockResolvedValue(whObj);
    mockSearchObjectSet.mockResolvedValue({ data: [whObj], ontologyVersion: 2 });
    mockSearchInterface.mockResolvedValue({
      data: [
        {
          ontology: "fleet_billing",
          type: "BillingInvoice",
          pk: "INV-900",
          rid: "ri.fleet_billing.BillingInvoice.INV-900",
          version: 1,
          properties: { costCenterId: "CC-1001" },
        },
      ],
      ontologyVersion: 2,
    });
    mockGetLinkedObjects.mockImplementation(async (_cfg: unknown, _t: unknown, _pk: unknown, linkSlug: string) => {
      if (linkSlug === "fleet_billing.billingInvoices") {
        return {
          data: [
            {
              ontology: "fleet_billing",
              type: "BillingInvoice",
              pk: "INV-900",
              rid: "ri.fleet_billing.BillingInvoice.INV-900",
              version: 1,
              properties: { costCenterId: "CC-1001" },
            },
          ],
          ontologyVersion: 2,
        };
      }
      return { data: [], ontologyVersion: 2 };
    });

    render(
      <ToastProvider>
        <ObjectExplorerView
          ontology={opsOntology}
          session={session}
          initialObjectType="Warehouse"
          initialFocusObject={{ type: "Warehouse", pk: "WH-1", tab: "links" }}
          onJumpToFederatedObject={vi.fn()}
        />
      </ToastProvider>,
    );

    // Reverse cross-ontology link card renders in Object 360° Links drawer.
    expect(await screen.findByTestId("federated-reverse-link-badge-fleet_billing-billingInvoices")).toBeTruthy();

    // Switch to Interface Explorer mode and toggle Include Federated.
    const modeBtns = screen.getByTestId("explorer-mode-switch").querySelectorAll("button");
    fireEvent.click(modeBtns[1]);
    const fedToggle = await screen.findByTestId("explorer-interface-include-federated");
    fireEvent.click(fedToggle);
    await waitFor(() => {
      expect(mockSearchInterface).toHaveBeenCalledWith(session, "CostBearing", {
        pageSize: 50,
        includeFederated: true,
      });
      expect(screen.getByTestId("explorer-iface-ont-fleet_billing-INV-900")).toBeTruthy();
    });
  });
});
