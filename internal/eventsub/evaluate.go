// Package eventsub implements governed, real-time, per-service-principal security-trimmed
// event stream subscriptions over edits.outbox with fail-closed read auditing and DLQ re-auth replay.
package eventsub

import (
	"context"
	"encoding/json"
	"fmt"
	"reflect"
	"slices"
	"sort"
	"strings"
	"time"

	"github.com/acme/ontology/internal/authz"
	"github.com/acme/ontology/internal/compassguard"
	"github.com/acme/ontology/internal/objstore"
	"github.com/acme/ontology/internal/secrets"
	"github.com/acme/ontology/internal/serviceprincipal"
	"github.com/acme/ontology/internal/spec"
)

// RawObjectTransition captures the internal before/after state of one edits.outbox event
// evaluated (and re-evaluated on DLQ replay) against a subscription's service principal.
type RawObjectTransition struct {
	OutboxID       int64          `json:"outboxId"`
	Ontology       string         `json:"ontology"`
	ObjectType     string         `json:"objectType"`
	PK             string         `json:"pk"`
	Op             string         `json:"op"`
	Source         string         `json:"source,omitempty"`
	ActionRID      string         `json:"actionRid,omitempty"`
	Before         map[string]any `json:"before,omitempty"`
	After          map[string]any `json:"after,omitempty"`
	BeforeMarkings []string       `json:"beforeMarkings,omitempty"`
	AfterMarkings  []string       `json:"afterMarkings,omitempty"`
	OccurredAt     time.Time      `json:"occurredAt"`
}

// DeliveredEvent is the security-trimmed external event payload pushed to webhook or Kafka targets.
// For REMOVED events, Properties, Redacted, and ChangedFields are intentionally omitted to guarantee
// zero leakage of post-change values.
type DeliveredEvent struct {
	DeliveryID    string         `json:"deliveryId"`
	Ontology      string         `json:"ontology"`
	Subscription  string         `json:"subscription"`
	EventType     string         `json:"eventType"` // ADDED | MODIFIED | REMOVED
	ObjectType    string         `json:"objectType"`
	PK            string         `json:"pk"`
	OutboxID      int64          `json:"outboxId"`
	OccurredAt    time.Time      `json:"occurredAt"`
	Properties    map[string]any `json:"properties,omitempty"`
	Redacted      []string       `json:"__redacted,omitempty"`
	ChangedFields []string       `json:"changedFields,omitempty"`
}

// CompassChecker optionally evaluates Compass folder markings/trash policies on the ontology.
type CompassChecker interface {
	Evaluate(ctx context.Context, subj compassguard.Subject, kind, refID, name, parentID string) (compassguard.Decision, error)
}

// Evaluator evaluates before/after object transitions against live service-principal security policies.
type Evaluator struct {
	Authorizer authz.Authorizer
	Clearances authz.Clearances
	Compass    CompassChecker
}

type evaluatedState struct {
	matched  bool
	trimmed  map[string]any
	redacted []string
}

func parseSubWhere(raw map[string]any) (*objstore.Where, error) {
	if len(raw) == 0 {
		return nil, nil
	}
	b, err := json.Marshal(raw)
	if err != nil {
		return nil, err
	}
	var w objstore.Where
	if err := json.Unmarshal(b, &w); err != nil {
		return nil, err
	}
	return &w, nil
}

func (ev *Evaluator) checkFGA(ctx context.Context, ont *spec.CompiledOntology, ot *spec.ObjectType,
	principal *serviceprincipal.Profile, pk, relation string, props map[string]any) (bool, error) {
	if ot.Authz == nil || ev.Authorizer == nil {
		return true, nil
	}
	if relation == "" {
		relation = "viewer"
	}
	objName := authz.ObjectName(ctx, ot.Authz.FGAType, pk)
	extra := authz.DesiredTuples(ctx, ont, ot, pk, props, false)
	candidates := principalUserRefs(ctx, principal)
	for _, userRef := range candidates {
		ok, err := authz.CheckWith(ctx, ev.Authorizer, userRef, relation, objName, extra)
		if err != nil {
			return false, err
		}
		if ok {
			return true, nil
		}
	}
	return false, nil
}

func principalUserRefs(ctx context.Context, p *serviceprincipal.Profile) []string {
	if p == nil {
		return nil
	}
	var out []string
	if u := strings.TrimSpace(p.Username); u != "" {
		out = append(out, authz.UserName(ctx, u))
	}
	if id := strings.TrimSpace(p.ID); id != "" && id != strings.TrimSpace(p.Username) {
		out = append(out, authz.UserName(ctx, id))
	}
	return out
}

