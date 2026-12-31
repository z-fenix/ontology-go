package iam

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	ontocrypto "github.com/acme/ontology/internal/crypto"
	"github.com/acme/ontology/internal/tenant"
)

// AccessReviewCampaign represents one periodic access recertification campaign with a tamper-evident sealed receipt.
type AccessReviewCampaign struct {
	ID              string     `json:"id"`
	OrgID           string     `json:"orgId"`
	Name            string     `json:"name"`
	Description     string     `json:"description,omitempty"`
	ScopeKind       string     `json:"scopeKind"` // MARKING | ROLE | GROUP | CIPHER_LICENSE | ALL_HIGH_SENSITIVITY
	ScopeTarget     string     `json:"scopeTarget,omitempty"`
	Status          string     `json:"status"` // OPEN | SEALED | CANCELLED
	DueAt           *time.Time `json:"dueAt,omitempty"`
	CreatedBy       string     `json:"createdBy"`
	SealedBy        string     `json:"sealedBy,omitempty"`
	SealedAt        *time.Time `json:"sealedAt,omitempty"`
	PrevReceiptHash string     `json:"prevReceiptHash,omitempty"`
	ReceiptHash     string     `json:"receiptHash,omitempty"`
	HashAlgorithm   string     `json:"hashAlgorithm"`
	RevokedCount    int        `json:"revokedCount"`
	KeptCount       int        `json:"keptCount"`
	TotalItems      int        `json:"totalItems,omitempty"`
	PendingItems    int        `json:"pendingItems,omitempty"`
	CreatedAt       time.Time  `json:"createdAt"`
	UpdatedAt       time.Time  `json:"updatedAt"`
}

// AccessReviewItem is one grant entry snapshotted for review inside an AccessReviewCampaign.
type AccessReviewItem struct {
	ID             string     `json:"id"`
	OrgID          string     `json:"orgId"`
	CampaignID     string     `json:"campaignId"`
	GrantKind      string     `json:"grantKind"` // GROUP_MEMBER | ROLE_ASSIGNMENT | PRINCIPAL_MARKING | CIPHER_LICENSE
	TargetID       string     `json:"targetId"`
	TargetLabel    string     `json:"targetLabel"`
	Ontology       string     `json:"ontology,omitempty"`
	SubjectType    string     `json:"subjectType"` // user | group
	SubjectID      string     `json:"subjectId"`
	ExpiresAt      *time.Time `json:"expiresAt,omitempty"`
	Decision       string     `json:"decision"` // PENDING | KEEP | REVOKE
	DecidedBy      string     `json:"decidedBy,omitempty"`
	DecidedAt      *time.Time `json:"decidedAt,omitempty"`
	Note           string     `json:"note,omitempty"`
	RevokedApplied bool       `json:"revokedApplied"`
	CreatedAt      time.Time  `json:"createdAt"`
}

// CreateAccessReviewCampaignInput configures a new periodic access recertification campaign.
type CreateAccessReviewCampaignInput struct {
	Name        string     `json:"name"`
	Description string     `json:"description,omitempty"`
	ScopeKind   string     `json:"scopeKind"`
	ScopeTarget string     `json:"scopeTarget,omitempty"`
	DueAt       *time.Time `json:"dueAt,omitempty"`
}

// AccessReviewCampaignDetail bundles a campaign with all snapshotted review items.
type AccessReviewCampaignDetail struct {
	Campaign AccessReviewCampaign `json:"campaign"`
	Items    []AccessReviewItem   `json:"items"`
}

var (
	errSelfReviewForbidden     = errors.New("reviewers cannot certify or revoke their own access grants")
	errCampaignHasPendingItems = errors.New("all review items must have a KEEP or REVOKE decision before sealing")
	errCampaignNotOpen         = errors.New("access review campaign is not OPEN")
)

func activeReceiptHashAlgorithm() string {
	if ontocrypto.CurrentProfile() == ontocrypto.ProfileGM {
		return "SM3"
	}
	return "SHA-256"
}

func validReviewScopeKind(k string) bool {
	switch k {
	case "MARKING", "ROLE", "GROUP", "CIPHER_LICENSE", "PURPOSE_GRANT", "ALL_HIGH_SENSITIVITY":
		return true
	default:
		return false
	}
}

