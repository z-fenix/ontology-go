package obs

import (
	"context"
	"errors"
	"log/slog"
	"net/http"
	"os"
	"strings"
	"sync"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/prometheus/client_golang/prometheus/promhttp"
	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/codes"
	"go.opentelemetry.io/otel/propagation"
	"go.opentelemetry.io/otel/trace"

	"github.com/acme/ontology/internal/platform/metrics"
)

// unmatchedRoute labels requests that matched no route, so raw paths never become label values.
const unmatchedRoute = "unmatched"

// statusWriter records the response status.
type statusWriter struct {
	http.ResponseWriter
	status int
	wrote  bool
}

func (w *statusWriter) WriteHeader(code int) {
	if !w.wrote {
		w.status, w.wrote = code, true
	}
	w.ResponseWriter.WriteHeader(code)
}

func (w *statusWriter) Write(b []byte) (int, error) {
	if !w.wrote {
		w.status, w.wrote = http.StatusOK, true
	}
	return w.ResponseWriter.Write(b)
}

// Flush passes through to the underlying writer when it supports flushing.
func (w *statusWriter) Flush() {
	if f, ok := w.ResponseWriter.(http.Flusher); ok {
		f.Flush()
	}
}

// Unwrap lets http.ResponseController reach the underlying writer.
func (w *statusWriter) Unwrap() http.ResponseWriter { return w.ResponseWriter }

// route returns the route template of a served request: the chi pattern when a chi router
// handled it (joined to the ServeMux prefix it was mounted under, if any), else the ServeMux
// pattern, else unmatchedRoute.
func route(muxPattern string, rctx *chi.Context) string {
	chiPattern := ""
	if rctx != nil {
		chiPattern = rctx.RoutePattern()
	}
	// A Go 1.22+ pattern may carry a method or host ("GET /x"); keep only the path.
	if i := strings.IndexByte(muxPattern, ' '); i >= 0 {
		muxPattern = muxPattern[i+1:]
	}
	switch {
	case chiPattern != "" && muxPattern != "" && muxPattern != "/" && strings.HasSuffix(muxPattern, "/"):
		return strings.TrimSuffix(muxPattern, "/") + chiPattern
	case chiPattern != "":
		return chiPattern
	case muxPattern != "":
		return muxPattern
	}
	return unmatchedRoute
}

// Middleware traces each request (continuing an incoming W3C traceparent) and records the
// request metrics by route template.
func Middleware(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		start := time.Now()
		ctx := otel.GetTextMapPropagator().Extract(r.Context(), propagation.HeaderCarrier(r.Header))
		ctx, span := tracer().Start(ctx, r.Method, trace.WithSpanKind(trace.SpanKindServer),
			trace.WithAttributes(attribute.String("http.request.method", r.Method), attribute.String("url.path", r.URL.Path)))
		defer span.End()

		// A pre-installed chi routing context is filled in by the chi router below, which lets
		// this middleware read the matched pattern afterwards.
		rctx := chi.NewRouteContext()
		ctx = context.WithValue(ctx, chi.RouteCtxKey, rctx)
		muxPattern := ""
		if mux, ok := next.(*http.ServeMux); ok {
			_, muxPattern = mux.Handler(r)
		}
		sw := &statusWriter{ResponseWriter: w, status: http.StatusOK}
		next.ServeHTTP(sw, r.WithContext(ctx))

		rt := route(muxPattern, rctx)
		span.SetName(r.Method + " " + rt)
		span.SetAttributes(attribute.String("http.route", rt), attribute.Int("http.response.status_code", sw.status))
		if sw.status >= 500 {
			span.SetStatus(codes.Error, http.StatusText(sw.status))
		}
		metrics.ObserveHTTP(r.Method, rt, sw.status, time.Since(start))
	})
}

// Handler instruments h with Middleware and, unless ONTO_METRICS_ADDR is set, also serves
// GET /metrics on the same port.
func Handler(h http.Handler) http.Handler {
	inst := Middleware(h)
	if os.Getenv("ONTO_METRICS_ADDR") != "" {
		return inst
	}
	m := MetricsHandler()
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/metrics" && (r.Method == http.MethodGet || r.Method == http.MethodHead) {
			m.ServeHTTP(w, r)
			return
		}
		inst.ServeHTTP(w, r)
	})
}

var (
	metricsRefreshMu   sync.Mutex
	metricsRefreshFns  []func(context.Context)
	metricsLastRefresh time.Time
)

