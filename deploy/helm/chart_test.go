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

	"github.com/acme/ontology/internal/fnhost"
)

var vaultKeys = []string{"VAULT_ADDR", "VAULT_KV_MOUNT", "VAULT_NAMESPACE", "VAULT_ROLE_ID", "VAULT_SECRET_ID", "VAULT_TOKEN"}

// credentialsReadBy lists what the shared constructors read from the environment when a service calls them.
var credentialsReadBy = map[string][]string{
	"agent.NewProviderRouterFromEnv":  {"ANTHROPIC_API_KEY", "ONTO_ANTHROPIC_API_KEY", "ONTO_OPENAI_API_KEY", "OPENAI_API_KEY"},
	"attachment.FromEnv":              {"ONTO_S3_ACCESS_KEY", "ONTO_S3_SECRET_KEY", "ONTO_S3_SESSION_TOKEN", "ONTO_TEXT_EXTRACTOR_API_KEY"},
	"attachment.S3FromEnv":            {"ONTO_S3_ACCESS_KEY", "ONTO_S3_SECRET_KEY", "ONTO_S3_SESSION_TOKEN"},
	"audit.ArchiveBlobsFromEnv":       {"ONTO_S3_ACCESS_KEY", "ONTO_S3_SECRET_KEY", "ONTO_S3_SESSION_TOKEN"},
	"audit.ArchiveIntervalFromEnv":    nil,
	"audit.SIEMIntervalFromEnv":       nil,
	"auth.FromEnv":                    {"ONTO_DB_DSN", "ONTO_IAM_SERVICE_TOKEN"},
	"auth.FromEnvAudiences":           {"ONTO_DB_DSN", "ONTO_IAM_SERVICE_TOKEN"},
	"auth.RequesterTokensFromEnv":     {"ONTO_IAM_SERVICE_TOKEN"},
	"authz.NewOpenFGA":                {"ONTO_FGA_STORES", "ONTO_FGA_TOKEN"},
	"authz.VisibleSetsFromEnv":        nil,
	"crypto.NewFallbackKMSFromEnv":    {"ONTO_KMS_TOKEN"},
	"crypto.NewKMSFromEnv":            {"ONTO_KMS_TOKEN"},
	"fnhost.DockerConfigFromEnv":      nil,
	"fnhost.KubernetesConfigFromEnv":  nil,
	"fnhost.TokenCipherFromEnv":       {"ONTO_SECRETS_MASTER_KEY", "ONTO_SECRETS_MASTER_KEY_PREVIOUS"},
	"iam.ParseConsoleRolloutFromEnv":  nil,
	"iam.ParsePreviousKeys":           {"ONTO_IAM_MASTER_KEY_PREVIOUS"},
	"media.NewEmbedderRouterFromEnv":  {"ONTO_EMBEDDER_API_KEY", "ONTO_EMBEDDING_API_KEY"},
	"media.NewTranscriberFromEnv":     {"ONTO_ASR_API_KEY"},
	"media.NewVisionExtractorFromEnv": {"ONTO_ANTHROPIC_API_KEY", "ONTO_OPENAI_API_KEY", "ONTO_VISION_API_KEY"},
	"pipeline.NewConnectorResolver":   {"ONTO_S3_ACCESS_KEY", "ONTO_S3_SECRET_KEY"},
	"pipeline.NewRunnerClientFromEnv": {"ONTO_PIPELINE_RUNNER_TOKEN"},
	"pkgbundle.VerifyPolicyFromEnv":   nil,
	"runtimeclient.OptionsFromEnv":    {"ONTO_FUNCTION_ROUTING_TOKEN", "ONTO_FUNCTION_RUNTIME_TOKEN", "ONTO_IAM_SERVICE_TOKEN"},
	"search.NewHTTPRerankerFromEnv":   {"ONTO_RERANK_API_KEY"},
	"secrets.EgressStoreFromEnv":      nil,
	"secrets.ProviderFromEnv":         append([]string{"ONTO_KMS_TOKEN", "ONTO_SECRETS_MASTER_KEY", "ONTO_SECRETS_MASTER_KEY_PREVIOUS"}, vaultKeys...),
	"secrets.StoreFromEnv":            {"ONTO_KMS_TOKEN", "ONTO_SECRETS_MASTER_KEY", "ONTO_SECRETS_MASTER_KEY_PREVIOUS"},
	"webhook.VaultFromEnv":            vaultKeys,
}

