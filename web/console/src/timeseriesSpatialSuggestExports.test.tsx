import { cleanup, fireEvent, render, screen, waitFor } from "@testing-library/react";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import i18n from "./i18n";
import type { SessionConfig } from "./api";
import { ToastProvider } from "./design-system";
import { GovernedActionForm } from "./components/GovernedActionForm";
import { GovernedExportModal } from "./components/GovernedExportModal";
import { MigrationBackfillJobsCard } from "./components/MigrationBackfillJobsCard";
import { TimeSeriesInlineChart } from "./components/TimeSeriesInlineChart";
import type { ActionType, CompiledOntology, VectorBackfillJob } from "./types";

const suggestObjectsOfTypeMock = vi.fn();
const exportObjectTypeFileMock = vi.fn();
const getExportJobMock = vi.fn();
const downloadExportJobFileMock = vi.fn();
const listMigrationBackfillsMock = vi.fn();
const listVectorBackfillsMock = vi.fn();
const startVectorBackfillMock = vi.fn();
const transitionVectorBackfillMock = vi.fn();
const getTimeSeriesPointsMock = vi.fn();

vi.mock("./api", async (importOriginal) => {
  const actual = await importOriginal<typeof import("./api")>();
  return {
    ...actual,
    suggestObjectsOfType: (...args: unknown[]) => suggestObjectsOfTypeMock(...args),
    exportObjectTypeFile: (...args: unknown[]) => exportObjectTypeFileMock(...args),
    getExportJob: (...args: unknown[]) => getExportJobMock(...args),
    downloadExportJobFile: (...args: unknown[]) => downloadExportJobFileMock(...args),
    listMigrationBackfills: (...args: unknown[]) => listMigrationBackfillsMock(...args),
    listVectorBackfills: (...args: unknown[]) => listVectorBackfillsMock(...args),
    startVectorBackfill: (...args: unknown[]) => startVectorBackfillMock(...args),
    transitionVectorBackfill: (...args: unknown[]) => transitionVectorBackfillMock(...args),
    getTimeSeriesPoints: (...args: unknown[]) => getTimeSeriesPointsMock(...args),
  };
});

const baseSession: SessionConfig = {
  ontology: "mro",
  actor: "alice",
  groups: "sys_admin",
  token: "test-token",
  scenarioId: "",
  branch: "main",
};

const sampleOntology: CompiledOntology = {
  apiName: "mro",
  displayName: "MRO",
  version: 12,
  objectTypes: {
    Aircraft: {
      apiName: "Aircraft",
      displayName: "Aircraft",
      primaryKey: "tail",
      titleProperty: "name",
      propertyOrder: ["tail", "name"],
      properties: {
        tail: { apiName: "tail", type: { base: "string" }, required: true },
        name: { apiName: "name", type: { base: "string" }, required: true },
      },
    },
  },
  linkTypes: {},
  actionTypes: {},
} as unknown as CompiledOntology;

const dispatchAction: ActionType = {
  apiName: "dispatchAircraft",
  displayName: "Dispatch Aircraft",
  paramOrder: ["aircraft", "note"],
  parameters: {
    aircraft: {
      apiName: "aircraft",
      displayName: "Aircraft",
      required: true,
      type: { kind: "objectRef", objectType: "Aircraft" },
    },
    note: {
      apiName: "note",
      displayName: "Note",
      required: false,
      type: { kind: "primitive", base: "string" },
    },
  },
} as unknown as ActionType;

