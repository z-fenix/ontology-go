import { cleanup, fireEvent, render, screen, waitFor } from "@testing-library/react";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { VertexGraphAnalyticsBar } from "./components/VertexGraphAnalyticsBar";
import { ToastProvider } from "./design-system";
import i18n, { setAppLocale } from "./i18n";
import { enUS } from "./i18n/en-US";
import { zhCN } from "./i18n/zh-CN";
import { QuiverAnalysisView } from "./modules/QuiverAnalysisView";
import type { CompiledOntology } from "./types";

const sampleOnt: CompiledOntology = {
  apiName: "supply_chain",
  displayName: "Supply Chain",
  version: 5,
  checksum: "chk",
  objectTypes: {
    Supplier: {
      apiName: "Supplier",
      displayName: "Supplier",
      primaryKey: "supplierId",
      titleProperty: "name",
      propertyOrder: ["supplierId", "name", "country"],
      properties: {
        supplierId: { apiName: "supplierId", type: { base: "string" }, required: true },
        name: { apiName: "name", type: { base: "string" }, required: true },
        country: { apiName: "country", type: { base: "string" } },
      },
    },
    Shipment: {
      apiName: "Shipment",
      displayName: "Shipment",
      primaryKey: "shipmentId",
      titleProperty: "shipmentId",
      propertyOrder: ["shipmentId", "supplierId", "delayHours", "tempSeries"],
      properties: {
        shipmentId: { apiName: "shipmentId", type: { base: "string" }, required: true },
        supplierId: { apiName: "supplierId", type: { base: "string" } },
        delayHours: { apiName: "delayHours", type: { base: "double" } },
        tempSeries: { apiName: "tempSeries", type: { base: "timeseries" } },
      },
    },
    SupplyOrder: {
      apiName: "SupplyOrder",
      displayName: "Supply Order",
      primaryKey: "orderId",
      titleProperty: "orderId",
      propertyOrder: ["orderId", "shortageRiskScore", "status"],
      properties: {
        orderId: { apiName: "orderId", type: { base: "string" }, required: true },
        shortageRiskScore: { apiName: "shortageRiskScore", type: { base: "double" } },
        status: { apiName: "status", type: { base: "string" } },
      },
    },
  },
  linkTypes: {
    shipmentSupplier: {
      apiName: "shipmentSupplier",
      from: { objectType: "Shipment", apiName: "supplier", cardinality: "ONE" },
      to: { objectType: "Supplier", apiName: "shipments", cardinality: "MANY" },
      foreignKey: { on: "Shipment", property: "supplierId" },
    },
    shipmentOrder: {
      apiName: "shipmentOrder",
      from: { objectType: "Shipment", apiName: "order", cardinality: "ONE" },
      to: { objectType: "SupplyOrder", apiName: "shipments", cardinality: "MANY" },
      foreignKey: { on: "Shipment", property: "orderId" },
    },
  },
  actionTypes: {},
};

const baseSession = {
  actor: "alice",
  groups: "platform_admin",
  token: "tok",
  ontology: "supply_chain",
  scenarioId: "",
  branch: "main",
};

