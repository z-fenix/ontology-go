//go:build integration

package writeback

import (
	"context"
	"database/sql"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"strings"
	"testing"
	"testing/fstest"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/twmb/franz-go/pkg/kfake"

	"github.com/acme/ontology/internal/indexer"
	"github.com/acme/ontology/internal/objstore"
	"github.com/acme/ontology/internal/secrets"
	"github.com/acme/ontology/internal/spec"
	"github.com/acme/ontology/internal/tenant"
)

const ordersOntology = `
ontology:
  apiName: erp_orders
  connectors:
    erp_db: { kind: %s, dsnRef: env://ERP_ORDERS_DSN }
`

const orderType = `
objectType:
  apiName: PurchaseOrder
  primaryKey: orderId
  titleProperty: orderId
  properties:
    orderId: { type: string, required: true }
    status: { type: string }
    quantity: { type: integer }
    price: { type: "decimal(18,2)" }
    dueAt: { type: timestamp }
    tags: { type: "array<string>" }
`

const orderSink = `
writebackSinks:
  - apiName: orderSync
    objectType: PurchaseOrder
    connector: erp_db
    targetTable: erp_orders
    columnMapping: { orderId: order_id, status: status_code, quantity: qty, price: price, dueAt: due_at, tags: tags }
`

type fixture struct {
	t     *testing.T
	pool  *pgxpool.Pool
	store *objstore.Store
	ont   *spec.CompiledOntology
	eng   *Engine
}

func newFixture(t *testing.T, connectorKind string) *fixture {
	t.Helper()
	dsn := os.Getenv("ONTO_TEST_DSN")
	if dsn == "" {
		t.Skip("ONTO_TEST_DSN not set")
	}
	files, diags := spec.LoadFS(fstest.MapFS{
		"ontology.yaml": {Data: fmt.Appendf(nil, ordersOntology, connectorKind)},
		"order.yaml":    {Data: []byte(orderType)}, "sinks.yaml": {Data: []byte(orderSink)},
	}, "mem")
	ont, more := spec.Compile(files)
	if diags = append(diags, more...); diags.HasErrors(false) {
		t.Fatal(diags)
	}
	ctx := context.Background()
	pool, err := pgxpool.New(ctx, dsn)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(pool.Close)
	ddl, err := objstore.GenerateDDL(ont)
	if err != nil {
		t.Fatal(err)
	}
	for _, q := range append([]string{`DROP SCHEMA IF EXISTS obj CASCADE`, `DELETE FROM edits.outbox`,
		`DELETE FROM edits.writeback_sink_cursor`, `DELETE FROM edits.writeback_dlq`}, ddl...) {
		if _, err := pool.Exec(ctx, q); err != nil {
			t.Fatalf("%v\n%s", err, q)
		}
	}
	eng := NewEngine(pool, secrets.NewEgressStore(nil), &secrets.Provider{})
	eng.SettleWait = 200 * time.Millisecond
	return &fixture{t: t, pool: pool, store: objstore.New(pool), ont: ont, eng: eng}
}

// erpDatabase creates an empty database next to the platform's and points the connector at it.
func (f *fixture) erpDatabase() *pgx.Conn {
	f.t.Helper()
	dsn, conn := f.database("erp_orders_test")
	f.t.Setenv("ONTO_SOURCE_ERP_DB_DSN", dsn)
	return conn
}

func (f *fixture) database(name string) (dsn string, conn *pgx.Conn) {
	f.t.Helper()
	ctx := context.Background()
	for _, q := range []string{`DROP DATABASE IF EXISTS ` + name + ` WITH (FORCE)`, `CREATE DATABASE ` + name} {
		if _, err := f.pool.Exec(ctx, q); err != nil {
			f.t.Fatal(err)
		}
	}
	u, err := url.Parse(os.Getenv("ONTO_TEST_DSN"))
	if err != nil {
		f.t.Fatal(err)
	}
	u.Path = "/" + name
	if conn, err = pgx.Connect(ctx, u.String()); err != nil {
		f.t.Fatal(err)
	}
	f.t.Cleanup(func() {
		_ = conn.Close(ctx)
		_, _ = f.pool.Exec(ctx, `DROP DATABASE IF EXISTS `+name+` WITH (FORCE)`)
	})
	return u.String(), conn
}

const ordersTable = `CREATE TABLE erp_orders (order_id text PRIMARY KEY, status_code text, qty int CHECK (qty < 1000), price numeric, due_at timestamptz, tags text[])`

