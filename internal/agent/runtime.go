package agent

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"slices"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"github.com/google/uuid"

	"github.com/acme/ontology/internal/auth"
	"github.com/acme/ontology/internal/authz"
	"github.com/acme/ontology/internal/compassguard"
	"github.com/acme/ontology/internal/mcp"
	"github.com/acme/ontology/internal/media"
	"github.com/acme/ontology/internal/notify"
	"github.com/acme/ontology/internal/omsclient"
	"github.com/acme/ontology/internal/platform/metrics"
	"github.com/acme/ontology/internal/spec"
	"github.com/acme/ontology/internal/tenant"
)

// OntologySource resolves the active compiled ontology for ctx.
type OntologySource interface {
	Active(ctx context.Context) (*spec.CompiledOntology, error)
}

// RuntimeConfig tunes the Agent Runtime budgets and backend URLs.
type RuntimeConfig struct {
	QueryURL          string
	ActionURL         string
	WorkbenchURL      string
	ServiceToken      string
	WorkspaceRoot     string
	MaxTurns          int
	MaxCostCNY        float64
	CompactionBudget  int64
	HTTPClient        *http.Client
	AllowDevWorkspace bool
	// RequireTemporal fails closed (503 TEMPORAL_NOT_CONFIGURED) when starting workflows without a Temporal dispatcher.
	RequireTemporal bool
	// AdminGroups may manage quotas and prompts and edit assets created by others.
	AdminGroups []string
}

// Runtime orchestrates persistent multi-turn agent sessions, parallel read-only tool batches,
// CoW Scenario staging, cross-role async approvals, subagent fan-out, and SSE event streaming.
type Runtime struct {
	Store          Store
	Quotas         QuotaStore
	Evals          EvalStore
	DomainGov      DomainGovernanceStore
	Episodic       EpisodicMemoryStore
	Workflows      WorkflowStore
	WorkflowRunner WorkflowDispatcher
	Security       SecurityEventStore
	OnlineEvals    OnlineEvalStore
	Feedback       FeedbackStore
	Traces         TraceStore
	Compass        *compassguard.Guard
	Embedder       *media.EmbedderRouter
	DiskEvalSuites []EvalSuite
	Ontologies     OntologySource
	Providers      *ProviderRouter
	Skills         *SkillRegistry
	Hooks          *HookChain
	ExternalMCP    *ExternalMCPManager
	Workspace      *DevWorkspace
	Config         RuntimeConfig

	// RequesterTokens obtains the owner's credentials for an approved request when the kept ones have expired.
	RequesterTokens *auth.RequesterTokens
	// TenantPolicy supplies live per-organization quotas (e.g. MaxDailyLLMCostCny) and suspended status.
	TenantPolicy *auth.RuntimePolicy
	// Notify, when set, emits in-app and external channel notifications for Agent & Workflow HITL approvals.
	Notify *notify.Service

	mu              sync.Mutex
	paused          map[string]Caller // see keepCaller
	cancels         map[string]context.CancelFunc
	subs            map[string]map[chan StreamEvent]struct{}
	piiVault        map[string]*PIIRedactor            // strictly in-memory per-session reversible PII tokenizers; never persisted
	workshopMetrics map[string][]ScenarioKPIMetricSpec // optional bound Workshop KPI cards (<= 4) per session
}

// NewRuntime initializes a complete Agent Runtime.
func NewRuntime(store Store, ont OntologySource, providers *ProviderRouter, cfg RuntimeConfig) *Runtime {
	if cfg.MaxTurns <= 0 {
		cfg.MaxTurns = 15
	}
	if cfg.MaxCostCNY <= 0 {
		cfg.MaxCostCNY = 20.0
	}
	if cfg.CompactionBudget <= 0 {
		cfg.CompactionBudget = DefaultCompactionTokenBudget
	}
	if providers == nil {
		providers = NewProviderRouterFromEnv()
	}
	var ws *DevWorkspace
	if cfg.AllowDevWorkspace && cfg.WorkspaceRoot != "" {
		ws, _ = NewDevWorkspace(cfg.WorkspaceRoot)
	}
	var quotas QuotaStore
	var evals EvalStore
	var domainGov DomainGovernanceStore
	var episodic EpisodicMemoryStore
	var workflows WorkflowStore
	var security SecurityEventStore
	var onlineEvals OnlineEvalStore
	var feedback FeedbackStore
	var traces TraceStore
	var compass *compassguard.Guard
	if pg, ok := store.(*PGStore); ok && pg != nil && pg.Pool != nil {
		quotas = NewPGQuotaStore(pg.Pool)
		evals = NewPGEvalStore(pg.Pool)
		domainGov = NewPGDomainGovernanceStore(pg.Pool)
		episodic = NewPGEpisodicMemoryStore(pg.Pool)
		workflows = NewPGWorkflowStore(pg.Pool)
		security = NewPGSecurityEventStore(pg.Pool)
		onlineEvals = NewPGOnlineEvalStore(pg.Pool)
		feedback = NewPGFeedbackStore(pg.Pool)
		traces = NewPGTraceStore(pg.Pool)
		compass = compassguard.New(pg.Pool)
	} else {
		quotas = NewMemoryQuotaStore()
		evals = NewMemoryEvalStore()
		domainGov = NewMemoryDomainGovernanceStore()
		episodic = NewMemoryEpisodicMemoryStore()
		workflows = NewMemoryWorkflowStore()
		security = NewMemorySecurityEventStore()
		onlineEvals = NewMemoryOnlineEvalStore()
		feedback = NewMemoryFeedbackStore()
		traces = NewMemoryTraceStore()
	}
	return &Runtime{
		Store:          store,
		Quotas:         quotas,
		Evals:          evals,
		DomainGov:      domainGov,
		Episodic:       episodic,
		Workflows:      workflows,
		Security:       security,
		OnlineEvals:    onlineEvals,
		Feedback:       feedback,
		Traces:         traces,
		Compass:        compass,
		Embedder:       media.NewEmbedderRouterFromEnv(nil),
		DiskEvalSuites: LoadEvalSuitesFromGlobs("examples/*/evals/*.yaml", "/workspace/examples/*/evals/*.yaml"),
		Ontologies:     ont,
		Providers:      providers,
		Skills:         NewSkillRegistry(".ontology/skills", "examples/*/skills"),
		Hooks:          NewDefaultHookChain(),
		Workspace:      ws,
		Config:         cfg,
		cancels:        map[string]context.CancelFunc{},
		subs:           map[string]map[chan StreamEvent]struct{}{},
		piiVault:       map[string]*PIIRedactor{},
	}
}

func (rt *Runtime) piiRedactorFor(sessionID string) *PIIRedactor {
	rt.mu.Lock()
	defer rt.mu.Unlock()
	if rt.piiVault == nil {
		rt.piiVault = map[string]*PIIRedactor{}
	}
	r := rt.piiVault[sessionID]
	if r == nil {
		r = NewPIIRedactor()
		rt.piiVault[sessionID] = r
	}
	return r
}

func (rt *Runtime) backendFor(ontology string) *mcp.Backend {
	return &mcp.Backend{
		QueryURL:  rt.Config.QueryURL,
		ActionURL: rt.Config.ActionURL,
		Ontology:  ontology,
		HTTP:      rt.Config.HTTPClient,
	}
}

// ---------- Live SSE Event Bus + Persisted Replay ----------

func (rt *Runtime) emit(ctx context.Context, sessionID, eventType string, payload map[string]any) StreamEvent {
	ev, err := rt.Store.AppendEvent(ctx, sessionID, eventType, payload)
	if err != nil {
		ev = StreamEvent{SessionID: sessionID, Type: eventType, Payload: payload, CreatedAt: time.Now().UTC()}
	}
	rt.mu.Lock()
	for ch := range rt.subs[sessionID] {
		select {
		case ch <- ev:
		default:
		}
	}
	rt.mu.Unlock()
	return ev
}

// Subscribe replays persisted events after afterEventID and streams live events until ctx is canceled.
func (rt *Runtime) Subscribe(ctx context.Context, sessionID string, afterEventID int64) (<-chan StreamEvent, error) {
	past, err := rt.Store.ListEventsAfter(ctx, sessionID, afterEventID)
	if err != nil {
		return nil, err
	}
	live := make(chan StreamEvent, 128)
	rt.mu.Lock()
	if rt.subs[sessionID] == nil {
		rt.subs[sessionID] = map[chan StreamEvent]struct{}{}
	}
	rt.subs[sessionID][live] = struct{}{}
	rt.mu.Unlock()

	out := make(chan StreamEvent, 128)
	go func() {
		defer func() {
			rt.mu.Lock()
			delete(rt.subs[sessionID], live)
			rt.mu.Unlock()
			close(out)
		}()
		var lastSent int64 = afterEventID
		for _, ev := range past {
			select {
			case out <- ev:
				if ev.EventID > lastSent {
					lastSent = ev.EventID
				}
			case <-ctx.Done():
				return
			}
		}
		for {
			select {
			case <-ctx.Done():
				return
			case ev := <-live:
				if ev.EventID > 0 && ev.EventID <= lastSent {
					continue
				}
				select {
				case out <- ev:
					if ev.EventID > lastSent {
						lastSent = ev.EventID
					}
				case <-ctx.Done():
					return
				}
			}
		}
	}()
	return out, nil
}

// ---------- Session Lifecycle ----------

// ErrAgentTypeNotFound indicates the requested versioned AgentType is not declared in the ontology.
var ErrAgentTypeNotFound = errors.New("agent type not found")

type versionedOntologySource interface {
	Get(ctx context.Context, version int64) (*spec.CompiledOntology, error)
}

func (rt *Runtime) resolveOntologyVersion(ctx context.Context, ontology string, version int64) (*spec.CompiledOntology, error) {
	if rt.Ontologies == nil {
		return nil, nil
	}
	octx := omsclient.WithOntology(ctx, ontology)
	if version > 0 {
		if vs, ok := rt.Ontologies.(versionedOntologySource); ok {
			if ont, err := vs.Get(octx, version); err == nil && ont != nil {
				return ont, nil
			}
		}
	}
	return rt.Ontologies.Active(octx)
}

func resolveEffectiveGuardrails(ont *spec.CompiledOntology, sess *Session) (*spec.AgentType, spec.AgentGuardrailConfig) {
	if ont != nil && sess != nil && sess.AgentType != "" {
		if ag := ont.AgentTypes[sess.AgentType]; ag != nil {
			return ag, ag.Guardrails
		}
	}
	return nil, DefaultGuardrailConfig()
}

func (rt *Runtime) recordSecurityEvent(ctx context.Context, ev SecurityEvent) {
	metrics.CountAgentSecurityEvent(ev.Category, ev.Severity, ev.ActionTaken)
	if rt.Security != nil {
		_ = rt.Security.RecordSecurityEvent(ctx, ev)
	}
}

type CreateSessionInput struct {
	Ontology         string
	AgentType        string
	AgentVersion     int64
	TaskID           string
	Surface          Surface
	ToolDomain       ToolDomain
	PermissionMode   PermissionMode
	Provider         string
	Model            string
	Title            string
	ActiveScenarioID string
	KPIMetrics       []ScenarioKPIMetricSpec
}

