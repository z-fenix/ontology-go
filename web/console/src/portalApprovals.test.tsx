import { screen, waitFor, within } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { App } from "./App";
import i18n from "./i18n";
import { enUS } from "./i18n/en-US";
import { zhCN } from "./i18n/zh-CN";
import { OIDC_CLIENT_ID, saveStoredSession } from "./oidc";
import { failure, startBackend } from "./testing/backend";
import { ontology, renderPage } from "./testing/fixtures";
import type { AgentWorkflowRun, ApprovalRequest, NotificationInboxItem, PortalMeResponse } from "./types";
import { resolvePortalLink } from "./utils/portalLink";

const OMS = "/oms/api/v1";
const ACTION = "/action/api/v1/ontologies/fleet";
const AGENT = "/agent/api/v1/agent";
const LANGUAGES = [
  ["en-US", enUS],
  ["zh-CN", zhCN],
] as const;

/** Zhang approves actions and is held in the portal: no workspace lets them switch to the console. */
const heldInPortal: PortalMeResponse = {
  orgId: "default",
  actor: "zhang",
  isAdmin: false,
  defaultMode: "portal",
  canSwitchConsole: false,
  workspaces: [
    {
      id: "pws_finance",
      orgId: "default",
      slug: "finance",
      displayName: "Finance desk",
      icon: "layout-grid",
      targetRoles: [],
      targetGroups: ["approvers"],
      pinnedApps: [],
      pinnedReports: [],
      pinnedAgents: [],
      showInbox: true,
      allowConsoleSwitch: false,
      sortOrder: 0,
    },
  ],
  accessibleApps: [],
  accessibleAgents: [],
};

const request = (patch: Partial<ApprovalRequest> = {}) =>
  ({
    id: "apr_1",
    ontology: "fleet",
    actionType: "groundAircraft",
    status: "PENDING_APPROVAL",
    currentStage: 0,
    stages: [{ name: "review", approverGroups: ["approvers"] }],
    parameters: { aircraft: "9V-SKA" },
    decisions: [],
    actor: { id: "bob" },
    canDecide: true,
    canExecute: false,
    createdAt: "2026-12-23T08:00:00Z",
    ...patch,
  }) as unknown as ApprovalRequest;

const notification = (patch: Partial<NotificationInboxItem> = {}): NotificationInboxItem =>
  ({
    id: "ntf_1",
    recipientId: "zhang",
    ontology: "fleet",
    category: "ACTION_APPROVAL",
    severity: "URGENT",
    title: "groundAircraft waits for approval",
    body: "",
    deepLink: "?page=approvals&ontology=fleet&id=apr_1",
    resourceId: "apr_1",
    createdAt: "2026-12-23T08:00:00Z",
    ...patch,
  }) as NotificationInboxItem;

const agentRequest = (patch = {}) => ({
  approvalId: "apr_agent",
  sessionId: "ses_1",
  ontology: "fleet",
  requesterId: "bob",
  requiredApproverRole: "approvers",
  kind: "ACTION_EXECUTION",
  title: "Ground 9V-SKA",
  summary: "Cracked fan blade",
  payload: { actionName: "groundAircraft" },
  status: "PENDING",
  createdAt: "2026-12-23T08:00:00Z",
  ...patch,
});

const waitingRun = (patch: Partial<AgentWorkflowRun> = {}) => ({
  id: "run_1",
  workflowId: "wf_1",
  ontology: "fleet",
  workflowName: "Defect triage",
  status: "WAITING_APPROVAL",
  nodeStates: { sign_off: { nodeId: "sign_off", kind: "HUMAN_APPROVAL", status: "WAITING_APPROVAL" } },
  checkpointPayload: {
    label: "Sign off",
    prompt: "Release the aircraft?",
    approverRole: "approvers",
    context: { risk: "low" },
  },
  triggeredBy: "bob",
  startedAt: "2026-12-23T07:00:00Z",
  ...patch,
});

