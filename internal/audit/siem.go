package audit

import (
	"bytes"
	"context"
	"crypto/hmac"
	"crypto/tls"
	"crypto/x509"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"hash"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/url"
	"os"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	ontocrypto "github.com/acme/ontology/internal/crypto"
	"github.com/acme/ontology/internal/platform/apperr"
	"github.com/acme/ontology/internal/tenant"
)

// SIEMSecretResolver resolves a vault:// reference to a secret that the organization of ctx has stored itself, and
// refuses every other reference: whoever configures a sink also chooses where its secret is sent.
// *secrets.Provider satisfies this interface directly.
type SIEMSecretResolver interface {
	OrganizationSecret(ctx context.Context, ref string) (string, error)
}

// SIEMEgressController enforces per-tenant outbound allowlists on names, redirects, and the addresses connected to.
// *secrets.EgressStore satisfies this interface directly.
type SIEMEgressController interface {
	AllowURL(ctx context.Context, rawURL string) error
	ClientWithTLS(timeout time.Duration, cfg *tls.Config) *http.Client
	DialContext(ctx context.Context, network, addr string) (net.Conn, error)
}

const (
	SIEMKindSyslogTLS = "SYSLOG_TLS"
	SIEMKindWebhook   = "WEBHOOK"

	DefaultSIEMPollInterval = 5 * time.Second
	DefaultSIEMBatchSize    = 200
	DefaultSIEMTimeout      = 15 * time.Second

	// RFC 5424 structured data private enterprise ID for Ontology audit events.
	siemSyslogSDID = "onto@58291"
)

// Why an upgrade disabled a sink that was saved when these settings were still accepted.
const (
	SIEMDisabledEnvSecret       = "ENV_SECRET_REF"
	SIEMDisabledPlaintextSecret = "PLAINTEXT_SECRET_REMOVED"
	SIEMDisabledPlainHTTP       = "ENDPOINT_NOT_HTTPS"
	SIEMDisabledEndpointCreds   = "ENDPOINT_CREDENTIALS_REMOVED"
)

// How a webhook sink presents its secret. The secret of SIEMAuthBasic is user:password.
const (
	SIEMAuthBearer = "BEARER"
	SIEMAuthBasic  = "BASIC"
)

// siemSecretRef matches vault://<name> or vault://<name>#<field> with the names that secrets.ValidateSecretName accepts.
var siemSecretRef = regexp.MustCompile(`^vault://[a-zA-Z0-9][a-zA-Z0-9._/-]{0,127}(#\S+)?$`)

// siemEndpointCredentials matches the user name and password that a URL or host:port has before its host.
var siemEndpointCredentials = regexp.MustCompile(`^(([a-zA-Z][a-zA-Z0-9+.-]*:)?//)?[^/?#]*@`)

// SIEMIntervalFromEnv reads ONTO_SIEM_POLL_INTERVAL (default 5s).
func SIEMIntervalFromEnv() time.Duration {
	if raw := strings.TrimSpace(os.Getenv("ONTO_SIEM_POLL_INTERVAL")); raw != "" {
		if d, err := time.ParseDuration(raw); err == nil && d >= time.Second {
			return d
		}
	}
	return DefaultSIEMPollInterval
}

// SIEMCursor mirrors iam.audit_siem_cursor.
type SIEMCursor struct {
	SinkID         string    `json:"sinkId"`
	OrgID          string    `json:"orgId"`
	TableName      string    `json:"tableName"`
	LastCreatedAt  time.Time `json:"lastCreatedAt"`
	LastID         string    `json:"lastId"`
	DeliveredCount int64     `json:"deliveredCount"`
	UpdatedAt      time.Time `json:"updatedAt"`
}

// SIEMSink mirrors iam.audit_siem_sink with attached per-table cursor progress.
type SIEMSink struct {
	ID              string       `json:"id"`
	OrgID           string       `json:"orgId"`
	Name            string       `json:"name"`
	Kind            string       `json:"kind"` // SYSLOG_TLS | WEBHOOK
	Endpoint        string       `json:"endpoint"`
	Tables          []string     `json:"tables"`
	AuthSecretRef   string       `json:"authSecretRef,omitempty"`
	AuthType        string       `json:"authType"` // BEARER | BASIC
	TLSCAPem        string       `json:"tlsCaPem,omitempty"`
	HMACAlg         string       `json:"hmacAlg"` // SHA256 | SM3
	Enabled         bool         `json:"enabled"`
	DisabledReason  string       `json:"disabledReason,omitempty"` // set by an upgrade, until the sink is saved again
	LastError       string       `json:"lastError,omitempty"`
	LastDeliveredAt *time.Time   `json:"lastDeliveredAt,omitempty"`
	Cursors         []SIEMCursor `json:"cursors,omitempty"`
	CreatedAt       time.Time    `json:"createdAt"`
	UpdatedAt       time.Time    `json:"updatedAt"`
}

// UpsertSIEMSinkRequest creates or updates an organization's SIEM streaming sink.
type UpsertSIEMSinkRequest struct {
	Name          string   `json:"name"`
	Kind          string   `json:"kind"` // SYSLOG_TLS | WEBHOOK
	Endpoint      string   `json:"endpoint"`
	Tables        []string `json:"tables,omitempty"`
	AuthSecretRef string   `json:"authSecretRef,omitempty"`
	AuthType      string   `json:"authType,omitempty"` // BEARER | BASIC
	TLSCAPem      string   `json:"tlsCaPem,omitempty"`
	HMACAlg       string   `json:"hmacAlg,omitempty"` // SHA256 | SM3
	Enabled       *bool    `json:"enabled,omitempty"`
}

// SIEMEvent is the normalized envelope streamed across all four immutable audit ledgers.
type SIEMEvent struct {
	Table     string         `json:"table"`
	ID        string         `json:"id"`
	OrgID     string         `json:"orgId"`
	Timestamp time.Time      `json:"timestamp"`
	Actor     string         `json:"actor"`
	Action    string         `json:"action"`
	Target    string         `json:"target,omitempty"`
	Outcome   string         `json:"outcome,omitempty"`
	HashAlg   string         `json:"hashAlg,omitempty"`
	EntryHash string         `json:"entryHash,omitempty"`
	Payload   map[string]any `json:"payload,omitempty"`
}

