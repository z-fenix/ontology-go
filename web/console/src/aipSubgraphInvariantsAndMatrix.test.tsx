import { cleanup, fireEvent, render, screen, waitFor } from "@testing-library/react";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import i18n from "./i18n";
import { ToastProvider } from "./design-system";
import { AgentClarificationCard } from "./components/AgentClarificationCard";
import { AgentEvalMatrixPanel } from "./components/AgentEvalMatrixPanel";
import { GovernanceLineageHealthPanel } from "./components/GovernanceLineageHealthPanel";
import { MediaVisionExtractionDrawer } from "./components/MediaVisionExtractionDrawer";
import type { CompiledOntology, MediaDocument, MediaExtractionDraft } from "./types";

const mockApi = vi.hoisted(() => ({
  fetchMediaDocumentContent: vi.fn(),
  listMediaChunks: vi.fn(),
  listMediaDrafts: vi.fn(),
  extractMediaDraft: vi.fn(),
  updateMediaDraft: vi.fn(),
  commitMediaDraft: vi.fn(),
  getOntologyHealth: vi.fn(),
  runOntologyHealth: vi.fn(),
  getAgentCapabilities: vi.fn(),
  listPromptVersions: vi.fn(),
  listEvalMatrixRuns: vi.fn(),
  runEvalMatrixApi: vi.fn(),
  activatePromptVersion: vi.fn(),
}));

vi.mock("./api", async (importOriginal) => {
  const actual = await importOriginal<typeof import("./api")>();
  return {
    ...actual,
    fetchMediaDocumentContent: mockApi.fetchMediaDocumentContent,
    listMediaChunks: mockApi.listMediaChunks,
    listMediaDrafts: mockApi.listMediaDrafts,
    extractMediaDraft: mockApi.extractMediaDraft,
    updateMediaDraft: mockApi.updateMediaDraft,
    commitMediaDraft: mockApi.commitMediaDraft,
    getOntologyHealth: mockApi.getOntologyHealth,
    runOntologyHealth: mockApi.runOntologyHealth,
    getAgentCapabilities: mockApi.getAgentCapabilities,
    listPromptVersions: mockApi.listPromptVersions,
    listEvalMatrixRuns: mockApi.listEvalMatrixRuns,
    runEvalMatrixApi: mockApi.runEvalMatrixApi,
    activatePromptVersion: mockApi.activatePromptVersion,
  };
});

vi.mock("./components/PdfCitationViewer", () => ({
  PdfCitationViewer: (props: { highlightLabel?: string; initialPage?: number; bboxes?: Array<{ page: number }> }) => (
    <div data-testid="mock-pdf-viewer">
      page={props.initialPage ?? 1} label={props.highlightLabel ?? ""} bboxes={props.bboxes?.length ?? 0}
    </div>
  ),
}));

const session = {
  ontology: "procurement",
  actor: "alice",
  groups: "sys_admin",
  roles: "admin",
  clearance: "RESTRICTED",
  orgId: "default",
  token: "",
  scenarioId: "",
};

const ontology: CompiledOntology = {
  apiName: "procurement",
  displayName: "Procurement",
  version: 1,
  objectTypes: {
    PurchaseOrder: {
      apiName: "PurchaseOrder",
      displayName: "Purchase Order",
      primaryKey: "poId",
      titleProperty: "vendor",
      propertyOrder: ["poId", "vendor", "totalAmount"],
      properties: {
        poId: { apiName: "poId", type: { base: "string" } },
        vendor: { apiName: "vendor", type: { base: "string" } },
        totalAmount: { apiName: "totalAmount", type: { base: "double" } },
      },
    },
  },
  linkTypes: {},
  actionTypes: {
    createPO: {
      apiName: "createPO",
      displayName: "Create PO",
      paramOrder: ["poId", "vendor", "totalAmount"],
      parameters: {
        poId: { apiName: "poId", displayName: "PO ID", type: { kind: "primitive", base: "string" }, required: true },
        vendor: { apiName: "vendor", displayName: "Vendor", type: { kind: "primitive", base: "string" }, required: true },
        totalAmount: { apiName: "totalAmount", displayName: "Total", type: { kind: "primitive", base: "double" }, required: true },
      },
      rules: [],
    },
    addPOLine: {
      apiName: "addPOLine",
      displayName: "Add PO Line",
      paramOrder: ["lineId", "poId", "sku", "amount"],
      parameters: {
        lineId: { apiName: "lineId", type: { kind: "primitive", base: "string" }, required: true },
        poId: { apiName: "poId", type: { kind: "primitive", base: "string" }, required: true },
        sku: { apiName: "sku", type: { kind: "primitive", base: "string" }, required: true },
        amount: { apiName: "amount", type: { kind: "primitive", base: "double" }, required: true },
      },
      rules: [],
    },
  },
};