func (ev *Evaluator) evalState(ctx context.Context, ont *spec.CompiledOntology, ot *spec.ObjectType,
	sub *spec.EventSubscription, parsedFilter *objstore.Where, filterFields []string,
	principal *serviceprincipal.Profile, pk string, props map[string]any, markings []string) (evaluatedState, error) {
	if props == nil || principal == nil {
		return evaluatedState{}, nil
	}

	// 1. Compass ontology policy check (when configured).
	if ev.Compass != nil {
		dec, err := ev.Compass.Evaluate(ctx, compassguard.Subject{
			ID:       principal.Username,
			Groups:   principal.Groups,
			Markings: principal.Markings,
		}, compassguard.KindOntology, ont.APIName, ont.APIName, "")
		if err != nil {
			return evaluatedState{}, err
		}
		if !dec.Allowed {
			return evaluatedState{}, nil
		}
	}

	// 2. OpenFGA object read check with contextual tuples derived from this exact state's props.
	if ot.Authz != nil {
		allowed, err := ev.checkFGA(ctx, ont, ot, principal, pk, "viewer", props)
		if err != nil {
			return evaluatedState{}, err
		}
		if !allowed {
			return evaluatedState{}, nil
		}
	}

	// 3. RestrictedView ABAC row-level policy.
	actorCtx := authz.ActorContext{
		ID:         principal.Username,
		OrgID:      principal.OrgID,
		Email:      principal.Email,
		Department: principal.Department,
		Groups:     principal.Groups,
		Roles:      principal.Roles,
		Attributes: principal.Attributes,
	}
	rvAllowed, _, _, err := authz.MatchRestrictedView(ot, actorCtx, props)
	if err != nil {
		return evaluatedState{}, err
	}
	if !rvAllowed {
		return evaluatedState{}, nil
	}

	// 4. Mandatory AND CBAC Markings (type-level + instance-level) + PBAC compliance purpose binding.
	reqMarkings := authz.UnionMarkings(ot.Markings, markings)
	if !authz.SatisfiesMarkings(principal.Markings, reqMarkings) {
		return evaluatedState{}, nil
	}
	var activePurposes []string
	if sub != nil && strings.TrimSpace(sub.Purpose) != "" {
		if !principal.HasPurpose(sub.Purpose) {
			return evaluatedState{}, nil
		}
		activePurposes = []string{strings.TrimSpace(sub.Purpose)}
	}
	if ok, _ := authz.ObjectTypePermittedByPurpose(ot, activePurposes); !ok {
		return evaluatedState{}, nil
	}

	// 5. Column-level security trimming (sensitivity + visibleToRelation + property markings + PBAC purpose) & Cipher masking iron rule.
	effLevel := ev.Clearances.LevelFor(principal.Groups, principal.Clearance)
	trimmed := make(map[string]any, len(ot.PropertyOrder))
	redactedSet := map[string]bool{}
	for _, pname := range ot.PropertyOrder {
		p := ot.Properties[pname]
		if p == nil || p.Type.Base == spec.TVector {
			continue
		}
		// Property-level CBAC markings.
		if !authz.SatisfiesMarkings(principal.Markings, p.Markings) {
			redactedSet[pname] = true
			continue
		}
		// Property-level PBAC purpose binding.
		if !authz.PropertyPermittedByPurpose(p, activePurposes) {
			redactedSet[pname] = true
			continue
		}
		// Sensitivity clearance (with optional visibleToRelation unlock).
		if authz.NeedsRedaction(p, effLevel) {
			unlocked := false
			if p.VisibleToRelation != "" && ot.Authz != nil && ev.Authorizer != nil {
				ok, err := ev.checkFGA(ctx, ont, ot, principal, pk, p.VisibleToRelation, props)
				if err != nil {
					return evaluatedState{}, err
				}
				unlocked = ok
			}
			if !unlocked {
				redactedSet[pname] = true
				continue
			}
		}
		rawVal, exists := props[pname]
		if !exists {
			continue
		}
		if p.Cipher != nil {
			// Iron rule: Cipher properties NEVER decrypt and NEVER emit raw cipher:v1:... envelopes.
			if rawVal == nil {
				trimmed[pname] = nil
			} else {
				trimmed[pname] = secrets.FormatCipherMask(p.Cipher.EffectiveMaskPattern(), fmt.Sprint(rawVal))
			}
			continue
		}
		if p.MaskingPolicy != nil {
			unmasked, _, _, merr := authz.MatchPropertyMasking(ot, p, actorCtx, props)
			if merr != nil {
				return evaluatedState{}, merr
			}
			if !unmasked {
				trimmed[pname] = authz.ApplyPropertyMask(p.MaskingPolicy.EffectiveMaskMode(), rawVal)
				continue
			}
		}
		trimmed[pname] = rawVal
	}
	redacted := sortedMapKeys(redactedSet)

	// 6. Subscription declarative filter: every referenced field MUST be readable (never redacted) to avoid side-channels.
	if parsedFilter != nil {
		for _, ff := range filterFields {
			if redactedSet[ff] {
				return evaluatedState{}, nil
			}
		}
		ok, err := objstore.EvalWhere(ot, props, parsedFilter)
		if err != nil {
			return evaluatedState{}, err
		}
		if !ok {
			return evaluatedState{}, nil
		}
	}

	return evaluatedState{
		matched:  true,
		trimmed:  trimmed,
		redacted: redacted,
	}, nil
}

