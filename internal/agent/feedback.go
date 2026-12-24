package agent

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/acme/ontology/internal/authz"
	"github.com/acme/ontology/internal/spec"
	"github.com/acme/ontology/internal/tenant"
)

// Feedback rating and review lifecycle constants.
const (
	FeedbackRatingUp   = "UP"
	FeedbackRatingDown = "DOWN"

	FeedbackStatusPending   = "PENDING"
	FeedbackStatusPromoted  = "PROMOTED"
	FeedbackStatusDismissed = "DISMISSED"
)

// MessageFeedback captures user feedback on an assistant response with PII-redacted snapshots
// ready for administrator review and promotion into an EvalSuite.
type MessageFeedback struct {
	ID                      string              `json:"id"`
	OrgID                   string              `json:"orgId,omitempty"`
	Ontology                string              `json:"ontology"`
	SessionID               string              `json:"sessionId"`
	MessageID               string              `json:"messageId"`
	AgentType               string              `json:"agentType,omitempty"`
	Actor                   string              `json:"actor"`
	Rating                  string              `json:"rating"` // UP | DOWN
	ReasonTags              []string            `json:"reasonTags"`
	Comment                 string              `json:"comment,omitempty"`
	GoldenCorrection        string              `json:"goldenCorrection,omitempty"`
	RedactedInput           string              `json:"redactedInput"`
	RedactedOutput          string              `json:"redactedOutput"`
	PIISummary              PIIRedactionSummary `json:"piiSummary"`
	Status                  string              `json:"status"` // PENDING | PROMOTED | DISMISSED
	PromotedSuite           string              `json:"promotedSuite,omitempty"`
	PromotedCaseID          string              `json:"promotedCaseId,omitempty"`
	ReviewedBy              string              `json:"reviewedBy,omitempty"`
	ReviewedAt              *time.Time          `json:"reviewedAt,omitempty"`
	CreatedAt               time.Time           `json:"createdAt"`
	UpdatedAt               time.Time           `json:"updatedAt"`
	UnredactedAccessible    bool                `json:"unredactedAccessible,omitempty"`
	UnredactedInputPreview  string              `json:"unredactedInputPreview,omitempty"`
	UnredactedOutputPreview string              `json:"unredactedOutputPreview,omitempty"`
}

// FeedbackFilter narrows administrator feedback review queries.
type FeedbackFilter struct {
	Ontology  string
	Status    string
	Rating    string
	AgentType string
	SessionID string
	Limit     int
}

// SubmitFeedbackInput is submitted by a session owner for one assistant message.
type SubmitFeedbackInput struct {
	Rating           string   `json:"rating"` // UP | DOWN
	ReasonTags       []string `json:"reasonTags,omitempty"`
	Comment          string   `json:"comment,omitempty"`
	GoldenCorrection string   `json:"goldenCorrection,omitempty"`
}

// PromoteFeedbackInput controls admin promotion into an EvalSuite (or dismissal).
type PromoteFeedbackInput struct {
	Action           string `json:"action,omitempty"` // PROMOTE (default) | DISMISS
	SuiteID          string `json:"suiteId,omitempty"`
	SuiteName        string `json:"suiteName,omitempty"`
	TargetAgentType  string `json:"targetAgentType,omitempty"`
	CaseID           string `json:"caseId,omitempty"`
	Description      string `json:"description,omitempty"`
	ExpectedContains string `json:"expectedContains,omitempty"`
	UseLLMJudge      bool   `json:"useLLMJudge,omitempty"`
}

// PromoteFeedbackResult returns the updated feedback record and the target EvalSuite/EvalCase.
type PromoteFeedbackResult struct {
	Feedback MessageFeedback `json:"feedback"`
	Suite    *EvalSuite      `json:"suite,omitempty"`
	Case     *EvalCase       `json:"case,omitempty"`
}

// FeedbackStore persists agent.message_feedback under strict tenant isolation.
type FeedbackStore interface {
	UpsertFeedback(ctx context.Context, fb MessageFeedback) (*MessageFeedback, error)
	GetFeedback(ctx context.Context, id string) (*MessageFeedback, error)
	ListFeedback(ctx context.Context, f FeedbackFilter) ([]MessageFeedback, error)
	ListSessionFeedback(ctx context.Context, sessionID string) ([]MessageFeedback, error)
	UpdateFeedbackStatus(ctx context.Context, id, status, promotedSuite, promotedCaseID, reviewedBy string) (*MessageFeedback, error)
}

var (
	errFeedbackAlreadyPromoted = errors.New("feedback has already been promoted to an evaluation suite")
	errFeedbackMessageNotFound = errors.New("message not found in session")
	errFeedbackNotAssistant    = errors.New("feedback can only be submitted on assistant messages")
)

func normalizeReasonTags(tags []string) []string {
	seen := map[string]bool{}
	out := make([]string, 0, len(tags))
	for _, raw := range tags {
		t := strings.TrimSpace(raw)
		if t == "" || seen[t] {
			continue
		}
		seen[t] = true
		out = append(out, t)
	}
	return out
}

