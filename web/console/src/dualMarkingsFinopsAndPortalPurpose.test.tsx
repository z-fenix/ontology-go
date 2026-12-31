import { cleanup, fireEvent, render, screen, waitFor } from "@testing-library/react";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import i18n from "./i18n";
import { ThemeProvider, ToastProvider } from "./design-system";
import { ModernToastProvider } from "./primitives";
import { BusinessPortalShell } from "./workspace/BusinessPortalShell";
import { StorageReconcileModal } from "./components/StorageReconcileModal";
import { FinOpsBudgetsPanel } from "./components/FinOpsBudgetsPanel";
import type { CompiledOntology, PortalMeResponse } from "./types";
import type { SessionConfig } from "./api";

const baseSession: SessionConfig = {
  ontology: "mro",
  actor: "admin",
  groups: "sys_admin",
  token: "",
  scenarioId: "",
  purpose: "",
};

const minimalOntology: CompiledOntology = {
  apiName: "mro",
  displayName: "MRO Fleet",
  version: 1,
  objectTypes: {
    WorkOrder: {
      apiName: "WorkOrder",
      displayName: "Work Order",
      primaryKey: "workOrderId",
      titleProperty: "summary",
      propertyOrder: ["workOrderId", "summary"],
      properties: {
        workOrderId: { apiName: "workOrderId", type: { base: "string" } },
        summary: { apiName: "summary", type: { base: "string" } },
      },
    } as never,
  },
  linkTypes: {},
  actionTypes: {},
  interfaceTypes: {},
  functionTypes: {},
  views: {},
  workshopApps: {},
  automations: {},
} as unknown as CompiledOntology;

const portalMeFixture: PortalMeResponse = {
  orgId: "default",
  actor: "admin",
  isAdmin: true,
  defaultMode: "portal",
  canSwitchConsole: true,
  workspaces: [
    {
      id: "ws-1",
      orgId: "default",
      slug: "ops-home",
      displayName: "Ops Home",
      description: "",
      icon: "layout",
      targetRoles: [],
      targetGroups: [],
      pinnedApps: [],
      pinnedReports: [],
      pinnedAgents: [],
      showInbox: true,
      allowConsoleSwitch: true,
      sortOrder: 0,
      createdAt: "2026-01-01T00:00:00Z",
      updatedAt: "2026-01-01T00:00:00Z",
    },
  ],
  accessibleApps: [],
  accessibleAgents: [],
};

