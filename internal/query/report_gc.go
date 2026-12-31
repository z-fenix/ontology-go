package query

import (
	"context"
	"fmt"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/acme/ontology/internal/tenant"
)

// DefaultOrphanReportGracePeriod is the minimum age an unreferenced S3 object under reports/
// must reach before background garbage collection deletes it, protecting in-flight renders.
const DefaultOrphanReportGracePeriod = 2 * time.Hour

// ReportObjectStore lists and deletes objects stored under the reports/ prefix in S3-compatible storage.
type ReportObjectStore interface {
	EachObjectWithMeta(ctx context.Context, prefix string, fn func(key string, size int64, lastModified time.Time)) error
	DeleteObject(ctx context.Context, key string) error
}

// ReportRefLookup returns the full set of active report S3 keys referenced in PostgreSQL across all organizations.
type ReportRefLookup func(ctx context.Context) (map[string]bool, error)

// SweepOrphanReportObjects removes S3 objects under reports/ that are older than gracePeriod and
// unreferenced by any row in query.live_report_snapshot across all organizations.
// If listing objects or querying PostgreSQL fails for any organization, zero objects are deleted.
func SweepOrphanReportObjects(
	ctx context.Context,
	blobs ReportObjectStore,
	pool *pgxpool.Pool,
	now time.Time,
	gracePeriod time.Duration,
	maxDeletes int,
) (int, error) {
	if blobs == nil || pool == nil {
		return 0, nil
	}
	return sweepOrphanReportObjectsWithLookup(ctx, blobs, func(ctx context.Context) (map[string]bool, error) {
		return loadReferencedReportKeys(ctx, pool)
	}, now, gracePeriod, maxDeletes)
}

func sweepOrphanReportObjectsWithLookup(
	ctx context.Context,
	blobs ReportObjectStore,
	lookup ReportRefLookup,
	now time.Time,
	gracePeriod time.Duration,
	maxDeletes int,
) (int, error) {
	if blobs == nil || lookup == nil {
		return 0, nil
	}
	if now.IsZero() {
		now = time.Now().UTC()
	}
	if gracePeriod <= 0 {
		gracePeriod = DefaultOrphanReportGracePeriod
	}
	if maxDeletes <= 0 {
		maxDeletes = 200
	}

	var candidates []string
	if err := blobs.EachObjectWithMeta(ctx, "reports/", func(key string, _ int64, lastModified time.Time) {
		if strings.TrimSpace(key) == "" || lastModified.IsZero() {
			return
		}
		if now.Sub(lastModified) >= gracePeriod {
			candidates = append(candidates, key)
		}
	}); err != nil {
		return 0, fmt.Errorf("list report objects: %w", err)
	}
	if len(candidates) == 0 {
		return 0, nil
	}

	referenced, err := lookup(ctx)
	if err != nil {
		return 0, fmt.Errorf("load referenced report keys: %w", err)
	}

	deleted := 0
	for _, key := range candidates {
		if deleted >= maxDeletes {
			break
		}
		norm := strings.TrimLeft(key, "/")
		if referenced[key] || referenced[norm] {
			continue
		}
		if err := blobs.DeleteObject(ctx, key); err != nil {
			return deleted, fmt.Errorf("delete orphan report object %q: %w", key, err)
		}
		deleted++
	}
	return deleted, nil
}

func loadReferencedReportKeys(ctx context.Context, pool *pgxpool.Pool) (map[string]bool, error) {
	var hasSnapTable bool
	if err := pool.QueryRow(ctx, `SELECT to_regclass('query.live_report_snapshot') IS NOT NULL`).Scan(&hasSnapTable); err != nil {
		return nil, err
	}
	if !hasSnapTable {
		return map[string]bool{}, nil
	}
	orgRows, err := pool.Query(ctx, `SELECT id FROM iam.organization UNION SELECT $1 ORDER BY 1`, tenant.DefaultOrgID)
	if err != nil {
		return nil, err
	}
	orgs, err := pgx.CollectRows(orgRows, pgx.RowTo[string])
	if err != nil {
		return nil, err
	}

	refs := map[string]bool{}
	for _, org := range orgs {
		if err := tenant.WithReadTx(tenant.WithOrg(ctx, org), pool, func(tx pgx.Tx) error {
			rows, err := tx.Query(ctx, `
SELECT s3_key FROM query.live_report_snapshot
WHERE org_id = $1 AND s3_key <> ''`, org)
			if err != nil {
				return err
			}
			keys, err := pgx.CollectRows(rows, pgx.RowTo[string])
			if err != nil {
				return err
			}
			for _, k := range keys {
				refs[k] = true
				refs[strings.TrimLeft(k, "/")] = true
			}
			return nil
		}); err != nil {
			return nil, fmt.Errorf("org %s: %w", org, err)
		}
	}
	return refs, nil
}
