package indexer

import (
	"cmp"
	"context"
	"crypto/tls"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"net/url"
	"os"
	"reflect"
	"strings"
	"time"

	"github.com/jackc/pgx/v5/pgconn"
	"github.com/twmb/franz-go/pkg/kgo"

	"github.com/acme/ontology/internal/attachment"
	"github.com/acme/ontology/internal/connector"
	"github.com/acme/ontology/internal/platform/obs"
	"github.com/acme/ontology/internal/secrets"
	"github.com/acme/ontology/internal/spec"
	"github.com/acme/ontology/internal/tenant"
	"github.com/acme/ontology/internal/webhook"
)

// ErrNotConfigured means that a connector has no address. Its object and link types are left out.
var ErrNotConfigured = errors.New("has no address")

// Connection is an open source. Change events come from Kafka, rows from everything else.
type Connection struct {
	Rows  RowSource
	Kafka *KafkaSource
	Close func() // nil if there is nothing to close
}

// Addresses knows where the connectors of an ontology point for one organization.
type Addresses interface {
	// Revision returns a value that changes whenever the connector has to be opened anew.
	Revision(ctx context.Context, name string, conn spec.Connector) (any, error)
	Open(ctx context.Context, name string, conn spec.Connector) (Connection, error)
}

// Connections keeps the sources of one ontology open between rounds. It is not safe for concurrent use.
type Connections struct {
	Addresses Addresses

	open   map[string]openConnection
	failed map[string]error // why a connector cannot be used in this round
	noted  map[string]string
}

type openConnection struct {
	Connection
	revision any
}

// refresh opens the sources that are new or whose address has changed, and closes those no longer needed.
func (c *Connections) refresh(ctx context.Context, ont *spec.CompiledOntology) {
	if c.open == nil {
		c.open, c.noted = map[string]openConnection{}, map[string]string{}
	}
	c.failed = map[string]error{}
	for name := range c.open {
		if _, ok := ont.Connectors[name]; !ok {
			c.close(name)
		}
	}
	// Determine which REST connectors are referenced by materialized (non-virtual) object types.
	materializedREST := map[string]bool{}
	for _, ot := range ont.ObjectTypes {
		if ot == nil {
			continue
		}
		for _, ds := range ot.EffectiveDatasources() {
			if ds != nil && ds.Mode != spec.DatasourceModeVirtual {
				materializedREST[ds.Connector] = true
			}
		}
	}
	for _, name := range sortedKeys(ont.Connectors) {
		conn := ont.Connectors[name]
		switch conn.Kind {
		case "timeseries_http", "timeseries_function", "webhook_push":
			continue // read on demand or pushed via /api/v1/ingest
		case "rest":
			if !materializedREST[name] {
				continue
			}
		}
		if err := c.connect(ctx, name, conn); err != nil {
			c.failed[name] = fmt.Errorf("connector %q %w", name, err)
		}
	}
}

func (c *Connections) connect(ctx context.Context, name string, conn spec.Connector) error {
	revision, err := c.Addresses.Revision(ctx, name, conn)
	if err != nil {
		c.close(name)
		return err
	}
	if cur, ok := c.open[name]; ok {
		if reflect.DeepEqual(cur.revision, revision) {
			return nil
		}
		c.close(name)
	}
	opened, err := c.Addresses.Open(ctx, name, conn)
	if err != nil {
		return err
	}
	c.open[name] = openConnection{Connection: opened, revision: revision}
	return nil
}

func (c *Connections) close(name string) {
	if cur, ok := c.open[name]; ok {
		if cur.Close != nil {
			cur.Close()
		}
		delete(c.open, name)
	}
}

// Close closes every source.
func (c *Connections) Close() {
	for _, name := range sortedKeys(c.open) {
		c.close(name)
	}
}

// leftOut says why the types of a connector are left out, or returns "".
func (c *Connections) leftOut(connector string) string {
	if err := c.failed[connector]; errors.Is(err, ErrNotConfigured) {
		return err.Error()
	}
	return ""
}

// news reports whether a type is left out for another reason than in the last round, "" for being synchronized.
func (c *Connections) news(source, reason string) bool {
	if c.noted[source] == reason {
		return false
	}
	c.noted[source] = reason
	return reason != ""
}

// OperatorAddresses are those of the deployment: ONTO_SOURCE_<CONNECTOR>_DSN and, for files on S3, the variables
// with the same prefix. They serve the default organization only.
type OperatorAddresses struct {
	Secrets webhook.SecretProvider
}