func (f *fixture) exec(conn *pgx.Conn, q string) {
	f.t.Helper()
	if _, err := conn.Exec(context.Background(), q); err != nil {
		f.t.Fatal(err)
	}
}

// write commits edits the way actions do, or leaves the transaction to the caller.
func (f *fixture) write(tx pgx.Tx, edits ...objstore.Edit) {
	f.t.Helper()
	ctx := context.Background()
	apply := func(tx pgx.Tx) error {
		if _, err := f.store.ApplyEdits(ctx, tx, f.ont, edits); err != nil {
			return err
		}
		for _, ed := range edits {
			if err := objstore.EmitObjectEdited(ctx, tx, ed.Ref.Type, ed.Ref.PK, objstore.ObjectEditedPayload{Ontology: f.ont.APIName, Op: ed.Op}); err != nil {
				return err
			}
		}
		return nil
	}
	var err error
	if tx != nil {
		err = apply(tx)
	} else {
		err = pgx.BeginFunc(ctx, f.pool, apply)
	}
	if err != nil {
		f.t.Fatal(err)
	}
}

func order(op objstore.EditOp, pk string, props map[string]any) objstore.Edit {
	return objstore.Edit{Op: op, Ref: objstore.ObjectRef{Type: "PurchaseOrder", PK: pk}, Changes: props}
}

func (f *fixture) run() *FlushResult {
	f.t.Helper()
	res, err := f.eng.ProcessOnce(context.Background(), f.ont)
	if err != nil {
		f.t.Fatal(err)
	}
	return res
}

func (f *fixture) status() SinkStatusView {
	f.t.Helper()
	st, err := f.eng.ListStatus(context.Background(), f.ont)
	if err != nil {
		f.t.Fatal(err)
	}
	return st[0]
}

// rows renders the target table as "id=status/qty".
func (f *fixture) rows(conn *pgx.Conn) string {
	f.t.Helper()
	var out string
	if err := conn.QueryRow(context.Background(), `SELECT COALESCE(string_agg(order_id || '=' || COALESCE(status_code,'') || '/' || COALESCE(qty::text,''), ' ' ORDER BY order_id), '') FROM erp_orders`).Scan(&out); err != nil {
		f.t.Fatal(err)
	}
	return out
}

func TestIntegrationChangesReachTheDeclaredConnector(t *testing.T) {
	f := newFixture(t, "postgres")
	erp := f.erpDatabase()
	f.exec(erp, ordersTable)

	f.write(nil, order(objstore.OpCreate, "PO-0", map[string]any{"status": "OLD"}))
	if res := f.run(); res.Processed != 0 || f.status().StartedAt == nil {
		t.Fatalf("first run = %+v, want it to start without the history", res)
	}
	f.write(nil, order(objstore.OpCreate, "PO-1", map[string]any{"status": "OPEN", "quantity": int64(3), "price": "12.50",
		"dueAt": "2026-12-18T08:00:00Z", "tags": []any{"rush", "air"}}))
	f.write(nil, order(objstore.OpCreate, "PO-2", map[string]any{"status": "OPEN", "quantity": int64(4)}))
	f.write(nil, order(objstore.OpModify, "PO-1", map[string]any{"status": "SHIPPED"}), order(objstore.OpDelete, "PO-2", nil))
	if res := f.run(); res.Delivered != 3 || res.Failed != 0 {
		t.Fatalf("run = %+v, want both changes of PO-1 and the deletion", res)
	}
	if got := f.rows(erp); got != "PO-1=SHIPPED/3" {
		t.Errorf("target = %q", got)
	}
	var price, tags string
	if err := erp.QueryRow(context.Background(), `SELECT price::text, array_to_string(tags, ',') FROM erp_orders WHERE due_at = '2026-12-18T08:00:00Z'`).Scan(&price, &tags); err != nil || price != "12.50" || tags != "rush,air" {
		t.Errorf("price = %q, tags = %q, %v", price, tags, err)
	}
	if res := f.run(); res.Processed != 0 {
		t.Errorf("nothing changed, but the run delivered %+v", res)
	}

	n, err := f.eng.Backfill(context.Background(), f.ont, "orderSync")
	if err != nil || n != 5 {
		t.Fatalf("backfill = %d, %v, want the 5 recorded changes", n, err)
	}
	f.run()
	if got := f.rows(erp); got != "PO-0=OLD/ PO-1=SHIPPED/3" {
		t.Errorf("target after the backfill = %q", got)
	}
}

