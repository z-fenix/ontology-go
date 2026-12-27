import { fireEvent, render, screen, waitFor } from "@testing-library/react";
import { afterEach, describe, expect, it, vi } from "vitest";
import type { SessionConfig } from "./api";
import { ActionWhyDisabledPopover } from "./components/ActionWhyDisabledPopover";
import { SecurityAccessDebuggerPanel } from "./components/SecurityAccessDebuggerPanel";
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

describe("Seven-Layer Object Security Access Debugger & Why Disabled Popover", () => {
  afterEach(() => {
    vi.restoreAllMocks();
  });

  it("renders all 7 security layers, property matrix, and action eligibility in admin trace mode", async () => {
    vi.spyOn(globalThis, "fetch").mockImplementation(async (input) => {
      const url = typeof input === "string" ? input : input.toString();
      if (url.includes("/api/v1/iam/users")) {
        return new Response(
          JSON.stringify({ users: [{ id: "usr-bob", username: "bob", displayName: "Bob Tan" }] }),
          { status: 200, headers: { "Content-Type": "application/json" } },
        );
      }
      if (url.includes("/security/explain")) {
        return new Response(
          JSON.stringify({
            mode: "ADMIN_TRACE",
            ontology: "mro",
            ontologyVersion: 9,
            orgId: "default",
            subjectUserId: "bob",
            subjectClearance: "CONFIDENTIAL",
            subjectMarkings: ["COMPARTMENT:MAINT"],
            objectType: "WorkOrder",
            pk: "WO-1",
            objectExists: true,
            visible: false,
            layers: [
              { layer: "L1_TENANT_ORG", name: "Tenant", status: "ALLOW", summary: "Object exists in org default" },
              { layer: "L2_COMPASS_SPACE", name: "Compass", status: "NOT_APPLICABLE", summary: "Unmounted" },
              { layer: "L3_OPENFGA_RELATION", name: "OpenFGA", status: "ALLOW", summary: "viewer granted" },
              { layer: "L4_RESTRICTED_VIEW", name: "RestrictedView", status: "DENY", summary: "Filtered by baseAirport", remediation: "Align baseAirport" },
              { layer: "L5_CBAC_MARKINGS", name: "Markings", status: "DENY", summary: "Missing COMPARTMENT:AVIONICS", remediation: "Grant marking" },
              { layer: "L6_PROPERTY_ACCESS_AND_CIPHER", name: "Properties", status: "DENY", summary: "Object invisible" },
              { layer: "L7_KINETIC_ACTION_ELIGIBILITY", name: "Actions", status: "DENY", summary: "1 blocked action" },
            ],
            properties: [
              { property: "cost", status: "REDACTED_SENSITIVITY", reason: "RESTRICTED > CONFIDENTIAL" },
              { property: "emergencyContactCipher", status: "MASKED_CIPHER", cipherChannel: "technicianPii", canDecrypt: false },
            ],
            actions: [
              {
                actionType: "closeOrder",
                allowed: false,
                permissionOk: false,
                writePolicyOk: true,
                stateMachineOk: false,
                cipherEncryptOk: true,
                reasons: ["Missing editor relation", "Terminal state CLOSED"],
                remediation: "Grant editor relation",
              },
            ],
          }),
          { status: 200, headers: { "Content-Type": "application/json" } },
        );
      }
      return new Response("{}", { status: 200 });
    });

    render(
      <ToastProvider>
        <SecurityAccessDebuggerPanel
          session={mockSession}
          ontology={null}
          ontologies={[{ apiName: "mro", displayName: "Aviation MRO", activeVersion: 9, createdAt: "" }]}
        />
      </ToastProvider>,
    );

    fireEvent.change(screen.getByTestId("debugger-input-pk"), { target: { value: "WO-1" } });
    fireEvent.click(screen.getByTestId("btn-run-security-explain"));

    await waitFor(() => {
      expect(screen.getByTestId("debugger-layer-L1_TENANT_ORG")).toBeTruthy();
      expect(screen.getByTestId("debugger-layer-L4_RESTRICTED_VIEW")).toBeTruthy();
      expect(screen.getByTestId("debugger-layer-L7_KINETIC_ACTION_ELIGIBILITY")).toBeTruthy();
      expect(screen.getByTestId("debugger-prop-emergencyContactCipher")).toBeTruthy();
      expect(screen.getByTestId("debugger-action-closeOrder")).toBeTruthy();
    });
  });

  it("opens Why Disabled popover and explains StateMachine & permission blockers", async () => {
    vi.spyOn(globalThis, "fetch").mockResolvedValue(
      new Response(
        JSON.stringify({
          mode: "SELF_DIAGNOSIS",
          ontology: "mro",
          ontologyVersion: 9,
          orgId: "default",
          subjectUserId: "alice",
          objectType: "WorkOrder",
          pk: "WO-1",
          objectExists: true,
          visible: true,
          layers: [],
          properties: [],
          actions: [
            {
              actionType: "closeOrder",
              allowed: false,
              permissionOk: true,
              writePolicyOk: true,
              stateMachineOk: false,
              cipherEncryptOk: true,
              reasons: ['StateMachine property "status" is in terminal state "CLOSED"'],
              remediation: 'Terminal state "CLOSED" cannot transition via "closeOrder"',
            },
          ],
        }),
        { status: 200, headers: { "Content-Type": "application/json" } },
      ),
    );

    render(
      <ToastProvider>
        <ActionWhyDisabledPopover
          session={mockSession}
          objectType="WorkOrder"
          pk="WO-1"
          actionType="closeOrder"
        />
      </ToastProvider>,
    );

    fireEvent.click(screen.getByTestId("btn-why-disabled-closeOrder"));
    await waitFor(() => {
      expect(screen.getByTestId("action-why-disabled-modal").textContent).toContain("CLOSED");
    });
  });
});