func operatorVariable(connector string) string {
	return "ONTO_SOURCE_" + strings.ToUpper(strings.ReplaceAll(connector, "-", "_"))
}

// Revision implements Addresses. The environment does not change while the process runs.
func (OperatorAddresses) Revision(_ context.Context, _ string, conn spec.Connector) (any, error) {
	return conn, nil
}

// Open implements Addresses.
func (o OperatorAddresses) Open(ctx context.Context, name string, conn spec.Connector) (Connection, error) {
	prefix := operatorVariable(name)
	addr := connector.Addresses{Secrets: o.Secrets}
	if conn.Kind == "s3_parquet" {
		s3 := &attachment.S3Client{
			Endpoint:        cmp.Or(os.Getenv(prefix+"_ENDPOINT"), os.Getenv("ONTO_S3_ENDPOINT")),
			Region:          cmp.Or(os.Getenv(prefix+"_REGION"), conn.Region),
			Bucket:          cmp.Or(os.Getenv(prefix+"_BUCKET"), conn.Bucket),
			AccessKeyID:     cmp.Or(os.Getenv(prefix+"_ACCESS_KEY"), os.Getenv("ONTO_S3_ACCESS_KEY")),
			SecretAccessKey: cmp.Or(os.Getenv(prefix+"_SECRET_KEY"), os.Getenv("ONTO_S3_SECRET_KEY")),
			PathStyle:       os.Getenv(prefix+"_PATH_STYLE") != "false",
		}
		if s3.Endpoint == "" || s3.Bucket == "" {
			return Connection{}, fmt.Errorf("%w: set %s_ENDPOINT and the bucket", ErrNotConfigured, prefix)
		}
		return Connection{Rows: NewS3ParquetSource(s3, conn.Prefix)}, nil
	}
	if conn.Kind == "rest" {
		if _, err := addr.BaseURL(ctx, name, conn); err != nil {
			return Connection{}, fmt.Errorf("%w: %v", ErrNotConfigured, err)
		}
		return Connection{Rows: &RESTSource{ConnectorName: name, Connector: conn, Addresses: addr}}, nil
	}
	dsn := strings.TrimSpace(os.Getenv(prefix + "_DSN"))
	if dsn == "" {
		return Connection{}, fmt.Errorf("%w: set %s_DSN", ErrNotConfigured, prefix)
	}
	tlsCfg, err := addr.TLSConfig(ctx, conn.TLS)
	if err != nil {
		return Connection{}, fmt.Errorf("cannot be used: %w", err)
	}
	switch conn.Kind {
	case "", "postgres":
		if tlsCfg != nil {
			pool, err := OpenPostgresWithTLS(ctx, dsn, nil, tlsCfg)
			if err != nil {
				return Connection{}, ErrInvalidAddress
			}
			return Connection{Rows: &PostgresSource{Q: pool, DSN: dsn}, Close: pool.Close}, nil
		}
		pool, err := obs.NewSourcePool(ctx, dsn)
		if err != nil {
			return Connection{}, ErrInvalidAddress
		}
		return Connection{Rows: &PostgresSource{Q: pool, DSN: dsn}, Close: pool.Close}, nil
	case "mysql":
		source, err := NewMySQLSourceWithTLS(dsn, nil, tlsCfg)
		if err != nil {
			return Connection{}, ErrInvalidAddress
		}
		return Connection{Rows: source, Close: func() { _ = source.Close() }}, nil
	case "mssql":
		source, err := NewMSSQLSource(dsn)
		if err != nil {
			return Connection{}, ErrInvalidAddress
		}
		return Connection{Rows: source, Close: func() { _ = source.Close() }}, nil
	case "clickhouse":
		source, err := OpenClickHouse(ctx, dsn, conn, nil)
		if err != nil {
			return Connection{}, ErrInvalidAddress
		}
		return Connection{Rows: source, Close: func() { _ = source.Close() }}, nil
	case "sftp":
		cfg, err := ParseSFTPConfig(dsn, conn)
		if err != nil {
			return Connection{}, err
		}
		source, err := NewSFTPSource(cfg)
		if err != nil {
			return Connection{}, err
		}
		return Connection{Rows: source}, nil
	case "kafka":
		return kafkaConnection(dsn, cmp.Or(os.Getenv(prefix+"_TOPIC"), conn.Topic), "ontology-indexer-"+name, nil, tlsCfg)
	}
	return Connection{}, fmt.Errorf("is of kind %q, which cannot be synchronized", conn.Kind)
}

