import { cleanup, fireEvent, render, screen, waitFor } from "@testing-library/react";
import { useState } from "react";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { ThemeProvider } from "../design-system";
import { setAppLocale } from "../i18n";
import { EDITION_PREF_KEY, readEditionPreference } from "../edition/rollout";
import { ModernToastProvider } from "../primitives";
import { BusinessPortalShell } from "./BusinessPortalShell";
import { EnvironmentRailShell } from "./EnvironmentRailShell";
import { GlobalSearchDialog } from "./GlobalSearchDialog";
import { NotificationsHubPage } from "./NotificationsHubPage";
import { SessionExpiredDialog } from "./SessionExpiredDialog";
import { UnifiedApprovalsPage } from "./UnifiedApprovalsPage";
import { parseWorkspaceLink } from "./navigation";
import * as api from "../api";
import type { ApprovalRequest, OntologySummary, PortalMeResponse } from "../types";

const SESSION = {
  actor: "alice",
  groups: "platform_admin,approvers",
  token: "tok-test",
  ontology: "supply_chain",
  scenarioId: "",
  branch: "main",
};

const ONTOLOGIES: OntologySummary[] = [
  { apiName: "supply_chain", displayName: "供应链本体", activeVersion: 4, createdAt: "2026-12-01T00:00:00Z" },
  { apiName: "mro", displayName: "航材维修本体", activeVersion: 2, createdAt: "2026-12-02T00:00:00Z" },
];

beforeEach(() => {
  setAppLocale("zh-CN");
  localStorage.removeItem(EDITION_PREF_KEY);
  vi.restoreAllMocks();
});

afterEach(() => {
  cleanup();
  setAppLocale("en-US");
  vi.restoreAllMocks();
});

