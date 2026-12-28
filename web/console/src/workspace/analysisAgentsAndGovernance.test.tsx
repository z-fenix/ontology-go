import { cleanup, fireEvent, render, screen } from "@testing-library/react";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import * as api from "../api";
import { setAppLocale } from "../i18n";
import { ThemeProvider } from "../design-system";
import { ModernToastProvider } from "../primitives";
import type { CompiledOntology, PortalMeResponse } from "../types";
import { AgentStudioWorkspace } from "./AgentStudioWorkspace";
import { BusinessPortalShell } from "./BusinessPortalShell";
import { GovernanceOpsWorkspace, validateSiemWebhookUrl } from "./GovernanceOpsWorkspace";
import { ObjectAnalysisWorkspace } from "./ObjectAnalysisWorkspace";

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
      properties: { orderId: { type: "string" }, amount: { type: "double" } },
    },
  },
  linkTypes: {},
  actionTypes: {},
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

describe("Object Analysis, Business Portal, Agent Studio, and Governance Workspaces", () => {
  it("shows sticky 40px TemporalHistoryBanner on point-in-time selection and returns to current", () => {
    render(
      <ObjectAnalysisWorkspace
        mode="object-explorer"
        session={SESSION}
        ontology={ONTOLOGY}
      />,
    );
    fireEvent.change(screen.getByTestId("temporal-asof-input"), { target: { value: "2026-12-20T09:00" } });
    expect(screen.getByTestId("temporal-history-banner")).toBeTruthy();
    fireEvent.click(screen.getByTestId("temporal-return-current-btn"));
    expect(screen.queryByTestId("temporal-history-banner")).toBeNull();
  });

  it("provides accessible list equivalent view in Vertex workspace and ChartFrame data table in Quiver", () => {
    const { rerender } = render(
      <ObjectAnalysisWorkspace
        mode="vertex"
        session={SESSION}
        ontology={ONTOLOGY}
        scenarios={[{ scenarioId: "scn-1", name: "Storm Plan", status: "OPEN", baseOntologyVersion: 4, createdBy: "alice" } as never]}
      />,
    );
    fireEvent.click(screen.getByText("列表等价视图"));
    expect(screen.getByTestId("vertex-accessible-list")).toBeTruthy();
    expect(screen.getByText("Storm Plan")).toBeTruthy();

    rerender(<ObjectAnalysisWorkspace mode="quiver" session={SESSION} ontology={ONTOLOGY} />);
    fireEvent.click(screen.getByTestId("quiver-accessible-chart-toggle"));
    expect(screen.getByTestId("quiver-schema-chart-frame")).toBeTruthy();
  });

  it("renders TraceWaterfall and 720px CriticalConfirmPage for Domain Memory controlled erasure", async () => {
    vi.spyOn(api, "listDomainMemories").mockResolvedValue([
      { id: "mem_99", title: "Port Berth Rule", status: "VERIFIED" } as never,
    ]);

    render(
      <ModernToastProvider>
        <AgentStudioWorkspace session={SESSION} ontology={ONTOLOGY} onActivateScenario={() => {}} />
      </ModernToastProvider>,
    );

    fireEvent.click(screen.getByText("追踪瀑布图"));
    expect(screen.getByTestId("agent-trace-waterfall")).toBeTruthy();

    fireEvent.click(screen.getByText("记忆受控擦除"));
    const eraseBtn = await screen.findByTestId("open-erase-memory-mem_99");
    fireEvent.click(eraseBtn);
    expect(screen.getByTestId("memory-erasure-confirm-page")).toBeTruthy();
  });

  it("blocks self-erasure on 720px CriticalConfirmPage and rejects inline credentials in SIEM webhook URLs", () => {
    expect(validateSiemWebhookUrl("https://admin:secret@siem.example.com/ingest")).toContain("用户名或密码");
    expect(validateSiemWebhookUrl("https://siem.example.com/ingest")).toBeNull();

    render(
      <ModernToastProvider>
        <GovernanceOpsWorkspace
          mode="compliance-governance"
          session={SESSION}
          ontology={ONTOLOGY}
          ontologies={[]}
        />
      </ModernToastProvider>,
    );

    fireEvent.change(screen.getByTestId("critical-target-id-input"), { target: { value: "alice" } });
    fireEvent.click(screen.getByTestId("open-erase-user-page-btn"));
    expect(screen.getByTestId("governance-critical-confirm-page")).toBeTruthy();
    expect(screen.getByTestId("self-erasure-blocked-banner")).toBeTruthy();
  });

  it("shows console-only deep-link notice for portal-only user and omits unconfigured standalone apps", () => {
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
    render(
      <ThemeProvider>
        <ModernToastProvider>
          <BusinessPortalShell
            session={{ ...SESSION, actor: "li_wen" }}
            portalMe={portalMe}
            ontologies={[]}
            userDisplayName="李文"
            unreadNotifications={0}
            recentNotifications={[]}
            notifyLiveConnected
            initialLink="?page=packages"
            onInboxChanged={() => {}}
            onOpenNotification={() => {}}
            onMarkAllNotificationsRead={() => {}}
            onSwitchToLegacy={() => {}}
            onSignOut={() => {}}
          />
        </ModernToastProvider>
      </ThemeProvider>,
    );
    expect(screen.getByTestId("portal-console-only-banner")).toBeTruthy();
    expect(screen.queryByTestId("portal-standalone-apps")).toBeNull();
  });
});
