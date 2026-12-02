package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"net/http"
	"net/url"
	"os"
	"sort"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
)

// runProbe measures indexing latency: it inserts work orders into the source table one at a time
// and polls the query service until each is readable. With OpenFGA-backed queries the latency
// includes fga-sync deriving the work order's tuples, since the object is invisible until then.
func runProbe(args []string) error {
	fs := flag.NewFlagSet("indexer-probe", flag.ExitOnError)
	dsn := fs.String("source-dsn", defaultDSN(), "source database")
	queryURL := fs.String("query-url", "http://localhost:8082", "query service base URL")
	ontology := fs.String("ontology", "mro", "ontology apiName")
	seedFile := fs.String("seed-file", "loadtest/data/seed.json", "seed file (picks the aircraft and a manager who can see it)")
	actor := fs.String("actor", "", "X-Actor for dev-header auth (default: a manager of the aircraft's base)")
	token := fs.String("token", os.Getenv("ONTO_TOKEN"), "bearer token instead of dev headers")
	count := fs.Int("count", 20, "probes")
	interval := fs.Duration("interval", 500*time.Millisecond, "pause between probes")
	timeout := fs.Duration("timeout", 2*time.Minute, "give up on one probe after this long")
	poll := fs.Duration("poll", 100*time.Millisecond, "poll interval")
	p95 := fs.Duration("p95", 0, "fail (exit 1) when the 95th percentile exceeds this; 0 disables")
	_ = fs.Parse(args)
	if *dsn == "" {
		return errors.New("--source-dsn is required")
	}
	raw, err := os.ReadFile(*seedFile)
	if err != nil {
		return fmt.Errorf("read seed file (run seed data first): %w", err)
	}
	var seed Seed
	if err := json.Unmarshal(raw, &seed); err != nil {
		return err
	}
	if len(seed.Aircraft) == 0 {
		return errors.New("the seed file has no aircraft")
	}
	ac := seed.Aircraft[0]
	if *actor == "" && *token == "" {
		for _, u := range seed.Users {
			if u.Role == "manager" && u.Base == ac.Base {
				*actor = u.ID
				break
			}
		}
		if *actor == "" {
			return errors.New("no manager in the seed file; pass --actor")
		}
	}

	ctx := context.Background()
	pool, err := pgxpool.New(ctx, *dsn)
	if err != nil {
		return err
	}
	defer pool.Close()
	client := &http.Client{Timeout: 10 * time.Second}
	run := time.Now().Unix()
	var lat []time.Duration
	failed := 0
	for i := 0; i < *count; i++ {
		id := fmt.Sprintf("LT-PROBE-%d-%04d", run, i)
		if _, err := pool.Exec(ctx, `INSERT INTO public.work_orders (work_order_id, summary, status, priority, tail_number, updated_at)
VALUES ($1, 'indexer probe', 'OPEN', 3, $2, now())`, id, ac.Tail); err != nil {
			return err
		}
		start := time.Now()
		ok := false
		for time.Since(start) < *timeout {
			found, err := visible(ctx, client, *queryURL, *ontology, id, *actor, *token)
			if err != nil {
				return err
			}
			if found {
				ok = true
				break
			}
			time.Sleep(*poll)
		}
		if !ok {
			failed++
			fmt.Printf("probe %s: not visible after %s\n", id, *timeout)
		} else {
			d := time.Since(start)
			lat = append(lat, d)
			fmt.Printf("probe %s: visible after %s\n", id, d.Round(time.Millisecond))
		}
		time.Sleep(*interval)
	}
	if len(lat) == 0 {
		return errors.New("no probe became visible: is the indexer running (make run-indexer-loop)?")
	}
	sort.Slice(lat, func(i, j int) bool { return lat[i] < lat[j] })
	pct := func(p float64) time.Duration { return lat[int(p*float64(len(lat)-1))] }
	fmt.Printf("\nindexer latency over %d probes: p50 %s  p95 %s  p99 %s  max %s  (timeouts %d)\n", len(lat),
		pct(0.5).Round(time.Millisecond), pct(0.95).Round(time.Millisecond), pct(0.99).Round(time.Millisecond),
		lat[len(lat)-1].Round(time.Millisecond), failed)
	if failed > 0 {
		return fmt.Errorf("%d probes timed out", failed)
	}
	if *p95 > 0 && pct(0.95) > *p95 {
		return fmt.Errorf("p95 %s exceeds the threshold %s", pct(0.95), *p95)
	}
	return nil
}

func visible(ctx context.Context, client *http.Client, base, ontology, id, actor, token string) (bool, error) {
	u := fmt.Sprintf("%s/api/v1/ontologies/%s/objects/WorkOrder/%s", base, url.PathEscape(ontology), url.PathEscape(id))
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, u, nil)
	if err != nil {
		return false, err
	}
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	} else {
		req.Header.Set("X-Actor", actor)
	}
	resp, err := client.Do(req)
	if err != nil {
		return false, fmt.Errorf("query service: %w", err)
	}
	resp.Body.Close()
	switch resp.StatusCode {
	case http.StatusOK:
		return true, nil
	case http.StatusNotFound:
		return false, nil
	}
	return false, fmt.Errorf("query service answered %s", resp.Status)
}
