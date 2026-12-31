package iam

import (
	"context"
	"crypto"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/netip"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/acme/ontology/internal/audit"
	"github.com/acme/ontology/internal/auth"
	"github.com/acme/ontology/internal/authz"
	"github.com/acme/ontology/internal/notify"
	"github.com/acme/ontology/internal/platform/metrics"
	"github.com/acme/ontology/internal/spec"
)

// Service orchestrates identity management, OIDC/OAuth2 token issuance, MFA,
// dynamic clearances, real-time revocation, federation, and pure-OpenFGA synchronization.
type Service struct {
	Store                  Store
	Compliance             ComplianceStore
	SecurityGovernance     SecurityGovernanceStore
	CipherLicenses         CipherLicenseStore
	Purposes               PurposeStore
	DeclassifyGrants       DeclassifyGrantStore
	EmergencyAccess        EmergencyAccessStore
	ServicePrincipalGrants ServicePrincipalGrantStore
	Notify                 *notify.Service
	OntologyLoader         func(ctx context.Context, orgID, ontology string) (*spec.CompiledOntology, error)
	Archiver               *audit.Archiver
	SIEM                   *audit.SIEMManager
	Box                    *SecretBox
	FGA                    *FGABridge
	Issuer                 string // e.g. http://127.0.0.1:8087
	Audiences              []string
	HTTP                   *http.Client
	// ServiceToken authenticates platform services on the policy endpoints. Empty keeps them closed.
	ServiceToken string
	DemoEnabled  bool // deployment switch for demo quick-login; the organization must enable it too
	// Approvals finds the approved requests IssueForApproval issues tokens for. Nil issues none.
	Approvals ApprovedRequests
	// TrustedProxies are the reverse proxies whose X-Forwarded-For names the client. Empty: none.
	TrustedProxies []netip.Prefix

	tuplesOnce sync.Once
	tuples     *tupleSync // use tupleSync()

	keyMu      sync.RWMutex
	activeKey  *SigningKey
	activeSign crypto.Signer
	verifier   *auth.Verifier
}

// NewService constructs a Service and ensures at least one ACTIVE signing key exists.
func NewService(ctx context.Context, store Store, box *SecretBox, fga *FGABridge, issuer string, audiences []string) (*Service, error) {
	if store == nil {
		return nil, errors.New("store is required")
	}
	if box == nil {
		return nil, errors.New("secret box is required")
	}
	issuer = strings.TrimRight(strings.TrimSpace(issuer), "/")
	if issuer == "" {
		issuer = "http://127.0.0.1:8087"
	}
	if len(audiences) == 0 {
		audiences = []string{"ontology-platform", "ontology-api", "ontology-console", "enterprise-workbench", "supply-chain-app", "mro-app", "ontology-cli"}
	}
	var comp ComplianceStore
	var secGov SecurityGovernanceStore
	var cipherLics CipherLicenseStore
	var purposes PurposeStore
	var declassifyGrants DeclassifyGrantStore
	var emergency EmergencyAccessStore
	if pg, ok := store.(*PGStore); ok && pg != nil && pg.Pool != nil {
		comp = NewPGComplianceStore(pg.Pool)
		secGov = NewPGSecurityGovernanceStore(pg.Pool)
		cipherLics = NewPGCipherLicenseStore(pg.Pool)
		purposes = NewPGPurposeStore(pg.Pool)
		declassifyGrants = NewPGDeclassifyGrantStore(pg.Pool)
		emergency = NewPGEmergencyAccessStore(pg.Pool)
	} else {
		comp = NewMemoryComplianceStore()
		secGov = NewMemSecurityGovernanceStore()
		cipherLics = NewMemCipherLicenseStore()
		purposes = NewMemPurposeStore()
		declassifyGrants = NewMemDeclassifyGrantStore()
		emergency = NewMemEmergencyAccessStore()
	}
	s := &Service{
		Store:              store,
		Compliance:         comp,
		SecurityGovernance: secGov,
		CipherLicenses:     cipherLics,
		Purposes:           purposes,
		DeclassifyGrants:   declassifyGrants,
		EmergencyAccess:    emergency,
		Box:                box,
		FGA:                fga,
		Issuer:             issuer,
		Audiences:          audiences,
		HTTP:               &http.Client{Timeout: 10 * time.Second},
	}
	if pg, ok := store.(*PGStore); ok && pg != nil && pg.Pool != nil {
		s.Approvals = pgApprovedRequests{pg.Pool}
	}
	if err := s.EnsureSigningKey(ctx, s.Box.Profile().DefaultSigningAlg()); err != nil {
		return nil, err
	}
	return s, nil
}

// ActiveSigningKeyInfo returns the currently active signing key ID and algorithm (RS256, ES256, or SM2).
func (s *Service) ActiveSigningKeyInfo() (kid, alg string) {
	s.keyMu.RLock()
	defer s.keyMu.RUnlock()
	if s.activeKey == nil {
		return "", s.Box.Profile().DefaultSigningAlg()
	}
	return s.activeKey.KID, s.activeKey.Alg
}

// EnsureSigningKey ensures an ACTIVE signing key exists and caches it in memory.
func (s *Service) EnsureSigningKey(ctx context.Context, alg string) error {
	keys, err := s.Store.ListSigningKeys(ctx)
	if err != nil {
		return err
	}
	for i := range keys {
		if keys[i].Status == KeyStatusActive {
			signer, err := ParsePrivateKey(&keys[i], s.Box)
			if err != nil {
				return err
			}
			s.keyMu.Lock()
			s.activeKey = &keys[i]
			s.activeSign = signer
			s.keyMu.Unlock()
			return nil
		}
	}
	sk, err := GenerateSigningKey(alg, s.Box)
	if err != nil {
		return err
	}
	if err := s.Store.CreateSigningKey(ctx, sk); err != nil {
		return err
	}
	signer, err := ParsePrivateKey(sk, s.Box)
	if err != nil {
		return err
	}
	s.keyMu.Lock()
	s.activeKey = sk
	s.activeSign = signer
	s.keyMu.Unlock()
	return nil
}

// RotateSigningKey creates a new ACTIVE signing key and transitions previous ACTIVE keys to VERIFY_ONLY
// so already-issued tokens remain verifiable until expiry (zero-downtime rotation).
func (s *Service) RotateSigningKey(ctx context.Context, alg, actorID string) (*SigningKey, error) {
	if alg == "" {
		alg = s.Box.Profile().DefaultSigningAlg()
	}
	newKey, err := GenerateSigningKey(alg, s.Box)
	if err != nil {
		return nil, err
	}
	signer, err := ParsePrivateKey(newKey, s.Box)
	if err != nil {
		return nil, err
	}
	existing, err := s.Store.ListSigningKeys(ctx)
	if err != nil {
		return nil, err
	}
	if err := s.Store.CreateSigningKey(ctx, newKey); err != nil {
		return nil, err
	}
	now := time.Now().UTC()
	for _, k := range existing {
		if k.Status == KeyStatusActive {
			_ = s.Store.UpdateSigningKeyStatus(ctx, k.KID, KeyStatusVerifyOnly, &now)
		}
	}
	s.keyMu.Lock()
	s.activeKey = newKey
	s.activeSign = signer
	s.keyMu.Unlock()
	s.audit(ctx, "default", actorID, "key.rotate", "signing_key", newKey.KID, "SUCCESS", "", "", map[string]any{"alg": alg})
	s.notifyIAM(ctx, "keys_rotated")
	return newKey, nil
}

// JWKS returns all ACTIVE and VERIFY_ONLY public JWKs.
func (s *Service) JWKS(ctx context.Context) ([]json.RawMessage, error) {
	keys, err := s.Store.ListSigningKeys(ctx)
	if err != nil {
		return nil, err
	}
	out := make([]json.RawMessage, 0, len(keys))
	for _, k := range keys {
		if k.Status == KeyStatusActive || k.Status == KeyStatusVerifyOnly {
			out = append(out, k.PublicJWK)
		}
	}
	return out, nil
}

func (s *Service) notifyIAM(ctx context.Context, payload string) {
	_ = s.Store.Notify(ctx, EventsChannel, payload)
}

func (s *Service) audit(ctx context.Context, orgID, actorID, action, targetType, targetID, outcome, ip, ua string, detail map[string]any) {
	_ = s.Store.InsertAuditLog(ctx, &AuditLog{
		OrgID:      orgID,
		ActorID:    actorID,
		Action:     action,
		TargetType: targetType,
		TargetID:   targetID,
		Outcome:    outcome,
		IPAddr:     ip,
		UserAgent:  ua,
		Detail:     detail,
	})
}

// ---------- User Resolution, Clearance & Group Tree ----------

var clearanceRank = map[string]int{
	ClearancePublic:       0,
	ClearanceInternal:     1,
	ClearanceConfidential: 2,
	ClearanceRestricted:   3,
}

func higherClearance(a, b string) string {
	if clearanceRank[b] > clearanceRank[a] {
		return b
	}
	if a == "" {
		return ClearanceInternal
	}
	return a
}

// ResolvedIdentity holds the computed groups (including parent departments), roles, clearance, CBAC markings,
// PBAC purposes, and any active Break-Glass emergency session of a user.
type ResolvedIdentity struct {
	User                        *User
	Org                         *Organization
	DirectGroups                []Group
	EffectiveGroupIDs           []string
	EffectiveGroups             []string
	Roles                       []string
	EffectiveClearance          string
	EffectiveMarkings           []string
	EffectiveDeclassifyMarkings []string
	EffectivePurposes           []string
	EmergencySessionID          string
}

