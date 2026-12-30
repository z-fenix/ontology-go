package notify

import (
	"context"
	"crypto/rand"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"os"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/acme/ontology/internal/platform/apperr"
	"github.com/acme/ontology/internal/tenant"
)

// Service orchestrates in-app notifications, channel management, recipient expansion, and outbound dispatch.
type Service struct {
	Store          Store
	Recipients     RecipientResolver
	Secrets        SecretProvider
	Egress         EgressPolicy
	HTTPClient     *http.Client
	ConsoleBaseURL string
	Now            func() time.Time
}

// NewService constructs a notification Service with sensible defaults.
func NewService(store Store, recipients RecipientResolver, secrets SecretProvider, egress EgressPolicy) *Service {
	baseURL := strings.TrimRight(strings.TrimSpace(os.Getenv("ONTO_CONSOLE_URL")), "/")
	if baseURL == "" {
		baseURL = "http://127.0.0.1:5174"
	}
	return &Service{
		Store:          store,
		Recipients:     recipients,
		Secrets:        secrets,
		Egress:         egress,
		ConsoleBaseURL: baseURL,
		Now:            func() time.Time { return time.Now().UTC() },
	}
}

func (s *Service) now() time.Time {
	if s.Now != nil {
		return s.Now().UTC()
	}
	return time.Now().UTC()
}

func newID(prefix string) string {
	var b [12]byte
	_, _ = rand.Read(b[:])
	return prefix + "_" + hex.EncodeToString(b[:])
}

