package oms

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/acme/ontology/internal/objstore"
	"github.com/acme/ontology/internal/platform/apperr"
	"github.com/acme/ontology/internal/platform/httpx"
	"github.com/acme/ontology/internal/secrets"
	"github.com/acme/ontology/internal/spec"
	"github.com/acme/ontology/internal/tenant"
)

const (
	// MaxPushIngestRows enforces the per-request batch ceiling for Webhook Push ingestion.
	MaxPushIngestRows = 5000
	// MaxPushIngestBodyBytes caps raw HTTP request bodies accepted by POST /api/v1/ingest.
	MaxPushIngestBodyBytes = 32 << 20
	// PushReplayWindow rejects signed timestamps more than ±5 minutes from server clock.
	PushReplayWindow = 5 * time.Minute

	// HeaderPushSignature is the primary HMAC-SHA256 signature header ("sha256=<hex>").
	HeaderPushSignature = "X-Onto-Signature"
	// HeaderPushTimestamp is the primary Unix-seconds timestamp header bound into the HMAC.
	HeaderPushTimestamp = "X-Onto-Timestamp"
	// HeaderPushIdempotencyKey uniquely identifies a push batch for deduplication.
	HeaderPushIdempotencyKey = "Idempotency-Key"
	// HeaderPushOrg selects the target tenant for unauthenticated HMAC push requests.
	HeaderPushOrg = "X-Onto-Org"
)

// PushIngestRequest is the JSON payload accepted by POST /api/v1/ingest/{ont}/{objectType}.
type PushIngestRequest struct {
	Rows  []map[string]any `json:"rows"`
	Actor string           `json:"actor,omitempty"`
}

// PushIngestReceipt summarizes one processed or deduplicated Webhook Push batch.
type PushIngestReceipt struct {
	ID             string    `json:"id"`
	Ontology       string    `json:"ontology"`
	ObjectType     string    `json:"objectType"`
	Connector      string    `json:"connector"`
	IdempotencyKey string    `json:"idempotencyKey"`
	PayloadSHA256  string    `json:"payloadSha256,omitempty"`
	AcceptedRows   int       `json:"acceptedRows"`
	InsertedRows   int       `json:"insertedRows"`
	UpdatedRows    int       `json:"updatedRows"`
	UnchangedRows  int       `json:"unchangedRows"`
	Actor          string    `json:"actor,omitempty"`
	Deduplicated   bool      `json:"deduplicated"`
	ReceivedAt     time.Time `json:"receivedAt"`
}

func (h *Handler) nowUTC() time.Time {
	if h.nowFn != nil {
		return h.nowFn().UTC()
	}
	return time.Now().UTC()
}

