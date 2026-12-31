package query

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"net/url"
	"slices"
	"sort"
	"strings"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/robfig/cron"

	"github.com/acme/ontology/internal/attachment"
	"github.com/acme/ontology/internal/audit"
	"github.com/acme/ontology/internal/compassguard"
	"github.com/acme/ontology/internal/notify"
	"github.com/acme/ontology/internal/objstore"
	"github.com/acme/ontology/internal/omsclient"
	"github.com/acme/ontology/internal/platform/apperr"
	"github.com/acme/ontology/internal/platform/httpx"
	"github.com/acme/ontology/internal/tenant"
)

const (
	ReportSubscriptionAuditChannel = "report_subscription"
	HeaderReportSHA256             = "X-Report-SHA256"
	HeaderIAMServiceToken          = "X-IAM-Service-Token"
	DefaultReportSnapshotTTLHours  = 168
	MaxReportSnapshotTTLHours      = 8760
)

// LiveReportSubscription declares a recurring Cron schedule that renders a LiveReport
// independently under each active recipient's real-time IAM / OpenFGA / Restricted View / CBAC
// permissions, stores recipient-bound watermarked PDF snapshots in S3, and delivers zero-leak notifications.
type LiveReportSubscription struct {
	ID                     string         `json:"subscriptionId"`
	OrgID                  string         `json:"orgId,omitempty"`
	ReportID               string         `json:"reportId"`
	Ontology               string         `json:"ontology"`
	Name                   string         `json:"name"`
	CronExpr               string         `json:"cronExpr"`
	Timezone               string         `json:"timezone"`
	RecipientUsers         []string       `json:"recipientUsers"`
	RecipientGroups        []string       `json:"recipientGroups"`
	ChannelIDs             []string       `json:"channelIds"`
	AttachPDFOnDirectEmail bool           `json:"attachPdfOnDirectEmail"`
	SnapshotTTLHours       int            `json:"snapshotTtlHours"`
	Parameters             map[string]any `json:"parameters,omitempty"`
	Enabled                bool           `json:"enabled"`
	LastRunAt              *time.Time     `json:"lastRunAt,omitempty"`
	NextRunAt              *time.Time     `json:"nextRunAt,omitempty"`
	CreatedBy              string         `json:"createdBy"`
	CreatedAt              time.Time      `json:"createdAt"`
	UpdatedAt              time.Time      `json:"updatedAt"`
}

// CreateLiveReportSubscriptionRequest creates a scheduled Live Report subscription.
type CreateLiveReportSubscriptionRequest struct {
	Name                   string         `json:"name"`
	CronExpr               string         `json:"cronExpr"`
	Timezone               string         `json:"timezone,omitempty"`
	RecipientUsers         []string       `json:"recipientUsers,omitempty"`
	RecipientGroups        []string       `json:"recipientGroups,omitempty"`
	ChannelIDs             []string       `json:"channelIds,omitempty"`
	AttachPDFOnDirectEmail bool           `json:"attachPdfOnDirectEmail,omitempty"`
	SnapshotTTLHours       int            `json:"snapshotTtlHours,omitempty"`
	Parameters             map[string]any `json:"parameters,omitempty"`
	Enabled                *bool          `json:"enabled,omitempty"`
}

// UpdateLiveReportSubscriptionRequest updates an existing Live Report subscription.
type UpdateLiveReportSubscriptionRequest struct {
	Name                   *string         `json:"name,omitempty"`
	CronExpr               *string         `json:"cronExpr,omitempty"`
	Timezone               *string         `json:"timezone,omitempty"`
	RecipientUsers         *[]string       `json:"recipientUsers,omitempty"`
	RecipientGroups        *[]string       `json:"recipientGroups,omitempty"`
	ChannelIDs             *[]string       `json:"channelIds,omitempty"`
	AttachPDFOnDirectEmail *bool           `json:"attachPdfOnDirectEmail,omitempty"`
	SnapshotTTLHours       *int            `json:"snapshotTtlHours,omitempty"`
	Parameters             *map[string]any `json:"parameters,omitempty"`
	Enabled                *bool           `json:"enabled,omitempty"`
}

// LiveReportSnapshot is one recipient-bound watermarked PDF snapshot stored in S3.
type LiveReportSnapshot struct {
	ID             string    `json:"snapshotId"`
	OrgID          string    `json:"orgId,omitempty"`
	SubscriptionID string    `json:"subscriptionId,omitempty"` // of the subscription that made it, or
	DossierJobID   string    `json:"dossierJobId,omitempty"`   // of the dossier job
	ReportID       string    `json:"reportId"`
	Ontology       string    `json:"ontology"`
	RecipientID    string    `json:"recipientId"`
	Filename       string    `json:"filename"`
	S3Key          string    `json:"s3Key,omitempty"`
	WatermarkText  string    `json:"watermarkText"`
	SHA256         string    `json:"sha256"`
	SizeBytes      int64     `json:"sizeBytes"`
	RenderedAt     time.Time `json:"renderedAt"`
	ExpiresAt      time.Time `json:"expiresAt"`
}

// ReportSubscriptionRunResult summarizes one subscription dispatch execution.
type ReportSubscriptionRunResult struct {
	SubscriptionID      string               `json:"subscriptionId"`
	ReportID            string               `json:"reportId"`
	Ontology            string               `json:"ontology"`
	TickMinute          time.Time            `json:"tickMinute"`
	SkippedDuplicate    bool                 `json:"skippedDuplicate,omitempty"`
	RecipientsResolved  int                  `json:"recipientsResolved"`
	SnapshotsCreated    int                  `json:"snapshotsCreated"`
	SkippedUnauthorized int                  `json:"skippedUnauthorized,omitempty"`
	GroupNoticesQueued  int                  `json:"groupNoticesQueued"`
	Snapshots           []LiveReportSnapshot `json:"snapshots,omitempty"`
}

// RecipientAuthProfile carries one active IAM recipient's real-time security context for per-recipient rendering.
type RecipientAuthProfile struct {
	UserID             string
	Email              string
	DisplayName        string
	Department         string
	Groups             []string
	Roles              []string
	Clearance          string
	Markings           []string
	DeclassifyMarkings []string
	Purposes           []string
	Attributes         map[string]any
}

// RecipientAuthResolver expands active IAM users and groups into per-recipient real-time security contexts.
type RecipientAuthResolver interface {
	ResolveActiveRecipients(ctx context.Context, users, groups []string) ([]RecipientAuthProfile, error)
}

// StaticRecipientAuthResolver is an in-memory RecipientAuthResolver for unit and integration tests.
type StaticRecipientAuthResolver struct {
	UsersByID    map[string]RecipientAuthProfile
	UsersByGroup map[string][]RecipientAuthProfile
}

func (s *StaticRecipientAuthResolver) ResolveActiveRecipients(_ context.Context, users, groups []string) ([]RecipientAuthProfile, error) {
	seen := map[string]bool{}
	var out []RecipientAuthProfile
	add := func(p RecipientAuthProfile) {
		uid := strings.TrimSpace(p.UserID)
		if uid == "" || seen[uid] {
			return
		}
		seen[uid] = true
		out = append(out, p)
	}
	for _, g := range groups {
		for _, p := range s.UsersByGroup[strings.TrimSpace(g)] {
			add(p)
		}
	}
	for _, u := range users {
		if p, ok := s.UsersByID[strings.TrimSpace(u)]; ok {
			add(p)
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].UserID < out[j].UserID })
	return out, nil
}

// PGIAMRecipientAuthResolver queries live IAM PostgreSQL tables (excluding DISABLED / LOCKED / ERASED users)
// to resolve each recipient's current groups, roles, sensitivity clearance, and CBAC markings.
type PGIAMRecipientAuthResolver struct {
	Pool *pgxpool.Pool
}

func NewPGIAMRecipientAuthResolver(pool *pgxpool.Pool) *PGIAMRecipientAuthResolver {
	return &PGIAMRecipientAuthResolver{Pool: pool}
}

