import { cleanup, fireEvent, render, screen, waitFor } from "@testing-library/react";
import { afterEach, describe, expect, it, vi } from "vitest";
import * as api from "./api";
import { ProcessFlowDiagram } from "./components/ProcessFlowDiagram";
import {
  QuiverCorrelateCardView,
  QuiverEventsOverlayPanel,
} from "./components/QuiverCorrelateAndOverlayPanel";
import { VertexGraphAnalyticsBar } from "./components/VertexGraphAnalyticsBar";
import { ToastProvider } from "./design-system";
import i18n, { setAppLocale } from "./i18n";
import type { CompiledOntology, ObjectView, ProcessAnalyzeResponse } from "./types";

const mockOntology: CompiledOntology = {
  apiName: "mro",
  displayName: "MRO",
  version: 2,
  checksum: "sha256:test",
  objectTypes: {
    Aircraft: {
      apiName: "Aircraft",
      displayName: "Aircraft",
      primaryKey: "tailNumber",
      titleProperty: "tailNumber",
      propertyOrder: ["tailNumber", "status"],
      properties: {
        tailNumber: { apiName: "tailNumber", type: { base: "string" }, required: true },
        status: { apiName: "status", type: { base: "string" } },
      },
    },
    WorkOrder: {
      apiName: "WorkOrder",
      displayName: "Work Order",
      primaryKey: "id",
      titleProperty: "id",
      propertyOrder: ["id", "status", "region"],
      properties: {
        id: { apiName: "id", type: { base: "string" }, required: true },
        status: { apiName: "status", type: { base: "string" } },
        region: { apiName: "region", type: { base: "string" } },
      },
    },
  },
  linkTypes: {
    AircraftWorkOrder: {
      apiName: "AircraftWorkOrder",
      displayName: "Aircraft WorkOrder",
      from: { objectType: "Aircraft", apiName: "workOrders", cardinality: "MANY" },
      to: { objectType: "WorkOrder", apiName: "aircraft", cardinality: "ONE" },
    },
  },
  actionTypes: {},
};

const baseSession: api.SessionConfig = {
  ontology: "mro",
  actor: "alice",
  groups: "ops",
  token: "",
  scenarioId: "sc_cut_bridge",
};

const mockGraphObjects: Record<string, ObjectView> = {
  "Aircraft:A-1": {
    type: "Aircraft",
    pk: "A-1",
    rid: "ri.ontology.main.object.aircraft.A-1",
    version: 1,
    properties: { tailNumber: "A-1", status: "ACTIVE" },
  },
};

afterEach(() => {
  cleanup();
  vi.restoreAllMocks();
});

