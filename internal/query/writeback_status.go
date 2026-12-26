package query

import (
	"context"
	"net/http"
	"sort"
	"strings"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/acme/ontology/internal/authz"
	"github.com/acme/ontology/internal/objstore"
	"github.com/acme/ontology/internal/platform/apperr"
	"github.com/acme/ontology/internal/platform/httpx"
	"github.com/acme/ontology/internal/spec"
	"github.com/acme/ontology/internal/tenant"
)

// MaxWritebackStatusBatchPKs caps a single batch writeback-status lookup.
const MaxWritebackStatusBatchPKs = 200

// Writeback status values returned by query endpoints (including virtual Scenario staging status).
const (
	WritebackStatusPending          = "PENDING"
	WritebackStatusSynced           = "SYNCED"
	WritebackStatusRetrying         = "RETRYING"
	WritebackStatusFailedDLQ        = "FAILED_DLQ"
	WritebackStatusDiscarded        = "DISCARDED"
	WritebackStatusStagedInScenario = "STAGED_IN_SCENARIO"
)

// ObjectWritebackSinkStatus is the synchronization status of one object against one declared WritebackSink.
type ObjectWritebackSinkStatus struct {
	SinkName        string     `json:"sinkName"`
	Status          string     `json:"status"` // PENDING | SYNCED | RETRYING | FAILED_DLQ | DISCARDED | STAGED_IN_SCENARIO
	LastOutboxID    int64      `json:"lastOutboxId"`
	Attempts        int        `json:"attempts"`
	LastError       string     `json:"lastError,omitempty"`
	LastDeliveredAt *time.Time `json:"lastDeliveredAt,omitempty"`
	UpdatedAt       *time.Time `json:"updatedAt,omitempty"`
}

// ObjectWritebackStatus summarizes all external writeback sink statuses for one object.
type ObjectWritebackStatus struct {
	Ontology         string                      `json:"ontology"`
	ObjectType       string                      `json:"objectType"`
	PK               string                      `json:"pk"`
	OverallStatus    string                      `json:"overallStatus,omitempty"`
	StagedInScenario bool                        `json:"stagedInScenario,omitempty"`
	Sinks            []ObjectWritebackSinkStatus `json:"sinks"`
}

// BatchWritebackStatusRequest fetches writeback statuses for up to 200 PKs of one object type.
type BatchWritebackStatusRequest struct {
	ObjectType      string   `json:"objectType"`
	PKs             []string `json:"pks"`
	OntologyVersion *int64   `json:"ontologyVersion,omitempty"`
}

// BatchWritebackStatusResult maps visible object PKs to their ObjectWritebackStatus.
type BatchWritebackStatusResult struct {
	Ontology   string                           `json:"ontology"`
	ObjectType string                           `json:"objectType"`
	Results    map[string]ObjectWritebackStatus `json:"results"`
}

// WritebackStatusStore reads per-object writeback status rows from edits.object_writeback_status.
type WritebackStatusStore interface {
	ListObjectWritebackStatus(ctx context.Context, ontology, objectType string, pks []string) (map[string][]ObjectWritebackSinkStatus, error)
}

// PGWritebackStatusStore queries edits.object_writeback_status under PostgreSQL 19 strict RLS.
type PGWritebackStatusStore struct {
	Pool *pgxpool.Pool
}

// NewPGWritebackStatusStore constructs a PGWritebackStatusStore backed by pool.
func NewPGWritebackStatusStore(pool *pgxpool.Pool) *PGWritebackStatusStore {
	if pool == nil {
		return nil
	}
	return &PGWritebackStatusStore{Pool: pool}
}

// ListObjectWritebackStatus loads status rows for (ontology, objectType, pks) inside the active tenant transaction.
func (s *PGWritebackStatusStore) ListObjectWritebackStatus(ctx context.Context, ontology, objectType string, pks []string) (map[string][]ObjectWritebackSinkStatus, error) {
	out := make(map[string][]ObjectWritebackSinkStatus, len(pks))
	if s == nil || s.Pool == nil || len(pks) == 0 {
		return out, nil
	}
	orgID := tenant.OrgFrom(ctx)
	err := tenant.WithReadTx(ctx, s.Pool, func(tx pgx.Tx) error {
		rows, err := tx.Query(ctx, `
SELECT pk, sink_name, status, last_outbox_id, attempts, last_error, last_delivered_at, updated_at
FROM edits.object_writeback_status
WHERE org_id = $1 AND ontology = $2 AND object_type = $3 AND pk = ANY($4)
ORDER BY pk, sink_name`, orgID, ontology, objectType, pks)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var pk string
			var item ObjectWritebackSinkStatus
			var updatedAt time.Time
			if err := rows.Scan(&pk, &item.SinkName, &item.Status, &item.LastOutboxID, &item.Attempts, &item.LastError, &item.LastDeliveredAt, &updatedAt); err != nil {
				return err
			}
			ts := updatedAt
			item.UpdatedAt = &ts
			out[pk] = append(out[pk], item)
		}
		return rows.Err()
	})
	return out, err
}

