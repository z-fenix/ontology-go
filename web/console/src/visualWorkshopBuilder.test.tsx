import { fireEvent, screen } from "@testing-library/react";
import { useState } from "react";
import { beforeEach, describe, expect, it, vi } from "vitest";
import { parse } from "yaml";
import { VisualWorkshopBuilder } from "./components/VisualWorkshopBuilder";
import { setAppLocale } from "./i18n";
import { ontology, renderPage, session } from "./testing/fixtures";
import type { WorkshopAppSpec } from "./types";
import { parseWorkshopAppYaml, serializeWorkshopAppYaml, updateWorkshopAppYaml } from "./utils/workshopYaml";

vi.mock("./views/ViewEngine", () => ({ WorkshopAppRenderer: () => null }));

type Json = Record<string, any>;

const exampleFiles = Object.entries(import.meta.glob<string>("../../../examples/*/views/*.yaml", { query: "?raw", import: "default", eager: true })).filter(([, text]) =>
  /^workshopApps?:/m.test(text),
);
const schemas = Object.fromEntries(
  Object.entries(import.meta.glob<string>("../../../schemas/*.schema.json", { query: "?raw", import: "default", eager: true })).map(([path, text]) => [path.split("/").pop()!, JSON.parse(text)]),
);

/** Opens the builder on a file and returns its current text. */
function openBuilder(text: string): () => string {
  let current = text;
  function Page() {
    const [yamlText, setYamlText] = useState(text);
    return (
      <VisualWorkshopBuilder
        yamlText={yamlText}
        readOnly={false}
        ontology={ontology}
        session={session}
        onChangeYaml={(next) => {
          current = next;
          setYamlText(next);
        }}
      />
    );
  }
  renderPage(<Page />);
  return () => current;
}

const firstApp = (doc: Json): Json => doc.workshopApps?.[0] ?? doc.workshopApp;
const firstWidgets = (app: Json): Json[] => app.pages?.[0].widgets ?? app.widgets;

/** The control under a label: labels of the builder are not tied to their controls. */
function field(label: string): HTMLInputElement {
  return screen.getAllByText(label, { exact: true })[0].parentElement!.querySelector("input, textarea, select")!;
}

function enter(label: string, value: string) {
  fireEvent.change(field(label), { target: { value } });
}

function changedLines(before: string, after: string): string[] {
  const old = before.split("\n");
  return after.split("\n").filter((line) => !old.includes(line));
}

let samples = 0;

/** One value for every field that the schema allows. */
function sampleOf(schema: Json, name = "field"): unknown {
  if (schema.$ref) {
    const [file, pointer] = (schema.$ref as string).split("#/$defs/");
    return sampleOf(schemas[file].$defs[pointer], name);
  }
  if (schema.enum) return schema.enum[0];
  if (schema.const !== undefined) return schema.const;
  const variant = schema.oneOf?.[0] ?? (schema.properties ? undefined : schema.anyOf?.[0]);
  if (variant) return sampleOf(variant, name);
  switch (Array.isArray(schema.type) ? schema.type[0] : schema.type) {
    case "object": {
      const out: Json = {};
      for (const [key, value] of Object.entries<Json>(schema.properties ?? {})) out[key] = sampleOf(value, key);
      if (typeof schema.additionalProperties === "object") out.anyKey = sampleOf(schema.additionalProperties, "anyKey");
      return Object.keys(out).length > 0 ? out : { nested: { list: [1, "two", null], flag: false } };
    }
    case "array":
      return [sampleOf(schema.items, name), sampleOf(schema.items, name)];
    case "boolean":
      return true;
    case "integer":
    case "number":
      return schema.minimum ?? 7;
    case "string":
      return `${name}: "text" # ${++samples}`;
    default:
      return "007";
  }
}

beforeEach(async () => {
  await setAppLocale("en-US");
});

