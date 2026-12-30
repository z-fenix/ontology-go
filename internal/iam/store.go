package iam

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/acme/ontology/internal/audit"
	ontocrypto "github.com/acme/ontology/internal/crypto"
	"github.com/acme/ontology/internal/tenant"
)

// ErrNotFound is returned when a requested IAM entity does not exist.
var ErrNotFound = errors.New("not found")

// Store persists all IAM entities, OIDC codes, sessions, PATs, revocations, IdPs, and audit logs.
//
// Whatever creates or renames something returns ErrNameNotAllowed for a name that OpenFGA cannot store, and UpsertUser
// also ErrUsernameReserved.
type Store interface {
	// Organizations
	ListOrganizations(ctx context.Context) ([]Organization, error)
	GetOrganization(ctx context.Context, id string) (*Organization, error)
	UpsertOrganization(ctx context.Context, o *Organization) error
	DeleteOrganization(ctx context.Context, id string) error

	// Groups (tree)
	ListGroups(ctx context.Context, orgID string) ([]Group, error)
	GetGroup(ctx context.Context, id string) (*Group, error)
	GetGroupByName(ctx context.Context, orgID, name string) (*Group, error)
	GetGroupByExternalID(ctx context.Context, orgID, externalID string) (*Group, error)
	UpsertGroup(ctx context.Context, g *Group) error
	DeleteGroup(ctx context.Context, id string) error
	ListGroupMembers(ctx context.Context, groupID string) ([]User, error)
	SetGroupMembers(ctx context.Context, groupID string, userIDs []string) error

	// Users & Group Memberships
	ListUsers(ctx context.Context, orgID string) ([]User, error)
	GetUser(ctx context.Context, id string) (*User, error)
	GetUserByUsername(ctx context.Context, username string) (*User, error)
	GetUserByExternalID(ctx context.Context, orgID, externalID string) (*User, error)
	UpsertUser(ctx context.Context, u *User) error
	DeleteUser(ctx context.Context, id string) error
	SetUserGroups(ctx context.Context, userID string, groupIDs []string) error
	GetUserGroups(ctx context.Context, userID string) ([]Group, error)
	ListAllUserGroups(ctx context.Context) (map[string][]string, error) // userID -> groupIDs

	// Roles & Assignments
	ListRoles(ctx context.Context, orgID string) ([]Role, error)
	GetRole(ctx context.Context, id string) (*Role, error)
	UpsertRole(ctx context.Context, r *Role) error
	DeleteRole(ctx context.Context, id string) error
	ListRoleAssignments(ctx context.Context, roleID string) ([]RoleAssignment, error)
	AddRoleAssignment(ctx context.Context, a RoleAssignment) error
	RemoveRoleAssignment(ctx context.Context, roleID, subjectType, subjectID string) error
	ListRolesForUser(ctx context.Context, userID string, groupIDs []string) ([]Role, error)

	// Permission Grants (auditable mirror of platform OpenFGA tuples)
	ListPermissionGrants(ctx context.Context, orgID string) ([]PermissionGrant, error)
	CreatePermissionGrant(ctx context.Context, g *PermissionGrant) error
	DeletePermissionGrant(ctx context.Context, id string) (*PermissionGrant, error)

	// Multi-dimensional Markings (CBAC)
	ListMarkings(ctx context.Context, orgID string) ([]Marking, error)
	GetMarking(ctx context.Context, id string) (*Marking, error)
	UpsertMarking(ctx context.Context, m *Marking) error
	DeleteMarking(ctx context.Context, id string) error
	ListMarkingAssignments(ctx context.Context, orgID, markingID string) ([]MarkingAssignment, error)
	AddMarkingAssignment(ctx context.Context, a MarkingAssignment) error
	RemoveMarkingAssignment(ctx context.Context, markingID, subjectType, subjectID string) error
	ListMarkingsForPrincipal(ctx context.Context, orgID, userID string, groupIDs []string) ([]string, error)

	// Applications (OAuth2/OIDC Clients)
	ListApplications(ctx context.Context, orgID string) ([]Application, error)
	GetApplication(ctx context.Context, clientID string) (*Application, error)
	UpsertApplication(ctx context.Context, app *Application) error
	DeleteApplication(ctx context.Context, clientID string) error

	// Signing Keys
	ListSigningKeys(ctx context.Context) ([]SigningKey, error)
	CreateSigningKey(ctx context.Context, sk *SigningKey) error
	UpdateSigningKeyStatus(ctx context.Context, kid, status string, rotatedAt *time.Time) error

	// OAuth2 Codes & Device Flow
	CreateAuthCode(ctx context.Context, ac *AuthCode) error
	ConsumeAuthCode(ctx context.Context, code string) (*AuthCode, error)
	CreateDeviceCode(ctx context.Context, dc *DeviceCode) error
	GetDeviceCode(ctx context.Context, deviceCode string) (*DeviceCode, error)
	GetDeviceCodeByUserCode(ctx context.Context, userCode string) (*DeviceCode, error)
	UpdateDeviceCode(ctx context.Context, dc *DeviceCode) error

	// Sign-ins at external identity providers. Consuming a state removes it; ErrNotFound if it is unknown or expired.
	CreateFederationState(ctx context.Context, st *FederationState) error
	ConsumeFederationState(ctx context.Context, state string) (*FederationState, error)

	// Sessions & Refresh Tokens
	CreateSession(ctx context.Context, s *Session) error
	GetSession(ctx context.Context, id string) (*Session, error)
	GetSessionByRefreshHash(ctx context.Context, hash string) (*Session, error)
	ListSessions(ctx context.Context, userID string, activeOnly bool) ([]Session, error)
	UpdateSessionRefresh(ctx context.Context, id, newRefreshHash string, expiresAt time.Time) error
	RevokeSession(ctx context.Context, id string) error
	RevokeSessionFamily(ctx context.Context, familyID string) error
	RevokeAllUserSessions(ctx context.Context, userID string) error

	// Personal Access Tokens (PAT)
	CreatePAT(ctx context.Context, pat *PersonalAccessToken) error
	ListPATs(ctx context.Context, userID string) ([]PersonalAccessToken, error)
	GetPATByHash(ctx context.Context, hash string) (*PersonalAccessToken, error)
	TouchPAT(ctx context.Context, id string) error
	RevokePAT(ctx context.Context, id string) error

	// Revoked JTIs
	AddRevokedToken(ctx context.Context, rt RevokedToken) error
	ListActiveRevokedTokens(ctx context.Context) ([]RevokedToken, error)

	// External Identity Providers & Federated User Links
	ListIdentityProviders(ctx context.Context, orgID string) ([]IdentityProvider, error)
	GetIdentityProvider(ctx context.Context, id string) (*IdentityProvider, error)
	UpsertIdentityProvider(ctx context.Context, idp *IdentityProvider) error
	DeleteIdentityProvider(ctx context.Context, id string) error
	FindUserIdentity(ctx context.Context, providerID, externalSubject string) (*UserIdentity, error)
	UpsertUserIdentity(ctx context.Context, ui *UserIdentity) error
	// ListUserIdentities filters by provider and user; an empty value matches all.
	ListUserIdentities(ctx context.Context, providerID, userID string) ([]UserIdentity, error)
	DeleteUserIdentity(ctx context.Context, providerID, externalSubject string) error

	// SCIM 2.0 Bearer Tokens (tenant-locked with strict RLS)
	ListSCIMTokens(ctx context.Context, orgID string) ([]SCIMToken, error)
	CreateSCIMToken(ctx context.Context, tok *SCIMToken) error
	GetSCIMTokenByHash(ctx context.Context, hash string) (*SCIMToken, error)
	TouchSCIMToken(ctx context.Context, orgID, id string) error
	RevokeSCIMToken(ctx context.Context, orgID, id string) error

	// SAML 2.0 Assertion Anti-Replay (strict tenant RLS)
	ConsumeSAMLAssertion(ctx context.Context, orgID, providerID, assertionID, subject string, expiresAt time.Time) (bool, error)

	// Multi-Tenant Quotas, Live Metering & Organization Lifecycle (strict tenant RLS)
	GetOrganizationQuota(ctx context.Context, orgID string) (*OrganizationQuota, error)
	ListOrganizationQuotas(ctx context.Context) ([]OrganizationQuota, error)
	UpsertOrganizationQuota(ctx context.Context, q *OrganizationQuota) error
	InsertOrganizationLifecycleReceipt(ctx context.Context, r *OrganizationLifecycleReceipt) error
	ListOrganizationLifecycleReceipts(ctx context.Context, orgID string, limit int) ([]OrganizationLifecycleReceipt, error)
	RevokeOrganizationSessionsAndPATs(ctx context.Context, orgID string) (sessions int, pats int, err error)
	MeasureOrganizationUsage(ctx context.Context, orgID string) (*OrganizationUsage, error)
	// CountOrganizationUsers counts the users of an organization who are not erased.
	CountOrganizationUsers(ctx context.Context, orgID string) (int64, error)
	EraseOrganizationData(ctx context.Context, orgID string) OrganizationErasure

	// Audit Logs
	InsertAuditLog(ctx context.Context, l *AuditLog) error
	ListAuditLogs(ctx context.Context, orgID string, limit int, actorID, action string) ([]AuditLog, error)

	// Notification helper
	Notify(ctx context.Context, channel, payload string) error
}

// PGStore implements Store on PostgreSQL (`iam.*`).
type PGStore struct {
	Pool *pgxpool.Pool
}

// NewPGStore returns a PostgreSQL-backed Store.
func NewPGStore(pool *pgxpool.Pool) *PGStore {
	return &PGStore{Pool: pool}
}

func (s *PGStore) Notify(ctx context.Context, channel, payload string) error {
	if s.Pool == nil {
		return nil
	}
	_, err := s.Pool.Exec(ctx, "SELECT pg_notify($1, $2)", channel, payload)
	return err
}

// ---------- Organizations ----------

func (s *PGStore) ListOrganizations(ctx context.Context) ([]Organization, error) {
	rows, err := s.Pool.Query(ctx, `
		SELECT id, name, display_name, description, status, password_policy, mfa_required, demo_login_enabled,
		       access_token_ttl_s, refresh_token_ttl_s, allowed_ontologies,
		       suspended_at, suspended_reason, offboarded_at, created_at, updated_at
		FROM iam.organization ORDER BY created_at ASC`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []Organization
	for rows.Next() {
		o, err := scanOrg(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, *o)
	}
	return out, rows.Err()
}

func (s *PGStore) GetOrganization(ctx context.Context, id string) (*Organization, error) {
	row := s.Pool.QueryRow(ctx, `
		SELECT id, name, display_name, description, status, password_policy, mfa_required, demo_login_enabled,
		       access_token_ttl_s, refresh_token_ttl_s, allowed_ontologies,
		       suspended_at, suspended_reason, offboarded_at, created_at, updated_at
		FROM iam.organization WHERE id=$1 OR name=$1 LIMIT 1`, id)
	o, err := scanOrg(row)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, ErrNotFound
	}
	return o, err
}