// Emit resolves recipients, writes in-app inbox entries (honoring dedupe & user preferences),
// and enqueues sanitized external deliveries for matching enabled channels.
func (s *Service) Emit(ctx context.Context, ev Event) (EmitResult, error) {
	var res EmitResult
	if s == nil || s.Store == nil {
		return res, nil
	}
	if !ValidCategory(ev.Category) {
		return res, apperr.BadRequest("INVALID_NOTIFICATION", "unsupported notification category %q", ev.Category)
	}
	if !ValidSeverity(ev.Severity) {
		ev.Severity = SeverityInfo
	}
	ev.Title = strings.TrimSpace(ev.Title)
	if ev.Title == "" {
		return res, apperr.BadRequest("INVALID_NOTIFICATION", "notification title is required")
	}
	ev.Body = strings.TrimSpace(ev.Body)

	// 1. Expand IAM groups/users/emails within the active tenant and exclude requester when requested.
	var recipients []ResolvedRecipient
	if s.Recipients != nil {
		var err error
		recipients, err = s.Recipients.Resolve(ctx, ev.RecipientUsers, ev.RecipientGroups, ev.RecipientEmails, ev.ExcludeActorID)
		if err != nil {
			return res, err
		}
	} else {
		for _, u := range ev.RecipientUsers {
			u = strings.TrimSpace(u)
			if u != "" && !strings.EqualFold(u, strings.TrimSpace(ev.ExcludeActorID)) {
				recipients = append(recipients, ResolvedRecipient{UserID: u})
			}
		}
		for _, e := range ev.RecipientEmails {
			if e = strings.TrimSpace(e); e != "" {
				recipients = append(recipients, ResolvedRecipient{Email: e})
			}
		}
	}

	// 2. Build strictly sanitized outbound summary payload (never leaks raw object secrets).
	sanitizedPayload := s.buildSanitizedPayload(ev)

	// 3. Load matching enabled external channels for this tenant/event/ontology.
	allChannels, err := s.Store.ListChannels(ctx)
	if err != nil {
		return res, err
	}
	var matchedChannels []Channel
	for _, ch := range allChannels {
		if !ch.Enabled {
			continue
		}
		if len(ch.EventTypes) > 0 && !slices.Contains(ch.EventTypes, ev.Category) {
			continue
		}
		if len(ch.OntologyScope) > 0 && ev.Ontology != "" && !slices.Contains(ch.OntologyScope, ev.Ontology) {
			continue
		}
		matchedChannels = append(matchedChannels, ch)
	}

	now := s.now()
	orgID := tenant.OrgFrom(ctx)
	anyFeishuEnabled := false
	anyDingTalkEnabled := false
	anyWeComEnabled := false
	anyWebhookEnabled := false
	hasUserRecipients := false

	// 4. Write in-app inbox items and enqueue per-user SMTP email deliveries.
	for _, rec := range recipients {
		pref := DefaultPreference(orgID, rec.UserID, ev.Category)
		if rec.UserID != "" {
			hasUserRecipients = true
			if prefs, err := s.Store.ListPreferences(ctx, rec.UserID); err == nil {
				for _, p := range prefs {
					if p.Category == ev.Category {
						pref = p
						break
					}
				}
			}
		}
		if pref.FeishuEnabled {
			anyFeishuEnabled = true
		}
		if pref.DingTalkEnabled {
			anyDingTalkEnabled = true
		}
		if pref.WeComEnabled {
			anyWeComEnabled = true
		}
		if pref.WebhookEnabled {
			anyWebhookEnabled = true
		}

		var inboxID string
		if rec.UserID != "" && pref.InAppEnabled {
			item := InboxItem{
				ID:           newID("ntf"),
				OrgID:        orgID,
				RecipientID:  rec.UserID,
				Ontology:     ev.Ontology,
				Category:     ev.Category,
				Severity:     ev.Severity,
				Title:        ev.Title,
				Body:         ev.Body,
				DeepLink:     ev.DeepLink,
				ResourceKind: ev.ResourceKind,
				ResourceID:   ev.ResourceID,
				RequesterID:  ev.RequesterID,
				Metadata:     sanitizedPayload,
				DedupeKey:    ev.DedupeKey,
				CreatedAt:    now,
			}
			created, ierr := s.Store.InsertInboxItem(ctx, item)
			if ierr != nil {
				return res, ierr
			}
			if created {
				inboxID = item.ID
				res.InboxCreated++
			} else {
				res.SkippedDuplicates++
			}
		}

		// Queue Email SMTP delivery when recipient has an email address and opted in.
		if rec.Email != "" && (rec.UserID == "" || pref.EmailEnabled) {
			for _, ch := range matchedChannels {
				if ch.Kind != ChannelEmailSMTP {
					continue
				}
				d := Delivery{
					ID:              newID("ndl"),
					OrgID:           orgID,
					InboxItemID:     inboxID,
					ChannelID:       ch.ID,
					ChannelKind:     ch.Kind,
					RecipientID:     rec.UserID,
					RecipientTarget: rec.Email,
					Subject:         ev.Title,
					Payload:         sanitizedPayload,
					Status:          DeliveryPending,
					MaxAttempts:     5,
					NextAttemptAt:   now,
					DedupeKey:       ev.DedupeKey,
					CreatedAt:       now,
					UpdatedAt:       now,
				}
				created, derr := s.Store.EnqueueDelivery(ctx, d)
				if derr != nil {
					return res, derr
				}
				if created {
					res.DeliveriesQueued++
				} else {
					res.SkippedDuplicates++
				}
			}
		}
	}

	if ev.PersonalOnly {
		return res, nil
	}

	// 5. Queue deduplicated group-bot & webhook deliveries (Feishu / DingTalk / WeCom / Webhook) once per channel per event.
	for _, ch := range matchedChannels {
		switch ch.Kind {
		case ChannelFeishu:
			if hasUserRecipients && !anyFeishuEnabled {
				continue
			}
		case ChannelDingTalk:
			if hasUserRecipients && !anyDingTalkEnabled {
				continue
			}
		case ChannelWeCom:
			if hasUserRecipients && !anyWeComEnabled {
				continue
			}
		case ChannelWebhook:
			if hasUserRecipients && !anyWebhookEnabled {
				continue
			}
		default:
			continue
		}
		d := Delivery{
			ID:              newID("ndl"),
			OrgID:           orgID,
			ChannelID:       ch.ID,
			ChannelKind:     ch.Kind,
			RecipientTarget: ch.Name,
			Subject:         ev.Title,
			Payload:         sanitizedPayload,
			Status:          DeliveryPending,
			MaxAttempts:     5,
			NextAttemptAt:   now,
			DedupeKey:       ev.DedupeKey,
			CreatedAt:       now,
			UpdatedAt:       now,
		}
		created, derr := s.Store.EnqueueDelivery(ctx, d)
		if derr != nil {
			return res, derr
		}
		if created {
			res.DeliveriesQueued++
		} else {
			res.SkippedDuplicates++
		}
	}

	return res, nil
}

