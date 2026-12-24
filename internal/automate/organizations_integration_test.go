//go:build integration

package automate

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/acme/ontology/internal/action"
	"github.com/acme/ontology/internal/objstore"
	"github.com/acme/ontology/internal/pipeline"
	"github.com/acme/ontology/internal/tenant"
)

// organizations creates acme, which sees the fixture's ontology because it is shared, and gone, which is disabled.
// The ontology gets a name of its own, as other tests leave versions of the example in the database.
func (f *fixture) organizations(t *testing.T) {
	t.Helper()
	f.ont.APIName = "scopeShared"
	clean := func() {
		f.exec(t, `DELETE FROM oms.ontology WHERE api_name IN ('scopeShared', 'scopeAcme', 'scopeDraft', 'scopeDefault')`)
		f.exec(t, `DELETE FROM iam.organization WHERE id IN ('acme', 'gone')`)
	}
	clean()
	t.Cleanup(clean)
	f.exec(t, `INSERT INTO iam.organization (id, name, display_name, status) VALUES ('acme', 'acme', 'Acme', 'ACTIVE'), ('gone', 'gone', 'Gone', 'DISABLED')`)
	f.exec(t, `INSERT INTO oms.ontology (api_name, display_name, active_version, org_id, shared) VALUES
  ('scopeShared', 'S', 1, 'default', true), ('scopeDefault', 'D', 1, 'default', false), ('scopeAcme', 'A', 1, 'acme', false), ('scopeDraft', 'N', NULL, 'acme', false)`)
}

func TestIntegrationScopesAreTheOntologiesEachOrganizationSees(t *testing.T) {
	f := setup(t)
	f.organizations(t)
	got, err := tenant.Scopes(f.ctx, f.pool, []string{"scopeShared", "scopeDefault", "scopeAcme", "scopeDraft"})
	if err != nil {
		t.Fatal(err)
	}
	// Organizations with entries in a ledger cannot be deleted, so other tests leave theirs in the database.
	got = slices.DeleteFunc(got, func(s tenant.Scope) bool { return !slices.Contains([]string{"default", "acme", "gone"}, s.Org) })
	if want := "[{default scopeShared} {default scopeDefault} {default scopeAcme} {default scopeDraft} {acme scopeAcme} {acme scopeShared}]"; fmt.Sprint(got) != want {
		t.Fatalf("got  %v\nwant %s", got, want)
	}
}

// orgApplier records for which organization and aircraft an action ran.
type orgApplier struct {
	mu    sync.Mutex
	calls []string
}

func (a *orgApplier) Apply(ctx context.Context, req action.ApplyRequest) (*action.ApplyResult, error) {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.calls = append(a.calls, tenant.OrgFrom(ctx)+"/"+fmt.Sprint(req.Parameters["aircraft"]))
	return &action.ApplyResult{ActionRID: "ri.action.x", Status: action.StatusCommitted}, nil
}

func (a *orgApplier) String() string {
	a.mu.Lock()
	defer a.mu.Unlock()
	return strings.Join(slices.Sorted(slices.Values(a.calls)), " ")
}

