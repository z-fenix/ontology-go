package fnhost

import (
	"context"
	"fmt"
	"sync"
)

// FakeDriver is an in-memory HostDriver for deterministic unit and integration tests without a
// Docker daemon. Callers supply EndpointsForImage (typically backed by httptest.Server URLs).
type FakeDriver struct {
	mu               sync.Mutex
	kind             string
	EndpointsByImage map[string][]string
	FailDeployErr    error
	LogsByContainer  map[string]string
	DeployedSpecs    []DeploySpec
	StoppedIDs       []string
	RotatedTokens    map[string][]string
	nextID           int
}

// NewFakeDriver builds a FakeDriver advertising DriverDocker by default.
func NewFakeDriver(kind string) *FakeDriver {
	if kind == "" {
		kind = DriverDocker
	}
	return &FakeDriver{
		kind:             kind,
		EndpointsByImage: map[string][]string{},
		LogsByContainer:  map[string]string{},
		RotatedTokens:    map[string][]string{},
	}
}

func (f *FakeDriver) Kind() string { return f.kind }

func (f *FakeDriver) Deploy(_ context.Context, spec DeploySpec) (DeployOutcome, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.DeployedSpecs = append(f.DeployedSpecs, spec)
	if f.FailDeployErr != nil {
		return DeployOutcome{}, f.FailDeployErr
	}
	eps := f.EndpointsByImage[spec.ImageRef]
	if len(eps) == 0 && spec.ExternalURL != "" {
		eps = []string{spec.ExternalURL}
	}
	if len(eps) == 0 {
		return DeployOutcome{}, fmt.Errorf("fake driver has no endpoint configured for image %q", spec.ImageRef)
	}
	replicas := spec.Replicas
	if replicas < 1 {
		replicas = 1
	}
	cids := make([]string, 0, replicas)
	outEps := make([]string, 0, replicas)
	for i := 0; i < replicas; i++ {
		f.nextID++
		cid := fmt.Sprintf("fake-cid-%d", f.nextID)
		cids = append(cids, cid)
		outEps = append(outEps, eps[i%len(eps)])
		if _, ok := f.LogsByContainer[cid]; !ok {
			f.LogsByContainer[cid] = fmt.Sprintf("fake container %s (%s %s) started\n", cid, spec.RuntimeName, spec.Version)
		}
		if spec.TokenFileContent != "" {
			if f.RotatedTokens == nil {
				f.RotatedTokens = map[string][]string{}
			}
			f.RotatedTokens[cid] = append(f.RotatedTokens[cid], spec.TokenFileContent)
		}
	}
	return DeployOutcome{
		ImageDigest:  "sha256:fake-" + spec.Version,
		Endpoints:    outEps,
		ContainerIDs: cids,
	}, nil
}

func (f *FakeDriver) Stop(_ context.Context, containerIDs []string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.StoppedIDs = append(f.StoppedIDs, containerIDs...)
	return nil
}

func (f *FakeDriver) Logs(_ context.Context, containerIDs []string, _ int) (string, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	var out string
	for _, cid := range containerIDs {
		out += f.LogsByContainer[cid]
	}
	return out, nil
}

func (f *FakeDriver) InspectHealth(_ context.Context, containerIDs []string) (string, error) {
	if len(containerIDs) == 0 {
		return "STOPPED", nil
	}
	return "HEALTHY", nil
}

func (f *FakeDriver) UpdateTokenFile(_ context.Context, containerIDs []string, token string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.RotatedTokens == nil {
		f.RotatedTokens = map[string][]string{}
	}
	for _, cid := range containerIDs {
		f.RotatedTokens[cid] = append(f.RotatedTokens[cid], token)
	}
	return nil
}
