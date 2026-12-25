import { cleanup, fireEvent, render, screen, waitFor } from "@testing-library/react";
import { afterEach, describe, expect, it, vi } from "vitest";
import { ToastProvider } from "./design-system";
import "./i18n";
import i18n from "./i18n";
import { BranchProtectionPanel } from "./components/BranchProtectionPanel";
import { ProposalWorkbench } from "./components/ProposalWorkbench";
import { DeveloperConsoleView } from "./modules/DeveloperConsoleView";
import type { CompiledOntology, ProposalDetail, SDKApplication } from "./types";

const SESSION = {
  ontology: "mro",
  actor: "alice",
  groups: "sys_admin",
  token: "",
  scenarioId: "",
  orgId: "default",
  branch: "main",
};

const ONTOLOGY: CompiledOntology = {
  apiName: "mro",
  displayName: "MRO",
  version: 7,
  objectTypes: {
    WorkOrder: {
      apiName: "WorkOrder",
      displayName: "WorkOrder",
      primaryKey: "id",
      propertyOrder: ["id", "title"],
      properties: {
        id: { apiName: "id", type: { base: "string" } },
        title: { apiName: "title", type: { base: "string" } },
      },
    },
  },
  linkTypes: {},
  actionTypes: {},
  functionTypes: {},
};

function makeApp(branch = "main"): SDKApplication {
  const isDraft = branch !== "main";
  return {
    id: "sdkapp_1",
    orgId: "default",
    ontology: "mro",
    apiName: "dispatch-portal",
    displayName: "Dispatch Portal",
    objectTypes: ["WorkOrder"],
    interfaces: [],
    linkTypes: [],
    actionTypes: [],
    functionTypes: [],
    latestSdkVersion: "1.2.0",
    branch,
    preReleaseVersion: isDraft ? "1.2.0-branch.feat-triage.v3" : undefined,
    createdBy: "alice",
    updatedBy: "alice",
    createdAt: "2026-12-25T00:00:00Z",
    updatedAt: "2026-12-25T00:00:00Z",
    ontologyVersion: isDraft ? 3 : 7,
    closure: {
      explicitObjectTypes: ["WorkOrder"],
      inferredObjectTypes: [],
      explicitInterfaces: [],
      inferredInterfaces: [],
      explicitLinkTypes: [],
      inferredLinkTypes: [],
      explicitActionTypes: [],
      explicitFunctionTypes: [],
    },
    drift: [],
    driftCount: 0,
  };
}

function makeSixGateProposalDetail(): ProposalDetail {
  return {
    proposal: {
      id: "prop_6gate_1",
      ontology: "mro",
      number: 12,
      title: "Drop legacyCode and tune triageWorkOrder",
      sourceBranch: "feat/triage",
      targetBranch: "main",
      sourceHeadVersion: 3,
      baseMainVersion: 7,
      status: "IN_REVIEW",
      promoteIcebergBranches: false,
      linkedIcebergDatasets: [],
      authorId: "dev_bob",
      createdAt: "2026-12-25T00:00:00Z",
      updatedAt: "2026-12-25T00:00:00Z",
    },
    protection: {
      ontology: "mro",
      mode: "PROTECTED",
      minApprovals: 1,
      minApprovalsForBreaking: 2,
      requireBreakingAck: true,
      disallowSelfApproval: true,
      dismissStaleApprovals: true,
      requireSdkCompat: true,
      evalGateMode: "replay",
      contributorGroups: ["developers"],
      reviewerGroups: ["architects"],
      mergerGroups: ["sys_admin"],
      bypassGroups: [],
    },
    checks: [
      { name: "compile_diagnostics", status: "PASS", summary: "ok" },
      { name: "merge_conflicts", status: "PASS", summary: "ok" },
      { name: "blast_radius", status: "WARN", summary: "breaking", details: { riskLevel: "HIGH" } },
      {
        name: "sdk_consumer_compatibility",
        status: "FAIL",
        summary: "1 / 1 impacted",
        details: {
          totalApps: 1,
          impactedCount: 1,
          requireSdkCompat: true,
          impactedApps: [
            {
              appId: "sdkapp_1",
              apiName: "dispatch-portal",
              latestSdkVersion: "1.2.0",
              issues: [{ kind: "DROPPED_PROPERTY", assetKind: "objectType", assetName: "WorkOrder", field: "legacyCode", message: "property WorkOrder.legacyCode removed" }],
            },
          ],
        },
      },
      {
        name: "aip_eval_regression",
        status: "FAIL",
        summary: "failed",
        details: {
          mode: "replay",
          matchedSuites: 1,
          failedSuites: 1,
          passRate: 0.5,
          avgScore: 0.5,
          runs: [
            {
              suiteId: "suite_1",
              suiteName: "mro-triage-regression",
              targetName: "triageWorkOrder",
              providerMode: "replay",
              status: "FAILED",
              passedCases: 1,
              totalCases: 2,
              passRate: 0.5,
              avgScore: 0.5,
            },
          ],
        },
      },
      { name: "approvals", status: "FAIL", summary: "0 / 2", details: { approvals: 0, required: 2 } },
    ],
    canMerge: false,
    blockingReasons: ["aip_eval_regression_failed", "approvals_required"],
    changeset: { changes: [] },
    reviews: [],
    comments: [],
    approvalsCount: 0,
    requiredApprovals: 2,
    staleApprovalsCount: 0,
    hasBreakingChanges: true,
  };
}

