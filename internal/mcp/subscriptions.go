package mcp

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"log/slog"
	"net/http"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/acme/ontology/internal/auth"
	"github.com/acme/ontology/internal/objstore"
	"github.com/acme/ontology/internal/platform/apperr"
	"github.com/acme/ontology/internal/spec"
)

const maxTrackedSubscriptionSessions = 4096

// ObjectChangeEvent announces an effective edits.outbox change for one object so live MCP
// subscription streams wake immediately and re-verify caller permissions before notifying.
type ObjectChangeEvent struct {
	Seq        int64  `json:"seq"`
	OrgID      string `json:"orgId"`
	Ontology   string `json:"ontology"`
	ObjectType string `json:"objectType"`
	PK         string `json:"pk"`
	Op         string `json:"op"`
}

type subChangeSignal struct {
	kind       string // "version" | "object" | "subscriptions"
	ontology   string
	objectType string
	pk         string
}

type sessionSubscription struct {
	URI          string
	Ref          resourceRef
	Fingerprint  string
	SubscribedAt time.Time
}

type sessionSubscriptionBucket struct {
	expires int64
	subs    map[string]*sessionSubscription
}

type subscriptionManager struct {
	mu       sync.Mutex
	sessions map[string]*sessionSubscriptionBucket
	waiters  map[chan subChangeSignal]struct{}
}

func newSubscriptionManager() *subscriptionManager {
	return &subscriptionManager{
		sessions: make(map[string]*sessionSubscriptionBucket),
		waiters:  make(map[chan subChangeSignal]struct{}),
	}
}

func (s *Server) subManager() *subscriptionManager {
	s.sessionMu.Lock()
	defer s.sessionMu.Unlock()
	if s.subs == nil {
		s.subs = newSubscriptionManager()
	}
	return s.subs
}

// NotifyVersionChange wakes every active MCP subscription stream watching ontology so schema,
// tool-list, and resource-list notifications are delivered immediately without waiting for polling.
func (s *Server) NotifyVersionChange(ontology string, _ int64) {
	s.subManager().broadcast(subChangeSignal{
		kind:     "version",
		ontology: strings.TrimSpace(ontology),
	})
}

// NotifyObjectChange wakes every active MCP subscription stream watching evt so updated objects
// are re-checked under each subscriber's live permissions and projected fingerprint.
func (s *Server) NotifyObjectChange(evt ObjectChangeEvent) {
	s.subManager().broadcast(subChangeSignal{
		kind:       "object",
		ontology:   strings.TrimSpace(evt.Ontology),
		objectType: strings.TrimSpace(evt.ObjectType),
		pk:         strings.TrimSpace(evt.PK),
	})
}

func (m *subscriptionManager) broadcast(sig subChangeSignal) {
	m.mu.Lock()
	defer m.mu.Unlock()
	for ch := range m.waiters {
		select {
		case ch <- sig:
		default:
		}
	}
}

func (m *subscriptionManager) addWaiter() (chan subChangeSignal, func()) {
	ch := make(chan subChangeSignal, 16)
	m.mu.Lock()
	m.waiters[ch] = struct{}{}
	m.mu.Unlock()
	return ch, func() {
		m.mu.Lock()
		delete(m.waiters, ch)
		m.mu.Unlock()
	}
}

