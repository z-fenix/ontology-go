package apidocs

import (
	"net/http"
	"os"
	"sort"
	"strings"
	"testing"

	"github.com/go-chi/chi/v5"
	"gopkg.in/yaml.v3"

	"github.com/acme/ontology/internal/action"
	"github.com/acme/ontology/internal/agent"
	"github.com/acme/ontology/internal/iam"
	"github.com/acme/ontology/internal/oms"
	"github.com/acme/ontology/internal/query"
)

// documentedOnly lists paths that are served outside the chi routers (obs.Handler serves
// /metrics in front of every service), so they are in the OpenAPI files but not in the walk.
var documentedOnly = map[string]bool{"/metrics": true}

var methods = map[string]bool{"get": true, "put": true, "post": true, "delete": true, "patch": true, "head": true, "options": true}

// specRoutes returns "METHOD path" for every operation in an OpenAPI file.
func specRoutes(t *testing.T, file string) map[string]bool {
	t.Helper()
	raw, err := os.ReadFile("../../api/openapi/" + file)
	if err != nil {
		t.Fatal(err)
	}
	var doc struct {
		OpenAPI string                    `yaml:"openapi"`
		Paths   map[string]map[string]any `yaml:"paths"`
	}
	if err := yaml.Unmarshal(raw, &doc); err != nil {
		t.Fatalf("%s: %v", file, err)
	}
	if !strings.HasPrefix(doc.OpenAPI, "3.1") {
		t.Errorf("%s: openapi = %q, want 3.1.x", file, doc.OpenAPI)
	}
	out := map[string]bool{}
	for path, item := range doc.Paths {
		for m := range item {
			if methods[m] {
				out[strings.ToUpper(m)+" "+path] = true
			}
		}
	}
	return out
}

// routerRoutes walks a chi router; prefix is the path it is mounted under.
func routerRoutes(t *testing.T, h http.Handler, prefix string) map[string]bool {
	t.Helper()
	r, ok := h.(chi.Routes)
	if !ok {
		t.Fatalf("%T is not a chi router", h)
	}
	out := map[string]bool{}
	err := chi.Walk(r, func(method, route string, _ http.Handler, _ ...func(http.Handler) http.Handler) error {
		p := strings.ReplaceAll(prefix+route, "/*/", "/")
		p = strings.TrimSuffix(p, "/*")
		for strings.Contains(p, "//") {
			p = strings.ReplaceAll(p, "//", "/")
		}
		if len(p) > 1 {
			p = strings.TrimSuffix(p, "/")
		}
		out[method+" "+p] = true
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	return out
}

func merge(sets ...map[string]bool) map[string]bool {
	out := map[string]bool{}
	for _, s := range sets {
		for k := range s {
			out[k] = true
		}
	}
	return out
}

func sorted(m map[string]bool) []string {
	out := make([]string, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	sort.Strings(out)
	return out
}

func compare(t *testing.T, file string, served map[string]bool) {
	t.Helper()
	documented := specRoutes(t, file)
	for _, r := range sorted(served) {
		if !documented[r] {
			t.Errorf("%s: route %q is served but not documented", file, r)
		}
	}
	for _, r := range sorted(documented) {
		path := r[strings.IndexByte(r, ' ')+1:]
		if !served[r] && !documentedOnly[path] {
			t.Errorf("%s: %q is documented but not served", file, r)
		}
	}
}

func TestOMSRoutesDocumented(t *testing.T) {
	compare(t, "oms.yaml", routerRoutes(t, oms.NewHandler(nil, nil, nil, nil).Routes(), ""))
}

func TestActionRoutesDocumented(t *testing.T) {
	served := merge(
		routerRoutes(t, (&action.Handler{}).Routes(), ""),
		// Mounted by cmd/action-service under this prefix (also on ONTO_FUNCTION_CALLBACK_ADDR).
		routerRoutes(t, action.NewFunctionCallbacks().Handler(), "/internal/function-reads"),
	)
	compare(t, "action.yaml", served)
}

func TestQueryRoutesDocumented(t *testing.T) {
	compare(t, "query.yaml", routerRoutes(t, (&query.Handler{}).Routes(), ""))
}

func TestAgentRoutesDocumented(t *testing.T) {
	compare(t, "agent.yaml", routerRoutes(t, (&agent.Handler{}).Routes(), ""))
}

func TestIAMRoutesDocumented(t *testing.T) {
	compare(t, "iam.yaml", routerRoutes(t, iam.NewHandler(&iam.Service{}).Routes(), ""))
}
