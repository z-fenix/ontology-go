import { cleanup, fireEvent, render, screen, waitFor } from "@testing-library/react";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import i18n, { setAppLocale } from "./i18n";
import { ToastProvider } from "./design-system";
import { AutomateOpsPanel } from "./components/PipelineAndAutomateOpsPanel";
import { PlatformMonitorView } from "./modules/PlatformMonitorView";
import type { SessionConfig } from "./api";
import type { CompiledOntology, OpsStatus } from "./types";

const mockGetOpsStatus = vi.fn();
const mockProbeServiceHealth = vi.fn();
const mockListActionRuns = vi.fn();
const mockListFunctionRuntimes = vi.fn();
const mockListAutomationRuns = vi.fn();
const mockListAutomationDLQ = vi.fn();
const mockDryRunAutomation = vi.fn();
const mockReplayAutomationDLQ = vi.fn();
const mockDiscardAutomationDLQ = vi.fn();

vi.mock("./api", async () => {
  const actual = await vi.importActual<typeof import("./api")>("./api");
  return {
    ...actual,
    getOpsStatus: (...args: unknown[]) => mockGetOpsStatus(...args),
    probeServiceHealth: (...args: unknown[]) => mockProbeServiceHealth(...args),
    listActionRuns: (...args: unknown[]) => mockListActionRuns(...args),
    listFunctionRuntimes: (...args: unknown[]) => mockListFunctionRuntimes(...args),
    listAutomationRuns: (...args: unknown[]) => mockListAutomationRuns(...args),
    listAutomationDLQ: (...args: unknown[]) => mockListAutomationDLQ(...args),
    dryRunAutomation: (...args: unknown[]) => mockDryRunAutomation(...args),
    replayAutomationDLQ: (...args: unknown[]) => mockReplayAutomationDLQ(...args),
    discardAutomationDLQ: (...args: unknown[]) => mockDiscardAutomationDLQ(...args),
  };
});

const SESSION: SessionConfig = {
  ontology: "mro",
  actor: "alice",
  groups: "admin",
  token: "",
  scenarioId: "",
};

const ONTOLOGY: CompiledOntology = {
  apiName: "mro",
  displayName: "Aviation MRO",
  version: 7,
  objectTypes: {},
  linkTypes: {},
  actionTypes: {},
};

const SAMPLE_OPS: OpsStatus = {
  ontology: "mro",
  generatedAt: "2026-12-22T12:00:00Z",
  outbox: { headId: 240, totalEvents: 240 },
  indexer: {
    sources: [
      {
        source: "object:Aircraft",
        cursorPk: "B-5000",
        lastRunAt: "2026-12-22T11:59:00Z",
        failed: false,
        fullSyncEpoch: 3,
        fullSyncAfterPk: "B-5000",
        fullSyncSeen: 5000,
      },
      {
        source: "object:WorkOrder",
        cursorPk: "WO-900",
        lastRunAt: "2026-12-22T11:59:30Z",
        failed: false,
        fullSyncEpoch: 1,
        cdcSlot: "onto_slot_mro_wo",
        cdcLsn: "0/1A2B3C4",
      },
    ],
    search: [],
    kafkaOffsets: [],
  },
  fga: { cursors: [{ name: "fga:mro", lastId: 240, lag: 0, updatedAt: "2026-12-22T11:59:00Z" }], derivedTuples: {}, totalTuples: 48 },
  automate: {
    partitions: [{ partitionId: 0, lastOutboxId: 240, lag: 0, leaseOwner: "worker-1", updatedAt: "2026-12-22T11:59:00Z" }],
    statusCounts: { COMMITTED: 12, FAILED: 2 },
    deadLetterCounts: { RETRYING: 1, PENDING: 1 },
    recentRuns: [],
  },
  writebacks: { actionStatusCounts: {}, sideEffectCounts: {}, recentAttention: [] },
  scenarios: { OPEN: 1, PENDING_APPROVAL: 0, COMMITTED: 4 },
};

