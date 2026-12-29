package iam

import (
	"context"
	"crypto/tls"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/go-ldap/ldap/v3"
)

// FederationStartURL builds an external OAuth2/OIDC authorization redirect URL with CSRF state.
func (s *Service) FederationStartURL(ctx context.Context, providerID, callbackURL, returnTo string) (string, error) {
	return s.federationStart(ctx, providerID, callbackURL, FederationState{ReturnTo: returnTo})
}

func (s *Service) federationStart(ctx context.Context, providerID, callbackURL string, st FederationState) (string, error) {
	idp, err := s.Store.GetIdentityProvider(ctx, providerID)
	if err != nil {
		return "", err
	}
	if !idp.Enabled {
		return "", errors.New("identity provider is disabled")
	}
	if idp.ProviderType == ProviderLDAP {
		return "", errors.New("LDAP providers authenticate directly via username/password bind")
	}
	authURL, _, _, err := s.resolveOAuthEndpoints(ctx, idp)
	if err != nil {
		return "", err
	}
	clientID := cfgString(idp.Config, "clientId")
	if clientID == "" {
		clientID = cfgString(idp.Config, "corpId")
	}
	if clientID == "" {
		return "", errors.New("provider config missing clientId")
	}
	scopes := cfgStrings(idp.Config, "scopes")
	if len(scopes) == 0 {
		scopes = []string{"openid", "profile", "email"}
	}
	u, err := url.Parse(authURL)
	if err != nil {
		return "", err
	}
	st.State, st.ProviderID, st.ExpiresAt = RandomToken(18), idp.ID, time.Now().UTC().Add(10*time.Minute)
	if err := s.Store.CreateFederationState(ctx, &st); err != nil {
		return "", err
	}
	q := u.Query()
	q.Set("response_type", "code")
	q.Set("client_id", clientID)
	q.Set("redirect_uri", callbackURL)
	q.Set("scope", strings.Join(scopes, " "))
	q.Set("state", st.State)
	if agentID := cfgString(idp.Config, "agentId"); agentID != "" {
		q.Set("agentid", agentID)
	}
	u.RawQuery = q.Encode()
	return u.String(), nil
}

