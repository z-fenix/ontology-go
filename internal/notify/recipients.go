package notify

import (
	"context"
	"strings"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/acme/ontology/internal/tenant"
)

// RecipientResolver expands IAM groups, user IDs/usernames, and email addresses within the active tenant.
type RecipientResolver interface {
	Resolve(ctx context.Context, users, groups, emails []string, excludeUserID string) ([]ResolvedRecipient, error)
}

// StaticRecipientResolver is an in-memory RecipientResolver for deterministic unit tests.
type StaticRecipientResolver struct {
	UsersByGroup map[string][]ResolvedRecipient
	UsersByID    map[string]ResolvedRecipient
	UsersByEmail map[string]ResolvedRecipient
}

func (s *StaticRecipientResolver) Resolve(_ context.Context, users, groups, emails []string, excludeUserID string) ([]ResolvedRecipient, error) {
	exclude := strings.TrimSpace(excludeUserID)
	seenUser := map[string]bool{}
	seenEmail := map[string]bool{}
	var out []ResolvedRecipient

	addUser := func(r ResolvedRecipient) {
		uid := strings.TrimSpace(r.UserID)
		em := strings.ToLower(strings.TrimSpace(r.Email))
		if uid != "" {
			if exclude != "" && strings.EqualFold(uid, exclude) {
				return
			}
			if seenUser[uid] {
				return
			}
			seenUser[uid] = true
			if em != "" {
				seenEmail[em] = true
			}
			out = append(out, ResolvedRecipient{UserID: uid, Email: strings.TrimSpace(r.Email), DisplayName: r.DisplayName})
			return
		}
		if em != "" && !seenEmail[em] {
			seenEmail[em] = true
			out = append(out, ResolvedRecipient{Email: strings.TrimSpace(r.Email)})
		}
	}

	for _, g := range groups {
		for _, r := range s.UsersByGroup[strings.TrimSpace(g)] {
			addUser(r)
		}
	}
	for _, u := range users {
		u = strings.TrimSpace(u)
		if u == "" {
			continue
		}
		if r, ok := s.UsersByID[u]; ok {
			addUser(r)
		} else {
			addUser(ResolvedRecipient{UserID: u})
		}
	}
	for _, e := range emails {
		em := strings.ToLower(strings.TrimSpace(e))
		if em == "" {
			continue
		}
		if r, ok := s.UsersByEmail[em]; ok {
			addUser(r)
		} else {
			addUser(ResolvedRecipient{Email: strings.TrimSpace(e)})
		}
	}
	return out, nil
}

// PGIAMRecipientResolver expands active IAM users and groups from PostgreSQL (`iam.user`, `iam.group`, `iam.user_group`).
type PGIAMRecipientResolver struct {
	Pool *pgxpool.Pool
}

// NewPGIAMRecipientResolver creates a PostgreSQL-backed IAM recipient resolver.
func NewPGIAMRecipientResolver(pool *pgxpool.Pool) *PGIAMRecipientResolver {
	return &PGIAMRecipientResolver{Pool: pool}
}