// ReportSnapshotRecipientInput delivers one per-recipient security-trimmed report snapshot
// notification to a single user's in-app inbox and optional 1-to-1 personal SMTP email.
// Group webhook channels (Feishu / DingTalk) are NEVER dispatched from this method.
type ReportSnapshotRecipientInput struct {
	Ontology         string
	ReportID         string
	ReportTitle      string
	SubscriptionID   string // empty for a dossier, which has no schedule
	SubscriptionName string
	SnapshotID       string
	RecipientID      string
	RecipientEmail   string
	DeepLink         string
	ChannelIDs       []string
	AttachPDF        bool
	PDFFilename      string
	PDFBytes         []byte
	GeneratedAt      time.Time
	DedupeKey        string
}

// ReportSubscriptionGroupInput sends a strictly redacted summary notification (title + timestamp +
// authenticated Console link only — zero KPI numbers, zero rows, zero attachments) to Feishu / DingTalk
// group bot webhooks.
type ReportSubscriptionGroupInput struct {
	Ontology         string
	ReportID         string
	ReportTitle      string
	SubscriptionID   string
	SubscriptionName string
	DeepLink         string
	ChannelIDs       []string
	GeneratedAt      time.Time
	DedupeKey        string
}

// EmitReportSnapshotRecipient creates an in-app inbox item and 1-to-1 personal SMTP email delivery
// for a single recipient's security-trimmed watermarked snapshot.
func (s *Service) EmitReportSnapshotRecipient(ctx context.Context, in ReportSnapshotRecipientInput) (EmitResult, error) {
	var res EmitResult
	if s == nil || s.Store == nil || strings.TrimSpace(in.RecipientID) == "" {
		return res, nil
	}
	now := s.now()
	if !in.GeneratedAt.IsZero() {
		now = in.GeneratedAt.UTC()
	}
	orgID := tenant.OrgFrom(ctx)
	title := strings.TrimSpace(in.ReportTitle)
	if title == "" {
		title = in.ReportID
	}
	subject := fmt.Sprintf("[Scheduled Report] %s", title)
	body := fmt.Sprintf("Your personalized watermarked snapshot for %q (%s) is ready. Open the authenticated link to download.", title, in.SubscriptionName)
	summary := map[string]string{
		"Report":      title,
		"GeneratedAt": now.Format(time.RFC3339),
		"Snapshot":    in.SnapshotID,
	}
	if in.SubscriptionID == "" {
		subject = fmt.Sprintf("[Dossier] %s", title)
		body = fmt.Sprintf("Your dossier %q is ready. Open the authenticated link to download it.", title)
	} else {
		summary["Schedule"] = in.SubscriptionName
	}
	ev := Event{
		Ontology:      in.Ontology,
		Category:      CategoryReportSubscription,
		Severity:      SeverityInfo,
		Title:         subject,
		Body:          body,
		DeepLink:      in.DeepLink,
		ResourceKind:  "LIVE_REPORT_SNAPSHOT",
		ResourceID:    in.SnapshotID,
		SummaryFields: summary,
		DedupeKey:     in.DedupeKey,
	}
	basePayload := s.buildSanitizedPayload(ev)

	pref := DefaultPreference(orgID, in.RecipientID, CategoryReportSubscription)
	if prefs, err := s.Store.ListPreferences(ctx, in.RecipientID); err == nil {
		for _, p := range prefs {
			if p.Category == CategoryReportSubscription {
				pref = p
				break
			}
		}
	}

	var inboxID string
	if pref.InAppEnabled {
		item := InboxItem{
			ID:           newID("ntf"),
			OrgID:        orgID,
			RecipientID:  in.RecipientID,
			Ontology:     in.Ontology,
			Category:     CategoryReportSubscription,
			Severity:     SeverityInfo,
			Title:        subject,
			Body:         body,
			DeepLink:     in.DeepLink,
			ResourceKind: "LIVE_REPORT_SNAPSHOT",
			ResourceID:   in.SnapshotID,
			Metadata:     basePayload,
			DedupeKey:    in.DedupeKey,
			CreatedAt:    now,
		}
		created, err := s.Store.InsertInboxItem(ctx, item)
		if err != nil {
			return res, err
		}
		if created {
			inboxID = item.ID
			res.InboxCreated++
		} else {
			res.SkippedDuplicates++
		}
	}

	email := strings.TrimSpace(in.RecipientEmail)
	if email == "" || !pref.EmailEnabled {
		return res, nil
	}
	channels, err := s.Store.ListChannels(ctx)
	if err != nil {
		return res, err
	}
	for _, ch := range channels {
		if !ch.Enabled || ch.Kind != ChannelEmailSMTP {
			continue
		}
		if len(in.ChannelIDs) > 0 && !slices.Contains(in.ChannelIDs, ch.ID) {
			continue
		}
		if len(ch.EventTypes) > 0 && !slices.Contains(ch.EventTypes, CategoryReportSubscription) {
			continue
		}
		if len(ch.OntologyScope) > 0 && in.Ontology != "" && !slices.Contains(ch.OntologyScope, in.Ontology) {
			continue
		}
		smtpPayload := make(map[string]any, len(basePayload)+2)
		for k, v := range basePayload {
			smtpPayload[k] = v
		}
		// Attach personal watermarked PDF ONLY on 1-to-1 personal SMTP email when explicitly enabled.
		if in.AttachPDF && len(in.PDFBytes) > 0 {
			smtpPayload["pdfAttachmentBase64"] = base64.StdEncoding.EncodeToString(in.PDFBytes)
			smtpPayload["pdfAttachmentFilename"] = in.PDFFilename
		}
		d := Delivery{
			ID:              newID("ndl"),
			OrgID:           orgID,
			InboxItemID:     inboxID,
			ChannelID:       ch.ID,
			ChannelKind:     ch.Kind,
			RecipientID:     in.RecipientID,
			RecipientTarget: email,
			Subject:         subject,
			Payload:         smtpPayload,
			Status:          DeliveryPending,
			MaxAttempts:     5,
			NextAttemptAt:   now,
			DedupeKey:       in.DedupeKey,
			CreatedAt:       now,
			UpdatedAt:       now,
		}
		created, derr := s.Store.EnqueueDelivery(ctx, d)
		if derr != nil {
			return res, derr
		}
		if created {
			res.DeliveriesQueued++
		} else {
			res.SkippedDuplicates++
		}
	}
	return res, nil
}

