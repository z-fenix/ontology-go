import { screen, waitFor, within } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { describe, expect, it, vi } from "vitest";
import { ActionApprovalCenter } from "./components/ActionApprovalCenter";
import { ObjectExplorerView } from "./modules/ObjectExplorerView";
import { VertexScenarioView } from "./modules/VertexScenarioView";
import { startBackend } from "./testing/backend";
import { ontology as fleet, renderPage, session } from "./testing/fixtures";
import type { ApprovalRequest, CompiledOntology } from "./types";

const QUERY = "/query/api/v1/ontologies/fleet";
const ACTION = "/action/api/v1/ontologies/fleet";

const ontology = {
  ...fleet,
  actionTypes: {
    groundAircraft: {
      apiName: "groundAircraft",
      parameters: {
        aircraft: { apiName: "aircraft", type: { kind: "objectRef", objectType: "Aircraft" }, required: true },
        hours: { apiName: "hours", type: { kind: "primitive", base: "integer" } },
      },
      paramOrder: ["aircraft", "hours"],
      rules: [],
    },
  },
} as unknown as CompiledOntology;

const aircraft = (status: string) => ({
  type: "Aircraft",
  pk: "9V-SKA",
  rid: "ri.aircraft.1",
  version: 1,
  properties: { tail: "9V-SKA", base: "SIN", status, flightHours: 2000 },
});

const rejected = (status: number, errorCode: string, message: string) =>
  new Response(JSON.stringify({ errorCode, message }), { status });

describe("running an action from the object explorer", () => {
  const open = async (scenarioId = "") => {
    renderPage(<ObjectExplorerView ontology={ontology} session={{ ...session, scenarioId }} onOpenInVertex={() => {}} />);
    await userEvent.click((await screen.findAllByText("9V-SKA"))[0]);
    await userEvent.click(await screen.findByRole("button", { name: "Actions (1)" }));
    const hours = document.querySelector('input[type="number"]') as HTMLInputElement;
    await userEvent.type(hours, "12");
  };

  it("checks it first, then applies it to the opened object and shows the new state", async () => {
    let status = "ACTIVE";
    const backend = startBackend({
      [`POST ${QUERY}/objects/Aircraft/search`]: () => ({ data: [aircraft(status)] }),
      [`POST ${ACTION}/actions/groundAircraft/validate`]: () => ({ status: "VALID" }),
      [`POST ${ACTION}/actions/groundAircraft/apply`]: () => {
        status = "GROUNDED";
        return { status: "COMMITTED", actionRid: "ri.action-run.7" };
      },
    });
    await open();

    await userEvent.click(screen.getByRole("button", { name: "Validate" }));
    await waitFor(() => expect(backend.to("POST", `${ACTION}/actions/groundAircraft/validate`)).toHaveLength(1));
    expect(backend.to("POST", `${ACTION}/actions/groundAircraft/apply`)).toHaveLength(0);

    await userEvent.click(screen.getByRole("button", { name: "Apply Action" }));
    expect(await screen.findByText("Action applied (ri.action-run.7)")).toBeTruthy();
    const [apply] = backend.to("POST", `${ACTION}/actions/groundAircraft/apply`);
    expect(apply.body).toEqual({ parameters: { aircraft: "9V-SKA", hours: 12 } });
    expect(apply.headers.get("X-Onto-Scenario")).toBeNull();
    await waitFor(() => expect(within(screen.getByRole("table")).queryAllByText(/grounded/i)).not.toHaveLength(0));
  });

  it("says that it waits for approval instead of reporting success", async () => {
    startBackend({
      [`POST ${QUERY}/objects/Aircraft/search`]: () => ({ data: [aircraft("ACTIVE")] }),
      [`POST ${ACTION}/actions/groundAircraft/apply`]: () => ({ status: "PENDING_APPROVAL", approvalId: "apr_1" }),
    });
    await open();
    await userEvent.click(screen.getByRole("button", { name: "Apply Action" }));
    expect(await screen.findByText(/Queued for multi-stage approval \(apr_1\)/)).toBeTruthy();
    expect(screen.queryByText(/Action applied/)).toBeNull();
  });

  it("shows why it was refused", async () => {
    startBackend({
      [`POST ${QUERY}/objects/Aircraft/search`]: () => ({ data: [aircraft("ACTIVE")] }),
      [`POST ${ACTION}/actions/groundAircraft/apply`]: () => rejected(422, "VALIDATION_FAILED_TEST", "already grounded"),
    });
    await open();
    await userEvent.click(screen.getByRole("button", { name: "Apply Action" }));
    expect(await screen.findByText(/already grounded/)).toBeTruthy();
  });

  it("stays inside the selected scenario", async () => {
    const backend = startBackend({
      [`POST ${QUERY}/objects/Aircraft/search`]: () => ({ data: [aircraft("ACTIVE")] }),
      [`POST ${ACTION}/actions/groundAircraft/apply`]: () => ({ status: "SCENARIO_APPLIED" }),
    });
    await open("scn-1");
    await userEvent.click(screen.getByRole("button", { name: "Apply in Sandbox" }));
    await waitFor(() => expect(backend.to("POST", `${ACTION}/actions/groundAircraft/apply`)).toHaveLength(1));
    expect(backend.to("POST", `${ACTION}/actions/groundAircraft/apply`)[0].headers.get("X-Onto-Scenario")).toBe("scn-1");
  });
});