// pushIngest ingests external webhook rows into a webhook_push-backed object type after
// verifying HMAC-SHA256 signature, ±5 minute replay timestamp, mandatory Idempotency-Key,
// and <= 5,000 row batch cap. Writes go through objstore.UpsertFromSourceWith so user
// action edits (_edited_props) are preserved and edits.outbox events are emitted.
func (h *Handler) pushIngest(w http.ResponseWriter, r *http.Request) {
	ontName := strings.TrimSpace(chi.URLParam(r, "ont"))
	objTypeName := strings.TrimSpace(chi.URLParam(r, "objectType"))
	orgID := strings.TrimSpace(r.Header.Get(HeaderPushOrg))
	if orgID == "" {
		orgID = tenant.DefaultOrgID
	}
	ctx := tenant.WithOrg(r.Context(), orgID)

	idemKey := strings.TrimSpace(r.Header.Get(HeaderPushIdempotencyKey))
	if idemKey == "" {
		httpx.WriteError(w, r, apperr.BadRequest("IDEMPOTENCY_KEY_REQUIRED", "Idempotency-Key header is required"))
		return
	}
	if len(idemKey) > 200 {
		httpx.WriteError(w, r, apperr.BadRequest("IDEMPOTENCY_KEY_INVALID", "Idempotency-Key must be at most 200 characters"))
		return
	}

	tsHeader := strings.TrimSpace(r.Header.Get(HeaderPushTimestamp))
	if tsHeader == "" {
		tsHeader = strings.TrimSpace(r.Header.Get(secrets.HeaderWebhookTimestamp))
	}
	sigHeader := strings.TrimSpace(r.Header.Get(HeaderPushSignature))
	if sigHeader == "" {
		sigHeader = strings.TrimSpace(r.Header.Get(secrets.HeaderWebhookSignature))
	}
	if tsHeader == "" || sigHeader == "" {
		httpx.WriteError(w, r, apperr.New(http.StatusUnauthorized, "PUSH_SIGNATURE_REQUIRED",
			"%s and %s headers are required", HeaderPushSignature, HeaderPushTimestamp))
		return
	}

	tsUnix, err := strconv.ParseInt(tsHeader, 10, 64)
	if err != nil {
		httpx.WriteError(w, r, apperr.New(http.StatusUnauthorized, "PUSH_TIMESTAMP_INVALID",
			"%s must be a Unix timestamp in seconds", HeaderPushTimestamp))
		return
	}
	now := h.nowUTC()
	skew := now.Sub(time.Unix(tsUnix, 0).UTC())
	if skew < 0 {
		skew = -skew
	}
	if skew > PushReplayWindow {
		httpx.WriteError(w, r, apperr.New(http.StatusUnauthorized, "PUSH_TIMESTAMP_EXPIRED",
			"request timestamp is outside the ±5 minute replay window"))
		return
	}

	rawBody, err := io.ReadAll(io.LimitReader(r.Body, MaxPushIngestBodyBytes+1))
	if err != nil {
		httpx.WriteError(w, r, apperr.BadRequest("INVALID_BODY", "read request body: %v", err))
		return
	}
	if len(rawBody) > MaxPushIngestBodyBytes {
		httpx.WriteError(w, r, apperr.New(http.StatusRequestEntityTooLarge, "PAYLOAD_TOO_LARGE",
			"push ingest payload exceeds %d bytes", MaxPushIngestBodyBytes))
		return
	}

	if h.store == nil {
		httpx.WriteError(w, r, apperr.New(http.StatusServiceUnavailable, "OMS_UNAVAILABLE", "ontology store is unavailable"))
		return
	}
	compiled, err := h.store.GetActiveCompiled(ctx, ontName)
	if err != nil {
		if errors.Is(err, ErrNoActive) {
			httpx.WriteError(w, r, apperr.NotFound("ontology %q has no active version", ontName))
			return
		}
		httpx.WriteError(w, r, err)
		return
	}
	ot := compiled.ObjectTypes[objTypeName]
	if ot == nil {
		httpx.WriteError(w, r, apperr.NotFound("object type %q not found in ontology %q", objTypeName, ontName))
		return
	}

	wantConnector := strings.TrimSpace(r.URL.Query().Get("connector"))
	ds, dsIdx, connName, conn, err := resolveWebhookPushBinding(compiled, ot, wantConnector)
	if err != nil {
		httpx.WriteError(w, r, err)
		return
	}

	secretVal, err := h.resolvePushSecret(ctx, orgID, conn.HMACSecretRef)
	if err == nil && strings.TrimSpace(secretVal) == "" {
		err = errors.New("the secret is empty")
	}
	if err != nil {
		httpx.WriteError(w, r, apperr.New(http.StatusServiceUnavailable, "PUSH_SECRET_UNAVAILABLE",
			"unable to resolve webhook_push HMAC secret %q: %v", conn.HMACSecretRef, err))
		return
	}
	if !secrets.VerifyWebhookSignature(secretVal, tsHeader, sigHeader, rawBody, now, PushReplayWindow) {
		httpx.WriteError(w, r, apperr.New(http.StatusUnauthorized, "PUSH_SIGNATURE_INVALID",
			"HMAC-SHA256 signature verification failed"))
		return
	}

	var req PushIngestRequest
	dec := json.NewDecoder(bytes.NewReader(rawBody))
	dec.UseNumber()
	if err := dec.Decode(&req); err != nil {
		httpx.WriteError(w, r, apperr.BadRequest("INVALID_JSON", "invalid push ingest JSON: %v", err))
		return
	}
	if len(req.Rows) == 0 {
		httpx.WriteError(w, r, apperr.BadRequest("EMPTY_PUSH_BATCH", "rows must contain at least one record"))
		return
	}
	if len(req.Rows) > MaxPushIngestRows {
		httpx.WriteError(w, r, apperr.BadRequest("PUSH_BATCH_LIMIT_EXCEEDED",
			"push ingest batch has %d rows, exceeding hard limit %d", len(req.Rows), MaxPushIngestRows))
		return
	}

	sourceRows, err := buildPushSourceRows(ot, ds, req.Rows, now)
	if err != nil {
		httpx.WriteError(w, r, err)
		return
	}

	pool, ok := h.store.db.(*pgxpool.Pool)
	if !ok || pool == nil {
		httpx.WriteError(w, r, apperr.New(http.StatusServiceUnavailable, "OMS_UNAVAILABLE", "database pool is unavailable"))
		return
	}

	sum := sha256.Sum256(rawBody)
	payloadSHA := hex.EncodeToString(sum[:])
	sourceID := ""
	if ot.IsMultiDatasource() {
		sourceID = ds.EffectiveID(dsIdx)
	}
	actor := strings.TrimSpace(req.Actor)
	if actor == "" {
		actor = "webhook_push:" + connName
	}

	var receipt PushIngestReceipt
	err = tenant.WithTx(ctx, pool, func(tx pgx.Tx) error {
		// Serialize identical (org, ontology, object_type, idempotency_key) requests safely.
		var existing PushIngestReceipt
		qErr := tx.QueryRow(ctx, `
SELECT id, ontology, object_type, connector, idempotency_key, payload_sha256,
       accepted_rows, inserted_rows, updated_rows, unchanged_rows, actor, received_at
FROM indexer.push_ingest_receipt
WHERE org_id = $1 AND ontology = $2 AND object_type = $3 AND idempotency_key = $4
FOR UPDATE`, orgID, ontName, objTypeName, idemKey).Scan(
			&existing.ID, &existing.Ontology, &existing.ObjectType, &existing.Connector,
			&existing.IdempotencyKey, &existing.PayloadSHA256, &existing.AcceptedRows,
			&existing.InsertedRows, &existing.UpdatedRows, &existing.UnchangedRows,
			&existing.Actor, &existing.ReceivedAt,
		)
		if qErr == nil {
			if existing.PayloadSHA256 != payloadSHA {
				return apperr.New(http.StatusConflict, "IDEMPOTENCY_CONFLICT",
					"Idempotency-Key %q was already used with a different payload", idemKey)
			}
			existing.Deduplicated = true
			receipt = existing
			return nil
		}
		if !errors.Is(qErr, pgx.ErrNoRows) {
			return qErr
		}

		osStore := objstore.New(pool)
		if h.vault != nil {
			osStore.CipherSealer = h.vault.SealCipherEnvelopeOnly
		} else if h.secrets != nil && h.secrets.BuiltIn != nil {
			osStore.CipherSealer = h.secrets.BuiltIn.SealCipherEnvelopeOnly
		}
		st, uErr := osStore.UpsertFromSourceWith(ctx, tx, compiled, objTypeName, sourceRows, objstore.SyncOptions{
			EmitOutbox: true,
			SourceID:   sourceID,
		})
		if uErr != nil {
			return uErr
		}

		receipt = PushIngestReceipt{
			ID:             uuid.NewString(),
			Ontology:       ontName,
			ObjectType:     objTypeName,
			Connector:      connName,
			IdempotencyKey: idemKey,
			PayloadSHA256:  payloadSHA,
			AcceptedRows:   len(sourceRows),
			InsertedRows:   st.Inserted,
			UpdatedRows:    st.Updated,
			UnchangedRows:  st.Unchanged,
			Actor:          actor,
			Deduplicated:   false,
			ReceivedAt:     now,
		}
		_, insErr := tx.Exec(ctx, `
INSERT INTO indexer.push_ingest_receipt (
  id, org_id, ontology, object_type, connector, idempotency_key, payload_sha256,
  accepted_rows, inserted_rows, updated_rows, unchanged_rows, actor, received_at
) VALUES ($1,$2,$3,$4,$5,$6,$7,$8,$9,$10,$11,$12,$13)`,
			receipt.ID, orgID, receipt.Ontology, receipt.ObjectType, receipt.Connector,
			receipt.IdempotencyKey, receipt.PayloadSHA256, receipt.AcceptedRows,
			receipt.InsertedRows, receipt.UpdatedRows, receipt.UnchangedRows,
			receipt.Actor, receipt.ReceivedAt,
		)
		return insErr
	})
	if err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	httpx.WriteJSON(w, http.StatusOK, receipt)
}

