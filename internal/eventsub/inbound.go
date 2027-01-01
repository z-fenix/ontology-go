package eventsub

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"regexp"
	"slices"
	"sort"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/acme/ontology/internal/audit"
	"github.com/acme/ontology/internal/objstore"
	"github.com/acme/ontology/internal/platform/apperr"
	"github.com/acme/ontology/internal/serviceprincipal"
	"github.com/acme/ontology/internal/spec"
	"github.com/acme/ontology/internal/tenant"
)

var validConsumerGroupRe = regexp.MustCompile(`^[a-zA-Z0-9._-]{1,64}$`)

// ConsumerCursor mirrors one row in eventsub.consumer_cursor.
type ConsumerCursor struct {
	OrgID            string    `json:"orgId"`
	Ontology         string    `json:"ontology"`
	SubscriptionName string    `json:"subscriptionName"`
	ConsumerGroup    string    `json:"consumerGroup"`
	LastOutboxID     int64     `json:"lastOutboxId"`
	AckedBy          string    `json:"ackedBy,omitempty"`
	DeliveredCount   int64     `json:"deliveredCount"`
	UpdatedAt        time.Time `json:"updatedAt"`
}

// CloudEventEnvelope is a CNCF CloudEvents 1.0 JSON envelope emitted by inbound /stream and /pull endpoints.
type CloudEventEnvelope struct {
	SpecVersion     string         `json:"specversion"`
	ID              string         `json:"id"`
	Source          string         `json:"source"`
	Type            string         `json:"type"`
	Subject         string         `json:"subject"`
	Time            string         `json:"time"`
	DataContentType string         `json:"datacontenttype"`
	OutboxID        int64          `json:"outboxId"`
	EventType       string         `json:"eventType"`
	Data            map[string]any `json:"data"`
}

// PullRequest configures one cursor-based inbound event batch pull.
type PullRequest struct {
	ConsumerGroup string `json:"consumerGroup,omitempty"`
	AfterOutboxID *int64 `json:"afterOutboxId,omitempty"`
	Limit         int    `json:"limit,omitempty"`
}

// PullResponse returns a security-trimmed batch of CloudEvents 1.0 envelopes and cursor metadata.
type PullResponse struct {
	Ontology      string               `json:"ontology"`
	Subscription  string               `json:"subscription"`
	ConsumerGroup string               `json:"consumerGroup"`
	StartCursor   int64                `json:"startCursor"`
	NextCursor    int64                `json:"nextCursor"`
	AckedCursor   int64                `json:"ackedCursor"`
	HasMore       bool                 `json:"hasMore"`
	Events        []CloudEventEnvelope `json:"events"`
}

// NormalizeConsumerGroup validates and normalizes a consumer group name (defaults to "default").
func NormalizeConsumerGroup(raw string) (string, error) {
	cg := strings.TrimSpace(raw)
	if cg == "" {
		return "default", nil
	}
	if !validConsumerGroupRe.MatchString(cg) {
		return "", apperr.BadRequest("INVALID_CONSUMER_GROUP", "consumerGroup %q must match ^[a-zA-Z0-9._-]{1,64}$", cg)
	}
	return cg, nil
}