// OrganizationAddresses are those that an organization has put into its own secrets, where the connector's dsnRef
// (vault://<name>) says. Its egress policy has to allow them. Nothing of the deployment's configuration is used, as
// that would give the organization somebody else's data.
type OrganizationAddresses struct {
	Secrets *secrets.Store // nil if the deployment has none
	Egress  *secrets.EgressStore
}

// Revision implements Addresses.
func (a OrganizationAddresses) Revision(ctx context.Context, _ string, conn spec.Connector) (any, error) {
	ref, ok := strings.CutPrefix(strings.TrimSpace(conn.DSNRef), "vault://")
	if !ok {
		return nil, fmt.Errorf("%w: its dsnRef has to name a secret of the organization (vault://<name>)", ErrNotConfigured)
	}
	version, err := a.Secrets.Version(ctx, ref)
	switch {
	case errors.Is(err, secrets.ErrNotFound):
		return nil, fmt.Errorf("%w: the organization has no secret %q", ErrNotConfigured, ref)
	case errors.Is(err, secrets.ErrMasterKeyNotConfigured):
		return nil, fmt.Errorf("%w: the secrets of organizations are not available to the indexer", ErrNotConfigured)
	case err != nil:
		return nil, fmt.Errorf("cannot be used: %w", err)
	}
	policy, err := a.Egress.GetPolicy(ctx)
	if err != nil {
		return nil, fmt.Errorf("cannot be used: the egress policy is not available: %w", err)
	}
	var tlsVers []string
	if conn.TLS != nil {
		for _, tref := range []string{conn.TLS.CACertSecretRef, conn.TLS.ClientCertSecretRef, conn.TLS.ClientKeySecretRef} {
			if name, ok := strings.CutPrefix(strings.TrimSpace(tref), "vault://"); ok && name != "" {
				if v, verr := a.Secrets.Version(ctx, name); verr == nil {
					tlsVers = append(tlsVers, v)
				}
			}
		}
	}
	return []any{conn, version, policy, tlsVers}, nil
}

// Open implements Addresses.
func (a OrganizationAddresses) Open(ctx context.Context, name string, conn spec.Connector) (Connection, error) {
	address, err := a.Secrets.Resolve(ctx, strings.TrimPrefix(strings.TrimSpace(conn.DSNRef), "vault://"), "system", "indexer")
	if err != nil {
		return Connection{}, fmt.Errorf("cannot be used: %w", err)
	}
	if address = strings.TrimSpace(address); address == "" {
		return Connection{}, fmt.Errorf("%w: the secret is empty", ErrNotConfigured)
	}
	org := tenant.OrgFrom(ctx)
	dial := func(ctx context.Context, network, addr string) (net.Conn, error) { // pools also dial on their own
		return a.Egress.DialContext(tenant.WithOrg(ctx, org), network, addr)
	}
	addrHelper := connector.Addresses{Secrets: &secrets.Provider{BuiltIn: a.Secrets, Consumer: "indexer"}, Egress: a.Egress}
	tlsCfg, err := addrHelper.TLSConfig(ctx, conn.TLS)
	if err != nil {
		return Connection{}, fmt.Errorf("cannot be used: %w", err)
	}
	switch conn.Kind {
	case "", "postgres":
		pool, err := OpenPostgresWithTLS(ctx, address, dial, tlsCfg)
		if err != nil {
			return Connection{}, fmt.Errorf("cannot be used: %w", err)
		}
		return Connection{Rows: &PostgresSource{Q: pool, DSN: address, Dial: dial}, Close: pool.Close}, nil
	case "mysql":
		db, err := OpenMySQLWithTLS(ctx, address, dial, tlsCfg)
		if err != nil {
			return Connection{}, fmt.Errorf("cannot be used: %w", err)
		}
		return Connection{Rows: &MySQLSource{DB: db, DSN: address, Dial: dial, TLS: tlsCfg}, Close: func() { _ = db.Close() }}, nil
	case "mssql":
		db, err := OpenMSSQL(ctx, address, dial)
		if err != nil {
			return Connection{}, fmt.Errorf("cannot be used: %w", err)
		}
		return Connection{Rows: &MSSQLSource{DB: db}, Close: func() { _ = db.Close() }}, nil
	case "clickhouse":
		source, err := OpenClickHouse(ctx, address, conn, dial)
		if err != nil {
			return Connection{}, fmt.Errorf("cannot be used: %w", err)
		}
		return Connection{Rows: source, Close: func() { _ = source.Close() }}, nil
	case "rest":
		if _, err := addrHelper.BaseURL(ctx, name, conn); err != nil {
			return Connection{}, fmt.Errorf("cannot be used: %w", err)
		}
		return Connection{Rows: &RESTSource{ConnectorName: name, Connector: conn, Addresses: addrHelper}}, nil
	case "sftp":
		cfg, err := ParseSFTPConfig(address, conn)
		if err != nil {
			return Connection{}, fmt.Errorf("cannot be used: %w", err)
		}
		cfg.Dial = dial
		source, err := NewSFTPSource(cfg)
		if err != nil {
			return Connection{}, fmt.Errorf("cannot be used: %w", err)
		}
		return Connection{Rows: source}, nil
	case "kafka":
		return kafkaConnection(address, conn.Topic, "ontology-indexer-"+org+"-"+name, dial, tlsCfg)
	case "s3_parquet":
		s3, err := bucketAddress(address, conn)
		if err != nil {
			return Connection{}, fmt.Errorf("cannot be used: %w", err)
		}
		s3.HTTP = connector.CloneHTTPClientWithTLS(a.Egress.Client(10*time.Minute), tlsCfg)
		return Connection{Rows: NewS3ParquetSource(s3, conn.Prefix)}, nil
	}
	return Connection{}, fmt.Errorf("is of kind %q, which cannot be synchronized", conn.Kind)
}

