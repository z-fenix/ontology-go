import { cleanup, fireEvent, render, screen, waitFor } from "@testing-library/react";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { getCompiledOntology, type SessionConfig } from "./api";
import { AccessWhatIfSimulatorPanel } from "./components/AccessWhatIfSimulatorPanel";
import { PurposeAndEmergencyAccessPanel } from "./components/PurposeAndEmergencyAccessPanel";
import { SecurityAccessDebuggerPanel } from "./components/SecurityAccessDebuggerPanel";
import { ThemeProvider, ToastProvider } from "./design-system";
import i18n from "./i18n";
import { EnvironmentRailShell } from "./workspace/EnvironmentRailShell";

const mockListAccessPurposes = vi.fn();
const mockListPurposeGrants = vi.fn();
const mockListEmergencySessions = vi.fn();
const mockGetEmergencySession = vi.fn();
const mockUpsertAccessPurpose = vi.fn();
const mockCreatePurposeGrant = vi.fn();
const mockActivateEmergencyAccess = vi.fn();
const mockRevokeEmergencyAccess = vi.fn();
const mockReviewEmergencyAccess = vi.fn();
const mockListIAMUsersBrief = vi.fn();
const mockSimulateAccessImpact = vi.fn();
const mockExplainObjectSecurity = vi.fn();

vi.mock("./api", async (importOriginal) => {
  const actual = await importOriginal<typeof import("./api")>();
  return {
    ...actual,
    listAccessPurposes: (...args: unknown[]) => mockListAccessPurposes(...args),
    listPurposeGrants: (...args: unknown[]) => mockListPurposeGrants(...args),
    listEmergencySessions: (...args: unknown[]) => mockListEmergencySessions(...args),
    getEmergencySession: (...args: unknown[]) => mockGetEmergencySession(...args),
    upsertAccessPurpose: (...args: unknown[]) => mockUpsertAccessPurpose(...args),
    createPurposeGrant: (...args: unknown[]) => mockCreatePurposeGrant(...args),
    activateEmergencyAccess: (...args: unknown[]) => mockActivateEmergencyAccess(...args),
    revokeEmergencyAccess: (...args: unknown[]) => mockRevokeEmergencyAccess(...args),
    reviewEmergencyAccess: (...args: unknown[]) => mockReviewEmergencyAccess(...args),
    listIAMUsersBrief: (...args: unknown[]) => mockListIAMUsersBrief(...args),
    simulateAccessImpact: (...args: unknown[]) => mockSimulateAccessImpact(...args),
    explainObjectSecurity: (...args: unknown[]) => mockExplainObjectSecurity(...args),
  };
});

const baseSession: SessionConfig = {
  ontology: "mro",
  actor: "sys_admin",
  groups: "sys_admin",
  token: "test-jwt",
  scenarioId: "",
  branch: "main",
  purpose: "SAFETY_AUDIT",
};

