package agent

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/google/uuid"

	"github.com/acme/ontology/internal/spec"
	"github.com/acme/ontology/internal/tenant"
)

// ToolAskClarification is the built-in controlled tool that pauses a session to collect
// missing required business parameters via a typed structured form.
const ToolAskClarification = "ask_clarification"

// ClarificationOptionsSource describes a dynamic permission-filtered dropdown backed by an ObjectType.
type ClarificationOptionsSource struct {
	ObjectType    string         `json:"objectType"`
	ValueProperty string         `json:"valueProperty,omitempty"`
	LabelProperty string         `json:"labelProperty,omitempty"`
	Where         map[string]any `json:"where,omitempty"`
	Limit         int            `json:"limit,omitempty"`
}

// ClarificationOption is one authorized selectable option hydrated for a dynamic dropdown field.
type ClarificationOption struct {
	Value string `json:"value"`
	Label string `json:"label"`
}

// ClarificationField defines one typed input field inside an in-session clarification prompt.
type ClarificationField struct {
	Name        string                      `json:"name"`
	Label       string                      `json:"label"`
	Description string                      `json:"description,omitempty"`
	Type        string                      `json:"type"` // string | integer | number | boolean | date | timestamp | enum | objectRef
	Required    bool                        `json:"required"`
	Default     any                         `json:"default,omitempty"`
	Enum        []string                    `json:"enum,omitempty"`
	OptionsFrom *ClarificationOptionsSource `json:"optionsFrom,omitempty"`
	Options     []ClarificationOption       `json:"options,omitempty"`
	Min         *float64                    `json:"min,omitempty"`
	Max         *float64                    `json:"max,omitempty"`
	Pattern     string                      `json:"pattern,omitempty"`
}

// PendingClarification stores the active structured parameter prompt while a session is suspended.
type PendingClarification struct {
	ClarificationID  string               `json:"clarificationId"`
	SessionID        string               `json:"sessionId"`
	TurnID           string               `json:"turnId"`
	CallID           string               `json:"callId"`
	TargetActionType string               `json:"targetActionType,omitempty"`
	TargetToolName   string               `json:"targetToolName,omitempty"`
	Question         string               `json:"question"`
	Fields           []ClarificationField `json:"fields"`
	CreatedAt        time.Time            `json:"createdAt"`
}

// ClarificationValidationError carries structured field-level validation failures (HTTP 422).
type ClarificationValidationError struct {
	FieldErrors map[string]string
}

func (e *ClarificationValidationError) Error() string {
	return fmt.Sprintf("clarification answers failed validation on %d field(s)", len(e.FieldErrors))
}

