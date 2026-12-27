import { cleanup, fireEvent, render, screen, waitFor } from "@testing-library/react";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import i18n from "./i18n";
import type { ActionType, CompiledOntology, ObjectView, WorkshopWidgetSpec } from "./types";
import type { SessionConfig } from "./api";
import { ApiError } from "./api";
import { GovernedActionForm } from "./components/GovernedActionForm";
import { ObjectWritebackStatusHeaderBadge } from "./components/WritebackStatusBadge";
import { WorkshopObjectTableWidget } from "./views/WorkshopTableOps";
import { ToastProvider } from "./design-system";

const mockValidateAction = vi.fn();
const mockApplyAction = vi.fn();
const mockGetObjectWritebackStatus = vi.fn();
const mockBatchObjectWritebackStatus = vi.fn();

vi.mock("./api", async (importOriginal) => {
  const actual = await importOriginal<typeof import("./api")>();
  return {
    ...actual,
    validateAction: (...args: unknown[]) => mockValidateAction(...args),
    applyAction: (...args: unknown[]) => mockApplyAction(...args),
    getObjectWritebackStatus: (...args: unknown[]) => mockGetObjectWritebackStatus(...args),
    batchObjectWritebackStatus: (...args: unknown[]) => mockBatchObjectWritebackStatus(...args),
  };
});

const baseSession: SessionConfig = {
  ontology: "mro",
  actor: "alice",
  groups: "org_admin",
  token: "",
  scenarioId: "",
  branch: "main",
};

const sampleAction: ActionType = {
  apiName: "rescheduleWorkOrder",
  displayName: "Reschedule Work Order",
  parameters: {
    workOrder: { apiName: "workOrder", type: { kind: "objectRef", objectType: "WorkOrder" }, required: true },
    bay: { apiName: "bay", type: { kind: "primitive", base: "string" }, required: true },
    scheduledStart: { apiName: "scheduledStart", type: { kind: "primitive", base: "string" }, required: true },
  },
  paramOrder: ["workOrder", "bay", "scheduledStart"],
  submissionCriteria: [
    {
      function: {
        ref: "validateScheduleCapacity",
        params: { workOrder: "{{params.workOrder}}", bay: "{{params.bay}}" },
        timeoutMs: 3000,
      },
      message: "Hangar capacity exceeded",
    },
  ],
};

const sampleOntology: CompiledOntology = {
  apiName: "mro",
  displayName: "MRO",
  version: 9,
  objectTypes: {
    WorkOrder: {
      apiName: "WorkOrder",
      displayName: "Work Order",
      primaryKey: "id",
      titleProperty: "title",
      propertyOrder: ["id", "title"],
      properties: {
        id: { apiName: "id", type: { base: "string" }, required: true },
        title: { apiName: "title", type: { base: "string" }, required: true },
      },
    },
  },
  linkTypes: {},
  actionTypes: { rescheduleWorkOrder: sampleAction },
  writebackSinks: {
    erpSync: { apiName: "erpSync", objectType: "WorkOrder", enabled: true },
  },
} as unknown as CompiledOntology;

