package auth

import (
	"context"
	"fmt"
	"log/slog"
	"net/http"
	"os"
	"strings"

	"github.com/acme/ontology/internal/platform/apperr"
	"github.com/acme/ontology/internal/platform/metrics"
	"github.com/acme/ontology/internal/tenant"
)

// Principal kinds and PBAC/Break-Glass headers.
const (
	KindUser    = "USER"
	KindAgent   = "AGENT"
	KindService = "SERVICE"

	// HeaderPurpose carries the caller's active PBAC compliance purpose code (or comma-separated list).
	HeaderPurpose = "X-Onto-Purpose"
	// HeaderJustification carries mandatory audit justification for high-risk or declassification operations.
	HeaderJustification = "X-Onto-Justification"
)

// Principal is an authenticated caller.
type Principal struct {
	ID         string
	Kind       string
	OnBehalfOf string // for agents: the user the agent acts for
	OrgID      string // active tenant/organization boundary (defaults to "default" in dev headers)
	// AccountOrgID is the organization of the account while it works in another one (ApplyOrgOverride), otherwise empty.
	AccountOrgID string
	Groups       []string
	Roles        []string
	// Scopes are the OAuth scopes granted to the token ("scope" or "scp" claim); nil for
	// development header authentication.
	Scopes []string
	// AllowedOntologies limits the token to these ontologies ("allowed_ontologies" claim, set for applications
	// restricted to some); nil means no limit. For an agent they are the ontologies an administrator lets it use,
	// so a token of an agent without the claim covers none.
	AllowedOntologies []string
	// Clearance is the effective sensitivity clearance from IAM ("PUBLIC"|"INTERNAL"|"CONFIDENTIAL"|"RESTRICTED").
	Clearance string
	// Markings are the caller's CBAC markings (e.g. "COMPARTMENT:FINANCE", "ORGANIZATION:EAST").
	Markings []string
	// DeclassifyMarkings lists the explicit marking IDs this caller is authorized to remove/declassify.
	DeclassifyMarkings []string
	// Purpose is the primary active verified PBAC compliance purpose for this request (empty if none verified).
	Purpose string
	// AuthorizedPurposes lists all verified active PBAC purposes for this request (already checked against IAM grants).
	AuthorizedPurposes []string
	// PurposeOntologies maps each verified purpose code to its optional AllowedOntologies restriction (empty = all).
	PurposeOntologies map[string][]string
	// RequestedPurpose records the raw purpose requested via X-Onto-Purpose or JWT claim for diagnostics.
	RequestedPurpose string
	// EmergencySessionID is set whenever the caller operates under an active unexpired Break-Glass session.
	EmergencySessionID string
	// Email, Department, and Attributes supply ABAC claims for declarative Restricted Views.
	Email      string
	Department string
	Attributes map[string]any
}

// AuthorizedPurposesForOntology returns the caller's verified active purposes permitted for ontology.
func (p Principal) AuthorizedPurposesForOntology(ontology string) []string {
	if len(p.AuthorizedPurposes) == 0 {
		return nil
	}
	if len(p.PurposeOntologies) == 0 || ontology == "" {
		return append([]string(nil), p.AuthorizedPurposes...)
	}
	out := make([]string, 0, len(p.AuthorizedPurposes))
	for _, code := range p.AuthorizedPurposes {
		allowed := p.PurposeOntologies[code]
		if len(allowed) == 0 {
			out = append(out, code)
			continue
		}
		for _, o := range allowed {
			if o == ontology {
				out = append(out, code)
				break
			}
		}
	}
	return out
}

// Authenticator identifies the caller of an HTTP request.
type Authenticator interface {
	Authenticate(r *http.Request) (Principal, error)
}

// Mapping turns token claims into a principal.
type Mapping struct {
	GroupsClaim     string // default "groups"
	KindClaim       string // default "actor_kind"; values USER or SERVICE
	RequireOrgClaim bool   // when true, tokens without an org_id/org claim are rejected with 401
}

