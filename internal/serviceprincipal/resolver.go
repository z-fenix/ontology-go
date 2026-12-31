// Package serviceprincipal resolves the IAM service accounts that the platform reads as on behalf of an ontology.
package serviceprincipal

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/acme/ontology/internal/authz"
	"github.com/acme/ontology/internal/tenant"
)

// Profile captures the live IAM authorization state of one ACTIVE SERVICE principal.
type Profile struct {
	ID         string
	Username   string
	OrgID      string
	Email      string
	Department string
	Groups     []string
	Roles      []string
	Clearance  string
	Markings   []string
	Purposes   []string
	Attributes map[string]any
}

// HasPurpose reports whether p holds an active unexpired grant for code.
func (p *Profile) HasPurpose(code string) bool {
	if p == nil || strings.TrimSpace(code) == "" {
		return false
	}
	return slices.Contains(p.Purposes, strings.TrimSpace(code))
}

// Resolver returns the service accounts that ontologies read as, or ErrNotActive or ErrNotGranted if they may not.
type Resolver interface {
	ResolveGranted(ctx context.Context, ontology, principalID string) (*Profile, error)
}

// PGResolver queries live iam.* PostgreSQL tables under strict PG 19 RLS.
type PGResolver struct {
	Pool *pgxpool.Pool
}

// NewPGResolver builds a PostgreSQL-backed Resolver.
func NewPGResolver(pool *pgxpool.Pool) *PGResolver {
	if pool == nil {
		return nil
	}
	return &PGResolver{Pool: pool}
}

func sensitivityRank(s string) int {
	switch strings.ToUpper(strings.TrimSpace(s)) {
	case "PUBLIC":
		return 0
	case "INTERNAL":
		return 1
	case "CONFIDENTIAL":
		return 2
	case "RESTRICTED":
		return 3
	default:
		return -1
	}
}

// resolveActive resolves live groups, roles, clearance, markings, and attributes
// for an ACTIVE SERVICE principal in the caller's organization. It returns nil if there is none.
func (r *PGResolver) resolveActive(ctx context.Context, principalID string) (*Profile, error) {
	if r == nil || r.Pool == nil {
		return nil, nil
	}
	pid := strings.TrimSpace(principalID)
	if pid == "" {
		return nil, nil
	}
	orgID := tenant.OrgFrom(ctx)
	var prof *Profile
	err := tenant.WithReadTx(ctx, r.Pool, func(tx pgx.Tx) error {
		var id, username, email, clearance, primaryGroupID string
		var attrsRaw []byte
		err := tx.QueryRow(ctx, `
SELECT id, username, email, clearance, COALESCE(primary_group_id, ''), attributes
FROM iam."user"
WHERE org_id = $1 AND kind = 'SERVICE' AND status = 'ACTIVE' AND (username = $2 OR id = $2)
LIMIT 1`, orgID, pid).Scan(&id, &username, &email, &clearance, &primaryGroupID, &attrsRaw)
		if err == pgx.ErrNoRows {
			return nil
		}
		if err != nil {
			return err
		}

		groupIDs := map[string]bool{}
		groupNames := map[string]bool{}
		effClearance := strings.ToUpper(strings.TrimSpace(clearance))
		grows, err := tx.Query(ctx, `
SELECT g.id, g.name, g.clearance
FROM iam."group" g
LEFT JOIN iam.user_group ug ON ug.group_id = g.id AND ug.user_id = $2
WHERE g.org_id = $1 AND (ug.user_id IS NOT NULL OR g.id = $3)`, orgID, id, primaryGroupID)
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
    OR (ra.subject_type = 'group' AND ra.subject_id = ANY($3)))`, orgID, id, gIDList)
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
    OR (pm.subject_type = 'group' AND pm.subject_id = ANY($3)))`, orgID, id, gIDList)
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

		purposeSet := map[string]bool{}
		prows, err := tx.Query(ctx, `
SELECT DISTINCT pg.purpose_code
FROM iam.purpose_grant pg
JOIN iam.access_purpose ap ON ap.org_id = pg.org_id AND ap.code = pg.purpose_code
WHERE pg.org_id = $1
  AND ap.status = 'ACTIVE'
  AND (pg.expires_at IS NULL OR pg.expires_at > now())
  AND ((pg.subject_type = 'user' AND (pg.subject_id = $2 OR pg.subject_id = $3))
    OR (pg.subject_type = 'group' AND pg.subject_id = ANY($4)))`, orgID, id, username, gIDList)
		if err == nil {
			for prows.Next() {
				var pc string
				if prows.Scan(&pc) == nil && strings.TrimSpace(pc) != "" {
					purposeSet[strings.TrimSpace(pc)] = true
				}
			}
			prows.Close()
		}

		attrs := map[string]any{}
		if len(attrsRaw) > 0 {
			_ = json.Unmarshal(attrsRaw, &attrs)
		}
		dept, _ := attrs["department"].(string)

		prof = &Profile{
			ID:         id,
			Username:   username,
			OrgID:      orgID,
			Email:      email,
			Department: dept,
			Groups:     sortedKeys(groupNames),
			Roles:      sortedKeys(roleSet),
			Clearance:  effClearance,
			Markings:   authz.NormalizeMarkings(sortedKeys(markingSet)),
			Purposes:   sortedKeys(purposeSet),
			Attributes: attrs,
		}
		return nil
	})
	return prof, err
}