func buildPendingClarification(
	ctx context.Context,
	rt *Runtime,
	ont *spec.CompiledOntology,
	sess *Session,
	caller Caller,
	turnID string,
	call ContentBlock,
) *PendingClarification {
	args := call.ToolInput
	question := strings.TrimSpace(strArg(args, "question"))
	targetAction := strings.TrimSpace(strArg(args, "targetActionType"))
	targetTool := strings.TrimSpace(strArg(args, "targetToolName"))
	if targetTool == "" && targetAction != "" {
		targetTool = "action_" + targetAction
	}

	var fields []ClarificationField
	if rawFields, ok := args["fields"]; ok && rawFields != nil {
		if b, err := json.Marshal(rawFields); err == nil {
			_ = json.Unmarshal(b, &fields)
		}
	}

	// Auto-derive missing required non-default parameters from targetActionType when fields omitted.
	if len(fields) == 0 && targetAction != "" && ont != nil {
		if at := ont.ActionTypes[targetAction]; at != nil {
			for _, pn := range at.ParamOrder {
				p := at.Parameters[pn]
				if p == nil || !p.Required || p.Default != nil {
					continue
				}
				fields = append(fields, clarificationFieldFromActionParam(p))
			}
		}
	}
	// Enrich any declared field with ActionParam constraints / optionsFrom when targeting an ActionType.
	if targetAction != "" && ont != nil {
		if at := ont.ActionTypes[targetAction]; at != nil {
			for i := range fields {
				if p := at.Parameters[fields[i].Name]; p != nil {
					if fields[i].Label == "" {
						fields[i].Label = firstNonEmptyClarify(p.DisplayName, p.APIName)
					}
					if len(fields[i].Enum) == 0 && len(p.Constraints.Enum) > 0 {
						fields[i].Enum = append([]string(nil), p.Constraints.Enum...)
					}
					if fields[i].Min == nil && p.Constraints.Min != nil {
						v := *p.Constraints.Min
						fields[i].Min = &v
					}
					if fields[i].Max == nil && p.Constraints.Max != nil {
						v := *p.Constraints.Max
						fields[i].Max = &v
					}
					if fields[i].Pattern == "" && p.Constraints.Regex != nil && *p.Constraints.Regex != "" {
						fields[i].Pattern = *p.Constraints.Regex
					}
					if fields[i].OptionsFrom == nil && p.Type.Kind == spec.KindObjectRef && p.Type.ObjectType != "" {
						fields[i].OptionsFrom = &ClarificationOptionsSource{
							ObjectType: p.Type.ObjectType,
							Limit:      30,
						}
					}
				}
			}
		}
	}

	if len(fields) == 0 {
		fields = []ClarificationField{{
			Name:     "response",
			Label:    "Response",
			Type:     "string",
			Required: true,
		}}
	}
	if question == "" {
		if targetAction != "" {
			question = fmt.Sprintf("Please provide the required parameters for %s before continuing.", targetAction)
		} else {
			question = "Please provide the missing information below to continue."
		}
	}

	// Normalize field defaults & hydrate optionsFrom dropdowns strictly under caller permissions.
	backend := rt.backendFor(sess.Ontology)
	hdrs := caller.Headers(sess.ActiveScenarioID)
	for i := range fields {
		f := &fields[i]
		f.Name = strings.TrimSpace(f.Name)
		if f.Label == "" {
			f.Label = f.Name
		}
		f.Type = normalizeClarificationFieldType(f.Type, f.Enum, f.OptionsFrom)
		if f.OptionsFrom != nil && strings.TrimSpace(f.OptionsFrom.ObjectType) != "" && len(f.Options) == 0 && rt.Config.QueryURL != "" {
			f.Options = hydrateClarificationOptions(ctx, ont, sess, backend, hdrs, f.OptionsFrom)
		}
	}

	return &PendingClarification{
		ClarificationID:  "clr-" + strings.ReplaceAll(uuid.NewString(), "-", "")[:10],
		SessionID:        sess.SessionID,
		TurnID:           turnID,
		CallID:           call.ToolUseID,
		TargetActionType: targetAction,
		TargetToolName:   targetTool,
		Question:         question,
		Fields:           fields,
		CreatedAt:        time.Now().UTC(),
	}
}

func clarificationFieldFromActionParam(p *spec.ActionParam) ClarificationField {
	var regexPattern string
	if p.Constraints.Regex != nil {
		regexPattern = *p.Constraints.Regex
	}
	f := ClarificationField{
		Name:     p.APIName,
		Label:    firstNonEmptyClarify(p.DisplayName, p.APIName),
		Required: p.Required,
		Default:  p.Default,
		Min:      p.Constraints.Min,
		Max:      p.Constraints.Max,
		Pattern:  regexPattern,
	}
	if len(p.Constraints.Enum) > 0 {
		f.Type = "enum"
		f.Enum = append([]string(nil), p.Constraints.Enum...)
	} else if p.Type.Kind == spec.KindObjectRef {
		f.Type = "objectRef"
		f.OptionsFrom = &ClarificationOptionsSource{
			ObjectType: p.Type.ObjectType,
			Limit:      30,
		}
	} else {
		switch p.Type.Base {
		case spec.TInteger, spec.TLong:
			f.Type = "integer"
		case spec.TDouble, spec.TDecimal:
			f.Type = "number"
		case spec.TBoolean:
			f.Type = "boolean"
		case spec.TDate:
			f.Type = "date"
		case spec.TTimestamp:
			f.Type = "timestamp"
		default:
			f.Type = "string"
		}
	}
	return f
}

func normalizeClarificationFieldType(raw string, enumVals []string, optSrc *ClarificationOptionsSource) string {
	t := strings.ToLower(strings.TrimSpace(raw))
	switch t {
	case "string", "integer", "number", "boolean", "date", "timestamp", "enum", "objectref":
		if t == "objectref" {
			return "objectRef"
		}
		return t
	case "int", "long":
		return "integer"
	case "double", "float", "decimal":
		return "number"
	case "bool":
		return "boolean"
	}
	if len(enumVals) > 0 {
		return "enum"
	}
	if optSrc != nil && strings.TrimSpace(optSrc.ObjectType) != "" {
		return "objectRef"
	}
	return "string"
}

