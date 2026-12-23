// Command seed prepares load-test data and measures indexing latency (see loadtest/README.md).
//
//	seed data           write bases, aircraft, technicians and work orders to the source tables
//	                    (public.*), FGA tuples for load-test users, and loadtest/data/seed.json
//	seed reopen         set the work orders of the seed file back to OPEN (after an action run)
//	seed indexer-probe     insert source rows and time how long until the query service returns them
//	seed incremental-bench benchmark batched incremental sync throughput & p95 over a seeded dataset
//
// Objects reach the ontology through the normal pipeline: run the indexer (make run-indexer) and
// fga-sync (make fga-sync-once) after "seed data".
package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"math/rand"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/acme/ontology/internal/attachment"
	"github.com/acme/ontology/internal/authz"
)

func main() {
	if len(os.Args) < 2 {
		usage()
	}
	var err error
	switch os.Args[1] {
	case "data":
		err = runData(os.Args[2:])
	case "reopen":
		err = runReopen(os.Args[2:])
	case "indexer-probe":
		err = runProbe(os.Args[2:])
	case "incremental-bench":
		err = runIncrementalBench(os.Args[2:])
	case "healthcheck":
		err = runHealthcheck(os.Args[2:])
	case "s3-init":
		err = runS3Init()
	default:
		usage()
	}
	if err != nil {
		fmt.Fprintln(os.Stderr, "seed:", err)
		os.Exit(1)
	}
}

func usage() {
	fmt.Fprintln(os.Stderr, "usage: seed data|reopen|indexer-probe|incremental-bench|healthcheck|s3-init [flags]")
	os.Exit(2)
}

func runHealthcheck(args []string) error {
	if len(args) == 0 || strings.TrimSpace(args[0]) == "" {
		return errors.New("usage: seed healthcheck <url>")
	}
	cli := &http.Client{Timeout: 3 * time.Second}
	resp, err := cli.Get(args[0])
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode < 200 || resp.StatusCode >= 400 {
		return fmt.Errorf("GET %s: status %d", args[0], resp.StatusCode)
	}
	return nil
}

func runS3Init() error {
	endpoint := strings.TrimSpace(os.Getenv("ONTO_S3_ENDPOINT"))
	bucket := strings.TrimSpace(os.Getenv("ONTO_S3_BUCKET"))
	if endpoint == "" || bucket == "" {
		return errors.New("ONTO_S3_ENDPOINT and ONTO_S3_BUCKET are required")
	}
	cli := &attachment.S3Client{
		Endpoint:        endpoint,
		Region:          os.Getenv("ONTO_S3_REGION"),
		Bucket:          bucket,
		AccessKeyID:     os.Getenv("ONTO_S3_ACCESS_KEY"),
		SecretAccessKey: os.Getenv("ONTO_S3_SECRET_KEY"),
		SessionToken:    os.Getenv("ONTO_S3_SESSION_TOKEN"),
		PathStyle:       os.Getenv("ONTO_S3_PATH_STYLE") != "false",
	}
	var lastErr error
	for attempt := 0; attempt < 20; attempt++ {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		lastErr = cli.EnsureBucket(ctx)
		cancel()
		if lastErr == nil {
			fmt.Printf("s3 bucket %q ready at %s\n", bucket, endpoint)
			return nil
		}
		time.Sleep(time.Second)
	}
	return lastErr
}

func defaultDSN() string {
	if v := os.Getenv("ONTO_SOURCE_MRO_DB_DSN"); v != "" {
		return v
	}
	return os.Getenv("ONTO_DB_DSN")
}

// Seed is the file the k6 scripts read.
type Seed struct {
	GeneratedAt time.Time   `json:"generatedAt"`
	Bases       []string    `json:"bases"`
	Users       []User      `json:"users"`
	Technicians []Tech      `json:"technicians"`
	Aircraft    []Aircraft  `json:"aircraft"`
	WorkOrders  []WorkOrder `json:"workOrders"`
}

// User is a load-test principal; managers may assign work orders on their base.
type User struct {
	ID   string `json:"id"`
	Role string `json:"role"`
	Base string `json:"base"`
}

// Tech is a technician object.
type Tech struct {
	ID   string `json:"id"`
	Base string `json:"base"`
}

// Aircraft is an aircraft object.
type Aircraft struct {
	Tail string `json:"tail"`
	Base string `json:"base"`
}

