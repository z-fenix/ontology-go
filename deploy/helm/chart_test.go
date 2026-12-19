// Package helm checks the chart against the services it deploys.
package helm

import (
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"

	"gopkg.in/yaml.v3"
)

var vaultKeys = []string{"VAULT_ADDR", "VAULT_KV_MOUNT", "VAULT_NAMESPACE", "VAULT_ROLE_ID", "VAULT_SECRET_ID", "VAULT_TOKEN"}

// credentialsReadBy lists what the shared constructors read from the environment when a service calls them.
var credentialsReadBy = map[string][]string{
	"agent.NewProviderRouterFromEnv":  {"ANTHROPIC_API_KEY", "ONTO_ANTHROPIC_API_KEY", "ONTO_OPENAI_API_KEY", "OPENAI_API_KEY"},
	"attachment.FromEnv":              {"ONTO_S3_ACCESS_KEY", "ONTO_S3_SECRET_KEY", "ONTO_S3_SESSION_TOKEN", "ONTO_TEXT_EXTRACTOR_API_KEY"},
	"attachment.S3FromEnv":            {"ONTO_S3_ACCESS_KEY", "ONTO_S3_SECRET_KEY", "ONTO_S3_SESSION_TOKEN"},
	"auth.FromEnv":                    {"ONTO_DB_DSN", "ONTO_IAM_SERVICE_TOKEN"},
	"auth.FromEnvAudiences":           {"ONTO_DB_DSN", "ONTO_IAM_SERVICE_TOKEN"},
	"auth.RequesterTokensFromEnv":     {"ONTO_IAM_SERVICE_TOKEN"},
	"authz.NewOpenFGA":                {"ONTO_FGA_STORES", "ONTO_FGA_TOKEN"},
	"authz.VisibleSetsFromEnv":        nil,
	"media.NewEmbedderRouterFromEnv":  {"ONTO_EMBEDDER_API_KEY", "ONTO_EMBEDDING_API_KEY"},
	"media.NewVisionExtractorFromEnv": {"ONTO_ANTHROPIC_API_KEY", "ONTO_OPENAI_API_KEY", "ONTO_VISION_API_KEY"},
	"runtimeclient.OptionsFromEnv":    {"ONTO_FUNCTION_RUNTIME_TOKEN"},
	"secrets.EgressStoreFromEnv":      nil,
	"secrets.ProviderFromEnv":         append([]string{"ONTO_SECRETS_MASTER_KEY"}, vaultKeys...),
	"secrets.StoreFromEnv":            {"ONTO_SECRETS_MASTER_KEY"},
	"webhook.VaultFromEnv":            vaultKeys,
}

var (
	constructorCall = regexp.MustCompile(`\b(\w+\.(?:\w*FromEnv\w*|NewOpenFGA))\(`)
	credentialName  = regexp.MustCompile(`"(VAULT_\w+|(?:ONTO|ANTHROPIC|OPENAI)_\w*(?:KEY|TOKENS?|SECRET|PASSWORD|DSN|USERNAME|STORE_ID|STORES|MODEL_ID|BOOTSTRAP_ADMIN))"`)
	// Switches that only look like credentials, and what the command-line tools read.
	notCredentials = []string{"ONTO_IAM_DEV_AUTO_KEY", "ONTO_MCP_FORWARD_TOKENS", "ONTO_API_TOKEN"}
)

// source returns the non-test Go code of one package.
func source(t *testing.T, dir string) string {
	t.Helper()
	files, _ := filepath.Glob(filepath.Join("..", "..", dir, "*.go"))
	var sb strings.Builder
	for _, f := range files {
		if strings.HasSuffix(f, "_test.go") {
			continue
		}
		b, err := os.ReadFile(f)
		if err != nil {
			t.Fatal(err)
		}
		sb.Write(b)
	}
	if sb.Len() == 0 {
		t.Fatalf("no Go code in %s", dir)
	}
	return sb.String()
}

func credentialsNamedIn(code string) []string {
	var names []string
	for _, m := range credentialName.FindAllStringSubmatch(code, -1) {
		if !slices.Contains(notCredentials, m[1]) {
			names = append(names, m[1])
		}
	}
	return names
}

func sorted(names []string) []string {
	slices.Sort(names)
	return slices.Compact(names)
}

// Every component gets the Secret keys that its service reads, and no others.
func TestComponentsGetOnlyTheCredentialsTheyRead(t *testing.T) {
	raw, err := os.ReadFile("ontology/values.yaml")
	if err != nil {
		t.Fatal(err)
	}
	var values struct {
		Components map[string]struct {
			Command    []string `yaml:"command"`
			SecretKeys []string `yaml:"secretKeys"`
		} `yaml:"components"`
		Recovery struct {
			SecretKeys []string `yaml:"secretKeys"`
		} `yaml:"recovery"`
	}
	if err := yaml.Unmarshal(raw, &values); err != nil {
		t.Fatal(err)
	}
	listed := map[string][]string{"recovery": values.Recovery.SecretKeys} // by service: action-service runs as two components
	for name, c := range values.Components {
		service := filepath.Base(c.Command[0])
		listed[service] = append(listed[service], c.SecretKeys...)
		if slices.Contains(c.SecretKeys, "ONTO_IAM_MASTER_KEY") != (name == "iam") {
			t.Errorf("%s: only iam may have the key that protects the signing keys", name)
		}
	}
	for service, keys := range listed {
		code := source(t, "cmd/"+service)
		reads := credentialsNamedIn(code)
		for _, call := range constructorCall.FindAllStringSubmatch(code, -1) {
			names, known := credentialsReadBy[call[1]]
			if !known {
				t.Errorf("%s calls %s: add what it reads to credentialsReadBy", service, call[1])
			}
			reads = append(reads, names...)
		}
		if got, want := sorted(keys), sorted(reads); !slices.Equal(got, want) {
			t.Errorf("%s reads\n  %v\nbut the chart lists\n  %v", service, want, got)
		}
	}
}

// A credential added to a shared package must also be added to credentialsReadBy, and so to the chart.
func TestSharedConstructorsReadTheListedCredentials(t *testing.T) {
	listed := map[string][]string{}
	for call, names := range credentialsReadBy {
		pkg, _, _ := strings.Cut(call, ".")
		listed[pkg] = append(listed[pkg], names...)
	}
	for pkg, names := range listed {
		for _, name := range credentialsNamedIn(source(t, "internal/"+pkg)) {
			if !slices.Contains(names, name) {
				t.Errorf("internal/%s reads %s, which credentialsReadBy does not list", pkg, name)
			}
		}
	}
}

func TestNoPodLoadsTheWholeSecret(t *testing.T) {
	templates, _ := filepath.Glob("ontology/templates/*")
	if len(templates) == 0 {
		t.Fatal("no templates")
	}
	for _, f := range templates {
		b, err := os.ReadFile(f)
		if err != nil {
			t.Fatal(err)
		}
		if strings.Contains(string(b), "envFrom") {
			t.Errorf("%s loads every key of a Secret or ConfigMap", f)
		}
	}
}
