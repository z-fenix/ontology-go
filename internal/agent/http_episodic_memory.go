package agent

import (
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/google/uuid"

	"github.com/acme/ontology/internal/audit"
	"github.com/acme/ontology/internal/authz"
	"github.com/acme/ontology/internal/tenant"
)

func (h *Handler) listEpisodicMemories(w http.ResponseWriter, r *http.Request, caller Caller) {
	if h.Runtime.Episodic == nil {
		writeJSON(w, http.StatusOK, map[string]any{"memories": []EpisodicMemory{}})
		return
	}
	ont := strings.TrimSpace(r.URL.Query().Get("ontology"))
	if ont != "" {
		if writeDenied(w, caller.mayUse(ont), "") {
			return
		}
	}
	limit, _ := strconv.Atoi(r.URL.Query().Get("limit"))
	if limit <= 0 {
		limit = 50
	}
	// Opportunistic TTL cleanup for this tenant.
	_, _ = h.Runtime.Episodic.PurgeExpiredEpisodicMemories(r.Context())

	list, err := h.Runtime.Episodic.ListEpisodicMemories(r.Context(), EpisodicMemoryFilter{
		Ontology:         ont,
		UserID:           caller.ID,
		Scope:            strings.TrimSpace(r.URL.Query().Get("scope")),
		AnchorObjectType: strings.TrimSpace(r.URL.Query().Get("anchorObjectType")),
		AnchorObjectPK:   strings.TrimSpace(r.URL.Query().Get("anchorObjectPk")),
		Query:            strings.TrimSpace(r.URL.Query().Get("q")),
		CallerMarkings:   caller.Markings,
		Limit:            limit,
	})
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]any{"errorCode": "EPISODIC_MEMORY_LIST_FAILED", "message": err.Error()})
		return
	}
	if list == nil {
		list = []EpisodicMemory{}
	}
	writeJSON(w, http.StatusOK, map[string]any{"memories": list})
}

func (h *Handler) createEpisodicMemory(w http.ResponseWriter, r *http.Request, caller Caller) {
	if h.Runtime.Episodic == nil {
		writeJSON(w, http.StatusServiceUnavailable, map[string]any{"errorCode": "EPISODIC_MEMORY_UNAVAILABLE", "message": "episodic memory store unavailable"})
		return
	}
	var in struct {
		Ontology         string   `json:"ontology"`
		Scope            string   `json:"scope"`
		AnchorObjectType string   `json:"anchorObjectType"`
		AnchorObjectPK   string   `json:"anchorObjectPk"`
		Summary          string   `json:"summary"`
		Content          string   `json:"content"`
		Tags             []string `json:"tags"`
		Markings         []string `json:"markings"`
		ReadMarkings     []string `json:"readMarkings"`
		Importance       float64  `json:"importance"`
		SessionID        string   `json:"sessionId"`
		SourceSessionID  string   `json:"sourceSessionId"`
		SourceTurnID     string   `json:"sourceTurnId"`
		TTLHours         int      `json:"ttlHours"`
		ExpiresAt        string   `json:"expiresAt"`
	}
	if err := json.NewDecoder(io.LimitReader(r.Body, 2<<20)).Decode(&in); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]any{"errorCode": "INVALID_JSON", "message": err.Error()})
		return
	}
	in.Ontology = strings.TrimSpace(in.Ontology)
	if in.Ontology == "" {
		writeJSON(w, http.StatusBadRequest, map[string]any{"errorCode": "INVALID_EPISODIC_MEMORY", "message": "ontology is required"})
		return
	}
	if writeDenied(w, caller.mayUse(in.Ontology), "") {
		return
	}
	in.Summary = strings.TrimSpace(in.Summary)
	in.Content = strings.TrimSpace(in.Content)
	if in.Summary == "" || in.Content == "" {
		writeJSON(w, http.StatusBadRequest, map[string]any{"errorCode": "INVALID_EPISODIC_MEMORY", "message": "summary and content are required"})
		return
	}

	// Monotonic marking inheritance: caller active markings ∪ session read objects/media markings ∪ explicit read/asset markings.
	inherited := authz.UnionMarkings(caller.Markings, authz.UnionMarkings(in.Markings, in.ReadMarkings))
	sessID := firstNonEmptyStr(in.SourceSessionID, in.SessionID)
	if sessID != "" && h.Runtime.Store != nil {
		if sess, err := h.Runtime.Store.GetSession(r.Context(), sessID); err == nil && sess != nil {
			if sess.ActorID == caller.ID || h.Runtime.isAdmin(caller) {
				inherited = authz.UnionMarkings(inherited, sess.Markings)
			}
		}
	}

	var expiresAt *time.Time
	if strings.TrimSpace(in.ExpiresAt) != "" {
		parsed, err := time.Parse(time.RFC3339, strings.TrimSpace(in.ExpiresAt))
		if err != nil {
			writeJSON(w, http.StatusBadRequest, map[string]any{"errorCode": "INVALID_EXPIRES_AT", "message": "expiresAt must be RFC3339 timestamp"})
			return
		}
		utc := parsed.UTC()
		expiresAt = &utc
	} else if in.TTLHours > 0 {
		t := time.Now().UTC().Add(time.Duration(in.TTLHours) * time.Hour)
		expiresAt = &t
	}

	saved, err := h.Runtime.Episodic.UpsertEpisodicMemory(r.Context(), EpisodicMemory{
		Ontology:         in.Ontology,
		UserID:           caller.ID,
		Scope:            in.Scope,
		AnchorObjectType: in.AnchorObjectType,
		AnchorObjectPK:   in.AnchorObjectPK,
		Summary:          in.Summary,
		Content:          in.Content,
		Tags:             in.Tags,
		Markings:         inherited,
		Importance:       in.Importance,
		SourceSessionID:  sessID,
		SourceTurnID:     strings.TrimSpace(in.SourceTurnID),
		ExpiresAt:        expiresAt,
	})
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]any{"errorCode": "EPISODIC_MEMORY_SAVE_FAILED", "message": err.Error()})
		return
	}
	writeJSON(w, http.StatusCreated, saved)
}