describe("TimeSeries Formula, Security-Trimmed Suggest, Vector Backfill & Async Streaming Export UI", () => {
  beforeEach(() => {
    vi.clearAllMocks();
    listMigrationBackfillsMock.mockResolvedValue([]);
    listVectorBackfillsMock.mockResolvedValue([]);
    URL.createObjectURL = vi.fn(() => "blob:mock-url");
    URL.revokeObjectURL = vi.fn();
  });

  afterEach(async () => {
    cleanup();
    await i18n.changeLanguage("zh-CN");
  });

  it("renders security-trimmed /suggest autocomplete popover on objectRef inputs and selects PK in zh-CN and en-US", async () => {
    suggestObjectsOfTypeMock.mockResolvedValue({
      ontologyVersion: 12,
      suggestions: [
        {
          objectType: "Aircraft",
          pk: "B-919A",
          rid: "ri.onto.object.mro.Aircraft.B-919A",
          title: "Comac C919 Alpha",
          matchedField: "name",
          score: 0.98,
          markings: ["ORGANIZATION:OPS"],
        },
      ],
    });

    await i18n.changeLanguage("en-US");
    render(
      <ToastProvider>
        <GovernedActionForm ontology={sampleOntology} session={baseSession} action={dispatchAction} />
      </ToastProvider>,
    );

    const input = screen.getByTestId("action-param-dispatchAircraft-aircraft") as HTMLInputElement;
    fireEvent.focus(input);
    fireEvent.change(input, { target: { value: "C919" } });

    await waitFor(() => {
      expect(suggestObjectsOfTypeMock).toHaveBeenCalledWith(baseSession, "Aircraft", {
        prefix: "C919",
        fuzzy: true,
        limit: 8,
      });
      expect(screen.getByTestId("action-objectref-suggest-popover")).toBeTruthy();
      expect(screen.getByTestId("action-suggest-item-B-919A")).toBeTruthy();
    });

    expect(screen.getByTestId("action-objectref-suggest-popover").textContent).toContain("Matched: name");
    expect(screen.getByTestId("action-objectref-suggest-popover").textContent).toContain("ORGANIZATION:OPS");

    fireEvent.mouseDown(screen.getByTestId("action-suggest-item-B-919A"));
    expect(input.value).toBe("B-919A");

    cleanup();
    await i18n.changeLanguage("zh-CN");
    render(
      <ToastProvider>
        <GovernedActionForm ontology={sampleOntology} session={baseSession} action={dispatchAction} />
      </ToastProvider>,
    );
    const zhInput = screen.getByTestId("action-param-dispatchAircraft-aircraft") as HTMLInputElement;
    fireEvent.focus(zhInput);
    await waitFor(() => {
      expect(screen.getByTestId("action-objectref-suggest-popover").textContent).toContain("命中: name");
    });
  });

  it("supports million-row async_stream S3 export toggle, status polling, and download in GovernedExportModal", async () => {
    exportObjectTypeFileMock.mockResolvedValue({
      mode: "ASYNC_RUNNING",
      exportId: "exp_stream_01",
      job: {
        id: "exp_stream_01",
        ontology: "mro",
        objectType: "Aircraft",
        format: "parquet",
        mode: "async_stream",
        status: "COMPLETED",
        rowCount: 125000,
        processedRows: 125000,
        byteSize: 204800,
        redactedColumns: [],
        watermarkDigest: "wm_abc",
        requestedBy: "alice",
        createdAt: "2026-12-30T00:00:00Z",
        updatedAt: "2026-12-30T00:00:05Z",
      },
    });
    downloadExportJobFileMock.mockResolvedValue({
      mode: "DOWNLOADED",
      blob: new Blob(["PAR1"], { type: "application/vnd.apache.parquet" }),
      filename: "Aircraft_exp_stream_01.parquet",
      rowCount: 125000,
    });

    await i18n.changeLanguage("en-US");
    render(
      <ToastProvider>
        <GovernedExportModal open onClose={() => undefined} session={baseSession} objectType="Aircraft" />
      </ToastProvider>,
    );

    const toggle = screen.getByTestId("export-async-stream-toggle") as HTMLInputElement;
    fireEvent.click(toggle);
    expect(toggle.checked).toBe(true);
    expect((screen.getByTestId("governed-export-max-rows") as HTMLInputElement).value).toBe("1000000");

    fireEvent.change(screen.getByTestId("governed-export-format"), { target: { value: "parquet" } });
    fireEvent.click(screen.getByTestId("governed-export-submit"));

    await waitFor(() => {
      expect(exportObjectTypeFileMock).toHaveBeenCalledWith(baseSession, "Aircraft", {
        format: "parquet",
        mode: "async_stream",
        where: undefined,
        maxRows: 1000000,
        justification: undefined,
      });
      expect(screen.getByTestId("export-async-progress")).toBeTruthy();
      expect(screen.getByTestId("export-async-download-btn")).toBeTruthy();
    });

    expect(screen.getByTestId("export-async-progress").textContent).toContain("125,000");
    fireEvent.click(screen.getByTestId("export-async-download-btn"));

    await waitFor(() => {
      expect(downloadExportJobFileMock).toHaveBeenCalledWith(baseSession, "exp_stream_01", "Aircraft_exp_stream_01.parquet");
    });
  });

  it("manages resumable vector backfill start, pause, resume, and cancel inside MigrationBackfillJobsCard", async () => {
    const initialJob: VectorBackfillJob = {
      id: "vbf_01",
      ontology: "mro",
      ontologyVersion: 12,
      objectType: "Aircraft",
      property: "_default",
      embeddingMode: "deterministic",
      batchSize: 200,
      rateLimitRps: 50,
      lastPk: "B-100",
      processedRows: 100,
      totalEstimated: 500,
      failedRows: 0,
      status: "RUNNING",
      createdAt: "2026-12-30T00:00:00Z",
      updatedAt: "2026-12-30T00:00:01Z",
    };
    listVectorBackfillsMock.mockResolvedValue([initialJob]);
    startVectorBackfillMock.mockResolvedValue({
      ...initialJob,
      id: "vbf_02",
      objectType: "WorkOrder",
      status: "PENDING",
      processedRows: 0,
    });
    transitionVectorBackfillMock
      .mockResolvedValueOnce({ ...initialJob, status: "PAUSED" })
      .mockResolvedValueOnce({ ...initialJob, status: "PENDING" })
      .mockResolvedValueOnce({ ...initialJob, status: "CANCELLED" });

    await i18n.changeLanguage("zh-CN");
    render(<MigrationBackfillJobsCard session={baseSession} initialJobs={[]} />);

    await waitFor(() => {
      expect(screen.getByTestId("vector-backfill-jobs-panel")).toBeTruthy();
      expect(screen.getByTestId("vector-backfill-job-vbf_01")).toBeTruthy();
    });

    fireEvent.click(screen.getByTestId("vector-backfill-pause-vbf_01"));
    await waitFor(() => {
      expect(transitionVectorBackfillMock).toHaveBeenCalledWith(baseSession, "vbf_01", "pause");
      expect(screen.getByTestId("vector-backfill-resume-vbf_01")).toBeTruthy();
    });

    fireEvent.click(screen.getByTestId("vector-backfill-resume-vbf_01"));
    await waitFor(() => {
      expect(transitionVectorBackfillMock).toHaveBeenCalledWith(baseSession, "vbf_01", "resume");
    });

    fireEvent.click(screen.getByTestId("vector-backfill-cancel-vbf_01"));
    await waitFor(() => {
      expect(transitionVectorBackfillMock).toHaveBeenCalledWith(baseSession, "vbf_01", "cancel");
      expect(screen.getByTestId("vector-backfill-job-vbf_01").textContent).toContain("已取消");
    });

    fireEvent.change(screen.getByTestId("vector-backfill-type-input"), { target: { value: "WorkOrder" } });
    fireEvent.change(screen.getByTestId("vector-backfill-mode-select"), { target: { value: "deterministic" } });
    fireEvent.click(screen.getByTestId("vector-backfill-start-btn"));

    await waitFor(() => {
      expect(startVectorBackfillMock).toHaveBeenCalledWith(baseSession, {
        objectType: "WorkOrder",
        property: "_default",
        embeddingMode: "deterministic",
        batchSize: 200,
        rateLimitRps: 50,
      });
      expect(screen.getByTestId("vector-backfill-job-vbf_02")).toBeTruthy();
    });
  });

  it("displays derived formula timeseries badge in TimeSeriesInlineChart in both locales", async () => {
    getTimeSeriesPointsMock.mockResolvedValue({
      seriesId: "formula:B-919A:tempDelta",
      source: "formula:rolling_mean",
      unit: "C",
      points: [
        { ts: "2026-12-30T00:00:00Z", value: 12.5 },
        { ts: "2026-12-30T00:15:00Z", value: 14.2 },
      ],
    });

    await i18n.changeLanguage("en-US");
    render(
      <TimeSeriesInlineChart
        session={baseSession}
        objectType="Aircraft"
        pk="B-919A"
        property="tempDelta"
        formulaSummary="egt - ambient"
      />,
    );

    await waitFor(() => {
      const badge = screen.getByTestId("derived-timeseries-formula-badge");
      expect(badge.textContent).toContain("Derived Formula Series");
      expect(badge.getAttribute("title")).toBe("egt - ambient");
    });

    cleanup();
    await i18n.changeLanguage("zh-CN");
    render(
      <TimeSeriesInlineChart
        session={baseSession}
        objectType="Aircraft"
        pk="B-919A"
        property="tempDelta"
      />,
    );

    await waitFor(() => {
      const badge = screen.getByTestId("derived-timeseries-formula-badge");
      expect(badge.textContent).toContain("声明式派生时序");
    });
  });
});
