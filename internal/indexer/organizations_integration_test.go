//go:build integration

package indexer

import (
	"context"
	"maps"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/twmb/franz-go/pkg/kfake"
	"github.com/twmb/franz-go/pkg/kgo"

	"github.com/acme/ontology/internal/objstore"
	"github.com/acme/ontology/internal/secrets"
	"github.com/acme/ontology/internal/spec"
	"github.com/acme/ontology/internal/tenant"
	"github.com/acme/ontology/internal/tenant/tenanttest"
)

// organizations is the example ontology, which the default organization shares with acme. Their indexers log in to
// the database like a service, so that row-level security applies to them.
type organizations struct {
	t           *testing.T
	admin       *pgxpool.Pool
	ont         *spec.CompiledOntology
	vault       *secrets.Store
	egress      *secrets.EgressStore
	home, acme  *Indexer
	deployment  string // the source database of the deployment
	ofAcme      string // the one of acme
	deploymentQ *pgxpool.Pool
	ofAcmeQ     *pgxpool.Pool
}

func setupOrganizations(t *testing.T) *organizations {
	_, admin, ont, _ := setup(t)
	ont.Connectors = maps.Clone(ont.Connectors)
	for name, lt := range ont.LinkTypes { // object types are enough here
		if lt.JoinTable != nil {
			delete(ont.LinkTypes, name)
		}
	}
	clean := func() {
		for _, stmt := range []string{`DELETE FROM oms.ontology WHERE api_name = 'mro' AND display_name = 'organizations test'`,
			`DELETE FROM oms.tenant_secret WHERE org_id = 'acme'`,
			`DELETE FROM oms.egress_policy`, `DELETE FROM indexer.sync_state`, `DELETE FROM indexer.kafka_offset`,
			`DELETE FROM edits.outbox WHERE org_id = 'acme'`, `DELETE FROM oms.sync_run WHERE org_id = 'acme'`} {
			exec(t, admin, stmt)
		}
	}
	clean()
	t.Cleanup(clean)
	exec(t, admin, `INSERT INTO oms.ontology (api_name, display_name, active_version, org_id, shared) VALUES ('mro', 'organizations test', 1, 'default', true)
ON CONFLICT DO NOTHING`)
	exec(t, admin, `UPDATE oms.ontology SET shared = true WHERE api_name = 'mro' AND org_id = 'default'`)

	o := &organizations{t: t, admin: admin, ont: ont}
	o.deployment, o.deploymentQ = sourceDatabase(t, admin, "onto_indexer_deployment")
	o.ofAcme, o.ofAcmeQ = sourceDatabase(t, admin, "onto_indexer_acme")
	t.Setenv("ONTO_SOURCE_MRO_DB_DSN", o.deployment)
	t.Setenv("ONTO_SOURCE_EVENTS_DSN", "")

	pool := tenanttest.ServicePool(t, admin, "onto_indexer_test", "obj", "obj_history", "edits", "indexer", "oms", "ops", "pipeline")
	var err error
	if o.vault, err = secrets.NewStore(pool, []byte("0123456789abcdef0123456789abcdef")); err != nil {
		t.Fatal(err)
	}
	o.egress = secrets.NewEgressStore(pool)
	o.home = &Indexer{DB: pool, Store: objstore.New(pool), Connections: &Connections{Addresses: OperatorAddresses{}}}
	o.acme = &Indexer{DB: pool, Store: objstore.New(pool), Connections: &Connections{Addresses: OrganizationAddresses{Secrets: o.vault, Egress: o.egress}}}
	t.Cleanup(o.home.Connections.Close)
	t.Cleanup(o.acme.Connections.Close)
	return o
}

// sourceDatabase creates a database with an aircraft table, as a connector would point at.
func sourceDatabase(t *testing.T, admin *pgxpool.Pool, name string) (string, *pgxpool.Pool) {
	t.Helper()
	exec(t, admin, `DROP DATABASE IF EXISTS `+name+` WITH (FORCE)`)
	exec(t, admin, `CREATE DATABASE `+name)
	t.Cleanup(func() { exec(t, admin, `DROP DATABASE IF EXISTS `+name+` WITH (FORCE)`) })
	u, err := url.Parse(os.Getenv("ONTO_TEST_DSN"))
	if err != nil {
		t.Fatal(err)
	}
	u.Path = "/" + name
	pool, err := pgxpool.New(context.Background(), u.String())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(pool.Close)
	exec(t, pool, `CREATE TABLE aircraft (tail_no text PRIMARY KEY, model_code text, status text, total_fh numeric, base_iata text, engine_egt_series text)`)
	return u.String(), pool
}

func acmeContext() context.Context { return tenant.WithOrg(context.Background(), "acme") }

// configure stores the address of the connector mro_db in acme's secrets.
func (o *organizations) configure(address string) {
	o.t.Helper()
	if _, err := o.vault.Set(acmeContext(), "ann", secrets.SetSecretRequest{Name: "mro/db", Value: address}); err != nil {
		o.t.Fatal(err)
	}
}

