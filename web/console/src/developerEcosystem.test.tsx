import { fireEvent, render, screen, waitFor } from "@testing-library/react";
import { describe, expect, it, vi } from "vitest";
import { ToastProvider } from "./design-system";
import i18n from "./i18n";
import { enUS } from "./i18n/en-US";
import { zhCN } from "./i18n/zh-CN";
import { DeveloperConsoleView } from "./modules/DeveloperConsoleView";
import { PackageMarketplaceView } from "./modules/PackageMarketplaceView";
import type { CompiledOntology } from "./types";

const mockSession = {
  ontology: "mro",
  scenarioId: "",
  actor: "alice",
  groups: "sys_admin",
  token: "test-jwt",
  orgId: "default",
};

const mockOntology: CompiledOntology = {
  apiName: "mro",
  displayName: "MRO",
  version: 5,
  objectTypes: {
    WorkOrder: {
      apiName: "WorkOrder",
      displayName: "Work Order",
      primaryKey: "workOrderId",
      titleProperty: "summary",
      properties: {},
      propertyOrder: [],
    },
    Technician: {
      apiName: "Technician",
      displayName: "Technician",
      primaryKey: "technicianId",
      titleProperty: "name",
      properties: {},
      propertyOrder: [],
    },
    Aircraft: {
      apiName: "Aircraft",
      displayName: "Aircraft",
      primaryKey: "tailNumber",
      titleProperty: "tailNumber",
      properties: {},
      propertyOrder: [],
    },
  },
  interfaceTypes: {
    StatusTracked: { apiName: "StatusTracked", displayName: "Status Tracked", properties: {}, propertyOrder: [] },
  },
  linkTypes: {
    workOrderTechnician: {
      apiName: "workOrderTechnician",
      from: { objectType: "WorkOrder", apiName: "technician", cardinality: "ONE" },
      to: { objectType: "Technician", apiName: "workOrders", cardinality: "MANY" },
    },
  },
  actionTypes: {
    assignWorkOrder: {
      apiName: "assignWorkOrder",
      displayName: "Assign Work Order",
      parameters: {},
      paramOrder: [],
      rules: [],
    },
  },
  functionTypes: {
    triageWorkOrderLogic: {
      apiName: "triageWorkOrderLogic",
      displayName: "Triage Work Order Logic",
      parameters: {},
      paramOrder: [],
      output: { type: { kind: "value", value: { base: "string" } } },
    },
  },
  agentTypes: {
    mroCopilot: {
      apiName: "mroCopilot",
      displayName: "MRO Copilot",
    } as never,
  },
};

describe("Developer Ecosystem bilingual i18n symmetry & purity", () => {
  it("keeps developer and packages dictionaries 100% symmetric with zero CJK in en-US", () => {
    const devZhKeys = Object.keys(zhCN.developer).sort();
    const devEnKeys = Object.keys(enUS.developer).sort();
    expect(devZhKeys).toEqual(devEnKeys);

    const pkgZhKeys = Object.keys(zhCN.packages).sort();
    const pkgEnKeys = Object.keys(enUS.packages).sort();
    expect(pkgZhKeys).toEqual(pkgEnKeys);

    expect(zhCN.nav.developer).toBeTruthy();
    expect(enUS.nav.developer).toBeTruthy();

    const cjk = /[\u4e00-\u9fff]/;
    for (const [k, v] of Object.entries(enUS.developer)) {
      expect(cjk.test(v), `enUS.developer.${k} must not contain CJK`).toBe(false);
    }
    for (const [k, v] of Object.entries(enUS.packages)) {
      expect(cjk.test(v), `enUS.packages.${k} must not contain CJK`).toBe(false);
    }
  });
});

