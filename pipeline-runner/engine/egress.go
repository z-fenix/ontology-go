package engine

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/subtle"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"net"
	"net/http"
	"net/http/httputil"
	"net/netip"
	"strings"
	"sync"
	"syscall"
	"time"
)

const (
	egressCheckTimeout = 10 * time.Second
	sourceDialTimeout  = 10 * time.Second
	// permissionLifetime spares a source of many files a question for every connection.
	permissionLifetime = 30 * time.Second
)

// egressGate makes the connections to one connector. The egress policy of the organization decides about each of
// them, first by the host name and then by the address that the name resolves to. Only the control plane knows the
// policy, so the gate asks it, and without an answer nothing is connected. DuckDB connects on its own; it is pointed
// at relays on the loopback interface, which connect through the gate.
type egressGate struct {
	orgID, callbackURL, callbackToken string
	// deploymentHost is the host[:port] that the operator configured. It needs no permission, unlike the hosts it
	// redirects to.
	deploymentHost string

	ctx       context.Context // ends the relays
	cancel    context.CancelFunc
	transport *http.Transport

	mu        sync.Mutex
	permitted map[egressQuestion]time.Time
	failure   error // why the last connection was not made; DuckDB does not say
}

// egressQuestion asks for permission to connect. It mirrors internal/pipeline.RunnerEgressCheck.
type egressQuestion struct {
	OrgID    string `json:"orgId"`
	Protocol string `json:"protocol"` // http | https | tcp
	Host     string `json:"host"`
	Address  string `json:"address,omitempty"`
}

type egressDenied struct{ reason string }

func (e *egressDenied) Error() string { return "egress denied: " + e.reason }

func newEgressGate(ctx context.Context, req JobRequest) *egressGate {
	g := &egressGate{
		orgID: req.OrgID, callbackURL: strings.TrimRight(req.CallbackURL, "/"), callbackToken: req.CallbackToken,
		permitted: map[egressQuestion]time.Time{},
	}
	g.ctx, g.cancel = context.WithCancel(ctx)
	g.transport = &http.Transport{
		Proxy:               http.ProxyFromEnvironment,
		DialContext:         g.dialForRequest,
		ForceAttemptHTTP2:   true,
		TLSHandshakeTimeout: 10 * time.Second,
		MaxIdleConnsPerHost: 16,
	}
	return g
}

func (g *egressGate) close() {
	g.cancel()
	g.transport.CloseIdleConnections()
}

// fail remembers why a connection was not made. A refusal says more than whatever follows from it.
func (g *egressGate) fail(err error) error {
	g.mu.Lock()
	defer g.mu.Unlock()
	var denied *egressDenied
	if !errors.As(g.failure, &denied) {
		g.failure = err
	}
	return err
}

// connected forgets why earlier connections were not made: the error of the source itself says more. A refusal stays
// if it was about a redirect, because the host that redirects is connected as well.
func (g *egressGate) connected(redirects bool) {
	g.mu.Lock()
	defer g.mu.Unlock()
	var denied *egressDenied
	if !redirects || !errors.As(g.failure, &denied) {
		g.failure = nil
	}
}

// explain replaces the error of a source by the reason why the gate did not connect to it.
func (g *egressGate) explain(connector string, err error) error {
	if err == nil {
		return nil
	}
	g.mu.Lock()
	defer g.mu.Unlock()
	var denied *egressDenied
	switch {
	case errors.As(g.failure, &denied):
		return NewAPIError(http.StatusForbidden, "EGRESS_DENIED", "connector %q may not be reached: %s", connector, denied.reason)
	case g.failure != nil:
		return fmt.Errorf("connector %q cannot be reached: %w", connector, g.failure)
	}
	return err
}