func (r *PGIAMRecipientAuthResolver) ResolveActiveRecipients(ctx context.Context, users, groups []string) ([]RecipientAuthProfile, error) {
	if r == nil || r.Pool == nil {
		return nil, nil
	}
	orgID := tenant.OrgFrom(ctx)
	cleanUsers := cleanStringSlice(users)
	cleanGroups := cleanStringSlice(groups)
	if len(cleanUsers) == 0 && len(cleanGroups) == 0 {
		return nil, nil
	}

	type userRec struct {
		id             string
		username       string
		email          string
		displayName    string
		clearance      string
		primaryGroupID string
		attrsRaw       []byte
	}
	byID := map[string]userRec{}

	err := tenant.WithReadTx(ctx, r.Pool, func(tx pgx.Tx) error {
		if len(cleanUsers) > 0 {
			rows, err := tx.Query(ctx, `
SELECT id, username, email, display_name, clearance, COALESCE(primary_group_id, ''), attributes
FROM iam.user
WHERE org_id = $1 AND status = 'ACTIVE' AND (username = ANY($2) OR id = ANY($2))`, orgID, cleanUsers)
			if err != nil {
				return err
			}
			for rows.Next() {
				var u userRec
				if err := rows.Scan(&u.id, &u.username, &u.email, &u.displayName, &u.clearance, &u.primaryGroupID, &u.attrsRaw); err != nil {
					rows.Close()
					return err
				}
				byID[u.id] = u
			}
			rows.Close()
			if err := rows.Err(); err != nil {
				return err
			}
		}

		if len(cleanGroups) > 0 {
			rows, err := tx.Query(ctx, `
SELECT DISTINCT u.id, u.username, u.email, u.display_name, u.clearance, COALESCE(u.primary_group_id, ''), u.attributes
FROM iam.user u
JOIN iam.group g ON g.org_id = u.org_id
LEFT JOIN iam.user_group ug ON ug.user_id = u.id AND ug.group_id = g.id
WHERE u.org_id = $1
  AND u.status = 'ACTIVE'
  AND g.name = ANY($2)
  AND (ug.user_id IS NOT NULL OR u.primary_group_id = g.id)`, orgID, cleanGroups)
			if err != nil {
				return err
			}
			for rows.Next() {
				var u userRec
				if err := rows.Scan(&u.id, &u.username, &u.email, &u.displayName, &u.clearance, &u.primaryGroupID, &u.attrsRaw); err != nil {
					rows.Close()
					return err
				}
				byID[u.id] = u
			}
			rows.Close()
			if err := rows.Err(); err != nil {
				return err
			}
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	if len(byID) == 0 {
		return nil, nil
	}

	out := make([]RecipientAuthProfile, 0, len(byID))
	err = tenant.WithReadTx(ctx, r.Pool, func(tx pgx.Tx) error {
		for _, u := range byID {
			groupIDs := map[string]bool{}
			groupNames := map[string]bool{}
			effClearance := strings.ToUpper(strings.TrimSpace(u.clearance))

			grows, err := tx.Query(ctx, `
SELECT g.id, g.name, g.clearance
FROM iam.group g
LEFT JOIN iam.user_group ug ON ug.group_id = g.id AND ug.user_id = $2
WHERE g.org_id = $1 AND (ug.user_id IS NOT NULL OR g.id = $3)`, orgID, u.id, u.primaryGroupID)
			if err != nil {
				return err
			}
			for grows.Next() {
				var gid, gname, gcl string
				if err := grows.Scan(&gid, &gname, &gcl); err != nil {
					grows.Close()
					return err
				}
				groupIDs[gid] = true
				groupNames[gname] = true
				if sensitivityRank(gcl) > sensitivityRank(effClearance) {
					effClearance = strings.ToUpper(strings.TrimSpace(gcl))
				}
			}
			grows.Close()
			if err := grows.Err(); err != nil {
				return err
			}
			if effClearance == "" {
				effClearance = "INTERNAL"
			}

			gIDList := make([]string, 0, len(groupIDs))
			for gid := range groupIDs {
				gIDList = append(gIDList, gid)
			}

			roleSet := map[string]bool{}
			rrows, err := tx.Query(ctx, `
SELECT DISTINCT r.name
FROM iam.role r
JOIN iam.role_assignment ra ON ra.role_id = r.id
WHERE r.org_id = $1
  AND ((ra.subject_type = 'user' AND ra.subject_id = $2)
    OR (ra.subject_type = 'group' AND ra.subject_id = ANY($3)))`, orgID, u.id, gIDList)
			if err != nil {
				return err
			}
			for rrows.Next() {
				var rname string
				if err := rrows.Scan(&rname); err != nil {
					rrows.Close()
					return err
				}
				roleSet[rname] = true
			}
			rrows.Close()
			if err := rrows.Err(); err != nil {
				return err
			}

			markingSet := map[string]bool{}
			mrows, err := tx.Query(ctx, `
SELECT DISTINCT m.category || ':' || m.name
FROM iam.marking m
JOIN iam.principal_marking pm ON pm.marking_id = m.id AND pm.org_id = m.org_id
WHERE m.org_id = $1
  AND ((pm.subject_type = 'user' AND pm.subject_id = $2)
    OR (pm.subject_type = 'group' AND pm.subject_id = ANY($3)))`, orgID, u.id, gIDList)
			if err != nil {
				return err
			}
			for mrows.Next() {
				var mk string
				if err := mrows.Scan(&mk); err != nil {
					mrows.Close()
					return err
				}
				markingSet[mk] = true
			}
			mrows.Close()
			if err := mrows.Err(); err != nil {
				return err
			}

			declassifySet := map[string]bool{}
			roleNameList := mapKeysSorted(roleSet)
			if drows, derr := tx.Query(ctx, `
SELECT DISTINCT dg.marking_id
FROM iam.marking_declassify_grant dg
WHERE dg.org_id = $1
  AND (dg.expires_at IS NULL OR dg.expires_at > now())
  AND (
    (dg.subject_type = 'user' AND (dg.subject_id = $2 OR dg.subject_id = $3))
    OR (dg.subject_type = 'group' AND (dg.subject_id = ANY($4) OR dg.subject_id = ANY($5)))
    OR (dg.subject_type = 'role' AND (dg.subject_id = ANY($6) OR EXISTS (
      SELECT 1 FROM iam.role r WHERE r.org_id = dg.org_id AND r.id = dg.subject_id AND r.name = ANY($6)
    )))
  )`, orgID, u.id, u.username, gIDList, mapKeysSorted(groupNames), roleNameList); derr == nil {
				for drows.Next() {
					var mk string
					if drows.Scan(&mk) == nil && strings.TrimSpace(mk) != "" {
						declassifySet[strings.TrimSpace(mk)] = true
					}
				}
				drows.Close()
			}

			purposeSet := map[string]bool{}
			if prows, perr := tx.Query(ctx, `
SELECT DISTINCT pg.purpose_code
FROM iam.purpose_grant pg
JOIN iam.access_purpose ap ON ap.org_id = pg.org_id AND ap.code = pg.purpose_code
WHERE pg.org_id = $1
  AND ap.status = 'ACTIVE'
  AND (pg.expires_at IS NULL OR pg.expires_at > now())
  AND ((pg.subject_type = 'user' AND (pg.subject_id = $2 OR pg.subject_id = $3))
    OR (pg.subject_type = 'group' AND pg.subject_id = ANY($4)))`, orgID, u.id, u.username, gIDList); perr == nil {
				for prows.Next() {
					var pc string
					if prows.Scan(&pc) == nil && strings.TrimSpace(pc) != "" {
						purposeSet[strings.TrimSpace(pc)] = true
					}
				}
				prows.Close()
			}
			if erows, eerr := tx.Query(ctx, `
SELECT granted_roles, granted_markings, granted_purposes
FROM iam.emergency_access_session
WHERE org_id = $1 AND status = 'ACTIVE' AND expires_at > now()
  AND (responder_id = $2 OR responder_username = $3)`, orgID, u.id, u.username); eerr == nil {
				for erows.Next() {
					var eroles, emarks, epurposes []string
					if erows.Scan(&eroles, &emarks, &epurposes) == nil {
						for _, rn := range eroles {
							if strings.TrimSpace(rn) != "" {
								roleSet[strings.TrimSpace(rn)] = true
							}
						}
						for _, mk := range emarks {
							if strings.TrimSpace(mk) != "" {
								markingSet[strings.TrimSpace(mk)] = true
							}
						}
						for _, pc := range epurposes {
							if strings.TrimSpace(pc) != "" {
								purposeSet[strings.TrimSpace(pc)] = true
							}
						}
					}
				}
				erows.Close()
			}

			attrs := map[string]any{}
			if len(u.attrsRaw) > 0 {
				_ = json.Unmarshal(u.attrsRaw, &attrs)
			}
			dept, _ := attrs["department"].(string)

			out = append(out, RecipientAuthProfile{
				UserID:             u.username,
				Email:              u.email,
				DisplayName:        u.displayName,
				Department:         dept,
				Groups:             mapKeysSorted(groupNames),
				Roles:              mapKeysSorted(roleSet),
				Clearance:          effClearance,
				Markings:           mapKeysSorted(markingSet),
				DeclassifyMarkings: mapKeysSorted(declassifySet),
				Purposes:           mapKeysSorted(purposeSet),
				Attributes:         attrs,
			})
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	sort.Slice(out, func(i, j int) bool { return out[i].UserID < out[j].UserID })
	return out, nil
}

// LiveReportSubscriptionStore persists scheduled subscriptions, multi-replica tick claims, and snapshots.
type LiveReportSubscriptionStore interface {
	CreateReportSubscription(ctx context.Context, sub LiveReportSubscription) error
	GetReportSubscription(ctx context.Context, ontology, id string) (*LiveReportSubscription, error)
	ListReportSubscriptions(ctx context.Context, ontology, reportID string) ([]LiveReportSubscription, error)
	ListDueReportSubscriptions(ctx context.Context, now time.Time) ([]LiveReportSubscription, error)
	UpdateReportSubscription(ctx context.Context, sub LiveReportSubscription) error
	// DeleteReportSubscription returns the object storage keys of the snapshots that were deleted with the subscription.
	DeleteReportSubscription(ctx context.Context, ontology, reportID, id string) ([]string, error)
	// ReportSnapshotKeys returns the object storage keys of all snapshots of a report, or of one of its subscriptions.
	ReportSnapshotKeys(ctx context.Context, ontology, reportID, subscriptionID string) ([]string, error)
	ClaimReportSubscriptionTick(ctx context.Context, subID string, tickMinute time.Time) (bool, error)
	CreateReportSnapshot(ctx context.Context, snap LiveReportSnapshot) error
	ListReportSnapshots(ctx context.Context, ontology, reportID, recipientID string) ([]LiveReportSnapshot, error)
	GetReportSnapshot(ctx context.Context, ontology, snapshotID string) (*LiveReportSnapshot, error)
	DeleteReportSnapshot(ctx context.Context, ontology, snapshotID string) error
	DeleteExpiredReportSnapshots(ctx context.Context, now time.Time, limit int) ([]LiveReportSnapshot, error)
}

func newReportSubID() string {
	var b [10]byte
	_, _ = rand.Read(b[:])
	return "rsub_" + hex.EncodeToString(b[:])
}

func newReportSnapID() string {
	var b [10]byte
	_, _ = rand.Read(b[:])
	return "rsnp_" + hex.EncodeToString(b[:])
}

func (s *Service) reportSubStore() LiveReportSubscriptionStore {
	if st, ok := s.objectSetStore().(LiveReportSubscriptionStore); ok {
		return st
	}
	s.memSetsMu.Lock()
	defer s.memSetsMu.Unlock()
	if s.memSets == nil {
		s.memSets = NewMemObjectSetStore()
	}
	return s.memSets
}

func (s *Service) reportBlobs() attachment.BlobStorage {
	if s.ReportBlobs != nil {
		return s.ReportBlobs
	}
	if s.Attachments != nil && s.Attachments.Blobs != nil {
		return s.Attachments.Blobs
	}
	return nil
}

func validateCronAndTimezone(cronExpr, tz string) (cron.Schedule, *time.Location, string, error) {
	expr := strings.TrimSpace(cronExpr)
	if expr == "" {
		return nil, nil, "", apperr.BadRequest("INVALID_SUBSCRIPTION_SCHEDULE", "cronExpr is required (5-field standard cron)")
	}
	sched, err := cron.ParseStandard(expr)
	if err != nil {
		return nil, nil, "", apperr.BadRequest("INVALID_SUBSCRIPTION_SCHEDULE", "invalid cronExpr %q: %v", expr, err)
	}
	tz = strings.TrimSpace(tz)
	if tz == "" {
		tz = "UTC"
	}
	loc, err := time.LoadLocation(tz)
	if err != nil {
		return nil, nil, "", apperr.BadRequest("INVALID_SUBSCRIPTION_SCHEDULE", "invalid timezone %q: %v", tz, err)
	}
	return sched, loc, tz, nil
}

func cleanStringSlice(in []string) []string {
	seen := map[string]bool{}
	out := make([]string, 0, len(in))
	for _, s := range in {
		v := strings.TrimSpace(s)
		if v == "" || seen[v] {
			continue
		}
		seen[v] = true
		out = append(out, v)
	}
	return out
}

func mapKeysSorted(m map[string]bool) []string {
	out := make([]string, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	sort.Strings(out)
	return out
}

// ---------- In-memory LiveReportSubscriptionStore on MemObjectSetStore ----------

func (m *MemObjectSetStore) ensureReportSubMaps() {
	if m.reportSubs == nil {
		m.reportSubs = map[string]LiveReportSubscription{}
	}
	if m.reportSubTicks == nil {
		m.reportSubTicks = map[string]time.Time{}
	}
	if m.reportSnapshots == nil {
		m.reportSnapshots = map[string]LiveReportSnapshot{}
	}
}

func (m *MemObjectSetStore) CreateReportSubscription(ctx context.Context, sub LiveReportSubscription) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.ensureReportSubMaps()
	k := tenant.OrgFrom(ctx) + "\x00" + sub.Ontology + "\x00" + sub.ID
	m.reportSubs[k] = sub
	return nil
}

func (m *MemObjectSetStore) GetReportSubscription(ctx context.Context, ontology, id string) (*LiveReportSubscription, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.ensureReportSubMaps()
	k := tenant.OrgFrom(ctx) + "\x00" + ontology + "\x00" + id
	sub, ok := m.reportSubs[k]
	if !ok {
		return nil, apperr.New(http.StatusNotFound, "SUBSCRIPTION_NOT_FOUND", "report subscription %q not found", id)
	}
	cp := sub
	return &cp, nil
}

func (m *MemObjectSetStore) ListReportSubscriptions(ctx context.Context, ontology, reportID string) ([]LiveReportSubscription, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.ensureReportSubMaps()
	prefix := tenant.OrgFrom(ctx) + "\x00" + ontology + "\x00"
	var out []LiveReportSubscription
	for k, sub := range m.reportSubs {
		if !strings.HasPrefix(k, prefix) {
			continue
		}
		if reportID != "" && sub.ReportID != reportID {
			continue
		}
		out = append(out, sub)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].CreatedAt.After(out[j].CreatedAt) })
	return out, nil
}

func (m *MemObjectSetStore) ListDueReportSubscriptions(ctx context.Context, now time.Time) ([]LiveReportSubscription, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.ensureReportSubMaps()
	prefix := tenant.OrgFrom(ctx) + "\x00"
	var out []LiveReportSubscription
	for k, sub := range m.reportSubs {
		if !strings.HasPrefix(k, prefix) || !sub.Enabled {
			continue
		}
		if sub.NextRunAt != nil && !sub.NextRunAt.After(now) {
			out = append(out, sub)
		}
	}
	return out, nil
}

func (m *MemObjectSetStore) UpdateReportSubscription(ctx context.Context, sub LiveReportSubscription) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.ensureReportSubMaps()
	k := tenant.OrgFrom(ctx) + "\x00" + sub.Ontology + "\x00" + sub.ID
	if _, ok := m.reportSubs[k]; !ok {
		return apperr.New(http.StatusNotFound, "SUBSCRIPTION_NOT_FOUND", "report subscription %q not found", sub.ID)
	}
	m.reportSubs[k] = sub
	return nil
}

func (m *MemObjectSetStore) DeleteReportSubscription(ctx context.Context, ontology, reportID, id string) ([]string, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.ensureReportSubMaps()
	k := tenant.OrgFrom(ctx) + "\x00" + ontology + "\x00" + id
	sub, ok := m.reportSubs[k]
	if !ok || (reportID != "" && sub.ReportID != reportID) {
		return nil, apperr.New(http.StatusNotFound, "SUBSCRIPTION_NOT_FOUND", "report subscription %q not found", id)
	}
	delete(m.reportSubs, k)
	return m.snapshotKeys(ctx, ontology, reportID, id, true), nil
}

func (m *MemObjectSetStore) ReportSnapshotKeys(ctx context.Context, ontology, reportID, subscriptionID string) ([]string, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.snapshotKeys(ctx, ontology, reportID, subscriptionID, false), nil
}

// snapshotKeys returns the keys of the snapshots of a report, or of one of its subscriptions, and forgets the snapshots
// if remove is set. The caller holds the lock.
func (m *MemObjectSetStore) snapshotKeys(ctx context.Context, ontology, reportID, subscriptionID string, remove bool) []string {
	prefix := tenant.OrgFrom(ctx) + "\x00" + ontology + "\x00"
	var keys []string
	for k, sn := range m.reportSnapshots {
		if !strings.HasPrefix(k, prefix) || sn.ReportID != reportID || (subscriptionID != "" && sn.SubscriptionID != subscriptionID) {
			continue
		}
		keys = append(keys, sn.S3Key)
		if remove {
			delete(m.reportSnapshots, k)
		}
	}
	return keys
}

func (m *MemObjectSetStore) ClaimReportSubscriptionTick(ctx context.Context, subID string, tickMinute time.Time) (bool, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.ensureReportSubMaps()
	k := tenant.OrgFrom(ctx) + "\x00" + subID + "\x00" + tickMinute.UTC().Truncate(time.Minute).Format(time.RFC3339)
	if _, exists := m.reportSubTicks[k]; exists {
		return false, nil
	}
	m.reportSubTicks[k] = time.Now().UTC()
	return true, nil
}

func (m *MemObjectSetStore) CreateReportSnapshot(ctx context.Context, snap LiveReportSnapshot) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.ensureReportSubMaps()
	k := tenant.OrgFrom(ctx) + "\x00" + snap.Ontology + "\x00" + snap.ID
	m.reportSnapshots[k] = snap
	return nil
}

func (m *MemObjectSetStore) ListReportSnapshots(ctx context.Context, ontology, reportID, recipientID string) ([]LiveReportSnapshot, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.ensureReportSubMaps()
	prefix := tenant.OrgFrom(ctx) + "\x00" + ontology + "\x00"
	now := time.Now().UTC()
	var out []LiveReportSnapshot
	for k, sn := range m.reportSnapshots {
		if !strings.HasPrefix(k, prefix) || sn.ReportID != reportID || sn.RecipientID != recipientID {
			continue
		}
		if !sn.ExpiresAt.After(now) {
			continue
		}
		out = append(out, sn)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].RenderedAt.After(out[j].RenderedAt) })
	return out, nil
}

