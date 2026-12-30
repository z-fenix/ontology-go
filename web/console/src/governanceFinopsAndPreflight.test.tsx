import { fireEvent, render, screen, waitFor } from "@testing-library/react";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import i18n from "./i18n";
import { ToastProvider } from "./design-system";
import { ModernToastProvider } from "./primitives";
import { AccessRecertificationPanel } from "./components/AccessRecertificationPanel";
import { FinOpsAttributionPanel } from "./components/FinOpsAttributionPanel";
import { NotificationsHubPage } from "./workspace/NotificationsHubPage";
import { PackageMarketplaceView } from "./modules/PackageMarketplaceView";
import type { SessionConfig } from "./api";

const mockSession: SessionConfig = {
  ontology: "mro",
  actor: "admin",
  groups: "sys_admin,onto-owners",
  token: "test-token",
  scenarioId: "",
};

function jsonResponse(body: unknown, status = 200) {
  return new Response(JSON.stringify(body), {
    status,
    headers: { "Content-Type": "application/json" },
  });
}

describe("Access Recertification, WeCom/Webhook, FinOps & Promotion Preflight UI", () => {
  beforeEach(async () => {
    await i18n.changeLanguage("en-US");
  });

  afterEach(() => {
    vi.restoreAllMocks();
  });

  it("renders AccessRecertificationPanel, handles 403 SELF_REVIEW_FORBIDDEN, sweeps expired grants, and displays SM3 receipt hash", async () => {
    let sealed = false;
    const fetchMock = vi.spyOn(globalThis, "fetch").mockImplementation(async (input, init) => {
      const url = typeof input === "string" ? input : input.toString();
      const method = init?.method || "GET";
      if (url.endsWith("/access-reviews/campaigns") && method === "GET") {
        return jsonResponse({
          campaigns: [
            {
              id: "arc_1",
              orgId: "default",
              name: "Q4 Marking Review",
              scopeKind: "MARKING",
              status: sealed ? "SEALED" : "OPEN",
              createdBy: "admin",
              hashAlgorithm: "SM3",
              revokedCount: sealed ? 1 : 0,
              keptCount: 0,
              totalItems: 1,
              pendingItems: sealed ? 0 : 1,
              receiptHash: sealed ? "a".repeat(64) : "",
              prevReceiptHash: sealed ? "b".repeat(64) : "",
              createdAt: "2026-12-30T00:00:00Z",
              updatedAt: "2026-12-30T00:00:00Z",
            },
          ],
        });
      }
      if (url.endsWith("/access-reviews/campaigns/arc_1") && method === "GET") {
        return jsonResponse({
          campaign: {
            id: "arc_1",
            orgId: "default",
            name: "Q4 Marking Review",
            scopeKind: "MARKING",
            status: sealed ? "SEALED" : "OPEN",
            createdBy: "admin",
            sealedBy: sealed ? "admin" : "",
            hashAlgorithm: "SM3",
            revokedCount: sealed ? 1 : 0,
            keptCount: 0,
            totalItems: 1,
            pendingItems: sealed ? 0 : 1,
            receiptHash: sealed ? "a".repeat(64) : "",
            prevReceiptHash: sealed ? "b".repeat(64) : "",
            createdAt: "2026-12-30T00:00:00Z",
            updatedAt: "2026-12-30T00:00:00Z",
          },
          items: [
            {
              id: "ari_1",
              orgId: "default",
              campaignId: "arc_1",
              grantKind: "PRINCIPAL_MARKING",
              targetId: "m_1",
              targetLabel: "TOP_SECRET",
              subjectType: "user",
              subjectId: "u_admin",
              decision: sealed ? "REVOKE" : "PENDING",
              revokedApplied: sealed,
              createdAt: "2026-12-30T00:00:00Z",
            },
          ],
        });
      }
      if (url.includes("/items/ari_1/decide")) {
        return jsonResponse({ errorCode: "SELF_REVIEW_FORBIDDEN", message: "SELF_REVIEW_FORBIDDEN" }, 403);
      }
      if (url.endsWith("/grants/sweep-expired")) {
        return jsonResponse({
          sweptAt: "2026-12-30T01:00:00Z",
          groupMembersRevoked: 1,
          rolesRevoked: 2,
          markingsRevoked: 1,
          cipherLicensesRevoked: 0,
          totalRevoked: 4,
        });
      }
      if (url.endsWith("/access-reviews/campaigns/arc_1/seal")) {
        sealed = true;
        return jsonResponse({
          campaign: {
            id: "arc_1",
            orgId: "default",
            name: "Q4 Marking Review",
            scopeKind: "MARKING",
            status: "SEALED",
            createdBy: "admin",
            sealedBy: "admin",
            hashAlgorithm: "SM3",
            revokedCount: 1,
            keptCount: 0,
            receiptHash: "a".repeat(64),
            prevReceiptHash: "b".repeat(64),
            createdAt: "2026-12-30T00:00:00Z",
            updatedAt: "2026-12-30T00:00:00Z",
          },
          items: [],
        });
      }
      return jsonResponse({});
    });

    render(
      <ToastProvider>
        <AccessRecertificationPanel session={mockSession} />
      </ToastProvider>,
    );

    await waitFor(() => expect(screen.getByTestId("recert-item-ari_1")).toBeTruthy());

    // Self-review attempt displays 403 separation-of-duties banner.
    fireEvent.click(screen.getByTestId("recert-keep-ari_1"));
    await waitFor(() => {
      expect(screen.getByTestId("recert-error-banner").textContent).toContain("SELF_REVIEW_FORBIDDEN");
    });

    // Sweep expired grants shows summary callout.
    fireEvent.click(screen.getByTestId("iam-sweep-expired-btn"));
    await waitFor(() => {
      expect(screen.getByTestId("iam-sweep-result-callout").textContent).toContain("4 revoked");
    });

    // Seal campaign displays SM3 tamper-evident receipt hash.
    fireEvent.click(screen.getByTestId("recert-seal-btn"));
    await waitFor(() => {
      expect(screen.getByTestId("recert-receipt-callout").textContent).toContain("SM3");
      expect(screen.getByTestId("recert-receipt-callout").textContent).toContain("a".repeat(64));
    });
    expect(fetchMock).toHaveBeenCalled();
  });

  it("renders FinOpsAttributionPanel in both en-US and zh-CN with ontology, consumer, and model breakdowns", async () => {
    vi.spyOn(globalThis, "fetch").mockResolvedValue(
      jsonResponse({
        orgId: "default",
        windowDays: 30,
        since: "2026-12-01",
        generatedAt: "2026-12-30T00:00:00Z",
        totals: {
          apiReads: 500,
          apiWrites: 50,
          apiErrors: 2,
          apiCalls: 550,
          activeConsumers: 1,
          aiRequests: 14,
          aiInputTokens: 4000,
          aiOutputTokens: 1200,
          aiCacheReadTokens: 300,
          aiTotalTokens: 5200,
          aiCostCny: 0.482,
          pipelineRuns: 6,
          pipelineFailed: 0,
          pipelineDurationMs: 4200,
          pipelineInputRows: 1000,
          pipelineOutputRows: 980,
          syncRuns: 10,
          syncFailed: 0,
          syncRows: 2400,
          functionCalls: 88,
          activeRuntimes: 2,
          totalRuntimes: 2,
          datasetCount: 3,
          objectTableCount: 5,
          storageBytes: 1048576,
        },
        byOntology: [
          {
            ontology: "mro",
            apiReads: 500,
            apiWrites: 50,
            apiErrors: 2,
            apiCalls: 550,
            aiRequests: 14,
            aiTotalTokens: 5200,
            aiCostCny: 0.482,
            pipelineRuns: 6,
            pipelineFailed: 0,
            pipelineDurationMs: 4200,
            pipelineOutputRows: 980,
            syncRuns: 10,
            syncRows: 2400,
            functionCalls: 88,
            activeRuntimes: 2,
            datasetCount: 3,
            storageBytes: 1048576,
          },
        ],
        byConsumer: [
          {
            consumerId: "osdk-dispatch-app",
            ontologies: ["mro"],
            readCount: 500,
            writeCount: 50,
            errorCount: 2,
            totalCalls: 550,
            sharePercent: 100,
          },
        ],
        byModel: [
          {
            provider: "openai",
            model: "gpt-4o-mini",
            sourceKind: "AGENT_SESSION",
            requests: 14,
            inputTokens: 4000,
            outputTokens: 1200,
            cacheReadTokens: 300,
            totalTokens: 5200,
            costCny: 0.482,
          },
        ],
      }),
    );

    render(<FinOpsAttributionPanel session={mockSession} />);
    await waitFor(() => expect(screen.getByTestId("finops-consumer-table").textContent).toContain("osdk-dispatch-app"));
    expect(screen.getByTestId("finops-model-table").textContent).toContain("gpt-4o-mini");

    await i18n.changeLanguage("zh-CN");
    await waitFor(() => expect(screen.getByTestId("finops-attribution-panel").textContent).toContain("FinOps"));
  });

  it("supports creating WECOM and HMAC-SM3 WEBHOOK channels in NotificationsHubPage", async () => {
    const captured: { body?: { kind?: string; config?: Record<string, unknown> } } = {};
    vi.spyOn(globalThis, "fetch").mockImplementation(async (input, init) => {
      const url = typeof input === "string" ? input : input.toString();
      const method = init?.method || "GET";
      if (url.includes("/notifications/inbox")) {
        return jsonResponse({ data: [], unreadCount: 0 });
      }
      if (url.includes("/notifications/channels") && method === "GET") {
        return jsonResponse({ data: [] });
      }
      if (url.includes("/notifications/channels") && method === "POST") {
        captured.body = JSON.parse(String(init?.body || "{}"));
        return jsonResponse({ channelId: "ch_new", ...captured.body }, 201);
      }
      if (url.includes("/notifications/deliveries")) {
        return jsonResponse({ data: [], deadLetterCount: 0 });
      }
      return jsonResponse({ data: [] });
    });

    render(
      <ModernToastProvider>
        <NotificationsHubPage session={mockSession} />
      </ModernToastProvider>,
    );

    // Switch to External Channels tab (third tab in TabsBar).
    fireEvent.click(screen.getByRole("tab", { name: /Channels|渠道/i }));
    await waitFor(() => expect(screen.getByTestId("notify-add-channel-btn")).toBeTruthy());

    fireEvent.click(screen.getByTestId("notify-add-channel-btn"));
    fireEvent.change(screen.getByTestId("notify-channel-name-input"), { target: { value: "gm-alert-hook" } });
    fireEvent.change(screen.getByTestId("notify-channel-kind-select"), { target: { value: "WEBHOOK" } });
    fireEvent.change(screen.getByTestId("notify-channel-url-input"), { target: { value: "https://hooks.example.com/alerts" } });
    fireEvent.change(screen.getByTestId("notify-channel-secret-input"), { target: { value: "vault://notify/gm-key" } });
    fireEvent.change(screen.getByTestId("notify-channel-signalg-select"), { target: { value: "HMAC-SM3" } });
    fireEvent.click(screen.getByTestId("notify-save-channel-btn"));

    await waitFor(() => expect(captured.body).toBeTruthy());
    expect(captured.body?.kind).toBe("WEBHOOK");
    expect(captured.body?.config?.signAlgorithm).toBe("HMAC-SM3");
  });

  it("renders enriched PackageMarketplaceView promotion preflight checklist (missing secrets, OSDK drift, federated consumers)", async () => {
    vi.spyOn(globalThis, "fetch").mockImplementation(async (input) => {
      const url = typeof input === "string" ? input : input.toString();
      if (url.includes("/packages/releases")) {
        return jsonResponse({
          releases: [
            {
              id: "rel_1",
              orgId: "default",
              packageName: "fleet-core",
              packageVersion: "2.0.0",
              sourceOntology: "mro",
              formatVersion: "2",
              description: "Fleet Core v2",
              checksumSha256: "abc1234567890def",
              dependencies: [],
              ownedAssets: {},
              yanked: false,
              publishedBy: "admin",
              publishedAt: "2026-12-30T00:00:00Z",
            },
          ],
        });
      }
      if (url.includes("/packages/preflight")) {
        return jsonResponse({
          targetOntology: "mro",
          targetExists: true,
          existingVersion: 4,
          checksumVerified: true,
          signature: { status: "VERIFIED", verifyMode: "required", allowed: true, trusted: true, algorithm: "sm2-sm3", keyId: "key12345" },
          manifest: { name: "fleet-core", version: "2.0.0", sourceOntology: "mro", displayName: "Fleet Core", formatVersion: "2", checksumSha256: "abc", files: [] },
          steps: [],
          missingDependencies: [],
          bindings: [],
          missingRequiredBindings: [],
          ownershipConflicts: [],
          requiredConnectors: [{ name: "erpPrimary", kind: "postgres", dsnRef: "vault://prod/erp" }],
          requiredSecretRefs: ["vault://prod/erp"],
          missingSecrets: ["vault://prod/erp"],
          requiredWebhooks: [{ name: "erpSync", method: "POST", url: "https://erp.example/hook" }],
          impactedSdkApps: [{ appId: "app_1", apiName: "ops-portal", displayName: "Ops Portal", latestSdkVersion: "1.0.0", driftCount: 1, issues: [] }],
          impactedFederatedConsumers: [{ consumerOntology: "dispatch", consumerVersion: 2, alias: "mro", minVersion: 1, reasons: ["objectType WorkOrder removed from exports"] }],
          sdkCompatible: false,
          federationCompatible: false,
          semanticDiffSummary: {
            totalChanges: 3,
            breakingChanges: 1,
            nonBreakingChanges: 2,
            addedObjectTypes: ["Contract"],
            removedObjectTypes: ["LegacyOrder"],
            addedLinkTypes: [],
            removedLinkTypes: [],
            addedActionTypes: [],
            removedActionTypes: [],
            addedFunctionTypes: [],
            removedFunctionTypes: [],
            addedSkillTypes: [],
            removedSkillTypes: [],
            addedAgentTypes: [],
            removedAgentTypes: [],
          },
          breakingChanges: [{ kind: "drop_object_type", path: "objectTypes.LegacyOrder", detail: "removed", breaking: true }],
          compileErrors: [],
          promotionBlockers: ["missing vault secret(s): vault://prod/erp"],
          promotionWarnings: ["1 registered OSDK application(s) experience contract drift"],
          readyToInstall: false,
        });
      }
      return jsonResponse({ packages: [] });
    });

    render(
      <ToastProvider>
        <PackageMarketplaceView
          session={mockSession}
          ontologies={[{ apiName: "mro", displayName: "MRO", activeVersion: 4, createdAt: "2026-12-30T00:00:00Z" }]}
        />
      </ToastProvider>,
    );

    // Switch to Registry tab and click Preflight on fleet-core@2.0.0.
    fireEvent.click(screen.getByTestId("pkg-tab-registry"));
    await waitFor(() => expect(screen.getByTestId("pkg-preflight-rel-fleet-core-2.0.0")).toBeTruthy());
    fireEvent.click(screen.getByTestId("pkg-preflight-rel-fleet-core-2.0.0"));

    await waitFor(() => expect(screen.getByTestId("preflight-env-slots")).toBeTruthy());
    expect(screen.getByTestId("preflight-env-slots").textContent).toContain("vault://prod/erp");
    expect(screen.getByTestId("preflight-compat-section").textContent).toContain("ops-portal");
    expect(screen.getByTestId("preflight-compat-section").textContent).toContain("dispatch");
  });
});