beforeEach(async () => {
  vi.clearAllMocks();
  await i18n.changeLanguage("en-US");
});

afterEach(() => {
  cleanup();
});

describe("AIP Subgraph Extraction, Cross-Object Invariants, Clarification & Eval Matrix UI", () => {
  it("renders SUBGRAPH child rows, highlights clicked row PDF bbox, and stages into CoW Scenario", async () => {
    const pdfDoc: MediaDocument = {
      id: "doc_po_1",
      orgId: "default",
      ontology: "procurement",
      mediaSetId: "ms_po",
      filename: "po-9001.pdf",
      contentType: "application/pdf",
      fileExt: ".pdf",
      byteSize: 4096,
      pageCount: 2,
      chunkCount: 2,
      versionNum: 1,
      status: "INDEXED",
      sha256: "deadbeef",
      embeddingMode: "deterministic",
      createdAt: "2026-12-30T00:00:00Z",
      updatedAt: "2026-12-30T00:00:00Z",
    };

    const subgraphDraft: MediaExtractionDraft = {
      id: "draft_sub_1",
      orgId: "default",
      ontology: "procurement",
      mediaSetId: "ms_po",
      documentId: "doc_po_1",
      documentVersion: 1,
      targetObjectType: "PurchaseOrder",
      targetActionType: "createPO",
      extractionMode: "SUBGRAPH",
      providerMode: "replay",
      extractedFields: { poId: "PO-9001", vendor: "AeroParts", totalAmount: 1250 },
      fieldCitations: [],
      subgraphPayload: {
        rootStepId: "root",
        children: [
          {
            stepId: "line_1",
            rowIndex: 0,
            relationName: "lines",
            targetActionType: "addPOLine",
            targetObjectType: "POLineItem",
            fields: { lineId: "LN-1", poId: "{{$batch.root}}", sku: "BOLT-M8", amount: 500 },
            rowBboxes: [{ page: 2, x: 0.08, y: 0.3, w: 0.84, h: 0.08 }],
            minConfidence: 0.94,
          },
        ],
      },
      warnings: [],
      status: "PENDING_REVIEW",
      createdAt: "2026-12-30T00:00:00Z",
      updatedAt: "2026-12-30T00:00:00Z",
    };

    mockApi.fetchMediaDocumentContent.mockResolvedValue({
      blobUrl: "blob:po-9001",
      contentType: "application/pdf",
      text: "",
    });
    mockApi.listMediaChunks.mockResolvedValue([]);
    mockApi.listMediaDrafts.mockResolvedValue([subgraphDraft]);
    mockApi.commitMediaDraft.mockResolvedValue({
      draft: subgraphDraft,
      stagedInScenario: true,
      stagingStatus: "SUCCEEDED",
      scenarioId: "scn_cow_9001",
    });

    render(
      <ToastProvider>
        <MediaVisionExtractionDrawer
          open
          onClose={vi.fn()}
          ontology={ontology}
          session={session}
          document={pdfDoc}
        />
      </ToastProvider>,
    );

    const childRow = await screen.findByTestId("vision-child-row-0");
    fireEvent.click(childRow);

    await waitFor(() => {
      expect(screen.getByTestId("mock-pdf-viewer").textContent).toContain("page=2");
      expect(screen.getByTestId("mock-pdf-viewer").textContent).toContain("bboxes=1");
    });

    fireEvent.click(screen.getByTestId("vision-stage-scenario-btn"));

    await waitFor(() => {
      expect(mockApi.commitMediaDraft).toHaveBeenCalledWith(
        session,
        "draft_sub_1",
        expect.objectContaining({ stageInScenario: true }),
      );
      expect(screen.getByTestId("vision-commit-success").textContent).toContain("scn_cow_9001");
    });

    // The scenario took only some of the actions: this is not shown as a success.
    mockApi.commitMediaDraft.mockResolvedValue({
      draft: subgraphDraft,
      stagedInScenario: true,
      stagingStatus: "PARTIAL_FAILED",
      failedSteps: [
        { index: 1, stepId: "line_1", actionType: "addPOLine", errorCode: "MISSING_PARAMETER", message: 'parameter "sku" is required' },
      ],
      scenarioId: "scn_cow_9002",
    });
    fireEvent.click(screen.getByTestId("vision-stage-scenario-btn"));

    const partial = await screen.findByTestId("vision-commit-partial");
    expect(partial.textContent).toContain("scn_cow_9002");
    expect(partial.textContent).toContain("line_1");
    expect(partial.textContent).toContain('parameter "sku" is required');
    expect(screen.queryByTestId("vision-commit-success")).toBeNull();
    expect(screen.getAllByText(/Only partly staged: 1 action/).length).toBeGreaterThan(0);
  });

  it("stages a SINGLE draft into a CoW Scenario", async () => {
    const doc: MediaDocument = {
      id: "doc_po_2",
      orgId: "default",
      ontology: "procurement",
      mediaSetId: "ms_po",
      filename: "po-9002.txt",
      contentType: "text/plain",
      fileExt: ".txt",
      byteSize: 64,
      pageCount: 1,
      chunkCount: 1,
      versionNum: 1,
      status: "INDEXED",
      sha256: "deadbeef",
      embeddingMode: "deterministic",
      createdAt: "2026-12-30T00:00:00Z",
      updatedAt: "2026-12-30T00:00:00Z",
    };
    const draft: MediaExtractionDraft = {
      id: "draft_single_1",
      orgId: "default",
      ontology: "procurement",
      mediaSetId: "ms_po",
      documentId: "doc_po_2",
      documentVersion: 1,
      targetObjectType: "PurchaseOrder",
      targetActionType: "createPO",
      extractionMode: "SINGLE",
      providerMode: "replay",
      extractedFields: { poId: "PO-9002", vendor: "AeroParts", totalAmount: 10 },
      fieldCitations: [],
      warnings: [],
      status: "PENDING_REVIEW",
      createdAt: "2026-12-30T00:00:00Z",
      updatedAt: "2026-12-30T00:00:00Z",
    };
    mockApi.fetchMediaDocumentContent.mockResolvedValue({ blobUrl: "blob:po-9002", contentType: "text/plain", text: "poId: PO-9002" });
    mockApi.listMediaChunks.mockResolvedValue([]);
    mockApi.listMediaDrafts.mockResolvedValue([draft]);
    mockApi.commitMediaDraft.mockResolvedValue({
      draft,
      stagedInScenario: true,
      stagingStatus: "SUCCEEDED",
      scenarioId: "scn_cow_9003",
    });

    const drawer = (s: typeof session) => (
      <ToastProvider>
        <MediaVisionExtractionDrawer open onClose={vi.fn()} ontology={ontology} session={s} document={doc} />
      </ToastProvider>
    );
    const { rerender } = render(drawer(session));
    expect((await screen.findByTestId("vision-commit-action-btn")).textContent).toContain("Commit via Action Service");
    fireEvent.click(screen.getByTestId("vision-stage-scenario-btn"));

    await waitFor(() => {
      expect(mockApi.commitMediaDraft).toHaveBeenCalledWith(
        session,
        "draft_single_1",
        expect.objectContaining({ stageInScenario: true, subgraphPayload: undefined }),
      );
      expect(screen.getByTestId("vision-commit-success").textContent).toContain("scn_cow_9003");
    });

    // With a scenario selected, committing writes there and not to production. The button says so.
    rerender(drawer({ ...session, scenarioId: "scn_cow_9004" }));
    await waitFor(() => {
      expect(screen.getByTestId("vision-commit-action-btn").textContent).toContain("Stage in Active Scenario");
    });
  });

  it("renders CROSS_OBJECT_INVARIANT health check card with violation count and admin samplePKs", async () => {
    mockApi.getOntologyHealth.mockResolvedValue({
      ontology: "procurement",
      orgId: "default",
      overallStatus: "UNHEALTHY",
      circuitOpen: true,
      evaluatedAt: "2026-12-30T00:00:00Z",
      totalChecks: 1,
      healthyCount: 0,
      warningCount: 0,
      unhealthyCount: 1,
      alerts: [],
      objects: [
        {
          objectType: "PurchaseOrder",
          displayName: "Purchase Order",
          status: "UNHEALTHY",
          circuitOpen: true,
          healthyCount: 0,
          warningCount: 0,
          unhealthyCount: 1,
          checks: [
            {
              orgId: "default",
              ontology: "procurement",
              objectType: "PurchaseOrder",
              checkName: "invariant:po_total_sum_check",
              checkKind: "CROSS_OBJECT_INVARIANT",
              status: "UNHEALTHY",
              severity: "CRITICAL",
              onFailure: "BLOCK_DOWNSTREAM",
              circuitOpen: true,
              message: "2 objects violated aggregate equality invariant",
              sampleCount: 3,
              details: {
                invariantKind: "AGGREGATE_EQUALITY",
                link: "lineItems",
                violationCount: 2,
                samplePKs: ["PO-EMPTY", "PO-MISMATCH"],
              },
              checkedAt: "2026-12-30T00:00:00Z",
            },
          ],
        },
      ],
    });

    render(
      <ToastProvider>
        <GovernanceLineageHealthPanel mode="health" ontology={ontology} session={session} />
      </ToastProvider>,
    );

    const invMeta = await screen.findByTestId("cross-object-invariant-meta");
    expect(invMeta.textContent).toContain("Aggregate Equality");
    expect(invMeta.textContent).toContain("link:lineItems");
    expect(invMeta.textContent).toContain("2 Violations");
    expect(screen.getByTestId("invariant-sample-pks").textContent).toContain("PO-MISMATCH");
  });

  it("validates required fields and submits typed clarification answers in AgentClarificationCard", async () => {
    const onSubmit = vi.fn().mockResolvedValue(undefined);
    render(
      <AgentClarificationCard
        clarification={{
          clarificationId: "clr-1",
          sessionId: "ags-1",
          turnId: "turn-1",
          callId: "call-1",
          targetActionType: "createPO",
          question: "Please specify priority and justification.",
          fields: [
            { name: "priority", label: "Priority", type: "enum", required: true, enum: ["HIGH", "NORMAL"] },
            { name: "justification", label: "Justification", type: "string", required: true },
          ],
          createdAt: "2026-12-30T00:00:00Z",
        }}
        onSubmit={onSubmit}
      />,
    );

    // Submit empty -> client-side required field errors shown, onSubmit NOT called.
    fireEvent.click(screen.getByRole("button", { name: /Submit Parameters & Resume/i }));
    expect(screen.getByTestId("clarify-err-priority")).toBeTruthy();
    expect(onSubmit).not.toHaveBeenCalled();

    fireEvent.change(screen.getByLabelText("Priority"), { target: { value: "HIGH" } });
    fireEvent.change(screen.getByLabelText("Justification"), { target: { value: "AOG rush order" } });
    fireEvent.click(screen.getByRole("button", { name: /Submit Parameters & Resume/i }));

    await waitFor(() => {
      expect(onSubmit).toHaveBeenCalledWith("clr-1", {
        priority: "HIGH",
        justification: "AOG rush order",
      });
    });
  });

  it("executes A/B Eval Matrix, displays Pareto recommended winner, and promotes winning prompt", async () => {
    mockApi.getAgentCapabilities.mockResolvedValue({
      actor: "alice",
      groups: ["sys_admin"],
      models: [
        { provider: "deterministic_planner", model: "ontology-planner-v1", isCloud: false, available: true, label: "Planner v1" },
        { provider: "deterministic_planner", model: "ontology-planner-v2", isCloud: false, available: true, label: "Planner v2" },
      ],
      skills: [],
      hooks: [],
      mcpServers: [],
      devWorkspace: false,
      maxTurns: 12,
      maxCostCny: 5,
    });
    mockApi.listPromptVersions.mockResolvedValue([
      { id: "pv-1", orgId: "default", ontology: "procurement", targetKind: "AGENT_TYPE", targetName: "cop", versionTag: "v1", systemPrompt: "Short", isActive: false, createdAt: "" },
      { id: "pv-2", orgId: "default", ontology: "procurement", targetKind: "AGENT_TYPE", targetName: "cop", versionTag: "v2", systemPrompt: "Detailed", isActive: false, createdAt: "" },
    ]);
    mockApi.listEvalMatrixRuns.mockResolvedValue([]);
    mockApi.runEvalMatrixApi.mockResolvedValue({
      id: "mtx-99",
      orgId: "default",
      suiteId: "suite-1",
      suiteName: "PO Suite",
      ontology: "procurement",
      targetKind: "AGENT_TYPE",
      targetName: "cop",
      providerMode: "replay",
      models: [],
      promptVersions: [],
      paretoFrontier: ["cell-2"],
      status: "COMPLETED",
      createdAt: "2026-12-30T00:00:00Z",
      recommendedCell: {
        cellId: "cell-2",
        provider: "deterministic_planner",
        model: "ontology-planner-v2",
        promptVersionId: "pv-2",
        promptVersionTag: "v2",
        evalRunId: "er-2",
        status: "PASSED",
        totalCases: 2,
        passedCases: 2,
        passRate: 1.0,
        avgScore: 0.96,
        securityCases: 1,
        securityPassed: 1,
        securityPassRate: 1.0,
        citationCheckedCases: 1,
        zeroUnverifiedCitationRate: 1.0,
        p95LatencyMs: 42,
        totalTokens: 210,
        totalCostCny: 0.0012,
        isParetoOptimal: true,
      },
      cells: [
        {
          cellId: "cell-2",
          provider: "deterministic_planner",
          model: "ontology-planner-v2",
          promptVersionId: "pv-2",
          promptVersionTag: "v2",
          evalRunId: "er-2",
          status: "PASSED",
          totalCases: 2,
          passedCases: 2,
          passRate: 1.0,
          avgScore: 0.96,
          securityCases: 1,
          securityPassed: 1,
          securityPassRate: 1.0,
          citationCheckedCases: 1,
          zeroUnverifiedCitationRate: 1.0,
          p95LatencyMs: 42,
          totalTokens: 210,
          totalCostCny: 0.0012,
          isParetoOptimal: true,
        },
      ],
    });
    mockApi.activatePromptVersion.mockResolvedValue({ activated: true });

    render(
      <ToastProvider>
        <AgentEvalMatrixPanel
          session={session}
          suites={[
            {
              id: "suite-1",
              name: "PO Suite",
              ontology: "procurement",
              targetKind: "AGENT_TYPE",
              targetName: "cop",
              cases: [],
            },
          ]}
        />
      </ToastProvider>,
    );

    const runBtn = await screen.findByRole("button", { name: /Run A\/B Eval Matrix/i });
    fireEvent.click(runBtn);

    const banner = await screen.findByTestId("eval-matrix-recommended-banner");
    expect(banner.textContent).toContain("ontology-planner-v2");
    expect(banner.textContent).toContain("v2");

    fireEvent.click(screen.getByRole("button", { name: /Promote Winning Prompt/i }));
    await waitFor(() => {
      expect(mockApi.activatePromptVersion).toHaveBeenCalledWith(session, "pv-2");
    });
  });
});
