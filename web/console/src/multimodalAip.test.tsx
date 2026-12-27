import { fireEvent, render, screen, waitFor } from "@testing-library/react";
import { afterEach, describe, expect, it, vi } from "vitest";
import * as api from "./api";
import { AIEngineeringPanel } from "./components/AIEngineeringPanel";
import { AgentTraceDebuggerPanel } from "./components/AgentTraceDebuggerPanel";
import { ToastProvider } from "./design-system";
import i18n from "./i18n";
import { AipAgentStudioView } from "./modules/AipAgentStudioView";
import type { CompiledOntology } from "./types";

const testSession: api.SessionConfig = {
  actor: "alice",
  groups: "ops,sys_admin",
  token: "test-token",
  ontology: "mro_mm",
  scenarioId: "",
};

const multimodalOntology: CompiledOntology = {
  apiName: "mro_mm",
  displayName: "MRO Multimodal",
  version: 1,
  objectTypes: {
    WorkOrder: {
      apiName: "WorkOrder",
      displayName: "Work Order",
      primaryKey: "orderId",
      titleProperty: "title",
      properties: {
        orderId: { apiName: "orderId", type: { base: "string" }, required: true },
        title: { apiName: "title", type: { base: "string" }, required: true },
        photoRef: { apiName: "photoRef", type: { base: "mediaReference" } },
      },
      propertyOrder: ["orderId", "title", "photoRef"],
    },
  },
  linkTypes: {},
  actionTypes: {},
  functionTypes: {
    inspectCrackSeverity: {
      apiName: "inspectCrackSeverity",
      kind: "llm",
      displayName: "Inspect Crack Severity",
      description: "Analyze visual crack photos and PDF reports.",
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
        model: { provider: "anthropic", name: "claude-sonnet-4-5" },
        prompt: { template: "Analyze {{workOrder}}" },
        mediaInputs: [
          { param: "workOrder", property: "photoRef", maxPages: 5 },
        ],
        allowedTools: ["objects_get", "inspect_object_media"],
      },
    },
  },
};

afterEach(async () => {
  vi.restoreAllMocks();
  await i18n.changeLanguage("zh-CN");
});