func scanOrg(r pgx.Row) (*Organization, error) {
	var o Organization
	var polRaw []byte
	err := r.Scan(&o.ID, &o.Name, &o.DisplayName, &o.Description, &o.Status, &polRaw,
		&o.MFARequired, &o.DemoLoginEnabled, &o.AccessTokenTTLS, &o.RefreshTokenTTLS,
		&o.AllowedOntologies, &o.SuspendedAt, &o.SuspendedReason, &o.OffboardedAt, &o.CreatedAt, &o.UpdatedAt)
	if err != nil {
		return nil, err
	}
	o.PasswordPolicy = DefaultPasswordPolicy()
	if len(polRaw) > 0 {
		_ = json.Unmarshal(polRaw, &o.PasswordPolicy)
	}
	if o.AllowedOntologies == nil {
		o.AllowedOntologies = []string{}
	}
	return &o, nil
}

func (s *PGStore) UpsertOrganization(ctx context.Context, o *Organization) error {
	if err := checkAgainstStored(func(cur *Organization) error { return checkOrganization(o, cur) },
		func() (*Organization, error) { return s.GetOrganization(ctx, o.ID) }); err != nil {
		return err
	}
	polRaw, _ := json.Marshal(o.PasswordPolicy)
	if o.AllowedOntologies == nil {
		o.AllowedOntologies = []string{}
	}
	if o.Status == "" {
		o.Status = OrgStatusActive
	}
	if o.AccessTokenTTLS <= 0 {
		o.AccessTokenTTLS = 900
	}
	if o.RefreshTokenTTLS <= 0 {
		o.RefreshTokenTTLS = 604800
	}
	_, err := s.Pool.Exec(ctx, `
		INSERT INTO iam.organization (id, name, display_name, description, status, password_policy, mfa_required,
			demo_login_enabled, access_token_ttl_s, refresh_token_ttl_s, allowed_ontologies,
			suspended_at, suspended_reason, offboarded_at, updated_at)
		VALUES ($1,$2,$3,$4,$5,$6,$7,$8,$9,$10,$11,$12,$13,$14,now())
		ON CONFLICT (id) DO UPDATE SET
			name=EXCLUDED.name, display_name=EXCLUDED.display_name, description=EXCLUDED.description,
			status=EXCLUDED.status, password_policy=EXCLUDED.password_policy, mfa_required=EXCLUDED.mfa_required,
			demo_login_enabled=EXCLUDED.demo_login_enabled, access_token_ttl_s=EXCLUDED.access_token_ttl_s,
			refresh_token_ttl_s=EXCLUDED.refresh_token_ttl_s, allowed_ontologies=EXCLUDED.allowed_ontologies,
			suspended_at=EXCLUDED.suspended_at, suspended_reason=EXCLUDED.suspended_reason,
			offboarded_at=EXCLUDED.offboarded_at, updated_at=now()`,
		o.ID, o.Name, o.DisplayName, o.Description, o.Status, polRaw, o.MFARequired, o.DemoLoginEnabled,
		o.AccessTokenTTLS, o.RefreshTokenTTLS, o.AllowedOntologies,
		o.SuspendedAt, o.SuspendedReason, o.OffboardedAt)
	return err
}

func (s *PGStore) DeleteOrganization(ctx context.Context, id string) error {
	return pgx.BeginFunc(ctx, s.Pool, func(tx pgx.Tx) error {
		if _, err := eraseRoleAssignments(ctx, tx, id); err != nil {
			return err
		}
		if _, err := eraseMarkingAssignments(ctx, tx, id); err != nil {
			return err
		}
		if _, err := eraseGrants(ctx, tx, id); err != nil {
			return err
		}
		ct, err := tx.Exec(ctx, `DELETE FROM iam.organization WHERE id=$1`, id)
		if err == nil && ct.RowsAffected() == 0 {
			err = ErrNotFound
		}
		return err
	})
}

// deleteSubject deletes a user, group or role with sql, and the roles, grants and markings given to it. These have no
// foreign key, and the next one with the same ID would have them.
func (s *PGStore) deleteSubject(ctx context.Context, subjectType, id, sql string) error {
	return pgx.BeginFunc(ctx, s.Pool, func(tx pgx.Tx) error {
		ct, err := tx.Exec(ctx, sql, id)
		if err != nil {
			return err
		}
		if ct.RowsAffected() == 0 {
			return ErrNotFound
		}
		if _, err := tx.Exec(ctx, `DELETE FROM iam.role_assignment WHERE subject_type=$1 AND subject_id=$2`, subjectType, id); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `DELETE FROM iam.permission_grant WHERE subject_type=$1 AND subject_id=$2`, subjectType, id); err != nil {
			return err
		}
		_, err = tx.Exec(ctx, `DELETE FROM iam.principal_marking WHERE subject_type=$1 AND subject_id=$2`, subjectType, id)
		return err
	})
}

// ---------- Groups ----------

func (s *PGStore) ListGroups(ctx context.Context, orgID string) ([]Group, error) {
	q := `
		SELECT g.id, g.org_id, COALESCE(g.parent_id,''), g.name, g.display_name, g.path, g.clearance,
		       g.description, g.external_id, COUNT(ug.user_id)::int, g.created_at, g.updated_at
		FROM iam.group g
		LEFT JOIN iam.user_group ug ON ug.group_id = g.id`
	var args []any
	if orgID != "" {
		q += ` WHERE g.org_id=$1`
		args = append(args, orgID)
	}
	q += ` GROUP BY g.id ORDER BY g.path ASC, g.name ASC`
	rows, err := s.Pool.Query(ctx, q, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []Group
	for rows.Next() {
		var g Group
		if err := rows.Scan(&g.ID, &g.OrgID, &g.ParentID, &g.Name, &g.DisplayName, &g.Path,
			&g.Clearance, &g.Description, &g.ExternalID, &g.MemberCount, &g.CreatedAt, &g.UpdatedAt); err != nil {
			return nil, err
		}
		out = append(out, g)
	}
	return out, rows.Err()
}

func (s *PGStore) GetGroup(ctx context.Context, id string) (*Group, error) {
	var g Group
	err := s.Pool.QueryRow(ctx, `
		SELECT id, org_id, COALESCE(parent_id,''), name, display_name, path, clearance, description, external_id, created_at, updated_at
		FROM iam.group WHERE id=$1`, id).
		Scan(&g.ID, &g.OrgID, &g.ParentID, &g.Name, &g.DisplayName, &g.Path, &g.Clearance, &g.Description, &g.ExternalID, &g.CreatedAt, &g.UpdatedAt)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, ErrNotFound
	}
	return &g, err
}

func (s *PGStore) GetGroupByName(ctx context.Context, orgID, name string) (*Group, error) {
	var g Group
	err := s.Pool.QueryRow(ctx, `
		SELECT id, org_id, COALESCE(parent_id,''), name, display_name, path, clearance, description, external_id, created_at, updated_at
		FROM iam.group WHERE org_id=$1 AND name=$2`, orgID, name).
		Scan(&g.ID, &g.OrgID, &g.ParentID, &g.Name, &g.DisplayName, &g.Path, &g.Clearance, &g.Description, &g.ExternalID, &g.CreatedAt, &g.UpdatedAt)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, ErrNotFound
	}
	return &g, err
}

func (s *PGStore) GetGroupByExternalID(ctx context.Context, orgID, externalID string) (*Group, error) {
	if strings.TrimSpace(externalID) == "" {
		return nil, ErrNotFound
	}
	var g Group
	err := s.Pool.QueryRow(ctx, `
		SELECT id, org_id, COALESCE(parent_id,''), name, display_name, path, clearance, description, external_id, created_at, updated_at
		FROM iam.group WHERE org_id=$1 AND external_id=$2 LIMIT 1`, orgID, externalID).
		Scan(&g.ID, &g.OrgID, &g.ParentID, &g.Name, &g.DisplayName, &g.Path, &g.Clearance, &g.Description, &g.ExternalID, &g.CreatedAt, &g.UpdatedAt)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, ErrNotFound
	}
	return &g, err
}

func (s *PGStore) UpsertGroup(ctx context.Context, g *Group) error {
	if err := checkAgainstStored(func(cur *Group) error { return checkGroup(g, cur) },
		func() (*Group, error) { return s.GetGroup(ctx, g.ID) }); err != nil {
		return err
	}
	if g.Clearance == "" {
		g.Clearance = ClearanceInternal
	}
	var parentPtr *string
	if g.ParentID != "" {
		parentPtr = &g.ParentID
	}
	_, err := s.Pool.Exec(ctx, `
		INSERT INTO iam.group (id, org_id, parent_id, name, display_name, path, clearance, description, external_id, updated_at)
		VALUES ($1,$2,$3,$4,$5,$6,$7,$8,$9,now())
		ON CONFLICT (id) DO UPDATE SET
			parent_id=EXCLUDED.parent_id, name=EXCLUDED.name, display_name=EXCLUDED.display_name,
			path=EXCLUDED.path, clearance=EXCLUDED.clearance, description=EXCLUDED.description,
			external_id=EXCLUDED.external_id, updated_at=now()`,
		g.ID, g.OrgID, parentPtr, g.Name, g.DisplayName, g.Path, g.Clearance, g.Description, g.ExternalID)
	return err
}

func (s *PGStore) DeleteGroup(ctx context.Context, id string) error {
	return s.deleteSubject(ctx, "group", id, `DELETE FROM iam.group WHERE id=$1`)
}

