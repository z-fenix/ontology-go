package mcp

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"time"

	"github.com/acme/ontology/internal/auth"
	"github.com/acme/ontology/internal/omsclient"
	"github.com/acme/ontology/internal/platform/apperr"
	"github.com/acme/ontology/internal/spec"
)

// OntologySource returns the active compiled ontology (satisfied by *omsclient.Cache and *omsclient.Registry).
type OntologySource interface {
	Active(ctx context.Context) (*spec.CompiledOntology, error)
}

// Server is an MCP endpoint over Streamable HTTP supporting both stateless 2026-07-28 and
// initialize-handshake revisions 2024-11-05, 2025-03-26, and 2025-11-25 via HMAC Mcp-Session-Id.
type Server struct {
	Ontologies OntologySource
	Backend    *Backend
	// BackendFor optionally returns a per-ontology Backend when serving /api/v1/ontologies/{ont}/mcp.
	// When unset, Backend is shallow-copied with Ontology set to ont.APIName.
	BackendFor func(ontology string) *Backend
	// Auth identifies the caller; the backends re-verify the forwarded credentials.
	Auth auth.Authenticator
	// AllowedOrigins lists browser origins that may call the endpoint; requests without an
	// Origin header (non-browser clients) are always accepted. Spec: Origin MUST be validated.
	AllowedOrigins []string
	// ConfirmSecret signs pending human confirmations and stateless Mcp-Session-Id tokens (16+ bytes).
	ConfirmSecret []byte
	// SessionTTL bounds stateless Mcp-Session-Id validity (defaults to DefaultSessionTTL = 12h).
	SessionTTL    time.Duration
	Name, Version string
	Now           func() time.Time
	// OAuth, when set, publishes Protected Resource Metadata (RFC 9728), answers 401 with a
	// resource_metadata challenge and enforces the configured scopes.
	OAuth *OAuthConfig
	// Listen tunes subscriptions/listen streams.
	Listen ListenConfig
	// Subscriptions persists resource subscriptions and session revocations in PostgreSQL
	// when configured, allowing horizontal scaling without sticky sessions. When nil, the
	// server falls back to in-process subscription storage (for unit tests without a DB).
	Subscriptions SubscriptionStore

	sessionMu       sync.Mutex
	ephemeralKey    []byte
	revokedSessions map[string]int64
	subs            *subscriptionManager
}

func (s *Server) now() time.Time {
	if s.Now != nil {
		return s.Now()
	}
	return time.Now()
}

func (s *Server) backendFor(ont *spec.CompiledOntology) *Backend {
	if ont != nil && ont.APIName != "" {
		if s.BackendFor != nil {
			if b := s.BackendFor(ont.APIName); b != nil {
				return b
			}
		}
		if s.Backend != nil && s.Backend.Ontology != ont.APIName {
			cp := *s.Backend
			cp.Ontology = ont.APIName
			return &cp
		}
	}
	return s.Backend
}

// Routes mounts the default MCP endpoint at /mcp and per-ontology endpoints at /api/v1/ontologies/{ont}/mcp.
func (s *Server) Routes() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("/healthz", func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusOK) })
	mux.HandleFunc("/mcp", s.serve)
	mux.HandleFunc("/api/v1/ontologies/{ont}/mcp", func(w http.ResponseWriter, r *http.Request) {
		ont := strings.TrimSpace(r.PathValue("ont"))
		if ont != "" {
			r = r.WithContext(omsclient.WithOntology(r.Context(), ont))
		}
		s.serve(w, r)
	})
	// RFC 9728: at the root and with the resource path inserted (/.well-known/oauth-protected-resource/mcp).
	mux.HandleFunc(wellKnownPrefix, s.serveMetadata)
	mux.HandleFunc(wellKnownPrefix+"/", s.serveMetadata)
	return mux
}

func writeRPC(w http.ResponseWriter, status int, resp rpcResponse) {
	resp.JSONRPC = "2.0"
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(resp)
}

func rpcErr(w http.ResponseWriter, status int, id json.RawMessage, code int, msg string, data any) {
	writeRPC(w, status, rpcResponse{ID: id, Error: &rpcError{Code: code, Message: msg, Data: data}})
}

func (s *Server) originAllowed(origin string) bool {
	if origin == "" {
		return true
	}
	u, err := url.Parse(origin)
	if err != nil || u.Host == "" {
		return false
	}
	for _, o := range s.AllowedOrigins {
		if strings.EqualFold(strings.TrimRight(o, "/"), strings.TrimRight(origin, "/")) {
			return true
		}
	}
	return false
}

func (s *Server) authenticateRequest(w http.ResponseWriter, r *http.Request, id json.RawMessage) (auth.Principal, bool) {
	p, err := s.Auth.Authenticate(r)
	if ae := apperr.As(err); err != nil && ae.HTTPStatus == http.StatusForbidden { // signed in, but the token does not cover this
		rpcErr(w, ae.HTTPStatus, id, CodeInvalidRequest, ae.Message, nil)
		return auth.Principal{}, false
	}
	if err != nil {
		if s.OAuth != nil {
			code := ""
			if r.Header.Get("Authorization") != "" {
				code = "invalid_token" // RFC 6750: a token was sent but is not valid here
			}
			w.Header().Set("WWW-Authenticate", s.OAuth.Challenge(code, "", s.OAuth.ReadScopes))
		} else {
			w.Header().Set("WWW-Authenticate", `Bearer realm="ontology-mcp"`)
		}
		rpcErr(w, http.StatusUnauthorized, id, CodeInvalidRequest, "authentication required", nil)
		return auth.Principal{}, false
	}
	return p, true
}

func (s *Server) serveDeleteSession(w http.ResponseWriter, r *http.Request) {
	p, ok := s.authenticateRequest(w, r, nil)
	if !ok {
		return
	}
	token := strings.TrimSpace(r.Header.Get(SessionHeader))
	if token == "" {
		rpcErr(w, http.StatusBadRequest, nil, CodeInvalidRequest, SessionHeader+" header is required to close a session", nil)
		return
	}
	st, err := s.verifySessionTokenWithContext(r.Context(), token, p, s.now())
	if errors.Is(err, errSessionCallerInvalid) {
		rpcErr(w, http.StatusForbidden, nil, CodeInvalidRequest, err.Error(), nil)
		return
	}
	if err != nil {
		rpcErr(w, http.StatusNotFound, nil, CodeInvalidRequest, err.Error(), nil)
		return
	}
	s.revokeSessionCrossReplica(r.Context(), p, st.Nonce, st.Expires, s.now())
	w.WriteHeader(http.StatusNoContent)
}

