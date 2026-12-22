import { screen, waitFor } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { afterEach, describe, expect, it, vi } from "vitest";
import { setAppLocale } from "./i18n";
import { enUS } from "./i18n/en-US";
import { zhCN } from "./i18n/zh-CN";
import { QuiverAnalysisView } from "./modules/QuiverAnalysisView";
import { WorkshopAppsView } from "./modules/WorkshopAppsView";
import { failure, startBackend } from "./testing/backend";
import { ontology as baseOntology, renderPage, session } from "./testing/fixtures";
import type { CompiledOntology, QuiverBoard, WorkshopAppSpec } from "./types";
import { parseWorkshopAppYaml, serializeWorkshopAppYaml } from "./utils/workshopYaml";
import { WorkshopAppRenderer } from "./views/ViewEngine";

const SEARCH_AIRCRAFT = "POST /query/api/v1/ontologies/fleet/objects/Aircraft/search";
const AGG_AIRCRAFT = "POST /query/api/v1/ontologies/fleet/objects/Aircraft/aggregate";
const APPLY_RESCHEDULE = "POST /action/api/v1/ontologies/fleet/actions/rescheduleAircraft/apply";
const QUIVER_BOARDS = "/query/api/v1/ontologies/fleet/quiverBoards";

const extendedOntology: CompiledOntology = {
  ...baseOntology,
  objectTypes: {
    Aircraft: {
      ...baseOntology.objectTypes.Aircraft,
      properties: {
        ...baseOntology.objectTypes.Aircraft.properties,
        dueAt: { apiName: "dueAt", displayName: "Due At", type: { base: "timestamp" } },
      },
      propertyOrder: ["tail", "base", "status", "flightHours", "dueAt"],
    },
  },
  actionTypes: {
    ...baseOntology.actionTypes,
    rescheduleAircraft: {
      apiName: "rescheduleAircraft",
      displayName: "Reschedule Aircraft",
      parameters: {
        aircraft: { apiName: "aircraft", type: { base: "string", objectType: "Aircraft" }, required: true },
        dueAt: { apiName: "dueAt", type: { base: "timestamp" }, required: true },
        base: { apiName: "base", type: { base: "string" }, required: false },
      },
      paramOrder: ["aircraft", "dueAt", "base"],
      rules: [],
    },
  },
  objectViews: {
    aircraft360: {
      apiName: "aircraft360",
      displayName: "Aircraft 360",
      objectType: "Aircraft",
      isDefault: true,
      headerKpis: [{ label: "Status", property: "status", format: "badge" }],
      propertyGroups: [{ title: "Details", properties: ["tail", "base", "flightHours"] }],
    },
  },
} as unknown as CompiledOntology;

const aircraftRows = () => ({
  data: [
    {
      type: "Aircraft",
      pk: "A-1",
      rid: "rid-a1",
      version: 1,
      properties: {
        tail: "A-1",
        base: "SIN",
        status: "ACTIVE",
        flightHours: 1200,
        dueAt: "2026-12-24T12:00:00Z",
      },
    },
    {
      type: "Aircraft",
      pk: "A-2",
      rid: "rid-a2",
      version: 1,
      properties: {
        tail: "A-2",
        base: "HND",
        status: "GROUNDED",
        flightHours: 800,
        dueAt: "2026-12-26T12:00:00Z",
      },
    },
  ],
});

