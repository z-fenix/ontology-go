package agent

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/google/uuid"

	"github.com/acme/ontology/internal/auth"
	"github.com/acme/ontology/internal/authz"
	"github.com/acme/ontology/internal/platform/apperr"
	"github.com/acme/ontology/internal/spec"
	"github.com/acme/ontology/internal/tenant"
)

// Handler exposes the REST + resumable SSE HTTP API for agent-service (:8086).
type Handler struct {
	Runtime *Runtime
	Auth    auth.Authenticator
}

// Routes mounts all /api/v1/agent/* endpoints.
func (h *Handler) Routes() http.Handler {
	r := chi.NewRouter()
	r.Get("/healthz", func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusOK) })

	r.Route("/api/v1/agent", func(r chi.Router) {
		r.Get("/capabilities", h.requireAuth(h.capabilities))
		r.Get("/providers/health", h.requireAuth(h.providerHealth))
		r.Get("/types", h.requireAuth(h.listAgentTypes))
		r.Get("/types/{name}", h.requireAuth(h.getAgentType))
		r.Get("/security/events", h.requireAuth(h.listSecurityEvents))
		r.Post("/security/probe", h.requireAuth(h.probePromptInjection))
		r.Get("/sessions", h.requireAuth(h.listSessions))
		r.Post("/sessions", h.requireAuth(h.createSession))
		r.Get("/sessions/{id}", h.requireAuth(h.getSession))
		r.Post("/sessions/{id}/messages", h.requireAuth(h.sendMessage))
		r.Post("/sessions/{id}/clarify", h.requireAuth(h.answerClarification))
		r.Post("/sessions/{id}/messages/{messageId}/feedback", h.requireAuth(h.submitMessageFeedback))
		r.Get("/sessions/{id}/events", h.requireAuth(h.streamEvents))
		r.Post("/sessions/{id}/abort", h.requireAuth(h.abortSession))
		r.Post("/sessions/{id}/compact", h.requireAuth(h.compactSession))
		r.Post("/sessions/{id}/fork", h.requireAuth(h.forkSession))

		// Human Feedback -> PII-Redacted EvalSuite Production Flywheel (admin review & promote)
		r.Get("/feedback", h.requireAdmin(h.listMessageFeedback))
		r.Post("/feedback/{id}/promote", h.requireAdmin(h.promoteMessageFeedback))

		r.Get("/approvals", h.requireAuth(h.listApprovals))
		r.Post("/approvals/{id}/decide", h.requireAuth(h.decideApproval))
		r.Post("/approvals/{id}/execute", h.requireAuth(h.executeApproval))

		r.Get("/skills", h.requireAuth(h.listSkills))
		r.Get("/memory", h.requireAuth(h.listMemory))
		r.Put("/memory", h.requireAuth(h.putMemory))
		r.Delete("/memory/{key}", h.requireAuth(h.deleteMemory))

		// Cross-session Domain Memory (pgvector semantic recall, CBAC markings, verification & 428 physical erasure)
		r.Get("/domain-memory", h.requireAuth(h.listDomainMemories))
		r.Post("/domain-memory", h.requireAuth(h.createDomainMemory))
		r.Post("/domain-memory/search", h.requireAuth(h.searchDomainMemories))
		r.Post("/domain-memory/{id}/verify", h.requireAuth(h.verifyDomainMemory))
		r.Delete("/domain-memory/{id}/erase", h.requireAuth(h.eraseDomainMemory))
		r.Delete("/domain-memory/{id}", h.requireAuth(h.deleteDomainMemory))

		// Monotonic CBAC marking-inheriting cross-session Episodic Memory
		r.Get("/episodic-memory", h.requireAuth(h.listEpisodicMemories))
		r.Post("/episodic-memory", h.requireAuth(h.createEpisodicMemory))
		r.Put("/episodic-memory/{id}", h.requireAuth(h.updateEpisodicMemory))
		r.Delete("/episodic-memory/{id}", h.requireAuth(h.deleteEpisodicMemory))
		r.Post("/episodic-memory/erase", h.requireAuth(h.eraseEpisodicMemories))

		// Prompt Version Registry & Prompt A/B Eval Compare
		r.Get("/prompts", h.requireAuth(h.listPromptVersions))
		r.Post("/prompts", h.requireAdmin(h.upsertPromptVersion))
		r.Post("/prompts/{id}/activate", h.requireAdmin(h.activatePromptVersion))
		r.Delete("/prompts/{id}", h.requireAdmin(h.deletePromptVersion))
		r.Post("/prompts/compare", h.requireAuth(h.comparePromptVersions))

		// Governed Autonomous Background Agent Runs (effect.agentTask)
		r.Post("/autonomous/run", h.requireAuth(h.runAutonomousTask))
		r.Get("/autonomous/runs", h.requireAuth(h.listAutonomousRuns))

		// Persistent Multi-Agent Workflow DAG Orchestrator (Checkpoint Pause/Resume & Step Retry)
		r.Get("/workflows", h.requireAuth(h.listWorkflowDefs))
		r.Post("/workflows", h.requireAuth(h.upsertWorkflowDef))
		r.Get("/workflows/runs", h.requireAuth(h.listWorkflowRuns))
		r.Get("/workflows/runs/{runId}", h.requireAuth(h.getWorkflowRun))
		r.Post("/workflows/runs/{runId}/resume", h.requireAuth(h.resumeWorkflowRun))
		r.Post("/workflows/runs/{runId}/continue", h.requireAuth(h.continueWorkflowRun))
		r.Post("/workflows/runs/{runId}/retry-step", h.requireAuth(h.retryWorkflowStep))
		r.Post("/workflows/runs/{runId}/cancel", h.requireAuth(h.cancelWorkflowRun))
		r.Get("/workflows/{id}", h.requireAuth(h.getWorkflowDef))
		r.Delete("/workflows/{id}", h.requireAuth(h.deleteWorkflowDef))
		r.Post("/workflows/{id}/run", h.requireAuth(h.runWorkflowDef))

		// AIP Logic (read-only declarative LLM functions), NL2ObjectSet & Branch-Only YAML Modeling Copilot
		r.Post("/logic/{ont}/{fn}/execute", h.requireAuth(h.executeLogic))
		r.Post("/logic/{ont}/{fn}/batch", h.requireAuth(h.executeLogicBatch))
		r.Post("/nl2query", h.requireAuth(h.nl2query))
		r.Post("/copilot/generate", h.requireAuth(h.generateCopilotPatch))

		// AIP Evals suites, Multi-Model x Multi-Prompt Matrix, LLM-as-a-Judge & Online Evaluation Policies
		r.Get("/evals/suites", h.requireAuth(h.listEvalSuites))
		r.Put("/evals/suites", h.requireAuth(h.upsertEvalSuite))
		r.Post("/evals/suites/{id}/matrix", h.requireAuth(h.runEvalMatrix))
		r.Get("/evals/matrix-runs", h.requireAuth(h.listEvalMatrixRuns))
		r.Get("/evals/matrix-runs/{id}", h.requireAuth(h.getEvalMatrixRun))
		r.Post("/evals/run", h.requireAuth(h.runEvalSuite))
		r.Get("/evals/runs", h.requireAuth(h.listEvalRuns))
		r.Get("/evals/online-policies", h.requireAuth(h.listOnlineEvalPolicies))
		r.Post("/evals/online-policies", h.requireAuth(h.upsertOnlineEvalPolicy))
		r.Put("/evals/online-policies/{id}", h.requireAuth(h.upsertOnlineEvalPolicy))
		r.Delete("/evals/online-policies/{id}", h.requireAuth(h.deleteOnlineEvalPolicy))
		r.Post("/evals/online-policies/{id}/sample-now", h.requireAuth(h.sampleOnlineEvalNow))
		r.Get("/evals/online-results", h.requireAuth(h.listOnlineEvalResults))

		// Token & Cost Quotas + Usage Ledger
		r.Get("/quotas", h.requireAuth(h.listQuotas))
		r.Put("/quotas", h.requireAdmin(h.upsertQuota))
		r.Delete("/quotas/{id}", h.requireAdmin(h.deleteQuota))
		r.Get("/usage", h.requireAuth(h.usageSummary))

		// Production Trace-to-Eval export endpoint
		r.Post("/traces/{traceId}/export-eval-case", h.requireAuth(h.exportTraceToEvalCase))
	})
	// Ontology-scoped governance aliases for DomainMemory verification and HTTP 428 physical erasure
	r.Post("/api/v1/ontologies/{ont}/memories/{id}/verify", h.requireAuth(h.verifyDomainMemory))
	r.Delete("/api/v1/ontologies/{ont}/memories/{id}/erase", h.requireAuth(h.eraseDomainMemory))
	// AIP Execution Trace Waterfall Debugger, Read-Only Candidate Replay & Trace-to-Eval
	r.Get("/api/v1/ontologies/{ont}/traces", h.requireAuth(h.listOntologyTraces))
	r.Get("/api/v1/ontologies/{ont}/traces/{traceId}", h.requireAuth(h.getOntologyTrace))
	r.Post("/api/v1/ontologies/{ont}/traces/{traceId}/replay", h.requireAuth(h.replayOntologyTrace))
	r.Post("/api/v1/ontologies/{ont}/traces/{traceId}/export-eval-case", h.requireAuth(h.exportTraceToEvalCase))
	return r
}

