package spec

import (
	"fmt"
	"regexp"
	"slices"
	"sort"
	"strings"

	"gopkg.in/yaml.v3"
)

var reImportAlias = regexp.MustCompile(`^[a-z][a-z0-9_]{0,31}$`)

// CompileOptions configures optional cross-ontology compilation inputs (FD001/FD002).
type CompileOptions struct {
	// Upstream maps ontology apiName -> compiled upstream ontology within the same organization.
	Upstream map[string]*CompiledOntology
}

// PeekOntologyImports extracts the ontology apiName and declared imports from raw parsed files
// before full compilation so OMS or ontoctl can load the required same-organization upstreams.
func PeekOntologyImports(files []*File) (string, []OntologyImport) {
	for _, f := range files {
		if f == nil || f.Root == nil || f.Root.Kind != yaml.MappingNode || len(f.Root.Content) != 2 {
			continue
		}
		if f.Root.Content[0].Value != "ontology" {
			continue
		}
		var r rawOntology
		if err := f.Root.Content[1].Decode(&r); err != nil {
			continue
		}
		return strings.TrimSpace(r.APIName), append([]OntologyImport(nil), r.Imports...)
	}
	return "", nil
}

// compileImports validates ontology.imports (FD001) and materializes explicitly exported
// upstream ValueTypes, SharedProperties, and InterfaceTypes under their `<alias>.<Name>` keys.
func (c *compiler) compileImports() {
	if len(c.ontologies) == 0 {
		return
	}
	first := c.ontologies[0]
	if len(first.v.Imports) == 0 {
		return
	}
	impListNode := fieldNode(first.node, "imports")
	seenAlias := map[string]bool{}
	seenOnt := map[string]bool{}

	for i, rawImp := range first.v.Imports {
		var itemNode *yaml.Node
		if impListNode != nil && i < len(impListNode.Content) {
			itemNode = impListNode.Content[i]
		}
		ip := fmt.Sprintf("ontology.imports[%d]", i)
		if itemNode != nil {
			c.checkKeys(first.file, itemNode, ip, "alias", "ontology", "minVersion")
		}
		alias := strings.TrimSpace(rawImp.Alias)
		ontName := strings.TrimSpace(rawImp.Ontology)
		minVer := rawImp.MinVersion
		if minVer == 0 {
			minVer = 1
		}

		valid := true
		if !reImportAlias.MatchString(alias) {
			c.errf("FD001", fieldPos(first.file, itemNode, "alias"), ip+".alias",
				"import alias %q must match %s", alias, reImportAlias)
			valid = false
		} else if seenAlias[alias] {
			c.errf("FD001", fieldPos(first.file, itemNode, "alias"), ip+".alias",
				"duplicate import alias %q", alias)
			valid = false
		} else {
			seenAlias[alias] = true
		}

		if !reOntologyName.MatchString(ontName) {
			c.errf("FD001", fieldPos(first.file, itemNode, "ontology"), ip+".ontology",
				"imported ontology name %q must match %s", ontName, reOntologyName)
			valid = false
		} else if ontName == c.out.APIName {
			c.errf("FD001", fieldPos(first.file, itemNode, "ontology"), ip+".ontology",
				"ontology %q cannot import itself", ontName)
			valid = false
		} else if seenOnt[ontName] {
			c.errf("FD001", fieldPos(first.file, itemNode, "ontology"), ip+".ontology",
				"duplicate import of ontology %q", ontName)
			valid = false
		} else {
			seenOnt[ontName] = true
		}

		if minVer < 1 {
			c.errf("FD001", fieldPos(first.file, itemNode, "minVersion"), ip+".minVersion",
				"import minVersion must be >= 1; got %d", rawImp.MinVersion)
			valid = false
		}
		if !valid {
			continue
		}

		up := c.upstream[ontName]
		if up == nil {
			c.errf("FD001", fieldPos(first.file, itemNode, "ontology"), ip+".ontology",
				"imported ontology %q not found in current organization (or not provided via --import)", ontName)
			continue
		}
		if up.Version > 0 && up.Version < minVer {
			c.errf("FD001", fieldPos(first.file, itemNode, "minVersion"), ip+".minVersion",
				"imported ontology %q is at active version %d, below required minVersion %d", ontName, up.Version, minVer)
			continue
		}
		if up.Version == 0 && minVer > 1 {
			c.errf("FD001", fieldPos(first.file, itemNode, "minVersion"), ip+".minVersion",
				"imported ontology %q has unresolved version 0, below required minVersion %d", ontName, minVer)
			continue
		}
		if cyclePath := findImportCycle(c.out.APIName, ontName, c.upstream); len(cyclePath) > 0 {
			c.errf("FD001", fieldPos(first.file, itemNode, "ontology"), ip+".ontology",
				"cross-ontology import cycle detected: %s", strings.Join(cyclePath, " -> "))
			continue
		}

		resolved := OntologyImport{
			Alias:           alias,
			Ontology:        ontName,
			MinVersion:      minVer,
			ResolvedVersion: up.Version,
		}
		c.out.Imports = append(c.out.Imports, resolved)
		c.importByAlias[alias] = up
		c.importByName[ontName] = resolved
		c.materializeExportedContracts(alias, up)
	}
}