func extractMessagePlainText(msg Message) string {
	var parts []string
	for _, blk := range msg.Content {
		if blk.Type == "text" && strings.TrimSpace(blk.Text) != "" {
			parts = append(parts, strings.TrimSpace(blk.Text))
		}
	}
	text := strings.TrimSpace(strings.Join(parts, "\n"))
	if msg.Role == "user" && strings.HasPrefix(text, "[Workshop Context]") {
		if idx := strings.Index(text, "\n\n"); idx >= 0 {
			text = strings.TrimSpace(text[idx+2:])
		}
	}
	return text
}

func extractFeedbackPair(msgs []Message, messageID string) (userInput, assistantOutput string, toolOutputs []string, found, isAssistant bool) {
	targetIdx := -1
	for i := range msgs {
		if msgs[i].MessageID == messageID {
			targetIdx = i
			break
		}
	}
	if targetIdx < 0 {
		return "", "", nil, false, false
	}
	target := msgs[targetIdx]
	if target.Role != "assistant" {
		return "", "", nil, true, false
	}
	assistantOutput = extractMessagePlainText(target)
	for i := targetIdx - 1; i >= 0; i-- {
		m := msgs[i]
		for _, blk := range m.Content {
			if blk.Type == "tool_result" && blk.ToolOutput != "" {
				toolOutputs = append(toolOutputs, blk.ToolOutput)
			}
		}
		if m.Role == "user" {
			candidate := extractMessagePlainText(m)
			if candidate != "" {
				userInput = candidate
				break
			}
		}
	}
	return userInput, assistantOutput, toolOutputs, true, true
}

// SubmitMessageFeedback records session-owner feedback on an assistant message, automatically
// redacting PII and CONFIDENTIAL/RESTRICTED ontology property values before persistence.
func (rt *Runtime) SubmitMessageFeedback(ctx context.Context, caller Caller, sessionID, messageID string, in SubmitFeedbackInput) (*MessageFeedback, error) {
	if caller.OrgID != "" {
		ctx = tenant.WithOrg(ctx, caller.OrgID)
	}
	if rt.Feedback == nil {
		return nil, &LogicError{Status: http.StatusServiceUnavailable, Code: "FEEDBACK_UNAVAILABLE", Message: "feedback store is not configured"}
	}
	rating := strings.ToUpper(strings.TrimSpace(in.Rating))
	if rating != FeedbackRatingUp && rating != FeedbackRatingDown {
		return nil, &LogicError{Status: http.StatusBadRequest, Code: "INVALID_RATING", Message: "rating must be UP or DOWN"}
	}
	sess, err := rt.Store.GetSession(ctx, sessionID)
	if err != nil {
		return nil, err
	}
	if err := rt.ownSession(caller, sess); err != nil {
		return nil, err
	}
	msgs, err := rt.Store.ListMessages(ctx, sessionID)
	if err != nil {
		return nil, err
	}
	rawInput, rawOutput, toolOutputs, found, isAssistant := extractFeedbackPair(msgs, messageID)
	if !found {
		return nil, errFeedbackMessageNotFound
	}
	if !isAssistant {
		return nil, errFeedbackNotAssistant
	}

	// Run reversible PII redactor (one-way sanitization: mapping table is discarded immediately).
	redactor := NewPIIRedactor()
	var ont *spec.CompiledOntology
	if rt.Ontologies != nil {
		ont, _ = rt.resolveOntologyVersion(ctx, sess.Ontology, sess.AgentVersion)
	}
	if ont != nil {
		for _, to := range toolOutputs {
			redactor.RegisterSensitivePropertyValues(ont, to)
		}
	}
	summary := PIIRedactionSummary{
		ByCategory: map[string]int{},
		Mode:       "always",
	}
	mergeSummary := func(counts map[string]int) {
		for k, v := range counts {
			summary.ByCategory[k] += v
			summary.TotalReplaced += v
		}
	}
	redInput, cIn := redactor.RedactText(rawInput)
	mergeSummary(cIn)
	redOutput, cOut := redactor.RedactText(rawOutput)
	mergeSummary(cOut)
	redGolden, cGold := redactor.RedactText(strings.TrimSpace(in.GoldenCorrection))
	mergeSummary(cGold)
	redComment, cCom := redactor.RedactText(strings.TrimSpace(in.Comment))
	mergeSummary(cCom)

	fb := MessageFeedback{
		ID:               "fb_" + strings.ReplaceAll(uuid.NewString(), "-", "")[:16],
		OrgID:            tenant.OrgFrom(ctx),
		Ontology:         sess.Ontology,
		SessionID:        sess.SessionID,
		MessageID:        messageID,
		AgentType:        sess.AgentType,
		Actor:            caller.ID,
		Rating:           rating,
		ReasonTags:       normalizeReasonTags(in.ReasonTags),
		Comment:          redComment,
		GoldenCorrection: redGolden,
		RedactedInput:    redInput,
		RedactedOutput:   redOutput,
		PIISummary:       summary,
		Status:           FeedbackStatusPending,
	}
	return rt.Feedback.UpsertFeedback(ctx, fb)
}