// allow asks for permission to connect to host, a name[:port], at address. Without an address, it is about the name.
func (g *egressGate) allow(ctx context.Context, protocol, host string, address netip.Addr) error {
	if g.deploymentHost != "" && host == g.deploymentHost {
		return nil
	}
	q := egressQuestion{OrgID: g.orgID, Protocol: protocol, Host: host}
	if address.IsValid() {
		q.Address = address.Unmap().WithZone("").String()
	}
	g.mu.Lock()
	until := g.permitted[q]
	g.mu.Unlock()
	if time.Now().Before(until) {
		return nil
	}
	if err := g.ask(ctx, q); err != nil {
		return g.fail(err)
	}
	g.mu.Lock()
	g.permitted[q] = time.Now().Add(permissionLifetime)
	g.mu.Unlock()
	return nil
}

func (g *egressGate) ask(ctx context.Context, q egressQuestion) error {
	if g.callbackURL == "" {
		return errors.New("the egress policy cannot be checked: the job names no control plane")
	}
	ctx, cancel := context.WithTimeout(ctx, egressCheckTimeout)
	defer cancel()
	body, err := json.Marshal(q)
	if err != nil {
		return err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, g.callbackURL+"/internal/pipelines/egress/check", bytes.NewReader(body))
	if err != nil {
		return fmt.Errorf("the egress policy cannot be checked: %w", err)
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Authorization", "Bearer "+g.callbackToken)
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		return fmt.Errorf("the egress policy cannot be checked: %w", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("the egress policy cannot be checked: the control plane returned HTTP %d", resp.StatusCode)
	}
	var answer struct {
		Allowed bool   `json:"allowed"`
		Reason  string `json:"reason"`
	}
	if err := json.NewDecoder(io.LimitReader(resp.Body, 1<<20)).Decode(&answer); err != nil {
		return fmt.Errorf("the egress policy cannot be checked: %w", err)
	}
	if !answer.Allowed {
		return &egressDenied{reason: answer.Reason}
	}
	return nil
}

// dial connects to addr, a name:port, which the policy knows as host.
func (g *egressGate) dial(ctx context.Context, protocol, host, addr string) (net.Conn, error) {
	if err := g.allow(ctx, protocol, host, netip.Addr{}); err != nil {
		return nil, err
	}
	d := net.Dialer{Timeout: sourceDialTimeout, ControlContext: func(ctx context.Context, _, address string, _ syscall.RawConn) error {
		ap, err := netip.ParseAddrPort(address)
		if err != nil {
			return err
		}
		return g.allow(ctx, protocol, host, ap.Addr())
	}}
	conn, err := d.DialContext(ctx, "tcp", addr)
	if err != nil {
		return nil, g.fail(err)
	}
	return conn, nil
}

type requestTargetKey struct{}

type requestTarget struct {
	protocol, host string
	proxied        bool
}

// RoundTrip implements http.RoundTripper for clients that follow redirects themselves. If the deployment has an
// HTTP proxy, that one resolves the name, so only the name is checked, as in the control plane.
func (g *egressGate) RoundTrip(req *http.Request) (*http.Response, error) {
	proxy, err := http.ProxyFromEnvironment(req)
	if err == nil {
		err = g.allow(req.Context(), req.URL.Scheme, req.URL.Host, netip.Addr{})
	}
	if err != nil {
		if req.Body != nil {
			_ = req.Body.Close()
		}
		return nil, err
	}
	target := requestTarget{protocol: req.URL.Scheme, host: req.URL.Host, proxied: proxy != nil}
	resp, err := g.transport.RoundTrip(req.WithContext(context.WithValue(req.Context(), requestTargetKey{}, target)))
	if err == nil {
		g.connected(true)
	}
	return resp, err
}

func (g *egressGate) dialForRequest(ctx context.Context, network, addr string) (net.Conn, error) {
	target, ok := ctx.Value(requestTargetKey{}).(requestTarget)
	if !ok {
		return nil, errors.New("egress: the connection has no target to check")
	}
	if target.proxied {
		return (&net.Dialer{Timeout: sourceDialTimeout}).DialContext(ctx, network, addr)
	}
	return g.dial(ctx, target.protocol, target.host, addr)
}

func (g *egressGate) listen() (net.Listener, error) {
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		return nil, fmt.Errorf("open a relay: %w", err)
	}
	context.AfterFunc(g.ctx, func() { _ = l.Close() })
	return l, nil
}

