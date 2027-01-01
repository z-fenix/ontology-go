import { fireEvent, render, screen, waitFor } from "@testing-library/react";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import i18n from "./i18n";
import { ToastProvider } from "./design-system";
import { AIEngineeringPanel } from "./components/AIEngineeringPanel";
import { AgentMemoryPromptEvalPanel } from "./components/AgentMemoryPromptEvalPanel";
import { MediaSetsView } from "./modules/MediaSetsView";
import type { CompiledOntology } from "./types";

const mockSession = {
  ontology: "mro",
  actor: "alice",
  groups: "sys_admin",
  token: "test-jwt",
  scenarioId: "",
};

const mockOntology: CompiledOntology = {
  apiName: "mro",
  displayName: "MRO",
  version: 2,
  objectTypes: {
    WorkOrder: {
      apiName: "WorkOrder",
      displayName: "WorkOrder",
      primaryKey: "id",
      titleProperty: "summary",
      properties: {
        id: { apiName: "id", type: { base: "string" }, required: true },
        summary: { apiName: "summary", type: { base: "string" }, required: false },
      },
      propertyOrder: ["id", "summary"],
    },
  },
  linkTypes: {},
  actionTypes: {
    createInvoice: {
      apiName: "createInvoice",
      displayName: "Create Invoice",
      parameters: {},
      paramOrder: [],
      rules: [],
    },
  },
  functionTypes: {
    triageWorkOrderDAG: {
      apiName: "triageWorkOrderDAG",
      kind: "llm",
      displayName: "Multi-Block Triage DAG",
      description: "Topological AIP Logic DAG for MRO defect triage.",
      parameters: {
        workOrder: {
          apiName: "workOrder",
          type: { kind: "objectRef", objectType: "WorkOrder" },
          required: true,
        },
      },
      paramOrder: ["workOrder"],
      output: { type: { kind: "value", value: { base: "struct" } } },
      llm: {
        model: { provider: "openai", name: "gpt-4o-mini" },
        resultBlock: "final_verdict",
        blocks: [
          {
            id: "fetch_open",
            kind: "query_objects",
            description: "Query open work orders",
            objectType: "WorkOrder",
            limit: 10,
          },
          {
            id: "score_priority",
            kind: "cel_compute",
            dependsOn: ["fetch_open"],
            expression: "size(blocks.fetch_open.data) > 0 ? 'HIGH' : 'LOW'",
          },
          {
            id: "final_verdict",
            kind: "llm_structured",
            dependsOn: ["score_priority"],
            description: "Synthesize structured triage verdict",
          },
        ],
      },
    },
  },
};