func (rt *Runtime) CreateSession(ctx context.Context, caller Caller, in CreateSessionInput) (*Session, error) {
	if in.Ontology == "" {
		in.Ontology = "enterprise_agent"
	}
	if err := caller.mayUse(in.Ontology); err != nil {
		return nil, err
	}
	if in.Surface == "" {
		in.Surface = SurfaceWebConsole
	}
	if in.ToolDomain == "" {
		in.ToolDomain = DomainBusiness
	}
	if in.ToolDomain == DomainDev && rt.Workspace == nil {
		in.ToolDomain = DomainBusiness
	}

	var pinnedAgentType string
	var pinnedVersion int64
	var agSpec *spec.AgentType
	if name := strings.TrimSpace(in.AgentType); name != "" {
		ont, err := rt.resolveOntologyVersion(ctx, in.Ontology, in.AgentVersion)
		if err != nil || ont == nil {
			return nil, fmt.Errorf("%w: ontology %q unavailable", ErrAgentTypeNotFound, in.Ontology)
		}
		ag := ont.AgentTypes[name]
		if ag == nil {
			return nil, fmt.Errorf("%w: %q in ontology %q", ErrAgentTypeNotFound, name, in.Ontology)
		}
		agSpec = ag
		pinnedAgentType = ag.APIName
		pinnedVersion = ont.Version
		if pinnedVersion <= 0 {
			pinnedVersion = 1
		}
		if in.PermissionMode == "" && ag.PermissionMode != "" {
			in.PermissionMode = PermissionMode(ag.PermissionMode)
		}
		if ag.Model != nil {
			if in.Provider == "" && ag.Model.Provider != "" {
				in.Provider = ag.Model.Provider
			}
			if in.Model == "" && ag.Model.Name != "" {
				in.Model = ag.Model.Name
			}
		}
	}

	if in.PermissionMode == "" {
		in.PermissionMode = ModeDefault
	}
	prov, model := rt.Providers.Select(in.Provider, in.Model)
	title := strings.TrimSpace(in.Title)
	if title == "" {
		if agSpec != nil {
			title = fmt.Sprintf("%s (v%d)", agSpec.DisplayName, pinnedVersion)
		} else if in.TaskID != "" {
			title = fmt.Sprintf("任务 %s 智能助手", in.TaskID)
		} else {
			title = fmt.Sprintf("%s Agent 会话", in.Ontology)
		}
	}
	if caller.OrgID != "" {
		ctx = tenant.WithOrg(ctx, caller.OrgID)
	}
	canary := ""
	guardrails := DefaultGuardrailConfig()
	if agSpec != nil {
		guardrails = agSpec.Guardrails
	}
	if guardrails.CanaryProtection {
		canary = NewCanaryToken()
	}
	sess := &Session{
		OrgID:            tenant.OrgFrom(ctx),
		SessionID:        "ags-" + strings.ReplaceAll(uuid.NewString(), "-", "")[:12],
		Ontology:         in.Ontology,
		AgentType:        pinnedAgentType,
		AgentVersion:     pinnedVersion,
		CanaryToken:      canary,
		TaskID:           in.TaskID,
		ActorID:          caller.ID,
		ActorGroups:      caller.Groups,
		Surface:          in.Surface,
		ToolDomain:       in.ToolDomain,
		PermissionMode:   in.PermissionMode,
		ProviderName:     prov.Name(),
		ModelName:        model,
		ActiveScenarioID: strings.TrimSpace(in.ActiveScenarioID),
		ActivePurpose:    strings.TrimSpace(caller.Purpose),
		Status:           SessionIdle,
		Title:            title,
	}
	if err := rt.Store.CreateSession(ctx, sess); err != nil {
		return nil, err
	}
	if len(in.KPIMetrics) > 0 {
		rt.setSessionKPIMetrics(sess.SessionID, in.KPIMetrics)
	}
	rt.emit(ctx, sess.SessionID, "session.created", map[string]any{
		"sessionId": sess.SessionID, "ontology": sess.Ontology,
		"agentType": sess.AgentType, "agentVersion": sess.AgentVersion,
		"taskId": sess.TaskID, "permissionMode": sess.PermissionMode,
		"provider": sess.ProviderName, "model": sess.ModelName,
	})
	return sess, nil
}

// SendMessage appends a user prompt and runs the agentic loop (either synchronously or asynchronously).
func (rt *Runtime) SendMessage(ctx context.Context, caller Caller, sessionID, text string, modeOverride PermissionMode, providerOverride, modelOverride string, async bool) (*Session, error) {
	if caller.OrgID != "" {
		ctx = tenant.WithOrg(ctx, caller.OrgID)
	}
	sess, err := rt.Store.GetSession(ctx, sessionID)
	if err != nil {
		return nil, err
	}
	if strings.TrimSpace(caller.Purpose) == "" && strings.TrimSpace(sess.ActivePurpose) != "" {
		caller.Purpose = strings.TrimSpace(sess.ActivePurpose)
	} else if strings.TrimSpace(caller.Purpose) != "" && sess.ActivePurpose != strings.TrimSpace(caller.Purpose) {
		sess.ActivePurpose = strings.TrimSpace(caller.Purpose)
		_ = rt.Store.UpdateSession(ctx, sess)
	}
	if err := rt.ownSession(caller, sess); err != nil {
		return nil, err
	}
	if modeOverride != "" {
		sess.PermissionMode = modeOverride
	}
	if providerOverride != "" || modelOverride != "" {
		prov, model := rt.Providers.Select(providerOverride, modelOverride)
		sess.ProviderName = prov.Name()
		sess.ModelName = model
	}

	waiting, err := rt.waitingApprovals(ctx, sess)
	if err != nil {
		return nil, err
	}
	for _, app := range waiting { // approved while the owner's credentials had expired
		rt.recordOutcome(ctx, sess, app, rt.carryOut(ctx, sess, app, caller))
	}

	// Layer 1: Direct Prompt Injection Guard before appending or invoking LLM.
	ontForGuard, _ := rt.resolveOntologyVersion(ctx, sess.Ontology, sess.AgentVersion)
	_, guardCfg := resolveEffectiveGuardrails(ontForGuard, sess)
	if mode := strings.ToUpper(strings.TrimSpace(guardCfg.DirectInjection)); mode != "OFF" {
		if det := DetectDirectInjection(text); det.Matched {
			actionTaken := SecActionAudited
			if mode == "" || mode == "BLOCK" {
				actionTaken = SecActionBlocked
			}
			rt.recordSecurityEvent(ctx, SecurityEvent{
				OrgID:           tenant.OrgFrom(ctx),
				Ontology:        sess.Ontology,
				SessionID:       sess.SessionID,
				AgentType:       sess.AgentType,
				ActorID:         caller.ID,
				Category:        SecCatDirectInjection,
				Severity:        det.Severity,
				ActionTaken:     actionTaken,
				DetectorRule:    det.Rule,
				ExcerptRedacted: det.Excerpt,
				Details:         map[string]any{"decodedBase64": det.Decoded, "policyMode": mode},
			})
			if actionTaken == SecActionBlocked {
				rt.emit(ctx, sess.SessionID, "security.blocked", map[string]any{
					"category": SecCatDirectInjection, "rule": det.Rule, "severity": det.Severity,
				})
				return sess, &PromptInjectionBlockedError{Rule: det.Rule, Severity: det.Severity, Excerpt: det.Excerpt}
			}
		}
	}

	if err := rt.closeOpenQuestions(ctx, sess); err != nil {
		return nil, err
	}
	userMsg := &Message{
		SessionID: sess.SessionID,
		Role:      "user",
		Content:   []ContentBlock{{Type: "text", Text: text}},
	}
	if err := rt.Store.AppendMessage(ctx, userMsg); err != nil {
		return nil, err
	}
	rt.emit(ctx, sess.SessionID, "message.user", map[string]any{
		"messageId": userMsg.MessageID, "seq": userMsg.Seq, "text": text,
	})

	runCtx, cancel := context.WithCancel(tenant.WithOrg(context.Background(), tenant.OrgFrom(ctx)))
	if !async {
		runCtx, cancel = context.WithCancel(ctx)
	}
	rt.mu.Lock()
	if prev := rt.cancels[sess.SessionID]; prev != nil {
		prev() // Steering / abort previous in-flight run before starting new prompt
	}
	rt.cancels[sess.SessionID] = cancel
	rt.mu.Unlock()

	if async {
		go func() {
			defer cancel()
			_ = rt.runLoop(runCtx, sess, caller)
		}()
		return sess, nil
	}
	defer cancel()
	err = rt.runLoop(runCtx, sess, caller)
	updated, _ := rt.Store.GetSession(ctx, sess.SessionID)
	if updated != nil {
		return updated, err
	}
	return sess, err
}

// AbortSession cancels any running turn for sessionID.
func (rt *Runtime) AbortSession(ctx context.Context, sessionID string) error {
	rt.mu.Lock()
	cancel := rt.cancels[sessionID]
	delete(rt.cancels, sessionID)
	delete(rt.paused, sessionID)
	delete(rt.piiVault, sessionID)
	rt.mu.Unlock()
	if cancel != nil {
		cancel()
	}
	sess, err := rt.Store.GetSession(ctx, sessionID)
	if err != nil {
		return err
	}
	sess.Status = SessionAborted
	_ = rt.Store.UpdateSession(ctx, sess)
	rt.emit(ctx, sessionID, "session.aborted", map[string]any{"sessionId": sessionID})
	return nil
}

// CompactSession triggers an explicit /compact summary boundary.
func (rt *Runtime) CompactSession(ctx context.Context, sessionID, reason string) (*Message, error) {
	sess, err := rt.Store.GetSession(ctx, sessionID)
	if err != nil {
		return nil, err
	}
	msgs, err := rt.Store.ListMessages(ctx, sessionID)
	if err != nil {
		return nil, err
	}
	if reason == "" {
		reason = "manual /compact"
	}
	cp, err := CompactHistory(ctx, rt.Store, sess, msgs, reason)
	if err != nil {
		return nil, err
	}
	rt.emit(ctx, sessionID, "session.compacted", map[string]any{
		"messageId": cp.MessageID, "seq": cp.Seq, "reason": reason,
	})
	return cp, nil
}

// ---------- Core Agentic Loop ----------