func writebackStatusSeverity(status string) int {
	switch status {
	case WritebackStatusFailedDLQ:
		return 6
	case WritebackStatusRetrying:
		return 5
	case WritebackStatusPending:
		return 4
	case WritebackStatusStagedInScenario:
		return 3
	case WritebackStatusDiscarded:
		return 2
	case WritebackStatusSynced:
		return 1
	default:
		return 0
	}
}

func computeOverallWritebackStatus(sinks []ObjectWritebackSinkStatus) string {
	best := ""
	bestRank := 0
	for _, s := range sinks {
		if r := writebackStatusSeverity(s.Status); r > bestRank {
			bestRank = r
			best = s.Status
		}
	}
	return best
}

func declaredSinksForObjectType(ont *spec.CompiledOntology, objectType string) []string {
	if ont == nil || len(ont.WritebackSinks) == 0 {
		return nil
	}
	var names []string
	for name, sink := range ont.WritebackSinks {
		if sink != nil && sink.Enabled && sink.ObjectType == objectType {
			names = append(names, name)
		}
	}
	sort.Strings(names)
	return names
}

func buildScenarioStagedStatus(ont *spec.CompiledOntology, objectType, pk string) ObjectWritebackStatus {
	sinkNames := declaredSinksForObjectType(ont, objectType)
	sinks := make([]ObjectWritebackSinkStatus, 0, len(sinkNames))
	for _, sn := range sinkNames {
		sinks = append(sinks, ObjectWritebackSinkStatus{
			SinkName: sn,
			Status:   WritebackStatusStagedInScenario,
		})
	}
	return ObjectWritebackStatus{
		Ontology:         ont.APIName,
		ObjectType:       objectType,
		PK:               pk,
		OverallStatus:    WritebackStatusStagedInScenario,
		StagedInScenario: true,
		Sinks:            sinks,
	}
}

func sanitizeWritebackEntries(entries []ObjectWritebackSinkStatus, includeErrors bool) []ObjectWritebackSinkStatus {
	if len(entries) == 0 {
		return []ObjectWritebackSinkStatus{}
	}
	out := make([]ObjectWritebackSinkStatus, len(entries))
	for i, item := range entries {
		if !includeErrors {
			item.LastError = ""
		}
		out[i] = item
	}
	return out
}

// GetObjectWritebackStatus returns external writeback status for one object after verifying read visibility.
// Non-administrators receive status enums and timestamps with raw lastError stripped.
func (s *Service) GetObjectWritebackStatus(ctx context.Context, c Caller, version *int64, typ, pk string) (*ObjectWritebackStatus, int64, error) {
	ctx = s.withBranchMain(callerCtx(ctx, c))
	if _, ver, err := s.Get(ctx, c, version, typ, pk); err != nil {
		return nil, 0, err
	} else {
		ont, err := s.ontology(ctx, &ver)
		if err != nil {
			return nil, 0, err
		}
		if ov := objstore.ScenarioOverlayFromContext(ctx); ov != nil {
			if _, staged := ov.Objects[typ][pk]; staged {
				res := buildScenarioStagedStatus(ont, typ, pk)
				return &res, ont.Version, nil
			}
		}
		var rows []ObjectWritebackSinkStatus
		if s.WritebackStatus != nil {
			m, err := s.WritebackStatus.ListObjectWritebackStatus(ctx, ont.APIName, typ, []string{pk})
			if err != nil {
				return nil, 0, queryErr(err)
			}
			rows = m[pk]
		}
		sinks := sanitizeWritebackEntries(rows, isSecurityExplainAdmin(c))
		res := &ObjectWritebackStatus{
			Ontology:      ont.APIName,
			ObjectType:    typ,
			PK:            pk,
			OverallStatus: computeOverallWritebackStatus(sinks),
			Sinks:         sinks,
		}
		return res, ont.Version, nil
	}
}

