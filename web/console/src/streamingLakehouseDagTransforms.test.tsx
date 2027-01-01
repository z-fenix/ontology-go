import { fireEvent, render, screen, within } from "@testing-library/react";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { I18nextProvider } from "react-i18next";
import i18n from "./i18n";
import { ToastProvider } from "./design-system";
import { PipelineBuilderView } from "./modules/PipelineBuilderView";
import type { CompiledOntology } from "./types";

const mockOntology: CompiledOntology = {
  apiName: "mro",
  displayName: "MRO Operations",
  version: 12,
  objectTypes: {
    WorkOrder: {
      apiName: "WorkOrder",
      displayName: "Work Order",
      primaryKey: "workOrderId",
      titleKey: "summary",
      propertyOrder: ["workOrderId", "summary", "status", "cost"],
      properties: {
        workOrderId: { apiName: "workOrderId", type: { base: "string" } },
        summary: { apiName: "summary", type: { base: "string" } },
        status: { apiName: "status", type: { base: "string" } },
        cost: { apiName: "cost", type: { base: "double" } },
      },
    },
    Aircraft: {
      apiName: "Aircraft",
      displayName: "Aircraft",
      primaryKey: "tailNumber",
      titleKey: "tailNumber",
      propertyOrder: ["tailNumber", "model"],
      properties: {
        tailNumber: { apiName: "tailNumber", type: { base: "string" } },
        model: { apiName: "model", type: { base: "string" } },
      },
    },
  },
  linkTypes: {},
  actionTypes: {},
  functionTypes: {},
} as unknown as CompiledOntology;

const mockSession = {
  ontology: "mro",
  actor: "alice",
  groups: "ontology-owners",
  token: "test-jwt",
  scenarioId: "",
};