// WorkOrder is a work order object.
type WorkOrder struct {
	ID   string `json:"id"`
	Tail string `json:"tail"`
	Base string `json:"base"`
}

// sourceDDL creates the source tables the example ontology maps (same columns as the indexer tests).
var sourceDDL = []string{
	`CREATE TABLE IF NOT EXISTS public.aircraft (tail_no text PRIMARY KEY, model_code text, status text, total_fh numeric, base_iata text,
   engine_egt_series jsonb)`,
	`ALTER TABLE public.aircraft ADD COLUMN IF NOT EXISTS engine_egt_series jsonb`,
	`CREATE TABLE IF NOT EXISTS public.work_orders (work_order_id text PRIMARY KEY, summary text, description text, status text,
   priority int, tail_number text, technician_id text, due_at timestamptz, estimated_cost numeric(14,2),
   updated_at timestamptz NOT NULL DEFAULT now())`,
	`CREATE TABLE IF NOT EXISTS public.technicians (technician_id text PRIMARY KEY, name text, email text, certifications jsonb, base_airport text)`,
	`CREATE TABLE IF NOT EXISTS public.parts (part_sn text PRIMARY KEY, part_number text, description text, remaining_life_hours double precision)`,
	`CREATE TABLE IF NOT EXISTS public.aircraft_parts (tail_no text, part_sn text)`,
}

// changeIndexDDL lets the indexer read changed work orders without scanning the whole source table.
const changeIndexDDL = `CREATE INDEX IF NOT EXISTS work_orders_changes ON public.work_orders (updated_at, work_order_id)`

const (
	workOrderPrefix = "LT-WO-"
	defaultSeedFile = "loadtest/data/seed.json"
)

func base36(n, width int) string {
	s := strings.ToUpper(strconv.FormatInt(int64(n), 36))
	for len(s) < width {
		s = "0" + s
	}
	return s
}

