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
  | { kind: "console"; page: ConsolePage };

/** Tells where the link of a notification ("?page=…&ontology=…") leads for somebody who works in the portal. */
export function resolvePortalLink(link: string, ontology = ""): PortalDestination {
  const params = new URLSearchParams(link.slice(link.indexOf("?") + 1));
  const page = params.get("page") ?? "";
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
    case "explorer":
      return { kind: "console", page: "object-explorer" };
    default:
      return { kind: "console", page: CONSOLE_PAGES.find((p) => p === page) ?? "other" };
  }
}
