package httpx

import (
	"net/http"
	"os"
	"strings"
)

// CORS wraps next with optional CORS headers driven by ONTO_CORS_ALLOWED_ORIGINS
// (comma-separated origins, or "*"). When unset, requests pass through unchanged (same-origin default).
func CORS(next http.Handler) http.Handler {
	raw := strings.TrimSpace(os.Getenv("ONTO_CORS_ALLOWED_ORIGINS"))
	if raw == "" {
		return next
	}
	allowAll := raw == "*"
	allowed := map[string]bool{}
	if !allowAll {
		for _, p := range strings.Split(raw, ",") {
			if o := strings.TrimRight(strings.TrimSpace(p), "/"); o != "" {
				allowed[strings.ToLower(o)] = true
			}
		}
	}
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		origin := strings.TrimRight(r.Header.Get("Origin"), "/")
		if origin != "" && (allowAll || allowed[strings.ToLower(origin)]) {
			if allowAll {
				w.Header().Set("Access-Control-Allow-Origin", "*")
			} else {
				w.Header().Set("Access-Control-Allow-Origin", origin)
				w.Header().Set("Access-Control-Allow-Credentials", "true")
				w.Header().Add("Vary", "Origin")
			}
			w.Header().Set("Access-Control-Allow-Methods", "GET, POST, PUT, PATCH, DELETE, OPTIONS")
			w.Header().Set("Access-Control-Allow-Headers", "Authorization, Content-Type, Idempotency-Key, X-Actor, X-Actor-Kind, X-Actor-Groups, X-On-Behalf-Of, X-Onto-Scenario, X-Onto-Branch, X-Onto-Consistency, X-Justification, X-Onto-Checkpoint-Justification, Last-Event-ID")
			w.Header().Set("Access-Control-Expose-Headers", "Content-Disposition, X-Onto-Export-Watermark, X-Onto-Export-Id, X-Onto-Export-Row-Count, X-Onto-Export-Redacted-Columns, X-Onto-Authz-Pending, X-Onto-Authz-Refused, X-SDK-Checksum")
			if r.Method == http.MethodOptions {
				w.WriteHeader(http.StatusNoContent)
				return
			}
		}
		next.ServeHTTP(w, r)
	})
}
