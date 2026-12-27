package automate

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
	"testing/fstest"

	"github.com/acme/ontology/internal/auth"
	"github.com/acme/ontology/internal/authz"
	"github.com/acme/ontology/internal/iam"
	"github.com/acme/ontology/internal/query"
	"github.com/acme/ontology/internal/spec"
	"github.com/acme/ontology/internal/tenant"
)

type functionOntology struct{ *spec.CompiledOntology }

func (o functionOntology) Active(context.Context) (*spec.CompiledOntology, error) {
	return o.CompiledOntology, nil
}

func (o functionOntology) Get(context.Context, int64) (*spec.CompiledOntology, error) {
	return o.CompiledOntology, nil
}

// functionPlatform is iam-service and query-service as they are deployed: query-service, and agent-service behind it,
// verify the tokens that iam-service issues.
func functionPlatform(t *testing.T) (*iam.Service, *HTTPFunctionInvoker) {
	t.Helper()
	files, diags := spec.LoadFS(fstest.MapFS{
		"ontology.yaml": {Data: []byte("ontology: { apiName: mro, displayName: MRO }\n")},
		"functions/fn.yaml": {Data: []byte(`functionTypes:
  - apiName: whoRuns
    displayName: Who runs
    parameters:
      greeting: { type: string, required: true }
    output: { type: string }
    expression: "greeting + ' ' + caller.kind + ' ' + caller.id + ' of ' + caller.orgId + ' with ' + string(size(caller.groups)) + ' groups'"
  - apiName: summarize
    displayName: Summarize
    kind: llm
    parameters:
      greeting: { type: string, required: true }
    output: { type: string }
    llm:
      prompt:
        template: "Summarize {{greeting}}"
`)}}, ".")
	ont, compiled := spec.Compile(files)
	if diags = append(diags, compiled...); diags.HasErrors(false) {
		t.Fatal(diags)
	}
	box, err := iam.NewSecretBox(bytes.Repeat([]byte{7}, 32))
	if err != nil {
		t.Fatal(err)
	}
	var iamRoutes http.Handler
	iamSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { iamRoutes.ServeHTTP(w, r) }))
	t.Cleanup(iamSrv.Close)
	svc, err := iam.NewService(t.Context(), iam.NewMemStore(), box, nil, iamSrv.URL, []string{"ontology-api"})
	if err != nil {
		t.Fatal(err)
	}
	const serviceToken = "a-service-token-of-32-characters"
	svc.ServiceToken = serviceToken
	iamRoutes = iam.NewHandler(svc).Routes()
	verifier, err := auth.NewOIDCVerifier(t.Context(), iamSrv.URL, []string{"ontology-api"}, auth.Options{AllowHTTP: true})
	if err != nil {
		t.Fatal(err)
	}
	signIn := &auth.BearerAuthenticator{Verifier: verifier, Mapping: auth.Mapping{RequireOrgClaim: true}, EnforceScopes: true}
	agentSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		p, err := signIn.Authenticate(r)
		if err != nil {
			http.Error(w, err.Error(), http.StatusUnauthorized)
			return
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"output": "summary for " + p.ID, "providerMode": "replay"})
	}))
	t.Cleanup(agentSrv.Close)
	h := &query.Handler{Ontology: "mro", AllowAnyOntology: true, ServiceToken: serviceToken, Auth: signIn,
		Service: &query.Service{Ontologies: functionOntology{ont}, Authz: authz.AllowAll{}, Logic: &query.HTTPLogicExecutor{BaseURL: agentSrv.URL}}}
	querySrv := httptest.NewServer(h.Routes())
	t.Cleanup(querySrv.Close)
	return svc, &HTTPFunctionInvoker{BaseURL: querySrv.URL,
		Tokens: &auth.RequesterTokens{IAMURL: iamSrv.URL, ServiceToken: serviceToken, HTTP: iamSrv.Client()}}
}

// A function step runs as its automation, with the rights of nobody else, also when agent-service evaluates it.
func TestFunctionStepsRunAsTheirAutomation(t *testing.T) {
	_, invoker := functionPlatform(t)
	for _, tc := range []struct{ org, automation, function, want string }{
		{"acme", "escalate", "whoRuns", "hello SERVICE automate:escalate of acme with 0 groups"},
		{"acme", "notifyCrew", "whoRuns", "hello SERVICE automate:notifyCrew of acme with 0 groups"},
		{"globex", "escalate", "whoRuns", "hello SERVICE automate:escalate of globex with 0 groups"},
		{"acme", "escalate", "summarize", "summary for automate:escalate"},
	} {
		out, err := invoker.InvokeFunction(tenant.WithOrg(t.Context(), tc.org), "mro", tc.automation, tc.function, map[string]any{"greeting": "hello"})
		if err != nil || out != tc.want {
			t.Errorf("%s of %s calls %s: %v, %v; want %q", tc.automation, tc.org, tc.function, out, err, tc.want)
		}
	}
}

func TestFunctionStepsWithoutAnIdentityAreRefused(t *testing.T) {
	svc, invoker := functionPlatform(t)
	if err := svc.Store.UpsertOrganization(t.Context(), &iam.Organization{ID: "closed", Name: "Closed", Status: iam.OrgStatusSuspended}); err != nil {
		t.Fatal(err)
	}
	gone := httptest.NewServer(nil)
	gone.Close()
	external := &HTTPFunctionInvoker{BaseURL: invoker.BaseURL, Tokens: &auth.RequesterTokens{}}
	unreachable := &HTTPFunctionInvoker{BaseURL: invoker.BaseURL, Tokens: &auth.RequesterTokens{IAMURL: gone.URL, ServiceToken: "x", HTTP: gone.Client()}}
	for name, tc := range map[string]struct {
		invoker *HTTPFunctionInvoker
		org     string
		code    string
		retried bool
	}{
		"suspended organization":  {invoker, "closed", "PERMISSION_DENIED", false},
		"other identity provider": {external, "acme", "FUNCTION_UNAVAILABLE", true},
		"iam-service unreachable": {unreachable, "acme", "FUNCTION_UNAVAILABLE", true},
	} {
		_, err := tc.invoker.InvokeFunction(tenant.WithOrg(t.Context(), tc.org), "mro", "escalate", "whoRuns", map[string]any{"greeting": "hello"})
		if retried, code := classifyActionError(err); code != tc.code || retried != tc.retried {
			t.Errorf("%s: %v (code %s, retried %v), want %s, retried %v", name, err, code, retried, tc.code, tc.retried)
		}
	}
}