func TestIntegrationPlatformDatabaseIsNeverATarget(t *testing.T) {
	f := newFixture(t, "postgres")
	f.run()
	f.write(nil, order(objstore.OpCreate, "PO-1", map[string]any{"status": "OPEN"}))
	for name, env := range map[string]string{"own address": "ONTO_SOURCE_ERP_DB_DSN", "ontology's reference": "ERP_ORDERS_DSN"} {
		t.Setenv(env, os.Getenv("ONTO_TEST_DSN"))
		f.ont.WritebackSinks["orderSync"].TargetTable = "iam.users"
		f.eng.Targets = &Connectors{Egress: secrets.NewEgressStore(nil, "127.0.0.1", "localhost"), Secrets: &secrets.Provider{}}
		res := f.run()
		if len(res.Held) != 1 || !strings.Contains(res.Held[0].Reason, "platform database") {
			t.Errorf("%s: run = %+v, want the sink held", name, res)
		}
		t.Setenv(env, "")
	}
	if st := f.status(); st.PendingDLQ != 0 || !strings.Contains(st.LastError, "platform database") {
		t.Errorf("status = %+v", st)
	}
}

func TestIntegrationAddressFromTheOntologyNeedsTheEgressPolicy(t *testing.T) {
	f := newFixture(t, "postgres")
	erp := f.erpDatabase()
	f.exec(erp, ordersTable)
	t.Setenv("ERP_ORDERS_DSN", os.Getenv("ONTO_SOURCE_ERP_DB_DSN"))
	t.Setenv("ONTO_SOURCE_ERP_DB_DSN", "")
	f.run()
	f.write(nil, order(objstore.OpCreate, "PO-1", map[string]any{"status": "OPEN"}))
	if res := f.run(); len(res.Held) != 1 || !strings.Contains(res.Held[0].Reason, "egress") {
		t.Fatalf("run = %+v, want the sink held by the egress policy", res)
	}
	f.eng.Targets = &Connectors{Egress: secrets.NewEgressStore(nil, "127.0.0.1", "localhost"), Secrets: &secrets.Provider{}}
	if res := f.run(); res.Delivered != 1 || f.rows(erp) != "PO-1=OPEN/" {
		t.Errorf("run = %+v, target = %q, want the held change delivered", res, f.rows(erp))
	}
}

func TestIntegrationUnusableTargetHoldsAndBadChangeDoesNot(t *testing.T) {
	f := newFixture(t, "postgres")
	erp := f.erpDatabase()
	f.run()
	f.write(nil, order(objstore.OpCreate, "PO-1", map[string]any{"status": "OPEN", "quantity": int64(1)}),
		order(objstore.OpCreate, "PO-2", map[string]any{"status": "OPEN", "quantity": int64(5000)}),
		order(objstore.OpCreate, "PO-3", map[string]any{"status": "OPEN", "quantity": int64(3)}))
	if res := f.run(); len(res.Held) != 1 || res.Failed != 0 { // the table does not exist yet
		t.Fatalf("run = %+v, want the sink held", res)
	}
	f.exec(erp, ordersTable)
	if res := f.run(); res.Delivered != 2 || res.Failed != 1 {
		t.Fatalf("run = %+v, want one rejected change and the others delivered", res)
	}
	if got := f.rows(erp); got != "PO-1=OPEN/1 PO-3=OPEN/3" {
		t.Errorf("target = %q", got)
	}
	ctx := context.Background()
	dlq, err := f.eng.ListDLQ(ctx, f.ont.APIName, "PENDING", 10)
	if err != nil || len(dlq) != 1 || dlq[0].PK != "PO-2" {
		t.Fatalf("dead letters = %+v, %v", dlq, err)
	}
	// The object is corrected; the replay must not bring the rejected quantity back.
	f.write(nil, order(objstore.OpModify, "PO-2", map[string]any{"quantity": int64(7)}))
	f.run()
	if d, err := f.eng.ReplayDLQ(ctx, f.ont, dlq[0].ID); err != nil || d.Status != "REPLAYED" {
		t.Fatalf("replay = %+v, %v", d, err)
	}
	if got := f.rows(erp); got != "PO-1=OPEN/1 PO-2=OPEN/7 PO-3=OPEN/3" {
		t.Errorf("target after the replay = %q", got)
	}
}