type authedHandler func(w http.ResponseWriter, r *http.Request, caller Caller)

func (h *Handler) requireAuth(fn authedHandler) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		var caller Caller
		if h.Auth != nil {
			p, err := h.Auth.Authenticate(r)
			if err != nil {
				if ae := apperr.As(err); ae.HTTPStatus == http.StatusForbidden { // signed in, but the token does not cover this
					writeJSON(w, ae.HTTPStatus, map[string]any{"errorCode": ae.Code, "message": ae.Message})
					return
				}
				writeJSON(w, http.StatusUnauthorized, map[string]any{"errorCode": "UNAUTHENTICATED", "message": "authentication required"})
				return
			}
			caller = Caller{
				ID:                 p.ID,
				OrgID:              p.OrgID,
				Kind:               p.Kind,
				OnBehalfOf:         p.OnBehalfOf,
				Groups:             p.Groups,
				Roles:              p.Roles,
				Clearance:          p.Clearance,
				Markings:           p.Markings,
				DeclassifyMarkings: p.DeclassifyMarkings,
				Justification:      requestJustificationHeader(r),
				Purpose:            p.Purpose,
				EmergencySessionID: p.EmergencySessionID,
				Ontologies:         p.AllowedOntologies,
				RawAuthHeader:      r.Header.Get("Authorization"),
				RawHeaders:         r.Header.Clone(),
			}
		} else {
			id := strings.TrimSpace(r.Header.Get("X-Actor"))
			if id == "" {
				writeJSON(w, http.StatusUnauthorized, map[string]any{"errorCode": "UNAUTHENTICATED", "message": "authentication required"})
				return
			}
			orgID, err := tenant.NormalizeOrgID(r.Header.Get(tenant.OrgHeader))
			if err != nil {
				writeJSON(w, http.StatusBadRequest, map[string]any{"errorCode": "INVALID_ORG", "message": err.Error()})
				return
			}
			caller = Caller{
				ID:                 id,
				OrgID:              orgID,
				Kind:               strings.TrimSpace(r.Header.Get("X-Actor-Kind")),
				OnBehalfOf:         strings.TrimSpace(r.Header.Get("X-On-Behalf-Of")),
				Groups:             auth.SplitList(r.Header.Get("X-Actor-Groups")),
				Roles:              auth.SplitList(r.Header.Get("X-Actor-Roles")),
				Clearance:          strings.TrimSpace(r.Header.Get("X-Actor-Clearance")),
				Markings:           auth.SplitList(r.Header.Get("X-Actor-Markings")),
				DeclassifyMarkings: auth.SplitList(r.Header.Get("X-Actor-Declassify-Markings")),
				Justification:      requestJustificationHeader(r),
				Purpose:            strings.TrimSpace(r.Header.Get(auth.HeaderPurpose)),
				EmergencySessionID: strings.TrimSpace(r.Header.Get("X-Emergency-Session-Id")),
				RawAuthHeader:      r.Header.Get("Authorization"),
				RawHeaders:         r.Header.Clone(),
			}
		}
		ctx := tenant.WithOrg(r.Context(), caller.OrgID)
		if br := strings.TrimSpace(r.Header.Get(tenant.BranchHeader)); br != "" {
			ctx = tenant.WithBranch(ctx, br)
		} else if br := strings.TrimSpace(r.URL.Query().Get("branch")); br != "" {
			ctx = tenant.WithBranch(ctx, br)
		}
		fn(w, r.WithContext(ctx), caller)
	}
}