func findImportCycle(root, start string, upstream map[string]*CompiledOntology) []string {
	visited := map[string]bool{}
	var dfs func(cur string, path []string) []string
	dfs = func(cur string, path []string) []string {
		if cur == root {
			return append(path, root)
		}
		if visited[cur] {
			return nil
		}
		visited[cur] = true
		up := upstream[cur]
		if up == nil {
			return nil
		}
		for _, imp := range up.Imports {
			if cyc := dfs(imp.Ontology, append(path, cur)); len(cyc) > 0 {
				return cyc
			}
		}
		return nil
	}
	return dfs(start, []string{root})
}

func (c *compiler) materializeExportedContracts(alias string, up *CompiledOntology) {
	if up == nil || up.Exports == nil {
		return
	}
	for _, vtName := range up.Exports.ValueTypes {
		if vt := up.ValueTypes[vtName]; vt != nil {
			qname := alias + "." + vtName
			cp := *vt
			cp.APIName = qname
			c.out.ValueTypes[qname] = &cp
		}
	}
	for _, spName := range up.Exports.SharedProperties {
		if sp := up.SharedProperties[spName]; sp != nil {
			qname := alias + "." + spName
			cp := *sp
			cp.APIName = qname
			c.out.SharedProperties[qname] = &cp
		}
	}
	for _, ifName := range up.Exports.InterfaceTypes {
		if it := up.InterfaceTypes[ifName]; it != nil {
			qname := alias + "." + ifName
			cp := InterfaceType{
				APIName:       qname,
				DisplayName:   it.DisplayName,
				Description:   it.Description,
				I18n:          it.I18n,
				Properties:    map[string]*Property{},
				PropertyOrder: append([]string(nil), it.PropertyOrder...),
			}
			for _, ext := range it.Extends {
				if slices.Contains(up.Exports.InterfaceTypes, ext) {
					cp.Extends = append(cp.Extends, alias+"."+ext)
				}
			}
			for k, p := range it.Properties {
				if p != nil {
					pcp := *p
					cp.Properties[k] = &pcp
				}
			}
			for _, il := range it.Links {
				lcp := il
				if strings.HasPrefix(lcp.Target, "@") {
					lcp.Target = "@" + alias + "." + strings.TrimPrefix(lcp.Target, "@")
				} else if lcp.Target != "" && !strings.Contains(lcp.Target, ".") {
					lcp.Target = alias + "." + lcp.Target
				}
				cp.Links = append(cp.Links, lcp)
			}
			c.out.InterfaceTypes[qname] = &cp
		}
	}
}

// checkImportedAssetRef reports FD001 when ref uses `<alias>.<Name>` syntax for a declared import
// alias (or an unknown dot-qualified alias) and the asset was not explicitly exported upstream.
func (c *compiler) checkImportedAssetRef(pos SourcePos, path, kind, ref string) bool {
	alias, name, hasDot := strings.Cut(ref, ".")
	if !hasDot {
		return false
	}
	up, ok := c.importByAlias[alias]
	if !ok {
		c.errf("FD001", pos, path, "referenced %s %q uses undeclared import alias %q", kind, ref, alias)
		return true
	}
	c.errf("FD001", pos, path, "%s %q is not exported by imported ontology %q (add it to %s ontology.exports.%s)",
		kind, name, up.APIName, up.APIName, exportFieldForKind(kind))
	return true
}