/** The services as Zhang sees them. Decisions are kept, so that a list loaded afterwards shows them. */
function services(inbox: NotificationInboxItem[] = [], routes: Parameters<typeof startBackend>[0] = {}) {
  let action = request();
  let agent = agentRequest();
  let run = waitingRun();
  return startBackend({
    "GET /iam/oauth/userinfo": () => ({ sub: "zhang", name: "Zhang Min", groups: ["approvers"] }),
    [`GET ${OMS}/portal/me`]: () => heldInPortal,
    [`GET ${OMS}/ontologies`]: () => ({ ontologies: [{ apiName: "hangar" }, { apiName: "fleet" }] }),
    [`GET ${OMS}/ontologies/fleet/compiled`]: () => ontology,
    [`GET ${OMS}/notifications/inbox`]: () => ({ data: inbox, unreadCount: inbox.length }),
    [`POST ${OMS}/notifications/inbox/ntf_1/read`]: () => ({ ...inbox[0], readAt: "2026-12-23T08:05:00Z" }),
    "GET /action/api/v1/approvals": ({ query }) => {
      const list = [action, request({ id: "apr_2" })].filter(
        (r) => !query.get("status") || r.status === query.get("status"),
      );
      return { approvals: list, total: list.length };
    },
    [`POST ${ACTION}/approvals/apr_1/approve`]: () => {
      action = request({ status: "APPLIED", currentStage: 1, canDecide: false });
      return { request: action };
    },
    "GET /query/api/v1/exports": () => ({ jobs: [], total: 0 }),
    "GET /iam/api/v1/iam/security-change-requests": () => ({ requests: [] }),
    "GET /iam/api/v1/iam/jit-elevations": () => ({ elevations: [] }),
    [`GET ${AGENT}/approvals`]: ({ query }) => ({
      approvals:
        query.get("ontology") === "fleet" && (!query.get("status") || agent.status === query.get("status"))
          ? [agent]
          : [],
    }),
    [`GET ${AGENT}/workflows/runs`]: ({ query }) => ({
      runs:
        query.get("ontology") === "fleet" && (!query.get("status") || run.status === query.get("status"))
          ? [run]
          : [],
    }),
    [`POST ${AGENT}/approvals/apr_agent/decide`]: ({ body }) => {
      agent = agentRequest({ status: (body as { approve: boolean }).approve ? "APPROVED" : "REJECTED" });
      return { approval: agent, execution: { approvalStatus: "EXECUTED" } };
    },
    [`POST ${AGENT}/workflows/runs/run_1/resume`]: () => {
      run = waitingRun({ status: "SUCCEEDED", checkpointPayload: undefined });
      return run;
    },
    ...routes,
  });
}

async function openFromInbox() {
  renderPage(<App />);
  await userEvent.click(await screen.findByTestId("portal-tab-notifications"));
  const openBtn = await screen.findByTestId("inbox-open-ntf_1");
  await userEvent.click(openBtn);
}

function openLink(link: string) {
  window.history.replaceState({}, "", `/${link}`);
  renderPage(<App />);
}

beforeEach(() => {
  saveStoredSession({
    clientId: OIDC_CLIENT_ID,
    accessToken: "h.e30.s",
    refreshToken: "refresh-1",
    expiresAt: Date.now() + 900_000,
    user: { sub: "zhang", name: "Zhang Min", groups: ["approvers"] },
  });
});

afterEach(() => {
  vi.unstubAllGlobals();
  sessionStorage.clear();
  window.history.replaceState({}, "", "/");
});

const ACTION_LINK = "?page=approvals&ontology=fleet&id=apr_1";
const AGENT_LINK = "?page=agent&ontology=fleet&session=ses_1&approval=apr_agent";
const WORKFLOW_LINK = "?page=agent&ontology=fleet&tab=workflows&run=run_1";

