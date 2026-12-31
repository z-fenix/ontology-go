package main

import (
	"context"
	"encoding/json"
	"fmt"
	"strconv"
	"strings"

	"github.com/charmbracelet/bubbles/spinner"
	"github.com/charmbracelet/bubbles/textinput"
	"github.com/charmbracelet/bubbles/viewport"
	tea "github.com/charmbracelet/bubbletea"
	"github.com/charmbracelet/lipgloss"

	"github.com/acme/ontology/internal/agent"
)

type streamEventMsg agent.StreamEvent
type streamClosedMsg struct{}
type errMsg struct{ err error }
type clarifyErrMsg struct{ err error }
type systemNoticeMsg string
type sessionUpdatedMsg struct{ sess *agent.Session }

type pendingApprovalView struct {
	ApprovalID string
	Kind       string
	Title      string
	Summary    string
	DiffText   string
}

type tuiModel struct {
	ctx            context.Context
	backend        cliBackend
	session        *agent.Session
	mode           agent.PermissionMode
	provider       string
	modelName      string
	showThink      bool
	busy           bool
	pending        *pendingApprovalView
	pendingClarify *agent.PendingClarification
	clarifyValues  []string
	clarifyIndex   int
	clarifyError   string
	eventsCh       <-chan agent.StreamEvent
	lastEvtID      int64
	transcript     *strings.Builder
	thinking       *strings.Builder
	streaming      *strings.Builder

	vp    viewport.Model
	input textinput.Model
	spin  spinner.Model
	width int
	ready bool
}

var (
	headerStyle = lipgloss.NewStyle().Bold(true).Foreground(lipgloss.Color("#F8FAFC")).Background(lipgloss.Color("#0F172A")).Padding(0, 1)
	modeStyle   = lipgloss.NewStyle().Bold(true).Foreground(lipgloss.Color("#0F172A")).Background(lipgloss.Color("#38BDF8")).Padding(0, 1)
	statusStyle = lipgloss.NewStyle().Foreground(lipgloss.Color("#94A3B8")).Background(lipgloss.Color("#1E293B")).Padding(0, 1)
	toolStyle   = lipgloss.NewStyle().Foreground(lipgloss.Color("#38BDF8"))
	thinkStyle  = lipgloss.NewStyle().Foreground(lipgloss.Color("#94A3B8")).Italic(true)
	errStyle    = lipgloss.NewStyle().Foreground(lipgloss.Color("#F87171")).Bold(true)
	modalStyle  = lipgloss.NewStyle().Border(lipgloss.RoundedBorder()).BorderForeground(lipgloss.Color("#F59E0B")).Padding(0, 1)
)

func newTUIModel(ctx context.Context, b cliBackend, sess *agent.Session, ch <-chan agent.StreamEvent) tuiModel {
	ti := textinput.New()
	ti.Placeholder = "输入问题或指令（/plan /mode /compact /skills /cost /fork /resume /help）..."
	ti.Focus()
	ti.CharLimit = 4000
	ti.Width = 80

	sp := spinner.New()
	sp.Spinner = spinner.Dot

	m := tuiModel{
		ctx:        ctx,
		backend:    b,
		session:    sess,
		mode:       sess.PermissionMode,
		provider:   sess.ProviderName,
		modelName:  sess.ModelName,
		eventsCh:   ch,
		transcript: &strings.Builder{},
		thinking:   &strings.Builder{},
		streaming:  &strings.Builder{},
		input:      ti,
		spin:       sp,
	}
	m.transcript.WriteString(fmt.Sprintf("已启动 Ontology AI Agent 会话 %s | 本体=%s | 模式=%s | 模型=%s\n",
		sess.SessionID, sess.Ontology, sess.PermissionMode, sess.ModelName))
	m.transcript.WriteString("输入 /help 查看全部斜杠命令，Ctrl+C 退出。\n\n")
	return m
}

func waitForEvent(ch <-chan agent.StreamEvent) tea.Cmd {
	if ch == nil {
		return nil
	}
	return func() tea.Msg {
		ev, ok := <-ch
		if !ok {
			return streamClosedMsg{}
		}
		return streamEventMsg(ev)
	}
}

