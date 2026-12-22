package fnhost

import (
	"context"
	"fmt"
	"net/url"
	"strings"
)

// ExternalDriver manages function releases that run outside OMS container scheduling (e.g. Docker
// Compose sidecars, systemd services, or customer-operated pods) while still providing full
// versioned contract checks, weighted canary traffic splitting, independent circuit breakers,
// and instant rollback.
type ExternalDriver struct{}

// NewExternalDriver creates a zero-privilege ExternalDriver.
func NewExternalDriver() *ExternalDriver { return &ExternalDriver{} }

// Kind returns DriverExternal.
func (d *ExternalDriver) Kind() string { return DriverExternal }

// Deploy validates the external HTTP(S) base URL and registers it as the release endpoint.
func (d *ExternalDriver) Deploy(_ context.Context, spec DeploySpec) (DeployOutcome, error) {
	raw := strings.TrimSpace(spec.ExternalURL)
	u, err := url.Parse(raw)
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" {
		return DeployOutcome{}, fmt.Errorf("externalUrl must be a valid http(s) URL, got %q", spec.ExternalURL)
	}
	return DeployOutcome{
		Endpoints:    []string{strings.TrimRight(raw, "/")},
		ContainerIDs: []string{},
	}, nil
}

// Stop is a no-op for externally orchestrated endpoints.
func (d *ExternalDriver) Stop(_ context.Context, _ []string) error { return nil }

// Logs reports that externally orchestrated services manage their own log collection.
func (d *ExternalDriver) Logs(_ context.Context, _ []string, _ int) (string, error) {
	return "", ErrNoLogsForDriver
}

// InspectHealth delegates health verification to HTTP probes in the hosting service.
func (d *ExternalDriver) InspectHealth(_ context.Context, _ []string) (string, error) {
	return "EXTERNAL", nil
}
