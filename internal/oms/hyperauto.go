package oms

import (
	"bytes"
	"cmp"
	"context"
	"errors"
	"fmt"
	"net/http"
	"path"
	"regexp"
	"sort"
	"strings"

	"github.com/go-chi/chi/v5"
	"gopkg.in/yaml.v3"

	"github.com/acme/ontology/internal/connector"
	"github.com/acme/ontology/internal/indexer"
	"github.com/acme/ontology/internal/platform/apperr"
	"github.com/acme/ontology/internal/platform/httpx"
	"github.com/acme/ontology/internal/spec"
)

// HyperAutoDiscoverRequest configures a zero-row read-only catalog discovery scan on one connector.
type HyperAutoDiscoverRequest struct {
	Branch              string `json:"branch,omitempty"`
	Schema              string `json:"schema,omitempty"`
	Prefix              string `json:"prefix,omitempty"`
	MaxTables           int    `json:"maxTables,omitempty"`
	InferHeuristicLinks bool   `json:"inferHeuristicLinks,omitempty"`
}

// HyperAutoTableSelection selects or skips one discovered source table during draft-branch bootstrap.
type HyperAutoTableSelection struct {
	Table              string  `json:"table"`
	Skip               bool    `json:"skip,omitempty"`
	ObjectType         string  `json:"objectType,omitempty"`
	SelectedPrimaryKey string  `json:"selectedPrimaryKey,omitempty"`
	TitleProperty      string  `json:"titleProperty,omitempty"`
	TimestampColumn    *string `json:"timestampColumn,omitempty"`
}

// HyperAutoBootstrapRequest asks OMS to synthesize or incrementally update ObjectTypes and LinkTypes
// on an OPEN draft branch via lossless YAML AST merging.
type HyperAutoBootstrapRequest struct {
	Connector           string                    `json:"connector"`
	Schema              string                    `json:"schema,omitempty"`
	Prefix              string                    `json:"prefix,omitempty"`
	MaxTables           int                       `json:"maxTables,omitempty"`
	Tables              []HyperAutoTableSelection `json:"tables,omitempty"`
	IncludeLinks        *bool                     `json:"includeLinks,omitempty"`
	InferHeuristicLinks bool                      `json:"inferHeuristicLinks,omitempty"`
	DryRun              bool                      `json:"dryRun,omitempty"`
	PolishLabels        bool                      `json:"polishLabels,omitempty"`
	ProviderMode        string                    `json:"providerMode,omitempty"`
}

// HyperAutoAddedProperty records one physical column incrementally added to an existing ObjectType.
type HyperAutoAddedProperty struct {
	ObjectType string `json:"objectType"`
	Property   string `json:"property"`
	Column     string `json:"column"`
	Type       string `json:"type"`
}

// HyperAutoBootstrapResponse returns the dry-run preview or persisted draft-branch result.
type HyperAutoBootstrapResponse struct {
	Ontology           string                   `json:"ontology"`
	Branch             string                   `json:"branch"`
	Connector          string                   `json:"connector"`
	ConnectorKind      string                   `json:"connectorKind"`
	DryRun             bool                     `json:"dryRun"`
	SavedVersion       int64                    `json:"savedVersion,omitempty"`
	Valid              bool                     `json:"valid"`
	AddedObjectTypes   []string                 `json:"addedObjectTypes"`
	UpdatedObjectTypes []string                 `json:"updatedObjectTypes"`
	AddedProperties    []HyperAutoAddedProperty `json:"addedProperties"`
	AddedLinkTypes     []string                 `json:"addedLinkTypes"`
	SkippedTables      []string                 `json:"skippedTables"`
	ChangedFiles       []string                 `json:"changedFiles"`
	ProposedFiles      []SourceFile             `json:"proposedFiles"`
	UnifiedDiff        string                   `json:"unifiedDiff"`
	Diagnostics        spec.Diagnostics         `json:"diagnostics"`
	ChangeSet          spec.ChangeSet           `json:"changeset"`
	Impact             *spec.ImpactReport       `json:"impact,omitempty"`
}

func (s *Service) discoverer() ConnectorDiscoverer {
	if s.discoverFn != nil {
		return s.discoverFn
	}
	return indexer.DiscoverConnector
}

func mapDiscoveryError(connectorName string, err error) error {
	switch {
	case err == nil:
		return nil
	case errors.Is(err, indexer.ErrDiscoveryUnsupportedKind):
		return apperr.New(http.StatusUnprocessableEntity, "UNSUPPORTED_CONNECTOR_KIND", "%v", err)
	case errors.Is(err, indexer.ErrPlatformDatabase):
		return apperr.New(http.StatusForbidden, "PLATFORM_DATABASE_FORBIDDEN", "connector %q points to an ontology platform database and cannot be discovered", connectorName)
	case errors.Is(err, indexer.ErrDiscoveryEgressRequired):
		return apperr.New(http.StatusForbidden, "EGRESS_POLICY_REQUIRED", "egress policy is required to discover connector %q", connectorName)
	case errors.Is(err, indexer.ErrNotConfigured):
		return apperr.BadRequest("CONNECTOR_NOT_CONFIGURED", "connector %q %v", connectorName, err)
	default:
		var cerr *connector.Error
		if errors.As(err, &cerr) {
			return apperr.BadRequest("CONNECTOR_NOT_CONFIGURED", "connector %q %s", connectorName, cerr.Reason)
		}
		return apperr.New(http.StatusBadGateway, "CONNECTOR_DISCOVERY_FAILED", "metadata discovery failed for connector %q: %v", connectorName, err)
	}
}

func normalizeTableKey(table string) string {
	t := strings.ToLower(strings.TrimSpace(table))
	t = strings.TrimPrefix(t, "public.")
	return t
}

func existingObjectTypesByTable(ont *spec.CompiledOntology, connectorName string) map[string]string {
	out := map[string]string{}
	if ont == nil {
		return out
	}
	for _, ot := range ont.ObjectTypes {
		if ot == nil {
			continue
		}
		for _, ds := range ot.EffectiveDatasources() {
			if ds == nil || ds.Connector != connectorName || strings.TrimSpace(ds.Table) == "" {
				continue
			}
			out[strings.ToLower(strings.TrimSpace(ds.Table))] = ot.APIName
			out[normalizeTableKey(ds.Table)] = ot.APIName
		}
	}
	return out
}