// BatchObjectWritebackStatus returns external writeback statuses for visible objects among req.PKs.
// Invisible or missing PKs are omitted to avoid existence side-channels; non-admins have lastError stripped.
func (s *Service) BatchObjectWritebackStatus(ctx context.Context, c Caller, req BatchWritebackStatusRequest) (*BatchWritebackStatusResult, int64, error) {
	ctx = s.withBranchMain(callerCtx(ctx, c))
	typ := strings.TrimSpace(req.ObjectType)
	if typ == "" {
		return nil, 0, apperr.BadRequest("INVALID_REQUEST", "objectType is required")
	}
	if len(req.PKs) > MaxWritebackStatusBatchPKs {
		return nil, 0, apperr.BadRequest("INVALID_BATCH", "at most %d pks are allowed per writeback-status batch request", MaxWritebackStatusBatchPKs)
	}
	ont, err := s.ontology(ctx, req.OntologyVersion)
	if err != nil {
		return nil, 0, err
	}
	ot, err := objectType(ont, typ)
	if err != nil {
		return nil, 0, err
	}

	res := &BatchWritebackStatusResult{
		Ontology:   ont.APIName,
		ObjectType: typ,
		Results:    map[string]ObjectWritebackStatus{},
	}
	if len(req.PKs) == 0 || !authz.ObjectTypePermittedByMarkings(ot, c.Markings) {
		return res, ont.Version, nil
	}

	dedup := make([]string, 0, len(req.PKs))
	seen := make(map[string]bool, len(req.PKs))
	for _, raw := range req.PKs {
		pk := strings.TrimSpace(raw)
		if pk != "" && !seen[pk] {
			seen[pk] = true
			dedup = append(dedup, pk)
		}
	}
	if len(dedup) == 0 {
		return res, ont.Version, nil
	}

	visMap, err := s.linkedVisFor(ctx, c, ont, ot, nil, nil)
	if err != nil {
		return nil, 0, err
	}
	found, err := s.getObjects(ctx, ont, ot, dedup, visMap)
	if err != nil {
		return nil, 0, queryErr(err)
	}

	ov := objstore.ScenarioOverlayFromContext(ctx)
	mainlinePKs := make([]string, 0, len(dedup))
	for _, pk := range dedup {
		ref := objstore.ObjectRef{Type: typ, PK: pk}
		o := found[ref]
		if o == nil {
			continue
		}
		ok, verr := s.visibleObject(ctx, c, ot, o)
		if verr != nil {
			return nil, 0, verr
		}
		if !ok {
			continue
		}
		if ov != nil {
			if _, staged := ov.Objects[typ][pk]; staged {
				res.Results[pk] = buildScenarioStagedStatus(ont, typ, pk)
				continue
			}
		}
		mainlinePKs = append(mainlinePKs, pk)
	}

	includeErrs := isSecurityExplainAdmin(c)
	var byPK map[string][]ObjectWritebackSinkStatus
	if len(mainlinePKs) > 0 && s.WritebackStatus != nil {
		var lerr error
		byPK, lerr = s.WritebackStatus.ListObjectWritebackStatus(ctx, ont.APIName, typ, mainlinePKs)
		if lerr != nil {
			return nil, 0, queryErr(lerr)
		}
	}
	for _, pk := range mainlinePKs {
		sinks := sanitizeWritebackEntries(byPK[pk], includeErrs)
		res.Results[pk] = ObjectWritebackStatus{
			Ontology:      ont.APIName,
			ObjectType:    typ,
			PK:            pk,
			OverallStatus: computeOverallWritebackStatus(sinks),
			Sinks:         sinks,
		}
	}
	return res, ont.Version, nil
}

func (h *Handler) getObjectWritebackStatus(w http.ResponseWriter, r *http.Request) {
	c, ok := h.caller(w, r)
	if !ok {
		return
	}
	ver, err := versionParam(r)
	if err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	res, ontVer, err := h.Service.GetObjectWritebackStatus(r.Context(), c, ver, chi.URLParam(r, "type"), chi.URLParam(r, "pk"))
	if err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	setVersion(w, ontVer)
	httpx.WriteJSON(w, http.StatusOK, res)
}

func (h *Handler) batchObjectWritebackStatus(w http.ResponseWriter, r *http.Request) {
	c, ok := h.caller(w, r)
	if !ok {
		return
	}
	var req BatchWritebackStatusRequest
	if err := httpx.DecodeJSON(r, &req); err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	res, ontVer, err := h.Service.BatchObjectWritebackStatus(r.Context(), c, req)
	if err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	setVersion(w, ontVer)
	httpx.WriteJSON(w, http.StatusOK, res)
}