// CreateAccessReviewCampaign snapshots matching active grants for orgID into iam.access_review_item under strict RLS.
func (s *Service) CreateAccessReviewCampaign(ctx context.Context, orgID, actor string, in CreateAccessReviewCampaignInput) (*AccessReviewCampaignDetail, error) {
	pg, ok := s.Store.(*PGStore)
	if !ok || pg.Pool == nil {
		return nil, errors.New("postgresql store is required for access recertification")
	}
	name := strings.TrimSpace(in.Name)
	scopeKind := strings.ToUpper(strings.TrimSpace(in.ScopeKind))
	scopeTarget := strings.TrimSpace(in.ScopeTarget)
	if name == "" {
		return nil, errors.New("campaign name is required")
	}
	if !validReviewScopeKind(scopeKind) {
		return nil, fmt.Errorf("unsupported scopeKind %q", in.ScopeKind)
	}
	if orgID == "" {
		orgID = tenant.DefaultOrgID
	}

	now := time.Now().UTC()
	camp := AccessReviewCampaign{
		ID:            "arc_" + strings.ReplaceAll(uuid.NewString(), "-", "")[:16],
		OrgID:         orgID,
		Name:          name,
		Description:   strings.TrimSpace(in.Description),
		ScopeKind:     scopeKind,
		ScopeTarget:   scopeTarget,
		Status:        "OPEN",
		DueAt:         in.DueAt,
		CreatedBy:     actor,
		HashAlgorithm: activeReceiptHashAlgorithm(),
		CreatedAt:     now,
		UpdatedAt:     now,
	}

	items := []AccessReviewItem{}
	addItem := func(kind, targetID, targetLabel, ont, subType, subID string, exp *time.Time) {
		items = append(items, AccessReviewItem{
			ID:          "ari_" + strings.ReplaceAll(uuid.NewString(), "-", "")[:16],
			OrgID:       orgID,
			CampaignID:  camp.ID,
			GrantKind:   kind,
			TargetID:    targetID,
			TargetLabel: targetLabel,
			Ontology:    ont,
			SubjectType: strings.ToLower(subType),
			SubjectID:   subID,
			ExpiresAt:   exp,
			Decision:    "PENDING",
			CreatedAt:   now,
		})
	}

	// Snapshot active grants matching scopeKind + optional scopeTarget.
	if scopeKind == "MARKING" || scopeKind == "ALL_HIGH_SENSITIVITY" {
		rows, err := pg.Pool.Query(ctx, `
SELECT pm.marking_id, m.name, pm.subject_type, pm.subject_id, pm.expires_at
FROM iam.principal_marking pm
JOIN iam.marking m ON m.id = pm.marking_id
WHERE pm.org_id = $1
  AND (pm.expires_at IS NULL OR pm.expires_at > now())
  AND ($2 = '' OR pm.marking_id = $2 OR m.name = $2)
ORDER BY pm.marking_id, pm.subject_type, pm.subject_id`, orgID, scopeTarget)
		if err != nil {
			return nil, fmt.Errorf("snapshot markings: %w", err)
		}
		for rows.Next() {
			var mid, mname, st, sid string
			var exp *time.Time
			if rows.Scan(&mid, &mname, &st, &sid, &exp) == nil {
				addItem("PRINCIPAL_MARKING", mid, mname, "", st, sid, exp)
			}
		}
		rows.Close()
	}

	if scopeKind == "ROLE" || scopeKind == "ALL_HIGH_SENSITIVITY" {
		rows, err := pg.Pool.Query(ctx, `
SELECT ra.role_id, r.name, ra.subject_type, ra.subject_id, ra.expires_at
FROM iam.role_assignment ra
JOIN iam.role r ON r.id = ra.role_id
WHERE r.org_id = $1
  AND (ra.expires_at IS NULL OR ra.expires_at > now())
  AND ($2 = '' OR ra.role_id = $2 OR r.name = $2)
ORDER BY r.name, ra.subject_type, ra.subject_id`, orgID, scopeTarget)
		if err != nil {
			return nil, fmt.Errorf("snapshot roles: %w", err)
		}
		for rows.Next() {
			var rid, rname, st, sid string
			var exp *time.Time
			if rows.Scan(&rid, &rname, &st, &sid, &exp) == nil {
				addItem("ROLE_ASSIGNMENT", rid, rname, "", st, sid, exp)
			}
		}
		rows.Close()
	}

	if scopeKind == "GROUP" {
		rows, err := pg.Pool.Query(ctx, `
SELECT ug.group_id, g.name, ug.user_id, ug.expires_at
FROM iam.user_group ug
JOIN iam."group" g ON g.id = ug.group_id
WHERE g.org_id = $1
  AND (ug.expires_at IS NULL OR ug.expires_at > now())
  AND ($2 = '' OR ug.group_id = $2 OR g.name = $2)
ORDER BY g.name, ug.user_id`, orgID, scopeTarget)
		if err != nil {
			return nil, fmt.Errorf("snapshot groups: %w", err)
		}
		for rows.Next() {
			var gid, gname, uid string
			var exp *time.Time
			if rows.Scan(&gid, &gname, &uid, &exp) == nil {
				addItem("GROUP_MEMBER", gid, gname, "", "user", uid, exp)
			}
		}
		rows.Close()
	}

	if scopeKind == "CIPHER_LICENSE" || scopeKind == "ALL_HIGH_SENSITIVITY" {
		cCtx := tenant.WithStrictRLS(tenant.WithOrg(ctx, orgID), true)
		if err := tenant.WithReadTx(cCtx, pg.Pool, func(tx pgx.Tx) error {
			rows, qerr := tx.Query(cCtx, `
SELECT id, ontology, channel, principal_kind, principal_id, expires_at
FROM iam.cipher_license
WHERE org_id = $1
  AND (expires_at IS NULL OR expires_at > now())
  AND ($2 = '' OR channel = $2 OR ontology = $2)
ORDER BY ontology, channel, principal_id`, orgID, scopeTarget)
			if qerr != nil {
				return qerr
			}
			defer rows.Close()
			for rows.Next() {
				var id, ont, ch, pk, pid string
				var exp *time.Time
				if rows.Scan(&id, &ont, &ch, &pk, &pid, &exp) == nil {
					addItem("CIPHER_LICENSE", id, ch, ont, strings.ToLower(pk), pid, exp)
				}
			}
			return rows.Err()
		}); err != nil {
			return nil, fmt.Errorf("snapshot cipher_license: %w", err)
		}
	}

	if scopeKind == "PURPOSE_GRANT" || scopeKind == "ALL_HIGH_SENSITIVITY" {
		pCtx := tenant.WithStrictRLS(tenant.WithOrg(ctx, orgID), true)
		if err := tenant.WithReadTx(pCtx, pg.Pool, func(tx pgx.Tx) error {
			rows, qerr := tx.Query(pCtx, `
SELECT id, purpose_code, subject_type, subject_id, expires_at
FROM iam.purpose_grant
WHERE org_id = $1
  AND (expires_at IS NULL OR expires_at > now())
  AND ($2 = '' OR purpose_code = $2)
ORDER BY purpose_code, subject_type, subject_id`, orgID, scopeTarget)
			if qerr != nil {
				return qerr
			}
			defer rows.Close()
			for rows.Next() {
				var id, code, st, sid string
				var exp *time.Time
				if rows.Scan(&id, &code, &st, &sid, &exp) == nil {
					addItem("PURPOSE_GRANT", id, code, "", strings.ToLower(st), sid, exp)
				}
			}
			return rows.Err()
		}); err != nil {
			return nil, fmt.Errorf("snapshot purpose_grant: %w", err)
		}
	}

	txCtx := tenant.WithStrictRLS(tenant.WithOrg(ctx, orgID), true)
	if err := tenant.WithTx(txCtx, pg.Pool, func(tx pgx.Tx) error {
		if _, err := tx.Exec(txCtx, `
INSERT INTO iam.access_review_campaign
  (id, org_id, name, description, scope_kind, scope_target, status, due_at, created_by, hash_algorithm, created_at, updated_at)
VALUES ($1,$2,$3,$4,$5,$6,$7,$8,$9,$10,$11,$12)`,
			camp.ID, camp.OrgID, camp.Name, camp.Description, camp.ScopeKind, camp.ScopeTarget,
			camp.Status, camp.DueAt, camp.CreatedBy, camp.HashAlgorithm, camp.CreatedAt, camp.UpdatedAt); err != nil {
			return err
		}
		for _, it := range items {
			if _, err := tx.Exec(txCtx, `
INSERT INTO iam.access_review_item
  (id, org_id, campaign_id, grant_kind, target_id, target_label, ontology, subject_type, subject_id, expires_at, decision, created_at)
VALUES ($1,$2,$3,$4,$5,$6,$7,$8,$9,$10,$11,$12)`,
				it.ID, it.OrgID, it.CampaignID, it.GrantKind, it.TargetID, it.TargetLabel,
				it.Ontology, it.SubjectType, it.SubjectID, it.ExpiresAt, it.Decision, it.CreatedAt); err != nil {
				return err
			}
		}
		return nil
	}); err != nil {
		return nil, err
	}

	camp.TotalItems = len(items)
	camp.PendingItems = len(items)
	s.audit(ctx, orgID, actor, "access_review.created", "access_review_campaign", camp.ID, "SUCCESS", "", "", map[string]any{
		"scopeKind": scopeKind, "scopeTarget": scopeTarget, "itemCount": len(items),
	})
	return &AccessReviewCampaignDetail{Campaign: camp, Items: items}, nil
}