func exportFieldForKind(kind string) string {
	switch kind {
	case "valueType":
		return "valueTypes"
	case "sharedProperty":
		return "sharedProperties"
	case "interfaceType":
		return "interfaceTypes"
	case "actionType":
		return "actionTypes"
	case "functionType":
		return "functionTypes"
	default:
		return "objectTypes"
	}
}

// checkImportedKineticRef reports FD004 when ref uses `<alias>.<Name>` syntax for a federated
// actionType or functionType that was not declared or exported upstream.
func (c *compiler) checkImportedKineticRef(pos SourcePos, path, kind, ref string) bool {
	alias, name, hasDot := strings.Cut(ref, ".")
	if !hasDot {
		return false
	}
	up, ok := c.importByAlias[alias]
	if !ok {
		c.errf("FD004", pos, path, "referenced %s %q uses undeclared import alias %q", kind, ref, alias)
		return true
	}
	c.errf("FD004", pos, path, "%s %q is not exported by imported ontology %q (add it to %s ontology.exports.%s)",
		kind, name, up.APIName, up.APIName, exportFieldForKind(kind))
	return true
}

// compileTypeExports validates ontology.exports.{valueTypes,sharedProperties,interfaceTypes,objectTypes} (FD001)
// after all local ValueTypes, SharedProperties, InterfaceTypes, and ObjectTypes are compiled.
func (c *compiler) compileTypeExports() {
	if len(c.ontologies) == 0 {
		return
	}
	first := c.ontologies[0]
	if first.v.Exports == nil {
		return
	}
	expNode := fieldNode(first.node, "exports")
	if expNode != nil {
		c.checkKeys(first.file, expNode, "ontology.exports", "valueTypes", "sharedProperties", "interfaceTypes", "objectTypes", "actionTypes", "functionTypes")
	}

	out := &OntologyExports{}
	checkList := func(field string, items []string, exists func(name string) (bool, string)) []string {
		if len(items) == 0 {
			return nil
		}
		seen := map[string]bool{}
		res := make([]string, 0, len(items))
		ep := "ontology.exports." + field
		pos := fieldPos(first.file, expNode, field)
		for _, raw := range items {
			name := strings.TrimSpace(raw)
			if name == "" {
				c.errf("FD001", pos, ep, "ontology.exports.%s contains empty entry", field)
				continue
			}
			if strings.Contains(name, ".") {
				c.errf("FD001", pos, ep, "ontology.exports.%s cannot re-export imported asset %q", field, name)
				continue
			}
			if seen[name] {
				c.errf("FD001", pos, ep, "duplicate entry %q in ontology.exports.%s", name, field)
				continue
			}
			seen[name] = true
			if ok, reason := exists(name); !ok {
				c.errf("FD001", pos, ep, "ontology.exports.%s references %s", field, reason)
				continue
			}
			res = append(res, name)
		}
		sort.Strings(res)
		return res
	}

	out.ValueTypes = checkList("valueTypes", first.v.Exports.ValueTypes, func(name string) (bool, string) {
		if _, ok := c.out.ValueTypes[name]; !ok {
			return false, fmt.Sprintf("unknown local valueType %q", name)
		}
		return true, ""
	})
	out.SharedProperties = checkList("sharedProperties", first.v.Exports.SharedProperties, func(name string) (bool, string) {
		if _, ok := c.out.SharedProperties[name]; !ok {
			return false, fmt.Sprintf("unknown local sharedProperty %q", name)
		}
		return true, ""
	})
	out.InterfaceTypes = checkList("interfaceTypes", first.v.Exports.InterfaceTypes, func(name string) (bool, string) {
		if _, ok := c.out.InterfaceTypes[name]; !ok {
			return false, fmt.Sprintf("unknown local interfaceType %q", name)
		}
		return true, ""
	})
	out.ObjectTypes = checkList("objectTypes", first.v.Exports.ObjectTypes, func(name string) (bool, string) {
		ot, ok := c.out.ObjectTypes[name]
		if !ok {
			return false, fmt.Sprintf("unknown local objectType %q", name)
		}
		if ot.IsVirtual() {
			return false, fmt.Sprintf("virtual action-log objectType %q cannot be exported", name)
		}
		return true, ""
	})

	if len(out.ValueTypes) > 0 || len(out.SharedProperties) > 0 || len(out.InterfaceTypes) > 0 || len(out.ObjectTypes) > 0 {
		c.out.Exports = out
	}
}

