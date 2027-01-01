package objstore

import (
	"context"
	"crypto/rand"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"sort"
	"sync"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/acme/ontology/internal/platform/exactjson"
	"github.com/acme/ontology/internal/spec"
	"github.com/acme/ontology/internal/tenant"
)

// Scenario lifecycle statuses.
const (
	ScenarioOpen            = "OPEN"
	ScenarioPendingApproval = "PENDING_APPROVAL"
	ScenarioCommitted       = "COMMITTED"
	ScenarioDiscarded       = "DISCARDED"
	ScenarioSchemaOutdated  = "SCHEMA_OUTDATED"
	ScenarioBranchMerged    = "BRANCH_MERGED"
)

// Scenario visibility levels and collaborative share roles.
const (
	ScenarioVisibilityPrivate = "PRIVATE"
	ScenarioVisibilityShared  = "SHARED"
	ScenarioVisibilityOrg     = "ORG"

	ScenarioRoleViewer      = "VIEWER"
	ScenarioRoleContributor = "CONTRIBUTOR"
	ScenarioRoleOwner       = "OWNER"
)

var (
	// ErrScenarioNotFound indicates an unknown scenario_id or ontology mismatch.
	ErrScenarioNotFound = errors.New("scenario not found")
	// ErrScenarioState indicates an invalid lifecycle transition (e.g. mutating a COMMITTED scenario).
	ErrScenarioState = errors.New("scenario state conflict")
)

// ScenarioMeta is the header row in edits.scenario.
type ScenarioMeta struct {
	ScenarioID           string     `json:"scenarioId"`
	Ontology             string     `json:"ontology"`
	BranchName           string     `json:"branchName,omitempty"`
	ParentScenarioID     string     `json:"parentScenarioId,omitempty"`
	ParentOntology       string     `json:"parentOntology,omitempty"`
	IsCrossOntologyChild bool       `json:"isCrossOntologyChild,omitempty"`
	Visibility           string     `json:"visibility,omitempty"` // PRIVATE (default) | SHARED | ORG
	BaseOntologyVer      int64      `json:"baseOntologyVersion"`
	Name                 string     `json:"name"`
	Description          string     `json:"description,omitempty"`
	Status               string     `json:"status"`
	CreatedBy            string     `json:"createdBy"`
	ApprovedBy           string     `json:"approvedBy,omitempty"`
	CommitActionRID      string     `json:"commitActionRid,omitempty"`
	CreatedAt            time.Time  `json:"createdAt"`
	UpdatedAt            time.Time  `json:"updatedAt"`
	CommittedAt          *time.Time `json:"committedAt,omitempty"`
}

// ScenarioShare grants collaborative access to a Scenario for a USER or GROUP.
type ScenarioShare struct {
	ID          string    `json:"id"`
	OrgID       string    `json:"orgId,omitempty"`
	ScenarioID  string    `json:"scenarioId"`
	SubjectType string    `json:"subjectType"` // USER | GROUP
	SubjectID   string    `json:"subjectId"`
	Role        string    `json:"role"` // VIEWER | CONTRIBUTOR | OWNER
	GrantedBy   string    `json:"grantedBy"`
	CreatedAt   time.Time `json:"createdAt"`
}

// ScenarioActionEntry records one simulated action invocation inside a Scenario (edits.scenario_action).
type ScenarioActionEntry struct {
	Seq            int64           `json:"seq"`
	ScenarioID     string          `json:"scenarioId"`
	ActionRID      string          `json:"actionRid"`
	ActionType     string          `json:"actionType"`
	ActorID        string          `json:"actorId"`
	OnBehalfOf     string          `json:"onBehalfOf,omitempty"` // the user an agent staged it for
	Parameters     map[string]any  `json:"parameters"`
	Edits          []Edit          `json:"edits"`
	PlannedEffects json.RawMessage `json:"plannedEffects,omitempty"`
	// RequiresApproval is the action's approval.when evaluated while staging; nil when unknown.
	RequiresApproval *bool     `json:"requiresApproval,omitempty"`
	CreatedAt        time.Time `json:"createdAt"`
}

// ScenarioObjectOverlay captures one simulated object state in a Copy-on-Write Scenario sandbox.
type ScenarioObjectOverlay struct {
	ObjectType  string         `json:"objectType"`
	ObjectPK    string         `json:"objectPk"`
	BaseVersion int64          `json:"baseVersion"`
	SimVersion  int64          `json:"simVersion"`
	Op          EditOp         `json:"op"` // CREATE | MODIFY | DELETE
	BaseProps   map[string]any `json:"baseProps,omitempty"`
	PropsDelta  map[string]any `json:"propsDelta,omitempty"`
	FullProps   map[string]any `json:"fullProps,omitempty"`
	Deleted     bool           `json:"deleted"`
	// Markings are the instance markings of the simulated object: the baseline object's, or the ones an action in
	// the scenario set (MarkingsSet). Reads add those the baseline object has by now.
	Markings    []string `json:"markings,omitempty"`
	MarkingsSet bool     `json:"markingsSet,omitempty"`
}

// EffectiveBaseProps returns the captured baseline property snapshot when the object was first touched,
// falling back to non-delta properties from FullProps for overlays created before base_props existed.
func (ov ScenarioObjectOverlay) EffectiveBaseProps() map[string]any {
	if len(ov.BaseProps) > 0 {
		return cloneProps(ov.BaseProps)
	}
	if len(ov.FullProps) == 0 {
		return map[string]any{}
	}
	out := make(map[string]any, len(ov.FullProps))
	for k, v := range ov.FullProps {
		if _, inDelta := ov.PropsDelta[k]; !inDelta {
			out[k] = v
		}
	}
	return out
}

// ScenarioLinkOverlay captures one simulated M:N link edit in a Copy-on-Write Scenario sandbox.
type ScenarioLinkOverlay struct {
	LinkType string         `json:"linkType"`
	FromPK   string         `json:"fromPk"`
	ToPK     string         `json:"toPk"`
	Op       EditOp         `json:"op"` // LINK | UPDATE_LINK | UNLINK
	Props    map[string]any `json:"props,omitempty"`
}

// ScenarioOverlay holds all Copy-on-Write object and link overlays for one Scenario.
type ScenarioOverlay struct {
	ScenarioID string
	Objects    map[string]map[string]ScenarioObjectOverlay // objectType -> pk -> overlay
	Links      map[string][]ScenarioLinkOverlay            // linkType -> overlays
}

// Clone returns a deep copy of ScenarioOverlay.
func (o *ScenarioOverlay) Clone() *ScenarioOverlay {
	if o == nil {
		return &ScenarioOverlay{
			Objects: map[string]map[string]ScenarioObjectOverlay{},
			Links:   map[string][]ScenarioLinkOverlay{},
		}
	}
	out := &ScenarioOverlay{
		ScenarioID: o.ScenarioID,
		Objects:    make(map[string]map[string]ScenarioObjectOverlay, len(o.Objects)),
		Links:      make(map[string][]ScenarioLinkOverlay, len(o.Links)),
	}
	for typ, m := range o.Objects {
		cp := make(map[string]ScenarioObjectOverlay, len(m))
		for pk, ov := range m {
			ov.BaseProps = cloneProps(ov.BaseProps)
			ov.PropsDelta = cloneProps(ov.PropsDelta)
			ov.FullProps = cloneProps(ov.FullProps)
			ov.Markings = slices.Clone(ov.Markings)
			cp[pk] = ov
		}
		out.Objects[typ] = cp
	}
	for lt, list := range o.Links {
		cp := make([]ScenarioLinkOverlay, len(list))
		copy(cp, list)
		out.Links[lt] = cp
	}
	return out
}

