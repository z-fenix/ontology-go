import { cleanup, fireEvent, render, screen, waitFor } from "@testing-library/react";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { setAppLocale } from "./i18n";
import { ToastProvider } from "./design-system";
import { PlatformMonitorView } from "./modules/PlatformMonitorView";
import type { SessionConfig } from "./api";
import type { CompiledOntology, OpsStatus, QuarantineTriageItem } from "./types";

const mockGetOpsStatus = vi.fn();
const mockProbeServiceHealth = vi.fn();
const mockListActionRuns = vi.fn();
const mockListFunctionRuntimes = vi.fn();
const mockListOntologyQuarantine = vi.fn();
const mockReplayOntologyQuarantine = vi.fn();
const mockReplayOntologyQuarantineBatch = vi.fn();
const mockDiscardOntologyQuarantine = vi.fn();

vi.mock("./api", async () => {
  const actual = await vi.importActual<typeof import("./api")>("./api");
  return {
    ...actual,
    getOpsStatus: (...args: unknown[]) => mockGetOpsStatus(...args),
    probeServiceHealth: (...args: unknown[]) => mockProbeServiceHealth(...args),
    listActionRuns: (...args: unknown[]) => mockListActionRuns(...args),
    listFunctionRuntimes: (...args: unknown[]) => mockListFunctionRuntimes(...args),
    listOntologyQuarantine: (...args: unknown[]) => mockListOntologyQuarantine(...args),
    replayOntologyQuarantine: (...args: unknown[]) => mockReplayOntologyQuarantine(...args),
    replayOntologyQuarantineBatch: (...args: unknown[]) => mockReplayOntologyQuarantineBatch(...args),
    discardOntologyQuarantine: (...args: unknown[]) => mockDiscardOntologyQuarantine(...args),
  };
});

const SESSION: SessionConfig = {
  ontology: "mro",
  actor: "steward",
  groups: "platform_admin",
  token: "",
  scenarioId: "",
};

const ONTOLOGY: CompiledOntology = {
  apiName: "mro",
  displayName: "Aviation MRO",
  version: 12,
  objectTypes: {},
  linkTypes: {},
  actionTypes: {},
};

const SAMPLE_OPS_WITH_MYSQL_GTID: OpsStatus = {
  ontology: "mro",
  generatedAt: "2026-12-31T12:00:15Z",
  outbox: { headId: 400, totalEvents: 400 },
  indexer: {
    sources: [
      {
        source: "object:PartsInventory",
        cursorPk: "PART-77",
        lastRunAt: "2026-12-31T12:00:10Z",
        failed: false,
        cdcSlot: "mysql_gtid",
        cdcLsn: "3e11fa47-71ca-11e1-9e33-c80aa9429562:1-42",
      },
      {
        source: "object:WorkOrder",
        cursorPk: "WO-10",
        lastRunAt: "2026-12-31T12:00:12Z",
        failed: false,
        cdcSlot: "onto_slot_mro_wo",
        cdcLsn: "0/2B3C4D",
      },
    ],
    search: [],
    kafkaOffsets: [],
  },
  fga: { cursors: [], derivedTuples: {}, totalTuples: 0 },
  automate: { partitions: [], statusCounts: {}, deadLetterCounts: {}, recentRuns: [] },
  writebacks: { actionStatusCounts: {}, sideEffectCounts: {}, recentAttention: [] },
  scenarios: {},
};

const SAMPLE_QUARANTINE_ITEMS: QuarantineTriageItem[] = [
  {
    id: "sq_101",
    source: "indexer",
    ontology: "mro",
    objectType: "WorkOrder",
    rowPk: "WO-999",
    fromState: "OPEN",
    toState: "CLOSED",
    rowPayload: { orderId: "WO-999", status: "CLOSED", costSecret: "[REDACTED]" },
    redactedFields: ["costSecret"],
    failureReason: "invalid sync state transition on WorkOrder.status: OPEN -> CLOSED",
    status: "QUARANTINED",
    createdAt: "2026-12-31T11:55:00Z",
  },
  {
    id: "pq_202",
    source: "pipeline",
    ontology: "mro",
    objectType: "Aircraft",
    pipelineId: "pipe_1",
    pipelineName: "fleet_clean",
    rowPk: "B-8812",
    rowPayload: { tailNumber: "B-8812", flightHours: -5 },
    failureReason: "numericBounds:flightHours value -5 < min 0",
    status: "QUARANTINED",
    createdAt: "2026-12-31T11:50:00Z",
  },
];

