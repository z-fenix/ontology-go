package oms

import (
	"errors"
	"net/http"
	"strconv"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/jackc/pgx/v5"

	"github.com/acme/ontology/internal/eventsub"
	"github.com/acme/ontology/internal/platform/apperr"
	"github.com/acme/ontology/internal/platform/httpx"
	"github.com/acme/ontology/internal/serviceprincipal"
)

// SetEventSubscriptions attaches an optional direct eventsub.Engine (used in tests; in production
// OMS stays free of OpenFGA credentials and coordinates with automate-service via PG wake/polling).
func (h *Handler) SetEventSubscriptions(eng *eventsub.Engine) { h.eventSubs = eng }

func (h *Handler) listEventSubscriptions(w http.ResponseWriter, r *http.Request) {
	ont, err := h.loadForRead(r)
	if err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	pool, err := h.pgPool()
	if err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	subs, err := eventsub.ListSubscriptionStatuses(r.Context(), pool, ont)
	if err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	if !h.isOwner(r) {
		for i := range subs {
			subs[i].LastError = ""
			for j := range subs[i].Cursors {
				subs[i].Cursors[j].LastError = ""
			}
		}
	}
	httpx.WriteJSON(w, http.StatusOK, map[string]any{
		"ontology":      ont.APIName,
		"subscriptions": subs,
	})
}

func (h *Handler) runEventSubscriptions(w http.ResponseWriter, r *http.Request) {
	ont, err := h.loadForRead(r)
	if err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	pool, err := h.pgPool()
	if err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	if h.eventSubs != nil {
		res, err := h.eventSubs.FlushOntology(r.Context(), ont)
		if err != nil {
			httpx.WriteError(w, r, err)
			return
		}
		subs, _ := eventsub.ListSubscriptionStatuses(r.Context(), pool, ont)
		httpx.WriteJSON(w, http.StatusOK, map[string]any{
			"ontology":      ont.APIName,
			"caughtUp":      true,
			"delivered":     res.Delivered,
			"dropped":       res.Dropped,
			"deadLettered":  res.DeadLet,
			"subscriptions": subs,
		})
		return
	}

	targetOutboxID, err := eventsub.MaxOutboxID(r.Context(), pool, ont.APIName)
	if err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	_ = eventsub.NotifyWake(r.Context(), pool, ont.APIName)

	deadline := time.Now().Add(5 * time.Second)
	var subs []eventsub.SubscriptionStatus
	caughtUp := false
	for {
		subs, err = eventsub.ListSubscriptionStatuses(r.Context(), pool, ont)
		if err != nil {
			httpx.WriteError(w, r, err)
			return
		}
		caughtUp = true
		for _, s := range subs {
			if s.Enabled && s.Lag > 0 {
				caughtUp = false
				break
			}
		}
		if caughtUp || time.Now().After(deadline) {
			break
		}
		select {
		case <-r.Context().Done():
			httpx.WriteJSON(w, http.StatusOK, map[string]any{
				"ontology":       ont.APIName,
				"targetOutboxId": targetOutboxID,
				"caughtUp":       caughtUp,
				"subscriptions":  subs,
			})
			return
		case <-time.After(100 * time.Millisecond):
		}
	}
	httpx.WriteJSON(w, http.StatusOK, map[string]any{
		"ontology":       ont.APIName,
		"targetOutboxId": targetOutboxID,
		"caughtUp":       caughtUp,
		"subscriptions":  subs,
	})
}

func (h *Handler) listEventSubscriptionDLQ(w http.ResponseWriter, r *http.Request) {
	pool, err := h.pgPool()
	if err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	limit, _ := strconv.Atoi(r.URL.Query().Get("limit"))
	items, err := eventsub.ListDLQ(r.Context(), pool, chi.URLParam(r, "ont"), r.URL.Query().Get("status"), limit)
	if err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	httpx.WriteJSON(w, http.StatusOK, map[string]any{"entries": items})
}

