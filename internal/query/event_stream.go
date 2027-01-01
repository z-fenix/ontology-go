package query

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/acme/ontology/internal/eventsub"
	"github.com/acme/ontology/internal/objstore"
	"github.com/acme/ontology/internal/platform/apperr"
	"github.com/acme/ontology/internal/platform/httpx"
	"github.com/acme/ontology/internal/serviceprincipal"
	"github.com/acme/ontology/internal/spec"
	"github.com/acme/ontology/internal/tenant"
)

const eventStreamKeepaliveInterval = 20 * time.Second
const eventStreamPollInterval = 500 * time.Millisecond

func (s *Service) eventStreamPGPool() *pgxpool.Pool {
	if s == nil {
		return nil
	}
	if s.EventStreamPool != nil {
		return s.EventStreamPool
	}
	if st, ok := s.Store.(*objstore.Store); ok && st != nil {
		return st.Pool()
	}
	return nil
}

func (s *Service) eventStreamEvaluator() eventsub.Evaluator {
	var cc eventsub.CompassChecker
	if s.Compass != nil {
		cc = s.Compass
	}
	return eventsub.Evaluator{
		Authorizer: s.Authz,
		Clearances: s.Clearances,
		Compass:    cc,
	}
}

func callerToProfile(c Caller) *serviceprincipal.Profile {
	return &serviceprincipal.Profile{
		ID:         c.ID,
		Username:   c.ID,
		OrgID:      c.OrgID,
		Email:      c.Email,
		Department: c.Department,
		Groups:     append([]string(nil), c.Groups...),
		Roles:      append([]string(nil), c.Roles...),
		Clearance:  c.Clearance,
		Markings:   append([]string(nil), c.Markings...),
		Purposes:   append([]string(nil), c.AuthorizedPurposes...),
		Attributes: c.Attributes,
	}
}

func (s *Service) resolveEventSubscription(ctx context.Context, name string) (*spec.CompiledOntology, *spec.EventSubscription, error) {
	ont, err := s.Ontologies.Active(ctx)
	if err != nil {
		return nil, nil, err
	}
	sub := ont.EventSubscriptions[strings.TrimSpace(name)]
	if sub == nil {
		return nil, nil, apperr.New(http.StatusNotFound, "SUBSCRIPTION_NOT_FOUND",
			"event subscription %q is not declared in ontology %q", name, ont.APIName)
	}
	if !sub.Enabled {
		return nil, nil, apperr.New(http.StatusConflict, "SUBSCRIPTION_DISABLED",
			"event subscription %q is disabled", name)
	}
	return ont, sub, nil
}

// PullEventSubscription pulls one security-trimmed CloudEvents 1.0 batch for caller.
func (s *Service) PullEventSubscription(ctx context.Context, c Caller, subName string, req eventsub.PullRequest) (*eventsub.PullResponse, error) {
	ctx = callerCtx(ctx, c)
	ont, sub, err := s.resolveEventSubscription(ctx, subName)
	if err != nil {
		return nil, err
	}
	pool := s.eventStreamPGPool()
	if pool == nil {
		return nil, apperr.New(http.StatusServiceUnavailable, "EVENT_STREAM_UNAVAILABLE", "PostgreSQL pool is not configured for event streams")
	}
	principals := s.ServicePrincipals
	if principals == nil {
		principals = serviceprincipal.NewPGResolver(pool)
	}
	return eventsub.PullBatch(
		ctx,
		pool,
		principals,
		s.eventStreamEvaluator(),
		s.ReadAudit,
		ont,
		sub,
		callerToProfile(c),
		c.AuthorizedPurposesForOntology(ont.APIName),
		req,
	)
}

// AckEventSubscription monotonically advances the consumer-group cursor for subName.
func (s *Service) AckEventSubscription(ctx context.Context, c Caller, subName, consumerGroup string, lastOutboxID, deliveredDelta int64) (eventsub.ConsumerCursor, error) {
	ctx = callerCtx(ctx, c)
	ont, sub, err := s.resolveEventSubscription(ctx, subName)
	if err != nil {
		return eventsub.ConsumerCursor{}, err
	}
	pool := s.eventStreamPGPool()
	if pool == nil {
		return eventsub.ConsumerCursor{}, apperr.New(http.StatusServiceUnavailable, "EVENT_STREAM_UNAVAILABLE", "PostgreSQL pool is not configured for event streams")
	}
	principals := s.ServicePrincipals
	if principals == nil {
		principals = serviceprincipal.NewPGResolver(pool)
	}
	if _, err := principals.ResolveGranted(ctx, ont.APIName, sub.PrincipalID); err != nil {
		return eventsub.ConsumerCursor{}, apperr.New(http.StatusForbidden, "SERVICE_PRINCIPAL_NOT_GRANTED", "subscription service principal %q is inactive or not granted", sub.PrincipalID)
	}
	return eventsub.AckConsumerCursor(ctx, pool, ont.APIName, sub.APIName, consumerGroup, lastOutboxID, deliveredDelta, c.ID)
}

func (h *Handler) pullEventSubscription(w http.ResponseWriter, r *http.Request) {
	c, ok := trustedCallerFromContext(r.Context())
	if !ok {
		httpx.WriteError(w, r, apperr.New(http.StatusUnauthorized, "UNAUTHENTICATED", "authentication required"))
		return
	}
	name := chi.URLParam(r, "name")
	var req eventsub.PullRequest
	if r.Body != nil && r.ContentLength != 0 {
		if err := httpx.DecodeJSON(r, &req); err != nil {
			httpx.WriteError(w, r, err)
			return
		}
	}
	res, err := h.Service.PullEventSubscription(r.Context(), c, name, req)
	if err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	httpx.WriteJSON(w, http.StatusOK, res)
}

