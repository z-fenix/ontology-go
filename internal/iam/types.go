package iam

import (
	"encoding/json"
	"time"
)

// EventsChannel is the PostgreSQL LISTEN/NOTIFY channel used to broadcast real-time
// IAM policy changes (clearance updates, user disabling, JTI/PAT revocations).
const EventsChannel = "iam_events"

// Sensitivity / Clearance constants aligned with internal/spec.Sensitivity.
const (
	ClearancePublic       = "PUBLIC"
	ClearanceInternal     = "INTERNAL"
	ClearanceConfidential = "CONFIDENTIAL"
	ClearanceRestricted   = "RESTRICTED"
)

// Multi-dimensional CBAC Marking categories (mandatory AND access control).
const (
	MarkingCategoryClassification = "CLASSIFICATION"
	MarkingCategoryCompartment    = "COMPARTMENT"
	MarkingCategoryExportControl  = "EXPORT_CONTROL"
	MarkingCategoryOrganization   = "ORGANIZATION"
)

// User statuses.
const (
	UserStatusActive   = "ACTIVE"
	UserStatusDisabled = "DISABLED"
	UserStatusLocked   = "LOCKED"
	UserStatusErased   = "ERASED"
)

// Signing key statuses.
const (
	KeyStatusActive     = "ACTIVE"
	KeyStatusVerifyOnly = "VERIFY_ONLY"
	KeyStatusRetired    = "RETIRED"
)

// Identity provider types.
const (
	ProviderOIDC     = "OIDC"
	ProviderSAML     = "SAML"
	ProviderGitHub   = "GITHUB"
	ProviderWeCom    = "WECOM"
	ProviderDingTalk = "DINGTALK"
	ProviderFeishu   = "FEISHU"
	ProviderLDAP     = "LDAP"
)

// Organization lifecycle statuses.
const (
	OrgStatusActive     = "ACTIVE"
	OrgStatusSuspended  = "SUSPENDED"
	OrgStatusDisabled   = "DISABLED"
	OrgStatusOffboarded = "OFFBOARDED"
)

// SCIM bearer token lifecycle statuses.
const (
	SCIMTokenStatusActive  = "ACTIVE"
	SCIMTokenStatusRevoked = "REVOKED"
)

// SCIMToken is a tenant-scoped bearer credential for RFC 7643/7644 SCIM 2.0 directory sync.
type SCIMToken struct {
	ID          string     `json:"id"`
	OrgID       string     `json:"orgId"`
	Name        string     `json:"name"`
	TokenPrefix string     `json:"tokenPrefix"`
	TokenHash   string     `json:"-"`
	Description string     `json:"description,omitempty"`
	Status      string     `json:"status"` // ACTIVE | REVOKED
	ExpiresAt   *time.Time `json:"expiresAt,omitempty"`
	LastUsedAt  *time.Time `json:"lastUsedAt,omitempty"`
	CreatedBy   string     `json:"createdBy,omitempty"`
	CreatedAt   time.Time  `json:"createdAt"`
	RevokedAt   *time.Time `json:"revokedAt,omitempty"`
}

// PasswordPolicy governs organization-wide password requirements and brute-force lockout.
type PasswordPolicy struct {
	MinLength         int  `json:"minLength"`
	RequireNumber     bool `json:"requireNumber"`
	MaxFailedAttempts int  `json:"maxFailedAttempts"`
	LockoutMinutes    int  `json:"lockoutMinutes"`
}

// DefaultPasswordPolicy returns sensible enterprise defaults.
func DefaultPasswordPolicy() PasswordPolicy {
	return PasswordPolicy{
		MinLength:         8,
		RequireNumber:     true,
		MaxFailedAttempts: 5,
		LockoutMinutes:    15,
	}
}