func (s *Server) serve(w http.ResponseWriter, r *http.Request) {
	if !s.originAllowed(r.Header.Get("Origin")) {
		rpcErr(w, http.StatusForbidden, nil, CodeInvalidRequest, "origin not allowed", nil)
		return
	}
	if r.Method == http.MethodGet {
		s.serveGetStream(w, r)
		return
	}
	if r.Method == http.MethodDelete {
		s.serveDeleteSession(w, r)
		return
	}
	if r.Method != http.MethodPost {
		// Streamable HTTP accepts GET (SSE notifications), POST (JSON-RPC) and DELETE (close Mcp-Session-Id).
		w.Header().Set("Allow", "GET, POST, DELETE")
		w.WriteHeader(http.StatusMethodNotAllowed)
		return
	}
	var buf bytes.Buffer
	if _, err := buf.ReadFrom(http.MaxBytesReader(w, r.Body, 1<<20)); err != nil {
		rpcErr(w, http.StatusBadRequest, nil, CodeParseError, "cannot read body", nil)
		return
	}
	var req rpcRequest
	dec := json.NewDecoder(&buf)
	dec.UseNumber()
	if err := dec.Decode(&req); err != nil {
		rpcErr(w, http.StatusBadRequest, nil, CodeParseError, "invalid JSON", nil)
		return
	}
	if req.JSONRPC != "2.0" || req.Method == "" {
		rpcErr(w, http.StatusBadRequest, req.ID, CodeInvalidRequest, "not a JSON-RPC 2.0 request", nil)
		return
	}
	if req.isNotification() {
		if sid := strings.TrimSpace(r.Header.Get(SessionHeader)); sid != "" {
			if _, err := s.parseSessionToken(sid, s.now()); err != nil {
				rpcErr(w, http.StatusNotFound, nil, CodeInvalidRequest, err.Error(), nil)
				return
			}
		}
		w.WriteHeader(http.StatusAccepted)
		return
	}
	var bp baseParams
	if len(req.Params) > 0 {
		d := json.NewDecoder(bytes.NewReader(req.Params))
		d.UseNumber()
		if err := d.Decode(&bp); err != nil {
			rpcErr(w, http.StatusBadRequest, req.ID, CodeInvalidParams, "params must be an object", nil)
			return
		}
	}

	// initialize establishes a stateless HMAC-signed Mcp-Session-Id for standard MCP revisions
	// (2024-11-05, 2025-03-26, 2025-11-25) and also accepts 2026-07-28 clients that initialize.
	if req.Method == "initialize" {
		s.handleInitialize(w, r, &req, &bp)
		return
	}

	if req.Method == "server/discover" {
		if status, code, msg, data := s.checkHeaders(r, &req, &bp); code != 0 {
			rpcErr(w, status, req.ID, code, msg, data)
			return
		}
		s.reply(w, req.ID, s.discover())
		return
	}

	rawSessionID := strings.TrimSpace(r.Header.Get(SessionHeader))
	hdrVersion := strings.TrimSpace(r.Header.Get("MCP-Protocol-Version"))
	metaVersion := ""
	if bp.Meta != nil {
		metaVersion = strings.TrimSpace(bp.Meta.ProtocolVersion)
	}

	// Enforce header/body version consistency whenever both are provided.
	if hdrVersion != "" && metaVersion != "" && hdrVersion != metaVersion {
		rpcErr(w, http.StatusBadRequest, req.ID, CodeHeaderMismatch,
			fmt.Sprintf("Header mismatch: MCP-Protocol-Version header %q does not match body %q", hdrVersion, metaVersion), nil)
		return
	}

	// Determine whether this call uses an initialized handshake session or stateless 2026-07-28 headers.
	useSessionMode := rawSessionID != "" || isHandshakeProtocolVersion(hdrVersion)
	var (
		p              auth.Principal
		negotiatedVer  string
		clientCaps     map[string]json.RawMessage
		sessionNonce   string
		sessionExpires int64
	)

	if useSessionMode {
		if rawSessionID == "" {
			rpcErr(w, http.StatusBadRequest, req.ID, CodeInvalidRequest,
				SessionHeader+" header from initialize handshake is required for protocol version "+hdrVersion, nil)
			return
		}
		var ok bool
		p, ok = s.authenticateRequest(w, r, req.ID)
		if !ok {
			return
		}
		sess, err := s.verifySessionTokenWithContext(r.Context(), rawSessionID, p, s.now())
		if errors.Is(err, errSessionCallerInvalid) {
			rpcErr(w, http.StatusForbidden, req.ID, CodeInvalidRequest, err.Error(), nil)
			return
		}
		if err != nil {
			rpcErr(w, http.StatusNotFound, req.ID, CodeInvalidRequest, err.Error(), nil)
			return
		}
		if hdrVersion != "" && hdrVersion != sess.Version {
			rpcErr(w, http.StatusBadRequest, req.ID, CodeHeaderMismatch,
				fmt.Sprintf("Header mismatch: MCP-Protocol-Version header %q does not match session version %q", hdrVersion, sess.Version), nil)
			return
		}
		negotiatedVer = sess.Version
		clientCaps = mergeClientCapabilities(sess.Capabilities, bp.Meta)
		sessionNonce = sess.Nonce
		sessionExpires = sess.Expires
		w.Header().Set(SessionHeader, rawSessionID)
		w.Header().Set("MCP-Protocol-Version", negotiatedVer)
	} else {
		if status, code, msg, data := s.checkHeaders(r, &req, &bp); code != 0 {
			rpcErr(w, status, req.ID, code, msg, data)
			return
		}
		var ok bool
		p, ok = s.authenticateRequest(w, r, req.ID)
		if !ok {
			return
		}
		negotiatedVer = ProtocolVersion
		if bp.Meta != nil {
			clientCaps = bp.Meta.ClientCapabilities
		}
	}

	if need := s.requiredScopes(req.Method, bp.Name); len(need) > 0 && !auth.HasScopes(p, need) {
		w.Header().Set("WWW-Authenticate", s.OAuth.Challenge("insufficient_scope", "this request needs more scopes", need))
		rpcErr(w, http.StatusForbidden, req.ID, CodeInvalidRequest, "insufficient scope", map[string]any{"requiredScopes": need})
		return
	}

	if req.Method == "ping" {
		s.replyForVersion(w, req.ID, negotiatedVer, map[string]any{})
		return
	}

	ont, err := s.Ontologies.Active(r.Context())
	if err != nil {
		rpcErr(w, http.StatusServiceUnavailable, req.ID, CodeInternal, "ontology unavailable", nil)
		return
	}
	if !p.MayUseOntology(ont.APIName) {
		rpcErr(w, http.StatusForbidden, req.ID, CodeInvalidRequest, apperr.As(auth.OntologyNotAllowed(ont.APIName)).Message, nil)
		return
	}
	switch req.Method {
	case "resources/list":
		s.replyForVersion(w, req.ID, negotiatedVer, s.listResources(ont))
		return
	case "resources/templates/list":
		s.replyForVersion(w, req.ID, negotiatedVer, s.listResourceTemplates(ont))
		return
	case "resources/read":
		res, perr := s.readResource(r.Context(), r.Header, ont, bp.URI)
		if perr != nil {
			rpcErr(w, http.StatusOK, req.ID, perr.Code, perr.Message, perr.Data)
			return
		}
		s.replyForVersion(w, req.ID, negotiatedVer, res)
		return
	case "resources/subscribe":
		s.handleResourcesSubscribe(w, r, &req, &bp, ont, p, negotiatedVer, sessionNonce, sessionExpires)
		return
	case "resources/unsubscribe":
		s.handleResourcesUnsubscribe(w, r, &req, &bp, ont, p, negotiatedVer, sessionNonce)
		return
	case "prompts/list":
		s.replyForVersion(w, req.ID, negotiatedVer, s.listPrompts(ont))
		return
	case "prompts/get":
		var gp struct {
			Name      string         `json:"name"`
			Arguments map[string]any `json:"arguments"`
		}
		if len(req.Params) > 0 {
			d := json.NewDecoder(bytes.NewReader(req.Params))
			d.UseNumber()
			if err := d.Decode(&gp); err != nil {
				rpcErr(w, http.StatusBadRequest, req.ID, CodeInvalidParams, "prompts/get params must be an object", nil)
				return
			}
		}
		if gp.Name == "" {
			rpcErr(w, http.StatusBadRequest, req.ID, CodeInvalidParams, "prompts/get needs a name", nil)
			return
		}
		res, perr := s.getPrompt(r.Context(), r.Header, ont, gp.Name, gp.Arguments)
		if perr != nil {
			rpcErr(w, http.StatusOK, req.ID, perr.Code, perr.Message, perr.Data)
			return
		}
		s.replyForVersion(w, req.ID, negotiatedVer, res)
		return
	case "subscriptions/listen":
		sessKey, _ := s.sessionSubscriptionKey(ont, p, sessionNonce)
		s.listenWithSession(w, r, req.ID, req.Params, ont, p, sessKey)
		return
	}
	switch req.Method {
	case "tools/list":
		s.replyForVersion(w, req.ID, negotiatedVer, map[string]any{"resultType": "complete", "tools": BuildTools(ont),
			"ttlMs": 60000, "cacheScope": "private"})
	case "tools/call":
		var cp struct {
			Name           string                     `json:"name"`
			Arguments      map[string]any             `json:"arguments"`
			InputResponses map[string]json.RawMessage `json:"inputResponses"`
			RequestState   string                     `json:"requestState"`
		}
		d := json.NewDecoder(bytes.NewReader(req.Params))
		d.UseNumber()
		if err := d.Decode(&cp); err != nil || cp.Name == "" {
			rpcErr(w, http.StatusBadRequest, req.ID, CodeInvalidParams, "tools/call needs a name", nil)
			return
		}
		if cp.Arguments == nil {
			cp.Arguments = map[string]any{}
		}
		res, perr := s.callTool(r, ont, p, cp.Name, cp.Arguments, cp.InputResponses, cp.RequestState, clientCaps)
		if perr != nil {
			rpcErr(w, http.StatusOK, req.ID, perr.Code, perr.Message, perr.Data)
			return
		}
		s.replyForVersion(w, req.ID, negotiatedVer, res)
	default:
		rpcErr(w, http.StatusNotFound, req.ID, CodeMethodNotFound, "method not found: "+req.Method, nil)
	}
}

