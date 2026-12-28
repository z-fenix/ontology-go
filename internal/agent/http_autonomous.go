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
	"github.com/acme/ontology/internal/media"
	"github.com/acme/ontology/internal/platform/httpx"
	"github.com/acme/ontology/internal/tenant"
)

func (h *Handler) listDomainMemories(w http.ResponseWriter, r *http.Request, caller Caller) {
	if h.Runtime.DomainGov == nil {
		writeJSON(w, http.StatusOK, map[string]any{"memories": []DomainMemory{}})
		return
	}
	ont, ok := h.listedOntology(w, r, caller)
	if !ok {
		return
	}
	objType := strings.TrimSpace(r.URL.Query().Get("objectType"))
	objPK := strings.TrimSpace(r.URL.Query().Get("objectPk"))
	statusParam := strings.ToUpper(strings.TrimSpace(r.URL.Query().Get("status")))
	includeExpired := strings.EqualFold(r.URL.Query().Get("includeExpired"), "true")
	limit := 50
	if raw := strings.TrimSpace(r.URL.Query().Get("limit")); raw != "" {
		if n, err := strconv.Atoi(raw); err == nil && n > 0 {
			limit = n
		}
	}
	scope := MemoryAccessScope{
		Enforce:         true,
		CallerMarkings:  caller.Markings,
		ExcludeExpired:  !includeExpired,
		ExcludeRejected: statusParam == "",
	}
	switch statusParam {
	case MemoryStatusProposed, MemoryStatusVerified, MemoryStatusRejected:
		scope.AllowedStatuses = []string{statusParam}
		scope.ExcludeRejected = false
	case "ALL":
		scope.ExcludeRejected = false
	}
	list, err := h.Runtime.DomainGov.ListDomainMemories(WithMemoryAccess(r.Context(), scope), ont, objType, objPK, limit)
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]any{"errorCode": "MEMORY_LIST_FAILED", "message": err.Error()})
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"memories": list})
}

