package query

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"fmt"
	"net/http"
	"slices"
	"sort"
	"strings"

	"github.com/go-chi/chi/v5"

	"github.com/acme/ontology/internal/audit"
	"github.com/acme/ontology/internal/auth"
	"github.com/acme/ontology/internal/authz"
	"github.com/acme/ontology/internal/objstore"
	"github.com/acme/ontology/internal/platform/apperr"
	"github.com/acme/ontology/internal/platform/httpx"
	"github.com/acme/ontology/internal/spec"
	"github.com/acme/ontology/internal/tenant"
)

const (
	defaultAutoProposeMaxPairs = 25
	maxAutoProposePairs        = 50
)

// ProposeEntityMergesRequest requests staging high-confidence MDM duplicate pairs into a new
// Copy-on-Write Scenario submitted for mandatory human approval (never writing baseline directly).
type ProposeEntityMergesRequest struct {
	MinScore        float64 `json:"minScore,omitempty"`
	MaxPairs        int     `json:"maxPairs,omitempty"`
	ScenarioName    string  `json:"scenarioName,omitempty"`
	Reason          string  `json:"reason,omitempty"`
	OntologyVersion *int64  `json:"ontologyVersion,omitempty"`
}

// ProposedMergePair summarizes one high-confidence duplicate pair staged in the proposal Scenario.
type ProposedMergePair struct {
	TargetPK         string         `json:"targetPk"`
	SourcePK         string         `json:"sourcePk"`
	Score            float64        `json:"score"`
	FieldResolutions map[string]any `json:"fieldResolutions,omitempty"`
	MergedMarkings   []string       `json:"mergedMarkings,omitempty"`
}

// SkippedMergeProposal records a high-confidence pair skipped due to overlap or governance warnings.
type SkippedMergeProposal struct {
	LeftPK  string  `json:"leftPk"`
	RightPK string  `json:"rightPk"`
	Score   float64 `json:"score"`
	Reason  string  `json:"reason"`
}

// ProposeEntityMergesResult is returned by POST /api/v1/ontologies/{ont}/objects/{type}/duplicates/propose-merges.
type ProposeEntityMergesResult struct {
	ObjectType      string                 `json:"objectType"`
	OntologyVersion int64                  `json:"ontologyVersion"`
	Threshold       float64                `json:"threshold"`
	ScenarioID      string                 `json:"scenarioId,omitempty"`
	ScenarioName    string                 `json:"scenarioName,omitempty"`
	ScenarioStatus  string                 `json:"scenarioStatus,omitempty"`
	ApprovalID      string                 `json:"approvalId,omitempty"`
	ApprovalRID     string                 `json:"approvalRid,omitempty"`
	StagedPairs     int                    `json:"stagedPairs"`
	Pairs           []ProposedMergePair    `json:"pairs"`
	Skipped         []SkippedMergeProposal `json:"skipped,omitempty"`
}

func newMergeProposalActionRID() string {
	var b [8]byte
	_, _ = rand.Read(b[:])
	return "act_mdm_" + hex.EncodeToString(b[:])
}

