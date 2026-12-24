package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"math"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/acme/ontology/internal/indexer"
	"github.com/acme/ontology/internal/objstore"
	"github.com/acme/ontology/internal/omsclient"
	"github.com/acme/ontology/internal/spec"
)

// IncrementalBenchRound captures metrics for a single incremental sync round.
type IncrementalBenchRound struct {
	Round      int                `json:"round"`
	Updated    int                `json:"updated"`
	Inserted   int                `json:"inserted"`
	TotalRows  int                `json:"totalRows"`
	MutateMs   float64            `json:"mutateMs"`
	SyncMs     float64            `json:"syncMs"`
	RowsPerSec float64            `json:"rowsPerSec"`
	SyncStats  objstore.SyncStats `json:"syncStats"`
}

// IncrementalBenchReport is the structured JSON summary emitted by `seed incremental-bench`.
type IncrementalBenchReport struct {
	GeneratedAt   time.Time               `json:"generatedAt"`
	Ontology      string                  `json:"ontology"`
	ObjectType    string                  `json:"objectType"`
	BaselineRows  int64                   `json:"baselineRows"`
	BatchSize     int                     `json:"batchSize"`
	UpdateRatio   float64                 `json:"updateRatio"`
	FullBatchSize int                     `json:"fullBatchSize"`
	Rounds        []IncrementalBenchRound `json:"rounds"`
	TotalMutated  int                     `json:"totalMutated"`
	SyncP50Ms     float64                 `json:"syncP50Ms"`
	SyncP95Ms     float64                 `json:"syncP95Ms"`
	SyncMaxMs     float64                 `json:"syncMaxMs"`
	AvgRowsPerSec float64                 `json:"avgRowsPerSec"`
}

func summarizeIncrementalBench(ontology, objectType string, baseline int64, batchSize int, updateRatio float64, fullBatch int, rounds []IncrementalBenchRound) IncrementalBenchReport {
	rep := IncrementalBenchReport{
		GeneratedAt:   time.Now().UTC(),
		Ontology:      ontology,
		ObjectType:    objectType,
		BaselineRows:  baseline,
		BatchSize:     batchSize,
		UpdateRatio:   updateRatio,
		FullBatchSize: fullBatch,
		Rounds:        rounds,
	}
	if len(rounds) == 0 {
		return rep
	}
	syncDurs := make([]float64, len(rounds))
	var totalSyncSec float64
	for i, r := range rounds {
		syncDurs[i] = r.SyncMs
		rep.TotalMutated += r.TotalRows
		totalSyncSec += r.SyncMs / 1000.0
	}
	slices.Sort(syncDurs)
	rep.SyncP50Ms = benchPercentile(syncDurs, 0.50)
	rep.SyncP95Ms = benchPercentile(syncDurs, 0.95)
	rep.SyncMaxMs = syncDurs[len(syncDurs)-1]
	if totalSyncSec > 0 {
		rep.AvgRowsPerSec = math.Round((float64(rep.TotalMutated)/totalSyncSec)*10) / 10
	}
	return rep
}

func benchPercentile(sorted []float64, p float64) float64 {
	if len(sorted) == 0 {
		return 0
	}
	idx := int(math.Ceil(p*float64(len(sorted)))) - 1
	if idx < 0 {
		idx = 0
	}
	if idx >= len(sorted) {
		idx = len(sorted) - 1
	}
	return math.Round(sorted[idx]*100) / 100
}

