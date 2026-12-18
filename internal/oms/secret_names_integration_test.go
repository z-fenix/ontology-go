//go:build integration

package oms

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/acme/ontology/internal/auth"
	"github.com/acme/ontology/internal/secrets"
)

// A connector's dsnRef may name a secret with slashes (vault://mro/db). Some proxies decode them in the path.
func TestSecretNamesMayHaveSlashes(t *testing.T) {
	ctx, pool, svc, store := setup(t)
	vault, err := secrets.NewStore(pool, []byte(strings.Repeat("k", 32)))
	if err != nil {
		t.Fatal(err)
	}
	clean := func() { _, _ = pool.Exec(ctx, `DELETE FROM oms.tenant_secret WHERE name LIKE 'mro/%'`) }
	clean()
	t.Cleanup(clean)
	hd := NewHandler(svc, store, auth.HeaderAuthenticator{}, []string{"onto-owners"})
	hd.SetSecrets(&secrets.Provider{BuiltIn: vault}, nil)
	h := hd.Routes()
	call := func(method, path, body string) (int, string) {
		req := httptest.NewRequest(method, "/api/v1/secrets/"+path, strings.NewReader(body))
		req.Header.Set("X-Actor", "ann")
		req.Header.Set("X-Actor-Groups", "onto-owners")
		w := httptest.NewRecorder()
		h.ServeHTTP(w, req)
		return w.Code, w.Body.String()
	}
	for _, path := range []string{"mro%2Fdb", "mro/db", "mro/eu/db"} {
		name := strings.ReplaceAll(path, "%2F", "/")
		if code, body := call(http.MethodPut, path, `{"value":"address"}`); code != http.StatusOK {
			t.Errorf("set %s = %d %s", path, code, body)
			continue
		}
		if got, err := vault.Resolve(ctx, name, "test", "test"); err != nil || got != "address" {
			t.Errorf("%s = %q, %v", name, got, err)
		}
		if code, body := call(http.MethodDelete, path, ""); code != http.StatusOK {
			t.Errorf("delete %s = %d %s", path, code, body)
		}
		if _, err := vault.Version(ctx, name); err == nil {
			t.Errorf("%s is still there", name)
		}
	}
}