// ListMessageFeedbackForReview returns tenant feedback records for administrator review, attaching
// live unredacted previews ONLY when the administrator holds all CBAC Markings of the source session.
func (rt *Runtime) ListMessageFeedbackForReview(ctx context.Context, caller Caller, f FeedbackFilter) ([]MessageFeedback, error) {
	if caller.OrgID != "" {
		ctx = tenant.WithOrg(ctx, caller.OrgID)
	}
	if !rt.isAdmin(caller) {
		return nil, forbidden("only an administrator may review production agent feedback")
	}
	if f.Ontology != "" {
		if err := caller.mayUse(f.Ontology); err != nil {
			return nil, err
		}
	}
	if rt.Feedback == nil {
		return []MessageFeedback{}, nil
	}
	list, err := rt.Feedback.ListFeedback(ctx, f)
	if err != nil {
		return nil, err
	}
	sessCache := map[string]*Session{}
	msgCache := map[string][]Message{}
	for i := range list {
		fb := &list[i]
		sess, ok := sessCache[fb.SessionID]
		if !ok {
			sess, _ = rt.Store.GetSession(ctx, fb.SessionID)
			sessCache[fb.SessionID] = sess
		}
		if sess == nil || !authz.SatisfiesMarkings(caller.Markings, sess.Markings) {
			fb.UnredactedAccessible = false
			continue
		}
		msgs, hasMsgs := msgCache[fb.SessionID]
		if !hasMsgs {
			msgs, _ = rt.Store.ListMessages(ctx, fb.SessionID)
			msgCache[fb.SessionID] = msgs
		}
		if inPrev, outPrev, _, found, isAsst := extractFeedbackPair(msgs, fb.MessageID); found && isAsst {
			fb.UnredactedAccessible = true
			fb.UnredactedInputPreview = inPrev
			fb.UnredactedOutputPreview = outPrev
		}
	}
	return list, nil
}

// PromoteMessageFeedback lets an ontology administrator promote PII-redacted feedback into an
// EvalSuite regression case (or dismiss it).
func (rt *Runtime) PromoteMessageFeedback(ctx context.Context, caller Caller, feedbackID string, req PromoteFeedbackInput) (*PromoteFeedbackResult, error) {
	if caller.OrgID != "" {
		ctx = tenant.WithOrg(ctx, caller.OrgID)
	}
	if !rt.isAdmin(caller) {
		return nil, forbidden("only an administrator may promote or dismiss production feedback")
	}
	if rt.Feedback == nil {
		return nil, &LogicError{Status: http.StatusServiceUnavailable, Code: "FEEDBACK_UNAVAILABLE", Message: "feedback store is not configured"}
	}
	fb, err := rt.Feedback.GetFeedback(ctx, feedbackID)
	if err != nil {
		return nil, err
	}
	if err := caller.mayUse(fb.Ontology); err != nil {
		return nil, err
	}
	action := strings.ToUpper(strings.TrimSpace(req.Action))
	if action == "" {
		action = "PROMOTE"
	}
	if action == "DISMISS" {
		if fb.Status == FeedbackStatusPromoted {
			return nil, errFeedbackAlreadyPromoted
		}
		updated, err := rt.Feedback.UpdateFeedbackStatus(ctx, fb.ID, FeedbackStatusDismissed, "", "", caller.ID)
		if err != nil {
			return nil, err
		}
		return &PromoteFeedbackResult{Feedback: *updated}, nil
	}
	if action != "PROMOTE" {
		return nil, &LogicError{Status: http.StatusBadRequest, Code: "INVALID_ACTION", Message: "action must be PROMOTE or DISMISS"}
	}
	if fb.Status == FeedbackStatusPromoted {
		return nil, errFeedbackAlreadyPromoted
	}
	if rt.Evals == nil {
		return nil, &LogicError{Status: http.StatusServiceUnavailable, Code: "EVAL_STORE_UNAVAILABLE", Message: "evaluation suite store is not configured"}
	}

	targetSuite, err := rt.resolveOrInitFeedbackSuite(ctx, caller, fb, req)
	if err != nil {
		return nil, err
	}

	caseID := strings.TrimSpace(req.CaseID)
	if caseID == "" {
		caseID = "fb_" + strings.TrimPrefix(fb.ID, "fb_")
	}
	desc := strings.TrimSpace(req.Description)
	if desc == "" {
		tagPart := ""
		if len(fb.ReasonTags) > 0 {
			tagPart = " [" + strings.Join(fb.ReasonTags, ", ") + "]"
		}
		desc = fmt.Sprintf("Promoted from production feedback %s (%s)%s", fb.ID, fb.Rating, tagPart)
	}
	replayResp := firstNonEmptyStr(fb.GoldenCorrection, fb.RedactedOutput)
	newCase := EvalCase{
		ID:                  caseID,
		Description:         desc,
		Prompt:              fb.RedactedInput,
		AgentReplayResponse: replayResp,
		Rubric: []RubricCriterion{
			{
				Name:   "non_empty_answer",
				Field:  "answer",
				Op:     "non_empty",
				Weight: 1.0,
			},
		},
		MinRubricScore: 0.8,
	}
	if contains := strings.TrimSpace(req.ExpectedContains); contains != "" {
		redContains, _ := NewPIIRedactor().RedactText(contains)
		newCase.OutputAssertions = &OutputAssertions{
			Contains: map[string]string{"answer": redContains},
		}
	}
	if req.UseLLMJudge {
		rubricText := "Verify the response aligns with the expected production golden correction and avoids the flagged failure mode."
		if fb.GoldenCorrection != "" {
			rubricText += " Expected golden correction: " + fb.GoldenCorrection
		}
		newCase.LLMJudge = &LLMJudgeConfig{
			MinScore: 0.75,
			Criteria: []LLMJudgeCriterion{
				{
					Name:        "production_feedback_alignment",
					Description: rubricText,
					Weight:      1.0,
				},
			},
		}
	}

	replaced := false
	for i := range targetSuite.Cases {
		if targetSuite.Cases[i].ID == newCase.ID {
			targetSuite.Cases[i] = newCase
			replaced = true
			break
		}
	}
	if !replaced {
		targetSuite.Cases = append(targetSuite.Cases, newCase)
	}

	savedSuite, err := rt.Evals.UpsertSuite(ctx, *targetSuite)
	if err != nil {
		return nil, err
	}
	updated, err := rt.Feedback.UpdateFeedbackStatus(ctx, fb.ID, FeedbackStatusPromoted, savedSuite.Name, newCase.ID, caller.ID)
	if err != nil {
		return nil, err
	}
	return &PromoteFeedbackResult{
		Feedback: *updated,
		Suite:    savedSuite,
		Case:     &newCase,
	}, nil
}

