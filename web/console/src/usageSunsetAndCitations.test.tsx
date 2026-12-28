import { fireEvent, render, screen, waitFor } from "@testing-library/react";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import type { SessionConfig } from "./api";
import { AgentGuardrailsPanel } from "./components/AgentGuardrailsPanel";
import { AssetUsageAndSunsetPanel } from "./components/AssetUsageAndSunsetPanel";
import { BranchProtectionPanel } from "./components/BranchProtectionPanel";
import { ToastProvider } from "./design-system";
import { setAppLocale } from "./i18n";
import type { CompiledOntology } from "./types";

const mockSession: SessionConfig = {
  ontology: "mro",
  actor: "alice",
  groups: "sys_admin",
  token: "",
  scenarioId: "",
  branch: "main",
};

const mockOntology: CompiledOntology = {
  apiName: "mro",
  displayName: "MRO",
  version: 5,
  checksum: "sha256:test",
  objectTypes: {},
  linkTypes: {},
  actionTypes: {},
  agentTypes: {
    strictCopilot: {
      apiName: "strictCopilot",
      displayName: "Strict Copilot",
      guardrails: {
        directInjection: "BLOCK",
        indirectInjection: "SANITIZE",
        citationPolicy: "BLOCK_ON_UNVERIFIED",
      },
    },
  },
};

function jsonResp(body: unknown, status = 200): Response {
  return new Response(JSON.stringify(body), {
    status,
    headers: { "Content-Type": "application/json" },
  });
}