func (m tuiModel) Init() tea.Cmd {
	return tea.Batch(textinput.Blink, m.spin.Tick, waitForEvent(m.eventsCh))
}

func (m tuiModel) Update(msg tea.Msg) (tea.Model, tea.Cmd) {
	var cmds []tea.Cmd

	switch msg := msg.(type) {
	case tea.WindowSizeMsg:
		m.width = msg.Width
		h := max(8, msg.Height-7)
		if !m.ready {
			m.vp = viewport.New(msg.Width, h)
			m.ready = true
		} else {
			m.vp.Width = msg.Width
			m.vp.Height = h
		}
		m.input.Width = max(20, msg.Width-4)
		m.refreshViewport()

	case spinner.TickMsg:
		var cmd tea.Cmd
		m.spin, cmd = m.spin.Update(msg)
		cmds = append(cmds, cmd)

	case streamEventMsg:
		ev := agent.StreamEvent(msg)
		if ev.EventID > m.lastEvtID {
			m.lastEvtID = ev.EventID
		}
		m.applyEvent(ev)
		m.refreshViewport()
		cmds = append(cmds, waitForEvent(m.eventsCh))

	case systemNoticeMsg:
		m.transcript.WriteString(toolStyle.Render("• "+string(msg)) + "\n")
		m.refreshViewport()

	case sessionUpdatedMsg:
		if msg.sess != nil {
			m.session = msg.sess
			m.mode = msg.sess.PermissionMode
			m.provider = msg.sess.ProviderName
			m.modelName = msg.sess.ModelName
		}

	case errMsg:
		m.busy = false
		m.transcript.WriteString(errStyle.Render("ERROR: "+msg.err.Error()) + "\n\n")
		m.refreshViewport()

	case clarifyErrMsg:
		m.busy = false
		m.clarifyError = msg.err.Error()
		m.refreshViewport()

	case tea.KeyMsg:
		if msg.Type == tea.KeyCtrlC {
			return m, tea.Quit
		}
		if msg.Type == tea.KeyCtrlT {
			m.showThink = !m.showThink
			m.refreshViewport()
			return m, nil
		}
		// Interactive structured clarification form card key handling.
		if m.pendingClarify != nil {
			pc := m.pendingClarify
			n := len(pc.Fields)
			switch msg.Type {
			case tea.KeyTab, tea.KeyDown:
				if n > 0 {
					m.clarifyIndex = (m.clarifyIndex + 1) % n
				}
				return m, nil
			case tea.KeyShiftTab, tea.KeyUp:
				if n > 0 {
					m.clarifyIndex = (m.clarifyIndex - 1 + n) % n
				}
				return m, nil
			case tea.KeyLeft, tea.KeyRight:
				if n > 0 {
					f := pc.Fields[m.clarifyIndex]
					choices := clarificationFieldChoices(f)
					if len(choices) > 0 {
						cur := m.clarifyValues[m.clarifyIndex]
						idx := 0
						for i, c := range choices {
							if c == cur {
								idx = i
								break
							}
						}
						if msg.Type == tea.KeyRight {
							idx = (idx + 1) % len(choices)
						} else {
							idx = (idx - 1 + len(choices)) % len(choices)
						}
						m.clarifyValues[m.clarifyIndex] = choices[idx]
					}
				}
				return m, nil
			case tea.KeyBackspace:
				if n > 0 && len(m.clarifyValues[m.clarifyIndex]) > 0 {
					runes := []rune(m.clarifyValues[m.clarifyIndex])
					m.clarifyValues[m.clarifyIndex] = string(runes[:len(runes)-1])
				}
				return m, nil
			case tea.KeyEnter, tea.KeyCtrlS:
				if msg.Type == tea.KeyEnter && n > 1 && m.clarifyIndex < n-1 {
					m.clarifyIndex++
					return m, nil
				}
				answers, convErr := buildClarifyAnswersFromTUI(pc.Fields, m.clarifyValues)
				if convErr != nil {
					m.clarifyError = convErr.Error()
					return m, nil
				}
				m.clarifyError = ""
				m.busy = true
				clarID := pc.ClarificationID
				m.transcript.WriteString(toolStyle.Render(fmt.Sprintf("✔ 已提交结构化补充参数 (%s)，正在恢复执行…\n", clarID)))
				m.refreshViewport()
				return m, func() tea.Msg {
					if _, err := m.backend.AnswerClarification(m.ctx, m.session.SessionID, clarID, answers, false); err != nil {
						return clarifyErrMsg{err: err}
					}
					return nil
				}
			case tea.KeyRunes:
				if n > 0 {
					m.clarifyValues[m.clarifyIndex] += string(msg.Runes)
				}
				return m, nil
			case tea.KeySpace:
				if n > 0 {
					m.clarifyValues[m.clarifyIndex] += " "
				}
				return m, nil
			}
			return m, nil
		}

		// Interactive approval modal key handling.
		if m.pending != nil {
			switch strings.ToLower(msg.String()) {
			case "y":
				app := m.pending
				m.pending = nil
				m.busy = true
				m.transcript.WriteString(toolStyle.Render(fmt.Sprintf("✔ 已批准 %s (%s)，正在执行并恢复推理…\n", app.ApprovalID, app.Title)))
				m.refreshViewport()
				return m, func() tea.Msg {
					if err := m.backend.DecideApproval(m.ctx, app.ApprovalID, true, "CLI TUI approved"); err != nil {
						return errMsg{err: err}
					}
					return nil
				}
			case "n":
				app := m.pending
				m.pending = nil
				m.busy = true
				m.transcript.WriteString(errStyle.Render(fmt.Sprintf("✘ 已拒绝 %s (%s)\n", app.ApprovalID, app.Title)))
				m.refreshViewport()
				return m, func() tea.Msg {
					if err := m.backend.DecideApproval(m.ctx, app.ApprovalID, false, "CLI TUI rejected"); err != nil {
						return errMsg{err: err}
					}
					return nil
				}
			}
			return m, nil
		}

		if msg.Type == tea.KeyEnter {
			text := strings.TrimSpace(m.input.Value())
			if text == "" {
				return m, nil
			}
			m.input.SetValue("")
			if strings.HasPrefix(text, "/") {
				return m, m.handleSlash(text)
			}
			m.busy = true
			m.streaming.Reset()
			m.thinking.Reset()
			m.transcript.WriteString(fmt.Sprintf("\n> %s\n", text))
			m.refreshViewport()
			return m, func() tea.Msg {
				if err := m.backend.SendAsync(m.ctx, m.session.SessionID, text, m.mode, m.provider, m.modelName); err != nil {
					return errMsg{err: err}
				}
				return nil
			}
		}
	}

	var cmd tea.Cmd
	m.input, cmd = m.input.Update(msg)
	cmds = append(cmds, cmd)
	if m.ready {
		m.vp, cmd = m.vp.Update(msg)
		cmds = append(cmds, cmd)
	}
	return m, tea.Batch(cmds...)
}