describe.each(LANGUAGES)("an approver who is held in the portal (%s)", (lang, texts) => {
  beforeEach(async () => {
    await i18n.changeLanguage(lang);
  });

  const arrivals = [
    ["the inbox", () => openFromInbox(), (deepLink: string) => [notification({ deepLink })]],
    ["a link", async (deepLink: string) => openLink(deepLink), () => []],
  ] as const;

  for (const [from, open, inbox] of arrivals) {
    it(`opens an action approval from ${from} and approves it`, async () => {
      const backend = services(inbox(ACTION_LINK));
      await open(ACTION_LINK);
      const stage = await screen.findByTestId("unified-approvals-page");
      const linked = await waitFor(
        () => stage.querySelector<HTMLElement>("[aria-current=true]") ?? Promise.reject(new Error("not marked")),
      );
      expect(linked.getAttribute("data-testid")).toBe("approval-queue-item-apr_1");
      await userEvent.click(screen.getByTestId("approval-approve-btn"));
      await waitFor(() => expect(backend.to("POST", `${ACTION}/approvals/apr_1/approve`)).toHaveLength(1));
    });

    it(`opens an agent approval from ${from} and approves it`, async () => {
      const backend = services(inbox(AGENT_LINK));
      await open(AGENT_LINK);
      const detail = await screen.findByTestId("approval-detail-pane");
      expect(await within(detail).findByText("Cracked fan blade")).toBeTruthy();
      await userEvent.type(screen.getByTestId("approval-comment-input"), "seen the pictures");
      await userEvent.click(screen.getByTestId("approval-approve-btn"));
      await waitFor(() => expect(backend.to("POST", `${AGENT}/approvals/apr_agent/decide`)).toHaveLength(1));
      const [decision] = backend.to("POST", `${AGENT}/approvals/apr_agent/decide`);
      expect(decision.body).toMatchObject({ approve: true, note: "seen the pictures" });
    });

    it(`opens a workflow checkpoint from ${from} and rejects it`, async () => {
      const backend = services(inbox(WORKFLOW_LINK));
      await open(WORKFLOW_LINK);
      const detail = await screen.findByTestId("approval-detail-pane");
      expect(await within(detail).findByText("Release the aircraft?")).toBeTruthy();
      expect(within(detail).getByText(/"risk": "low"/)).toBeTruthy();
      await userEvent.type(screen.getByTestId("approval-comment-input"), "risk check incomplete");
      await userEvent.click(screen.getByTestId("approval-reject-btn"));
      await waitFor(() => expect(backend.to("POST", `${AGENT}/workflows/runs/run_1/resume`)).toHaveLength(1));
      expect(backend.to("POST", `${AGENT}/workflows/runs/run_1/resume`)[0].body).toMatchObject({
        decision: "REJECT",
        comment: "risk check incomplete",
      });
    });

    it.each([
      ["ontology", "?page=ontology&ontology=fleet&tab=proposals&proposal=prop_1"],
      ["ops", "?page=ops"],
      ["media-sets", "?page=media-sets&ontology=fleet&mediaSetId=ms_1&draftId=d_1"],
      ["object-explorer", "?page=object-explorer&ontology=fleet&type=Aircraft&pk=9V-SKA&tab=comments"],
      ["other", "?page=packages"],
    ] as const)(`is told that %s needs the console, from ${from}`, async (page, link) => {
      services(inbox(link));
      await open(link);
      const notice = await screen.findByTestId("portal-console-only-banner");
      expect(within(notice).getByText(texts.portal[`consoleOnly_${page}`])).toBeTruthy();
      expect(notice.textContent).toContain("Finance desk");
      await userEvent.click(screen.getByTestId("portal-tab-home"));
      expect(screen.queryByTestId("portal-console-only-banner")).toBeNull();
    });
  }

  it("finds approvals in portal navigation and lists pending items", async () => {
    services();
    renderPage(<App />);
    await userEvent.click(await screen.findByTestId("portal-tab-approvals"));
    expect(await screen.findByTestId("approval-queue-item-apr_1")).toBeTruthy();
  });

  it("explains when the user cannot decide their own request", async () => {
    services([], {
      "GET /action/api/v1/approvals": () => ({
        approvals: [
          request({
            canDecide: false,
            cannotDecideCode: "SELF_APPROVAL_FORBIDDEN",
            cannotDecideReasons: ["SELF_APPROVAL_FORBIDDEN"],
          }),
        ],
        total: 1,
      }),
      [`GET ${AGENT}/approvals`]: () => ({ approvals: [] }),
      [`GET ${AGENT}/workflows/runs`]: () => ({ runs: [] }),
    });
    renderPage(<App />);
    await userEvent.click(await screen.findByTestId("portal-tab-approvals"));
    const reasons = await screen.findByTestId("approval-disabled-reasons");
    expect(reasons.textContent).toContain(texts.workspace.approvals.reasonSelfApproval);
  });

  it("is told when a linked approval cannot be found and still sees the others", async () => {
    services();
    openLink("?page=approvals&ontology=fleet&id=apr_gone");
    const banner = await screen.findByTestId("linked-approval-missing-banner");
    expect(banner.textContent).toContain("apr_gone");
    expect(screen.getByTestId("approval-queue-item-apr_1")).toBeTruthy();
  });
});

