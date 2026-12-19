//go:build integration

package pkgbundle_test

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"io/fs"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/acme/ontology/internal/auth"
	"github.com/acme/ontology/internal/oms"
)

// server is an OMS on an empty database.
type server struct {
	http.Handler
	pool *pgxpool.Pool
}

func newServer(t *testing.T) *server {
	t.Helper()
	dsn := os.Getenv("ONTO_TEST_DSN")
	if dsn == "" {
		t.Skip("ONTO_TEST_DSN not set")
	}
	ctx := context.Background()
	pool, err := pgxpool.New(ctx, dsn)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(pool.Close)
	for _, stmt := range []string{
		`TRUNCATE oms.branch, oms.ontology_version, oms.type_registry, oms.applied_migration, oms.package_install, oms.function_runtime CASCADE`,
		`DELETE FROM oms.ontology`,
		`DROP SCHEMA IF EXISTS obj CASCADE`,
		`CREATE SCHEMA obj`,
	} {
		if _, err := pool.Exec(ctx, stmt); err != nil {
			t.Fatalf("%v\n%s", err, stmt)
		}
	}
	store := oms.NewStore(pool)
	return &server{oms.NewHandler(oms.NewService(store), store, auth.HeaderAuthenticator{}, []string{"onto-owners"}).Routes(), pool}
}

// call sends a request as an owner of an organization and decodes the JSON answer into out.
func (s *server) call(t *testing.T, org, method, path string, body, out any) *httptest.ResponseRecorder {
	t.Helper()
	raw, err := json.Marshal(body)
	if err != nil {
		t.Fatal(err)
	}
	req := httptest.NewRequest(method, "/api/v1"+path, bytes.NewReader(raw))
	for k, v := range map[string]string{"Content-Type": "application/json", "X-Actor": "ann", "X-Actor-Groups": "onto-owners", "X-Org-Id": org} {
		req.Header.Set(k, v)
	}
	w := httptest.NewRecorder()
	s.ServeHTTP(w, req)
	if out != nil {
		if w.Code/100 != 2 {
			t.Fatalf("%s %s = %d %s", method, path, w.Code, w.Body)
		}
		if err := json.Unmarshal(w.Body.Bytes(), out); err != nil {
			t.Fatalf("%s %s: %v", method, path, err)
		}
	}
	return w
}

