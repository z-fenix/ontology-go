import { cleanup, fireEvent, render, screen, waitFor } from "@testing-library/react";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import i18n from "./i18n";
import { ToastProvider } from "./design-system";
import type { SessionConfig } from "./api";
import { StorageReclaimModal } from "./components/StorageReclaimModal";
import { AutomationBacktestDrawer } from "./components/AutomationBacktestDrawer";
import { BranchProtectionPanel } from "./components/BranchProtectionPanel";
import { BranchHyperAutoModal } from "./components/BranchHyperAutoModal";
import { PipelineBuilderView } from "./modules/PipelineBuilderView";
import type { CompiledOntology } from "./types";

const baseSession: SessionConfig = {
  ontology: "ops",
  token: "test-token",
  actor: "alice",
  groups: "sys_admin",
  scenarioId: "",
};

const minimalOntology: CompiledOntology = {
  apiName: "ops",
  displayName: "Ops",
  version: 7,
  connectors: {
    erp: { kind: "postgres" },
  },
  objectTypes: {
    Order: {
      apiName: "Order",
      displayName: "Order",
      primaryKey: "id",
      propertyOrder: ["id"],
      properties: {
        id: { apiName: "id", type: { base: "string" } },
      },
    },
  },
  linkTypes: {},
  actionTypes: {},
};

function jsonResponse(body: unknown, status = 200): Response {
  return new Response(JSON.stringify(body), {
    status,
    headers: { "Content-Type": "application/json" },
  });
}

