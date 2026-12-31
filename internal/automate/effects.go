package automate

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"time"

	"github.com/google/cel-go/cel"
	"github.com/google/cel-go/common/ast"
	"github.com/google/cel-go/common/operators"

	"github.com/acme/ontology/internal/action"
	"github.com/acme/ontology/internal/auth"
	"github.com/acme/ontology/internal/notify"
	"github.com/acme/ontology/internal/platform/apperr"
	"github.com/acme/ontology/internal/spec"
	"github.com/acme/ontology/internal/tenant"
)

// FunctionInvoker executes a declared read-only FunctionType or AIP Logic function on behalf of an automation step.
type FunctionInvoker interface {
	InvokeFunction(ctx context.Context, ontology, automation, functionName string, params map[string]any) (any, error)
}

// DossierDeliveryRequest asks for one dossier about an object for each recipient.
type DossierDeliveryRequest struct {
	ReportID      string         `json:"-"`
	ParameterName string         `json:"parameterName,omitempty"`
	ObjectPK      string         `json:"objectPk"`
	ObjectType    string         `json:"objectType,omitempty"`
	Parameters    map[string]any `json:"parameters,omitempty"`
	Justification string         `json:"justification,omitempty"`
	Recipients    []string       `json:"recipients"`
	// DeliveryKey names the delivery: a repeated request does not make the dossiers again.
	DeliveryKey string `json:"deliveryKey"`
}

// DossierDelivery says who got a dossier. query-service stored the files and told the recipients.
type DossierDelivery struct {
	DossierJobID string `json:"dossierJobId"`
	Snapshots    []struct {
		RecipientID string `json:"recipientId"`
	} `json:"snapshots"`
	SkippedRecipients []struct {
		RecipientID string `json:"recipientId"`
		ErrorCode   string `json:"errorCode"`
	} `json:"skippedRecipients"`
}

// output is what later steps see as steps.<id>.output.
func (d *DossierDelivery) output() map[string]any {
	got, skipped := []any{}, []any{}
	for _, sn := range d.Snapshots {
		got = append(got, sn.RecipientID)
	}
	for _, sk := range d.SkippedRecipients {
		skipped = append(skipped, sk.RecipientID)
	}
	return map[string]any{"dossierJobId": d.DossierJobID, "recipients": got, "skippedRecipients": skipped}
}

// DossierDeliverer has query-service make and store the dossiers of an automation step.
type DossierDeliverer interface {
	DeliverDossier(ctx context.Context, ontology, automation string, req DossierDeliveryRequest) (*DossierDelivery, error)
}

// StepNotifier delivers governed notifications emitted by `notify` steps or digest bucket flushes.
type StepNotifier interface {
	NotifyStep(ctx context.Context, ontology, automation string, step spec.AutomationNotifyStep, msg StepMessage) error
}

// StepMessage is the rendered text of a notification.
type StepMessage struct {
	Subject, Body string
	// DedupeKey, if set, names the notification: a recipient who already got it does not get it again.
	DedupeKey string
}

// HTTPFunctionInvoker invokes query-service's POST /api/v1/ontologies/{ont}/functions/{fn}/execute endpoint.
// Any 503 LLM_PROVIDER_NOT_CONFIGURED response is preserved as *apperr.Error so the step fails closed into retry/DLQ.
type HTTPFunctionInvoker struct {
	BaseURL string
	Tokens  *auth.RequesterTokens
	Client  *http.Client

	mu      sync.Mutex
	headers map[[3]string]string // Authorization headers by organization, ontology and automation
}

