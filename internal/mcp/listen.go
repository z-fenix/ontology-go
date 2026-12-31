package mcp

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"net/http"
	"time"

	"github.com/acme/ontology/internal/auth"
	"github.com/acme/ontology/internal/spec"
)

// MetaSubscriptionID correlates the messages of a subscriptions/listen stream.
const MetaSubscriptionID = "io.modelcontextprotocol/subscriptionId"

// ListenConfig tunes subscriptions/listen. Zero values mean the defaults.
type ListenConfig struct {
	// PollInterval is how often watched objects and the ontology version are checked (default 10s).
	PollInterval time.Duration
	// KeepAlive is the interval of SSE comment lines on a quiet stream (default 25s).
	KeepAlive time.Duration
	// MaxDuration ends a stream gracefully after this long (default 30m); the client reconnects.
	MaxDuration time.Duration
	// MaxResources caps resourceSubscriptions per stream (default 100).
	MaxResources int
}

func orDur(d, def time.Duration) time.Duration {
	if d > 0 {
		return d
	}
	return def
}

type listenFilter struct {
	ToolsListChanged      bool     `json:"toolsListChanged,omitempty"`
	PromptsListChanged    bool     `json:"promptsListChanged,omitempty"`
	ResourcesListChanged  bool     `json:"resourcesListChanged,omitempty"`
	ResourceSubscriptions []string `json:"resourceSubscriptions,omitempty"`
}

// sseWriter writes JSON-RPC messages as Server-Sent Events.
type sseWriter struct {
	w  http.ResponseWriter
	rc *http.ResponseController
}

func (s *sseWriter) send(msg any) error {
	raw, err := json.Marshal(msg)
	if err != nil {
		return err
	}
	if _, err := fmt.Fprintf(s.w, "event: message\ndata: %s\n\n", raw); err != nil {
		return err
	}
	return s.rc.Flush()
}

func (s *sseWriter) comment() error {
	if _, err := fmt.Fprint(s.w, ": keep-alive\n\n"); err != nil {
		return err
	}
	return s.rc.Flush()
}

func notification(method string, id json.RawMessage, params map[string]any) map[string]any {
	if params == nil {
		params = map[string]any{}
	}
	params["_meta"] = map[string]any{MetaSubscriptionID: id}
	return map[string]any{"jsonrpc": "2.0", "method": method, "params": params}
}

// objectState fingerprints a watched object using the caller-projected JSON so hidden or
// redacted-only mutations do not trigger spurious notifications.
func (s *Server) objectState(ctx context.Context, ont *spec.CompiledOntology, h http.Header, ref resourceRef) (string, int) {
	return s.objectFingerprint(ctx, ont, h, ref)
}

// listen serves subscriptions/listen: an SSE response that stays open and carries the change
// notifications the client opted in to. Changes are detected via real-time PG notifications
// (oms_version and onto_outbox) plus periodic polling through query-service with the caller's
// credentials, so a subscriber only learns about objects it may read.
func (s *Server) listen(w http.ResponseWriter, r *http.Request, id json.RawMessage, params json.RawMessage, ont *spec.CompiledOntology) {
	s.listenWithSession(w, r, id, params, ont, auth.Principal{}, "")
}

