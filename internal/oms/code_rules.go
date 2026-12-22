package oms

import (
	"context"
	"errors"
	"net/http"
	"sort"

	"github.com/go-chi/chi/v5"

	"github.com/acme/ontology/internal/idgen"
	"github.com/acme/ontology/internal/platform/apperr"
	"github.com/acme/ontology/internal/platform/httpx"
	"github.com/acme/ontology/internal/spec"
	"github.com/acme/ontology/internal/tenant"
)

// CodeRuleUsage describes an ObjectType property bound to a code rule.
type CodeRuleUsage struct {
	ObjectType string `json:"objectType"`
	Property   string `json:"property"`
	PrimaryKey bool   `json:"primaryKey"`
}

// CodeRuleView enriches a persisted idgen.Rule with live schema bindings and watermarks.
type CodeRuleView struct {
	idgen.Rule
	UsedBy     []CodeRuleUsage           `json:"usedBy"`
	Watermarks []idgen.SequenceWatermark `json:"watermarks"`
}

func specCodeRuleToIDGen(ontology string, cr *spec.CodeRule, actor string) idgen.Rule {
	enabled := true
	if cr.Enabled != nil {
		enabled = *cr.Enabled
	}
	segs := make([]idgen.Segment, 0, len(cr.Segments))
	for _, s := range cr.Segments {
		segs = append(segs, idgen.Segment{
			Kind:    idgen.SegmentKind(s.Kind),
			Value:   s.Value,
			Field:   s.Field,
			Default: s.Default,
			Upper:   s.Upper,
			MaxLen:  s.MaxLen,
			Format:  s.Format,
			Width:   s.Width,
			Step:    s.Step,
			Start:   s.Start,
		})
	}
	i18nMap := map[string]idgen.LocalizedText{}
	for loc, txt := range cr.I18n {
		i18nMap[loc] = idgen.LocalizedText{
			DisplayName: txt.DisplayName,
			Description: txt.Description,
		}
	}
	tz := cr.Timezone
	if tz == "" {
		tz = "Asia/Shanghai"
	}
	return idgen.Rule{
		Ontology:    ontology,
		APIName:     cr.APIName,
		DisplayName: cr.DisplayName,
		Description: cr.Description,
		I18n:        i18nMap,
		ResetPolicy: idgen.ResetPolicy(cr.ResetPolicy),
		Timezone:    tz,
		ScopeFields: append([]string(nil), cr.ScopeFields...),
		Segments:    segs,
		Enabled:     enabled,
		Source:      "spec",
		UpdatedBy:   actor,
	}
}

// syncSpecCodeRules persists spec-declared codeRules into oms.code_rule while preserving
// any console-overridden rules (source == "console").
func (s *Service) syncSpecCodeRules(ctx context.Context, ont *spec.CompiledOntology, actor string) error {
	if s.codeGen == nil || ont == nil || len(ont.CodeRules) == 0 {
		return nil
	}
	st := s.codeGen.Store()
	names := keysOf(ont.CodeRules)
	sort.Strings(names)
	for _, name := range names {
		cr := ont.CodeRules[name]
		if existing, err := st.GetRule(ctx, ont.APIName, name); err == nil && existing != nil && existing.Source == "console" {
			continue
		}
		if err := st.UpsertRule(ctx, specCodeRuleToIDGen(ont.APIName, cr, actor)); err != nil {
			return err
		}
	}
	return nil
}

func (h *Handler) requireCodeGen() (*idgen.Engine, error) {
	if h.codeGen == nil {
		return nil, apperr.New(http.StatusNotImplemented, "CODE_RULE_UNAVAILABLE", "business code rule engine is not configured")
	}
	return h.codeGen, nil
}

func mapCodeRuleErr(err error) error {
	switch {
	case errors.Is(err, idgen.ErrRuleNotFound):
		return apperr.New(http.StatusNotFound, "CODE_RULE_NOT_FOUND", "%v", err)
	case errors.Is(err, idgen.ErrRuleDisabled):
		return apperr.New(http.StatusConflict, "CODE_RULE_DISABLED", "%v", err)
	case errors.Is(err, idgen.ErrInvalidRule):
		return apperr.New(http.StatusBadRequest, "INVALID_CODE_RULE", "%v", err)
	default:
		return err
	}
}