func (m *MemObjectSetStore) GetReportSnapshot(ctx context.Context, ontology, snapshotID string) (*LiveReportSnapshot, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.ensureReportSubMaps()
	k := tenant.OrgFrom(ctx) + "\x00" + ontology + "\x00" + snapshotID
	sn, ok := m.reportSnapshots[k]
	if !ok {
		return nil, apperr.New(http.StatusNotFound, "SNAPSHOT_NOT_FOUND", "report snapshot %q not found", snapshotID)
	}
	cp := sn
	return &cp, nil
}

func (m *MemObjectSetStore) DeleteReportSnapshot(ctx context.Context, ontology, snapshotID string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.ensureReportSubMaps()
	k := tenant.OrgFrom(ctx) + "\x00" + ontology + "\x00" + snapshotID
	delete(m.reportSnapshots, k)
	return nil
}

func (m *MemObjectSetStore) DeleteExpiredReportSnapshots(ctx context.Context, now time.Time, limit int) ([]LiveReportSnapshot, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.ensureReportSubMaps()
	prefix := tenant.OrgFrom(ctx) + "\x00"
	var expired []LiveReportSnapshot
	for k, sn := range m.reportSnapshots {
		if !strings.HasPrefix(k, prefix) || sn.ExpiresAt.After(now) {
			continue
		}
		expired = append(expired, sn)
		delete(m.reportSnapshots, k)
		if limit > 0 && len(expired) >= limit {
			break
		}
	}
	return expired, nil
}

// ---------- PostgreSQL 19 strict-RLS LiveReportSubscriptionStore on PGObjectSetStore ----------