describe("editing a Workshop app in the visual builder", () => {
  it("covers every example app", () => {
    expect(exampleFiles.length).toBeGreaterThanOrEqual(3);
  });

  it.each(exampleFiles)("changes only the edited value of %s", (_path, text) => {
    const file = openBuilder(text);
    enter("Display Name", "Renamed app");

    const expected = parse(text);
    firstApp(expected).displayName = "Renamed app";
    expect(parse(file())).toEqual(expected);
    expect(changedLines(text, file())).toHaveLength(1);
    expect(file().split("\n")).toHaveLength(text.split("\n").length);
  });

  it.each(exampleFiles)("changes only the edited widget of %s", (_path, text) => {
    const file = openBuilder(text);
    enter("Title", "Renamed widget");

    const expected = parse(text);
    firstWidgets(firstApp(expected))[0].title = "Renamed widget";
    expect(parse(file())).toEqual(expected);
  });

  it.each(["pages", "widgets"])("keeps every field of the schema in an app with %s", (layout) => {
    const app = sampleOf({ $ref: "views.schema.json#/$defs/workshopApp" }) as Json;
    delete app[layout === "pages" ? "widgets" : "pages"];
    const widget = firstWidgets(app)[0];
    // A guard for the generator itself: these are nested deeply or were lost before.
    expect(Object.keys(widget)).toEqual(expect.arrayContaining(["layers", "queue", "bulkActions", "inlineEdit", "visibleWhen", "pivot"]));
    expect(widget.layers[0].events.onRowClick[0].variableBindings).toBeTruthy();

    const file = openBuilder(JSON.stringify({ workshopApps: [app] }, null, 2));
    enter("Title", "Renamed widget");
    widget.title = "Renamed widget";
    expect(parse(file())).toEqual({ workshopApps: [app] });
  });

  const twoApps = `# Owned by the fleet team
workshopApps:
  - apiName: fleet
    displayName: Fleet # shown in the menu
    variables:
      - { name: aircraft, kind: objectSet, objectType: Aircraft, live: true }
    widgets:
      # The first thing people look at
      - id: summary
        kind: markdown_card
        markdownTemplate: |
          ### Summary
          - Aircraft: **{{aircraft.count}}**
      - id: list
        kind: object_table
        inputVariable: aircraft
        columns: [
          tailNumber,
          status
        ]
        multiSelect: true
  - apiName: hangars
    displayName: Hangars
    widgets:
      - { id: list, kind: object_list, objectType: Hangar }
objectViews:
  - { apiName: aircraftView, objectType: Aircraft }
`;

  it("keeps comments, text blocks, other apps and other definitions of the file", () => {
    const file = openBuilder(twoApps);
    enter("Display Name", "Fleet overview");
    const expected = parse(twoApps);
    expected.workshopApps[0].displayName = "Fleet overview";
    expect(parse(file())).toEqual(expected);
    for (const kept of ["# Owned by the fleet team", "Fleet overview # shown in the menu", "# The first thing people look at", "markdownTemplate: |\n"]) {
      expect(file()).toContain(kept);
    }
  });

  it("moves, removes and adds widgets without touching the others", () => {
    const file = openBuilder(twoApps);
    const [summary, list] = parse(twoApps).workshopApps[0].widgets;
    const widgets = () => parse(file()).workshopApps[0].widgets;

    fireEvent.click(screen.getAllByTitle("Move down")[0]);
    expect(widgets()).toEqual([list, summary]);
    fireEvent.click(screen.getAllByTitle("Remove widget")[0]);
    expect(widgets()).toEqual([summary]);
    fireEvent.click(screen.getByRole("button", { name: "object table" }));
    expect(widgets()).toHaveLength(2);
    expect(widgets()[0]).toEqual(summary);
    expect(widgets()[1]).toMatchObject({ kind: "object_table", inputVariable: "aircraft" });
    expect(parse(file()).workshopApps[1]).toEqual(parse(twoApps).workshopApps[1]);
  });

  it("keeps the widgets when a second page is added", () => {
    const file = openBuilder(twoApps);
    fireEvent.click(screen.getByTestId("builder-add-page-btn"));
    const app = parse(file()).workshopApps[0];
    expect(app.widgets).toBeUndefined();
    expect(app.pages.map((page: Json) => page.id)).toEqual(["main", "page2"]);
    expect(app.pages[0].widgets).toEqual(parse(twoApps).workshopApps[0].widgets);
    expect(file()).toContain("# The first thing people look at");
  });

  it("keeps widgets that stand beside the pages", () => {
    const app = { apiName: "fleet", displayName: "Fleet", pages: [{ id: "main", title: "Main", widgets: [{ id: "a", kind: "map" }] }], widgets: [{ id: "b", kind: "map" }] };
    const file = openBuilder(JSON.stringify({ workshopApp: app }));
    enter("Title", "Map");
    expect(parse(file()).workshopApp.widgets).toEqual(app.widgets);
  });

  it("asks for the source mode when the file is not valid YAML", () => {
    openBuilder("workshopApp:\n  apiName: fleet\n  widgets: [\n");
    expect(screen.getByText("Cannot parse WorkshopApp YAML")).toBeTruthy();
  });
});