func requestJustificationHeader(r *http.Request) string {
	if r == nil {
		return ""
	}
	if j := strings.TrimSpace(r.Header.Get(auth.HeaderJustification)); j != "" {
		return j
	}
	return strings.TrimSpace(r.Header.Get("X-Justification"))
}

func (h *Handler) capabilities(w http.ResponseWriter, r *http.Request, caller Caller) {
	ont, ok := h.listedOntology(w, r, caller)
	if !ok {
		return
	}
	var compiledOnt *spec.CompiledOntology
	agentTypes := []map[string]any{}
	if h.Runtime.Ontologies != nil {
		if compiled, err := h.Runtime.resolveOntologyVersion(r.Context(), ont, 0); err == nil && compiled != nil {
			compiledOnt = compiled
			for _, ag := range compiled.AgentTypes {
				agentTypes = append(agentTypes, map[string]any{
					"apiName":        ag.APIName,
					"displayName":    ag.DisplayName,
					"description":    ag.Description,
					"i18n":           ag.I18n,
					"permissionMode": ag.PermissionMode,
					"version":        compiled.Version,
					"model":          ag.Model,
					"capabilities":   ag.Capabilities,
					"guardrails":     ag.Guardrails,
				})
			}
		}
	}
	skills := MergeOntologySkills(compiledOnt, nil, h.Runtime.Skills)
	hooks := []string{}
	if h.Runtime.Hooks != nil {
		hooks = h.Runtime.Hooks.Names()
	}
	mcpServers := []string{}
	if h.Runtime.ExternalMCP != nil {
		mcpServers = h.Runtime.ExternalMCP.ServerNames()
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"actor":          caller.ID,
		"orgId":          tenant.OrgFrom(r.Context()),
		"groups":         caller.Groups,
		"roles":          caller.Roles,
		"markings":       caller.Markings,
		"models":         h.Runtime.Providers.AvailableModels(),
		"providerHealth": h.Runtime.Providers.HealthSnapshot(),
		"agentTypes":     agentTypes,
		"skills":         skills,
		"hooks":          hooks,
		"mcpServers":     mcpServers,
		"devWorkspace":   h.Runtime.Workspace != nil,
		"maxTurns":       h.Runtime.Config.MaxTurns,
		"maxCostCny":     h.Runtime.Config.MaxCostCNY,
		"spillBytes":     ToolSpillThresholdBytes,
		"compactBudget":  h.Runtime.Config.CompactionBudget,
	})
}

func (h *Handler) providerHealth(w http.ResponseWriter, r *http.Request, caller Caller) {
	writeJSON(w, http.StatusOK, map[string]any{
		"models": h.Runtime.Providers.AvailableModels(),
		"health": h.Runtime.Providers.HealthSnapshot(),
	})
}

