import { fireEvent, screen, waitFor } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { describe, expect, it, vi } from "vitest";
import { ModelStudioView } from "./modules/ModelStudioView";
import { PackageMarketplaceView } from "./modules/PackageMarketplaceView";
import { PipelineBuilderView } from "./modules/PipelineBuilderView";
import { startBackend } from "./testing/backend";
import { ontology, renderPage, session } from "./testing/fixtures";
import type { PipelineDefinition } from "./types";

const OMS = "/oms/api/v1/ontologies/fleet";

describe("changing the model on a branch", () => {
  const BRANCH = `${OMS}/branches/feat%2Fhours`;
  const source = "objectType:\n  apiName: Aircraft\n";
  const show = (routes: Parameters<typeof startBackend>[0] = {}) => {
    let content = source;
    const updated = vi.fn();
    const backend = startBackend({
      [`GET ${OMS}/branches`]: () => ({ branches: [{ name: "feat/hours", status: "OPEN", baseVersion: 1 }] }),
      [`GET ${OMS}/studio/audit`]: () => ({ entries: [] }),
      [`GET ${BRANCH}/files`]: () => ({ files: [{ path: "aircraft.yaml", content }] }),
      [`POST ${BRANCH}/validate`]: () => ({ valid: true, diagnostics: [] }),
      [`POST ${BRANCH}/versions`]: (req) => {
        content = (req.body as { files: { content: string }[] }).files[0].content;
        return { version: 2, status: "DRAFT" };
      },
      [`POST ${BRANCH}/merge`]: () => ({ publish: { version: 2 } }),
      ...routes,
    });
    renderPage(<ModelStudioView ontology={ontology} session={session} onOntologyUpdated={updated} />);
    return { backend, updated };
  };
  const edit = async () => {
    const editor = (await screen.findByTestId("studio-yaml-editor")) as HTMLTextAreaElement;
    await waitFor(() => expect(editor.value).toBe(source));
    fireEvent.change(editor, { target: { value: `${source}  displayName: Plane\n` } });
  };

  it("publishes only what was saved to the branch", async () => {
    const { backend, updated } = show();
    await edit();

    await userEvent.click(screen.getByTestId("studio-merge-btn"));
    expect(await screen.findByText("Please save your draft changes before merging")).toBeTruthy();
    expect(backend.to("POST", `${BRANCH}/merge`)).toHaveLength(0);

    await userEvent.click(screen.getByTestId("studio-save-btn"));
    expect(await screen.findByText('Saved draft head v2 on "feat/hours"')).toBeTruthy();
    expect(backend.to("POST", `${BRANCH}/versions`)[0].body).toEqual({
      files: [{ path: "aircraft.yaml", content: `${source}  displayName: Plane\n` }],
    });

    await waitFor(() => expect((screen.getByTestId("studio-merge-btn") as HTMLButtonElement).disabled).toBe(false));
    await userEvent.click(screen.getByTestId("studio-merge-btn"));
    expect(await screen.findByText('Merged "feat/hours" into main v2')).toBeTruthy();
    expect(updated).toHaveBeenCalledTimes(1);
  });

  it("reports conflicts and does not call the merge done", async () => {
    const { updated } = show({ [`POST ${BRANCH}/merge`]: () => ({ conflicts: [{ path: "aircraft.yaml" }] }) });
    await waitFor(() => expect((screen.getByTestId("studio-merge-btn") as HTMLButtonElement).disabled).toBe(false));
    await userEvent.click(screen.getByTestId("studio-merge-btn"));
    expect(await screen.findByText("Merge blocked by 1 file conflict(s)")).toBeTruthy();
    expect(updated).not.toHaveBeenCalled();
  });
});