func (p *PGObjectSetStore) CreateReportSubscription(ctx context.Context, sub LiveReportSubscription) error {
	orgID := tenant.OrgFrom(ctx)
	paramRaw, _ := json.Marshal(sub.Parameters)
	if len(paramRaw) == 0 || string(paramRaw) == "null" {
		paramRaw = []byte("{}")
	}
	return p.withTx(ctx, false, func(db objstore.DB) error {
		_, err := db.Exec(ctx, `
INSERT INTO query.live_report_subscription
  (id, org_id, report_id, ontology, name, cron_expr, timezone,
   recipient_users, recipient_groups, channel_ids, attach_pdf_on_direct_email,
   snapshot_ttl_hours, parameters_json, enabled, last_run_at, next_run_at, created_by, created_at, updated_at)
VALUES ($1,$2,$3,$4,$5,$6,$7,$8,$9,$10,$11,$12,$13::jsonb,$14,$15,$16,$17,$18,$19)`,
			sub.ID, orgID, sub.ReportID, sub.Ontology, sub.Name, sub.CronExpr, sub.Timezone,
			nonNilStrings(sub.RecipientUsers), nonNilStrings(sub.RecipientGroups), nonNilStrings(sub.ChannelIDs),
			sub.AttachPDFOnDirectEmail, sub.SnapshotTTLHours, string(paramRaw), sub.Enabled, sub.LastRunAt, sub.NextRunAt,
			sub.CreatedBy, sub.CreatedAt, sub.UpdatedAt)
		return err
	})
}

func nonNilStrings(in []string) []string {
	if in == nil {
		return []string{}
	}
	return in
}

func scanReportSub(row pgx.Row) (LiveReportSubscription, error) {
	var sub LiveReportSubscription
	var paramRaw []byte
	err := row.Scan(
		&sub.ID, &sub.OrgID, &sub.ReportID, &sub.Ontology, &sub.Name, &sub.CronExpr, &sub.Timezone,
		&sub.RecipientUsers, &sub.RecipientGroups, &sub.ChannelIDs, &sub.AttachPDFOnDirectEmail,
		&sub.SnapshotTTLHours, &paramRaw, &sub.Enabled, &sub.LastRunAt, &sub.NextRunAt,
		&sub.CreatedBy, &sub.CreatedAt, &sub.UpdatedAt,
	)
	if len(paramRaw) > 0 {
		var pm map[string]any
		if json.Unmarshal(paramRaw, &pm) == nil && len(pm) > 0 {
			sub.Parameters = pm
		}
	}
	if sub.RecipientUsers == nil {
		sub.RecipientUsers = []string{}
	}
	if sub.RecipientGroups == nil {
		sub.RecipientGroups = []string{}
	}
	if sub.ChannelIDs == nil {
		sub.ChannelIDs = []string{}
	}
	return sub, err
}

func (p *PGObjectSetStore) GetReportSubscription(ctx context.Context, ontology, id string) (*LiveReportSubscription, error) {
	var sub LiveReportSubscription
	orgID := tenant.OrgFrom(ctx)
	err := p.withTx(ctx, true, func(db objstore.DB) error {
		var err error
		sub, err = scanReportSub(db.QueryRow(ctx, `
SELECT id, org_id, report_id, ontology, name, cron_expr, timezone,
       recipient_users, recipient_groups, channel_ids, attach_pdf_on_direct_email,
       snapshot_ttl_hours, parameters_json, enabled, last_run_at, next_run_at, created_by, created_at, updated_at
FROM query.live_report_subscription
WHERE org_id = $1 AND ontology = $2 AND id = $3`, orgID, ontology, id))
		if errors.Is(err, pgx.ErrNoRows) {
			return apperr.New(http.StatusNotFound, "SUBSCRIPTION_NOT_FOUND", "report subscription %q not found", id)
		}
		return err
	})
	if err != nil {
		return nil, err
	}
	return &sub, nil
}

func (p *PGObjectSetStore) ListReportSubscriptions(ctx context.Context, ontology, reportID string) ([]LiveReportSubscription, error) {
	var out []LiveReportSubscription
	orgID := tenant.OrgFrom(ctx)
	err := p.withTx(ctx, true, func(db objstore.DB) error {
		rows, err := db.Query(ctx, `
SELECT id, org_id, report_id, ontology, name, cron_expr, timezone,
       recipient_users, recipient_groups, channel_ids, attach_pdf_on_direct_email,
       snapshot_ttl_hours, parameters_json, enabled, last_run_at, next_run_at, created_by, created_at, updated_at
FROM query.live_report_subscription
WHERE org_id = $1 AND ontology = $2 AND ($3 = '' OR report_id = $3)
ORDER BY created_at DESC`, orgID, ontology, reportID)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			sub, err := scanReportSub(rows)
			if err != nil {
				return err
			}
			out = append(out, sub)
		}
		return rows.Err()
	})
	if out == nil {
		out = []LiveReportSubscription{}
	}
	return out, err
}

func (p *PGObjectSetStore) ListDueReportSubscriptions(ctx context.Context, now time.Time) ([]LiveReportSubscription, error) {
	var out []LiveReportSubscription
	orgID := tenant.OrgFrom(ctx)
	err := p.withTx(ctx, true, func(db objstore.DB) error {
		rows, err := db.Query(ctx, `
SELECT id, org_id, report_id, ontology, name, cron_expr, timezone,
       recipient_users, recipient_groups, channel_ids, attach_pdf_on_direct_email,
       snapshot_ttl_hours, parameters_json, enabled, last_run_at, next_run_at, created_by, created_at, updated_at
FROM query.live_report_subscription
WHERE org_id = $1 AND enabled = true AND next_run_at IS NOT NULL AND next_run_at <= $2
ORDER BY next_run_at ASC
LIMIT 100`, orgID, now)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			sub, err := scanReportSub(rows)
			if err != nil {
				return err
			}
			out = append(out, sub)
		}
		return rows.Err()
	})
	return out, err
}

func (p *PGObjectSetStore) UpdateReportSubscription(ctx context.Context, sub LiveReportSubscription) error {
	orgID := tenant.OrgFrom(ctx)
	paramRaw, _ := json.Marshal(sub.Parameters)
	if len(paramRaw) == 0 || string(paramRaw) == "null" {
		paramRaw = []byte("{}")
	}
	return p.withTx(ctx, false, func(db objstore.DB) error {
		tag, err := db.Exec(ctx, `
UPDATE query.live_report_subscription
SET name = $4, cron_expr = $5, timezone = $6,
    recipient_users = $7, recipient_groups = $8, channel_ids = $9,
    attach_pdf_on_direct_email = $10, snapshot_ttl_hours = $11, parameters_json = $12::jsonb, enabled = $13,
    last_run_at = $14, next_run_at = $15, updated_at = $16
WHERE org_id = $1 AND ontology = $2 AND id = $3`,
			orgID, sub.Ontology, sub.ID, sub.Name, sub.CronExpr, sub.Timezone,
			nonNilStrings(sub.RecipientUsers), nonNilStrings(sub.RecipientGroups), nonNilStrings(sub.ChannelIDs),
			sub.AttachPDFOnDirectEmail, sub.SnapshotTTLHours, string(paramRaw), sub.Enabled, sub.LastRunAt, sub.NextRunAt, sub.UpdatedAt)
		if err != nil {
			return err
		}
		if tag.RowsAffected() == 0 {
			return apperr.New(http.StatusNotFound, "SUBSCRIPTION_NOT_FOUND", "report subscription %q not found", sub.ID)
		}
		return nil
	})
}

func (p *PGObjectSetStore) DeleteReportSubscription(ctx context.Context, ontology, reportID, id string) ([]string, error) {
	orgID := tenant.OrgFrom(ctx)
	var keys []string
	err := p.withTx(ctx, false, func(db objstore.DB) error {
		// The lock keeps a run from adding a snapshot between the two deletions.
		tag, err := db.Exec(ctx, `
SELECT 1 FROM query.live_report_subscription
WHERE org_id = $1 AND ontology = $2 AND report_id = $3 AND id = $4 FOR UPDATE`, orgID, ontology, reportID, id)
		if err != nil {
			return err
		}
		if tag.RowsAffected() == 0 {
			return apperr.New(http.StatusNotFound, "SUBSCRIPTION_NOT_FOUND", "report subscription %q not found", id)
		}
		if keys, err = snapshotKeys(ctx, db, `
DELETE FROM query.live_report_snapshot
WHERE org_id = $1 AND ontology = $2 AND subscription_id = $3
RETURNING s3_key`, orgID, ontology, id); err != nil {
			return err
		}
		_, err = db.Exec(ctx, `
DELETE FROM query.live_report_subscription
WHERE org_id = $1 AND ontology = $2 AND report_id = $3 AND id = $4`, orgID, ontology, reportID, id)
		return err
	})
	return keys, err
}

func (p *PGObjectSetStore) ReportSnapshotKeys(ctx context.Context, ontology, reportID, subscriptionID string) ([]string, error) {
	var keys []string
	err := p.withTx(ctx, true, func(db objstore.DB) error {
		var err error
		keys, err = snapshotKeys(ctx, db, `
SELECT s3_key FROM query.live_report_snapshot
WHERE org_id = $1 AND ontology = $2 AND report_id = $3 AND ($4 = '' OR subscription_id = $4)`,
			tenant.OrgFrom(ctx), ontology, reportID, subscriptionID)
		return err
	})
	return keys, err
}

// snapshotKeys runs a statement that returns object storage keys.
func snapshotKeys(ctx context.Context, db objstore.DB, sql string, args ...any) ([]string, error) {
	rows, err := db.Query(ctx, sql, args...)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, pgx.RowTo[string])
}

func (p *PGObjectSetStore) ClaimReportSubscriptionTick(ctx context.Context, subID string, tickMinute time.Time) (bool, error) {
	orgID := tenant.OrgFrom(ctx)
	var claimed bool
	err := p.withTx(ctx, false, func(db objstore.DB) error {
		tag, err := db.Exec(ctx, `
INSERT INTO query.live_report_subscription_tick (org_id, subscription_id, tick_minute)
VALUES ($1, $2, $3)
ON CONFLICT (org_id, subscription_id, tick_minute) DO NOTHING`,
			orgID, subID, tickMinute.UTC().Truncate(time.Minute))
		if err != nil {
			return err
		}
		claimed = tag.RowsAffected() == 1
		return nil
	})
	return claimed, err
}

func (p *PGObjectSetStore) CreateReportSnapshot(ctx context.Context, snap LiveReportSnapshot) error {
	return p.withTx(ctx, false, func(db objstore.DB) error {
		return insertReportSnapshot(ctx, db, snap)
	})
}

