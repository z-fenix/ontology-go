import {
  Building2,
  ExternalLink,
  FolderTree,
  KeyRound,
  Play,
  Plus,
  RefreshCw,
  Search,
  ShieldCheck,
  Trash2,
  UserPlus,
} from "lucide-react";
import { useCallback, useEffect, useState } from "react";
import { iamRequest, type SessionConfig } from "../api";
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

type IamSection = "users" | "orgs-groups" | "roles-grants" | "openfga" | "apps" | "providers" | "keys-sessions" | "audit";

const CLEARANCES = ["PUBLIC", "INTERNAL", "CONFIDENTIAL", "RESTRICTED"];

function clearanceTone(c?: string): BadgeTone {
  if (c === "TOP_SECRET" || c === "RESTRICTED") return "red";
  if (c === "CONFIDENTIAL") return "amber";
  return "neutral";
}

export function IamConsoleView({ session }: { session: SessionConfig }) {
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
  const [templates, setTemplates] = useState<Array<{ providerType: string; displayName: string; config: Record<string, unknown> }>>([]);
  const [audits, setAudits] = useState<IamAudit[]>([]);
  const [fgaModel, setFgaModel] = useState<{ modelId: string; model: unknown } | null>(null);
  const [fgaTuples, setFgaTuples] = useState<FgaTuple[]>([]);

  // Filters & Modals
  const [selectedDeptFilter, setSelectedDeptFilter] = useState<string>("");
  const [userSearch, setUserSearch] = useState("");
  const [createUserOpen, setCreateUserOpen] = useState(false);
  const [createGroupOpen, setCreateGroupOpen] = useState(false);
  const [newUser, setNewUser] = useState({ username: "", displayName: "", email: "", password: "Ontology@2026", groupId: "grp-meijia", clearance: "" });
  const [newGroup, setNewGroup] = useState({ name: "", displayName: "", parentId: "grp-meijia", clearance: "INTERNAL" });
  const [newGrant, setNewGrant] = useState({ subjectType: "role", subjectId: "role-workbench-operator", objectType: "resource", objectId: "menu.custom", relation: "grant" });
  const [newProvider, setNewProvider] = useState({ name: "", displayName: "", providerType: "OIDC", issuer: "https://idp.example.com", clientId: "", clientSecret: "", ldapUrl: "ldap://127.0.0.1:389", baseDn: "dc=example,dc=com" });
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

      const [mdl, tups] = await Promise.all([
        iamRequest<{ modelId: string; model: unknown }>(session, "/fga/model").catch(() => null),
        iamRequest<{ tuples: FgaTuple[] }>(session, "/fga/tuples").catch(() => ({ tuples: [] })),
      ]);
      if (mdl) setFgaModel(mdl);
      setFgaTuples(tups.tuples || []);
    } catch (e) {
      setErrMsg((e as Error).message);
    } finally {
      setLoading(false);
    }
  }, [session]);

  useEffect(() => {
    void loadAll();
  }, [loadAll]);

  const filteredUsers = users.filter((u) => {
    if (selectedDeptFilter && !(u.groups || []).includes(selectedDeptFilter)) return false;
    if (!userSearch.trim()) return true;
    return `${u.username} ${u.displayName} ${u.email} ${(u.groups || []).join(" ")} ${(u.roles || []).join(" ")}`
      .toLowerCase()
      .includes(userSearch.toLowerCase());
  });

  const filteredTuples = fgaTuples.filter((t) =>
    !tupleFilter.trim() ? true : `${t.user} ${t.relation} ${t.object}`.toLowerCase().includes(tupleFilter.toLowerCase()),
  );

  const navBtn = (id: IamSection, label: string, count?: number | string, liveBadge?: boolean) => {
    const active = section === id;
    return (
      <button
        key={id}
        type="button"
        onClick={() => setSection(id)}
        className="flex items-center justify-between gap-2 w-full rounded-[7px] px-2.5 py-1.5 text-[12.5px] text-left cursor-pointer transition-colors"
        style={
          active
            ? { background: "var(--accent-soft)", color: "var(--accent-text)", fontWeight: 600 }
            : { background: "transparent", color: "var(--text-secondary)", fontWeight: 500 }
        }
      >
        <span className="truncate">{label}</span>
        {liveBadge ? (
          <Badge tone="green" mono className="px-1.5 py-0 text-[9.5px]">LIVE</Badge>
        ) : count !== undefined ? (
          <span className="font-mono-num text-[11px] opacity-80">{count}</span>
        ) : null}
      </button>
    );
  };

  return (
    <div className="flex flex-1 min-h-0 overflow-hidden">
      {/* ====================================================================
          LEFT SECONDARY NAVIGATION (204px — replaces overflowing 8 tabs!)
          ==================================================================== */}
      <aside
        className="w-[208px] shrink-0 overflow-y-auto px-2.5 py-4 flex flex-col gap-4"
        style={{ background: "var(--bg-surface)", borderRight: "1px solid var(--border-subtle)" }}
      >
        <div>
          <div className="px-2.5 pb-1.5 text-[11px] font-semibold" style={{ color: "var(--text-faint)" }}>
            身份目录
          </div>
          {navBtn("users", "用户管理", users.length)}
          {navBtn("orgs-groups", "组织与部门树", groups.length)}
        </div>

        <div>
          <div className="px-2.5 pb-1.5 text-[11px] font-semibold" style={{ color: "var(--text-faint)" }}>
            权限与 OpenFGA
          </div>
          {navBtn("roles-grants", "角色与平台授权", `${roles.length}/${grants.length}`)}
          {navBtn("openfga", "OpenFGA 调试器", undefined, true)}
        </div>

        <div>
          <div className="px-2.5 pb-1.5 text-[11px] font-semibold" style={{ color: "var(--text-faint)" }}>
            应用与联邦
          </div>
          {navBtn("apps", "OIDC 应用客户端", apps.length)}
          {navBtn("providers", "外部身份源 / SCIM", providers.length)}
        </div>

        <div>
          <div className="px-2.5 pb-1.5 text-[11px] font-semibold" style={{ color: "var(--text-faint)" }}>
            安全与审计
          </div>
          {navBtn("keys-sessions", "密钥 · 会话 · PAT", `${sessions.length}`)}
          {navBtn("audit", "IAM 审计日志", audits.length)}
        </div>

        <div className="mt-auto pt-3 flex flex-col gap-1.5" style={{ borderTop: "1px solid var(--border-subtle)" }}>
          <Button
            size="xs"
            variant="primary"
            className="w-full"
            onClick={async () => {
              try {
                const res = await iamRequest<{ tuplesWritten: number }>(session, "/fga/sync", { method: "POST" });
                toast("OpenFGA 全量同步完成", { tone: "success", detail: `写入 ${res.tuplesWritten} 条 IAM 元组` });
                void loadAll();
              } catch (e) {
                toast("同步失败", { tone: "danger", detail: (e as Error).message });
              }
            }}
          >
            全量同步 OpenFGA
          </Button>
          <a
            href={`${IAM_PUBLIC_URL}/account`}
            target="_blank"
            rel="noreferrer"
            className="flex items-center justify-center gap-1 rounded-[6px] border py-1 text-[11.5px] no-underline"
            style={{ borderColor: "var(--border-subtle)", color: "var(--text-secondary)" }}
          >
            <span>托管账户中心</span>
            <ExternalLink size={11} />
          </a>
        </div>
      </aside>

      {/* ====================================================================
          RIGHT IAM DETAIL WORKSPACE
          ==================================================================== */}
      <div className="flex-1 min-w-0 overflow-y-auto px-6 py-5">
        <div className="flex flex-col gap-4 pb-6">
        {errMsg && <Callout tone="danger" title="IAM 请求失败">{errMsg}</Callout>}

        {loading && users.length === 0 ? (
          <div className="py-16 text-center"><Spinner label="正在加载统一身份与 OpenFGA 数据..." /></div>
        ) : (
          <>
            {/* 1. USERS & SIDE-BY-SIDE ORG TREE */}
            {section === "users" && (
              <>
                <div className="flex items-end justify-between gap-4 flex-wrap">
                  <div>
                    <h1 className="text-[17px] font-bold m-0">统一用户目录与组织架构</h1>
                    <p className="text-[12.5px] mt-1 mb-0" style={{ color: "var(--text-muted)" }}>
                      内置 OIDC 身份提供者 (<span className="font-mono-num">:8087</span>) · 用户状态、密级与部门变更实时同步至 OpenFGA
                    </p>
                  </div>
                  <div className="flex items-center gap-2">
                    <Button icon={<RefreshCw size={13} className={loading ? "animate-spin" : ""} />} onClick={() => void loadAll()}>
                      刷新
                    </Button>
                    <Button icon={<ShieldCheck size={13} />} onClick={() => setSection("openfga")}>
                      打开 OpenFGA 调试器
                    </Button>
                    <Button variant="primary" icon={<UserPlus size={13} />} onClick={() => setCreateUserOpen(true)}>
                      新建企业用户
                    </Button>
                  </div>
                </div>

                <div className="grid grid-cols-1 xl:grid-cols-[236px_1fr] gap-4 items-start">
                  {/* Department Tree Filter */}
                  <Card>
                    <CardHeader title={<><Building2 size={14} style={{ color: "var(--accent)" }} /> 组织部门树 ({groups.length})</>} />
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
                        <span>▾ 全部组织成员</span>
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
                            placeholder="搜索用户名、姓名、邮箱或角色..."
                            className="w-[240px] pl-8"
                          />
                        </div>
                      }
                      action={
                        <div className="flex items-center gap-1.5">
                          <Badge tone="green">已启用 {users.filter((u) => u.status === "ACTIVE").length}</Badge>
                          <Badge tone="blue">已绑 MFA {users.filter((u) => u.mfaEnabled).length}</Badge>
                        </div>
                      }
                    />
                    <div className="overflow-x-auto">
                      <table className="console-table">
                        <thead>
                          <tr>
                            <th>用户</th>
                            <th>所属部门组</th>
                            <th>角色与权限组</th>
                            <th>动态密级</th>
                            <th>MFA (TOTP)</th>
                            <th>状态</th>
                            <th>操作</th>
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
                                <Badge tone={clearanceTone(u.effectiveClearance)} mono>
                                  {u.effectiveClearance || "INTERNAL"}
                                </Badge>
                              </td>
                              <td>
                                <Badge tone={u.mfaEnabled ? "green" : "neutral"}>
                                  {u.mfaEnabled ? "已绑定" : "未开启"}
                                </Badge>
                              </td>
                              <td>
                                <Badge tone={u.status === "ACTIVE" ? "green" : "red"}>
                                  {u.status === "ACTIVE" ? "正常" : u.status}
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
                                        toast(`用户 ${u.username} 已置为 ${next}`, { tone: "success" });
                                        void loadAll();
                                      } catch (e) {
                                        toast("操作失败", { tone: "danger", detail: (e as Error).message });
                                      }
                                    }}
                                  >
                                    {u.status === "ACTIVE" ? "禁用" : "启用"}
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
                                      解锁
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
                    <h1 className="text-[17px] font-bold m-0">OpenFGA 实时关系鉴权调试器</h1>
                    <p className="text-[12.5px] mt-1 mb-0" style={{ color: "var(--text-muted)" }}>
                      纯 OpenFGA 统一 ReBAC 授权底座 · 零策略副本，实时校验用户、部门、角色与对象级元组
                    </p>
                  </div>
                  <Button variant="primary" icon={<Plus size={13} />} onClick={() => setNewTupleOpen(true)}>
                    写入关系元组 (Tuple)
                  </Button>
                </div>

                <Card className="px-4 py-3 flex items-center justify-between gap-3 flex-wrap">
                  <div className="flex items-center gap-2.5 flex-wrap">
                    <span className="pulse-dot" />
                    <span className="font-semibold">OpenFGA 集群已连接</span>
                    {fgaModel && <Badge tone="blue" mono>Model: {fgaModel.modelId}</Badge>}
                  </div>
                  <Badge tone="green" mono>Active Tuples: {fgaTuples.length}</Badge>
                </Card>

                <div className="grid grid-cols-1 lg:grid-cols-[0.84fr_1.16fr] gap-4 items-start">
                  {/* Live Check Tester */}
                  <Card>
                    <CardHeader title="实时 Check / ListObjects / Expand 验证" />
                    <CardBody className="flex flex-col gap-3">
                      <div>
                        <FieldLabel>调试模式</FieldLabel>
                        <Select value={debugReq.mode} onChange={(e) => setDebugReq({ ...debugReq, mode: e.target.value })} className="w-full">
                          <option value="check">Check (判定实时权限)</option>
                          <option value="list_objects">ListObjects (列举可访问对象)</option>
                          <option value="expand">Expand (展开授权推导树)</option>
                        </Select>
                      </div>
                      <div>
                        <FieldLabel>主体 (User)</FieldLabel>
                        <Input value={debugReq.user} onChange={(e) => setDebugReq({ ...debugReq, user: e.target.value })} className="w-full font-mono-num" />
                      </div>
                      <div>
                        <FieldLabel>关系动作 (Relation)</FieldLabel>
                        <Input value={debugReq.relation} onChange={(e) => setDebugReq({ ...debugReq, relation: e.target.value })} className="w-full font-mono-num" />
                      </div>
                      {debugReq.mode === "list_objects" ? (
                        <div>
                          <FieldLabel>目标对象类型 (ObjectType)</FieldLabel>
                          <Input value={debugReq.objectType} onChange={(e) => setDebugReq({ ...debugReq, objectType: e.target.value })} className="w-full font-mono-num" />
                        </div>
                      ) : (
                        <div>
                          <FieldLabel>目标资源对象 (Object)</FieldLabel>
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
                              raw: (e as Error).message,
                              latencyMs: Number((performance.now() - t0).toFixed(1)),
                              isErr: true,
                            });
                          }
                        }}
                      >
                        执行 OpenFGA 实时鉴权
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
                                ? "✕ 鉴权调用出错"
                                : debugResult.allowed === true
                                  ? '✓ "allowed": true'
                                  : debugResult.allowed === false
                                    ? '✕ "allowed": false'
                                    : "✓ 执行完成"}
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
                      title={`活跃关系元组 (${filteredTuples.length})`}
                      action={
                        <Input
                          value={tupleFilter}
                          onChange={(e) => setTupleFilter(e.target.value)}
                          placeholder="过滤元组..."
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
                            <th>操作</th>
                          </tr>
                        </thead>
                        <tbody className="font-mono-num text-[11.5px]">
                          {filteredTuples.slice(0, 60).map((t, idx) => (
                            <tr key={`${t.user}|${t.relation}|${t.object}|${idx}`}>
                              <td className="break-all">{t.user}</td>
                              <td><Badge tone="blue" mono>{t.relation}</Badge></td>
                              <td className="break-all">{t.object}</td>
                              <td>
                                <Button
                                  size="xs"
                                  variant="danger"
                                  icon={<Trash2 size={11} />}
                                  onClick={async () => {
                                    await iamRequest(session, "/fga/tuples", { method: "DELETE", body: { tuples: [t] } });
                                    toast("已删除 OpenFGA 元组", { tone: "warning" });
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

            {/* 3. ORGANIZATIONS & DEPARTMENT TREE */}
            {section === "orgs-groups" && (
              <>
                <div className="flex items-end justify-between gap-4 flex-wrap">
                  <div>
                    <h1 className="text-[17px] font-bold m-0">组织租户与树形部门治理</h1>
                    <p className="text-[12.5px] mt-1 mb-0" style={{ color: "var(--text-muted)" }}>
                      管理多租户认证策略与层级组织部门，密级与成员变更实时触发 <span className="font-mono-num">NOTIFY iam_events</span> 与 OpenFGA 同步
                    </p>
                  </div>
                  <div className="flex items-center gap-2">
                    <Button icon={<RefreshCw size={13} className={loading ? "animate-spin" : ""} />} onClick={() => void loadAll()}>
                      刷新
                    </Button>
                    <Button variant="primary" icon={<Plus size={13} />} onClick={() => setCreateGroupOpen(true)}>
                      新增部门/组
                    </Button>
                  </div>
                </div>

                {/* Organizations Card */}
                <Card className="overflow-hidden">
                  <CardHeader
                    title={
                      <>
                        <Building2 size={14} style={{ color: "var(--accent)" }} />
                        组织租户 ({orgs.length})
                      </>
                    }
                    subtitle="配置租户允许访问的本体域、OIDC 令牌生命周期与全局认证安全策略"
                  />
                  <div className="overflow-x-auto">
                    <table className="console-table">
                      <thead>
                        <tr>
                          <th style={{ minWidth: 230 }}>租户名称 / 标识</th>
                          <th style={{ width: 88 }}>状态</th>
                          <th>允许访问本体域</th>
                          <th style={{ width: 170 }}>令牌有效期</th>
                          <th style={{ width: 112 }}>演示快登</th>
                          <th style={{ width: 120 }}>强制 MFA</th>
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
                              <Badge tone={o.status === "ACTIVE" || !o.status ? "green" : "amber"} mono>
                                {o.status || "ACTIVE"}
                              </Badge>
                            </td>
                            <td>
                              <div className="flex gap-1.5 flex-wrap">
                                {(o.allowedOntologies || []).map((ont) => (
                                  <Badge key={ont} tone="blue" mono>
                                    {ont}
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
                                    {o.demoLoginEnabled ? "已开启" : "已关闭"}
                                  </span>
                                }
                                onChange={async (checked) => {
                                  await iamRequest(session, `/organizations/${encodeURIComponent(o.id)}`, {
                                    method: "PUT",
                                    body: { ...o, demoLoginEnabled: checked },
                                  });
                                  toast(`租户 ${o.id} 演示快登已${checked ? "开启" : "关闭"}`, { tone: "success" });
                                  void loadAll();
                                }}
                              />
                            </td>
                            <td>
                              <Switch
                                checked={o.mfaRequired}
                                label={
                                  <span className="text-[12px]" style={{ color: o.mfaRequired ? "var(--warning-text)" : "var(--text-muted)" }}>
                                    {o.mfaRequired ? "强制要求" : "用户可选"}
                                  </span>
                                }
                                onChange={async (checked) => {
                                  await iamRequest(session, `/organizations/${encodeURIComponent(o.id)}`, {
                                    method: "PUT",
                                    body: { ...o, mfaRequired: checked },
                                  });
                                  toast(`租户 ${o.id} 强制 MFA 已${checked ? "启用" : "关闭"}`, { tone: "success" });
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

                {/* Department Tree Card */}
                <Card className="overflow-hidden">
                  <CardHeader
                    title={
                      <>
                        <FolderTree size={14} style={{ color: "var(--accent)" }} />
                        树形组织部门与动态保密级别 ({groups.length})
                      </>
                    }
                    subtitle="支持按层级继承组织关系，调整保密级别后全集群秒级生效"
                    action={
                      <Button size="xs" variant="primary" icon={<Plus size={11} />} onClick={() => setCreateGroupOpen(true)}>
                        新增部门
                      </Button>
                    }
                  />
                  <div className="overflow-x-auto">
                    <table className="console-table">
                      <thead>
                        <tr>
                          <th style={{ minWidth: 260 }}>组织部门层级</th>
                          <th>英文标识</th>
                          <th>层级路径</th>
                          <th style={{ width: 96 }}>直属成员</th>
                          <th style={{ width: 220 }}>动态保密级别 (Clearance)</th>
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
                                  {g.memberCount ?? 0} 人
                                </Badge>
                              </td>
                              <td>
                                <div className="flex items-center gap-2">
                                  <Badge tone={clearanceTone(g.clearance)} mono className="w-[104px] justify-center">
                                    {g.clearance}
                                  </Badge>
                                  <Select
                                    aria-label={`修改 ${g.name} 保密级别`}
                                    value={g.clearance}
                                    className="h-7 text-[11.5px] font-mono-num"
                                    onChange={async (e) => {
                                      try {
                                        await iamRequest(session, `/groups/${encodeURIComponent(g.id)}`, {
                                          method: "PUT",
                                          body: { ...g, clearance: e.target.value },
                                        });
                                        toast(`组 ${g.name} 密级已实时更新为 ${e.target.value}`, { tone: "success" });
                                        void loadAll();
                                      } catch (err) {
                                        toast("更新失败", { tone: "danger", detail: (err as Error).message });
                                      }
                                    }}
                                  >
                                    {CLEARANCES.map((c) => (
                                      <option key={c} value={c}>
                                        {c}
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
                <h1 className="text-[17px] font-bold m-0">角色定义与平台级 OpenFGA 授权</h1>
                <Card className="overflow-hidden">
                  <CardHeader title={`RBAC 角色 (${roles.length})`} subtitle="同步至 OpenFGA role:<name>#assignee" />
                  <table className="console-table">
                    <thead><tr><th>角色标识</th><th>显示名称</th><th>说明</th><th>绑定主体</th></tr></thead>
                    <tbody>
                      {roles.map((r) => {
                        const bound = roleAssigns.filter((a) => a.roleId === r.id);
                        return (
                          <tr key={r.id}>
                            <td className="font-mono-num font-semibold">{r.name} {r.systemBuiltin && <Badge>内置</Badge>}</td>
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
                  <CardHeader title={`平台授权策略 (${grants.length})`} />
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
                          toast("已新增平台授权并同步至 OpenFGA", { tone: "success" });
                          void loadAll();
                        } catch (e) {
                          toast("授权失败", { tone: "danger", detail: (e as Error).message });
                        }
                      }}
                    >
                      新增授权
                    </Button>
                  </CardBody>
                  <table className="console-table">
                    <thead><tr><th>主体</th><th>关系</th><th>目标对象</th><th>创建人</th><th>操作</th></tr></thead>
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
                                toast("已撤销授权", { tone: "warning" });
                                void loadAll();
                              }}
                            >
                              撤销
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
                <h1 className="text-[17px] font-bold m-0">OAuth 2.0 / OIDC 受信任应用客户端 ({apps.length})</h1>
                <Card className="overflow-hidden">
                  <div className="overflow-x-auto">
                    <table className="console-table">
                      <thead><tr><th>Client ID / 名称</th><th>类型</th><th>授权流 (Grant Types)</th><th>回调地址</th><th>允许本体</th></tr></thead>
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
                            <td><div className="flex flex-wrap gap-1">{(a.allowedOntologies || []).map((o) => <Badge key={o} mono>{o}</Badge>)}</div></td>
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
                <h1 className="text-[17px] font-bold m-0">外部身份源联邦与 SCIM 批量同步</h1>
                <Card>
                  <CardHeader title="添加外部身份源 (OIDC / LDAP / 企业微信 / 钉钉 / 飞书)" />
                  <CardBody className="flex flex-col gap-3">
                    <div className="flex items-center gap-1.5 flex-wrap">
                      <span className="text-[12px]" style={{ color: "var(--text-muted)" }}>快速模板：</span>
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
                      <Select value={newProvider.providerType} onChange={(e) => setNewProvider({ ...newProvider, providerType: e.target.value })}>
                        {["OIDC", "GITHUB", "WECOM", "DINGTALK", "FEISHU", "LDAP"].map((t) => <option key={t} value={t}>{t}</option>)}
                      </Select>
                      <Input placeholder="名称标识" value={newProvider.name} onChange={(e) => setNewProvider({ ...newProvider, name: e.target.value })} className="w-[130px]" />
                      <Input placeholder="显示名称" value={newProvider.displayName} onChange={(e) => setNewProvider({ ...newProvider, displayName: e.target.value })} className="w-[150px]" />
                      {newProvider.providerType === "LDAP" ? (
                        <>
                          <Input placeholder="ldap://host:389" value={newProvider.ldapUrl} onChange={(e) => setNewProvider({ ...newProvider, ldapUrl: e.target.value })} className="w-[160px]" />
                          <Input placeholder="baseDn" value={newProvider.baseDn} onChange={(e) => setNewProvider({ ...newProvider, baseDn: e.target.value })} className="w-[160px]" />
                        </>
                      ) : (
                        <>
                          <Input placeholder="Issuer URL" value={newProvider.issuer} onChange={(e) => setNewProvider({ ...newProvider, issuer: e.target.value })} className="w-[180px]" />
                          <Input placeholder="Client ID" value={newProvider.clientId} onChange={(e) => setNewProvider({ ...newProvider, clientId: e.target.value })} className="w-[130px]" />
                        </>
                      )}
                      <Input type="password" placeholder="Secret / Bind Password" value={newProvider.clientSecret} onChange={(e) => setNewProvider({ ...newProvider, clientSecret: e.target.value })} className="w-[140px]" />
                      <Button
                        variant="primary"
                        onClick={async () => {
                          if (!newProvider.name.trim()) return;
                          const cfg =
                            newProvider.providerType === "LDAP"
                              ? { url: newProvider.ldapUrl, baseDn: newProvider.baseDn }
                              : { issuer: newProvider.issuer, clientId: newProvider.clientId };
                          await iamRequest(session, "/providers", {
                            method: "POST",
                            body: {
                              name: newProvider.name,
                              displayName: newProvider.displayName || newProvider.name,
                              providerType: newProvider.providerType,
                              enabled: true,
                              jitEnabled: true,
                              config: cfg,
                              clientSecret: newProvider.clientSecret,
                            },
                          });
                          toast(`已保存外部身份源 ${newProvider.name}`, { tone: "success" });
                          void loadAll();
                        }}
                      >
                        保存身份源
                      </Button>
                    </div>
                  </CardBody>
                  <table className="console-table">
                    <thead><tr><th>标识 / 名称</th><th>类型</th><th>JIT 自动建号</th><th>秘钥加密</th><th>操作</th></tr></thead>
                    <tbody>
                      {providers.length === 0 ? (
                        <tr><td colSpan={5} style={{ color: "var(--text-muted)" }}>暂未配置外部身份源</td></tr>
                      ) : (
                        providers.map((p) => (
                          <tr key={p.id}>
                            <td><strong className="font-mono-num">{p.name}</strong> · {p.displayName}</td>
                            <td><Badge tone="blue" mono>{p.providerType}</Badge></td>
                            <td>{p.jitEnabled ? "开启" : "关闭"}</td>
                            <td>{p.hasSecret ? <Badge tone="green" mono>AES-256-GCM</Badge> : "—"}</td>
                            <td className="flex gap-1.5">
                              <Button
                                size="xs"
                                onClick={async () => {
                                  try {
                                    await iamRequest(session, `/providers/${encodeURIComponent(p.id)}/test`, { method: "POST" });
                                    toast("身份源连通性测试通过", { tone: "success" });
                                  } catch (e) {
                                    toast("测试失败", { tone: "danger", detail: (e as Error).message });
                                  }
                                }}
                              >
                                测试连接
                              </Button>
                              <Button size="xs" variant="danger" onClick={async () => { await iamRequest(session, `/providers/${encodeURIComponent(p.id)}`, { method: "DELETE" }); void loadAll(); }}>
                                删除
                              </Button>
                            </td>
                          </tr>
                        ))
                      )}
                    </tbody>
                  </table>
                </Card>

                <Card>
                  <CardHeader title="SCIM-lite 企业 HR / OA 组织人员批量同步" />
                  <CardBody className="flex flex-col gap-3">
                    <Textarea rows={6} value={scimJson} onChange={(e) => setScimJson(e.target.value)} className="w-full font-mono-num text-[11.5px]" />
                    <div>
                      <Button
                        variant="primary"
                        onClick={async () => {
                          try {
                            const res = await iamRequest<Record<string, number>>(session, "/scim/sync", { method: "POST", body: JSON.parse(scimJson) });
                            toast("SCIM 同步完成", { tone: "success", detail: `部门 ${res.groupsUpserted} · 用户 ${res.usersUpserted} · 元组 ${res.fgaTuples}` });
                            void loadAll();
                          } catch (e) {
                            toast("SCIM 同步失败", { tone: "danger", detail: (e as Error).message });
                          }
                        }}
                      >
                        执行 SCIM 批量同步
                      </Button>
                    </div>
                  </CardBody>
                </Card>
              </>
            )}

            {/* 7. KEYS, SESSIONS, PATS */}
            {section === "keys-sessions" && (
              <>
                <h1 className="text-[17px] font-bold m-0">OIDC 签名密钥、活跃会话与个人访问令牌 (PAT)</h1>
                <Card className="overflow-hidden">
                  <CardHeader
                    title={<><KeyRound size={14} style={{ color: "var(--accent)" }} /> JWKS 双密钥热轮换 ({keys.length})</>}
                    action={
                      <div className="flex gap-1.5">
                        <Button
                          size="xs"
                          variant="warning"
                          onClick={async () => {
                            await iamRequest(session, "/keys/rotate", { method: "POST", body: { alg: "RS256" } });
                            toast("已轮换新 RS256 密钥", { tone: "success" });
                            void loadAll();
                          }}
                        >
                          轮换 RS256
                        </Button>
                        <Button
                          size="xs"
                          variant="primary"
                          onClick={async () => {
                            await iamRequest(session, "/keys/rotate", { method: "POST", body: { alg: "ES256" } });
                            toast("已轮换新 ES256 密钥", { tone: "success" });
                            void loadAll();
                          }}
                        >
                          轮换 ES256
                        </Button>
                      </div>
                    }
                  />
                  <table className="console-table">
                    <thead><tr><th>Key ID (kid)</th><th>算法</th><th>状态</th><th>创建时间</th></tr></thead>
                    <tbody>
                      {keys.map((k) => (
                        <tr key={k.kid}>
                          <td className="font-mono-num">{k.kid}</td>
                          <td><Badge mono>{k.alg}</Badge></td>
                          <td><Badge tone={k.status === "ACTIVE" ? "green" : "amber"} mono>{k.status}</Badge></td>
                          <td className="font-mono-num text-[12px]">{new Date(k.createdAt).toLocaleString("zh-CN")}</td>
                        </tr>
                      ))}
                    </tbody>
                  </table>
                </Card>

                <div className="grid grid-cols-1 lg:grid-cols-2 gap-4">
                  <Card className="overflow-hidden">
                    <CardHeader title={`活跃会话 (${sessions.length})`} />
                    <table className="console-table compact">
                      <thead><tr><th>用户</th><th>客户端</th><th>IP</th><th>操作</th></tr></thead>
                      <tbody>
                        {sessions.slice(0, 15).map((s) => (
                          <tr key={s.id}>
                            <td className="font-mono-num">{s.username || s.userId}</td>
                            <td className="font-mono-num text-[11.5px]">{s.clientId}</td>
                            <td className="font-mono-num text-[11.5px]">{s.ipAddr}</td>
                            <td>
                              <Button size="xs" variant="danger" onClick={async () => { await iamRequest(session, `/sessions/${encodeURIComponent(s.id)}`, { method: "DELETE" }); void loadAll(); }}>
                                踢下线
                              </Button>
                            </td>
                          </tr>
                        ))}
                      </tbody>
                    </table>
                  </Card>

                  <Card className="overflow-hidden">
                    <CardHeader title={`个人访问令牌 PAT (${pats.length})`} />
                    <table className="console-table compact">
                      <thead><tr><th>名称 / 用户</th><th>前缀</th><th>状态</th><th>操作</th></tr></thead>
                      <tbody>
                        {pats.map((p) => (
                          <tr key={p.id}>
                            <td>
                              <div className="font-medium">{p.name}</div>
                              <div className="font-mono-num text-[11px]" style={{ color: "var(--text-muted)" }}>{p.username || p.userId}</div>
                            </td>
                            <td className="font-mono-num text-[11.5px]">onto_pat_{p.prefix}_***</td>
                            <td><Badge tone={p.revokedAt ? "red" : "green"} mono>{p.revokedAt ? "REVOKED" : "ACTIVE"}</Badge></td>
                            <td>
                              {!p.revokedAt && (
                                <Button size="xs" variant="danger" onClick={async () => { await iamRequest(session, `/pats/${encodeURIComponent(p.id)}`, { method: "DELETE" }); void loadAll(); }}>
                                  吊销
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
                <h1 className="text-[17px] font-bold m-0">IAM 与安全审计日志 ({audits.length})</h1>
                <Card className="overflow-hidden">
                  <div className="overflow-x-auto">
                    <table className="console-table compact">
                      <thead><tr><th>时间</th><th>操作人</th><th>动作</th><th>目标对象</th><th>结果</th><th>IP / 详情</th></tr></thead>
                      <tbody className="font-mono-num text-[11.5px]">
                        {audits.slice(0, 80).map((l) => (
                          <tr key={l.id}>
                            <td className="whitespace-nowrap">{new Date(l.createdAt).toLocaleString("zh-CN")}</td>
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
          </>
        )}
        </div>
      </div>

      {/* Create Department / Group Modal */}
      <Modal
        open={createGroupOpen}
        onClose={() => setCreateGroupOpen(false)}
        title="新增组织部门 / 权限组"
        subtitle="自动挂载至指定父级部门并同步递归 OpenFGA group#member 元组"
        footer={
          <>
            <Button onClick={() => setCreateGroupOpen(false)}>取消</Button>
            <Button
              variant="primary"
              onClick={async () => {
                if (!newGroup.name.trim()) return;
                try {
                  await iamRequest(session, "/groups", { method: "POST", body: { orgId: "default", ...newGroup } });
                  toast(`已创建部门 ${newGroup.name} 并同步 OpenFGA`, { tone: "success" });
                  setCreateGroupOpen(false);
                  setNewGroup({ ...newGroup, name: "", displayName: "" });
                  void loadAll();
                } catch (e) {
                  toast("创建失败", { tone: "danger", detail: (e as Error).message });
                }
              }}
            >
              创建部门
            </Button>
          </>
        }
      >
        <div className="grid grid-cols-2 gap-3">
          <div>
            <FieldLabel required>部门英文标识</FieldLabel>
            <Input
              value={newGroup.name}
              onChange={(e) => setNewGroup({ ...newGroup, name: e.target.value })}
              className="w-full font-mono-num"
              placeholder="如 qa_compliance"
            />
          </div>
          <div>
            <FieldLabel>显示名称</FieldLabel>
            <Input
              value={newGroup.displayName}
              onChange={(e) => setNewGroup({ ...newGroup, displayName: e.target.value })}
              className="w-full"
              placeholder="如 质量合规部"
            />
          </div>
          <div>
            <FieldLabel>父级部门</FieldLabel>
            <Select value={newGroup.parentId} onChange={(e) => setNewGroup({ ...newGroup, parentId: e.target.value })} className="w-full">
              <option value="">顶级部门</option>
              {groups.map((g) => (
                <option key={g.id} value={g.id}>
                  {g.path} ({g.displayName || g.name})
                </option>
              ))}
            </Select>
          </div>
          <div>
            <FieldLabel>默认动态保密级别</FieldLabel>
            <Select value={newGroup.clearance} onChange={(e) => setNewGroup({ ...newGroup, clearance: e.target.value })} className="w-full font-mono-num">
              {CLEARANCES.map((c) => (
                <option key={c} value={c}>
                  {c}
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
        title="新建企业用户"
        subtitle="自动采用 Argon2id 哈希存储口令，并实时写入 OpenFGA 部门与角色元组"
        footer={
          <>
            <Button onClick={() => setCreateUserOpen(false)}>取消</Button>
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
                  toast(`已创建用户 ${newUser.username}`, { tone: "success" });
                  setCreateUserOpen(false);
                  setNewUser({ ...newUser, username: "", displayName: "", email: "" });
                  void loadAll();
                } catch (e) {
                  toast("创建用户失败", { tone: "danger", detail: (e as Error).message });
                }
              }}
            >
              创建并同步 OpenFGA
            </Button>
          </>
        }
      >
        <div className="grid grid-cols-2 gap-3">
          <div>
            <FieldLabel required>用户名</FieldLabel>
            <Input value={newUser.username} onChange={(e) => setNewUser({ ...newUser, username: e.target.value })} className="w-full font-mono-num" placeholder="如 ops_chen" />
          </div>
          <div>
            <FieldLabel>显示姓名</FieldLabel>
            <Input value={newUser.displayName} onChange={(e) => setNewUser({ ...newUser, displayName: e.target.value })} className="w-full" placeholder="陈明" />
          </div>
          <div>
            <FieldLabel>企业邮箱</FieldLabel>
            <Input value={newUser.email} onChange={(e) => setNewUser({ ...newUser, email: e.target.value })} className="w-full" placeholder="chen@ontology.local" />
          </div>
          <div>
            <FieldLabel>初始密码</FieldLabel>
            <Input type="password" value={newUser.password} onChange={(e) => setNewUser({ ...newUser, password: e.target.value })} className="w-full" />
          </div>
          <div>
            <FieldLabel>主所属部门</FieldLabel>
            <Select value={newUser.groupId} onChange={(e) => setNewUser({ ...newUser, groupId: e.target.value })} className="w-full">
              {groups.map((g) => <option key={g.id} value={g.id}>{g.path} ({g.clearance})</option>)}
            </Select>
          </div>
          <div>
            <FieldLabel>密级覆盖策略</FieldLabel>
            <Select value={newUser.clearance} onChange={(e) => setNewUser({ ...newUser, clearance: e.target.value })} className="w-full">
              <option value="">继承部门保密级别</option>
              {CLEARANCES.map((c) => <option key={c} value={c}>覆盖: {c}</option>)}
            </Select>
          </div>
        </div>
      </Modal>

      {/* Write OpenFGA Tuple Modal */}
      <Modal
        open={newTupleOpen}
        onClose={() => setNewTupleOpen(false)}
        title="写入 OpenFGA 关系元组"
        footer={
          <>
            <Button onClick={() => setNewTupleOpen(false)}>取消</Button>
            <Button
              variant="primary"
              onClick={async () => {
                try {
                  await iamRequest(session, "/fga/tuples", { method: "POST", body: { tuples: [newTuple] } });
                  toast("已写入 OpenFGA 关系元组", { tone: "success" });
                  setNewTupleOpen(false);
                  void loadAll();
                } catch (e) {
                  toast("写入失败", { tone: "danger", detail: (e as Error).message });
                }
              }}
            >
              立即写入
            </Button>
          </>
        }
      >
        <div className="flex flex-col gap-3">
          <div>
            <FieldLabel required>User (主体)</FieldLabel>
            <Input value={newTuple.user} onChange={(e) => setNewTuple({ ...newTuple, user: e.target.value })} className="w-full font-mono-num" />
          </div>
          <div>
            <FieldLabel required>Relation (关系)</FieldLabel>
            <Input value={newTuple.relation} onChange={(e) => setNewTuple({ ...newTuple, relation: e.target.value })} className="w-full font-mono-num" />
          </div>
          <div>
            <FieldLabel required>Object (目标对象)</FieldLabel>
            <Input value={newTuple.object} onChange={(e) => setNewTuple({ ...newTuple, object: e.target.value })} className="w-full font-mono-num" />
          </div>
        </div>
      </Modal>
    </div>
  );
}