// DiscoverConnector runs a read-only zero-row metadata scan against a declared ontology connector.
func (s *Service) DiscoverConnector(
	ctx context.Context,
	ontology, connectorName string,
	req HyperAutoDiscoverRequest,
	addr connector.Addresses,
	actor string,
) (*indexer.DiscoveryReport, error) {
	trimmedBranch := strings.TrimSpace(req.Branch)
	var (
		ont *spec.CompiledOntology
		err error
	)
	if trimmedBranch != "" && trimmedBranch != MainBranch {
		ont, err = s.GetBranchCompiled(ctx, ontology, trimmedBranch)
	} else {
		ont, err = s.store.GetActiveCompiled(ctx, ontology)
	}
	if err != nil || ont == nil {
		return nil, errOrNotFound(err, ontology)
	}
	conn, ok := ont.Connectors[connectorName]
	if !ok {
		return nil, apperr.NotFound("connector %q not found in ontology %q", connectorName, ontology)
	}
	if !indexer.SupportsMetadataDiscovery(conn.Kind) {
		return nil, apperr.New(http.StatusUnprocessableEntity, "UNSUPPORTED_CONNECTOR_KIND",
			"connector %q has kind %q which does not support metadata discovery", connectorName, conn.Kind)
	}
	rep, err := s.discoverer()(ctx, addr, connectorName, conn, indexer.DiscoverOptions{
		Schema:              req.Schema,
		Prefix:              req.Prefix,
		MaxTables:           req.MaxTables,
		InferHeuristicLinks: req.InferHeuristicLinks,
	})
	if err != nil {
		return nil, mapDiscoveryError(connectorName, err)
	}
	existing := existingObjectTypesByTable(ont, connectorName)
	for i := range rep.Tables {
		tbl := &rep.Tables[i]
		if otName, ok := existing[strings.ToLower(tbl.Table)]; ok {
			tbl.ExistingObjectType = otName
		} else if otName, ok := existing[normalizeTableKey(tbl.Table)]; ok {
			tbl.ExistingObjectType = otName
		}
	}
	auditBranch := cmp.Or(trimmedBranch, MainBranch)
	s.recordStudioAudit(ctx, ontology, auditBranch, "HYPERAUTO_DISCOVER", actor,
		fmt.Sprintf("Discovered %d table(s) from connector %s (%s)", len(rep.Tables), connectorName, rep.ConnectorKind),
		map[string]any{
			"connector":     connectorName,
			"connectorKind": rep.ConnectorKind,
			"tableCount":    len(rep.Tables),
			"truncated":     rep.Truncated,
		})
	return rep, nil
}