func (h *Handler) listCodeRules(w http.ResponseWriter, r *http.Request) {
	eng, err := h.requireCodeGen()
	if err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	ontName := chi.URLParam(r, "ont")
	branch := requestBranch(r)
	ctx := tenant.WithBranch(r.Context(), branch)
	active, _ := h.loadCompiledForBranch(ctx, ontName, branch)
	if branch == MainBranch && active != nil && len(active.CodeRules) > 0 {
		_ = h.svc.syncSpecCodeRules(ctx, active, "system")
	}
	rules, err := eng.Store().ListRules(ctx, ontName)
	if err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	wms, err := eng.Store().ListWatermarks(r.Context(), ontName, "")
	if err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	wmByRule := map[string][]idgen.SequenceWatermark{}
	for _, wm := range wms {
		wmByRule[wm.RuleName] = append(wmByRule[wm.RuleName], wm)
	}
	usageByRule := map[string][]CodeRuleUsage{}
	if active != nil {
		otNames := keysOf(active.ObjectTypes)
		sort.Strings(otNames)
		for _, otName := range otNames {
			ot := active.ObjectTypes[otName]
			if ot.IsVirtual() {
				continue
			}
			for _, propName := range ot.PropertyOrder {
				p := ot.Properties[propName]
				ruleName := p.CodeRule
				if ruleName == "" && propName == ot.PrimaryKey && ot.PrimaryKeyStrategy != nil && ot.PrimaryKeyStrategy.Strategy == spec.PKCodeRule {
					ruleName = ot.PrimaryKeyStrategy.CodeRule
				}
				if ruleName != "" {
					usageByRule[ruleName] = append(usageByRule[ruleName], CodeRuleUsage{
						ObjectType: ot.APIName,
						Property:   propName,
						PrimaryKey: propName == ot.PrimaryKey,
					})
				}
			}
		}
	}
	views := make([]CodeRuleView, 0, len(rules))
	for _, rule := range rules {
		used := usageByRule[rule.APIName]
		if used == nil {
			used = []CodeRuleUsage{}
		}
		rwm := wmByRule[rule.APIName]
		if rwm == nil {
			rwm = []idgen.SequenceWatermark{}
		}
		views = append(views, CodeRuleView{
			Rule:       rule,
			UsedBy:     used,
			Watermarks: rwm,
		})
	}
	httpx.WriteJSON(w, http.StatusOK, map[string]any{
		"ontology":   ontName,
		"branch":     branch,
		"codeRules":  views,
		"watermarks": wms,
	})
}

func (h *Handler) upsertCodeRule(w http.ResponseWriter, r *http.Request) {
	eng, err := h.requireCodeGen()
	if err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	var in idgen.Rule
	if err := httpx.DecodeJSON(r, &in); err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	in.Ontology = chi.URLParam(r, "ont")
	in.APIName = chi.URLParam(r, "rule")
	branch := requestBranch(r)
	if branch != MainBranch && !h.requireOpenBranch(w, r, in.Ontology, branch) {
		return
	}
	in.Branch = branch
	in.Source = "console"
	in.UpdatedBy = principalFrom(r).ID
	if in.DisplayName == "" {
		in.DisplayName = in.APIName
	}
	ctx := tenant.WithBranch(r.Context(), branch)
	if err := eng.Store().UpsertRule(ctx, in); err != nil {
		httpx.WriteError(w, r, mapCodeRuleErr(err))
		return
	}
	saved, err := eng.Store().GetRule(ctx, in.Ontology, in.APIName)
	if err != nil {
		httpx.WriteError(w, r, mapCodeRuleErr(err))
		return
	}
	httpx.WriteJSON(w, http.StatusOK, saved)
}

func (h *Handler) previewCodeRule(w http.ResponseWriter, r *http.Request) {
	eng, err := h.requireCodeGen()
	if err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	var in struct {
		Vars map[string]any `json:"vars"`
	}
	if r.ContentLength > 0 {
		if err := httpx.DecodeJSON(r, &in); err != nil {
			httpx.WriteError(w, r, err)
			return
		}
	}
	ontName := chi.URLParam(r, "ont")
	ruleName := chi.URLParam(r, "rule")
	ctx := tenant.WithBranch(r.Context(), requestBranch(r))
	res, err := eng.Preview(ctx, ontName, ruleName, in.Vars)
	if err != nil {
		httpx.WriteError(w, r, mapCodeRuleErr(err))
		return
	}
	httpx.WriteJSON(w, http.StatusOK, res)
}

func (h *Handler) allocateCodeRule(w http.ResponseWriter, r *http.Request) {
	eng, err := h.requireCodeGen()
	if err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	if branch := requestBranch(r); branch != MainBranch {
		httpx.WriteError(w, r, apperr.Conflict("BRANCH_ALLOCATE_FORBIDDEN",
			"cannot allocate production sequence numbers on draft branch %q; use preview instead", branch))
		return
	}
	var in struct {
		Vars map[string]any `json:"vars"`
	}
	if r.ContentLength > 0 {
		if err := httpx.DecodeJSON(r, &in); err != nil {
			httpx.WriteError(w, r, err)
			return
		}
	}
	ontName := chi.URLParam(r, "ont")
	ruleName := chi.URLParam(r, "rule")
	res, err := eng.Allocate(r.Context(), ontName, ruleName, in.Vars)
	if err != nil {
		httpx.WriteError(w, r, mapCodeRuleErr(err))
		return
	}
	httpx.WriteJSON(w, http.StatusOK, res)
}