describe.each(LANGUAGES)("a requester who is held in the portal (%s)", (lang, texts) => {
  beforeEach(async () => {
    await i18n.changeLanguage(lang);
  });

  it("carries out an approved agent request that waited for them", async () => {
    let status = "APPROVED";
    const backend = services([], {
      [`GET ${AGENT}/approvals`]: () => ({
        approvals: [
          agentRequest({
            requesterId: "zhang",
            status,
            executionStatus: status === "APPROVED" ? "WAITING_FOR_REQUESTER" : "SUCCEEDED",
          }),
        ],
      }),
      [`POST ${AGENT}/approvals/apr_agent/execute`]: () => {
        status = "EXECUTED";
        return { execution: { approvalStatus: "COMMITTED" } };
      },
    });
    openLink(AGENT_LINK);
    const execBtn = await screen.findByTestId("approval-execute-btn");
    expect(screen.queryByTestId("approval-reject-btn")).toBeNull();
    await userEvent.click(execBtn);
    await waitFor(() => expect(backend.to("POST", `${AGENT}/approvals/apr_agent/execute`)).toHaveLength(1));
  });

  it("continues an approved workflow", async () => {
    let run = waitingRun({
      status: "WAITING_FOR_REQUESTER",
      triggeredBy: "zhang",
      startedVia: "ops-agent",
      checkpointPayload: undefined,
    });
    const backend = services([], {
      [`GET ${AGENT}/approvals`]: () => ({ approvals: [] }),
      [`GET ${AGENT}/workflows/runs`]: () => ({ runs: [run] }),
      [`POST ${AGENT}/workflows/runs/run_1/continue`]: () => {
        run = { ...run, status: "SUCCEEDED" };
        return run;
      },
    });
    openLink(WORKFLOW_LINK);
    const execBtn = await screen.findByTestId("approval-execute-btn");
    await userEvent.click(execBtn);
    await waitFor(() => expect(backend.to("POST", `${AGENT}/workflows/runs/run_1/continue`)).toHaveLength(1));
  });

  it("opens the page of an app from a link", async () => {
    const page = (id: string) => ({
      id,
      title: `Page ${id}`,
      widgets: [{ id: `w_${id}`, kind: "markdown_card", title: `Card ${id}`, markdownTemplate: `Text of ${id}` }],
    });
    const tower = { apiName: "tower", displayName: "Tower", pages: [page("arrivals"), page("departures")] };
    services([], {
      [`GET ${OMS}/ontologies/fleet/compiled`]: () => ({ ...ontology, workshopApps: { tower } }),
      [`GET ${OMS}/portal/me`]: () => ({
        ...heldInPortal,
        accessibleApps: [
          { ontology: "fleet", ontologyDisplayName: "Fleet", appName: "tower", displayName: "Tower", pageCount: 2 },
        ],
      }),
    });
    openLink("?app=tower&page=departures");
    expect(await screen.findByText("Text of departures")).toBeTruthy();
    expect(screen.getByTestId("portal-embedded-app").getAttribute("data-app-name")).toBe("tower");
  });

  it("is told that a linked app is not available to them", async () => {
    services();
    openLink("?app=tower&page=departures&ontology=fleet");
    const denied = await screen.findByTestId("portal-app-access-denied");
    expect(denied.textContent).toContain(texts.appBuilder.accessDeniedDesc);
  });
});

