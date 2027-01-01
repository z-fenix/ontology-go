import { fireEvent, render, screen, waitFor } from "@testing-library/react";
import { beforeEach, describe, expect, it, vi } from "vitest";
import { I18nextProvider } from "react-i18next";
import i18n from "./i18n";
import { ThemeProvider, ToastProvider } from "./design-system";
import { ModernToastProvider } from "./primitives";
import { BranchProtectionPanel } from "./components/BranchProtectionPanel";
import { ProposalWorkbench } from "./components/ProposalWorkbench";
import { DeveloperConsoleView } from "./modules/DeveloperConsoleView";
import { BusinessPortalShell } from "./workspace/BusinessPortalShell";
import { SandboxedCustomIframeWidget, ScenarioMatrixWidget } from "./views/WorkshopMatrixAndIframeWidgets";
import type { CompiledOntology, PortalMeResponse, ProposalDetail, WorkshopAppSpec } from "./types";
import type { SessionConfig } from "./api";

const mockApi = vi.hoisted(() => ({
  getBranchProtection: vi.fn(),
  updateBranchProtection: vi.fn(),
  getOntologyGitOpsConfig: vi.fn(),
  putOntologyGitOpsConfig: vi.fn(),
  listProposals: vi.fn(),
  getProposalDetail: vi.fn(),
  previewOntologyMigrations: vi.fn(),
  aggregateObjects: vi.fn(),
  transitionScenario: vi.fn(),
  applyAction: vi.fn(),
  searchObjects: vi.fn(),
  listBranches: vi.fn(),
  listSDKApps: vi.fn(),
  searchPortalAssets: vi.fn(),
  getQuiverBoard: vi.fn(),
  getCompiledOntology: vi.fn(),
  getWorkshopApp: vi.fn(),
  renderLiveReport: vi.fn(),
  exportLiveReportPDF: vi.fn(),
  downloadLiveReportSnapshot: vi.fn(),
  createPortalWorkspace: vi.fn(),
  isForbidden: vi.fn(() => false),
}));

vi.mock("./api", async (importOriginal) => {
  const actual = await importOriginal<typeof import("./api")>();
  return {
    ...actual,
    ...mockApi,
  };
});

const baseSession: SessionConfig = {
  ontology: "supply_chain",
  actor: "alice",
  groups: "platform_admin",
  branch: "main",
  scenarioId: "",
  token: "test-token",
};

const sampleOntology: CompiledOntology = {
  apiName: "supply_chain",
  displayName: "Supply Chain",
  version: 5,
  objectTypes: {
    WorkOrder: {
      apiName: "WorkOrder",
      displayName: "Work Order",
      primaryKey: "id",
      titleProperty: "title",
      properties: {
        id: { apiName: "id", type: { base: "string" }, required: true },
        title: { apiName: "title", type: { base: "string" } },
        cost: { apiName: "cost", type: { base: "double" } },
      },
      propertyOrder: ["id", "title", "cost"],
    },
  },
  interfaceTypes: {},
  linkTypes: {},
  actionTypes: {
    updateCost: {
      apiName: "updateCost",
      displayName: "Update Cost",
      parameters: {},
      parameterOrder: [],
    },
  },
  functionTypes: {},
  agentTypes: {},
  workshopApps: {},
  objectViews: {},
} as unknown as CompiledOntology;

function renderWithProviders(ui: React.ReactNode) {
  return render(
    <I18nextProvider i18n={i18n}>
      <ThemeProvider>
        <ToastProvider>
          <ModernToastProvider>{ui}</ModernToastProvider>
        </ToastProvider>
      </ThemeProvider>
    </I18nextProvider>,
  );
}