func (h *Handler) createDomainMemory(w http.ResponseWriter, r *http.Request, caller Caller) {
	if h.Runtime.DomainGov == nil {
		writeJSON(w, http.StatusServiceUnavailable, map[string]any{"errorCode": "DOMAIN_MEMORY_UNAVAILABLE", "message": "domain memory store unavailable"})
		return
	}
	var in struct {
		ID                 string     `json:"id"`
		Ontology           string     `json:"ontology"`
		Scope              string     `json:"scope"`
		ObjectType         string     `json:"objectType"`
		ObjectPK           string     `json:"objectPk"`
		Title              string     `json:"title"`
		Content            string     `json:"content"`
		Tags               []string   `json:"tags"`
		Markings           []string   `json:"markings"`
		VerificationStatus string     `json:"verificationStatus"`
		ExpiresAt          *time.Time `json:"expiresAt"`
		TTLDays            int        `json:"ttlDays"`
		Confidence         float64    `json:"confidence"`
		EmbeddingMode      string     `json:"embeddingMode"`
	}
	if err := json.NewDecoder(io.LimitReader(r.Body, 2<<20)).Decode(&in); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]any{"errorCode": "INVALID_JSON", "message": err.Error()})
		return
	}
	if strings.TrimSpace(in.Title) == "" || strings.TrimSpace(in.Content) == "" {
		writeJSON(w, http.StatusBadRequest, map[string]any{"errorCode": "INVALID_BODY", "message": "title and content are required"})
		return
	}
	if strings.TrimSpace(in.Ontology) == "" {
		in.Ontology = "mro"
	}
	if writeDenied(w, caller.mayUse(in.Ontology), "") {
		return
	}
	normMarks := authz.NormalizeMarkings(in.Markings)
	if len(normMarks) > 0 && !h.Runtime.isAdmin(caller) && !authz.SatisfiesMarkings(caller.Markings, normMarks) {
		writeJSON(w, http.StatusForbidden, map[string]any{
			"errorCode": "MARKING_DENIED",
			"message":   "caller cannot attach CBAC markings they do not hold",
		})
		return
	}
	createdBy := caller.ID
	if in.ID != "" {
		switch old, err := h.Runtime.DomainGov.GetDomainMemory(r.Context(), in.ID); {
		case err == nil:
			if writeDenied(w, h.Runtime.requireEditor(caller, old.CreatedBy, "memory "+in.ID), "FORBIDDEN") {
				return
			}
			createdBy = old.CreatedBy
		case !errors.Is(err, ErrNotFound):
			writeJSON(w, http.StatusInternalServerError, map[string]any{"errorCode": "MEMORY_SAVE_FAILED", "message": err.Error()})
			return
		}
	}
	reqMode := strings.TrimSpace(in.EmbeddingMode)
	if reqMode == "" {
		reqMode = strings.TrimSpace(r.Header.Get(media.EmbeddingModeHeader))
	}
	vec, err := h.Runtime.embed(r.Context(), reqMode, in.Title+"\n"+in.Content)
	if err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	vStatus := normalizeMemoryStatus(in.VerificationStatus)
	if vStatus == MemoryStatusRejected {
		vStatus = MemoryStatusProposed
	}
	var verifiedBy string
	var verifiedAt *time.Time
	if vStatus == MemoryStatusVerified {
		now := time.Now().UTC()
		verifiedBy = caller.ID
		verifiedAt = &now
	}
	expiresAt := in.ExpiresAt
	if expiresAt == nil && in.TTLDays > 0 {
		exp := time.Now().UTC().Add(time.Duration(in.TTLDays) * 24 * time.Hour)
		expiresAt = &exp
	}

	saved, err := h.Runtime.DomainGov.UpsertDomainMemory(r.Context(), DomainMemory{
		ID:                 in.ID,
		Ontology:           in.Ontology,
		Scope:              in.Scope,
		ObjectType:         in.ObjectType,
		ObjectPK:           in.ObjectPK,
		Title:              in.Title,
		Content:            in.Content,
		Tags:               in.Tags,
		Markings:           normMarks,
		VerificationStatus: vStatus,
		VerifiedBy:         verifiedBy,
		VerifiedAt:         verifiedAt,
		ExpiresAt:          expiresAt,
		Confidence:         in.Confidence,
		EmbeddingMode:      vec.Mode,
		CreatedBy:          createdBy,
	}, vec.Values)
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]any{"errorCode": "MEMORY_SAVE_FAILED", "message": err.Error()})
		return
	}
	writeJSON(w, http.StatusCreated, saved)
}

func (h *Handler) searchDomainMemories(w http.ResponseWriter, r *http.Request, caller Caller) {
	if h.Runtime.DomainGov == nil {
		writeJSON(w, http.StatusOK, map[string]any{"hits": []DomainMemory{}})
		return
	}
	var in struct {
		Ontology        string `json:"ontology"`
		Query           string `json:"query"`
		ObjectType      string `json:"objectType"`
		ObjectPK        string `json:"objectPk"`
		TopK            int    `json:"topK"`
		EmbeddingMode   string `json:"embeddingMode"`
		IncludeProposed bool   `json:"includeProposed"`
	}
	if err := json.NewDecoder(io.LimitReader(r.Body, 1<<20)).Decode(&in); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]any{"errorCode": "INVALID_JSON", "message": err.Error()})
		return
	}
	if strings.TrimSpace(in.Query) == "" {
		writeJSON(w, http.StatusBadRequest, map[string]any{"errorCode": "INVALID_QUERY", "message": "query is required"})
		return
	}
	reqMode := strings.TrimSpace(in.EmbeddingMode)
	if reqMode == "" {
		reqMode = strings.TrimSpace(r.Header.Get(media.EmbeddingModeHeader))
	}
	if writeDenied(w, caller.mayUse(in.Ontology), "") {
		return
	}
	qVec, err := h.Runtime.embed(r.Context(), reqMode, in.Query)
	if err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	allowedStatuses := []string{MemoryStatusVerified}
	if in.IncludeProposed {
		allowedStatuses = []string{MemoryStatusVerified, MemoryStatusProposed}
	}
	memCtx := WithMemoryAccess(r.Context(), MemoryAccessScope{
		Enforce:         true,
		CallerMarkings:  caller.Markings,
		ExcludeExpired:  true,
		ExcludeRejected: true,
		AllowedStatuses: allowedStatuses,
	})
	hits, err := h.Runtime.DomainGov.SearchDomainMemories(memCtx, in.Ontology, in.Query, qVec, in.ObjectType, in.ObjectPK, in.TopK)
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]any{"errorCode": "MEMORY_SEARCH_FAILED", "message": err.Error()})
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"query": in.Query, "hits": hits})
}

