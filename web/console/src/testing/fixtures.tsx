import { render } from "@testing-library/react";
import type { ReactElement } from "react";
import type { SessionConfig } from "../api";
import { ToastProvider } from "../design-system";
import type { CompiledOntology } from "../types";

export const session: SessionConfig = {
  actor: "alice",
  groups: "planners",
  token: "test-token",
  ontology: "fleet",
  scenarioId: "",
};

export const ontology = {
  apiName: "fleet",
  version: 1,
  objectTypes: {
    Aircraft: {
      apiName: "Aircraft",
      primaryKey: "tail",
      titleProperty: "tail",
      properties: {
        tail: { apiName: "tail", type: "string" },
        base: { apiName: "base", type: "string" },
        status: { apiName: "status", type: "string", constraints: { enum: ["ACTIVE", "GROUNDED"] } },
        flightHours: { apiName: "flightHours", type: "double" },
      },
      propertyOrder: ["tail", "base", "status", "flightHours"],
    },
  },
  linkTypes: {},
  actionTypes: {
    groundAircraft: { apiName: "groundAircraft", parameters: {}, paramOrder: [], rules: [] },
  },
  functionTypes: {
    triageDefect: {
      apiName: "triageDefect",
      kind: "llm",
      parameters: {},
      paramOrder: [],
      output: { type: { kind: "string" } },
      llm: { promptTemplate: "Triage the defect." },
    },
  },
} as unknown as CompiledOntology;

export function renderPage(page: ReactElement) {
  return render(<ToastProvider>{page}</ToastProvider>);
}
