package iam

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"strings"
)

// ErrNoAdministrator reports that no active administrator exists and none was configured.
var ErrNoAdministrator = errors.New("no active administrator exists")

// Credentials shipped with the demonstration dataset. They are public, so production deployments
// must not keep them.
const (
	publishedDemoPassword      = "Ontology@2026"
	publishedAgentClientID     = "ontology-agent-delegator"
	publishedAgentClientSecret = "ontology-mcp-secret"
)

// platformOrgID is the organization of the operator. Its administrators administer every organization;
// administrators of any other organization administer only their own.
const platformOrgID = "default"

// consoleClientID is the OAuth client of the platform console.
const consoleClientID = "ontology-console"

// BootstrapOptions describes the first administrator of a deployment without demonstration data.
type BootstrapOptions struct {
	Username   string
	Password   string
	ConsoleURL string // optional: registered as the console's OAuth redirect
}

// BootstrapAdmin creates the platform organization, built-in roles, the administrator group, the console
// and CLI clients, and the first administrator. It does nothing when an active administrator exists, so a
// changed password or a renamed account is never reset by a restart.
func (s *Service) BootstrapAdmin(ctx context.Context, o BootstrapOptions) (created bool, err error) {
	has, err := s.hasActiveAdministrator(ctx)
	if err != nil || has {
		return false, err
	}
	username := strings.TrimSpace(o.Username)
	if username == "" && o.Password == "" {
		return false, ErrNoAdministrator
	}
	if username == "" || o.Password == "" {
		return false, errors.New("the first administrator needs both a username and a password")
	}
	if err := ValidatePasswordPolicy(o.Password, DefaultPasswordPolicy()); err != nil {
		return false, fmt.Errorf("first administrator: %w", err)
	}
	if o.Password == publishedDemoPassword {
		return false, errors.New("first administrator: the password of the demonstration accounts must not be used")
	}
	if _, err := s.Store.GetUserByUsername(ctx, username); err == nil {
		return false, fmt.Errorf("account %q exists but is not an active administrator; choose another username", username)
	} else if !errors.Is(err, ErrNotFound) {
		return false, err
	}

	if _, err := s.Store.GetOrganization(ctx, platformOrgID); errors.Is(err, ErrNotFound) {
		if err := s.Store.UpsertOrganization(ctx, &Organization{
			ID: platformOrgID, Name: platformOrgID, DisplayName: "Ontology Platform", Status: "ACTIVE",
			PasswordPolicy: DefaultPasswordPolicy(), AccessTokenTTLS: 900, RefreshTokenTTLS: 604800, AllowedOntologies: []string{},
		}); err != nil {
			return false, err
		}
	} else if err != nil {
		return false, err
	}
	for _, g := range []Group{
		{ID: "grp-sys-admin", OrgID: platformOrgID, Name: "sys_admin", DisplayName: "Platform administrators", Path: "/sys_admin", Clearance: ClearanceRestricted},
		{ID: "grp-approvers", OrgID: platformOrgID, Name: "approvers", DisplayName: "Approvers", Path: "/approvers", Clearance: ClearanceConfidential},
		{ID: "grp-auditors", OrgID: platformOrgID, Name: "auditors", DisplayName: "Auditors", Path: "/auditors", Clearance: ClearanceInternal},
	} {
		if _, err := s.Store.GetGroup(ctx, g.ID); errors.Is(err, ErrNotFound) {
			if err := s.Store.UpsertGroup(ctx, &g); err != nil {
				return false, err
			}
		}
	}
	for _, r := range builtinRoles() {
		if _, err := s.Store.GetRole(ctx, r.ID); errors.Is(err, ErrNotFound) {
			if err := s.Store.UpsertRole(ctx, &r); err != nil {
				return false, err
			}
		}
	}
	for _, a := range []RoleAssignment{
		{RoleID: "role-platform-admin", SubjectType: "group", SubjectID: "grp-sys-admin"},
		{RoleID: "role-marking-admin", SubjectType: "group", SubjectID: "grp-sys-admin"},
		{RoleID: "role-business-approver", SubjectType: "group", SubjectID: "grp-approvers"},
	} {
		if err := s.Store.AddRoleAssignment(ctx, a); err != nil {
			return false, err
		}
	}
	if err := s.ensureBootstrapClients(ctx, o.ConsoleURL); err != nil {
		return false, err
	}

	hash, err := HashPassword(o.Password)
	if err != nil {
		return false, err
	}
	// A fixed ID makes two replicas that start together write the same row.
	admin := &User{ID: "usr-bootstrap-admin", OrgID: platformOrgID, Username: username, DisplayName: username, Kind: "USER",
		Status: UserStatusActive, PasswordHash: hash, PrimaryGroupID: "grp-sys-admin", Clearance: ClearanceRestricted}
	if err := s.Store.UpsertUser(ctx, admin); err != nil {
		return false, err
	}
	if err := s.Store.SetUserGroups(ctx, admin.ID, []string{"grp-sys-admin"}); err != nil {
		return false, err
	}
	for _, g := range []PermissionGrant{
		{ID: "grt-org-admin", OrgID: platformOrgID, SubjectType: "role", SubjectID: "role-platform-admin", ObjectType: "organization", ObjectID: platformOrgID, Relation: "admin", CreatedBy: "system"},
		{ID: "grt-res-iam-admin", OrgID: platformOrgID, SubjectType: "role", SubjectID: "role-platform-admin", ObjectType: "resource", ObjectID: "iam_admin", Relation: "grant", CreatedBy: "system"},
	} {
		if err := s.Store.CreatePermissionGrant(ctx, &g); err != nil {
			return false, err
		}
	}
	if _, err := s.SyncAllToOpenFGA(ctx); err != nil {
		// The administrator can sign in without the tuples and repeat the sync from the console.
		slog.Error("administrator created, but its OpenFGA tuples are missing; run POST /api/v1/iam/fga/sync", "err", err)
	}
	s.audit(ctx, platformOrgID, username, "user.bootstrap_admin", "user", username, "SUCCESS", "", "", nil)
	s.notifyIAM(ctx, "administrator_bootstrapped")
	return true, nil
}