// SIEMTestResult summarizes one connectivity & signing/TLS verification probe against a sink.
type SIEMTestResult struct {
	SinkID     string    `json:"sinkId"`
	Kind       string    `json:"kind"`
	Endpoint   string    `json:"endpoint"`
	Delivered  bool      `json:"delivered"`
	HMACAlg    string    `json:"hmacAlg,omitempty"`
	StatusCode int       `json:"statusCode,omitempty"`
	LatencyMs  int64     `json:"latencyMs"`
	Error      string    `json:"error,omitempty"`
	TestedAt   time.Time `json:"testedAt"`
}

// SIEMDrainSummary summarizes one tenant drain pass across enabled SIEM sinks.
type SIEMDrainSummary struct {
	OrgID           string `json:"orgId"`
	SinksProcessed  int    `json:"sinksProcessed"`
	EventsDelivered int64  `json:"eventsDelivered"`
	Failures        int    `json:"failures"`
}

// SIEMManager manages SIEM sink persistence (strict PG 19 RLS), tenant egress enforcement,
// RFC 5424 TLS Syslog & HMAC-SHA256/SM3 Webhook delivery, and cursor advancement.
type SIEMManager struct {
	Pool       *pgxpool.Pool
	Secrets    SIEMSecretResolver
	Egress     SIEMEgressController
	BatchSize  int
	Timeout    time.Duration
	OnDelivery func(org, kind, outcome string)
	OnLag      func(org, sinkID string, lagSeconds float64)
}

func (m *SIEMManager) batchSize() int {
	if m != nil && m.BatchSize > 0 {
		return m.BatchSize
	}
	return DefaultSIEMBatchSize
}

func (m *SIEMManager) timeout() time.Duration {
	if m != nil && m.Timeout > 0 {
		return m.Timeout
	}
	return DefaultSIEMTimeout
}

func validateSIEMSinkRequest(req UpsertSIEMSinkRequest) (UpsertSIEMSinkRequest, error) {
	req.Name = strings.TrimSpace(req.Name)
	if req.Name == "" || len(req.Name) > 120 {
		return req, apperr.BadRequest("INVALID_SIEM_SINK", "name is required (1..120 chars)")
	}
	req.Kind = strings.ToUpper(strings.TrimSpace(req.Kind))
	if req.Kind != SIEMKindSyslogTLS && req.Kind != SIEMKindWebhook {
		return req, apperr.BadRequest("INVALID_SIEM_SINK", "kind must be SYSLOG_TLS or WEBHOOK")
	}
	req.Endpoint = strings.TrimSpace(req.Endpoint)
	if req.Endpoint == "" {
		return req, apperr.BadRequest("INVALID_SIEM_SINK", "endpoint is required")
	}
	if siemEndpointCredentials.MatchString(req.Endpoint) {
		// Lists and the audit log show the endpoint, and the message does not repeat it.
		return req, apperr.BadRequest("SIEM_ENDPOINT_HAS_CREDENTIALS", "the endpoint must not contain a user name or password: store user:password in the vault of the organization, name it in authSecretRef, and set authType to BASIC")
	}
	if req.Kind == SIEMKindWebhook {
		u, err := url.Parse(req.Endpoint)
		if err != nil || u.Host == "" {
			return req, apperr.BadRequest("INVALID_SIEM_SINK", "WEBHOOK endpoint must be a valid https:// URL")
		}
		if err := requireHTTPS(u); err != nil {
			return req, err
		}
	} else {
		hostPort, _, err := parseSyslogEndpoint(req.Endpoint)
		if err != nil || hostPort == "" {
			return req, apperr.BadRequest("INVALID_SIEM_SINK", "SYSLOG_TLS endpoint must be host:port or tls://host:port")
		}
	}

	if len(req.Tables) == 0 {
		req.Tables = append([]string(nil), AllAuditTables...)
	} else {
		seen := map[string]bool{}
		var norm []string
		for _, tbl := range req.Tables {
			tbl = strings.TrimSpace(tbl)
			if tbl == "" || seen[tbl] {
				continue
			}
			if !slices.Contains(AllAuditTables, tbl) {
				return req, apperr.BadRequest("INVALID_SIEM_SINK", "unsupported audit table %q (allowed: %v)", tbl, AllAuditTables)
			}
			seen[tbl] = true
			norm = append(norm, tbl)
		}
		if len(norm) == 0 {
			return req, apperr.BadRequest("INVALID_SIEM_SINK", "at least one audit table must be selected")
		}
		req.Tables = norm
	}

	alg := strings.ToUpper(strings.TrimSpace(req.HMACAlg))
	if alg == "" {
		alg = ontocrypto.DefaultHashAlg()
	}
	if alg != ontocrypto.HashAlgSHA256 && alg != ontocrypto.HashAlgSM3 {
		return req, apperr.BadRequest("INVALID_SIEM_SINK", "hmacAlg must be SHA256 or SM3")
	}
	req.HMACAlg = alg

	req.TLSCAPem = strings.TrimSpace(req.TLSCAPem)
	if req.TLSCAPem != "" {
		pool := x509.NewCertPool()
		if !pool.AppendCertsFromPEM([]byte(req.TLSCAPem)) {
			return req, apperr.BadRequest("INVALID_SIEM_SINK", "tlsCaPem contains no valid PEM certificate")
		}
	}
	req.AuthSecretRef = strings.TrimSpace(req.AuthSecretRef)
	if req.AuthSecretRef != "" && !siemSecretRef.MatchString(req.AuthSecretRef) {
		// The value may be a secret itself, so the message does not repeat it.
		return req, apperr.BadRequest("SIEM_SECRET_REF_UNSUPPORTED", "authSecretRef must name a secret in the vault of the organization: vault://<name>")
	}
	req.AuthType = strings.ToUpper(strings.TrimSpace(req.AuthType))
	switch req.AuthType {
	case "":
		req.AuthType = SIEMAuthBearer
	case SIEMAuthBearer:
	case SIEMAuthBasic:
		if req.Kind != SIEMKindWebhook || req.AuthSecretRef == "" {
			return req, apperr.BadRequest("INVALID_SIEM_SINK", "authType BASIC needs kind WEBHOOK and an authSecretRef whose secret is user:password")
		}
	default:
		return req, apperr.BadRequest("INVALID_SIEM_SINK", "authType must be BEARER or BASIC")
	}
	return req, nil
}

