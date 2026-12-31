import {
  Building2,
  ExternalLink,
  FolderTree,
  KeyRound,
  Play,
  Plus,
  RefreshCw,
  Search,
  ShieldAlert,
  ShieldCheck,
  Tag,
  Trash2,
  UserPlus,
} from "lucide-react";
import { useCallback, useEffect, useState } from "react";
import { useTranslation } from "react-i18next";
import {
  createDeclassifyGrant,
  deleteDeclassifyGrant,
  discoverIdentityProviders,
  iamRequest,
  importSAMLMetadata,
  isForbidden,
  listDeclassifyGrants,
  listOntologies,
  listSCIMTokens,
  samlMetadataUrl,
  type SessionConfig,
} from "../api";
import { countOutstanding, OutstandingRightsCard, type OutstandingRights } from "../components/OutstandingRightsCard";
import { AccessRecertificationPanel } from "../components/AccessRecertificationPanel";
import { ScimDirectorySyncPanel } from "../components/ScimDirectorySyncPanel";
import { SecurityVaultAndAbacPanel } from "../components/SecurityVaultAndAbacPanel";
import { TenantGovernancePanel } from "../components/TenantGovernancePanel";
import type { CompiledOntology, MarkingDeclassifyGrant, ProviderDiscoveryMatch } from "../types";
import {
  Badge,
  Button,
  Callout,
  Card,
  CardBody,
  CardHeader,
  FieldLabel,
  Input,
  Modal,
  Select,
  Spinner,
  Switch,
  Textarea,
  useToast,
  type BadgeTone,
} from "../design-system";
import { getCurrentLocale } from "../i18n";
import { resolveOntologyName, resolveSensitivityLabel, translateApiError } from "../i18n/ontology";
import { IAM_PUBLIC_URL } from "../oidc";

interface IamOrg {
  id: string;
  name: string;
  displayName: string;
  description: string;
  status: string;
  mfaRequired: boolean;
  demoLoginEnabled: boolean;
  accessTokenTtlSeconds: number;
  refreshTokenTtlSeconds: number;
  allowedOntologies: string[];
}

interface IamGroup {
  id: string;
  orgId: string;
  parentId?: string;
  name: string;
  displayName: string;
  path: string;
  clearance: string;
  description: string;
  memberCount?: number;
}

interface IamUser {
  id: string;
  orgId: string;
  username: string;
  email: string;
  displayName: string;
  kind: string;
  status: string;
  clearance?: string;
  effectiveClearance?: string;
  mfaEnabled: boolean;
  failedLoginCount: number;
  groups?: string[];
  groupIds?: string[];
  roles?: string[];
  lastLoginAt?: string;
}

interface IamRole {
  id: string;
  orgId: string;
  name: string;
  displayName: string;
  description: string;
  systemBuiltin: boolean;
}

interface IamRoleAssignment {
  roleId: string;
  roleName?: string;
  subjectType: string;
  subjectId: string;
}

interface IamGrant {
  id: string;
  orgId: string;
  subjectType: string;
  subjectId: string;
  objectType: string;
  objectId: string;
  relation: string;
  createdBy: string;
}

interface IamApp {
  clientId: string;
  orgId: string;
  name: string;
  displayName: string;
  description: string;
  clientType: string;
  redirectUris: string[];
  grantTypes: string[];
  allowedScopes: string[];
  allowedOntologies: string[];
  homepageUrl?: string;
  requirePkce: boolean;
  enabled: boolean;
}

interface IamKey {
  kid: string;
  alg: string;
  status: string;
  createdAt: string;
  rotatedAt?: string;
}

interface IamSession {
  id: string;
  userId: string;
  username?: string;
  clientId: string;
  impersonatorId?: string;
  ipAddr: string;
  lastSeenAt: string;
  expiresAt: string;
}

interface IamPAT {
  id: string;
  userId: string;
  username?: string;
  name: string;
  prefix: string;
  scopes: string[];
  revokedAt?: string;
  createdAt: string;
}

interface IamProvider {
  id: string;
  orgId: string;
  name: string;
  displayName: string;
  providerType: string;
  enabled: boolean;
  config: Record<string, unknown>;
  hasSecret: boolean;
  jitEnabled: boolean;
  allowedEmailDomains?: string[];
}

interface IamAudit {
  id: number;
  actorId: string;
  action: string;
  targetType: string;
  targetId: string;
  outcome: string;
  ipAddr: string;
  createdAt: string;
  detail?: Record<string, unknown>;
}

interface FgaTuple {
  user: string;
  relation: string;
  object: string;
}

interface IamMarking {
  id: string;
  orgId: string;
  category: string;
  name: string;
  displayName: string;
  description: string;
  color: string;
  assignmentCount?: number;
}

interface IamMarkingAssignment {
  markingId: string;
  orgId: string;
  subjectType: "user" | "group" | string;
  subjectId: string;
  subjectName?: string;
  expiresAt?: string;
  grantedBy?: string;
  createdAt?: string;
}

type IamSection =
  | "users"
  | "orgs-groups"
  | "roles-grants"
  | "markings"
  | "recertification"
  | "restricted-views"
  | "openfga"
  | "apps"
  | "providers"
  | "scim"
  | "keys-sessions"
  | "secrets-vault"
  | "egress-policy"
  | "audit";

const MARKING_CATEGORIES = ["CLASSIFICATION", "COMPARTMENT", "EXPORT_CONTROL", "ORGANIZATION"] as const;

const CLEARANCES = ["PUBLIC", "INTERNAL", "CONFIDENTIAL", "RESTRICTED"];

function clearanceTone(c?: string): BadgeTone {
  if (c === "TOP_SECRET" || c === "RESTRICTED") return "red";
  if (c === "CONFIDENTIAL") return "amber";
  return "neutral";
}

