package automate

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/acme/ontology/internal/platform/apperr"
	"github.com/acme/ontology/internal/spec"
	"github.com/acme/ontology/internal/tenant"
)

// launcher runs automations and records what came of it, for every kind of trigger.
type launcher struct {
	store     *Store
	applier   Applier
	agents    *AgentTaskDispatcher
	functions FunctionInvoker
	dossiers  DossierDeliverer
	notifier  StepNotifier
	nowFn     func() time.Time
}

func (l launcher) now() time.Time {
	if l.nowFn != nil {
		return l.nowFn().UTC()
	}
	return time.Now().UTC()
}

// occasion is one reason to run an automation.
type occasion struct {
	cause       string // see RunOutcome.Cause
	firstRun    string // in a retry, key of the run that failed first
	trigger     string // see RunOutcome.Trigger
	triggerKind string
	objectType  string
	pk          string
	scopeSuffix string         // optional scope qualifier (e.g. geofence zoneKey) for OBJECT mute/digest windows
	vars        map[string]any // template variables
	causalDepth int            // of the change that led here
}

// key names the run for o.
func (o occasion) key() string {
	if o.cause != "" {
		return o.cause
	}
	return o.trigger
}

// verifyAutomationPurposeGrant checks that the automation's bound service principal
// (at.PrincipalID, defaulting to automate:<apiName>) holds an active unexpired iam.purpose_grant
// for at.Purpose in the active tenant organization and ontology.
func verifyAutomationPurposeGrant(ctx context.Context, pool *pgxpool.Pool, ontology string, at *spec.AutomationType) error {
	purpose := strings.TrimSpace(at.Purpose)
	if purpose == "" || pool == nil {
		return nil
	}
	orgID := tenant.OrgFrom(ctx)
	principalID := strings.TrimSpace(at.PrincipalID)
	if principalID == "" {
		principalID = "automate:" + at.APIName
	}
	var allowed bool
	err := tenant.WithReadTx(ctx, pool, func(tx pgx.Tx) error {
		return tx.QueryRow(ctx, `
SELECT EXISTS (
  SELECT 1
  FROM iam.purpose_grant pg
  JOIN iam.access_purpose ap ON ap.org_id = pg.org_id AND ap.code = pg.purpose_code
  LEFT JOIN iam."user" u ON u.org_id = pg.org_id AND (u.id = $3 OR u.username = $3)
  WHERE pg.org_id = $1
    AND pg.purpose_code = $2
    AND ap.status = 'ACTIVE'
    AND (cardinality(ap.allowed_ontologies) = 0 OR $4 = '' OR $4 = ANY(ap.allowed_ontologies))
    AND (pg.expires_at IS NULL OR pg.expires_at > now())
    AND (
      (pg.subject_type = 'user' AND (pg.subject_id = $3 OR (u.id IS NOT NULL AND pg.subject_id = u.id)))
      OR (pg.subject_type = 'group' AND u.id IS NOT NULL AND EXISTS (
        SELECT 1 FROM iam.user_group ug WHERE ug.user_id = u.id AND ug.group_id = pg.subject_id
          AND (ug.expires_at IS NULL OR ug.expires_at > now())
      ))
    )
)`, orgID, purpose, principalID, ontology).Scan(&allowed)
	})
	if err != nil {
		return err
	}
	if !allowed {
		return apperr.New(403, "PURPOSE_REQUIRED",
			"automation %q service principal %q lacks an active purpose_grant for compliance purpose %q",
			at.APIName, principalID, purpose)
	}
	return nil
}

