// Package query serves object reads (Spec §8.3): single objects, link traversal, filtered and
// sorted object sets, and aggregations — all with object-level permissions and property redaction.
//
// Permission model:
//   - Object types with an authz block are filtered through the "viewer" relation; an object the
//     caller may not view behaves exactly like a missing one. Searches, link traversals and
//     aggregations use the caller's visible set from OpenFGA ListObjects in SQL when it is small
//     and complete (push-down), and one Check per candidate otherwise (see visibility.go).
//   - Properties above the caller's clearance are returned as null and listed in __redacted.
//   - A filter, sort or aggregation may not reference a property above the caller's clearance
//     (otherwise its value could be inferred from which objects match).
package query

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"net/http"
	"sort"
	"strings"
	"sync"

	"golang.org/x/sync/singleflight"

	"github.com/acme/ontology/internal/action"
	"github.com/acme/ontology/internal/attachment"
	"github.com/acme/ontology/internal/audit"
	"github.com/acme/ontology/internal/auth"
	"github.com/acme/ontology/internal/authz"
	"github.com/acme/ontology/internal/compassguard"
	"github.com/acme/ontology/internal/media"
	"github.com/acme/ontology/internal/notify"
	"github.com/acme/ontology/internal/objstore"
	"github.com/acme/ontology/internal/platform/apperr"
	"github.com/acme/ontology/internal/platform/metrics"
	"github.com/acme/ontology/internal/search"
	"github.com/acme/ontology/internal/secrets"
	"github.com/acme/ontology/internal/serviceprincipal"
	"github.com/acme/ontology/internal/spec"
	"github.com/acme/ontology/internal/tenant"
	"github.com/acme/ontology/internal/webhook"
	"github.com/jackc/pgx/v5/pgxpool"
)

// Limits.
const (
	MaxPageSize = 1000
	// MaxScan bounds how many candidate rows a permission-filtered search or aggregation reads.
	MaxScan = 10000
	// MaxAggregateObjects bounds aggregations over authz-protected object types, which must
	// list visible objects first.
	MaxAggregateObjects = 10000
)

// Caller is the authenticated principal making a request.
type Caller struct {
	ID                 string
	OrgID              string
	Kind               string // USER | AGENT | SERVICE
	OnBehalfOf         string
	Groups             []string
	Roles              []string
	Clearance          string
	Markings           []string
	DeclassifyMarkings []string
	Purpose            string
	AuthorizedPurposes []string
	PurposeOntologies  map[string][]string
	RequestedPurpose   string
	EmergencySessionID string
	Email              string
	Department         string
	Attributes         map[string]any
}