const multiPageApp: WorkshopAppSpec = {
  apiName: "fleetOperations",
  displayName: "Fleet Operations",
  navigation: "tabs",
  variables: [
    { name: "fleetSet", kind: "objectSet", objectType: "Aircraft" },
    { name: "selectedAircraft", kind: "selectedObject", objectType: "Aircraft" },
  ],
  pages: [
    {
      id: "overview",
      title: "Fleet Overview",
      widgets: [
        {
          id: "navButtons",
          kind: "button_group",
          title: "Quick Actions",
          colSpan: 12,
          buttons: [
            {
              id: "goSchedule",
              label: "Open Schedule",
              variant: "primary",
              events: [{ kind: "navigatePage", pageId: "schedule" }],
            },
          ],
        },
        {
          id: "statusChart",
          kind: "chart",
          title: "Status Breakdown",
          colSpan: 6,
          inputVariable: "fleetSet",
          chart: { chartType: "bar", groupBy: "status", metricOp: "count" },
          events: {
            onChartClick: [
              {
                kind: "setVariable",
                targetVariable: "fleetSet",
                filterField: "status",
                value: "{{clicked.group}}",
              },
            ],
          },
        },
        {
          id: "fleetTable",
          kind: "object_table",
          title: "Fleet Table",
          colSpan: 6,
          inputVariable: "fleetSet",
          outputVariable: "selectedAircraft",
          columns: ["tail", "base", "status"],
          events: {
            onRowClick: [{ kind: "openDrawer", objectView: "aircraft360", title: "Aircraft 360" }],
          },
        },
      ],
    },
    {
      id: "schedule",
      title: "Maintenance Gantt",
      widgets: [
        {
          id: "fleetGantt",
          kind: "gantt_timeline",
          title: "Maintenance Schedule",
          colSpan: 12,
          inputVariable: "fleetSet",
          outputVariable: "selectedAircraft",
          groupByProperty: "base",
          startProperty: "dueAt",
          endProperty: "dueAt",
          editable: true,
          actionType: "rescheduleAircraft",
          objectParam: "aircraft",
          startParam: "dueAt",
          laneParam: "base",
          stepHours: 6,
        },
      ],
    },
  ],
};

afterEach(() => {
  vi.unstubAllGlobals();
  setAppLocale("en-US");
});