// EmitReportSubscriptionGroupNotice enqueues a strictly redacted summary card (report title,
// generation timestamp, and authenticated Console URL only) to Feishu and DingTalk group webhooks.
// Everybody in the group reads the title, so it must not hold data of the report.
func (s *Service) EmitReportSubscriptionGroupNotice(ctx context.Context, in ReportSubscriptionGroupInput) (EmitResult, error) {
	var res EmitResult
	if s == nil || s.Store == nil {
		return res, nil
	}
	now := s.now()
	if !in.GeneratedAt.IsZero() {
		now = in.GeneratedAt.UTC()
	}
	orgID := tenant.OrgFrom(ctx)
	title := strings.TrimSpace(in.ReportTitle)
	if title == "" {
		title = in.ReportID
	}
	subject := fmt.Sprintf("[Scheduled Report] %s", title)
	body := "A scheduled Live Report update has been generated. Sign in to the Ontology Console to open your permission-trimmed copy."
	ev := Event{
		Ontology:     in.Ontology,
		Category:     CategoryReportSubscription,
		Severity:     SeverityInfo,
		Title:        subject,
		Body:         body,
		DeepLink:     in.DeepLink,
		ResourceKind: "LIVE_REPORT",
		ResourceID:   in.ReportID,
		SummaryFields: map[string]string{
			"Report":      title,
			"Schedule":    in.SubscriptionName,
			"GeneratedAt": now.Format(time.RFC3339),
		},
		DedupeKey: in.DedupeKey,
	}
	// Strictly redacted payload — zero KPI numbers, zero rows, zero binary attachments.
	redactedPayload := s.buildSanitizedPayload(ev)

	channels, err := s.Store.ListChannels(ctx)
	if err != nil {
		return res, err
	}
	for _, ch := range channels {
		if !ch.Enabled || (ch.Kind != ChannelFeishu && ch.Kind != ChannelDingTalk && ch.Kind != ChannelWeCom && ch.Kind != ChannelWebhook) {
			continue
		}
		if len(in.ChannelIDs) > 0 && !slices.Contains(in.ChannelIDs, ch.ID) {
			continue
		}
		if len(ch.EventTypes) > 0 && !slices.Contains(ch.EventTypes, CategoryReportSubscription) {
			continue
		}
		if len(ch.OntologyScope) > 0 && in.Ontology != "" && !slices.Contains(ch.OntologyScope, in.Ontology) {
			continue
		}
		d := Delivery{
			ID:              newID("ndl"),
			OrgID:           orgID,
			ChannelID:       ch.ID,
			ChannelKind:     ch.Kind,
			RecipientTarget: ch.Name,
			Subject:         subject,
			Payload:         redactedPayload,
			Status:          DeliveryPending,
			MaxAttempts:     5,
			NextAttemptAt:   now,
			DedupeKey:       in.DedupeKey,
			CreatedAt:       now,
			UpdatedAt:       now,
		}
		created, derr := s.Store.EnqueueDelivery(ctx, d)
		if derr != nil {
			return res, derr
		}
		if created {
			res.DeliveriesQueued++
		} else {
			res.SkippedDuplicates++
		}
	}
	return res, nil
}

