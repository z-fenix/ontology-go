package oms

import (
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/jackc/pgx/v5"

	"github.com/acme/ontology/internal/notify"
	"github.com/acme/ontology/internal/platform/apperr"
	"github.com/acme/ontology/internal/platform/httpx"
	"github.com/acme/ontology/internal/tenant"
)

// NotifyHub maintains ONE multiplexed PostgreSQL LISTEN connection for notify.PGNotifyChannel
// and fans out live inbox events strictly to subscribers matching (orgID, recipientID).
type NotifyHub struct {
	mu   sync.RWMutex
	subs map[string]map[chan notify.StreamEvent]struct{}
}

// NewNotifyHub creates an in-process SSE fan-out broker for notification inbox streams.
func NewNotifyHub() *NotifyHub {
	return &NotifyHub{
		subs: map[string]map[chan notify.StreamEvent]struct{}{},
	}
}

func notifyHubKey(orgID, recipientID string) string {
	return orgID + "\x00" + recipientID
}

// Subscribe registers a bounded channel for (orgID, recipientID) and returns an unsubscribe closure.
func (hub *NotifyHub) Subscribe(orgID, recipientID string) (<-chan notify.StreamEvent, func()) {
	ch := make(chan notify.StreamEvent, 32)
	key := notifyHubKey(orgID, recipientID)
	hub.mu.Lock()
	if hub.subs[key] == nil {
		hub.subs[key] = map[chan notify.StreamEvent]struct{}{}
	}
	hub.subs[key][ch] = struct{}{}
	hub.mu.Unlock()
	return ch, func() {
		hub.mu.Lock()
		if set := hub.subs[key]; set != nil {
			delete(set, ch)
			if len(set) == 0 {
				delete(hub.subs, key)
			}
		}
		hub.mu.Unlock()
	}
}

// Publish dispatches an inbox stream event to all active subscribers for (ev.OrgID, ev.RecipientID).
func (hub *NotifyHub) Publish(ev notify.StreamEvent) {
	if hub == nil || ev.RecipientID == "" {
		return
	}
	orgID := ev.OrgID
	if orgID == "" {
		orgID = tenant.DefaultOrgID
	}
	key := notifyHubKey(orgID, ev.RecipientID)
	hub.mu.RLock()
	for ch := range hub.subs[key] {
		select {
		case ch <- ev:
		default:
		}
	}
	hub.mu.RUnlock()
}

// Listen holds one PostgreSQL LISTEN connection for notify.PGNotifyChannel and broadcasts events to hub.
func (hub *NotifyHub) Listen(ctx context.Context, connect func(context.Context) (*pgx.Conn, error)) {
	for ctx.Err() == nil {
		if err := hub.listenOnce(ctx, connect); err != nil && ctx.Err() == nil {
			slog.WarnContext(ctx, "notify hub listener error, reconnecting", "err", err)
			select {
			case <-ctx.Done():
				return
			case <-time.After(2 * time.Second):
			}
		}
	}
}

func (hub *NotifyHub) listenOnce(ctx context.Context, connect func(context.Context) (*pgx.Conn, error)) error {
	conn, err := connect(ctx)
	if err != nil {
		return err
	}
	defer conn.Close(ctx)
	if _, err := conn.Exec(ctx, "LISTEN "+notify.PGNotifyChannel); err != nil {
		return err
	}
	for ctx.Err() == nil {
		n, err := conn.WaitForNotification(ctx)
		if err != nil {
			return err
		}
		var ev notify.StreamEvent
		if json.Unmarshal([]byte(n.Payload), &ev) == nil {
			hub.Publish(ev)
		}
	}
	return ctx.Err()
}

// SetNotifications attaches the Notification Center service and SSE hub to the OMS handler.
func (h *Handler) SetNotifications(svc *notify.Service, hub *NotifyHub) {
	h.notifySvc = svc
	h.notifyHub = hub
}

func (h *Handler) requireNotify(w http.ResponseWriter, r *http.Request) bool {
	if h.notifySvc == nil || h.notifySvc.Store == nil {
		httpx.WriteError(w, r, apperr.New(http.StatusNotImplemented, "NOTIFICATIONS_UNAVAILABLE", "notification service is not configured"))
		return false
	}
	return true
}