func (rt *Runtime) runLoop(ctx context.Context, sess *Session, caller Caller) error {
	sess.Status = SessionRunning
	_ = rt.Store.UpdateSession(ctx, sess)

	ont, err := rt.resolveOntologyVersion(ctx, sess.Ontology, sess.AgentVersion)
	if err != nil {
		sess.Status = SessionFailed
		_ = rt.Store.UpdateSession(ctx, sess)
		rt.emit(ctx, sess.SessionID, "session.error", map[string]any{"error": "ontology unavailable: " + err.Error()})
		return err
	}

	// Determine task data classification (D01/T18) when anchored to a task in enterprise_agent.
	agentSpec, guardCfg := resolveEffectiveGuardrails(ont, sess)
	maxTurns := rt.Config.MaxTurns
	maxCost := rt.Config.MaxCostCNY
	if sess.MaxTurnsOverride > 0 && sess.MaxTurnsOverride < maxTurns {
		maxTurns = sess.MaxTurnsOverride
	}
	if sess.MaxCostCNYOverride > 0 && sess.MaxCostCNYOverride < maxCost {
		maxCost = sess.MaxCostCNYOverride
	}
	if agentSpec != nil {
		if agentSpec.Budgets.MaxTurns > 0 && agentSpec.Budgets.MaxTurns < maxTurns {
			maxTurns = agentSpec.Budgets.MaxTurns
		}
		if agentSpec.Budgets.MaxCostCNY > 0 && agentSpec.Budgets.MaxCostCNY < maxCost {
			maxCost = agentSpec.Budgets.MaxCostCNY
		}
		// Resolve promptVersionRef from DomainGov when configured and inline systemPrompt is empty.
		if agentSpec.PromptVersionRef != "" && rt.DomainGov != nil {
			if pvs, err := rt.DomainGov.ListPromptVersions(ctx, sess.Ontology, agentSpec.PromptVersionRef); err == nil {
				for _, pv := range pvs {
					if pv.IsActive && strings.TrimSpace(pv.SystemPrompt) != "" {
						cp := *agentSpec
						cp.SystemPrompt = pv.SystemPrompt
						agentSpec = &cp
						break
					}
				}
			}
		}
	}
	dataLevel := rt.resolveDataLevel(ctx, sess, caller)
	tools := rt.BuildToolsForSession(ont, sess)
	toolMap := make(map[string]ToolDef, len(tools))
	for _, t := range tools {
		toolMap[t.Name] = t
	}
	skills := MergeOntologySkills(ont, sess, rt.Skills)
	memories, _ := rt.Store.ListMemory(ctx, caller.ID, sess.Ontology)
	if rt.Episodic != nil {
		if epList, eerr := rt.Episodic.ListEpisodicMemories(ctx, EpisodicMemoryFilter{
			Ontology:       sess.Ontology,
			UserID:         caller.ID,
			CallerMarkings: caller.Markings,
			Limit:          12,
		}); eerr == nil && len(epList) > 0 {
			for _, em := range epList {
				// Monotonically union recalled episodic memory markings into the active session.
				if len(em.Markings) > 0 {
					sess.Markings = authz.UnionMarkings(sess.Markings, em.Markings)
				}
				memories = append(memories, MemoryEntry{
					UserID:   caller.ID,
					Ontology: sess.Ontology,
					Scope:    em.Scope,
					Key:      "episodic/" + em.ID,
					Content:  "[" + em.Scope + "] " + em.Summary + ": " + em.Content,
				})
			}
		}
	}

	turns, _ := rt.Store.ListTurns(ctx, sess.SessionID)
	turnNum := len(turns)
	lastToolSig := ""
	repeatCount := 0
	traceStart := time.Now()
	var traceSpans []ExecutionSpan
	var traceInTok, traceOutTok int64
	var traceCost float64
	traceModel := sess.ModelName
	tracePromptVer := ""
	if agentSpec != nil {
		tracePromptVer = agentSpec.PromptVersionRef
	}
	var traceUserPrompt string
	if initialMsgs, merr := rt.Store.ListMessages(ctx, sess.SessionID); merr == nil {
		for i := len(initialMsgs) - 1; i >= 0; i-- {
			if initialMsgs[i].Role == "user" && len(initialMsgs[i].Content) > 0 {
				traceUserPrompt = initialMsgs[i].Content[0].Text
				break
			}
		}
	}
	flushAgentTrace := func(status, answer, errMsg string, extraOut ...map[string]any) {
		mode := ProviderModeLive
		if strings.EqualFold(sess.ProviderName, "planner") || strings.EqualFold(sess.ProviderName, "replay") {
			mode = ProviderModeReplay
		}
		outJSON := map[string]any{"answer": answer, "status": status}
		for _, m := range extraOut {
			for k, v := range m {
				outJSON[k] = v
			}
		}
		rt.recordExecutionTrace(ctx, ExecutionTrace{
			OrgID:           tenant.OrgFrom(ctx),
			Ontology:        sess.Ontology,
			Kind:            TraceKindAgentTurn,
			SessionID:       sess.SessionID,
			AgentType:       sess.AgentType,
			PromptVersion:   tracePromptVer,
			ProviderMode:    mode,
			Model:           traceModel,
			ActorID:         caller.ID,
			Markings:        sess.Markings,
			InputJSON:       map[string]any{"prompt": traceUserPrompt, "permissionMode": sess.PermissionMode, "taskId": sess.TaskID},
			OutputJSON:      outJSON,
			Status:          status,
			ErrorMessage:    errMsg,
			TotalDurationMS: max64(1, time.Since(traceStart).Milliseconds()),
			InputTokens:     traceInTok,
			OutputTokens:    traceOutTok,
			CostCNY:         traceCost,
		}, traceSpans)
	}

	allowedCitations := NewAllowedCitationSet()
	if histMsgs, herr := rt.Store.ListMessages(ctx, sess.SessionID); herr == nil {
		for _, hm := range histMsgs {
			for _, blk := range hm.Content {
				if blk.Type == "tool_result" && !blk.IsError {
					allowedCitations.IngestToolOutput(blk.ToolName, blk.ToolInput, blk.ToolOutput)
					allowedCitations.AddMediaPayloads(blk.ToolMedia)
				}
			}
		}
	}

	ephemeralToolMedia := map[string][]MediaPayload{}
	var taintMu sync.Mutex

	for step := 0; step < maxTurns; step++ {
		if ctx.Err() != nil {
			sess.Status = SessionAborted
			_ = rt.Store.UpdateSession(ctx, sess)
			return ctx.Err()
		}
		if rt.TenantPolicy != nil {
			orgID := tenant.OrgFrom(ctx)
			if q, ok := rt.TenantPolicy.QuotaForOrg(orgID); ok && q.MaxDailyLLMCostCny > 0 {
				if qerr := rt.TenantPolicy.CheckQuotaDimension(orgID, "daily_llm_cost_cny", sess.TotalCostCNY, 0, q.MaxDailyLLMCostCny); qerr != nil {
					sess.Status = SessionFailed
					_ = rt.Store.UpdateSession(ctx, sess)
					rt.emit(ctx, sess.SessionID, "quota.exceeded", map[string]any{"error": qerr.Error()})
					return qerr
				}
			}
		}
		if rt.Quotas != nil {
			if pgq, ok := rt.Quotas.(*PGQuotaStore); ok {
				if ferr := pgq.CheckFinOpsBudget(ctx, sess.Ontology, sess.AgentType); ferr != nil {
					metrics.CountAgentQuotaRejection("finops_budget")
					sess.Status = SessionFailed
					_ = rt.Store.UpdateSession(ctx, sess)
					rt.emit(ctx, sess.SessionID, "quota.exceeded", map[string]any{"error": ferr.Error()})
					return ferr
				}
			}
			if qerr := rt.Quotas.CheckQuota(ctx, caller.ID, sess.Ontology, ""); qerr != nil {
				scope := "session"
				var qe *QuotaExceededError
				if errors.As(qerr, &qe) && qe.ScopeKind != "" {
					scope = string(qe.ScopeKind)
				}
				metrics.CountAgentQuotaRejection(scope)
				sess.Status = SessionFailed
				_ = rt.Store.UpdateSession(ctx, sess)
				rt.emit(ctx, sess.SessionID, "quota.exceeded", map[string]any{"error": qerr.Error()})
				return qerr
			}
		}
		if sess.TotalCostCNY >= maxCost {
			sess.Status = SessionCompleted
			_ = rt.Store.UpdateSession(ctx, sess)
			rt.emit(ctx, sess.SessionID, "budget.reached", map[string]any{"costCny": sess.TotalCostCNY, "maxCostCny": maxCost})
			return nil
		}

		msgs, err := rt.Store.ListMessages(ctx, sess.SessionID)
		if err != nil {
			return err
		}
		if len(ephemeralToolMedia) > 0 {
			hydrated := make([]Message, len(msgs))
			for i := range msgs {
				cm := msgs[i]
				if len(msgs[i].Content) > 0 {
					cm.Content = make([]ContentBlock, len(msgs[i].Content))
					copy(cm.Content, msgs[i].Content)
					for j := range cm.Content {
						if cm.Content[j].Type == "tool_result" {
							if items, ok := ephemeralToolMedia[cm.Content[j].ToolUseID]; ok && len(items) > 0 {
								cm.Content[j].ToolMedia = items
							}
						}
					}
				}
				hydrated[i] = cm
			}
			msgs = hydrated
		}
		// Auto-compaction at 80% token window.
		if EstimateTokens(msgs) > (rt.Config.CompactionBudget*80)/100 {
			if cp, cerr := CompactHistory(ctx, rt.Store, sess, msgs, "auto 80% context window"); cerr == nil {
				rt.emit(ctx, sess.SessionID, "session.compacted", map[string]any{"messageId": cp.MessageID, "reason": "auto"})
				msgs, _ = rt.Store.ListMessages(ctx, sess.SessionID)
			}
		}

		prov, model := rt.Providers.Select(sess.ProviderName, sess.ModelName)
		degradedReason := ""
		// PreModelCall Hook (enforces D01/T18 L3/L4 cloud-egress block).
		if rt.Hooks != nil {
			hdec := rt.Hooks.Run(ctx, HookInput{
				Phase: HookPreModelCall, Session: sess, Caller: caller,
				DataLevel: dataLevel, ProviderIsCloud: prov.IsCloud(),
			})
			if !hdec.Allow {
				degradedReason = hdec.BlockReason
				prov = rt.Providers.Planner
				model = prov.DefaultModel()
				rt.emit(ctx, sess.SessionID, "hook.notice", map[string]any{"phase": HookPreModelCall, "message": degradedReason})
			}
		}

		turnNum++
		turn := &Turn{
			TurnID:     "trn-" + strings.ReplaceAll(uuid.NewString(), "-", "")[:10],
			SessionID:  sess.SessionID,
			TurnNumber: turnNum,
			Status:     "RUNNING",
			Provider:   prov.Name(),
			Model:      model,
			StartedAt:  time.Now().UTC(),
		}
		_ = rt.Store.CreateTurn(ctx, turn)
		rt.emit(ctx, sess.SessionID, "turn.started", map[string]any{
			"turnId": turn.TurnID, "turnNumber": turn.TurnNumber, "provider": prov.Name(), "model": model,
		})

		untrustedNonce := NewUntrustedNonce()
		promptRenderStart := time.Now()
		sysBlocks := BuildSystemBlocksWithGuardrails(ont, sess, caller, skills, memories, rt.Config.WorkspaceRoot, agentSpec, untrustedNonce)
		traceSpans = append(traceSpans, ExecutionSpan{
			SpanKind:   SpanKindPromptRender,
			Name:       fmt.Sprintf("turn_%d_prompt_render", turn.TurnNumber),
			InputJSON:  map[string]any{"agentType": sess.AgentType, "messageCount": len(msgs), "toolCount": len(tools), "skillCount": len(skills)},
			OutputJSON: map[string]any{"systemBlockCount": len(sysBlocks), "promptVersionRef": tracePromptVer},
			DurationMS: max64(1, time.Since(promptRenderStart).Milliseconds()),
			Status:     "SUCCEEDED",
		})
		llmMaxTokens := int64(4096)
		var agentFallbacks []spec.AgentModelFallback
		var llmTemp *float64
		if agentSpec != nil && agentSpec.Model != nil {
			if agentSpec.Model.MaxTokens > 0 {
				llmMaxTokens = int64(agentSpec.Model.MaxTokens)
			}
			agentFallbacks = agentSpec.Model.Fallbacks
			llmTemp = agentSpec.Model.Temperature
		}
		provReq := ProviderRequest{
			SystemBlocks:   sysBlocks,
			Messages:       EffectiveHistory(msgs),
			Tools:          tools,
			Model:          model,
			MaxTokens:      llmMaxTokens,
			Thinking:       prov.Name() == "anthropic",
			Temperature:    llmTemp,
			Ontology:       sess.Ontology,
			TaskID:         sess.TaskID,
			PermissionMode: sess.PermissionMode,
			ActiveScenario: sess.ActiveScenarioID,
			DataLevel:      dataLevel,
			DegradedReason: degradedReason,
		}

		// External LLM Reversible PII Tokenization Gateway (in-memory only; never persists plaintext map).
		var activeRedactor *PIIRedactor
		var streamRestorer *StreamingPIIRestorer
		if shouldRedact, redactMode := ShouldRedactExternalLLM(prov); shouldRedact {
			activeRedactor = rt.piiRedactorFor(sess.SessionID)
			var piiSummary PIIRedactionSummary
			provReq, piiSummary = activeRedactor.RedactProviderRequest(provReq, ont, redactMode)
			if piiSummary.TotalReplaced > 0 {
				streamRestorer = NewStreamingPIIRestorer(activeRedactor)
				rt.recordSecurityEvent(ctx, SecurityEvent{
					OrgID:           tenant.OrgFrom(ctx),
					Ontology:        sess.Ontology,
					SessionID:       sess.SessionID,
					AgentType:       sess.AgentType,
					ActorID:         caller.ID,
					Category:        SecCatPIIRedacted,
					Severity:        SecSeverityMedium,
					ActionTaken:     SecActionSanitized,
					DetectorRule:    "external_llm_pii_tokenizer",
					ExcerptRedacted: fmt.Sprintf("tokenized %d PII/sensitive values before external LLM egress", piiSummary.TotalReplaced),
					Details: map[string]any{
						"totalReplaced": piiSummary.TotalReplaced,
						"byCategory":    piiSummary.ByCategory,
						"mode":          piiSummary.Mode,
						"provider":      prov.Name(),
						"model":         model,
					},
				})
				rt.emit(ctx, sess.SessionID, "security.pii_redacted", map[string]any{
					"turnId":        turn.TurnID,
					"totalReplaced": piiSummary.TotalReplaced,
					"byCategory":    piiSummary.ByCategory,
					"mode":          piiSummary.Mode,
				})
			}
		}

		llmStart := time.Now()
		resp, err := rt.Providers.StreamWithFailover(ctx, prov, model, agentFallbacks, provReq, func(d ProviderDelta) {
			switch d.Kind {
			case "thinking":
				txt := d.Text
				if activeRedactor != nil {
					txt = activeRedactor.RestoreText(txt)
				}
				rt.emit(ctx, sess.SessionID, "thinking.delta", map[string]any{"turnId": turn.TurnID, "delta": txt})
			case "text":
				txt := d.Text
				if streamRestorer != nil {
					txt = streamRestorer.Feed(txt)
				}
				if txt != "" {
					rt.emit(ctx, sess.SessionID, "text.delta", map[string]any{"turnId": turn.TurnID, "delta": txt})
				}
			case "tool_use_start":
				rt.emit(ctx, sess.SessionID, "tool.proposed", map[string]any{"turnId": turn.TurnID, "callId": d.ToolUseID, "toolName": d.ToolName})
			}
		}, func(fromP, fromM, toP, toM, reason string) {
			rt.emit(ctx, sess.SessionID, "model.failover", map[string]any{
				"turnId":       turn.TurnID,
				"fromProvider": fromP,
				"fromModel":    fromM,
				"toProvider":   toP,
				"toModel":      toM,
				"reason":       reason,
			})
		})
		if streamRestorer != nil {
			if tail := streamRestorer.Flush(); tail != "" {
				rt.emit(ctx, sess.SessionID, "text.delta", map[string]any{"turnId": turn.TurnID, "delta": tail})
			}
		}
		if err == nil && resp != nil {
			if activeRedactor != nil {
				resp.Blocks = activeRedactor.RestoreBlocks(resp.Blocks)
			}
			if resp.Provider != "" {
				turn.Provider = resp.Provider
			}
			if resp.Model != "" {
				turn.Model = resp.Model
			}
		}
		llmMode := ProviderModeLive
		if !prov.IsCloud() && prov.Name() == "planner" {
			llmMode = "planner"
		}
		metrics.ObserveAgentLLM(turn.Provider, llmMode, err, time.Since(llmStart))
		if err != nil {
			traceSpans = append(traceSpans, ExecutionSpan{
				SpanKind:     SpanKindLLMCall,
				Name:         fmt.Sprintf("%s/%s", turn.Provider, turn.Model),
				InputJSON:    map[string]any{"turnNumber": turn.TurnNumber, "messageCount": len(provReq.Messages)},
				DurationMS:   max64(1, time.Since(llmStart).Milliseconds()),
				Status:       "FAILED",
				ErrorMessage: err.Error(),
			})
			flushAgentTrace("FAILED", "", err.Error())
			now := time.Now().UTC()
			turn.Status = "FAILED"
			turn.ErrorMessage = err.Error()
			turn.FinishedAt = &now
			_ = rt.Store.UpdateTurn(ctx, turn)
			sess.Status = SessionFailed
			_ = rt.Store.UpdateSession(ctx, sess)
			rt.emit(ctx, sess.SessionID, "session.error", map[string]any{"turnId": turn.TurnID, "error": err.Error()})
			return err
		}
		traceModel = turn.Model
		traceInTok += resp.Usage.InputTokens
		traceOutTok += resp.Usage.OutputTokens
		traceCost += resp.Usage.CostCNY
		traceSpans = append(traceSpans, ExecutionSpan{
			SpanKind:     SpanKindLLMCall,
			Name:         fmt.Sprintf("%s/%s", turn.Provider, turn.Model),
			InputJSON:    map[string]any{"turnNumber": turn.TurnNumber, "model": turn.Model},
			OutputJSON:   map[string]any{"text": lastAssistantText([]Message{{Content: resp.Blocks}}), "blockCount": len(resp.Blocks)},
			MetadataJSON: map[string]any{"provider": turn.Provider, "failoverFrom": resp.FailoverFrom},
			DurationMS:   max64(1, time.Since(llmStart).Milliseconds()),
			InputTokens:  resp.Usage.InputTokens,
			OutputTokens: resp.Usage.OutputTokens,
			CostCNY:      resp.Usage.CostCNY,
			Status:       "SUCCEEDED",
		})

		// Record token/cost usage & append assistant message.
		turn.InputTokens = resp.Usage.InputTokens
		turn.OutputTokens = resp.Usage.OutputTokens
		turn.CacheReadTokens = resp.Usage.CacheReadTokens
		turn.CostCNY = resp.Usage.CostCNY
		sess.TotalInputTokens += resp.Usage.InputTokens
		sess.TotalOutputTokens += resp.Usage.OutputTokens
		sess.TotalCacheReadTokens += resp.Usage.CacheReadTokens
		sess.TotalCostCNY += resp.Usage.CostCNY
		if rt.Quotas != nil {
			_ = rt.Quotas.RecordUsage(ctx, UsageRecord{
				OrgID:           tenant.OrgFrom(ctx),
				ActorID:         caller.ID,
				Ontology:        sess.Ontology,
				SourceKind:      UsageSourceSession,
				SessionID:       sess.SessionID,
				Provider:        prov.Name(),
				Model:           model,
				ProviderMode:    "live",
				InputTokens:     resp.Usage.InputTokens,
				OutputTokens:    resp.Usage.OutputTokens,
				CacheReadTokens: resp.Usage.CacheReadTokens,
				CostCNY:         resp.Usage.CostCNY,
				LatencyMS:       int(time.Since(turn.StartedAt).Milliseconds()),
			})
		}

		// Layer 4: Output & Tool-Argument Canary / System Prompt Leak Guard.
		customSysPrompt := ""
		if agentSpec != nil {
			customSysPrompt = agentSpec.SystemPrompt
		}
		insp := InspectModelOutput(guardCfg, sess.CanaryToken, customSysPrompt, resp.Blocks)
		if insp.CanaryLeaked {
			traceSpans = append(traceSpans, ExecutionSpan{
				SpanKind:   SpanKindGuardrail,
				Name:       "canary_exfiltration_guard",
				OutputJSON: map[string]any{"blockedToolCalls": insp.BlockedToolCalls},
				DurationMS: 1,
				Status:     "BLOCKED",
			})
			resp.Blocks = insp.SanitizedBlocks
			rt.recordSecurityEvent(ctx, SecurityEvent{
				OrgID:           tenant.OrgFrom(ctx),
				Ontology:        sess.Ontology,
				SessionID:       sess.SessionID,
				AgentType:       sess.AgentType,
				ActorID:         caller.ID,
				Category:        SecCatCanaryExfiltration,
				Severity:        SecSeverityCritical,
				ActionTaken:     SecActionBlocked,
				DetectorRule:    "canary_sentinel_match",
				ExcerptRedacted: insp.LeakExcerpt,
				Details:         map[string]any{"blockedToolCalls": insp.BlockedToolCalls},
			})
			rt.emit(ctx, sess.SessionID, "security.alert", map[string]any{
				"category": SecCatCanaryExfiltration, "blockedToolCalls": insp.BlockedToolCalls,
			})
		}
		if insp.PromptLeaked {
			resp.Blocks = insp.SanitizedBlocks
			rt.recordSecurityEvent(ctx, SecurityEvent{
				OrgID:           tenant.OrgFrom(ctx),
				Ontology:        sess.Ontology,
				SessionID:       sess.SessionID,
				AgentType:       sess.AgentType,
				ActorID:         caller.ID,
				Category:        SecCatSystemPromptLeak,
				Severity:        SecSeverityHigh,
				ActionTaken:     SecActionSanitized,
				DetectorRule:    "system_prompt_verbatim_leak",
				ExcerptRedacted: insp.LeakExcerpt,
			})
		}

		// Extract tool_use blocks.
		var toolCalls []ContentBlock
		for _, blk := range resp.Blocks {
			if blk.Type == "tool_use" {
				toolCalls = append(toolCalls, blk)
			}
		}

		// If no tool calls, verify grounded citations against turn AllowedCitationSet and complete turn.
		if len(toolCalls) == 0 {
			finalAns := lastAssistantText([]Message{{Content: resp.Blocks}})
			_, _, citReport, blockedErr := VerifyAndApplyCitationPolicy(guardCfg.CitationPolicy, finalAns, nil, allowedCitations)
			citStatus := "SUCCEEDED"
			if blockedErr != nil {
				citStatus = "BLOCKED"
			}
			traceSpans = append(traceSpans, ExecutionSpan{
				SpanKind: SpanKindGuardrail,
				Name:     "citation_verification",
				OutputJSON: map[string]any{
					"policy":          citReport.Policy,
					"totalCount":      citReport.TotalCount,
					"verifiedCount":   len(citReport.Verified),
					"unverifiedCount": len(citReport.Unverified),
					"verifiedRatio":   citReport.VerifiedRatio,
					"strippedCount":   citReport.StrippedCount,
				},
				DurationMS: 1,
				Status:     citStatus,
			})
			if len(citReport.Unverified) > 0 {
				actionTaken := SecActionAudited
				severity := SecSeverityMedium
				switch citReport.Policy {
				case spec.CitationPolicyStripUnverified:
					actionTaken = SecActionStripped
					severity = SecSeverityHigh
				case spec.CitationPolicyBlockOnUnverified:
					actionTaken = SecActionBlocked
					severity = SecSeverityHigh
				}
				rt.recordSecurityEvent(ctx, SecurityEvent{
					OrgID:           tenant.OrgFrom(ctx),
					Ontology:        sess.Ontology,
					SessionID:       sess.SessionID,
					AgentType:       sess.AgentType,
					ActorID:         caller.ID,
					Category:        SecCatUnverifiedCitation,
					Severity:        severity,
					ActionTaken:     actionTaken,
					DetectorRule:    "grounded_citation_verifier",
					ExcerptRedacted: fmt.Sprintf("%d unverified citation(s) under %s", len(citReport.Unverified), citReport.Policy),
					Details:         map[string]any{"citationVerification": citReport},
				})
				rt.emit(ctx, sess.SessionID, "security.alert", map[string]any{
					"category":             SecCatUnverifiedCitation,
					"policy":               citReport.Policy,
					"unverifiedCount":      len(citReport.Unverified),
					"citationVerification": citReport,
				})
			}
			if blockedErr != nil {
				flushAgentTrace("BLOCKED", "", blockedErr.Error(), map[string]any{"citationVerification": citReport})
				now := time.Now().UTC()
				turn.Status = "FAILED"
				turn.ErrorMessage = blockedErr.Error()
				turn.FinishedAt = &now
				_ = rt.Store.UpdateTurn(ctx, turn)
				sess.Status = SessionFailed
				_ = rt.Store.UpdateSession(ctx, sess)
				rt.emit(ctx, sess.SessionID, "session.error", map[string]any{
					"turnId":               turn.TurnID,
					"errorCode":            "UNVERIFIED_CITATIONS_BLOCKED",
					"error":                blockedErr.Error(),
					"citationVerification": citReport,
				})
				return blockedErr
			}
			if citReport.StrippedCount > 0 {
				for i := range resp.Blocks {
					if resp.Blocks[i].Type == "text" && resp.Blocks[i].Text != "" {
						cleaned, _, _, _ := VerifyAndApplyCitationPolicy(spec.CitationPolicyStripUnverified, resp.Blocks[i].Text, nil, allowedCitations)
						resp.Blocks[i].Text = cleaned
					}
				}
			}
			attached := false
			for i := range resp.Blocks {
				if resp.Blocks[i].Type == "text" {
					cp := citReport
					resp.Blocks[i].CitationVerification = &cp
					attached = true
					break
				}
			}
			if !attached {
				cp := citReport
				resp.Blocks = append(resp.Blocks, ContentBlock{Type: "citation_verification", CitationVerification: &cp})
			}
			asstMsg := &Message{
				SessionID:            sess.SessionID,
				TurnID:               turn.TurnID,
				Role:                 "assistant",
				Content:              resp.Blocks,
				CitationVerification: &citReport,
			}
			_ = rt.Store.AppendMessage(ctx, asstMsg)

			finalAns = lastAssistantText([]Message{*asstMsg})
			flushAgentTrace("SUCCEEDED", finalAns, "", map[string]any{"citationVerification": citReport})
			now := time.Now().UTC()
			turn.Status = "COMPLETED"
			turn.FinishedAt = &now
			_ = rt.Store.UpdateTurn(ctx, turn)
			sess.Status = SessionCompleted
			_ = rt.Store.UpdateSession(ctx, sess)
			rt.emit(ctx, sess.SessionID, "turn.completed", map[string]any{
				"turnId": turn.TurnID, "provider": turn.Provider, "model": turn.Model,
				"failoverFrom": resp.FailoverFrom, "failoverReason": resp.FailoverReason,
				"usage": resp.Usage, "totalCostCny": sess.TotalCostCNY,
				"citationVerification": citReport,
			})
			rt.emit(ctx, sess.SessionID, "session.completed", map[string]any{
				"sessionId": sess.SessionID, "status": sess.Status,
			})
			if sess.AgentType != "" {
				var lastUser string
				for i := len(msgs) - 1; i >= 0; i-- {
					if msgs[i].Role == "user" && len(msgs[i].Content) > 0 {
						lastUser = msgs[i].Content[0].Text
						break
					}
				}
				rt.MaybeScheduleOnlineEval(ctx, caller, OnlineEvalSample{
					Ontology:      sess.Ontology,
					TargetKind:    "AGENT_TYPE",
					TargetName:    sess.AgentType,
					SourceID:      sess.SessionID,
					InputPayload:  map[string]any{"prompt": lastUser},
					OutputPayload: map[string]any{"answer": lastAssistantText([]Message{*asstMsg})},
				})
			}
			return nil
		}

		asstMsg := &Message{
			SessionID: sess.SessionID,
			TurnID:    turn.TurnID,
			Role:      "assistant",
			Content:   resp.Blocks,
		}
		_ = rt.Store.AppendMessage(ctx, asstMsg)

		// Doom-loop guard: detect 3 consecutive identical tool call signatures.
		sig := string(mustJSON(toolCalls))
		if sig == lastToolSig {
			repeatCount++
			if repeatCount >= 2 {
				now := time.Now().UTC()
				turn.Status = "FAILED"
				turn.ErrorMessage = "doom-loop guard triggered: identical tool calls repeated 3 times"
				turn.FinishedAt = &now
				_ = rt.Store.UpdateTurn(ctx, turn)
				sess.Status = SessionCompleted
				_ = rt.Store.UpdateSession(ctx, sess)
				rt.emit(ctx, sess.SessionID, "doom_loop.stopped", map[string]any{"turnId": turn.TurnID, "message": turn.ErrorMessage})
				return nil
			}
		} else {
			lastToolSig = sig
			repeatCount = 0
		}

		// Partition tool calls into parallel read-only batch vs sequential mutating/gated calls.
		var readBatch, writeBatch []ContentBlock
		for _, tc := range toolCalls {
			if td, ok := toolMap[tc.ToolName]; ok && td.ReadOnly {
				readBatch = append(readBatch, tc)
			} else {
				writeBatch = append(writeBatch, tc)
			}
		}

		resultsByID := make(map[string]ContentBlock, len(toolCalls))

		// Execute read-only tools CONCURRENTLY!
		if len(readBatch) > 0 {
			var wg sync.WaitGroup
			var rmu sync.Mutex
			for _, tc := range readBatch {
				wg.Add(1)
				go func(call ContentBlock) {
					defer wg.Done()
					td := toolMap[call.ToolName]
					res := rt.runReadToolWithHooks(ctx, ont, sess, turn.TurnID, caller, td, call, guardCfg, untrustedNonce, &taintMu)
					rmu.Lock()
					resultsByID[call.ToolUseID] = res
					rmu.Unlock()
				}(tc)
			}
			wg.Wait()
		}

		// Record in-memory multimodal blocks, enforce vision model capability (fail-closed, never drop media!),
		// and account multimodal vision tokens before executing any write tools or next LLM round.
		var turnMediaTokens int64
		var turnMediaHasPDF bool
		var turnLoadedVisualMedia bool
		for _, tc := range readBatch {
			if res, ok := resultsByID[tc.ToolUseID]; ok && len(res.ToolMedia) > 0 {
				turnLoadedVisualMedia = true
				ephemeralToolMedia[tc.ToolUseID] = res.ToolMedia
				for _, mp := range res.ToolMedia {
					turnMediaTokens += mp.EstimatedTokens
					if strings.EqualFold(mp.MimeType, "application/pdf") {
						turnMediaHasPDF = true
					}
				}
			}
		}
		if turnLoadedVisualMedia {
			if turnMediaTokens > 0 {
				turn.InputTokens += turnMediaTokens
				mediaCost := estimateCostCNY(model, turnMediaTokens, 0, 0)
				turn.CostCNY += mediaCost
				sess.TotalInputTokens += turnMediaTokens
				sess.TotalCostCNY += mediaCost
				traceInTok += turnMediaTokens
				traceCost += mediaCost
				if rt.Quotas != nil {
					_ = rt.Quotas.RecordUsage(ctx, UsageRecord{
						OrgID:        tenant.OrgFrom(ctx),
						ActorID:      caller.ID,
						Ontology:     sess.Ontology,
						SourceKind:   UsageSourceSession,
						SessionID:    sess.SessionID,
						Provider:     prov.Name(),
						Model:        model,
						ProviderMode: ProviderModeLive,
						InputTokens:  turnMediaTokens,
						CostCNY:      mediaCost,
						LatencyMS:    1,
					})
				}
			}
			traceSpans = append(traceSpans, ExecutionSpan{
				SpanKind: SpanKindGuardrail,
				Name:     "multimodal_visual_taint_guard",
				OutputJSON: map[string]any{
					"tainted":                  sess.Tainted,
					"taintReason":              sess.TaintReason,
					"taintDowngradeToApproval": guardCfg.TaintDowngradeToApproval,
					"sourceTool":               "inspect_object_media",
				},
				DurationMS: 1,
				Status:     "SUCCEEDED",
			})
			if ok, reason := SupportsMultimodalVision(prov.Name(), model, turnMediaHasPDF); !ok {
				verr := &ModelVisionUnsupportedError{Provider: prov.Name(), Model: model, Reason: reason}
				flushAgentTrace("FAILED", "", verr.Error())
				now := time.Now().UTC()
				turn.Status = "FAILED"
				turn.ErrorMessage = verr.Error()
				turn.FinishedAt = &now
				_ = rt.Store.UpdateTurn(ctx, turn)
				sess.Status = SessionFailed
				_ = rt.Store.UpdateSession(ctx, sess)
				rt.emit(ctx, sess.SessionID, "session.error", map[string]any{
					"turnId": turn.TurnID, "errorCode": "MODEL_VISION_UNSUPPORTED", "error": verr.Error(),
				})
				return verr
			}
		}

		// Execute mutating / interactive-gate tools SEQUENTIALLY with Clarification, PermissionMode, CoW Scenario & Approval gates.
		pausedForApproval := false
		pausedForClarification := false
		for i, call := range writeBatch {
			td, exists := toolMap[call.ToolName]
			if exists && call.ToolName == ToolAskClarification {
				pc := buildPendingClarification(ctx, rt, ont, sess, caller, turn.TurnID, call)
				sess.PendingClarification = pc
				_ = rt.Store.SaveToolCall(ctx, &ToolCallRecord{
					CallID: call.ToolUseID, SessionID: sess.SessionID, TurnID: turn.TurnID,
					ToolName: call.ToolName, Arguments: call.ToolInput,
					Decision: "PENDING_CLARIFICATION", Status: "PENDING", ResultSummary: truncateStr(pc.Question, 240),
				})
				for _, later := range writeBatch[i+1:] { // they may depend on the answer, and model APIs want a result for every call
					resultsByID[later.ToolUseID] = ContentBlock{
						Type: "tool_result", ToolUseID: later.ToolUseID, ToolName: later.ToolName,
						ToolOutput: fmt.Sprintf("NOT_EXECUTED: %s was called together with %s, which waits for the user; call it again once the user has answered", later.ToolName, ToolAskClarification),
						IsError:    true,
					}
				}
				pausedForClarification = true
				break
			}
			if !exists {
				resultsByID[call.ToolUseID] = ContentBlock{
					Type: "tool_result", ToolUseID: call.ToolUseID, ToolName: call.ToolName,
					ToolOutput: fmt.Sprintf("tool %q is not available in current mode (%s)", call.ToolName, sess.PermissionMode),
					IsError:    true,
				}
				continue
			}
			res, paused := rt.runWriteToolWithGates(ctx, ont, sess, turn.TurnID, caller, td, call, guardCfg)
			if paused {
				pausedForApproval = true
				break
			}
			resultsByID[call.ToolUseID] = res
		}

		// Persist all completed tool_results (in original toolCalls order) and propagate any CBAC markings.
		var resultBlocks []ContentBlock
		for _, tc := range toolCalls {
			if res, ok := resultsByID[tc.ToolUseID]; ok {
				if !res.IsError {
					allowedCitations.IngestToolOutput(tc.ToolName, tc.ToolInput, res.ToolOutput)
					allowedCitations.AddMediaPayloads(res.ToolMedia)
				}
				if ms := extractToolMarkings(res.ToolOutput); len(ms) > 0 {
					turn.Markings = authz.UnionMarkings(turn.Markings, ms)
					sess.Markings = authz.UnionMarkings(sess.Markings, ms)
				}
				spanKind := SpanKindToolCall
				lowerName := strings.ToLower(tc.ToolName)
				if strings.Contains(lowerName, "delegate") || strings.Contains(lowerName, "subagent") {
					spanKind = SpanKindSubagentDelegate
				} else if strings.Contains(lowerName, "media") || strings.Contains(lowerName, "rag") || strings.Contains(lowerName, "knowledge") || strings.Contains(lowerName, "memory_search") {
					spanKind = SpanKindRAGRetrieve
				}
				spStatus := "SUCCEEDED"
				if res.IsError {
					spStatus = "FAILED"
				}
				spanOut := map[string]any{"result": truncateString(res.ToolOutput, 1000), "isError": res.IsError}
				var spanMediaTokens int64
				if len(res.ToolMedia) > 0 {
					spanOut["media"] = SummarizeMediaPayloads(res.ToolMedia)
					spanOut["mediaCount"] = len(res.ToolMedia)
					for _, mp := range res.ToolMedia {
						spanMediaTokens += mp.EstimatedTokens
					}
				}
				traceSpans = append(traceSpans, ExecutionSpan{
					SpanKind:    spanKind,
					Name:        tc.ToolName,
					InputJSON:   tc.ToolInput,
					OutputJSON:  spanOut,
					InputTokens: spanMediaTokens,
					DurationMS:  1,
					Status:      spStatus,
				})
				resultBlocks = append(resultBlocks, res)
			}
		}
		if len(resultBlocks) > 0 {
			persisted := StripMessageMediaBytes(Message{
				SessionID: sess.SessionID,
				TurnID:    turn.TurnID,
				Role:      "tool",
				Content:   resultBlocks,
			})
			_ = rt.Store.AppendMessage(ctx, &persisted)
		}

		if pausedForClarification {
			flushAgentTrace("SUCCEEDED", "WAITING_CLARIFICATION", "")
			turn.Status = "WAITING_CLARIFICATION"
			_ = rt.Store.UpdateTurn(ctx, turn)
			sess.Status = SessionWaitingClarification
			_ = rt.Store.UpdateSession(ctx, sess)
			rt.emit(ctx, sess.SessionID, "clarification.requested", map[string]any{
				"turnId":        turn.TurnID,
				"clarification": sess.PendingClarification,
			})
			return nil
		}

		if pausedForApproval {
			flushAgentTrace("SUCCEEDED", "WAITING_APPROVAL", "")
			turn.Status = "WAITING_APPROVAL"
			_ = rt.Store.UpdateTurn(ctx, turn)
			sess.Status = SessionWaitingApproval
			_ = rt.Store.UpdateSession(ctx, sess)
			return nil
		}

		now := time.Now().UTC()
		turn.Status = "COMPLETED"
		turn.FinishedAt = &now
		_ = rt.Store.UpdateTurn(ctx, turn)
		_ = rt.Store.UpdateSession(ctx, sess)
		rt.emit(ctx, sess.SessionID, "turn.completed", map[string]any{
			"turnId": turn.TurnID, "usage": resp.Usage, "totalCostCny": sess.TotalCostCNY,
		})
	}

	sess.Status = SessionCompleted
	_ = rt.Store.UpdateSession(ctx, sess)
	rt.emit(ctx, sess.SessionID, "budget.reached", map[string]any{"maxTurns": rt.Config.MaxTurns})
	return nil
}

