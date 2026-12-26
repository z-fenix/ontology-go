//go:build integration

package e2e

import (
	"bytes"
	"cmp"
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/json"
	"encoding/pem"
	"fmt"
	"io"
	"maps"
	"math/big"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
)

const (
	repo         = "../.."
	serviceToken = "e2e-iam-service-token-0123456789abcdef"
	masterKey    = "0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef"
	ontologies   = "mro,supply_chain,enterprise_agent"
)

// sourceDatabases are the external databases behind the connectors of the examples.
var sourceDatabases = []struct{ connector, name, example string }{
	{"MRO_DB", "e2e_mro", "ontology"}, {"ERP_DB", "e2e_erp", "supply-chain"}, {"WORKBENCH_DB", "e2e_workbench", "enterprise-agent"}}

// platform is a complete deployment: the services' own binaries with sign-in, permissions and row-level security on,
// serving the unmodified examples.
type platform struct {
	ctx     context.Context
	source  string // the directory of the source code, with the examples
	dir     string // of the binaries
	temp    string
	env     map[string]string // for every service
	url     map[string]string // by service
	token   map[string]string // by user
	service string            // the token the services use
	mro     *externalMRO
	running []*process // the services, in the order in which they were started
}

// infrastructure is what a platform needs but does not bring.
type infrastructure struct {
	dsn     string // a PostgreSQL instance for the database of the platform
	sources string // one for the external databases
	fga     string
	env     map[string]string // for every service
	source  string            // the version of the platform; the current one if empty
}

func startPlatform(t *testing.T) *platform {
	t.Helper()
	dsn, fga := os.Getenv("ONTO_TEST_DSN"), os.Getenv("ONTO_TEST_FGA_URL")
	if dsn == "" || fga == "" {
		t.Skip("ONTO_TEST_DSN or ONTO_TEST_FGA_URL not set")
	}
	return startPlatformOn(t, infrastructure{dsn: dsn, sources: dsn, fga: fga})
}