// Principal maps claims. A delegation token (RFC 8693) carries the user in "sub" and the acting
// agent in "act.sub"; it maps to an AGENT principal acting on behalf of that user.
func (m Mapping) Principal(c Claims) (Principal, error) {
	groupsClaim, kindClaim := m.GroupsClaim, m.KindClaim
	if groupsClaim == "" {
		groupsClaim = "groups"
	}
	if kindClaim == "" {
		kindClaim = "actor_kind"
	}
	sub := c.String("sub")
	if sub == "" {
		return Principal{}, invalid("the sub claim is required")
	}
	rawOrg := strings.TrimSpace(c.String("org_id"))
	if rawOrg == "" {
		rawOrg = strings.TrimSpace(c.String("org"))
	}
	if rawOrg == "" && m.RequireOrgClaim {
		return Principal{}, invalid("the org_id claim is required")
	}
	orgID, err := tenant.NormalizeOrgID(rawOrg)
	if err != nil {
		return Principal{}, invalid("%v", err)
	}
	attrs, _ := c["attributes"].(map[string]any)
	dept := strings.TrimSpace(c.String("department"))
	if dept == "" && attrs != nil {
		if d, ok := attrs["department"].(string); ok {
			dept = strings.TrimSpace(d)
		}
	}
	p := Principal{
		ID:                 sub,
		Kind:               KindUser,
		OrgID:              orgID,
		Groups:             c.Strings(groupsClaim),
		Roles:              c.Strings("roles"),
		Scopes:             scopes(c),
		Clearance:          strings.ToUpper(strings.TrimSpace(c.String("clearance"))),
		Markings:           c.Strings("markings"),
		DeclassifyMarkings: c.Strings("declassify_markings"),
		RequestedPurpose:   strings.TrimSpace(c.String("purpose")),
		EmergencySessionID: strings.TrimSpace(c.String("emergency_session_id")),
		Email:              strings.TrimSpace(c.String("email")),
		Department:         dept,
		Attributes:         attrs,
	}
	if reqPurposes := SplitList(p.RequestedPurpose); len(reqPurposes) > 0 {
		p.AuthorizedPurposes = reqPurposes
		p.Purpose = reqPurposes[0]
	} else if claimPurposes := c.Strings("purpose"); len(claimPurposes) > 0 {
		p.AuthorizedPurposes = dedupSorted(claimPurposes)
		if len(p.AuthorizedPurposes) > 0 {
			p.Purpose = p.AuthorizedPurposes[0]
			p.RequestedPurpose = strings.Join(p.AuthorizedPurposes, ",")
		}
	}
	if v, ok := c["allowed_ontologies"]; ok && v != nil {
		p.AllowedOntologies = append([]string{}, c.Strings("allowed_ontologies")...)
	}
	if act, ok := c["act"].(map[string]any); ok {
		agent, _ := act["sub"].(string)
		if agent == "" {
			return Principal{}, invalid("the act claim must contain sub")
		}
		p.ID, p.Kind, p.OnBehalfOf = agent, KindAgent, sub
		return withoutOpenLimit(p), nil
	}
	switch k := strings.ToUpper(c.String(kindClaim)); k {
	case "", KindUser:
	case KindService:
		p.Kind = KindService
	case KindAgent:
		p.Kind = KindAgent // no act claim: the agent acts for nobody, so it may see and edit nothing protected
		return withoutOpenLimit(p), nil
	default:
		return Principal{}, invalid("unknown %s %q", kindClaim, k)
	}
	return p, nil
}

func withoutOpenLimit(agent Principal) Principal {
	if agent.AllowedOntologies == nil {
		agent.AllowedOntologies = []string{}
	}
	return agent
}

// scopes reads the granted scopes: "scope" is a space-separated string (RFC 8693 / RFC 9068);
// some providers use "scp", as a string or an array.
func scopes(c Claims) []string {
	if s := c.String("scope"); s != "" {
		return strings.Fields(s)
	}
	var out []string
	for _, v := range c.Strings("scp") {
		out = append(out, strings.Fields(v)...)
	}
	return out
}

