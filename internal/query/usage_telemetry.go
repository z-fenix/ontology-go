package query

import (
	"net/http"
	"strings"

	"github.com/acme/ontology/internal/objstore"
	"github.com/acme/ontology/internal/platform/usage"
	"github.com/acme/ontology/internal/spec"
	"github.com/acme/ontology/internal/tenant"
)

func (h *Handler) compiledForTelemetry(r *http.Request, ver int64) *spec.CompiledOntology {
	if h == nil || h.Service == nil {
		return nil
	}
	var vp *int64
	if ver > 0 {
		vp = &ver
	}
	ont, err := h.Service.ontology(r.Context(), vp)
	if err != nil {
		return nil
	}
	return ont
}

func collectWhereFields(w *objstore.Where, out map[string]bool) {
	if w == nil {
		return
	}
	addField := func(fld string) {
		if fld == "" {
			return
		}
		if dot := strings.IndexByte(fld, '.'); dot > 0 {
			fld = fld[:dot]
		}
		out[fld] = true
	}
	if w.Eq != nil {
		addField(w.Eq.Field)
	}
	if w.Gt != nil {
		addField(w.Gt.Field)
	}
	if w.Gte != nil {
		addField(w.Gte.Field)
	}
	if w.Lt != nil {
		addField(w.Lt.Field)
	}
	if w.Lte != nil {
		addField(w.Lte.Field)
	}
	if w.In != nil {
		addField(w.In.Field)
	}
	if w.Contains != nil {
		addField(w.Contains.Field)
	}
	if w.StartsWith != nil {
		addField(w.StartsWith.Field)
	}
	if w.IsNull != nil {
		addField(w.IsNull.Field)
	}
	if w.WithinDistance != nil {
		addField(w.WithinDistance.Field)
	}
	if w.WithinBoundingBox != nil {
		addField(w.WithinBoundingBox.Field)
	}
	if w.WithinPolygon != nil {
		addField(w.WithinPolygon.Field)
	}
	if w.Intersects != nil {
		addField(w.Intersects.Field)
	}
	if w.GeoContains != nil {
		addField(w.GeoContains.Field)
	}
	for i := range w.And {
		collectWhereFields(&w.And[i], out)
	}
	for i := range w.Or {
		collectWhereFields(&w.Or[i], out)
	}
	if w.Not != nil {
		collectWhereFields(w.Not, out)
	}
}

func collectSearchProps(ot *spec.ObjectType, req SearchRequest) []string {
	if ot == nil {
		return nil
	}
	touched := map[string]bool{}
	for _, p := range ot.PropertyOrder {
		touched[p] = true
	}
	collectWhereFields(req.Where, touched)
	for _, ob := range req.OrderBy {
		fld := ob.Field
		if dot := strings.IndexByte(fld, '.'); dot > 0 {
			fld = fld[:dot]
		}
		if ot.Properties[fld] != nil {
			touched[fld] = true
		}
	}
	out := make([]string, 0, len(touched))
	for p := range touched {
		if ot.Properties[p] != nil {
			out = append(out, p)
		}
	}
	return out
}

func collectAggregateProps(ot *spec.ObjectType, req AggregateRequest) []string {
	if ot == nil {
		return nil
	}
	touched := map[string]bool{}
	collectWhereFields(req.Where, touched)
	for _, g := range req.GroupBy {
		fld := g
		if dot := strings.IndexByte(fld, '.'); dot > 0 {
			fld = fld[:dot]
		}
		if ot.Properties[fld] != nil {
			touched[fld] = true
		}
	}
	for _, gb := range req.GroupByBuckets {
		fld := gb.Field
		if dot := strings.IndexByte(fld, '.'); dot > 0 {
			fld = fld[:dot]
		}
		if ot.Properties[fld] != nil {
			touched[fld] = true
		}
	}
	for _, m := range req.Metrics {
		fld := m.Field
		if dot := strings.IndexByte(fld, '.'); dot > 0 {
			fld = fld[:dot]
		}
		if ot.Properties[fld] != nil {
			touched[fld] = true
		}
	}
	out := make([]string, 0, len(touched))
	for p := range touched {
		if ot.Properties[p] != nil {
			out = append(out, p)
		}
	}
	return out
}

func collectInterfaceSearchProps(it *spec.InterfaceType, req SearchRequest) []string {
	if it == nil {
		return nil
	}
	touched := map[string]bool{}
	for _, p := range it.PropertyOrder {
		touched[p] = true
	}
	collectWhereFields(req.Where, touched)
	for _, ob := range req.OrderBy {
		fld := ob.Field
		if dot := strings.IndexByte(fld, '.'); dot > 0 {
			fld = fld[:dot]
		}
		if it.Properties[fld] != nil {
			touched[fld] = true
		}
	}
	out := make([]string, 0, len(touched))
	for p := range touched {
		if it.Properties[p] != nil {
			out = append(out, p)
		}
	}
	return out
}

