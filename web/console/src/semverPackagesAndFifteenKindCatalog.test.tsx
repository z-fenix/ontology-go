import { fireEvent, render, screen, waitFor } from "@testing-library/react";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import type { SessionConfig } from "./api";
import { ToastProvider } from "./design-system";
import { setAppLocale } from "./i18n";
import { PackageMarketplaceView } from "./modules/PackageMarketplaceView";
import { GlobalSearchDialog } from "./workspace/GlobalSearchDialog";

const testSession: SessionConfig = {
  actor: "alice",
  groups: "sys_admin",
  token: "jwt-test-token",
  ontology: "mro",
  scenarioId: "",
  branch: "main",
};

function mockJson(body: unknown, status = 200) {
  return Promise.resolve(
    new Response(JSON.stringify(body), {
      status,
      headers: { "Content-Type": "application/json" },
    }),
  );
}

describe("SemVer package dependency topology, asset locks, and 15-kind global catalog", () => {
  beforeEach(() => {
    setAppLocale("en-US");
  });

  afterEach(() => {
    vi.restoreAllMocks();
    setAppLocale("zh-CN");
  });

  it("renders all 15 asset kind filters and routes SKILL_TYPE, AUTOMATION, EVENT_SUBSCRIPTION, SAVED_OBJECT_SET", async () => {
    vi.spyOn(globalThis, "fetch").mockImplementation((input) => {
      const url = typeof input === "string" ? input : input instanceof Request ? input.url : String(input);
      if (url.includes("/api/v1/search/catalog")) {
        return mockJson({
          query: "",
          total: 4,
          items: [
            {
              id: "SKILL_TYPE:mro:triageSop",
              kind: "SKILL_TYPE",
              ontology: "mro",
              apiName: "triageSop",
              displayName: "Triage SOP",
              targetPage: "agent-studio",
            },
            {
              id: "AUTOMATION:mro:autoAssign",
              kind: "AUTOMATION",
              ontology: "mro",
              apiName: "autoAssign",
              displayName: "Auto Assign",
              targetPage: "platform-monitor",
            },
            {
              id: "EVENT_SUBSCRIPTION:mro:woEvents",
              kind: "EVENT_SUBSCRIPTION",
              ontology: "mro",
              apiName: "woEvents",
              displayName: "WO Event Stream",
              targetPage: "developer-console",
            },
            {
              id: "SAVED_OBJECT_SET:sos-urgent",
              kind: "SAVED_OBJECT_SET",
              ontology: "mro",
              apiName: "sos-urgent",
              displayName: "Urgent Work Orders",
              targetPage: "object-explorer",
              metadata: { resultKind: "OBJECT_TYPE", resultType: "WorkOrder" },
            },
            {
              id: "WORKSHOP_APP:mro:mroOperationsWorkbench",
              kind: "WORKSHOP_APP",
              ontology: "mro",
              apiName: "mroOperationsWorkbench",
              displayName: "航空维修综合运营工作台",
              i18n: { "en-US": { displayName: "Aviation MRO Operations Workbench" } },
              targetPage: "workshop",
            },
          ],
        });
      }
      return mockJson({});
    });

    const onNavigateModule = vi.fn();
    const onClose = vi.fn();
    render(
      <GlobalSearchDialog
        open
        onClose={onClose}
        session={testSession}
        ontologies={[{ apiName: "mro", displayName: "Aviation MRO", activeVersion: 1, createdAt: "2026-12-31T00:00:00Z" }]}
        onNavigateModule={onNavigateModule}
      />,
    );

    const allKinds = [
      "OBJECT_TYPE",
      "INTERFACE_TYPE",
      "ACTION_TYPE",
      "FUNCTION_TYPE",
      "SKILL_TYPE",
      "AGENT_TYPE",
      "AUTOMATION",
      "EVENT_SUBSCRIPTION",
      "WORKSHOP_APP",
      "PIPELINE",
      "ICEBERG_DATASET",
      "LIVE_REPORT",
      "MEDIA_SET",
      "SAVED_OBJECT_SET",
      "COMPASS_FOLDER",
    ];
    for (const k of allKinds) {
      expect(screen.getByTestId(`search-kind-${k}`)).toBeTruthy();
    }

    await waitFor(() => {
      expect(screen.getByTestId("search-asset-SKILL_TYPE:mro:triageSop")).toBeTruthy();
      expect(screen.getByTestId("search-asset-AUTOMATION:mro:autoAssign")).toBeTruthy();
      expect(screen.getByTestId("search-asset-EVENT_SUBSCRIPTION:mro:woEvents")).toBeTruthy();
      expect(screen.getByTestId("search-asset-SAVED_OBJECT_SET:sos-urgent")).toBeTruthy();
      expect(screen.getByTestId("search-asset-WORKSHOP_APP:mro:mroOperationsWorkbench").textContent).toContain(
        "Aviation MRO Operations Workbench",
      );
    });
    expect(screen.getByTestId("search-asset-WORKSHOP_APP:mro:mroOperationsWorkbench").textContent).not.toContain(
      "航空维修",
    );

    fireEvent.click(screen.getByTestId("search-asset-SAVED_OBJECT_SET:sos-urgent"));
    expect(onNavigateModule).toHaveBeenCalledWith("object-explorer", {
      ontology: "mro",
      objectType: "WorkOrder",
      branchMain: true,
    });
  });

  it("displays resolved dependencies and active asset lock counts in PackageMarketplaceView", async () => {
    vi.spyOn(globalThis, "fetch").mockImplementation((input) => {
      const url = typeof input === "string" ? input : input instanceof Request ? input.url : String(input);
      if (url.includes("/api/v1/packages/releases")) {
        return mockJson({ releases: [] });
      }
      if (url.includes("/api/v1/packages")) {
        return mockJson({
          packages: [
            {
              id: "inst-app",
              packageName: "mro-app-kit",
              packageVersion: "2.0.0",
              sourceOntology: "mro",
              targetOntology: "mro",
              installedVersion: 3,
              status: "ACTIVE",
              manifest: {
                dependencies: [{ name: "mro-core-kit", versionRange: "^1.0.0" }],
              },
              resolvedDependencies: [{ packageName: "mro-core-kit", version: "1.2.0", action: "INSTALL" }],
              ownedAssets: { objectTypes: ["WorkOrder"], actionTypes: ["assignWorkOrder"] },
              installedBy: "alice",
              installedAt: "2026-12-31T10:00:00Z",
            },
            {
              id: "inst-core",
              packageName: "mro-core-kit",
              packageVersion: "1.2.0",
              sourceOntology: "mro",
              targetOntology: "mro",
              installedVersion: 2,
              status: "ACTIVE",
              manifest: { dependencies: [] },
              resolvedDependencies: [],
              ownedAssets: { objectTypes: ["Aircraft"] },
              installedBy: "alice",
              installedAt: "2026-12-31T09:59:00Z",
            },
          ],
        });
      }
      return mockJson({});
    });

    render(
      <ToastProvider>
        <PackageMarketplaceView
          session={testSession}
          ontologies={[{ apiName: "mro", displayName: "Aviation MRO", activeVersion: 3, createdAt: "2026-12-31T00:00:00Z" }]}
        />
      </ToastProvider>,
    );

    await waitFor(() => {
      expect(screen.getByTestId("pkg-tab-installed").textContent).toContain("(2)");
    });
    fireEvent.click(screen.getByTestId("pkg-tab-installed"));

    await waitFor(() => {
      expect(screen.getByTestId("pkg-deps-locks-mro-app-kit")).toBeTruthy();
      expect(screen.getByTestId("pkg-dependency-topology-panel")).toBeTruthy();
    });
    expect(screen.getByTestId("pkg-deps-locks-mro-app-kit").textContent).toContain("mro-core-kit");
    expect(screen.getByTestId("pkg-deps-locks-mro-app-kit").textContent).toContain("1.2.0");
    expect(screen.getByTestId("pkg-deps-locks-mro-app-kit").textContent).toContain("2");
  });
});