func (h *Handler) listPushIngestReceipts(w http.ResponseWriter, r *http.Request) {
	if h.store == nil {
		httpx.WriteJSON(w, http.StatusOK, map[string]any{"receipts": []PushIngestReceipt{}})
		return
	}
	pool, ok := h.store.db.(*pgxpool.Pool)
	if !ok || pool == nil {
		httpx.WriteJSON(w, http.StatusOK, map[string]any{"receipts": []PushIngestReceipt{}})
		return
	}
	ontName := strings.TrimSpace(chi.URLParam(r, "ont"))
	objectType := strings.TrimSpace(r.URL.Query().Get("objectType"))
	limit := 50
	if raw := strings.TrimSpace(r.URL.Query().Get("limit")); raw != "" {
		if n, err := strconv.Atoi(raw); err == nil && n > 0 && n <= 200 {
			limit = n
		}
	}
	orgID := tenant.OrgFrom(r.Context())
	receipts := []PushIngestReceipt{}
	err := tenant.WithReadTx(r.Context(), pool, func(tx pgx.Tx) error {
		rows, err := tx.Query(r.Context(), `
SELECT id, ontology, object_type, connector, idempotency_key, payload_sha256,
       accepted_rows, inserted_rows, updated_rows, unchanged_rows, actor, received_at
FROM indexer.push_ingest_receipt
WHERE org_id = $1 AND ontology = $2 AND ($3 = '' OR object_type = $3)
ORDER BY received_at DESC, id DESC
LIMIT $4`, orgID, ontName, objectType, limit)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var rec PushIngestReceipt
			if err := rows.Scan(
				&rec.ID, &rec.Ontology, &rec.ObjectType, &rec.Connector,
				&rec.IdempotencyKey, &rec.PayloadSHA256, &rec.AcceptedRows,
				&rec.InsertedRows, &rec.UpdatedRows, &rec.UnchangedRows,
				&rec.Actor, &rec.ReceivedAt,
			); err != nil {
				return err
			}
			receipts = append(receipts, rec)
		}
		return rows.Err()
	})
	if err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	httpx.WriteJSON(w, http.StatusOK, map[string]any{"receipts": receipts})
}