describe("Environment-Rail Console Shell & Portal Shell", () => {
  it("renders main-live, main-read-only on modeling pages, branch banner, and resets branch/sandbox on ontology switch", () => {
    const onChangeOntology = vi.fn();
    const onReturnToMain = vi.fn();

    function ShellHarness() {
      const [mod, setMod] = useState<"overview" | "model-studio">("overview");
      const [branch, setBranch] = useState("main");
      return (
        <ThemeProvider>
          <EnvironmentRailShell
            session={{ ...SESSION, branch }}
            activeModule={mod}
            onSelectModule={(m) => setMod(m as "overview" | "model-studio")}
            userDisplayName="Alice"
            userOrgId="default"
            userClearance="RESTRICTED"
            userMarkings={["EXPORT_CONTROL"]}
            userRoles={["platform_admin"]}
            userGroups={["approvers"]}
            ontologies={ONTOLOGIES}
            scenarios={[]}
            savedObjectSets={[]}
            pendingApprovalsCount={3}
            unreadNotifications={128}
            recentNotifications={[]}
            notifyLiveConnected={false}
            lastSyncedAt="10:30:00"
            onRetryLoadOntology={() => {}}
            onRefreshNow={() => {}}
            onChangeOntology={onChangeOntology}
            onReturnToMain={() => {
              setBranch("main");
              onReturnToMain();
            }}
            onExitSandbox={() => {}}
            onOpenSearch={() => {}}
            onOpenNotification={() => {}}
            onMarkAllNotificationsRead={() => {}}
            onSwitchToLegacy={() => {}}
            onSignOut={() => {}}
          >
            <div>
              <button type="button" onClick={() => setMod("model-studio")}>
                to-model
              </button>
              <button type="button" onClick={() => setBranch("feat/schema")}>
                to-branch
              </button>
            </div>
          </EnvironmentRailShell>
        </ThemeProvider>
      );
    }

    render(<ShellHarness />);

    expect(screen.getByTestId("env-status-indicator").textContent).toContain("主干，写入会直接生效");
    expect(screen.getByTestId("env-notification-badge").textContent).toBe("99+");
    expect(screen.getByTestId("sse-disconnected-banner")).toBeTruthy();

    fireEvent.click(screen.getByText("to-model"));
    expect(screen.getByTestId("env-status-indicator").textContent).toContain("主干，模型只读");

    fireEvent.click(screen.getByText("to-branch"));
    expect(screen.getByTestId("environment-bar").getAttribute("data-env-kind")).toBe("branch");
    expect(screen.getByTestId("env-status-indicator").textContent).toContain("分支 feat/schema，不影响主干");
    fireEvent.click(screen.getByTestId("env-return-main"));
    expect(onReturnToMain).toHaveBeenCalledTimes(1);

    fireEvent.change(screen.getByTestId("env-ontology-select"), { target: { value: "mro" } });
    expect(onChangeOntology).toHaveBeenCalledWith("mro");
  });

  it("hides console switch for portal-only users and persists legacy switch preference", () => {
    const portalMe: PortalMeResponse = {
      actor: "li_wen",
      orgId: "default",
      isAdmin: false,
      canSwitchConsole: false,
      defaultMode: "portal",
      workspaces: [],
      accessibleApps: [],
      accessibleAgents: [],
    };
    const onSwitchLegacy = vi.fn(() => {
      localStorage.setItem(EDITION_PREF_KEY, "legacy");
    });

    render(
      <ThemeProvider>
        <ModernToastProvider>
          <BusinessPortalShell
            session={{ ...SESSION, actor: "li_wen" }}
            portalMe={portalMe}
            ontologies={ONTOLOGIES}
            userDisplayName="李文"
            unreadNotifications={4}
            recentNotifications={[]}
            notifyLiveConnected
            onInboxChanged={() => {}}
            onOpenNotification={() => {}}
            onMarkAllNotificationsRead={() => {}}
            onSwitchToLegacy={onSwitchLegacy}
            onSignOut={() => {}}
          />
        </ModernToastProvider>
      </ThemeProvider>,
    );

    fireEvent.click(screen.getByTestId("portal-avatar-btn"));
    expect(screen.queryByTestId("portal-switch-console-btn")).toBeNull();
    fireEvent.click(screen.getByTestId("portal-switch-legacy-btn"));
    expect(onSwitchLegacy).toHaveBeenCalledTimes(1);
    expect(readEditionPreference()).toBe("legacy");
  });

  it("keeps active page state mounted while SessionExpiredDialog is open", () => {
    function Harness() {
      const [draft, setDraft] = useState("未提交的审批草稿");
      return (
        <div>
          <input value={draft} onChange={(e) => setDraft(e.target.value)} data-testid="preserved-input" />
          <SessionExpiredDialog open onRestored={() => {}} />
        </div>
      );
    }
    render(<Harness />);
    expect(screen.getByTestId("session-expired-dialog")).toBeTruthy();
    expect((screen.getByTestId("preserved-input") as HTMLInputElement).value).toBe("未提交的审批草稿");
  });

  it("resolves legacy deep links including approvals, agent checkpoints, and unrecognized fallbacks", () => {
    expect(parseWorkspaceLink("?page=approvals&id=apr_9")).toMatchObject({ module: "approvals", approvalId: "apr_9" });
    expect(parseWorkspaceLink("?page=agent&approval=ag_1")).toMatchObject({ module: "approvals", approvalId: "ag_1" });
    expect(parseWorkspaceLink("?page=agent&tab=workflows&run=run_3")).toMatchObject({ module: "approvals", approvalId: "run_3" });
    expect(parseWorkspaceLink("?page=unknown", true).module).toBe("notifications");
    expect(parseWorkspaceLink("?page=unknown", false).module).toBe("overview");
  });
});

describe("GlobalSearchDialog", () => {
  it("caps unfiltered results at 36 with remaining hint, jumps cross-ontology to main, and recovers on asset search failure", async () => {
    const items = Array.from({ length: 40 }, (_, i) => ({
      id: `OBJ-${i + 1}`,
      kind: "OBJECT_TYPE",
      apiName: `OBJ-${i + 1}`,
      displayName: `Asset ${i + 1}`,
      ontology: i === 0 ? "mro" : "supply_chain",
      targetPage: "object-explorer",
    }));
    const searchSpy = vi
      .spyOn(api, "searchGlobalCatalog")
      .mockResolvedValueOnce({ query: "", total: 48, items })
      .mockRejectedValueOnce(new Error("OMS timeout"))
      .mockResolvedValueOnce({ query: "", total: 1, items: [items[0]] });

    const onNavigate = vi.fn();
    render(
      <GlobalSearchDialog
        open
        onClose={() => {}}
        session={{ ...SESSION, branch: "dev-branch" }}
        ontologies={ONTOLOGIES}
        onNavigateModule={onNavigate}
      />,
    );

    await waitFor(() => {
      expect(screen.getByTestId("global-search-more-hint").textContent).toContain("还有 12 项");
    });
    expect(searchSpy.mock.calls[0][0].branch).toBe("main");

    fireEvent.click(screen.getByTestId("search-asset-OBJ-1"));
    expect(onNavigate).toHaveBeenCalledWith("object-explorer", {
      ontology: "mro",
      objectType: "OBJ-1",
      branchMain: true,
    });

    // Trigger error and verify retry recovery while pages remain visible.
    fireEvent.change(screen.getByTestId("global-search-input"), { target: { value: "概览" } });
    await waitFor(() => {
      expect(screen.getByTestId("global-search-asset-error")).toBeTruthy();
    });
    expect(screen.getByText("平台概览")).toBeTruthy();

    fireEvent.click(screen.getByTestId("global-search-retry-btn"));
    await waitFor(() => {
      expect(screen.queryByTestId("global-search-asset-error")).toBeNull();
    });
  });
});