// requireHTTPS refuses to send audit entries and their credentials unencrypted.
func requireHTTPS(u *url.URL) error {
	if u.Scheme != "https" {
		return apperr.BadRequest("SIEM_ENDPOINT_NOT_HTTPS", "audit entries are sent to https:// URLs only, not to %s://%s", u.Scheme, u.Host)
	}
	return nil
}

func parseSyslogEndpoint(raw string) (hostPort, hostname string, err error) {
	s := strings.TrimSpace(raw)
	if strings.Contains(s, "://") {
		u, uerr := url.Parse(s)
		if uerr != nil {
			return "", "", uerr
		}
		if u.Scheme != "tls" && u.Scheme != "syslog+tls" && u.Scheme != "tcp+tls" {
			return "", "", fmt.Errorf("unsupported syslog scheme %q", u.Scheme)
		}
		s = u.Host
	}
	host, port, err := net.SplitHostPort(s)
	if err != nil || strings.TrimSpace(host) == "" || strings.TrimSpace(port) == "" {
		return "", "", fmt.Errorf("invalid host:port %q", raw)
	}
	if p, perr := strconv.Atoi(port); perr != nil || p < 1 || p > 65535 {
		return "", "", fmt.Errorf("invalid port %q", port)
	}
	return net.JoinHostPort(host, port), host, nil
}

// ListSinks lists all SIEM sinks and their per-table cursors for the active tenant.
func (m *SIEMManager) ListSinks(ctx context.Context) ([]SIEMSink, error) {
	if m == nil || m.Pool == nil {
		return []SIEMSink{}, nil
	}
	orgID := tenant.OrgFrom(ctx)
	out := []SIEMSink{}
	err := tenant.WithReadTx(ctx, m.Pool, func(tx pgx.Tx) error {
		rows, err := tx.Query(ctx, `
SELECT id, org_id, name, kind, endpoint, tables, auth_secret_ref, auth_type, tls_ca_pem, hmac_alg,
       enabled, disabled_reason, last_error, last_delivered_at, created_at, updated_at
FROM iam.audit_siem_sink
WHERE org_id = $1
ORDER BY created_at DESC`, orgID)
		if err != nil {
			return err
		}
		defer rows.Close()
		byID := map[string]int{}
		for rows.Next() {
			var s SIEMSink
			if err := rows.Scan(&s.ID, &s.OrgID, &s.Name, &s.Kind, &s.Endpoint, &s.Tables,
				&s.AuthSecretRef, &s.AuthType, &s.TLSCAPem, &s.HMACAlg, &s.Enabled, &s.DisabledReason, &s.LastError,
				&s.LastDeliveredAt, &s.CreatedAt, &s.UpdatedAt); err != nil {
				return err
			}
			if s.Tables == nil {
				s.Tables = []string{}
			}
			byID[s.ID] = len(out)
			out = append(out, s)
		}
		if err := rows.Err(); err != nil {
			return err
		}
		if len(out) == 0 {
			return nil
		}
		crows, err := tx.Query(ctx, `
SELECT sink_id, org_id, table_name, last_created_at, last_id, delivered_count, updated_at
FROM iam.audit_siem_cursor
WHERE org_id = $1
ORDER BY table_name ASC`, orgID)
		if err != nil {
			return err
		}
		defer crows.Close()
		for crows.Next() {
			var c SIEMCursor
			if err := crows.Scan(&c.SinkID, &c.OrgID, &c.TableName, &c.LastCreatedAt, &c.LastID, &c.DeliveredCount, &c.UpdatedAt); err != nil {
				return err
			}
			if idx, ok := byID[c.SinkID]; ok {
				out[idx].Cursors = append(out[idx].Cursors, c)
			}
		}
		return crows.Err()
	})
	return out, err
}

// GetSink fetches one SIEM sink by ID within the active tenant.
func (m *SIEMManager) GetSink(ctx context.Context, sinkID string) (*SIEMSink, error) {
	orgID := tenant.OrgFrom(ctx)
	var out SIEMSink
	err := tenant.WithReadTx(ctx, m.Pool, func(tx pgx.Tx) error {
		err := tx.QueryRow(ctx, `
SELECT id, org_id, name, kind, endpoint, tables, auth_secret_ref, auth_type, tls_ca_pem, hmac_alg,
       enabled, disabled_reason, last_error, last_delivered_at, created_at, updated_at
FROM iam.audit_siem_sink
WHERE org_id = $1 AND id = $2`, orgID, sinkID).Scan(
			&out.ID, &out.OrgID, &out.Name, &out.Kind, &out.Endpoint, &out.Tables,
			&out.AuthSecretRef, &out.AuthType, &out.TLSCAPem, &out.HMACAlg, &out.Enabled, &out.DisabledReason, &out.LastError,
			&out.LastDeliveredAt, &out.CreatedAt, &out.UpdatedAt)
		if errors.Is(err, pgx.ErrNoRows) {
			return apperr.New(http.StatusNotFound, "SIEM_SINK_NOT_FOUND", "audit SIEM sink %q not found", sinkID)
		}
		if err != nil {
			return err
		}
		rows, err := tx.Query(ctx, `
SELECT sink_id, org_id, table_name, last_created_at, last_id, delivered_count, updated_at
FROM iam.audit_siem_cursor
WHERE org_id = $1 AND sink_id = $2
ORDER BY table_name ASC`, orgID, sinkID)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var c SIEMCursor
			if err := rows.Scan(&c.SinkID, &c.OrgID, &c.TableName, &c.LastCreatedAt, &c.LastID, &c.DeliveredCount, &c.UpdatedAt); err != nil {
				return err
			}
			out.Cursors = append(out.Cursors, c)
		}
		return rows.Err()
	})
	if err != nil {
		return nil, err
	}
	return &out, nil
}

