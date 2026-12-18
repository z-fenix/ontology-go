import { screen, waitFor } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { describe, expect, it } from "vitest";
import { AgentMemoryPromptEvalPanel } from "./components/AgentMemoryPromptEvalPanel";
import { AIEngineeringPanel } from "./components/AIEngineeringPanel";
import { startBackend } from "./testing/backend";
import { ontology, renderPage, session } from "./testing/fixtures";

const AGENT = "/agent/api/v1/agent";
const PROMPTS = `${AGENT}/prompts`;

async function savePrompt(temperature?: string) {
  const backend = startBackend({
    [`GET ${PROMPTS}`]: () => ({ prompts: [] }),
    [`GET ${AGENT}/evals/suites`]: () => ({ suites: [] }),
    [`POST ${PROMPTS}`]: (req) => ({ id: "p1", ...(req.body as object) }),
  });
  renderPage(<AgentMemoryPromptEvalPanel ontology={ontology} session={session} section="prompts" />);
  await userEvent.type(await screen.findByTestId("prompt-template-input"), "Analyze the defect");
  if (temperature) await userEvent.type(screen.getByRole("spinbutton", { name: "Temperature" }), temperature);
  await userEvent.click(screen.getByTestId("prompt-save-btn"));
  await waitFor(() => expect(backend.to("POST", PROMPTS)).toHaveLength(1));
  return backend.to("POST", PROMPTS)[0].body as Record<string, unknown>;
}

describe("the temperature of a prompt version", () => {
  it("is not sent unless somebody chose one", async () => {
    expect(await savePrompt()).not.toHaveProperty("temperature");
  });

  it("is sent and shown as chosen", async () => {
    expect(await savePrompt("0.4")).toHaveProperty("temperature", 0.4);
    expect(await screen.findByText("T=0.4")).toBeTruthy();
  });

  it.each([
    [false, "Temperature 0.4"],
    [true, "This model takes no temperature; not used"],
  ])("is reported by a run (unused: %s)", async (temperatureUnused, text) => {
    startBackend({
      [`POST ${AGENT}/logic/fleet/triageDefect/execute`]: () => ({
        function: "triageDefect",
        ontology: "fleet",
        ontologyVersion: 1,
        providerMode: "live",
        provider: "anthropic",
        model: "claude-sonnet-5-5",
        output: {},
        temperature: 0.4,
        temperatureUnused,
        inputTokens: 1,
        outputTokens: 1,
        costCny: 0,
        latencyMs: 1,
        attempts: 1,
      }),
    });
    renderPage(<AIEngineeringPanel ontology={ontology} session={session} section="logic" />);
    await userEvent.click(await screen.findByRole("button", { name: "Execute AIP Logic" }));
    expect(await screen.findByText(text)).toBeTruthy();
  });
});