function makeMockFetch() {
  const episodicItems = [
    {
      id: "ep_1",
      orgId: "default",
      userId: "alice",
      ontology: "mro",
      scope: "OBJECT",
      anchorObjectType: "WorkOrder",
      anchorObjectPk: "WO-1",
      summary: "Prioritize green hydraulic pump checks before EGT inspection.",
      content: "Check SN-HYD-4410 pressure drop and turnaround window.",
      markings: ["RESTRICTED_MRO"],
      importance: 0.95,
      createdAt: "2027-01-01T10:00:00Z",
      updatedAt: "2027-01-01T10:00:00Z",
    },
  ];
  const evalRuns: Array<Record<string, unknown>> = [
    {
      id: "run_1",
      orgId: "default",
      ontology: "mro",
      mediaSetId: "ms_1",
      suiteId: "suite_1",
      providerMode: "replay",
      models: ["gpt-4o-mini", "claude-sonnet-4"],
      promptVariants: [{ name: "baseline" }, { name: "strict" }],
      matrixCells: [
        {
          model: "gpt-4o-mini",
          promptVariant: "baseline",
          casesTotal: 2,
          precision: 0.88,
          recall: 0.85,
          f1: 0.865,
          rootF1: 0.9,
          childRowF1: 0.83,
        },
        {
          model: "claude-sonnet-4",
          promptVariant: "strict",
          casesTotal: 2,
          precision: 0.98,
          recall: 0.96,
          f1: 0.97,
          rootF1: 0.99,
          childRowF1: 0.95,
        },
      ],
      overallPrecision: 0.98,
      overallRecall: 0.96,
      overallF1: 0.97,
      bestModel: "claude-sonnet-4",
      bestPromptVariant: "strict",
      status: "SUCCEEDED",
      createdAt: "2027-01-01T12:00:00Z",
    },
  ];

  return vi.fn(async (input: RequestInfo | URL, init?: RequestInit) => {
    const url = typeof input === "string" ? input : input.toString();
    const method = (init?.method || "GET").toUpperCase();

    if (url.includes("/objects/WorkOrder/search")) {
      return new Response(
        JSON.stringify({ data: [{ pk: "WO-1", properties: { id: "WO-1", summary: "Green pump leak" } }] }),
        { status: 200 },
      );
    }
    if (url.includes("/triageWorkOrderDAG/execute") && method === "POST") {
      return new Response(
        JSON.stringify({
          function: "triageWorkOrderDAG",
          ontology: "mro",
          ontologyVersion: 2,
          providerMode: "replay",
          provider: "replay",
          model: "gpt-4o-mini",
          output: { riskLevel: "HIGH", confidence: 0.95 },
          blockTrace: [
            { blockId: "fetch_open", kind: "query_objects", status: "SUCCEEDED", durationMs: 4, output: { count: 1 } },
            { blockId: "score_priority", kind: "cel_compute", status: "SUCCEEDED", durationMs: 1, output: "HIGH" },
            {
              blockId: "final_verdict",
              kind: "llm_structured",
              status: "SUCCEEDED",
              durationMs: 18,
              inputTokens: 120,
              outputTokens: 42,
              output: { riskLevel: "HIGH" },
            },
          ],
          inputTokens: 120,
          outputTokens: 42,
          costCny: 0.0012,
          latencyMs: 24,
          attempts: 1,
        }),
        { status: 200, headers: { "X-AI-Provider-Mode": "replay" } },
      );
    }
    if (url.includes("/api/v1/agent/domain-memory") && method === "GET") {
      return new Response(JSON.stringify({ memories: [] }), { status: 200 });
    }
    if (url.includes("/api/v1/agent/episodic-memory") && method === "GET") {
      return new Response(JSON.stringify({ memories: episodicItems }), { status: 200 });
    }
    if (url.includes("/api/v1/agent/episodic-memory") && method === "POST") {
      const body = JSON.parse(String(init?.body || "{}")) as Record<string, unknown>;
      const created = {
        id: "ep_2",
        orgId: "default",
        userId: "alice",
        ontology: "mro",
        scope: "USER",
        summary: String(body.summary || ""),
        content: String(body.content || body.summary || ""),
        markings: Array.isArray(body.markings) ? body.markings : ["RESTRICTED_MRO"],
        importance: 0.9,
        createdAt: "2027-01-01T12:10:00Z",
        updatedAt: "2027-01-01T12:10:00Z",
      };
      episodicItems.unshift(created as (typeof episodicItems)[number]);
      return new Response(JSON.stringify(created), { status: 201 });
    }
    if (url.includes("/api/v1/agent/episodic-memory/") && method === "DELETE") {
      return new Response(JSON.stringify({ deleted: true, id: "ep_1", physicalErase: true }), { status: 200 });
    }
    if (url.endsWith("/media-sets") && method === "GET") {
      return new Response(
        JSON.stringify({
          mediaSets: [
            {
              id: "ms_1",
              orgId: "default",
              ontology: "mro",
              apiName: "invoices",
              displayName: "Maintenance Invoices",
              markings: [],
              documentCount: 1,
              createdAt: "2027-01-01T00:00:00Z",
              updatedAt: "2027-01-01T00:00:00Z",
            },
          ],
        }),
        { status: 200 },
      );
    }
    if (url.endsWith("/media-sets/ms_1/documents") && method === "GET") {
      return new Response(
        JSON.stringify({
          documents: [
            {
              id: "doc_1",
              orgId: "default",
              mediaSetId: "ms_1",
              filename: "invoice-001.pdf",
              contentType: "application/pdf",
              fileExt: ".pdf",
              byteSize: 2048,
              sha256: "deadbeef",
              chunkCount: 2,
              status: "INDEXED",
              markings: [],
              createdAt: "2027-01-01T00:00:00Z",
            },
          ],
        }),
        { status: 200 },
      );
    }
    if (url.includes("/media-drafts")) {
      return new Response(JSON.stringify({ drafts: [] }), { status: 200 });
    }
    if (url.endsWith("/media-sets/ms_1/pipelines") && method === "GET") {
      return new Response(
        JSON.stringify({
          pipelines: [
            {
              id: "pipe_1",
              orgId: "default",
              ontology: "mro",
              mediaSetId: "ms_1",
              name: "invoice-auto-ingest",
              enabled: true,
              triggerOnIngest: true,
              targetActionType: "createInvoice",
              providerMode: "replay",
              autoCommitEnabled: true,
              autoCommitThreshold: 0.9,
              minEvalF1: 0.92,
              evalSuiteId: "suite_1",
              reviewerGroups: [],
              reviewerUsers: [],
              createdAt: "2027-01-01T00:00:00Z",
              updatedAt: "2027-01-01T00:00:00Z",
            },
          ],
        }),
        { status: 200 },
      );
    }
    if (url.endsWith("/media-sets/ms_1/evals/suites") && method === "GET") {
      return new Response(
        JSON.stringify({
          suites: [
            {
              id: "suite_1",
              orgId: "default",
              ontology: "mro",
              mediaSetId: "ms_1",
              name: "invoice-subgraph-golden",
              extractionMode: "SUBGRAPH",
              targetActionType: "createInvoice",
              numericTolerance: 0.01,
              childMatchKeys: { createInvoiceLine: ["partNumber"] },
              createdAt: "2027-01-01T00:00:00Z",
              updatedAt: "2027-01-01T00:00:00Z",
            },
          ],
        }),
        { status: 200 },
      );
    }
    if (url.includes("/evals/suites/suite_1/cases") && method === "GET") {
      return new Response(
        JSON.stringify({
          cases: [
            {
              id: "case_1",
              orgId: "default",
              suiteId: "suite_1",
              mediaSetId: "ms_1",
              documentId: "doc_1",
              name: "po-2026-001",
              expectedFields: { invoiceNo: "INV-001", total: 1200 },
              expectedChildren: [{ fields: { partNumber: "P-100", qty: 2 } }],
              createdAt: "2027-01-01T00:00:00Z",
            },
          ],
        }),
        { status: 200 },
      );
    }
    if (url.includes("/evals/suites/suite_1/run") && method === "POST") {
      return new Response(JSON.stringify(evalRuns[0]), { status: 200 });
    }
    if (url.includes("/evals/runs") && method === "GET") {
      return new Response(JSON.stringify({ runs: evalRuns }), { status: 200 });
    }
    return new Response(JSON.stringify({}), { status: 200 });
  });
}