// authorization returns the Authorization header of an automation, which is empty in development mode.
func (h *HTTPFunctionInvoker) authorization(ctx context.Context, ontology, automation string) (string, error) {
	key := [3]string{tenant.OrgFrom(ctx), ontology, automation}
	h.mu.Lock()
	header := h.headers[key]
	h.mu.Unlock()
	if auth.Outlives(header, time.Minute) {
		return header, nil
	}
	header, err := h.Tokens.AutomationHeader(ctx, ontology, automation)
	if errors.Is(err, auth.ErrRequesterRefused) {
		return "", apperr.New(http.StatusForbidden, "PERMISSION_DENIED", "automation %s: %v", automation, err)
	}
	if err != nil {
		return "", apperr.New(http.StatusServiceUnavailable, "FUNCTION_UNAVAILABLE", "automation %s: %v", automation, err)
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.headers == nil {
		h.headers = map[[3]string]string{}
	}
	h.headers[key] = header
	return header, nil
}

// InvokeFunction calls query-service to evaluate a declared FunctionType or AIP Logic function. The function runs as the
// automation, like its action steps, and reads what the automation was granted.
func (h *HTTPFunctionInvoker) InvokeFunction(ctx context.Context, ontology, automation, functionName string, params map[string]any) (any, error) {
	base := strings.TrimRight(strings.TrimSpace(h.BaseURL), "/")
	if base == "" {
		return nil, apperr.New(http.StatusServiceUnavailable, "FUNCTION_UNAVAILABLE", "query-service URL (ONTO_QUERY_URL) is not configured for automation functionCall")
	}
	cli := h.Client
	if cli == nil {
		cli = &http.Client{Timeout: 30 * time.Second}
	}
	if params == nil {
		params = map[string]any{}
	}
	body, err := json.Marshal(map[string]any{"parameters": params})
	if err != nil {
		return nil, err
	}
	endpoint := fmt.Sprintf("%s/api/v1/ontologies/%s/functions/%s/execute", base, ontology, functionName)
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint, bytes.NewReader(body))
	if err != nil {
		return nil, err
	}
	req.Header.Set("Content-Type", "application/json")
	header, err := h.authorization(ctx, ontology, automation)
	if err != nil {
		return nil, err
	}
	if header != "" {
		req.Header.Set("Authorization", header)
	} else {
		req.Header.Set("X-Actor", auth.AutomationIDPrefix+automation)
		req.Header.Set("X-Actor-Kind", auth.KindService)
	}
	req.Header.Set(tenant.OrgHeader, tenant.OrgFrom(ctx))

	resp, err := cli.Do(req)
	if err != nil {
		return nil, apperr.New(http.StatusServiceUnavailable, "FUNCTION_UNAVAILABLE", "function %s call failed: %v", functionName, err)
	}
	defer resp.Body.Close()
	raw, _ := io.ReadAll(io.LimitReader(resp.Body, 4<<20))
	if resp.StatusCode >= 300 {
		return nil, queryServiceError(resp.StatusCode, raw)
	}
	var out struct {
		Result any `json:"result"`
		Output any `json:"output"`
		Value  any `json:"value"`
	}
	if err := json.Unmarshal(raw, &out); err != nil {
		return string(raw), nil
	}
	if out.Result != nil {
		return out.Result, nil
	}
	if out.Output != nil {
		return out.Output, nil
	}
	return out.Value, nil
}

// DeliverDossier calls query-service's POST /api/v1/ontologies/{ont}/reports/{reportId}/dossier-deliveries endpoint.
func (h *HTTPFunctionInvoker) DeliverDossier(ctx context.Context, ontology, automation string, delivery DossierDeliveryRequest) (*DossierDelivery, error) {
	base := strings.TrimRight(strings.TrimSpace(h.BaseURL), "/")
	if base == "" {
		return nil, apperr.New(http.StatusServiceUnavailable, "DOSSIER_UNAVAILABLE", "query-service URL (ONTO_QUERY_URL) is not configured for automation generateDossier")
	}
	cli := h.Client
	if cli == nil {
		cli = &http.Client{Timeout: 60 * time.Second}
	}
	body, err := json.Marshal(delivery)
	if err != nil {
		return nil, err
	}
	endpoint := fmt.Sprintf("%s/api/v1/ontologies/%s/reports/%s/dossier-deliveries", base, ontology, url.PathEscape(delivery.ReportID))
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint, bytes.NewReader(body))
	if err != nil {
		return nil, err
	}
	req.Header.Set("Content-Type", "application/json")
	header, err := h.authorization(ctx, ontology, automation)
	if err != nil {
		return nil, err
	}
	if header != "" {
		req.Header.Set("Authorization", header)
	} else {
		req.Header.Set("X-Actor", auth.AutomationIDPrefix+automation)
		req.Header.Set("X-Actor-Kind", auth.KindService)
	}
	req.Header.Set(tenant.OrgHeader, tenant.OrgFrom(ctx))

	resp, err := cli.Do(req)
	if err != nil {
		return nil, apperr.New(http.StatusServiceUnavailable, "DOSSIER_UNAVAILABLE", "generateDossier %s failed: %v", delivery.ReportID, err)
	}
	defer resp.Body.Close()
	raw, err := io.ReadAll(io.LimitReader(resp.Body, 4<<20))
	if resp.StatusCode >= 300 {
		return nil, queryServiceError(resp.StatusCode, raw)
	}
	var out DossierDelivery
	if err == nil {
		err = json.Unmarshal(raw, &out)
	}
	if err != nil {
		return nil, apperr.New(http.StatusBadGateway, "DOSSIER_UNAVAILABLE", "generateDossier %s: unreadable answer: %v", delivery.ReportID, err)
	}
	return &out, nil
}

