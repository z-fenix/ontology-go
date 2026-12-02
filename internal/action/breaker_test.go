package action

import (
	"testing"
	"time"
)

func TestCircuitBreakerOpensAndCloses(t *testing.T) {
	b := &CircuitBreaker{Name: "t1", FailThreshold: 3, OpenFor: 50 * time.Millisecond}
	for i := 0; i < 2; i++ {
		if !b.Allow() {
			t.Fatalf("call %d must be allowed before the threshold", i)
		}
		b.RecordResult(false)
	}
	if !b.Allow() {
		t.Fatal("still below threshold")
	}
	b.RecordResult(false) // third consecutive failure: opens
	if b.Allow() {
		t.Fatal("must be open right after tripping")
	}
	time.Sleep(60 * time.Millisecond)
	if !b.Allow() {
		t.Fatal("must allow a trial call once OpenFor has elapsed")
	}
	b.RecordResult(true)
	if !b.Allow() {
		t.Fatal("a successful trial must close the breaker")
	}
}

func TestCircuitBreakerSuccessResetsStreak(t *testing.T) {
	b := &CircuitBreaker{FailThreshold: 3}
	b.RecordResult(false)
	b.RecordResult(false)
	b.RecordResult(true)
	b.RecordResult(false)
	b.RecordResult(false)
	if !b.Allow() {
		t.Fatal("a success must reset the consecutive-failure count")
	}
}

func TestCircuitBreakerDefaults(t *testing.T) {
	b := &CircuitBreaker{}
	for i := 0; i < 4; i++ {
		b.RecordResult(false)
	}
	if !b.Allow() {
		t.Fatal("default threshold is 5, four failures must not open it")
	}
	b.RecordResult(false)
	if b.Allow() {
		t.Fatal("the fifth consecutive failure must open it")
	}
}