func (rt *Runtime) resolveOrInitFeedbackSuite(ctx context.Context, caller Caller, fb *MessageFeedback, req PromoteFeedbackInput) (*EvalSuite, error) {
	if sid := strings.TrimSpace(req.SuiteID); sid != "" {
		if s, err := rt.Evals.GetSuite(ctx, sid); err == nil && s != nil {
			if s.Ontology != fb.Ontology {
				return nil, &LogicError{Status: http.StatusBadRequest, Code: "SUITE_ONTOLOGY_MISMATCH", Message: fmt.Sprintf("eval suite %q belongs to ontology %q, not %q", s.Name, s.Ontology, fb.Ontology)}
			}
			return s, nil
		}
		for i := range rt.DiskEvalSuites {
			if rt.DiskEvalSuites[i].ID == sid && rt.DiskEvalSuites[i].Ontology == fb.Ontology {
				cp := rt.DiskEvalSuites[i]
				cp.ID = ""
				cp.CreatedBy = caller.ID
				return &cp, nil
			}
		}
		return nil, &LogicError{Status: http.StatusNotFound, Code: "EVAL_SUITE_NOT_FOUND", Message: fmt.Sprintf("eval suite %q not found", sid)}
	}

	suiteName := strings.TrimSpace(req.SuiteName)
	targetAgent := firstNonEmptyStr(req.TargetAgentType, fb.AgentType)
	if targetAgent == "" && rt.Ontologies != nil {
		if ont, err := rt.resolveOntologyVersion(ctx, fb.Ontology, 0); err == nil && ont != nil {
			names := make([]string, 0, len(ont.AgentTypes))
			for k := range ont.AgentTypes {
				names = append(names, k)
			}
			sort.Strings(names)
			if len(names) > 0 {
				targetAgent = names[0]
			}
		}
	}
	if targetAgent == "" {
		targetAgent = "defaultCopilot"
	}
	if suiteName == "" {
		suiteName = fb.Ontology + "_" + sanitizeID(targetAgent) + "_feedback_regression"
	}

	existingList, err := rt.Evals.ListSuites(ctx, fb.Ontology)
	if err != nil {
		return nil, err
	}
	for i := range existingList {
		if existingList[i].Name == suiteName {
			cp := existingList[i]
			return &cp, nil
		}
	}
	for i := range rt.DiskEvalSuites {
		if rt.DiskEvalSuites[i].Ontology == fb.Ontology && rt.DiskEvalSuites[i].Name == suiteName {
			cp := rt.DiskEvalSuites[i]
			cp.ID = ""
			cp.CreatedBy = caller.ID
			return &cp, nil
		}
	}
	return &EvalSuite{
		Ontology:    fb.Ontology,
		Name:        suiteName,
		Description: fmt.Sprintf("Production feedback regression suite for %s on ontology %s", targetAgent, fb.Ontology),
		TargetKind:  "AGENT_TYPE",
		TargetName:  targetAgent,
		Cases:       []EvalCase{},
		CreatedBy:   caller.ID,
	}, nil
}

