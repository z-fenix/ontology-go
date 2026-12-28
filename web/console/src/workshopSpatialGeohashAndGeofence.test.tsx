import { cleanup, fireEvent, render, screen, waitFor } from "@testing-library/react";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import i18n from "./i18n";
import { ToastProvider } from "./design-system";
import { AutomateOpsPanel } from "./components/PipelineAndAutomateOpsPanel";
import { WorkshopSpatialMapWidget } from "./views/WorkshopSpatialAndQueueWidgets";
import type { CompiledOntology, ObjectView, WorkshopWidgetSpec } from "./types";

const aggregateObjectsMock = vi.fn();
const listAutomationRunsMock = vi.fn();
const listAutomationDLQMock = vi.fn();
const listScheduledActionsMock = vi.fn();
const dryRunAutomationMock = vi.fn();

vi.mock("./api", async () => {
  const actual = await vi.importActual<typeof import("./api")>("./api");
  return {
    ...actual,
    aggregateObjects: (...args: unknown[]) => aggregateObjectsMock(...args),
    listAutomationRuns: (...args: unknown[]) => listAutomationRunsMock(...args),
    listAutomationDLQ: (...args: unknown[]) => listAutomationDLQMock(...args),
    listScheduledActions: (...args: unknown[]) => listScheduledActionsMock(...args),
    dryRunAutomation: (...args: unknown[]) => dryRunAutomationMock(...args),
  };
});

vi.mock("./components/GeoMapCanvas", () => ({
  GeoMapCanvas: ({
    markers,
    shapes,
  }: {
    markers: Array<{ id: string; badge?: string; label: string }>;
    shapes?: Array<{ id: string; label: string }>;
  }) => (
    <div data-testid="mock-geo-map-canvas">
      <span data-testid="mock-marker-count">{markers.length}</span>
      <span data-testid="mock-shape-count">{shapes?.length ?? 0}</span>
      {markers.map((m) => (
        <span key={m.id} data-testid={`marker-${m.id}`} data-badge={m.badge ?? ""}>
          {m.label}
        </span>
      ))}
    </div>
  ),
}));

const session = {
  ontology: "atlas",
  actor: "sys_admin",
  actorKind: "USER" as const,
  groups: "sys_admin",
  clearance: "RESTRICTED" as const,
  token: "",
  scenarioId: "",
};

const ontology: CompiledOntology = {
  apiName: "atlas",
  displayName: "Atlas",
  version: 2,
  objectTypes: {
    Aircraft: {
      apiName: "Aircraft",
      displayName: "Aircraft",
      primaryKey: "tail",
      titleProperty: "tail",
      properties: {
        tail: { apiName: "tail", type: { base: "string" }, required: true },
        currentPosition: { apiName: "currentPosition", type: { base: "geopoint" } },
        status: { apiName: "status", type: { base: "string" } },
      },
      propertyOrder: ["tail", "currentPosition", "status"],
    },
  },
  linkTypes: {},
  actionTypes: {},
};

const aircraftRows: ObjectView[] = [
  {
    type: "Aircraft",
    pk: "AC-1",
    rid: "ri.object.Aircraft.AC-1",
    version: 1,
    properties: { tail: "AC-1", currentPosition: { lat: 31.23, lon: 121.47 }, status: "ACTIVE" },
  },
  {
    type: "Aircraft",
    pk: "AC-2",
    rid: "ri.object.Aircraft.AC-2",
    version: 1,
    properties: { tail: "AC-2", currentPosition: { lat: 31.24, lon: 121.48 }, status: "ACTIVE" },
  },
];