func mergeClientCapabilities(sessionCaps map[string]json.RawMessage, meta *requestMeta) map[string]json.RawMessage {
	if len(sessionCaps) == 0 && (meta == nil || len(meta.ClientCapabilities) == 0) {
		return nil
	}
	merged := make(map[string]json.RawMessage, len(sessionCaps))
	for k, v := range sessionCaps {
		merged[k] = v
	}
	if meta != nil {
		for k, v := range meta.ClientCapabilities {
			merged[k] = v
		}
	}
	return merged
}

func (s *Server) handleInitialize(w http.ResponseWriter, r *http.Request, req *rpcRequest, bp *baseParams) {
	var initParams struct {
		ProtocolVersion string                     `json:"protocolVersion"`
		Capabilities    map[string]json.RawMessage `json:"capabilities"`
		ClientInfo      map[string]any             `json:"clientInfo"`
	}
	if len(req.Params) > 0 {
		d := json.NewDecoder(bytes.NewReader(req.Params))
		d.UseNumber()
		if err := d.Decode(&initParams); err != nil {
			rpcErr(w, http.StatusBadRequest, req.ID, CodeInvalidParams, "invalid initialize params", nil)
			return
		}
	}
	requested := strings.TrimSpace(initParams.ProtocolVersion)
	hdrVer := strings.TrimSpace(r.Header.Get("MCP-Protocol-Version"))
	if requested == "" && bp.Meta != nil {
		requested = strings.TrimSpace(bp.Meta.ProtocolVersion)
	}
	if requested == "" {
		requested = hdrVer
	}
	if requested == "" {
		rpcErr(w, http.StatusBadRequest, req.ID, CodeInvalidParams, "params.protocolVersion is required for initialize", nil)
		return
	}
	if hdrVer != "" && hdrVer != requested {
		rpcErr(w, http.StatusBadRequest, req.ID, CodeHeaderMismatch,
			fmt.Sprintf("Header mismatch: MCP-Protocol-Version header %q does not match initialize protocolVersion %q", hdrVer, requested), nil)
		return
	}
	if !IsSupportedProtocolVersion(requested) {
		rpcErr(w, http.StatusBadRequest, req.ID, CodeUnsupportedProtocolVersion, "Unsupported protocol version",
			map[string]any{"supported": SupportedProtocolVersions, "requested": requested})
		return
	}
	p, ok := s.authenticateRequest(w, r, req.ID)
	if !ok {
		return
	}
	if need := s.requiredScopes(req.Method, ""); len(need) > 0 && !auth.HasScopes(p, need) {
		w.Header().Set("WWW-Authenticate", s.OAuth.Challenge("insufficient_scope", "this request needs more scopes", need))
		rpcErr(w, http.StatusForbidden, req.ID, CodeInvalidRequest, "insufficient scope", map[string]any{"requiredScopes": need})
		return
	}
	ont, err := s.Ontologies.Active(r.Context())
	if err != nil {
		rpcErr(w, http.StatusServiceUnavailable, req.ID, CodeInternal, "ontology unavailable", nil)
		return
	}
	if !p.MayUseOntology(ont.APIName) {
		rpcErr(w, http.StatusForbidden, req.ID, CodeInvalidRequest, apperr.As(auth.OntologyNotAllowed(ont.APIName)).Message, nil)
		return
	}
	caps := mergeClientCapabilities(initParams.Capabilities, bp.Meta)
	sessionID := s.issueSessionToken(requested, caps, p, s.now())
	w.Header().Set(SessionHeader, sessionID)
	w.Header().Set("MCP-Protocol-Version", requested)
	result := map[string]any{
		"protocolVersion": requested,
		"capabilities": map[string]any{
			"tools":     map[string]any{"listChanged": true},
			"resources": map[string]any{"listChanged": true, "subscribe": true},
			"prompts":   map[string]any{"listChanged": true},
		},
		"serverInfo":   s.serverInfo(),
		"instructions": s.instructions(),
	}
	writeRPC(w, http.StatusOK, rpcResponse{ID: req.ID, Result: result})
}

// checkHeaders enforces the request metadata rules of the stateless 2026-07-28 Streamable HTTP transport.
func (s *Server) checkHeaders(r *http.Request, req *rpcRequest, bp *baseParams) (int, int, string, any) {
	mismatch := func(format string, args ...any) (int, int, string, any) {
		return http.StatusBadRequest, CodeHeaderMismatch, "Header mismatch: " + fmt.Sprintf(format, args...), nil
	}
	hv := r.Header.Get("MCP-Protocol-Version")
	if hv == "" {
		return mismatch("MCP-Protocol-Version header is required")
	}
	if bp.Meta == nil || bp.Meta.ProtocolVersion == "" {
		return http.StatusBadRequest, CodeInvalidParams, "params._meta." + MetaProtocolVersion + " is required", nil
	}
	if hv != bp.Meta.ProtocolVersion {
		return mismatch("MCP-Protocol-Version header %q does not match body %q", hv, bp.Meta.ProtocolVersion)
	}
	if hv != ProtocolVersion {
		return http.StatusBadRequest, CodeUnsupportedProtocolVersion, "Unsupported protocol version",
			map[string]any{"supported": SupportedProtocolVersions, "requested": hv}
	}
	if m := r.Header.Get("Mcp-Method"); m != req.Method {
		return mismatch("Mcp-Method header %q does not match method %q", m, req.Method)
	}
	switch req.Method {
	case "tools/call", "resources/read", "resources/subscribe", "resources/unsubscribe", "prompts/get":
		want := bp.Name
		if req.Method == "resources/read" || req.Method == "resources/subscribe" || req.Method == "resources/unsubscribe" {
			want = bp.URI
		}
		got, ok := decodeHeaderValue(r.Header.Get("Mcp-Name"))
		if !ok || got != want {
			return mismatch("Mcp-Name header does not match %q", want)
		}
	}
	return 0, 0, "", nil
}

func (s *Server) serverInfo() map[string]any {
	name, ver := s.Name, s.Version
	if name == "" {
		name = "ontology-mcp"
	}
	if ver == "" {
		ver = "dev"
	}
	return map[string]any{"name": name, "version": ver}
}

func (s *Server) instructions() string {
	return "Read business objects and run governed actions of the ontology. Call ontology_describe first. " +
		"Use objects_context to gather a deterministic token-budgeted subgraph with RID citations around anchor objects. " +
		"Every call runs with your user's permissions; hidden properties appear in __redacted. " +
		"For a single action, validate first; some actions need a human confirmation. " +
		"For multi-step plans, use scenario_create -> scenario_apply_action -> scenario_diff -> scenario_propose."
}

func (s *Server) discover() map[string]any {
	return map[string]any{
		"resultType":        "complete",
		"supportedVersions": SupportedProtocolVersions,
		"capabilities": map[string]any{
			"tools":     map[string]any{"listChanged": true},
			"resources": map[string]any{"listChanged": true, "subscribe": true},
			"prompts":   map[string]any{"listChanged": true},
		},
		"instructions": s.instructions(),
		"ttlMs":        300000, "cacheScope": "public",
	}
}

func (s *Server) reply(w http.ResponseWriter, id json.RawMessage, result map[string]any) {
	meta, _ := result["_meta"].(map[string]any)
	if meta == nil {
		meta = map[string]any{}
	}
	meta[MetaServerInfo] = s.serverInfo()
	result["_meta"] = meta
	writeRPC(w, http.StatusOK, rpcResponse{ID: id, Result: result})
}

func (s *Server) replyForVersion(w http.ResponseWriter, id json.RawMessage, ver string, result map[string]any) {
	if isHandshakeProtocolVersion(ver) {
		writeRPC(w, http.StatusOK, rpcResponse{ID: id, Result: result})
		return
	}
	s.reply(w, id, result)
}

// ---------- tools ----------

