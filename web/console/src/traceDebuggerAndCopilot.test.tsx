import { cleanup, fireEvent, render, screen, waitFor } from "@testing-library/react";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import type { SessionConfig } from "./api";
import { AgentTraceDebuggerPanel } from "./components/AgentTraceDebuggerPanel";
import { BranchModelingCopilotModal } from "./components/BranchModelingCopilotModal";
import { ToastProvider } from "./design-system";
import i18n from "./i18n";
import type { CompiledOntology } from "./types";

const SESSION: SessionConfig = {
  actor: "alice",
  groups: "sys_admin",
  ontology: "supply_chain",
  token: "",
  scenarioId: "",
};

const ONTOLOGY: CompiledOntology = {
  apiName: "supply_chain",
  displayName: "Supply Chain",
  version: 10,
  objectTypes: {},
  linkTypes: {},
  actionTypes: {},
};

function jsonResponse(body: unknown, status = 200) {
  return new Response(JSON.stringify(body), {
    status,
    headers: { "Content-Type": "application/json" },
  });
}

describe("AIP Execution Trace Debugger & Branch-Only YAML Modeling Copilot", () => {
  beforeEach(async () => {
    await i18n.changeLanguage("zh-CN");
  });

  afterEach(() => {
    cleanup();
    vi.restoreAllMocks();
  });

  it("renders bilingual waterfall spans and runs read-only candidate replay diff in zh-CN and en-US", async () => {
    const fetchMock = vi.spyOn(globalThis, "fetch").mockImplementation(async (input, init) => {
      const url = typeof input === "string" ? input : input instanceof URL ? input.toString() : input.url;
      if (url.includes("/api/v1/ontologies/supply_chain/traces/trc_1/replay") && init?.method === "POST") {
        return jsonResponse({
          traceId: "trc_1",
          ontology: "supply_chain",
          kind: "AIP_LOGIC",
          providerMode: "replay",
          baselineModel: "gpt-5",
          candidateModel: "claude-sonnet-5-5",
          baselinePromptVersion: "v1",
          candidatePromptVersion: "v2-strict",
          readOnlySandbox: true,
          baselineOutput: '{"severity":"MEDIUM"}',
          candidateOutput: '{"severity":"HIGH"}',
          outputUnifiedDiff: '--- baseline\n+++ candidate\n-{"severity":"MEDIUM"}\n+{"severity":"HIGH"}\n',
          baselineTokens: 244,
          candidateTokens: 220,
          totalTokenDelta: -24,
          baselineDurationMs: 140,
          candidateDurationMs: 112,
          totalDurationDeltaMs: -28,
          baselineCostCny: 0.014,
          candidateCostCny: 0.011,
          totalCostDeltaCny: -0.003,
          spanDiffs: [
            {
              seq: 1,
              spanKind: "PROMPT_RENDER",
              name: "triageAlert_prompt_render",
              baselineOutput: "v1",
              candidateOutput: "v2-strict",
              unifiedDiff: "-v1\n+v2-strict\n",
              baselineTokens: 0,
              candidateTokens: 0,
              tokenDelta: 0,
              baselineDurationMs: 2,
              candidateDurationMs: 2,
              durationDeltaMs: 0,
              baselineCostCny: 0,
              candidateCostCny: 0,
              costDeltaCny: 0,
              changed: true,
            },
          ],
        });
      }
      if (url.includes("/api/v1/ontologies/supply_chain/traces/trc_1")) {
        return jsonResponse({
          trace: {
            id: "trc_1",
            ontology: "supply_chain",
            kind: "AIP_LOGIC",
            functionName: "triageAlert",
            promptVersion: "v1",
            providerMode: "replay",
            model: "gpt-5",
            actorId: "alice",
            status: "SUCCEEDED",
            totalDurationMs: 140,
            inputTokens: 180,
            outputTokens: 64,
            costCny: 0.014,
            createdAt: "2026-12-25T04:00:00Z",
          },
          spans: [
            {
              id: "spn_1",
              traceId: "trc_1",
              seq: 1,
              spanKind: "PROMPT_RENDER",
              name: "triageAlert_prompt_render",
              inputJson: { summary: "Phone <PII_PHONE_01>" },
              outputJson: { mode: "replay" },
              durationMs: 2,
              inputTokens: 0,
              outputTokens: 0,
              costCny: 0,
              status: "SUCCEEDED",
              createdAt: "2026-12-25T04:00:00Z",
            },
            {
              id: "spn_2",
              traceId: "trc_1",
              seq: 2,
              spanKind: "LLM_CALL",
              name: "replay/gpt-5",
              inputJson: {},
              outputJson: { severity: "MEDIUM" },
              durationMs: 136,
              inputTokens: 180,
              outputTokens: 64,
              costCny: 0.014,
              status: "SUCCEEDED",
              createdAt: "2026-12-25T04:00:00Z",
            },
          ],
        });
      }
      if (url.includes("/api/v1/ontologies/supply_chain/traces")) {
        return jsonResponse({
          ontology: "supply_chain",
          traces: [
            {
              id: "trc_1",
              ontology: "supply_chain",
              kind: "AIP_LOGIC",
              functionName: "triageAlert",
              promptVersion: "v1",
              providerMode: "replay",
              model: "gpt-5",
              actorId: "alice",
              status: "SUCCEEDED",
              totalDurationMs: 140,
              inputTokens: 180,
              outputTokens: 64,
              costCny: 0.014,
              createdAt: "2026-12-25T04:00:00Z",
            },
          ],
        });
      }
      if (url.includes("/api/v1/agent/prompts")) {
        return jsonResponse({
          prompts: [
            {
              id: "pv_2",
              ontology: "supply_chain",
              functionName: "triageAlert",
              versionTag: "v2-strict",
              promptTemplate: "Inspect {{summary}}",
              isActive: false,
            },
          ],
        });
      }
      return jsonResponse({});
    });

    const { rerender } = render(
      <ToastProvider>
        <AgentTraceDebuggerPanel ontology={ONTOLOGY} session={SESSION} />
      </ToastProvider>,
    );

    await waitFor(() => {
      expect(screen.getByTestId("trace-span-1")).toBeTruthy();
      expect(screen.getByTestId("trace-span-2")).toBeTruthy();
    });
    expect(screen.getByText("PII 与凭据已脱敏")).toBeTruthy();

    fireEvent.change(screen.getByTestId("trace-replay-mode-select"), { target: { value: "replay" } });
    fireEvent.change(screen.getByTestId("trace-replay-model-input"), { target: { value: "claude-sonnet-5-5" } });
    fireEvent.click(screen.getByTestId("trace-run-replay-btn"));

    await waitFor(() => {
      expect(screen.getByTestId("trace-replay-diff").textContent).toContain('+{"severity":"HIGH"}');
    });
    expect(fetchMock).toHaveBeenCalled();

    // Switch to en-US and verify pure English chrome
    await i18n.changeLanguage("en-US");
    rerender(
      <ToastProvider>
        <AgentTraceDebuggerPanel ontology={ONTOLOGY} session={SESSION} />
      </ToastProvider>,
    );
    await waitFor(() => {
      expect(screen.getByText("PII & Credentials Redacted")).toBeTruthy();
      expect(screen.getByText("Read-Only Candidate Replay & Diff")).toBeTruthy();
    });
  });

  it("proposes compiler-validated YAML on a draft branch and applies to editor without auto-saving", async () => {
    vi.spyOn(globalThis, "fetch").mockImplementation(async (input, init) => {
      const url = typeof input === "string" ? input : input instanceof URL ? input.toString() : input.url;
      if (url.includes("/branches/feat%2Fcopilot-ui/copilot/propose") && init?.method === "POST") {
        return jsonResponse({
          ontology: "supply_chain",
          branch: "feat/copilot-ui",
          providerMode: "replay",
          model: "copilot-replay-v1",
          valid: true,
          attempts: 2,
          summary: "Added reviewNote string property to Shipment",
          changedFiles: ["object-types/shipment.yaml"],
          proposedFiles: [
            { path: "object-types/shipment.yaml", content: "objectType:\n  apiName: Shipment\n" },
          ],
          unifiedDiff: "diff --git a/object-types/shipment.yaml b/object-types/shipment.yaml\n+    reviewNote:\n",
          diagnostics: [],
          blastRadius: { riskLevel: "LOW", breakingChanges: 0, affectedAssets: [] },
        });
      }
      return jsonResponse({});
    });

    const onApply = vi.fn();
    const onClose = vi.fn();

    render(
      <ToastProvider>
        <BranchModelingCopilotModal
          open
          onClose={onClose}
          session={SESSION}
          branch="feat/copilot-ui"
          onApplyToEditor={onApply}
        />
      </ToastProvider>,
    );

    expect(screen.getByText("零自动落盘 · 人工审阅后保存")).toBeTruthy();
    fireEvent.change(screen.getByTestId("studio-copilot-prompt-input"), {
      target: { value: "Add reviewNote string property to Shipment" },
    });
    fireEvent.change(screen.getByTestId("studio-copilot-mode-select"), {
      target: { value: "replay" },
    });
    fireEvent.click(screen.getByTestId("studio-copilot-generate-btn"));

    await waitFor(() => {
      expect(screen.getByTestId("studio-copilot-result")).toBeTruthy();
      expect(screen.getByTestId("studio-copilot-diff").textContent).toContain("+    reviewNote:");
    });
    expect(screen.getByText("编译自检 2 轮")).toBeTruthy();

    fireEvent.click(screen.getByTestId("studio-copilot-apply-btn"));
    expect(onApply).toHaveBeenCalledTimes(1);
    expect(onApply.mock.calls[0][1]).toEqual(["object-types/shipment.yaml"]);
    expect(onClose).toHaveBeenCalledTimes(1);
  });
});