// ResolveIdentity expands a user's direct + ancestor groups, roles, and effective sensitivity clearance.
func (s *Service) ResolveIdentity(ctx context.Context, userID string) (*ResolvedIdentity, error) {
	u, err := s.Store.GetUser(ctx, userID)
	if err != nil {
		return nil, err
	}
	org, err := s.Store.GetOrganization(ctx, u.OrgID)
	if err != nil {
		org = &Organization{ID: u.OrgID, Name: u.OrgID, AccessTokenTTLS: 900, RefreshTokenTTLS: 604800, PasswordPolicy: DefaultPasswordPolicy()}
	}
	allGroups, err := s.Store.ListGroups(ctx, u.OrgID)
	if err != nil {
		return nil, err
	}
	byID := make(map[string]Group, len(allGroups))
	for _, g := range allGroups {
		byID[g.ID] = g
	}
	direct, err := s.Store.GetUserGroups(ctx, u.ID)
	if err != nil {
		return nil, err
	}
	seenID := map[string]bool{}
	seenName := map[string]bool{}
	var effIDs, effNames []string
	clearance := ClearanceInternal
	if u.Clearance != "" {
		clearance = higherClearance(clearance, u.Clearance)
	}
	addGroupAndParents := func(start Group) {
		cur := start
		for hops := 0; hops < 16; hops++ {
			if !seenID[cur.ID] {
				seenID[cur.ID] = true
				effIDs = append(effIDs, cur.ID)
			}
			if !seenName[cur.Name] {
				seenName[cur.Name] = true
				effNames = append(effNames, cur.Name)
			}
			clearance = higherClearance(clearance, cur.Clearance)
			if cur.ParentID == "" {
				break
			}
			parent, ok := byID[cur.ParentID]
			if !ok {
				break
			}
			cur = parent
		}
	}
	for _, g := range direct {
		addGroupAndParents(g)
	}
	if u.PrimaryGroupID != "" {
		if pg, ok := byID[u.PrimaryGroupID]; ok {
			addGroupAndParents(pg)
		}
	}
	sort.Strings(effNames)
	roles, err := s.Store.ListRolesForUser(ctx, u.ID, effIDs)
	if err != nil {
		return nil, err
	}
	roleIDs := make([]string, 0, len(roles))
	roleNames := make([]string, 0, len(roles))
	for _, r := range roles {
		roleIDs = append(roleIDs, r.ID)
		roleNames = append(roleNames, r.Name)
	}
	sort.Strings(roleNames)
	markings, err := s.Store.ListMarkingsForPrincipal(ctx, u.OrgID, u.ID, effIDs)
	if err != nil {
		return nil, err
	}
	sort.Strings(markings)

	// Merge active non-expired Just-In-Time (JIT) temporary privilege elevations dynamically.
	if s.Compliance != nil {
		if activeJITs, jerr := s.Compliance.ListActiveJITElevations(ctx, u.OrgID, u.ID, u.Username); jerr == nil && len(activeJITs) > 0 {
			roleSet := map[string]bool{}
			for _, rn := range roleNames {
				roleSet[rn] = true
			}
			markSet := map[string]bool{}
			for _, mk := range markings {
				markSet[mk] = true
			}
			for _, jit := range activeJITs {
				if jit.TargetClearance != "" {
					clearance = higherClearance(clearance, jit.TargetClearance)
				}
				for _, r := range jit.TargetRoles {
					if r = strings.TrimSpace(r); r != "" && !roleSet[r] {
						roleSet[r] = true
						roleNames = append(roleNames, r)
					}
				}
				for _, mk := range jit.TargetMarkings {
					if mk = strings.TrimSpace(mk); mk != "" && !markSet[mk] {
						markSet[mk] = true
						markings = append(markings, mk)
					}
				}
			}
			sort.Strings(roleNames)
			sort.Strings(markings)
		}
	}

	// Merge active non-expired Break-Glass emergency session roles & markings dynamically.
	var emergencySessionID string
	if emg, eerr := s.activeEmergencySessionForUser(ctx, u.OrgID, u.ID, u.Username, time.Now().UTC()); eerr == nil && emg != nil {
		emergencySessionID = emg.ID
		roleSet := map[string]bool{}
		for _, rn := range roleNames {
			roleSet[rn] = true
		}
		markSet := map[string]bool{}
		for _, mk := range markings {
			markSet[mk] = true
		}
		for _, r := range emg.GrantedRoles {
			if r = strings.TrimSpace(r); r != "" && !roleSet[r] {
				roleSet[r] = true
				roleNames = append(roleNames, r)
			}
		}
		for _, mk := range emg.GrantedMarkings {
			if mk = strings.TrimSpace(mk); mk != "" && !markSet[mk] {
				markSet[mk] = true
				markings = append(markings, mk)
			}
		}
		sort.Strings(roleNames)
		sort.Strings(markings)
	}
	effectivePurposes := s.EffectivePurposesForUser(ctx, u.OrgID, u.ID, u.Username, effIDs, effNames)
	effectiveDeclassify, err := s.declassifyStore().ListDeclassifyMarkingsForPrincipal(
		ctx, u.OrgID, u.ID, u.Username, effIDs, effNames, roleIDs, roleNames,
	)
	if err != nil {
		return nil, err
	}

	uCopy := *u
	uCopy.Groups = effNames
	uCopy.GroupIDs = effIDs
	uCopy.Roles = roleNames
	uCopy.EffectiveClearance = clearance
	uCopy.Markings = markings
	uCopy.DeclassifyMarkings = effectiveDeclassify
	return &ResolvedIdentity{
		User:                        &uCopy,
		Org:                         org,
		DirectGroups:                direct,
		EffectiveGroupIDs:           effIDs,
		EffectiveGroups:             effNames,
		Roles:                       roleNames,
		EffectiveClearance:          clearance,
		EffectiveMarkings:           markings,
		EffectiveDeclassifyMarkings: effectiveDeclassify,
		EffectivePurposes:           effectivePurposes,
		EmergencySessionID:          emergencySessionID,
	}, nil
}

// ---------- Authentication, MFA & Lockout ----------

var (
	ErrInvalidCredentials = errors.New("invalid username or password")
	ErrAccountDisabled    = errors.New("account is disabled")
	ErrAccountLocked      = errors.New("account is temporarily locked due to failed login attempts")
	ErrMFARequired        = errors.New("MFA verification code is required")
	ErrInvalidMFA         = errors.New("invalid MFA verification code")
	ErrNoLocalCredentials = errors.New("the account has no local password; ask an administrator")
)

// Credential checks, as recorded in the audit log.
const (
	actionLogin          = "auth.login"
	actionReauthenticate = "auth.reauthenticate"
	actionDirectoryLogin = "auth.ldap_login"
)

// AuthenticateUser verifies password (with lockout protection) and TOTP/recovery MFA if enabled.
func (s *Service) AuthenticateUser(ctx context.Context, username, password, mfaCode, ip, ua string) (*ResolvedIdentity, error) {
	u, err := s.Store.GetUserByUsername(ctx, strings.TrimSpace(username))
	if err != nil {
		s.audit(ctx, "", username, "auth.login", "user", username, "FAILED", ip, ua, map[string]any{"reason": "not_found"})
		return nil, ErrInvalidCredentials
	}
	if err := s.verifyCredentials(ctx, u, password, mfaCode, actionLogin, ip, ua); err != nil {
		return nil, err
	}
	now := time.Now().UTC()
	u.LastLoginAt = &now
	_ = s.Store.UpsertUser(ctx, u)
	return s.ResolveIdentity(ctx, u.ID)
}

// Reauthenticate proves that the holder of a session also knows the account's credentials. Sensitive account
// changes require it, so a stolen session alone cannot take the account over. Accounts without a local
// password prove themselves with their second factor.
func (s *Service) Reauthenticate(ctx context.Context, userID, password, mfaCode, ip, ua string) error {
	u, err := s.Store.GetUser(ctx, userID)
	if err != nil {
		return err
	}
	if u.PasswordHash == "" && !u.MFAEnabled {
		return ErrNoLocalCredentials
	}
	return s.verifyCredentials(ctx, u, password, mfaCode, actionReauthenticate, ip, ua)
}

// verifyCredentials checks status, lockout, password and second factor of u, counting failures towards the
// lockout. It updates u in the store and records the outcome as action.
func (s *Service) verifyCredentials(ctx context.Context, u *User, password, mfaCode, action, ip, ua string) error {
	if err := s.ensureOrgActive(ctx, u.OrgID); err != nil {
		metrics.CountIAMAuthAttempt(action, "org_suspended")
		s.audit(ctx, u.OrgID, u.Username, action, "organization", u.OrgID, "DENIED", ip, ua, map[string]any{"reason": "organization_suspended"})
		return err
	}
	if u.Status == UserStatusDisabled || u.Status == UserStatusErased {
		metrics.CountIAMAuthAttempt(action, "disabled")
		s.audit(ctx, u.OrgID, u.Username, action, "user", u.ID, "DENIED", ip, ua, map[string]any{"reason": strings.ToLower(u.Status)})
		return ErrAccountDisabled
	}
	now := time.Now().UTC()
	if u.LockedUntil != nil && now.Before(*u.LockedUntil) {
		metrics.CountIAMAuthAttempt(action, "locked")
		s.audit(ctx, u.OrgID, u.Username, action, "user", u.ID, "DENIED", ip, ua, map[string]any{"reason": "locked"})
		return ErrAccountLocked
	}
	org, _ := s.Store.GetOrganization(ctx, u.OrgID)
	pol := DefaultPasswordPolicy()
	if org != nil {
		pol = org.PasswordPolicy
	}

	fail := func(event string) {
		u.FailedLoginCount++
		maxFail := pol.MaxFailedAttempts
		if maxFail <= 0 {
			maxFail = 5
		}
		if u.FailedLoginCount >= maxFail {
			mins := pol.LockoutMinutes
			if mins <= 0 {
				mins = 15
			}
			until := now.Add(time.Duration(mins) * time.Minute)
			u.LockedUntil = &until
			u.Status = UserStatusLocked
			metrics.CountIAMAccountLockout()
		}
		_ = s.Store.UpsertUser(ctx, u)
		s.audit(ctx, u.OrgID, u.Username, event, "user", u.ID, "FAILED", ip, ua, map[string]any{"failedCount": u.FailedLoginCount})
	}

	// A directory login has verified the password already; an account without a local password proves itself
	// with the second factor alone.
	passwordOptional := action == actionDirectoryLogin || (action == actionReauthenticate && u.PasswordHash == "")
	if !passwordOptional && !VerifyPassword(password, u.PasswordHash) {
		metrics.CountIAMAuthAttempt(action, "failed")
		fail(action)
		return ErrInvalidCredentials
	}

	if u.MFAEnabled {
		if strings.TrimSpace(mfaCode) == "" {
			return ErrMFARequired
		}
		if !s.verifySecondFactor(u, mfaCode) {
			metrics.CountIAMMFAVerification(false)
			metrics.CountIAMAuthAttempt(action, "mfa_failed")
			fail("auth.mfa")
			return ErrInvalidMFA
		}
		metrics.CountIAMMFAVerification(true)
	} else if org != nil && org.MFARequired && action != actionReauthenticate {
		ticket, err := s.sealMFAEnrollment(u)
		if err != nil {
			return err
		}
		return &MFAEnrollmentRequiredError{Ticket: ticket}
	}

	u.FailedLoginCount = 0
	u.LockedUntil = nil
	if u.Status == UserStatusLocked {
		u.Status = UserStatusActive
	}
	_ = s.Store.UpsertUser(ctx, u)
	metrics.CountIAMAuthAttempt(action, "success")
	s.audit(ctx, u.OrgID, u.Username, action, "user", u.ID, "SUCCESS", ip, ua, map[string]any{"mfa": u.MFAEnabled})
	return nil
}

// verifySecondFactor accepts a current TOTP code or consumes one recovery code of u.
func (s *Service) verifySecondFactor(u *User, code string) bool {
	if len(u.MFASecretEnc) > 0 {
		if sec, err := s.Box.Decrypt(u.MFASecretEnc); err == nil && ValidateTOTP(code, string(sec)) {
			return true
		}
	}
	h := SHA256Hex(strings.ToUpper(strings.TrimSpace(code)))
	for i, stored := range u.MFARecoveryHashes {
		if stored == h {
			u.MFARecoveryHashes = append(u.MFARecoveryHashes[:i], u.MFARecoveryHashes[i+1:]...)
			return true
		}
	}
	return false
}