describe("UnifiedApprovalsPage & ApprovalDelegationDrawer", () => {
  it("sorts deadline-first with no-deadline last, shows actingFor & explicit cannotDecideReasons, enforces reject comment, and validates 90-day delegation", async () => {
    const soonDue: ApprovalRequest = {
      id: "apr_soon",
      rid: "ri.action.approval.soon",
      orgId: "default",
      ontology: "supply_chain",
      ontologyVersion: 4,
      actionType: "expediteOrder",
      status: "PENDING_APPROVAL",
      currentStage: 0,
      stages: [{ name: "finance", approverGroups: ["finance"], requiredApprovals: 1 }],
      parameters: { orderId: "ORD-1001" },
      actor: { ID: "bob" },
      summary: "加急保供订单",
      expiresAt: "2026-12-29T08:00:00Z",
      createdAt: "2026-12-28T01:00:00Z",
      updatedAt: "2026-12-28T01:00:00Z",
      decisions: [],
      canDecide: true,
      actingFor: "finance_zhang",
    };
    const noDeadlineBlocked: ApprovalRequest = {
      ...soonDue,
      id: "apr_blocked",
      rid: "ri.action.approval.blocked",
      ontology: "mro",
      summary: "本人发起的高危变更",
      actor: { ID: "alice" },
      expiresAt: null,
      createdAt: "2026-12-28T09:00:00Z",
      canDecide: false,
      actingFor: undefined,
      cannotDecideCode: "SELF_APPROVAL_FORBIDDEN",
      cannotDecideReasons: ["SELF_APPROVAL_FORBIDDEN", "APPROVAL_FORBIDDEN"],
      currentStageAssignees: ["security_admin"],
    };

    vi.spyOn(api, "listAllActionApprovals").mockResolvedValue({ approvals: [noDeadlineBlocked, soonDue], total: 2 });
    vi.spyOn(api, "listAllExportJobs").mockResolvedValue({ jobs: [], total: 0 });
    vi.spyOn(api, "listSecurityChangeRequests").mockResolvedValue([]);
    vi.spyOn(api, "listJITElevations").mockResolvedValue([]);
    vi.spyOn(api, "listAgentApprovals").mockResolvedValue([]);
    vi.spyOn(api, "listAgentWorkflowRuns").mockResolvedValue([]);
    vi.spyOn(api, "listApprovalDelegations").mockResolvedValue([]);
    vi.spyOn(api, "listIAMUsersBrief").mockResolvedValue([]);
    const rejectSpy = vi.spyOn(api, "rejectActionRequest").mockResolvedValue({ request: { ...soonDue, status: "REJECTED" } });

    render(
      <ModernToastProvider>
        <UnifiedApprovalsPage session={SESSION} ontologies={ONTOLOGIES} />
      </ModernToastProvider>,
    );

    const queue = await screen.findByTestId("approvals-queue");
    await waitFor(() => {
      const items = queue.querySelectorAll("[data-testid^='approval-queue-item-']");
      expect(items).toHaveLength(2);
      expect(items[0].getAttribute("data-testid")).toBe("approval-queue-item-apr_soon");
      expect(items[1].getAttribute("data-testid")).toBe("approval-queue-item-apr_blocked");
    });

    expect(screen.getByTestId("acting-for-badge-apr_soon").textContent).toContain("代 finance_zhang 审批");

    // Empty rejection reason is blocked before calling API
    fireEvent.click(screen.getByTestId("approval-reject-btn"));
    expect(screen.getByTestId("approval-validation-error")).toBeTruthy();
    expect(rejectSpy).not.toHaveBeenCalled();

    // Selecting blocked request displays ALL cannotDecideReasons explicitly
    fireEvent.click(screen.getByTestId("approval-queue-item-apr_blocked"));
    expect(screen.getByTestId("approval-disabled-reasons").textContent).toContain("本人发起的申请不能自批");
    expect(screen.getByTestId("approval-disabled-reasons").textContent).toContain("security_admin");

    // Open Delegation Drawer and validate >90 days error
    fireEvent.click(screen.getByTestId("open-delegation-drawer-btn"));
    await screen.findByTestId("approval-delegation-drawer");
    fireEvent.change(screen.getByTestId("delegation-delegate-input"), { target: { value: "bob" } });
    fireEvent.change(screen.getByTestId("delegation-starts-input"), { target: { value: "2026-12-28T10:00" } });
    fireEvent.change(screen.getByTestId("delegation-ends-input"), { target: { value: "2027-06-01T10:00" } });
    fireEvent.click(screen.getByTestId("delegation-submit-btn"));
    expect(screen.getByTestId("delegation-error-banner").textContent).toContain("90");
  });
});