func startPlatformOn(t *testing.T, on infrastructure) *platform {
	t.Helper()
	fga := on.fga
	p := &platform{ctx: t.Context(), source: cmp.Or(on.source, repo), dir: t.TempDir(), temp: t.TempDir(),
		env: map[string]string{}, url: map[string]string{}, token: map[string]string{}}
	var setup sync.WaitGroup
	setup.Go(func() { build(t, p.source, p.dir) })
	temporal := make(chan string, 1)
	setup.Go(func() { temporal <- temporalAddress(t) })
	p.createDatabase(t, on.dsn)
	seeds := p.createSources(t, on.sources)
	setup.Wait()
	if t.Failed() {
		t.FailNow()
	}
	p.mro = startExternalMRO(t, p.temp)

	for _, name := range []string{"iam-service", "oms", "query-service", "action-service", "agent-service",
		"mro-functions", "supply-chain-functions", "enterprise-agent-functions"} {
		p.url[name] = "http://" + freeAddress(t)
	}
	maps.Copy(p.env, map[string]string{
		"PATH": os.Getenv("PATH"), "HOME": p.temp, "ONTO_CLI_CREDENTIALS": filepath.Join(p.temp, "credentials.json"),
		"ONTO_DB_DSN": database(t, on.dsn, "e2e_platform"), "ONTO_STRICT_RLS": "true", "ONTO_SECRETS_MASTER_KEY": masterKey,
		"ONTO_IAM_URL": p.url["iam-service"], "ONTO_IAM_SERVICE_TOKEN": serviceToken,
		"ONTO_OIDC_ISSUER": p.url["iam-service"], "ONTO_OIDC_AUDIENCE": "ontology-platform,ontology-api,ontology-console",
		"ONTO_FGA_URL": fga, "ONTO_OMS_URL": p.url["oms"], "ONTO_QUERY_URL": p.url["query-service"],
		"ONTO_ACTION_URL": p.url["action-service"], "ONTO_AGENT_URL": p.url["agent-service"],
		"ONTO_ONTOLOGY": "mro", "ONTO_ONTOLOGIES": ontologies,
		"ONTO_SCENARIO_APPROVER_GROUPS": "approvers",
		"ONTO_SOURCE_TELEMETRY_API_URL": p.url["mro-functions"],
		"ONTO_SOURCE_CARRIER_API_URL":   p.url["supply-chain-functions"],
		"ONTO_WEBHOOK_ALLOWED_HOSTS":    "mro.internal",
		"HTTPS_PROXY":                   p.mro.proxy, // resolves mro.internal
		"SSL_CERT_FILE":                 p.mro.certificate,
		"ONTO_AUTOMATE_POLL_INTERVAL":   "200ms",
		"ONTO_WRITEBACK_INTERVAL":       "200ms",
	})
	maps.Copy(p.env, on.env)

	// The permission model comes first: IAM writes its own grants into the store.
	p.createStore(t)

	p.start(t, "iam-service", map[string]string{"ONTO_IAM_ADDR": p.host("iam-service"), "ONTO_IAM_ISSUER": p.url["iam-service"],
		"ONTO_IAM_MASTER_KEY": masterKey, "ONTO_IAM_SEED_DEFAULTS": "true", "ONTO_IAM_DEMO_LOGIN": "true",
		"ONTO_IAM_DEMO_PASSWORD": "Ontology@2026"})
	p.ready(t, "iam-service")
	for _, name := range []string{"mro-functions", "supply-chain-functions", "enterprise-agent-functions"} {
		p.start(t, name, map[string]string{"ONTO_FUNCTION_ADDR": p.host(name), "ONTO_RUNTIME_ADDR": p.host(name)})
	}
	p.start(t, "oms", map[string]string{"ONTO_SERVER_ADDR": p.host("oms"), "ONTO_OMS_OWNER_GROUPS": "sys_admin"})
	p.ready(t, "oms", "mro-functions", "supply-chain-functions", "enterprise-agent-functions")

	for _, user := range []string{"alice", "bob", "sys_admin_lin", "finance_zhang", "sales_li", "reviewer_chen", "kb_admin_zhao", "ops_wang"} {
		res := p.must(t, "", http.MethodPost, "iam-service", "/api/v1/iam/auth/demo-login", map[string]any{"username": user, "clientId": "ontology-console"})
		p.token[user], _ = at(res, "tokens", "access_token").(string)
	}
	pat := p.must(t, "alice", http.MethodPost, "iam-service", "/api/v1/iam/account/pats", map[string]any{"name": "services",
		"scopes": []string{"openid", "profile", "groups", "ontology:read", "ontology:write"}, "expiresInDays": 1})
	p.service, _ = pat["token"].(string)
	p.env["ONTO_OMS_TOKEN"], p.env["ONTO_TOKEN"] = p.service, p.service

	p.publish(t)
	for _, seed := range seeds {
		execute(t, p.env["ONTO_DB_DSN"], seed)
	}
	p.sync(t)
	p.start(t, "query-service", map[string]string{"ONTO_SERVER_ADDR": p.host("query-service")})
	p.start(t, "action-service", map[string]string{"ONTO_SERVER_ADDR": p.host("action-service"), "ONTO_TEMPORAL_HOSTPORT": <-temporal})
	p.ready(t, "query-service", "action-service")
	p.start(t, "agent-service", map[string]string{"ONTO_AGENT_ADDR": p.host("agent-service")})
	p.start(t, "automate-service", map[string]string{"ONTO_METRICS_ADDR": freeAddress(t)})
	p.ready(t, "agent-service")
	return p
}

// publish activates the examples, with the functions and the secret that they need.
func (p *platform) publish(t *testing.T) {
	t.Helper()
	for _, e := range []struct{ ontology, dir, runtime, service string }{
		{"mro", "ontology", "mro_fn", "mro-functions"},
		{"supply_chain", "supply-chain", "supply_chain_fn", "supply-chain-functions"},
		{"enterprise_agent", "enterprise-agent", "enterprise_fn", "enterprise-agent-functions"},
	} {
		p.run(t, nil, "ontoctl", "publish", "examples/"+e.dir, "--oms", p.url["oms"], "--git-commit", "e2e")
		p.run(t, nil, "ontoctl", "runtime", "register", e.runtime, "--oms", p.url["oms"], "--ontology", e.ontology, "--token", p.service, "--url", p.url[e.service])
	}
	secret := regexp.MustCompile(`vault://([^"]+)"`).FindSubmatch(must(os.ReadFile(p.source + "/examples/ontology/webhooks.yaml")))
	p.run(t, nil, "ontoctl", "secret", "set", string(secret[1]), "--oms", p.url["oms"],
		"--value", `{"clientId":"ontology","clientSecret":"mro-secret","tokenUrl":"https://mro.internal/oauth/token"}`)
}