type protoErr struct {
	Code    int
	Message string
	Data    any
}

func str(args map[string]any, key string) string {
	s, _ := args[key].(string)
	return s
}

func intArg(args map[string]any, key string) int {
	switch v := args[key].(type) {
	case json.Number:
		n, _ := v.Int64()
		return int(n)
	case float64:
		return int(v)
	}
	return 0
}

func pretty(v any) string {
	b, _ := json.MarshalIndent(v, "", "  ")
	return string(b)
}

// backendResult turns a backend answer or error into a tool result. Business failures
// (permission denied, precondition failed, not found) are tool errors the agent can read and act on.
func backendResult(out map[string]any, err error) map[string]any {
	if err == nil {
		return textResult(pretty(out), out, false)
	}
	var be *BackendError
	if errors.As(err, &be) {
		detail := map[string]any{"errorCode": be.Code, "status": be.Status, "message": be.Message}
		if be.Details != nil {
			detail["details"] = be.Details
		}
		return textResult(fmt.Sprintf("%s: %s", be.Code, be.Message), detail, true)
	}
	return textResult("backend error: "+err.Error(), nil, true)
}

func (s *Server) callTool(r *http.Request, ont *spec.CompiledOntology, p auth.Principal, name string, args map[string]any,
	inputs map[string]json.RawMessage, state string, caps map[string]json.RawMessage) (map[string]any, *protoErr) {

	ctx, h := r.Context(), r.Header
	need := func(keys ...string) *protoErr {
		for _, k := range keys {
			if str(args, k) == "" {
				return &protoErr{Code: CodeInvalidParams, Message: fmt.Sprintf("argument %q is required", k)}
			}
		}
		return nil
	}
	typeOK := func() *protoErr {
		if ont.ObjectTypes[str(args, "objectType")] == nil {
			return &protoErr{Code: CodeInvalidParams, Message: fmt.Sprintf("unknown objectType %q", str(args, "objectType"))}
		}
		return nil
	}
	backend := s.backendFor(ont)
	switch name {
	case ToolDescribe:
		if t := str(args, "objectType"); t != "" && ont.ObjectTypes[t] == nil {
			return nil, &protoErr{Code: CodeInvalidParams, Message: fmt.Sprintf("unknown objectType %q", t)}
		}
		structured, text := Describe(ont, str(args, "objectType"))
		return textResult(text, structured, false), nil
	case ToolGet:
		if e := need("objectType", "pk"); e != nil {
			return nil, e
		}
		if e := typeOK(); e != nil {
			return nil, e
		}
		return backendResult(backend.GetObjectAt(ctx, h, str(args, "objectType"), str(args, "pk"), str(args, "asOf"))), nil
	case ToolObjectProvenance:
		if e := need("objectType", "pk"); e != nil {
			return nil, e
		}
		if e := typeOK(); e != nil {
			return nil, e
		}
		return backendResult(backend.GetObjectProvenance(ctx, h, str(args, "objectType"), str(args, "pk"))), nil
	case ToolMultiHybridSearch:
		if e := need("query"); e != nil {
			return nil, e
		}
		body := map[string]any{"query": str(args, "query")}
		if iface := str(args, "interfaceType"); iface != "" {
			if ont.InterfaceTypes[iface] == nil {
				return nil, &protoErr{Code: CodeInvalidParams, Message: fmt.Sprintf("unknown interfaceType %q", iface)}
			}
			body["interfaceType"] = iface
		}
		if rawTypes, ok := args["objectTypes"].([]any); ok && len(rawTypes) > 0 {
			types := make([]string, 0, len(rawTypes))
			for _, rt := range rawTypes {
				tn, _ := rt.(string)
				if ont.ObjectTypes[tn] == nil {
					return nil, &protoErr{Code: CodeInvalidParams, Message: fmt.Sprintf("unknown objectType %q", tn)}
				}
				types = append(types, tn)
			}
			body["objectTypes"] = types
		}
		for _, k := range []string{"mode", "highlight", "pageToken", "textWeight", "vectorWeight"} {
			if v, ok := args[k]; ok && v != nil {
				body[k] = v
			}
		}
		if n := intArg(args, "pageSize"); n > 0 {
			if n > 100 {
				n = 100
			}
			body["pageSize"] = n
		}
		if k := intArg(args, "k"); k > 0 {
			body["k"] = k
		}
		return backendResult(backend.MultiObjectHybridSearch(ctx, h, body)), nil
	case ToolLinks:
		if e := need("objectType", "pk", "link"); e != nil {
			return nil, e
		}
		if e := typeOK(); e != nil {
			return nil, e
		}
		return backendResult(backend.LinksAt(ctx, h, str(args, "objectType"), str(args, "pk"), str(args, "link"), intArg(args, "pageSize"), str(args, "asOf"))), nil
	case ToolSearch, ToolAggregate:
		if e := need("objectType"); e != nil {
			return nil, e
		}
		if e := typeOK(); e != nil {
			return nil, e
		}
		body := map[string]any{}
		for k, v := range args {
			if k != "objectType" {
				if k == "where" {
					if wm, ok := v.(map[string]any); ok {
						v = normalizeWhereMap(wm)
					}
				}
				body[k] = v
			}
		}
		if name == ToolSearch {
			if n := intArg(args, "pageSize"); n == 0 {
				body["pageSize"] = 20
			} else if n > 100 {
				body["pageSize"] = 100 // keep agent context small
			}
			return backendResult(backend.Search(ctx, h, str(args, "objectType"), body)), nil
		}
		return backendResult(backend.Aggregate(ctx, h, str(args, "objectType"), body)), nil
	case ToolTimeSeriesFormula:
		series, ok := args["series"].([]any)
		if !ok || len(series) == 0 {
			return nil, &protoErr{Code: CodeInvalidParams, Message: `argument "series" must be a non-empty array`}
		}
		steps, ok := args["steps"].([]any)
		if !ok || len(steps) == 0 {
			return nil, &protoErr{Code: CodeInvalidParams, Message: `argument "steps" must be a non-empty array`}
		}
		return backendResult(backend.TimeSeriesFormula(ctx, h, args)), nil
	case ToolBatchTimeSeriesPoints:
		items, ok := args["items"].([]any)
		if !ok || len(items) == 0 {
			return nil, &protoErr{Code: CodeInvalidParams, Message: `argument "items" must be a non-empty array`}
		}
		return backendResult(backend.BatchTimeSeriesPoints(ctx, h, args)), nil
	case ToolSuggestObjects:
		if strings.TrimSpace(str(args, "prefix")) == "" {
			return nil, &protoErr{Code: CodeInvalidParams, Message: `argument "prefix" is required`}
		}
		typ := strings.TrimSpace(str(args, "objectType"))
		body := map[string]any{}
		for k, v := range args {
			if k == "objectType" {
				continue
			}
			body[k] = v
		}
		return backendResult(backend.SuggestObjects(ctx, h, typ, body)), nil
	case ToolTimeSeriesRollup:
		osMap, ok := args["objectSet"].(map[string]any)
		if !ok || len(osMap) == 0 {
			return nil, &protoErr{Code: CodeInvalidParams, Message: `argument "objectSet" must be a non-empty object`}
		}
		if str(args, "property") == "" {
			return nil, &protoErr{Code: CodeInvalidParams, Message: `argument "property" is required`}
		}
		if str(args, "interval") == "" {
			return nil, &protoErr{Code: CodeInvalidParams, Message: `argument "interval" is required`}
		}
		body := map[string]any{}
		for k, v := range args {
			body[k] = v
		}
		body["objectSet"] = normalizeObjectSetMap(osMap)
		return backendResult(backend.TimeSeriesRollup(ctx, h, body)), nil
	case ToolTimeSeriesCorrelate:
		if _, ok := args["left"].(map[string]any); !ok {
			return nil, &protoErr{Code: CodeInvalidParams, Message: `argument "left" must be an object`}
		}
		if _, ok := args["right"].(map[string]any); !ok {
			return nil, &protoErr{Code: CodeInvalidParams, Message: `argument "right" must be an object`}
		}
		return backendResult(backend.TimeSeriesCorrelate(ctx, h, args)), nil
	case ToolTimeSeriesEventsOverlay:
		if e := need("objectType", "pk"); e != nil {
			return nil, e
		}
		if e := typeOK(); e != nil {
			return nil, e
		}
		body := map[string]any{}
		for k, v := range args {
			if k == "scenarioId" {
				continue
			}
			body[k] = v
		}
		return backendResult(backend.TimeSeriesEventsOverlay(ctx, h, body, str(args, "scenarioId"))), nil
	case ToolProcessFlowAnalyze:
		objType := str(args, "objectType")
		_, hasSet := args["objectSet"].(map[string]any)
		stages, _ := args["stages"].([]any)
		if objType == "" && !hasSet && len(stages) == 0 {
			return nil, &protoErr{Code: CodeInvalidParams, Message: `either "objectType", "objectSet", or "stages" is required`}
		}
		if objType != "" && ont.ObjectTypes[objType] == nil {
			return nil, &protoErr{Code: CodeInvalidParams, Message: fmt.Sprintf("unknown objectType %q", objType)}
		}
		body := map[string]any{}
		for k, v := range args {
			if k == "scenarioId" {
				continue
			}
			if k == "where" {
				if wm, ok := v.(map[string]any); ok {
					v = normalizeWhereMap(wm)
				}
			}
			if k == "objectSet" {
				if om, ok := v.(map[string]any); ok {
					v = normalizeObjectSetMap(om)
				}
			}
			body[k] = v
		}
		return backendResult(backend.AnalyzeProcessFlow(ctx, h, body, str(args, "scenarioId"))), nil
	case ToolGraphAnalytics:
		seeds, _ := args["seeds"].([]any)
		osMap, hasSet := args["objectSet"].(map[string]any)
		if len(seeds) == 0 && !hasSet {
			return nil, &protoErr{Code: CodeInvalidParams, Message: `either "seeds" or "objectSet" is required`}
		}
		body := map[string]any{}
		for k, v := range args {
			if k == "scenarioId" {
				continue
			}
			if k == "objectSet" && hasSet {
				v = normalizeObjectSetMap(osMap)
			}
			body[k] = v
		}
		return backendResult(backend.GraphAnalytics(ctx, h, body, str(args, "scenarioId"))), nil
	case ToolGraphMotifs:
		hops, ok := args["hops"].([]any)
		if !ok || len(hops) == 0 {
			return nil, &protoErr{Code: CodeInvalidParams, Message: `argument "hops" must be a non-empty array`}
		}
		body := map[string]any{}
		for k, v := range args {
			if k == "scenarioId" {
				continue
			}
			if k == "objectSet" {
				if om, ok := v.(map[string]any); ok {
					v = normalizeObjectSetMap(om)
				}
			}
			if k == "startWhere" {
				if wm, ok := v.(map[string]any); ok {
					v = normalizeWhereMap(wm)
				}
			}
			body[k] = v
		}
		return backendResult(backend.GraphMotifs(ctx, h, body, str(args, "scenarioId"))), nil
	case ToolMediaReferenceMeta:
		if e := need("objectType", "pk", "property"); e != nil {
			return nil, e
		}
		if e := typeOK(); e != nil {
			return nil, e
		}
		return backendResult(backend.GetObjectMediaReferenceMeta(ctx, h, str(args, "objectType"), str(args, "pk"), str(args, "property"))), nil
	case ToolWorkshopSavedViewsList:
		return backendResult(backend.ListWorkshopSavedViews(ctx, h, str(args, "appName"), str(args, "pageId"))), nil
	case ToolScheduledActionsList:
		return backendResult(backend.ListScheduledActions(ctx, h, str(args, "status"), intArg(args, "limit"))), nil
	case ToolScheduledActionsCancel:
		if e := need("id"); e != nil {
			return nil, e
		}
		return s.cancelScheduledAction(ctx, backend, h, p, name, args, inputs, state, caps)
	case ToolEntityDuplicatesScan:
		if e := need("objectType"); e != nil {
			return nil, e
		}
		if e := typeOK(); e != nil {
			return nil, e
		}
		body := map[string]any{}
		if v, ok := args["maxObjects"]; ok {
			body["maxObjects"] = v
		}
		if v, ok := args["minScore"]; ok {
			body["minScore"] = v
		}
		return backendResult(backend.ScanDuplicates(ctx, h, str(args, "objectType"), body)), nil
	case ToolEntityDuplicateCandidates:
		if e := need("objectType"); e != nil {
			return nil, e
		}
		if e := typeOK(); e != nil {
			return nil, e
		}
		minScore := 0.0
		if f, ok := args["minScore"].(float64); ok {
			minScore = f
		}
		return backendResult(backend.ListDuplicateCandidates(
			ctx, h, str(args, "objectType"), str(args, "status"), minScore, intArg(args, "limit"), intArg(args, "offset"),
		)), nil
	case ToolEntityDuplicateDismiss:
		if e := need("objectType", "leftPk", "rightPk"); e != nil {
			return nil, e
		}
		if e := typeOK(); e != nil {
			return nil, e
		}
		body := map[string]any{
			"leftPk":  str(args, "leftPk"),
			"rightPk": str(args, "rightPk"),
		}
		if r := str(args, "reason"); r != "" {
			body["reason"] = r
		}
		return backendResult(backend.DismissDuplicateCandidate(ctx, h, str(args, "objectType"), body)), nil
	case ToolEntityMergePreview:
		if e := need("objectType", "targetPk"); e != nil {
			return nil, e
		}
		if e := typeOK(); e != nil {
			return nil, e
		}
		srcList, ok := args["sourcePks"].([]any)
		if !ok || len(srcList) == 0 {
			return nil, &protoErr{Code: CodeInvalidParams, Message: `argument "sourcePks" must be a non-empty array`}
		}
		body := map[string]any{
			"targetPk":  str(args, "targetPk"),
			"sourcePks": srcList,
		}
		if fr, ok := args["fieldResolutions"].(map[string]any); ok {
			body["fieldResolutions"] = fr
		}
		if fw, ok := args["fieldWinners"].(map[string]any); ok {
			body["fieldWinners"] = fw
		}
		return backendResult(backend.PreviewEntityMerge(ctx, h, str(args, "objectType"), body)), nil
	case ToolContext:
		seeds, ok := args["seeds"].([]any)
		if !ok || len(seeds) == 0 {
			return nil, &protoErr{Code: CodeInvalidParams, Message: `argument "seeds" must be a non-empty array`}
		}
		out, err := backend.ObjectsContext(ctx, h, args)
		if err != nil {
			return backendResult(out, err), nil
		}
		if md, ok := out["markdown"].(string); ok && md != "" {
			return textResult(md, out, false), nil
		}
		return backendResult(out, nil), nil
	case ToolScenarioCreate:
		if e := need("name"); e != nil {
			return nil, e
		}
		body := map[string]any{"name": str(args, "name")}
		if desc := str(args, "description"); desc != "" {
			body["description"] = desc
		}
		return backendResult(backend.CreateScenario(ctx, h, body)), nil
	case ToolScenarioList:
		return backendResult(backend.ListScenarios(ctx, h, str(args, "status"))), nil
	case ToolScenarioApplyAction:
		if e := need("scenarioId", "action"); e != nil {
			return nil, e
		}
		at := ont.ActionTypes[str(args, "action")]
		if at == nil || !at.AI.ExposeToAgents {
			return nil, &protoErr{Code: CodeInvalidParams, Message: fmt.Sprintf("unknown action %q", str(args, "action"))}
		}
		params, _ := args["parameters"].(map[string]any)
		if params == nil {
			params = map[string]any{}
		}
		return backendResult(backend.ApplyInScenario(ctx, h, str(args, "scenarioId"), at.APIName, params)), nil
	case ToolScenarioDiff:
		if e := need("scenarioId"); e != nil {
			return nil, e
		}
		detail, err := backend.GetScenario(ctx, h, str(args, "scenarioId"))
		if err != nil {
			return backendResult(detail, err), nil
		}
		return textResult(formatScenarioDiff(detail), detail, false), nil
	case ToolScenarioPropose:
		if e := need("scenarioId"); e != nil {
			return nil, e
		}
		return s.proposeScenario(ctx, backend, h, p, name, args, inputs, state, caps)
	case ToolScenarioUpgrade:
		if e := need("scenarioId"); e != nil {
			return nil, e
		}
		return s.upgradeScenario(ctx, backend, ont, h, p, name, args, inputs, state, caps)
	case ToolScenarioDiscard:
		if e := need("scenarioId"); e != nil {
			return nil, e
		}
		return backendResult(backend.DiscardScenario(ctx, h, str(args, "scenarioId"))), nil
	case ToolScenarioCompose:
		if _, ok := args["sources"].([]any); !ok {
			return nil, &protoErr{Code: CodeInvalidParams, Message: `argument "sources" is required`}
		}
		return backendResult(backend.ComposeScenarios(ctx, h, args)), nil
	case ToolScenarioSweep:
		if e := need("actionType"); e != nil {
			return nil, e
		}
		at := ont.ActionTypes[str(args, "actionType")]
		if at == nil || !at.AI.ExposeToAgents {
			return nil, &protoErr{Code: CodeInvalidParams, Message: fmt.Sprintf("unknown action %q", str(args, "actionType"))}
		}
		return backendResult(backend.SweepScenarios(ctx, h, args)), nil
	case ToolScenarioSweepMaterialize:
		if e := need("actionType"); e != nil {
			return nil, e
		}
		at := ont.ActionTypes[str(args, "actionType")]
		if at == nil || !at.AI.ExposeToAgents {
			return nil, &protoErr{Code: CodeInvalidParams, Message: fmt.Sprintf("unknown action %q", str(args, "actionType"))}
		}
		return backendResult(backend.MaterializeScenarioSweep(ctx, h, args)), nil
	case ToolInterfaceSearch, ToolInterfaceAggregate:
		if e := need("interfaceType"); e != nil {
			return nil, e
		}
		iface := str(args, "interfaceType")
		if ont.InterfaceTypes[iface] == nil {
			return nil, &protoErr{Code: CodeInvalidParams, Message: fmt.Sprintf("unknown interfaceType %q", iface)}
		}
		body := map[string]any{}
		for k, v := range args {
			if k != "interfaceType" {
				if k == "where" {
					if wm, ok := v.(map[string]any); ok {
						v = normalizeWhereMap(wm)
					}
				}
				body[k] = v
			}
		}
		if name == ToolInterfaceSearch {
			if n := intArg(args, "pageSize"); n == 0 {
				body["pageSize"] = 20
			} else if n > 100 {
				body["pageSize"] = 100
			}
			return backendResult(backend.InterfaceSearch(ctx, h, iface, body)), nil
		}
		return backendResult(backend.InterfaceAggregate(ctx, h, iface, body)), nil
	case ToolObjectSetCreate, ToolObjectSetSearch, ToolObjectSetAggregate:
		osDef, ok := args["objectSet"].(map[string]any)
		if !ok || len(osDef) == 0 {
			return nil, &protoErr{Code: CodeInvalidParams, Message: `argument "objectSet" is required`}
		}
		osDef = normalizeObjectSetMap(osDef)
		switch name {
		case ToolObjectSetCreate:
			return backendResult(backend.CreateObjectSet(ctx, h, map[string]any{"objectSet": osDef})), nil
		case ToolObjectSetSearch:
			body := map[string]any{}
			for k, v := range args {
				body[k] = v
			}
			body["objectSet"] = osDef
			if n := intArg(args, "pageSize"); n == 0 {
				body["pageSize"] = 20
			} else if n > 100 {
				body["pageSize"] = 100
			}
			return backendResult(backend.ObjectSetSearch(ctx, h, body)), nil
		default:
			body := map[string]any{}
			for k, v := range args {
				body[k] = v
			}
			body["objectSet"] = osDef
			return backendResult(backend.ObjectSetAggregate(ctx, h, body)), nil
		}
	case ToolTextSearch, ToolSemanticSearch, ToolHybridSearch:
		if e := need("objectType", "query"); e != nil {
			return nil, e
		}
		if e := typeOK(); e != nil {
			return nil, e
		}
		body := map[string]any{"query": str(args, "query")}
		if w, ok := args["where"].(map[string]any); ok && w != nil {
			body["where"] = normalizeWhereMap(w)
		}
		if hl, ok := args["highlight"].(bool); ok && hl {
			body["highlight"] = true
		}
		switch name {
		case ToolTextSearch:
			if n := intArg(args, "pageSize"); n > 0 {
				body["pageSize"] = n
			}
			return backendResult(backend.TextSearch(ctx, h, str(args, "objectType"), body)), nil
		case ToolSemanticSearch:
			if k := intArg(args, "k"); k > 0 {
				body["k"] = k
			}
			return backendResult(backend.SemanticSearch(ctx, h, str(args, "objectType"), body)), nil
		default:
			if n := intArg(args, "pageSize"); n > 0 {
				body["pageSize"] = n
			}
			if tw, ok := args["textWeight"]; ok {
				body["textWeight"] = tw
			}
			if vw, ok := args["vectorWeight"]; ok {
				body["vectorWeight"] = vw
			}
			return backendResult(backend.HybridSearch(ctx, h, str(args, "objectType"), body)), nil
		}
	case ToolValidate:
		at := ont.ActionTypes[str(args, "action")]
		if at == nil || !at.AI.ExposeToAgents {
			return nil, &protoErr{Code: CodeInvalidParams, Message: fmt.Sprintf("unknown action %q", str(args, "action"))}
		}
		params, _ := args["parameters"].(map[string]any)
		if params == nil {
			params = map[string]any{}
		}
		return backendResult(backend.Validate(ctx, h, at.APIName, params)), nil
	}
	if strings.HasPrefix(name, functionPrefix) {
		raw := strings.TrimPrefix(name, functionPrefix)
		ft := ont.FunctionTypes[raw]
		if ft == nil {
			ft = ont.FunctionTypes[strings.ReplaceAll(raw, "__", ".")]
		}
		if ft == nil {
			for _, cand := range ont.FunctionTypes {
				if encodeKineticToolName(functionPrefix, cand.APIName) == name {
					ft = cand
					break
				}
			}
		}
		if ft != nil && ft.AI.ExposeToAgents {
			return backendResult(backend.ExecuteFunction(ctx, h, ft.APIName, args)), nil
		}
	}
	if strings.HasPrefix(name, actionPrefix) {
		raw := strings.TrimPrefix(name, actionPrefix)
		at := ont.ActionTypes[raw]
		if at == nil {
			at = ont.ActionTypes[strings.ReplaceAll(raw, "__", ".")]
		}
		if at == nil {
			for _, cand := range ont.ActionTypes {
				if encodeKineticToolName(actionPrefix, cand.APIName) == name {
					at = cand
					break
				}
			}
		}
		if at != nil && at.AI.ExposeToAgents {
			return s.runAction(ctx, backend, h, p, at, name, args, inputs, state, caps)
		}
	}
	return nil, &protoErr{Code: CodeInvalidParams, Message: "unknown tool: " + name}
}

