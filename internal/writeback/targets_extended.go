package writeback

import (
	"bytes"
	"cmp"
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"strings"
	"time"

	"github.com/jackc/pgx/v5/pgconn"
	mssql "github.com/microsoft/go-mssqldb"
	"github.com/parquet-go/parquet-go"

	"github.com/acme/ontology/internal/attachment"
	"github.com/acme/ontology/internal/connector"
	"github.com/acme/ontology/internal/indexer"
	"github.com/acme/ontology/internal/spec"
	"github.com/acme/ontology/internal/tenant"
)

// ---------- Microsoft SQL Server (pure-Go go-mssqldb MERGE / DELETE) ----------

type mssqlTarget struct {
	db    *sql.DB
	table string
	pkCol string
}

func openMSSQL(ctx context.Context, ont *spec.CompiledOntology, sink *spec.WritebackSink, dsn string, dial pgconn.DialFunc) (Target, error) {
	db, err := indexer.OpenMSSQL(ctx, dsn, dial)
	if err != nil {
		return nil, fmt.Errorf("connector %q: %w", sink.Connector, err)
	}
	db.SetMaxOpenConns(1)
	return &mssqlTarget{
		db:    db,
		table: mssqlTableIdent(sink.TargetTable),
		pkCol: primaryColumn(ont, sink),
	}, nil
}

func quoteMSSQL(name string) string {
	return "[" + strings.ReplaceAll(name, "]", "]]") + "]"
}

func mssqlTableIdent(name string) string {
	return strings.Join(quoteAll(strings.SplitN(name, ".", 2), quoteMSSQL), ".")
}

// buildMSSQLMergeSQL constructs a parameterized T-SQL MERGE statement with bracket-quoted
// identifiers and @pN placeholders so SQL Server performs atomic idempotent upserts.
func buildMSSQLMergeSQL(tableIdent, pkCol string, cols []string, values []any) (string, []any) {
	quoted := quoteAll(cols, quoteMSSQL)
	srcSelect := make([]string, len(cols))
	updates := make([]string, 0, len(cols))
	srcCols := make([]string, len(cols))
	args := make([]any, len(cols))

	for i, col := range quoted {
		paramName := fmt.Sprintf("p%d", i+1)
		srcSelect[i] = fmt.Sprintf("@%s AS %s", paramName, col)
		srcCols[i] = "src." + col
		v := values[i]
		switch v.(type) {
		case map[string]any, []any, []string:
			if raw, err := json.Marshal(v); err == nil {
				v = string(raw)
			}
		}
		args[i] = sql.Named(paramName, v)
		if i > 0 {
			updates = append(updates, fmt.Sprintf("target.%s = src.%s", col, col))
		}
	}

	pkQ := quoteMSSQL(pkCol)
	var b strings.Builder
	fmt.Fprintf(&b, "MERGE %s AS target USING (SELECT %s) AS src ON target.%s = src.%s ",
		tableIdent, strings.Join(srcSelect, ", "), pkQ, pkQ)
	if len(updates) > 0 {
		fmt.Fprintf(&b, "WHEN MATCHED THEN UPDATE SET %s ", strings.Join(updates, ", "))
	}
	fmt.Fprintf(&b, "WHEN NOT MATCHED THEN INSERT (%s) VALUES (%s);",
		strings.Join(quoted, ", "), strings.Join(srcCols, ", "))
	return b.String(), args
}

func (t *mssqlTarget) Deliver(ctx context.Context, ev DeliveryEvent) error {
	if ev.Op == "DELETE" {
		_, err := t.db.ExecContext(ctx,
			fmt.Sprintf("DELETE FROM %s WHERE %s = @p1", t.table, quoteMSSQL(t.pkCol)),
			sql.Named("p1", ev.PK),
		)
		return classifyMSSQL(err)
	}
	cols, values := columnsOf(ev, t.pkCol)
	stmt, args := buildMSSQLMergeSQL(t.table, t.pkCol, cols, values)
	_, err := t.db.ExecContext(ctx, stmt, args...)
	return classifyMSSQL(err)
}