func (h *Handler) verifyDomainMemory(w http.ResponseWriter, r *http.Request, caller Caller) {
	if h.Runtime.DomainGov == nil {
		writeJSON(w, http.StatusServiceUnavailable, map[string]any{"errorCode": "DOMAIN_MEMORY_UNAVAILABLE", "message": "domain memory store unavailable"})
		return
	}
	id := chi.URLParam(r, "id")
	ontParam := strings.TrimSpace(chi.URLParam(r, "ont"))
	var in struct {
		Decision string `json:"decision"` // APPROVE | REJECT
		Status   string `json:"status"`   // VERIFIED | REJECTED
	}
	if err := json.NewDecoder(io.LimitReader(r.Body, 1<<20)).Decode(&in); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]any{"errorCode": "INVALID_JSON", "message": err.Error()})
		return
	}
	targetStatus := ""
	switch strings.ToUpper(strings.TrimSpace(in.Decision)) {
	case "APPROVE", "APPROVED", "VERIFY", "VERIFIED":
		targetStatus = MemoryStatusVerified
	case "REJECT", "REJECTED":
		targetStatus = MemoryStatusRejected
	default:
		switch strings.ToUpper(strings.TrimSpace(in.Status)) {
		case MemoryStatusVerified:
			targetStatus = MemoryStatusVerified
		case MemoryStatusRejected:
			targetStatus = MemoryStatusRejected
		}
	}
	if targetStatus == "" {
		writeJSON(w, http.StatusBadRequest, map[string]any{"errorCode": "INVALID_DECISION", "message": "decision must be APPROVE or REJECT"})
		return
	}
	old, err := h.Runtime.DomainGov.GetDomainMemory(r.Context(), id)
	if errors.Is(err, ErrNotFound) {
		writeJSON(w, http.StatusNotFound, map[string]any{"errorCode": "MEMORY_NOT_FOUND", "message": "domain memory not found"})
		return
	}
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]any{"errorCode": "MEMORY_VERIFY_FAILED", "message": err.Error()})
		return
	}
	if ontParam != "" && old.Ontology != ontParam {
		writeJSON(w, http.StatusNotFound, map[string]any{"errorCode": "MEMORY_NOT_FOUND", "message": "domain memory not found in ontology"})
		return
	}
	if writeDenied(w, caller.mayUse(old.Ontology), "") {
		return
	}
	if !authz.SatisfiesMarkings(caller.Markings, old.Markings) {
		writeJSON(w, http.StatusForbidden, map[string]any{"errorCode": "MARKING_DENIED", "message": "caller lacks CBAC markings required to review this memory"})
		return
	}
	canReview := h.Runtime.isAdmin(caller) || caller.hasAnyGroup("approvers", "ontology_reviewers") || caller.isAny(old.CreatedBy)
	if !canReview {
		writeDenied(w, forbidden("reviewing domain memory %s requires administrator, reviewer, or creator privileges", id), "FORBIDDEN")
		return
	}
	updated, err := h.Runtime.DomainGov.VerifyDomainMemory(r.Context(), id, targetStatus, caller.ID)
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]any{"errorCode": "MEMORY_VERIFY_FAILED", "message": err.Error()})
		return
	}
	writeJSON(w, http.StatusOK, updated)
}

