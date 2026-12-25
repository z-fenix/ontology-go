import { cleanup, fireEvent, render, screen, waitFor } from "@testing-library/react";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import i18n from "./i18n";
import { GovernanceLineageHealthPanel } from "./components/GovernanceLineageHealthPanel";
import type { CompiledOntology } from "./types";

const mockOntology: CompiledOntology = {
  apiName: "supply_chain",
  displayName: "Supply Chain Control Tower",
  version: 9,
  objectTypes: {
    InventoryPosition: {
      apiName: "InventoryPosition",
      displayName: "Warehouse Stock",
      primaryKey: "positionId",
      titleProperty: "positionId",
      properties: {
        positionId: { apiName: "positionId", type: { base: "string" }, required: true },
        onHandQty: { apiName: "onHandQty", type: { base: "integer" }, required: true },
      },
      propertyOrder: ["positionId", "onHandQty"],
    },
  },
  linkTypes: {},
  actionTypes: {},
  interfaceTypes: {},
  functionTypes: {},
  valueTypes: {},
  codeRules: {},
  objectViews: {},
  workshopApps: {},
  automations: {},
  agentTypes: {},
  writebackSinks: {},
};

const mockSession = {
  ontology: "supply_chain",
  actor: "alice",
  groups: "sys_admin",
  token: "test-token",
  scenarioId: "",
  orgId: "default",
};

