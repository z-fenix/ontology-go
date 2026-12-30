import { cleanup, fireEvent, render, screen, waitFor } from "@testing-library/react";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { GovernedActionForm } from "./components/GovernedActionForm";
import { AutomateOpsPanel, PipelineWritebackOpsPanel } from "./components/PipelineAndAutomateOpsPanel";
import { ProtocolPlaygroundPanel } from "./components/ProtocolPlaygroundPanel";
import { ToastProvider } from "./design-system";
import i18n, { setAppLocale } from "./i18n";
import type { SessionConfig } from "./api";
import type { ActionType, CompiledOntology } from "./types";

const SESSION: SessionConfig = {
  ontology: "kinetic_ops",
  actor: "alice",
  groups: "engineers",
  token: "",
  scenarioId: "",
  branch: "main",
};

const TEST_ACTION: ActionType = {
  apiName: "bulkEscalateOrder",
  displayName: "Bulk Escalate Orders",
  parameters: {
    targets: {
      apiName: "targets",
      displayName: "Target Orders",
      type: { kind: "objectSet", objectType: "WorkOrder" },
      required: true,
    },
    priority: {
      apiName: "priority",
      displayName: "Priority",
      type: { kind: "primitive", base: "integer" },
      required: true,
      default: 1,
    },
  },
  paramOrder: ["targets", "priority"],
  sideEffects: [{ webhook: "erp_precommit", mode: "PRE_COMMIT" }],
};

const TEST_ONTOLOGY: CompiledOntology = {
  apiName: "kinetic_ops",
  displayName: "Kinetic Ops",
  version: 2,
  checksum: "sha256:kinetic",
  objectTypes: {
    WorkOrder: {
      apiName: "WorkOrder",
      displayName: "Work Order",
      primaryKey: "id",
      titleProperty: "id",
      properties: {
        id: { apiName: "id", type: { base: "string" }, required: true },
        status: { apiName: "status", type: { base: "string" }, required: true },
      },
      propertyOrder: ["id", "status"],
    },
  },
  linkTypes: {},
  actionTypes: {
    bulkEscalateOrder: TEST_ACTION,
  },
};

function jsonResp(body: unknown, status = 200): Response {
  return new Response(JSON.stringify(body), {
    status,
    headers: { "Content-Type": "application/json" },
  });
}

function sseResp(chunks: string[]): Response {
  const encoder = new TextEncoder();
  const stream = new ReadableStream<Uint8Array>({
    start(controller) {
      for (const ch of chunks) {
        controller.enqueue(encoder.encode(ch));
      }
      controller.close();
    },
  });
  return new Response(stream, {
    status: 200,
    headers: { "Content-Type": "text/event-stream; charset=utf-8" },
  });
}