describe("PipelineBuilderView advanced DAG operators, multi-input transforms, and multi-output ledger", () => {
  const fetchMock = vi.fn();

  beforeEach(() => {
    fetchMock.mockImplementation(async (input: RequestInfo | URL) => {
      const url = String(input);
      if (url.includes("/pipelines/pipe_multi/runs")) {
        return new Response(
          JSON.stringify({
            runs: [
              {
                id: "prun_multi_99",
                pipelineId: "pipe_multi",
                ontology: "mro",
                pipelineName: "multiOutDag",
                mode: "RUN",
                status: "SUCCEEDED",
                inputRows: 10,
                outputRows: 12,
                insertedRows: 12,
                updatedRows: 0,
                warningRows: 0,
                quarantinedRows: 0,
                nodeMetrics: [],
                qualityReport: {
                  totalInputRows: 10,
                  validRows: 10,
                  warningRows: 0,
                  quarantinedRows: 0,
                  blockingErrors: 0,
                  blocked: false,
                  rules: [],
                },
                icebergCommits: [
                  { dataset: "wo_metrics", branch: "main", snapshotId: "900123456", rowsWritten: 2, mode: "MERGE" },
                ],
                outputs: [
                  {
                    id: "prout_1",
                    runId: "prun_multi_99",
                    pipelineId: "pipe_multi",
                    ontology: "mro",
                    nodeId: "out_iceberg",
                    nodeLabel: "Iceberg Metrics",
                    targetKind: "ICEBERG_DATASET",
                    targetName: "wo_metrics",
                    datasetBranch: "main",
                    writeMode: "MERGE",
                    snapshotId: "900123456",
                    inputRows: 2,
                    outputRows: 2,
                    insertedRows: 2,
                    updatedRows: 0,
                    quarantinedRows: 0,
                    status: "SUCCEEDED",
                    durationMs: 42,
                  },
                  {
                    id: "prout_2",
                    runId: "prun_multi_99",
                    pipelineId: "pipe_multi",
                    ontology: "mro",
                    nodeId: "out_obj",
                    nodeLabel: "WorkOrder Table",
                    targetKind: "OBJECT_TYPE",
                    targetName: "WorkOrder",
                    writeMode: "UPSERT",
                    inputRows: 10,
                    outputRows: 10,
                    insertedRows: 10,
                    updatedRows: 0,
                    quarantinedRows: 0,
                    status: "SUCCEEDED",
                    durationMs: 55,
                  },
                ],
                durationMs: 120,
                startedAt: "2026-12-31T10:00:00Z",
              },
            ],
          }),
          { status: 200, headers: { "Content-Type": "application/json" } },
        );
      }
      if (url.includes("/pipelines/") && url.includes("/preview")) {
        return new Response(
          JSON.stringify({
            pipelineId: "pipe_multi",
            pipelineName: "multiOutDag",
            compiledSql: "-- duckdb multi output",
            columns: ["status", "total_cost"],
            previewRows: [{ status: "OPEN", total_cost: 500 }],
            outputPreviews: {
              out_iceberg: [{ status: "OPEN", total_cost: 500 }],
              out_obj: [{ workOrderId: "WO-1", summary: "Check hydraulics" }],
            },
            quarantineRows: [],
            nodeMetrics: [],
            qualityReport: {
              totalInputRows: 2,
              validRows: 2,
              warningRows: 0,
              quarantinedRows: 0,
              blockingErrors: 0,
              blocked: false,
              rules: [],
            },
            durationMs: 18,
          }),
          { status: 200, headers: { "Content-Type": "application/json" } },
        );
      }
      if (url.includes("/pipelines") && !url.includes("/quarantine") && !url.includes("/runs")) {
        return new Response(
          JSON.stringify({
            pipelines: [
              {
                id: "pipe_multi",
                ontology: "mro",
                apiName: "multiOutDag",
                displayName: "Multi-Output Lakehouse DAG",
                status: "ACTIVE",
                nodes: [
                  { id: "src_a", kind: "SOURCE", label: "Orders", position: { x: 20, y: 20 }, config: { sourceKind: "OBJECT_TYPE", objectType: "WorkOrder" } },
                  { id: "src_b", kind: "SOURCE", label: "Fleet", position: { x: 20, y: 120 }, config: { sourceKind: "OBJECT_TYPE", objectType: "Aircraft" } },
                  {
                    id: "xf_1",
                    kind: "TRANSFORM",
                    label: "Polyglot Join",
                    position: { x: 260, y: 60 },
                    config: {
                      runtimeName: "go_xform",
                      functionRef: "joinOrdersAndFleet",
                      inputAliases: { src_a: "orders", src_b: "fleet" },
                    },
                  },
                  { id: "out_iceberg", kind: "OUTPUT", label: "Iceberg Metrics", position: { x: 520, y: 20 }, config: { targetKind: "ICEBERG_DATASET", datasetName: "wo_metrics", datasetBranch: "main", datasetWriteMode: "MERGE", mergeKeys: ["status"], partialUpdate: true } },
                  { id: "out_obj", kind: "OUTPUT", label: "WorkOrder Table", position: { x: 520, y: 120 }, config: { targetKind: "OBJECT_TYPE", targetObjectType: "WorkOrder", pkField: "workOrderId", writeMode: "UPSERT" } },
                ],
                edges: [
                  { id: "e1", source: "src_a", target: "xf_1" },
                  { id: "e2", source: "src_b", target: "xf_1" },
                  { id: "e3", source: "xf_1", target: "out_iceberg" },
                  { id: "e4", source: "xf_1", target: "out_obj" },
                ],
              },
            ],
          }),
          { status: 200, headers: { "Content-Type": "application/json" } },
        );
      }
      if (url.includes("/runtimes")) {
        return new Response(
          JSON.stringify({ runtimes: [{ runtimeName: "go_xform", baseUrl: "http://go-xform:9300", status: "HEALTHY" }] }),
          { status: 200, headers: { "Content-Type": "application/json" } },
        );
      }
      return new Response(JSON.stringify({ rows: [], datasets: [], runs: [] }), {
        status: 200,
        headers: { "Content-Type": "application/json" },
      });
    });
    vi.stubGlobal("fetch", fetchMock);
  });

  afterEach(() => {
    vi.unstubAllGlobals();
    fetchMock.mockReset();
  });

  for (const locale of ["zh-CN", "en-US"] as const) {
    it(`supports AGGREGATE/WINDOW/PIVOT/TRANSFORM palette, 6-mode JOIN, multi-output preview & run ledger (${locale})`, async () => {
      await i18n.changeLanguage(locale);
      render(
        <I18nextProvider i18n={i18n}>
          <ToastProvider>
            <PipelineBuilderView ontology={mockOntology} session={mockSession} />
          </ToastProvider>
        </I18nextProvider>,
      );

      // Verify new node palette buttons exist
      expect(await screen.findByTestId("pipeline-add-node-aggregate")).toBeTruthy();
      expect(screen.getByTestId("pipeline-add-node-window")).toBeTruthy();
      expect(screen.getByTestId("pipeline-add-node-pivot")).toBeTruthy();
      expect(screen.getByTestId("pipeline-add-node-unpivot")).toBeTruthy();
      expect(screen.getByTestId("pipeline-add-node-transform")).toBeTruthy();

      // Add AGGREGATE node and verify inspector
      fireEvent.click(screen.getByTestId("pipeline-add-node-aggregate"));
      expect(await screen.findByTestId("pipeline-aggregate-inspector")).toBeTruthy();

      // Add WINDOW node and verify inspector
      fireEvent.click(screen.getByTestId("pipeline-add-node-window"));
      expect(await screen.findByTestId("pipeline-window-inspector")).toBeTruthy();

      // Add PIVOT node and verify inspector
      fireEvent.click(screen.getByTestId("pipeline-add-node-pivot"));
      expect(await screen.findByTestId("pipeline-pivot-inspector")).toBeTruthy();

      // Add JOIN node and verify all 6 join modes
      fireEvent.click(screen.getByTestId("pipeline-add-node-join"));
      const joinSelect = (await screen.findByTestId("pipeline-join-type-select")) as HTMLSelectElement;
      const joinValues = Array.from(joinSelect.options).map((o) => o.value);
      expect(joinValues).toEqual(["LEFT", "INNER", "RIGHT", "FULL", "SEMI", "ANTI"]);

      // Run Read-Only Preview and switch output branches
      fireEvent.click(screen.getByTestId("pipeline-preview-btn"));
      expect(await screen.findByTestId("pipeline-preview-output-selector")).toBeTruthy();
      fireEvent.click(screen.getByTestId("pipeline-preview-branch-out_obj"));
      expect(await screen.findByText("WO-1")).toBeTruthy();

      // Switch to Run History tab and verify pipeline-run-outputs-panel shows both branches
      const runTabLabel = locale === "en-US" ? /Run History/i : /运行与水位历史/;
      fireEvent.click(screen.getByText(runTabLabel));
      const outputsPanel = await screen.findByTestId("pipeline-run-outputs-panel");
      expect(within(outputsPanel).getByText("wo_metrics@main")).toBeTruthy();
      expect(within(outputsPanel).getByText("WorkOrder")).toBeTruthy();
    });
  }
});
