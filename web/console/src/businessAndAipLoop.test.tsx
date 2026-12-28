import { cleanup, fireEvent, render, screen, waitFor } from "@testing-library/react";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import i18n, { setAppLocale } from "./i18n";
import { zhCN } from "./i18n/zh-CN";
import { enUS } from "./i18n/en-US";
import { ToastProvider } from "./design-system";
import { BulkImportWizardModal } from "./components/BulkImportWizardModal";
import { ObjectCommentsPanel } from "./components/ObjectCommentsPanel";
import { GovernanceLineageHealthPanel } from "./components/GovernanceLineageHealthPanel";
import { MediaSetsView } from "./modules/MediaSetsView";
import type { CompiledOntology } from "./types";
import type { SessionConfig } from "./api";

const mockSession: SessionConfig = {
  actor: "alice",
  groups: "approvers",
  token: "test-jwt",
  ontology: "mro",
  scenarioId: "",
  branch: "main",
};

const mockOntology: CompiledOntology = {
  apiName: "mro",
  displayName: "MRO Maintenance",
  version: 1,
  checksum: "abc",
  objectTypes: {
    WorkOrder: {
      apiName: "WorkOrder",
      displayName: "Work Order",
      i18n: { "zh-CN": { displayName: "维修工单" }, "en-US": { displayName: "Work Order" } },
      primaryKey: "woId",
      titleProperty: "title",
      properties: {
        woId: { apiName: "woId", displayName: "ID", type: { base: "string" }, required: true },
        title: { apiName: "title", displayName: "Title", type: { base: "string" }, required: true },
      },
      propertyOrder: ["woId", "title"],
    },
  },
  linkTypes: {},
  actionTypes: {
    createWorkOrder: {
      apiName: "createWorkOrder",
      displayName: "Create Work Order",
      i18n: { "zh-CN": { displayName: "新建维修工单" }, "en-US": { displayName: "Create Work Order" } },
      parameters: {
        woId: { apiName: "woId", displayName: "WO ID", type: { kind: "primitive", base: "string" }, required: true },
        title: { apiName: "title", displayName: "Title", type: { kind: "primitive", base: "string" }, required: true },
      },
      paramOrder: ["woId", "title"],
      rules: [{ kind: "createObject", objectType: "WorkOrder" }],
    },
  },
  functionTypes: {},
  interfaceTypes: {},
} as unknown as CompiledOntology;

function jsonResp(data: unknown, status = 200): Response {
  return new Response(JSON.stringify(data), {
    status,
    headers: { "Content-Type": "application/json" },
  });
}