describe("Lakehouse CoW MERGE/SCD2, Event Triggers, HyperAuto Heuristics, Storage Reclaim, Function Gate & Backtest", () => {
  beforeEach(async () => {
    await i18n.changeLanguage("en-US");
  });

  afterEach(() => {
    cleanup();
    vi.restoreAllMocks();
  });

  it("previews eligible soft-deleted columns and executes physical reclamation with checkpoint receipt", async () => {
    const fetchSpy = vi.spyOn(globalThis, "fetch").mockImplementation(async (_input, init) => {
      const parsed = JSON.parse(String(init?.body || "{}")) as { dryRun?: boolean; justification?: string };
      if (parsed.dryRun) {
        return jsonResponse({
          ontology: "ops",
          activeVersion: 12,
          dryRun: true,
          retainVersions: 5,
          lockTimeoutMs: 2000,
          candidates: [
            {
              objectType: "Order",
              tableName: "obj.ops_order",
              columnName: "legacy_notes",
              dataType: "text",
              droppedAtVersion: 2,
              status: "ELIGIBLE",
            },
            {
              objectType: "Order",
              tableName: "obj.ops_order",
              columnName: "recent_col",
              dataType: "text",
              droppedAtVersion: 10,
              status: "BLOCKED",
              reason: "within_retention_window",
            },
          ],
          reclaimedCount: 0,
          blockedCount: 1,
        });
      }
      return jsonResponse({
        ontology: "ops",
        activeVersion: 12,
        dryRun: false,
        retainVersions: 5,
        lockTimeoutMs: 2000,
        checkpointId: "chk-reclaim-001",
        candidates: [
          {
            objectType: "Order",
            tableName: "obj.ops_order",
            columnName: "legacy_notes",
            dataType: "text",
            droppedAtVersion: 2,
            status: "RECLAIMED",
          },
        ],
        reclaimedCount: 1,
        blockedCount: 0,
      });
    });

    render(
      <ToastProvider>
        <StorageReclaimModal open onClose={() => {}} session={baseSession} defaultObjectType="Order" />
      </ToastProvider>,
    );

    await waitFor(() => {
      expect(screen.getByTestId("storage-reclaim-row-legacy_notes")).toBeTruthy();
      expect(screen.getByTestId("storage-reclaim-row-recent_col")).toBeTruthy();
    });

    fireEvent.change(screen.getByTestId("storage-reclaim-justification-input"), {
      target: { value: "Verified rollback retention window expired" },
    });
    fireEvent.click(screen.getByTestId("storage-reclaim-execute-btn"));

    await waitFor(() => {
      expect(screen.getByTestId("storage-reclaim-checkpoint-badge").textContent).toContain("chk-reclaim-001");
    });
    expect(fetchSpy).toHaveBeenCalledTimes(2);
  });

  it("renders zero-side-effect AutomationBacktestDrawer KPIs, histogram, and caller-trimmed hits", async () => {
    vi.spyOn(globalThis, "fetch").mockResolvedValue(
      jsonResponse({
        ontology: "ops",
        automationName: "escalateCritical",
        triggerKind: "EVENT",
        windowDays: 7,
        windowStart: "2026-07-01T00:00:00Z",
        windowEnd: "2026-07-08T00:00:00Z",
        scannedEvents: 42,
        truncated: false,
        matchedCount: 5,
        wouldTriggerCount: 2,
        suppressedByMuteCount: 1,
        coalescedByDigestCount: 1,
        suppressedByCausalDepthCount: 1,
        hiddenHitsCount: 1,
        hourlyHistogram: [
          {
            hour: "2026-07-01T10:00:00Z",
            matched: 5,
            wouldTrigger: 2,
            suppressedMute: 1,
            coalescedDigest: 1,
            suppressedDepth: 1,
          },
        ],
        sampleHits: [
          {
            outboxId: 101,
            occurredAt: "2026-07-01T10:05:00Z",
            objectType: "Ticket",
            pk: "T-101",
            op: "MODIFY",
            outcome: "WOULD_TRIGGER",
            renderedParams: { ticketId: "T-101" },
          },
        ],
        summary: "Scanned 42 historical event(s)",
      }),
    );

    render(
      <ToastProvider>
        <AutomationBacktestDrawer open onClose={() => {}} session={baseSession} automationName="escalateCritical" />
      </ToastProvider>,
    );

    await waitFor(() => {
      expect(screen.getByTestId("automation-backtest-kpis").textContent).toContain("42");
      expect(screen.getByTestId("automation-backtest-histogram")).toBeTruthy();
      expect(screen.getByTestId("automation-backtest-samples").textContent).toContain("Ticket:T-101");
      expect(screen.getByText(/1 additional matching hit/i)).toBeTruthy();
    });
  });

  it("supports trigger kind badges, metric/geofence chips, and nextPageToken pagination in AutomationBacktestDrawer", async () => {
    const reqBodies: Array<Record<string, unknown>> = [];
    vi.spyOn(globalThis, "fetch").mockImplementation(async (_input, init) => {
      const body = JSON.parse(String(init?.body || "{}")) as Record<string, unknown>;
      reqBodies.push(body);
      if (body.pageToken === "tok-page-2") {
        return jsonResponse({
          ontology: "ops",
          automationName: "depotAlert",
          triggerKind: "GEOFENCE",
          triggerMode: "BOTH",
          windowDays: 7,
          windowStart: "2026-07-01T00:00:00Z",
          windowEnd: "2026-07-08T00:00:00Z",
          scannedEvents: 10,
          truncated: false,
          matchedCount: 1,
          wouldTriggerCount: 1,
          suppressedByMuteCount: 0,
          coalescedByDigestCount: 0,
          suppressedByCausalDepthCount: 0,
          hiddenHitsCount: 0,
          hourlyHistogram: [],
          sampleHits: [
            {
              occurredAt: "2026-07-02T11:00:00Z",
              objectType: "Truck",
              pk: "TR-2",
              op: "MODIFY",
              outcome: "WOULD_TRIGGER",
              zoneKey: "ZONE-A",
              transition: "EXIT",
            },
          ],
          summary: "Page 2",
        });
      }
      return jsonResponse({
        ontology: "ops",
        automationName: "depotAlert",
        triggerKind: "GEOFENCE",
        triggerMode: "BOTH",
        windowDays: 7,
        windowStart: "2026-07-01T00:00:00Z",
        windowEnd: "2026-07-08T00:00:00Z",
        scannedEvents: 100000,
        truncated: true,
        nextPageToken: "tok-page-2",
        matchedCount: 2,
        wouldTriggerCount: 2,
        suppressedByMuteCount: 0,
        coalescedByDigestCount: 0,
        suppressedByCausalDepthCount: 0,
        hiddenHitsCount: 0,
        hourlyHistogram: [],
        sampleHits: [
          {
            occurredAt: "2026-07-01T10:05:00Z",
            objectType: "Truck",
            pk: "TR-1",
            op: "MODIFY",
            outcome: "WOULD_TRIGGER",
            metricValue: 95.5,
            zoneKey: "ZONE-A",
            transition: "ENTER",
          },
        ],
        summary: "Page 1",
      });
    });

    render(
      <ToastProvider>
        <AutomationBacktestDrawer open onClose={() => {}} session={baseSession} automationName="depotAlert" />
      </ToastProvider>,
    );

    await waitFor(() => {
      expect(screen.getByTestId("automation-backtest-trigger-badge").textContent).toContain("GEOFENCE");
      expect(screen.getByTestId("automation-backtest-samples").textContent).toContain("ENTER");
      expect(screen.getByTestId("automation-backtest-samples").textContent).toContain("ZONE-A");
      expect(screen.getByTestId("automation-backtest-samples").textContent).toContain("95.5");
    });

    fireEvent.click(screen.getByTestId("automation-backtest-next-page-btn"));
    await waitFor(() => {
      expect(screen.getByTestId("automation-backtest-page-indicator").textContent).toContain("2");
      expect(screen.getByTestId("automation-backtest-samples").textContent).toContain("Truck:TR-2");
    });
    expect(reqBodies[1]?.pageToken).toBe("tok-page-2");
  });

  it("loads and persists functionTestGateMode (OFF/WARN/BLOCK) in BranchProtectionPanel", async () => {
    let savedPayload: Record<string, unknown> | null = null;
    vi.spyOn(globalThis, "fetch").mockImplementation(async (_input, init) => {
      if (init?.method === "PUT") {
        savedPayload = JSON.parse(String(init.body || "{}")) as Record<string, unknown>;
        return jsonResponse({
          ontology: "ops",
          mode: "PROTECTED",
          minApprovals: 1,
          minApprovalsForBreaking: 2,
          requireBreakingAck: true,
          disallowSelfApproval: true,
          dismissStaleApprovals: true,
          evalGateMode: "replay",
          functionTestGateMode: savedPayload.functionTestGateMode,
          contributorGroups: [],
          reviewerGroups: [],
          mergerGroups: [],
          bypassGroups: [],
        });
      }
      return jsonResponse({
        ontology: "ops",
        mode: "PROTECTED",
        minApprovals: 1,
        minApprovalsForBreaking: 2,
        requireBreakingAck: true,
        disallowSelfApproval: true,
        dismissStaleApprovals: true,
        evalGateMode: "replay",
        functionTestGateMode: "WARN",
        contributorGroups: [],
        reviewerGroups: [],
        mergerGroups: [],
        bypassGroups: [],
      });
    });

    render(
      <ToastProvider>
        <BranchProtectionPanel session={baseSession} />
      </ToastProvider>,
    );

    const gateSection = await screen.findByTestId("protection-function-test-gate-mode");
    const blockBtn = Array.from(gateSection.querySelectorAll("button")).find((b) =>
      b.textContent?.includes("BLOCK"),
    );
    expect(blockBtn).toBeTruthy();
    fireEvent.click(blockBtn!);

    const saveBtn = screen.getByRole("button", { name: /save protection policy/i });
    fireEvent.click(saveBtn);

    await waitFor(() => {
      expect(savedPayload?.functionTestGateMode).toBe("BLOCK");
    });
  });

  it("sends inferHeuristicLinks in BranchHyperAutoModal and renders HEURISTIC_NAMING badge", async () => {
    let seenDiscoverBody: Record<string, unknown> | null = null;
    vi.spyOn(globalThis, "fetch").mockImplementation(async (_input, init) => {
      seenDiscoverBody = JSON.parse(String(init?.body || "{}")) as Record<string, unknown>;
      return jsonResponse({
        connector: "erp",
        connectorKind: "postgres",
        truncated: false,
        maxTables: 200,
        tables: [
          {
            table: "public.orders",
            name: "orders",
            status: "READY",
            suggestedObjectType: "Orders",
            suggestedPrimaryKeyColumn: "id",
            columns: [{ name: "id", sourceType: "text", ontologyType: "string", nullable: false, validKeyCandidate: true, suggestedProperty: "id" }],
          },
        ],
        suggestedLinks: [
          {
            apiName: "OrdersToCustomers",
            fromObjectType: "Orders",
            fromApiName: "customer",
            toObjectType: "Customers",
            toApiName: "orders",
            foreignKeyColumn: "customer_id",
            foreignKeyProperty: "customerId",
            referencedTable: "public.customers",
            referencedColumn: "id",
            inferenceSource: "HEURISTIC_NAMING",
            confidence: 0.75,
          },
        ],
      });
    });

    render(
      <ToastProvider>
        <BranchHyperAutoModal
          open
          onClose={() => {}}
          session={baseSession}
          ontology={minimalOntology}
          branch="feat/discovery"
          branchFiles={[]}
          onBootstrapped={() => {}}
        />
      </ToastProvider>,
    );

    fireEvent.click(screen.getByTestId("hyperauto-infer-heuristic-checkbox"));
    fireEvent.click(screen.getByTestId("hyperauto-discover-btn"));

    await waitFor(() => {
      expect(seenDiscoverBody?.inferHeuristicLinks).toBe(true);
      const badge = screen.getByTestId("hyperauto-suggested-link-OrdersToCustomers");
      expect(badge.textContent).toContain("Heuristic");
      expect(badge.textContent).toContain("75%");
    });
  });

  it("supports event-driven upstream triggers and Iceberg MERGE/SCD_TYPE_2 config in PipelineBuilderView", async () => {
    vi.spyOn(globalThis, "fetch").mockImplementation(async (input) => {
      const url = String(input);
      if (url.includes("/pipelines/runs")) return jsonResponse({ runs: [] });
      if (url.includes("/pipelines")) {
        return jsonResponse({
          pipelines: [
            {
              id: "p-1",
              ontology: "ops",
              apiName: "orders_lakehouse",
              displayName: "Orders Lakehouse",
              status: "ACTIVE",
              nodes: [
                {
                  id: "src_1",
                  kind: "SOURCE",
                  label: "Orders Source",
                  position: { x: 40, y: 60 },
                  config: { sourceKind: "OBJECT_TYPE", objectType: "Order" },
                },
                {
                  id: "out_1",
                  kind: "OUTPUT",
                  label: "Iceberg Output",
                  position: { x: 320, y: 60 },
                  config: {
                    targetKind: "ICEBERG_DATASET",
                    datasetName: "orders_silver",
                    datasetBranch: "main",
                    datasetWriteMode: "APPEND",
                  },
                },
              ],
              edges: [{ id: "e-1", source: "src_1", target: "out_1" }],
            },
          ],
        });
      }
      if (url.includes("/datasets")) return jsonResponse({ datasets: [] });
      return jsonResponse({ items: [] });
    });

    render(
      <ToastProvider>
        <PipelineBuilderView session={baseSession} ontology={minimalOntology} />
      </ToastProvider>,
    );

    const addTriggerBtn = await screen.findByTestId("pipeline-add-upstream-trigger-btn");
    fireEvent.click(addTriggerBtn);
    await waitFor(() => {
      expect(screen.getByTestId("pipeline-upstream-trigger-row-0")).toBeTruthy();
    });

    // Click the Iceberg OUTPUT node on the canvas to open its inspector and switch to MERGE / SCD_TYPE_2
    const outNode = await screen.findByText("Iceberg Output");
    fireEvent.click(outNode);

    const modeSelect = await screen.findByTestId("pipeline-iceberg-write-mode");
    fireEvent.change(modeSelect, { target: { value: "MERGE" } });
    expect(screen.getByTestId("pipeline-iceberg-merge-keys")).toBeTruthy();
    expect(screen.getByTestId("pipeline-iceberg-delete-when")).toBeTruthy();

    fireEvent.change(modeSelect, { target: { value: "SCD_TYPE_2" } });
    expect(screen.getByTestId("pipeline-iceberg-business-keys")).toBeTruthy();
    expect(screen.getByTestId("pipeline-iceberg-order-by")).toBeTruthy();
  });
});