func (s *PGStore) ListGroupMembers(ctx context.Context, groupID string) ([]User, error) {
	rows, err := s.Pool.Query(ctx, `
		SELECT u.id, u.org_id, u.username, u.email, u.phone, u.display_name, u.avatar_url, u.kind, u.status, u.password_hash,
		       COALESCE(u.primary_group_id,''), u.external_id, u.clearance, u.attributes, u.mfa_enabled, u.mfa_secret_enc,
		       u.mfa_recovery_hashes, u.failed_login_count, u.locked_until, u.last_login_at, u.created_at, u.updated_at
		FROM iam.user u
		JOIN iam.user_group ug ON ug.user_id = u.id
		WHERE ug.group_id = $1 AND (ug.expires_at IS NULL OR ug.expires_at > now())
		ORDER BY u.username ASC`, groupID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []User
	for rows.Next() {
		u, err := scanUser(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, *u)
	}
	return out, rows.Err()
}

func (s *PGStore) SetGroupMembers(ctx context.Context, groupID string, userIDs []string) error {
	tx, err := s.Pool.Begin(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback(ctx)
	if _, err := tx.Exec(ctx, `DELETE FROM iam.user_group WHERE group_id=$1`, groupID); err != nil {
		return err
	}
	seen := map[string]bool{}
	for _, uid := range userIDs {
		uid = strings.TrimSpace(uid)
		if uid == "" || seen[uid] {
			continue
		}
		seen[uid] = true
		if _, err := tx.Exec(ctx, `INSERT INTO iam.user_group (user_id, group_id) VALUES ($1, $2) ON CONFLICT DO NOTHING`, uid, groupID); err != nil {
			return err
		}
	}
	return tx.Commit(ctx)
}

// ---------- Users ----------

func (s *PGStore) ListUsers(ctx context.Context, orgID string) ([]User, error) {
	q := `
		SELECT id, org_id, username, email, phone, display_name, avatar_url, kind, status, password_hash,
		       COALESCE(primary_group_id,''), external_id, clearance, attributes, mfa_enabled, mfa_secret_enc,
		       mfa_recovery_hashes, failed_login_count, locked_until, last_login_at, created_at, updated_at
		FROM iam.user`
	var args []any
	if orgID != "" {
		q += ` WHERE org_id=$1`
		args = append(args, orgID)
	}
	q += ` ORDER BY created_at ASC`
	rows, err := s.Pool.Query(ctx, q, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []User
	for rows.Next() {
		u, err := scanUser(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, *u)
	}
	return out, rows.Err()
}

func (s *PGStore) GetUser(ctx context.Context, id string) (*User, error) {
	row := s.Pool.QueryRow(ctx, `
		SELECT id, org_id, username, email, phone, display_name, avatar_url, kind, status, password_hash,
		       COALESCE(primary_group_id,''), external_id, clearance, attributes, mfa_enabled, mfa_secret_enc,
		       mfa_recovery_hashes, failed_login_count, locked_until, last_login_at, created_at, updated_at
		FROM iam.user WHERE id=$1`, id)
	u, err := scanUser(row)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, ErrNotFound
	}
	return u, err
}

func (s *PGStore) GetUserByUsername(ctx context.Context, username string) (*User, error) {
	row := s.Pool.QueryRow(ctx, `
		SELECT id, org_id, username, email, phone, display_name, avatar_url, kind, status, password_hash,
		       COALESCE(primary_group_id,''), external_id, clearance, attributes, mfa_enabled, mfa_secret_enc,
		       mfa_recovery_hashes, failed_login_count, locked_until, last_login_at, created_at, updated_at
		FROM iam.user WHERE username=$1 OR (email <> '' AND lower(email)=lower($1)) LIMIT 1`, username)
	u, err := scanUser(row)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, ErrNotFound
	}
	return u, err
}

func (s *PGStore) GetUserByExternalID(ctx context.Context, orgID, externalID string) (*User, error) {
	if strings.TrimSpace(externalID) == "" {
		return nil, ErrNotFound
	}
	row := s.Pool.QueryRow(ctx, `
		SELECT id, org_id, username, email, phone, display_name, avatar_url, kind, status, password_hash,
		       COALESCE(primary_group_id,''), external_id, clearance, attributes, mfa_enabled, mfa_secret_enc,
		       mfa_recovery_hashes, failed_login_count, locked_until, last_login_at, created_at, updated_at
		FROM iam.user WHERE org_id=$1 AND external_id=$2 LIMIT 1`, orgID, externalID)
	u, err := scanUser(row)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, ErrNotFound
	}
	return u, err
}

func scanUser(r pgx.Row) (*User, error) {
	var u User
	var attrsRaw []byte
	err := r.Scan(&u.ID, &u.OrgID, &u.Username, &u.Email, &u.Phone, &u.DisplayName, &u.AvatarURL,
		&u.Kind, &u.Status, &u.PasswordHash, &u.PrimaryGroupID, &u.ExternalID, &u.Clearance, &attrsRaw,
		&u.MFAEnabled, &u.MFASecretEnc, &u.MFARecoveryHashes, &u.FailedLoginCount,
		&u.LockedUntil, &u.LastLoginAt, &u.CreatedAt, &u.UpdatedAt)
	if err != nil {
		return nil, err
	}
	if len(attrsRaw) > 0 {
		_ = json.Unmarshal(attrsRaw, &u.Attributes)
	}
	if u.Attributes == nil {
		u.Attributes = map[string]any{}
	}
	return &u, nil
}

func (s *PGStore) UpsertUser(ctx context.Context, u *User) error {
	if u.Kind == "" {
		u.Kind = "USER"
	}
	if u.Status == "" {
		u.Status = UserStatusActive
	}
	if err := checkAgainstStored(func(cur *User) error { return checkUser(u, cur) },
		func() (*User, error) { return s.GetUser(ctx, u.ID) }); err != nil {
		return err
	}
	attrsRaw, _ := json.Marshal(u.Attributes)
	if len(attrsRaw) == 0 || string(attrsRaw) == "null" {
		attrsRaw = []byte("{}")
	}
	if u.MFARecoveryHashes == nil {
		u.MFARecoveryHashes = []string{}
	}
	var pgPtr *string
	if u.PrimaryGroupID != "" {
		pgPtr = &u.PrimaryGroupID
	}
	_, err := s.Pool.Exec(ctx, `
		INSERT INTO iam.user (id, org_id, username, email, phone, display_name, avatar_url, kind, status,
			password_hash, primary_group_id, external_id, clearance, attributes, mfa_enabled, mfa_secret_enc,
			mfa_recovery_hashes, failed_login_count, locked_until, last_login_at, updated_at)
		VALUES ($1,$2,$3,$4,$5,$6,$7,$8,$9,$10,$11,$12,$13,$14,$15,$16,$17,$18,$19,$20,now())
		ON CONFLICT (id) DO UPDATE SET
			org_id=EXCLUDED.org_id, username=EXCLUDED.username, email=EXCLUDED.email, phone=EXCLUDED.phone,
			display_name=EXCLUDED.display_name, avatar_url=EXCLUDED.avatar_url, kind=EXCLUDED.kind,
			status=EXCLUDED.status, password_hash=EXCLUDED.password_hash, primary_group_id=EXCLUDED.primary_group_id,
			external_id=EXCLUDED.external_id, clearance=EXCLUDED.clearance, attributes=EXCLUDED.attributes,
			mfa_enabled=EXCLUDED.mfa_enabled, mfa_secret_enc=EXCLUDED.mfa_secret_enc,
			mfa_recovery_hashes=EXCLUDED.mfa_recovery_hashes, failed_login_count=EXCLUDED.failed_login_count,
			locked_until=EXCLUDED.locked_until, last_login_at=EXCLUDED.last_login_at, updated_at=now()`,
		u.ID, u.OrgID, u.Username, u.Email, u.Phone, u.DisplayName, u.AvatarURL, u.Kind, u.Status,
		u.PasswordHash, pgPtr, strings.TrimSpace(u.ExternalID), u.Clearance, attrsRaw, u.MFAEnabled, u.MFASecretEnc,
		u.MFARecoveryHashes, u.FailedLoginCount, u.LockedUntil, u.LastLoginAt)
	return err
}

func (s *PGStore) DeleteUser(ctx context.Context, id string) error {
	return s.deleteSubject(ctx, "user", id, `DELETE FROM iam.user WHERE id=$1`)
}

