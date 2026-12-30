import { cleanup, fireEvent, render, screen, waitFor } from "@testing-library/react";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import type { SessionConfig } from "./api";
import { ThemeProvider, ToastProvider } from "./design-system";
import i18n from "./i18n";
import { LiveReportsView } from "./modules/LiveReportsView";
import { ModernToastProvider } from "./primitives";
import type { CompiledOntology, LiveReportSubscription, PortalMeResponse } from "./types";
import { BusinessPortalShell } from "./workspace/BusinessPortalShell";

const session: SessionConfig = { ontology: "mro", actor: "alice", groups: "admins", token: "", scenarioId: "" };
const ontology: CompiledOntology = {
  apiName: "mro", displayName: "MRO", version: 1, checksum: "c", objectTypes: {}, linkTypes: {}, actionTypes: {},
};

const subscription: LiveReportSubscription = {
  subscriptionId: "rsub_1", reportId: "rpt_1", ontology: "mro", name: "Weekly", cronExpr: "0 8 * * 1", timezone: "UTC",
  recipientUsers: ["alice"], recipientGroups: [], channelIds: [], attachPdfOnDirectEmail: false, snapshotTtlHours: 168, enabled: true,
  parameters: { period: "Q1" }, createdBy: "alice", createdAt: "2026-12-01T00:00:00Z", updatedAt: "2026-12-01T00:00:00Z",
};
const snapshot = {
  snapshotId: "rsnp_1", dossierJobId: "dos_1", reportId: "rpt_1", ontology: "mro", recipientId: "alice", filename: "Dossier_B-1001.pdf",
  watermarkText: "recipient=alice", sha256: "x", sizeBytes: 2048, renderedAt: "2026-12-01T00:00:00Z", expiresAt: "2027-12-01T00:00:00Z",
};

/** A server with one report that needs an aircraft and a period, and the requests that it got. */
function stubServer() {
  const requests: { method: string; url: string; body: Record<string, unknown> }[] = [];
  vi.stubGlobal("fetch", vi.fn(async (input: RequestInfo | URL, init?: RequestInit) => {
    const url = String(input);
    const method = init?.method ?? "GET";
    const body = typeof init?.body === "string" ? (JSON.parse(init.body) as Record<string, unknown>) : {};
    requests.push({ method, url, body });
    const json = (value: unknown) => new Response(JSON.stringify(value), { status: 200, headers: { "Content-Type": "application/json" } });
    if (url.includes("/render")) {
      const given = (body.parameters ?? {}) as Record<string, unknown>;
      const missing = ["aircraft", "period"].filter((name) => !(name in given));
      return json({
        reportId: "rpt_1", ontology: "mro", ontologyVersion: 1, title: "Dossier {{params.aircraft.tailNumber}}", actor: "alice", orgId: "default",
        branch: "main", evaluatedAt: "2026-12-01T00:00:00Z", totalRows: 0, sensitivity: "INTERNAL", redactedColumns: [], markingsSeen: [], sections: [],
        ...(missing.length > 0 ? { preview: true, missingParameters: missing } : {}),
      });
    }
    if (url.includes("/subscriptions")) return json(method === "GET" ? { data: [subscription] } : subscription);
    if (url.includes("/snapshots")) return json({ data: [snapshot] });
    if (/\/reports(\?|$)/.test(url)) {
      return json({
        data: [{
          reportId: "rpt_1", ontology: "mro", title: "Aircraft dossier", visibility: "ORG", createdBy: "alice", myRole: "OWNER", sections: [],
          parameters: [
            { name: "aircraft", label: "Tail", kind: "objectRef", objectType: "Aircraft", required: true },
            { name: "period", kind: "string", required: true },
          ],
        }],
      });
    }
    return json({ data: [] });
  }));
  return requests;
}

beforeEach(async () => {
  window.history.replaceState(null, "", "/");
  await i18n.changeLanguage("en-US");
});

afterEach(() => {
  cleanup();
  vi.unstubAllGlobals();
});

