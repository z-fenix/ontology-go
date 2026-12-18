package writeback

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"os"
	"slices"
	"strings"
	"time"

	"github.com/go-sql-driver/mysql"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/twmb/franz-go/pkg/kerr"
	"github.com/twmb/franz-go/pkg/kgo"

	"github.com/acme/ontology/internal/indexer"
	"github.com/acme/ontology/internal/secrets"
	"github.com/acme/ontology/internal/spec"
	"github.com/acme/ontology/internal/webhook"
)

const dialTimeout = 10 * time.Second

// outcome says what a failed delivery means for the sink.
type outcome struct {
	err   error
	retry bool // another attempt may succeed
	hold  bool // the target cannot be used; the sink waits instead of giving the change up
}

func (o *outcome) Error() string { return o.err.Error() }
func (o *outcome) Unwrap() error { return o.err }

func rejected(err error) error    { return &outcome{err: err} }                          // this change only
func unusable(err error) error    { return &outcome{err: err, hold: true} }              // until somebody fixes it
func unavailable(err error) error { return &outcome{err: err, hold: true, retry: true} } // probably for a while

func retryable(err error) bool {
	var o *outcome
	return !errors.As(err, &o) || o.retry
}

func holdsSink(err error) bool {
	var o *outcome
	return errors.As(err, &o) && o.hold
}

// Connectors opens the connectors and webhooks an ontology declares.
type Connectors struct {
	Egress  *secrets.EgressStore
	Secrets webhook.SecretProvider
}

// Open implements TargetOpener.
func (c *Connectors) Open(ctx context.Context, ont *spec.CompiledOntology, sink *spec.WritebackSink) (Target, error) {
	if sink.Webhook != "" {
		wh := ont.Webhooks[sink.Webhook]
		if wh == nil {
			return nil, fmt.Errorf("webhook %q is not declared", sink.Webhook)
		}
		if strings.Contains(wh.URL, "{{") {
			return nil, fmt.Errorf("webhook %q has a URL template, which only actions can fill in", sink.Webhook)
		}
		exec := webhook.NewExecutor(c.Secrets, nil)
		exec.Egress = c.Egress
		return &webhookTarget{hook: wh, exec: exec}, nil
	}
	conn, ok := ont.Connectors[sink.Connector]
	if !ok {
		return nil, fmt.Errorf("connector %q is not declared", sink.Connector)
	}
	dsn, dial, err := c.address(ctx, sink.Connector, conn)
	if err != nil {
		return nil, err
	}
	switch strings.ToLower(conn.Kind) {
	case "", "postgres":
		return openPostgres(ctx, ont, sink, dsn, dial)
	case "mysql":
		return openMySQL(ctx, ont, sink, dsn, dial)
	case "kafka":
		topic := sink.Topic
		if topic == "" {
			topic = conn.Topic
		}
		return openKafka(topic, dsn, dial)
	}
	return nil, fmt.Errorf("connector %q: write-back to %s is not supported", sink.Connector, conn.Kind)
}

// address resolves where a connector points. ONTO_SOURCE_<CONNECTOR>_DSN is the operator's own choice; an address
// that comes from the ontology's dsnRef has to be allowed by the egress policy.
func (c *Connectors) address(ctx context.Context, name string, conn spec.Connector) (string, pgconn.DialFunc, error) {
	env := "ONTO_SOURCE_" + strings.ToUpper(strings.ReplaceAll(name, "-", "_")) + "_DSN"
	if dsn := strings.TrimSpace(os.Getenv(env)); dsn != "" {
		return dsn, nil, nil
	}
	if conn.DSNRef == "" || c.Secrets == nil {
		return "", nil, fmt.Errorf("connector %q has no address: set %s", name, env)
	}
	dsn, err := c.Secrets.Secret(ctx, conn.DSNRef)
	if err != nil {
		return "", nil, fmt.Errorf("connector %q has no address: set %s or its dsnRef: %w", name, env, err)
	}
	return strings.TrimSpace(dsn), c.Egress.DialContext, nil
}