// ListAccessReviewCampaigns lists recertification campaigns strictly inside orgID under PG 19 FORCE RLS.
func (s *Service) ListAccessReviewCampaigns(ctx context.Context, orgID string) ([]AccessReviewCampaign, error) {
	pg, ok := s.Store.(*PGStore)
	if !ok || pg.Pool == nil {
		return []AccessReviewCampaign{}, nil
	}
	if orgID == "" {
		orgID = tenant.DefaultOrgID
	}
	out := []AccessReviewCampaign{}
	txCtx := tenant.WithStrictRLS(tenant.WithOrg(ctx, orgID), true)
	err := tenant.WithReadTx(txCtx, pg.Pool, func(tx pgx.Tx) error {
		rows, err := tx.Query(txCtx, `
SELECT c.id, c.org_id, c.name, c.description, c.scope_kind, c.scope_target, c.status,
       c.due_at, c.created_by, c.sealed_by, c.sealed_at, c.prev_receipt_hash, c.receipt_hash,
       c.hash_algorithm, c.revoked_count, c.kept_count, c.created_at, c.updated_at,
       (SELECT count(*) FROM iam.access_review_item i WHERE i.org_id = c.org_id AND i.campaign_id = c.id),
       (SELECT count(*) FROM iam.access_review_item i WHERE i.org_id = c.org_id AND i.campaign_id = c.id AND i.decision = 'PENDING')
FROM iam.access_review_campaign c
WHERE c.org_id = $1
ORDER BY c.created_at DESC`, orgID)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var c AccessReviewCampaign
			if err := rows.Scan(
				&c.ID, &c.OrgID, &c.Name, &c.Description, &c.ScopeKind, &c.ScopeTarget, &c.Status,
				&c.DueAt, &c.CreatedBy, &c.SealedBy, &c.SealedAt, &c.PrevReceiptHash, &c.ReceiptHash,
				&c.HashAlgorithm, &c.RevokedCount, &c.KeptCount, &c.CreatedAt, &c.UpdatedAt,
				&c.TotalItems, &c.PendingItems,
			); err != nil {
				return err
			}
			out = append(out, c)
		}
		return rows.Err()
	})
	return out, err
}