// ProposeEntityMerges finds caller-visible duplicate pairs meeting autoProposeThreshold, computes
// survivorship-resolved field changes via PreviewEntityMerge, stages them atomically into a new
// CoW Scenario via AppendScenarioBatchSerial, and submits the Scenario for human approval.
func (s *Service) ProposeEntityMerges(
	ctx context.Context,
	c Caller,
	typ string,
	req ProposeEntityMergesRequest,
) (*ProposeEntityMergesResult, error) {
	ctx = callerCtx(ctx, c)
	if err := requireMDMMain(ctx); err != nil {
		return nil, err
	}
	if s.Scenarios == nil {
		return nil, apperr.New(http.StatusNotImplemented, "SCENARIOS_UNAVAILABLE", "scenario store is required for MDM merge proposals")
	}
	ont, err := s.ontology(ctx, req.OntologyVersion)
	if err != nil {
		return nil, err
	}
	if err := s.checkMDMCompass(ctx, c, ont); err != nil {
		return nil, err
	}
	ot, err := objectType(ont, typ)
	if err != nil {
		return nil, err
	}
	if ot.EntityResolution == nil || !ot.EntityResolution.Enabled {
		return nil, apperr.BadRequest("ENTITY_RESOLUTION_NOT_ENABLED",
			"object type %q does not have entityResolution enabled", typ)
	}
	if !authz.ObjectTypePermittedByMarkings(ot, c.Markings) {
		return nil, apperr.New(http.StatusForbidden, "MARKING_REQUIRED",
			"missing required markings to propose merges for %s", typ)
	}
	if ok, _ := authz.ObjectTypePermittedByPurpose(ot, c.AuthorizedPurposesForOntology(ont.APIName)); !ok {
		return nil, apperr.New(http.StatusForbidden, "PURPOSE_REQUIRED",
			"object type %q requires an authorized compliance purpose header (%s)", typ, auth.HeaderPurpose).
			WithDetails(map[string]any{"objectType": typ, "allowedPurposes": ot.AllowedPurposes})
	}

	baseThreshold := ot.EntityResolution.EffectiveThreshold()
	minAllowed := baseThreshold
	if ot.EntityResolution.AutoProposeThreshold > 0 {
		minAllowed = ot.EntityResolution.AutoProposeThreshold
	}
	cutoff := minAllowed
	if req.MinScore > 0 {
		if req.MinScore > 1 {
			return nil, apperr.BadRequest("INVALID_MIN_SCORE", "minScore must be in (0, 1]")
		}
		if req.MinScore < minAllowed {
			return nil, apperr.BadRequest("MIN_SCORE_BELOW_AUTO_PROPOSE_THRESHOLD",
				"minScore (%v) cannot be lower than configured autoProposeThreshold (%v)", req.MinScore, minAllowed)
		}
		cutoff = req.MinScore
	} else if ot.EntityResolution.AutoProposeThreshold == 0 {
		// When autoProposeThreshold is not explicitly configured on the ObjectType, default to a
		// high-confidence cutoff >= max(0.90, threshold).
		if cutoff < 0.9 {
			cutoff = 0.9
		}
	}

	maxPairs := req.MaxPairs
	if maxPairs <= 0 {
		maxPairs = defaultAutoProposeMaxPairs
	}
	if maxPairs > maxAutoProposePairs {
		maxPairs = maxAutoProposePairs
	}

	reason := strings.TrimSpace(req.Reason)
	if len([]rune(reason)) < 4 {
		reason = fmt.Sprintf("Auto-proposed high-confidence MDM merge (score >= %.2f)", cutoff)
	}

	type rawPair struct {
		leftPK, rightPK string
		score           float64
	}
	var rawPairs []rawPair

	// Prefer persisted PENDING_REVIEW triage queue when available on PostgreSQL; fall back to live FindDuplicates.
	if _, isPG := s.pgObjectStore(); isPG {
		if listed, lerr := s.ListDuplicateCandidates(ctx, c, typ, DuplicateCandidateListRequest{
			Status:          "PENDING_REVIEW",
			MinScore:        cutoff,
			Limit:           maxPairs * 3,
			OntologyVersion: req.OntologyVersion,
		}); lerr == nil && len(listed.Candidates) > 0 {
			for _, cand := range listed.Candidates {
				rawPairs = append(rawPairs, rawPair{leftPK: cand.Left.PK, rightPK: cand.Right.PK, score: cand.Score})
			}
		}
	}
	if len(rawPairs) == 0 {
		found, ferr := s.FindDuplicates(ctx, c, typ, DuplicateSearchRequest{
			MinScore:        cutoff,
			Limit:           maxPairs * 3,
			OntologyVersion: req.OntologyVersion,
		})
		if ferr != nil {
			return nil, ferr
		}
		for _, cand := range found.Candidates {
			rawPairs = append(rawPairs, rawPair{leftPK: cand.Left.PK, rightPK: cand.Right.PK, score: cand.Score})
		}
	}

	sort.Slice(rawPairs, func(i, j int) bool {
		if rawPairs[i].score != rawPairs[j].score {
			return rawPairs[i].score > rawPairs[j].score
		}
		if rawPairs[i].leftPK != rawPairs[j].leftPK {
			return rawPairs[i].leftPK < rawPairs[j].leftPK
		}
		return rawPairs[i].rightPK < rawPairs[j].rightPK
	})

	usedPKs := map[string]bool{}
	proposed := make([]ProposedMergePair, 0)
	skipped := make([]SkippedMergeProposal, 0)
	entries := make([]objstore.ScenarioActionEntry, 0)
	baselineRefSet := map[objstore.ObjectRef]bool{}
	requireApproval := true

	for _, rp := range rawPairs {
		if len(proposed) >= maxPairs {
			break
		}
		if usedPKs[rp.leftPK] || usedPKs[rp.rightPK] {
			skipped = append(skipped, SkippedMergeProposal{
				LeftPK: rp.leftPK, RightPK: rp.rightPK, Score: rp.score,
				Reason: "overlaps with a higher-confidence pair already staged in this proposal",
			})
			continue
		}

		targetPK, sourcePK := rp.leftPK, rp.rightPK
		preview, perr := s.PreviewEntityMerge(ctx, c, typ, DuplicateMergePreviewRequest{
			TargetPK:        targetPK,
			SourcePKs:       []string{sourcePK},
			OntologyVersion: req.OntologyVersion,
		})
		if perr != nil {
			skipped = append(skipped, SkippedMergeProposal{
				LeftPK: rp.leftPK, RightPK: rp.rightPK, Score: rp.score,
				Reason: apperr.As(perr).Message,
			})
			continue
		}
		if len(preview.Warnings) > 0 {
			skipped = append(skipped, SkippedMergeProposal{
				LeftPK: rp.leftPK, RightPK: rp.rightPK, Score: rp.score,
				Reason: strings.Join(preview.Warnings, "; "),
			})
			continue
		}

		resolvedChanges := map[string]any{}
		for _, f := range preview.Fields {
			if f.Redacted || f.Cipher {
				continue
			}
			curVal := preview.Target.Properties[f.Property]
			if fmt.Sprint(curVal) != fmt.Sprint(f.ResolvedValue) {
				resolvedChanges[f.Property] = f.ResolvedValue
			}
		}

		pairEdits := make([]objstore.Edit, 0, 2)
		setMarkings := !slices.Equal(preview.Target.Markings, preview.MergedMarkings)
		if len(resolvedChanges) > 0 || setMarkings {
			ed := objstore.Edit{
				Op:      objstore.OpModify,
				Ref:     objstore.ObjectRef{Type: typ, PK: targetPK},
				Changes: resolvedChanges,
			}
			if setMarkings {
				ed.Markings = append([]string(nil), preview.MergedMarkings...)
				ed.SetMarkings = true
			}
			pairEdits = append(pairEdits, ed)
		}
		pairEdits = append(pairEdits, objstore.Edit{
			Op:  objstore.OpDelete,
			Ref: objstore.ObjectRef{Type: typ, PK: sourcePK},
		})

		baselineRefSet[objstore.ObjectRef{Type: typ, PK: targetPK}] = true
		baselineRefSet[objstore.ObjectRef{Type: typ, PK: sourcePK}] = true
		usedPKs[targetPK] = true
		usedPKs[sourcePK] = true

		entries = append(entries, objstore.ScenarioActionEntry{
			ActionRID:  newMergeProposalActionRID(),
			ActionType: "(merge)",
			ActorID:    c.ID,
			OnBehalfOf: c.OnBehalfOf,
			Parameters: map[string]any{
				"objectType":       typ,
				"targetPk":         targetPK,
				"sourcePks":        []string{sourcePK},
				"score":            rp.score,
				"reason":           reason,
				"fieldResolutions": resolvedChanges,
			},
			Edits:            pairEdits,
			RequiresApproval: &requireApproval,
		})
		proposed = append(proposed, ProposedMergePair{
			TargetPK:         targetPK,
			SourcePK:         sourcePK,
			Score:            rp.score,
			FieldResolutions: resolvedChanges,
			MergedMarkings:   preview.MergedMarkings,
		})
	}

	if len(proposed) == 0 {
		return &ProposeEntityMergesResult{
			ObjectType:      typ,
			OntologyVersion: ont.Version,
			Threshold:       cutoff,
			StagedPairs:     0,
			Pairs:           []ProposedMergePair{},
			Skipped:         skipped,
		}, nil
	}

	scName := strings.TrimSpace(req.ScenarioName)
	if scName == "" {
		scName = fmt.Sprintf("MDM Merge Proposal (%s, %d pairs)", typ, len(proposed))
	}
	scMeta, err := s.Scenarios.CreateScenario(ctx, objstore.ScenarioMeta{
		Ontology:        ont.APIName,
		BranchName:      tenant.DefaultBranch,
		Visibility:      objstore.ScenarioVisibilityShared,
		BaseOntologyVer: ont.Version,
		Name:            scName,
		Description:     reason,
		Status:          objstore.ScenarioOpen,
		CreatedBy:       c.ID,
	})
	if err != nil {
		return nil, queryErr(err)
	}

	refs := make([]objstore.ObjectRef, 0, len(baselineRefSet))
	for ref := range baselineRefSet {
		refs = append(refs, ref)
	}
	baselineObjs, err := s.Store.GetMany(ctx, ont, refs)
	if err != nil {
		_, _ = s.Scenarios.UpdateScenarioStatus(ctx, ont.APIName, scMeta.ScenarioID, []string{objstore.ScenarioOpen}, objstore.ScenarioDiscarded, "", "")
		return nil, queryErr(err)
	}

	if _, err := s.Scenarios.AppendScenarioBatchSerial(ctx, ont, scMeta.ScenarioID, entries, baselineObjs); err != nil {
		_, _ = s.Scenarios.UpdateScenarioStatus(ctx, ont.APIName, scMeta.ScenarioID, []string{objstore.ScenarioOpen}, objstore.ScenarioDiscarded, "", "")
		return nil, queryErr(err)
	}

	return &ProposeEntityMergesResult{
		ObjectType:      typ,
		OntologyVersion: ont.Version,
		Threshold:       cutoff,
		ScenarioID:      scMeta.ScenarioID,
		ScenarioName:    scMeta.Name,
		ScenarioStatus:  objstore.ScenarioOpen,
		StagedPairs:     len(proposed),
		Pairs:           proposed,
		Skipped:         skipped,
	}, nil
}