// launch runs at for o. A failed action becomes a dead letter that an administrator can replay. launch returns an
// error only when the outcome is open because the platform itself is not available: the caller has to come back
// with the same occasion, and what was done by then is not repeated.
func (l launcher) launch(ctx context.Context, ont *spec.CompiledOntology, at *spec.AutomationType, o occasion) error {
	if o.cause != "" && l.store != nil && l.store.Pool != nil {
		if done, err := l.store.hasRun(ctx, ont.APIName, at.APIName, o.cause); err != nil || done {
			return err
		}
	}
	started := l.now()
	scopeKey := automationScopeKey(at, o.pk)
	if o.scopeSuffix != "" && scopeKey != "__automation__" {
		scopeKey += ":" + o.scopeSuffix
	}
	if at.MuteWindowSeconds > 0 && l.store != nil && l.store.Pool != nil {
		muted, suppressed, merr := CheckAndRecordMuteWindow(ctx, l.store.Pool, ont.APIName, at, scopeKey, o.cause, started)
		if merr != nil {
			if unavailable(merr) {
				return fmt.Errorf("automation %s mute window: %w", at.APIName, merr)
			}
			return merr
		}
		if muted {
			return l.skip(ctx, ont, at, o, fmt.Sprintf("suppressed by muteWindowSeconds=%d (scope=%s, suppressed=%d)", at.MuteWindowSeconds, scopeKey, suppressed))
		}
	}
	if at.DigestWindowSeconds > 0 && l.store != nil && l.store.Pool != nil {
		bucketID, derr := EnqueueDigestItem(ctx, l.store.Pool, ont.APIName, at, scopeKey, DigestBucketItem{
			Trigger:    o.trigger,
			ObjectType: o.objectType,
			PK:         o.pk,
			Cause:      o.cause,
			RecordedAt: started,
		}, started)
		if derr != nil {
			if unavailable(derr) {
				return fmt.Errorf("automation %s digest window: %w", at.APIName, derr)
			}
			return derr
		}
		out := RunOutcome{Ontology: ont.APIName, Automation: at.APIName, Trigger: o.trigger, Cause: o.cause, Status: "COMMITTED"}
		history := &RunHistoryEntry{
			Ontology: ont.APIName, AutomationName: at.APIName, TriggerKind: o.triggerKind, Status: "SUCCEEDED",
			ObjectType: o.objectType, PK: o.pk, ActionType: "digest",
			Summary:     fmt.Sprintf("queued in digest bucket %s (window=%ds)", bucketID, at.DigestWindowSeconds),
			CausalDepth: o.causalDepth, DurationMs: int(time.Since(started).Milliseconds()),
		}
		return l.store.recordOutcome(ctx, out, history, nil)
	}

	out := RunOutcome{Ontology: ont.APIName, Automation: at.APIName, Trigger: o.trigger, Cause: o.cause}
	actionType := at.Action.Type
	summary := o.trigger
	var dead *DeadLetterEntry
	if strings.TrimSpace(at.Purpose) != "" && l.store != nil && l.store.Pool != nil {
		if perr := verifyAutomationPurposeGrant(ctx, l.store.Pool, ont.APIName, at); perr != nil {
			if unavailable(perr) {
				return fmt.Errorf("automation %s purpose grant check: %w", at.APIName, perr)
			}
			out.Status, out.Error = "FAILED", perr.Error()
			history := &RunHistoryEntry{
				Ontology: ont.APIName, AutomationName: at.APIName, TriggerKind: o.triggerKind, Status: "FAILED",
				ObjectType: o.objectType, PK: o.pk, ActionType: actionType, Summary: summary,
				ErrorMessage: out.Error, CausalDepth: o.causalDepth, DurationMs: int(time.Since(started).Milliseconds()),
			}
			return l.store.recordOutcome(ctx, out, history, nil)
		}
	}
	if len(at.Effects) > 0 {
		pipeRes := l.executeEffectsPipeline(ctx, ont, at, o, 0, nil)
		if pipeRes.err != nil && (ctx.Err() != nil || unavailable(pipeRes.err)) {
			return fmt.Errorf("automation %s: %w", at.APIName, pipeRes.err)
		}
		actionType = pipeRes.actionType
		out.Status = pipeRes.status
		out.ActionRID = pipeRes.actionRID
		out.ApprovalID = pipeRes.approvalID
		out.Error = pipeRes.errMsg
		if len(pipeRes.warnings) > 0 {
			summary = fmt.Sprintf("%s; warnings: %d", summary, len(pipeRes.warnings))
		}
		if out.Status == "FAILED" {
			classifyErr := pipeRes.err
			if classifyErr == nil && out.Error != "" {
				classifyErr = errors.New(out.Error)
			}
			retryable, errCode := classifyActionError(classifyErr)
			pol := at.RetryPolicy.Effective()
			dead = &DeadLetterEntry{
				Ontology: ont.APIName, AutomationName: at.APIName, TriggerKind: o.triggerKind,
				ObjectType: o.objectType, PK: o.pk, ActionType: actionType, RenderedParams: pipeRes.renderedParams,
				ErrorMessage: out.Error, Attempts: 1, MaxAttempts: pol.MaxAttempts,
				Status: "PENDING", LastErrorCode: errCode, Retryable: retryable,
				FailedStepIndex: pipeRes.failedStepIndex, StepOutputs: pipeRes.stepOutputs, OccasionVars: o.vars,
				RunKey: o.key(),
			}
			if retryable && pol.MaxAttempts > 1 {
				nextAt := l.now().Add(nextRetryDelay(pol, 1))
				dead.Status = "RETRYING"
				dead.NextRetryAt = &nextAt
			}
		}
	} else if at.Effect != nil && at.Effect.AgentTask != nil {
		actionType = "effect.agentTask"
		res, err := l.agents.Dispatch(ctx, ont.APIName, at, o.triggerKind, o.objectType, o.pk, o.vars)
		switch {
		case err != nil && (ctx.Err() != nil || unavailable(err)):
			return fmt.Errorf("automation %s: %w", at.APIName, err)
		case err != nil:
			out.Status, out.Error = "FAILED", err.Error()
		case res.Status == "FAILED":
			out.Status, out.Error = "FAILED", res.ErrorMsg
		default:
			out.Status = "COMMITTED"
		}
	} else {
		params, err := renderParams(at.Action.Parameters, o.vars)
		if err != nil {
			return l.skip(ctx, ont, at, o, err.Error())
		}
		bindPolymorphicActionParams(ont, at, o.objectType, o.pk, params)
		key := ""
		if o.cause != "" {
			key = "automate:" + ont.APIName + ":" + o.cause
		}
		res, err := invoke(ctx, l.applier, at, params, o.causalDepth+1, key)
		var ae *apperr.Error
		switch {
		case err != nil && (ctx.Err() != nil || unavailable(err)):
			return fmt.Errorf("automation %s: %w", at.APIName, err)
		case errors.As(err, &ae) && ae.Code == "IDEMPOTENCY_KEY_REUSED":
			// The object changed between two attempts, and the first one did run.
			return l.skip(ctx, ont, at, o, "an earlier attempt at this run already invoked the action")
		}
		done := outcomeOf(at, o.trigger, res, err)
		out.ActionRID, out.ApprovalID, out.Status, out.Error = done.ActionRID, done.ApprovalID, done.Status, done.Error
		if out.Status == "FAILED" {
			classifyErr := err
			if classifyErr == nil && out.Error != "" {
				classifyErr = errors.New(out.Error)
			}
			retryable, errCode := classifyActionError(classifyErr)
			pol := at.RetryPolicy.Effective()
			dead = &DeadLetterEntry{
				Ontology: ont.APIName, AutomationName: at.APIName, TriggerKind: o.triggerKind,
				ObjectType: o.objectType, PK: o.pk, ActionType: actionType, RenderedParams: params,
				ErrorMessage: out.Error, Attempts: 1, MaxAttempts: pol.MaxAttempts,
				Status: "PENDING", LastErrorCode: errCode, Retryable: retryable,
			}
			if retryable && pol.MaxAttempts > 1 {
				nextAt := l.now().Add(nextRetryDelay(pol, 1))
				dead.Status = "RETRYING"
				dead.NextRetryAt = &nextAt
			}
		}
	}
	history := &RunHistoryEntry{
		Ontology: ont.APIName, AutomationName: at.APIName, TriggerKind: o.triggerKind, Status: "SUCCEEDED",
		ObjectType: o.objectType, PK: o.pk, ActionType: actionType, ActionRID: out.ActionRID, Summary: summary,
		ErrorMessage: out.Error, CausalDepth: o.causalDepth, DurationMs: int(time.Since(started).Milliseconds()),
	}
	switch out.Status {
	case "FAILED":
		history.Status = "FAILED"
	case "PENDING_APPROVAL":
		history.Status = "PENDING_APPROVAL"
		history.Summary += "; approval request " + out.ApprovalID
	}
	return l.store.recordOutcome(ctx, out, history, dead)
}