describe("Vertex Topology Analytics & Motif Patterns UI", () => {
  it("renders topology centrality metrics and Scenario componentSplitDelta in zh-CN & en-US", async () => {
    const spy = vi.spyOn(api, "analyzeGraphTopology").mockResolvedValue({
      ontologyVersion: 2,
      scenarioId: "sc_cut_bridge",
      algorithms: ["pagerank", "degree", "betweenness", "components"],
      nodeCount: 4,
      edgeCount: 2,
      componentCount: 2,
      baselineComponentCount: 1,
      componentSplitDelta: 1,
      removedNodes: [{ objectType: "Aircraft", pk: "BRIDGE" }],
      nodes: [
        {
          objectType: "Aircraft",
          pk: "A-1",
          title: "Tail A-1",
          hop: 0,
          inDegree: 1,
          outDegree: 1,
          totalDegree: 2,
          degreeDelta: -1,
          pageRank: 0.4215,
          betweenness: 0.75,
          componentId: 1,
          componentSize: 2,
        },
      ],
      components: [{ componentId: 1, size: 2, sampleNodes: [{ objectType: "Aircraft", pk: "A-1" }] }],
    });

    for (const loc of ["zh-CN", "en-US"] as const) {
      setAppLocale(loc);
      await i18n.changeLanguage(loc);
      const { unmount } = render(
        <ToastProvider>
          <VertexGraphAnalyticsBar
            ontology={mockOntology}
            session={baseSession}
            graphObjects={mockGraphObjects}
            graphEdges={[]}
            onLoadPathToCanvas={vi.fn()}
            onRestoreGraphView={vi.fn()}
          />
        </ToastProvider>,
      );

      fireEvent.click(screen.getByTestId("vertex-topology-tab"));
      expect(screen.getByTestId("vertex-topology-panel")).toBeTruthy();

      fireEvent.click(screen.getByTestId("vertex-topology-run-btn"));
      await waitFor(() => expect(screen.getByTestId("vertex-topology-split-delta")).toBeTruthy());

      expect(screen.getByTestId("vertex-topology-split-delta").textContent).toContain("+1");
      expect(screen.getByTestId("vertex-topology-table").textContent).toContain("0.4215");
      expect(spy).toHaveBeenCalled();
      unmount();
    }
  });

  it("matches typed motif patterns and loads matched path to Vertex canvas", async () => {
    setAppLocale("en-US");
    await i18n.changeLanguage("en-US");
    vi.spyOn(api, "matchGraphMotifs").mockResolvedValue({
      ontologyVersion: 2,
      matchCount: 1,
      exploredNodes: 5,
      exploredEdges: 4,
      paths: [
        {
          nodes: [
            { objectType: "Aircraft", pk: "A-1", title: "A-1" },
            { objectType: "WorkOrder", pk: "WO-9", title: "WO-9" },
          ],
          edges: [
            {
              fromObjectType: "Aircraft",
              fromPk: "A-1",
              toObjectType: "WorkOrder",
              toPk: "WO-9",
              linkType: "AircraftWorkOrder",
              navName: "workOrders",
            },
          ],
        },
      ],
    });
    const onLoadPath = vi.fn();

    render(
      <ToastProvider>
        <VertexGraphAnalyticsBar
          ontology={mockOntology}
          session={baseSession}
          graphObjects={mockGraphObjects}
          graphEdges={[]}
          onLoadPathToCanvas={onLoadPath}
          onRestoreGraphView={vi.fn()}
        />
      </ToastProvider>,
    );

    fireEvent.click(screen.getByTestId("vertex-motifs-tab"));
    expect(screen.getByTestId("vertex-motifs-panel")).toBeTruthy();

    fireEvent.click(screen.getByTestId("vertex-motif-run-btn"));
    await waitFor(() => expect(screen.getByTestId("vertex-motif-match-0")).toBeTruthy());

    fireEvent.click(screen.getByTestId("vertex-motif-load-0"));
    expect(onLoadPath).toHaveBeenCalledTimes(1);
    expect(onLoadPath.mock.calls[0][0].path).toHaveLength(2);
  });
});

