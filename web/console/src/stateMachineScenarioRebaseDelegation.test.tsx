import { cleanup, fireEvent, render, screen, waitFor } from "@testing-library/react";
import { afterEach, describe, expect, it, vi } from "vitest";
import { ActionApprovalCenter } from "./components/ActionApprovalCenter";
import { ScenarioRebaseModal } from "./components/ScenarioCollabModals";
import { ObjectLifecycleStateBar, StateMachineContractCard } from "./components/StateMachineCard";
import { ToastProvider } from "./design-system";
import i18n from "./i18n";
import { enUS } from "./i18n/en-US";
import { zhCN } from "./i18n/zh-CN";
import type { CompiledOntology, ObjectType, ObjectView } from "./types";

const mockOntology: CompiledOntology = {
  apiName: "ops_sm",
  displayName: "Ops",
  version: 1,
  objectTypes: {
    WorkOrder: {
      apiName: "WorkOrder",
      displayName: "Work Order",
      primaryKey: "id",
      titleProperty: "title",
      propertyOrder: ["id", "title", "status"],
      properties: {
        id: { apiName: "id", type: { base: "string" }, required: true },
        title: { apiName: "title", type: { base: "string" }, required: true },
        status: {
          apiName: "status",
          type: { base: "string" },
          required: true,
          constraints: { enum: ["OPEN", "ASSIGNED", "CLOSED"] },
        },
      },
      stateMachine: {
        property: "status",
        initial: "OPEN",
        terminalStates: ["CLOSED"],
        enforceOnSync: "BLOCK",
        transitions: [
          { from: ["OPEN"], to: "ASSIGNED", allowedActions: ["assignWorkOrder"] },
          { from: ["ASSIGNED"], to: "CLOSED", allowedActions: ["closeWorkOrder"] },
        ],
      },
    },
  },
  linkTypes: {},
  actionTypes: {
    assignWorkOrder: {
      apiName: "assignWorkOrder",
      displayName: "Assign Work Order",
      parameters: {},
      paramOrder: [],
    },
    closeWorkOrder: {
      apiName: "closeWorkOrder",
      displayName: "Close Work Order",
      parameters: {},
      paramOrder: [],
    },
  },
};

const session = {
  actor: "alice",
  groups: "approvers",
  token: "",
  ontology: "ops_sm",
  scenarioId: "",
  branch: "main",
};