func insertReportSnapshot(ctx context.Context, db objstore.DB, snap LiveReportSnapshot) error {
	_, err := db.Exec(ctx, `
INSERT INTO query.live_report_snapshot
  (id, org_id, subscription_id, dossier_job_id, report_id, ontology, recipient_id, filename,
   s3_key, watermark_text, sha256, size_bytes, rendered_at, expires_at)
VALUES ($1,$2,NULLIF($3,''),NULLIF($4,''),$5,$6,$7,$8,$9,$10,$11,$12,$13,$14)`,
		snap.ID, tenant.OrgFrom(ctx), snap.SubscriptionID, snap.DossierJobID, snap.ReportID, snap.Ontology, snap.RecipientID,
		snap.Filename, snap.S3Key, snap.WatermarkText, snap.SHA256, snap.SizeBytes, snap.RenderedAt, snap.ExpiresAt)
	return err
}

const reportSnapshotColumns = `id, org_id, COALESCE(subscription_id, ''), COALESCE(dossier_job_id, ''), report_id, ontology, recipient_id,
       filename, s3_key, watermark_text, sha256, size_bytes, rendered_at, expires_at`

func scanReportSnapshot(row pgx.Row) (LiveReportSnapshot, error) {
	var sn LiveReportSnapshot
	err := row.Scan(&sn.ID, &sn.OrgID, &sn.SubscriptionID, &sn.DossierJobID, &sn.ReportID, &sn.Ontology, &sn.RecipientID,
		&sn.Filename, &sn.S3Key, &sn.WatermarkText, &sn.SHA256, &sn.SizeBytes, &sn.RenderedAt, &sn.ExpiresAt)
	return sn, err
}

func (p *PGObjectSetStore) ListReportSnapshots(ctx context.Context, ontology, reportID, recipientID string) ([]LiveReportSnapshot, error) {
	var out []LiveReportSnapshot
	orgID := tenant.OrgFrom(ctx)
	err := p.withTx(ctx, true, func(db objstore.DB) error {
		rows, err := db.Query(ctx, `
SELECT `+reportSnapshotColumns+`
FROM query.live_report_snapshot
WHERE org_id = $1 AND ontology = $2 AND report_id = $3 AND recipient_id = $4 AND expires_at > now()
ORDER BY rendered_at DESC
LIMIT 50`, orgID, ontology, reportID, recipientID)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			sn, err := scanReportSnapshot(rows)
			if err != nil {
				return err
			}
			out = append(out, sn)
		}
		return rows.Err()
	})
	if out == nil {
		out = []LiveReportSnapshot{}
	}
	return out, err
}

func (p *PGObjectSetStore) GetReportSnapshot(ctx context.Context, ontology, snapshotID string) (*LiveReportSnapshot, error) {
	var sn LiveReportSnapshot
	orgID := tenant.OrgFrom(ctx)
	err := p.withTx(ctx, true, func(db objstore.DB) error {
		var err error
		sn, err = scanReportSnapshot(db.QueryRow(ctx, `
SELECT `+reportSnapshotColumns+`
FROM query.live_report_snapshot
WHERE org_id = $1 AND ontology = $2 AND id = $3`, orgID, ontology, snapshotID))
		if errors.Is(err, pgx.ErrNoRows) {
			return apperr.New(http.StatusNotFound, "SNAPSHOT_NOT_FOUND", "report snapshot %q not found", snapshotID)
		}
		return err
	})
	if err != nil {
		return nil, err
	}
	return &sn, nil
}

func (p *PGObjectSetStore) DeleteReportSnapshot(ctx context.Context, ontology, snapshotID string) error {
	orgID := tenant.OrgFrom(ctx)
	return p.withTx(ctx, false, func(db objstore.DB) error {
		_, err := db.Exec(ctx, `DELETE FROM query.live_report_snapshot WHERE org_id = $1 AND ontology = $2 AND id = $3`,
			orgID, ontology, snapshotID)
		return err
	})
}

func (p *PGObjectSetStore) DeleteExpiredReportSnapshots(ctx context.Context, now time.Time, limit int) ([]LiveReportSnapshot, error) {
	if limit <= 0 {
		limit = 200
	}
	var expired []LiveReportSnapshot
	orgID := tenant.OrgFrom(ctx)
	err := p.withTx(ctx, false, func(db objstore.DB) error {
		rows, err := db.Query(ctx, `
DELETE FROM query.live_report_snapshot
WHERE id IN (
  SELECT id FROM query.live_report_snapshot
  WHERE org_id = $1 AND expires_at <= $2
  ORDER BY expires_at ASC
  LIMIT $3
)
RETURNING `+reportSnapshotColumns, orgID, now, limit)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			sn, err := scanReportSnapshot(rows)
			if err != nil {
				return err
			}
			expired = append(expired, sn)
		}
		return rows.Err()
	})
	return expired, err
}

// ---------- Service Business Logic ----------

func (s *Service) requireReportRole(ctx context.Context, c Caller, reportID, minRole string) (*LiveReport, error) {
	ont, err := s.ontology(ctx, nil)
	if err != nil {
		return nil, err
	}
	rec, shares, err := s.liveReportStore().GetLiveReport(ctx, ont.APIName, reportID)
	if err != nil {
		return nil, err
	}
	dec, err := s.evalReportCompass(ctx, c, ont.APIName, rec)
	if err != nil {
		return nil, err
	}
	if !dec.Allowed {
		return nil, dec.Err()
	}
	role := compassguard.MaxRole(s.effectiveReportRole(rec, shares, c), dec.GrantedRole)
	if role == "" {
		return nil, apperr.New(http.StatusNotFound, "REPORT_NOT_FOUND", "live report %q not found", reportID)
	}
	if roleRank(role) < roleRank(minRole) {
		return nil, apperr.New(http.StatusForbidden, "PERMISSION_DENIED", "managing subscriptions on live report %q requires %s role", reportID, minRole)
	}
	return rec, nil
}

func (s *Service) CreateLiveReportSubscription(ctx context.Context, c Caller, reportID string, req CreateLiveReportSubscriptionRequest) (*LiveReportSubscription, error) {
	ctx = callerCtx(ctx, c)
	rec, err := s.requireReportRole(ctx, c, reportID, ShareRoleEditor)
	if err != nil {
		return nil, err
	}
	name := strings.TrimSpace(req.Name)
	if name == "" {
		return nil, apperr.BadRequest("INVALID_SUBSCRIPTION", "subscription name is required")
	}
	sched, loc, tz, err := validateCronAndTimezone(req.CronExpr, req.Timezone)
	if err != nil {
		return nil, err
	}
	users := cleanStringSlice(req.RecipientUsers)
	groups := cleanStringSlice(req.RecipientGroups)
	if len(users) == 0 && len(groups) == 0 {
		return nil, apperr.BadRequest("INVALID_SUBSCRIPTION", "at least one recipientUsers or recipientGroups entry is required")
	}
	ttl := req.SnapshotTTLHours
	if ttl <= 0 {
		ttl = DefaultReportSnapshotTTLHours
	}
	if ttl > MaxReportSnapshotTTLHours {
		return nil, apperr.BadRequest("INVALID_SUBSCRIPTION", "snapshotTtlHours must be between 1 and %d", MaxReportSnapshotTTLHours)
	}
	enabled := true
	if req.Enabled != nil {
		enabled = *req.Enabled
	}
	if enabled {
		if err := s.checkReportParams(ctx, c, rec.Parameters, req.Parameters); err != nil {
			return nil, err
		}
	}
	now := time.Now().UTC()
	next := sched.Next(now.In(loc)).UTC()
	sub := LiveReportSubscription{
		ID:                     newReportSubID(),
		OrgID:                  tenant.OrgFrom(ctx),
		ReportID:               rec.ID,
		Ontology:               rec.Ontology,
		Name:                   name,
		CronExpr:               strings.TrimSpace(req.CronExpr),
		Timezone:               tz,
		RecipientUsers:         users,
		RecipientGroups:        groups,
		ChannelIDs:             cleanStringSlice(req.ChannelIDs),
		AttachPDFOnDirectEmail: req.AttachPDFOnDirectEmail,
		SnapshotTTLHours:       ttl,
		Parameters:             req.Parameters,
		Enabled:                enabled,
		NextRunAt:              &next,
		CreatedBy:              c.ID,
		CreatedAt:              now,
		UpdatedAt:              now,
	}
	if err := s.reportSubStore().CreateReportSubscription(ctx, sub); err != nil {
		return nil, err
	}
	return &sub, nil
}

func (s *Service) ListLiveReportSubscriptions(ctx context.Context, c Caller, reportID string) ([]LiveReportSubscription, error) {
	ctx = callerCtx(ctx, c)
	rec, err := s.requireReportRole(ctx, c, reportID, ShareRoleViewer)
	if err != nil {
		return nil, err
	}
	return s.reportSubStore().ListReportSubscriptions(ctx, rec.Ontology, rec.ID)
}