// RegisterMetricsRefresh installs a hook executed (throttled to at most once per second with a 2s
// timeout) right before /metrics is rendered so multi-replica services synchronize shared gauges
// from PostgreSQL prior to Prometheus scrapes.
func RegisterMetricsRefresh(fn func(context.Context)) {
	if fn == nil {
		return
	}
	metricsRefreshMu.Lock()
	metricsRefreshFns = append(metricsRefreshFns, fn)
	metricsRefreshMu.Unlock()
}

func runMetricsRefreshHooks(ctx context.Context) {
	metricsRefreshMu.Lock()
	if len(metricsRefreshFns) == 0 || time.Since(metricsLastRefresh) < time.Second {
		metricsRefreshMu.Unlock()
		return
	}
	metricsLastRefresh = time.Now()
	fns := append([]func(context.Context){}, metricsRefreshFns...)
	metricsRefreshMu.Unlock()

	rctx, cancel := context.WithTimeout(ctx, 2*time.Second)
	defer cancel()
	for _, fn := range fns {
		fn(rctx)
	}
}

// MetricsHandler serves the metrics registry in the Prometheus exposition format.
func MetricsHandler() http.Handler {
	prom := promhttp.HandlerFor(metrics.Registry, promhttp.HandlerOpts{})
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		runMetricsRefreshHooks(r.Context())
		prom.ServeHTTP(w, r)
	})
}

// StartMetricsServer serves /metrics and /healthz on ONTO_METRICS_ADDR (e.g. ":9090") until ctx
// ends. It does nothing when the variable is unset or "off". Processes without an API port
// (indexer, fga-sync, the action worker) expose metrics and a health check only this way.
func StartMetricsServer(ctx context.Context) {
	addr := os.Getenv("ONTO_METRICS_ADDR")
	if addr == "" || addr == "off" {
		return
	}
	mux := http.NewServeMux()
	mux.Handle("/metrics", MetricsHandler())
	mux.HandleFunc("/healthz", func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusOK) })
	srv := &http.Server{Addr: addr, Handler: mux, ReadHeaderTimeout: 5 * time.Second}
	go func() {
		slog.Info("metrics listening", "addr", addr)
		if err := srv.ListenAndServe(); err != nil && !errors.Is(err, http.ErrServerClosed) {
			slog.Error("metrics server", "err", err)
		}
	}()
	go func() {
		<-ctx.Done()
		shut, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		_ = srv.Shutdown(shut)
	}()
}

// transport traces outgoing requests, injects traceparent and records client metrics.
type transport struct {
	base http.RoundTripper
}

// Transport wraps base (http.DefaultTransport when nil).
func Transport(base http.RoundTripper) http.RoundTripper {
	if base == nil {
		base = http.DefaultTransport
	}
	if _, ok := base.(*transport); ok {
		return base
	}
	return &transport{base: base}
}

// RoundTrip implements http.RoundTripper. The request is cloned before headers are added, as the
// RoundTripper contract requires.
func (t *transport) RoundTrip(req *http.Request) (*http.Response, error) {
	start := time.Now()
	host := req.URL.Host
	ctx, span := tracer().Start(req.Context(), "HTTP "+req.Method, trace.WithSpanKind(trace.SpanKindClient),
		trace.WithAttributes(
			attribute.String("http.request.method", req.Method),
			attribute.String("server.address", host),
			// scheme, host and path only: query strings may carry credentials
			attribute.String("url.full", req.URL.Scheme+"://"+host+req.URL.EscapedPath()),
		))
	defer span.End()
	out := req.Clone(ctx)
	otel.GetTextMapPropagator().Inject(ctx, propagation.HeaderCarrier(out.Header))
	resp, err := t.base.RoundTrip(out)
	status := 0
	if err != nil {
		span.RecordError(err)
		span.SetStatus(codes.Error, err.Error())
	} else {
		status = resp.StatusCode
		span.SetAttributes(attribute.Int("http.response.status_code", status))
		if status >= 500 {
			span.SetStatus(codes.Error, http.StatusText(status))
		}
	}
	metrics.ObserveHTTPClient(host, req.Method, status, time.Since(start))
	return resp, err
}

// Client returns an *http.Client using Transport, with the given timeout (0 = none).
func Client(timeout time.Duration) *http.Client {
	return &http.Client{Transport: Transport(nil), Timeout: timeout}
}