describe("State machines, Scenario 3-way rebase, and Approval delegations UI", () => {
  afterEach(() => {
    cleanup();
    vi.restoreAllMocks();
  });

  it("maintains 100% key parity between zh-CN and en-US for new kinetic governance namespaces", () => {
    for (const ns of ["stateMachine", "scenarioCollab", "approvalDelegation"] as const) {
      expect(Object.keys(zhCN[ns]).sort()).toEqual(Object.keys(enUS[ns]).sort());
    }
  });

  it("renders StateMachineContractCard and ObjectLifecycleStateBar quick transition actions", async () => {
    await i18n.changeLanguage("en-US");
    const ot: ObjectType = mockOntology.objectTypes.WorkOrder;
    const onTrigger = vi.fn();
    const openObj: ObjectView = {
      type: "WorkOrder",
      pk: "WO-1",
      rid: "ri.obj.wo.1",
      version: 1,
      properties: { id: "WO-1", title: "Valve Check", status: "OPEN" },
    };

    render(
      <ToastProvider>
        <StateMachineContractCard ontology={mockOntology} objectType={ot} />
        <ObjectLifecycleStateBar
          ontology={mockOntology}
          objectType={ot}
          object={openObj}
          onTriggerTransitionAction={onTrigger}
        />
      </ToastProvider>,
    );

    expect(screen.getByTestId("state-machine-contract-card")).toBeTruthy();
    expect(screen.getByText("Block & Quarantine")).toBeTruthy();
    const btn = screen.getByTestId("state-transition-btn-ASSIGNED");
    fireEvent.click(btn);
    expect(onTrigger).toHaveBeenCalledWith("assignWorkOrder", "ASSIGNED");
  });

  it("renders 3-way conflict resolution table on 409 REBASE_CONFLICT and submits resolutions", async () => {
    await i18n.changeLanguage("en-US");
    const fetchMock = vi.spyOn(globalThis, "fetch");
    fetchMock
      .mockResolvedValueOnce(
        new Response(
          JSON.stringify({
            errorCode: "REBASE_CONFLICT",
            message: "1 conflict",
            details: {
              scenarioId: "scn-1",
              conflicts: [
                {
                  objectType: "WorkOrder",
                  objectPk: "WO-1",
                  property: "notes",
                  kind: "PROPERTY_CONFLICT",
                  baseVersion: 1,
                  liveVersion: 2,
                  baseValue: "orig",
                  baselineValue: "live-val",
                  scenarioValue: "scn-val",
                },
              ],
            },
          }),
          { status: 409, headers: { "Content-Type": "application/json" } },
        ),
      )
      .mockResolvedValueOnce(
        new Response(
          JSON.stringify({
            scenario: {
              scenarioId: "scn-1",
              ontology: "ops_sm",
              baseOntologyVersion: 1,
              name: "Test",
              status: "OPEN",
              createdBy: "alice",
              createdAt: "2026-06-01T00:00:00Z",
              updatedAt: "2026-06-01T00:00:00Z",
              steps: [],
              objects: [],
              links: [],
              summary: { created: [], modified: [], deleted: [], links: [] },
            },
            rebasedObjects: 1,
            fastForwardedProperties: 0,
            resolvedConflicts: 1,
          }),
          { status: 200, headers: { "Content-Type": "application/json" } },
        ),
      );

    const onRebased = vi.fn();
    render(
      <ToastProvider>
        <ScenarioRebaseModal open onClose={() => {}} session={session} scenarioId="scn-1" onRebased={onRebased} />
      </ToastProvider>,
    );

    fireEvent.click(screen.getByTestId("rebase-run-btn"));
    await waitFor(() => expect(screen.getByText("live-val")).toBeTruthy());
    expect(screen.getByText("scn-val")).toBeTruthy();

    fireEvent.click(screen.getByTestId("rebase-apply-resolutions-btn"));
    await waitFor(() => expect(onRebased).toHaveBeenCalledTimes(1));
  });

  it("renders delegatedFrom badge on decisions and Vacation Delegations management panel", async () => {
    await i18n.changeLanguage("zh-CN");
    const fetchMock = vi.spyOn(globalThis, "fetch");
    fetchMock
      .mockResolvedValueOnce(
        new Response(
          JSON.stringify({
            approvals: [
              {
                id: "apr_1",
                rid: "ri.approval.1",
                orgId: "default",
                ontology: "ops_sm",
                ontologyVersion: 1,
                actionType: "expediteWorkOrder",
                status: "APPLIED",
                currentStage: 0,
                stages: [{ name: "mgr", approverFromProperty: "order.department.managerId", approverUsers: ["mgr_chen"] }],
                parameters: { order: "WO-1" },
                actor: { ID: "alice" },
                createdAt: "2026-06-01T00:00:00Z",
                updatedAt: "2026-06-01T00:00:00Z",
                decisions: [
                  {
                    id: 1,
                    requestId: "apr_1",
                    stageIndex: 0,
                    approverId: "deputy_li",
                    delegatedFrom: "mgr_chen",
                    decision: "APPROVE",
                    comment: "代审通过",
                    createdAt: "2026-06-01T01:00:00Z",
                  },
                ],
              },
            ],
          }),
          { status: 200, headers: { "Content-Type": "application/json" } },
        ),
      )
      .mockResolvedValueOnce(
        new Response(
          JSON.stringify({
            delegations: [
              {
                id: "del_1",
                delegatorId: "mgr_chen",
                delegateId: "deputy_li",
                ontologies: ["ops_sm"],
                startsAt: "2026-06-01T00:00:00Z",
                endsAt: "2026-06-08T00:00:00Z",
                reason: "年假代审",
                status: "ACTIVE",
                createdAt: "2026-06-01T00:00:00Z",
              },
            ],
          }),
          { status: 200, headers: { "Content-Type": "application/json" } },
        ),
      );

    render(
      <ToastProvider>
        <ActionApprovalCenter session={session} />
      </ToastProvider>,
    );

    await waitFor(() => expect(screen.getByTestId("approval-delegated-from-badge")).toBeTruthy());
    expect(screen.getByText(/代 mgr_chen 审批/)).toBeTruthy();

    fireEvent.click(screen.getByTestId("approval-delegations-toggle-btn"));
    await waitFor(() => expect(screen.getByTestId("approval-delegations-panel")).toBeTruthy());
    expect(screen.getByText(/年假代审/)).toBeTruthy();
  });
});
