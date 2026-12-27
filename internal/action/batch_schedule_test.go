package action

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

// batchCommitter is a fakeCommitter that also commits atomic batches.
type batchCommitter struct{ *fakeCommitter }

func (c batchCommitter) CommitBatch(ctx context.Context, inputs []*CommitInput) ([]*ApplyResult, error) {
	out := make([]*ApplyResult, 0, len(inputs))
	for _, in := range inputs {
		res, err := c.Commit(ctx, in)
		if err != nil {
			return nil, err
		}
		out = append(out, res)
	}
	return out, nil
}

// A batch cannot schedule actions. One item with a scheduledAt refuses the whole batch before any item runs, also
// the items before it; without one the same batch runs.
func TestBatchRefusesScheduledItems(t *testing.T) {
	const first = `"parameters":{"workOrder":"WO-1","technician":"T-1","note":"n"}`
	const params = `"parameters":{"workOrder":"WO-2","technician":"T-1","note":"n"}`
	later := time.Now().Add(time.Hour).UTC().Format(time.RFC3339)
	for _, atomic := range []bool{false, true} {
		for name, tc := range map[string]struct {
			second  string
			refused bool
		}{
			"scheduled for later": {fmt.Sprintf(`{%s,"scheduledAt":%q}`, params, later), true},
			"not a valid time":    {`{` + params + `,"scheduledAt":"tomorrow"}`, true},
			"empty scheduledAt":   {`{` + params + `,"scheduledAt":""}`, false},
			"no scheduledAt":      {`{` + params + `}`, false},
		} {
			t.Run(fmt.Sprintf("atomic=%t/%s", atomic, name), func(t *testing.T) {
				e, c, objs := fixture(t)
				wo := obj("WorkOrder", "WO-2", map[string]any{"workOrderId": "WO-2", "summary": "s", "status": "OPEN", "tailNumber": "B-1234"})
				objs.objs[wo.Ref] = wo
				e.Committer = batchCommitter{c}
				h := &Handler{Engine: e, Ontology: "mro", Identity: func(*http.Request) (Actor, error) { return user, nil }}
				body := fmt.Sprintf(`{"atomic":%t,"requests":[{%s},%s]}`, atomic, first, tc.second)
				rec := httptest.NewRecorder()
				h.Routes().ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/api/v1/ontologies/mro/actions/assignLocal/applyBatch", strings.NewReader(body)))
				if !tc.refused {
					if rec.Code != http.StatusOK || len(c.commits) != 2 {
						t.Errorf("status %d, %d commits: %s; want both items to run", rec.Code, len(c.commits), rec.Body)
					}
					return
				}
				var got struct {
					ErrorCode string         `json:"errorCode"`
					Details   map[string]any `json:"details"`
				}
				if err := json.Unmarshal(rec.Body.Bytes(), &got); err != nil {
					t.Fatalf("%v: %s", err, rec.Body)
				}
				if rec.Code != http.StatusBadRequest || got.ErrorCode != "BATCH_SCHEDULING_UNSUPPORTED" || got.Details["batchIndex"] != float64(1) {
					t.Errorf("status %d: %s; want 400 BATCH_SCHEDULING_UNSUPPORTED for item 1", rec.Code, rec.Body)
				}
				if len(c.commits) != 0 {
					t.Errorf("%d items ran although the batch was refused", len(c.commits))
				}
			})
		}
	}
}
