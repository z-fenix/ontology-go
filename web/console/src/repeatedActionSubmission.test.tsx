import { fireEvent, screen, waitFor, within } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { describe, expect, it } from "vitest";
import { GovernedActionForm } from "./components/GovernedActionForm";
import { ObjectExplorerView } from "./modules/ObjectExplorerView";
import { VertexScenarioView } from "./modules/VertexScenarioView";
import { startBackend } from "./testing/backend";
import { ontology as fleet, renderPage, session } from "./testing/fixtures";
import type { CompiledOntology, ObjectView, WorkshopAppSpec, WorkshopWidgetSpec } from "./types";
import { WorkshopEditableGridWidget, WorkshopGanttWidget, WorkshopKanbanWidget } from "./views/AdvancedWorkshopWidgets";
import { WorkshopAppRenderer } from "./views/ViewEngine";
import { WorkshopOperationalQueueWidget } from "./views/WorkshopSpatialAndQueueWidgets";
import { WorkshopObjectTableWidget } from "./views/WorkshopTableOps";
import { WorkshopTreeTableWidget } from "./views/WorkshopTreeTableWidget";

const QUERY = "/query/api/v1/ontologies/fleet";
const ACTION = "/action/api/v1/ontologies/fleet";

const ontology = {
  ...fleet,
  actionTypes: {
    registerAircraft: {
      apiName: "registerAircraft",
      parameters: {
        tail: { apiName: "tail", type: { kind: "primitive", base: "string" }, required: true },
        base: { apiName: "base", type: { kind: "primitive", base: "string" } },
      },
      paramOrder: ["tail", "base"],
      rules: [{ createObject: { type: "Aircraft" } }],
    },
    setStatus: {
      apiName: "setStatus",
      parameters: {
        aircraft: { apiName: "aircraft", type: { kind: "objectRef", objectType: "Aircraft" } },
        status: { apiName: "status", type: { kind: "primitive", base: "string" } },
      },
      paramOrder: ["aircraft", "status"],
      rules: [],
    },
  },
} as unknown as CompiledOntology;

const applyPath = (action: string) => `${ACTION}/actions/${action}/apply`;

const answerLost = () => Promise.reject(new TypeError("Failed to fetch"));
const applied = () => ({ status: "COMMITTED", actionRid: "ri.action-run.7" });
const refused = (status: number, errorCode: string, details?: Record<string, unknown>) => () =>
  new Response(JSON.stringify({ errorCode, message: `refused: ${errorCode}`, details }), { status });

/** Answers the submissions one after another and tells which key each one carried. */
function answerInTurn(answers: Array<() => unknown>, routes: Parameters<typeof startBackend>[0] = {}, action = "registerAircraft") {
  const submissions = () => backend.to("POST", applyPath(action));
  const backend = startBackend({ ...routes, [`POST ${applyPath(action)}`]: () => answers[submissions().length - 1]() });
  return {
    submissions,
    keys: () => submissions().map((r) => r.headers.get("Idempotency-Key")),
    /** Performs a submission and waits until the page has its answer and accepts the next one. */
    submit: async (button: () => HTMLElement) => {
      const before = submissions().length;
      await waitFor(() => expect((button() as HTMLButtonElement).disabled).toBe(false));
      fireEvent.click(button());
      await waitFor(() => expect(submissions()).toHaveLength(before + 1));
    },
  };
}