export function IamConsoleView({ session, ontology }: { session: SessionConfig; ontology?: CompiledOntology | null }) {
  const { t } = useTranslation();
  const locale = getCurrentLocale();
  const { toast } = useToast();
  const [section, setSection] = useState<IamSection>("users");
  const [loading, setLoading] = useState(false);
  const [errMsg, setErrMsg] = useState("");

  const [orgs, setOrgs] = useState<IamOrg[]>([]);
  const [groups, setGroups] = useState<IamGroup[]>([]);
  const [users, setUsers] = useState<IamUser[]>([]);
  const [roles, setRoles] = useState<IamRole[]>([]);
  const [roleAssigns, setRoleAssigns] = useState<IamRoleAssignment[]>([]);
  const [grants, setGrants] = useState<IamGrant[]>([]);
  const [apps, setApps] = useState<IamApp[]>([]);
  const [keys, setKeys] = useState<IamKey[]>([]);
  const [sessions, setSessions] = useState<IamSession[]>([]);
  const [pats, setPats] = useState<IamPAT[]>([]);
  const [providers, setProviders] = useState<IamProvider[]>([]);
  const [scimActiveCount, setScimActiveCount] = useState<number>(0);
  const [templates, setTemplates] = useState<Array<{ providerType: string; displayName: string; config: Record<string, unknown> }>>([]);
  const [audits, setAudits] = useState<IamAudit[]>([]);
  const [fgaModel, setFgaModel] = useState<{ modelId: string; model: unknown } | null>(null);
  const [fgaTuples, setFgaTuples] = useState<FgaTuple[]>([]);
  const [outstanding, setOutstanding] = useState<OutstandingRights | null>(null);
  const [outstandingError, setOutstandingError] = useState("");
  const [directoryRefused, setDirectoryRefused] = useState<Array<{ kind: string; name: string; reason: string }>>([]);
  const [markings, setMarkings] = useState<IamMarking[]>([]);
  const [selectedMarkingId, setSelectedMarkingId] = useState<string>("");
  const [markingAssignments, setMarkingAssignments] = useState<IamMarkingAssignment[]>([]);
  const [declassifyGrants, setDeclassifyGrants] = useState<MarkingDeclassifyGrant[]>([]);
  const [declassifyForm, setDeclassifyForm] = useState<{
    markingId: string;
    subjectType: "user" | "group" | "role";
    subjectId: string;
    expiresAt: string;
  }>({ markingId: "", subjectType: "user", subjectId: "", expiresAt: "" });
  const [createMarkingOpen, setCreateMarkingOpen] = useState(false);
  const [newMarking, setNewMarking] = useState({
    category: "COMPARTMENT",
    name: "",
    displayName: "",
    description: "",
    color: "#2563EB",
  });
  const [assignForm, setAssignForm] = useState({ subjectType: "group", subjectId: "", expiresAt: "" });

  // Filters & Modals
  const [selectedDeptFilter, setSelectedDeptFilter] = useState<string>("");
  const [userSearch, setUserSearch] = useState("");
  const [createUserOpen, setCreateUserOpen] = useState(false);
  const [createGroupOpen, setCreateGroupOpen] = useState(false);
  const [newUser, setNewUser] = useState({ username: "", displayName: "", email: "", password: "Ontology@2026", groupId: "grp-meijia", clearance: "" });
  const [newGroup, setNewGroup] = useState({ name: "", displayName: "", parentId: "grp-meijia", clearance: "INTERNAL" });
  const [newGrant, setNewGrant] = useState({ subjectType: "role", subjectId: "role-workbench-operator", objectType: "resource", objectId: "menu.custom", relation: "grant" });
  const [newProvider, setNewProvider] = useState({
    name: "",
    displayName: "",
    providerType: "OIDC",
    issuer: "https://idp.example.com",
    clientId: "",
    clientSecret: "",
    ldapUrl: "ldap://127.0.0.1:389",
    baseDn: "dc=example,dc=com",
    samlMetadataUrl: "",
    samlSsoUrl: "",
    allowedEmailDomains: "",
  });
  const [samlImportTarget, setSamlImportTarget] = useState<IamProvider | null>(null);
  const [samlImportXml, setSamlImportXml] = useState("");
  const [samlImportUrl, setSamlImportUrl] = useState("");
  const [samlImportBusy, setSamlImportBusy] = useState(false);
  const [discoverEmail, setDiscoverEmail] = useState("");
  const [discoverResults, setDiscoverResults] = useState<ProviderDiscoveryMatch[] | null>(null);
  const [discoverBusy, setDiscoverBusy] = useState(false);
  const [scimJson, setScimJson] = useState(
    JSON.stringify(
      {
        orgId: "default",
        groups: [{ name: "qa_compliance", displayName: "质量合规部", parentName: "meijia", clearance: "CONFIDENTIAL" }],
        users: [{ username: "qa_lin", displayName: "林敏 · 合规专员", email: "lin@meijia.local", groups: ["qa_compliance"] }],
      },
      null,
      2,
    ),
  );

  // OpenFGA Debugger
  const [debugReq, setDebugReq] = useState({ mode: "check", user: "user:alice", relation: "can_publish", object: "ontology:enterprise_agent", objectType: "application" });
  const [debugResult, setDebugResult] = useState<{ allowed?: boolean; raw: string; latencyMs?: number; isErr?: boolean } | null>(null);
  const [newTupleOpen, setNewTupleOpen] = useState(false);
  const [newTuple, setNewTuple] = useState<FgaTuple>({ user: "user:finance_zhang", relation: "viewer", object: "ontology:supply_chain" });
  const [tupleFilter, setTupleFilter] = useState("");

  const [ontologyNames, setOntologyNames] = useState<string[]>([]);
  useEffect(() => {
    listOntologies(session)
      .then((list) => setOntologyNames(list.map((o) => o.apiName)))
      .catch(() => setOntologyNames([]));
  }, [session]);

  // An agent may only be used in the ontologies granted here; what it sees there is what its user may see.
  const setAgentOntologies = async (app: IamApp, allowedOntologies: string[]) => {
    try {
      await iamRequest(session, `/applications/${encodeURIComponent(app.clientId)}`, {
        method: "PUT",
        body: { ...app, allowedOntologies },
      });
      toast(t("iam.toastAgentOntologies", { client: app.clientId }), { tone: "success" });
    } catch (e) {
      toast(t("iam.toastAgentOntologiesFailed"), { tone: "danger", detail: (e as Error).message });
    }
    await loadAll();
  };

  const loadAll = useCallback(async () => {
    setLoading(true);
    setErrMsg("");
    try {
      const [orgRes, grpRes, usrRes, rolRes, grtRes, appRes, keyRes, sesRes, patRes, prvRes, tplRes, audRes] =
        await Promise.all([
          iamRequest<{ organizations: IamOrg[] }>(session, "/organizations"),
          iamRequest<{ groups: IamGroup[] }>(session, "/groups"),
          iamRequest<{ users: IamUser[] }>(session, "/users"),
          iamRequest<{ roles: IamRole[]; assignments: IamRoleAssignment[] }>(session, "/roles"),
          iamRequest<{ grants: IamGrant[] }>(session, "/grants"),
          iamRequest<{ applications: IamApp[] }>(session, "/applications"),
          iamRequest<{ keys: IamKey[] }>(session, "/keys"),
          iamRequest<{ sessions: IamSession[] }>(session, "/sessions"),
          iamRequest<{ pats: IamPAT[] }>(session, "/pats"),
          iamRequest<{ providers: IamProvider[] }>(session, "/providers"),
          iamRequest<{ templates: Array<{ providerType: string; displayName: string; config: Record<string, unknown> }> }>(session, "/providers/templates"),
          iamRequest<{ logs: IamAudit[] }>(session, "/audit-logs?limit=100"),
        ]);
      setOrgs(orgRes.organizations || []);
      setGroups(grpRes.groups || []);
      setUsers(usrRes.users || []);
      setRoles(rolRes.roles || []);
      setRoleAssigns(rolRes.assignments || []);
      setGrants(grtRes.grants || []);
      setApps(appRes.applications || []);
      setKeys(keyRes.keys || []);
      setSessions(sesRes.sessions || []);
      setPats(patRes.pats || []);
      setProviders(prvRes.providers || []);
      setTemplates(tplRes.templates || []);
      setAudits(audRes.logs || []);

      let lacking: OutstandingRights | null = null;
      let lackingError = "";
      const [mdl, tups, mks, scimRes, decGrants] = await Promise.all([
        iamRequest<{ modelId: string; model: unknown }>(session, "/fga/model").catch(() => null),
        iamRequest<{ tuples: FgaTuple[] }>(session, "/fga/tuples").catch(() => ({ tuples: [] })),
        iamRequest<{ markings: IamMarking[] }>(session, "/markings").catch(() => ({ markings: [] })),
        listSCIMTokens(session).catch(() => ({ orgId: "default", endpoint: "", tokens: [] })),
        listDeclassifyGrants(session).catch(() => [] as MarkingDeclassifyGrant[]),
        iamRequest<OutstandingRights>(session, "/fga/tuples/outstanding").then(
          (res) => {
            lacking = res;
          },
          (e) => {
            // Administrators of one organization may not see it. Any other failure must not look like "nothing is missing".
            if (!isForbidden(e)) lackingError = translateApiError(e, t);
          },
        ),
      ]);
      setOutstanding(lacking);
      setOutstandingError(lackingError);
      if (mdl) setFgaModel(mdl);
      setFgaTuples(tups.tuples || []);
      const mkList = mks.markings || [];
      setMarkings(mkList);
      setDeclassifyGrants(decGrants || []);
      setSelectedMarkingId((prev) => (prev && mkList.some((m) => m.id === prev) ? prev : mkList[0]?.id || ""));
      setDeclassifyForm((prev) => ({
        ...prev,
        markingId: prev.markingId && mkList.some((m) => m.id === prev.markingId) ? prev.markingId : mkList[0]?.id || "",
      }));
      setScimActiveCount((scimRes.tokens ?? []).filter((tk) => tk.status === "ACTIVE").length);
    } catch (e) {
      setErrMsg(translateApiError(e, t));
    } finally {
      setLoading(false);
    }
  }, [session, t]);

  useEffect(() => {
    void loadAll();
  }, [loadAll]);

  const loadMarkingAssignments = useCallback(
    async (markingId: string) => {
      if (!markingId) {
        setMarkingAssignments([]);
        return;
      }
      try {
        const res = await iamRequest<{ assignments: IamMarkingAssignment[] }>(
          session,
          `/markings/${encodeURIComponent(markingId)}/assignments`,
        );
        setMarkingAssignments(res.assignments || []);
      } catch {
        setMarkingAssignments([]);
      }
    },
    [session],
  );

  useEffect(() => {
    if (section === "markings" && selectedMarkingId) {
      void loadMarkingAssignments(selectedMarkingId);
    }
  }, [section, selectedMarkingId, loadMarkingAssignments]);

  const filteredUsers = users.filter((u) => {
    if (selectedDeptFilter && !(u.groups || []).includes(selectedDeptFilter)) return false;
    if (!userSearch.trim()) return true;
    return `${u.username} ${u.displayName} ${u.email} ${(u.groups || []).join(" ")} ${(u.roles || []).join(" ")}`
      .toLowerCase()
      .includes(userSearch.toLowerCase());
  });

  const filteredTuples = fgaTuples.filter((tup) =>
    !tupleFilter.trim() ? true : `${tup.user} ${tup.relation} ${tup.object}`.toLowerCase().includes(tupleFilter.toLowerCase()),
  );

  const userStatusLabel = (st: string) => {
    if (st === "ACTIVE") return t("iam.statusNormal");
    if (st === "DISABLED") return t("iam.statusDisabled");
    if (st === "LOCKED") return t("iam.statusLocked");
    return st;
  };

  const navBtn = (id: IamSection, label: string, count?: number | string, liveBadge?: boolean) => {
    const active = section === id;
    return (
      <button
        key={id}
        type="button"
        data-testid={`iam-nav-${id}`}
        onClick={() => setSection(id)}
        className="flex items-center justify-between gap-2 w-full rounded-[7px] px-2.5 py-1.5 text-[12.5px] text-left cursor-pointer transition-colors"
        style={
          active
            ? { background: "var(--accent-soft)", color: "var(--accent-text)", fontWeight: 600 }
            : { background: "transparent", color: "var(--text-secondary)", fontWeight: 500 }
        }
      >
        <span className="truncate">{label}</span>
        {id === "openfga" && countOutstanding(outstanding) > 0 ? (
          <Badge tone="red" className="px-1.5 py-0 text-[9.5px]" title={t("iam.outstandingTitle", { count: countOutstanding(outstanding) })}>
            {countOutstanding(outstanding)}
          </Badge>
        ) : liveBadge ? (
          <Badge tone="green" className="px-1.5 py-0 text-[9.5px]">{t("iam.navLiveBadge")}</Badge>
        ) : count !== undefined ? (
          <span className="font-mono-num text-[11px] opacity-80">{count}</span>
        ) : null}
      </button>
    );
  };

  return (
    <div className="flex flex-1 min-h-0 overflow-hidden">
      {/* LEFT SECONDARY NAVIGATION */}
      <aside
        className="w-[208px] shrink-0 overflow-y-auto px-2.5 py-4 flex flex-col gap-4"
        style={{ background: "var(--bg-surface)", borderRight: "1px solid var(--border-subtle)" }}
      >
        <div>
          <div className="px-2.5 pb-1.5 text-[11px] font-semibold" style={{ color: "var(--text-faint)" }}>
            {t("iam.groupDirectory")}
          </div>
          {navBtn("users", t("iam.navUsers"), users.length)}
          {navBtn("orgs-groups", t("iam.navOrgsGroups"), groups.length)}
        </div>

        <div>
          <div className="px-2.5 pb-1.5 text-[11px] font-semibold" style={{ color: "var(--text-faint)" }}>
            {t("iam.groupAuthz")}
          </div>
          {navBtn("roles-grants", t("iam.navRolesGrants"), `${roles.length}/${grants.length}`)}
          {navBtn("markings", t("iam.navMarkings"), markings.length)}
          {navBtn("recertification", t("recertification.navTitle"))}
          {navBtn("restricted-views", locale === "en-US" ? "Restricted Views (ABAC)" : "受限视图 (ABAC)")}
          {navBtn("openfga", t("iam.navOpenFga"), undefined, true)}
        </div>

        <div>
          <div className="px-2.5 pb-1.5 text-[11px] font-semibold" style={{ color: "var(--text-faint)" }}>
            {t("iam.groupFederation")}
          </div>
          {navBtn("apps", t("iam.navApps"), apps.length)}
          {navBtn("providers", t("iam.navProviders"), providers.length)}
          {navBtn("scim", t("iam.navScim2"), scimActiveCount)}
        </div>

        <div>
          <div className="px-2.5 pb-1.5 text-[11px] font-semibold" style={{ color: "var(--text-faint)" }}>
            {t("iam.groupSecurity")}
          </div>
          {navBtn("keys-sessions", t("iam.navKeysSessions"), `${sessions.length}`)}
          {navBtn("secrets-vault", locale === "en-US" ? "Secrets Vault (GCM)" : "加密凭据库 (Vault)")}
          {navBtn("egress-policy", locale === "en-US" ? "Egress Allowlist" : "出站域名白名单")}
          {navBtn("audit", t("iam.navAudit"), audits.length)}
        </div>

        <div className="mt-auto pt-3 flex flex-col gap-1.5" style={{ borderTop: "1px solid var(--border-subtle)" }}>
          <Button
            size="xs"
            variant="primary"
            className="w-full"
            onClick={async () => {
              try {
                const res = await iamRequest<{ tuplesWritten: number }>(session, "/fga/sync", { method: "POST" });
                toast(t("iam.toastSyncFgaDone"), {
                  tone: "success",
                  detail: t("iam.toastSyncFgaDetail", { count: res.tuplesWritten }),
                });
                void loadAll();
              } catch (e) {
                toast(t("iam.toastSyncFailed"), { tone: "danger", detail: translateApiError(e, t) });
              }
            }}
          >
            {t("iam.btnSyncFga")}
          </Button>
          <a
            href={`${IAM_PUBLIC_URL}/account?lang=${encodeURIComponent(locale)}`}
            target="_blank"
            rel="noreferrer"
            className="flex items-center justify-center gap-1 rounded-[6px] border py-1 text-[11.5px] no-underline"
            style={{ borderColor: "var(--border-subtle)", color: "var(--text-secondary)" }}
          >
            <span>{t("iam.hostedAccountLink")}</span>
            <ExternalLink size={11} />
          </a>
        </div>
      </aside>

      {/* RIGHT IAM DETAIL WORKSPACE */}
      <div className="flex-1 min-w-0 overflow-y-auto px-6 py-5">
        <div className="flex flex-col gap-4 pb-6">
          {errMsg && <Callout tone="danger" title={t("iam.requestFailed")}>{errMsg}</Callout>}

          {loading && users.length === 0 ? (
            <div className="py-16 text-center"><Spinner label={t("iam.loadingData")} /></div>
          ) : (
            <>
              {/* 1. USERS & SIDE-BY-SIDE ORG TREE */}
              {section === "users" && (
                <>
                  <div className="flex items-end justify-between gap-4 flex-wrap">
                    <div>
                      <h1 className="text-[17px] font-bold m-0">{t("iam.usersTitle")}</h1>
                      <p className="text-[12.5px] mt-1 mb-0" style={{ color: "var(--text-muted)" }}>
                        {t("iam.usersSubtitle")}
                      </p>
                    </div>
                    <div className="flex items-center gap-2">
                      <Button icon={<RefreshCw size={13} className={loading ? "animate-spin" : ""} />} onClick={() => void loadAll()}>
                        {t("common.refresh")}
                      </Button>
                      <Button icon={<ShieldCheck size={13} />} onClick={() => setSection("openfga")}>
                        {t("iam.btnOpenFga")}
                      </Button>
                      <Button variant="primary" icon={<UserPlus size={13} />} onClick={() => setCreateUserOpen(true)}>
                        {t("iam.btnCreateUser")}
                      </Button>
                    </div>
                  </div>

                  <div className="grid grid-cols-1 xl:grid-cols-[236px_1fr] gap-4 items-start">
                    {/* Department Tree Filter */}
                    <Card>
                      <CardHeader title={<><Building2 size={14} style={{ color: "var(--accent)" }} /> {t("iam.orgTreeTitle", { count: groups.length })}</>} />
                      <div className="p-2 flex flex-col gap-0.5 max-h-[540px] overflow-y-auto">
                        <button
                          type="button"
                          onClick={() => setSelectedDeptFilter("")}
                          className="flex items-center justify-between rounded-[6px] px-2.5 py-1.5 text-[12px] cursor-pointer text-left"
                          style={
                            selectedDeptFilter === ""
                              ? { background: "var(--accent-soft)", color: "var(--accent-text)", fontWeight: 600 }
                              : { color: "var(--text-secondary)" }
                          }
                        >
                          <span>▾ {t("iam.allOrgMembers")}</span>
                          <span className="font-mono-num text-[11px]">{users.length}</span>
                        </button>
                        {groups.map((g) => {
                          const depth = Math.max(0, g.path.split("/").filter(Boolean).length - 1);
                          const active = selectedDeptFilter === g.name;
                          return (
                            <button
                              key={g.id}
                              type="button"
                              onClick={() => setSelectedDeptFilter(active ? "" : g.name)}
                              className="flex items-center justify-between gap-1 rounded-[6px] py-1.5 pr-2.5 text-[12px] cursor-pointer text-left"
                              style={{
                                paddingLeft: 10 + depth * 12,
                                background: active ? "var(--accent-soft)" : "transparent",
                                color: active ? "var(--accent-text)" : "var(--text-secondary)",
                                fontWeight: active ? 600 : 500,
                              }}
                            >
                              <span className="truncate">{depth > 0 ? "├─ " : ""}{g.displayName || g.name}</span>
                              <span className="font-mono-num text-[10.5px] opacity-75 shrink-0">{g.memberCount ?? 0}</span>
                            </button>
                          );
                        })}
                      </div>
                    </Card>

                    {/* Users Table */}
                    <Card className="overflow-hidden">
                      <CardHeader
                        title={
                          <div className="relative">
                            <Search size={13} className="absolute left-2.5 top-2.5" style={{ color: "var(--text-muted)" }} />
                            <Input
                              value={userSearch}
                              onChange={(e) => setUserSearch(e.target.value)}
                              placeholder={t("iam.searchUsersPlaceholder")}
                              className="w-[240px] pl-8"
                            />
                          </div>
                        }
                        action={
                          <div className="flex items-center gap-1.5">
                            <Badge tone="green">{t("iam.badgeEnabledUsers", { count: users.filter((u) => u.status === "ACTIVE").length })}</Badge>
                            <Badge tone="blue">{t("iam.badgeMfaUsers", { count: users.filter((u) => u.mfaEnabled).length })}</Badge>
                          </div>
                        }
                      />
                      <div className="overflow-x-auto">
                        <table className="console-table">
                          <thead>
                            <tr>
                              <th>{t("iam.colUser")}</th>
                              <th>{t("iam.colGroups")}</th>
                              <th>{t("iam.colRoles")}</th>
                              <th>{t("iam.colClearance")}</th>
                              <th>{t("iam.colMfa")}</th>
                              <th>{t("iam.colStatus")}</th>
                              <th>{t("common.actions")}</th>
                            </tr>
                          </thead>
                          <tbody>
                            {filteredUsers.map((u) => (
                              <tr key={u.id}>
                                <td>
                                  <div className="font-semibold">{u.displayName || u.username}</div>
                                  <div className="font-mono-num text-[11px]" style={{ color: "var(--text-muted)" }}>
                                    {u.username}{u.email ? ` · ${u.email}` : ""}
                                  </div>
                                </td>
                                <td>
                                  <div className="flex flex-wrap gap-1">
                                    {(u.groups || []).slice(0, 3).map((g) => (
                                      <Badge key={g} mono>{g}</Badge>
                                    ))}
                                  </div>
                                </td>
                                <td>
                                  <div className="flex flex-wrap gap-1">
                                    {(u.roles || []).map((r) => (
                                      <Badge key={r} tone="blue" mono>{r}</Badge>
                                    ))}
                                  </div>
                                </td>
                                <td>
                                  <Badge tone={clearanceTone(u.effectiveClearance)} title={u.effectiveClearance || "INTERNAL"}>
                                    {resolveSensitivityLabel(u.effectiveClearance || "INTERNAL", locale)}
                                  </Badge>
                                </td>
                                <td>
                                  <Badge tone={u.mfaEnabled ? "green" : "neutral"}>
                                    {u.mfaEnabled ? t("iam.mfaBound") : t("iam.mfaOff")}
                                  </Badge>
                                </td>
                                <td>
                                  <Badge tone={u.status === "ACTIVE" ? "green" : "red"} title={u.status}>
                                    {userStatusLabel(u.status)}
                                  </Badge>
                                </td>
                                <td>
                                  <div className="flex items-center gap-1 whitespace-nowrap">
                                    <Button
                                      size="xs"
                                      variant={u.status === "ACTIVE" ? "danger" : "success"}
                                      onClick={async () => {
                                        const next = u.status === "ACTIVE" ? "DISABLED" : "ACTIVE";
                                        try {
                                          await iamRequest(session, `/users/${encodeURIComponent(u.id)}`, {
                                            method: "PUT",
                                            body: { status: next, clearance: u.clearance || "" },
                                          });
                                          toast(t("iam.toastUserStatusUpdated", { username: u.username, status: userStatusLabel(next) }), { tone: "success" });
                                          void loadAll();
                                        } catch (e) {
                                          toast(t("iam.toastOpFailed"), { tone: "danger", detail: translateApiError(e, t) });
                                        }
                                      }}
                                    >
                                      {u.status === "ACTIVE" ? t("iam.btnDisable") : t("iam.btnEnable")}
                                    </Button>
                                    {u.status === "LOCKED" && (
                                      <Button
                                        size="xs"
                                        variant="warning"
                                        onClick={async () => {
                                          await iamRequest(session, `/users/${encodeURIComponent(u.id)}/unlock`, { method: "POST" });
                                          void loadAll();
                                        }}
                                      >
                                        {t("iam.btnUnlock")}
                                      </Button>
                                    )}
                                  </div>
                                </td>
                              </tr>
                            ))}
                          </tbody>
                        </table>
                      </div>
                    </Card>
                  </div>
                </>
              )}

              {/* 2. OPENFGA LIVE DEBUGGER */}
              {section === "openfga" && (
                <>
                  <div className="flex items-end justify-between gap-4 flex-wrap">
                    <div>
                      <h1 className="text-[17px] font-bold m-0">{t("iam.fgaTitle")}</h1>
                      <p className="text-[12.5px] mt-1 mb-0" style={{ color: "var(--text-muted)" }}>
                        {t("iam.fgaSubtitle")}
                      </p>
                    </div>
                    <Button variant="primary" icon={<Plus size={13} />} onClick={() => setNewTupleOpen(true)}>
                      {t("iam.btnAddTuple")}
                    </Button>
                  </div>

                  <Card className="px-4 py-3 flex items-center justify-between gap-3 flex-wrap">
                    <div className="flex items-center gap-2.5 flex-wrap">
                      <span className="pulse-dot" />
                      <span className="font-semibold">{t("iam.fgaConnected")}</span>
                      {fgaModel && <Badge tone="blue" mono>Model: {fgaModel.modelId}</Badge>}
                    </div>
                    <Badge tone="green" mono>{t("iam.fgaActiveTuples", { count: fgaTuples.length })}</Badge>
                  </Card>

                  <OutstandingRightsCard rights={outstanding} loadError={outstandingError} />

                  <div className="grid grid-cols-1 lg:grid-cols-[0.84fr_1.16fr] gap-4 items-start">
                    {/* Live Check Tester */}
                    <Card>
                      <CardHeader title={t("iam.fgaCardCheck")} />
                      <CardBody className="flex flex-col gap-3">
                        <div>
                          <FieldLabel>{t("iam.fgaDebugMode")}</FieldLabel>
                          <Select value={debugReq.mode} onChange={(e) => setDebugReq({ ...debugReq, mode: e.target.value })} className="w-full">
                            <option value="check">{t("iam.fgaModeCheck")}</option>
                            <option value="list_objects">{t("iam.fgaModeListObjects")}</option>
                            <option value="expand">{t("iam.fgaModeExpand")}</option>
                          </Select>
                        </div>
                        <div>
                          <FieldLabel>{t("iam.fgaSubject")}</FieldLabel>
                          <Input value={debugReq.user} onChange={(e) => setDebugReq({ ...debugReq, user: e.target.value })} className="w-full font-mono-num" />
                        </div>
                        <div>
                          <FieldLabel>{t("iam.fgaRelation")}</FieldLabel>
                          <Input value={debugReq.relation} onChange={(e) => setDebugReq({ ...debugReq, relation: e.target.value })} className="w-full font-mono-num" />
                        </div>
                        {debugReq.mode === "list_objects" ? (
                          <div>
                            <FieldLabel>{t("iam.fgaObjectType")}</FieldLabel>
                            <Input value={debugReq.objectType} onChange={(e) => setDebugReq({ ...debugReq, objectType: e.target.value })} className="w-full font-mono-num" />
                          </div>
                        ) : (
                          <div>
                            <FieldLabel>{t("iam.fgaObject")}</FieldLabel>
                            <Input value={debugReq.object} onChange={(e) => setDebugReq({ ...debugReq, object: e.target.value })} className="w-full font-mono-num" />
                          </div>
                        )}
                        <Button
                          variant="primary"
                          icon={<Play size={13} />}
                          onClick={async () => {
                            const t0 = performance.now();
                            try {
                              const res = await iamRequest<Record<string, unknown>>(session, "/fga/debug", {
                                method: "POST",
                                body: debugReq,
                              });
                              setDebugResult({
                                allowed: typeof res.allowed === "boolean" ? res.allowed : undefined,
                                raw: JSON.stringify(res, null, 2),
                                latencyMs: Number((performance.now() - t0).toFixed(1)),
                              });
                            } catch (e) {
                              setDebugResult({
                                raw: translateApiError(e, t),
                                latencyMs: Number((performance.now() - t0).toFixed(1)),
                                isErr: true,
                              });
                            }
                          }}
                        >
                          {t("iam.fgaBtnCheck")}
                        </Button>

                        {debugResult && (
                          <div
                            className="rounded-lg border p-3 font-mono-num text-[11.5px]"
                            style={
                              debugResult.isErr || debugResult.allowed === false
                                ? { background: "var(--danger-soft)", borderColor: "var(--danger-border)" }
                                : { background: "var(--success-soft)", borderColor: "var(--success-border)" }
                            }
                          >
                            <div className="flex items-center justify-between mb-1.5">
                              <strong
                                className="text-[13px]"
                                style={{ color: debugResult.isErr || debugResult.allowed === false ? "var(--danger-text)" : "var(--success-text)" }}
                              >
                                {debugResult.isErr
                                  ? t("iam.fgaErrResult")
                                  : debugResult.allowed === true
                                    ? t("iam.fgaAllowed")
                                    : debugResult.allowed === false
                                      ? t("iam.fgaDenied")
                                      : t("iam.fgaDone")}
                              </strong>
                              {debugResult.latencyMs !== undefined && (
                                <span style={{ color: "var(--text-muted)" }}>{debugResult.latencyMs} ms</span>
                              )}
                            </div>
                            <pre className="m-0 overflow-x-auto max-h-[180px]" style={{ color: "var(--text-secondary)" }}>
                              {debugResult.raw}
                            </pre>
                          </div>
                        )}
                      </CardBody>
                    </Card>

                    {/* Active Tuples Table */}
                    <Card className="overflow-hidden">
                      <CardHeader
                        title={t("iam.fgaTuplesHeader", { count: filteredTuples.length })}
                        action={
                          <Input
                            value={tupleFilter}
                            onChange={(e) => setTupleFilter(e.target.value)}
                            placeholder={t("iam.fgaTuplesFilterPlaceholder")}
                            className="w-[180px] h-7"
                          />
                        }
                      />
                      <div className="overflow-x-auto max-h-[520px]">
                        <table className="console-table compact">
                          <thead>
                            <tr>
                              <th>User</th>
                              <th>Relation</th>
                              <th>Object</th>
                              <th>{t("common.actions")}</th>
                            </tr>
                          </thead>
                          <tbody className="font-mono-num text-[11.5px]">
                            {filteredTuples.slice(0, 60).map((tup, idx) => (
                              <tr key={`${tup.user}|${tup.relation}|${tup.object}|${idx}`}>
                                <td className="break-all">{tup.user}</td>
                                <td><Badge tone="blue" mono>{tup.relation}</Badge></td>
                                <td className="break-all">{tup.object}</td>
                                <td>
                                  <Button
                                    size="xs"
                                    variant="danger"
                                    icon={<Trash2 size={11} />}
                                    onClick={async () => {
                                      await iamRequest(session, "/fga/tuples", { method: "DELETE", body: { tuples: [tup] } });
                                      toast(t("iam.toastTupleDeleted"), { tone: "warning" });
                                      void loadAll();
                                    }}
                                  />
                                </td>
                              </tr>
                            ))}
                          </tbody>
                        </table>
                      </div>
                    </Card>
                  </div>
                </>
              )}

              {/* 2A-2. PERIODIC ACCESS RECERTIFICATION & EXPIRING GRANTS */}
              {section === "recertification" && (
                <AccessRecertificationPanel session={session} onChanged={() => void loadAll()} />
              )}

              {/* 2B. CBAC SECURITY MARKINGS */}
              {section === "markings" && (
                <>
                  <div className="flex items-end justify-between gap-4 flex-wrap">
                    <div>
                      <h1 className="text-[17px] font-bold m-0 flex items-center gap-2">
                        <ShieldAlert size={17} style={{ color: "var(--accent)" }} />
                        {t("iam.markingsTitle")}
                      </h1>
                      <p className="text-[12.5px] mt-1 mb-0" style={{ color: "var(--text-muted)" }}>
                        {t("iam.markingsSubtitle")}
                      </p>
                    </div>
                    <div className="flex items-center gap-2">
                      <Button icon={<RefreshCw size={13} className={loading ? "animate-spin" : ""} />} onClick={() => void loadAll()}>
                        {t("common.refresh")}
                      </Button>
                      <Button variant="primary" icon={<Plus size={13} />} onClick={() => setCreateMarkingOpen(true)}>
                        {t("iam.btnCreateMarking")}
                      </Button>
                    </div>
                  </div>

                  <div data-testid="iam-dual-mode-cbac-banner">
                    <Callout tone="info">
                      <div className="flex flex-col gap-0.5">
                        <div className="font-semibold text-[12.5px]">{t("dualMarkingsDeclassify.dualModeBadge")}</div>
                        <div className="text-[12px]">{t("dualMarkingsDeclassify.dualModeHint")}</div>
                      </div>
                    </Callout>
                  </div>

                  <div className="grid grid-cols-1 xl:grid-cols-12 gap-4 items-start">
                    <Card className="xl:col-span-7 overflow-hidden">
                      <CardHeader
                        title={
                          <>
                            <Tag size={14} style={{ color: "var(--accent)" }} />
                            {t("iam.markingsListTitle", { count: markings.length })}
                          </>
                        }
                        subtitle={t("iam.markingsListSub")}
                      />
                      <div className="overflow-x-auto">
                        <table className="console-table">
                          <thead>
                            <tr>
                              <th>{t("iam.colMarkingId")}</th>
                              <th>{t("iam.colMarkingCategory")}</th>
                              <th>{t("iam.colMarkingName")}</th>
                              <th style={{ width: 92 }}>{t("iam.colMarkingBindings")}</th>
                              <th style={{ width: 64 }} />
                            </tr>
                          </thead>
                          <tbody>
                            {markings.length === 0 ? (
                              <tr>
                                <td colSpan={5} className="text-center py-8" style={{ color: "var(--text-muted)" }}>
                                  {t("iam.noMarkings")}
                                </td>
                              </tr>
                            ) : (
                              markings.map((mk) => {
                                const selected = mk.id === selectedMarkingId;
                                return (
                                  <tr
                                    key={mk.id}
                                    onClick={() => setSelectedMarkingId(mk.id)}
                                    className="cursor-pointer transition-colors"
                                    style={selected ? { background: "var(--accent-soft)" } : undefined}
                                  >
                                    <td>
                                      <span className="inline-flex items-center gap-1.5 font-mono-num text-[12px] font-semibold">
                                        <span className="h-2.5 w-2.5 rounded-full shrink-0" style={{ background: mk.color || "#2563EB" }} />
                                        {mk.id}
                                      </span>
                                    </td>
                                    <td>
                                      <div className="flex items-center gap-1.5 flex-wrap">
                                        <Badge tone={mk.category === "CLASSIFICATION" ? "red" : mk.category === "EXPORT_CONTROL" ? "amber" : "blue"}>
                                          {t(`iam.markingCat_${mk.category}`, { defaultValue: mk.category })}
                                        </Badge>
                                        <Badge tone={mk.category === "ORGANIZATION" ? "green" : "neutral"} mono>
                                          {mk.category === "ORGANIZATION" ? "OR" : "AND"}
                                        </Badge>
                                      </div>
                                    </td>
                                    <td>
                                      <div className="font-medium text-[12.5px]">{mk.displayName}</div>
                                      {mk.description && (
                                        <div className="text-[11.5px] truncate max-w-[260px]" style={{ color: "var(--text-muted)" }}>
                                          {mk.description}
                                        </div>
                                      )}
                                    </td>
                                    <td className="font-mono-num text-[12px]">{mk.assignmentCount ?? 0}</td>
                                    <td>
                                      <Button
                                        size="xs"
                                        variant="ghost"
                                        icon={<Trash2 size={12} />}
                                        onClick={async (ev) => {
                                          ev.stopPropagation();
                                          try {
                                            await iamRequest(session, `/markings/${encodeURIComponent(mk.id)}`, { method: "DELETE" });
                                            toast(t("iam.toastMarkingDeleted", { id: mk.id }), { tone: "warning" });
                                            void loadAll();
                                          } catch (e) {
                                            toast(t("iam.toastOpFailed"), { tone: "danger", detail: translateApiError(e, t) });
                                          }
                                        }}
                                      />
                                    </td>
                                  </tr>
                                );
                              })
                            )}
                          </tbody>
                        </table>
                      </div>
                    </Card>

                    <Card className="xl:col-span-5 overflow-hidden">
                      <CardHeader
                        title={
                          selectedMarkingId
                            ? `${selectedMarkingId} · ${t("iam.markingsAssignmentsTitle", { count: markingAssignments.length })}`
                            : t("iam.markingsAssignmentsTitle", { count: 0 })
                        }
                      />
                      <CardBody className="flex flex-col gap-3">
                        {!selectedMarkingId ? (
                          <div className="py-8 text-center text-[12.5px]" style={{ color: "var(--text-muted)" }}>
                            {t("iam.markingsSelectHint")}
                          </div>
                        ) : (
                          <>
                            <div className="grid grid-cols-12 gap-2 items-end">
                              <div className="col-span-3">
                                <FieldLabel>{t("iam.markingGrantSubjectType")}</FieldLabel>
                                <Select
                                  value={assignForm.subjectType}
                                  onChange={(e) => setAssignForm({ ...assignForm, subjectType: e.target.value, subjectId: "" })}
                                  className="w-full"
                                >
                                  <option value="group">{t("iam.markingSubjectGroup")}</option>
                                  <option value="user">{t("iam.markingSubjectUser")}</option>
                                </Select>
                              </div>
                              <div className="col-span-4">
                                <FieldLabel>{t("iam.markingGrantSubject")}</FieldLabel>
                                <Select
                                  value={assignForm.subjectId}
                                  onChange={(e) => setAssignForm({ ...assignForm, subjectId: e.target.value })}
                                  className="w-full"
                                >
                                  <option value="">—</option>
                                  {assignForm.subjectType === "group"
                                    ? groups.map((g) => (
                                        <option key={g.id} value={g.id}>
                                          {g.displayName} ({g.name})
                                        </option>
                                      ))
                                    : users.map((u) => (
                                        <option key={u.id} value={u.id}>
                                          {u.displayName} ({u.username})
                                        </option>
                                      ))}
                                </Select>
                              </div>
                              <div className="col-span-3">
                                <FieldLabel>{t("recertification.expiresAtLabel")}</FieldLabel>
                                <Input
                                  type="datetime-local"
                                  value={assignForm.expiresAt}
                                  onChange={(e) => setAssignForm({ ...assignForm, expiresAt: e.target.value })}
                                  className="w-full"
                                  data-testid="iam-marking-expires-input"
                                />
                              </div>
                              <div className="col-span-2">
                                <Button
                                  variant="primary"
                                  className="w-full"
                                  disabled={!assignForm.subjectId}
                                  onClick={async () => {
                                    try {
                                      await iamRequest(session, `/markings/${encodeURIComponent(selectedMarkingId)}/assignments`, {
                                        method: "POST",
                                        body: {
                                          subjectType: assignForm.subjectType,
                                          subjectId: assignForm.subjectId,
                                          expiresAt: assignForm.expiresAt ? new Date(assignForm.expiresAt).toISOString() : undefined,
                                        },
                                      });
                                      toast(t("iam.toastMarkingAssigned", { id: selectedMarkingId }), { tone: "success" });
                                      setAssignForm({ ...assignForm, subjectId: "", expiresAt: "" });
                                      await Promise.all([loadAll(), loadMarkingAssignments(selectedMarkingId)]);
                                    } catch (e) {
                                      toast(t("iam.toastOpFailed"), { tone: "danger", detail: translateApiError(e, t) });
                                    }
                                  }}
                                >
                                  {t("iam.btnAssignMarking")}
                                </Button>
                              </div>
                            </div>

                            <div className="divide-y" style={{ borderColor: "var(--border-subtle)" }}>
                              {markingAssignments.length === 0 ? (
                                <div className="py-6 text-center text-[12px]" style={{ color: "var(--text-muted)" }}>
                                  {t("iam.noMarkingAssignments")}
                                </div>
                              ) : (
                                markingAssignments.map((a) => (
                                  <div key={`${a.subjectType}:${a.subjectId}`} className="py-2 flex items-center justify-between gap-2">
                                    <div className="min-w-0">
                                      <div className="flex items-center gap-1.5">
                                        <Badge tone={a.subjectType === "group" ? "blue" : "green"} className="px-1.5 py-0 text-[10px]">
                                          {a.subjectType === "group" ? t("iam.markingSubjectGroup") : t("iam.markingSubjectUser")}
                                        </Badge>
                                        <span className="font-mono-num text-[12.5px] font-medium truncate">
                                          {a.subjectName || a.subjectId}
                                        </span>
                                      </div>
                                      <div className="text-[11px] font-mono-num mt-0.5" style={{ color: "var(--text-faint)" }}>
                                        {a.subjectId}
                                      </div>
                                    </div>
                                    <Button
                                      size="xs"
                                      variant="ghost"
                                      onClick={async () => {
                                        try {
                                          const qs = new URLSearchParams({ subjectType: a.subjectType, subjectId: a.subjectId });
                                          await iamRequest(
                                            session,
                                            `/markings/${encodeURIComponent(selectedMarkingId)}/assignments?${qs.toString()}`,
                                            { method: "DELETE" },
                                          );
                                          toast(t("iam.toastMarkingRevoked"), { tone: "warning" });
                                          await Promise.all([loadAll(), loadMarkingAssignments(selectedMarkingId)]);
                                        } catch (e) {
                                          toast(t("iam.toastOpFailed"), { tone: "danger", detail: translateApiError(e, t) });
                                        }
                                      }}
                                    >
                                      {t("iam.btnRevokeMarking")}
                                    </Button>
                                  </div>
                                ))
                              )}
                            </div>
                          </>
                        )}
                      </CardBody>
                    </Card>
                  </div>

                  <Card className="overflow-hidden" data-testid="iam-declassify-grants-panel">
                    <CardHeader
                      title={
                        <>
                          <ShieldCheck size={14} style={{ color: "var(--accent)" }} />
                          {t("dualMarkingsDeclassify.panelTitle")} ({declassifyGrants.length})
                        </>
                      }
                      subtitle={t("dualMarkingsDeclassify.panelSubtitle")}
                    />
                    <CardBody className="flex flex-col gap-3">
                      <div className="grid grid-cols-1 md:grid-cols-12 gap-2 items-end">
                        <div className="md:col-span-3">
                          <FieldLabel>{t("dualMarkingsDeclassify.colMarking")}</FieldLabel>
                          <Select
                            value={declassifyForm.markingId}
                            onChange={(e) => setDeclassifyForm({ ...declassifyForm, markingId: e.target.value })}
                            className="w-full"
                            data-testid="declassify-marking-select"
                          >
                            <option value="">—</option>
                            {markings.map((mk) => (
                              <option key={mk.id} value={mk.id}>
                                {mk.id}
                              </option>
                            ))}
                          </Select>
                        </div>
                        <div className="md:col-span-2">
                          <FieldLabel>{t("iam.markingGrantSubjectType")}</FieldLabel>
                          <Select
                            value={declassifyForm.subjectType}
                            onChange={(e) =>
                              setDeclassifyForm({
                                ...declassifyForm,
                                subjectType: e.target.value as "user" | "group" | "role",
                                subjectId: "",
                              })
                            }
                            className="w-full"
                            data-testid="declassify-subject-type-select"
                          >
                            <option value="user">{t("iam.markingSubjectUser")}</option>
                            <option value="group">{t("iam.markingSubjectGroup")}</option>
                            <option value="role">{t("dualMarkingsDeclassify.subjectRole")}</option>
                          </Select>
                        </div>
                        <div className="md:col-span-3">
                          <FieldLabel>{t("iam.markingGrantSubject")}</FieldLabel>
                          <Select
                            value={declassifyForm.subjectId}
                            onChange={(e) => setDeclassifyForm({ ...declassifyForm, subjectId: e.target.value })}
                            className="w-full"
                            data-testid="declassify-subject-id-select"
                          >
                            <option value="">—</option>
                            {declassifyForm.subjectType === "user"
                              ? users.map((u) => (
                                  <option key={u.id} value={u.id}>
                                    {u.displayName} ({u.username})
                                  </option>
                                ))
                              : declassifyForm.subjectType === "group"
                                ? groups.map((g) => (
                                    <option key={g.id} value={g.id}>
                                      {g.displayName} ({g.name})
                                    </option>
                                  ))
                                : roles.map((rl) => (
                                    <option key={rl.id} value={rl.id}>
                                      {rl.displayName} ({rl.name})
                                    </option>
                                  ))}
                          </Select>
                        </div>
                        <div className="md:col-span-2">
                          <FieldLabel>{t("recertification.expiresAtLabel")}</FieldLabel>
                          <Input
                            type="datetime-local"
                            value={declassifyForm.expiresAt}
                            onChange={(e) => setDeclassifyForm({ ...declassifyForm, expiresAt: e.target.value })}
                            className="w-full"
                          />
                        </div>
                        <div className="md:col-span-2">
                          <Button
                            variant="primary"
                            className="w-full"
                            disabled={!declassifyForm.markingId || !declassifyForm.subjectId}
                            data-testid="declassify-grant-submit-btn"
                            onClick={async () => {
                              try {
                                await createDeclassifyGrant(session, {
                                  markingId: declassifyForm.markingId,
                                  subjectType: declassifyForm.subjectType,
                                  subjectId: declassifyForm.subjectId,
                                  expiresAt: declassifyForm.expiresAt
                                    ? new Date(declassifyForm.expiresAt).toISOString()
                                    : undefined,
                                });
                                toast(
                                  t("dualMarkingsDeclassify.toastGranted", { marking: declassifyForm.markingId }),
                                  { tone: "success" },
                                );
                                setDeclassifyForm({ ...declassifyForm, subjectId: "", expiresAt: "" });
                                await loadAll();
                              } catch (e) {
                                toast(t("iam.toastOpFailed"), { tone: "danger", detail: translateApiError(e, t) });
                              }
                            }}
                          >
                            {t("dualMarkingsDeclassify.grantBtn")}
                          </Button>
                        </div>
                      </div>

                      {declassifyGrants.length === 0 ? (
                        <div className="py-4 text-center text-[12px]" style={{ color: "var(--text-muted)" }}>
                          {t("dualMarkingsDeclassify.emptyGrants")}
                        </div>
                      ) : (
                        <div className="overflow-x-auto">
                          <table className="console-table" data-testid="declassify-grants-table">
                            <thead>
                              <tr>
                                <th>{t("dualMarkingsDeclassify.colMarking")}</th>
                                <th>{t("dualMarkingsDeclassify.colSubject")}</th>
                                <th>{t("dualMarkingsDeclassify.colExpires")}</th>
                                <th>{t("dualMarkingsDeclassify.colGrantedBy")}</th>
                                <th style={{ width: 92 }} />
                              </tr>
                            </thead>
                            <tbody>
                              {declassifyGrants.map((g) => (
                                <tr key={g.id}>
                                  <td className="font-mono-num text-[12px] font-semibold">{g.markingId}</td>
                                  <td>
                                    <div className="flex items-center gap-1.5">
                                      <Badge
                                        tone={g.subjectType === "user" ? "green" : g.subjectType === "group" ? "blue" : "amber"}
                                        mono
                                      >
                                        {g.subjectType}
                                      </Badge>
                                      <span className="font-mono-num text-[12px]">{g.subjectName || g.subjectId}</span>
                                    </div>
                                  </td>
                                  <td className="font-mono-num text-[12px]">
                                    {g.expiresAt ? new Date(g.expiresAt).toLocaleString() : t("dualMarkingsDeclassify.permanent")}
                                  </td>
                                  <td className="font-mono-num text-[12px]">{g.grantedBy || "—"}</td>
                                  <td>
                                    <Button
                                      size="xs"
                                      variant="ghost"
                                      onClick={async () => {
                                        try {
                                          await deleteDeclassifyGrant(session, g.id);
                                          toast(t("dualMarkingsDeclassify.toastRevoked"), { tone: "warning" });
                                          await loadAll();
                                        } catch (e) {
                                          toast(t("iam.toastOpFailed"), { tone: "danger", detail: translateApiError(e, t) });
                                        }
                                      }}
                                    >
                                      {t("dualMarkingsDeclassify.revokeBtn")}
                                    </Button>
                                  </td>
                                </tr>
                              ))}
                            </tbody>
                          </table>
                        </div>
                      )}
                    </CardBody>
                  </Card>
                </>
              )}

              {/* 3. ORGANIZATIONS & DEPARTMENT TREE */}
              {section === "orgs-groups" && (
                <>
                  <div className="flex items-end justify-between gap-4 flex-wrap">
                    <div>
                      <h1 className="text-[17px] font-bold m-0">{t("iam.orgsTitle")}</h1>
                      <p className="text-[12.5px] mt-1 mb-0" style={{ color: "var(--text-muted)" }}>
                        {t("iam.orgsSubtitle")}
                      </p>
                    </div>
                    <div className="flex items-center gap-2">
                      <Button icon={<RefreshCw size={13} className={loading ? "animate-spin" : ""} />} onClick={() => void loadAll()}>
                        {t("common.refresh")}
                      </Button>
                      <Button variant="primary" icon={<Plus size={13} />} onClick={() => setCreateGroupOpen(true)}>
                        {t("iam.btnAddGroup")}
                      </Button>
                    </div>
                  </div>

                  {/* Organizations Card */}
                  <Card className="overflow-hidden">
                    <CardHeader
                      title={
                        <>
                          <Building2 size={14} style={{ color: "var(--accent)" }} />
                          {t("iam.orgsCardTitle", { count: orgs.length })}
                        </>
                      }
                      subtitle={t("iam.orgsCardSub")}
                    />
                    <div className="overflow-x-auto">
                      <table className="console-table">
                        <thead>
                          <tr>
                            <th style={{ minWidth: 230 }}>{t("iam.colTenant")}</th>
                            <th style={{ width: 88 }}>{t("common.status")}</th>
                            <th>{t("iam.colAllowedOntologies")}</th>
                            <th style={{ width: 170 }}>{t("iam.colTokenTtl")}</th>
                            <th style={{ width: 112 }}>{t("iam.colDemoLogin")}</th>
                            <th style={{ width: 120 }}>{t("iam.colForceMfa")}</th>
                          </tr>
                        </thead>
                        <tbody>
                          {orgs.map((o) => (
                            <tr key={o.id}>
                              <td>
                                <div className="font-semibold text-[13px]">{o.displayName || o.name}</div>
                                <div className="font-mono-num text-[11px] mt-0.5" style={{ color: "var(--text-muted)" }}>
                                  org:{o.id}
                                </div>
                              </td>
                              <td>
                                <Badge tone={o.status === "ACTIVE" || !o.status ? "green" : "amber"}>
                                  {userStatusLabel(o.status || "ACTIVE")}
                                </Badge>
                              </td>
                              <td>
                                <div className="flex gap-1.5 flex-wrap">
                                  {(o.allowedOntologies || []).map((ont) => (
                                    <Badge key={ont} tone="blue" title={ont}>
                                      {resolveOntologyName(ont, undefined, undefined, locale)}
                                    </Badge>
                                  ))}
                                </div>
                              </td>
                              <td className="font-mono-num text-[12px] whitespace-nowrap">
                                <span className="font-semibold">{Math.round(o.accessTokenTtlSeconds / 60)}m</span>
                                <span style={{ color: "var(--text-faint)" }}> ({o.accessTokenTtlSeconds}s)</span>
                                <span style={{ color: "var(--text-faint)" }}> / </span>
                                <span className="font-semibold">{Math.round(o.refreshTokenTtlSeconds / 86400)}d</span>
                              </td>
                              <td>
                                <Switch
                                  checked={o.demoLoginEnabled}
                                  label={
                                    <span className="text-[12px]" style={{ color: o.demoLoginEnabled ? "var(--success-text)" : "var(--text-muted)" }}>
                                      {o.demoLoginEnabled ? t("iam.switchOn") : t("iam.switchOff")}
                                    </span>
                                  }
                                  onChange={async (checked) => {
                                    await iamRequest(session, `/organizations/${encodeURIComponent(o.id)}`, {
                                      method: "PUT",
                                      body: { ...o, demoLoginEnabled: checked },
                                    });
                                    toast(t("iam.toastTenantDemo", { id: o.id, state: checked ? t("iam.switchOn") : t("iam.switchOff") }), { tone: "success" });
                                    void loadAll();
                                  }}
                                />
                              </td>
                              <td>
                                <Switch
                                  checked={o.mfaRequired}
                                  label={
                                    <span className="text-[12px]" style={{ color: o.mfaRequired ? "var(--warning-text)" : "var(--text-muted)" }}>
                                      {o.mfaRequired ? t("iam.mfaRequiredOn") : t("iam.mfaRequiredOpt")}
                                    </span>
                                  }
                                  onChange={async (checked) => {
                                    await iamRequest(session, `/organizations/${encodeURIComponent(o.id)}`, {
                                      method: "PUT",
                                      body: { ...o, mfaRequired: checked },
                                    });
                                    toast(t("iam.toastTenantMfa", { id: o.id, state: checked ? t("iam.switchOn") : t("iam.switchOff") }), { tone: "success" });
                                    void loadAll();
                                  }}
                                />
                              </td>
                            </tr>
                          ))}
                        </tbody>
                      </table>
                    </div>
                  </Card>

                  {/* Production Multi-Tenant Lifecycle, Quotas & Immutable Receipts */}
                  <TenantGovernancePanel session={session} orgs={orgs} onChanged={() => void loadAll()} />

                  {/* Department Tree Card */}
                  <Card className="overflow-hidden">
                    <CardHeader
                      title={
                        <>
                          <FolderTree size={14} style={{ color: "var(--accent)" }} />
                          {t("iam.treeCardTitle", { count: groups.length })}
                        </>
                      }
                      subtitle={t("iam.treeCardSub")}
                      action={
                        <Button size="xs" variant="primary" icon={<Plus size={11} />} onClick={() => setCreateGroupOpen(true)}>
                          {t("iam.btnAddDept")}
                        </Button>
                      }
                    />
                    <div className="overflow-x-auto">
                      <table className="console-table">
                        <thead>
                          <tr>
                            <th style={{ minWidth: 260 }}>{t("iam.colDeptHierarchy")}</th>
                            <th>{t("iam.colApiId")}</th>
                            <th>{t("iam.colDeptPath")}</th>
                            <th style={{ width: 96 }}>{t("iam.colDirectMembers")}</th>
                            <th style={{ width: 220 }}>{t("iam.colDynamicClearance")}</th>
                          </tr>
                        </thead>
                        <tbody>
                          {groups.map((g) => {
                            const depth = Math.max(0, g.path.split("/").filter(Boolean).length - 1);
                            return (
                              <tr key={g.id}>
                                <td>
                                  <div className="flex items-center gap-2" style={{ paddingLeft: depth * 22 }}>
                                    {depth > 0 ? (
                                      <span
                                        className="inline-block w-3.5 h-3.5 shrink-0"
                                        style={{
                                          borderLeft: "1.5px solid var(--border-strong)",
                                          borderBottom: "1.5px solid var(--border-strong)",
                                          borderBottomLeftRadius: 4,
                                          marginTop: -6,
                                        }}
                                      />
                                    ) : null}
                                    <span
                                      className="flex h-6 w-6 items-center justify-center rounded-md shrink-0"
                                      style={{
                                        background: depth === 0 ? "var(--accent-soft)" : "var(--bg-surface-muted)",
                                        color: depth === 0 ? "var(--accent)" : "var(--text-muted)",
                                      }}
                                    >
                                      {depth === 0 ? <Building2 size={13} /> : <FolderTree size={12} />}
                                    </span>
                                    <span className={depth === 0 ? "font-bold text-[13px]" : "font-medium text-[12.5px]"}>
                                      {g.displayName || g.name}
                                    </span>
                                  </div>
                                </td>
                                <td>
                                  <Badge mono>{g.name}</Badge>
                                </td>
                                <td className="font-mono-num text-[11.5px]" style={{ color: "var(--text-muted)" }}>
                                  {g.path}
                                </td>
                                <td>
                                  <Badge tone={(g.memberCount ?? 0) > 0 ? "blue" : "neutral"} mono>
                                    {t("iam.membersCount", { count: g.memberCount ?? 0 })}
                                  </Badge>
                                </td>
                                <td>
                                  <div className="flex items-center gap-2">
                                    <Badge tone={clearanceTone(g.clearance)} className="w-[104px] justify-center" title={g.clearance}>
                                      {resolveSensitivityLabel(g.clearance, locale)}
                                    </Badge>
                                    <Select
                                      aria-label={g.name}
                                      value={g.clearance}
                                      className="h-7 text-[11.5px]"
                                      onChange={async (e) => {
                                        try {
                                          await iamRequest(session, `/groups/${encodeURIComponent(g.id)}`, {
                                            method: "PUT",
                                            body: { ...g, clearance: e.target.value },
                                          });
                                          toast(
                                            t("iam.toastGroupClearanceUpdated", {
                                              name: g.name,
                                              clearance: resolveSensitivityLabel(e.target.value, locale),
                                            }),
                                            { tone: "success" },
                                          );
                                          void loadAll();
                                        } catch (err) {
                                          toast(t("iam.toastUpdateFailed"), { tone: "danger", detail: translateApiError(err, t) });
                                        }
                                      }}
                                    >
                                      {CLEARANCES.map((c) => (
                                        <option key={c} value={c}>
                                          {resolveSensitivityLabel(c, locale)}
                                        </option>
                                      ))}
                                    </Select>
                                  </div>
                                </td>
                              </tr>
                            );
                          })}
                        </tbody>
                      </table>
                    </div>
                  </Card>
                </>
              )}

              {/* 4. ROLES & GRANTS */}
              {section === "roles-grants" && (
                <>
                  <h1 className="text-[17px] font-bold m-0">{t("iam.rolesTitle")}</h1>
                  <Card className="overflow-hidden">
                    <CardHeader title={t("iam.rolesCardTitle", { count: roles.length })} subtitle={t("iam.rolesCardSub")} />
                    <table className="console-table">
                      <thead>
                        <tr>
                          <th>{t("iam.colRoleId")}</th>
                          <th>{t("iam.colDisplayName")}</th>
                          <th>{t("common.description")}</th>
                          <th>{t("iam.colBoundSubjects")}</th>
                        </tr>
                      </thead>
                      <tbody>
                        {roles.map((r) => {
                          const bound = roleAssigns.filter((a) => a.roleId === r.id);
                          return (
                            <tr key={r.id}>
                              <td className="font-mono-num font-semibold">
                                {r.name} {r.systemBuiltin && <Badge>{t("iam.badgeBuiltin")}</Badge>}
                              </td>
                              <td>{r.displayName}</td>
                              <td style={{ color: "var(--text-muted)" }}>{r.description}</td>
                              <td><div className="flex flex-wrap gap-1">{bound.map((b, i) => <Badge key={i} mono>{b.subjectType}:{b.subjectId}</Badge>)}</div></td>
                            </tr>
                          );
                        })}
                      </tbody>
                    </table>
                  </Card>

                  <Card className="overflow-hidden">
                    <CardHeader title={t("iam.grantsCardTitle", { count: grants.length })} />
                    <CardBody className="flex items-center gap-2 flex-wrap" style={{ borderBottom: "1px solid var(--border-subtle)" }}>
                      <Select value={newGrant.subjectType} onChange={(e) => setNewGrant({ ...newGrant, subjectType: e.target.value })}>
                        <option value="role">role</option><option value="group">group</option><option value="user">user</option>
                      </Select>
                      <Input placeholder="subjectId" value={newGrant.subjectId} onChange={(e) => setNewGrant({ ...newGrant, subjectId: e.target.value })} className="w-[180px] font-mono-num" />
                      <Select value={newGrant.objectType} onChange={(e) => setNewGrant({ ...newGrant, objectType: e.target.value })}>
                        <option value="application">application</option><option value="ontology">ontology</option><option value="resource">resource</option><option value="organization">organization</option>
                      </Select>
                      <Input placeholder="objectId" value={newGrant.objectId} onChange={(e) => setNewGrant({ ...newGrant, objectId: e.target.value })} className="w-[160px] font-mono-num" />
                      <Input placeholder="relation" value={newGrant.relation} onChange={(e) => setNewGrant({ ...newGrant, relation: e.target.value })} className="w-[120px] font-mono-num" />
                      <Button
                        variant="primary"
                        icon={<Plus size={12} />}
                        onClick={async () => {
                          try {
                            await iamRequest(session, "/grants", { method: "POST", body: newGrant });
                            toast(t("iam.toastGrantAdded"), { tone: "success" });
                            void loadAll();
                          } catch (e) {
                            toast(t("iam.toastGrantFailed"), { tone: "danger", detail: translateApiError(e, t) });
                          }
                        }}
                      >
                        {t("iam.btnAddGrant")}
                      </Button>
                    </CardBody>
                    <table className="console-table">
                      <thead>
                        <tr>
                          <th>{t("iam.colSubject")}</th>
                          <th>{t("iam.colRelation")}</th>
                          <th>{t("iam.colTargetObj")}</th>
                          <th>{t("iam.colCreator")}</th>
                          <th>{t("common.actions")}</th>
                        </tr>
                      </thead>
                      <tbody>
                        {grants.map((g) => (
                          <tr key={g.id}>
                            <td className="font-mono-num">{g.subjectType}:{g.subjectId}</td>
                            <td><Badge tone="blue" mono>{g.relation}</Badge></td>
                            <td className="font-mono-num">{g.objectType}:{g.objectId}</td>
                            <td className="font-mono-num">{g.createdBy}</td>
                            <td>
                              <Button
                                size="xs"
                                variant="danger"
                                onClick={async () => {
                                  await iamRequest(session, `/grants/${encodeURIComponent(g.id)}`, { method: "DELETE" });
                                  toast(t("iam.toastGrantRevoked"), { tone: "warning" });
                                  void loadAll();
                                }}
                              >
                                {t("iam.btnRevoke")}
                              </Button>
                            </td>
                          </tr>
                        ))}
                      </tbody>
                    </table>
                  </Card>
                </>
              )}

              {/* 5. OIDC APPLICATIONS */}
              {section === "apps" && (
                <>
                  <h1 className="text-[17px] font-bold m-0">{t("iam.appsTitle", { count: apps.length })}</h1>
                  <Card className="overflow-hidden">
                    <div className="overflow-x-auto">
                      <table className="console-table">
                        <thead>
                          <tr>
                            <th>{t("iam.colClientId")}</th>
                            <th>{t("common.type")}</th>
                            <th>{t("iam.colGrantTypes")}</th>
                            <th>{t("iam.colRedirectUris")}</th>
                            <th>{t("iam.colAppOntologies")}</th>
                          </tr>
                        </thead>
                        <tbody>
                          {apps.map((a) => (
                            <tr key={a.clientId}>
                              <td>
                                <strong className="font-mono-num">{a.clientId}</strong>
                                <div className="text-[11.5px]" style={{ color: "var(--text-muted)" }}>{a.displayName}</div>
                              </td>
                              <td>
                                <div className="flex gap-1">
                                  <Badge tone={a.clientType === "AGENT" ? "amber" : "blue"} mono>{a.clientType}</Badge>
                                  {a.requirePkce && <Badge tone="green" mono>PKCE</Badge>}
                                </div>
                              </td>
                              <td>
                                <div className="flex flex-wrap gap-1">
                                  {(a.grantTypes || []).map((gt) => (
                                    <Badge key={gt} mono className="text-[10px]">{gt.replace("urn:ietf:params:oauth:grant-type:", "")}</Badge>
                                  ))}
                                </div>
                              </td>
                              <td className="font-mono-num text-[11px] max-w-[240px] break-all">{(a.redirectUris || []).join(", ") || "—"}</td>
                              <td>
                                <div className="flex flex-wrap gap-1">
                                  {(a.allowedOntologies || []).map((o) =>
                                    a.clientType === "AGENT" ? (
                                      <Button
                                        key={o}
                                        size="xs"
                                        title={t("iam.btnRevokeAgentOntology", { ontology: o })}
                                        onClick={() => void setAgentOntologies(a, a.allowedOntologies.filter((x) => x !== o))}
                                        data-testid={`agent-revoke-${a.clientId}-${o}`}
                                      >
                                        {resolveOntologyName(o, undefined, undefined, locale)} ✕
                                      </Button>
                                    ) : (
                                      <Badge key={o} title={o}>{resolveOntologyName(o, undefined, undefined, locale)}</Badge>
                                    ),
                                  )}
                                  {(a.allowedOntologies || []).length === 0 && (
                                    <Badge tone={a.clientType === "AGENT" ? "red" : "neutral"}>
                                      {t(a.clientType === "AGENT" ? "iam.agentNoOntology" : "iam.appAllOntologies")}
                                    </Badge>
                                  )}
                                  {a.clientType === "AGENT" && (
                                    <select
                                      className="text-[11px]"
                                      aria-label={t("iam.grantAgentOntology")}
                                      value=""
                                      onChange={(e) => void setAgentOntologies(a, [...(a.allowedOntologies || []), e.target.value])}
                                      data-testid={`agent-grant-${a.clientId}`}
                                    >
                                      <option value="" disabled>{t("iam.grantAgentOntology")}</option>
                                      {ontologyNames
                                        .filter((o) => !(a.allowedOntologies || []).includes(o))
                                        .map((o) => (
                                          <option key={o} value={o}>{resolveOntologyName(o, undefined, undefined, locale)}</option>
                                        ))}
                                    </select>
                                  )}
                                </div>
                              </td>
                            </tr>
                          ))}
                        </tbody>
                      </table>
                    </div>
                  </Card>
                </>
              )}

              {/* 6. IDENTITY PROVIDERS & SCIM */}
              {section === "providers" && (
                <>
                  <h1 className="text-[17px] font-bold m-0">{t("iam.providersTitle")}</h1>
                  <Card>
                    <CardHeader title={t("iam.providersAddTitle")} />
                    <CardBody className="flex flex-col gap-3">
                      <div className="flex items-center gap-1.5 flex-wrap">
                        <span className="text-[12px]" style={{ color: "var(--text-muted)" }}>{t("iam.quickTemplates")}</span>
                        {templates.map((tpl) => (
                          <Button
                            key={tpl.providerType}
                            size="xs"
                            onClick={() =>
                              setNewProvider({
                                ...newProvider,
                                providerType: tpl.providerType,
                                name: tpl.providerType.toLowerCase() + "-corp",
                                displayName: tpl.displayName,
                              })
                            }
                          >
                            {tpl.providerType}
                          </Button>
                        ))}
                      </div>
                      <div className="flex items-center gap-2 flex-wrap">
                        <Select value={newProvider.providerType} onChange={(e) => setNewProvider({ ...newProvider, providerType: e.target.value })} data-testid="provider-type-select">
                          {["OIDC", "SAML", "GITHUB", "WECOM", "DINGTALK", "FEISHU", "LDAP"].map((pt) => <option key={pt} value={pt}>{pt}</option>)}
                        </Select>
                        <Input placeholder={t("iam.placeholderProviderName")} value={newProvider.name} onChange={(e) => setNewProvider({ ...newProvider, name: e.target.value })} className="w-[130px]" />
                        <Input placeholder={t("iam.placeholderProviderDisplay")} value={newProvider.displayName} onChange={(e) => setNewProvider({ ...newProvider, displayName: e.target.value })} className="w-[150px]" />
                        {newProvider.providerType === "LDAP" ? (
                          <>
                            <Input placeholder="ldap://host:389" value={newProvider.ldapUrl} onChange={(e) => setNewProvider({ ...newProvider, ldapUrl: e.target.value })} className="w-[160px]" />
                            <Input placeholder="baseDn" value={newProvider.baseDn} onChange={(e) => setNewProvider({ ...newProvider, baseDn: e.target.value })} className="w-[160px]" />
                          </>
                        ) : newProvider.providerType === "SAML" ? (
                          <>
                            <Input placeholder={t("samlEnterprise.metadataUrlPlaceholder")} value={newProvider.samlMetadataUrl} onChange={(e) => setNewProvider({ ...newProvider, samlMetadataUrl: e.target.value })} className="w-[210px]" />
                            <Input placeholder={t("samlEnterprise.ssoUrlPlaceholder")} value={newProvider.samlSsoUrl} onChange={(e) => setNewProvider({ ...newProvider, samlSsoUrl: e.target.value })} className="w-[180px]" />
                          </>
                        ) : (
                          <>
                            <Input placeholder="Issuer URL" value={newProvider.issuer} onChange={(e) => setNewProvider({ ...newProvider, issuer: e.target.value })} className="w-[180px]" />
                            <Input placeholder="Client ID" value={newProvider.clientId} onChange={(e) => setNewProvider({ ...newProvider, clientId: e.target.value })} className="w-[130px]" />
                          </>
                        )}
                        <Input
                          placeholder={t("samlEnterprise.allowedDomainsPlaceholder")}
                          value={newProvider.allowedEmailDomains}
                          onChange={(e) => setNewProvider({ ...newProvider, allowedEmailDomains: e.target.value })}
                          className="w-[180px]"
                        />
                        {newProvider.providerType !== "SAML" && (
                          <Input type="password" placeholder={t("iam.placeholderSecret")} value={newProvider.clientSecret} onChange={(e) => setNewProvider({ ...newProvider, clientSecret: e.target.value })} className="w-[140px]" />
                        )}
                        <Button
                          variant="primary"
                          onClick={async () => {
                            if (!newProvider.name.trim()) return;
                            const cfg =
                              newProvider.providerType === "LDAP"
                                ? { url: newProvider.ldapUrl, baseDn: newProvider.baseDn }
                                : newProvider.providerType === "SAML"
                                  ? {
                                      idpMetadataUrl: newProvider.samlMetadataUrl.trim(),
                                      ssoUrl: newProvider.samlSsoUrl.trim(),
                                      signAuthnRequests: true,
                                    }
                                  : { issuer: newProvider.issuer, clientId: newProvider.clientId };
                            const allowedEmailDomains = newProvider.allowedEmailDomains
                              .split(",")
                              .map((d) => d.trim().toLowerCase())
                              .filter(Boolean);
                            await iamRequest(session, "/providers", {
                              method: "POST",
                              body: {
                                name: newProvider.name,
                                displayName: newProvider.displayName || newProvider.name,
                                providerType: newProvider.providerType,
                                enabled: true,
                                jitEnabled: true,
                                allowedEmailDomains,
                                config: cfg,
                                clientSecret: newProvider.clientSecret,
                              },
                            });
                            toast(t("iam.toastProviderSaved", { name: newProvider.name }), { tone: "success" });
                            void loadAll();
                          }}
                        >
                          {t("iam.btnSaveProvider")}
                        </Button>
                      </div>
                    </CardBody>
                    <table className="console-table">
                      <thead>
                        <tr>
                          <th>{t("iam.colProviderName")}</th>
                          <th>{t("samlEnterprise.colOrg")}</th>
                          <th>{t("common.type")}</th>
                          <th>{t("samlEnterprise.colDomains")}</th>
                          <th>{t("iam.colJit")}</th>
                          <th>{t("common.actions")}</th>
                        </tr>
                      </thead>
                      <tbody>
                        {providers.length === 0 ? (
                          <tr><td colSpan={6} style={{ color: "var(--text-muted)" }}>{t("iam.providersEmpty")}</td></tr>
                        ) : (
                          providers.map((p) => (
                            <tr key={p.id}>
                              <td><strong className="font-mono-num">{p.name}</strong> · {p.displayName}</td>
                              <td className="font-mono-num text-[11.5px]">{p.orgId || "default"}</td>
                              <td><Badge tone={p.providerType === "SAML" ? "ai" : "blue"} mono>{p.providerType}</Badge></td>
                              <td>
                                <div className="flex gap-1 flex-wrap">
                                  {(p.allowedEmailDomains || []).length === 0 ? (
                                    <span style={{ color: "var(--text-muted)" }}>—</span>
                                  ) : (
                                    (p.allowedEmailDomains || []).map((d) => <Badge key={d} tone="neutral" mono>@{d}</Badge>)
                                  )}
                                </div>
                              </td>
                              <td>{p.jitEnabled ? t("iam.switchOn") : t("iam.switchOff")}</td>
                              <td className="flex gap-1.5 flex-wrap">
                                {p.providerType === "SAML" && (
                                  <>
                                    <a
                                      href={samlMetadataUrl(p.id)}
                                      target="_blank"
                                      rel="noreferrer"
                                      className="inline-flex items-center gap-1 rounded-md border px-2 py-1 text-[11.5px] font-medium"
                                      style={{ borderColor: "var(--border-subtle)", color: "var(--accent)" }}
                                      data-testid={`saml-export-meta-${p.id}`}
                                    >
                                      <ExternalLink size={11} />
                                      {t("samlEnterprise.btnExportMetadata")}
                                    </a>
                                    <Button
                                      size="xs"
                                      onClick={() => {
                                        setSamlImportTarget(p);
                                        setSamlImportXml("");
                                        setSamlImportUrl(String(p.config?.idpMetadataUrl ?? ""));
                                      }}
                                      data-testid={`saml-import-meta-${p.id}`}
                                    >
                                      {t("samlEnterprise.btnImportMetadata")}
                                    </Button>
                                  </>
                                )}
                                <Button
                                  size="xs"
                                  onClick={async () => {
                                    try {
                                      await iamRequest(session, `/providers/${encodeURIComponent(p.id)}/test`, { method: "POST" });
                                      toast(t("iam.toastTestPassed"), { tone: "success" });
                                    } catch (e) {
                                      toast(t("iam.toastTestFailed"), { tone: "danger", detail: translateApiError(e, t) });
                                    }
                                  }}
                                >
                                  {t("iam.btnTestConn")}
                                </Button>
                                <Button size="xs" variant="danger" onClick={async () => { await iamRequest(session, `/providers/${encodeURIComponent(p.id)}`, { method: "DELETE" }); void loadAll(); }}>
                                  {t("common.delete")}
                                </Button>
                              </td>
                            </tr>
                          ))
                        )}
                      </tbody>
                    </table>
                  </Card>

                  {/* Org-Scoped Email-Domain IdP Discovery Verification Card */}
                  <Card data-testid="saml-discovery-card">
                    <CardHeader title={t("samlEnterprise.discoveryTitle")} subtitle={t("samlEnterprise.discoverySubtitle")} />
                    <CardBody className="space-y-3">
                      <div className="flex items-center gap-2 flex-wrap">
                        <Input
                          value={discoverEmail}
                          onChange={(e) => setDiscoverEmail(e.target.value)}
                          placeholder={t("samlEnterprise.discoveryEmailPlaceholder")}
                          className="w-[280px]"
                          data-testid="saml-discovery-email-input"
                        />
                        <Button
                          size="sm"
                          variant="primary"
                          loading={discoverBusy}
                          onClick={async () => {
                            if (!discoverEmail.trim()) return;
                            setDiscoverBusy(true);
                            try {
                              const list = await discoverIdentityProviders(session, { email: discoverEmail.trim() });
                              setDiscoverResults(list);
                            } catch (e) {
                              toast(translateApiError(e, t), { tone: "danger" });
                            } finally {
                              setDiscoverBusy(false);
                            }
                          }}
                          data-testid="saml-discovery-submit-btn"
                        >
                          {t("samlEnterprise.btnTestDiscovery")}
                        </Button>
                      </div>
                      {discoverResults !== null && (
                        discoverResults.length === 0 ? (
                          <div className="text-[12px]" style={{ color: "var(--text-muted)" }}>{t("samlEnterprise.discoveryNoMatch")}</div>
                        ) : (
                          <div className="flex flex-wrap gap-2">
                            {discoverResults.map((m) => (
                              <div key={m.providerId} className="rounded-lg border px-3 py-2 text-[12px] flex items-center gap-2" style={{ borderColor: "var(--border-subtle)" }}>
                                <Badge tone="ai" mono>{m.providerType}</Badge>
                                <strong>{m.displayName}</strong>
                                <Badge tone="neutral" mono>org:{m.orgId}</Badge>
                                <span className="font-mono-num text-[11px]" style={{ color: "var(--text-muted)" }}>{m.loginUrl}</span>
                              </div>
                            ))}
                          </div>
                        )
                      )}
                    </CardBody>
                  </Card>

                  <Modal
                    open={Boolean(samlImportTarget)}
                    onClose={() => setSamlImportTarget(null)}
                    title={t("samlEnterprise.importModalTitle")}
                    footer={
                      <>
                        <Button onClick={() => setSamlImportTarget(null)}>{t("common.cancel")}</Button>
                        <Button
                          variant="primary"
                          loading={samlImportBusy}
                          disabled={!samlImportXml.trim() && !samlImportUrl.trim()}
                          onClick={async () => {
                            if (!samlImportTarget) return;
                            setSamlImportBusy(true);
                            try {
                              const res = await importSAMLMetadata(session, samlImportTarget.id, {
                                metadataXml: samlImportXml.trim() || undefined,
                                metadataUrl: samlImportUrl.trim() || undefined,
                              });
                              toast(t("samlEnterprise.toastImported", { ssoUrl: res.ssoUrl, certs: res.certCount }), { tone: "success" });
                              setSamlImportTarget(null);
                              void loadAll();
                            } catch (e) {
                              toast(translateApiError(e, t), { tone: "danger" });
                            } finally {
                              setSamlImportBusy(false);
                            }
                          }}
                          data-testid="saml-import-submit-btn"
                        >
                          {t("samlEnterprise.btnConfirmImport")}
                        </Button>
                      </>
                    }
                  >
                    <div className="space-y-3">
                      <p className="text-[12px] m-0" style={{ color: "var(--text-muted)" }}>{t("samlEnterprise.importModalHint")}</p>
                      <div>
                        <div className="text-[12px] font-medium mb-1">{t("samlEnterprise.importUrlLabel")}</div>
                        <Input value={samlImportUrl} onChange={(e) => setSamlImportUrl(e.target.value)} placeholder="https://idp.example.com/saml/metadata" />
                      </div>
                      <div>
                        <div className="text-[12px] font-medium mb-1">{t("samlEnterprise.importXmlLabel")}</div>
                        <Textarea rows={7} value={samlImportXml} onChange={(e) => setSamlImportXml(e.target.value)} className="font-mono-num text-[11px]" data-testid="saml-import-xml-textarea" />
                      </div>
                    </div>
                  </Modal>

                  <Card>
                    <CardHeader title={t("iam.scimCardTitle")} />
                    <CardBody className="flex flex-col gap-3">
                      <Textarea rows={6} value={scimJson} onChange={(e) => setScimJson(e.target.value)} className="w-full font-mono-num text-[11.5px]" />
                      <div>
                        <Button
                          variant="primary"
                          onClick={async () => {
                            try {
                              const res = await iamRequest<{
                                groupsUpserted: number;
                                usersUpserted: number;
                                fgaTuples: number;
                                refused?: Array<{ kind: string; name: string; reason: string }>;
                              }>(session, "/scim/sync", { method: "POST", body: JSON.parse(scimJson) });
                              const refused = res.refused ?? [];
                              setDirectoryRefused(refused);
                              toast(refused.length ? t("iam.scimRefused", { count: refused.length }) : t("iam.toastScimDone"), {
                                tone: refused.length ? "warning" : "success",
                                detail: t("iam.toastScimDetail", {
                                  groups: res.groupsUpserted,
                                  users: res.usersUpserted,
                                  tuples: res.fgaTuples,
                                }),
                              });
                              void loadAll();
                            } catch (e) {
                              toast(t("iam.toastScimFailed"), { tone: "danger", detail: translateApiError(e, t) });
                            }
                          }}
                        >
                          {t("iam.btnRunScim")}
                        </Button>
                      </div>
                      {directoryRefused.length > 0 && (
                        <Callout tone="warning" title={t("iam.scimRefused", { count: directoryRefused.length })}>
                          <ul className="m-0 pl-4" data-testid="directory-refused">
                            {directoryRefused.map((r, i) => (
                              <li key={`${r.kind}|${r.name}|${i}`}>
                                {t(r.kind === "group" ? "iam.scimRefusedGroup" : "iam.scimRefusedUser", { name: r.name })}: {r.reason}
                              </li>
                            ))}
                          </ul>
                        </Callout>
                      )}
                    </CardBody>
                  </Card>
                </>
              )}

              {/* 6B. SCIM 2.0 DIRECTORY SYNC (RFC 7643 / RFC 7644) */}
              {section === "scim" && (
                <ScimDirectorySyncPanel session={session} onTokensChanged={setScimActiveCount} />
              )}

              {/* 7. KEYS, SESSIONS, PATS */}
              {section === "keys-sessions" && (
                <>
                  <h1 className="text-[17px] font-bold m-0">{t("iam.keysTitle")}</h1>
                  <Card className="overflow-hidden">
                    <CardHeader
                      title={<><KeyRound size={14} style={{ color: "var(--accent)" }} /> {t("iam.jwksCardTitle", { count: keys.length })}</>}
                      action={
                        <div className="flex gap-1.5">
                          <Button
                            size="xs"
                            variant="warning"
                            onClick={async () => {
                              await iamRequest(session, "/keys/rotate", { method: "POST", body: { alg: "RS256" } });
                              toast(t("iam.toastKeyRotated", { alg: "RS256" }), { tone: "success" });
                              void loadAll();
                            }}
                          >
                            {t("iam.btnRotateRs256")}
                          </Button>
                          <Button
                            size="xs"
                            variant="primary"
                            onClick={async () => {
                              await iamRequest(session, "/keys/rotate", { method: "POST", body: { alg: "ES256" } });
                              toast(t("iam.toastKeyRotated", { alg: "ES256" }), { tone: "success" });
                              void loadAll();
                            }}
                          >
                            {t("iam.btnRotateEs256")}
                          </Button>
                        </div>
                      }
                    />
                    <table className="console-table">
                      <thead>
                        <tr>
                          <th>{t("iam.colKid")}</th>
                          <th>{t("iam.colAlg")}</th>
                          <th>{t("common.status")}</th>
                          <th>{t("iam.colCreatedAt")}</th>
                        </tr>
                      </thead>
                      <tbody>
                        {keys.map((k) => (
                          <tr key={k.kid}>
                            <td className="font-mono-num">{k.kid}</td>
                            <td><Badge mono>{k.alg}</Badge></td>
                            <td><Badge tone={k.status === "ACTIVE" ? "green" : "amber"} mono>{k.status}</Badge></td>
                            <td className="font-mono-num text-[12px]">{new Date(k.createdAt).toLocaleString(locale)}</td>
                          </tr>
                        ))}
                      </tbody>
                    </table>
                  </Card>

                  <div className="grid grid-cols-1 lg:grid-cols-2 gap-4">
                    <Card className="overflow-hidden">
                      <CardHeader title={t("iam.sessionsCardTitle", { count: sessions.length })} />
                      <table className="console-table compact">
                        <thead>
                          <tr>
                            <th>{t("iam.colUser")}</th>
                            <th>{t("iam.colClient")}</th>
                            <th>IP</th>
                            <th>{t("common.actions")}</th>
                          </tr>
                        </thead>
                        <tbody>
                          {sessions.slice(0, 15).map((s) => (
                            <tr key={s.id}>
                              <td className="font-mono-num">{s.username || s.userId}</td>
                              <td className="font-mono-num text-[11.5px]">{s.clientId}</td>
                              <td className="font-mono-num text-[11.5px]">{s.ipAddr}</td>
                              <td>
                                <Button size="xs" variant="danger" onClick={async () => { await iamRequest(session, `/sessions/${encodeURIComponent(s.id)}`, { method: "DELETE" }); void loadAll(); }}>
                                  {t("iam.btnKickSession")}
                                </Button>
                              </td>
                            </tr>
                          ))}
                        </tbody>
                      </table>
                    </Card>

                    <Card className="overflow-hidden">
                      <CardHeader title={t("iam.patsCardTitle", { count: pats.length })} />
                      <table className="console-table compact">
                        <thead>
                          <tr>
                            <th>{t("iam.colNameUser")}</th>
                            <th>{t("iam.colPrefix")}</th>
                            <th>{t("common.status")}</th>
                            <th>{t("common.actions")}</th>
                          </tr>
                        </thead>
                        <tbody>
                          {pats.map((p) => (
                            <tr key={p.id}>
                              <td>
                                <div className="font-medium">{p.name}</div>
                                <div className="font-mono-num text-[11px]" style={{ color: "var(--text-muted)" }}>{p.username || p.userId}</div>
                              </td>
                              <td className="font-mono-num text-[11.5px]">onto_pat_{p.prefix}_***</td>
                              <td><Badge tone={p.revokedAt ? "red" : "green"}>{p.revokedAt ? t("iam.patRevoked") : t("iam.patActive")}</Badge></td>
                              <td>
                                {!p.revokedAt && (
                                  <Button size="xs" variant="danger" onClick={async () => { await iamRequest(session, `/pats/${encodeURIComponent(p.id)}`, { method: "DELETE" }); void loadAll(); }}>
                                    {t("iam.btnRevokePat")}
                                  </Button>
                                )}
                              </td>
                            </tr>
                          ))}
                        </tbody>
                      </table>
                    </Card>
                  </div>
                </>
              )}

              {/* 8. IAM AUDIT LOGS */}
              {section === "audit" && (
                <>
                  <h1 className="text-[17px] font-bold m-0">{t("iam.auditTitle", { count: audits.length })}</h1>
                  <Card className="overflow-hidden">
                    <div className="overflow-x-auto">
                      <table className="console-table compact">
                        <thead>
                          <tr>
                            <th>{t("iam.colTime")}</th>
                            <th>{t("iam.colActor")}</th>
                            <th>{t("iam.colAction")}</th>
                            <th>{t("iam.colTargetObj")}</th>
                            <th>{t("iam.colOutcome")}</th>
                            <th>{t("iam.colIpDetail")}</th>
                          </tr>
                        </thead>
                        <tbody className="font-mono-num text-[11.5px]">
                          {audits.slice(0, 80).map((l) => (
                            <tr key={l.id}>
                              <td className="whitespace-nowrap">{new Date(l.createdAt).toLocaleString(locale)}</td>
                              <td>{l.actorId}</td>
                              <td>{l.action}</td>
                              <td>{l.targetType}:{l.targetId}</td>
                              <td><Badge tone={l.outcome === "SUCCESS" ? "green" : "red"} mono>{l.outcome}</Badge></td>
                              <td className="max-w-[260px] truncate">{l.ipAddr} {l.detail ? JSON.stringify(l.detail) : ""}</td>
                            </tr>
                          ))}
                        </tbody>
                      </table>
                    </div>
                  </Card>
                </>
              )}

              {(section === "restricted-views" || section === "secrets-vault" || section === "egress-policy") && (
                <SecurityVaultAndAbacPanel mode={section} session={session} ontology={ontology} />
              )}
            </>
          )}
        </div>
      </div>

      {/* Create Department / Group Modal */}
      <Modal
        open={createGroupOpen}
        onClose={() => setCreateGroupOpen(false)}
        title={t("iam.modalCreateGroupTitle")}
        subtitle={t("iam.modalCreateGroupSub")}
        footer={
          <>
            <Button onClick={() => setCreateGroupOpen(false)}>{t("common.cancel")}</Button>
            <Button
              variant="primary"
              onClick={async () => {
                if (!newGroup.name.trim()) return;
                try {
                  await iamRequest(session, "/groups", { method: "POST", body: { orgId: "default", ...newGroup } });
                  toast(t("iam.toastGroupCreated", { name: newGroup.name }), { tone: "success" });
                  setCreateGroupOpen(false);
                  setNewGroup({ ...newGroup, name: "", displayName: "" });
                  void loadAll();
                } catch (e) {
                  toast(t("iam.toastCreateFailed"), { tone: "danger", detail: translateApiError(e, t) });
                }
              }}
            >
              {t("iam.btnCreateGroupConfirm")}
            </Button>
          </>
        }
      >
        <div className="grid grid-cols-2 gap-3">
          <div>
            <FieldLabel required>{t("iam.fieldDeptCode")}</FieldLabel>
            <Input
              value={newGroup.name}
              onChange={(e) => setNewGroup({ ...newGroup, name: e.target.value })}
              className="w-full font-mono-num"
              placeholder="qa_compliance"
            />
          </div>
          <div>
            <FieldLabel>{t("iam.fieldDeptDisplay")}</FieldLabel>
            <Input
              value={newGroup.displayName}
              onChange={(e) => setNewGroup({ ...newGroup, displayName: e.target.value })}
              className="w-full"
              placeholder={locale === "zh-CN" ? "如 质量合规部" : "e.g. Quality & Compliance"}
            />
          </div>
          <div>
            <FieldLabel>{t("iam.fieldParentDept")}</FieldLabel>
            <Select value={newGroup.parentId} onChange={(e) => setNewGroup({ ...newGroup, parentId: e.target.value })} className="w-full">
              <option value="">{t("iam.optTopDept")}</option>
              {groups.map((g) => (
                <option key={g.id} value={g.id}>
                  {g.path} ({g.displayName || g.name})
                </option>
              ))}
            </Select>
          </div>
          <div>
            <FieldLabel>{t("iam.fieldDefaultClearance")}</FieldLabel>
            <Select value={newGroup.clearance} onChange={(e) => setNewGroup({ ...newGroup, clearance: e.target.value })} className="w-full">
              {CLEARANCES.map((c) => (
                <option key={c} value={c}>
                  {resolveSensitivityLabel(c, locale)} ({c})
                </option>
              ))}
            </Select>
          </div>
        </div>
      </Modal>

      {/* Create Enterprise User Modal */}
      <Modal
        open={createUserOpen}
        onClose={() => setCreateUserOpen(false)}
        title={t("iam.modalCreateUserTitle")}
        subtitle={t("iam.modalCreateUserSub")}
        footer={
          <>
            <Button onClick={() => setCreateUserOpen(false)}>{t("common.cancel")}</Button>
            <Button
              variant="primary"
              onClick={async () => {
                if (!newUser.username.trim()) return;
                try {
                  await iamRequest(session, "/users", {
                    method: "POST",
                    body: {
                      username: newUser.username.trim(),
                      displayName: newUser.displayName.trim() || newUser.username.trim(),
                      email: newUser.email.trim(),
                      password: newUser.password,
                      primaryGroupId: newUser.groupId,
                      groupIds: [newUser.groupId],
                      clearance: newUser.clearance,
                    },
                  });
                  toast(t("iam.toastUserCreated", { username: newUser.username }), { tone: "success" });
                  setCreateUserOpen(false);
                  setNewUser({ ...newUser, username: "", displayName: "", email: "" });
                  void loadAll();
                } catch (e) {
                  toast(t("iam.toastUserCreateFailed"), { tone: "danger", detail: translateApiError(e, t) });
                }
              }}
            >
              {t("iam.btnCreateUserConfirm")}
            </Button>
          </>
        }
      >
        <div className="grid grid-cols-2 gap-3">
          <div>
            <FieldLabel required>{t("iam.fieldUsername")}</FieldLabel>
            <Input value={newUser.username} onChange={(e) => setNewUser({ ...newUser, username: e.target.value })} className="w-full font-mono-num" placeholder="ops_chen" />
          </div>
          <div>
            <FieldLabel>{t("iam.fieldDisplayName")}</FieldLabel>
            <Input value={newUser.displayName} onChange={(e) => setNewUser({ ...newUser, displayName: e.target.value })} className="w-full" placeholder={locale === "zh-CN" ? "陈明" : "Alex Chen"} />
          </div>
          <div>
            <FieldLabel>{t("iam.fieldEmail")}</FieldLabel>
            <Input value={newUser.email} onChange={(e) => setNewUser({ ...newUser, email: e.target.value })} className="w-full" placeholder="chen@ontology.local" />
          </div>
          <div>
            <FieldLabel>{t("iam.fieldPassword")}</FieldLabel>
            <Input type="password" value={newUser.password} onChange={(e) => setNewUser({ ...newUser, password: e.target.value })} className="w-full" />
          </div>
          <div>
            <FieldLabel>{t("iam.fieldPrimaryDept")}</FieldLabel>
            <Select value={newUser.groupId} onChange={(e) => setNewUser({ ...newUser, groupId: e.target.value })} className="w-full">
              {groups.map((g) => <option key={g.id} value={g.id}>{g.path} ({resolveSensitivityLabel(g.clearance, locale)})</option>)}
            </Select>
          </div>
          <div>
            <FieldLabel>{t("iam.fieldClearanceOverride")}</FieldLabel>
            <Select value={newUser.clearance} onChange={(e) => setNewUser({ ...newUser, clearance: e.target.value })} className="w-full">
              <option value="">{t("iam.optInheritClearance")}</option>
              {CLEARANCES.map((c) => <option key={c} value={c}>{t("iam.optOverrideClearance", { level: resolveSensitivityLabel(c, locale) })}</option>)}
            </Select>
          </div>
        </div>
      </Modal>

      {/* Create CBAC Marking Modal */}
      <Modal
        open={createMarkingOpen}
        onClose={() => setCreateMarkingOpen(false)}
        title={t("iam.modalCreateMarkingTitle")}
        subtitle={t("iam.modalCreateMarkingSub")}
        footer={
          <>
            <Button onClick={() => setCreateMarkingOpen(false)}>{t("common.cancel")}</Button>
            <Button
              variant="primary"
              disabled={!newMarking.name.trim()}
              onClick={async () => {
                try {
                  const res = await iamRequest<{ marking: IamMarking }>(session, "/markings", {
                    method: "POST",
                    body: newMarking,
                  });
                  toast(t("iam.toastMarkingCreated", { id: res.marking?.id || `${newMarking.category}:${newMarking.name}` }), {
                    tone: "success",
                  });
                  setCreateMarkingOpen(false);
                  setNewMarking({ category: "COMPARTMENT", name: "", displayName: "", description: "", color: "#2563EB" });
                  await loadAll();
                  if (res.marking?.id) setSelectedMarkingId(res.marking.id);
                } catch (e) {
                  toast(t("iam.toastCreateFailed"), { tone: "danger", detail: translateApiError(e, t) });
                }
              }}
            >
              {t("iam.btnCreateMarking")}
            </Button>
          </>
        }
      >
        <div className="grid grid-cols-2 gap-3">
          <div>
            <FieldLabel required>{t("iam.fieldMarkingCategory")}</FieldLabel>
            <Select
              value={newMarking.category}
              onChange={(e) => setNewMarking({ ...newMarking, category: e.target.value })}
              className="w-full"
            >
              {MARKING_CATEGORIES.map((c) => (
                <option key={c} value={c}>
                  {t(`iam.markingCat_${c}`)} ({c})
                </option>
              ))}
            </Select>
          </div>
          <div>
            <FieldLabel required>{t("iam.fieldMarkingCode")}</FieldLabel>
            <Input
              value={newMarking.name}
              onChange={(e) => setNewMarking({ ...newMarking, name: e.target.value.toUpperCase() })}
              className="w-full font-mono-num"
              placeholder="LEGAL_HOLD"
            />
          </div>
          <div>
            <FieldLabel>{t("iam.fieldMarkingDisplay")}</FieldLabel>
            <Input
              value={newMarking.displayName}
              onChange={(e) => setNewMarking({ ...newMarking, displayName: e.target.value })}
              className="w-full"
              placeholder={locale === "zh-CN" ? "法务合规隔离区" : "Legal Hold Compartment"}
            />
          </div>
          <div>
            <FieldLabel>{t("iam.fieldMarkingColor")}</FieldLabel>
            <Input
              value={newMarking.color}
              onChange={(e) => setNewMarking({ ...newMarking, color: e.target.value })}
              className="w-full font-mono-num"
              placeholder="#2563EB"
            />
          </div>
          <div className="col-span-2">
            <FieldLabel>{t("iam.fieldMarkingDesc")}</FieldLabel>
            <Textarea
              rows={2}
              value={newMarking.description}
              onChange={(e) => setNewMarking({ ...newMarking, description: e.target.value })}
              className="w-full"
            />
          </div>
        </div>
      </Modal>

      {/* Write OpenFGA Tuple Modal */}
      <Modal
        open={newTupleOpen}
        onClose={() => setNewTupleOpen(false)}
        title={t("iam.modalAddTupleTitle")}
        footer={
          <>
            <Button onClick={() => setNewTupleOpen(false)}>{t("common.cancel")}</Button>
            <Button
              variant="primary"
              onClick={async () => {
                try {
                  await iamRequest(session, "/fga/tuples", { method: "POST", body: { tuples: [newTuple] } });
                  toast(t("iam.toastTupleWritten"), { tone: "success" });
                  setNewTupleOpen(false);
                  void loadAll();
                } catch (e) {
                  toast(t("iam.toastWriteFailed"), { tone: "danger", detail: translateApiError(e, t) });
                }
              }}
            >
              {t("iam.btnWriteTuple")}
            </Button>
          </>
        }
      >
        <div className="flex flex-col gap-3">
          <div>
            <FieldLabel required>{t("iam.fgaSubject")}</FieldLabel>
            <Input value={newTuple.user} onChange={(e) => setNewTuple({ ...newTuple, user: e.target.value })} className="w-full font-mono-num" />
          </div>
          <div>
            <FieldLabel required>{t("iam.fgaRelation")}</FieldLabel>
            <Input value={newTuple.relation} onChange={(e) => setNewTuple({ ...newTuple, relation: e.target.value })} className="w-full font-mono-num" />
          </div>
          <div>
            <FieldLabel required>{t("iam.fgaObject")}</FieldLabel>
            <Input value={newTuple.object} onChange={(e) => setNewTuple({ ...newTuple, object: e.target.value })} className="w-full font-mono-num" />
          </div>
        </div>
      </Modal>
    </div>
  );
}
