package media

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/acme/ontology/internal/platform/apperr"
	"github.com/acme/ontology/internal/spec"
)

// part finds the first content part of the given type in the last message of a
// chat or messages request.
func part(body map[string]any, kind string) map[string]any {
	msgs, _ := body["messages"].([]any)
	if len(msgs) == 0 {
		return nil
	}
	parts, _ := msgs[len(msgs)-1].(map[string]any)["content"].([]any)
	for _, p := range parts {
		if m, _ := p.(map[string]any); m["type"] == kind {
			return m
		}
	}
	return nil
}

func TestScannedPagesAreShownToTheVisionModel(t *testing.T) {
	compiled := &spec.CompiledOntology{APIName: "mro", ActionTypes: map[string]*spec.ActionType{
		"createWorkOrder": {
			APIName: "createWorkOrder", ParamOrder: []string{"summary"},
			Parameters: map[string]*spec.ActionParam{"summary": {APIName: "summary", Type: spec.ParamType{Kind: spec.KindPrimitive, Base: spec.TString}}},
		},
	}}
	const answer = `{"fields":{"summary":"read from the scan"},"citations":[],"warnings":[]}`
	var body map[string]any
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body = nil
		_ = json.NewDecoder(r.Body).Decode(&body)
		w.Header().Set("Content-Type", "application/json")
		if strings.HasSuffix(r.URL.Path, "/messages") {
			_ = json.NewEncoder(w).Encode(map[string]any{
				"id": "m", "type": "message", "role": "assistant", "stop_reason": "end_turn",
				"content": []any{map[string]any{"type": "thinking", "thinking": "", "signature": "s"}, map[string]any{"type": "text", "text": answer}},
				"usage":   map[string]any{"input_tokens": 1, "output_tokens": 1},
			})
			return
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"choices": []any{map[string]any{"message": map[string]any{"content": answer}}}})
	}))
	defer srv.Close()

	scan := buildEmptySinglePagePDF()
	encoded := base64.StdEncoding.EncodeToString(scan)
	text := []ChunkRecord{{PageNumber: 1, Content: "page one"}}
	docs := map[string]struct {
		doc  *Document
		seen bool
	}{
		"scanned":          {&Document{ID: "d1", Filename: "scan.pdf", FileExt: ".pdf", PageCount: 1, Metadata: map[string]any{"needsVisionOCR": true}}, true},
		"one scanned page": {&Document{ID: "d2", Filename: "mixed.pdf", FileExt: ".pdf", PageCount: 2}, true},
		"text only":        {&Document{ID: "d3", Filename: "text.pdf", FileExt: ".pdf", PageCount: 1}, false},
	}
	req := ExtractDraftRequest{TargetActionType: "createWorkOrder"}
	for _, provider := range []struct {
		name, base string
		sent       func() any
	}{
		{"openai", srv.URL, func() any {
			file, _ := part(body, "file")["file"].(map[string]any)
			return file["file_data"]
		}},
		{"anthropic", srv.URL + "/v1", func() any {
			source, _ := part(body, "document")["source"].(map[string]any)
			if source["media_type"] != "application/pdf" {
				return nil
			}
			return "data:application/pdf;base64," + source["data"].(string)
		}},
	} {
		v := &VisionExtractor{Provider: provider.name, BaseURL: provider.base, APIKeyRef: "k", Model: "m", HTTP: srv.Client()}
		for name, tc := range docs {
			out, err := v.Extract(context.Background(), compiled, tc.doc, text, scan, req)
			if err != nil || out.Fields["summary"] != "read from the scan" {
				t.Fatalf("%s, %s: %v %v", provider.name, name, out, err)
			}
			if got := provider.sent(); (got == "data:application/pdf;base64,"+encoded) != tc.seen {
				t.Errorf("%s, %s: the file sent is %.60v, want it sent: %v", provider.name, name, got, tc.seen)
			}
			if _, set := body["temperature"]; set && provider.name == "anthropic" {
				t.Error("anthropic: temperature is sent, which current models refuse")
			}
		}
		// Without the file there is nothing to look at, so no answer is made up. Old documents have only their text.
		for name, stored := range map[string][]byte{"nothing": nil, "extracted text": []byte("Page 1 of the scan")} {
			body = nil
			_, err := v.Extract(context.Background(), compiled, docs["scanned"].doc, text, stored, req)
			var ae *apperr.Error
			if !errors.As(err, &ae) || ae.Code != "DOCUMENT_CONTENT_MISSING" || body != nil {
				t.Errorf("%s with %s stored: %v, want DOCUMENT_CONTENT_MISSING and no call", provider.name, name, err)
			}
		}
	}
}