const confirmKey = "confirm"

// runAction executes an exposed action. Actions with requireHumanConfirmation go through a Multi
// Round-Trip Request: the first call validates and returns an elicitation the client shows to the
// user; the retry carries the user's answer plus the signed requestState, which binds the
// confirmation to this caller, tool and exact arguments and doubles as the idempotency key.
func (s *Server) runAction(ctx context.Context, backend *Backend, h http.Header, p auth.Principal, at *spec.ActionType, tool string,
	args map[string]any, inputs map[string]json.RawMessage, state string, caps map[string]json.RawMessage) (map[string]any, *protoErr) {

	params := args
	returnEdits := false
	if _, declared := at.Parameters["returnEdits"]; !declared {
		if rawRE, exists := args["returnEdits"]; exists {
			returnEdits, _ = rawRE.(bool)
			cp := make(map[string]any, len(args))
			for k, v := range args {
				if k != "returnEdits" {
					cp[k] = v
				}
			}
			params = cp
		}
	}

	if !at.AI.RequireHumanConfirmation {
		return backendResult(backend.ApplyWithOptions(ctx, h, at.APIName, params, "", returnEdits)), nil
	}
	if _, ok := caps["elicitation"]; !ok && state == "" {
		return nil, &protoErr{Code: CodeMissingClientCapability,
			Message: "this action needs a human confirmation; the client must declare the elicitation capability",
			Data:    map[string]any{"requiredCapabilities": []string{"elicitation"}}}
	}
	if len(s.ConfirmSecret) < 16 {
		return textResult("this action requires human confirmation, but the server has no confirmation secret configured", nil, true), nil
	}
	if state == "" {
		// Validate first so the user is never asked to approve something that would fail anyway.
		if out, err := backend.Validate(ctx, h, at.APIName, params); err != nil {
			return backendResult(out, err), nil
		}
		token, _ := newState(s.ConfirmSecret, tool, args, p.ID, s.now())
		return map[string]any{
			"resultType": "input_required",
			"inputRequests": map[string]any{confirmKey: map[string]any{
				"method": "elicitation/create",
				"params": map[string]any{
					"mode":    "form",
					"message": confirmMessage(at, params),
					"requestedSchema": map[string]any{"type": "object",
						"properties": map[string]any{"confirm": map[string]any{"type": "boolean", "title": "Run this action"}},
						"required":   []string{"confirm"}},
				},
			}},
			"requestState": token,
		}, nil
	}
	st, err := verifyState(s.ConfirmSecret, state, tool, args, p.ID, s.now())
	if err != nil {
		return textResult(err.Error(), nil, true), nil
	}
	var answer struct {
		Action  string `json:"action"`
		Content struct {
			Confirm bool `json:"confirm"`
		} `json:"content"`
	}
	if raw, ok := inputs[confirmKey]; !ok || json.Unmarshal(raw, &answer) != nil {
		return nil, &protoErr{Code: CodeInvalidParams, Message: "inputResponses.confirm is required with requestState"}
	}
	if answer.Action != "accept" || !answer.Content.Confirm {
		return textResult("The user did not confirm the action; nothing was changed.", map[string]any{"status": "DECLINED"}, false), nil
	}
	return backendResult(backend.ApplyWithOptions(ctx, h, at.APIName, params, "mcp-"+st.Nonce, returnEdits)), nil
}