// build compiles the services, the command line and the function runtimes of the examples.
func build(t *testing.T, source, dir string) {
	var all sync.WaitGroup
	build := func(args ...string) {
		all.Go(func() {
			cmd := exec.Command("go", append([]string{"build", "-buildvcs=false"}, args...)...)
			cmd.Dir = source
			if out, err := cmd.CombinedOutput(); err != nil {
				t.Errorf("go build %s: %v\n%s", strings.Join(args, " "), err, out)
			}
		})
	}
	build("-o", dir+"/", "./cmd/...")
	build("-o", filepath.Join(dir, "mro-functions"), "./examples/ontology/functions")
	build("-o", filepath.Join(dir, "supply-chain-functions"), "./examples/supply-chain/functions")
	build("-o", filepath.Join(dir, "enterprise-agent-functions"), "./examples/enterprise-agent/functions")
	all.Wait()
}

func database(t *testing.T, dsn, name string) string {
	t.Helper()
	u, err := url.Parse(dsn)
	if err != nil {
		t.Fatalf("ONTO_TEST_DSN has to be a URL: %v", err)
	}
	u.Path = "/" + name
	return u.String()
}

// createDatabase sets up the empty database of the platform.
func (p *platform) createDatabase(t *testing.T, dsn string) {
	t.Helper()
	migrations, err := filepath.Glob(p.source + "/migrations/*.up.sql")
	if err != nil || len(migrations) == 0 {
		t.Fatalf("no migrations: %v", err)
	}
	slices.Sort(migrations)
	var sql []string
	for _, file := range migrations {
		sql = append(sql, string(must(os.ReadFile(file))))
	}
	create(t, dsn, "e2e_platform", sql...)
}

// createStore sets up the permissions in a store of OpenFGA that only this platform uses, and which is deleted after the
// test. In a store that several platforms share, one takes back permissions that another still has on record, and those
// that an earlier one left behind hide that some are missing.
func (p *platform) createStore(t *testing.T) {
	t.Helper()
	fga := p.env["ONTO_FGA_URL"]
	out := p.run(t, nil, "ontoctl", "fga", "init", "examples/ontology", "--fga-url", fga, "--store", "e2e-"+rand.Text(),
		"--model", "examples/enterprise-agent/openfga-model.json", "--seed", "examples/enterprise-agent/openfga-tuples.json")
	for _, name := range []string{"ONTO_FGA_STORE_ID", "ONTO_FGA_MODEL_ID"} {
		m := regexp.MustCompile(name + `=['"]?([^'"\s]+)`).FindStringSubmatch(out)
		if m == nil {
			t.Fatalf("ontoctl fga init printed no %s:\n%s", name, out)
		}
		p.env[name] = m[1]
	}
	store := fga + "/stores/" + p.env["ONTO_FGA_STORE_ID"]
	t.Cleanup(func() {
		res, err := http.DefaultClient.Do(must(http.NewRequest(http.MethodDelete, store, nil)))
		if err != nil {
			t.Logf("the store of the test is left in OpenFGA: %v", err)
			return
		}
		res.Body.Close()
		if res.StatusCode != http.StatusNoContent {
			t.Errorf("DELETE %s = %s", store, res.Status)
		}
	})
}

// sourceTable is a statement of a seed that adds a table or a column, unless there is one.
var sourceTable = regexp.MustCompile(`(?m)^(?:CREATE|ALTER) TABLE [^;]*IF NOT EXISTS[^;]*;`)

// createSources sets up the external databases that are missing, with the source data of the examples. Those that exist
// get the tables and columns that this version added, but keep their data. Some examples of versions before 0.3.0 had no
// external database: their seeds, which it returns, fill the tables of the objects.
func (p *platform) createSources(t *testing.T, dsn string) (seeds []string) {
	t.Helper()
	for _, s := range sourceDatabases {
		variable := "ONTO_SOURCE_" + s.connector + "_DSN"
		seed := string(must(os.ReadFile(p.source + "/examples/" + s.example + "/seed.sql")))
		switch {
		case p.env[variable] != "":
			execute(t, p.env[variable], strings.Join(sourceTable.FindAllString(seed, -1), "\n"))
		case strings.Contains(seed, "INSERT INTO obj."):
			seeds = append(seeds, seed)
		default:
			create(t, dsn, s.name, seed)
			p.env[variable] = database(t, dsn, s.name)
		}
	}
	return seeds
}

