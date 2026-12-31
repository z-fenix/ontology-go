package query

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/acme/ontology/internal/authz"
	"github.com/acme/ontology/internal/objstore"
	"github.com/acme/ontology/internal/platform/apperr"
	"github.com/acme/ontology/internal/platform/exactjson"
	"github.com/acme/ontology/internal/platform/httpx"
	"github.com/acme/ontology/internal/spec"
	"github.com/acme/ontology/internal/tenant"
)

// OutboxEvent represents one committed mutation in edits.outbox for Live ObjectSet SSE streams.
type OutboxEvent struct {
	Seq        int64
	OrgID      string
	Ontology   string
	ObjectType string
	PK         string
	Op         objstore.EditOp
	CreatedAt  time.Time
}

// WatchEvent is the JSON payload emitted over SSE for CREATED, UPDATED, or DELETED deltas.
type WatchEvent struct {
	Seq    int64       `json:"seq"`
	Op     string      `json:"op"` // CREATED | UPDATED | DELETED
	Type   string      `json:"type"`
	PK     string      `json:"pk"`
	Object *ObjectView `json:"object,omitempty"`
}

// OutboxWatcher supplies incremental outbox events and wakeup notifications for Live ObjectSet SSE.
type OutboxWatcher interface {
	LatestSeq(ctx context.Context, orgID, ontology string) (int64, error)
	ListAfter(ctx context.Context, orgID, ontology string, afterSeq int64, limit int) ([]OutboxEvent, error)
	Subscribe() (<-chan struct{}, func())
}

// PGOutboxWatcher reads edits.outbox under tenant RLS and fans out PG LISTEN onto_outbox notifications
// from a single shared background connection to all active SSE subscribers.
type PGOutboxWatcher struct {
	DB      *pgxpool.Pool
	Connect func(context.Context) (*pgx.Conn, error)

	mu   sync.Mutex
	subs map[chan struct{}]struct{}
}

// NewPGOutboxWatcher creates a PostgreSQL-backed OutboxWatcher.
func NewPGOutboxWatcher(pool *pgxpool.Pool, connect func(context.Context) (*pgx.Conn, error)) *PGOutboxWatcher {
	return &PGOutboxWatcher{
		DB:      pool,
		Connect: connect,
		subs:    map[chan struct{}]struct{}{},
	}
}

// Run maintains one persistent PG LISTEN connection and wakes subscribers on every onto_outbox notification.
func (w *PGOutboxWatcher) Run(ctx context.Context) {
	if w == nil || w.Connect == nil {
		return
	}
	for {
		if ctx.Err() != nil {
			return
		}
		if err := w.listenOnce(ctx); err != nil && ctx.Err() == nil {
			slog.WarnContext(ctx, "outbox watcher reconnecting", "err", err)
			select {
			case <-ctx.Done():
				return
			case <-time.After(2 * time.Second):
			}
		}
	}
}

func (w *PGOutboxWatcher) listenOnce(ctx context.Context) error {
	conn, err := w.Connect(ctx)
	if err != nil {
		return err
	}
	defer conn.Close(context.Background())
	if _, err := conn.Exec(ctx, "LISTEN "+objstore.OutboxNotifyChannel); err != nil {
		return err
	}
	for {
		if _, err := conn.WaitForNotification(ctx); err != nil {
			return err
		}
		w.notifyAll()
	}
}

func (w *PGOutboxWatcher) notifyAll() {
	w.mu.Lock()
	for ch := range w.subs {
		select {
		case ch <- struct{}{}:
		default:
		}
	}
	w.mu.Unlock()
}

func (w *PGOutboxWatcher) Subscribe() (<-chan struct{}, func()) {
	ch := make(chan struct{}, 1)
	w.mu.Lock()
	if w.subs == nil {
		w.subs = map[chan struct{}]struct{}{}
	}
	w.subs[ch] = struct{}{}
	w.mu.Unlock()
	return ch, func() {
		w.mu.Lock()
		delete(w.subs, ch)
		w.mu.Unlock()
	}
}

