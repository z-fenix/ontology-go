export type WorkspaceGroupKey = "daily" | "modeling" | "data" | "agents" | "governance";

export type WorkspaceModuleKey =
  | "overview"
  | "approvals"
  | "object-explorer"
  | "workshop"
  | "quiver"
  | "reports"
  | "ontology-manager"
  | "model-studio"
  | "function-hosting"
  | "packages"
  | "developer-console"
  | "pipeline-builder"
  | "media-sets"
  | "vertex"
  | "agent-studio"
  | "iam-console"
  | "compliance-governance"
  | "notifications"
  | "platform-monitor";

export interface WorkspaceGroupDef {
  key: WorkspaceGroupKey;
  labelKey: string;
}

export interface WorkspaceModuleDef {
  key: WorkspaceModuleKey;
  group: WorkspaceGroupKey;
  labelKey: string;
  /** Whether the module edits schema/model (main branch displays "主干，模型只读"). */
  modelingReadOnlyOnMain?: boolean;
  /** Whether the module requires compiled ontology metadata before rendering. */
  needsCompiledOntology?: boolean;
  /** Optional role/group predicate; if false, shown with lock icon and forbidden empty state. */
  requiredRoleHint?: string;
  checkAccess?: (ctx: { roles: string[]; groups: string[] }) => boolean;
}

export const WORKSPACE_GROUPS: WorkspaceGroupDef[] = [
  { key: "daily", labelKey: "workspace.groups.daily" },
  { key: "modeling", labelKey: "workspace.groups.modeling" },
  { key: "data", labelKey: "workspace.groups.data" },
  { key: "agents", labelKey: "workspace.groups.agents" },
  { key: "governance", labelKey: "workspace.groups.governance" },
];

const hasAnyPrivilege = (ctx: { roles: string[]; groups: string[] }, targets: string[]) => {
  const all = new Set([...ctx.roles, ...ctx.groups].map((v) => v.trim().toLowerCase()));
  return targets.some((t) => all.has(t));
};

export const WORKSPACE_MODULES: WorkspaceModuleDef[] = [
  // Daily (日常)
  { key: "overview", group: "daily", labelKey: "workspace.modules.overview" },
  { key: "approvals", group: "daily", labelKey: "workspace.modules.approvals" },
  { key: "object-explorer", group: "daily", labelKey: "workspace.modules.object-explorer", needsCompiledOntology: true },
  { key: "workshop", group: "daily", labelKey: "workspace.modules.workshop", needsCompiledOntology: true },
  { key: "quiver", group: "daily", labelKey: "workspace.modules.quiver", needsCompiledOntology: true },
  { key: "reports", group: "daily", labelKey: "workspace.modules.reports", needsCompiledOntology: true },
  // Modeling (建模)
  { key: "ontology-manager", group: "modeling", labelKey: "workspace.modules.ontology-manager", modelingReadOnlyOnMain: true, needsCompiledOntology: true },
  { key: "model-studio", group: "modeling", labelKey: "workspace.modules.model-studio", modelingReadOnlyOnMain: true, needsCompiledOntology: true },
  { key: "function-hosting", group: "modeling", labelKey: "workspace.modules.function-hosting", modelingReadOnlyOnMain: true, needsCompiledOntology: true },
  { key: "packages", group: "modeling", labelKey: "workspace.modules.packages", modelingReadOnlyOnMain: true },
  { key: "developer-console", group: "modeling", labelKey: "workspace.modules.developer-console", modelingReadOnlyOnMain: true },
  // Data (数据)
  { key: "pipeline-builder", group: "data", labelKey: "workspace.modules.pipeline-builder", needsCompiledOntology: true },
  { key: "media-sets", group: "data", labelKey: "workspace.modules.media-sets", needsCompiledOntology: true },
  { key: "vertex", group: "data", labelKey: "workspace.modules.vertex", needsCompiledOntology: true },
  // Agents (智能体)
  { key: "agent-studio", group: "agents", labelKey: "workspace.modules.agent-studio", needsCompiledOntology: true },
  // Governance (治理)
  {
    key: "iam-console",
    group: "governance",
    labelKey: "workspace.modules.iam-console",
    requiredRoleHint: "platform_admin / org_admin",
    checkAccess: (ctx) =>
      ctx.roles.length === 0 && ctx.groups.length === 0
        ? true
        : hasAnyPrivilege(ctx, ["platform_admin", "org_admin", "sys_admin", "security_admin", "iam_admin"]),
  },
  {
    key: "compliance-governance",
    group: "governance",
    labelKey: "workspace.modules.compliance-governance",
    requiredRoleHint: "platform_admin / org_admin / compliance_auditor",
    checkAccess: (ctx) =>
      ctx.roles.length === 0 && ctx.groups.length === 0
        ? true
        : hasAnyPrivilege(ctx, ["platform_admin", "org_admin", "sys_admin", "security_admin", "compliance_auditor", "auditors"]),
  },
  { key: "notifications", group: "governance", labelKey: "workspace.modules.notifications" },
  { key: "platform-monitor", group: "governance", labelKey: "workspace.modules.platform-monitor", needsCompiledOntology: true },
];