// compileKineticExports validates ontology.exports.{actionTypes,functionTypes} (FD004) after all local
// FunctionTypes and ActionTypes are compiled (and before auto-synthesized action log types).
func (c *compiler) compileKineticExports() {
	if len(c.ontologies) == 0 {
		return
	}
	first := c.ontologies[0]
	if first.v.Exports == nil {
		return
	}
	expNode := fieldNode(first.node, "exports")
	out := c.out.Exports
	if out == nil {
		out = &OntologyExports{}
	}

	var expOT, expIF, expVT []string
	if out != nil {
		expOT, expIF, expVT = out.ObjectTypes, out.InterfaceTypes, out.ValueTypes
	}

	checkRefExported := func(pos SourcePos, ep, ownerKind, ownerName, targetOT, targetIF, vtName string) {
		if targetOT != "" && !slices.Contains(expOT, targetOT) {
			c.errf("FD004", pos, ep,
				"exported %s %q references objectType %q which must also be listed in ontology.exports.objectTypes",
				ownerKind, ownerName, targetOT)
		}
		if targetIF != "" && !slices.Contains(expIF, targetIF) {
			c.errf("FD004", pos, ep,
				"exported %s %q references interfaceType %q which must also be listed in ontology.exports.interfaceTypes",
				ownerKind, ownerName, targetIF)
		}
		if vtName != "" && !strings.Contains(vtName, ".") && !slices.Contains(expVT, vtName) {
			c.errf("FD004", pos, ep,
				"exported %s %q references valueType %q which must also be listed in ontology.exports.valueTypes",
				ownerKind, ownerName, vtName)
		}
	}

	checkKineticList := func(field string, items []string, validate func(name string, pos SourcePos, ep string) bool) []string {
		if len(items) == 0 {
			return nil
		}
		seen := map[string]bool{}
		res := make([]string, 0, len(items))
		ep := "ontology.exports." + field
		pos := fieldPos(first.file, expNode, field)
		for _, raw := range items {
			name := strings.TrimSpace(raw)
			if name == "" {
				c.errf("FD004", pos, ep, "ontology.exports.%s contains empty entry", field)
				continue
			}
			if strings.Contains(name, ".") {
				c.errf("FD004", pos, ep, "ontology.exports.%s cannot re-export imported asset %q", field, name)
				continue
			}
			if seen[name] {
				c.errf("FD004", pos, ep, "duplicate entry %q in ontology.exports.%s", name, field)
				continue
			}
			seen[name] = true
			if !validate(name, pos, ep) {
				continue
			}
			res = append(res, name)
		}
		sort.Strings(res)
		return res
	}

	out.FunctionTypes = checkKineticList("functionTypes", first.v.Exports.FunctionTypes, func(name string, pos SourcePos, ep string) bool {
		ft, ok := c.out.FunctionTypes[name]
		if !ok || ft == nil || ft.IsFederated() {
			c.errf("FD004", pos, ep, "ontology.exports.functionTypes references unknown local functionType %q", name)
			return false
		}
		for _, pn := range ft.ParamOrder {
			fp := ft.Parameters[pn]
			if fp == nil {
				continue
			}
			checkRefExported(pos, ep, "functionType", name, fp.Type.ObjectType, fp.Type.Interface, fp.ValueType)
		}
		checkRefExported(pos, ep, "functionType", name, ft.Output.Type.ObjectType, ft.Output.Type.Interface, "")
		return true
	})

	out.ActionTypes = checkKineticList("actionTypes", first.v.Exports.ActionTypes, func(name string, pos SourcePos, ep string) bool {
		at, ok := c.out.ActionTypes[name]
		if !ok || at == nil || at.IsFederated() {
			c.errf("FD004", pos, ep, "ontology.exports.actionTypes references unknown local actionType %q", name)
			return false
		}
		for _, pn := range at.ParamOrder {
			ap := at.Parameters[pn]
			if ap == nil {
				continue
			}
			checkRefExported(pos, ep, "actionType", name, ap.Type.ObjectType, ap.Type.Interface, ap.ValueType)
		}
		return true
	})

	if !out.IsEmpty() {
		c.out.Exports = out
	}
}