func (w *PGOutboxWatcher) LatestSeq(ctx context.Context, orgID, ontology string) (int64, error) {
	var seq int64
	err := tenant.WithReadTx(ctx, w.DB, func(tx pgx.Tx) error {
		return tx.QueryRow(ctx, `
SELECT COALESCE(MAX(id), 0) FROM edits.outbox
WHERE org_id = $1 AND ontology = $2 AND event_type = 'ObjectEdited'`, orgID, ontology).Scan(&seq)
	})
	return seq, err
}

func (w *PGOutboxWatcher) ListAfter(ctx context.Context, orgID, ontology string, afterSeq int64, limit int) ([]OutboxEvent, error) {
	if limit <= 0 || limit > 500 {
		limit = 200
	}
	var out []OutboxEvent
	err := tenant.WithReadTx(ctx, w.DB, func(tx pgx.Tx) error {
		rows, err := tx.Query(ctx, `
SELECT id, org_id, ontology, aggregate, aggregate_id, payload, created_at
FROM edits.outbox
WHERE org_id = $1 AND ontology = $2 AND event_type = 'ObjectEdited' AND id > $3
ORDER BY id ASC LIMIT $4`, orgID, ontology, afterSeq, limit)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var ev OutboxEvent
			var rawPayload []byte
			if err := rows.Scan(&ev.Seq, &ev.OrgID, &ev.Ontology, &ev.ObjectType, &ev.PK, &rawPayload, &ev.CreatedAt); err != nil {
				return err
			}
			var payload objstore.ObjectEditedPayload
			if len(rawPayload) > 0 {
				_ = exactjson.Unmarshal(rawPayload, &payload)
			}
			ev.Op = payload.Op
			if ev.Op == "" {
				ev.Op = objstore.OpModify
			}
			out = append(out, ev)
		}
		return rows.Err()
	})
	return out, err
}

// WatchObjectSetRequest configures a Live ObjectSet SSE subscription.
type WatchObjectSetRequest struct {
	ObjectSetID     string                 `json:"objectSetId,omitempty"`
	ObjectSet       *objstore.ObjectSetDef `json:"objectSet,omitempty"`
	LastEventID     int64                  `json:"lastEventId,omitempty"`
	OntologyVersion *int64                 `json:"ontologyVersion,omitempty"`
	Heartbeat       time.Duration          `json:"-"`
	PollInterval    time.Duration          `json:"-"`
	// Reauthorize returns the caller with the rights it has now, or an error once its credential has expired or was
	// revoked. It is asked every PollInterval and before changes are delivered. Nil keeps the caller as it is.
	Reauthorize func(ctx context.Context) (Caller, error) `json:"-"`
}

// WatchClosed is the payload of the last event of a stream that the service ends.
type WatchClosed struct {
	Code    string `json:"code"`
	Message string `json:"message"`
}

func (s *Service) resolveWatchTarget(ctx context.Context, c Caller, ont *spec.CompiledOntology, req WatchObjectSetRequest) (objstore.ObjectSetDef, map[string]bool, string, error) {
	var def objstore.ObjectSetDef
	if req.ObjectSetID != "" {
		expanded, err := s.expandObjectSet(ctx, ont.APIName, c, &objstore.ObjectSetDef{
			Ref: &objstore.RefObjectSet{ObjectSetID: req.ObjectSetID},
		}, 0, nil)
		if err != nil {
			return def, nil, "", err
		}
		def = *expanded
	} else if req.ObjectSet != nil {
		expanded, err := s.expandObjectSet(ctx, ont.APIName, c, req.ObjectSet, 0, nil)
		if err != nil {
			return def, nil, "", err
		}
		def = *expanded
	} else {
		return def, nil, "", apperr.BadRequest("INVALID_WATCH", "objectSetId or objectSet definition is required")
	}

	plan, err := objstore.InspectObjectSet(ont, &def, nil)
	if err != nil {
		return def, nil, "", queryErr(err)
	}
	for _, tname := range plan.Types {
		if err := s.checkObjectTypePurpose(ont, c, ont.ObjectTypes[tname]); err != nil {
			return def, nil, "", err
		}
	}
	targetTypes := map[string]bool{}
	targetLabel := plan.Target.Name
	if plan.Target.Kind == objstore.SetTargetObject {
		targetTypes[plan.Target.Name] = true
	} else {
		for name, ot := range ont.ObjectTypes {
			if ot != nil && ot.ImplementsInterface(plan.Target.Name) {
				targetTypes[name] = true
			}
		}
	}
	return def, targetTypes, targetLabel, nil
}

