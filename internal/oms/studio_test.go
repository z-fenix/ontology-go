package oms

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/go-chi/chi/v5"
)

func TestUnifiedDiffFilesAndTarGzExport(t *testing.T) {
	base := []SourceFile{
		{Path: "ontology.yaml", Content: "ontology:\n  apiName: mro\n  displayName: MRO\n"},
		{Path: "obsolete.yaml", Content: "old: true\n"},
	}
	head := []SourceFile{
		{Path: "ontology.yaml", Content: "ontology:\n  apiName: mro\n  displayName: Aviation MRO\n"},
		{Path: "views/aircraft-view.yaml", Content: "objectView:\n  apiName: aircraft360\n  objectType: Aircraft\n"},
	}

	patch := UnifiedDiffFiles(base, head)
	for _, want := range []string{
		"diff --git a/ontology.yaml b/ontology.yaml",
		"-  displayName: MRO",
		"+  displayName: Aviation MRO",
		"diff --git a/obsolete.yaml b/obsolete.yaml",
		"deleted file mode 100644",
		"diff --git a/views/aircraft-view.yaml b/views/aircraft-view.yaml",
		"new file mode 100644",
		"+  apiName: aircraft360",
	} {
		if !strings.Contains(patch, want) {
			t.Errorf("patch missing %q:\n%s", want, patch)
		}
	}

	tgz, err := BuildSourceTarGz("mro", head)
	if err != nil {
		t.Fatalf("BuildSourceTarGz: %v", err)
	}
	gr, err := gzip.NewReader(bytes.NewReader(tgz))
	if err != nil {
		t.Fatalf("gzip.NewReader: %v", err)
	}
	defer gr.Close()
	tr := tar.NewReader(gr)
	got := map[string]string{}
	for {
		hdr, err := tr.Next()
		if err == io.EOF {
			break
		}
		if err != nil {
			t.Fatalf("tar.Next: %v", err)
		}
		b, err := io.ReadAll(tr)
		if err != nil {
			t.Fatalf("read tar entry: %v", err)
		}
		got[hdr.Name] = string(b)
	}
	if got["mro/ontology.yaml"] != head[0].Content {
		t.Fatalf("unexpected mro/ontology.yaml: %q", got["mro/ontology.yaml"])
	}
	if got["mro/views/aircraft-view.yaml"] != head[1].Content {
		t.Fatalf("unexpected mro/views/aircraft-view.yaml: %q", got["mro/views/aircraft-view.yaml"])
	}
}

func TestBranchSlashMiddlewareRouting(t *testing.T) {
	r := chi.NewRouter()
	r.Use(branchSlashMiddleware)
	var gotBranch, gotRoute string
	r.Get("/api/v1/ontologies/{ont}/branches/{branch}", func(w http.ResponseWriter, r *http.Request) {
		gotRoute, gotBranch = "get", branchParam(r)
		w.WriteHeader(http.StatusOK)
	})
	r.Get("/api/v1/ontologies/{ont}/branches/{branch}/files", func(w http.ResponseWriter, r *http.Request) {
		gotRoute, gotBranch = "files", branchParam(r)
		w.WriteHeader(http.StatusOK)
	})
	r.Post("/api/v1/ontologies/{ont}/branches/{branch}/validate", func(w http.ResponseWriter, r *http.Request) {
		gotRoute, gotBranch = "validate", branchParam(r)
		w.WriteHeader(http.StatusOK)
	})

	cases := []struct {
		method, url, wantRoute, wantBranch string
	}{
		{http.MethodGet, "/api/v1/ontologies/mro/branches/feat/studio-e2e/files", "files", "feat/studio-e2e"},
		{http.MethodGet, "/api/v1/ontologies/mro/branches/feat%2Fstudio-e2e/files", "files", "feat/studio-e2e"},
		{http.MethodPost, "/api/v1/ontologies/mro/branches/team/sub/feat/validate", "validate", "team/sub/feat"},
		{http.MethodGet, "/api/v1/ontologies/mro/branches/feat/studio-e2e", "get", "feat/studio-e2e"},
		{http.MethodGet, "/api/v1/ontologies/mro/branches/plain-branch/files", "files", "plain-branch"},
	}
	for _, tc := range cases {
		gotRoute, gotBranch = "", ""
		req := httptest.NewRequest(tc.method, tc.url, nil)
		rec := httptest.NewRecorder()
		r.ServeHTTP(rec, req)
		if rec.Code != http.StatusOK || gotRoute != tc.wantRoute || gotBranch != tc.wantBranch {
			t.Errorf("%s %s -> status=%d route=%q branch=%q, want 200 %q %q",
				tc.method, tc.url, rec.Code, gotRoute, gotBranch, tc.wantRoute, tc.wantBranch)
		}
	}
}