// BootstrapBranchHyperAuto discovers source metadata and losslessly merges ObjectTypes and LinkTypes
// onto an OPEN draft branch without overwriting hand-authored governance, security, or action specs.
func (s *Service) BootstrapBranchHyperAuto(
	ctx context.Context,
	ontology, branch string,
	req HyperAutoBootstrapRequest,
	addr connector.Addresses,
	callerReq CopilotGeneratorRequest,
	actor string,
) (*HyperAutoBootstrapResponse, error) {
	// Guardrail 1: Hard draft-branch lock (main and closed/merged branches forbidden).
	trimmedBranch := strings.TrimSpace(branch)
	if trimmedBranch == "" || trimmedBranch == MainBranch {
		return nil, apperr.New(http.StatusForbidden, "HYPERAUTO_MAIN_FORBIDDEN",
			"HyperAuto bootstrap is restricted to OPEN draft branches and cannot write to %q", MainBranch)
	}
	connName := strings.TrimSpace(req.Connector)
	if connName == "" {
		return nil, apperr.BadRequest("CONNECTOR_REQUIRED", "connector is required")
	}
	b, err := s.store.GetBranch(ctx, ontology, trimmedBranch)
	if err != nil || b == nil {
		return nil, errOrNotFound(err, trimmedBranch)
	}
	if b.Status != "OPEN" {
		return nil, apperr.New(http.StatusForbidden, "HYPERAUTO_MAIN_FORBIDDEN",
			"draft branch %q has status %s and cannot accept HyperAuto bootstrap writes", trimmedBranch, b.Status)
	}

	branchFilesResp, err := s.GetBranchFiles(ctx, ontology, trimmedBranch)
	if err != nil {
		return nil, err
	}
	baseFiles := branchFilesResp.Files
	branchOnt, cdiags := s.compileFilesForOrg(ctx, baseFiles)
	if branchOnt == nil {
		return nil, apperr.BadRequest("BRANCH_INVALID", "current branch %q cannot be compiled: %s", trimmedBranch, cdiags)
	}
	conn, ok := branchOnt.Connectors[connName]
	if !ok {
		return nil, apperr.NotFound("connector %q not found on branch %q", connName, trimmedBranch)
	}
	if !indexer.SupportsMetadataDiscovery(conn.Kind) {
		return nil, apperr.New(http.StatusUnprocessableEntity, "UNSUPPORTED_CONNECTOR_KIND",
			"connector %q has kind %q which does not support metadata discovery", connName, conn.Kind)
	}

	rep, err := s.discoverer()(ctx, addr, connName, conn, indexer.DiscoverOptions{
		Schema:              req.Schema,
		Prefix:              req.Prefix,
		MaxTables:           req.MaxTables,
		InferHeuristicLinks: req.InferHeuristicLinks,
	})
	if err != nil {
		return nil, mapDiscoveryError(connName, err)
	}

	includeLinks := true
	if req.IncludeLinks != nil {
		includeLinks = *req.IncludeLinks
	}

	// Build explicit selection lookup.
	selByTable := map[string]HyperAutoTableSelection{}
	for _, sel := range req.Tables {
		key := strings.ToLower(strings.TrimSpace(sel.Table))
		if key != "" {
			selByTable[key] = sel
			selByTable[normalizeTableKey(sel.Table)] = sel
		}
	}
	explicitList := len(req.Tables) > 0
	existingByTable := existingObjectTypesByTable(branchOnt, connName)

	type resolvedTable struct {
		discovered   indexer.DiscoveredTable
		selection    HyperAutoTableSelection
		existingOT   string
		targetOT     string
		pkColumn     string
		pkProperty   string
		titleProp    string
		timestampCol string
	}
	var (
		selected       []resolvedTable
		skippedTables  []string
		unresolvedPK   []map[string]any
		usedNewOTNames = map[string]bool{}
	)
	for name := range branchOnt.ObjectTypes {
		usedNewOTNames[name] = true
	}

	for _, tbl := range rep.Tables {
		sel, hasSel := selByTable[strings.ToLower(tbl.Table)]
		if !hasSel {
			sel, hasSel = selByTable[normalizeTableKey(tbl.Table)]
		}
		if !hasSel {
			sel, hasSel = selByTable[strings.ToLower(tbl.Name)]
		}
		if (explicitList && !hasSel) || sel.Skip {
			skippedTables = append(skippedTables, tbl.Table)
			continue
		}

		existingOT := existingByTable[strings.ToLower(tbl.Table)]
		if existingOT == "" {
			existingOT = existingByTable[normalizeTableKey(tbl.Table)]
		}
		targetOT := existingOT
		if targetOT == "" {
			if custom := strings.TrimSpace(sel.ObjectType); custom != "" {
				if !reHyperAutoTypeName.MatchString(custom) {
					return nil, apperr.BadRequest("INVALID_OBJECT_TYPE_NAME", "objectType %q must be PascalCase matching ^[A-Z][a-zA-Z0-9]*$", custom)
				}
				if _, dup := branchOnt.ObjectTypes[custom]; dup {
					existingOT = custom
				}
				targetOT = custom
			} else {
				cand := tbl.SuggestedObjectType
				if usedNewOTNames[cand] {
					// If the existing ObjectType uses the same table, we already matched existingOT above;
					// otherwise disambiguate to avoid clobbering an unrelated ObjectType.
					for n := 2; usedNewOTNames[cand]; n++ {
						cand = fmt.Sprintf("%s%d", tbl.SuggestedObjectType, n)
					}
				}
				targetOT = cand
			}
			if existingOT == "" {
				usedNewOTNames[targetOT] = true
			}
		}

		// Guardrail 2: Enforce explicit single-column PK resolution for new composite/no-PK tables.
		var pkCol, pkProp string
		if existingOT == "" {
			chosenPK := strings.TrimSpace(sel.SelectedPrimaryKey)
			if chosenPK != "" {
				col := findDiscoveredColumn(tbl.Columns, chosenPK)
				if col == nil {
					return nil, apperr.New(http.StatusUnprocessableEntity, "INVALID_PRIMARY_KEY_COLUMN",
						"selectedPrimaryKey %q does not exist on table %q", chosenPK, tbl.Table)
				}
				if !col.ValidKeyCandidate {
					return nil, apperr.New(http.StatusUnprocessableEntity, "INVALID_PRIMARY_KEY_COLUMN",
						"selectedPrimaryKey %q on table %q has ontology type %q; primaryKey must be string, uuid, integer, or long",
						col.Name, tbl.Table, col.OntologyType)
				}
				pkCol = col.Name
				pkProp = col.SuggestedProperty
			} else if tbl.Status == indexer.DiscoverStatusReady && tbl.SuggestedPrimaryKeyColumn != "" {
				pkCol = tbl.SuggestedPrimaryKeyColumn
				pkProp = tbl.SuggestedPrimaryKeyProperty
			} else {
				candidates := make([]string, 0)
				for _, c := range tbl.Columns {
					if c.ValidKeyCandidate {
						candidates = append(candidates, c.Name)
					}
				}
				unresolvedPK = append(unresolvedPK, map[string]any{
					"table":             tbl.Table,
					"status":            indexer.DiscoverStatusRequiresKeySelection,
					"primaryKeyColumns": tbl.PrimaryKeyColumns,
					"keyCandidates":     candidates,
				})
				continue
			}
		}

		titleProp := strings.TrimSpace(sel.TitleProperty)
		if titleProp == "" {
			titleProp = cmp.Or(tbl.SuggestedTitleProperty, pkProp)
		}
		tsCol := tbl.SuggestedTimestampColumn
		if sel.TimestampColumn != nil {
			tsCol = strings.TrimSpace(*sel.TimestampColumn)
		}
		selected = append(selected, resolvedTable{
			discovered:   tbl,
			selection:    sel,
			existingOT:   existingOT,
			targetOT:     targetOT,
			pkColumn:     pkCol,
			pkProperty:   pkProp,
			titleProp:    titleProp,
			timestampCol: tsCol,
		})
	}

	if len(unresolvedPK) > 0 {
		return nil, apperr.New(http.StatusUnprocessableEntity, "COMPOSITE_PK_REQUIRES_KEY_SELECTION",
			"%d selected table(s) require explicit selectedPrimaryKey or skip: true before bootstrap", len(unresolvedPK)).
			WithDetails(map[string]any{"tables": unresolvedPK})
	}

	// Guardrail 3: Optional bilingual label polishing must fail closed if LLM provider is unconfigured.
	if req.PolishLabels && s.copilotGen == nil {
		return nil, apperr.New(http.StatusServiceUnavailable, "LLM_PROVIDER_NOT_CONFIGURED",
			"polishLabels requires an active LLM provider (ONTO_AGENT_URL is not configured)")
	}

	// Perform lossless yaml.v3 AST merge against baseFiles.
	mergePlan := make([]hyperAutoTablePlan, 0, len(selected))
	for _, st := range selected {
		mergePlan = append(mergePlan, hyperAutoTablePlan{
			Table:        st.discovered,
			ExistingOT:   st.existingOT,
			TargetOT:     st.targetOT,
			PKColumn:     st.pkColumn,
			PKProperty:   st.pkProperty,
			TitleProp:    st.titleProp,
			TimestampCol: st.timestampCol,
		})
	}
	mergeRes, err := mergeHyperAutoAST(baseFiles, branchOnt, connName, mergePlan, includeLinks)
	if err != nil {
		return nil, err
	}

	// Optional LLM bilingual label polishing: ONLY copies displayName/description/i18n onto newly added nodes.
	if req.PolishLabels && (len(mergeRes.AddedObjectTypes) > 0 || len(mergeRes.AddedProperties) > 0 || len(mergeRes.AddedLinkTypes) > 0) {
		mode := strings.ToLower(strings.TrimSpace(req.ProviderMode))
		if mode == "" {
			mode = copilotProviderModeLive
		}
		if mode != copilotProviderModeLive && mode != copilotProviderModeReplay {
			return nil, apperr.BadRequest("INVALID_PROVIDER_MODE", "providerMode must be 'live' or 'replay', got %q", req.ProviderMode)
		}
		polished, perr := s.polishHyperAutoLabelsOnly(ctx, ontology, trimmedBranch, mode, callerReq, mergeRes)
		if perr != nil {
			return nil, perr
		}
		mergeRes.Files = polished
	}

	// Guardrail 4: Full spec.Compile + JSON Schema validation before returning/persisting.
	valRes, err := s.ValidateBranchFiles(ctx, ontology, trimmedBranch, mergeRes.Files)
	if err != nil {
		return nil, err
	}
	unifiedDiff := UnifiedDiffFiles(baseFiles, mergeRes.Files)
	changedFiles := changedSourceFilePaths(baseFiles, mergeRes.Files)
	if !valRes.Valid {
		return nil, apperr.New(http.StatusUnprocessableEntity, "HYPERAUTO_COMPILE_FAILED",
			"HyperAuto generated ontology definitions failed validation").
			WithDetails(map[string]any{
				"diagnostics": valRes.Diagnostics,
				"unifiedDiff": unifiedDiff,
			})
	}

	var savedVer int64
	if !req.DryRun && len(changedFiles) > 0 {
		pub, perr := s.PublishBranch(ctx, ontology, trimmedBranch, mergeRes.Files, actor)
		if perr != nil {
			return nil, perr
		}
		savedVer = pub.Version
		s.recordStudioAudit(ctx, ontology, trimmedBranch, "HYPERAUTO_BOOTSTRAP", actor,
			fmt.Sprintf("HyperAuto bootstrap from %s: +%d types, ~%d updated, +%d props, +%d links (v%d)",
				connName, len(mergeRes.AddedObjectTypes), len(mergeRes.UpdatedObjectTypes),
				len(mergeRes.AddedProperties), len(mergeRes.AddedLinkTypes), savedVer),
			map[string]any{
				"connector":          connName,
				"connectorKind":      rep.ConnectorKind,
				"savedVersion":       savedVer,
				"addedObjectTypes":   mergeRes.AddedObjectTypes,
				"updatedObjectTypes": mergeRes.UpdatedObjectTypes,
				"addedProperties":    len(mergeRes.AddedProperties),
				"addedLinkTypes":     mergeRes.AddedLinkTypes,
				"polishLabels":       req.PolishLabels,
			})
	}

	if skippedTables == nil {
		skippedTables = []string{}
	}
	return &HyperAutoBootstrapResponse{
		Ontology:           ontology,
		Branch:             trimmedBranch,
		Connector:          connName,
		ConnectorKind:      rep.ConnectorKind,
		DryRun:             req.DryRun,
		SavedVersion:       savedVer,
		Valid:              valRes.Valid,
		AddedObjectTypes:   nonNilStrings(mergeRes.AddedObjectTypes),
		UpdatedObjectTypes: nonNilStrings(mergeRes.UpdatedObjectTypes),
		AddedProperties:    nonNilAddedProps(mergeRes.AddedProperties),
		AddedLinkTypes:     nonNilStrings(mergeRes.AddedLinkTypes),
		SkippedTables:      skippedTables,
		ChangedFiles:       changedFiles,
		ProposedFiles:      mergeRes.Files,
		UnifiedDiff:        unifiedDiff,
		Diagnostics:        valRes.Diagnostics,
		ChangeSet:          valRes.ChangeSet,
		Impact:             valRes.Impact,
	}, nil
}