func (h *Handler) updateEpisodicMemory(w http.ResponseWriter, r *http.Request, caller Caller) {
	if h.Runtime.Episodic == nil {
		writeJSON(w, http.StatusServiceUnavailable, map[string]any{"errorCode": "EPISODIC_MEMORY_UNAVAILABLE", "message": "episodic memory store unavailable"})
		return
	}
	id := chi.URLParam(r, "id")
	old, err := h.Runtime.Episodic.GetEpisodicMemory(r.Context(), id)
	if errors.Is(err, ErrNotFound) {
		writeJSON(w, http.StatusNotFound, map[string]any{"errorCode": "EPISODIC_MEMORY_NOT_FOUND", "message": "episodic memory not found"})
		return
	}
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]any{"errorCode": "EPISODIC_MEMORY_GET_FAILED", "message": err.Error()})
		return
	}
	if old.UserID != caller.ID && !h.Runtime.isAdmin(caller) {
		writeDenied(w, forbidden("only the memory owner or an administrator may edit this episodic memory"), "FORBIDDEN")
		return
	}
	if !authz.SatisfiesMarkings(caller.Markings, old.Markings) {
		writeDenied(w, forbidden("caller markings do not satisfy episodic memory markings"), "MARKING_DENIED")
		return
	}

	var in struct {
		Summary    *string  `json:"summary"`
		Content    *string  `json:"content"`
		Tags       []string `json:"tags"`
		Markings   []string `json:"markings"`
		Importance *float64 `json:"importance"`
		ExpiresAt  *string  `json:"expiresAt"`
	}
	if err := json.NewDecoder(io.LimitReader(r.Body, 2<<20)).Decode(&in); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]any{"errorCode": "INVALID_JSON", "message": err.Error()})
		return
	}
	next := *old
	if in.Summary != nil && strings.TrimSpace(*in.Summary) != "" {
		next.Summary = strings.TrimSpace(*in.Summary)
	}
	if in.Content != nil && strings.TrimSpace(*in.Content) != "" {
		next.Content = strings.TrimSpace(*in.Content)
	}
	if in.Tags != nil {
		next.Tags = in.Tags
	}
	if in.Importance != nil && *in.Importance > 0 && *in.Importance <= 1 {
		next.Importance = *in.Importance
	}
	if in.ExpiresAt != nil {
		if strings.TrimSpace(*in.ExpiresAt) == "" {
			next.ExpiresAt = nil
		} else {
			parsed, perr := time.Parse(time.RFC3339, strings.TrimSpace(*in.ExpiresAt))
			if perr != nil {
				writeJSON(w, http.StatusBadRequest, map[string]any{"errorCode": "INVALID_EXPIRES_AT", "message": "expiresAt must be RFC3339 timestamp"})
				return
			}
			utc := parsed.UTC()
			next.ExpiresAt = &utc
		}
	}
	// Monotonic marking inheritance: existing markings are strictly preserved and unioned with caller + requested markings.
	next.Markings = authz.UnionMarkings(old.Markings, authz.UnionMarkings(caller.Markings, in.Markings))

	saved, err := h.Runtime.Episodic.UpsertEpisodicMemory(r.Context(), next)
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]any{"errorCode": "EPISODIC_MEMORY_UPDATE_FAILED", "message": err.Error()})
		return
	}
	writeJSON(w, http.StatusOK, saved)
}

