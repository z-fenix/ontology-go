package mcp

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/acme/ontology/internal/auth"
)

// tokenAuth accepts "Bearer good" and grants the configured scopes.
type tokenAuth struct{ scopes []string }

func (a tokenAuth) Authenticate(r *http.Request) (auth.Principal, error) {
	if r.Header.Get("Authorization") != "Bearer good" {
		return auth.Principal{}, errors.New("invalid token")
	}
	return auth.Principal{ID: "alice", Kind: auth.KindUser, Scopes: a.scopes}, nil
}

type rawOut struct {
	Status int
	Header http.Header
	Result map[string]any
	Error  *rpcError
}

// post sends one JSON-RPC request with valid transport headers plus hdr ("" deletes a header).
func post(t *testing.T, url, method string, params map[string]any, hdr map[string]string) rawOut {
	t.Helper()
	if params == nil {
		params = map[string]any{}
	}
	params["_meta"] = map[string]any{MetaProtocolVersion: ProtocolVersion, MetaClientInfo: map[string]any{"name": "test", "version": "1"},
		MetaClientCapabilities: map[string]any{}}
	body, _ := json.Marshal(map[string]any{"jsonrpc": "2.0", "id": 7, "method": method, "params": params})
	req, _ := http.NewRequest(http.MethodPost, url+"/mcp", bytes.NewReader(body))
	headers := map[string]string{"Content-Type": "application/json", "Accept": "application/json, text/event-stream",
		"MCP-Protocol-Version": ProtocolVersion, "Mcp-Method": method, "Authorization": "Bearer good"}
	if n, ok := params["name"].(string); ok {
		headers["Mcp-Name"] = n
	}
	if u, ok := params["uri"].(string); ok {
		headers["Mcp-Name"] = u
	}
	for k, v := range hdr {
		headers[k] = v
	}
	for k, v := range headers {
		if v != "" {
			req.Header.Set(k, v)
		}
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	var out struct {
		Result map[string]any `json:"result"`
		Error  *rpcError      `json:"error"`
	}
	_ = json.NewDecoder(resp.Body).Decode(&out)
	return rawOut{Status: resp.StatusCode, Header: resp.Header, Result: out.Result, Error: out.Error}
}

func oauthServer(t *testing.T, scopes []string, backend http.Handler) (*Server, string) {
	t.Helper()
	be := httptest.NewServer(backend)
	t.Cleanup(be.Close)
	s := &Server{
		Ontologies: fixedOnt{loadOntology(t)},
		Backend:    &Backend{QueryURL: be.URL, ActionURL: be.URL, Ontology: "mro"},
		Auth:       tokenAuth{scopes: scopes},
		OAuth: &OAuthConfig{
			Resource:             "https://mcp.example.com/mcp",
			AuthorizationServers: []string{"https://idp.example.com/realms/ontology"},
			ScopesSupported:      []string{"ontology.read"},
			ReadScopes:           []string{"ontology.read"},
			WriteScopes:          []string{"ontology.write"},
			ResourceName:         "Ontology MCP",
		},
		ConfirmSecret: []byte("0123456789abcdef0123456789abcdef"),
	}
	srv := httptest.NewServer(s.Routes())
	t.Cleanup(srv.Close)
	return s, srv.URL
}

func TestProtectedResourceMetadata(t *testing.T) {
	_, url := oauthServer(t, nil, (&fakeBackend{}).handler())
	for _, path := range []string{wellKnownPrefix + "/mcp", wellKnownPrefix} {
		resp, err := http.Get(url + path)
		if err != nil {
			t.Fatal(err)
		}
		var md map[string]any
		_ = json.NewDecoder(resp.Body).Decode(&md)
		resp.Body.Close()
		if resp.StatusCode != 200 || md["resource"] != "https://mcp.example.com/mcp" || resp.Header.Get("Access-Control-Allow-Origin") != "*" {
			t.Fatalf("%s: %d %v", path, resp.StatusCode, md)
		}
		if as := md["authorization_servers"].([]any); len(as) != 1 || as[0] != "https://idp.example.com/realms/ontology" {
			t.Errorf("authorization_servers = %v", as)
		}
		if bm := md["bearer_methods_supported"].([]any); len(bm) != 1 || bm[0] != "header" {
			t.Errorf("bearer_methods_supported = %v", bm)
		}
	}
	// Without OAuth configured there is no metadata.
	plain := httptest.NewServer((&Server{}).Routes())
	defer plain.Close()
	resp, _ := http.Get(plain.URL + wellKnownPrefix)
	resp.Body.Close()
	if resp.StatusCode != http.StatusNotFound {
		t.Errorf("without OAuth: %d", resp.StatusCode)
	}
}

func TestUnauthorizedChallenge(t *testing.T) {
	_, url := oauthServer(t, []string{"ontology.read"}, (&fakeBackend{}).handler())
	out := post(t, url, "tools/list", nil, map[string]string{"Authorization": ""})
	ch := out.Header.Get("WWW-Authenticate")
	if out.Status != 401 || !strings.Contains(ch, `resource_metadata="https://mcp.example.com/.well-known/oauth-protected-resource/mcp"`) ||
		!strings.Contains(ch, `scope="ontology.read"`) || strings.Contains(ch, "invalid_token") {
		t.Errorf("no token: %d %q", out.Status, ch)
	}
	out = post(t, url, "tools/list", nil, map[string]string{"Authorization": "Bearer expired"})
	if ch := out.Header.Get("WWW-Authenticate"); out.Status != 401 || !strings.Contains(ch, `error="invalid_token"`) {
		t.Errorf("bad token: %d %q", out.Status, ch)
	}
	// server/discover needs no token.
	if out := post(t, url, "server/discover", nil, map[string]string{"Authorization": ""}); out.Status != 200 {
		t.Errorf("discover: %d", out.Status)
	}
}

func TestScopes(t *testing.T) {
	_, readOnly := oauthServer(t, []string{"ontology.read"}, (&fakeBackend{}).handler())
	if out := post(t, readOnly, "tools/list", nil, nil); out.Status != 200 {
		t.Fatalf("tools/list with read scope: %d %+v", out.Status, out.Error)
	}
	if out := post(t, readOnly, "tools/call", map[string]any{"name": ToolValidate,
		"arguments": map[string]any{"action": "assignWorkOrder", "parameters": map[string]any{}}}, nil); out.Status != 200 {
		t.Errorf("action_validate needs only the read scope: %d", out.Status)
	}
	out := post(t, readOnly, "tools/call", map[string]any{"name": "action_assignWorkOrder", "arguments": map[string]any{}}, nil)
	ch := out.Header.Get("WWW-Authenticate")
	if out.Status != 403 || !strings.Contains(ch, `error="insufficient_scope"`) || !strings.Contains(ch, `scope="ontology.read ontology.write"`) ||
		!strings.Contains(ch, "resource_metadata=") {
		t.Errorf("action without write scope: %d %q", out.Status, ch)
	}
	_, none := oauthServer(t, nil, (&fakeBackend{}).handler())
	if out := post(t, none, "tools/list", nil, nil); out.Status != 403 {
		t.Errorf("no scopes: %d", out.Status)
	}
}

func TestResources(t *testing.T) {
	_, url := oauthServer(t, []string{"ontology.read"}, (&fakeBackend{}).handler())
	out := post(t, url, "resources/list", nil, nil)
	if out.Status != 200 || out.Error != nil {
		t.Fatalf("resources/list: %d %+v", out.Status, out.Error)
	}
	res := out.Result["resources"].([]any)
	if len(res) != 5 || res[0].(map[string]any)["uri"] != "ontology://mro/schema" {
		t.Errorf("resources = %v", res)
	}
	tpl := post(t, url, "resources/templates/list", nil, nil).Result["resourceTemplates"].([]any)
	if tpl[0].(map[string]any)["uriTemplate"] != "ontology://mro/objects/{objectType}/{pk}" {
		t.Errorf("templates = %v", tpl)
	}

	read := func(uri string) rawOut { return post(t, url, "resources/read", map[string]any{"uri": uri}, nil) }
	if out := read("ontology://mro/schema"); out.Error != nil || !strings.Contains(out.Result["contents"].([]any)[0].(map[string]any)["text"].(string), "WorkOrder") {
		t.Errorf("schema = %+v", out)
	}
	if out := read("ontology://mro/object-types/Aircraft"); out.Error != nil ||
		out.Result["contents"].([]any)[0].(map[string]any)["mimeType"] != "application/json" {
		t.Errorf("object type = %+v", out)
	}
	obj := read("ontology://mro/objects/WorkOrder/WO-1")
	if obj.Error != nil || obj.Result["cacheScope"] != "private" || !strings.Contains(obj.Result["contents"].([]any)[0].(map[string]any)["text"].(string), `"WO-1"`) {
		t.Errorf("object = %+v", obj)
	}
	for _, uri := range []string{"ontology://mro/objects/WorkOrder/WO-404", "ontology://mro/objects/Nope/1", "ontology://other/schema", "file:///etc/passwd"} {
		if out := read(uri); out.Error == nil || out.Error.Code != CodeInvalidParams {
			t.Errorf("%s: %+v", uri, out)
		}
	}
	// Mcp-Name must carry the URI.
	if out := post(t, url, "resources/read", map[string]any{"uri": "ontology://mro/schema"}, map[string]string{"Mcp-Name": "x"}); out.Error == nil || out.Error.Code != CodeHeaderMismatch {
		t.Errorf("Mcp-Name mismatch: %+v", out)
	}
}

// versionedBackend serves WO-1 with a version the test can bump.
type versionedBackend struct {
	version atomic.Int64
	gone    atomic.Bool
}

func (b *versionedBackend) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Content-Type", "application/json")
	if b.gone.Load() || !strings.HasSuffix(r.URL.Path, "/objects/WorkOrder/WO-1") {
		w.WriteHeader(http.StatusNotFound)
		_, _ = w.Write([]byte(`{"errorCode":"OBJECT_NOT_FOUND","message":"not found"}`))
		return
	}
	_ = json.NewEncoder(w).Encode(map[string]any{"type": "WorkOrder", "pk": "WO-1", "version": b.version.Load()})
}

