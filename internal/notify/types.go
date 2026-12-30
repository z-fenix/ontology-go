// Package notify implements the platform Notification Center: in-app inbox with PostgreSQL
// LISTEN/NOTIFY SSE updates, user subscription preferences, IAM group/user recipient resolution,
// and durable multi-channel delivery (Email SMTP, Feishu custom bot, DingTalk custom bot) with
// tenant egress allowlist checks, OMS Secrets resolution, exponential backoff, and dead-letter retry.
package notify

import (
	"context"
	"net"
	"net/http"
	"time"
)

// ChannelKind identifies one supported external notification delivery protocol.
const (
	ChannelEmailSMTP = "EMAIL_SMTP"
	ChannelFeishu    = "FEISHU"
	ChannelDingTalk  = "DINGTALK"
	ChannelWeCom     = "WECOM"
	ChannelWebhook   = "WEBHOOK"
)

// Category classifies platform notification events for filtering and user subscription preferences.
const (
	CategoryActionApproval     = "ACTION_APPROVAL"
	CategoryScenarioApproval   = "SCENARIO_APPROVAL"
	CategoryAgentApproval      = "AGENT_APPROVAL"
	CategoryProposalReview     = "PROPOSAL_REVIEW"
	CategoryActionNotify       = "ACTION_NOTIFY"
	CategoryCommentMention     = "COMMENT_MENTION"
	CategoryExtractionReview   = "EXTRACTION_REVIEW"
	CategoryReportSubscription = "REPORT_SUBSCRIPTION"
)

// AllCategories enumerates every valid notification category in stable display order.
var AllCategories = []string{
	CategoryActionApproval,
	CategoryScenarioApproval,
	CategoryAgentApproval,
	CategoryProposalReview,
	CategoryActionNotify,
	CategoryCommentMention,
	CategoryExtractionReview,
	CategoryReportSubscription,
}

// Severity classifies notification urgency.
const (
	SeverityInfo    = "INFO"
	SeverityWarning = "WARNING"
	SeverityUrgent  = "URGENT"
)

// DeliveryStatus tracks outbound channel delivery lifecycle.
const (
	DeliveryPending    = "PENDING"
	DeliverySending    = "SENDING"
	DeliverySent       = "SENT"
	DeliveryDeadLetter = "DEAD_LETTER"
)

// PGNotifyChannel is the PostgreSQL LISTEN/NOTIFY channel used to wake SSE inbox streams.
const PGNotifyChannel = "onto_notify_inbox"

// ValidChannelKind reports whether kind is a supported external channel kind.
func ValidChannelKind(kind string) bool {
	return kind == ChannelEmailSMTP || kind == ChannelFeishu || kind == ChannelDingTalk || kind == ChannelWeCom || kind == ChannelWebhook
}

// ValidCategory reports whether cat is a supported notification category.
func ValidCategory(cat string) bool {
	switch cat {
	case CategoryActionApproval, CategoryScenarioApproval, CategoryAgentApproval, CategoryProposalReview, CategoryActionNotify, CategoryCommentMention, CategoryExtractionReview, CategoryReportSubscription:
		return true
	default:
		return false
	}
}

// ValidSeverity reports whether sev is a supported notification severity.
func ValidSeverity(sev string) bool {
	return sev == SeverityInfo || sev == SeverityWarning || sev == SeverityUrgent
}

