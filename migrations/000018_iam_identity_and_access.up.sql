-- Built-in Unified Identity & Access Management (IAM / OIDC / OpenFGA Governance)

CREATE SCHEMA IF NOT EXISTS iam;

CREATE TABLE IF NOT EXISTS iam.organization (
    id                  TEXT PRIMARY KEY,
    name                TEXT NOT NULL UNIQUE,
    display_name        TEXT NOT NULL,
    description         TEXT NOT NULL DEFAULT '',
    status              TEXT NOT NULL DEFAULT 'ACTIVE' CHECK (status IN ('ACTIVE', 'DISABLED')),
    password_policy     JSONB NOT NULL DEFAULT '{"minLength":8,"requireNumber":true,"maxFailedAttempts":5,"lockoutMinutes":15}'::jsonb,
    mfa_required        BOOLEAN NOT NULL DEFAULT FALSE,
    demo_login_enabled  BOOLEAN NOT NULL DEFAULT FALSE,
    access_token_ttl_s  INTEGER NOT NULL DEFAULT 900,
    refresh_token_ttl_s INTEGER NOT NULL DEFAULT 604800,
    allowed_ontologies  TEXT[] NOT NULL DEFAULT ARRAY[]::TEXT[],
    created_at          TIMESTAMPTZ NOT NULL DEFAULT now(),
    updated_at          TIMESTAMPTZ NOT NULL DEFAULT now()
);

CREATE TABLE IF NOT EXISTS iam.group (
    id           TEXT PRIMARY KEY,
    org_id       TEXT NOT NULL REFERENCES iam.organization(id) ON DELETE CASCADE,
    parent_id    TEXT REFERENCES iam.group(id) ON DELETE SET NULL,
    name         TEXT NOT NULL,
    display_name TEXT NOT NULL,
    path         TEXT NOT NULL,
    clearance    TEXT NOT NULL DEFAULT 'INTERNAL' CHECK (clearance IN ('PUBLIC', 'INTERNAL', 'CONFIDENTIAL', 'RESTRICTED')),
    description  TEXT NOT NULL DEFAULT '',
    external_id  TEXT NOT NULL DEFAULT '',
    created_at   TIMESTAMPTZ NOT NULL DEFAULT now(),
    updated_at   TIMESTAMPTZ NOT NULL DEFAULT now(),
    UNIQUE (org_id, name)
);
CREATE INDEX IF NOT EXISTS ix_iam_group_org_path ON iam.group (org_id, path);

CREATE TABLE IF NOT EXISTS iam.user (
    id                   TEXT PRIMARY KEY,
    org_id               TEXT NOT NULL REFERENCES iam.organization(id) ON DELETE CASCADE,
    username             TEXT NOT NULL UNIQUE,
    email                TEXT NOT NULL DEFAULT '',
    phone                TEXT NOT NULL DEFAULT '',
    display_name         TEXT NOT NULL,
    avatar_url           TEXT NOT NULL DEFAULT '',
    kind                 TEXT NOT NULL DEFAULT 'USER' CHECK (kind IN ('USER', 'SERVICE', 'AGENT')),
    status               TEXT NOT NULL DEFAULT 'ACTIVE' CHECK (status IN ('ACTIVE', 'DISABLED', 'LOCKED')),
    password_hash        TEXT NOT NULL DEFAULT '',
    primary_group_id     TEXT REFERENCES iam.group(id) ON DELETE SET NULL,
    clearance            TEXT NOT NULL DEFAULT '' CHECK (clearance IN ('', 'PUBLIC', 'INTERNAL', 'CONFIDENTIAL', 'RESTRICTED')),
    attributes           JSONB NOT NULL DEFAULT '{}'::jsonb,
    mfa_enabled          BOOLEAN NOT NULL DEFAULT FALSE,
    mfa_secret_enc       BYTEA,
    mfa_recovery_hashes  TEXT[] NOT NULL DEFAULT ARRAY[]::TEXT[],
    failed_login_count   INTEGER NOT NULL DEFAULT 0,
    locked_until         TIMESTAMPTZ,
    last_login_at        TIMESTAMPTZ,
    created_at           TIMESTAMPTZ NOT NULL DEFAULT now(),
    updated_at           TIMESTAMPTZ NOT NULL DEFAULT now()
);
CREATE INDEX IF NOT EXISTS ix_iam_user_org ON iam.user (org_id, status);
CREATE INDEX IF NOT EXISTS ix_iam_user_email ON iam.user (lower(email)) WHERE email <> '';

