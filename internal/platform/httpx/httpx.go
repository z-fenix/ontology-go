// Package httpx holds small HTTP helpers shared by the services.
package httpx

import (
	"encoding/json"
	"log/slog"
	"net/http"

	"github.com/acme/ontology/internal/platform/apperr"
	"github.com/acme/ontology/internal/platform/i18n"
)

// WriteJSON writes v as JSON with the given status.
func WriteJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	if v != nil {
		_ = json.NewEncoder(w).Encode(v)
	}
}

// WriteError maps err to its Error and writes it, localizing the message when the caller
// sends Accept-Language or ?lang=.
func WriteError(w http.ResponseWriter, r *http.Request, err error) {
	ae := apperr.As(err)
	if ae.HTTPStatus >= 500 {
		slog.ErrorContext(r.Context(), "request failed", "code", ae.Code, "err", ae.Error(), "path", r.URL.Path)
	}
	out := *ae
	if locale, explicit := i18n.LocaleFromRequest(r); explicit {
		w.Header().Set("Content-Language", locale)
		if locMsg := i18n.LocalizeError(locale, ae.Code, ae.Message); locMsg != "" && locMsg != ae.Message {
			details := make(map[string]any, len(ae.Details)+1)
			for k, v := range ae.Details {
				details[k] = v
			}
			if _, hasTech := details["technicalMessage"]; !hasTech && ae.Message != "" {
				details["technicalMessage"] = ae.Message
			}
			out.Message = locMsg
			out.Details = details
		}
	}
	WriteJSON(w, out.HTTPStatus, &out)
}

// DecodeJSON decodes the request body into v, rejecting unknown fields.
func DecodeJSON(r *http.Request, v any) error {
	dec := json.NewDecoder(r.Body)
	dec.DisallowUnknownFields()
	if err := dec.Decode(v); err != nil {
		return apperr.BadRequest("INVALID_BODY", "invalid request body: %v", err)
	}
	return nil
}