func (h *Handler) proposeEntityMerges(w http.ResponseWriter, r *http.Request) {
	c, ok := h.caller(w, r)
	if !ok {
		return
	}
	var req ProposeEntityMergesRequest
	if r.Body != nil && r.ContentLength != 0 {
		if err := decode(w, r, &req); err != nil {
			httpx.WriteError(w, r, err)
			return
		}
	}
	typ := chi.URLParam(r, "type")
	ontName := strings.TrimSpace(chi.URLParam(r, "ont"))
	if ontName == "" {
		ontName = h.Ontology
	}
	res, err := h.Service.ProposeEntityMerges(r.Context(), c, typ, req)
	if err != nil {
		h.recordDeniedRead(r, c, "SEARCH", typ, "", err)
		httpx.WriteError(w, r, err)
		return
	}

	// Automatically submit the staged Scenario for human approval (never writing baseline directly).
	if res.StagedPairs > 0 && res.ScenarioID != "" {
		actionBase := strings.TrimRight(strings.TrimSpace(h.Service.ActionServiceURL), "/")
		submitted := false
		if actionBase != "" {
			// Invoking /commit on a Scenario whose steps have RequiresApproval=true freezes it to
			// PENDING_APPROVAL and creates the governed edits.approval_request without mutating baseline.
			statusCode, _, out, perr := h.postActionServiceScenario(r.Context(), r, actionBase, ontName, res.ScenarioID+"/commit", map[string]any{})
			if perr == nil && statusCode >= 200 && statusCode < 300 {
				if commitMap, ok := out["commit"].(map[string]any); ok {
					if aid, ok := commitMap["approvalId"].(string); ok {
						res.ApprovalID = aid
					}
					if arid, ok := commitMap["approvalRid"].(string); ok {
						res.ApprovalRID = arid
					}
				}
				res.ScenarioStatus = objstore.ScenarioPendingApproval
				submitted = true
			}
		}
		if !submitted && h.Service.Scenarios != nil {
			if meta, uerr := h.Service.Scenarios.UpdateScenarioStatus(
				callerCtx(r.Context(), c), ontName, res.ScenarioID,
				[]string{objstore.ScenarioOpen}, objstore.ScenarioPendingApproval, "", "",
			); uerr == nil && meta != nil {
				res.ScenarioStatus = meta.Status
			}
		}
	}

	if !h.recordReadAudit(w, r, c, audit.ReadAuditEvent{
		Operation:     "SEARCH",
		ObjectType:    typ,
		QueryHash:     audit.QueryHash(req),
		ReturnedCount: res.StagedPairs,
		Outcome:       "ALLOWED",
		Metadata:      map[string]any{"kind": "duplicates_propose_merges", "scenarioId": res.ScenarioID, "stagedPairs": res.StagedPairs},
	}) {
		return
	}
	setVersion(w, res.OntologyVersion)
	status := http.StatusOK
	if res.StagedPairs > 0 {
		status = http.StatusCreated
	}
	httpx.WriteJSON(w, status, res)
}

// Compile-time check for spec package usage.
var _ = (*spec.EntityResolutionPolicy)(nil)
