package secrets

import (
	"context"
	"crypto/tls"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"os"
	"strings"
	"syscall"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/acme/ontology/internal/platform/obs"
)

// EgressStoreFromEnv creates an EgressStore that always allows the hosts the operator configured for the
// deployment: ONTO_WEBHOOK_ALLOWED_HOSTS and serviceURLs (e.g. the model service; empty ones are ignored) for every
// tenant, the REST connector addresses in ONTO_SOURCE_<NAME>_URL for the default one. A nil pool leaves it at those.
func EgressStoreFromEnv(pool *pgxpool.Pool, serviceURLs ...string) *EgressStore {
	var connectorURLs []string
	for _, kv := range os.Environ() {
		if name, value, _ := strings.Cut(kv, "="); strings.HasPrefix(name, "ONTO_SOURCE_") && strings.HasSuffix(name, "_URL") {
			connectorURLs = append(connectorURLs, value)
		}
	}
	s := NewEgressStore(pool, append(strings.Split(os.Getenv("ONTO_WEBHOOK_ALLOWED_HOSTS"), ","), hostsOf(serviceURLs)...)...)
	s.ConnectorHosts = normalizeHosts(hostsOf(connectorURLs))
	return s
}

func hostsOf(urls []string) (hosts []string) {
	for _, raw := range urls {
		if u, err := url.Parse(strings.TrimSpace(raw)); err == nil {
			hosts = append(hosts, u.Host)
		}
	}
	return hosts
}

// EgressDenied reports an outbound request the egress policy refuses.
type EgressDenied struct {
	Mode   string
	Reason string
}

func (e *EgressDenied) Error() string {
	return fmt.Sprintf("egress denied (%s): %s", e.Mode, e.Reason)
}

// Permanent tells webhook delivery that a retry cannot succeed.
func (e *EgressDenied) Permanent() bool { return true }

// Cloud metadata services outside the link-local range.
var metadataAddresses = map[netip.Addr]bool{
	netip.MustParseAddr("fd00:ec2::254"):   true,
	netip.MustParseAddr("100.100.100.200"): true,
}

var carrierGradeNAT = netip.MustParsePrefix("100.64.0.0/10")

// refuseAddress explains why a host that res allows by name may not be reached at ip ("" when it may). Names are
// controlled by whoever runs their DNS, so internal addresses need a rule that names the host.
func (p *EgressPolicy) refuseAddress(res EgressCheckResult, ip netip.Addr) string {
	ip = ip.Unmap().WithZone("")
	switch {
	case metadataAddresses[ip] || ip.IsLinkLocalUnicast() || ip.IsMulticast() || ip.IsUnspecified():
		return fmt.Sprintf("host %q resolves to the link-local, metadata or unspecified address %s", res.Host, ip)
	case !ip.IsLoopback() && !ip.IsPrivate() && !carrierGradeNAT.Contains(ip):
		return ""
	case p.BlockPrivateIPs:
		return fmt.Sprintf("host %q resolves to the private or loopback address %s blocked by egress policy", res.Host, ip)
	case res.MatchedRule == "" || res.MatchedRule == "*":
		return fmt.Sprintf("host %q resolves to the internal address %s: only allowlisted host names may", res.Host, ip)
	case ip.IsLoopback() && !res.operatorHost && !isLoopbackName(res.hostname):
		return fmt.Sprintf("host %q resolves to the loopback address %s", res.Host, ip)
	}
	return ""
}

func isLoopbackName(hostname string) bool {
	ip, err := netip.ParseAddr(hostname)
	return hostname == "localhost" || err == nil && ip.Unmap().IsLoopback()
}

// Client returns an HTTP client that applies the egress policy of the request's tenant to every request, redirects
// included, and again to the address it connects to. With HTTP(S)_PROXY set the proxy resolves names, so only names
// and literal addresses are checked. A nil store refuses everything.
func (s *EgressStore) Client(timeout time.Duration) *http.Client {
	return &http.Client{Timeout: timeout, Transport: &egressTransport{store: s, base: egressBase}}
}

// ClientWithTLS is Client for a destination with TLS settings of its own, such as the CA that signed its certificate.
func (s *EgressStore) ClientWithTLS(timeout time.Duration, cfg *tls.Config) *http.Client {
	return &http.Client{Timeout: timeout, Transport: &egressTransport{store: s, base: newEgressBase(cfg)}}
}

type egressTransport struct {
	store *EgressStore
	base  http.RoundTripper
}

