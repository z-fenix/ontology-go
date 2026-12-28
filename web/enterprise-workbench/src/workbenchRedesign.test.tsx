import { afterEach, describe, expect, it, vi } from "vitest";
import { cleanup, fireEvent, render, screen, waitFor } from "@testing-library/react";
import {
  AnswerComparisonGrid,
  CellCoordinateBadge,
  FormulaLedgerRow,
} from "./components/LedgerPrimitives";

vi.mock("./oidc", () => ({
  OIDC_CLIENT_ID: "enterprise-workbench",
  IAM_API_BASE: "",
  ensureValidSession: vi.fn().mockResolvedValue({
    accessToken: "test-token",
    expiresAt: Date.now() + 3600_000,
    user: { sub: "finance_zhang", name: "张敏", groups: ["finance"] },
  }),
  demoQuickLogin: vi.fn().mockResolvedValue(null),
  startPKCELogin: vi.fn(),
  logoutSSO: vi.fn(),
  onSessionEnded: vi.fn(() => () => {}),
  authorizedFetch: vi.fn().mockResolvedValue(new Response(JSON.stringify({ items: [] }), { status: 200 })),
}));

vi.mock("./api", () => ({
  searchObjects: vi.fn().mockResolvedValue([]),
  getObject: vi.fn().mockResolvedValue(null),
  applyAction: vi.fn().mockResolvedValue({}),
  authHeaders: vi.fn(() => ({})),
  checkLivePermissions: vi.fn().mockResolvedValue({ fgaEnabled: true, checks: [] }),
  executePlatformMetrics: vi.fn().mockResolvedValue(null),
  listActionRuns: vi.fn().mockResolvedValue([]),
  mutatePermission: vi.fn().mockResolvedValue({}),
  listAgentApprovals: vi.fn().mockResolvedValue([]),
  listAgentSessions: vi.fn().mockResolvedValue([]),
  downloadAuthorizedAttachment: vi.fn(),
}));

import { App } from "./App";
import { deployment } from "./deployment";

afterEach(() => {
  cleanup();
  deployment.portalUrl = "";
  deployment.mroUrl = "";
  deployment.supplyChainUrl = "";
});

describe("Enterprise Workbench Deep-Navy Ledger redesign", () => {
  it("distinguishes blank (null) from zero and preserves leading-zero batch strings in FormulaLedgerRow", () => {
    const { rerender } = render(
      <FormulaLedgerRow
        inboundQty={120}
        inboundUnit="kg"
        consumptionQty={null}
        consumptionUnit="kg"
        diffQty={null}
        conclusion="UNABLE_TO_RECONCILE"
        batchNo="001"
      />,
    );

    expect(screen.getByTestId("formula-ledger-row-001")).toBeTruthy();
    expect(screen.getByTestId("formula-inbound").textContent).toBe("120 kg");
    expect(screen.getByTestId("formula-consumption").textContent).toBe("空白");
    expect(screen.getByTestId("formula-diff").textContent).toBe("无法核对");

    rerender(
      <FormulaLedgerRow
        inboundQty={0}
        inboundUnit="kg"
        consumptionQty={0}
        consumptionUnit="kg"
        diffQty={0}
        conclusion="MATCHED"
        batchNo="1"
      />,
    );

    expect(screen.getByTestId("formula-ledger-row-1")).toBeTruthy();
    expect(screen.getByTestId("formula-inbound").textContent).toBe("0 kg");
    expect(screen.getByTestId("formula-consumption").textContent).toBe("0 kg");
    expect(screen.getByTestId("formula-diff").textContent).toBe("0 kg");
  });

  it("renders active coordinate badge and disables expired source badges", () => {
    const onLocate = vi.fn();
    const { rerender } = render(
      <CellCoordinateBadge
        fileName="入库明细.xlsx"
        sheetName="一车间"
        cellRef="C14"
        onLocate={onLocate}
      />,
    );

    const activeBtn = screen.getByTestId("cell-coord-C14") as HTMLButtonElement;
    expect(activeBtn.disabled).toBe(false);
    expect(activeBtn.textContent).toContain("入库明细.xlsx / 一车间 / C14");
    fireEvent.click(activeBtn);
    expect(onLocate).toHaveBeenCalledTimes(1);

    rerender(
      <CellCoordinateBadge
        fileName="入库明细.xlsx"
        sheetName="一车间"
        cellRef="C14"
        expired
        onLocate={onLocate}
      />,
    );

    const expiredBtn = screen.getByTestId("cell-coord-C14") as HTMLButtonElement;
    expect(expiredBtn.disabled).toBe(true);
    expect(expiredBtn.textContent).toContain("源文件已清理");
    fireEvent.click(expiredBtn);
    expect(onLocate).toHaveBeenCalledTimes(1);
  });

  it("compares draft and updated answers in AnswerComparisonGrid and adopts right value", () => {
    const onAdopt = vi.fn();
    render(
      <AnswerComparisonGrid
        leftTitle="当前草稿"
        leftValue="Old draft answer"
        rightTitle="跨部门协作答复"
        rightValue="ISO 13485:2016 verified through 2027"
        onAdoptRight={onAdopt}
      />,
    );

    expect(screen.getByTestId("answer-comparison-grid")).toBeTruthy();
    expect(screen.getByText("ISO 13485:2016 verified through 2027")).toBeTruthy();
    fireEvent.click(screen.getByRole("button", { name: "采用新答案" }));
    expect(onAdopt).toHaveBeenCalledTimes(1);
  });

  it("omits persona impersonation switchers and hides switch-app until URLs are configured", async () => {
    const { unmount } = render(<App />);

    await waitFor(() => {
      expect(screen.getByTestId("enterprise-workbench-shell")).toBeTruthy();
    });

    expect(screen.getByTestId("wb-signed-in-user").textContent).toBe("张敏");
    expect(screen.queryByTestId("wb-switch-app")).toBeNull();
    expect(screen.queryByText(/切换身份|切换角色/)).toBeNull();

    unmount();

    deployment.portalUrl = "https://portal.example.local";
    deployment.mroUrl = "https://mro.example.local";

    render(<App />);
    await waitFor(() => {
      expect(screen.getByTestId("wb-switch-app")).toBeTruthy();
    });

    const links = Array.from(screen.getByTestId("wb-switch-app").querySelectorAll("a"));
    expect(links.length).toBe(2);
    expect(links[0].textContent).toContain("业务门户");
    expect(links[0].getAttribute("href")).toBe("https://portal.example.local");
    expect(links[1].textContent).toContain("航空维修看板");
  });
});