func (s *PGStore) SetUserGroups(ctx context.Context, userID string, groupIDs []string) error {
	tx, err := s.Pool.Begin(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback(ctx)
	if _, err := tx.Exec(ctx, `DELETE FROM iam.user_group WHERE user_id=$1`, userID); err != nil {
		return err
	}
	seen := map[string]bool{}
	for _, gid := range groupIDs {
		gid = strings.TrimSpace(gid)
		if gid == "" || seen[gid] {
			continue
		}
		seen[gid] = true
		if _, err := tx.Exec(ctx, `INSERT INTO iam.user_group (user_id, group_id) VALUES ($1,$2) ON CONFLICT DO NOTHING`, userID, gid); err != nil {
			return err
		}
	}
	return tx.Commit(ctx)
}

func (s *PGStore) GetUserGroups(ctx context.Context, userID string) ([]Group, error) {
	rows, err := s.Pool.Query(ctx, `
		SELECT g.id, g.org_id, COALESCE(g.parent_id,''), g.name, g.display_name, g.path, g.clearance,
		       g.description, g.external_id, g.created_at, g.updated_at
		FROM iam.group g
		JOIN iam.user_group ug ON ug.group_id = g.id
		WHERE ug.user_id=$1 AND (ug.expires_at IS NULL OR ug.expires_at > now())
		ORDER BY g.path ASC, g.name ASC`, userID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []Group
	for rows.Next() {
		var g Group
		if err := rows.Scan(&g.ID, &g.OrgID, &g.ParentID, &g.Name, &g.DisplayName, &g.Path,
			&g.Clearance, &g.Description, &g.ExternalID, &g.CreatedAt, &g.UpdatedAt); err != nil {
			return nil, err
		}
		out = append(out, g)
	}
	return out, rows.Err()
}

func (s *PGStore) ListAllUserGroups(ctx context.Context) (map[string][]string, error) {
	rows, err := s.Pool.Query(ctx, `SELECT user_id, group_id FROM iam.user_group WHERE expires_at IS NULL OR expires_at > now()`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[string][]string{}
	for rows.Next() {
		var uid, gid string
		if err := rows.Scan(&uid, &gid); err != nil {
			return nil, err
		}
		out[uid] = append(out[uid], gid)
	}
	return out, rows.Err()
}

// ---------- Roles & Assignments ----------

func (s *PGStore) ListRoles(ctx context.Context, orgID string) ([]Role, error) {
	q := `SELECT id, org_id, name, display_name, description, system_builtin, created_at, updated_at FROM iam.role`
	var args []any
	if orgID != "" {
		q += ` WHERE org_id=$1`
		args = append(args, orgID)
	}
	q += ` ORDER BY system_builtin DESC, name ASC`
	rows, err := s.Pool.Query(ctx, q, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []Role
	for rows.Next() {
		var r Role
		if err := rows.Scan(&r.ID, &r.OrgID, &r.Name, &r.DisplayName, &r.Description, &r.SystemBuiltin, &r.CreatedAt, &r.UpdatedAt); err != nil {
			return nil, err
		}
		out = append(out, r)
	}
	return out, rows.Err()
}

func (s *PGStore) GetRole(ctx context.Context, id string) (*Role, error) {
	var r Role
	err := s.Pool.QueryRow(ctx, `
		SELECT id, org_id, name, display_name, description, system_builtin, created_at, updated_at
		FROM iam.role WHERE id=$1`, id).
		Scan(&r.ID, &r.OrgID, &r.Name, &r.DisplayName, &r.Description, &r.SystemBuiltin, &r.CreatedAt, &r.UpdatedAt)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, ErrNotFound
	}
	return &r, err
}

func (s *PGStore) UpsertRole(ctx context.Context, r *Role) error {
	if err := checkAgainstStored(func(cur *Role) error { return checkRole(r, cur) },
		func() (*Role, error) { return s.GetRole(ctx, r.ID) }); err != nil {
		return err
	}
	_, err := s.Pool.Exec(ctx, `
		INSERT INTO iam.role (id, org_id, name, display_name, description, system_builtin, updated_at)
		VALUES ($1,$2,$3,$4,$5,$6,now())
		ON CONFLICT (id) DO UPDATE SET
			name=EXCLUDED.name, display_name=EXCLUDED.display_name, description=EXCLUDED.description, updated_at=now()`,
		r.ID, r.OrgID, r.Name, r.DisplayName, r.Description, r.SystemBuiltin)
	return err
}

func (s *PGStore) DeleteRole(ctx context.Context, id string) error {
	return s.deleteSubject(ctx, "role", id, `DELETE FROM iam.role WHERE id=$1 AND NOT system_builtin`)
}

func (s *PGStore) ListRoleAssignments(ctx context.Context, roleID string) ([]RoleAssignment, error) {
	q := `
		SELECT ra.role_id, r.name, ra.subject_type, ra.subject_id, ra.expires_at, ra.created_at
		FROM iam.role_assignment ra
		JOIN iam.role r ON r.id = ra.role_id`
	var args []any
	if roleID != "" {
		q += ` WHERE ra.role_id=$1`
		args = append(args, roleID)
	}
	q += ` ORDER BY ra.created_at ASC`
	rows, err := s.Pool.Query(ctx, q, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []RoleAssignment
	for rows.Next() {
		var a RoleAssignment
		if err := rows.Scan(&a.RoleID, &a.RoleName, &a.SubjectType, &a.SubjectID, &a.ExpiresAt, &a.CreatedAt); err != nil {
			return nil, err
		}
		out = append(out, a)
	}
	return out, rows.Err()
}

func (s *PGStore) AddRoleAssignment(ctx context.Context, a RoleAssignment) error {
	_, err := s.Pool.Exec(ctx, `
		INSERT INTO iam.role_assignment (role_id, subject_type, subject_id, expires_at)
		VALUES ($1,$2,$3,$4)
		ON CONFLICT (role_id, subject_type, subject_id) DO UPDATE SET expires_at = EXCLUDED.expires_at`,
		a.RoleID, a.SubjectType, a.SubjectID, a.ExpiresAt)
	return err
}

func (s *PGStore) RemoveRoleAssignment(ctx context.Context, roleID, subjectType, subjectID string) error {
	_, err := s.Pool.Exec(ctx, `
		DELETE FROM iam.role_assignment WHERE role_id=$1 AND subject_type=$2 AND subject_id=$3`,
		roleID, subjectType, subjectID)
	return err
}

func (s *PGStore) ListRolesForUser(ctx context.Context, userID string, groupIDs []string) ([]Role, error) {
	if groupIDs == nil {
		groupIDs = []string{}
	}
	rows, err := s.Pool.Query(ctx, `
		SELECT DISTINCT r.id, r.org_id, r.name, r.display_name, r.description, r.system_builtin, r.created_at, r.updated_at
		FROM iam.role r
		JOIN iam.role_assignment ra ON ra.role_id = r.id
		WHERE (ra.expires_at IS NULL OR ra.expires_at > now())
		  AND ((ra.subject_type = 'user' AND ra.subject_id = $1)
		   OR (ra.subject_type = 'group' AND ra.subject_id = ANY($2)))
		ORDER BY r.name ASC`, userID, groupIDs)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []Role
	for rows.Next() {
		var r Role
		if err := rows.Scan(&r.ID, &r.OrgID, &r.Name, &r.DisplayName, &r.Description, &r.SystemBuiltin, &r.CreatedAt, &r.UpdatedAt); err != nil {
			return nil, err
		}
		out = append(out, r)
	}
	return out, rows.Err()
}

// ---------- Permission Grants ----------

func (s *PGStore) ListPermissionGrants(ctx context.Context, orgID string) ([]PermissionGrant, error) {
	q := `SELECT id, org_id, subject_type, subject_id, object_type, object_id, relation, created_by, created_at FROM iam.permission_grant`
	var args []any
	if orgID != "" {
		q += ` WHERE org_id=$1`
		args = append(args, orgID)
	}
	q += ` ORDER BY created_at DESC`
	rows, err := s.Pool.Query(ctx, q, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []PermissionGrant
	for rows.Next() {
		var g PermissionGrant
		if err := rows.Scan(&g.ID, &g.OrgID, &g.SubjectType, &g.SubjectID, &g.ObjectType, &g.ObjectID, &g.Relation, &g.CreatedBy, &g.CreatedAt); err != nil {
			return nil, err
		}
		out = append(out, g)
	}
	return out, rows.Err()
}

func (s *PGStore) CreatePermissionGrant(ctx context.Context, g *PermissionGrant) error {
	if err := checkGrant(g); err != nil {
		return err
	}
	_, err := s.Pool.Exec(ctx, `
		INSERT INTO iam.permission_grant (id, org_id, subject_type, subject_id, object_type, object_id, relation, created_by)
		VALUES ($1,$2,$3,$4,$5,$6,$7,$8)
		ON CONFLICT (subject_type, subject_id, object_type, object_id, relation) DO NOTHING`,
		g.ID, g.OrgID, g.SubjectType, g.SubjectID, g.ObjectType, g.ObjectID, g.Relation, g.CreatedBy)
	return err
}

func (s *PGStore) DeletePermissionGrant(ctx context.Context, id string) (*PermissionGrant, error) {
	var g PermissionGrant
	err := s.Pool.QueryRow(ctx, `
		DELETE FROM iam.permission_grant WHERE id=$1
		RETURNING id, org_id, subject_type, subject_id, object_type, object_id, relation, created_by, created_at`, id).
		Scan(&g.ID, &g.OrgID, &g.SubjectType, &g.SubjectID, &g.ObjectType, &g.ObjectID, &g.Relation, &g.CreatedBy, &g.CreatedAt)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, ErrNotFound
	}
	return &g, err
}

// ---------- Applications ----------

func (s *PGStore) ListApplications(ctx context.Context, orgID string) ([]Application, error) {
	q := `
		SELECT client_id, org_id, name, display_name, description, client_type, client_secret_hash,
		       redirect_uris, post_logout_uris, grant_types, allowed_scopes, allowed_ontologies,
		       homepage_url, require_pkce, require_consent, access_token_ttl_s, refresh_token_ttl_s,
		       enabled, created_at, updated_at
		FROM iam.application`
	var args []any
	if orgID != "" {
		q += ` WHERE org_id=$1`
		args = append(args, orgID)
	}
	q += ` ORDER BY created_at ASC`
	rows, err := s.Pool.Query(ctx, q, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []Application
	for rows.Next() {
		a, err := scanApp(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, *a)
	}
	return out, rows.Err()
}

func (s *PGStore) GetApplication(ctx context.Context, clientID string) (*Application, error) {
	row := s.Pool.QueryRow(ctx, `
		SELECT client_id, org_id, name, display_name, description, client_type, client_secret_hash,
		       redirect_uris, post_logout_uris, grant_types, allowed_scopes, allowed_ontologies,
		       homepage_url, require_pkce, require_consent, access_token_ttl_s, refresh_token_ttl_s,
		       enabled, created_at, updated_at
		FROM iam.application WHERE client_id=$1`, clientID)
	a, err := scanApp(row)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, ErrNotFound
	}
	return a, err
}

func scanApp(r pgx.Row) (*Application, error) {
	var a Application
	err := r.Scan(&a.ClientID, &a.OrgID, &a.Name, &a.DisplayName, &a.Description, &a.ClientType, &a.ClientSecretHash,
		&a.RedirectURIs, &a.PostLogoutURIs, &a.GrantTypes, &a.AllowedScopes, &a.AllowedOntologies,
		&a.HomepageURL, &a.RequirePKCE, &a.RequireConsent, &a.AccessTokenTTLS, &a.RefreshTokenTTLS,
		&a.Enabled, &a.CreatedAt, &a.UpdatedAt)
	if err != nil {
		return nil, err
	}
	if a.RedirectURIs == nil {
		a.RedirectURIs = []string{}
	}
	if a.PostLogoutURIs == nil {
		a.PostLogoutURIs = []string{}
	}
	if a.GrantTypes == nil {
		a.GrantTypes = []string{}
	}
	if a.AllowedScopes == nil {
		a.AllowedScopes = []string{}
	}
	if a.AllowedOntologies == nil {
		a.AllowedOntologies = []string{}
	}
	return &a, nil
}

func (s *PGStore) UpsertApplication(ctx context.Context, a *Application) error {
	if err := checkAgainstStored(func(cur *Application) error { return checkApplication(a, cur) },
		func() (*Application, error) { return s.GetApplication(ctx, a.ClientID) }); err != nil {
		return err
	}
	if a.AccessTokenTTLS <= 0 {
		a.AccessTokenTTLS = 900
	}
	if a.RefreshTokenTTLS <= 0 {
		a.RefreshTokenTTLS = 604800
	}
	_, err := s.Pool.Exec(ctx, `
		INSERT INTO iam.application (client_id, org_id, name, display_name, description, client_type,
			client_secret_hash, redirect_uris, post_logout_uris, grant_types, allowed_scopes, allowed_ontologies,
			homepage_url, require_pkce, require_consent, access_token_ttl_s, refresh_token_ttl_s, enabled, updated_at)
		VALUES ($1,$2,$3,$4,$5,$6,$7,$8,$9,$10,$11,$12,$13,$14,$15,$16,$17,$18,now())
		ON CONFLICT (client_id) DO UPDATE SET
			name=EXCLUDED.name, display_name=EXCLUDED.display_name, description=EXCLUDED.description,
			client_type=EXCLUDED.client_type, client_secret_hash=EXCLUDED.client_secret_hash,
			redirect_uris=EXCLUDED.redirect_uris, post_logout_uris=EXCLUDED.post_logout_uris,
			grant_types=EXCLUDED.grant_types, allowed_scopes=EXCLUDED.allowed_scopes,
			allowed_ontologies=EXCLUDED.allowed_ontologies, homepage_url=EXCLUDED.homepage_url,
			require_pkce=EXCLUDED.require_pkce, require_consent=EXCLUDED.require_consent,
			access_token_ttl_s=EXCLUDED.access_token_ttl_s, refresh_token_ttl_s=EXCLUDED.refresh_token_ttl_s,
			enabled=EXCLUDED.enabled, updated_at=now()`,
		a.ClientID, a.OrgID, a.Name, a.DisplayName, a.Description, a.ClientType, a.ClientSecretHash,
		nonNil(a.RedirectURIs), nonNil(a.PostLogoutURIs), nonNil(a.GrantTypes), nonNil(a.AllowedScopes),
		nonNil(a.AllowedOntologies), a.HomepageURL, a.RequirePKCE, a.RequireConsent,
		a.AccessTokenTTLS, a.RefreshTokenTTLS, a.Enabled)
	return err
}

func (s *PGStore) DeleteApplication(ctx context.Context, clientID string) error {
	ct, err := s.Pool.Exec(ctx, `DELETE FROM iam.application WHERE client_id=$1`, clientID)
	if err != nil {
		return err
	}
	if ct.RowsAffected() == 0 {
		return ErrNotFound
	}
	return nil
}

// ---------- Signing Keys ----------

func (s *PGStore) ListSigningKeys(ctx context.Context) ([]SigningKey, error) {
	rows, err := s.Pool.Query(ctx, `
		SELECT kid, alg, status, public_jwk, private_pem_enc, created_at, rotated_at
		FROM iam.signing_key ORDER BY created_at DESC`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []SigningKey
	for rows.Next() {
		var sk SigningKey
		if err := rows.Scan(&sk.KID, &sk.Alg, &sk.Status, &sk.PublicJWK, &sk.PrivatePEMEnc, &sk.CreatedAt, &sk.RotatedAt); err != nil {
			return nil, err
		}
		out = append(out, sk)
	}
	return out, rows.Err()
}

func (s *PGStore) CreateSigningKey(ctx context.Context, sk *SigningKey) error {
	_, err := s.Pool.Exec(ctx, `
		INSERT INTO iam.signing_key (kid, alg, status, public_jwk, private_pem_enc, created_at, rotated_at)
		VALUES ($1,$2,$3,$4,$5,$6,$7)`,
		sk.KID, sk.Alg, sk.Status, sk.PublicJWK, sk.PrivatePEMEnc, sk.CreatedAt, sk.RotatedAt)
	return err
}

func (s *PGStore) UpdateSigningKeyStatus(ctx context.Context, kid, status string, rotatedAt *time.Time) error {
	_, err := s.Pool.Exec(ctx, `UPDATE iam.signing_key SET status=$2, rotated_at=$3 WHERE kid=$1`, kid, status, rotatedAt)
	return err
}

// ---------- AuthCode & DeviceCode ----------

func (s *PGStore) CreateAuthCode(ctx context.Context, ac *AuthCode) error {
	_, err := s.Pool.Exec(ctx, `
		INSERT INTO iam.auth_code (code, client_id, user_id, redirect_uri, scopes, nonce, code_challenge, code_challenge_method, expires_at)
		VALUES ($1,$2,$3,$4,$5,$6,$7,$8,$9)`,
		ac.Code, ac.ClientID, ac.UserID, ac.RedirectURI, nonNil(ac.Scopes), ac.Nonce, ac.CodeChallenge, ac.CodeChallengeMethod, ac.ExpiresAt)
	return err
}

func (s *PGStore) ConsumeAuthCode(ctx context.Context, code string) (*AuthCode, error) {
	var ac AuthCode
	err := s.Pool.QueryRow(ctx, `
		UPDATE iam.auth_code SET used_at=now()
		WHERE code=$1 AND used_at IS NULL AND expires_at > now()
		RETURNING code, client_id, user_id, redirect_uri, scopes, nonce, code_challenge, code_challenge_method, expires_at, used_at, created_at`, code).
		Scan(&ac.Code, &ac.ClientID, &ac.UserID, &ac.RedirectURI, &ac.Scopes, &ac.Nonce,
			&ac.CodeChallenge, &ac.CodeChallengeMethod, &ac.ExpiresAt, &ac.UsedAt, &ac.CreatedAt)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, ErrNotFound
	}
	return &ac, err
}

func (s *PGStore) CreateFederationState(ctx context.Context, st *FederationState) error {
	// Abandoned sign-ins have no callback that would remove them.
	if _, err := s.Pool.Exec(ctx, `DELETE FROM iam.federation_state WHERE expires_at <= now()`); err != nil {
		return err
	}
	_, err := s.Pool.Exec(ctx, `
		INSERT INTO iam.federation_state (state_hash, provider_id, return_to, link_user_id, link_session, expires_at)
		VALUES ($1,$2,$3,$4,$5,$6)`,
		SHA256Hex(st.State), st.ProviderID, st.ReturnTo, st.LinkUserID, st.LinkSession, st.ExpiresAt)
	return err
}

func (s *PGStore) ConsumeFederationState(ctx context.Context, state string) (*FederationState, error) {
	st := FederationState{State: state}
	var live bool
	err := s.Pool.QueryRow(ctx, `
		DELETE FROM iam.federation_state WHERE state_hash=$1
		RETURNING provider_id, return_to, link_user_id, link_session, expires_at, expires_at > now()`, SHA256Hex(state)).
		Scan(&st.ProviderID, &st.ReturnTo, &st.LinkUserID, &st.LinkSession, &st.ExpiresAt, &live)
	if errors.Is(err, pgx.ErrNoRows) || err == nil && !live {
		return nil, ErrNotFound
	}
	if err != nil {
		return nil, err
	}
	return &st, nil
}

func (s *PGStore) CreateDeviceCode(ctx context.Context, dc *DeviceCode) error {
	_, err := s.Pool.Exec(ctx, `
		INSERT INTO iam.device_code (device_code, user_code, client_id, scopes, status, interval_s, expires_at)
		VALUES ($1,$2,$3,$4,$5,$6,$7)`,
		dc.DeviceCode, dc.UserCode, dc.ClientID, nonNil(dc.Scopes), dc.Status, dc.IntervalS, dc.ExpiresAt)
	return err
}

func (s *PGStore) GetDeviceCode(ctx context.Context, deviceCode string) (*DeviceCode, error) {
	var dc DeviceCode
	err := s.Pool.QueryRow(ctx, `
		SELECT device_code, user_code, client_id, scopes, status, COALESCE(user_id,''), interval_s, expires_at, created_at
		FROM iam.device_code WHERE device_code=$1`, deviceCode).
		Scan(&dc.DeviceCode, &dc.UserCode, &dc.ClientID, &dc.Scopes, &dc.Status, &dc.UserID, &dc.IntervalS, &dc.ExpiresAt, &dc.CreatedAt)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, ErrNotFound
	}
	return &dc, err
}

func (s *PGStore) GetDeviceCodeByUserCode(ctx context.Context, userCode string) (*DeviceCode, error) {
	var dc DeviceCode
	err := s.Pool.QueryRow(ctx, `
		SELECT device_code, user_code, client_id, scopes, status, COALESCE(user_id,''), interval_s, expires_at, created_at
		FROM iam.device_code WHERE upper(user_code)=upper($1)`, strings.TrimSpace(userCode)).
		Scan(&dc.DeviceCode, &dc.UserCode, &dc.ClientID, &dc.Scopes, &dc.Status, &dc.UserID, &dc.IntervalS, &dc.ExpiresAt, &dc.CreatedAt)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, ErrNotFound
	}
	return &dc, err
}

func (s *PGStore) UpdateDeviceCode(ctx context.Context, dc *DeviceCode) error {
	var uid *string
	if dc.UserID != "" {
		uid = &dc.UserID
	}
	_, err := s.Pool.Exec(ctx, `UPDATE iam.device_code SET status=$2, user_id=$3 WHERE device_code=$1`,
		dc.DeviceCode, dc.Status, uid)
	return err
}

// ---------- Sessions ----------

func (s *PGStore) CreateSession(ctx context.Context, sess *Session) error {
	_, err := s.Pool.Exec(ctx, `
		INSERT INTO iam.session (id, user_id, org_id, client_id, refresh_token_hash, token_family_id,
			scopes, impersonator_id, user_agent, ip_addr, expires_at)
		VALUES ($1,$2,$3,$4,$5,$6,$7,$8,$9,$10,$11)`,
		sess.ID, sess.UserID, sess.OrgID, sess.ClientID, sess.RefreshTokenHash, sess.TokenFamilyID,
		nonNil(sess.Scopes), sess.ImpersonatorID, sess.UserAgent, sess.IPAddr, sess.ExpiresAt)
	return err
}

func (s *PGStore) GetSession(ctx context.Context, id string) (*Session, error) {
	row := s.Pool.QueryRow(ctx, `
		SELECT s.id, s.user_id, u.username, s.org_id, s.client_id, s.refresh_token_hash, s.token_family_id,
		       s.scopes, s.impersonator_id, s.user_agent, s.ip_addr, s.expires_at, s.revoked_at, s.created_at, s.last_seen_at
		FROM iam.session s JOIN iam.user u ON u.id = s.user_id
		WHERE s.id=$1`, id)
	sess, err := scanSession(row)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, ErrNotFound
	}
	return sess, err
}

func (s *PGStore) GetSessionByRefreshHash(ctx context.Context, hash string) (*Session, error) {
	row := s.Pool.QueryRow(ctx, `
		SELECT s.id, s.user_id, u.username, s.org_id, s.client_id, s.refresh_token_hash, s.token_family_id,
		       s.scopes, s.impersonator_id, s.user_agent, s.ip_addr, s.expires_at, s.revoked_at, s.created_at, s.last_seen_at
		FROM iam.session s JOIN iam.user u ON u.id = s.user_id
		WHERE s.refresh_token_hash=$1`, hash)
	sess, err := scanSession(row)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, ErrNotFound
	}
	return sess, err
}

