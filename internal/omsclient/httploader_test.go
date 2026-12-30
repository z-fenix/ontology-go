package omsclient

import (
	"errors"
	"net/http"
	"net/http/httptest"
	"testing"
)

func TestHTTPLoaderTellsMissingOntologyFromOutage(t *testing.T) {
	status := http.StatusNotFound
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(status) }))
	defer srv.Close()
	l := NewHTTPLoader(srv.URL, "mro")

	if _, err := l.LoadVersion(t.Context(), 7); !errors.Is(err, ErrNotFound) {
		t.Errorf("404 = %v, want ErrNotFound", err)
	}
	for _, status = range []int{http.StatusUnauthorized, http.StatusForbidden, http.StatusInternalServerError, http.StatusServiceUnavailable} {
		if _, err := l.LoadActive(t.Context()); err == nil || errors.Is(err, ErrNotFound) {
			t.Errorf("%d = %v, want another error", status, err)
		}
	}
	srv.Close()
	if _, err := l.LoadActive(t.Context()); err == nil || errors.Is(err, ErrNotFound) {
		t.Errorf("no connection = %v, want another error", err)
	}
}