describe("the approvals of the portal", () => {
  beforeEach(async () => {
    await i18n.changeLanguage("en-US");
  });

  it("let a requester withdraw an agent request, but not approve it", async () => {
    services([], {
      [`GET ${AGENT}/approvals`]: () => ({
        approvals: [agentRequest({ requesterId: "zhang" })],
      }),
    });
    openLink(AGENT_LINK);
    await screen.findByTestId("approval-queue-item-apr_agent");
    expect((screen.getByTestId("approval-approve-btn") as HTMLButtonElement).disabled).toBe(true);
    expect(screen.getByTestId("approval-disabled-reasons")).toBeTruthy();
    expect((screen.getByTestId("approval-withdraw-btn") as HTMLButtonElement).disabled).toBe(false);
  });

  it("show why a decision was refused", async () => {
    services([], { [`POST ${AGENT}/approvals/apr_agent/decide`]: () => failure(403, "requires group finance") });
    openLink(AGENT_LINK);
    await screen.findByTestId("approval-queue-item-apr_agent");
    await userEvent.click(screen.getByTestId("approval-approve-btn"));
    expect((await screen.findByTestId("approval-decision-error")).textContent).toContain("requires group finance");
  });

  it("say when an approved request could not be carried out", async () => {
    services([], {
      [`POST ${AGENT}/approvals/apr_agent/decide`]: () => ({
        approval: agentRequest({ status: "APPROVED", executionStatus: "FAILED", executionError: "aircraft is in the air" }),
        execution: { approvalStatus: "FAILED", error: "aircraft is in the air" },
      }),
    });
    openLink(AGENT_LINK);
    await screen.findByTestId("approval-queue-item-apr_agent");
    await userEvent.click(screen.getByTestId("approval-approve-btn"));
    expect((await screen.findByTestId("approval-decision-error")).textContent).toContain("aircraft is in the air");
  });

  it("tell the requester later that an approved request could not be carried out", async () => {
    const failed = agentRequest({
      requesterId: "zhang",
      status: "APPROVED",
      executionStatus: "FAILED",
      executionError: "aircraft is in the air",
    });
    services([], { [`GET ${AGENT}/approvals`]: () => ({ approvals: [failed] }) });
    openLink(AGENT_LINK);
    const detail = await screen.findByTestId("approval-detail-pane");
    expect(await within(detail).findByText("aircraft is in the air")).toBeTruthy();
    expect(screen.queryByTestId("approval-approve-btn")).toBeNull();
  });

  it("fetch a linked action approval that is too old for the list", async () => {
    services([], { [`GET ${ACTION}/approvals/apr_old`]: () => request({ id: "apr_old" }) });
    openLink("?page=approvals&ontology=fleet&id=apr_old");
    expect(await screen.findByTestId("approval-queue-item-apr_old")).toBeTruthy();
  });

  it("open for a link that was followed before signing in", async () => {
    sessionStorage.setItem(
      `onto_iam_pkce:${OIDC_CLIENT_ID}`,
      JSON.stringify({
        verifier: "v",
        state: "st",
        redirectUri: `${window.location.origin}/auth/callback`,
        search: ACTION_LINK,
      }),
    );
    localStorage.clear();
    window.history.replaceState({}, "", "/auth/callback?code=c&state=st");
    services([], {
      "POST /iam/oauth/token": () => ({ access_token: "h.e30.s", refresh_token: "r", expires_in: 900 }),
    });
    renderPage(<App />);
    expect(await screen.findByTestId("approval-queue-item-apr_1")).toBeTruthy();
    expect(window.location.pathname + window.location.search).toBe(`/${ACTION_LINK}`);
  });

  it("leave the console to those who may switch to it", async () => {
    services([notification({ deepLink: "?page=packages" })], {
      [`GET ${OMS}/portal/me`]: () => ({ ...heldInPortal, canSwitchConsole: true }),
    });
    await openFromInbox();
    await waitFor(() => expect(screen.queryByTestId("business-portal-shell")).toBeNull());
    expect(await screen.findByTestId("environment-rail-shell")).toBeTruthy();
  });
});