// TouchedTypes returns sorted objectType apiNames present in the overlay.
func (o *ScenarioOverlay) TouchedTypes() []string {
	if o == nil || len(o.Objects) == 0 {
		return nil
	}
	out := make([]string, 0, len(o.Objects))
	for typ, m := range o.Objects {
		if len(m) > 0 {
			out = append(out, typ)
		}
	}
	sort.Strings(out)
	return out
}

// TouchedLinks returns sorted linkType apiNames present in the overlay.
func (o *ScenarioOverlay) TouchedLinks() []string {
	if o == nil || len(o.Links) == 0 {
		return nil
	}
	out := make([]string, 0, len(o.Links))
	for lt, list := range o.Links {
		if len(list) > 0 {
			out = append(out, lt)
		}
	}
	sort.Strings(out)
	return out
}

// ScenarioRecord bundles Scenario metadata, ordered simulated actions, and coalesced overlays.
type ScenarioRecord struct {
	Meta    ScenarioMeta
	Actions []ScenarioActionEntry
	Overlay *ScenarioOverlay
}

// ScenarioStore persists Copy-on-Write Scenario sandboxes.
type ScenarioStore interface {
	CreateScenario(ctx context.Context, meta ScenarioMeta) (*ScenarioMeta, error)
	ListScenarios(ctx context.Context, ontology, createdBy string) ([]ScenarioMeta, error)
	ListVisibleScenarios(ctx context.Context, ontology, userID string, groups []string, includeAll bool) ([]ScenarioMeta, error)
	GetScenario(ctx context.Context, ontology, scenarioID string) (*ScenarioRecord, error)
	AppendScenarioAction(ctx context.Context, ontology, scenarioID string, entry ScenarioActionEntry, objOverlays []ScenarioObjectOverlay, linkOverlays []ScenarioLinkOverlay) (*ScenarioActionEntry, error)
	AppendScenarioActionSerial(ctx context.Context, ont *spec.CompiledOntology, scenarioID string, entry ScenarioActionEntry, baseline map[ObjectRef]*Object) (*ScenarioActionEntry, error)
	AppendScenarioBatchSerial(ctx context.Context, ont *spec.CompiledOntology, scenarioID string, entries []ScenarioActionEntry, baseline map[ObjectRef]*Object) ([]ScenarioActionEntry, error)
	UpdateScenarioStatus(ctx context.Context, ontology, scenarioID string, expectStatuses []string, newStatus, approvedBy, commitActionRID string) (*ScenarioMeta, error)
	UpdateScenarioBaseVersion(ctx context.Context, ontology, scenarioID string, expectVer, newVer int64) (*ScenarioMeta, error)
	ListScenarioShares(ctx context.Context, ontology, scenarioID string) ([]ScenarioShare, error)
	UpsertScenarioShare(ctx context.Context, ontology string, share ScenarioShare) (*ScenarioShare, error)
	DeleteScenarioShare(ctx context.Context, ontology, scenarioID, shareID string) error
	UpdateScenarioVisibility(ctx context.Context, ontology, scenarioID, visibility string) (*ScenarioMeta, error)
	ForkScenario(ctx context.Context, ontology, parentScenarioID string, childMeta ScenarioMeta) (*ScenarioMeta, error)
	// RemoveScenarioAction deletes the step seq and replaces the overlays, and the steps in later, with what they are
	// without it. It fails with ErrScenarioState unless the scenario still has exactly the steps in expect.
	RemoveScenarioAction(ctx context.Context, ontology, scenarioID string, seq int64, expect []int64, later []ScenarioActionEntry, overlay *ScenarioOverlay) (*ScenarioRecord, error)
	SaveRebasedScenario(ctx context.Context, ontology, scenarioID string, expectBaseOntVer int64, steps []ScenarioActionEntry, overlay *ScenarioOverlay) (*ScenarioRecord, error)
	EnsureCrossOntologyChildScenario(ctx context.Context, parent ScenarioMeta, targetOntology string, targetBaseVer int64) (*ScenarioRecord, error)
	ListCrossOntologyChildScenarios(ctx context.Context, parentOntology, parentScenarioID string) ([]*ScenarioRecord, error)
	GetCrossOntologyChildScenario(ctx context.Context, parentScenarioID, targetOntology string) (*ScenarioRecord, error)
}

type scenarioOverlayCtxKey struct{}

// WithScenarioOverlay attaches a Copy-on-Write ScenarioOverlay to ctx for subsequent Store reads/queries.
func WithScenarioOverlay(ctx context.Context, ov *ScenarioOverlay) context.Context {
	if ov == nil {
		return ctx
	}
	return context.WithValue(ctx, scenarioOverlayCtxKey{}, ov)
}

// WithoutScenarioOverlay strips any active ScenarioOverlay from ctx so baseline reads bypass Scenario edits.
func WithoutScenarioOverlay(ctx context.Context) context.Context {
	if ctx == nil {
		return context.Background()
	}
	return context.WithValue(ctx, scenarioOverlayCtxKey{}, (*ScenarioOverlay)(nil))
}

// ScenarioOverlayFromContext returns the active ScenarioOverlay attached to ctx, or nil.
func ScenarioOverlayFromContext(ctx context.Context) *ScenarioOverlay {
	if ctx == nil {
		return nil
	}
	ov, _ := ctx.Value(scenarioOverlayCtxKey{}).(*ScenarioOverlay)
	return ov
}

// NewScenarioID generates a unique scenario resource identifier.
func NewScenarioID() string {
	var b [16]byte
	_, _ = rand.Read(b[:])
	b[6] = (b[6] & 0x0f) | 0x40
	b[8] = (b[8] & 0x3f) | 0x80
	return fmt.Sprintf("ri.scenario.%x-%x-%x-%x-%x", b[0:4], b[4:6], b[6:8], b[8:10], b[10:])
}

func cloneProps(m map[string]any) map[string]any {
	if m == nil {
		return nil
	}
	out := make(map[string]any, len(m))
	for k, v := range m {
		out[k] = v
	}
	return out
}

// OverlayToObject materializes a live *Object from a non-deleted ScenarioObjectOverlay.
func OverlayToObject(ov ScenarioObjectOverlay) *Object {
	if ov.Deleted {
		return nil
	}
	return &Object{
		Ref:     ObjectRef{Type: ov.ObjectType, PK: ov.ObjectPK},
		RID:     fmt.Sprintf("ri.scenario-object.%s.%s", ov.ObjectType, ov.ObjectPK),
		Version: ov.SimVersion,
		Props:   cloneProps(ov.FullProps),

		Markings: slices.Clone(ov.Markings),
	}
}

// overlayOn is OverlayToObject with the markings base, the same object outside the scenario, has by now.
func overlayOn(ov ScenarioObjectOverlay, base *Object) *Object {
	o := OverlayToObject(ov)
	if o != nil && base != nil {
		o.Markings = append(o.Markings, base.Markings...)
		slices.Sort(o.Markings)
		o.Markings = slices.Compact(o.Markings)
	}
	return o
}