func TestSubscriptionsListen(t *testing.T) {
	be := &versionedBackend{}
	be.version.Store(1)
	s, url := oauthServer(t, []string{"ontology.read"}, be)
	s.Listen = ListenConfig{PollInterval: 20 * time.Millisecond, KeepAlive: time.Hour, MaxDuration: 600 * time.Millisecond}

	params := map[string]any{"_meta": map[string]any{MetaProtocolVersion: ProtocolVersion}, "notifications": map[string]any{
		"toolsListChanged":      true,
		"promptsListChanged":    true,
		"resourceSubscriptions": []string{"ontology://mro/objects/WorkOrder/WO-1", "ontology://mro/nope", "ontology://mro/objects/WorkOrder/WO-1"},
	}}
	body, _ := json.Marshal(map[string]any{"jsonrpc": "2.0", "id": 4, "method": "subscriptions/listen", "params": params})
	req, _ := http.NewRequest(http.MethodPost, url+"/mcp", bytes.NewReader(body))
	for k, v := range map[string]string{"Content-Type": "application/json", "Accept": "application/json, text/event-stream",
		"MCP-Protocol-Version": ProtocolVersion, "Mcp-Method": "subscriptions/listen", "Authorization": "Bearer good"} {
		req.Header.Set(k, v)
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != 200 || !strings.HasPrefix(resp.Header.Get("Content-Type"), "text/event-stream") || resp.Header.Get("X-Accel-Buffering") != "no" {
		t.Fatalf("listen: %d %v", resp.StatusCode, resp.Header)
	}

	var mu sync.Mutex
	var msgs []map[string]any
	done := make(chan struct{})
	go func() {
		defer close(done)
		sc := bufio.NewScanner(resp.Body)
		for sc.Scan() {
			line := sc.Text()
			if data, ok := strings.CutPrefix(line, "data: "); ok {
				var m map[string]any
				if json.Unmarshal([]byte(data), &m) == nil {
					mu.Lock()
					msgs = append(msgs, m)
					mu.Unlock()
				}
			}
		}
	}()
	time.Sleep(100 * time.Millisecond)
	be.version.Store(2) // the watched object changes
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("the stream did not end at MaxDuration")
	}

	mu.Lock()
	defer mu.Unlock()
	if len(msgs) < 3 {
		t.Fatalf("messages = %v", msgs)
	}
	ack := msgs[0]
	if ack["method"] != "notifications/subscriptions/acknowledged" {
		t.Fatalf("first message = %v", ack)
	}
	ap := ack["params"].(map[string]any)
	if ap["_meta"].(map[string]any)[MetaSubscriptionID] != float64(4) {
		t.Errorf("subscription id = %v", ap["_meta"])
	}
	n := ap["notifications"].(map[string]any)
	if n["toolsListChanged"] != true || n["promptsListChanged"] != nil {
		t.Errorf("acknowledged filter = %v (prompts are not offered)", n)
	}
	if subs := n["resourceSubscriptions"].([]any); len(subs) != 1 {
		t.Errorf("invalid and duplicate URIs must be dropped: %v", subs)
	}
	updated := 0
	for _, m := range msgs[1:] {
		if m["method"] == "notifications/resources/updated" && m["params"].(map[string]any)["uri"] == "ontology://mro/objects/WorkOrder/WO-1" {
			updated++
		}
	}
	if updated != 1 {
		t.Errorf("resources/updated sent %d times, want 1: %v", updated, msgs)
	}
	last := msgs[len(msgs)-1]
	if last["id"] != float64(4) || last["result"].(map[string]any)["resultType"] != "complete" {
		t.Errorf("the stream must end with a graceful completion: %v", last)
	}
}

