package oms

import (
	"fmt"
	"net/http"
	"sort"
	"strings"

	"github.com/go-chi/chi/v5"
	"github.com/google/uuid"
	"gopkg.in/yaml.v3"

	"github.com/acme/ontology/internal/indexer"
	"github.com/acme/ontology/internal/platform/apperr"
	"github.com/acme/ontology/internal/platform/httpx"
	"github.com/acme/ontology/internal/spec"
)

// DriftProposeRequest asks OMS to synthesize a lossless YAML patch on a fresh draft branch
// and open a Change Proposal for detected upstream schema drift (never mutating main directly).
type DriftProposeRequest struct {
	ObjectType        string            `json:"objectType"`
	Connector         string            `json:"connector,omitempty"`
	BranchName        string            `json:"branchName,omitempty"`
	Title             string            `json:"title,omitempty"`
	Description       string            `json:"description,omitempty"`
	SubmitImmediately bool              `json:"submitImmediately,omitempty"`
	ExtraColumns      []string          `json:"extraColumns,omitempty"`
	SourceColumnTypes map[string]string `json:"sourceColumnTypes,omitempty"`
}

// DriftWidenedProperty describes a safe compatible type widening proposed for an existing property.
type DriftWidenedProperty struct {
	ObjectType string `json:"objectType"`
	Property   string `json:"property"`
	Column     string `json:"column"`
	FromType   string `json:"fromType"`
	ToType     string `json:"toType"`
}

// DriftProposeResponse reports the newly created draft branch, change proposal, and synthesized YAML patch.
type DriftProposeResponse struct {
	Ontology          string                   `json:"ontology"`
	ObjectType        string                   `json:"objectType"`
	Connector         string                   `json:"connector"`
	Branch            *Branch                  `json:"branch"`
	Proposal          *ChangeProposal          `json:"proposal"`
	AddedProperties   []HyperAutoAddedProperty `json:"addedProperties"`
	WidenedProperties []DriftWidenedProperty   `json:"widenedProperties"`
	UpdatedFile       string                   `json:"updatedFile"`
	UnifiedDiff       string                   `json:"unifiedDiff"`
}

func isCompatibleTypeWidening(currentType, sourceOntologyType string) bool {
	cur := strings.ToLower(strings.TrimSpace(currentType))
	nxt := strings.ToLower(strings.TrimSpace(sourceOntologyType))
	if cur == "" || nxt == "" || cur == nxt {
		return false
	}
	switch cur {
	case string(spec.TInteger):
		return nxt == string(spec.TLong) || nxt == string(spec.TDouble) || strings.HasPrefix(nxt, "decimal(")
	case string(spec.TLong):
		return nxt == string(spec.TDouble) || strings.HasPrefix(nxt, "decimal(")
	case string(spec.TDate):
		return nxt == string(spec.TTimestamp)
	}
	return false
}