func (s *Service) ensureBootstrapClients(ctx context.Context, consoleURL string) error {
	consoleURL, redirects, logouts := consoleAddresses(consoleURL)
	for _, a := range []Application{
		{
			ClientID: consoleClientID, OrgID: platformOrgID, Name: "ontology-console", DisplayName: "Ontology Console",
			ClientType: "PUBLIC", RedirectURIs: redirects, PostLogoutURIs: logouts, HomepageURL: consoleURL,
			GrantTypes:    []string{GrantAuthorizationCode, GrantRefreshToken},
			AllowedScopes: []string{"openid", "profile", "email", "groups", "offline_access", "ontology:read", "ontology:write", "iam:admin"},
			RequirePKCE:   true, Enabled: true,
		},
		{
			ClientID: "ontology-cli", OrgID: platformOrgID, Name: "ontology-cli", DisplayName: "ontoctl & onto-agent CLI",
			ClientType: "PUBLIC", RedirectURIs: []string{}, PostLogoutURIs: []string{},
			GrantTypes:    []string{GrantDeviceCode, GrantRefreshToken},
			AllowedScopes: []string{"openid", "profile", "email", "groups", "offline_access", "ontology:read", "ontology:write", "iam:admin"},
			Enabled:       true,
		},
	} {
		if _, err := s.Store.GetApplication(ctx, a.ClientID); errors.Is(err, ErrNotFound) {
			if err := s.Store.UpsertApplication(ctx, &a); err != nil {
				return err
			}
		}
	}
	return nil
}

func (s *Service) hasActiveAdministrator(ctx context.Context) (bool, error) {
	users, err := s.Store.ListUsers(ctx, platformOrgID)
	if err != nil {
		return false, err
	}
	for _, u := range users {
		if u.Status == UserStatusDisabled || u.Kind != "USER" {
			continue
		}
		res, err := s.ResolveIdentity(ctx, u.ID)
		if err != nil {
			return false, err
		}
		if containsStr(res.EffectiveGroups, "sys_admin") || containsStr(res.Roles, "platform_admin") {
			return true, nil
		}
	}
	return false, nil
}

// PublishedCredentialsInUse lists active accounts and clients that still accept the credentials shipped
// with the demonstration dataset.
func (s *Service) PublishedCredentialsInUse(ctx context.Context) ([]string, error) {
	var out []string
	for _, seeded := range demoAccountIDs {
		u, err := s.Store.GetUser(ctx, seeded)
		if errors.Is(err, ErrNotFound) {
			continue
		}
		if err != nil {
			return nil, err
		}
		if u.Status != UserStatusDisabled && VerifyPassword(publishedDemoPassword, u.PasswordHash) {
			out = append(out, "user:"+u.Username)
		}
	}
	app, err := s.Store.GetApplication(ctx, publishedAgentClientID)
	if err != nil && !errors.Is(err, ErrNotFound) {
		return nil, err
	}
	if err == nil && app.Enabled && VerifyPassword(publishedAgentClientSecret, app.ClientSecretHash) {
		out = append(out, "client:"+app.ClientID)
	}
	return out, nil
}

var demoAccountIDs = []string{
	"usr-sys-admin", "usr-alice", "usr-finance-zhang", "usr-sales-li", "usr-reviewer-chen", "usr-kb-admin-zhao",
	"usr-ops-wang", "usr-collab-wang", "usr-app-admin-sun", "usr-sys-admin-lin", "usr-bob",
}

// consoleAddresses returns the address of the console without a slash at the end, and where the browser may go from
// there after signing in and out.
func consoleAddresses(consoleURL string) (home string, redirects, logouts []string) {
	home = strings.TrimRight(strings.TrimSpace(consoleURL), "/")
	if home == "" {
		return "", []string{}, []string{}
	}
	return home, []string{home + "/auth/callback", home + "/"}, []string{home + "/"}
}

// RegisterConsole lets users sign in to the console at consoleURL, which may have been configured or changed after the
// first administrator was created. It only adds what is missing: addresses and settings of an administrator stay, and a
// client that was deleted is not created again.
func (s *Service) RegisterConsole(ctx context.Context, consoleURL string) (changed bool, err error) {
	home, redirects, logouts := consoleAddresses(consoleURL)
	if home == "" {
		return false, nil
	}
	app, err := s.Store.GetApplication(ctx, consoleClientID)
	if errors.Is(err, ErrNotFound) {
		return false, nil
	} else if err != nil {
		return false, err
	}
	add := func(to *[]string, uris []string) {
		for _, u := range uris {
			if !slices.Contains(*to, u) {
				*to = append(slices.Clone(*to), u)
				changed = true
			}
		}
	}
	add(&app.RedirectURIs, redirects)
	add(&app.PostLogoutURIs, logouts)
	if !changed {
		return false, nil
	}
	if app.HomepageURL == "" {
		app.HomepageURL = home
	}
	if err := s.Store.UpsertApplication(ctx, app); err != nil {
		return false, err
	}
	s.audit(ctx, app.OrgID, "system", "application.upsert", "application", app.ClientID, "SUCCESS", "", "", map[string]any{"consoleUrl": home})
	return true, nil
}
