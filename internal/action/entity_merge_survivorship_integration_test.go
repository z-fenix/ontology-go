//go:build integration

package action

import (
	"context"
	"encoding/json"
	"os"
	"testing"
	"testing/fstest"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/acme/ontology/internal/authz"
	"github.com/acme/ontology/internal/objstore"
	"github.com/acme/ontology/internal/platform/apperr"
	"github.com/acme/ontology/internal/spec"
	"github.com/acme/ontology/internal/tenant"
)

func TestEntityMergeSurvivorshipCipherAndCandidateLifecycle(t *testing.T) {
	dsn := os.Getenv("ONTO_TEST_DSN")
	if dsn == "" {
		t.Skip("ONTO_TEST_DSN not set")
	}
	ctx := tenant.WithOrg(context.Background(), "org-surv-1")
	pool, err := pgxpool.New(ctx, dsn)
	if err != nil {
		t.Fatal(err)
	}
	defer pool.Close()

	files, ld := spec.LoadFS(fstest.MapFS{
		"ontology.yaml": {Data: []byte(`ontology:
  apiName: mdm_surv_test
  displayName: MDM Survivorship Test
  connectors:
    erp_master: { type: postgres }
    crm_sync: { type: postgres }
  cipherChannels:
    - apiName: piiVault
      displayName: PII Vault
      defaultMaskPattern: last4
`)},
		"objects.yaml": {Data: []byte(`objectTypes:
  - apiName: Supplier
    primaryKey: id
    titleProperty: legalName
    datasources:
      - id: erp_master
        connector: erp_master
        table: erp_suppliers
        lifecycle: PRIMARY
        priority: 10
      - id: crm_sync
        connector: crm_sync
        table: crm_suppliers
        lifecycle: ENRICHMENT
        priority: 20
    entityResolution:
      enabled: true
      threshold: 0.75
      blockingKeys:
        - kind: EXACT
          property: countryCode
      matchFields:
        - property: legalName
          matcher: jaro_winkler
          weight: 1.0
      survivorship:
        defaultStrategy: MOST_RECENT_EDIT
        sourcePriority: [erp_master, crm_sync]
        properties:
          taxId: { strategy: TARGET_PREFERRED }
          creditLimit: { strategy: SOURCE_PRIORITY }
          bankAccount: { strategy: NON_NULL }
    properties:
      id: { type: string, required: true }
      countryCode: { type: string, required: true }
      legalName: { type: string, required: true }
      taxId: string
      creditLimit: double
      notes: string
      bankAccount:
        type: string
        cipher:
          channel: piiVault
      secretAudit:
        type: string
        sensitivity: CONFIDENTIAL
`)},
	}, "mem")
	ont, cd := spec.Compile(files)
	if diags := append(ld, cd...); diags.HasErrors(false) {
		t.Fatalf("compile ontology: %v", diags)
	}
	ont.Version = 1

	ddl, err := objstore.GenerateDDL(ont)
	if err != nil {
		t.Fatal(err)
	}
	reset := append([]string{`DROP SCHEMA IF EXISTS obj CASCADE`}, ddl...)
	for _, s := range reset {
		if _, err := pool.Exec(ctx, s); err != nil {
			t.Fatalf("%v\n%s", err, s)
		}
	}
	_ = tenant.WithTx(ctx, pool, func(tx pgx.Tx) error {
		_, _ = tx.Exec(ctx, `DELETE FROM edits.entity_resolution_candidate WHERE ontology = 'mdm_surv_test'`)
		_, _ = tx.Exec(ctx, `DELETE FROM edits.object_merge_source WHERE ontology = 'mdm_surv_test'`)
		_, _ = tx.Exec(ctx, `DELETE FROM edits.object_merge_ledger WHERE ontology = 'mdm_surv_test'`)
		return nil
	})

	store := objstore.New(pool)
	sealedSourceCipher := "enc:v1:opaque-source-ciphertext-9999"

	// Create SUP-1 (target: null bankAccount, older edit on notes, crm_sync creditLimit=50000)
	// and SUP-2 (source: sealed Cipher bankAccount, newer edit on notes, erp_master creditLimit=250000).
	if err := tenant.WithTx(ctx, pool, func(tx pgx.Tx) error {
		_, err := store.ApplyEdits(ctx, tx, ont, []objstore.Edit{
			{
				Op: objstore.OpCreate, Ref: objstore.ObjectRef{Type: "Supplier", PK: "SUP-1"},
				Changes: map[string]any{
					"id": "SUP-1", "countryCode": "CN", "legalName": "Apex Components",
					"taxId": "TX-TARGET", "creditLimit": 50000.0, "notes": "older target note",
					"secretAudit": "target-secret",
				},
			},
			{
				Op: objstore.OpCreate, Ref: objstore.ObjectRef{Type: "Supplier", PK: "SUP-2"},
				Changes: map[string]any{
					"id": "SUP-2", "countryCode": "CN", "legalName": "Apex Components Co",
					"taxId": "TX-SOURCE", "creditLimit": 250000.0, "notes": "newer source note",
					"bankAccount": sealedSourceCipher, "secretAudit": "source-secret",
				},
			},
		})
		if err != nil {
			return err
		}
		tOld := time.Date(2026, 12, 1, 10, 0, 0, 0, time.UTC)
		tNew := time.Date(2026, 12, 20, 10, 0, 0, 0, time.UTC)
		ed1, _ := json.Marshal(map[string]string{"notes": tOld.Format(time.RFC3339)})
		ed2, _ := json.Marshal(map[string]string{"notes": tNew.Format(time.RFC3339)})
		ss1, _ := json.Marshal(map[string]any{"crm_sync": map[string]any{"ts": tOld, "props": map[string]any{"creditLimit": 50000.0}}})
		ss2, _ := json.Marshal(map[string]any{"erp_master": map[string]any{"ts": tNew, "props": map[string]any{"creditLimit": 250000.0}}})
		if _, err := tx.Exec(ctx, `UPDATE obj.mdm_surv_test__supplier SET "_edited_props" = $1::jsonb, "_source_states" = $2::jsonb WHERE "_org_id" = $3 AND "_pk" = 'SUP-1'`,
			string(ed1), string(ss1), "org-surv-1"); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `UPDATE obj.mdm_surv_test__supplier SET "_edited_props" = $1::jsonb, "_source_states" = $2::jsonb WHERE "_org_id" = $3 AND "_pk" = 'SUP-2'`,
			string(ed2), string(ss2), "org-surv-1"); err != nil {
			return err
		}
		return nil
	}); err != nil {
		t.Fatalf("seed suppliers: %v", err)
	}

	// Seed candidate row in edits.entity_resolution_candidate.
	if _, err := store.UpsertEntityResolutionCandidates(ctx, ont, "Supplier", []objstore.EntityCandidateWrite{{
		LeftPK: "SUP-1", RightPK: "SUP-2", Score: 0.91, PairFingerprint: "fp-surv-1",
		FieldScores: []objstore.EntityCandidateFieldScore{{Property: "legalName", Matcher: "jaro_winkler", Weight: 1.0, Score: 0.91}},
	}}, true); err != nil {
		t.Fatalf("seed candidate: %v", err)
	}

	merger := &PGEntityMerger{
		Pool:       pool,
		Ontologies: fakeOnt{ont},
		Store:      store,
		Clearances: authz.Clearances{},
	}

	// 1. Refuse arbitrary masked placeholder in fieldResolutions for a Cipher column.
	alice := Actor{ID: "alice", OrgID: "org-surv-1", Clearance: "INTERNAL"}
	if _, err := merger.MergeObjects(ctx, alice, "mdm_surv_test", "Supplier", MergeObjectsRequest{
		TargetPK: "SUP-1", SourcePKs: []string{"SUP-2"},
		FieldResolutions: map[string]any{"bankAccount": "••••9999"},
		Reason:           "attempt masked overwrite",
	}); err == nil || apperr.As(err).Code != "CIPHER_RESOLUTION_MUST_SELECT_OBJECT" {
		t.Fatalf("expected 400 CIPHER_RESOLUTION_MUST_SELECT_OBJECT, got %v", err)
	}

	// 2. Execute governed merge omitting fieldResolutions -> declarative survivorship runs automatically!
	// Note: alice has INTERNAL clearance (cannot see CONFIDENTIAL secretAudit), so secretAudit MUST retain target-secret!
	rec, err := merger.MergeObjects(ctx, alice, "mdm_surv_test", "Supplier", MergeObjectsRequest{
		TargetPK:  "SUP-1",
		SourcePKs: []string{"SUP-2"},
		Reason:    "consolidate duplicate supplier using survivorship",
	})
	if err != nil {
		t.Fatalf("MergeObjects with survivorship failed: %v", err)
	}

	merged, err := store.Get(ctx, ont, objstore.ObjectRef{Type: "Supplier", PK: "SUP-1"})
	if err != nil {
		t.Fatalf("get merged SUP-1: %v", err)
	}
	if merged.Props["taxId"] != "TX-TARGET" {
		t.Fatalf("TARGET_PREFERRED taxId expected TX-TARGET, got %v", merged.Props["taxId"])
	}
	if merged.Props["creditLimit"] != float64(250000) {
		t.Fatalf("SOURCE_PRIORITY creditLimit expected 250000 (erp_master), got %v", merged.Props["creditLimit"])
	}
	if merged.Props["notes"] != "newer source note" {
		t.Fatalf("MOST_RECENT_EDIT notes expected 'newer source note', got %v", merged.Props["notes"])
	}
	if merged.Props["bankAccount"] != sealedSourceCipher {
		t.Fatalf("NON_NULL Cipher bankAccount expected opaque ciphertext %q, got %v", sealedSourceCipher, merged.Props["bankAccount"])
	}
	if merged.Props["secretAudit"] != "target-secret" {
		t.Fatalf("hidden CONFIDENTIAL property secretAudit must retain target value, got %v", merged.Props["secretAudit"])
	}

	// 3. Verify candidate row transitioned to MERGED with merge_id = rec.ID.
	candsMerged, err := store.ListEntityResolutionCandidates(ctx, "mdm_surv_test", "Supplier", "MERGED", 0, 10, 0)
	if err != nil || len(candsMerged) != 1 || candsMerged[0].MergeID != rec.ID {
		t.Fatalf("expected candidate row MERGED with merge_id=%s, got %+v err=%v", rec.ID, candsMerged, err)
	}

	// 4. Unmerge and verify candidate row automatically returns to PENDING_REVIEW with cleared merge_id.
	if _, err := merger.UnmergeObjects(ctx, alice, "mdm_surv_test", rec.ID, UnmergeObjectsRequest{Reason: "verified distinct"}); err != nil {
		t.Fatalf("UnmergeObjects failed: %v", err)
	}
	candsReopened, err := store.ListEntityResolutionCandidates(ctx, "mdm_surv_test", "Supplier", "PENDING_REVIEW", 0, 10, 0)
	if err != nil || len(candsReopened) != 1 || candsReopened[0].MergeID != "" {
		t.Fatalf("expected candidate row restored to PENDING_REVIEW after unmerge, got %+v err=%v", candsReopened, err)
	}
}