var reHyperAutoTypeName = regexp.MustCompile(`^[A-Z][a-zA-Z0-9]*$`)

func findDiscoveredColumn(cols []indexer.DiscoveredColumn, name string) *indexer.DiscoveredColumn {
	for i := range cols {
		if strings.EqualFold(cols[i].Name, name) {
			return &cols[i]
		}
	}
	return nil
}

type hyperAutoTablePlan struct {
	Table        indexer.DiscoveredTable
	ExistingOT   string
	TargetOT     string
	PKColumn     string
	PKProperty   string
	TitleProp    string
	TimestampCol string
}

type hyperAutoMergeResult struct {
	Files              []SourceFile
	AddedObjectTypes   []string
	UpdatedObjectTypes []string
	AddedProperties    []HyperAutoAddedProperty
	AddedLinkTypes     []string
	AddedOTFilePaths   map[string]string
}

type parsedASTFile struct {
	Path    string
	Raw     string
	Doc     *yaml.Node
	Dirty   bool
	NewFile bool
}

type astObjectTypeLocator struct {
	FileIdx int
	Node    *yaml.Node // MappingNode of one ObjectType
	APIName string
}

type effectiveOTMeta struct {
	APIName      string
	PrimaryKey   string
	PKSourceCol  string
	PKBaseType   spec.BaseType
	PropTypes    map[string]spec.BaseType
	ColToProp    map[string]string
	UsedNavNames map[string]bool
}

