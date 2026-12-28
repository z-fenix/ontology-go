import { cleanup, fireEvent, render, screen, waitFor } from "@testing-library/react";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import * as api from "./api";
import { ScenarioComposeAndSweepDrawer } from "./components/ScenarioComposeAndSweepDrawer";
import { ToastProvider } from "./design-system";
import i18n, { setAppLocale } from "./i18n";
import type { CompiledOntology, ScenarioDetail, ScenarioMeta } from "./types";

const sampleOntology: CompiledOntology = {
  apiName: "fleet_sim",
  displayName: "Fleet Sim",
  version: 2,
  objectTypes: {
    DispatchPlan: {
      apiName: "DispatchPlan",
      displayName: "Dispatch Plan",
      primaryKey: "planId",
      titleProperty: "planId",
      propertyOrder: ["planId", "cost", "throughput"],
      properties: {
        planId: { apiName: "planId", type: { base: "string" }, required: true },
        cost: { apiName: "cost", type: { base: "double" } },
        throughput: { apiName: "throughput", type: { base: "double" } },
      },
    },
  },
  linkTypes: {},
  actionTypes: {
    tunePlan: {
      apiName: "tunePlan",
      displayName: "Tune Dispatch Plan",
      paramOrder: ["plan", "cost", "throughput"],
      parameters: {
        plan: { apiName: "plan", type: { kind: "objectRef", objectType: "DispatchPlan" }, required: true },
        cost: { apiName: "cost", type: { kind: "primitive", base: "double" }, required: true },
        throughput: { apiName: "throughput", type: { kind: "primitive", base: "double" }, required: true },
      },
    },
  },
};

const session: api.SessionConfig = {
  actor: "alice",
  groups: "ops",
  token: "test-token",
  ontology: "fleet_sim",
  branch: "main",
  scenarioId: "",
};

const scenarios: ScenarioMeta[] = [
  {
    scenarioId: "ri.scenario.alpha001",
    ontology: "fleet_sim",
    baseOntologyVersion: 2,
    name: "Plan Alpha",
    status: "OPEN",
    createdBy: "alice",
    createdAt: "2026-12-28T08:00:00Z",
    updatedAt: "2026-12-28T08:00:00Z",
  },
  {
    scenarioId: "ri.scenario.beta0002",
    ontology: "fleet_sim",
    baseOntologyVersion: 2,
    name: "Plan Beta",
    status: "OPEN",
    createdBy: "bob",
    createdAt: "2026-12-28T08:05:00Z",
    updatedAt: "2026-12-28T08:05:00Z",
  },
];