func (rt *Runtime) runReadToolWithHooks(ctx context.Context, ont *spec.CompiledOntology, sess *Session, turnID string, caller Caller, td ToolDef, call ContentBlock, guardCfg spec.AgentGuardrailConfig, untrustedNonce string, taintMu *sync.Mutex) ContentBlock {
	start := time.Now()
	rec := &ToolCallRecord{
		CallID: call.ToolUseID, SessionID: sess.SessionID, TurnID: turnID,
		ToolName: call.ToolName, Arguments: call.ToolInput, Decision: "AUTO_ALLOW", Status: "RUNNING",
	}
	_ = rt.Store.SaveToolCall(ctx, rec)
	rt.emit(ctx, sess.SessionID, "tool.started", map[string]any{"callId": call.ToolUseID, "toolName": call.ToolName, "arguments": call.ToolInput, "readOnly": true})

	if rt.Hooks != nil {
		pre := rt.Hooks.Run(ctx, HookInput{Phase: HookPreToolUse, Session: sess, Caller: caller, Tool: &td, ToolCallID: call.ToolUseID, Arguments: call.ToolInput})
		if !pre.Allow {
			rec.Decision = "BLOCKED_BY_HOOK"
			rec.Status = "DENIED"
			rec.ResultSummary = pre.BlockReason
			rec.DurationMs = time.Since(start).Milliseconds()
			_ = rt.Store.SaveToolCall(ctx, rec)
			rt.emit(ctx, sess.SessionID, "tool.finished", map[string]any{"callId": call.ToolUseID, "toolName": call.ToolName, "isError": true, "summary": pre.BlockReason})
			return ContentBlock{Type: "tool_result", ToolUseID: call.ToolUseID, ToolName: call.ToolName, ToolOutput: pre.BlockReason, IsError: true}
		}
	}

	var out string
	var isErr bool
	var toolMedia []MediaPayload
	if td.Name == "inspect_object_media" {
		otName := strings.TrimSpace(strArg(call.ToolInput, "objectType"))
		pkVal := strings.TrimSpace(strArg(call.ToolInput, "pk"))
		propVal := strings.TrimSpace(strArg(call.ToolInput, "property"))
		maxPages := intArgVal(call.ToolInput, "maxPages")
		if err := objectTypeAllowedByAgent(ont, sess, otName); err != nil {
			out, isErr = err.Error(), true
		} else {
			items, rerr := rt.resolveMultimodalFromQueryService(ctx, caller, false, sess.Ontology, sess.ActiveScenarioID, otName, pkVal, propVal, maxPages, media.MaxMultimodalBlocksPerCall)
			if rerr != nil {
				var lerr *LogicError
				if errors.As(rerr, &lerr) {
					b, _ := json.Marshal(map[string]any{"errorCode": lerr.Code, "message": lerr.Message})
					out, isErr = string(b), true
				} else {
					out, isErr = rerr.Error(), true
				}
			} else {
				toolMedia = items
				summary := SummarizeMediaPayloads(items)
				var marks []string
				for _, it := range items {
					marks = authz.UnionMarkings(marks, it.Markings)
				}
				payload := map[string]any{
					"objectType": otName,
					"pk":         pkVal,
					"property":   propVal,
					"mediaCount": len(summary),
					"media":      summary,
					"markings":   marks,
				}
				b, _ := json.Marshal(payload)
				out, isErr = string(b), false
			}
		}
	} else {
		out, isErr = rt.executeReadOnlyTool(ctx, ont, sess, caller, td, call.ToolInput)
	}
	if rt.Hooks != nil {
		post := rt.Hooks.Run(ctx, HookInput{Phase: HookPostToolUse, Session: sess, Caller: caller, Tool: &td, ToolCallID: call.ToolUseID, OutputText: out})
		if post.MutatedText != "" {
			out = post.MutatedText
		}
	}

	// Visual Prompt Injection Guardrail: any successfully loaded image or PDF byte block is
	// untrusted external input, so unconditionally taint the session before any write tool runs!
	if len(toolMedia) > 0 {
		taintReason := fmt.Sprintf("multimodal_media_input via %s (%s/%s.%s)", td.Name, strArg(call.ToolInput, "objectType"), strArg(call.ToolInput, "pk"), strArg(call.ToolInput, "property"))
		if taintMu != nil {
			taintMu.Lock()
		}
		sess.Tainted = true
		if sess.TaintReason == "" {
			sess.TaintReason = taintReason
		}
		_ = rt.Store.UpdateSession(ctx, sess)
		if taintMu != nil {
			taintMu.Unlock()
		}
		rt.recordSecurityEvent(ctx, SecurityEvent{
			OrgID:           tenant.OrgFrom(ctx),
			Ontology:        sess.Ontology,
			SessionID:       sess.SessionID,
			AgentType:       sess.AgentType,
			ActorID:         caller.ID,
			Category:        SecCatIndirectInjection,
			Severity:        SecSeverityMedium,
			ActionTaken:     SecActionAudited,
			DetectorRule:    "multimodal_visual_untrusted_input",
			SourceTool:      td.Name,
			ExcerptRedacted: truncateStr(taintReason, 240),
			Details:         map[string]any{"mediaCount": len(toolMedia), "media": SummarizeMediaPayloads(toolMedia)},
		})
		rt.emit(ctx, sess.SessionID, "security.tainted", map[string]any{
			"rule": "multimodal_visual_untrusted_input", "toolName": td.Name, "actionTaken": SecActionAudited, "mediaCount": len(toolMedia),
		})
	}

	// Layer 2: Indirect Prompt Injection scan, sanitization/block, taint marking, and cryptographic nonce wrapping.
	wrapped, det, actionTaken, becameTainted := ApplyIndirectGuardrail(guardCfg, untrustedNonce, td.Name, out)
	out = wrapped
	if det.Matched {
		rt.recordSecurityEvent(ctx, SecurityEvent{
			OrgID:           tenant.OrgFrom(ctx),
			Ontology:        sess.Ontology,
			SessionID:       sess.SessionID,
			AgentType:       sess.AgentType,
			ActorID:         caller.ID,
			Category:        SecCatIndirectInjection,
			Severity:        det.Severity,
			ActionTaken:     actionTaken,
			DetectorRule:    det.Rule,
			SourceTool:      td.Name,
			ExcerptRedacted: det.Excerpt,
			Details:         map[string]any{"decodedBase64": det.Decoded},
		})
		if becameTainted {
			if taintMu != nil {
				taintMu.Lock()
			}
			sess.Tainted = true
			sess.TaintReason = fmt.Sprintf("%s via %s", det.Rule, td.Name)
			_ = rt.Store.UpdateSession(ctx, sess)
			if taintMu != nil {
				taintMu.Unlock()
			}
			rt.emit(ctx, sess.SessionID, "security.tainted", map[string]any{
				"rule": det.Rule, "toolName": td.Name, "actionTaken": actionTaken,
			})
		}
	}

	// Tier-1 12KB tool output spill compression!
	spillRef := ""
	if len(out) > ToolSpillThresholdBytes {
		spillRef = "spl-" + strings.ReplaceAll(uuid.NewString(), "-", "")[:10]
		_ = rt.Store.PutSpill(ctx, &ToolSpill{
			SpillID: spillRef, SessionID: sess.SessionID, ToolName: call.ToolName,
			Content: out, ByteLength: len(out),
		})
		head := out[:3072]
		out = fmt.Sprintf("%s\n\n...[Output truncated: %d bytes spilled to spillRef=%q. Call tool_output_read(spillId=%q, offset=3072, limit=4096) to read more.]", head, len(out), spillRef, spillRef)
	}

	rec.Status = "SUCCEEDED"
	if isErr {
		rec.Status = "FAILED"
	}
	rec.SpillRef = spillRef
	rec.ResultSummary = truncateStr(out, 240)
	rec.DurationMs = time.Since(start).Milliseconds()
	_ = rt.Store.SaveToolCall(ctx, rec)
	rt.emit(ctx, sess.SessionID, "tool.finished", map[string]any{
		"callId": call.ToolUseID, "toolName": call.ToolName, "isError": isErr,
		"durationMs": rec.DurationMs, "spillRef": spillRef, "summary": rec.ResultSummary,
	})
	return ContentBlock{Type: "tool_result", ToolUseID: call.ToolUseID, ToolName: call.ToolName, ToolOutput: out, IsError: isErr, SpillRef: spillRef, ToolMedia: toolMedia}
}