func runData(args []string) error {
	fs := flag.NewFlagSet("data", flag.ExitOnError)
	dsn := fs.String("source-dsn", defaultDSN(), "source database (default $ONTO_SOURCE_MRO_DB_DSN, then $ONTO_DB_DSN)")
	nBases := fs.Int("bases", 10, "maintenance bases")
	nAircraft := fs.Int("aircraft", 200, "aircraft (at most 36^4)")
	nWO := fs.Int("work-orders", 20000, "work orders")
	nTech := fs.Int("technicians", 200, "technicians")
	nEng := fs.Int("engineers", 100, "engineer users (each sees one base)")
	nMgr := fs.Int("managers-per-base", 2, "manager users per base (may assign work orders)")
	prefix := fs.String("tail-prefix", "L", "first letter of tail numbers (A-Z)")
	out := fs.String("out", defaultSeedFile, "seed file for the k6 scripts")
	sample := fs.Int("sample", 50000, "work orders listed in the seed file, spread evenly over all of them (k6 keeps the file in memory)")
	fgaURL := fs.String("fga-url", os.Getenv("ONTO_FGA_URL"), "OpenFGA URL; empty skips user tuples")
	fgaStore := fs.String("fga-store", os.Getenv("ONTO_FGA_STORE_ID"), "OpenFGA store id")
	fgaModel := fs.String("fga-model", os.Getenv("ONTO_FGA_MODEL_ID"), "OpenFGA model id")
	randSeed := fs.Int64("seed", 1, "random seed")
	_ = fs.Parse(args)
	if *dsn == "" {
		return errors.New("--source-dsn (or ONTO_SOURCE_MRO_DB_DSN / ONTO_DB_DSN) is required")
	}
	if *sample < 1 {
		return errors.New("--sample must be at least 1")
	}
	if *nBases < 1 || *nAircraft < 1 || *nAircraft > 36*36*36*36 || len(*prefix) != 1 || *prefix < "A" || *prefix > "Z" {
		return errors.New("need at least one base and 1..1679616 aircraft, and a tail prefix A-Z")
	}
	ctx := context.Background()
	pool, err := pgxpool.New(ctx, *dsn)
	if err != nil {
		return err
	}
	defer pool.Close()
	for _, s := range sourceDDL {
		if _, err := pool.Exec(ctx, s); err != nil {
			return fmt.Errorf("%v\n%s", err, s)
		}
	}
	rng := rand.New(rand.NewSource(*randSeed))
	seed := Seed{GeneratedAt: time.Now().UTC()}
	for i := 0; i < *nBases; i++ {
		seed.Bases = append(seed.Bases, "Q"+base36(i, 2))
	}

	// Aircraft
	models := []string{"A320", "A321", "A350", "B737", "B787"}
	tails := make([]string, *nAircraft)
	acBase := make([]string, *nAircraft)
	acModel := make([]string, *nAircraft)
	acHours := make([]float64, *nAircraft)
	for i := range tails {
		tails[i] = *prefix + "-" + base36(i, 4)
		acBase[i] = seed.Bases[i%*nBases]
		acModel[i] = models[rng.Intn(len(models))]
		acHours[i] = float64(rng.Intn(60000)) + 0.5
		seed.Aircraft = append(seed.Aircraft, Aircraft{Tail: tails[i], Base: acBase[i]})
	}
	if _, err := pool.Exec(ctx, `
INSERT INTO public.aircraft (tail_no, model_code, status, total_fh, base_iata)
SELECT tail, model, 'ACTIVE', hours, base FROM unnest($1::text[], $2::text[], $3::float8[], $4::text[]) AS t(tail, model, hours, base)
ON CONFLICT (tail_no) DO UPDATE SET model_code = EXCLUDED.model_code, status = 'ACTIVE', total_fh = EXCLUDED.total_fh,
  base_iata = EXCLUDED.base_iata`, tails, acModel, acHours, acBase); err != nil {
		return fmt.Errorf("aircraft: %w", err)
	}

	// Technicians
	techIDs := make([]string, *nTech)
	techNames := make([]string, *nTech)
	techMails := make([]string, *nTech)
	techBases := make([]string, *nTech)
	for i := range techIDs {
		techIDs[i] = fmt.Sprintf("LT-T%05d", i)
		techNames[i] = fmt.Sprintf("Load Tech %d", i)
		techMails[i] = strings.ToLower(techIDs[i]) + "@example.com"
		techBases[i] = seed.Bases[i%*nBases]
		seed.Technicians = append(seed.Technicians, Tech{ID: techIDs[i], Base: techBases[i]})
	}
	if _, err := pool.Exec(ctx, `
INSERT INTO public.technicians (technician_id, name, email, base_airport)
SELECT id, name, email, base FROM unnest($1::text[], $2::text[], $3::text[], $4::text[]) AS t(id, name, email, base)
ON CONFLICT (technician_id) DO UPDATE SET name = EXCLUDED.name, email = EXCLUDED.email, base_airport = EXCLUDED.base_airport`,
		techIDs, techNames, techMails, techBases); err != nil {
		return fmt.Errorf("technicians: %w", err)
	}

	// Work orders, in batches
	const batch = 2000
	now := time.Now().UTC()
	for start := 0; start < *nWO; start += batch {
		end := start + batch
		if end > *nWO {
			end = *nWO
		}
		n := end - start
		ids, sums, woTails := make([]string, n), make([]string, n), make([]string, n)
		prios, dues, costs := make([]int32, n), make([]time.Time, n), make([]float64, n)
		for j := 0; j < n; j++ {
			i := start + j
			ac := rng.Intn(*nAircraft)
			ids[j] = fmt.Sprintf("%s%07d", workOrderPrefix, i)
			sums[j] = fmt.Sprintf("Load test work order %d", i)
			woTails[j] = tails[ac]
			prios[j] = int32(rng.Intn(5) + 1)
			dues[j] = now.Add(time.Duration(rng.Intn(30*24)) * time.Hour)
			costs[j] = float64(rng.Intn(1000000)) / 100
			if sampled(i, *nWO, *sample) {
				seed.WorkOrders = append(seed.WorkOrders, WorkOrder{ID: ids[j], Tail: tails[ac], Base: acBase[ac]})
			}
		}
		if _, err := pool.Exec(ctx, `
INSERT INTO public.work_orders (work_order_id, summary, status, priority, tail_number, technician_id, due_at, estimated_cost, updated_at)
SELECT id, summary, 'OPEN', prio, tail, NULL, due, cost::numeric(14,2), now()
FROM unnest($1::text[], $2::text[], $3::int4[], $4::text[], $5::timestamptz[], $6::float8[]) AS t(id, summary, prio, tail, due, cost)
ON CONFLICT (work_order_id) DO UPDATE SET summary = EXCLUDED.summary, status = 'OPEN', priority = EXCLUDED.priority,
  tail_number = EXCLUDED.tail_number, technician_id = NULL, due_at = EXCLUDED.due_at,
  estimated_cost = EXCLUDED.estimated_cost, updated_at = now()`, ids, sums, prios, woTails, dues, costs); err != nil {
			return fmt.Errorf("work orders: %w", err)
		}
	}
	if _, err := pool.Exec(ctx, changeIndexDDL); err != nil {
		return fmt.Errorf("work orders: %w", err)
	}

	// Users and their FGA tuples (aircraft and work order tuples are derived by fga-sync).
	var tuples []authz.Tuple
	for i := 0; i < *nEng; i++ {
		u := User{ID: fmt.Sprintf("lt-eng-%04d", i), Role: "engineer", Base: seed.Bases[i%*nBases]}
		seed.Users = append(seed.Users, u)
		tuples = append(tuples, authz.Tuple{User: "user:" + u.ID, Relation: "engineer", Object: "base:" + u.Base})
	}
	for b, base := range seed.Bases {
		for k := 0; k < *nMgr; k++ {
			u := User{ID: fmt.Sprintf("lt-mgr-%02d-%d", b, k), Role: "manager", Base: base}
			seed.Users = append(seed.Users, u)
			tuples = append(tuples, authz.Tuple{User: "user:" + u.ID, Relation: "manager", Object: "base:" + u.Base})
		}
	}
	if *fgaURL != "" {
		if *fgaStore == "" {
			return errors.New("--fga-store (ONTO_FGA_STORE_ID) is required with --fga-url")
		}
		if err := authz.NewOpenFGA(*fgaURL, *fgaStore, *fgaModel).WriteTuples(ctx, tuples, nil); err != nil {
			return fmt.Errorf("fga tuples: %w", err)
		}
	} else {
		fmt.Fprintln(os.Stderr, "seed: --fga-url not set; user tuples were not written")
	}

	if err := os.MkdirAll(filepath.Dir(*out), 0o755); err != nil {
		return err
	}
	raw, err := json.MarshalIndent(seed, "", "  ")
	if err != nil {
		return err
	}
	if err := os.WriteFile(*out, raw, 0o644); err != nil {
		return err
	}
	fmt.Printf("seeded %d bases, %d aircraft, %d technicians, %d work orders (%d in the seed file), %d users (%d tuples) -> %s\n",
		len(seed.Bases), len(seed.Aircraft), len(seed.Technicians), *nWO, len(seed.WorkOrders), len(seed.Users), len(tuples), *out)
	fmt.Println("next: make run-indexer && make fga-sync-once")
	return nil
}