// ---------- HTTP Handlers ----------

func (h *Handler) submitMessageFeedback(w http.ResponseWriter, r *http.Request, caller Caller) {
	sessionID := chi.URLParam(r, "id")
	messageID := chi.URLParam(r, "messageId")
	var req SubmitFeedbackInput
	if err := json.NewDecoder(io.LimitReader(r.Body, 1<<20)).Decode(&req); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]any{"errorCode": "INVALID_JSON", "message": err.Error()})
		return
	}
	saved, err := h.Runtime.SubmitMessageFeedback(r.Context(), caller, sessionID, messageID, req)
	if err != nil {
		switch {
		case writeDenied(w, err, "FORBIDDEN"):
		case errors.Is(err, ErrNotFound):
			writeJSON(w, http.StatusNotFound, map[string]any{"errorCode": "SESSION_NOT_FOUND", "message": "session not found"})
		case errors.Is(err, errFeedbackMessageNotFound):
			writeJSON(w, http.StatusNotFound, map[string]any{"errorCode": "MESSAGE_NOT_FOUND", "message": err.Error()})
		case errors.Is(err, errFeedbackNotAssistant):
			writeJSON(w, http.StatusBadRequest, map[string]any{"errorCode": "INVALID_FEEDBACK_TARGET", "message": err.Error()})
		case errors.Is(err, errFeedbackAlreadyPromoted):
			writeJSON(w, http.StatusConflict, map[string]any{"errorCode": "FEEDBACK_ALREADY_PROMOTED", "message": err.Error()})
		default:
			writeLogicErr(w, err)
		}
		return
	}
	writeJSON(w, http.StatusOK, saved)
}

func (h *Handler) listMessageFeedback(w http.ResponseWriter, r *http.Request, caller Caller) {
	ont, ok := h.listedOntology(w, r, caller)
	if !ok {
		return
	}
	limit, _ := strconv.Atoi(r.URL.Query().Get("limit"))
	list, err := h.Runtime.ListMessageFeedbackForReview(r.Context(), caller, FeedbackFilter{
		Ontology:  ont,
		Status:    strings.ToUpper(strings.TrimSpace(r.URL.Query().Get("status"))),
		Rating:    strings.ToUpper(strings.TrimSpace(r.URL.Query().Get("rating"))),
		AgentType: strings.TrimSpace(r.URL.Query().Get("agentType")),
		SessionID: strings.TrimSpace(r.URL.Query().Get("sessionId")),
		Limit:     limit,
	})
	if err != nil {
		if writeDenied(w, err, "FORBIDDEN") {
			return
		}
		writeJSON(w, http.StatusInternalServerError, map[string]any{"errorCode": "FEEDBACK_LIST_FAILED", "message": err.Error()})
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"feedback": list})
}

func (h *Handler) promoteMessageFeedback(w http.ResponseWriter, r *http.Request, caller Caller) {
	feedbackID := chi.URLParam(r, "id")
	var req PromoteFeedbackInput
	if err := json.NewDecoder(io.LimitReader(r.Body, 1<<20)).Decode(&req); err != nil && !errors.Is(err, io.EOF) {
		writeJSON(w, http.StatusBadRequest, map[string]any{"errorCode": "INVALID_JSON", "message": err.Error()})
		return
	}
	res, err := h.Runtime.PromoteMessageFeedback(r.Context(), caller, feedbackID, req)
	if err != nil {
		switch {
		case writeDenied(w, err, "FORBIDDEN"):
		case errors.Is(err, ErrNotFound):
			writeJSON(w, http.StatusNotFound, map[string]any{"errorCode": "FEEDBACK_NOT_FOUND", "message": "feedback not found"})
		case errors.Is(err, errFeedbackAlreadyPromoted):
			writeJSON(w, http.StatusConflict, map[string]any{"errorCode": "FEEDBACK_ALREADY_PROMOTED", "message": err.Error()})
		default:
			writeLogicErr(w, err)
		}
		return
	}
	writeJSON(w, http.StatusOK, res)
}

// ---------- In-Memory FeedbackStore ----------

type MemoryFeedbackStore struct {
	mu    sync.RWMutex
	items map[string]MessageFeedback
}

func NewMemoryFeedbackStore() *MemoryFeedbackStore {
	return &MemoryFeedbackStore{items: map[string]MessageFeedback{}}
}

