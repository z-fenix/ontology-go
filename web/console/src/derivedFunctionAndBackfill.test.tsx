import { cleanup, fireEvent, render, screen, waitFor } from "@testing-library/react";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import i18n from "./i18n";
import type { CompiledOntology, MigrationBackfillJob, ObjectView, WorkshopWidgetSpec } from "./types";
import type { SessionConfig } from "./api";
import { ComputeErrorBadge } from "./components/ComputeErrorBadge";
import { MigrationBackfillJobsCard } from "./components/MigrationBackfillJobsCard";
import { WorkshopObjectTableWidget } from "./views/WorkshopTableOps";
import { ToastProvider } from "./design-system";

const mockListMigrationBackfills = vi.fn();
const mockResumeMigrationBackfill = vi.fn();

vi.mock("./api", async (importOriginal) => {
  const actual = await importOriginal<typeof import("./api")>();
  return {
    ...actual,
    listMigrationBackfills: (...args: unknown[]) => mockListMigrationBackfills(...args),
    resumeMigrationBackfill: (...args: unknown[]) => mockResumeMigrationBackfill(...args),
  };
});

const baseSession: SessionConfig = {
  ontology: "mro",
  actor: "alice",
  groups: "sys_admin",
  token: "",
  scenarioId: "",
  branch: "main",
};

const sampleOntology: CompiledOntology = {
  apiName: "mro",
  displayName: "MRO",
  version: 10,
  objectTypes: {
    WorkOrder: {
      apiName: "WorkOrder",
      displayName: "Work Order",
      primaryKey: "id",
      propertyOrder: ["id", "title", "riskScore"],
      properties: {
        id: { apiName: "id", type: { base: "string" } },
        title: { apiName: "title", type: { base: "string" } },
        riskScore: {
          apiName: "riskScore",
          type: { base: "double" },
          derived: {
            function: {
              ref: "computeOrderRiskBatch",
              inputProperties: ["title"],
              timeoutMs: 2000,
            },
          },
        },
      },
    },
  },
  linkTypes: {},
  actionTypes: {},
} as unknown as CompiledOntology;

const sampleJobs: MigrationBackfillJob[] = [
  {
    id: "mbf_running_01",
    ontology: "mro",
    ontologyVersion: 10,
    migrationKey: "transformProperty:WorkOrder.priorityBand:abc",
    objectType: "WorkOrder",
    property: "priorityBand",
    mode: "TRANSFORM_EXPR",
    expr: 'object.priority <= 2 ? "URGENT" : "NORMAL"',
    status: "RUNNING",
    totalEstimated: 25000,
    processedRows: 15000,
    skippedEditedRows: 18,
    lastPk: "WO-15018",
    createdAt: "2026-12-26T10:00:00Z",
    updatedAt: "2026-12-26T10:01:00Z",
  },
  {
    id: "mbf_failed_02",
    ontology: "mro",
    ontologyVersion: 10,
    migrationKey: "backfill:WorkOrder.region:def",
    objectType: "WorkOrder",
    property: "region",
    mode: "DEFAULT_VALUE",
    defaultValue: "CN-EAST",
    status: "FAILED",
    totalEstimated: 20000,
    processedRows: 10000,
    skippedEditedRows: 7,
    lastPk: "WO-10007",
    lastError: "temporary db lock timeout",
    createdAt: "2026-12-26T09:00:00Z",
    updatedAt: "2026-12-26T09:05:00Z",
  },
  {
    id: "mbf_done_03",
    ontology: "mro",
    ontologyVersion: 9,
    migrationKey: "backfill:WorkOrder.tier:ghi",
    objectType: "WorkOrder",
    property: "tier",
    mode: "DEFAULT_VALUE",
    defaultValue: "GOLD",
    status: "SUCCEEDED",
    totalEstimated: 12000,
    processedRows: 11995,
    skippedEditedRows: 5,
    lastPk: "WO-12000",
    createdAt: "2026-12-25T09:00:00Z",
    updatedAt: "2026-12-25T09:02:00Z",
  },
];

