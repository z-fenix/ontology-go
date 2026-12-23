import { cleanup, fireEvent, render, screen, waitFor } from "@testing-library/react";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { ApiError, type SessionConfig } from "./api";
import { MissingMarkingCallout } from "./components/MissingMarkingJitModal";
import { TenantGovernancePanel } from "./components/TenantGovernancePanel";
import { ToastProvider } from "./design-system";
import i18n, { setAppLocale } from "./i18n";
import { zhCN } from "./i18n/zh-CN";
import { enUS } from "./i18n/en-US";

const session: SessionConfig = {
  actor: "alice",
  groups: "sys_admin",
  token: "test-token",
  ontology: "supply_chain",
  scenarioId: "",
  branch: "main",
};

describe("SAML 2.0, Missing-Marking 403 JIT Self-Service & Multi-Tenant Governance UI", () => {
  beforeEach(async () => {
    await setAppLocale("zh-CN");
  });

  afterEach(() => {
    cleanup();
    vi.restoreAllMocks();
  });

  it("maintains strict bilingual key symmetry across samlEnterprise, tenantLifecycle, and markingJit", () => {
    for (const section of ["samlEnterprise", "tenantLifecycle", "markingJit"] as const) {
      const zhKeys = Object.keys(zhCN[section]).sort();
      const enKeys = Object.keys(enUS[section]).sort();
      expect(zhKeys).toEqual(enKeys);
      for (const k of zhKeys) {
        expect(String((zhCN[section] as Record<string, string>)[k]).trim().length).toBeGreaterThan(0);
        expect(String((enUS[section] as Record<string, string>)[k]).trim().length).toBeGreaterThan(0);
      }
    }
  });

  it("renders MissingMarkingCallout on 403 MARKING_INHERITANCE_FORBIDDEN and submits pre-populated JIT request", async () => {
    const fetchMock = vi.spyOn(globalThis, "fetch").mockImplementation(async (input, init) => {
      const url = String(input);
      if (url.includes("/api/v1/iam/compliance/jit") && init?.method === "POST") {
        const body = JSON.parse(String(init.body || "{}"));
        expect(body.targetMarkings).toEqual(["COMPARTMENT:FINANCE", "EXPORT_CONTROL:CN_ONLY"]);
        expect(body.durationMinutes).toBe(60);
        expect(body.justification).toContain("INC-2026-99");
        expect(body.justification).toContain("[DealMemo/MEMO-1]");
        return new Response(
          JSON.stringify({ id: "jit-req-001", status: "PENDING", targetMarkings: body.targetMarkings }),
          { status: 201, headers: { "Content-Type": "application/json" } },
        );
      }
      return new Response("{}", { status: 200, headers: { "Content-Type": "application/json" } });
    });

    const err = new ApiError(403, "MARKING_INHERITANCE_FORBIDDEN", "inherited markings missing", {
      missingMarkings: ["COMPARTMENT:FINANCE", "EXPORT_CONTROL:CN_ONLY"],
      objectType: "DealMemo",
      primaryKey: "MEMO-1",
    });

    render(
      <ToastProvider>
        <MissingMarkingCallout session={session} error={err} />
      </ToastProvider>,
    );

    expect(screen.getByTestId("missing-marking-jit-callout")).toBeTruthy();
    expect(screen.getByText("COMPARTMENT:FINANCE")).toBeTruthy();
    expect(screen.getByText("EXPORT_CONTROL:CN_ONLY")).toBeTruthy();

    fireEvent.click(screen.getByTestId("open-jit-elevation-btn"));
    fireEvent.change(screen.getByTestId("jit-justification-input"), {
      target: { value: "INC-2026-99 emergency audit review" },
    });
    fireEvent.click(screen.getByTestId("submit-jit-elevation-btn"));

    await waitFor(() => {
      expect(fetchMock).toHaveBeenCalledWith(
        expect.stringContaining("/api/v1/iam/compliance/jit"),
        expect.objectContaining({ method: "POST" }),
      );
    });
  });

  it("renders TenantGovernancePanel quotas, lifecycle receipts, onboard and HTTP 428 offboard confirmation", async () => {
    const fetchMock = vi.spyOn(globalThis, "fetch").mockImplementation(async (input, init) => {
      const url = String(input);
      if (url.includes("/quota") && (!init?.method || init.method === "GET")) {
        return new Response(
          JSON.stringify({
            quota: {
              orgId: "org-acme",
              maxObjects: 10000,
              maxStorageBytes: 1073741824,
              maxApiQps: 120,
              maxUsers: 50,
              maxDailyLlmCostCny: 300,
              warnThresholdPct: 80,
            },
            usage: {
              orgId: "org-acme",
              objects: 420,
              storageBytes: 52428800,
              users: 12,
              dailyLlmCostCny: 18.5,
              activeSessions: 4,
              activePats: 2,
            },
            warnings: [],
          }),
          { status: 200, headers: { "Content-Type": "application/json" } },
        );
      }
      if (url.includes("/lifecycle-receipts")) {
        return new Response(
          JSON.stringify({
            receipts: [
              {
                id: "olr-1",
                orgId: "org-acme",
                orgName: "acme",
                action: "ONBOARD",
                actorId: "alice",
                justification: "Initial onboarding",
                receiptHash: "a1b2c3d4e5f678901234567890abcdef",
                createdAt: "2026-12-24T00:00:00Z",
              },
            ],
          }),
          { status: 200, headers: { "Content-Type": "application/json" } },
        );
      }
      if (url.includes("/offboard") && init?.method === "POST") {
        const body = JSON.parse(String(init.body || "{}"));
        expect(body.confirmOrgId).toBe("org-acme");
        expect(body.justification).toContain("Customer contract ended");
        return new Response(
          JSON.stringify({ organization: { id: "org-acme", status: "OFFBOARDED" }, receipt: { id: "olr-2" } }),
          { status: 200, headers: { "Content-Type": "application/json" } },
        );
      }
      return new Response("{}", { status: 200, headers: { "Content-Type": "application/json" } });
    });

    const onChanged = vi.fn();
    render(
      <ToastProvider>
        <TenantGovernancePanel
          session={session}
          orgs={[
            { id: "org-acme", name: "acme", displayName: "Acme Corp", status: "ACTIVE" },
          ]}
          onChanged={onChanged}
        />
      </ToastProvider>,
    );

    await waitFor(() => {
      expect(screen.getByTestId("tenant-quota-card")).toBeTruthy();
      expect(screen.getByTestId("tenant-receipts-card")).toBeTruthy();
    });
    expect(screen.getByText("420 / 10000")).toBeTruthy();
    expect(screen.getByText("a1b2c3d4e5f67890…")).toBeTruthy();

    // Open HTTP 428 Offboard confirmation modal: button stays disabled until confirmOrgId and justification are filled.
    fireEvent.click(screen.getByTestId("tenant-offboard-btn-org-acme"));
    const confirmBtn = screen.getByTestId("tenant-offboard-confirm-btn") as HTMLButtonElement;
    expect(confirmBtn.disabled).toBe(true);

    fireEvent.change(screen.getByTestId("tenant-offboard-id-input"), { target: { value: "org-acme" } });
    fireEvent.change(screen.getByTestId("tenant-offboard-reason-input"), {
      target: { value: "Customer contract ended per DPO ticket" },
    });
    expect(confirmBtn.disabled).toBe(false);
    fireEvent.click(confirmBtn);

    await waitFor(() => {
      expect(fetchMock).toHaveBeenCalledWith(
        expect.stringContaining("/api/v1/iam/organizations/org-acme/offboard"),
        expect.objectContaining({ method: "POST" }),
      );
      expect(onChanged).toHaveBeenCalled();
    });

    // Switch to English and verify clean en-US label rendering.
    await setAppLocale("en-US");
    expect(i18n.t("tenantLifecycle.btnOnboard")).toBe("Onboard Organization");
  });
});