// OverlayGetMany merges baseline GetMany results with ov for in-memory ObjectLoader/Store implementations.
func OverlayGetMany(base map[ObjectRef]*Object, ov *ScenarioOverlay, refs []ObjectRef) map[ObjectRef]*Object {
	out := make(map[ObjectRef]*Object, len(refs))
	for k, v := range base {
		out[k] = v
	}
	if ov == nil {
		return out
	}
	for _, r := range refs {
		if byPK, ok := ov.Objects[r.Type]; ok {
			if item, touched := byPK[r.PK]; touched {
				if item.Deleted {
					delete(out, r)
				} else {
					out[r] = overlayOn(item, base[r])
				}
			}
		}
	}
	return out
}

// OverlaySlice merges a baseline slice of objects of typ with ov, sorted by PK.
func OverlaySlice(base []*Object, ov *ScenarioOverlay, typ string) []*Object {
	if ov == nil || len(ov.Objects[typ]) == 0 {
		return base
	}
	byPK := ov.Objects[typ]
	out := make([]*Object, 0, len(base)+len(byPK))
	touchedBase := make(map[string]*Object, len(byPK))
	for _, o := range base {
		if _, touched := byPK[o.Ref.PK]; touched {
			touchedBase[o.Ref.PK] = o
		} else {
			out = append(out, o)
		}
	}
	for pk, item := range byPK {
		if !item.Deleted {
			out = append(out, overlayOn(item, touchedBase[pk]))
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Ref.PK < out[j].Ref.PK })
	return out
}

// normalizeScenarioChanges converts string-encoded geopoint/geoshape values (e.g. from string
// action parameters) into canonical map representations so Scenario CoW overlays match baseline reads.
func normalizeScenarioChanges(ot *spec.ObjectType, changes map[string]any) (map[string]any, error) {
	out := cloneProps(changes)
	if out == nil || ot == nil {
		return out, nil
	}
	for k, v := range out {
		if v == nil {
			continue
		}
		p := ot.Properties[k]
		if p == nil {
			continue
		}
		switch p.Type.Base {
		case spec.TGeoPoint:
			gp, err := ParseGeoPointValue(v)
			if err != nil {
				return nil, fmt.Errorf("%w: property %q: %v", ErrInvalidValue, k, err)
			}
			out[k] = map[string]any{"lat": gp.Lat, "lon": gp.Lon}
		case spec.TGeoShape:
			gs, err := ParseGeoShapeValue(v)
			if err != nil {
				return nil, fmt.Errorf("%w: property %q: %v", ErrInvalidValue, k, err)
			}
			out[k] = gs.ToMap()
		}
	}
	return out, nil
}