// FederationCallback completes an external OAuth2/OIDC callback, fetches external profile claims,
// performs JIT user provisioning + group mapping if enabled, and returns the resolved IAM identity.
// sessionID is the browser session of the request, if any; completing an account link requires it.
func (s *Service) FederationCallback(ctx context.Context, providerID, code, state, callbackURL, sessionID, ip, ua string) (*ResolvedIdentity, string, error) {
	st, err := s.Store.ConsumeFederationState(ctx, state)
	if err != nil && !errors.Is(err, ErrNotFound) {
		return nil, "", err
	}
	if err != nil || (providerID != "" && st.ProviderID != providerID) {
		return nil, "", errors.New("invalid or expired federation state")
	}
	if st.LinkUserID != "" && (sessionID == "" || SHA256Hex(sessionID) != st.LinkSession) {
		return nil, "", errors.New("linking must be completed in the browser session that started it")
	}
	idp, err := s.Store.GetIdentityProvider(ctx, st.ProviderID)
	if err != nil {
		return nil, "", err
	}
	_, tokenURL, userInfoURL, err := s.resolveOAuthEndpoints(ctx, idp)
	if err != nil {
		return nil, "", err
	}
	secret := ""
	if len(idp.SecretEnc) > 0 {
		b, derr := s.Box.Decrypt(idp.SecretEnc)
		if derr != nil {
			return nil, "", derr
		}
		secret = string(b)
	}
	form := url.Values{
		"grant_type":    {"authorization_code"},
		"code":          {code},
		"redirect_uri":  {callbackURL},
		"client_id":     {cfgString(idp.Config, "clientId")},
		"client_secret": {secret},
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, tokenURL, strings.NewReader(form.Encode()))
	if err != nil {
		return nil, "", err
	}
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.Header.Set("Accept", "application/json")
	resp, err := s.HTTP.Do(req)
	if err != nil {
		return nil, "", fmt.Errorf("token exchange with %s failed: %w", idp.Name, err)
	}
	defer resp.Body.Close()
	tokRaw, _ := io.ReadAll(io.LimitReader(resp.Body, 2<<20))
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return nil, "", fmt.Errorf("provider %s token HTTP %d: %s", idp.Name, resp.StatusCode, strings.TrimSpace(string(tokRaw)))
	}
	var tok struct {
		AccessToken string `json:"access_token"`
		IDToken     string `json:"id_token"`
	}
	_ = json.Unmarshal(tokRaw, &tok)

	profile := map[string]any{}
	if tok.IDToken != "" {
		if claims := ParseUnverifiedJWTClaims(tok.IDToken); claims != nil {
			for k, v := range claims {
				profile[k] = v
			}
		}
	}
	if userInfoURL != "" && tok.AccessToken != "" {
		uireq, _ := http.NewRequestWithContext(ctx, http.MethodGet, userInfoURL, nil)
		uireq.Header.Set("Authorization", "Bearer "+tok.AccessToken)
		uireq.Header.Set("Accept", "application/json")
		if uiresp, uerr := s.HTTP.Do(uireq); uerr == nil {
			defer uiresp.Body.Close()
			if uiresp.StatusCode >= 200 && uiresp.StatusCode < 300 {
				var m map[string]any
				if json.NewDecoder(io.LimitReader(uiresp.Body, 2<<20)).Decode(&m) == nil {
					for k, v := range m {
						profile[k] = v
					}
				}
			}
		}
	}
	extSub := firstNonEmpty(strVal(profile["sub"]), strVal(profile["id"]), strVal(profile["unionId"]), strVal(profile["userid"]), strVal(profile["login"]))
	if extSub == "" {
		return nil, "", errors.New("external identity profile missing subject identifier")
	}
	if st.LinkUserID != "" {
		if err := s.LinkIdentity(ctx, idp, st.LinkUserID, extSub, profile, "", ip, ua); err != nil {
			return nil, "", err
		}
		res, err := s.ResolveIdentity(ctx, st.LinkUserID)
		return res, st.ReturnTo, err
	}
	res, err := s.resolveFederatedUser(ctx, idp, extSub, profile, ip, ua)
	return res, st.ReturnTo, err
}

// AuthenticateLDAP authenticates username/password against an enabled LDAP/AD provider using go-ldap/ldap/v3.
// The directory password replaces the local one; a second factor of the account still applies.
func (s *Service) AuthenticateLDAP(ctx context.Context, providerID, username, password, mfaCode, ip, ua string) (*ResolvedIdentity, error) {
	idp, dn, profile, err := s.bindLDAPUser(ctx, providerID, username, password, ip, ua)
	if err != nil {
		return nil, err
	}
	return s.completeDirectoryLogin(ctx, idp, dn, profile, mfaCode, ip, ua)
}

func (s *Service) completeDirectoryLogin(ctx context.Context, idp *IdentityProvider, dn string, profile map[string]any, mfaCode, ip, ua string) (*ResolvedIdentity, error) {
	res, err := s.resolveFederatedUser(ctx, idp, dn, profile, ip, ua)
	if err != nil {
		return nil, err
	}
	u, err := s.Store.GetUser(ctx, res.User.ID)
	if err != nil {
		return nil, err
	}
	if err := s.verifyCredentials(ctx, u, "", mfaCode, actionDirectoryLogin, ip, ua); err != nil {
		return nil, err
	}
	return res, nil
}