// HasScopes reports whether p was granted every scope in want.
func HasScopes(p Principal, want []string) bool {
	for _, w := range want {
		found := false
		for _, s := range p.Scopes {
			if s == w {
				found = true
				break
			}
		}
		if !found {
			return false
		}
	}
	return true
}

func unauthenticated(format string, args ...any) error {
	return apperr.New(http.StatusUnauthorized, "UNAUTHENTICATED", format, args...)
}

// BearerAuthenticator verifies "Authorization: Bearer <JWT or onto_pat_*>".
type BearerAuthenticator struct {
	Verifier *Verifier
	Mapping  Mapping
	Policy   *RuntimePolicy // optional: enforces <1s JTI/user revocation, live clearance, and PAT verification
	// EnforceScopes requires the platform scopes (see checkAccess). Only the built-in IAM issues them.
	EnforceScopes bool
}

// Authenticate implements Authenticator.
func (b *BearerAuthenticator) Authenticate(r *http.Request) (Principal, error) {
	scheme, token, ok := strings.Cut(r.Header.Get("Authorization"), " ")
	token = strings.TrimSpace(token)
	if !ok || !strings.EqualFold(scheme, "Bearer") || token == "" {
		return Principal{}, unauthenticated("a bearer token is required")
	}
	if strings.HasPrefix(token, "onto_pat_") && b.Policy != nil {
		p, err := b.Policy.VerifyPAT(r.Context(), token)
		if err != nil {
			return Principal{}, unauthenticated("%v", err)
		}
		if err := checkAccess(p, r, b.EnforceScopes); err != nil {
			return Principal{}, err
		}
		p, err = ApplyOrgOverride(p, r)
		if err != nil {
			return Principal{}, err
		}
		p = b.applyLivePurposeAndEmergency(p, r)
		return b.enforceTenantRuntime(p)
	}
	claims, err := b.Verifier.Verify(r.Context(), token)
	if err != nil {
		return Principal{}, unauthenticated("%v", err)
	}
	p, err := b.Mapping.Principal(claims)
	if err != nil {
		return Principal{}, unauthenticated("%v", err)
	}
	if b.Policy != nil {
		if err := b.Policy.CheckRevoked(claims.String("jti"), p.ID, p.OnBehalfOf); err != nil {
			return Principal{}, unauthenticated("%v", err)
		}
		effectiveSub := p.ID
		if p.OnBehalfOf != "" {
			effectiveSub = p.OnBehalfOf
		}
		p.Clearance = b.Policy.EffectiveClearance(p.OrgID, effectiveSub, p.Groups, p.Clearance)
		p.Markings = b.Policy.EffectiveMarkings(p.OrgID, effectiveSub, p.Groups, p.Markings)
		p.DeclassifyMarkings = b.Policy.EffectiveDeclassifyMarkings(p.OrgID, effectiveSub, p.Groups, p.Roles, p.DeclassifyMarkings)
	}
	if err := checkAccess(p, r, b.EnforceScopes); err != nil {
		return Principal{}, err
	}
	p, err = ApplyOrgOverride(p, r)
	if err != nil {
		return Principal{}, err
	}
	p = b.applyLivePurposeAndEmergency(p, r)
	return b.enforceTenantRuntime(p)
}