CREATE TABLE IF NOT EXISTS iam.user_group (
    user_id    TEXT NOT NULL REFERENCES iam.user(id) ON DELETE CASCADE,
    group_id   TEXT NOT NULL REFERENCES iam.group(id) ON DELETE CASCADE,
    created_at TIMESTAMPTZ NOT NULL DEFAULT now(),
    PRIMARY KEY (user_id, group_id)
);
CREATE INDEX IF NOT EXISTS ix_iam_user_group_group ON iam.user_group (group_id);

CREATE TABLE IF NOT EXISTS iam.role (
    id             TEXT PRIMARY KEY,
    org_id         TEXT NOT NULL REFERENCES iam.organization(id) ON DELETE CASCADE,
    name           TEXT NOT NULL,
    display_name   TEXT NOT NULL,
    description    TEXT NOT NULL DEFAULT '',
    system_builtin BOOLEAN NOT NULL DEFAULT FALSE,
    created_at     TIMESTAMPTZ NOT NULL DEFAULT now(),
    updated_at     TIMESTAMPTZ NOT NULL DEFAULT now(),
    UNIQUE (org_id, name)
);

CREATE TABLE IF NOT EXISTS iam.role_assignment (
    role_id      TEXT NOT NULL REFERENCES iam.role(id) ON DELETE CASCADE,
    subject_type TEXT NOT NULL CHECK (subject_type IN ('user', 'group')),
    subject_id   TEXT NOT NULL,
    created_at   TIMESTAMPTZ NOT NULL DEFAULT now(),
    PRIMARY KEY (role_id, subject_type, subject_id)
);
CREATE INDEX IF NOT EXISTS ix_iam_role_assignment_subject ON iam.role_assignment (subject_type, subject_id);

CREATE TABLE IF NOT EXISTS iam.permission_grant (
    id           TEXT PRIMARY KEY,
    org_id       TEXT NOT NULL REFERENCES iam.organization(id) ON DELETE CASCADE,
    subject_type TEXT NOT NULL CHECK (subject_type IN ('user', 'group', 'role')),
    subject_id   TEXT NOT NULL,
    object_type  TEXT NOT NULL CHECK (object_type IN ('organization', 'application', 'ontology', 'resource')),
    object_id    TEXT NOT NULL,
    relation     TEXT NOT NULL,
    created_by   TEXT NOT NULL DEFAULT 'system',
    created_at   TIMESTAMPTZ NOT NULL DEFAULT now(),
    UNIQUE (subject_type, subject_id, object_type, object_id, relation)
);
CREATE INDEX IF NOT EXISTS ix_iam_perm_grant_org ON iam.permission_grant (org_id, object_type, object_id);

CREATE TABLE IF NOT EXISTS iam.application (
    client_id           TEXT PRIMARY KEY,
    org_id              TEXT NOT NULL REFERENCES iam.organization(id) ON DELETE CASCADE,
    name                TEXT NOT NULL,
    display_name        TEXT NOT NULL,
    description         TEXT NOT NULL DEFAULT '',
    client_type         TEXT NOT NULL DEFAULT 'PUBLIC' CHECK (client_type IN ('PUBLIC', 'CONFIDENTIAL', 'AGENT')),
    client_secret_hash  TEXT NOT NULL DEFAULT '',
    redirect_uris       TEXT[] NOT NULL DEFAULT ARRAY[]::TEXT[],
    post_logout_uris    TEXT[] NOT NULL DEFAULT ARRAY[]::TEXT[],
    grant_types         TEXT[] NOT NULL DEFAULT ARRAY['authorization_code', 'refresh_token']::TEXT[],
    allowed_scopes      TEXT[] NOT NULL DEFAULT ARRAY['openid', 'profile', 'email', 'groups', 'offline_access', 'ontology:read', 'ontology:write']::TEXT[],
    allowed_ontologies  TEXT[] NOT NULL DEFAULT ARRAY[]::TEXT[],
    homepage_url        TEXT NOT NULL DEFAULT '',
    require_pkce        BOOLEAN NOT NULL DEFAULT TRUE,
    require_consent     BOOLEAN NOT NULL DEFAULT FALSE,
    access_token_ttl_s  INTEGER NOT NULL DEFAULT 900,
    refresh_token_ttl_s INTEGER NOT NULL DEFAULT 604800,
    enabled             BOOLEAN NOT NULL DEFAULT TRUE,
    created_at          TIMESTAMPTZ NOT NULL DEFAULT now(),
    updated_at          TIMESTAMPTZ NOT NULL DEFAULT now()
);

