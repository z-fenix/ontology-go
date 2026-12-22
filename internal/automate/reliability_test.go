package automate

import (
	"context"
	"errors"
	"net"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/acme/ontology/internal/platform/apperr"
	"github.com/acme/ontology/internal/spec"
)

func TestClassifyActionError(t *testing.T) {
	cases := []struct {
		name          string
		err           error
		wantRetryable bool
		wantCode      string
	}{
		{"400 bad request", apperr.BadRequest("VALIDATION_FAILED", "bad"), false, "VALIDATION_FAILED"},
		{"403 permission denied", apperr.New(http.StatusForbidden, "PERMISSION_DENIED", "denied"), false, "PERMISSION_DENIED"},
		{"404 not found", apperr.NotFound("missing"), false, "NOT_FOUND"},
		{"409 conflict", apperr.New(http.StatusConflict, "STALE_OBJECT", "stale"), false, "STALE_OBJECT"},
		{"422 criteria failed", apperr.New(http.StatusUnprocessableEntity, "SUBMISSION_CRITERIA_FAILED", "criteria"), false, "SUBMISSION_CRITERIA_FAILED"},
		{"403 marking required", apperr.New(http.StatusForbidden, "MARKING_REQUIRED", "marking"), false, "MARKING_REQUIRED"},
		{"408 timeout", apperr.New(http.StatusRequestTimeout, "TIMEOUT", "slow"), true, "TIMEOUT"},
		{"429 rate limited", apperr.New(http.StatusTooManyRequests, "RATE_LIMITED", "slow down"), true, "RATE_LIMITED"},
		{"502 writeback failed", apperr.New(http.StatusBadGateway, "WRITEBACK_FAILED", "downstream"), true, "WRITEBACK_FAILED"},
		{"503 runtime unavailable", apperr.New(http.StatusServiceUnavailable, "RUNTIME_UNAVAILABLE", "restarting"), true, "RUNTIME_UNAVAILABLE"},
		{"504 webhook failed", apperr.New(http.StatusGatewayTimeout, "WEBHOOK_FAILED", "timeout"), true, "WEBHOOK_FAILED"},
		{"deadline exceeded", context.DeadlineExceeded, true, "TIMEOUT"},
		{"net timeout", &net.DNSError{IsTimeout: true, Err: "i/o timeout"}, true, "NETWORK_ERROR"},
		{"plain 503 string", errors.New("upstream returned HTTP 503 Service Unavailable"), true, "UPSTREAM_TRANSIENT"},
		{"plain 422 string", errors.New("upstream returned HTTP 422 Unprocessable Entity"), false, "PERMANENT_ERROR"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			gotRetry, gotCode := classifyActionError(tc.err)
			if gotRetry != tc.wantRetryable || gotCode != tc.wantCode {
				t.Fatalf("classifyActionError(%v) = (%v, %q); want (%v, %q)", tc.err, gotRetry, gotCode, tc.wantRetryable, tc.wantCode)
			}
		})
	}
}

func TestNextRetryDelayExponentialCap(t *testing.T) {
	orig := retryJitter
	retryJitter = func(time.Duration) time.Duration { return 0 }
	defer func() { retryJitter = orig }()

	pol := spec.AutomationRetryPolicy{
		MaxAttempts:           5,
		InitialBackoffSeconds: 5,
		MaxBackoffSeconds:     30,
		BackoffMultiplier:     2.0,
	}
	want := []time.Duration{5 * time.Second, 10 * time.Second, 20 * time.Second, 30 * time.Second, 30 * time.Second}
	for i, w := range want {
		if got := nextRetryDelay(pol, i+1); got != w {
			t.Fatalf("attempt %d: nextRetryDelay = %v, want %v", i+1, got, w)
		}
	}
}