describe("Quarantine Triage Workbench & MySQL Binlog GTID Sync Observability", () => {
  beforeEach(() => {
    vi.clearAllMocks();
    mockGetOpsStatus.mockResolvedValue(SAMPLE_OPS_WITH_MYSQL_GTID);
    mockProbeServiceHealth.mockResolvedValue({ "OMS (:8080)": { ok: true, latencyMs: 8 } });
    mockListActionRuns.mockResolvedValue([]);
    mockListFunctionRuntimes.mockResolvedValue([]);
    mockListOntologyQuarantine.mockResolvedValue({
      ontology: "mro",
      items: SAMPLE_QUARANTINE_ITEMS,
      total: SAMPLE_QUARANTINE_ITEMS.length,
      hiddenByAuth: 1,
    });
    mockReplayOntologyQuarantine.mockResolvedValue({
      item: { ...SAMPLE_QUARANTINE_ITEMS[0], status: "REPLAYED", replayedVersion: 3 },
    });
    mockReplayOntologyQuarantineBatch.mockResolvedValue({
      ontology: "mro",
      replayed: 2,
      rejected: 0,
      results: [],
    });
    mockDiscardOntologyQuarantine.mockResolvedValue({
      item: { ...SAMPLE_QUARANTINE_ITEMS[1], status: "DISCARDED" },
    });
  });

  afterEach(() => {
    cleanup();
  });

  it("renders MySQL Binlog GTID badge, GTID cursor, lag indicator and supports bilingual Quarantine Triage replay + >=8-char discard", async () => {
    await setAppLocale("en-US");
    render(
      <ToastProvider>
        <PlatformMonitorView ontology={ONTOLOGY} session={SESSION} />
      </ToastProvider>,
    );

    expect((await screen.findByTestId("sync-mysql-gtid")).textContent).toContain("MySQL Binlog GTID");
    expect(screen.getByTestId("sync-mysql-gtid-cursor").textContent).toContain("3e11fa47-71ca-11e1-9e33-c80aa9429562:1-42");
    expect(screen.getByTestId("sync-mysql-gtid-lag").textContent).toContain("Lag 5s");

    fireEvent.click(screen.getByTestId("open-quarantine-triage-btn"));
    expect(await screen.findByTestId("quarantine-triage-table")).toBeTruthy();
    expect(screen.getByTestId("quarantine-redacted-badge-sq_101").textContent).toContain("1 Redacted");
    expect(screen.getByTestId("quarantine-hidden-count").textContent).toContain("1 row(s) hidden");

    // Open Patch & Replay editor: untouched "[REDACTED]" must be stripped before calling replay API.
    fireEvent.click(screen.getByTestId("quarantine-edit-btn-sq_101"));
    expect(screen.getByTestId("quarantine-redacted-lock-notice").textContent).toContain("costSecret");
    fireEvent.change(screen.getByTestId("quarantine-patch-textarea"), {
      target: {
        value: JSON.stringify({ orderId: "WO-999", status: "IN_PROGRESS", costSecret: "[REDACTED]" }),
      },
    });
    fireEvent.change(screen.getByTestId("quarantine-replay-reason-input"), {
      target: { value: "Fixed state transition to IN_PROGRESS" },
    });
    fireEvent.click(screen.getByTestId("quarantine-submit-replay-btn"));

    await waitFor(() => {
      expect(mockReplayOntologyQuarantine).toHaveBeenCalledWith(SESSION, "sq_101", {
        source: "indexer",
        patch: { orderId: "WO-999", status: "IN_PROGRESS" },
        reason: "Fixed state transition to IN_PROGRESS",
      });
    });

    // Discard guard: <8 chars blocked client-side, >=8 chars calls API.
    fireEvent.click(screen.getByTestId("quarantine-discard-open-btn-pq_202"));
    fireEvent.change(screen.getByTestId("quarantine-discard-reason-input"), {
      target: { value: "short" },
    });
    fireEvent.click(screen.getByTestId("quarantine-confirm-discard-btn"));
    expect((await screen.findByTestId("quarantine-error-message")).textContent).toContain("at least 8 characters");
    expect(mockDiscardOntologyQuarantine).not.toHaveBeenCalled();

    fireEvent.change(screen.getByTestId("quarantine-discard-reason-input"), {
      target: { value: "Confirmed duplicate test aircraft record" },
    });
    fireEvent.click(screen.getByTestId("quarantine-confirm-discard-btn"));
    await waitFor(() => {
      expect(mockDiscardOntologyQuarantine).toHaveBeenCalledWith(SESSION, "pq_202", {
        source: "pipeline",
        reason: "Confirmed duplicate test aircraft record",
      });
    });

    // Batch replay
    fireEvent.click(screen.getByTestId("quarantine-select-sq_101"));
    fireEvent.click(screen.getByTestId("quarantine-select-pq_202"));
    fireEvent.click(screen.getByTestId("quarantine-batch-replay-btn"));
    await waitFor(() => {
      expect(mockReplayOntologyQuarantineBatch).toHaveBeenCalledTimes(1);
    });
  });

  it("renders zh-CN labels cleanly in Quarantine Triage drawer", async () => {
    await setAppLocale("zh-CN");
    render(
      <ToastProvider>
        <PlatformMonitorView ontology={ONTOLOGY} session={SESSION} />
      </ToastProvider>,
    );
    expect((await screen.findByTestId("open-quarantine-triage-btn")).textContent).toContain("脏数据修复台");
    fireEvent.click(screen.getByTestId("open-quarantine-triage-btn"));
    expect(await screen.findByText("脏数据隔离专员修复台")).toBeTruthy();
    expect(screen.getByTestId("quarantine-redacted-badge-sq_101").textContent).toContain("1 字段脱敏");
  });
});