func (o *organizations) allow(hosts ...string) {
	o.t.Helper()
	if _, err := o.egress.UpsertPolicy(acmeContext(), "ann", secrets.EgressPolicy{AllowedHosts: hosts}); err != nil {
		o.t.Fatal(err)
	}
}

// sync runs a round for acme and returns what it did with Aircraft.
func (o *organizations) sync() Result {
	o.t.Helper()
	return o.result(o.acme.SyncAll(acmeContext(), o.ont, false), "object:Aircraft")
}

func (o *organizations) result(results []Result, source string) Result {
	o.t.Helper()
	for _, r := range results {
		if r.Source == source {
			return r
		}
	}
	return Result{}
}

// aircraft lists the aircraft of an organization as "key model".
func (o *organizations) aircraft(org string) (out string) {
	o.t.Helper()
	if err := o.admin.QueryRow(context.Background(), `SELECT coalesce(string_agg(_pk || ' ' || model, ', ' ORDER BY _pk), '') FROM `+o.ont.ObjectTypes["Aircraft"].TableName+`
WHERE _org_id = $1 AND NOT _deleted`, org).Scan(&out); err != nil {
		o.t.Fatal(err)
	}
	return out
}

func (o *organizations) state(source string) (out string) {
	o.t.Helper()
	if err := o.admin.QueryRow(context.Background(), `SELECT coalesce(max(last_error), '') FROM indexer.sync_state WHERE org_id = 'acme' AND source = $1`, source).Scan(&out); err != nil {
		o.t.Fatal(err)
	}
	return out
}

// revealed counts how often the secrets of acme were revealed. Nothing can empty that ledger between two tests.
func (o *organizations) revealed() (n int) {
	o.t.Helper()
	if err := o.admin.QueryRow(context.Background(), `SELECT count(*) FROM oms.secret_audit WHERE org_id = 'acme' AND action = 'RESOLVE'`).Scan(&n); err != nil {
		o.t.Fatal(err)
	}
	return n
}

func TestIntegrationEveryOrganizationReadsItsOwnSource(t *testing.T) {
	o := setupOrganizations(t)
	before := o.revealed()
	exec(t, o.deploymentQ, `INSERT INTO aircraft VALUES ('B-1', 'A320')`)
	exec(t, o.ofAcmeQ, `INSERT INTO aircraft VALUES ('B-1', 'B737'), ('B-2', 'B787')`)

	// The address of the deployment is not for acme, which is told what is missing.
	if r := o.sync(); r.Skipped == "" || r.Error != "" || r.Organization != "acme" || !strings.Contains(o.state("object:Aircraft"), `has no address: the organization has no secret "mro/db"`) {
		t.Fatalf("without an address: %+v, state %q", r, o.state("object:Aircraft"))
	}
	if r := o.result(o.home.SyncAll(context.Background(), o.ont, false), "object:Aircraft"); r.Error != "" || r.Stats.Inserted != 1 || r.Organization != "" {
		t.Fatalf("default organization: %+v", r)
	}
	if o.aircraft("default") != "B-1 A320" || o.aircraft("acme") != "" {
		t.Fatalf("default has %q, acme %q", o.aircraft("default"), o.aircraft("acme"))
	}

	o.configure(o.ofAcme)
	if r := o.sync(); !strings.Contains(r.Error, "egress denied") || !strings.Contains(o.state("object:Aircraft"), "egress denied") {
		t.Fatalf("before the host is allowed: %+v", r)
	}
	u, _ := url.Parse(o.ofAcme)
	o.allow(u.Host)
	if r := o.sync(); r.Error != "" || r.Skipped != "" || r.Stats.Inserted != 2 || o.state("object:Aircraft") != "" {
		t.Fatalf("with an address: %+v, state %q", r, o.state("object:Aircraft"))
	}
	if o.aircraft("default") != "B-1 A320" || o.aircraft("acme") != "B-1 B737, B-2 B787" {
		t.Fatalf("default has %q, acme %q", o.aircraft("default"), o.aircraft("acme"))
	}

	// A round without changes neither connects again nor reveals the secret again.
	source := o.acme.RowSources["mro_db"]
	o.sync()
	revealed := o.revealed() - before
	if o.acme.RowSources["mro_db"] != source || revealed != 2 { // when it was refused, and when it was allowed
		t.Errorf("a round without changes: reopened %v, secret revealed %d times", o.acme.RowSources["mro_db"] != source, revealed)
	}

	// Changes of the policy and of the secret apply from the next round on.
	o.allow("elsewhere.example.com")
	if r := o.sync(); !strings.Contains(r.Error, "egress denied") {
		t.Errorf("after the host was taken off the allowlist: %+v", r)
	}
	o.allow(u.Host)
	o.configure(os.Getenv("ONTO_TEST_DSN"))
	if r := o.sync(); !strings.Contains(r.Error, "platform database") {
		t.Errorf("platform database: %+v", r)
	}
	if o.aircraft("acme") != "B-1 B737, B-2 B787" {
		t.Errorf("a source that cannot be read must not change anything: %q", o.aircraft("acme"))
	}
}

