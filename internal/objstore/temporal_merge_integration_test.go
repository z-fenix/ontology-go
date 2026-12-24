//go:build integration

package objstore

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/acme/ontology/internal/spec"
	"github.com/acme/ontology/internal/tenant"
)

func TestTemporalReconstructionAndEntityMergeRLSLifecycle(t *testing.T) {
	ctx, pool, ont, s := setup(t)

	// Enable entityResolution on Part and Aircraft for merge testing.
	ont.ObjectTypes["Aircraft"].EntityResolution = &spec.EntityResolutionPolicy{
		Enabled:   true,
		Threshold: 0.7,
		MatchFields: []spec.EntityMatchField{
			{Property: "model", Weight: 0.6, Matcher: "trigram"},
			{Property: "baseAirport", Weight: 0.4, Matcher: "exact"},
		},
	}

	orgA := tenant.WithStrictRLS(tenant.WithOrg(ctx, "org_temporal_a"), true)
	orgB := tenant.WithStrictRLS(tenant.WithOrg(ctx, "org_temporal_b"), true)

	// 1. Seed two duplicate Aircraft (A-MASTER, A-DUP) and a linked WorkOrder pointing to A-DUP in orgA,
	//    plus an isolated Aircraft in orgB to assert strict PostgreSQL 19 RLS isolation.
	createAircraft := func(c context.Context, pk, model, base string, marks []string) {
		t.Helper()
		err := tenant.WithTx(c, pool, func(tx pgx.Tx) error {
			props := map[string]any{"tailNumber": pk, "model": model, "status": "ACTIVE", "baseAirport": base}
			if _, err := s.ApplyEdits(c, tx, ont, []Edit{{
				Op: OpCreate, Ref: ObjectRef{Type: "Aircraft", PK: pk}, Changes: props, Markings: marks, SetMarkings: true,
			}}); err != nil {
				return err
			}
			return RecordObjectSnapshot(c, tx, ObjectSnapshot{
				Ontology: ont.APIName, ObjectType: "Aircraft", PK: pk,
				Op: "CREATE", Source: "ACTION", Actor: "alice",
				AfterProps: props, AfterMarkings: marks, ChangedFields: ChangedFields(nil, props),
			})
		})
		if err != nil {
			t.Fatalf("create aircraft %s: %v", pk, err)
		}
	}
	createAircraft(orgA, "9V-M1", "A350-900", "SIN", nil)
	createAircraft(orgA, "9V-DUP", "A350-900", "SIN", []string{"COMPARTMENT:FINANCE"})
	createAircraft(orgB, "9V-M1", "B787-9", "PEK", nil)

	// Seed a Part, an M2M link Aircraft(9V-DUP) -> Part, and a WorkOrder FK -> Aircraft(9V-DUP) in orgA.
	err := tenant.WithTx(orgA, pool, func(tx pgx.Tx) error {
		woProps := map[string]any{"workOrderId": "WO-MDM-1", "summary": "Inspect wing", "status": "OPEN", "priority": 2, "tailNumber": "9V-DUP"}
		pProps := map[string]any{"partSerialNumber": "PSN-100", "partNumber": "PN-100", "description": "Titanium Bolt"}
		if _, err := s.ApplyEdits(orgA, tx, ont, []Edit{
			{Op: OpCreate, Ref: ObjectRef{Type: "WorkOrder", PK: "WO-MDM-1"}, Changes: woProps},
			{Op: OpCreate, Ref: ObjectRef{Type: "Part", PK: "PSN-100"}, Changes: pProps},
			{Op: OpLink, Ref: ObjectRef{Type: "Aircraft", PK: "9V-DUP"}, LinkType: "aircraftParts", Target: ObjectRef{Type: "Part", PK: "PSN-100"}, Changes: map[string]any{"quantity": 2, "installPosition": "L-WING"}},
		}); err != nil {
			return err
		}
		if err := RecordObjectSnapshot(orgA, tx, ObjectSnapshot{
			Ontology: ont.APIName, ObjectType: "WorkOrder", PK: "WO-MDM-1",
			Op: "CREATE", Source: "ACTION", Actor: "alice", AfterProps: woProps,
		}); err != nil {
			return err
		}
		return RecordLinkSnapshot(orgA, tx, LinkSnapshot{
			Ontology: ont.APIName, LinkType: "aircraftParts",
			FromType: "Aircraft", FromPK: "9V-DUP", ToType: "Part", ToPK: "PSN-100",
			Op: "ADD", Source: "ACTION", Actor: "alice",
			AfterProps: map[string]any{"quantity": 2, "installPosition": "L-WING"},
		})
	})
	if err != nil {
		t.Fatalf("seed workorder & link: %v", err)
	}

	time.Sleep(30 * time.Millisecond)
	tBeforeMerge := time.Now().UTC()
	time.Sleep(30 * time.Millisecond)

	// 2. Execute governed entity merge: 9V-DUP -> 9V-M1 (should union COMPARTMENT:FINANCE, migrate WO-MDM-1 FK, soft-delete 9V-DUP).
	var mergeRec *MergeLedgerRecord
	err = tenant.WithTx(orgA, pool, func(tx pgx.Tx) error {
		var merr error
		mergeRec, merr = ExecuteEntityMergeTx(orgA, tx, s, ont, EntityMergeTxInput{
			ObjectType:       "Aircraft",
			TargetPK:         "9V-M1",
			SourcePKs:        []string{"9V-DUP"},
			FieldResolutions: map[string]any{"model": "A350-900 ULR"},
			Actor:            "alice",
			Reason:           "Consolidate duplicate airframe record",
		})
		return merr
	})
	if err != nil {
		t.Fatalf("ExecuteEntityMergeTx failed: %v", err)
	}
	if len(mergeRec.MigratedLinks) != 2 {
		t.Fatalf("expected 2 migrated links (1 FK WorkOrder + 1 M2M aircraftParts), got %+v", mergeRec.MigratedLinks)
	}

	// Verify target markings unioned COMPARTMENT:FINANCE and FK migrated.
	gotTarget, err := s.Get(orgA, ont, ObjectRef{Type: "Aircraft", PK: "9V-M1"})
	if err != nil {
		t.Fatalf("get merged target: %v", err)
	}
	if gotTarget.Props["model"] != "A350-900 ULR" || len(gotTarget.Markings) != 1 || gotTarget.Markings[0] != "COMPARTMENT:FINANCE" {
		t.Fatalf("unexpected merged target state: props=%v markings=%v", gotTarget.Props, gotTarget.Markings)
	}
	gotWO, err := s.Get(orgA, ont, ObjectRef{Type: "WorkOrder", PK: "WO-MDM-1"})
	if err != nil || gotWO.Props["tailNumber"] != "9V-M1" {
		t.Fatalf("expected WO-MDM-1 FK migrated to 9V-M1, got %+v err=%v", gotWO, err)
	}

	// 3. Verify Indexer anti-resurrection: UpsertFromSourceWith for 9V-DUP MUST skip it!
	err = tenant.WithTx(orgA, pool, func(tx pgx.Tx) error {
		st, serr := s.UpsertFromSourceWith(orgA, tx, ont, "Aircraft", []SourceRow{{
			PK:    "9V-DUP",
			Props: map[string]any{"tailNumber": "9V-DUP", "model": "Resurrect Attempt", "status": "ACTIVE", "baseAirport": "SIN"},
			TS:    time.Now().UTC(),
		}}, SyncOptions{})
		if serr != nil {
			return serr
		}
		if st.Skipped != 1 || st.Inserted != 0 || st.Updated != 0 {
			t.Fatalf("expected merged source 9V-DUP to be skipped by Indexer, got %+v", st)
		}
		return nil
	})
	if err != nil {
		t.Fatalf("anti-resurrection sync check failed: %v", err)
	}

	// 4. Verify ResolveMergedTargetPK resolves 9V-DUP -> 9V-M1 in orgA, and returns false in orgB (strict RLS isolation).
	if tgt, ok, err := s.ResolveMergedTargetPK(orgA, ont.APIName, "Aircraft", "9V-DUP"); err != nil || !ok || tgt != "9V-M1" {
		t.Fatalf("expected orgA redirect 9V-DUP -> 9V-M1, got tgt=%q ok=%v err=%v", tgt, ok, err)
	}
	if tgt, ok, err := s.ResolveMergedTargetPK(orgB, ont.APIName, "Aircraft", "9V-DUP"); err != nil || ok || tgt != "" {
		t.Fatalf("expected strict RLS isolation in orgB, got tgt=%q ok=%v err=%v", tgt, ok, err)
	}

	// 5. Verify full-set asOf reconstruction BEFORE merge: both 9V-M1 (A350-900) and 9V-DUP (COMPARTMENT:FINANCE) alive,
	//    WO-MDM-1 still points to 9V-DUP, and M2M WorkOrderPart link is reconstructed!
	asOfAircraft, err := s.ReconstructObjectsAt(orgA, ont, "Aircraft", tBeforeMerge, MaxAsOfScan)
	if err != nil {
		t.Fatalf("ReconstructObjectsAt Aircraft failed: %v", err)
	}
	if len(asOfAircraft) != 2 {
		t.Fatalf("expected 2 Aircraft before merge in orgA, got %d", len(asOfAircraft))
	}
	asOfEdges, err := s.ReconstructM2MLinksAt(orgA, ont, ont.LinkTypes["aircraftParts"], tBeforeMerge)
	if err != nil || len(asOfEdges) != 1 || asOfEdges[0].FromPK != "9V-DUP" || asOfEdges[0].ToPK != "PSN-100" {
		t.Fatalf("expected 1 M2M edge (9V-DUP -> PSN-100) at asOf, got %+v err=%v", asOfEdges, err)
	}
	// Verify scan limit enforcement.
	if _, err := s.ReconstructObjectsAt(orgA, ont, "Aircraft", tBeforeMerge, 1); !errors.Is(err, ErrAsOfScanLimitExceeded) {
		t.Fatalf("expected ErrAsOfScanLimitExceeded with maxScan=1, got %v", err)
	}

	// 6. Verify strict RLS isolation on merge ledger list in orgB.
	err = tenant.WithReadTx(orgB, pool, func(tx pgx.Tx) error {
		recs, lerr := ListMergeLedger(orgB, tx, ont.APIName, "Aircraft", "", 50)
		if lerr != nil {
			return lerr
		}
		if len(recs) != 0 {
			t.Fatalf("expected 0 merge records visible to orgB, got %d", len(recs))
		}
		return nil
	})
	if err != nil {
		t.Fatalf("orgB ListMergeLedger failed: %v", err)
	}

	// 7. Concurrent edit on 9V-M1 triggers 409 UNMERGE_CONFLICT without force; force=true succeeds and restores 9V-DUP + FK!
	if _, err := applyTenant(orgA, pool, s, ont, Edit{
		Op: OpModify, Ref: ObjectRef{Type: "Aircraft", PK: "9V-M1"},
		Changes: map[string]any{"baseAirport": "HKG"}, ExpectedVersion: gotTarget.Version,
	}); err != nil {
		t.Fatalf("concurrent target edit failed: %v", err)
	}
	err = tenant.WithTx(orgA, pool, func(tx pgx.Tx) error {
		_, uerr := ExecuteEntityUnmergeTx(orgA, tx, s, ont, EntityUnmergeTxInput{
			MergeID: mergeRec.ID, Actor: "alice", Reason: "Mistaken merge", Force: false,
		})
		return uerr
	})
	if !errors.Is(err, ErrUnmergeConflict) {
		t.Fatalf("expected ErrUnmergeConflict after concurrent target edit, got %v", err)
	}

	err = tenant.WithTx(orgA, pool, func(tx pgx.Tx) error {
		_, uerr := ExecuteEntityUnmergeTx(orgA, tx, s, ont, EntityUnmergeTxInput{
			MergeID: mergeRec.ID, Actor: "alice", Reason: "Admin force unmerge", Force: true,
		})
		return uerr
	})
	if err != nil {
		t.Fatalf("force unmerge failed: %v", err)
	}
	restoredDup, err := s.Get(orgA, ont, ObjectRef{Type: "Aircraft", PK: "9V-DUP"})
	if err != nil || restoredDup == nil {
		t.Fatalf("expected 9V-DUP restored after unmerge, err=%v", err)
	}
	restoredWO, err := s.Get(orgA, ont, ObjectRef{Type: "WorkOrder", PK: "WO-MDM-1"})
	if err != nil || restoredWO.Props["tailNumber"] != "9V-DUP" {
		t.Fatalf("expected WO-MDM-1 FK restored to 9V-DUP, got %+v err=%v", restoredWO, err)
	}
}