describe("Branch-scoped OSDK co-development & 6-gate Change Proposals", () => {
  afterEach(() => {
    cleanup();
    vi.restoreAllMocks();
  });

  it("switches DeveloperConsoleView to a draft branch, previews pre-release SemVer, and locks official releases to main", async () => {
    await i18n.changeLanguage("en-US");
    const fetchMock = vi.spyOn(globalThis, "fetch").mockImplementation(async (input) => {
      const url = typeof input === "string" ? input : input instanceof URL ? input.toString() : input.url;
      if (url.includes("/branches")) {
        return new Response(
          JSON.stringify({
            branches: [{ name: "feat/triage", baseVersion: 7, headVersion: 3, status: "OPEN", createdBy: "alice", createdAt: "2026-12-25T00:00:00Z" }],
          }),
          { status: 200 },
        );
      }
      if (url.includes("/sdkApps/sdkapp_1/generate")) {
        return new Response(
          JSON.stringify({
            lang: "react",
            branch: "feat/triage",
            isPreRelease: true,
            filename: "dispatch-portal-1.2.0-branch.feat-triage.v3-react.ts",
            contentType: "text/typescript",
            checksumSha256: "abcdef0123456789",
            ontologyVersion: 3,
            sdkVersion: "1.2.0-branch.feat-triage.v3",
            closure: makeApp("feat/triage").closure,
            drift: [],
            isBinary: false,
            code: `export const SDK_VERSION = "1.2.0-branch.feat-triage.v3";`,
          }),
          { status: 200 },
        );
      }
      if (url.includes("/sdkApps/sdkapp_1/releases")) {
        return new Response(JSON.stringify({ releases: [] }), { status: 200 });
      }
      if (url.includes("/sdkApps")) {
        const isDraft = url.includes("branch=feat%2Ftriage");
        return new Response(JSON.stringify({ applications: [makeApp(isDraft ? "feat/triage" : "main")] }), { status: 200 });
      }
      return new Response("{}", { status: 200 });
    });

    render(
      <ToastProvider>
        <DeveloperConsoleView session={SESSION} ontology={ONTOLOGY} />
      </ToastProvider>,
    );

    const branchSelect = (await screen.findByTestId("sdk-branch-select")) as HTMLSelectElement;
    await waitFor(() => expect(branchSelect.options.length).toBe(2));
    fireEvent.change(branchSelect, { target: { value: "feat/triage" } });

    expect((await screen.findByTestId("sdk-prerelease-badge")).textContent).toContain("1.2.0-branch.feat-triage.v3");

    fireEvent.click(screen.getByTestId("dev-tab-code"));
    expect((await screen.findByTestId("sdk-code-preview")).textContent).toContain("1.2.0-branch.feat-triage.v3");

    fireEvent.click(screen.getByTestId("dev-tab-releases"));
    expect(await screen.findByTestId("sdk-release-main-only-callout")).toBeTruthy();
    expect((screen.getByTestId("sdk-publish-release-btn") as HTMLButtonElement).disabled).toBe(true);
    expect(fetchMock).toHaveBeenCalled();
  });

  it("renders all 6 ProposalWorkbench gate cards, impacted OSDK drilldown, eval suite details, and BranchProtectionPanel controls", async () => {
    await i18n.changeLanguage("zh-CN");
    const detail = makeSixGateProposalDetail();
    let savedProtection: Record<string, unknown> | null = null;

    vi.spyOn(globalThis, "fetch").mockImplementation(async (input, init) => {
      const url = typeof input === "string" ? input : input instanceof URL ? input.toString() : input.url;
      const method = (init?.method || "GET").toUpperCase();
      if (url.endsWith("/proposals")) {
        return new Response(JSON.stringify({ proposals: [detail.proposal] }), { status: 200 });
      }
      if (url.includes("/proposals/prop_6gate_1")) {
        return new Response(JSON.stringify(detail), { status: 200 });
      }
      if (url.includes("/branch-protection") && method === "GET") {
        return new Response(JSON.stringify(detail.protection), { status: 200 });
      }
      if (url.includes("/branch-protection") && method === "PUT") {
        savedProtection = JSON.parse(String(init?.body || "{}"));
        return new Response(JSON.stringify({ ...detail.protection, ...savedProtection }), { status: 200 });
      }
      return new Response("{}", { status: 200 });
    });

    render(
      <ToastProvider>
        <ProposalWorkbench
          session={SESSION}
          branches={[{ ontology: "mro", name: "feat/triage", parentBranch: "main", baseVersion: 7, headVersion: 3, status: "OPEN", createdBy: "dev_bob", createdAt: "2026-12-25T00:00:00Z" }]}
        />
        <BranchProtectionPanel session={SESSION} />
      </ToastProvider>,
    );

    expect(await screen.findByTestId("proposal-check-sdk_consumer_compatibility")).toBeTruthy();
    expect(screen.getByTestId("proposal-check-aip_eval_regression")).toBeTruthy();
    expect(screen.getByTestId("proposal-sdk-impact-panel").textContent).toContain("dispatch-portal");
    expect(screen.getByTestId("proposal-eval-gate-details").textContent).toContain("mro-triage-regression");

    const sdkCompatCheckbox = (await screen.findByTestId("protection-require-sdk-compat")) as HTMLInputElement;
    expect(sdkCompatCheckbox.checked).toBe(true);
    fireEvent.click(sdkCompatCheckbox);
    fireEvent.click(screen.getByTestId("protection-save-btn"));

    await waitFor(() => expect(savedProtection?.requireSdkCompat).toBe(false));
  });
});