func (m *subscriptionManager) subscribe(sessionKey string, expires int64, uri string, ref resourceRef, fingerprint string, maxRes int, now time.Time) error {
	if maxRes <= 0 {
		maxRes = 100
	}
	m.mu.Lock()
	defer m.mu.Unlock()

	nowUnix := now.Unix()
	if len(m.sessions) >= maxTrackedSubscriptionSessions {
		for k, b := range m.sessions {
			if b.expires > 0 && b.expires < nowUnix {
				delete(m.sessions, k)
			}
		}
		if len(m.sessions) >= maxTrackedSubscriptionSessions {
			for k := range m.sessions {
				delete(m.sessions, k)
				if len(m.sessions) < maxTrackedSubscriptionSessions/2 {
					break
				}
			}
		}
	}

	b, ok := m.sessions[sessionKey]
	if !ok {
		b = &sessionSubscriptionBucket{
			expires: expires,
			subs:    make(map[string]*sessionSubscription),
		}
		m.sessions[sessionKey] = b
	}
	if expires > b.expires {
		b.expires = expires
	}
	if existing, dup := b.subs[uri]; dup {
		existing.Ref = ref
		if fingerprint != "" {
			existing.Fingerprint = fingerprint
		}
		return nil
	}
	if len(b.subs) >= maxRes {
		return errors.New("resource subscription limit exceeded")
	}
	b.subs[uri] = &sessionSubscription{
		URI:          uri,
		Ref:          ref,
		Fingerprint:  fingerprint,
		SubscribedAt: now.UTC(),
	}
	return nil
}

func (m *subscriptionManager) unsubscribe(sessionKey, uri string) bool {
	m.mu.Lock()
	defer m.mu.Unlock()
	b, ok := m.sessions[sessionKey]
	if !ok {
		return false
	}
	_, existed := b.subs[uri]
	delete(b.subs, uri)
	if len(b.subs) == 0 {
		delete(m.sessions, sessionKey)
	}
	return existed
}

func (m *subscriptionManager) clearSession(sessionKey string) {
	if sessionKey == "" {
		return
	}
	m.mu.Lock()
	delete(m.sessions, sessionKey)
	m.mu.Unlock()
}

func (m *subscriptionManager) listSession(sessionKey string, now time.Time) []sessionSubscription {
	if sessionKey == "" {
		return nil
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	b, ok := m.sessions[sessionKey]
	if !ok {
		return nil
	}
	if b.expires > 0 && b.expires < now.Unix() {
		delete(m.sessions, sessionKey)
		return nil
	}
	out := make([]sessionSubscription, 0, len(b.subs))
	for _, sub := range b.subs {
		out = append(out, *sub)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].URI < out[j].URI })
	return out
}

func (m *subscriptionManager) updateFingerprint(sessionKey, uri, fp string) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if b, ok := m.sessions[sessionKey]; ok {
		if sub, exists := b.subs[uri]; exists {
			sub.Fingerprint = fp
		}
	}
}

func (s *Server) sessionSubscriptionKey(ont *spec.CompiledOntology, p auth.Principal, sessionNonce string) (string, int64) {
	if sessionNonce != "" {
		return "sess:" + sessionNonce, s.now().Add(s.sessionTTL()).Unix()
	}
	return "caller:" + s.ontologyNameFor(ont) + ":" + callerSessionDigest("sha256", p), s.now().Add(s.sessionTTL()).Unix()
}

// objectFingerprint computes a deterministic SHA-256 fingerprint of the caller-visible object
// projection returned by query-service. Redacted/masked-only changes that do not alter the
// caller's visible JSON produce an identical fingerprint, preventing hidden-field leakage.
func (s *Server) objectFingerprint(ctx context.Context, ont *spec.CompiledOntology, h http.Header, ref resourceRef) (string, int) {
	obj, err := s.backendFor(ont).GetObject(ctx, h, ref.typ, ref.pk)
	if err != nil {
		var be *BackendError
		if errors.As(err, &be) {
			if be.Status == http.StatusNotFound {
				return "", be.Status
			}
			return "", be.Status
		}
		return "", 0
	}
	var payload any = obj
	if props, hasProps := obj["properties"].(map[string]any); hasProps {
		projected := map[string]any{
			"pk":         obj["pk"],
			"type":       obj["type"],
			"properties": props,
		}
		if red, ok := obj["__redacted"]; ok {
			projected["__redacted"] = red
		}
		if masked, ok := obj["__masked"]; ok {
			projected["__masked"] = masked
		}
		if title, ok := obj["title"]; ok {
			projected["title"] = title
		}
		payload = projected
	}
	raw, err := json.Marshal(payload)
	if err != nil {
		return "", http.StatusOK
	}
	sum := sha256.Sum256(raw)
	return hex.EncodeToString(sum[:]), http.StatusOK
}