describe("PBAC Purpose Switcher, Break-Glass, 4D What-If & Layer 9 Debugger", () => {
  beforeEach(async () => {
    vi.clearAllMocks();
    await i18n.changeLanguage("en-US");
  });

  afterEach(() => {
    cleanup();
    vi.restoreAllMocks();
  });

  it("injects X-Onto-Purpose header in API requests and renders topbar purpose switcher + Break-Glass badge", async () => {
    const fetchSpy = vi.spyOn(globalThis, "fetch").mockResolvedValue(
      new Response(JSON.stringify({ apiName: "mro", version: 1, objectTypes: {} }), {
        status: 200,
        headers: { "Content-Type": "application/json" },
      }),
    );

    await getCompiledOntology(baseSession);
    expect(fetchSpy).toHaveBeenCalledTimes(1);
    const reqInit = fetchSpy.mock.calls[0]?.[1] as RequestInit;
    const headers = reqInit.headers as Record<string, string>;
    expect(headers["X-Onto-Purpose"]).toBe("SAFETY_AUDIT");

    const onChangePurpose = vi.fn();
    const onOpenBreakGlass = vi.fn();
    render(
      <ThemeProvider>
        <EnvironmentRailShell
          session={baseSession}
          activeModule="overview"
          onSelectModule={() => undefined}
          userDisplayName="System Admin"
          userOrgId="default"
          userClearance="RESTRICTED"
          userMarkings={[]}
          userRoles={["platform_admin"]}
          userGroups={["sys_admin"]}
          ontologies={[{ apiName: "mro", displayName: "Aviation MRO", activeVersion: 1, createdAt: "2026-01-01T00:00:00Z" }]}
          scenarios={[]}
          savedObjectSets={[]}
          availablePurposes={[
            {
              code: "SAFETY_AUDIT",
              displayName: "Safety Audit",
              allowedOntologies: [],
              allowedMarkings: [],
              status: "ACTIVE",
            },
            {
              code: "CLINICAL_CARE",
              displayName: "Clinical Care",
              allowedOntologies: ["mro"],
              allowedMarkings: [],
              status: "ACTIVE",
            },
          ]}
          activeEmergency={{
            id: "emg_1001",
            responderId: "usr-alice",
            responderUsername: "alice",
            incidentTicket: "INC-2026-42",
            justification: "Emergency grounding outage investigation",
            grantedMarkings: [],
            grantedRoles: ["privacy_officer"],
            grantedPurposes: ["CLINICAL_CARE"],
            expiresAt: new Date(Date.now() + 25 * 60 * 1000).toISOString(),
            remainingSeconds: 1500,
            status: "ACTIVE",
          }}
          pendingApprovalsCount={0}
          unreadNotifications={0}
          recentNotifications={[]}
          notifyLiveConnected={true}
          lastSyncedAt="12:00:00"
          onRetryLoadOntology={() => undefined}
          onRefreshNow={() => undefined}
          onChangeOntology={() => undefined}
          onChangePurpose={onChangePurpose}
          onOpenBreakGlass={onOpenBreakGlass}
          onReturnToMain={() => undefined}
          onExitSandbox={() => undefined}
          onOpenSearch={() => undefined}
          onOpenNotification={() => undefined}
          onMarkAllNotificationsRead={() => undefined}
          onSignOut={() => undefined}
        >
          <div>Content</div>
        </EnvironmentRailShell>
      </ThemeProvider>,
    );

    const purposeSelect = screen.getByTestId("env-purpose-select") as HTMLSelectElement;
    expect(purposeSelect.value).toBe("SAFETY_AUDIT");
    fireEvent.change(purposeSelect, { target: { value: "CLINICAL_CARE" } });
    expect(onChangePurpose).toHaveBeenCalledWith("CLINICAL_CARE");

    const bgBadge = screen.getByTestId("env-breakglass-badge");
    expect(bgBadge.textContent).toContain("INC-2026-42");
    fireEvent.click(bgBadge);
    expect(onOpenBreakGlass).toHaveBeenCalledTimes(1);
  });

  it("manages PBAC catalog/grants and Break-Glass activation, kill-switch revoke, and second-admin review", async () => {
    mockListAccessPurposes.mockResolvedValue([
      {
        code: "SAFETY_AUDIT",
        displayName: "Safety Audit",
        allowedOntologies: ["mro"],
        allowedMarkings: [],
        status: "ACTIVE",
      },
    ]);
    mockListPurposeGrants.mockResolvedValue([
      {
        id: "pgr_1",
        purposeCode: "SAFETY_AUDIT",
        subjectType: "user",
        subjectId: "usr-bob",
        subjectName: "bob",
        approvalRef: "CHG-1",
      },
    ]);
    mockListEmergencySessions.mockResolvedValue([
      {
        id: "emg_active",
        responderId: "usr-alice",
        responderUsername: "alice",
        incidentTicket: "INC-9001",
        justification: "Active fleet emergency incident requiring immediate elevation",
        grantedMarkings: ["COMPARTMENT:SECURITY_OPS"],
        grantedRoles: ["privacy_officer"],
        grantedPurposes: ["CLINICAL_CARE"],
        expiresAt: new Date(Date.now() + 20 * 60 * 1000).toISOString(),
        status: "ACTIVE",
      },
      {
        id: "emg_revoked",
        responderId: "usr-alice",
        responderUsername: "alice",
        incidentTicket: "INC-8999",
        justification: "Previous incident awaiting second security administrator review",
        grantedMarkings: [],
        grantedRoles: [],
        grantedPurposes: ["SAFETY_AUDIT"],
        expiresAt: new Date(Date.now() - 10 * 60 * 1000).toISOString(),
        status: "REVOKED",
      },
    ]);
    mockGetEmergencySession.mockResolvedValue({
      session: { id: "emg_revoked" },
      audit: { readEventCount: 14, actionEventCount: 2 },
    });
    mockRevokeEmergencyAccess.mockResolvedValue({ id: "emg_active", status: "REVOKED" });
    mockReviewEmergencyAccess.mockResolvedValue({ id: "emg_revoked", status: "REVIEWED" });
    mockUpsertAccessPurpose.mockResolvedValue({ code: "CLINICAL_CARE" });

    render(
      <ToastProvider>
        <PurposeAndEmergencyAccessPanel
          session={baseSession}
          ontologies={[{ apiName: "mro", displayName: "MRO", activeVersion: 1, createdAt: "2026-01-01T00:00:00Z" }]}
        />
      </ToastProvider>,
    );

    await waitFor(() => {
      expect(screen.getByTestId("pbac-purposes-table")).toBeTruthy();
      expect(screen.getByTestId("breakglass-sessions-table")).toBeTruthy();
    });

    // Save a new purpose
    fireEvent.change(screen.getByTestId("pbac-input-code"), { target: { value: "CLINICAL_CARE" } });
    fireEvent.change(screen.getByTestId("pbac-input-name"), { target: { value: "Clinical Care" } });
    fireEvent.click(screen.getByTestId("pbac-btn-save-purpose"));
    await waitFor(() => {
      expect(mockUpsertAccessPurpose).toHaveBeenCalledWith(
        baseSession,
        expect.objectContaining({ code: "CLINICAL_CARE", displayName: "Clinical Care" }),
      );
    });

    // Kill-switch revoke active session
    fireEvent.click(screen.getByTestId("breakglass-revoke-emg_active"));
    await waitFor(() => {
      expect(mockRevokeEmergencyAccess).toHaveBeenCalledWith(baseSession, "emg_active", expect.any(String));
    });

    // Open second-admin post-incident review modal and verify audited read/action counts
    fireEvent.click(screen.getByTestId("breakglass-review-open-emg_revoked"));
    await waitFor(() => {
      expect(screen.getByTestId("breakglass-review-modal")).toBeTruthy();
      expect(screen.getByTestId("breakglass-review-reads").textContent).toContain("14");
      expect(screen.getByTestId("breakglass-review-actions").textContent).toContain("2");
    });

    fireEvent.change(screen.getByTestId("breakglass-review-note"), {
      target: { value: "Verified all 14 reads and 2 actions against INC-8999; approved." },
    });
    fireEvent.click(screen.getByTestId("breakglass-review-submit"));
    await waitFor(() => {
      expect(mockReviewEmergencyAccess).toHaveBeenCalledWith(
        baseSession,
        "emg_revoked",
        "Verified all 14 reads and 2 actions against INC-8999; approved.",
      );
    });
  });

  it("renders the 4D What-If matrix and Layer 9 PBAC debugger trace cleanly", async () => {
    mockListIAMUsersBrief.mockResolvedValue([{ id: "usr-bob", username: "bob", displayName: "Bob" }]);
    mockSimulateAccessImpact.mockResolvedValue({
      ontology: "mro",
      ontologyVersion: 7,
      sideEffects: "NONE",
      before: {
        userId: "usr-bob",
        username: "bob",
        groups: ["staff"],
        roles: [],
        clearance: "INTERNAL",
        markings: [],
        purposes: [],
        cipherLicenses: [],
      },
      after: {
        userId: "usr-bob",
        username: "bob",
        groups: ["staff"],
        roles: ["privacy_officer"],
        clearance: "INTERNAL",
        markings: [],
        purposes: ["CLINICAL_CARE"],
        cipherLicenses: ["pii_vault:DECRYPT"],
      },
      gainedObjectTypes: [],
      lostObjectTypes: [],
      gainedPurposeObjectTypes: ["PatientCase"],
      lostPurposeObjectTypes: [],
      restrictedViewDeltas: [],
      objectTypeFourDimDeltas: [
        {
          objectType: "PatientCase",
          hasRestrictedView: true,
          beforeAccessible: true,
          afterAccessible: true,
          beforeBypassed: false,
          afterBypassed: true,
          beforeVisibleCount: 2,
          afterVisibleCount: 10,
          unlockedMaskingProperties: ["contactPhone"],
          newlyMaskedProperties: [],
          beforeCipherEncryptProperties: [],
          afterCipherEncryptProperties: [],
          beforeCipherDecryptProperties: [],
          afterCipherDecryptProperties: ["ssnCipher"],
          requirePurpose: true,
          allowedPurposes: ["CLINICAL_CARE"],
          beforePurposeAllowed: false,
          afterPurposeAllowed: true,
          unlockedPurposeProperties: ["clinicalNotes"],
          newlyPurposeMaskedProperties: [],
        },
      ],
      unlockedProperties: ["PatientCase.contactPhone"],
      newlyRedactedProperties: [],
      gainedCipherDecryptProperties: ["PatientCase.ssnCipher"],
      lostCipherDecryptProperties: [],
      gainedCipherEncryptProperties: [],
      lostCipherEncryptProperties: [],
      gainedWorkshopApps: [],
      lostWorkshopApps: [],
      gainedWorkshopPages: [],
      lostWorkshopPages: [],
      gainedActions: [],
      lostActions: [],
    });

    render(
      <AccessWhatIfSimulatorPanel
        session={baseSession}
        ontologies={[{ apiName: "mro", displayName: "MRO", activeVersion: 7, createdAt: "2026-01-01T00:00:00Z" }]}
      />,
    );

    await waitFor(() => {
      expect(screen.getByTestId("whatif-add-purposes")).toBeTruthy();
    });
    fireEvent.change(screen.getByTestId("whatif-add-purposes"), { target: { value: "CLINICAL_CARE" } });
    fireEvent.change(screen.getByTestId("whatif-add-cipher"), { target: { value: "pii_vault:DECRYPT" } });
    fireEvent.click(screen.getByTestId("btn-run-whatif"));

    await waitFor(() => {
      const matrix = screen.getByTestId("whatif-4d-matrix");
      expect(matrix.textContent).toContain("PatientCase");
      expect(matrix.textContent).toContain("+contactPhone");
      expect(matrix.textContent).toContain("D:ssnCipher");
      expect(matrix.textContent).toContain("+clinicalNotes");
    });

    cleanup();

    mockExplainObjectSecurity.mockResolvedValue({
      mode: "ADMIN_TRACE",
      ontology: "mro",
      ontologyVersion: 7,
      orgId: "default",
      subjectUserId: "carol",
      objectType: "PatientCase",
      pk: "P-1",
      objectExists: true,
      visible: true,
      layers: [
        {
          layer: "L9_PURPOSE_BINDING",
          name: "PBAC Compliance Purpose Binding",
          status: "PARTIAL",
          summary: "ObjectType allowed under SAFETY_AUDIT; 1 property requires stricter purpose.",
        },
      ],
      properties: [
        {
          property: "clinicalNotes",
          status: "REDACTED_PURPOSE",
          reason: "Requires CLINICAL_CARE",
        },
      ],
      actions: [],
    });

    render(
      <SecurityAccessDebuggerPanel
        session={baseSession}
        ontology={null}
        ontologies={[{ apiName: "mro", displayName: "MRO", activeVersion: 7, createdAt: "2026-01-01T00:00:00Z" }]}
      />,
    );

    fireEvent.change(screen.getByTestId("debugger-input-pk"), { target: { value: "P-1" } });
    fireEvent.change(screen.getByTestId("debugger-input-purpose"), { target: { value: "SAFETY_AUDIT" } });
    fireEvent.click(screen.getByTestId("btn-run-security-explain"));

    await waitFor(() => {
      expect(screen.getByTestId("debugger-layer-L9_PURPOSE_BINDING").textContent).toContain(
        "L9 PBAC Compliance Purpose Binding",
      );
      expect(screen.getByTestId("debugger-prop-clinicalNotes").textContent).toContain("Redacted (Purpose)");
    });
  });
});