describe("Workshop spatial_map server-side geohash clustering & Automate GEOFENCE panel", () => {
  beforeEach(async () => {
    vi.clearAllMocks();
    await i18n.changeLanguage("zh-CN");
    aggregateObjectsMock.mockResolvedValue({
      groups: [
        {
          group: { geohash: "wtw3s" },
          metrics: { count: 42 },
          centroid: { lat: 31.2304, lon: 121.4737 },
          bbox: { minLat: 31.201, minLon: 121.464, maxLat: 31.245, maxLon: 121.508 },
        },
      ],
      truncated: false,
      ontologyVersion: 2,
      visibility: "none",
    });
    listAutomationRunsMock.mockResolvedValue({
      automations: [
        {
          apiName: "aircraftEnterNoFlyZone",
          displayName: "No-Fly Zone Breach",
          enabled: true,
          trigger: {
            geofence: {
              objectType: "Aircraft",
              geometryProperty: "currentPosition",
              transition: "ENTER",
              zoneObjectType: "AirspaceZone",
              zoneGeometryProperty: "boundary",
              bufferMeters: 100,
            },
          },
          action: { type: "alertDispatchControl" },
          participatingObjectTypes: ["Aircraft"],
          excludedObjectTypes: [],
        },
      ],
      runs: [],
    });
    listAutomationDLQMock.mockResolvedValue([]);
    listScheduledActionsMock.mockResolvedValue([]);
    dryRunAutomationMock.mockResolvedValue({
      ontology: "atlas",
      automationName: "aircraftEnterNoFlyZone",
      triggerKind: "GEOFENCE",
      actionType: "alertDispatchControl",
      evaluationMode: "SPATIAL_GEOFENCE",
      evaluatedCount: 2,
      matchedCount: 1,
      hiddenCount: 0,
      unlistedCount: 0,
      partial: false,
      wouldTrigger: true,
      objectTypes: [{ objectType: "Aircraft", evaluatedCount: 2, matchedCount: 1, hiddenCount: 0, partial: false }],
      excludedObjectTypes: [],
      matches: [{ objectType: "Aircraft", pk: "AC-1", note: "Geofence ENTER AirspaceZone/ZONE-1" }],
      summary: "Evaluated 2 Aircraft objects against 1 AirspaceZone geofence zones (ENTER, buffer=100m); 1 matched",
    });
  });

  afterEach(() => {
    cleanup();
  });

  it("toggles server-side geohash clustering, changes precision, and renders cluster centroids and cells", async () => {
    const widget: WorkshopWidgetSpec = {
      id: "fleet-map",
      kind: "spatial_map",
      title: "Fleet Radar",
      layers: [
        {
          id: "acLayer",
          inputVariable: "fleet",
          geoProperty: "currentPosition",
        },
      ],
    };

    render(
      <ToastProvider>
        <WorkshopSpatialMapWidget
          ontology={ontology}
          session={session}
          widget={widget}
          title="Fleet Radar"
          objectSets={{ fleet: { objectType: "Aircraft", rows: aircraftRows } }}
        />
      </ToastProvider>,
    );

    expect(screen.getByTestId("mock-marker-count").textContent).toBe("2");

    fireEvent.click(screen.getByTestId("spatial-map-cluster-toggle-fleet-map"));

    await waitFor(() => {
      expect(aggregateObjectsMock).toHaveBeenCalledWith(
        session,
        "Aircraft",
        expect.objectContaining({
          groupByBuckets: [{ field: "currentPosition", kind: "geohash", name: "geohash", precision: 5 }],
          metrics: [{ op: "count", name: "count" }],
        }),
      );
    });

    await waitFor(() => {
      expect(screen.getByTestId("spatial-map-cluster-summary-fleet-map").textContent).toContain("1");
      expect(screen.getByTestId("spatial-map-cluster-summary-fleet-map").textContent).toContain("42");
      expect(screen.getByTestId("marker-cluster:acLayer:wtw3s").getAttribute("data-badge")).toBe("42");
      expect(screen.getByTestId("mock-shape-count").textContent).toBe("1");
    });

    fireEvent.change(screen.getByTestId("spatial-map-cluster-precision-fleet-map"), { target: { value: "3" } });
    await waitFor(() => {
      expect(aggregateObjectsMock).toHaveBeenLastCalledWith(
        session,
        "Aircraft",
        expect.objectContaining({
          groupByBuckets: [{ field: "currentPosition", kind: "geohash", name: "geohash", precision: 3 }],
        }),
      );
    });
  });

  it("renders GEOFENCE trigger details in AutomateOpsPanel in both zh-CN and en-US without CJK leaks", async () => {
    const { rerender } = render(
      <ToastProvider>
        <AutomateOpsPanel session={session} />
      </ToastProvider>,
    );

    await waitFor(() => {
      expect(screen.getByText("地理围栏")).toBeTruthy();
      expect(screen.getByText(/Aircraft\.currentPosition \[ENTER\] → AirspaceZone\.boundary/)).toBeTruthy();
      expect(screen.getByText(/缓冲 100m/)).toBeTruthy();
    });

    await i18n.changeLanguage("en-US");
    rerender(
      <ToastProvider>
        <AutomateOpsPanel session={session} />
      </ToastProvider>,
    );

    await waitFor(() => {
      expect(screen.getByText("Geofence")).toBeTruthy();
      expect(screen.getByText(/Buffer 100m/)).toBeTruthy();
    });
  });
});