// CreateSink persists a new SIEM sink in the active tenant.
func (m *SIEMManager) CreateSink(ctx context.Context, req UpsertSIEMSinkRequest) (*SIEMSink, error) {
	norm, err := validateSIEMSinkRequest(req)
	if err != nil {
		return nil, err
	}
	enabled := true
	if norm.Enabled != nil {
		enabled = *norm.Enabled
	}
	orgID := tenant.OrgFrom(ctx)
	id := "siem_" + strings.ReplaceAll(uuid.NewString(), "-", "")[:16]
	var out SIEMSink
	err = tenant.WithTx(ctx, m.Pool, func(tx pgx.Tx) error {
		return tx.QueryRow(ctx, `
INSERT INTO iam.audit_siem_sink
  (id, org_id, name, kind, endpoint, tables, auth_secret_ref, auth_type, tls_ca_pem, hmac_alg, enabled)
VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11)
RETURNING id, org_id, name, kind, endpoint, tables, auth_secret_ref, auth_type, tls_ca_pem, hmac_alg,
          enabled, disabled_reason, last_error, last_delivered_at, created_at, updated_at`,
			id, orgID, norm.Name, norm.Kind, norm.Endpoint, norm.Tables, norm.AuthSecretRef, norm.AuthType, norm.TLSCAPem, norm.HMACAlg, enabled,
		).Scan(&out.ID, &out.OrgID, &out.Name, &out.Kind, &out.Endpoint, &out.Tables,
			&out.AuthSecretRef, &out.AuthType, &out.TLSCAPem, &out.HMACAlg, &out.Enabled, &out.DisabledReason, &out.LastError,
			&out.LastDeliveredAt, &out.CreatedAt, &out.UpdatedAt)
	})
	if err != nil {
		if strings.Contains(err.Error(), "duplicate key") {
			return nil, apperr.New(http.StatusConflict, "SIEM_SINK_EXISTS", "audit SIEM sink named %q already exists", norm.Name)
		}
		return nil, err
	}
	return &out, nil
}

// UpdateSink updates an existing SIEM sink in the active tenant.
func (m *SIEMManager) UpdateSink(ctx context.Context, sinkID string, req UpsertSIEMSinkRequest) (*SIEMSink, error) {
	norm, err := validateSIEMSinkRequest(req)
	if err != nil {
		return nil, err
	}
	orgID := tenant.OrgFrom(ctx)
	var out SIEMSink
	err = tenant.WithTx(ctx, m.Pool, func(tx pgx.Tx) error {
		var curEnabled bool
		if err := tx.QueryRow(ctx, `SELECT enabled FROM iam.audit_siem_sink WHERE org_id = $1 AND id = $2`, orgID, sinkID).Scan(&curEnabled); err != nil {
			if errors.Is(err, pgx.ErrNoRows) {
				return apperr.New(http.StatusNotFound, "SIEM_SINK_NOT_FOUND", "audit SIEM sink %q not found", sinkID)
			}
			return err
		}
		enabled := curEnabled
		if norm.Enabled != nil {
			enabled = *norm.Enabled
		}
		return tx.QueryRow(ctx, `
UPDATE iam.audit_siem_sink
SET name = $3, kind = $4, endpoint = $5, tables = $6, auth_secret_ref = $7,
    auth_type = $8, tls_ca_pem = $9, hmac_alg = $10, enabled = $11, disabled_reason = '', updated_at = now()
WHERE org_id = $1 AND id = $2
RETURNING id, org_id, name, kind, endpoint, tables, auth_secret_ref, auth_type, tls_ca_pem, hmac_alg,
          enabled, disabled_reason, last_error, last_delivered_at, created_at, updated_at`,
			orgID, sinkID, norm.Name, norm.Kind, norm.Endpoint, norm.Tables,
			norm.AuthSecretRef, norm.AuthType, norm.TLSCAPem, norm.HMACAlg, enabled,
		).Scan(&out.ID, &out.OrgID, &out.Name, &out.Kind, &out.Endpoint, &out.Tables,
			&out.AuthSecretRef, &out.AuthType, &out.TLSCAPem, &out.HMACAlg, &out.Enabled, &out.DisabledReason, &out.LastError,
			&out.LastDeliveredAt, &out.CreatedAt, &out.UpdatedAt)
	})
	if err != nil {
		if strings.Contains(err.Error(), "duplicate key") {
			return nil, apperr.New(http.StatusConflict, "SIEM_SINK_EXISTS", "audit SIEM sink named %q already exists", norm.Name)
		}
		return nil, err
	}
	return &out, nil
}

// DeleteSink removes a SIEM sink and cascades to its cursors.
func (m *SIEMManager) DeleteSink(ctx context.Context, sinkID string) error {
	orgID := tenant.OrgFrom(ctx)
	return tenant.WithTx(ctx, m.Pool, func(tx pgx.Tx) error {
		tag, err := tx.Exec(ctx, `DELETE FROM iam.audit_siem_sink WHERE org_id = $1 AND id = $2`, orgID, sinkID)
		if err != nil {
			return err
		}
		if tag.RowsAffected() == 0 {
			return apperr.New(http.StatusNotFound, "SIEM_SINK_NOT_FOUND", "audit SIEM sink %q not found", sinkID)
		}
		return nil
	})
}

// TestSink executes a live connectivity & signature/TLS verification probe. Only the result and the audit log tell of
// it: the cursors, the last delivery and the last error of the sink are about the audit entries that were really sent.
func (m *SIEMManager) TestSink(ctx context.Context, sinkID, actor string) (*SIEMTestResult, error) {
	sink, err := m.GetSink(ctx, sinkID)
	if err != nil {
		return nil, err
	}
	start := time.Now()
	now := start.UTC()
	probe := SIEMEvent{
		Table:     TableIAMAuditLog,
		ID:        "probe-" + strings.ReplaceAll(uuid.NewString(), "-", "")[:12],
		OrgID:     sink.OrgID,
		Timestamp: now,
		Actor:     actor,
		Action:    "siem.connectivity_test",
		Target:    "audit_siem_sink/" + sink.ID,
		Outcome:   "SUCCESS",
		HashAlg:   sink.HMACAlg,
		EntryHash: ontocrypto.HashHex(sink.HMACAlg, []byte(sink.ID+"|"+now.Format(time.RFC3339Nano))),
		Payload:   map[string]any{"probe": true, "sinkName": sink.Name},
	}
	statusCode, derr := m.DeliverEvents(ctx, sink, TableIAMAuditLog, []SIEMEvent{probe})
	res := &SIEMTestResult{
		SinkID:     sink.ID,
		Kind:       sink.Kind,
		Endpoint:   sink.Endpoint,
		Delivered:  derr == nil,
		HMACAlg:    sink.HMACAlg,
		StatusCode: statusCode,
		LatencyMs:  time.Since(start).Milliseconds(),
		TestedAt:   now,
	}
	if derr != nil {
		res.Error = truncateError(derr.Error(), 500)
	}
	return res, nil
}