func (s *Service) UpdateLiveReportSubscription(ctx context.Context, c Caller, reportID, subID string, req UpdateLiveReportSubscriptionRequest) (*LiveReportSubscription, error) {
	ctx = callerCtx(ctx, c)
	rec, err := s.requireReportRole(ctx, c, reportID, ShareRoleEditor)
	if err != nil {
		return nil, err
	}
	sub, err := s.reportSubStore().GetReportSubscription(ctx, rec.Ontology, subID)
	if err != nil {
		return nil, err
	}
	if sub.ReportID != rec.ID {
		return nil, apperr.New(http.StatusNotFound, "SUBSCRIPTION_NOT_FOUND", "report subscription %q not found", subID)
	}
	if req.Name != nil {
		n := strings.TrimSpace(*req.Name)
		if n == "" {
			return nil, apperr.BadRequest("INVALID_SUBSCRIPTION", "subscription name cannot be empty")
		}
		sub.Name = n
	}
	scheduleChanged := false
	if req.CronExpr != nil {
		sub.CronExpr = strings.TrimSpace(*req.CronExpr)
		scheduleChanged = true
	}
	if req.Timezone != nil {
		sub.Timezone = strings.TrimSpace(*req.Timezone)
		scheduleChanged = true
	}
	sched, loc, tz, err := validateCronAndTimezone(sub.CronExpr, sub.Timezone)
	if err != nil {
		return nil, err
	}
	sub.Timezone = tz
	if req.RecipientUsers != nil {
		sub.RecipientUsers = cleanStringSlice(*req.RecipientUsers)
	}
	if req.RecipientGroups != nil {
		sub.RecipientGroups = cleanStringSlice(*req.RecipientGroups)
	}
	if len(sub.RecipientUsers) == 0 && len(sub.RecipientGroups) == 0 {
		return nil, apperr.BadRequest("INVALID_SUBSCRIPTION", "at least one recipientUsers or recipientGroups entry is required")
	}
	if req.Parameters != nil {
		sub.Parameters = *req.Parameters
	}
	if req.ChannelIDs != nil {
		sub.ChannelIDs = cleanStringSlice(*req.ChannelIDs)
	}
	if req.AttachPDFOnDirectEmail != nil {
		sub.AttachPDFOnDirectEmail = *req.AttachPDFOnDirectEmail
	}
	if req.SnapshotTTLHours != nil {
		if *req.SnapshotTTLHours < 1 || *req.SnapshotTTLHours > MaxReportSnapshotTTLHours {
			return nil, apperr.BadRequest("INVALID_SUBSCRIPTION", "snapshotTtlHours must be between 1 and %d", MaxReportSnapshotTTLHours)
		}
		sub.SnapshotTTLHours = *req.SnapshotTTLHours
	}
	enabledNow := req.Enabled != nil && *req.Enabled && !sub.Enabled
	if req.Enabled != nil {
		sub.Enabled = *req.Enabled
	}
	if sub.Enabled {
		if req.Parameters != nil || enabledNow {
			err = s.checkReportParams(ctx, c, rec.Parameters, sub.Parameters)
		} else { // the editor need not be able to read the object sets that somebody else chose
			_, missing := reportParamValues(rec.Parameters, sub.Parameters)
			err = missingReportParams(missing)
		}
		if err != nil {
			return nil, err
		}
	}
	now := time.Now().UTC()
	if scheduleChanged || sub.NextRunAt == nil {
		next := sched.Next(now.In(loc)).UTC()
		sub.NextRunAt = &next
	}
	sub.UpdatedAt = now
	if err := s.reportSubStore().UpdateReportSubscription(ctx, *sub); err != nil {
		return nil, err
	}
	return sub, nil
}

func (s *Service) DeleteLiveReportSubscription(ctx context.Context, c Caller, reportID, subID string) error {
	ctx = callerCtx(ctx, c)
	rec, err := s.requireReportRole(ctx, c, reportID, ShareRoleEditor)
	if err != nil {
		return err
	}
	return s.deleteWithSnapshotFiles(ctx, rec.Ontology, rec.ID, subID, func() ([]string, error) {
		return s.reportSubStore().DeleteReportSubscription(ctx, rec.Ontology, rec.ID, subID)
	})
}

// deleteWithSnapshotFiles runs remove, which deletes a report or one of its subscriptions with the snapshots, and
// deletes the PDFs of these snapshots. The files go first: only the rows know where they are, so the rows have to stay
// while object storage does not answer.
func (s *Service) deleteWithSnapshotFiles(ctx context.Context, ontology, reportID, subscriptionID string, remove func() ([]string, error)) error {
	keys, err := s.reportSubStore().ReportSnapshotKeys(ctx, ontology, reportID, subscriptionID)
	if err != nil {
		return err
	}
	if err := s.deleteSnapshotFiles(ctx, keys); err != nil {
		return err
	}
	removed, err := remove()
	if err != nil {
		return err
	}
	// A run may have added snapshots in the meantime.
	added := slices.DeleteFunc(removed, func(key string) bool { return slices.Contains(keys, key) })
	if err := s.deleteSnapshotFiles(ctx, added); err != nil {
		slog.ErrorContext(ctx, "report snapshots: files without a row stay in object storage", "keys", added, "err", err)
	}
	return nil
}

func (s *Service) deleteSnapshotFiles(ctx context.Context, keys []string) error {
	if len(keys) == 0 {
		return nil
	}
	blobs := s.reportBlobs()
	if blobs == nil {
		return apperr.New(http.StatusServiceUnavailable, "STORAGE_UNAVAILABLE", "object storage (ONTO_S3_*) is required to delete the stored PDFs")
	}
	for _, key := range keys {
		if err := blobs.DeleteObject(ctx, key); err != nil {
			return apperr.New(http.StatusServiceUnavailable, "STORAGE_UNAVAILABLE", "the stored PDFs could not be deleted, try again later").Wrap(err)
		}
	}
	return nil
}

func (s *Service) TriggerLiveReportSubscriptionNow(ctx context.Context, c Caller, reportID, subID string) (*ReportSubscriptionRunResult, error) {
	ctx = callerCtx(ctx, c)
	rec, err := s.requireReportRole(ctx, c, reportID, ShareRoleEditor)
	if err != nil {
		return nil, err
	}
	sub, err := s.reportSubStore().GetReportSubscription(ctx, rec.Ontology, subID)
	if err != nil {
		return nil, err
	}
	if sub.ReportID != rec.ID {
		return nil, apperr.New(http.StatusNotFound, "SUBSCRIPTION_NOT_FOUND", "report subscription %q not found", subID)
	}
	return s.RunLiveReportSubscription(ctx, *sub, time.Now().UTC(), true)
}

// RunLiveReportSubscription executes one scheduled or manual dispatch of sub:
//   - Claims (org_id, subscription_id, tick_minute) when !forceManual to guarantee multi-replica idempotency.
//   - Expands active IAM recipients (excluding disabled/erased accounts).
//   - Evaluates & renders a separate watermarked PDF per recipient under THAT recipient's real-time
//     OpenFGA, Restricted View, clearance, and CBAC markings.
//   - Logs each recipient's render to audit.read_log(channel='report_subscription').
//   - Delivers 1-to-1 inbox & personal SMTP (with optional direct PDF attachment) + zero-leak Feishu/DingTalk card.
func (s *Service) RunLiveReportSubscription(ctx context.Context, sub LiveReportSubscription, now time.Time, forceManual bool) (*ReportSubscriptionRunResult, error) {
	now = now.UTC()
	tickMinute := now.Truncate(time.Minute)
	if sub.OrgID != "" {
		ctx = tenant.WithOrg(ctx, sub.OrgID)
	}
	ctx = omsclient.WithOntology(ctx, sub.Ontology)

	blobs := s.reportBlobs()
	if blobs == nil {
		return nil, apperr.New(http.StatusServiceUnavailable, "STORAGE_UNAVAILABLE", "object storage (ONTO_S3_*) is required for report subscription snapshots")
	}

	res := &ReportSubscriptionRunResult{
		SubscriptionID: sub.ID,
		ReportID:       sub.ReportID,
		Ontology:       sub.Ontology,
		TickMinute:     tickMinute,
	}

	if !forceManual {
		claimed, err := s.reportSubStore().ClaimReportSubscriptionTick(ctx, sub.ID, tickMinute)
		if err != nil {
			return nil, err
		}
		if !claimed {
			res.SkippedDuplicate = true
			return res, nil
		}
	}

	refuse := func(reason error) (*ReportSubscriptionRunResult, error) {
		if !forceManual {
			s.refuseScheduledRun(ctx, sub, now, reason)
		}
		return nil, reason
	}
	sharedTitle := sub.Name
	if rawReport, _, rerr := s.liveReportStore().GetLiveReport(ctx, sub.Ontology, sub.ReportID); rerr == nil && rawReport != nil {
		if _, missing := reportParamValues(rawReport.Parameters, sub.Parameters); len(missing) > 0 {
			return refuse(missingReportParams(missing))
		}
		sharedTitle = titleWithoutData(rawReport.Title, sub.Name)
	}

	recipients, err := s.activeRecipients(ctx, sub.RecipientUsers, sub.RecipientGroups)
	if err != nil {
		return nil, err
	}
	res.RecipientsResolved = len(recipients)

	orgID := tenant.OrgFrom(ctx)

	dedupePrefix := fmt.Sprintf("rsub:%s:%s", sub.ID, tickMinute.Format(time.RFC3339))
	if forceManual {
		dedupePrefix = fmt.Sprintf("rsub:%s:manual:%s", sub.ID, now.Format(time.RFC3339Nano))
	}

	ttlHours := sub.SnapshotTTLHours
	if ttlHours <= 0 {
		ttlHours = DefaultReportSnapshotTTLHours
	}

	var paramErr error
	for _, rec := range recipients {
		recCtx, recCaller := recipientContext(ctx, sub.Ontology, rec)
		evaluated, err := s.EvaluateLiveReportWithParams(recCtx, recCaller, sub.ReportID, sub.Parameters)
		if err != nil {
			if code := apperr.As(err).Code; code == "INVALID_REPORT_PARAMS" || code == "OBJECT_SET_NOT_FOUND" {
				paramErr = err
			}
			// Recipient lacks report or Compass visibility -> fail closed and skip without leaking data.
			res.SkippedUnauthorized++
			continue
		}
		// The title can hold data that only this recipient may see.
		ownTitle := evaluated.Title
		if strings.TrimSpace(ownTitle) == "" {
			ownTitle = sharedTitle
		}

		snap := LiveReportSnapshot{
			ID:             newReportSnapID(),
			OrgID:          orgID,
			SubscriptionID: sub.ID,
			ReportID:       sub.ReportID,
			Ontology:       sub.Ontology,
			RecipientID:    rec.UserID,
			RenderedAt:     now,
			ExpiresAt:      now.Add(time.Duration(ttlHours) * time.Hour),
		}
		pdfBytes, _, err := storeRecipientPDF(ctx, blobs, evaluated, &snap, "sub="+sub.ID)
		if err != nil {
			return nil, err
		}
		if err := s.reportSubStore().CreateReportSnapshot(ctx, snap); err != nil {
			_ = blobs.DeleteObject(ctx, snap.S3Key)
			return nil, err
		}

		// Fail-closed read audit entry per recipient!
		if s.ReadAudit != nil {
			if _, err := s.ReadAudit.RecordRead(recCtx, audit.ReadAuditEvent{
				OrgID:          orgID,
				Ontology:       sub.Ontology,
				Channel:        ReportSubscriptionAuditChannel,
				Operation:      "EXPORT_SUBSCRIBED_REPORT_PDF",
				Actor:          rec.UserID,
				ActorRoles:     rec.Roles,
				ObjectType:     "LiveReport",
				ObjectPK:       sub.ReportID,
				Sensitivity:    evaluated.Sensitivity,
				Markings:       evaluated.MarkingsSeen,
				ReturnedCount:  evaluated.TotalRows,
				SamplePKs:      evaluated.SamplePKs,
				RedactedFields: evaluated.RedactedColumns,
				Outcome:        "ALLOWED",
				Metadata: map[string]any{
					"subscriptionId": sub.ID,
					"snapshotId":     snap.ID,
					"sha256":         snap.SHA256,
					"watermark":      snap.WatermarkText,
				},
			}); err != nil {
				return nil, fmt.Errorf("record read audit for recipient %q: %w", rec.UserID, err)
			}
		}

		if s.Notify != nil {
			_, _ = s.Notify.EmitReportSnapshotRecipient(ctx, notify.ReportSnapshotRecipientInput{
				Ontology:         sub.Ontology,
				ReportID:         sub.ReportID,
				ReportTitle:      ownTitle,
				SubscriptionID:   sub.ID,
				SubscriptionName: sub.Name,
				SnapshotID:       snap.ID,
				RecipientID:      rec.UserID,
				RecipientEmail:   rec.Email,
				DeepLink:         snapshotLink(snap),
				ChannelIDs:       sub.ChannelIDs,
				AttachPDF:        sub.AttachPDFOnDirectEmail,
				PDFFilename:      snap.Filename,
				PDFBytes:         pdfBytes,
				GeneratedAt:      now,
				DedupeKey:        dedupePrefix + ":" + rec.UserID,
			})
		}

		res.SnapshotsCreated++
		res.Snapshots = append(res.Snapshots, snap)
	}

	if res.SnapshotsCreated == 0 && paramErr != nil { // the parameters are the reason why nobody gets the report
		return refuse(paramErr)
	}

	// Send at most ONE strictly redacted summary notification to Feishu / DingTalk group bots.
	if s.Notify != nil && res.SnapshotsCreated > 0 {
		if gres, err := s.Notify.EmitReportSubscriptionGroupNotice(ctx, notify.ReportSubscriptionGroupInput{
			Ontology:         sub.Ontology,
			ReportID:         sub.ReportID,
			ReportTitle:      sharedTitle,
			SubscriptionID:   sub.ID,
			SubscriptionName: sub.Name,
			DeepLink:         reportLink(sub.Ontology, sub.ReportID),
			ChannelIDs:       sub.ChannelIDs,
			GeneratedAt:      now,
			DedupeKey:        dedupePrefix + ":group",
		}); err == nil {
			res.GroupNoticesQueued = gres.DeliveriesQueued
		}
	}

	sub.LastRunAt = &now
	s.scheduleNextRun(ctx, sub, now)

	return res, nil
}