describe("DeveloperConsoleView & PackageMarketplaceView interactions", () => {
  it("renders SDK apps, closure badges, drift alert, code preview, and release publish", async () => {
    await i18n.changeLanguage("en-US");
    const apps = [
      {
        id: "sdkapp_1",
        orgId: "default",
        ontology: "mro",
        apiName: "dispatch-mobile",
        displayName: "Dispatch Mobile",
        oauthClientId: "mro-app",
        objectTypes: ["WorkOrder"],
        interfaces: [],
        linkTypes: [],
        actionTypes: ["assignWorkOrder"],
        functionTypes: [],
        latestSdkVersion: "1.0.0",
        createdBy: "alice",
        updatedBy: "alice",
        createdAt: "2026-12-22T00:00:00Z",
        updatedAt: "2026-12-22T00:00:00Z",
        ontologyVersion: 5,
        closure: {
          explicitObjectTypes: ["WorkOrder"],
          inferredObjectTypes: ["Technician"],
          explicitInterfaces: [],
          inferredInterfaces: ["StatusTracked"],
          explicitLinkTypes: [],
          inferredLinkTypes: [],
          explicitActionTypes: ["assignWorkOrder"],
          explicitFunctionTypes: [],
        },
        drift: [],
        driftCount: 0,
      },
    ];
    const releases: Array<Record<string, unknown>> = [];

    const fetchMock = vi.spyOn(globalThis, "fetch").mockImplementation(async (input, init) => {
      const url = typeof input === "string" ? input : input instanceof URL ? input.toString() : input.url;
      const method = (init?.method || "GET").toUpperCase();
      if (url.endsWith("/sdkApps") && method === "GET") {
        return new Response(JSON.stringify({ applications: apps }), { status: 200 });
      }
      if (url.includes("/sdkApps/sdkapp_1/generate?format=json") && method === "POST") {
        return new Response(JSON.stringify({
          lang: "react",
          filename: "dispatch-mobile-1.0.0-react.ts",
          contentType: "text/typescript",
          checksumSha256: "abcdef0123456789",
          ontologyVersion: 5,
          sdkVersion: "1.0.0",
          closure: apps[0].closure,
          drift: [],
          isBinary: false,
          code: "export function useWorkOrderSearch() { return []; }",
        }), { status: 200 });
      }
      if (url.endsWith("/sdkApps/sdkapp_1/releases") && method === "GET") {
        return new Response(JSON.stringify({ releases }), { status: 200 });
      }
      if (url.endsWith("/sdkApps/sdkapp_1/releases") && method === "POST") {
        const rel = {
          id: "sdkrel_1",
          orgId: "default",
          appId: "sdkapp_1",
          ontology: "mro",
          sdkVersion: "1.0.1",
          ontologyVersion: 5,
          languages: ["ts", "react", "react-package"],
          scopeSnapshot: apps[0].closure,
          checksumSha256: "deadbeef01234567",
          notes: "Initial release",
          createdBy: "alice",
          createdAt: "2026-12-22T01:00:00Z",
        };
        releases.push(rel);
        return new Response(JSON.stringify(rel), { status: 201 });
      }
      return new Response("{}", { status: 200 });
    });

    render(
      <ToastProvider>
        <DeveloperConsoleView session={mockSession} ontology={mockOntology} />
      </ToastProvider>,
    );

    await waitFor(() => {
      expect(screen.getByTestId("sdk-app-row-dispatch-mobile")).toBeTruthy();
    });
    // Transitive closure auto-inferred Technician must be visible.
    expect(screen.getByText(/Technician · Auto-Inferred Dependency/)).toBeTruthy();

    // Switch to Code Preview & verify generated React Hook snippet renders.
    fireEvent.click(screen.getByTestId("dev-tab-code"));
    await waitFor(() => {
      expect(screen.getByTestId("sdk-code-preview").textContent).toContain("useWorkOrderSearch");
    });

    // Switch to Releases tab & publish immutable release 1.0.1.
    fireEvent.click(screen.getByTestId("dev-tab-releases"));
    await waitFor(() => {
      expect(screen.getByTestId("sdk-publish-release-btn")).toBeTruthy();
    });
    fireEvent.click(screen.getByTestId("sdk-publish-release-btn"));
    await waitFor(() => {
      expect(screen.getByTestId("sdk-release-row-1.0.1")).toBeTruthy();
    });

    fetchMock.mockRestore();
  });

  it("scopes AI Agents and Media Sets opt-in with least-privilege persistence across locales", async () => {
    await i18n.changeLanguage("zh-CN");
    let capturedBody: Record<string, unknown> | null = null;
    const apps: Array<Record<string, unknown>> = [];

    const fetchMock = vi.spyOn(globalThis, "fetch").mockImplementation(async (input, init) => {
      const url = typeof input === "string" ? input : input instanceof URL ? input.toString() : input.url;
      const method = (init?.method || "GET").toUpperCase();
      if (url.endsWith("/sdkApps") && method === "GET") {
        return new Response(JSON.stringify({ applications: apps }), { status: 200 });
      }
      if (url.endsWith("/sdkApps") && method === "POST") {
        capturedBody = JSON.parse(String(init?.body || "{}")) as Record<string, unknown>;
        const created = {
          id: "sdkapp_ai",
          orgId: "default",
          ontology: "mro",
          apiName: capturedBody.apiName,
          displayName: capturedBody.displayName || capturedBody.apiName,
          objectTypes: capturedBody.objectTypes || [],
          interfaces: [],
          linkTypes: [],
          actionTypes: capturedBody.actionTypes || [],
          functionTypes: [],
          agentTypes: capturedBody.agentTypes || [],
          includeMediaSets: Boolean(capturedBody.includeMediaSets),
          latestSdkVersion: "0.1.0",
          createdBy: "alice",
          updatedBy: "alice",
          createdAt: "2026-12-24T00:00:00Z",
          updatedAt: "2026-12-24T00:00:00Z",
          ontologyVersion: 5,
          closure: {
            explicitObjectTypes: capturedBody.objectTypes || [],
            inferredObjectTypes: [],
            explicitInterfaces: [],
            inferredInterfaces: [],
            explicitLinkTypes: [],
            inferredLinkTypes: [],
            explicitActionTypes: capturedBody.actionTypes || [],
            explicitFunctionTypes: [],
            explicitAgentTypes: capturedBody.agentTypes || [],
            includeMediaSets: Boolean(capturedBody.includeMediaSets),
          },
          drift: [],
          driftCount: 0,
        };
        apps.push(created);
        return new Response(JSON.stringify(created), { status: 201 });
      }
      return new Response("{}", { status: 200 });
    });

    render(
      <ToastProvider>
        <DeveloperConsoleView session={mockSession} ontology={mockOntology} />
      </ToastProvider>,
    );

    fireEvent.click(screen.getByTestId("sdk-new-app-btn"));
    fireEvent.change(screen.getByTestId("sdk-app-apiname-input"), { target: { value: "copilot-workbench" } });
    fireEvent.click(screen.getByTestId("scope-agentTypes-mroCopilot"));
    fireEvent.click(screen.getByTestId("scope-include-media-sets"));
    fireEvent.click(screen.getByTestId("sdk-save-app-btn"));

    await waitFor(() => {
      expect(screen.getByTestId("sdk-app-row-copilot-workbench")).toBeTruthy();
    });
    expect(capturedBody).toMatchObject({
      apiName: "copilot-workbench",
      agentTypes: ["mroCopilot"],
      includeMediaSets: true,
    });
    expect(screen.getByText(/mroCopilot · 显式勾选/)).toBeTruthy();
    expect(screen.getAllByText(/已启用媒体集/).length).toBeGreaterThanOrEqual(1);

    fetchMock.mockRestore();
  });

  it("renders Package Marketplace registry, topological plan, upgrade, and rollback", async () => {
    await i18n.changeLanguage("zh-CN");
    const fetchMock = vi.spyOn(globalThis, "fetch").mockImplementation(async (input, init) => {
      const url = typeof input === "string" ? input : input instanceof URL ? input.toString() : input.url;
      const method = (init?.method || "GET").toUpperCase();
      if (url.includes("/api/v1/packages/releases") && method === "GET") {
        return new Response(JSON.stringify({
          releases: [
            {
              id: "pkgrel_2",
              orgId: "default",
              packageName: "core-assets",
              packageVersion: "1.1.0",
              sourceOntology: "core_assets",
              formatVersion: "2",
              checksumSha256: "aaaa1111bbbb2222",
              archiveSize: 2048,
              manifest: { name: "core-assets", version: "1.1.0", formatVersion: "2", sourceOntology: "core_assets", createdAt: "2026-12-22T00:00:00Z", checksumSha256: "aaaa1111bbbb2222", files: [] },
              dependencies: [],
              ownedAssets: { objectTypes: ["Asset"] },
              yanked: false,
              publishedBy: "alice",
              publishedAt: "2026-12-22T01:00:00Z",
            },
            {
              id: "pkgrel_1",
              orgId: "default",
              packageName: "ops-extension",
              packageVersion: "1.0.0",
              sourceOntology: "ops_ext",
              formatVersion: "2",
              checksumSha256: "cccc3333dddd4444",
              archiveSize: 1536,
              manifest: { name: "ops-extension", version: "1.0.0", formatVersion: "2", sourceOntology: "ops_ext", createdAt: "2026-12-22T00:00:00Z", checksumSha256: "cccc3333dddd4444", files: [] },
              dependencies: [{ name: "core-assets", versionRange: "^1.0.0" }],
              ownedAssets: { objectTypes: ["Inspection"], linkTypes: ["assetInspections"] },
              yanked: false,
              publishedBy: "alice",
              publishedAt: "2026-12-22T00:30:00Z",
            },
          ],
        }), { status: 200 });
      }
      if (url.endsWith("/api/v1/packages") && method === "GET") {
        return new Response(JSON.stringify({
          packages: [
            {
              id: "pkg_1",
              orgId: "default",
              packageName: "core-assets",
              packageVersion: "1.0.0",
              sourceOntology: "core_assets",
              targetOntology: "plant_ops",
              installedVersion: 1,
              checksumSha256: "9999888877776666",
              manifest: { name: "core-assets", version: "1.0.0", formatVersion: "2", sourceOntology: "core_assets", createdAt: "2026-12-22T00:00:00Z", checksumSha256: "9999888877776666", files: [] },
              installedBy: "alice",
              installedAt: "2026-12-22T00:00:00Z",
              status: "ACTIVE",
              previousInstallId: "pkg_0",
            },
          ],
        }), { status: 200 });
      }
      if (url.endsWith("/api/v1/packages/plan") && method === "POST") {
        return new Response(JSON.stringify({
          packageName: "ops-extension",
          packageVersion: "1.0.0",
          targetOntology: "plant_ops",
          steps: [
            { packageName: "core-assets", version: "1.1.0", action: "UPGRADE", source: "REGISTRY" },
            { packageName: "ops-extension", version: "1.0.0", action: "INSTALL", source: "REGISTRY" },
          ],
          ownershipConflicts: [],
          bindings: [],
          manifest: { name: "ops-extension", version: "1.0.0", formatVersion: "2", sourceOntology: "ops_ext", createdAt: "2026-12-22T00:00:00Z", checksumSha256: "cccc3333dddd4444", files: [{ path: "a.yaml", sha256: "x", size: 10 }] },
        }), { status: 200 });
      }
      return new Response("{}", { status: 200 });
    });

    render(
      <ToastProvider>
        <PackageMarketplaceView
          session={mockSession}
          ontologies={[{ apiName: "mro", displayName: "MRO", activeVersion: 5, createdAt: "2026-12-22T00:00:00Z" }]}
        />
      </ToastProvider>,
    );

    // Switch to Release Registry tab and confirm published releases load.
    fireEvent.click(screen.getByTestId("pkg-tab-registry"));
    await waitFor(() => {
      expect(screen.getByTestId("pkg-release-ops-extension-1.0.0")).toBeTruthy();
    });

    // Click "Plan & Install" on ops-extension@1.0.0 and confirm topological steps render.
    fireEvent.click(screen.getByTestId("pkg-plan-rel-ops-extension-1.0.0"));
    await waitFor(() => {
      expect(screen.getByText(/core-assets@1.1.0/)).toBeTruthy();
      expect(screen.getAllByText(/ops-extension@1.0.0/).length).toBeGreaterThanOrEqual(1);
    });

    // Switch to Installed Lifecycle tab and confirm Upgrade + Rollback actions appear for core-assets@1.0.0.
    fireEvent.click(screen.getByTestId("pkg-tab-installed"));
    await waitFor(() => {
      expect(screen.getByTestId("pkg-upgrade-core-assets")).toBeTruthy();
      expect(screen.getByTestId("pkg-rollback-core-assets")).toBeTruthy();
    });

    fetchMock.mockRestore();
  });
});
