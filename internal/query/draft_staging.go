package query

import (
	"context"
	"encoding/json"
	"log/slog"
	"net/http"
	"net/url"

	"github.com/acme/ontology/internal/media"
	"github.com/acme/ontology/internal/platform/apperr"
)

// Outcomes of staging a draft in a scenario. A scenario has no atomic batch: each action is staged by itself.
const (
	stagingSucceeded     = "SUCCEEDED"
	stagingPartialFailed = "PARTIAL_FAILED"
)

// failedStep is an action of a draft that a scenario did not take.
type failedStep struct {
	Index      int            `json:"index"`
	StepID     string         `json:"stepId,omitempty"`
	ActionType string         `json:"actionType,omitempty"`
	ErrorCode  string         `json:"errorCode"`
	Message    string         `json:"message"`
	Details    map[string]any `json:"details,omitempty"`
}

// stagedDraft is a draft of which at least one action is in a scenario.
type stagedDraft struct {
	scenarioID string
	scenario   map[string]any
	batch      map[string]any
	failed     []failedStep
}

func (s *stagedDraft) status() string {
	if len(s.failed) > 0 {
		return stagingPartialFailed
	}
	return stagingSucceeded
}

// draftResponse is kept with the draft.
func (s *stagedDraft) draftResponse() map[string]any {
	out := map[string]any{
		"stagedScenarioId": s.scenarioID,
		"scenario":         s.scenario,
		"batch":            s.batch,
		"stagingStatus":    s.status(),
	}
	if len(s.failed) > 0 {
		out["failedSteps"] = s.failed
	}
	return out
}

func (s *stagedDraft) commitResponse(draft *media.ExtractionDraft) map[string]any {
	out := map[string]any{
		"draft":            draft,
		"stagedInScenario": true,
		"stagingStatus":    s.status(),
		"scenarioId":       s.scenarioID,
		"scenario":         s.scenario,
		"actionResult":     s.batch,
	}
	if len(s.failed) > 0 {
		out["failedSteps"] = s.failed
	}
	return out
}

// stageDraftActions runs the actions of a draft in a new scenario. When the scenario takes none of them, it is
// discarded and the call fails.
func (h *Handler) stageDraftActions(
	ctx context.Context,
	r *http.Request,
	actionBase, ont, draftID, scenarioName, description string,
	requests []map[string]any,
) (*stagedDraft, error) {
	scenarioID, scenario, err := h.createActionServiceScenario(ctx, r, actionBase, ont, scenarioName, description)
	if err != nil {
		return nil, err
	}
	batch, failed, err := h.runInScenario(ctx, r, actionBase, ont, draftID, scenarioID, requests)
	if err != nil {
		h.discardUnusedScenario(ctx, r, actionBase, ont, scenarioID)
		return nil, err
	}
	return &stagedDraft{scenarioID: scenarioID, scenario: scenario, batch: batch, failed: failed}, nil
}

// runInScenario returns the answer of action-service and the actions that failed. It fails when all of them did.
func (h *Handler) runInScenario(
	ctx context.Context,
	r *http.Request,
	actionBase, ont, draftID, scenarioID string,
	requests []map[string]any,
) (map[string]any, []failedStep, error) {
	status, raw, batch, _, err := h.invokeActionServiceBatch(ctx, r, actionBase, ont, false, scenarioID, requests)
	if err != nil {
		return nil, nil, err
	}
	if status >= 400 {
		return nil, nil, actionServiceError(status, raw)
	}
	failed, err := failedBatchSteps(raw, len(requests))
	if err != nil {
		return nil, nil, err
	}
	if len(failed) == len(requests) {
		return nil, nil, apperr.New(http.StatusUnprocessableEntity, "SCENARIO_STAGING_FAILED",
			"no action of extraction draft %q could be staged: %s", draftID, failed[0].Message).
			WithDetails(map[string]any{"failedSteps": failed})
	}
	return batch, failed, nil
}

// failedBatchSteps reads the failures from the answer to a batch of want requests that is not atomic.
func failedBatchSteps(raw []byte, want int) ([]failedStep, error) {
	var resp struct {
		Results []struct {
			Index      int             `json:"index"`
			StepID     string          `json:"stepId"`
			ActionType string          `json:"actionType"`
			Result     json.RawMessage `json:"result"`
			Error      *struct {
				ErrorCode string         `json:"errorCode"`
				Message   string         `json:"message"`
				Details   map[string]any `json:"details"`
			} `json:"error"`
		} `json:"results"`
	}
	if err := json.Unmarshal(raw, &resp); err != nil || len(resp.Results) != want {
		return nil, apperr.New(http.StatusBadGateway, "ACTION_SERVICE_CALL_FAILED",
			"action-service answered for %d of %d actions", len(resp.Results), want)
	}
	var failed []failedStep
	for _, res := range resp.Results {
		step := failedStep{Index: res.Index, StepID: res.StepID, ActionType: res.ActionType}
		switch {
		case res.Error != nil:
			step.ErrorCode, step.Message, step.Details = res.Error.ErrorCode, res.Error.Message, res.Error.Details
		case len(res.Result) == 0:
			step.ErrorCode, step.Message = "ACTION_RESULT_MISSING", "action-service returned neither a result nor an error"
		default:
			continue
		}
		failed = append(failed, step)
	}
	return failed, nil
}

// actionServiceError is the error that action-service answered with.
func actionServiceError(status int, raw []byte) error {
	var body struct {
		ErrorCode string         `json:"errorCode"`
		Details   map[string]any `json:"details"`
	}
	_ = json.Unmarshal(raw, &body)
	if body.ErrorCode == "" {
		body.ErrorCode = "ACTION_SERVICE_CALL_FAILED"
	}
	err := apperr.New(status, body.ErrorCode, "%s", extractErrorMessage(raw, status))
	if len(body.Details) > 0 {
		err = err.WithDetails(body.Details)
	}
	return err
}

// discardUnusedScenario removes a scenario that was made for a draft and took none of its actions. The caller gets the
// error that led here, so a failure is only logged.
func (h *Handler) discardUnusedScenario(ctx context.Context, r *http.Request, actionBase, ont, scenarioID string) {
	ctx = context.WithoutCancel(ctx) // the caller may be gone by now
	status, raw, _, err := h.postActionServiceScenario(ctx, r, actionBase, ont, "/"+url.PathEscape(scenarioID)+"/discard", nil)
	if err == nil && status >= 400 {
		err = actionServiceError(status, raw)
	}
	if err != nil {
		slog.WarnContext(ctx, "discard scenario of a draft that was not staged", "ontology", ont, "scenario", scenarioID, "err", err)
	}
}