func (h *Handler) resolvePushSecret(ctx context.Context, orgID, ref string) (string, error) {
	if h.secrets == nil {
		return "", errors.New("secrets provider is not configured")
	}
	if orgID != tenant.DefaultOrgID {
		return h.secrets.OrganizationSecret(ctx, ref)
	}
	return h.secrets.Secret(ctx, ref)
}

func resolveWebhookPushBinding(ont *spec.CompiledOntology, ot *spec.ObjectType, wantConnector string) (*spec.Datasource, int, string, spec.Connector, error) {
	for idx, ds := range ot.EffectiveDatasources() {
		conn, ok := ont.Connectors[ds.Connector]
		if !ok || conn.Kind != "webhook_push" {
			continue
		}
		if wantConnector != "" && ds.Connector != wantConnector {
			continue
		}
		return ds, idx, ds.Connector, conn, nil
	}
	if wantConnector != "" {
		return nil, -1, "", spec.Connector{}, apperr.BadRequest("PUSH_CONNECTOR_NOT_CONFIGURED",
			"object type %q has no webhook_push datasource bound to connector %q", ot.APIName, wantConnector)
	}
	return nil, -1, "", spec.Connector{}, apperr.BadRequest("PUSH_CONNECTOR_NOT_CONFIGURED",
		"object type %q is not bound to a webhook_push connector", ot.APIName)
}