describe("Sync Reliability & Automate Hardening Console Views", () => {
  beforeEach(() => {
    vi.clearAllMocks();
    mockGetOpsStatus.mockResolvedValue(SAMPLE_OPS);
    mockProbeServiceHealth.mockResolvedValue({ "OMS (:8080)": { ok: true, latencyMs: 12 } });
    mockListActionRuns.mockResolvedValue([]);
    mockListFunctionRuntimes.mockResolvedValue([]);
    mockListAutomationRuns.mockResolvedValue({
      automations: [
        {
          apiName: "groundedThreshold",
          displayName: "Grounded Fleet Threshold",
          enabled: true,
          trigger: {
            objectSet: {
              objectType: "Aircraft",
              mode: "THRESHOLD",
              condition: "object.status == 'GROUNDED'",
              thresholdOp: "gte",
              thresholdValue: 3,
            },
          },
          action: { type: "createWorkOrder" },
          retryPolicy: { maxAttempts: 4, initialBackoffSeconds: 5, maxBackoffSeconds: 60, backoffMultiplier: 2 },
        },
      ],
      runs: [],
    });
    mockListAutomationDLQ.mockResolvedValue([
      {
        id: "adlq_retry_1",
        ontology: "mro",
        automationName: "groundedThreshold",
        triggerKind: "OBJECT_SET",
        objectType: "Aircraft",
        pk: "B-1234",
        actionType: "createWorkOrder",
        renderedParams: {},
        errorMessage: "RUNTIME_UNAVAILABLE: upstream 503",
        attempts: 2,
        maxAttempts: 4,
        status: "RETRYING",
        nextRetryAt: "2026-12-22T12:05:00Z",
        lastErrorCode: "RUNTIME_UNAVAILABLE",
        retryable: true,
        createdAt: "2026-12-22T12:00:00Z",
      },
      {
        id: "adlq_perm_2",
        ontology: "mro",
        automationName: "groundedThreshold",
        triggerKind: "OBJECT_SET",
        objectType: "Aircraft",
        pk: "B-9999",
        actionType: "createWorkOrder",
        renderedParams: {},
        errorMessage: "VALIDATION_FAILED: invalid state",
        attempts: 1,
        maxAttempts: 4,
        status: "PENDING",
        lastErrorCode: "VALIDATION_FAILED",
        retryable: false,
        createdAt: "2026-12-22T11:58:00Z",
      },
    ]);
    mockDryRunAutomation.mockResolvedValue({
      ontology: "mro",
      automationName: "groundedThreshold",
      triggerKind: "OBJECT_SET",
      actionType: "createWorkOrder",
      evaluationMode: "SQL_AGGREGATE",
      evaluatedCount: 20,
      matchedCount: 4,
      wouldTrigger: true,
      matches: [{ objectType: "Aircraft", pk: "B-1234" }],
      summary: "SQL COUNT(*) ObjectSet size 4 (threshold gte 3) -> trigger=true",
    });
  });

  afterEach(() => {
    cleanup();
  });

  it("renders chunked full-sync checkpoint, WAL CDC slot/LSN, and pure zh-CN / en-US labels in PlatformMonitorView", async () => {
    setAppLocale("zh-CN");
    await i18n.changeLanguage("zh-CN");
    const { rerender } = render(
      <ToastProvider>
        <PlatformMonitorView ontology={ONTOLOGY} session={SESSION} />
      </ToastProvider>,
    );

    await waitFor(() => expect(screen.getByTestId("monitor-indexer-table")).toBeTruthy());
    expect(screen.getByTestId("sync-chunked-progress").textContent).toContain("分批全量续传");
    expect(screen.getByTestId("sync-chunked-progress").textContent).toContain("5000");
    expect(screen.getByTestId("sync-wal-cdc").textContent).toContain("onto_slot_mro_wo");
    expect(screen.getByText(/0\/1A2B3C4/)).toBeTruthy();

    setAppLocale("en-US");
    await i18n.changeLanguage("en-US");
    rerender(
      <ToastProvider>
        <PlatformMonitorView ontology={ONTOLOGY} session={SESSION} />
      </ToastProvider>,
    );
    await waitFor(() => expect(screen.getByTestId("sync-chunked-progress").textContent).toContain("Chunked Full Sync"));
    expect(screen.getByTestId("sync-wal-cdc").textContent).toContain("WAL CDC");
  });

  it("renders Automate retry policy, SQL_AGGREGATE dry-run pushdown, and RETRYING/PENDING DLQ in zh-CN and en-US", async () => {
    setAppLocale("zh-CN");
    await i18n.changeLanguage("zh-CN");
    const { rerender } = render(
      <ToastProvider>
        <AutomateOpsPanel session={SESSION} />
      </ToastProvider>,
    );

    await waitFor(() => expect(screen.getByTestId("automate-dlq-table")).toBeTruthy());
    expect(screen.getByTestId("automate-retry-policy-groundedThreshold").textContent).toContain("自动重试");
    expect(screen.getByTestId("automate-dlq-retrying-count").textContent).toContain("重试中 1");
    expect(screen.getByTestId("automate-dlq-status-adlq_retry_1").textContent).toBe("自动重试中");
    expect(screen.getByTestId("automate-dlq-status-adlq_perm_2").textContent).toBe("待处理死信");
    expect(screen.getByText("第 2 / 4 次")).toBeTruthy();
    expect(screen.getByText("瞬态可重试")).toBeTruthy();
    expect(screen.getByText("永久失败")).toBeTruthy();

    fireEvent.click(screen.getByTestId("automate-dryrun-groundedThreshold"));
    await waitFor(() => expect(screen.getByTestId("automate-eval-mode")).toBeTruthy());
    expect(screen.getByTestId("automate-eval-mode").textContent).toBe("数据库聚合下推");

    // Switch to pure en-US and verify zero Chinese strings remain in these controls
    setAppLocale("en-US");
    await i18n.changeLanguage("en-US");
    rerender(
      <ToastProvider>
        <AutomateOpsPanel session={SESSION} />
      </ToastProvider>,
    );
    await waitFor(() => expect(screen.getByTestId("automate-eval-mode").textContent).toBe("SQL Aggregate Pushdown"));
    expect(screen.getByTestId("automate-dlq-status-adlq_retry_1").textContent).toBe("Retrying");
    expect(screen.getByTestId("automate-dlq-status-adlq_perm_2").textContent).toBe("Pending DLQ");
    expect(screen.getByText("2 / 4")).toBeTruthy();
    expect(screen.getByText("Transient")).toBeTruthy();
    expect(screen.getByText("Permanent")).toBeTruthy();
  });
});
