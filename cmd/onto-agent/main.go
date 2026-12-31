// Command onto-agent is a Claude Code-inspired CLI & Bubbletea TUI client for the Ontology AI Agent.
// It supports both interactive terminal REPL (with collapsible tools, streaming output, slash commands,
// and inline Diff/Scenario/Bash approval modals) and headless scripting (-p --output-format text|json|stream-json).
package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"os/signal"
	"path/filepath"
	"strings"
	"syscall"
	"time"

	tea "github.com/charmbracelet/bubbletea"
	"github.com/google/uuid"

	"github.com/acme/ontology/internal/agent"
	"github.com/acme/ontology/internal/auth"
	"github.com/acme/ontology/internal/omsclient"
	"github.com/acme/ontology/internal/spec"
)

// ExitWaitingClarification is the dedicated headless exit code returned when an agent turn
// suspends for structured user input via ask_clarification (resume with --session <id> --clarify '<json>').
const ExitWaitingClarification = 22

var errWaitingClarification = errors.New("session is waiting for structured clarification")

type cliBackend interface {
	CreateSession(ctx context.Context, in agent.CreateSessionInput) (*agent.Session, error)
	GetSession(ctx context.Context, sessionID string) (map[string]any, error)
	SendSync(ctx context.Context, sessionID, text string, mode agent.PermissionMode, provider, model string) (map[string]any, error)
	SendAsync(ctx context.Context, sessionID, text string, mode agent.PermissionMode, provider, model string) error
	Subscribe(ctx context.Context, sessionID string) (<-chan agent.StreamEvent, error)
	DecideApproval(ctx context.Context, approvalID string, approve bool, note string) error
	AnswerClarification(ctx context.Context, sessionID, clarificationID string, answers map[string]any, sync bool) (map[string]any, error)
	Compact(ctx context.Context, sessionID string) error
	Fork(ctx context.Context, sessionID string) (*agent.Session, error)
	ListSkills(ctx context.Context, ontology string) ([]agent.Skill, error)
}

type remoteBackend struct{ client *ServerClient }

func (r *remoteBackend) CreateSession(ctx context.Context, in agent.CreateSessionInput) (*agent.Session, error) {
	return r.client.CreateSession(ctx, in)
}
func (r *remoteBackend) GetSession(ctx context.Context, sessionID string) (map[string]any, error) {
	return r.client.GetSession(ctx, sessionID)
}
func (r *remoteBackend) SendSync(ctx context.Context, sessionID, text string, mode agent.PermissionMode, provider, model string) (map[string]any, error) {
	return r.client.SendMessage(ctx, sessionID, text, mode, provider, model, true)
}
func (r *remoteBackend) SendAsync(ctx context.Context, sessionID, text string, mode agent.PermissionMode, provider, model string) error {
	_, err := r.client.SendMessage(ctx, sessionID, text, mode, provider, model, false)
	return err
}
func (r *remoteBackend) Subscribe(ctx context.Context, sessionID string) (<-chan agent.StreamEvent, error) {
	return r.client.StreamEvents(ctx, sessionID, 0)
}
func (r *remoteBackend) DecideApproval(ctx context.Context, approvalID string, approve bool, note string) error {
	_, err := r.client.DecideApproval(ctx, approvalID, approve, note, false)
	return err
}
func (r *remoteBackend) AnswerClarification(ctx context.Context, sessionID, clarificationID string, answers map[string]any, sync bool) (map[string]any, error) {
	return r.client.AnswerClarification(ctx, sessionID, clarificationID, answers, sync)
}
func (r *remoteBackend) Compact(ctx context.Context, sessionID string) error {
	return r.client.Compact(ctx, sessionID)
}
func (r *remoteBackend) Fork(ctx context.Context, sessionID string) (*agent.Session, error) {
	return r.client.Fork(ctx, sessionID)
}
func (r *remoteBackend) ListSkills(ctx context.Context, ontology string) ([]agent.Skill, error) {
	return r.client.ListSkills(ctx, ontology)
}

type localBackend struct {
	rt     *agent.Runtime
	caller agent.Caller
}

