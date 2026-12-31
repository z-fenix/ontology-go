import { fireEvent, render, screen, waitFor } from "@testing-library/react";
import { describe, expect, it, vi } from "vitest";
import "./i18n";
import * as api from "./api";
import { GovernedExportModal } from "./components/GovernedExportModal";
import { NL2QueryBar } from "./components/NL2QueryBar";
import { QuiverCorrelateCardView } from "./components/QuiverCorrelateAndOverlayPanel";
import { VertexGraphAnalyticsBar } from "./components/VertexGraphAnalyticsBar";
import { ToastProvider } from "./design-system";
import type { CompiledOntology } from "./types";

const mockSession: api.SessionConfig = {
  ontology: "supply_net",
  actor: "alice",
  groups: "ops",
  token: "",
  scenarioId: "",
};

const mockOntology: CompiledOntology = {
  apiName: "supply_net",
  displayName: "Supply Net",
  version: 1,
  objectTypes: {
    Hub: {
      apiName: "Hub",
      displayName: "Hub",
      primaryKey: "id",
      titleProperty: "name",
      propertyOrder: ["id", "name"],
      properties: {
        id: { apiName: "id", type: { base: "string" }, required: true },
        name: { apiName: "name", type: { base: "string" }, required: true },
      },
    },
  },
  linkTypes: {
    route: {
      apiName: "route",
      displayName: "Route",
      from: { objectType: "Hub", apiName: "outbound", cardinality: "MANY" },
      to: { objectType: "Hub", apiName: "inbound", cardinality: "MANY" },
    },
  },
  actionTypes: {},
  interfaceTypes: {},
  sharedProperties: {},
  valueTypes: {},
};