describe("Business & AIP Closed Loop UI (Pure Bilingual)", () => {
  const origFetch = globalThis.fetch;

  beforeEach(() => {
    setAppLocale("zh-CN");
    void i18n.changeLanguage("zh-CN");
  });

  afterEach(() => {
    cleanup();
    globalThis.fetch = origFetch;
    vi.restoreAllMocks();
  });

  it("maintains strict zh-CN / en-US dictionary symmetry for all new sections", () => {
    const sections = ["extractionPipelines", "bulkImport", "comments", "globalLineage"] as const;
    for (const sec of sections) {
      const zhKeys = Object.keys(zhCN[sec]).sort();
      const enKeys = Object.keys(enUS[sec]).sort();
      expect(zhKeys).toEqual(enKeys);
      for (const k of enKeys) {
        const enVal = (enUS[sec] as Record<string, string>)[k];
        expect(/[\u4e00-\u9fff]/.test(enVal)).toBe(false);
      }
    }
    expect(zhCN.notifications.category_COMMENT_MENTION).toBeTruthy();
    expect(zhCN.notifications.category_EXTRACTION_REVIEW).toBeTruthy();
    expect(enUS.notifications.category_COMMENT_MENTION).toBeTruthy();
    expect(enUS.notifications.category_EXTRACTION_REVIEW).toBeTruthy();
  });

  it("runs BulkImportWizardModal preview with error CSV and controlled commit", async () => {
    const fetchMock = vi.fn(async (input: RequestInfo | URL) => {
      const url = String(input);
      if (url.includes("/import/preview")) {
        return jsonResp({
          actionType: "createWorkOrder",
          filename: "wo.csv",
          format: "csv",
          sheets: [],
          headerRow: 1,
          headers: ["woId", "title"],
          suggestedMapping: { woId: "woId", title: "title" },
          appliedMapping: { woId: "woId", title: "title" },
          totalRows: 2,
          validRows: 1,
          invalidRows: 1,
          previewRows: [
            { rowNumber: 2, raw: { woId: "WO-1", title: "Valid" }, parameters: { woId: "WO-1", title: "Valid" }, valid: true },
            { rowNumber: 3, raw: { woId: "", title: "Bad" }, parameters: { title: "Bad" }, valid: false, errorCode: "MISSING_PARAMETER", errorMessage: "woId required" },
          ],
          rowErrors: [{ rowNumber: 3, code: "MISSING_PARAMETER", message: "woId required" }],
          errorCsv: "woId,title,_row,_error\n,Bad,3,MISSING_PARAMETER: woId required\n",
        });
      }
      if (url.includes("/import/commit")) {
        return jsonResp({
          actionType: "createWorkOrder",
          atomic: false,
          totalRows: 2,
          committed: 1,
          pendingApproval: 0,
          failed: 1,
          results: [],
          rowErrors: [{ rowNumber: 3, code: "MISSING_PARAMETER", message: "woId required" }],
          errorCsv: "woId,title,_row,_error\n,Bad,3,MISSING_PARAMETER: woId required\n",
        });
      }
      return jsonResp({});
    });
    globalThis.fetch = fetchMock as typeof fetch;

    const onImported = vi.fn();
    render(
      <ToastProvider>
        <BulkImportWizardModal
          open
          onClose={() => {}}
          ontology={mockOntology}
          session={mockSession}
          preferredObjectType="WorkOrder"
          onImported={onImported}
        />
      </ToastProvider>,
    );

    const fileInput = screen.getByTestId("bulk-import-file-input");
    const file = new File(["woId,title\nWO-1,Valid\n,Bad\n"], "wo.csv", { type: "text/csv" });
    fireEvent.change(fileInput, { target: { files: [file] } });

    fireEvent.click(screen.getByTestId("bulk-import-preview-btn"));
    await waitFor(() => expect(screen.getByTestId("bulk-import-preview-panel")).toBeTruthy());
    expect(screen.getByTestId("bulk-import-download-errors-btn")).toBeTruthy();

    fireEvent.click(screen.getByTestId("bulk-import-commit-btn"));
    await waitFor(() => expect(screen.getByTestId("bulk-import-commit-summary")).toBeTruthy());
    expect(onImported).toHaveBeenCalledTimes(1);
  });

  it("renders ObjectCommentsPanel, posts @mention comment, and displays mention badges", async () => {
    const comments: Array<Record<string, unknown>> = [];
    const fetchMock = vi.fn(async (input: RequestInfo | URL, init?: RequestInit) => {
      const url = String(input);
      const method = (init?.method || "GET").toUpperCase();
      if (url.includes("/comments") && method === "GET") {
        return jsonResp({ comments });
      }
      if (url.includes("/comments") && method === "POST") {
        const body = JSON.parse(String(init?.body || "{}"));
        const created = {
          id: "cmt_1",
          ontology: "mro",
          objectType: "WorkOrder",
          objectPk: "WO-10",
          authorId: "alice",
          authorName: "Alice",
          body: body.body,
          mentions: ["bob", "group:qa"],
          createdAt: new Date().toISOString(),
          updatedAt: new Date().toISOString(),
        };
        comments.push(created);
        return jsonResp({ comment: created, notifiedCount: 2 }, 201);
      }
      return jsonResp({});
    });
    globalThis.fetch = fetchMock as typeof fetch;

    render(
      <ToastProvider>
        <ObjectCommentsPanel session={mockSession} objectType="WorkOrder" objectPk="WO-10" />
      </ToastProvider>,
    );

    await waitFor(() => expect(screen.getByTestId("object-comments-panel")).toBeTruthy());
    fireEvent.change(screen.getByTestId("object-comment-input"), { target: { value: "请 @bob 和 @group:qa 复核" } });
    fireEvent.click(screen.getByTestId("object-comment-submit-btn"));

    await waitFor(() => expect(screen.getByText("@bob")).toBeTruthy());
    expect(screen.getByText("@group:qa")).toBeTruthy();
  });

  it("renders 7-layer global end-to-end lineage swimlanes with scope=full", async () => {
    const fetchMock = vi.fn(async (input: RequestInfo | URL) => {
      const url = String(input);
      expect(url).toContain("scope=full");
      return jsonResp({
        ontology: "mro",
        version: 1,
        scope: "full",
        layerCounts: { "1": 1, "2": 1, "3": 1, "4": 1, "5": 1, "6": 1, "7": 1 },
        nodes: [
          { id: "conn:sap_erp", kind: "CONNECTOR", layer: 1, label: "sap_erp" },
          { id: "pipeline:ingest_erp", kind: "PIPELINE", layer: 2, label: "Ingest ERP" },
          { id: "dataset:fleet_gold", kind: "ICEBERG_DATASET", layer: 3, label: "Fleet Gold" },
          { id: "ot:WorkOrder", kind: "OBJECT_TYPE", layer: 4, label: "WorkOrder" },
          { id: "action:createWorkOrder", kind: "ACTION_TYPE", layer: 5, label: "createWorkOrder" },
          { id: "quiver:qb_1", kind: "QUIVER_BOARD", layer: 6, label: "Fleet Reliability" },
          { id: "sdk_app:hangar_mobile", kind: "SDK_APPLICATION", layer: 7, label: "Hangar Mobile" },
        ],
        edges: [
          { from: "conn:sap_erp", to: "pipeline:ingest_erp", relation: "PIPELINE_SOURCE_CONNECTOR" },
          { from: "pipeline:ingest_erp", to: "dataset:fleet_gold", relation: "PIPELINE_WRITES_DATASET" },
          { from: "pipeline:ingest_erp", to: "ot:WorkOrder", relation: "PIPELINE_MATERIALIZES_OBJECT_TYPE" },
          { from: "ot:WorkOrder", to: "quiver:qb_1", relation: "QUIVER_ANALYZES_OBJECT_TYPE" },
          { from: "ot:WorkOrder", to: "sdk_app:hangar_mobile", relation: "SDK_CONSUMES_OBJECT_TYPE" },
        ],
      });
    });
    globalThis.fetch = fetchMock as typeof fetch;

    render(
      <ToastProvider>
        <GovernanceLineageHealthPanel mode="lineage" ontology={mockOntology} session={mockSession} />
      </ToastProvider>,
    );

    await waitFor(() => expect(screen.getByTestId("lineage-seven-layers-grid")).toBeTruthy());
    for (let layer = 1; layer <= 7; layer++) {
      expect(screen.getByTestId(`lineage-layer-${layer}`)).toBeTruthy();
    }
    expect(screen.getByText("Fleet Gold")).toBeTruthy();
    expect(screen.getByText("Hangar Mobile")).toBeTruthy();
  });

  it("renders MediaSetsView extraction pipelines and AUTO_COMMITTED provenance badges", async () => {
    const fetchMock = vi.fn(async (input: RequestInfo | URL) => {
      const url = String(input);
      if (url.endsWith("/media-sets")) {
        return jsonResp({
          mediaSets: [{ id: "ms_1", apiName: "reports", displayName: "Reports", documentCount: 1, chunkCount: 2, markings: [] }],
        });
      }
      if (url.includes("/documents")) {
        return jsonResp({
          documents: [{ id: "doc_1", mediaSetId: "ms_1", filename: "wing.txt", fileExt: ".txt", byteSize: 512, pageCount: 1, chunkCount: 1, embeddingMode: "deterministic", versionNum: 1 }],
        });
      }
      if (url.includes("/pipelines")) {
        return jsonResp({
          pipelines: [{
            id: "epipe_1",
            mediaSetId: "ms_1",
            name: "auto-intake",
            enabled: true,
            triggerOnIngest: true,
            targetActionType: "createWorkOrder",
            providerMode: "replay",
            autoCommitEnabled: true,
            autoCommitThreshold: 0.9,
            reviewerGroups: ["qa"],
            reviewerUsers: [],
          }],
        });
      }
      if (url.includes("/drafts")) {
        return jsonResp({
          drafts: [{
            id: "draft_1",
            mediaSetId: "ms_1",
            documentId: "doc_1",
            documentVersion: 1,
            pipelineId: "epipe_1",
            targetActionType: "createWorkOrder",
            providerMode: "replay",
            extractedFields: { woId: "WO-9" },
            fieldCitations: [],
            minConfidence: 0.95,
            warnings: [],
            status: "AUTO_COMMITTED",
            boundAttachmentId: "att-1234567890ab",
            submittedActionRid: "ri.action-run.auto-1",
          }],
        });
      }
      return jsonResp({});
    });
    globalThis.fetch = fetchMock as typeof fetch;

    render(
      <ToastProvider>
        <MediaSetsView ontology={mockOntology} session={mockSession} />
      </ToastProvider>,
    );

    await waitFor(() => expect(screen.getByTestId("media-extraction-pipelines-panel")).toBeTruthy());
    await waitFor(() => expect(screen.getByText("auto-intake")).toBeTruthy());
    expect(screen.getByText("最低置信度 95%")).toBeTruthy();
    expect(screen.getByText(/溯源附件 att-12345678/)).toBeTruthy();
  });
});
