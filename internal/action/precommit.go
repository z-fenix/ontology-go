package action

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/acme/ontology/internal/expr"
	"github.com/acme/ontology/internal/objstore"
	"github.com/acme/ontology/internal/platform/apperr"
	"github.com/acme/ontology/internal/spec"
	"github.com/acme/ontology/internal/webhook"
)

// ErrPreCommitVersionConflict indicates a touched or read object changed version while a PRE_COMMIT
// synchronous webhook call was in flight (zero DB locks held during Stage 2).
var ErrPreCommitVersionConflict = errors.New("pre-commit optimistic version conflict")

// extractJSONPath extracts a value from a decoded JSON document using a deterministic JSONPath
// expression starting with '$' (e.g. "$", "$.data.orderId", "$.items[0].code").
func extractJSONPath(doc any, path string) (any, bool) {
	p := strings.TrimSpace(path)
	if p == "" || p[0] != '$' {
		return nil, false
	}
	cur := doc
	i := 1
	for i < len(p) {
		switch p[i] {
		case '.':
			i++
			start := i
			for i < len(p) && p[i] != '.' && p[i] != '[' {
				i++
			}
			key := p[start:i]
			if key == "" {
				return nil, false
			}
			m, ok := cur.(map[string]any)
			if !ok {
				return nil, false
			}
			val, exists := m[key]
			if !exists {
				return nil, false
			}
			cur = val
		case '[':
			i++
			start := i
			for i < len(p) && p[i] != ']' {
				i++
			}
			if i >= len(p) || p[i] != ']' {
				return nil, false
			}
			idx, err := strconv.Atoi(p[start:i])
			if err != nil || idx < 0 {
				return nil, false
			}
			i++ // consume ']'
			arr, ok := cur.([]any)
			if !ok || idx >= len(arr) {
				return nil, false
			}
			cur = arr[idx]
		default:
			return nil, false
		}
	}
	return cur, true
}

// buildPreCommitMockValues resolves webhookResponse values without making an outbound network call
// (used for CoW Scenario sandbox execution and deferred approval/schedule preview planning).
func buildPreCommitMockValues(se *spec.SideEffect, override map[string]any, requireAll bool) (map[string]any, error) {
	out := make(map[string]any, len(se.ResponseMapping))
	for k := range se.ResponseMapping {
		if override != nil {
			if v, ok := override[k]; ok && v != nil {
				out[k] = v
				continue
			}
		}
		if se.SandboxMockResponse != nil {
			if v, ok := se.SandboxMockResponse[k]; ok && v != nil {
				out[k] = v
				continue
			}
		}
		if requireAll {
			return nil, apperr.New(http.StatusUnprocessableEntity, "PRE_COMMIT_SANDBOX_MOCK_REQUIRED",
				"PRE_COMMIT webhook %q requires sandboxMockResponse or simulatedWebhookResponse value for %q inside a Scenario sandbox",
				se.Webhook, k)
		}
		out[k] = ""
	}
	return out, nil
}