// mergeHyperAutoAST losslessly merges discovered tables, columns, and foreign-key links into
// existing branch YAML files using yaml.v3 AST nodes, leaving untouched files byte-for-byte intact
// and preserving 100% of hand-authored security/governance/action/stateMachine/cipher/derived blocks.
func mergeHyperAutoAST(
	baseFiles []SourceFile,
	branchOnt *spec.CompiledOntology,
	connectorName string,
	plans []hyperAutoTablePlan,
	includeLinks bool,
) (*hyperAutoMergeResult, error) {
	parsed := make([]*parsedASTFile, 0, len(baseFiles)+len(plans)+1)
	fileByPath := map[string]int{}
	otLocators := map[string]*astObjectTypeLocator{}
	linkFileIdx := -1
	var linkSeqNode *yaml.Node

	for _, f := range baseFiles {
		clean := strings.TrimPrefix(path.Clean("/"+strings.TrimSpace(f.Path)), "/")
		if clean == "" {
			continue
		}
		var doc yaml.Node
		if err := yaml.Unmarshal([]byte(f.Content), &doc); err != nil {
			return nil, fmt.Errorf("parse branch file %q: %w", clean, err)
		}
		pf := &parsedASTFile{Path: clean, Raw: f.Content, Doc: &doc}
		idx := len(parsed)
		parsed = append(parsed, pf)
		fileByPath[clean] = idx

		if len(doc.Content) == 0 || doc.Content[0].Kind != yaml.MappingNode {
			continue
		}
		root := doc.Content[0]
		if otNode := yamlMapValue(root, "objectType"); otNode != nil && otNode.Kind == yaml.MappingNode {
			if apiName := yamlScalarString(yamlMapValue(otNode, "apiName")); apiName != "" {
				otLocators[apiName] = &astObjectTypeLocator{FileIdx: idx, Node: otNode, APIName: apiName}
			}
		}
		if otsNode := yamlMapValue(root, "objectTypes"); otsNode != nil && otsNode.Kind == yaml.SequenceNode {
			for _, item := range otsNode.Content {
				if item.Kind != yaml.MappingNode {
					continue
				}
				if apiName := yamlScalarString(yamlMapValue(item, "apiName")); apiName != "" {
					otLocators[apiName] = &astObjectTypeLocator{FileIdx: idx, Node: item, APIName: apiName}
				}
			}
		}
		if ltsNode := yamlMapValue(root, "linkTypes"); ltsNode != nil && ltsNode.Kind == yaml.SequenceNode {
			if linkFileIdx == -1 || clean == "link-types.yaml" {
				linkFileIdx = idx
				linkSeqNode = ltsNode
			}
		}
	}

	// Track effective object type schemas after merge for FK link synthesis.
	otMeta := map[string]*effectiveOTMeta{}
	tableToOT := map[string]string{}

	for _, ot := range branchOnt.ObjectTypes {
		if ot == nil {
			continue
		}
		m := &effectiveOTMeta{
			APIName:      ot.APIName,
			PrimaryKey:   ot.PrimaryKey,
			PropTypes:    map[string]spec.BaseType{},
			ColToProp:    map[string]string{},
			UsedNavNames: map[string]bool{},
		}
		for propName, prop := range ot.Properties {
			m.PropTypes[propName] = prop.Type.Base
			m.UsedNavNames[propName] = true
			m.ColToProp[strings.ToLower(propName)] = propName
			m.ColToProp[strings.ToLower(spec.ToSnake(propName))] = propName
		}
		if pkProp := ot.Properties[ot.PrimaryKey]; pkProp != nil {
			m.PKBaseType = pkProp.Type.Base
			m.PKSourceCol = spec.ToSnake(ot.PrimaryKey)
		}
		for _, ds := range ot.EffectiveDatasources() {
			if ds == nil {
				continue
			}
			if ds.Connector == connectorName && ds.Table != "" {
				tableToOT[strings.ToLower(ds.Table)] = ot.APIName
				tableToOT[normalizeTableKey(ds.Table)] = ot.APIName
			}
			for propName, colName := range ds.ColumnMapping {
				m.ColToProp[strings.ToLower(colName)] = propName
				if propName == ot.PrimaryKey {
					m.PKSourceCol = colName
				}
			}
		}
		otMeta[ot.APIName] = m
	}

	res := &hyperAutoMergeResult{
		AddedOTFilePaths: map[string]string{},
	}

	for _, plan := range plans {
		if plan.ExistingOT != "" {
			loc := otLocators[plan.ExistingOT]
			if loc == nil {
				continue
			}
			propsNode := ensureYAMLMapField(loc.Node, "properties")
			dsNode := findOrCreateDatasourceNode(loc.Node, connectorName, plan.Table.Table)
			colMapNode := yamlMapValue(dsNode, "columnMapping")

			// Gather existing property names and already-mapped source columns.
			existingProps := map[string]bool{}
			mappedCols := map[string]bool{}
			for i := 0; i+1 < len(propsNode.Content); i += 2 {
				pn := propsNode.Content[i].Value
				existingProps[pn] = true
				mappedCols[strings.ToLower(pn)] = true
				mappedCols[strings.ToLower(spec.ToSnake(pn))] = true
			}
			if colMapNode != nil && colMapNode.Kind == yaml.MappingNode {
				for i := 0; i+1 < len(colMapNode.Content); i += 2 {
					mappedCols[strings.ToLower(colMapNode.Content[i+1].Value)] = true
				}
			}
			meta := otMeta[plan.ExistingOT]
			if meta != nil {
				for colLower := range meta.ColToProp {
					mappedCols[colLower] = true
				}
			}

			addedAny := false
			for _, col := range plan.Table.Columns {
				if mappedCols[strings.ToLower(col.Name)] {
					continue
				}
				propName := col.SuggestedProperty
				for n := 2; existingProps[propName]; n++ {
					propName = fmt.Sprintf("%s%d", col.SuggestedProperty, n)
				}
				existingProps[propName] = true
				mappedCols[strings.ToLower(col.Name)] = true

				propValNode := buildPropertyYAMLNode(col, false)
				appendYAMLMapEntry(propsNode, propName, propValNode)
				if col.Name != propName {
					if colMapNode == nil || colMapNode.Kind != yaml.MappingNode {
						colMapNode = ensureYAMLMapField(dsNode, "columnMapping")
					}
					appendYAMLMapEntry(colMapNode, propName, yamlScalar(col.Name))
				}
				if meta != nil {
					tr, _ := spec.ParseTypeRef(col.OntologyType)
					meta.PropTypes[propName] = tr.Base
					meta.ColToProp[strings.ToLower(col.Name)] = propName
					meta.UsedNavNames[propName] = true
				}
				res.AddedProperties = append(res.AddedProperties, HyperAutoAddedProperty{
					ObjectType: plan.ExistingOT,
					Property:   propName,
					Column:     col.Name,
					Type:       col.OntologyType,
				})
				addedAny = true
			}
			if addedAny {
				parsed[loc.FileIdx].Dirty = true
				res.UpdatedObjectTypes = append(res.UpdatedObjectTypes, plan.ExistingOT)
			}
			tableToOT[strings.ToLower(plan.Table.Table)] = plan.ExistingOT
			tableToOT[normalizeTableKey(plan.Table.Table)] = plan.ExistingOT
			continue
		}

		// Brand-new ObjectType -> object-types/<kebab-case>.yaml
		docNode, meta := buildNewObjectTypeDoc(connectorName, plan)
		relPath := fmt.Sprintf("object-types/%s.yaml", toKebabCase(plan.TargetOT))
		if _, exists := fileByPath[relPath]; exists {
			for n := 2; ; n++ {
				cand := fmt.Sprintf("object-types/%s-%d.yaml", toKebabCase(plan.TargetOT), n)
				if _, exists := fileByPath[cand]; !exists {
					relPath = cand
					break
				}
			}
		}
		pf := &parsedASTFile{Path: relPath, Doc: docNode, Dirty: true, NewFile: true}
		idx := len(parsed)
		parsed = append(parsed, pf)
		fileByPath[relPath] = idx
		otMeta[plan.TargetOT] = meta
		tableToOT[strings.ToLower(plan.Table.Table)] = plan.TargetOT
		tableToOT[normalizeTableKey(plan.Table.Table)] = plan.TargetOT
		res.AddedObjectTypes = append(res.AddedObjectTypes, plan.TargetOT)
		res.AddedOTFilePaths[plan.TargetOT] = relPath
	}

	// Foreign-key LinkType AST merge.
	if includeLinks {
		usedLinkNames := map[string]bool{}
		existingFKLinks := map[string]bool{}
		for _, lt := range branchOnt.LinkTypes {
			if lt == nil {
				continue
			}
			usedLinkNames[lt.APIName] = true
			if m := otMeta[lt.From.ObjectType]; m != nil {
				m.UsedNavNames[lt.From.APIName] = true
			}
			if m := otMeta[lt.To.ObjectType]; m != nil {
				m.UsedNavNames[lt.To.APIName] = true
			}
			if lt.ForeignKey != nil {
				other := lt.To.ObjectType
				if lt.ForeignKey.On == lt.To.ObjectType {
					other = lt.From.ObjectType
				}
				existingFKLinks[lt.ForeignKey.On+"|"+lt.ForeignKey.Property+"|"+other] = true
			}
		}

		for _, plan := range plans {
			childOTName := cmp.Or(plan.ExistingOT, plan.TargetOT)
			childMeta := otMeta[childOTName]
			if childMeta == nil {
				continue
			}
			for _, fk := range plan.Table.ForeignKeys {
				parentOTName := tableToOT[strings.ToLower(fk.ReferencedTable)]
				if parentOTName == "" {
					parentOTName = tableToOT[normalizeTableKey(fk.ReferencedTable)]
				}
				if parentOTName == "" {
					continue
				}
				parentMeta := otMeta[parentOTName]
				if parentMeta == nil {
					continue
				}
				fkProp, ok := childMeta.ColToProp[strings.ToLower(fk.Column)]
				if !ok || fkProp == "" {
					continue
				}
				// Foreign key must target the parent's primary key column with matching base type (LT004).
				if parentMeta.PKSourceCol != "" && !strings.EqualFold(parentMeta.PKSourceCol, fk.ReferencedColumn) &&
					!strings.EqualFold(parentMeta.PrimaryKey, fk.ReferencedColumn) {
					continue
				}
				if childMeta.PropTypes[fkProp] != parentMeta.PKBaseType {
					continue
				}
				sig := childOTName + "|" + fkProp + "|" + parentOTName
				if existingFKLinks[sig] {
					continue
				}
				existingFKLinks[sig] = true

				// Collision-free link apiName and navigation names (LT002).
				fromBase := lowerFirstRune(parentOTName)
				if childOTName == parentOTName {
					stripped := strings.TrimSuffix(strings.TrimSuffix(fkProp, "Id"), "ID")
					if stripped != "" && stripped != fkProp {
						fromBase = indexer.ToCamelIdentifier(stripped)
					} else {
						fromBase = "parent" + parentOTName
					}
				}
				fromNav := allocUniqueName(childMeta.UsedNavNames, fromBase, "Ref")

				toBase := indexer.SuggestPlural(lowerFirstRune(childOTName))
				if childOTName == parentOTName {
					toBase = "child" + indexer.SuggestPlural(childOTName)
				}
				toNav := allocUniqueName(parentMeta.UsedNavNames, toBase, "Items")

				linkBase := lowerFirstRune(childOTName) + parentOTName
				linkAPI := linkBase
				for n := 2; usedLinkNames[linkAPI]; n++ {
					linkAPI = fmt.Sprintf("%s%d", linkBase, n)
				}
				usedLinkNames[linkAPI] = true
				childMeta.UsedNavNames[fromNav] = true
				parentMeta.UsedNavNames[toNav] = true

				if linkFileIdx == -1 {
					seq := &yaml.Node{Kind: yaml.SequenceNode, Tag: "!!seq"}
					root := &yaml.Node{
						Kind:    yaml.MappingNode,
						Tag:     "!!map",
						Content: []*yaml.Node{yamlScalar("linkTypes"), seq},
					}
					doc := &yaml.Node{Kind: yaml.DocumentNode, Content: []*yaml.Node{root}}
					pf := &parsedASTFile{Path: "link-types.yaml", Doc: doc, Dirty: true, NewFile: true}
					linkFileIdx = len(parsed)
					parsed = append(parsed, pf)
					fileByPath["link-types.yaml"] = linkFileIdx
					linkSeqNode = seq
				}
				linkSeqNode.Content = append(linkSeqNode.Content, buildLinkTypeYAMLNode(linkAPI, childOTName, fromNav, parentOTName, toNav, fkProp))
				parsed[linkFileIdx].Dirty = true
				res.AddedLinkTypes = append(res.AddedLinkTypes, linkAPI)
			}
		}
	}

	// Render only dirty/new files; keep untouched files byte-for-byte unchanged.
	outFiles := make([]SourceFile, 0, len(parsed))
	for _, pf := range parsed {
		content := pf.Raw
		if pf.Dirty {
			encoded, err := encodeYAMLDoc(pf.Doc)
			if err != nil {
				return nil, fmt.Errorf("encode YAML %q: %w", pf.Path, err)
			}
			content = encoded
		}
		outFiles = append(outFiles, SourceFile{Path: pf.Path, Content: content})
	}
	sort.Slice(outFiles, func(i, j int) bool { return outFiles[i].Path < outFiles[j].Path })
	res.Files = outFiles
	return res, nil
}