// ---------- Token Issuance, Introspection & Verification ----------

// TokenResponse is a standard OAuth 2.0 / OIDC token endpoint response.
type TokenResponse struct {
	AccessToken     string `json:"access_token"`
	TokenType       string `json:"token_type"`
	ExpiresIn       int    `json:"expires_in"`
	RefreshToken    string `json:"refresh_token,omitempty"`
	IDToken         string `json:"id_token,omitempty"`
	Scope           string `json:"scope,omitempty"`
	IssuedTokenType string `json:"issued_token_type,omitempty"`
	SessionID       string `json:"session_id,omitempty"`
}

// IssueOptions customizes minted JWT claims.
type IssueOptions struct {
	ClientID       string
	Audiences      []string
	Scopes         []string // all scopes of the application when empty
	Ontologies     []string // limits the token further than its application does; nil means no further limit
	Nonce          string
	Purpose        string // optional PBAC purpose claim embedded in JWT
	ActSub         string // RFC 8693 delegation: acting agent/service sub
	ImpersonatorID string
	TTL            time.Duration // lifetime of the access token when shorter than the configured one
	IssueRefresh   bool
	FamilyID       string
	IPAddr         string
	UserAgent      string
}

// IssueTokens signs an Access Token (+ optional ID Token and rotating Refresh Token) for res.
func (s *Service) IssueTokens(ctx context.Context, res *ResolvedIdentity, opts IssueOptions) (*TokenResponse, error) {
	if res != nil {
		if err := s.ensureOrgActive(ctx, res.User.OrgID); err != nil {
			return nil, err
		}
	}
	s.keyMu.RLock()
	sk, signer := s.activeKey, s.activeSign
	s.keyMu.RUnlock()
	if sk == nil || signer == nil {
		return nil, errors.New("no active signing key")
	}
	now := time.Now().UTC()
	accessTTL := 900
	refreshTTL := 604800
	if res.Org != nil {
		if res.Org.AccessTokenTTLS > 0 {
			accessTTL = res.Org.AccessTokenTTLS
		}
		if res.Org.RefreshTokenTTLS > 0 {
			refreshTTL = res.Org.RefreshTokenTTLS
		}
	}
	var app *Application
	if opts.ClientID != "" {
		if a, err := s.Store.GetApplication(ctx, opts.ClientID); err == nil {
			app = a
			if a.AccessTokenTTLS > 0 {
				accessTTL = a.AccessTokenTTLS
			}
			if a.RefreshTokenTTLS > 0 {
				refreshTTL = a.RefreshTokenTTLS
			}
		}
	}
	if ttl := int(opts.TTL.Seconds()); ttl > 0 && ttl < accessTTL {
		accessTTL = ttl
	}
	auds := opts.Audiences
	if len(auds) == 0 {
		auds = append([]string(nil), s.Audiences...)
		if opts.ClientID != "" && !containsStr(auds, opts.ClientID) {
			auds = append(auds, opts.ClientID)
		}
	}
	scopes := opts.Scopes
	if len(scopes) == 0 && app != nil {
		scopes = app.AllowedScopes
	}
	if len(scopes) == 0 {
		scopes = []string{"openid", "profile", "email", "groups", "ontology:read", "ontology:write"}
	}
	jti := "tok-" + RandomToken(12)
	claims := map[string]any{
		"iss":                 s.Issuer,
		"sub":                 res.User.Username,
		"uid":                 res.User.ID,
		"aud":                 auds,
		"jti":                 jti,
		"iat":                 now.Unix(),
		"exp":                 now.Add(time.Duration(accessTTL) * time.Second).Unix(),
		"actor_kind":          res.User.Kind,
		"org":                 res.User.OrgID,
		"org_id":              res.User.OrgID,
		"name":                res.User.DisplayName,
		"email":               res.User.Email,
		"department":          resolveUserDepartment(res),
		"attributes":          res.User.Attributes,
		"groups":              res.EffectiveGroups,
		"roles":               res.Roles,
		"clearance":           res.EffectiveClearance,
		"markings":            res.EffectiveMarkings,
		"declassify_markings": res.EffectiveDeclassifyMarkings,
		"scope":               strings.Join(scopes, " "),
	}
	if opts.ClientID != "" {
		claims["azp"] = opts.ClientID
	}
	if opts.ActSub != "" {
		claims["act"] = map[string]any{"sub": opts.ActSub}
	}
	if opts.ImpersonatorID != "" {
		claims["impersonated_by"] = opts.ImpersonatorID
	}
	if p := strings.TrimSpace(opts.Purpose); p != "" {
		claims["purpose"] = p
	}
	if res.EmergencySessionID != "" {
		claims["emergency_session_id"] = res.EmergencySessionID
	}
	ontologies := opts.Ontologies
	switch {
	case opts.ActSub != "": // an agent may use the ontologies it was granted and no others
		granted := []string{}
		if app != nil {
			granted = append(granted, app.AllowedOntologies...)
		}
		ontologies = narrowOntologies(granted, ontologies)
	case app != nil && len(app.AllowedOntologies) > 0:
		ontologies = narrowOntologies(app.AllowedOntologies, ontologies)
	}
	if ontologies != nil {
		claims["allowed_ontologies"] = ontologies
	}

	accessJWT, err := SignJWT(sk, signer, claims)
	if err != nil {
		return nil, err
	}
	tokenKind := "access"
	if opts.ActSub != "" {
		tokenKind = "delegated"
	} else if opts.ImpersonatorID != "" {
		tokenKind = "impersonated"
	}
	metrics.CountIAMTokenIssued(tokenKind)
	resp := &TokenResponse{
		AccessToken: accessJWT,
		TokenType:   "Bearer",
		ExpiresIn:   accessTTL,
		Scope:       strings.Join(scopes, " "),
	}

	if containsStr(scopes, "openid") {
		idAud := opts.ClientID
		if idAud == "" {
			idAud = auds[0]
		}
		idClaims := map[string]any{
			"iss":                s.Issuer,
			"sub":                res.User.Username,
			"uid":                res.User.ID,
			"aud":                idAud,
			"iat":                now.Unix(),
			"exp":                now.Add(time.Duration(accessTTL) * time.Second).Unix(),
			"preferred_username": res.User.Username,
			"name":               res.User.DisplayName,
			"email":              res.User.Email,
			"groups":             res.EffectiveGroups,
			"roles":              res.Roles,
			"clearance":          res.EffectiveClearance,
			"org":                res.User.OrgID,
		}
		if opts.Nonce != "" {
			idClaims["nonce"] = opts.Nonce
		}
		if idJWT, ierr := SignJWT(sk, signer, idClaims); ierr == nil {
			resp.IDToken = idJWT
		}
	}

	if opts.IssueRefresh {
		rawRefresh := "onto_rt_" + RandomToken(32)
		famID := opts.FamilyID
		if famID == "" {
			famID = "fam-" + RandomToken(8)
		}
		sess := &Session{
			ID:               "ses-" + RandomToken(10),
			UserID:           res.User.ID,
			OrgID:            res.User.OrgID,
			ClientID:         opts.ClientID,
			RefreshTokenHash: SHA256Hex(rawRefresh),
			TokenFamilyID:    famID,
			Scopes:           scopes,
			ImpersonatorID:   opts.ImpersonatorID,
			UserAgent:        opts.UserAgent,
			IPAddr:           opts.IPAddr,
			ExpiresAt:        now.Add(time.Duration(refreshTTL) * time.Second),
		}
		if err := s.Store.CreateSession(ctx, sess); err != nil {
			return nil, err
		}
		resp.RefreshToken = rawRefresh
		resp.SessionID = sess.ID
	}
	return resp, nil
}

// VerifyToken validates either a signed IAM JWT or an `onto_pat_*` Personal Access Token,
// returning the decoded claims map and resolved user identity.
func (s *Service) VerifyToken(ctx context.Context, rawToken string) (map[string]any, *ResolvedIdentity, error) {
	rawToken = strings.TrimSpace(rawToken)
	if rawToken == "" {
		return nil, nil, errors.New("empty token")
	}
	if strings.HasPrefix(rawToken, "onto_pat_") {
		pat, err := s.Store.GetPATByHash(ctx, SHA256Hex(rawToken))
		if err != nil {
			return nil, nil, errors.New("invalid personal access token")
		}
		if pat.RevokedAt != nil {
			return nil, nil, errors.New("personal access token revoked")
		}
		if pat.ExpiresAt != nil && time.Now().After(*pat.ExpiresAt) {
			return nil, nil, errors.New("personal access token expired")
		}
		res, err := s.ResolveIdentity(ctx, pat.UserID)
		if err != nil {
			return nil, nil, err
		}
		if res.User.Status != UserStatusActive {
			return nil, nil, ErrAccountDisabled
		}
		_ = s.Store.TouchPAT(ctx, pat.ID)
		claims := map[string]any{
			"iss":                 s.Issuer,
			"sub":                 res.User.Username,
			"uid":                 res.User.ID,
			"jti":                 pat.ID,
			"actor_kind":          res.User.Kind,
			"org":                 res.User.OrgID,
			"org_id":              res.User.OrgID,
			"name":                res.User.DisplayName,
			"email":               res.User.Email,
			"department":          resolveUserDepartment(res),
			"attributes":          res.User.Attributes,
			"groups":              res.EffectiveGroups,
			"roles":               res.Roles,
			"clearance":           res.EffectiveClearance,
			"markings":            res.EffectiveMarkings,
			"declassify_markings": res.EffectiveDeclassifyMarkings,
			"scope":               strings.Join(pat.Scopes, " "),
			"token_type":          "pat",
		}
		return claims, res, nil
	}

	c, err := s.verifyJWT(ctx, rawToken, s.Audiences)
	if err != nil {
		return nil, nil, err
	}
	jti := c.String("jti")
	if jti != "" {
		revoked, _ := s.Store.ListActiveRevokedTokens(ctx)
		for _, r := range revoked {
			if r.JTI == jti {
				return nil, nil, errors.New("token has been revoked")
			}
		}
	}
	sub := c.String("sub")
	if sub == "" {
		return nil, nil, errors.New("missing sub claim")
	}
	// M2M client_credentials tokens have sub=client:<clientId> and actor_kind=SERVICE.
	if strings.HasPrefix(sub, "client:") || strings.EqualFold(c.String("actor_kind"), "SERVICE") {
		if u, err := s.Store.GetUserByUsername(ctx, sub); err == nil {
			res, err := s.ResolveIdentity(ctx, u.ID)
			if err != nil {
				return nil, nil, err
			}
			if res.User.Status != UserStatusActive {
				return nil, nil, ErrAccountDisabled
			}
			return map[string]any(c), res, nil
		}
		return map[string]any(c), &ResolvedIdentity{
			User: &User{
				ID:          sub,
				Username:    sub,
				DisplayName: sub,
				Kind:        "SERVICE",
				Status:      UserStatusActive,
				OrgID:       c.String("org"),
			},
			EffectiveGroups:    c.Strings("groups"),
			Roles:              c.Strings("roles"),
			EffectiveClearance: c.String("clearance"),
		}, nil
	}
	u, err := s.Store.GetUserByUsername(ctx, sub)
	if err != nil {
		return nil, nil, errors.New("user no longer exists")
	}
	if u.Status != UserStatusActive {
		return nil, nil, ErrAccountDisabled
	}
	res, err := s.ResolveIdentity(ctx, u.ID)
	if err != nil {
		return nil, nil, err
	}
	return map[string]any(c), res, nil
}