// Evaluate applies the zero-leakage before/after edge transition matrix for one outbox event
// under principal's live permissions. Returns (nil, nil) when the event must be silently dropped
// or suppressed (invisible->invisible, event type not subscribed, or only unauthorized columns changed).
func (ev *Evaluator) Evaluate(ctx context.Context, ont *spec.CompiledOntology, sub *spec.EventSubscription,
	principal *serviceprincipal.Profile, tr RawObjectTransition) (*DeliveredEvent, error) {
	if ont == nil || sub == nil || !sub.Enabled || principal == nil {
		return nil, nil
	}
	ot := ont.ObjectTypes[sub.ObjectType]
	if ot == nil {
		return nil, nil
	}
	parsedFilter, err := parseSubWhere(sub.Filter)
	if err != nil {
		return nil, err
	}
	filterFields := sub.FilterFields()

	beforeState, err := ev.evalState(ctx, ont, ot, sub, parsedFilter, filterFields, principal, tr.PK, tr.Before, tr.BeforeMarkings)
	if err != nil {
		return nil, err
	}
	afterState, err := ev.evalState(ctx, ont, ot, sub, parsedFilter, filterFields, principal, tr.PK, tr.After, tr.AfterMarkings)
	if err != nil {
		return nil, err
	}

	occurredAt := tr.OccurredAt
	if occurredAt.IsZero() {
		occurredAt = time.Now().UTC()
	}
	deliveryID := fmt.Sprintf("%s:%s:%d", ont.APIName, sub.APIName, tr.OutboxID)

	switch {
	case !beforeState.matched && afterState.matched:
		if !slices.Contains(sub.Events, spec.EventSubAdded) {
			return nil, nil
		}
		return &DeliveredEvent{
			DeliveryID:    deliveryID,
			Ontology:      ont.APIName,
			Subscription:  sub.APIName,
			EventType:     spec.EventSubAdded,
			ObjectType:    ot.APIName,
			PK:            tr.PK,
			OutboxID:      tr.OutboxID,
			OccurredAt:    occurredAt,
			Properties:    afterState.trimmed,
			Redacted:      afterState.redacted,
			ChangedFields: sortedAnyKeys(afterState.trimmed),
		}, nil

	case beforeState.matched && afterState.matched:
		if !slices.Contains(sub.Events, spec.EventSubModified) {
			return nil, nil
		}
		changed := visibleChangedFields(beforeState.trimmed, afterState.trimmed)
		if len(changed) == 0 {
			// Suppress delivery when only unauthorized/redacted columns (or raw ciphertext with unchanged mask) changed.
			return nil, nil
		}
		return &DeliveredEvent{
			DeliveryID:    deliveryID,
			Ontology:      ont.APIName,
			Subscription:  sub.APIName,
			EventType:     spec.EventSubModified,
			ObjectType:    ot.APIName,
			PK:            tr.PK,
			OutboxID:      tr.OutboxID,
			OccurredAt:    occurredAt,
			Properties:    afterState.trimmed,
			Redacted:      afterState.redacted,
			ChangedFields: changed,
		}, nil

	case beforeState.matched && !afterState.matched:
		if !slices.Contains(sub.Events, spec.EventSubRemoved) {
			return nil, nil
		}
		// Zero post-change property leakage: REMOVED carries ONLY PK and event metadata.
		return &DeliveredEvent{
			DeliveryID:   deliveryID,
			Ontology:     ont.APIName,
			Subscription: sub.APIName,
			EventType:    spec.EventSubRemoved,
			ObjectType:   ot.APIName,
			PK:           tr.PK,
			OutboxID:     tr.OutboxID,
			OccurredAt:   occurredAt,
		}, nil

	default:
		// Invisible/unmatched -> invisible/unmatched: silent drop, zero PK leakage.
		return nil, nil
	}
}

func visibleChangedFields(before, after map[string]any) []string {
	keys := map[string]bool{}
	for k := range before {
		keys[k] = true
	}
	for k := range after {
		keys[k] = true
	}
	var out []string
	for k := range keys {
		bv, bok := before[k]
		av, aok := after[k]
		if bok != aok || !jsonValuesEqual(bv, av) {
			out = append(out, k)
		}
	}
	sort.Strings(out)
	return out
}

func jsonValuesEqual(a, b any) bool {
	if a == nil && b == nil {
		return true
	}
	if a == nil || b == nil {
		return false
	}
	if reflect.DeepEqual(a, b) {
		return true
	}
	aj, errA := json.Marshal(a)
	bj, errB := json.Marshal(b)
	return errA == nil && errB == nil && string(aj) == string(bj)
}

func sortedMapKeys(m map[string]bool) []string {
	if len(m) == 0 {
		return nil
	}
	out := make([]string, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	sort.Strings(out)
	return out
}

func sortedAnyKeys(m map[string]any) []string {
	if len(m) == 0 {
		return nil
	}
	out := make([]string, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	sort.Strings(out)
	return out
}