func (s *Server) handleResourcesSubscribe(w http.ResponseWriter, r *http.Request, req *rpcRequest, bp *baseParams, ont *spec.CompiledOntology, p auth.Principal, negotiatedVer, sessionNonce string, sessionExpires int64) {
	uri := strings.TrimSpace(bp.URI)
	if uri == "" {
		rpcErr(w, http.StatusBadRequest, req.ID, CodeInvalidParams, "resources/subscribe requires params.uri", nil)
		return
	}
	ref, ok := s.parseResource(ont, uri)
	if !ok {
		rpcErr(w, http.StatusOK, req.ID, CodeInvalidParams, "Resource not found", map[string]any{"uri": uri})
		return
	}

	var initialFP string
	if ref.kind == resObject {
		fp, status := s.objectFingerprint(r.Context(), ont, r.Header, ref)
		switch status {
		case http.StatusOK:
			initialFP = fp
		case http.StatusUnauthorized, http.StatusForbidden:
			rpcErr(w, http.StatusOK, req.ID, CodeInvalidRequest, "permission denied for resource", map[string]any{"uri": uri, "status": status})
			return
		case http.StatusNotFound:
			rpcErr(w, http.StatusOK, req.ID, CodeInvalidParams, "Resource not found", map[string]any{"uri": uri})
			return
		default:
			rpcErr(w, http.StatusOK, req.ID, CodeInternal, "cannot verify resource access", map[string]any{"uri": uri})
			return
		}
	}

	key, defaultExp := s.sessionSubscriptionKey(ont, p, sessionNonce)
	exp := sessionExpires
	if exp <= 0 {
		exp = defaultExp
	}
	maxRes := s.Listen.MaxResources
	if maxRes <= 0 {
		maxRes = 100
	}
	if err := s.subManager().subscribe(key, exp, uri, ref, initialFP, maxRes, s.now()); err != nil {
		rpcErr(w, http.StatusOK, req.ID, CodeInvalidParams, err.Error(), map[string]any{"uri": uri, "maxSubscriptions": maxRes})
		return
	}
	s.subManager().broadcast(subChangeSignal{kind: "subscriptions", ontology: s.ontologyNameFor(ont)})
	s.replyForVersion(w, req.ID, negotiatedVer, map[string]any{})
}

func (s *Server) handleResourcesUnsubscribe(w http.ResponseWriter, req *rpcRequest, bp *baseParams, ont *spec.CompiledOntology, p auth.Principal, negotiatedVer, sessionNonce string) {
	uri := strings.TrimSpace(bp.URI)
	if uri == "" {
		rpcErr(w, http.StatusBadRequest, req.ID, CodeInvalidParams, "resources/unsubscribe requires params.uri", nil)
		return
	}
	key, _ := s.sessionSubscriptionKey(ont, p, sessionNonce)
	s.subManager().unsubscribe(key, uri)
	s.replyForVersion(w, req.ID, negotiatedVer, map[string]any{})
}