func (h *Handler) eraseDomainMemory(w http.ResponseWriter, r *http.Request, caller Caller) {
	if h.Runtime.DomainGov == nil {
		writeJSON(w, http.StatusServiceUnavailable, map[string]any{"errorCode": "DOMAIN_MEMORY_UNAVAILABLE", "message": "domain memory store unavailable"})
		return
	}
	if !h.Runtime.isAdmin(caller) {
		writeDenied(w, forbidden("physical erasure of domain memory requires administrator privileges"), "ERASURE_FORBIDDEN")
		return
	}
	id := chi.URLParam(r, "id")
	ontParam := strings.TrimSpace(chi.URLParam(r, "ont"))

	var body struct {
		Justification string `json:"justification"`
	}
	if r.Body != nil {
		raw, _ := io.ReadAll(io.LimitReader(r.Body, 1<<20))
		if len(strings.TrimSpace(string(raw))) > 0 {
			if err := json.Unmarshal(raw, &body); err != nil {
				writeJSON(w, http.StatusBadRequest, map[string]any{"errorCode": "INVALID_JSON", "message": err.Error()})
				return
			}
		}
	}
	just := strings.TrimSpace(body.Justification)
	if just == "" {
		just = audit.JustificationFromHeaders(r.Header)
	}
	orgID := tenant.OrgFrom(r.Context())
	var pgPool = func() *PGDomainGovernanceStore {
		pg, _ := h.Runtime.DomainGov.(*PGDomainGovernanceStore)
		return pg
	}()
	minLen := 12
	matchedPolicyID := ""
	if pgPool != nil && pgPool.Pool != nil {
		minLen, matchedPolicyID = audit.DataErasurePolicyRequirement(r.Context(), pgPool.Pool, orgID)
	}
	if len([]rune(just)) < minLen {
		writeJSON(w, http.StatusPreconditionRequired, map[string]any{
			"errorCode": "JUSTIFICATION_REQUIRED",
			"message":   "mandatory compliance justification (X-Justification) must be at least " + strconv.Itoa(minLen) + " characters to physically erase a domain memory",
		})
		return
	}

	old, err := h.Runtime.DomainGov.GetDomainMemory(r.Context(), id)
	if errors.Is(err, ErrNotFound) {
		writeJSON(w, http.StatusNotFound, map[string]any{"errorCode": "MEMORY_NOT_FOUND", "message": "domain memory not found"})
		return
	}
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]any{"errorCode": "MEMORY_ERASE_FAILED", "message": err.Error()})
		return
	}
	if ontParam != "" && old.Ontology != ontParam {
		writeJSON(w, http.StatusNotFound, map[string]any{"errorCode": "MEMORY_NOT_FOUND", "message": "domain memory not found in ontology"})
		return
	}
	if writeDenied(w, caller.mayUse(old.Ontology), "") {
		return
	}

	receiptID := "ers_" + strings.ReplaceAll(uuid.NewString(), "-", "")[:16]
	if pgPool != nil && pgPool.Pool != nil {
		if err := audit.AppendDataErasureCheckpoint(
			r.Context(), pgPool.Pool, orgID, matchedPolicyID, caller.ID, caller.Roles,
			"DomainMemory", old.ID, "domain_memory_physical_erase", just,
			map[string]any{"ontology": old.Ontology, "objectType": old.ObjectType, "objectPk": old.ObjectPK, "receiptId": receiptID},
		); err != nil {
			writeJSON(w, http.StatusInternalServerError, map[string]any{"errorCode": "CHECKPOINT_RECORD_FAILED", "message": err.Error()})
			return
		}
	}
	if err := h.Runtime.DomainGov.DeleteDomainMemory(r.Context(), old.ID); err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]any{"errorCode": "MEMORY_ERASE_FAILED", "message": err.Error()})
		return
	}
	rec := audit.ErasureReceipt{
		ID:             receiptID,
		OrgID:          orgID,
		TargetKind:     "DOMAIN_MEMORY",
		Ontology:       old.Ontology,
		ObjectType:     old.ObjectType,
		TargetID:       old.ID,
		Actor:          caller.ID,
		Justification:  just,
		SuppressResync: false,
		Summary: map[string]any{
			"domainMemoriesDeleted": 1,
			"objectType":            old.ObjectType,
			"objectPk":              old.ObjectPK,
			"title":                 old.Title,
		},
		RecordedAt: time.Now().UTC(),
	}
	if pgPool != nil && pgPool.Pool != nil {
		savedRec, rerr := audit.InsertErasureReceipt(r.Context(), pgPool.Pool, rec)
		if rerr != nil {
			writeJSON(w, http.StatusInternalServerError, map[string]any{"errorCode": "RECEIPT_RECORD_FAILED", "message": rerr.Error()})
			return
		}
		writeJSON(w, http.StatusOK, savedRec)
		return
	}
	rec.ReceiptSHA256 = audit.ComputeErasureReceiptSHA256(rec)
	writeJSON(w, http.StatusOK, rec)
}

