package engine_test

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/credentials"
	"github.com/aws/aws-sdk-go-v2/service/s3"

	"github.com/acme/ontology/pipeline-runner/catalog"
	"github.com/acme/ontology/pipeline-runner/engine"
)

// source is a system that a connector points at. It counts the requests or connections that reach it.
type source struct {
	host  string
	calls atomic.Int64
}

func httpSource(t *testing.T, h http.HandlerFunc) *source {
	t.Helper()
	s := &source{}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		s.calls.Add(1)
		h(w, r)
	}))
	t.Cleanup(srv.Close)
	s.host = srv.Listener.Addr().String()
	return s
}

// tcpSource accepts connections, reads what the client sends first and hangs up.
func tcpSource(t *testing.T) *source {
	t.Helper()
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = l.Close() })
	s := &source{host: l.Addr().String()}
	go func() {
		for {
			c, err := l.Accept()
			if err != nil {
				return
			}
			s.calls.Add(1)
			_ = c.SetDeadline(time.Now().Add(100 * time.Millisecond))
			_, _ = c.Read(make([]byte, 64))
			_ = c.Close()
		}
	}()
	return s
}

func orders(w http.ResponseWriter, _ *http.Request) {
	w.Header().Set("Content-Type", "application/json")
	_, _ = w.Write([]byte(`[{"id":"ORD-1"},{"id":"ORD-2"}]`))
}

type egressQuestion struct{ OrgID, Protocol, Host, Address string }

// controlPlane answers the questions of the runner about connections. answer returns why one is refused.
func controlPlane(t *testing.T, answer func(egressQuestion) string) string {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost || r.URL.Path != "/internal/pipelines/egress/check" {
			http.NotFound(w, r)
			return
		}
		if r.Header.Get("Authorization") != "Bearer callback-token" {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		var q egressQuestion
		if err := json.NewDecoder(r.Body).Decode(&q); err != nil {
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		reason := answer(q)
		_ = json.NewEncoder(w).Encode(map[string]any{"allowed": reason == "", "reason": reason})
	}))
	t.Cleanup(srv.Close)
	return srv.URL
}

// allowing is the policy of an organization that lists hosts, wherever they resolve to.
func allowing(hosts ...string) func(egressQuestion) string {
	return func(q egressQuestion) string {
		for _, h := range hosts {
			if q.OrgID == "acme" && q.Host == h {
				return ""
			}
		}
		return "host " + q.Host + " is not in the egress allowlist"
	}
}

func readConnector(t *testing.T, callbackURL string, sec engine.ConnectorSecret, path string) ([]map[string]any, error) {
	t.Helper()
	eng := &engine.Engine{Cfg: engine.Config{MemoryLimit: "512MB", Threads: 2, ExtensionDir: os.Getenv("ONTO_DUCKDB_EXTENSION_DIR")}}
	sec.Name = "erp"
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	res, err := eng.Execute(ctx, engine.JobRequest{
		RunID: "prev_egress", OrgID: "acme", Ontology: "mro", Mode: "PREVIEW", Limit: 10,
		CallbackURL: callbackURL, CallbackToken: "callback-token",
		Connectors: map[string]engine.ConnectorSecret{"erp": sec},
		Definition: engine.PipelineDefinition{ID: "pipe_egress", APIName: "egress", Nodes: []engine.PipelineNode{
			{ID: "src", Kind: engine.NodeSource, Config: engine.NodeConfig{SourceKind: "CONNECTOR", ConnectorName: "erp", ResourcePath: path}},
		}},
	})
	if err != nil {
		return nil, err
	}
	return res.Preview.PreviewRows, nil
}

func requireDenied(t *testing.T, err error, refused *source) {
	t.Helper()
	var apiErr *engine.APIError
	if !errors.As(err, &apiErr) || apiErr.Code != "EGRESS_DENIED" || apiErr.Status != http.StatusForbidden {
		t.Errorf("error = %v; want 403 EGRESS_DENIED", err)
	}
	if n := refused.calls.Load(); n != 0 {
		t.Errorf("%d connections reached the refused address", n)
	}
}