func (b *BearerAuthenticator) applyLivePurposeAndEmergency(p Principal, r *http.Request) Principal {
	if r != nil {
		if hdr := strings.TrimSpace(r.Header.Get(HeaderPurpose)); hdr != "" {
			p.RequestedPurpose = hdr
		}
	}
	reqCodes := SplitList(p.RequestedPurpose)
	if b.Policy == nil {
		if len(reqCodes) > 0 {
			p.AuthorizedPurposes = dedupSorted(reqCodes)
			p.Purpose = p.AuthorizedPurposes[0]
		}
		return p
	}
	effectiveSub := p.ID
	if p.OnBehalfOf != "" {
		effectiveSub = p.OnBehalfOf
	}
	// Overlay active unexpired Break-Glass emergency session (sub-second expiry enforced locally).
	if emg, ok := b.Policy.ActiveEmergency(p.OrgID, effectiveSub); ok {
		p.EmergencySessionID = emg.SessionID
		if len(emg.GrantedRoles) > 0 {
			p.Roles = dedupSorted(append(append([]string(nil), p.Roles...), emg.GrantedRoles...))
		}
		if len(emg.GrantedMarkings) > 0 {
			p.Markings = dedupSorted(append(append([]string(nil), p.Markings...), emg.GrantedMarkings...))
		}
	} else {
		// Clear any stale JWT emergency_session_id once expired/revoked in live RuntimePolicy.
		if b.Policy.EmergencySynced() {
			p.EmergencySessionID = ""
		}
	}
	// Verify requested purposes against live IAM purpose_grant + active Break-Glass granted_purposes.
	if len(reqCodes) == 0 {
		p.AuthorizedPurposes = nil
		p.Purpose = ""
		p.PurposeOntologies = nil
		return p
	}
	verified, ontMap := b.Policy.VerifyRequestedPurposes(p.OrgID, effectiveSub, p.Groups, reqCodes)
	p.AuthorizedPurposes = verified
	p.PurposeOntologies = ontMap
	if len(verified) > 0 {
		p.Purpose = verified[0]
	} else {
		p.Purpose = ""
	}
	return p
}

func (b *BearerAuthenticator) enforceTenantRuntime(p Principal) (Principal, error) {
	if b.Policy == nil {
		return p, nil
	}
	if b.Policy.IsOrgSuspended(p.OrgID) {
		metrics.CountTenantSuspendedBlocked(p.OrgID)
		return Principal{}, apperr.New(http.StatusForbidden, "ORGANIZATION_SUSPENDED",
			"organization %q is suspended or offboarded", p.OrgID)
	}
	if !b.Policy.AllowOrgQPS(p.OrgID) {
		metrics.CountTenantRateLimited(p.OrgID)
		return Principal{}, apperr.New(http.StatusTooManyRequests, "TENANT_RATE_LIMITED",
			"organization %q exceeded configured API QPS limit", p.OrgID)
	}
	return p, nil
}

// RuntimePolicyOf extracts the live *RuntimePolicy from a BearerAuthenticator, if present.
func RuntimePolicyOf(a Authenticator) *RuntimePolicy {
	if ba, ok := a.(*BearerAuthenticator); ok && ba != nil {
		return ba.Policy
	}
	return nil
}

// HeaderAuthenticator trusts X-Actor, X-Actor-Kind, X-On-Behalf-Of, X-Actor-Groups,
// X-Actor-Roles, X-Actor-Markings, and X-Org-Id. Local development only: anyone can claim any identity.
type HeaderAuthenticator struct{}

// Authenticate implements Authenticator.
func (HeaderAuthenticator) Authenticate(r *http.Request) (Principal, error) {
	orgID, err := tenant.NormalizeOrgID(r.Header.Get(tenant.OrgHeader))
	if err != nil {
		return Principal{}, apperr.BadRequest("INVALID_ORG_ID", "%v", err)
	}
	reqPurpose := strings.TrimSpace(r.Header.Get(HeaderPurpose))
	reqPurposes := SplitList(reqPurpose)
	var authPurposes []string
	if grantedRaw := strings.TrimSpace(r.Header.Get("X-Actor-Purposes")); grantedRaw != "" {
		grantedSet := map[string]bool{}
		for _, g := range SplitList(grantedRaw) {
			grantedSet[g] = true
		}
		for _, rp := range reqPurposes {
			if grantedSet[rp] {
				authPurposes = append(authPurposes, rp)
			}
		}
	} else {
		authPurposes = reqPurposes
	}
	primaryPurpose := ""
	if len(authPurposes) > 0 {
		primaryPurpose = authPurposes[0]
	}
	p := Principal{
		ID:                 r.Header.Get("X-Actor"),
		Kind:               strings.ToUpper(r.Header.Get("X-Actor-Kind")),
		OnBehalfOf:         r.Header.Get("X-On-Behalf-Of"),
		OrgID:              orgID,
		Groups:             SplitList(r.Header.Get("X-Actor-Groups")),
		Roles:              SplitList(r.Header.Get("X-Actor-Roles")),
		Markings:           SplitList(r.Header.Get("X-Actor-Markings")),
		DeclassifyMarkings: SplitList(r.Header.Get("X-Actor-Declassify-Markings")),
		Purpose:            primaryPurpose,
		AuthorizedPurposes: authPurposes,
		RequestedPurpose:   reqPurpose,
		EmergencySessionID: strings.TrimSpace(r.Header.Get("X-Emergency-Session-Id")),
		Email:              strings.TrimSpace(r.Header.Get("X-Actor-Email")),
		Department:         strings.TrimSpace(r.Header.Get("X-Actor-Department")),
	}
	if p.ID == "" {
		return Principal{}, unauthenticated("missing X-Actor header")
	}
	if p.Kind == "" {
		p.Kind = KindUser
	}
	if p.Kind != KindUser && p.Kind != KindAgent && p.Kind != KindService {
		return Principal{}, apperr.BadRequest("INVALID_ACTOR", "X-Actor-Kind must be USER, AGENT or SERVICE")
	}
	return p, nil
}