// bindLDAPUser verifies directory credentials and returns the entry's DN and profile.
func (s *Service) bindLDAPUser(ctx context.Context, providerID, username, password, ip, ua string) (*IdentityProvider, string, map[string]any, error) {
	idp, err := s.Store.GetIdentityProvider(ctx, providerID)
	if err != nil {
		return nil, "", nil, err
	}
	if !idp.Enabled || idp.ProviderType != ProviderLDAP {
		return nil, "", nil, errors.New("LDAP provider not enabled")
	}
	conn, err := s.dialLDAP(idp)
	if err != nil {
		return nil, "", nil, err
	}
	defer conn.Close()

	baseDN := cfgString(idp.Config, "baseDn")
	filterTpl := cfgString(idp.Config, "userFilter")
	if filterTpl == "" {
		filterTpl = "(|(uid=%s)(sAMAccountName=%s)(mail=%s))"
	}
	esc := ldap.EscapeFilter(username)
	nArgs := strings.Count(filterTpl, "%s")
	args := make([]any, nArgs)
	for i := range args {
		args[i] = esc
	}
	filter := fmt.Sprintf(filterTpl, args...)

	sr, err := conn.Search(ldap.NewSearchRequest(
		baseDN, ldap.ScopeWholeSubtree, ldap.NeverDerefAliases, 2, 10, false,
		filter, []string{"dn", "uid", "cn", "mail", "sAMAccountName", "displayName", "memberOf"}, nil,
	))
	if err != nil || len(sr.Entries) == 0 {
		s.audit(ctx, idp.OrgID, username, "auth.ldap", "provider", idp.ID, "FAILED", ip, ua, map[string]any{"reason": "user_not_found"})
		return nil, "", nil, ErrInvalidCredentials
	}
	entry := sr.Entries[0]
	if err := conn.Bind(entry.DN, password); err != nil {
		s.audit(ctx, idp.OrgID, username, "auth.ldap", "provider", idp.ID, "FAILED", ip, ua, map[string]any{"reason": "bad_password"})
		return nil, "", nil, ErrInvalidCredentials
	}
	profile := map[string]any{
		"sub":      entry.DN,
		"uid":      firstNonEmpty(entry.GetAttributeValue("uid"), entry.GetAttributeValue("sAMAccountName"), username),
		"mail":     entry.GetAttributeValue("mail"),
		"cn":       firstNonEmpty(entry.GetAttributeValue("displayName"), entry.GetAttributeValue("cn"), username),
		"memberOf": entry.GetAttributeValues("memberOf"),
	}
	return idp, entry.DN, profile, nil
}

// TestIdentityProvider tests connectivity to an external OIDC discovery document or LDAP server.
func (s *Service) TestIdentityProvider(ctx context.Context, providerID string) (map[string]any, error) {
	idp, err := s.Store.GetIdentityProvider(ctx, providerID)
	if err != nil {
		return nil, err
	}
	if idp.ProviderType == ProviderLDAP {
		conn, err := s.dialLDAP(idp)
		if err != nil {
			return nil, err
		}
		defer conn.Close()
		return map[string]any{"status": "OK", "providerType": ProviderLDAP, "url": cfgString(idp.Config, "url")}, nil
	}
	authURL, tokenURL, userInfoURL, err := s.resolveOAuthEndpoints(ctx, idp)
	if err != nil {
		return nil, err
	}
	return map[string]any{
		"status":       "OK",
		"providerType": idp.ProviderType,
		"authorizeUrl": authURL,
		"tokenUrl":     tokenURL,
		"userInfoUrl":  userInfoURL,
	}, nil
}

// LDAPSyncResult summarizes a directory synchronization.
type LDAPSyncResult struct {
	Synced int `json:"syncedUsers"`
	// NeedLink are directory users whose name or email belongs to an existing account they are not linked to.
	NeedLink []string `json:"needLink"`
	// Refused are directory users that got no account.
	Refused []RefusedEntry `json:"refused"`
}

// RefusedEntry is an entry of a directory that was not saved.
type RefusedEntry struct {
	Kind   string `json:"kind"` // group or user
	Name   string `json:"name"`
	Reason string `json:"reason"`
}