func confirmMessage(at *spec.ActionType, args map[string]any) string {
	var b strings.Builder
	title := at.DisplayName
	if title == "" {
		title = at.APIName
	}
	fmt.Fprintf(&b, "An AI agent wants to run \"%s\".", title)
	if at.Description != "" {
		fmt.Fprintf(&b, " %s", at.Description)
	}
	b.WriteString("\nParameters:")
	for _, name := range at.ParamOrder {
		if v, ok := args[name]; ok {
			fmt.Fprintf(&b, "\n  %s = %v", name, v)
		}
	}
	return b.String()
}

func (s *Server) proposeScenario(ctx context.Context, backend *Backend, h http.Header, p auth.Principal, tool string,
	args map[string]any, inputs map[string]json.RawMessage, state string, caps map[string]json.RawMessage) (map[string]any, *protoErr) {

	scenarioID := str(args, "scenarioId")
	commitNow, _ := args["commitNow"].(bool)
	if !commitNow {
		return backendResult(backend.ProposeScenario(ctx, h, scenarioID)), nil
	}
	if _, ok := caps["elicitation"]; !ok && state == "" {
		return nil, &protoErr{Code: CodeMissingClientCapability,
			Message: "committing a scenario proposal requires human confirmation; the client must declare the elicitation capability",
			Data:    map[string]any{"requiredCapabilities": []string{"elicitation"}}}
	}
	if len(s.ConfirmSecret) < 16 {
		return textResult("committing a scenario requires human confirmation, but the server has no confirmation secret configured", nil, true), nil
	}
	if state == "" {
		detail, err := backend.GetScenario(ctx, h, scenarioID)
		if err != nil {
			return backendResult(detail, err), nil
		}
		if st, _ := detail["status"].(string); st == "OPEN" {
			if propOut, perr := backend.ProposeScenario(ctx, h, scenarioID); perr != nil {
				return backendResult(propOut, perr), nil
			}
			detail["status"] = "PENDING_APPROVAL"
		}
		token, _ := newState(s.ConfirmSecret, tool, args, p.ID, s.now())
		return map[string]any{
			"resultType": "input_required",
			"inputRequests": map[string]any{confirmKey: map[string]any{
				"method": "elicitation/create",
				"params": map[string]any{
					"mode":    "form",
					"message": scenarioConfirmMessage(scenarioID, detail),
					"requestedSchema": map[string]any{"type": "object",
						"properties": map[string]any{"confirm": map[string]any{"type": "boolean", "title": "Approve and commit this Scenario"}},
						"required":   []string{"confirm"}},
				},
			}},
			"requestState": token,
		}, nil
	}
	if _, err := verifyState(s.ConfirmSecret, state, tool, args, p.ID, s.now()); err != nil {
		return textResult(err.Error(), nil, true), nil
	}
	var answer struct {
		Action  string `json:"action"`
		Content struct {
			Confirm bool `json:"confirm"`
		} `json:"content"`
	}
	if raw, ok := inputs[confirmKey]; !ok || json.Unmarshal(raw, &answer) != nil {
		return nil, &protoErr{Code: CodeInvalidParams, Message: "inputResponses.confirm is required with requestState"}
	}
	if answer.Action != "accept" || !answer.Content.Confirm {
		return textResult("The user did not approve committing the scenario; it remains PENDING_APPROVAL.",
			map[string]any{"status": "DECLINED", "scenarioId": scenarioID}, false), nil
	}
	return backendResult(backend.CommitScenario(ctx, h, scenarioID)), nil
}

