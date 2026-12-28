import { cleanup, fireEvent, render, screen, waitFor } from "@testing-library/react";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import i18n from "./i18n";
import { ToastProvider } from "./design-system";
import {
  QuiverDetectedWindowsTable,
  QuiverFleetRollupCardView,
} from "./components/QuiverFleetRollupAndWindowsPanel";
import type { TimeSeriesRollupResult, TimeWindow } from "./types";

const getObjectMock = vi.fn();

vi.mock("./api", async () => {
  const actual = await vi.importActual<typeof import("./api")>("./api");
  return {
    ...actual,
    getObject: (...args: unknown[]) => getObjectMock(...args),
  };
});

const session = {
  ontology: "quiver_tsp",
  actor: "sys_admin",
  actorKind: "USER" as const,
  groups: "sys_admin",
  clearance: "RESTRICTED" as const,
  token: "",
  scenarioId: "",
};

const sampleRollup: TimeSeriesRollupResult = {
  objectType: "Aircraft",
  property: "engineEgtSeries",
  source: "telemetry_api",
  unit: "°C",
  interval: "15m",
  perObjectAgg: "avg",
  fleetMetrics: ["mean", "min", "max", "p50", "p95", "count"],
  groupBy: "fleet",
  evaluatedObjects: 4,
  seriesWithData: 3,
  emptySeriesCount: 1,
  ontologyVersion: 2,
  buckets: [
    {
      ts: "2026-12-20T10:00:00Z",
      count: 3,
      metrics: { mean: 640, p50: 635, p95: 695, min: 600, max: 700, count: 3 },
    },
  ],
  groups: [
    {
      groupKey: "A350",
      groupValue: "A350",
      objectCount: 2,
      seriesWithData: 2,
      emptySeriesCount: 0,
      buckets: [{ ts: "2026-12-20T10:00:00Z", count: 2, metrics: { mean: 620 } }],
    },
    {
      groupKey: "B787",
      groupValue: "B787",
      objectCount: 2,
      seriesWithData: 1,
      emptySeriesCount: 1,
      buckets: [{ ts: "2026-12-20T10:00:00Z", count: 1, metrics: { mean: 680 } }],
    },
  ],
};

const sampleWindows: TimeWindow[] = [
  {
    start: "2026-12-20T10:15:00Z",
    end: "2026-12-20T10:45:00Z",
    durationSeconds: 1800,
    pointCount: 4,
    peakValue: 785.5,
    meanValue: 742.25,
    ongoing: true,
    objectType: "Aircraft",
    pk: "AC-1",
  },
];

describe("Quiver Fleet Time-Series Rollup & Contiguous Anomaly Windows", () => {
  beforeEach(async () => {
    vi.clearAllMocks();
    await i18n.changeLanguage("zh-CN");
    getObjectMock.mockResolvedValue({
      type: "Aircraft",
      pk: "AC-1",
      rid: "ri.object.Aircraft.AC-1",
      version: 3,
      properties: { tail: "AC-1", fleet: "A350", status: "CLIMB" },
    });
  });

  afterEach(() => {
    cleanup();
  });

  it("renders Fleet Time-Series Rollup badges & cohorts bilingually without CJK leaks in en-US", async () => {
    const { rerender, container } = render(
      <ToastProvider>
        <QuiverFleetRollupCardView result={sampleRollup} cardId="c1" />
      </ToastProvider>,
    );

    expect(screen.getByTestId("quiver-rollup-evaluated-badge").textContent).toContain("4");
    expect(screen.getByTestId("quiver-rollup-withdata-badge").textContent).toContain("3");
    expect(screen.getByTestId("quiver-rollup-empty-badge").textContent).toContain("1");
    expect(screen.getByTestId("quiver-rollup-cohort-summary").textContent).toContain("A350");
    expect(screen.getByTestId("quiver-rollup-cohort-summary").textContent).toContain("B787");

    await i18n.changeLanguage("en-US");
    rerender(
      <ToastProvider>
        <QuiverFleetRollupCardView result={sampleRollup} cardId="c1" />
      </ToastProvider>,
    );

    expect(screen.getByTestId("quiver-rollup-evaluated-badge").textContent).toBe("4 evaluated");
    expect(screen.getByTestId("quiver-rollup-withdata-badge").textContent).toBe("3 with data");
    expect(screen.getByTestId("quiver-rollup-empty-badge").textContent).toBe("1 empty");
    expect(container.textContent).not.toMatch(/[\u4e00-\u9fff]/);
  });

  it("renders detected anomaly windows and opens asOf point-in-time snapshot modal", async () => {
    render(
      <ToastProvider>
        <QuiverDetectedWindowsTable session={session} windows={sampleWindows} unit="°C" />
      </ToastProvider>,
    );

    expect(screen.getByTestId("quiver-detected-windows-badge").textContent).toContain("1");
    expect(screen.getByTestId("quiver-window-row-0").textContent).toContain("785.50 °C");
    expect(screen.getByTestId("quiver-window-row-0").textContent).toContain("持续中");

    fireEvent.click(screen.getByTestId("quiver-window-asof-btn-0"));

    await waitFor(() => {
      expect(getObjectMock).toHaveBeenCalledWith(
        session,
        "Aircraft",
        "AC-1",
        false,
        { asOf: "2026-12-20T10:15:00Z" },
      );
      expect(screen.getByTestId("quiver-window-asof-modal").textContent).toContain("CLIMB");
    });

    await i18n.changeLanguage("en-US");
    expect(screen.getByTestId("quiver-window-row-0").textContent).toContain("Ongoing");
  });
});