// Channel is a tenant-scoped outbound notification destination (Email SMTP, Feishu bot, or DingTalk bot).
// Sensitive credentials (SMTP password, Feishu/DingTalk signing secret) are never stored inline;
// they are referenced via SecretRef and resolved from OMS Secrets at send time.
type Channel struct {
	ID            string         `json:"channelId"`
	OrgID         string         `json:"orgId,omitempty"`
	Name          string         `json:"name"`
	Kind          string         `json:"kind"` // EMAIL_SMTP | FEISHU | DINGTALK
	Enabled       bool           `json:"enabled"`
	EventTypes    []string       `json:"eventTypes"`
	OntologyScope []string       `json:"ontologyScope"`
	Config        map[string]any `json:"config"`
	SecretRef     string         `json:"secretRef,omitempty"`
	CreatedBy     string         `json:"createdBy,omitempty"`
	UpdatedBy     string         `json:"updatedBy,omitempty"`
	CreatedAt     time.Time      `json:"createdAt"`
	UpdatedAt     time.Time      `json:"updatedAt"`
}

// ChannelInput creates or updates a Channel.
type ChannelInput struct {
	Name          string         `json:"name"`
	Kind          string         `json:"kind"`
	Enabled       *bool          `json:"enabled,omitempty"`
	EventTypes    []string       `json:"eventTypes,omitempty"`
	OntologyScope []string       `json:"ontologyScope,omitempty"`
	Config        map[string]any `json:"config"`
	SecretRef     string         `json:"secretRef,omitempty"`
}

// InboxItem is one persisted in-app notification addressed to one user inside one tenant.
type InboxItem struct {
	ID           string         `json:"id"`
	OrgID        string         `json:"orgId,omitempty"`
	RecipientID  string         `json:"recipientId"`
	Ontology     string         `json:"ontology,omitempty"`
	Category     string         `json:"category"`
	Severity     string         `json:"severity"`
	Title        string         `json:"title"`
	Body         string         `json:"body"`
	DeepLink     string         `json:"deepLink,omitempty"`
	ResourceKind string         `json:"resourceKind,omitempty"`
	ResourceID   string         `json:"resourceId,omitempty"`
	RequesterID  string         `json:"requesterId,omitempty"`
	Metadata     map[string]any `json:"metadata,omitempty"`
	DedupeKey    string         `json:"dedupeKey,omitempty"`
	ReadAt       *time.Time     `json:"readAt,omitempty"`
	CreatedAt    time.Time      `json:"createdAt"`
}

// InboxFilter constrains inbox queries for one user.
type InboxFilter struct {
	UnreadOnly bool
	Category   string
	Ontology   string
	Limit      int
}

// UserPreference stores per-user, per-category channel opt-in settings.
type UserPreference struct {
	OrgID           string    `json:"orgId,omitempty"`
	UserID          string    `json:"userId,omitempty"`
	Category        string    `json:"category"`
	InAppEnabled    bool      `json:"inAppEnabled"`
	EmailEnabled    bool      `json:"emailEnabled"`
	FeishuEnabled   bool      `json:"feishuEnabled"`
	DingTalkEnabled bool      `json:"dingtalkEnabled"`
	WeComEnabled    bool      `json:"wecomEnabled"`
	WebhookEnabled  bool      `json:"webhookEnabled"`
	UpdatedAt       time.Time `json:"updatedAt,omitempty"`
}

// Delivery is one durable outbound channel send job (supporting backoff retries and dead-letter recovery).
type Delivery struct {
	ID              string         `json:"deliveryId"`
	OrgID           string         `json:"orgId,omitempty"`
	InboxItemID     string         `json:"inboxItemId,omitempty"`
	ChannelID       string         `json:"channelId"`
	ChannelKind     string         `json:"channelKind"`
	RecipientID     string         `json:"recipientId,omitempty"`
	RecipientTarget string         `json:"recipientTarget,omitempty"`
	Subject         string         `json:"subject"`
	Payload         map[string]any `json:"payload"`
	Status          string         `json:"status"`
	Attempts        int            `json:"attempts"`
	MaxAttempts     int            `json:"maxAttempts"`
	NextAttemptAt   time.Time      `json:"nextAttemptAt"`
	LastError       string         `json:"lastError,omitempty"`
	DedupeKey       string         `json:"dedupeKey,omitempty"`
	SentAt          *time.Time     `json:"sentAt,omitempty"`
	CreatedAt       time.Time      `json:"createdAt"`
	UpdatedAt       time.Time      `json:"updatedAt"`
}