// create makes a new database, which is dropped after the test.
func create(t *testing.T, dsn, name string, sql ...string) {
	t.Helper()
	execute(t, dsn, `DROP DATABASE IF EXISTS `+name+` WITH (FORCE)`)
	execute(t, dsn, `CREATE DATABASE `+name)
	t.Cleanup(func() {
		if conn, err := pgx.Connect(context.Background(), dsn); err == nil {
			_, _ = conn.Exec(context.Background(), `DROP DATABASE IF EXISTS `+name+` WITH (FORCE)`)
			_ = conn.Close(context.Background())
		}
	})
	for _, statements := range sql {
		execute(t, database(t, dsn, name), statements)
	}
}

// execute runs statements in a database.
func execute(t *testing.T, dsn, sql string) {
	t.Helper()
	conn, err := pgx.Connect(t.Context(), dsn)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close(t.Context())
	if _, err := conn.PgConn().Exec(t.Context(), sql).ReadAll(); err != nil {
		t.Fatal(err)
	}
}

// external runs a statement in the external database of a connector.
func (p *platform) external(t *testing.T, connector, sql string, args ...any) {
	t.Helper()
	conn, err := pgx.Connect(p.ctx, p.env["ONTO_SOURCE_"+connector+"_DSN"])
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close(p.ctx)
	if _, err := conn.Exec(p.ctx, sql, args...); err != nil {
		t.Fatal(err)
	}
}

// sourceRow reads one row of the external database of a connector, nil if there is none.
func (p *platform) sourceRow(t *testing.T, connector, sql string, args ...any) map[string]any {
	t.Helper()
	conn, err := pgx.Connect(p.ctx, p.env["ONTO_SOURCE_"+connector+"_DSN"])
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close(p.ctx)
	rows, err := conn.Query(p.ctx, sql, args...)
	if err != nil {
		t.Fatal(err)
	}
	out, err := pgx.CollectRows(rows, pgx.RowToMap)
	if err != nil {
		t.Fatal(err)
	}
	if len(out) == 0 {
		return nil
	}
	return out[0]
}

// sync reads the external databases once and derives the permissions of the objects.
func (p *platform) sync(t *testing.T) {
	t.Helper()
	p.run(t, nil, "indexer", "--once")
	p.run(t, nil, "fga-sync", "--once")
}

var givenAddresses sync.Map

// freeAddress returns an address that nothing listens on. The system may offer the same port again before its service
// has started, so no address is given twice.
func freeAddress(t *testing.T) string {
	t.Helper()
	for {
		l, err := net.Listen("tcp", "127.0.0.1:0")
		if err != nil {
			t.Fatal(err)
		}
		address := l.Addr().String()
		l.Close()
		if _, given := givenAddresses.LoadOrStore(address, true); !given {
			return address
		}
	}
}

func (p *platform) host(service string) string { return strings.TrimPrefix(p.url[service], "http://") }

func (p *platform) command(name string, env map[string]string, args ...string) *exec.Cmd {
	cmd := exec.Command(filepath.Join(p.dir, name), args...)
	cmd.Dir = p.source
	all := maps.Clone(p.env)
	maps.Copy(all, env)
	cmd.Env = []string{}
	for k, v := range all {
		cmd.Env = append(cmd.Env, k+"="+v)
	}
	return cmd
}

// run runs a command to its end and returns what it printed.
func (p *platform) run(t *testing.T, env map[string]string, name string, args ...string) string {
	t.Helper()
	cmd := p.command(name, env, args...)
	var stdout, stderr bytes.Buffer
	cmd.Stdout, cmd.Stderr = &stdout, &stderr
	if err := cmd.Run(); err != nil {
		t.Fatalf("%s %s: %v\n%s%s", name, strings.Join(args, " "), err, stdout.String(), stderr.String())
	}
	return stdout.String()
}

// process is a service that runs, or did.
type process struct {
	*os.Process
	service string
	env     map[string]string
	exited  chan struct{}
}

func (s *process) stop(t *testing.T) {
	t.Helper()
	_ = s.Signal(syscall.SIGTERM)
	select {
	case <-s.exited:
	case <-time.After(15 * time.Second):
		_ = s.Kill()
		t.Errorf("%s did not stop", s.service)
	}
}

// start runs a service until the test ends. If the test fails, the end of its log is shown.
func (p *platform) start(t *testing.T, name string, env map[string]string) {
	t.Helper()
	p.running = append(p.running, p.startReplica(t, name, "", env))
}