describe("Application Building bilingual symmetry, multi-page Workshop, editable Gantt, and server Quiver", () => {
  it("enforces 100% key symmetry and pure locale text across appBuilder and errors dictionaries", () => {
    const zhKeys = Object.keys(zhCN.appBuilder).sort();
    const enKeys = Object.keys(enUS.appBuilder).sort();
    expect(zhKeys).toEqual(enKeys);
    for (const k of enKeys) {
      const enVal = enUS.appBuilder[k as keyof typeof enUS.appBuilder];
      const zhVal = zhCN.appBuilder[k as keyof typeof zhCN.appBuilder];
      expect(enVal.trim().length).toBeGreaterThan(0);
      expect(zhVal.trim().length).toBeGreaterThan(0);
      expect(/[\u4e00-\u9fff]/.test(enVal)).toBe(false);
    }
    expect(Object.keys(zhCN.errors).sort()).toEqual(Object.keys(enUS.errors).sort());
  });

  it("renders multi-page Workshop with server-aggregated chart cross-filtering, drawer events, and editable Gantt commit", async () => {
    const backend = startBackend({
      [SEARCH_AIRCRAFT]: aircraftRows,
      [AGG_AIRCRAFT]: () => ({
        groups: [
          { group: { status: "ACTIVE" }, metrics: { value: 1 } },
          { group: { status: "GROUNDED" }, metrics: { value: 1 } },
        ],
        truncated: false,
      }),
      [APPLY_RESCHEDULE]: () => ({ status: "COMMITTED", actionRid: "act-reschedule-1" }),
    });

    renderPage(<WorkshopAppRenderer ontology={extendedOntology} session={session} appSpec={multiPageApp} />);

    // 1. Chart widget aggregates on server and cross-filters linked objectSet on group click.
    const groundedChip = await screen.findByTestId("chart-group-statusChart-GROUNDED");
    await userEvent.click(groundedChip);
    await waitFor(() => {
      const searchReqs = backend.to("POST", "/query/api/v1/ontologies/fleet/objects/Aircraft/search");
      const last = searchReqs.at(-1)?.body as { where?: unknown };
      expect(last?.where).toEqual({ eq: { field: "status", value: "GROUNDED" } });
    });

    // 2. Clicking a table row fires openDrawer event for the declarative 360 ObjectView.
    const rowA1 = await screen.findByTestId("workshop-row-A-1");
    await userEvent.click(rowA1);
    expect(await screen.findByTestId("workshop-drawer-object-view")).toBeTruthy();

    // 3. Button group navigatePage event switches to the Maintenance Gantt page.
    await userEvent.keyboard("{Escape}");
    await userEvent.click(screen.getByTestId("workshop-btn-goSchedule"));
    expect(await screen.findByTestId("workshop-page-schedule")).toBeTruthy();

    // 4. Editable Gantt opens exact reschedule modal and submits bound ActionType payload.
    const editBtn = await screen.findByTestId("gantt-edit-A-1");
    await userEvent.click(editBtn);
    const startInput = await screen.findByTestId("gantt-edit-start-input");
    await userEvent.clear(startInput);
    await userEvent.type(startInput, "2026-12-28T09:30");
    await userEvent.click(screen.getByTestId("gantt-edit-save-btn"));

    await waitFor(() => {
      const applies = backend.to("POST", "/action/api/v1/ontologies/fleet/actions/rescheduleAircraft/apply");
      expect(applies.length).toBe(1);
      const body = applies[0].body as { parameters?: Record<string, unknown> };
      expect(body.parameters?.aircraft).toBe("A-1");
      expect(String(body.parameters?.dueAt)).toContain("2026-12-28");
    });
  });

  it("renders server-enforced APP_ACCESS_DENIED callout when deep-linking to a restricted app", async () => {
    startBackend({
      "GET /oms/api/v1/ontologies/fleet/workshopApps/adminOnlyApp": () =>
        failure(403, "you do not satisfy the access policy"),
    });

    renderPage(
      <WorkshopAppsView
        ontology={{ ...extendedOntology, workshopApps: {} }}
        session={session}
        initialAppName="adminOnlyApp"
      />,
    );

    const denied = await screen.findByTestId("workshop-app-access-denied");
    expect(denied.textContent).toContain("Application Access Denied");
  });

  it("persists Quiver boards on the server with share ACLs and zero localStorage usage", async () => {
    const boards: QuiverBoard[] = [
      {
        boardId: "qvb_viewer_1",
        ontology: "fleet",
        name: "Shared Executive Overview",
        description: "Org read-only board",
        tags: [],
        visibility: "ORG",
        cards: [{ id: "c1", kind: "base", title: "Base Aircraft", objectType: "Aircraft" }],
        createdBy: "bob",
        createdAt: "2026-12-22T00:00:00Z",
        updatedAt: "2026-12-22T00:00:00Z",
        myRole: "VIEWER",
      },
    ];

    const backend = startBackend({
      "POST /query/api/v1/ontologies/fleet/objectSets/search": aircraftRows,
      "POST /query/api/v1/ontologies/fleet/objectSets/aggregate": () => ({ groups: [], truncated: false }),
      [`GET ${QUIVER_BOARDS}`]: () => ({ data: boards }),
      [`POST ${QUIVER_BOARDS}`]: (req) => {
        const body = req.body as { name: string; cards: Array<Record<string, unknown>> };
        const created: QuiverBoard = {
          boardId: "qvb_created_1",
          ontology: "fleet",
          name: body.name,
          tags: [],
          visibility: "PRIVATE",
          cards: body.cards,
          createdBy: "alice",
          createdAt: "2026-12-22T01:00:00Z",
          updatedAt: "2026-12-22T01:00:00Z",
          myRole: "OWNER",
          shares: [],
        };
        boards.unshift(created);
        return created;
      },
      [`GET ${QUIVER_BOARDS}/qvb_created_1/shares`]: () => ({ data: [] }),
      [`PUT ${QUIVER_BOARDS}/qvb_created_1/shares`]: (req) => ({
        data: (req.body as { shares: unknown[] }).shares,
      }),
    });

    renderPage(<QuiverAnalysisView ontology={extendedOntology} session={session} />);

    // Save a new board to server.
    const nameInput = await screen.findByTestId("quiver-board-name-input");
    await userEvent.type(nameInput, "Fleet Reliability Board");
    await userEvent.click(screen.getByTestId("quiver-save-new-btn"));

    await waitFor(() => {
      const creates = backend.to("POST", QUIVER_BOARDS);
      expect(creates.length).toBe(1);
      expect((creates[0].body as { name: string }).name).toBe("Fleet Reliability Board");
    });

    // Ensure no localStorage quiver keys were written.
    expect(localStorage.getItem("quiver_boards:fleet")).toBeNull();

    // Open share modal as OWNER and grant VIEWER to sales_li.
    await userEvent.click(await screen.findByTestId("quiver-share-board-btn"));
    await userEvent.selectOptions(await screen.findByTestId("quiver-share-visibility"), "SHARED");
    await userEvent.type(screen.getByTestId("quiver-share-principal-input"), "sales_li");
    await userEvent.click(screen.getByTestId("quiver-share-add-btn"));
    await userEvent.click(screen.getByTestId("quiver-share-save-btn"));

    await waitFor(() => {
      const puts = backend.to("PUT", `${QUIVER_BOARDS}/qvb_created_1/shares`);
      expect(puts.length).toBe(1);
      expect(puts[0].body).toEqual({
        visibility: "SHARED",
        shares: [{ principalKind: "USER", principalId: "sales_li", role: "VIEWER" }],
      });
    });

    // Switch to the shared ORG board where caller is VIEWER -> read-only banner shown, share button hidden.
    await userEvent.selectOptions(screen.getByTestId("quiver-board-select"), "qvb_viewer_1");
    expect(await screen.findByTestId("quiver-readonly-banner")).toBeTruthy();
    expect(screen.queryByTestId("quiver-share-board-btn")).toBeNull();
  });

  it("round-trips multi-page WorkshopApp YAML including access, chart, events, buttons, and editable Gantt", () => {
    const spec: WorkshopAppSpec = {
      ...multiPageApp,
      navigation: "sidebar",
      access: { allowedGroups: ["ops_team"], requiredMarkings: ["COMPARTMENT:OPS"] },
      pages: [
        ...(multiPageApp.pages ?? []),
        {
          id: "admin",
          title: "Admin Governance",
          access: { allowedGroups: ["sys_admin"] },
          widgets: [
            {
              id: "searchBox",
              kind: "semantic_search",
              title: "Fault Search",
              colSpan: 12,
              objectType: "Aircraft",
            },
          ],
        },
      ],
    };

    const yaml = serializeWorkshopAppYaml(spec, true);
    const parsed = parseWorkshopAppYaml(yaml);
    expect(parsed).not.toBeNull();
    expect(parsed?.asList).toBe(true);
    expect(parsed?.app.navigation).toBe("sidebar");
    expect(parsed?.app.access?.allowedGroups).toEqual(["ops_team"]);
    expect(parsed?.app.access?.requiredMarkings).toEqual(["COMPARTMENT:OPS"]);
    expect(parsed?.app.pages?.length).toBe(3);
    expect(parsed?.app.pages?.[0].widgets[1].chart?.groupBy).toBe("status");
    expect(parsed?.app.pages?.[0].widgets[1].events?.onChartClick?.[0].filterField).toBe("status");
    expect(parsed?.app.pages?.[1].widgets[0].editable).toBe(true);
    expect(parsed?.app.pages?.[1].widgets[0].startParam).toBe("dueAt");
    expect(parsed?.app.pages?.[2].access?.allowedGroups).toEqual(["sys_admin"]);
  });
});