func (rt *Runtime) runWriteToolWithGates(ctx context.Context, ont *spec.CompiledOntology, sess *Session, turnID string, caller Caller, td ToolDef, call ContentBlock, guardCfg spec.AgentGuardrailConfig) (ContentBlock, bool) {
	start := time.Now()
	if sess.PermissionMode == ModePlan {
		msg := fmt.Sprintf("PLAN_MODE_READONLY: mutating tool %q blocked in plan mode; switch to default or auto_safe mode to stage changes.", call.ToolName)
		return ContentBlock{Type: "tool_result", ToolUseID: call.ToolUseID, ToolName: call.ToolName, ToolOutput: msg, IsError: true}, false
	}

	// PreToolUse hooks
	if rt.Hooks != nil {
		pre := rt.Hooks.Run(ctx, HookInput{Phase: HookPreToolUse, Session: sess, Caller: caller, Tool: &td, ToolCallID: call.ToolUseID, Arguments: call.ToolInput})
		if !pre.Allow {
			return ContentBlock{Type: "tool_result", ToolUseID: call.ToolUseID, ToolName: call.ToolName, ToolOutput: pre.BlockReason, IsError: true}, false
		}
	}

	backend := rt.backendFor(sess.Ontology)
	hdrs := caller.Headers(sess.ActiveScenarioID)
	if hdrs.Get("X-Onto-Client") == "" {
		hdrs.Set("X-Onto-Client", agentClientHeader(sess.AgentType))
	}

	// 1. Safe non-destructive scenario_create auto-executes in default & auto_safe
	if td.Name == "scenario_create" {
		out, err := backend.CreateScenario(ctx, hdrs, call.ToolInput)
		if err == nil {
			if sid, _ := out["scenarioId"].(string); sid != "" {
				sess.ActiveScenarioID = sid
				_ = rt.Store.UpdateSession(ctx, sess)
			}
		}
		txt, isErr := formatBackendOut(out, err)
		rt.recordDoneToolCall(ctx, sess.SessionID, turnID, call, "AUTO_ALLOW", txt, isErr, time.Since(start))
		return ContentBlock{Type: "tool_result", ToolUseID: call.ToolUseID, ToolName: call.ToolName, ToolOutput: txt, IsError: isErr}, false
	}

	// 2. Dev-mode Workspace Jail tools
	if td.Category == "dev" && rt.Workspace != nil {
		if td.Name == "bash_exec" {
			cmdStr := strArg(call.ToolInput, "command")
			taintBlocked := sess.Tainted && guardCfg.TaintDowngradeToApproval
			if sess.PermissionMode == ModeAutoSafe && IsSafeBashCommand(cmdStr) && !taintBlocked {
				out, code, err := rt.Workspace.ExecBash(ctx, cmdStr, 30*time.Second)
				txt := fmt.Sprintf("exit_code=%d\n%s", code, out)
				if err != nil {
					txt = err.Error() + "\n" + txt
				}
				rt.recordDoneToolCall(ctx, sess.SessionID, turnID, call, "AUTO_ALLOW", txt, code != 0 || err != nil, time.Since(start))
				return ContentBlock{Type: "tool_result", ToolUseID: call.ToolUseID, ToolName: call.ToolName, ToolOutput: txt, IsError: code != 0 || err != nil}, false
			}
			if taintBlocked && sess.PermissionMode == ModeAutoSafe {
				rt.recordSecurityEvent(ctx, SecurityEvent{
					OrgID:        tenant.OrgFrom(ctx),
					Ontology:     sess.Ontology,
					SessionID:    sess.SessionID,
					AgentType:    sess.AgentType,
					ActorID:      caller.ID,
					Category:     SecCatTaintHITLDowngrade,
					Severity:     SecSeverityHigh,
					ActionTaken:  SecActionDowngradedHITL,
					DetectorRule: "tainted_context_auto_safe_downgrade",
					SourceTool:   td.Name,
				})
			}
			// Request approval for non-allowlisted bash command
			return rt.pauseForApproval(ctx, sess, turnID, caller, call, ApprovalDevBash,
				fmt.Sprintf("审批执行命令: %s", truncateStr(cmdStr, 60)),
				fmt.Sprintf("Agent 请求在工作区根目录执行命令：`%s`", cmdStr),
				"", map[string]any{"toolName": td.Name, "arguments": call.ToolInput},
				map[string]any{"command": cmdStr, "safeAllowlisted": IsSafeBashCommand(cmdStr)}), true
		}

		if td.Name == "fs_edit" {
			diff, _, _, err := rt.Workspace.PreviewEdit(sess.SessionID, strArg(call.ToolInput, "path"), strArg(call.ToolInput, "old_string"), strArg(call.ToolInput, "new_string"))
			if err != nil {
				rt.recordDoneToolCall(ctx, sess.SessionID, turnID, call, "AUTO_ALLOW", err.Error(), true, time.Since(start))
				return ContentBlock{Type: "tool_result", ToolUseID: call.ToolUseID, ToolName: call.ToolName, ToolOutput: err.Error(), IsError: true}, false
			}
			return rt.pauseForApproval(ctx, sess, turnID, caller, call, ApprovalDevFileEdit,
				fmt.Sprintf("审批编辑文件: %s", strArg(call.ToolInput, "path")),
				"请审阅以下 Unified Diff 确认落盘修改。",
				"", map[string]any{"toolName": td.Name, "arguments": call.ToolInput},
				map[string]any{"path": strArg(call.ToolInput, "path"), "unifiedDiff": diff}), true
		}

		if td.Name == "fs_write" {
			p := strArg(call.ToolInput, "path")
			if _, err := rt.Workspace.ResolvePath(p); err != nil {
				return ContentBlock{Type: "tool_result", ToolUseID: call.ToolUseID, ToolName: call.ToolName, ToolOutput: err.Error(), IsError: true}, false
			}
			return rt.pauseForApproval(ctx, sess, turnID, caller, call, ApprovalDevFileEdit,
				fmt.Sprintf("审批写入文件: %s", p),
				fmt.Sprintf("Agent 请求写入 %d 字节至 `%s`", len(strArg(call.ToolInput, "content")), p),
				"", map[string]any{"toolName": td.Name, "arguments": call.ToolInput},
				map[string]any{"path": p, "bytes": len(strArg(call.ToolInput, "content"))}), true
		}
	}

	// 3. Explicit Scenario Commit -> Always requires approval
	if td.Name == "scenario_commit" {
		sid := strArg(call.ToolInput, "scenarioId")
		detail, _ := backend.GetScenario(ctx, hdrs, sid)
		return rt.pauseForApproval(ctx, sess, turnID, caller, call, ApprovalScenarioPromote,
			fmt.Sprintf("审批合并 CoW Scenario: %s", sid),
			"将沙箱推演的所有对象变更原子合并至生产基线并触发外部写回。",
			"approvers", map[string]any{"toolName": td.Name, "scenarioId": sid}, detail), true
	}

	// 4. Ontology ActionType Execution:
	//    - In auto_safe mode WITHOUT requireHumanConfirmation: execute directly via action-service.
	//    - In default mode (OR requireHumanConfirmation == true): validate + auto-stage inside a CoW Scenario
	//      so the human/reviewer sees the EXACT simulated diff before approving!
	if td.ActionName != "" {
		// Layer 3: Taint-Aware Capability Gate forces HITL approval even in auto_safe mode.
		taintDowngraded := sess.Tainted && guardCfg.TaintDowngradeToApproval
		if taintDowngraded && sess.PermissionMode == ModeAutoSafe && !td.RequireHumanConfirmation {
			rt.recordSecurityEvent(ctx, SecurityEvent{
				OrgID:           tenant.OrgFrom(ctx),
				Ontology:        sess.Ontology,
				SessionID:       sess.SessionID,
				AgentType:       sess.AgentType,
				ActorID:         caller.ID,
				Category:        SecCatTaintHITLDowngrade,
				Severity:        SecSeverityHigh,
				ActionTaken:     SecActionDowngradedHITL,
				DetectorRule:    "tainted_context_auto_safe_downgrade",
				SourceTool:      td.Name,
				ExcerptRedacted: sess.TaintReason,
			})
		}
		// Workshop-embedded aip_agent ALWAYS enforces Scenario-First: never write directly to
		// production main even in auto_safe mode — stage into a session CoW Scenario and emit a
		// structured ScenarioProposal card with CompareScenarios KPI deltas.
		workshopScenarioFirst := sess.Surface == SurfaceWorkshop
		if sess.PermissionMode == ModeAutoSafe && !td.RequireHumanConfirmation && !taintDowngraded && !workshopScenarioFirst {
			out, err := backend.Apply(ctx, hdrs, td.ActionName, call.ToolInput, "agent-"+sess.SessionID+"-"+call.ToolUseID)
			txt, isErr := formatBackendOut(out, err)
			rt.recordDoneToolCall(ctx, sess.SessionID, turnID, call, "AUTO_ALLOW", txt, isErr, time.Since(start))
			return ContentBlock{Type: "tool_result", ToolUseID: call.ToolUseID, ToolName: call.ToolName, ToolOutput: txt, IsError: isErr}, false
		}

		// Try CoW Scenario auto-staging first so reviewers and Workshop users see the exact simulated
		// object diff and KPI deltas before promoting to production!
		scenarioID, rejected := rt.ensureOpenScenario(ctx, backend, hdrs, sess, td.ActionName)

		if scenarioID != "" {
			staged, serr := backend.ApplyInScenario(ctx, hdrs, scenarioID, td.ActionName, call.ToolInput)
			if serr == nil {
				diffDetail, _ := backend.GetScenario(ctx, hdrs, scenarioID)
				if diffDetail == nil {
					diffDetail = staged
				}
				reqRole := ""
				if td.RequireHumanConfirmation {
					reqRole = "approvers"
				}
				approvalID := "apr-" + strings.ReplaceAll(uuid.NewString(), "-", "")[:10]
				proposal := rt.buildScenarioProposal(ctx, ont, backend, hdrs, sess, scenarioID, diffDetail, approvalID)
				if proposal != nil {
					diffDetail["scenarioProposal"] = proposal
				}
				summary := fmt.Sprintf("已在 CoW Scenario `%s` 完成沙箱模拟（未修改生产基线）。审批通过后将原子合并至生产数据。", scenarioID)
				if len(rejected) > 0 {
					summary += fmt.Sprintf("此前有 %d 项改动被驳回并已从沙箱移除：%s。", len(rejected), strings.Join(rejected, "、"))
				}
				res := rt.pauseForApprovalWithID(ctx, approvalID, sess, turnID, caller, call, ApprovalScenarioPromote,
					fmt.Sprintf("审批沙箱推演并落地：%s", td.ActionName),
					summary,
					reqRole,
					map[string]any{"toolName": td.Name, "actionName": td.ActionName, "scenarioId": scenarioID, "stepRid": strArg(staged, "actionRid"), "parameters": call.ToolInput},
					diffDetail)
				if proposal != nil {
					rt.emit(ctx, sess.SessionID, "scenario.proposal", map[string]any{
						"turnId":           turnID,
						"approvalId":       approvalID,
						"scenarioProposal": proposal,
					})
					_ = rt.Store.AppendMessage(ctx, &Message{
						SessionID:        sess.SessionID,
						TurnID:           turnID,
						Role:             "assistant",
						ScenarioProposal: proposal,
						Content: []ContentBlock{
							{
								Type:             "scenario_proposal",
								Text:             fmt.Sprintf("Staged `%s` in CoW Scenario `%s` (production baseline untouched).", td.ActionName, scenarioID),
								ScenarioProposal: proposal,
							},
						},
					})
				}
				return res, true
			}
			// If validation/permission failed (422/403), return the real governance error to the model immediately rather than pausing!
			if be, ok := serr.(*mcp.BackendError); ok && (be.Status == http.StatusUnprocessableEntity || be.Status == http.StatusBadRequest || be.Status == http.StatusForbidden) {
				rt.recordDoneToolCall(ctx, sess.SessionID, turnID, call, "SCENARIO_STAGED", serr.Error(), true, time.Since(start))
				return ContentBlock{Type: "tool_result", ToolUseID: call.ToolUseID, ToolName: call.ToolName, ToolOutput: serr.Error(), IsError: true}, false
			}
		}

		// Without a scenario the approval covers the action itself.
		reqRole := "approvers"
		return rt.pauseForApproval(ctx, sess, turnID, caller, call, ApprovalActionExecution,
			fmt.Sprintf("审批执行受控动作：%s", td.ActionName),
			fmt.Sprintf("Agent 提请执行 `%s`（参数：%s），需授权审批人确认后以申请人身份提交至 Action Service。", td.ActionName, string(mustJSON(call.ToolInput))),
			reqRole,
			map[string]any{"toolName": td.Name, "actionName": td.ActionName, "parameters": call.ToolInput},
			map[string]any{"actionName": td.ActionName, "parameters": call.ToolInput}), true
	}

	// 5. External MCP mutating tool -> request approval
	return rt.pauseForApproval(ctx, sess, turnID, caller, call, ApprovalActionExecution,
		fmt.Sprintf("审批外部 MCP 工具：%s", td.Name),
		fmt.Sprintf("Agent 请求调用外部 MCP 写工具 `%s`。", td.Name),
		"", map[string]any{"toolName": td.Name, "arguments": call.ToolInput}, map[string]any{"arguments": call.ToolInput}), true
}