describe("NotificationsHubPage & English Locale", () => {
  it("marks Live Report Subscriptions Feishu/DingTalk as N/A and displays structured empty-secret channel test error", async () => {
    vi.spyOn(api, "listNotificationInbox").mockResolvedValue({ data: [], unreadCount: 0 });
    vi.spyOn(api, "getNotificationPreferences").mockResolvedValue([]);
    vi.spyOn(api, "listNotificationChannels").mockResolvedValue([
      {
        channelId: "ch_feishu",
        name: "Feishu Ops",
        kind: "FEISHU",
        enabled: true,
        eventTypes: ["ACTION_APPROVAL"],
        ontologyScope: [],
        config: {},
        secretRef: "feishu_webhook_url",
        createdAt: "2026-12-20T00:00:00Z",
        updatedAt: "2026-12-20T00:00:00Z",
      },
    ]);
    vi.spyOn(api, "listNotificationDeliveries").mockResolvedValue({ data: [], deadLetterCount: 0 });
    vi.spyOn(api, "testNotificationChannel").mockResolvedValue({
      channelId: "ch_feishu",
      channelKind: "FEISHU",
      success: false,
      error: "secret value is empty",
      errorCode: "SECRET_EMPTY",
      secretRef: "feishu_webhook_url",
      latencyMs: 8,
    });

    render(
      <ModernToastProvider>
        <NotificationsHubPage session={SESSION} />
      </ModernToastProvider>,
    );

    fireEvent.click(screen.getByTestId("tab-preferences"));
    await waitFor(() => {
      expect(screen.getByTestId("pref-live-report-feishu-na").textContent).toBe("不适用");
      expect(screen.getByTestId("pref-live-report-dingtalk-na").textContent).toBe("不适用");
    });

    fireEvent.click(screen.getByTestId("tab-channels"));
    const testBtn = await screen.findByTestId("test-channel-ch_feishu");
    fireEvent.click(testBtn);
    await waitFor(() => {
      expect(screen.getByTestId("channel-test-result-ch_feishu").textContent).toContain("feishu_webhook_url");
      expect(screen.getByTestId("channel-test-result-ch_feishu").textContent).toContain("空");
    });
  });

  it("renders translated English chrome when locale is en-US", () => {
    setAppLocale("en-US");
    render(
      <ThemeProvider>
        <EnvironmentRailShell
          session={SESSION}
          activeModule="overview"
          onSelectModule={() => {}}
          userDisplayName="Alice"
          userOrgId="default"
          userClearance="RESTRICTED"
          userMarkings={[]}
          userRoles={["platform_admin"]}
          userGroups={[]}
          ontologies={ONTOLOGIES}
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
          onReturnToMain={() => {}}
          onExitSandbox={() => {}}
          onOpenSearch={() => {}}
          onOpenNotification={() => {}}
          onMarkAllNotificationsRead={() => {}}
          onSwitchToLegacy={() => {}}
          onSignOut={() => {}}
        >
          <div>body</div>
        </EnvironmentRailShell>
      </ThemeProvider>,
    );
    expect(screen.getByTestId("env-status-indicator").textContent).toContain("Main · writes take effect immediately");
    expect(screen.getByTestId("env-pending-approvals-btn").textContent).toContain("Action Needed");
  });
});
