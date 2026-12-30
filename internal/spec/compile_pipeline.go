package spec

import (
	"fmt"
	"regexp"
	"strings"

	"gopkg.in/yaml.v3"
)

// WritebackReconcileConfig declares how external state is read back for writeback drift reconciliation (WS003).
type WritebackReconcileConfig struct {
	Endpoint        string `yaml:"endpoint,omitempty" json:"endpoint,omitempty"`
	Method          string `yaml:"method,omitempty" json:"method,omitempty"` // GET (default) | POST
	ItemsPath       string `yaml:"itemsPath,omitempty" json:"itemsPath,omitempty"`
	PrimaryKeyField string `yaml:"primaryKeyField,omitempty" json:"primaryKeyField,omitempty"`
}

// WritebackSink declares outbound idempotent synchronization from edits.outbox to an external system.
type WritebackSink struct {
	APIName        string                    `yaml:"apiName" json:"apiName"`
	DisplayName    string                    `yaml:"displayName,omitempty" json:"displayName,omitempty"`
	Description    string                    `yaml:"description,omitempty" json:"description,omitempty"`
	I18n           I18nMap                   `yaml:"i18n,omitempty" json:"i18n,omitempty"`
	Enabled        bool                      `yaml:"-" json:"enabled"`
	ObjectType     string                    `yaml:"objectType" json:"objectType"`
	Connector      string                    `yaml:"connector,omitempty" json:"connector,omitempty"`
	TargetTable    string                    `yaml:"targetTable,omitempty" json:"targetTable,omitempty"`
	Topic          string                    `yaml:"topic,omitempty" json:"topic,omitempty"`
	Prefix         string                    `yaml:"prefix,omitempty" json:"prefix,omitempty"`
	Endpoint       string                    `yaml:"endpoint,omitempty" json:"endpoint,omitempty"`
	Method         string                    `yaml:"method,omitempty" json:"method,omitempty"`
	Webhook        string                    `yaml:"webhook,omitempty" json:"webhook,omitempty"`
	Operations     []string                  `yaml:"operations,omitempty" json:"operations,omitempty"`
	ColumnMapping  map[string]string         `yaml:"columnMapping,omitempty" json:"columnMapping,omitempty"`
	IdempotencyKey string                    `yaml:"idempotencyKey,omitempty" json:"idempotencyKey,omitempty"`
	HMACSecretRef  string                    `yaml:"hmacSecretRef,omitempty" json:"hmacSecretRef,omitempty"`
	Reconcile      *WritebackReconcileConfig `yaml:"reconcile,omitempty" json:"reconcile,omitempty"`
	BatchSize      int                       `yaml:"batchSize,omitempty" json:"batchSize,omitempty"`
	Pos            SourcePos                 `yaml:"-" json:"-"`
}

type rawWritebackSink struct {
	APIName        string                    `yaml:"apiName"`
	DisplayName    string                    `yaml:"displayName"`
	Description    string                    `yaml:"description"`
	I18n           I18nMap                   `yaml:"i18n"`
	Enabled        *bool                     `yaml:"enabled"`
	ObjectType     string                    `yaml:"objectType"`
	Connector      string                    `yaml:"connector"`
	TargetTable    string                    `yaml:"targetTable"`
	Topic          string                    `yaml:"topic"`
	Prefix         string                    `yaml:"prefix"`
	Endpoint       string                    `yaml:"endpoint"`
	Method         string                    `yaml:"method"`
	Webhook        string                    `yaml:"webhook"`
	Operations     []string                  `yaml:"operations"`
	ColumnMapping  map[string]string         `yaml:"columnMapping"`
	IdempotencyKey string                    `yaml:"idempotencyKey"`
	HMACSecretRef  string                    `yaml:"hmacSecretRef"`
	Reconcile      *WritebackReconcileConfig `yaml:"reconcile"`
	BatchSize      int                       `yaml:"batchSize"`
}