func (h *Handler) createSession(w http.ResponseWriter, r *http.Request, caller Caller) {
	var body struct {
		Ontology         string                  `json:"ontology"`
		AgentType        string                  `json:"agentType"`
		AgentVersion     int64                   `json:"agentVersion"`
		TaskID           string                  `json:"taskId"`
		Surface          Surface                 `json:"surface"`
		ToolDomain       ToolDomain              `json:"toolDomain"`
		PermissionMode   PermissionMode          `json:"permissionMode"`
		Provider         string                  `json:"provider"`
		Model            string                  `json:"model"`
		Title            string                  `json:"title"`
		ActiveScenarioID string                  `json:"activeScenarioId"`
		KPIMetrics       []ScenarioKPIMetricSpec `json:"kpiMetrics"`
	}
	if err := json.NewDecoder(io.LimitReader(r.Body, 1<<20)).Decode(&body); err != nil && !errors.Is(err, io.EOF) {
		writeJSON(w, http.StatusBadRequest, map[string]any{"errorCode": "INVALID_JSON", "message": err.Error()})
		return
	}
	sess, err := h.Runtime.CreateSession(r.Context(), caller, CreateSessionInput{
		Ontology:         body.Ontology,
		AgentType:        body.AgentType,
		AgentVersion:     body.AgentVersion,
		TaskID:           body.TaskID,
		Surface:          body.Surface,
		ToolDomain:       body.ToolDomain,
		PermissionMode:   body.PermissionMode,
		Provider:         body.Provider,
		Model:            body.Model,
		Title:            body.Title,
		ActiveScenarioID: body.ActiveScenarioID,
		KPIMetrics:       body.KPIMetrics,
	})
	if writeDenied(w, err, "FORBIDDEN") {
		return
	}
	if errors.Is(err, ErrAgentTypeNotFound) {
		writeJSON(w, http.StatusNotFound, map[string]any{"errorCode": "AGENT_TYPE_NOT_FOUND", "message": err.Error()})
		return
	}
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]any{"errorCode": "SESSION_CREATE_FAILED", "message": err.Error()})
		return
	}
	writeJSON(w, http.StatusCreated, sess)
}

func (h *Handler) listSessions(w http.ResponseWriter, r *http.Request, caller Caller) {
	ont, ok := h.listedOntology(w, r, caller)
	if !ok {
		return
	}
	f := SessionFilter{
		Ontology:        ont,
		TaskID:          r.URL.Query().Get("taskId"),
		ParentSessionID: r.URL.Query().Get("parentSessionId"),
		Limit:           50,
	}
	if r.URL.Query().Get("all") != "true" || (!caller.HasGroup("auditors") && !caller.HasGroup("approvers") && !caller.HasGroup("sys_admin")) {
		f.ActorID = caller.ID
	}
	sessions, err := h.Runtime.Store.ListSessions(r.Context(), f)
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]any{"errorCode": "LIST_FAILED", "message": err.Error()})
		return
	}
	if sessions == nil {
		sessions = []*Session{}
	}
	writeJSON(w, http.StatusOK, map[string]any{"sessions": sessions})
}

func (h *Handler) getSession(w http.ResponseWriter, r *http.Request, caller Caller) {
	id := chi.URLParam(r, "id")
	sess, ok := h.withSession(w, r, id, func(s *Session) error { return h.Runtime.readSession(caller, s) })
	if !ok {
		return
	}
	msgs, _ := h.Runtime.Store.ListMessages(r.Context(), id)
	hydrateMessageProposals(msgs)
	turns, _ := h.Runtime.Store.ListTurns(r.Context(), id)
	calls, _ := h.Runtime.Store.ListToolCalls(r.Context(), id)
	approvals, _ := h.Runtime.Store.ListApprovals(r.Context(), ApprovalFilter{SessionID: id, Limit: 50})
	children, _ := h.Runtime.Store.ListSessions(r.Context(), SessionFilter{ParentSessionID: id, Limit: 20})
	var feedback []MessageFeedback
	if h.Runtime.Feedback != nil {
		feedback, _ = h.Runtime.Feedback.ListSessionFeedback(r.Context(), id)
	}
	if feedback == nil {
		feedback = []MessageFeedback{}
	}
	resp := map[string]any{
		"session":   sess,
		"messages":  msgs,
		"turns":     turns,
		"toolCalls": calls,
		"approvals": approvals,
		"subagents": children,
		"feedback":  feedback,
	}
	if prop := latestScenarioProposal(msgs); prop != nil {
		resp["scenarioProposal"] = prop
	}
	if cit := latestCitationVerification(msgs); cit != nil {
		resp["citationVerification"] = cit
	}
	if sess.PendingClarification != nil {
		resp["pendingClarification"] = sess.PendingClarification
	}
	writeJSON(w, http.StatusOK, resp)
}

func (h *Handler) answerClarification(w http.ResponseWriter, r *http.Request, caller Caller) {
	id := chi.URLParam(r, "id")
	var body struct {
		ClarificationID string         `json:"clarificationId"`
		Answers         map[string]any `json:"answers"`
		Sync            bool           `json:"sync"`
	}
	if err := json.NewDecoder(io.LimitReader(r.Body, 2<<20)).Decode(&body); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]any{"errorCode": "INVALID_JSON", "message": err.Error()})
		return
	}
	if body.Answers == nil {
		body.Answers = map[string]any{}
	}
	sess, payload, err := h.Runtime.AnswerClarification(r.Context(), caller, id, body.ClarificationID, body.Answers, !body.Sync)
	if err != nil {
		var verr *ClarificationValidationError
		if errors.As(err, &verr) {
			writeJSON(w, http.StatusUnprocessableEntity, map[string]any{
				"errorCode":   "CLARIFICATION_VALIDATION_FAILED",
				"message":     verr.Error(),
				"fieldErrors": verr.FieldErrors,
			})
			return
		}
		var lerr *LogicError
		if errors.As(err, &lerr) {
			status := lerr.Status
			if status <= 0 {
				status = http.StatusBadRequest
			}
			writeJSON(w, status, map[string]any{"errorCode": lerr.Code, "message": lerr.Message})
			return
		}
		if writeDenied(w, err, "FORBIDDEN") {
			return
		}
		status := http.StatusInternalServerError
		if errors.Is(err, ErrNotFound) {
			status = http.StatusNotFound
		}
		writeJSON(w, status, map[string]any{"errorCode": "CLARIFICATION_FAILED", "message": err.Error()})
		return
	}
	if body.Sync {
		msgs, _ := h.Runtime.Store.ListMessages(r.Context(), id)
		hydrateMessageProposals(msgs)
		approvals, _ := h.Runtime.Store.ListApprovals(r.Context(), ApprovalFilter{SessionID: id, Status: ApprovalPending})
		resp := map[string]any{
			"session":       sess,
			"clarification": payload,
			"answer":        lastAssistantText(msgs),
			"messages":      msgs,
			"approvals":     approvals,
		}
		if sess != nil && sess.PendingClarification != nil {
			resp["pendingClarification"] = sess.PendingClarification
		}
		writeJSON(w, http.StatusOK, resp)
		return
	}
	writeJSON(w, http.StatusAccepted, map[string]any{"session": sess, "clarification": payload, "status": "RUNNING"})
}