var (
	constructorCall = regexp.MustCompile(`\b(\w+\.(?:\w*FromEnv\w*|NewOpenFGA|NewConnectorResolver))\(`)
	credentialName  = regexp.MustCompile(`"(VAULT_\w+|(?:ONTO|ANTHROPIC|OPENAI)_\w*(?:KEY(?:_PREVIOUS)?|TOKENS?|SECRET|PASSWORD|DSN|USERNAME|STORE_ID|STORES|MODEL_ID|BOOTSTRAP_ADMIN))"`)
	// What a service puts into the environment of a container that it starts, instead of reading it.
	givenToContainer = regexp.MustCompile(`\benv\["\w+"\] = `)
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
	code = givenToContainer.ReplaceAllString(code, "")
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
		PipelineRunner struct {
			SecretKeys []string `yaml:"secretKeys"`
		} `yaml:"pipelineRunner"`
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
		if slices.Contains(c.SecretKeys, "ONTO_IAM_MASTER_KEY_PREVIOUS") != (name == "iam") {
			t.Errorf("%s: only iam may have ONTO_IAM_MASTER_KEY_PREVIOUS", name)
		}
	}
	listed["pipeline-runner"] = values.PipelineRunner.SecretKeys
	for service, keys := range listed {
		dir := "cmd/" + service
		if service == "pipeline-runner" { // a Go module of its own
			dir = "pipeline-runner/" + dir
		}
		code := source(t, dir)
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

// The charts are released together with the images, under one version.
func TestChartsShareOneVersion(t *testing.T) {
	type chart struct{ Version, AppVersion string }
	read := func(name string) (c chart) {
		b, err := os.ReadFile(filepath.Join(name, "Chart.yaml"))
		if err != nil {
			t.Fatal(err)
		}
		var raw struct {
			Version    string `yaml:"version"`
			AppVersion string `yaml:"appVersion"`
		}
		if err := yaml.Unmarshal(b, &raw); err != nil {
			t.Fatal(err)
		}
		return chart(raw)
	}
	platform := read("ontology")
	if platform.Version == "" || platform.Version != platform.AppVersion {
		t.Errorf("version %q and appVersion %q of the ontology chart differ", platform.Version, platform.AppVersion)
	}
	if dependencies := read("dependencies"); dependencies != platform {
		t.Errorf("the dependencies chart has %+v, the ontology chart %+v", dependencies, platform)
	}
}

// The dependencies chart installs what the platform is developed and tested with.
func TestDependenciesAreTheOnesOfTheDevelopmentStack(t *testing.T) {
	b, err := os.ReadFile(filepath.Join("dependencies", "values.yaml"))
	if err != nil {
		t.Fatal(err)
	}
	type component struct {
		Image struct{ Repository, Tag string }
	}
	var values struct{ Openfga, Temporal, Objects component }
	if err := yaml.Unmarshal(b, &values); err != nil {
		t.Fatal(err)
	}
	compose, err := os.ReadFile(filepath.Join("..", "..", "docker-compose.dev.yaml"))
	if err != nil {
		t.Fatal(err)
	}
	for _, c := range []component{values.Openfga, values.Temporal, values.Objects} {
		if image := c.Image.Repository + ":" + c.Image.Tag; !strings.Contains(string(compose), "image: "+image+"\n") {
			t.Errorf("docker-compose.dev.yaml does not use %s", image)
		}
	}
}

// A setting that the chart gives to the services under a name that none of them reads has no effect.
func TestTemplatesSetOnlyWhatIsRead(t *testing.T) {
	var code strings.Builder
	for _, dir := range []string{"cmd", "internal", "pipeline-runner", "runtimes"} {
		err := filepath.WalkDir(filepath.Join("..", "..", dir), func(path string, d os.DirEntry, err error) error {
			if err != nil || d.IsDir() || strings.HasSuffix(path, "_test.go") || d.Name() == "known.go" || !slices.Contains([]string{".go", ".py", ".ts"}, filepath.Ext(path)) {
				return err
			}
			b, err := os.ReadFile(path)
			code.Write(b)
			return err
		})
		if err != nil {
			t.Fatal(err)
		}
	}
	templates, _ := filepath.Glob("ontology/templates/*")
	for _, f := range templates {
		b, err := os.ReadFile(f)
		if err != nil {
			t.Fatal(err)
		}
		for _, m := range regexp.MustCompile(`- name: (ONTO_\w+)`).FindAllStringSubmatch(string(b), -1) {
			if !strings.Contains(code.String(), m[1]) {
				t.Errorf("%s sets %s, which no service reads", f, m[1])
			}
		}
	}
}

// Lease-coordinated background workers roll forward without stopping sync on v0.3.0+ upgrades.
func TestWorkerDeploymentsUseZeroDowntimeRollingUpdate(t *testing.T) {
	raw, err := os.ReadFile("ontology/values.yaml")
	if err != nil {
		t.Fatal(err)
	}
	var values struct {
		Components map[string]struct {
			Replicas                      int `yaml:"replicas"`
			TerminationGracePeriodSeconds int `yaml:"terminationGracePeriodSeconds"`
			Strategy                      struct {
				Type          string `yaml:"type"`
				RollingUpdate struct {
					MaxSurge       int `yaml:"maxSurge"`
					MaxUnavailable int `yaml:"maxUnavailable"`
				} `yaml:"rollingUpdate"`
			} `yaml:"strategy"`
			PDB struct {
				Enabled      bool `yaml:"enabled"`
				MinAvailable int  `yaml:"minAvailable"`
			} `yaml:"pdb"`
		} `yaml:"components"`
	}
	if err := yaml.Unmarshal(raw, &values); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"indexer", "fga-sync"} {
		c, ok := values.Components[name]
		if !ok {
			t.Fatalf("component %q missing from values.yaml", name)
		}
		if c.Replicas < 2 {
			t.Errorf("%s replicas = %d, want >= 2 for HA standby takeover", name, c.Replicas)
		}
		if c.Strategy.Type != "RollingUpdate" || c.Strategy.RollingUpdate.MaxSurge < 1 || c.Strategy.RollingUpdate.MaxUnavailable != 0 {
			t.Errorf("%s strategy = %+v, want RollingUpdate with maxSurge >= 1 and maxUnavailable = 0", name, c.Strategy)
		}
		if c.TerminationGracePeriodSeconds < 30 {
			t.Errorf("%s terminationGracePeriodSeconds = %d, want >= 30 for clean lease release", name, c.TerminationGracePeriodSeconds)
		}
		if !c.PDB.Enabled || c.PDB.MinAvailable < 1 {
			t.Errorf("%s pdb = %+v, want enabled with minAvailable >= 1", name, c.PDB)
		}
	}
}