var (
	reSQLBlockComment = regexp.MustCompile(`(?s)/\*.*?\*/`)
	reSQLLineComment  = regexp.MustCompile(`--[^\n]*`)
	reSQLSingleString = regexp.MustCompile(`'(?:''|[^'])*'`)
	reSQLForbidden    = regexp.MustCompile(`(?i)\b(INSERT|UPDATE|DELETE|DROP|ALTER|TRUNCATE|CREATE|GRANT|REVOKE|COPY|EXECUTE|CALL|DO|SET|VACUUM|LOCK|MERGE)\b`)
)

// ValidateReadOnlyTransformSQL enforces that a declarative pipeline transformSql is a single
// read-only SELECT or WITH ... SELECT statement with no DML/DDL statements or semicolons.
func ValidateReadOnlyTransformSQL(raw string) error {
	cleaned := strings.TrimSpace(raw)
	if cleaned == "" {
		return nil
	}
	// Strip comments and string literals before scanning keywords/semicolons.
	cleaned = reSQLBlockComment.ReplaceAllString(cleaned, " ")
	cleaned = reSQLLineComment.ReplaceAllString(cleaned, " ")
	cleaned = reSQLSingleString.ReplaceAllString(cleaned, "''")
	cleaned = strings.TrimSpace(cleaned)
	cleaned = strings.TrimSuffix(cleaned, ";")
	if strings.Contains(cleaned, ";") {
		return fmt.Errorf("transformSql must be a single SQL query without embedded semicolons")
	}
	upper := strings.ToUpper(cleaned)
	if !strings.HasPrefix(upper, "SELECT ") && !strings.HasPrefix(upper, "SELECT\n") &&
		!strings.HasPrefix(upper, "SELECT\t") && !strings.HasPrefix(upper, "WITH ") &&
		!strings.HasPrefix(upper, "WITH\n") && !strings.HasPrefix(upper, "WITH\t") {
		return fmt.Errorf("transformSql must start with SELECT or WITH")
	}
	if m := reSQLForbidden.FindString(cleaned); m != "" {
		return fmt.Errorf("transformSql forbids mutating/administrative SQL keyword %q", strings.ToUpper(m))
	}
	return nil
}

func (c *compiler) addWritebackSink(f *File, n *yaml.Node) {
	var r rawWritebackSink
	if c.decode(f.Path, n, &r, "writebackSink") {
		c.writebackSinks = append(c.writebackSinks, located[rawWritebackSink]{r, n, f.Path})
	}
}