func buildNewObjectTypeDoc(connectorName string, plan hyperAutoTablePlan) (*yaml.Node, *effectiveOTMeta) {
	otMap := &yaml.Node{Kind: yaml.MappingNode, Tag: "!!map"}
	displayName := humanizeIdent(plan.TargetOT)
	appendYAMLMapEntry(otMap, "apiName", yamlScalar(plan.TargetOT))
	appendYAMLMapEntry(otMap, "displayName", yamlScalar(displayName))
	if desc := strings.TrimSpace(plan.Table.Comment); desc != "" {
		appendYAMLMapEntry(otMap, "description", yamlScalar(desc))
	}
	appendYAMLMapEntry(otMap, "i18n", buildI18nYAMLNode(displayName, strings.TrimSpace(plan.Table.Comment)))
	appendYAMLMapEntry(otMap, "primaryKey", yamlScalar(plan.PKProperty))
	appendYAMLMapEntry(otMap, "titleProperty", yamlScalar(cmp.Or(plan.TitleProp, plan.PKProperty)))

	propsMap := &yaml.Node{Kind: yaml.MappingNode, Tag: "!!map"}
	colMapping := &yaml.Node{Kind: yaml.MappingNode, Tag: "!!map"}
	meta := &effectiveOTMeta{
		APIName:      plan.TargetOT,
		PrimaryKey:   plan.PKProperty,
		PKSourceCol:  plan.PKColumn,
		PropTypes:    map[string]spec.BaseType{},
		ColToProp:    map[string]string{},
		UsedNavNames: map[string]bool{},
	}

	for _, col := range plan.Table.Columns {
		isPK := strings.EqualFold(col.Name, plan.PKColumn)
		propName := col.SuggestedProperty
		if isPK && plan.PKProperty != "" {
			propName = plan.PKProperty
		}
		appendYAMLMapEntry(propsMap, propName, buildPropertyYAMLNode(col, isPK))
		if col.Name != propName {
			appendYAMLMapEntry(colMapping, propName, yamlScalar(col.Name))
		}
		tr, _ := spec.ParseTypeRef(col.OntologyType)
		meta.PropTypes[propName] = tr.Base
		meta.ColToProp[strings.ToLower(col.Name)] = propName
		meta.UsedNavNames[propName] = true
		if isPK {
			meta.PKBaseType = tr.Base
		}
	}
	appendYAMLMapEntry(otMap, "properties", propsMap)

	dsMap := &yaml.Node{Kind: yaml.MappingNode, Tag: "!!map"}
	appendYAMLMapEntry(dsMap, "connector", yamlScalar(connectorName))
	appendYAMLMapEntry(dsMap, "table", yamlScalar(plan.Table.Table))
	appendYAMLMapEntry(dsMap, "schemaDriftPolicy", yamlScalar("WARN"))
	appendYAMLMapEntry(dsMap, "conflictStrategy", yamlScalar("APPLY_USER_EDITS"))
	if plan.TimestampCol != "" {
		appendYAMLMapEntry(dsMap, "timestampColumn", yamlScalar(plan.TimestampCol))
	}
	if len(colMapping.Content) > 0 {
		appendYAMLMapEntry(dsMap, "columnMapping", colMapping)
	}
	appendYAMLMapEntry(otMap, "datasource", dsMap)

	root := &yaml.Node{
		Kind:    yaml.MappingNode,
		Tag:     "!!map",
		Content: []*yaml.Node{yamlScalar("objectType"), otMap},
	}
	return &yaml.Node{Kind: yaml.DocumentNode, Content: []*yaml.Node{root}}, meta
}

func buildPropertyYAMLNode(col indexer.DiscoveredColumn, isPK bool) *yaml.Node {
	m := &yaml.Node{Kind: yaml.MappingNode, Tag: "!!map"}
	appendYAMLMapEntry(m, "type", yamlScalar(col.OntologyType))
	if isPK {
		appendYAMLMapEntry(m, "required", yamlBool(true))
	}
	label := humanizeIdent(col.SuggestedProperty)
	appendYAMLMapEntry(m, "displayName", yamlScalar(label))
	if desc := strings.TrimSpace(col.Comment); desc != "" {
		appendYAMLMapEntry(m, "description", yamlScalar(desc))
	}
	appendYAMLMapEntry(m, "i18n", buildI18nYAMLNode(label, strings.TrimSpace(col.Comment)))
	return m
}

func buildI18nYAMLNode(displayName, description string) *yaml.Node {
	makeLocale := func() *yaml.Node {
		loc := &yaml.Node{Kind: yaml.MappingNode, Tag: "!!map"}
		appendYAMLMapEntry(loc, "displayName", yamlScalar(displayName))
		if description != "" {
			appendYAMLMapEntry(loc, "description", yamlScalar(description))
		}
		return loc
	}
	i18n := &yaml.Node{Kind: yaml.MappingNode, Tag: "!!map"}
	appendYAMLMapEntry(i18n, "zh-CN", makeLocale())
	appendYAMLMapEntry(i18n, "en-US", makeLocale())
	return i18n
}

func buildLinkTypeYAMLNode(apiName, fromOT, fromNav, toOT, toNav, fkProp string) *yaml.Node {
	m := &yaml.Node{Kind: yaml.MappingNode, Tag: "!!map"}
	label := humanizeIdent(fromOT) + " -> " + humanizeIdent(toOT)
	appendYAMLMapEntry(m, "apiName", yamlScalar(apiName))
	appendYAMLMapEntry(m, "displayName", yamlScalar(label))
	appendYAMLMapEntry(m, "i18n", buildI18nYAMLNode(label, ""))

	fromMap := &yaml.Node{Kind: yaml.MappingNode, Tag: "!!map"}
	appendYAMLMapEntry(fromMap, "objectType", yamlScalar(fromOT))
	appendYAMLMapEntry(fromMap, "apiName", yamlScalar(fromNav))
	appendYAMLMapEntry(fromMap, "cardinality", yamlScalar("ONE"))
	appendYAMLMapEntry(m, "from", fromMap)

	toMap := &yaml.Node{Kind: yaml.MappingNode, Tag: "!!map"}
	appendYAMLMapEntry(toMap, "objectType", yamlScalar(toOT))
	appendYAMLMapEntry(toMap, "apiName", yamlScalar(toNav))
	appendYAMLMapEntry(toMap, "cardinality", yamlScalar("MANY"))
	appendYAMLMapEntry(m, "to", toMap)

	fkMap := &yaml.Node{Kind: yaml.MappingNode, Tag: "!!map"}
	appendYAMLMapEntry(fkMap, "on", yamlScalar(fromOT))
	appendYAMLMapEntry(fkMap, "property", yamlScalar(fkProp))
	appendYAMLMapEntry(m, "foreignKey", fkMap)
	return m
}

