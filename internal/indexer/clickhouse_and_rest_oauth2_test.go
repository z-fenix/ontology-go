package indexer

import (
	"context"
	"encoding/json"
	"fmt"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/ClickHouse/clickhouse-go/v2"

	"github.com/acme/ontology/internal/connector"
	"github.com/acme/ontology/internal/spec"
)

type staticSecretProvider map[string]string

func (s staticSecretProvider) Secret(_ context.Context, ref string) (string, error) {
	if v, ok := s[ref]; ok {
		return v, nil
	}
	return "", fmt.Errorf("secret %q not found", ref)
}

func TestClickHouseOptionsParsingAndEgressDialer(t *testing.T) {
	var dialedAddr string
	dialer := func(_ context.Context, _, addr string) (net.Conn, error) {
		dialedAddr = addr
		return nil, fmt.Errorf("egress-probe-ok")
	}

	opts, err := ParseClickHouseOptions("clickhouse://analyst:secret@ch.internal:9000/telemetry", spec.Connector{Kind: "clickhouse"}, dialer)
	if err != nil {
		t.Fatalf("ParseClickHouseOptions native: %v", err)
	}
	if opts.Protocol != clickhouse.Native || opts.Auth.Database != "telemetry" || opts.Auth.Username != "analyst" {
		t.Fatalf("unexpected clickhouse native options: %+v", opts)
	}
	if opts.DialContext == nil {
		t.Fatalf("expected custom egress DialContext to be wired")
	}
	_, _ = opts.DialContext(context.Background(), "ch.internal:9000")
	if dialedAddr != "ch.internal:9000" {
		t.Fatalf("expected custom dialer invoked for ch.internal:9000, got %q", dialedAddr)
	}

	httpOpts, err := ParseClickHouseOptions("http://default:pw@ch-http.internal:8123", spec.Connector{Kind: "clickhouse", Database: "metrics"}, nil)
	if err != nil {
		t.Fatalf("ParseClickHouseOptions http: %v", err)
	}
	if httpOpts.Protocol != clickhouse.HTTP || httpOpts.Auth.Database != "metrics" {
		t.Fatalf("unexpected clickhouse http options: %+v", httpOpts)
	}

	if got := chTableIdent("analytics.work`orders"); got != "`analytics`.`work``orders`" {
		t.Fatalf("unexpected chTableIdent escaping: %s", got)
	}
}