func (h *Handler) deleteDomainMemory(w http.ResponseWriter, r *http.Request, caller Caller) {
	if h.Runtime.DomainGov == nil {
		writeJSON(w, http.StatusNotFound, map[string]any{"errorCode": "NOT_FOUND", "message": "not found"})
		return
	}
	id := chi.URLParam(r, "id")
	old, err := h.Runtime.DomainGov.GetDomainMemory(r.Context(), id)
	if err == nil {
		if writeDenied(w, errors.Join(caller.mayUse(old.Ontology), h.Runtime.requireEditor(caller, old.CreatedBy, "memory "+id)), "FORBIDDEN") {
			return
		}
		err = h.Runtime.DomainGov.DeleteDomainMemory(r.Context(), id)
	}
	if err != nil {
		writeJSON(w, http.StatusNotFound, map[string]any{"errorCode": "MEMORY_NOT_FOUND", "message": err.Error()})
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"deleted": id})
}

func (h *Handler) listPromptVersions(w http.ResponseWriter, r *http.Request, caller Caller) {
	if h.Runtime.DomainGov == nil {
		writeJSON(w, http.StatusOK, map[string]any{"prompts": []PromptVersion{}})
		return
	}
	ont, ok := h.listedOntology(w, r, caller)
	if !ok {
		return
	}
	fn := strings.TrimSpace(r.URL.Query().Get("functionName"))
	list, err := h.Runtime.DomainGov.ListPromptVersions(r.Context(), ont, fn)
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]any{"errorCode": "PROMPT_LIST_FAILED", "message": err.Error()})
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"prompts": list})
}

func (h *Handler) upsertPromptVersion(w http.ResponseWriter, r *http.Request, caller Caller) {
	if h.Runtime.DomainGov == nil {
		writeJSON(w, http.StatusServiceUnavailable, map[string]any{"errorCode": "PROMPT_STORE_UNAVAILABLE", "message": "prompt version store unavailable"})
		return
	}
	var in PromptVersion
	if err := json.NewDecoder(io.LimitReader(r.Body, 2<<20)).Decode(&in); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]any{"errorCode": "INVALID_JSON", "message": err.Error()})
		return
	}
	if strings.TrimSpace(in.Ontology) == "" || strings.TrimSpace(in.FunctionName) == "" || strings.TrimSpace(in.PromptTemplate) == "" {
		writeJSON(w, http.StatusBadRequest, map[string]any{"errorCode": "INVALID_BODY", "message": "ontology, functionName, and promptTemplate are required"})
		return
	}
	if t := in.Temperature; t != nil && (*t < 0 || *t > 2) {
		writeJSON(w, http.StatusBadRequest, map[string]any{"errorCode": "INVALID_BODY", "message": "temperature must be between 0 and 2"})
		return
	}
	if writeDenied(w, caller.mayUse(in.Ontology), "") {
		return
	}
	declared, err := h.Runtime.declaresPromptVersion(r.Context(), in)
	if err != nil {
		writeJSON(w, http.StatusBadGateway, map[string]any{"errorCode": "OMS_UNAVAILABLE", "message": err.Error()})
		return
	}
	if declared {
		writeJSON(w, http.StatusConflict, map[string]any{"errorCode": "PROMPT_VERSION_DECLARED", "message": "versionTag " + in.VersionTag + " is the prompt declared in the ontology; choose another versionTag"})
		return
	}
	in.CreatedBy = caller.ID
	saved, err := h.Runtime.DomainGov.UpsertPromptVersion(r.Context(), in)
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]any{"errorCode": "PROMPT_SAVE_FAILED", "message": err.Error()})
		return
	}
	writeJSON(w, http.StatusCreated, saved)
}

