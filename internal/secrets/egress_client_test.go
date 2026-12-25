package secrets

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/acme/ontology/internal/tenant"
)

func TestEgressDeniesByDefault(t *testing.T) {
	ctx := context.Background()
	for name, s := range map[string]*EgressStore{"no operator hosts": NewEgressStore(nil), "no store": nil} {
		pol, err := s.GetPolicy(ctx)
		if err != nil || pol.Mode != EgressModeAllowList {
			t.Errorf("%s: policy = %+v, %v", name, pol, err)
		}
		if err := s.AllowURL(ctx, "https://api.example.com/hook"); err == nil {
			t.Errorf("%s: an unlisted host is allowed", name)
		}
	}
	if r := EvaluateEgress(nil, "https://api.example.com"); r.Allowed {
		t.Errorf("without a policy: %+v", r)
	}
	s := NewEgressStore(nil, "mro.internal")
	if err := s.AllowURL(ctx, "https://mro.internal/assign"); err != nil {
		t.Errorf("operator host: %v", err)
	}
	if err := s.AllowURL(ctx, "https://api.example.com/hook"); err == nil {
		t.Error("a host the operator did not list is allowed")
	}
}

func TestEgressFromEnvironment(t *testing.T) {
	t.Setenv("ONTO_WEBHOOK_ALLOWED_HOSTS", "mro.internal, *.sap.internal")
	t.Setenv("ONTO_SOURCE_ERP_URL", "https://erp.internal:8443/api")
	s := EgressStoreFromEnv(nil, "http://vllm.internal:8000/v1", "")
	for url, want := range map[string]bool{"http://mro.internal/x": true, "https://eu.sap.internal/x": true, "https://erp.internal:8443/orders": true,
		"http://vllm.internal:8000/v1/chat": true, "http://vllm.internal:22/": false, "https://erp.internal/": false, "https://other.internal/": false} {
		if err := s.AllowURL(context.Background(), url); (err == nil) != want {
			t.Errorf("%s: %v, want allowed = %v", url, err, want)
		}
	}
}

// Other organizations have no use for the deployment's connector addresses, so their hosts are not open to them.
func TestEgressOpensConnectorHostsToTheDefaultOrganizationOnly(t *testing.T) {
	t.Setenv("ONTO_WEBHOOK_ALLOWED_HOSTS", "mro.internal, shared.internal")
	t.Setenv("ONTO_SOURCE_ERP_URL", "https://erp.internal:8443/api")
	t.Setenv("ONTO_SOURCE_SHARED_URL", "https://shared.internal/api")
	s := EgressStoreFromEnv(nil, "http://vllm.internal:8000/v1")
	acme := tenant.WithOrg(context.Background(), "acme")
	for url, want := range map[string]bool{"https://erp.internal:8443/orders": false, "https://mro.internal/x": true,
		"https://shared.internal/x": true, "http://vllm.internal:8000/v1/chat": true} {
		if err := s.AllowURL(acme, url); (err == nil) != want {
			t.Errorf("acme, %s: %v, want allowed = %v", url, err, want)
		}
		if err := s.AllowURL(context.Background(), url); err != nil {
			t.Errorf("default organization, %s: %v", url, err)
		}
	}
	if pol, err := s.GetPolicy(acme); err != nil || slices.Contains(pol.OperatorHosts, "erp.internal:8443") {
		t.Errorf("policy shown to acme = %+v, %v", pol, err)
	}
}

func TestEgressAddressRules(t *testing.T) {
	allow := &EgressPolicy{Mode: EgressModeAllowList, AllowedHosts: []string{"erp.example.com", "localhost", "*"}, OperatorHosts: []string{"mro.internal"}}
	strict := &EgressPolicy{Mode: EgressModeAllowList, AllowedHosts: allow.AllowedHosts, OperatorHosts: allow.OperatorHosts, BlockPrivateIPs: true}
	open := &EgressPolicy{Mode: EgressModePermissive}
	for _, tc := range []struct {
		pol     *EgressPolicy
		host    string
		ip      string
		allowed bool
	}{
		{allow, "erp.example.com", "203.0.113.7", true},
		{allow, "erp.example.com", "10.1.2.3", true}, // on-premises systems have private addresses
		{allow, "erp.example.com", "127.0.0.1", false},
		{allow, "erp.example.com", "::1", false},
		{allow, "erp.example.com", "169.254.169.254", false},
		{allow, "erp.example.com", "::ffff:169.254.169.254", false},
		{allow, "erp.example.com", "fd00:ec2::254", false},
		{allow, "erp.example.com", "100.100.100.200", false},
		{allow, "erp.example.com", "0.0.0.0", false},
		{allow, "localhost", "127.0.0.1", true},
		{allow, "mro.internal", "127.0.0.1", true},
		{allow, "mro.internal", "169.254.169.254", false},
		{allow, "unnamed.example.com", "203.0.113.7", true}, // rule "*"
		{allow, "unnamed.example.com", "10.1.2.3", false},
		{strict, "erp.example.com", "10.1.2.3", false},
		{strict, "erp.example.com", "::ffff:192.168.1.1", false},
		{strict, "erp.example.com", "100.64.1.1", false},
		{strict, "mro.internal", "10.1.2.3", false},
		{strict, "erp.example.com", "203.0.113.7", true},
		{open, "api.example.com", "203.0.113.7", true},
		{open, "api.example.com", "192.168.1.1", false},
		{open, "api.example.com", "127.0.0.1", false},
	} {
		res := EvaluateEgress(tc.pol, "https://"+tc.host+"/x")
		if !res.Allowed {
			t.Fatalf("%s is not allowed by name: %+v", tc.host, res)
		}
		if reason := tc.pol.refuseAddress(res, netip.MustParseAddr(tc.ip)); (reason == "") != tc.allowed {
			t.Errorf("%s (%s, block private %v) resolving to %s: refused %q, want allowed = %v",
				tc.host, tc.pol.Mode, tc.pol.BlockPrivateIPs, tc.ip, reason, tc.allowed)
		}
	}
	if r := EvaluateEgress(open, "http://169.254.169.254/latest/meta-data/"); r.Allowed {
		t.Errorf("literal metadata address: %+v", r)
	}
}

