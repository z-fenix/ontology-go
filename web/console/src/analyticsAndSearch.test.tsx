import { fireEvent, render, screen, waitFor } from "@testing-library/react";
import { describe, expect, it, vi } from "vitest";
import { ToastProvider } from "./design-system";
import i18n from "./i18n";
import { enUS } from "./i18n/en-US";
import { zhCN } from "./i18n/zh-CN";
import { ObjectExplorerView } from "./modules/ObjectExplorerView";
import { QuiverAnalysisView } from "./modules/QuiverAnalysisView";
import type { CompiledOntology } from "./types";

const mockSession = {
  ontology: "mro",
  scenarioId: "",
  actor: "alice",
  groups: "sys_admin",
  token: "test-jwt",
  orgId: "default",
};

const mockOntology: CompiledOntology = {
  apiName: "mro",
  displayName: "MRO",
  version: 5,
  objectTypes: {
    WorkOrder: {
      apiName: "WorkOrder",
      displayName: "工单",
      i18n: { "zh-CN": { displayName: "工单" }, "en-US": { displayName: "Work Order" } },
      primaryKey: "workOrderId",
      titleProperty: "summary",
      search: { enabled: true, textFields: ["summary"] },
      propertyOrder: ["workOrderId", "summary", "status", "priority", "dueAt", "estimatedCost"],
      properties: {
        workOrderId: { apiName: "workOrderId", type: { base: "string" }, required: true },
        summary: {
          apiName: "summary",
          type: { base: "string" },
          i18n: { "zh-CN": { displayName: "摘要" }, "en-US": { displayName: "Summary" } },
        },
        status: {
          apiName: "status",
          type: { base: "string" },
          constraints: { enum: ["OPEN", "DONE"] },
          i18n: { "zh-CN": { displayName: "状态" }, "en-US": { displayName: "Status" } },
        },
        priority: {
          apiName: "priority",
          type: { base: "integer" },
          i18n: { "zh-CN": { displayName: "优先级" }, "en-US": { displayName: "Priority" } },
        },
        dueAt: {
          apiName: "dueAt",
          type: { base: "timestamp" },
          i18n: { "zh-CN": { displayName: "截止时间" }, "en-US": { displayName: "Due At" } },
        },
        estimatedCost: {
          apiName: "estimatedCost",
          type: { base: "double" },
          sensitivity: "CONFIDENTIAL",
          i18n: { "zh-CN": { displayName: "预估费用" }, "en-US": { displayName: "Estimated Cost" } },
        },
      },
    },
  },
  interfaceTypes: {},
  linkTypes: {},
  actionTypes: {},
  functionTypes: {},
  valueTypes: {},
};

function jsonResp(body: unknown, status = 200): Response {
  return new Response(JSON.stringify(body), {
    status,
    headers: { "Content-Type": "application/json" },
  });
}

describe("Analytics & Search i18n symmetry", () => {
  it("keeps explorer, quiver, and search/rerank error keys 100% symmetric with zero CJK in en-US", () => {
    const zhExplorer = Object.keys(zhCN.explorer).sort();
    const enExplorer = Object.keys(enUS.explorer).sort();
    expect(enExplorer).toEqual(zhExplorer);

    const zhQuiver = Object.keys(zhCN.quiver).sort();
    const enQuiver = Object.keys(enUS.quiver).sort();
    expect(enQuiver).toEqual(zhQuiver);

    expect(zhCN.errors.RERANK_NOT_CONFIGURED).toBeTruthy();
    expect(enUS.errors.RERANK_NOT_CONFIGURED).toBeTruthy();
    expect(zhCN.errors.INVALID_PAGE_TOKEN).toBeTruthy();
    expect(enUS.errors.INVALID_PAGE_TOKEN).toBeTruthy();

    const cjk = /[\u4e00-\u9fff]/;
    for (const [k, v] of Object.entries(enUS.explorer)) {
      expect(cjk.test(String(v)), `CJK found in enUS.explorer.${k}: ${v}`).toBe(false);
    }
    for (const [k, v] of Object.entries(enUS.quiver)) {
      expect(cjk.test(String(v)), `CJK found in enUS.quiver.${k}: ${v}`).toBe(false);
    }
    expect(cjk.test(enUS.errors.RERANK_NOT_CONFIGURED)).toBe(false);
    expect(cjk.test(enUS.errors.RERANK_FAILED)).toBe(false);
    expect(cjk.test(enUS.errors.INVALID_PAGE_TOKEN)).toBe(false);
  });
});