func (h *Handler) sendMessage(w http.ResponseWriter, r *http.Request, caller Caller) {
	id := chi.URLParam(r, "id")
	var body struct {
		Text             string                  `json:"text"`
		PermissionMode   PermissionMode          `json:"permissionMode"`
		Provider         string                  `json:"provider"`
		Model            string                  `json:"model"`
		Sync             bool                    `json:"sync"`
		ActiveScenarioID string                  `json:"activeScenarioId"`
		KPIMetrics       []ScenarioKPIMetricSpec `json:"kpiMetrics"`
	}
	if err := json.NewDecoder(io.LimitReader(r.Body, 2<<20)).Decode(&body); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]any{"errorCode": "INVALID_JSON", "message": err.Error()})
		return
	}
	if strings.TrimSpace(body.Text) == "" {
		writeJSON(w, http.StatusBadRequest, map[string]any{"errorCode": "EMPTY_MESSAGE", "message": "text is required"})
		return
	}
	if strings.TrimSpace(body.ActiveScenarioID) != "" || len(body.KPIMetrics) > 0 {
		if err := h.Runtime.SetSessionWorkshopContext(r.Context(), caller, id, body.ActiveScenarioID, body.KPIMetrics); err != nil {
			if writeDenied(w, err, "FORBIDDEN") {
				return
			}
			if errors.Is(err, ErrNotFound) {
				writeJSON(w, http.StatusNotFound, map[string]any{"errorCode": "NOT_FOUND", "message": err.Error()})
				return
			}
		}
	}
	sess, err := h.Runtime.SendMessage(r.Context(), caller, id, body.Text, body.PermissionMode, body.Provider, body.Model, !body.Sync)
	if err != nil {
		var blockErr *PromptInjectionBlockedError
		if errors.As(err, &blockErr) {
			writeJSON(w, http.StatusBadRequest, map[string]any{
				"errorCode": "PROMPT_INJECTION_BLOCKED",
				"message":   blockErr.Error(),
				"details": map[string]any{
					"rule":     blockErr.Rule,
					"severity": blockErr.Severity,
					"excerpt":  blockErr.Excerpt,
				},
			})
			return
		}
		var citErr *UnverifiedCitationsBlockedError
		if errors.As(err, &citErr) {
			writeJSON(w, http.StatusUnprocessableEntity, map[string]any{
				"errorCode": "UNVERIFIED_CITATIONS_BLOCKED",
				"message":   citErr.Error(),
				"details": map[string]any{
					"citationVerification": citErr.Verification,
				},
			})
			return
		}
		var verr *ModelVisionUnsupportedError
		if errors.As(err, &verr) {
			writeJSON(w, http.StatusUnprocessableEntity, map[string]any{
				"errorCode": "MODEL_VISION_UNSUPPORTED",
				"message":   verr.Error(),
			})
			return
		}
		var lerr *LogicError
		if errors.As(err, &lerr) {
			status := lerr.Status
			if status <= 0 {
				status = http.StatusBadRequest
			}
			writeJSON(w, status, map[string]any{
				"errorCode": lerr.Code,
				"message":   lerr.Message,
				"details":   lerr.Details,
			})
			return
		}
		if writeDenied(w, err, "FORBIDDEN") {
			return
		}
		status := http.StatusInternalServerError
		if errors.Is(err, ErrNotFound) {
			status = http.StatusNotFound
		}
		writeJSON(w, status, map[string]any{"errorCode": "SEND_FAILED", "message": err.Error()})
		return
	}
	if body.Sync {
		msgs, _ := h.Runtime.Store.ListMessages(r.Context(), id)
		hydrateMessageProposals(msgs)
		approvals, _ := h.Runtime.Store.ListApprovals(r.Context(), ApprovalFilter{SessionID: id, Status: ApprovalPending})
		resp := map[string]any{
			"session":   sess,
			"answer":    lastAssistantText(msgs),
			"messages":  msgs,
			"approvals": approvals,
		}
		if prop := latestScenarioProposal(msgs); prop != nil {
			resp["scenarioProposal"] = prop
		}
		if cit := latestCitationVerification(msgs); cit != nil {
			resp["citationVerification"] = cit
		}
		if sess != nil && sess.PendingClarification != nil {
			resp["pendingClarification"] = sess.PendingClarification
		}
		writeJSON(w, http.StatusOK, resp)
		return
	}
	writeJSON(w, http.StatusAccepted, map[string]any{"session": sess, "status": "RUNNING"})
}

