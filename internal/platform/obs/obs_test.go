package obs

import (
	"bytes"
	"context"
	"encoding/json"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/go-chi/chi/v5"
	"github.com/prometheus/client_golang/prometheus/testutil"
	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/propagation"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"
	"go.opentelemetry.io/otel/sdk/trace/tracetest"
	"go.opentelemetry.io/otel/trace"

	"github.com/acme/ontology/internal/platform/metrics"
)

const incomingTrace = "00-4bf92f3577b34da6a3ce929d0e0e4736-00f067aa0ba902b7-01"

func withRecorder(t *testing.T) *tracetest.SpanRecorder {
	t.Helper()
	rec := tracetest.NewSpanRecorder()
	tp := sdktrace.NewTracerProvider(sdktrace.WithSpanProcessor(rec))
	prevTP, prevProp := otel.GetTracerProvider(), otel.GetTextMapPropagator()
	otel.SetTracerProvider(tp)
	otel.SetTextMapPropagator(propagation.TraceContext{})
	t.Cleanup(func() {
		otel.SetTracerProvider(prevTP)
		otel.SetTextMapPropagator(prevProp)
	})
	return rec
}

func TestMiddlewareChiRouteAndTrace(t *testing.T) {
	rec := withRecorder(t)
	var outbound string
	backend := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		outbound = r.Header.Get("traceparent")
	}))
	defer backend.Close()
	client := Client(0)

	r := chi.NewRouter()
	r.Route("/api/v1/ontologies/{ont}", func(r chi.Router) {
		r.Get("/objects/{type}/{pk}", func(w http.ResponseWriter, r *http.Request) {
			if chi.URLParam(r, "pk") != "WO-1" {
				t.Errorf("URL params must still work, pk = %q", chi.URLParam(r, "pk"))
			}
			req, _ := http.NewRequestWithContext(r.Context(), http.MethodGet, backend.URL+"/x?token=secret", nil)
			resp, err := client.Do(req)
			if err == nil {
				resp.Body.Close()
			}
			w.WriteHeader(http.StatusTeapot)
		})
	})
	h := Handler(r)
	req := httptest.NewRequest(http.MethodGet, "/api/v1/ontologies/mro/objects/WorkOrder/WO-1", nil)
	req.Header.Set("traceparent", incomingTrace)
	w := httptest.NewRecorder()
	h.ServeHTTP(w, req)
	if w.Code != http.StatusTeapot {
		t.Fatalf("status = %d", w.Code)
	}
	route := "/api/v1/ontologies/{ont}/objects/{type}/{pk}"
	if got := testutil.ToFloat64(metrics.HTTPRequests.WithLabelValues("GET", route, "418")); got != 1 {
		t.Errorf("requests{route=%s} = %v", route, got)
	}
	if !strings.HasPrefix(outbound, "00-4bf92f3577b34da6a3ce929d0e0e4736-") {
		t.Errorf("outbound traceparent = %q, want the incoming trace id", outbound)
	}
	var names []string
	for _, s := range rec.Ended() {
		names = append(names, s.Name())
		if s.SpanContext().TraceID().String() != "4bf92f3577b34da6a3ce929d0e0e4736" {
			t.Errorf("span %s is in trace %s", s.Name(), s.SpanContext().TraceID())
		}
		for _, a := range s.Attributes() {
			if strings.Contains(a.Value.Emit(), "secret") {
				t.Errorf("span %s leaks the query string: %s=%s", s.Name(), a.Key, a.Value.Emit())
			}
		}
	}
	if strings.Join(names, ",") != "HTTP GET,GET "+route {
		t.Errorf("spans = %v", names)
	}
}

func TestMiddlewareServeMuxAndUnmatched(t *testing.T) {
	mux := http.NewServeMux()
	mux.HandleFunc("/mcp", func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusAccepted) })
	sub := chi.NewRouter()
	sub.Post("/{token}/get", func(w http.ResponseWriter, _ *http.Request) {})
	mux.Handle("/internal/function-reads/", http.StripPrefix("/internal/function-reads", sub))
	h := Middleware(mux)
	for _, tc := range [][2]string{
		{"/mcp", "/mcp"},
		{"/internal/function-reads/abc/get", "/internal/function-reads/{token}/get"},
		{"/nothing/here", unmatchedRoute},
	} {
		path, want := tc[0], tc[1]
		method := http.MethodPost
		h.ServeHTTP(httptest.NewRecorder(), httptest.NewRequest(method, path, nil))
		if n := testutil.CollectAndCount(metrics.HTTPDuration, "onto_http_request_duration_seconds"); n == 0 {
			t.Fatal("no duration series")
		}
		found := false
		for _, code := range []string{"200", "202", "404"} {
			if testutil.ToFloat64(metrics.HTTPRequests.WithLabelValues(method, want, code)) > 0 {
				found = true
			}
		}
		if !found {
			t.Errorf("%s: no request counted under route %q", path, want)
		}
	}
}

