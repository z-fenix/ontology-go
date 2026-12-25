import { cleanup, fireEvent, render, screen, waitFor, within } from "@testing-library/react";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import type { SessionConfig } from "./api";
import { AutomateOpsPanel } from "./components/PipelineAndAutomateOpsPanel";
import { ToastProvider } from "./design-system";
import i18n, { setAppLocale } from "./i18n";
import type { AutomationDryRunResult, AutomationType } from "./types";

const mockListAutomationRuns = vi.fn();
const mockDryRunAutomation = vi.fn();

vi.mock("./api", async () => {
  const actual = await vi.importActual<typeof import("./api")>("./api");
  return {
    ...actual,
    listAutomationRuns: (...args: unknown[]) => mockListAutomationRuns(...args),
    listAutomationDLQ: () => Promise.resolve([]),
    dryRunAutomation: (...args: unknown[]) => mockDryRunAutomation(...args),
  };
});

const SESSION: SessionConfig = { ontology: "mro", actor: "ann", groups: "onto-owners", token: "", scenarioId: "" };

const AUTOMATION: AutomationType = {
  apiName: "facilityDown",
  enabled: true,
  trigger: { event: { interfaceType: "Facility", on: "MODIFY" } },
  action: { type: "notifyFacility" },
  participatingObjectTypes: ["Plant", "Warehouse"],
  excludedObjectTypes: [{ objectType: "CarrierSite", reason: "VIRTUAL_TABLE" }],
};

const RESULT: AutomationDryRunResult = {
  ontology: "mro",
  automationName: "facilityDown",
  triggerKind: "EVENT",
  interfaceType: "Facility",
  actionType: "notifyFacility",
  evaluatedCount: 15,
  matchedCount: 5,
  hiddenCount: 1,
  unlistedCount: 2,
  partial: true,
  wouldTrigger: true,
  objectTypes: [
    { objectType: "Plant", evaluatedCount: 8, matchedCount: 3, hiddenCount: 0, partial: false },
    { objectType: "Warehouse", evaluatedCount: 7, matchedCount: 2, hiddenCount: 1, partial: true },
  ],
  excludedObjectTypes: [{ objectType: "CarrierSite", reason: "VIRTUAL_TABLE" }],
  matches: [
    {
      objectType: "Plant",
      pk: "P-1",
      renderedParams: { facility: { objectType: "Plant", pk: "P-1" }, margin: null, capacity: 40 },
      redactedParams: ["margin"],
    },
    { objectType: "Warehouse", pk: "W-1", renderedParams: { capacity: 7 } },
  ],
  summary: "Matched 5 / 15 @Facility objects against event condition",
};

async function open(locale: "zh-CN" | "en-US") {
  setAppLocale(locale);
  await i18n.changeLanguage(locale);
  render(
    <ToastProvider>
      <AutomateOpsPanel session={SESSION} />
    </ToastProvider>,
  );
  await waitFor(() => expect(screen.getByTestId("automate-dryrun-facilityDown")).toBeTruthy());
}

const text = (id: string) => screen.getByTestId(id).textContent ?? "";

describe("automation dry runs", () => {
  beforeEach(() => {
    mockListAutomationRuns.mockResolvedValue({ automations: [AUTOMATION], runs: [] });
    mockDryRunAutomation.mockResolvedValue(RESULT);
  });
  afterEach(() => cleanup());

  it("names the object types that take part and tells why others do not", async () => {
    await open("zh-CN");
    expect(screen.getByText(/接口 Facility · MODIFY/)).toBeTruthy();
    expect(text("automate-participating-facilityDown")).toBe("参与触发的对象类型（2 个）：PlantWarehouse");
    expect(text("automate-excluded-facilityDown")).toContain("CarrierSite · 虚拟表");
  });

  it("counts all objects, lists those the caller may view and hides restricted values", async () => {
    await open("zh-CN");
    fireEvent.click(screen.getByTestId("automate-dryrun-facilityDown"));
    await waitFor(() => expect(screen.getByTestId("automate-dryrun-matches")).toBeTruthy());
    const counts = text("automate-dryrun-counts");
    expect(counts).toContain("针对接口 Facility：检查了 15 个对象，符合 5 个");
    expect(counts).toContain("Plant：检查 8 个，符合 3 个");
    expect(counts).toContain("Warehouse：检查 7 个（还有未检查的），符合 2 个");
    expect(counts).toContain("只检查了一部分对象");
    expect(text("automate-dryrun-excluded")).toContain("CarrierSite · 虚拟表");
    const rows = within(screen.getByTestId("automate-dryrun-matches")).getAllByRole("row").slice(1);
    expect(rows.map((r) => r.textContent)).toEqual([
      "PlantP-1facility: Plant/P-1margin: 已脱敏capacity: 40",
      "WarehouseW-1capacity: 7",
    ]);
    expect(text("automate-dryrun-rest")).toBe("另有 1 个您无权查看还有 2 个没有列出，明细最多列 25 条");
  });

  it("says the same in English", async () => {
    await open("en-US");
    expect(text("automate-participating-facilityDown")).toBe("Object types that can trigger it (2):PlantWarehouse");
    fireEvent.click(screen.getByTestId("automate-dryrun-facilityDown"));
    await waitFor(() => expect(screen.getByTestId("automate-dryrun-matches")).toBeTruthy());
    expect(text("automate-dryrun-counts")).toContain("Interface Facility: checked 15 objects, 5 match");
    expect(text("automate-dryrun-matches")).toContain("margin: Redacted");
    expect(text("automate-dryrun-rest")).toBe("1 more that you may not view2 more are not listed; the list has at most 25");
    expect(screen.getByTestId("automate-ops-panel").textContent).not.toMatch(/[\u4e00-\u9fff]/);
  });

  it("does not print a metric that the caller may not read", async () => {
    mockDryRunAutomation.mockResolvedValue({
      ...RESULT,
      triggerKind: "TIMESERIES",
      interfaceType: undefined,
      matches: [{ objectType: "Plant", pk: "P-1" }, { objectType: "Plant", pk: "P-2", metricValue: 7.5 }],
    });
    await open("zh-CN");
    fireEvent.click(screen.getByTestId("automate-dryrun-facilityDown"));
    await waitFor(() => expect(screen.getByTestId("automate-dryrun-matches")).toBeTruthy());
    expect(text("automate-dryrun-matches")).toContain("P-1 (已脱敏)");
    expect(text("automate-dryrun-matches")).toContain("P-2 (7.5)");
  });
});