// buildSanitizedPayload guarantees outbound cards contain only safe operational metadata
// and a deep-link back to the OIDC/OpenFGA-protected console — never raw sensitive properties.
func (s *Service) buildSanitizedPayload(ev Event) map[string]any {
	fullLink := s.resolveConsoleURL(ev.DeepLink)
	safeFields := map[string]string{}
	for k, v := range ev.SummaryFields {
		lk := strings.ToLower(strings.TrimSpace(k))
		if lk == "" || isSensitiveKey(lk) {
			continue
		}
		if len(v) > 200 {
			v = v[:200] + "..."
		}
		safeFields[k] = v
	}
	return map[string]any{
		"title":         ev.Title,
		"body":          ev.Body,
		"ontology":      ev.Ontology,
		"category":      ev.Category,
		"severity":      ev.Severity,
		"resourceKind":  ev.ResourceKind,
		"resourceId":    ev.ResourceID,
		"requesterId":   ev.RequesterID,
		"deepLink":      ev.DeepLink,
		"consoleUrl":    fullLink,
		"summaryFields": safeFields,
		"sanitized":     true,
	}
}

func isSensitiveKey(lowerKey string) bool {
	for _, tok := range []string{"password", "secret", "token", "ssn", "salary", "creditcard", "privatekey", "confidential", "restricted"} {
		if strings.Contains(lowerKey, tok) {
			return true
		}
	}
	return false
}

func (s *Service) resolveConsoleURL(deepLink string) string {
	link := strings.TrimSpace(deepLink)
	base := strings.TrimRight(s.ConsoleBaseURL, "/")
	if base == "" {
		base = "http://127.0.0.1:5174"
	}
	if link == "" {
		return base
	}
	if strings.HasPrefix(link, "/") || strings.HasPrefix(link, "?") {
		return base + "/" + strings.TrimLeft(link, "/")
	}
	return base + "/" + link
}

// ---------- Channel CRUD & Validation ----------