func scanSession(r pgx.Row) (*Session, error) {
	var sess Session
	err := r.Scan(&sess.ID, &sess.UserID, &sess.Username, &sess.OrgID, &sess.ClientID, &sess.RefreshTokenHash,
		&sess.TokenFamilyID, &sess.Scopes, &sess.ImpersonatorID, &sess.UserAgent, &sess.IPAddr,
		&sess.ExpiresAt, &sess.RevokedAt, &sess.CreatedAt, &sess.LastSeenAt)
	return &sess, err
}

func (s *PGStore) ListSessions(ctx context.Context, userID string, activeOnly bool) ([]Session, error) {
	q := `
		SELECT s.id, s.user_id, u.username, s.org_id, s.client_id, s.refresh_token_hash, s.token_family_id,
		       s.scopes, s.impersonator_id, s.user_agent, s.ip_addr, s.expires_at, s.revoked_at, s.created_at, s.last_seen_at
		FROM iam.session s JOIN iam.user u ON u.id = s.user_id WHERE 1=1`
	var args []any
	if userID != "" {
		args = append(args, userID)
		q += fmt.Sprintf(" AND s.user_id=$%d", len(args))
	}
	if activeOnly {
		q += " AND s.revoked_at IS NULL AND s.expires_at > now()"
	}
	q += " ORDER BY s.last_seen_at DESC LIMIT 200"
	rows, err := s.Pool.Query(ctx, q, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []Session
	for rows.Next() {
		sess, err := scanSession(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, *sess)
	}
	return out, rows.Err()
}

func (s *PGStore) UpdateSessionRefresh(ctx context.Context, id, newRefreshHash string, expiresAt time.Time) error {
	_, err := s.Pool.Exec(ctx, `
		UPDATE iam.session SET refresh_token_hash=$2, expires_at=$3, last_seen_at=now() WHERE id=$1`,
		id, newRefreshHash, expiresAt)
	return err
}

func (s *PGStore) RevokeSession(ctx context.Context, id string) error {
	_, err := s.Pool.Exec(ctx, `UPDATE iam.session SET revoked_at=now() WHERE id=$1 AND revoked_at IS NULL`, id)
	return err
}

func (s *PGStore) RevokeSessionFamily(ctx context.Context, familyID string) error {
	_, err := s.Pool.Exec(ctx, `UPDATE iam.session SET revoked_at=now() WHERE token_family_id=$1 AND revoked_at IS NULL`, familyID)
	return err
}

func (s *PGStore) RevokeAllUserSessions(ctx context.Context, userID string) error {
	_, err := s.Pool.Exec(ctx, `UPDATE iam.session SET revoked_at=now() WHERE user_id=$1 AND revoked_at IS NULL`, userID)
	return err
}

// ---------- Personal Access Tokens ----------

func (s *PGStore) CreatePAT(ctx context.Context, p *PersonalAccessToken) error {
	_, err := s.Pool.Exec(ctx, `
		INSERT INTO iam.personal_access_token (id, user_id, org_id, name, prefix, token_hash, scopes, expires_at)
		VALUES ($1,$2,$3,$4,$5,$6,$7,$8)`,
		p.ID, p.UserID, p.OrgID, p.Name, p.Prefix, p.TokenHash, nonNil(p.Scopes), p.ExpiresAt)
	return err
}

func (s *PGStore) ListPATs(ctx context.Context, userID string) ([]PersonalAccessToken, error) {
	q := `
		SELECT p.id, p.user_id, u.username, p.org_id, p.name, p.prefix, p.token_hash, p.scopes,
		       p.expires_at, p.last_used_at, p.revoked_at, p.created_at
		FROM iam.personal_access_token p JOIN iam.user u ON u.id = p.user_id`
	var args []any
	if userID != "" {
		q += " WHERE p.user_id=$1"
		args = append(args, userID)
	}
	q += " ORDER BY p.created_at DESC"
	rows, err := s.Pool.Query(ctx, q, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []PersonalAccessToken
	for rows.Next() {
		var p PersonalAccessToken
		if err := rows.Scan(&p.ID, &p.UserID, &p.Username, &p.OrgID, &p.Name, &p.Prefix, &p.TokenHash,
			&p.Scopes, &p.ExpiresAt, &p.LastUsedAt, &p.RevokedAt, &p.CreatedAt); err != nil {
			return nil, err
		}
		out = append(out, p)
	}
	return out, rows.Err()
}

func (s *PGStore) GetPATByHash(ctx context.Context, hash string) (*PersonalAccessToken, error) {
	var p PersonalAccessToken
	err := s.Pool.QueryRow(ctx, `
		SELECT p.id, p.user_id, u.username, p.org_id, p.name, p.prefix, p.token_hash, p.scopes,
		       p.expires_at, p.last_used_at, p.revoked_at, p.created_at
		FROM iam.personal_access_token p JOIN iam.user u ON u.id = p.user_id
		WHERE p.token_hash=$1`, hash).
		Scan(&p.ID, &p.UserID, &p.Username, &p.OrgID, &p.Name, &p.Prefix, &p.TokenHash,
			&p.Scopes, &p.ExpiresAt, &p.LastUsedAt, &p.RevokedAt, &p.CreatedAt)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, ErrNotFound
	}
	return &p, err
}

func (s *PGStore) TouchPAT(ctx context.Context, id string) error {
	_, err := s.Pool.Exec(ctx, `UPDATE iam.personal_access_token SET last_used_at=now() WHERE id=$1`, id)
	return err
}

func (s *PGStore) RevokePAT(ctx context.Context, id string) error {
	ct, err := s.Pool.Exec(ctx, `UPDATE iam.personal_access_token SET revoked_at=now() WHERE id=$1 AND revoked_at IS NULL`, id)
	if err != nil {
		return err
	}
	if ct.RowsAffected() == 0 {
		return ErrNotFound
	}
	return nil
}

// ---------- Revoked Tokens ----------

func (s *PGStore) AddRevokedToken(ctx context.Context, rt RevokedToken) error {
	_, err := s.Pool.Exec(ctx, `
		INSERT INTO iam.revoked_token (jti, user_id, reason, expires_at)
		VALUES ($1,$2,$3,$4) ON CONFLICT (jti) DO NOTHING`, rt.JTI, rt.UserID, rt.Reason, rt.ExpiresAt)
	return err
}

func (s *PGStore) ListActiveRevokedTokens(ctx context.Context) ([]RevokedToken, error) {
	rows, err := s.Pool.Query(ctx, `
		SELECT jti, user_id, reason, expires_at, revoked_at
		FROM iam.revoked_token WHERE expires_at > now()`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []RevokedToken
	for rows.Next() {
		var rt RevokedToken
		if err := rows.Scan(&rt.JTI, &rt.UserID, &rt.Reason, &rt.ExpiresAt, &rt.RevokedAt); err != nil {
			return nil, err
		}
		out = append(out, rt)
	}
	return out, rows.Err()
}

// ---------- Identity Providers ----------

func (s *PGStore) ListIdentityProviders(ctx context.Context, orgID string) ([]IdentityProvider, error) {
	q := `
		SELECT id, org_id, name, display_name, provider_type, enabled, config, secret_enc,
		       claim_mapping, allowed_email_domains, jit_enabled, COALESCE(default_group_id,''), created_at, updated_at
		FROM iam.identity_provider`
	var args []any
	if orgID != "" {
		q += " WHERE org_id=$1"
		args = append(args, orgID)
	}
	q += " ORDER BY created_at ASC"
	rows, err := s.Pool.Query(ctx, q, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []IdentityProvider
	for rows.Next() {
		p, err := scanIDP(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, *p)
	}
	return out, rows.Err()
}

func (s *PGStore) GetIdentityProvider(ctx context.Context, id string) (*IdentityProvider, error) {
	row := s.Pool.QueryRow(ctx, `
		SELECT id, org_id, name, display_name, provider_type, enabled, config, secret_enc,
		       claim_mapping, allowed_email_domains, jit_enabled, COALESCE(default_group_id,''), created_at, updated_at
		FROM iam.identity_provider WHERE id=$1 OR name=$1 LIMIT 1`, id)
	p, err := scanIDP(row)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, ErrNotFound
	}
	return p, err
}

func scanIDP(r pgx.Row) (*IdentityProvider, error) {
	var p IdentityProvider
	var cfgRaw, mapRaw []byte
	err := r.Scan(&p.ID, &p.OrgID, &p.Name, &p.DisplayName, &p.ProviderType, &p.Enabled,
		&cfgRaw, &p.SecretEnc, &mapRaw, &p.AllowedEmailDomains, &p.JITEnabled, &p.DefaultGroupID, &p.CreatedAt, &p.UpdatedAt)
	if err != nil {
		return nil, err
	}
	p.HasSecret = len(p.SecretEnc) > 0
	if len(cfgRaw) > 0 {
		_ = json.Unmarshal(cfgRaw, &p.Config)
	}
	if p.Config == nil {
		p.Config = map[string]any{}
	}
	if len(mapRaw) > 0 {
		_ = json.Unmarshal(mapRaw, &p.ClaimMapping)
	}
	if p.ClaimMapping == nil {
		p.ClaimMapping = map[string]string{}
	}
	if p.AllowedEmailDomains == nil {
		p.AllowedEmailDomains = []string{}
	}
	return &p, nil
}

func (s *PGStore) UpsertIdentityProvider(ctx context.Context, p *IdentityProvider) error {
	cfgRaw, _ := json.Marshal(p.Config)
	mapRaw, _ := json.Marshal(p.ClaimMapping)
	domains := normalizeEmailDomains(p.AllowedEmailDomains)
	p.AllowedEmailDomains = domains
	var defGrp *string
	if p.DefaultGroupID != "" {
		defGrp = &p.DefaultGroupID
	}
	_, err := s.Pool.Exec(ctx, `
		INSERT INTO iam.identity_provider (id, org_id, name, display_name, provider_type, enabled, config,
			secret_enc, claim_mapping, allowed_email_domains, jit_enabled, default_group_id, updated_at)
		VALUES ($1,$2,$3,$4,$5,$6,$7,$8,$9,$10,$11,$12,now())
		ON CONFLICT (id) DO UPDATE SET
			name=EXCLUDED.name, display_name=EXCLUDED.display_name, provider_type=EXCLUDED.provider_type,
			enabled=EXCLUDED.enabled, config=EXCLUDED.config, secret_enc=EXCLUDED.secret_enc,
			claim_mapping=EXCLUDED.claim_mapping, allowed_email_domains=EXCLUDED.allowed_email_domains,
			jit_enabled=EXCLUDED.jit_enabled, default_group_id=EXCLUDED.default_group_id, updated_at=now()`,
		p.ID, p.OrgID, p.Name, p.DisplayName, p.ProviderType, p.Enabled, cfgRaw, p.SecretEnc, mapRaw, domains, p.JITEnabled, defGrp)
	return err
}

func (s *PGStore) DeleteIdentityProvider(ctx context.Context, id string) error {
	ct, err := s.Pool.Exec(ctx, `DELETE FROM iam.identity_provider WHERE id=$1`, id)
	if err != nil {
		return err
	}
	if ct.RowsAffected() == 0 {
		return ErrNotFound
	}
	return nil
}

func (s *PGStore) FindUserIdentity(ctx context.Context, providerID, externalSubject string) (*UserIdentity, error) {
	var ui UserIdentity
	var profRaw []byte
	err := s.Pool.QueryRow(ctx, `
		SELECT provider_id, external_subject, user_id, raw_profile, linked_at
		FROM iam.user_identity WHERE provider_id=$1 AND external_subject=$2`, providerID, externalSubject).
		Scan(&ui.ProviderID, &ui.ExternalSubject, &ui.UserID, &profRaw, &ui.LinkedAt)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, ErrNotFound
	}
	if len(profRaw) > 0 {
		_ = json.Unmarshal(profRaw, &ui.RawProfile)
	}
	return &ui, err
}

func (s *PGStore) UpsertUserIdentity(ctx context.Context, ui *UserIdentity) error {
	profRaw, _ := json.Marshal(ui.RawProfile)
	if len(profRaw) == 0 || string(profRaw) == "null" {
		profRaw = []byte("{}")
	}
	_, err := s.Pool.Exec(ctx, `
		INSERT INTO iam.user_identity (provider_id, external_subject, user_id, raw_profile)
		VALUES ($1,$2,$3,$4)
		ON CONFLICT (provider_id, external_subject) DO UPDATE SET
			user_id=EXCLUDED.user_id, raw_profile=EXCLUDED.raw_profile, linked_at=now()`,
		ui.ProviderID, ui.ExternalSubject, ui.UserID, profRaw)
	return err
}

func (s *PGStore) ListUserIdentities(ctx context.Context, providerID, userID string) ([]UserIdentity, error) {
	rows, err := s.Pool.Query(ctx, `
		SELECT provider_id, external_subject, user_id, linked_at
		FROM iam.user_identity
		WHERE ($1 = '' OR provider_id = $1) AND ($2 = '' OR user_id = $2)
		ORDER BY provider_id, external_subject`, providerID, userID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []UserIdentity{}
	for rows.Next() {
		var ui UserIdentity
		if err := rows.Scan(&ui.ProviderID, &ui.ExternalSubject, &ui.UserID, &ui.LinkedAt); err != nil {
			return nil, err
		}
		out = append(out, ui)
	}
	return out, rows.Err()
}

func (s *PGStore) DeleteUserIdentity(ctx context.Context, providerID, externalSubject string) error {
	tag, err := s.Pool.Exec(ctx, `DELETE FROM iam.user_identity WHERE provider_id=$1 AND external_subject=$2`, providerID, externalSubject)
	if err != nil {
		return err
	}
	if tag.RowsAffected() == 0 {
		return ErrNotFound
	}
	return nil
}

// ---------- Audit Logs ----------

func (s *PGStore) InsertAuditLog(ctx context.Context, l *AuditLog) error {
	detailRaw, _ := json.Marshal(l.Detail)
	if len(detailRaw) == 0 || string(detailRaw) == "null" {
		detailRaw = []byte("{}")
	}
	if l.Outcome == "" {
		l.Outcome = "SUCCESS"
	}
	if l.CreatedAt.IsZero() {
		l.CreatedAt = time.Now().UTC()
	}
	l.CreatedAt = l.CreatedAt.UTC().Truncate(time.Microsecond)

	chainOrg := l.OrgID
	if chainOrg == "" {
		chainOrg = tenant.DefaultOrgID
	}

	tx, err := s.Pool.Begin(ctx)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback(ctx) }()

	if _, err := tx.Exec(ctx, `SELECT pg_advisory_xact_lock(hashtextextended($1, 0))`, "iam_audit_log:"+chainOrg); err != nil {
		return err
	}
	var prevHash string
	var prevTime time.Time
	if chainOrg == tenant.DefaultOrgID {
		err = tx.QueryRow(ctx, `
			SELECT entry_hash, created_at FROM iam.audit_log
			WHERE (org_id = $1 OR org_id = '') AND entry_hash <> ''
			ORDER BY created_at DESC, id DESC
			LIMIT 1`, chainOrg).Scan(&prevHash, &prevTime)
	} else {
		err = tx.QueryRow(ctx, `
			SELECT entry_hash, created_at FROM iam.audit_log
			WHERE org_id = $1 AND entry_hash <> ''
			ORDER BY created_at DESC, id DESC
			LIMIT 1`, chainOrg).Scan(&prevHash, &prevTime)
	}
	if err != nil && !errors.Is(err, pgx.ErrNoRows) {
		return err
	}
	prevTime = prevTime.UTC().Truncate(time.Microsecond)
	if !prevTime.IsZero() && !l.CreatedAt.After(prevTime) {
		l.CreatedAt = prevTime.Add(time.Microsecond)
	}
	l.PrevHash = prevHash
	if l.HashAlg == "" {
		l.HashAlg = ontocrypto.DefaultHashAlg()
	} else {
		l.HashAlg = ontocrypto.NormalizeHashAlg(l.HashAlg)
	}
	l.EntryHash = audit.ComputeIAMAuditHashWithAlg(
		l.HashAlg, l.PrevHash, l.OrgID, l.ActorID, l.Action, l.TargetType, l.TargetID, l.Outcome, l.IPAddr, l.CreatedAt,
	)

	if err := tx.QueryRow(ctx, `
		INSERT INTO iam.audit_log
			(org_id, actor_id, action, target_type, target_id, outcome, ip_addr, user_agent, detail, prev_hash, entry_hash, hash_alg, created_at)
		VALUES ($1,$2,$3,$4,$5,$6,$7,$8,$9,$10,$11,$12,$13)
		RETURNING id, created_at`,
		l.OrgID, l.ActorID, l.Action, l.TargetType, l.TargetID, l.Outcome, l.IPAddr, l.UserAgent, detailRaw,
		l.PrevHash, l.EntryHash, l.HashAlg, l.CreatedAt).
		Scan(&l.ID, &l.CreatedAt); err != nil {
		return err
	}
	return tx.Commit(ctx)
}

func (s *PGStore) ListAuditLogs(ctx context.Context, orgID string, limit int, actorID, action string) ([]AuditLog, error) {
	if limit <= 0 || limit > 500 {
		limit = 100
	}
	q := `SELECT id, org_id, actor_id, action, target_type, target_id, outcome, ip_addr, user_agent, detail, prev_hash, entry_hash, hash_alg, created_at FROM iam.audit_log WHERE 1=1`
	var args []any
	if orgID != "" {
		args = append(args, orgID)
		q += fmt.Sprintf(" AND org_id=$%d", len(args))
	}
	if actorID != "" {
		args = append(args, actorID)
		q += fmt.Sprintf(" AND actor_id=$%d", len(args))
	}
	if action != "" {
		args = append(args, action)
		q += fmt.Sprintf(" AND action=$%d", len(args))
	}
	args = append(args, limit)
	q += fmt.Sprintf(" ORDER BY created_at DESC, id DESC LIMIT $%d", len(args))
	rows, err := s.Pool.Query(ctx, q, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []AuditLog
	for rows.Next() {
		var l AuditLog
		var detailRaw []byte
		if err := rows.Scan(&l.ID, &l.OrgID, &l.ActorID, &l.Action, &l.TargetType, &l.TargetID,
			&l.Outcome, &l.IPAddr, &l.UserAgent, &detailRaw, &l.PrevHash, &l.EntryHash, &l.HashAlg, &l.CreatedAt); err != nil {
			return nil, err
		}
		if len(detailRaw) > 0 {
			_ = json.Unmarshal(detailRaw, &l.Detail)
		}
		out = append(out, l)
	}
	return out, rows.Err()
}

// ---------- SCIM 2.0 Tokens ----------

func (s *PGStore) ListSCIMTokens(ctx context.Context, orgID string) ([]SCIMToken, error) {
	if orgID == "" {
		orgID = tenant.DefaultOrgID
	}
	out := []SCIMToken{}
	err := tenant.WithReadTx(tenant.WithOrg(ctx, orgID), s.Pool, func(tx pgx.Tx) error {
		rows, err := tx.Query(ctx, `
SELECT id, org_id, name, token_prefix, token_hash, description, status,
       expires_at, last_used_at, created_by, created_at, revoked_at
FROM iam.scim_token
WHERE org_id = $1
ORDER BY created_at DESC, id DESC`, orgID)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var tok SCIMToken
			if err := rows.Scan(
				&tok.ID, &tok.OrgID, &tok.Name, &tok.TokenPrefix, &tok.TokenHash, &tok.Description,
				&tok.Status, &tok.ExpiresAt, &tok.LastUsedAt, &tok.CreatedBy, &tok.CreatedAt, &tok.RevokedAt,
			); err != nil {
				return err
			}
			out = append(out, tok)
		}
		return rows.Err()
	})
	return out, err
}

func (s *PGStore) CreateSCIMToken(ctx context.Context, tok *SCIMToken) error {
	if tok.OrgID == "" {
		tok.OrgID = tenant.DefaultOrgID
	}
	if tok.Status == "" {
		tok.Status = SCIMTokenStatusActive
	}
	return tenant.WithTx(tenant.WithOrg(ctx, tok.OrgID), s.Pool, func(tx pgx.Tx) error {
		return tx.QueryRow(ctx, `
INSERT INTO iam.scim_token
  (id, org_id, name, token_prefix, token_hash, description, status, expires_at, created_by)
VALUES ($1,$2,$3,$4,$5,$6,$7,$8,$9)
RETURNING created_at`,
			tok.ID, tok.OrgID, tok.Name, tok.TokenPrefix, tok.TokenHash, tok.Description,
			tok.Status, tok.ExpiresAt, tok.CreatedBy,
		).Scan(&tok.CreatedAt)
	})
}

func (s *PGStore) GetSCIMTokenByHash(ctx context.Context, hash string) (*SCIMToken, error) {
	if strings.TrimSpace(hash) == "" {
		return nil, ErrNotFound
	}
	var tok SCIMToken
	err := tenant.WithReadTx(ctx, s.Pool, func(tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, `SELECT set_config('app.scim_token_lookup_hash', $1, true)`, hash); err != nil {
			return err
		}
		return tx.QueryRow(ctx, `
SELECT id, org_id, name, token_prefix, token_hash, description, status,
       expires_at, last_used_at, created_by, created_at, revoked_at
FROM iam.scim_token
WHERE token_hash = $1`, hash).Scan(
			&tok.ID, &tok.OrgID, &tok.Name, &tok.TokenPrefix, &tok.TokenHash, &tok.Description,
			&tok.Status, &tok.ExpiresAt, &tok.LastUsedAt, &tok.CreatedBy, &tok.CreatedAt, &tok.RevokedAt,
		)
	})
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, ErrNotFound
	}
	if err != nil {
		return nil, err
	}
	return &tok, nil
}