func TestTokenExchange(t *testing.T) {
	var calls atomic.Int32
	idp := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		_ = r.ParseForm()
		user, pass, _ := r.BasicAuth()
		if user != "mcp-server" || pass != "s3cret" || r.Form.Get("grant_type") != grantTokenExchange ||
			r.Form.Get("subject_token_type") != tokenTypeAccess || r.Form.Get("audience") != "ontology-api" {
			w.WriteHeader(http.StatusBadRequest)
			_, _ = w.Write([]byte(`{"error":"invalid_request"}`))
			return
		}
		if r.Form.Get("subject_token") == "revoked" {
			w.WriteHeader(http.StatusBadRequest)
			_, _ = w.Write([]byte(`{"error":"invalid_grant","error_description":"subject token revoked"}`))
			return
		}
		_, _ = w.Write([]byte(`{"access_token":"backend-` + r.Form.Get("subject_token") + `","issued_token_type":"` + tokenTypeAccess +
			`","token_type":"Bearer","expires_in":300}`))
	}))
	defer idp.Close()
	var seen atomic.Value
	backend := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		seen.Store(r.Header.Get("Authorization"))
		_, _ = w.Write([]byte(`{"type":"WorkOrder","pk":"WO-1"}`))
	}))
	defer backend.Close()

	x := &TokenExchange{TokenURL: idp.URL, ClientID: "mcp-server", ClientSecret: "s3cret", Audience: "ontology-api"}
	b := &Backend{QueryURL: backend.URL, ActionURL: backend.URL, Ontology: "mro", Exchange: x}
	h := http.Header{"Authorization": []string{"Bearer user-token"}}
	for i := 0; i < 3; i++ {
		if _, err := b.GetObject(context.Background(), h, "WorkOrder", "WO-1"); err != nil {
			t.Fatal(err)
		}
	}
	if got := seen.Load(); got != "Bearer backend-user-token" {
		t.Errorf("backend saw %v, want the exchanged token (never the caller's)", got)
	}
	if calls.Load() != 1 {
		t.Errorf("token endpoint called %d times, want 1 (cached)", calls.Load())
	}
	_, err := b.GetObject(context.Background(), http.Header{"Authorization": []string{"Bearer revoked"}}, "WorkOrder", "WO-1")
	var be *BackendError
	if !errors.As(err, &be) || be.Code != "TOKEN_EXCHANGE_FAILED" || !strings.Contains(be.Message, "invalid_grant") {
		t.Errorf("revoked subject: %v", err)
	}
}