// materializeExportedFunctions registers upstream ontologies' exported FunctionTypes under `<alias>.<name>` (FD004).
func (c *compiler) materializeExportedFunctions() {
	if c.out.FunctionTypes == nil {
		c.out.FunctionTypes = map[string]*FunctionType{}
	}
	for _, imp := range c.out.Imports {
		up := c.importByAlias[imp.Alias]
		if up == nil || up.Exports == nil || len(up.Exports.FunctionTypes) == 0 {
			continue
		}
		for _, fnName := range up.Exports.FunctionTypes {
			src := up.FunctionTypes[fnName]
			if src == nil {
				continue
			}
			qname := imp.Alias + "." + fnName
			cp := *src
			cp.APIName = qname
			cp.SourceOntology = up.APIName
			cp.ImportAlias = imp.Alias
			cp.RemoteAPIName = fnName
			cp.ParamOrder = append([]string(nil), src.ParamOrder...)
			cp.Parameters = make(map[string]*FunctionParam, len(src.Parameters))
			for pn, fp := range src.Parameters {
				if fp == nil {
					continue
				}
				fcp := *fp
				fcp.Fields, fcp.FieldOrder = cloneStructFields(fp.Fields, fp.FieldOrder)
				if fcp.ValueType != "" && !strings.Contains(fcp.ValueType, ".") && slices.Contains(up.Exports.ValueTypes, fcp.ValueType) {
					fcp.ValueType = imp.Alias + "." + fcp.ValueType
				}
				if fcp.Type.Interface != "" && !strings.Contains(fcp.Type.Interface, ".") && slices.Contains(up.Exports.InterfaceTypes, fcp.Type.Interface) {
					fcp.Type.Interface = imp.Alias + "." + fcp.Type.Interface
				}
				if fcp.Type.ObjectType != "" {
					c.snapshotImportedObjectType(imp.Alias, up, up.ObjectTypes[fcp.Type.ObjectType])
				}
				cp.Parameters[pn] = &fcp
			}
			cp.Output.Fields, cp.Output.FieldOrder = cloneStructFields(src.Output.Fields, src.Output.FieldOrder)
			if cp.Output.Type.Interface != "" && !strings.Contains(cp.Output.Type.Interface, ".") && slices.Contains(up.Exports.InterfaceTypes, cp.Output.Type.Interface) {
				cp.Output.Type.Interface = imp.Alias + "." + cp.Output.Type.Interface
			}
			if cp.Output.Type.ObjectType != "" {
				c.snapshotImportedObjectType(imp.Alias, up, up.ObjectTypes[cp.Output.Type.ObjectType])
			}
			c.out.FunctionTypes[qname] = &cp
		}
	}
}

// materializeExportedActions registers upstream ontologies' exported ActionTypes under `<alias>.<name>` (FD004).
func (c *compiler) materializeExportedActions() {
	if c.out.ActionTypes == nil {
		c.out.ActionTypes = map[string]*ActionType{}
	}
	for _, imp := range c.out.Imports {
		up := c.importByAlias[imp.Alias]
		if up == nil || up.Exports == nil || len(up.Exports.ActionTypes) == 0 {
			continue
		}
		for _, actName := range up.Exports.ActionTypes {
			src := up.ActionTypes[actName]
			if src == nil {
				continue
			}
			qname := imp.Alias + "." + actName
			cp := *src
			cp.APIName = qname
			cp.SourceOntology = up.APIName
			cp.ImportAlias = imp.Alias
			cp.RemoteAPIName = actName
			cp.ParamOrder = append([]string(nil), src.ParamOrder...)
			cp.Parameters = make(map[string]*ActionParam, len(src.Parameters))
			for pn, ap := range src.Parameters {
				if ap == nil {
					continue
				}
				acp := *ap
				acp.Fields, acp.FieldOrder = cloneStructFields(ap.Fields, ap.FieldOrder)
				if acp.ValueType != "" && !strings.Contains(acp.ValueType, ".") && slices.Contains(up.Exports.ValueTypes, acp.ValueType) {
					acp.ValueType = imp.Alias + "." + acp.ValueType
				}
				if acp.Type.Interface != "" && !strings.Contains(acp.Type.Interface, ".") && slices.Contains(up.Exports.InterfaceTypes, acp.Type.Interface) {
					acp.Type.Interface = imp.Alias + "." + acp.Type.Interface
				}
				if acp.Type.ObjectType != "" {
					c.snapshotImportedObjectType(imp.Alias, up, up.ObjectTypes[acp.Type.ObjectType])
				}
				cp.Parameters[pn] = &acp
			}
			c.out.ActionTypes[qname] = &cp
		}
	}
}