// FoldScenarioEdits folds a batch of validated action edits onto prev (using baseline objects for
// first-time touches so BaseVersion reflects the untouched baseline _version) and returns the dirty
// object overlays, dirty M:N link overlays, and updated ScenarioOverlay.
func FoldScenarioEdits(ont *spec.CompiledOntology, prev *ScenarioOverlay, edits []Edit, baseline map[ObjectRef]*Object) ([]ScenarioObjectOverlay, []ScenarioLinkOverlay, *ScenarioOverlay, error) {
	next := prev.Clone()
	if next.Objects == nil {
		next.Objects = map[string]map[string]ScenarioObjectOverlay{}
	}
	if next.Links == nil {
		next.Links = map[string][]ScenarioLinkOverlay{}
	}
	dirtyObjKeys := map[ObjectRef]bool{}
	dirtyLinkKeys := map[string]ScenarioLinkOverlay{}

	// markings is nil unless the edit sets them.
	applyModifyInternal := func(ref ObjectRef, changes map[string]any, markings *[]string) error {
		normChanges, err := normalizeScenarioChanges(ont.ObjectTypes[ref.Type], changes)
		if err != nil {
			return err
		}
		changes = normChanges
		byPK := next.Objects[ref.Type]
		if byPK == nil {
			byPK = map[string]ScenarioObjectOverlay{}
			next.Objects[ref.Type] = byPK
		}
		if cur, ok := byPK[ref.PK]; ok {
			if cur.Deleted {
				return fmt.Errorf("%w: %s", ErrNotFound, ref)
			}
			if cur.PropsDelta == nil {
				cur.PropsDelta = map[string]any{}
			}
			if cur.FullProps == nil {
				cur.FullProps = map[string]any{}
			}
			for k, v := range changes {
				cur.PropsDelta[k] = v
				cur.FullProps[k] = v
			}
			if markings != nil {
				cur.Markings, cur.MarkingsSet = nonNilStrings(*markings), true
			}
			cur.SimVersion++
			byPK[ref.PK] = cur
			dirtyObjKeys[ref] = true
			return nil
		}
		base := baseline[ref]
		if base == nil || base.Deleted {
			return fmt.Errorf("%w: %s", ErrNotFound, ref)
		}
		full := cloneProps(base.Props)
		if full == nil {
			full = map[string]any{}
		}
		delta := make(map[string]any, len(changes))
		for k, v := range changes {
			delta[k] = v
			full[k] = v
		}
		item := ScenarioObjectOverlay{
			ObjectType:  ref.Type,
			ObjectPK:    ref.PK,
			BaseVersion: base.Version,
			SimVersion:  base.Version + 1,
			Op:          OpModify,
			BaseProps:   cloneProps(base.Props),
			PropsDelta:  delta,
			FullProps:   full,
			Deleted:     false,
			Markings:    slices.Clone(base.Markings),
		}
		if markings != nil {
			item.Markings, item.MarkingsSet = nonNilStrings(*markings), true
		}
		byPK[ref.PK] = item
		dirtyObjKeys[ref] = true
		return nil
	}

	for _, ed := range edits {
		switch ed.Op {
		case OpCreate:
			ot := ont.ObjectTypes[ed.Ref.Type]
			if ot == nil {
				return nil, nil, nil, fmt.Errorf("%w: %s", ErrUnknownType, ed.Ref.Type)
			}
			byPK := next.Objects[ed.Ref.Type]
			if byPK == nil {
				byPK = map[string]ScenarioObjectOverlay{}
				next.Objects[ed.Ref.Type] = byPK
			}
			var baseVer int64
			var simVer int64 = 1
			if cur, touched := byPK[ed.Ref.PK]; touched {
				if !cur.Deleted {
					return nil, nil, nil, fmt.Errorf("%w: %s", ErrAlreadyExists, ed.Ref)
				}
				if !ot.AllowsPKReuse() {
					return nil, nil, nil, fmt.Errorf("%w: %w: %s", ErrAlreadyExists, ErrPKReuseForbidden, ed.Ref)
				}
				baseVer = cur.BaseVersion
				simVer = cur.SimVersion + 1
			} else if base := baseline[ed.Ref]; base != nil && !base.Deleted {
				return nil, nil, nil, fmt.Errorf("%w: %s", ErrAlreadyExists, ed.Ref)
			}
			pkVal, err := pkToValue(ot.Properties[ot.PrimaryKey], ed.Ref.PK)
			if err != nil {
				return nil, nil, nil, err
			}
			normChanges, err := normalizeScenarioChanges(ot, ed.Changes)
			if err != nil {
				return nil, nil, nil, err
			}
			full := cloneProps(normChanges)
			if full == nil {
				full = map[string]any{}
			}
			full[ot.PrimaryKey] = pkVal
			delta := cloneProps(normChanges)
			if delta == nil {
				delta = map[string]any{}
			}
			byPK[ed.Ref.PK] = ScenarioObjectOverlay{
				ObjectType:  ed.Ref.Type,
				ObjectPK:    ed.Ref.PK,
				BaseVersion: baseVer,
				SimVersion:  simVer,
				Op:          OpCreate,
				PropsDelta:  delta,
				FullProps:   full,
				Deleted:     false,
				Markings:    nonNilStrings(ed.Markings),
				MarkingsSet: ed.SetMarkings || len(ed.Markings) > 0,
			}
			dirtyObjKeys[ed.Ref] = true

		case OpModify:
			var markings *[]string
			if ed.SetMarkings {
				markings = &ed.Markings
			}
			if err := applyModifyInternal(ed.Ref, ed.Changes, markings); err != nil {
				return nil, nil, nil, err
			}

		case OpDelete:
			byPK := next.Objects[ed.Ref.Type]
			if byPK == nil {
				byPK = map[string]ScenarioObjectOverlay{}
				next.Objects[ed.Ref.Type] = byPK
			}
			if cur, touched := byPK[ed.Ref.PK]; touched {
				if cur.Deleted {
					return nil, nil, nil, fmt.Errorf("%w: %s", ErrNotFound, ed.Ref)
				}
				cur.Deleted = true
				cur.SimVersion++
				if cur.BaseVersion > 0 {
					cur.Op = OpDelete
				}
				byPK[ed.Ref.PK] = cur
				dirtyObjKeys[ed.Ref] = true
				continue
			}
			base := baseline[ed.Ref]
			if base == nil || base.Deleted {
				return nil, nil, nil, fmt.Errorf("%w: %s", ErrNotFound, ed.Ref)
			}
			byPK[ed.Ref.PK] = ScenarioObjectOverlay{
				ObjectType:  ed.Ref.Type,
				ObjectPK:    ed.Ref.PK,
				BaseVersion: base.Version,
				SimVersion:  base.Version + 1,
				Op:          OpDelete,
				BaseProps:   cloneProps(base.Props),
				FullProps:   cloneProps(base.Props),
				Deleted:     true,
				Markings:    slices.Clone(base.Markings),
			}
			dirtyObjKeys[ed.Ref] = true

		case OpLink, OpUpdateLink, OpUnlink:
			lt := ont.LinkTypes[ed.LinkType]
			if lt == nil {
				return nil, nil, nil, fmt.Errorf("%w: link type %q", ErrUnknownType, ed.LinkType)
			}
			if isManyToMany(lt) {
				lov := ScenarioLinkOverlay{
					LinkType: ed.LinkType,
					FromPK:   ed.Ref.PK,
					ToPK:     ed.Target.PK,
					Op:       ed.Op,
					Props:    cloneProps(ed.Changes),
				}
				list := next.Links[ed.LinkType]
				replaced := false
				for i := range list {
					if list[i].FromPK == lov.FromPK && list[i].ToPK == lov.ToPK {
						if lov.Op == OpUpdateLink && list[i].Op != OpUnlink {
							merged := cloneProps(list[i].Props)
							if merged == nil {
								merged = map[string]any{}
							}
							for k, v := range lov.Props {
								merged[k] = v
							}
							lov.Props = merged
						}
						list[i] = lov
						replaced = true
						break
					}
				}
				if !replaced {
					list = append(list, lov)
				}
				next.Links[ed.LinkType] = list
				dirtyLinkKeys[lov.LinkType+"|"+lov.FromPK+"|"+lov.ToPK] = lov
				continue
			}
			holder, target := ed.Ref, ed.Target
			if !fkHolderIsFrom(lt) {
				holder, target = target, holder
			}
			fkProp := lt.ForeignKey.Property
			if ed.Op == OpLink {
				hot := ont.ObjectTypes[holder.Type]
				v, err := pkToValue(hot.Properties[fkProp], target.PK)
				if err != nil {
					return nil, nil, nil, err
				}
				if err := applyModifyInternal(holder, map[string]any{fkProp: v}, nil); err != nil {
					return nil, nil, nil, err
				}
			} else {
				// Verify the FK holder currently points to target.PK before unlinking.
				var curFK any
				if cur, touched := next.Objects[holder.Type][holder.PK]; touched && !cur.Deleted {
					curFK = cur.FullProps[fkProp]
				} else if base := baseline[holder]; base != nil && !base.Deleted {
					curFK = base.Props[fkProp]
				} else {
					return nil, nil, nil, fmt.Errorf("%w: %s", ErrNotFound, holder)
				}
				if curFK == nil || pkString(curFK) != target.PK {
					return nil, nil, nil, fmt.Errorf("%w: link %s %s -> %s", ErrNotFound, lt.APIName, ed.Ref, ed.Target)
				}
				if err := applyModifyInternal(holder, map[string]any{fkProp: nil}, nil); err != nil {
					return nil, nil, nil, err
				}
			}
		}
	}

	dirtyObjs := make([]ScenarioObjectOverlay, 0, len(dirtyObjKeys))
	for ref := range dirtyObjKeys {
		dirtyObjs = append(dirtyObjs, next.Objects[ref.Type][ref.PK])
	}
	sort.Slice(dirtyObjs, func(i, j int) bool {
		if dirtyObjs[i].ObjectType != dirtyObjs[j].ObjectType {
			return dirtyObjs[i].ObjectType < dirtyObjs[j].ObjectType
		}
		return dirtyObjs[i].ObjectPK < dirtyObjs[j].ObjectPK
	})

	dirtyLinks := make([]ScenarioLinkOverlay, 0, len(dirtyLinkKeys))
	for _, lov := range dirtyLinkKeys {
		dirtyLinks = append(dirtyLinks, lov)
	}
	sort.Slice(dirtyLinks, func(i, j int) bool {
		if dirtyLinks[i].LinkType != dirtyLinks[j].LinkType {
			return dirtyLinks[i].LinkType < dirtyLinks[j].LinkType
		}
		if dirtyLinks[i].FromPK != dirtyLinks[j].FromPK {
			return dirtyLinks[i].FromPK < dirtyLinks[j].FromPK
		}
		return dirtyLinks[i].ToPK < dirtyLinks[j].ToPK
	})
	return dirtyObjs, dirtyLinks, next, nil
}