// needExtensions skips tests that DuckDB needs its extensions for. CI installs them with cmd/verify duckdb-install.
func needExtensions(t *testing.T) {
	t.Helper()
	if os.Getenv("ONTO_DUCKDB_EXTENSION_DIR") == "" {
		t.Skip("ONTO_DUCKDB_EXTENSION_DIR not set")
	}
}

// Whatever kind of connector it is, the organization's egress policy decides whether the runner connects.
func TestConnectorsReachOnlyWhatTheEgressPolicyAllows(t *testing.T) {
	// A deployment may exempt hosts from its own proxy, but none from the check.
	t.Setenv("NO_PROXY", "*")
	t.Setenv("no_proxy", "*")
	for kind, connect := range map[string]func(host string) (engine.ConnectorSecret, string){
		"rest": func(host string) (engine.ConnectorSecret, string) {
			return engine.ConnectorSecret{Kind: "rest", BaseURL: "http://" + host}, "/orders"
		},
		"s3_parquet": func(host string) (engine.ConnectorSecret, string) {
			return engine.ConnectorSecret{Kind: "s3_parquet", S3Endpoint: "http://" + host, S3Bucket: "landing",
				S3AccessKey: "key", S3SecretKey: "secret", S3PathStyle: true}, "orders.csv"
		},
		"postgres": func(host string) (engine.ConnectorSecret, string) {
			return engine.ConnectorSecret{Kind: "postgres", DSN: "postgres://reader:pw@" + host + "/erp?sslmode=disable"}, "public.orders"
		},
		"mysql": func(host string) (engine.ConnectorSecret, string) {
			h, port, _ := net.SplitHostPort(host)
			return engine.ConnectorSecret{Kind: "mysql", DSN: "host=" + h + " port=" + port + " user=reader password=pw database=erp"}, "erp.orders"
		},
	} {
		t.Run(kind, func(t *testing.T) {
			if kind != "rest" {
				needExtensions(t)
			}
			newSource := func() *source {
				if kind == "rest" || kind == "s3_parquet" {
					return httpSource(t, func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusTeapot) })
				}
				return tcpSource(t)
			}

			unlisted := newSource()
			sec, path := connect(unlisted.host)
			_, err := readConnector(t, controlPlane(t, allowing("other.example.com")), sec, path)
			requireDenied(t, err, unlisted)

			// The name is listed, but it resolves to an address that the policy refuses.
			rebound := newSource()
			sec, path = connect(strings.Replace(rebound.host, "127.0.0.1", "localhost", 1))
			_, err = readConnector(t, controlPlane(t, func(q egressQuestion) string {
				if q.Address != "" {
					return "the host resolves to an internal address"
				}
				return ""
			}), sec, path)
			requireDenied(t, err, rebound)

			// Nobody to ask is no permission.
			for name, callback := range map[string]string{"no control plane": "", "a control plane that refuses to answer": httptestURL(t, http.StatusUnauthorized),
				"a control plane without the check": httptestURL(t, http.StatusNotFound)} {
				silent := newSource()
				sec, path = connect(silent.host)
				if _, err := readConnector(t, callback, sec, path); err == nil || silent.calls.Load() != 0 {
					t.Errorf("%s: %v, %d connections; want an error and none", name, err, silent.calls.Load())
				}
			}

			listed := newSource()
			sec, path = connect(listed.host)
			if _, err := readConnector(t, controlPlane(t, allowing(listed.host)), sec, path); err == nil || listed.calls.Load() == 0 {
				t.Errorf("listed host: %v, %d connections; want the error of the source itself", err, listed.calls.Load())
			}
		})
	}
}

func httptestURL(t *testing.T, status int) string {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(status) }))
	t.Cleanup(srv.Close)
	return srv.URL
}

