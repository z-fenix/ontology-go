package query

import (
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"net/http"
	"net/url"
	"strings"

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
	scenario   map[string]any // only of a new scenario
	batch      map[string]any
	failed     []failedStep
}

// result adds the outcome to out.
func (s *stagedDraft) result(out map[string]any) map[string]any {
	out["stagingStatus"] = stagingSucceeded
	if len(s.failed) > 0 {
		out["stagingStatus"] = stagingPartialFailed
		out["failedSteps"] = s.failed
	}
	if s.scenario != nil {
		out["scenario"] = s.scenario
	}
	return out
}

// draftResponse is kept with the draft.
func (s *stagedDraft) draftResponse() map[string]any {
	return s.result(map[string]any{"stagedScenarioId": s.scenarioID, "batch": s.batch})
}

func (s *stagedDraft) commitResponse(draft *media.ExtractionDraft) map[string]any {
	return s.result(map[string]any{
		"draft":            draft,
		"stagedInScenario": true,
		"scenarioId":       s.scenarioID,
		"actionResult":     s.batch,
	})
}

// stageDraftActions runs the actions of a draft in the scenario with the given ID, or in a new one when the ID is empty.
// It fails when the scenario takes none of them; a new scenario is then discarded.
func (h *Handler) stageDraftActions(
	ctx context.Context,
	r *http.Request,
	actionBase, ont, draftID, scenarioID, newName string,
	requests []map[string]any,
) (*stagedDraft, error) {
	if scenarioID != "" {
		batch, failed, err := h.runInScenario(ctx, r, actionBase, ont, draftID, scenarioID, requests)
		if err != nil {
			return nil, err
		}
		return &stagedDraft{scenarioID: scenarioID, batch: batch, failed: failed}, nil
	}

	if newName == "" {
		newName = "Draft " + draftID
	}
	scenarioID, scenario, err := h.createActionServiceScenario(ctx, r, actionBase, ont, newName,
		fmt.Sprintf("Staged document extraction draft %s (%d actions)", draftID, len(requests)))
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

// runInScenario stages all actions of a draft atomically inside the Scenario via applyBatch(atomic: true).
// Any step failure rolls back the entire batch via PostgreSQL SAVEPOINT so zero partial actions are persisted.
func (h *Handler) runInScenario(
	ctx context.Context,
	r *http.Request,
	actionBase, ont, draftID, scenarioID string,
	requests []map[string]any,
) (map[string]any, []failedStep, error) {
	status, raw, batch, _, err := h.invokeActionServiceBatch(ctx, r, actionBase, ont, true, scenarioID, requests)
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
	if len(failed) > 0 {
		return nil, nil, nothingStagedError(draftID, failed)
	}
	return batch, nil, nil
}

// nothingStagedError explains why a scenario took no action of a draft. When the scenario itself is the reason, every
// action fails with it, and the error is the one that applying a single action returns.
func nothingStagedError(draftID string, failed []failedStep) error {
	first := failed[0]
	if strings.HasPrefix(first.ErrorCode, "SCENARIO_") {
		status := http.StatusConflict
		switch first.ErrorCode {
		case "SCENARIO_NOT_FOUND":
			status = http.StatusNotFound
		case "SCENARIO_PERMISSION_DENIED":
			status = http.StatusForbidden
		}
		err := apperr.New(status, first.ErrorCode, "%s", first.Message)
		if len(first.Details) > 0 {
			err = err.WithDetails(first.Details)
		}
		return err
	}
	return apperr.New(http.StatusUnprocessableEntity, "SCENARIO_STAGING_FAILED",
		"no action of extraction draft %q could be staged: %s", draftID, first.Message).
		WithDetails(map[string]any{"failedSteps": failed})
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