func (h *Handler) getEventSubscriptionSchema(w http.ResponseWriter, r *http.Request) {
	ont, err := h.loadForRead(r)
	if err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	subName := chi.URLParam(r, "name")
	sub := ont.EventSubscriptions[subName]
	if sub == nil {
		httpx.WriteError(w, r, apperr.NotFound("event subscription %q not found in ontology %q", subName, ont.APIName))
		return
	}
	var sp *serviceprincipal.Profile
	if pool, perr := h.pgPool(); perr == nil && pool != nil {
		if prof, serr := serviceprincipal.NewPGResolver(pool).ResolveGranted(r.Context(), ont.APIName, sub.PrincipalID); serr == nil {
			sp = prof
		}
	}
	res, err := eventsub.BuildSubscriptionJSONSchema(ont, sub, sp)
	if err != nil {
		httpx.WriteError(w, r, apperr.BadRequest("EVENT_SUBSCRIPTION_SCHEMA_FAILED", "%v", err))
		return
	}
	httpx.WriteJSON(w, http.StatusOK, res)
}

func (h *Handler) replayEventSubscriptionDLQ(w http.ResponseWriter, r *http.Request) {
	ont, err := h.loadForRead(r)
	if err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	pool, err := h.pgPool()
	if err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	id, err := eventsub.ParseDLQID(chi.URLParam(r, "id"))
	if err != nil {
		httpx.WriteError(w, r, apperr.BadRequest("INVALID_ID", "%s", err.Error()))
		return
	}
	if h.eventSubs != nil {
		entry, rerr := h.eventSubs.ReplayDLQ(r.Context(), ont, id)
		if errors.Is(rerr, pgx.ErrNoRows) {
			httpx.WriteError(w, r, apperr.NotFound("event subscription DLQ entry %d not found", id))
			return
		}
		if rerr != nil && entry == nil {
			httpx.WriteError(w, r, rerr)
			return
		}
		httpx.WriteJSON(w, http.StatusOK, map[string]any{
			"entry":  entry,
			"status": entry.Status,
		})
		return
	}

	entry, err := eventsub.RequestReplayDLQ(r.Context(), pool, ont.APIName, id)
	if errors.Is(err, pgx.ErrNoRows) {
		httpx.WriteError(w, r, apperr.NotFound("event subscription DLQ entry %d not found", id))
		return
	}
	if err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	if entry.Status != eventsub.DLQStatusReplayRequested {
		httpx.WriteJSON(w, http.StatusOK, map[string]any{
			"entry":  entry,
			"status": entry.Status,
		})
		return
	}

	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		select {
		case <-r.Context().Done():
			httpx.WriteJSON(w, http.StatusAccepted, map[string]any{
				"entry":           entry,
				"queuedForReplay": true,
				"status":          entry.Status,
			})
			return
		case <-time.After(100 * time.Millisecond):
		}
		cur, gerr := eventsub.GetDLQ(r.Context(), pool, ont.APIName, id)
		if gerr != nil {
			break
		}
		entry = cur
		if cur.Status != eventsub.DLQStatusReplayRequested {
			httpx.WriteJSON(w, http.StatusOK, map[string]any{
				"entry":  cur,
				"status": cur.Status,
			})
			return
		}
	}
	httpx.WriteJSON(w, http.StatusAccepted, map[string]any{
		"entry":           entry,
		"queuedForReplay": true,
		"status":          entry.Status,
	})
}

func (h *Handler) discardEventSubscriptionDLQ(w http.ResponseWriter, r *http.Request) {
	pool, err := h.pgPool()
	if err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	id, err := eventsub.ParseDLQID(chi.URLParam(r, "id"))
	if err != nil {
		httpx.WriteError(w, r, apperr.BadRequest("INVALID_ID", "%s", err.Error()))
		return
	}
	entry, err := eventsub.DiscardDLQ(r.Context(), pool, chi.URLParam(r, "ont"), id)
	if errors.Is(err, pgx.ErrNoRows) {
		httpx.WriteError(w, r, apperr.NotFound("event subscription DLQ entry %d not found", id))
		return
	}
	if err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	httpx.WriteJSON(w, http.StatusOK, map[string]any{
		"entry":  entry,
		"status": entry.Status,
	})
}