func TestIntegrationEveryOrganizationHasItsWorkers(t *testing.T) {
	f := setup(t)
	f.organizations(t)
	app := &orgApplier{}
	ctx, cancel := context.WithCancel(f.ctx)
	var running sync.WaitGroup
	defer running.Wait()
	defer cancel()
	list := func(ctx context.Context) ([]tenant.Scope, error) {
		return tenant.Scopes(ctx, f.pool, []string{f.ont.APIName})
	}
	running.Go(func() {
		tenant.RunScopes(ctx, 20*time.Millisecond, list, func(ctx context.Context, sc tenant.Scope) {
			p := f.poller(app)
			p.Interval = 10 * time.Millisecond
			p.Run(ctx)
		})
	})
	positions := func(org string) (n int) {
		t.Helper()
		if err := f.pool.QueryRow(f.ctx, `SELECT count(*) FROM automate.partition_cursor WHERE org_id = $1`, org).Scan(&n); err != nil {
			t.Fatal(err)
		}
		return n
	}
	waitFor(t, "the pollers of both organizations", func() bool { return positions("default") > 0 && positions("acme") > 0 })

	change := func(org, pk string) {
		t.Helper()
		octx := tenant.WithOrg(f.ctx, org)
		if err := tenant.WithTx(octx, f.pool, func(tx pgx.Tx) error {
			ref := objstore.ObjectRef{Type: "Aircraft", PK: pk}
			if _, err := f.store.ApplyEdits(octx, tx, f.ont, []objstore.Edit{{Op: objstore.OpCreate, Ref: ref,
				Changes: map[string]any{"model": "A320", "status": "GROUNDED"}}}); err != nil {
				return err
			}
			return objstore.EmitObjectEdited(octx, tx, ref.Type, ref.PK, objstore.ObjectEditedPayload{Ontology: f.ont.APIName, Op: objstore.OpModify})
		}); err != nil {
			t.Fatal(err)
		}
	}
	change("acme", "A-1")
	change("default", "D-1")
	change("gone", "G-1")
	waitFor(t, "the runs of both organizations", func() bool { return len(app.String()) >= len("acme/A-1 default/D-1") })
	var runs int
	if err := f.pool.QueryRow(f.ctx, `SELECT count(*) FROM automate.run WHERE org_id = 'acme' AND status = 'COMMITTED'`).Scan(&runs); err != nil || runs > 1 {
		t.Fatalf("%d runs recorded for acme, %v", runs, err)
	}

	// Disabling the organization ends its work, and only its work.
	f.exec(t, `UPDATE iam.organization SET status = 'DISABLED' WHERE id = 'acme'`)
	time.Sleep(200 * time.Millisecond)
	change("acme", "A-2")
	change("default", "D-2")
	waitFor(t, "the run of the default organization", func() bool { return strings.Contains(app.String(), "D-2") })
	if got := app.String(); got != "acme/A-1 default/D-1 default/D-2" {
		t.Fatalf("calls = %s", got)
	}
}

func TestIntegrationUnreadableOrganizationsKeepTheWorkRunning(t *testing.T) {
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	lists, ended := 0, 0
	tenant.RunScopes(ctx, time.Millisecond, func(context.Context) ([]tenant.Scope, error) {
		if lists++; lists > 5 {
			if ended != 0 {
				t.Error("a failing list must not end running work")
			}
			cancel()
		}
		if lists > 1 {
			return nil, errors.New("no connection")
		}
		return []tenant.Scope{{Org: "acme", Ontology: "mro"}}, nil
	}, func(ctx context.Context, sc tenant.Scope) {
		<-ctx.Done()
		ended++
	})
	if ended != 1 {
		t.Fatalf("%d workers ended", ended)
	}
}

func waitFor(t *testing.T, what string, done func() bool) {
	t.Helper()
	for deadline := time.Now().Add(10 * time.Second); !done(); time.Sleep(10 * time.Millisecond) {
		if time.Now().After(deadline) {
			t.Fatalf("timed out waiting for %s", what)
		}
	}
}

func (f *fixture) fleetPipeline(t *testing.T, change func(*pipeline.PipelineDefinition)) *PipelineScheduler {
	t.Helper()
	f.exec(t, `TRUNCATE pipeline.definition, pipeline.run, pipeline.quarantine_row CASCADE`)
	f.exec(t, `CREATE SCHEMA IF NOT EXISTS staging`)
	f.exec(t, `DROP TABLE IF EXISTS staging.fleet`)
	f.exec(t, `CREATE TABLE staging.fleet (tail TEXT, model TEXT)`)
	f.exec(t, `INSERT INTO staging.fleet VALUES ('B-90', 'A350')`)
	s := &PipelineScheduler{Store: f.as, Ontologies: staticOntology{f.ont}, Pipelines: pipeline.NewExecutor(f.pool, pipeline.NewPGStore(f.pool))}
	def := pipeline.PipelineDefinition{
		Ontology: f.ont.APIName, APIName: "fleet", TargetObjectType: "Aircraft", Status: "ACTIVE", ScheduleCron: "*/5 * * * *",
		Nodes: []pipeline.PipelineNode{
			{ID: "src", Kind: pipeline.NodeSource, Config: pipeline.NodeConfig{SourceKind: "PG_TABLE", TableName: "staging.fleet"}},
			{ID: "out", Kind: pipeline.NodeOutput, Config: pipeline.NodeConfig{TargetObjectType: "Aircraft", PKField: "tail",
				ColumnMapping: map[string]string{"tail": "tailNumber", "model": "model"}}},
		},
		Edges: []pipeline.PipelineEdge{{ID: "e1", Source: "src", Target: "out"}},
	}
	if change != nil {
		change(&def)
	}
	if _, err := s.Pipelines.Store.UpsertDefinition(f.ctx, def); err != nil {
		t.Fatal(err)
	}
	return s
}