func (l *localBackend) CreateSession(ctx context.Context, in agent.CreateSessionInput) (*agent.Session, error) {
	return l.rt.CreateSession(ctx, l.caller, in)
}
func (l *localBackend) GetSession(ctx context.Context, sessionID string) (map[string]any, error) {
	sess, err := l.rt.Store.GetSession(ctx, sessionID)
	if err != nil {
		return nil, err
	}
	return map[string]any{"session": sess, "pendingClarification": sess.PendingClarification}, nil
}
func (l *localBackend) buildSyncPayload(ctx context.Context, sess *agent.Session) map[string]any {
	msgs, _ := l.rt.Store.ListMessages(ctx, sess.SessionID)
	calls, _ := l.rt.Store.ListToolCalls(ctx, sess.SessionID)
	approvals, _ := l.rt.Store.ListApprovals(ctx, agent.ApprovalFilter{SessionID: sess.SessionID, Status: agent.ApprovalPending})
	ans := ""
	for i := len(msgs) - 1; i >= 0; i-- {
		if msgs[i].Role == "assistant" {
			for _, b := range msgs[i].Content {
				if b.Type == "text" && strings.TrimSpace(b.Text) != "" {
					ans = b.Text
					break
				}
			}
			if ans != "" {
				break
			}
		}
	}
	out := map[string]any{
		"session":   sess,
		"answer":    ans,
		"toolCalls": calls,
		"approvals": approvals,
	}
	if sess.PendingClarification != nil {
		out["pendingClarification"] = sess.PendingClarification
	}
	return out
}
func (l *localBackend) SendSync(ctx context.Context, sessionID, text string, mode agent.PermissionMode, provider, model string) (map[string]any, error) {
	sess, err := l.rt.SendMessage(ctx, l.caller, sessionID, text, mode, provider, model, false)
	if err != nil {
		return nil, err
	}
	return l.buildSyncPayload(ctx, sess), nil
}
func (l *localBackend) SendAsync(ctx context.Context, sessionID, text string, mode agent.PermissionMode, provider, model string) error {
	_, err := l.rt.SendMessage(ctx, l.caller, sessionID, text, mode, provider, model, true)
	return err
}
func (l *localBackend) Subscribe(ctx context.Context, sessionID string) (<-chan agent.StreamEvent, error) {
	return l.rt.Subscribe(ctx, sessionID, 0)
}
func (l *localBackend) DecideApproval(ctx context.Context, approvalID string, approve bool, note string) error {
	_, _, err := l.rt.DecideApproval(ctx, l.caller, approvalID, approve, note, true)
	return err
}
func (l *localBackend) AnswerClarification(ctx context.Context, sessionID, clarificationID string, answers map[string]any, sync bool) (map[string]any, error) {
	sess, _, err := l.rt.AnswerClarification(ctx, l.caller, sessionID, clarificationID, answers, !sync)
	if err != nil {
		return nil, err
	}
	return l.buildSyncPayload(ctx, sess), nil
}
func (l *localBackend) Compact(ctx context.Context, sessionID string) error {
	_, err := l.rt.CompactSession(ctx, sessionID, "CLI /compact")
	return err
}
func (l *localBackend) Fork(ctx context.Context, sessionID string) (*agent.Session, error) {
	return l.rt.Store.ForkSession(ctx, sessionID, "ags-"+strings.ReplaceAll(uuid.NewString(), "-", "")[:12], l.caller.ID, 0)
}
func (l *localBackend) ListSkills(_ context.Context, ontology string) ([]agent.Skill, error) {
	if l.rt.Skills == nil {
		return nil, nil
	}
	return l.rt.Skills.List(ontology), nil
}

// localOntologySource loads an ontology either from live OMS or from examples/<dir> when offline.
type localOntologySource struct {
	reg       *omsclient.Registry
	workspace string
}

func (s *localOntologySource) Active(ctx context.Context) (*spec.CompiledOntology, error) {
	if s.reg != nil {
		if ont, err := s.reg.Active(ctx); err == nil && ont != nil {
			return ont, nil
		}
	}
	name := omsclient.OntologyFromContext(ctx)
	dirMap := map[string]string{
		"mro":              "examples/ontology",
		"supply_chain":     "examples/supply-chain",
		"enterprise_agent": "examples/enterprise-agent",
	}
	rel := dirMap[name]
	if rel == "" {
		rel = "examples/enterprise-agent"
	}
	full := filepath.Join(s.workspace, rel)
	files, diags := spec.LoadFS(os.DirFS(full), full)
	if diags.HasErrors(false) {
		return nil, fmt.Errorf("load local ontology %s: %v", full, diags)
	}
	ont, cdiags := spec.Compile(files)
	if cdiags.HasErrors(false) {
		return nil, fmt.Errorf("compile local ontology %s: %v", full, cdiags)
	}
	return ont, nil
}

