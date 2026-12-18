package secrets

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/acme/ontology/internal/spec"
	"github.com/acme/ontology/internal/tenant"
	"github.com/acme/ontology/internal/webhook"
)

type fixedSecret string

func (s fixedSecret) Secret(context.Context, string) (string, error) { return string(s), nil }
func (s fixedSecret) OrganizationSecret(context.Context, string) (string, error) {
	return string(s), nil
}

func TestWebhookStaysWithinTheEgressPolicy(t *testing.T) {
	hits := map[string]int{}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits[r.URL.Path]++
		if r.URL.Path == "/token" {
			w.Header().Set("Content-Type", "application/json")
			fmt.Fprintf(w, `{"access_token":"t%d","token_type":"Bearer","expires_in":3600}`, hits["/token"])
			return
		}
		fmt.Fprint(w, r.Header.Get("Authorization"))
	}))
	defer srv.Close()
	byName := strings.Replace(srv.URL, "127.0.0.1", "localhost", 1)
	ctx := context.Background()
	oauth := func(tokenHost string) webhook.SecretProvider {
		return fixedSecret(`{"clientId":"c","clientSecret":"s","tokenUrl":"` + tokenHost + `/token"}`)
	}
	call := webhook.Request{URL: srv.URL + "/hook", Auth: spec.WebhookAuth{Type: "oauth2_client_credentials", SecretRef: "env://ERP"}}

	// The name is allowed, the address behind it is not: refused for good, not retried.
	x := webhook.NewExecutor(nil, nil)
	x.Egress = NewEgressStore(nil, "*")
	if _, err := x.Do(ctx, webhook.Request{URL: byName + "/hook"}, ""); err == nil || !webhook.IsPermanent(err) || hits["/hook"] != 0 {
		t.Errorf("internal address: err = %v, hits = %v", err, hits)
	}

	// The OAuth token endpoint is an outbound request as well.
	x = webhook.NewExecutor(oauth(byName), nil)
	x.Egress = NewEgressStore(nil, "127.0.0.1")
	if _, err := x.Do(ctx, call, ""); err == nil || !strings.Contains(err.Error(), "egress denied") || len(hits) != 0 {
		t.Errorf("token endpoint outside the policy: err = %v, hits = %v", err, hits)
	}

	// Tokens are cached per tenant.
	x = webhook.NewExecutor(oauth(srv.URL), nil)
	x.Egress = NewEgressStore(nil, "127.0.0.1")
	for _, tc := range []struct{ org, want string }{{"default", "Bearer t1"}, {"default", "Bearer t1"}, {"acme", "Bearer t2"}} {
		resp, err := x.Do(tenant.WithOrg(ctx, tc.org), call, "")
		if err != nil || resp.Body != tc.want {
			t.Errorf("%s: response = %+v, %v, want token %q", tc.org, resp, err, tc.want)
		}
	}
}
