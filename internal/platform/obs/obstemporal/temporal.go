// Package obstemporal connects Temporal workflows to OpenTelemetry tracing.
package obstemporal

import (
	"go.opentelemetry.io/otel"
	temporalotel "go.temporal.io/sdk/contrib/opentelemetry"
	"go.temporal.io/sdk/interceptor"

	"github.com/acme/ontology/internal/platform/obs"
)

// ClientInterceptors returns the interceptors to put in client.Options.Interceptors: a tracing
// interceptor when tracing is enabled (it is also applied to workers created from the client, and
// carries the trace from the API request through the workflow into its activities), else none.
func ClientInterceptors() ([]interceptor.ClientInterceptor, error) {
	if !obs.TracingEnabled() {
		return nil, nil
	}
	ti, err := temporalotel.NewTracingInterceptor(temporalotel.TracerOptions{
		// Use the global W3C propagator so Temporal headers match the HTTP traceparent format.
		TextMapPropagator: otel.GetTextMapPropagator(),
	})
	if err != nil {
		return nil, err
	}
	return []interceptor.ClientInterceptor{ti}, nil
}