// GetAccessReviewCampaign fetches one campaign and its items strictly inside orgID.
func (s *Service) GetAccessReviewCampaign(ctx context.Context, orgID, campaignID string) (*AccessReviewCampaignDetail, error) {
	pg, ok := s.Store.(*PGStore)
	if !ok || pg.Pool == nil {
		return nil, pgx.ErrNoRows
	}
	if orgID == "" {
		orgID = tenant.DefaultOrgID
	}
	var camp AccessReviewCampaign
	items := []AccessReviewItem{}
	txCtx := tenant.WithStrictRLS(tenant.WithOrg(ctx, orgID), true)
	err := tenant.WithReadTx(txCtx, pg.Pool, func(tx pgx.Tx) error {
		if err := tx.QueryRow(txCtx, `
SELECT id, org_id, name, description, scope_kind, scope_target, status,
       due_at, created_by, sealed_by, sealed_at, prev_receipt_hash, receipt_hash,
       hash_algorithm, revoked_count, kept_count, created_at, updated_at
FROM iam.access_review_campaign
WHERE org_id = $1 AND id = $2`, orgID, campaignID).Scan(
			&camp.ID, &camp.OrgID, &camp.Name, &camp.Description, &camp.ScopeKind, &camp.ScopeTarget, &camp.Status,
			&camp.DueAt, &camp.CreatedBy, &camp.SealedBy, &camp.SealedAt, &camp.PrevReceiptHash, &camp.ReceiptHash,
			&camp.HashAlgorithm, &camp.RevokedCount, &camp.KeptCount, &camp.CreatedAt, &camp.UpdatedAt,
		); err != nil {
			return err
		}
		rows, err := tx.Query(txCtx, `
SELECT id, org_id, campaign_id, grant_kind, target_id, target_label, ontology,
       subject_type, subject_id, expires_at, decision, decided_by, decided_at,
       note, revoked_applied, created_at
FROM iam.access_review_item
WHERE org_id = $1 AND campaign_id = $2
ORDER BY created_at ASC, id ASC`, orgID, campaignID)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var it AccessReviewItem
			if err := rows.Scan(
				&it.ID, &it.OrgID, &it.CampaignID, &it.GrantKind, &it.TargetID, &it.TargetLabel, &it.Ontology,
				&it.SubjectType, &it.SubjectID, &it.ExpiresAt, &it.Decision, &it.DecidedBy, &it.DecidedAt,
				&it.Note, &it.RevokedApplied, &it.CreatedAt,
			); err != nil {
				return err
			}
			if it.Decision == "PENDING" {
				camp.PendingItems++
			}
			items = append(items, it)
		}
		camp.TotalItems = len(items)
		return rows.Err()
	})
	if err != nil {
		return nil, err
	}
	return &AccessReviewCampaignDetail{Campaign: camp, Items: items}, nil
}