// WatchObjectSet streams CREATED / UPDATED / DELETED deltas matching def for caller c until ctx is cancelled, or until
// the caller may no longer read: the last event is then "closed".
func (s *Service) WatchObjectSet(ctx context.Context, c Caller, req WatchObjectSetRequest, emit func(event string, seq int64, payload any) error) error {
	base := ctx
	ctx = callerCtx(ctx, c)
	if s.Outbox == nil {
		return apperr.New(http.StatusNotImplemented, "WATCH_UNAVAILABLE", "live ObjectSet watch requires an outbox watcher")
	}
	ont, err := s.ontology(ctx, req.OntologyVersion)
	if err != nil {
		return err
	}
	def, targetTypes, targetLabel, err := s.resolveWatchTarget(ctx, c, ont, req)
	if err != nil {
		return err
	}

	orgID := tenant.OrgFrom(ctx)
	cursor := req.LastEventID
	if cursor <= 0 {
		latest, err := s.Outbox.LatestSeq(ctx, orgID, ont.APIName)
		if err != nil {
			return err
		}
		cursor = latest
	}

	if err := emit("ready", cursor, map[string]any{
		"cursor":      cursor,
		"ontology":    ont.APIName,
		"objectSetId": req.ObjectSetID,
		"targetType":  targetLabel,
	}); err != nil {
		return err
	}

	subCh, unsub := s.Outbox.Subscribe()
	defer unsub()

	pollInterval := req.PollInterval
	if pollInterval <= 0 {
		pollInterval = 3 * time.Second
	}
	heartbeatInterval := req.Heartbeat
	if heartbeatInterval <= 0 {
		heartbeatInterval = 15 * time.Second
	}

	pollTicker := time.NewTicker(pollInterval)
	defer pollTicker.Stop()
	hbTicker := time.NewTicker(heartbeatInterval)
	defer hbTicker.Stop()

	matchedBefore := map[string]bool{}

	// reauthorize applies the caller's present rights to whatever is read from here on.
	reauthorize := func() error {
		if req.Reauthorize == nil {
			return nil
		}
		now, err := req.Reauthorize(base)
		if err == nil && (now.ID != c.ID || now.OrgID != c.OrgID || now.Kind != c.Kind || now.OnBehalfOf != c.OnBehalfOf) {
			err = apperr.New(http.StatusUnauthorized, "UNAUTHENTICATED", "the credential now belongs to another identity")
		}
		if err != nil {
			return &watchClosed{err}
		}
		c = now
		// callerCtx keeps the markings already in the context when the caller has none left.
		ctx = callerCtx(objstore.WithCallerMarkings(base, c.Markings), c)
		return nil
	}

	drain := func() error {
		for {
			events, err := s.Outbox.ListAfter(ctx, orgID, ont.APIName, cursor, 200)
			if err != nil {
				return err
			}
			// After reading: what changed since the rights were withdrawn may be among the events.
			if err := reauthorize(); err != nil {
				return err
			}
			if len(events) == 0 {
				return nil
			}
			for _, ev := range events {
				cursor = ev.Seq
				if !targetTypes[ev.ObjectType] {
					continue
				}
				ot := ont.ObjectTypes[ev.ObjectType]
				if ot == nil || !authz.ObjectTypePermittedByMarkings(ot, c.Markings) {
					continue
				}
				key := ev.ObjectType + ":" + ev.PK
				if ev.Op == objstore.OpDelete {
					seen := matchedBefore[key]
					delete(matchedBefore, key)
					if !seen {
						if seen, err = s.couldSeeDeleted(ctx, c, ont, ot, ev.PK); err != nil {
							return err
						}
					}
					if !seen {
						continue
					}
					if err := emit("DELETED", ev.Seq, WatchEvent{
						Seq: ev.Seq, Op: "DELETED", Type: ev.ObjectType, PK: ev.PK,
					}); err != nil {
						return err
					}
					continue
				}

				view, matched, merr := s.matchWatchedObject(ctx, c, ont, def, ot, ev.PK)
				if merr != nil {
					continue
				}
				if !matched {
					if matchedBefore[key] {
						delete(matchedBefore, key)
						if err := emit("DELETED", ev.Seq, WatchEvent{
							Seq: ev.Seq, Op: "DELETED", Type: ev.ObjectType, PK: ev.PK,
						}); err != nil {
							return err
						}
					}
					continue
				}
				matchedBefore[key] = true
				evName := "UPDATED"
				if ev.Op == objstore.OpCreate {
					evName = "CREATED"
				}
				if err := emit(evName, ev.Seq, WatchEvent{
					Seq: ev.Seq, Op: evName, Type: ev.ObjectType, PK: ev.PK, Object: view,
				}); err != nil {
					return err
				}
			}
			if len(events) < 200 {
				return nil
			}
		}
	}

	end := func(err error) error {
		var closed *watchClosed
		if !errors.As(err, &closed) || base.Err() != nil {
			return err
		}
		reason := apperr.As(closed.err)
		if reason.HTTPStatus >= http.StatusInternalServerError {
			slog.WarnContext(base, "object set watch: the caller cannot be checked", "err", closed.err)
		}
		return emit("closed", cursor, WatchClosed{Code: reason.Code, Message: reason.Message})
	}

	// Immediate catch-up when resuming from Last-Event-ID.
	if req.LastEventID > 0 {
		if err := drain(); err != nil {
			return end(err)
		}
	}

	for {
		select {
		case <-base.Done():
			return nil
		case <-subCh:
			if err := drain(); err != nil {
				return end(err)
			}
		case <-pollTicker.C:
			if err := drain(); err != nil {
				return end(err)
			}
		case <-hbTicker.C:
			if err := emit("heartbeat", cursor, nil); err != nil {
				return err
			}
		}
	}
}