// Organization is a multi-tenant IAM boundary.
type Organization struct {
	ID                string         `json:"id"`
	Name              string         `json:"name"`
	DisplayName       string         `json:"displayName"`
	Description       string         `json:"description"`
	Status            string         `json:"status"` // ACTIVE | SUSPENDED | DISABLED | OFFBOARDED
	PasswordPolicy    PasswordPolicy `json:"passwordPolicy"`
	MFARequired       bool           `json:"mfaRequired"`
	DemoLoginEnabled  bool           `json:"demoLoginEnabled"`
	AccessTokenTTLS   int            `json:"accessTokenTtlSeconds"`
	RefreshTokenTTLS  int            `json:"refreshTokenTtlSeconds"`
	AllowedOntologies []string       `json:"allowedOntologies"`
	SuspendedAt       *time.Time     `json:"suspendedAt,omitempty"`
	SuspendedReason   string         `json:"suspendedReason,omitempty"`
	OffboardedAt      *time.Time     `json:"offboardedAt,omitempty"`
	CreatedAt         time.Time      `json:"createdAt"`
	UpdatedAt         time.Time      `json:"updatedAt"`
}

// OrganizationQuota defines hard ceilings and warning thresholds for one tenant organization.
type OrganizationQuota struct {
	OrgID              string    `json:"orgId"`
	MaxObjects         int64     `json:"maxObjects"`
	MaxStorageBytes    int64     `json:"maxStorageBytes"`
	MaxAPIQPS          int       `json:"maxApiQps"`
	MaxUsers           int       `json:"maxUsers"`
	MaxDailyLLMCostCny float64   `json:"maxDailyLlmCostCny"`
	WarnThresholdPct   int       `json:"warnThresholdPct"`
	UpdatedBy          string    `json:"updatedBy,omitempty"`
	CreatedAt          time.Time `json:"createdAt,omitempty"`
	UpdatedAt          time.Time `json:"updatedAt,omitempty"`
}

// DefaultOrganizationQuota returns production-safe initial tenant quotas.
func DefaultOrganizationQuota(orgID string) OrganizationQuota {
	return OrganizationQuota{
		OrgID:              orgID,
		MaxObjects:         1_000_000,
		MaxStorageBytes:    10 << 30, // 10 GiB
		MaxAPIQPS:          200,
		MaxUsers:           500,
		MaxDailyLLMCostCny: 500.0,
		WarnThresholdPct:   80,
	}
}

// OrganizationUsage reports live measured consumption for one tenant organization.
type OrganizationUsage struct {
	OrgID           string            `json:"orgId"`
	Objects         int64             `json:"objects"`
	StorageBytes    int64             `json:"storageBytes"`
	Users           int64             `json:"users"`
	DailyLLMCostCny float64           `json:"dailyLlmCostCny"`
	ActiveSessions  int64             `json:"activeSessions"`
	ActivePATs      int64             `json:"activePats"`
	Quota           OrganizationQuota `json:"quota"`
}

// OrganizationLifecycleReceipt is an immutable compliance attestation for tenant lifecycle transitions.
type OrganizationLifecycleReceipt struct {
	ID            string           `json:"id"`
	OrgID         string           `json:"orgId"`
	OrgName       string           `json:"orgName"`
	Action        string           `json:"action"` // ONBOARD | SUSPEND | RESUME | OFFBOARD
	ActorID       string           `json:"actorId"`
	Justification string           `json:"justification"`
	ErasedSummary map[string]int64 `json:"erasedSummary,omitempty"`
	ReceiptHash   string           `json:"receiptHash"`
	HashAlg       string           `json:"hashAlg,omitempty"`
	CreatedAt     time.Time        `json:"createdAt"`
}

// ProviderDiscoveryMatch describes an org-scoped identity provider discovered by email domain or org slug.
type ProviderDiscoveryMatch struct {
	OrgID        string `json:"orgId"`
	OrgName      string `json:"orgName"`
	OrgStatus    string `json:"orgStatus"`
	ProviderID   string `json:"providerId"`
	ProviderName string `json:"providerName"`
	DisplayName  string `json:"displayName"`
	ProviderType string `json:"providerType"`
	LoginURL     string `json:"loginUrl"`
}