func classifyMSSQL(err error) error {
	if err == nil {
		return nil
	}
	var mErr mssql.Error
	if !errors.As(err, &mErr) {
		return unavailable(err)
	}
	switch mErr.Number {
	case 1205, 1222: // deadlock victim, lock timeout
		return unavailable(err)
	case 207, 208, 229, 911, 18456: // invalid column/object, permission denied, bad db, login failed
		return unusable(err)
	}
	return rejected(err)
}

func (t *mssqlTarget) Close() { _ = t.db.Close() }

// ---------- S3 Parquet Writeback Target (pure-Go parquet-go + aws-sdk-go-v2/service/s3) ----------

// ParquetWritebackRow is the canonical strongly-typed Apache Parquet row schema emitted by s3_parquet writeback sinks.
type ParquetWritebackRow struct {
	OutboxID       int64  `parquet:"outbox_id"`
	IdempotencyKey string `parquet:"idempotency_key"`
	Ontology       string `parquet:"ontology"`
	ObjectType     string `parquet:"object_type"`
	PK             string `parquet:"pk"`
	Op             string `parquet:"op"`
	OccurredAt     string `parquet:"occurred_at"`
	MappedProps    string `parquet:"mapped_props_json"`
}

// EncodeWritebackParquet serializes one or more writeback DeliveryEvents into an Apache Parquet binary buffer.
func EncodeWritebackParquet(events []DeliveryEvent) ([]byte, error) {
	rows := make([]ParquetWritebackRow, 0, len(events))
	for _, ev := range events {
		propsRaw, err := json.Marshal(ev.MappedProps)
		if err != nil {
			return nil, err
		}
		rows = append(rows, ParquetWritebackRow{
			OutboxID:       ev.OutboxID,
			IdempotencyKey: ev.IdempotencyKey,
			Ontology:       ev.Ontology,
			ObjectType:     ev.ObjectType,
			PK:             ev.PK,
			Op:             ev.Op,
			OccurredAt:     ev.OccurredAt.UTC().Format(time.RFC3339Nano),
			MappedProps:    string(propsRaw),
		})
	}
	var buf bytes.Buffer
	w := parquet.NewGenericWriter[ParquetWritebackRow](&buf)
	if _, err := w.Write(rows); err != nil {
		return nil, err
	}
	if err := w.Close(); err != nil {
		return nil, err
	}
	return buf.Bytes(), nil
}

type s3ParquetTarget struct {
	storage attachment.BlobStorage
	prefix  string
}

