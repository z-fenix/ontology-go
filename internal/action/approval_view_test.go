package action

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/acme/ontology/internal/auth"
	"github.com/acme/ontology/internal/notify"
	"github.com/acme/ontology/internal/objstore"
	"github.com/acme/ontology/internal/platform/apperr"
	"github.com/acme/ontology/internal/spec"
	"github.com/acme/ontology/internal/tenant"
)

func TestCallersAreToldWhatTheyCanDoAboutARequest(t *testing.T) {
	eng, _, store, _ := approvalTestFixture(t)
	ctx := t.Context()
	id := requestBudget(t, eng, member("bob", "managers"))
	var who Actor
	srv := httptest.NewServer((&Handler{Engine: eng, Ontology: "mro", Identity: func(*http.Request) (Actor, error) { return who, nil }}).Routes())
	defer srv.Close()

	type view struct {
		ID               string `json:"id"`
		CanDecide        bool   `json:"canDecide"`
		CannotDecideCode string `json:"cannotDecideCode"`
		CanExecute       bool   `json:"canExecute"`
	}
	get := func(path string, out any) {
		t.Helper()
		resp, err := http.Get(srv.URL + "/api/v1/ontologies/mro/approvals" + path)
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		if err := json.NewDecoder(resp.Body).Decode(out); err != nil {
			t.Fatal(err)
		}
	}
	check := func(when string, a Actor, want view) {
		t.Helper()
		who, want.ID = a, id
		var one view
		get("/"+id, &one)
		var all struct{ Approvals []view }
		get("", &all)
		if one != want || len(all.Approvals) != 1 || all.Approvals[0] != want {
			t.Errorf("%s: %s sees %+v and in the list %+v, want %+v", when, a.ID, one, all.Approvals, want)
		}
		// The promise holds: the same decision is refused for the reason given. A refused one changes nothing.
		if ar, _ := eng.GetApproval(ctx, "mro", id); !want.CanDecide && ar.Status == StatusPendingApproval {
			if _, err := eng.DecideApproval(ctx, "mro", id, a, "APPROVE", ""); apperr.As(err).Code != want.CannotDecideCode {
				t.Errorf("%s: %s decides: %v, want %s", when, a.ID, err, want.CannotDecideCode)
			}
		}
	}
	no := func(code string) view { return view{CannotDecideCode: code} }

	bob, eve, carol, dave := member("bob", "managers"), member("eve", "managers"), member("carol", "finance"), member("dave", "finance")
	check("first stage", bob, no("SELF_APPROVAL_FORBIDDEN"))
	check("first stage", eve, view{CanDecide: true})
	check("first stage", carol, no("APPROVAL_FORBIDDEN"))
	check("first stage", member("ann", "auditors"), no("APPROVAL_FORBIDDEN"))
	if got := approveAll(t, eng, id, eve, carol); got != "PENDING_APPROVAL PENDING_APPROVAL" {
		t.Fatal(got)
	}
	check("second stage", eve, no("APPROVAL_FORBIDDEN"))
	check("second stage", carol, no("ALREADY_DECIDED"))
	check("second stage", dave, view{CanDecide: true})

	ar, err := store.Get(ctx, "mro", id)
	if err != nil {
		t.Fatal(err)
	}
	ar.Status = ApprovalApproved
	if err := store.Update(ctx, ar); err != nil {
		t.Fatal(err)
	}
	check("waiting for its requester", dave, view{})
	check("waiting for its requester", bob, view{CanExecute: true})
	check("waiting for its requester", delegate("agent-1", "bob"), view{CanExecute: true})
}

func TestRequestersAreToldWhatCameOfTheirRequest(t *testing.T) {
	lead := member("eve", "managers")
	for name, tc := range map[string]struct {
		decision string
		meanwhile,
		waiting bool
		title, severity string
	}{
		"applied":       {"APPROVE", false, false, "审批结果（APPROVED）", notify.SeverityInfo},
		"conflict":      {"APPROVE", true, false, "冲突，未执行", notify.SeverityWarning},
		"needs them":    {"APPROVE", false, true, "已批准，等您执行", notify.SeverityUrgent},
		"turned down":   {"REJECT", false, false, "审批结果（REJECTED）", notify.SeverityWarning},
		"of a scenario": {"APPROVE", true, false, "冲突，未执行", notify.SeverityWarning},
	} {
		t.Run(name, func(t *testing.T) {
			ctx := tenant.WithOrg(t.Context(), tenant.DefaultOrgID)
			eng, ms, _, _ := approvalTestFixture(t)
			at := eng.Ontologies.(fakeOnt).o.ActionTypes["updateBudget"]
			at.Approval.Stages = at.Approval.Stages[:1]
			inbox := notify.NewMemStore()
			eng.Notify = notify.NewService(inbox, &notify.StaticRecipientResolver{}, nil, nil)

			var id, scenario string
			if name == "of a scenario" {
				eng.Scenarios = objstore.NewMemScenarioStore()
				sc, err := eng.CreateScenario(ctx, member("bob"), CreateScenarioRequest{Name: "overhaul"})
				if err != nil {
					t.Fatal(err)
				}
				scenario = sc.ScenarioID
				if _, err := eng.Apply(ctx, ApplyRequest{ActionType: "updateBudget", ScenarioID: scenario,
					Parameters: map[string]any{"wo": "WO-1", "cost": "85000.00"}, Actor: member("bob")}); err != nil {
					t.Fatal(err)
				}
				res, err := eng.CommitScenario(ctx, "mro", scenario, member("bob"))
				if err != nil {
					t.Fatal(err)
				}
				id = res.Commit.ApprovalID
			} else {
				id = requestBudget(t, eng, member("bob"))
			}
			if tc.waiting {
				at.Function = &spec.ActionFunction{Runtime: "fn", Ref: "budget"}
				eng.RequesterToken = func(context.Context, string) (string, error) { return "", auth.ErrRequesterNeeded }
			}
			if tc.meanwhile {
				ms.objs[objstore.ObjectRef{Type: "WorkOrder", PK: "WO-1"}].Version++
			}
			comment := ""
			if tc.decision == "REJECT" {
				comment = "rejected in review"
			}
			_, err := eng.DecideApproval(ctx, "mro", id, lead, tc.decision, comment)
			if (err != nil) != tc.meanwhile {
				t.Fatal(err)
			}
			items, _, err := inbox.ListInbox(ctx, "bob", notify.InboxFilter{})
			if err != nil || len(items) != 1 || !strings.Contains(items[0].Title, tc.title) || items[0].Severity != tc.severity {
				t.Errorf("bob was told %+v, %v; want %q", items, err, tc.title)
			}
			if scenario != "" {
				if rec, _ := eng.Scenarios.GetScenario(ctx, "mro", scenario); rec.Meta.Status != objstore.ScenarioOpen {
					t.Errorf("the scenario is %s, want OPEN", rec.Meta.Status)
				}
			}
		})
	}
}