func kafkaConnection(dsn, topic, clientID string, dial pgconn.DialFunc, tlsCfg *tls.Config) (Connection, error) {
	source := &KafkaSource{Brokers: ParseKafkaBrokers(dsn), Topic: topic, ClientID: clientID}
	if len(source.Brokers) == 0 {
		return Connection{}, ErrInvalidAddress
	}
	if dial != nil {
		source.ExtraOpts = append(source.ExtraOpts, kgo.Dialer(dial))
	}
	if tlsCfg != nil {
		source.ExtraOpts = append(source.ExtraOpts, kgo.DialTLSConfig(tlsCfg))
	}
	return Connection{Kafka: source}, nil
}

// bucketAddress reads https://<access key>:<secret key>@<host>/<bucket>?region=<region>&pathStyle=<true|false>.
// Without a bucket or region, those of the connector apply.
func bucketAddress(address string, conn spec.Connector) (*attachment.S3Client, error) {
	u, err := url.Parse(address)
	if err != nil || (u.Scheme != "https" && u.Scheme != "http") || u.Host == "" || u.User == nil {
		return nil, ErrInvalidAddress
	}
	secretKey, _ := u.User.Password()
	s3 := &attachment.S3Client{
		Endpoint:        u.Scheme + "://" + u.Host,
		Region:          cmp.Or(u.Query().Get("region"), conn.Region),
		Bucket:          cmp.Or(strings.Trim(u.Path, "/"), conn.Bucket),
		AccessKeyID:     u.User.Username(),
		SecretAccessKey: secretKey,
		PathStyle:       u.Query().Get("pathStyle") != "false",
	}
	if s3.Bucket == "" || s3.AccessKeyID == "" || s3.SecretAccessKey == "" {
		return nil, ErrInvalidAddress
	}
	return s3, nil
}

// connect prepares the sources for a round.
func (ix *Indexer) connect(ctx context.Context, ont *spec.CompiledOntology) {
	if ix.Connections == nil {
		return
	}
	ix.Connections.refresh(ctx, ont)
	ix.Sources, ix.RowSources, ix.Kafka = nil, map[string]RowSource{}, map[string]*KafkaSource{}
	for name, c := range ix.Connections.open {
		if c.Kafka != nil {
			ix.Kafka[name] = c.Kafka
		} else {
			ix.RowSources[name] = c.Rows
		}
	}
}

// leaveOut reports whether a type is not synchronized in this round because its connector has no address. That is
// noted once in the log and, as an organization cannot read the log, in the state that the console shows.
func (ix *Indexer) leaveOut(ctx context.Context, ont *spec.CompiledOntology, source, connector string) (Result, bool) {
	if ix.Connections == nil {
		return Result{}, false
	}
	reason := ix.Connections.leftOut(connector)
	if ix.Connections.news(source, reason) {
		slog.WarnContext(ctx, "indexer: left out", "organization", tenant.OrgFrom(ctx), "ontology", ont.APIName, "source", source, "reason", reason)
		if tenant.OrgFrom(ctx) != tenant.DefaultOrgID {
			ix.noteState(ctx, ont.APIName, source, reason)
		}
	}
	return Result{Source: source, Skipped: reason}, reason != ""
}