describe("running a pipeline", () => {
  const PIPELINES = `${OMS}/pipelines`;
  const row = {
    id: "q1",
    pipelineId: "p1",
    runId: "r1",
    ontology: "fleet",
    pipelineName: "fleetLoad",
    nodeId: "quality_gate",
    ruleName: "hours_range",
    severity: "QUARANTINE",
    rowPk: "9V-SKA",
    rowPayload: { tail: "9V-SKA", flightHours: -1 },
    failureReason: "flightHours is negative",
    status: "QUARANTINED",
    createdAt: "2026-12-18T08:00:00Z",
  };
  const run = {
    id: "r1",
    pipelineId: "p1",
    status: "SUCCEEDED",
    insertedRows: 3,
    updatedRows: 1,
    quarantinedRows: 1,
    nodeMetrics: [],
    qualityReport: { rules: [], validRows: 4, quarantinedRows: 1 },
  };

  it("saves the shown definition first, then runs it; a repaired row goes back through the quality rules", async () => {
    const order: string[] = [];
    const backend = startBackend({
      [`GET ${PIPELINES}`]: () => ({ pipelines: [] }),
      [`GET ${PIPELINES}/quarantine`]: () => ({ rows: order.includes("run") ? [row] : [] }),
      [`POST ${PIPELINES}`]: (req) => {
        order.push("save");
        return { ...(req.body as PipelineDefinition), id: "p1" };
      },
      [`POST ${PIPELINES}/p1/run`]: () => {
        order.push("run");
        return run;
      },
      [`GET ${PIPELINES}/p1/runs`]: () => ({ runs: [] }),
      [`POST ${PIPELINES}/quarantine/q1/replay`]: () => ({ ...row, status: "REPLAYED" }),
    });
    renderPage(<PipelineBuilderView ontology={ontology} session={session} />);
    await userEvent.click(await screen.findByTestId("pipeline-run-btn"));
    expect(await screen.findByText("Run SUCCEEDED: +3 ins, 1 upd, 1 quarantined")).toBeTruthy();
    expect(order).toEqual(["save", "run"]);

    await userEvent.click(await screen.findByTestId("quarantine-repair-btn-9V-SKA"));
    fireEvent.change(screen.getByTestId("quarantine-repair-textarea"), {
      target: { value: '{"tail":"9V-SKA","flightHours":10}' },
    });
    await userEvent.click(screen.getByTestId("quarantine-confirm-replay-btn"));
    expect(await screen.findByText(/passed quality gate and replayed/)).toBeTruthy();
    expect(backend.to("POST", `${PIPELINES}/quarantine/q1/replay`)[0].body).toEqual({
      rowPayload: { tail: "9V-SKA", flightHours: 10 },
    });
  });

  it("says when the quality rules blocked the run", async () => {
    startBackend({
      [`POST ${PIPELINES}`]: (req) => ({ ...(req.body as PipelineDefinition), id: "p1" }),
      [`POST ${PIPELINES}/p1/run`]: () => ({ ...run, status: "BLOCKED_BY_QUALITY", insertedRows: 0, updatedRows: 0 }),
    });
    renderPage(<PipelineBuilderView ontology={ontology} session={session} />);
    await userEvent.click(await screen.findByTestId("pipeline-run-btn"));
    expect(await screen.findByText("Blocked by FAIL quality rule (0 rows written)")).toBeTruthy();
  });
});

describe("moving an ontology with a package", () => {
  const manifest = { name: "fleet-package", version: "1.0.0", sourceOntology: "fleet", files: [], checksumSha256: "ab" };

  it("exports, inspects and installs it with the addresses of the target", async () => {
    const backend = startBackend({
      "GET /oms/api/v1/packages": () => ({ packages: [] }),
      "POST /oms/api/v1/packages/export": () =>
        new Response("archive", { headers: { "Content-Disposition": 'attachment; filename="fleet-package-1.0.0.ontopkg.tar.gz"' } }),
      "POST /oms/api/v1/packages/inspect": (req) => ({
        checksumVerified: true,
        manifest,
        targetOntology: (req.body as { targetOntology: string }).targetOntology,
        targetExists: false,
        bindings: [{ key: "connector.fleet_db.dsnRef", kind: "connector", label: "Fleet DSN", defaultValue: "env://FLEET", required: false }],
        filePaths: ["ontology.yaml"],
      }),
      "POST /oms/api/v1/packages/install": () => ({
        manifest,
        publish: { version: 1, status: "ACTIVE" },
        install: { id: "pkg_1", targetOntology: "fleet_eu" },
      }),
    });
    const updated = vi.fn();
    renderPage(<PackageMarketplaceView ontologies={[]} session={session} onOntologyUpdated={updated} />);
    await userEvent.click(screen.getByTestId("pkg-export-inspect-btn"));

    const target = (await screen.findByTestId("pkg-target-ontology-input")) as HTMLInputElement;
    fireEvent.change(target, { target: { value: "fleet_eu" } });
    fireEvent.change(await screen.findByDisplayValue("env://FLEET"), { target: { value: "vault://eu/fleet" } });
    await userEvent.click(screen.getByTestId("pkg-install-btn"));

    expect(await screen.findByText(/Installed fleet-package@1.0.0 -> fleet_eu v1/)).toBeTruthy();
    expect(backend.to("POST", "/oms/api/v1/packages/install")[0].body).toEqual({
      archiveBase64: btoa("archive"),
      targetOntology: "fleet_eu",
      bindings: { "connector.fleet_db.dsnRef": "vault://eu/fleet" },
      dryRun: false,
    });
    expect(updated).toHaveBeenCalledTimes(1);
  });
});