func TestIntegrationLateCommitsAreNotSkipped(t *testing.T) {
	f := newFixture(t, "postgres")
	erp := f.erpDatabase()
	f.exec(erp, ordersTable)
	f.run()
	ctx := context.Background()
	slow, err := f.pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer slow.Rollback(ctx) //nolint:errcheck
	f.write(slow, order(objstore.OpCreate, "PO-1", map[string]any{"status": "SLOW"}))
	f.write(nil, order(objstore.OpCreate, "PO-2", map[string]any{"status": "FAST"}))
	if res := f.run(); res.Processed != 0 {
		t.Errorf("run = %+v while an earlier change is uncommitted", res)
	}
	if err := slow.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	if res := f.run(); res.Delivered != 2 || f.rows(erp) != "PO-1=SLOW/ PO-2=FAST/" {
		t.Errorf("run = %+v, target = %q", res, f.rows(erp))
	}
}

func TestIntegrationOneProcessDeliversAtATime(t *testing.T) {
	f := newFixture(t, "postgres")
	erp := f.erpDatabase()
	f.exec(erp, ordersTable)
	f.run()
	f.write(nil, order(objstore.OpCreate, "PO-1", map[string]any{"status": "OPEN"}))
	unlock, locked, err := f.eng.lock(context.Background(), f.ont.APIName, false)
	if err != nil || !locked {
		t.Fatal(locked, err)
	}
	if res := f.run(); res.Processed != 0 {
		t.Errorf("run = %+v while another process delivers", res)
	}
	unlock()
	w := &Worker{Engine: f.eng, Ontologies: fixedOntology{f.ont}, Interval: 10 * time.Millisecond}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	done := make(chan struct{})
	go func() { w.Run(ctx); close(done) }()
	for f.rows(erp) == "" && ctx.Err() == nil {
		time.Sleep(10 * time.Millisecond)
	}
	cancel()
	<-done
	if got := f.rows(erp); got != "PO-1=OPEN/" {
		t.Errorf("target = %q, want the worker to deliver", got)
	}
}

type fixedOntology struct{ ont *spec.CompiledOntology }

func (o fixedOntology) Active(context.Context) (*spec.CompiledOntology, error) { return o.ont, nil }

// Needs a MySQL database in ONTO_TEST_MYSQL_DSN (go-sql-driver format).
func TestIntegrationMySQLTarget(t *testing.T) {
	dsn := os.Getenv("ONTO_TEST_MYSQL_DSN")
	if dsn == "" {
		t.Skip("ONTO_TEST_MYSQL_DSN not set")
	}
	f := newFixture(t, "mysql")
	t.Setenv("ONTO_SOURCE_ERP_DB_DSN", dsn)
	cfg, err := indexer.ParseMySQLDriverConfig(dsn)
	if err != nil {
		t.Fatal(err)
	}
	db, err := sql.Open("mysql", cfg.FormatDSN())
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	exec := func(q string) {
		t.Helper()
		if _, err := db.Exec(q); err != nil {
			t.Fatal(err)
		}
	}
	exec(`DROP TABLE IF EXISTS erp_orders`)
	exec(`CREATE TABLE erp_orders (order_id varchar(64), status_code varchar(16), qty int, price decimal(18,2), due_at datetime, tags json)`)
	f.run()
	f.write(nil, order(objstore.OpCreate, "PO-1", map[string]any{"status": "OPEN", "quantity": int64(1), "price": "2.50", "dueAt": "2026-12-18T08:00:00Z", "tags": []any{"rush"}}),
		order(objstore.OpCreate, "PO-2", map[string]any{"status": "A STATUS LONGER THAN THE COLUMN"}),
		order(objstore.OpCreate, "PO-3", map[string]any{"status": "OPEN"}))
	f.write(nil, order(objstore.OpModify, "PO-1", map[string]any{"status": "SHIPPED"}), order(objstore.OpDelete, "PO-3", nil))
	if res := f.run(); len(res.Held) != 1 || !strings.Contains(res.Held[0].Reason, "unique key") {
		t.Fatalf("run = %+v, want the sink held without a unique key", res)
	}
	exec(`ALTER TABLE erp_orders ADD PRIMARY KEY (order_id)`)
	if res := f.run(); res.Delivered != 3 || res.Failed != 1 {
		t.Fatalf("run = %+v, status = %+v", res, f.status())
	}
	var n int
	var status, price, tags string
	if err := db.QueryRow(`SELECT (SELECT count(*) FROM erp_orders), status_code, price, tags FROM erp_orders WHERE order_id = 'PO-1' AND due_at = '2026-12-18 08:00:00'`).
		Scan(&n, &status, &price, &tags); err != nil || n != 1 || status != "SHIPPED" || price != "2.50" || tags != `["rush"]` {
		t.Errorf("%d rows, PO-1 = %s %s %s, %v", n, status, price, tags, err)
	}
}