// DrainOrgOnce acquires a tenant-level PostgreSQL advisory lock so multi-replica automate-service workers
// never double-deliver events, drains pending batches across all enabled sinks, and advances cursors.
func (m *SIEMManager) DrainOrgOnce(ctx context.Context, orgID string) (*SIEMDrainSummary, error) {
	if m == nil || m.Pool == nil {
		return &SIEMDrainSummary{OrgID: orgID}, nil
	}
	if orgID == "" {
		orgID = tenant.DefaultOrgID
	}
	orgCtx := tenant.WithOrg(ctx, orgID)
	sum := &SIEMDrainSummary{OrgID: orgID}

	// Acquire a short-lived session advisory lock via dedicated pooled connection.
	conn, err := m.Pool.Acquire(orgCtx)
	if err != nil {
		return sum, err
	}
	defer conn.Release()

	lockKey := "audit_siem:" + orgID
	var acquired bool
	if err := conn.QueryRow(orgCtx, `SELECT pg_try_advisory_lock(hashtextextended($1, 0))`, lockKey).Scan(&acquired); err != nil {
		return sum, err
	}
	if !acquired {
		return sum, nil
	}
	defer func() {
		_, _ = conn.Exec(context.Background(), `SELECT pg_advisory_unlock(hashtextextended($1, 0))`, lockKey)
	}()

	sinks, err := m.ListSinks(orgCtx)
	if err != nil {
		return sum, err
	}
	for i := range sinks {
		sink := &sinks[i]
		if !sink.Enabled {
			continue
		}
		sum.SinksProcessed++
		cursorByTable := map[string]SIEMCursor{}
		for _, c := range sink.Cursors {
			cursorByTable[c.TableName] = c
		}

		var maxLag float64
		var sinkErr error
		var deliveredAny bool
		for _, tbl := range sink.Tables {
			cur := cursorByTable[tbl]
			events, err := m.fetchPendingEvents(orgCtx, orgID, tbl, cur.LastCreatedAt, cur.LastID, m.batchSize())
			if err != nil {
				sinkErr = err
				break
			}
			if len(events) == 0 {
				continue
			}
			if lag := time.Since(events[0].Timestamp).Seconds(); lag > maxLag {
				maxLag = lag
			}
			if _, derr := m.DeliverEvents(orgCtx, sink, tbl, events); derr != nil {
				sinkErr = derr
				break
			}
			last := events[len(events)-1]
			if uerr := m.advanceCursor(orgCtx, orgID, sink.ID, tbl, last.Timestamp, last.ID, int64(len(events))); uerr != nil {
				sinkErr = uerr
				break
			}
			sum.EventsDelivered += int64(len(events))
			deliveredAny = true
		}

		now := time.Now().UTC()
		if sinkErr != nil {
			sum.Failures++
			_ = m.recordSinkStatus(orgCtx, orgID, sink.ID, truncateError(sinkErr.Error(), 500), nil)
			if m.OnDelivery != nil {
				m.OnDelivery(orgID, sink.Kind, "failed")
			}
		} else if deliveredAny {
			_ = m.recordSinkStatus(orgCtx, orgID, sink.ID, "", &now)
			if m.OnDelivery != nil {
				m.OnDelivery(orgID, sink.Kind, "ok")
			}
		}
		if m.OnLag != nil {
			m.OnLag(orgID, sink.ID, maxLag)
		}
	}
	return sum, nil
}

func (m *SIEMManager) recordSinkStatus(ctx context.Context, orgID, sinkID, lastErr string, deliveredAt *time.Time) error {
	return tenant.WithTx(tenant.WithOrg(ctx, orgID), m.Pool, func(tx pgx.Tx) error {
		if deliveredAt != nil {
			_, err := tx.Exec(ctx, `
UPDATE iam.audit_siem_sink
SET last_error = $3, last_delivered_at = $4, updated_at = now()
WHERE org_id = $1 AND id = $2`, orgID, sinkID, lastErr, *deliveredAt)
			return err
		}
		_, err := tx.Exec(ctx, `
UPDATE iam.audit_siem_sink
SET last_error = $3, updated_at = now()
WHERE org_id = $1 AND id = $2`, orgID, sinkID, lastErr)
		return err
	})
}

func (m *SIEMManager) advanceCursor(ctx context.Context, orgID, sinkID, table string, lastTS time.Time, lastID string, delta int64) error {
	return tenant.WithTx(tenant.WithOrg(ctx, orgID), m.Pool, func(tx pgx.Tx) error {
		_, err := tx.Exec(ctx, `
INSERT INTO iam.audit_siem_cursor (sink_id, org_id, table_name, last_created_at, last_id, delivered_count, updated_at)
VALUES ($1, $2, $3, $4, $5, $6, now())
ON CONFLICT (sink_id, table_name) DO UPDATE SET
  last_created_at = EXCLUDED.last_created_at,
  last_id = EXCLUDED.last_id,
  delivered_count = iam.audit_siem_cursor.delivered_count + EXCLUDED.delivered_count,
  updated_at = now()`, sinkID, orgID, table, lastTS, lastID, delta)
		return err
	})
}

