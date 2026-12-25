package oms

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/acme/ontology/internal/platform/apperr"
	"github.com/acme/ontology/internal/spec"
)

func TestCallerObjectsAreReadAsTheCaller(t *testing.T) {
	var got []*http.Request
	var bodies []map[string]any
	answers := []string{}
	status := http.StatusOK
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body map[string]any
		_ = json.NewDecoder(r.Body).Decode(&body)
		got, bodies = append(got, r), append(bodies, body)
		w.WriteHeader(status)
		_, _ = w.Write([]byte(answers[0]))
		if len(answers) > 1 {
			answers = answers[1:]
		}
	}))
	defer srv.Close()
	t.Setenv("ONTO_QUERY_URL", srv.URL+"/")
	ont := &spec.CompiledOntology{APIName: "mro", Version: 7, ObjectTypes: map[string]*spec.ObjectType{"Bay": {APIName: "Bay", PrimaryKey: "no",
		Properties: map[string]*spec.Property{"no": {APIName: "no", Type: spec.TypeRef{Base: spec.TInteger}}}}}}
	request := func(path string) callerObjects {
		got, bodies = nil, nil
		r := httptest.NewRequest(http.MethodPost, path, nil)
		for name, v := range map[string]string{"Authorization": "Bearer ann", "X-Org-Id": "acme", "X-Actor-Department": "ops", "X-Onto-Scenario": "s1", "Cookie": "c"} {
			r.Header.Set(name, v)
		}
		return callerObjectsOf(r, ont)
	}

	answers = []string{`{"data":[{"pk":"1","properties":{"no":1,"cost":null},"__redacted":["cost"]}],"nextPageToken":"n"}`, `{"data":[{"pk":"3","properties":{"no":3}}]}`}
	views, err := request("/").ViewObjects(t.Context(), "Bay", []string{"1", "2", "3"})
	if err != nil || len(views) != 2 || views["1"].Redacted[0] != "cost" || views["3"].Properties["no"] != json.Number("3") {
		t.Fatalf("views = %+v, %v", views, err)
	}
	h := got[0].Header
	if got[0].URL.Path != "/api/v1/ontologies/mro/objects/Bay/search" || h.Get("Authorization") != "Bearer ann" || h.Get("X-Org-Id") != "acme" || h.Get("X-Actor-Department") != "ops" {
		t.Errorf("request %s with %v, want it to be made by the caller", got[0].URL, h)
	}
	if h.Get("X-Onto-Scenario") != "" || h.Get("Cookie") != "" || h.Get("X-Onto-Branch") != "" {
		t.Errorf("headers %v change what is read", h)
	}
	if raw, _ := json.Marshal(bodies[0]); string(raw) != `{"ontologyVersion":7,"pageSize":3,"where":{"in":{"field":"no","values":[1,2,3]}}}` || bodies[1]["pageToken"] != "n" {
		t.Errorf("bodies = %s, %v", raw, bodies[1])
	}

	answers = []string{`{"data":[]}`}
	if _, err := request("/?branch=draft").ViewObjects(t.Context(), "Bay", []string{"1"}); err != nil || got[0].Header.Get("X-Onto-Branch") != "draft" || bodies[0]["ontologyVersion"] != nil {
		t.Errorf("on a branch: %v, %v, %v", err, got[0].Header, bodies[0])
	}

	// Somebody who may not read the primary key must not learn it here either.
	status, answers = http.StatusForbidden, []string{`{"errorCode":"FIELD_NOT_PERMITTED","message":"no"}`}
	if views, err := request("/").ViewObjects(t.Context(), "Bay", []string{"1"}); err != nil || len(views) != 0 {
		t.Errorf("a primary key above the clearance: %v, %v", views, err)
	}
	for s, answer := range map[int]string{http.StatusForbidden: `{"errorCode":"PERMISSION_DENIED","message":"no"}`, http.StatusBadGateway: `<html>`, http.StatusOK: `{"data":`} {
		status, answers = s, []string{answer}
		if views, err := request("/").ViewObjects(t.Context(), "Bay", []string{"1"}); err == nil || views != nil || apperr.As(err).Code != "OBJECT_ACCESS_UNAVAILABLE" {
			t.Errorf("answer %d %s: %v, %v", s, answer, views, err)
		}
	}
	srv.Close()
	if _, err := request("/").ViewObjects(t.Context(), "Bay", []string{"1"}); err == nil || strings.Contains(apperr.As(err).Message, "127.0.0.1") || apperr.As(err).HTTPStatus != http.StatusServiceUnavailable {
		t.Errorf("no query-service: %v", err)
	}
}