func (m *MemoryFeedbackStore) UpsertFeedback(ctx context.Context, fb MessageFeedback) (*MessageFeedback, error) {
	orgID := tenant.OrgFrom(ctx)
	fb.OrgID = orgID
	now := time.Now().UTC()
	if fb.ReasonTags == nil {
		fb.ReasonTags = []string{}
	}
	if fb.PIISummary.ByCategory == nil {
		fb.PIISummary.ByCategory = map[string]int{}
	}
	if fb.Status == "" {
		fb.Status = FeedbackStatusPending
	}

	m.mu.Lock()
	defer m.mu.Unlock()
	for id, existing := range m.items {
		if existing.OrgID == orgID && existing.SessionID == fb.SessionID && existing.MessageID == fb.MessageID && existing.Actor == fb.Actor {
			if existing.Status == FeedbackStatusPromoted {
				return nil, errFeedbackAlreadyPromoted
			}
			fb.ID = id
			fb.CreatedAt = existing.CreatedAt
			fb.Status = FeedbackStatusPending
			break
		}
	}
	if fb.ID == "" {
		fb.ID = "fb_" + strings.ReplaceAll(uuid.NewString(), "-", "")[:16]
	}
	if fb.CreatedAt.IsZero() {
		fb.CreatedAt = now
	}
	fb.UpdatedAt = now
	m.items[fb.ID] = cloneFeedback(fb)
	out := cloneFeedback(fb)
	return &out, nil
}

func (m *MemoryFeedbackStore) GetFeedback(ctx context.Context, id string) (*MessageFeedback, error) {
	orgID := tenant.OrgFrom(ctx)
	m.mu.RLock()
	defer m.mu.RUnlock()
	fb, ok := m.items[id]
	if !ok || fb.OrgID != orgID {
		return nil, ErrNotFound
	}
	out := cloneFeedback(fb)
	return &out, nil
}

func (m *MemoryFeedbackStore) ListFeedback(ctx context.Context, f FeedbackFilter) ([]MessageFeedback, error) {
	orgID := tenant.OrgFrom(ctx)
	limit := f.Limit
	if limit <= 0 || limit > 200 {
		limit = 100
	}
	m.mu.RLock()
	defer m.mu.RUnlock()
	out := []MessageFeedback{}
	for _, fb := range m.items {
		if fb.OrgID != orgID {
			continue
		}
		if f.Ontology != "" && fb.Ontology != f.Ontology {
			continue
		}
		if f.Status != "" && fb.Status != f.Status {
			continue
		}
		if f.Rating != "" && fb.Rating != f.Rating {
			continue
		}
		if f.AgentType != "" && fb.AgentType != f.AgentType {
			continue
		}
		if f.SessionID != "" && fb.SessionID != f.SessionID {
			continue
		}
		out = append(out, cloneFeedback(fb))
	}
	sort.Slice(out, func(i, j int) bool { return out[i].CreatedAt.After(out[j].CreatedAt) })
	if len(out) > limit {
		out = out[:limit]
	}
	return out, nil
}

func (m *MemoryFeedbackStore) ListSessionFeedback(ctx context.Context, sessionID string) ([]MessageFeedback, error) {
	return m.ListFeedback(ctx, FeedbackFilter{SessionID: sessionID, Limit: 200})
}

func (m *MemoryFeedbackStore) UpdateFeedbackStatus(ctx context.Context, id, status, promotedSuite, promotedCaseID, reviewedBy string) (*MessageFeedback, error) {
	orgID := tenant.OrgFrom(ctx)
	m.mu.Lock()
	defer m.mu.Unlock()
	fb, ok := m.items[id]
	if !ok || fb.OrgID != orgID {
		return nil, ErrNotFound
	}
	now := time.Now().UTC()
	fb.Status = status
	fb.PromotedSuite = promotedSuite
	fb.PromotedCaseID = promotedCaseID
	fb.ReviewedBy = reviewedBy
	fb.ReviewedAt = &now
	fb.UpdatedAt = now
	m.items[id] = cloneFeedback(fb)
	out := cloneFeedback(fb)
	return &out, nil
}

func cloneFeedback(in MessageFeedback) MessageFeedback {
	out := in
	out.ReasonTags = append([]string{}, in.ReasonTags...)
	if in.PIISummary.ByCategory != nil {
		out.PIISummary.ByCategory = make(map[string]int, len(in.PIISummary.ByCategory))
		for k, v := range in.PIISummary.ByCategory {
			out.PIISummary.ByCategory[k] = v
		}
	} else {
		out.PIISummary.ByCategory = map[string]int{}
	}
	return out
}

// ---------- PostgreSQL FeedbackStore (migrations/000076_agent_feedback_flywheel) ----------

type PGFeedbackStore struct {
	Pool *pgxpool.Pool
}

func NewPGFeedbackStore(pool *pgxpool.Pool) *PGFeedbackStore {
	return &PGFeedbackStore{Pool: pool}
}

