package eventsub

import (
	"fmt"
	"slices"
	"strings"

	"github.com/acme/ontology/internal/authz"
	"github.com/acme/ontology/internal/serviceprincipal"
	"github.com/acme/ontology/internal/spec"
)

// SubscriptionSchemaResult is returned by GET /api/v1/ontologies/{ont}/event-subscriptions/{name}/schema.
type SubscriptionSchemaResult struct {
	Ontology         string         `json:"ontology"`
	Subscription     string         `json:"subscription"`
	ObjectType       string         `json:"objectType"`
	PrincipalID      string         `json:"principalId"`
	Envelope         string         `json:"envelope"`
	ReadableFields   []string       `json:"readableFields"`
	OmittedFields    []string       `json:"omittedFields,omitempty"`
	JSONSchema       map[string]any `json:"schema"`
	CloudEventHeader []string       `json:"cloudEventHeaders,omitempty"`
}

// BuildSubscriptionJSONSchema exports a Draft 2020-12 JSON Schema for the outbound payload of sub,
// trimmed to the exact properties the bound service principal is permitted to read under live
// sensitivity clearance, Markings, Cipher decrypt policy, and PBAC purpose constraints.
func BuildSubscriptionJSONSchema(
	ont *spec.CompiledOntology,
	sub *spec.EventSubscription,
	sp *serviceprincipal.Profile,
) (*SubscriptionSchemaResult, error) {
	if ont == nil || sub == nil {
		return nil, fmt.Errorf("ontology and eventSubscription are required")
	}
	ot := ont.ObjectTypes[sub.ObjectType]
	if ot == nil {
		return nil, fmt.Errorf("objectType %q not found in ontology %q", sub.ObjectType, ont.APIName)
	}
	envelope := effectiveEventEnvelope(sub.Envelope)

	var level spec.Sensitivity
	var callerMarkings []string
	var purposes []string
	if sp != nil {
		level = authz.Clearances{}.LevelFor(sp.Groups, sp.Clearance)
		callerMarkings = sp.Markings
		if sub.Purpose != "" && sp.HasPurpose(sub.Purpose) {
			purposes = []string{sub.Purpose}
		} else if sub.Purpose == "" {
			purposes = sp.Purposes
		}
	} else {
		level = spec.SensConfidential
		if sub.Purpose != "" {
			purposes = []string{sub.Purpose}
		}
	}

	propSchemas := map[string]any{}
	readable := make([]string, 0, len(ot.PropertyOrder))
	omitted := make([]string, 0)
	var requiredProps []string

	for _, pn := range ot.PropertyOrder {
		p := ot.Properties[pn]
		if p == nil {
			continue
		}
		if p.Type.Base == spec.TVector || p.IsFunctionDerived() {
			omitted = append(omitted, pn)
			continue
		}
		// Never expose Cipher ciphertext columns in event schemas.
		if p.Cipher != nil {
			omitted = append(omitted, pn)
			continue
		}
		// Sensitivity ceiling check against service principal clearance.
		if authz.NeedsRedaction(p, level) {
			omitted = append(omitted, pn)
			continue
		}
		// Property-level Markings check when service principal profile is known.
		if sp != nil && len(p.Markings) > 0 && !authz.SatisfiesMarkings(callerMarkings, p.Markings) {
			omitted = append(omitted, pn)
			continue
		}
		// Property-level PBAC purpose check.
		if p.RequirePurpose || len(p.AllowedPurposes) > 0 {
			if !authz.PropertyPermittedByPurpose(p, purposes) {
				omitted = append(omitted, pn)
				continue
			}
		}
		readable = append(readable, pn)
		propSchemas[pn] = propertyToJSONSchema(p)
		if p.Required || pn == ot.PrimaryKey {
			requiredProps = append(requiredProps, pn)
		}
	}

	eventDataSchema := map[string]any{
		"type":                 "object",
		"additionalProperties": false,
		"required":             []string{"ontology", "subscription", "eventType", "objectType", "pk", "outboxId", "occurredAt"},
		"properties": map[string]any{
			"ontology":     map[string]any{"type": "string", "const": ont.APIName},
			"subscription": map[string]any{"type": "string", "const": sub.APIName},
			"eventType":    map[string]any{"type": "string", "enum": append([]string(nil), sub.Events...)},
			"objectType":   map[string]any{"type": "string", "const": ot.APIName},
			"pk":           map[string]any{"type": "string"},
			"outboxId":     map[string]any{"type": "integer"},
			"occurredAt":   map[string]any{"type": "string", "format": "date-time"},
			"properties": map[string]any{
				"type":                 "object",
				"additionalProperties": false,
				"properties":           propSchemas,
				"required":             requiredProps,
			},
			"__redacted":    map[string]any{"type": "array", "items": map[string]any{"type": "string"}},
			"changedFields": map[string]any{"type": "array", "items": map[string]any{"type": "string"}},
		},
	}

	var rootSchema map[string]any
	var ceHeaders []string
	if envelope == spec.EventEnvelopeCloudEvents10 {
		eventTypes := make([]string, 0, len(sub.Events))
		for _, ev := range sub.Events {
			eventTypes = append(eventTypes, fmt.Sprintf("com.ontology.%s.%s.%s", ont.APIName, ot.APIName, strings.ToLower(ev)))
		}
		ceHeaders = []string{"ce_specversion", "ce_id", "ce_source", "ce_type", "ce_subject", "ce_time", "ce_datacontenttype"}
		rootSchema = map[string]any{
			"$schema":              "https://json-schema.org/draft/2020-12/schema",
			"$id":                  fmt.Sprintf("urn:ontology:%s:event-subscription:%s:cloudevents:1.0", ont.APIName, sub.APIName),
			"title":                fmt.Sprintf("%s (%s) CloudEvents 1.0 Event Schema", sub.DisplayName, sub.APIName),
			"type":                 "object",
			"additionalProperties": false,
			"required":             []string{"specversion", "id", "source", "type", "subject", "time", "datacontenttype", "data"},
			"properties": map[string]any{
				"specversion":     map[string]any{"type": "string", "const": "1.0"},
				"id":              map[string]any{"type": "string", "minLength": 1},
				"source":          map[string]any{"type": "string", "const": fmt.Sprintf("/ontologies/%s/subscriptions/%s", ont.APIName, sub.APIName)},
				"type":            map[string]any{"type": "string", "enum": eventTypes},
				"subject":         map[string]any{"type": "string", "pattern": fmt.Sprintf("^%s/.+$", ot.APIName)},
				"time":            map[string]any{"type": "string", "format": "date-time"},
				"datacontenttype": map[string]any{"type": "string", "const": "application/json"},
				"data":            eventDataSchema,
			},
		}
	} else {
		props := eventDataSchema["properties"].(map[string]any)
		props["deliveryId"] = map[string]any{"type": "string", "minLength": 1}
		req := append([]string{"deliveryId"}, eventDataSchema["required"].([]string)...)
		rootSchema = map[string]any{
			"$schema":              "https://json-schema.org/draft/2020-12/schema",
			"$id":                  fmt.Sprintf("urn:ontology:%s:event-subscription:%s:native", ont.APIName, sub.APIName),
			"title":                fmt.Sprintf("%s (%s) Native Event Schema", sub.DisplayName, sub.APIName),
			"type":                 "object",
			"additionalProperties": false,
			"required":             req,
			"properties":           props,
		}
	}

	slices.Sort(omitted)
	return &SubscriptionSchemaResult{
		Ontology:         ont.APIName,
		Subscription:     sub.APIName,
		ObjectType:       ot.APIName,
		PrincipalID:      sub.PrincipalID,
		Envelope:         envelope,
		ReadableFields:   readable,
		OmittedFields:    omitted,
		JSONSchema:       rootSchema,
		CloudEventHeader: ceHeaders,
	}, nil
}

