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

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/acme/ontology/internal/authz"
	"github.com/acme/ontology/internal/compassguard"
	"github.com/acme/ontology/internal/objstore"
	"github.com/acme/ontology/internal/secrets"
	"github.com/acme/ontology/internal/spec"
	"github.com/acme/ontology/internal/tenant"
)

// ServicePrincipalProfile captures the live IAM authorization state of one ACTIVE SERVICE principal.
type ServicePrincipalProfile struct {
	ID         string
	Username   string
	OrgID      string
	Email      string
	Department string
	Groups     []string
	Roles      []string
	Clearance  string
	Markings   []string
	Attributes map[string]any
}

// ServicePrincipalResolver resolves an ACTIVE IAM Service Principal in the active tenant org.
// Returns (nil, nil) when the principal does not exist, is not kind=SERVICE, or is DISABLED/LOCKED.
type ServicePrincipalResolver interface {
	ResolveActiveServicePrincipal(ctx context.Context, principalID string) (*ServicePrincipalProfile, error)
}

// PGIAMServicePrincipalResolver queries live iam.* PostgreSQL tables under strict PG 19 RLS.
type PGIAMServicePrincipalResolver struct {
	Pool *pgxpool.Pool
}

// NewPGIAMServicePrincipalResolver builds a PostgreSQL-backed ServicePrincipalResolver.
func NewPGIAMServicePrincipalResolver(pool *pgxpool.Pool) *PGIAMServicePrincipalResolver {
	if pool == nil {
		return nil
	}
	return &PGIAMServicePrincipalResolver{Pool: pool}
}

func sensitivityRankStr(s string) int {
	switch strings.ToUpper(strings.TrimSpace(s)) {
	case "PUBLIC":
		return 0
	case "INTERNAL":
		return 1
	case "CONFIDENTIAL":
		return 2
	case "RESTRICTED":
		return 3
	default:
		return -1
	}
}

// ResolveActiveServicePrincipal resolves live groups, roles, clearance, markings, and attributes
// for an ACTIVE SERVICE principal in the caller's organization.
func (r *PGIAMServicePrincipalResolver) ResolveActiveServicePrincipal(ctx context.Context, principalID string) (*ServicePrincipalProfile, error) {
	if r == nil || r.Pool == nil {
		return nil, nil
	}
	pid := strings.TrimSpace(principalID)
	if pid == "" {
		return nil, nil
	}
	orgID := tenant.OrgFrom(ctx)
	var prof *ServicePrincipalProfile
	err := tenant.WithReadTx(ctx, r.Pool, func(tx pgx.Tx) error {
		var id, username, email, clearance, primaryGroupID string
		var attrsRaw []byte
		err := tx.QueryRow(ctx, `
SELECT id, username, email, clearance, COALESCE(primary_group_id, ''), attributes
FROM iam."user"
WHERE org_id = $1 AND kind = 'SERVICE' AND status = 'ACTIVE' AND (username = $2 OR id = $2)
LIMIT 1`, orgID, pid).Scan(&id, &username, &email, &clearance, &primaryGroupID, &attrsRaw)
		if err == pgx.ErrNoRows {
			return nil
		}
		if err != nil {
			return err
		}

		groupIDs := map[string]bool{}
		groupNames := map[string]bool{}
		effClearance := strings.ToUpper(strings.TrimSpace(clearance))
		grows, err := tx.Query(ctx, `
SELECT g.id, g.name, g.clearance
FROM iam."group" g
LEFT JOIN iam.user_group ug ON ug.group_id = g.id AND ug.user_id = $2
WHERE g.org_id = $1 AND (ug.user_id IS NOT NULL OR g.id = $3)`, orgID, id, primaryGroupID)
		if err != nil {
			return err
		}
		for grows.Next() {
			var gid, gname, gcl string
			if err := grows.Scan(&gid, &gname, &gcl); err != nil {
				grows.Close()
				return err
			}
			groupIDs[gid] = true
			groupNames[gname] = true
			if sensitivityRankStr(gcl) > sensitivityRankStr(effClearance) {
				effClearance = strings.ToUpper(strings.TrimSpace(gcl))
			}
		}
		grows.Close()
		if err := grows.Err(); err != nil {
			return err
		}
		if effClearance == "" {
			effClearance = "INTERNAL"
		}

		gIDList := make([]string, 0, len(groupIDs))
		for gid := range groupIDs {
			gIDList = append(gIDList, gid)
		}

		roleSet := map[string]bool{}
		rrows, err := tx.Query(ctx, `
SELECT DISTINCT r.name
FROM iam.role r
JOIN iam.role_assignment ra ON ra.role_id = r.id
WHERE r.org_id = $1
  AND ((ra.subject_type = 'user' AND ra.subject_id = $2)
    OR (ra.subject_type = 'group' AND ra.subject_id = ANY($3)))`, orgID, id, gIDList)
		if err != nil {
			return err
		}
		for rrows.Next() {
			var rname string
			if err := rrows.Scan(&rname); err != nil {
				rrows.Close()
				return err
			}
			roleSet[rname] = true
		}
		rrows.Close()
		if err := rrows.Err(); err != nil {
			return err
		}

		markingSet := map[string]bool{}
		mrows, err := tx.Query(ctx, `
SELECT DISTINCT m.category || ':' || m.name
FROM iam.marking m
JOIN iam.principal_marking pm ON pm.marking_id = m.id AND pm.org_id = m.org_id
WHERE m.org_id = $1
  AND ((pm.subject_type = 'user' AND pm.subject_id = $2)
    OR (pm.subject_type = 'group' AND pm.subject_id = ANY($3)))`, orgID, id, gIDList)
		if err != nil {
			return err
		}
		for mrows.Next() {
			var mk string
			if err := mrows.Scan(&mk); err != nil {
				mrows.Close()
				return err
			}
			markingSet[mk] = true
		}
		mrows.Close()
		if err := mrows.Err(); err != nil {
			return err
		}

		attrs := map[string]any{}
		if len(attrsRaw) > 0 {
			_ = json.Unmarshal(attrsRaw, &attrs)
		}
		dept, _ := attrs["department"].(string)

		prof = &ServicePrincipalProfile{
			ID:         id,
			Username:   username,
			OrgID:      orgID,
			Email:      email,
			Department: dept,
			Groups:     sortedMapKeys(groupNames),
			Roles:      sortedMapKeys(roleSet),
			Clearance:  effClearance,
			Markings:   authz.NormalizeMarkings(sortedMapKeys(markingSet)),
			Attributes: attrs,
		}
		return nil
	})
	return prof, err
}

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
	principal *ServicePrincipalProfile, pk, relation string, props map[string]any) (bool, error) {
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

func principalUserRefs(ctx context.Context, p *ServicePrincipalProfile) []string {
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
	principal *ServicePrincipalProfile, pk string, props map[string]any, markings []string) (evaluatedState, error) {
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

	// 4. Mandatory AND CBAC Markings (type-level + instance-level).
	reqMarkings := authz.UnionMarkings(ot.Markings, markings)
	if !authz.SatisfiesMarkings(principal.Markings, reqMarkings) {
		return evaluatedState{}, nil
	}

	// 5. Column-level security trimming (sensitivity + visibleToRelation + property markings) & Cipher masking iron rule.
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
	principal *ServicePrincipalProfile, tr RawObjectTransition) (*DeliveredEvent, error) {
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
