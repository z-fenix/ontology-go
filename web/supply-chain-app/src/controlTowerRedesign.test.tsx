import { afterEach, describe, expect, it, vi } from "vitest";
import { cleanup, fireEvent, render, screen, waitFor } from "@testing-library/react";
import {
  SandboxComparisonValue,
  SupplyDisruptionChain,
  WatchdeskKpiStrip,
} from "./components/WatchdeskPrimitives";
import { DisruptionSimulatorView } from "./views/DisruptionSimulatorView";
import { NetworkMapView, validateSpatialRadiusKm } from "./views/NetworkMapView";

const mockTransitionScenario = vi.fn();

vi.mock("./api", () => ({
  loadControlTowerSnapshot: vi.fn().mockResolvedValue({
    plants: [],
    warehouses: [],
    materials: [],
    inventory: [],
    orders: [],
    shipments: [],
    alerts: [],
  }),
  listScenarios: vi.fn().mockResolvedValue([]),
  runNetworkResilience: vi.fn().mockResolvedValue({
    region: "ALL",
    totalOrders: 12,
    atRiskOrders: 3,
    openAlerts: 4,
    criticalAlerts: 1,
    delayedShipments: 2,
    avgDelayHours: 14.5,
    totalRevenueAtRiskUsd: 2400000,
    networkFillRatePct: 82.5,
  }),
  getScenarioDetail: vi.fn().mockResolvedValue(null),
  createScenario: vi.fn(),
  executeControlTowerAction: vi.fn(),
  transitionScenario: (...args: unknown[]) => mockTransitionScenario(...args),
  searchGeoLocatedInterface: vi.fn().mockResolvedValue([]),
}));

vi.mock("./oidc", () => ({
  OIDC_CLIENT_ID: "supply-chain-app",
  ensureValidSession: vi.fn().mockResolvedValue({
    accessToken: "test-token",
    expiresAt: Date.now() + 3600_000,
    user: { sub: "ops_wang", name: "Ops Wang", groups: ["supply_chain"] },
  }),
  demoQuickLogin: vi.fn().mockResolvedValue(null),
  startPKCELogin: vi.fn(),
  logoutSSO: vi.fn(),
  onSessionEnded: vi.fn(() => () => {}),
}));

import { App } from "./App";
import { deployment } from "./deployment";

afterEach(() => {
  cleanup();
  mockTransitionScenario.mockReset();
  deployment.portalUrl = "";
  deployment.enterpriseWorkbenchUrl = "";
  deployment.mroUrl = "";
});