func openS3Parquet(ctx context.Context, c *Connectors, sink *spec.WritebackSink, conn spec.Connector) (Target, error) {
	prefix := strings.Trim(cmp.Or(strings.TrimSpace(sink.Prefix), strings.TrimSpace(conn.Prefix), strings.TrimSpace(sink.TargetTable)), "/")
	var s3Client *attachment.S3Client
	if tenant.OrgFrom(ctx) != tenant.DefaultOrgID {
		dsn, _, err := connector.Addresses{Secrets: c.Secrets, Egress: c.Egress}.DSN(ctx, sink.Connector, conn)
		if err != nil {
			return nil, fmt.Errorf("connector %q %w", sink.Connector, err)
		}
		parsed, err := parseS3WritebackClient(dsn, conn)
		if err != nil {
			return nil, fmt.Errorf("connector %q: %w", sink.Connector, err)
		}
		if c.Egress != nil {
			parsed.HTTP = c.Egress.Client(2 * time.Minute)
		}
		s3Client = parsed
	} else {
		envPrefix := "ONTO_SOURCE_" + strings.ToUpper(strings.ReplaceAll(sink.Connector, "-", "_"))
		if dsn := strings.TrimSpace(os.Getenv(envPrefix + "_DSN")); dsn != "" {
			parsed, err := parseS3WritebackClient(dsn, conn)
			if err != nil {
				return nil, fmt.Errorf("connector %q: %w", sink.Connector, err)
			}
			s3Client = parsed
		} else {
			s3Client = &attachment.S3Client{
				Endpoint:        cmp.Or(os.Getenv(envPrefix+"_ENDPOINT"), strings.TrimSpace(conn.BaseURL), os.Getenv("ONTO_S3_ENDPOINT")),
				Region:          cmp.Or(os.Getenv(envPrefix+"_REGION"), strings.TrimSpace(conn.Region), os.Getenv("ONTO_S3_REGION"), "us-east-1"),
				Bucket:          cmp.Or(os.Getenv(envPrefix+"_BUCKET"), strings.TrimSpace(conn.Bucket), os.Getenv("ONTO_S3_BUCKET")),
				AccessKeyID:     cmp.Or(os.Getenv(envPrefix+"_ACCESS_KEY"), os.Getenv("ONTO_S3_ACCESS_KEY")),
				SecretAccessKey: cmp.Or(os.Getenv(envPrefix+"_SECRET_KEY"), os.Getenv("ONTO_S3_SECRET_KEY")),
				PathStyle:       os.Getenv(envPrefix+"_PATH_STYLE") != "false",
			}
			if c.Egress != nil && strings.TrimSpace(conn.DSNRef) != "" {
				s3Client.HTTP = c.Egress.Client(2 * time.Minute)
			}
		}
		if s3Client.Bucket == "" {
			return nil, fmt.Errorf("connector %q: s3_parquet write-back requires bucket", sink.Connector)
		}
	}
	return &s3ParquetTarget{storage: s3Client, prefix: prefix}, nil
}

func parseS3WritebackClient(address string, conn spec.Connector) (*attachment.S3Client, error) {
	u, err := url.Parse(strings.TrimSpace(address))
	if err != nil || (u.Scheme != "https" && u.Scheme != "http") || u.Host == "" || u.User == nil {
		return nil, errors.New("invalid s3_parquet address (expected http(s)://accessKey:secretKey@host/bucket)")
	}
	secretKey, _ := u.User.Password()
	s3 := &attachment.S3Client{
		Endpoint:        u.Scheme + "://" + u.Host,
		Region:          cmp.Or(u.Query().Get("region"), strings.TrimSpace(conn.Region), "us-east-1"),
		Bucket:          cmp.Or(strings.Trim(u.Path, "/"), strings.TrimSpace(conn.Bucket)),
		AccessKeyID:     u.User.Username(),
		SecretAccessKey: secretKey,
		PathStyle:       u.Query().Get("pathStyle") != "false",
	}
	if s3.Bucket == "" || s3.AccessKeyID == "" || s3.SecretAccessKey == "" {
		return nil, errors.New("s3_parquet address missing bucket or credentials")
	}
	return s3, nil
}

func (t *s3ParquetTarget) Deliver(ctx context.Context, ev DeliveryEvent) error {
	data, err := EncodeWritebackParquet([]DeliveryEvent{ev})
	if err != nil {
		return rejected(err)
	}
	dt := ev.OccurredAt.UTC().Format("2006-01-02")
	safeKey := strings.NewReplacer("/", "_", ":", "_", " ", "_").Replace(ev.IdempotencyKey)
	if safeKey == "" {
		safeKey = fmt.Sprintf("ev_%d", ev.OutboxID)
	}
	objKey := fmt.Sprintf("%s/%s/dt=%s/%s.parquet", t.prefix, spec.ToSnake(ev.ObjectType), dt, safeKey)
	objKey = strings.TrimLeft(objKey, "/")
	if err := t.storage.PutObject(ctx, objKey, "application/vnd.apache.parquet", data); err != nil {
		return unavailable(err)
	}
	return nil
}

func (t *s3ParquetTarget) Close() {}