// activeRecipients resolves the users who may receive something, with the rights they have now.
func (s *Service) activeRecipients(ctx context.Context, users, groups []string) ([]RecipientAuthProfile, error) {
	if s.RecipientAuth != nil {
		out, err := s.RecipientAuth.ResolveActiveRecipients(ctx, users, groups)
		if err != nil {
			return nil, fmt.Errorf("resolve active recipients: %w", err)
		}
		return out, nil
	}
	var out []RecipientAuthProfile
	for _, u := range cleanStringSlice(users) {
		out = append(out, RecipientAuthProfile{UserID: u, Clearance: "INTERNAL"})
	}
	return out, nil
}

// recipientContext returns the caller and the context to read as rec. Nothing of the caller in ctx may remain:
// callerCtx alone keeps the markings of that caller if rec has none.
func recipientContext(ctx context.Context, ontology string, rec RecipientAuthProfile) (context.Context, Caller) {
	c := Caller{
		ID:         rec.UserID,
		OrgID:      tenant.OrgFrom(ctx),
		Kind:       "USER",
		Groups:     rec.Groups,
		Roles:      rec.Roles,
		Clearance:  rec.Clearance,
		Markings:   rec.Markings,
		Email:      rec.Email,
		Department: rec.Department,
		Attributes: rec.Attributes,
	}
	ctx = objstore.WithCallerMarkings(omsclient.WithOntology(ctx, ontology), rec.Markings)
	return callerCtx(ctx, c), c
}

// storeRecipientPDF renders ev as the PDF of snap, whose identity, recipient and times are set, uploads it and fills in
// the rest of snap. origin says in the watermark what the PDF was made for. It returns the PDF and the digest of its
// watermark.
func storeRecipientPDF(ctx context.Context, blobs attachment.BlobStorage, ev *EvaluatedLiveReport, snap *LiveReportSnapshot, origin string) ([]byte, string, error) {
	sum := sha256.Sum256([]byte(fmt.Sprintf("%s|%s|%s|%s|%s|%s|%d|%s",
		snap.OrgID, snap.Ontology, snap.ReportID, origin, snap.ID, snap.RecipientID, ev.TotalRows, snap.RenderedAt.Format(time.RFC3339Nano))))
	digest := hex.EncodeToString(sum[:])
	snap.WatermarkText = fmt.Sprintf("recipient=%s | org=%s | report=%s | %s | snap=%s | ts=%s | sha256=%s",
		snap.RecipientID, snap.OrgID, snap.ReportID, origin, snap.ID, snap.RenderedAt.Format(time.RFC3339), digest[:16])
	pdf, err := renderLiveReportPDF(ev, snap.WatermarkText, digest)
	if err != nil {
		return nil, "", fmt.Errorf("render recipient %q report pdf: %w", snap.RecipientID, err)
	}
	pdfSum := sha256.Sum256(pdf)
	snap.SHA256 = hex.EncodeToString(pdfSum[:])
	snap.SizeBytes = int64(len(pdf))
	title := sanitizeFilename(ev.Title)
	if title == "" {
		title = snap.ReportID
	}
	snap.Filename = fmt.Sprintf("%s_%s_%s.pdf", title, sanitizeFilename(snap.RecipientID), snap.RenderedAt.Format("20060102_1504"))
	snap.S3Key = fmt.Sprintf("reports/%s/%s/%s/%s.pdf", snap.OrgID, snap.Ontology, snap.ReportID, snap.ID)
	if err := blobs.PutObject(ctx, snap.S3Key, "application/pdf", pdf); err != nil {
		return nil, "", fmt.Errorf("store snapshot pdf in object storage: %w", err)
	}
	return pdf, digest, nil
}

// reportLink opens a report in the console or the portal.
func reportLink(ontology, reportID string) string {
	return fmt.Sprintf("?page=reports&ontology=%s&reportId=%s", url.QueryEscape(ontology), url.QueryEscape(reportID))
}

// snapshotLink leads the recipient of snap to its PDF.
func snapshotLink(snap LiveReportSnapshot) string {
	return reportLink(snap.Ontology, snap.ReportID) + "&snapshotId=" + url.QueryEscape(snap.ID)
}

func (s *Service) scheduleNextRun(ctx context.Context, sub LiveReportSubscription, now time.Time) {
	if sched, loc, _, err := validateCronAndTimezone(sub.CronExpr, sub.Timezone); err == nil {
		next := sched.Next(now.In(loc)).UTC()
		sub.NextRunAt = &next
	}
	sub.UpdatedAt = now
	_ = s.reportSubStore().UpdateReportSubscription(ctx, sub)
}

// titleWithoutData is the title of a report for readers whose rights are not known, such as the members of a chat group:
// an ellipsis stands for each parameter. It is fallback if the title is nothing but parameters.
func titleWithoutData(title, fallback string) string {
	if strings.TrimSpace(reReportParamExpr.ReplaceAllString(title, "")) == "" {
		return fallback
	}
	return reReportParamExpr.ReplaceAllString(title, "…")
}

// refuseScheduledRun skips a scheduled run whose report cannot be rendered with the parameters of sub, and tells the
// creator of sub why nothing was sent.
func (s *Service) refuseScheduledRun(ctx context.Context, sub LiveReportSubscription, now time.Time, reason error) {
	slog.WarnContext(ctx, "report subscription not sent", "subscription", sub.ID, "report", sub.ReportID, "err", reason)
	if s.Notify != nil {
		_, err := s.Notify.Emit(ctx, notify.Event{
			Ontology:       sub.Ontology,
			Category:       notify.CategoryReportSubscription,
			Severity:       notify.SeverityWarning,
			Title:          fmt.Sprintf("[Scheduled Report] %s was not sent", sub.Name),
			Body:           fmt.Sprintf("%s. Update the parameters of the subscription.", apperr.As(reason).Message),
			DeepLink:       reportLink(sub.Ontology, sub.ReportID),
			ResourceKind:   "LIVE_REPORT",
			ResourceID:     sub.ReportID,
			RecipientUsers: []string{sub.CreatedBy},
			PersonalOnly:   true,
			DedupeKey:      fmt.Sprintf("rsub:%s:refused:%s", sub.ID, now.Truncate(time.Minute).Format(time.RFC3339)),
		})
		if err != nil {
			slog.WarnContext(ctx, "report subscription: creator not notified", "subscription", sub.ID, "err", err)
		}
	}
	s.scheduleNextRun(ctx, sub, now)
}

