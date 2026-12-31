import { cleanup, fireEvent, render, screen, waitFor } from "@testing-library/react";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import type { SessionConfig } from "./api";
import { ThemeProvider, ToastProvider } from "./design-system";
import i18n from "./i18n";
import { LiveReportsView } from "./modules/LiveReportsView";
import { ModernToastProvider } from "./primitives";
import type { CompiledOntology, LiveReportSubscription, PortalMeResponse } from "./types";
import { resolvePortalLink } from "./utils/portalLink";
import { BusinessPortalShell } from "./workspace/BusinessPortalShell";
import { linkedReportOf, parseWorkspaceLink } from "./workspace/navigation";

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

const report = {
  reportId: "rpt_1", ontology: "mro", title: "Aircraft dossier", visibility: "ORG", createdBy: "alice", myRole: "OWNER", sections: [],
  parameters: [
    { name: "aircraft", label: "Tail", kind: "objectRef", objectType: "Aircraft", required: true },
    { name: "period", kind: "string", required: true },
  ],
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
    if (url.includes("/download")) {
      return new Response("%PDF-", { status: 200, headers: { "Content-Disposition": 'attachment; filename="Dossier_B-1001.pdf"' } });
    }
    if (url.includes("/snapshots")) return json({ data: [snapshot] });
    if (/\/reports(\?|$)/.test(url)) return json({ data: [report] });
    if (url.endsWith("/reports/rpt_1")) return json({ ...report, ...body });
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

  it("opens from the link of a message with the snapshots of the reader", async () => {
    stubServer();
    const followed = vi.fn();
    const link = linkedReportOf(parseWorkspaceLink("?page=reports&ontology=mro&reportId=rpt_1&snapshotId=rsnp_1", true));
    render(<ToastProvider><LiveReportsView ontology={ontology} session={session} linkedReport={link} onLinkFollowed={followed} /></ToastProvider>);
    expect((await screen.findByTestId("report-snap-row-rsnp_1")).textContent).toContain("Dossier_B-1001.pdf");
    expect(followed).toHaveBeenCalled();
  });

  it("loses the default value when a parameter becomes an object set", async () => {
    const requests = await openReport();
    await screen.findByTestId("report-preview-notice");
    fireEvent.change(screen.getByPlaceholderText("default"), { target: { value: "Q1" } });
    fireEvent.change(screen.getByDisplayValue("string"), { target: { value: "objectSet" } });
    fireEvent.click(screen.getByTestId("live-reports-save-btn"));
    await waitFor(() => {
      const saved = requests.find((r) => r.method === "PUT" && r.url.endsWith("/reports/rpt_1"))?.body.parameters as { name: string }[];
      expect(saved?.find((p) => p.name === "period")).toEqual({ name: "period", kind: "objectSet", required: true });
    });
  });
});

describe("a report in the business portal", () => {
  function openPortal(initialLink = "", onInitialLinkFollowed?: () => void) {
    const requests = stubServer();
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
          initialStage="reports" initialLink={initialLink} onInitialLinkFollowed={onInitialLinkFollowed} onInboxChanged={() => {}} onOpenNotification={() => {}}
          onMarkAllNotificationsRead={() => {}} onSignOut={() => {}} onRefreshPortal={() => {}}
        />
      </ModernToastProvider></ToastProvider></ThemeProvider>,
    );
    return requests;
  }

  it("is a preview while required parameters are missing", async () => {
    openPortal();
    fireEvent.click(await screen.findByRole("button", { name: i18n.t("workspace.portal.openReport") }));
    expect((await screen.findByTestId("report-preview-notice")).textContent).toContain("aircraft, period");
    expect((screen.getByRole("button", { name: "PDF" }) as HTMLButtonElement).disabled).toBe(true);
  });

  it("downloads the snapshot that a message links to", async () => {
    const save = vi.spyOn(HTMLAnchorElement.prototype, "click").mockImplementation(() => {});
    vi.stubGlobal("URL", Object.assign(URL, { createObjectURL: () => "blob:x", revokeObjectURL: () => {} }));
    const followed = vi.fn();
    const requests = openPortal("?page=reports&ontology=fleet&reportId=rpt_1&snapshotId=rsnp_1", followed);
    expect(await screen.findByText(i18n.t("liveReports.snapDownloadedToast", { filename: "Dossier_B-1001.pdf" }))).toBeTruthy();
    expect(requests.some((r) => r.url.endsWith("/ontologies/fleet/reports/snapshots/rsnp_1/download"))).toBe(true);
    expect(save).toHaveBeenCalledTimes(1);
    expect(followed).toHaveBeenCalledTimes(1); // the link is not followed again when the portal is opened anew
  });

  it("opens the report that a message links to", async () => {
    openPortal("?page=reports&ontology=mro&reportId=rpt_1");
    expect(await screen.findByTestId("portal-embedded-report")).toBeTruthy();
  });
});

it("still follows the links of older messages", () => {
  const link = "/?module=reports&ontology=mro&reportId=rpt_1&snapshotId=rsnp_1";
  expect(parseWorkspaceLink(link.slice(1), true)).toMatchObject({ module: "reports", ontology: "mro", reportId: "rpt_1", snapshotId: "rsnp_1" });
  expect(resolvePortalLink(link)).toEqual({ kind: "report", ontology: "mro", reportId: "rpt_1", snapshotId: "rsnp_1" });
});