// ---------- REST Connector Writeback Target (OAuth2 Client Credentials + Idempotency + EgressStore) ----------

type restTarget struct {
	connectorName string
	conn          spec.Connector
	endpoint      string
	method        string
	hmacSecretRef string
	addresses     connector.Addresses
	client        *http.Client
}

func openREST(ctx context.Context, c *Connectors, sink *spec.WritebackSink, conn spec.Connector) (Target, error) {
	addr := connector.Addresses{Secrets: c.Secrets, Egress: c.Egress}
	if _, err := addr.BaseURL(ctx, sink.Connector, conn); err != nil {
		return nil, fmt.Errorf("connector %q %w", sink.Connector, err)
	}
	method := strings.ToUpper(strings.TrimSpace(sink.Method))
	if method == "" {
		method = http.MethodPost
	}
	baseClient := &http.Client{Timeout: 30 * time.Second}
	if c.Egress != nil {
		baseClient = c.Egress.Client(30 * time.Second)
	}
	return &restTarget{
		connectorName: sink.Connector,
		conn:          conn,
		endpoint:      strings.TrimSpace(sink.Endpoint),
		method:        method,
		hmacSecretRef: strings.TrimSpace(sink.HMACSecretRef),
		addresses:     addr,
		client:        baseClient,
	}, nil
}

func (t *restTarget) Deliver(ctx context.Context, ev DeliveryEvent) error {
	base, err := t.addresses.BaseURL(ctx, t.connectorName, t.conn)
	if err != nil {
		return unusable(err)
	}
	u, err := base.Join(t.endpoint)
	if err != nil {
		return unusable(err)
	}
	authHeader, err := t.addresses.Authorization(ctx, t.conn)
	if err != nil {
		return unusable(err)
	}
	payload, err := json.Marshal(ev)
	if err != nil {
		return rejected(err)
	}
	req, err := http.NewRequestWithContext(ctx, t.method, u.String(), bytes.NewReader(payload))
	if err != nil {
		return unusable(err)
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "application/json")
	req.Header.Set("Idempotency-Key", ev.IdempotencyKey)
	req.Header.Set("X-Onto-Idempotency-Key", ev.IdempotencyKey)
	if t.hmacSecretRef != "" {
		if t.addresses.Secrets == nil {
			return unusable(errors.New("hmacSecretRef requires a secret provider"))
		}
		sec, serr := t.addresses.Secrets.Secret(ctx, t.hmacSecretRef)
		if serr != nil || strings.TrimSpace(sec) == "" {
			return unusable(fmt.Errorf("resolve hmacSecretRef %q: %w", t.hmacSecretRef, serr))
		}
		mac := hmac.New(sha256.New, []byte(sec))
		_, _ = mac.Write(payload)
		req.Header.Set("X-Onto-Signature-256", "sha256="+hex.EncodeToString(mac.Sum(nil)))
	}
	for k, v := range t.conn.Headers {
		req.Header.Set(k, v)
	}
	if authHeader != "" {
		req.Header.Set("Authorization", authHeader)
	}
	httpClient := t.addresses.Client(ctx, t.client)
	resp, err := httpClient.Do(req)
	if err != nil {
		return unavailable(err)
	}
	defer resp.Body.Close()
	_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 1<<20))

	switch {
	case resp.StatusCode >= 200 && resp.StatusCode < 300:
		return nil
	case resp.StatusCode == http.StatusTooManyRequests || (resp.StatusCode >= 500 && resp.StatusCode <= 599):
		return unavailable(fmt.Errorf("rest writeback HTTP %d", resp.StatusCode))
	case resp.StatusCode == http.StatusUnauthorized || resp.StatusCode == http.StatusForbidden:
		return unusable(fmt.Errorf("rest writeback auth rejected HTTP %d", resp.StatusCode))
	default:
		return rejected(fmt.Errorf("rest writeback rejected HTTP %d", resp.StatusCode))
	}
}

func (t *restTarget) Close() {}