// Links in notifications lead to the console, so every component whose service sends any is told its address.
func TestSendersOfNotificationsKnowTheConsole(t *testing.T) {
	raw, err := os.ReadFile("ontology/values.yaml")
	if err != nil {
		t.Fatal(err)
	}
	var values struct {
		Components map[string]struct {
			Command []string `yaml:"command"`
		} `yaml:"components"`
	}
	if err := yaml.Unmarshal(raw, &values); err != nil {
		t.Fatal(err)
	}
	var want []string
	for name, c := range values.Components {
		if strings.Contains(source(t, "cmd/"+filepath.Base(c.Command[0])), "notify.NewService(") {
			want = append(want, name)
		}
	}
	deployment, err := os.ReadFile("ontology/templates/deployment.yaml")
	if err != nil {
		t.Fatal(err)
	}
	var got []string
	if m := regexp.MustCompile(`has \$name \(list ([^)]*)\)[^\n]*\n(?:\s*\{\{[^\n]*\n)*\s*- name: ONTO_CONSOLE_URL\n`).FindSubmatch(deployment); m != nil {
		got = strings.Fields(strings.ReplaceAll(string(m[1]), `"`, ""))
	}
	if !slices.Equal(sorted(got), sorted(want)) {
		t.Errorf("%v send notifications, but the chart gives ONTO_CONSOLE_URL to %v", want, got)
	}
}

// The console signs in from the address that notifications link to, also if only the ingress gives it one.
func TestConsoleSignsInFromTheAddressOfTheLinks(t *testing.T) {
	deployment, err := os.ReadFile("ontology/templates/deployment.yaml")
	if err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"ONTO_CONSOLE_URL", "ONTO_IAM_CONSOLE_URL"} {
		if !regexp.MustCompile(`\{\{- with include "ontology\.consoleUrl" \$root \}\}\n\s*- name: ` + name + `\n`).Match(deployment) {
			t.Errorf("%s is not the address that ontology.consoleUrl gives", name)
		}
	}
}