func TestTranslateConditionToWhere(t *testing.T) {
	ot := &spec.ObjectType{
		APIName:    "WorkOrder",
		PrimaryKey: "workOrderId",
		Properties: map[string]*spec.Property{
			"workOrderId": {APIName: "workOrderId", Type: spec.TypeRef{Base: spec.TString}},
			"status":      {APIName: "status", Type: spec.TypeRef{Base: spec.TString}},
			"summary":     {APIName: "summary", Type: spec.TypeRef{Base: spec.TString}},
			"priority":    {APIName: "priority", Type: spec.TypeRef{Base: spec.TInteger}},
			"hours":       {APIName: "hours", Type: spec.TypeRef{Base: spec.TDouble}},
			"active":      {APIName: "active", Type: spec.TypeRef{Base: spec.TBoolean}},
			"tags":        {APIName: "tags", Type: spec.TypeRef{Base: spec.TArray}},
		},
	}

	// Empty condition -> nil Where, ok=true (full count)
	if w, ok := TranslateConditionToWhere(ot, "   "); !ok || w != nil {
		t.Fatalf("empty condition = (%+v, %v); want (nil, true)", w, ok)
	}

	// Compound scalar + logical + string + array + null predicates
	translatable := []string{
		`object.status == 'OPEN'`,
		`object.status != 'CLOSED'`,
		`object.priority >= 2 && object.hours < 100.5`,
		`1 <= object.priority || object.status == 'ESCALATED'`,
		`object.status in ['OPEN', 'IN_PROGRESS']`,
		`'safety' in object.tags`,
		`object.summary.startsWith('HYD') && object.summary.contains('leak')`,
		`object.summary == null || object.status != null`,
		`object.active && !object.active`,
		`object.priority > -5`,
		`!(object.status == 'CLOSED')`,
	}
	for _, expr := range translatable {
		w, ok := TranslateConditionToWhere(ot, expr)
		if !ok || w == nil {
			t.Errorf("expected %q to translate to objstore.Where, got (%+v, %v)", expr, w, ok)
		}
	}

	// Complex expressions that must fall back to CEL scan cleanly
	untranslatable := []string{
		`size(object.tags) > 2`,
		`object.priority + 1 > 3`,
		`object.status == object.summary`,
		`has(object.status)`,
		`object.nonExistent == 'x'`,
	}
	for _, expr := range untranslatable {
		if w, ok := TranslateConditionToWhere(ot, expr); ok || w != nil {
			t.Errorf("expected %q to fall back (ok=false), got (%+v, %v)", expr, w, ok)
		}
	}
}

func TestBuildSeriesAggSQL(t *testing.T) {
	pgAvg, isLast, err := buildPostgresSeriesAggSQL("public.engine_egt", "avg", true)
	if err != nil || isLast || !strings.Contains(pgAvg, `AVG(value::float8)`) || !strings.Contains(pgAvg, `ts >= $2 AND ts <= $3`) {
		t.Fatalf("unexpected PG avg SQL: %q isLast=%v err=%v", pgAvg, isLast, err)
	}
	pgLast, isLast, err := buildPostgresSeriesAggSQL("engine_egt", "last", false)
	if err != nil || !isLast || !strings.Contains(pgLast, `ORDER BY ts DESC LIMIT 1`) {
		t.Fatalf("unexpected PG last SQL: %q isLast=%v err=%v", pgLast, isLast, err)
	}
	myMax, isLast, err := buildMySQLSeriesAggSQL("telemetry.egt", "max", true)
	if err != nil || isLast || !strings.Contains(myMax, "`telemetry`.`egt`") || !strings.Contains(myMax, "MAX(CAST(value AS DOUBLE))") {
		t.Fatalf("unexpected MySQL max SQL: %q isLast=%v err=%v", myMax, isLast, err)
	}
	myLast, isLast, err := buildMySQLSeriesAggSQL("egt", "last", true)
	if err != nil || !isLast || !strings.Contains(myLast, "ORDER BY ts DESC LIMIT 1") {
		t.Fatalf("unexpected MySQL last SQL: %q isLast=%v err=%v", myLast, isLast, err)
	}

	// SQL injection rejection
	for _, bad := range []string{"", "egt; DROP TABLE users", "a.b.c", "bad-table", "public.\"evil\""} {
		if _, _, err := buildPostgresSeriesAggSQL(bad, "avg", true); err == nil {
			t.Errorf("expected PG identifier rejection for %q", bad)
		}
		if _, _, err := buildMySQLSeriesAggSQL(bad, "avg", true); err == nil {
			t.Errorf("expected MySQL identifier rejection for %q", bad)
		}
	}
}
