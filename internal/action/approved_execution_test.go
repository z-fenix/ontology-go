package action

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"testing"

	"github.com/acme/ontology/internal/auth"
	"github.com/acme/ontology/internal/objstore"
	"github.com/acme/ontology/internal/platform/apperr"
	"github.com/acme/ontology/internal/spec"
	"github.com/acme/ontology/pkg/functionsdk"
)

// The function of an approved action reads objects with credentials of the requester: a token obtained for the
// approval, or else the requester's own when they come back.
func TestApprovedFunctionsReadWithTheRequestersCredentials(t *testing.T) {
	bob := Actor{ID: "bob", OrgID: "default", Kind: ActorUser, Groups: []string{"engineer"}, RawAuthHeader: "Bearer long-expired"}
	lead := Actor{ID: "eve", OrgID: "default", Kind: ActorUser, Groups: []string{"managers"}, RawAuthHeader: "Bearer of-the-approver"}
	wo := objstore.ObjectRef{Type: "WorkOrder", PK: "WO-1"}
	start := func(t *testing.T, token func(context.Context, string) (string, error)) (eng *Engine, id string, usedBy *[]string) {
		eng, _, _, _ = approvalTestFixture(t)
		at := eng.Ontologies.(fakeOnt).o.ActionTypes["updateBudget"]
		at.Rules, at.Function = nil, &spec.ActionFunction{Runtime: "mro_fn", Ref: "test.budget"}
		at.Approval.Stages = at.Approval.Stages[:1]
		usedBy = &[]string{}
		mountActionSDK(t, eng, "mro_fn", "test.budget", func(ctx context.Context, req *functionsdk.Request) ([]functionsdk.Edit, error) {
			if req.OSDK != nil {
				_, _ = req.OSDK.Get(ctx, "WorkOrder", "WO-1")
			}
			return []functionsdk.Edit{{Op: functionsdk.OpModify, Type: wo.Type, PK: wo.PK, ExpectedVersion: &req.Objects["wo"].Version,
				Changes: map[string]any{"estimatedCost": req.Params["cost"]}}}, nil
		}, func(cbs *FunctionCallbacks) {
			cbs.OSDKHandler = http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("Content-Type", "application/json")
				_, _ = w.Write([]byte(`{"type":"WorkOrder","pk":"WO-1","version":1,"properties":{}}`))
			})
			cbs.OSDKPrepare = func(ctx context.Context, actor QueryActor, _ string) context.Context {
				*usedBy = append(*usedBy, actor.ID+" "+actor.RawAuthHeader)
				return ctx
			}
		})
		eng.RequesterToken = token
		res, err := eng.Apply(t.Context(), ApplyRequest{ActionType: "updateBudget", Actor: bob, Parameters: map[string]any{"wo": "WO-1", "cost": "85000.00"}})
		if err != nil || res.Status != StatusPendingApproval {
			t.Fatalf("apply: %+v, %v", res, err)
		}
		*usedBy = nil
		return eng, res.ApprovalID, usedBy
	}
	status := func(eng *Engine, id string) string {
		ar, err := eng.GetApproval(t.Context(), "mro", id)
		if err != nil {
			t.Fatal(err)
		}
		return ar.Status
	}

	t.Run("token obtained for the approval", func(t *testing.T) {
		eng, id, usedBy := start(t, func(_ context.Context, approvalID string) (string, error) { return "Bearer for-" + approvalID, nil })
		res, err := eng.DecideApproval(t.Context(), "mro", id, lead, "APPROVE", "")
		if err != nil || res.Request.Status != ApprovalApplied || fmt.Sprint(*usedBy) != "[bob Bearer for-"+id+"]" {
			t.Errorf("%+v, %v, executed with %v", res, err, *usedBy)
		}
	})
	t.Run("no token without the requester", func(t *testing.T) {
		eng, id, usedBy := start(t, func(context.Context, string) (string, error) { return "", auth.ErrRequesterNeeded })
		res, err := eng.DecideApproval(t.Context(), "mro", id, lead, "APPROVE", "")
		if err != nil || res.Request.Status != ApprovalApproved || res.Request.ErrorMessage == "" || len(*usedBy) != 0 {
			t.Fatalf("%+v, %v, executed with %v; want a request that waits", res, err, *usedBy)
		}
		if _, err := eng.ExecuteApproved(t.Context(), "mro", id, lead); apperr.As(err).HTTPStatus != http.StatusForbidden || len(*usedBy) != 0 {
			t.Errorf("executed by the approver: %v", err)
		}
		back := bob
		back.RawAuthHeader = "Bearer fresh"
		res, err = eng.ExecuteApproved(t.Context(), "mro", id, back)
		if err != nil || res.Request.Status != ApprovalApplied || fmt.Sprint(*usedBy) != "[bob Bearer fresh]" {
			t.Errorf("executed by the requester: %+v, %v, with %v", res, err, *usedBy)
		}
		if _, err := eng.ExecuteApproved(t.Context(), "mro", id, back); apperr.As(err).Code != "APPROVAL_NOT_WAITING" || len(*usedBy) != 1 {
			t.Errorf("executed twice: %v", err)
		}
	})
	t.Run("requester may not act any more", func(t *testing.T) {
		eng, id, usedBy := start(t, func(context.Context, string) (string, error) {
			return "", fmt.Errorf("%w: account disabled", auth.ErrRequesterRefused)
		})
		_, err := eng.DecideApproval(t.Context(), "mro", id, lead, "APPROVE", "")
		if apperr.As(err).Code != "REQUESTER_NOT_PERMITTED" || len(*usedBy) != 0 || status(eng, id) != ApprovalFailed {
			t.Errorf("%v, status %s, executed with %v", err, status(eng, id), *usedBy)
		}
	})
	t.Run("identity service out of reach", func(t *testing.T) {
		eng, id, usedBy := start(t, func(context.Context, string) (string, error) { return "", errors.New("connection refused") })
		if _, err := eng.DecideApproval(t.Context(), "mro", id, lead, "APPROVE", ""); err != nil || status(eng, id) != ApprovalApproved || len(*usedBy) != 0 {
			t.Errorf("%v, status %s; want a request that waits", err, status(eng, id))
		}
	})
}
