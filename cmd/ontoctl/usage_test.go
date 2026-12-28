package main

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestOntoctlUsageCommand(t *testing.T) {
	var capturedPath, capturedQuery, capturedClient string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		capturedPath = r.URL.Path
		capturedQuery = r.URL.RawQuery
		capturedClient = r.Header.Get("X-Onto-Client")
		_ = json.NewEncoder(w).Encode(usageResponseDTO{
			Ontology:               "mro",
			Days:                   30,
			SinceDate:              "2026-11-29",
			TotalReads:             42,
			TotalWrites:            5,
			TotalErrors:            1,
			ActiveConsumers:        2,
			DeprecatedActiveAssets: 1,
			Items: []usageItemDTO{
				{
					AssetKind:  "ObjectType",
					AssetName:  "LegacyDepot",
					Status:     "DEPRECATED",
					SunsetAt:   "2027-06-01T00:00:00Z",
					ReadCount:  30,
					WriteCount: 0,
					ErrorCount: 1,
					TotalCalls: 30,
					Consumers:  []usageConsumerDTO{{ConsumerID: "osdk/ts/mro", ReadCount: 30, TotalCalls: 30}},
				},
				{
					AssetKind:  "ActionType",
					AssetName:  "dispatchOrder",
					Status:     "ACTIVE",
					ReadCount:  12,
					WriteCount: 5,
					TotalCalls: 17,
					Consumers:  []usageConsumerDTO{{ConsumerID: "web-console", ReadCount: 12, WriteCount: 5, TotalCalls: 17}},
				},
			},
		})
	}))
	defer srv.Close()

	var stdout, stderr bytes.Buffer
	cmd := newRootCmd(&stdout, &stderr)
	cmd.SetArgs([]string{
		"usage", "mro",
		"--oms-url", srv.URL,
		"--days", "30",
		"--kind", "ObjectType",
		"--actor", "alice",
		"--deprecated-only",
	})
	if err := cmd.Execute(); err != nil {
		t.Fatalf("usage command failed: %v", err)
	}
	if capturedPath != "/api/v1/ontologies/mro/usage" {
		t.Fatalf("unexpected path %q", capturedPath)
	}
	if !strings.Contains(capturedQuery, "days=30") || !strings.Contains(capturedQuery, "assetKind=ObjectType") {
		t.Fatalf("unexpected query %q", capturedQuery)
	}
	if capturedClient != "ontoctl/usage" {
		t.Fatalf("expected X-Onto-Client=ontoctl/usage, got %q", capturedClient)
	}
	out := stdout.String()
	if !strings.Contains(out, "LegacyDepot") || !strings.Contains(out, "osdk/ts/mro(30)") {
		t.Fatalf("expected LegacyDepot telemetry in table output:\n%s", out)
	}
	if strings.Contains(out, "dispatchOrder") {
		t.Fatalf("expected --deprecated-only to exclude ACTIVE dispatchOrder:\n%s", out)
	}

	stdout.Reset()
	cmdJSON := newRootCmd(&stdout, &stderr)
	cmdJSON.SetArgs([]string{"usage", "mro", "--oms-url", srv.URL, "--actor", "alice", "--json"})
	if err := cmdJSON.Execute(); err != nil {
		t.Fatalf("usage --json failed: %v", err)
	}
	var decoded usageResponseDTO
	if err := json.Unmarshal(stdout.Bytes(), &decoded); err != nil {
		t.Fatalf("unmarshal json output: %v", err)
	}
	if len(decoded.Items) != 2 || decoded.DeprecatedActiveAssets != 1 {
		t.Fatalf("unexpected json output: %+v", decoded)
	}
}