// Whoever installs the chart gets the same alerts as the rule file for a Prometheus without the operator.
func TestChartHasTheAlertsOfTheRuleFile(t *testing.T) {
	type alert struct{ wait, severity, domain string }
	alerts := func(file string) map[string]alert {
		t.Helper()
		b, err := os.ReadFile(file)
		if err != nil {
			t.Fatal(err)
		}
		found := map[string]alert{}
		for _, m := range regexp.MustCompile(`(?s)- alert: (\w+)\n.*?\n\s+for: (\w+)\n\s+labels:\n\s+severity: (\w+)\n\s+domain: (\w+)\n`).FindAllStringSubmatch(string(b), -1) {
			found[m[1]] = alert{m[2], m[3], m[4]}
		}
		if n := strings.Count(string(b), "- alert: "); len(found) != n || n == 0 {
			t.Fatalf("read %d of the %d alerts in %s", len(found), n, file)
		}
		return found
	}
	file, chart := alerts("../observability/alerts.yaml"), alerts("ontology/templates/prometheusrule.yaml")
	for name, a := range file {
		if b, ok := chart[name]; !ok {
			t.Errorf("the chart lacks alert %s", name)
		} else if a != b {
			t.Errorf("alert %s is %+v in the rule file and %+v in the chart", name, a, b)
		}
	}
	for name := range chart {
		if _, ok := file[name]; !ok {
			t.Errorf("the rule file lacks alert %s", name)
		}
	}
}

// Subscriptions stay open while nothing happens, so the console of the chart passes them on like the development proxy.
func TestConsoleStreamsSubscriptionsLikeTheDevelopmentProxy(t *testing.T) {
	directives := func(file, location string) []string {
		t.Helper()
		b, err := os.ReadFile(file)
		if err != nil {
			t.Fatal(err)
		}
		m := regexp.MustCompile(`(?s)location ` + regexp.QuoteMeta(location) + ` \{\n(.*?)\n\s*\}\n`).FindSubmatch(b)
		if m == nil {
			t.Fatalf("%s has no location %s", file, location)
		}
		var found []string
		for _, line := range strings.Split(string(m[1]), "\n") {
			if line = strings.TrimSpace(line); !strings.HasPrefix(line, "proxy_pass ") { // the services have other names
				found = append(found, line)
			}
		}
		return sorted(found)
	}
	for _, location := range []string{"= /graphql", "/graphql/"} {
		want := directives("../dev/nginx/console.conf", location)
		if !slices.Contains(want, "proxy_read_timeout 3600s;") {
			t.Fatalf("the development proxy does not keep %s open: %v", location, want)
		}
		if got := directives("ontology/templates/frontends.yaml", location); !slices.Equal(got, want) {
			t.Errorf("location %s has\n  %v\nin the chart, but\n  %v\nin the development proxy", location, got, want)
		}
	}
}

// componentsCallingFunctions maps every component whose service answers what functions read during a call to its callback
// port. The worker role of action-service calls none.
func componentsCallingFunctions(t *testing.T) map[string]int {
	t.Helper()
	raw, err := os.ReadFile("ontology/values.yaml")
	if err != nil {
		t.Fatal(err)
	}
	var values struct {
		Components map[string]struct {
			Command      []string `yaml:"command"`
			Args         []string `yaml:"args"`
			CallbackPort int      `yaml:"callbackPort"`
		} `yaml:"components"`
	}
	if err := yaml.Unmarshal(raw, &values); err != nil {
		t.Fatal(err)
	}
	ports := map[string]int{}
	for name, c := range values.Components {
		code := source(t, "cmd/"+filepath.Base(c.Command[0]))
		calls := strings.Contains(code, "action.NewFunctionCallbacks(") || strings.Contains(code, "oms.FunctionTestRuntimes{")
		if calls && !slices.Contains(c.Args, "--role=worker") {
			ports[name] = c.CallbackPort
		} else if c.CallbackPort != 0 {
			t.Errorf("%s has a callback port but calls no functions", name)
		}
	}
	if len(ports) == 0 {
		t.Fatal("no component calls functions")
	}
	return ports
}