func formatScenarioDiff(detail map[string]any) string {
	var b strings.Builder
	name, _ := detail["name"].(string)
	id, _ := detail["scenarioId"].(string)
	status, _ := detail["status"].(string)
	fmt.Fprintf(&b, "Scenario %s (%s) [%s]\n", id, name, status)
	if desc, _ := detail["description"].(string); desc != "" {
		fmt.Fprintf(&b, "Description: %s\n", desc)
	}
	steps, _ := detail["steps"].([]any)
	if len(steps) == 0 {
		steps, _ = detail["actions"].([]any)
	}
	fmt.Fprintf(&b, "Simulated steps (%d):\n", len(steps))
	for i, raw := range steps {
		st, _ := raw.(map[string]any)
		at, _ := st["actionType"].(string)
		params, _ := json.Marshal(st["parameters"])
		fmt.Fprintf(&b, "  %d. %s %s\n", i+1, at, string(params))
	}
	summary, _ := detail["summary"].(map[string]any)
	if summary == nil {
		summary, _ = detail["edits"].(map[string]any)
	}
	if summary != nil {
		c, _ := summary["created"].([]any)
		m, _ := summary["modified"].([]any)
		d, _ := summary["deleted"].([]any)
		l, _ := summary["links"].([]any)
		fmt.Fprintf(&b, "Coalesced edits: created=%d modified=%d deleted=%d links=%d\n", len(c), len(m), len(d), len(l))
	}
	if pe, _ := detail["pendingEffects"].([]any); len(pe) > 0 {
		fmt.Fprintf(&b, "Queued external writebacks/side-effects on commit (%d):\n", len(pe))
		for _, raw := range pe {
			ef, _ := raw.(map[string]any)
			fmt.Fprintf(&b, "  - %v (%v %v)\n", ef["name"], ef["method"], ef["url"])
		}
	}
	return b.String()
}

func scenarioConfirmMessage(scenarioID string, detail map[string]any) string {
	return "An AI agent proposes committing Scenario \"" + scenarioID + "\" to live baseline data.\n\n" + formatScenarioDiff(detail)
}