describe("ObjectExplorerView facets, cursor pagination, and rerank fail-closed UI", () => {
  it("renders dynamic facets sidebar, loads next cursor page, and surfaces 503 RERANK_NOT_CONFIGURED", async () => {
    await i18n.changeLanguage("en-US");
    const searchBodies: Array<Record<string, unknown>> = [];
    const fetchMock = vi.spyOn(globalThis, "fetch").mockImplementation(async (input, init) => {
      const url = String(input);
      const body = init?.body ? (JSON.parse(String(init.body)) as Record<string, unknown>) : {};
      if (url.includes("/objects/WorkOrder/search/text")) {
        searchBodies.push(body);
        if (body.rerank) {
          return jsonResp(
            { errorCode: "RERANK_NOT_CONFIGURED", message: "reranker not configured" },
            503,
          );
        }
        if (body.pageToken === "s1.cursor2") {
          return jsonResp({
            data: [
              {
                type: "WorkOrder",
                pk: "WO-3",
                rid: "ri.object.3",
                version: 1,
                properties: { workOrderId: "WO-3", summary: "turbine hose", status: "DONE", priority: 2 },
                score: 0.7,
              },
            ],
            nextPageToken: "",
            totalCount: 3,
            facets: { status: [{ value: "OPEN", count: 2 }, { value: "DONE", count: 1 }] },
            ontologyVersion: 5,
          });
        }
        return jsonResp({
          data: [
            {
              type: "WorkOrder",
              pk: "WO-1",
              rid: "ri.object.1",
              version: 1,
              properties: { workOrderId: "WO-1", summary: "turbine pump", status: "OPEN", priority: 1 },
              score: 1.5,
            },
            {
              type: "WorkOrder",
              pk: "WO-2",
              rid: "ri.object.2",
              version: 1,
              properties: { workOrderId: "WO-2", summary: "turbine valve", status: "OPEN", priority: 2 },
              score: 1.2,
            },
          ],
          nextPageToken: "s1.cursor2",
          totalCount: 3,
          facets: { status: [{ value: "OPEN", count: 2 }, { value: "DONE", count: 1 }] },
          ontologyVersion: 5,
        });
      }
      if (url.includes("/objects/WorkOrder/search")) {
        return jsonResp({
          data: [
            {
              type: "WorkOrder",
              pk: "WO-1",
              rid: "ri.object.1",
              version: 1,
              properties: { workOrderId: "WO-1", summary: "turbine pump", status: "OPEN", priority: 1 },
            },
          ],
          ontologyVersion: 5,
        });
      }
      return jsonResp({ items: [], data: [], groups: [], ontologyVersion: 5 });
    });

    try {
      render(
        <ToastProvider>
          <ObjectExplorerView ontology={mockOntology} session={mockSession} initialObjectType="WorkOrder" />
        </ToastProvider>,
      );

      await waitFor(() => expect(screen.getByText("WO-1")).toBeTruthy());

      // Enter search keyword to trigger ranked text search with automatic non-confidential facets.
      const searchInput = screen.getByPlaceholderText(/Search Work Order/i);
      fireEvent.change(searchInput, { target: { value: "turbine" } });

      await waitFor(() => expect(screen.getByTestId("explorer-facets-sidebar")).toBeTruthy());
      expect(screen.getByText("Dynamic Facets")).toBeTruthy();
      expect(screen.getByTestId("explorer-next-page")).toBeTruthy();

      // Verify CONFIDENTIAL estimatedCost was NEVER auto-requested in facets.
      const firstTextBody = searchBodies[0];
      const requestedFacetFields = ((firstTextBody?.facets as Array<{ field: string }>) ?? []).map((f) => f.field);
      expect(requestedFacetFields).toContain("status");
      expect(requestedFacetFields).not.toContain("estimatedCost");

      // Click Load Next Page -> appends WO-3 using cursor pageToken.
      fireEvent.click(screen.getByTestId("explorer-next-page"));
      await waitFor(() => expect(screen.getByText("WO-3")).toBeTruthy());

      // Enable Rerank toggle -> receives 503 RERANK_NOT_CONFIGURED and shows translated English callout.
      const rerankCheckbox = screen.getByRole("checkbox");
      fireEvent.click(rerankCheckbox);
      await waitFor(() => expect(screen.getByText(/Reranker service is not configured/i)).toBeTruthy());
    } finally {
      fetchMock.mockRestore();
    }
  });
});

describe("QuiverAnalysisView advanced aggregations (countDistinct / percentiles / dateHistogram)", () => {
  it("exposes countDistinct, P95 percentile, and dateHistogram bucket controls and sends groupByBuckets", async () => {
    await i18n.changeLanguage("zh-CN");
    const aggBodies: Array<Record<string, unknown>> = [];
    const fetchMock = vi.spyOn(globalThis, "fetch").mockImplementation(async (input, init) => {
      const url = String(input);
      const body = init?.body ? (JSON.parse(String(init.body)) as Record<string, unknown>) : {};
      if (url.includes("/quiver/boards")) {
        return jsonResp({ boards: [] });
      }
      if (url.includes("/objectSets/aggregate")) {
        aggBodies.push(body);
        return jsonResp({
          groups: [{ group: { dueAt: "2026-12-22T00:00:00" }, metrics: { value: 95.5 } }],
          truncated: false,
          ontologyVersion: 5,
        });
      }
      if (url.includes("/objectSets/search")) {
        return jsonResp({ data: [], ontologyVersion: 5 });
      }
      return jsonResp({ data: [], groups: [], ontologyVersion: 5 });
    });

    try {
      render(
        <ToastProvider>
          <QuiverAnalysisView ontology={mockOntology} session={mockSession} />
        </ToastProvider>,
      );

      await waitFor(() => expect(screen.getByText("时间分桶")).toBeTruthy());
      expect(screen.getByText("去重计数")).toBeTruthy();
      expect(screen.getByText("P95 分位")).toBeTruthy();

      // Switch aggregate card groupBy to dueAt (timestamp) and metricOp to p95.
      const groupBySelect = screen.getByTestId("quiver-agg-groupby") as HTMLSelectElement;
      const metricOpSelect = screen.getByTestId("quiver-agg-metric-op") as HTMLSelectElement;

      fireEvent.change(groupBySelect, { target: { value: "dueAt" } });
      fireEvent.change(metricOpSelect, { target: { value: "p95" } });

      // Click the toolbar "执行全部卡片" button to execute all cards including the updated aggregate card.
      fireEvent.click(screen.getByRole("button", { name: "执行全部卡片" }));

      await waitFor(() => {
        const matched = aggBodies.find(
          (b) =>
            Array.isArray(b.groupByBuckets) &&
            (b.groupByBuckets as Array<{ kind?: string; field?: string }>)[0]?.kind === "dateHistogram" &&
            (b.metrics as Array<{ op?: string }> | undefined)?.[0]?.op === "p95",
        );
        expect(matched).toBeTruthy();
      });
    } finally {
      fetchMock.mockRestore();
    }
  });
});