func (m *SIEMManager) fetchPendingEvents(ctx context.Context, orgID, table string, afterTS time.Time, afterID string, limit int) ([]SIEMEvent, error) {
	if afterTS.IsZero() {
		afterTS = time.Unix(0, 0).UTC()
	}
	var out []SIEMEvent
	err := tenant.WithReadTx(tenant.WithOrg(ctx, orgID), m.Pool, func(tx pgx.Tx) error {
		switch table {
		case TableIAMAuditLog:
			var lastNum int64
			if afterID != "" {
				lastNum, _ = strconv.ParseInt(afterID, 10, 64)
			}
			rows, err := tx.Query(ctx, `
SELECT id, org_id, actor_id, action, target_type, target_id, outcome, ip_addr, user_agent, detail, entry_hash, hash_alg, created_at
FROM iam.audit_log
WHERE (org_id = $1 OR ($1 = 'default' AND org_id = ''))
  AND (created_at > $2 OR (created_at = $2 AND id > $3))
ORDER BY created_at ASC, id ASC
LIMIT $4`, orgID, afterTS, lastNum, limit)
			if err != nil {
				return err
			}
			defer rows.Close()
			for rows.Next() {
				var id int64
				var rowOrg, actor, action, targetType, targetID, outcome, ip, ua, hash, alg string
				var detailRaw []byte
				var ts time.Time
				if err := rows.Scan(&id, &rowOrg, &actor, &action, &targetType, &targetID, &outcome, &ip, &ua, &detailRaw, &hash, &alg, &ts); err != nil {
					return err
				}
				payload := map[string]any{"targetType": targetType, "targetId": targetID, "ipAddr": ip, "userAgent": ua}
				if len(detailRaw) > 0 {
					var det any
					if json.Unmarshal(detailRaw, &det) == nil {
						payload["detail"] = det
					}
				}
				if rowOrg == "" {
					rowOrg = tenant.DefaultOrgID
				}
				out = append(out, SIEMEvent{
					Table:     TableIAMAuditLog,
					ID:        strconv.FormatInt(id, 10),
					OrgID:     rowOrg,
					Timestamp: ts.UTC(),
					Actor:     actor,
					Action:    action,
					Target:    strings.Trim(targetType+"/"+targetID, "/"),
					Outcome:   outcome,
					HashAlg:   ontocrypto.NormalizeHashAlg(alg),
					EntryHash: hash,
					Payload:   payload,
				})
			}
			return rows.Err()

		case TableSecretAudit:
			var lastNum int64
			if afterID != "" {
				lastNum, _ = strconv.ParseInt(afterID, 10, 64)
			}
			rows, err := tx.Query(ctx, `
SELECT id, org_id, secret_name, action, actor, consumer, detail, entry_hash, hash_alg, recorded_at
FROM oms.secret_audit
WHERE org_id = $1
  AND (recorded_at > $2 OR (recorded_at = $2 AND id > $3))
ORDER BY recorded_at ASC, id ASC
LIMIT $4`, orgID, afterTS, lastNum, limit)
			if err != nil {
				return err
			}
			defer rows.Close()
			for rows.Next() {
				var id int64
				var rowOrg, secretName, action, actor, consumer, detail, hash, alg string
				var ts time.Time
				if err := rows.Scan(&id, &rowOrg, &secretName, &action, &actor, &consumer, &detail, &hash, &alg, &ts); err != nil {
					return err
				}
				out = append(out, SIEMEvent{
					Table:     TableSecretAudit,
					ID:        strconv.FormatInt(id, 10),
					OrgID:     rowOrg,
					Timestamp: ts.UTC(),
					Actor:     actor,
					Action:    action,
					Target:    secretName,
					Outcome:   "SUCCESS",
					HashAlg:   ontocrypto.NormalizeHashAlg(alg),
					EntryHash: hash,
					Payload:   map[string]any{"consumer": consumer, "detail": detail},
				})
			}
			return rows.Err()

		case TableCheckpointEvent:
			rows, err := tx.Query(ctx, `
SELECT id, org_id, policy_id, scope_kind, actor, resource_type, resource_id, action_name, justification, outcome, metadata, entry_hash, hash_alg, recorded_at
FROM iam.checkpoint_event
WHERE org_id = $1
  AND (recorded_at > $2 OR (recorded_at = $2 AND id > $3))
ORDER BY recorded_at ASC, id ASC
LIMIT $4`, orgID, afterTS, afterID, limit)
			if err != nil {
				return err
			}
			defer rows.Close()
			for rows.Next() {
				var id, rowOrg, polID, scopeKind, actor, resType, resID, actionName, just, outcome, hash, alg string
				var metaRaw []byte
				var ts time.Time
				if err := rows.Scan(&id, &rowOrg, &polID, &scopeKind, &actor, &resType, &resID, &actionName, &just, &outcome, &metaRaw, &hash, &alg, &ts); err != nil {
					return err
				}
				payload := map[string]any{"policyId": polID, "scopeKind": scopeKind, "justification": just}
				if len(metaRaw) > 0 {
					var meta any
					if json.Unmarshal(metaRaw, &meta) == nil {
						payload["metadata"] = meta
					}
				}
				out = append(out, SIEMEvent{
					Table:     TableCheckpointEvent,
					ID:        id,
					OrgID:     rowOrg,
					Timestamp: ts.UTC(),
					Actor:     actor,
					Action:    actionName,
					Target:    strings.Trim(resType+"/"+resID, "/"),
					Outcome:   outcome,
					HashAlg:   ontocrypto.NormalizeHashAlg(alg),
					EntryHash: hash,
					Payload:   payload,
				})
			}
			return rows.Err()

		case TableReadAuditLog:
			rows, err := tx.Query(ctx, `
SELECT id, org_id, ontology, channel, operation, actor, ip_addr, object_type, object_pk, sensitivity, returned_count, outcome, entry_hash, hash_alg, recorded_at
FROM audit.read_log
WHERE org_id = $1
  AND (recorded_at > $2 OR (recorded_at = $2 AND id > $3))
ORDER BY recorded_at ASC, id ASC
LIMIT $4`, orgID, afterTS, afterID, limit)
			if err != nil {
				return err
			}
			defer rows.Close()
			for rows.Next() {
				var id, rowOrg, ont, ch, op, actor, ip, ot, pk, sens, outcome, hash, alg string
				var cnt int32
				var ts time.Time
				if err := rows.Scan(&id, &rowOrg, &ont, &ch, &op, &actor, &ip, &ot, &pk, &sens, &cnt, &outcome, &hash, &alg, &ts); err != nil {
					return err
				}
				out = append(out, SIEMEvent{
					Table:     TableReadAuditLog,
					ID:        id,
					OrgID:     rowOrg,
					Timestamp: ts.UTC(),
					Actor:     actor,
					Action:    op,
					Target:    strings.Trim(ont+"/"+ot+"/"+pk, "/"),
					Outcome:   outcome,
					HashAlg:   ontocrypto.NormalizeHashAlg(alg),
					EntryHash: hash,
					Payload:   map[string]any{"ontology": ont, "channel": ch, "ipAddr": ip, "sensitivity": sens, "returnedCount": cnt},
				})
			}
			return rows.Err()
		default:
			return fmt.Errorf("unsupported audit ledger %q", table)
		}
	})
	return out, err
}

