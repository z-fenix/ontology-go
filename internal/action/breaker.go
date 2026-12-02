package action

import (
	"sync"
	"time"

	"github.com/acme/ontology/internal/platform/metrics"
)

// CircuitBreaker short-circuits calls to one function runtime after it has failed repeatedly, so
// a stuck or unreachable runtime does not make every caller wait out a full Timeout one at a
// time. It is a simplified breaker: once open, every call is allowed through again as a trial
// as soon as OpenFor has elapsed (there is no single-probe "half-open" state limiting that to
// one caller), so a runtime that is still down right after reopening may see a short burst of
// trial calls rather than exactly one.
type CircuitBreaker struct {
	// Name labels onto_function_runtime_circuit_open.
	Name string
	// FailThreshold is how many consecutive infrastructure failures open the breaker (default 5).
	FailThreshold int
	// OpenFor is how long the breaker stays open before the next call may try again (default 30s).
	OpenFor time.Duration

	mu          sync.Mutex
	consecutive int
	openUntil   time.Time
}

func (b *CircuitBreaker) threshold() int {
	if b.FailThreshold > 0 {
		return b.FailThreshold
	}
	return 5
}

func (b *CircuitBreaker) openFor() time.Duration {
	if b.OpenFor > 0 {
		return b.OpenFor
	}
	return 30 * time.Second
}

// Allow reports whether a call may proceed right now.
func (b *CircuitBreaker) Allow() bool {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.openUntil.IsZero() || !time.Now().Before(b.openUntil)
}

// RecordResult reports whether the call that Allow permitted succeeded. ok=false counts as an
// infrastructure failure (see isRuntimeInfraError); ok=true resets the streak and, if the
// breaker was open, closes it.
func (b *CircuitBreaker) RecordResult(ok bool) {
	b.mu.Lock()
	defer b.mu.Unlock()
	if ok {
		b.consecutive = 0
		if !b.openUntil.IsZero() {
			b.openUntil = time.Time{}
			metrics.SetRuntimeCircuitOpen(b.Name, false)
		}
		return
	}
	b.consecutive++
	if b.consecutive >= b.threshold() {
		b.openUntil = time.Now().Add(b.openFor())
		metrics.SetRuntimeCircuitOpen(b.Name, true)
	}
}
