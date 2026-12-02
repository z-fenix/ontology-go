// Package obs sets up logging, tracing and metrics for a service process.
//
//   - Logging: slog with ONTO_LOG_FORMAT (text|json, default text) and ONTO_LOG_LEVEL (default
//     info); records logged with a context carry trace_id and span_id.
//   - Tracing: OpenTelemetry, exported over OTLP when ONTO_OTEL_ENDPOINT is set
//     (ONTO_OTEL_PROTOCOL grpc|http, ONTO_OTEL_INSECURE, ONTO_OTEL_SAMPLE_RATIO). Without an
//     endpoint no spans are recorded, but W3C traceparent headers are still passed through.
//   - Metrics: Prometheus, see Handler, Middleware and StartMetricsServer.
package obs

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/url"
	"os"
	"strconv"
	"strings"
	"time"

	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/exporters/otlp/otlptrace/otlptracegrpc"
	"go.opentelemetry.io/otel/exporters/otlp/otlptrace/otlptracehttp"
	"go.opentelemetry.io/otel/propagation"
	"go.opentelemetry.io/otel/sdk/resource"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"
	"go.opentelemetry.io/otel/trace"
)

// instrumentationName names the tracer used by this package.
const instrumentationName = "github.com/acme/ontology/internal/platform/obs"

// Version is reported as service.version; set it from main (e.g. via -ldflags).
var Version = "dev"

var tracingEnabled bool

func tracer() trace.Tracer { return otel.Tracer(instrumentationName) }

// TracingEnabled reports whether Setup installed an exporting tracer provider.
func TracingEnabled() bool { return tracingEnabled }

// Setup configures logging and tracing for service. The returned function flushes pending spans;
// call it before exiting.
func Setup(ctx context.Context, service string) (func(context.Context) error, error) {
	if err := setupLogging(os.Getenv("ONTO_LOG_FORMAT"), os.Getenv("ONTO_LOG_LEVEL")); err != nil {
		return nil, err
	}
	otel.SetTextMapPropagator(propagation.NewCompositeTextMapPropagator(propagation.TraceContext{}, propagation.Baggage{}))
	endpoint := os.Getenv("ONTO_OTEL_ENDPOINT")
	if endpoint == "" {
		return func(context.Context) error { return nil }, nil
	}
	exp, err := newExporter(ctx, endpoint, os.Getenv("ONTO_OTEL_PROTOCOL"), os.Getenv("ONTO_OTEL_INSECURE"))
	if err != nil {
		return nil, err
	}
	ratio := 1.0
	if v := os.Getenv("ONTO_OTEL_SAMPLE_RATIO"); v != "" {
		if ratio, err = strconv.ParseFloat(v, 64); err != nil || ratio < 0 || ratio > 1 {
			return nil, fmt.Errorf("ONTO_OTEL_SAMPLE_RATIO must be between 0 and 1, got %q", v)
		}
	}
	res, err := resource.New(ctx,
		resource.WithFromEnv(),
		resource.WithTelemetrySDK(),
		resource.WithAttributes(attribute.String("service.name", service), attribute.String("service.version", Version)),
	)
	if err != nil && res == nil {
		return nil, err
	}
	tp := sdktrace.NewTracerProvider(
		sdktrace.WithBatcher(exp),
		sdktrace.WithResource(res),
		sdktrace.WithSampler(sdktrace.ParentBased(sdktrace.TraceIDRatioBased(ratio))),
	)
	otel.SetTracerProvider(tp)
	tracingEnabled = true
	slog.Info("tracing enabled", "endpoint", endpoint, "sampleRatio", ratio)
	return tp.Shutdown, nil
}

// newExporter builds an OTLP exporter. endpoint is host:port, or a URL whose scheme decides TLS
// (http:// is insecure); insecure ("true"/"false") overrides that.
func newExporter(ctx context.Context, endpoint, protocol, insecure string) (sdktrace.SpanExporter, error) {
	hostport, path, plain := endpoint, "", false
	if strings.Contains(endpoint, "://") {
		u, err := url.Parse(endpoint)
		if err != nil || u.Host == "" {
			return nil, fmt.Errorf("invalid ONTO_OTEL_ENDPOINT %q", endpoint)
		}
		hostport, path, plain = u.Host, u.Path, u.Scheme == "http"
	}
	if insecure != "" {
		b, err := strconv.ParseBool(insecure)
		if err != nil {
			return nil, fmt.Errorf("ONTO_OTEL_INSECURE must be true or false, got %q", insecure)
		}
		plain = b
	}
	switch strings.ToLower(protocol) {
	case "", "grpc":
		opts := []otlptracegrpc.Option{otlptracegrpc.WithEndpoint(hostport)}
		if plain {
			opts = append(opts, otlptracegrpc.WithInsecure())
		}
		return otlptracegrpc.New(ctx, opts...)
	case "http", "http/protobuf":
		opts := []otlptracehttp.Option{otlptracehttp.WithEndpoint(hostport)}
		if plain {
			opts = append(opts, otlptracehttp.WithInsecure())
		}
		if path != "" && path != "/" {
			opts = append(opts, otlptracehttp.WithURLPath(path))
		}
		return otlptracehttp.New(ctx, opts...)
	}
	return nil, errors.New("ONTO_OTEL_PROTOCOL must be grpc or http")
}

// Flush calls a shutdown function returned by Setup with a short timeout (use with defer).
func Flush(shutdown func(context.Context) error) {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if err := shutdown(ctx); err != nil {
		slog.Warn("flushing traces", "err", err)
	}
}

// MustSetup calls Setup and exits on error.
func MustSetup(ctx context.Context, service string) func(context.Context) error {
	shutdown, err := Setup(ctx, service)
	if err != nil {
		slog.Error("observability setup", "err", err)
		os.Exit(2)
	}
	return shutdown
}