// rebinding names resolve to the loopback address of the test server although the name is allowed.
func TestEgressClientChecksTheResolvedAddress(t *testing.T) {
	calls := 0
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls++
		if r.URL.Path == "/redirect" {
			http.Redirect(w, r, strings.Replace("http://"+r.Host, "127.0.0.1", "localhost", 1)+"/", http.StatusFound)
		}
	}))
	defer srv.Close()
	port := srv.URL[strings.LastIndex(srv.URL, ":"):]
	get := func(s *EgressStore, url string) error {
		resp, err := s.Client(5 * time.Second).Get(url)
		if err == nil {
			resp.Body.Close()
		}
		return err
	}
	denied := func(err error) bool { var d *EgressDenied; return errors.As(err, &d) }

	// "*" opens every host name but no internal address; localhost resolves to one.
	if err := get(NewEgressStore(nil, "*"), "http://localhost"+port); !denied(err) || calls != 0 {
		t.Errorf("name resolving to loopback: err = %v, calls = %d", err, calls)
	}
	if err := get(NewEgressStore(nil), srv.URL); !denied(err) || calls != 0 {
		t.Errorf("unlisted host: err = %v, calls = %d", err, calls)
	}
	if err := get(nil, srv.URL); !denied(err) || calls != 0 {
		t.Errorf("no store: err = %v, calls = %d", err, calls)
	}
	if err := get(NewEgressStore(nil, "127.0.0.1"), srv.URL); err != nil || calls != 1 {
		t.Errorf("allowed host: err = %v, calls = %d", err, calls)
	}
	// Every hop of a redirect is checked.
	if err := get(NewEgressStore(nil, "127.0.0.1"), srv.URL+"/redirect"); !denied(err) || calls != 2 {
		t.Errorf("redirect to an unlisted host: err = %v, calls = %d", err, calls)
	}
}

// Other processes that connect for a tenant get the decisions that Client and DialContext apply here.
func TestEgressCheckConnection(t *testing.T) {
	t.Setenv("ONTO_WEBHOOK_ALLOWED_HOSTS", "db.internal, erp.internal:5432")
	t.Setenv("ONTO_SOURCE_API_URL", "https://api.internal")
	s := EgressStoreFromEnv(nil)
	for _, tc := range []struct {
		org, protocol, host, ip string
		allowed                 bool
	}{
		{"acme", "tcp", "db.internal:3306", "", true},
		{"acme", "tcp", "DB.internal:3306", "10.1.2.3", true},
		{"acme", "tcp", "db.internal:3306", "169.254.169.254", false},
		{"acme", "tcp", "erp.internal:5432", "10.1.2.3", true},
		{"acme", "tcp", "erp.internal:22", "", false},
		{"acme", "http", "other.internal", "", false},
		{"acme", "https", "api.internal", "", false},
		{"default", "https", "api.internal", "10.1.2.3", true},
		{"acme", "ftp", "db.internal", "", false},
		{"acme", "tcp", "", "", false},
		// Not names of db.internal, although a URL with them leads there.
		{"acme", "tcp", "x@db.internal:3306", "", false},
		{"acme", "tcp", "db.internal#.example.com:3306", "", false},
		{"acme", "http", "db.internal/x", "", false},
	} {
		var ip netip.Addr
		if tc.ip != "" {
			ip = netip.MustParseAddr(tc.ip)
		}
		res, err := s.CheckConnection(tenant.WithOrg(context.Background(), tc.org), tc.protocol, tc.host, ip)
		if err != nil || res.Allowed != tc.allowed || !res.Allowed && res.Reason == "" {
			t.Errorf("%s, %s://%s at %q: %+v, %v; want allowed = %v", tc.org, tc.protocol, tc.host, tc.ip, res, err, tc.allowed)
		}
	}
	var none *EgressStore
	if res, err := none.CheckConnection(context.Background(), "tcp", "db.internal:3306", netip.Addr{}); err != nil || res.Allowed {
		t.Errorf("without a store: %+v, %v", res, err)
	}
}