// SyncLDAPUsers pulls directory users from an LDAP provider and upserts them into IAM + OpenFGA.
func (s *Service) SyncLDAPUsers(ctx context.Context, providerID, actorID string) (*LDAPSyncResult, error) {
	idp, err := s.Store.GetIdentityProvider(ctx, providerID)
	if err != nil {
		return nil, err
	}
	if idp.ProviderType != ProviderLDAP {
		return nil, errors.New("directory sync is only supported for LDAP providers")
	}
	conn, err := s.dialLDAP(idp)
	if err != nil {
		return nil, err
	}
	defer conn.Close()
	baseDN := cfgString(idp.Config, "baseDn")
	sr, err := conn.Search(ldap.NewSearchRequest(
		baseDN, ldap.ScopeWholeSubtree, ldap.NeverDerefAliases, 500, 15, false,
		"(|(objectClass=inetOrgPerson)(objectClass=person)(objectClass=user))",
		[]string{"dn", "uid", "cn", "mail", "sAMAccountName", "displayName", "memberOf"}, nil,
	))
	if err != nil {
		return nil, err
	}
	out := s.saveDirectoryUsers(ctx, idp, sr.Entries)
	s.audit(ctx, idp.OrgID, actorID, "provider.sync", "provider", idp.ID, "SUCCESS", "", "", map[string]any{"syncedUsers": out.Synced, "needLink": out.NeedLink, "refused": out.Refused})
	return out, nil
}

// saveDirectoryUsers creates accounts for the entries of a directory that have none yet.
func (s *Service) saveDirectoryUsers(ctx context.Context, idp *IdentityProvider, entries []*ldap.Entry) *LDAPSyncResult {
	out := &LDAPSyncResult{NeedLink: []string{}, Refused: []RefusedEntry{}}
	for _, entry := range entries {
		uname := firstNonEmpty(entry.GetAttributeValue("uid"), entry.GetAttributeValue("sAMAccountName"))
		if uname == "" {
			continue
		}
		profile := map[string]any{
			"sub":      entry.DN,
			"uid":      uname,
			"mail":     entry.GetAttributeValue("mail"),
			"cn":       firstNonEmpty(entry.GetAttributeValue("displayName"), entry.GetAttributeValue("cn"), uname),
			"memberOf": entry.GetAttributeValues("memberOf"),
		}
		switch _, err := s.resolveFederatedUser(ctx, idp, entry.DN, profile, "", ""); {
		case err == nil:
			out.Synced++
		case errors.Is(err, ErrFederationLinkRequired):
			out.NeedLink = append(out.NeedLink, uname)
		case !errors.Is(err, ErrAccountDisabled): // there is nothing to do for an account that is disabled here
			out.Refused = append(out.Refused, RefusedEntry{Kind: "user", Name: uname, Reason: err.Error()})
		}
	}
	return out
}

func (s *Service) dialLDAP(idp *IdentityProvider) (*ldap.Conn, error) {
	ldapURL := cfgString(idp.Config, "url")
	if ldapURL == "" {
		return nil, errors.New("LDAP provider config missing url")
	}
	conn, err := ldap.DialURL(ldapURL)
	if err != nil {
		return nil, fmt.Errorf("ldap dial %s: %w", ldapURL, err)
	}
	if useTLS, _ := idp.Config["useStartTls"].(bool); useTLS {
		if err := conn.StartTLS(&tls.Config{MinVersion: tls.VersionTLS12}); err != nil {
			conn.Close()
			return nil, fmt.Errorf("ldap starttls: %w", err)
		}
	}
	bindDN := cfgString(idp.Config, "bindDn")
	bindPass := ""
	if len(idp.SecretEnc) > 0 {
		if b, derr := s.Box.Decrypt(idp.SecretEnc); derr == nil {
			bindPass = string(b)
		}
	}
	if bindDN != "" {
		if err := conn.Bind(bindDN, bindPass); err != nil {
			conn.Close()
			return nil, fmt.Errorf("ldap bind: %w", err)
		}
	}
	return conn, nil
}

