//go:build integration

package oms

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/acme/ontology/internal/auth"
	"github.com/acme/ontology/internal/objstore"
	"github.com/acme/ontology/internal/platform/apperr"
	"github.com/acme/ontology/internal/spec"
	"github.com/acme/ontology/internal/tenant"
)

const assetTypesYAML = `objectTypes:
  - apiName: Asset
    primaryKey: assetId
    titleProperty: assetId
    datasource: { connector: mro_db, table: public.assets }
    properties:
      assetId: { type: string, required: true }
      label: { type: string }
      qty: { type: integer }
      hours: integer
      builtOn: { type: date }
`

// proposeDrift asks for a proposal as an owner and returns the status and the decoded answer.
func proposeDrift(t *testing.T, h http.Handler, body string) (int, map[string]any) {
	t.Helper()
	req := httptest.NewRequest(http.MethodPost, "/api/v1/ontologies/mro/drift/propose", strings.NewReader(body))
	req.Header.Set("X-Actor", "alice")
	req.Header.Set("X-Actor-Groups", "onto-owners")
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	var out map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil {
		t.Fatalf("%d %s: %v", rec.Code, rec.Body, err)
	}
	return rec.Code, out
}

func driftSetup(t *testing.T, extra ...SourceFile) (context.Context, *Service, *Store, http.Handler, func(sql string) string) {
	t.Helper()
	ctx, pool, svc, store := setup(t)
	if _, err := pool.Exec(ctx, `TRUNCATE oms.branch_protection, oms.change_proposal, oms.proposal_review, oms.proposal_comment CASCADE`); err != nil {
		t.Fatal(err)
	}
	if _, err := svc.Publish(ctx, PublishInput{Ontology: "mro", Actor: "alice", Files: append([]SourceFile{
		{Path: "ontology.yaml", Content: ontologyYAML}, {Path: "assets.yaml", Content: assetTypesYAML},
	}, extra...)}); err != nil {
		t.Fatalf("%v %v", err, apperr.As(err).Details)
	}
	if _, err := svc.UpdateBranchProtection(ctx, "mro", BranchProtection{Mode: ProtectionProtected}, "alice"); err != nil {
		t.Fatal(err)
	}
	ctx = tenant.WithOrg(ctx, tenant.DefaultOrgID)
	ont, err := store.GetActiveCompiled(ctx, "mro")
	if err != nil {
		t.Fatal(err)
	}
	if err := tenant.WithTx(ctx, pool, func(tx pgx.Tx) error {
		_, err := objstore.New(pool).ApplyEdits(ctx, tx, ont, []objstore.Edit{{Op: objstore.OpCreate, Ref: objstore.ObjectRef{Type: "Asset", PK: "A-1"},
			Changes: map[string]any{"qty": int64(2147483647), "hours": int64(12), "builtOn": "2026-07-01"}}})
		return err
	}); err != nil {
		t.Fatal(err)
	}
	scalar := func(sql string) string {
		t.Helper()
		var v string
		if err := tenant.WithReadTx(ctx, pool, func(tx pgx.Tx) error { return tx.QueryRow(ctx, sql).Scan(&v) }); err != nil {
			t.Fatalf("%s: %v", sql, err)
		}
		return v
	}
	return ctx, svc, store, NewHandler(svc, store, auth.HeaderAuthenticator{}, []string{"onto-owners"}).Routes(), scalar
}

func TestDriftProposalThatWidensTypesCanBeMerged(t *testing.T) {
	t.Run("without migrations", func(t *testing.T) {
		if file := testWideningDriftProposal(t); file != "migrations.yaml" {
			t.Errorf("migrations are in %q", file)
		}
	})
	t.Run("with a file of migrations", func(t *testing.T) {
		file := testWideningDriftProposal(t, SourceFile{Path: "changes.yaml", Content: "migrations:\n  - { type: backfill, objectType: Asset, property: qty, default: 0 }\n"})
		if file != "changes.yaml" {
			t.Errorf("migrations are in %q", file)
		}
	})
	t.Run("with another file of that name", func(t *testing.T) {
		file := testWideningDriftProposal(t, SourceFile{Path: "migrations.yaml", Content: "valueTypes:\n  - { apiName: HoursValue, baseType: integer }\n"})
		if file != "migrations-2.yaml" {
			t.Errorf("migrations are in %q", file)
		}
	})
}

