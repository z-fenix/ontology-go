import { act, fireEvent, render, screen, waitFor } from "@testing-library/react";
import { afterEach, describe, expect, it, vi } from "vitest";
import type { SessionConfig } from "./api";
import { CipherFieldBadgeAndModal } from "./components/CipherFieldBadgeAndModal";
import { SecurityFourEyesPanel } from "./components/SecurityFourEyesPanel";
import { ToastProvider } from "./design-system";
import "./i18n";

const mockSession: SessionConfig = {
  ontology: "mro",
  actor: "alice",
  groups: "sys_admin",
  token: "test-token",
  scenarioId: "",
  branch: "main",
};

describe("Cipher column decryption modal & Four-Eyes license governance", () => {
  afterEach(() => {
    vi.restoreAllMocks();
    vi.useRealTimers();
  });

  it("masks Cipher value, handles 428 justification modal, reveals plaintext, and auto-remasks after 30s", async () => {
    const fetchSpy = vi.spyOn(globalThis, "fetch").mockImplementation(async (input, init) => {
      const url = typeof input === "string" ? input : input.toString();
      if (url.includes("/objects/Customer/C-1/cipher/phone/decrypt") && init?.method === "POST") {
        const body = JSON.parse(String(init.body || "{}"));
        if (!body.justification) {
          return new Response(
            JSON.stringify({
              errorCode: "CIPHER_DECRYPT_JUSTIFICATION_REQUIRED",
              message: "decrypting cipher channel requires justification",
            }),
            { status: 428, headers: { "Content-Type": "application/json" } },
          );
        }
        return new Response(
          JSON.stringify({
            objectType: "Customer",
            pk: "C-1",
            property: "phone",
            channel: "customer_pii",
            value: "13800135678",
            maskedValue: "****5678",
            auditEventId: "evt-99",
          }),
          { status: 200, headers: { "Content-Type": "application/json" } },
        );
      }
      return new Response("{}", { status: 404 });
    });

    render(
      <ToastProvider>
        <CipherFieldBadgeAndModal
          session={mockSession}
          objectType="Customer"
          pk="C-1"
          property="phone"
          maskedValue="****5678"
          meta={{ channel: "customer_pii", masked: true, canDecrypt: true }}
        />
      </ToastProvider>,
    );

    expect(screen.getByTestId("cipher-masked-phone").textContent).toContain("****5678");
    fireEvent.click(screen.getByTestId("btn-cipher-decrypt-phone"));
    expect(screen.getByTestId("cipher-decrypt-modal")).toBeTruthy();

    // Empty justification hits 428 and stays inside modal.
    fireEvent.click(screen.getByTestId("btn-cipher-decrypt-confirm"));
    await waitFor(() => {
      expect(fetchSpy).toHaveBeenCalledTimes(1);
    });
    expect(screen.getByTestId("cipher-decrypt-modal")).toBeTruthy();

    // Switch to fake timers only after real-timer waitFor completes.
    fireEvent.change(screen.getByTestId("input-cipher-decrypt-justification"), {
      target: { value: "Incident ticket INC-2026-01" },
    });
    vi.useFakeTimers();
    await act(async () => {
      fireEvent.click(screen.getByTestId("btn-cipher-decrypt-confirm"));
      await Promise.resolve();
      await Promise.resolve();
    });

    expect(screen.getByTestId("cipher-plaintext-phone").textContent).toContain("13800135678");
    expect(screen.getByTestId("cipher-countdown-phone")).toBeTruthy();

    // Advance 30s -> auto-remasks back to masked value.
    for (let i = 0; i < 30; i++) {
      act(() => {
        vi.advanceTimersByTime(1000);
      });
    }
    expect(screen.queryByTestId("cipher-plaintext-phone")).toBeNull();
    expect(screen.getByTestId("cipher-masked-phone").textContent).toContain("****5678");
  });

  it("renders Cipher licenses panel inside SecurityFourEyesPanel and grants a license", async () => {
    const licenses: Array<Record<string, unknown>> = [
      {
        id: "lic-1",
        orgId: "default",
        ontology: "mro",
        channel: "customer_pii",
        principalKind: "USER",
        principalId: "alice",
        permissions: ["ENCRYPT", "DECRYPT"],
        grantedBy: "admin",
        createdAt: "2026-12-26T00:00:00Z",
      },
    ];

    vi.spyOn(globalThis, "fetch").mockImplementation(async (input, init) => {
      const url = typeof input === "string" ? input : input.toString();
      if (url.includes("/api/v1/iam/security/governance/policy")) {
        return new Response(
          JSON.stringify({
            policy: {
              orgId: "default",
              requireDualApprovalForSecurity: false,
              exportMaxRows: 50000,
              exportApprovalThresholdRows: 0,
              exportRequire428OnSensitive: true,
            },
          }),
          { status: 200, headers: { "Content-Type": "application/json" } },
        );
      }
      if (url.includes("/api/v1/iam/security/change-requests")) {
        return new Response(JSON.stringify({ requests: [] }), {
          status: 200,
          headers: { "Content-Type": "application/json" },
        });
      }
      if (url.includes("/exports")) {
        return new Response(JSON.stringify({ jobs: [] }), {
          status: 200,
          headers: { "Content-Type": "application/json" },
        });
      }
      if (url.includes("/api/v1/iam/cipher/licenses") && (!init?.method || init.method === "GET")) {
        return new Response(JSON.stringify({ licenses }), {
          status: 200,
          headers: { "Content-Type": "application/json" },
        });
      }
      if (url.includes("/api/v1/iam/cipher/licenses") && init?.method === "POST") {
        const body = JSON.parse(String(init.body || "{}"));
        const created = {
          id: "lic-2",
          orgId: "default",
          ontology: body.ontology,
          channel: body.channel,
          principalKind: body.principalKind,
          principalId: body.principalId,
          permissions: body.permissions,
          grantedBy: "alice",
          createdAt: "2026-12-26T01:00:00Z",
        };
        licenses.push(created);
        return new Response(JSON.stringify(created), {
          status: 201,
          headers: { "Content-Type": "application/json" },
        });
      }
      return new Response("{}", { status: 200 });
    });

    render(
      <ToastProvider>
        <SecurityFourEyesPanel session={mockSession} />
      </ToastProvider>,
    );

    await waitFor(() => {
      expect(screen.getByTestId("cipher-licenses-panel")).toBeTruthy();
      expect(screen.getByTestId("cipher-lic-row-lic-1")).toBeTruthy();
    });

    fireEvent.change(screen.getByTestId("input-cipher-lic-channel"), { target: { value: "finance_pii" } });
    fireEvent.change(screen.getByTestId("input-cipher-lic-principal"), { target: { value: "bob" } });
    fireEvent.change(screen.getByTestId("input-cipher-lic-justification"), {
      target: { value: "Quarterly finance audit grant" },
    });
    fireEvent.click(screen.getByTestId("btn-grant-cipher-license"));

    await waitFor(() => {
      expect(screen.getByTestId("cipher-lic-row-lic-2")).toBeTruthy();
    });
  });
});