func (s *Server) upgradeScenario(ctx context.Context, backend *Backend, ont *spec.CompiledOntology, h http.Header, p auth.Principal, tool string,
	args map[string]any, inputs map[string]json.RawMessage, state string, caps map[string]json.RawMessage) (map[string]any, *protoErr) {

	scenarioID := str(args, "scenarioId")
	if _, ok := caps["elicitation"]; !ok && state == "" {
		return nil, &protoErr{Code: CodeMissingClientCapability,
			Message: "adapting a scenario to a newer ontology version requires explicit human confirmation; the client must declare the elicitation capability",
			Data:    map[string]any{"requiredCapabilities": []string{"elicitation"}}}
	}
	if len(s.ConfirmSecret) < 16 {
		return textResult("upgrading a scenario version requires human confirmation, but the server has no confirmation secret configured", nil, true), nil
	}
	if state == "" {
		detail, err := backend.GetScenario(ctx, h, scenarioID)
		if err != nil {
			return backendResult(detail, err), nil
		}
		baseVer := detail["baseOntologyVersion"]
		msg := fmt.Sprintf("Ontology %q advanced from Scenario baseline v%v to active v%d.\nDo you want to adapt Scenario %q to ontology v%d?\n\n%s",
			ont.APIName, baseVer, ont.Version, scenarioID, ont.Version, formatScenarioDiff(detail))
		token, _ := newState(s.ConfirmSecret, tool, args, p.ID, s.now())
		return map[string]any{
			"resultType": "input_required",
			"inputRequests": map[string]any{confirmKey: map[string]any{
				"method": "elicitation/create",
				"params": map[string]any{
					"mode":    "form",
					"message": msg,
					"requestedSchema": map[string]any{"type": "object",
						"properties": map[string]any{"confirm": map[string]any{"type": "boolean", "title": fmt.Sprintf("Adapt Scenario to ontology v%d", ont.Version)}},
						"required":   []string{"confirm"}},
				},
			}},
			"requestState": token,
		}, nil
	}
	if _, err := verifyState(s.ConfirmSecret, state, tool, args, p.ID, s.now()); err != nil {
		return textResult(err.Error(), nil, true), nil
	}
	var answer struct {
		Action  string `json:"action"`
		Content struct {
			Confirm bool `json:"confirm"`
		} `json:"content"`
	}
	if raw, ok := inputs[confirmKey]; !ok || json.Unmarshal(raw, &answer) != nil {
		return nil, &protoErr{Code: CodeInvalidParams, Message: "inputResponses.confirm is required with requestState"}
	}
	if answer.Action != "accept" || !answer.Content.Confirm {
		return textResult("The user declined adapting the scenario to the newer ontology version.",
			map[string]any{"status": "DECLINED", "scenarioId": scenarioID}, false), nil
	}
	return backendResult(backend.UpgradeScenario(ctx, h, scenarioID)), nil
}

// normalizeWhereMap recursively rewrites `{contains: {field, shape}}` (GeoShape containment alias)
// to `{geoContains: {field, shape}}` while preserving string substring `{contains: {field, value}}`.
func normalizeWhereMap(w map[string]any) map[string]any {
	if w == nil {
		return nil
	}
	out := make(map[string]any, len(w))
	for k, v := range w {
		switch k {
		case "contains":
			if cm, ok := v.(map[string]any); ok {
				if _, hasShape := cm["shape"]; hasShape {
					if _, hasVal := cm["value"]; !hasVal {
						out["geoContains"] = cm
						continue
					}
				}
			}
			out[k] = v
		case "and", "or":
			if arr, ok := v.([]any); ok {
				cp := make([]any, len(arr))
				for i, item := range arr {
					if sub, ok := item.(map[string]any); ok {
						cp[i] = normalizeWhereMap(sub)
					} else {
						cp[i] = item
					}
				}
				out[k] = cp
			} else {
				out[k] = v
			}
		case "not":
			if sub, ok := v.(map[string]any); ok {
				out[k] = normalizeWhereMap(sub)
			} else {
				out[k] = v
			}
		case "link", "elemMatch":
			if lm, ok := v.(map[string]any); ok {
				cp := make(map[string]any, len(lm))
				for lk, lv := range lm {
					if lk == "where" {
						if sub, ok := lv.(map[string]any); ok {
							cp[lk] = normalizeWhereMap(sub)
							continue
						}
					}
					cp[lk] = lv
				}
				out[k] = cp
			} else {
				out[k] = v
			}
		default:
			out[k] = v
		}
	}
	return out
}

func normalizeObjectSetMap(osDef map[string]any) map[string]any {
	if osDef == nil {
		return nil
	}
	out := make(map[string]any, len(osDef))
	for k, v := range osDef {
		switch k {
		case "filter":
			if fm, ok := v.(map[string]any); ok {
				cp := make(map[string]any, len(fm))
				for fk, fv := range fm {
					switch fk {
					case "from":
						if sub, ok := fv.(map[string]any); ok {
							cp[fk] = normalizeObjectSetMap(sub)
							continue
						}
					case "where":
						if sub, ok := fv.(map[string]any); ok {
							cp[fk] = normalizeWhereMap(sub)
							continue
						}
					}
					cp[fk] = fv
				}
				out[k] = cp
				continue
			}
		case "searchAround", "narrowTo":
			if fm, ok := v.(map[string]any); ok {
				cp := make(map[string]any, len(fm))
				for fk, fv := range fm {
					if fk == "from" {
						if sub, ok := fv.(map[string]any); ok {
							cp[fk] = normalizeObjectSetMap(sub)
							continue
						}
					}
					cp[fk] = fv
				}
				out[k] = cp
				continue
			}
		case "spatialSearchAround":
			if fm, ok := v.(map[string]any); ok {
				cp := make(map[string]any, len(fm))
				for fk, fv := range fm {
					if fk == "source" || fk == "from" {
						if sub, ok := fv.(map[string]any); ok {
							cp["source"] = normalizeObjectSetMap(sub)
							continue
						}
					}
					cp[fk] = fv
				}
				out[k] = cp
				continue
			}
		case "union", "intersect":
			if arr, ok := v.([]any); ok {
				cp := make([]any, len(arr))
				for i, item := range arr {
					if sub, ok := item.(map[string]any); ok {
						cp[i] = normalizeObjectSetMap(sub)
					} else {
						cp[i] = item
					}
				}
				out[k] = cp
				continue
			}
		case "subtract":
			if sm, ok := v.(map[string]any); ok {
				cp := make(map[string]any, len(sm))
				for sk, sv := range sm {
					if sub, ok := sv.(map[string]any); ok {
						cp[sk] = normalizeObjectSetMap(sub)
					} else {
						cp[sk] = sv
					}
				}
				out[k] = cp
				continue
			}
		}
		out[k] = v
	}
	return out
}

func (s *Server) cancelScheduledAction(ctx context.Context, backend *Backend, h http.Header, p auth.Principal, tool string,
	args map[string]any, inputs map[string]json.RawMessage, state string, caps map[string]json.RawMessage) (map[string]any, *protoErr) {

	id := str(args, "id")
	reason := str(args, "reason")
	if _, ok := caps["elicitation"]; !ok && state == "" {
		return nil, &protoErr{Code: CodeMissingClientCapability,
			Message: "cancelling a scheduled action requires human confirmation; the client must declare the elicitation capability",
			Data:    map[string]any{"requiredCapabilities": []string{"elicitation"}}}
	}
	if len(s.ConfirmSecret) < 16 {
		return textResult("cancelling a scheduled action requires human confirmation, but the server has no confirmation secret configured", nil, true), nil
	}
	if state == "" {
		msg := fmt.Sprintf("An AI agent wants to cancel scheduled action %q.", id)
		if reason != "" {
			msg += "\nReason: " + reason
		}
		token, _ := newState(s.ConfirmSecret, tool, args, p.ID, s.now())
		return map[string]any{
			"resultType": "input_required",
			"inputRequests": map[string]any{confirmKey: map[string]any{
				"method": "elicitation/create",
				"params": map[string]any{
					"mode":    "form",
					"message": msg,
					"requestedSchema": map[string]any{"type": "object",
						"properties": map[string]any{"confirm": map[string]any{"type": "boolean", "title": "Cancel this scheduled action"}},
						"required":   []string{"confirm"}},
				},
			}},
			"requestState": token,
		}, nil
	}
	if _, err := verifyState(s.ConfirmSecret, state, tool, args, p.ID, s.now()); err != nil {
		return textResult(err.Error(), nil, true), nil
	}
	var answer struct {
		Action  string `json:"action"`
		Content struct {
			Confirm bool `json:"confirm"`
		} `json:"content"`
	}
	if raw, ok := inputs[confirmKey]; !ok || json.Unmarshal(raw, &answer) != nil {
		return nil, &protoErr{Code: CodeInvalidParams, Message: "inputResponses.confirm is required with requestState"}
	}
	if answer.Action != "accept" || !answer.Content.Confirm {
		return textResult("The user did not confirm cancelling the scheduled action; it remains active.",
			map[string]any{"status": "DECLINED", "id": id}, false), nil
	}
	return backendResult(backend.CancelScheduledAction(ctx, h, id, reason)), nil
}