// A redirect is one more connection, so it needs permission of its own.
func TestConnectorRedirectsStayWithinTheEgressPolicy(t *testing.T) {
	internal := httpSource(t, orders)
	redirecting := httpSource(t, func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, "http://"+internal.host+r.URL.Path, http.StatusTemporaryRedirect)
	})
	t.Run("rest", func(t *testing.T) {
		_, err := readConnector(t, controlPlane(t, allowing(redirecting.host)),
			engine.ConnectorSecret{Kind: "rest", BaseURL: "http://" + redirecting.host}, "/orders")
		requireDenied(t, err, internal)
	})
	t.Run("s3_parquet", func(t *testing.T) {
		needExtensions(t)
		_, err := readConnector(t, controlPlane(t, allowing(redirecting.host)),
			engine.ConnectorSecret{Kind: "s3_parquet", S3Endpoint: "http://" + redirecting.host, S3Bucket: "landing", S3PathStyle: true}, "orders.csv")
		requireDenied(t, err, internal)
	})
}

// The addresses of the operator work without the control plane, as in every other reader of connectors.
func TestDeploymentAddressesNeedNoPermission(t *testing.T) {
	s := httpSource(t, func(w http.ResponseWriter, r *http.Request) {
		if strings.HasSuffix(r.URL.Path, ".csv") {
			http.ServeContent(w, r, r.URL.Path, time.Time{}, strings.NewReader("id\nORD-1\nORD-2\n"))
			return
		}
		orders(w, r)
	})
	for _, sec := range []engine.ConnectorSecret{
		{Kind: "rest", BaseURL: "http://" + s.host},
		{Kind: "s3_parquet", S3Endpoint: "http://" + s.host, S3Bucket: "landing", S3PathStyle: true},
	} {
		t.Run(sec.Kind, func(t *testing.T) {
			path := "/orders"
			if sec.Kind != "rest" {
				needExtensions(t)
				path = "orders.csv"
			}
			sec.DeploymentAddress = true
			if rows, err := readConnector(t, "", sec, path); err != nil || len(rows) != 2 {
				t.Errorf("rows = %v, %v", rows, err)
			}
		})
	}

	elsewhere := httpSource(t, orders)
	redirecting := httpSource(t, func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, "http://"+elsewhere.host+r.URL.Path, http.StatusFound)
	})
	_, err := readConnector(t, controlPlane(t, allowing()),
		engine.ConnectorSecret{Kind: "rest", DeploymentAddress: true, BaseURL: "http://" + redirecting.host}, "/orders")
	requireDenied(t, err, elsewhere)
}

// The relay requests https endpoints in place of DuckDB, so it is the one that has to check certificates.
func TestS3EndpointsNeedATrustedCertificate(t *testing.T) {
	needExtensions(t)
	var calls atomic.Int64
	srv := httptest.NewTLSServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { calls.Add(1) }))
	defer srv.Close()
	_, err := readConnector(t, controlPlane(t, allowing(srv.Listener.Addr().String())),
		engine.ConnectorSecret{Kind: "s3_parquet", S3Endpoint: srv.URL, S3Bucket: "landing", S3PathStyle: true}, "orders.csv")
	if err == nil || !strings.Contains(err.Error(), "certificate") || calls.Load() != 0 {
		t.Errorf("%v, %d requests; want an error about the certificate and none", err, calls.Load())
	}
}

func TestS3ConnectorsNeedAValidBucket(t *testing.T) {
	needExtensions(t)
	for bucket, path := range map[string]string{"": "orders.csv", "landing": "s3:///orders.csv", "other.example.com#": "orders.csv", "a@b": "orders.csv"} {
		s := httpSource(t, orders)
		for _, deployment := range []bool{true, false} {
			_, err := readConnector(t, controlPlane(t, func(egressQuestion) string { return "" }),
				engine.ConnectorSecret{Kind: "s3_parquet", DeploymentAddress: deployment, S3Endpoint: "http://" + s.host, S3Bucket: bucket}, path)
			if err == nil || !strings.Contains(err.Error(), "bucket") || s.calls.Load() != 0 {
				t.Errorf("bucket %q, path %q: %v, %d requests", bucket, path, err, s.calls.Load())
			}
		}
	}
}