// CoalesceScenarioEdits converts a ScenarioOverlay into the minimal deterministic Edit batch for
// atomic commit against obj.*, carrying ExpectedVersion = BaseVersion for optimistic concurrency checks.
func CoalesceScenarioEdits(ont *spec.CompiledOntology, ov *ScenarioOverlay) []Edit {
	if ov == nil {
		return nil
	}
	var creates, modifies, links, deletes []Edit
	for _, typ := range ov.TouchedTypes() {
		byPK := ov.Objects[typ]
		pks := make([]string, 0, len(byPK))
		for pk := range byPK {
			pks = append(pks, pk)
		}
		sort.Strings(pks)
		ot := ont.ObjectTypes[typ]
		for _, pk := range pks {
			item := byPK[pk]
			ref := ObjectRef{Type: typ, PK: pk}
			switch {
			case item.Op == OpCreate && item.Deleted && item.BaseVersion == 0:
				// Created and subsequently deleted inside the scenario -> net no-op on baseline.
				continue
			case item.Deleted:
				deletes = append(deletes, Edit{
					Op:              OpDelete,
					Ref:             ref,
					ExpectedVersion: item.BaseVersion,
				})
			case item.Op == OpCreate:
				changes := cloneProps(item.FullProps)
				if ot != nil {
					delete(changes, ot.PrimaryKey)
				}
				if item.BaseVersion > 0 {
					// Deleted a live baseline row and recreated its PK inside the scenario.
					creates = append(creates,
						Edit{Op: OpDelete, Ref: ref, ExpectedVersion: item.BaseVersion},
						Edit{Op: OpCreate, Ref: ref, Changes: changes, Markings: item.Markings, SetMarkings: item.MarkingsSet},
					)
				} else {
					creates = append(creates, Edit{Op: OpCreate, Ref: ref, Changes: changes, Markings: item.Markings, SetMarkings: item.MarkingsSet})
				}
			case item.Op == OpModify:
				changes := cloneProps(item.PropsDelta)
				if ot != nil {
					delete(changes, ot.PrimaryKey)
				}
				if len(changes) > 0 || item.MarkingsSet {
					ed := Edit{Op: OpModify, Ref: ref, Changes: changes, ExpectedVersion: item.BaseVersion}
					if item.MarkingsSet {
						ed.Markings, ed.SetMarkings = item.Markings, true
					}
					modifies = append(modifies, ed)
				}
			}
		}
	}
	for _, ltName := range ov.TouchedLinks() {
		lt := ont.LinkTypes[ltName]
		if lt == nil {
			continue
		}
		list := append([]ScenarioLinkOverlay(nil), ov.Links[ltName]...)
		sort.Slice(list, func(i, j int) bool {
			if list[i].FromPK != list[j].FromPK {
				return list[i].FromPK < list[j].FromPK
			}
			return list[i].ToPK < list[j].ToPK
		})
		for _, l := range list {
			links = append(links, Edit{
				Op:       l.Op,
				LinkType: l.LinkType,
				Ref:      ObjectRef{Type: lt.From.ObjectType, PK: l.FromPK},
				Target:   ObjectRef{Type: lt.To.ObjectType, PK: l.ToPK},
			})
		}
	}
	out := make([]Edit, 0, len(creates)+len(modifies)+len(links)+len(deletes))
	out = append(out, creates...)
	out = append(out, modifies...)
	out = append(out, links...)
	out = append(out, deletes...)
	return out
}

// ---------- PostgreSQL ScenarioStore ----------

// PGScenarioStore implements ScenarioStore over edits.scenario* tables (migration 000013).
type PGScenarioStore struct {
	DB interface {
		DB
		Begin(ctx context.Context) (pgx.Tx, error)
	}
}

// CreateScenario inserts a new OPEN scenario row.
func (s *PGScenarioStore) CreateScenario(ctx context.Context, meta ScenarioMeta) (*ScenarioMeta, error) {
	if meta.ScenarioID == "" {
		meta.ScenarioID = NewScenarioID()
	}
	if meta.Status == "" {
		meta.Status = ScenarioOpen
	}
	meta.Visibility = normalizeScenarioVisibility(meta.Visibility)
	meta.BranchName = tenant.NormalizeBranch(meta.BranchName)
	orgID := tenant.OrgFrom(ctx)
	var parentPtr *string
	if meta.ParentScenarioID != "" {
		parentPtr = &meta.ParentScenarioID
	}
	var approvedBy, commitRID *string
	err := s.DB.QueryRow(ctx, `
		INSERT INTO edits.scenario (org_id, scenario_id, ontology, branch_name, parent_scenario_id, parent_ontology, is_cross_ontology_child, visibility, base_ontology_ver, name, description, status, created_by)
		VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11, $12, $13)
		RETURNING created_at, updated_at, approved_by, commit_action_rid, committed_at`,
		orgID, meta.ScenarioID, meta.Ontology, meta.BranchName, parentPtr, meta.ParentOntology, meta.IsCrossOntologyChild, meta.Visibility, meta.BaseOntologyVer, meta.Name, meta.Description, meta.Status, meta.CreatedBy,
	).Scan(&meta.CreatedAt, &meta.UpdatedAt, &approvedBy, &commitRID, &meta.CommittedAt)
	if err != nil {
		return nil, err
	}
	if approvedBy != nil {
		meta.ApprovedBy = *approvedBy
	}
	if commitRID != nil {
		meta.CommitActionRID = *commitRID
	}
	return &meta, nil
}

// ListScenarios lists scenarios in ontology; when createdBy != "", filters to that creator.
func (s *PGScenarioStore) ListScenarios(ctx context.Context, ontology, createdBy string) ([]ScenarioMeta, error) {
	orgID := tenant.OrgFrom(ctx)
	var (
		rows pgx.Rows
		err  error
	)
	if createdBy != "" {
		rows, err = s.DB.Query(ctx, `
			SELECT scenario_id, ontology, branch_name, parent_scenario_id, parent_ontology, is_cross_ontology_child, visibility, base_ontology_ver, name, description, status, created_by,
			       approved_by, commit_action_rid, created_at, updated_at, committed_at
			FROM edits.scenario
			WHERE org_id = $1 AND ontology = $2 AND created_by = $3 AND is_cross_ontology_child = FALSE
			ORDER BY created_at DESC`, orgID, ontology, createdBy)
	} else {
		rows, err = s.DB.Query(ctx, `
			SELECT scenario_id, ontology, branch_name, parent_scenario_id, parent_ontology, is_cross_ontology_child, visibility, base_ontology_ver, name, description, status, created_by,
			       approved_by, commit_action_rid, created_at, updated_at, committed_at
			FROM edits.scenario
			WHERE org_id = $1 AND ontology = $2 AND is_cross_ontology_child = FALSE
			ORDER BY created_at DESC`, orgID, ontology)
	}
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []ScenarioMeta{}
	for rows.Next() {
		m, err := scanScenarioMeta(rows.Scan)
		if err != nil {
			return nil, err
		}
		out = append(out, m)
	}
	return out, rows.Err()
}

func scanScenarioMeta(scan func(dest ...any) error) (ScenarioMeta, error) {
	var m ScenarioMeta
	var parentID, approvedBy, commitRID *string
	err := scan(&m.ScenarioID, &m.Ontology, &m.BranchName, &parentID, &m.ParentOntology, &m.IsCrossOntologyChild, &m.Visibility, &m.BaseOntologyVer, &m.Name, &m.Description, &m.Status,
		&m.CreatedBy, &approvedBy, &commitRID, &m.CreatedAt, &m.UpdatedAt, &m.CommittedAt)
	if err != nil {
		return ScenarioMeta{}, err
	}
	m.BranchName = tenant.NormalizeBranch(m.BranchName)
	m.Visibility = normalizeScenarioVisibility(m.Visibility)
	if parentID != nil {
		m.ParentScenarioID = *parentID
	}
	if approvedBy != nil {
		m.ApprovedBy = *approvedBy
	}
	if commitRID != nil {
		m.CommitActionRID = *commitRID
	}
	return m, nil
}

