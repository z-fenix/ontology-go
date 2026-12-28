package action

import (
	"net/http"

	"github.com/acme/ontology/internal/platform/usage"
	"github.com/acme/ontology/internal/spec"
	"github.com/acme/ontology/internal/tenant"
)

func (h *Handler) emitAndRecordAction(w http.ResponseWriter, r *http.Request, actionName string, ver int64, isWrite bool, failed bool) {
	if h == nil || h.Engine == nil || h.Engine.Ontologies == nil {
		return
	}
	var vp *int64
	if ver > 0 {
		vp = &ver
	}
	ont, err := h.Engine.resolveOntology(r.Context(), vp)
	if err != nil || ont == nil {
		return
	}
	at := ont.ActionTypes[actionName]
	if at == nil {
		return
	}

	var hits []usage.DeprecatedHit
	if at.Status == spec.StatusDeprecated {
		hits = append(hits, usage.DeprecatedHit{
			Kind:     usage.KindActionType,
			Name:     at.APIName,
			Status:   at.Status,
			SunsetAt: at.SunsetAt,
		})
	}
	touchedTypes := map[string]bool{}
	touchedProps := map[string]map[string]bool{}
	touchedLinks := map[string]bool{}
	addProp := func(typ, prop string) {
		if typ == "" || prop == "" {
			return
		}
		if touchedProps[typ] == nil {
			touchedProps[typ] = map[string]bool{}
		}
		touchedProps[typ][prop] = true
	}
	for _, rule := range at.Rules {
		switch rule.Kind {
		case spec.RuleCreate, spec.RuleCreateOrModify:
			if rule.ObjectType != "" {
				touchedTypes[rule.ObjectType] = true
				for k := range rule.Set {
					addProp(rule.ObjectType, k)
				}
				for k := range rule.OnCreate {
					addProp(rule.ObjectType, k)
				}
				for k := range rule.OnModify {
					addProp(rule.ObjectType, k)
				}
			}
		case spec.RuleModify, spec.RuleDelete:
			if pName := spec.ParamRef(rule.Object); pName != "" {
				if ap := at.Parameters[pName]; ap != nil && ap.Type.ObjectType != "" {
					touchedTypes[ap.Type.ObjectType] = true
					for k := range rule.Set {
						addProp(ap.Type.ObjectType, k)
					}
				}
			}
		case spec.RuleLink, spec.RuleUpdateLink, spec.RuleUnlink:
			if rule.LinkType != "" {
				touchedLinks[rule.LinkType] = true
			}
		}
	}
	for typ := range touchedTypes {
		ot := ont.ObjectTypes[typ]
		if ot == nil {
			continue
		}
		var props []string
		for p := range touchedProps[typ] {
			props = append(props, p)
		}
		hits = append(hits, usage.CollectObjectDeprecatedHits(ot, props)...)
	}
	for ltName := range touchedLinks {
		if lt := ont.LinkTypes[ltName]; lt != nil && lt.Status == spec.StatusDeprecated {
			hits = append(hits, usage.DeprecatedHit{
				Kind:     usage.KindLinkType,
				Name:     lt.APIName,
				Status:   lt.Status,
				SunsetAt: lt.SunsetAt,
			})
		}
	}
	if !failed {
		usage.WriteDeprecationHeaders(w, hits...)
	}

	if h.Usage == nil {
		return
	}
	orgID := tenant.OrgFrom(r.Context())
	consumer := usage.ConsumerFromRequest(r)
	if failed {
		h.Usage.RecordError(orgID, ont.APIName, usage.KindActionType, at.APIName, "", consumer)
		return
	}
	if !isWrite {
		h.Usage.RecordRead(orgID, ont.APIName, usage.KindActionType, at.APIName, "", consumer)
		return
	}
	h.Usage.RecordWrite(orgID, ont.APIName, usage.KindActionType, at.APIName, "", consumer)
	for typ := range touchedTypes {
		if ot := ont.ObjectTypes[typ]; ot != nil {
			h.Usage.RecordWrite(orgID, ont.APIName, usage.KindObjectType, ot.APIName, "", consumer)
			for p := range touchedProps[typ] {
				if ot.Properties[p] != nil {
					h.Usage.RecordWrite(orgID, ont.APIName, usage.KindProperty, ot.APIName, p, consumer)
				}
			}
		}
	}
	for ltName := range touchedLinks {
		if ont.LinkTypes[ltName] != nil {
			h.Usage.RecordWrite(orgID, ont.APIName, usage.KindLinkType, ltName, "", consumer)
		}
	}
}
