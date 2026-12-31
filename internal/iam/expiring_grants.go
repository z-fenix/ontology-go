package iam

import (
	"context"
	"fmt"
	"net/http"
	"strings"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/jackc/pgx/v5"

	"github.com/acme/ontology/internal/tenant"
)

// ExpiringGrantSweepResult summarizes one sweep of expired IAM grants across all grant tables.
type ExpiringGrantSweepResult struct {
	SweptAt                  time.Time `json:"sweptAt"`
	GroupMembersRevoked      int       `json:"groupMembersRevoked"`
	RolesRevoked             int       `json:"rolesRevoked"`
	MarkingsRevoked          int       `json:"markingsRevoked"`
	DeclassifyGrantsRevoked  int       `json:"declassifyGrantsRevoked"`
	CipherRevoked            int       `json:"cipherLicensesRevoked"`
	PurposesRevoked          int       `json:"purposeGrantsRevoked"`
	EmergencySessionsExpired int       `json:"emergencySessionsExpired"`
	TotalRevoked             int       `json:"totalRevoked"`
}

// AddGroupMemberWithExpiry adds or updates a single user's membership in a group with an optional expiration time.
func (s *PGStore) AddGroupMemberWithExpiry(ctx context.Context, groupID, userID string, expiresAt *time.Time) error {
	_, err := s.Pool.Exec(ctx, `
INSERT INTO iam.user_group (user_id, group_id, expires_at)
VALUES ($1, $2, $3)
ON CONFLICT (user_id, group_id) DO UPDATE SET expires_at = EXCLUDED.expires_at`,
		userID, groupID, expiresAt)
	return err
}