// primaryColumn is the column of the target table that holds the object's primary key.
func primaryColumn(ont *spec.CompiledOntology, sink *spec.WritebackSink) string {
	ot := ont.ObjectTypes[sink.ObjectType]
	if ot == nil || ot.PrimaryKey == "" {
		return "id"
	}
	if col := sink.ColumnMapping[ot.PrimaryKey]; col != "" {
		return col
	}
	return spec.ToSnake(ot.PrimaryKey)
}

// columnsOf lists the mapped columns and their values in a stable order, the primary key always among them.
func columnsOf(ev DeliveryEvent, pkCol string) (cols []string, values []any) {
	for col := range ev.MappedProps {
		if col != pkCol {
			cols = append(cols, col)
		}
	}
	slices.Sort(cols)
	cols = append([]string{pkCol}, cols...)
	values = make([]any, len(cols))
	values[0] = ev.PK
	for i, col := range cols[1:] {
		values[i+1] = ev.MappedProps[col]
	}
	return cols, values
}

func quoteAll(names []string, quote func(string) string) []string {
	out := make([]string, len(names))
	for i, n := range names {
		out[i] = quote(n)
	}
	return out
}

// ---------- PostgreSQL ----------

type postgresTarget struct {
	conn  *pgx.Conn
	table string
	pkCol string
}

func openPostgres(ctx context.Context, ont *spec.CompiledOntology, sink *spec.WritebackSink, dsn string, dial pgconn.DialFunc) (Target, error) {
	cfg, err := pgx.ParseConfig(dsn)
	if err != nil {
		return nil, fmt.Errorf("connector %q: invalid PostgreSQL address", sink.Connector) // the cause may quote the password
	}
	cfg.ConnectTimeout = dialTimeout
	if dial != nil {
		cfg.DialFunc = dial
		cfg.LookupFunc = func(_ context.Context, host string) ([]string, error) { return []string{host}, nil }
	}
	conn, err := pgx.ConnectConfig(ctx, cfg)
	if err != nil {
		return nil, fmt.Errorf("connector %q: %w", sink.Connector, err)
	}
	t := &postgresTarget{conn: conn, table: postgresTable(sink.TargetTable), pkCol: primaryColumn(ont, sink)}
	// The author of an ontology chooses the table. In a platform database that could be anybody's accounts,
	// permissions or objects, past every check, so such a database is never a target.
	var platform bool
	if err := conn.QueryRow(ctx, `
SELECT EXISTS (SELECT 1 FROM pg_class c JOIN pg_namespace n ON n.oid = c.relnamespace
               WHERE n.nspname = 'edits' AND c.relname = 'outbox')`).Scan(&platform); err != nil {
		t.Close()
		return nil, fmt.Errorf("connector %q: %w", sink.Connector, err)
	}
	if platform {
		t.Close()
		return nil, fmt.Errorf("connector %q points at an ontology platform database; write-back needs a database of its own", sink.Connector)
	}
	return t, nil
}

func postgresTable(name string) string {
	return pgx.Identifier(strings.SplitN(name, ".", 2)).Sanitize()
}

func quotePostgres(name string) string { return pgx.Identifier{name}.Sanitize() }

func (t *postgresTarget) Deliver(ctx context.Context, ev DeliveryEvent) error {
	if ev.Op == "DELETE" {
		_, err := t.conn.Exec(ctx, fmt.Sprintf(`DELETE FROM %s WHERE %s = $1`, t.table, quotePostgres(t.pkCol)), ev.PK)
		return t.classify(err)
	}
	cols, values := columnsOf(ev, t.pkCol)
	quoted := quoteAll(cols, quotePostgres)
	holders, updates := make([]string, len(cols)), make([]string, 0, len(cols))
	for i, col := range quoted {
		holders[i] = fmt.Sprintf("$%d", i+1)
		if i > 0 {
			updates = append(updates, col+" = EXCLUDED."+col)
		}
	}
	onConflict := "NOTHING"
	if len(updates) > 0 {
		onConflict = "UPDATE SET " + strings.Join(updates, ", ")
	}
	_, err := t.conn.Exec(ctx, fmt.Sprintf(`INSERT INTO %s (%s) VALUES (%s) ON CONFLICT (%s) DO %s`,
		t.table, strings.Join(quoted, ", "), strings.Join(holders, ", "), quoted[0], onConflict), values...)
	return t.classify(err)
}

