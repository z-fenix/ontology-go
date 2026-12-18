package secrets

import (
	"context"
	"errors"
	"fmt"
	"net/netip"
	"net/url"
	"slices"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/acme/ontology/internal/platform/apperr"
	"github.com/acme/ontology/internal/tenant"
)

const (
	EgressModePermissive = "PERMISSIVE"
	EgressModeAllowList  = "ALLOW_LIST"
)

// EgressPolicy controls outbound HTTP hosts permitted for webhooks, write-back, REST connectors, and LLM calls per
// tenant. PERMISSIVE opens every public address; internal addresses always need a rule that names the host.
type EgressPolicy struct {
	OrgID           string   `json:"orgId"`
	Mode            string   `json:"mode"` // PERMISSIVE | ALLOW_LIST
	AllowedHosts    []string `json:"allowedHosts"`
	BlockPrivateIPs bool     `json:"blockPrivateIps"`
	RequireHTTPS    bool     `json:"requireHttps"`
	// OperatorHosts are allowed in addition by the deployment configuration. Read-only.
	OperatorHosts []string  `json:"operatorHosts,omitempty"`
	UpdatedBy     string    `json:"updatedBy,omitempty"`
	UpdatedAt     time.Time `json:"updatedAt,omitempty"`
}

// EgressCheckResult explains whether an outbound URL is permitted under the active tenant's policy.
type EgressCheckResult struct {
	Allowed     bool   `json:"allowed"`
	URL         string `json:"url"`
	Host        string `json:"host"`
	Mode        string `json:"mode"`
	MatchedRule string `json:"matchedRule,omitempty"`
	Reason      string `json:"reason"`

	hostname     string
	operatorHost bool
}

// EgressStore manages per-tenant outbound egress policies in oms.egress_policy (PG RLS).
type EgressStore struct {
	Pool          *pgxpool.Pool
	OperatorHosts []string // allowed for every tenant in addition to its own policy
	// ConnectorHosts are those of the connector addresses that the deployment configures. Only the default tenant
	// uses these addresses, so only its policy allows the hosts.
	ConnectorHosts []string
}

// NewEgressStore creates an EgressStore backed by pool. Services use EgressStoreFromEnv.
func NewEgressStore(pool *pgxpool.Pool, operatorHosts ...string) *EgressStore {
	return &EgressStore{Pool: pool, OperatorHosts: normalizeHosts(operatorHosts)}
}

func (s *EgressStore) operatorHosts(orgID string) []string {
	if orgID != tenant.DefaultOrgID || len(s.ConnectorHosts) == 0 {
		return s.OperatorHosts
	}
	return normalizeHosts(slices.Concat(s.OperatorHosts, s.ConnectorHosts))
}

func normalizeHosts(in []string) []string {
	seen := map[string]bool{}
	out := make([]string, 0, len(in))
	for _, h := range in {
		h = strings.ToLower(strings.TrimSpace(h))
		if h == "" || seen[h] {
			continue
		}
		seen[h] = true
		out = append(out, h)
	}
	return out
}

// GetPolicy loads the active tenant's egress policy. A tenant without one allows the operator's hosts only.
func (s *EgressStore) GetPolicy(ctx context.Context) (*EgressPolicy, error) {
	orgID := tenant.OrgFrom(ctx)
	def := &EgressPolicy{OrgID: orgID, Mode: EgressModeAllowList, AllowedHosts: []string{}}
	if s == nil {
		return def, nil
	}
	def.OperatorHosts = s.operatorHosts(orgID)
	if s.Pool == nil {
		return def, nil
	}
	p := EgressPolicy{OperatorHosts: def.OperatorHosts}
	err := tenant.WithReadTx(ctx, s.Pool, func(tx pgx.Tx) error {
		return tx.QueryRow(ctx, `
SELECT org_id, mode, allowed_hosts, block_private_ips, require_https, updated_by, updated_at
FROM oms.egress_policy
WHERE org_id = $1`, orgID).Scan(&p.OrgID, &p.Mode, &p.AllowedHosts, &p.BlockPrivateIPs, &p.RequireHTTPS, &p.UpdatedBy, &p.UpdatedAt)
	})
	if errors.Is(err, pgx.ErrNoRows) {
		return def, nil
	}
	if err != nil {
		return nil, err
	}
	if p.AllowedHosts == nil {
		p.AllowedHosts = []string{}
	}
	return &p, nil
}

