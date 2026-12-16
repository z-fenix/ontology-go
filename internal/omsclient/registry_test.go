package omsclient

import (
	"context"
	"errors"
	"testing"

	"github.com/acme/ontology/internal/spec"
)

type staticLoader struct {
	ont *spec.CompiledOntology
}

func (l staticLoader) LoadActive(context.Context) (*spec.CompiledOntology, error) { return l.ont, nil }
func (l staticLoader) LoadVersion(context.Context, int64) (*spec.CompiledOntology, error) {
	return l.ont, nil
}

func TestRegistryRoutesByContextOntology(t *testing.T) {
	allowed, allowAny := ParseOntologyList("mro,supply-chain", "mro")
	if allowAny || len(allowed) != 2 {
		t.Fatalf("ParseOntologyList = (%v, %v)", allowed, allowAny)
	}
	var spawned []string
	reg := NewRegistry("mro", allowed, allowAny, 3, func(ont string) Loader {
		return staticLoader{ont: &spec.CompiledOntology{APIName: ont, Version: 1}}
	}, func(ont string, _ *Cache) {
		spawned = append(spawned, ont)
	})

	if !reg.Serves("mro") || !reg.Serves("supply-chain") || reg.Serves("unknown") {
		t.Fatalf("unexpected Serves results")
	}

	gotDefault, err := reg.Active(context.Background())
	if err != nil || gotDefault.APIName != "mro" {
		t.Fatalf("default Active = (%v, %v)", gotDefault, err)
	}
	gotSC, err := reg.Active(WithOntology(context.Background(), "supply-chain"))
	if err != nil || gotSC.APIName != "supply-chain" {
		t.Fatalf("supply-chain Active = (%v, %v)", gotSC, err)
	}
	if _, err := reg.Active(WithOntology(context.Background(), "unknown")); err == nil {
		t.Fatalf("expected error for unknown ontology")
	}
	if len(spawned) != 2 {
		t.Fatalf("expected 2 cache callbacks, got %v", spawned)
	}
}

func TestRegistryWildcardAllowsAnyOntology(t *testing.T) {
	allowed, allowAny := ParseOntologyList("*", "mro")
	if !allowAny || len(allowed) != 0 {
		t.Fatalf("ParseOntologyList(*) = (%v, %v)", allowed, allowAny)
	}
	reg := NewRegistry("mro", allowed, allowAny, 2, func(ont string) Loader {
		if ont == "missing" {
			return failingLoader{err: errors.New("not published")}
		}
		return staticLoader{ont: &spec.CompiledOntology{APIName: ont, Version: 2}}
	}, nil)

	got, err := reg.Get(WithOntology(context.Background(), "custom-domain"), 2)
	if err != nil || got.APIName != "custom-domain" {
		t.Fatalf("wildcard Get = (%v, %v)", got, err)
	}
	if _, err := reg.Active(WithOntology(context.Background(), "missing")); err == nil {
		t.Fatalf("expected loader error")
	}
}

type failingLoader struct{ err error }

func (f failingLoader) LoadActive(context.Context) (*spec.CompiledOntology, error) {
	return nil, f.err
}
func (f failingLoader) LoadVersion(context.Context, int64) (*spec.CompiledOntology, error) {
	return nil, f.err
}