describe("the approval centre", () => {
  const request = (patch: Partial<ApprovalRequest>) =>
    ({
      id: "apr_1",
      actionType: "expediteOrder",
      status: "PENDING_APPROVAL",
      currentStage: 0,
      stages: [
        { name: "review", approverGroups: ["approvers"] },
        { name: "release", approverGroups: ["sys_admin"] },
      ],
      parameters: { order: "ORD-1" },
      decisions: [],
      actor: { id: "bob" },
      canDecide: true,
      canExecute: false,
      createdAt: "2026-12-18T08:00:00Z",
      ...patch,
    }) as unknown as ApprovalRequest;

  it("sends the decision with its comment and shows the next stage", async () => {
    let current = request({});
    const backend = startBackend({
      [`GET ${ACTION}/approvals`]: () => ({ approvals: [current] }),
      [`POST ${ACTION}/approvals/apr_1/approve`]: () => {
        current = request({ currentStage: 1 });
        return { request: current };
      },
    });
    const changed = vi.fn();
    renderPage(<ActionApprovalCenter session={session} onApprovalsChanged={changed} />);
    await userEvent.type(await screen.findByPlaceholderText("Approval comment (optional)..."), "stock checked");
    await userEvent.click(screen.getByRole("button", { name: "Approve" }));

    expect(await screen.findByText("Approved — advanced to stage 2")).toBeTruthy();
    expect(backend.to("POST", `${ACTION}/approvals/apr_1/approve`)[0].body).toEqual({ comment: "stock checked" });
    await waitFor(() => expect(backend.to("GET", `${ACTION}/approvals`)).toHaveLength(2));
    expect(changed).toHaveBeenCalledTimes(2);
  });

  it("shows why a decision was refused, at the request that it was about", async () => {
    startBackend({
      [`GET ${ACTION}/approvals`]: () => ({ approvals: [request({ id: "apr_0" }), request({})] }),
      [`POST ${ACTION}/approvals/apr_1/approve`]: () => rejected(403, "APPROVAL_FORBIDDEN", 'actor "alice" is not authorized to decide stage "review"'),
    });
    renderPage(<ActionApprovalCenter session={session} />);
    await userEvent.click((await screen.findAllByRole("button", { name: "Approve" }))[1]);
    const alert = await screen.findByRole("alert");
    expect(alert.textContent).toContain("The current approval stage is not yours to decide.");
    expect(within(alert.parentElement!).getByText("apr_1")).toBeTruthy();
    expect(within(alert.parentElement!).getByRole("button", { name: "Reject" })).toBeTruthy();
  });

  it("shows what became of a request that was approved but not carried out", async () => {
    let current = request({});
    startBackend({
      [`GET ${ACTION}/approvals`]: () => ({ approvals: [current] }),
      [`POST ${ACTION}/approvals/apr_1/approve`]: () => {
        current = request({ status: "CONFLICT", canDecide: false, errorMessage: "Order ORD-1 is at version 3, not 2" });
        return rejected(409, "STALE_OBJECT", "Order ORD-1 is at version 3, not 2");
      },
    });
    renderPage(<ActionApprovalCenter session={session} />);
    await userEvent.click(await screen.findByRole("button", { name: "Approve" }));
    expect(await screen.findByText("CONFLICT")).toBeTruthy();
    expect(screen.getByText(/is at version 3/)).toBeTruthy();
    expect(screen.queryByRole("button", { name: "Approve" })).toBeNull();
  });

  it.each([
    ["SELF_APPROVAL_FORBIDDEN", "You submitted or took part in this request; another approver must decide it."],
    ["APPROVAL_FORBIDDEN", "sys_admin decides the current stage."],
    ["ALREADY_DECIDED", "You have voted on this stage; it still needs other approvers."],
    ["INTERNAL", "Whether you may decide this request could not be determined. Refresh in a moment."],
  ])("offers no decision to those who cannot take it (%s)", async (cannotDecideCode, why) => {
    startBackend({ [`GET ${ACTION}/approvals`]: () => ({ approvals: [request({ currentStage: 1, canDecide: false, cannotDecideCode })] }) });
    renderPage(<ActionApprovalCenter session={session} />);
    expect(await screen.findByText(why)).toBeTruthy();
    expect(screen.queryByRole("button", { name: "Approve" })).toBeNull();
    expect(screen.queryByRole("button", { name: "Reject" })).toBeNull();
  });

  it("lets only the requester carry out an approved request", async () => {
    const backend = startBackend({
      [`GET ${ACTION}/approvals`]: () => ({
        approvals: [
          request({ status: "APPROVED", canDecide: false }),
          // An agent submitted it for alice, who is signed in.
          request({ id: "apr_2", status: "APPROVED", canDecide: false, canExecute: true, actor: { id: "agent-1" } } as never),
        ],
      }),
      [`POST ${ACTION}/approvals/apr_2/execute`]: () => ({ request: request({ id: "apr_2", status: "APPLIED" }) }),
    });
    renderPage(<ActionApprovalCenter session={session} />);
    await userEvent.click(await screen.findByRole("button", { name: "Execute" })); // one button
    expect(await screen.findByText("Action executed & committed")).toBeTruthy();
    expect(backend.to("POST", `${ACTION}/approvals/apr_2/execute`)).toHaveLength(1);
  });
});