func (rt *Runtime) pauseForApproval(ctx context.Context, sess *Session, turnID string, caller Caller, call ContentBlock,
	kind ApprovalKind, title, summary, reqRole string, payload, diff map[string]any) ContentBlock {
	return rt.pauseForApprovalWithID(ctx, "apr-"+strings.ReplaceAll(uuid.NewString(), "-", "")[:10], sess, turnID, caller, call, kind, title, summary, reqRole, payload, diff)
}

func (rt *Runtime) pauseForApprovalWithID(ctx context.Context, approvalID string, sess *Session, turnID string, caller Caller, call ContentBlock,
	kind ApprovalKind, title, summary, reqRole string, payload, diff map[string]any) ContentBlock {

	app := &Approval{
		ApprovalID:           approvalID,
		SessionID:            sess.SessionID,
		TurnID:               turnID,
		CallID:               call.ToolUseID,
		Ontology:             sess.Ontology,
		TaskID:               sess.TaskID,
		RequesterID:          caller.person(),
		RequiredApproverRole: reqRole,
		Kind:                 kind,
		Title:                title,
		Summary:              summary,
		Payload:              payload,
		Diff:                 diff,
		Status:               ApprovalPending,
	}
	rt.keepCaller(sess.SessionID, caller)
	_ = rt.Store.CreateApproval(ctx, app)
	_ = rt.Store.SaveToolCall(ctx, &ToolCallRecord{
		CallID: call.ToolUseID, SessionID: sess.SessionID, TurnID: turnID,
		ToolName: call.ToolName, Arguments: call.ToolInput,
		Decision: "PENDING_APPROVAL", Status: "PENDING", ResultSummary: title,
	})
	rt.emit(ctx, sess.SessionID, "approval.requested", map[string]any{
		"approvalId": app.ApprovalID, "kind": app.Kind, "title": app.Title,
		"summary": app.Summary, "requiredApproverRole": app.RequiredApproverRole,
		"diff": app.Diff, "payload": app.Payload,
	})
	rt.notifyAgentApprovalRequested(ctx, app, sess)
	return ContentBlock{}
}

