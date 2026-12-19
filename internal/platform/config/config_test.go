package config

import (
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
)

const sample = `
ontology: mro
server:
  addr: ":9000"
db:
  dsn: postgres://file
oms:
  url: http://oms:8080
  ownerGroups: [ontology-admins, platform]
fga:
  storeId: 01HSTORE
  syncInterval: 5s
function:
  callbackUrl: http://action:8081
  runtimes:
    typescript: http://ts:9200
    python: http://py:9100
rateLimit: 60/10
rateLimitActions:
  groundAircraft: "2"
otel:
  sampleRatio: 0.25
  insecure: true
vault:
  addr: https://vault:8200
  roleId: role
sources:
  mro-db:
    dsn: postgres://source
env:
  SOME_OTHER_VAR: verbatim
services:
  mcp-server:
    server:
      addr: ":8083"
`

func TestParseMapping(t *testing.T) {
	got, err := Parse([]byte(sample), "action-service")
	if err != nil {
		t.Fatal(err)
	}
	want := [][2]string{
		{"ONTO_ONTOLOGY", "mro"},
		{"ONTO_SERVER_ADDR", ":9000"},
		{"ONTO_DB_DSN", "postgres://file"},
		{"ONTO_OMS_URL", "http://oms:8080"},
		{"ONTO_OMS_OWNER_GROUPS", "ontology-admins,platform"},
		{"ONTO_FGA_STORE_ID", "01HSTORE"},
		{"ONTO_FGA_SYNC_INTERVAL", "5s"},
		{"ONTO_FUNCTION_CALLBACK_URL", "http://action:8081"},
		{"ONTO_FUNCTION_RUNTIMES", "python=http://py:9100,typescript=http://ts:9200"},
		{"ONTO_RATE_LIMIT", "60/10"},
		{"ONTO_RATE_LIMIT_ACTIONS", "groundAircraft=2"},
		{"ONTO_OTEL_SAMPLE_RATIO", "0.25"},
		{"ONTO_OTEL_INSECURE", "true"},
		{"VAULT_ADDR", "https://vault:8200"},
		{"VAULT_ROLE_ID", "role"},
		{"ONTO_SOURCE_MRO_DB_DSN", "postgres://source"},
		{"SOME_OTHER_VAR", "verbatim"},
	}
	seen := map[string]bool{}
	for _, kv := range want {
		seen[kv[0]] = true
		if got[kv[0]] != kv[1] {
			t.Errorf("%s = %q, want %q", kv[0], got[kv[0]], kv[1])
		}
	}
	for k := range got {
		if !seen[k] {
			t.Errorf("unexpected %s = %q", k, got[k])
		}
	}
}

func TestServiceOverlay(t *testing.T) {
	got, err := Parse([]byte(sample), "mcp-server")
	if err != nil {
		t.Fatal(err)
	}
	if got["ONTO_SERVER_ADDR"] != ":8083" || got["ONTO_ONTOLOGY"] != "mro" {
		t.Errorf("overlay: addr = %q, ontology = %q", got["ONTO_SERVER_ADDR"], got["ONTO_ONTOLOGY"])
	}
}

func TestSnake(t *testing.T) {
	for _, tc := range [][2]string{
		{"storeId", "STORE_ID"},
		{"allowHttp", "ALLOW_HTTP"},
		{"HTTPAddr", "HTTP_ADDR"},
		{"kvMount", "KV_MOUNT"},
		{"older-than", "OLDER_THAN"},
		{"mro_db", "MRO_DB"},
		{"hostport", "HOSTPORT"},
		{"rateLimitActions", "RATE_LIMIT_ACTIONS"},
	} {
		if got := snake(tc[0]); got != tc[1] {
			t.Errorf("snake(%q) = %q, want %q", tc[0], got, tc[1])
		}
	}
}