func findOrCreateDatasourceNode(otNode *yaml.Node, connectorName, table string) *yaml.Node {
	if ds := yamlMapValue(otNode, "datasource"); ds != nil && ds.Kind == yaml.MappingNode {
		return ds
	}
	if dss := yamlMapValue(otNode, "datasources"); dss != nil && dss.Kind == yaml.SequenceNode {
		for _, item := range dss.Content {
			if item.Kind != yaml.MappingNode {
				continue
			}
			if yamlScalarString(yamlMapValue(item, "connector")) == connectorName &&
				normalizeTableKey(yamlScalarString(yamlMapValue(item, "table"))) == normalizeTableKey(table) {
				return item
			}
		}
		if len(dss.Content) > 0 && dss.Content[0].Kind == yaml.MappingNode {
			return dss.Content[0]
		}
	}
	ds := ensureYAMLMapField(otNode, "datasource")
	appendYAMLMapEntry(ds, "connector", yamlScalar(connectorName))
	appendYAMLMapEntry(ds, "table", yamlScalar(table))
	return ds
}

// polishHyperAutoLabelsOnly calls the configured LLM generator for bilingual display labels and strictly
// applies ONLY displayName / description / i18n scalar updates onto newly created ObjectType / Property / LinkType nodes.
func (s *Service) polishHyperAutoLabelsOnly(
	ctx context.Context,
	ontology, branch, mode string,
	callerReq CopilotGeneratorRequest,
	mergeRes *hyperAutoMergeResult,
) ([]SourceFile, error) {
	addedOTSet := map[string]bool{}
	for _, n := range mergeRes.AddedObjectTypes {
		addedOTSet[n] = true
	}
	addedPropSet := map[string]bool{}
	for _, p := range mergeRes.AddedProperties {
		addedPropSet[p.ObjectType+"."+p.Property] = true
	}
	addedLinkSet := map[string]bool{}
	for _, l := range mergeRes.AddedLinkTypes {
		addedLinkSet[l] = true
	}

	genReq := callerReq
	genReq.Ontology = ontology
	genReq.Branch = branch
	genReq.Files = mergeRes.Files
	genReq.Attempt = 1
	genReq.ProviderMode = mode
	genReq.Prompt = fmt.Sprintf(
		"Polish ONLY zh-CN and en-US displayName and description (and i18n) labels for newly bootstrapped types (%s), links (%s), and properties. Do NOT modify apiName, primaryKey, type, datasource, columnMapping, or foreignKey.",
		strings.Join(mergeRes.AddedObjectTypes, ", "),
		strings.Join(mergeRes.AddedLinkTypes, ", "),
	)
	genResp, err := s.copilotGen.Generate(ctx, genReq)
	if err != nil {
		return nil, err
	}

	patchByPath := map[string]string{}
	for _, p := range genResp.Files {
		clean := strings.TrimPrefix(path.Clean("/"+strings.TrimSpace(p.Path)), "/")
		if clean != "" && !strings.EqualFold(strings.TrimSpace(p.Op), "delete") {
			patchByPath[clean] = p.Content
		}
	}

	out := make([]SourceFile, 0, len(mergeRes.Files))
	for _, f := range mergeRes.Files {
		patchYAML, ok := patchByPath[f.Path]
		if !ok {
			out = append(out, f)
			continue
		}
		var baseDoc, patchDoc yaml.Node
		if yaml.Unmarshal([]byte(f.Content), &baseDoc) != nil || yaml.Unmarshal([]byte(patchYAML), &patchDoc) != nil ||
			len(baseDoc.Content) == 0 || len(patchDoc.Content) == 0 {
			out = append(out, f)
			continue
		}
		changed := applyLabelOnlyPatch(baseDoc.Content[0], patchDoc.Content[0], addedOTSet, addedPropSet, addedLinkSet)
		if !changed {
			out = append(out, f)
			continue
		}
		encoded, err := encodeYAMLDoc(&baseDoc)
		if err != nil {
			out = append(out, f)
			continue
		}
		out = append(out, SourceFile{Path: f.Path, Content: encoded})
	}
	return out, nil
}

func applyLabelOnlyPatch(baseRoot, patchRoot *yaml.Node, addedOT, addedProp, addedLink map[string]bool) bool {
	if baseRoot.Kind != yaml.MappingNode || patchRoot.Kind != yaml.MappingNode {
		return false
	}
	changed := false
	copyOTLabels := func(baseOT, patchOT *yaml.Node) {
		otName := yamlScalarString(yamlMapValue(baseOT, "apiName"))
		if otName == "" || otName != yamlScalarString(yamlMapValue(patchOT, "apiName")) {
			return
		}
		if addedOT[otName] {
			changed = copyAllowedLabelFields(baseOT, patchOT) || changed
		}
		baseProps := yamlMapValue(baseOT, "properties")
		patchProps := yamlMapValue(patchOT, "properties")
		if baseProps != nil && patchProps != nil && baseProps.Kind == yaml.MappingNode && patchProps.Kind == yaml.MappingNode {
			for i := 0; i+1 < len(baseProps.Content); i += 2 {
				pn := baseProps.Content[i].Value
				if !addedOT[otName] && !addedProp[otName+"."+pn] {
					continue
				}
				if pp := yamlMapValue(patchProps, pn); pp != nil && pp.Kind == yaml.MappingNode && baseProps.Content[i+1].Kind == yaml.MappingNode {
					changed = copyAllowedLabelFields(baseProps.Content[i+1], pp) || changed
				}
			}
		}
	}

	if bot := yamlMapValue(baseRoot, "objectType"); bot != nil && bot.Kind == yaml.MappingNode {
		if pot := yamlMapValue(patchRoot, "objectType"); pot != nil && pot.Kind == yaml.MappingNode {
			copyOTLabels(bot, pot)
		}
	}
	if bots := yamlMapValue(baseRoot, "objectTypes"); bots != nil && bots.Kind == yaml.SequenceNode {
		if pots := yamlMapValue(patchRoot, "objectTypes"); pots != nil && pots.Kind == yaml.SequenceNode {
			byName := map[string]*yaml.Node{}
			for _, item := range pots.Content {
				if item.Kind == yaml.MappingNode {
					if n := yamlScalarString(yamlMapValue(item, "apiName")); n != "" {
						byName[n] = item
					}
				}
			}
			for _, item := range bots.Content {
				if item.Kind == yaml.MappingNode {
					if pot := byName[yamlScalarString(yamlMapValue(item, "apiName"))]; pot != nil {
						copyOTLabels(item, pot)
					}
				}
			}
		}
	}
	if blts := yamlMapValue(baseRoot, "linkTypes"); blts != nil && blts.Kind == yaml.SequenceNode {
		if plts := yamlMapValue(patchRoot, "linkTypes"); plts != nil && plts.Kind == yaml.SequenceNode {
			byName := map[string]*yaml.Node{}
			for _, item := range plts.Content {
				if item.Kind == yaml.MappingNode {
					if n := yamlScalarString(yamlMapValue(item, "apiName")); n != "" {
						byName[n] = item
					}
				}
			}
			for _, item := range blts.Content {
				if item.Kind == yaml.MappingNode {
					apiName := yamlScalarString(yamlMapValue(item, "apiName"))
					if addedLink[apiName] {
						if plt := byName[apiName]; plt != nil {
							changed = copyAllowedLabelFields(item, plt) || changed
						}
					}
				}
			}
		}
	}
	return changed
}