// startReplica is start for one of several processes of a service.
func (p *platform) startReplica(t *testing.T, name, replica string, env map[string]string) *process {
	t.Helper()
	path := filepath.Join(p.temp, name+replica+".log")
	log, err := os.OpenFile(path, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o600)
	if err != nil {
		t.Fatal(err)
	}
	cmd := p.command(name, env)
	cmd.Stdout, cmd.Stderr = log, log
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	s := &process{Process: cmd.Process, service: name + replica, env: env, exited: make(chan struct{})}
	go func() { defer close(s.exited); _ = cmd.Wait() }()
	t.Cleanup(func() {
		defer log.Close()
		s.stop(t)
		if t.Failed() {
			lines := strings.Split(strings.TrimSpace(string(must(os.ReadFile(path)))), "\n")
			t.Logf("--- %s%s\n%s", name, replica, strings.Join(lines[max(0, len(lines)-25):], "\n"))
		}
	})
	return s
}

func must[T any](v T, err error) T {
	if err != nil {
		panic(err)
	}
	return v
}

func (p *platform) ready(t *testing.T, services ...string) {
	t.Helper()
	for _, name := range services {
		eventually(t, name, func() bool {
			res, err := http.Get(p.url[name] + "/healthz")
			if err != nil {
				return false
			}
			res.Body.Close()
			return res.StatusCode == http.StatusOK
		})
	}
}

// call sends a request as a user and returns the status and the decoded answer. headers are pairs.
func (p *platform) call(t *testing.T, user, method, service, path string, body any, headers ...string) (int, map[string]any) {
	t.Helper()
	var payload io.Reader
	if body != nil {
		payload = bytes.NewReader(must(json.Marshal(body)))
	}
	req, err := http.NewRequestWithContext(p.ctx, method, p.url[service]+path, payload)
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Content-Type", "application/json")
	if user != "" {
		if p.token[user] == "" {
			t.Fatalf("%s is not signed in", user)
		}
		req.Header.Set("Authorization", "Bearer "+p.token[user])
	}
	for i := 0; i < len(headers); i += 2 {
		req.Header.Set(headers[i], headers[i+1])
	}
	res, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer res.Body.Close()
	raw := must(io.ReadAll(res.Body))
	out := map[string]any{}
	if err := json.Unmarshal(raw, &out); err != nil {
		out["body"] = string(raw)
	}
	return res.StatusCode, out
}

func (p *platform) must(t *testing.T, user, method, service, path string, body any, headers ...string) map[string]any {
	t.Helper()
	code, res := p.call(t, user, method, service, path, body, headers...)
	if code/100 != 2 {
		t.Fatalf("%s %s as %s = %d %v", method, path, user, code, res)
	}
	return res
}

// refused expects an error of the platform.
func (p *platform) refused(t *testing.T, want int, code string, user, service, path string, body any, headers ...string) {
	t.Helper()
	if got, res := p.call(t, user, http.MethodPost, service, path, body, headers...); got != want || res["errorCode"] != code {
		t.Errorf("%s as %s = %d %v, want %d %s", path, user, got, res, want, code)
	}
}

// objects returns the objects a user finds, by primary key.
func (p *platform) objects(t *testing.T, user, ontology, typ string, where map[string]any, headers ...string) map[string]map[string]any {
	t.Helper()
	body := map[string]any{"pageSize": 200}
	if where != nil {
		body["where"] = where
	}
	res := p.must(t, user, http.MethodPost, "query-service", "/api/v1/ontologies/"+ontology+"/objects/"+typ+"/search", body, headers...)
	out := map[string]map[string]any{}
	for _, o := range res["data"].([]any) {
		o := o.(map[string]any)
		out[o["pk"].(string)] = o["properties"].(map[string]any)
	}
	return out
}

func (p *platform) object(t *testing.T, user, ontology, typ, pk string, headers ...string) map[string]any {
	t.Helper()
	res := p.must(t, user, http.MethodGet, "query-service", "/api/v1/ontologies/"+ontology+"/objects/"+typ+"/"+url.PathEscape(pk), nil, headers...)
	return res["properties"].(map[string]any)
}

func applyPath(ontology, name string) string {
	return "/api/v1/ontologies/" + ontology + "/actions/" + name + "/apply"
}

