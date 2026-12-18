import { screen, waitFor } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { afterEach, describe, expect, it, vi } from "vitest";
import { AgentWorkflowBuilder } from "./components/AgentWorkflowBuilder";
import { startBackend } from "./testing/backend";
import { ontology, renderPage, session } from "./testing/fixtures";

const WORKFLOWS = "/agent/api/v1/agent/workflows";

function run(id: string, status: string, more: Record<string, unknown> = {}) {
  return { id, workflowId: "w1", ontology: "fleet", workflowName: `flow-${id}`, status, providerMode: "live", triggeredBy: "alice", nodeStates: {}, ...more };
}

/** Serves runs, of which the user's waiting ones succeed when they continue. */
function agentService(runs: ReturnType<typeof run>[]) {
  return startBackend({
    [`GET ${WORKFLOWS}`]: () => ({ workflows: [] }),
    [`GET ${WORKFLOWS}/runs`]: ({ query }) => ({
      runs: runs.filter((r) => (!query.get("status") || r.status === query.get("status")) && (!query.get("mine") || r.triggeredBy === "alice")),
    }),
    ...Object.fromEntries(
      runs.map((r) => [`POST ${WORKFLOWS}/runs/${r.id}/continue`, () => Object.assign(r, { status: "SUCCEEDED", resumedBy: "alice" })]),
    ),
  });
}

const continued = (backend: ReturnType<typeof startBackend>) =>
  backend.requests.filter((r) => r.path.endsWith("/continue")).map((r) => r.path.split("/").at(-2));

afterEach(() => vi.unstubAllGlobals());

describe("approved workflow runs that wait for whoever started them", () => {
  it("go on when the user opens the page, and only theirs", async () => {
    const backend = agentService([
      run("r1", "WAITING_FOR_REQUESTER"),
      run("r2", "WAITING_FOR_REQUESTER", { triggeredBy: "bob" }),
      run("r3", "WAITING_APPROVAL"),
      run("r4", "WAITING_FOR_REQUESTER"),
    ]);
    renderPage(<AgentWorkflowBuilder ontology={ontology} session={session} />);
    await waitFor(() => expect(continued(backend)).toEqual(["r1", "r4"]));
    expect(await screen.findAllByText("SUCCEEDED")).toHaveLength(2);
    screen.getByText("WAITING_FOR_REQUESTER");
  });

  it("ask first when an agent started them for the user", async () => {
    const backend = agentService([run("r1", "WAITING_FOR_REQUESTER", { startedVia: "agent:helper" })]);
    renderPage(<AgentWorkflowBuilder ontology={ontology} session={session} />);
    await userEvent.click(await screen.findByText("flow-r1"));
    expect((await screen.findByTestId("wf-requester-banner")).textContent).toContain("agent:helper");
    expect(continued(backend)).toEqual([]);
    await userEvent.click(screen.getByTestId("wf-continue-btn"));
    await waitFor(() => expect(continued(backend)).toEqual(["r1"]));
    await waitFor(() => expect(screen.queryByTestId("wf-requester-banner")).toBeNull());
  });

  it("offer nothing to do to the approver", async () => {
    const backend = agentService([run("r2", "WAITING_FOR_REQUESTER", { triggeredBy: "bob" })]);
    renderPage(<AgentWorkflowBuilder ontology={ontology} session={session} />);
    await userEvent.click(await screen.findByText("flow-r2"));
    expect((await screen.findByTestId("wf-requester-banner")).textContent).toContain("when they open this page");
    expect(screen.queryByTestId("wf-continue-btn")).toBeNull();
    expect(continued(backend)).toEqual([]);
  });
});
