package iam

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"

	"github.com/acme/ontology/internal/auth"
	"github.com/acme/ontology/internal/objstore"
	"github.com/acme/ontology/internal/query"
	"github.com/acme/ontology/internal/spec"
)

type orderStore struct{ query.Store }

func (orderStore) GetMany(_ context.Context, _ *spec.CompiledOntology, refs []objstore.ObjectRef) (map[objstore.ObjectRef]*objstore.Object, error) {
	out := map[objstore.ObjectRef]*objstore.Object{}
	for _, ref := range refs {
		out[ref] = &objstore.Object{Ref: ref, Props: map[string]any{"orderId": ref.PK}}
	}
	return out, nil
}

// onlyOrderOne lets sales_li view order O-1. Like OpenFGA, it refuses names with more than one colon.
type onlyOrderOne struct{}

func (onlyOrderOne) Check(_ context.Context, user, _, object string) (bool, error) {
	if strings.Count(user, ":") != 1 {
		return false, errors.New("the 'user' field is malformed")
	}
	return user == "user:sales_li" && object == "order:O-1", nil
}

type oneOntology struct{ ont *spec.CompiledOntology }

func (o oneOntology) Active(context.Context) (*spec.CompiledOntology, error) { return o.ont, nil }
func (o oneOntology) Get(context.Context, int64) (*spec.CompiledOntology, error) {
	return o.ont, nil
}

// An agent that exchanged its user's token (as the MCP server does) reads what that user may view, in the
// ontologies an administrator granted the agent.
func TestDelegatedAgentReadsTheObjectsOfItsUser(t *testing.T) {
	svc, _, srv, _ := newTestIAM(t)
	verifier, err := auth.NewOIDCVerifier(t.Context(), srv.URL, []string{"ontology-api"}, auth.Options{AllowHTTP: true})
	if err != nil {
		t.Fatal(err)
	}
	order := &spec.ObjectType{APIName: "Order", PrimaryKey: "orderId", PropertyOrder: []string{"orderId"},
		Properties: map[string]*spec.Property{"orderId": {APIName: "orderId"}}, Authz: &spec.ObjectAuthz{FGAType: "order"}}
	ont := &spec.CompiledOntology{APIName: "orders", Version: 1, ObjectTypes: map[string]*spec.ObjectType{"Order": order}}
	api := httptest.NewServer((&query.Handler{
		Service:          &query.Service{Ontologies: oneOntology{ont}, Store: orderStore{}, Authz: onlyOrderOne{}},
		AllowAnyOntology: true,
		Auth:             &auth.BearerAuthenticator{Verifier: verifier, EnforceScopes: true},
	}).Routes())
	defer api.Close()

	agent, err := svc.Store.GetApplication(t.Context(), "ontology-agent-delegator")
	if err != nil {
		t.Fatal(err)
	}
	agent.AllowedOntologies = []string{"sales"}
	if err := svc.Store.UpsertApplication(t.Context(), agent); err != nil {
		t.Fatal(err)
	}
	user := limitedToken(t, svc, "sales_li", "ontology-cli", "ontology:read")
	resp, err := http.PostForm(srv.URL+"/oauth/token", url.Values{
		"grant_type": {"urn:ietf:params:oauth:grant-type:token-exchange"}, "client_id": {"ontology-agent-delegator"},
		"client_secret": {"ontology-mcp-secret"}, "subject_token": {user}, "audience": {"ontology-api"}, "scope": {"ontology:read"},
	})
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	var tok TokenResponse
	if err := json.NewDecoder(resp.Body).Decode(&tok); err != nil || tok.AccessToken == "" {
		t.Fatalf("exchange: HTTP %d, %v", resp.StatusCode, err)
	}
	for path, want := range map[string]int{
		"sales/objects/Order/O-1":  http.StatusOK,
		"sales/objects/Order/O-2":  http.StatusNotFound,
		"orders/objects/Order/O-1": http.StatusForbidden, // not granted
	} {
		if got := callAPI(t, "GET", api.URL+"/api/v1/ontologies/"+path, tok.AccessToken, ""); got.Status != want {
			t.Errorf("%s: HTTP %d %v, want %d", path, got.Status, got.Body, want)
		}
	}
}