// queryServiceError is the error in an answer of query-service.
func queryServiceError(status int, raw []byte) error {
	var apiErr struct {
		ErrorCode string `json:"errorCode"`
		Code      string `json:"code"`
		Message   string `json:"message"`
	}
	_ = json.Unmarshal(raw, &apiErr)
	code := strings.TrimSpace(apiErr.ErrorCode)
	if code == "" {
		code = strings.TrimSpace(apiErr.Code)
	}
	if code == "" {
		code = fmt.Sprintf("HTTP_%d", status)
	}
	msg := strings.TrimSpace(apiErr.Message)
	if msg == "" {
		msg = strings.TrimSpace(string(raw))
	}
	return apperr.New(status, code, "%s", msg)
}

// ServiceStepNotifier delivers automation notify steps through the platform notification center.
type ServiceStepNotifier struct {
	Service *notify.Service
}

// NotifyStep persists in-app / configured channel notifications for recipients.
func (s *ServiceStepNotifier) NotifyStep(ctx context.Context, ontology, automation string, step spec.AutomationNotifyStep, msg StepMessage) error {
	if s == nil || s.Service == nil {
		slog.InfoContext(ctx, "automate: notify step (log-only)", "ontology", ontology, "automation", automation, "channel", step.Channel, "recipients", step.Recipients, "subject", msg.Subject)
		return nil
	}
	recips := step.Recipients
	if len(recips) == 0 {
		recips = []string{"ops"}
	}
	_, err := s.Service.Emit(ctx, notify.Event{
		Ontology:       ontology,
		Category:       notify.CategoryActionNotify,
		Severity:       notify.SeverityInfo,
		Title:          msg.Subject,
		Body:           msg.Body,
		DedupeKey:      msg.DedupeKey,
		ResourceKind:   "automation",
		ResourceID:     automation,
		RequesterID:    "automation:" + automation,
		RecipientUsers: recips,
	})
	return err
}

var (
	stepWhenOnce sync.Once
	stepWhenEnv  *cel.Env
	stepWhenErr  error
	stepWhenMu   sync.RWMutex
	stepWhenPrgs = map[string]cel.Program{}
)