func (h *Handler) ackEventSubscription(w http.ResponseWriter, r *http.Request) {
	c, ok := trustedCallerFromContext(r.Context())
	if !ok {
		httpx.WriteError(w, r, apperr.New(http.StatusUnauthorized, "UNAUTHENTICATED", "authentication required"))
		return
	}
	name := chi.URLParam(r, "name")
	var req struct {
		ConsumerGroup  string `json:"consumerGroup"`
		LastOutboxID   int64  `json:"lastOutboxId"`
		DeliveredCount int64  `json:"deliveredCount"`
	}
	if err := httpx.DecodeJSON(r, &req); err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	cur, err := h.Service.AckEventSubscription(r.Context(), c, name, req.ConsumerGroup, req.LastOutboxID, req.DeliveredCount)
	if err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	httpx.WriteJSON(w, http.StatusOK, cur)
}

func (h *Handler) streamEventSubscription(w http.ResponseWriter, r *http.Request) {
	c, ok := trustedCallerFromContext(r.Context())
	if !ok {
		httpx.WriteError(w, r, apperr.New(http.StatusUnauthorized, "UNAUTHENTICATED", "authentication required"))
		return
	}
	name := chi.URLParam(r, "name")
	ctx := callerCtx(r.Context(), c)
	if c.OrgID != "" {
		ctx = tenant.WithOrg(ctx, c.OrgID)
	}

	cg, err := eventsub.NormalizeConsumerGroup(r.URL.Query().Get("consumerGroup"))
	if err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	var cursorPtr *int64
	if rawLast := strings.TrimSpace(r.Header.Get("Last-Event-ID")); rawLast != "" {
		id, perr := strconv.ParseInt(rawLast, 10, 64)
		if perr != nil || id < 0 {
			httpx.WriteError(w, r, apperr.BadRequest("INVALID_LAST_EVENT_ID", "Last-Event-ID must be a non-negative integer outbox ID"))
			return
		}
		cursorPtr = &id
	} else if rawAfter := strings.TrimSpace(r.URL.Query().Get("afterOutboxId")); rawAfter != "" {
		id, perr := strconv.ParseInt(rawAfter, 10, 64)
		if perr != nil || id < 0 {
			httpx.WriteError(w, r, apperr.BadRequest("INVALID_CURSOR", "afterOutboxId must be a non-negative integer"))
			return
		}
		cursorPtr = &id
	}
	once := strings.EqualFold(strings.TrimSpace(r.URL.Query().Get("once")), "true")

	// Pre-flight validate subscription & service principal BEFORE switching to 200 text/event-stream.
	initialBatch, err := h.Service.PullEventSubscription(ctx, c, name, eventsub.PullRequest{
		ConsumerGroup: cg,
		AfterOutboxID: cursorPtr,
		Limit:         100,
	})
	if err != nil {
		httpx.WriteError(w, r, err)
		return
	}

	flusher, ok := w.(http.Flusher)
	if !ok {
		httpx.WriteError(w, r, apperr.New(http.StatusInternalServerError, "STREAMING_UNSUPPORTED", "HTTP response writer does not support streaming"))
		return
	}
	w.Header().Set("Content-Type", "text/event-stream; charset=utf-8")
	w.Header().Set("Cache-Control", "no-cache")
	w.Header().Set("Connection", "keep-alive")
	w.Header().Set("X-Accel-Buffering", "no")
	w.WriteHeader(http.StatusOK)

	_, _ = fmt.Fprint(w, ": connected\n\n")
	flusher.Flush()

	writeEvents := func(batch *eventsub.PullResponse) {
		for _, ev := range batch.Events {
			raw, merr := json.Marshal(ev)
			if merr != nil {
				continue
			}
			_, _ = fmt.Fprintf(w, "id: %d\nevent: %s\ndata: %s\n\n", ev.OutboxID, ev.Type, string(raw))
			flusher.Flush()
		}
	}

	writeEvents(initialBatch)
	cursor := initialBatch.NextCursor
	if once {
		return
	}

	var wakeCh <-chan struct{}
	if watcher, ok := h.Service.Outbox.(*PGOutboxWatcher); ok && watcher != nil {
		ch := make(chan struct{}, 1)
		watcher.mu.Lock()
		watcher.subs[ch] = struct{}{}
		watcher.mu.Unlock()
		defer func() {
			watcher.mu.Lock()
			delete(watcher.subs, ch)
			watcher.mu.Unlock()
		}()
		wakeCh = ch
	}

	pollTicker := time.NewTicker(eventStreamPollInterval)
	defer pollTicker.Stop()
	keepaliveTicker := time.NewTicker(eventStreamKeepaliveInterval)
	defer keepaliveTicker.Stop()

	for {
		select {
		case <-ctx.Done():
			return
		case <-keepaliveTicker.C:
			_, _ = fmt.Fprint(w, ": keepalive\n\n")
			flusher.Flush()
		case <-wakeCh:
			curCopy := cursor
			batch, berr := h.Service.PullEventSubscription(ctx, c, name, eventsub.PullRequest{
				ConsumerGroup: cg,
				AfterOutboxID: &curCopy,
				Limit:         100,
			})
			if berr != nil {
				return
			}
			if batch.NextCursor > cursor {
				cursor = batch.NextCursor
			}
			writeEvents(batch)
		case <-pollTicker.C:
			curCopy := cursor
			batch, berr := h.Service.PullEventSubscription(ctx, c, name, eventsub.PullRequest{
				ConsumerGroup: cg,
				AfterOutboxID: &curCopy,
				Limit:         100,
			})
			if berr != nil {
				return
			}
			if batch.NextCursor > cursor {
				cursor = batch.NextCursor
			}
			writeEvents(batch)
		}
	}
}
