// Package authztest gives tests an OpenFGA store of their own, with the model the platform is installed with.
package authztest

import (
	"context"
	"crypto/rand"
	"net/http"
	"os"
	"path/filepath"
	"runtime"
	"testing"

	"github.com/acme/ontology/internal/authz"
)

// Store creates a store on the server at url, the value of ONTO_TEST_FGA_URL, and deletes it after the test. Without a
// server the test is skipped.
func Store(t *testing.T, url string) *authz.OpenFGA {
	t.Helper()
	if url == "" {
		t.Skip("ONTO_TEST_FGA_URL not set")
	}
	_, here, _, _ := runtime.Caller(0)
	model, err := os.ReadFile(filepath.Join(filepath.Dir(here), "../../../deploy/openfga/model.json"))
	if err != nil {
		t.Fatal(err)
	}
	admin := &authz.Admin{APIURL: url}
	store, _, err := admin.EnsureStore(t.Context(), "test-"+rand.Text())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		req, err := http.NewRequestWithContext(context.Background(), http.MethodDelete, url+"/stores/"+store.ID, nil)
		if err != nil {
			return
		}
		if resp, err := http.DefaultClient.Do(req); err == nil {
			resp.Body.Close()
		}
	})
	modelID, _, err := admin.EnsureModel(t.Context(), store.ID, model)
	if err != nil {
		t.Fatal(err)
	}
	return authz.NewOpenFGA(url, store.ID, modelID)
}