describe("AssetUsageAndSunsetPanel, BranchProtection sunset controls & Citation Guardrails UI", () => {
  beforeEach(() => {
    setAppLocale("zh-CN");
  });

  afterEach(() => {
    vi.restoreAllMocks();
    setAppLocale("zh-CN");
  });

  it("renders asset usage telemetry KPIs, deprecated sunset badges, and filters in both zh-CN and en-US", async () => {
    const fetchSpy = vi.spyOn(globalThis, "fetch").mockImplementation(async (input) => {
      const url = typeof input === "string" ? input : input instanceof URL ? input.toString() : input.url;
      if (url.includes("/usage")) {
        return jsonResp({
          ontology: "mro",
          days: 14,
          sinceDate: "2026-12-15",
          totalReads: 120,
          totalWrites: 9,
          totalErrors: 1,
          activeConsumers: 2,
          deprecatedActiveAssets: 1,
          items: [
            {
              assetKind: "Property",
              assetName: "WorkOrder",
              propertyName: "legacyCode",
              status: "DEPRECATED",
              deprecatedReason: "Use id instead",
              replacedBy: "id",
              sunsetAt: "2027-06-01T00:00:00Z",
              readCount: 80,
              writeCount: 0,
              errorCount: 0,
              totalCalls: 80,
              lastSeenAt: "2026-12-28T00:00:00Z",
              consumers: [{ consumerId: "osdk/ts/mro", readCount: 80, writeCount: 0, errorCount: 0, totalCalls: 80, lastSeenAt: "2026-12-28T00:00:00Z" }],
            },
            {
              assetKind: "ActionType",
              assetName: "dispatchOrder",
              status: "ACTIVE",
              readCount: 40,
              writeCount: 9,
              errorCount: 1,
              totalCalls: 49,
              lastSeenAt: "2026-12-28T00:00:00Z",
              consumers: [{ consumerId: "web-console", readCount: 40, writeCount: 9, errorCount: 1, totalCalls: 49, lastSeenAt: "2026-12-28T00:00:00Z" }],
            },
          ],
        });
      }
      return jsonResp({});
    });

    const { rerender } = render(
      <ToastProvider>
        <AssetUsageAndSunsetPanel session={mockSession} />
      </ToastProvider>,
    );

    await waitFor(() => {
      expect(screen.getByTestId("usage-asset-table")).toBeTruthy();
    });
    expect(screen.getByTestId("usage-kpi-reads").textContent).toContain("120");
    expect(screen.getByTestId("usage-kpi-deprecated-active").textContent).toContain("1");
    expect(screen.getByText("WorkOrder.legacyCode")).toBeTruthy();
    expect(screen.getByText(/osdk\/ts\/mro \(80\)/)).toBeTruthy();

    // Toggle deprecated-only filter hides ACTIVE ActionType.
    fireEvent.click(screen.getByTestId("usage-deprecated-only-toggle"));
    expect(screen.queryByText("dispatchOrder")).toBeNull();
    expect(screen.getByText("WorkOrder.legacyCode")).toBeTruthy();

    // Verify default X-Onto-Client: web-console header was injected.
    const firstCallInit = fetchSpy.mock.calls[0]?.[1] as RequestInit | undefined;
    const hdrs = (firstCallInit?.headers ?? {}) as Record<string, string>;
    expect(hdrs["X-Onto-Client"]).toBe("web-console");

    // Switch locale to en-US and verify zero CJK strings in panel.
    setAppLocale("en-US");
    rerender(
      <ToastProvider>
        <AssetUsageAndSunsetPanel session={mockSession} />
      </ToastProvider>,
    );
    await waitFor(() => {
      expect(screen.getByTestId("asset-usage-sunset-panel").textContent).toContain("Active Deprecated Assets");
    });
    expect(/[\u4e00-\u9fff]/.test(screen.getByTestId("asset-usage-sunset-panel").textContent ?? "")).toBe(false);
  });

  it("saves requireCleanSunset and usageLookbackDays in BranchProtectionPanel", async () => {
    let savedBody: Record<string, unknown> | null = null;
    vi.spyOn(globalThis, "fetch").mockImplementation(async (_input, init) => {
      if (init?.method === "PUT") {
        savedBody = JSON.parse(String(init.body ?? "{}")) as Record<string, unknown>;
        return jsonResp({
          ontology: "mro",
          ...savedBody,
          updatedBy: "alice",
        });
      }
      return jsonResp({
        ontology: "mro",
        mode: "PROTECTED",
        minApprovals: 1,
        minApprovalsForBreaking: 2,
        requireBreakingAck: true,
        disallowSelfApproval: true,
        dismissStaleApprovals: true,
        requireSdkCompat: true,
        requireCleanSunset: false,
        usageLookbackDays: 14,
        evalGateMode: "replay",
        contributorGroups: [],
        reviewerGroups: [],
        mergerGroups: [],
        bypassGroups: [],
      });
    });

    render(
      <ToastProvider>
        <BranchProtectionPanel session={mockSession} />
      </ToastProvider>,
    );

    await waitFor(() => {
      expect(screen.getByTestId("protection-require-clean-sunset")).toBeTruthy();
    });

    fireEvent.click(screen.getByTestId("protection-require-clean-sunset"));
    fireEvent.change(screen.getByTestId("protection-usage-lookback-days"), { target: { value: "30" } });
    fireEvent.click(screen.getByRole("button", { name: /保存保护策略/ }));

    await waitFor(() => {
      expect(savedBody).not.toBeNull();
    });
    expect(savedBody?.["requireCleanSunset"]).toBe(true);
    expect(savedBody?.["usageLookbackDays"]).toBe(30);
  });

  it("renders UNVERIFIED_CITATION audit events and citationPolicy badge in AgentGuardrailsPanel", async () => {
    vi.spyOn(globalThis, "fetch").mockImplementation(async (input) => {
      const url = typeof input === "string" ? input : input instanceof URL ? input.toString() : input.url;
      if (url.includes("/security/events")) {
        return jsonResp({
          events: [
            {
              id: "sev-cit-1",
              ontology: "mro",
              agentType: "strictCopilot",
              actorId: "alice",
              category: "UNVERIFIED_CITATION",
              severity: "HIGH",
              actionTaken: "BLOCKED",
              detectorRule: "grounded_citation_verifier",
              excerptRedacted: "1 unverified citation(s) under BLOCK_ON_UNVERIFIED",
              createdAt: "2026-12-28T00:00:00Z",
            },
          ],
        });
      }
      if (url.includes("/providers/health")) {
        return jsonResp({ health: { fallbackChain: [], endpoints: [] } });
      }
      return jsonResp({});
    });

    render(
      <ToastProvider>
        <AgentGuardrailsPanel ontology={mockOntology} session={mockSession} />
      </ToastProvider>,
    );

    await waitFor(() => {
      expect(screen.getByTestId("guardrail-citation-policy-pill")).toBeTruthy();
      expect(screen.getByText("grounded_citation_verifier")).toBeTruthy();
    });
  });
});