var egressBase = newEgressBase(nil)

// newEgressBase opens a connection per request: a reused one would carry the address check of another tenant.
func newEgressBase(cfg *tls.Config) http.RoundTripper {
	return obs.Transport(&http.Transport{
		Proxy:                 http.ProxyFromEnvironment,
		DialContext:           dialChecked,
		DisableKeepAlives:     true,
		TLSClientConfig:       cfg,
		TLSHandshakeTimeout:   10 * time.Second,
		ExpectContinueTimeout: time.Second,
	})
}

type addressCheckKey struct{}

// RoundTrip implements http.RoundTripper.
func (t *egressTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	refuse := func(err error) (*http.Response, error) {
		if req.Body != nil {
			_ = req.Body.Close()
		}
		return nil, err
	}
	pol, err := t.store.GetPolicy(req.Context())
	if err != nil {
		return refuse(err)
	}
	res := EvaluateEgress(pol, req.URL.String())
	if !res.Allowed {
		return refuse(&EgressDenied{Mode: res.Mode, Reason: res.Reason})
	}
	proxy, err := http.ProxyFromEnvironment(req)
	if err != nil {
		return refuse(err)
	}
	check := func(ip netip.Addr) error {
		if reason := pol.refuseAddress(res, ip); proxy == nil && reason != "" {
			return &EgressDenied{Mode: res.Mode, Reason: reason}
		}
		return nil
	}
	return t.base.RoundTrip(req.WithContext(context.WithValue(req.Context(), addressCheckKey{}, check)))
}

// dialChecked applies the request's address check to each address right before connecting to it.
func dialChecked(ctx context.Context, network, addr string) (net.Conn, error) {
	check, ok := ctx.Value(addressCheckKey{}).(func(netip.Addr) error)
	if !ok {
		return nil, errors.New("egress: the connection has no address check")
	}
	d := net.Dialer{Timeout: 10 * time.Second, Control: func(_, address string, _ syscall.RawConn) error {
		ap, err := netip.ParseAddrPort(address)
		if err != nil {
			return err
		}
		return check(ap.Addr())
	}}
	return d.DialContext(ctx, network, addr)
}

// DialContext connects to a database or message broker within the egress policy of ctx's tenant. addr must carry
// the configured host name, not an address the caller resolved from it: rules name hosts.
func (s *EgressStore) DialContext(ctx context.Context, network, addr string) (net.Conn, error) {
	if !strings.HasPrefix(network, "tcp") {
		return nil, &EgressDenied{Mode: EgressModeAllowList, Reason: fmt.Sprintf("%s connections are not allowed", network)}
	}
	pol, err := s.GetPolicy(ctx)
	if err != nil {
		return nil, err
	}
	res := evaluateHost(pol, "tcp", addr)
	if !res.Allowed {
		return nil, &EgressDenied{Mode: res.Mode, Reason: res.Reason}
	}
	return dialChecked(context.WithValue(ctx, addressCheckKey{}, func(ip netip.Addr) error {
		if reason := pol.refuseAddress(res, ip); reason != "" {
			return &EgressDenied{Mode: res.Mode, Reason: reason}
		}
		return nil
	}), network, addr)
}

// CheckConnection decides whether the tenant may connect to host, a name[:port], at ip. It serves processes that
// connect for the tenant elsewhere: here, Client and DialContext decide the same. The zero ip stands for a name that is
// not resolved yet or that a proxy resolves. protocol is http, https or tcp.
func (s *EgressStore) CheckConnection(ctx context.Context, protocol, host string, ip netip.Addr) (EgressCheckResult, error) {
	pol, err := s.GetPolicy(ctx)
	if err != nil {
		return EgressCheckResult{}, err
	}
	res := evaluateHost(pol, protocol, host)
	if res.Allowed && ip.IsValid() {
		if reason := pol.refuseAddress(res, ip); reason != "" {
			res.Allowed, res.Reason = false, reason
		}
	}
	return res, nil
}

func evaluateHost(pol *EgressPolicy, protocol, host string) EgressCheckResult {
	scheme := protocol
	if protocol == "tcp" {
		scheme = "https" // host rules are the same for every protocol
	}
	res := EvaluateEgress(pol, scheme+"://"+host)
	if res.Allowed && res.Host != strings.ToLower(host) { // as a URL, it leads elsewhere than as a name
		res.Allowed, res.Reason = false, fmt.Sprintf("%q is not a valid host", host)
	}
	return res
}