func TestMetricsEndpoint(t *testing.T) {
	t.Setenv("ONTO_METRICS_ADDR", "")
	h := Handler(http.NotFoundHandler())
	w := httptest.NewRecorder()
	h.ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/metrics", nil))
	if w.Code != http.StatusOK || !strings.Contains(w.Body.String(), "go_goroutines") {
		t.Errorf("/metrics on the main port: %d", w.Code)
	}
	t.Setenv("ONTO_METRICS_ADDR", ":0")
	h = Handler(http.NotFoundHandler())
	w = httptest.NewRecorder()
	h.ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/metrics", nil))
	if w.Code != http.StatusNotFound {
		t.Errorf("with a separate metrics port, /metrics must not be on the main port: %d", w.Code)
	}
}

func TestLogHandlerAddsTrace(t *testing.T) {
	var buf bytes.Buffer
	log := slog.New(NewLogHandler(slog.NewJSONHandler(&buf, nil)))
	sc := trace.NewSpanContext(trace.SpanContextConfig{
		TraceID: trace.TraceID{0x4b, 0xf9}, SpanID: trace.SpanID{0x01}, TraceFlags: trace.FlagsSampled,
	})
	log.With("svc", "x").InfoContext(trace.ContextWithSpanContext(context.Background(), sc), "hello")
	log.Info("no trace")
	lines := strings.Split(strings.TrimSpace(buf.String()), "\n")
	var first, second map[string]any
	_ = json.Unmarshal([]byte(lines[0]), &first)
	_ = json.Unmarshal([]byte(lines[1]), &second)
	if first["trace_id"] != sc.TraceID().String() || first["span_id"] != sc.SpanID().String() || first["svc"] != "x" {
		t.Errorf("with trace: %v", first)
	}
	if _, ok := second["trace_id"]; ok {
		t.Errorf("without trace: %v", second)
	}
}

func TestSetupWithoutEndpointIsNoop(t *testing.T) {
	t.Setenv("ONTO_OTEL_ENDPOINT", "")
	t.Setenv("ONTO_LOG_FORMAT", "json")
	prev := slog.Default()
	defer slog.SetDefault(prev)
	shutdown, err := Setup(context.Background(), "test")
	if err != nil || TracingEnabled() {
		t.Fatalf("setup = %v, tracing = %v", err, TracingEnabled())
	}
	if err := shutdown(context.Background()); err != nil {
		t.Error(err)
	}
	t.Setenv("ONTO_LOG_LEVEL", "loud")
	if _, err := Setup(context.Background(), "test"); err == nil {
		t.Error("an invalid log level must fail")
	}
}

func TestExporterOptions(t *testing.T) {
	for _, tc := range []struct{ endpoint, protocol, insecure string }{
		{"localhost:4317", "grpc", "true"},
		{"http://collector:4318/v1/traces", "http", ""},
		{"https://collector:4318", "http/protobuf", ""},
	} {
		exp, err := newExporter(context.Background(), tc.endpoint, tc.protocol, tc.insecure)
		if err != nil {
			t.Errorf("%+v: %v", tc, err)
			continue
		}
		_ = exp.Shutdown(context.Background())
	}
	for _, tc := range []struct{ endpoint, protocol, insecure string }{
		{"localhost:4317", "kafka", ""},
		{"localhost:4317", "grpc", "maybe"},
		{"http://", "http", ""},
	} {
		if _, err := newExporter(context.Background(), tc.endpoint, tc.protocol, tc.insecure); err == nil {
			t.Errorf("%+v must fail", tc)
		}
	}
}

func TestSQLOperation(t *testing.T) {
	for _, tc := range [][2]string{
		{"SELECT 1", "SELECT"},
		{"  insert into x values (1)", "INSERT"},
		{"(SELECT a) UNION ALL (SELECT b)", "SELECT"},
		{"VACUUM", "OTHER"},
		{"", "OTHER"},
	} {
		if got := sqlOperation(tc[0]); got != tc[1] {
			t.Errorf("sqlOperation(%q) = %q, want %q", tc[0], got, tc[1])
		}
	}
}
