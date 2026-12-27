package oms

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"slices"
	"sort"
	"strings"
	"testing/fstest"
	"time"

	"github.com/go-chi/chi/v5"

	"github.com/acme/ontology/internal/platform/apperr"
	"github.com/acme/ontology/internal/platform/httpx"
	"github.com/acme/ontology/internal/spec"
	"github.com/acme/ontology/internal/tenant"
)

// ReferencedExportAssets summarizes the exact exported assets of one upstream ontology referenced by a consumer.
type ReferencedExportAssets struct {
	ValueTypes       []string `json:"valueTypes,omitempty"`
	SharedProperties []string `json:"sharedProperties,omitempty"`
	InterfaceTypes   []string `json:"interfaceTypes,omitempty"`
	ObjectTypes      []string `json:"objectTypes,omitempty"`
	LinkTypes        []string `json:"linkTypes,omitempty"`
}

// OntologyImportRef mirrors one row of oms.ontology_import_ref.
type OntologyImportRef struct {
	OrgID            string                 `json:"orgId,omitempty"`
	ConsumerOntology string                 `json:"consumerOntology"`
	ConsumerVersion  int64                  `json:"consumerVersion"`
	ProviderOntology string                 `json:"providerOntology"`
	Alias            string                 `json:"alias"`
	MinVersion       int64                  `json:"minVersion"`
	ReferencedAssets ReferencedExportAssets `json:"referencedAssets"`
	UpdatedAt        time.Time              `json:"updatedAt"`
}

// FederationDependenciesResponse is returned by GET /api/v1/ontologies/{ont}/federation.
type FederationDependenciesResponse struct {
	Ontology            string                              `json:"ontology"`
	Version             int64                               `json:"version"`
	Exports             *spec.OntologyExports               `json:"exports,omitempty"`
	Imports             []spec.OntologyImport               `json:"imports,omitempty"`
	ImportedObjectTypes map[string]*spec.ImportedObjectType `json:"importedObjectTypes,omitempty"`
	UpstreamProviders   []OntologyImportRef                 `json:"upstreamProviders"`
	DownstreamConsumers []OntologyImportRef                 `json:"downstreamConsumers"`
}

// CrossOntologyConsumerImpact describes how an upstream ontology proposal breaks one downstream consumer.
type CrossOntologyConsumerImpact struct {
	ConsumerOntology string   `json:"consumerOntology"`
	ConsumerVersion  int64    `json:"consumerVersion"`
	Alias            string   `json:"alias"`
	MinVersion       int64    `json:"minVersion"`
	Reasons          []string `json:"reasons"`
}

func extractReferencedAssets(compiled *spec.CompiledOntology, imp spec.OntologyImport) ReferencedExportAssets {
	vtSet := map[string]bool{}
	spSet := map[string]bool{}
	ifSet := map[string]bool{}
	otSet := map[string]bool{}
	ltSet := map[string]bool{}
	prefix := imp.Alias + "."

	if compiled != nil {
		for _, sp := range compiled.SharedProperties {
			if sp != nil && strings.HasPrefix(sp.ValueType, prefix) {
				vtSet[strings.TrimPrefix(sp.ValueType, prefix)] = true
			}
		}
		for _, ot := range compiled.ObjectTypes {
			if ot == nil {
				continue
			}
			for _, impl := range ot.Implements {
				if strings.HasPrefix(impl, prefix) {
					ifSet[strings.TrimPrefix(impl, prefix)] = true
				}
			}
			for _, prop := range ot.Properties {
				if prop == nil {
					continue
				}
				if strings.HasPrefix(prop.ValueType, prefix) {
					vtSet[strings.TrimPrefix(prop.ValueType, prefix)] = true
				}
				if strings.HasPrefix(prop.SharedProperty, prefix) {
					spSet[strings.TrimPrefix(prop.SharedProperty, prefix)] = true
				}
			}
		}
		for _, lt := range compiled.LinkTypes {
			if lt != nil && lt.TargetOntology == imp.Ontology {
				otSet[lt.To.ObjectType] = true
				ltSet[lt.APIName] = true
			}
		}
	}
	return ReferencedExportAssets{
		ValueTypes:       sortedSetKeys(vtSet),
		SharedProperties: sortedSetKeys(spSet),
		InterfaceTypes:   sortedSetKeys(ifSet),
		ObjectTypes:      sortedSetKeys(otSet),
		LinkTypes:        sortedSetKeys(ltSet),
	}
}

