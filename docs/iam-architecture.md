# Unified Identity & Access Management Architecture (`iam-service`)

## 1. Overview & Design Principles

`ontology-go` includes a built-in, Casdoor-grade **Unified Identity & Access Management (IAM)** service (`cmd/iam-service`, default port `:8087`) backed by PostgreSQL (`iam.*`) and unified with **OpenFGA** as the single authorization engine (zero dual-engine split-brain).

- **Standard OIDC / OAuth 2.0 Identity Provider**: All core services (`oms`, `action-service`, `query-service`, `mcp-server`, `graphql-gateway`, `workbench-service`, `agent-service`) verify standard RS256/ES256 JWTs via `/.well-known/openid-configuration` and `/.well-known/jwks.json`.
- **Single Authorization Bedrock (Pure OpenFGA)**: Platform RBAC (Organizations, hierarchical Departments/Groups, Roles, Applications, Ontologies, Menus/Resources) and Domain ReBAC (Aircraft, Work Orders, Workbench Tasks, Knowledge Entries, Collaborators) coexist in one OpenFGA authorization model. `iam-service` acts as the audited configuration source of truth, automatically syncing tuples to OpenFGA and broadcasting `NOTIFY fga_tuples`.
- **Zero Per-Request RTT + `<1s` Revocation & Dynamic Clearance**: Access Tokens are short-lived JWTs (default 15 minutes) paired with rotating Refresh Tokens. Group/User sensitivity clearances and revoked JTIs/disabled accounts are pushed via PostgreSQL `LISTEN iam_events` + `GET /api/v1/iam/runtime-policy`, enabling instant cluster-wide enforcement with pure in-memory per-request verification.
- **Zero Hardcoded Secrets**: Signing private keys, TOTP secrets, and external IdP credentials are encrypted at rest in PostgreSQL using AES-256-GCM keyed by `ONTO_IAM_MASTER_KEY` (fail-closed in production; optional explicit `--dev-auto-key` / `ONTO_IAM_DEV_AUTO_KEY=true` for local development). Refresh tokens, PATs (`onto_pat_<prefix>_<secret>`), recovery codes, and client secrets are stored strictly as one-way hashes (SHA-256 / Argon2id).

## 2. Core Domain Model (`iam.*`)