func (h *Handler) listNotificationInbox(w http.ResponseWriter, r *http.Request) {
	if !h.requireNotify(w, r) {
		return
	}
	p := principalFrom(r)
	q := r.URL.Query()
	limit, _ := strconv.Atoi(strings.TrimSpace(q.Get("limit")))
	unreadOnly := strings.EqualFold(strings.TrimSpace(q.Get("unreadOnly")), "true") || strings.TrimSpace(q.Get("unreadOnly")) == "1"
	items, unreadCount, err := h.notifySvc.Store.ListInbox(r.Context(), p.ID, notify.InboxFilter{
		UnreadOnly: unreadOnly,
		Category:   strings.TrimSpace(q.Get("category")),
		Ontology:   strings.TrimSpace(q.Get("ontology")),
		Limit:      limit,
	})
	if err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	if items == nil {
		items = []notify.InboxItem{}
	}
	httpx.WriteJSON(w, http.StatusOK, map[string]any{
		"data":        items,
		"unreadCount": unreadCount,
	})
}

func (h *Handler) streamNotificationInbox(w http.ResponseWriter, r *http.Request) {
	if !h.requireNotify(w, r) {
		return
	}
	flusher, ok := w.(http.Flusher)
	if !ok {
		httpx.WriteError(w, r, apperr.New(http.StatusInternalServerError, "STREAM_UNSUPPORTED", "streaming responses are not supported"))
		return
	}
	p := principalFrom(r)
	orgID := tenant.OrgFrom(r.Context())

	// Subscribe before querying initial unreadCount and flushing event: ready so
	// clients never miss notifications published immediately after ready arrives.
	var events <-chan notify.StreamEvent
	var unsubscribe func()
	if h.notifyHub != nil {
		events, unsubscribe = h.notifyHub.Subscribe(orgID, p.ID)
		defer unsubscribe()
	}

	_, unreadCount, err := h.notifySvc.Store.ListInbox(r.Context(), p.ID, notify.InboxFilter{Limit: 1})
	if err != nil {
		httpx.WriteError(w, r, err)
		return
	}

	w.Header().Set("Content-Type", "text/event-stream")
	w.Header().Set("Cache-Control", "no-cache")
	w.Header().Set("Connection", "keep-alive")
	w.Header().Set("X-Accel-Buffering", "no")
	w.WriteHeader(http.StatusOK)

	readyRaw, _ := json.Marshal(map[string]any{"unreadCount": unreadCount, "recipientId": p.ID})
	_, _ = fmt.Fprintf(w, "event: ready\ndata: %s\n\n", readyRaw)
	flusher.Flush()

	ticker := time.NewTicker(25 * time.Second)
	defer ticker.Stop()

	for {
		select {
		case <-r.Context().Done():
			return
		case <-ticker.C:
			_, _ = fmt.Fprint(w, ": keepalive\n\n")
			flusher.Flush()
		case ev, ok := <-events:
			if !ok {
				return
			}
			raw, _ := json.Marshal(ev)
			_, _ = fmt.Fprintf(w, "event: notification\ndata: %s\n\n", raw)
			flusher.Flush()
		}
	}
}

func (h *Handler) markNotificationRead(w http.ResponseWriter, r *http.Request) {
	if !h.requireNotify(w, r) {
		return
	}
	p := principalFrom(r)
	id := chi.URLParam(r, "id")
	item, err := h.notifySvc.Store.MarkInboxRead(r.Context(), p.ID, id)
	if err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	httpx.WriteJSON(w, http.StatusOK, item)
}

func (h *Handler) markAllNotificationsRead(w http.ResponseWriter, r *http.Request) {
	if !h.requireNotify(w, r) {
		return
	}
	p := principalFrom(r)
	updated, err := h.notifySvc.Store.MarkAllInboxRead(r.Context(), p.ID)
	if err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	httpx.WriteJSON(w, http.StatusOK, map[string]any{"updated": updated})
}

func (h *Handler) getNotificationPreferences(w http.ResponseWriter, r *http.Request) {
	if !h.requireNotify(w, r) {
		return
	}
	p := principalFrom(r)
	prefs, err := h.notifySvc.Store.ListPreferences(r.Context(), p.ID)
	if err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	httpx.WriteJSON(w, http.StatusOK, map[string]any{"data": prefs})
}