func (h *Handler) proposeDriftPatch(w http.ResponseWriter, r *http.Request) {
	ontName := chi.URLParam(r, "ont")
	ont, err := h.svc.store.GetActiveCompiled(r.Context(), ontName)
	if err != nil || ont == nil {
		httpx.WriteError(w, r, errOrNotFound(err, ontName))
		return
	}
	var req DriftProposeRequest
	if err := httpx.DecodeJSON(r, &req); err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	otName := strings.TrimSpace(req.ObjectType)
	if otName == "" {
		httpx.WriteError(w, r, apperr.BadRequest("OBJECT_TYPE_REQUIRED", "objectType is required"))
		return
	}
	ot := ont.ObjectTypes[otName]
	if ot == nil {
		httpx.WriteError(w, r, apperr.NotFound("object type %q not found in ontology %q", otName, ontName))
		return
	}
	datasources := ot.EffectiveDatasources()
	var targetDS *spec.Datasource
	targetIdx := 0
	for idx, ds := range datasources {
		if ds == nil || ds.Mode.Effective() == spec.DatasourceModeVirtual {
			continue
		}
		if req.Connector == "" || ds.Connector == req.Connector {
			targetDS = ds
			targetIdx = idx
			break
		}
	}
	if targetDS == nil {
		httpx.WriteError(w, r, apperr.BadRequest("NO_MATERIALIZED_DATASOURCE",
			"object type %q has no materialized datasource matching connector %q", otName, req.Connector))
		return
	}
	conn := ont.Connectors[targetDS.Connector]
	connKind := strings.ToLower(strings.TrimSpace(conn.Kind))
	if connKind == "" {
		connKind = "postgres"
	}

	extraCols := append([]string(nil), req.ExtraColumns...)
	colTypes := map[string]string{}
	for k, v := range req.SourceColumnTypes {
		colTypes[k] = v
	}

	// If caller did not supply explicit drift columns/types, run zero-row live drift probe or read latest sync_run drift.
	if len(extraCols) == 0 && len(colTypes) == 0 {
		pool, perr := h.pgPool()
		if perr != nil {
			httpx.WriteError(w, r, perr)
			return
		}
		if rowSrc, closeFn, oerr := h.openDriftRowSource(r, pool, targetDS.Connector, conn); oerr == nil && rowSrc != nil {
			if closeFn != nil {
				defer closeFn()
			}
			if rep, derr := indexer.InspectDatasourceSchemaDrift(r.Context(), connKind, rowSrc, ot, targetDS, targetIdx); derr == nil {
				extraCols = append(extraCols, rep.ExtraColumns...)
				for k, v := range rep.SourceColumnTypes {
					colTypes[k] = v
				}
			}
		}
		if len(extraCols) == 0 && len(colTypes) == 0 {
			if runs, rerr := indexer.ListSyncRuns(r.Context(), pool, ontName, otName, 20); rerr == nil {
				for _, run := range runs {
					if run.Connector == targetDS.Connector && run.SchemaDrift.Detected {
						extraCols = append(extraCols, run.SchemaDrift.ExtraColumns...)
						for k, v := range run.SchemaDrift.SourceColumnTypes {
							colTypes[k] = v
						}
						break
					}
				}
			}
		}
	}

	baseFiles, err := h.svc.store.LoadFiles(r.Context(), ontName, MainBranch, ont.Version)
	if err != nil || len(baseFiles) == 0 {
		httpx.WriteError(w, r, apperr.New(http.StatusInternalServerError, "LOAD_MAIN_FILES_FAILED",
			"failed to load active main source files for %q: %v", ontName, err))
		return
	}

	// Parse YAML AST files and locate the target ObjectType mapping node.
	var targetFileIdx = -1
	var targetDoc *yaml.Node
	var targetOTNode *yaml.Node
	for i, f := range baseFiles {
		var doc yaml.Node
		if uerr := yaml.Unmarshal([]byte(f.Content), &doc); uerr != nil || len(doc.Content) == 0 {
			continue
		}
		root := doc.Content[0]
		if root.Kind != yaml.MappingNode {
			continue
		}
		if seq := yamlMapValue(root, "objectTypes"); seq != nil && seq.Kind == yaml.SequenceNode {
			for _, item := range seq.Content {
				if item.Kind == yaml.MappingNode {
					if n := yamlMapValue(item, "apiName"); n != nil && n.Value == otName {
						targetFileIdx = i
						targetDoc = &doc
						targetOTNode = item
						break
					}
				}
			}
		}
		if targetOTNode != nil {
			break
		}
	}
	if targetOTNode == nil {
		httpx.WriteError(w, r, apperr.NotFound("YAML declaration for objectType %q not found in main files", otName))
		return
	}

	propsNode := ensureYAMLMapField(targetOTNode, "properties")
	dsNode := findOrCreateDatasourceNode(targetOTNode, targetDS.Connector, targetDS.Table)
	colMapNode := yamlMapValue(dsNode, "columnMapping")

	existingProps := map[string]bool{}
	propToCol := map[string]string{}
	mappedCols := map[string]bool{}
	for i := 0; i+1 < len(propsNode.Content); i += 2 {
		pn := propsNode.Content[i].Value
		existingProps[pn] = true
		colName := spec.ToSnake(pn)
		if targetDS.ColumnMapping != nil && targetDS.ColumnMapping[pn] != "" {
			colName = targetDS.ColumnMapping[pn]
		}
		propToCol[pn] = colName
		mappedCols[strings.ToLower(pn)] = true
		mappedCols[strings.ToLower(colName)] = true
	}
	if colMapNode != nil && colMapNode.Kind == yaml.MappingNode {
		for i := 0; i+1 < len(colMapNode.Content); i += 2 {
			propToCol[colMapNode.Content[i].Value] = colMapNode.Content[i+1].Value
			mappedCols[strings.ToLower(colMapNode.Content[i+1].Value)] = true
		}
	}

	var addedProps []HyperAutoAddedProperty
	var widenedProps []DriftWidenedProperty

	// 1. Propose compatible type widenings on existing mapped properties.
	propNames := make([]string, 0, len(propToCol))
	for pn := range propToCol {
		propNames = append(propNames, pn)
	}
	sort.Strings(propNames)
	for _, pn := range propNames {
		col := propToCol[pn]
		srcType := colTypes[col]
		if srcType == "" {
			for k, v := range colTypes {
				if strings.EqualFold(k, col) {
					srcType = v
					break
				}
			}
		}
		if srcType == "" {
			continue
		}
		mappedOntType := indexer.MapSourceTypeToOntology(connKind, srcType)
		curProp := ot.Properties[pn]
		if curProp == nil {
			continue
		}
		curTypeStr := curProp.Type.String()
		if !isCompatibleTypeWidening(curTypeStr, mappedOntType) {
			continue
		}
		pNode := yamlMapValue(propsNode, pn)
		if pNode != nil && pNode.Kind == yaml.MappingNode {
			if tNode := yamlMapValue(pNode, "type"); tNode != nil {
				tNode.Value = mappedOntType
				widenedProps = append(widenedProps, DriftWidenedProperty{
					ObjectType: otName,
					Property:   pn,
					Column:     col,
					FromType:   curTypeStr,
					ToType:     mappedOntType,
				})
			}
		}
	}

	// 2. Propose newly detected upstream columns as lossless property + columnMapping additions.
	sort.Strings(extraCols)
	for _, col := range extraCols {
		col = strings.TrimSpace(col)
		if col == "" || mappedCols[strings.ToLower(col)] {
			continue
		}
		baseProp := indexer.ToCamelIdentifier(col)
		propName := baseProp
		for n := 2; existingProps[propName]; n++ {
			propName = fmt.Sprintf("%s%d", baseProp, n)
		}
		existingProps[propName] = true
		mappedCols[strings.ToLower(col)] = true

		srcType := colTypes[col]
		if srcType == "" {
			for k, v := range colTypes {
				if strings.EqualFold(k, col) {
					srcType = v
					break
				}
			}
		}
		ontType := indexer.MapSourceTypeToOntology(connKind, srcType)
		dcol := indexer.DiscoveredColumn{
			Name:              col,
			SourceType:        srcType,
			OntologyType:      ontType,
			Nullable:          true,
			SuggestedProperty: propName,
		}
		appendYAMLMapEntry(propsNode, propName, buildPropertyYAMLNode(dcol, false))
		if col != propName {
			if colMapNode == nil || colMapNode.Kind != yaml.MappingNode {
				colMapNode = ensureYAMLMapField(dsNode, "columnMapping")
			}
			appendYAMLMapEntry(colMapNode, propName, yamlScalar(col))
		}
		addedProps = append(addedProps, HyperAutoAddedProperty{
			ObjectType: otName,
			Property:   propName,
			Column:     col,
			Type:       ontType,
		})
	}

	if len(addedProps) == 0 && len(widenedProps) == 0 {
		httpx.WriteError(w, r, apperr.BadRequest("NO_DRIFT_CHANGES",
			"no new columns or compatible type widenings found to propose for %s.%s", ontName, otName))
		return
	}

	encoded, err := encodeYAMLDoc(targetDoc)
	if err != nil {
		httpx.WriteError(w, r, apperr.New(http.StatusInternalServerError, "YAML_ENCODE_FAILED", "encode patched YAML: %v", err))
		return
	}
	patchedFiles := make([]SourceFile, len(baseFiles))
	copy(patchedFiles, baseFiles)
	patchedFiles[targetFileIdx].Content = encoded

	// Compile-check candidate files before creating branch + proposal.
	if _, diags := h.svc.compileFilesForOrg(r.Context(), patchedFiles); diags.HasErrors(false) {
		var msgs []string
		for _, d := range diags {
			msgs = append(msgs, fmt.Sprintf("%s: %s", d.Code, d.Message))
		}
		httpx.WriteError(w, r, apperr.New(http.StatusUnprocessableEntity, "DRIFT_PATCH_INVALID",
			"synthesized drift patch failed compilation: %s", strings.Join(msgs, "; ")))
		return
	}

	actor := principalFrom(r).ID
	branchName := strings.TrimSpace(req.BranchName)
	if branchName == "" {
		branchName = fmt.Sprintf("drift/%s-%s", strings.ToLower(otName), strings.ReplaceAll(uuid.NewString(), "-", "")[:8])
	}
	if branchName == MainBranch {
		httpx.WriteError(w, r, apperr.New(http.StatusForbidden, "DRIFT_MAIN_FORBIDDEN",
			"drift proposals must target an isolated draft branch and can never write directly to main"))
		return
	}

	br, err := h.svc.CreateBranch(r.Context(), ontName, branchName, actor)
	if err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	if _, err := h.svc.PublishBranch(r.Context(), ontName, branchName, patchedFiles, actor); err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	title := strings.TrimSpace(req.Title)
	if title == "" {
		title = fmt.Sprintf("Adopt upstream schema drift for %s (%d added, %d widened)", otName, len(addedProps), len(widenedProps))
	}
	desc := strings.TrimSpace(req.Description)
	if desc == "" {
		desc = fmt.Sprintf("Auto-generated from datasource %s (%s) schema drift inspection on object type %s.", targetDS.Connector, connKind, otName)
	}
	prop, err := h.svc.CreateProposal(r.Context(), ontName, CreateProposalInput{
		Title:             title,
		Description:       desc,
		SourceBranch:      branchName,
		SubmitImmediately: req.SubmitImmediately,
	}, actor)
	if err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	if addedProps == nil {
		addedProps = []HyperAutoAddedProperty{}
	}
	if widenedProps == nil {
		widenedProps = []DriftWidenedProperty{}
	}
	httpx.WriteJSON(w, http.StatusCreated, DriftProposeResponse{
		Ontology:          ontName,
		ObjectType:        otName,
		Connector:         targetDS.Connector,
		Branch:            br,
		Proposal:          prop,
		AddedProperties:   addedProps,
		WidenedProperties: widenedProps,
		UpdatedFile:       patchedFiles[targetFileIdx].Path,
		UnifiedDiff:       buildSimpleUnifiedDiff(baseFiles[targetFileIdx].Path, baseFiles[targetFileIdx].Content, encoded),
	})
}

func buildSimpleUnifiedDiff(path, before, after string) string {
	var b strings.Builder
	fmt.Fprintf(&b, "--- a/%s\n+++ b/%s\n", path, path)
	oldLines := strings.Split(before, "\n")
	newLines := strings.Split(after, "\n")
	oldSet := map[string]int{}
	for _, l := range oldLines {
		oldSet[l]++
	}
	newSet := map[string]int{}
	for _, l := range newLines {
		newSet[l]++
	}
	for _, l := range oldLines {
		if newSet[l] == 0 {
			b.WriteString("-" + l + "\n")
		}
	}
	for _, l := range newLines {
		if oldSet[l] == 0 {
			b.WriteString("+" + l + "\n")
		}
	}
	return b.String()
}