describe("ScenarioComposeAndSweepDrawer — Cross-Scenario Compose & Parameter Grid Sweep", () => {
  beforeEach(async () => {
    vi.restoreAllMocks();
    setAppLocale("zh-CN");
    await i18n.changeLanguage("zh-CN");
  });

  afterEach(() => {
    cleanup();
  });

  it("handles 409 SCENARIO_COMPOSE_CONFLICT resolution and composes cleanly in zh-CN & en-US", async () => {
    vi.spyOn(api, "getScenarioDetail").mockImplementation(async (_cfg, sid) => ({
      ...scenarios.find((s) => s.scenarioId === sid)!,
      steps: [
        {
          seq: 1,
          actionRid: `rid-${sid.slice(-4)}`,
          actionType: "tunePlan",
          actorId: sid.includes("alpha") ? "alice" : "bob",
          parameters: { plan: "P-1", cost: sid.includes("alpha") ? 120 : 95 },
          edits: { created: [], modified: [{ type: "DispatchPlan", pk: "P-1" }], deleted: [], links: [] },
          createdAt: "2026-12-28T08:00:00Z",
        },
      ],
      objects: [],
      links: [],
      summary: { created: [], modified: [], deleted: [], links: [] },
    }));

    const composedDetail: ScenarioDetail = {
      scenarioId: "ri.scenario.joint999",
      ontology: "fleet_sim",
      baseOntologyVersion: 2,
      name: "Joint Winner",
      status: "OPEN",
      createdBy: "alice",
      createdAt: "2026-12-28T09:00:00Z",
      updatedAt: "2026-12-28T09:00:00Z",
      steps: [],
      objects: [],
      links: [],
      summary: { created: [], modified: [], deleted: [], links: [] },
    };

    const composeSpy = vi
      .spyOn(api, "composeScenarios")
      .mockRejectedValueOnce(
        new api.ApiError(409, "SCENARIO_COMPOSE_CONFLICT", "conflict detected", {
          conflicts: [
            {
              objectType: "DispatchPlan",
              pk: "P-1",
              property: "cost",
              kind: "PROPERTY_VALUE",
              baseline: 150,
              candidates: [
                { scenarioId: "ri.scenario.alpha001", scenarioName: "Plan Alpha", op: "MODIFY", value: 120 },
                { scenarioId: "ri.scenario.beta0002", scenarioName: "Plan Beta", op: "MODIFY", value: 95 },
              ],
            },
          ],
        }),
      )
      .mockResolvedValueOnce({
        scenario: composedDetail,
        sourceScenarioIds: ["ri.scenario.alpha001", "ri.scenario.beta0002"],
        replayedSteps: 2,
        resolvedConflicts: 1,
      });

    const onCreated = vi.fn();
    const onClose = vi.fn();

    render(
      <ToastProvider>
        <ScenarioComposeAndSweepDrawer
          open
          onClose={onClose}
          ontology={sampleOntology}
          session={session}
          scenarios={scenarios}
          onScenarioCreated={onCreated}
        />
      </ToastProvider>,
    );

    await waitFor(() => {
      expect(screen.getByTestId("compose-step-check-ri.scenario.alpha001-rid-a001")).toBeTruthy();
    });

    fireEvent.change(screen.getByTestId("compose-name-input"), { target: { value: "Joint Winner" } });
    fireEvent.click(screen.getByTestId("scenario-compose-submit-btn"));

    await waitFor(() => {
      expect(screen.getByTestId("scenario-compose-conflicts")).toBeTruthy();
    });
    expect(screen.getByTestId("compose-conflict-row-0").textContent).toContain("DispatchPlan/P-1.cost");

    // Pick Plan Beta (cost=95) as winner and resubmit.
    fireEvent.click(screen.getByTestId("compose-conflict-pick-0-ri.scenario.beta0002"));
    fireEvent.click(screen.getByTestId("scenario-compose-submit-btn"));

    await waitFor(() => {
      expect(onCreated).toHaveBeenCalledWith(composedDetail);
    });
    expect(composeSpy).toHaveBeenLastCalledWith(
      session,
      expect.objectContaining({
        name: "Joint Winner",
        conflictResolutions: [
          {
            objectType: "DispatchPlan",
            pk: "P-1",
            property: "cost",
            winnerScenarioId: "ri.scenario.beta0002",
          },
        ],
      }),
    );
  });

  it("runs ephemeral parameter grid sweep, highlights Pareto optimal variants, and materializes in en-US", async () => {
    setAppLocale("en-US");
    await i18n.changeLanguage("en-US");

    vi.spyOn(api, "getScenarioDetail").mockResolvedValue({
      ...scenarios[0],
      steps: [],
      objects: [],
      links: [],
      summary: { created: [], modified: [], deleted: [], links: [] },
    });

    vi.spyOn(api, "sweepScenarioParameters").mockResolvedValue({
      ontology: "fleet_sim",
      ontologyVersion: 2,
      actionType: "tunePlan",
      ephemeral: true,
      totalVariants: 3,
      validVariants: 2,
      metrics: [{ id: "DispatchPlan.cost.sum", label: "Cost", objectType: "DispatchPlan", property: "cost", op: "sum" }],
      variants: [
        {
          variantIndex: 0,
          name: "tunePlan [cost=90]",
          gridValues: { cost: 90 },
          parameters: { plan: "P-1", cost: 90, throughput: 200 },
          valid: true,
          status: "EPHEMERAL",
          stepCount: 1,
          summary: { created: [], modified: [{ type: "DispatchPlan", pk: "P-1" }], deleted: [], links: [] },
          impactedByType: { DispatchPlan: 1 },
          pendingEffectCount: 0,
          metrics: [{ metricId: "DispatchPlan.cost.sum", label: "Cost", objectType: "DispatchPlan", property: "cost", op: "sum", baseline: 150, scenarioValue: 90, delta: -60 }],
          isParetoOptimal: true,
        },
        {
          variantIndex: 1,
          name: "tunePlan [cost=130]",
          gridValues: { cost: 130 },
          parameters: { plan: "P-1", cost: 130, throughput: 200 },
          valid: true,
          status: "EPHEMERAL",
          stepCount: 1,
          summary: { created: [], modified: [{ type: "DispatchPlan", pk: "P-1" }], deleted: [], links: [] },
          impactedByType: { DispatchPlan: 1 },
          pendingEffectCount: 0,
          metrics: [{ metricId: "DispatchPlan.cost.sum", label: "Cost", objectType: "DispatchPlan", property: "cost", op: "sum", baseline: 150, scenarioValue: 130, delta: -20 }],
          isParetoOptimal: false,
        },
        {
          variantIndex: 2,
          name: "tunePlan [cost=500]",
          gridValues: { cost: 500 },
          parameters: { plan: "P-1", cost: 500, throughput: 200 },
          valid: false,
          violatedCode: "SUBMISSION_CRITERIA_FAILED",
          errorMessage: "exceeds max budget 300",
          status: "INVALID",
          stepCount: 0,
          summary: { created: [], modified: [], deleted: [], links: [] },
          impactedByType: {},
          pendingEffectCount: 0,
          metrics: [],
          isParetoOptimal: false,
        },
      ],
      scenarios: [],
      objectDiffs: [],
    });

    const matDetail: ScenarioDetail = {
      scenarioId: "ri.scenario.mat001",
      ontology: "fleet_sim",
      baseOntologyVersion: 2,
      name: "tunePlan [cost=90]",
      status: "OPEN",
      createdBy: "alice",
      createdAt: "2026-12-28T09:10:00Z",
      updatedAt: "2026-12-28T09:10:00Z",
      steps: [],
      objects: [],
      links: [],
      summary: { created: [], modified: [], deleted: [], links: [] },
    };
    const matSpy = vi.spyOn(api, "materializeScenarioSweep").mockResolvedValue(matDetail);
    const onCreated = vi.fn();

    render(
      <ToastProvider>
        <ScenarioComposeAndSweepDrawer
          open
          onClose={vi.fn()}
          ontology={sampleOntology}
          session={session}
          scenarios={scenarios}
          onScenarioCreated={onCreated}
        />
      </ToastProvider>,
    );

    fireEvent.click(screen.getByTestId("tab-scenario-sweep"));
    fireEvent.change(screen.getByTestId("sweep-fixed-param-plan"), { target: { value: "P-1" } });
    fireEvent.change(screen.getByTestId("sweep-fixed-param-throughput"), { target: { value: "200" } });
    fireEvent.change(screen.getByTestId("sweep-axis-values-0"), { target: { value: "90, 130, 500" } });

    expect(screen.getByTestId("sweep-variant-count").textContent).toContain("3 / 12");
    fireEvent.click(screen.getByTestId("scenario-sweep-run-btn"));

    await waitFor(() => {
      expect(screen.getByTestId("scenario-sweep-matrix")).toBeTruthy();
    });
    expect(screen.getByTestId("sweep-mode-badge").textContent).toBe("Ephemeral In-Memory");
    expect(screen.getByTestId("sweep-pareto-badge-0").textContent).toContain("Pareto Optimal");
    expect(screen.getByTestId("sweep-variant-row-2").textContent).toContain("SUBMISSION_CRITERIA_FAILED");

    fireEvent.click(screen.getByTestId("sweep-materialize-btn-0"));
    await waitFor(() => {
      expect(matSpy).toHaveBeenCalledWith(
        session,
        expect.objectContaining({
          actionType: "tunePlan",
          parameters: { plan: "P-1", cost: 90, throughput: 200 },
        }),
      );
      expect(onCreated).toHaveBeenCalledWith(matDetail);
    });
  });
});