describe("Edge Semantics, Weighted Graph, Multi-Hop NL2Query, Time-Series Units & Parquet Export", () => {
  it("renders multi-hop traversal chips and edge filters in NL2QueryBar and applies ObjectSet AST", async () => {
    const nlSpy = vi.spyOn(api, "nl2query").mockResolvedValueOnce({
      ontology: "supply_net",
      objectType: "Engineer",
      mode: "deterministic",
      explanation: "2-hop traversal from Aircraft to Engineer",
      chips: [
        { id: "chip_1", field: "status", fieldLabel: "Status", op: "eq", value: "MAINTENANCE", summary: "Status eq MAINTENANCE" },
      ],
      hops: [
        {
          id: "hop_1",
          link: "workOrders",
          linkLabel: "Work Orders",
          targetType: "WorkOrder",
          targetLabel: "Work Order",
          summary: "Work Orders -> Work Order",
        },
        {
          id: "hop_2",
          link: "assignedEngineers",
          linkLabel: "Assignments",
          targetType: "Engineer",
          targetLabel: "Engineer",
          edgeChips: [
            { id: "chip_2", field: "role", fieldLabel: "Role", op: "eq", value: "LEAD", summary: "Role eq LEAD" },
          ],
          summary: "Assignments [Role eq LEAD] -> Engineer",
        },
      ],
      objectSet: {
        searchAround: {
          from: { base: { objectType: "Aircraft" } },
          link: "workOrders",
        },
      },
    });
    const onApply = vi.fn();

    render(
      <NL2QueryBar
        session={mockSession}
        interfaces={["FleetAsset"]}
        onApply={onApply}
      />,
    );

    expect(screen.getByTestId("nl2query-interface-select")).toBeTruthy();
    fireEvent.change(screen.getByTestId("nl2query-input"), {
      target: { value: "MAINTENANCE aircraft lead engineers" },
    });
    fireEvent.click(screen.getByTestId("nl2query-translate-btn"));

    await waitFor(() => {
      expect(screen.getByTestId("nl2query-hops-list")).toBeTruthy();
    });
    expect(screen.getByTestId("nl2query-hop-assignedEngineers")).toBeTruthy();
    expect(screen.getByTestId("nl2query-edge-chip-role")).toBeTruthy();

    fireEvent.click(screen.getByTestId("nl2query-apply-btn"));
    expect(onApply).toHaveBeenCalledTimes(1);
    expect(onApply.mock.calls[0][3]).toEqual({
      searchAround: {
        from: { base: { objectType: "Aircraft" } },
        link: "workOrders",
      },
    });
    nlSpy.mockRestore();
  });

  it("supports Apache Parquet format selection with Footer watermark hint in GovernedExportModal", async () => {
    const expSpy = vi.spyOn(api, "exportObjectSetFile").mockResolvedValueOnce({
      mode: "DOWNLOADED",
      blob: new Blob(["PAR1"]),
      filename: "supply_net_iface_asset_exp_1.parquet",
      watermark: "actor=alice | org=default | exportId=exp_1",
      exportId: "exp_1",
      rowCount: 2,
    });
    const createUrlSpy = vi.spyOn(URL, "createObjectURL").mockReturnValue("blob:mock");
    const revokeUrlSpy = vi.spyOn(URL, "revokeObjectURL").mockImplementation(() => {});

    render(
      <ToastProvider>
        <GovernedExportModal
          open
          onClose={() => {}}
          session={mockSession}
          objectSet={{ base: { interfaceType: "Asset" } }}
          targetLabel="@Asset"
        />
      </ToastProvider>,
    );

    fireEvent.change(screen.getByTestId("governed-export-format"), { target: { value: "parquet" } });
    expect(screen.getByTestId("governed-export-parquet-hint")).toBeTruthy();

    fireEvent.change(screen.getByTestId("governed-export-justification"), {
      target: { value: "Quarterly fleet parquet verification" },
    });
    fireEvent.click(screen.getByTestId("governed-export-submit"));

    await waitFor(() => {
      expect(expSpy).toHaveBeenCalledWith(
        mockSession,
        expect.objectContaining({
          format: "parquet",
          objectSet: { base: { interfaceType: "Asset" } },
        }),
      );
    });
    expSpy.mockRestore();
    createUrlSpy.mockRestore();
    revokeUrlSpy.mockRestore();
  });

  it("passes weightProperty to weighted Dijkstra shortestPath and renders totalWeight badge", async () => {
    const spSpy = vi.spyOn(api, "findGraphShortestPath").mockResolvedValueOnce({
      found: true,
      hops: 2,
      totalWeight: 5.5,
      visitedCount: 3,
      ontologyVersion: 1,
      path: [
        { objectType: "Hub", pk: "A", title: "Hub-A" },
        { objectType: "Hub", pk: "B", title: "Hub-B" },
        { objectType: "Hub", pk: "C", title: "Hub-C" },
      ],
      edges: [
        { fromObjectType: "Hub", fromPk: "A", toObjectType: "Hub", toPk: "B", linkType: "route", navName: "outbound", weight: 2.0 },
        { fromObjectType: "Hub", fromPk: "B", toObjectType: "Hub", toPk: "C", linkType: "route", navName: "outbound", weight: 3.5 },
      ],
    });

    render(
      <ToastProvider>
        <VertexGraphAnalyticsBar
          ontology={mockOntology}
          session={mockSession}
          graphObjects={{}}
          graphEdges={[]}
          onLoadPathToCanvas={() => {}}
          onRestoreGraphView={() => {}}
        />
      </ToastProvider>,
    );

    fireEvent.click(screen.getByTestId("vertex-analytics-tab-path"));
    fireEvent.change(screen.getByTestId("vertex-path-from-pk"), { target: { value: "A" } });
    fireEvent.change(screen.getByTestId("vertex-path-to-pk"), { target: { value: "C" } });
    fireEvent.change(screen.getByTestId("vertex-path-weight-property"), { target: { value: "transitCost" } });
    fireEvent.click(screen.getByTestId("vertex-path-run-btn"));

    await waitFor(() => {
      expect(screen.getByTestId("vertex-path-total-weight")).toBeTruthy();
    });
    expect(spSpy).toHaveBeenCalledWith(
      mockSession,
      expect.objectContaining({ weightProperty: "transitCost" }),
    );
    spSpy.mockRestore();
  });

  it("displays physical unit auto-alignment metadata badge in QuiverCorrelateCardView", () => {
    render(
      <QuiverCorrelateCardView
        cardId="c1"
        result={{
          ontologyVersion: 1,
          interval: "1h",
          stepIntervalSeconds: 3600,
          alignedPointCount: 12,
          maxLagSteps: 2,
          leftUnit: "C",
          rightUnit: "F",
          dimension: "temperature",
          unitConverted: true,
          bestPearsonLag: 0,
          bestPearson: 0.999,
          bestSpearmanLag: 0,
          bestSpearman: 0.998,
          lags: [
            { lagSteps: 0, lagOffsetSeconds: 0, overlapCount: 12, pearson: 0.999, spearman: 0.998 },
          ],
        }}
      />,
    );

    const badge = screen.getByTestId("quiver-correlate-unit-badge");
    expect(badge.textContent).toContain("C");
    expect(badge.textContent).toContain("F");
    expect(badge.textContent).toContain("temperature");
  });
});