CREATE TABLE IF NOT EXISTS iam.signing_key (
    kid             TEXT PRIMARY KEY,
    alg             TEXT NOT NULL CHECK (alg IN ('RS256', 'ES256')),
    status          TEXT NOT NULL CHECK (status IN ('ACTIVE', 'VERIFY_ONLY', 'RETIRED')),
    public_jwk      JSONB NOT NULL,
    private_pem_enc BYTEA NOT NULL,
    created_at      TIMESTAMPTZ NOT NULL DEFAULT now(),
    rotated_at      TIMESTAMPTZ
);
CREATE INDEX IF NOT EXISTS ix_iam_signing_key_status ON iam.signing_key (status, created_at DESC);

CREATE TABLE IF NOT EXISTS iam.auth_code (
    code                  TEXT PRIMARY KEY,
    client_id             TEXT NOT NULL REFERENCES iam.application(client_id) ON DELETE CASCADE,
    user_id               TEXT NOT NULL REFERENCES iam.user(id) ON DELETE CASCADE,
    redirect_uri          TEXT NOT NULL,
    scopes                TEXT[] NOT NULL DEFAULT ARRAY[]::TEXT[],
    nonce                 TEXT NOT NULL DEFAULT '',
    code_challenge        TEXT NOT NULL DEFAULT '',
    code_challenge_method TEXT NOT NULL DEFAULT '',
    expires_at            TIMESTAMPTZ NOT NULL,
    used_at               TIMESTAMPTZ,
    created_at            TIMESTAMPTZ NOT NULL DEFAULT now()
);
CREATE INDEX IF NOT EXISTS ix_iam_auth_code_exp ON iam.auth_code (expires_at);

CREATE TABLE IF NOT EXISTS iam.device_code (
    device_code TEXT PRIMARY KEY,
    user_code   TEXT NOT NULL UNIQUE,
    client_id   TEXT NOT NULL REFERENCES iam.application(client_id) ON DELETE CASCADE,
    scopes      TEXT[] NOT NULL DEFAULT ARRAY[]::TEXT[],
    status      TEXT NOT NULL DEFAULT 'PENDING' CHECK (status IN ('PENDING', 'APPROVED', 'DENIED', 'CONSUMED')),
    user_id     TEXT REFERENCES iam.user(id) ON DELETE CASCADE,
    interval_s  INTEGER NOT NULL DEFAULT 3,
    expires_at  TIMESTAMPTZ NOT NULL,
    created_at  TIMESTAMPTZ NOT NULL DEFAULT now()
);
CREATE INDEX IF NOT EXISTS ix_iam_device_code_exp ON iam.device_code (expires_at);

CREATE TABLE IF NOT EXISTS iam.session (
    id                 TEXT PRIMARY KEY,
    user_id            TEXT NOT NULL REFERENCES iam.user(id) ON DELETE CASCADE,
    org_id             TEXT NOT NULL REFERENCES iam.organization(id) ON DELETE CASCADE,
    client_id          TEXT NOT NULL DEFAULT '',
    refresh_token_hash TEXT NOT NULL DEFAULT '',
    token_family_id    TEXT NOT NULL DEFAULT '',
    scopes             TEXT[] NOT NULL DEFAULT ARRAY[]::TEXT[],
    impersonator_id    TEXT NOT NULL DEFAULT '',
    user_agent         TEXT NOT NULL DEFAULT '',
    ip_addr            TEXT NOT NULL DEFAULT '',
    expires_at         TIMESTAMPTZ NOT NULL,
    revoked_at         TIMESTAMPTZ,
    created_at         TIMESTAMPTZ NOT NULL DEFAULT now(),
    last_seen_at       TIMESTAMPTZ NOT NULL DEFAULT now()
);
CREATE INDEX IF NOT EXISTS ix_iam_session_user ON iam.session (user_id, revoked_at, expires_at DESC);
CREATE INDEX IF NOT EXISTS ix_iam_session_refresh ON iam.session (refresh_token_hash) WHERE refresh_token_hash <> '';

