import { cleanup, fireEvent, render, screen, waitFor } from "@testing-library/react";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { ThemeProvider, ToastProvider } from "./design-system";
import i18n, { setAppLocale } from "./i18n";
import { enUS } from "./i18n/en-US";
import { zhCN } from "./i18n/zh-CN";
import { ModernToastProvider } from "./primitives";
import type { CompiledOntology, ObjectView, PortalMeResponse } from "./types";
import { BusinessPortalShell } from "./workspace/BusinessPortalShell";
import {
  interpolateWorkshopTemplate,
  WorkshopMarkdownCardWidget,
  WorkshopObjectDiffWidget,
} from "./views/WorkshopMarkdownAndDiffWidgets";

const sampleOntology: CompiledOntology = {
  apiName: "supply_chain",
  displayName: "Supply Chain",
  version: 1,
  checksum: "chk",
  objectTypes: {
    SupplyOrder: {
      apiName: "SupplyOrder",
      displayName: "Supply Order",
      primaryKey: "orderNumber",
      titleProperty: "orderNumber",
      propertyOrder: ["orderNumber", "customerName", "status", "priority", "unitMargin"],
      properties: {
        orderNumber: { apiName: "orderNumber", type: { base: "string" }, required: true },
        customerName: { apiName: "customerName", type: { base: "string" } },
        status: { apiName: "status", type: { base: "string" } },
        priority: { apiName: "priority", type: { base: "string" } },
        unitMargin: { apiName: "unitMargin", type: { base: "double" }, sensitivity: "RESTRICTED" },
      },
    },
  },
  linkTypes: {},
  actionTypes: {},
  workshopApps: {
    controlTower: {
      apiName: "controlTower",
      displayName: "Supply Control Tower",
      widgets: [
        {
          id: "brief",
          kind: "markdown_card",
          title: "Brief",
          markdownTemplate: "Order **{{shift}}** ready",
        },
      ],
      variables: [{ name: "shift", kind: "scalar", defaultValue: "Alpha" }],
    },
  },
};

const session = {
  actor: "bob",
  groups: "supply-ops",
  token: "test-token",
  ontology: "supply_chain",
  scenarioId: "scn_1",
  branch: "main",
};