// errSigningKeysUnavailable means a token could not be checked, which says nothing about the token.
var errSigningKeysUnavailable = errors.New("signing keys unavailable")

// verifyJWT verifies a token against our own stored ACTIVE & VERIFY_ONLY keys without HTTP loopback.
func (s *Service) verifyJWT(ctx context.Context, token string, audiences []string) (auth.Claims, error) {
	keys, err := s.Store.ListSigningKeys(ctx)
	if err != nil {
		return nil, fmt.Errorf("%w: %w", errSigningKeysUnavailable, err)
	}
	v := &auth.Verifier{Issuer: s.Issuer, Audiences: audiences, Keys: localKeySource{keys: keys, box: s.Box}}
	return v.Verify(ctx, token)
}

// RuntimePolicy builds the live clearance and revocation snapshot consumed by platform services.
func (s *Service) RuntimePolicy(ctx context.Context) (*RuntimePolicy, error) {
	groups, err := s.Store.ListGroups(ctx, "")
	if err != nil {
		return nil, err
	}
	users, err := s.Store.ListUsers(ctx, "")
	if err != nil {
		return nil, err
	}
	revoked, err := s.Store.ListActiveRevokedTokens(ctx)
	if err != nil {
		return nil, err
	}
	pol := &RuntimePolicy{
		GroupClearances:         make(map[string]string, len(groups)),
		UserClearances:          map[string]string{},
		GroupMarkings:           map[string][]string{},
		UserMarkings:            map[string][]string{},
		GroupDeclassifyMarkings: map[string][]string{},
		UserDeclassifyMarkings:  map[string][]string{},
		RoleDeclassifyMarkings:  map[string][]string{},
		PurposeCatalog:          map[string]PurposePolicyEntry{},
		GroupPurposes:           map[string][]string{},
		UserPurposes:            map[string][]string{},
		EmergencySessions:       map[string]EmergencySessionRuntime{},
		DisabledUsers:           []string{},
		RevokedJTIs:             make([]string, 0, len(revoked)),
		GeneratedAt:             time.Now().UTC(),
	}
	groupByID := make(map[string]Group, len(groups))
	// Services up to 1.2.0 look for the group's name alone, whatever the caller's organization. During an upgrade they
	// get the default organization's groups that way, but none of the others.
	for _, g := range groups {
		if g.OrgID == platformOrgID {
			pol.GroupClearances[g.Name] = g.Clearance
		}
	}
	for _, g := range groups {
		groupByID[g.ID] = g
		pol.GroupClearances[g.OrgID+":"+g.Name] = g.Clearance
	}
	userByID := make(map[string]User, len(users))
	for _, u := range users {
		userByID[u.ID] = u
		if u.Status != UserStatusActive {
			pol.DisabledUsers = append(pol.DisabledUsers, u.Username)
		}
		if u.Clearance != "" {
			pol.UserClearances[u.Username] = u.Clearance
		}
	}
	if assigns, aerr := s.Store.ListMarkingAssignments(ctx, "", ""); aerr == nil {
		addUnique := func(dst map[string][]string, key, val string) {
			for _, cur := range dst[key] {
				if cur == val {
					return
				}
			}
			dst[key] = append(dst[key], val)
		}
		for _, a := range assigns {
			switch a.SubjectType {
			case "group":
				if g, ok := groupByID[a.SubjectID]; ok {
					addUnique(pol.GroupMarkings, g.OrgID+":"+g.Name, a.MarkingID)
				}
			case "user":
				if u, ok := userByID[a.SubjectID]; ok {
					addUnique(pol.UserMarkings, u.OrgID+":"+u.Username, a.MarkingID)
				}
			}
		}
		for k := range pol.GroupMarkings {
			sort.Strings(pol.GroupMarkings[k])
		}
		for k := range pol.UserMarkings {
			sort.Strings(pol.UserMarkings[k])
		}
	}
	for _, r := range revoked {
		pol.RevokedJTIs = append(pol.RevokedJTIs, r.JTI)
	}
	if orgs, oerr := s.Store.ListOrganizations(ctx); oerr == nil {
		for _, o := range orgs {
			if o.Status != "" && o.Status != OrgStatusActive {
				pol.SuspendedOrgs = append(pol.SuspendedOrgs, o.ID)
			}
		}
		sort.Strings(pol.SuspendedOrgs)
	}
	if quotas, qerr := s.Store.ListOrganizationQuotas(ctx); qerr == nil && len(quotas) > 0 {
		pol.OrgQuotas = make(map[string]OrganizationQuota, len(quotas))
		for _, q := range quotas {
			pol.OrgQuotas[q.OrgID] = q
		}
	}
	now := time.Now().UTC()
	addUniqueStr := func(dst map[string][]string, key, val string) {
		for _, cur := range dst[key] {
			if cur == val {
				return
			}
		}
		dst[key] = append(dst[key], val)
	}
	if dgrants, derr := s.declassifyStore().ListDeclassifyGrants(ctx, "", "", ""); derr == nil {
		roleByID := map[string]Role{}
		if allRoles, rerr := s.Store.ListRoles(ctx, ""); rerr == nil {
			for _, rl := range allRoles {
				roleByID[rl.ID] = rl
			}
		}
		for _, dg := range dgrants {
			if dg.ExpiresAt != nil && !dg.ExpiresAt.After(now) {
				continue
			}
			switch dg.SubjectType {
			case "group":
				if g, ok := groupByID[dg.SubjectID]; ok {
					addUniqueStr(pol.GroupDeclassifyMarkings, g.OrgID+":"+g.Name, dg.MarkingID)
				} else {
					addUniqueStr(pol.GroupDeclassifyMarkings, dg.OrgID+":"+dg.SubjectID, dg.MarkingID)
				}
			case "user":
				if u, ok := userByID[dg.SubjectID]; ok {
					addUniqueStr(pol.UserDeclassifyMarkings, u.OrgID+":"+u.Username, dg.MarkingID)
				} else {
					addUniqueStr(pol.UserDeclassifyMarkings, dg.OrgID+":"+dg.SubjectID, dg.MarkingID)
				}
			case "role":
				if rl, ok := roleByID[dg.SubjectID]; ok {
					addUniqueStr(pol.RoleDeclassifyMarkings, rl.OrgID+":"+rl.Name, dg.MarkingID)
				} else {
					addUniqueStr(pol.RoleDeclassifyMarkings, dg.OrgID+":"+dg.SubjectID, dg.MarkingID)
				}
			}
		}
		for k := range pol.GroupDeclassifyMarkings {
			sort.Strings(pol.GroupDeclassifyMarkings[k])
		}
		for k := range pol.UserDeclassifyMarkings {
			sort.Strings(pol.UserDeclassifyMarkings[k])
		}
		for k := range pol.RoleDeclassifyMarkings {
			sort.Strings(pol.RoleDeclassifyMarkings[k])
		}
	}
	if purposes, perr := s.purposeStore().ListAccessPurposes(ctx, ""); perr == nil {
		for _, ap := range purposes {
			pol.PurposeCatalog[ap.OrgID+":"+ap.Code] = PurposePolicyEntry{
				OrgID:             ap.OrgID,
				Code:              ap.Code,
				Status:            ap.Status,
				AllowedOntologies: ap.AllowedOntologies,
				AllowedMarkings:   ap.AllowedMarkings,
			}
		}
	}
	if pgrants, gerr := s.purposeStore().ListPurposeGrants(ctx, "", "", ""); gerr == nil {
		for _, pg := range pgrants {
			if pg.ExpiresAt != nil && !pg.ExpiresAt.After(now) {
				continue
			}
			switch pg.SubjectType {
			case "group":
				if g, ok := groupByID[pg.SubjectID]; ok {
					addUniqueStr(pol.GroupPurposes, g.OrgID+":"+g.Name, pg.PurposeCode)
				}
			case "user":
				if u, ok := userByID[pg.SubjectID]; ok {
					addUniqueStr(pol.UserPurposes, u.OrgID+":"+u.Username, pg.PurposeCode)
				} else {
					addUniqueStr(pol.UserPurposes, pg.OrgID+":"+pg.SubjectID, pg.PurposeCode)
				}
			}
		}
		for k := range pol.GroupPurposes {
			sort.Strings(pol.GroupPurposes[k])
		}
		for k := range pol.UserPurposes {
			sort.Strings(pol.UserPurposes[k])
		}
	}
	if emgs, eerr := s.emergencyStore().ListActiveEmergencySessions(ctx, "", now); eerr == nil {
		for _, emg := range emgs {
			key := emg.OrgID + ":" + emg.ResponderUsername
			pol.EmergencySessions[key] = EmergencySessionRuntime{
				SessionID:       emg.ID,
				OrgID:           emg.OrgID,
				Username:        emg.ResponderUsername,
				GrantedMarkings: emg.GrantedMarkings,
				GrantedRoles:    emg.GrantedRoles,
				GrantedPurposes: emg.GrantedPurposes,
				ExpiresAt:       emg.ExpiresAt,
			}
			for _, mk := range emg.GrantedMarkings {
				addUniqueStr(pol.UserMarkings, key, mk)
			}
			for _, pc := range emg.GrantedPurposes {
				addUniqueStr(pol.UserPurposes, key, pc)
			}
		}
		for k := range pol.UserMarkings {
			sort.Strings(pol.UserMarkings[k])
		}
		for k := range pol.UserPurposes {
			sort.Strings(pol.UserPurposes[k])
		}
	}
	sort.Strings(pol.DisabledUsers)
	sort.Strings(pol.RevokedJTIs)
	return pol, nil
}

// ---------- OpenFGA Synchronization ----------

// wantedTuples returns the tuples that follow from the tables: organizations, group hierarchy, memberships, role
// assignments, applications and permission grants. Disabled and erased accounts have none; a locked account keeps its
// own, because the lock ends by itself.
func (s *Service) wantedTuples(ctx context.Context) ([]authz.Tuple, error) {
	return s.tuplesFromTables(ctx, nameWithOrganization)
}