// watchClosed ends a stream because the caller may no longer read it.
type watchClosed struct{ err error }

func (e *watchClosed) Error() string { return e.err.Error() }
func (e *watchClosed) Unwrap() error { return e.err }

// matchWatchedObject checks if (ot, pk) satisfies the watched ObjectSet AST, tenant, OpenFGA, and Markings.
func (s *Service) matchWatchedObject(ctx context.Context, c Caller, ont *spec.CompiledOntology, def objstore.ObjectSetDef, ot *spec.ObjectType, pk string) (*ObjectView, bool, error) {
	// Fast path on SQL stores: intersect the watched ObjectSet AST with primaryKey == pk so every
	// ObjectSet combinator (filter, searchAround, union, intersect, subtract) and permission rule is evaluated identically.
	if _, isSQL := s.Store.(SetStore); isSQL {
		narrowed := objstore.ObjectSetDef{
			Filter: &objstore.FilterObjectSet{
				From:  def,
				Where: &objstore.Where{Eq: &objstore.Cmp{Field: ot.PrimaryKey, Value: pk}},
			},
		}
		ver := ont.Version
		page, err := s.ObjectSetSearch(ctx, c, ObjectSetSearchRequest{
			ObjectSet:       narrowed,
			PageSize:        1,
			OntologyVersion: &ver,
		})
		if err != nil {
			return nil, false, err
		}
		if len(page.Data) == 0 {
			return nil, false, nil
		}
		v := page.Data[0]
		return &v, true, nil
	}

	// In-memory store fallback (unit tests): fetch via Get (enforcing OpenFGA + Markings + redaction)
	// and evaluate simple ObjectSet filter predicates in memory.
	ver := ont.Version
	v, _, err := s.Get(ctx, c, &ver, ot.APIName, pk)
	if err != nil {
		return nil, false, nil
	}
	if !evalSimpleObjectSetFilter(callerCtx(ctx, c), ot, &def, v.Properties) {
		return nil, false, nil
	}
	return v, true, nil
}