// Group represents a hierarchical department or security group.
type Group struct {
	ID          string    `json:"id"`
	OrgID       string    `json:"orgId"`
	ParentID    string    `json:"parentId,omitempty"`
	Name        string    `json:"name"`
	DisplayName string    `json:"displayName"`
	Path        string    `json:"path"`
	Clearance   string    `json:"clearance"`
	Description string    `json:"description"`
	ExternalID  string    `json:"externalId,omitempty"`
	MemberCount int       `json:"memberCount,omitempty"`
	CreatedAt   time.Time `json:"createdAt"`
	UpdatedAt   time.Time `json:"updatedAt"`
}

// User represents a human, service, or agent principal in IAM.
type User struct {
	ID                 string         `json:"id"`
	OrgID              string         `json:"orgId"`
	Username           string         `json:"username"`
	Email              string         `json:"email"`
	Phone              string         `json:"phone"`
	DisplayName        string         `json:"displayName"`
	AvatarURL          string         `json:"avatarUrl,omitempty"`
	Kind               string         `json:"kind"` // USER | SERVICE | AGENT
	Status             string         `json:"status"`
	PasswordHash       string         `json:"-"`
	PrimaryGroupID     string         `json:"primaryGroupId,omitempty"`
	ExternalID         string         `json:"externalId,omitempty"`
	Clearance          string         `json:"clearance,omitempty"`
	EffectiveClearance string         `json:"effectiveClearance,omitempty"`
	Attributes         map[string]any `json:"attributes,omitempty"`
	MFAEnabled         bool           `json:"mfaEnabled"`
	MFASecretEnc       []byte         `json:"-"`
	MFARecoveryHashes  []string       `json:"-"`
	FailedLoginCount   int            `json:"failedLoginCount"`
	LockedUntil        *time.Time     `json:"lockedUntil,omitempty"`
	LastLoginAt        *time.Time     `json:"lastLoginAt,omitempty"`
	Groups             []string       `json:"groups,omitempty"`
	GroupIDs           []string       `json:"groupIds,omitempty"`
	Roles              []string       `json:"roles,omitempty"`
	Markings           []string       `json:"markings,omitempty"`
	DeclassifyMarkings []string       `json:"declassifyMarkings,omitempty"`
	CreatedAt          time.Time      `json:"createdAt"`
	UpdatedAt          time.Time      `json:"updatedAt"`
}

// Role is a named RBAC role synchronized to OpenFGA `role:<name>#assignee` (nameWithOrganization).
type Role struct {
	ID            string    `json:"id"`
	OrgID         string    `json:"orgId"`
	Name          string    `json:"name"`
	DisplayName   string    `json:"displayName"`
	Description   string    `json:"description"`
	SystemBuiltin bool      `json:"systemBuiltin"`
	CreatedAt     time.Time `json:"createdAt"`
	UpdatedAt     time.Time `json:"updatedAt"`
}

// RoleAssignment binds a user or group to a role.
type RoleAssignment struct {
	RoleID      string     `json:"roleId"`
	RoleName    string     `json:"roleName,omitempty"`
	SubjectType string     `json:"subjectType"` // user | group
	SubjectID   string     `json:"subjectId"`
	SubjectName string     `json:"subjectName,omitempty"`
	ExpiresAt   *time.Time `json:"expiresAt,omitempty"`
	CreatedAt   time.Time  `json:"createdAt"`
}

// PermissionGrant is an auditable platform authorization tuple mirrored into OpenFGA.
type PermissionGrant struct {
	ID          string    `json:"id"`
	OrgID       string    `json:"orgId"`
	SubjectType string    `json:"subjectType"` // user | group | role
	SubjectID   string    `json:"subjectId"`
	ObjectType  string    `json:"objectType"` // organization | application | ontology | resource
	ObjectID    string    `json:"objectId"`
	Relation    string    `json:"relation"`
	CreatedBy   string    `json:"createdBy"`
	CreatedAt   time.Time `json:"createdAt"`
}

