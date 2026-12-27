package query

import (
	"context"
	"errors"
	"net/http"
	"slices"
	"strings"
	"time"

	"github.com/acme/ontology/internal/audit"
	"github.com/acme/ontology/internal/authz"
	"github.com/acme/ontology/internal/compassguard"
	"github.com/acme/ontology/internal/objstore"
	"github.com/acme/ontology/internal/platform/apperr"
	"github.com/acme/ontology/internal/platform/httpx"
	"github.com/acme/ontology/internal/spec"
)

// DefaultProcessWindowDays is the default lookback window for state-machine process mining queries.
const DefaultProcessWindowDays = 90

// ProcessFlowStore is the SQL-backed process mining extension implemented by *objstore.Store.
type ProcessFlowStore interface {
	AnalyzeProcessFlow(ctx context.Context, ont *spec.CompiledOntology, q objstore.ProcessFlowQuery) (*objstore.ProcessFlowResult, error)
}

// ProcessAnalyzeRequest defines the payload for POST /api/v1/ontologies/{ont}/process/analyze.
type ProcessAnalyzeRequest struct {
	ObjectType          string                 `json:"objectType,omitempty"`
	ObjectSet           *objstore.ObjectSetDef `json:"objectSet,omitempty"`
	Where               *objstore.Where        `json:"where,omitempty"`
	StateProperty       string                 `json:"stateProperty,omitempty"`
	From                string                 `json:"from,omitempty"`
	To                  string                 `json:"to,omitempty"`
	SLAThresholdSeconds float64                `json:"slaThresholdSeconds,omitempty"`
	TopVariants         int                    `json:"topVariants,omitempty"`
	MaxCases            int                    `json:"maxCases,omitempty"`
	MaxEvents           int                    `json:"maxEvents,omitempty"`
	TerminalStates      []string               `json:"terminalStates,omitempty"`
	OntologyVersion     *int64                 `json:"ontologyVersion,omitempty"`
}

// ProcessAnalyzeResponse is returned by POST /api/v1/ontologies/{ont}/process/analyze.
type ProcessAnalyzeResponse struct {
	ObjectType          string                        `json:"objectType"`
	StateProperty       string                        `json:"stateProperty"`
	From                string                        `json:"from"`
	To                  string                        `json:"to"`
	SLAThresholdSeconds float64                       `json:"slaThresholdSeconds,omitempty"`
	Nodes               []objstore.ProcessFlowNode    `json:"nodes"`
	Edges               []objstore.ProcessFlowEdge    `json:"edges"`
	TopVariants         []objstore.ProcessFlowVariant `json:"topVariants"`
	Summary             objstore.ProcessFlowSummary   `json:"summary"`
	OntologyVersion     int64                         `json:"ontologyVersion"`
	Visibility          string                        `json:"visibility"`
}

func parseProcessTimeRange(rawFrom, rawTo string, now time.Time) (time.Time, time.Time, error) {
	to := now.UTC()
	if s := strings.TrimSpace(rawTo); s != "" {
		parsed, err := time.Parse(time.RFC3339Nano, s)
		if err != nil {
			return time.Time{}, time.Time{}, apperr.BadRequest("INVALID_QUERY", "invalid 'to' timestamp %q: must be RFC3339", s)
		}
		to = parsed.UTC()
	}
	from := to.Add(-DefaultProcessWindowDays * 24 * time.Hour)
	if s := strings.TrimSpace(rawFrom); s != "" {
		parsed, err := time.Parse(time.RFC3339Nano, s)
		if err != nil {
			return time.Time{}, time.Time{}, apperr.BadRequest("INVALID_QUERY", "invalid 'from' timestamp %q: must be RFC3339", s)
		}
		from = parsed.UTC()
	}
	if !from.Before(to) {
		return time.Time{}, time.Time{}, apperr.BadRequest("INVALID_QUERY", "'from' timestamp must be strictly before 'to'")
	}
	return from, to, nil
}

func isProcessStatePropertyEligible(ont *spec.CompiledOntology, ot *spec.ObjectType, stateProp string) (*spec.Property, error) {
	p := ot.Properties[stateProp]
	if p == nil {
		return nil, apperr.BadRequest("INVALID_QUERY", "unknown stateProperty %q on objectType %q", stateProp, ot.APIName)
	}
	if p.IsDerived() {
		return nil, apperr.BadRequest("INVALID_QUERY", "stateProperty %s.%s must be a stored property, not derived", ot.APIName, stateProp)
	}
	if p.Type.Base != spec.TString || p.Type.Elem != nil {
		return nil, apperr.BadRequest("INVALID_QUERY", "stateProperty %s.%s must have type string", ot.APIName, stateProp)
	}
	if ot.StateMachine != nil && ot.StateMachine.Property == stateProp {
		return p, nil
	}
	if len(p.Constraints.Enum) > 0 {
		return p, nil
	}
	if p.ValueType != "" {
		if vt := ont.ValueTypes[p.ValueType]; vt != nil && len(vt.Constraints.Enum) > 0 {
			return p, nil
		}
	}
	return nil, apperr.BadRequest("INVALID_QUERY", "stateProperty %s.%s must be declared in stateMachine or have enum constraints", ot.APIName, stateProp)
}