// Reasons why an ontology may not read as a service account.
var (
	ErrNotActive  = errors.New("there is no active service account of that name")
	ErrNotGranted = errors.New("the service account is not granted to the ontology")
)

// ResolveGranted returns the live rights of an account that ontology reads as: an administrator must have granted it.
func (r *PGResolver) ResolveGranted(ctx context.Context, ontology, principalID string) (*Profile, error) {
	prof, err := r.resolveActive(ctx, principalID)
	if err != nil {
		return nil, err
	}
	if prof == nil {
		return nil, fmt.Errorf("%w: %q", ErrNotActive, principalID)
	}
	var granted bool
	err = tenant.WithReadTx(ctx, r.Pool, func(tx pgx.Tx) error {
		return tx.QueryRow(ctx, `
SELECT EXISTS (SELECT 1 FROM iam.service_principal_grant WHERE org_id = $1 AND ontology = $2 AND principal_id = $3)`,
			prof.OrgID, ontology, prof.ID).Scan(&granted)
	})
	if err != nil {
		return nil, err
	}
	if !granted {
		return nil, fmt.Errorf("%w: %q", ErrNotGranted, principalID)
	}
	return prof, nil
}

// Ungranted returns those of the service accounts, given by ID or username, that are not granted to ontology.
func (r *PGResolver) Ungranted(ctx context.Context, ontology string, principalIDs []string) ([]string, error) {
	granted := map[string]bool{}
	err := tenant.WithReadTx(ctx, r.Pool, func(tx pgx.Tx) error {
		rows, err := tx.Query(ctx, `
SELECT u.id, u.username
FROM iam.service_principal_grant g
JOIN iam."user" u ON u.id = g.principal_id AND u.org_id = g.org_id
WHERE g.org_id = $1 AND g.ontology = $2 AND (u.id = ANY($3) OR u.username = ANY($3))`, tenant.OrgFrom(ctx), ontology, principalIDs)
		if err != nil {
			return err
		}
		var id, username string
		_, err = pgx.ForEachRow(rows, []any{&id, &username}, func() error {
			granted[id], granted[username] = true, true
			return nil
		})
		return err
	})
	if err != nil {
		return nil, err
	}
	var out []string
	for _, id := range principalIDs {
		if !granted[id] && !slices.Contains(out, id) {
			out = append(out, id)
		}
	}
	slices.Sort(out)
	return out, nil
}

func sortedKeys(m map[string]bool) []string {
	out := make([]string, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	slices.Sort(out)
	return out
}
