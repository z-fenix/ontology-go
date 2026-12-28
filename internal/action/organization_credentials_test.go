package action

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/acme/ontology/internal/objstore"
	"github.com/acme/ontology/internal/spec"
	"github.com/acme/ontology/internal/tenant"
	"github.com/acme/ontology/internal/webhook"
	"github.com/acme/ontology/internal/webhook/webhooktest"
)

// receiver is a system that records the credentials it gets.
func receiver(t *testing.T) (url string, sent *[]string) {
	t.Helper()
	sent = &[]string{}
	srv := httptest.NewServer(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) { *sent = append(*sent, r.Header.Get("Authorization")) }))
	t.Cleanup(srv.Close)
	return srv.URL, sent
}

func organizationExecutor() *webhook.Executor {
	return webhook.NewExecutor(webhooktest.Secrets{Deployment: map[string]string{"env://ERP": "deployment"},
		Organizations: map[string]map[string]string{"acme": {"vault://erp": "acme"}}}, []string{"127.0.0.1"})
}

// credentialCases say what a webhook with the reference sends, "" if it may not be called.
var credentialCases = []struct{ org, ref, want string }{
	{"default", "env://ERP", "Bearer deployment"},
	{"acme", "env://ERP", ""},
	{"acme", "vault://erp", "Bearer acme"},
}

func TestWebhooksOfFunctionsUseTheCredentialsOfTheOrganization(t *testing.T) {
	url, sent := receiver(t)
	for _, tc := range credentialCases {
		*sent = nil
		e, _, cb := remoteEngine(t, "ok")
		cb.Webhooks = organizationExecutor()
		ont := e.Ontologies.(fakeOnt).o
		ont.Webhooks["erp"] = &spec.Webhook{Name: "erp", URL: url, Auth: spec.WebhookAuth{Type: "bearer", SecretRef: tc.ref}}
		ga := *ont.ActionTypes["groundAircraft"]
		fn := *ga.Function
		fn.Webhooks = []string{"erp"}
		ga.Function = &fn
		ont.ActionTypes["groundAircraft"] = &ga
		status, answer := 0, map[string]any{}
		rt := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			var req functionRequest
			_ = json.NewDecoder(r.Body).Decode(&req)
			resp, err := http.Post(req.Reader.URL+"/webhooks/erp", "application/json", nil)
			if err != nil {
				t.Error(err)
				return
			}
			defer resp.Body.Close()
			status = resp.StatusCode
			_ = json.NewDecoder(resp.Body).Decode(&answer)
			_, _ = w.Write([]byte(`{"edits":[{"op":"MODIFY","type":"Aircraft","pk":"B-1234","expectedVersion":1,"changes":{"status":"GROUNDED"}}]}`))
		}))
		e.Runtimes["python"].URL = rt.URL
		_, err := e.Apply(tenant.WithOrg(context.Background(), tc.org), ground())
		rt.Close()
		if err != nil {
			t.Fatal(err)
		}
		if got := strings.Join(*sent, " "); got != tc.want || (status == http.StatusOK) != (tc.want != "") {
			t.Errorf("%s with %s: sent %q, HTTP %d %v; want %q", tc.org, tc.ref, got, status, answer, tc.want)
		}
	}
}

func TestScenarioWritebacksUseTheCredentialsOfTheOrganization(t *testing.T) {
	url, sent := receiver(t)
	for _, tc := range credentialCases {
		*sent = nil
		ont := buildScenarioOntology(t)
		ont.Webhooks["erp_sync"].Auth = spec.WebhookAuth{Type: "bearer", SecretRef: tc.ref}
		ref := objstore.ObjectRef{Type: "WorkOrder", PK: "WO-1"}
		committer := &fakeCommitter{}
		eng := &Engine{Ontologies: fakeOnt{o: ont}, Authz: fakeAuthz{}, Committer: committer, Scenarios: objstore.NewMemScenarioStore(), Webhooks: organizationExecutor(),
			Objects: &fakeObjects{objs: map[objstore.ObjectRef]*objstore.Object{ref: {Ref: ref, Version: 1, Props: map[string]any{"id": "WO-1", "status": "OPEN", "priority": int64(1)}}}}}
		ctx, alice := tenant.WithOrg(context.Background(), tc.org), Actor{ID: "alice", Kind: ActorUser}
		sc, err := eng.CreateScenario(ctx, alice, CreateScenarioRequest{Name: "replan"})
		if err != nil {
			t.Fatal(err)
		}
		if _, err := eng.Apply(ctx, ApplyRequest{ActionType: "reprioritizeWorkOrder", ScenarioID: sc.ScenarioID, Actor: alice,
			Parameters: map[string]any{"workOrder": "WO-1", "priority": 2, "erpUrl": url, "erpCompensateUrl": url}}); err != nil {
			t.Fatal(err)
		}
		_, err = eng.CommitScenario(ctx, "mro", sc.ScenarioID, alice)
		if got := strings.Join(*sent, " "); got != tc.want || (err == nil) != (tc.want != "") || len(committer.commits) != len(*sent) {
			t.Errorf("%s with %s: sent %q, %d commits, %v; want %q", tc.org, tc.ref, got, len(committer.commits), err, tc.want)
		}
	}
}