func (m *tuiModel) applyEvent(ev agent.StreamEvent) {
	switch ev.Type {
	case "thinking.delta":
		d, _ := ev.Payload["delta"].(string)
		m.thinking.WriteString(d)
	case "text.delta":
		d, _ := ev.Payload["delta"].(string)
		m.streaming.WriteString(d)
	case "tool.started":
		m.transcript.WriteString(toolStyle.Render(fmt.Sprintf("  ⚙ 调用工具 %v ...", ev.Payload["toolName"])) + "\n")
	case "tool.finished":
		icon := "✓"
		if isErr, _ := ev.Payload["isError"].(bool); isErr {
			icon = "✗"
		}
		m.transcript.WriteString(toolStyle.Render(fmt.Sprintf("  %s 工具 %v (%vms)", icon, ev.Payload["toolName"], ev.Payload["durationMs"])) + "\n")
	case "subagent.started":
		m.transcript.WriteString(toolStyle.Render(fmt.Sprintf("  ↳ 派发子代理 [%v] (%v)", ev.Payload["role"], ev.Payload["childSessionId"])) + "\n")
	case "subagent.finished":
		m.transcript.WriteString(toolStyle.Render(fmt.Sprintf("  ↵ 子代理 [%v] 已回报", ev.Payload["role"])) + "\n")
	case "clarification.requested":
		m.busy = false
		m.clarifyError = ""
		if raw, err := json.Marshal(ev.Payload); err == nil {
			var wrap struct {
				Clarification *agent.PendingClarification `json:"clarification"`
			}
			var pc agent.PendingClarification
			if json.Unmarshal(raw, &wrap) == nil && wrap.Clarification != nil {
				pc = *wrap.Clarification
			} else {
				_ = json.Unmarshal(raw, &pc)
			}
			if pc.ClarificationID != "" || len(pc.Fields) > 0 {
				m.pendingClarify = &pc
				m.clarifyIndex = 0
				m.clarifyValues = make([]string, len(pc.Fields))
				for i, f := range pc.Fields {
					if f.Default != nil {
						m.clarifyValues[i] = fmt.Sprint(f.Default)
					} else if choices := clarificationFieldChoices(f); len(choices) > 0 {
						m.clarifyValues[i] = choices[0]
					}
				}
			}
		}
	case "clarification.answered", "clarification.skipped":
		m.pendingClarify = nil
		m.clarifyValues = nil
		m.clarifyError = ""
	case "approval.requested":
		m.busy = false
		diffRaw, _ := json.MarshalIndent(ev.Payload["diff"], "", "  ")
		diffStr := string(diffRaw)
		if len(diffStr) > 900 {
			diffStr = diffStr[:900] + "\n..."
		}
		m.pending = &pendingApprovalView{
			ApprovalID: fmt.Sprint(ev.Payload["approvalId"]),
			Kind:       fmt.Sprint(ev.Payload["kind"]),
			Title:      fmt.Sprint(ev.Payload["title"]),
			Summary:    fmt.Sprint(ev.Payload["summary"]),
			DiffText:   diffStr,
		}
	case "turn.completed":
		if m.streaming.Len() > 0 {
			m.transcript.WriteString(m.streaming.String() + "\n\n")
			m.streaming.Reset()
		}
		if u, ok := ev.Payload["usage"].(map[string]any); ok {
			m.session.TotalInputTokens += int64(numVal(u["inputTokens"]))
			m.session.TotalOutputTokens += int64(numVal(u["outputTokens"]))
			m.session.TotalCacheReadTokens += int64(numVal(u["cacheReadTokens"]))
		}
		if cost, ok := ev.Payload["totalCostCny"]; ok {
			m.session.TotalCostCNY = numVal(cost)
		}
	case "session.completed", "session.aborted", "budget.reached", "doom_loop.stopped":
		if m.streaming.Len() > 0 {
			m.transcript.WriteString(m.streaming.String() + "\n\n")
			m.streaming.Reset()
		}
		m.busy = false
	case "session.error":
		m.busy = false
		m.transcript.WriteString(errStyle.Render(fmt.Sprintf("错误：%v\n\n", ev.Payload["error"])))
	}
}