// couldSeeDeleted reports whether the caller could see an object before it was deleted. Its own OpenFGA tuples
// may be gone already, so the relational scope of its last state counts as well.
func (s *Service) couldSeeDeleted(ctx context.Context, c Caller, ont *spec.CompiledOntology, ot *spec.ObjectType, pk string) (bool, error) {
	o, err := s.lastState(ctx, ont, ot, pk)
	if err != nil || o == nil {
		return false, err
	}
	if ok, err := s.visibleObject(ctx, c, ot, o); err != nil || ok {
		return ok, err
	}
	if ok, err := s.permitted(c, ot, o); err != nil || !ok {
		return false, err
	}
	vis := s.sqlVisibilityFor(ctx, c, ont, ot)
	if vis.scope == nil {
		return false, nil
	}
	return s.inScope(ctx, ont, o, *vis.scope)
}

// inScope evaluates a relational scope against the last state of an object.
func (s *Service) inScope(ctx context.Context, ont *spec.CompiledOntology, o *objstore.Object, sc objstore.RowScope) (bool, error) {
	text := func(prop string) string {
		if v := o.Props[prop]; v != nil {
			return fmt.Sprint(v)
		}
		return ""
	}
	switch {
	case sc.All, sc.None:
		return sc.All, nil
	case len(sc.Or) > 0:
		for _, ch := range sc.Or {
			if ok, err := s.inScope(ctx, ont, o, ch); err != nil || ok {
				return ok, err
			}
		}
		return false, nil
	case len(sc.And) > 0:
		for _, ch := range sc.And {
			if ok, err := s.inScope(ctx, ont, o, ch); err != nil || !ok {
				return false, err
			}
		}
		return true, nil
	case sc.Not != nil:
		ok, err := s.inScope(ctx, ont, o, *sc.Not)
		return err == nil && !ok, err
	case sc.PKIn != nil:
		return slices.Contains(sc.PKIn.PKs, o.Ref.PK), nil
	case sc.PropIn != nil:
		v := text(sc.PropIn.Property)
		return v != "" && slices.Contains(sc.PropIn.Values, v), nil
	case sc.Parent != nil:
		pk := text(sc.Parent.FKProperty)
		if pk == "" {
			return false, nil
		}
		sysCtx, cancel := tenantContext(ctx)
		defer cancel()
		parents, _, err := s.Store.Search(sysCtx, ont, sc.Parent.ParentType, objstore.SearchQuery{RestrictPKs: []string{pk}, Scope: &sc.Parent.Pred, Limit: 1})
		return len(parents) == 1, err
	}
	return false, nil
}

func evalSimpleObjectSetFilter(ctx context.Context, ot *spec.ObjectType, def *objstore.ObjectSetDef, props map[string]any) bool {
	if def == nil {
		return true
	}
	if def.Base != nil {
		return true
	}
	if def.Filter != nil {
		if !evalSimpleObjectSetFilter(ctx, ot, &def.Filter.From, props) {
			return false
		}
		if def.Filter.Where != nil {
			ok, err := evalWhereForActor(ctx, ot, props, def.Filter.Where)
			return err == nil && ok
		}
		return true
	}
	return true
}

