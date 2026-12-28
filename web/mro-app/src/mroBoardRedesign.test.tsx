import { afterEach, describe, expect, it, vi } from "vitest";
import { cleanup, fireEvent, render, screen, waitFor, within } from "@testing-library/react";
import type { WorkOrder } from "./types";

const mockGql = vi.fn();

vi.mock("./api", () => ({
  ApiError: class ApiError extends Error {
    code?: string;
    constructor(message: string, code?: string) {
      super(message);
      this.code = code;
    }
  },
  gql: (...args: unknown[]) => mockGql(...args),
  semanticSearch: vi.fn().mockResolvedValue([]),
}));

vi.mock("./oidc", () => ({
  OIDC_CLIENT_ID: "mro-app",
  ensureValidSession: vi.fn().mockResolvedValue({
    accessToken: "test-token",
    expiresAt: Date.now() + 3600_000,
    user: { sub: "alice", name: "Alice Dispatcher", groups: ["mro"] },
  }),
  demoQuickLogin: vi.fn().mockResolvedValue(null),
  startPKCELogin: vi.fn(),
  logoutSSO: vi.fn(),
  onSessionEnded: vi.fn(() => () => {}),
}));

import App from "./App";
import Board from "./board/Board";
import GroundAircraftDialog from "./components/GroundAircraftDialog";
import { deployment } from "./deployment";

const SAMPLE_ORDERS: WorkOrder[] = [
  {
    workOrderId: "WO-1001",
    summary: "左发进气道鸟击复查",
    description: "停场紧急探伤",
    status: "IN_PROGRESS",
    priority: 1,
    tailNumber: "B-919A",
    technicianId: "tech_chen",
    dueAt: new Date(Date.now() - 3 * 3600_000).toISOString(),
    aircraft: {
      tailNumber: "B-919A",
      model: "C919",
      status: "GROUNDED",
      flightHours: 1420,
      baseAirport: "SHA",
    },
    technician: {
      technicianId: "tech_chen",
      name: "陈工",
      email: "chen@example.local",
    },
  },
  {
    workOrderId: "WO-1002",
    summary: "起落架液压渗漏检查",
    description: "例行航后检修",
    status: "OPEN",
    priority: 3,
    tailNumber: "B-8820",
    technicianId: null,
    dueAt: new Date(Date.now() + 8 * 3600_000).toISOString(),
    aircraft: {
      tailNumber: "B-8820",
      model: "A320neo",
      status: "ACTIVE",
      flightHours: 6820,
      baseAirport: "PEK",
    },
    technician: null,
  },
];

afterEach(() => {
  cleanup();
  mockGql.mockReset();
  deployment.portalUrl = "";
  deployment.enterpriseWorkbenchUrl = "";
  deployment.supplyChainUrl = "";
});

describe("Aviation MRO Hangar Dispatch Board redesign", () => {
  it("renders grounded hazard stripe, overdue chip, and keeps card in original column when keyboard move fails", async () => {
    mockGql.mockImplementation(async (query: string) => {
      if (query.includes("workOrderSearch")) {
        return {
          workOrderSearch: {
            data: SAMPLE_ORDERS,
            nextPageToken: null,
            visibility: "ROLE_SCOPED",
            scanLimited: false,
          },
        };
      }
      if (query.includes("updateWorkOrderStatus")) {
        throw new Error("STATE_TRANSITION_REJECTED");
      }
      return {};
    });

    render(<Board />);

    await waitFor(() => {
      expect(screen.getByTestId("mro-card-WO-1001")).toBeTruthy();
    });

    // Grounded aircraft gets 6px diagonal hazard stripe and "已停场" badge
    expect(screen.getByTestId("grounded-stripe-WO-1001")).toBeTruthy();
    expect(screen.getByTestId("grounded-badge-WO-1001").textContent).toContain("已停场");

    // Overdue remaining-time chip uses solid danger styling and explicit text
    const overdueChip = screen.getByTestId("remaining-chip-WO-1001");
    expect(overdueChip.className).toContain("mro-due-overdue");
    expect(overdueChip.textContent).toContain("已超期");

    // Numeric + text priority badge
    expect(screen.getByTestId("mro-card-WO-1001").textContent).toContain("P1 紧急");
    expect(screen.getByTestId("mro-card-WO-1002").textContent).toContain("P3 标准");

    // Use keyboard-accessible "移动到..." menu on WO-1001 (IN_PROGRESS -> DONE), which rejects via API
    fireEvent.click(screen.getByTestId("move-menu-trigger-WO-1001"));
    const moveToDone = await screen.findByText("移动到：已完成");
    fireEvent.click(moveToDone);

    // Wait for rollback toast and verify card stays in original IN_PROGRESS column
    await waitFor(() => {
      expect(screen.getByTestId("mro-toast-stack").textContent).toContain("STATE_TRANSITION_REJECTED");
    });

    const inProgressCol = screen.getByTestId("mro-column-IN_PROGRESS");
    const doneCol = screen.getByTestId("mro-column-DONE");
    expect(within(inProgressCol).getByTestId("mro-card-WO-1001")).toBeTruthy();
    expect(within(doneCol).queryByTestId("mro-card-WO-1001")).toBeNull();
  });

  it("enforces mandatory grounding reason and preserves user input when GroundAircraftDialog fails", async () => {
    mockGql.mockRejectedValueOnce(new Error("NETWORK_TIMEOUT"));
    const onClose = vi.fn();
    const onDone = vi.fn();

    render(<GroundAircraftDialog tailNumber="B-8820" onClose={onClose} onDone={onDone} />);

    // Empty reason is blocked client-side
    fireEvent.click(screen.getByRole("button", { name: "确认停场" }));
    expect(screen.getByTestId("ground-error").textContent).toContain("停场原因必填");
    expect(mockGql).not.toHaveBeenCalled();

    // Fill reason and trigger API failure: input must remain intact and dialog stay open
    const input = screen.getByLabelText(/停场原因/) as HTMLTextAreaElement;
    fireEvent.change(input, { target: { value: "前起落架液压渗漏，需停场更换密封件" } });
    fireEvent.click(screen.getByRole("button", { name: "确认停场" }));

    await waitFor(() => {
      expect(screen.getByTestId("ground-error").textContent).toContain("NETWORK_TIMEOUT");
    });
    expect(input.value).toBe("前起落架液压渗漏，需停场更换密封件");
    expect(onClose).not.toHaveBeenCalled();
    expect(onDone).not.toHaveBeenCalled();
  });

  it("hides switch-app when unconfigured and shows Business Portal first when configured", async () => {
    mockGql.mockResolvedValue({
      workOrderSearch: { data: [], nextPageToken: null, visibility: "ALL", scanLimited: false },
    });

    const { unmount } = render(<App />);

    await waitFor(() => {
      expect(screen.getByTestId("mro-signed-in-user").textContent).toBe("Alice Dispatcher");
    });
    expect(screen.queryByTestId("mro-switch-app")).toBeNull();

    unmount();

    deployment.portalUrl = "https://portal.example.local";
    deployment.supplyChainUrl = "https://sc.example.local";

    render(<App />);
    await waitFor(() => {
      expect(screen.getByTestId("mro-switch-app")).toBeTruthy();
    });
    fireEvent.click(within(screen.getByTestId("mro-switch-app")).getByRole("button"));
    const items = await screen.findAllByRole("menuitem");
    expect(items[0].textContent).toContain("业务门户");
    expect(items[1].textContent).toContain("供应链控制塔");
  });
});