func buildPushSourceRows(ot *spec.ObjectType, ds *spec.Datasource, rows []map[string]any, defaultTS time.Time) ([]objstore.SourceRow, error) {
	out := make([]objstore.SourceRow, 0, len(rows))
	for i, raw := range rows {
		ts := defaultTS
		if ds.TimestampColumn != "" {
			if rawTS, ok := raw[ds.TimestampColumn]; ok && rawTS != nil {
				parsedTS, err := normalizePushValue(spec.TTimestamp, rawTS)
				if err != nil {
					return nil, apperr.BadRequest("INVALID_PUSH_ROW", "row %d timestamp %q: %v", i, ds.TimestampColumn, err)
				}
				ts = parsedTS.(time.Time)
			}
		}
		props := make(map[string]any, len(ot.PropertyOrder))
		for _, propName := range ot.PropertyOrder {
			prop := ot.Properties[propName]
			if prop.Type.Base == spec.TVector || prop.DerivedFrom != "" || prop.IsDerived() {
				continue
			}
			col, contributes := ds.ContributesProperty(ot, propName)
			if !contributes {
				continue
			}
			val, present := raw[col]
			if !present && col != propName {
				val, present = raw[propName]
			}
			if !present {
				continue
			}
			normVal, err := normalizePushValue(prop.Type.Base, val)
			if err != nil {
				return nil, apperr.BadRequest("INVALID_PUSH_ROW", "row %d property %q: %v", i, propName, err)
			}
			props[propName] = normVal
		}
		pkVal, ok := props[ot.PrimaryKey]
		if !ok || pkVal == nil || strings.TrimSpace(fmt.Sprint(pkVal)) == "" {
			return nil, apperr.BadRequest("INVALID_PUSH_ROW", "row %d is missing required primary key %q", i, ot.PrimaryKey)
		}
		out = append(out, objstore.SourceRow{
			PK:    fmt.Sprint(pkVal),
			Props: props,
			TS:    ts,
		})
	}
	return out, nil
}

func normalizePushValue(base spec.BaseType, v any) (any, error) {
	if v == nil {
		return nil, nil
	}
	switch base {
	case spec.TString, spec.TUUID, spec.TAttachment:
		if s, ok := v.(string); ok {
			return s, nil
		}
		return fmt.Sprint(v), nil
	case spec.TInteger, spec.TLong:
		switch x := v.(type) {
		case json.Number:
			return x.Int64()
		case float64:
			if x == math.Trunc(x) && math.Abs(x) < 1<<53 {
				return int64(x), nil
			}
		case int64:
			return x, nil
		case int:
			return int64(x), nil
		case string:
			return strconv.ParseInt(x, 10, 64)
		}
		return nil, fmt.Errorf("cannot convert %v (%T) to integer", v, v)
	case spec.TDouble:
		switch x := v.(type) {
		case json.Number:
			return x.Float64()
		case float64:
			return x, nil
		case int64:
			return float64(x), nil
		case int:
			return float64(x), nil
		case string:
			return strconv.ParseFloat(x, 64)
		}
		return nil, fmt.Errorf("cannot convert %v (%T) to double", v, v)
	case spec.TDecimal:
		switch x := v.(type) {
		case json.Number:
			return x.String(), nil
		case string:
			return x, nil
		case float64:
			return strconv.FormatFloat(x, 'f', -1, 64), nil
		}
		return fmt.Sprint(v), nil
	case spec.TBoolean:
		switch x := v.(type) {
		case bool:
			return x, nil
		case string:
			return strconv.ParseBool(x)
		}
		return nil, fmt.Errorf("cannot convert %v (%T) to boolean", v, v)
	case spec.TTimestamp:
		switch x := v.(type) {
		case time.Time:
			return x.UTC(), nil
		case string:
			for _, layout := range []string{time.RFC3339Nano, time.RFC3339, "2006-01-02 15:04:05", time.DateOnly} {
				if t, err := time.Parse(layout, x); err == nil {
					return t.UTC(), nil
				}
			}
			return nil, fmt.Errorf("unsupported timestamp format %q", x)
		case json.Number:
			n, err := x.Int64()
			if err != nil {
				return nil, err
			}
			if n > 1e14 || n < -1e14 {
				return time.UnixMicro(n).UTC(), nil
			}
			if n > 1e11 || n < -1e11 {
				return time.UnixMilli(n).UTC(), nil
			}
			return time.Unix(n, 0).UTC(), nil
		}
		return nil, fmt.Errorf("cannot convert %T to timestamp", v)
	case spec.TDate:
		switch x := v.(type) {
		case string:
			if len(x) >= 10 {
				return x[:10], nil
			}
		case time.Time:
			return x.UTC().Format(time.DateOnly), nil
		}
		return nil, fmt.Errorf("cannot convert %v (%T) to date", v, v)
	case spec.TGeoPoint:
		gp, err := objstore.ParseGeoPointValue(v)
		if err != nil {
			return nil, err
		}
		return map[string]any{"lat": gp.Lat, "lon": gp.Lon}, nil
	case spec.TGeoShape:
		gs, err := objstore.ParseGeoShapeValue(v)
		if err != nil {
			return nil, err
		}
		return gs.ToMap(), nil
	case spec.TArray, spec.TStruct:
		return v, nil
	}
	return v, nil
}