// Marking defines a mandatory compartment/classification/export-control label enforced via CBAC AND semantics.
type Marking struct {
	ID          string    `json:"id"` // canonical CATEGORY:NAME (e.g. COMPARTMENT:FINANCE)
	OrgID       string    `json:"orgId"`
	Category    string    `json:"category"` // CLASSIFICATION | COMPARTMENT | EXPORT_CONTROL | ORGANIZATION
	Name        string    `json:"name"`
	DisplayName string    `json:"displayName"`
	Description string    `json:"description"`
	Color       string    `json:"color"`
	CreatedAt   time.Time `json:"createdAt"`
	UpdatedAt   time.Time `json:"updatedAt"`
}

// MarkingAssignment grants a Marking to a user or group within an organization.
type MarkingAssignment struct {
	MarkingID   string     `json:"markingId"`
	OrgID       string     `json:"orgId"`
	SubjectType string     `json:"subjectType"` // user | group
	SubjectID   string     `json:"subjectId"`
	SubjectName string     `json:"subjectName,omitempty"`
	GrantedBy   string     `json:"grantedBy,omitempty"`
	ExpiresAt   *time.Time `json:"expiresAt,omitempty"`
	CreatedAt   time.Time  `json:"createdAt"`
}

// Application is an OAuth 2.0 / OIDC client registered in IAM.
type Application struct {
	ClientID         string   `json:"clientId"`
	OrgID            string   `json:"orgId"`
	Name             string   `json:"name"`
	DisplayName      string   `json:"displayName"`
	Description      string   `json:"description"`
	ClientType       string   `json:"clientType"` // PUBLIC | CONFIDENTIAL | AGENT
	ClientSecretHash string   `json:"-"`
	RedirectURIs     []string `json:"redirectUris"`
	PostLogoutURIs   []string `json:"postLogoutUris"`
	GrantTypes       []string `json:"grantTypes"`
	AllowedScopes    []string `json:"allowedScopes"`
	// AllowedOntologies limits the application's tokens. Empty means every ontology for an application people sign
	// in to, and none for the tokens an agent obtains to act for somebody: it has to be granted each of them.
	AllowedOntologies []string  `json:"allowedOntologies"`
	HomepageURL       string    `json:"homepageUrl,omitempty"`
	RequirePKCE       bool      `json:"requirePkce"`
	RequireConsent    bool      `json:"requireConsent"`
	AccessTokenTTLS   int       `json:"accessTokenTtlSeconds"`
	RefreshTokenTTLS  int       `json:"refreshTokenTtlSeconds"`
	Enabled           bool      `json:"enabled"`
	CreatedAt         time.Time `json:"createdAt"`
	UpdatedAt         time.Time `json:"updatedAt"`
}

// SigningKey holds an RS256 or ES256 keypair persisted encrypted at rest.
type SigningKey struct {
	KID           string          `json:"kid"`
	Alg           string          `json:"alg"`    // RS256 | ES256
	Status        string          `json:"status"` // ACTIVE | VERIFY_ONLY | RETIRED
	PublicJWK     json.RawMessage `json:"publicJwk"`
	PrivatePEMEnc []byte          `json:"-"`
	CreatedAt     time.Time       `json:"createdAt"`
	RotatedAt     *time.Time      `json:"rotatedAt,omitempty"`
}

// FederationState remembers a sign-in started at an external identity provider until its callback.
type FederationState struct {
	State      string
	ProviderID string
	ReturnTo   string
	ExpiresAt  time.Time
	// LinkUserID and LinkSession are set when a signed-in user links the external identity to their account
	// instead of signing in with it. Only the browser session that started the link may finish it.
	LinkUserID  string
	LinkSession string // hash of the session ID
}

// AuthCode stores a single-use OAuth2 authorization code.
type AuthCode struct {
	Code                string
	ClientID            string
	UserID              string
	RedirectURI         string
	Scopes              []string
	Nonce               string
	CodeChallenge       string
	CodeChallengeMethod string
	ExpiresAt           time.Time
	UsedAt              *time.Time
	CreatedAt           time.Time
}