// sources reads the YAML files of an example.
func sources(t *testing.T, dir string) []oms.SourceFile {
	t.Helper()
	var out []oms.SourceFile
	err := filepath.WalkDir(dir, func(path string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() && (d.Name() == "evals" || d.Name() == "functions") {
			if err == nil {
				err = filepath.SkipDir
			}
			return err
		}
		if filepath.Ext(path) != ".yaml" {
			return nil
		}
		raw, err := os.ReadFile(path)
		rel, _ := filepath.Rel(dir, path)
		out = append(out, oms.SourceFile{Path: filepath.ToSlash(rel), Content: string(raw)})
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	return out
}

// tables returns how many object tables an ontology has.
func (s *server) tables(t *testing.T, ontology string) (n int) {
	t.Helper()
	if err := s.pool.QueryRow(context.Background(), `SELECT count(*) FROM information_schema.tables WHERE table_schema = 'obj' AND starts_with(table_name, $1)`,
		ontology+"__").Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n
}

// counts returns how many definitions of each kind an active ontology has.
func (s *server) counts(t *testing.T, org, ontology string) map[string]int {
	t.Helper()
	compiled := map[string]json.RawMessage{}
	s.call(t, org, http.MethodGet, "/ontologies/"+ontology+"/compiled", nil, &compiled)
	out := map[string]int{}
	for _, kind := range []string{"objectTypes", "linkTypes", "actionTypes", "functionTypes", "automationTypes", "objectViews", "workshopApps", "writebackSinks", "webhooks"} {
		var defs map[string]any
		if err := json.Unmarshal(compiled[kind], &defs); compiled[kind] != nil && err != nil {
			t.Fatalf("%s: %v", kind, err)
		}
		out[kind] = len(defs)
	}
	return out
}

type installed struct {
	Install *struct{ PackageName, TargetOntology, OrgID string }
	Publish struct {
		Version int64
		Status  string
	}
	Runtimes []string
}

// Every example can be exported by one organization and installed by another under a new name and with its own addresses.
func TestPackagesMoveExamplesBetweenOrganizations(t *testing.T) {
	s := newServer(t)
	for _, ex := range []struct{ dir, ontology, connector, binding string }{
		{"ontology", "mro", "mro_db", "dsnRef"},
		{"supply-chain", "supply_chain", "carrier_api", "baseUrl"},
		{"enterprise-agent", "enterprise_agent", "workbench_db", "dsnRef"},
	} {
		t.Run(ex.ontology, func(t *testing.T) {
			s.call(t, "default", http.MethodPost, "/ontologies/"+ex.ontology+"/versions", map[string]any{"gitCommit": "test", "files": sources(t, "../../examples/"+ex.dir)}, &map[string]any{})
			s.call(t, "default", http.MethodPut, "/ontologies/"+ex.ontology+"/runtimes/example_fn", map[string]any{"baseUrl": "http://functions.example:9000", "status": "ACTIVE"}, &map[string]any{})

			w := s.call(t, "default", http.MethodPost, "/packages/export", map[string]any{"ontology": ex.ontology, "packageName": ex.ontology + "-kit", "packageVersion": "2.1.0"}, nil)
			if w.Code != http.StatusOK || w.Header().Get("X-Package-Checksum") == "" {
				t.Fatalf("export = %d %s", w.Code, w.Body)
			}
			archive := base64.StdEncoding.EncodeToString(w.Body.Bytes())

			target := ex.ontology + "_copy"
			binding := "connector." + ex.connector + "." + ex.binding
			var preview struct {
				ChecksumVerified, TargetExists bool
				Bindings                       []struct{ Key string }
			}
			s.call(t, "acme", http.MethodPost, "/packages/inspect", map[string]any{"archiveBase64": archive, "targetOntology": target}, &preview)
			var keys []string
			for _, b := range preview.Bindings {
				keys = append(keys, b.Key)
			}
			if slots := strings.Join(keys, " "); !preview.ChecksumVerified || preview.TargetExists || !strings.Contains(slots, binding) || !strings.Contains(slots, "runtime.example_fn.endpoint") {
				t.Errorf("inspect = %+v", preview)
			}

			install := map[string]any{"archiveBase64": archive, "targetOntology": target, "dryRun": true,
				"bindings": map[string]string{binding: "http://acme.example/source", "runtime.example_fn.endpoint": "http://functions.acme.example:9000"}}
			var res installed
			s.call(t, "acme", http.MethodPost, "/packages/install", install, &res)
			if res.Install != nil || s.tables(t, target) != 0 {
				t.Errorf("a dry run installed something: %+v", res)
			}

			install["dryRun"] = false
			res = installed{}
			s.call(t, "acme", http.MethodPost, "/packages/install", install, &res)
			if res.Install == nil || res.Install.OrgID != "acme" || res.Install.PackageName != ex.ontology+"-kit" || res.Publish.Version != 1 || strings.Join(res.Runtimes, " ") != "example_fn" {
				t.Fatalf("install = %+v", res)
			}
			want, got := s.counts(t, "default", ex.ontology), s.counts(t, "acme", target)
			for kind, n := range want {
				if got[kind] != n {
					t.Errorf("%d %s installed, want %d", got[kind], kind, n)
				}
			}
			if want["objectTypes"] == 0 || want["objectViews"] == 0 || want["writebackSinks"] == 0 {
				t.Errorf("%s has %v", ex.ontology, want)
			}
			if n := s.tables(t, target); n == 0 || n != s.tables(t, ex.ontology) {
				t.Errorf("%d object tables, want %d", n, s.tables(t, ex.ontology))
			}
			var compiled struct {
				Connectors map[string]map[string]any
			}
			s.call(t, "acme", http.MethodGet, "/ontologies/"+target+"/compiled", nil, &compiled)
			if got := compiled.Connectors[ex.connector][ex.binding]; got != "http://acme.example/source" {
				t.Errorf("connector %s = %v", ex.connector, got)
			}
			if w := s.call(t, "default", http.MethodGet, "/ontologies/"+target+"/compiled", nil, nil); w.Code != http.StatusNotFound {
				t.Errorf("the exporting organization reads the installed ontology: %d", w.Code)
			}

			var list struct {
				Packages []struct{ TargetOntology string }
			}
			s.call(t, "acme", http.MethodGet, "/packages?targetOntology="+target, nil, &list)
			if len(list.Packages) != 1 {
				t.Errorf("acme lists %+v", list)
			}
			s.call(t, "default", http.MethodGet, "/packages?targetOntology="+target, nil, &list)
			if len(list.Packages) != 0 {
				t.Errorf("the exporting organization lists %+v", list)
			}
		})
	}
}

// An archive that was changed after the export is refused.
func TestInstallRefusesAlteredPackages(t *testing.T) {
	s := newServer(t)
	s.call(t, "default", http.MethodPost, "/ontologies/mro/versions", map[string]any{"gitCommit": "test", "files": sources(t, "../../examples/ontology")}, &map[string]any{})
	w := s.call(t, "default", http.MethodPost, "/packages/export", map[string]any{"ontology": "mro"}, nil)
	archive := w.Body.Bytes()
	archive[len(archive)/2] ^= 0xff
	w = s.call(t, "acme", http.MethodPost, "/packages/install", map[string]any{"archiveBase64": base64.StdEncoding.EncodeToString(archive), "targetOntology": "mro_copy"}, nil)
	if w.Code != http.StatusBadRequest || !strings.Contains(w.Body.String(), "INVALID_PACKAGE") {
		t.Errorf("install = %d %s", w.Code, w.Body)
	}
	if n := s.tables(t, "mro_copy"); n != 0 {
		t.Errorf("%d object tables were created", n)
	}
}
