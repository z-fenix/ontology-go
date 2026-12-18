import { screen, waitFor } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { describe, expect, it } from "vitest";
import { AIEngineeringPanel } from "./components/AIEngineeringPanel";
import { AgentMemoryPromptEvalPanel } from "./components/AgentMemoryPromptEvalPanel";
import { AgentWorkflowBuilder } from "./components/AgentWorkflowBuilder";
import { MediaVisionExtractionDrawer } from "./components/MediaVisionExtractionDrawer";
import { MediaSetsView } from "./modules/MediaSetsView";
import { startBackend } from "./testing/backend";
import { ontology, renderPage, session } from "./testing/fixtures";
import type { MediaDocument } from "./types";

type Backend = ReturnType<typeof startBackend>;

const AGENT = "/agent/api/v1/agent";
const MEDIA = "/query/api/v1/ontologies/fleet/media-sets";

/** Waits for the request and returns the mode it asks for, in the body and in the header. */
async function modeOf(backend: Backend, path: string, field: string, header?: string) {
  await waitFor(() => expect(backend.to("POST", path)).toHaveLength(1));
  const [req] = backend.to("POST", path);
  const mode = (req.body as Record<string, unknown>)[field];
  if (header) expect(req.headers.get(header)).toBe(mode);
  return mode;
}

const suite = { id: "s1", name: "triage", targetKind: "function", targetName: "triageDefect", cases: [] };
const mediaSet = { id: "m1", apiName: "manuals", displayName: "Manuals", documentCount: 0, chunkCount: 0 };
const scan = {
  id: "d1",
  mediaSetId: "m1",
  ontology: "fleet",
  filename: "defect.png",
  fileExt: ".png",
  contentType: "image/png",
} as MediaDocument;

// Nobody chooses a mode in these tests: what is sent is what the console does by default.
describe("without a choice, the console uses the configured services", () => {
  it("for an AI function", async () => {
    const backend = startBackend({});
    renderPage(<AIEngineeringPanel ontology={ontology} session={session} section="logic" />);
    await userEvent.click(await screen.findByRole("button", { name: "Execute AIP Logic" }));
    const path = `${AGENT}/logic/fleet/triageDefect/execute`;
    expect(await modeOf(backend, path, "providerMode", "X-AI-Provider-Mode")).toBe("live");
  });

  it("for the main button of an evaluation suite", async () => {
    const backend = startBackend({
      [`GET ${AGENT}/evals/suites`]: () => ({ suites: [suite] }),
      [`GET ${AGENT}/evals/runs`]: () => ({ runs: [] }),
    });
    renderPage(<AIEngineeringPanel ontology={ontology} session={session} section="evals" />);
    const [main] = await screen.findAllByRole("button", { name: /Evaluate the Model|Run Regression Suite/ });
    await userEvent.click(main);
    expect(await modeOf(backend, `${AGENT}/evals/run`, "providerMode")).toBe("live");
  });

  it("for a comparison of prompt versions", async () => {
    const backend = startBackend({
      [`GET ${AGENT}/prompts`]: () => ({ prompts: [] }),
      [`GET ${AGENT}/evals/suites`]: () => ({ suites: [suite] }),
    });
    renderPage(<AgentMemoryPromptEvalPanel ontology={ontology} session={session} section="prompts" />);
    await screen.findByRole("option", { name: /triage/ });
    await userEvent.click(screen.getByTestId("prompt-ab-run-btn"));
    expect(await modeOf(backend, `${AGENT}/prompts/compare`, "providerMode")).toBe("live");
  });

  it("for a workflow", async () => {
    const backend = startBackend({
      [`POST ${AGENT}/workflows`]: (req) => ({ ...(req.body as object), id: "w1" }),
    });
    renderPage(<AgentWorkflowBuilder ontology={ontology} session={session} />);
    await userEvent.click(screen.getByTestId("wf-run-btn"));
    const path = `${AGENT}/workflows/w1/run`;
    expect(await modeOf(backend, path, "providerMode", "X-AI-Provider-Mode")).toBe("live");
  });

  it("for saving a domain memory", async () => {
    const backend = startBackend({});
    renderPage(<AgentMemoryPromptEvalPanel ontology={ontology} session={session} section="memory" />);
    await userEvent.type(screen.getByTestId("domain-memory-title-input"), "Nozzles");
    await userEvent.type(screen.getByTestId("domain-memory-content-input"), "Check the fuel nozzles first.");
    await userEvent.click(screen.getByTestId("domain-memory-save-btn"));
    expect(await modeOf(backend, `${AGENT}/domain-memory`, "embeddingMode", "X-Embedding-Mode")).toBe("live");
  });

  it("for searching the domain memories", async () => {
    const backend = startBackend({});
    renderPage(<AgentMemoryPromptEvalPanel ontology={ontology} session={session} section="memory" />);
    await userEvent.type(screen.getByTestId("domain-memory-search-input"), "nozzles");
    await userEvent.click(screen.getByTestId("domain-memory-search-btn"));
    expect(await modeOf(backend, `${AGENT}/domain-memory/search`, "embeddingMode", "X-Embedding-Mode")).toBe("live");
  });

  it("for searching documents", async () => {
    const backend = startBackend({});
    renderPage(<MediaSetsView ontology={ontology} session={session} />);
    await userEvent.type(screen.getByPlaceholderText(/CFM56 EGT overheat/), "nozzles");
    await userEvent.click(screen.getByRole("button", { name: "Search" }));
    expect(await modeOf(backend, `${MEDIA}/search`, "embeddingMode", "X-Embedding-Mode")).toBe("live");
  });

  it("for adding a document", async () => {
    const backend = startBackend({ [`GET ${MEDIA}`]: () => ({ mediaSets: [mediaSet] }) });
    renderPage(<MediaSetsView ontology={ontology} session={session} />);
    await waitFor(() => expect(backend.to("GET", `${MEDIA}/m1/documents`)).not.toHaveLength(0));
    await userEvent.click(screen.getByTestId("media-open-ingest-btn"));
    await userEvent.click(screen.getByRole("button", { name: "Paste Markdown / Text" }));
    await userEvent.clear(screen.getByPlaceholderText("cfm56-egt-sop.md"));
    await userEvent.type(screen.getByPlaceholderText("cfm56-egt-sop.md"), "nozzles.md");
    await userEvent.type(screen.getByPlaceholderText(/Paste technical documentation/), "Check the fuel nozzles.");
    await userEvent.click(screen.getByRole("button", { name: "Ingest & Index" }));
    expect(await modeOf(backend, `${MEDIA}/m1/documents`, "embeddingMode", "X-Embedding-Mode")).toBe("live");
  });

  it("for reading a scanned document", async () => {
    const backend = startBackend({ [`GET ${MEDIA}/drafts`]: () => ({ drafts: [] }) });
    renderPage(
      <MediaVisionExtractionDrawer open onClose={() => {}} ontology={ontology} session={session} document={scan} />,
    );
    await userEvent.click(screen.getByTestId("vision-run-extract-btn"));
    expect(await modeOf(backend, `${MEDIA}/extract`, "providerMode", "X-AI-Provider-Mode")).toBe("live");
  });
});
