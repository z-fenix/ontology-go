import { cleanup, fireEvent, render, screen, waitFor } from "@testing-library/react";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { ApiError, type SessionConfig } from "./api";
import { AccessWhatIfSimulatorPanel } from "./components/AccessWhatIfSimulatorPanel";
import { GovernedExportModal } from "./components/GovernedExportModal";
import { SecurityFourEyesPanel } from "./components/SecurityFourEyesPanel";
import { ToastProvider } from "./design-system";
import i18n from "./i18n";
import type {
  AccessSimulateResult,
  GovernedExportJob,
  GovernedExportResult,
  SecurityChangeRequest,
  SecurityGovernancePolicy,
} from "./types";

const mockExportObjectTypeFile = vi.fn();
const mockGetSecurityGovernancePolicy = vi.fn();
const mockUpdateSecurityGovernancePolicy = vi.fn();
const mockListSecurityChangeRequests = vi.fn();
const mockDecideSecurityChangeRequest = vi.fn();
const mockCancelSecurityChangeRequest = vi.fn();
const mockListExportJobs = vi.fn();
const mockDecideExportJob = vi.fn();
const mockDownloadExportJobFile = vi.fn();
const mockListIAMUsersBrief = vi.fn();
const mockSimulateAccessImpact = vi.fn();

vi.mock("./api", async (importOriginal) => {
  const actual = await importOriginal<typeof import("./api")>();
  return {
    ...actual,
    exportObjectTypeFile: (...args: unknown[]) => mockExportObjectTypeFile(...args),
    getSecurityGovernancePolicy: (...args: unknown[]) => mockGetSecurityGovernancePolicy(...args),
    updateSecurityGovernancePolicy: (...args: unknown[]) => mockUpdateSecurityGovernancePolicy(...args),
    listSecurityChangeRequests: (...args: unknown[]) => mockListSecurityChangeRequests(...args),
    decideSecurityChangeRequest: (...args: unknown[]) => mockDecideSecurityChangeRequest(...args),
    cancelSecurityChangeRequest: (...args: unknown[]) => mockCancelSecurityChangeRequest(...args),
    listExportJobs: (...args: unknown[]) => mockListExportJobs(...args),
    decideExportJob: (...args: unknown[]) => mockDecideExportJob(...args),
    downloadExportJobFile: (...args: unknown[]) => mockDownloadExportJobFile(...args),
    listIAMUsersBrief: (...args: unknown[]) => mockListIAMUsersBrief(...args),
    simulateAccessImpact: (...args: unknown[]) => mockSimulateAccessImpact(...args),
  };
});

const SESSION: SessionConfig = {
  actor: "secadmin",
  groups: "sys_admin",
  token: "test-jwt",
  ontology: "supply_chain",
  scenarioId: "",
};

const SAMPLE_POLICY: SecurityGovernancePolicy = {
  orgId: "default",
  requireDualApprovalForSecurity: true,
  exportMaxRows: 10000,
  exportApprovalThresholdRows: 500,
  exportRequire428OnSensitive: true,
};

const SAMPLE_REQ: SecurityChangeRequest = {
  id: "secchg_1001",
  orgId: "default",
  changeKind: "MARKING_POLICY",
  targetId: "COMPARTMENT:AVIONICS",
  payload: { op: "upsert" },
  diffSummary: "Upsert CBAC marking COMPARTMENT:AVIONICS",
  requestedBy: "alice",
  justification: "Enable avionics compartment per CAB-2026",
  status: "PENDING",
  createdAt: "2026-12-23T10:00:00Z",
  updatedAt: "2026-12-23T10:00:00Z",
};

const SAMPLE_EXPORT_JOB: GovernedExportJob = {
  id: "exp_9001",
  orgId: "default",
  ontology: "supply_chain",
  objectType: "Shipment",
  format: "xlsx",
  rowCount: 1200,
  redactedColumns: ["carrierCost"],
  watermarkDigest: "sha256:wm1234",
  justification: "Quarterly logistics audit extract",
  status: "PENDING_APPROVAL",
  requestedBy: "alice",
  createdAt: "2026-12-23T10:05:00Z",
  updatedAt: "2026-12-23T10:05:00Z",
};

const SAMPLE_SIM: AccessSimulateResult = {
  ontology: "supply_chain",
  ontologyVersion: 2,
  sideEffects: "NONE",
  before: {
    userId: "usr-bob",
    username: "bob",
    groups: ["ops_crew"],
    roles: ["workbench_operator"],
    clearance: "INTERNAL",
    markings: [],
  },
  after: {
    userId: "usr-bob",
    username: "bob",
    groups: ["ops_crew", "sys_admin"],
    roles: ["platform_admin", "workbench_operator"],
    clearance: "RESTRICTED",
    markings: ["COMPARTMENT:FINANCE"],
  },
  gainedObjectTypes: ["ClassifiedCargo"],
  lostObjectTypes: [],
  restrictedViewDeltas: [
    {
      objectType: "Shipment",
      hasRestrictedView: true,
      beforeAccessible: true,
      afterAccessible: true,
      beforeBypassed: false,
      afterBypassed: true,
      beforeVisibleCount: 4,
      afterVisibleCount: 18,
    },
  ],
  unlockedProperties: ["Shipment.unitMargin"],
  newlyRedactedProperties: [],
  gainedWorkshopApps: ["executiveTower"],
  lostWorkshopApps: [],
  gainedWorkshopPages: ["executiveTower/margins"],
  lostWorkshopPages: [],
  gainedActions: ["overrideDispatch"],
  lostActions: [],
};