// AnalyzeProcessFlow executes a security-trimmed, SQL-pushed state-machine process mining analysis
// over obj_history.object_snapshot, optionally overlaid with an active Copy-on-Write Scenario.
func (s *Service) AnalyzeProcessFlow(ctx context.Context, c Caller, req ProcessAnalyzeRequest) (*ProcessAnalyzeResponse, error) {
	ctx = s.withBranchMain(callerCtx(ctx, c))
	ont, err := s.ontology(ctx, req.OntologyVersion)
	if err != nil {
		return nil, err
	}
	if s.Compass != nil && !strings.EqualFold(c.Kind, "SERVICE") {
		dec, cerr := s.Compass.Evaluate(ctx, s.compassSubject(c), compassguard.KindOntology, ont.APIName, ont.APIName, "")
		if cerr != nil {
			return nil, apperr.New(http.StatusServiceUnavailable, "COMPASS_UNAVAILABLE", "compass policy check failed").Wrap(cerr)
		}
		if !dec.Allowed {
			return nil, apperr.New(http.StatusForbidden, "COMPASS_ACCESS_DENIED", "caller is not permitted to access ontology %q", ont.APIName)
		}
	}

	if req.SLAThresholdSeconds < 0 {
		return nil, apperr.BadRequest("INVALID_QUERY", "slaThresholdSeconds must be >= 0")
	}
	fromTS, toTS, err := parseProcessTimeRange(req.From, req.To, time.Now().UTC())
	if err != nil {
		return nil, err
	}

	var baseDef *objstore.ObjectSetDef
	if req.ObjectSet != nil {
		expanded, err := s.expandObjectSet(ctx, ont.APIName, c, req.ObjectSet, 0, nil)
		if err != nil {
			return nil, err
		}
		if req.Where != nil {
			baseDef = &objstore.ObjectSetDef{
				Filter: &objstore.FilterObjectSet{
					From:  *expanded,
					Where: req.Where,
				},
			}
		} else {
			baseDef = expanded
		}
	} else if typ := strings.TrimSpace(req.ObjectType); typ != "" {
		if _, err := objectType(ont, typ); err != nil {
			return nil, err
		}
		b := objstore.ObjectSetDef{Base: &objstore.BaseObjectSet{ObjectType: typ}}
		if req.Where != nil {
			baseDef = &objstore.ObjectSetDef{
				Filter: &objstore.FilterObjectSet{
					From:  b,
					Where: req.Where,
				},
			}
		} else {
			baseDef = &b
		}
	} else {
		return nil, apperr.BadRequest("INVALID_QUERY", "either objectType or objectSet is required")
	}

	// Quick pre-check when direct ObjectType is virtual before inspecting SQL AST (virtual tables fail InspectObjectSet).
	if req.ObjectType != "" {
		if ot := ont.ObjectTypes[strings.TrimSpace(req.ObjectType)]; ot != nil && ot.IsVirtual() {
			return nil, apperr.New(http.StatusUnprocessableEntity, "VIRTUAL_OBJECT_TYPE_UNSUPPORTED",
				"process mining requires a materialized object type; virtual object type %q is not supported", ot.APIName)
		}
	}

	plan, err := objstore.InspectObjectSet(ont, baseDef, nil)
	if err != nil {
		if errors.Is(err, objstore.ErrUnsupported) {
			return nil, apperr.New(http.StatusUnprocessableEntity, "VIRTUAL_OBJECT_TYPE_UNSUPPORTED", "%v", err)
		}
		return nil, queryErr(err)
	}
	if plan.Target.Kind != objstore.SetTargetObject {
		return nil, apperr.BadRequest("INVALID_QUERY", "process mining requires a concrete materialized ObjectType, not interface %q", plan.Target.Name)
	}
	if req.ObjectType != "" && strings.TrimSpace(req.ObjectType) != plan.Target.Name {
		return nil, apperr.BadRequest("INVALID_QUERY", "objectType %q does not match objectSet target %q", req.ObjectType, plan.Target.Name)
	}

	ot, err := objectType(ont, plan.Target.Name)
	if err != nil {
		return nil, err
	}
	if ot.IsVirtual() {
		return nil, apperr.New(http.StatusUnprocessableEntity, "VIRTUAL_OBJECT_TYPE_UNSUPPORTED",
			"process mining requires a materialized object type; virtual object type %q is not supported", ot.APIName)
	}

	stateProp := strings.TrimSpace(req.StateProperty)
	if stateProp == "" {
		if ot.StateMachine != nil && ot.StateMachine.Property != "" {
			stateProp = ot.StateMachine.Property
		} else {
			return nil, apperr.BadRequest("INVALID_QUERY", "stateProperty is required when objectType %q has no declared stateMachine", ot.APIName)
		}
	}
	if ot.Properties[stateProp] == nil {
		return nil, apperr.BadRequest("INVALID_QUERY", "unknown stateProperty %q on objectType %q", stateProp, ot.APIName)
	}

	// Enforce field-level Cipher, CBAC Markings, Clearance, and visibleToRelation scope BEFORE
	// any enum check or data query so unauthorized or Cipher properties always return exact codes.
	allFields := append(slices.Clone(plan.Fields), objstore.QueryField{Type: ot.APIName, Field: stateProp})
	extraVis, err := s.checkFieldsWithScope(ctx, c, ont, allFields)
	if err != nil {
		return nil, err
	}
	if _, err := isProcessStatePropertyEligible(ont, ot, stateProp); err != nil {
		return nil, err
	}

	scenarioID := ""
	if ov := objstore.ScenarioOverlayFromContext(ctx); ov != nil {
		scenarioID = ov.ScenarioID
	}

	if !authz.ObjectTypePermittedByMarkings(ot, c.Markings) {
		return &ProcessAnalyzeResponse{
			ObjectType:          ot.APIName,
			StateProperty:       stateProp,
			From:                fromTS.Format(time.RFC3339),
			To:                  toTS.Format(time.RFC3339),
			SLAThresholdSeconds: req.SLAThresholdSeconds,
			Nodes:               []objstore.ProcessFlowNode{},
			Edges:               []objstore.ProcessFlowEdge{},
			TopVariants:         []objstore.ProcessFlowVariant{},
			Summary:             objstore.ProcessFlowSummary{ScenarioID: scenarioID},
			OntologyVersion:     ont.Version,
			Visibility:          VisibilityPushdown,
		}, nil
	}

	visMap, vis, err := s.resolveTypesVisMap(ctx, c, ont, plan.Types, extraVis)
	if err != nil {
		return nil, err
	}

	pfs, ok := s.Store.(ProcessFlowStore)
	if !ok {
		return nil, apperr.New(http.StatusNotImplemented, "PROCESS_MINING_UNAVAILABLE", "process mining requires a SQL store")
	}

	terminalStates := req.TerminalStates
	if len(terminalStates) == 0 && ot.StateMachine != nil {
		terminalStates = slices.Clone(ot.StateMachine.TerminalStates)
	}

	res, err := pfs.AnalyzeProcessFlow(ctx, ont, objstore.ProcessFlowQuery{
		ObjectType:          ot.APIName,
		StateProperty:       stateProp,
		Set:                 baseDef,
		From:                fromTS,
		To:                  toTS,
		SLAThresholdSeconds: req.SLAThresholdSeconds,
		TopVariants:         req.TopVariants,
		MaxCases:            req.MaxCases,
		MaxEvents:           req.MaxEvents,
		TerminalStates:      terminalStates,
		Vis:                 visMap,
	})
	if err != nil {
		if errors.Is(err, objstore.ErrProcessWindowTooLarge) {
			return nil, apperr.New(http.StatusUnprocessableEntity, "PROCESS_QUERY_WINDOW_TOO_LARGE", "%v", err)
		}
		return nil, queryErr(err)
	}

	return &ProcessAnalyzeResponse{
		ObjectType:          ot.APIName,
		StateProperty:       stateProp,
		From:                fromTS.Format(time.RFC3339),
		To:                  toTS.Format(time.RFC3339),
		SLAThresholdSeconds: req.SLAThresholdSeconds,
		Nodes:               res.Nodes,
		Edges:               res.Edges,
		TopVariants:         res.TopVariants,
		Summary:             res.Summary,
		OntologyVersion:     ont.Version,
		Visibility:          vis,
	}, nil
}

func (h *Handler) analyzeProcessFlow(w http.ResponseWriter, r *http.Request) {
	c, ok := h.caller(w, r)
	if !ok {
		return
	}
	var req ProcessAnalyzeRequest
	if err := decode(w, r, &req); err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	res, err := h.Service.AnalyzeProcessFlow(r.Context(), c, req)
	if err != nil {
		h.recordDeniedRead(r, c, "PROCESS_ANALYZE", req.ObjectType, "", err)
		httpx.WriteError(w, r, err)
		return
	}
	if !h.recordReadAudit(w, r, c, audit.ReadAuditEvent{
		Operation:     "PROCESS_ANALYZE",
		ObjectType:    res.ObjectType,
		QueryHash:     audit.QueryHash(req),
		ReturnedCount: int(res.Summary.TotalCases),
		Outcome:       "ALLOWED",
		Metadata: map[string]any{
			"stateProperty": res.StateProperty,
			"scenarioId":    res.Summary.ScenarioID,
		},
	}) {
		return
	}
	setVersion(w, res.OntologyVersion)
	httpx.WriteJSON(w, http.StatusOK, res)
}
