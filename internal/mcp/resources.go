package mcp

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/url"
	"strings"

	"github.com/acme/ontology/internal/spec"
)

// Resource URIs (scheme "ontology"):
//
//	ontology://<ontology>/schema                    the ontology described for an agent (Markdown)
//	ontology://<ontology>/object-types/<type>       one object type (JSON)
//	ontology://<ontology>/objects/<type>/<pk>       one object, read with the caller's permissions (JSON)
const resourceScheme = "ontology://"

type resourceKind int

const (
	resSchema resourceKind = iota + 1
	resObjectType
	resObject
)

type resourceRef struct {
	kind resourceKind
	typ  string
	pk   string
}

func (s *Server) ontologyNameFor(ont *spec.CompiledOntology) string {
	if ont != nil && ont.APIName != "" {
		return ont.APIName
	}
	if s.Backend != nil && s.Backend.Ontology != "" {
		return s.Backend.Ontology
	}
	return "ontology"
}

func (s *Server) schemaURI(ont *spec.CompiledOntology) string {
	return resourceScheme + s.ontologyNameFor(ont) + "/schema"
}

func (s *Server) objectTypeURI(ont *spec.CompiledOntology, t string) string {
	return resourceScheme + s.ontologyNameFor(ont) + "/object-types/" + url.PathEscape(t)
}

func (s *Server) objectURI(ont *spec.CompiledOntology, t, pk string) string {
	return resourceScheme + s.ontologyNameFor(ont) + "/objects/" + url.PathEscape(t) + "/" + url.PathEscape(pk)
}

// parseResource validates a resource URI against the active ontology.
func (s *Server) parseResource(ont *spec.CompiledOntology, uri string) (resourceRef, bool) {
	rest, ok := strings.CutPrefix(uri, resourceScheme+s.ontologyNameFor(ont)+"/")
	if !ok {
		return resourceRef{}, false
	}
	parts := strings.Split(rest, "/")
	for i, p := range parts {
		u, err := url.PathUnescape(p)
		if err != nil || u == "" {
			return resourceRef{}, false
		}
		parts[i] = u
	}
	switch {
	case len(parts) == 1 && parts[0] == "schema":
		return resourceRef{kind: resSchema}, true
	case len(parts) == 2 && parts[0] == "object-types" && ont.ObjectTypes[parts[1]] != nil:
		return resourceRef{kind: resObjectType, typ: parts[1]}, true
	case len(parts) == 3 && parts[0] == "objects" && ont.ObjectTypes[parts[1]] != nil:
		return resourceRef{kind: resObject, typ: parts[1], pk: parts[2]}, true
	}
	return resourceRef{}, false
}

func (s *Server) listResources(ont *spec.CompiledOntology) map[string]any {
	name := s.ontologyNameFor(ont)
	res := []map[string]any{{
		"uri": s.schemaURI(ont), "name": "schema", "title": "Ontology " + name,
		"description": "Object types, properties, links and actions of the ontology.",
		"mimeType":    "text/markdown",
		"annotations": map[string]any{"audience": []string{"assistant"}, "priority": 0.9},
	}}
	for _, typeName := range typeEnum(ont) {
		ot := ont.ObjectTypes[typeName]
		title := typeName
		if ot.DisplayName != "" {
			title = ot.DisplayName + " (" + typeName + ")"
		}
		res = append(res, map[string]any{
			"uri": s.objectTypeURI(ont, typeName), "name": "object-type-" + typeName, "title": title,
			"description": "Properties and links of " + typeName + ".", "mimeType": "application/json",
		})
	}
	return map[string]any{"resultType": "complete", "resources": res, "ttlMs": 60000, "cacheScope": "public"}
}

func (s *Server) listResourceTemplates(ont *spec.CompiledOntology) map[string]any {
	return map[string]any{"resultType": "complete", "resourceTemplates": []map[string]any{{
		"uriTemplate": resourceScheme + s.ontologyNameFor(ont) + "/objects/{objectType}/{pk}",
		"name":        "object",
		"title":       "Ontology object",
		"description": "One object by type and primary key, with your permissions applied (hidden properties are in __redacted).",
		"mimeType":    "application/json",
	}}, "ttlMs": 300000, "cacheScope": "public"}
}

// readResource returns the contents of uri, or a JSON-RPC error.
func (s *Server) readResource(ctx context.Context, h http.Header, ont *spec.CompiledOntology, uri string) (map[string]any, *protoErr) {
	notFound := &protoErr{Code: CodeInvalidParams, Message: "Resource not found", Data: map[string]any{"uri": uri}}
	ref, ok := s.parseResource(ont, uri)
	if !ok {
		return nil, notFound
	}
	content := map[string]any{"uri": uri}
	scope := "public"
	switch ref.kind {
	case resSchema:
		_, text := Describe(ont, "")
		content["mimeType"] = "text/markdown"
		content["text"] = text
	case resObjectType:
		structured, _ := Describe(ont, ref.typ)
		content["mimeType"] = "application/json"
		content["text"] = pretty(structured)
	case resObject:
		obj, err := s.backendFor(ont).GetObject(ctx, h, ref.typ, ref.pk)
		if err != nil {
			var be *BackendError
			if errors.As(err, &be) && be.Status == http.StatusNotFound {
				return nil, notFound
			}
			return nil, &protoErr{Code: CodeInternal, Message: "cannot read the object: " + err.Error(), Data: map[string]any{"uri": uri}}
		}
		raw, _ := json.MarshalIndent(obj, "", "  ")
		content["mimeType"] = "application/json"
		content["text"] = string(raw)
		scope = "private"
	}
	return map[string]any{"resultType": "complete", "contents": []map[string]any{content}, "ttlMs": 30000, "cacheScope": scope}, nil
}
