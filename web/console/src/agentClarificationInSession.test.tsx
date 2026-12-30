import { act, cleanup, fireEvent, render, screen, waitFor } from "@testing-library/react";
import { afterEach, beforeEach, expect, it, vi } from "vitest";
import * as api from "./api";
import { ToastProvider } from "./design-system";
import i18n from "./i18n";
import { AipAgentStudioView } from "./modules/AipAgentStudioView";
import type { CompiledOntology } from "./types";

const session: api.SessionConfig = { ontology: "mro", actor: "alice", groups: "ops", token: "", scenarioId: "" };
const ontology: CompiledOntology = { apiName: "mro", displayName: "MRO", version: 1, objectTypes: {}, linkTypes: {}, actionTypes: {} };

const running: api.AgentSession = {
  sessionId: "ags-1",
  ontology: "mro",
  actorId: "alice",
  permissionMode: "default",
  status: "RUNNING",
  title: "Dispatch",
  totalInputTokens: 0,
  totalOutputTokens: 0,
  totalCacheReadTokens: 0,
  totalCostCny: 0,
  updatedAt: "2026-12-29T00:00:00Z",
};
const waiting: api.AgentSession = {
  ...running,
  status: "WAITING_CLARIFICATION",
  pendingClarification: {
    clarificationId: "clr-1",
    sessionId: "ags-1",
    turnId: "trn-1",
    callId: "call-1",
    question: "Which priority?",
    fields: [{ name: "priority", label: "Priority", type: "string", required: true }],
    createdAt: "2026-12-29T00:00:00Z",
  },
};

let stored: api.AgentSession;
let publish: (type: string) => void;

beforeEach(async () => {
  await i18n.changeLanguage("en-US");
  stored = { ...running, status: "COMPLETED" };
  vi.spyOn(api, "getAgentCapabilities").mockResolvedValue({ actor: "alice", models: [], skills: [], hooks: [] } as never);
  vi.spyOn(api, "listAgentSessions").mockImplementation(async () => [stored]);
  vi.spyOn(api, "listAgentApprovals").mockResolvedValue([]);
  vi.spyOn(api, "getAgentSession").mockImplementation(async () => ({
    session: stored,
    messages: [],
    toolCalls: [],
    approvals: [],
    subagents: [],
    feedback: [],
  }));
  vi.spyOn(api, "sendAgentMessage").mockImplementation(async () => {
    stored = running;
    return { session: running, status: "RUNNING" };
  });
  vi.spyOn(api, "streamAgentEvents").mockImplementation((_cfg, _id, onEvent) => {
    publish = (type) => onEvent({ eventId: 1, sessionId: "ags-1", type, payload: {}, createdAt: "" } as never);
    return new AbortController();
  });
});

afterEach(() => {
  cleanup();
  vi.restoreAllMocks();
});

async function send(text: string) {
  const input = await screen.findByPlaceholderText(/Ask a domain question/);
  fireEvent.change(input, { target: { value: text } });
  fireEvent.keyDown(input, { key: "Enter" });
  await waitFor(() => expect(api.sendAgentMessage).toHaveBeenCalled());
  await screen.findByRole("button", { name: "Stop" });
}

it("shows the question as soon as the agent asks it, and takes it away when a message closes it", async () => {
  render(
    <ToastProvider>
      <AipAgentStudioView ontology={ontology} session={session} />
    </ToastProvider>,
  );
  await waitFor(() => expect(api.getAgentSession).toHaveBeenCalled());

  await send("Dispatch a crew");
  stored = waiting;
  act(() => publish("clarification.requested"));
  expect((await screen.findByTestId("agent-clarification-card")).textContent).toContain("Which priority?");
  expect(screen.getByRole("button", { name: "Send" })).toBeTruthy();

  await send("The priority is HIGH");
  act(() => publish("clarification.skipped"));
  await waitFor(() => expect(screen.queryByTestId("agent-clarification-card")).toBeNull());
  expect(screen.getByRole("button", { name: "Stop" })).toBeTruthy(); // the agent is still working on the message
});
