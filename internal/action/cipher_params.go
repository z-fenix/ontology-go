package action

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"strings"

	"github.com/acme/ontology/internal/expr"
	"github.com/acme/ontology/internal/platform/apperr"
	"github.com/acme/ontology/internal/platform/exactjson"
	"github.com/acme/ontology/internal/secrets"
	"github.com/acme/ontology/internal/spec"
)

// parameterChannel binds sealed parameters. No property can use it, since names of channels have no hyphens; so a
// ciphertext copied out of a property does not open as a parameter, nor the other way round.
const parameterChannel = "action-parameter"

// stepProvenanceKey stores composed/materialized step lineage inside edits.scenario_action.parameters JSONB
// without altering user-facing action parameters or requiring a separate schema migration.
const stepProvenanceKey = "__provenance"

// KeptParameters are the parameters of an action that has yet to run: it waits for an approval, for its time or for the
// commit of its scenario. Values on their way into encrypted properties are sealed, and JSON has only their masks, so
// that every answer of the API is safe. Stores use storageJSON.
type KeptParameters map[string]any

func withStepProvenance(params KeptParameters, sourceScenarioID, sourceActionRID string) KeptParameters {
	out := make(KeptParameters, len(params)+1)
	for k, v := range params {
		out[k] = v
	}
	if sourceScenarioID != "" || sourceActionRID != "" {
		prov := map[string]any{}
		if sourceScenarioID != "" {
			prov["sourceScenarioId"] = sourceScenarioID
		}
		if sourceActionRID != "" {
			prov["sourceActionRid"] = sourceActionRID
		}
		out[stepProvenanceKey] = prov
	}
	return out
}

func extractStepProvenance(params KeptParameters) (sourceScenarioID, sourceActionRID string) {
	if params == nil {
		return "", ""
	}
	prov, ok := params[stepProvenanceKey].(map[string]any)
	if !ok {
		return "", ""
	}
	sourceScenarioID, _ = prov["sourceScenarioId"].(string)
	sourceActionRID, _ = prov["sourceActionRid"].(string)
	return sourceScenarioID, sourceActionRID
}

func withoutStepProvenance(m map[string]any) map[string]any {
	if m == nil {
		return map[string]any{}
	}
	if _, has := m[stepProvenanceKey]; !has {
		return m
	}
	out := make(map[string]any, len(m)-1)
	for k, v := range m {
		if k == stepProvenanceKey {
			continue
		}
		out[k] = v
	}
	return out
}

// MarshalJSON shows the masks of sealed values and hides internal step provenance metadata.
func (p KeptParameters) MarshalJSON() ([]byte, error) {
	masked, err := mapLeaves(withoutStepProvenance(map[string]any(p)), func(v any) (any, error) {
		if mask, _, ok := sealedParameter(v); ok {
			return mask, nil
		}
		return v, nil
	})
	if err != nil {
		return nil, err
	}
	return json.Marshal(masked)
}

// storageJSON is the form to store, with the sealed values in it.
func (p KeptParameters) storageJSON() ([]byte, error) { return json.Marshal(map[string]any(p)) }

func sealedParameter(v any) (mask, envelope string, ok bool) {
	s, isText := v.(string)
	if !isText {
		return "", "", false
	}
	channel, mask, _, _, ok := secrets.ParseCipherEnvelope(s)
	return mask, s, ok && channel == parameterChannel
}

// keepParams seals what params carry into encrypted properties. masks are the values that sealCipherEdits sealed.
func (e *Engine) keepParams(ctx context.Context, ont *spec.CompiledOntology, at *spec.ActionType, params map[string]any, masks map[string]string) (KeptParameters, error) {
	return mapSecretParams(ont, at, params, masks, func(v any, mask string) (any, error) {
		raw, err := json.Marshal(v) // keeps the type
		if err != nil {
			return nil, err
		}
		envelope, err := e.CipherStore.SealCipherMasked(ctx, parameterChannel, mask, string(raw))
		if err != nil {
			return nil, apperr.New(http.StatusServiceUnavailable, "CIPHER_KEY_UNAVAILABLE", "failed to encrypt the parameters of %s", at.APIName).Wrap(err)
		}
		return envelope, nil
	})
}

// openParams returns kept parameters as they were submitted, stripping internal step provenance metadata.
func (e *Engine) openParams(ctx context.Context, kept KeptParameters) (map[string]any, error) {
	opened, err := mapLeaves(withoutStepProvenance(map[string]any(kept)), func(v any) (any, error) {
		_, envelope, ok := sealedParameter(v)
		if !ok {
			return v, nil
		}
		raw, _, err := e.CipherStore.OpenCipherValue(ctx, parameterChannel, envelope)
		if err != nil {
			return nil, apperr.New(http.StatusServiceUnavailable, "CIPHER_KEY_UNAVAILABLE", "failed to decrypt the parameters of the action").Wrap(err)
		}
		var out any
		err = exactjson.Unmarshal([]byte(raw), &out)
		return out, err
	})
	if err != nil {
		return nil, err
	}
	return opened.(map[string]any), nil
}

