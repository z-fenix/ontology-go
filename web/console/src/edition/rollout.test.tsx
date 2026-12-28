import { cleanup, fireEvent, render, screen, waitFor } from "@testing-library/react";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import {
  EDITION_PREF_KEY,
  fetchPublicRolloutConfig,
  fetchUserRolloutEligibility,
  readEditionPreference,
  requestSwitchToLegacyEdition,
  requestSwitchToModernEdition,
  resolveActiveEdition,
  writeEditionPreference,
} from "./rollout";
import { ConsoleShell } from "../components/ConsoleShell";
import { ThemeProvider, ToastProvider } from "../design-system";

const baseSession = {
  actor: "alice",
  groups: "platform_admin",
  token: "tok-1",
  ontology: "supply_chain",
  scenarioId: "",
  branch: "main",
};

describe("console edition rollout resolution", () => {
  beforeEach(() => {
    localStorage.removeItem(EDITION_PREF_KEY);
    vi.restoreAllMocks();
  });

  afterEach(() => {
    cleanup();
    localStorage.removeItem(EDITION_PREF_KEY);
    vi.restoreAllMocks();
  });

  it("switches to legacy when signed-in user opts out and restores modern when opted back in", () => {
    expect(
      resolveActiveEdition({
        signedIn: true,
        canUseNewConsole: true,
        useNewLoginPage: false,
        preference: null,
      }),
    ).toBe("modern");

    requestSwitchToLegacyEdition();
    expect(readEditionPreference()).toBe("legacy");
    expect(
      resolveActiveEdition({
        signedIn: true,
        canUseNewConsole: true,
        useNewLoginPage: true,
        preference: readEditionPreference(),
      }),
    ).toBe("legacy");

    requestSwitchToModernEdition();
    expect(readEditionPreference()).toBe("modern");
    expect(
      resolveActiveEdition({
        signedIn: true,
        canUseNewConsole: true,
        useNewLoginPage: false,
        preference: readEditionPreference(),
      }),
    ).toBe("modern");
  });

  it("forces legacy for ineligible users even if preference is modern", () => {
    writeEditionPreference("modern");
    expect(
      resolveActiveEdition({
        signedIn: true,
        canUseNewConsole: false,
        useNewLoginPage: true,
        preference: readEditionPreference(),
      }),
    ).toBe("legacy");
  });

  it("selects modern login page only when public config enables it and user did not choose legacy", () => {
    expect(
      resolveActiveEdition({
        signedIn: false,
        canUseNewConsole: false,
        useNewLoginPage: false,
        preference: null,
      }),
    ).toBe("legacy");

    expect(
      resolveActiveEdition({
        signedIn: false,
        canUseNewConsole: false,
        useNewLoginPage: true,
        preference: null,
      }),
    ).toBe("modern");

    expect(
      resolveActiveEdition({
        signedIn: false,
        canUseNewConsole: false,
        useNewLoginPage: true,
        preference: "legacy",
      }),
    ).toBe("legacy");
  });

  it("falls back safely to legacy on network failure or HTTP 500", async () => {
    vi.spyOn(globalThis, "fetch").mockRejectedValueOnce(new Error("network down"));
    expect(await fetchPublicRolloutConfig()).toEqual({ demoLoginEnabled: false, useNewLoginPage: false });

    vi.spyOn(globalThis, "fetch").mockResolvedValueOnce(new Response("error", { status: 500 }));
    expect(await fetchUserRolloutEligibility("tok-1")).toBe(false);

    vi.spyOn(globalThis, "fetch").mockResolvedValueOnce(
      new Response(JSON.stringify({ canUseNewConsole: true }), { status: 200 }),
    );
    expect(await fetchUserRolloutEligibility("tok-1")).toBe(true);
  });

  it("shows Switch to new version in legacy avatar menu only when eligible", async () => {
    const onSwitch = vi.fn();
    const { rerender } = render(
      <ThemeProvider>
        <ToastProvider>
          <ConsoleShell
            activePage="overview"
            onSelectPage={() => {}}
            session={baseSession}
            userDisplayName="Alice"
            onUpdateSession={() => {}}
            onSignInSSO={() => {}}
            onLogoutSSO={() => {}}
            onSwitchToModern={onSwitch}
            ontologies={[]}
            compiled={null}
            scenarios={[]}
            pendingApprovals={0}
            serviceHealth={null}
            loading={false}
            onReload={() => {}}
          >
            <div>legacy body</div>
          </ConsoleShell>
        </ToastProvider>
      </ThemeProvider>,
    );

    fireEvent.click(screen.getByRole("button", { name: /Alice/i }));
    const switchBtn = await screen.findByTestId("legacy-switch-to-modern");
    fireEvent.click(switchBtn);
    expect(onSwitch).toHaveBeenCalledTimes(1);

    rerender(
      <ThemeProvider>
        <ToastProvider>
          <ConsoleShell
            activePage="overview"
            onSelectPage={() => {}}
            session={baseSession}
            userDisplayName="Alice"
            onUpdateSession={() => {}}
            onSignInSSO={() => {}}
            onLogoutSSO={() => {}}
            ontologies={[]}
            compiled={null}
            scenarios={[]}
            pendingApprovals={0}
            serviceHealth={null}
            loading={false}
            onReload={() => {}}
          >
            <div>legacy body</div>
          </ConsoleShell>
        </ToastProvider>
      </ThemeProvider>,
    );

    fireEvent.click(screen.getByRole("button", { name: /Alice/i }));
    await waitFor(() => {
      expect(screen.queryByTestId("legacy-switch-to-modern")).toBeNull();
    });
  });
});