describe("Kinetic Actions, Async Bulk Jobs, Writeback Reconcile & GraphQL SSE Subscriptions", () => {
  beforeEach(async () => {
    setAppLocale("en-US");
  });

  afterEach(() => {
    cleanup();
    vi.restoreAllMocks();
  });

  it("streams GraphQL Subscription watchObjectSet over W3C SSE and displays introspection subscriptionType", async () => {
    vi.spyOn(globalThis, "fetch").mockImplementation(async (input, init) => {
      const url = typeof input === "string" ? input : input instanceof Request ? input.url : String(input);
      if (url.includes("/graphql")) {
        const body = JSON.parse(String(init?.body ?? "{}")) as { query?: string };
        if (body.query?.includes("__schema")) {
          return jsonResp({
            data: {
              __schema: {
                queryType: { fields: [{ name: "ontology" }] },
                mutationType: { fields: [{ name: "bulkEscalateOrder" }] },
                subscriptionType: { fields: [{ name: "watchObjectSet" }] },
              },
            },
          });
        }
        return sseResp([
          ": ready\n\n",
          `event: next\ndata: ${JSON.stringify({
            data: {
              watchObjectSet: {
                seq: 42,
                op: "CREATED",
                type: "WorkOrder",
                pk: "WO-SSE-1",
                object: { type: "WorkOrder", pk: "WO-SSE-1", properties: { status: "OPEN" } },
              },
            },
          })}\n\n`,
          "event: complete\ndata: \n\n",
        ]);
      }
      return jsonResp({});
    });

    render(
      <ToastProvider>
        <ProtocolPlaygroundPanel session={SESSION} ontology={TEST_ONTOLOGY} />
      </ToastProvider>,
    );

    fireEvent.click(screen.getByText(i18n.t("playground.tabGraphql")));
    await waitFor(() => {
      expect(screen.getByTestId("playground-graphql-schema-subscriptions").textContent).toContain("watchObjectSet");
    });

    fireEvent.click(screen.getByTestId("gql-preset-watch-sub"));
    fireEvent.click(screen.getByTestId("playground-graphql-sub-start"));

    await waitFor(() => {
      const evText = screen.getByTestId("playground-graphql-sub-events").textContent || "";
      expect(evText).toContain("WO-SSE-1");
      expect(evText).toContain("CREATED");
    });
  });

  it("reconciles external REST writeback drift and renders Writeback Drift Reports", async () => {
    const reports: unknown[] = [];
    vi.spyOn(globalThis, "fetch").mockImplementation(async (input, init) => {
      const url = typeof input === "string" ? input : input instanceof Request ? input.url : String(input);
      const method = init?.method || "GET";
      if (url.includes("/pipelines/runs")) return jsonResp({ pipelines: [], runs: [] });
      if (url.includes("/writeback/status")) {
        return jsonResp({
          sinks: [
            {
              sink: {
                apiName: "erp_rest",
                objectType: "WorkOrder",
                enabled: true,
                connector: "erp_api",
                endpoint: "/v1/wo",
                reconcile: { endpoint: "/v1/wo/{{pk}}", mode: "PER_PK" },
              },
              lastOutboxId: 10,
              deliveredCount: 5,
              failedCount: 0,
              pendingDlq: 0,
            },
          ],
        });
      }
      if (url.includes("/writeback/dlq")) return jsonResp({ entries: [] });
      if (url.includes("/writeback/sinks/erp_rest/reconcile") && method === "POST") {
        const rep = {
          id: "dr-101",
          ontology: "kinetic_ops",
          sinkName: "erp_rest",
          objectType: "WorkOrder",
          status: "DRIFT_DETECTED",
          checkedCount: 2,
          matchedCount: 1,
          driftedCount: 1,
          missingExternalCount: 0,
          drifts: [{ pk: "WO-1", kind: "FIELD_MISMATCH", diffs: [{ column: "status", ontologyValue: "OPEN", externalValue: "CLOSED" }] }],
          createdAt: "2026-12-29T00:00:00Z",
        };
        reports.push(rep);
        return jsonResp(rep);
      }
      if (url.includes("/writeback/drift-reports")) return jsonResp({ reports });
      if (url.includes("/event-subscriptions")) return jsonResp({ subscriptions: [], entries: [] });
      return jsonResp({});
    });

    render(
      <ToastProvider>
        <PipelineWritebackOpsPanel session={SESSION} />
      </ToastProvider>,
    );

    const reconcileBtn = await screen.findByTestId("writeback-reconcile-erp_rest");
    fireEvent.click(reconcileBtn);

    await waitFor(() => {
      const rowText = screen.getByTestId("writeback-drift-row-dr-101").textContent || "";
      expect(rowText).toContain("WO-1");
      expect(rowText).toContain("CLOSED");
    });
  });

  it("submits async bulk action jobs, views errors.csv, and cancels running jobs", async () => {
    const jobs = [
      {
        id: "ajob_1",
        ontology: "kinetic_ops",
        actionType: "bulkEscalateOrder",
        actorId: "alice",
        mode: "CHUNKED",
        chunkSize: 100,
        status: "RUNNING",
        totalItems: 3,
        processedItems: 2,
        succeededItems: 1,
        failedItems: 1,
        createdAt: "2026-12-29T00:00:00Z",
      },
    ];
    vi.spyOn(globalThis, "fetch").mockImplementation(async (input, init) => {
      const url = typeof input === "string" ? input : input instanceof Request ? input.url : String(input);
      const method = init?.method || "GET";
      if (url.includes("/automations/runs")) return jsonResp({ automations: [], runs: [] });
      if (url.includes("/automations/dlq")) return jsonResp({ entries: [] });
      if (url.includes("/scheduledActions")) return jsonResp({ scheduledActions: [] });
      if (url.includes("/actions/bulkEscalateOrder/jobs") && method === "POST") {
        const created = {
          id: "ajob_2",
          ontology: "kinetic_ops",
          actionType: "bulkEscalateOrder",
          actorId: "alice",
          mode: "CHUNKED",
          chunkSize: 100,
          status: "QUEUED",
          totalItems: 1,
          processedItems: 0,
          succeededItems: 0,
          failedItems: 0,
          createdAt: "2026-12-29T00:01:00Z",
        };
        jobs.unshift(created);
        return jsonResp(created, 202);
      }
      if (url.includes("/actionJobs/ajob_1/errors.csv")) {
        return new Response("item_index,error_code,message\n1,SUBMISSION_CRITERIA_FAILED,closed\n", {
          status: 200,
          headers: { "Content-Type": "text/csv" },
        });
      }
      if (url.includes("/actionJobs/ajob_1/cancel") && method === "POST") {
        jobs[jobs.length - 1].status = "CANCELLED";
        return jsonResp(jobs[jobs.length - 1]);
      }
      if (url.includes("/actionJobs")) return jsonResp({ jobs });
      return jsonResp({});
    });

    render(
      <ToastProvider>
        <AutomateOpsPanel session={SESSION} actionTypes={["bulkEscalateOrder"]} />
      </ToastProvider>,
    );

    await screen.findByTestId("action-job-row-ajob_1");
    fireEvent.click(screen.getByTestId("action-job-csv-ajob_1"));
    await waitFor(() => {
      expect(screen.getByTestId("action-job-csv-viewer").textContent).toContain("SUBMISSION_CRITERIA_FAILED");
    });

    fireEvent.click(screen.getByTestId("action-job-submit-btn"));
    await waitFor(() => {
      expect(screen.getByTestId("action-job-row-ajob_2")).toBeTruthy();
    });

    fireEvent.click(screen.getByTestId("action-job-cancel-ajob_1"));
    await waitFor(() => {
      expect(screen.getByTestId("action-job-status-ajob_1").textContent).toContain("CANCELLED");
    });
  });

  it("renders GovernedActionForm with objectSet editor, PRE_COMMIT badge, and returnEdits inline preview in zh-CN and en-US", async () => {
    let capturedBody: Record<string, unknown> = {};
    vi.spyOn(globalThis, "fetch").mockImplementation(async (input, init) => {
      const url = typeof input === "string" ? input : input instanceof Request ? input.url : String(input);
      if (url.includes("/actions/bulkEscalateOrder/apply")) {
        capturedBody = JSON.parse(String(init?.body ?? "{}")) as Record<string, unknown>;
        return jsonResp({
          actionRid: "ri.run.kinetic.1",
          status: "SCENARIO_RECORDED",
          ontologyVersion: 2,
          simulatedWebhook: true,
          hiddenEditCount: 1,
          modifiedObjects: [
            {
              type: "WorkOrder",
              pk: "WO-1",
              version: 3,
              properties: { id: "WO-1", status: "ESCALATED" },
              __redacted: ["unitCost"],
            },
          ],
          edits: { created: [], modified: [{ type: "WorkOrder", pk: "WO-1" }], deleted: [], links: [] },
        });
      }
      return jsonResp({});
    });

    setAppLocale("zh-CN");
    render(
      <GovernedActionForm
        ontology={TEST_ONTOLOGY}
        session={{ ...SESSION, scenarioId: "sc-1" }}
        action={TEST_ACTION}
      />,
    );

    expect(screen.getByTestId("action-precommit-badge-bulkEscalateOrder").textContent).toContain("PRE_COMMIT");
    expect((screen.getByTestId("action-param-bulkEscalateOrder-targets") as HTMLTextAreaElement).value).toBe(
      JSON.stringify({ base: { objectType: "WorkOrder" } }, null, 2),
    );

    fireEvent.click(screen.getByTestId("action-return-edits-toggle-bulkEscalateOrder"));
    fireEvent.click(screen.getByTestId("action-apply-bulkEscalateOrder"));

    await waitFor(() => {
      expect(capturedBody.returnEdits).toBe(true);
      expect((capturedBody.parameters as { targets?: { base?: { objectType?: string } } })?.targets?.base?.objectType).toBe("WorkOrder");
      expect(screen.getByTestId("action-simulated-webhook-bulkEscalateOrder")).toBeTruthy();
      const editsText = screen.getByTestId("action-returned-edits-bulkEscalateOrder").textContent || "";
      expect(editsText).toContain("WorkOrder/WO-1");
      expect(editsText).toContain("unitCost");
    });
  });
});