// EvaluateDual applies dual zero-trust security trimming for inbound EventSubscription streams:
// every transition is evaluated independently under BOTH the subscription's declared SERVICE principal
// AND the live HTTP caller, and only the strict intersection of visibility, properties, and masking is emitted.
func (ev *Evaluator) EvaluateDual(ctx context.Context, ont *spec.CompiledOntology, sub *spec.EventSubscription,
	subPrincipal, callerPrincipal *serviceprincipal.Profile, callerPurposes []string, tr RawObjectTransition) (*DeliveredEvent, error) {
	if ont == nil || sub == nil || !sub.Enabled || subPrincipal == nil || callerPrincipal == nil {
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

	// 1. Evaluate subscription's service principal state.
	subBefore, err := ev.evalState(ctx, ont, ot, sub, parsedFilter, filterFields, subPrincipal, tr.PK, tr.Before, tr.BeforeMarkings)
	if err != nil {
		return nil, err
	}
	subAfter, err := ev.evalState(ctx, ont, ot, sub, parsedFilter, filterFields, subPrincipal, tr.PK, tr.After, tr.AfterMarkings)
	if err != nil {
		return nil, err
	}

	// 2. Evaluate HTTP caller state using caller's active PBAC purposes (without relaxing sub.Purpose requirements).
	callerCopy := *callerPrincipal
	if len(callerPurposes) > 0 {
		callerCopy.Purposes = append([]string(nil), callerPurposes...)
	}
	callerSub := *sub
	if callerSub.Purpose == "" && len(callerPurposes) > 0 {
		callerSub.Purpose = callerPurposes[0]
	}
	callerBefore, err := ev.evalState(ctx, ont, ot, &callerSub, parsedFilter, filterFields, &callerCopy, tr.PK, tr.Before, tr.BeforeMarkings)
	if err != nil {
		return nil, err
	}
	callerAfter, err := ev.evalState(ctx, ont, ot, &callerSub, parsedFilter, filterFields, &callerCopy, tr.PK, tr.After, tr.AfterMarkings)
	if err != nil {
		return nil, err
	}

	// Intersect before/after visibility and property trimming so neither principal can escalate the other.
	beforeVis := subBefore.matched && callerBefore.matched
	afterVis := subAfter.matched && callerAfter.matched

	beforeTrim, _ := intersectEvaluatedProps(subBefore, callerBefore)
	afterTrim, afterRedacted := intersectEvaluatedProps(subAfter, callerAfter)

	occurredAt := tr.OccurredAt
	if occurredAt.IsZero() {
		occurredAt = time.Now().UTC()
	}
	deliveryID := fmt.Sprintf("%s:%s:%d", ont.APIName, sub.APIName, tr.OutboxID)

	switch {
	case !beforeVis && afterVis:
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
			Properties:    afterTrim,
			Redacted:      afterRedacted,
			ChangedFields: sortedAnyKeys(afterTrim),
		}, nil

	case beforeVis && afterVis:
		if !slices.Contains(sub.Events, spec.EventSubModified) {
			return nil, nil
		}
		changed := visibleChangedFields(beforeTrim, afterTrim)
		if len(changed) == 0 {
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
			Properties:    afterTrim,
			Redacted:      afterRedacted,
			ChangedFields: changed,
		}, nil

	case beforeVis && !afterVis:
		if !slices.Contains(sub.Events, spec.EventSubRemoved) {
			return nil, nil
		}
		// Zero post-change leakage: REMOVED omits properties, redacted fields, and changedFields.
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
		return nil, nil
	}
}

func intersectEvaluatedProps(a, b evaluatedState) (map[string]any, []string) {
	if !a.matched || !b.matched {
		return nil, nil
	}
	red := map[string]bool{}
	for _, r := range a.redacted {
		red[r] = true
	}
	for _, r := range b.redacted {
		red[r] = true
	}
	out := make(map[string]any, len(a.trimmed))
	for k, va := range a.trimmed {
		if red[k] {
			continue
		}
		vb, ok := b.trimmed[k]
		if !ok {
			red[k] = true
			continue
		}
		// If one principal received a masked value (nil or masked string), keep the stricter masked value.
		if vb == nil || va == nil {
			out[k] = nil
		} else if !jsonValuesEqual(va, vb) {
			// Prefer the value with masking tokens (e.g. *** or sha256:) when one principal is masked.
			sa, sb := fmt.Sprint(va), fmt.Sprint(vb)
			if strings.Contains(sb, "*") || strings.HasPrefix(sb, "sha256:") {
				out[k] = vb
			} else if strings.Contains(sa, "*") || strings.HasPrefix(sa, "sha256:") {
				out[k] = va
			} else {
				out[k] = vb
			}
		} else {
			out[k] = va
		}
	}
	redList := sortedMapKeys(red)
	sort.Strings(redList)
	return out, redList
}

// ToCloudEventEnvelope converts a DeliveredEvent into a typed CloudEvents 1.0 envelope.
func ToCloudEventEnvelope(ev DeliveredEvent) CloudEventEnvelope {
	raw, _ := FormatCloudEvent10(ev)
	data, _ := raw["data"].(map[string]any)
	return CloudEventEnvelope{
		SpecVersion:     fmt.Sprint(raw["specversion"]),
		ID:              fmt.Sprint(raw["id"]),
		Source:          fmt.Sprint(raw["source"]),
		Type:            fmt.Sprint(raw["type"]),
		Subject:         fmt.Sprint(raw["subject"]),
		Time:            fmt.Sprint(raw["time"]),
		DataContentType: fmt.Sprint(raw["datacontenttype"]),
		OutboxID:        ev.OutboxID,
		EventType:       ev.EventType,
		Data:            data,
	}
}