// GetScenario loads scenario metadata, action log, and coalesced object/link overlays.
func (s *PGScenarioStore) GetScenario(ctx context.Context, ontology, scenarioID string) (*ScenarioRecord, error) {
	orgID := tenant.OrgFrom(ctx)
	meta, err := scanScenarioMeta(s.DB.QueryRow(ctx, `
		SELECT scenario_id, ontology, branch_name, parent_scenario_id, parent_ontology, is_cross_ontology_child, visibility, base_ontology_ver, name, description, status, created_by,
		       approved_by, commit_action_rid, created_at, updated_at, committed_at
		FROM edits.scenario
		WHERE org_id = $1 AND ontology = $2 AND scenario_id = $3`, orgID, ontology, scenarioID).Scan)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, ErrScenarioNotFound
	}
	if err != nil {
		return nil, err
	}

	arows, err := s.DB.Query(ctx, `
		SELECT seq, scenario_id, action_rid, action_type, actor_id, on_behalf_of, parameters::text, edits::text, planned_effects::text, requires_approval, created_at
		FROM edits.scenario_action
		WHERE org_id = $1 AND scenario_id = $2
		ORDER BY seq ASC`, orgID, scenarioID)
	if err != nil {
		return nil, err
	}
	var actions []ScenarioActionEntry
	for arows.Next() {
		var e ScenarioActionEntry
		var rawParams, rawEdits, rawEffects string
		if err := arows.Scan(&e.Seq, &e.ScenarioID, &e.ActionRID, &e.ActionType, &e.ActorID, &e.OnBehalfOf, &rawParams, &rawEdits, &rawEffects, &e.RequiresApproval, &e.CreatedAt); err != nil {
			arows.Close()
			return nil, err
		}
		_ = exactjson.Unmarshal([]byte(rawParams), &e.Parameters)
		_ = exactjson.Unmarshal([]byte(rawEdits), &e.Edits)
		if rawEffects != "" && rawEffects != "[]" {
			e.PlannedEffects = json.RawMessage(rawEffects)
		}
		actions = append(actions, e)
	}
	arows.Close()
	if err := arows.Err(); err != nil {
		return nil, err
	}

	ov := &ScenarioOverlay{
		ScenarioID: scenarioID,
		Objects:    map[string]map[string]ScenarioObjectOverlay{},
		Links:      map[string][]ScenarioLinkOverlay{},
	}
	orows, err := s.DB.Query(ctx, `
		SELECT object_type, object_pk, base_version, sim_version, op, base_props::text, props_delta::text, full_props::text, deleted, markings, markings_set
		FROM edits.scenario_object_overlay
		WHERE org_id = $1 AND scenario_id = $2`, orgID, scenarioID)
	if err != nil {
		return nil, err
	}
	for orows.Next() {
		var item ScenarioObjectOverlay
		var opStr, rawBase, rawDelta, rawFull string
		if err := orows.Scan(&item.ObjectType, &item.ObjectPK, &item.BaseVersion, &item.SimVersion, &opStr, &rawBase, &rawDelta, &rawFull, &item.Deleted, &item.Markings, &item.MarkingsSet); err != nil {
			orows.Close()
			return nil, err
		}
		item.Op = EditOp(opStr)
		if rawBase != "" && rawBase != "{}" {
			_ = exactjson.Unmarshal([]byte(rawBase), &item.BaseProps)
		}
		_ = exactjson.Unmarshal([]byte(rawDelta), &item.PropsDelta)
		_ = exactjson.Unmarshal([]byte(rawFull), &item.FullProps)
		if ov.Objects[item.ObjectType] == nil {
			ov.Objects[item.ObjectType] = map[string]ScenarioObjectOverlay{}
		}
		ov.Objects[item.ObjectType][item.ObjectPK] = item
	}
	orows.Close()
	if err := orows.Err(); err != nil {
		return nil, err
	}

	lrows, err := s.DB.Query(ctx, `
		SELECT link_type, from_pk, to_pk, op, props
		FROM edits.scenario_link_overlay
		WHERE org_id = $1 AND scenario_id = $2
		ORDER BY link_type, from_pk, to_pk`, orgID, scenarioID)
	if err != nil {
		return nil, err
	}
	for lrows.Next() {
		var item ScenarioLinkOverlay
		var opStr string
		var propsRaw []byte
		if err := lrows.Scan(&item.LinkType, &item.FromPK, &item.ToPK, &opStr, &propsRaw); err != nil {
			lrows.Close()
			return nil, err
		}
		item.Op = EditOp(opStr)
		if len(propsRaw) > 0 && string(propsRaw) != "{}" && string(propsRaw) != "null" {
			_ = exactjson.Unmarshal(propsRaw, &item.Props)
		}
		ov.Links[item.LinkType] = append(ov.Links[item.LinkType], item)
	}
	lrows.Close()
	if err := lrows.Err(); err != nil {
		return nil, err
	}

	return &ScenarioRecord{Meta: meta, Actions: actions, Overlay: ov}, nil
}

// AppendScenarioAction atomically locks an OPEN scenario, appends entry, and upserts overlays.
func (s *PGScenarioStore) AppendScenarioAction(ctx context.Context, ontology, scenarioID string, entry ScenarioActionEntry, objOverlays []ScenarioObjectOverlay, linkOverlays []ScenarioLinkOverlay) (*ScenarioActionEntry, error) {
	tx, err := s.DB.Begin(ctx)
	if err != nil {
		return nil, err
	}
	defer func() { _ = tx.Rollback(ctx) }()
	if err := tenant.ApplyTx(ctx, tx); err != nil {
		return nil, err
	}

	orgID := tenant.OrgFrom(ctx)
	var status string
	err = tx.QueryRow(ctx, `SELECT status FROM edits.scenario WHERE org_id = $1 AND ontology = $2 AND scenario_id = $3 FOR UPDATE`, orgID, ontology, scenarioID).Scan(&status)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, ErrScenarioNotFound
	}
	if err != nil {
		return nil, err
	}
	if status != ScenarioOpen {
		return nil, fmt.Errorf("%w: scenario is %s, want OPEN", ErrScenarioState, status)
	}

	paramsJSON, err := json.Marshal(nonNilMap(entry.Parameters))
	if err != nil {
		return nil, err
	}
	editsJSON, err := json.Marshal(entry.Edits)
	if err != nil {
		return nil, err
	}
	effectsJSON := []byte("[]")
	if len(entry.PlannedEffects) > 0 {
		effectsJSON = entry.PlannedEffects
	}
	entry.ScenarioID = scenarioID
	err = tx.QueryRow(ctx, `
		INSERT INTO edits.scenario_action (org_id, scenario_id, action_rid, action_type, actor_id, parameters, edits, planned_effects, on_behalf_of, requires_approval)
		VALUES ($1, $2, $3, $4, $5, $6::jsonb, $7::jsonb, $8::jsonb, $9, $10)
		RETURNING seq, created_at`,
		orgID, scenarioID, entry.ActionRID, entry.ActionType, entry.ActorID, string(paramsJSON), string(editsJSON), string(effectsJSON), entry.OnBehalfOf, entry.RequiresApproval,
	).Scan(&entry.Seq, &entry.CreatedAt)
	if err != nil {
		return nil, err
	}

	for _, item := range objOverlays {
		baseJSON, err := json.Marshal(nonNilMap(item.BaseProps))
		if err != nil {
			return nil, err
		}
		deltaJSON, err := json.Marshal(nonNilMap(item.PropsDelta))
		if err != nil {
			return nil, err
		}
		fullJSON, err := json.Marshal(nonNilMap(item.FullProps))
		if err != nil {
			return nil, err
		}
		_, err = tx.Exec(ctx, `
			INSERT INTO edits.scenario_object_overlay
				(org_id, scenario_id, object_type, object_pk, base_version, sim_version, op, base_props, props_delta, full_props, deleted, markings, markings_set, updated_at)
			VALUES ($1, $2, $3, $4, $5, $6, $7, $8::jsonb, $9::jsonb, $10::jsonb, $11, $12, $13, now())
			ON CONFLICT (scenario_id, object_type, object_pk) DO UPDATE SET
				base_version = EXCLUDED.base_version,
				sim_version  = EXCLUDED.sim_version,
				op           = EXCLUDED.op,
				base_props   = EXCLUDED.base_props,
				props_delta  = EXCLUDED.props_delta,
				full_props   = EXCLUDED.full_props,
				deleted      = EXCLUDED.deleted,
				markings     = EXCLUDED.markings,
				markings_set = EXCLUDED.markings_set,
				updated_at   = now()`,
			orgID, scenarioID, item.ObjectType, item.ObjectPK, item.BaseVersion, item.SimVersion,
			string(item.Op), string(baseJSON), string(deltaJSON), string(fullJSON), item.Deleted, nonNilStrings(item.Markings), item.MarkingsSet)
		if err != nil {
			return nil, err
		}
	}

	for _, lov := range linkOverlays {
		propsJSON, _ := json.Marshal(lov.Props)
		if len(propsJSON) == 0 || string(propsJSON) == "null" {
			propsJSON = []byte("{}")
		}
		_, err = tx.Exec(ctx, `
			INSERT INTO edits.scenario_link_overlay (org_id, scenario_id, link_type, from_pk, to_pk, op, props, updated_at)
			VALUES ($1, $2, $3, $4, $5, $6, $7::jsonb, now())
			ON CONFLICT (scenario_id, link_type, from_pk, to_pk) DO UPDATE SET
				op = EXCLUDED.op, props = EXCLUDED.props, updated_at = now()`,
			orgID, scenarioID, lov.LinkType, lov.FromPK, lov.ToPK, string(lov.Op), string(propsJSON))
		if err != nil {
			return nil, err
		}
	}

	if _, err := tx.Exec(ctx, `UPDATE edits.scenario SET updated_at = now() WHERE org_id = $1 AND scenario_id = $2`, orgID, scenarioID); err != nil {
		return nil, err
	}
	if err := tx.Commit(ctx); err != nil {
		return nil, err
	}
	return &entry, nil
}

