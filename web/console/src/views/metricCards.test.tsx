import { screen, waitFor, within } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { describe, expect, it } from "vitest";
import { type BackendRequest, failure, startBackend } from "../testing/backend";
import { ontology, renderPage, session } from "../testing/fixtures";
import type { WorkshopAppSpec } from "../types";
import { WorkshopAppRenderer } from "./ViewEngine";

const SEARCH = "POST /query/api/v1/ontologies/fleet/objects/Aircraft/search";
const AGGREGATE = "/query/api/v1/ontologies/fleet/objects/Aircraft/aggregate";

const app: WorkshopAppSpec = {
  apiName: "fleetBoard",
  variables: [{ name: "aircraft", kind: "objectSet", objectType: "Aircraft" }],
  widgets: [
    { id: "filters", kind: "filter_bar", title: "Filters", outputVariable: "aircraft", filterFields: ["status", "base"] },
    { id: "total", kind: "metric_card", title: "Aircraft in fleet", inputVariable: "aircraft", metric: { op: "count" } },
    {
      id: "hours",
      kind: "metric_card",
      title: "Average hours",
      inputVariable: "aircraft",
      metric: { op: "avg", field: "flightHours" },
    },
  ],
};

// The first page is not representative: 50 of 125 aircraft, all with 2,000 hours.
const firstPage = () => ({
  data: Array.from({ length: 50 }, (_, i) => ({
    objectType: "Aircraft",
    pk: `A-${i}`,
    version: 1,
    properties: { tail: `A-${i}`, base: "SIN", status: "ACTIVE", flightHours: 2000 },
  })),
});

interface AggregateBody {
  where?: unknown;
  metrics: { name: string; op: string; field?: string }[];
}

const isCount = (req: BackendRequest) => (req.body as AggregateBody).metrics[0].op === "count";
const groups = (value: number | null, truncated = false) => ({ groups: [{ key: {}, metrics: { value } }], truncated });

function card(title: string) {
  const heading = screen.getByText(title);
  return within(heading.parentElement as HTMLElement);
}

function show() {
  renderPage(<WorkshopAppRenderer ontology={ontology} session={session} appSpec={app} />);
}

describe("metric cards", () => {
  it("cover the whole object set, not only the page that was loaded", async () => {
    startBackend({
      [SEARCH]: firstPage,
      [`POST ${AGGREGATE}`]: (req) => groups(isCount(req) ? 125 : 829.4),
    });
    show();

    expect(await card("Aircraft in fleet").findByText("125")).toBeTruthy();
    expect(await card("Average hours").findByText("829.4")).toBeTruthy();
  });

  it("follow the filters of the object set", async () => {
    const backend = startBackend({
      [SEARCH]: firstPage,
      [`POST ${AGGREGATE}`]: (req) => groups((req.body as AggregateBody).where ? 7 : 125),
    });
    show();
    await card("Aircraft in fleet").findByText("125");

    await userEvent.selectOptions(screen.getByTestId("filter-filters-status"), "GROUNDED");
    expect(await card("Aircraft in fleet").findByText("7")).toBeTruthy();

    await userEvent.type(screen.getByTestId("filter-filters-base"), "S");
    await waitFor(() => {
      const last = backend.to("POST", AGGREGATE).filter(isCount).at(-1);
      expect((last?.body as AggregateBody).where).toEqual({
        and: [{ eq: { field: "status", value: "GROUNDED" } }, { contains: { field: "base", value: "S" } }],
      });
    });
  });

  it("say when only a part of the objects was counted", async () => {
    startBackend({ [SEARCH]: firstPage, [`POST ${AGGREGATE}`]: () => groups(10000, true) });
    show();

    expect(await card("Aircraft in fleet").findByText("10,000+")).toBeTruthy();
    expect(card("Aircraft in fleet").getByText(/only part of them is counted/)).toBeTruthy();
  });

  it("show the error instead of a number when the aggregation fails", async () => {
    startBackend({ [SEARCH]: firstPage, [`POST ${AGGREGATE}`]: () => failure(500, "aggregation failed") });
    show();

    expect(await card("Aircraft in fleet").findByText(/aggregation failed/)).toBeTruthy();
    expect(card("Aircraft in fleet").getByText("—")).toBeTruthy();
  });
});