func loadLocalHooks(workspace string, chain *agent.HookChain) {
	raw, err := os.ReadFile(filepath.Join(workspace, ".ontology", "hooks.json"))
	if err != nil || len(raw) == 0 {
		return
	}
	var cfg []struct {
		Name    string          `json:"name"`
		Phase   agent.HookPhase `json:"phase"`
		Command string          `json:"command"`
	}
	if json.Unmarshal(raw, &cfg) != nil {
		return
	}
	for _, item := range cfg {
		if item.Name != "" && item.Command != "" {
			chain.Add(&agent.CommandHook{HookName: item.Name, Phase: item.Phase, Command: item.Command, Timeout: 5 * time.Second})
		}
	}
}

func main() {
	if len(os.Args) > 1 {
		switch os.Args[1] {
		case "login":
			runCLILogin(os.Args[2:])
			return
		case "logout":
			runCLILogout()
			return
		case "whoami":
			runCLIWhoami()
			return
		}
	}

	var (
		prompt       = flag.String("p", "", "Headless one-shot prompt (skips interactive TUI)")
		outputFormat = flag.String("output-format", "text", "Headless output format: text | json | stream-json")
		serverURL    = flag.String("server", envOr("ONTO_AGENT_URL", "http://127.0.0.1:8086"), "agent-service base URL")
		omsURL       = flag.String("oms", envOr("ONTO_OMS_URL", "http://127.0.0.1:8080"), "OMS URL (for --local fallback)")
		queryURL     = flag.String("query", envOr("ONTO_QUERY_URL", "http://127.0.0.1:8082"), "query-service URL (for --local)")
		actionURL    = flag.String("action", envOr("ONTO_ACTION_URL", "http://127.0.0.1:8081"), "action-service URL (for --local)")
		ontology     = flag.String("ontology", envOr("ONTO_ONTOLOGY", "enterprise_agent"), "Target ontology apiName")
		taskID       = flag.String("task", "", "Optional anchored taskId")
		mode         = flag.String("mode", "default", "Permission mode: plan | default | auto_safe")
		domain       = flag.String("domain", "dev", "Tool domain: business | dev")
		actor        = flag.String("actor", envOr("ONTO_ACTOR", "reviewer_chen"), "Authenticated actor ID (dev headers)")
		groups       = flag.String("groups", envOr("ONTO_ACTOR_GROUPS", "finance,approvers"), "Actor groups (comma-separated)")
		token        = flag.String("token", envOr("ONTO_API_TOKEN", os.Getenv("ONTO_TOKEN")), "OIDC Bearer token or Personal Access Token (onto_pat_*)")
		provider     = flag.String("provider", "", "Optional provider override (anthropic | openai | deterministic_planner)")
		model        = flag.String("model", "", "Optional model override")
		workspace    = flag.String("workspace", "", "Workspace root for dev tools (default cwd)")
		forceLocal   = flag.Bool("local", false, "Run embedded local Runtime without agent-service")
		resumeID     = flag.String("resume", "", "Resume an existing session ID")
		sessionID    = flag.String("session", "", "Existing session ID (for --clarify or resuming)")
		clarifyJSON  = flag.String("clarify", "", "Structured clarification answers JSON (with --session <id>)")
	)
	flag.Parse()

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	// Automatically load persisted CLI OIDC / PAT credentials when --token is not explicitly set.
	if strings.TrimSpace(*token) == "" {
		if tok, creds, err := auth.LoadCLIBearerToken(ctx); err == nil && tok != "" {
			*token = tok
			if creds != nil && creds.Username != "" {
				*actor = creds.Username
			}
		}
	}

	wsRoot := strings.TrimSpace(*workspace)
	if wsRoot == "" {
		wsRoot, _ = os.Getwd()
	}

	var b cliBackend
	if !*forceLocal {
		sc := newServerClient(*serverURL, *actor, *groups, *token)
		if sc.Health(ctx) {
			b = &remoteBackend{client: sc}
		}
	}
	if b == nil {
		reg := omsclient.NewRegistry(*ontology, nil, true, 3, func(ont string) omsclient.Loader {
			l := omsclient.NewHTTPLoader(*omsURL, ont)
			l.Actor = *actor
			return l
		}, nil)
		rt := agent.NewRuntime(agent.NewMemoryStore(), &localOntologySource{reg: reg, workspace: wsRoot}, agent.NewProviderRouterFromEnv(), agent.RuntimeConfig{
			QueryURL:          *queryURL,
			ActionURL:         *actionURL,
			WorkspaceRoot:     wsRoot,
			AllowDevWorkspace: *domain == "dev",
		})
		rt.Skills = agent.NewSkillRegistry(filepath.Join(wsRoot, ".ontology", "skills"), filepath.Join(wsRoot, "examples", "*", "skills"))
		loadLocalHooks(wsRoot, rt.Hooks)
		caller := agent.Caller{ID: *actor, Kind: "USER", Groups: auth.SplitList(*groups)}
		if *token != "" {
			caller.RawAuthHeader = "Bearer " + *token
		}
		b = &localBackend{rt: rt, caller: caller}
	}

	effectiveResume := strings.TrimSpace(*sessionID)
	if effectiveResume == "" {
		effectiveResume = strings.TrimSpace(*resumeID)
	}

	var sess *agent.Session
	var err error
	if effectiveResume != "" {
		sess = &agent.Session{
			SessionID:      effectiveResume,
			Ontology:       *ontology,
			TaskID:         *taskID,
			PermissionMode: agent.PermissionMode(*mode),
			ProviderName:   *provider,
			ModelName:      *model,
		}
	} else {
		if strings.TrimSpace(*clarifyJSON) != "" {
			fmt.Fprintln(os.Stderr, "error: --clarify requires --session <id> (or --resume <id>)")
			os.Exit(1)
		}
		sess, err = b.CreateSession(ctx, agent.CreateSessionInput{
			Ontology:       *ontology,
			TaskID:         *taskID,
			Surface:        agent.SurfaceCLI,
			ToolDomain:     agent.ToolDomain(*domain),
			PermissionMode: agent.PermissionMode(*mode),
			Provider:       *provider,
			Model:          *model,
		})
		if err != nil {
			fmt.Fprintf(os.Stderr, "failed to create session: %v\n", err)
			os.Exit(1)
		}
	}

	// Headless Clarification Resume Mode (--session <id> --clarify '<json>')
	if strings.TrimSpace(*clarifyJSON) != "" {
		exitCode, err := runHeadlessClarify(ctx, b, sess, *clarifyJSON, *outputFormat, os.Stdout)
		if err != nil && !errors.Is(err, errWaitingClarification) {
			fmt.Fprintf(os.Stderr, "error: %v\n", err)
		}
		if exitCode != 0 {
			os.Exit(exitCode)
		}
		return
	}

	// Headless / Scripting Mode (-p)
	if strings.TrimSpace(*prompt) != "" {
		exitCode, err := runHeadlessWithOutput(ctx, b, sess, *prompt, agent.PermissionMode(*mode), *provider, *model, *outputFormat, os.Stdout)
		if err != nil && !errors.Is(err, errWaitingClarification) {
			fmt.Fprintf(os.Stderr, "error: %v\n", err)
		}
		if exitCode != 0 {
			os.Exit(exitCode)
		}
		return
	}

	// Interactive Bubbletea TUI REPL
	evCh, err := b.Subscribe(ctx, sess.SessionID)
	if err != nil {
		fmt.Fprintf(os.Stderr, "failed to subscribe to session events: %v\n", err)
		os.Exit(1)
	}
	prog := tea.NewProgram(newTUIModel(ctx, b, sess, evCh), tea.WithAltScreen())
	if _, err := prog.Run(); err != nil {
		fmt.Fprintf(os.Stderr, "TUI error: %v\n", err)
		os.Exit(1)
	}
}