func TestResourceURIs(t *testing.T) {
	c, err := CanonicalResource("HTTPS://MCP.Example.com/mcp/")
	if err != nil || c != "https://mcp.example.com/mcp" {
		t.Errorf("canonical = %q, %v", c, err)
	}
	for _, bad := range []string{"mcp.example.com", "https://h/x#frag", "https://h/x?q=1"} {
		if _, err := CanonicalResource(bad); err == nil {
			t.Errorf("%q must be rejected", bad)
		}
	}
	aud := ResourceAudiences("https://MCP.example.com/mcp")
	if len(aud) != 3 || aud[1] != "https://mcp.example.com/mcp" || aud[2] != "https://mcp.example.com/mcp/" {
		t.Errorf("audiences = %v", aud)
	}
	cfg := &OAuthConfig{Resource: "https://h.example.com"}
	if cfg.MetadataURL() != "https://h.example.com/.well-known/oauth-protected-resource" {
		t.Errorf("root metadata URL = %s", cfg.MetadataURL())
	}
	if ch := cfg.Challenge("invalid_token", `bad "quote"`, []string{"a", "b"}); !strings.Contains(ch, `error_description="bad quote"`) || !strings.Contains(ch, `scope="a b"`) {
		t.Errorf("challenge = %s", ch)
	}
}

type limitedAuth []string

func (l limitedAuth) Authenticate(*http.Request) (auth.Principal, error) {
	return auth.Principal{ID: "alice", Kind: auth.KindUser, Scopes: []string{"ontology.read"}, AllowedOntologies: l}, nil
}

func TestTokensOfOtherOntologiesAreRefused(t *testing.T) {
	s, url := oauthServer(t, nil, (&fakeBackend{}).handler())
	for ont, want := range map[string]int{"mro": http.StatusOK, "supply_chain": http.StatusForbidden} {
		s.Auth = limitedAuth{ont}
		if out := post(t, url, "tools/list", nil, nil); out.Status != want {
			t.Errorf("token limited to %s: %d, want %d", ont, out.Status, want)
		}
	}
}