// runIncrementalBench benchmarks incremental synchronization throughput & latency (p50/p95/max)
// against an existing (up to 10M-row) or freshly seeded WorkOrder dataset.
func runIncrementalBench(args []string) error {
	fs := flag.NewFlagSet("incremental-bench", flag.ExitOnError)
	sourceDSN := fs.String("source-dsn", defaultDSN(), "source PostgreSQL DSN (default $ONTO_SOURCE_MRO_DB_DSN or $ONTO_DB_DSN)")
	dbDSN := fs.String("db-dsn", os.Getenv("ONTO_DB_DSN"), "platform PostgreSQL DSN (defaults to --source-dsn)")
	omsURL := fs.String("oms-url", "", "optional OMS URL to load active compiled ontology (empty compiles --ontology-dir locally)")
	ontologyDir := fs.String("ontology-dir", "examples/ontology", "local ontology YAML directory when --oms-url is empty")
	ontology := fs.String("ontology", "mro", "ontology apiName")
	token := fs.String("token", os.Getenv("ONTO_TOKEN"), "bearer token for --oms-url")
	rounds := fs.Int("rounds", 5, "number of incremental mutation + sync rounds")
	batch := fs.Int("batch", 1000, "rows mutated (updated + inserted) per round")
	updateRatio := fs.Float64("update-ratio", 0.8, "fraction of each round that updates existing rows (0..1); remainder are inserts")
	fullBatchSize := fs.Int("full-batch-size", indexer.DefaultFullBatchSize, "chunk size if an initial full baseline sync is needed")
	ensureDDL := fs.Bool("ensure-ddl", false, "create materialized obj.* tables from compiled ontology before syncing (useful on fresh DBs)")
	maxRoundP95 := fs.Duration("max-round-p95", 0, "fail with exit 1 if incremental sync p95 exceeds this duration; 0 disables")
	jsonOut := fs.String("json-out", "", "optional path to write JSON benchmark summary")
	_ = fs.Parse(args)

	if *sourceDSN == "" {
		return errors.New("--source-dsn (or ONTO_SOURCE_MRO_DB_DSN / ONTO_DB_DSN) is required")
	}
	if *dbDSN == "" {
		*dbDSN = *sourceDSN
	}
	if *rounds < 1 || *batch < 1 {
		return errors.New("--rounds and --batch must be >= 1")
	}
	if *updateRatio < 0 || *updateRatio > 1 {
		return errors.New("--update-ratio must be in [0, 1]")
	}

	ctx := context.Background()
	srcPool, err := pgxpool.New(ctx, *sourceDSN)
	if err != nil {
		return fmt.Errorf("connect source db: %w", err)
	}
	defer srcPool.Close()
	dbPool, err := pgxpool.New(ctx, *dbDSN)
	if err != nil {
		return fmt.Errorf("connect platform db: %w", err)
	}
	defer dbPool.Close()

	var ont *spec.CompiledOntology
	if strings.TrimSpace(*omsURL) != "" {
		loader := omsclient.NewHTTPLoader(*omsURL, *ontology)
		loader.Token = *token
		loader.Actor = "indexer-bench"
		ont, err = omsclient.New(loader, 2).Active(ctx)
		if err != nil {
			return fmt.Errorf("load active ontology from OMS: %w", err)
		}
	} else {
		files, loadDiags := spec.LoadFS(os.DirFS(*ontologyDir), *ontologyDir)
		for _, d := range loadDiags {
			if d.Severity == spec.SevError {
				return fmt.Errorf("load %s: %s: %s", *ontologyDir, d.Code, d.Message)
			}
		}
		var diag spec.Diagnostics
		ont, diag = spec.Compile(files)
		for _, d := range diag {
			if d.Severity == spec.SevError {
				return fmt.Errorf("compile %s: %s: %s", *ontologyDir, d.Code, d.Message)
			}
		}
	}

	woType := ont.ObjectTypes["WorkOrder"]
	if woType == nil {
		return fmt.Errorf("ontology %q does not declare WorkOrder object type", ont.APIName)
	}
	if *ensureDDL {
		ddl, derr := objstore.GenerateDDL(ont)
		if derr != nil {
			return fmt.Errorf("generate DDL: %w", derr)
		}
		for _, stmt := range ddl {
			if _, err := dbPool.Exec(ctx, stmt); err != nil {
				return fmt.Errorf("apply DDL: %w", err)
			}
		}
	}
	if _, err := srcPool.Exec(ctx, changeIndexDDL); err != nil {
		return fmt.Errorf("ensure source change index: %w", err)
	}

	ix := &indexer.Indexer{
		DB:            dbPool,
		Store:         objstore.New(dbPool),
		Sources:       map[string]indexer.Querier{"mro_db": srcPool},
		FullInterval:  240 * time.Hour, // keep subsequent rounds strictly incremental
		FullBatchSize: *fullBatchSize,
	}

	// Ensure baseline full snapshot has run at least once so benchmark rounds measure pure incremental sync.
	var synced bool
	if err := dbPool.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM indexer.sync_state WHERE org_id = 'default' AND ontology = $1 AND source = 'object:WorkOrder' AND last_full_sync IS NOT NULL)`,
		ont.APIName).Scan(&synced); err != nil {
		return fmt.Errorf("read the sync state of WorkOrder: %w", err)
	}
	if !synced {
		startFull := time.Now()
		res, serr := ix.SyncObjectType(ctx, ont, "WorkOrder", false)
		if serr != nil {
			return fmt.Errorf("initial baseline sync: %w", serr)
		}
		fmt.Printf("baseline full sync completed in %s (inserted=%d updated=%d skipped=%d)\n",
			time.Since(startFull).Round(time.Millisecond), res.Stats.Inserted, res.Stats.Updated, res.Stats.Skipped)
	}

	var baselineRows int64
	if err := dbPool.QueryRow(ctx, `SELECT count(*) FROM `+woType.TableName+` WHERE NOT _deleted`).Scan(&baselineRows); err != nil {
		return fmt.Errorf("count materialized WorkOrder rows: %w", err)
	}
	var tailNo string
	_ = srcPool.QueryRow(ctx, `SELECT tail_no FROM public.aircraft ORDER BY tail_no LIMIT 1`).Scan(&tailNo)
	if tailNo == "" {
		tailNo = "L-0000"
	}

	var maxExistingIdx int64
	_ = srcPool.QueryRow(ctx, `SELECT count(*) FROM public.work_orders WHERE work_order_id LIKE 'LT-WO-%'`).Scan(&maxExistingIdx)

	runStamp := time.Now().Unix()
	results := make([]IncrementalBenchRound, 0, *rounds)
	for r := 1; r <= *rounds; r++ {
		nUpd := int(math.Round(float64(*batch) * (*updateRatio)))
		if int64(nUpd) > maxExistingIdx {
			nUpd = int(maxExistingIdx)
		}
		nIns := *batch - nUpd

		mutStart := time.Now()
		// Spread updates evenly across the existing keyspace to avoid hot-page bias on 10M-row tables.
		if nUpd > 0 {
			updIDs := make([]string, nUpd)
			step := max(maxExistingIdx/int64(nUpd), 1)
			offset := int64(r-1) % step
			for i := 0; i < nUpd; i++ {
				idx := (int64(i)*step + offset) % maxExistingIdx
				updIDs[i] = fmt.Sprintf("%s%07d", workOrderPrefix, idx)
			}
			if _, err := srcPool.Exec(ctx, `