func (p *platform) apply(t *testing.T, user, ontology, name string, params map[string]any, headers ...string) map[string]any {
	t.Helper()
	return p.must(t, user, http.MethodPost, "action-service", applyPath(ontology, name), map[string]any{"parameters": params}, headers...)
}

// at follows keys into nested objects.
func at(v any, keys ...string) any {
	for _, k := range keys {
		m, _ := v.(map[string]any)
		v = m[k]
	}
	return v
}

func has(object map[string]any, want map[string]any) bool {
	for k, v := range want {
		if fmt.Sprint(object[k]) != fmt.Sprint(v) {
			return false
		}
	}
	return object != nil
}

func expect(t *testing.T, what string, object, want map[string]any) {
	t.Helper()
	if !has(object, want) {
		t.Errorf("%s = %v, want %v", what, object, want)
	}
}

func keysOf(objects map[string]map[string]any) string {
	return strings.Join(slices.Sorted(maps.Keys(objects)), " ")
}

// externalMRO is the maintenance system https://mro.internal, reached through a proxy that knows its name.
type externalMRO struct {
	proxy, certificate string

	mu       sync.Mutex
	requests []mroRequest
}

func startExternalMRO(t *testing.T, dir string) *externalMRO {
	t.Helper()
	m := &externalMRO{certificate: filepath.Join(dir, "mro.pem")}
	key := must(ecdsa.GenerateKey(elliptic.P256(), rand.Reader))
	template := &x509.Certificate{SerialNumber: big.NewInt(1), Subject: pkix.Name{CommonName: "mro.internal"}, DNSNames: []string{"mro.internal"},
		NotBefore: time.Now().Add(-time.Hour), NotAfter: time.Now().Add(time.Hour), IsCA: true, BasicConstraintsValid: true,
		KeyUsage: x509.KeyUsageDigitalSignature | x509.KeyUsageCertSign, ExtKeyUsage: []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth}}
	der := must(x509.CreateCertificate(rand.Reader, template, template, &key.PublicKey, key))
	if err := os.WriteFile(m.certificate, pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der}), 0o600); err != nil {
		t.Fatal(err)
	}
	srv := httptest.NewUnstartedServer(m)
	srv.TLS = &tls.Config{Certificates: []tls.Certificate{{Certificate: [][]byte{der}, PrivateKey: key}}}
	srv.StartTLS()
	t.Cleanup(srv.Close)

	proxy := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodConnect || r.Host != "mro.internal:443" {
			http.Error(w, "only mro.internal is reachable", http.StatusForbidden)
			return
		}
		up, err := net.Dial("tcp", srv.Listener.Addr().String())
		if err != nil {
			http.Error(w, err.Error(), http.StatusBadGateway)
			return
		}
		w.WriteHeader(http.StatusOK)
		down, _, err := w.(http.Hijacker).Hijack()
		if err != nil {
			up.Close()
			return
		}
		go func() { _, _ = io.Copy(up, down); up.Close() }()
		go func() { _, _ = io.Copy(down, up); down.Close() }()
	}))
	t.Cleanup(proxy.Close)
	m.proxy = proxy.URL
	return m
}

func (m *externalMRO) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Content-Type", "application/json")
	if r.URL.Path == "/oauth/token" {
		_ = r.ParseForm()
		id, secret, ok := r.BasicAuth()
		if !ok {
			id, secret = r.PostForm.Get("client_id"), r.PostForm.Get("client_secret")
		}
		if id != "ontology" || secret != "mro-secret" {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		_, _ = io.WriteString(w, `{"access_token":"mro-token","token_type":"Bearer","expires_in":3600}`)
		return
	}
	if r.Header.Get("Authorization") != "Bearer mro-token" {
		w.WriteHeader(http.StatusUnauthorized)
		return
	}
	req := mroRequest{Path: r.URL.Path, IdempotencyKey: r.Header.Get("Idempotency-Key")}
	_ = json.NewDecoder(r.Body).Decode(&req.Body)
	m.mu.Lock()
	m.requests = append(m.requests, req)
	m.mu.Unlock()
	_, _ = io.WriteString(w, `{"ok":true}`)
}

// received returns the bodies of the requests to a path.
func (m *externalMRO) received(path string) []map[string]any {
	m.mu.Lock()
	defer m.mu.Unlock()
	var out []map[string]any
	for _, r := range m.requests {
		if r.Path == path {
			out = append(out, r.Body)
		}
	}
	return out
}
