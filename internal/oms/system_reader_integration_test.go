//go:build integration

package oms

import (
	"strings"
	"testing"

	"github.com/acme/ontology/internal/platform/apperr"
	"github.com/acme/ontology/internal/serviceprincipal"
)

func TestIntegrationPublishRefusesAccountsThatAreNotGranted(t *testing.T) {
	ctx, pool, svc, store := setup(t)
	exec := func(sql string) {
		t.Helper()
		if _, err := pool.Exec(ctx, sql); err != nil {
			t.Fatalf("%s: %v", sql, err)
		}
	}
	clean := func() { _, _ = pool.Exec(ctx, `DELETE FROM iam."user" WHERE id = 'usr-oms-check'`) }
	clean()
	t.Cleanup(clean)
	exec(`INSERT INTO iam.organization (id, name, display_name) VALUES ('default', 'default', 'Default') ON CONFLICT (id) DO NOTHING`)

	source := files(woYAML(""), SourceFile{Path: "action.yaml", Content: `actionType:
  apiName: closeOrder
  parameters:
    id: { type: string, required: true }
  function:
    runtime: orders_fn
    ref: closeOrder
    systemReader:
      principalId: svc-oms-check
      objectTypes: { WorkOrder: [status] }
`})
	publish := func() error {
		_, err := svc.Publish(ctx, PublishInput{Ontology: "mro", GitCommit: "c", Actor: "u", Files: source})
		return err
	}
	refused := func(name string, err error, code, message string) {
		t.Helper()
		if err == nil || apperr.As(err).Code != code || !strings.Contains(err.Error(), message) {
			t.Errorf("%s: %v, want %s with %q", name, err, code, message)
		}
	}

	refused("nothing to check with", publish(), "IAM_UNAVAILABLE", "cannot be checked")
	svc.SetServicePrincipalChecker(store.MissingActiveServicePrincipals)
	svc.SetServicePrincipalGrants(serviceprincipal.NewPGResolver(pool).Ungranted)
	refused("unknown account", publish(), "AT017", "not an active service account")
	exec(`INSERT INTO iam."user" (id, org_id, username, display_name, kind) VALUES ('usr-oms-check', 'default', 'svc-oms-check', 'Check', 'SERVICE')`)
	refused("not granted", publish(), "AT017", `"svc-oms-check" (used by closeOrder) is not granted to ontology mro`)
	exec(`INSERT INTO iam.service_principal_grant (id, org_id, ontology, principal_id) VALUES ('spg-oms', 'default', 'other', 'usr-oms-check')`)
	refused("granted to another ontology", publish(), "AT017", "is not granted")
	exec(`UPDATE iam.service_principal_grant SET ontology = 'mro' WHERE id = 'spg-oms'`)
	if err := publish(); err != nil {
		t.Fatalf("granted: %v", err)
	}
	active, err := store.GetActiveCompiled(ctx, "mro")
	if err != nil || active.ActionTypes["closeOrder"].Function.SystemReader == nil || active.ActionTypes["closeOrder"].Function.SystemReader.PrincipalID != "svc-oms-check" {
		t.Errorf("the published version lost the declaration: %v", err)
	}

	if _, err := svc.CreateBranch(ctx, "mro", "draft", "alice"); err != nil {
		t.Fatal(err)
	}
	exec(`UPDATE iam."user" SET status = 'DISABLED' WHERE id = 'usr-oms-check'`)
	_, err = svc.PublishBranch(ctx, "mro", "draft", source, "alice")
	refused("branch, disabled account", err, "AT017", "not an active service account")
}
