// Package action implements the Action Service engine (Spec §7).
package action

import (
	"context"
	"errors"
	"strings"
	"time"

	"github.com/acme/ontology/internal/auth"
	"github.com/acme/ontology/internal/authz"
	"github.com/acme/ontology/internal/objstore"
	"github.com/acme/ontology/internal/spec"
)

// ActorKind distinguishes humans, agents and services.
type ActorKind string

const (
	ActorUser    ActorKind = "USER"
	ActorAgent   ActorKind = "AGENT"
	ActorService ActorKind = "SERVICE"
)

// AutomationActor is the identity with which an automation runs its action.
func AutomationActor(name string) Actor {
	return Actor{ID: auth.AutomationIDPrefix + name, Kind: ActorService}
}

func isAutomation(a Actor) bool {
	return a.Kind == ActorService && strings.HasPrefix(a.ID, auth.AutomationIDPrefix)
}

// Actor is the authenticated caller.
type Actor struct {
	ID                 string
	OrgID              string
	Kind               ActorKind
	OnBehalfOf         string // required for agents (the user the agent acts for)
	Groups             []string
	Roles              []string
	Clearance          string              // live sensitivity clearance from IAM RuntimePolicy / JWT claim
	Markings           []string            // live multi-dimensional CBAC Markings held by the caller
	DeclassifyMarkings []string            // explicit per-marking DECLASSIFY grants held by the caller
	Justification      string              // request audit justification (X-Onto-Justification / X-Justification)
	Purpose            string              // primary active verified PBAC compliance purpose
	AuthorizedPurposes []string            // all verified active PBAC compliance purposes
	PurposeOntologies  map[string][]string // optional per-purpose allowed ontology scope
	RequestedPurpose   string              // raw requested X-Onto-Purpose / JWT claim for diagnostics
	EmergencySessionID string              // active Break-Glass emergency session ID, if any
	Email              string              // ABAC claim for Restricted Views
	Department         string              // ABAC claim for Restricted Views
	Attributes         map[string]any      // ABAC attributes for Restricted Views
	RawAuthHeader      string              `json:"-"` // verified Authorization header forwarded to remote OSDK callbacks; never stored
}

// AuthorizedPurposesForOntology returns the actor's verified active PBAC purposes permitted for ontology.
func (a Actor) AuthorizedPurposesForOntology(ontology string) []string {
	list := a.AuthorizedPurposes
	if len(list) == 0 && strings.TrimSpace(a.Purpose) != "" {
		list = []string{strings.TrimSpace(a.Purpose)}
	}
	if len(list) == 0 {
		return nil
	}
	if len(a.PurposeOntologies) == 0 || ontology == "" {
		return authz.NormalizePurposes(list)
	}
	out := make([]string, 0, len(list))
	for _, code := range authz.NormalizePurposes(list) {
		allowed := a.PurposeOntologies[code]
		if len(allowed) == 0 {
			out = append(out, code)
			continue
		}
		for _, o := range allowed {
			if o == ontology {
				out = append(out, code)
				break
			}
		}
	}
	return out
}

// ActorContext converts Actor into the ABAC attribute context used by Restricted Views.
func (a Actor) ActorContext() authz.ActorContext {
	id := a.ID
	if a.OnBehalfOf != "" {
		id = a.OnBehalfOf
	}
	return authz.ActorContext{
		ID:         id,
		OrgID:      a.OrgID,
		Email:      a.Email,
		Department: a.Department,
		Groups:     a.Groups,
		Roles:      a.Roles,
		Attributes: a.Attributes,
	}
}

// Mode selects apply vs validate-only.
type Mode int

const (
	ModeApply Mode = iota
	ModeValidate
)

// ApplyRequest is one action invocation.
type ApplyRequest struct {
	ActionType               string
	StepID                   string
	Parameters               map[string]any
	OntologyVersion          *int64
	IdempotencyKey           string
	ScenarioID               string
	Actor                    Actor
	Mode                     Mode
	CausalDepth              int
	BypassApproval           bool
	ExpectedBaselineVersions map[string]int64
	ScheduledAt              *time.Time
	ReturnEdits              bool
	SimulatedWebhookResponse map[string]any
}