func (s *PGFeedbackStore) UpsertFeedback(ctx context.Context, fb MessageFeedback) (*MessageFeedback, error) {
	orgID := tenant.OrgFrom(ctx)
	if fb.ID == "" {
		fb.ID = "fb_" + strings.ReplaceAll(uuid.NewString(), "-", "")[:16]
	}
	if fb.ReasonTags == nil {
		fb.ReasonTags = []string{}
	}
	if fb.PIISummary.ByCategory == nil {
		fb.PIISummary.ByCategory = map[string]int{}
	}
	piiJSON, err := json.Marshal(fb.PIISummary)
	if err != nil {
		return nil, err
	}
	var out MessageFeedback
	var rawPII []byte
	err = pgx.BeginFunc(ctx, s.Pool, func(tx pgx.Tx) error {
		if err := tenant.ApplyTx(ctx, tx); err != nil {
			return err
		}
		var existingStatus string
		serr := tx.QueryRow(ctx, `
SELECT status FROM agent.message_feedback
WHERE org_id = $1 AND session_id = $2 AND message_id = $3 AND actor = $4`,
			orgID, fb.SessionID, fb.MessageID, fb.Actor).Scan(&existingStatus)
		if serr == nil && existingStatus == FeedbackStatusPromoted {
			return errFeedbackAlreadyPromoted
		}
		if serr != nil && !errors.Is(serr, pgx.ErrNoRows) {
			return serr
		}
		return tx.QueryRow(ctx, `
INSERT INTO agent.message_feedback (
  id, org_id, ontology, session_id, message_id, agent_type, actor, rating, reason_tags,
  comment, golden_correction, redacted_input, redacted_output, pii_summary, status, updated_at
) VALUES ($1,$2,$3,$4,$5,$6,$7,$8,$9,$10,$11,$12,$13,$14::jsonb,'PENDING',now())
ON CONFLICT (org_id, session_id, message_id, actor) DO UPDATE SET
  rating = EXCLUDED.rating,
  reason_tags = EXCLUDED.reason_tags,
  comment = EXCLUDED.comment,
  golden_correction = EXCLUDED.golden_correction,
  redacted_input = EXCLUDED.redacted_input,
  redacted_output = EXCLUDED.redacted_output,
  pii_summary = EXCLUDED.pii_summary,
  status = 'PENDING',
  updated_at = now()
RETURNING id, org_id, ontology, session_id, message_id, agent_type, actor, rating, reason_tags,
          comment, golden_correction, redacted_input, redacted_output, pii_summary, status,
          promoted_suite, promoted_case_id, reviewed_by, reviewed_at, created_at, updated_at`,
			fb.ID, orgID, fb.Ontology, fb.SessionID, fb.MessageID, fb.AgentType, fb.Actor, fb.Rating,
			fb.ReasonTags, fb.Comment, fb.GoldenCorrection, fb.RedactedInput, fb.RedactedOutput, string(piiJSON),
		).Scan(
			&out.ID, &out.OrgID, &out.Ontology, &out.SessionID, &out.MessageID, &out.AgentType,
			&out.Actor, &out.Rating, &out.ReasonTags, &out.Comment, &out.GoldenCorrection,
			&out.RedactedInput, &out.RedactedOutput, &rawPII, &out.Status,
			&out.PromotedSuite, &out.PromotedCaseID, &out.ReviewedBy, &out.ReviewedAt,
			&out.CreatedAt, &out.UpdatedAt,
		)
	})
	if err != nil {
		return nil, err
	}
	_ = json.Unmarshal(rawPII, &out.PIISummary)
	if out.ReasonTags == nil {
		out.ReasonTags = []string{}
	}
	if out.PIISummary.ByCategory == nil {
		out.PIISummary.ByCategory = map[string]int{}
	}
	return &out, nil
}

func (s *PGFeedbackStore) GetFeedback(ctx context.Context, id string) (*MessageFeedback, error) {
	orgID := tenant.OrgFrom(ctx)
	var out MessageFeedback
	var rawPII []byte
	err := pgx.BeginFunc(ctx, s.Pool, func(tx pgx.Tx) error {
		if err := tenant.ApplyTx(ctx, tx); err != nil {
			return err
		}
		return tx.QueryRow(ctx, `
SELECT id, org_id, ontology, session_id, message_id, agent_type, actor, rating, reason_tags,
       comment, golden_correction, redacted_input, redacted_output, pii_summary, status,
       promoted_suite, promoted_case_id, reviewed_by, reviewed_at, created_at, updated_at
FROM agent.message_feedback
WHERE org_id = $1 AND id = $2`, orgID, id).Scan(
			&out.ID, &out.OrgID, &out.Ontology, &out.SessionID, &out.MessageID, &out.AgentType,
			&out.Actor, &out.Rating, &out.ReasonTags, &out.Comment, &out.GoldenCorrection,
			&out.RedactedInput, &out.RedactedOutput, &rawPII, &out.Status,
			&out.PromotedSuite, &out.PromotedCaseID, &out.ReviewedBy, &out.ReviewedAt,
			&out.CreatedAt, &out.UpdatedAt,
		)
	})
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, ErrNotFound
	}
	if err != nil {
		return nil, err
	}
	_ = json.Unmarshal(rawPII, &out.PIISummary)
	if out.ReasonTags == nil {
		out.ReasonTags = []string{}
	}
	if out.PIISummary.ByCategory == nil {
		out.PIISummary.ByCategory = map[string]int{}
	}
	return &out, nil
}