// tuplesFromTables returns the tuples of wantedTuples with groups and roles named by nameOf.
func (s *Service) tuplesFromTables(ctx context.Context, nameOf nameInOpenFGA) ([]authz.Tuple, error) {
	var tuples []authz.Tuple

	orgs, err1 := s.Store.ListOrganizations(ctx)
	groups, err2 := s.Store.ListGroups(ctx, "")
	users, err3 := s.Store.ListUsers(ctx, "")
	userGroups, err4 := s.Store.ListAllUserGroups(ctx)
	roles, err5 := s.Store.ListRoles(ctx, "")
	roleAssigns, err6 := s.Store.ListRoleAssignments(ctx, "")
	grants, err7 := s.Store.ListPermissionGrants(ctx, "")
	apps, err8 := s.Store.ListApplications(ctx, "")
	if err := errors.Join(err1, err2, err3, err4, err5, err6, err7, err8); err != nil {
		return nil, err // half of the tuples must not pass for all of them
	}

	groupByID := map[string]Group{}
	for _, g := range groups {
		groupByID[g.ID] = g
	}
	userByID := map[string]User{} // without those that have no rights
	for _, u := range users {
		if u.Status == UserStatusActive || u.Status == UserStatusLocked {
			userByID[u.ID] = u
		}
	}
	roleByID := map[string]Role{}
	for _, r := range roles {
		roleByID[r.ID] = r
	}
	group := func(g Group) string { return nameOf(g.OrgID, "group", g.Name) }
	role := func(r Role) string { return nameOf(r.OrgID, "role", r.Name) }
	// subject names who has a role or grant, or returns "" if there is no such account, group or role.
	subject := func(kind, id string) string {
		switch kind {
		case "user":
			if u, ok := userByID[id]; ok {
				return AccountToFGA(u.Username)
			}
		case "group":
			if g, ok := groupByID[id]; ok {
				return group(g) + "#member"
			}
		case "role":
			if r, ok := roleByID[id]; ok {
				return role(r) + "#assignee"
			}
		}
		return ""
	}

	// 1. Group hierarchy (parent + child group members inherit into parent group).
	for _, g := range groups {
		if g.ParentID != "" {
			if p, ok := groupByID[g.ParentID]; ok {
				tuples = append(tuples,
					authz.Tuple{User: group(p), Relation: "parent", Object: group(g)},
					authz.Tuple{User: group(g) + "#member", Relation: "member", Object: group(p)},
				)
			}
		}
	}
	// 2. Users in organizations & groups.
	for _, u := range users {
		if _, ok := userByID[u.ID]; !ok {
			continue
		}
		subj := AccountToFGA(u.Username)
		tuples = append(tuples, authz.Tuple{User: subj, Relation: "member", Object: "organization:" + u.OrgID})
		for _, gid := range userGroups[u.ID] {
			if g, ok := groupByID[gid]; ok {
				tuples = append(tuples, authz.Tuple{User: subj, Relation: "member", Object: group(g)})
			}
		}
	}
	// 3. Role assignments.
	for _, r := range roles {
		if r.Name == "org_admin" && r.OrgID != "" {
			tuples = append(tuples, authz.Tuple{User: role(r) + "#assignee", Relation: "admin", Object: "organization:" + r.OrgID})
		}
	}
	for _, ra := range roleAssigns {
		r, ok := roleByID[ra.RoleID]
		if !ok {
			continue
		}
		if subj := subject(ra.SubjectType, ra.SubjectID); subj != "" && ra.SubjectType != "role" {
			tuples = append(tuples, authz.Tuple{User: subj, Relation: "assignee", Object: role(r)})
		}
	}
	// 3b. Active Break-Glass emergency session temporary roles (auto-removed upon expiry/revocation).
	if emgs, eerr := s.emergencyStore().ListActiveEmergencySessions(ctx, "", time.Now().UTC()); eerr == nil {
		roleByOrgName := map[string]Role{}
		for _, r := range roles {
			roleByOrgName[r.OrgID+":"+r.Name] = r
		}
		for _, emg := range emgs {
			if _, ok := userByID[emg.ResponderID]; !ok {
				continue
			}
			subj := AccountToFGA(emg.ResponderUsername)
			for _, rname := range emg.GrantedRoles {
				if r, ok := roleByOrgName[emg.OrgID+":"+rname]; ok {
					tuples = append(tuples, authz.Tuple{User: subj, Relation: "assignee", Object: role(r)})
				} else {
					tuples = append(tuples, authz.Tuple{User: subj, Relation: "assignee", Object: nameOf(emg.OrgID, "role", rname)})
				}
			}
		}
	}
	// 4. Applications & org links.
	for _, a := range apps {
		tuples = append(tuples, authz.Tuple{User: "organization:" + a.OrgID, Relation: "org", Object: "application:" + a.ClientID})
	}
	// 5. Ontologies & org links.
	for _, o := range orgs {
		for _, ont := range o.AllowedOntologies {
			tuples = append(tuples, authz.Tuple{User: "organization:" + o.ID, Relation: "org", Object: "ontology:" + ont})
		}
	}
	// 6. Platform permission grants.
	for _, g := range grants {
		if g.ObjectType == "resource" {
			tuples = append(tuples, authz.Tuple{User: "organization:" + g.OrgID, Relation: "org", Object: "resource:" + g.ObjectID})
		}
		object := g.ObjectType + ":" + g.ObjectID
		if g.ObjectType == "group" || g.ObjectType == "role" {
			object = nameOf(g.OrgID, g.ObjectType, g.ObjectID)
		}
		if subj := subject(g.SubjectType, g.SubjectID); subj != "" {
			tuples = append(tuples, authz.Tuple{User: subj, Relation: g.Relation, Object: object})
		}
	}
	return tuples, nil
}

// EvaluateMyPermissions queries OpenFGA for all apps, ontologies, and platform resources accessible to res.
func (s *Service) EvaluateMyPermissions(ctx context.Context, res *ResolvedIdentity) (*MyPermissions, error) {
	mp := &MyPermissions{
		UserID:             res.User.ID,
		Username:           res.User.Username,
		DisplayName:        res.User.DisplayName,
		OrgID:              res.User.OrgID,
		Groups:             res.EffectiveGroups,
		Roles:              res.Roles,
		Clearance:          res.EffectiveClearance,
		Markings:           res.EffectiveMarkings,
		DeclassifyMarkings: res.EffectiveDeclassifyMarkings,
		Applications:       []string{},
		Ontologies:         map[string][]string{},
		Resources:          []string{},
	}
	subj := identityToFGA(ctx, res.User)
	if s.FGA != nil && s.FGA.enabled() {
		if ok, err := s.FGA.Check(ctx, subj, "admin", "organization:"+res.User.OrgID); err == nil {
			mp.IsOrgAdmin = ok
		}
		if apps, err := s.FGA.ListObjects(ctx, subj, "access", "application"); err == nil {
			mp.Applications = apps
		}
		if resources, err := s.FGA.ListObjects(ctx, subj, "grant", "resource"); err == nil {
			mp.Resources = resources
		}
		for _, rel := range []string{"viewer", "editor", "owner", "can_publish", "can_approve_scenario", "can_run_agent"} {
			if onts, err := s.FGA.ListObjects(ctx, subj, rel, "ontology"); err == nil {
				for _, ont := range onts {
					mp.Ontologies[ont] = append(mp.Ontologies[ont], rel)
				}
			}
		}
	} else {
		// Fallback when OpenFGA is not configured in unit tests: derive org admin from sys_admin group/role.
		mp.IsOrgAdmin = containsStr(res.EffectiveGroups, "sys_admin") || containsStr(res.Roles, "platform_admin")
	}
	sort.Strings(mp.Applications)
	sort.Strings(mp.Resources)
	return mp, nil
}

// IsPlatformAdmin reports whether the identity is an org admin or member of sys_admin.
func (s *Service) IsPlatformAdmin(ctx context.Context, res *ResolvedIdentity) bool {
	if res == nil {
		return false
	}
	if containsStr(res.EffectiveGroups, "sys_admin") || containsStr(res.Roles, "platform_admin") || containsStr(res.Roles, "org_admin") {
		return true
	}
	if s.FGA != nil && s.FGA.enabled() {
		subj := identityToFGA(ctx, res.User)
		if ok, err := s.FGA.Check(ctx, subj, "admin", "organization:"+res.User.OrgID); err == nil && ok {
			return true
		}
		if ok, err := s.FGA.Check(ctx, subj, "grant", "resource:iam_admin"); err == nil && ok {
			return true
		}
	}
	return false
}

// ---------- Default Seed Bootstrap ----------

// demoLoginAllowed reports whether accounts of org may be used without a password. The deployment
// switch and the organization switch must both be on, and the organization must not require a second factor.
func (s *Service) demoLoginAllowed(org *Organization) bool {
	return s.DemoEnabled && org != nil && org.DemoLoginEnabled && !org.MFARequired
}

// builtinRoles returns the RBAC roles every default organization has (synced to OpenFGA role:<name>#assignee).
func builtinRoles() []Role {
	return []Role{
		{ID: "role-platform-admin", OrgID: "default", Name: "platform_admin", DisplayName: "平台超级管理员", Description: "管理组织、用户、角色、应用、密钥、联邦及 OpenFGA 权限模型", SystemBuiltin: true},
		{ID: "role-org-admin", OrgID: "default", Name: "org_admin", DisplayName: "组织管理员", Description: "仅限管理本组织内的用户、组、SCIM 令牌、外部 IdP、安全四眼策略、密钥库与授权本体", SystemBuiltin: true},
		{ID: "role-ontology-architect", OrgID: "default", Name: "ontology_architect", DisplayName: "本体架构师", Description: "编辑和发布本体定义、注册外部函数运行时", SystemBuiltin: true},
		{ID: "role-business-approver", OrgID: "default", Name: "business_approver", DisplayName: "业务审核与审批人", Description: "批准 AI 智能体审批单、Scenario 晋升与正式交付锁定", SystemBuiltin: true},
		{ID: "role-workbench-operator", OrgID: "default", Name: "workbench_operator", DisplayName: "智能体工作台操作员", Description: "使用企业智能体工作台与 AI 智能体助手", SystemBuiltin: true},
		{ID: "role-knowledge-steward", OrgID: "default", Name: "knowledge_steward", DisplayName: "知识库管理员", Description: "维护企业知识库并查看/下载生产原件底稿", SystemBuiltin: true},
		{ID: "role-marking-admin", OrgID: "default", Name: "marking_admin", DisplayName: "安全标签管理员", Description: "管理多维 CBAC Markings 与对象实例安全标签变更", SystemBuiltin: true},
		{ID: "role-emergency-responder", OrgID: "default", Name: "emergency_responder", DisplayName: "紧急破窗响应员", Description: "具备激活限时 Break-Glass 紧急破窗会话（需 MFA + 事故单号 + 事后双人复盘）资格的应急值守人员", SystemBuiltin: true},
	}
}