func (h *Handler) activatePromptVersion(w http.ResponseWriter, r *http.Request, _ Caller) {
	if h.Runtime.DomainGov == nil {
		writeJSON(w, http.StatusNotFound, map[string]any{"errorCode": "NOT_FOUND", "message": "not found"})
		return
	}
	pv, err := h.Runtime.DomainGov.ActivatePromptVersion(r.Context(), chi.URLParam(r, "id"))
	if err != nil {
		writeJSON(w, http.StatusNotFound, map[string]any{"errorCode": "PROMPT_NOT_FOUND", "message": err.Error()})
		return
	}
	writeJSON(w, http.StatusOK, pv)
}

func (h *Handler) deletePromptVersion(w http.ResponseWriter, r *http.Request, _ Caller) {
	if h.Runtime.DomainGov == nil {
		writeJSON(w, http.StatusNotFound, map[string]any{"errorCode": "NOT_FOUND", "message": "not found"})
		return
	}
	id := chi.URLParam(r, "id")
	if err := h.Runtime.DomainGov.DeletePromptVersion(r.Context(), id); err != nil {
		writeJSON(w, http.StatusNotFound, map[string]any{"errorCode": "PROMPT_NOT_FOUND", "message": err.Error()})
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"deleted": id})
}

func (h *Handler) comparePromptVersions(w http.ResponseWriter, r *http.Request, caller Caller) {
	var in struct {
		SuiteID      string         `json:"suiteId"`
		SuiteName    string         `json:"suiteName"`
		Ontology     string         `json:"ontology"`
		PromptAID    string         `json:"promptAId"`
		PromptBID    string         `json:"promptBId"`
		PromptA      *PromptVersion `json:"promptA"`
		PromptB      *PromptVersion `json:"promptB"`
		ProviderMode string         `json:"providerMode"`
		Model        string         `json:"model"`
	}
	if err := json.NewDecoder(io.LimitReader(r.Body, 4<<20)).Decode(&in); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]any{"errorCode": "INVALID_JSON", "message": err.Error()})
		return
	}
	var suite *EvalSuite
	if in.SuiteID != "" && h.Runtime.Evals != nil {
		if s, err := h.Runtime.Evals.GetSuite(r.Context(), in.SuiteID); err == nil {
			suite = s
		}
	}
	if suite == nil {
		for i := range h.Runtime.DiskEvalSuites {
			ds := h.Runtime.DiskEvalSuites[i]
			if (in.SuiteID != "" && ds.ID == in.SuiteID) ||
				(in.SuiteName != "" && ds.Name == in.SuiteName && (in.Ontology == "" || ds.Ontology == in.Ontology)) {
				cp := ds
				suite = &cp
				break
			}
		}
	}
	if suite == nil && h.Runtime.Evals != nil && in.SuiteName != "" {
		if list, err := h.Runtime.Evals.ListSuites(r.Context(), in.Ontology); err == nil {
			for i := range list {
				if list[i].Name == in.SuiteName {
					cp := list[i]
					suite = &cp
					break
				}
			}
		}
	}
	if suite == nil {
		writeJSON(w, http.StatusNotFound, map[string]any{"errorCode": "EVAL_SUITE_NOT_FOUND", "message": "eval suite not found"})
		return
	}
	if writeDenied(w, caller.mayUse(suite.Ontology), "") {
		return
	}

	var verA, verB PromptVersion
	if in.PromptA != nil {
		verA = *in.PromptA
	} else if in.PromptAID != "" && h.Runtime.DomainGov != nil {
		p, err := h.Runtime.DomainGov.GetPromptVersion(r.Context(), in.PromptAID)
		if err != nil {
			writeJSON(w, http.StatusNotFound, map[string]any{"errorCode": "PROMPT_A_NOT_FOUND", "message": err.Error()})
			return
		}
		verA = *p
	} else {
		verA = PromptVersion{VersionTag: DeclaredPromptVersion, Ontology: suite.Ontology, FunctionName: suite.TargetName}
	}
	if in.PromptB != nil {
		verB = *in.PromptB
	} else if in.PromptBID != "" && h.Runtime.DomainGov != nil {
		p, err := h.Runtime.DomainGov.GetPromptVersion(r.Context(), in.PromptBID)
		if err != nil {
			writeJSON(w, http.StatusNotFound, map[string]any{"errorCode": "PROMPT_B_NOT_FOUND", "message": err.Error()})
			return
		}
		verB = *p
	} else {
		verB = PromptVersion{VersionTag: DeclaredPromptVersion, Ontology: suite.Ontology, FunctionName: suite.TargetName}
	}
	if verA.VersionTag == DeclaredPromptVersion && verB.VersionTag == DeclaredPromptVersion {
		writeJSON(w, http.StatusBadRequest, map[string]any{"errorCode": "NOTHING_TO_COMPARE", "message": "both sides are the prompt declared in the ontology; choose a stored version for promptAId or promptBId"})
		return
	}

	res, err := h.Runtime.ComparePromptVersions(r.Context(), caller, *suite, verA, verB, in.ProviderMode, in.Model)
	if err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]any{"errorCode": "PROMPT_COMPARE_FAILED", "message": err.Error()})
		return
	}
	writeJSON(w, http.StatusOK, res)
}