// testWideningDriftProposal merges two proposals that widen types and returns the file that got the migrations.
func testWideningDriftProposal(t *testing.T, extra ...SourceFile) string {
	t.Helper()
	ctx, svc, store, h, scalar := driftSetup(t, extra...)
	status, out := proposeDrift(t, h, `{"objectType":"Asset","submitImmediately":true,"extraColumns":["serial_no"],
		"sourceColumnTypes":{"serial_no":"text","qty":"bigint","hours":"numeric(12,2)","built_on":"timestamp without time zone","label":"integer"}}`)
	if status != http.StatusCreated {
		t.Fatalf("%d %v", status, out)
	}
	migrationFile, _ := out["migrationFile"].(string)
	if diff, _ := out["unifiedDiff"].(string); migrationFile == "" || !strings.Contains(diff, "+++ b/"+migrationFile) || !strings.Contains(diff, "castProperty") {
		t.Errorf("the diff does not show the migrations: %s", diff)
	}
	widened, _ := out["widenedProperties"].([]any)
	if len(widened) != 3 {
		t.Errorf("widened = %v, want qty, hours, and builtOn", widened)
	}
	raw, _ := json.Marshal(out["unproposedColumns"])
	if s := string(raw); !strings.Contains(s, `"column":"label"`) || !strings.Contains(s, `"fromType":"string"`) || !strings.Contains(s, `"toType":"integer"`) || !strings.Contains(s, "reason") {
		t.Errorf("unproposed columns = %s, want label (string -> integer)", s)
	}
	proposal, _ := out["proposal"].(map[string]any)
	if desc, _ := proposal["description"].(string); !strings.Contains(desc, "label") {
		t.Errorf("the description does not tell the reviewers about label: %q", desc)
	}

	id, _ := proposal["id"].(string)
	if _, err := svc.MergeProposal(ctx, "mro", id, MergeProposalInput{AcknowledgeBreaking: true, Justification: "the source column was widened"}, auth.Principal{ID: "alice"}); err != nil {
		t.Fatalf("merge: %v %v", err, apperr.As(err).Details)
	}
	ont, err := store.GetActiveCompiled(ctx, "mro")
	if err != nil {
		t.Fatal(err)
	}
	props := ont.ObjectTypes["Asset"].Properties
	if props["qty"].Type.Base != spec.TLong || props["hours"].Type.String() != "decimal(12,2)" || props["builtOn"].Type.Base != spec.TTimestamp || props["serialNo"] == nil {
		t.Errorf("after the merge: qty %s, hours %s, builtOn %s, serialNo %v", props["qty"].Type, props["hours"].Type, props["builtOn"].Type, props["serialNo"])
	}
	if got := scalar(`SELECT string_agg(column_name || ' ' || data_type, ', ' ORDER BY column_name) FROM information_schema.columns
		WHERE table_schema = 'obj' AND table_name = 'mro__asset' AND column_name IN ('qty', 'hours', 'built_on')`); got != "built_on timestamp with time zone, hours numeric, qty bigint" {
		t.Errorf("columns = %s", got)
	}
	if got := scalar(`SELECT qty || ' ' || hours || ' ' || to_char(built_on AT TIME ZONE 'UTC', 'YYYY-MM-DD"T"HH24:MI:SS"Z"') FROM obj.mro__asset WHERE asset_id = 'A-1'`); got != "2147483647 12.00 2026-07-01T00:00:00Z" {
		t.Errorf("stored values = %s", got)
	}

	// The same property can be widened again: the migration of the first time is still in the sources.
	status, out = proposeDrift(t, h, `{"objectType":"Asset","submitImmediately":true,"sourceColumnTypes":{"qty":"double precision"}}`)
	if status != http.StatusCreated {
		t.Fatalf("%d %v", status, out)
	}
	proposal, _ = out["proposal"].(map[string]any)
	id, _ = proposal["id"].(string)
	if _, err := svc.MergeProposal(ctx, "mro", id, MergeProposalInput{AcknowledgeBreaking: true, Justification: "the source column was widened"}, auth.Principal{ID: "alice"}); err != nil {
		t.Fatalf("second merge: %v %v", err, apperr.As(err).Details)
	}
	if ont, err = store.GetActiveCompiled(ctx, "mro"); err != nil || ont.ObjectTypes["Asset"].Properties["qty"].Type.Base != spec.TDouble {
		t.Fatalf("after the second merge: %v", err)
	}
	casts := 0
	for _, m := range ont.Migrations {
		if m.Type == spec.MigCastProperty && m.Property == "qty" {
			casts++
		}
	}
	if casts != 1 {
		t.Errorf("%d castProperty migrations for qty, want 1", casts)
	}
	return migrationFile
}

func TestDriftWithoutAMigrationIsReportedInsteadOfProposed(t *testing.T) {
	ctx, _, store, h, _ := driftSetup(t)
	status, out := proposeDrift(t, h, `{"objectType":"Asset","sourceColumnTypes":{"label":"integer"}}`)
	raw, _ := json.Marshal(out)
	if status != http.StatusBadRequest || out["errorCode"] != "NO_DRIFT_CHANGES" || !strings.Contains(string(raw), "label") {
		t.Errorf("%d %s, want an error that names label", status, raw)
	}
	branches, err := store.ListBranches(ctx, "mro")
	if err != nil {
		t.Fatal(err)
	}
	for _, b := range branches {
		if b.Name != MainBranch {
			t.Errorf("branch %s was created", b.Name)
		}
	}
}