func (m *tuiModel) handleSlash(line string) tea.Cmd {
	fields := strings.Fields(line)
	cmd := strings.ToLower(fields[0])
	arg := ""
	if len(fields) > 1 {
		arg = strings.TrimSpace(strings.Join(fields[1:], " "))
	}
	switch cmd {
	case "/quit", "/exit":
		return tea.Quit
	case "/help":
		return func() tea.Msg {
			return systemNoticeMsg("命令: /plan | /mode <plan|default|auto_safe> | /model <provider:model> | /compact | /skills | /cost | /fork | /clear | Ctrl+T 展开思考 | /quit")
		}
	case "/plan":
		if m.mode == agent.ModePlan {
			m.mode = agent.ModeDefault
		} else {
			m.mode = agent.ModePlan
		}
		return func() tea.Msg { return systemNoticeMsg("已切换权限模式为: " + string(m.mode)) }
	case "/mode":
		switch agent.PermissionMode(arg) {
		case agent.ModePlan, agent.ModeDefault, agent.ModeAutoSafe:
			m.mode = agent.PermissionMode(arg)
			return func() tea.Msg { return systemNoticeMsg("权限模式已更新为: " + arg) }
		default:
			return func() tea.Msg { return systemNoticeMsg("用法: /mode plan|default|auto_safe") }
		}
	case "/model":
		if arg == "" {
			return func() tea.Msg { return systemNoticeMsg(fmt.Sprintf("当前模型: %s / %s", m.provider, m.modelName)) }
		}
		if p, mn, ok := strings.Cut(arg, ":"); ok {
			m.provider, m.modelName = p, mn
		} else {
			m.modelName = arg
		}
		return func() tea.Msg {
			return systemNoticeMsg(fmt.Sprintf("模型已切换为: %s / %s", m.provider, m.modelName))
		}
	case "/compact":
		return func() tea.Msg {
			if err := m.backend.Compact(m.ctx, m.session.SessionID); err != nil {
				return errMsg{err: err}
			}
			return systemNoticeMsg("已生成会话上下文压缩检查点 (/compact)")
		}
	case "/skills":
		return func() tea.Msg {
			skills, err := m.backend.ListSkills(m.ctx, m.session.Ontology)
			if err != nil {
				return errMsg{err: err}
			}
			var names []string
			for _, sk := range skills {
				names = append(names, fmt.Sprintf("%s (%s)", sk.Name, sk.Description))
			}
			return systemNoticeMsg("已加载领域技能:\n  - " + strings.Join(names, "\n  - "))
		}
	case "/cost":
		return func() tea.Msg {
			return systemNoticeMsg(fmt.Sprintf("Token 账本: in=%d out=%d cacheRead=%d | 累计成本=¥%.4f",
				m.session.TotalInputTokens, m.session.TotalOutputTokens, m.session.TotalCacheReadTokens, m.session.TotalCostCNY))
		}
	case "/fork":
		return func() tea.Msg {
			forked, err := m.backend.Fork(m.ctx, m.session.SessionID)
			if err != nil {
				return errMsg{err: err}
			}
			return systemNoticeMsg("已从当前会话创建分支: " + forked.SessionID)
		}
	case "/clear":
		m.transcript.Reset()
		m.streaming.Reset()
		m.thinking.Reset()
		m.refreshViewport()
		return func() tea.Msg { return systemNoticeMsg("已清空当前屏幕视图") }
	default:
		return func() tea.Msg { return systemNoticeMsg("未知命令: " + cmd + "（输入 /help 查看帮助）") }
	}
}

