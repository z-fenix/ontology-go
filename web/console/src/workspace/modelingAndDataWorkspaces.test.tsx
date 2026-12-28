import { cleanup, fireEvent, render, screen, waitFor } from "@testing-library/react";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import * as api from "../api";
import { BranchModelingCopilotModal } from "../components/BranchModelingCopilotModal";
import { ConsoleEditionProvider } from "../design-system";
import { setAppLocale } from "../i18n";
import { ModernToastProvider } from "../primitives";
import type { CompiledOntology } from "../types";
import { BranchGovernanceWorkspace } from "./BranchGovernanceWorkspace";
import { DataPipelinesWorkspace } from "./DataPipelinesWorkspace";
import { EcosystemWorkspace } from "./EcosystemWorkspace";
import { ModelingCatalogWorkspace } from "./ModelingCatalogWorkspace";

const SESSION = {
  actor: "alice",
  groups: "platform_admin",
  token: "tok",
  ontology: "supply_chain",
  scenarioId: "",
  branch: "main",
};

const ONTOLOGY = {
  apiName: "supply_chain",
  displayName: "Supply Chain",
  version: 4,
  objectTypes: {
    SupplyOrder: {
      apiName: "SupplyOrder",
      displayName: "供应订单",
      primaryKey: "orderId",
      properties: {},
      stateMachine: {
        property: "status",
        initial: "OPEN",
        terminalStates: ["CLOSED"],
        transitions: [{ from: ["OPEN"], to: "CLOSED", allowedActions: ["closeOrder"] }],
      },
    },
  },
  interfaceTypes: {
    SupplyNode: { apiName: "SupplyNode", displayName: "供应链节点", properties: {} },
  },
  linkTypes: {},
  actionTypes: {
    closeOrder: { apiName: "closeOrder", displayName: "关闭订单", parameters: {} },
  },
  functionTypes: {},
  workshopApps: {},
} as unknown as CompiledOntology;

beforeEach(() => {
  setAppLocale("zh-CN");
  vi.restoreAllMocks();
});

afterEach(() => {
  cleanup();
  setAppLocale("en-US");
  vi.restoreAllMocks();
});

describe("Modeling, Data Pipelines, and Ecosystem Workspaces", () => {
  it("hides non-LLM keyword replay mode in BranchModelingCopilotModal when edition is modern", () => {
    render(
      <ConsoleEditionProvider edition="modern">
        <BranchModelingCopilotModal
          open
          onClose={() => {}}
          session={SESSION}
          branch="feat/edit"
          onApplyToEditor={() => {}}
        />
      </ConsoleEditionProvider>,
    );
    const select = screen.getByTestId("studio-copilot-mode-select") as HTMLSelectElement;
    const values = Array.from(select.options).map((o) => o.value);
    expect(values).toEqual(["live"]);
  });

  it("renders LayeredLineage and Version Diff views inside ModelingCatalogWorkspace", async () => {
    vi.spyOn(api, "listVersions").mockResolvedValue([
      { ontology: "supply_chain", version: 4, gitCommit: "a", checksum: "x", status: "ACTIVE", publishedBy: "alice", publishedAt: "2026-12-28T00:00:00Z" },
      { ontology: "supply_chain", version: 3, gitCommit: "b", checksum: "y", status: "ARCHIVED", publishedBy: "alice", publishedAt: "2026-12-20T00:00:00Z" },
    ]);
    vi.spyOn(api, "diffVersions").mockResolvedValue({
      ontology: "supply_chain",
      baseVersion: 3,
      targetVersion: 4,
      changeset: {
        changes: [{ kind: "MODIFIED", path: "objectTypes.SupplyOrder.status", detail: "status narrowed", breaking: true }],
      },
    });

    render(<ModelingCatalogWorkspace session={SESSION} ontology={ONTOLOGY} onExploreType={() => {}} />);
    fireEvent.click(screen.getByText("分层血缘"));
    expect(screen.getByTestId("catalog-layered-lineage")).toBeTruthy();
    expect(screen.getByTestId("lineage-node-ot:SupplyOrder")).toBeTruthy();

    fireEvent.click(screen.getByText("版本差异"));
    await waitFor(() => {
      expect(screen.getByTestId("catalog-version-diff").textContent).toContain("破坏性结构变更");
    });
  });

  it("shows read-only main notice and standalone 720px destructive merge confirmation in BranchGovernanceWorkspace", () => {
    const { rerender } = render(
      <ModernToastProvider>
        <BranchGovernanceWorkspace
          session={SESSION}
          ontology={ONTOLOGY}
          onOntologyUpdated={() => {}}
          onSwitchGlobalBranch={() => {}}
        />
      </ModernToastProvider>,
    );
    expect(screen.getByTestId("main-branch-readonly-notice")).toBeTruthy();

    rerender(
      <ModernToastProvider>
        <BranchGovernanceWorkspace
          session={{ ...SESSION, branch: "feat/breaking" }}
          ontology={ONTOLOGY}
          onOntologyUpdated={() => {}}
          onSwitchGlobalBranch={() => {}}
        />
      </ModernToastProvider>,
    );
    fireEvent.click(screen.getByTestId("open-destructive-merge-btn"));
    expect(screen.getByTestId("destructive-merge-confirm-page")).toBeTruthy();
  });

  it("displays open health circuit breaker banner and single-run override drawer in DataPipelinesWorkspace", async () => {
    vi.spyOn(api, "listPipelineDefs").mockResolvedValue([
      { id: "pipe_1", name: "Orders Sync" } as never,
    ]);
    vi.spyOn(api, "listPipelineDAGRuns").mockResolvedValue([
      { id: "run_1", pipelineId: "pipe_1", status: "FAILED" } as never,
    ]);
    vi.spyOn(api, "getOntologyHealth").mockResolvedValue({
      ontology: "supply_chain",
      orgId: "default",
      overallStatus: "UNHEALTHY",
      circuitOpen: true,
      evaluatedAt: "2026-12-28T00:00:00Z",
      totalChecks: 1,
      healthyCount: 0,
      warningCount: 0,
      unhealthyCount: 1,
      objects: [],
      alerts: [],
    });

    render(
      <ModernToastProvider>
        <DataPipelinesWorkspace mode="pipeline-builder" session={SESSION} ontology={ONTOLOGY} />
      </ModernToastProvider>,
    );

    await waitFor(() => {
      expect(screen.getByTestId("health-circuit-open-banner")).toBeTruthy();
    });
    expect(screen.getByTestId("pipeline-latest-step-rail")).toBeTruthy();
    fireEvent.click(screen.getByTestId("open-circuit-override-btn"));
    expect(screen.getByTestId("circuit-override-justification")).toBeTruthy();
  });

  it("displays owner-only prompt template RBAC notice for standard users in EcosystemWorkspace", () => {
    render(
      <EcosystemWorkspace
        mode="developer-console"
        session={SESSION}
        ontology={ONTOLOGY}
        ontologies={[]}
        userGroups={["finance"]}
        userRoles={[]}
        onSwitchOntology={() => {}}
        onOntologyUpdated={() => {}}
      />,
    );
    expect(screen.getByTestId("prompt-template-rbac-notice")).toBeTruthy();
  });
});