// serveGetStream serves MCP Streamable HTTP GET /mcp (and /api/v1/ontologies/{ont}/mcp) SSE
// notification streams for an initialized Mcp-Session-Id. Every emitted notification re-verifies
// session validity, principal authentication/ontology access, and caller-projected GetObject output.
func (s *Server) serveGetStream(w http.ResponseWriter, r *http.Request) {
	accept := strings.ToLower(r.Header.Get("Accept"))
	if !strings.Contains(accept, "text/event-stream") {
		w.Header().Set("Allow", "POST, DELETE")
		w.WriteHeader(http.StatusMethodNotAllowed)
		return
	}
	rawSessionID := strings.TrimSpace(r.Header.Get(SessionHeader))
	if rawSessionID == "" {
		rpcErr(w, http.StatusBadRequest, nil, CodeInvalidRequest, SessionHeader+" header is required for GET event stream", nil)
		return
	}
	p, ok := s.authenticateRequest(w, r, nil)
	if !ok {
		return
	}
	sess, err := s.verifySessionToken(rawSessionID, p, s.now())
	if errors.Is(err, errSessionCallerInvalid) {
		rpcErr(w, http.StatusForbidden, nil, CodeInvalidRequest, err.Error(), nil)
		return
	}
	if err != nil {
		rpcErr(w, http.StatusNotFound, nil, CodeInvalidRequest, err.Error(), nil)
		return
	}
	if need := s.requiredScopes("resources/subscribe", ""); len(need) > 0 && !auth.HasScopes(p, need) {
		w.Header().Set("WWW-Authenticate", s.OAuth.Challenge("insufficient_scope", "this request needs more scopes", need))
		rpcErr(w, http.StatusForbidden, nil, CodeInvalidRequest, "insufficient scope", map[string]any{"requiredScopes": need})
		return
	}
	ont, err := s.Ontologies.Active(r.Context())
	if err != nil {
		rpcErr(w, http.StatusServiceUnavailable, nil, CodeInternal, "ontology unavailable", nil)
		return
	}
	if !p.MayUseOntology(ont.APIName) {
		rpcErr(w, http.StatusForbidden, nil, CodeInvalidRequest, apperr.As(auth.OntologyNotAllowed(ont.APIName)).Message, nil)
		return
	}

	sessionKey, _ := s.sessionSubscriptionKey(ont, p, sess.Nonce)
	ctx := r.Context()
	h := r.Header.Clone()

	w.Header().Set("Content-Type", "text/event-stream")
	w.Header().Set("Cache-Control", "no-cache")
	w.Header().Set("X-Accel-Buffering", "no")
	w.Header().Set(SessionHeader, rawSessionID)
	w.Header().Set("MCP-Protocol-Version", sess.Version)
	w.WriteHeader(http.StatusOK)

	out := &sseWriter{w: w, rc: http.NewResponseController(w)}
	if err := out.comment(); err != nil {
		return
	}

	waitCh, releaseWaiter := s.subManager().addWaiter()
	defer releaseWaiter()

	poll := time.NewTicker(orDur(s.Listen.PollInterval, 10*time.Second))
	defer poll.Stop()
	keep := time.NewTicker(orDur(s.Listen.KeepAlive, 25*time.Second))
	defer keep.Stop()
	deadline := time.NewTimer(orDur(s.Listen.MaxDuration, 30*time.Minute))
	defer deadline.Stop()

	checksum := ont.Checksum
	activeOnt := ont

	checkAndEmit := func(sig *subChangeSignal) bool {
		now := s.now()
		if now.Unix() > sess.Expires || s.isSessionRevoked(sess.Nonce, now) {
			s.subManager().clearSession(sessionKey)
			return false
		}
		curPrincipal, authErr := s.Auth.Authenticate(r)
		if authErr != nil {
			s.subManager().clearSession(sessionKey)
			return false
		}
		if cur, oErr := s.Ontologies.Active(ctx); oErr == nil && cur != nil {
			activeOnt = cur
		}
		if !curPrincipal.MayUseOntology(activeOnt.APIName) {
			s.subManager().clearSession(sessionKey)
			return false
		}

		var msgs []map[string]any
		subs := s.subManager().listSession(sessionKey, now)

		if activeOnt.Checksum != checksum {
			checksum = activeOnt.Checksum
			msgs = append(msgs,
				map[string]any{"jsonrpc": "2.0", "method": "notifications/tools/list_changed", "params": map[string]any{}},
				map[string]any{"jsonrpc": "2.0", "method": "notifications/resources/list_changed", "params": map[string]any{}},
			)
			for _, sub := range subs {
				if sub.Ref.kind == resSchema || sub.Ref.kind == resObjectType {
					msgs = append(msgs, map[string]any{
						"jsonrpc": "2.0",
						"method":  "notifications/resources/updated",
						"params":  map[string]any{"uri": sub.URI},
					})
				}
			}
		}

		for _, sub := range subs {
			if sub.Ref.kind != resObject {
				continue
			}
			if sig != nil && sig.kind == "object" {
				if sig.ontology != "" && sig.ontology != s.ontologyNameFor(activeOnt) {
					continue
				}
				if sig.objectType != "" && sig.objectType != sub.Ref.typ {
					continue
				}
				if sig.pk != "" && sig.pk != sub.Ref.pk {
					continue
				}
			}
			fp, status := s.objectFingerprint(ctx, activeOnt, h, sub.Ref)
			if status == http.StatusUnauthorized || status == http.StatusForbidden {
				// Permission revoked or token expired: evict subscription silently and close stream.
				s.subManager().unsubscribe(sessionKey, sub.URI)
				return false
			}
			if status == http.StatusNotFound {
				// Object deleted or hidden by Restricted View / OpenFGA / CBAC: auto-unsubscribe silently.
				s.subManager().unsubscribe(sessionKey, sub.URI)
				continue
			}
			if status == http.StatusOK && fp != "" && fp != sub.Fingerprint {
				s.subManager().updateFingerprint(sessionKey, sub.URI, fp)
				msgs = append(msgs, map[string]any{
					"jsonrpc": "2.0",
					"method":  "notifications/resources/updated",
					"params":  map[string]any{"uri": sub.URI},
				})
			}
		}

		for _, m := range msgs {
			if err := out.send(m); err != nil {
				slog.DebugContext(ctx, "mcp get stream closed", "err", err)
				return false
			}
		}
		return true
	}

	for {
		select {
		case <-ctx.Done():
			return
		case <-deadline.C:
			return
		case <-keep.C:
			if out.comment() != nil {
				return
			}
		case sig := <-waitCh:
			if !checkAndEmit(&sig) {
				return
			}
		case <-poll.C:
			if !checkAndEmit(nil) {
				return
			}
		}
	}
}