// DispatchDueReportSubscriptions evaluates all due scheduled subscriptions for the active org
// and sweeps expired PDF snapshots from S3 and PostgreSQL.
func (s *Service) DispatchDueReportSubscriptions(ctx context.Context, now time.Time) (int, int, error) {
	now = now.UTC()
	due, err := s.reportSubStore().ListDueReportSubscriptions(ctx, now)
	if err != nil {
		return 0, 0, err
	}
	dispatched := 0
	for _, sub := range due {
		runRes, err := s.RunLiveReportSubscription(ctx, sub, now, false)
		if err != nil {
			continue
		}
		if !runRes.SkippedDuplicate {
			dispatched++
		}
	}
	swept, err := s.SweepExpiredReportSnapshots(ctx, now, 200)
	return dispatched, swept, err
}

// SweepExpiredReportSnapshots deletes expired snapshots from PostgreSQL and S3 storage.
func (s *Service) SweepExpiredReportSnapshots(ctx context.Context, now time.Time, limit int) (int, error) {
	expired, err := s.reportSubStore().DeleteExpiredReportSnapshots(ctx, now.UTC(), limit)
	if err != nil {
		return 0, err
	}
	blobs := s.reportBlobs()
	for _, sn := range expired {
		if blobs != nil && sn.S3Key != "" {
			_ = blobs.DeleteObject(ctx, sn.S3Key)
		}
	}
	return len(expired), nil
}

// ListMyReportSnapshots lists unexpired watermarked PDF snapshots bound to caller c for reportID.
func (s *Service) ListMyReportSnapshots(ctx context.Context, c Caller, reportID string) ([]LiveReportSnapshot, error) {
	ctx = callerCtx(ctx, c)
	ont, err := s.ontology(ctx, nil)
	if err != nil {
		return nil, err
	}
	snaps, err := s.reportSubStore().ListReportSnapshots(ctx, ont.APIName, reportID, c.ID)
	if err != nil {
		return nil, err
	}
	for i := range snaps {
		snaps[i].S3Key = ""
	}
	return snaps, nil
}

// DownloadReportSnapshot verifies strict recipient binding (caller.ID == snapshot.RecipientID),
// checks snapshot TTL, and returns the watermarked PDF bytes from S3.
func (s *Service) DownloadReportSnapshot(ctx context.Context, c Caller, snapshotID string) (*LiveReportSnapshot, []byte, error) {
	ctx = callerCtx(ctx, c)
	ont, err := s.ontology(ctx, nil)
	if err != nil {
		return nil, nil, err
	}
	snap, err := s.reportSubStore().GetReportSnapshot(ctx, ont.APIName, snapshotID)
	if err != nil {
		return nil, nil, err
	}
	// STRICT RECIPIENT BINDING: even platform admins cannot download another user's watermarked snapshot!
	if c.ID == "" || c.ID != snap.RecipientID {
		return nil, nil, apperr.New(http.StatusForbidden, "SNAPSHOT_RECIPIENT_MISMATCH",
			"report snapshot %q is bound to a different recipient and cannot be downloaded by %q", snapshotID, c.ID)
	}
	now := time.Now().UTC()
	if !snap.ExpiresAt.After(now) {
		blobs := s.reportBlobs()
		if blobs != nil && snap.S3Key != "" {
			_ = blobs.DeleteObject(ctx, snap.S3Key)
		}
		_ = s.reportSubStore().DeleteReportSnapshot(ctx, ont.APIName, snapshotID)
		return nil, nil, apperr.New(http.StatusGone, "SNAPSHOT_EXPIRED", "report snapshot %q has expired and been purged", snapshotID)
	}
	blobs := s.reportBlobs()
	if blobs == nil {
		return nil, nil, apperr.New(http.StatusServiceUnavailable, "STORAGE_UNAVAILABLE", "object storage is not configured")
	}
	data, err := blobs.GetObject(ctx, snap.S3Key, 64<<20)
	if err != nil {
		return nil, nil, apperr.New(http.StatusNotFound, "SNAPSHOT_BLOB_MISSING", "snapshot PDF object could not be retrieved")
	}
	return snap, data, nil
}

// ---------- HTTP Handlers ----------

func (h *Handler) listLiveReportSubscriptions(w http.ResponseWriter, r *http.Request) {
	c, ok := h.caller(w, r)
	if !ok {
		return
	}
	items, err := h.Service.ListLiveReportSubscriptions(r.Context(), c, chi.URLParam(r, "reportId"))
	if err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	httpx.WriteJSON(w, http.StatusOK, map[string]any{"data": items})
}

func (h *Handler) createLiveReportSubscription(w http.ResponseWriter, r *http.Request) {
	c, ok := h.caller(w, r)
	if !ok {
		return
	}
	var req CreateLiveReportSubscriptionRequest
	if err := decode(w, r, &req); err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	sub, err := h.Service.CreateLiveReportSubscription(r.Context(), c, chi.URLParam(r, "reportId"), req)
	if err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	httpx.WriteJSON(w, http.StatusCreated, sub)
}

func (h *Handler) updateLiveReportSubscription(w http.ResponseWriter, r *http.Request) {
	c, ok := h.caller(w, r)
	if !ok {
		return
	}
	var req UpdateLiveReportSubscriptionRequest
	if err := decode(w, r, &req); err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	sub, err := h.Service.UpdateLiveReportSubscription(r.Context(), c, chi.URLParam(r, "reportId"), chi.URLParam(r, "subscriptionId"), req)
	if err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	httpx.WriteJSON(w, http.StatusOK, sub)
}

func (h *Handler) deleteLiveReportSubscription(w http.ResponseWriter, r *http.Request) {
	c, ok := h.caller(w, r)
	if !ok {
		return
	}
	if err := h.Service.DeleteLiveReportSubscription(r.Context(), c, chi.URLParam(r, "reportId"), chi.URLParam(r, "subscriptionId")); err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	httpx.WriteJSON(w, http.StatusOK, map[string]any{"deleted": true})
}

func (h *Handler) runLiveReportSubscription(w http.ResponseWriter, r *http.Request) {
	c, ok := h.caller(w, r)
	if !ok {
		return
	}
	res, err := h.Service.TriggerLiveReportSubscriptionNow(r.Context(), c, chi.URLParam(r, "reportId"), chi.URLParam(r, "subscriptionId"))
	if err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	for i := range res.Snapshots {
		res.Snapshots[i].S3Key = ""
	}
	httpx.WriteJSON(w, http.StatusOK, res)
}

func (h *Handler) listLiveReportSnapshots(w http.ResponseWriter, r *http.Request) {
	c, ok := h.caller(w, r)
	if !ok {
		return
	}
	items, err := h.Service.ListMyReportSnapshots(r.Context(), c, chi.URLParam(r, "reportId"))
	if err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	httpx.WriteJSON(w, http.StatusOK, map[string]any{"data": items})
}

func (h *Handler) downloadLiveReportSnapshot(w http.ResponseWriter, r *http.Request) {
	c, ok := h.caller(w, r)
	if !ok {
		return
	}
	snapID := chi.URLParam(r, "snapshotId")
	snap, data, err := h.Service.DownloadReportSnapshot(r.Context(), c, snapID)
	if err != nil {
		h.recordDeniedRead(r, c, "DOWNLOAD_REPORT_SNAPSHOT", "LiveReportSnapshot", snapID, err)
		httpx.WriteError(w, r, err)
		return
	}
	if !h.recordReadAudit(w, r, c, audit.ReadAuditEvent{
		Channel:    ReportSubscriptionAuditChannel,
		Operation:  "DOWNLOAD_REPORT_SNAPSHOT",
		ObjectType: "LiveReportSnapshot",
		ObjectPK:   snap.ID,
		Outcome:    "ALLOWED",
		Metadata: map[string]any{
			"reportId":       snap.ReportID,
			"subscriptionId": snap.SubscriptionID,
			"dossierJobId":   snap.DossierJobID,
			"sha256":         snap.SHA256,
		},
	}) {
		return
	}
	fn := snap.Filename
	if fn == "" {
		fn = snap.ID + ".pdf"
	}
	w.Header().Set("Content-Type", "application/pdf")
	w.Header().Set("Content-Disposition", fmt.Sprintf("attachment; filename=%q", fn))
	w.Header().Set(HeaderExportWatermark, snap.WatermarkText)
	w.Header().Set(HeaderReportSHA256, snap.SHA256)
	w.WriteHeader(http.StatusOK)
	_, _ = w.Write(data)
}

func (h *Handler) dispatchInternalReportSubscriptions(w http.ResponseWriter, r *http.Request) {
	expected := strings.TrimSpace(h.ServiceToken)
	given := strings.TrimSpace(r.Header.Get(HeaderIAMServiceToken))
	if expected == "" || len(given) != len(expected) || subtle.ConstantTimeCompare([]byte(given), []byte(expected)) != 1 {
		httpx.WriteError(w, r, apperr.New(http.StatusUnauthorized, "INVALID_SERVICE_TOKEN", "valid X-IAM-Service-Token is required"))
		return
	}
	var body struct {
		OrgID string `json:"orgId"`
	}
	if r.Body != nil && r.ContentLength != 0 {
		_ = decode(w, r, &body)
	}
	orgID := strings.TrimSpace(body.OrgID)
	if orgID == "" {
		orgID = tenant.DefaultOrgID
	}
	ctx := tenant.WithOrg(r.Context(), orgID)
	dispatched, swept, err := h.Service.DispatchDueReportSubscriptions(ctx, time.Now().UTC())
	if err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	httpx.WriteJSON(w, http.StatusOK, map[string]any{
		"orgId":      orgID,
		"dispatched": dispatched,
		"swept":      swept,
	})
}

var _ = slices.Contains[[]string, string]