describe("the approvals of the console", () => {
  beforeEach(async () => {
    await i18n.changeLanguage("en-US");
  });

  const inConsole = (inbox: NotificationInboxItem[] = [], routes: Parameters<typeof startBackend>[0] = {}) =>
    services(inbox, {
      [`GET ${OMS}/portal/me`]: () => ({ ...heldInPortal, canSwitchConsole: true, defaultMode: "console" }),
      [`GET ${ACTION}/scenarios`]: () => ({ data: [] }),
      ...routes,
    });
  const marked = () =>
    waitFor(
      () =>
        document.querySelector<HTMLElement>("[data-testid^='approval-queue-item-'][aria-current=true]") ??
        Promise.reject(new Error("not marked")),
    );

  it("open at the request that a link points to", async () => {
    inConsole();
    openLink("?page=approvals&ontology=fleet&id=apr_2");
    expect((await marked()).getAttribute("data-testid")).toBe("approval-queue-item-apr_2");
  });

  it("open at the request of a notification, also a second time", async () => {
    inConsole([notification({ deepLink: "?page=approvals&ontology=fleet&id=apr_2" }), notification({ id: "ntf_2" })]);
    openLink("?page=notifications");
    await userEvent.click(await screen.findByTestId("inbox-open-ntf_1"));
    expect((await marked()).getAttribute("data-testid")).toBe("approval-queue-item-apr_2");
    await userEvent.click(screen.getByTestId("group-rail-governance"));
    await userEvent.click(screen.getByTestId("module-nav-notifications"));
    await userEvent.click(await screen.findByTestId("inbox-open-ntf_2"));
    await waitFor(async () => expect((await marked()).getAttribute("data-testid")).toBe("approval-queue-item-apr_1"));
  });
});

describe("the link of a notification", () => {
  it("falls back to the ontology of the notification", () => {
    expect(resolvePortalLink("?page=approvals&id=apr_1", "fleet")).toEqual({
      kind: "approvals",
      target: { kind: "actions", ontology: "fleet", id: "apr_1" },
    });
  });

  it("names an app by itself, whose page is no page of the console", () => {
    const apps = [{ ontology: "fleet", appName: "tower" }];
    const tower = { kind: "app", ontology: "fleet", appName: "tower", pageId: "ops" };
    expect(resolvePortalLink("?app=tower&page=ops", "supply_chain", apps)).toEqual(tower);
    expect(resolvePortalLink("?app=tower&page=ops&ontology=fleet")).toEqual(tower);
  });

  it("leads to the inbox or home where it names no other page", () => {
    expect(resolvePortalLink("?page=notifications")).toEqual({ kind: "inbox" });
    expect(resolvePortalLink("")).toEqual({ kind: "home" });
  });
});

it("keeps the texts of agent approvals aligned in both languages", () => {
  expect(Object.keys(enUS.agentApprovals)).toEqual(Object.keys(zhCN.agentApprovals));
  for (const text of Object.values(enUS.agentApprovals)) expect(text).not.toMatch(/[\u4e00-\u9fff]/);
});