func (s *Server) listenWithSession(w http.ResponseWriter, r *http.Request, id json.RawMessage, params json.RawMessage, ont *spec.CompiledOntology, principal auth.Principal, sessionKey string) {
	var p struct {
		Notifications listenFilter `json:"notifications"`
	}
	if len(params) > 0 {
		d := json.NewDecoder(bytes.NewReader(params))
		if err := d.Decode(&p); err != nil {
			rpcErr(w, http.StatusBadRequest, id, CodeInvalidParams, "invalid notifications filter", nil)
			return
		}
	}
	maxRes := s.Listen.MaxResources
	if maxRes <= 0 {
		maxRes = 100
	}
	// The acknowledged filter is what the server honours: unknown or duplicate URIs are dropped.
	ack := listenFilter{ToolsListChanged: p.Notifications.ToolsListChanged, ResourcesListChanged: p.Notifications.ResourcesListChanged}
	watched := map[string]resourceRef{}
	addURI := func(uri string) {
		if len(watched) >= maxRes {
			return
		}
		if ref, ok := s.parseResource(ont, uri); ok {
			if _, dup := watched[uri]; !dup {
				watched[uri] = ref
				ack.ResourceSubscriptions = append(ack.ResourceSubscriptions, uri)
			}
		}
	}
	for _, uri := range p.Notifications.ResourceSubscriptions {
		addURI(uri)
	}
	if sessionKey != "" {
		for _, sub := range s.listSessionSubscriptions(r.Context(), principal, sessionKey, s.now()) {
			addURI(sub.URI)
		}
	}

	ctx := r.Context()
	h := r.Header.Clone()
	states := map[string]string{}
	for uri, ref := range watched {
		if ref.kind == resObject {
			states[uri], _ = s.objectState(ctx, ont, h, ref)
		}
	}

	w.Header().Set("Content-Type", "text/event-stream")
	w.Header().Set("Cache-Control", "no-cache")
	w.Header().Set("X-Accel-Buffering", "no")
	w.WriteHeader(http.StatusOK)
	out := &sseWriter{w: w, rc: http.NewResponseController(w)}
	ackParams := map[string]any{"notifications": ack}
	if err := out.send(notification("notifications/subscriptions/acknowledged", id, ackParams)); err != nil {
		return
	}

	closeGracefully := func() {
		_ = out.send(map[string]any{"jsonrpc": "2.0", "id": id,
			"result": map[string]any{"resultType": "complete", "_meta": map[string]any{MetaSubscriptionID: id}}})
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

	checkAndSend := func() bool {
		var msgs []map[string]any
		if cur, err := s.Ontologies.Active(ctx); err == nil && cur.Checksum != checksum {
			checksum = cur.Checksum
			if ack.ToolsListChanged {
				msgs = append(msgs, notification("notifications/tools/list_changed", id, nil))
			}
			if ack.ResourcesListChanged {
				msgs = append(msgs, notification("notifications/resources/list_changed", id, nil))
			}
			for _, uri := range ack.ResourceSubscriptions {
				if k := watched[uri].kind; k == resSchema || k == resObjectType {
					msgs = append(msgs, notification("notifications/resources/updated", id, map[string]any{"uri": uri}))
				}
			}
		}
		for _, uri := range ack.ResourceSubscriptions {
			ref, exists := watched[uri]
			if !exists || ref.kind != resObject {
				continue
			}
			st, status := s.objectState(ctx, ont, h, ref)
			if status == http.StatusUnauthorized || status == http.StatusForbidden {
				// The credentials of the stream expired or were revoked: end it; the client
				// reconnects with a fresh token.
				delete(watched, uri)
				if sessionKey != "" {
					s.unsubscribeSession(ctx, principal, sessionKey, uri)
				}
				closeGracefully()
				return false
			}
			if status == http.StatusNotFound {
				// Object deleted or hidden by permission change: auto-unsubscribe silently.
				delete(watched, uri)
				if sessionKey != "" {
					s.unsubscribeSession(ctx, principal, sessionKey, uri)
				}
				continue
			}
			if st != "" && st != states[uri] {
				states[uri] = st
				msgs = append(msgs, notification("notifications/resources/updated", id, map[string]any{"uri": uri}))
			}
		}
		for _, m := range msgs {
			if err := out.send(m); err != nil {
				slog.DebugContext(ctx, "listen stream closed", "err", err)
				return false
			}
		}
		return true
	}

	for {
		select {
		case <-ctx.Done():
			return // the client closed the stream: that is the cancellation
		case <-deadline.C:
			closeGracefully()
			return
		case <-keep.C:
			if out.comment() != nil {
				return
			}
		case <-waitCh:
			if !checkAndSend() {
				return
			}
		case <-poll.C:
			if !checkAndSend() {
				return
			}
		}
	}
}
