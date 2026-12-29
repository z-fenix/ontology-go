//go:build integration

package oms

import (
	"strings"
	"testing"

	"github.com/acme/ontology/internal/platform/apperr"
	"github.com/acme/ontology/internal/serviceprincipal"
)

func TestIntegrationPublishRefusesAccountsThatAreNotGranted(t *testing.T) {
	for name, c := range map[string]struct{ rule, usedBy, declaration string }{
		"function reads as the account": {"AT017", "closeOrder", `actionType:
  apiName: closeOrder
  parameters:
    id: { type: string, required: true }
  function:
    runtime: orders_fn
    ref: closeOrder
    systemReader:
      principalId: svc-oms-check
      objectTypes: { WorkOrder: [status] }
`},
		"event subscription": {"ES001", "orderChanges", `eventSubscriptions:
  - apiName: orderChanges
    objectType: WorkOrder
    principalId: svc-oms-check
    events: [ADDED]
    target: { webhook: orderHook }
`},
		"disabled event subscription": {"ES001", "orderChanges", `eventSubscriptions:
  - apiName: orderChanges
    enabled: false
    objectType: WorkOrder
    principalId: svc-oms-check
    events: [ADDED]
    target: { webhook: orderHook }
`},
	} {
		t.Run(name, func(t *testing.T) { publishNeedsGrant(t, c.rule, c.usedBy, c.declaration) })
	}
}

// publishNeedsGrant publishes a declaration that reads as the account svc-oms-check.
func publishNeedsGrant(t *testing.T, rule, usedBy, declaration string) {
	ctx, pool, svc, store := setup(t)
	exec := func(sql string) {
		t.Helper()
		if _, err := pool.Exec(ctx, sql); err != nil {
			t.Fatalf("%s: %v", sql, err)
		}
	}
	clean := func() {
		_, _ = pool.Exec(ctx, `DELETE FROM iam."user" WHERE id = 'usr-oms-check'`)
		_, _ = pool.Exec(ctx, `DELETE FROM iam.organization WHERE id = 'oms-other'`)
	}
	clean()
	t.Cleanup(clean)
	exec(`INSERT INTO iam.organization (id, name, display_name) VALUES ('default', 'default', 'Default') ON CONFLICT (id) DO NOTHING`)

	hook := SourceFile{Path: "hook.yaml", Content: "webhooks:\n  - name: orderHook\n    url: \"https://orders.internal/events\"\n"}
	source := files(woYAML(""), hook, SourceFile{Path: "declaration.yaml", Content: declaration})
	publish := func() error {
		_, err := svc.Publish(ctx, PublishInput{Ontology: "mro", GitCommit: "c", Actor: "u", Files: source})
		return err
	}
	publishBranch := func() error {
		changed := files(woYAML("    note: { type: string }\n"), source[2:]...)
		_, err := svc.PublishBranch(ctx, "mro", "draft", changed, "alice")
		return err
	}
	refused := func(name string, err error, code, message string) {
		t.Helper()
		if err == nil || apperr.As(err).Code != code || !strings.Contains(err.Error(), message) {
			t.Errorf("%s: %v, want %s with %q", name, err, code, message)
		}
	}
	notActive := `"svc-oms-check" (used by ` + usedBy + `) is not an active service account`
	notGranted := `"svc-oms-check" (used by ` + usedBy + `) is not granted to ontology mro`

	refused("nothing to check with", publish(), "IAM_UNAVAILABLE", "cannot be checked")
	svc.SetServicePrincipalChecker(store.MissingActiveServicePrincipals)
	refused("nothing to check grants with", publish(), "IAM_UNAVAILABLE", "cannot be checked")
	svc.SetServicePrincipalGrants(serviceprincipal.NewPGResolver(pool).Ungranted)
	refused("unknown account", publish(), rule, notActive)

	exec(`INSERT INTO iam.organization (id, name, display_name) VALUES ('oms-other', 'oms-other', 'Other')`)
	exec(`INSERT INTO iam."user" (id, org_id, username, display_name, kind) VALUES ('usr-oms-check', 'oms-other', 'svc-oms-check', 'Check', 'SERVICE')`)
	exec(`INSERT INTO iam.service_principal_grant (id, org_id, ontology, principal_id) VALUES ('spg-oms-other', 'oms-other', 'mro', 'usr-oms-check')`)
	refused("account of another organization", publish(), rule, notActive)
	exec(`UPDATE iam."user" SET org_id = 'default' WHERE id = 'usr-oms-check'`)
	refused("granted in another organization only", publish(), rule, notGranted)

	exec(`INSERT INTO iam.service_principal_grant (id, org_id, ontology, principal_id) VALUES ('spg-oms', 'default', 'other', 'usr-oms-check')`)
	refused("granted to another ontology", publish(), rule, notGranted)
	exec(`UPDATE iam.service_principal_grant SET ontology = 'mro' WHERE id = 'spg-oms'`)
	if err := publish(); err != nil {
		t.Fatalf("granted: %v", err)
	}
	active, err := store.GetActiveCompiled(ctx, "mro")
	if err != nil {
		t.Fatal(err)
	}
	if rule == "AT017" && (active.ActionTypes[usedBy].Function.SystemReader == nil || active.ActionTypes[usedBy].Function.SystemReader.PrincipalID != "svc-oms-check") {
		t.Error("the published version lost the declaration")
	}

	if _, err := svc.CreateBranch(ctx, "mro", "draft", "alice"); err != nil {
		t.Fatal(err)
	}
	if err := publishBranch(); err != nil {
		t.Errorf("branch, granted: %v", err)
	}
	exec(`DELETE FROM iam.service_principal_grant WHERE id = 'spg-oms'`)
	refused("grant revoked", publish(), rule, notGranted)
	refused("branch, grant revoked", publishBranch(), rule, notGranted)
	exec(`UPDATE iam."user" SET status = 'DISABLED' WHERE id = 'usr-oms-check'`)
	refused("branch, disabled account", publishBranch(), rule, notActive)
}