func (s *PGFeedbackStore) ListFeedback(ctx context.Context, f FeedbackFilter) ([]MessageFeedback, error) {
	orgID := tenant.OrgFrom(ctx)
	limit := f.Limit
	if limit <= 0 || limit > 200 {
		limit = 100
	}
	out := []MessageFeedback{}
	err := pgx.BeginFunc(ctx, s.Pool, func(tx pgx.Tx) error {
		if err := tenant.ApplyTx(ctx, tx); err != nil {
			return err
		}
		rows, err := tx.Query(ctx, `
SELECT id, org_id, ontology, session_id, message_id, agent_type, actor, rating, reason_tags,
       comment, golden_correction, redacted_input, redacted_output, pii_summary, status,
       promoted_suite, promoted_case_id, reviewed_by, reviewed_at, created_at, updated_at
FROM agent.message_feedback
WHERE org_id = $1
  AND ($2 = '' OR ontology = $2)
  AND ($3 = '' OR status = $3)
  AND ($4 = '' OR rating = $4)
  AND ($5 = '' OR agent_type = $5)
  AND ($6 = '' OR session_id = $6)
ORDER BY created_at DESC
LIMIT $7`, orgID, f.Ontology, f.Status, f.Rating, f.AgentType, f.SessionID, limit)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var fb MessageFeedback
			var rawPII []byte
			if err := rows.Scan(
				&fb.ID, &fb.OrgID, &fb.Ontology, &fb.SessionID, &fb.MessageID, &fb.AgentType,
				&fb.Actor, &fb.Rating, &fb.ReasonTags, &fb.Comment, &fb.GoldenCorrection,
				&fb.RedactedInput, &fb.RedactedOutput, &rawPII, &fb.Status,
				&fb.PromotedSuite, &fb.PromotedCaseID, &fb.ReviewedBy, &fb.ReviewedAt,
				&fb.CreatedAt, &fb.UpdatedAt,
			); err != nil {
				return err
			}
			_ = json.Unmarshal(rawPII, &fb.PIISummary)
			if fb.ReasonTags == nil {
				fb.ReasonTags = []string{}
			}
			if fb.PIISummary.ByCategory == nil {
				fb.PIISummary.ByCategory = map[string]int{}
			}
			out = append(out, fb)
		}
		return rows.Err()
	})
	return out, err
}

func (s *PGFeedbackStore) ListSessionFeedback(ctx context.Context, sessionID string) ([]MessageFeedback, error) {
	return s.ListFeedback(ctx, FeedbackFilter{SessionID: sessionID, Limit: 200})
}

func (s *PGFeedbackStore) UpdateFeedbackStatus(ctx context.Context, id, status, promotedSuite, promotedCaseID, reviewedBy string) (*MessageFeedback, error) {
	orgID := tenant.OrgFrom(ctx)
	var out MessageFeedback
	var rawPII []byte
	err := pgx.BeginFunc(ctx, s.Pool, func(tx pgx.Tx) error {
		if err := tenant.ApplyTx(ctx, tx); err != nil {
			return err
		}
		return tx.QueryRow(ctx, `
UPDATE agent.message_feedback
SET status = $3,
    promoted_suite = $4,
    promoted_case_id = $5,
    reviewed_by = $6,
    reviewed_at = now(),
    updated_at = now()
WHERE org_id = $1 AND id = $2
RETURNING id, org_id, ontology, session_id, message_id, agent_type, actor, rating, reason_tags,
          comment, golden_correction, redacted_input, redacted_output, pii_summary, status,
          promoted_suite, promoted_case_id, reviewed_by, reviewed_at, created_at, updated_at`,
			orgID, id, status, promotedSuite, promotedCaseID, reviewedBy).Scan(
			&out.ID, &out.OrgID, &out.Ontology, &out.SessionID, &out.MessageID, &out.AgentType,
			&out.Actor, &out.Rating, &out.ReasonTags, &out.Comment, &out.GoldenCorrection,
			&out.RedactedInput, &out.RedactedOutput, &rawPII, &out.Status,
			&out.PromotedSuite, &out.PromotedCaseID, &out.ReviewedBy, &out.ReviewedAt,
			&out.CreatedAt, &out.UpdatedAt,
		)
	})
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, ErrNotFound
	}
	if err != nil {
		return nil, err
	}
	_ = json.Unmarshal(rawPII, &out.PIISummary)
	if out.ReasonTags == nil {
		out.ReasonTags = []string{}
	}
	if out.PIISummary.ByCategory == nil {
		out.PIISummary.ByCategory = map[string]int{}
	}
	return &out, nil
}
