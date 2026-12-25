//go:build integration

package automate

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"sync"
	"testing"
	"testing/fstest"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/acme/ontology/internal/action"
	"github.com/acme/ontology/internal/objstore"
	"github.com/acme/ontology/internal/spec"
	"github.com/acme/ontology/internal/tenant"
)

type polyRecordingApplier struct {
	mu    sync.Mutex
	calls []action.ApplyRequest
}

func (r *polyRecordingApplier) Apply(_ context.Context, req action.ApplyRequest) (*action.ApplyResult, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.calls = append(r.calls, req)
	return &action.ApplyResult{
		ActionRID: fmt.Sprintf("ri.action.poly.%d", len(r.calls)),
		Status:    action.StatusCommitted,
	}, nil
}

func TestIntegrationPolymorphicInterfaceAutomationTriggersAndAutoBind(t *testing.T) {
	dsn := os.Getenv("ONTO_TEST_DSN")
	if dsn == "" {
		t.Skip("ONTO_TEST_DSN not set")
	}
	baseCtx := context.Background()
	pool, err := pgxpool.New(baseCtx, dsn)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(pool.Close)

	suffix := fmt.Sprintf("%d", time.Now().UnixNano()%1_000_000)
	orgID := "org_poly_auto_" + suffix
	ctx := tenant.WithOrg(baseCtx, orgID)

	files := fstest.MapFS{
		"ontology.yaml": &fstest.MapFile{Data: []byte(`ontology:
  apiName: poly_auto_it
  displayName: Polymorphic Automate Test
`)},
		"interfaces/trackable.yaml": &fstest.MapFile{Data: []byte(`interfaceTypes:
  - apiName: Trackable
    properties:
      status: { type: string, required: true }
`)},
		"objects/all.yaml": &fstest.MapFile{Data: []byte(`objectTypes:
  - apiName: AutoPlane
    primaryKey: id
    titleProperty: id
    implements: [Trackable]
    properties:
      id: { type: string, required: true }
      status: { type: string, required: true }
  - apiName: AutoTruck
    primaryKey: id
    titleProperty: id
    implements: [Trackable]
    properties:
      id: { type: string, required: true }
      status: { type: string, required: true }
`)},
		"actions/escalate.yaml": &fstest.MapFile{Data: []byte(`actionType:
  apiName: escalateTrackable
  parameters:
    target: { type: "objectRef<@Trackable>", required: true }
    note: { type: string, required: true }
  rules:
    - modifyObject:
        object: "{{target}}"
        set:
          status: "'ESCALATED'"
`)},
		"automations/poly.yaml": &fstest.MapFile{Data: []byte(`automationTypes:
  - apiName: escalateCriticalTrackable
    trigger:
      event:
        interfaceType: Trackable
        on: MODIFY
        condition: 'object.status == "CRITICAL"'
    action:
      type: escalateTrackable
      parameters:
        note: "auto-escalated {{objectType}}:{{pk}}"
  - apiName: thresholdCriticalTrackable
    trigger:
      objectSet:
        interfaceType: Trackable
        mode: THRESHOLD
        condition: 'object.status == "CRITICAL"'
        thresholdOp: gte
        thresholdValue: 2
    action:
      type: escalateTrackable
      parameters:
        note: "threshold-breach {{objectType}}:{{pk}}"
`)},
	}

	loaded, ldiags := spec.LoadFS(files, "mem")
	if ldiags.HasErrors(false) {
		t.Fatalf("load: %v", ldiags)
	}
	ont, cdiags := spec.Compile(loaded)
	if cdiags.HasErrors(false) {
		t.Fatalf("compile: %v", cdiags)
	}
	ont.Version = 1

	ddl, err := objstore.GenerateDDL(ont)
	if err != nil {
		t.Fatal(err)
	}
	for _, s := range ddl {
		if _, err := pool.Exec(baseCtx, s); err != nil {
			t.Fatalf("ddl %v\n%s", err, s)
		}
	}
	t.Cleanup(func() {
		for _, ot := range ont.ObjectTypes {
			_, _ = pool.Exec(baseCtx, fmt.Sprintf(`DROP TABLE IF EXISTS obj.%q CASCADE`, ot.TableName))
		}
		for _, tbl := range []string{
			"automate.run_history", "automate.run", "automate.dead_letter",
			"automate.partition_cursor", "automate.trigger_watch", "automate.trigger_state",
			"edits.outbox", "edits.object_edit", "edits.action_run",
		} {
			_, _ = pool.Exec(baseCtx, `DELETE FROM `+tbl+` WHERE org_id = $1`, orgID)
		}
	})

	store := objstore.New(pool)
	as := &Store{Pool: pool}
	applier := &polyRecordingApplier{}

	// 1. Seed one AutoPlane and one AutoTruck in CRITICAL state.
	if err := tenant.WithTx(ctx, pool, func(tx pgx.Tx) error {
		_, err := store.ApplyEdits(ctx, tx, ont, []objstore.Edit{
			{Op: objstore.OpCreate, Ref: objstore.ObjectRef{Type: "AutoPlane", PK: "PL-1"}, Changes: map[string]any{"id": "PL-1", "status": "CRITICAL"}},
			{Op: objstore.OpCreate, Ref: objstore.ObjectRef{Type: "AutoTruck", PK: "TR-1"}, Changes: map[string]any{"id": "TR-1", "status": "CRITICAL"}},
		})
		return err
	}); err != nil {
		t.Fatalf("seed objects: %v", err)
	}

	// 2. Directly invoke Poller.handle for both concrete implementing types and verify polymorphic event match + auto-binding {objectType, primaryKey}!
	poller := &Poller{
		Store:      as,
		Objects:    store,
		Ontologies: staticOntology{ont},
		Applier:    applier,
	}
	poller.cond, err = newConditionCache()
	if err != nil {
		t.Fatal(err)
	}
	for idx, item := range []struct{ typ, pk string }{
		{"AutoPlane", "PL-1"},
		{"AutoTruck", "TR-1"},
	} {
		row := outboxRow{
			ID:         int64(100 + idx),
			ObjectType: item.typ,
			PK:         item.pk,
			Op:         "MODIFY",
			Source:     objstore.OutboxSourceAction,
		}
		if err := poller.handle(ctx, ont, row); err != nil {
			t.Fatalf("poller.handle %s/%s: %v", item.typ, item.pk, err)
		}
	}

	applier.mu.Lock()
	if len(applier.calls) != 2 {
		applier.mu.Unlock()
		t.Fatalf("expected 2 polymorphic automation calls (AutoPlane + AutoTruck), got %d", len(applier.calls))
	}
	seenTargets := map[string]bool{}
	for _, call := range applier.calls {
		targetMap, ok := call.Parameters["target"].(map[string]any)
		if !ok {
			applier.mu.Unlock()
			t.Fatalf("expected auto-bound map target for objectRef<@Trackable>, got %#v", call.Parameters["target"])
		}
		ot, _ := targetMap["objectType"].(string)
		pk, _ := targetMap["primaryKey"].(string)
		if ot == "" || pk == "" || targetMap["type"] != ot || targetMap["pk"] != pk {
			applier.mu.Unlock()
			t.Fatalf("expected {objectType, primaryKey, type, pk} binding, got %#v", targetMap)
		}
		seenTargets[ot+":"+pk] = true
	}
	applier.mu.Unlock()
	if !seenTargets["AutoPlane:PL-1"] || !seenTargets["AutoTruck:TR-1"] {
		t.Fatalf("expected both AutoPlane:PL-1 and AutoTruck:TR-1 to fire, got %+v", seenTargets)
	}

	// 3. Verify DryRunWithStore SQL COUNT(*) aggregate pushdown across heterogeneous implementing types for THRESHOLD trigger!
	thAuto := ont.Automations["thresholdCriticalTrackable"]
	dr, err := DryRunWithStore(ctx, ont, thAuto, store, nil, SeriesReader{})
	if err != nil {
		t.Fatalf("DryRunWithStore polymorphic threshold: %v", err)
	}
	if dr.EvaluationMode != EvalModeSQLAggregate || dr.MatchedCount != 2 || !dr.WouldTrigger {
		raw, _ := json.Marshal(dr)
		t.Fatalf("expected SQL_AGGREGATE matched=2 wouldTrigger=true across AutoPlane+AutoTruck, got %s", raw)
	}
}