// acme shares the ontology with the default organization. Its changes must never get into the deployment's systems.
func acmeContext() context.Context { return tenant.WithOrg(context.Background(), "acme") }

func (f *fixture) deliver(ctx context.Context) *FlushResult {
	f.t.Helper()
	res, err := f.eng.ProcessOnce(ctx, f.ont)
	if err != nil {
		f.t.Fatal(err)
	}
	return res
}

func (f *fixture) writeForAcme(pk string) {
	f.t.Helper()
	ctx := acmeContext()
	if err := tenant.WithTx(ctx, f.pool, func(tx pgx.Tx) error {
		ed := order(objstore.OpCreate, pk, map[string]any{"status": "OPEN"})
		if _, err := f.store.ApplyEdits(ctx, tx, f.ont, []objstore.Edit{ed}); err != nil {
			return err
		}
		return objstore.EmitObjectEdited(ctx, tx, ed.Ref.Type, ed.Ref.PK, objstore.ObjectEditedPayload{Ontology: f.ont.APIName, Op: ed.Op})
	}); err != nil {
		f.t.Fatal(err)
	}
}

// organizationSecrets makes the engine resolve addresses like the services do, and returns what acme configures.
func (f *fixture) organizationSecrets() (configure func(address string), allow func(hosts ...string)) {
	f.t.Helper()
	clean := func() {
		// The audit ledger refuses DELETE.
		for _, stmt := range []string{`DELETE FROM oms.tenant_secret WHERE org_id = 'acme'`, `TRUNCATE oms.secret_audit`, `DELETE FROM oms.egress_policy WHERE org_id = 'acme'`} {
			if _, err := f.pool.Exec(context.Background(), stmt); err != nil {
				f.t.Fatal(err)
			}
		}
	}
	clean()
	f.t.Cleanup(clean)
	vault, err := secrets.NewStore(f.pool, []byte("0123456789abcdef0123456789abcdef"))
	if err != nil {
		f.t.Fatal(err)
	}
	egress := secrets.NewEgressStore(f.pool)
	f.eng.Targets = &Connectors{Egress: egress, Secrets: &secrets.Provider{BuiltIn: vault, Consumer: "automate-service"}}
	return func(address string) {
			f.t.Helper()
			if _, err := vault.Set(acmeContext(), "ann", secrets.SetSecretRequest{Name: "erp/orders", Value: address}); err != nil {
				f.t.Fatal(err)
			}
		}, func(hosts ...string) {
			f.t.Helper()
			if _, err := egress.UpsertPolicy(acmeContext(), "ann", secrets.EgressPolicy{AllowedHosts: hosts}); err != nil {
				f.t.Fatal(err)
			}
		}
}

func (f *fixture) held(reason string) {
	f.t.Helper()
	res := f.deliver(acmeContext())
	if res.Delivered != 0 || len(res.Held) != 1 || !strings.Contains(res.Held[0].Reason, reason) {
		f.t.Errorf("run of acme = %+v, want the sink held because of %q", res, reason)
	}
	st, err := f.eng.ListStatus(acmeContext(), f.ont)
	if err != nil || !strings.Contains(st[0].LastError, reason) {
		f.t.Errorf("status of acme = %+v, %v, want %q", st, err, reason)
	}
}