func hydrateClarificationOptions(
	ctx context.Context,
	ont *spec.CompiledOntology,
	sess *Session,
	backend interface {
		Search(ctx context.Context, h http.Header, typ string, body map[string]any) (map[string]any, error)
	},
	hdrs http.Header,
	src *ClarificationOptionsSource,
) []ClarificationOption {
	if src == nil || strings.TrimSpace(src.ObjectType) == "" {
		return nil
	}
	if err := objectTypeAllowedByAgent(ont, sess, src.ObjectType); err != nil {
		return nil
	}
	limit := src.Limit
	if limit <= 0 || limit > 50 {
		limit = 30
	}
	body := map[string]any{"pageSize": limit}
	if len(src.Where) > 0 {
		body["where"] = src.Where
	}
	out, err := backend.Search(ctx, hdrs, src.ObjectType, body)
	if err != nil || out == nil {
		return nil
	}
	rows, _ := out["data"].([]any)
	if len(rows) == 0 {
		return nil
	}
	valProp := strings.TrimSpace(src.ValueProperty)
	lblProp := strings.TrimSpace(src.LabelProperty)
	if ont != nil {
		if ot := ont.ObjectTypes[src.ObjectType]; ot != nil {
			if lblProp == "" {
				lblProp = ot.TitleProperty
			}
		}
	}
	opts := make([]ClarificationOption, 0, len(rows))
	for _, rawRow := range rows {
		m, ok := rawRow.(map[string]any)
		if !ok {
			continue
		}
		pk, _ := m["pk"].(string)
		props, _ := m["properties"].(map[string]any)
		val := pk
		if valProp != "" && props != nil {
			if pv, ok := props[valProp]; ok && pv != nil && strings.TrimSpace(fmt.Sprint(pv)) != "" {
				val = strings.TrimSpace(fmt.Sprint(pv))
			}
		}
		if val == "" {
			continue
		}
		label := val
		if lblProp != "" && props != nil {
			if lv, ok := props[lblProp]; ok && lv != nil && strings.TrimSpace(fmt.Sprint(lv)) != "" {
				ls := strings.TrimSpace(fmt.Sprint(lv))
				if ls != val {
					label = fmt.Sprintf("%s · %s", val, ls)
				}
			}
		}
		opts = append(opts, ClarificationOption{Value: val, Label: label})
	}
	return opts
}