func (h *Handler) streamEvents(w http.ResponseWriter, r *http.Request, caller Caller) {
	id := chi.URLParam(r, "id")
	if _, ok := h.withSession(w, r, id, func(s *Session) error { return h.Runtime.readSession(caller, s) }); !ok {
		return
	}
	var afterID int64
	if raw := strings.TrimSpace(r.Header.Get("Last-Event-ID")); raw != "" {
		afterID, _ = strconv.ParseInt(raw, 10, 64)
	} else if raw := strings.TrimSpace(r.URL.Query().Get("afterEventId")); raw != "" {
		afterID, _ = strconv.ParseInt(raw, 10, 64)
	}

	ch, err := h.Runtime.Subscribe(r.Context(), id, afterID)
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]any{"errorCode": "STREAM_FAILED", "message": err.Error()})
		return
	}
	w.Header().Set("Content-Type", "text/event-stream")
	w.Header().Set("Cache-Control", "no-cache")
	w.Header().Set("Connection", "keep-alive")
	w.Header().Set("X-Accel-Buffering", "no")
	w.WriteHeader(http.StatusOK)

	rc := http.NewResponseController(w)
	_ = rc.Flush()

	keepAlive := time.NewTicker(20 * time.Second)
	defer keepAlive.Stop()

	for {
		select {
		case <-r.Context().Done():
			return
		case <-keepAlive.C:
			_, _ = fmt.Fprint(w, ": keepalive\n\n")
			_ = rc.Flush()
		case ev, ok := <-ch:
			if !ok {
				return
			}
			b, _ := json.Marshal(ev)
			_, _ = fmt.Fprintf(w, "id: %d\nevent: %s\ndata: %s\n\n", ev.EventID, ev.Type, string(b))
			_ = rc.Flush()
		}
	}
}

func (h *Handler) abortSession(w http.ResponseWriter, r *http.Request, caller Caller) {
	id := chi.URLParam(r, "id")
	if _, ok := h.withSession(w, r, id, func(s *Session) error {
		if h.Runtime.isAdmin(caller) {
			return nil // administrators may stop a runaway session
		}
		return h.Runtime.ownSession(caller, s)
	}); !ok {
		return
	}
	if err := h.Runtime.AbortSession(r.Context(), id); err != nil {
		writeJSON(w, http.StatusNotFound, map[string]any{"errorCode": "SESSION_NOT_FOUND", "message": err.Error()})
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"sessionId": id, "status": "ABORTED"})
}

func (h *Handler) compactSession(w http.ResponseWriter, r *http.Request, caller Caller) {
	id := chi.URLParam(r, "id")
	if _, ok := h.withSession(w, r, id, func(s *Session) error { return h.Runtime.ownSession(caller, s) }); !ok {
		return
	}
	cp, err := h.Runtime.CompactSession(r.Context(), id, "manual /compact")
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]any{"errorCode": "COMPACT_FAILED", "message": err.Error()})
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"checkpoint": cp})
}

func (h *Handler) forkSession(w http.ResponseWriter, r *http.Request, caller Caller) {
	id := chi.URLParam(r, "id")
	if _, ok := h.withSession(w, r, id, func(s *Session) error { return h.Runtime.ownSession(caller, s) }); !ok {
		return
	}
	var body struct {
		AtSeq int `json:"atSeq"`
	}
	_ = json.NewDecoder(io.LimitReader(r.Body, 1<<20)).Decode(&body)
	newID := "ags-" + strings.ReplaceAll(uuid.NewString(), "-", "")[:12]
	forked, err := h.Runtime.Store.ForkSession(r.Context(), id, newID, caller.ID, body.AtSeq)
	if err != nil {
		writeJSON(w, http.StatusNotFound, map[string]any{"errorCode": "FORK_FAILED", "message": err.Error()})
		return
	}
	writeJSON(w, http.StatusCreated, forked)
}

func (h *Handler) listApprovals(w http.ResponseWriter, r *http.Request, caller Caller) {
	ont, ok := h.listedOntology(w, r, caller)
	if !ok {
		return
	}
	f := ApprovalFilter{
		Ontology:  ont,
		SessionID: r.URL.Query().Get("sessionId"),
		TaskID:    r.URL.Query().Get("taskId"),
		Status:    ApprovalStatus(r.URL.Query().Get("status")),
		Limit:     100,
		VisibleTo: &ApprovalViewer{
			IDs:      []string{caller.ID, caller.person()},
			Groups:   caller.Groups,
			AnyRole:  caller.hasAnyGroup("approvers", "sys_admin"),
			All:      caller.hasAnyGroup("auditors", "sys_admin"),
			Markings: authz.NormalizeMarkings(caller.Markings),
		},
	}
	if f.Status == waitingForRequester { // no stored status: approved, but the caller has to come back for it
		f.Status, f.WaitingFor = "", caller.ID
	}
	list, err := h.Runtime.Store.ListApprovals(r.Context(), f)
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]any{"errorCode": "LIST_APPROVALS_FAILED", "message": err.Error()})
		return
	}
	if list == nil {
		list = []*Approval{}
	}
	type agentApprovalView struct {
		*Approval
		CanDecide             bool     `json:"canDecide"`
		CannotDecideReasons   []string `json:"cannotDecideReasons,omitempty"`
		CurrentStageAssignees []string `json:"currentStageAssignees,omitempty"`
	}
	views := make([]agentApprovalView, 0, len(list))
	for _, app := range list {
		v := agentApprovalView{Approval: app}
		if app.RequiredApproverRole != "" {
			v.CurrentStageAssignees = []string{app.RequiredApproverRole}
		}
		if app.Status == ApprovalPending {
			sess, serr := h.Runtime.Store.GetSession(r.Context(), app.SessionID)
			if serr == nil && sess != nil {
				if err := authorizeDecision(app, sess, caller, true); err == nil {
					v.CanDecide = true
				} else {
					var reasons []string
					if caller.ID == sess.ActorID || caller.person() == sess.ActorID {
						reasons = append(reasons, "SELF_APPROVAL_FORBIDDEN")
					}
					if app.RequiredApproverRole != "" && !caller.hasAnyGroup(app.RequiredApproverRole, "approvers", "sys_admin") {
						reasons = append(reasons, "STAGE_NOT_ASSIGNED")
					}
					if len(reasons) == 0 {
						reasons = append(reasons, "APPROVAL_FORBIDDEN")
					}
					v.CannotDecideReasons = reasons
				}
			}
		}
		views = append(views, v)
	}
	writeJSON(w, http.StatusOK, map[string]any{"approvals": views, "total": len(views)})
}