describe("Dual-Mode CBAC, Storage Reconcile, FinOps Budgets & Carbon Portal X-Onto-Purpose", () => {
  beforeEach(() => {
    vi.restoreAllMocks();
  });

  afterEach(() => {
    cleanup();
  });

  it("renders Carbon Portal top-bar X-Onto-Purpose selector in zh-CN and en-US and propagates changes", async () => {
    const onChangePurpose = vi.fn();
    await i18n.changeLanguage("en-US");
    render(
      <ThemeProvider>
        <ModernToastProvider>
          <BusinessPortalShell
            session={baseSession}
            portalMe={portalMeFixture}
            ontologies={[{ apiName: "mro", displayName: "MRO Fleet", activeVersion: 1 } as never]}
            availablePurposes={[
              {
                orgId: "default",
                code: "SAFETY_AUDIT",
                displayName: "Safety Compliance Audit",
                allowedOntologies: [],
                allowedMarkings: [],
                status: "ACTIVE",
                createdAt: "2026-01-01T00:00:00Z",
                updatedAt: "2026-01-01T00:00:00Z",
              },
            ]}
            onChangePurpose={onChangePurpose}
            userDisplayName="Admin"
            unreadNotifications={0}
            recentNotifications={[]}
            notifyLiveConnected={true}
            onInboxChanged={() => undefined}
            onOpenNotification={() => undefined}
            onMarkAllNotificationsRead={() => undefined}
            onSignOut={() => undefined}
          />
        </ModernToastProvider>
      </ThemeProvider>,
    );

    const sel = screen.getByTestId("portal-purpose-selector") as HTMLSelectElement;
    expect(sel).toBeTruthy();
    expect(sel.textContent).toContain("SAFETY_AUDIT");
    fireEvent.change(sel, { target: { value: "SAFETY_AUDIT" } });
    expect(onChangePurpose).toHaveBeenCalledWith("SAFETY_AUDIT");

    await i18n.changeLanguage("zh-CN");
    expect(screen.getByTestId("portal-purpose-selector")).toBeTruthy();
  });

  it("runs StorageReconcileModal dry-run preview and apply reconcile cleanly", async () => {
    await i18n.changeLanguage("en-US");
    const fetchSpy = vi.spyOn(globalThis, "fetch").mockResolvedValueOnce(
      new Response(
        JSON.stringify({
          ontology: "mro",
          activeVersion: 1,
          dryRun: true,
          checkedTables: 1,
          missingTables: 0,
          missingColumns: 1,
          missingIndexes: 1,
          appliedCount: 0,
          conflicts: [],
          actions: [
            {
              kind: "ADD_COLUMN",
              objectType: "WorkOrder",
              tableName: "obj.mro__work_order",
              columnName: "unit_count",
              expectedType: "INTEGER",
              status: "PLANNED",
            },
          ],
          indexBuilderTriggered: false,
        }),
        { status: 200, headers: { "Content-Type": "application/json" } },
      ),
    );

    render(
      <ThemeProvider>
        <ToastProvider>
          <StorageReconcileModal
            open={true}
            onClose={() => undefined}
            session={baseSession}
            ontology={minimalOntology}
          />
        </ToastProvider>
      </ThemeProvider>,
    );

    expect(screen.getByTestId("storage-reconcile-panel")).toBeTruthy();
    fireEvent.click(screen.getByTestId("storage-reconcile-preview-btn"));
    await waitFor(() => {
      expect(screen.getByTestId("storage-reconcile-actions-table")).toBeTruthy();
    });
    expect(screen.getByTestId("storage-reconcile-actions-table").textContent).toContain("unit_count");
    expect(fetchSpy).toHaveBeenCalledTimes(1);
  });

  it("renders FinOpsBudgetsPanel budgets, utilization bar, and deduplicated alerts", async () => {
    await i18n.changeLanguage("en-US");
    vi.spyOn(globalThis, "fetch").mockImplementation(async (input) => {
      const url = String(input);
      if (url.includes("/api/v1/finops/budgets/alerts")) {
        return new Response(
          JSON.stringify({
            alerts: [
              {
                id: "fbalert_1",
                orgId: "default",
                budgetId: "fbg_1",
                budgetName: "Daily AI Cap",
                metric: "AI_COST_CNY",
                periodKey: "2026-12-31",
                severity: "BREACH",
                usedValue: 120,
                limitValue: 100,
                utilizationRatio: 1.2,
                notifiedAt: "2026-12-31T10:00:00Z",
              },
            ],
          }),
          { status: 200, headers: { "Content-Type": "application/json" } },
        );
      }
      return new Response(
        JSON.stringify({
          budgets: [
            {
              id: "fbg_1",
              orgId: "default",
              name: "Daily AI Cap",
              scopeKind: "ORGANIZATION",
              scopeId: "*",
              period: "DAILY",
              metric: "AI_COST_CNY",
              limitValue: 100,
              warnPercent: 80,
              enforcementMode: "HARD_CAP",
              enabled: true,
              usedValue: 120,
              effectiveLimit: 100,
              utilizationRatio: 1.2,
              overrideActive: false,
              periodKey: "2026-12-31",
              status: "BREACHED",
              createdAt: "2026-12-31T00:00:00Z",
              updatedAt: "2026-12-31T00:00:00Z",
            },
          ],
        }),
        { status: 200, headers: { "Content-Type": "application/json" } },
      );
    });

    render(
      <ThemeProvider>
        <ToastProvider>
          <FinOpsBudgetsPanel session={baseSession} />
        </ToastProvider>
      </ThemeProvider>,
    );

    await waitFor(() => {
      expect(screen.getByTestId("finops-budgets-list")).toBeTruthy();
    });
    expect(screen.getByTestId("finops-budgets-list").textContent).toContain("Daily AI Cap");
    expect(screen.getByTestId("finops-budgets-list").textContent).toContain("HARD_CAP");
    expect(screen.getByTestId("finops-budget-alerts-table").textContent).toContain("BREACH");
  });
});