func validateChannelInput(in *ChannelInput) error {
	in.Name = strings.TrimSpace(in.Name)
	if in.Name == "" {
		return apperr.BadRequest("INVALID_CHANNEL", "channel name is required")
	}
	in.Kind = strings.ToUpper(strings.TrimSpace(in.Kind))
	if !ValidChannelKind(in.Kind) {
		return apperr.BadRequest("INVALID_CHANNEL", "channel kind must be EMAIL_SMTP, FEISHU, DINGTALK, WECOM, or WEBHOOK")
	}
	for _, et := range in.EventTypes {
		if !ValidCategory(et) {
			return apperr.BadRequest("INVALID_CHANNEL", "unsupported eventType %q", et)
		}
	}
	if in.Config == nil {
		in.Config = map[string]any{}
	}
	switch in.Kind {
	case ChannelEmailSMTP:
		host := strings.TrimSpace(cfgString(in.Config, "host"))
		port := cfgInt(in.Config, "port", 0)
		fromAddr := strings.TrimSpace(cfgString(in.Config, "fromAddress"))
		if host == "" {
			return apperr.BadRequest("INVALID_CHANNEL", "EMAIL_SMTP requires config.host")
		}
		if port <= 0 || port > 65535 {
			return apperr.BadRequest("INVALID_CHANNEL", "EMAIL_SMTP requires valid config.port (1-65535)")
		}
		if fromAddr == "" || !strings.Contains(fromAddr, "@") {
			return apperr.BadRequest("INVALID_CHANNEL", "EMAIL_SMTP requires valid config.fromAddress")
		}
		tlsMode := strings.ToLower(strings.TrimSpace(cfgString(in.Config, "tlsMode")))
		if tlsMode == "" {
			tlsMode = "starttls"
			in.Config["tlsMode"] = tlsMode
		}
		if tlsMode != "starttls" && tlsMode != "tls" && tlsMode != "none" {
			return apperr.BadRequest("INVALID_CHANNEL", "EMAIL_SMTP config.tlsMode must be starttls, tls, or none")
		}
	case ChannelFeishu, ChannelDingTalk, ChannelWeCom, ChannelWebhook:
		rawURL := strings.TrimSpace(cfgString(in.Config, "webhookUrl"))
		u, err := url.Parse(rawURL)
		if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Hostname() == "" {
			return apperr.BadRequest("INVALID_CHANNEL", "%s requires a valid http(s) config.webhookUrl", in.Kind)
		}
		if in.Kind == ChannelWebhook {
			if alg := strings.ToUpper(strings.TrimSpace(cfgString(in.Config, "signAlgorithm"))); alg != "" && alg != "HMAC-SHA256" && alg != "HMAC-SM3" {
				return apperr.BadRequest("INVALID_CHANNEL", "WEBHOOK config.signAlgorithm must be HMAC-SHA256 or HMAC-SM3")
			}
		}
	}
	return nil
}

func (s *Service) CreateChannel(ctx context.Context, actor string, in ChannelInput) (*Channel, error) {
	if err := validateChannelInput(&in); err != nil {
		return nil, err
	}
	enabled := true
	if in.Enabled != nil {
		enabled = *in.Enabled
	}
	now := s.now()
	ch := Channel{
		ID:            newID("nch"),
		OrgID:         tenant.OrgFrom(ctx),
		Name:          in.Name,
		Kind:          in.Kind,
		Enabled:       enabled,
		EventTypes:    cleanStrings(in.EventTypes),
		OntologyScope: cleanStrings(in.OntologyScope),
		Config:        in.Config,
		SecretRef:     strings.TrimSpace(in.SecretRef),
		CreatedBy:     actor,
		UpdatedBy:     actor,
		CreatedAt:     now,
		UpdatedAt:     now,
	}
	if err := s.Store.CreateChannel(ctx, ch); err != nil {
		return nil, err
	}
	return &ch, nil
}

func (s *Service) UpdateChannel(ctx context.Context, actor, id string, in ChannelInput) (*Channel, error) {
	existing, err := s.Store.GetChannel(ctx, id)
	if err != nil {
		return nil, err
	}
	if strings.TrimSpace(in.Kind) == "" {
		in.Kind = existing.Kind
	}
	if err := validateChannelInput(&in); err != nil {
		return nil, err
	}
	existing.Name = in.Name
	existing.Kind = in.Kind
	if in.Enabled != nil {
		existing.Enabled = *in.Enabled
	}
	if in.EventTypes != nil {
		existing.EventTypes = cleanStrings(in.EventTypes)
	}
	if in.OntologyScope != nil {
		existing.OntologyScope = cleanStrings(in.OntologyScope)
	}
	existing.Config = in.Config
	existing.SecretRef = strings.TrimSpace(in.SecretRef)
	existing.UpdatedBy = actor
	existing.UpdatedAt = s.now()
	if err := s.Store.UpdateChannel(ctx, *existing); err != nil {
		return nil, err
	}
	return existing, nil
}