func (c *compiler) compileWritebackSink(l located[rawWritebackSink]) {
	r, f, n := l.v, l.file, l.node
	p := "writebackSinks." + r.APIName
	c.checkKeys(f, n, p, "apiName", "displayName", "description", "i18n", "enabled",
		"objectType", "connector", "targetTable", "topic", "prefix", "endpoint", "method", "webhook", "operations",
		"columnMapping", "idempotencyKey", "hmacSecretRef", "reconcile", "batchSize")

	if !reMemberName.MatchString(r.APIName) {
		c.errf("WS001", fieldPos(f, n, "apiName"), p+".apiName", "writebackSink apiName %q must match %s", r.APIName, reMemberName)
	}
	if c.out.WritebackSinks == nil {
		c.out.WritebackSinks = map[string]*WritebackSink{}
	}
	if prev, dup := c.out.WritebackSinks[r.APIName]; dup {
		c.errf("WS001", posOf(f, n), p, "duplicate writebackSink %q (first defined at %s)", r.APIName, prev.Pos)
		return
	}

	ot := c.out.ObjectTypes[r.ObjectType]
	if ot == nil {
		c.errf("WS002", fieldPos(f, n, "objectType"), p+".objectType",
			"writebackSink %q references unknown objectType %q%s", r.APIName, r.ObjectType, didYouMean(r.ObjectType, keys(c.out.ObjectTypes)))
	}

	hasConn := strings.TrimSpace(r.Connector) != ""
	hasWebhook := strings.TrimSpace(r.Webhook) != ""
	switch {
	case hasConn == hasWebhook:
		c.errf("WS001", posOf(f, n), p, "writebackSink %q must specify exactly one of connector or webhook", r.APIName)
	case hasConn:
		conn, ok := c.out.Connectors[r.Connector]
		if !ok {
			c.errf("WS002", fieldPos(f, n, "connector"), p+".connector",
				"writebackSink %q references unknown connector %q%s", r.APIName, r.Connector, didYouMean(r.Connector, keys(c.out.Connectors)))
		} else {
			kind := strings.ToLower(strings.TrimSpace(conn.Kind))
			if kind == "" {
				kind = "postgres"
			}
			switch kind {
			case "postgres", "mysql", "mssql":
				if strings.TrimSpace(r.TargetTable) == "" {
					c.errf("WS001", fieldPos(f, n, "targetTable"), p+".targetTable",
						"writebackSink %q targeting %s connector requires targetTable", r.APIName, kind)
				}
			case "kafka":
				if strings.TrimSpace(r.Topic) == "" && strings.TrimSpace(conn.Topic) == "" {
					c.errf("WS001", fieldPos(f, n, "topic"), p+".topic",
						"writebackSink %q targeting kafka connector requires topic (or connector.topic)", r.APIName)
				}
			case "s3_parquet":
				if strings.TrimSpace(r.Prefix) == "" && strings.TrimSpace(conn.Prefix) == "" && strings.TrimSpace(r.TargetTable) == "" {
					c.errf("WS001", fieldPos(f, n, "prefix"), p+".prefix",
						"writebackSink %q targeting s3_parquet connector requires prefix (or connector.prefix / targetTable)", r.APIName)
				}
			case "rest":
				if strings.TrimSpace(r.Endpoint) == "" && strings.TrimSpace(conn.BaseURL) == "" && strings.TrimSpace(conn.DSNRef) == "" {
					c.errf("WS001", fieldPos(f, n, "endpoint"), p+".endpoint",
						"writebackSink %q targeting rest connector requires endpoint or connector baseUrl/dsnRef", r.APIName)
				}
				if m := strings.ToUpper(strings.TrimSpace(r.Method)); m != "" && m != "POST" && m != "PUT" && m != "PATCH" {
					c.errf("WS001", fieldPos(f, n, "method"), p+".method",
						"writebackSink %q method must be POST, PUT, or PATCH; got %q", r.APIName, r.Method)
				}
			default:
				c.errf("WS002", fieldPos(f, n, "connector"), p+".connector",
					"writebackSink %q connector kind %q is not supported (must be postgres, mysql, mssql, kafka, s3_parquet, or rest)", r.APIName, kind)
			}
		}
	case hasWebhook:
		if c.out.Webhooks[r.Webhook] == nil {
			c.errf("WS002", fieldPos(f, n, "webhook"), p+".webhook",
				"writebackSink %q references unknown webhook %q%s", r.APIName, r.Webhook, didYouMean(r.Webhook, keys(c.out.Webhooks)))
		} else if strings.Contains(c.out.Webhooks[r.Webhook].URL, "{{") {
			c.errf("WS001", fieldPos(f, n, "webhook"), p+".webhook",
				"writebackSink %q needs a webhook with a fixed URL: the template in the URL of %q is filled in by actions only", r.APIName, r.Webhook)
		}
	}

	ops := r.Operations
	if len(ops) == 0 {
		ops = []string{"CREATE", "MODIFY", "DELETE"}
	} else {
		for _, op := range ops {
			if !validEventOn[op] {
				c.errf("WS001", fieldPos(f, n, "operations"), p+".operations", "invalid operation %q (must be CREATE, MODIFY, or DELETE)", op)
			}
		}
	}
	if ot != nil {
		for _, propName := range keys(r.ColumnMapping) {
			if ot.Properties[propName] == nil {
				c.errf("WS002", fieldPos(f, n, "columnMapping"), p+".columnMapping."+propName,
					"writebackSink %q columnMapping references unknown property %q on %s", r.APIName, propName, ot.APIName)
			}
		}
	}

	// WS003: validate optional HMAC secret ref and external drift reconciliation config.
	connKind := ""
	if hasConn {
		if conn, ok := c.out.Connectors[r.Connector]; ok {
			connKind = strings.ToLower(strings.TrimSpace(conn.Kind))
			if connKind == "" {
				connKind = "postgres"
			}
		}
	}
	hmacRef := strings.TrimSpace(r.HMACSecretRef)
	if hmacRef != "" {
		if !hasConn || connKind != "rest" {
			c.errf("WS003", fieldPos(f, n, "hmacSecretRef"), p+".hmacSecretRef",
				"writebackSink %q hmacSecretRef is only supported on rest connector sinks", r.APIName)
		} else if !strings.HasPrefix(hmacRef, "vault://") && !strings.HasPrefix(hmacRef, "env://") {
			c.errf("WS003", fieldPos(f, n, "hmacSecretRef"), p+".hmacSecretRef",
				"writebackSink %q hmacSecretRef must start with vault:// or env://; got %q", r.APIName, hmacRef)
		}
	}
	var recCfg *WritebackReconcileConfig
	if r.Reconcile != nil {
		if !hasConn || (connKind != "rest" && connKind != "postgres" && connKind != "mysql" && connKind != "mssql") {
			c.errf("WS003", fieldPos(f, n, "reconcile"), p+".reconcile",
				"writebackSink %q reconcile is only supported on rest, postgres, mysql, or mssql connector sinks", r.APIName)
		} else {
			ep := strings.TrimSpace(r.Reconcile.Endpoint)
			rm := strings.ToUpper(strings.TrimSpace(r.Reconcile.Method))
			if rm == "" {
				rm = "GET"
			}
			if rm != "GET" && rm != "POST" {
				c.errf("WS003", fieldPos(f, n, "reconcile"), p+".reconcile.method",
					"writebackSink %q reconcile.method must be GET or POST; got %q", r.APIName, r.Reconcile.Method)
			}
			if connKind == "rest" {
				if ep == "" || !strings.HasPrefix(ep, "/") {
					c.errf("WS003", fieldPos(f, n, "reconcile"), p+".reconcile.endpoint",
						"writebackSink %q targeting rest connector requires reconcile.endpoint starting with '/'", r.APIName)
				}
			}
			recCfg = &WritebackReconcileConfig{
				Endpoint:        ep,
				Method:          rm,
				ItemsPath:       strings.TrimSpace(r.Reconcile.ItemsPath),
				PrimaryKeyField: strings.TrimSpace(r.Reconcile.PrimaryKeyField),
			}
		}
	}

	enabled := true
	if r.Enabled != nil {
		enabled = *r.Enabled
	}
	batchSize := r.BatchSize
	if batchSize <= 0 {
		batchSize = 100
	}
	displayName := r.DisplayName
	if displayName == "" {
		displayName = r.APIName
	}
	c.out.WritebackSinks[r.APIName] = &WritebackSink{
		APIName:        r.APIName,
		DisplayName:    displayName,
		Description:    r.Description,
		I18n:           r.I18n,
		Enabled:        enabled,
		ObjectType:     r.ObjectType,
		Connector:      strings.TrimSpace(r.Connector),
		TargetTable:    strings.TrimSpace(r.TargetTable),
		Topic:          strings.TrimSpace(r.Topic),
		Prefix:         strings.TrimSpace(r.Prefix),
		Endpoint:       strings.TrimSpace(r.Endpoint),
		Method:         strings.ToUpper(strings.TrimSpace(r.Method)),
		Webhook:        strings.TrimSpace(r.Webhook),
		Operations:     ops,
		ColumnMapping:  r.ColumnMapping,
		IdempotencyKey: strings.TrimSpace(r.IdempotencyKey),
		HMACSecretRef:  hmacRef,
		Reconcile:      recCfg,
		BatchSize:      batchSize,
		Pos:            posOf(f, n),
	}
}