describe("committing a scenario", () => {
  const scenario = { scenarioId: "scn-1", name: "Storm", status: "OPEN", baseOntologyVersion: 1, createdBy: "alice" };
  const show = (routes: Parameters<typeof startBackend>[0]) => {
    const activate = vi.fn();
    const backend = startBackend({
      [`GET ${ACTION}/scenarios`]: () => ({ data: [scenario] }),
      [`GET ${ACTION}/scenarios/scn-1`]: () => ({ ...scenario, objects: [], links: [], steps: [] }),
      [`POST ${QUERY}/objects/Aircraft/search`]: () => ({ data: [] }),
      ...routes,
    });
    renderPage(
      <VertexScenarioView ontology={ontology} session={{ ...session, scenarioId: "scn-1" }} onActivateScenario={activate} />,
    );
    return { activate, backend };
  };

  it("reports the merge and returns to the live data", async () => {
    const { activate } = show({ [`POST ${ACTION}/scenarios/scn-1/commit`]: () => ({ scenario, commit: { status: "COMMITTED" } }) });
    await userEvent.click(await screen.findByRole("button", { name: "Approve & Commit" }));
    expect(await screen.findByText("Approved & atomically committed to main")).toBeTruthy();
    expect(activate).toHaveBeenLastCalledWith("");
  });

  it("says when a staged action needs approval first", async () => {
    show({
      [`POST ${ACTION}/scenarios/scn-1/commit`]: () => ({ scenario, commit: { status: "PENDING_APPROVAL", approvalId: "apr_9" } }),
    });
    await userEvent.click(await screen.findByRole("button", { name: "Approve & Commit" }));
    expect(await screen.findByText(/Waiting for approval/)).toBeTruthy();
    expect(screen.queryByText("Approved & atomically committed to main")).toBeNull();
  });

  it("asks before moving a scenario to a newer ontology version", async () => {
    const { backend } = show({
      [`POST ${ACTION}/scenarios/scn-1/commit`]: () => rejected(409, "SCENARIO_VERSION_CHANGED", "the ontology is now v2"),
      [`POST ${ACTION}/scenarios/scn-1/upgrade`]: () => scenario,
    });
    await userEvent.click(await screen.findByRole("button", { name: "Approve & Commit" }));
    const confirm = await screen.findByRole("button", { name: "Confirm Upgrade to v1" });
    expect(backend.to("POST", `${ACTION}/scenarios/scn-1/upgrade`)).toHaveLength(0);
    await userEvent.click(confirm);
    await waitFor(() => expect(backend.to("POST", `${ACTION}/scenarios/scn-1/upgrade`)).toHaveLength(1));
  });
});