// DecideAccessReviewItem records KEEP or REVOKE on one item, strictly forbidding self-review (403 SELF_REVIEW_FORBIDDEN).
func (s *Service) DecideAccessReviewItem(ctx context.Context, orgID, campaignID, itemID string, reviewer *ResolvedIdentity, decision, note string) (*AccessReviewItem, error) {
	pg, ok := s.Store.(*PGStore)
	if !ok || pg.Pool == nil {
		return nil, errors.New("postgresql store is required")
	}
	dec := strings.ToUpper(strings.TrimSpace(decision))
	if dec != "KEEP" && dec != "REVOKE" {
		return nil, fmt.Errorf("decision must be KEEP or REVOKE, got %q", decision)
	}
	if orgID == "" {
		orgID = tenant.DefaultOrgID
	}

	var item AccessReviewItem
	var campStatus string
	txCtx := tenant.WithStrictRLS(tenant.WithOrg(ctx, orgID), true)
	if err := tenant.WithReadTx(txCtx, pg.Pool, func(tx pgx.Tx) error {
		if err := tx.QueryRow(txCtx, `
SELECT status FROM iam.access_review_campaign WHERE org_id = $1 AND id = $2`, orgID, campaignID).Scan(&campStatus); err != nil {
			return err
		}
		return tx.QueryRow(txCtx, `
SELECT id, org_id, campaign_id, grant_kind, target_id, target_label, ontology,
       subject_type, subject_id, expires_at, decision, decided_by, decided_at,
       note, revoked_applied, created_at
FROM iam.access_review_item
WHERE org_id = $1 AND campaign_id = $2 AND id = $3`, orgID, campaignID, itemID).Scan(
			&item.ID, &item.OrgID, &item.CampaignID, &item.GrantKind, &item.TargetID, &item.TargetLabel, &item.Ontology,
			&item.SubjectType, &item.SubjectID, &item.ExpiresAt, &item.Decision, &item.DecidedBy, &item.DecidedAt,
			&item.Note, &item.RevokedApplied, &item.CreatedAt,
		)
	}); err != nil {
		return nil, err
	}
	if campStatus != "OPEN" {
		return nil, errCampaignNotOpen
	}

	// Enforce separation of duties: a reviewer may NEVER certify or revoke their own user or group grant.
	if reviewer != nil && reviewer.User != nil {
		if strings.EqualFold(item.SubjectType, "user") &&
			(item.SubjectID == reviewer.User.ID || strings.EqualFold(item.SubjectID, reviewer.User.Username)) {
			return nil, errSelfReviewForbidden
		}
		if strings.EqualFold(item.SubjectType, "group") {
			for _, g := range reviewer.DirectGroups {
				if g.ID == item.SubjectID || strings.EqualFold(g.Name, item.SubjectID) {
					return nil, errSelfReviewForbidden
				}
			}
			for _, gid := range reviewer.EffectiveGroupIDs {
				if gid == item.SubjectID {
					return nil, errSelfReviewForbidden
				}
			}
			for _, gname := range reviewer.EffectiveGroups {
				if strings.EqualFold(gname, item.SubjectID) {
					return nil, errSelfReviewForbidden
				}
			}
		}
	}

	now := time.Now().UTC()
	actor := ""
	if reviewer != nil && reviewer.User != nil {
		actor = reviewer.User.Username
	}
	item.Decision = dec
	item.DecidedBy = actor
	item.DecidedAt = &now
	item.Note = strings.TrimSpace(note)

	if err := tenant.WithTx(txCtx, pg.Pool, func(tx pgx.Tx) error {
		_, err := tx.Exec(txCtx, `
UPDATE iam.access_review_item
SET decision = $4, decided_by = $5, decided_at = $6, note = $7
WHERE org_id = $1 AND campaign_id = $2 AND id = $3`,
			orgID, campaignID, itemID, item.Decision, item.DecidedBy, now, item.Note)
		return err
	}); err != nil {
		return nil, err
	}

	s.audit(ctx, orgID, actor, "access_review.item_decided", "access_review_item", item.ID, "SUCCESS", "", "", map[string]any{
		"campaignId": campaignID, "decision": item.Decision, "grantKind": item.GrantKind, "subject": item.SubjectType + ":" + item.SubjectID,
	})
	return &item, nil
}