func (h *Handler) emitAndRecordObjectRead(w http.ResponseWriter, r *http.Request, ver int64, objType string, props []string) {
	ont := h.compiledForTelemetry(r, ver)
	if ont == nil {
		return
	}
	ot := ont.ObjectTypes[objType]
	if ot == nil {
		return
	}
	usage.WriteDeprecationHeaders(w, usage.CollectObjectDeprecatedHits(ot, props)...)
	if h.Usage != nil {
		recordProps := props
		if recordProps == nil {
			recordProps = ot.PropertyOrder
		}
		h.Usage.RecordObjectRead(tenant.OrgFrom(r.Context()), ont.APIName, ot, recordProps, usage.ConsumerFromRequest(r))
	}
}

func (h *Handler) emitAndRecordLinkRead(w http.ResponseWriter, r *http.Request, ver int64, fromType, navName string) {
	ont := h.compiledForTelemetry(r, ver)
	if ont == nil {
		return
	}
	var matched *spec.LinkType
	for _, lt := range ont.LinkTypes {
		if (lt.From.ObjectType == fromType && lt.From.APIName == navName) ||
			(lt.To.ObjectType == fromType && lt.To.APIName == navName) ||
			lt.APIName == navName {
			matched = lt
			break
		}
	}
	var hits []usage.DeprecatedHit
	if ot := ont.ObjectTypes[fromType]; ot != nil && ot.Status == spec.StatusDeprecated {
		hits = append(hits, usage.DeprecatedHit{Kind: usage.KindObjectType, Name: ot.APIName, Status: ot.Status, SunsetAt: ot.SunsetAt})
	}
	if matched != nil {
		if matched.Status == spec.StatusDeprecated {
			hits = append(hits, usage.DeprecatedHit{Kind: usage.KindLinkType, Name: matched.APIName, Status: matched.Status, SunsetAt: matched.SunsetAt})
		}
		if h.Usage != nil {
			h.Usage.RecordRead(tenant.OrgFrom(r.Context()), ont.APIName, usage.KindLinkType, matched.APIName, "", usage.ConsumerFromRequest(r))
		}
	}
	usage.WriteDeprecationHeaders(w, hits...)
}

func (h *Handler) emitAndRecordInterfaceRead(w http.ResponseWriter, r *http.Request, ver int64, ifaceName string, props []string) {
	ont := h.compiledForTelemetry(r, ver)
	if ont == nil {
		return
	}
	it := ont.InterfaceTypes[ifaceName]
	if it == nil {
		return
	}
	var hits []usage.DeprecatedHit
	if it.Status == spec.StatusDeprecated {
		hits = append(hits, usage.DeprecatedHit{Kind: usage.KindInterfaceType, Name: it.APIName, Status: it.Status, SunsetAt: it.SunsetAt})
	}
	checkProps := props
	if checkProps == nil {
		checkProps = it.PropertyOrder
	}
	for _, pn := range checkProps {
		if p := it.Properties[pn]; p != nil && p.Status == spec.StatusDeprecated {
			hits = append(hits, usage.DeprecatedHit{Kind: usage.KindProperty, Name: it.APIName + "." + pn, Status: p.Status, SunsetAt: p.SunsetAt})
		}
	}
	usage.WriteDeprecationHeaders(w, hits...)
	if h.Usage != nil {
		consumer := usage.ConsumerFromRequest(r)
		orgID := tenant.OrgFrom(r.Context())
		h.Usage.RecordRead(orgID, ont.APIName, usage.KindInterfaceType, it.APIName, "", consumer)
		for _, pn := range checkProps {
			if it.Properties[pn] != nil {
				h.Usage.RecordRead(orgID, ont.APIName, usage.KindProperty, it.APIName, pn, consumer)
			}
		}
	}
}

func (h *Handler) emitAndRecordFunctionRead(w http.ResponseWriter, r *http.Request, ver int64, fnName string) {
	ont := h.compiledForTelemetry(r, ver)
	if ont == nil {
		return
	}
	ft := ont.FunctionTypes[fnName]
	if ft == nil {
		return
	}
	if ft.Status == spec.StatusDeprecated {
		usage.WriteDeprecationHeaders(w, usage.DeprecatedHit{
			Kind:     usage.KindFunctionType,
			Name:     ft.APIName,
			Status:   ft.Status,
			SunsetAt: ft.SunsetAt,
		})
	}
	if h.Usage != nil {
		h.Usage.RecordRead(tenant.OrgFrom(r.Context()), ont.APIName, usage.KindFunctionType, ft.APIName, "", usage.ConsumerFromRequest(r))
	}
}

func (h *Handler) recordUsageError(r *http.Request, kind, assetName string) {
	if h == nil || h.Usage == nil || strings.TrimSpace(assetName) == "" {
		return
	}
	ontName := h.Ontology
	if ont := h.compiledForTelemetry(r, 0); ont != nil {
		ontName = ont.APIName
	}
	h.Usage.RecordError(tenant.OrgFrom(r.Context()), ontName, kind, assetName, "", usage.ConsumerFromRequest(r))
}