describe("Function action validators (parameterErrors) and writeback status badges", () => {
  beforeEach(async () => {
    mockValidateAction.mockReset();
    mockApplyAction.mockReset();
    mockGetObjectWritebackStatus.mockReset();
    mockBatchObjectWritebackStatus.mockReset();
    await i18n.changeLanguage("en-US");
  });

  afterEach(() => {
    cleanup();
  });

  it("renders inline parameterErrors from 422 SUBMISSION_CRITERIA_FAILED and clears them on user edit", async () => {
    mockValidateAction.mockRejectedValueOnce(
      new ApiError(422, "SUBMISSION_CRITERIA_FAILED", "Bay OVERLOADED is full", {
        parameterErrors: {
          bay: "Bay OVERLOADED is at 100% capacity",
          scheduledStart: "Choose a start time after 14:00Z",
        },
      }),
    );

    render(
      <GovernedActionForm
        ontology={sampleOntology}
        session={baseSession}
        action={sampleAction}
        initialValues={{ workOrder: "WO-1", bay: "OVERLOADED", scheduledStart: "2026-12-27T08:00:00Z" }}
      />,
    );

    fireEvent.click(screen.getByTestId("action-validate-rescheduleWorkOrder"));

    await waitFor(() => {
      expect(screen.getByTestId("param-error-bay").textContent).toContain("Bay OVERLOADED is at 100% capacity");
      expect(screen.getByTestId("param-error-scheduledStart").textContent).toContain("Choose a start time after 14:00Z");
    });

    // Editing bay clears only bay's inline error
    fireEvent.change(screen.getByTestId("action-param-rescheduleWorkOrder-bay"), {
      target: { value: "BAY-2" },
    });
    expect(screen.queryByTestId("param-error-bay")).toBeNull();
    expect(screen.getByTestId("param-error-scheduledStart")).toBeTruthy();
  });

  it("displays fail-closed banner on 503 VALIDATION_FUNCTION_UNAVAILABLE", async () => {
    mockApplyAction.mockRejectedValueOnce(
      new ApiError(503, "VALIDATION_FUNCTION_UNAVAILABLE", "validation function timed out"),
    );

    render(
      <GovernedActionForm
        ontology={sampleOntology}
        session={baseSession}
        action={sampleAction}
        initialValues={{ workOrder: "WO-1", bay: "BAY-1", scheduledStart: "2026-12-27T15:00:00Z" }}
      />,
    );

    fireEvent.click(screen.getByTestId("action-apply-rescheduleWorkOrder"));

    await waitFor(() => {
      expect(screen.getByText(/fail-closed/i)).toBeTruthy();
    });
  });

  it("renders Object 360 header writeback status badge and Workshop table batch status column in both locales", async () => {
    mockGetObjectWritebackStatus.mockResolvedValue({
      ontology: "mro",
      objectType: "WorkOrder",
      pk: "WO-1",
      overallStatus: "FAILED_DLQ",
      sinks: [{ sinkName: "erpSync", status: "FAILED_DLQ", lastOutboxId: 10, attempts: 3 }],
    });
    mockBatchObjectWritebackStatus.mockResolvedValue({
      ontology: "mro",
      objectType: "WorkOrder",
      results: {
        "WO-1": {
          ontology: "mro",
          objectType: "WorkOrder",
          pk: "WO-1",
          overallStatus: "SYNCED",
          sinks: [{ sinkName: "erpSync", status: "SYNCED", lastOutboxId: 11, attempts: 1 }],
        },
        "WO-2": {
          ontology: "mro",
          objectType: "WorkOrder",
          pk: "WO-2",
          overallStatus: "STAGED_IN_SCENARIO",
          stagedInScenario: true,
          sinks: [{ sinkName: "erpSync", status: "STAGED_IN_SCENARIO", lastOutboxId: 0, attempts: 0 }],
        },
      },
    });

    const rows: ObjectView[] = [
      { type: "WorkOrder", pk: "WO-1", rid: "ri.wo.1", version: 1, properties: { id: "WO-1", title: "Order 1" } },
      { type: "WorkOrder", pk: "WO-2", rid: "ri.wo.2", version: 1, properties: { id: "WO-2", title: "Order 2" } },
    ];
    const widget: WorkshopWidgetSpec = {
      id: "tbl_wo",
      kind: "object_table",
      title: "Orders",
      objectType: "WorkOrder",
      columns: ["id", "title"],
    };

    render(
      <ToastProvider>
        <ObjectWritebackStatusHeaderBadge session={baseSession} ontology={sampleOntology} objectType="WorkOrder" pk="WO-1" />
        <WorkshopObjectTableWidget
          widget={widget}
          title="Orders"
          ontology={sampleOntology}
          session={baseSession}
          locale="en-US"
          rows={rows}
          loading={false}
          selectedRow={null}
          onSelectRow={() => undefined}
          onRefresh={() => undefined}
        />
      </ToastProvider>,
    );

    await waitFor(() => {
      expect(screen.getByTestId("writeback-status-badge-FAILED_DLQ").textContent).toContain("Writeback: Failed (DLQ)");
      expect(screen.getByTestId("workshop-col-writeback-tbl_wo").textContent).toContain("Writeback Status");
      expect(screen.getByTestId("workshop-writeback-cell-WO-1").textContent).toContain("Synced");
      expect(screen.getByTestId("workshop-writeback-cell-WO-2").textContent).toContain("Staged in Scenario");
    });

    await i18n.changeLanguage("zh-CN");
    await waitFor(() => {
      expect(screen.getByTestId("writeback-status-badge-FAILED_DLQ").textContent).toContain("外部写回: 死信失败");
      expect(screen.getByTestId("workshop-col-writeback-tbl_wo").textContent).toContain("写回状态");
      expect(screen.getByTestId("workshop-writeback-cell-WO-1").textContent).toContain("已同步");
      expect(screen.getByTestId("workshop-writeback-cell-WO-2").textContent).toContain("沙箱暂存");
    });
  });
});
