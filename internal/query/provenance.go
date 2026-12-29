package query

import (
	"context"
	"encoding/json"
	"slices"
	"strings"
	"time"

	"github.com/acme/ontology/internal/objstore"
	"github.com/acme/ontology/internal/spec"
)

// ProvenanceMetaStore is the optional storage extension reading row-level system provenance columns.
type ProvenanceMetaStore interface {
	GetObjectRowProvenanceMeta(ctx context.Context, ont *spec.CompiledOntology, typ, pk string) (*objstore.ObjectRowProvenanceMeta, error)
}

// PropertyProvenance describes the latest write origin of one readable property on an object.
type PropertyProvenance struct {
	Source     string     `json:"source"` // ACTION | DATASOURCE | PIPELINE
	Actor      string     `json:"actor,omitempty"`
	ActionRID  string     `json:"actionRid,omitempty"`
	SourceID   string     `json:"sourceId,omitempty"`
	PipelineID string     `json:"pipelineId,omitempty"`
	Version    int64      `json:"version,omitempty"`
	UpdatedAt  *time.Time `json:"updatedAt,omitempty"`
}

// ObjectProvenanceResponse is returned by GET /api/v1/ontologies/{ont}/objects/{type}/{pk}/provenance.
type ObjectProvenanceResponse struct {
	Ontology        string                        `json:"ontology"`
	OntologyVersion int64                         `json:"ontologyVersion"`
	ObjectType      string                        `json:"objectType"`
	PK              string                        `json:"pk"`
	Version         int64                         `json:"version"`
	Properties      map[string]PropertyProvenance `json:"properties"`
}

type parsedPipelinePropMeta struct {
	PipelineID string     `json:"pipelineId"`
	RunID      string     `json:"runId"`
	UpdatedAt  *time.Time `json:"updatedAt"`
}

type parsedSourceState struct {
	SourceID  string         `json:"sourceId"`
	UpdatedAt *time.Time     `json:"updatedAt"`
	SourceTS  *time.Time     `json:"sourceTs"`
	Fields    map[string]any `json:"fields"`
	Props     map[string]any `json:"props"`
}

