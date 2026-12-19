package obs

import (
	"context"
	"errors"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/codes"
	"go.opentelemetry.io/otel/trace"

	"github.com/acme/ontology/internal/platform/metrics"
	"github.com/acme/ontology/internal/tenant"
)

// maxStatementAttr bounds the SQL text recorded on a span. Arguments are never recorded.
const maxStatementAttr = 2000

// PGTracer is a pgx.QueryTracer that records a client span and a latency metric per statement.
type PGTracer struct{}

var _ pgx.QueryTracer = PGTracer{}

type pgQueryKey struct{}

type pgQuery struct {
	span      trace.Span
	start     time.Time
	operation string
}

// sqlOperation returns the statement's leading keyword from a small fixed set (bounded labels).
func sqlOperation(sql string) string {
	s := strings.TrimLeft(sql, " \t\r\n(")
	end := strings.IndexAny(s, " \t\r\n(")
	if end < 0 {
		end = len(s)
	}
	switch op := strings.ToUpper(s[:end]); op {
	case "SELECT", "INSERT", "UPDATE", "DELETE", "WITH", "BEGIN", "COMMIT", "ROLLBACK", "CREATE", "DROP",
		"ALTER", "TRUNCATE", "LISTEN", "NOTIFY", "COPY":
		return op
	}
	return "OTHER"
}

// TraceQueryStart implements pgx.QueryTracer.
func (PGTracer) TraceQueryStart(ctx context.Context, _ *pgx.Conn, data pgx.TraceQueryStartData) context.Context {
	op := sqlOperation(data.SQL)
	stmt := data.SQL
	if len(stmt) > maxStatementAttr {
		stmt = stmt[:maxStatementAttr]
	}
	ctx, span := tracer().Start(ctx, "db "+op, trace.WithSpanKind(trace.SpanKindClient),
		trace.WithAttributes(
			attribute.String("db.system", "postgresql"),
			attribute.String("db.operation.name", op),
			attribute.String("db.query.text", stmt),
		))
	return context.WithValue(ctx, pgQueryKey{}, &pgQuery{span: span, start: time.Now(), operation: op})
}

// TraceQueryEnd implements pgx.QueryTracer.
func (PGTracer) TraceQueryEnd(ctx context.Context, _ *pgx.Conn, data pgx.TraceQueryEndData) {
	q, ok := ctx.Value(pgQueryKey{}).(*pgQuery)
	if !ok {
		return
	}
	err := data.Err
	if errors.Is(err, pgx.ErrNoRows) {
		err = nil // an empty result is not a failure
	}
	if err != nil {
		q.span.RecordError(err)
		q.span.SetStatus(codes.Error, err.Error())
	}
	q.span.End()
	metrics.ObserveDBQuery(q.operation, err, time.Since(q.start))
}

// NewPool opens a pool to the platform database whose queries produce spans and metrics. Its connections name the
// organization they work for, see tenant.ConfigurePool.
func NewPool(ctx context.Context, dsn string) (*pgxpool.Pool, error) {
	return newPool(ctx, dsn, tenant.ConfigurePool)
}

// NewWorkerPool is NewPool for a service whose replicas take over from each other. The transactions of a replica keep
// the next one waiting, so PostgreSQL has to notice within half a minute when the replica or its machine is gone.
func NewWorkerPool(ctx context.Context, dsn string) (*pgxpool.Pool, error) {
	return newPool(ctx, dsn, func(cfg *pgxpool.Config) {
		tenant.ConfigurePool(cfg)
		cfg.AfterConnect = func(ctx context.Context, conn *pgx.Conn) error {
			_, err := conn.Exec(ctx, `SET tcp_keepalives_idle = 10; SET tcp_keepalives_interval = 5; SET tcp_keepalives_count = 3;
SET tcp_user_timeout = '25s'; SET client_connection_check_interval = '5s'`)
			return err
		}
	})
}

// NewSourcePool opens a pool to a database of somebody else, such as the source of a connector.
func NewSourcePool(ctx context.Context, dsn string) (*pgxpool.Pool, error) {
	return newPool(ctx, dsn, func(*pgxpool.Config) {})
}

func newPool(ctx context.Context, dsn string, configure func(*pgxpool.Config)) (*pgxpool.Pool, error) {
	cfg, err := pgxpool.ParseConfig(dsn)
	if err != nil {
		return nil, err
	}
	cfg.ConnConfig.Tracer = PGTracer{}
	configure(cfg)
	return pgxpool.NewWithConfig(ctx, cfg)
}