func (h *Handler) runAutonomousTask(w http.ResponseWriter, r *http.Request, caller Caller) {
	var req AutonomousRunRequest
	if err := json.NewDecoder(io.LimitReader(r.Body, 1<<20)).Decode(&req); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]any{"errorCode": "INVALID_JSON", "message": err.Error()})
		return
	}
	run, err := h.Runtime.ExecuteAutonomousTask(r.Context(), caller, req)
	if writeDenied(w, err, "FORBIDDEN") {
		return
	}
	if err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]any{"errorCode": "AUTONOMOUS_RUN_FAILED", "message": err.Error()})
		return
	}
	writeJSON(w, http.StatusOK, run)
}

func (h *Handler) listAutonomousRuns(w http.ResponseWriter, r *http.Request, caller Caller) {
	if h.Runtime.DomainGov == nil {
		writeJSON(w, http.StatusOK, map[string]any{"runs": []AutonomousRun{}})
		return
	}
	ont, ok := h.listedOntology(w, r, caller)
	if !ok {
		return
	}
	auto := strings.TrimSpace(r.URL.Query().Get("automation"))
	limit := 50
	if raw := strings.TrimSpace(r.URL.Query().Get("limit")); raw != "" {
		if n, err := strconv.Atoi(raw); err == nil && n > 0 {
			limit = n
		}
	}
	var triggeredBy []string // the runs of others are for administrators and auditors
	if !h.Runtime.isAdmin(caller) && !caller.HasGroup("auditors") {
		triggeredBy = []string{caller.ID, caller.person()}
	}
	runs, err := h.Runtime.DomainGov.ListAutonomousRuns(r.Context(), ont, auto, triggeredBy, limit)
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]any{"errorCode": "AUTONOMOUS_LIST_FAILED", "message": err.Error()})
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"runs": runs, "ownOnly": triggeredBy != nil})
}