func (h *Handler) deleteEpisodicMemory(w http.ResponseWriter, r *http.Request, caller Caller) {
	if h.Runtime.Episodic == nil {
		writeJSON(w, http.StatusServiceUnavailable, map[string]any{"errorCode": "EPISODIC_MEMORY_UNAVAILABLE", "message": "episodic memory store unavailable"})
		return
	}
	id := chi.URLParam(r, "id")
	old, err := h.Runtime.Episodic.GetEpisodicMemory(r.Context(), id)
	if errors.Is(err, ErrNotFound) {
		writeJSON(w, http.StatusNotFound, map[string]any{"errorCode": "EPISODIC_MEMORY_NOT_FOUND", "message": "episodic memory not found"})
		return
	}
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]any{"errorCode": "EPISODIC_MEMORY_GET_FAILED", "message": err.Error()})
		return
	}
	isSelf := old.UserID == caller.ID
	if !isSelf && !h.Runtime.isAdmin(caller) {
		writeDenied(w, forbidden("only the memory owner or an administrator may forget this episodic memory"), "ERASURE_FORBIDDEN")
		return
	}

	physical := strings.EqualFold(r.URL.Query().Get("physicalErase"), "true") || !isSelf
	if physical {
		just := audit.JustificationFromHeaders(r.Header)
		orgID := tenant.OrgFrom(r.Context())
		minLen := 12
		matchedPolicyID := ""
		var pgPool = func() *PGEpisodicMemoryStore {
			pg, _ := h.Runtime.Episodic.(*PGEpisodicMemoryStore)
			return pg
		}()
		if pgPool != nil && pgPool.Pool != nil {
			minLen, matchedPolicyID = audit.DataErasurePolicyRequirement(r.Context(), pgPool.Pool, orgID)
		}
		if len([]rune(strings.TrimSpace(just))) < minLen {
			writeJSON(w, http.StatusPreconditionRequired, map[string]any{
				"errorCode": "JUSTIFICATION_REQUIRED",
				"message":   "mandatory compliance justification (X-Justification) must be at least " + strconv.Itoa(minLen) + " characters to physically erase episodic memory",
			})
			return
		}
		if pgPool != nil && pgPool.Pool != nil {
			receiptID := "ers_" + strings.ReplaceAll(uuid.NewString(), "-", "")[:16]
			if err := audit.AppendDataErasureCheckpoint(
				r.Context(), pgPool.Pool, orgID, matchedPolicyID, caller.ID, caller.Roles,
				"EpisodicMemory", old.ID, "episodic_memory_physical_erase", strings.TrimSpace(just),
				map[string]any{"ontology": old.Ontology, "userId": old.UserID, "receiptId": receiptID},
			); err != nil {
				writeJSON(w, http.StatusInternalServerError, map[string]any{"errorCode": "CHECKPOINT_RECORD_FAILED", "message": err.Error()})
				return
			}
		}
	}

	if err := h.Runtime.Episodic.DeleteEpisodicMemory(r.Context(), id); err != nil {
		if errors.Is(err, ErrNotFound) {
			writeJSON(w, http.StatusNotFound, map[string]any{"errorCode": "EPISODIC_MEMORY_NOT_FOUND", "message": "episodic memory not found"})
			return
		}
		writeJSON(w, http.StatusInternalServerError, map[string]any{"errorCode": "EPISODIC_MEMORY_DELETE_FAILED", "message": err.Error()})
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"deleted": true, "id": id, "physicalErase": physical})
}