// DeviceCode stores an RFC 8628 Device Authorization Grant code.
type DeviceCode struct {
	DeviceCode string    `json:"deviceCode"`
	UserCode   string    `json:"userCode"`
	ClientID   string    `json:"clientId"`
	Scopes     []string  `json:"scopes"`
	Status     string    `json:"status"` // PENDING | APPROVED | DENIED | CONSUMED
	UserID     string    `json:"userId,omitempty"`
	IntervalS  int       `json:"intervalSeconds"`
	ExpiresAt  time.Time `json:"expiresAt"`
	CreatedAt  time.Time `json:"createdAt"`
}

// Session represents an active browser SSO or OAuth refresh session.
type Session struct {
	ID               string     `json:"id"`
	UserID           string     `json:"userId"`
	Username         string     `json:"username,omitempty"`
	OrgID            string     `json:"orgId"`
	ClientID         string     `json:"clientId"`
	RefreshTokenHash string     `json:"-"`
	TokenFamilyID    string     `json:"tokenFamilyId,omitempty"`
	Scopes           []string   `json:"scopes"`
	ImpersonatorID   string     `json:"impersonatorId,omitempty"`
	UserAgent        string     `json:"userAgent"`
	IPAddr           string     `json:"ipAddr"`
	ExpiresAt        time.Time  `json:"expiresAt"`
	RevokedAt        *time.Time `json:"revokedAt,omitempty"`
	CreatedAt        time.Time  `json:"createdAt"`
	LastSeenAt       time.Time  `json:"lastSeenAt"`
}

// PersonalAccessToken is a revocable scoped CLI/CI bearer token (`onto_pat_*`).
type PersonalAccessToken struct {
	ID         string     `json:"id"`
	UserID     string     `json:"userId"`
	Username   string     `json:"username,omitempty"`
	OrgID      string     `json:"orgId"`
	Name       string     `json:"name"`
	Prefix     string     `json:"prefix"`
	TokenHash  string     `json:"-"`
	Scopes     []string   `json:"scopes"`
	ExpiresAt  *time.Time `json:"expiresAt,omitempty"`
	LastUsedAt *time.Time `json:"lastUsedAt,omitempty"`
	RevokedAt  *time.Time `json:"revokedAt,omitempty"`
	CreatedAt  time.Time  `json:"createdAt"`
}

// RevokedToken marks a revoked JWT `jti` until its natural expiry.
type RevokedToken struct {
	JTI       string    `json:"jti"`
	UserID    string    `json:"userId"`
	Reason    string    `json:"reason"`
	ExpiresAt time.Time `json:"expiresAt"`
	RevokedAt time.Time `json:"revokedAt"`
}

// IdentityProvider configures an external OIDC, SAML 2.0, OAuth2, or LDAP identity federation source.
type IdentityProvider struct {
	ID                  string            `json:"id"`
	OrgID               string            `json:"orgId"`
	Name                string            `json:"name"`
	DisplayName         string            `json:"displayName"`
	ProviderType        string            `json:"providerType"`
	Enabled             bool              `json:"enabled"`
	Config              map[string]any    `json:"config"`
	SecretEnc           []byte            `json:"-"`
	HasSecret           bool              `json:"hasSecret"`
	ClaimMapping        map[string]string `json:"claimMapping"`
	AllowedEmailDomains []string          `json:"allowedEmailDomains,omitempty"`
	JITEnabled          bool              `json:"jitEnabled"`
	DefaultGroupID      string            `json:"defaultGroupId,omitempty"`
	CreatedAt           time.Time         `json:"createdAt"`
	UpdatedAt           time.Time         `json:"updatedAt"`
}

// UserIdentity links an external IdP subject to an IAM user.
type UserIdentity struct {
	ProviderID      string         `json:"providerId"`
	ExternalSubject string         `json:"externalSubject"`
	UserID          string         `json:"userId"`
	RawProfile      map[string]any `json:"rawProfile,omitempty"`
	LinkedAt        time.Time      `json:"linkedAt"`
}

