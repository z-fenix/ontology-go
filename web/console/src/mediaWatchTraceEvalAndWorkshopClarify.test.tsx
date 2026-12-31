import { cleanup, fireEvent, render, screen, waitFor } from "@testing-library/react";
import { afterEach, describe, expect, it, vi } from "vitest";
import "./i18n";
import { ToastProvider } from "./design-system";
import { AgentTraceDebuggerPanel } from "./components/AgentTraceDebuggerPanel";
import { MediaSetsView } from "./modules/MediaSetsView";
import { WorkshopAipAgentWidget } from "./views/AdvancedWorkshopWidgets";
import type { SessionConfig } from "./api";
import type { CompiledOntology } from "./types";

const baseSession: SessionConfig = {
  ontology: "mro",
  actor: "alice",
  groups: "sys_admin",
  token: "",
  scenarioId: "",
};

const sampleOnt: CompiledOntology = {
  apiName: "mro",
  displayName: "MRO",
  objectTypes: {},
  linkTypes: {},
  actionTypes: {},
  functionTypes: {},
  agentTypes: {
    triageCopilot: {
      apiName: "triageCopilot",
      displayName: "Triage Copilot",
      permissionMode: "default",
    },
  },
} as unknown as CompiledOntology;

describe("MediaSets s3Watch + PII redaction, Trace-to-Eval, and Workshop aip_agent clarification", () => {
  afterEach(() => {
    cleanup();
    vi.restoreAllMocks();
  });

  it("renders s3Watch & PII redaction badges, saves policy, and triggers S3 sync in MediaSetsView", async () => {
    let synced = false;
    let savedPolicyBody: Record<string, unknown> | null = null;
    vi.stubGlobal(
      "fetch",
      vi.fn(async (input: RequestInfo | URL, init?: RequestInit) => {
        const url = String(input);
        const method = init?.method || "GET";
        if (url.endsWith("/media-sets") && method === "GET") {
          return new Response(
            JSON.stringify({
              mediaSets: [
                {
                  id: "ms_watch_1",
                  orgId: "default",
                  ontology: "mro",
                  apiName: "sops_watch",
                  displayName: "SOPs Auto Watch",
                  embeddingDim: 1024,
                  documentCount: 2,
                  chunkCount: 8,
                  s3Watch: { enabled: true, bucket: "plant-docs", prefix: "incoming/", pollIntervalSeconds: 30 },
                  redactionPolicy: { builtInDetectors: ["CN_ID_CARD", "PHONE"] },
                  s3WatchCursorCount: 2,
                  createdAt: "2026-12-31T10:00:00Z",
                  updatedAt: "2026-12-31T10:00:00Z",
                },
              ],
            }),
            { status: 200, headers: { "Content-Type": "application/json" } },
          );
        }
        if (url.includes("/media-sets/ms_watch_1/s3-watch/sync") && method === "POST") {
          synced = true;
          return new Response(
            JSON.stringify({
              mediaSetId: "ms_watch_1",
              ontology: "mro",
              bucket: "plant-docs",
              prefix: "incoming/",
              scannedObjects: 3,
              ingestedCount: 1,
              skippedCount: 2,
              errorCount: 0,
            }),
            { status: 200, headers: { "Content-Type": "application/json" } },
          );
        }
        if (url.includes("/media-sets/ms_watch_1/s3-watch/cursors")) {
          return new Response(
            JSON.stringify({
              cursors: [
                {
                  id: "c1",
                  orgId: "default",
                  ontology: "mro",
                  mediaSetId: "ms_watch_1",
                  objectKey: "incoming/sop-1.pdf",
                  etag: "etag-1",
                  byteSize: 4096,
                  lastSeenAt: "2026-12-31T10:00:00Z",
                },
              ],
            }),
            { status: 200, headers: { "Content-Type": "application/json" } },
          );
        }
        if (url.endsWith("/media-sets/ms_watch_1") && method === "PUT") {
          savedPolicyBody = JSON.parse(String(init?.body || "{}"));
          return new Response(JSON.stringify({ id: "ms_watch_1", apiName: "sops_watch" }), {
            status: 200,
            headers: { "Content-Type": "application/json" },
          });
        }
        return new Response(JSON.stringify({ documents: [], pipelines: [], drafts: [] }), {
          status: 200,
          headers: { "Content-Type": "application/json" },
        });
      }),
    );

    render(
      <ToastProvider>
        <MediaSetsView ontology={sampleOnt} session={baseSession} />
      </ToastProvider>,
    );

    await screen.findByTestId("media-s3-watch-badge-sops_watch");
    expect(screen.getByTestId("media-pii-policy-badge-sops_watch")).toBeTruthy();

    fireEvent.click(screen.getByTestId("media-s3-watch-sync-btn"));
    await waitFor(() => expect(synced).toBe(true));

    fireEvent.click(screen.getByTestId("media-open-policy-btn"));
    await screen.findByTestId("media-policy-modal");
    fireEvent.change(screen.getByTestId("media-policy-custom-regex"), {
      target: { value: "BADGE=EMP-[0-9]{6}" },
    });
    fireEvent.click(screen.getByTestId("media-policy-save-btn"));
    await waitFor(() => expect(savedPolicyBody).not.toBeNull());
  });

  it("exports a production trace as a sanitized regression EvalCase in AgentTraceDebuggerPanel", async () => {
    let exportCalled = false;
    vi.stubGlobal(
      "fetch",
      vi.fn(async (input: RequestInfo | URL, init?: RequestInit) => {
        const url = String(input);
        const method = init?.method || "GET";
        if (url.includes("/traces/trc_1/export-eval-case") && method === "POST") {
          exportCalled = true;
          return new Response(
            JSON.stringify({
              suite: { id: "ev_1", name: "trace_regression_triageCopilot", ontology: "mro", targetName: "triageCopilot", cases: [] },
              case: { id: "trace_trc_1", description: "exported" },
              redactedPiiCount: 3,
              strippedSpanCount: 1,
              extractedCitedPks: ["WO-9001"],
            }),
            { status: 201, headers: { "Content-Type": "application/json" } },
          );
        }
        if (url.includes("/traces/trc_1")) {
          return new Response(
            JSON.stringify({
              trace: {
                id: "trc_1",
                orgId: "default",
                ontology: "mro",
                kind: "AGENT_TURN",
                agentType: "triageCopilot",
                providerMode: "live",
                model: "gpt-4o",
                actorId: "alice",
                status: "SUCCEEDED",
                totalDurationMs: 420,
                inputTokens: 120,
                outputTokens: 60,
                costCny: 0.02,
                createdAt: "2026-12-31T10:00:00Z",
              },
              spans: [
                {
                  id: "sp_1",
                  orgId: "default",
                  traceId: "trc_1",
                  seq: 1,
                  spanKind: "TOOL_CALL",
                  name: "get_object",
                  durationMs: 90,
                  inputTokens: 0,
                  outputTokens: 0,
                  costCny: 0,
                  status: "SUCCEEDED",
                  createdAt: "2026-12-31T10:00:00Z",
                },
              ],
            }),
            { status: 200, headers: { "Content-Type": "application/json" } },
          );
        }
        if (url.includes("/traces")) {
          return new Response(
            JSON.stringify({
              traces: [
                {
                  id: "trc_1",
                  orgId: "default",
                  ontology: "mro",
                  kind: "AGENT_TURN",
                  agentType: "triageCopilot",
                  providerMode: "live",
                  model: "gpt-4o",
                  actorId: "alice",
                  status: "SUCCEEDED",
                  totalDurationMs: 420,
                  inputTokens: 120,
                  outputTokens: 60,
                  costCny: 0.02,
                  createdAt: "2026-12-31T10:00:00Z",
                },
              ],
            }),
            { status: 200, headers: { "Content-Type": "application/json" } },
          );
        }
        return new Response(JSON.stringify({ promptVersions: [] }), {
          status: 200,
          headers: { "Content-Type": "application/json" },
        });
      }),
    );

    render(
      <ToastProvider>
        <AgentTraceDebuggerPanel ontology={sampleOnt} session={baseSession} />
      </ToastProvider>,
    );

    await screen.findByTestId("trace-export-eval-btn");
    fireEvent.click(screen.getByTestId("trace-export-eval-btn"));
    await screen.findByTestId("trace-export-eval-modal");
    fireEvent.click(screen.getByTestId("trace-export-eval-submit-btn"));
    await screen.findByTestId("trace-export-eval-result");
    expect(exportCalled).toBe(true);
    expect(screen.getByText("WO-9001")).toBeTruthy();
  });

  it("renders AgentClarificationCard inside Workshop embedded WorkshopAipAgentWidget and submits answers", async () => {
    let clarifySubmitted = false;
    vi.stubGlobal(
      "fetch",
      vi.fn(async (input: RequestInfo | URL, init?: RequestInit) => {
        const url = String(input);
        const method = init?.method || "GET";
        if (url.endsWith("/api/v1/agent/sessions") && method === "POST") {
          return new Response(JSON.stringify({ sessionId: "sess-ws-1", status: "IDLE" }), {
            status: 201,
            headers: { "Content-Type": "application/json" },
          });
        }
        if (url.endsWith("/api/v1/agent/sessions/sess-ws-1/messages") && method === "POST") {
          return new Response(JSON.stringify({ status: "WAITING_CLARIFICATION" }), {
            status: 200,
            headers: { "Content-Type": "application/json" },
          });
        }
        if (url.endsWith("/api/v1/agent/sessions/sess-ws-1/clarify") && method === "POST") {
          clarifySubmitted = true;
          return new Response(JSON.stringify({ session: { sessionId: "sess-ws-1", status: "COMPLETED" } }), {
            status: 200,
            headers: { "Content-Type": "application/json" },
          });
        }
        if (url.endsWith("/api/v1/agent/sessions/sess-ws-1")) {
          return new Response(
            JSON.stringify({
              session: {
                sessionId: "sess-ws-1",
                status: clarifySubmitted ? "COMPLETED" : "WAITING_CLARIFICATION",
                pendingClarification: clarifySubmitted
                  ? null
                  : {
                      clarificationId: "clr-ws-1",
                      sessionId: "sess-ws-1",
                      turnId: "t1",
                      callId: "c1",
                      targetActionType: "dispatchOrder",
                      question: "Provide dispatch priority",
                      fields: [
                        { name: "priority", label: "Priority", type: "enum", required: true, enum: ["LOW", "HIGH"] },
                      ],
                      createdAt: "2026-12-31T10:00:00Z",
                    },
              },
              messages: clarifySubmitted
                ? [{ messageId: "m2", seq: 2, role: "assistant", content: [{ type: "text", text: "Dispatched!" }] }]
                : [],
            }),
            { status: 200, headers: { "Content-Type": "application/json" } },
          );
        }
        return new Response(JSON.stringify({}), { status: 200, headers: { "Content-Type": "application/json" } });
      }),
    );

    render(
      <ToastProvider>
        <WorkshopAipAgentWidget
          ontology={sampleOnt}
          session={baseSession}
          widget={{ id: "agent_1", kind: "aip_agent", agentType: "triageCopilot", title: "Triage Agent" }}
          title="Triage Agent"
          variables={{}}
          objectSets={{}}
        />
      </ToastProvider>,
    );

    fireEvent.change(screen.getByTestId("workshop-agent-input-agent_1"), { target: { value: "Dispatch order" } });
    fireEvent.click(screen.getByTestId("workshop-agent-send-agent_1"));

    const clarWrap = await screen.findByTestId("workshop-agent-clarification-agent_1");
    fireEvent.change(screen.getByLabelText("Priority"), { target: { value: "HIGH" } });
    const submitBtn = clarWrap.querySelector('button[type="submit"]') as HTMLButtonElement;
    fireEvent.click(submitBtn);

    await waitFor(() => expect(clarifySubmitted).toBe(true));
  });
});