// executePreCommitWebhook executes Stage 2 of the zero-DB-lock PRE_COMMIT protocol:
// renders URL/body templates, sets Idempotency-Key, invokes the webhook through the tenant-governed
// webhook.Executor within se.EffectiveTimeoutMs(), and extracts every responseMapping field.
func (e *Engine) executePreCommitWebhook(
	ctx context.Context,
	ont *spec.CompiledOntology,
	se *spec.SideEffect,
	env *expr.Env,
	vars map[string]any,
	idempotencyKey string,
) (map[string]any, error) {
	if e.Webhooks == nil {
		return nil, apperr.New(http.StatusBadGateway, "PRE_COMMIT_WEBHOOK_FAILED",
			"PRE_COMMIT webhook %q cannot execute: webhook executor is not configured", se.Webhook)
	}
	wh := ont.Webhooks[se.Webhook]
	if wh == nil {
		return nil, apperr.New(http.StatusBadGateway, "PRE_COMMIT_WEBHOOK_FAILED",
			"PRE_COMMIT webhook %q is not defined on ontology %q", se.Webhook, ont.APIName)
	}
	reqObj, err := renderRequest(env, vars, wh, wh.Method, wh.URL, wh.Body)
	if err != nil {
		return nil, apperr.New(http.StatusBadGateway, "PRE_COMMIT_WEBHOOK_FAILED",
			"PRE_COMMIT webhook %q template rendering failed: %v", se.Webhook, err)
	}
	if reqObj.Headers == nil {
		reqObj.Headers = map[string]string{}
	}
	reqObj.Headers["X-Onto-Idempotency-Key"] = idempotencyKey
	reqObj.TimeoutMs = se.EffectiveTimeoutMs()
	reqObj.Retry = spec.WebhookRetry{Max: 1, Backoff: "fixed"}

	// Bound the synchronous external call strictly by the declared timeoutMs without holding any DB tx.
	callCtx, cancel := context.WithTimeout(ctx, time.Duration(se.EffectiveTimeoutMs())*time.Millisecond)
	defer cancel()

	resp, err := e.Webhooks.Do(callCtx, *reqObj, idempotencyKey)
	if err != nil {
		return nil, apperr.New(http.StatusBadGateway, "PRE_COMMIT_WEBHOOK_FAILED",
			"PRE_COMMIT webhook %q call failed: %v", se.Webhook, err)
	}
	if resp == nil || resp.Status < 200 || resp.Status >= 300 {
		code := 0
		bodySnippet := ""
		if resp != nil {
			code = resp.Status
			bodySnippet = strings.TrimSpace(resp.Body)
			if len(bodySnippet) > 256 {
				bodySnippet = bodySnippet[:256]
			}
		}
		return nil, apperr.New(http.StatusBadGateway, "PRE_COMMIT_WEBHOOK_FAILED",
			"PRE_COMMIT webhook %q rejected with HTTP %d: %s", se.Webhook, code, bodySnippet)
	}

	out := make(map[string]any, len(se.ResponseMapping))
	if len(se.ResponseMapping) == 0 {
		return out, nil
	}
	var doc any
	dec := json.NewDecoder(strings.NewReader(resp.Body))
	dec.UseNumber()
	if err := dec.Decode(&doc); err != nil {
		return nil, apperr.New(http.StatusBadGateway, "PRE_COMMIT_WEBHOOK_FAILED",
			"PRE_COMMIT webhook %q returned non-JSON response: %v", se.Webhook, err)
	}
	for k, jsonPath := range se.ResponseMapping {
		v, ok := extractJSONPath(doc, jsonPath)
		if !ok || v == nil {
			return nil, apperr.New(http.StatusBadGateway, "PRE_COMMIT_WEBHOOK_FAILED",
				"PRE_COMMIT webhook %q response missing mapped field %q (%s)", se.Webhook, k, jsonPath)
		}
		if num, isNum := v.(json.Number); isNum {
			if i, ierr := num.Int64(); ierr == nil {
				v = i
			} else if f, ferr := num.Float64(); ferr == nil {
				v = f
			}
		}
		out[k] = v
	}
	return out, nil
}

// verifyPhase1VersionsTx checks inside the Stage 3 write transaction that no object read in Stage 1
// changed _version (or was deleted) while the PRE_COMMIT webhook was executing without DB locks.
func verifyPhase1VersionsTx(ctx context.Context, tx pgx.Tx, ont *spec.CompiledOntology, versions map[objstore.ObjectRef]int64) error {
	for ref, expected := range versions {
		ot := ont.ObjectTypes[ref.Type]
		if ot == nil || !ot.HasMaterializedTable() {
			continue
		}
		schema, tblName := objstore.Schema, ot.TableName
		if s, t, ok := strings.Cut(ot.TableName, "."); ok {
			schema, tblName = s, t
		}
		tbl := pgx.Identifier{schema, tblName}.Sanitize()
		var curVer int64
		var deleted bool
		q := fmt.Sprintf(`SELECT _version, _deleted FROM %s WHERE "_pk" = $1 FOR SHARE`, tbl)
		err := tx.QueryRow(ctx, q, ref.PK).Scan(&curVer, &deleted)
		if errors.Is(err, pgx.ErrNoRows) || deleted || (err == nil && curVer != expected) {
			return fmt.Errorf("%w: %s changed from version %d (current=%d deleted=%v)",
				ErrPreCommitVersionConflict, ref, expected, curVer, deleted)
		}
		if err != nil {
			return err
		}
	}
	return nil
}

// Compile-time check that webhook.Response is used.
var _ = (*webhook.Response)(nil)