// UpdateScenarioStatus transitions status guarded by expectStatuses.
func (s *PGScenarioStore) UpdateScenarioStatus(ctx context.Context, ontology, scenarioID string, expectStatuses []string, newStatus, approvedBy, commitActionRID string) (*ScenarioMeta, error) {
	orgID := tenant.OrgFrom(ctx)
	var appPtr, cidPtr *string
	if approvedBy != "" {
		appPtr = &approvedBy
	}
	if commitActionRID != "" {
		cidPtr = &commitActionRID
	}
	meta, err := scanScenarioMeta(s.DB.QueryRow(ctx, `
		UPDATE edits.scenario
		SET status = $4,
		    approved_by = COALESCE($5, approved_by),
		    commit_action_rid = COALESCE($6, commit_action_rid),
		    updated_at = now(),
		    committed_at = CASE WHEN $4 = 'COMMITTED' THEN now() ELSE committed_at END
		WHERE org_id = $1 AND ontology = $2 AND scenario_id = $3 AND status = ANY($7::text[])
		RETURNING scenario_id, ontology, branch_name, parent_scenario_id, parent_ontology, is_cross_ontology_child, visibility, base_ontology_ver, name, description, status, created_by,
		          approved_by, commit_action_rid, created_at, updated_at, committed_at`,
		orgID, ontology, scenarioID, newStatus, appPtr, cidPtr, expectStatuses).Scan)
	if errors.Is(err, pgx.ErrNoRows) {
		var cur string
		cerr := s.DB.QueryRow(ctx, `SELECT status FROM edits.scenario WHERE org_id = $1 AND ontology = $2 AND scenario_id = $3`, orgID, ontology, scenarioID).Scan(&cur)
		if errors.Is(cerr, pgx.ErrNoRows) {
			return nil, ErrScenarioNotFound
		}
		if cerr != nil {
			return nil, cerr
		}
		return nil, fmt.Errorf("%w: scenario is %s", ErrScenarioState, cur)
	}
	if err != nil {
		return nil, err
	}
	return &meta, nil
}

// UpdateScenarioBaseVersion advances base_ontology_ver after explicit user confirmation. Whether the steps need
// approval was decided under the old version and becomes unknown. When upgrading a BRANCH_MERGED scenario,
// branch_name is promoted to 'main' and status returns to OPEN.
func (s *PGScenarioStore) UpdateScenarioBaseVersion(ctx context.Context, ontology, scenarioID string, expectVer, newVer int64) (*ScenarioMeta, error) {
	orgID := tenant.OrgFrom(ctx)
	meta, err := scanScenarioMeta(s.DB.QueryRow(ctx, `
		WITH upgraded AS (
			UPDATE edits.scenario_action a SET requires_approval = NULL
			FROM edits.scenario s
			WHERE s.org_id = $1 AND s.ontology = $2 AND s.scenario_id = $3 AND s.base_ontology_ver = $4
			  AND s.status IN ('OPEN', 'PENDING_APPROVAL', 'BRANCH_MERGED') AND a.org_id = s.org_id AND a.scenario_id = s.scenario_id
		)
		UPDATE edits.scenario
		SET base_ontology_ver = $5,
		    branch_name = CASE WHEN status = 'BRANCH_MERGED' THEN 'main' ELSE branch_name END,
		    status = CASE WHEN status = 'BRANCH_MERGED' THEN 'OPEN' ELSE status END,
		    updated_at = now()
		WHERE org_id = $1 AND ontology = $2 AND scenario_id = $3 AND base_ontology_ver = $4
		  AND status IN ('OPEN', 'PENDING_APPROVAL', 'BRANCH_MERGED')
		RETURNING scenario_id, ontology, branch_name, parent_scenario_id, parent_ontology, is_cross_ontology_child, visibility, base_ontology_ver, name, description, status, created_by,
		          approved_by, commit_action_rid, created_at, updated_at, committed_at`,
		orgID, ontology, scenarioID, expectVer, newVer).Scan)
	if errors.Is(err, pgx.ErrNoRows) {
		var cur string
		cerr := s.DB.QueryRow(ctx, `SELECT status FROM edits.scenario WHERE org_id = $1 AND ontology = $2 AND scenario_id = $3`, orgID, ontology, scenarioID).Scan(&cur)
		if errors.Is(cerr, pgx.ErrNoRows) {
			return nil, ErrScenarioNotFound
		}
		if cerr != nil {
			return nil, cerr
		}
		return nil, fmt.Errorf("%w: scenario is %s", ErrScenarioState, cur)
	}
	if err != nil {
		return nil, err
	}
	return &meta, nil
}

func nonNilMap(m map[string]any) map[string]any {
	if m == nil {
		return map[string]any{}
	}
	return m
}

// ---------- In-Memory ScenarioStore ----------

