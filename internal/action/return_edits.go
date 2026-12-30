package action

import (
	"context"
	"sort"
	"strings"

	"github.com/acme/ontology/internal/authz"
	"github.com/acme/ontology/internal/objstore"
	"github.com/acme/ontology/internal/secrets"
	"github.com/acme/ontology/internal/spec"
)

// ReturnedObject is a read-trimmed object view returned directly when returnEdits: true is requested.
type ReturnedObject struct {
	Ontology   string         `json:"ontology,omitempty"`
	Type       string         `json:"type"`
	PK         string         `json:"pk"`
	Version    int64          `json:"version"`
	Properties map[string]any `json:"properties"`
	Redacted   []string       `json:"__redacted,omitempty"`
}

// populateReturnedEdits re-reads every object created or modified by res under the caller's full
// read-path security model (OpenFGA viewer, CBAC Markings, RestrictedView, sensitivity clearances,
// visibleToRelation, cell-level maskingPolicy, and Cipher envelope masking). Objects that the
// caller wrote but cannot read back are omitted and counted in res.HiddenEditCount.
func (e *Engine) populateReturnedEdits(ctx context.Context, ont *spec.CompiledOntology, actor Actor, res *ApplyResult) error {
	if res == nil || ont == nil {
		return nil
	}
	var refs []objstore.ObjectRef
	seen := map[objstore.ObjectRef]bool{}
	add := func(r RefJSON) {
		ref := objstore.ObjectRef{Type: r.Type, PK: r.PK}
		if ref.Type != "" && ref.PK != "" && !seen[ref] {
			seen[ref] = true
			refs = append(refs, ref)
		}
	}
	for _, r := range res.Edits.Created {
		add(r)
	}
	for _, r := range res.Edits.Modified {
		add(r)
	}

	var loaded map[objstore.ObjectRef]*objstore.Object
	if len(refs) > 0 {
		var err error
		loaded, err = e.loader(ctx).GetMany(ctx, ont, refs)
		if err != nil {
			return err
		}
	}

	projectOne := func(r RefJSON) (*ReturnedObject, bool, error) {
		ref := objstore.ObjectRef{Type: r.Type, PK: r.PK}
		obj := loaded[ref]
		ot := ont.ObjectTypes[ref.Type]
		if obj == nil || obj.Deleted || ot == nil {
			return nil, false, nil
		}
		// 1. CBAC ObjectType & Row Markings
		if !authz.ObjectTypePermittedByMarkings(ot, actor.Markings) || !authz.SatisfiesMarkings(actor.Markings, obj.Markings) {
			return nil, false, nil
		}
		// 2. RestrictedView
		if ot.RestrictedView != nil && len(ot.RestrictedView.Rules) > 0 {
			if rvOK, _, _, rerr := authz.MatchRestrictedView(ot, actor.ActorContext(), obj.Props); rerr != nil || !rvOK {
				return nil, false, nil
			}
		}
		// 3. OpenFGA viewer relation
		if ot.Authz != nil {
			ok, aerr := e.allowed(ctx, actor, "viewer", authz.ObjectName(ctx, ot.Authz.FGAType, ref.PK))
			if aerr != nil {
				return nil, false, aerr
			}
			if !ok {
				return nil, false, nil
			}
		}

		// 4. Property-level sensitivity, visibleToRelation, property markings, cell maskingPolicy, and Cipher masking
		clearance := e.Clearances.LevelFor(actor.Groups, actor.Clearance)
		var extraAllowed map[string]bool
		if ot.Authz != nil {
			for _, p := range ot.Properties {
				if p.VisibleToRelation == "" || !authz.NeedsRedaction(p, clearance) {
					continue
				}
				if extraAllowed == nil {
					extraAllowed = map[string]bool{}
				}
				if ok, err := e.allowed(ctx, actor, p.VisibleToRelation, authz.ObjectName(ctx, ot.Authz.FGAType, ref.PK)); err == nil && ok {
					extraAllowed[p.APIName] = true
				}
			}
		}
		props, redacted := authz.RedactWithMarkings(ot, obj.Props, clearance, actor.Markings, extraAllowed)
		redSet := map[string]bool{}
		for _, rn := range redacted {
			redSet[rn] = true
		}
		// Remove vectors from wire return
		for _, pn := range ot.PropertyOrder {
			p := ot.Properties[pn]
			if p == nil {
				continue
			}
			if p.Type.Base == spec.TVector {
				delete(props, pn)
				continue
			}
			// Mask Cipher envelopes so raw ciphertext is never exposed
			if p.Cipher != nil {
				if rawVal, ok := props[pn].(string); ok && strings.HasPrefix(rawVal, secrets.CipherEnvelopePrefix) {
					pattern := "full"
					if ch := ont.CipherChannels[p.Cipher.Channel]; ch != nil && ch.DefaultMaskPattern != "" {
						pattern = ch.DefaultMaskPattern
					}
					props[pn] = maskCipherReturnValue(pattern)
					if !redSet[pn] {
						redacted = append(redacted, pn)
						redSet[pn] = true
					}
				}
				continue
			}
			// Cell-level dynamic ABAC maskingPolicy
			if p.MaskingPolicy != nil && len(p.MaskingPolicy.Rules) > 0 && !redSet[pn] {
				unmasked, _, _, merr := authz.MatchPropertyMasking(ot, p, actor.ActorContext(), obj.Props)
				if merr != nil || !unmasked {
					props[pn] = authz.ApplyPropertyMask(p.MaskingPolicy.EffectiveMaskMode(), props[pn])
					redacted = append(redacted, pn)
					redSet[pn] = true
				}
			}
		}
		sort.Strings(redacted)
		return &ReturnedObject{
			Ontology:   ont.APIName,
			Type:       ref.Type,
			PK:         ref.PK,
			Version:    obj.Version,
			Properties: props,
			Redacted:   redacted,
		}, true, nil
	}

	createdOut := make([]ReturnedObject, 0, len(res.Edits.Created))
	for _, r := range res.Edits.Created {
		ro, visible, err := projectOne(r)
		if err != nil {
			return err
		}
		if visible && ro != nil {
			createdOut = append(createdOut, *ro)
		} else {
			res.HiddenEditCount++
		}
	}
	modifiedOut := make([]ReturnedObject, 0, len(res.Edits.Modified))
	for _, r := range res.Edits.Modified {
		ro, visible, err := projectOne(r)
		if err != nil {
			return err
		}
		if visible && ro != nil {
			modifiedOut = append(modifiedOut, *ro)
		} else {
			res.HiddenEditCount++
		}
	}
	deletedOut := make([]RefJSON, len(res.Edits.Deleted))
	copy(deletedOut, res.Edits.Deleted)

	res.CreatedObjects = createdOut
	res.ModifiedObjects = modifiedOut
	res.DeletedKeys = deletedOut
	return nil
}

func maskCipherReturnValue(pattern string) string {
	switch strings.ToLower(strings.TrimSpace(pattern)) {
	case "last4":
		return "****"
	case "email":
		return "***@***"
	default:
		return "[CIPHER]"
	}
}