// maskCipherAuditParams returns params as edits.action_run keeps them: with masks for what went into encrypted properties.
func maskCipherAuditParams(ont *spec.CompiledOntology, at *spec.ActionType, params map[string]any, masks map[string]string) map[string]any {
	out, _ := mapSecretParams(ont, at, params, masks, func(_ any, mask string) (any, error) { return mask, nil })
	return out
}

// mapSecretParams replaces every value of params that goes into an encrypted property by what change makes of it: values
// that were sealed as they are, and all of a parameter that a rule writes to an encrypted property, since only a part of
// it or a text around it may have been sealed. References to objects stay; primary keys are never encrypted.
func mapSecretParams(ont *spec.CompiledOntology, at *spec.ActionType, params map[string]any, masks map[string]string, change func(v any, mask string) (any, error)) (map[string]any, error) {
	if len(params) == 0 || len(ont.CipherChannels) == 0 {
		return params, nil
	}
	written := encryptedParams(ont, at)
	out := make(map[string]any, len(params))
	for name, v := range params {
		if p := at.Parameters[name]; p != nil && isObjectParam(p) {
			out[name] = v
			continue
		}
		pattern, secret := written[name]
		changed, err := mapLeaves(v, func(leaf any) (any, error) {
			if leaf == nil || leaf == "" {
				return leaf, nil
			}
			if s, ok := leaf.(string); ok {
				if mask, sealed := masks[s]; sealed {
					return change(leaf, mask)
				}
			}
			if secret {
				return change(leaf, secrets.FormatCipherMask(pattern, fmt.Sprint(leaf)))
			}
			return leaf, nil
		})
		if err != nil {
			return nil, err
		}
		out[name] = changed
	}
	return out, nil
}

func isObjectParam(p *spec.ActionParam) bool {
	return p.Type.Kind == spec.KindObjectRef || p.Type.Kind == spec.KindObjectRefList
}

// encryptedParams returns the parameters that the rules of at write to encrypted properties, alone or within an
// expression or a text, with the mask pattern to show them by.
func encryptedParams(ont *spec.CompiledOntology, at *spec.ActionType) map[string]string {
	out := map[string]string{}
	for _, r := range at.Rules {
		types := []string{r.ObjectType}
		if target := at.Parameters[spec.ParamRef(r.Object)]; target != nil {
			types = ont.ReferableTypes(target.Type)
		} else if lt := ont.LinkTypes[r.LinkType]; lt != nil && lt.ViaObjectType != nil {
			types = []string{lt.ViaObjectType.ObjectType}
		}
		for _, typ := range types {
			ot := ont.ObjectTypes[typ]
			if ot == nil {
				continue
			}
			for _, set := range []map[string]string{r.Set, r.OnCreate, r.OnModify} {
				for prop, template := range set {
					p := ot.Properties[prop]
					if p == nil || p.Cipher == nil {
						continue
					}
					for name, param := range at.Parameters {
						if isObjectParam(param) || !expr.TemplateMentions(template, name) {
							continue
						}
						pattern := p.Cipher.EffectiveMaskPattern()
						if other, ok := out[name]; ok && other != pattern {
							pattern = spec.CipherMaskFull
						}
						out[name] = pattern
					}
				}
			}
		}
	}
	return out
}

// mapLeaves returns a copy of a JSON value with change applied to everything in it that is not a list or an object.
func mapLeaves(v any, change func(any) (any, error)) (any, error) {
	switch x := v.(type) {
	case map[string]any:
		if x == nil {
			return x, nil
		}
		out := make(map[string]any, len(x))
		for k, item := range x {
			changed, err := mapLeaves(item, change)
			if err != nil {
				return nil, err
			}
			out[k] = changed
		}
		return out, nil
	case []any:
		out := make([]any, len(x))
		for i, item := range x {
			changed, err := mapLeaves(item, change)
			if err != nil {
				return nil, err
			}
			out[i] = changed
		}
		return out, nil
	}
	return change(v)
}

// conditionVars returns vars as the conditions of an action see them: without the encrypted properties of objects. What
// is stored of those is ciphertext, so that comparing it gives a wrong answer. Publishing refuses such conditions; one
// that the check cannot tell, such as with a computed name, fails here instead.
func conditionVars(vars map[string]any) map[string]any {
	out := make(map[string]any, len(vars))
	for name, v := range vars {
		out[name] = withoutCiphertext(v)
	}
	return out
}

func withoutCiphertext(v any) any {
	switch x := v.(type) {
	case map[string]any:
		out := make(map[string]any, len(x))
		for k, item := range x {
			if s, ok := item.(string); !ok || !strings.HasPrefix(s, secrets.CipherEnvelopePrefix) {
				out[k] = withoutCiphertext(item)
			}
		}
		return out
	case []any:
		out := make([]any, len(x))
		for i, item := range x {
			out[i] = withoutCiphertext(item)
		}
		return out
	}
	return v
}