func (s *Service) DeleteChannel(ctx context.Context, id string) error {
	return s.Store.DeleteChannel(ctx, id)
}

func (s *Service) ListChannels(ctx context.Context) ([]Channel, error) {
	return s.Store.ListChannels(ctx)
}

func (s *Service) GetChannel(ctx context.Context, id string) (*Channel, error) {
	return s.Store.GetChannel(ctx, id)
}

// TestChannel synchronously dispatches a live verification message through the channel
// (enforcing egress policy and OMS Secrets resolution) and reports success or failure.
func (s *Service) TestChannel(ctx context.Context, channelID, actor, targetEmail string) (*TestChannelResult, error) {
	ch, err := s.Store.GetChannel(ctx, channelID)
	if err != nil {
		return nil, err
	}
	start := time.Now()
	target := strings.TrimSpace(targetEmail)
	if ch.Kind == ChannelEmailSMTP {
		if target == "" {
			target = strings.TrimSpace(cfgString(ch.Config, "defaultTo"))
		}
		if target == "" {
			target = strings.TrimSpace(cfgString(ch.Config, "fromAddress"))
		}
	} else {
		target = ch.Name
	}

	ev := Event{
		Ontology:     "platform",
		Category:     CategoryActionApproval,
		Severity:     SeverityInfo,
		Title:        fmt.Sprintf("[Test] Ontology Notification Channel: %s", ch.Name),
		Body:         fmt.Sprintf("Connectivity test triggered by %s via %s.", actor, ch.Kind),
		DeepLink:     "?page=notifications",
		ResourceKind: "NotificationChannel",
		ResourceID:   ch.ID,
		RequesterID:  actor,
		SummaryFields: map[string]string{
			"channel": ch.Name,
			"kind":    ch.Kind,
		},
	}
	d := Delivery{
		ID:              newID("ntest"),
		OrgID:           tenant.OrgFrom(ctx),
		ChannelID:       ch.ID,
		ChannelKind:     ch.Kind,
		RecipientID:     actor,
		RecipientTarget: target,
		Subject:         ev.Title,
		Payload:         s.buildSanitizedPayload(ev),
	}
	sendErr := s.DispatchDelivery(ctx, ch, d)
	res := &TestChannelResult{
		ChannelID:   ch.ID,
		ChannelKind: ch.Kind,
		Target:      target,
		Success:     sendErr == nil,
		LatencyMs:   time.Since(start).Milliseconds(),
	}
	if sendErr != nil {
		res.Error = sendErr.Error()
		var de *DeliveryError
		if errors.As(sendErr, &de) {
			res.ErrorCode = de.Code
			res.SecretRef = de.SecretRef
		}
	}
	return res, nil
}

// DispatchDelivery routes a delivery to the configured channel protocol implementation.
func (s *Service) DispatchDelivery(ctx context.Context, ch *Channel, d Delivery) error {
	if ch == nil {
		return permanentErr("channel not found")
	}
	switch ch.Kind {
	case ChannelEmailSMTP:
		return s.sendSMTP(ctx, ch, d)
	case ChannelFeishu:
		return s.sendFeishu(ctx, ch, d)
	case ChannelDingTalk:
		return s.sendDingTalk(ctx, ch, d)
	case ChannelWeCom:
		return s.sendWeCom(ctx, ch, d)
	case ChannelWebhook:
		return s.sendWebhook(ctx, ch, d)
	default:
		return permanentErr("unsupported channel kind %q", ch.Kind)
	}
}

// ---------- Secret & HTTP Helpers ----------