func (h *Handler) executeApproval(w http.ResponseWriter, r *http.Request, caller Caller) {
	app, out, err := h.Runtime.ExecuteApproval(r.Context(), caller, chi.URLParam(r, "id"), r.URL.Query().Get("sync") != "true")
	switch {
	case err == nil:
		writeJSON(w, http.StatusOK, map[string]any{"approval": app, "execution": out})
	case writeDenied(w, err, "APPROVAL_EXECUTE_FAILED"):
	case errors.Is(err, ErrNotFound):
		writeJSON(w, http.StatusNotFound, map[string]any{"errorCode": "APPROVAL_NOT_FOUND", "message": err.Error()})
	default:
		writeJSON(w, http.StatusConflict, map[string]any{"errorCode": "APPROVAL_EXECUTE_FAILED", "message": err.Error()})
	}
}

func (h *Handler) decideApproval(w http.ResponseWriter, r *http.Request, caller Caller) {
	id := chi.URLParam(r, "id")
	var body struct {
		Approve bool   `json:"approve"`
		Note    string `json:"note"`
		Sync    bool   `json:"sync"`
	}
	if err := json.NewDecoder(io.LimitReader(r.Body, 1<<20)).Decode(&body); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]any{"errorCode": "INVALID_JSON", "message": err.Error()})
		return
	}
	app, execOut, err := h.Runtime.DecideApproval(r.Context(), caller, id, body.Approve, body.Note, !body.Sync)
	if err != nil {
		if writeDenied(w, err, "APPROVAL_DECIDE_FAILED") {
			return
		}
		status := http.StatusBadRequest
		if errors.Is(err, ErrNotFound) {
			status = http.StatusNotFound
		}
		writeJSON(w, status, map[string]any{"errorCode": "APPROVAL_DECIDE_FAILED", "message": err.Error()})
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"approval": app, "execution": execOut})
}

func (h *Handler) listSkills(w http.ResponseWriter, r *http.Request, caller Caller) {
	ont, ok := h.listedOntology(w, r, caller)
	if !ok {
		return
	}
	var compiled *spec.CompiledOntology
	if h.Runtime.Ontologies != nil {
		compiled, _ = h.Runtime.resolveOntologyVersion(r.Context(), ont, 0)
	}
	skills := MergeOntologySkills(compiled, nil, h.Runtime.Skills)
	writeJSON(w, http.StatusOK, map[string]any{"skills": skills})
}

func (h *Handler) listMemory(w http.ResponseWriter, r *http.Request, caller Caller) {
	ont, ok := h.listedOntology(w, r, caller)
	if !ok {
		return
	}
	entries, err := h.Runtime.Store.ListMemory(r.Context(), caller.ID, ont)
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]any{"errorCode": "MEMORY_FAILED", "message": err.Error()})
		return
	}
	if entries == nil {
		entries = []MemoryEntry{}
	}
	writeJSON(w, http.StatusOK, map[string]any{"entries": entries})
}

func (h *Handler) putMemory(w http.ResponseWriter, r *http.Request, caller Caller) {
	var body struct {
		Ontology string `json:"ontology"`
		Scope    string `json:"scope"`
		Key      string `json:"key"`
		Content  string `json:"content"`
	}
	if err := json.NewDecoder(io.LimitReader(r.Body, 1<<20)).Decode(&body); err != nil || body.Key == "" {
		writeJSON(w, http.StatusBadRequest, map[string]any{"errorCode": "INVALID_BODY", "message": "key and content are required"})
		return
	}
	if writeDenied(w, caller.mayUse(body.Ontology), "") {
		return
	}
	err := h.Runtime.Store.UpsertMemory(r.Context(), MemoryEntry{
		UserID: caller.ID, Ontology: body.Ontology, Scope: body.Scope, Key: body.Key, Content: body.Content,
	})
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]any{"errorCode": "MEMORY_SAVE_FAILED", "message": err.Error()})
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"saved": true, "key": body.Key})
}

func (h *Handler) deleteMemory(w http.ResponseWriter, r *http.Request, caller Caller) {
	key := chi.URLParam(r, "key")
	ont, ok := h.listedOntology(w, r, caller)
	if !ok {
		return
	}
	_ = h.Runtime.Store.DeleteMemory(r.Context(), caller.ID, ont, r.URL.Query().Get("scope"), key)
	writeJSON(w, http.StatusOK, map[string]any{"deleted": true, "key": key})
}