UPDATE public.work_orders
SET priority = ((priority % 5) + 1), updated_at = clock_timestamp()
WHERE work_order_id = ANY($1::text[])`, updIDs); err != nil {
				return fmt.Errorf("round %d updates: %w", r, err)
			}
		}
		if nIns > 0 {
			insIDs := make([]string, nIns)
			for i := 0; i < nIns; i++ {
				insIDs[i] = fmt.Sprintf("LT-INC-%d-R%02d-%06d", runStamp, r, i)
			}
			if _, err := srcPool.Exec(ctx, `
INSERT INTO public.work_orders (work_order_id, summary, status, priority, tail_number, updated_at)
SELECT id, 'incremental bench', 'OPEN', 3, $2, clock_timestamp() FROM unnest($1::text[]) AS t(id)
ON CONFLICT (work_order_id) DO UPDATE SET priority = 4, updated_at = clock_timestamp()`, insIDs, tailNo); err != nil {
				return fmt.Errorf("round %d inserts: %w", r, err)
			}
		}
		mutDur := time.Since(mutStart)

		syncStart := time.Now()
		res, err := ix.SyncObjectType(ctx, ont, "WorkOrder", false)
		syncDur := time.Since(syncStart)
		if err != nil {
			return fmt.Errorf("round %d incremental sync: %w", r, err)
		}
		applied := res.Stats.Inserted + res.Stats.Updated
		if applied < *batch {
			return fmt.Errorf("round %d applied %d rows, expected at least %d (inserted=%d updated=%d)",
				r, applied, *batch, res.Stats.Inserted, res.Stats.Updated)
		}
		rps := 0.0
		if syncDur > 0 {
			rps = math.Round((float64(applied)/syncDur.Seconds())*10) / 10
		}
		rec := IncrementalBenchRound{
			Round:      r,
			Updated:    nUpd,
			Inserted:   nIns,
			TotalRows:  applied,
			MutateMs:   math.Round(float64(mutDur.Microseconds())/10.0) / 100.0,
			SyncMs:     math.Round(float64(syncDur.Microseconds())/10.0) / 100.0,
			RowsPerSec: rps,
			SyncStats:  res.Stats,
		}
		results = append(results, rec)
		fmt.Printf("round %d/%d: baseline=%d mutated=%d (upd=%d ins=%d) sync=%.1fms throughput=%.1f rows/s\n",
			r, *rounds, baselineRows, applied, nUpd, nIns, rec.SyncMs, rec.RowsPerSec)
	}

	report := summarizeIncrementalBench(ont.APIName, "WorkOrder", baselineRows, *batch, *updateRatio, *fullBatchSize, results)
	fmt.Printf("\nincremental sync summary (%d rounds x %d rows over %d baseline objects): p50=%.1fms  p95=%.1fms  max=%.1fms  avg=%.1f rows/s\n",
		len(results), *batch, baselineRows, report.SyncP50Ms, report.SyncP95Ms, report.SyncMaxMs, report.AvgRowsPerSec)

	if strings.TrimSpace(*jsonOut) != "" {
		if err := os.MkdirAll(filepath.Dir(*jsonOut), 0o755); err != nil {
			return err
		}
		b, _ := json.MarshalIndent(report, "", "  ")
		if err := os.WriteFile(*jsonOut, append(b, '\n'), 0o644); err != nil {
			return err
		}
		fmt.Printf("wrote benchmark summary to %s\n", *jsonOut)
	}
	if *maxRoundP95 > 0 && report.SyncP95Ms > float64(maxRoundP95.Milliseconds()) {
		return fmt.Errorf("incremental sync p95 %.1fms exceeds threshold %s", report.SyncP95Ms, *maxRoundP95)
	}
	return nil
}