describe("7-layer property lineage, schema drift & data health circuit-breaker UI", () => {
  beforeEach(async () => {
    await i18n.changeLanguage("zh-CN");
  });

  afterEach(() => {
    cleanup();
    vi.restoreAllMocks();
  });

  it("toggles granularity between property/column and asset and runs single-node blast radius", async () => {
    const fetchMock = vi.fn(async (input: RequestInfo | URL, init?: RequestInit) => {
      const url = String(input);
      if (url.includes("/lineage") && url.includes("granularity=asset")) {
        return new Response(
          JSON.stringify({
            ontology: "supply_chain",
            version: 9,
            scope: "full",
            granularity: "asset",
            nodes: [
              { id: "conn:erp_db", kind: "CONNECTOR", layer: 1, label: "erp_db" },
              { id: "ot:InventoryPosition", kind: "OBJECT_TYPE", layer: 4, label: "InventoryPosition" },
            ],
            edges: [{ from: "conn:erp_db", to: "ot:InventoryPosition", relation: "PROVIDES_SOURCE" }],
          }),
          { status: 200, headers: { "Content-Type": "application/json" } },
        );
      }
      if (url.includes("/lineage")) {
        return new Response(
          JSON.stringify({
            ontology: "supply_chain",
            version: 9,
            scope: "full",
            granularity: "property",
            nodes: [
              { id: "column:erp_db.public.sc_inv.on_hand_qty", kind: "DATASOURCE_COLUMN", layer: 1, label: "erp_db.public.sc_inv.on_hand_qty" },
              { id: "pipecol:inv_pipe.drv1.on_hand_qty", kind: "PIPELINE_COLUMN", layer: 2, label: "inv_pipe.drv1.on_hand_qty" },
              { id: "dscol:gold_inv.on_hand_qty", kind: "DATASET_COLUMN", layer: 3, label: "gold_inv.on_hand_qty" },
              { id: "prop:InventoryPosition.onHandQty", kind: "PROPERTY", layer: 4, label: "InventoryPosition.onHandQty" },
              { id: "actionWrite:reallocate.InventoryPosition.onHandQty", kind: "ACTION_WRITE", layer: 5, label: "reallocate -> InventoryPosition.onHandQty" },
              { id: "report:rep_exec_1", kind: "LIVE_REPORT", layer: 6, label: "Executive Stock Briefing" },
              { id: "sdk_app:erp_sync_sdk", kind: "SDK_APPLICATION", layer: 7, label: "ERP Sync SDK" },
            ],
            edges: [
              { from: "column:erp_db.public.sc_inv.on_hand_qty", to: "pipecol:inv_pipe.drv1.on_hand_qty", relation: "SOURCE_READS_COLUMN" },
              { from: "prop:InventoryPosition.onHandQty", to: "report:rep_exec_1", relation: "REPORT_DISPLAYS_PROP" },
            ],
          }),
          { status: 200, headers: { "Content-Type": "application/json" } },
        );
      }
      if (url.includes("/impact") && init?.method === "POST") {
        return new Response(
          JSON.stringify({
            ontology: "supply_chain",
            fromVersion: 9,
            riskLevel: "HIGH",
            breakingCount: 0,
            changes: [],
            seedNodes: ["prop:InventoryPosition.onHandQty"],
            impacted: [
              {
                node: { id: "report:rep_exec_1", kind: "LIVE_REPORT", layer: 6, label: "Executive Stock Briefing" },
                depth: 1,
                via: ["prop:InventoryPosition.onHandQty", "report:rep_exec_1"],
                sourcePath: "prop:InventoryPosition.onHandQty",
              },
            ],
            impactedByKind: { LIVE_REPORT: ["Executive Stock Briefing"] },
            subgraph: { nodes: [], edges: [] },
          }),
          { status: 200, headers: { "Content-Type": "application/json" } },
        );
      }
      return new Response("{}", { status: 404 });
    });
    vi.stubGlobal("fetch", fetchMock);

    render(<GovernanceLineageHealthPanel mode="lineage" ontology={mockOntology} session={mockSession} />);

    await waitFor(() => {
      expect(screen.getByText("inv_pipe.drv1.on_hand_qty")).toBeTruthy();
      expect(screen.getByText("gold_inv.on_hand_qty")).toBeTruthy();
      expect(screen.getByText("Executive Stock Briefing")).toBeTruthy();
    });

    // Focus property node and run single-node blast radius via POST /impact.
    fireEvent.change(screen.getByTestId("lineage-node-select"), {
      target: { value: "prop:InventoryPosition.onHandQty" },
    });
    await waitFor(() => {
      expect(screen.getByTestId("lineage-impact-btn").textContent).toContain("聚焦节点爆炸半径");
    });
    fireEvent.click(screen.getByTestId("lineage-impact-btn"));
    await waitFor(() => {
      expect(screen.getByTestId("lineage-impact-report")).toBeTruthy();
      expect(screen.getByText(/聚焦字段 \/ 节点下游爆炸半径/)).toBeTruthy();
    });

    // Toggle to Coarse Asset granularity.
    fireEvent.click(screen.getByText("资产级聚合"));
    await waitFor(() => {
      expect(fetchMock.mock.calls.some(([u]) => String(u).includes("granularity=asset"))).toBe(true);
    });
  });

  it("renders open BLOCK_DOWNSTREAM circuit breaker and submits audited single-use override in en-US", async () => {
    await i18n.changeLanguage("en-US");
    let overridePosted = false;
    const fetchMock = vi.fn(async (input: RequestInfo | URL, init?: RequestInit) => {
      const url = String(input);
      if (url.includes("/health/circuit-override") && init?.method === "POST") {
        overridePosted = true;
        return new Response(
          JSON.stringify({
            override: {
              id: "hcov_demo_1",
              ontology: "supply_chain",
              objectType: "InventoryPosition",
              justification: "Month-end close verified with ERP inventory owner",
              overriddenBy: "alice",
              expiresAt: "2026-12-25T10:00:00Z",
              createdAt: "2026-12-25T09:00:00Z",
            },
            checkpointId: "ckev_demo_1",
            reopenedEvents: 1,
          }),
          { status: 201, headers: { "Content-Type": "application/json" } },
        );
      }
      if (url.includes("/health")) {
        return new Response(
          JSON.stringify({
            ontology: "supply_chain",
            orgId: "default",
            overallStatus: "UNHEALTHY",
            circuitOpen: true,
            evaluatedAt: "2026-12-25T09:00:00Z",
            totalChecks: 2,
            healthyCount: 1,
            warningCount: 0,
            unhealthyCount: 1,
            objects: [
              {
                objectType: "InventoryPosition",
                displayName: "Warehouse Stock",
                status: "UNHEALTHY",
                circuitOpen: true,
                healthyCount: 1,
                warningCount: 0,
                unhealthyCount: 1,
                checks: [
                  {
                    orgId: "default",
                    ontology: "supply_chain",
                    objectType: "InventoryPosition",
                    checkName: "volumeDrift",
                    checkKind: "VOLUME_DRIFT",
                    status: "HEALTHY",
                    severity: "WARNING",
                    onFailure: "ALERT_ONLY",
                    circuitOpen: false,
                    message: "row volume within baseline",
                    sampleCount: 12,
                    checkedAt: "2026-12-25T09:00:00Z",
                  },
                  {
                    orgId: "default",
                    ontology: "supply_chain",
                    objectType: "InventoryPosition",
                    checkName: "numericBounds:onHandQty",
                    checkKind: "NUMERIC_BOUNDS",
                    status: "UNHEALTHY",
                    severity: "CRITICAL",
                    onFailure: "BLOCK_DOWNSTREAM",
                    circuitOpen: true,
                    message: "InventoryPosition.onHandQty outlier ratio 8.33% exceeds 0.00%",
                    sampleCount: 12,
                    checkedAt: "2026-12-25T09:00:00Z",
                  },
                ],
              },
            ],
            alerts: [],
            activeOverrides: overridePosted
              ? [
                  {
                    id: "hcov_demo_1",
                    ontology: "supply_chain",
                    objectType: "InventoryPosition",
                    justification: "Month-end close verified with ERP inventory owner",
                    overriddenBy: "alice",
                    expiresAt: "2026-12-25T10:00:00Z",
                    createdAt: "2026-12-25T09:00:00Z",
                  },
                ]
              : [],
          }),
          { status: 200, headers: { "Content-Type": "application/json" } },
        );
      }
      return new Response("{}", { status: 404 });
    });
    vi.stubGlobal("fetch", fetchMock);

    render(<GovernanceLineageHealthPanel mode="health" ontology={mockOntology} session={mockSession} />);

    await waitFor(() => {
      expect(screen.getByTestId("health-circuit-open-badge")).toBeTruthy();
      expect(screen.getByText("Block Downstream")).toBeTruthy();
    });

    fireEvent.click(screen.getByTestId("health-circuit-override-btn"));
    await waitFor(() => {
      expect(screen.getByTestId("health-circuit-override-modal")).toBeTruthy();
    });

    fireEvent.change(screen.getByTestId("health-override-justification-input"), {
      target: { value: "Month-end close verified with ERP inventory owner" },
    });
    fireEvent.click(screen.getByTestId("health-override-submit-btn"));

    await waitFor(() => {
      expect(overridePosted).toBe(true);
      expect(screen.getByText(/Granted single-use override hcov_demo_1/)).toBeTruthy();
    });
  });
});