func (s *Service) resolveOAuthEndpoints(ctx context.Context, idp *IdentityProvider) (authURL, tokenURL, userInfoURL string, err error) {
	authURL = cfgString(idp.Config, "authorizeUrl")
	tokenURL = cfgString(idp.Config, "tokenUrl")
	userInfoURL = cfgString(idp.Config, "userInfoUrl")
	if authURL != "" && tokenURL != "" {
		return authURL, tokenURL, userInfoURL, nil
	}
	issuer := strings.TrimRight(cfgString(idp.Config, "issuer"), "/")
	if issuer == "" {
		return "", "", "", errors.New("provider config must specify issuer or authorizeUrl/tokenUrl")
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, issuer+"/.well-known/openid-configuration", nil)
	if err != nil {
		return "", "", "", err
	}
	resp, err := s.HTTP.Do(req)
	if err != nil {
		return "", "", "", fmt.Errorf("oidc discovery %s: %w", issuer, err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return "", "", "", fmt.Errorf("oidc discovery %s returned HTTP %d", issuer, resp.StatusCode)
	}
	var doc struct {
		AuthorizationEndpoint string `json:"authorization_endpoint"`
		TokenEndpoint         string `json:"token_endpoint"`
		UserinfoEndpoint      string `json:"userinfo_endpoint"`
	}
	if err := json.NewDecoder(io.LimitReader(resp.Body, 1<<20)).Decode(&doc); err != nil {
		return "", "", "", err
	}
	return firstNonEmpty(authURL, doc.AuthorizationEndpoint), firstNonEmpty(tokenURL, doc.TokenEndpoint), firstNonEmpty(userInfoURL, doc.UserinfoEndpoint), nil
}

// resolveFederatedUser returns the account linked to an external identity, or provisions a new one. An
// existing account with the same username or email is never adopted: the external directory does not prove
// that its user owns the local account, so the owner or an administrator must link them (LinkIdentity).
func (s *Service) resolveFederatedUser(ctx context.Context, idp *IdentityProvider, extSub string, profile map[string]any, ip, ua string) (*ResolvedIdentity, error) {
	if link, err := s.Store.FindUserIdentity(ctx, idp.ID, extSub); err == nil {
		res, rerr := s.ResolveIdentity(ctx, link.UserID)
		if rerr != nil {
			return nil, rerr
		}
		if res.User.Status != UserStatusActive {
			return nil, ErrAccountDisabled
		}
		s.audit(ctx, idp.OrgID, res.User.Username, "auth.federation", "provider", idp.ID, "SUCCESS", ip, ua, map[string]any{"externalSubject": extSub})
		return res, nil
	}
	usernameClaim := firstNonEmpty(idp.ClaimMapping["username"], "preferred_username")
	emailClaim := firstNonEmpty(idp.ClaimMapping["email"], "email")
	displayClaim := firstNonEmpty(idp.ClaimMapping["displayName"], "name")
	groupsClaim := firstNonEmpty(idp.ClaimMapping["groups"], "groups")

	uname := strings.TrimSpace(firstNonEmpty(strVal(profile[usernameClaim]), strVal(profile["email"]), extSub))
	email := strings.TrimSpace(strVal(profile[emailClaim]))
	display := strings.TrimSpace(firstNonEmpty(strVal(profile[displayClaim]), uname))

	for _, name := range []string{uname, email} {
		if name == "" {
			continue
		}
		existing, err := s.Store.GetUserByUsername(ctx, name) // matches usernames and email addresses
		if errors.Is(err, ErrNotFound) {
			continue
		}
		if err != nil {
			return nil, err
		}
		// The administrator finds the external subject to link in this audit entry.
		s.audit(ctx, idp.OrgID, existing.Username, "auth.federation", "provider", idp.ID, "DENIED", ip, ua, map[string]any{"reason": "link_required", "externalSubject": extSub})
		return nil, ErrFederationLinkRequired
	}
	if !idp.JITEnabled {
		return nil, errors.New("federated user does not exist and JIT provisioning is disabled")
	}
	u := &User{
		ID:             "usr-jit-" + RandomToken(6),
		OrgID:          idp.OrgID,
		Username:       uname,
		Email:          email,
		DisplayName:    display,
		Kind:           "USER",
		Status:         UserStatusActive,
		PrimaryGroupID: idp.DefaultGroupID,
		Attributes:     map[string]any{"federatedProvider": idp.Name},
	}
	if err := s.Store.UpsertUser(ctx, u); err != nil {
		if code := refusedNameCode(err); code != "" {
			// The person cannot change the name, so the administrator has to find the reason.
			s.audit(ctx, idp.OrgID, uname, "auth.federation", "provider", idp.ID, "DENIED", ip, ua, map[string]any{"reason": code, "message": err.Error(), "externalSubject": extSub})
		}
		return nil, err
	}
	var gids []string
	if idp.DefaultGroupID != "" {
		gids = append(gids, idp.DefaultGroupID)
	}
	for _, gname := range strSlice(profile[groupsClaim]) {
		if g, gerr := s.Store.GetGroupByName(ctx, idp.OrgID, gname); gerr == nil {
			gids = append(gids, g.ID)
		}
	}
	if len(gids) > 0 {
		_ = s.Store.SetUserGroups(ctx, u.ID, gids)
	}
	s.notifyIAM(ctx, "user_provisioned")
	s.updateOpenFGA(ctx)
	if err := s.Store.UpsertUserIdentity(ctx, &UserIdentity{
		ProviderID:      idp.ID,
		ExternalSubject: extSub,
		UserID:          u.ID,
		RawProfile:      profile,
	}); err != nil {
		return nil, err
	}
	s.audit(ctx, idp.OrgID, u.Username, "auth.federation", "provider", idp.ID, "SUCCESS", ip, ua, map[string]any{"externalSubject": extSub, "jit": true})
	return s.ResolveIdentity(ctx, u.ID)
}

// SCIMSyncRequest supports enterprise HR/OA batch upsert of departments and employees.
type SCIMSyncRequest struct {
	OrgID  string `json:"orgId"`
	Groups []struct {
		Name        string `json:"name"`
		DisplayName string `json:"displayName"`
		ParentName  string `json:"parentName"`
		Clearance   string `json:"clearance"`
		ExternalID  string `json:"externalId"`
	} `json:"groups"`
	Users []struct {
		Username    string         `json:"username"`
		Email       string         `json:"email"`
		DisplayName string         `json:"displayName"`
		Status      string         `json:"status"`
		Groups      []string       `json:"groups"`
		Attributes  map[string]any `json:"attributes"`
	} `json:"users"`
}

// ErrUserInOtherOrganization reports a directory entry whose username belongs to another organization.
var ErrUserInOtherOrganization = errors.New("the username belongs to an account of another organization")

// DirectorySyncResult summarizes a batch of a directory.
type DirectorySyncResult struct {
	GroupsUpserted int `json:"groupsUpserted"`
	UsersUpserted  int `json:"usersUpserted"`
	// FGATuples counts what was written to and deleted from OpenFGA.
	FGATuples int `json:"fgaTuples"`
	// Refused are the entries whose name is not allowed. The others are saved nevertheless, so that a new entry with a bad
	// name does not keep somebody who leaves from being disabled.
	Refused []RefusedEntry `json:"refused"`
}

// SyncSCIM performs batch idempotent HR/OA upsert and pushes updates to OpenFGA + NOTIFY iam_events.
func (s *Service) SyncSCIM(ctx context.Context, req SCIMSyncRequest, actorID string) (*DirectorySyncResult, error) {
	orgID := req.OrgID
	if orgID == "" {
		orgID = "default"
	}
	out := &DirectorySyncResult{Refused: []RefusedEntry{}}
	for _, g := range req.Groups {
		if strings.TrimSpace(g.Name) == "" {
			continue
		}
		parentID, parentPath := "", ""
		if g.ParentName != "" {
			if p, err := s.Store.GetGroupByName(ctx, orgID, g.ParentName); err == nil {
				parentID, parentPath = p.ID, p.Path
			}
		}
		cur, err := s.Store.GetGroupByName(ctx, orgID, g.Name)
		id := "grp-" + g.Name
		if err == nil {
			id = cur.ID
		} else if taken, terr := s.Store.GetGroup(ctx, id); terr == nil && taken.OrgID != orgID {
			id = "grp-" + orgID + "-" + g.Name
		}
		grp := &Group{
			ID:          id,
			OrgID:       orgID,
			ParentID:    parentID,
			Name:        g.Name,
			DisplayName: firstNonEmpty(g.DisplayName, g.Name),
			Path:        ComputeGroupPath(parentPath, g.Name),
			Clearance:   firstNonEmpty(g.Clearance, ClearanceInternal),
			ExternalID:  g.ExternalID,
		}
		if err := s.Store.UpsertGroup(ctx, grp); refusedNameCode(err) != "" {
			out.Refused = append(out.Refused, RefusedEntry{Kind: "group", Name: g.Name, Reason: err.Error()})
			continue
		} else if err != nil {
			return nil, err
		}
		out.GroupsUpserted++
	}
	for _, uin := range req.Users {
		if strings.TrimSpace(uin.Username) == "" {
			continue
		}
		cur, err := s.Store.GetUserByUsername(ctx, uin.Username)
		var u *User
		if err == nil {
			if cur.OrgID != orgID {
				return nil, fmt.Errorf("%w: %s", ErrUserInOtherOrganization, uin.Username)
			}
			u = cur
			u.Email = firstNonEmpty(uin.Email, u.Email)
			u.DisplayName = firstNonEmpty(uin.DisplayName, u.DisplayName)
			if uin.Status != "" {
				u.Status = uin.Status
			}
			if uin.Attributes != nil {
				u.Attributes = uin.Attributes
			}
		} else {
			u = &User{
				ID:          "usr-scim-" + RandomToken(6),
				OrgID:       orgID,
				Username:    uin.Username,
				Email:       uin.Email,
				DisplayName: firstNonEmpty(uin.DisplayName, uin.Username),
				Kind:        "USER",
				Status:      firstNonEmpty(uin.Status, UserStatusActive),
				Attributes:  uin.Attributes,
			}
		}
		if err := s.Store.UpsertUser(ctx, u); refusedNameCode(err) != "" {
			out.Refused = append(out.Refused, RefusedEntry{Kind: "user", Name: uin.Username, Reason: err.Error()})
			continue
		} else if err != nil {
			return nil, err
		}
		if len(uin.Groups) > 0 {
			var gids []string
			for _, gname := range uin.Groups {
				if g, gerr := s.Store.GetGroupByName(ctx, orgID, gname); gerr == nil {
					gids = append(gids, g.ID)
				}
			}
			if err := s.Store.SetUserGroups(ctx, u.ID, gids); err != nil {
				return nil, err
			}
		}
		out.UsersUpserted++
	}
	s.notifyIAM(ctx, "scim_sync")
	synced := s.updateOpenFGA(ctx)
	out.FGATuples = synced.Written + synced.Deleted
	s.audit(ctx, orgID, actorID, "scim.sync", "organization", orgID, "SUCCESS", "", "", map[string]any{
		"groupsUpserted": out.GroupsUpserted,
		"usersUpserted":  out.UsersUpserted,
		"fgaTuples":      out.FGATuples,
		"refused":        out.Refused,
	})
	return out, nil
}

func cfgString(m map[string]any, key string) string {
	if m == nil {
		return ""
	}
	s, _ := m[key].(string)
	return strings.TrimSpace(s)
}

func cfgStrings(m map[string]any, key string) []string {
	if m == nil {
		return nil
	}
	return strSlice(m[key])
}

func strVal(v any) string {
	switch x := v.(type) {
	case string:
		return x
	case float64:
		return fmt.Sprintf("%.0f", x)
	default:
		return ""
	}
}

func strSlice(v any) []string {
	switch x := v.(type) {
	case []string:
		return x
	case []any:
		out := make([]string, 0, len(x))
		for _, item := range x {
			if s, ok := item.(string); ok && s != "" {
				out = append(out, s)
			}
		}
		return out
	case string:
		if x == "" {
			return nil
		}
		return strings.Fields(x)
	default:
		return nil
	}
}

func firstNonEmpty(vals ...string) string {
	for _, v := range vals {
		if strings.TrimSpace(v) != "" {
			return strings.TrimSpace(v)
		}
	}
	return ""
}