| Entity | Table | Responsibility |
| :--- | :--- | :--- |
| Organization | `iam.organization` | Multi-tenant boundary, password policy, MFA policy, token TTLs, allowed ontologies, demo quick-login toggle |
| Group / Department | `iam.group` | Unlimited hierarchical department tree (`parent_id`, `path`), dynamic sensitivity `clearance`, recursive `group#member` in OpenFGA |
| User | `iam.user`, `iam.user_group` | Human/Service/Agent identities, Argon2id password hash, status (`ACTIVE\|DISABLED\|LOCKED`), TOTP MFA, brute-force lockout, custom `attributes` |
| Role | `iam.role`, `iam.role_assignment` | Named RBAC roles assignable to users or groups; synced to `role:<name>#assignee` in OpenFGA, see [Group and role names](#group-and-role-names) |
| Permission Grant | `iam.permission_grant` | Auditable platform grants (`organization`, `application`, `ontology`, `resource`) synced to OpenFGA |
| Application | `iam.application` | OAuth 2.0 / OIDC clients (`PUBLIC` SPA PKCE, `CONFIDENTIAL` M2M, `AGENT` delegation) |
| Signing Key | `iam.signing_key` | RS256/ES256 JWKS keypairs with `ACTIVE` + `VERIFY_ONLY` zero-downtime hot rotation |
| Session & Refresh | `iam.session` | Active SSO browser sessions, rotating refresh token families with reuse detection, impersonation tracking |
| PAT / API Key | `iam.personal_access_token` | Scoped, revocable `onto_pat_*` tokens for `ontoctl`, `onto-agent`, and CI pipelines |
| Revoked Token | `iam.revoked_token` | Short-lived JTI blacklist broadcasted via `NOTIFY iam_events` |
| Identity Provider | `iam.identity_provider`, `iam.user_identity` | External federation templates: Generic OIDC, GitHub OAuth2, WeCom/DingTalk/Feishu presets, LDAP/AD (`go-ldap/ldap/v3`), SCIM-lite HR sync |
| Audit Log | `iam.audit_log` | Immutable record of logins, MFA, token issuance/exchange, impersonations, and IAM/OpenFGA mutations |

## 3. Unified OpenFGA Authorization Model

Platform types coexisting with ontology domain types in OpenFGA (`schema 1.1`):

- `type user`: accounts of every kind, people, services and agents, as `user:<username>`, see [Account names](#account-names); also automations and applications that sign in as themselves, see "Grants to automations and applications" in [section 6](#6-account-safety-rules)
- `type service_account`: no longer used, only accepted so that versions up to 1.2.0 can run during an upgrade
- `type organization`: `admin`, `member` (computed union with `admin`)
- `type group`: `parent: [group]`, `member: [user, service_account, group#member]`
- `type role`: `assignee: [user, service_account, group#member]`
- `type application`: `org: [organization]`, `admin`, `access`
- `type ontology`: `org: [organization]`, `owner`, `editor`, `viewer`, `can_publish`, `can_approve_scenario`, `can_run_agent`
- `type resource`: `grant: [user, service_account, group#member, role#assignee]` (menus, buttons, admin workspaces, agent permission modes)

In single-store deployments, platform and domain types share the primary store so `group#member` applies everywhere with zero duplication. In multi-store deployments (`ONTO_FGA_STORES`), `iam-service` keeps the `group#member` tuples in every configured ontology store too.

### Account names

An account is `user:<username>` in OpenFGA, whatever its kind. Only a username that starts with `automate~`, `client~` or `user~` gets another name, `user:user~<username>`, because the first two are the names of automations and applications. Usernames are unique among all kinds, and services check permissions without knowing the kind. Grants to a service account, in `iam-service` or written directly, therefore name `user:<username>`; an authorization model of your own needs no other type for it. A service account has the relations granted to it directly, those of its groups and those of its roles, and loses them when it leaves the group or role.

Up to version 1.2.0 `iam-service` wrote the organization, groups and roles of service accounts as `service_account:<username>`, which no check asked for. When it starts, it writes them under the present name from its database, deletes the former tuples and records `fga.replace_service_account_tuples` in the audit log. It repeats this every 30 seconds until OpenFGA can be reached. Former tuples that it did not write itself, such as a relation to an ontology, have no effect. They stay, and the log names each one at every start until an administrator deletes it.

### Group and role names

Every organization names its groups and roles itself, so their names in OpenFGA include the organization: `group:org~acme~ops`, `role:org~acme~org_admin`. Those of the platform organization do not: `group:ops`, `role:org_admin`. Groups and roles with the same name in two organizations have no members or rights in common, in the shared store and in the stores of `ONTO_FGA_STORES`.

- **Tuples written by hand** have to use these names. `group:ops#member` is the group of the platform organization, whatever the object belongs to.
- **Templates in `authz.tuples`** use the plain name. `group:{{dept}}#member` means the group of the organization that the object belongs to.
- **Length**: OpenFGA takes names of up to 256 characters, including `group:org~<organization>~`. IAM refuses longer ones when a group or role is created or renamed, see "Names" below.

Up to version 1.2.0 the names had no organization, so equal ones shared their members and rights. At every start, `iam-service` writes the present names and then deletes the former tuples that come from its tables. It does so again 10 minutes later, because an older `iam-service` may still have been running. It tries every 30 seconds until every store can be reached; members keep their rights in a store that is not done yet. For each store, the first start also converts the tuples written by hand (`authz.iam_store` records this):

| Tuple | Becomes |
| --- | --- |
| Its object belongs to an organization that has the group or role (`aircraft:org~acme~B-1`, `organization:acme`) | that organization's |
| It makes an account a member or assignee, and the account's organization has the group or role | that organization's |
| Otherwise, only one organization has the group or role | that organization's |
| Otherwise | unchanged, so it only counts for the platform organization |

The audit log entry `fga.separate_organization_names` has the numbers and lists the unchanged ones under `unclear`; the log of `iam-service` names each one too. A tuple between a group and a role, or two groups, means the one organization that has both. Tuples that `fga-sync` derived from objects follow the first row, and `fga-sync` replaces the others in its next full sync.

### Changes and removals

`iam-service` derives its tuples from its own tables: organizations with their ontologies and applications, groups, roles, grants, and the accounts in them. After every change it compares them with `authz.iam_tuple`, the record of what it has written to which store, and writes or deletes the difference before it answers. Whoever loses a membership, role or grant loses the rights that came from it with the same request, also when a group or account is renamed or deleted, or an organization is offboarded.

- **Tuples written by hand** are not on record and are never deleted. A tuple that also follows from a group, role or grant belongs to `iam-service`, whoever wrote it first, and goes away with the membership. Rights granted by hand to `group:<name>#member` no longer reach the members once the group has another name. To put an account into a group of another organization, change its groups in `iam-service`: a membership written by hand under a former name is deleted at the next start if the account is in a group of that name in its own organization.
- **Disabled accounts** have no tuples, and get them back when they are enabled. An account that is locked after failed sign-ins keeps them.
- **Deleted users, groups and roles** take the roles, grants and markings given to them along, also those of other organizations. A new one with the same name or ID starts without rights.
- **Groups from a SCIM directory** get their name from the display name: letters and digits of any script in lower case, everything else as `_`. If another group has that name, or nothing is left of the display name, a hash of the display name is added. The name only changes when the display name does, so rights granted by hand, and a name that an administrator chose, survive all other updates.
- **Outages**: a change is saved even if OpenFGA cannot be reached. The request waits up to 10 seconds, the response then has the header `X-Onto-Authz-Pending: true`, and the audit log gets `fga.sync` with the outcome `FAILED`. Rights that were taken away can last until OpenFGA gets the change. `iam-service` tries again every 5 seconds, also after a restart, and records `fga.sync` as `SUCCESS` when it has caught up. Each failure counts in `onto_fga_sync_errors_total{stage="iam"}`, which the alert `OntologyFGASyncErrors` watches.
- **Every minute** `iam-service` compares its tables with the record again. This catches changes made past its API, or by a process that stopped in between.
- **Refused rights**: OpenFGA refuses a tuple with a relation or type that the authorization model does not have, or with a name from before names were checked (see "Names" below). The others are written nevertheless. The response to the change has the header `X-Onto-Authz-Refused: true`, the log and the audit log (`fga.sync`, outcome `FAILED`) name the refused right, again after a restart, and it counts as `stage="iam_refused"` until it is gone. After a change of the model, `POST /api/v1/iam/fga/sync` tries it again.
- **What OpenFGA lacks**: `GET /api/v1/iam/fga/tuples/outstanding` lists every difference between the tables and OpenFGA, and also works while OpenFGA cannot be reached. `REFUSED` rights come with the reason, `WAITING` ones are not written yet, and `REMOVAL_WAITING` ones may still work although they were taken away. The OpenFGA page of the console warns about them.
- **Full sync**: `POST /api/v1/iam/fga/sync` also writes the tuples that are on record already. Use it when an OpenFGA store has lost some. It fails with `FGA_SYNC_FAILED` unless OpenFGA has all of them afterwards.
- **Tuples from elsewhere**: `GET /api/v1/iam/fga/tuples/unrecorded` lists the tuples of the kinds above that `iam-service` did not write. They were written by hand, or are left over from removals up to version 1.2.0. Delete unwanted ones with `DELETE /api/v1/iam/fga/tuples`, which covers all stores. A deleted tuple that still follows from a group, role or grant comes back at once: change that instead.

### Names

OpenFGA cannot store every name: not `:`, `#`, spaces and control characters, not a name that is just `*`, no `*` in the names of groups and roles, and at most 512 bytes for a user (`user:<username>`, `group:<name>#member`) and 256 characters for an object, both with the type and, for groups and roles of other organizations than the platform one, with `org~<organization>~`. `iam-service` therefore refuses to create or rename accounts, groups, roles, applications (client ID), organizations (ID and ontologies) and grants with such a name (400 `NAME_NOT_ALLOWED`; `invalidValue` in SCIM). A new organization ID also has to follow stricter rules, because it becomes part of those names: up to 63 lowercase letters, digits, `-` and `_`, and a letter or digit first. The stores check this, so it holds for every way in. A person whose external identity has such a username cannot sign in for the first time; the audit log has the reason.

A directory sync saves the other entries and returns the ones it did not save as `refused`, so that one bad name does not keep somebody who leaves from being disabled. Names that versions up to 1.2.0 accepted stay, and whoever has one can be changed or disabled, but has no rights in OpenFGA. `PUT /api/v1/iam/users/{id}` accepts a new `username` for such an account only and ends its sessions; every other account keeps its name there.

## 4. Protocols & Endpoints (`:8087`)

- **OIDC / OAuth 2.0**:
  - `GET /.well-known/openid-configuration`, `GET /.well-known/jwks.json`
  - `GET /oauth/authorize` (Authorization Code + PKCE S256), `GET|POST /api/v1/iam/oauth/consent` (details and approval of one request, browser session only)
  - `POST /oauth/token` (`authorization_code`, `refresh_token`, `client_credentials`, `urn:ietf:params:oauth:grant-type:token-exchange` RFC 8693, `urn:ietf:params:oauth:grant-type:device_code` RFC 8628, `password`)
  - `POST /oauth/device_authorization` (RFC 8628)
  - `POST /oauth/revoke` (RFC 7009), `POST /oauth/introspect` (RFC 7662), `GET /oauth/userinfo`, `GET|POST /oauth/logout`
  - A client gets tokens only by the grant types listed in its `grant_types`; any other is refused with `unauthorized_client`.
  - Introspection needs a client with a secret or the platform service token. A client learns about tokens of its own organization; every other token is `{"active": false}`.
  - Revocation needs the client too, and revokes only tokens that were issued to it. A forged or expired token is ignored. Personal access tokens are revoked at `/account`.
- **Hosted SSO & Account UI** (`go:embed`):
  - `GET /login`, `GET /authorize`, `GET /device`, `GET /account`
  - Includes password + TOTP MFA verification, external IdP login buttons, policy-gated demo quick-login, personal password/MFA/PAT/session self-service
- **Federation & Sync**:
  - `GET /auth/federation/{providerId}/start`, `GET /auth/federation/{providerId}/callback`
  - `POST /api/v1/iam/providers/{providerId}/test`, `POST /api/v1/iam/providers/{providerId}/sync`
  - `POST /api/v1/iam/scim/sync` (SCIM-lite batch HR/org upsert)
  - A sign-in in progress is kept in `iam.federation_state` (hashed, single use, 10 minutes), so any replica can finish it.
- **IAM Management, Runtime Policy & OpenFGA Debugger**:
  - `GET /api/v1/iam/runtime-policy`, `POST /api/v1/iam/verify-pat` (dynamic clearances, active revocations, PAT verification; for platform services with `ONTO_IAM_SERVICE_TOKEN`, never for user tokens)
  - `POST /api/v1/iam/approval-token` (short-lived token of the requester of an approved request; same credential, see "Approved requests" below)
  - `POST /api/v1/iam/automation-token` (short-lived token of an automation; same credential, see "Automations" below)
  - `POST /api/v1/iam/check`, `GET /api/v1/iam/my-permissions`
  - `GET|POST|PUT|DELETE` CRUD for `/organizations`, `/groups`, `/users`, `/roles`, `/grants`, `/applications`, `/keys`, `/sessions`, `/pats`, `/providers`, `/audit-logs`
  - `POST /api/v1/iam/impersonate` (audited token issuance for administrators; for everyone only while demo login is on)
  - `GET /api/v1/iam/fga/model`, `GET|POST|DELETE /api/v1/iam/fga/tuples`, `GET /api/v1/iam/fga/tuples/unrecorded`, `GET /api/v1/iam/fga/tuples/outstanding`, `POST /api/v1/iam/fga/sync`, `POST /api/v1/iam/fga/debug`

## 5. First Start & Demonstration Data

`iam-service` and every service with `ONTO_IAM_URL` need the same `ONTO_IAM_SERVICE_TOKEN` (at least 32 random characters, from a Secret). It authenticates them on the policy endpoints; a service without it refuses to start, because it could not learn about revoked tokens.

A production deployment starts without any account. Set these once, from a Secret:

| Variable | Purpose |
| --- | --- |
| `ONTO_IAM_BOOTSTRAP_ADMIN` | Username of the first administrator |
| `ONTO_IAM_BOOTSTRAP_ADMIN_PASSWORD` | Its initial password; must meet the password policy |
| `ONTO_IAM_CONSOLE_URL` | Browser URL of the console, registered as its OAuth redirect on every start |

When no active administrator exists, `iam-service` creates the platform organization, the built-in roles, the `sys_admin`, `approvers` and `auditors` groups, the console and CLI clients, and that administrator. With an administrator present the account settings are ignored, so a restart never resets a password. Without the settings the service logs an error and nobody can sign in.

The address of the console may be set or changed later: every start adds it to the `ontology-console` client if it is missing, and leaves the other addresses and settings of that client alone. To remove an address that is no longer in use, send the client from `GET /api/v1/iam/applications` without it to `PUT /api/v1/iam/applications/ontology-console`. The request replaces the whole client, so keep all other fields.

Demonstration data is off by default and is for development only:

| Variable | Purpose |
| --- | --- |
| `ONTO_IAM_SEED_DEFAULTS=true` | Creates the demo organization, accounts, clients and grants |
| `ONTO_IAM_DEMO_PASSWORD` | Shared password of the demo accounts; required when seeding |
| `ONTO_IAM_DEMO_LOGIN=true` | Deployment switch for password-free login and identity switching |

Password-free login also needs `demoLoginEnabled` on the organization of the account. Either switch being off disables it. `docker-compose.dev.yaml` turns all of this on explicitly.

Earlier versions seeded the demo accounts by default. While seeding is off, `iam-service` logs every account and client that still accepts the published credentials; reset or disable them.

## 6. Account Safety Rules

- **Organizations**: administrators of the `default` organization administer every organization; administrators of any other organization only their own. Members see a directory of their own organization without login state, clearances or markings.
- **Working in another organization**: every service lets administrators of the platform choose the organization of a request with the `X-Org-Id` header. This takes the group `sys_admin` or the role `platform_admin` and an account of the `default` organization. Other organizations name their groups and roles themselves, so the same names give nothing outside them: the answer is 403 `CROSS_TENANT_FORBIDDEN`. Tokens of an external OIDC provider belong to the organization in their `org_id` or `org` claim; those of platform administrators need `default` there, or no such claim if `ONTO_OIDC_REQUIRE_ORG` is off. The same applies to `ONTO_OMS_TOKEN`, which background services use for every organization.
- **Writing OpenFGA tuples directly**: a tuple can grant anything in any organization, so `/api/v1/iam/fga/tuples` and the permission page of the workbench (`POST /api/workbench/admin/permissions`) are for administrators of the platform only. For the workbench these are the accounts of the `default` organization in the groups of `ONTO_WORKBENCH_ADMIN_GROUPS` (default `sys_admin`), also while they work in another organization. Administrators of other organizations grant permissions with `POST /api/v1/iam/grants`, which is limited to their organization.
- **Clearances and markings of groups**: they count in the organization of the group only. `GET /api/v1/iam/runtime-policy` names groups `<organization>:<group>`. It also lists the clearances of the `default` organization's groups without the organization, for services up to version 1.2.0.
- **Federated identities**: an external identity signs in to the account it is linked to, or to a new account when JIT provisioning is on. A matching username or email alone never links: the sign-in ends with `FEDERATION_LINK_REQUIRED`. The owner links it at `/account` after entering the local password again; an administrator uses `POST /api/v1/iam/providers/{id}/identities` with `userId` and the `externalSubject` from the denied `auth.federation` audit entry. Review existing links with `GET` on the same path and remove wrong ones with `DELETE ?externalSubject=`.
- **Second factor**: when an organization sets `mfaRequired`, password and directory logins without an authenticator must enroll first. OIDC providers are expected to enforce their own second factor. Turning MFA off needs the password and a current code.
- **Privilege elevation**: the requester can never approve their own JIT elevation.
- **Token scopes**: with the built-in IAM (`ONTO_IAM_URL`) every service requires `ontology:read`, and `ontology:write` for requests that change something; `agent:execute` replaces it inside the agent API only. IAM administration requires `iam:admin`, which only the console and the CLI may request. Scopes narrow a token, they never replace groups, OpenFGA, markings or Restricted Views. Browser sessions of the hosted pages are not limited. Tokens of an external OIDC provider (no `ONTO_IAM_URL`) carry no platform scopes and are not checked for them.
- **Application ontologies**: a token of an application with `allowedOntologies` works for these ontologies only, in every service (`ONTOLOGY_NOT_ALLOWED`). An empty list means all.
- **Agents**: the list of an agent application is what an administrator lets it use, and an empty list means none. A token exchange (RFC 8693) covers the ontologies that both the agent was granted and the subject token covers, and fails with `invalid_target` when there are none. Delegated tokens of other identity providers need the `allowed_ontologies` claim. Within these ontologies every object and action is checked with the permissions of the user in `sub`; the agent has none of its own. Changing the list takes effect with the next token (access tokens live 15 minutes by default).
- **Derived credentials**: a token exchange (RFC 8693), a personal access token or an approved device never gets a scope or an ontology that the token used to obtain it lacks.
- **Action approvals**: nobody decides a request they made, administrators and an agent acting for the requester included; this cannot be switched off. Whoever uses several identities votes once. A Scenario with a staged Action that needs approval opens one request with the stages of all such Actions when it is committed, and is written in the requester's name after the last approval.
- **Approved requests**: an approved Action, agent step or workflow node runs as its requester (for a workflow, whoever started the run), whose own token has often expired by then. The service asks `iam-service` for a token by naming the approval. `iam-service` looks the approval up itself, so a service cannot choose the person: the request must be approved, not yet carried out and decided within the last 15 minutes. The token lives 5 minutes, cannot be renewed, covers the ontology of the request only and has the requester's present groups and markings; a disabled account or an agent that lost its grant gets none. A workflow that an agent started for a person keeps the rights of that agent. Every token issued or refused is in the audit log as `auth.approval_token`. With an external identity provider there is no such token: the request stays `APPROVED` until the requester comes back and executes it, and a workflow run waits as `WAITING_FOR_REQUESTER` until the person who started it opens the workflow page of the console, where it goes on with their sign-in (a run that an agent started for them needs a click). No credential is kept for that. If the workflow has changed in the meantime, the run ends as failed.
- **Scheduled actions**: an Action with `scheduledAt` runs at that time and never before, also when it is approved earlier. `automate-service` then asks `iam-service` for its initiator in the same way and applies the Action with the rights that person has by then. If the account is disabled, or the rights are gone, the Action is not carried out (`REQUESTER_NOT_PERMITTED`, or the code of the check that failed) and the initiator is notified. While `iam-service` cannot be reached the Action is tried again; it ends as failed 24 hours after its time. Another replica takes over what a stopped one left unfinished after 5 minutes. Scheduling is refused where it could not work: with an external identity provider (`SCHEDULED_ACTIONS_NEED_IAM`) and without `automate-service` (`SCHEDULED_ACTIONS_DISABLED`).
- **Automations**: the action and function steps of an automation run as `automate:<name>`, a service without groups, roles, clearance or markings: it has the relations it was granted in OpenFGA and reads nothing marked or above the default clearance. For function steps `automate-service` obtains a token from `iam-service` that lives 5 minutes, only reads (`ontology:read`) and covers the ontology of the automation. Every token issued or refused is in the audit log as `auth.automation_token`. An external identity provider issues none, so function steps need the built-in IAM.
- **Grants to automations and applications**: neither has an account, so nothing is granted to them by default. In OpenFGA they are users with these names:

  | Actor | ID | Name in OpenFGA |
  | --- | --- | --- |
  | Automation | `automate:<name>` | `user:automate~<organization>~<name>`, in the default organization `user:automate~default~<name>` |
  | Application that signs in as itself (`client_credentials`) | `client:<client ID>` | `user:client~<client ID>` |

  A platform administrator grants them a relation, or the membership of a group, like any other user: `POST /api/v1/iam/fga/tuples` with `{"tuples": [{"user": "user:automate~acme~nightly", "relation": "engineer", "object": "base:SHA"}]}`. This writes to the primary store. An ontology with a store of its own (`ONTO_FGA_STORES`) only gets group memberships from there; write other relations to its store directly. Without the relation, protected objects are not found (`OBJECT_NOT_FOUND`), and an Action that needs a `permission` on an object the actor may view is refused with `PERMISSION_DENIED`.

  Automations with the same name in two ontologies of one organization share their grants when the ontologies share a store. Properties that `authz.tuples` refer to hold the ID, as `{{user.id}}` gives it, and the tuple gets the name. No account can get a username that starts with `automate:` or `client:` (`USERNAME_RESERVED`), because it would have the rights of that automation or application. An account whose username starts with `automate~`, `client~` or `user~` is `user:user~<username>`.
- **Client addresses**: `X-Forwarded-For` counts only as far as the proxies listed in `ONTO_IAM_TRUSTED_PROXIES` vouch for it. Without the setting the audit log has the address of the proxy.
- **Function edits**: an Action's `permission` covers its object parameters. Every other existing object that its function edits, links or unlinks must be visible to the caller, and for object types with an `authz` block the Action names the relation the caller needs under `function.editRelations` (e.g. `WorkOrder: can_update`). A protected type that is not listed there is refused with 403.
- **Function reads as a service account**: a function reads as the caller. An Action may name a service account and the properties its function reads as that account under `function.systemReader`. An administrator has to grant the account to the ontology first (`POST /api/v1/iam/service-principal-grants`, which can require a second administrator). The grant and the rights of the account are checked when the ontology is published and at every call. Reads use the OpenFGA relations of `user:<username>`, are recorded in `audit.read_log` with the caller, and fail the Action if the account cannot see all of what was asked for. See `runtimes/README.md`.
- **Event subscriptions**: an `eventSubscriptions` entry reads as the service account in its `principalId`, which needs the same grant to the ontology. The grant is checked when the ontology or a branch is published, before each batch of events and at every replay. Without it, events wait and dead letters stay `PENDING` until the account is granted; the events of an account that is not active are dropped.