// pipelineRuns lists the recorded runs as "status by whom".
func (f *fixture) pipelineRuns(t *testing.T) string {
	t.Helper()
	var out string
	if err := f.pool.QueryRow(f.ctx, `SELECT COALESCE(string_agg(status || ' by ' || triggered_by, ', ' ORDER BY started_at), '') FROM pipeline.run`).Scan(&out); err != nil {
		t.Fatal(err)
	}
	return out
}

var fiveMinutes = time.Date(2026, 3, 1, 10, 5, 0, 0, time.UTC)

func TestIntegrationScheduledPipelineRunsOncePerTick(t *testing.T) {
	f := setup(t)
	s := f.fleetPipeline(t, nil)
	check := func(from, to time.Time) {
		t.Helper()
		var wg sync.WaitGroup
		for range 4 { // replicas
			wg.Go(func() {
				r := &PipelineScheduler{Store: s.Store, Ontologies: s.Ontologies, Pipelines: s.Pipelines}
				if err := r.check(f.ctx, from, to); err != nil {
					t.Error(err)
				}
				r.wg.Wait()
			})
		}
		wg.Wait()
	}
	check(fiveMinutes.Add(-2*time.Minute), fiveMinutes.Add(-time.Minute))
	if got := f.pipelineRuns(t); got != "" {
		t.Fatalf("runs before the schedule is due: %s", got)
	}
	check(fiveMinutes.Add(-time.Minute), fiveMinutes)
	if got := f.pipelineRuns(t); got != "SUCCEEDED by schedule" {
		t.Fatalf("runs = %s", got)
	}
	if o, err := f.store.Get(f.ctx, f.ont, objstore.ObjectRef{Type: "Aircraft", PK: "B-90"}); err != nil || o.Props["model"] != "A350" {
		t.Fatalf("object = %+v, %v", o, err)
	}
	check(fiveMinutes, fiveMinutes.Add(20*time.Minute)) // several ticks were missed
	if got := f.pipelineRuns(t); got != "SUCCEEDED by schedule, SUCCEEDED by schedule" {
		t.Fatalf("runs = %s", got)
	}
}

func TestIntegrationOnlyActivePipelinesAreScheduled(t *testing.T) {
	f := setup(t)
	for name, change := range map[string]func(*pipeline.PipelineDefinition){
		"paused":      func(d *pipeline.PipelineDefinition) { d.Status = "PAUSED" },
		"no schedule": func(d *pipeline.PipelineDefinition) { d.ScheduleCron = "" },
	} {
		s := f.fleetPipeline(t, change)
		if err := s.check(f.ctx, fiveMinutes.Add(-time.Minute), fiveMinutes); err != nil {
			t.Fatal(err)
		}
		s.wg.Wait()
		if got := f.pipelineRuns(t); got != "" {
			t.Errorf("%s: runs = %s", name, got)
		}
	}
}

func TestIntegrationScheduledPipelineThatNoLongerFitsIsRecorded(t *testing.T) {
	f := setup(t)
	s := f.fleetPipeline(t, func(d *pipeline.PipelineDefinition) { d.Nodes[1].Config.WriteMode = "REPLACE" })
	if err := s.check(f.ctx, fiveMinutes.Add(-time.Minute), fiveMinutes); err != nil {
		t.Fatal(err)
	}
	s.wg.Wait()
	if got := f.pipelineRuns(t); got != "FAILED by schedule" {
		t.Fatalf("runs = %s", got)
	}
}
