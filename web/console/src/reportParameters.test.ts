import { describe, expect, it } from "vitest";
import { reportParameterText, reportParameterValue } from "./reportParameters";

describe("report parameter values", () => {
  it.each([
    ["objectSet", "B-1001", ["B-1001"]],
    ["objectSet", " B-1001, B-1002\nB-1003 ", ["B-1001", "B-1002", "B-1003"]],
    ["objectSet", "[]", []],
    ["objectSet", '["B-1001"]', ["B-1001"]],
    ["objectSet", '{"base":{"objectType":"Aircraft"}}', { base: { objectType: "Aircraft" } }],
    ["objectSet", '{"base":', '{"base":'],
    ["objectRef", "B-1001", "B-1001"],
    ["objectRef", '{"objectType":"Aircraft","pk":"B-1001"}', { objectType: "Aircraft", pk: "B-1001" }],
    ["string", "[draft], reviewed", "[draft], reviewed"],
  ])("reads %s from %j", (kind, text, value) => {
    expect(reportParameterValue(kind, text)).toEqual(value);
  });

  it.each([[["B-1001", "B-1002"]], [[]], [{ base: { objectType: "Aircraft" } }]])("shows %j so that it reads back", (value) => {
    expect(reportParameterValue("objectSet", reportParameterText(value))).toEqual(value);
  });

  it("shows plain values as they are", () => {
    expect([undefined, null, "B-1001", 7].map(reportParameterText)).toEqual(["", "", "B-1001", "7"]);
  });
});