func TestRESTOAuth2ClientCredentialsAndAllPaginationModes(t *testing.T) {
	connector.ClearOAuth2TokenCache()
	var tokenCalls atomic.Int32
	var apiSrvURL string

	tokenSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		tokenCalls.Add(1)
		_ = r.ParseForm()
		if r.FormValue("grant_type") != "client_credentials" || r.FormValue("client_id") != "onto-svc" || r.FormValue("client_secret") != "s3cr3t-val" {
			http.Error(w, "invalid client", http.StatusUnauthorized)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"access_token": "tok_cached_123",
			"token_type":   "Bearer",
			"expires_in":   3600,
		})
	}))
	defer tokenSrv.Close()

	apiSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer tok_cached_123" {
			http.Error(w, "missing oauth2 bearer token", http.StatusUnauthorized)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/cursor-items":
			cur := r.URL.Query().Get("cursor")
			if cur == "" {
				_ = json.NewEncoder(w).Encode(map[string]any{
					"meta": map[string]any{"nextCursor": "c2"},
					"data": []map[string]any{{"id": "A1", "status": "OPEN", "updated_at": "2026-12-20T00:00:00Z"}},
				})
			} else {
				_ = json.NewEncoder(w).Encode(map[string]any{
					"meta": map[string]any{"nextCursor": ""},
					"data": []map[string]any{{"id": "A2", "status": "CLOSED", "updated_at": "2026-12-21T00:00:00Z"}},
				})
			}
		case "/page-items":
			pg := r.URL.Query().Get("page")
			if pg == "1" {
				_ = json.NewEncoder(w).Encode(map[string]any{
					"items": []map[string]any{{"id": "P1"}, {"id": "P2"}},
				})
			} else {
				_ = json.NewEncoder(w).Encode(map[string]any{
					"items": []map[string]any{{"id": "P3"}},
				})
			}
		case "/offset-items":
			off := r.URL.Query().Get("offset")
			if off == "0" {
				_ = json.NewEncoder(w).Encode(map[string]any{
					"items": []map[string]any{{"id": "O1"}, {"id": "O2"}},
				})
			} else {
				_ = json.NewEncoder(w).Encode(map[string]any{"items": []map[string]any{}})
			}
		case "/link-items":
			if r.URL.Query().Get("p") == "" {
				w.Header().Set("Link", fmt.Sprintf(`<%s/link-items?p=2>; rel="next"`, apiSrvURL))
				_ = json.NewEncoder(w).Encode([]map[string]any{{"id": "L1"}})
			} else {
				_ = json.NewEncoder(w).Encode([]map[string]any{{"id": "L2"}})
			}
		default:
			http.NotFound(w, r)
		}
	}))
	defer apiSrv.Close()
	apiSrvURL = apiSrv.URL

	secretsProv := staticSecretProvider{"vault://partner/secret": "s3cr3t-val"}
	addr := connector.Addresses{Secrets: secretsProv}
	oauthCfg := &spec.ConnectorOAuth2{
		TokenURL:        tokenSrv.URL,
		ClientID:        "onto-svc",
		ClientSecretRef: "vault://partner/secret",
		Scope:           "items:read",
	}

	ot := &spec.ObjectType{
		APIName:       "PartnerItem",
		PrimaryKey:    "id",
		PropertyOrder: []string{"id", "status"},
		Properties: map[string]*spec.Property{
			"id":     {APIName: "id", Column: "id", Type: spec.TypeRef{Base: spec.TString}},
			"status": {APIName: "status", Column: "status", Type: spec.TypeRef{Base: spec.TString}},
		},
		Datasource: &spec.Datasource{
			Connector:       "partner",
			Endpoint:        "/cursor-items",
			ItemsPath:       "data",
			TimestampColumn: "updated_at",
		},
	}

	// 1. Cursor pagination + OAuth2 via RESTSource.ReadChanges
	src := &RESTSource{
		ConnectorName: "partner",
		Connector: spec.Connector{
			Kind:       "rest",
			BaseURL:    apiSrv.URL,
			OAuth2:     oauthCfg,
			Pagination: &spec.ConnectorPagination{Mode: "cursor", CursorParam: "cursor", CursorPath: "meta.nextCursor", PageSize: 1},
		},
		Addresses: addr,
	}
	plan, err := planFor(ot)
	if err != nil {
		t.Fatalf("planFor: %v", err)
	}
	since := time.Date(2026, 12, 20, 12, 0, 0, 0, time.UTC)
	rows, err := src.ReadChanges(context.Background(), plan, &since, "", 10)
	if err != nil {
		t.Fatalf("ReadChanges cursor: %v", err)
	}
	if len(rows) != 1 || rows[0].PK != "A2" {
		t.Fatalf("expected incremental filter to yield only A2, got %+v", rows)
	}
	allRows, err := src.ReadPage(context.Background(), plan, "", 10)
	if err != nil || len(allRows) != 2 {
		t.Fatalf("expected 2 cursor-paginated rows, got %d err=%v", len(allRows), err)
	}

	// 2. Page pagination
	base, _ := addr.BaseURL(context.Background(), "partner", src.Connector)
	authHdr, _ := addr.Authorization(context.Background(), src.Connector)
	pageRecs, err := FetchRESTPages(context.Background(), nil, base, "/page-items", authHdr, nil,
		&spec.ConnectorPagination{Mode: "page", PageSize: 2}, nil, "items")
	if err != nil || len(pageRecs) != 3 {
		t.Fatalf("expected 3 page-paginated rows, got %d err=%v", len(pageRecs), err)
	}

	// 3. Offset pagination
	offRecs, err := FetchRESTPages(context.Background(), nil, base, "/offset-items", authHdr, nil,
		&spec.ConnectorPagination{Mode: "offset", PageSize: 2}, nil, "items")
	if err != nil || len(offRecs) != 2 {
		t.Fatalf("expected 2 offset-paginated rows, got %d err=%v", len(offRecs), err)
	}

	// 4. Link header pagination
	linkRecs, err := FetchRESTPages(context.Background(), nil, base, "/link-items", authHdr, nil,
		&spec.ConnectorPagination{Mode: "linkHeader"}, nil, "")
	if err != nil || len(linkRecs) != 2 || fmt.Sprint(linkRecs[1]["id"]) != "L2" {
		t.Fatalf("expected 2 linkHeader-paginated rows ending in L2, got %+v err=%v", linkRecs, err)
	}

	// OAuth2 token MUST have been exchanged ONCE and cached across all calls!
	if got := tokenCalls.Load(); got != 1 {
		t.Fatalf("expected OAuth2 token cached (1 exchange), got %d calls", got)
	}
	if !strings.HasPrefix(authHdr, "Bearer tok_cached_123") {
		t.Fatalf("unexpected auth header %q", authHdr)
	}
}