func TestLoadEnvironmentWins(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "config.yaml")
	if err := os.WriteFile(path, []byte("server:\n  addr: \":1111\"\nontology: fromfile\nserverr:\n  addr: x\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("ONTO_SERVER_ADDR", ":2222")
	t.Setenv("ONTO_ONTOLOGY", "")
	os.Unsetenv("ONTO_ONTOLOGY")
	t.Setenv("ONTO_SERVERR_ADDR", "")
	os.Unsetenv("ONTO_SERVERR_ADDR")
	res, err := Load("oms", path)
	if err != nil {
		t.Fatal(err)
	}
	if os.Getenv("ONTO_SERVER_ADDR") != ":2222" {
		t.Error("the environment must override the file")
	}
	if os.Getenv("ONTO_ONTOLOGY") != "fromfile" {
		t.Error("unset variables come from the file")
	}
	if strings.Join(res.Overridden, ",") != "ONTO_SERVER_ADDR" {
		t.Errorf("overridden = %v", res.Overridden)
	}
	if strings.Join(res.Unknown, ",") != "ONTO_SERVERR_ADDR" {
		t.Errorf("unknown = %v (a misspelt key must be reported)", res.Unknown)
	}
}

func TestLoadWithoutFile(t *testing.T) {
	t.Setenv(EnvVar, "")
	res, err := Load("oms", "")
	if err != nil || res.Path != "" || len(res.Applied) != 0 {
		t.Errorf("no file = %+v, %v", res, err)
	}
	if _, err := Load("oms", filepath.Join(t.TempDir(), "missing.yaml")); err == nil {
		t.Error("an explicit missing file must fail")
	}
}

func TestParseErrors(t *testing.T) {
	for _, doc := range []string{
		"server: [1, {a: b}]",
		"services: [x]",
		"sources:\n  db:\n    url: x",
		"env: [x]",
		"server: {addr: [",
	} {
		if _, err := Parse([]byte(doc), "oms"); err == nil {
			t.Errorf("%q must fail", doc)
		}
	}
}

// TestServiceVariablesAreKnown keeps Known in sync with the services: a valid key must not be reported as misspelt.
func TestServiceVariablesAreKnown(t *testing.T) {
	variable := regexp.MustCompile(`"(ONTO_[A-Z0-9_]*[A-Z0-9])"`)
	tools := regexp.MustCompile(`/cmd/(ontoctl|onto-agent|seed)$`) // command lines read no configuration file
	for _, dir := range []string{"../../../cmd", "../../../internal", "../../../pkg"} {
		err := filepath.WalkDir(dir, func(path string, d fs.DirEntry, err error) error {
			if err != nil {
				return err
			}
			if d.IsDir() && tools.MatchString(filepath.ToSlash(path)) {
				return filepath.SkipDir
			}
			if d.IsDir() || !strings.HasSuffix(path, ".go") || strings.HasSuffix(path, "_test.go") {
				return nil
			}
			src, err := os.ReadFile(path)
			for _, m := range variable.FindAllStringSubmatch(string(src), -1) {
				if !isKnown(m[1]) && !strings.HasPrefix(m[1], "ONTO_CLI_") {
					t.Errorf("%s reads %s, which is not in Known", path, m[1])
				}
			}
			return err
		})
		if err != nil {
			t.Fatal(err)
		}
	}
}

// TestExampleConfig keeps deploy/config/example.yaml valid and free of misspelt keys.
func TestExampleConfig(t *testing.T) {
	raw, err := os.ReadFile("../../../deploy/config/example.yaml")
	if err != nil {
		t.Fatal(err)
	}
	for _, svc := range []string{"oms", "action-service", "query-service", "indexer", "mcp-server", "fga-sync", "graphql-gateway", "automate-service"} {
		vars, err := Parse(raw, svc)
		if err != nil {
			t.Fatalf("%s: %v", svc, err)
		}
		for name := range vars {
			if strings.HasPrefix(name, "ONTO_") && !isKnown(name) {
				t.Errorf("%s: example.yaml sets %s, which no service reads", svc, name)
			}
		}
	}
}