describe("Supply Chain Operations Watchdesk redesign", () => {
  it("renders explicit better/worse KPI delta labels without relying on color alone", () => {
    render(
      <WatchdeskKpiStrip
        sandboxActive
        baselineKpis={{
          region: "ALL",
          totalOrders: 10,
          atRiskOrders: 4,
          openAlerts: 5,
          criticalAlerts: 2,
          delayedShipments: 3,
          avgDelayHours: 20,
          totalRevenueAtRiskUsd: 3000000,
          networkFillRatePct: 78,
        }}
        kpis={{
          region: "ALL",
          totalOrders: 10,
          atRiskOrders: 2,
          openAlerts: 6,
          criticalAlerts: 2,
          delayedShipments: 1,
          avgDelayHours: 8,
          totalRevenueAtRiskUsd: 1200000,
          networkFillRatePct: 91,
        }}
      />,
    );

    const strip = screen.getByTestId("watchdesk-kpi-strip");
    expect(strip.textContent).toContain("变好");
    expect(strip.textContent).toContain("变差");
  });

  it("renders sandbox comparison values (old -> new) and explicit redacted label", () => {
    const { rerender } = render(
      <SandboxComparisonValue baselineValue="14.5h" sandboxValue="4.0h" />,
    );
    const cmp = screen.getByTestId("sandbox-comparison-value");
    expect(cmp.textContent).toContain("14.5h");
    expect(cmp.textContent).toContain("4.0h");

    rerender(<SandboxComparisonValue baselineValue="$480,000" redacted />);
    expect(screen.getByTestId("redacted-value").textContent).toContain("已脱敏");
  });

  it("collapses disruption chains over 6 nodes and shows restricted upstream placeholder", () => {
    const nodes = Array.from({ length: 7 }, (_, i) => ({
      id: `N-${i + 1}`,
      kindLabel: "节点",
      title: `环节 ${i + 1}`,
      delayHours: i === 2 ? 12 : 0,
      bottleneck: i === 2,
    }));

    render(<SupplyDisruptionChain nodes={nodes} upstreamRestricted />);
    const chain = screen.getByTestId("supply-disruption-chain");
    expect(chain.textContent).toContain("无权查看上游");

    const expandBtn = screen.getByTestId("expand-chain-btn");
    expect(expandBtn.textContent).toContain("+4 个中间节点");
    fireEvent.click(expandBtn);
    expect(screen.queryByTestId("expand-chain-btn")).toBeNull();
    expect(chain.textContent).toContain("环节 4");
  });

  it("validates 100-15000 km spatial fence radius and provides accessible list-view equivalent", () => {
    expect(validateSpatialRadiusKm(50)).toContain("100–15000 km");
    expect(validateSpatialRadiusKm(20000)).toContain("100–15000 km");
    expect(validateSpatialRadiusKm(2500)).toBeNull();

    render(
      <NetworkMapView
        session={{ actor: "ops_wang", groups: "supply_chain", token: "t", scenarioId: "" }}
        regionFilter="ALL"
        plants={[
          {
            type: "Plant",
            pk: "PLT-SZ",
            rid: "r1",
            version: 1,
            properties: {
              plantId: "PLT-SZ",
              facilityName: "Shenzhen Gigafactory",
              region: "APAC",
              country: "CN",
              city: "Shenzhen",
              status: "OPERATIONAL",
              location: { lat: 22.543, lon: 114.057 },
            },
          },
        ]}
        warehouses={[]}
        shipments={[]}
      />,
    );

    const radiusInput = screen.getByLabelText("空间围栏半径(km)");
    fireEvent.change(radiusInput, { target: { value: "50" } });
    expect(screen.getByTestId("spatial-radius-error").textContent).toContain("100–15000 km");

    fireEvent.click(screen.getByRole("button", { name: "列表视图" }));
    expect(screen.getByTestId("network-map-list-view").textContent).toContain("Shenzhen Gigafactory");
  });

  it("blocks silent migration on 409 SCENARIO_VERSION_CHANGED until user explicitly confirms upgrade", async () => {
    mockTransitionScenario.mockRejectedValueOnce(new Error("SCENARIO_VERSION_CHANGED: ontology updated from v2 to v3"));
    mockTransitionScenario.mockResolvedValueOnce({ status: "OPEN" });

    render(
      <DisruptionSimulatorView
        session={{ actor: "ops_wang", groups: "supply_chain", token: "t", scenarioId: "SCN-001" }}
        scenarios={[
          {
            scenarioId: "SCN-001",
            ontology: "supply_chain",
            baseOntologyVersion: 2,
            name: "Yantian Bypass",
            status: "OPEN",
            createdBy: "ops_wang",
            createdAt: "2026-12-28T00:00:00Z",
            updatedAt: "2026-12-28T00:00:00Z",
          },
        ]}
        activeScenarioDetail={{
          scenarioId: "SCN-001",
          ontology: "supply_chain",
          baseOntologyVersion: 2,
          name: "Yantian Bypass",
          status: "OPEN",
          createdBy: "ops_wang",
          createdAt: "2026-12-28T00:00:00Z",
          updatedAt: "2026-12-28T00:00:00Z",
          steps: [],
          objects: [],
        }}
        baselineKpis={null}
        scenarioKpis={null}
        onSelectScenario={vi.fn()}
        onRefresh={vi.fn().mockResolvedValue(undefined)}
      />,
    );

    fireEvent.click(screen.getByRole("button", { name: "合入生产基线" }));

    await waitFor(() => {
      expect(screen.getByTestId("scenario-version-changed-gate")).toBeTruthy();
    });
    expect(mockTransitionScenario).toHaveBeenCalledTimes(1);
    expect(mockTransitionScenario).toHaveBeenCalledWith(expect.anything(), "SCN-001", "commit");

    fireEvent.click(screen.getByTestId("confirm-scenario-upgrade-btn"));
    await waitFor(() => {
      expect(mockTransitionScenario).toHaveBeenCalledWith(expect.anything(), "SCN-001", "upgrade");
    });
  });

  it("removes financeClearance impersonation toggle and renders switch-app only when configured", async () => {
    const { unmount } = render(<App />);

    await waitFor(() => {
      expect(screen.getByTestId("watchdesk-shell")).toBeTruthy();
    });

    expect(screen.queryByText(/Finance Clearance|^Finance$/)).toBeNull();
    expect(screen.queryByTestId("sc-switch-app")).toBeNull();
    expect(screen.getByTestId("sc-signed-in-user").textContent).toBe("ops_wang");

    unmount();

    deployment.portalUrl = "https://portal.example.local";
    deployment.mroUrl = "https://mro.example.local";

    render(<App />);
    await waitFor(() => {
      expect(screen.getByTestId("sc-switch-app")).toBeTruthy();
    });

    const links = Array.from(screen.getByTestId("sc-switch-app").querySelectorAll("a"));
    expect(links.length).toBe(2);
    expect(links[0].textContent).toContain("业务门户");
    expect(links[0].getAttribute("href")).toBe("https://portal.example.local");
  });
});