func runHeadless(ctx context.Context, b cliBackend, sess *agent.Session, prompt string, mode agent.PermissionMode, provider, model, format string) error {
	_, err := runHeadlessWithOutput(ctx, b, sess, prompt, mode, provider, model, format, os.Stdout)
	return err
}

func extractPendingClarification(res map[string]any) (any, bool) {
	if res == nil {
		return nil, false
	}
	if pc, ok := res["pendingClarification"]; ok && pc != nil {
		if raw, err := json.Marshal(pc); err == nil && string(raw) != "null" && string(raw) != "{}" {
			return pc, true
		}
	}
	if sessRaw, ok := res["session"]; ok && sessRaw != nil {
		if b, err := json.Marshal(sessRaw); err == nil {
			var s struct {
				Status               string `json:"status"`
				PendingClarification any    `json:"pendingClarification"`
			}
			if json.Unmarshal(b, &s) == nil && (s.Status == string(agent.SessionWaitingClarification) || s.PendingClarification != nil) {
				return s.PendingClarification, true
			}
		}
	}
	return nil, false
}

func parseClarifyPayload(rawJSON string) (clarificationID string, answers map[string]any, err error) {
	var parsed map[string]any
	if err := json.Unmarshal([]byte(strings.TrimSpace(rawJSON)), &parsed); err != nil {
		return "", nil, fmt.Errorf("invalid --clarify JSON: %w", err)
	}
	if len(parsed) == 0 {
		return "", nil, errors.New("--clarify JSON object must not be empty")
	}
	if inner, ok := parsed["answers"].(map[string]any); ok {
		cid, _ := parsed["clarificationId"].(string)
		return strings.TrimSpace(cid), inner, nil
	}
	cid, _ := parsed["clarificationId"].(string)
	delete(parsed, "clarificationId")
	return strings.TrimSpace(cid), parsed, nil
}