// GetObjectProvenance returns cell-level provenance for every property the caller is permitted to read
// in plaintext. Any redacted, cell-masked, or Cipher-encrypted property is strictly omitted so neither
// actors nor timestamps can leak through provenance metadata.
func (s *Service) GetObjectProvenance(ctx context.Context, c Caller, version *int64, typ, pk string) (*ObjectProvenanceResponse, error) {
	ctx = s.withBranchMain(callerCtx(ctx, c))
	view, ontVer, err := s.Get(ctx, c, version, typ, pk)
	if err != nil {
		return nil, err
	}
	ont, err := s.ontology(ctx, &ontVer)
	if err != nil {
		return nil, err
	}
	ot, err := objectType(ont, typ)
	if err != nil {
		return nil, err
	}

	// Build strict deny set: redacted (clearance / markings / visibleToRelation / maskingPolicy) + Cipher + vector.
	blocked := make(map[string]bool, len(view.Redacted)+len(view.CipherFields))
	for _, r := range view.Redacted {
		blocked[r] = true
	}
	for k := range view.CipherFields {
		blocked[k] = true
	}
	for pn, p := range ot.Properties {
		if p == nil || p.Cipher != nil || p.Type.Base == spec.TVector {
			blocked[pn] = true
		}
	}

	// Collect optional history snapshots and live row provenance metadata.
	var snapshots []objstore.ObjectSnapshot
	if ahs, ok := s.Store.(AliasHistoryStore); ok {
		if snaps, herr := ahs.ListObjectHistoryForTypes(ctx, ont.APIName, ot.AllAPINames(), pk, 200); herr == nil {
			snapshots = snaps
		}
	} else if hs, ok := s.Store.(HistoryStore); ok {
		if snaps, herr := hs.ListObjectHistory(ctx, ont.APIName, typ, pk, 200); herr == nil {
			snapshots = snaps
		}
	}
	var rowMeta *objstore.ObjectRowProvenanceMeta
	if ps, ok := s.Store.(ProvenanceMetaStore); ok && ot.HasMaterializedTable() {
		if rm, merr := ps.GetObjectRowProvenanceMeta(ctx, ont, typ, pk); merr == nil {
			rowMeta = rm
		}
	}

	// Pre-parse _pipeline_props and _source_states.
	pipelineByProp := map[string]parsedPipelinePropMeta{}
	sourceByProp := map[string]struct {
		sourceID string
		ts       *time.Time
	}{}
	if rowMeta != nil {
		for propName, raw := range rowMeta.PipelineProps {
			var pm parsedPipelinePropMeta
			if json.Unmarshal(raw, &pm) == nil && pm.PipelineID != "" {
				pipelineByProp[propName] = pm
				continue
			}
			var pid string
			if json.Unmarshal(raw, &pid) == nil && pid != "" {
				pipelineByProp[propName] = parsedPipelinePropMeta{PipelineID: pid}
			}
		}
		for srcID, raw := range rowMeta.SourceStates {
			var st parsedSourceState
			if json.Unmarshal(raw, &st) == nil {
				id := srcID
				if st.SourceID != "" {
					id = st.SourceID
				}
				ts := st.UpdatedAt
				if ts == nil {
					ts = st.SourceTS
				}
				for fn := range st.Fields {
					cur, exists := sourceByProp[fn]
					if !exists || (ts != nil && (cur.ts == nil || ts.After(*cur.ts))) {
						sourceByProp[fn] = struct {
							sourceID string
							ts       *time.Time
						}{sourceID: id, ts: ts}
					}
				}
				for fn := range st.Props {
					cur, exists := sourceByProp[fn]
					if !exists || (ts != nil && (cur.ts == nil || ts.After(*cur.ts))) {
						sourceByProp[fn] = struct {
							sourceID string
							ts       *time.Time
						}{sourceID: id, ts: ts}
					}
				}
			}
		}
	}

	defaultSourceID := ""
	if dss := ot.EffectiveDatasources(); len(dss) > 0 {
		defaultSourceID = dss[0].EffectiveID(0)
	}

	// Check active Scenario overlay modifications for this object.
	var scenItem *objstore.ScenarioObjectOverlay
	if ov := objstore.ScenarioOverlayFromContext(ctx); ov != nil {
		if byPK := ov.Objects[typ]; byPK != nil {
			if item, ok := byPK[pk]; ok {
				cp := item
				scenItem = &cp
			}
		}
	}

	out := make(map[string]PropertyProvenance, len(ot.PropertyOrder))
	for _, pn := range ot.PropertyOrder {
		p := ot.Properties[pn]
		if p == nil || blocked[pn] || p.IsDerived() {
			continue
		}
		if scenItem != nil && !scenItem.Deleted {
			if _, ok := scenItem.FullProps[pn]; ok {
				if scenItem.Op == objstore.OpCreate || (scenItem.PropsDelta != nil && func() bool { _, h := scenItem.PropsDelta[pn]; return h }()) {
					out[pn] = PropertyProvenance{
						Source:  "ACTION",
						Actor:   c.ID,
						Version: view.Version,
					}
					continue
				}
			}
		}

		// 1. Check newest-first obj_history snapshot that changed pn (or created/synced the row).
		if prov, found := provenanceFromSnapshots(snapshots, pn, pipelineByProp, sourceByProp, defaultSourceID); found {
			out[pn] = prov
			continue
		}

		// 2. Fallback to live row system columns (_edited_props, _pipeline_props, _source_states, _source_ts).
		if rowMeta != nil {
			if ts, edited := rowMeta.EditedProps[pn]; edited {
				tCopy := ts.UTC()
				out[pn] = PropertyProvenance{
					Source:    "ACTION",
					Version:   view.Version,
					UpdatedAt: &tCopy,
				}
				continue
			}
			if pm, isPipe := pipelineByProp[pn]; isPipe {
				ts := pm.UpdatedAt
				if ts == nil && !rowMeta.UpdatedAt.IsZero() {
					u := rowMeta.UpdatedAt.UTC()
					ts = &u
				}
				out[pn] = PropertyProvenance{
					Source:     "PIPELINE",
					PipelineID: pm.PipelineID,
					Version:    view.Version,
					UpdatedAt:  ts,
				}
				continue
			}
			if ss, hasSrc := sourceByProp[pn]; hasSrc {
				ts := ss.ts
				if ts == nil {
					ts = rowMeta.SourceTS
				}
				if ts == nil && !rowMeta.UpdatedAt.IsZero() {
					u := rowMeta.UpdatedAt.UTC()
					ts = &u
				}
				out[pn] = PropertyProvenance{
					Source:    "DATASOURCE",
					SourceID:  ss.sourceID,
					Version:   view.Version,
					UpdatedAt: ts,
				}
				continue
			}
			if len(rowMeta.PipelineIDs) > 0 {
				u := rowMeta.UpdatedAt.UTC()
				out[pn] = PropertyProvenance{
					Source:     "PIPELINE",
					PipelineID: rowMeta.PipelineIDs[len(rowMeta.PipelineIDs)-1],
					Version:    view.Version,
					UpdatedAt:  &u,
				}
				continue
			}
			if defaultSourceID != "" || rowMeta.SourceTS != nil {
				ts := rowMeta.SourceTS
				if ts == nil && !rowMeta.UpdatedAt.IsZero() {
					u := rowMeta.UpdatedAt.UTC()
					ts = &u
				}
				out[pn] = PropertyProvenance{
					Source:    "DATASOURCE",
					SourceID:  defaultSourceID,
					Version:   view.Version,
					UpdatedAt: ts,
				}
				continue
			}
			if !rowMeta.UpdatedAt.IsZero() {
				u := rowMeta.UpdatedAt.UTC()
				out[pn] = PropertyProvenance{
					Source:    "ACTION",
					Version:   view.Version,
					UpdatedAt: &u,
				}
				continue
			}
		}

		// Final fallback for action-only / in-memory store objects without snapshots.
		if defaultSourceID != "" {
			out[pn] = PropertyProvenance{
				Source:   "DATASOURCE",
				SourceID: defaultSourceID,
				Version:  view.Version,
			}
		} else {
			out[pn] = PropertyProvenance{
				Source:  "ACTION",
				Version: view.Version,
			}
		}
	}

	return &ObjectProvenanceResponse{
		Ontology:        ont.APIName,
		OntologyVersion: ontVer,
		ObjectType:      ot.APIName,
		PK:              view.PK,
		Version:         view.Version,
		Properties:      out,
	}, nil
}