func (s *PGStore) TouchSCIMToken(ctx context.Context, orgID, id string) error {
	if orgID == "" {
		orgID = tenant.DefaultOrgID
	}
	return tenant.WithTx(tenant.WithOrg(ctx, orgID), s.Pool, func(tx pgx.Tx) error {
		_, err := tx.Exec(ctx, `UPDATE iam.scim_token SET last_used_at = now() WHERE id = $1 AND org_id = $2`, id, orgID)
		return err
	})
}

func (s *PGStore) RevokeSCIMToken(ctx context.Context, orgID, id string) error {
	if orgID == "" {
		orgID = tenant.DefaultOrgID
	}
	return tenant.WithTx(tenant.WithOrg(ctx, orgID), s.Pool, func(tx pgx.Tx) error {
		ct, err := tx.Exec(ctx, `
UPDATE iam.scim_token
SET status = 'REVOKED', revoked_at = COALESCE(revoked_at, now())
WHERE id = $1 AND org_id = $2`, id, orgID)
		if err != nil {
			return err
		}
		if ct.RowsAffected() == 0 {
			return ErrNotFound
		}
		return nil
	})
}

func nonNil(s []string) []string {
	if s == nil {
		return []string{}
	}
	return s
}

func normalizeEmailDomains(raw []string) []string {
	if len(raw) == 0 {
		return []string{}
	}
	seen := map[string]bool{}
	out := make([]string, 0, len(raw))
	for _, d := range raw {
		d = strings.ToLower(strings.TrimSpace(strings.TrimPrefix(d, "@")))
		if d != "" && !seen[d] {
			seen[d] = true
			out = append(out, d)
		}
	}
	return out
}