// checkExportedInterfaceContracts enforces FD003 after interface inheritance and link resolution:
// every link target on an exported InterfaceType (including inherited links) must also be exported.
func (c *compiler) checkExportedInterfaceContracts() {
	if c.out.Exports == nil || len(c.out.Exports.InterfaceTypes) == 0 || len(c.ontologies) == 0 {
		return
	}
	first := c.ontologies[0]
	expNode := fieldNode(first.node, "exports")
	pos := fieldPos(first.file, expNode, "interfaceTypes")
	for _, ifName := range c.out.Exports.InterfaceTypes {
		it := c.out.InterfaceTypes[ifName]
		if it == nil {
			continue
		}
		for _, il := range it.Links {
			if strings.HasPrefix(il.Target, "@") {
				tgtIf := strings.TrimPrefix(il.Target, "@")
				if !slices.Contains(c.out.Exports.InterfaceTypes, tgtIf) {
					c.errf("FD003", pos, "ontology.exports.interfaceTypes",
						"exported interfaceType %q link %q targets interface %q which must also be listed in ontology.exports.interfaceTypes",
						ifName, il.APIName, tgtIf)
				}
			} else if il.Target != "" {
				if !slices.Contains(c.out.Exports.ObjectTypes, il.Target) {
					c.errf("FD003", pos, "ontology.exports.interfaceTypes",
						"exported interfaceType %q link %q targets objectType %q which must also be listed in ontology.exports.objectTypes",
						ifName, il.APIName, il.Target)
				}
			}
		}
	}
}

func (c *compiler) resolveImportedOntology(ref string) (*CompiledOntology, string) {
	ref = strings.TrimSpace(ref)
	if up, ok := c.importByAlias[ref]; ok {
		return up, ref
	}
	if imp, ok := c.importByName[ref]; ok {
		return c.importByAlias[imp.Alias], imp.Alias
	}
	return nil, ""
}