export function findModuleDef(key: WorkspaceModuleKey): WorkspaceModuleDef {
  return WORKSPACE_MODULES.find((m) => m.key === key) ?? WORKSPACE_MODULES[0];
}

export function modulesForGroup(group: WorkspaceGroupKey): WorkspaceModuleDef[] {
  return WORKSPACE_MODULES.filter((m) => m.group === group);
}

export interface ParsedWorkspaceLink {
  uiMode: "console" | "portal" | null;
  module: WorkspaceModuleKey | null;
  ontology?: string;
  branch?: string;
  appName?: string;
  pageId?: string;
  savedViewId?: string;
  approvalId?: string;
  reportId?: string;
  snapshotId?: string;
  objectType?: string;
  objectPk?: string;
  tab?: string;
  recognized: boolean;
}

/**
 * Resolves both redesigned and legacy query-string deep links.
 * Legacy rules:
 * - page=approvals | page=agent&approval=... | page=agent&tab=workflows&run=... -> approvals (targeting that ID)
 * - app=... -> workshop; mode=portal -> business portal
 * - reports, packages, developer-console, ontology, ops, media-sets, object-explorer, explorer, notifications -> matching modules
 * - module=reports, in messages from before 1.4.0, means page=reports
 * - Unrecognized links stay in notifications inbox if opened from a notification, or open overview when navigated directly.
 */
export function parseWorkspaceLink(search: string, fromNotification = false): ParsedWorkspaceLink {
  const clean = search.startsWith("?") ? search.slice(1) : search;
  const qs = new URLSearchParams(clean);
  const mode = qs.get("mode") || "";
  const page = qs.get("page") || (qs.get("module") === "reports" ? "reports" : "");
  const app = qs.get("app") || "";
  const ontology = qs.get("ontology") || undefined;
  const branch = qs.get("branch") || undefined;
  const tab = qs.get("tab") || undefined;
  const type = qs.get("type") || undefined;
  const pk = qs.get("pk") || undefined;
  const savedView = qs.get("savedView") || undefined;

  const base: ParsedWorkspaceLink = {
    uiMode: mode === "portal" ? "portal" : mode === "console" ? "console" : null,
    module: null,
    ontology,
    branch,
    appName: app || undefined,
    savedViewId: savedView,
    reportId: qs.get("reportId") || undefined,
    snapshotId: qs.get("snapshotId") || undefined,
    objectType: type,
    objectPk: pk,
    tab,
    recognized: false,
  };

  if (app) {
    return { ...base, module: "workshop", pageId: page || undefined, recognized: true };
  }

  if (page === "approvals") {
    return { ...base, module: "approvals", approvalId: qs.get("id") || undefined, recognized: true };
  }

  if (page === "agent") {
    const approval = qs.get("approval");
    const run = qs.get("run");
    if (approval) {
      return { ...base, module: "approvals", approvalId: approval, recognized: true };
    }
    if (tab === "workflows" && run) {
      return { ...base, module: "approvals", approvalId: run, recognized: true };
    }
    return { ...base, module: "agent-studio", recognized: true };
  }

  const pageMap: Record<string, WorkspaceModuleKey> = {
    overview: "overview",
    notifications: "notifications",
    reports: "reports",
    packages: "packages",
    "developer-console": "developer-console",
    developer: "developer-console",
    ontology: "model-studio",
    "model-studio": "model-studio",
    "ontology-manager": "ontology-manager",
    ops: "platform-monitor",
    "platform-monitor": "platform-monitor",
    "media-sets": "media-sets",
    "object-explorer": "object-explorer",
    explorer: "object-explorer",
    quiver: "quiver",
    workshop: "workshop",
    vertex: "vertex",
    "pipeline-builder": "pipeline-builder",
    "function-hosting": "function-hosting",
    "iam-console": "iam-console",
    "compliance-governance": "compliance-governance",
  };

  if (page && pageMap[page]) {
    return { ...base, module: pageMap[page], recognized: true };
  }

  if (mode === "portal") {
    return { ...base, module: "overview", recognized: true };
  }

  return {
    ...base,
    module: fromNotification ? "notifications" : "overview",
    recognized: !page,
  };
}

/** A report that a link opens, with the snapshots of the reader if it names one. */
export interface LinkedReport {
  reportId: string;
  snapshotId?: string;
}

export function linkedReportOf(link: ParsedWorkspaceLink): LinkedReport | null {
  return link.reportId ? { reportId: link.reportId, snapshotId: link.snapshotId } : null;
}