describe("writing Workshop YAML", () => {
  const edit = (text: string, change: (app: WorkshopAppSpec) => Partial<WorkshopAppSpec>) => {
    const { app } = parseWorkshopAppYaml(text)!;
    return updateWorkshopAppYaml(text, { ...app, ...change(app) });
  };
  const rename = () => ({ displayName: "New" });

  it("returns the same text when nothing was edited", () => {
    for (const [, text] of exampleFiles) expect(edit(text, () => ({}))).toBe(text);
  });

  it("keeps the notation of values and lists that were not edited", () => {
    const text = `workshopApp:
  apiName: fleet
  displayName: Old
  variables:
  - name: code
    kind: scalar
    defaultValue: 010
  - name: serial
    kind: scalar
    defaultValue: 12345678901234567890
  - { name: from, kind: scalar, defaultValue: 2024-01-01 }
  widgets:
  - {id: a, kind: object_table, columns: [ status, 'tail' ], config: { empty: null, text: "" }}
`;
    expect(edit(text, rename)).toBe(text.replace("Old", "New"));
  });

  it("writes an empty value inside braces so that every reader finds its key", () => {
    const text = "workshopApp:\n  apiName: fleet\n  displayName: Old\n  widgets:\n    - {id: a, kind: custom, config: {first: , last: }}\n";
    expect(edit(text, rename)).toBe(text.replace("Old", "New").replace("first: , last: ", "first: null, last: null"));
  });

  it("quotes new texts that would be read as another type", () => {
    for (const value of ["true", "yes", "007", "1_000", "2024-01-01", "null", "~", "a: b", "- a", "{{row.pk}}", "# a", " a ", "a\n  b\n"]) {
      const text = edit("workshopApp:\n  apiName: fleet\n  displayName: Old\n  widgets: []\n", () => ({
        displayName: value,
        variables: [{ name: "v", kind: "scalar", defaultValue: value }],
      }));
      for (const schema of ["core", "yaml-1.1"] as const) {
        const app = parse(text, { schema }).workshopApp;
        expect([app.displayName, app.variables[0].defaultValue]).toEqual([value, value]);
      }
    }
  });

  it("removes a field that was cleared and keeps a cleared text in its place", () => {
    const text = "workshopApp:\n  apiName: fleet\n  description: Old\n  widgets:\n    - id: a\n      title: A\n      kind: map\n      columns: [b]\n      metric: { op: count, field: b }\n";
    const after = edit(text, (app) => ({
      description: "",
      widgets: [{ ...app.widgets![0], columns: [], metric: { op: "count", field: undefined } }],
    }));
    expect(after).toBe('workshopApp:\n  apiName: fleet\n  description: ""\n  widgets:\n    - id: a\n      title: A\n      kind: map\n      metric: { op: count }\n');
  });

  it("changes one use of an anchor only", () => {
    const text = `workshopApps:
  - apiName: fleet
    displayName: Fleet
    widgets:
      - &table { id: a, kind: object_table, columns: &cols [b, c] }
      - { <<: *table, id: d }
  - apiName: other
    widgets:
      - { id: e, kind: object_table, columns: *cols }
`;
    const after = parse(edit(text, (app) => ({ widgets: [{ ...app.widgets![0], columns: ["z"] }, app.widgets![1]] })));
    expect(after.workshopApps[0].widgets).toEqual([
      { id: "a", kind: "object_table", columns: ["z"] },
      { id: "d", kind: "object_table", columns: ["b", "c"] },
    ]);
    expect(after.workshopApps[1].widgets[0].columns).toEqual(["b", "c"]);
  });

  it("does not open or change a text that it cannot read", () => {
    for (const text of ["", "workshopApps: []", "workshopApp: *missing", "workshopApp:\n  apiName: a\n  apiName: b\n", "objectView: {}", "- a"]) {
      expect(parseWorkshopAppYaml(text)).toBeNull();
      expect(updateWorkshopAppYaml(text, { apiName: "a", displayName: "A" } as WorkshopAppSpec)).toBe(text);
    }
  });

  it("writes a new app without its empty fields", () => {
    const app = {
      apiName: "analysis",
      displayName: "Analysis",
      description: "",
      variables: [{ name: "set", kind: "objectSet", objectType: "Aircraft" }],
      widgets: [{ id: "a", kind: "metric_card", title: undefined, columns: [], metric: { op: "avg", field: "hours" } }],
    } as unknown as WorkshopAppSpec;
    const expected = {
      apiName: "analysis",
      displayName: "Analysis",
      variables: [{ name: "set", kind: "objectSet", objectType: "Aircraft" }],
      widgets: [{ id: "a", kind: "metric_card", metric: { op: "avg", field: "hours" } }],
    };
    expect(parse(serializeWorkshopAppYaml(app))).toEqual({ workshopApps: [expected] });
    expect(parse(serializeWorkshopAppYaml(app, false))).toEqual({ workshopApp: expected });
  });

  it("round-trips quiver_card, pivot_table, object_list, and aip_agent widgets losslessly while preserving comments", () => {
    const src = `# Operations Workbench v1.0
workshopApp:
  apiName: opsHub
  displayName: Ops Hub
  variables:
    - name: orders
      kind: objectSet
      objectType: WorkOrder
    - name: selectedOrder
      kind: selectedObject
      objectType: WorkOrder
  widgets:
    - id: q1
      kind: quiver_card
      title: Status Breakdown
      quiverCard:
        boardId: qb_ops
        cardId: card_status
        cardKind: aggregate_chart
        objectType: WorkOrder
        chartType: donut
        groupBy: status
        metricOp: countDistinct
        metricField: id
        parameterBindings:
          region: activeRegion
      events:
        onChartClick:
          - kind: setVariable
            targetVariable: orders
            filterField: status
            value: "{{clicked.group}}"
    - id: p1
      kind: pivot_table
      title: Priority x Status
      inputVariable: orders
      pivot:
        rowProperty: priority
        columnProperty: status
        metricOp: p95
        metricField: estimatedHours
        unit: h
    - id: l1
      kind: object_list
      title: Work Order Feed
      inputVariable: orders
      outputVariable: selectedOrder
      columns: [id, title, status]
      events:
        onRowClick:
          - kind: openDrawer
            objectView: workOrderDetail
    - id: a1
      kind: aip_agent
      title: Ops Copilot
      agentType: mroCopilot
      contextVariables: [orders, selectedOrder]
`;
    const edited = edit(src, (app) => ({
      widgets: app.widgets!.map((w) => {
        if (w.id === "q1") {
          return {
            ...w,
            quiverCard: { ...w.quiverCard, chartType: "bar", parameterBindings: { region: "activeRegion", status: "selectedStatus" } },
          };
        }
        if (w.id === "p1") {
          return { ...w, pivot: { ...w.pivot!, metricOp: "sum", unit: "hrs" } };
        }
        if (w.id === "l1") {
          return { ...w, columns: ["id", "title", "priority", "status"] };
        }
        if (w.id === "a1") {
          return { ...w, agentType: "fleetCopilot", contextVariables: ["orders"] };
        }
        return w;
      }),
    }));

    expect(edited).toContain("# Operations Workbench v1.0");
    const reparsed = parseWorkshopAppYaml(edited);
    expect(reparsed).not.toBeNull();
    const byId = Object.fromEntries((reparsed!.app.widgets ?? []).map((w) => [w.id, w]));
    expect(byId.q1.quiverCard?.chartType).toBe("bar");
    expect(byId.q1.quiverCard?.parameterBindings).toEqual({ region: "activeRegion", status: "selectedStatus" });
    expect(byId.q1.events?.onChartClick?.[0]).toMatchObject({ kind: "setVariable", targetVariable: "orders", filterField: "status" });
    expect(byId.p1.pivot).toMatchObject({ rowProperty: "priority", columnProperty: "status", metricOp: "sum", metricField: "estimatedHours", unit: "hrs" });
    expect(byId.l1.columns).toEqual(["id", "title", "priority", "status"]);
    expect(byId.l1.events?.onRowClick?.[0]?.kind).toBe("openDrawer");
    expect(byId.a1.agentType).toBe("fleetCopilot");
    expect(byId.a1.contextVariables).toEqual(["orders"]);
  });
});