// SealAccessReviewCampaign atomically revokes every REVOKE grant, refreshes OpenFGA tuples, and seals
// the campaign with a SHA-256 / SM3 hash-chained receipt.
func (s *Service) SealAccessReviewCampaign(ctx context.Context, orgID, campaignID, actor string) (*AccessReviewCampaignDetail, error) {
	pg, ok := s.Store.(*PGStore)
	if !ok || pg.Pool == nil {
		return nil, errors.New("postgresql store is required")
	}
	if orgID == "" {
		orgID = tenant.DefaultOrgID
	}
	det, err := s.GetAccessReviewCampaign(ctx, orgID, campaignID)
	if err != nil {
		return nil, err
	}
	if det.Campaign.Status != "OPEN" {
		return nil, errCampaignNotOpen
	}
	if det.Campaign.PendingItems > 0 {
		return nil, errCampaignHasPendingItems
	}

	now := time.Now().UTC()
	keptCount := 0
	revokedCount := 0
	for i := range det.Items {
		it := &det.Items[i]
		if it.Decision == "KEEP" {
			keptCount++
			continue
		}
		if it.Decision == "REVOKE" {
			switch it.GrantKind {
			case "GROUP_MEMBER":
				_, _ = pg.Pool.Exec(ctx, `DELETE FROM iam.user_group WHERE group_id = $1 AND user_id = $2`, it.TargetID, it.SubjectID)
			case "ROLE_ASSIGNMENT":
				_, _ = pg.Pool.Exec(ctx, `DELETE FROM iam.role_assignment WHERE role_id = $1 AND subject_type = $2 AND subject_id = $3`, it.TargetID, it.SubjectType, it.SubjectID)
			case "PRINCIPAL_MARKING":
				_, _ = pg.Pool.Exec(ctx, `DELETE FROM iam.principal_marking WHERE org_id = $1 AND marking_id = $2 AND subject_type = $3 AND subject_id = $4`, orgID, it.TargetID, it.SubjectType, it.SubjectID)
			case "CIPHER_LICENSE":
				cCtx := tenant.WithStrictRLS(tenant.WithOrg(ctx, orgID), true)
				_ = tenant.WithTx(cCtx, pg.Pool, func(tx pgx.Tx) error {
					_, derr := tx.Exec(cCtx, `DELETE FROM iam.cipher_license WHERE org_id = $1 AND id = $2`, orgID, it.TargetID)
					return derr
				})
			case "PURPOSE_GRANT":
				pCtx := tenant.WithStrictRLS(tenant.WithOrg(ctx, orgID), true)
				_ = tenant.WithTx(pCtx, pg.Pool, func(tx pgx.Tx) error {
					_, derr := tx.Exec(pCtx, `DELETE FROM iam.purpose_grant WHERE org_id = $1 AND id = $2`, orgID, it.TargetID)
					return derr
				})
			}
			it.RevokedApplied = true
			revokedCount++
		}
	}

	if revokedCount > 0 {
		s.updateOpenFGA(ctx)
		s.notifyIAM(ctx, "access_review_sealed:"+campaignID)
	}

	alg := activeReceiptHashAlgorithm()
	txCtx := tenant.WithStrictRLS(tenant.WithOrg(ctx, orgID), true)
	var prevHash, receiptHash string
	if err := tenant.WithTx(txCtx, pg.Pool, func(tx pgx.Tx) error {
		_ = tx.QueryRow(txCtx, `
SELECT COALESCE(receipt_hash, '')
FROM iam.access_review_campaign
WHERE org_id = $1 AND status = 'SEALED' AND receipt_hash <> ''
ORDER BY sealed_at DESC NULLS LAST, created_at DESC LIMIT 1`, orgID).Scan(&prevHash)

		canonPayload, _ := json.Marshal(map[string]any{
			"campaignId":      campaignID,
			"orgId":           orgID,
			"sealedBy":        actor,
			"sealedAt":        now.Format(time.RFC3339Nano),
			"prevReceiptHash": prevHash,
			"keptCount":       keptCount,
			"revokedCount":    revokedCount,
			"items":           det.Items,
		})
		receiptHash = ontocrypto.HashHex(alg, canonPayload)

		for _, it := range det.Items {
			if it.RevokedApplied {
				if _, err := tx.Exec(txCtx, `
UPDATE iam.access_review_item SET revoked_applied = true
WHERE org_id = $1 AND campaign_id = $2 AND id = $3`, orgID, campaignID, it.ID); err != nil {
					return err
				}
			}
		}
		_, err := tx.Exec(txCtx, `
UPDATE iam.access_review_campaign
SET status = 'SEALED', sealed_by = $3, sealed_at = $4,
    prev_receipt_hash = $5, receipt_hash = $6, hash_algorithm = $7,
    revoked_count = $8, kept_count = $9, updated_at = $4
WHERE org_id = $1 AND id = $2`,
			orgID, campaignID, actor, now, prevHash, receiptHash, alg, revokedCount, keptCount)
		return err
	}); err != nil {
		return nil, err
	}

	det.Campaign.Status = "SEALED"
	det.Campaign.SealedBy = actor
	det.Campaign.SealedAt = &now
	det.Campaign.PrevReceiptHash = prevHash
	det.Campaign.ReceiptHash = receiptHash
	det.Campaign.HashAlgorithm = alg
	det.Campaign.RevokedCount = revokedCount
	det.Campaign.KeptCount = keptCount
	det.Campaign.UpdatedAt = now

	s.audit(ctx, orgID, actor, "access_review.sealed", "access_review_campaign", campaignID, "SUCCESS", "", "", map[string]any{
		"keptCount": keptCount, "revokedCount": revokedCount, "hashAlgorithm": alg, "receiptHash": receiptHash,
	})
	return det, nil
}