// Errors of runs are stored and shown, and DuckDB quotes the whole address in its own.
func TestDatabaseErrorsDoNotContainThePassword(t *testing.T) {
	needExtensions(t)
	const password = "hush-hush"
	for kind, address := range map[string]string{
		"postgres": "postgres://reader:" + password + "@HOST/erp?sslmode=disable",
		"mysql":    "mysql://reader:" + password + "@HOST/erp",
	} {
		for _, deployment := range []bool{true, false} {
			s := tcpSource(t)
			_, err := readConnector(t, controlPlane(t, allowing(s.host)),
				engine.ConnectorSecret{Kind: kind, DeploymentAddress: deployment, DSN: strings.Replace(address, "HOST", s.host, 1)}, "erp.orders")
			if err == nil || strings.Contains(err.Error(), password) || s.calls.Load() == 0 {
				t.Errorf("%s, deployment address = %v: %v, %d connections", kind, deployment, err, s.calls.Load())
			}
		}
	}
	s := tcpSource(t)
	eng := &engine.Engine{Cfg: engine.Config{ExtensionDir: os.Getenv("ONTO_DUCKDB_EXTENSION_DIR"), LocalPGDSN: "postgres://onto:" + password + "@" + s.host + "/ontology?sslmode=disable"}}
	for _, cfg := range []engine.NodeConfig{{SourceKind: "OBJECT_TYPE", ObjectType: "Order"}, {SourceKind: "PG_TABLE", TableName: "staging.orders"}} {
		_, err := eng.Execute(context.Background(), engine.JobRequest{Mode: "PREVIEW",
			ObjectSources: map[string]engine.ObjectSourceMeta{"Order": {TableName: "obj.orders", Columns: []string{"id"}, ColumnNames: map[string]string{"id": "id"}}},
			Definition:    engine.PipelineDefinition{Nodes: []engine.PipelineNode{{ID: "src", Kind: engine.NodeSource, Config: cfg}}}})
		if err == nil || strings.Contains(err.Error(), password) {
			t.Errorf("%s: %v", cfg.SourceKind, err)
		}
	}
}