func emitHeadlessSyncResult(out io.Writer, sessionID string, res map[string]any, format string) (int, error) {
	if pc, waiting := extractPendingClarification(res); waiting {
		event := map[string]any{
			"type":          "clarification.requested",
			"sessionId":     sessionID,
			"status":        string(agent.SessionWaitingClarification),
			"clarification": pc,
		}
		enc := json.NewEncoder(out)
		if format != "stream-json" {
			enc.SetIndent("", "  ")
		}
		_ = enc.Encode(event)
		return ExitWaitingClarification, errWaitingClarification
	}
	if format == "json" {
		enc := json.NewEncoder(out)
		enc.SetIndent("", "  ")
		return 0, enc.Encode(res)
	}
	if ans, _ := res["answer"].(string); strings.TrimSpace(ans) != "" {
		fmt.Fprintln(out, ans)
		return 0, nil
	}
	if apps, ok := res["approvals"].([]any); ok && len(apps) > 0 {
		b, _ := json.MarshalIndent(map[string]any{"status": "WAITING_APPROVAL", "approvals": apps}, "", "  ")
		fmt.Fprintln(out, string(b))
		return 0, nil
	}
	bOut, _ := json.MarshalIndent(res, "", "  ")
	fmt.Fprintln(out, string(bOut))
	return 0, nil
}

func runHeadlessWithOutput(ctx context.Context, b cliBackend, sess *agent.Session, prompt string, mode agent.PermissionMode, provider, model, format string, out io.Writer) (int, error) {
	if format == "stream-json" {
		evCh, err := b.Subscribe(ctx, sess.SessionID)
		if err != nil {
			return 1, err
		}
		if err := b.SendAsync(ctx, sess.SessionID, prompt, mode, provider, model); err != nil {
			return 1, err
		}
		enc := json.NewEncoder(out)
		for ev := range evCh {
			_ = enc.Encode(ev)
			switch ev.Type {
			case "clarification.requested":
				return ExitWaitingClarification, errWaitingClarification
			case "session.completed", "session.aborted", "session.error", "approval.requested", "budget.reached", "doom_loop.stopped":
				return 0, nil
			}
		}
		return 0, nil
	}

	res, err := b.SendSync(ctx, sess.SessionID, prompt, mode, provider, model)
	if err != nil {
		return 1, err
	}
	return emitHeadlessSyncResult(out, sess.SessionID, res, format)
}

func runHeadlessClarify(ctx context.Context, b cliBackend, sess *agent.Session, rawClarify, format string, out io.Writer) (int, error) {
	cid, answers, err := parseClarifyPayload(rawClarify)
	if err != nil {
		return 1, err
	}
	if format == "stream-json" {
		evCh, err := b.Subscribe(ctx, sess.SessionID)
		if err != nil {
			return 1, err
		}
		if _, err := b.AnswerClarification(ctx, sess.SessionID, cid, answers, false); err != nil {
			return 1, err
		}
		enc := json.NewEncoder(out)
		for ev := range evCh {
			_ = enc.Encode(ev)
			switch ev.Type {
			case "clarification.requested":
				return ExitWaitingClarification, errWaitingClarification
			case "session.completed", "session.aborted", "session.error", "approval.requested", "budget.reached", "doom_loop.stopped":
				return 0, nil
			}
		}
		return 0, nil
	}

	res, err := b.AnswerClarification(ctx, sess.SessionID, cid, answers, true)
	if err != nil {
		return 1, err
	}
	return emitHeadlessSyncResult(out, sess.SessionID, res, format)
}

func envOr(k, d string) string {
	if v := strings.TrimSpace(os.Getenv(k)); v != "" {
		return v
	}
	return d
}