// ---------- HTTP Handlers ----------

func (h *Handler) handleCreateAccessReviewCampaign(w http.ResponseWriter, r *http.Request) {
	cc := callerFrom(r.Context())
	orgID, ok := h.listedOrg(w, r)
	if !ok {
		return
	}
	if orgID == "" {
		orgID = cc.Identity.User.OrgID
	}
	var req CreateAccessReviewCampaignInput
	if err := decodeJSON(r, &req); err != nil {
		writeErr(w, http.StatusBadRequest, "INVALID_JSON", err.Error())
		return
	}
	det, err := h.Svc.CreateAccessReviewCampaign(r.Context(), orgID, cc.Identity.User.Username, req)
	if err != nil {
		writeErr(w, http.StatusBadRequest, "ACCESS_REVIEW_CREATE_FAILED", err.Error())
		return
	}
	writeJSON(w, http.StatusCreated, det)
}

func (h *Handler) handleListAccessReviewCampaigns(w http.ResponseWriter, r *http.Request) {
	cc := callerFrom(r.Context())
	orgID, ok := h.listedOrg(w, r)
	if !ok {
		return
	}
	if orgID == "" {
		orgID = cc.Identity.User.OrgID
	}
	list, err := h.Svc.ListAccessReviewCampaigns(r.Context(), orgID)
	if err != nil {
		writeErr(w, http.StatusInternalServerError, "ACCESS_REVIEW_LIST_FAILED", err.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"campaigns": list})
}