// ---------- SAML 2.0 Anti-Replay & Multi-Tenant Quotas / Lifecycle (Strict RLS) ----------

func (s *PGStore) ConsumeSAMLAssertion(ctx context.Context, orgID, providerID, assertionID, subject string, expiresAt time.Time) (bool, error) {
	orgID = tenant.OrgFrom(tenant.WithOrg(ctx, orgID))
	if expiresAt.IsZero() {
		expiresAt = time.Now().UTC().Add(15 * time.Minute)
	}
	var inserted bool
	err := tenant.WithTx(tenant.WithOrg(ctx, orgID), s.Pool, func(tx pgx.Tx) error {
		// Opportunistically clean expired replay records for this tenant.
		_, _ = tx.Exec(ctx, `DELETE FROM iam.saml_consumed_assertion WHERE org_id = $1 AND expires_at < now()`, orgID)
		ct, err := tx.Exec(ctx, `
INSERT INTO iam.saml_consumed_assertion (provider_id, assertion_id, org_id, subject, expires_at)
VALUES ($1,$2,$3,$4,$5)
ON CONFLICT (provider_id, assertion_id) DO NOTHING`,
			providerID, assertionID, orgID, subject, expiresAt.UTC())
		if err != nil {
			return err
		}
		inserted = ct.RowsAffected() == 1
		return nil
	})
	return inserted, err
}