describe("Multimodal Vision-in-Loop AIP Logic, Trace Waterfall & Visual Taint UI", () => {
  it("renders multimodal mediaInputs bindings, resolved media metadata, and localized errors in zh-CN & en-US", async () => {
    vi.spyOn(api, "searchObjects").mockResolvedValue({
      objectType: "WorkOrder",
      ontologyVersion: 1,
      data: [{ type: "WorkOrder", pk: "WO-100", properties: { orderId: "WO-100", title: "Blade Crack" } }],
      totalCount: 1,
    } as never);
    const execSpy = vi.spyOn(api, "executeLogicFunction").mockResolvedValueOnce({
      headerMode: "replay",
      result: {
        function: "inspectCrackSeverity",
        ontology: "mro_mm",
        ontologyVersion: 1,
        providerMode: "replay",
        provider: "replay",
        model: "claude-sonnet-4-5",
        output: { severity: "HIGH", pageRef: 2 },
        mediaInputs: [
          { filename: "crack.png", mimeType: "image/png", sizeBytes: 2048 },
          { filename: "ndt-report.pdf", mimeType: "application/pdf", sizeBytes: 4096, pageCount: 3 },
        ],
        inputTokens: 1792,
        outputTokens: 48,
        costCny: 0.0123,
        latencyMs: 18,
        attempts: 1,
      },
    });

    await i18n.changeLanguage("en-US");
    const { container } = render(
      <ToastProvider>
        <AIEngineeringPanel ontology={multimodalOntology} session={testSession} section="logic" />
      </ToastProvider>,
    );

    const bindings = await screen.findByTestId("aip-logic-media-inputs");
    expect(bindings.textContent).toContain("workOrder.photoRef");
    expect(bindings.textContent).toContain("Max 5 pages");
    expect(bindings.textContent).toContain("Zero Presigned URL");

    fireEvent.click(screen.getByRole("button", { name: /Execute AIP Logic/i }));

    const resolved = await screen.findByTestId("aip-logic-resolved-media");
    expect(resolved.textContent).toContain("crack.png");
    expect(resolved.textContent).toContain("image/png");
    expect(resolved.textContent).toContain("ndt-report.pdf");
    expect(resolved.textContent).toContain("3p");

    // Ensure zero CJK character leak in en-US mode.
    expect(/[\u4e00-\u9fff]/.test(container.textContent || "")).toBe(false);

    // Localized MODEL_VISION_UNSUPPORTED error callout.
    execSpy.mockRejectedValueOnce(new api.ApiError(422, "MODEL_VISION_UNSUPPORTED", "model deepseek-chat unsupported"));
    fireEvent.click(screen.getByRole("button", { name: /Execute AIP Logic/i }));
    await waitFor(() => {
      expect(screen.getByText(/does not support multimodal vision inputs/i)).toBeTruthy();
    });

    // Switch to zh-CN and assert localized MEDIA_INPUT_TOO_LARGE callout.
    await i18n.changeLanguage("zh-CN");
    execSpy.mockRejectedValueOnce(new api.ApiError(413, "MEDIA_INPUT_TOO_LARGE", "exceeds 10 MiB"));
    fireEvent.click(screen.getByRole("button", { name: /执行 AIP Logic 推理/i }));
    await waitFor(() => {
      expect(screen.getByText(/多模态媒体超出配额上限/)).toBeTruthy();
    });
  });

  it("renders multimodal span media metadata chips and visual taint guardrail badge in AgentTraceDebuggerPanel", async () => {
    vi.spyOn(api, "listOntologyTraces").mockResolvedValue([
      {
        id: "tr-mm-1",
        ontology: "mro_mm",
        kind: "AGENT_TURN",
        agentType: "inspectorAgent",
        providerMode: "live",
        model: "claude-sonnet-4-5",
        actorId: "alice",
        status: "SUCCEEDED",
        totalDurationMs: 420,
        inputTokens: 1500,
        outputTokens: 120,
        costCny: 0.02,
        createdAt: "2026-12-27T12:00:00Z",
      },
    ]);
    vi.spyOn(api, "listPromptVersions").mockResolvedValue([]);
    vi.spyOn(api, "getOntologyTrace").mockResolvedValue({
      trace: {
        id: "tr-mm-1",
        ontology: "mro_mm",
        kind: "AGENT_TURN",
        agentType: "inspectorAgent",
        providerMode: "live",
        model: "claude-sonnet-4-5",
        actorId: "alice",
        status: "SUCCEEDED",
        totalDurationMs: 420,
        inputTokens: 1500,
        outputTokens: 120,
        costCny: 0.02,
        createdAt: "2026-12-27T12:00:00Z",
      },
      spans: [
        {
          id: "sp-1",
          traceId: "tr-mm-1",
          seq: 1,
          spanKind: "RAG_RETRIEVE",
          name: "inspect_object_media",
          durationMs: 35,
          inputTokens: 1024,
          outputTokens: 0,
          costCny: 0,
          status: "SUCCEEDED",
          createdAt: "2026-12-27T12:00:01Z",
          outputJson: {
            mediaCount: 1,
            media: [
              { documentId: "doc-crack-1", filename: "crack.pdf", mimeType: "application/pdf", sizeBytes: 5120, pageCount: 2 },
            ],
          },
        },
        {
          id: "sp-2",
          traceId: "tr-mm-1",
          seq: 2,
          spanKind: "GUARDRAIL",
          name: "multimodal_visual_taint_guard",
          durationMs: 1,
          inputTokens: 0,
          outputTokens: 0,
          costCny: 0,
          status: "SUCCEEDED",
          createdAt: "2026-12-27T12:00:02Z",
          outputJson: { tainted: true, sourceTool: "inspect_object_media" },
        },
      ],
    });

    await i18n.changeLanguage("en-US");
    const { container } = render(
      <ToastProvider>
        <AgentTraceDebuggerPanel ontology={multimodalOntology} session={testSession} />
      </ToastProvider>,
    );

    const mediaSummary = await screen.findByTestId("trace-span-media-summary");
    expect(mediaSummary.textContent).toContain("crack.pdf");
    expect(mediaSummary.textContent).toContain("application/pdf");
    expect(mediaSummary.textContent).toContain("5.0 KB");
    expect(mediaSummary.textContent).toContain("2p");
    expect(screen.getByTestId("trace-span-visual-taint-badge")).toBeTruthy();
    expect(/[\u4e00-\u9fff]/.test(container.textContent || "")).toBe(false);
  });

  it("displays visual untrusted-input taint badge and callout in AipAgentStudioView", async () => {
    const taintedSession: api.AgentSession = {
      sessionId: "sess-mm-taint",
      ontology: "mro_mm",
      agentType: "inspectorAgent",
      agentVersion: 1,
      tainted: true,
      taintReason: "multimodal_media_input via inspect_object_media (WorkOrder/WO-100.photoRef)",
      actorId: "alice",
      permissionMode: "auto_safe",
      status: "WAITING_APPROVAL",
      title: "Visual Crack Inspection",
      totalInputTokens: 1200,
      totalOutputTokens: 80,
      totalCacheReadTokens: 0,
      totalCostCny: 0.015,
      updatedAt: "2026-12-27T12:00:00Z",
    };
    vi.spyOn(api, "getAgentCapabilities").mockResolvedValue({
      actor: "alice",
      models: [{ provider: "anthropic", model: "claude-sonnet-4-5", cloud: true }],
      skills: [],
      hooks: [],
      devEnabled: false,
    } as never);
    vi.spyOn(api, "listAgentSessions").mockResolvedValue([taintedSession]);
    vi.spyOn(api, "listAgentApprovals").mockResolvedValue([]);
    vi.spyOn(api, "getAgentSession").mockResolvedValue({
      session: taintedSession,
      messages: [],
      toolCalls: [],
      approvals: [],
      subagents: [],
      feedback: [],
    });

    await i18n.changeLanguage("en-US");
    render(
      <ToastProvider>
        <AipAgentStudioView ontology={multimodalOntology} session={testSession} />
      </ToastProvider>,
    );

    expect(await screen.findByTestId("agent-session-tainted-badge")).toBeTruthy();
    const callout = await screen.findByTestId("agent-visual-taint-callout");
    expect(callout.textContent).toContain("auto_safe");
  });
});
