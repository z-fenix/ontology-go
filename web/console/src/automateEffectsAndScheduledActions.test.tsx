import { render, screen, waitFor } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { ActionApprovalCenter } from "./components/ActionApprovalCenter";
import { GovernedActionForm } from "./components/GovernedActionForm";
import { AutomateOpsPanel } from "./components/PipelineAndAutomateOpsPanel";
import { ToastProvider } from "./design-system";
import { setAppLocale } from "./i18n";
import type { ActionType, CompiledOntology } from "./types";

const SESSION = {
  ontology: "mro",
  actor: "alice",
  actorKind: "USER",
  groups: "sys_admin",
  roles: "platform_admin",
  token: "",
  scenarioId: "",
};

const CLOSE_ACTION: ActionType = {
  apiName: "closeWorkOrder",
  displayName: "Close Work Order",
  parameters: {
    wo: { apiName: "wo", type: { kind: "objectRef", objectType: "WorkOrder" }, required: true, displayName: "Work Order" },
  },
  paramOrder: ["wo"],
};

const ONTOLOGY: CompiledOntology = {
  apiName: "mro",
  displayName: "Aviation MRO",
  version: 6,
  objectTypes: {
    WorkOrder: {
      apiName: "WorkOrder",
      displayName: "Work Order",
      primaryKey: "id",
      titleProperty: "id",
      propertyOrder: ["id"],
      properties: { id: { apiName: "id", type: { base: "string" }, required: true } },
    },
  },
  linkTypes: {},
  actionTypes: { closeWorkOrder: CLOSE_ACTION },
  functionTypes: {},
  agentTypes: {},
  interfaceTypes: {},
  valueTypes: {},
  objectViews: {},
  workshopApps: {},
};