// SeedDefaults idempotently creates the demonstration dataset: the default organization, hierarchical
// departments/groups, built-in roles, demo users sharing demoPassword, OAuth2 applications (4 Web SPAs
// + CLI + MCP/Agent), platform OpenFGA grants, and synchronizes them into OpenFGA. The accounts and the
// agent client secret are public knowledge, so a production deployment uses BootstrapAdmin instead.
func (s *Service) SeedDefaults(ctx context.Context, demoPassword string) error {
	if demoPassword == "" {
		return errors.New("seeding demo accounts requires an explicit password")
	}
	// Check if default organization already exists; still ensure missing apps/users are present idempotently.
	org := &Organization{
		ID:                "default",
		Name:              "default",
		DisplayName:       "美加医康 · Ontology 企业平台",
		Description:       "统一多本体身份与 OpenFGA 权限治理默认组织",
		Status:            "ACTIVE",
		PasswordPolicy:    DefaultPasswordPolicy(),
		MFARequired:       false,
		DemoLoginEnabled:  s.DemoEnabled,
		AccessTokenTTLS:   900,
		RefreshTokenTTLS:  604800,
		AllowedOntologies: []string{"mro", "supply_chain", "enterprise_agent"},
	}
	if _, err := s.Store.GetOrganization(ctx, org.ID); errors.Is(err, ErrNotFound) {
		if err := s.Store.UpsertOrganization(ctx, org); err != nil {
			return err
		}
	}

	// Hierarchical department/security groups.
	groups := []Group{
		{ID: "grp-meijia", OrgID: "default", Name: "meijia", DisplayName: "美加医康集团", Path: "/meijia", Clearance: ClearanceInternal, Description: "根组织部门"},
		{ID: "grp-sys-admin", OrgID: "default", ParentID: "grp-meijia", Name: "sys_admin", DisplayName: "系统治理管理员组", Path: "/meijia/sys_admin", Clearance: ClearanceRestricted, Description: "拥有 IAM / OpenFGA / 本体发布与管理台最高权限"},
		{ID: "grp-finance", OrgID: "default", ParentID: "grp-meijia", Name: "finance", DisplayName: "财务核对与成本部", Path: "/meijia/finance", Clearance: ClearanceConfidential, Description: "财务入库耗用核对及机密数据访问"},
		{ID: "grp-approvers", OrgID: "default", ParentID: "grp-meijia", Name: "approvers", DisplayName: "业务审核与审批委员会", Path: "/meijia/approvers", Clearance: ClearanceConfidential, Description: "负责跨角色审批、正式锁定交付与 Scenario 晋升"},
		{ID: "grp-sales", OrgID: "default", ParentID: "grp-meijia", Name: "sales", DisplayName: "国际销售与客户合规部", Path: "/meijia/sales", Clearance: ClearanceInternal, Description: "负责客户调查表预填与对外口径引用（无生产底稿原件权限）"},
		{ID: "grp-kb-admin", OrgID: "default", ParentID: "grp-meijia", Name: "kb_admin", DisplayName: "企业知识库维护组", Path: "/meijia/kb_admin", Clearance: ClearanceRestricted, Description: "维护双语知识库并管理生产底稿原件"},
		{ID: "grp-ops", OrgID: "default", ParentID: "grp-meijia", Name: "ops", DisplayName: "生产运营与供应链协作部", Path: "/meijia/ops", Clearance: ClearanceInternal, Description: "跨部门单题协作与供应链执行"},
		{ID: "grp-qa", OrgID: "default", ParentID: "grp-meijia", Name: "qa", DisplayName: "质量管理与单题协作部", Path: "/meijia/qa", Clearance: ClearanceInternal, Description: "单题协作接收人所在部门 (C01/T14)"},
		{ID: "grp-app-admin", OrgID: "default", ParentID: "grp-meijia", Name: "app_admin", DisplayName: "数字化应用管理组", Path: "/meijia/app_admin", Clearance: ClearanceInternal, Description: "管理应用发布、核对规则与模型绑定 (A04-A12)"},
		{ID: "grp-auditors", OrgID: "default", ParentID: "grp-meijia", Name: "auditors", DisplayName: "信息安全与合规审计组", Path: "/meijia/auditors", Clearance: ClearanceInternal, Description: "查看平台运行与安全审计记录 (P01)"},
		{ID: "grp-engineer", OrgID: "default", ParentID: "grp-meijia", Name: "engineer", DisplayName: "航空维保工程组 (MRO)", Path: "/meijia/engineer", Clearance: ClearanceInternal, Description: "MRO 机队维护与工单操作"},
		{ID: "grp-ops-mgr", OrgID: "default", ParentID: "grp-engineer", Name: "ops_manager", DisplayName: "基地运维主管组", Path: "/meijia/engineer/ops_manager", Clearance: ClearanceConfidential, Description: "拥有停飞决策与工单派发权限"},
	}
	for i := range groups {
		if _, err := s.Store.GetGroup(ctx, groups[i].ID); errors.Is(err, ErrNotFound) {
			if err := s.Store.UpsertGroup(ctx, &groups[i]); err != nil {
				return err
			}
		}
	}

	roles := builtinRoles()
	for i := range roles {
		if _, err := s.Store.GetRole(ctx, roles[i].ID); errors.Is(err, ErrNotFound) {
			if err := s.Store.UpsertRole(ctx, &roles[i]); err != nil {
				return err
			}
		}
	}

	// Pre-hash demo password once for fast idempotent seeding.
	pwHash, err := HashPassword(demoPassword)
	if err != nil {
		return err
	}
	type seedUser struct {
		user     User
		groupIDs []string
		roleIDs  []string
	}
	seedUsers := []seedUser{
		{
			user:     User{ID: "usr-sys-admin", OrgID: "default", Username: "sys_admin", Email: "admin@meijia.local", DisplayName: "系统管理员 (Admin)", Kind: "USER", Status: UserStatusActive, PasswordHash: pwHash, PrimaryGroupID: "grp-sys-admin", Clearance: ClearanceRestricted, Attributes: map[string]any{"department": "IT Governance", "title": "Platform Administrator"}},
			groupIDs: []string{"grp-sys-admin", "grp-approvers", "grp-finance", "grp-kb-admin"},
			roleIDs:  []string{"role-platform-admin", "role-ontology-architect", "role-business-approver"},
		},
		{
			user:     User{ID: "usr-alice", OrgID: "default", Username: "alice", Email: "alice@meijia.local", DisplayName: "Alice · 本体架构与运维主管", Kind: "USER", Status: UserStatusActive, PasswordHash: pwHash, PrimaryGroupID: "grp-ops-mgr", Clearance: ClearanceConfidential, Attributes: map[string]any{"department": "Ontology Platform", "title": "Lead Architect"}},
			groupIDs: []string{"grp-sys-admin", "grp-finance", "grp-approvers", "grp-engineer", "grp-ops-mgr"},
			roleIDs:  []string{"role-platform-admin", "role-ontology-architect", "role-business-approver", "role-workbench-operator"},
		},
		{
			user:     User{ID: "usr-finance-zhang", OrgID: "default", Username: "finance_zhang", Email: "zhang.wei@meijia.local", DisplayName: "张伟 · 财务经办人", Kind: "USER", Status: UserStatusActive, PasswordHash: pwHash, PrimaryGroupID: "grp-finance", Attributes: map[string]any{"department": "财务部", "title": "财务核算经办人"}},
			groupIDs: []string{"grp-finance"},
			roleIDs:  []string{"role-workbench-operator"},
		},
		{
			user:     User{ID: "usr-sales-li", OrgID: "default", Username: "sales_li", Email: "li.ting@meijia.local", DisplayName: "李婷 · 问卷经办人", Kind: "USER", Status: UserStatusActive, PasswordHash: pwHash, PrimaryGroupID: "grp-sales", Attributes: map[string]any{"department": "国际销售部", "title": "客户合规经办人"}},
			groupIDs: []string{"grp-sales"},
			roleIDs:  []string{"role-workbench-operator"},
		},
		{
			user:     User{ID: "usr-reviewer-chen", OrgID: "default", Username: "reviewer_chen", Email: "chen.jing@meijia.local", DisplayName: "陈静 · 业务审核人", Kind: "USER", Status: UserStatusActive, PasswordHash: pwHash, PrimaryGroupID: "grp-approvers", Attributes: map[string]any{"department": "财务与合规复核部", "title": "授权业务审核人"}},
			groupIDs: []string{"grp-approvers", "grp-finance"},
			roleIDs:  []string{"role-business-approver", "role-workbench-operator"},
		},
		{
			user:     User{ID: "usr-kb-admin-zhao", OrgID: "default", Username: "kb_admin_zhao", Email: "zhao.ming@meijia.local", DisplayName: "赵明 · 知识管理员", Kind: "USER", Status: UserStatusActive, PasswordHash: pwHash, PrimaryGroupID: "grp-kb-admin", Clearance: ClearanceRestricted, Attributes: map[string]any{"department": "质量与知识管理部", "title": "知识库管理员"}},
			groupIDs: []string{"grp-kb-admin"},
			roleIDs:  []string{"role-knowledge-steward", "role-workbench-operator"},
		},
		{
			user:     User{ID: "usr-ops-wang", OrgID: "default", Username: "ops_wang", Email: "wang.qiang@meijia.local", DisplayName: "王强 · 生产运营协作者", Kind: "USER", Status: UserStatusActive, PasswordHash: pwHash, PrimaryGroupID: "grp-ops", Attributes: map[string]any{"department": "生产运营部", "title": "单题协作专家"}},
			groupIDs: []string{"grp-ops"},
			roleIDs:  []string{"role-workbench-operator"},
		},
		{
			user:     User{ID: "usr-collab-wang", OrgID: "default", Username: "collab_wang", Email: "wang.lei@meijia.local", DisplayName: "王磊 · 协作接收人", Kind: "USER", Status: UserStatusActive, PasswordHash: pwHash, PrimaryGroupID: "grp-qa", Attributes: map[string]any{"department": "质量管理部", "title": "单题协作接收人"}},
			groupIDs: []string{"grp-qa"},
			roleIDs:  []string{"role-workbench-operator"},
		},
		{
			user:     User{ID: "usr-app-admin-sun", OrgID: "default", Username: "app_admin_sun", Email: "sun.hao@meijia.local", DisplayName: "孙浩 · 应用管理员", Kind: "USER", Status: UserStatusActive, PasswordHash: pwHash, PrimaryGroupID: "grp-app-admin", Attributes: map[string]any{"department": "数字化应用组", "title": "应用管理员"}},
			groupIDs: []string{"grp-app-admin"},
			roleIDs:  []string{"role-ontology-architect", "role-workbench-operator"},
		},
		{
			user:     User{ID: "usr-sys-admin-lin", OrgID: "default", Username: "sys_admin_lin", Email: "lin.tao@meijia.local", DisplayName: "林涛 · 系统管理员", Kind: "USER", Status: UserStatusActive, PasswordHash: pwHash, PrimaryGroupID: "grp-sys-admin", Clearance: ClearanceInternal, Attributes: map[string]any{"department": "信息化部", "title": "系统管理员"}},
			groupIDs: []string{"grp-sys-admin", "grp-auditors"},
			roleIDs:  []string{"role-platform-admin"},
		},
		{
			user:     User{ID: "usr-bob", OrgID: "default", Username: "bob", Email: "bob@meijia.local", DisplayName: "Bob · MRO 维保工程师", Kind: "USER", Status: UserStatusActive, PasswordHash: pwHash, PrimaryGroupID: "grp-engineer", Attributes: map[string]any{"department": "MRO Engineering", "title": "Line Engineer"}},
			groupIDs: []string{"grp-engineer"},
			roleIDs:  []string{"role-workbench-operator"},
		},
	}
	for _, su := range seedUsers {
		if _, err := s.Store.GetUser(ctx, su.user.ID); errors.Is(err, ErrNotFound) {
			u := su.user
			if err := s.Store.UpsertUser(ctx, &u); err != nil {
				return err
			}
			if err := s.Store.SetUserGroups(ctx, u.ID, su.groupIDs); err != nil {
				return err
			}
			for _, rid := range su.roleIDs {
				_ = s.Store.AddRoleAssignment(ctx, RoleAssignment{RoleID: rid, SubjectType: "user", SubjectID: u.ID})
			}
		}
	}

	// Group -> Role default bindings.
	_ = s.Store.AddRoleAssignment(ctx, RoleAssignment{RoleID: "role-platform-admin", SubjectType: "group", SubjectID: "grp-sys-admin"})
	_ = s.Store.AddRoleAssignment(ctx, RoleAssignment{RoleID: "role-marking-admin", SubjectType: "group", SubjectID: "grp-sys-admin"})
	_ = s.Store.AddRoleAssignment(ctx, RoleAssignment{RoleID: "role-business-approver", SubjectType: "group", SubjectID: "grp-approvers"})

	// Built-in CBAC Markings (multi-dimensional mandatory access control).
	defaultMarkings := []Marking{
		{ID: "COMPARTMENT:FINANCE", OrgID: "default", Category: MarkingCategoryCompartment, Name: "FINANCE", DisplayName: "财务核算域", Description: "限制仅授权财务与审计人员访问的资金/成本与核算底稿", Color: "#2563EB"},
		{ID: "COMPARTMENT:PII", OrgID: "default", Category: MarkingCategoryCompartment, Name: "PII", DisplayName: "个人隐私信息", Description: "包含个人身份/联系方式等敏感隐私字段的对象或属性", Color: "#7C3AED"},
		{ID: "EXPORT_CONTROL:CN_ONLY", OrgID: "default", Category: MarkingCategoryExportControl, Name: "CN_ONLY", DisplayName: "境内合规受限", Description: "仅限中国境内主体访问，禁止跨境外发与未授权导出", Color: "#D97706"},
		{ID: "COMPARTMENT:SECURITY_OPS", OrgID: "default", Category: MarkingCategoryCompartment, Name: "SECURITY_OPS", DisplayName: "安全运维隔离域", Description: "平台安全审计、停飞风控与高危审批隔离标签", Color: "#DC2626"},
	}
	for i := range defaultMarkings {
		if _, err := s.Store.GetMarking(ctx, defaultMarkings[i].ID); errors.Is(err, ErrNotFound) {
			if err := s.Store.UpsertMarking(ctx, &defaultMarkings[i]); err != nil {
				return err
			}
		}
	}
	defaultMarkingAssigns := []MarkingAssignment{
		{MarkingID: "COMPARTMENT:FINANCE", OrgID: "default", SubjectType: "group", SubjectID: "grp-sys-admin", GrantedBy: "system"},
		{MarkingID: "COMPARTMENT:PII", OrgID: "default", SubjectType: "group", SubjectID: "grp-sys-admin", GrantedBy: "system"},
		{MarkingID: "EXPORT_CONTROL:CN_ONLY", OrgID: "default", SubjectType: "group", SubjectID: "grp-sys-admin", GrantedBy: "system"},
		{MarkingID: "COMPARTMENT:SECURITY_OPS", OrgID: "default", SubjectType: "group", SubjectID: "grp-sys-admin", GrantedBy: "system"},
		{MarkingID: "COMPARTMENT:FINANCE", OrgID: "default", SubjectType: "group", SubjectID: "grp-finance", GrantedBy: "system"},
		{MarkingID: "COMPARTMENT:FINANCE", OrgID: "default", SubjectType: "group", SubjectID: "grp-kb-admin", GrantedBy: "system"},
		{MarkingID: "COMPARTMENT:PII", OrgID: "default", SubjectType: "group", SubjectID: "grp-kb-admin", GrantedBy: "system"},
		{MarkingID: "EXPORT_CONTROL:CN_ONLY", OrgID: "default", SubjectType: "group", SubjectID: "grp-kb-admin", GrantedBy: "system"},
		{MarkingID: "COMPARTMENT:SECURITY_OPS", OrgID: "default", SubjectType: "group", SubjectID: "grp-auditors", GrantedBy: "system"},
	}
	for _, a := range defaultMarkingAssigns {
		_ = s.Store.AddMarkingAssignment(ctx, a)
	}

	// Built-in PBAC compliance purposes for default organization.
	defaultPurposes := []AccessPurpose{
		{OrgID: "default", Code: "SAFETY_AUDIT", DisplayName: "安全合规审计", Description: "用于航空安全检查、合规审查与事故溯源分析", AllowedOntologies: []string{}, AllowedMarkings: []string{}, Status: "ACTIVE", CreatedBy: "system"},
		{OrgID: "default", Code: "MAINTENANCE_OPS", DisplayName: "航空维保作业", Description: "用于 MRO 机队故障排查、工单派发与适航放行", AllowedOntologies: []string{"mro"}, AllowedMarkings: []string{}, Status: "ACTIVE", CreatedBy: "system"},
		{OrgID: "default", Code: "SUPPLY_DISRUPTION_RESPONSE", DisplayName: "供应链断链应急处置", Description: "用于全球供应链断链推演与跨仓紧急调拨", AllowedOntologies: []string{"supply_chain"}, AllowedMarkings: []string{}, Status: "ACTIVE", CreatedBy: "system"},
		{OrgID: "default", Code: "FINANCIAL_RECONCILIATION", DisplayName: "财务核算对账", Description: "用于财务入库耗用核对与企业成本核算分析", AllowedOntologies: []string{"enterprise_agent"}, AllowedMarkings: []string{"COMPARTMENT:FINANCE"}, Status: "ACTIVE", CreatedBy: "system"},
	}
	for _, ap := range defaultPurposes {
		if _, err := s.purposeStore().GetAccessPurpose(ctx, ap.OrgID, ap.Code); errors.Is(err, ErrNotFound) {
			_, _ = s.purposeStore().UpsertAccessPurpose(ctx, ap)
		}
	}
	for _, code := range []string{"SAFETY_AUDIT", "MAINTENANCE_OPS", "SUPPLY_DISRUPTION_RESPONSE", "FINANCIAL_RECONCILIATION"} {
		_, _ = s.purposeStore().UpsertPurposeGrant(ctx, PurposeGrant{
			OrgID:       "default",
			PurposeCode: code,
			SubjectType: "group",
			SubjectID:   "grp-sys-admin",
			ApprovalRef: "SEED-DEFAULT",
			GrantedBy:   "system",
		})
	}

	// Built-in OAuth2/OIDC Applications (4 Web SPAs + CLI Device Flow + MCP/Agent Delegation Client).
	mcpSecretHash, _ := HashPassword(publishedAgentClientSecret)
	apps := []Application{
		{
			ClientID:       "ontology-console",
			OrgID:          "default",
			Name:           "ontology-console",
			DisplayName:    "Foundry 本体控制台 (:5174)",
			Description:    "平台级本体设计器、AIP Agent Studio、运行时监控与统一 IAM 管理后台",
			ClientType:     "PUBLIC",
			RedirectURIs:   []string{"http://127.0.0.1:5174/auth/callback", "http://localhost:5174/auth/callback", "http://127.0.0.1:5174/"},
			PostLogoutURIs: []string{"http://127.0.0.1:5174/", "http://localhost:5174/"},
			GrantTypes:     []string{GrantAuthorizationCode, GrantRefreshToken},
			AllowedScopes:  []string{"openid", "profile", "email", "groups", "offline_access", "ontology:read", "ontology:write", "iam:admin"},
			HomepageURL:    "http://127.0.0.1:5174/",
			RequirePKCE:    true,
			Enabled:        true,
		},
		{
			ClientID:          "enterprise-workbench",
			OrgID:             "default",
			Name:              "enterprise-workbench",
			DisplayName:       "企业智能体工作台 (:5176)",
			Description:       "财务核对、双语客户问卷、企业知识中心与 AI 智能体跨角色审批工作台",
			ClientType:        "PUBLIC",
			RedirectURIs:      []string{"http://127.0.0.1:5176/auth/callback", "http://localhost:5176/auth/callback", "http://127.0.0.1:5176/"},
			PostLogoutURIs:    []string{"http://127.0.0.1:5176/", "http://localhost:5176/"},
			GrantTypes:        []string{GrantAuthorizationCode, GrantRefreshToken},
			AllowedScopes:     []string{"openid", "profile", "email", "groups", "offline_access", "ontology:read", "ontology:write"},
			AllowedOntologies: []string{"enterprise_agent"},
			HomepageURL:       "http://127.0.0.1:5176/",
			RequirePKCE:       true,
			Enabled:           true,
		},
		{
			ClientID:          "supply-chain-app",
			OrgID:             "default",
			Name:              "supply-chain-app",
			DisplayName:       "供应链控制塔 (:5175)",
			Description:       "全球供应链断链感知、Scenario 沙箱推演与跨仓调拨控制塔",
			ClientType:        "PUBLIC",
			RedirectURIs:      []string{"http://127.0.0.1:5175/auth/callback", "http://localhost:5175/auth/callback", "http://127.0.0.1:5175/"},
			PostLogoutURIs:    []string{"http://127.0.0.1:5175/", "http://localhost:5175/"},
			GrantTypes:        []string{GrantAuthorizationCode, GrantRefreshToken},
			AllowedScopes:     []string{"openid", "profile", "email", "groups", "offline_access", "ontology:read", "ontology:write"},
			AllowedOntologies: []string{"supply_chain"},
			HomepageURL:       "http://127.0.0.1:5175/",
			RequirePKCE:       true,
			Enabled:           true,
		},
		{
			ClientID:          "mro-app",
			OrgID:             "default",
			Name:              "mro-app",
			DisplayName:       "MRO 航空维保前端 (:5173)",
			Description:       "机队停飞评估、基地工单管理与 GraphQL 维保作业应用",
			ClientType:        "PUBLIC",
			RedirectURIs:      []string{"http://127.0.0.1:5173/auth/callback", "http://localhost:5173/auth/callback", "http://127.0.0.1:5173/"},
			PostLogoutURIs:    []string{"http://127.0.0.1:5173/", "http://localhost:5173/"},
			GrantTypes:        []string{GrantAuthorizationCode, GrantRefreshToken},
			AllowedScopes:     []string{"openid", "profile", "email", "groups", "offline_access", "ontology:read", "ontology:write"},
			AllowedOntologies: []string{"mro"},
			HomepageURL:       "http://127.0.0.1:5173/",
			RequirePKCE:       true,
			Enabled:           true,
		},
		{
			ClientID:      "ontology-cli",
			OrgID:         "default",
			Name:          "ontology-cli",
			DisplayName:   "ontoctl & onto-agent CLI",
			Description:   "支持 RFC 8628 Device Flow 浏览器授权登录与 PAT 的命令行工具客户端",
			ClientType:    "PUBLIC",
			RedirectURIs:  []string{},
			GrantTypes:    []string{GrantDeviceCode, GrantRefreshToken, GrantPassword},
			AllowedScopes: []string{"openid", "profile", "email", "groups", "offline_access", "ontology:read", "ontology:write", "iam:admin"},
			RequirePKCE:   false,
			Enabled:       true,
		},
		{
			ClientID:          "ontology-agent-delegator",
			OrgID:             "default",
			Name:              "ontology-agent-delegator",
			DisplayName:       "AI Agent & MCP 委托客户端 (RFC 8693)",
			Description:       "用于 MCP Server 与 AI Agent 执行 RFC 8693 Token Exchange 签发 act.sub 委托令牌",
			ClientType:        "AGENT",
			ClientSecretHash:  mcpSecretHash,
			GrantTypes:        []string{GrantClientCredentials, GrantTokenExchange},
			AllowedScopes:     []string{"ontology:read", "ontology:write", "mcp:read", "mcp:write", "agent:execute"},
			AllowedOntologies: []string{"mro", "supply_chain", "enterprise_agent"},
			RequirePKCE:       false,
			Enabled:           true,
		},
	}
	for i := range apps {
		if _, err := s.Store.GetApplication(ctx, apps[i].ClientID); errors.Is(err, ErrNotFound) {
			if err := s.Store.UpsertApplication(ctx, &apps[i]); err != nil {
				return err
			}
		}
	}

	// Platform OpenFGA Grants (stored auditably in iam.permission_grant & synced to OpenFGA).
	grants := []PermissionGrant{
		{ID: "grt-org-admin", OrgID: "default", SubjectType: "role", SubjectID: "role-platform-admin", ObjectType: "organization", ObjectID: "default", Relation: "admin", CreatedBy: "system"},
		{ID: "grt-app-console", OrgID: "default", SubjectType: "group", SubjectID: "grp-meijia", ObjectType: "application", ObjectID: "ontology-console", Relation: "access", CreatedBy: "system"},
		{ID: "grt-app-workbench", OrgID: "default", SubjectType: "group", SubjectID: "grp-meijia", ObjectType: "application", ObjectID: "enterprise-workbench", Relation: "access", CreatedBy: "system"},
		{ID: "grt-app-sc", OrgID: "default", SubjectType: "group", SubjectID: "grp-meijia", ObjectType: "application", ObjectID: "supply-chain-app", Relation: "access", CreatedBy: "system"},
		{ID: "grt-app-mro", OrgID: "default", SubjectType: "group", SubjectID: "grp-engineer", ObjectType: "application", ObjectID: "mro-app", Relation: "access", CreatedBy: "system"},
		{ID: "grt-ont-ea-view", OrgID: "default", SubjectType: "group", SubjectID: "grp-meijia", ObjectType: "ontology", ObjectID: "enterprise_agent", Relation: "viewer", CreatedBy: "system"},
		{ID: "grt-ont-sc-view", OrgID: "default", SubjectType: "group", SubjectID: "grp-meijia", ObjectType: "ontology", ObjectID: "supply_chain", Relation: "viewer", CreatedBy: "system"},
		{ID: "grt-ont-mro-view", OrgID: "default", SubjectType: "group", SubjectID: "grp-engineer", ObjectType: "ontology", ObjectID: "mro", Relation: "viewer", CreatedBy: "system"},
		{ID: "grt-ont-publish", OrgID: "default", SubjectType: "role", SubjectID: "role-ontology-architect", ObjectType: "ontology", ObjectID: "enterprise_agent", Relation: "can_publish", CreatedBy: "system"},
		{ID: "grt-ont-approve", OrgID: "default", SubjectType: "role", SubjectID: "role-business-approver", ObjectType: "ontology", ObjectID: "enterprise_agent", Relation: "can_approve_scenario", CreatedBy: "system"},
		{ID: "grt-res-iam-admin", OrgID: "default", SubjectType: "role", SubjectID: "role-platform-admin", ObjectType: "resource", ObjectID: "iam_admin", Relation: "grant", CreatedBy: "system"},
		{ID: "grt-res-workbench-admin", OrgID: "default", SubjectType: "role", SubjectID: "role-platform-admin", ObjectType: "resource", ObjectID: "menu.admin_console", Relation: "grant", CreatedBy: "system"},
		{ID: "grt-res-agent-autosafe", OrgID: "default", SubjectType: "role", SubjectID: "role-business-approver", ObjectType: "resource", ObjectID: "agent_mode.auto_safe", Relation: "grant", CreatedBy: "system"},
	}
	for i := range grants {
		_ = s.Store.CreatePermissionGrant(ctx, &grants[i])
	}

	s.updateOpenFGA(ctx)
	s.notifyIAM(ctx, "seed_complete")
	return nil
}