// HTTP handlers for Live ObjectSet SSE watch.

func (h *Handler) watchObjectSetHandle(w http.ResponseWriter, r *http.Request) {
	h.serveWatchSSE(w, r, chi.URLParam(r, "objectSetId"))
}

func (h *Handler) watchObjectSetInline(w http.ResponseWriter, r *http.Request) {
	h.serveWatchSSE(w, r, "")
}

func (h *Handler) serveWatchSSE(w http.ResponseWriter, r *http.Request, objectSetID string) {
	c, ok := h.caller(w, r)
	if !ok {
		return
	}
	var req WatchObjectSetRequest
	if r.ContentLength > 0 {
		if err := decode(w, r, &req); err != nil {
			httpx.WriteError(w, r, err)
			return
		}
	}
	if objectSetID != "" {
		req.ObjectSetID = objectSetID
	}
	// Support Last-Event-ID header or ?lastEventId= query param for automatic browser/client resume.
	if req.LastEventID == 0 {
		raw := strings.TrimSpace(r.Header.Get("Last-Event-ID"))
		if raw == "" {
			raw = strings.TrimSpace(r.URL.Query().Get("lastEventId"))
		}
		if raw != "" {
			if n, err := strconv.ParseInt(raw, 10, 64); err == nil && n > 0 {
				req.LastEventID = n
			}
		}
	}

	// Validate up front before flushing SSE headers so 404/400/501 errors return normal JSON errors.
	if h.Service.Outbox == nil {
		httpx.WriteError(w, r, apperr.New(http.StatusNotImplemented, "WATCH_UNAVAILABLE", "live ObjectSet watch requires an outbox watcher"))
		return
	}
	if h.Auth != nil {
		req.Reauthorize = func(ctx context.Context) (Caller, error) {
			p, err := h.Auth.Authenticate(r.WithContext(ctx))
			return callerOf(p), err
		}
	}
	ctx := callerCtx(r.Context(), c)
	ont, err := h.Service.ontology(ctx, req.OntologyVersion)
	if err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	if _, _, _, err := h.Service.resolveWatchTarget(ctx, c, ont, req); err != nil {
		httpx.WriteError(w, r, err)
		return
	}

	flusher, ok := w.(http.Flusher)
	if !ok {
		httpx.WriteError(w, r, apperr.New(http.StatusInternalServerError, "STREAMING_UNSUPPORTED", "streaming not supported"))
		return
	}
	w.Header().Set("Content-Type", "text/event-stream")
	w.Header().Set("Cache-Control", "no-cache")
	w.Header().Set("Connection", "keep-alive")
	w.Header().Set("X-Accel-Buffering", "no")
	w.WriteHeader(http.StatusOK)
	flusher.Flush()

	_ = h.Service.WatchObjectSet(ctx, c, req, func(event string, seq int64, payload any) error {
		if event == "heartbeat" {
			if _, err := fmt.Fprint(w, ": heartbeat\n\n"); err != nil {
				return err
			}
			flusher.Flush()
			return nil
		}
		data, err := json.Marshal(payload)
		if err != nil {
			return err
		}
		if _, err := fmt.Fprintf(w, "event: %s\nid: %d\ndata: %s\n\n", event, seq, data); err != nil {
			return err
		}
		flusher.Flush()
		return nil
	})
}

// tenantContext keeps only the tenant of ctx: no caller markings, Restricted Views or scenario overlay.
func tenantContext(ctx context.Context) (context.Context, context.CancelFunc) {
	out, cancel := context.WithCancel(tenant.WithOrg(context.Background(), tenant.OrgFrom(ctx)))
	stop := context.AfterFunc(ctx, cancel)
	return out, func() { stop(); cancel() }
}