func propertyToJSONSchema(p *spec.Property) map[string]any {
	s := typeRefToJSONSchema(p.Type, p.Fields)
	if p.Description != "" {
		s["description"] = p.Description
	}
	if len(p.Constraints.Enum) > 0 {
		s["enum"] = p.Constraints.Enum
	}
	if p.Constraints.Regex != nil && *p.Constraints.Regex != "" {
		s["pattern"] = *p.Constraints.Regex
	}
	return s
}

func typeRefToJSONSchema(tr spec.TypeRef, fields map[string]*spec.StructField) map[string]any {
	if tr.Base == spec.TArray && tr.Elem != nil {
		elem := typeRefToJSONSchema(*tr.Elem, fields)
		return map[string]any{"type": "array", "items": elem}
	}
	switch tr.Base {
	case spec.TString, spec.TAttachment, spec.TMediaReference:
		return map[string]any{"type": "string"}
	case spec.TUUID:
		return map[string]any{"type": "string", "format": "uuid"}
	case spec.TInteger, spec.TLong:
		return map[string]any{"type": "integer"}
	case spec.TDouble:
		return map[string]any{"type": "number"}
	case spec.TDecimal:
		return map[string]any{"oneOf": []any{map[string]any{"type": "string"}, map[string]any{"type": "number"}}}
	case spec.TBoolean:
		return map[string]any{"type": "boolean"}
	case spec.TDate:
		return map[string]any{"type": "string", "format": "date"}
	case spec.TTimestamp:
		return map[string]any{"type": "string", "format": "date-time"}
	case spec.TGeoPoint:
		return map[string]any{
			"type": "object",
			"properties": map[string]any{
				"lat": map[string]any{"type": "number"},
				"lon": map[string]any{"type": "number"},
			},
			"required": []string{"lat", "lon"},
		}
	case spec.TGeoShape:
		return map[string]any{"type": "object"}
	case spec.TStruct:
		props := map[string]any{}
		var req []string
		for k, f := range fields {
			if f == nil {
				continue
			}
			props[k] = typeRefToJSONSchema(f.Type, f.Fields)
			if f.Required {
				req = append(req, k)
			}
		}
		slices.Sort(req)
		out := map[string]any{"type": "object", "properties": props}
		if len(req) > 0 {
			out["required"] = req
		}
		return out
	default:
		return map[string]any{"type": "string"}
	}
}