// ParseUnverifiedJWTClaims extracts payload claims without checking signature (only used
// for reading jti/exp during revocation or non-security diagnostics).
func ParseUnverifiedJWTClaims(token string) map[string]any {
	parts := strings.Split(token, ".")
	if len(parts) != 3 {
		return nil
	}
	b, err := base64.RawURLEncoding.DecodeString(parts[1])
	if err != nil {
		return nil
	}
	var m map[string]any
	if json.Unmarshal(b, &m) != nil {
		return nil
	}
	return m
}

func containsStr(list []string, target string) bool {
	for _, s := range list {
		if s == target {
			return true
		}
	}
	return false
}

type localKeySource struct {
	keys []SigningKey
	box  *SecretBox
}

func (l localKeySource) Key(_ context.Context, kid, alg string) (crypto.PublicKey, error) {
	for i := range l.keys {
		k := &l.keys[i]
		if (k.Status == KeyStatusActive || k.Status == KeyStatusVerifyOnly) && k.KID == kid && (alg == "" || k.Alg == alg) {
			signer, err := ParsePrivateKey(k, l.box)
			if err != nil {
				return nil, err
			}
			return signer.Public(), nil
		}
	}
	return nil, fmt.Errorf("unknown signing key %q", kid)
}

// ComputeGroupPath builds a canonical hierarchical path like `/meijia/finance`.
func ComputeGroupPath(parentPath, name string) string {
	clean := strings.Trim(strings.TrimSpace(name), "/")
	if parentPath == "" {
		return "/" + clean
	}
	return strings.TrimRight(parentPath, "/") + "/" + clean
}