func copyAllowedLabelFields(dst, src *yaml.Node) bool {
	changed := false
	for _, key := range []string{"displayName", "description"} {
		if v := yamlMapValue(src, key); v != nil && v.Kind == yaml.ScalarNode && strings.TrimSpace(v.Value) != "" {
			setYAMLMapEntry(dst, key, yamlScalar(strings.TrimSpace(v.Value)))
			changed = true
		}
	}
	if srcI18n := yamlMapValue(src, "i18n"); srcI18n != nil && srcI18n.Kind == yaml.MappingNode {
		dstI18n := ensureYAMLMapField(dst, "i18n")
		for _, locale := range []string{"zh-CN", "en-US"} {
			srcLoc := yamlMapValue(srcI18n, locale)
			if srcLoc == nil || srcLoc.Kind != yaml.MappingNode {
				continue
			}
			dstLoc := ensureYAMLMapField(dstI18n, locale)
			for _, field := range []string{"displayName", "description"} {
				if v := yamlMapValue(srcLoc, field); v != nil && v.Kind == yaml.ScalarNode && strings.TrimSpace(v.Value) != "" {
					setYAMLMapEntry(dstLoc, field, yamlScalar(strings.TrimSpace(v.Value)))
					changed = true
				}
			}
		}
	}
	return changed
}

func yamlMapValue(m *yaml.Node, key string) *yaml.Node {
	if m == nil || m.Kind != yaml.MappingNode {
		return nil
	}
	for i := 0; i+1 < len(m.Content); i += 2 {
		if m.Content[i].Value == key {
			return m.Content[i+1]
		}
	}
	return nil
}

func yamlScalarString(n *yaml.Node) string {
	if n == nil || n.Kind != yaml.ScalarNode {
		return ""
	}
	return strings.TrimSpace(n.Value)
}

func ensureYAMLMapField(m *yaml.Node, key string) *yaml.Node {
	if existing := yamlMapValue(m, key); existing != nil && existing.Kind == yaml.MappingNode {
		return existing
	}
	child := &yaml.Node{Kind: yaml.MappingNode, Tag: "!!map"}
	setYAMLMapEntry(m, key, child)
	return child
}

func appendYAMLMapEntry(m *yaml.Node, key string, val *yaml.Node) {
	m.Content = append(m.Content, yamlScalar(key), val)
}

func setYAMLMapEntry(m *yaml.Node, key string, val *yaml.Node) {
	for i := 0; i+1 < len(m.Content); i += 2 {
		if m.Content[i].Value == key {
			m.Content[i+1] = val
			return
		}
	}
	appendYAMLMapEntry(m, key, val)
}

func yamlScalar(v string) *yaml.Node {
	return &yaml.Node{Kind: yaml.ScalarNode, Tag: "!!str", Value: v}
}

func yamlBool(v bool) *yaml.Node {
	s := "false"
	if v {
		s = "true"
	}
	return &yaml.Node{Kind: yaml.ScalarNode, Tag: "!!bool", Value: s}
}

func encodeYAMLDoc(doc *yaml.Node) (string, error) {
	var buf bytes.Buffer
	enc := yaml.NewEncoder(&buf)
	enc.SetIndent(2)
	if err := enc.Encode(doc); err != nil {
		_ = enc.Close()
		return "", err
	}
	if err := enc.Close(); err != nil {
		return "", err
	}
	return buf.String(), nil
}

func allocUniqueName(used map[string]bool, base, suffix string) string {
	cand := indexer.ToCamelIdentifier(base)
	if !used[cand] {
		return cand
	}
	withSuffix := cand + suffix
	if !used[withSuffix] {
		return withSuffix
	}
	for n := 2; ; n++ {
		next := fmt.Sprintf("%s%d", withSuffix, n)
		if !used[next] {
			return next
		}
	}
}

func lowerFirstRune(s string) string {
	if s == "" {
		return ""
	}
	return strings.ToLower(s[:1]) + s[1:]
}

func toKebabCase(s string) string {
	snake := spec.ToSnake(s)
	return strings.ReplaceAll(snake, "_", "-")
}

func humanizeIdent(s string) string {
	snake := spec.ToSnake(s)
	parts := strings.Split(snake, "_")
	for i, p := range parts {
		if len(p) > 0 {
			parts[i] = strings.ToUpper(p[:1]) + p[1:]
		}
	}
	return strings.Join(parts, " ")
}

func nonNilStrings(s []string) []string {
	if s == nil {
		return []string{}
	}
	return s
}

func nonNilAddedProps(s []HyperAutoAddedProperty) []HyperAutoAddedProperty {
	if s == nil {
		return []HyperAutoAddedProperty{}
	}
	return s
}

// --- HTTP Handlers ---

func (h *Handler) discoverConnector(w http.ResponseWriter, r *http.Request) {
	var req HyperAutoDiscoverRequest
	if r.Body != nil && r.ContentLength != 0 {
		if err := httpx.DecodeJSON(r, &req); err != nil {
			httpx.WriteError(w, r, err)
			return
		}
	}
	if req.Branch == "" {
		req.Branch = strings.TrimSpace(r.URL.Query().Get("branch"))
	}
	rep, err := h.svc.DiscoverConnector(
		r.Context(),
		chi.URLParam(r, "ont"),
		chi.URLParam(r, "conn"),
		req,
		connector.Addresses{Secrets: h.secrets, Egress: h.egress},
		principalFrom(r).ID,
	)
	if err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	httpx.WriteJSON(w, http.StatusOK, rep)
}

func (h *Handler) bootstrapBranchHyperAuto(w http.ResponseWriter, r *http.Request) {
	ont := chi.URLParam(r, "ont")
	branch := branchParam(r)
	if strings.TrimSpace(branch) == "" || strings.TrimSpace(branch) == MainBranch {
		httpx.WriteError(w, r, apperr.New(http.StatusForbidden, "HYPERAUTO_MAIN_FORBIDDEN",
			"HyperAuto bootstrap is restricted to OPEN draft branches and cannot write to %q", MainBranch))
		return
	}
	var req HyperAutoBootstrapRequest
	if err := httpx.DecodeJSON(r, &req); err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	p := principalFrom(r)
	res, err := h.svc.BootstrapBranchHyperAuto(
		r.Context(),
		ont,
		branch,
		req,
		connector.Addresses{Secrets: h.secrets, Egress: h.egress},
		CopilotGeneratorRequest{
			AuthHeader:  r.Header.Get("Authorization"),
			ActorID:     p.ID,
			ActorGroups: p.Groups,
			ActorRoles:  p.Roles,
			Clearance:   p.Clearance,
			Markings:    p.Markings,
		},
		p.ID,
	)
	if err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	httpx.WriteJSON(w, http.StatusOK, res)
}