func (m *tuiModel) refreshViewport() {
	if !m.ready {
		return
	}
	var view strings.Builder
	view.WriteString(m.transcript.String())
	if m.showThink && m.thinking.Len() > 0 {
		view.WriteString(thinkStyle.Render("[Thinking]\n"+m.thinking.String()) + "\n")
	}
	if m.streaming.Len() > 0 {
		view.WriteString(m.streaming.String() + "\n")
	}
	m.vp.SetContent(view.String())
	m.vp.GotoBottom()
}

func (m tuiModel) View() string {
	hdr := headerStyle.Render(fmt.Sprintf(" Ontology AI Agent  |  %s  |  Session %s ", m.session.Ontology, m.session.SessionID)) +
		" " + modeStyle.Render(strings.ToUpper(string(m.mode)))
	body := ""
	if m.ready {
		body = m.vp.View()
	}
	if m.pendingClarify != nil {
		pc := m.pendingClarify
		var fb strings.Builder
		fb.WriteString(fmt.Sprintf("? 需要补充结构化参数 (%s)\n%s\n", emptyDash(pc.TargetActionType), pc.Question))
		for i, f := range pc.Fields {
			cursor := "  "
			if i == m.clarifyIndex {
				cursor = "▸ "
			}
			reqMark := ""
			if f.Required {
				reqMark = "*"
			}
			val := ""
			if i < len(m.clarifyValues) {
				val = m.clarifyValues[i]
			}
			hint := ""
			if choices := clarificationFieldChoices(f); len(choices) > 0 {
				hint = fmt.Sprintf("  [←/→ 可选: %s]", strings.Join(choices, " | "))
			}
			fb.WriteString(fmt.Sprintf("%s%s%s (%s): [%s]%s\n", cursor, f.Label, reqMark, f.Type, val, hint))
		}
		if m.clarifyError != "" {
			fb.WriteString(errStyle.Render("校验错误: "+m.clarifyError) + "\n")
		}
		fb.WriteString("\nTab/↑↓ 切换字段 | ←/→ 切换选项 | Enter 下一项/提交 | Ctrl+S 立即提交")
		body = body + "\n" + modalStyle.Render(fb.String())
	} else if m.pending != nil {
		modal := modalStyle.Render(fmt.Sprintf(
			"⚠ 待人工审批 [%s] %s\n%s\n\n%s\n\n按 [y] 批准执行  |  按 [n] 拒绝",
			m.pending.Kind, m.pending.Title, m.pending.Summary, m.pending.DiffText))
		body = body + "\n" + modal
	}
	promptBar := m.input.View()
	if m.busy {
		promptBar = m.spin.View() + " Agent 正在推理与执行工具…（Ctrl+T 切换思考过程，Ctrl+C 退出）"
	}
	footer := statusStyle.Render(fmt.Sprintf(
		"Model: %s/%s | Tokens: in=%d out=%d cache=%d | Cost: ¥%.4f | Scenario: %s",
		m.provider, m.modelName, m.session.TotalInputTokens, m.session.TotalOutputTokens,
		m.session.TotalCacheReadTokens, m.session.TotalCostCNY, emptyDash(m.session.ActiveScenarioID)))
	return fmt.Sprintf("%s\n%s\n%s\n%s", hdr, body, promptBar, footer)
}