// A reference to the deployment's environment would give an organization the deployment's data.
func TestIntegrationOrganizationsCannotNameTheDeploymentsVariables(t *testing.T) {
	o := setupOrganizations(t)
	exec(t, o.deploymentQ, `INSERT INTO aircraft VALUES ('B-1', 'A320')`)
	u, _ := url.Parse(o.deployment)
	o.allow(u.Host)
	o.ont.Connectors["mro_db"] = spec.Connector{Kind: "postgres", DSNRef: "env://ONTO_SOURCE_MRO_DB_DSN"}
	if r := o.sync(); r.Skipped == "" || o.aircraft("acme") != "" {
		t.Fatalf("%+v, acme has %q", r, o.aircraft("acme"))
	}
}

// Everybody sees the rows of a SHARED type, so only the organization that owns the ontology supplies them.
func TestIntegrationSharedTypesComeFromTheOwnerOfTheOntology(t *testing.T) {
	o := setupOrganizations(t)
	shared := *o.ont.ObjectTypes["Aircraft"]
	shared.TenantScope = spec.TenantScopeShared
	o.ont.ObjectTypes["Aircraft"] = &shared
	exec(t, o.deploymentQ, `INSERT INTO aircraft VALUES ('B-1', 'A320')`)
	exec(t, o.ofAcmeQ, `INSERT INTO aircraft VALUES ('B-2', 'B787')`)
	u, _ := url.Parse(o.ofAcme)
	o.allow(u.Host)
	o.configure(o.ofAcme)
	o.home.SyncAll(context.Background(), o.ont, false)
	o.sync()
	if o.aircraft("default") != "B-1 A320" || o.aircraft("acme") != "" {
		t.Fatalf("default supplies %q, acme %q", o.aircraft("default"), o.aircraft("acme"))
	}
	// acme's own ontology of that name takes the place of the shared one.
	exec(t, o.admin, `INSERT INTO oms.ontology (api_name, display_name, active_version, org_id, shared) VALUES ('mro', 'organizations test', 1, 'acme', false)`)
	if o.sync(); o.aircraft("acme") != "B-2 B787" {
		t.Fatalf("acme supplies %q to its own ontology", o.aircraft("acme"))
	}
}

func TestIntegrationOrganizationsReadTheirOwnBrokersAndBuckets(t *testing.T) {
	o := setupOrganizations(t)
	cluster, err := kfake.NewCluster(kfake.NumBrokers(1), kfake.SeedTopics(1, "fleet"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(cluster.Close)
	produce(t, cdcProducer(t, cluster), &kgo.Record{Topic: "fleet", Value: []byte(`{"op":"c","after":{"tail_no":"B-7","model_code":"A350"},"source":{"schema":"public","table":"aircraft","ts_ms":1765879200000}}`)})
	broker := cluster.ListenAddrs()[0]
	o.ont.Connectors["mro_db"] = spec.Connector{Kind: "kafka", Topic: "fleet", DSNRef: "vault://mro/db"}
	o.configure("kafka://" + broker)
	events := func() Result { return o.result(o.acme.SyncAll(acmeContext(), o.ont, false), "kafka:mro_db") }
	if r := events(); r.Error == "" || o.aircraft("acme") != "" {
		t.Fatalf("broker outside the allowlist: %+v", r)
	}
	o.allow(broker)
	if r := events(); r.Error != "" || o.aircraft("acme") != "B-7 A350" {
		t.Fatalf("allowed broker: %+v, acme has %q", r, o.aircraft("acme"))
	}

	asked := 0
	bucket := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		asked++
		w.Header().Set("Content-Type", "application/xml")
		_, _ = w.Write([]byte(`<?xml version="1.0" encoding="UTF-8"?><ListBucketResult xmlns="http://s3.amazonaws.com/doc/2006-03-01/"><IsTruncated>false</IsTruncated></ListBucketResult>`))
	}))
	t.Cleanup(bucket.Close)
	o.ont.Connectors["mro_db"] = spec.Connector{Kind: "s3_parquet", Bucket: "lake", DSNRef: "vault://mro/db"}
	o.configure(strings.Replace(bucket.URL, "://", "://KEY:secret@", 1))
	if r := o.sync(); r.Error == "" || asked != 0 {
		t.Fatalf("bucket outside the allowlist: %+v, asked %d times", r, asked)
	}
	o.allow(broker, strings.TrimPrefix(bucket.URL, "http://"))
	if o.sync(); asked == 0 {
		t.Fatal("the allowed bucket was not asked")
	}
}
