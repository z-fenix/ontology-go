//go:build integration

package oms

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/acme/ontology/internal/auth"
)

// limitedAdmin signs an administrator in with a token that covers only these ontologies (nil: all).
type limitedAdmin []string

func (l limitedAdmin) Authenticate(*http.Request) (auth.Principal, error) {
	return auth.Principal{ID: "alice", Kind: auth.KindUser, Groups: []string{"sys_admin"}, AllowedOntologies: l}, nil
}

func TestLimitedTokensSeeOnlyTheirOntologies(t *testing.T) {
	ctx, _, svc, store := setup(t)
	if _, err := svc.Publish(ctx, PublishInput{Ontology: "mro", Files: files(woYAML("")), Actor: "alice"}); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		token  limitedAdmin
		listed int
		export int
	}{{nil, 1, http.StatusOK}, {limitedAdmin{"mro"}, 1, http.StatusOK}, {limitedAdmin{"supply_chain"}, 0, http.StatusForbidden}} {
		h := NewHandler(svc, store, tc.token, nil).Routes()
		list := httptest.NewRecorder()
		h.ServeHTTP(list, httptest.NewRequest("GET", "/api/v1/ontologies", nil))
		var out struct {
			Ontologies []OntologySummary `json:"ontologies"`
		}
		_ = json.Unmarshal(list.Body.Bytes(), &out)
		if list.Code != http.StatusOK || len(out.Ontologies) != tc.listed {
			t.Errorf("token for %v lists %d: %s", tc.token, list.Code, list.Body)
		}
		exp := httptest.NewRecorder()
		h.ServeHTTP(exp, httptest.NewRequest("POST", "/api/v1/packages/export", strings.NewReader(`{"ontology":"mro","packageName":"mro","packageVersion":"1.0.0"}`)))
		if exp.Code != tc.export {
			t.Errorf("token for %v exports mro: %d, want %d: %.200s", tc.token, exp.Code, tc.export, exp.Body)
		}
	}
}