describe("Proposal Gate 10, Migration Preview, GitOps, Workshop Matrix/Iframe & Carbon Portal", () => {
  beforeEach(async () => {
    vi.clearAllMocks();
    await i18n.changeLanguage("en-US");
  });

  it("renders BranchProtectionPanel Gate #10 selector and GitOps webhook config card and saves both", async () => {
    mockApi.getBranchProtection.mockResolvedValue({
      ontology: "supply_chain",
      mode: "PROTECTED",
      minApprovals: 1,
      minApprovalsForBreaking: 2,
      requireBreakingAck: true,
      disallowSelfApproval: true,
      dismissStaleApprovals: true,
      persistedAssetGateMode: "BLOCK",
      contributorGroups: [],
      reviewerGroups: [],
      mergerGroups: [],
      bypassGroups: [],
    });
    mockApi.getOntologyGitOpsConfig.mockResolvedValue({
      ontology: "supply_chain",
      enabled: true,
      provider: "GITHUB",
      webhookSecretRef: "vault://gitops/secret",
      statusCallbackUrl: "http://mock-mro:1080/status",
      autoCreateProposal: true,
    });
    mockApi.putOntologyGitOpsConfig.mockResolvedValue({
      ontology: "supply_chain",
      enabled: true,
      provider: "GITHUB",
      webhookSecretRef: "vault://gitops/secret",
      statusCallbackUrl: "http://mock-mro:1080/status",
      autoCreateProposal: true,
    });

    renderWithProviders(<BranchProtectionPanel session={baseSession} />);

    await waitFor(() => {
      expect(screen.getByTestId("protection-persisted-asset-gate-mode")).toBeTruthy();
      expect(screen.getByTestId("gitops-webhook-config-card")).toBeTruthy();
    });

    fireEvent.click(screen.getByTestId("gitops-save-btn"));
    await waitFor(() => {
      expect(mockApi.putOntologyGitOpsConfig).toHaveBeenCalledTimes(1);
    });
  });

  it("renders Gate 10 persisted_asset_compatibility broken assets and zero-side-effect Migration Preview table", async () => {
    const detail: ProposalDetail = {
      proposal: {
        id: "prop_10",
        number: 10,
        ontology: "supply_chain",
        title: "Refactor cost column",
        sourceBranch: "feat-cost-norm",
        targetBranch: "main",
        baseMainVersion: 5,
        sourceHeadVersion: 1,
        status: "IN_REVIEW",
        authorId: "alice",
        createdAt: "2027-01-01T00:00:00Z",
        updatedAt: "2027-01-01T00:00:00Z",
      },
      protection: {
        ontology: "supply_chain",
        mode: "PROTECTED",
        minApprovals: 1,
        minApprovalsForBreaking: 2,
        requireBreakingAck: true,
        disallowSelfApproval: true,
        dismissStaleApprovals: true,
        persistedAssetGateMode: "BLOCK",
        contributorGroups: [],
        reviewerGroups: [],
        mergerGroups: [],
        bypassGroups: [],
      },
      checks: [
        {
          name: "persisted_asset_compatibility",
          status: "FAIL",
          summary: "1 persisted asset breakage",
          details: {
            mode: "BLOCK",
            brokenCount: 1,
            brokenAssets: [
              {
                assetKind: "LIVE_REPORT",
                assetId: "rpt_ops",
                assetName: "Daily Cost Report",
                reference: "section:s1.field",
                reason: "referenced property WorkOrder.legacyCost was removed in candidate branch",
              },
            ],
          },
        },
      ],
      reviews: [],
      comments: [],
      approvalsCount: 0,
      requiredApprovals: 1,
      staleApprovalsCount: 0,
      hasBreakingChanges: true,
      canMerge: false,
      blockingReasons: ["persisted_asset_compatibility_failed"],
    } as unknown as ProposalDetail;

    mockApi.listProposals.mockResolvedValue([detail.proposal]);
    mockApi.getProposalDetail.mockResolvedValue(detail);
    mockApi.previewOntologyMigrations.mockResolvedValue({
      ontology: "supply_chain",
      proposalId: "prop_10",
      baseVersion: 5,
      sampleLimit: 20,
      zeroSideEffects: true,
      steps: [
        {
          key: "transformProperty:WorkOrder.cost",
          type: "transformProperty",
          objectType: "WorkOrder",
          property: "cost",
          sampledRows: 2,
          changedRows: 2,
          errorRows: 0,
          samples: [
            { pk: "WO-1", before: 100, after: 110 },
            { pk: "WO-2", before: 200, after: 220 },
          ],
        },
      ],
    });

    renderWithProviders(<ProposalWorkbench session={baseSession} branches={[]} />);

    await waitFor(() => {
      expect(screen.getByTestId("proposal-persisted-asset-impact-panel")).toBeTruthy();
      expect(screen.getByText(/Daily Cost Report/)).toBeTruthy();
    });

    fireEvent.click(screen.getByTestId("proposal-preview-migrations-btn"));
    await waitFor(() => {
      expect(screen.getByTestId("migration-preview-table")).toBeTruthy();
      expect(screen.getByText("WO-1")).toBeTruthy();
      expect(screen.getByText("110")).toBeTruthy();
    });
  });

  it("evaluates ScenarioMatrixWidget weighted scores and submits best feasible scenario", async () => {
    mockApi.aggregateObjects.mockImplementation(async (cfg: SessionConfig) => {
      if (cfg.scenarioId === "sc_fast") {
        return { groups: [{ group: {}, metrics: { totalCost: 85000, orderCount: 12 } }] };
      }
      if (cfg.scenarioId === "sc_over") {
        return { groups: [{ group: {}, metrics: { totalCost: 150000, orderCount: 15 } }] };
      }
      return { groups: [{ group: {}, metrics: { totalCost: 100000, orderCount: 10 } }] };
    });
    mockApi.transitionScenario.mockResolvedValue({ status: "PENDING_APPROVAL" });

    const appSpec: WorkshopAppSpec = {
      apiName: "opsMatrix",
      variables: [{ name: "orders", kind: "objectSet", objectType: "WorkOrder" }],
      widgets: [],
    };

    renderWithProviders(
      <ScenarioMatrixWidget
        ontology={sampleOntology}
        appSpec={appSpec}
        session={baseSession}
        title="Decision Matrix"
        refreshTick={0}
        scenarios={[
          { scenarioId: "sc_fast", name: "Fast Plan", status: "OPEN", ontology: "supply_chain", createdBy: "alice" } as never,
          { scenarioId: "sc_over", name: "Over Budget Plan", status: "OPEN", ontology: "supply_chain", createdBy: "alice" } as never,
        ]}
        widget={{
          id: "m1",
          kind: "scenario_matrix",
          scenarioMatrix: {
            objectSetVariable: "orders",
            maxScenarios: 4,
            allowSubmitBest: true,
            metrics: [
              { id: "totalCost", label: "Total Cost", op: "sum", field: "cost", direction: "minimize", weight: 0.7, constraintOp: "lte", constraintValue: 100000 },
              { id: "orderCount", label: "Orders", op: "count", direction: "maximize", weight: 0.3 },
            ],
          },
        }}
      />,
    );

    await waitFor(() => {
      expect(screen.getByTestId("workshop-scenario-matrix")).toBeTruthy();
      expect(screen.getByTestId("scenario-matrix-submit-best-btn")).toBeTruthy();
    });

    fireEvent.click(screen.getByTestId("scenario-matrix-submit-best-btn"));
    await waitFor(() => {
      expect(mockApi.transitionScenario).toHaveBeenCalledWith(baseSession, "sc_fast", "propose");
    });
  });

  it("enforces SandboxedCustomIframeWidget sandbox=allow-scripts and blocks unauthorized postMessage writes", async () => {
    const setVar = vi.fn();
    const appSpec: WorkshopAppSpec = { apiName: "pluginApp", variables: [], widgets: [] };

    renderWithProviders(
      <SandboxedCustomIframeWidget
        ontology={sampleOntology}
        appSpec={appSpec}
        session={baseSession}
        title="Sandboxed Plugin"
        variables={{ region: "CN-East" }}
        setVariable={setVar}
        refreshAll={vi.fn()}
        widget={{
          id: "p1",
          kind: "custom",
          customIframe: {
            iframeUrl: "https://plugins.internal.example/scheduler",
            height: 360,
            inputVariables: ["region"],
            writableVariables: ["region"],
            allowedActions: ["updateCost"],
          },
        }}
      />,
    );

    const container = screen.getByTestId("workshop-sandboxed-iframe");
    const iframe = container.querySelector("iframe");
    expect(iframe?.getAttribute("sandbox")).toBe("allow-scripts");
    expect(iframe?.getAttribute("referrerpolicy")).toBe("no-referrer");

    // Unauthorized variable write must be blocked.
    window.dispatchEvent(
      new MessageEvent("message", {
        data: { type: "ONTO_PLUGIN_REQUEST", requestId: "r1", op: "setVariable", payload: { name: "forbiddenVar", value: "hack" } },
      }),
    );
    await waitFor(() => {
      expect(screen.getByTestId("sandbox-iframe-blocked-notice")).toBeTruthy();
    });
    expect(setVar).not.toHaveBeenCalled();

    // Authorized variable write succeeds.
    window.dispatchEvent(
      new MessageEvent("message", {
        data: { type: "ONTO_PLUGIN_REQUEST", requestId: "r2", op: "setVariable", payload: { name: "region", value: "CN-West" } },
      }),
    );
    await waitFor(() => {
      expect(setVar).toHaveBeenCalledWith("region", "CN-West");
    });
  });

  it("renders DeveloperConsoleView Workshop Bridge SDK download button and Carbon Portal pinnedBoards + Cmd+K search", async () => {
    mockApi.listBranches.mockResolvedValue([]);
    mockApi.listSDKApps.mockResolvedValue([]);
    renderWithProviders(<DeveloperConsoleView session={baseSession} ontology={sampleOntology} />);
    expect(screen.getByTestId("download-workshop-bridge-sdk-btn")).toBeTruthy();

    await i18n.changeLanguage("zh-CN");
    mockApi.searchPortalAssets.mockResolvedValue({
      query: "KPI",
      hits: [
        { kind: "board", ontology: "supply_chain", resourceId: "qvb_ops", title: "Supply KPI Board" },
      ],
    });
    mockApi.getQuiverBoard.mockResolvedValue({
      boardId: "qvb_ops",
      ontology: "supply_chain",
      name: "Supply KPI Board",
      tags: [],
      visibility: "ORG",
      cards: [{ id: "c1", title: "Open Orders", kind: "metric", objectType: "WorkOrder", metricOp: "count" }],
      createdBy: "alice",
      createdAt: "2027-01-01T00:00:00Z",
      updatedAt: "2027-01-01T00:00:00Z",
    });

    const portalMe: PortalMeResponse = {
      orgId: "default",
      actor: "bob",
      isAdmin: false,
      defaultMode: "portal",
      canSwitchConsole: false,
      accessibleApps: [],
      accessibleAgents: [],
      workspaces: [
        {
          id: "pws_1",
          orgId: "default",
          slug: "ops-desk",
          displayName: "Ops Desk",
          icon: "layout-grid",
          targetRoles: [],
          targetGroups: ["supply-ops"],
          pinnedApps: [],
          pinnedReports: [],
          pinnedBoards: [{ ontology: "supply_chain", boardId: "qvb_ops", label: "Supply KPI Board" }],
          pinnedAgents: [],
          showInbox: true,
          allowConsoleSwitch: false,
          sortOrder: 0,
        },
      ],
    };

    renderWithProviders(
      <BusinessPortalShell
        session={baseSession}
        portalMe={portalMe}
        ontologies={[]}
        userDisplayName="Bob"
        unreadNotifications={0}
        recentNotifications={[]}
        notifyLiveConnected={true}
        onInboxChanged={vi.fn()}
        onOpenNotification={vi.fn()}
        onMarkAllNotificationsRead={vi.fn()}
        onSignOut={vi.fn()}
      />,
    );

    expect(screen.getByTestId("portal-pinned-boards")).toBeTruthy();
    fireEvent.click(screen.getByTestId("portal-cmdk-trigger"));
    await waitFor(() => {
      expect(screen.getByTestId("portal-cmdk-dialog")).toBeTruthy();
      expect(screen.getByTestId("portal-cmdk-hit-board-qvb_ops")).toBeTruthy();
    });

    fireEvent.click(screen.getByTestId("portal-cmdk-hit-board-qvb_ops"));
    await waitFor(() => {
      expect(screen.getByTestId("portal-embedded-board")).toBeTruthy();
      expect(screen.getByText("Open Orders")).toBeTruthy();
    });
  });
});