// CriterionResult is the outcome of one submission criterion.
type CriterionResult struct {
	Index           int               `json:"index"`
	Passed          bool              `json:"passed"`
	Message         string            `json:"message,omitempty"`
	ParameterErrors map[string]string `json:"parameterErrors,omitempty"`
}

// Validation summarizes criteria evaluation.
type Validation struct {
	Result          string            `json:"result"` // VALID | INVALID
	Criteria        []CriterionResult `json:"criteria"`
	ParameterErrors map[string]string `json:"parameterErrors,omitempty"`
}

// RefJSON is an object reference in API responses.
type RefJSON struct {
	Type string `json:"type"`
	PK   string `json:"pk"`
}

// LinkJSON is a link edit in API responses.
type LinkJSON struct {
	Op         string         `json:"op"`
	LinkType   string         `json:"linkType"`
	From       RefJSON        `json:"from"`
	To         RefJSON        `json:"to"`
	Properties map[string]any `json:"properties,omitempty"`
}

// EditSummary lists what an action changed.
type EditSummary struct {
	Created      []RefJSON  `json:"created"`
	Modified     []RefJSON  `json:"modified"`
	Deleted      []RefJSON  `json:"deleted"`
	Links        []LinkJSON `json:"links"`
	SkippedRules []string   `json:"skippedRules,omitempty"`
}

// ApplyResult is returned to clients and stored in action_run.result.
type ApplyResult struct {
	ActionRID         string            `json:"actionRid,omitempty"`
	BatchID           string            `json:"batchId,omitempty"`
	ApprovalID        string            `json:"approvalId,omitempty"`
	ApprovalRID       string            `json:"approvalRid,omitempty"`
	CurrentStage      int               `json:"currentStage,omitempty"`
	ScenarioID        string            `json:"scenarioId,omitempty"`
	ScheduledActionID string            `json:"scheduledActionId,omitempty"`
	ScheduledAt       *time.Time        `json:"scheduledAt,omitempty"`
	Status            string            `json:"status"`
	OntologyVersion   int64             `json:"ontologyVersion"`
	Validation        Validation        `json:"validation"`
	Edits             EditSummary       `json:"edits"`
	PromotedCodes     map[string]string `json:"promotedCodes,omitempty"`
	ConsistencyToken  string            `json:"consistencyToken,omitempty"`
	SimulatedWebhook  bool              `json:"simulatedWebhook,omitempty"`
	CreatedObjects    []ReturnedObject  `json:"createdObjects,omitempty"`
	ModifiedObjects   []ReturnedObject  `json:"modifiedObjects,omitempty"`
	DeletedKeys       []RefJSON         `json:"deletedKeys,omitempty"`
	HiddenEditCount   int               `json:"hiddenEditCount,omitempty"`
}

// Run status values (Spec §7.2).
const (
	StatusValid           = "VALID"
	StatusScheduled       = "SCHEDULED"
	StatusCommitted       = "COMMITTED"
	StatusScenarioApplied = "SCENARIO_APPLIED"
	StatusUndone          = "UNDONE"
)

// OntologySource resolves compiled ontologies (satisfied by *omsclient.Cache).
type OntologySource interface {
	Active(ctx context.Context) (*spec.CompiledOntology, error)
	Get(ctx context.Context, version int64) (*spec.CompiledOntology, error)
}

// ObjectLoader reads objects (satisfied by *objstore.Store).
type ObjectLoader interface {
	GetMany(ctx context.Context, ont *spec.CompiledOntology, refs []objstore.ObjectRef) (map[objstore.ObjectRef]*objstore.Object, error)
	Find(ctx context.Context, ont *spec.CompiledOntology, typ string, f objstore.Filter, page objstore.Page) ([]*objstore.Object, string, error)
}

// ScenarioMergeLedgerStep carries metadata for one MDM merge pair staged inside a CoW Scenario
// so CommitScenario can atomically record edits.object_merge_ledger and mark candidates MERGED.
type ScenarioMergeLedgerStep struct {
	ObjectType       string
	TargetPK         string
	SourcePKs        []string
	Reason           string
	FieldResolutions map[string]any
}

