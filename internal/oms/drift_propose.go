package oms

import (
	"fmt"
	"net/http"
	"slices"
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

// DriftUnproposedColumn is a source column whose new type the proposal does not adopt. Somebody has to decide about it.
type DriftUnproposedColumn struct {
	ObjectType string `json:"objectType"`
	Property   string `json:"property"`
	Column     string `json:"column"`
	FromType   string `json:"fromType"`
	ToType     string `json:"toType"`
	Reason     string `json:"reason"`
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
	UnproposedColumns []DriftUnproposedColumn  `json:"unproposedColumns"`
	UpdatedFile       string                   `json:"updatedFile"`
	// MigrationFile holds the castProperty migrations of the widened properties; empty without any.
	MigrationFile string `json:"migrationFile,omitempty"`
	UnifiedDiff   string `json:"unifiedDiff"`
}

// isCompatibleTypeWidening reports whether a drift proposal adopts the change of a source column from one type to
// another. castProperty has to be able to convert the stored values, or the proposal could not be merged.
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

// addCastMigrations declares a castProperty migration for each widened property and returns the changed sources with the
// path of the file that has them. A file has one top-level kind, so they go to the first file of migrations, or to a new one.
func addCastMigrations(files []SourceFile, declared []spec.Migration, widened []DriftWidenedProperty) ([]SourceFile, string, error) {
	var missing []DriftWidenedProperty
	for _, w := range widened {
		// One from an earlier widening of the same property converts this one too.
		if !slices.ContainsFunc(declared, func(m spec.Migration) bool {
			return m.Type == spec.MigCastProperty && m.ObjectType == w.ObjectType && m.Property == w.Property
		}) {
			missing = append(missing, w)
		}
	}
	if len(missing) == 0 {
		return files, "", nil
	}
	target, taken := -1, map[string]bool{}
	doc := &yaml.Node{Kind: yaml.DocumentNode, Content: []*yaml.Node{{Kind: yaml.MappingNode, Tag: "!!map"}}}
	for i, f := range files {
		taken[f.Path] = true
		var d yaml.Node
		if target < 0 && yaml.Unmarshal([]byte(f.Content), &d) == nil && len(d.Content) > 0 {
			if list := yamlMapValue(d.Content[0], "migrations"); list != nil && list.Kind == yaml.SequenceNode {
				target, doc = i, &d
			}
		}
	}
	list := yamlMapValue(doc.Content[0], "migrations")
	if list == nil {
		list = &yaml.Node{Kind: yaml.SequenceNode, Tag: "!!seq"}
		appendYAMLMapEntry(doc.Content[0], "migrations", list)
	}
	for _, w := range missing {
		m := &yaml.Node{Kind: yaml.MappingNode, Tag: "!!map"}
		appendYAMLMapEntry(m, "type", yamlScalar(string(spec.MigCastProperty)))
		appendYAMLMapEntry(m, "objectType", yamlScalar(w.ObjectType))
		appendYAMLMapEntry(m, "property", yamlScalar(w.Property))
		list.Content = append(list.Content, m)
	}
	content, err := encodeYAMLDoc(doc)
	if err != nil {
		return nil, "", err
	}
	out := slices.Clone(files)
	if target >= 0 {
		out[target].Content = content
		return out, out[target].Path, nil
	}
	path := "migrations.yaml"
	for n := 2; taken[path]; n++ {
		path = fmt.Sprintf("migrations-%d.yaml", n)
	}
	return append(out, SourceFile{Path: path, Content: content}), path, nil
}

// unproposedSummary tells in words what a drift proposal leaves out.
func unproposedSummary(cols []DriftUnproposedColumn) string {
	lines := make([]string, len(cols))
	for i, c := range cols {
		lines[i] = fmt.Sprintf("column %s (property %s) changed from %s to %s: %s", c.Column, c.Property, c.FromType, c.ToType, c.Reason)
	}
	return strings.Join(lines, "; ")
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
	unproposed := []DriftUnproposedColumn{}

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
		if strings.EqualFold(strings.TrimSpace(curTypeStr), strings.TrimSpace(mappedOntType)) {
			continue
		}
		if !isCompatibleTypeWidening(curTypeStr, mappedOntType) {
			unproposed = append(unproposed, DriftUnproposedColumn{
				ObjectType: otName,
				Property:   pn,
				Column:     col,
				FromType:   curTypeStr,
				ToType:     mappedOntType,
				Reason: fmt.Sprintf("incompatible type change %s -> %s cannot be safely widened via castProperty; manual migration or a new property is required",
					curTypeStr, mappedOntType),
			})
			continue
		}
		tNode := yamlMapValue(propsNode, pn)
		if tNode != nil && tNode.Kind == yaml.MappingNode { // otherwise the short form "<property>: <type>"
			tNode = yamlMapValue(tNode, "type")
		}
		if tNode == nil || tNode.Kind != yaml.ScalarNode {
			continue
		}
		tNode.Value = mappedOntType
		widenedProps = append(widenedProps, DriftWidenedProperty{
			ObjectType: otName,
			Property:   pn,
			Column:     col,
			FromType:   curTypeStr,
			ToType:     mappedOntType,
		})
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
		failure := apperr.BadRequest("NO_DRIFT_CHANGES", "no new columns or compatible type widenings found to propose for %s.%s", ontName, otName)
		if len(unproposed) > 0 {
			failure = apperr.BadRequest("NO_DRIFT_CHANGES", "nothing can be proposed for %s.%s: %s", ontName, otName, unproposedSummary(unproposed)).
				WithDetails(map[string]any{"unproposedColumns": unproposed})
		}
		httpx.WriteError(w, r, failure)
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
	patchedFiles, migrationFile, err := addCastMigrations(patchedFiles, ont.Migrations, widenedProps)
	if err != nil {
		httpx.WriteError(w, r, apperr.New(http.StatusInternalServerError, "YAML_ENCODE_FAILED", "encode migrations: %v", err))
		return
	}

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
	if len(unproposed) > 0 {
		desc += "\n\nNot part of this proposal: " + unproposedSummary(unproposed) + "."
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
	diff := buildSimpleUnifiedDiff(baseFiles[targetFileIdx].Path, baseFiles[targetFileIdx].Content, encoded)
	if migrationFile != "" {
		content := func(files []SourceFile) string {
			for _, f := range files {
				if f.Path == migrationFile {
					return f.Content
				}
			}
			return ""
		}
		diff += buildSimpleUnifiedDiff(migrationFile, content(baseFiles), content(patchedFiles))
	}
	httpx.WriteJSON(w, http.StatusCreated, DriftProposeResponse{
		Ontology:          ontName,
		ObjectType:        otName,
		Connector:         targetDS.Connector,
		Branch:            br,
		Proposal:          prop,
		AddedProperties:   addedProps,
		WidenedProperties: widenedProps,
		UnproposedColumns: unproposed,
		UpdatedFile:       patchedFiles[targetFileIdx].Path,
		MigrationFile:     migrationFile,
		UnifiedDiff:       diff,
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