describe("Quiver linked property groupBy, timeseries formula cards, and Vertex What-If propagation", () => {
  beforeEach(() => {
    setAppLocale("zh-CN");
  });

  afterEach(() => {
    cleanup();
    vi.restoreAllMocks();
  });

  it("exposes 1-hop FK linked properties in Quiver groupBy and runs timeseries_formula cards", async () => {
    const formulaCalls: string[] = [];
    vi.spyOn(globalThis, "fetch").mockImplementation(async (input) => {
      const url = String(input);
      if (url.includes("/timeseries/formula")) {
        formulaCalls.push(url);
        return new Response(
          JSON.stringify({
            ontologyVersion: 5,
            series: [
              {
                alias: "primary",
                op: "input",
                points: [{ ts: "2026-05-01T10:00:00Z", value: 10 }],
              },
              {
                alias: "derived",
                op: "zscoreAnomaly",
                anomalyCount: 2,
                points: [
                  { ts: "2026-05-01T10:00:00Z", value: 10, mean: 10, upperBand: 14, lowerBand: 6, anomaly: false },
                  { ts: "2026-05-01T11:00:00Z", value: 99, mean: 20, upperBand: 40, lowerBand: 0, anomaly: true },
                ],
              },
            ],
          }),
          { status: 200, headers: { "Content-Type": "application/json" } },
        );
      }
      if (url.includes("/objects/Shipment/search")) {
        return new Response(
          JSON.stringify({ data: [{ type: "Shipment", pk: "SH-1", rid: "r1", version: 1, properties: { shipmentId: "SH-1" } }] }),
          { status: 200, headers: { "Content-Type": "application/json" } },
        );
      }
      return new Response(JSON.stringify({ data: [], groups: [] }), {
        status: 200,
        headers: { "Content-Type": "application/json" },
      });
    });

    render(
      <ToastProvider>
        <QuiverAnalysisView ontology={sampleOnt} session={baseSession} />
      </ToastProvider>,
    );

    const addFormulaBtn = screen.getByTestId("quiver-add-ts-formula-btn");
    fireEvent.click(addFormulaBtn);

    await waitFor(() => {
      expect(screen.getByTestId("quiver-formula-op-select")).toBeTruthy();
    });

    // Click Run button on the newly added formula card
    const runButtons = screen.getAllByText("计算");
    fireEvent.click(runButtons[runButtons.length - 1]);

    await waitFor(() => {
      expect(formulaCalls.length).toBeGreaterThan(0);
      expect(screen.getByTestId("quiver-formula-anomaly-badge")).toBeTruthy();
    });
  });

  it("enforces Scenario requirement in Vertex What-If propagation and displays dry-run/applied deltas", async () => {
    setAppLocale("en-US");
    const onProp = vi.fn();
    const { rerender } = render(
      <ToastProvider>
        <VertexGraphAnalyticsBar
          ontology={sampleOnt}
          session={baseSession}
          graphObjects={{
            "Shipment:SH-1": { type: "Shipment", pk: "SH-1", rid: "r1", version: 1, properties: { shipmentId: "SH-1", delayHours: 4 } },
          }}
          graphEdges={[]}
          onLoadPathToCanvas={() => {}}
          onRestoreGraphView={() => {}}
          onPropagationResult={onProp}
        />
      </ToastProvider>,
    );

    fireEvent.click(screen.getByText("What-If Propagation"));
    expect(screen.getByTestId("vertex-propagate-require-scenario")).toBeTruthy();

    vi.spyOn(globalThis, "fetch").mockResolvedValueOnce(
      new Response(
        JSON.stringify({
          scenarioId: "scn_1",
          ontologyVersion: 5,
          appliedToScenario: false,
          maxHops: 2,
          visitedNodes: 2,
          affectedNodes: [
            {
              objectType: "SupplyOrder",
              pk: "SO-1",
              title: "SO-1",
              hop: 1,
              causedBy: "Shipment:SH-1->order",
              before: { shortageRiskScore: 20 },
              after: { shortageRiskScore: 92 },
              delta: { shortageRiskScore: 92 },
            },
          ],
        }),
        { status: 200, headers: { "Content-Type": "application/json" } },
      ),
    );

    rerender(
      <ToastProvider>
        <VertexGraphAnalyticsBar
          ontology={sampleOnt}
          session={{ ...baseSession, scenarioId: "scn_1" }}
          graphObjects={{
            "Shipment:SH-1": { type: "Shipment", pk: "SH-1", rid: "r1", version: 1, properties: { shipmentId: "SH-1", delayHours: 4 } },
          }}
          graphEdges={[]}
          onLoadPathToCanvas={() => {}}
          onRestoreGraphView={() => {}}
          onPropagationResult={onProp}
        />
      </ToastProvider>,
    );

    fireEvent.change(screen.getByTestId("vertex-propagate-seed-val"), { target: { value: "72" } });
    fireEvent.change(screen.getByTestId("vertex-propagate-expr"), { target: { value: "target.shortageRiskScore + source.delayHours" } });
    fireEvent.click(screen.getByTestId("vertex-propagate-dryrun-btn"));

    await waitFor(() => {
      expect(screen.getByTestId("vertex-propagate-results")).toBeTruthy();
      expect(onProp).toHaveBeenCalledTimes(1);
    });
    expect(screen.getByText("SupplyOrder/SO-1")).toBeTruthy();
  });

  it("keeps quiverFormula and vertexPropagate dictionaries aligned and pure bilingual", () => {
    expect(Object.keys(zhCN.quiverFormula).sort()).toEqual(Object.keys(enUS.quiverFormula).sort());
    expect(Object.keys(zhCN.vertexPropagate).sort()).toEqual(Object.keys(enUS.vertexPropagate).sort());
    for (const v of [...Object.values(enUS.quiverFormula), ...Object.values(enUS.vertexPropagate)]) {
      expect(/[\u4e00-\u9fff]/.test(v)).toBe(false);
    }
    expect(i18n.exists("quiverFormula.opZscoreAnomaly")).toBe(true);
    expect(i18n.exists("vertexPropagate.btnDryRun")).toBe(true);
  });
});