// AuthorizedPurposesForOntology returns the caller's verified active PBAC purposes permitted for ontology.
func (c Caller) AuthorizedPurposesForOntology(ontology string) []string {
	list := c.AuthorizedPurposes
	if len(list) == 0 && strings.TrimSpace(c.Purpose) != "" {
		list = []string{strings.TrimSpace(c.Purpose)}
	}
	if len(list) == 0 {
		return nil
	}
	if len(c.PurposeOntologies) == 0 || ontology == "" {
		return authz.NormalizePurposes(list)
	}
	out := make([]string, 0, len(list))
	for _, code := range authz.NormalizePurposes(list) {
		allowed := c.PurposeOntologies[code]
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

func (s *Service) checkObjectTypePurpose(ont *spec.CompiledOntology, c Caller, ot *spec.ObjectType) error {
	if ot == nil || (!ot.RequirePurpose && len(ot.AllowedPurposes) == 0) {
		return nil
	}
	ontName := ""
	if ont != nil {
		ontName = ont.APIName
	}
	active := c.AuthorizedPurposesForOntology(ontName)
	if ok, _ := authz.ObjectTypePermittedByPurpose(ot, active); ok {
		return nil
	}
	msg := fmt.Sprintf("object type %q requires an authorized compliance purpose (%s)", ot.APIName, auth.HeaderPurpose)
	if len(ot.AllowedPurposes) > 0 {
		msg = fmt.Sprintf("object type %q requires an authorized compliance purpose in %v (%s)", ot.APIName, ot.AllowedPurposes, auth.HeaderPurpose)
	}
	details := map[string]any{
		"objectType":      ot.APIName,
		"allowedPurposes": ot.AllowedPurposes,
	}
	if c.RequestedPurpose != "" {
		details["requestedPurpose"] = c.RequestedPurpose
	}
	return apperr.New(http.StatusForbidden, "PURPOSE_REQUIRED", "%s", msg).WithDetails(details)
}

// ActorContext builds the ABAC attribute view for declarative Restricted Views.
func (c Caller) ActorContext() authz.ActorContext {
	id := c.ID
	if c.OnBehalfOf != "" {
		id = c.OnBehalfOf
	}
	return authz.ActorContext{
		ID:         id,
		OrgID:      c.OrgID,
		Email:      c.Email,
		Department: c.Department,
		Groups:     c.Groups,
		Roles:      c.Roles,
		Attributes: c.Attributes,
	}
}

// callerCtx binds the caller's tenant org, CBAC markings, and Restricted View SQL pushdown
// onto ctx so direct Service callers get the same SQL isolation as HTTP requests.
func callerCtx(ctx context.Context, c Caller) context.Context {
	if c.OrgID != "" {
		ctx = tenant.WithOrg(ctx, c.OrgID)
	}
	if _, has := objstore.CallerMarkingsFrom(ctx); len(c.Markings) > 0 || !has {
		ctx = objstore.WithCallerMarkings(ctx, c.Markings)
	}
	actor := c.ActorContext()
	ctx = withVirtualActor(ctx, actor)
	ctx = objstore.WithRestrictedViewCompiler(ctx, func(
		ot *spec.ObjectType,
		colFn func(string) (string, *spec.Property, error),
		argFn func(any, string) string,
	) (string, error) {
		sqlExpr, _, _, err := authz.CompileRestrictedViewSQL(ot, actor, colFn, argFn)
		return sqlExpr, err
	})
	ctx = objstore.WithPropertyMaskCompiler(ctx, func(
		ot *spec.ObjectType,
		prop *spec.Property,
		colFn func(string) (string, *spec.Property, error),
		argFn func(any, string) string,
	) (string, error) {
		if prop != nil && (prop.RequirePurpose || len(prop.AllowedPurposes) > 0) {
			if !authz.PropertyPermittedByPurpose(prop, c.AuthorizedPurposesForOntology("")) {
				return "FALSE", nil
			}
		}
		sqlExpr, _, _, err := authz.CompilePropertyMaskingSQL(ot, prop, actor, colFn, argFn)
		return sqlExpr, err
	})
	return ctx
}

// OntologySource resolves compiled ontologies (satisfied by *omsclient.Cache).
type OntologySource interface {
	Active(ctx context.Context) (*spec.CompiledOntology, error)
	Get(ctx context.Context, version int64) (*spec.CompiledOntology, error)
}

// Store is the object storage used by the service (satisfied by *objstore.Store).
type Store interface {
	GetMany(ctx context.Context, ont *spec.CompiledOntology, refs []objstore.ObjectRef) (map[objstore.ObjectRef]*objstore.Object, error)
	Links(ctx context.Context, ont *spec.CompiledOntology, from objstore.ObjectRef, nav string, limit int) ([]*objstore.Object, error)
	Search(ctx context.Context, ont *spec.CompiledOntology, typ string, q objstore.SearchQuery) ([]*objstore.Object, bool, error)
	Aggregate(ctx context.Context, ont *spec.CompiledOntology, typ string, q objstore.AggQuery) ([]objstore.AggRow, bool, error)
}

// SetStore is the SQL-native extension implemented by *objstore.Store (scoped derived reads,
// UNION ALL interface queries, and composable ObjectSet algebra).
type SetStore interface {
	GetManyScoped(ctx context.Context, ont *spec.CompiledOntology, refs []objstore.ObjectRef, vis objstore.VisMap) (map[objstore.ObjectRef]*objstore.Object, error)
	LinksScoped(ctx context.Context, ont *spec.CompiledOntology, from objstore.ObjectRef, nav string, limit int, vis objstore.VisMap) ([]*objstore.Object, error)
	InterfaceSearch(ctx context.Context, ont *spec.CompiledOntology, iface string, q objstore.InterfaceSearchQuery) ([]*objstore.Object, *objstore.Position, error)
	InterfaceAggregate(ctx context.Context, ont *spec.CompiledOntology, iface string, q objstore.InterfaceAggQuery) ([]objstore.AggRow, bool, error)
	ObjectSetSearch(ctx context.Context, ont *spec.CompiledOntology, q objstore.ObjectSetSearchQuery) ([]*objstore.Object, *objstore.Position, error)
	ObjectSetAggregate(ctx context.Context, ont *spec.CompiledOntology, q objstore.ObjectSetAggQuery) ([]objstore.AggRow, bool, error)
}

// Service answers object queries.
type Service struct {
	Ontologies OntologySource
	Store      Store
	Authz      authz.Authorizer
	// Clearances enforces property-level sensitivity redaction.
	Clearances authz.Clearances

	// CipherStore and CipherLicenses mask Cipher-protected properties on read and serve
	// single-field audited decryption via POST /objects/{type}/{pk}/cipher/{prop}/decrypt.
	CipherStore    *secrets.Store
	CipherLicenses CipherLicenseResolver

	// WritebackStatus reads per-object external writeback sync status (edits.object_writeback_status).
	WritebackStatus WritebackStatusStore

	// Visible enables permission push-down (nil: one Check per candidate object).
	Visible *authz.VisibleSets

	// FGAModel and DirectTuples enable two-phase relational OpenFGA scope push-down in SQL,
	// eliminating the 10k ListObjects ceiling when permissions derive from upper scopes such as bases.
	FGAModel     *authz.Model
	DirectTuples authz.DirectTupleReader

	// AuditGroups see all zero-copy virtual [Log] action run objects; everyone else sees only their own.
	AuditGroups []string

	// ObjectSets stores temporary 24h-TTL ObjectSet handles (lazy-defaults to in-memory when nil).
	ObjectSets ObjectSetStore
	Exports    ExportStore
	memSetsMu  sync.Mutex
	memSets    *MemObjectSetStore
	memExports *MemExportStore
	// Outbox powers Live ObjectSet SSE subscriptions (/objectSets/{id}/watch).
	Outbox OutboxWatcher
	// EventStreamPool and ServicePrincipals power inbound EventSubscription CloudEvents 1.0 SSE / Pull / Ack streams.
	EventStreamPool   *pgxpool.Pool
	ServicePrincipals serviceprincipal.Resolver

	// OpenSearch, Embedder, PgVector, and Reranker enable TextSearch/SemanticSearch/HybridSearch (Spec 4.2);
	// when OpenSearch is nil, PgVector + EmbedderRouter provide built-in PostgreSQL pgvector search.
	OpenSearch       *search.Client
	Embedder         search.Embedder
	PgVector         *search.PgVectorSink
	Reranker         search.Reranker
	searchIndexes    searchIndexes
	EmbedderRouter   *media.EmbedderRouter
	Media            *media.Store
	Vision           *media.VisionExtractor
	ActionServiceURL string

	// Attachments serves two-phase S3 attachment upload presigning and authorization-gated downloads.
	Attachments *attachment.Manager
	// ReportBlobs overrides S3 blob storage for scheduled Live Report PDF snapshots (falls back to Attachments.Blobs).
	ReportBlobs attachment.BlobStorage
	// RecipientAuth resolves active IAM users and their real-time groups, roles, clearance, and CBAC markings
	// during per-recipient scheduled Live Report subscription evaluation.
	RecipientAuth RecipientAuthResolver
	TenantPolicy  *auth.RuntimePolicy

	// Notify emits in-app & multi-channel notifications for extraction review alerts and object @mentions.
	Notify *notify.Service

	// Comments persists object-level collaboration comments with tenant RLS (oms.object_comment).
	Comments CommentStore

	// Compass enforces Compass folder CBAC markings, 30-day trash isolation, and inherited member roles.
	Compass *compassguard.Guard

	// ReadAudit persists tamper-evident read-access audit records (audit.read_log).
	ReadAudit audit.ReadAuditStore

	// PageTokens encrypts the positions in page tokens. Replicas must share the key (LoadPageTokens).
	PageTokens *PageTokens

	// Scenarios resolves X-Onto-Scenario Copy-on-Write overlays for read/search/aggregate requests.
	Scenarios objstore.ScenarioStore
	// ApproverGroups may query PENDING_APPROVAL scenarios created by other principals.
	ApproverGroups []string

	// Federation discovers same-organization cross-ontology reverse links & polymorphic interface implementers.
	Federation   FederationResolver
	BranchAccess BranchAccessChecker

	// Runtimes, RuntimeResolver, RuntimeSelector, Logic, Virtual, and Webhooks serve governed read-only compute & federation.
	Runtimes        map[string]*action.RemoteRuntime
	RuntimeResolver func(ontology, runtimeName string) *action.RemoteRuntime
	RuntimeSelector func(ctx context.Context, rc action.RuntimeRouteContext) *action.RemoteRuntime
	Logic           LogicExecutor
	Virtual         *VirtualTableExecutor
	Webhooks        *webhook.Executor

	derivedFnCache derivedFnCache

	dossierDeliveries singleflight.Group // running deliveries by job ID
}

// ObjectView is an object as returned to a caller.
type ObjectView struct {
	Ontology       string                     `json:"ontology,omitempty"`
	Type           string                     `json:"type"`
	PK             string                     `json:"pk"`
	RID            string                     `json:"rid"`
	Version        int64                      `json:"version"`
	Markings       []string                   `json:"markings,omitempty"`
	Properties     map[string]any             `json:"properties"`
	Redacted       []string                   `json:"__redacted,omitempty"`
	CipherFields   map[string]CipherFieldMeta `json:"__cipherFields,omitempty"`
	ComputeErrors  map[string]string          `json:"__computeErrors,omitempty"`
	LinkProperties map[string]any             `json:"linkProperties,omitempty"`
	LinkRedacted   []string                   `json:"__linkRedacted,omitempty"`
	MergedFromPK   string                     `json:"mergedFromPk,omitempty"`
}

// Page is one page of objects.
type Page struct {
	Data            []ObjectView `json:"data"`
	NextPageToken   string       `json:"nextPageToken,omitempty"`
	OntologyVersion int64        `json:"ontologyVersion"`
	Visibility      string       `json:"visibility,omitempty"`
	// ScanLimited reports that a per-object search stopped after MaxScan candidates with fewer
	// results than requested; the page token continues the scan.
	ScanLimited bool `json:"scanLimited,omitempty"`
}

func (s *Service) compassSubject(c Caller) compassguard.Subject {
	return compassguard.Subject{
		ID:       c.ID,
		Groups:   c.Groups,
		Markings: c.Markings,
		IsAdmin:  s.isSavedSetAdmin(c) || strings.EqualFold(c.Kind, "SERVICE"),
	}
}

func notFound(ref objstore.ObjectRef) error {
	return apperr.New(http.StatusNotFound, "OBJECT_NOT_FOUND", "object %s not found", ref)
}

func (s *Service) withBranchMain(ctx context.Context) context.Context {
	if tenant.IsMainBranch(ctx) || objstore.MainCompiledFromContext(ctx) != nil || s.Ontologies == nil {
		return ctx
	}
	if mainOnt, err := s.Ontologies.Active(tenant.WithBranch(ctx, tenant.DefaultBranch)); err == nil && mainOnt != nil {
		return objstore.WithMainCompiled(ctx, mainOnt)
	}
	return ctx
}

func (s *Service) ontology(ctx context.Context, version *int64) (*spec.CompiledOntology, error) {
	if version != nil {
		o, err := s.Ontologies.Get(ctx, *version)
		if err != nil {
			return nil, apperr.New(http.StatusNotFound, "ONTOLOGY_NOT_FOUND", "ontology version %d not found", *version).Wrap(err)
		}
		return o, nil
	}
	o, err := s.Ontologies.Active(ctx)
	if err != nil {
		return nil, apperr.New(http.StatusServiceUnavailable, "ONTOLOGY_UNAVAILABLE", "no active ontology").Wrap(err)
	}
	return o, nil
}

func objectType(ont *spec.CompiledOntology, typ string) (*spec.ObjectType, error) {
	ot := ont.ObjectTypes[typ]
	if ot == nil {
		return nil, apperr.New(http.StatusNotFound, "OBJECT_TYPE_NOT_FOUND", "object type %q not found", typ)
	}
	return ot, nil
}

// visible reports whether the caller may view an object; for an agent, whether the user it acts for may.
// Authorization outages fail closed.
func (s *Service) visible(ctx context.Context, c Caller, ot *spec.ObjectType, pk string) (bool, error) {
	if ot.Authz == nil {
		return true, nil
	}
	person, ok := c.person()
	if !ok {
		return false, nil
	}
	ok, err := s.Authz.Check(ctx, authz.UserName(ctx, person), "viewer", authz.ObjectName(ctx, ot.Authz.FGAType, pk))
	if err != nil {
		return false, apperr.New(http.StatusServiceUnavailable, "AUTHZ_UNAVAILABLE", "authorization check failed").Wrap(err)
	}
	return ok, nil
}

// permitted applies the rules that hold whatever the caller's OpenFGA relations are: CBAC Markings (schema
// and instance, all required) and the Restricted View. SQL stores apply them in the query as well.
func (s *Service) permitted(c Caller, ot *spec.ObjectType, o *objstore.Object) (bool, error) {
	if !authz.ObjectTypePermittedByMarkings(ot, c.Markings) || !authz.SatisfiesMarkings(c.Markings, o.Markings) {
		return false, nil
	}
	return inRestrictedView(c, ot, o.Props)
}

func inRestrictedView(c Caller, ot *spec.ObjectType, props map[string]any) (bool, error) {
	if !hasRestrictedView(ot) {
		return true, nil
	}
	ok, _, _, err := authz.MatchRestrictedView(ot, c.ActorContext(), props)
	if err != nil {
		return false, apperr.New(http.StatusInternalServerError, "RESTRICTED_VIEW_ERROR", "restrictedView evaluation failed").Wrap(err)
	}
	return ok, nil
}

func hasRestrictedView(ot *spec.ObjectType) bool {
	return ot.RestrictedView != nil && len(ot.RestrictedView.Rules) > 0
}

func (s *Service) visibleObject(ctx context.Context, c Caller, ot *spec.ObjectType, o *objstore.Object) (bool, error) {
	if ok, err := s.permitted(c, ot, o); err != nil || !ok {
		return false, err
	}
	if isScenarioCreated(ctx, ot.APIName, o.Ref.PK) {
		return true, nil
	}
	if ot.IsVirtual() && ot.Virtual.Kind == spec.VirtualActionLog {
		if s.isAuditor(c) {
			return true, nil
		}
		actorID, _ := o.Props["actorId"].(string)
		obo, _ := o.Props["onBehalfOf"].(string)
		person, ok := c.person()
		return ok && (actorID == person || obo == person), nil
	}
	return s.visible(ctx, c, ot, o.Ref.PK)
}

func (s *Service) view(c Caller, ot *spec.ObjectType, o *objstore.Object) ObjectView {
	props, red := authz.RedactWithMarkings(ot, o.Props, s.Clearances.LevelFor(c.Groups, c.Clearance), c.Markings, nil)
	redSet := make(map[string]bool, len(red))
	for _, r := range red {
		redSet[r] = true
	}
	actor := c.ActorContext()
	activePurposes := c.AuthorizedPurposesForOntology("")
	for _, pn := range ot.PropertyOrder {
		p := ot.Properties[pn]
		if p == nil || redSet[pn] {
			continue
		}
		if !authz.PropertyPermittedByPurpose(p, activePurposes) {
			if _, present := props[pn]; present {
				if p.MaskingPolicy != nil {
					props[pn] = authz.ApplyPropertyMask(p.MaskingPolicy.EffectiveMaskMode(), props[pn])
				} else {
					props[pn] = nil
				}
			}
			redSet[pn] = true
			red = append(red, pn)
			continue
		}
		if p.MaskingPolicy == nil {
			continue
		}
		unmasked, _, _, err := authz.MatchPropertyMasking(ot, p, actor, o.Props)
		if err != nil || !unmasked {
			if _, present := props[pn]; present {
				props[pn] = authz.ApplyPropertyMask(p.MaskingPolicy.EffectiveMaskMode(), props[pn])
			}
			redSet[pn] = true
			red = append(red, pn)
		}
	}
	if len(red) > 1 {
		sort.Strings(red)
	}
	cipherMeta := maskCipherViewProps(ot, props, redSet, nil)
	return ObjectView{
		Type: o.Ref.Type, PK: o.Ref.PK, RID: o.RID, Version: o.Version,
		Markings:   authz.ObjectEffectiveMarkings(ot, o.Markings),
		Properties: props, Redacted: red, CipherFields: cipherMeta,
	}
}

// views applies static clearance redaction, dynamic visibleToRelation property unlocking, and
// security-trimmed derived-property redaction across a batch of objects.
func (s *Service) views(ctx context.Context, c Caller, ont *spec.CompiledOntology, objs []*objstore.Object) ([]ObjectView, error) {
	if len(objs) == 0 {
		return []ObjectView{}, nil
	}
	level := s.Clearances.LevelFor(c.Groups, c.Clearance)
	users, usersOK := callerUsers(ctx, c)

	type relKey struct{ typ, rel string }
	needCheck := map[relKey][]string{}
	for _, o := range objs {
		ot := ont.ObjectTypes[o.Ref.Type]
		if ot == nil || ot.Authz == nil || !usersOK {
			continue
		}
		for _, pn := range ot.PropertyOrder {
			p := ot.Properties[pn]
			if authz.NeedsRedaction(p, level) && p.VisibleToRelation != "" {
				k := relKey{ot.APIName, p.VisibleToRelation}
				needCheck[k] = append(needCheck[k], o.Ref.PK)
			}
		}
	}

	allowedByRel := map[relKey]map[string]bool{}
	for k, pks := range needCheck {
		ot := ont.ObjectTypes[k.typ]
		allowed, err := authz.BatchAllowed(ctx, s.Authz, s.Visible, users, k.rel, ot.Authz.FGAType, pks)
		if err != nil {
			return nil, apperr.New(http.StatusServiceUnavailable, "AUTHZ_UNAVAILABLE", "authorization check failed").Wrap(err)
		}
		allowedByRel[k] = allowed
	}

	allowedDecrypt := s.allowedDecryptChannels(ctx, c, ont)

	out := make([]ObjectView, 0, len(objs))
	for _, o := range objs {
		ot := ont.ObjectTypes[o.Ref.Type]
		if ot == nil {
			continue
		}
		var unlocked map[string]bool
		for _, pn := range ot.PropertyOrder {
			p := ot.Properties[pn]
			if authz.NeedsRedaction(p, level) && p.VisibleToRelation != "" {
				if allowedByRel[relKey{ot.APIName, p.VisibleToRelation}][o.Ref.PK] {
					if unlocked == nil {
						unlocked = map[string]bool{}
					}
					unlocked[pn] = true
				}
			}
		}
		props, red := authz.RedactWithMarkings(ot, o.Props, level, c.Markings, unlocked)

		// Cell-level dynamic ABAC property masking (OT046): strictly intersected with sensitivity and markings.
		redSet := make(map[string]bool, len(red))
		for _, r := range red {
			redSet[r] = true
		}
		actor := c.ActorContext()
		activePurposes := c.AuthorizedPurposesForOntology(ont.APIName)
		for _, pn := range ot.PropertyOrder {
			p := ot.Properties[pn]
			if p == nil || redSet[pn] {
				continue
			}
			if !authz.PropertyPermittedByPurpose(p, activePurposes) {
				if _, present := props[pn]; present {
					if p.MaskingPolicy != nil {
						props[pn] = authz.ApplyPropertyMask(p.MaskingPolicy.EffectiveMaskMode(), props[pn])
					} else {
						props[pn] = nil
					}
				}
				redSet[pn] = true
				red = append(red, pn)
				continue
			}
			if p.MaskingPolicy == nil {
				continue
			}
			unmasked, _, _, merr := authz.MatchPropertyMasking(ot, p, actor, o.Props)
			if merr != nil {
				return nil, apperr.New(http.StatusInternalServerError, "MASKING_POLICY_ERROR", "maskingPolicy evaluation failed").Wrap(merr)
			}
			if !unmasked {
				if _, present := props[pn]; present {
					props[pn] = authz.ApplyPropertyMask(p.MaskingPolicy.EffectiveMaskMode(), props[pn])
				}
				redSet[pn] = true
				red = append(red, pn)
			}
		}

		// Security-trimmed derived properties: if any underlying source property exceeds clearance
		// (and was not dynamically unlocked on this object), fails CBAC Markings, or is masked on this row,
		// redact the derived property too.
		for _, pn := range ot.PropertyOrder {
			dp := ot.Properties[pn]
			if !dp.IsDerived() || redSet[pn] {
				continue
			}
			refs, _ := ont.DerivedSources(ot.APIName, pn)
			for _, ref := range refs {
				if strings.HasPrefix(ref.Type, "link:") {
					linkName := strings.TrimPrefix(ref.Type, "link:")
					lt := ont.LinkTypes[linkName]
					if lt == nil {
						continue
					}
					srcProp := lt.Properties[ref.Field]
					if srcProp == nil {
						continue
					}
					if !authz.PropertyPermittedByMarkings(srcProp, c.Markings) || authz.NeedsRedaction(srcProp, level) {
						if _, present := props[pn]; present || dp.IsFunctionDerived() {
							props[pn] = nil
							redSet[pn] = true
							red = append(red, pn)
						}
						break
					}
					continue
				}
				srcOT := ont.ObjectTypes[ref.Type]
				if srcOT == nil {
					continue
				}
				srcProp := srcOT.Properties[ref.Field]
				markingBlocked := !authz.ObjectTypePermittedByMarkings(srcOT, c.Markings) || !authz.PropertyPermittedByMarkings(srcProp, c.Markings)
				otPurposeOK, _ := authz.ObjectTypePermittedByPurpose(srcOT, activePurposes)
				purposeBlocked := !otPurposeOK || !authz.PropertyPermittedByPurpose(srcProp, activePurposes)
				clearanceBlocked := authz.NeedsRedaction(srcProp, level) && !(ref.Type == ot.APIName && unlocked[ref.Field])
				sameRowMasked := ref.Type == ot.APIName && redSet[ref.Field]
				if !markingBlocked && !purposeBlocked && !clearanceBlocked && !sameRowMasked {
					continue
				}
				if _, present := props[pn]; present || dp.IsFunctionDerived() {
					props[pn] = nil
					redSet[pn] = true
					red = append(red, pn)
				}
				break
			}
		}
		if len(red) > 1 {
			sort.Strings(red)
		}
		cipherMeta := maskCipherViewProps(ot, props, redSet, allowedDecrypt)
		out = append(out, ObjectView{
			Type: o.Ref.Type, PK: o.Ref.PK, RID: o.RID, Version: o.Version,
			Markings: authz.ObjectEffectiveMarkings(ot, o.Markings), Properties: props, Redacted: red, CipherFields: cipherMeta,
		})
	}
	if err := s.redactCrossOntologyDerivedViews(ctx, c, ont, objs, out); err != nil {
		return nil, err
	}
	s.evaluateFunctionDerivedViews(ctx, c, ont, out)
	return out, nil
}

// checkFields rejects queries that read properties above the caller's static clearance, missing CBAC markings,
// or querying Cipher-encrypted properties beyond isNull.
func (s *Service) checkFields(c Caller, ont *spec.CompiledOntology, fields []objstore.QueryField) error {
	level := s.Clearances.LevelFor(c.Groups, c.Clearance)
	for _, f := range fields {
		if strings.HasPrefix(f.Type, "link:") {
			lt := ont.LinkTypes[strings.TrimPrefix(f.Type, "link:")]
			if lt == nil {
				continue
			}
			p := lt.Properties[f.Field]
			if p == nil {
				continue
			}
			if !authz.PropertyPermittedByMarkings(p, c.Markings) {
				return apperr.New(http.StatusForbidden, "FIELD_NOT_PERMITTED",
					"filtering, sorting or aggregating on %s.%s requires markings %v", f.Type, f.Field, p.Markings)
			}
			if authz.NeedsRedaction(p, level) {
				return apperr.New(http.StatusForbidden, "FIELD_NOT_PERMITTED",
					"filtering, sorting or aggregating on %s.%s (%s) requires a higher clearance", f.Type, f.Field, p.Sensitivity)
			}
			continue
		}
		ot := ont.ObjectTypes[f.Type]
		if ot == nil {
			continue
		}
		p := ot.Properties[f.Field]
		if p == nil {
			continue
		}
		if p.IsFunctionDerived() {
			return apperr.New(http.StatusBadRequest, "FUNCTION_DERIVED_NOT_FILTERABLE",
				"function-derived property %s.%s cannot be used in filters, sorts, or aggregations; materialize via pipeline for SQL queries",
				f.Type, f.Field).
				WithDetails(map[string]any{"objectType": f.Type, "property": f.Field})
		}
		if p.Cipher != nil && !f.NullCheckOnly {
			return apperr.New(http.StatusBadRequest, "CIPHER_FIELD_NOT_QUERYABLE",
				"cipher-encrypted property %s.%s (channel %q) cannot be used in filters, sorts, or aggregations (only isNull is permitted)",
				f.Type, f.Field, p.Cipher.Channel).
				WithDetails(map[string]any{"objectType": f.Type, "property": f.Field, "channel": p.Cipher.Channel})
		}
		if !authz.PropertyPermittedByMarkings(p, c.Markings) {
			return apperr.New(http.StatusForbidden, "FIELD_NOT_PERMITTED",
				"filtering, sorting or aggregating on %s.%s requires markings %v", f.Type, f.Field, p.Markings)
		}
		if !authz.PropertyPermittedByPurpose(p, c.AuthorizedPurposesForOntology(ont.APIName)) {
			return apperr.New(http.StatusForbidden, "PURPOSE_REQUIRED",
				"filtering, sorting or aggregating on %s.%s requires an authorized compliance purpose (%s)", f.Type, f.Field, auth.HeaderPurpose).
				WithDetails(map[string]any{"objectType": f.Type, "property": f.Field, "allowedPurposes": p.AllowedPurposes})
		}
		if authz.NeedsRedaction(p, level) {
			return apperr.New(http.StatusForbidden, "FIELD_NOT_PERMITTED",
				"filtering, sorting or aggregating on %s.%s (%s) requires a higher clearance", f.Type, f.Field, p.Sensitivity)
		}
	}
	return nil
}

// checkFieldsWithScope enforces Cipher query guards, field CBAC Markings, and clearances for SQL queries:
// CBAC Markings are mandatory and never bypassed by visibleToRelation. When static clearance is too low,
// a property with visibleToRelation is permitted ONLY when visibleToRelation can be compiled into
// a SQL row-scope restriction (ANDed into the returned VisMap to prevent filter/sort/aggregate side channels).
func (s *Service) checkFieldsWithScope(ctx context.Context, c Caller, ont *spec.CompiledOntology, fields []objstore.QueryField) (objstore.VisMap, error) {
	level := s.Clearances.LevelFor(c.Groups, c.Clearance)
	users, usersOK := callerUsers(ctx, c)
	_, hasSetStore := s.Store.(SetStore)
	var extra objstore.VisMap

	deny := func(f objstore.QueryField, p *spec.Property) error {
		return apperr.New(http.StatusForbidden, "FIELD_NOT_PERMITTED",
			"filtering, sorting or aggregating on %s.%s (%s) requires a higher clearance", f.Type, f.Field, p.Sensitivity)
	}

	for _, f := range fields {
		if strings.HasPrefix(f.Type, "link:") {
			lt := ont.LinkTypes[strings.TrimPrefix(f.Type, "link:")]
			if lt == nil {
				continue
			}
			p := lt.Properties[f.Field]
			if p == nil {
				continue
			}
			if !authz.PropertyPermittedByMarkings(p, c.Markings) {
				return nil, apperr.New(http.StatusForbidden, "FIELD_NOT_PERMITTED",
					"filtering, sorting or aggregating on %s.%s requires markings %v", f.Type, f.Field, p.Markings)
			}
			if authz.NeedsRedaction(p, level) {
				return nil, deny(f, p)
			}
			continue
		}
		ot := ont.ObjectTypes[f.Type]
		if ot == nil {
			continue
		}
		p := ot.Properties[f.Field]
		if p == nil {
			continue
		}
		if p.IsFunctionDerived() {
			return nil, apperr.New(http.StatusBadRequest, "FUNCTION_DERIVED_NOT_FILTERABLE",
				"function-derived property %s.%s cannot be used in filters, sorts, or aggregations; materialize via pipeline for SQL queries",
				f.Type, f.Field).
				WithDetails(map[string]any{"objectType": f.Type, "property": f.Field})
		}
		if p.Cipher != nil && !f.NullCheckOnly {
			return nil, apperr.New(http.StatusBadRequest, "CIPHER_FIELD_NOT_QUERYABLE",
				"cipher-encrypted property %s.%s (channel %q) cannot be used in filters, sorts, or aggregations (only isNull is permitted)",
				f.Type, f.Field, p.Cipher.Channel).
				WithDetails(map[string]any{"objectType": f.Type, "property": f.Field, "channel": p.Cipher.Channel})
		}
		if !authz.PropertyPermittedByMarkings(p, c.Markings) {
			return nil, apperr.New(http.StatusForbidden, "FIELD_NOT_PERMITTED",
				"filtering, sorting or aggregating on %s.%s requires markings %v", f.Type, f.Field, p.Markings)
		}
		if !authz.PropertyPermittedByPurpose(p, c.AuthorizedPurposesForOntology(ont.APIName)) {
			return nil, apperr.New(http.StatusForbidden, "PURPOSE_REQUIRED",
				"filtering, sorting or aggregating on %s.%s requires an authorized compliance purpose (%s)", f.Type, f.Field, auth.HeaderPurpose).
				WithDetails(map[string]any{"objectType": f.Type, "property": f.Field, "allowedPurposes": p.AllowedPurposes})
		}
		if !authz.NeedsRedaction(p, level) {
			continue
		}
		if p.VisibleToRelation == "" || ot.Authz == nil || !usersOK || s.Visible == nil {
			return nil, deny(f, p)
		}
		var fieldScope *objstore.RowScope
		var fieldPKs []string
		if s.FGAModel != nil && hasSetStore {
			sr := &authz.ScopeResolver{Model: s.FGAModel, Visible: s.Visible, Direct: s.DirectTuples}
			if pred, ok, err := sr.Resolve(ctx, ont, ot, p.VisibleToRelation, users); err == nil && ok {
				fieldScope = &pred
			}
		}
		if fieldScope == nil {
			set, err := s.Visible.For(ctx, users, p.VisibleToRelation, ot.Authz.FGAType)
			if err != nil || !set.Complete {
				return nil, deny(f, p)
			}
			fieldPKs = set.IDs
		}
		if extra == nil {
			extra = objstore.VisMap{}
		}
		extra[ot.APIName] = mergeTypeAccess(extra[ot.APIName], objstore.TypeAccess{PKs: fieldPKs, Scope: fieldScope})
	}
	return s.checkCrossOntologyDerivedFields(ctx, c, ont, fields, extra)
}

func mergeTypeAccess(a, b objstore.TypeAccess) objstore.TypeAccess {
	if a.PKs == nil && a.Scope == nil {
		return b
	}
	if b.PKs == nil && b.Scope == nil {
		return a
	}
	var out objstore.TypeAccess
	switch {
	case a.PKs != nil && b.PKs != nil:
		keep := make(map[string]bool, len(b.PKs))
		for _, id := range b.PKs {
			keep[id] = true
		}
		inter := []string{}
		for _, id := range a.PKs {
			if keep[id] {
				inter = append(inter, id)
			}
		}
		out.PKs = inter
	case a.PKs != nil:
		out.PKs = a.PKs
	case b.PKs != nil:
		out.PKs = b.PKs
	}
	switch {
	case a.Scope != nil && b.Scope != nil:
		out.Scope = &objstore.RowScope{And: []objstore.RowScope{*a.Scope, *b.Scope}}
	case a.Scope != nil:
		out.Scope = a.Scope
	case b.Scope != nil:
		out.Scope = b.Scope
	}
	return out
}

// linkedVisFor adds to base the caller's visibility of every object type that reading ot filtered by where
// or extra linked fields takes data from, through link filters, derived properties, or 1-hop FK linked groupBy/orderBy.
func (s *Service) linkedVisFor(ctx context.Context, c Caller, ont *spec.CompiledOntology, ot *spec.ObjectType, where *objstore.Where, base objstore.VisMap, extraFields ...objstore.QueryField) (objstore.VisMap, error) {
	if _, ok := s.Store.(SetStore); !ok {
		return base, nil
	}
	linked := objstore.LinkedTypes(ont, ot.APIName, where)
	seen := make(map[string]bool, len(linked)+len(extraFields))
	for _, t := range linked {
		seen[t] = true
	}
	for _, f := range extraFields {
		if f.Type != "" && f.Type != ot.APIName && !seen[f.Type] {
			seen[f.Type] = true
			linked = append(linked, f.Type)
		}
	}
	if len(linked) == 0 {
		return s.resolveCrossOntologyDerivedVis(ctx, c, ont, []string{ot.APIName}, base)
	}
	out, _, err := s.resolveVisibility(ctx, c, ont, linked, base)
	if err != nil {
		return nil, err
	}
	return s.resolveCrossOntologyDerivedVis(ctx, c, ont, append([]string{ot.APIName}, linked...), out)
}

// resolveVisibility narrows base to what the caller may view of each of types, and reports the strategy used
// for each.
func (s *Service) resolveVisibility(ctx context.Context, c Caller, ont *spec.CompiledOntology, types []string, base objstore.VisMap) (objstore.VisMap, map[string]string, error) {
	out := maps.Clone(base)
	if out == nil {
		out = objstore.VisMap{}
	}
	strategies := map[string]string{}
	for _, t := range types {
		ot := ont.ObjectTypes[t]
		if ot == nil || strategies[t] != "" {
			continue
		}
		vis := s.sqlVisibilityFor(ctx, c, ont, ot)
		strategies[t] = vis.strategy
		access, ok := vis.toTypeAccess()
		if !ok {
			pks, err := s.listVisiblePKsPerObject(ctx, c, ont, ot)
			if err != nil {
				return nil, nil, err
			}
			access = objstore.TypeAccess{PKs: pks}
		}
		out[t] = mergeTypeAccess(access, base[t])
	}
	return out, strategies, nil
}

func (s *Service) listVisiblePKsPerObject(ctx context.Context, c Caller, ont *spec.CompiledOntology, ot *spec.ObjectType) ([]string, error) {
	visible := []string{}
	scanned := 0
	var after *objstore.Position
	for {
		objs, more, err := s.storeForObjectType(ctx, ot).Search(ctx, ont, ot.APIName, objstore.SearchQuery{After: after, Limit: MaxPageSize})
		if err != nil {
			return nil, queryErr(err)
		}
		for _, o := range objs {
			ok, err := s.visibleObject(ctx, c, ot, o)
			if err != nil {
				return nil, err
			}
			if ok {
				visible = append(visible, o.Ref.PK)
			}
		}
		scanned += len(objs)
		if !more {
			break
		}
		after = objs[len(objs)-1].Position
		if scanned >= MaxAggregateObjects {
			return nil, apperr.New(http.StatusUnprocessableEntity, "AGGREGATION_TOO_LARGE",
				"querying %s without push-down is limited to %d objects; enable OpenFGA push-down or narrow the filter",
				ot.APIName, MaxAggregateObjects)
		}
	}
	return visible, nil
}

func (s *Service) checkOntologyCompass(ctx context.Context, c Caller, ont *spec.CompiledOntology) error {
	if s.Compass == nil || ont == nil || strings.EqualFold(c.Kind, "SERVICE") {
		return nil
	}
	dec, err := s.Compass.Evaluate(ctx, s.compassSubject(c), compassguard.KindOntology, ont.APIName, ont.APIName, "")
	if err != nil {
		return err
	}
	if !dec.Allowed {
		return dec.Err()
	}
	return nil
}

func queryErr(err error) error {
	var ae *apperr.Error
	switch {
	case errors.As(err, &ae):
		return ae
	case errors.Is(err, objstore.ErrSpatialJoinSourceTooLarge):
		return apperr.New(http.StatusUnprocessableEntity, "SPATIAL_JOIN_SOURCE_TOO_LARGE", "%v", err)
	case errors.Is(err, objstore.ErrVirtualSpatialJoinUnsupported):
		return apperr.New(http.StatusBadRequest, "VIRTUAL_SPATIAL_JOIN_UNSUPPORTED", "%v", err)
	case errors.Is(err, objstore.ErrAsOfScanLimitExceeded):
		return apperr.New(http.StatusUnprocessableEntity, "ASOF_SCAN_LIMIT_EXCEEDED", "%v", err)
	case errors.Is(err, objstore.ErrInvalidInterfaceNarrowing):
		return apperr.New(http.StatusBadRequest, "INVALID_INTERFACE_NARROWING", "%v", err)
	case errors.Is(err, objstore.ErrFunctionDerivedNotQueryable):
		return apperr.New(http.StatusBadRequest, "FUNCTION_DERIVED_NOT_FILTERABLE", "%v", err)
	case errors.Is(err, objstore.ErrInvalidLinkedField):
		return apperr.BadRequest("INVALID_LINKED_FIELD", "%v", err)
	case errors.Is(err, objstore.ErrInvalidQuery), errors.Is(err, objstore.ErrInvalidValue):
		return apperr.BadRequest("INVALID_QUERY", "%v", err)
	case errors.Is(err, objstore.ErrUnsupported):
		return apperr.New(http.StatusNotImplemented, "VIRTUAL_TABLE_UNSUPPORTED", "%v", err)
	case errors.Is(err, objstore.ErrUnknownType):
		return apperr.New(http.StatusNotFound, "NOT_FOUND", "%v", err)
	case errors.Is(err, objstore.ErrNotFound):
		return apperr.New(http.StatusNotFound, "OBJECT_NOT_FOUND", "%v", err)
	}
	return err
}

// Get returns one object.
func (s *Service) Get(ctx context.Context, c Caller, version *int64, typ, pk string) (*ObjectView, int64, error) {
	return s.GetWithOptions(ctx, c, version, typ, pk, false)
}

// GetWithOptions returns one object, optionally following active entity merge redirections when followMerge is true.
// Redirection only succeeds if the caller holds full read visibility on the resolved master target object.
func (s *Service) GetWithOptions(ctx context.Context, c Caller, version *int64, typ, pk string, followMerge bool) (*ObjectView, int64, error) {
	ctx = s.withBranchMain(callerCtx(ctx, c))
	ont, err := s.ontology(ctx, version)
	if err != nil {
		return nil, 0, err
	}
	ot, err := objectType(ont, typ)
	if err != nil {
		return nil, 0, err
	}
	if err := s.checkObjectTypePurpose(ont, c, ot); err != nil {
		return nil, 0, err
	}
	ref := objstore.ObjectRef{Type: typ, PK: pk}
	if !authz.ObjectTypePermittedByMarkings(ot, c.Markings) {
		return nil, 0, notFound(ref)
	}
	ctx, _, _, err = s.attachFederatedContext(ctx, c, ont)
	if err != nil {
		return nil, 0, err
	}
	visMap, err := s.linkedVisFor(ctx, c, ont, ot, nil, nil)
	if err != nil {
		return nil, 0, err
	}
	found, err := s.getObjects(ctx, ont, ot, []string{pk}, visMap)
	if err != nil {
		return nil, 0, queryErr(err)
	}
	o := found[ref]
	if o == nil {
		if followMerge {
			if resolver, ok := s.Store.(MergeTargetResolver); ok {
				targetPK, merged, rerr := resolver.ResolveMergedTargetPK(ctx, ont.APIName, typ, pk)
				if rerr != nil {
					return nil, 0, queryErr(rerr)
				}
				if merged && targetPK != "" && targetPK != pk {
					view, ver, gerr := s.GetWithOptions(ctx, c, version, typ, targetPK, false)
					if gerr != nil {
						return nil, 0, notFound(ref) // zero cross-permission probing
					}
					view.MergedFromPK = pk
					return view, ver, nil
				}
			}
		}
		return nil, 0, notFound(ref)
	}
	ok, err := s.visibleObject(ctx, c, ot, o)
	if err != nil {
		return nil, 0, err
	}
	if !ok {
		return nil, 0, notFound(ref)
	}
	vs, err := s.views(ctx, c, ont, []*objstore.Object{o})
	if err != nil {
		return nil, 0, err
	}
	return &vs[0], ont.Version, nil
}

// Links returns the objects linked to (typ, pk) through navigation name nav.
func (s *Service) Links(ctx context.Context, c Caller, version *int64, typ, pk, nav string, limit int) (*Page, error) {
	ctx = s.withBranchMain(callerCtx(ctx, c))
	if asOf, err := resolveAsOf(ctx, ""); err != nil {
		return nil, err
	} else if asOf != nil {
		ont, err := s.ontology(ctx, version)
		if err != nil {
			return nil, err
		}
		return s.temporalLinks(ctx, c, ont, typ, pk, nav, limit, *asOf)
	}
	srcView, _, err := s.Get(ctx, c, version, typ, pk)
	if err != nil {
		return nil, err // the source object must itself be visible
	}
	ont, err := s.ontology(ctx, version)
	if err != nil {
		return nil, err
	}
	if n, ok := ont.Navigate(typ, nav); ok && n.Link != nil && n.Link.IsCrossOntology() {
		return s.crossOntologyLinks(ctx, c, ont, srcView, n)
	}
	if _, ok := ont.Navigate(typ, nav); !ok {
		if rpage, handled, rerr := s.reverseCrossOntologyLinks(ctx, c, ont, srcView, typ, nav, limit); handled {
			return rpage, rerr
		}
	}
	ctx, _, _, err = s.attachFederatedContext(ctx, c, ont)
	if err != nil {
		return nil, err
	}
	if limit <= 0 || limit > MaxPageSize {
		limit = MaxPageSize
	}
	var visMap objstore.VisMap
	if n, ok := ont.Navigate(typ, nav); ok {
		if tgt := ont.ObjectTypes[n.Target]; tgt != nil {
			if err := s.checkObjectTypePurpose(ont, c, tgt); err != nil {
				return nil, err
			}
			if visMap, err = s.linkedVisFor(ctx, c, ont, tgt, nil, nil); err != nil {
				return nil, err
			}
		}
		if n.Link != nil && n.Link.ViaObjectType != nil {
			if viaOT := ont.ObjectTypes[n.Link.ViaObjectType.ObjectType]; viaOT != nil {
				if err := s.checkObjectTypePurpose(ont, c, viaOT); err != nil {
					return nil, err
				}
			}
			// Enforce caller visibility (OpenFGA + RestrictedView + Markings) on the intermediary ObjectType!
			visMap, _, err = s.resolveVisibility(ctx, c, ont, []string{n.Link.ViaObjectType.ObjectType}, visMap)
			if err != nil {
				return nil, err
			}
		}
	}
	var objs []*objstore.Object
	store := s.storeFor(ctx)
	if n, ok := ont.Navigate(typ, nav); ok && crossesVirtualTable(ont, typ, n) {
		objs, err = s.federatedLinks(ctx, ont, objstore.ObjectRef{Type: typ, PK: pk}, nav, n, limit, visMap)
	} else if ss, ok := store.(SetStore); ok {
		objs, err = ss.LinksScoped(ctx, ont, objstore.ObjectRef{Type: typ, PK: pk}, nav, limit, visMap)
	} else {
		objs, err = store.Links(ctx, ont, objstore.ObjectRef{Type: typ, PK: pk}, nav, limit)
	}
	if err != nil {
		return nil, queryErr(err)
	}
	page := &Page{Data: []ObjectView{}, OntologyVersion: ont.Version, Visibility: VisibilityNone}
	byType := map[string]visibility{}
	var keep []*objstore.Object
	for _, o := range objs {
		ot := ont.ObjectTypes[o.Ref.Type]
		if ok, perr := s.permitted(c, ot, o); perr != nil {
			return nil, perr
		} else if !ok {
			continue
		}
		vis, seen := byType[o.Ref.Type]
		if !seen {
			vis = s.visibilityFor(ctx, c, ot)
			byType[o.Ref.Type] = vis
			metrics.CountQueryVisibility("links", vis.strategy)
			if vis.strategy != VisibilityNone {
				page.Visibility = vis.strategy
			}
		}
		ok := true
		switch vis.strategy {
		case VisibilityPushdown:
			ok = vis.set.Has(o.Ref.PK)
		case VisibilityPerObject:
			if ok, err = s.visibleObject(ctx, c, ot, o); err != nil {
				return nil, err
			}
		}
		if ok {
			keep = append(keep, o)
		}
	}
	vs, err := s.views(ctx, c, ont, keep)
	if err != nil {
		return nil, err
	}
	if n, ok := ont.Navigate(typ, nav); ok && n.Link != nil {
		level := s.Clearances.LevelFor(c.Groups, c.Clearance)
		if n.Link.ViaObjectType != nil {
			if midOT := ont.ObjectTypes[n.Link.ViaObjectType.ObjectType]; midOT != nil {
				for i, o := range keep {
					if i < len(vs) && len(o.EdgeProps) > 0 {
						viaPK := o.EdgeProps["_viaPk"]
						viaType := o.EdgeProps["_viaType"]
						lp, lred := authz.RedactWithMarkings(midOT, o.EdgeProps, level, c.Markings, nil)
						if lp == nil {
							lp = map[string]any{}
						}
						if viaPK != nil {
							lp["_viaPk"] = viaPK
						}
						if viaType != nil {
							lp["_viaType"] = viaType
						}
						vs[i].LinkProperties = lp
						vs[i].LinkRedacted = lred
					}
				}
			}
		} else if len(n.Link.Properties) > 0 {
			actor := c.ActorContext()
			for i, o := range keep {
				if i < len(vs) && len(o.EdgeProps) > 0 {
					lp, lred, merr := authz.RedactLinkWithMasking(n.Link, o.EdgeProps, level, c.Markings, actor)
					if merr != nil {
						return nil, apperr.New(http.StatusInternalServerError, "MASKING_POLICY_ERROR", "edge maskingPolicy evaluation failed").Wrap(merr)
					}
					vs[i].LinkProperties = lp
					vs[i].LinkRedacted = lred
				}
			}
		}
	}
	page.Data = vs
	return page, nil
}

// SearchRequest is an object-set search.
type SearchRequest struct {
	Where            *objstore.Where    `json:"where,omitempty"`
	OrderBy          []objstore.OrderBy `json:"orderBy,omitempty"`
	PageSize         int                `json:"pageSize,omitempty"`
	PageToken        string             `json:"pageToken,omitempty"`
	OntologyVersion  *int64             `json:"ontologyVersion,omitempty"`
	AsOf             string             `json:"asOf,omitempty"`
	IncludeFederated bool               `json:"includeFederated,omitempty"`
}

// Search returns one page of visible objects matching the request.
func (s *Service) Search(ctx context.Context, c Caller, typ string, req SearchRequest) (*Page, error) {
	ctx = s.withBranchMain(callerCtx(ctx, c))
	asOf, err := resolveAsOf(ctx, req.AsOf)
	if err != nil {
		return nil, err
	}
	ont, err := s.ontology(ctx, req.OntologyVersion)
	if err != nil {
		return nil, err
	}
	ot, err := objectType(ont, typ)
	if err != nil {
		return nil, err
	}
	if err := s.checkObjectTypePurpose(ont, c, ot); err != nil {
		return nil, err
	}
	if asOf != nil {
		return s.temporalSearch(ctx, c, ont, ot, req, *asOf)
	}
	ctx, _, _, err = s.attachFederatedContext(ctx, c, ont)
	if err != nil {
		return nil, err
	}
	sortFields := make([]string, 0, len(req.OrderBy))
	for _, o := range req.OrderBy {
		sortFields = append(sortFields, o.Field)
	}
	fields, err := objstore.QueryFields(ont, typ, req.Where, sortFields)
	if err != nil {
		return nil, queryErr(err)
	}
	extraVis, err := s.checkFieldsWithScope(ctx, c, ont, fields)
	if err != nil {
		return nil, err
	}
	if !authz.ObjectTypePermittedByMarkings(ot, c.Markings) {
		return &Page{Data: []ObjectView{}, OntologyVersion: ont.Version, Visibility: VisibilityPushdown}, nil
	}
	visMap, err := s.linkedVisFor(ctx, c, ont, ot, req.Where, extraVis, fields...)
	if err != nil {
		return nil, err
	}
	size := req.PageSize
	if size <= 0 {
		size = 100
	}
	if size > MaxPageSize {
		size = MaxPageSize
	}
	after, err := s.pageTokens().decode(req.PageToken, ont.Version, queryHash(typ, req))
	if err != nil {
		return nil, err
	}
	// A position means the same under every strategy, so each page may use the one that fits by then.
	vis := s.sqlVisibilityFor(ctx, c, ont, ot)
	if extra := visMap[typ]; vis.strategy == VisibilityNone && (extra.PKs != nil || extra.Scope != nil) {
		vis = visibility{strategy: VisibilityPushdown, scope: extra.Scope}
		if extra.PKs != nil {
			vis.set = authz.NewVisible(extra.PKs)
		}
	}
	metrics.CountQueryVisibility("search", vis.strategy)
	if vis.strategy == VisibilityPushdown {
		return s.searchPushdown(ctx, c, ont, ot, typ, req, size, after, vis, visMap)
	}
	page := &Page{Data: []ObjectView{}, OntologyVersion: ont.Version, Visibility: vis.strategy}
	var visibleObjs []*objstore.Object
	scanned := 0
	for len(visibleObjs) < size {
		chunk := size - len(visibleObjs)
		if (ot.Authz != nil || ot.IsVirtual()) && chunk < 100 {
			chunk = 100
		}
		objs, more, err := s.storeForObjectType(ctx, ot).Search(ctx, ont, typ, objstore.SearchQuery{
			Where: req.Where, OrderBy: req.OrderBy, After: after, Limit: chunk, Vis: visMap,
		})
		if err != nil {
			return nil, queryErr(err)
		}
		consumed := 0
		for _, o := range objs {
			consumed++
			after = o.Position
			ok, err := s.visibleObject(ctx, c, ot, o)
			if err != nil {
				return nil, err
			}
			if ok {
				visibleObjs = append(visibleObjs, o)
				if len(visibleObjs) == size {
					break
				}
			}
		}
		scanned += consumed
		if consumed < len(objs) || more {
			page.NextPageToken = s.pageTokens().encode(after, ont.Version, queryHash(typ, req))
		} else {
			page.NextPageToken = ""
		}
		if !more || consumed < len(objs) || len(visibleObjs) == size {
			break
		}
		if scanned >= MaxScan {
			page.ScanLimited = len(visibleObjs) < size
			break
		}
	}
	vs, err := s.views(ctx, c, ont, visibleObjs)
	if err != nil {
		return nil, err
	}
	page.Data = vs
	metrics.ObserveQueryScan("search", typ, scanned)
	return page, nil
}

// searchPushdown reads one page restricted to the caller's visible set or 2-phase SQL scope.
func (s *Service) searchPushdown(ctx context.Context, c Caller, ont *spec.CompiledOntology, ot *spec.ObjectType, typ string,
	req SearchRequest, size int, after *objstore.Position, vis visibility, visMap objstore.VisMap) (*Page, error) {
	page := &Page{Data: []ObjectView{}, OntologyVersion: ont.Version, Visibility: VisibilityPushdown}
	sq := objstore.SearchQuery{Where: req.Where, OrderBy: req.OrderBy, After: after, Limit: size, Vis: visMap}
	sq, none := vis.restrict(typ, sq)
	if none {
		metrics.ObserveQueryScan("search", typ, 0)
		return page, nil
	}
	objs, more, err := s.storeForObjectType(ctx, ot).Search(ctx, ont, typ, sq)
	if err != nil {
		return nil, queryErr(err)
	}
	filtered := make([]*objstore.Object, 0, len(objs))
	for _, o := range objs {
		ok, err := s.permitted(c, ot, o)
		if err != nil {
			return nil, err
		}
		if ok {
			filtered = append(filtered, o)
		}
	}
	vs, err := s.views(ctx, c, ont, filtered)
	if err != nil {
		return nil, err
	}
	page.Data = vs
	if more {
		page.NextPageToken = s.pageTokens().encode(objs[len(objs)-1].Position, ont.Version, queryHash(typ, req))
	}
	metrics.ObserveQueryScan("search", typ, len(objs))
	return page, nil
}

// AggregateRequest aggregates visible objects.
type AggregateRequest struct {
	Where            *objstore.Where        `json:"where,omitempty"`
	GroupBy          []string               `json:"groupBy,omitempty"`
	GroupByBuckets   []objstore.GroupBucket `json:"groupByBuckets,omitempty"`
	Metrics          []objstore.Metric      `json:"metrics,omitempty"`
	Limit            int                    `json:"limit,omitempty"`
	OntologyVersion  *int64                 `json:"ontologyVersion,omitempty"`
	AsOf             string                 `json:"asOf,omitempty"`
	IncludeFederated bool                   `json:"includeFederated,omitempty"`
}

// AggregateResult is the aggregation output.
type AggregateResult struct {
	Groups          []objstore.AggRow `json:"groups"`
	Truncated       bool              `json:"truncated"`
	OntologyVersion int64             `json:"ontologyVersion"`
	// Visibility is how the aggregated objects were limited to the caller's: none, pushdown (the
	// visible set from ListObjects, applied in SQL; no size limit beyond the set itself) or
	// per_object (matching objects checked one by one, limited to MaxAggregateObjects).
	Visibility string `json:"visibility"`
}

// Aggregate computes metrics over the objects the caller may see.
func (s *Service) Aggregate(ctx context.Context, c Caller, typ string, req AggregateRequest) (*AggregateResult, error) {
	ctx = s.withBranchMain(callerCtx(ctx, c))
	asOf, err := resolveAsOf(ctx, req.AsOf)
	if err != nil {
		return nil, err
	}
	ont, err := s.ontology(ctx, req.OntologyVersion)
	if err != nil {
		return nil, err
	}
	if err := s.checkOntologyCompass(ctx, c, ont); err != nil {
		return nil, err
	}
	ot, err := objectType(ont, typ)
	if err != nil {
		return nil, err
	}
	if err := s.checkObjectTypePurpose(ont, c, ot); err != nil {
		return nil, err
	}
	if asOf != nil {
		return s.temporalAggregate(ctx, c, ont, ot, req, *asOf)
	}
	ctx, _, _, err = s.attachFederatedContext(ctx, c, ont)
	if err != nil {
		return nil, err
	}
	extra := objstore.GroupFields(req.GroupBy, req.GroupByBuckets)
	for _, m := range req.Metrics {
		if m.Field != "" {
			extra = append(extra, m.Field)
		}
	}
	fields, err := objstore.QueryFields(ont, typ, req.Where, extra)
	if err != nil {
		return nil, queryErr(err)
	}
	extraVis, err := s.checkFieldsWithScope(ctx, c, ont, fields)
	if err != nil {
		return nil, err
	}
	if !authz.ObjectTypePermittedByMarkings(ot, c.Markings) {
		return &AggregateResult{Groups: []objstore.AggRow{}, OntologyVersion: ont.Version, Visibility: VisibilityPushdown}, nil
	}
	visMap, err := s.linkedVisFor(ctx, c, ont, ot, req.Where, extraVis, fields...)
	if err != nil {
		return nil, err
	}
	q := objstore.AggQuery{Where: req.Where, GroupBy: req.GroupBy, GroupByBuckets: req.GroupByBuckets, Metrics: req.Metrics, Limit: req.Limit, Vis: visMap}
	vis := s.sqlVisibilityFor(ctx, c, ont, ot)
	if hasRestrictedView(ot) && !s.pushesRestrictedViews(ctx, ot) {
		vis = visibility{strategy: VisibilityPerObject} // only the rows themselves tell which ones count
	}
	metrics.CountQueryVisibility("aggregate", vis.strategy)
	switch vis.strategy {
	case VisibilityNone:
		if extraTA, has := visMap[typ]; has {
			q.RestrictPKs = extraTA.PKs
			q.Scope = extraTA.Scope
		}
	case VisibilityPushdown:
		baseTA, _ := vis.toTypeAccess()
		if extraTA, has := visMap[typ]; has {
			baseTA = mergeTypeAccess(baseTA, extraTA)
		}
		q.RestrictPKs = baseTA.PKs
		q.Scope = baseTA.Scope
	case VisibilityPerObject:
		visible := []string{}
		scanned := 0
		var after *objstore.Position
		for {
			objs, more, err := s.storeForObjectType(ctx, ot).Search(ctx, ont, typ, objstore.SearchQuery{Where: req.Where, After: after, Limit: MaxPageSize, Vis: visMap})
			if err != nil {
				return nil, queryErr(err)
			}
			for _, o := range objs {
				ok, err := s.visibleObject(ctx, c, ot, o)
				if err != nil {
					return nil, err
				}
				if ok {
					visible = append(visible, o.Ref.PK)
				}
			}
			scanned += len(objs)
			if !more {
				break
			}
			after = objs[len(objs)-1].Position
			if scanned >= MaxAggregateObjects {
				return nil, apperr.New(http.StatusUnprocessableEntity, "AGGREGATION_TOO_LARGE",
					"aggregations over %s are limited to %d matching objects; narrow the filter", typ, MaxAggregateObjects)
			}
		}
		merged := mergeTypeAccess(objstore.TypeAccess{PKs: visible}, visMap[typ])
		q.RestrictPKs = merged.PKs
		q.Scope = merged.Scope
		metrics.ObserveQueryScan("aggregate", typ, scanned)
	}
	rows, more, err := s.storeForObjectType(ctx, ot).Aggregate(ctx, ont, typ, q)
	if err != nil {
		return nil, queryErr(err)
	}
	if rows == nil {
		rows = []objstore.AggRow{}
	}
	return &AggregateResult{Groups: rows, Truncated: more, OntologyVersion: ont.Version, Visibility: vis.strategy}, nil
}

// pushesRestrictedViews reports whether ot's store applies Restricted Views while aggregating. Federated
// tables and in-memory stores do not.
func (s *Service) pushesRestrictedViews(ctx context.Context, ot *spec.ObjectType) bool {
	_, ok := s.storeForObjectType(ctx, ot).(SetStore)
	return ok
}

func (s *Service) virtualExec() *VirtualTableExecutor {
	if s.Virtual != nil {
		return s.Virtual
	}
	var secrets webhook.SecretProvider = webhook.EnvSecrets{}
	if s.Webhooks != nil && s.Webhooks.Secrets != nil {
		secrets = s.Webhooks.Secrets
	}
	return NewVirtualTableExecutor(secrets, nil)
}

func (s *Service) storeForObjectType(ctx context.Context, ot *spec.ObjectType) Store {
	if ot != nil && ot.IsVirtualTable() {
		return virtualStoreAdapter{exec: s.virtualExec()}
	}
	return s.storeFor(ctx)
}
