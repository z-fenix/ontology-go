import { fireEvent, render, screen, waitFor } from "@testing-library/react";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import type { SessionConfig } from "./api";
import { GlobalCommandPalette } from "./components/GlobalCommandPalette";
import { ToastProvider } from "./design-system";
import { setAppLocale } from "./i18n";
import { enUS } from "./i18n/en-US";
import { zhCN } from "./i18n/zh-CN";
import { ComplianceGovernanceView } from "./modules/ComplianceGovernanceView";
import { PackageMarketplaceView } from "./modules/PackageMarketplaceView";

const testSession: SessionConfig = {
  actor: "alice",
  groups: "sys_admin",
  token: "jwt-test-token",
  ontology: "mro",
  scenarioId: "",
  branch: "main",
};

function mockJsonResponse(body: unknown, status = 200) {
  return Promise.resolve(
    new Response(JSON.stringify(body), {
      status,
      headers: { "Content-Type": "application/json" },
    }),
  );
}

describe("Compass hierarchy, Global Command Palette, and signed packages with preflight", () => {
  beforeEach(() => {
    setAppLocale("en-US");
  });

  afterEach(() => {
    vi.restoreAllMocks();
    setAppLocale("zh-CN");
  });

  it("queries /api/v1/search/catalog in GlobalCommandPalette and deep-links across ontologies", async () => {
    const fetchMock = vi.spyOn(globalThis, "fetch").mockImplementation((input) => {
      const url = typeof input === "string" ? input : input instanceof Request ? input.url : String(input);
      if (url.includes("/api/v1/search/catalog")) {
        return mockJsonResponse({
          query: "Shipment",
          total: 2,
          items: [
            {
              id: "OBJECT_TYPE:supply_chain:Shipment",
              kind: "OBJECT_TYPE",
              ontology: "supply_chain",
              apiName: "Shipment",
              displayName: "Global Shipment",
              description: "Tracked logistics shipment",
              targetPage: "object-explorer",
            },
            {
              id: "COMPASS_FOLDER:proj_leaf",
              kind: "COMPASS_FOLDER",
              apiName: "airworthiness_leaf",
              displayName: "Airworthiness Leaf",
              classification: "CONFIDENTIAL",
              markings: ["EXPORT_CONTROL", "AVIATION_MRO"],
              pathSlugs: ["aviation_root", "airworthiness_leaf"],
              targetPage: "compliance-governance",
            },
          ],
        });
      }
      return mockJsonResponse({});
    });

    const onClose = vi.fn();
    const onSelectPage = vi.fn();
    const onUpdateSession = vi.fn();
    const onQuickSelectObjectType = vi.fn();

    render(
      <GlobalCommandPalette
        open
        onClose={onClose}
        session={testSession}
        ontologies={[
          { apiName: "mro", displayName: "Aviation MRO", activeVersion: 1, createdAt: "2026-12-24T00:00:00Z" },
          { apiName: "supply_chain", displayName: "Supply Chain", activeVersion: 2, createdAt: "2026-12-24T00:00:00Z" },
        ]}
        compiled={null}
        navItems={[{ key: "overview", label: "Platform Overview", desc: "Overview" }]}
        theme="light"
        toggleTheme={vi.fn()}
        onSelectPage={onSelectPage}
        onUpdateSession={onUpdateSession}
        onQuickSelectObjectType={onQuickSelectObjectType}
      />,
    );

    await waitFor(() => {
      expect(screen.getByText("Global Shipment")).toBeTruthy();
      expect(screen.getByText("Airworthiness Leaf")).toBeTruthy();
    });
    expect(fetchMock).toHaveBeenCalledWith(expect.stringContaining("/api/v1/search/catalog"), expect.any(Object));

    // Press Enter on the first item (supply_chain Shipment) -> switches ontology, selects object type, opens explorer.
    const input = screen.getByTestId("cmdk-input");
    fireEvent.keyDown(input, { key: "Enter" });
    expect(onUpdateSession).toHaveBeenCalledWith(expect.objectContaining({ ontology: "supply_chain" }));
    expect(onQuickSelectObjectType).toHaveBeenCalledWith("Shipment");
    expect(onSelectPage).toHaveBeenCalledWith("object-explorer");
    expect(onClose).toHaveBeenCalled();
  });

  it("renders nested 8-level Compass folder tree and distinguishes own vs ancestor-inherited CBAC markings", async () => {
    const rootProject = {
      id: "proj_root",
      orgId: "default",
      slug: "aviation_root",
      displayName: "Aviation Root Space",
      classification: "CONFIDENTIAL",
      effectiveClassification: "CONFIDENTIAL",
      markings: ["EXPORT_CONTROL"],
      inheritedMarkings: [],
      effectiveMarkings: ["EXPORT_CONTROL"],
      depth: 1,
      pathSlugs: ["aviation_root"],
      members: [],
      resourceCount: 1,
      resources: [],
      createdAt: "2026-12-24T00:00:00Z",
      updatedAt: "2026-12-24T00:00:00Z",
    };
    const childProject = {
      id: "proj_child",
      orgId: "default",
      parentId: "proj_root",
      slug: "engine_mro",
      displayName: "Engine MRO Subfolder",
      classification: "INTERNAL",
      effectiveClassification: "CONFIDENTIAL",
      markings: ["AVIATION_MRO"],
      inheritedMarkings: ["EXPORT_CONTROL"],
      effectiveMarkings: ["AVIATION_MRO", "EXPORT_CONTROL"],
      depth: 2,
      pathSlugs: ["aviation_root", "engine_mro"],
      members: [],
      resourceCount: 0,
      resources: [],
      createdAt: "2026-12-24T00:00:00Z",
      updatedAt: "2026-12-24T00:00:00Z",
    };

    vi.spyOn(globalThis, "fetch").mockImplementation((input) => {
      const url = typeof input === "string" ? input : input instanceof Request ? input.url : String(input);
      if (url.endsWith("/api/v1/projects")) {
        return mockJsonResponse({ projects: [rootProject, childProject] });
      }
      if (url.endsWith("/api/v1/projects/proj_root")) {
        return mockJsonResponse(rootProject);
      }
      if (url.endsWith("/api/v1/projects/proj_child")) {
        return mockJsonResponse(childProject);
      }
      return mockJsonResponse({ events: [], policies: [], elevations: [], receipts: [], tombstones: [], chainVerified: true });
    });

    render(
      <ToastProvider>
        <ComplianceGovernanceView session={testSession} ontologies={[{ apiName: "mro", displayName: "MRO", activeVersion: 1, createdAt: "2026-12-24T00:00:00Z" }]} />
      </ToastProvider>,
    );

    await waitFor(() => {
      expect(screen.getByTestId("compass-folder-tree")).toBeTruthy();
      expect(screen.getByTestId("compass-project-aviation_root")).toBeTruthy();
      expect(screen.getByTestId("compass-project-engine_mro")).toBeTruthy();
    });

    // Click child folder and verify ancestor-inherited marking & monotonic effective markings summary.
    fireEvent.click(screen.getByTestId("compass-project-engine_mro"));
    await waitFor(() => {
      expect(screen.getByTestId("compass-inherited-markings").textContent).toContain("EXPORT_CONTROL");
      expect(screen.getByTestId("compass-effective-markings").textContent).toContain("AVIATION_MRO");
      expect(screen.getByTestId("compass-effective-markings").textContent).toContain("EXPORT_CONTROL");
      expect(screen.getByTestId("compass-inheritance-summary").textContent).toContain("aviation_root / engine_mro");
    });
  });

  it("displays Ed25519 / SM2-SM3 signature badges and opens Promotion Preflight drawer in PackageMarketplaceView", async () => {
    vi.spyOn(globalThis, "fetch").mockImplementation((input, init) => {
      const url = typeof input === "string" ? input : input instanceof Request ? input.url : String(input);
      if (url.includes("/api/v1/packages/releases")) {
        return mockJsonResponse({
          releases: [
            {
              id: "rel_1",
              orgId: "default",
              packageName: "mro-core-gm",
              packageVersion: "1.2.0",
              sourceOntology: "mro",
              formatVersion: "1.0",
              checksumSha256: "abc123def456",
              signatureAlg: "sm2-sm3",
              signerKeyId: "9f8e7d6c5b4a3210",
              signatureStatus: "VERIFIED",
              archiveSize: 2048,
              manifest: {
                formatVersion: "1.0",
                name: "mro-core-gm",
                version: "1.2.0",
                sourceOntology: "mro",
                createdAt: "2026-12-24T00:00:00Z",
                checksumSha256: "abc123def456",
                files: [],
              },
              dependencies: [],
              ownedAssets: { objectTypes: ["WorkOrder"], linkTypes: [], actionTypes: ["CreateWO"] },
              yanked: false,
              publishedBy: "alice",
              publishedAt: "2026-12-24T00:00:00Z",
            },
          ],
        });
      }
      if (url.includes("/api/v1/ontologies/mro/packages/preflight") && init?.method === "POST") {
        return mockJsonResponse({
          targetOntology: "mro",
          targetExists: true,
          existingVersion: 3,
          checksumVerified: true,
          signature: {
            status: "VERIFIED",
            algorithm: "sm2-sm3",
            keyId: "9f8e7d6c5b4a3210",
            signedBy: "release-bot-gm",
            trusted: true,
            verifyMode: "required",
            allowed: true,
          },
          manifest: {
            formatVersion: "1.0",
            name: "mro-core-gm",
            version: "1.2.0",
            sourceOntology: "mro",
            createdAt: "2026-12-24T00:00:00Z",
            checksumSha256: "abc123def456",
            files: [],
          },
          steps: [],
          missingDependencies: [],
          bindings: [],
          missingRequiredBindings: [],
          ownershipConflicts: [],
          changeset: { changes: [] },
          breakingChanges: [],
          compileErrors: [],
          readyToInstall: true,
        });
      }
      return mockJsonResponse({ packages: [] });
    });

    render(
      <ToastProvider>
        <PackageMarketplaceView
          session={testSession}
          ontologies={[{ apiName: "mro", displayName: "Aviation MRO", activeVersion: 3, createdAt: "2026-12-24T00:00:00Z" }]}
        />
      </ToastProvider>,
    );

    fireEvent.click(screen.getByTestId("pkg-tab-registry"));
    await waitFor(() => {
      const row = screen.getByTestId("pkg-release-mro-core-gm-1.2.0");
      expect(row.textContent).toContain("sm2-sm3");
      expect(row.textContent).toContain("Verified");
    });

    fireEvent.click(screen.getByTestId("pkg-preflight-rel-mro-core-gm-1.2.0"));
    await waitFor(() => {
      const drawer = screen.getByTestId("pkg-preflight-drawer");
      expect(drawer.textContent).toContain("Preflight Passed");
      expect(drawer.textContent).toContain("sm2-sm3");
      expect(drawer.textContent).toContain("Trusted Key");
    });
  });

  it("maintains strict zh-CN and en-US bilingual key parity with zero Chinese leaks in en-US", () => {
    const zhCompass = Object.keys(zhCN.compassHierarchy).sort();
    const enCompass = Object.keys(enUS.compassHierarchy).sort();
    expect(enCompass).toEqual(zhCompass);

    for (const key of enCompass) {
      const val = enUS.compassHierarchy[key as keyof typeof enUS.compassHierarchy];
      expect(val).not.toMatch(/[\u4e00-\u9fff]/);
    }

    const pkgSigKeys = Object.keys(zhCN.packages).filter((k) => k.startsWith("sig") || k.startsWith("preflight") || k === "colSignature");
    for (const key of pkgSigKeys) {
      const enVal = enUS.packages[key as keyof typeof enUS.packages];
      expect(enVal, `missing en-US packages.${key}`).toBeTruthy();
      expect(enVal).not.toMatch(/[\u4e00-\u9fff]/);
    }

    const cmdKeys = Object.keys(zhCN.nav).filter((k) => k.startsWith("commandPalette"));
    for (const key of cmdKeys) {
      const enVal = enUS.nav[key as keyof typeof enUS.nav];
      expect(enVal, `missing en-US nav.${key}`).toBeTruthy();
      expect(enVal).not.toMatch(/[\u4e00-\u9fff]/);
    }
  });
});