func evalStepWhen(expr string, vars map[string]any, steps map[string]any) (bool, error) {
	if strings.TrimSpace(expr) == "" {
		return true, nil
	}
	stepWhenOnce.Do(func() {
		changedMacro := cel.GlobalMacro("changed", 1, func(eh cel.MacroExprFactory, _ ast.Expr, args []ast.Expr) (ast.Expr, *cel.Error) {
			return eh.NewCall(operators.In, args[0], eh.NewIdent("changedFields")), nil
		})
		stepWhenEnv, stepWhenErr = cel.NewEnv(
			cel.Variable("object", cel.MapType(cel.StringType, cel.DynType)),
			cel.Variable("previous", cel.MapType(cel.StringType, cel.DynType)),
			cel.Variable("changedFields", cel.ListType(cel.StringType)),
			cel.Variable("source", cel.StringType),
			cel.Variable("steps", cel.MapType(cel.StringType, cel.DynType)),
			cel.Macros(changedMacro),
		)
	})
	if stepWhenErr != nil {
		return false, stepWhenErr
	}
	stepWhenMu.RLock()
	prg, ok := stepWhenPrgs[expr]
	stepWhenMu.RUnlock()
	if !ok {
		parsed, iss := stepWhenEnv.Compile(expr)
		if iss != nil && iss.Err() != nil {
			return false, fmt.Errorf("when expression %q does not compile: %w", expr, iss.Err())
		}
		p, err := stepWhenEnv.Program(parsed)
		if err != nil {
			return false, err
		}
		prg = p
		stepWhenMu.Lock()
		stepWhenPrgs[expr] = prg
		stepWhenMu.Unlock()
	}
	obj, _ := vars["object"].(map[string]any)
	if obj == nil {
		obj = map[string]any{}
	}
	prev, _ := vars["previous"].(map[string]any)
	if prev == nil {
		prev = map[string]any{}
	}
	cf, _ := vars["changedFields"].([]string)
	if cf == nil {
		cf = []string{}
	}
	src, _ := vars["source"].(string)
	if src == "" {
		src = "ACTION"
	}
	if steps == nil {
		steps = map[string]any{}
	}
	out, _, err := prg.Eval(map[string]any{
		"object":        obj,
		"previous":      prev,
		"changedFields": cf,
		"source":        src,
		"steps":         steps,
	})
	if err != nil {
		return false, fmt.Errorf("evaluate step when %q: %w", expr, err)
	}
	b, ok := out.Value().(bool)
	if !ok {
		return false, fmt.Errorf("step when %q did not evaluate to bool", expr)
	}
	return b, nil
}

type pipelineOutcome struct {
	status          string // COMMITTED | PENDING | PENDING_APPROVAL | FAILED
	actionType      string
	actionRID       string
	approvalID      string
	renderedParams  map[string]any
	err             error
	errMsg          string
	failedStepIndex int
	stepOutputs     map[string]any
	warnings        []string
}

func cloneVarsWithSteps(base map[string]any, steps map[string]any) map[string]any {
	out := make(map[string]any, len(base)+1)
	for k, v := range base {
		out[k] = v
	}
	out["steps"] = steps
	return out
}

func invokeActionName(ctx context.Context, applier Applier, at *spec.AutomationType, actionType string, params map[string]any, causalDepth int, idempotencyKey string) (*action.ApplyResult, error) {
	if applier == nil {
		return nil, apperr.New(http.StatusServiceUnavailable, "ACTION_APPLIER_UNAVAILABLE", "action applier is not configured")
	}
	actor := action.AutomationActor(at.APIName)
	actor.OrgID = tenant.OrgFrom(ctx)
	if strings.TrimSpace(at.Purpose) != "" {
		actor.Purpose = strings.TrimSpace(at.Purpose)
		actor.AuthorizedPurposes = []string{actor.Purpose}
		actor.RequestedPurpose = actor.Purpose
	}
	return applier.Apply(ctx, action.ApplyRequest{
		ActionType:     actionType,
		Parameters:     params,
		Mode:           action.ModeApply,
		IdempotencyKey: idempotencyKey,
		CausalDepth:    causalDepth,
		Actor:          actor,
	})
}

// stepKey names a step in a run, so that a repeated run does not do its work twice.
func stepKey(ont *spec.CompiledOntology, run, stepID string) string {
	return fmt.Sprintf("automate:%s:%s:step:%s", ont.APIName, run, stepID)
}