// CommitInput is everything the committer writes in one transaction.
type CommitInput struct {
	Ontology           *spec.CompiledOntology
	ActionRID          string
	ActionType         string
	Actor              Actor
	IdempotencyKey     string
	RequestHash        string
	Parameters         map[string]any
	Edits              []objstore.Edit
	Before             map[objstore.ObjectRef]map[string]any
	BeforeVersions     map[objstore.ObjectRef]int64
	BeforeMarkings     map[objstore.ObjectRef][]string
	Phase1ReadVersions map[objstore.ObjectRef]int64 // Stage 1 baseline versions verified inside Stage 3 tx after PRE_COMMIT
	PreCommitEffect    *PlannedEffect               // PRE_COMMIT webhook already succeeded in Stage 2 (recorded as SUCCEEDED)
	Effects            []PlannedEffect              // rendered side effects; recorded as PENDING side_effect_run rows
	Result             *ApplyResult                 // committer fills ConsistencyToken and stores it
	CausalDepth        int
	BatchID            string // non-empty for atomic batches with post-commit WRITEBACK outbox sagas
	BatchStepIndex     int
	ScenarioID         string // when set, atomically marks edits.scenario COMMITTED in the same tx
	ScenarioActor      string // actor credited on edits.scenario.approved_by
	ScenarioMerges     []ScenarioMergeLedgerStep
	RevertsActionRID   string // when set, atomically marks the original action_run UNDONE in the same tx
	UndoReason         string
}

// PriorRun is an earlier run found by idempotency key.
type PriorRun struct {
	ActionRID   string
	RequestHash string
	Status      string
	Result      *ApplyResult
}

// SideEffectRecord is a side_effect_run row.
type SideEffectRecord struct {
	Kind               string `json:"kind"`
	Name               string `json:"name"`
	Mode               string `json:"mode"`
	Status             string `json:"status"`
	Attempt            int    `json:"attempt"`
	BatchID            string `json:"batchId,omitempty"`
	BatchStepIndex     *int   `json:"batchStepIndex,omitempty"`
	CompensationStatus string `json:"compensationStatus,omitempty"`
}

// RunRecord is an action_run row for GET /actionRuns/{rid}.
type RunRecord struct {
	ActionRID          string             `json:"actionRid"`
	Ontology           string             `json:"ontology,omitempty"`
	OntologyVersion    int64              `json:"ontologyVersion,omitempty"`
	ActionType         string             `json:"actionType"`
	ActorID            string             `json:"actor"`
	OnBehalfOf         string             `json:"onBehalfOf,omitempty"`
	Status             string             `json:"status"`
	PurposeID          string             `json:"purposeId,omitempty"`
	EmergencySessionID string             `json:"emergencySessionId,omitempty"`
	RevertedActionRID  string             `json:"revertedActionRid,omitempty"`
	UndoneByRID        string             `json:"undoneByRid,omitempty"`
	UndoReason         string             `json:"undoReason,omitempty"`
	Result             *ApplyResult       `json:"result,omitempty"`
	Error              map[string]any     `json:"error,omitempty"`
	SideEffects        []SideEffectRecord `json:"sideEffects"`
}

// BatchCommitter is an optional Committer capability that commits multiple action runs in one DB transaction.
type BatchCommitter interface {
	CommitBatch(ctx context.Context, inputs []*CommitInput) ([]*ApplyResult, error)
}

// ErrAlreadyUndone is returned when attempting to undo an action run that has already been undone.
var ErrAlreadyUndone = errors.New("action run has already been undone")

// Committer persists an action atomically (PG implementation in pgcommit.go).
type Committer interface {
	FindByIdempotency(ctx context.Context, actorID, actionType, key string) (*PriorRun, error)
	// Commit applies edits and records the run in one transaction.
	Commit(ctx context.Context, in *CommitInput) (*ApplyResult, error)
	// Reserve records a write-back run as WRITEBACK_PENDING with its plan; nothing is edited yet.
	Reserve(ctx context.Context, in *CommitInput) error
	// MarkRun sets a run's status and error (e.g. FAILED when its workflow cannot be started).
	MarkRun(ctx context.Context, actionRID, status, code, message string) error
	GetRun(ctx context.Context, actionRID string) (*RunRecord, error)
}

// ErrIdempotencyRace is returned by Commit when a concurrent request with the same
// idempotency key committed first; the engine then replays that run.
var ErrIdempotencyRace = errors.New("idempotency key already used by a concurrent request")