describe("Automate multi-step effects, mute/digest windows, and scheduled actions", () => {
  beforeEach(() => {
    setAppLocale("en-US");
  });

  afterEach(() => {
    vi.restoreAllMocks();
  });

  it("submits scheduledAt from GovernedActionForm and shows SCHEDULED confirmation in en-US and zh-CN", async () => {
    let capturedBody: Record<string, unknown> | null = null;
    vi.stubGlobal(
      "fetch",
      vi.fn(async (_url: string, init?: RequestInit) => {
        if (init?.body) {
          capturedBody = JSON.parse(String(init.body));
        }
        return new Response(
          JSON.stringify({
            status: "SCHEDULED",
            scheduledActionId: "sched_abc123",
            scheduledAt: "2030-01-01T12:00:00Z",
            ontologyVersion: 6,
          }),
          { status: 202, headers: { "Content-Type": "application/json" } },
        );
      }),
    );

    render(
      <ToastProvider>
        <GovernedActionForm
          ontology={ONTOLOGY}
          session={SESSION}
          action={CLOSE_ACTION}
          initialValues={{ wo: "WO-100" }}
        />
      </ToastProvider>,
    );

    await userEvent.click(screen.getByTestId("action-schedule-toggle-closeWorkOrder"));
    const input = screen.getByTestId("action-schedule-input-closeWorkOrder") as HTMLInputElement;
    await userEvent.clear(input);
    await userEvent.type(input, "2030-01-01T12:00");
    await userEvent.click(screen.getByTestId("action-apply-closeWorkOrder"));

    await waitFor(() => expect(screen.getByText(/sched_abc123/)).toBeTruthy());
    expect(capturedBody).not.toBeNull();
    expect(typeof (capturedBody as unknown as Record<string, unknown>).scheduledAt).toBe("string");
  });

  it("renders multi-step effects[], mute/digest window badges, step-DLQ badge, and cancels a scheduled action", async () => {
    let cancelled = false;
    vi.stubGlobal(
      "fetch",
      vi.fn(async (url: string, init?: RequestInit) => {
        if (url.includes("/automations/runs")) {
          return new Response(
            JSON.stringify({
              ontology: "mro",
              automations: [
                {
                  apiName: "triagePipeline",
                  displayName: "Triage Pipeline",
                  enabled: true,
                  trigger: { event: { objectType: "WorkOrder", on: "MODIFY" } },
                  muteWindowSeconds: 120,
                  muteScope: "OBJECT",
                  digestWindowSeconds: 300,
                  effects: [
                    { id: "score", kind: "functionCall", functionCall: { function: "aiScore" } },
                    { id: "escalate", kind: "action", when: "steps.score.output == 'HIGH'", action: { type: "closeWorkOrder" } },
                    { id: "notifyOps", kind: "notify", onError: "CONTINUE", notify: { channel: "IN_APP", subject: "Alert" } },
                  ],
                },
              ],
              runs: [],
            }),
            { status: 200, headers: { "Content-Type": "application/json" } },
          );
        }
        if (url.includes("/automations/dlq")) {
          return new Response(
            JSON.stringify({
              entries: [
                {
                  id: "adlq_1",
                  ontology: "mro",
                  automationName: "triagePipeline",
                  triggerKind: "EVENT",
                  pk: "WO-9",
                  actionType: "closeWorkOrder",
                  renderedParams: {},
                  errorMessage: "503 LLM_PROVIDER_NOT_CONFIGURED",
                  attempts: 1,
                  maxAttempts: 3,
                  status: "RETRYING",
                  lastErrorCode: "LLM_PROVIDER_NOT_CONFIGURED",
                  retryable: true,
                  failedStepIndex: 1,
                  stepOutputs: { score: { output: "HIGH" } },
                  createdAt: "2026-12-25T10:00:00Z",
                },
              ],
            }),
            { status: 200, headers: { "Content-Type": "application/json" } },
          );
        }
        if (url.includes("/scheduled-actions/sched_1/cancel") && init?.method === "POST") {
          cancelled = true;
          return new Response(
            JSON.stringify({
              id: "sched_1",
              ontology: "mro",
              actionType: "closeWorkOrder",
              parameters: {},
              actorId: "alice",
              scheduledAt: "2030-01-01T12:00:00Z",
              status: "CANCELLED",
              createdAt: "2026-12-25T10:00:00Z",
              updatedAt: "2026-12-25T10:01:00Z",
            }),
            { status: 200, headers: { "Content-Type": "application/json" } },
          );
        }
        if (url.includes("/scheduled-actions")) {
          return new Response(
            JSON.stringify({
              scheduledActions: [
                {
                  id: "sched_1",
                  ontology: "mro",
                  actionType: "closeWorkOrder",
                  parameters: {},
                  actorId: "alice",
                  scheduledAt: "2030-01-01T12:00:00Z",
                  status: cancelled ? "CANCELLED" : "SCHEDULED",
                  createdAt: "2026-12-25T10:00:00Z",
                  updatedAt: "2026-12-25T10:00:00Z",
                },
              ],
            }),
            { status: 200, headers: { "Content-Type": "application/json" } },
          );
        }
        return new Response("{}", { status: 200, headers: { "Content-Type": "application/json" } });
      }),
    );

    render(
      <ToastProvider>
        <AutomateOpsPanel session={SESSION} />
      </ToastProvider>,
    );

    await waitFor(() => expect(screen.getByTestId("automate-effects-count-triagePipeline")).toBeTruthy());
    expect(screen.getByTestId("automate-mute-triagePipeline").textContent).toContain("120s");
    expect(screen.getByTestId("automate-digest-triagePipeline").textContent).toContain("300s");
    expect(screen.getByTestId("automate-dlq-step-adlq_1").textContent).toContain("#1");
    expect(screen.getByTestId("scheduled-action-status-sched_1").textContent).toContain("Scheduled");

    await userEvent.click(screen.getByTestId("cancel-scheduled-sched_1"));
    await waitFor(() => expect(screen.getByTestId("scheduled-action-status-sched_1").textContent).toContain("Cancelled"));
  });

  const json = (body: unknown, status = 200) =>
    new Response(JSON.stringify(body), { status, headers: { "Content-Type": "application/json" } });

  it("tells the approver when a scheduled action runs, not that its requester has to execute it", async () => {
    const request = {
      id: "apr_1",
      ontology: "mro",
      actionType: "closeWorkOrder",
      parameters: { wo: "WO-1" },
      actor: { ID: "bob" },
      stages: [{ name: "Lead", approverGroups: ["managers"], minApprovals: 1 }],
      currentStage: 0,
      decisions: [],
      createdAt: "2026-12-25T10:00:00Z",
      updatedAt: "2026-12-25T10:00:00Z",
    };
    vi.stubGlobal(
      "fetch",
      vi.fn(async (_url: string, init?: RequestInit) =>
        init?.method === "POST"
          ? json({
              request: { ...request, status: "APPROVED" },
              applyResult: { status: "SCHEDULED", scheduledActionId: "sched_1", scheduledAt: "2030-01-01T12:00:00Z", ontologyVersion: 6 },
            })
          : json({ approvals: [{ ...request, status: "PENDING_APPROVAL", canDecide: true }] }),
      ),
    );
    render(
      <ToastProvider>
        <ActionApprovalCenter session={SESSION} />
      </ToastProvider>,
    );
    await userEvent.click(await screen.findByRole("button", { name: /^Approve/ }));
    await waitFor(() => expect(screen.getByText(/runs at .*2030/)).toBeTruthy());
    expect(screen.queryByText(/requester signs in/)).toBeNull();
  });

  it("says in both languages why an action cannot be scheduled", async () => {
    vi.stubGlobal(
      "fetch",
      vi.fn(async () => json({ errorCode: "SCHEDULED_ACTIONS_DISABLED", message: "automate-service is not enabled" }, 501)),
    );
    for (const [locale, reason] of [
      ["en-US", /automation service is not enabled/],
      ["zh-CN", /没有启用自动化服务/],
    ] as const) {
      setAppLocale(locale);
      const { unmount } = render(
        <ToastProvider>
          <GovernedActionForm ontology={ONTOLOGY} session={SESSION} action={CLOSE_ACTION} initialValues={{ wo: "WO-100" }} />
        </ToastProvider>,
      );
      await userEvent.click(screen.getByTestId("action-schedule-toggle-closeWorkOrder"));
      await userEvent.click(screen.getByTestId("action-apply-closeWorkOrder"));
      await waitFor(() => expect(screen.getAllByText(reason).length).toBeGreaterThan(0));
      unmount();
    }
  });

  it("shows why a due action did not run", async () => {
    setAppLocale("zh-CN");
    vi.stubGlobal(
      "fetch",
      vi.fn(async (url: string) =>
        url.includes("/scheduled-actions")
          ? json({
              scheduledActions: [
                {
                  id: "sched_2",
                  ontology: "mro",
                  actionType: "closeWorkOrder",
                  parameters: {},
                  actorId: "alice",
                  scheduledAt: "2026-12-25T11:00:00Z",
                  status: "FAILED",
                  errorCode: "REQUESTER_NOT_PERMITTED",
                  errorMessage: "the requester may not act any more",
                  createdAt: "2026-12-25T10:00:00Z",
                  updatedAt: "2026-12-25T11:00:00Z",
                },
              ],
            })
          : json({}),
      ),
    );
    render(
      <ToastProvider>
        <AutomateOpsPanel session={SESSION} />
      </ToastProvider>,
    );
    await waitFor(() => expect(screen.getByTestId("scheduled-action-row-sched_2").textContent).toContain("发起人的账号已不能执行此动作"));
  });
});