// DefaultProviderTemplates returns preset external federation configs (Casdoor-style).
func DefaultProviderTemplates() []map[string]any {
	return []map[string]any{
		{
			"providerType": ProviderOIDC,
			"displayName":  "Generic OIDC (Keycloak / Okta / Auth0 / Entra ID / Casdoor)",
			"config": map[string]any{
				"issuer":   "https://idp.example.com",
				"clientId": "",
				"scopes":   []string{"openid", "profile", "email", "groups"},
			},
			"claimMapping": map[string]string{"username": "preferred_username", "email": "email", "displayName": "name", "groups": "groups"},
		},
		{
			"providerType": ProviderSAML,
			"displayName":  "Enterprise SAML 2.0 SP (Okta / Entra ID / ADFS / Ping / Keycloak)",
			"config": map[string]any{
				"idpMetadataUrl":    "",
				"idpMetadataXml":    "",
				"entityId":          "",
				"ssoUrl":            "",
				"sloUrl":            "",
				"idpCertPem":        "",
				"nameIdFormat":      "urn:oasis:names:tc:SAML:1.1:nameid-format:emailAddress",
				"signAuthnRequests": true,
				"allowIdpInitiated": false,
			},
			"claimMapping": map[string]string{
				"username":    "uid",
				"email":       "email",
				"displayName": "displayName",
				"groups":      "groups",
				"department":  "department",
			},
		},
		{
			"providerType": ProviderGitHub,
			"displayName":  "GitHub OAuth2",
			"config": map[string]any{
				"authorizeUrl": "https://github.com/login/oauth/authorize",
				"tokenUrl":     "https://github.com/login/oauth/access_token",
				"userInfoUrl":  "https://api.github.com/user",
				"clientId":     "",
				"scopes":       []string{"read:user", "user:email"},
			},
			"claimMapping": map[string]string{"username": "login", "email": "email", "displayName": "name"},
		},
		{
			"providerType": ProviderWeCom,
			"displayName":  "企业微信 WeCom OAuth2 / OIDC",
			"config": map[string]any{
				"authorizeUrl": "https://open.weixin.qq.com/connect/oauth2/authorize",
				"tokenUrl":     "https://qyapi.weixin.qq.com/cgi-bin/gettoken",
				"userInfoUrl":  "https://qyapi.weixin.qq.com/cgi-bin/auth/getuserinfo",
				"corpId":       "",
				"agentId":      "",
				"scopes":       []string{"snsapi_base"},
			},
			"claimMapping": map[string]string{"username": "userid", "email": "email", "displayName": "name"},
		},
		{
			"providerType": ProviderDingTalk,
			"displayName":  "钉钉 DingTalk OAuth2",
			"config": map[string]any{
				"authorizeUrl": "https://login.dingtalk.com/oauth2/auth",
				"tokenUrl":     "https://api.dingtalk.com/v1.0/oauth2/userAccessToken",
				"userInfoUrl":  "https://api.dingtalk.com/v1.0/contact/users/me",
				"clientId":     "",
				"scopes":       []string{"openid", "corpid"},
			},
			"claimMapping": map[string]string{"username": "unionId", "email": "email", "displayName": "nick"},
		},
		{
			"providerType": ProviderFeishu,
			"displayName":  "飞书 Feishu / Lark OIDC",
			"config": map[string]any{
				"authorizeUrl": "https://open.feishu.cn/open-apis/authen/v1/authorize",
				"tokenUrl":     "https://open.feishu.cn/open-apis/authen/v2/oauth/token",
				"userInfoUrl":  "https://open.feishu.cn/open-apis/authen/v1/user_info",
				"clientId":     "",
				"scopes":       []string{"contact:user.email:readonly"},
			},
			"claimMapping": map[string]string{"username": "en_name", "email": "email", "displayName": "name"},
		},
		{
			"providerType": ProviderLDAP,
			"displayName":  "LDAP / Active Directory (go-ldap/v3)",
			"config": map[string]any{
				"url":         "ldap://127.0.0.1:389",
				"bindDn":      "cn=admin,dc=example,dc=com",
				"baseDn":      "dc=example,dc=com",
				"userFilter":  "(|(uid=%s)(sAMAccountName=%s)(mail=%s))",
				"useStartTls": false,
			},
			"claimMapping": map[string]string{"username": "uid", "email": "mail", "displayName": "cn", "groups": "memberOf"},
		},
	}
}

func resolveUserDepartment(res *ResolvedIdentity) string {
	if res == nil {
		return ""
	}
	if res.User.Attributes != nil {
		if d, ok := res.User.Attributes["department"].(string); ok && strings.TrimSpace(d) != "" {
			return strings.TrimSpace(d)
		}
	}
	if len(res.EffectiveGroups) > 0 {
		return res.EffectiveGroups[0]
	}
	return ""
}