func (t *postgresTarget) classify(err error) error {
	if err == nil {
		return nil
	}
	var pgErr *pgconn.PgError
	if !errors.As(err, &pgErr) {
		if t.conn.IsClosed() {
			return unavailable(err)
		}
		return rejected(err) // a value that does not fit the column type
	}
	switch pgErr.Code[:2] {
	case "22", "23": // invalid value, violated constraint
		return rejected(err)
	case "40", "55": // serialization failure, deadlock, lock not available
		return unavailable(err)
	}
	return unusable(err) // unknown table or column, missing privilege or unique index, server shutting down
}

func (t *postgresTarget) Close() {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	_ = t.conn.Close(ctx)
}

// ---------- MySQL ----------

type mysqlTarget struct {
	db    *sql.DB
	table string
	pkCol string
}

func openMySQL(ctx context.Context, ont *spec.CompiledOntology, sink *spec.WritebackSink, dsn string, dial pgconn.DialFunc) (Target, error) {
	cfg, err := indexer.ParseMySQLDriverConfig(dsn)
	if err != nil {
		return nil, fmt.Errorf("connector %q: invalid MySQL address", sink.Connector)
	}
	if dial != nil {
		cfg.DialFunc = dial
	}
	connector, err := mysql.NewConnector(cfg)
	if err != nil {
		return nil, fmt.Errorf("connector %q: %w", sink.Connector, err)
	}
	db := sql.OpenDB(connector)
	db.SetMaxOpenConns(1)
	t := &mysqlTarget{db: db, table: mysqlTable(sink.TargetTable), pkCol: primaryColumn(ont, sink)}

	// Without a unique key on exactly the primary key column, an upsert would add a row for every change.
	schema, table, qualified := strings.Cut(sink.TargetTable, ".")
	if !qualified {
		schema, table = cfg.DBName, sink.TargetTable
	}
	var unique bool
	if err := db.QueryRowContext(ctx, `
SELECT EXISTS (SELECT 1 FROM information_schema.statistics
               WHERE table_schema = ? AND table_name = ? AND non_unique = 0
               GROUP BY index_name HAVING COUNT(*) = 1 AND LOWER(MAX(column_name)) = LOWER(?))`,
		schema, table, t.pkCol).Scan(&unique); err != nil {
		t.Close()
		return nil, fmt.Errorf("connector %q: %w", sink.Connector, err)
	}
	if !unique {
		t.Close()
		return nil, fmt.Errorf("connector %q: table %s does not exist or has no unique key on column %s alone", sink.Connector, sink.TargetTable, t.pkCol)
	}
	return t, nil
}

func quoteMySQL(name string) string { return "`" + strings.ReplaceAll(name, "`", "``") + "`" }

func mysqlTable(name string) string {
	return strings.Join(quoteAll(strings.SplitN(name, ".", 2), quoteMySQL), ".")
}

func (t *mysqlTarget) Deliver(ctx context.Context, ev DeliveryEvent) error {
	if ev.Op == "DELETE" {
		_, err := t.db.ExecContext(ctx, fmt.Sprintf("DELETE FROM %s WHERE %s = ?", t.table, quoteMySQL(t.pkCol)), ev.PK)
		return classifyMySQL(err)
	}
	cols, values := columnsOf(ev, t.pkCol)
	for i, v := range values {
		switch v.(type) {
		case map[string]any, []any, []string:
			raw, err := json.Marshal(v)
			if err != nil {
				return rejected(err)
			}
			values[i] = string(raw)
		}
	}
	quoted := quoteAll(cols, quoteMySQL)
	updates := make([]string, len(quoted))
	for i, col := range quoted {
		updates[i] = col + " = VALUES(" + col + ")"
	}
	_, err := t.db.ExecContext(ctx, fmt.Sprintf("INSERT INTO %s (%s) VALUES (%s) ON DUPLICATE KEY UPDATE %s",
		t.table, strings.Join(quoted, ", "), strings.TrimSuffix(strings.Repeat("?, ", len(cols)), ", "), strings.Join(updates, ", ")), values...)
	return classifyMySQL(err)
}