// SweepExpiredGrants atomically revokes expired group memberships, role assignments, CBAC marking
// assignments, and cipher licenses, refreshes OpenFGA authorization tuples, and writes immutable
// audit log entries for every revoked grant.
func (s *Service) SweepExpiredGrants(ctx context.Context, orgFilter string) (*ExpiringGrantSweepResult, error) {
	now := time.Now().UTC()
	out := &ExpiringGrantSweepResult{SweptAt: now}
	pg, ok := s.Store.(*PGStore)
	if !ok || pg.Pool == nil {
		return out, nil
	}

	type revokedRecord struct {
		orgID      string
		kind       string
		targetType string
		targetID   string
		meta       map[string]any
	}
	var revoked []revokedRecord

	// 1. Expired group memberships
	if rows, err := pg.Pool.Query(ctx, `
DELETE FROM iam.user_group ug
USING iam."group" g
WHERE ug.group_id = g.id
  AND ug.expires_at IS NOT NULL AND ug.expires_at <= $1
  AND ($2 = '' OR g.org_id = $2)
RETURNING g.org_id, ug.group_id, g.name, ug.user_id, ug.expires_at`, now, orgFilter); err == nil {
		for rows.Next() {
			var orgID, groupID, groupName, userID string
			var exp time.Time
			if rows.Scan(&orgID, &groupID, &groupName, &userID, &exp) == nil {
				out.GroupMembersRevoked++
				revoked = append(revoked, revokedRecord{
					orgID: orgID, kind: "GROUP_MEMBER", targetType: "group", targetID: groupID,
					meta: map[string]any{"grantKind": "GROUP_MEMBER", "groupName": groupName, "userId": userID, "expiredAt": exp.Format(time.RFC3339)},
				})
			}
		}
		rows.Close()
	} else {
		return nil, fmt.Errorf("sweep expired user_group: %w", err)
	}

	// 2. Expired role assignments
	if rows, err := pg.Pool.Query(ctx, `
DELETE FROM iam.role_assignment ra
USING iam.role r
WHERE ra.role_id = r.id
  AND ra.expires_at IS NOT NULL AND ra.expires_at <= $1
  AND ($2 = '' OR r.org_id = $2)
RETURNING r.org_id, ra.role_id, r.name, ra.subject_type, ra.subject_id, ra.expires_at`, now, orgFilter); err == nil {
		for rows.Next() {
			var orgID, roleID, roleName, subType, subID string
			var exp time.Time
			if rows.Scan(&orgID, &roleID, &roleName, &subType, &subID, &exp) == nil {
				out.RolesRevoked++
				revoked = append(revoked, revokedRecord{
					orgID: orgID, kind: "ROLE_ASSIGNMENT", targetType: "role", targetID: roleID,
					meta: map[string]any{"grantKind": "ROLE_ASSIGNMENT", "roleName": roleName, "subject": subType + ":" + subID, "expiredAt": exp.Format(time.RFC3339)},
				})
			}
		}
		rows.Close()
	} else {
		return nil, fmt.Errorf("sweep expired role_assignment: %w", err)
	}

	// 3. Expired CBAC principal markings
	if rows, err := pg.Pool.Query(ctx, `
DELETE FROM iam.principal_marking
WHERE expires_at IS NOT NULL AND expires_at <= $1
  AND ($2 = '' OR org_id = $2)
RETURNING org_id, marking_id, subject_type, subject_id, expires_at`, now, orgFilter); err == nil {
		for rows.Next() {
			var orgID, markingID, subType, subID string
			var exp time.Time
			if rows.Scan(&orgID, &markingID, &subType, &subID, &exp) == nil {
				out.MarkingsRevoked++
				revoked = append(revoked, revokedRecord{
					orgID: orgID, kind: "PRINCIPAL_MARKING", targetType: "marking", targetID: markingID,
					meta: map[string]any{"grantKind": "PRINCIPAL_MARKING", "subject": subType + ":" + subID, "expiredAt": exp.Format(time.RFC3339)},
				})
			}
		}
		rows.Close()
	} else {
		return nil, fmt.Errorf("sweep expired principal_marking: %w", err)
	}

	// 4. Expired cipher licenses (tenant-scoped via FORCE RLS when orgFilter is set, or owner sweep when global)
	cipherSweep := func(sweepOrg string) error {
		txCtx := tenant.WithStrictRLS(tenant.WithOrg(ctx, sweepOrg), sweepOrg != "")
		return tenant.WithTx(txCtx, pg.Pool, func(tx pgx.Tx) error {
			rows, qerr := tx.Query(ctx, `
DELETE FROM iam.cipher_license
WHERE expires_at IS NOT NULL AND expires_at <= $1
  AND ($2 = '' OR org_id = $2)
RETURNING org_id, id, ontology, channel, principal_kind, principal_id, expires_at`, now, sweepOrg)
			if qerr != nil {
				return qerr
			}
			defer rows.Close()
			for rows.Next() {
				var orgID, id, ont, channel, pKind, pID string
				var exp time.Time
				if rows.Scan(&orgID, &id, &ont, &channel, &pKind, &pID, &exp) == nil {
					out.CipherRevoked++
					revoked = append(revoked, revokedRecord{
						orgID: orgID, kind: "CIPHER_LICENSE", targetType: "cipher_license", targetID: id,
						meta: map[string]any{"grantKind": "CIPHER_LICENSE", "ontology": ont, "channel": channel, "principal": pKind + ":" + pID, "expiredAt": exp.Format(time.RFC3339)},
					})
				}
			}
			return rows.Err()
		})
	}
	if err := cipherSweep(orgFilter); err != nil {
		return nil, fmt.Errorf("sweep expired cipher_license: %w", err)
	}

	// 5. Expired PBAC purpose grants
	purposeSweep := func(sweepOrg string) error {
		txCtx := tenant.WithStrictRLS(tenant.WithOrg(ctx, sweepOrg), sweepOrg != "")
		return tenant.WithTx(txCtx, pg.Pool, func(tx pgx.Tx) error {
			rows, qerr := tx.Query(ctx, `
DELETE FROM iam.purpose_grant
WHERE expires_at IS NOT NULL AND expires_at <= $1
  AND ($2 = '' OR org_id = $2)
RETURNING org_id, id, purpose_code, subject_type, subject_id, expires_at`, now, sweepOrg)
			if qerr != nil {
				return qerr
			}
			defer rows.Close()
			for rows.Next() {
				var orgID, id, code, st, sid string
				var exp time.Time
				if rows.Scan(&orgID, &id, &code, &st, &sid, &exp) == nil {
					out.PurposesRevoked++
					revoked = append(revoked, revokedRecord{
						orgID: orgID, kind: "PURPOSE_GRANT", targetType: "purpose_grant", targetID: id,
						meta: map[string]any{"grantKind": "PURPOSE_GRANT", "purposeCode": code, "subject": st + ":" + sid, "expiredAt": exp.Format(time.RFC3339)},
					})
				}
			}
			return rows.Err()
		})
	}
	if err := purposeSweep(orgFilter); err != nil {
		return nil, fmt.Errorf("sweep expired purpose_grant: %w", err)
	}

	// 6. Expired marking declassification grants
	declassifySweep := func(sweepOrg string) error {
		txCtx := tenant.WithStrictRLS(tenant.WithOrg(ctx, sweepOrg), sweepOrg != "")
		return tenant.WithTx(txCtx, pg.Pool, func(tx pgx.Tx) error {
			var exists bool
			if err := tx.QueryRow(ctx, `SELECT to_regclass('iam.marking_declassify_grant') IS NOT NULL`).Scan(&exists); err != nil || !exists {
				return err
			}
			rows, qerr := tx.Query(ctx, `
DELETE FROM iam.marking_declassify_grant
WHERE expires_at IS NOT NULL AND expires_at <= $1
  AND ($2 = '' OR org_id = $2)
RETURNING org_id, id, marking_id, subject_type, subject_id, expires_at`, now, sweepOrg)
			if qerr != nil {
				return qerr
			}
			defer rows.Close()
			for rows.Next() {
				var orgID, id, markingID, st, sid string
				var exp time.Time
				if rows.Scan(&orgID, &id, &markingID, &st, &sid, &exp) == nil {
					out.DeclassifyGrantsRevoked++
					revoked = append(revoked, revokedRecord{
						orgID: orgID, kind: "DECLASSIFY_GRANT", targetType: "marking_declassify_grant", targetID: id,
						meta: map[string]any{"grantKind": "DECLASSIFY_GRANT", "markingId": markingID, "subject": st + ":" + sid, "expiredAt": exp.Format(time.RFC3339)},
					})
				}
			}
			return rows.Err()
		})
	}
	if err := declassifySweep(orgFilter); err != nil {
		return nil, fmt.Errorf("sweep expired marking_declassify_grant: %w", err)
	}

	// 7. Expired Break-Glass emergency access sessions (second-level auto-revocation + OpenFGA refresh)
	expiredEmg, err := s.emergencyStore().ExpireDueEmergencySessions(ctx, orgFilter, now)
	if err != nil {
		return nil, fmt.Errorf("sweep expired emergency_access_session: %w", err)
	}
	for _, emg := range expiredEmg {
		out.EmergencySessionsExpired++
		revoked = append(revoked, revokedRecord{
			orgID: emg.OrgID, kind: "EMERGENCY_ACCESS", targetType: "emergency_access_session", targetID: emg.ID,
			meta: map[string]any{"grantKind": "EMERGENCY_ACCESS", "responder": emg.ResponderUsername, "incidentTicket": emg.IncidentTicket, "expiredAt": emg.ExpiresAt.Format(time.RFC3339)},
		})
	}

	out.TotalRevoked = out.GroupMembersRevoked + out.RolesRevoked + out.MarkingsRevoked + out.DeclassifyGrantsRevoked + out.CipherRevoked + out.PurposesRevoked + out.EmergencySessionsExpired
	if out.TotalRevoked > 0 {
		s.updateOpenFGA(ctx)
		s.notifyIAM(ctx, "expired_grants_revoked")
		for _, rec := range revoked {
			s.audit(ctx, rec.orgID, "system:expiry_sweeper", "grant.expired_revoked", rec.targetType, rec.targetID, "SUCCESS", "", "iam-expiry-sweeper", rec.meta)
		}
	}
	return out, nil
}