describe("Interlinked Process Funnel & Root-Cause Lift Ratio UI", () => {
  it("renders multi-object stage funnel and Lift Ratio attribution rankings", async () => {
    setAppLocale("zh-CN");
    await i18n.changeLanguage("zh-CN");
    const mockProcess: ProcessAnalyzeResponse = {
      objectType: "Aircraft",
      stateProperty: "status",
      from: "2026-01-01T00:00:00Z",
      to: "2026-04-01T00:00:00Z",
      slaThresholdSeconds: 3600,
      ontologyVersion: 2,
      visibility: "none",
      nodes: [
        {
          state: "Aircraft:OPEN",
          enteredCount: 10,
          currentWipCount: 2,
          avgDwellSeconds: 1200,
          p50DwellSeconds: 1000,
          p90DwellSeconds: 2000,
          p95DwellSeconds: 2400,
          slaBreachCount: 0,
          slaBreachRate: 0,
          isTerminal: false,
        },
        {
          state: "WorkOrder:CLOSED",
          enteredCount: 8,
          currentWipCount: 0,
          avgDwellSeconds: 4800,
          p50DwellSeconds: 4200,
          p90DwellSeconds: 7000,
          p95DwellSeconds: 8000,
          slaBreachCount: 4,
          slaBreachRate: 0.5,
          isTerminal: true,
        },
      ],
      edges: [
        {
          fromState: "Aircraft:OPEN",
          toState: "WorkOrder:CLOSED",
          count: 8,
          ratio: 0.8,
          medianTransitionSeconds: 1500,
          isRework: false,
          isCrossObject: true,
        },
      ],
      topVariants: [
        {
          path: ["Aircraft:OPEN", "WorkOrder:CLOSED"],
          caseCount: 8,
          share: 0.8,
          medianEndToEndSeconds: 5200,
          samplePks: ["A-1"],
        },
      ],
      stageFunnel: [
        {
          stageIndex: 0,
          objectType: "Aircraft",
          stateProperty: "status",
          reachedCases: 10,
          conversionFromStart: 1.0,
          conversionFromPrev: 1.0,
          medianHandoffWaitSeconds: 0,
          p90HandoffWaitSeconds: 0,
          p95HandoffWaitSeconds: 0,
          medianStageDwellSeconds: 1000,
        },
        {
          stageIndex: 1,
          objectType: "WorkOrder",
          stateProperty: "status",
          linkFromPrev: "workOrders",
          reachedCases: 8,
          conversionFromStart: 0.8,
          conversionFromPrev: 0.8,
          medianHandoffWaitSeconds: 1500,
          p90HandoffWaitSeconds: 2800,
          p95HandoffWaitSeconds: 3200,
          medianStageDwellSeconds: 4200,
        },
      ],
      rootCauseAttributions: [
        {
          dimension: "region",
          value: "APAC",
          supportCount: 4,
          supportShare: 0.4,
          violatedCount: 3,
          violationRate: 0.75,
          baselineViolationRate: 0.3,
          liftRatio: 2.5,
          medianCycleSeconds: 7200,
        },
      ],
      summary: {
        totalCases: 10,
        totalTransitions: 8,
        reworkRate: 0,
        medianCycleSeconds: 5200,
        p50CycleSeconds: 5200,
        p90CycleSeconds: 7800,
        p95CycleSeconds: 8400,
        violatedCases: 4,
        violationRate: 0.4,
      },
    };

    render(<ProcessFlowDiagram ontology={mockOntology} data={mockProcess} />);
    expect(screen.getByTestId("process-stage-funnel").textContent).toContain("via workOrders");
    expect(screen.getByTestId("process-root-cause-table").textContent).toContain("2.50x");
    expect(screen.getByTestId("process-root-cause-table").textContent).toContain("APAC");
  });
});

describe("Quiver Correlate & Events Overlay Panels", () => {
  it("renders lag correlation badges and fetches security-trimmed overlay events", async () => {
    setAppLocale("en-US");
    await i18n.changeLanguage("en-US");
    vi.spyOn(api, "getTimeSeriesEventsOverlay").mockResolvedValue({
      objectType: "Aircraft",
      pk: "A-1",
      ontologyVersion: 2,
      events: [
        {
          ts: "2026-06-01T10:00:00Z",
          kind: "STATE_TRANSITION",
          objectType: "Aircraft",
          pk: "A-1",
          property: "status",
          fromValue: "ACTIVE",
          toValue: "AOG",
          actor: "alice",
          summary: "status: ACTIVE -> AOG",
        },
      ],
    });

    render(
      <div>
        <QuiverCorrelateCardView
          cardId="corr_1"
          result={{
            ontologyVersion: 2,
            interval: "1h",
            stepIntervalSeconds: 3600,
            alignedPointCount: 48,
            maxLagSteps: 4,
            bestPearsonLag: 2,
            bestPearson: 0.935,
            bestSpearmanLag: 2,
            bestSpearman: 0.912,
            lags: [
              { lagSteps: 0, lagOffsetSeconds: 0, overlapCount: 48, pearson: 0.4, spearman: 0.35 },
              { lagSteps: 2, lagOffsetSeconds: 7200, overlapCount: 46, pearson: 0.935, spearman: 0.912 },
            ],
          }}
        />
        <QuiverEventsOverlayPanel session={baseSession} objectType="Aircraft" pk="A-1" />
      </div>,
    );

    expect(screen.getByTestId("quiver-correlate-panel")).toBeTruthy();
    expect(screen.getByTestId("quiver-correlate-best-pearson").textContent).toContain("0.935");
    expect(screen.getByTestId("quiver-correlate-best-spearman").textContent).toContain("0.912");

    fireEvent.click(screen.getByTestId("quiver-events-overlay-load-btn"));
    await waitFor(() => expect(screen.getByTestId("quiver-events-overlay-table")).toBeTruthy());
    expect(screen.getByTestId("quiver-events-overlay-table").textContent).toContain("ACTIVE -> AOG");
  });
});