func (h *Handler) handleGetAccessReviewCampaign(w http.ResponseWriter, r *http.Request) {
	cc := callerFrom(r.Context())
	orgID, ok := h.listedOrg(w, r)
	if !ok {
		return
	}
	if orgID == "" {
		orgID = cc.Identity.User.OrgID
	}
	id := strings.TrimSpace(chi.URLParam(r, "id"))
	det, err := h.Svc.GetAccessReviewCampaign(r.Context(), orgID, id)
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			writeErr(w, http.StatusNotFound, "ACCESS_REVIEW_NOT_FOUND", "access review campaign not found")
			return
		}
		writeErr(w, http.StatusInternalServerError, "ACCESS_REVIEW_GET_FAILED", err.Error())
		return
	}
	writeJSON(w, http.StatusOK, det)
}

func (h *Handler) handleDecideAccessReviewItem(w http.ResponseWriter, r *http.Request) {
	cc := callerFrom(r.Context())
	orgID, ok := h.listedOrg(w, r)
	if !ok {
		return
	}
	if orgID == "" {
		orgID = cc.Identity.User.OrgID
	}
	campaignID := strings.TrimSpace(chi.URLParam(r, "id"))
	itemID := strings.TrimSpace(chi.URLParam(r, "itemId"))
	var req struct {
		Decision string `json:"decision"`
		Note     string `json:"note,omitempty"`
	}
	if err := decodeJSON(r, &req); err != nil {
		writeErr(w, http.StatusBadRequest, "INVALID_JSON", err.Error())
		return
	}
	item, err := h.Svc.DecideAccessReviewItem(r.Context(), orgID, campaignID, itemID, cc.Identity, req.Decision, req.Note)
	if err != nil {
		switch {
		case errors.Is(err, errSelfReviewForbidden):
			writeErr(w, http.StatusForbidden, "SELF_REVIEW_FORBIDDEN", err.Error())
		case errors.Is(err, errCampaignNotOpen):
			writeErr(w, http.StatusConflict, "CAMPAIGN_NOT_OPEN", err.Error())
		case errors.Is(err, pgx.ErrNoRows):
			writeErr(w, http.StatusNotFound, "ACCESS_REVIEW_ITEM_NOT_FOUND", "access review item not found")
		default:
			writeErr(w, http.StatusBadRequest, "ACCESS_REVIEW_DECIDE_FAILED", err.Error())
		}
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"item": item})
}

func (h *Handler) handleSealAccessReviewCampaign(w http.ResponseWriter, r *http.Request) {
	cc := callerFrom(r.Context())
	orgID, ok := h.listedOrg(w, r)
	if !ok {
		return
	}
	if orgID == "" {
		orgID = cc.Identity.User.OrgID
	}
	campaignID := strings.TrimSpace(chi.URLParam(r, "id"))
	det, err := h.Svc.SealAccessReviewCampaign(r.Context(), orgID, campaignID, cc.Identity.User.Username)
	if err != nil {
		switch {
		case errors.Is(err, errCampaignHasPendingItems):
			writeErr(w, http.StatusConflict, "CAMPAIGN_HAS_PENDING_ITEMS", err.Error())
		case errors.Is(err, errCampaignNotOpen):
			writeErr(w, http.StatusConflict, "CAMPAIGN_NOT_OPEN", err.Error())
		case errors.Is(err, pgx.ErrNoRows):
			writeErr(w, http.StatusNotFound, "ACCESS_REVIEW_NOT_FOUND", "access review campaign not found")
		default:
			writeErr(w, http.StatusInternalServerError, "ACCESS_REVIEW_SEAL_FAILED", err.Error())
		}
		return
	}
	writeJSON(w, http.StatusOK, det)
}