// DeliveryFilter constrains admin delivery log queries.
type DeliveryFilter struct {
	Status    string
	ChannelID string
	Limit     int
}

// Event is a structured domain notification emitted by approval workflows, proposals, agents, or actions.
// Outbound cards use ONLY the sanitized metadata fields (Title, Body, Ontology, Category, Severity,
// ResourceKind, ResourceID, RequesterID, DeepLink, SummaryFields) so CONFIDENTIAL/RESTRICTED object
// properties are never leaked into external chat groups or emails.
type Event struct {
	Ontology        string            `json:"ontology"`
	Category        string            `json:"category"`
	Severity        string            `json:"severity"`
	Title           string            `json:"title"`
	Body            string            `json:"body"`
	DeepLink        string            `json:"deepLink,omitempty"`
	ResourceKind    string            `json:"resourceKind,omitempty"`
	ResourceID      string            `json:"resourceId,omitempty"`
	RequesterID     string            `json:"requesterId,omitempty"`
	ExcludeActorID  string            `json:"excludeActorId,omitempty"` // For approvals: prevents notifying the requester
	RecipientUsers  []string          `json:"recipientUsers,omitempty"`
	RecipientGroups []string          `json:"recipientGroups,omitempty"`
	RecipientEmails []string          `json:"recipientEmails,omitempty"`
	PersonalOnly    bool              `json:"personalOnly,omitempty"`  // Inbox and personal email only, no group channels
	SummaryFields   map[string]string `json:"summaryFields,omitempty"` // Sanitized non-sensitive display metadata only
	DedupeKey       string            `json:"dedupeKey,omitempty"`
}

// EmitResult summarizes how many inbox items and outbound deliveries were created for an Event.
type EmitResult struct {
	InboxCreated      int `json:"inboxCreated"`
	DeliveriesQueued  int `json:"deliveriesQueued"`
	SkippedDuplicates int `json:"skippedDuplicates"`
}

// TestChannelResult reports the live outcome of testing a notification channel.
type TestChannelResult struct {
	ChannelID   string `json:"channelId"`
	ChannelKind string `json:"channelKind"`
	Success     bool   `json:"success"`
	Target      string `json:"target,omitempty"`
	Error       string `json:"error,omitempty"`
	ErrorCode   string `json:"errorCode,omitempty"`
	SecretRef   string `json:"secretRef,omitempty"`
	LatencyMs   int64  `json:"latencyMs"`
}

// ResolvedRecipient represents one concrete user or external email target after IAM expansion.
type ResolvedRecipient struct {
	UserID      string
	Email       string
	DisplayName string
}

// SecretProvider resolves secret references (vault:// or env://) without exposing plaintext in DB rows.
type SecretProvider interface {
	Secret(ctx context.Context, ref string) (string, error)
}

// OrganizationSecrets is optionally implemented by SecretProvider to isolate non-default tenant secrets.
type OrganizationSecrets interface {
	OrganizationSecret(ctx context.Context, ref string) (string, error)
}

// EgressPolicy enforces tenant outbound allowlists and SSRF/private-IP blocking on HTTP and TCP dials.
type EgressPolicy interface {
	AllowURL(ctx context.Context, rawURL string) error
	Client(timeout time.Duration) *http.Client
	DialContext(ctx context.Context, network, addr string) (net.Conn, error)
}

// StreamEvent is published over PG LISTEN/NOTIFY and forwarded to authenticated user SSE connections.
type StreamEvent struct {
	OrgID       string `json:"orgId"`
	RecipientID string `json:"recipientId"`
	ItemID      string `json:"itemId"`
	Category    string `json:"category"`
	Severity    string `json:"severity"`
	Title       string `json:"title"`
	Ontology    string `json:"ontology,omitempty"`
}