func (h *Handler) eraseEpisodicMemories(w http.ResponseWriter, r *http.Request, caller Caller) {
	if h.Runtime.Episodic == nil {
		writeJSON(w, http.StatusServiceUnavailable, map[string]any{"errorCode": "EPISODIC_MEMORY_UNAVAILABLE", "message": "episodic memory store unavailable"})
		return
	}
	if !h.Runtime.isAdmin(caller) {
		writeDenied(w, forbidden("bulk physical erasure of episodic memory requires administrator privileges"), "ERASURE_FORBIDDEN")
		return
	}
	var in struct {
		ID               string `json:"id"`
		UserID           string `json:"userId"`
		Ontology         string `json:"ontology"`
		AnchorObjectType string `json:"anchorObjectType"`
		AnchorObjectPK   string `json:"anchorObjectPk"`
		Justification    string `json:"justification"`
	}
	if err := json.NewDecoder(io.LimitReader(r.Body, 1<<20)).Decode(&in); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]any{"errorCode": "INVALID_JSON", "message": err.Error()})
		return
	}
	just := strings.TrimSpace(in.Justification)
	if just == "" {
		just = audit.JustificationFromHeaders(r.Header)
	}
	orgID := tenant.OrgFrom(r.Context())
	minLen := 12
	matchedPolicyID := ""
	pgStore, _ := h.Runtime.Episodic.(*PGEpisodicMemoryStore)
	if pgStore != nil && pgStore.Pool != nil {
		minLen, matchedPolicyID = audit.DataErasurePolicyRequirement(r.Context(), pgStore.Pool, orgID)
	}
	if len([]rune(just)) < minLen {
		writeJSON(w, http.StatusPreconditionRequired, map[string]any{
			"errorCode": "JUSTIFICATION_REQUIRED",
			"message":   "mandatory compliance justification (X-Justification) must be at least " + strconv.Itoa(minLen) + " characters to physically erase episodic memories",
		})
		return
	}
	if strings.TrimSpace(in.ID) == "" && strings.TrimSpace(in.UserID) == "" && strings.TrimSpace(in.AnchorObjectType) == "" && strings.TrimSpace(in.AnchorObjectPK) == "" {
		writeJSON(w, http.StatusBadRequest, map[string]any{"errorCode": "INVALID_ERASURE_SCOPE", "message": "specify id, userId, or anchorObjectType+anchorObjectPk"})
		return
	}
	receiptID := "ers_" + strings.ReplaceAll(uuid.NewString(), "-", "")[:16]
	if pgStore != nil && pgStore.Pool != nil {
		targetID := firstNonEmptyStr(in.ID, in.UserID, in.AnchorObjectType+"/"+in.AnchorObjectPK)
		if err := audit.AppendDataErasureCheckpoint(
			r.Context(), pgStore.Pool, orgID, matchedPolicyID, caller.ID, caller.Roles,
			"EpisodicMemory", targetID, "episodic_memory_bulk_physical_erase", just,
			map[string]any{
				"receiptId":        receiptID,
				"userId":           in.UserID,
				"ontology":         in.Ontology,
				"anchorObjectType": in.AnchorObjectType,
				"anchorObjectPk":   in.AnchorObjectPK,
			},
		); err != nil {
			writeJSON(w, http.StatusInternalServerError, map[string]any{"errorCode": "CHECKPOINT_RECORD_FAILED", "message": err.Error()})
			return
		}
	}
	deleted, err := h.Runtime.Episodic.EraseEpisodicMemories(r.Context(), EpisodicEraseFilter{
		ID:               in.ID,
		UserID:           in.UserID,
		Ontology:         in.Ontology,
		AnchorObjectType: in.AnchorObjectType,
		AnchorObjectPK:   in.AnchorObjectPK,
	})
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]any{"errorCode": "EPISODIC_MEMORY_ERASE_FAILED", "message": err.Error()})
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"receiptId":       receiptID,
		"erasedCount":     deleted,
		"userId":          in.UserID,
		"ontology":        in.Ontology,
		"anchorObjectRef": strings.Trim(in.AnchorObjectType+"/"+in.AnchorObjectPK, "/"),
	})
}