// AuditLog records authentication, token, and IAM/OpenFGA administration events.
type AuditLog struct {
	ID         int64          `json:"id"`
	OrgID      string         `json:"orgId"`
	ActorID    string         `json:"actorId"`
	Action     string         `json:"action"`
	TargetType string         `json:"targetType"`
	TargetID   string         `json:"targetId"`
	Outcome    string         `json:"outcome"` // SUCCESS | DENIED | FAILED
	IPAddr     string         `json:"ipAddr"`
	UserAgent  string         `json:"userAgent"`
	Detail     map[string]any `json:"detail,omitempty"`
	PrevHash   string         `json:"prevHash,omitempty"`
	EntryHash  string         `json:"entryHash,omitempty"`
	HashAlg    string         `json:"hashAlg,omitempty"`
	CreatedAt  time.Time      `json:"createdAt"`
}

// PurposePolicyEntry captures one active PBAC compliance purpose for microservice RuntimePolicy.
type PurposePolicyEntry struct {
	OrgID             string   `json:"orgId"`
	Code              string   `json:"code"`
	Status            string   `json:"status"`
	AllowedOntologies []string `json:"allowedOntologies,omitempty"`
	AllowedMarkings   []string `json:"allowedMarkings,omitempty"`
}

// EmergencySessionRuntime captures an active Break-Glass emergency session synchronized to microservices.
type EmergencySessionRuntime struct {
	SessionID       string    `json:"sessionId"`
	OrgID           string    `json:"orgId"`
	Username        string    `json:"username"`
	GrantedMarkings []string  `json:"grantedMarkings,omitempty"`
	GrantedRoles    []string  `json:"grantedRoles,omitempty"`
	GrantedPurposes []string  `json:"grantedPurposes,omitempty"`
	ExpiresAt       time.Time `json:"expiresAt"`
}

// RuntimePolicy is consumed by platform services (`query-service`, `action-service`, etc.)
// on startup and whenever `NOTIFY iam_events` arrives, enabling zero-RTT dynamic clearances,
// PBAC purpose grants, active Break-Glass emergency sessions, and <1s revocation enforcement.
type RuntimePolicy struct {
	// Clearances and markings of groups are named "<organization>:<group>", as organizations may have equal group names.
	GroupClearances         map[string]string                  `json:"groupClearances"`
	UserClearances          map[string]string                  `json:"userClearances"`
	GroupMarkings           map[string][]string                `json:"groupMarkings"`
	UserMarkings            map[string][]string                `json:"userMarkings"`
	GroupDeclassifyMarkings map[string][]string                `json:"groupDeclassifyMarkings,omitempty"`
	UserDeclassifyMarkings  map[string][]string                `json:"userDeclassifyMarkings,omitempty"`
	RoleDeclassifyMarkings  map[string][]string                `json:"roleDeclassifyMarkings,omitempty"`
	PurposeCatalog          map[string]PurposePolicyEntry      `json:"purposeCatalog,omitempty"`
	GroupPurposes           map[string][]string                `json:"groupPurposes,omitempty"`
	UserPurposes            map[string][]string                `json:"userPurposes,omitempty"`
	EmergencySessions       map[string]EmergencySessionRuntime `json:"emergencySessions,omitempty"`
	DisabledUsers           []string                           `json:"disabledUsers"`
	RevokedJTIs             []string                           `json:"revokedJtis"`
	SuspendedOrgs           []string                           `json:"suspendedOrgs,omitempty"`
	OrgQuotas               map[string]OrganizationQuota       `json:"orgQuotas,omitempty"`
	GeneratedAt             time.Time                          `json:"generatedAt"`
}

// MyPermissions summarizes a user's evaluated platform permissions from OpenFGA.
type MyPermissions struct {
	UserID             string              `json:"userId"`
	Username           string              `json:"username"`
	DisplayName        string              `json:"displayName"`
	OrgID              string              `json:"orgId"`
	Groups             []string            `json:"groups"`
	Roles              []string            `json:"roles"`
	Clearance          string              `json:"clearance"`
	Markings           []string            `json:"markings"`
	DeclassifyMarkings []string            `json:"declassifyMarkings,omitempty"`
	Applications       []string            `json:"applications"`
	Ontologies         map[string][]string `json:"ontologies"`
	Resources          []string            `json:"resources"`
	IsOrgAdmin         bool                `json:"isOrgAdmin"`
}
