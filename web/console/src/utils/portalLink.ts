/** One approval that a link points at. */
export interface ApprovalTarget {
  /** Actions and scenario commits are decided at the action service, agent requests and workflow steps at the agent. */
  kind: "actions" | "agents";
  ontology: string;
  id: string;
}

/** Pages that notifications link to and that exist only in the governance console. */
const CONSOLE_PAGES = ["ontology", "ops", "media-sets", "object-explorer"] as const;
export type ConsolePage = (typeof CONSOLE_PAGES)[number] | "other";

export type PortalDestination =
  | { kind: "home" }
  | { kind: "inbox" }
  | { kind: "approvals"; target: ApprovalTarget }
  | { kind: "report"; ontology: string; reportId?: string; snapshotId?: string }
  | { kind: "app"; ontology: string; appName: string; pageId?: string; savedViewId?: string }
  | { kind: "console"; page: ConsolePage };

/**
 * Tells where the link of a notification ("?page=…&ontology=…") or of an app ("?app=…&page=…") leads for somebody who
 * works in the portal. A link that names no ontology means the given one; an app is also looked for among the given apps.
 */
export function resolvePortalLink(
  link: string,
  ontology = "",
  apps: ReadonlyArray<{ ontology: string; appName: string }> = [],
): PortalDestination {
  const params = new URLSearchParams(link.slice(link.indexOf("?") + 1));
  // Messages from before 1.4.0 have module=reports.
  const page = params.get("page") ?? (params.get("module") === "reports" ? "reports" : "");
  const appName = params.get("app");
  if (appName) {
    const homes = apps.filter((a) => a.appName === appName).map((a) => a.ontology);
    const home = homes.includes(ontology) ? ontology : (homes[0] ?? ontology);
    const savedViewId = params.get("savedView") || undefined;
    return { kind: "app", ontology: params.get("ontology") || home, appName, pageId: page || undefined, savedViewId };
  }
  const target = { ontology: params.get("ontology") || ontology };
  switch (page) {
    case "":
      return { kind: "home" };
    case "notifications":
      return { kind: "inbox" };
    case "approvals":
      return { kind: "approvals", target: { ...target, kind: "actions", id: params.get("id") ?? "" } };
    case "agent": {
      const id = params.get("approval") ?? params.get("run");
      return id ? { kind: "approvals", target: { ...target, kind: "agents", id } } : { kind: "console", page: "other" };
    }
    case "reports":
      return {
        kind: "report", ...target, reportId: params.get("reportId") || undefined, snapshotId: params.get("snapshotId") || undefined,
      };
    case "explorer":
      return { kind: "console", page: "object-explorer" };
    default:
      return { kind: "console", page: CONSOLE_PAGES.find((p) => p === page) ?? "other" };
  }
}
