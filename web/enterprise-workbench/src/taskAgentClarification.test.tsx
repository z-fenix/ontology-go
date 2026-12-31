import { cleanup, fireEvent, render, screen, waitFor } from "@testing-library/react";
import { afterEach, describe, expect, it, vi } from "vitest";
import { TaskAgentPanel } from "./components/TaskAgentPanel";
import type { Persona } from "./types";

const persona: Persona = {
  userId: "alice",
  displayName: "Alice",
  department: "Finance",
  role: "REVIEWER",
  groups: "finance,approvers",
  canAccessAdmin: false,
  summary: "Finance Reviewer",
  accessToken: "test-token",
};

describe("TaskAgentPanel structured ask_clarification card", () => {
  afterEach(() => {
    cleanup();
    vi.restoreAllMocks();
  });

  it("renders inline clarification form and submits typed answers via /clarify", async () => {
    const clarifyBodies: unknown[] = [];
    const fetchMock = vi.fn(async (input: RequestInfo | URL, init?: RequestInit) => {
      const url = String(input);
      if (url.includes("/api/v1/agent/sessions?") && (!init?.method || init.method === "GET")) {
        return new Response(
          JSON.stringify({
            sessions: [
              {
                sessionId: "sess-wb-1",
                ontology: "enterprise_agent",
                taskId: "TASK-101",
                actorId: "alice",
                permissionMode: "default",
                status: "WAITING_CLARIFICATION",
                title: "TASK-101",
                totalInputTokens: 100,
                totalOutputTokens: 40,
                totalCacheReadTokens: 0,
                totalCostCny: 0.01,
                updatedAt: "2026-12-31T10:00:00Z",
              },
            ],
          }),
          { status: 200, headers: { "Content-Type": "application/json" } },
        );
      }
      if (url.endsWith("/api/v1/agent/sessions/sess-wb-1/clarify") && init?.method === "POST") {
        clarifyBodies.push(JSON.parse(String(init.body)));
        return new Response(
          JSON.stringify({
            session: {
              sessionId: "sess-wb-1",
              ontology: "enterprise_agent",
              actorId: "alice",
              permissionMode: "default",
              status: "COMPLETED",
              title: "TASK-101",
              totalInputTokens: 120,
              totalOutputTokens: 60,
              totalCacheReadTokens: 0,
              totalCostCny: 0.02,
              updatedAt: "2026-12-31T10:01:00Z",
            },
            clarification: { status: "ANSWERED" },
          }),
          { status: 200, headers: { "Content-Type": "application/json" } },
        );
      }
      if (url.endsWith("/api/v1/agent/sessions/sess-wb-1")) {
        const answered = clarifyBodies.length > 0;
        return new Response(
          JSON.stringify({
            session: {
              sessionId: "sess-wb-1",
              ontology: "enterprise_agent",
              taskId: "TASK-101",
              actorId: "alice",
              permissionMode: "default",
              status: answered ? "COMPLETED" : "WAITING_CLARIFICATION",
              title: "TASK-101",
              pendingClarification: answered
                ? null
                : {
                    clarificationId: "clr-wb-1",
                    sessionId: "sess-wb-1",
                    turnId: "t1",
                    callId: "c1",
                    targetActionType: "reconcileItem",
                    question: "请选择差异优先级与重算批次",
                    fields: [
                      { name: "priority", label: "优先级", type: "enum", required: true, enum: ["LOW", "HIGH"] },
                      { name: "batchSize", label: "批次大小", type: "integer", required: true },
                    ],
                    createdAt: "2026-12-31T10:00:00Z",
                  },
              totalInputTokens: 100,
              totalOutputTokens: 40,
              totalCacheReadTokens: 0,
              totalCostCny: 0.01,
              updatedAt: "2026-12-31T10:00:00Z",
            },
            messages: [],
            toolCalls: [],
            approvals: [],
            subagents: [],
          }),
          { status: 200, headers: { "Content-Type": "application/json" } },
        );
      }
      return new Response(JSON.stringify({}), { status: 200, headers: { "Content-Type": "application/json" } });
    });
    vi.stubGlobal("fetch", fetchMock);

    const onNotice = vi.fn();
    render(
      <TaskAgentPanel
        persona={persona}
        taskId="TASK-101"
        taskType="FINANCE_RECON"
        onNotice={onNotice}
      />,
    );

    await screen.findByTestId("workbench-agent-clarification-card");
    fireEvent.change(screen.getByTestId("workbench-clarify-field-priority"), { target: { value: "HIGH" } });
    fireEvent.change(screen.getByTestId("workbench-clarify-field-batchSize"), { target: { value: "25" } });
    fireEvent.click(screen.getByTestId("workbench-clarify-submit-btn"));

    await waitFor(() => {
      expect(clarifyBodies.length).toBe(1);
    });
    expect(clarifyBodies[0]).toMatchObject({
      clarificationId: "clr-wb-1",
      answers: { priority: "HIGH", batchSize: 25 },
    });
  });
});