// DeliverEvents delivers one batch to sink using RFC 5424 over TLS 1.2+/1.3 or signed HMAC-SHA256/SM3 Webhook,
// strictly enforcing tenant egress allowlist and resolving authSecretRef through Secrets.
func (m *SIEMManager) DeliverEvents(ctx context.Context, sink *SIEMSink, table string, events []SIEMEvent) (int, error) {
	if sink == nil {
		return 0, errors.New("SIEM sink is nil")
	}
	if len(events) == 0 {
		return 200, nil
	}
	orgCtx := tenant.WithOrg(ctx, sink.OrgID)

	secretVal := ""
	if sink.AuthSecretRef != "" {
		if m == nil || m.Secrets == nil {
			return 0, errors.New("resolve SIEM authSecretRef: the secrets of organizations are not available to this service")
		}
		resolved, err := m.Secrets.OrganizationSecret(orgCtx, sink.AuthSecretRef)
		if err != nil {
			return 0, fmt.Errorf("resolve SIEM authSecretRef: %w", err)
		}
		secretVal = strings.TrimSpace(resolved)
	}

	switch sink.Kind {
	case SIEMKindSyslogTLS:
		return 0, m.deliverSyslogTLS(orgCtx, sink, events)
	case SIEMKindWebhook:
		return m.deliverWebhook(orgCtx, sink, table, secretVal, events)
	default:
		return 0, fmt.Errorf("unsupported SIEM sink kind %q", sink.Kind)
	}
}

func (m *SIEMManager) deliverSyslogTLS(ctx context.Context, sink *SIEMSink, events []SIEMEvent) error {
	hostPort, hostname, err := parseSyslogEndpoint(sink.Endpoint)
	if err != nil {
		return err
	}
	tlsCfg, err := buildSIEMTLSConfig(hostname, sink.TLSCAPem)
	if err != nil {
		return err
	}
	dial := (&net.Dialer{}).DialContext
	if m != nil && m.Egress != nil {
		dial = m.Egress.DialContext
	}
	dialCtx, cancel := context.WithTimeout(ctx, m.timeout())
	defer cancel()
	raw, err := dial(dialCtx, "tcp", hostPort)
	if err != nil {
		if isEgressDenied(err) {
			return apperr.New(http.StatusForbidden, "EGRESS_DENIED", "SIEM syslog host %q blocked by egress policy: %v", hostPort, err)
		}
		return fmt.Errorf("dial syslog TLS %s: %w", hostPort, err)
	}
	defer func() { _ = raw.Close() }()
	conn := tls.Client(raw, tlsCfg)
	if err := conn.HandshakeContext(dialCtx); err != nil {
		return fmt.Errorf("dial syslog TLS %s: %w", hostPort, err)
	}
	defer func() { _ = conn.Close() }()
	_ = conn.SetDeadline(time.Now().Add(m.timeout()))

	for _, ev := range events {
		msg := FormatRFC5424Syslog(ev)
		// RFC 6587 octet-counting frame: <octet-length> <syslog-msg>
		frame := fmt.Sprintf("%d %s", len(msg), msg)
		if _, err := io.WriteString(conn, frame); err != nil {
			return fmt.Errorf("write syslog TLS frame: %w", err)
		}
	}
	return nil
}

// isEgressDenied recognizes *secrets.EgressDenied, whose package imports this one.
func isEgressDenied(err error) bool { return strings.Contains(err.Error(), "egress denied") }

func (m *SIEMManager) deliverWebhook(ctx context.Context, sink *SIEMSink, table, secretVal string, events []SIEMEvent) (int, error) {
	if m != nil && m.Egress != nil {
		if err := m.Egress.AllowURL(ctx, sink.Endpoint); err != nil {
			return 0, apperr.New(http.StatusForbidden, "EGRESS_DENIED", "SIEM webhook endpoint blocked by egress policy: %v", err)
		}
	}

	envelope := map[string]any{
		"sinkId": sink.ID,
		"orgId":  sink.OrgID,
		"table":  table,
		"sentAt": time.Now().UTC().Format(time.RFC3339Nano),
		"count":  len(events),
		"events": events,
	}
	body, err := json.Marshal(envelope)
	if err != nil {
		return 0, err
	}

	req, err := http.NewRequestWithContext(ctx, http.MethodPost, sink.Endpoint, bytes.NewReader(body))
	if err != nil {
		return 0, err
	}
	if err := requireHTTPS(req.URL); err != nil {
		return 0, err
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("X-Ontology-SIEM-Sink", sink.ID)
	req.Header.Set("X-Ontology-SIEM-Org", sink.OrgID)
	req.Header.Set("X-Ontology-SIEM-Table", table)

	alg := ontocrypto.NormalizeHashAlg(sink.HMACAlg)
	req.Header.Set("X-Ontology-Signature-Alg", alg)
	if secretVal != "" {
		sig := ComputeSIEMHMAC(alg, []byte(secretVal), body)
		if alg == ontocrypto.HashAlgSM3 {
			req.Header.Set("X-Ontology-Signature-SM3", "sm3="+sig)
		} else {
			req.Header.Set("X-Ontology-Signature-256", "sha256="+sig)
		}
		if sink.AuthType == SIEMAuthBasic {
			user, password, ok := strings.Cut(secretVal, ":")
			if !ok {
				return 0, errors.New("the secret of a SIEM sink with basic authentication must be user:password")
			}
			req.SetBasicAuth(user, password)
		} else {
			req.Header.Set("Authorization", "Bearer "+secretVal)
		}
	}

	client, err := m.webhookHTTPClient(sink)
	if err != nil {
		return 0, err
	}
	resp, err := client.Do(req)
	if err != nil {
		if isEgressDenied(err) {
			return 0, apperr.New(http.StatusForbidden, "EGRESS_DENIED", "%s", err.Error())
		}
		return 0, fmt.Errorf("SIEM webhook request failed: %w", err)
	}
	defer func() { _ = resp.Body.Close() }()
	respBody, _ := io.ReadAll(io.LimitReader(resp.Body, 4096))
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return resp.StatusCode, fmt.Errorf("SIEM webhook HTTP %d: %s", resp.StatusCode, strings.TrimSpace(string(respBody)))
	}
	return resp.StatusCode, nil
}