// DecideApproval approves or rejects a pending approval. What was approved is carried out as the session's owner,
// who asked for it, never with the rights of the decider; then the session continues as its owner. See
// authorizeDecision for who may decide.
func (rt *Runtime) DecideApproval(ctx context.Context, decider Caller, approvalID string, approve bool, note string, asyncResume bool) (*Approval, map[string]any, error) {
	app, err := rt.Store.GetApproval(ctx, approvalID)
	if err != nil {
		return nil, nil, err
	}
	if app.Status != ApprovalPending {
		return nil, nil, fmt.Errorf("approval %s is already %s", approvalID, app.Status)
	}
	sess, err := rt.Store.GetSession(ctx, app.SessionID)
	if err != nil {
		return nil, nil, err
	}
	if err := authorizeDecision(app, sess, decider, approve); err != nil {
		return nil, nil, err
	}
	trimmedNote := strings.TrimSpace(note)
	noteRunes := utf8.RuneCountInString(trimmedNote)
	if noteRunes > 500 {
		return nil, nil, fmt.Errorf("COMMENT_TOO_LONG: approval comment must not exceed 500 characters (got %d)", noteRunes)
	}
	isRequester := decider.ID == sess.ActorID || decider.person() == sess.ActorID
	if !approve && !isRequester && noteRunes == 0 {
		return nil, nil, errors.New("REJECTION_COMMENT_REQUIRED: rejection comment is required")
	}
	note = trimmedNote

	status := ApprovalRejected
	if approve {
		status = ApprovalApproved
	}
	updated, err := rt.Store.DecideApproval(ctx, approvalID, status, decider.ID, note)
	if err != nil {
		return nil, nil, err
	}
	owner := rt.takeCaller(sess.SessionID, decider, Caller{ID: sess.ActorID, OrgID: tenant.OrgFrom(ctx), Groups: sess.ActorGroups, Markings: sess.Markings})
	if !approve {
		message := fmt.Sprintf("审批人 %s 已拒绝此操作：%s", decider.ID, note)
		if removal := rt.withdrawRejected(ctx, sess, updated, owner, decider); removal != "" {
			message += "\n" + removal
		}
		out := outcome{failed: true, payload: map[string]any{
			"approvalId": app.ApprovalID, "approvalStatus": "REJECTED",
			"decidedBy": decider.ID, "message": message,
		}}
		rt.recordOutcome(ctx, sess, updated, out)
		rt.notifyAgentApprovalDecided(ctx, updated, out)
		rt.resume(ctx, sess, owner, asyncResume)
		return updated, out.payload, nil
	}

	owner, err = rt.withCredentials(ctx, updated, owner, decider)
	switch {
	case errors.Is(err, auth.ErrRequesterRefused):
		out := outcome{failed: true, payload: map[string]any{"approvalId": app.ApprovalID, "approvalStatus": "FAILED", "error": err.Error()}}
		rt.recordOutcome(ctx, sess, updated, out)
		rt.notifyAgentApprovalDecided(ctx, updated, out)
		sess.Status = SessionFailed
		_ = rt.Store.UpdateSession(ctx, sess)
		return updated, out.payload, nil
	case err != nil:
		slog.InfoContext(ctx, "approved request waits for the session's owner", "approvalId", app.ApprovalID, "reason", err)
		payload := map[string]any{"approvalId": app.ApprovalID, "approvalStatus": waitingForRequester, "decidedBy": decider.ID,
			"message": fmt.Sprintf("已批准，尚未执行：%s 的登录已失效，待其回到会话后以其身份执行。", sess.ActorID)}
		rt.emit(ctx, sess.SessionID, "approval.resolved", map[string]any{
			"approvalId": app.ApprovalID, "status": updated.Status, "decidedBy": decider.ID, "note": note, "result": payload,
		})
		updated.ExecutionStatus = waitingForRequester
		rt.notifyAgentApprovalDecided(ctx, updated, outcome{payload: payload})
		return updated, payload, nil
	}
	out := rt.carryOut(ctx, sess, updated, owner)
	rt.recordOutcome(ctx, sess, updated, out)
	rt.notifyAgentApprovalDecided(ctx, updated, out)
	rt.resume(ctx, sess, owner, asyncResume)
	return updated, out.payload, nil
}

// ExecuteApproval carries out an approved request that waits for the session's owner, who calls it.
func (rt *Runtime) ExecuteApproval(ctx context.Context, caller Caller, approvalID string, asyncResume bool) (*Approval, map[string]any, error) {
	app, err := rt.Store.GetApproval(ctx, approvalID)
	if err != nil {
		return nil, nil, err
	}
	sess, err := rt.Store.GetSession(ctx, app.SessionID)
	if err != nil {
		return nil, nil, err
	}
	if err := rt.ownSession(caller, sess); err != nil {
		return nil, nil, err
	}
	waiting, err := rt.waitingApprovals(ctx, sess)
	if err != nil {
		return nil, nil, err
	}
	if !slices.ContainsFunc(waiting, func(a *Approval) bool { return a.ApprovalID == approvalID }) {
		return nil, nil, fmt.Errorf("approval %s is not waiting to be carried out", approvalID)
	}
	out := rt.carryOut(ctx, sess, app, caller)
	rt.recordOutcome(ctx, sess, app, out)
	rt.resume(ctx, sess, caller, asyncResume)
	return app, out.payload, nil
}

// waitingApprovals lists the approved requests of a session that have not been carried out yet.
func (rt *Runtime) waitingApprovals(ctx context.Context, sess *Session) ([]*Approval, error) {
	return rt.Store.ListApprovals(ctx, ApprovalFilter{SessionID: sess.SessionID, WaitingFor: sess.ActorID, Limit: 100})
}

// withCredentials returns owner with credentials that are still good: those of the decider if that is the owner,
// those the session was paused with, or a token issued for the approved request.
func (rt *Runtime) withCredentials(ctx context.Context, app *Approval, owner, decider Caller) (Caller, error) {
	if owner.ID == decider.ID || auth.Outlives(owner.RawAuthHeader, time.Minute) {
		return owner, nil
	}
	header, err := rt.RequesterTokens.Header(ctx, auth.ApprovalOfAgent, app.ApprovalID)
	if err != nil {
		return owner, err
	}
	if header != "" {
		owner.RawAuthHeader = header
	}
	return owner, nil
}

// outcome is what came of an approval.
type outcome struct {
	payload map[string]any
	text    string // the tool result; the payload when empty
	failed  bool
}