describe("submitting an action form again", () => {
  const showForm = () =>
    renderPage(
      <GovernedActionForm
        ontology={ontology}
        session={session}
        action={ontology.actionTypes.registerAircraft}
        initialValues={{ tail: "9V-SKA" }}
      />,
    );
  const apply = () => screen.getByTestId("action-apply-registerAircraft");
  const enterBase = (value: string) =>
    fireEvent.change(screen.getByTestId("action-param-registerAircraft-base"), { target: { value } });
  const schedule = async (at: string) => {
    if (!screen.queryByTestId("action-schedule-input-registerAircraft")) {
      await userEvent.click(screen.getByTestId("action-schedule-toggle-registerAircraft"));
    }
    fireEvent.change(screen.getByTestId("action-schedule-input-registerAircraft"), { target: { value: at } });
  };

  it.each([
    ["the connection broke", answerLost],
    ["a gateway gave up waiting", () => new Response("upstream timed out", { status: 504 })],
  ])("repeats the key when %s", async (_what, lost) => {
    const { submit, keys } = answerInTurn([lost, lost, applied]);
    showForm();
    await submit(apply);
    await submit(apply);
    await submit(apply);
    expect(await screen.findByText(/ri\.action-run\.7/)).toBeTruthy();
    expect(keys()[0]).toBeTruthy();
    expect(new Set(keys()).size).toBe(1);
  });

  it("repeats the key and the time of a scheduled action", async () => {
    const { submit, keys, submissions } = answerInTurn([
      answerLost,
      () => ({ status: "SCHEDULED", scheduledActionId: "sched_1", scheduledAt: "2130-01-01T12:00:00Z" }),
    ]);
    showForm();
    await schedule("2130-01-01T12:00");
    await submit(apply);
    await submit(apply);
    expect(await screen.findByText(/sched_1/)).toBeTruthy();
    expect(keys()[0]).toBeTruthy();
    expect(keys()[1]).toBe(keys()[0]);
    expect(submissions()[1].body).toEqual(submissions()[0].body);
  });

  it("keeps the key while the server refuses the repetition without saying what became of the first submission", async () => {
    const { submit, keys } = answerInTurn([answerLost, refused(429, "RATE_LIMITED"), applied]);
    showForm();
    await submit(apply);
    await submit(apply);
    await submit(apply);
    expect(keys()[0]).toBeTruthy();
    expect(new Set(keys()).size).toBe(1);
  });

  it("uses a new key once a parameter or the scheduled time has changed", async () => {
    const { submit, keys } = answerInTurn([answerLost, answerLost, answerLost, answerLost]);
    showForm();
    await submit(apply);
    enterBase("SIN");
    await submit(apply);
    await schedule("2130-01-01T12:00");
    await submit(apply);
    await schedule("2130-01-01T12:30");
    await submit(apply);
    expect(keys().every(Boolean)).toBe(true);
    expect(new Set(keys()).size).toBe(4);
  });

  it("runs the action again with the same values after a success", async () => {
    const { submit, keys, submissions } = answerInTurn([applied, applied]);
    showForm();
    await submit(apply);
    await submit(apply);
    expect(submissions()[1].body).toEqual(submissions()[0].body);
    expect(keys().every(Boolean)).toBe(true);
    expect(keys()[1]).not.toBe(keys()[0]);
  });

  it.each([
    ["the key was used for something else", refused(409, "IDEMPOTENCY_KEY_REUSED")],
    ["the earlier run failed", refused(409, "ACTION_RUN_FAILED", { actionRid: "ri.action-run.6" })],
    ["this run ended with a failed write-back", refused(424, "WRITEBACK_FAILED", { actionRid: "ri.action-run.6" })],
    ["this run could not start its write-back", refused(503, "WORKFLOW_UNAVAILABLE")],
  ])("uses a new key after the answer that %s", async (_what, answer) => {
    const { submit, keys } = answerInTurn([answerLost, answer, applied]);
    showForm();
    await submit(apply);
    await submit(apply);
    await submit(apply);
    expect(await screen.findByText(/ri\.action-run\.7/)).toBeTruthy();
    expect(keys()[0]).toBeTruthy();
    expect(keys()[1]).toBe(keys()[0]);
    expect(keys()[2]).toBeTruthy();
    expect(keys()[2]).not.toBe(keys()[0]);
  });
});

describe("the other places that submit one entry at a time", () => {
  const aircraft: ObjectView = {
    type: "Aircraft",
    pk: "9V-SKA",
    rid: "ri.aircraft.1",
    version: 1,
    properties: { tail: "9V-SKA", base: "SIN" },
  };
  const search = { [`POST ${QUERY}/objects/Aircraft/search`]: () => ({ data: [aircraft] }) };
  const inlineEdit = [{ property: "base", actionType: "registerAircraft", objectParam: "tail", valueParam: "base" }];
  const table = { ontology, session, locale: "en-US" as const, title: "Aircraft", selectedRow: null, onSelectRow: () => {}, onRefresh: () => {} };

  async function expectSafeRepetition(show: () => Promise<() => HTMLElement>) {
    const { submit, keys, submissions } = answerInTurn([answerLost, applied], {
      ...search,
      [`GET ${ACTION}/scenarios`]: () => ({ data: [] }),
      [`POST ${ACTION}/actions/registerAircraft/validate`]: () => ({ status: "VALID" }),
    });
    const button = await show();
    await submit(button);
    await submit(button);
    expect(submissions()[1].body).toEqual(submissions()[0].body);
    expect(keys()[0]).toBeTruthy();
    expect(keys()[1]).toBe(keys()[0]);
  }

  it("creates an object once from the object explorer", () =>
    expectSafeRepetition(async () => {
      renderPage(<ObjectExplorerView ontology={ontology} session={session} onOpenInVertex={() => {}} />);
      await screen.findAllByText("9V-SKA");
      await userEvent.click(screen.getByRole("button", { name: "New Object" }));
      const tail = screen.getByText("(tail)").closest("label")!.parentElement!;
      await userEvent.type(within(tail).getByRole("textbox"), "9V-SKB");
      return () => screen.getByRole("button", { name: "Create" });
    }));

  it("saves an edited table cell once", () =>
    expectSafeRepetition(async () => {
      renderPage(
        <WorkshopObjectTableWidget
          {...table}
          widget={{ id: "tbl", kind: "object_table", objectType: "Aircraft", columns: ["tail", "base"], inlineEdit }}
          rows={[aircraft]}
          loading={false}
        />,
      );
      await userEvent.click(screen.getByTestId("workshop-inline-cell-9V-SKA-base"));
      return () => screen.getByTestId("workshop-inline-save-9V-SKA-base");
    }));

  it("saves an edited tree cell once", () =>
    expectSafeRepetition(async () => {
      renderPage(
        <WorkshopTreeTableWidget
          {...table}
          widget={{ id: "tree", kind: "tree_table", parentProperty: "parent", columns: ["tail", "base"], inlineEdit }}
          objectType="Aircraft"
          refreshTick={1}
        />,
      );
      const row = await screen.findByTestId("tree-row-9V-SKA");
      await userEvent.click(within(row).getByText("SIN"));
      return () => within(row).getAllByRole("button").at(-2)!;
    }));

  it("applies an action once from the graph", () =>
    expectSafeRepetition(async () => {
      renderPage(<VertexScenarioView ontology={ontology} session={session} onActivateScenario={() => {}} />);
      await userEvent.click(await screen.findByRole("button", { name: /Simulate/ }));
      return () => screen.getByRole("button", { name: "Apply to Main" });
    }));
});