// ValidateClarificationAnswers coerces and validates user-submitted answers against pc.Fields.
func ValidateClarificationAnswers(pc *PendingClarification, rawAnswers map[string]any) (map[string]any, error) {
	if pc == nil {
		return nil, errors.New("no pending clarification")
	}
	cleaned := map[string]any{}
	fieldErrs := map[string]string{}

	for _, f := range pc.Fields {
		val, exists := rawAnswers[f.Name]
		empty := !exists || val == nil || (strings.TrimSpace(fmt.Sprint(val)) == "")
		if empty {
			if f.Default != nil {
				cleaned[f.Name] = f.Default
				continue
			}
			if f.Required {
				fieldErrs[f.Name] = fmt.Sprintf("field %q is required", f.Name)
			}
			continue
		}

		switch f.Type {
		case "integer":
			n, ok := coerceClarifyInt(val)
			if !ok {
				fieldErrs[f.Name] = fmt.Sprintf("field %q must be an integer", f.Name)
				continue
			}
			if f.Min != nil && float64(n) < *f.Min {
				fieldErrs[f.Name] = fmt.Sprintf("field %q must be >= %v", f.Name, *f.Min)
				continue
			}
			if f.Max != nil && float64(n) > *f.Max {
				fieldErrs[f.Name] = fmt.Sprintf("field %q must be <= %v", f.Name, *f.Max)
				continue
			}
			cleaned[f.Name] = n

		case "number":
			num, ok := toFloatVal(val)
			if !ok {
				if parsed, err := strconv.ParseFloat(strings.TrimSpace(fmt.Sprint(val)), 64); err == nil {
					num, ok = parsed, true
				}
			}
			if !ok {
				fieldErrs[f.Name] = fmt.Sprintf("field %q must be a number", f.Name)
				continue
			}
			if f.Min != nil && num < *f.Min {
				fieldErrs[f.Name] = fmt.Sprintf("field %q must be >= %v", f.Name, *f.Min)
				continue
			}
			if f.Max != nil && num > *f.Max {
				fieldErrs[f.Name] = fmt.Sprintf("field %q must be <= %v", f.Name, *f.Max)
				continue
			}
			cleaned[f.Name] = num

		case "boolean":
			switch b := val.(type) {
			case bool:
				cleaned[f.Name] = b
			default:
				ls := strings.ToLower(strings.TrimSpace(fmt.Sprint(val)))
				switch ls {
				case "true", "1", "yes":
					cleaned[f.Name] = true
				case "false", "0", "no":
					cleaned[f.Name] = false
				default:
					fieldErrs[f.Name] = fmt.Sprintf("field %q must be a boolean", f.Name)
				}
			}

		case "date":
			s := strings.TrimSpace(fmt.Sprint(val))
			if _, err := time.Parse("2006-01-02", s); err != nil {
				fieldErrs[f.Name] = fmt.Sprintf("field %q must be an ISO date (YYYY-MM-DD)", f.Name)
				continue
			}
			cleaned[f.Name] = s

		case "timestamp":
			s := strings.TrimSpace(fmt.Sprint(val))
			if _, err := time.Parse(time.RFC3339, s); err != nil {
				fieldErrs[f.Name] = fmt.Sprintf("field %q must be an RFC3339 timestamp", f.Name)
				continue
			}
			cleaned[f.Name] = s

		default:
			s := strings.TrimSpace(fmt.Sprint(val))
			if len(f.Enum) > 0 {
				matched := ""
				for _, allowed := range f.Enum {
					if strings.EqualFold(s, allowed) {
						matched = allowed
						break
					}
				}
				if matched == "" {
					fieldErrs[f.Name] = fmt.Sprintf("field %q must be one of [%s]", f.Name, strings.Join(f.Enum, ", "))
					continue
				}
				s = matched
			}
			if f.Pattern != "" {
				re, rerr := regexp.Compile(f.Pattern)
				if rerr == nil && !re.MatchString(s) {
					fieldErrs[f.Name] = fmt.Sprintf("field %q does not match required pattern %q", f.Name, f.Pattern)
					continue
				}
			}
			cleaned[f.Name] = s
		}
	}

	if len(fieldErrs) > 0 {
		return nil, &ClarificationValidationError{FieldErrors: fieldErrs}
	}
	return cleaned, nil
}

func coerceClarifyInt(v any) (int64, bool) {
	switch x := v.(type) {
	case int:
		return int64(x), true
	case int64:
		return x, true
	case float64:
		if float64(int64(x)) == x {
			return int64(x), true
		}
		return 0, false
	case json.Number:
		if n, err := x.Int64(); err == nil {
			return n, true
		}
		return 0, false
	default:
		n, err := strconv.ParseInt(strings.TrimSpace(fmt.Sprint(v)), 10, 64)
		return n, err == nil
	}
}

func firstNonEmptyClarify(vals ...string) string {
	for _, s := range vals {
		if strings.TrimSpace(s) != "" {
			return strings.TrimSpace(s)
		}
	}
	return ""
}

// closeOpenQuestions ends the questions of a session whose user sent a message instead of filling in the form, which
// may be all their client offers. Model APIs refuse a history in which a tool call has no result, so each question gets
// one. The history decides what is open: a forked session has the question without being the one that waits for it, and
// a compacted session no longer has the call.
func (rt *Runtime) closeOpenQuestions(ctx context.Context, sess *Session) error {
	msgs, err := rt.Store.ListMessages(ctx, sess.SessionID)
	if err != nil {
		return err
	}
	result := string(mustJSON(map[string]any{
		"status":  "SKIPPED",
		"message": "The user did not fill in the form and sent the next message instead. It may contain the answer.",
	}))
	var open []ContentBlock
	var turnID string
	for _, m := range EffectiveHistory(msgs) {
		for _, b := range m.Content {
			switch {
			case b.Type == "tool_use" && b.ToolName == ToolAskClarification:
				open = append(open, ContentBlock{Type: "tool_result", ToolUseID: b.ToolUseID, ToolName: b.ToolName, ToolOutput: result})
				turnID = m.TurnID
			case b.Type == "tool_result":
				open = slices.DeleteFunc(open, func(q ContentBlock) bool { return q.ToolUseID == b.ToolUseID })
			}
		}
	}
	if len(open) > 0 {
		if err := rt.Store.AppendMessage(ctx, &Message{SessionID: sess.SessionID, TurnID: turnID, Role: "tool", Content: open}); err != nil {
			return err
		}
	}

	pc := sess.PendingClarification
	if pc == nil {
		return nil
	}
	sess.PendingClarification = nil
	if err := rt.Store.SaveToolCall(ctx, &ToolCallRecord{
		CallID:        pc.CallID,
		SessionID:     sess.SessionID,
		TurnID:        pc.TurnID,
		ToolName:      ToolAskClarification,
		Arguments:     map[string]any{"question": pc.Question, "targetActionType": pc.TargetActionType},
		Decision:      "DENIED",
		Status:        "DENIED",
		ResultSummary: truncateStr(result, 240),
	}); err != nil {
		return err
	}
	sess.Status = SessionRunning
	if err := rt.Store.UpdateSession(ctx, sess); err != nil {
		return err
	}
	rt.emit(ctx, sess.SessionID, "clarification.skipped", map[string]any{"clarificationId": pc.ClarificationID})
	return nil
}