// sampled reports whether number i of total is one of the n that represent them, evenly spread.
func sampled(i, total, n int) bool {
	return n >= total || i*n/total != (i-1)*n/total || i == 0
}

func runReopen(args []string) error {
	fs := flag.NewFlagSet("reopen", flag.ExitOnError)
	dsn := fs.String("source-dsn", defaultDSN(), "source database")
	file := fs.String("seed", defaultSeedFile, "seed file that names the work orders")
	_ = fs.Parse(args)
	if *dsn == "" {
		return errors.New("--source-dsn is required")
	}
	raw, err := os.ReadFile(*file)
	if err != nil {
		return err
	}
	var seed Seed
	if err := json.Unmarshal(raw, &seed); err != nil {
		return fmt.Errorf("%s: %w", *file, err)
	}
	ids := make([]string, len(seed.WorkOrders))
	for i, wo := range seed.WorkOrders {
		ids[i] = wo.ID
	}
	ctx := context.Background()
	pool, err := pgxpool.New(ctx, *dsn)
	if err != nil {
		return err
	}
	defer pool.Close()
	// WorkOrder uses MOST_RECENT_VALUE with updated_at, so the newer source rows win over the
	// edits the actions made once the indexer runs.
	tag, err := pool.Exec(ctx, `UPDATE public.work_orders SET status = 'OPEN', technician_id = NULL, updated_at = now()
WHERE work_order_id = ANY($1::text[])`, ids)
	if err != nil {
		return err
	}
	fmt.Printf("reopened %d work orders; run make run-indexer\n", tag.RowsAffected())
	return nil
}