// resolveSecret returns "" only for a channel without a secretRef: one whose secret is empty must not send unsigned or
// without logging in.
func (s *Service) resolveSecret(ctx context.Context, ref string) (string, error) {
	ref = strings.TrimSpace(ref)
	if ref == "" {
		return "", nil
	}
	if !strings.HasPrefix(ref, "vault://") && !strings.HasPrefix(ref, "env://") {
		return "", permanentSecretErr("SECRET_INVALID_FORMAT", ref, "secretRef %q has invalid format (expected vault://...)", ref)
	}
	if s.Secrets == nil {
		return "", permanentSecretErr("SECRET_NOT_FOUND", ref, "secretRef %q configured but secret provider is unavailable", ref)
	}
	if tenant.OrgFrom(ctx) != tenant.DefaultOrgID {
		own, ok := s.Secrets.(OrganizationSecrets)
		if !ok {
			return "", permanentSecretErr("SECRET_NOT_FOUND", ref, "organization secret isolation provider is unavailable")
		}
		val, err := own.OrganizationSecret(ctx, ref)
		if err != nil {
			return "", permanentSecretErr("SECRET_NOT_FOUND", ref, "resolve organization secret %q: %v", ref, err)
		}
		if strings.TrimSpace(val) == "" {
			return "", permanentSecretErr("SECRET_EMPTY", ref, "organization secret %q is empty", ref)
		}
		return val, nil
	}
	val, err := s.Secrets.Secret(ctx, ref)
	if err != nil {
		return "", permanentSecretErr("SECRET_NOT_FOUND", ref, "resolve secret %q: %v", ref, err)
	}
	if strings.TrimSpace(val) == "" {
		return "", permanentSecretErr("SECRET_EMPTY", ref, "secret %q is empty", ref)
	}
	return val, nil
}

func (s *Service) httpClient(timeout time.Duration) *http.Client {
	if s.Egress != nil {
		c := s.Egress.Client(timeout)
		c.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
		return c
	}
	if s.HTTPClient != nil {
		return s.HTTPClient
	}
	return &http.Client{
		Timeout:       timeout,
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	}
}

// DeliveryError classifies outbound delivery failures into retryable vs permanent.
type DeliveryError struct {
	Retryable bool
	Code      string
	SecretRef string
	Msg       string
}

func (e *DeliveryError) Error() string { return e.Msg }

func (e *DeliveryError) Permanent() bool { return !e.Retryable }

func permanentErr(format string, args ...any) error {
	return &DeliveryError{Retryable: false, Msg: fmt.Sprintf(format, args...)}
}

func permanentSecretErr(code, ref, format string, args ...any) error {
	return &DeliveryError{Retryable: false, Code: code, SecretRef: ref, Msg: fmt.Sprintf(format, args...)}
}

func retryableErr(format string, args ...any) error {
	return &DeliveryError{Retryable: true, Msg: fmt.Sprintf(format, args...)}
}

// IsPermanent reports whether err should move straight to DEAD_LETTER without retrying.
func IsPermanent(err error) bool {
	if err == nil {
		return false
	}
	var perm interface{ Permanent() bool }
	if errors.As(err, &perm) {
		return perm.Permanent()
	}
	return false
}

func cfgString(cfg map[string]any, key string) string {
	if cfg == nil {
		return ""
	}
	v, ok := cfg[key]
	if !ok || v == nil {
		return ""
	}
	switch x := v.(type) {
	case string:
		return x
	case float64:
		return strconv.FormatInt(int64(x), 10)
	default:
		return fmt.Sprint(x)
	}
}

func cfgInt(cfg map[string]any, key string, def int) int {
	if cfg == nil {
		return def
	}
	v, ok := cfg[key]
	if !ok || v == nil {
		return def
	}
	switch x := v.(type) {
	case int:
		return x
	case int64:
		return int(x)
	case float64:
		return int(x)
	case string:
		if n, err := strconv.Atoi(strings.TrimSpace(x)); err == nil {
			return n
		}
	}
	return def
}

func cfgBool(cfg map[string]any, key string) bool {
	if cfg == nil {
		return false
	}
	v, ok := cfg[key]
	if !ok || v == nil {
		return false
	}
	b, ok := v.(bool)
	return ok && b
}