// Reads real databases and object storage through the relays. Each part needs its server.
func TestConnectorsReadThroughTheEgressCheckLive(t *testing.T) {
	needExtensions(t)
	var asked atomic.Int64
	callback := controlPlane(t, func(q egressQuestion) string {
		asked.Add(1)
		if q.Address != "" && !strings.HasPrefix(q.Address, "127.") && q.Address != "::1" {
			return "unexpected address " + q.Address
		}
		return ""
	})
	read := func(t *testing.T, sec engine.ConnectorSecret, path string) {
		t.Helper()
		asked.Store(0)
		rows, err := readConnector(t, callback, sec, path)
		if err != nil || len(rows) != 2 || asked.Load() < 2 { // about the name and about the address
			t.Errorf("rows = %v, %v; %d questions", rows, err, asked.Load())
		}
	}
	live := func(t *testing.T, name string) string {
		t.Helper()
		v := os.Getenv(name)
		if v == "" {
			t.Skip(name + " not set")
		}
		return v
	}

	t.Run("postgres", func(t *testing.T) {
		dsn := live(t, "ONTO_DB_DSN")
		db := openSQL(t, "pgx", dsn)
		execSQL(t, db, `CREATE SCHEMA egress_check`, `CREATE TABLE egress_check.orders (id text)`, `INSERT INTO egress_check.orders VALUES ('ORD-1'), ('ORD-2')`)
		t.Cleanup(func() { execSQL(t, db, `DROP SCHEMA egress_check CASCADE`) })
		read(t, engine.ConnectorSecret{Kind: "postgres", DSN: dsn}, "egress_check.orders")
		// The first of several hosts is refused; the client goes on to the next.
		u, err := url.Parse(dsn)
		if err != nil {
			t.Fatal(err)
		}
		host := u.Host
		refused := tcpSource(t)
		u.Host = refused.host + "," + host
		rows, err := readConnector(t, controlPlane(t, allowing(host)), engine.ConnectorSecret{Kind: "postgres", DSN: u.String()}, "egress_check.orders")
		if err != nil || len(rows) != 2 || refused.calls.Load() != 0 {
			t.Errorf("two hosts: rows = %v, %v; %d connections to the refused one", rows, err, refused.calls.Load())
		}
		if _, err := readConnector(t, controlPlane(t, allowing(host)), engine.ConnectorSecret{Kind: "postgres", DSN: u.String()}, "egress_check.missing"); err == nil || !strings.Contains(err.Error(), "missing") {
			t.Errorf("a missing table: %v; want the error of the database", err)
		}
	})
	t.Run("mysql", func(t *testing.T) {
		dsn := live(t, "ONTO_TEST_MYSQL_ADDRESS")
		db := openSQL(t, "duckdb", "")
		db.SetMaxOpenConns(1)
		execSQL(t, db, `SET extension_directory = '`+os.Getenv("ONTO_DUCKDB_EXTENSION_DIR")+`'`, `LOAD mysql`, `ATTACH '`+dsn+`' AS source (TYPE mysql)`,
			`CREATE OR REPLACE TABLE source.egress_check AS SELECT * FROM (VALUES ('ORD-1'), ('ORD-2')) AS orders(id)`)
		t.Cleanup(func() { execSQL(t, db, `DROP TABLE source.egress_check`) })
		read(t, engine.ConnectorSecret{Kind: "mysql", DSN: dsn}, "egress_check")
	})
	t.Run("s3_parquet", func(t *testing.T) {
		endpoint := live(t, "ONTO_S3_ENDPOINT")
		sec := engine.ConnectorSecret{Kind: "s3_parquet", S3Endpoint: endpoint, S3Bucket: "egress-check", S3PathStyle: true,
			S3AccessKey: os.Getenv("ONTO_S3_ACCESS_KEY"), S3SecretKey: os.Getenv("ONTO_S3_SECRET_KEY")}
		createBucket(t, catalog.Config{S3Endpoint: endpoint, S3Region: "us-east-1", S3Bucket: sec.S3Bucket, S3AccessKey: sec.S3AccessKey, S3SecretKey: sec.S3SecretKey})
		client := s3.New(s3.Options{BaseEndpoint: aws.String(endpoint), Region: "us-east-1", UsePathStyle: true,
			Credentials: credentials.NewStaticCredentialsProvider(sec.S3AccessKey, sec.S3SecretKey, "")})
		for key, body := range map[string]string{"in/a b+c.csv": "id\nORD-1\n", "in/d.csv": "id\nORD-2\n"} {
			if _, err := client.PutObject(context.Background(), &s3.PutObjectInput{Bucket: &sec.S3Bucket, Key: aws.String(key), Body: strings.NewReader(body)}); err != nil {
				t.Fatal(err)
			}
		}
		read(t, sec, "in/*.csv") // lists the bucket, so that signatures cover a query and escaped names
	})
}

func openSQL(t *testing.T, driver, dsn string) *sql.DB {
	t.Helper()
	db, err := sql.Open(driver, dsn)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	return db
}

func execSQL(t *testing.T, db *sql.DB, statements ...string) {
	t.Helper()
	for _, s := range statements {
		if _, err := db.Exec(s); err != nil {
			t.Fatalf("%s: %v", s, err)
		}
	}
}