describe("Workshop markdown_card & object_diff widgets", () => {
  afterEach(() => {
    cleanup();
    vi.restoreAllMocks();
  });

  it("interpolates variables safely, escapes raw HTML angle brackets, and preserves __redacted masks", () => {
    const selectedOrder: ObjectView = {
      type: "SupplyOrder",
      pk: "SO-1001",
      rid: "ri.onto.main.object.SupplyOrder.SO-1001",
      version: 1,
      properties: {
        orderNumber: "SO-1001",
        customerName: "<img src=x onerror=alert(1)>Acme",
        status: "EXPEDITED",
        unitMargin: 9999,
      },
      __redacted: ["unitMargin"],
    };
    const { rendered, referencedVars } = interpolateWorkshopTemplate(
      "Count={{orders.count}} | Customer={{selectedOrder.customerName}} | Margin={{selectedOrder.unitMargin}} | Shift={{shift}}",
      { selectedOrder, shift: "Night" },
      {
        orders: {
          objectType: "SupplyOrder",
          filters: {},
          searchText: "",
          rows: [selectedOrder],
          loading: false,
        },
      },
      "已脱敏",
    );

    expect(rendered).toContain("Count=1");
    expect(rendered).toContain("&lt;img src=x onerror=alert(1)&gt;Acme");
    expect(rendered).toContain("[已脱敏]");
    expect(rendered).not.toContain("9999");
    expect(rendered).toContain("Shift=Night");
    expect(referencedVars).toEqual(["orders", "selectedOrder", "shift"]);
  });

  it("renders markdown_card without executing injected markup", () => {
    setAppLocale("zh-CN");
    render(
      <WorkshopMarkdownCardWidget
        widget={{
          id: "md1",
          kind: "markdown_card",
          title: "运营简报",
          markdownTemplate: "### 订单状态\n当前单号：**{{selectedOrder.orderNumber}}** · 密级字段：{{selectedOrder.unitMargin}}",
        }}
        title="运营简报"
        variables={{
          selectedOrder: {
            type: "SupplyOrder",
            pk: "SO-2002",
            rid: "rid-2",
            properties: { orderNumber: "SO-2002", unitMargin: 88.8 },
            __redacted: ["unitMargin"],
          },
        }}
        objectSets={{}}
      />,
    );

    expect(screen.getByTestId("workshop-markdown-md1")).toBeTruthy();
    expect(screen.getByText("SO-2002")).toBeTruthy();
    expect(screen.queryByText("88.8")).toBeNull();
  });

  it("renders object_diff in scenario mode showing main vs scenario deltas while strictly masking __redacted fields", async () => {
    setAppLocale("en-US");
    const mainObj: ObjectView = {
      type: "SupplyOrder",
      pk: "SO-1001",
      rid: "ri.main.SO-1001",
      version: 1,
      properties: { orderNumber: "SO-1001", customerName: "Apex", status: "OPEN", priority: "NORMAL" },
      __redacted: ["unitMargin"],
    };
    const scnObj: ObjectView = {
      type: "SupplyOrder",
      pk: "SO-1001",
      rid: "ri.scn.SO-1001",
      version: 2,
      properties: { orderNumber: "SO-1001", customerName: "Apex", status: "EXPEDITED", priority: "CRITICAL" },
      __redacted: ["unitMargin"],
    };

    const fetchSpy = vi.spyOn(globalThis, "fetch").mockResolvedValueOnce(
      new Response(JSON.stringify(mainObj), {
        status: 200,
        headers: { "Content-Type": "application/json" },
      }),
    );

    render(
      <WorkshopObjectDiffWidget
        ontology={sampleOntology}
        session={session}
        widget={{
          id: "diff1",
          kind: "object_diff",
          title: "Main vs Scenario Diff",
          inputVariable: "selectedOrder",
          diffMode: "scenario",
          diffProperties: ["orderNumber", "status", "priority", "unitMargin"],
        }}
        title="Main vs Scenario Diff"
        variables={{ selectedOrder: scnObj }}
        refreshTick={0}
      />,
    );

    await waitFor(() => {
      expect(screen.getByText("EXPEDITED")).toBeTruthy();
    });
    expect(fetchSpy).toHaveBeenCalledTimes(1);
    expect(screen.getByText("OPEN")).toBeTruthy();
    expect(screen.getByText("CRITICAL")).toBeTruthy();
    expect(screen.getByTestId("diff-redacted-left-unitMargin")).toBeTruthy();
    expect(screen.getByTestId("diff-redacted-right-unitMargin")).toBeTruthy();
  });
});