func sortedSetKeys(m map[string]bool) []string {
	if len(m) == 0 {
		return nil
	}
	out := make([]string, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	sort.Strings(out)
	return out
}

// loadUpstreamOntologies loads same-organization active compiled upstream ontologies referenced
// transitively by loaded files for FD001/FD002 validation and cycle checking.
func (s *Service) loadUpstreamOntologies(ctx context.Context, loaded []*spec.File) map[string]*spec.CompiledOntology {
	if s == nil || s.store == nil || s.store.db == nil {
		return nil
	}
	_, rootImports := spec.PeekOntologyImports(loaded)
	if len(rootImports) == 0 {
		return nil
	}
	out := map[string]*spec.CompiledOntology{}
	queue := make([]string, 0, len(rootImports))
	seen := map[string]bool{}
	for _, imp := range rootImports {
		name := strings.TrimSpace(imp.Ontology)
		if name != "" && !seen[name] {
			seen[name] = true
			queue = append(queue, name)
		}
	}
	for len(queue) > 0 {
		cur := queue[0]
		queue = queue[1:]
		up, err := s.store.GetActiveCompiled(ctx, cur)
		if err != nil || up == nil {
			continue
		}
		out[cur] = up
		for _, nextImp := range up.Imports {
			if nextImp.Ontology != "" && !seen[nextImp.Ontology] {
				seen[nextImp.Ontology] = true
				queue = append(queue, nextImp.Ontology)
			}
		}
	}
	return out
}

func (s *Service) compileLoadedForOrg(ctx context.Context, loaded []*spec.File) (*spec.CompiledOntology, spec.Diagnostics) {
	up := s.loadUpstreamOntologies(ctx, loaded)
	return spec.CompileWithOptions(loaded, spec.CompileOptions{Upstream: up})
}

func (s *Service) compileFilesForOrg(ctx context.Context, files []SourceFile) (*spec.CompiledOntology, spec.Diagnostics) {
	fsys := fstest.MapFS{}
	for _, f := range files {
		fsys[f.Path] = &fstest.MapFile{Data: []byte(f.Content)}
	}
	loaded, diags := spec.LoadFS(fsys, "")
	ont, cdiags := s.compileLoadedForOrg(ctx, loaded)
	all := append(diags, cdiags...)
	all.Sort()
	return ont, all
}

// SyncOntologyImportsTx replaces the consumer ontology's dependency rows in oms.ontology_import_ref.
func (s *Store) SyncOntologyImportsTx(ctx context.Context, tx DB, consumerOnt string, consumerVer int64, compiled *spec.CompiledOntology) error {
	orgID := tenant.OrgFrom(ctx)
	if _, err := tx.Exec(ctx,
		`DELETE FROM oms.ontology_import_ref WHERE org_id = $1 AND consumer_ontology = $2`,
		orgID, consumerOnt); err != nil {
		return err
	}
	if compiled == nil || len(compiled.Imports) == 0 {
		return nil
	}
	for _, imp := range compiled.Imports {
		refs := extractReferencedAssets(compiled, imp)
		rawRefs, err := json.Marshal(refs)
		if err != nil {
			return err
		}
		minVer := imp.MinVersion
		if minVer <= 0 {
			minVer = 1
		}
		if _, err := tx.Exec(ctx, `
INSERT INTO oms.ontology_import_ref
    (org_id, consumer_ontology, consumer_version, provider_ontology, alias, min_version, referenced_assets, updated_at)
VALUES ($1, $2, $3, $4, $5, $6, $7::jsonb, now())
ON CONFLICT (org_id, consumer_ontology, provider_ontology)
DO UPDATE SET
    consumer_version  = EXCLUDED.consumer_version,
    alias             = EXCLUDED.alias,
    min_version       = EXCLUDED.min_version,
    referenced_assets = EXCLUDED.referenced_assets,
    updated_at        = now()`,
			orgID, consumerOnt, consumerVer, imp.Ontology, imp.Alias, minVer, string(rawRefs)); err != nil {
			return err
		}
	}
	return nil
}

// ListOntologyDependencies returns both upstream imports of ontology and downstream consumers depending on it.
func (s *Store) ListOntologyDependencies(ctx context.Context, ontology string) (upstream, downstream []OntologyImportRef, err error) {
	orgID := tenant.OrgFrom(ctx)
	upstream = []OntologyImportRef{}
	downstream = []OntologyImportRef{}
	if s == nil || s.db == nil {
		return upstream, downstream, nil
	}
	scanRows := func(query string) ([]OntologyImportRef, error) {
		rows, qerr := s.db.Query(ctx, query, orgID, ontology)
		if qerr != nil {
			return nil, qerr
		}
		defer rows.Close()
		res := make([]OntologyImportRef, 0)
		for rows.Next() {
			var r OntologyImportRef
			var rawAssets []byte
			if serr := rows.Scan(&r.OrgID, &r.ConsumerOntology, &r.ConsumerVersion, &r.ProviderOntology, &r.Alias, &r.MinVersion, &rawAssets, &r.UpdatedAt); serr != nil {
				return nil, serr
			}
			_ = json.Unmarshal(rawAssets, &r.ReferencedAssets)
			res = append(res, r)
		}
		return res, rows.Err()
	}

	upstream, err = scanRows(`
SELECT org_id, consumer_ontology, consumer_version, provider_ontology, alias, min_version, referenced_assets, updated_at
FROM oms.ontology_import_ref
WHERE org_id = $1 AND consumer_ontology = $2
ORDER BY provider_ontology`)
	if err != nil {
		return nil, nil, err
	}
	downstream, err = scanRows(`
SELECT org_id, consumer_ontology, consumer_version, provider_ontology, alias, min_version, referenced_assets, updated_at
FROM oms.ontology_import_ref
WHERE org_id = $1 AND provider_ontology = $2
ORDER BY consumer_ontology`)
	if err != nil {
		return nil, nil, err
	}
	return upstream, downstream, nil
}

// GetFederationDependencies returns the exports, imports, imported target snapshots, and live
// upstream/downstream dependency rows for an ontology in the caller's organization.
func (s *Service) GetFederationDependencies(ctx context.Context, ontology string) (*FederationDependenciesResponse, error) {
	active, err := s.store.GetActiveCompiled(ctx, ontology)
	if err != nil {
		if err == ErrNoActive {
			return nil, apperr.NotFound("ontology %q not found", ontology)
		}
		return nil, err
	}
	upstream, downstream, err := s.store.ListOntologyDependencies(ctx, ontology)
	if err != nil {
		return nil, err
	}
	resp := &FederationDependenciesResponse{
		Ontology:            ontology,
		UpstreamProviders:   upstream,
		DownstreamConsumers: downstream,
	}
	if active != nil {
		resp.Version = active.Version
		resp.Exports = active.Exports
		resp.Imports = active.Imports
		resp.ImportedObjectTypes = active.ImportedObjectTypes
	}
	return resp, nil
}

// DeleteOntology deletes an ontology's metadata in the current organization if and only if
// no active downstream ontology in the organization imports it; otherwise returns 409 ONTOLOGY_HAS_DEPENDENTS.
func (s *Service) DeleteOntology(ctx context.Context, ontology, actor string) error {
	_, downstream, err := s.store.ListOntologyDependencies(ctx, ontology)
	if err != nil {
		return err
	}
	if len(downstream) > 0 {
		names := make([]string, len(downstream))
		for i, d := range downstream {
			names[i] = d.ConsumerOntology
		}
		return apperr.Conflict("ONTOLOGY_HAS_DEPENDENTS",
			"cannot delete ontology %q while %d downstream ontology(s) import its exported contracts: %s",
			ontology, len(downstream), strings.Join(names, ", ")).
			WithDetails(map[string]any{"dependents": downstream})
	}

	orgID := tenant.OrgFrom(ctx)
	tx, err := s.store.db.Begin(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback(ctx) //nolint:errcheck
	if err := tenant.ApplyTx(ctx, tx); err != nil {
		return err
	}
	// Clean dependent metadata rows belonging exclusively to this ontology in tenant scope.
	// oms.proposal_comment and oms.proposal_review cascade via proposal_id FK on oms.change_proposal.
	statements := []string{
		`DELETE FROM oms.ontology_import_ref WHERE org_id = $1 AND consumer_ontology = $2`,
		`DELETE FROM oms.change_proposal WHERE org_id = $1 AND ontology = $2`,
		`DELETE FROM oms.branch_protection WHERE org_id = $1 AND ontology = $2`,
		`DELETE FROM oms.code_sequence WHERE org_id = $1 AND ontology = $2`,
		`DELETE FROM oms.code_rule WHERE org_id = $1 AND ontology = $2`,
		`DELETE FROM oms.type_registry WHERE org_id = $1 AND ontology = $2`,
		`DELETE FROM oms.migration_backfill_job WHERE org_id = $1 AND ontology = $2`,
		`DELETE FROM oms.applied_migration WHERE org_id = $1 AND ontology = $2`,
		`DELETE FROM oms.branch WHERE org_id = $1 AND ontology = $2`,
		`DELETE FROM oms.ontology_version_file WHERE org_id = $1 AND ontology = $2`,
		`DELETE FROM oms.ontology_version WHERE org_id = $1 AND ontology = $2`,
	}
	for _, stmt := range statements {
		if _, err := tx.Exec(ctx, stmt, orgID, ontology); err != nil {
			return err
		}
	}
	tag, err := tx.Exec(ctx, `DELETE FROM oms.ontology WHERE org_id = $1 AND api_name = $2`, orgID, ontology)
	if err != nil {
		return err
	}
	if tag.RowsAffected() == 0 {
		return apperr.NotFound("ontology %q not found", ontology)
	}
	if err := tx.Commit(ctx); err != nil {
		return err
	}
	s.recordStudioAudit(ctx, ontology, MainBranch, "ONTOLOGY_DELETE", actor,
		"Deleted ontology metadata after verifying zero downstream federation dependents", nil)
	return nil
}

// evaluateCrossOntologyConsumersGate implements OMS Proposal Gate 7 (cross_ontology_consumers):
// fails merge if an upstream proposal un-exports or incompatibly alters an asset referenced
// by any active downstream ontology in the same organization.
func (s *Service) evaluateCrossOntologyConsumersGate(
	ctx context.Context,
	ontology string,
	mainOnt *spec.CompiledOntology,
	branchOnt *spec.CompiledOntology,
) (ProposalCheck, string) {
	_, downstream, err := s.store.ListOntologyDependencies(ctx, ontology)
	if err != nil {
		return ProposalCheck{
			Name:    "cross_ontology_consumers",
			Status:  CheckFail,
			Summary: fmt.Sprintf("Failed to inspect downstream ontology consumers: %v", err),
		}, "cross_ontology_consumers_broken"
	}
	if len(downstream) == 0 || branchOnt == nil {
		return ProposalCheck{
			Name:    "cross_ontology_consumers",
			Status:  CheckPass,
			Summary: "No downstream ontologies depend on exported contracts of this ontology",
			Details: map[string]any{
				"totalConsumers":    len(downstream),
				"impactedCount":     0,
				"impactedConsumers": []CrossOntologyConsumerImpact{},
			},
		}, ""
	}

	impacts := evaluateCrossOntologyImpacts(mainOnt, branchOnt, downstream)
	if len(impacts) > 0 {
		return ProposalCheck{
			Name:    "cross_ontology_consumers",
			Status:  CheckFail,
			Summary: fmt.Sprintf("%d / %d downstream ontology consumer(s) broken by exported contract changes", len(impacts), len(downstream)),
			Details: map[string]any{
				"totalConsumers":    len(downstream),
				"impactedCount":     len(impacts),
				"impactedConsumers": impacts,
			},
		}, "cross_ontology_consumers_broken"
	}
	return ProposalCheck{
		Name:    "cross_ontology_consumers",
		Status:  CheckPass,
		Summary: fmt.Sprintf("All %d downstream ontology consumer(s) remain compatible", len(downstream)),
		Details: map[string]any{
			"totalConsumers":    len(downstream),
			"impactedCount":     0,
			"impactedConsumers": []CrossOntologyConsumerImpact{},
		},
	}, ""
}

func evaluateCrossOntologyImpacts(mainOnt, branchOnt *spec.CompiledOntology, downstream []OntologyImportRef) []CrossOntologyConsumerImpact {
	var expVT, expSP, expIF, expOT []string
	if branchOnt != nil && branchOnt.Exports != nil {
		expVT = branchOnt.Exports.ValueTypes
		expSP = branchOnt.Exports.SharedProperties
		expIF = branchOnt.Exports.InterfaceTypes
		expOT = branchOnt.Exports.ObjectTypes
	}

	impacts := make([]CrossOntologyConsumerImpact, 0)
	for _, ref := range downstream {
		var reasons []string
		for _, vtName := range ref.ReferencedAssets.ValueTypes {
			if !slices.Contains(expVT, vtName) {
				reasons = append(reasons, fmt.Sprintf("valueType %q removed from exports", vtName))
				continue
			}
			newVT := branchOnt.ValueTypes[vtName]
			if newVT == nil {
				reasons = append(reasons, fmt.Sprintf("valueType %q deleted", vtName))
				continue
			}
			if mainOnt != nil && mainOnt.ValueTypes[vtName] != nil && mainOnt.ValueTypes[vtName].BaseType != newVT.BaseType {
				reasons = append(reasons, fmt.Sprintf("valueType %q baseType changed %s -> %s", vtName, mainOnt.ValueTypes[vtName].BaseType, newVT.BaseType))
			}
		}
		for _, spName := range ref.ReferencedAssets.SharedProperties {
			if !slices.Contains(expSP, spName) {
				reasons = append(reasons, fmt.Sprintf("sharedProperty %q removed from exports", spName))
				continue
			}
			newSP := branchOnt.SharedProperties[spName]
			if newSP == nil {
				reasons = append(reasons, fmt.Sprintf("sharedProperty %q deleted", spName))
				continue
			}
			if mainOnt != nil && mainOnt.SharedProperties[spName] != nil && mainOnt.SharedProperties[spName].Type.String() != newSP.Type.String() {
				reasons = append(reasons, fmt.Sprintf("sharedProperty %q type changed %s -> %s", spName, mainOnt.SharedProperties[spName].Type, newSP.Type))
			}
		}
		for _, ifName := range ref.ReferencedAssets.InterfaceTypes {
			if !slices.Contains(expIF, ifName) {
				reasons = append(reasons, fmt.Sprintf("interfaceType %q removed from exports", ifName))
				continue
			}
			newIF := branchOnt.InterfaceTypes[ifName]
			if newIF == nil {
				reasons = append(reasons, fmt.Sprintf("interfaceType %q deleted", ifName))
				continue
			}
			if mainOnt != nil && mainOnt.InterfaceTypes[ifName] != nil {
				oldIF := mainOnt.InterfaceTypes[ifName]
				for pn, np := range newIF.Properties {
					op := oldIF.Properties[pn]
					if op == nil {
						reasons = append(reasons, fmt.Sprintf("interfaceType %q added new property %q breaking downstream implementers", ifName, pn))
					} else if op.Type.String() != np.Type.String() {
						reasons = append(reasons, fmt.Sprintf("interfaceType %q property %q type changed %s -> %s", ifName, pn, op.Type, np.Type))
					} else if !op.Required && np.Required {
						reasons = append(reasons, fmt.Sprintf("interfaceType %q property %q tightened to required", ifName, pn))
					}
				}
			}
		}
		for _, otName := range ref.ReferencedAssets.ObjectTypes {
			if !slices.Contains(expOT, otName) {
				reasons = append(reasons, fmt.Sprintf("objectType %q removed from exports", otName))
				continue
			}
			newOT := branchOnt.ObjectTypes[otName]
			if newOT == nil {
				reasons = append(reasons, fmt.Sprintf("objectType %q deleted", otName))
				continue
			}
			if mainOnt != nil && mainOnt.ObjectTypes[otName] != nil {
				oldOT := mainOnt.ObjectTypes[otName]
				oldPK := oldOT.Properties[oldOT.PrimaryKey]
				newPK := newOT.Properties[newOT.PrimaryKey]
				if oldPK != nil && newPK != nil && oldPK.Type.Base != newPK.Type.Base {
					reasons = append(reasons, fmt.Sprintf("objectType %q primaryKey type changed %s -> %s", otName, oldPK.Type, newPK.Type))
				}
			}
		}
		if len(reasons) > 0 {
			sort.Strings(reasons)
			impacts = append(impacts, CrossOntologyConsumerImpact{
				ConsumerOntology: ref.ConsumerOntology,
				ConsumerVersion:  ref.ConsumerVersion,
				Alias:            ref.Alias,
				MinVersion:       ref.MinVersion,
				Reasons:          reasons,
			})
		}
	}
	return impacts
}

func (h *Handler) getFederationDependencies(w http.ResponseWriter, r *http.Request) {
	ont := chi.URLParam(r, "ont")
	res, err := h.svc.GetFederationDependencies(r.Context(), ont)
	if err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	httpx.WriteJSON(w, http.StatusOK, res)
}

func (h *Handler) deleteOntology(w http.ResponseWriter, r *http.Request) {
	ont := chi.URLParam(r, "ont")
	if err := h.svc.DeleteOntology(r.Context(), ont, principalFrom(r).ID); err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	httpx.WriteJSON(w, http.StatusOK, map[string]any{"ontology": ont, "deleted": true})
}