// MemScenarioStore is a thread-safe in-memory ScenarioStore for fast unit tests.
type MemScenarioStore struct {
	mu      sync.Mutex
	records map[string]*ScenarioRecord
	shares  map[string][]ScenarioShare // scenarioID -> shares
	nextSeq int64
}

// NewMemScenarioStore allocates an empty MemScenarioStore.
func NewMemScenarioStore() *MemScenarioStore {
	return &MemScenarioStore{
		records: map[string]*ScenarioRecord{},
		shares:  map[string][]ScenarioShare{},
	}
}

func (m *MemScenarioStore) CreateScenario(_ context.Context, meta ScenarioMeta) (*ScenarioMeta, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if meta.ScenarioID == "" {
		meta.ScenarioID = NewScenarioID()
	}
	if meta.Status == "" {
		meta.Status = ScenarioOpen
	}
	meta.Visibility = normalizeScenarioVisibility(meta.Visibility)
	meta.BranchName = tenant.NormalizeBranch(meta.BranchName)
	now := time.Now().UTC()
	meta.CreatedAt = now
	meta.UpdatedAt = now
	m.records[meta.ScenarioID] = &ScenarioRecord{
		Meta: meta,
		Overlay: &ScenarioOverlay{
			ScenarioID: meta.ScenarioID,
			Objects:    map[string]map[string]ScenarioObjectOverlay{},
			Links:      map[string][]ScenarioLinkOverlay{},
		},
	}
	cp := meta
	return &cp, nil
}

func (m *MemScenarioStore) ListScenarios(_ context.Context, ontology, createdBy string) ([]ScenarioMeta, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	out := []ScenarioMeta{}
	for _, r := range m.records {
		if r.Meta.Ontology != ontology || r.Meta.IsCrossOntologyChild {
			continue
		}
		if createdBy != "" && r.Meta.CreatedBy != createdBy {
			continue
		}
		out = append(out, r.Meta)
	}
	sort.Slice(out, func(i, j int) bool {
		if !out[i].CreatedAt.Equal(out[j].CreatedAt) {
			return out[i].CreatedAt.After(out[j].CreatedAt)
		}
		return out[i].ScenarioID < out[j].ScenarioID
	})
	return out, nil
}

func (m *MemScenarioStore) GetScenario(_ context.Context, ontology, scenarioID string) (*ScenarioRecord, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	r := m.records[scenarioID]
	if r == nil || r.Meta.Ontology != ontology {
		return nil, ErrScenarioNotFound
	}
	actions := make([]ScenarioActionEntry, len(r.Actions))
	for i, a := range r.Actions {
		a.Parameters = cloneProps(a.Parameters)
		a.Edits = append([]Edit(nil), a.Edits...)
		if len(a.PlannedEffects) > 0 {
			a.PlannedEffects = append(json.RawMessage(nil), a.PlannedEffects...)
		}
		actions[i] = a
	}
	return &ScenarioRecord{
		Meta:    r.Meta,
		Actions: actions,
		Overlay: r.Overlay.Clone(),
	}, nil
}

func (m *MemScenarioStore) AppendScenarioAction(_ context.Context, ontology, scenarioID string, entry ScenarioActionEntry, objOverlays []ScenarioObjectOverlay, linkOverlays []ScenarioLinkOverlay) (*ScenarioActionEntry, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	r := m.records[scenarioID]
	if r == nil || r.Meta.Ontology != ontology {
		return nil, ErrScenarioNotFound
	}
	if r.Meta.Status != ScenarioOpen {
		return nil, fmt.Errorf("%w: scenario is %s, want OPEN", ErrScenarioState, r.Meta.Status)
	}
	m.nextSeq++
	entry.Seq = m.nextSeq
	entry.ScenarioID = scenarioID
	entry.CreatedAt = time.Now().UTC()
	entryCp := entry
	entryCp.Parameters = cloneProps(entry.Parameters)
	entryCp.Edits = append([]Edit(nil), entry.Edits...)
	if len(entry.PlannedEffects) > 0 {
		entryCp.PlannedEffects = append(json.RawMessage(nil), entry.PlannedEffects...)
	}
	r.Actions = append(r.Actions, entryCp)

	for _, item := range objOverlays {
		if r.Overlay.Objects[item.ObjectType] == nil {
			r.Overlay.Objects[item.ObjectType] = map[string]ScenarioObjectOverlay{}
		}
		cp := item
		cp.PropsDelta = cloneProps(item.PropsDelta)
		cp.FullProps = cloneProps(item.FullProps)
		r.Overlay.Objects[item.ObjectType][item.ObjectPK] = cp
	}
	for _, lov := range linkOverlays {
		list := r.Overlay.Links[lov.LinkType]
		replaced := false
		for i := range list {
			if list[i].FromPK == lov.FromPK && list[i].ToPK == lov.ToPK {
				list[i] = lov
				replaced = true
				break
			}
		}
		if !replaced {
			list = append(list, lov)
		}
		r.Overlay.Links[lov.LinkType] = list
	}
	r.Meta.UpdatedAt = entry.CreatedAt
	return &entry, nil
}

func (m *MemScenarioStore) UpdateScenarioStatus(_ context.Context, ontology, scenarioID string, expectStatuses []string, newStatus, approvedBy, commitActionRID string) (*ScenarioMeta, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	r := m.records[scenarioID]
	if r == nil || r.Meta.Ontology != ontology {
		return nil, ErrScenarioNotFound
	}
	match := false
	for _, st := range expectStatuses {
		if r.Meta.Status == st {
			match = true
			break
		}
	}
	if !match {
		return nil, fmt.Errorf("%w: scenario is %s", ErrScenarioState, r.Meta.Status)
	}
	now := time.Now().UTC()
	r.Meta.Status = newStatus
	if approvedBy != "" {
		r.Meta.ApprovedBy = approvedBy
	}
	if commitActionRID != "" {
		r.Meta.CommitActionRID = commitActionRID
	}
	r.Meta.UpdatedAt = now
	if newStatus == ScenarioCommitted {
		r.Meta.CommittedAt = &now
	}
	cp := r.Meta
	return &cp, nil
}

func (m *MemScenarioStore) UpdateScenarioBaseVersion(_ context.Context, ontology, scenarioID string, expectVer, newVer int64) (*ScenarioMeta, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	r := m.records[scenarioID]
	if r == nil || r.Meta.Ontology != ontology {
		return nil, ErrScenarioNotFound
	}
	if r.Meta.Status != ScenarioOpen && r.Meta.Status != ScenarioPendingApproval && r.Meta.Status != ScenarioBranchMerged {
		return nil, fmt.Errorf("%w: scenario is %s", ErrScenarioState, r.Meta.Status)
	}
	if r.Meta.BaseOntologyVer != expectVer {
		return nil, fmt.Errorf("%w: base ontology version changed concurrently (%d != %d)", ErrScenarioState, r.Meta.BaseOntologyVer, expectVer)
	}
	r.Meta.BaseOntologyVer = newVer
	if r.Meta.Status == ScenarioBranchMerged {
		r.Meta.BranchName = tenant.DefaultBranch
		r.Meta.Status = ScenarioOpen
	}
	for i := range r.Actions {
		r.Actions[i].RequiresApproval = nil
	}
	r.Meta.UpdatedAt = time.Now().UTC()
	cp := r.Meta
	return &cp, nil
}