func (h *Handler) putNotificationPreferences(w http.ResponseWriter, r *http.Request) {
	if !h.requireNotify(w, r) {
		return
	}
	var body struct {
		Preferences []notify.UserPreference `json:"preferences"`
	}
	if err := httpx.DecodeJSON(r, &body); err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	p := principalFrom(r)
	if err := h.notifySvc.Store.UpsertPreferences(r.Context(), p.ID, body.Preferences); err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	prefs, err := h.notifySvc.Store.ListPreferences(r.Context(), p.ID)
	if err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	httpx.WriteJSON(w, http.StatusOK, map[string]any{"data": prefs})
}

func (h *Handler) listNotificationChannels(w http.ResponseWriter, r *http.Request) {
	if !h.requireNotify(w, r) {
		return
	}
	channels, err := h.notifySvc.ListChannels(r.Context())
	if err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	if channels == nil {
		channels = []notify.Channel{}
	}
	httpx.WriteJSON(w, http.StatusOK, map[string]any{"data": channels})
}

func (h *Handler) createNotificationChannel(w http.ResponseWriter, r *http.Request) {
	if !h.requireNotify(w, r) {
		return
	}
	var in notify.ChannelInput
	if err := httpx.DecodeJSON(r, &in); err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	p := principalFrom(r)
	ch, err := h.notifySvc.CreateChannel(r.Context(), p.ID, in)
	if err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	httpx.WriteJSON(w, http.StatusCreated, ch)
}

func (h *Handler) updateNotificationChannel(w http.ResponseWriter, r *http.Request) {
	if !h.requireNotify(w, r) {
		return
	}
	var in notify.ChannelInput
	if err := httpx.DecodeJSON(r, &in); err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	p := principalFrom(r)
	ch, err := h.notifySvc.UpdateChannel(r.Context(), p.ID, chi.URLParam(r, "channelId"), in)
	if err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	httpx.WriteJSON(w, http.StatusOK, ch)
}

func (h *Handler) deleteNotificationChannel(w http.ResponseWriter, r *http.Request) {
	if !h.requireNotify(w, r) {
		return
	}
	if err := h.notifySvc.DeleteChannel(r.Context(), chi.URLParam(r, "channelId")); err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	httpx.WriteJSON(w, http.StatusOK, map[string]any{"deleted": true})
}

func (h *Handler) testNotificationChannel(w http.ResponseWriter, r *http.Request) {
	if !h.requireNotify(w, r) {
		return
	}
	var body struct {
		TargetEmail string `json:"targetEmail"`
	}
	if r.Body != nil && r.ContentLength != 0 {
		if err := httpx.DecodeJSON(r, &body); err != nil {
			httpx.WriteError(w, r, err)
			return
		}
	}
	p := principalFrom(r)
	res, err := h.notifySvc.TestChannel(r.Context(), chi.URLParam(r, "channelId"), p.ID, body.TargetEmail)
	if err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	httpx.WriteJSON(w, http.StatusOK, res)
}

func (h *Handler) listNotificationDeliveries(w http.ResponseWriter, r *http.Request) {
	if !h.requireNotify(w, r) {
		return
	}
	q := r.URL.Query()
	limit, _ := strconv.Atoi(strings.TrimSpace(q.Get("limit")))
	list, err := h.notifySvc.Store.ListDeliveries(r.Context(), notify.DeliveryFilter{
		Status:    strings.ToUpper(strings.TrimSpace(q.Get("status"))),
		ChannelID: strings.TrimSpace(q.Get("channelId")),
		Limit:     limit,
	})
	if err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	if list == nil {
		list = []notify.Delivery{}
	}
	deadLetters, _ := h.notifySvc.Store.CountDeadLetters(r.Context())
	httpx.WriteJSON(w, http.StatusOK, map[string]any{
		"data":            list,
		"deadLetterCount": deadLetters,
	})
}

func (h *Handler) retryNotificationDelivery(w http.ResponseWriter, r *http.Request) {
	if !h.requireNotify(w, r) {
		return
	}
	d, err := h.notifySvc.Store.RetryDeadLetter(r.Context(), chi.URLParam(r, "deliveryId"))
	if err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	httpx.WriteJSON(w, http.StatusOK, d)
}