// ListenOutbox LISTENs on PostgreSQL channel onto_outbox and dispatches every ObjectChangeEvent
// to dispatch so MCP resource subscriptions react in real time. Reconnects on error with backoff.
func ListenOutbox(ctx context.Context, connect func(context.Context) (*pgx.Conn, error), dispatch func(ObjectChangeEvent)) {
	for ctx.Err() == nil {
		if err := listenOutboxOnce(ctx, connect, dispatch); err != nil {
			if ctx.Err() != nil {
				return
			}
			slog.WarnContext(ctx, "mcp outbox listener error, reconnecting", "err", err)
			select {
			case <-ctx.Done():
				return
			case <-time.After(2 * time.Second):
			}
		}
	}
}

func listenOutboxOnce(ctx context.Context, connect func(context.Context) (*pgx.Conn, error), dispatch func(ObjectChangeEvent)) error {
	conn, err := connect(ctx)
	if err != nil {
		return err
	}
	defer conn.Close(ctx)
	if _, err := conn.Exec(ctx, "LISTEN "+objstore.OutboxNotifyChannel); err != nil {
		return err
	}
	for ctx.Err() == nil {
		n, err := conn.WaitForNotification(ctx)
		if err != nil {
			return err
		}
		var evt ObjectChangeEvent
		if err := json.Unmarshal([]byte(n.Payload), &evt); err != nil {
			continue
		}
		if evt.ObjectType != "" && evt.PK != "" {
			dispatch(evt)
		}
	}
	return ctx.Err()
}