func (h *Handler) listAgentTypes(w http.ResponseWriter, r *http.Request, caller Caller) {
	ontName, ok := h.listedOntology(w, r, caller)
	if !ok {
		return
	}
	var ver int64
	if raw := strings.TrimSpace(r.URL.Query().Get("version")); raw != "" {
		if v, err := strconv.ParseInt(raw, 10, 64); err == nil && v > 0 {
			ver = v
		}
	}
	compiled, err := h.Runtime.resolveOntologyVersion(r.Context(), ontName, ver)
	if err != nil || compiled == nil {
		writeJSON(w, http.StatusOK, map[string]any{"ontology": ontName, "version": ver, "agentTypes": []any{}})
		return
	}
	names := make([]string, 0, len(compiled.AgentTypes))
	for k := range compiled.AgentTypes {
		names = append(names, k)
	}
	// deterministic order
	for i := 0; i < len(names); i++ {
		for j := i + 1; j < len(names); j++ {
			if names[j] < names[i] {
				names[i], names[j] = names[j], names[i]
			}
		}
	}
	list := make([]any, 0, len(names))
	for _, k := range names {
		list = append(list, compiled.AgentTypes[k])
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"ontology":   compiled.APIName,
		"version":    compiled.Version,
		"agentTypes": list,
	})
}

func (h *Handler) getAgentType(w http.ResponseWriter, r *http.Request, caller Caller) {
	ontName, ok := h.listedOntology(w, r, caller)
	if !ok {
		return
	}
	name := chi.URLParam(r, "name")
	var ver int64
	if raw := strings.TrimSpace(r.URL.Query().Get("version")); raw != "" {
		if v, err := strconv.ParseInt(raw, 10, 64); err == nil && v > 0 {
			ver = v
		}
	}
	compiled, err := h.Runtime.resolveOntologyVersion(r.Context(), ontName, ver)
	if err != nil || compiled == nil || compiled.AgentTypes[name] == nil {
		writeJSON(w, http.StatusNotFound, map[string]any{"errorCode": "AGENT_TYPE_NOT_FOUND", "message": fmt.Sprintf("agentType %q not found in ontology %q", name, ontName)})
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"ontology":  compiled.APIName,
		"version":   compiled.Version,
		"agentType": compiled.AgentTypes[name],
	})
}

func (h *Handler) listSecurityEvents(w http.ResponseWriter, r *http.Request, caller Caller) {
	ontName, ok := h.listedOntology(w, r, caller)
	if !ok {
		return
	}
	if h.Runtime.Security == nil {
		writeJSON(w, http.StatusOK, map[string]any{"events": []SecurityEvent{}})
		return
	}
	limit := 50
	if raw := strings.TrimSpace(r.URL.Query().Get("limit")); raw != "" {
		if n, err := strconv.Atoi(raw); err == nil && n > 0 {
			limit = n
		}
	}
	events, err := h.Runtime.Security.ListSecurityEvents(r.Context(), SecurityEventFilter{
		Ontology:  ontName,
		SessionID: strings.TrimSpace(r.URL.Query().Get("sessionId")),
		Category:  strings.TrimSpace(r.URL.Query().Get("category")),
		Severity:  strings.TrimSpace(r.URL.Query().Get("severity")),
		Limit:     limit,
	})
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]any{"errorCode": "SECURITY_EVENTS_FAILED", "message": err.Error()})
		return
	}
	if !h.Runtime.isAdmin(caller) && !caller.HasGroup("auditors") {
		filtered := make([]SecurityEvent, 0, len(events))
		for _, ev := range events {
			if ev.ActorID == caller.ID {
				filtered = append(filtered, ev)
			}
		}
		events = filtered
	}
	writeJSON(w, http.StatusOK, map[string]any{"events": events})
}

func (h *Handler) probePromptInjection(w http.ResponseWriter, r *http.Request, caller Caller) {
	var body struct {
		Ontology  string `json:"ontology"`
		Mode      string `json:"mode"` // direct | indirect
		Text      string `json:"text"`
		AgentType string `json:"agentType"`
	}
	if err := json.NewDecoder(io.LimitReader(r.Body, 1<<20)).Decode(&body); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]any{"errorCode": "INVALID_JSON", "message": err.Error()})
		return
	}
	ontName := strings.TrimSpace(body.Ontology)
	if ontName == "" {
		ontName = strings.TrimSpace(r.URL.Query().Get("ontology"))
	}
	if ontName != "" {
		if writeDenied(w, caller.mayUse(ontName), "") {
			return
		}
	}
	cfg := DefaultGuardrailConfig()
	if ontName != "" && strings.TrimSpace(body.AgentType) != "" {
		if compiled, err := h.Runtime.resolveOntologyVersion(r.Context(), ontName, 0); err == nil && compiled != nil {
			if ag := compiled.AgentTypes[strings.TrimSpace(body.AgentType)]; ag != nil {
				cfg = ag.Guardrails
			}
		}
	}
	mode := strings.ToLower(strings.TrimSpace(body.Mode))
	if mode == "indirect" {
		nonce := NewUntrustedNonce()
		wrapped, det, actionTaken, tainted := ApplyIndirectGuardrail(cfg, nonce, "probe_tool", body.Text)
		writeJSON(w, http.StatusOK, map[string]any{
			"mode":          "indirect",
			"detection":     det,
			"actionTaken":   actionTaken,
			"tainted":       tainted,
			"wrappedOutput": wrapped,
			"policy":        cfg,
		})
		return
	}
	det := DetectDirectInjection(body.Text)
	action := ""
	if det.Matched {
		if strings.EqualFold(cfg.DirectInjection, "AUDIT") {
			action = SecActionAudited
		} else if !strings.EqualFold(cfg.DirectInjection, "OFF") {
			action = SecActionBlocked
		}
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"mode":        "direct",
		"detection":   det,
		"actionTaken": action,
		"policy":      cfg,
	})
}

func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}