describe("AIP Logic Blocks DAG, Episodic Memory & MediaEval UI (zh-CN & en-US)", () => {
  beforeEach(() => {
    vi.stubGlobal("fetch", makeMockFetch());
  });
  afterEach(() => {
    vi.unstubAllGlobals();
  });

  for (const locale of ["zh-CN", "en-US"] as const) {
    it(`renders AIP Logic Block DAG and executes blockTrace (${locale})`, async () => {
      await i18n.changeLanguage(locale);
      render(
        <ToastProvider>
          <AIEngineeringPanel ontology={mockOntology} session={mockSession} section="logic" />
        </ToastProvider>,
      );

      await waitFor(() => {
        expect(screen.getByTestId("aip-logic-blocks-dag")).toBeTruthy();
      });
      expect(screen.getByTestId("aip-logic-block-fetch_open")).toBeTruthy();
      expect(screen.getByTestId("aip-logic-block-score_priority")).toBeTruthy();
      expect(screen.getByTestId("aip-logic-block-final_verdict")).toBeTruthy();

      const execBtn = screen.getByRole("button", {
        name: locale === "en-US" ? /Execute AIP Logic/i : /执行 AIP Logic 推理/,
      });
      fireEvent.click(execBtn);

      await waitFor(() => {
        expect(screen.getByTestId("aip-logic-block-trace-fetch_open")).toBeTruthy();
        expect(screen.getByTestId("aip-logic-block-trace-final_verdict")).toBeTruthy();
      });
    });

    it(`switches to Episodic Memory panel, creates memory, and opens justified forget modal (${locale})`, async () => {
      await i18n.changeLanguage(locale);
      render(
        <ToastProvider>
          <AgentMemoryPromptEvalPanel ontology={mockOntology} session={mockSession} section="memory" />
        </ToastProvider>,
      );

      await waitFor(() => {
        expect(screen.getByTestId("memory-kind-switcher")).toBeTruthy();
      });
      fireEvent.click(screen.getByTestId("memory-kind-episodic"));

      await waitFor(() => {
        expect(screen.getByTestId("episodic-memory-panel")).toBeTruthy();
        expect(screen.getByText(/Prioritize green hydraulic pump/i)).toBeTruthy();
      });

      fireEvent.change(screen.getByTestId("episodic-memory-summary-input"), {
        target: { value: "Always double-check SN-HYD-4410 seals." },
      });
      fireEvent.click(screen.getByTestId("episodic-memory-create-btn"));

      await waitFor(() => {
        expect(screen.getByText("Always double-check SN-HYD-4410 seals.")).toBeTruthy();
      });

      const forgetBtns = screen.getAllByTestId("episodic-memory-forget-btn");
      fireEvent.click(forgetBtns[0]);
      await waitFor(() => {
        expect(screen.getByTestId("modal-forget-episodic-memory")).toBeTruthy();
      });
      fireEvent.change(screen.getByTestId("input-forget-episodic-justification"), {
        target: { value: "Compliance right-to-erasure request from principal alice." },
      });
      fireEvent.click(screen.getByTestId("btn-confirm-forget-episodic"));
      await waitFor(() => {
        expect(screen.queryByTestId("modal-forget-episodic-memory")).toBeNull();
      });
    });

    it(`renders MediaEval golden matrix, minEvalF1 gate badge, and pipeline input (${locale})`, async () => {
      await i18n.changeLanguage(locale);
      render(
        <ToastProvider>
          <MediaSetsView ontology={mockOntology} session={mockSession} />
        </ToastProvider>,
      );

      await waitFor(() => {
        expect(screen.getByTestId("media-evals-panel")).toBeTruthy();
        expect(screen.getByTestId("media-eval-matrix-table")).toBeTruthy();
        expect(screen.getByTestId("pipeline-f1-gate-badge-invoice-auto-ingest")).toBeTruthy();
      });
      expect(screen.getByText("claude-sonnet-4")).toBeTruthy();
      expect(screen.getByText("0.970")).toBeTruthy();

      fireEvent.click(screen.getByTestId("run-media-eval-btn"));
      await waitFor(() => {
        expect(screen.getByTestId("media-eval-latest-f1-badge")).toBeTruthy();
      });

      fireEvent.click(screen.getByTestId("new-extraction-pipeline-btn"));
      await waitFor(() => {
        expect(screen.getByTestId("pipeline-min-eval-f1-input")).toBeTruthy();
      });
    });
  }
});