// GetConsumerCursor reads the persisted cursor for (org, ontology, subscriptionName, consumerGroup).
func GetConsumerCursor(ctx context.Context, pool *pgxpool.Pool, ontology, subscriptionName, consumerGroup string) (ConsumerCursor, error) {
	orgID := tenant.OrgFrom(ctx)
	cur := ConsumerCursor{
		OrgID:            orgID,
		Ontology:         ontology,
		SubscriptionName: subscriptionName,
		ConsumerGroup:    consumerGroup,
	}
	if pool == nil {
		return cur, nil
	}
	err := tenant.WithReadTx(ctx, pool, func(tx pgx.Tx) error {
		err := tx.QueryRow(ctx, `
SELECT org_id, ontology, subscription_name, consumer_group, last_outbox_id, acked_by, delivered_count, updated_at
FROM eventsub.consumer_cursor
WHERE org_id = $1 AND ontology = $2 AND subscription_name = $3 AND consumer_group = $4`,
			orgID, ontology, subscriptionName, consumerGroup).Scan(
			&cur.OrgID, &cur.Ontology, &cur.SubscriptionName, &cur.ConsumerGroup,
			&cur.LastOutboxID, &cur.AckedBy, &cur.DeliveredCount, &cur.UpdatedAt,
		)
		if errors.Is(err, pgx.ErrNoRows) {
			return nil
		}
		return err
	})
	return cur, err
}

// AckConsumerCursor monotonically advances the persisted cursor in eventsub.consumer_cursor using GREATEST().
func AckConsumerCursor(ctx context.Context, pool *pgxpool.Pool, ontology, subscriptionName, consumerGroup string,
	lastOutboxID, deliveredDelta int64, actor string) (ConsumerCursor, error) {
	if lastOutboxID < 0 {
		return ConsumerCursor{}, apperr.BadRequest("INVALID_CURSOR", "lastOutboxId must be >= 0")
	}
	if deliveredDelta < 0 {
		deliveredDelta = 0
	}
	cg, err := NormalizeConsumerGroup(consumerGroup)
	if err != nil {
		return ConsumerCursor{}, err
	}
	orgID := tenant.OrgFrom(ctx)
	var cur ConsumerCursor
	err = tenant.WithTx(ctx, pool, func(tx pgx.Tx) error {
		return tx.QueryRow(ctx, `
INSERT INTO eventsub.consumer_cursor (
  org_id, ontology, subscription_name, consumer_group, last_outbox_id, acked_by, delivered_count, updated_at
) VALUES ($1, $2, $3, $4, $5, $6, $7, now())
ON CONFLICT (org_id, ontology, subscription_name, consumer_group) DO UPDATE SET
  last_outbox_id  = GREATEST(eventsub.consumer_cursor.last_outbox_id, EXCLUDED.last_outbox_id),
  acked_by        = EXCLUDED.acked_by,
  delivered_count = eventsub.consumer_cursor.delivered_count + EXCLUDED.delivered_count,
  updated_at      = now()
RETURNING org_id, ontology, subscription_name, consumer_group, last_outbox_id, acked_by, delivered_count, updated_at`,
			orgID, ontology, subscriptionName, cg, lastOutboxID, actor, deliveredDelta).Scan(
			&cur.OrgID, &cur.Ontology, &cur.SubscriptionName, &cur.ConsumerGroup,
			&cur.LastOutboxID, &cur.AckedBy, &cur.DeliveredCount, &cur.UpdatedAt,
		)
	})
	return cur, err
}