func classifyMySQL(err error) error {
	if err == nil {
		return nil
	}
	var myErr *mysql.MySQLError
	if !errors.As(err, &myErr) {
		if strings.HasPrefix(err.Error(), "sql: converting argument") {
			return rejected(err)
		}
		return unavailable(err)
	}
	switch myErr.Number {
	case 1205, 1213: // lock wait timeout, deadlock
		return unavailable(err)
	case 1044, 1045, 1049, 1054, 1142, 1143, 1146, 1290, 1836: // access, unknown database, column or table, read-only
		return unusable(err)
	}
	return rejected(err)
}

func (t *mysqlTarget) Close() { _ = t.db.Close() }

// ---------- Kafka ----------

type kafkaTarget struct {
	client *kgo.Client
	topic  string
}

func openKafka(topic, dsn string, dial pgconn.DialFunc) (Target, error) {
	opts := []kgo.Opt{
		kgo.SeedBrokers(indexer.ParseKafkaBrokers(dsn)...),
		kgo.ClientID("ontology-writeback"),
		kgo.DialTimeout(dialTimeout),
		kgo.RecordDeliveryTimeout(30 * time.Second),
	}
	if dial != nil {
		opts = append(opts, kgo.Dialer(dial))
	}
	client, err := kgo.NewClient(opts...)
	if err != nil {
		return nil, err
	}
	return &kafkaTarget{client: client, topic: topic}, nil
}

// Deliver writes ev as JSON, keyed by the object's primary key so that its changes stay in order.
func (t *kafkaTarget) Deliver(ctx context.Context, ev DeliveryEvent) error {
	value, err := json.Marshal(ev)
	if err != nil {
		return rejected(err)
	}
	err = t.client.ProduceSync(ctx, &kgo.Record{Topic: t.topic, Key: []byte(ev.PK), Value: value,
		Headers: []kgo.RecordHeader{{Key: "idempotency-key", Value: []byte(ev.IdempotencyKey)}}}).FirstErr()
	switch {
	case err == nil:
		return nil
	case errors.Is(err, kerr.MessageTooLarge), errors.Is(err, kerr.InvalidRecord):
		return rejected(err)
	}
	return unusable(err) // the client has retried already
}

func (t *kafkaTarget) Close() { t.client.Close() }

// ---------- Webhook ----------

type webhookTarget struct {
	hook *spec.Webhook
	exec *webhook.Executor
}

// Deliver sends ev as the JSON body; the body template of the webhook is for actions.
func (t *webhookTarget) Deliver(ctx context.Context, ev DeliveryEvent) error {
	raw, err := json.Marshal(ev)
	if err != nil {
		return rejected(err)
	}
	var body map[string]any
	if err := json.Unmarshal(raw, &body); err != nil {
		return rejected(err)
	}
	_, err = t.exec.Do(ctx, webhook.Request{Name: t.hook.Name, Method: t.hook.Method, URL: t.hook.URL, Body: body,
		TimeoutMs: t.hook.TimeoutMs, Auth: t.hook.Auth, Headers: map[string]string{"X-Onto-Idempotency-Key": ev.IdempotencyKey},
	}, ev.IdempotencyKey)
	if err == nil {
		return nil
	}
	var failure *webhook.Error
	if !errors.As(err, &failure) {
		return unavailable(err)
	}
	switch {
	case failure.Status == 0 && !failure.Retryable: // refused by the egress policy, missing credentials
		return unusable(err)
	case failure.Status == 0, failure.Status == http.StatusTooManyRequests,
		failure.Status >= http.StatusBadGateway && failure.Status <= http.StatusGatewayTimeout:
		return unavailable(err)
	case failure.Status == http.StatusUnauthorized:
		return unusable(err)
	}
	return &outcome{err: err, retry: failure.Retryable}
}

func (t *webhookTarget) Close() {}
