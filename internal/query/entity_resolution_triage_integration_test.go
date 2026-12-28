//go:build integration

package query

import (
	"context"
	"fmt"
	"os"
	"testing"
	"testing/fstest"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/acme/ontology/internal/authz"
	"github.com/acme/ontology/internal/objstore"
	"github.com/acme/ontology/internal/platform/apperr"
	"github.com/acme/ontology/internal/spec"
	"github.com/acme/ontology/internal/tenant"
)

type triageAuthz struct {
	deny map[string]bool
}

func (a *triageAuthz) Check(_ context.Context, user, relation, object string) (bool, error) {
	if a.deny[user+"|"+relation+"|"+object] {
		return false, nil
	}
	return true, nil
}

func TestEntityResolutionBlockingTriageFingerprintAndStrictRLS(t *testing.T) {
	dsn := os.Getenv("ONTO_TEST_DSN")
	if dsn == "" {
		t.Skip("ONTO_TEST_DSN not set")
	}
	ctx := context.Background()
	pool, err := pgxpool.New(ctx, dsn)
	if err != nil {
		t.Fatal(err)
	}
	defer pool.Close()

	files, ld := spec.LoadFS(fstest.MapFS{
		"ontology.yaml": {Data: []byte(`ontology:
  apiName: mdm_triage_test
  displayName: MDM Triage Test
`)},
		"objects.yaml": {Data: []byte(`objectTypes:
  - apiName: Supplier
    primaryKey: id
    titleProperty: legalName
    authz:
      fgaType: supplier
      tuples: []
    entityResolution:
      enabled: true
      threshold: 0.72
      blockingKeys:
        - kind: EXACT
          property: countryCode
        - kind: NORMALIZED_PREFIX
          property: legalName
          prefixLength: 5
        - kind: TRIGRAM
          property: legalName
          minSimilarity: 0.35
      matchFields:
        - property: legalName
          matcher: jaro_winkler
          weight: 0.6
        - property: taxId
          matcher: exact
          weight: 0.4
    properties:
      id: { type: string, required: true }
      countryCode: { type: string, required: true }
      legalName: { type: string, required: true }
      taxId: { type: string, sensitivity: CONFIDENTIAL }
      regionNote: string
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
	for _, org := range []string{"org-mdm-a", "org-mdm-b"} {
		_ = tenant.WithTx(tenant.WithOrg(ctx, org), pool, func(tx pgx.Tx) error {
			_, _ = tx.Exec(ctx, `DELETE FROM edits.entity_resolution_candidate WHERE ontology = 'mdm_triage_test'`)
			return nil
		})
	}

	store := objstore.New(pool)
	seed := func(orgID string, edits []objstore.Edit) {
		t.Helper()
		octx := tenant.WithOrg(ctx, orgID)
		if err := tenant.WithTx(octx, pool, func(tx pgx.Tx) error {
			_, err := store.ApplyEdits(octx, tx, ont, edits)
			return err
		}); err != nil {
			t.Fatalf("seed %s: %v", orgID, err)
		}
	}

	// Seed 600 non-matching noise rows + 2 duplicate pairs in org-mdm-a (proving >500 scale) and 1 pair in org-mdm-b.
	editsA := make([]objstore.Edit, 0, 604)
	for i := 0; i < 600; i++ {
		pk := fmt.Sprintf("NOISE-%04d", i)
		c1 := 'A' + (i % 26)
		c2 := 'A' + ((i / 26) % 26)
		c3 := 'A' + ((i*7 + 3) % 26)
		c4 := 'A' + ((i*11 + 5) % 26)
		c5 := 'A' + ((i*13 + 7) % 26)
		editsA = append(editsA, objstore.Edit{
			Op: objstore.OpCreate, Ref: objstore.ObjectRef{Type: "Supplier", PK: pk},
			Changes: map[string]any{
				"id": pk, "countryCode": fmt.Sprintf("Z%03d", i),
				"legalName": fmt.Sprintf("%c%c%c%c%c%04d", c1, c2, c3, c4, c5, i), "taxId": fmt.Sprintf("NT-%04d", i),
			},
		})
	}
	editsA = append(editsA,
		objstore.Edit{
			Op: objstore.OpCreate, Ref: objstore.ObjectRef{Type: "Supplier", PK: "SUP-A1"},
			Changes: map[string]any{"id": "SUP-A1", "countryCode": "CN", "legalName": "Acme Aerospace Tech", "taxId": "TAX-900"},
		},
		objstore.Edit{
			Op: objstore.OpCreate, Ref: objstore.ObjectRef{Type: "Supplier", PK: "SUP-A2"},
			Changes: map[string]any{"id": "SUP-A2", "countryCode": "CN", "legalName": "Acme Aerospace Tech Co", "taxId": "TAX-900"},
		},
		objstore.Edit{
			Op: objstore.OpCreate, Ref: objstore.ObjectRef{Type: "Supplier", PK: "SUP-SEC1"},
			Changes: map[string]any{"id": "SUP-SEC1", "countryCode": "US", "legalName": "Orbital Dynamics LLC", "taxId": "TAX-777"},
		},
		objstore.Edit{
			Op: objstore.OpCreate, Ref: objstore.ObjectRef{Type: "Supplier", PK: "SUP-SEC2"},
			Changes: map[string]any{"id": "SUP-SEC2", "countryCode": "US", "legalName": "Orbital Dynamics Inc", "taxId": "TAX-777"},
		},
	)
	seed("org-mdm-a", editsA)

	seed("org-mdm-b", []objstore.Edit{
		{
			Op: objstore.OpCreate, Ref: objstore.ObjectRef{Type: "Supplier", PK: "SUP-B1"},
			Changes: map[string]any{"id": "SUP-B1", "countryCode": "DE", "legalName": "Nordic Steel GmbH", "taxId": "DE-55"},
		},
		{
			Op: objstore.OpCreate, Ref: objstore.ObjectRef{Type: "Supplier", PK: "SUP-B2"},
			Changes: map[string]any{"id": "SUP-B2", "countryCode": "DE", "legalName": "Nordic Steel GMBH", "taxId": "DE-55"},
		},
	})

	az := &triageAuthz{deny: map[string]bool{
		"user:bob|viewer|" + authz.ObjectName(tenant.WithOrg(ctx, "org-mdm-a"), "supplier", "SUP-SEC2"): true,
	}}
	svc := &Service{
		Ontologies: stubOntSource{ont: ont},
		Store:      store,
		Authz:      az,
		Clearances: authz.Clearances{},
	}

	aliceA := Caller{ID: "alice", OrgID: "org-mdm-a", Clearance: "CONFIDENTIAL"}
	bobA := Caller{ID: "bob", OrgID: "org-mdm-a", Clearance: "INTERNAL"} // can read INTERNAL legalName, cannot read CONFIDENTIAL taxId, cannot view SUP-SEC2
	carolB := Caller{ID: "carol", OrgID: "org-mdm-b", Clearance: "CONFIDENTIAL"}

	// 1. Scan org-mdm-a: scales past 500 objects (604 scanned) and persists both duplicate pairs.
	scanA, err := svc.ScanDuplicates(ctx, aliceA, "Supplier", DuplicateScanRequest{MaxObjects: 10000})
	if err != nil {
		t.Fatalf("ScanDuplicates org-mdm-a: %v", err)
	}
	if scanA.ScannedObjects != 604 || scanA.NewlyCreated != 2 {
		t.Fatalf("unexpected scanA result: %+v", scanA)
	}

	// 2. Strict RLS isolation: org-mdm-b sees 0 candidates before its own scan and only SUP-B1/SUP-B2 after scanning.
	listB0, err := svc.ListDuplicateCandidates(ctx, carolB, "Supplier", DuplicateCandidateListRequest{Status: "PENDING_REVIEW"})
	if err != nil {
		t.Fatalf("ListDuplicateCandidates org-mdm-b before scan: %v", err)
	}
	if len(listB0.Candidates) != 0 {
		t.Fatalf("expected strict RLS 0 candidates for org-mdm-b, got %d", len(listB0.Candidates))
	}
	if _, err := svc.ScanDuplicates(ctx, carolB, "Supplier", DuplicateScanRequest{}); err != nil {
		t.Fatalf("ScanDuplicates org-mdm-b: %v", err)
	}
	listB1, err := svc.ListDuplicateCandidates(ctx, carolB, "Supplier", DuplicateCandidateListRequest{Status: "PENDING_REVIEW"})
	if err != nil || len(listB1.Candidates) != 1 || listB1.Candidates[0].Left.PK != "SUP-B1" {
		t.Fatalf("unexpected org-mdm-b candidates: %+v err=%v", listB1, err)
	}

	// 3. Dual-side live security trimming & redacted property stripping for bobA:
	// bobA cannot see SUP-SEC2 -> entire (SUP-SEC1, SUP-SEC2) pair is dropped;
	// bobA lacks CONFIDENTIAL clearance -> taxId is redacted & omitted from fieldScores on (SUP-A1, SUP-A2).
	listBob, err := svc.ListDuplicateCandidates(ctx, bobA, "Supplier", DuplicateCandidateListRequest{Status: "PENDING_REVIEW"})
	if err != nil {
		t.Fatalf("ListDuplicateCandidates bobA: %v", err)
	}
	if len(listBob.Candidates) != 1 || listBob.Candidates[0].Left.PK != "SUP-A1" || listBob.Candidates[0].Right.PK != "SUP-A2" {
		t.Fatalf("expected bobA to see only SUP-A1/SUP-A2, got %+v", listBob.Candidates)
	}
	for _, fs := range listBob.Candidates[0].FieldScores {
		if fs.Property == "taxId" {
			t.Fatalf("redacted property taxId leaked into fieldScores for bobA: %+v", fs)
		}
	}
	if listBob.Candidates[0].Left.Properties["taxId"] != nil || listBob.Candidates[0].Right.Properties["taxId"] != nil {
		t.Fatalf("redacted property taxId value leaked in ObjectView for bobA")
	}

	// bobA attempting to dismiss unauthorized pair gets 404 CANDIDATE_NOT_FOUND (zero existence side-channel).
	if _, derr := svc.DismissDuplicateCandidate(ctx, bobA, "Supplier", DismissDuplicateCandidateRequest{
		LeftPK: "SUP-SEC1", RightPK: "SUP-SEC2", Reason: "probing",
	}); derr == nil || apperr.As(derr).Code != "CANDIDATE_NOT_FOUND" {
		t.Fatalf("expected 404 CANDIDATE_NOT_FOUND for unauthorized dismiss, got %v", derr)
	}

	// 4. Dismiss (SUP-A1, SUP-A2), verify repeat scan suppresses it, then modify SUP-A2.legalName and verify reactivation!
	dis, err := svc.DismissDuplicateCandidate(ctx, aliceA, "Supplier", DismissDuplicateCandidateRequest{
		LeftPK: "SUP-A2", RightPK: "SUP-A1", Reason: "separate subsidiaries",
	})
	if err != nil || dis.Status != "DISMISSED" || dis.LeftPK != "SUP-A1" || dis.RightPK != "SUP-A2" {
		t.Fatalf("unexpected dismiss result: %+v err=%v", dis, err)
	}
	scanRepeat, err := svc.ScanDuplicates(ctx, aliceA, "Supplier", DuplicateScanRequest{})
	if err != nil {
		t.Fatalf("repeat scan: %v", err)
	}
	if scanRepeat.SuppressedDismissed != 1 || scanRepeat.Reactivated != 0 {
		t.Fatalf("expected suppressedDismissed=1 reactivated=0, got %+v", scanRepeat)
	}

	// Update SUP-A2.legalName (still matching threshold, but different pair_fingerprint) -> triggers automatic reactivation!
	seed("org-mdm-a", []objstore.Edit{{
		Op: objstore.OpModify, Ref: objstore.ObjectRef{Type: "Supplier", PK: "SUP-A2"},
		Changes: map[string]any{"legalName": "Acme Aerospace Tech Ltd"},
	}})
	scanReact, err := svc.ScanDuplicates(ctx, aliceA, "Supplier", DuplicateScanRequest{})
	if err != nil {
		t.Fatalf("reactivation scan: %v", err)
	}
	if scanReact.Reactivated != 1 || scanReact.SuppressedDismissed != 0 {
		t.Fatalf("expected reactivated=1 suppressedDismissed=0 after property change, got %+v", scanReact)
	}
	listAfterReact, err := svc.ListDuplicateCandidates(ctx, aliceA, "Supplier", DuplicateCandidateListRequest{Status: "PENDING_REVIEW"})
	if err != nil || len(listAfterReact.Candidates) != 2 {
		t.Fatalf("expected 2 PENDING_REVIEW pairs for aliceA after reactivation, got %+v err=%v", listAfterReact, err)
	}

	// 5. Dry-Run PreviewEntityMerge for low-clearance bobA strips redacted taxId resolvedValue and leaves DB unchanged.
	prevBob, err := svc.PreviewEntityMerge(ctx, bobA, "Supplier", DuplicateMergePreviewRequest{
		TargetPK: "SUP-A1", SourcePKs: []string{"SUP-A2"},
	})
	if err != nil {
		t.Fatalf("PreviewEntityMerge bobA: %v", err)
	}
	foundTax := false
	for _, f := range prevBob.Fields {
		if f.Property == "taxId" {
			foundTax = true
			if !f.Redacted || f.ResolvedValue != nil || f.Strategy != "REDACTED_TARGET_RETENTION" {
				t.Fatalf("expected redacted taxId in preview to strip value, got %+v", f)
			}
		}
	}
	if !foundTax {
		t.Fatalf("expected taxId field in preview response: %+v", prevBob.Fields)
	}
	// Attempting explicit override of redacted taxId in preview is refused with 403 FIELD_NOT_PERMITTED.
	if _, ferr := svc.PreviewEntityMerge(ctx, bobA, "Supplier", DuplicateMergePreviewRequest{
		TargetPK: "SUP-A1", SourcePKs: []string{"SUP-A2"},
		FieldResolutions: map[string]any{"taxId": "FORGED"},
	}); ferr == nil || apperr.As(ferr).Code != "FIELD_NOT_PERMITTED" {
		t.Fatalf("expected 403 FIELD_NOT_PERMITTED for hidden preview override, got %v", ferr)
	}
}
