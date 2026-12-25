//go:build integration

package action

import (
	"net/http"
	"strings"
	"testing"

	"github.com/acme/ontology/internal/authz"
	"github.com/acme/ontology/internal/objstore"
	"github.com/acme/ontology/internal/spec"
)

// The state of an erased object is gone, so that nobody can be checked against it. The merger is told why the merge
// stays; to others it does not exist.
func TestIntegrationUnmergeOfAnErasedObject(t *testing.T) {
	for _, pk := range []string{"M-1", "M-2"} {
		t.Run(pk, func(t *testing.T) {
			f := newMergeFixture(t)
			f.access.siteObjects = map[string]bool{"material:M-1": true, "material:M-2": true}
			site := func(pk string) authz.Tuple {
				return authz.Tuple{User: "site:SHA", Relation: "site", Object: "material:" + pk}
			}
			f.access.tuples = map[authz.Tuple]bool{site("M-1"): true, site("M-2"): true}
			f.ont.ObjectTypes["Material"].RestrictedView = &spec.RestrictedViewPolicy{Rules: []spec.RestrictedViewRule{{Expr: "leadDays < 100"}}}
			id := f.merged(nil)
			delete(f.access.tuples, site("M-2"))
			delete(f.access.tuples, site(pk))
			if _, err := f.store.EraseObject(f.ctx, f.pool, f.ont, "Material", pk, objstore.ErasureOptions{ReceiptID: "ers_test", Actor: "root", SuppressResync: true}); err != nil {
				t.Fatal(err)
			}
			if status, code, raw := f.unmerge(id, false, "alice"); status != http.StatusConflict || code != "OBJECT_PHYSICALLY_ERASED" {
				t.Errorf("unmerge = %d %s", status, raw)
			}
			f.refusedAsUnknown(id, "bob")
			if _, _, raw := f.call("GET", "/merges", nil, "alice"); !strings.Contains(raw, `"erasedPks":["`+pk+`"]`) {
				t.Errorf("ledger = %s", raw)
			}
		})
	}
}