// AnswerClarification validates structured clarification answers, feeds the tool_result back into
// the suspended session, and resumes the agentic loop in the same session context.
func (rt *Runtime) AnswerClarification(
	ctx context.Context,
	caller Caller,
	sessionID string,
	clarificationID string,
	answers map[string]any,
	asyncResume bool,
) (*Session, map[string]any, error) {
	if caller.OrgID != "" {
		ctx = tenant.WithOrg(ctx, caller.OrgID)
	}
	sess, err := rt.Store.GetSession(ctx, sessionID)
	if err != nil {
		return nil, nil, err
	}
	if err := rt.ownSession(caller, sess); err != nil {
		return nil, nil, err
	}
	if sess.Status != SessionWaitingClarification || sess.PendingClarification == nil {
		return nil, nil, &LogicError{
			Status:  http.StatusConflict,
			Code:    "SESSION_NOT_WAITING_CLARIFICATION",
			Message: fmt.Sprintf("session %s is not awaiting structured clarification (status=%s)", sessionID, sess.Status),
		}
	}
	pc := sess.PendingClarification
	if cid := strings.TrimSpace(clarificationID); cid != "" && cid != pc.ClarificationID {
		return nil, nil, &LogicError{
			Status:  http.StatusConflict,
			Code:    "CLARIFICATION_ID_MISMATCH",
			Message: fmt.Sprintf("expected clarificationId %q, got %q", pc.ClarificationID, cid),
		}
	}
	validated, verr := ValidateClarificationAnswers(pc, answers)
	if verr != nil {
		return nil, nil, verr
	}

	toolPayload := map[string]any{
		"clarificationId":  pc.ClarificationID,
		"status":           "ANSWERED",
		"targetActionType": pc.TargetActionType,
		"answers":          validated,
	}
	rawJSON := string(mustJSON(toolPayload))
	_ = rt.Store.SaveToolCall(ctx, &ToolCallRecord{
		CallID:        pc.CallID,
		SessionID:     sess.SessionID,
		TurnID:        pc.TurnID,
		ToolName:      ToolAskClarification,
		Arguments:     map[string]any{"question": pc.Question, "targetActionType": pc.TargetActionType},
		Decision:      "AUTO_ALLOW",
		Status:        "SUCCEEDED",
		ResultSummary: truncateStr(rawJSON, 240),
	})
	_ = rt.Store.AppendMessage(ctx, &Message{
		SessionID: sess.SessionID,
		TurnID:    pc.TurnID,
		Role:      "tool",
		Content: []ContentBlock{{
			Type:       "tool_result",
			ToolUseID:  pc.CallID,
			ToolName:   ToolAskClarification,
			ToolOutput: rawJSON,
			IsError:    false,
		}},
	})

	sess.PendingClarification = nil
	sess.Status = SessionRunning
	if err := rt.Store.UpdateSession(ctx, sess); err != nil {
		return nil, nil, err
	}
	rt.emit(ctx, sess.SessionID, "clarification.answered", map[string]any{
		"clarificationId": pc.ClarificationID,
		"answers":         validated,
	})

	if asyncResume {
		rt.resume(ctx, sess, caller, true)
		return sess, toolPayload, nil
	}
	err = rt.runLoop(ctx, sess, caller)
	updated, _ := rt.Store.GetSession(ctx, sess.SessionID)
	if updated != nil {
		sess = updated
	}
	return sess, toolPayload, err
}
