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
| Role | `iam.role`, `iam.role_assignment` | Named RBAC roles assignable to users or groups; synced to `role:<id>#assignee` in OpenFGA |
| Permission Grant | `iam.permission_grant` | Auditable platform grants (`organization`, `application`, `ontology`, `resource`) synced atomically to OpenFGA |
| Application | `iam.application` | OAuth 2.0 / OIDC clients (`PUBLIC` SPA PKCE, `CONFIDENTIAL` M2M, `AGENT` delegation) |
| Signing Key | `iam.signing_key` | RS256/ES256 JWKS keypairs with `ACTIVE` + `VERIFY_ONLY` zero-downtime hot rotation |
| Session & Refresh | `iam.session` | Active SSO browser sessions, rotating refresh token families with reuse detection, impersonation tracking |
| PAT / API Key | `iam.personal_access_token` | Scoped, revocable `onto_pat_*` tokens for `ontoctl`, `onto-agent`, and CI pipelines |
| Revoked Token | `iam.revoked_token` | Short-lived JTI blacklist broadcasted via `NOTIFY iam_events` |
| Identity Provider | `iam.identity_provider`, `iam.user_identity` | External federation templates: Generic OIDC, GitHub OAuth2, WeCom/DingTalk/Feishu presets, LDAP/AD (`go-ldap/ldap/v3`), SCIM-lite HR sync |
| Audit Log | `iam.audit_log` | Immutable record of logins, MFA, token issuance/exchange, impersonations, and IAM/OpenFGA mutations |

## 3. Unified OpenFGA Authorization Model

Platform types coexisting with ontology domain types in OpenFGA (`schema 1.1`):

- `type user` / `type service_account`
- `type organization`: `admin`, `member` (computed union with `admin`)
- `type group`: `parent: [group]`, `member: [user, service_account, group#member]`
- `type role`: `assignee: [user, service_account, group#member]`
- `type application`: `org: [organization]`, `admin`, `access`
- `type ontology`: `org: [organization]`, `owner`, `editor`, `viewer`, `can_publish`, `can_approve_scenario`, `can_run_agent`
- `type resource`: `grant: [user, service_account, group#member, role#assignee]` (menus, buttons, admin workspaces, agent permission modes)

In single-store deployments, platform and domain types share the primary store so `group#member` applies everywhere with zero duplication. In multi-store deployments (`ONTO_FGA_STORES`), `iam-service` automatically mirrors `group#member` tuples into every configured ontology store.

## 4. Protocols & Endpoints (`:8087`)

- **OIDC / OAuth 2.0**:
  - `GET /.well-known/openid-configuration`, `GET /.well-known/jwks.json`
  - `GET /oauth/authorize`, `POST /oauth/authorize/decision` (Authorization Code + PKCE S256)
  - `POST /oauth/token` (`authorization_code`, `refresh_token`, `client_credentials`, `urn:ietf:params:oauth:grant-type:token-exchange` RFC 8693, `urn:ietf:params:oauth:grant-type:device_code` RFC 8628, `password`)
  - `POST /oauth/device_authorization` (RFC 8628)
  - `POST /oauth/revoke` (RFC 7009), `POST /oauth/introspect` (RFC 7662), `GET /oauth/userinfo`, `GET|POST /oauth/logout`
- **Hosted SSO & Account UI** (`go:embed`):
  - `GET /login`, `GET /authorize`, `GET /device`, `GET /account`
  - Includes password + TOTP MFA verification, external IdP login buttons, policy-gated demo quick-login, personal password/MFA/PAT/session self-service
- **Federation & Sync**:
  - `GET /auth/federation/{providerId}/start`, `GET /auth/federation/{providerId}/callback`
  - `POST /api/v1/iam/providers/{providerId}/test`, `POST /api/v1/iam/providers/{providerId}/sync`
  - `POST /api/v1/iam/scim/sync` (SCIM-lite batch HR/org upsert)
- **IAM Management, Runtime Policy & OpenFGA Debugger**:
  - `GET /api/v1/iam/runtime-policy` (dynamic clearances + active revocations + PAT verification)
  - `POST /api/v1/iam/check`, `GET /api/v1/iam/my-permissions`
  - `GET|POST|PUT|DELETE` CRUD for `/organizations`, `/groups`, `/users`, `/roles`, `/grants`, `/applications`, `/keys`, `/sessions`, `/pats`, `/providers`, `/audit-logs`
  - `POST /api/v1/iam/impersonate` (audited `sys_admin` or demo-mode token issuance)
  - `GET /api/v1/iam/fga/model`, `GET|POST|DELETE /api/v1/iam/fga/tuples`, `POST /api/v1/iam/fga/debug`