describe("running actions on the objects of a Workshop page", () => {
  const aircraft = (pk: string): ObjectView => ({
    type: "Aircraft",
    pk,
    rid: `ri.aircraft.${pk}`,
    version: 1,
    properties: { tail: pk, base: "SIN", status: "ACTIVE", dueAt: "2130-01-01T00:00:00Z" },
  });
  const rows = [aircraft("9V-SKA"), aircraft("9V-SKB"), aircraft("9V-SKC")];
  const [first, second, third] = rows.map((r) => r.pk);

  const answerStatusChanges = (answers: Array<() => unknown>) => {
    const { submissions, keys } = answerInTurn(answers, { [`POST ${QUERY}/objects/Aircraft/search`]: () => ({ data: rows }) }, "setStatus");
    return {
      keys,
      submissions,
      /** Performs a step on the page and waits until its actions were submitted. */
      submit: async (step: () => void | Promise<void>, count = 1) => {
        const before = submissions().length;
        await step();
        await waitFor(() => expect(submissions()).toHaveLength(before + count));
      },
    };
  };

  const ready = async (testId: string) => {
    const el = (await screen.findByTestId(testId)) as HTMLButtonElement;
    await waitFor(() => expect(el.disabled).toBe(false));
    return el;
  };
  const click = async (testId: string) => void fireEvent.click(await ready(testId));
  const choose = async (testId: string, value: string) => void fireEvent.change(await ready(testId), { target: { value } });

  const board = {
    ontology,
    session,
    title: "Fleet",
    setState: { rows, objectType: "Aircraft" } as never,
    selected: null,
    onSelect: () => {},
    onRefresh: () => {},
  };
  const widget = (kind: string, config: Partial<WorkshopWidgetSpec> = {}): WorkshopWidgetSpec => ({
    id: "board",
    kind,
    objectType: "Aircraft",
    actionType: "setStatus",
    objectParam: "aircraft",
    statusParam: "status",
    ...config,
  });
  const showGrid = () =>
    renderPage(<WorkshopEditableGridWidget {...board} widget={widget("editable_grid", { columns: ["tail", "status"], editableColumns: ["status"] })} />);
  const showBoard = () => renderPage(<WorkshopKanbanWidget {...board} widget={widget("kanban_board", { groupByProperty: "status" })} />);

  const runStatus = (id: string, status: string, aircraftParam?: string) => ({
    id,
    label: id,
    events: [
      {
        kind: "runAction",
        actionType: "setStatus",
        paramBindings: { status, ...(aircraftParam ? { aircraft: aircraftParam } : {}) },
      },
    ],
  });
  const showPage = (onRowClick?: WorkshopWidgetSpec["events"]) => {
    const app: WorkshopAppSpec = {
      apiName: "fleetDesk",
      displayName: "Fleet Desk",
      variables: [
        { name: "fleet", kind: "objectSet", objectType: "Aircraft" },
        { name: "selected", kind: "selectedObject", objectType: "Aircraft" },
      ],
      widgets: [
        { id: "tbl", kind: "object_table", inputVariable: "fleet", outputVariable: "selected", columns: ["tail"], events: onRowClick },
        {
          id: "ops",
          kind: "button_group",
          buttons: [
            runStatus("ground", "'GROUNDED'", "{{vars.selected}}"),
            runStatus("release", "'ACTIVE'", "{{vars.selected}}"),
            runStatus("releaseAll", "'ACTIVE'"),
          ],
        },
      ],
    };
    renderPage(<WorkshopAppRenderer ontology={{ ...ontology, workshopApps: { fleetDesk: app } }} session={session} appSpec={app} />);
  };
  const clickRow = async (pk: string) => void fireEvent.click((await screen.findAllByText(pk))[0].closest("tr")!);

  const widgets: Array<[string, () => unknown, (pk: string) => Promise<void>]> = [
    ["a kanban board", showBoard, (pk) => choose(`kanban-move-${pk}`, "GROUNDED")],
    [
      "a timeline",
      () => renderPage(<WorkshopGanttWidget {...board} widget={widget("gantt_timeline", { startProperty: "dueAt", editable: true, startParam: "status" })} />),
      async (pk) => {
        await click(`gantt-edit-${pk}`);
        await click("gantt-edit-save-btn");
      },
    ],
    [
      "an editable grid",
      showGrid,
      async (pk) => {
        await choose(`editable-cell-${pk}-status`, "GROUNDED");
        await click(`editable-save-${pk}`);
      },
    ],
    [
      "a work queue",
      () =>
        renderPage(
          <WorkshopOperationalQueueWidget
            ontology={ontology}
            session={session}
            title="Queue"
            objectType={ontology.objectTypes.Aircraft}
            rows={rows}
            widget={widget("operational_queue", {
              queue: { slaDueProperty: "dueAt", resolveAction: { actionType: "setStatus", objectParam: "aircraft" } },
            })}
          />,
        ),
      (pk) => click(`queue-resolve-btn-${pk}`),
    ],
    [
      "a click on a row",
      () => showPage({ onRowClick: [{ kind: "runAction", actionType: "setStatus", paramBindings: { aircraft: "{{row}}" } }] }),
      clickRow,
    ],
    [
      "a button for the selected object",
      showPage,
      async (pk) => {
        await clickRow(pk);
        await click("workshop-btn-ground");
      },
    ],
  ];

  it.each(widgets)("%s repeats the key of an object after another one was changed", async (_name, show, change) => {
    const { submit, keys, submissions } = answerStatusChanges([answerLost, applied, applied, applied]);
    show();
    await submit(() => change(first));
    await submit(() => change(second));
    await submit(() => change(first));
    expect(submissions()[2].body).toEqual(submissions()[0].body);
    expect(keys().every(Boolean)).toBe(true);
    expect(keys()[2]).toBe(keys()[0]);
    expect(keys()[1]).not.toBe(keys()[0]);
  });

  it("commits only the rows of a grid again whose answer got lost, each with its own key", async () => {
    const { submit, keys, submissions } = answerStatusChanges([answerLost, applied, answerLost, applied, applied]);
    showGrid();
    for (const pk of [first, second, third]) await choose(`editable-cell-${pk}-status`, "GROUNDED");
    await submit(() => void fireEvent.click(screen.getByRole("button", { name: "Batch Commit (3)" })), 3);
    const again = await screen.findByRole("button", { name: "Batch Commit (2)" });
    await waitFor(() => expect((again as HTMLButtonElement).disabled).toBe(false));
    await submit(() => void fireEvent.click(again), 2);

    expect(submissions().map((r) => (r.body as { parameters: { aircraft: string } }).parameters.aircraft)).toEqual([first, second, third, first, third]);
    expect(keys().every(Boolean)).toBe(true);
    expect(new Set(keys().slice(0, 3)).size).toBe(3);
    expect(keys()[3]).toBe(keys()[0]);
    expect(keys()[4]).toBe(keys()[2]);
  });

  it.each([
    ["the same object", "workshop-btn-release"],
    ["objects that the action does not name", "workshop-btn-releaseAll"],
  ])("runs an action again after another change to %s", async (_what, change) => {
    const { submit, keys, submissions } = answerStatusChanges([answerLost, applied, applied]);
    showPage();
    await clickRow(first);
    await submit(() => click("workshop-btn-ground"));
    await submit(() => click(change));
    await submit(() => click("workshop-btn-ground"));
    expect(submissions()[2].body).toEqual(submissions()[0].body);
    expect(keys().every(Boolean)).toBe(true);
    expect(new Set(keys()).size).toBe(3);
  });

  it("runs an action once if its button is clicked twice before the answer", async () => {
    const { submit, keys } = answerStatusChanges([applied, applied]);
    showPage();
    await clickRow(first);
    const button = await ready("workshop-btn-ground");
    await submit(() => {
      fireEvent.click(button);
      fireEvent.click(button);
    }, 2);
    expect(keys()[0]).toBeTruthy();
    expect(keys()[1]).toBe(keys()[0]);
  });
});