// executeEffectsPipeline executes at.Effects sequentially starting from startIdx, propagating
// `steps.<id>.output` into subsequent CEL `when` predicates and template variables.
func (l launcher) executeEffectsPipeline(
	ctx context.Context,
	ont *spec.CompiledOntology,
	at *spec.AutomationType,
	o occasion,
	startIdx int,
	initialSteps map[string]any,
) pipelineOutcome {
	steps := map[string]any{}
	for k, v := range initialSteps {
		steps[k] = v
	}
	res := pipelineOutcome{
		status:      "COMMITTED",
		actionType:  "effects",
		stepOutputs: steps,
	}
	if startIdx < 0 {
		startIdx = 0
	}

	for idx := startIdx; idx < len(at.Effects); idx++ {
		step := at.Effects[idx]
		stepVars := cloneVarsWithSteps(o.vars, steps)

		runStep, werr := evalStepWhen(step.When, stepVars, steps)
		if werr != nil {
			if strings.EqualFold(step.OnError, "CONTINUE") {
				res.warnings = append(res.warnings, fmt.Sprintf("step %s when error (continued): %v", step.ID, werr))
				continue
			}
			res.status = "FAILED"
			res.err = werr
			res.errMsg = werr.Error()
			res.failedStepIndex = idx
			return res
		}
		if !runStep {
			steps[step.ID] = map[string]any{"skipped": true}
			continue
		}

		var stepErr error
		switch step.Kind {
		case "functionCall":
			if step.FunctionCall == nil {
				stepErr = fmt.Errorf("step %s missing functionCall config", step.ID)
				break
			}
			fnParams, perr := renderParams(step.FunctionCall.Parameters, stepVars)
			if perr != nil {
				stepErr = perr
				break
			}
			if l.functions == nil {
				stepErr = apperr.New(http.StatusServiceUnavailable, "FUNCTION_UNAVAILABLE", "function invoker is not configured")
				break
			}
			fnOut, ferr := l.functions.InvokeFunction(ctx, ont.APIName, at.APIName, step.FunctionCall.Function, fnParams)
			if ferr != nil {
				stepErr = ferr
				break
			}
			steps[step.ID] = map[string]any{"output": fnOut}

		case "action":
			if step.Action == nil {
				stepErr = fmt.Errorf("step %s missing action config", step.ID)
				break
			}
			params, perr := renderParams(step.Action.Parameters, stepVars)
			if perr != nil {
				stepErr = perr
				break
			}
			// Also support polymorphic interface param binding on action steps.
			stepAuto := *at
			stepAuto.Action = *step.Action
			bindPolymorphicActionParams(ont, &stepAuto, o.objectType, o.pk, params)
			res.actionType = step.Action.Type
			res.renderedParams = params

			idemKey := stepKey(ont, o.key(), step.ID)
			ares, aerr := invokeActionName(ctx, l.applier, at, step.Action.Type, params, o.causalDepth+1, idemKey)
			var ae *apperr.Error
			if errors.As(aerr, &ae) && ae.Code == "IDEMPOTENCY_KEY_REUSED" {
				steps[step.ID] = map[string]any{"output": map[string]any{"status": "COMMITTED", "deduplicated": true}}
				break
			}
			done := outcomeOf(at, o.trigger, ares, aerr)
			if done.Status == "FAILED" {
				if aerr != nil {
					stepErr = aerr
				} else {
					stepErr = errors.New(done.Error)
				}
				break
			}
			if done.ActionRID != "" {
				res.actionRID = done.ActionRID
			}
			if done.ApprovalID != "" {
				res.approvalID = done.ApprovalID
			}
			if done.Status == "PENDING_APPROVAL" {
				res.status = "PENDING_APPROVAL"
			} else if done.Status == "PENDING" && res.status == "COMMITTED" {
				res.status = "PENDING"
			}
			steps[step.ID] = map[string]any{
				"output": map[string]any{
					"status":     done.Status,
					"actionRid":  done.ActionRID,
					"approvalId": done.ApprovalID,
				},
			}

		case "notify":
			if step.Notify == nil {
				stepErr = fmt.Errorf("step %s missing notify config", step.ID)
				break
			}
			subjAny, serr := renderOne(step.Notify.Subject, stepVars)
			if serr != nil {
				stepErr = fmt.Errorf("notify subject: %w", serr)
				break
			}
			bodyAny, berr := renderOne(step.Notify.Body, stepVars)
			if berr != nil {
				stepErr = fmt.Errorf("notify body: %w", berr)
				break
			}
			subj, body := fmt.Sprint(subjAny), fmt.Sprint(bodyAny)
			if l.notifier != nil {
				stepErr = l.notifier.NotifyStep(ctx, ont.APIName, at.APIName, *step.Notify, StepMessage{Subject: subj, Body: body})
			}
			if stepErr == nil {
				steps[step.ID] = map[string]any{"output": map[string]any{"sent": true, "subject": subj}}
			}

		case "agentTask":
			if step.AgentTask == nil {
				stepErr = fmt.Errorf("step %s missing agentTask config", step.ID)
				break
			}
			if l.agents == nil {
				stepErr = apperr.New(http.StatusServiceUnavailable, "AGENT_DISPATCHER_UNAVAILABLE", "agent dispatcher is not configured")
				break
			}
			stepAuto := *at
			stepAuto.Effect = &spec.AutomationEffect{AgentTask: step.AgentTask}
			ares, aerr := l.agents.Dispatch(ctx, ont.APIName, &stepAuto, o.triggerKind, o.objectType, o.pk, stepVars)
			if aerr != nil {
				stepErr = aerr
				break
			}
			if ares != nil && ares.Status == "FAILED" {
				stepErr = errors.New(ares.ErrorMsg)
				break
			}
			steps[step.ID] = map[string]any{"output": ares}

		case "generateDossier":
			if step.GenerateDossier == nil {
				stepErr = fmt.Errorf("step %s missing generateDossier config", step.ID)
				break
			}
			deliverer := l.dossiers
			if deliverer == nil {
				deliverer, _ = l.functions.(DossierDeliverer)
			}
			if deliverer == nil {
				stepErr = apperr.New(http.StatusServiceUnavailable, "DOSSIER_UNAVAILABLE", "dossier generator is not configured")
				break
			}
			ds := step.GenerateDossier
			objPK := o.pk
			if strings.TrimSpace(ds.ObjectPK) != "" {
				renderedPK, perr := renderOne(ds.ObjectPK, stepVars)
				if perr != nil {
					stepErr = fmt.Errorf("generateDossier objectPk: %w", perr)
					break
				}
				objPK = fmt.Sprint(renderedPK)
			}
			objType := ds.ObjectType
			if objType == "" {
				objType = o.objectType
			}
			paramsMap := map[string]any{}
			if len(ds.Parameters) > 0 {
				rp, perr := renderParams(ds.Parameters, stepVars)
				if perr != nil {
					stepErr = fmt.Errorf("generateDossier parameters: %w", perr)
					break
				}
				paramsMap = rp
			}
			just := ds.Justification
			if strings.TrimSpace(just) != "" {
				rj, jerr := renderOne(just, stepVars)
				if jerr != nil {
					stepErr = fmt.Errorf("generateDossier justification: %w", jerr)
					break
				}
				just = fmt.Sprint(rj)
			}
			// A failed step may have delivered, and only its answer got lost. A retry therefore names the first run.
			run := o.firstRun
			if run == "" {
				run = o.key()
			}
			dres, derr := deliverer.DeliverDossier(ctx, ont.APIName, at.APIName, DossierDeliveryRequest{
				ReportID:      ds.ReportID,
				ParameterName: ds.ParameterName,
				ObjectPK:      objPK,
				ObjectType:    objType,
				Parameters:    paramsMap,
				Justification: just,
				Recipients:    ds.Recipients,
				DeliveryKey:   stepKey(ont, run, step.ID),
			})
			if derr != nil {
				stepErr = derr
				break
			}
			for _, sk := range dres.SkippedRecipients {
				res.warnings = append(res.warnings, fmt.Sprintf("step %s: no dossier for %s: %s", step.ID, sk.RecipientID, sk.ErrorCode))
				slog.WarnContext(ctx, "automate: recipient gets no dossier", "ontology", ont.APIName, "automation", at.APIName,
					"step", step.ID, "recipient", sk.RecipientID, "code", sk.ErrorCode)
			}
			steps[step.ID] = map[string]any{"output": dres.output()}

		default:
			stepErr = fmt.Errorf("unsupported effect step kind %q", step.Kind)
		}

		if stepErr != nil {
			if strings.EqualFold(step.OnError, "CONTINUE") {
				res.warnings = append(res.warnings, fmt.Sprintf("step %s failed (continued): %v", step.ID, stepErr))
				steps[step.ID] = map[string]any{"error": stepErr.Error()}
				continue
			}
			res.status = "FAILED"
			res.err = stepErr
			res.errMsg = fmt.Sprintf("step[%d] %s (%s): %v", idx, step.ID, step.Kind, stepErr)
			res.failedStepIndex = idx
			return res
		}
	}
	return res
}
