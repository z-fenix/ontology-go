package writeback

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/acme/ontology/internal/attachment"
	"github.com/acme/ontology/internal/connector"
	"github.com/acme/ontology/internal/indexer"
	"github.com/acme/ontology/internal/spec"
)

type memoryBlobStore struct {
	objects map[string][]byte
}

func (m *memoryBlobStore) PresignPut(_, _ string, _ time.Duration, _ time.Time) (attachment.PresignedRequest, error) {
	return attachment.PresignedRequest{}, nil
}
func (m *memoryBlobStore) PresignGet(_, _, _ string, _ time.Duration, _ time.Time) (attachment.PresignedRequest, error) {
	return attachment.PresignedRequest{}, nil
}
func (m *memoryBlobStore) PutObject(_ context.Context, key, _ string, data []byte) error {
	if m.objects == nil {
		m.objects = map[string][]byte{}
	}
	m.objects[key] = append([]byte(nil), data...)
	return nil
}
func (m *memoryBlobStore) GetObject(_ context.Context, key string, _ int64) ([]byte, error) {
	b, ok := m.objects[key]
	if !ok {
		return nil, fmt.Errorf("not found: %s", key)
	}
	return b, nil
}
func (m *memoryBlobStore) HeadObject(_ context.Context, key string) (int64, bool, error) {
	b, ok := m.objects[key]
	return int64(len(b)), ok, nil
}
func (m *memoryBlobStore) DeleteObject(_ context.Context, key string) error {
	delete(m.objects, key)
	return nil
}

type wbStaticSecrets map[string]string

func (s wbStaticSecrets) Secret(_ context.Context, ref string) (string, error) {
	if v, ok := s[ref]; ok {
		return v, nil
	}
	return "", fmt.Errorf("secret %q missing", ref)
}

func TestMSSQLMergeSQLBuilder(t *testing.T) {
	stmt, args := buildMSSQLMergeSQL(
		mssqlTableIdent("dbo.work_orders"),
		"order_id",
		[]string{"order_id", "status", "metadata"},
		[]any{"WO-101", "RELEASED", map[string]any{"priority": 1}},
	)
	if !strings.Contains(stmt, "MERGE [dbo].[work_orders] AS target") ||
		!strings.Contains(stmt, "ON target.[order_id] = src.[order_id]") ||
		!strings.Contains(stmt, "WHEN MATCHED THEN UPDATE SET target.[status] = src.[status], target.[metadata] = src.[metadata]") ||
		!strings.Contains(stmt, "WHEN NOT MATCHED THEN INSERT ([order_id], [status], [metadata]) VALUES (src.[order_id], src.[status], src.[metadata]);") {
		t.Fatalf("unexpected MSSQL MERGE SQL:\n%s", stmt)
	}
	if len(args) != 3 {
		t.Fatalf("expected 3 named SQL args, got %d", len(args))
	}
}

func TestS3ParquetWritebackRoundTrip(t *testing.T) {
	blobs := &memoryBlobStore{}
	tgt := &s3ParquetTarget{storage: blobs, prefix: "exports/mro"}
	ev := DeliveryEvent{
		OutboxID:       42,
		IdempotencyKey: "wb-wo-101-v3",
		Ontology:       "mro",
		ObjectType:     "WorkOrder",
		PK:             "WO-101",
		Op:             "MODIFY",
		OccurredAt:     time.Date(2026, 12, 23, 10, 30, 0, 0, time.UTC),
		MappedProps:    map[string]any{"status": "IN_PROGRESS", "cost": 1250.5},
	}
	if err := tgt.Deliver(context.Background(), ev); err != nil {
		t.Fatalf("s3ParquetTarget.Deliver: %v", err)
	}
	wantKey := "exports/mro/work_order/dt=2026-12-23/wb-wo-101-v3.parquet"
	raw, ok := blobs.objects[wantKey]
	if !ok || len(raw) < 32 {
		t.Fatalf("expected parquet object at %q, got keys=%v", wantKey, blobs.objects)
	}
	decoded, err := indexer.ReadParquetBytes(raw, nil)
	if err != nil {
		t.Fatalf("ReadParquetBytes round-trip failed: %v", err)
	}
	if len(decoded) != 1 || fmt.Sprint(decoded[0]["pk"]) != "WO-101" || fmt.Sprint(decoded[0]["op"]) != "MODIFY" {
		t.Fatalf("unexpected decoded parquet rows: %+v", decoded)
	}
}

func TestRESTWritebackOAuth2IdempotencyAndRetryClassification(t *testing.T) {
	connector.ClearOAuth2TokenCache()
	tokenSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{"access_token": "wb_tok_99", "expires_in": 3600})
	}))
	defer tokenSrv.Close()

	var gotAuth, gotIdemp string
	var gotBody DeliveryEvent
	statusCode := http.StatusOK
	apiSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotAuth = r.Header.Get("Authorization")
		gotIdemp = r.Header.Get("X-Onto-Idempotency-Key")
		_ = json.NewDecoder(r.Body).Decode(&gotBody)
		w.WriteHeader(statusCode)
	}))
	defer apiSrv.Close()

	conn := spec.Connector{
		Kind:    "rest",
		BaseURL: apiSrv.URL,
		OAuth2: &spec.ConnectorOAuth2{
			TokenURL:        tokenSrv.URL,
			ClientID:        "wb-client",
			ClientSecretRef: "vault://wb/secret",
		},
	}
	tgt := &restTarget{
		connectorName: "partner_rest",
		conn:          conn,
		endpoint:      "/v1/events",
		method:        http.MethodPost,
		addresses:     connector.Addresses{Secrets: wbStaticSecrets{"vault://wb/secret": "top-secret"}},
		client:        apiSrv.Client(),
	}
	ev := DeliveryEvent{
		OutboxID:       7,
		IdempotencyKey: "idemp-77",
		Ontology:       "mro",
		ObjectType:     "WorkOrder",
		PK:             "WO-77",
		Op:             "CREATE",
		OccurredAt:     time.Now().UTC(),
		MappedProps:    map[string]any{"status": "OPEN"},
	}

	if err := tgt.Deliver(context.Background(), ev); err != nil {
		t.Fatalf("restTarget.Deliver 200: %v", err)
	}
	if gotAuth != "Bearer wb_tok_99" || gotIdemp != "idemp-77" || gotBody.PK != "WO-77" {
		t.Fatalf("unexpected delivered request: auth=%q idemp=%q pk=%q", gotAuth, gotIdemp, gotBody.PK)
	}

	// 429 must be classified as retryable + holdsSink.
	statusCode = http.StatusTooManyRequests
	err429 := tgt.Deliver(context.Background(), ev)
	if !retryable(err429) || !holdsSink(err429) {
		t.Fatalf("expected 429 to be unavailable(retryable+hold), got err=%v", err429)
	}

	// 401 must hold sink without retrying same broken creds.
	statusCode = http.StatusUnauthorized
	err401 := tgt.Deliver(context.Background(), ev)
	if retryable(err401) || !holdsSink(err401) {
		t.Fatalf("expected 401 to be unusable(hold, non-retryable), got err=%v", err401)
	}
}