describe("Carbon Operational Portal view & bilingual dictionary", () => {
  beforeEach(() => {
    setAppLocale("zh-CN");
  });

  afterEach(() => {
    cleanup();
    vi.restoreAllMocks();
  });

  it("hides Governance Console switcher for non-admin restricted operators and opens Admin Workspace Manager for admins", async () => {
    const nonAdminMe: PortalMeResponse = {
      orgId: "default",
      actor: "bob",
      isAdmin: false,
      defaultMode: "portal",
      canSwitchConsole: false,
      workspaces: [
        {
          id: "pws_ops",
          orgId: "default",
          slug: "supply-ops",
          displayName: "供应链运营门户",
          description: "一线保供启动台",
          icon: "layout-grid",
          targetRoles: [],
          targetGroups: ["supply-ops"],
          pinnedApps: [
            {
              ontology: "supply_chain",
              appName: "controlTower",
              label: "保供控制塔",
              description: "实时预警调度",
            },
          ],
          pinnedReports: [],
          pinnedAgents: [],
          showInbox: true,
          allowConsoleSwitch: false,
          sortOrder: 0,
        },
      ],
      accessibleApps: [
        {
          ontology: "supply_chain",
          ontologyDisplayName: "Supply Chain",
          appName: "controlTower",
          displayName: "保供控制塔",
          pageCount: 1,
        },
      ],
      accessibleAgents: [],
    };

    const { rerender } = render(
      <ThemeProvider>
        <ToastProvider>
          <ModernToastProvider>
            <BusinessPortalShell
              session={session}
              portalMe={nonAdminMe}
              ontologies={[]}
              userDisplayName="Bob"
              unreadNotifications={2}
              recentNotifications={[]}
              notifyLiveConnected
              onInboxChanged={() => {}}
              onOpenNotification={() => {}}
              onMarkAllNotificationsRead={() => {}}
              onSignOut={() => {}}
              onRefreshPortal={() => {}}
            />
          </ModernToastProvider>
        </ToastProvider>
      </ThemeProvider>,
    );

    expect(screen.getByTestId("business-portal-shell")).toBeTruthy();
    expect(screen.getByText("保供控制塔")).toBeTruthy();
    expect(screen.queryByTestId("portal-new-workspace-btn")).toBeNull();
    fireEvent.click(screen.getByTestId("portal-avatar-btn"));
    expect(screen.queryByTestId("portal-switch-console-btn")).toBeNull();
    fireEvent.click(screen.getByTestId("portal-avatar-btn"));

    // Admin sees both Switch to Governance Console and New Workspace button
    const adminMe: PortalMeResponse = {
      ...nonAdminMe,
      actor: "alice",
      isAdmin: true,
      canSwitchConsole: true,
    };
    const onSwitch = vi.fn();

    rerender(
      <ThemeProvider>
        <ToastProvider>
          <ModernToastProvider>
            <BusinessPortalShell
              session={{ ...session, actor: "alice" }}
              portalMe={adminMe}
              ontologies={[]}
              userDisplayName="Alice"
              unreadNotifications={0}
              recentNotifications={[]}
              notifyLiveConnected
              onInboxChanged={() => {}}
              onOpenNotification={() => {}}
              onMarkAllNotificationsRead={() => {}}
              onSwitchToConsole={onSwitch}
              onSignOut={() => {}}
              onRefreshPortal={() => {}}
            />
          </ModernToastProvider>
        </ToastProvider>
      </ThemeProvider>,
    );

    fireEvent.click(screen.getByTestId("portal-avatar-btn"));
    fireEvent.click(screen.getByTestId("portal-switch-console-btn"));
    expect(onSwitch).toHaveBeenCalledTimes(1);

    fireEvent.click(screen.getByTestId("portal-new-workspace-btn"));
    await waitFor(() => {
      expect(screen.getByTestId("portal-ws-slug-input")).toBeTruthy();
    });
  });

  it("keeps portal and workshopWidgets bilingual dictionaries 100% key-aligned and pure language", () => {
    const zhPortalKeys = Object.keys(zhCN.portal).sort();
    const enPortalKeys = Object.keys(enUS.portal).sort();
    expect(zhPortalKeys).toEqual(enPortalKeys);

    const zhWidgetKeys = Object.keys(zhCN.workshopWidgets).sort();
    const enWidgetKeys = Object.keys(enUS.workshopWidgets).sort();
    expect(zhWidgetKeys).toEqual(enWidgetKeys);

    for (const val of Object.values(enUS.portal)) {
      expect(/[\u4e00-\u9fff]/.test(val)).toBe(false);
    }
    for (const val of Object.values(enUS.workshopWidgets)) {
      expect(/[\u4e00-\u9fff]/.test(val)).toBe(false);
    }
    expect(i18n.exists("portal.brandTitle")).toBe(true);
    expect(i18n.exists("workshopWidgets.diffModeScenario")).toBe(true);
  });
});