func provenanceFromSnapshots(
	snapshots []objstore.ObjectSnapshot,
	prop string,
	pipelineByProp map[string]parsedPipelinePropMeta,
	sourceByProp map[string]struct {
		sourceID string
		ts       *time.Time
	},
	defaultSourceID string,
) (PropertyProvenance, bool) {
	for _, sn := range snapshots {
		if sn.Op == "DELETE" {
			continue
		}
		matched := slices.Contains(sn.ChangedFields, prop)
		if !matched && len(sn.ChangedFields) == 0 && (sn.Op == "CREATE" || sn.Op == "SYNC") {
			if _, ok := sn.AfterProps[prop]; ok {
				matched = true
			}
		}
		if !matched {
			continue
		}
		ts := sn.RecordedAt.UTC()
		src := strings.ToUpper(strings.TrimSpace(sn.Source))
		switch src {
		case "PIPELINE":
			pid := sn.Actor
			if pm, ok := pipelineByProp[prop]; ok && pm.PipelineID != "" {
				pid = pm.PipelineID
			}
			return PropertyProvenance{
				Source:     "PIPELINE",
				Actor:      sn.Actor,
				PipelineID: pid,
				Version:    sn.Version,
				UpdatedAt:  &ts,
			}, true
		case "DATASOURCE":
			if pm, ok := pipelineByProp[prop]; ok && pm.PipelineID != "" && (pm.UpdatedAt == nil || !pm.UpdatedAt.Before(ts)) {
				return PropertyProvenance{
					Source:     "PIPELINE",
					Actor:      sn.Actor,
					PipelineID: pm.PipelineID,
					Version:    sn.Version,
					UpdatedAt:  &ts,
				}, true
			}
			srcID := defaultSourceID
			if ss, ok := sourceByProp[prop]; ok && ss.sourceID != "" {
				srcID = ss.sourceID
			} else if strings.HasPrefix(sn.Actor, "datasource:") {
				srcID = strings.TrimPrefix(sn.Actor, "datasource:")
			} else if sn.Actor != "" && !strings.HasPrefix(sn.Actor, "user:") {
				srcID = sn.Actor
			}
			return PropertyProvenance{
				Source:    "DATASOURCE",
				SourceID:  srcID,
				Version:   sn.Version,
				UpdatedAt: &ts,
			}, true
		default: // ACTION, SCENARIO_COMMIT, MIGRATION
			return PropertyProvenance{
				Source:    "ACTION",
				Actor:     sn.Actor,
				ActionRID: sn.ActionRID,
				Version:   sn.Version,
				UpdatedAt: &ts,
			}, true
		}
	}
	return PropertyProvenance{}, false
}
