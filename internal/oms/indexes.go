package oms

import (
	"context"
	"errors"
	"net/http"
	"time"

	"github.com/go-chi/chi/v5"

	"github.com/acme/ontology/internal/objstore"
	"github.com/acme/ontology/internal/platform/apperr"
	"github.com/acme/ontology/internal/platform/httpx"
	"github.com/acme/ontology/internal/spec"
)

// IndexStatus is a declared index and how far its creation is.
type IndexStatus struct {
	Name          string            `json:"name"`
	ObjectType    string            `json:"objectType"`
	Fields        []spec.IndexField `json:"fields"`
	Status        string            `json:"status"`
	Attempts      int               `json:"attempts"`
	Error         *string           `json:"error,omitempty"`
	StartedAt     *time.Time        `json:"startedAt,omitempty"`
	FinishedAt    *time.Time        `json:"finishedAt,omitempty"`
	NextAttemptAt *time.Time        `json:"nextAttemptAt,omitempty"`
	Progress      *IndexProgress    `json:"progress,omitempty"`
}

// IndexProgress is what PostgreSQL reports about a running build. Every phase counts from zero.
type IndexProgress struct {
	Phase string `json:"phase"`
	Unit  string `json:"unit,omitempty"` // blocks, rows or transactions
	Done  int64  `json:"done"`
	Total int64  `json:"total"`
}

// ListIndexes returns the indexes that ont declares. One that the builder has not seen yet is PENDING.
func (s *Store) ListIndexes(ctx context.Context, ont *spec.CompiledOntology) ([]IndexStatus, error) {
	declared, err := objstore.DeclaredIndexes(ont)
	if err != nil {
		return nil, err
	}
	out := make([]IndexStatus, len(declared))
	names, at := make([]string, len(declared)), map[string]int{}
	for i, ix := range declared {
		names[i], at[ix.Name] = ix.Name, i
		out[i] = IndexStatus{Name: ix.Name, ObjectType: ix.ObjectType, Fields: ix.Declared.Fields, Status: IndexPending}
	}
	rows, err := s.db.Query(ctx, `SELECT o.name, o.status, o.attempts, nullif(o.error, ''), o.started_at, o.finished_at,
  CASE WHEN o.status IN ('PENDING', 'FAILED') THEN o.next_attempt_at END,
  p.phase, p.blocks_done, p.blocks_total, p.tuples_done, p.tuples_total, p.lockers_done, p.lockers_total
FROM oms.object_index o LEFT JOIN pg_stat_progress_create_index p ON o.status = 'BUILDING' AND p.pid = o.builder_pid
WHERE o.name = ANY($1)`, names)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var name string
		var st IndexStatus
		var phase *string
		var blocks, tuples, lockers [2]*int64
		if err := rows.Scan(&name, &st.Status, &st.Attempts, &st.Error, &st.StartedAt, &st.FinishedAt, &st.NextAttemptAt, &phase,
			&blocks[0], &blocks[1], &tuples[0], &tuples[1], &lockers[0], &lockers[1]); err != nil {
			return nil, err
		}
		if phase != nil {
			st.Progress = &IndexProgress{Phase: *phase}
			for _, c := range []struct {
				unit  string
				count [2]*int64
			}{{"transactions", lockers}, {"rows", tuples}, {"blocks", blocks}} {
				if c.count[0] != nil && c.count[1] != nil && *c.count[1] > 0 {
					st.Progress.Unit, st.Progress.Done, st.Progress.Total = c.unit, *c.count[0], *c.count[1]
					break
				}
			}
		}
		d := out[at[name]]
		st.Name, st.ObjectType, st.Fields = d.Name, d.ObjectType, d.Fields
		out[at[name]] = st
	}
	return out, rows.Err()
}

// SetIndexBuilder makes publishing and activating versions wake b.
func (s *Service) SetIndexBuilder(b *IndexBuilder) { s.indexes = b }

// RetryIndex makes the builder try a failed index of the active version again now.
func (s *Service) RetryIndex(ctx context.Context, ontology, name string) (*IndexStatus, error) {
	ont, err := s.store.GetActiveCompiled(ctx, ontology)
	if err != nil {
		return nil, notPublished(err, ontology)
	}
	find := func() (*IndexStatus, error) {
		list, err := s.store.ListIndexes(ctx, ont)
		if err != nil {
			return nil, err
		}
		for i := range list {
			if list[i].Name == name {
				return &list[i], nil
			}
		}
		return nil, apperr.NotFound("the active version of %q declares no index %q", ontology, name)
	}
	if _, err := find(); err != nil {
		return nil, err
	}
	if _, err := s.store.db.Exec(ctx, `UPDATE oms.object_index SET status = 'PENDING', error = '', next_attempt_at = now()
WHERE name = $1 AND status IN ('PENDING', 'FAILED')`, name); err != nil {
		return nil, err
	}
	s.indexes.Wake()
	return find()
}

func notPublished(err error, ontology string) error {
	if errors.Is(err, ErrNoActive) {
		return apperr.NotFound("ontology %q has no active version", ontology)
	}
	return err
}

func (h *Handler) listIndexes(w http.ResponseWriter, r *http.Request) {
	ontology := chi.URLParam(r, "ont")
	ont, err := h.store.GetActiveCompiled(r.Context(), ontology)
	if err != nil {
		httpx.WriteError(w, r, notPublished(err, ontology))
		return
	}
	list, err := h.store.ListIndexes(r.Context(), ont)
	if err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	if !h.isOwner(r) {
		for i := range list {
			list[i].Error = nil
		}
	}
	httpx.WriteJSON(w, http.StatusOK, map[string]any{"ontology": ont.APIName, "version": ont.Version, "indexes": list})
}

func (h *Handler) retryIndex(w http.ResponseWriter, r *http.Request) {
	st, err := h.svc.RetryIndex(r.Context(), chi.URLParam(r, "ont"), chi.URLParam(r, "index"))
	if err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	httpx.WriteJSON(w, http.StatusOK, st)
}