func numVal(v any) float64 {
	switch x := v.(type) {
	case float64:
		return x
	case int64:
		return float64(x)
	case int:
		return float64(x)
	case json.Number:
		f, _ := x.Float64()
		return f
	default:
		return 0
	}
}

func emptyDash(s string) string {
	if s == "" {
		return "none"
	}
	return s
}

func clarificationFieldChoices(f agent.ClarificationField) []string {
	if len(f.Options) > 0 {
		out := make([]string, 0, len(f.Options))
		for _, o := range f.Options {
			out = append(out, o.Value)
		}
		return out
	}
	if len(f.Enum) > 0 {
		return f.Enum
	}
	if f.Type == "boolean" {
		return []string{"true", "false"}
	}
	return nil
}

func buildClarifyAnswersFromTUI(fields []agent.ClarificationField, values []string) (map[string]any, error) {
	answers := make(map[string]any, len(fields))
	for i, f := range fields {
		raw := ""
		if i < len(values) {
			raw = strings.TrimSpace(values[i])
		}
		if raw == "" {
			if f.Required {
				return nil, fmt.Errorf("字段 %s 为必填项", f.Label)
			}
			continue
		}
		switch f.Type {
		case "integer":
			iv, err := strconv.ParseInt(raw, 10, 64)
			if err != nil {
				return nil, fmt.Errorf("字段 %s 需要整数", f.Label)
			}
			answers[f.Name] = iv
		case "number":
			fv, err := strconv.ParseFloat(raw, 64)
			if err != nil {
				return nil, fmt.Errorf("字段 %s 需要数字", f.Label)
			}
			answers[f.Name] = fv
		case "boolean":
			bv, err := strconv.ParseBool(strings.ToLower(raw))
			if err != nil {
				return nil, fmt.Errorf("字段 %s 需要 true 或 false", f.Label)
			}
			answers[f.Name] = bv
		default:
			answers[f.Name] = raw
		}
	}
	return answers, nil
}