// carryOut does what was approved as requester.
func (rt *Runtime) carryOut(ctx context.Context, sess *Session, app *Approval, requester Caller) outcome {
	var resultText string
	var execPayload map[string]any
	isErr := false
	toolName := strArg(app.Payload, "toolName")
	backend := rt.backendFor(sess.Ontology)
	hdrs := requester.Headers("")

	switch app.Kind {
	case ApprovalScenarioPromote:
		sid := strArg(app.Payload, "scenarioId")
		var commitOut map[string]any
		_, cerr := rt.dropRejectedSteps(ctx, backend, hdrs, sess.Ontology, sid)
		if cerr == nil {
			commitOut, cerr = backend.CommitScenario(ctx, hdrs, sid)
		}
		if cerr != nil {
			if sess.ActiveScenarioID == sid { // what comes next would be staged on top of what cannot be committed
				sess.ActiveScenarioID = ""
				_ = rt.Store.UpdateSession(ctx, sess)
			}
			isErr = true
			execPayload = map[string]any{"approvalId": app.ApprovalID, "approvalStatus": "FAILED", "error": cerr.Error()}
		} else {
			sess.ActiveScenarioID = ""
			_ = rt.Store.UpdateSession(ctx, sess)
			if id := openedApproval(commitOut); id != "" {
				execPayload = awaitingActionApproval(app, id, fmt.Sprintf("CoW Scenario %s", sid))
				resultText = string(mustJSON(execPayload))
				break
			}
			execPayload = map[string]any{"approvalId": app.ApprovalID, "approvalStatus": "COMMITTED", "scenarioId": sid, "decidedBy": app.DecidedBy, "result": commitOut, "message": fmt.Sprintf("CoW Scenario %s 已由 %s 审批并原子合并至生产基线。", sid, app.DecidedBy)}
		}
		resultText = string(mustJSON(execPayload))

	case ApprovalActionExecution:
		if strings.HasPrefix(toolName, "mcp__") && rt.ExternalMCP != nil {
			args, _ := app.Payload["arguments"].(map[string]any)
			txt, errFlag := rt.ExternalMCP.Call(ctx, toolName, args)
			isErr = errFlag
			resultText = txt
			execPayload = map[string]any{"approvalId": app.ApprovalID, "approvalStatus": "EXECUTED", "output": txt}
			if errFlag {
				execPayload["approvalStatus"], execPayload["error"] = "FAILED", txt
			}
		} else {
			actName := strArg(app.Payload, "actionName")
			params, _ := app.Payload["parameters"].(map[string]any)
			applyOut, aerr := backend.Apply(ctx, hdrs, actName, params, "apr-"+app.ApprovalID)
			if aerr != nil {
				isErr = true
				execPayload = map[string]any{"approvalId": app.ApprovalID, "approvalStatus": "FAILED", "error": aerr.Error()}
			} else if id := openedApproval(applyOut); id != "" {
				execPayload = awaitingActionApproval(app, id, fmt.Sprintf("受控动作 %s", actName))
			} else {
				execPayload = map[string]any{"approvalId": app.ApprovalID, "approvalStatus": "COMMITTED", "actionName": actName, "decidedBy": app.DecidedBy, "result": applyOut, "message": fmt.Sprintf("受控动作 %s 已由 %s 审批并成功提交。", actName, app.DecidedBy)}
			}
			resultText = string(mustJSON(execPayload))
		}

	case ApprovalDevFileEdit:
		args, _ := app.Payload["arguments"].(map[string]any)
		var diff string
		var werr error
		if toolName == "fs_edit" {
			diff, werr = rt.Workspace.ApplyEdit(sess.SessionID, strArg(args, "path"), strArg(args, "old_string"), strArg(args, "new_string"))
		} else {
			diff, werr = rt.Workspace.WriteFile(strArg(args, "path"), strArg(args, "content"))
		}
		if werr != nil {
			isErr = true
			execPayload = map[string]any{"approvalId": app.ApprovalID, "approvalStatus": "FAILED", "error": werr.Error()}
		} else {
			execPayload = map[string]any{"approvalId": app.ApprovalID, "approvalStatus": "APPLIED", "unifiedDiff": diff, "message": "文件修改已审批落盘"}
		}
		resultText = string(mustJSON(execPayload))

	case ApprovalDevBash:
		args, _ := app.Payload["arguments"].(map[string]any)
		out, code, berr := rt.Workspace.ExecBash(ctx, strArg(args, "command"), 60*time.Second)
		isErr = code != 0 || berr != nil
		execPayload = map[string]any{"approvalId": app.ApprovalID, "approvalStatus": "EXECUTED", "exitCode": code, "output": out}
		if berr != nil {
			execPayload["error"] = berr.Error()
		} else if code != 0 {
			execPayload["error"] = fmt.Sprintf("exit code %d", code)
		}
		resultText = string(mustJSON(execPayload))
	}
	return outcome{payload: execPayload, text: resultText, failed: isErr}
}

// recordOutcome answers the tool call the session waits for.
func (rt *Runtime) recordOutcome(ctx context.Context, sess *Session, app *Approval, out outcome) {
	if out.text == "" {
		out.text = string(mustJSON(out.payload))
	}
	approved := app.Status == ApprovalApproved
	decision := "DENIED"
	summary := out.text
	if approved {
		decision = "APPROVED"
		app.ExecutionStatus = statusFromErr(out.failed, true)
		if out.failed {
			if reason := strArg(out.payload, "error"); reason != "" {
				summary = reason
			}
			app.ExecutionError = truncateStr(summary, 240)
		}
	}
	toolName := strArg(app.Payload, "toolName")
	_ = rt.Store.SaveToolCall(ctx, &ToolCallRecord{
		CallID: app.CallID, SessionID: sess.SessionID, TurnID: app.TurnID,
		ToolName: toolName, Arguments: app.Payload,
		Decision: decision, Status: statusFromErr(out.failed, approved),
		ResultSummary: truncateStr(summary, 240),
	})
	_ = rt.Store.AppendMessage(ctx, &Message{
		SessionID: sess.SessionID,
		TurnID:    app.TurnID,
		Role:      "tool",
		Content: []ContentBlock{{
			Type: "tool_result", ToolUseID: app.CallID, ToolName: toolName,
			ToolOutput: out.text, IsError: out.failed,
		}},
	})
	rt.emit(ctx, sess.SessionID, "approval.resolved", map[string]any{
		"approvalId": app.ApprovalID, "status": app.Status, "decidedBy": app.DecidedBy,
		"note": app.DecisionNote, "result": out.payload,
	})
}

// resume continues the session after an approval, so that the model can report on it.
func (rt *Runtime) resume(ctx context.Context, sess *Session, owner Caller, async bool) {
	if !async {
		_ = rt.runLoop(ctx, sess, owner)
		return
	}
	orgID := tenant.OrgFrom(ctx)
	go func() {
		rctx, cancel := context.WithTimeout(tenant.WithOrg(context.Background(), orgID), 2*time.Minute)
		defer cancel()
		_ = rt.runLoop(rctx, sess, owner)
	}()
}

// awaitingActionApproval reports that the action type has approval stages of its own, so nothing is written yet.
func awaitingActionApproval(app *Approval, actionApprovalID, what string) map[string]any {
	return map[string]any{"approvalId": app.ApprovalID, "approvalStatus": "PENDING_APPROVAL", "actionApprovalId": actionApprovalID,
		"message": fmt.Sprintf("%s 尚未生效：该动作类型另有审批流程，已提交审批单 %s，全部审批通过后才会写入生产基线。", what, actionApprovalID)}
}

// extractToolMarkings scans JSON tool responses (such as objects_context, get_object, or search_objects)
// for any top-level or nested "markings": [...] string arrays so session/turn provenance never loses CBAC tags.
func extractToolMarkings(raw string) []string {
	raw = UnwrapUntrustedToolOutput(raw)
	if raw == "" || (raw[0] != '{' && raw[0] != '[') {
		return nil
	}
	var parsed any
	if err := json.Unmarshal([]byte(raw), &parsed); err != nil {
		return nil
	}
	var collected []string
	var walk func(v any, depth int)
	walk = func(v any, depth int) {
		if depth > 6 {
			return
		}
		switch x := v.(type) {
		case map[string]any:
			if ms, ok := x["markings"].([]any); ok {
				for _, item := range ms {
					if s, ok := item.(string); ok && s != "" {
						collected = append(collected, s)
					}
				}
			}
			for _, child := range x {
				walk(child, depth+1)
			}
		case []any:
			for _, child := range x {
				walk(child, depth+1)
			}
		}
	}
	walk(parsed, 0)
	return authz.NormalizeMarkings(collected)
}

// runSubagentTool spawns a depth-1 isolated child session inheriting the caller's exact OpenFGA identity
// and capped to a strict permission ceiling (explorer/auditor -> ModePlan read-only; scenario_planner -> ModeDefault).
func (rt *Runtime) runSubagentTool(ctx context.Context, parent *Session, caller Caller, role, prompt string) (string, bool) {
	if parent.ParentSessionID != "" {
		return "SUBAGENT_MAX_DEPTH: subagents cannot spawn nested subagents (max depth=1)", true
	}
	switch role {
	case "explorer", "scenario_planner", "auditor":
	default:
		role = "explorer"
	}
	childMode := ModePlan
	if role == "scenario_planner" && parent.PermissionMode != ModePlan {
		childMode = ModeDefault
	}
	child := &Session{
		SessionID:       "sub-" + strings.ReplaceAll(uuid.NewString(), "-", "")[:10],
		ParentSessionID: parent.SessionID,
		Ontology:        parent.Ontology,
		TaskID:          parent.TaskID,
		ActorID:         caller.ID,
		ActorGroups:     caller.Groups,
		Surface:         SurfaceSubagent,
		ToolDomain:      DomainBusiness, // subagents never get local shell/file write privileges
		PermissionMode:  childMode,
		SubagentRole:    role,
		ProviderName:    parent.ProviderName,
		ModelName:       parent.ModelName,
		Status:          SessionRunning,
		Title:           fmt.Sprintf("Subagent [%s]: %s", role, truncateStr(prompt, 40)),
	}
	if err := rt.Store.CreateSession(ctx, child); err != nil {
		return err.Error(), true
	}
	rt.emit(ctx, parent.SessionID, "subagent.started", map[string]any{
		"childSessionId": child.SessionID, "role": role, "prompt": truncateStr(prompt, 120),
	})

	_ = rt.Store.AppendMessage(ctx, &Message{
		SessionID: child.SessionID,
		Role:      "user",
		Content:   []ContentBlock{{Type: "text", Text: prompt}},
	})
	_ = rt.runLoop(ctx, child, caller)

	finalChild, _ := rt.Store.GetSession(ctx, child.SessionID)
	childMsgs, _ := rt.Store.ListMessages(ctx, child.SessionID)
	answer := lastAssistantText(childMsgs)
	if finalChild != nil {
		parent.TotalInputTokens += finalChild.TotalInputTokens
		parent.TotalOutputTokens += finalChild.TotalOutputTokens
		parent.TotalCostCNY += finalChild.TotalCostCNY
		_ = rt.Store.UpdateSession(ctx, parent)
	}
	rt.emit(ctx, parent.SessionID, "subagent.finished", map[string]any{
		"childSessionId": child.SessionID, "role": role, "status": child.Status,
	})
	out := map[string]any{
		"childSessionId": child.SessionID,
		"subagentRole":   role,
		"answer":         answer,
	}
	return string(mustJSON(out)), false
}

func (rt *Runtime) resolveDataLevel(ctx context.Context, sess *Session, caller Caller) string {
	if sess.Ontology != "enterprise_agent" || sess.TaskID == "" || rt.Config.QueryURL == "" {
		return ""
	}
	obj, err := rt.backendFor(sess.Ontology).GetObject(ctx, caller.Headers(""), "WorkbenchTask", sess.TaskID)
	if err != nil || obj == nil {
		return ""
	}
	props, _ := obj["properties"].(map[string]any)
	lvl, _ := props["dataClassification"].(string)
	return lvl
}

func (rt *Runtime) recordDoneToolCall(ctx context.Context, sessionID, turnID string, call ContentBlock, decision, out string, isErr bool, dur time.Duration) {
	status := "SUCCEEDED"
	if isErr {
		status = "FAILED"
	}
	_ = rt.Store.SaveToolCall(ctx, &ToolCallRecord{
		CallID: call.ToolUseID, SessionID: sessionID, TurnID: turnID,
		ToolName: call.ToolName, Arguments: call.ToolInput,
		Decision: decision, Status: status, ResultSummary: truncateStr(out, 240), DurationMs: dur.Milliseconds(),
	})
	rt.emit(ctx, sessionID, "tool.finished", map[string]any{
		"callId": call.ToolUseID, "toolName": call.ToolName, "isError": isErr,
		"durationMs": dur.Milliseconds(), "summary": truncateStr(out, 240),
	})
}

func statusFromErr(isErr, approved bool) string {
	if !approved {
		return "DENIED"
	}
	if isErr {
		return "FAILED"
	}
	return "SUCCEEDED"
}

func lastAssistantText(msgs []Message) string {
	for i := len(msgs) - 1; i >= 0; i-- {
		if msgs[i].Role == "assistant" {
			var parts []string
			for _, b := range msgs[i].Content {
				if b.Type == "text" && strings.TrimSpace(b.Text) != "" {
					parts = append(parts, b.Text)
				}
			}
			if len(parts) > 0 {
				return strings.Join(parts, "\n")
			}
		}
	}
	return ""
}

func truncateStr(s string, n int) string {
	r := []rune(strings.TrimSpace(s))
	if len(r) <= n {
		return string(r)
	}
	return string(r[:n]) + "…"
}