// StartExpiringGrantsSweeper periodically sweeps expired grants in the background.
func (s *Service) StartExpiringGrantsSweeper(ctx context.Context, interval time.Duration) {
	if interval <= 0 {
		interval = 30 * time.Second
	}
	t := time.NewTicker(interval)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
			_, _ = s.SweepExpiredGrants(ctx, "")
		}
	}
}

func (h *Handler) handleAddGroupMember(w http.ResponseWriter, r *http.Request) {
	cc := callerFrom(r.Context())
	groupID := strings.TrimSpace(chi.URLParam(r, "id"))
	g, err := h.Svc.Store.GetGroup(r.Context(), groupID)
	if err != nil {
		writeErr(w, http.StatusNotFound, "GROUP_NOT_FOUND", "group not found")
		return
	}
	if !requireOrg(w, cc, g.OrgID) {
		return
	}
	var req struct {
		UserID    string     `json:"userId"`
		ExpiresAt *time.Time `json:"expiresAt,omitempty"`
	}
	if err := decodeJSON(r, &req); err != nil {
		writeErr(w, http.StatusBadRequest, "INVALID_JSON", err.Error())
		return
	}
	uid := strings.TrimSpace(req.UserID)
	if uid == "" {
		writeErr(w, http.StatusBadRequest, "INVALID_USER_ID", "userId is required")
		return
	}
	if !h.administeredSubject(w, r, "user", uid) {
		return
	}
	pg, ok := h.Svc.Store.(*PGStore)
	if !ok {
		members, _ := h.Svc.Store.ListGroupMembers(r.Context(), groupID)
		ids := make([]string, 0, len(members)+1)
		for _, m := range members {
			ids = append(ids, m.ID)
		}
		ids = append(ids, uid)
		if err := h.Svc.Store.SetGroupMembers(r.Context(), groupID, ids); err != nil {
			writeErr(w, http.StatusInternalServerError, "STORE_ERROR", err.Error())
			return
		}
	} else if err := pg.AddGroupMemberWithExpiry(r.Context(), groupID, uid, req.ExpiresAt); err != nil {
		writeErr(w, http.StatusInternalServerError, "STORE_ERROR", err.Error())
		return
	}
	h.Svc.updateOpenFGA(r.Context())
	h.Svc.audit(r.Context(), g.OrgID, cc.Identity.User.Username, "group.member_add", "group", groupID, "SUCCESS", clientIP(r), r.UserAgent(), map[string]any{
		"userId":    uid,
		"expiresAt": req.ExpiresAt,
	})
	writeJSON(w, http.StatusOK, map[string]any{
		"status":    "ADDED",
		"groupId":   groupID,
		"userId":    uid,
		"expiresAt": req.ExpiresAt,
	})
}

func (h *Handler) handleSweepExpiredGrants(w http.ResponseWriter, r *http.Request) {
	orgID, ok := h.listedOrg(w, r)
	if !ok {
		return
	}
	res, err := h.Svc.SweepExpiredGrants(r.Context(), orgID)
	if err != nil {
		writeErr(w, http.StatusInternalServerError, "SWEEP_FAILED", err.Error())
		return
	}
	writeJSON(w, http.StatusOK, res)
}