// skip records that at did not run for o.
func (l launcher) skip(ctx context.Context, ont *spec.CompiledOntology, at *spec.AutomationType, o occasion, reason string) error {
	return l.store.recordOutcome(ctx, RunOutcome{
		Ontology: ont.APIName, Automation: at.APIName, Trigger: o.trigger, Cause: o.cause, Status: "SKIPPED", Error: reason,
	}, nil, nil)
}

// unavailable reports whether err means that the platform could not decide, as opposed to an answer that another
// attempt would only repeat.
func unavailable(err error) bool {
	var ae *apperr.Error
	if errors.As(err, &ae) {
		return ae.Code == "AUTHZ_UNAVAILABLE" || ae.Code == "ONTOLOGY_UNAVAILABLE"
	}
	var pe *pgconn.PgError
	if errors.As(err, &pe) {
		switch pe.Code[:2] {
		case "08", "40", "53", "57": // connection, serialization or deadlock, resources, operator intervention
			return true
		}
		return pe.Code == "55P03" || pe.Code == "25006" // lock not available, standby after a failover
	}
	var ce *pgconn.ConnectError
	if errors.As(err, &ce) || errors.Is(err, io.ErrUnexpectedEOF) || pgconn.SafeToRetry(err) {
		return true
	}
	var ne *net.OpError
	return errors.As(err, &ne) && ne.Op == "dial" // nothing was sent
}
