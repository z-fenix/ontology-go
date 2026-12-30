package query

import (
	"testing"

	"github.com/acme/ontology/internal/action"
	"github.com/acme/ontology/internal/media"
	"github.com/acme/ontology/internal/platform/apperr"
)

func TestSubgraphDraftFitsOneActionBatch(t *testing.T) {
	children := make([]media.ExtractedChildRecord, media.MaxSubgraphChildRows)
	for i := range children {
		children[i].TargetActionType = "addPOLine"
	}
	reqs := buildSubgraphBatchRequests("createPO", nil, &media.SubgraphExtractionPayload{Children: children})
	if len(reqs) > action.MaxBatchRequests {
		t.Errorf("a draft with %d rows needs %d actions; action-service accepts %d", len(children), len(reqs), action.MaxBatchRequests)
	}
}

func TestFailedBatchSteps(t *testing.T) {
	raw := []byte(`{"results":[
		{"index":0,"stepId":"root","actionType":"createPO","result":{"status":"SCENARIO_APPLIED"}},
		{"index":1,"stepId":"line_1","actionType":"addPOLine","error":{"errorCode":"MISSING_PARAMETER","message":"parameter \"sku\" is required","details":{"a":1}}},
		{"index":2,"stepId":"line_2","actionType":"addPOLine"}]}`)
	failed, err := failedBatchSteps(raw, 3)
	if err != nil {
		t.Fatal(err)
	}
	if len(failed) != 2 || failed[0].StepID != "line_1" || failed[0].ErrorCode != "MISSING_PARAMETER" || failed[0].Details["a"] != 1.0 ||
		failed[1].Index != 2 || failed[1].ErrorCode != "ACTION_RESULT_MISSING" {
		t.Errorf("failed steps = %+v", failed)
	}

	// An answer that does not cover every action is not a success.
	for _, raw := range []string{string(raw), `{}`, `not JSON`} {
		if _, err := failedBatchSteps([]byte(raw), 4); err == nil || apperr.As(err).Code != "ACTION_SERVICE_CALL_FAILED" {
			t.Errorf("%.20s: err = %v, want ACTION_SERVICE_CALL_FAILED", raw, err)
		}
	}
}
