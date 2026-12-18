package automate

import (
	"context"
	"log/slog"
	"sync"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/acme/ontology/internal/tenant"
)

// Scope is an ontology as one organization sees it: its own, or one that is shared with everybody.
type Scope struct {
	Org      string
	Ontology string
}

// Scopes returns where background work is due: every ontology of names for the default organization, and for
// every other active organization those of names that it has an active version of. Together with an error it
// returns the scopes found so far, the default organization's at least.
func Scopes(ctx context.Context, pool *pgxpool.Pool, names []string) ([]Scope, error) {
	var out []Scope
	for _, name := range names {
		out = append(out, Scope{Org: tenant.DefaultOrgID, Ontology: name})
	}
	rows, err := pool.Query(ctx, `SELECT id FROM iam.organization WHERE status = 'ACTIVE' AND id <> $1 ORDER BY id`, tenant.DefaultOrgID)
	if err != nil {
		return out, err
	}
	orgs, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		return out, err
	}
	for _, org := range orgs {
		err := tenant.WithReadTx(tenant.WithOrg(ctx, org), pool, func(tx pgx.Tx) error {
			rows, err := tx.Query(ctx, `
SELECT DISTINCT api_name FROM oms.ontology
WHERE (org_id = $1 OR shared) AND active_version IS NOT NULL AND api_name = ANY($2) ORDER BY api_name`, org, names)
			if err != nil {
				return err
			}
			var name string
			_, err = pgx.ForEachRow(rows, []any{&name}, func() error {
				out = append(out, Scope{Org: org, Ontology: name})
				return nil
			})
			return err
		})
		if err != nil {
			return out, err
		}
	}
	return out, nil
}

// RunScopes calls work in its own goroutine for every scope that list returns, with the organization set on the
// context, and follows changes: every interval it starts work for new scopes and ends it for those that are gone.
// When list fails, work starts for the scopes it did return, and none ends. RunScopes returns when ctx is cancelled
// and all work has ended.
func RunScopes(ctx context.Context, interval time.Duration, list func(context.Context) ([]Scope, error), work func(context.Context, Scope)) {
	var wg sync.WaitGroup
	defer wg.Wait()
	running := map[Scope]context.CancelFunc{}
	t := time.NewTicker(interval)
	defer t.Stop()
	for {
		scopes, err := list(ctx)
		if err != nil && ctx.Err() == nil {
			slog.WarnContext(ctx, "automate: cannot list organizations; the running ones go on", "err", err)
		}
		wanted := map[Scope]bool{}
		for _, sc := range scopes {
			wanted[sc] = true
			if running[sc] != nil {
				continue
			}
			sctx := ctx
			if sc.Org != tenant.DefaultOrgID { // the default organization is what an unmarked context means
				sctx = tenant.WithOrg(ctx, sc.Org)
			}
			sctx, running[sc] = context.WithCancel(sctx)
			wg.Go(func() { work(sctx, sc) })
		}
		for sc, stop := range running {
			if err == nil && !wanted[sc] {
				slog.InfoContext(ctx, "automate: background work ends", "org", sc.Org, "ontology", sc.Ontology)
				stop()
				delete(running, sc)
			}
		}
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		}
	}
}