CREATE TABLE IF NOT EXISTS iam.personal_access_token (
    id           TEXT PRIMARY KEY,
    user_id      TEXT NOT NULL REFERENCES iam.user(id) ON DELETE CASCADE,
    org_id       TEXT NOT NULL REFERENCES iam.organization(id) ON DELETE CASCADE,
    name         TEXT NOT NULL,
    prefix       TEXT NOT NULL,
    token_hash   TEXT NOT NULL UNIQUE,
    scopes       TEXT[] NOT NULL DEFAULT ARRAY['ontology:read', 'ontology:write']::TEXT[],
    expires_at   TIMESTAMPTZ,
    last_used_at TIMESTAMPTZ,
    revoked_at   TIMESTAMPTZ,
    created_at   TIMESTAMPTZ NOT NULL DEFAULT now()
);
CREATE INDEX IF NOT EXISTS ix_iam_pat_user ON iam.personal_access_token (user_id, created_at DESC);

CREATE TABLE IF NOT EXISTS iam.revoked_token (
    jti        TEXT PRIMARY KEY,
    user_id    TEXT NOT NULL DEFAULT '',
    reason     TEXT NOT NULL DEFAULT '',
    expires_at TIMESTAMPTZ NOT NULL,
    revoked_at TIMESTAMPTZ NOT NULL DEFAULT now()
);
CREATE INDEX IF NOT EXISTS ix_iam_revoked_token_exp ON iam.revoked_token (expires_at);

CREATE TABLE IF NOT EXISTS iam.identity_provider (
    id               TEXT PRIMARY KEY,
    org_id           TEXT NOT NULL REFERENCES iam.organization(id) ON DELETE CASCADE,
    name             TEXT NOT NULL,
    display_name     TEXT NOT NULL,
    provider_type    TEXT NOT NULL CHECK (provider_type IN ('OIDC', 'GITHUB', 'WECOM', 'DINGTALK', 'FEISHU', 'LDAP')),
    enabled          BOOLEAN NOT NULL DEFAULT TRUE,
    config           JSONB NOT NULL DEFAULT '{}'::jsonb,
    secret_enc       BYTEA,
    claim_mapping    JSONB NOT NULL DEFAULT '{"username":"preferred_username","email":"email","displayName":"name","groups":"groups"}'::jsonb,
    jit_enabled      BOOLEAN NOT NULL DEFAULT TRUE,
    default_group_id TEXT REFERENCES iam.group(id) ON DELETE SET NULL,
    created_at       TIMESTAMPTZ NOT NULL DEFAULT now(),
    updated_at       TIMESTAMPTZ NOT NULL DEFAULT now(),
    UNIQUE (org_id, name)
);

CREATE TABLE IF NOT EXISTS iam.user_identity (
    provider_id      TEXT NOT NULL REFERENCES iam.identity_provider(id) ON DELETE CASCADE,
    external_subject TEXT NOT NULL,
    user_id          TEXT NOT NULL REFERENCES iam.user(id) ON DELETE CASCADE,
    raw_profile      JSONB NOT NULL DEFAULT '{}'::jsonb,
    linked_at        TIMESTAMPTZ NOT NULL DEFAULT now(),
    PRIMARY KEY (provider_id, external_subject)
);

CREATE TABLE IF NOT EXISTS iam.audit_log (
    id          BIGSERIAL PRIMARY KEY,
    org_id      TEXT NOT NULL DEFAULT '',
    actor_id    TEXT NOT NULL DEFAULT '',
    action      TEXT NOT NULL,
    target_type TEXT NOT NULL DEFAULT '',
    target_id   TEXT NOT NULL DEFAULT '',
    outcome     TEXT NOT NULL DEFAULT 'SUCCESS' CHECK (outcome IN ('SUCCESS', 'DENIED', 'FAILED')),
    ip_addr     TEXT NOT NULL DEFAULT '',
    user_agent  TEXT NOT NULL DEFAULT '',
    detail      JSONB NOT NULL DEFAULT '{}'::jsonb,
    created_at  TIMESTAMPTZ NOT NULL DEFAULT now()
);
CREATE INDEX IF NOT EXISTS ix_iam_audit_log_time ON iam.audit_log (created_at DESC);
CREATE INDEX IF NOT EXISTS ix_iam_audit_log_actor ON iam.audit_log (actor_id, created_at DESC);