func (s *PGStore) GetOrganizationQuota(ctx context.Context, orgID string) (*OrganizationQuota, error) {
	orgID = tenant.OrgFrom(tenant.WithOrg(ctx, orgID))
	var q OrganizationQuota
	err := tenant.WithReadTx(tenant.WithOrg(ctx, orgID), s.Pool, func(tx pgx.Tx) error {
		return tx.QueryRow(ctx, `
SELECT org_id, max_objects, max_storage_bytes, max_api_qps, max_users, max_daily_llm_cost_cny,
       warn_threshold_pct, updated_by, created_at, updated_at
FROM iam.organization_quota WHERE org_id = $1`, orgID).Scan(
			&q.OrgID, &q.MaxObjects, &q.MaxStorageBytes, &q.MaxAPIQPS, &q.MaxUsers,
			&q.MaxDailyLLMCostCny, &q.WarnThresholdPct, &q.UpdatedBy, &q.CreatedAt, &q.UpdatedAt,
		)
	})
	if errors.Is(err, pgx.ErrNoRows) {
		def := DefaultOrganizationQuota(orgID)
		return &def, nil
	}
	if err != nil {
		return nil, err
	}
	return &q, nil
}

func (s *PGStore) ListOrganizationQuotas(ctx context.Context) ([]OrganizationQuota, error) {
	orgs, err := s.ListOrganizations(ctx)
	if err != nil {
		return nil, err
	}
	out := make([]OrganizationQuota, 0, len(orgs))
	for _, o := range orgs {
		q, qerr := s.GetOrganizationQuota(ctx, o.ID)
		if qerr != nil {
			return nil, qerr
		}
		out = append(out, *q)
	}
	return out, nil
}

func (s *PGStore) UpsertOrganizationQuota(ctx context.Context, q *OrganizationQuota) error {
	q.OrgID = tenant.OrgFrom(tenant.WithOrg(ctx, q.OrgID))
	if q.WarnThresholdPct <= 0 || q.WarnThresholdPct > 100 {
		q.WarnThresholdPct = 80
	}
	return tenant.WithTx(tenant.WithOrg(ctx, q.OrgID), s.Pool, func(tx pgx.Tx) error {
		return tx.QueryRow(ctx, `
INSERT INTO iam.organization_quota
  (org_id, max_objects, max_storage_bytes, max_api_qps, max_users, max_daily_llm_cost_cny, warn_threshold_pct, updated_by, updated_at)
VALUES ($1,$2,$3,$4,$5,$6,$7,$8,now())
ON CONFLICT (org_id) DO UPDATE SET
  max_objects = EXCLUDED.max_objects,
  max_storage_bytes = EXCLUDED.max_storage_bytes,
  max_api_qps = EXCLUDED.max_api_qps,
  max_users = EXCLUDED.max_users,
  max_daily_llm_cost_cny = EXCLUDED.max_daily_llm_cost_cny,
  warn_threshold_pct = EXCLUDED.warn_threshold_pct,
  updated_by = EXCLUDED.updated_by,
  updated_at = now()
RETURNING created_at, updated_at`,
			q.OrgID, q.MaxObjects, q.MaxStorageBytes, q.MaxAPIQPS, q.MaxUsers,
			q.MaxDailyLLMCostCny, q.WarnThresholdPct, q.UpdatedBy,
		).Scan(&q.CreatedAt, &q.UpdatedAt)
	})
}

func (s *PGStore) InsertOrganizationLifecycleReceipt(ctx context.Context, r *OrganizationLifecycleReceipt) error {
	r.OrgID = tenant.OrgFrom(tenant.WithOrg(ctx, r.OrgID))
	if r.HashAlg == "" {
		r.HashAlg = ontocrypto.DefaultHashAlg()
	} else {
		r.HashAlg = ontocrypto.NormalizeHashAlg(r.HashAlg)
	}
	sumRaw, _ := json.Marshal(r.ErasedSummary)
	if len(sumRaw) == 0 || string(sumRaw) == "null" {
		sumRaw = []byte("{}")
	}
	return tenant.WithTx(tenant.WithOrg(ctx, r.OrgID), s.Pool, func(tx pgx.Tx) error {
		return tx.QueryRow(ctx, `
INSERT INTO iam.organization_lifecycle_receipt
  (id, org_id, org_name, action, actor_id, justification, erased_summary, receipt_hash, hash_alg)
VALUES ($1,$2,$3,$4,$5,$6,$7,$8,$9)
RETURNING created_at`,
			r.ID, r.OrgID, r.OrgName, r.Action, r.ActorID, r.Justification, sumRaw, r.ReceiptHash, r.HashAlg,
		).Scan(&r.CreatedAt)
	})
}

func (s *PGStore) ListOrganizationLifecycleReceipts(ctx context.Context, orgID string, limit int) ([]OrganizationLifecycleReceipt, error) {
	if limit <= 0 || limit > 200 {
		limit = 50
	}
	readOrg := func(oid string) ([]OrganizationLifecycleReceipt, error) {
		var list []OrganizationLifecycleReceipt
		err := tenant.WithReadTx(tenant.WithOrg(ctx, oid), s.Pool, func(tx pgx.Tx) error {
			rows, err := tx.Query(ctx, `
SELECT id, org_id, org_name, action, actor_id, justification, erased_summary, receipt_hash, hash_alg, created_at
FROM iam.organization_lifecycle_receipt
WHERE org_id = $1
ORDER BY created_at DESC, id DESC LIMIT $2`, oid, limit)
			if err != nil {
				return err
			}
			defer rows.Close()
			for rows.Next() {
				var rec OrganizationLifecycleReceipt
				var raw []byte
				if err := rows.Scan(&rec.ID, &rec.OrgID, &rec.OrgName, &rec.Action, &rec.ActorID,
					&rec.Justification, &raw, &rec.ReceiptHash, &rec.HashAlg, &rec.CreatedAt); err != nil {
					return err
				}
				if len(raw) > 0 {
					_ = json.Unmarshal(raw, &rec.ErasedSummary)
				}
				list = append(list, rec)
			}
			return rows.Err()
		})
		return list, err
	}
	if orgID != "" {
		return readOrg(orgID)
	}
	orgs, err := s.ListOrganizations(ctx)
	if err != nil {
		return nil, err
	}
	var all []OrganizationLifecycleReceipt
	for _, o := range orgs {
		part, perr := readOrg(o.ID)
		if perr != nil {
			return nil, perr
		}
		all = append(all, part...)
	}
	return all, nil
}

func (s *PGStore) RevokeOrganizationSessionsAndPATs(ctx context.Context, orgID string) (int, int, error) {
	ctSess, err := s.Pool.Exec(ctx, `UPDATE iam.session SET revoked_at = now() WHERE org_id = $1 AND revoked_at IS NULL`, orgID)
	if err != nil {
		return 0, 0, err
	}
	ctPAT, err := s.Pool.Exec(ctx, `UPDATE iam.personal_access_token SET revoked_at = now() WHERE org_id = $1 AND revoked_at IS NULL`, orgID)
	if err != nil {
		return int(ctSess.RowsAffected()), 0, err
	}
	return int(ctSess.RowsAffected()), int(ctPAT.RowsAffected()), nil
}

// MeasureOrganizationUsage counts what an organization uses. A figure that cannot be measured is an error, never 0.
func (s *PGStore) MeasureOrganizationUsage(ctx context.Context, orgID string) (*OrganizationUsage, error) {
	q, err := s.GetOrganizationQuota(ctx, orgID)
	if err != nil {
		return nil, err
	}
	u := &OrganizationUsage{OrgID: orgID, Quota: *q}
	now := time.Now().UTC()
	today := time.Date(now.Year(), now.Month(), now.Day(), 0, 0, 0, 0, time.UTC)
	ctx = tenant.WithOrg(ctx, orgID)
	err = tenant.WithReadTx(ctx, s.Pool, func(tx pgx.Tx) error {
		if err := tx.QueryRow(ctx, `SELECT
  (SELECT count(*) FROM iam.user WHERE org_id = $1 AND status <> 'ERASED'),
  (SELECT count(*) FROM iam.session WHERE org_id = $1 AND revoked_at IS NULL AND expires_at > now()),
  (SELECT count(*) FROM iam.personal_access_token WHERE org_id = $1 AND revoked_at IS NULL AND (expires_at IS NULL OR expires_at > now())),
  (SELECT COALESCE(SUM(size_bytes), 0) FROM edits.attachment WHERE org_id = $1 AND status <> 'DELETED')::bigint
    + (SELECT COALESCE(SUM(byte_size), 0) FROM media.document WHERE org_id = $1)::bigint,
  (SELECT COALESCE(SUM(cost_cny), 0) FROM agent.usage_ledger WHERE org_id = $1 AND created_at >= $2)`, orgID, today).
			Scan(&u.Users, &u.ActiveSessions, &u.ActivePATs, &u.StorageBytes, &u.DailyLLMCostCny); err != nil {
			return err
		}
		// The tables of object types; those of links have no _pk.
		rows, err := tx.Query(ctx, `SELECT c.table_name FROM information_schema.columns c
JOIN information_schema.tables t ON t.table_schema = c.table_schema AND t.table_name = c.table_name AND t.table_type = 'BASE TABLE'
WHERE c.table_schema = 'obj' AND c.column_name IN ('_pk', '_org_id', '_deleted')
GROUP BY c.table_name HAVING count(*) = 3`)
		if err != nil {
			return err
		}
		tables, err := pgx.CollectRows(rows, pgx.RowTo[string])
		if err != nil {
			return err
		}
		for _, table := range tables {
			var n int64
			if err := tx.QueryRow(ctx, `SELECT count(*) FROM `+pgx.Identifier{"obj", table}.Sanitize()+` WHERE "_org_id" = $1 AND NOT "_deleted"`, orgID).Scan(&n); err != nil {
				return fmt.Errorf("count objects in obj.%s: %w", table, err)
			}
			u.Objects += n
		}
		return nil
	})
	if err != nil {
		return nil, fmt.Errorf("measure usage of organization %s: %w", orgID, err)
	}
	return u, nil
}

func (s *PGStore) CountOrganizationUsers(ctx context.Context, orgID string) (int64, error) {
	var n int64
	ctx = tenant.WithOrg(ctx, orgID)
	err := tenant.WithReadTx(ctx, s.Pool, func(tx pgx.Tx) error {
		return tx.QueryRow(ctx, `SELECT count(*) FROM iam.user WHERE org_id = $1 AND status <> 'ERASED'`, orgID).Scan(&n)
	})
	return n, err
}