describe("report with required parameters", () => {
  async function openReport() {
    const requests = stubServer();
    render(<ToastProvider><LiveReportsView ontology={ontology} session={session} /></ToastProvider>);
    fireEvent.click(await screen.findByText("Aircraft dossier"));
    return requests;
  }

  it("is marked as a preview until every required parameter has a value", async () => {
    await openReport();
    const notice = await screen.findByTestId("report-preview-notice");
    expect(notice.textContent).toContain("Tail");
    expect(notice.textContent).toContain("period");

    fireEvent.change(screen.getByPlaceholderText("Tail (objectRef)"), { target: { value: "B-1001" } });
    fireEvent.change(screen.getByPlaceholderText("period (string)"), { target: { value: "Q3" } });
    fireEvent.click(screen.getByTestId("live-reports-refresh-btn"));
    await waitFor(() => expect(screen.queryByTestId("report-preview-notice")).toBeNull());
  });

  it("is subscribed to with the parameters on the screen, which an existing subscription can take over", async () => {
    const requests = await openReport();
    await screen.findByTestId("report-preview-notice");
    fireEvent.change(screen.getByPlaceholderText("Tail (objectRef)"), { target: { value: "B-1001" } });
    fireEvent.change(screen.getByPlaceholderText("period (string)"), { target: { value: "Q3" } });
    fireEvent.click(screen.getByTestId("live-reports-subscriptions-btn"));
    const row = await screen.findByTestId("report-sub-row-rsub_1");
    expect(row.textContent).toContain("period = Q1");
    expect(screen.getByTestId("report-sub-params").textContent).toContain("Tail = B-1001");

    fireEvent.change(screen.getByTestId("report-sub-name-input"), { target: { value: "Nightly" } });
    fireEvent.click(screen.getByTestId("report-sub-create-btn"));
    fireEvent.click(await screen.findByTestId("report-sub-use-params-btn-rsub_1"));
    const parameters = { aircraft: "B-1001", period: "Q3" };
    await waitFor(() => {
      expect(requests.find((r) => r.method === "POST" && r.url.endsWith("/subscriptions"))?.body.parameters).toEqual(parameters);
      expect(requests.find((r) => r.method === "PUT" && r.url.endsWith("/subscriptions/rsub_1"))?.body).toEqual({ parameters });
    });
  });

  it("shows which snapshots an automation made", async () => {
    await openReport();
    await screen.findByTestId("report-preview-notice");
    fireEvent.click(screen.getByTestId("live-reports-subscriptions-btn"));
    fireEvent.click(await screen.findByText("My Watermarked Snapshots (1)"));
    expect((await screen.findByTestId("report-snap-row-rsnp_1")).textContent).toContain("Automation");
  });

  it("is a preview in the business portal, too", async () => {
    stubServer();
    const me = {
      orgId: "default", actor: "alice", isAdmin: false, defaultMode: "portal", canSwitchConsole: false, accessibleApps: [], accessibleAgents: [],
      workspaces: [{
        id: "w", orgId: "default", slug: "ops", displayName: "Ops", description: "", icon: "layout-grid", targetRoles: [], targetGroups: [],
        pinnedApps: [], pinnedReports: [{ ontology: "mro", reportId: "rpt_1", label: "Aircraft dossier" }], pinnedAgents: [],
        showInbox: true, allowConsoleSwitch: false, sortOrder: 0,
      }],
    } as unknown as PortalMeResponse;
    render(
      <ThemeProvider><ToastProvider><ModernToastProvider>
        <BusinessPortalShell
          session={session} portalMe={me} ontologies={[]} userDisplayName="Alice" unreadNotifications={0} recentNotifications={[]} notifyLiveConnected
          initialStage="reports" onInboxChanged={() => {}} onOpenNotification={() => {}} onMarkAllNotificationsRead={() => {}} onSignOut={() => {}}
          onRefreshPortal={() => {}}
        />
      </ModernToastProvider></ToastProvider></ThemeProvider>,
    );
    fireEvent.click(await screen.findByRole("button", { name: i18n.t("workspace.portal.openReport") }));
    expect((await screen.findByTestId("report-preview-notice")).textContent).toContain("aircraft, period");
    expect((screen.getByRole("button", { name: "PDF" }) as HTMLButtonElement).disabled).toBe(true);
  });
});