func TestIntegrationOrganizationsDeliverTheirOwnChangesToTheirOwnTarget(t *testing.T) {
	f := newFixture(t, "postgres")
	ofDeployment := f.erpDatabase()
	address, ofAcme := f.database("erp_orders_acme_test")
	f.exec(ofDeployment, ordersTable)
	f.exec(ofAcme, ordersTable)
	configure, allow := f.organizationSecrets()
	f.deliver(acmeContext())
	f.deliver(context.Background())
	f.writeForAcme("PO-ACME")
	f.deliver(context.Background())
	if got := f.rows(ofDeployment); got != "" {
		t.Fatalf("the default organization delivered %s", got)
	}

	t.Setenv("ERP_ORDERS_DSN", os.Getenv("ONTO_SOURCE_ERP_DB_DSN"))
	f.held("its dsnRef has to name a secret of the organization") // env://ERP_ORDERS_DSN is the deployment's
	conn := f.ont.Connectors["erp_db"]
	conn.DSNRef = "vault://erp/orders"
	f.ont.Connectors["erp_db"] = conn
	f.held(`the organization has no secret "erp/orders"`)
	configure(address)
	f.held("is not in the egress allowlist")
	u, err := url.Parse(address)
	if err != nil {
		t.Fatal(err)
	}
	allow(u.Host)
	f.deliver(acmeContext())
	if got := f.rows(ofAcme); got != "PO-ACME=OPEN/" {
		t.Errorf("target of acme = %q, want the held change", got)
	}

	f.write(nil, order(objstore.OpCreate, "PO-1", map[string]any{"status": "OPEN"}))
	f.deliver(context.Background())
	f.deliver(acmeContext())
	if got, other := f.rows(ofDeployment), f.rows(ofAcme); got != "PO-1=OPEN/" || other != "PO-ACME=OPEN/" {
		t.Errorf("target of the deployment = %q, of acme = %q", got, other)
	}
	for org, want := range map[string]int64{"acme": 1, "default": 1} {
		st, err := f.eng.ListStatus(tenant.WithOrg(context.Background(), org), f.ont)
		if err != nil || st[0].DeliveredCount != want {
			t.Errorf("%s: status = %+v, %v; want %d delivered", org, st, err, want)
		}
	}
}

// Kafka clients connect in the background, where the egress policy must still be that of the organization.
func TestIntegrationOrganizationsPublishToTheirOwnBrokers(t *testing.T) {
	f := newFixture(t, "postgres")
	brokers := func() (addr string, records func() int64) {
		t.Helper()
		cluster, err := kfake.NewCluster(kfake.NumBrokers(1), kfake.SeedTopics(1, "orders"))
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(cluster.Close)
		addr = strings.Join(cluster.ListenAddrs(), ",")
		return addr, func() int64 { return cluster.PartitionInfo("orders", 0).HighWatermark }
	}
	deploymentAddr, atDeployment := brokers()
	acmeAddr, atAcme := brokers()
	t.Setenv("ONTO_SOURCE_ERP_DB_DSN", deploymentAddr)
	f.ont.Connectors["erp_db"] = spec.Connector{Kind: "kafka", Topic: "orders", DSNRef: "vault://erp/orders"}
	configure, allow := f.organizationSecrets()
	f.deliver(acmeContext())
	f.writeForAcme("PO-ACME")
	f.held(`the organization has no secret "erp/orders"`)
	configure(acmeAddr)
	allow(acmeAddr)
	if res := f.deliver(acmeContext()); res.Delivered != 1 || atAcme() != 1 || atDeployment() != 0 {
		t.Errorf("run of acme = %+v; %d records at acme, %d at the deployment", res, atAcme(), atDeployment())
	}
}

func TestIntegrationWebhookTargetsGetTheCredentialsOfTheOrganization(t *testing.T) {
	f := newFixture(t, "postgres")
	var sent []string
	srv := httptest.NewServer(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) { sent = append(sent, r.Header.Get("Authorization")) }))
	defer srv.Close()
	hook := &spec.Webhook{Name: "erp", URL: srv.URL, Auth: spec.WebhookAuth{Type: "bearer", SecretRef: "env://ERP_TOKEN"}}
	f.ont.Webhooks = map[string]*spec.Webhook{"erp": hook}
	f.ont.WritebackSinks["orderSync"].Connector, f.ont.WritebackSinks["orderSync"].Webhook = "", "erp"
	t.Setenv("ERP_TOKEN", "deployment")
	configure, allow := f.organizationSecrets()
	allow(strings.TrimPrefix(srv.URL, "http://"))
	f.deliver(acmeContext())
	f.writeForAcme("PO-ACME")
	f.held("env://ERP_TOKEN")
	hook.Auth.SecretRef = "vault://erp/orders"
	f.held("vault://erp/orders")
	if len(sent) != 0 {
		t.Errorf("sent %q without credentials of acme", sent)
	}
	configure("acme")
	if res := f.deliver(acmeContext()); res.Delivered != 1 || len(sent) != 1 || sent[0] != "Bearer acme" {
		t.Errorf("run of acme = %+v, sent %q", res, sent)
	}
}
