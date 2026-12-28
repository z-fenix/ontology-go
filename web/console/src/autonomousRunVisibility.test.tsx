import { screen } from "@testing-library/react";
import { describe, expect, it } from "vitest";
import { AgentMemoryPromptEvalPanel } from "./components/AgentMemoryPromptEvalPanel";
import { startBackend } from "./testing/backend";
import { ontology, renderPage, session } from "./testing/fixtures";

describe("the list of autonomous runs", () => {
  it.each([true, false])("says when it only has one's own runs (%s)", async (ownOnly) => {
    startBackend({ "GET /agent/api/v1/agent/autonomous/runs": () => ({ runs: [], ownOnly }) });
    renderPage(<AgentMemoryPromptEvalPanel ontology={ontology} session={session} section="autonomous" />);
    expect(await screen.findByText("No autonomous runs yet")).toBeTruthy();
    expect(screen.queryAllByText("Only runs you triggered")).toHaveLength(ownOnly ? 1 : 0);
  });
});