beforeEach(() => {
  vi.clearAllMocks();
  URL.createObjectURL = vi.fn(() => "blob:mock-export");
  URL.revokeObjectURL = vi.fn();
});

afterEach(() => {
  cleanup();
});

describe.each(["zh-CN", "en-US"] as const)(
  "Governed Export, Four-Eyes Security Governance & Access What-If UI (%s)",
  (locale) => {
    beforeEach(async () => {
      await i18n.changeLanguage(locale);
    });

    it("handles HTTP 428 justification gate and renders watermarked receipt with redacted columns", async () => {
      const okRes: GovernedExportResult = {
        mode: "DOWNLOADED",
        blob: new Blob(["# ONTOLOGY_EXPORT_WATERMARK\nid,status\nS-1,ACTIVE\n"], { type: "text/csv" }),
        filename: "Shipment.csv",
        watermark: "ONTOLOGY-EXPORT|default|secadmin|sha256:99aa",
        exportId: "exp_ok_1",
        rowCount: 12,
        redactedColumns: ["carrierCost"],
      };
      mockExportObjectTypeFile
        .mockRejectedValueOnce(new ApiError(428, "EXPORT_JUSTIFICATION_REQUIRED", "need justification"))
        .mockResolvedValueOnce(okRes);

      render(
        <ToastProvider>
          <GovernedExportModal
            open
            onClose={() => {}}
            session={SESSION}
            objectType="Shipment"
            targetLabel="Shipment"
          />
        </ToastProvider>,
      );

      fireEvent.click(screen.getByTestId("governed-export-submit"));
      await waitFor(() => {
        expect(screen.getByText(/HTTP 428/)).toBeTruthy();
      });

      fireEvent.change(screen.getByTestId("governed-export-justification"), {
        target: { value: "Quarterly finance reconciliation export" },
      });
      fireEvent.click(screen.getByTestId("governed-export-submit"));

      await waitFor(() => {
        expect(screen.getByTestId("governed-export-receipt")).toBeTruthy();
      });
      expect(screen.getByText(/ONTOLOGY-EXPORT\|default\|secadmin\|sha256:99aa/)).toBeTruthy();
      expect(screen.getByText(/carrierCost/)).toBeTruthy();
    });

    it("renders Four-Eyes policy controls, pending change request approval, and export approval queue", async () => {
      mockGetSecurityGovernancePolicy.mockResolvedValue(SAMPLE_POLICY);
      mockListSecurityChangeRequests.mockResolvedValue([SAMPLE_REQ]);
      mockListExportJobs.mockResolvedValue([SAMPLE_EXPORT_JOB]);
      mockDecideSecurityChangeRequest.mockResolvedValue({
        changeRequest: { ...SAMPLE_REQ, status: "EXECUTED", decidedBy: "secadmin" },
      });

      render(
        <ToastProvider>
          <SecurityFourEyesPanel session={SESSION} />
        </ToastProvider>,
      );

      await waitFor(() => {
        expect(screen.getByTestId("secchg-row-secchg_1001")).toBeTruthy();
      });
      expect(screen.getByTestId("export-job-row-exp_9001")).toBeTruthy();

      fireEvent.click(screen.getByTestId("btn-approve-secchg-secchg_1001"));
      await waitFor(() => {
        expect(mockDecideSecurityChangeRequest).toHaveBeenCalledWith(
          SESSION,
          "secchg_1001",
          true,
          expect.any(String),
        );
      });
    });

    it("runs zero-side-effect Access What-If simulation and displays full blast-radius diff", async () => {
      mockListIAMUsersBrief.mockResolvedValue([
        { id: "usr-bob", username: "bob", displayName: "Bob Ops" },
      ]);
      mockSimulateAccessImpact.mockResolvedValue(SAMPLE_SIM);

      render(
        <ToastProvider>
          <AccessWhatIfSimulatorPanel
            session={SESSION}
            ontologies={[{ apiName: "supply_chain", displayName: "Supply Chain", activeVersion: 2, createdAt: "2026-12-23T00:00:00Z" }]}
          />
        </ToastProvider>,
      );

      await waitFor(() => {
        expect((screen.getByTestId("whatif-select-user") as HTMLSelectElement).value).toBe("usr-bob");
      });

      fireEvent.change(screen.getByTestId("whatif-add-markings"), {
        target: { value: "COMPARTMENT:FINANCE" },
      });
      fireEvent.click(screen.getByTestId("btn-run-whatif"));

      await waitFor(() => {
        expect(screen.getByTestId("whatif-result")).toBeTruthy();
      });
      expect(screen.getByText("+ClassifiedCargo")).toBeTruthy();
      expect(screen.getByText("+Shipment.unitMargin")).toBeTruthy();
      expect(screen.getByText("+executiveTower")).toBeTruthy();
      expect(screen.getByText("+overrideDispatch")).toBeTruthy();
      expect(screen.getByText(/18/)).toBeTruthy();
    });
  },
);
