import { cleanup, fireEvent, render, screen, waitFor } from "@testing-library/react";
import { afterEach, describe, expect, it, vi } from "vitest";
import "../i18n";
import { ToastProvider } from "../design-system";
import * as api from "../api";
import { PipelineWritebackOpsPanel } from "./PipelineAndAutomateOpsPanel";

vi.mock("../api", async (importOriginal) => {
  const actual = await importOriginal<typeof api>();
  return {
    ...actual,
    listPipelineRuns: vi.fn(),
    listWritebackStatus: vi.fn(),
    listWritebackDLQ: vi.fn(),
    listEventSubscriptions: vi.fn(),
    listEventSubscriptionDLQ: vi.fn(),
    runEventSubscriptions: vi.fn(),
    replayEventSubscriptionDLQ: vi.fn(),
    discardEventSubscriptionDLQ: vi.fn(),
  };
});

afterEach(() => {
  cleanup();
  vi.clearAllMocks();
});

const session: api.SessionConfig = {
  ontology: "supply_chain",
  branch: "main",
  scenarioId: "",
  actor: "alice",
  groups: "sys_admin",
  token: "",
};

describe("PipelineWritebackOpsPanel — Governed Event Subscriptions & DLQ", () => {
  it("renders governed event subscriptions and handles live re-auth DLQ replay", async () => {
    vi.mocked(api.listPipelineRuns).mockResolvedValue({ pipelines: [], runs: [] });
    vi.mocked(api.listWritebackStatus).mockResolvedValue([]);
    vi.mocked(api.listWritebackDLQ).mockResolvedValue([]);
    vi.mocked(api.listEventSubscriptions).mockResolvedValue([
      {
        apiName: "apacCriticalAlertStream",
        displayName: "APAC Critical Alerts",
        enabled: true,
        objectType: "SupplyAlert",
        principalId: "svc-apac-ops",
        events: ["ADDED", "MODIFIED", "REMOVED"],
        targetKind: "webhook",
        targetRef: "apacOpsWebhook",
        partitions: 1,
        lastOutboxId: 100,
        latestOutboxId: 100,
        lag: 0,
        deliveredCount: 15,
        droppedCount: 4,
        pendingDlq: 1,
      },
    ]);
    vi.mocked(api.listEventSubscriptionDLQ).mockResolvedValue([
      {
        id: 77,
        orgId: "default",
        ontology: "supply_chain",
        subscriptionName: "apacCriticalAlertStream",
        partitionId: 0,
        outboxId: 99,
        objectType: "SupplyAlert",
        pk: "AL-77",
        principalId: "svc-apac-ops",
        attempts: 1,
        status: "PENDING",
        lastError: "downstream 503",
        createdAt: "2026-12-28T00:00:00Z",
        updatedAt: "2026-12-28T00:00:00Z",
      },
    ]);
    vi.mocked(api.replayEventSubscriptionDLQ).mockResolvedValue({
      status: "DROPPED_UNAUTHORIZED",
      entry: {
        id: 77,
        orgId: "default",
        ontology: "supply_chain",
        subscriptionName: "apacCriticalAlertStream",
        partitionId: 0,
        outboxId: 99,
        objectType: "SupplyAlert",
        pk: "AL-77",
        principalId: "svc-apac-ops",
        attempts: 2,
        status: "DROPPED_UNAUTHORIZED",
        lastError: "dropped on replay: principal no longer authorized",
        createdAt: "2026-12-28T00:00:00Z",
        updatedAt: "2026-12-28T00:01:00Z",
      },
    });

    render(
      <ToastProvider>
        <PipelineWritebackOpsPanel session={session} />
      </ToastProvider>,
    );

    await waitFor(() => {
      expect(screen.getByTestId("eventsub-row-apacCriticalAlertStream")).toBeTruthy();
      expect(screen.getByTestId("eventsub-dlq-row-77")).toBeTruthy();
    });

    fireEvent.click(screen.getByTestId("eventsub-dlq-replay-77"));
    await waitFor(() => {
      expect(api.replayEventSubscriptionDLQ).toHaveBeenCalledWith(session, 77);
    });
  });
});