// UpsertPolicy persists the active tenant's outbound egress allowlist policy.
func (s *EgressStore) UpsertPolicy(ctx context.Context, actor string, in EgressPolicy) (*EgressPolicy, error) {
	if s == nil || s.Pool == nil {
		return nil, apperr.New(httpStatusServiceUnavailable, "EGRESS_STORE_UNAVAILABLE", "egress store is not configured")
	}
	mode := strings.ToUpper(strings.TrimSpace(in.Mode))
	if mode == "" {
		mode = EgressModeAllowList
	}
	if mode != EgressModePermissive && mode != EgressModeAllowList {
		return nil, apperr.BadRequest("INVALID_EGRESS_MODE", "mode must be PERMISSIVE or ALLOW_LIST")
	}
	hosts := normalizeHosts(in.AllowedHosts)
	if hosts == nil {
		hosts = []string{}
	}
	orgID := tenant.OrgFrom(ctx)
	out := EgressPolicy{OperatorHosts: s.operatorHosts(orgID)}
	err := tenant.WithTx(ctx, s.Pool, func(tx pgx.Tx) error {
		return tx.QueryRow(ctx, `
INSERT INTO oms.egress_policy (org_id, mode, allowed_hosts, block_private_ips, require_https, updated_by, updated_at)
VALUES ($1, $2, $3, $4, $5, $6, now())
ON CONFLICT (org_id) DO UPDATE SET
  mode = EXCLUDED.mode,
  allowed_hosts = EXCLUDED.allowed_hosts,
  block_private_ips = EXCLUDED.block_private_ips,
  require_https = EXCLUDED.require_https,
  updated_by = EXCLUDED.updated_by,
  updated_at = now()
RETURNING org_id, mode, allowed_hosts, block_private_ips, require_https, updated_by, updated_at`,
			orgID, mode, hosts, in.BlockPrivateIPs, in.RequireHTTPS, actor,
		).Scan(&out.OrgID, &out.Mode, &out.AllowedHosts, &out.BlockPrivateIPs, &out.RequireHTTPS, &out.UpdatedBy, &out.UpdatedAt)
	})
	if err != nil {
		return nil, err
	}
	if out.AllowedHosts == nil {
		out.AllowedHosts = []string{}
	}
	return &out, nil
}

const httpStatusServiceUnavailable = 503

// CheckURL validates rawURL against the active tenant's egress policy. Host names are not resolved here; Client
// checks their addresses when it connects.
func (s *EgressStore) CheckURL(ctx context.Context, rawURL string) (EgressCheckResult, error) {
	pol, err := s.GetPolicy(ctx)
	if err != nil {
		return EgressCheckResult{}, err
	}
	return EvaluateEgress(pol, rawURL), nil
}

// AllowURL implements webhook.EgressChecker so webhook.Executor can enforce tenant egress policies dynamically.
func (s *EgressStore) AllowURL(ctx context.Context, rawURL string) error {
	res, err := s.CheckURL(ctx, rawURL)
	if err != nil {
		return err
	}
	if !res.Allowed {
		return &EgressDenied{Mode: res.Mode, Reason: res.Reason}
	}
	return nil
}

// EvaluateEgress evaluates rawURL purely against pol without database access.
func EvaluateEgress(pol *EgressPolicy, rawURL string) EgressCheckResult {
	res := EgressCheckResult{URL: rawURL}
	if pol != nil {
		res.Mode = pol.Mode
	}
	u, err := url.Parse(strings.TrimSpace(rawURL))
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Hostname() == "" {
		res.Reason = "URL must be a valid http:// or https:// address with a non-empty hostname"
		return res
	}
	host := strings.ToLower(u.Hostname())
	hostPort := strings.ToLower(u.Host)
	res.Host, res.hostname = hostPort, host

	if pol == nil {
		pol = &EgressPolicy{Mode: EgressModeAllowList}
		res.Mode = pol.Mode
	}
	if pol.RequireHTTPS && u.Scheme != "https" {
		res.Reason = "policy requires HTTPS scheme"
		return res
	}
	if pol.BlockPrivateIPs && (host == "localhost" || strings.HasSuffix(host, ".local")) {
		res.Reason = fmt.Sprintf("host %q is local and blocked by egress policy", host)
		return res
	}
	res.MatchedRule = matchingRule(pol.OperatorHosts, host, hostPort)
	res.operatorHost = res.MatchedRule != ""
	if !res.operatorHost {
		res.MatchedRule = matchingRule(pol.AllowedHosts, host, hostPort)
	}
	if res.MatchedRule == "" && pol.Mode != EgressModePermissive {
		res.Reason = fmt.Sprintf("host %q is not in the egress allowlist", hostPort)
		return res
	}
	if ip, err := netip.ParseAddr(host); err == nil {
		if reason := pol.refuseAddress(res, ip); reason != "" {
			res.Reason = reason
			return res
		}
	}
	res.Allowed = true
	res.Reason = "permitted under PERMISSIVE egress mode"
	if res.MatchedRule != "" {
		res.Reason = fmt.Sprintf("matched allowlist rule %q", res.MatchedRule)
	}
	return res
}

// matchingRule returns the rule that allows the host, preferring one that names it over "*".
func matchingRule(rules []string, host, hostPort string) string {
	matched := ""
	for _, rule := range rules {
		rule = strings.ToLower(strings.TrimSpace(rule))
		if rule == "" || !matchHostRule(host, hostPort, rule) {
			continue
		}
		if rule != "*" {
			return rule
		}
		matched = rule
	}
	return matched
}

func matchHostRule(hostname, hostPort, rule string) bool {
	if rule == "*" {
		return true
	}
	if strings.Contains(rule, ":") {
		return hostPort == rule
	}
	if strings.HasPrefix(rule, "*.") {
		suffix := rule[1:] // ".example.com"
		return strings.HasSuffix(hostname, suffix) && len(hostname) > len(suffix)
	}
	return hostname == rule
}