type principalCtxKey struct{}

// WithPrincipal attaches p to ctx for downstream writePolicy and quota enforcement.
func WithPrincipal(ctx context.Context, p Principal) context.Context {
	return context.WithValue(ctx, principalCtxKey{}, p)
}

// PrincipalFrom extracts an authenticated Principal previously attached via WithPrincipal.
func PrincipalFrom(ctx context.Context) (Principal, bool) {
	if ctx == nil {
		return Principal{}, false
	}
	p, ok := ctx.Value(principalCtxKey{}).(Principal)
	return p, ok
}

// IsPlatformAdmin reports whether p is in the group sys_admin or has the role platform_admin. Every organization names its
// groups and roles itself, so it takes OfPlatformOrg as well to be an administrator of the platform.
func IsPlatformAdmin(p Principal) bool {
	return HasAnyGroup(p, []string{"sys_admin"}) || intersects(p.Roles, []string{"platform_admin"})
}

// OfPlatformOrg reports whether the account belongs to the platform organization (tenant.DefaultOrgID), whichever
// organization it works in.
func (p Principal) OfPlatformOrg() bool {
	org := p.AccountOrgID
	if org == "" {
		org = p.OrgID
	}
	return org == "" || org == tenant.DefaultOrgID
}

// ApplyOrgOverride lets administrators of the platform organization (tenant.DefaultOrgID) work in the organization that
// the X-Org-Id header names. Everyone else gets 403 CROSS_TENANT_FORBIDDEN for any organization but their own, also
// administrators of another organization, whose groups and roles may have the same names.
func ApplyOrgOverride(p Principal, r *http.Request) (Principal, error) {
	if p.OrgID == "" {
		p.OrgID = tenant.DefaultOrgID
	}
	if r == nil {
		return p, nil
	}
	hdr := strings.TrimSpace(r.Header.Get(tenant.OrgHeader))
	if hdr == "" {
		return p, nil
	}
	targetOrg, err := tenant.NormalizeOrgID(hdr)
	if err != nil {
		return Principal{}, apperr.BadRequest("INVALID_ORG_ID", "%v", err)
	}
	if targetOrg != p.OrgID {
		if !p.OfPlatformOrg() || !IsPlatformAdmin(p) {
			return Principal{}, apperr.New(http.StatusForbidden, "CROSS_TENANT_FORBIDDEN",
				"switching to organization %q requires platform_admin privileges in the platform organization %q", targetOrg, tenant.DefaultOrgID)
		}
		p.AccountOrgID, p.OrgID = p.OrgID, targetOrg
	}
	return p, nil
}

// SplitList splits a comma-separated list, dropping empty items.
func SplitList(s string) []string {
	var out []string
	for _, item := range strings.Split(s, ",") {
		if item = strings.TrimSpace(item); item != "" {
			out = append(out, item)
		}
	}
	return out
}

