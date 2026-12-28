import { fireEvent, screen, waitFor } from "@testing-library/react";
import { describe, expect, it } from "vitest";
import { listPipelineDefs } from "./api";
import { BranchProtectionPanel } from "./components/BranchProtectionPanel";
import { ConflictResolverModal } from "./components/ConflictResolverModal";
import { enUS } from "./i18n/en-US";
import { zhCN } from "./i18n/zh-CN";
import { ModelStudioView } from "./modules/ModelStudioView";
import { startBackend } from "./testing/backend";
import { ontology, renderPage, session } from "./testing/fixtures";
import { EnvironmentRailShell } from "./workspace/EnvironmentRailShell";

function collectLeafEntries(obj: Record<string, unknown>, prefix = ""): Array<[string, string]> {
  const out: Array<[string, string]> = [];
  for (const [k, v] of Object.entries(obj)) {
    const path = prefix ? `${prefix}.${k}` : k;
    if (typeof v === "string") {
      out.push([path, v]);
    } else if (v && typeof v === "object") {
      out.push(...collectLeafEntries(v as Record<string, unknown>, path));
    }
  }
  return out;
}

describe("global branch governance console & bilingual purity", () => {
  it("keeps zh-CN and en-US governance/error dictionaries 100% symmetric with zero mixed-language leakage", () => {
    const zhGov = collectLeafEntries(zhCN.governance as unknown as Record<string, unknown>);
    const enGov = collectLeafEntries(enUS.governance as unknown as Record<string, unknown>);
    expect(zhGov.map(([k]) => k).sort()).toEqual(enGov.map(([k]) => k).sort());

    const zhErr = collectLeafEntries(zhCN.errors as unknown as Record<string, unknown>);
    const enErr = collectLeafEntries(enUS.errors as unknown as Record<string, unknown>);
    expect(zhErr.map(([k]) => k).sort()).toEqual(enErr.map(([k]) => k).sort());

    // en-US governance and error strings must never leak Chinese characters
    for (const [k, val] of [...enGov, ...enErr]) {
      expect(val, `en-US key ${k} contains CJK`).not.toMatch(/[\u4e00-\u9fff]/);
    }
    // zh-CN governance status/check/risk labels must be localized Chinese, not raw uppercase English enums
    for (const [k, val] of zhGov) {
      if (k.startsWith("status.") || k.startsWith("checkStatus.") || k.startsWith("risk.") || k.startsWith("decision.")) {
        expect(val, `zh-CN key ${k} should be localized Chinese`).toMatch(/[\u4e00-\u9fff]/);
      }
    }
  });

  it("propagates X-Onto-Branch from Global Branch Switcher and displays non-main context banner", async () => {
    let seenBranchHeader = "";
    startBackend({
      "GET /oms/api/v1/ontologies/fleet/pipelines": (req) => {
        seenBranchHeader = req.headers.get("X-Onto-Branch") || "";
        return { branch: seenBranchHeader || "main", pipelines: [] };
      },
    });

    await listPipelineDefs({ ...session, branch: "feat/risk-tier" });
    expect(seenBranchHeader).toBe("feat/risk-tier");

    let updatedBranch = "feat/risk-tier";
    renderPage(
      <EnvironmentRailShell
        activeModule="overview"
        onSelectModule={() => {}}
        session={{ ...session, branch: "feat/risk-tier" }}
        userDisplayName="Alice"
        userOrgId="default"
        userClearance="RESTRICTED"
        userMarkings={[]}
        userRoles={["platform_admin"]}
        userGroups={["sys_admin"]}
        ontologies={[{ apiName: "fleet", displayName: "Fleet", activeVersion: 1, createdAt: "2026-12-22T00:00:00Z" }]}
        scenarios={[]}
        savedObjectSets={[]}
        pendingApprovalsCount={0}
        unreadNotifications={0}
        recentNotifications={[]}
        notifyLiveConnected
        lastSyncedAt=""
        onRetryLoadOntology={() => {}}
        onRefreshNow={() => {}}
        onChangeOntology={() => {}}
        onReturnToMain={() => {
          updatedBranch = "main";
        }}
        onExitSandbox={() => {}}
        onOpenSearch={() => {}}
        onOpenNotification={() => {}}
        onMarkAllNotificationsRead={() => {}}
        onSignOut={() => {}}
      >
        <div>workspace-body</div>
      </EnvironmentRailShell>,
    );

    expect(await screen.findByTestId("environment-bar")).toBeTruthy();
    expect(screen.getByTestId("environment-bar").getAttribute("data-env-kind")).toBe("branch");
    expect(screen.getByTestId("env-status-indicator").textContent).toContain("feat/risk-tier");
    fireEvent.click(screen.getByTestId("env-return-main"));
    expect(updatedBranch).toBe("main");
  });

  it("drives ModelStudioView -> ProposalWorkbench review, breaking ack merge, and BranchProtectionPanel", async () => {
    let reviewedDecision = "";
    let mergedBody: Record<string, unknown> | null = null;
    let savedProtectionMode = "";

    const proposalRecord = {
      id: "pr_100",
      ontology: "fleet",
      number: 1,
      title: "Add risk tier and inspection pipeline",
      description: "Adds riskTier property and ingest_wo pipeline overlay",
      sourceBranch: "feat/risk-tier",
      targetBranch: "main",
      sourceHeadVersion: 2,
      baseMainVersion: 1,
      status: "IN_REVIEW",
      promoteIcebergBranches: false,
      linkedIcebergDatasets: ["wo_gold"],
      authorId: "dev_bob",
      createdAt: "2026-12-22T01:00:00Z",
      updatedAt: "2026-12-22T01:05:00Z",
    };

    const buildDetail = (status: string, approvalsCount: number) => ({
      proposal: { ...proposalRecord, status },
      protection: {
        ontology: "fleet",
        mode: "PROTECTED",
        minApprovals: 1,
        minApprovalsForBreaking: 1,
        requireBreakingAck: true,
        disallowSelfApproval: true,
        dismissStaleApprovals: true,
        contributorGroups: ["developers"],
        reviewerGroups: ["architects"],
        mergerGroups: ["sys_admin"],
        bypassGroups: [],
      },
      checks: [
        { name: "compile_diagnostics", status: "PASS", summary: "0 errors" },
        { name: "merge_conflicts", status: "PASS", summary: "Clean merge" },
        { name: "blast_radius", status: "WARN", summary: "1 breaking change" },
        { name: "approvals", status: approvalsCount >= 1 ? "PASS" : "FAIL", summary: `${approvalsCount}/1` },
      ],
      canMerge: approvalsCount >= 1,
      blockingReasons: approvalsCount >= 1 ? [] : ["Approvals required"],
      changeset: { changes: [{ kind: "drop_property", path: "objectTypes.WorkOrder.properties.legacy", breaking: true }] },
      globalDiff: {
        ontology: "fleet",
        branch: "feat/risk-tier",
        baseVersion: 1,
        headVersion: 2,
        mainVersion: 1,
        changeset: { changes: [{ kind: "drop_property", path: "objectTypes.WorkOrder.properties.legacy", breaking: true }] },
        pipelines: [{ assetKind: "PIPELINE", name: "ingest_wo", displayName: "Ingest WO", changeKind: "MODIFIED" }],
        runtimes: [],
        codeRules: [{ assetKind: "CODE_RULE", name: "wo_code", changeKind: "MODIFIED" }],
        linkedIcebergDatasets: ["wo_gold"],
      },
      impact: { riskLevel: "HIGH", breakingCount: 1, changes: [], impacted: [] },
      reviews:
        approvalsCount >= 1
          ? [
              {
                id: "rev_1",
                proposalId: "pr_100",
                branchHeadVersion: 2,
                reviewerId: "alice",
                decision: "APPROVE",
                body: "Verified migration",
                dismissed: false,
                stale: false,
                createdAt: "2026-12-22T01:10:00Z",
              },
            ]
          : [],
      comments: [],
      approvalsCount,
      requiredApprovals: 1,
      staleApprovalsCount: 0,
      hasBreakingChanges: true,
    });

    let approved = false;
    let merged = false;

    startBackend({
      "GET /oms/api/v1/ontologies/fleet/branches": () => ({
        branches: [
          {
            ontology: "fleet",
            name: "feat/risk-tier",
            parentBranch: "main",
            baseVersion: 1,
            headVersion: 2,
            status: "OPEN",
            createdBy: "dev_bob",
            createdAt: "2026-12-22T01:00:00Z",
          },
        ],
      }),
      "GET /oms/api/v1/ontologies/fleet/studio/audit": () => ({ entries: [] }),
      "GET /oms/api/v1/ontologies/fleet/branches/feat%2Frisk-tier/files": () => ({
        ontology: "fleet",
        branch: "feat/risk-tier",
        status: "OPEN",
        baseVersion: 1,
        headVersion: 2,
        files: [{ path: "ontology.yaml", content: "ontology:\n  apiName: fleet\n" }],
      }),
      "GET /oms/api/v1/ontologies/fleet/branches/feat%2Frisk-tier/global-diff": () => buildDetail("IN_REVIEW", 0).globalDiff,
      "GET /oms/api/v1/ontologies/fleet/proposals": () => ({
        proposals: [{ ...proposalRecord, status: merged ? "MERGED" : approved ? "APPROVED" : "IN_REVIEW" }],
      }),
      "GET /oms/api/v1/ontologies/fleet/proposals/pr_100": () =>
        buildDetail(merged ? "MERGED" : approved ? "APPROVED" : "IN_REVIEW", approved ? 1 : 0),
      "POST /oms/api/v1/ontologies/fleet/proposals/pr_100/reviews": (req) => {
        const body = req.body as { decision: string };
        reviewedDecision = body.decision;
        approved = true;
        return buildDetail("APPROVED", 1);
      },
      "POST /oms/api/v1/ontologies/fleet/proposals/pr_100/merge": (req) => {
        mergedBody = req.body as Record<string, unknown>;
        merged = true;
        return {
          proposal: { ...proposalRecord, status: "MERGED", mergedVersion: 2 },
          publish: { version: 2, status: "ACTIVE" },
          checkpointId: "chk_merge_01",
        };
      },
      "GET /oms/api/v1/ontologies/fleet/branch-protection": () => buildDetail("IN_REVIEW", 0).protection,
      "PUT /oms/api/v1/ontologies/fleet/branch-protection": (req) => {
        const body = req.body as { mode: string };
        savedProtectionMode = body.mode;
        return { ...buildDetail("IN_REVIEW", 0).protection, mode: body.mode };
      },
    });

    renderPage(<ModelStudioView ontology={ontology} session={session} />);

    // Switch to Change Proposals tab
    fireEvent.click(await screen.findByText(/变更提案评审台|Change Proposals/));
    expect(await screen.findByTestId("proposal-workbench")).toBeTruthy();
    expect(await screen.findByTestId("proposal-detail-card")).toBeTruthy();

    // Approve proposal
    fireEvent.click(screen.getByTestId("proposal-approve-btn"));
    await waitFor(() => expect(reviewedDecision).toBe("APPROVE"));

    // Click Merge -> opens breaking-change acknowledgement modal because hasBreakingChanges=true
    fireEvent.click(screen.getByTestId("proposal-merge-btn"));
    fireEvent.click(await screen.findByTestId("proposal-breaking-checkbox"));
    fireEvent.change(screen.getByTestId("proposal-breaking-justification"), {
      target: { value: "CHG-2026-88 verified migration" },
    });
    fireEvent.click(screen.getByTestId("proposal-breaking-confirm-btn"));
    await waitFor(() => {
      expect(mergedBody).toMatchObject({
        acknowledgeBreaking: true,
        justification: "CHG-2026-88 verified migration",
      });
    });

    // Switch to Branch Protection tab and save
    fireEvent.click(screen.getByText(/主干保护策略|Branch Protection/));
    expect(await screen.findByTestId("branch-protection-panel")).toBeTruthy();
    fireEvent.click(screen.getByTestId("protection-save-btn"));
    await waitFor(() => expect(savedProtectionMode).toBe("PROTECTED"));
  });

  it("resolves 3-way file conflicts in ConflictResolverModal and submits expectedMainVersion", async () => {
    let submittedPayload: Record<string, unknown> | null = null;
    startBackend({
      "GET /oms/api/v1/ontologies/fleet/branches/feat%2Fsync/files": () => ({
        ontology: "fleet",
        branch: "feat/sync",
        status: "OPEN",
        baseVersion: 1,
        headVersion: 2,
        files: [{ path: "wo.yaml", content: "branch-yaml" }],
      }),
      "POST /oms/api/v1/ontologies/fleet/branches/feat%2Fsync/resolve-conflicts": (req) => {
        submittedPayload = req.body as Record<string, unknown>;
        return { ontology: "fleet", branch: "feat/sync", mainVersion: 3, baseVersion: 3, headVersion: 4 };
      },
    });

    let resolvedCalled = false;
    renderPage(
      <ConflictResolverModal
        open={true}
        onClose={() => {}}
        session={session}
        branch="feat/sync"
        mainVersion={3}
        conflicts={[{ path: "wo.yaml", base: "base-yaml", ours: "main-yaml", theirs: "branch-yaml" }]}
        onResolved={() => {
          resolvedCalled = true;
        }}
      />,
    );

    expect(await screen.findByTestId("conflict-resolver-modal")).toBeTruthy();
    fireEvent.click(await screen.findByTestId("conflict-use-main-btn"));
    fireEvent.click(screen.getByTestId("conflict-resolver-commit-btn"));

    await waitFor(() => {
      expect(resolvedCalled).toBe(true);
      expect(submittedPayload).toMatchObject({
        expectedMainVersion: 3,
        files: [{ path: "wo.yaml", content: "main-yaml" }],
      });
    });
  });

  it("renders BranchProtectionPanel directly", async () => {
    startBackend({
      "GET /oms/api/v1/ontologies/fleet/branch-protection": () => ({
        ontology: "fleet",
        mode: "OPTIONAL",
        minApprovals: 1,
        minApprovalsForBreaking: 2,
        requireBreakingAck: true,
        disallowSelfApproval: true,
        dismissStaleApprovals: true,
        contributorGroups: [],
        reviewerGroups: [],
        mergerGroups: [],
        bypassGroups: [],
      }),
    });
    renderPage(<BranchProtectionPanel session={session} />);
    expect(await screen.findByTestId("branch-protection-panel")).toBeTruthy();
  });
});