// PullBatch reads and dual-security-trims a batch of CloudEvents 1.0 envelopes from edits.outbox,
// writing a fail-closed EVENT_STREAM_READ audit entry before returning any event.
func PullBatch(ctx context.Context, pool *pgxpool.Pool, principals serviceprincipal.Resolver,
	evaluator Evaluator, readAudit audit.ReadAuditStore,
	ont *spec.CompiledOntology, sub *spec.EventSubscription,
	callerProfile *serviceprincipal.Profile, callerPurposes []string,
	req PullRequest) (*PullResponse, error) {
	if pool == nil {
		return nil, apperr.New(http.StatusServiceUnavailable, "EVENT_STREAM_UNAVAILABLE", "database pool is not configured")
	}
	if ont == nil || sub == nil {
		return nil, apperr.New(http.StatusNotFound, "SUBSCRIPTION_NOT_FOUND", "event subscription not found")
	}
	if !sub.Enabled {
		return nil, apperr.New(http.StatusConflict, "SUBSCRIPTION_DISABLED", "event subscription %q is disabled", sub.APIName)
	}
	ot := ont.ObjectTypes[sub.ObjectType]
	if ot == nil {
		return nil, apperr.New(http.StatusNotFound, "OBJECT_TYPE_NOT_FOUND", "objectType %q not found", sub.ObjectType)
	}
	cg, err := NormalizeConsumerGroup(req.ConsumerGroup)
	if err != nil {
		return nil, err
	}
	limit := req.Limit
	if limit <= 0 {
		limit = 100
	}
	if limit > 500 {
		limit = 500
	}

	// Strictly enforce live active SERVICE principal + active ontology grant on every pull.
	if principals == nil {
		principals = serviceprincipal.NewPGResolver(pool)
	}
	subPrincipal, err := principals.ResolveGranted(ctx, ont.APIName, sub.PrincipalID)
	if err != nil {
		if errors.Is(err, serviceprincipal.ErrNotActive) {
			return nil, apperr.New(http.StatusForbidden, "PRINCIPAL_INACTIVE", "subscription service principal %q is inactive", sub.PrincipalID)
		}
		if errors.Is(err, serviceprincipal.ErrNotGranted) {
			return nil, apperr.New(http.StatusForbidden, "SERVICE_PRINCIPAL_NOT_GRANTED", "subscription service principal %q is not granted to ontology %q", sub.PrincipalID, ont.APIName)
		}
		return nil, err
	}

	storedCur, err := GetConsumerCursor(ctx, pool, ont.APIName, sub.APIName, cg)
	if err != nil {
		return nil, err
	}
	startCursor := storedCur.LastOutboxID
	if req.AfterOutboxID != nil && *req.AfterOutboxID >= 0 {
		startCursor = *req.AfterOutboxID
	}

	eng := &Engine{Pool: pool, Evaluator: evaluator}
	orgID := tenant.OrgFrom(ctx)
	apiNames := ot.AllAPINames()
	maxScan := limit * 5
	if maxScan < 500 {
		maxScan = 500
	}

	nextCursor := startCursor
	scanned := 0
	hasMore := false
	events := make([]CloudEventEnvelope, 0)
	samplePKs := make([]string, 0, 10)
	redactedSet := map[string]bool{}

	for len(events) < limit && scanned < maxScan {
		batchLimit := maxScan - scanned
		if batchLimit > 250 {
			batchLimit = 250
		}
		rows, err := eng.readOutboxBatch(ctx, orgID, ont.APIName, apiNames, nextCursor, batchLimit)
		if err != nil {
			return nil, err
		}
		if len(rows) == 0 {
			break
		}
		for i, row := range rows {
			scanned++
			if row.payload.Op != objstore.OpCreate && row.payload.Op != objstore.OpModify && row.payload.Op != objstore.OpDelete {
				nextCursor = row.id
				continue
			}
			tr, err := eng.hydrateTransition(ctx, ont, ot, row)
			if err != nil {
				return nil, err
			}
			ev, err := evaluator.EvaluateDual(ctx, ont, sub, subPrincipal, callerProfile, callerPurposes, tr)
			if err != nil {
				return nil, err
			}
			nextCursor = row.id
			if ev == nil {
				continue
			}
			events = append(events, ToCloudEventEnvelope(*ev))
			if len(samplePKs) < 10 {
				samplePKs = append(samplePKs, ev.PK)
			}
			for _, rf := range ev.Redacted {
				redactedSet[rf] = true
			}
			if len(events) >= limit {
				if i < len(rows)-1 || len(rows) == batchLimit {
					hasMore = true
				}
				break
			}
		}
		if len(rows) < batchLimit {
			break
		}
		if scanned >= maxScan {
			hasMore = true
		}
	}

	// Fail-closed audit log BEFORE returning any events to the caller.
	if len(events) > 0 {
		if readAudit == nil {
			return nil, apperr.New(http.StatusServiceUnavailable, "READ_AUDIT_UNAVAILABLE", "fail-closed read audit store is required for event stream delivery")
		}
		purposeID := sub.Purpose
		if len(callerPurposes) > 0 && purposeID == "" {
			purposeID = callerPurposes[0]
		}
		if _, err := readAudit.RecordRead(ctx, audit.ReadAuditEvent{
			OrgID:          orgID,
			Ontology:       ont.APIName,
			Channel:        "event_stream",
			Operation:      "EVENT_STREAM_READ",
			Actor:          callerProfile.Username,
			ActorRoles:     callerProfile.Roles,
			ObjectType:     ot.APIName,
			ReturnedCount:  len(events),
			SamplePKs:      samplePKs,
			RedactedFields: sortedMapKeys(redactedSet),
			PurposeID:      purposeID,
			Outcome:        "ALLOWED",
			Metadata: map[string]any{
				"subscription":  sub.APIName,
				"consumerGroup": cg,
				"startCursor":   startCursor,
				"nextCursor":    nextCursor,
			},
		}); err != nil {
			return nil, apperr.New(http.StatusServiceUnavailable, "READ_AUDIT_FAILED", "failed to record fail-closed EVENT_STREAM_READ audit: %v", err)
		}
	}

	return &PullResponse{
		Ontology:      ont.APIName,
		Subscription:  sub.APIName,
		ConsumerGroup: cg,
		StartCursor:   startCursor,
		NextCursor:    nextCursor,
		AckedCursor:   storedCur.LastOutboxID,
		HasMore:       hasMore,
		Events:        events,
	}, nil
}