// relayTCP connects to host, a name:port, and returns the loopback port that leads to it. The client of a database
// goes on to the next host of an address only if it cannot connect, so a relay to a host out of reach would stop it.
func (g *egressGate) relayTCP(host string) (string, error) {
	first, err := g.dial(g.ctx, "tcp", host, host)
	if err != nil {
		return "", err
	}
	context.AfterFunc(g.ctx, func() { _ = first.Close() })
	connected := make(chan net.Conn, 1)
	connected <- first
	l, err := g.listen()
	if err != nil {
		return "", err
	}
	go func() {
		for {
			client, err := l.Accept()
			if err != nil {
				return
			}
			go func() {
				defer client.Close()
				select {
				case server := <-connected:
					g.join(client, server)
				default:
					if server, err := g.dial(g.ctx, "tcp", host, host); err == nil {
						g.join(client, server)
					}
				}
			}()
		}
	}()
	_, port, err := net.SplitHostPort(l.Addr().String())
	return port, err
}

func (g *egressGate) join(client, server net.Conn) {
	defer server.Close()
	g.connected(false)
	defer context.AfterFunc(g.ctx, func() { _, _ = client.Close(), server.Close() })()
	go func() {
		_, _ = io.Copy(server, client)
		_ = server.(*net.TCPConn).CloseWrite()
	}()
	_, _ = io.Copy(client, server)
}

const relayUser = "relay"

// relayHTTP starts an HTTP proxy for DuckDB and returns its address and password. DuckDB is to request http URLs
// only. With useTLS the relay requests them by https, so that DuckDB does not have to check any certificate.
func (g *egressGate) relayHTTP(useTLS bool) (address, password string, err error) {
	l, err := g.listen()
	if err != nil {
		return "", "", err
	}
	g.transport.DisableCompression = true // the client signs and counts what the server sends
	proxy := &httputil.ReverseProxy{
		Transport: g,
		Rewrite: func(r *httputil.ProxyRequest) {
			if useTLS {
				r.Out.URL.Scheme = "https"
			}
		},
		ModifyResponse: func(resp *http.Response) error {
			if target, ok := strings.CutPrefix(resp.Header.Get("Location"), "https://"); ok && useTLS {
				resp.Header.Set("Location", "http://"+target) // back to the relay
			}
			return nil
		},
		ErrorHandler: func(w http.ResponseWriter, r *http.Request, err error) {
			if r.Context().Err() == nil { // else DuckDB gave up the request
				_ = g.fail(err)
			}
			w.WriteHeader(http.StatusForbidden) // DuckDB would repeat the request after a 5xx status
		},
		ErrorLog: log.New(io.Discard, "", 0),
	}
	password = rand.Text()
	credentials := []byte("Basic " + base64.StdEncoding.EncodeToString([]byte(relayUser+":"+password)))
	srv := &http.Server{
		ReadHeaderTimeout: 10 * time.Second,
		BaseContext:       func(net.Listener) context.Context { return g.ctx },
		Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			switch {
			case subtle.ConstantTimeCompare([]byte(r.Header.Get("Proxy-Authorization")), credentials) != 1:
				w.WriteHeader(http.StatusProxyAuthRequired)
			case r.Method == http.MethodConnect || r.URL.Scheme != "http":
				_ = g.fail(errors.New("redirects from http to https are not followed"))
				w.WriteHeader(http.StatusForbidden)
			default:
				proxy.ServeHTTP(w, r)
			}
		}),
	}
	go func() { _ = srv.Serve(l) }()
	context.AfterFunc(g.ctx, func() { _ = srv.Close() })
	return l.Addr().String(), password, nil
}