func (r *PGIAMRecipientResolver) Resolve(ctx context.Context, users, groups, emails []string, excludeUserID string) ([]ResolvedRecipient, error) {
	orgID := tenant.OrgFrom(ctx)
	exclude := strings.TrimSpace(excludeUserID)
	seenUser := map[string]bool{}
	seenEmail := map[string]bool{}
	var out []ResolvedRecipient

	addResolved := func(rec ResolvedRecipient) {
		uid := strings.TrimSpace(rec.UserID)
		em := strings.ToLower(strings.TrimSpace(rec.Email))
		if uid != "" {
			if exclude != "" && strings.EqualFold(uid, exclude) {
				return
			}
			if seenUser[uid] {
				return
			}
			seenUser[uid] = true
			if em != "" {
				seenEmail[em] = true
			}
			out = append(out, ResolvedRecipient{
				UserID:      uid,
				Email:       strings.TrimSpace(rec.Email),
				DisplayName: strings.TrimSpace(rec.DisplayName),
			})
			return
		}
		if em != "" && !seenEmail[em] {
			seenEmail[em] = true
			out = append(out, ResolvedRecipient{Email: strings.TrimSpace(rec.Email)})
		}
	}

	if r.Pool == nil {
		for _, u := range users {
			addResolved(ResolvedRecipient{UserID: u})
		}
		for _, e := range emails {
			addResolved(ResolvedRecipient{Email: e})
		}
		return out, nil
	}

	tx, err := r.Pool.Begin(ctx)
	if err != nil {
		return nil, err
	}
	defer func() { _ = tx.Rollback(ctx) }()
	if err := tenant.ApplyTx(ctx, tx); err != nil {
		return nil, err
	}

	// 1. Expand IAM group names (and primary_group_id) into active members of this tenant.
	cleanGroups := cleanStrings(groups)
	if len(cleanGroups) > 0 {
		rows, err := tx.Query(ctx, `
SELECT DISTINCT u.username, u.email, u.display_name
FROM iam.user u
JOIN iam.group g ON g.org_id = u.org_id
LEFT JOIN iam.user_group ug ON ug.user_id = u.id AND ug.group_id = g.id
WHERE u.org_id = $1
  AND u.status = 'ACTIVE'
  AND g.name = ANY($2)
  AND (ug.user_id IS NOT NULL OR u.primary_group_id = g.id)
ORDER BY u.username`, orgID, cleanGroups)
		if err != nil {
			return nil, err
		}
		for rows.Next() {
			var username, email, displayName string
			if err := rows.Scan(&username, &email, &displayName); err != nil {
				rows.Close()
				return nil, err
			}
			addResolved(ResolvedRecipient{UserID: username, Email: email, DisplayName: displayName})
		}
		rows.Close()
		if err := rows.Err(); err != nil {
			return nil, err
		}
	}

	// 2. Resolve explicit usernames / user IDs (also enriching email for SMTP delivery).
	cleanUsers := cleanStrings(users)
	if len(cleanUsers) > 0 {
		rows, err := tx.Query(ctx, `
SELECT username, id, email, display_name
FROM iam.user
WHERE org_id = $1
  AND status = 'ACTIVE'
  AND (username = ANY($2) OR id = ANY($2))`, orgID, cleanUsers)
		if err != nil {
			return nil, err
		}
		matchedInput := map[string]bool{}
		for rows.Next() {
			var username, id, email, displayName string
			if err := rows.Scan(&username, &id, &email, &displayName); err != nil {
				rows.Close()
				return nil, err
			}
			matchedInput[username] = true
			matchedInput[id] = true
			addResolved(ResolvedRecipient{UserID: username, Email: email, DisplayName: displayName})
		}
		rows.Close()
		if err := rows.Err(); err != nil {
			return nil, err
		}
		// Keep direct non-IAM actor identifiers (e.g. external OIDC sub) eligible for in-app inbox.
		for _, u := range cleanUsers {
			if !matchedInput[u] {
				addResolved(ResolvedRecipient{UserID: u})
			}
		}
	}

	// 3. Resolve email targets (reverse-lookup local IAM user if present, otherwise keep external email).
	cleanEmails := cleanStrings(emails)
	if len(cleanEmails) > 0 {
		lowerEmails := make([]string, len(cleanEmails))
		for i, e := range cleanEmails {
			lowerEmails[i] = strings.ToLower(e)
		}
		rows, err := tx.Query(ctx, `
SELECT username, email, display_name
FROM iam.user
WHERE org_id = $1
  AND status = 'ACTIVE'
  AND lower(email) = ANY($2)`, orgID, lowerEmails)
		if err != nil {
			return nil, err
		}
		matchedEmails := map[string]bool{}
		for rows.Next() {
			var username, email, displayName string
			if err := rows.Scan(&username, &email, &displayName); err != nil {
				rows.Close()
				return nil, err
			}
			matchedEmails[strings.ToLower(strings.TrimSpace(email))] = true
			addResolved(ResolvedRecipient{UserID: username, Email: email, DisplayName: displayName})
		}
		rows.Close()
		if err := rows.Err(); err != nil {
			return nil, err
		}
		for _, raw := range cleanEmails {
			if !matchedEmails[strings.ToLower(raw)] {
				addResolved(ResolvedRecipient{Email: raw})
			}
		}
	}

	return out, nil
}

func cleanStrings(in []string) []string {
	seen := map[string]bool{}
	var out []string
	for _, s := range in {
		t := strings.TrimSpace(s)
		if t == "" || seen[t] {
			continue
		}
		seen[t] = true
		out = append(out, t)
	}
	return out
}