// compileCrossOntologyLinkType validates a LinkType declaring targetOntology (FD002).
func (c *compiler) compileCrossOntologyLinkType(l located[rawLinkType], lt *LinkType) {
	r, f, n := l.v, l.file, l.node
	p := "linkTypes." + r.APIName

	up, alias := c.resolveImportedOntology(r.TargetOntology)
	if up == nil {
		c.errf("FD002", fieldPos(f, n, "targetOntology"), p+".targetOntology",
			"cross-ontology link %q references targetOntology %q which is not declared in ontology.imports", r.APIName, r.TargetOntology)
		return
	}
	lt.TargetOntology = up.APIName

	// Validate from side (must be a local objectType with unique navigation name).
	fromNode := fieldNode(n, "from")
	toNode := fieldNode(n, "to")
	c.checkKeys(f, fromNode, p+".from", "objectType", "apiName", "cardinality")
	c.checkKeys(f, toNode, p+".to", "objectType", "apiName", "cardinality")

	fromOT, fromOK := c.out.ObjectTypes[lt.From.ObjectType]
	if !fromOK {
		c.errf("LT001", fieldPos(f, fromNode, "objectType"), p+".from.objectType",
			"object type %q not found%s", lt.From.ObjectType, didYouMean(lt.From.ObjectType, keys(c.out.ObjectTypes)))
		return
	}
	if !reMemberName.MatchString(lt.From.APIName) {
		c.errf("G003", fieldPos(f, fromNode, "apiName"), p+".from.apiName",
			"link navigation name %q must match %s", lt.From.APIName, reMemberName)
	}
	if lt.From.Cardinality != CardOne {
		c.errf("FD002", fieldPos(f, fromNode, "cardinality"), p+".from.cardinality",
			"cross-ontology link %q must navigate from %s with cardinality ONE (foreign key lives on local from object); got %q",
			r.APIName, lt.From.ObjectType, lt.From.Cardinality)
	}

	// Optional to.apiName / to.cardinality defaults for unidirectional cross-ontology links.
	if strings.TrimSpace(lt.To.APIName) == "" {
		lt.To.APIName = "external_" + lt.APIName
	} else if !reMemberName.MatchString(lt.To.APIName) {
		c.errf("G003", fieldPos(f, toNode, "apiName"), p+".to.apiName",
			"link navigation name %q must match %s", lt.To.APIName, reMemberName)
	}
	if lt.To.Cardinality == "" {
		lt.To.Cardinality = CardMany
	} else if lt.To.Cardinality != CardOne && lt.To.Cardinality != CardMany {
		c.errf("G005", fieldPos(f, toNode, "cardinality"), p+".to.cardinality",
			"cardinality must be ONE or MANY; got %q", lt.To.Cardinality)
	}

	// LT002 on local from side only (target side lives in external ontology).
	if _, isProp := fromOT.Properties[lt.From.APIName]; isProp {
		c.errf("LT002", fieldPos(f, fromNode, "apiName"), p+".from.apiName",
			"navigation name %q conflicts with a property of %s", lt.From.APIName, fromOT.APIName)
	} else {
		names := c.linkNames[fromOT.APIName]
		if names == nil {
			names = map[string]string{}
			c.linkNames[fromOT.APIName] = names
		}
		if other, ok := names[lt.From.APIName]; ok {
			c.errf("LT002", fieldPos(f, fromNode, "apiName"), p+".from.apiName",
				"navigation name %q on %s is already used by link %q", lt.From.APIName, fromOT.APIName, other)
		} else {
			names[lt.From.APIName] = lt.APIName
		}
	}

	// Strictly read-only foreignKey on local from object; no joinTable, viaObjectType, or edge properties.
	if lt.JoinTable != nil {
		c.errf("FD002", fieldPos(f, n, "joinTable"), p+".joinTable",
			"cross-ontology link %q cannot use joinTable; only read-only foreignKey on the local from object is allowed", r.APIName)
		return
	}
	if lt.ViaObjectType != nil {
		c.errf("FD002", fieldPos(f, n, "viaObjectType"), p+".viaObjectType",
			"cross-ontology link %q cannot use viaObjectType; only read-only foreignKey on the local from object is allowed", r.APIName)
		return
	}
	if fieldNode(n, "properties") != nil {
		c.errf("FD002", fieldPos(f, n, "properties"), p+".properties",
			"cross-ontology link %q cannot declare edge properties", r.APIName)
	}
	if lt.ForeignKey == nil {
		c.errf("FD002", posOf(f, n), p,
			"cross-ontology link %q requires foreignKey on local objectType %q", r.APIName, lt.From.ObjectType)
		return
	}

	fk := lt.ForeignKey
	fn := fieldNode(n, "foreignKey")
	fp := p + ".foreignKey"
	c.checkKeys(f, fn, fp, "on", "property")
	if fk.On == "from" {
		fk.On = lt.From.ObjectType
	}
	if fk.On != lt.From.ObjectType {
		c.errf("FD002", fieldPos(f, fn, "on"), fp+".on",
			"cross-ontology link %q foreignKey.on must be local from objectType %q; got %q", r.APIName, lt.From.ObjectType, fk.On)
		return
	}

	fkProp, ok := fromOT.Properties[fk.Property]
	if !ok {
		c.errf("LT004", fieldPos(f, fn, "property"), fp+".property",
			"property %q not found on %s%s", fk.Property, fk.On, didYouMean(fk.Property, fromOT.PropertyOrder))
		return
	}
	if !fkProp.Type.Base.IsScalar() || fkProp.IsDerived() {
		c.errf("FD002", fieldPos(f, fn, "property"), fp+".property",
			"cross-ontology foreign key %s.%s must be a stored scalar property; got %s", fk.On, fk.Property, fkProp.Type)
		return
	}

	// Verify target ObjectType exists AND is explicitly exported in upstream ontology.
	targetOT := up.ObjectTypes[lt.To.ObjectType]
	if targetOT == nil {
		c.errf("FD002", fieldPos(f, toNode, "objectType"), p+".to.objectType",
			"target objectType %q not found in imported ontology %q", lt.To.ObjectType, up.APIName)
		return
	}
	if up.Exports == nil || !slices.Contains(up.Exports.ObjectTypes, lt.To.ObjectType) {
		c.errf("FD001", fieldPos(f, toNode, "objectType"), p+".to.objectType",
			"objectType %q is not exported by imported ontology %q (add it to %s ontology.exports.objectTypes)",
			lt.To.ObjectType, up.APIName, up.APIName)
		return
	}
	if strings.TrimSpace(r.To.APIName) != "" {
		if _, propClash := targetOT.Properties[lt.To.APIName]; propClash {
			c.errf("FD002", fieldPos(f, toNode, "apiName"), p+".to.apiName",
				"reverse navigation name %q conflicts with property on upstream %s.%s", lt.To.APIName, up.APIName, targetOT.APIName)
		} else if _, navClash := up.Navigate(targetOT.APIName, lt.To.APIName); navClash {
			c.errf("FD002", fieldPos(f, toNode, "apiName"), p+".to.apiName",
				"reverse navigation name %q conflicts with an existing link on upstream %s.%s", lt.To.APIName, up.APIName, targetOT.APIName)
		}
	}
	revKey := up.APIName + "." + targetOT.APIName
	if c.reverseLinkNames == nil {
		c.reverseLinkNames = map[string]map[string]string{}
	}
	if c.reverseLinkNames[revKey] == nil {
		c.reverseLinkNames[revKey] = map[string]string{}
	}
	if other, dup := c.reverseLinkNames[revKey][lt.To.APIName]; dup {
		c.errf("FD002", fieldPos(f, toNode, "apiName"), p+".to.apiName",
			"reverse navigation name %q on upstream %s is already used by cross-ontology link %q", lt.To.APIName, revKey, other)
	} else {
		c.reverseLinkNames[revKey][lt.To.APIName] = lt.APIName
	}
	if tgtPK := targetOT.Properties[targetOT.PrimaryKey]; tgtPK != nil && fkProp.Type.Base != tgtPK.Type.Base {
		c.errf("FD002", fieldPos(f, fn, "property"), fp+".property",
			"cross-ontology foreign key %s.%s is %s but %s.%s.%s (primary key) is %s",
			fk.On, fk.Property, fkProp.Type, up.APIName, targetOT.APIName, targetOT.PrimaryKey, tgtPK.Type)
		return
	}

	// Snapshot read-only target ObjectType schema into CompiledOntology for GraphQL/MCP/OSDK/Console.
	if c.out.ImportedObjectTypes == nil {
		c.out.ImportedObjectTypes = map[string]*ImportedObjectType{}
	}
	key := up.APIName + "." + targetOT.APIName
	if _, exists := c.out.ImportedObjectTypes[key]; !exists {
		tbl := targetOT.TableName
		if tbl == "" && !targetOT.IsVirtualTable() && !targetOT.IsVirtual() {
			tbl = ObjectTableName(up.APIName, targetOT.APIName)
		}
		snap := &ImportedObjectType{
			Ontology:       up.APIName,
			Alias:          alias,
			APIName:        targetOT.APIName,
			DisplayName:    targetOT.DisplayName,
			Description:    targetOT.Description,
			I18n:           targetOT.I18n,
			PrimaryKey:     targetOT.PrimaryKey,
			TitleProperty:  targetOT.TitleProperty,
			TableName:      tbl,
			IsVirtualTable: targetOT.IsVirtualTable(),
			Markings:       append([]string(nil), targetOT.Markings...),
			TenantScope:    targetOT.TenantScope,
			Properties:     make(map[string]*Property, len(targetOT.Properties)),
			PropertyOrder:  append([]string(nil), targetOT.PropertyOrder...),
		}
		for pn, pr := range targetOT.Properties {
			if pr != nil {
				cp := *pr
				snap.Properties[pn] = &cp
			}
		}
		c.out.ImportedObjectTypes[key] = snap
	}
}