func (m *SIEMManager) webhookHTTPClient(sink *SIEMSink) (*http.Client, error) {
	// Without a server name the transport checks the certificate of a redirect target against the target's own name.
	tlsCfg, err := buildSIEMTLSConfig("", sink.TLSCAPem)
	if err != nil {
		return nil, err
	}
	client := &http.Client{
		Timeout: m.timeout(),
		Transport: &http.Transport{
			TLSHandshakeTimeout: 10 * time.Second,
			TLSClientConfig:     tlsCfg,
		},
	}
	if m != nil && m.Egress != nil {
		client = m.Egress.ClientWithTLS(m.timeout(), tlsCfg)
	}
	client.CheckRedirect = func(req *http.Request, via []*http.Request) error {
		if len(via) >= 10 {
			return errors.New("stopped after 10 redirects")
		}
		// After 301, 302 and 303 the request goes on as a GET without the events, so the redirect itself is the answer.
		if req.Method != http.MethodPost {
			return http.ErrUseLastResponse
		}
		return requireHTTPS(req.URL)
	}
	return client, nil
}

func buildSIEMTLSConfig(serverName, caPEM string) (*tls.Config, error) {
	cfg := &tls.Config{
		MinVersion: tls.VersionTLS12,
		ServerName: serverName,
	}
	if strings.TrimSpace(caPEM) != "" {
		pool, err := x509.SystemCertPool()
		if err != nil || pool == nil {
			pool = x509.NewCertPool()
		}
		if !pool.AppendCertsFromPEM([]byte(caPEM)) {
			return nil, errors.New("SIEM tlsCaPem contains no valid PEM certificate")
		}
		cfg.RootCAs = pool
	}
	return cfg, nil
}

// ComputeSIEMHMAC returns lowercase hex HMAC-SHA256 or HMAC-SM3 over payload using key.
func ComputeSIEMHMAC(alg string, key, payload []byte) string {
	norm := ontocrypto.NormalizeHashAlg(alg)
	mac := hmac.New(func() hash.Hash { return ontocrypto.NewHash(norm) }, key)
	_, _ = mac.Write(payload)
	return hex.EncodeToString(mac.Sum(nil))
}

// FormatRFC5424Syslog formats one audit event as a strict RFC 5424 Syslog message:
//
//	<134>1 <RFC3339UTC> ontology-platform <tableName> - <eventID> [onto@58291 ...] <json>
func FormatRFC5424Syslog(ev SIEMEvent) string {
	ts := ev.Timestamp.UTC().Format(time.RFC3339Nano)
	appName := sanitizeSyslogToken(ev.Table, "ontology-audit")
	msgID := sanitizeSyslogToken(ev.ID, "-")
	sd := fmt.Sprintf(`[%s org="%s" actor="%s" action="%s" outcome="%s" hashAlg="%s" hash="%s"]`,
		siemSyslogSDID,
		escapeSDParam(ev.OrgID),
		escapeSDParam(ev.Actor),
		escapeSDParam(ev.Action),
		escapeSDParam(ev.Outcome),
		escapeSDParam(ev.HashAlg),
		escapeSDParam(ev.EntryHash),
	)
	rawJSON, _ := json.Marshal(ev)
	// PRI 134 = local0 (16*8) + informational (6).
	return fmt.Sprintf("<134>1 %s ontology-platform %s - %s %s %s", ts, appName, msgID, sd, string(rawJSON))
}

func sanitizeSyslogToken(s, fallback string) string {
	s = strings.TrimSpace(s)
	if s == "" {
		return fallback
	}
	var b strings.Builder
	for _, r := range s {
		if r >= 33 && r <= 126 {
			b.WriteRune(r)
		}
		if b.Len() >= 48 {
			break
		}
	}
	if b.Len() == 0 {
		return fallback
	}
	return b.String()
}

func escapeSDParam(s string) string {
	r := strings.NewReplacer(`\`, `\\`, `"`, `\"`, `]`, `\]`, "\n", " ", "\r", " ")
	return r.Replace(strings.TrimSpace(s))
}

// SIEMWorker polls every Interval and streams new audit ledger entries of every active organization, including those
// without an ontology: they have audit ledgers as well.
type SIEMWorker struct {
	Manager  *SIEMManager
	Interval time.Duration
}

// Run executes the SIEM streaming worker loop until ctx is canceled.
func (w *SIEMWorker) Run(ctx context.Context) {
	if w == nil || w.Manager == nil || w.Manager.Pool == nil {
		return
	}
	interval := w.Interval
	if interval <= 0 {
		interval = DefaultSIEMPollInterval
	}
	ticker := time.NewTicker(interval)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			orgs, err := tenant.Organizations(ctx, w.Manager.Pool)
			if err != nil {
				slog.WarnContext(ctx, "audit SIEM streaming: cannot list the organizations", "err", err)
				continue
			}
			for _, org := range orgs {
				if _, err := w.Manager.DrainOrgOnce(ctx, org); err != nil {
					slog.WarnContext(ctx, "audit SIEM drain failed", "org", org, "err", err)
				}
			}
		}
	}
}