describe("Function-derived __computeErrors badge and migration backfill progress card", () => {
  beforeEach(async () => {
    vi.clearAllMocks();
    await i18n.changeLanguage("zh-CN");
  });

  afterEach(() => {
    cleanup();
  });

  it("renders non-silent ComputeErrorBadge in both zh-CN and en-US and inside Workshop table", async () => {
    const { rerender } = render(<ComputeErrorBadge property="riskScore" code="FUNCTION_UNAVAILABLE" />);
    const badgeZh = screen.getByTestId("compute-error-badge-riskScore");
    expect(badgeZh.textContent).toContain("计算暂不可用");
    expect(badgeZh.getAttribute("title")).toContain("FUNCTION_UNAVAILABLE");

    await i18n.changeLanguage("en-US");
    rerender(<ComputeErrorBadge property="riskScore" code="FUNCTION_UNAVAILABLE" />);
    const badgeEn = screen.getByTestId("compute-error-badge-riskScore");
    expect(badgeEn.textContent).toContain("Compute unavailable");
    expect(badgeEn.getAttribute("title")).toContain("FUNCTION_UNAVAILABLE");

    const widget: WorkshopWidgetSpec = {
      id: "wo-table",
      kind: "object_table",
      objectType: "WorkOrder",
      columns: ["id", "title", "riskScore"],
    };
    const rows: ObjectView[] = [
      {
        type: "WorkOrder",
        pk: "WO-1",
        rid: "ri.onto.object.mro.WorkOrder.WO-1",
        version: 1,
        properties: { id: "WO-1", title: "Blade Inspection", riskScore: null },
        __computeErrors: { riskScore: "FUNCTION_UNAVAILABLE" },
      },
    ];

    render(
      <ToastProvider>
        <WorkshopObjectTableWidget
          widget={widget}
          title="Orders"
          ontology={sampleOntology}
          session={baseSession}
          rows={rows}
          loading={false}
          locale="en-US"
          selectedRow={null}
          onSelectRow={() => undefined}
          onRefresh={() => undefined}
        />
      </ToastProvider>,
    );

    const tableBadge = screen.getAllByTestId("compute-error-badge-riskScore").at(-1)!;
    expect(tableBadge.textContent).toContain("Compute unavailable");
  });

  it("displays RUNNING/FAILED/SUCCEEDED backfill jobs with skippedEditedRows and resumes FAILED job", async () => {
    mockListMigrationBackfills.mockResolvedValue(sampleJobs);
    mockResumeMigrationBackfill.mockResolvedValue({
      ...sampleJobs[1],
      status: "PENDING",
      lastError: "",
    });

    render(<MigrationBackfillJobsCard session={baseSession} />);

    await waitFor(() => {
      expect(screen.getByTestId("migration-backfill-job-mbf_running_01")).toBeTruthy();
      expect(screen.getByTestId("migration-backfill-job-mbf_failed_02")).toBeTruthy();
      expect(screen.getByTestId("migration-backfill-job-mbf_done_03")).toBeTruthy();
    });

    expect(screen.getByTestId("backfill-skipped-mbf_running_01").textContent).toContain("18");
    expect(screen.getByTestId("migration-backfill-job-mbf_failed_02").textContent).toContain("temporary db lock timeout");

    fireEvent.click(screen.getByTestId("resume-backfill-mbf_failed_02"));

    await waitFor(() => {
      expect(mockResumeMigrationBackfill).toHaveBeenCalledWith(baseSession, "mbf_failed_02");
      expect(screen.queryByTestId("resume-backfill-mbf_failed_02")).toBeNull();
      expect(screen.getByTestId("migration-backfill-job-mbf_failed_02").textContent).toContain("待执行");
    });
  });
});