// The token of a call is known only to the replica that made it, so functions must reach that replica and not the Service.
func TestFunctionsReadFromTheReplicaThatCalledThem(t *testing.T) {
	deployment, err := os.ReadFile("ontology/templates/deployment.yaml")
	if err != nil {
		t.Fatal(err)
	}
	podIP := regexp.MustCompile(`- name: POD_IP\n\s+valueFrom:\n\s+fieldRef:\n\s+fieldPath: status\.podIP\n`).FindIndex(deployment)
	urls := regexp.MustCompile(`- name: (ONTO_\w*FUNCTION_CALLBACK_URL)\n\s+value: (.*)\n`).FindAllSubmatchIndex(deployment, -1)
	if podIP == nil || len(urls) == 0 {
		t.Fatalf("the chart sets POD_IP: %v, and %d callback URLs", podIP != nil, len(urls))
	}
	for _, m := range urls {
		name, value := deployment[m[2]:m[3]], deployment[m[4]:m[5]]
		if want := `{{ printf "http://$(POD_IP):%v" $c.callbackPort | quote }}`; string(value) != want {
			t.Errorf("%s is %s, not the address of the pod", name, value)
		}
		if m[0] < podIP[0] {
			t.Errorf("%s comes before POD_IP, so Kubernetes does not fill in the address", name)
		}
	}
	config, err := os.ReadFile("ontology/templates/configmap.yaml")
	if err != nil {
		t.Fatal(err)
	}
	for _, key := range []string{`"callbackUrl"`, `"callbackAddr"`} {
		if strings.Contains(string(config), key) {
			t.Errorf("the config file that all services share sets %s, which differs between them", key)
		}
	}
}

// A callback port is of use only if the service listens on it, and each pod may have one of its own.
func TestServicesListenOnTheirCallbackPorts(t *testing.T) {
	raw, err := os.ReadFile("ontology/values.yaml")
	if err != nil {
		t.Fatal(err)
	}
	var values struct {
		Components map[string]struct {
			Command []string `yaml:"command"`
		} `yaml:"components"`
	}
	if err := yaml.Unmarshal(raw, &values); err != nil {
		t.Fatal(err)
	}
	for name, port := range componentsCallingFunctions(t) {
		if port == 0 {
			t.Errorf("%s calls functions but has no callback port", name)
		}
		variable := "ONTO_FUNCTION_CALLBACK_ADDR"
		if name == "oms" {
			variable = "ONTO_OMS_FUNCTION_CALLBACK_ADDR"
		}
		service := filepath.Base(values.Components[name].Command[0])
		if !strings.Contains(source(t, "cmd/"+service), `"`+variable+`"`) {
			t.Errorf("%s does not read %s, so nothing listens on port %d", service, variable, port)
		}
	}
}

// The network policies let the runtimes and the services that call functions reach each other, and nobody else.
func TestNetworkPoliciesAdmitTheComponentsThatCallFunctions(t *testing.T) {
	policies, err := os.ReadFile("ontology/templates/networkpolicy.yaml")
	if err != nil {
		t.Fatal(err)
	}
	var want []string
	for name := range componentsCallingFunctions(t) {
		want = append(want, name)
	}
	m := regexp.MustCompile(`\$callers := list ([^}]*?) -?\}\}`).FindSubmatch(policies)
	if m == nil {
		t.Fatal("the network policies have no list of the components that call functions")
	}
	if got := strings.Fields(strings.ReplaceAll(string(m[1]), `"`, "")); !slices.Equal(sorted(got), sorted(want)) {
		t.Errorf("%v call functions, but the network policies admit %v", want, got)
	}
	if n := strings.Count(string(policies), "$callers }}"); n != 3 {
		t.Errorf("%d rules use the list, want 3: into the callback ports, into the runtimes and out of them", n)
	}
}

// Functions that oms hosts call back the same components as the runtimes of the chart, on both sides of the connection.
func TestHostedFunctionsMayCallBackTheComponentsThatCallThem(t *testing.T) {
	var want []string
	for name := range componentsCallingFunctions(t) {
		want = append(want, name)
	}
	if got := slices.Clone(fnhost.CallbackComponents); !slices.Equal(sorted(got), sorted(want)) {
		t.Errorf("%v call functions, but hosted functions may reach %v", want, got)
	}
	policies, err := os.ReadFile("ontology/templates/networkpolicy.yaml")
	if err != nil {
		t.Fatal(err)
	}
	rule := regexp.MustCompile(`(?s)    - from:\n(.*?)      ports:\n\s+- port: callbacks\n`).FindSubmatch(policies)
	if rule == nil {
		t.Fatal("no rule for the callback ports")
	}
	if label := fnhost.ManagedByLabel + ": " + fnhost.ManagedByValue + "\n"; !strings.Contains(string(rule[1]), label) {
		t.Errorf("the callback ports do not admit pods with the label %s", strings.TrimSpace(label))
	}
	if namespace := "kubernetes.io/metadata.name: {{ default $.Release.Namespace .kubernetes.namespace }}\n"; !strings.Contains(string(rule[1]), namespace) {
		t.Error("the callback ports admit hosted functions only from the namespace of the release, not from functionHosting.kubernetes.namespace")
	}
}
