import { screen, within } from "@testing-library/react";
import { describe, expect, it } from "vitest";
import { App } from "./App";
import { enUS } from "./i18n/en-US";
import { saveStoredSession } from "./oidc";
import { failure, startBackend } from "./testing/backend";
import { ontology, renderPage } from "./testing/fixtures";

const user = { sub: "alice", name: "Alice", groups: ["planners"], org_id: "default" };

function signIn() {
  saveStoredSession({
    clientId: "ontology-console",
    accessToken: "test-token",
    expiresAt: Date.now() + 3_600_000,
    user,
  });
}

/** The services answer their health probe only once `answer` has been called. */
function servicesWithPendingProbe(down: string[]) {
  let answer = () => {};
  const probed = new Promise<void>((resolve) => {
    answer = resolve;
  });
  const probe = (name: string) => () => probed.then(() => (down.includes(name) ? failure(503, "down") : { status: "ok" }));
  startBackend({
    "GET /iam/oauth/userinfo": () => user,
    "GET /oms/api/v1/ontologies": () => ({ ontologies: [{ apiName: "fleet", displayName: "Fleet", activeVersion: 1, createdAt: "" }] }),
    "GET /oms/api/v1/ontologies/fleet/compiled": () => ontology,
    "GET /oms/healthz": probe("oms"),
    "GET /action/healthz": probe("action"),
    "GET /query/healthz": probe("query"),
    "POST /graphql": probe("graphql"),
    "GET /workbench/healthz": probe("workbench"),
    "GET /agent/healthz": probe("agent"),
    "GET /iam/healthz": probe("iam"),
  });
  return { answer };
}

const monitorEntry = () =>
  within(within(screen.getByRole("navigation")).getByRole("button", { name: new RegExp(`^${enUS.nav.monitor}`) }));

/** The card on the overview page, which is the first page after signing in. */
const healthCard = () =>
  within(screen.getByText(enUS.overview.kpiHealthyServices).parentElement?.parentElement as HTMLElement);

describe("service health", () => {
  it("is unknown until the services have been probed", async () => {
    const services = servicesWithPendingProbe([]);
    signIn();
    renderPage(<App />);

    await screen.findByText(enUS.overview.kpiHealthyServices);
    expect(monitorEntry().getByText("—")).toBeTruthy();
    expect(healthCard().getByText(enUS.overview.serviceChecking)).toBeTruthy();
    expect(healthCard().queryByText("Attention")).toBeNull();

    services.answer();
    expect(await monitorEntry().findByText("7/7")).toBeTruthy();
    expect(healthCard().getByText("All Healthy")).toBeTruthy();
  });

  it("counts the services that do not answer as unhealthy", async () => {
    const services = servicesWithPendingProbe(["action", "agent"]);
    signIn();
    renderPage(<App />);
    services.answer();

    expect(await monitorEntry().findByText("5/7")).toBeTruthy();
    expect(healthCard().getByText("Attention")).toBeTruthy();
  });
});