// HasAnyGroup reports whether p belongs to at least one of groups.
func HasAnyGroup(p Principal, groups []string) bool {
	return intersects(p.Groups, groups)
}

// FromEnv builds the authenticator from configuration:
//
//	ONTO_AUTH_DEV_HEADERS=true   trust X-Actor headers (development only)
//	ONTO_OIDC_ISSUER             issuer URL (required otherwise)
//	ONTO_OIDC_AUDIENCE           comma-separated accepted audiences (required otherwise)
//	ONTO_OIDC_GROUPS_CLAIM       default "groups"
//	ONTO_OIDC_KIND_CLAIM         default "actor_kind"
//	ONTO_IAM_URL                 built-in IAM; enables revocation, live clearances, PATs and token scopes
//	ONTO_IAM_SERVICE_TOKEN       credential for the IAM policy endpoints (required with ONTO_IAM_URL)
//	ONTO_OIDC_JWKS_URL           where the signing keys are, if not where the issuer says; plain http only at ONTO_IAM_URL
//	ONTO_OIDC_ALLOW_HTTP=true    allow a plain-http issuer on a non-loopback host (development only)
//
// The boolean result reports development mode.
func FromEnv(ctx context.Context) (Authenticator, bool, error) {
	return FromEnvAudiences(ctx, SplitList(os.Getenv("ONTO_OIDC_AUDIENCE")))
}

// FromEnvAudiences is FromEnv with explicit accepted audiences instead of ONTO_OIDC_AUDIENCE (the MCP
// server accepts only tokens issued for its own resource URI, RFC 8707).
func FromEnvAudiences(ctx context.Context, audiences []string) (Authenticator, bool, error) {
	if os.Getenv("ONTO_AUTH_DEV_HEADERS") == "true" {
		slog.Warn("authentication trusts unverified X-Actor headers (ONTO_AUTH_DEV_HEADERS=true); development only")
		return HeaderAuthenticator{}, true, nil
	}
	issuer := os.Getenv("ONTO_OIDC_ISSUER")
	if issuer == "" || len(audiences) == 0 {
		return nil, false, fmt.Errorf("set ONTO_OIDC_ISSUER and ONTO_OIDC_AUDIENCE (or ONTO_AUTH_DEV_HEADERS=true for local development)")
	}
	iamURL := strings.TrimSpace(os.Getenv("ONTO_IAM_URL"))
	v, err := NewOIDCVerifier(ctx, issuer, audiences, Options{
		AllowHTTP: os.Getenv("ONTO_OIDC_ALLOW_HTTP") == "true",
		JWKSURL:   strings.TrimSpace(os.Getenv("ONTO_OIDC_JWKS_URL")),
		IAMURL:    iamURL,
	})
	if err != nil {
		return nil, false, err
	}
	var policy *RuntimePolicy
	if iamURL != "" {
		serviceToken := strings.TrimSpace(os.Getenv("ONTO_IAM_SERVICE_TOKEN"))
		if serviceToken == "" {
			return nil, false, fmt.Errorf("ONTO_IAM_URL is set, so ONTO_IAM_SERVICE_TOKEN is required to read revocations and clearances; use the same value as iam-service")
		}
		policy = NewRuntimePolicy(ctx, iamURL, serviceToken, os.Getenv("ONTO_DB_DSN"))
	}
	reqOrg := os.Getenv("ONTO_OIDC_REQUIRE_ORG") == "true" || (iamURL != "" && os.Getenv("ONTO_OIDC_REQUIRE_ORG") != "false")
	return &BearerAuthenticator{
		Verifier: v,
		Mapping: Mapping{
			GroupsClaim:     os.Getenv("ONTO_OIDC_GROUPS_CLAIM"),
			KindClaim:       os.Getenv("ONTO_OIDC_KIND_CLAIM"),
			RequireOrgClaim: reqOrg,
		},
		Policy:        policy,
		EnforceScopes: policy != nil,
	}, false, nil
}
