package pkgbundle

import (
	"fmt"
	"path"
	"sort"
	"strings"

	"gopkg.in/yaml.v3"

	"github.com/acme/ontology/internal/spec"
)

// PackageDependency declares a SemVer constraint on another Ontology Package.
type PackageDependency struct {
	Name         string `yaml:"name" json:"name"`
	VersionRange string `yaml:"versionRange" json:"versionRange"`
	Optional     bool   `yaml:"optional,omitempty" json:"optional,omitempty"`
}

// AssetOwnership tracks which ontology assets a package contributes so multi-package installs
// into the same target ontology detect cross-package collisions and support clean upgrades.
type AssetOwnership struct {
	ObjectTypes      []string `json:"objectTypes,omitempty"`
	Interfaces       []string `json:"interfaces,omitempty"`
	SharedProperties []string `json:"sharedProperties,omitempty"`
	LinkTypes        []string `json:"linkTypes,omitempty"`
	ActionTypes      []string `json:"actionTypes,omitempty"`
	FunctionTypes    []string `json:"functionTypes,omitempty"`
	ObjectViews      []string `json:"objectViews,omitempty"`
	WorkshopApps     []string `json:"workshopApps,omitempty"`
	SkillTypes       []string `json:"skillTypes,omitempty"`
	AgentTypes       []string `json:"agentTypes,omitempty"`
	CodeRules        []string `json:"codeRules,omitempty"`
	Files            []string `json:"files,omitempty"`
}

// Canonical 409 conflict error codes for Ontology Package dependency & ownership governance.
const (
	CodePackageDependencyCycle    = "PACKAGE_DEPENDENCY_CYCLE"
	CodePackageDependencyConflict = "PACKAGE_DEPENDENCY_CONFLICT"
	CodePackageAssetConflict      = "PACKAGE_ASSET_CONFLICT"
	CodePackageStillRequired      = "PACKAGE_STILL_REQUIRED"
	CodeMissingDependency         = "MISSING_DEPENDENCY"
)

// AssetLockEntry is one (kind, name) domain asset owned by an active package installation.
type AssetLockEntry struct {
	AssetKind string `json:"assetKind"`
	AssetName string `json:"assetName"`
}

// Entries flattens all domain assets in AssetOwnership into sorted (assetKind, assetName) pairs
// for transactional persistence in oms.package_asset_lock.
func (a AssetOwnership) Entries() []AssetLockEntry {
	var out []AssetLockEntry
	add := func(kind string, names []string) {
		for _, n := range names {
			n = strings.TrimSpace(n)
			if n != "" {
				out = append(out, AssetLockEntry{AssetKind: kind, AssetName: n})
			}
		}
	}
	add("objectType", a.ObjectTypes)
	add("interface", a.Interfaces)
	add("sharedProperty", a.SharedProperties)
	add("linkType", a.LinkTypes)
	add("actionType", a.ActionTypes)
	add("functionType", a.FunctionTypes)
	add("objectView", a.ObjectViews)
	add("workshopApp", a.WorkshopApps)
	add("skillType", a.SkillTypes)
	add("agentType", a.AgentTypes)
	add("codeRule", a.CodeRules)
	sort.Slice(out, func(i, j int) bool {
		if out[i].AssetKind != out[j].AssetKind {
			return out[i].AssetKind < out[j].AssetKind
		}
		return out[i].AssetName < out[j].AssetName
	})
	return out
}

// OwnershipConflict identifies one asset already owned by a different installed package.
type OwnershipConflict struct {
	AssetKind    string `json:"assetKind"`
	AssetName    string `json:"assetName"`
	OwnerPackage string `json:"ownerPackage"`
}

// ReleaseSummary is the resolver's read-only view of one available release in oms.package_release.
type ReleaseSummary struct {
	Name         string              `json:"name"`
	Version      string              `json:"version"`
	Checksum     string              `json:"checksumSha256"`
	Dependencies []PackageDependency `json:"dependencies"`
	OwnedAssets  AssetOwnership      `json:"ownedAssets"`
	Yanked       bool                `json:"yanked"`
}

// InstalledSummary is the resolver's read-only view of one ACTIVE installed package in oms.package_install.
type InstalledSummary struct {
	InstallID      string              `json:"installId"`
	PackageName    string              `json:"packageName"`
	PackageVersion string              `json:"packageVersion"`
	TargetOntology string              `json:"targetOntology"`
	Dependencies   []PackageDependency `json:"dependencies"`
	OwnedAssets    AssetOwnership      `json:"ownedAssets"`
}

// InstallPlanStep is one topologically ordered package action produced by ResolveInstallPlan.
type InstallPlanStep struct {
	PackageName    string `json:"packageName"`
	Version        string `json:"version"`
	Action         string `json:"action"` // INSTALL | UPGRADE | SATISFIED
	CurrentVersion string `json:"currentVersion,omitempty"`
	RequiredBy     string `json:"requiredBy,omitempty"`
	Source         string `json:"source"` // ARCHIVE | REGISTRY | INSTALLED
}

// DependencyError carries a structured conflict error code for OMS HTTP responses.
type DependencyError struct {
	Code    string
	Message string
	Details map[string]any
}

func (e *DependencyError) Error() string { return e.Message }

// ExtractOwnership builds an AssetOwnership snapshot from a compiled ontology and package file list.
func ExtractOwnership(ont *spec.CompiledOntology, files []FileEntry) AssetOwnership {
	var own AssetOwnership
	for _, f := range files {
		base := strings.ToLower(path.Base(f.Path))
		if base == "package.yaml" || base == "package.yml" {
			continue
		}
		if !isOntologyRootContent(f.Content) {
			own.Files = append(own.Files, f.Path)
		}
	}
	sort.Strings(own.Files)
	if ont == nil {
		return own
	}
	own.ObjectTypes = mapKeys(ont.ObjectTypes)
	own.Interfaces = mapKeys(ont.InterfaceTypes)
	own.SharedProperties = mapKeys(ont.SharedProperties)
	own.LinkTypes = mapKeys(ont.LinkTypes)
	own.ActionTypes = mapKeys(ont.ActionTypes)
	own.FunctionTypes = mapKeys(ont.FunctionTypes)
	own.ObjectViews = mapKeys(ont.ObjectViews)
	own.WorkshopApps = mapKeys(ont.WorkshopApps)
	own.SkillTypes = mapKeys(ont.SkillTypes)
	own.AgentTypes = mapKeys(ont.AgentTypes)
	own.CodeRules = mapKeys(ont.CodeRules)
	return own
}

// IsEmpty reports whether no domain ontology assets are recorded in a.
func (a AssetOwnership) IsEmpty() bool {
	return len(a.ObjectTypes) == 0 && len(a.Interfaces) == 0 && len(a.SharedProperties) == 0 &&
		len(a.LinkTypes) == 0 && len(a.ActionTypes) == 0 && len(a.FunctionTypes) == 0 &&
		len(a.ObjectViews) == 0 && len(a.WorkshopApps) == 0 && len(a.SkillTypes) == 0 && len(a.AgentTypes) == 0 &&
		len(a.CodeRules) == 0
}

// ExtractOwnershipFromFiles inspects raw ontology YAML files directly so extension packages
// that reference assets from a dependency package still carry accurate asset ownership.
func ExtractOwnershipFromFiles(files []FileEntry) AssetOwnership {
	sets := map[string]map[string]bool{
		"objectTypes":      {},
		"interfaces":       {},
		"sharedProperties": {},
		"linkTypes":        {},
		"actionTypes":      {},
		"functionTypes":    {},
		"objectViews":      {},
		"workshopApps":     {},
		"skillTypes":       {},
		"agentTypes":       {},
		"codeRules":        {},
	}
	addName := func(bucket, name string) {
		name = strings.TrimSpace(name)
		if name != "" {
			sets[bucket][name] = true
		}
	}
	extractOne := func(bucket string, n *yaml.Node) {
		if n == nil || n.Kind != yaml.MappingNode {
			return
		}
		if v := mappingGet(n, "apiName"); v != nil {
			addName(bucket, v.Value)
		}
	}
	extractList := func(bucket string, n *yaml.Node) {
		if n == nil || n.Kind != yaml.SequenceNode {
			return
		}
		for _, item := range n.Content {
			extractOne(bucket, item)
		}
	}

	var ownFiles []string
	for _, f := range files {
		base := strings.ToLower(path.Base(f.Path))
		if base == "package.yaml" || base == "package.yml" {
			continue
		}
		if !isOntologyRootContent(f.Content) {
			ownFiles = append(ownFiles, f.Path)
		}
		var doc yaml.Node
		if err := yaml.Unmarshal([]byte(f.Content), &doc); err != nil || len(doc.Content) == 0 {
			continue
		}
		root := doc.Content[0]
		if root.Kind != yaml.MappingNode || len(root.Content) < 2 {
			continue
		}
		key, val := root.Content[0].Value, root.Content[1]
		switch key {
		case "objectType":
			extractOne("objectTypes", val)
		case "objectTypes":
			extractList("objectTypes", val)
		case "interfaceType":
			extractOne("interfaces", val)
		case "interfaceTypes":
			extractList("interfaces", val)
		case "sharedProperties":
			extractList("sharedProperties", val)
		case "linkType":
			extractOne("linkTypes", val)
		case "linkTypes":
			extractList("linkTypes", val)
		case "actionType":
			extractOne("actionTypes", val)
		case "actionTypes":
			extractList("actionTypes", val)
		case "functionType":
			extractOne("functionTypes", val)
		case "functionTypes":
			extractList("functionTypes", val)
		case "objectView":
			extractOne("objectViews", val)
		case "objectViews":
			extractList("objectViews", val)
		case "workshopApp":
			extractOne("workshopApps", val)
		case "workshopApps":
			extractList("workshopApps", val)
		case "skillType":
			extractOne("skillTypes", val)
		case "skillTypes":
			extractList("skillTypes", val)
		case "agentType":
			extractOne("agentTypes", val)
		case "agentTypes":
			extractList("agentTypes", val)
		case "codeRule":
			extractOne("codeRules", val)
		case "codeRules":
			extractList("codeRules", val)
		}
	}
	sort.Strings(ownFiles)
	return AssetOwnership{
		ObjectTypes:      mapKeys(sets["objectTypes"]),
		Interfaces:       mapKeys(sets["interfaces"]),
		SharedProperties: mapKeys(sets["sharedProperties"]),
		LinkTypes:        mapKeys(sets["linkTypes"]),
		ActionTypes:      mapKeys(sets["actionTypes"]),
		FunctionTypes:    mapKeys(sets["functionTypes"]),
		ObjectViews:      mapKeys(sets["objectViews"]),
		WorkshopApps:     mapKeys(sets["workshopApps"]),
		SkillTypes:       mapKeys(sets["skillTypes"]),
		AgentTypes:       mapKeys(sets["agentTypes"]),
		CodeRules:        mapKeys(sets["codeRules"]),
		Files:            ownFiles,
	}
}

// CheckOwnershipConflicts reports any assets in incoming that are already owned by another ACTIVE
// package (packageName != incomingPkg) installed into the same targetOntology.
func CheckOwnershipConflicts(incomingPkg string, incoming AssetOwnership, existing []InstalledSummary) []OwnershipConflict {
	var conflicts []OwnershipConflict
	checkKind := func(kind string, names []string, existingOf func(AssetOwnership) []string) {
		if len(names) == 0 {
			return
		}
		incomingSet := map[string]bool{}
		for _, n := range names {
			incomingSet[n] = true
		}
		for _, ex := range existing {
			if ex.PackageName == incomingPkg {
				continue
			}
			for _, n := range existingOf(ex.OwnedAssets) {
				if incomingSet[n] {
					conflicts = append(conflicts, OwnershipConflict{
						AssetKind:    kind,
						AssetName:    n,
						OwnerPackage: ex.PackageName + "@" + ex.PackageVersion,
					})
				}
			}
		}
	}
	checkKind("objectType", incoming.ObjectTypes, func(a AssetOwnership) []string { return a.ObjectTypes })
	checkKind("interface", incoming.Interfaces, func(a AssetOwnership) []string { return a.Interfaces })
	checkKind("sharedProperty", incoming.SharedProperties, func(a AssetOwnership) []string { return a.SharedProperties })
	checkKind("linkType", incoming.LinkTypes, func(a AssetOwnership) []string { return a.LinkTypes })
	checkKind("actionType", incoming.ActionTypes, func(a AssetOwnership) []string { return a.ActionTypes })
	checkKind("functionType", incoming.FunctionTypes, func(a AssetOwnership) []string { return a.FunctionTypes })
	checkKind("objectView", incoming.ObjectViews, func(a AssetOwnership) []string { return a.ObjectViews })
	checkKind("workshopApp", incoming.WorkshopApps, func(a AssetOwnership) []string { return a.WorkshopApps })
	checkKind("skillType", incoming.SkillTypes, func(a AssetOwnership) []string { return a.SkillTypes })
	checkKind("agentType", incoming.AgentTypes, func(a AssetOwnership) []string { return a.AgentTypes })
	checkKind("codeRule", incoming.CodeRules, func(a AssetOwnership) []string { return a.CodeRules })
	return conflicts
}

// CheckDependentsBeforeChange checks whether removing targetPkg (or rolling it back to newVersion == "" for removal
// or a specific SemVer string for rollback) would break any other ACTIVE installed package's SemVer dependency.
func CheckDependentsBeforeChange(targetPkg, newVersion string, activeInstalls []InstalledSummary) *DependencyError {
	var parsedNew SemVer
	var hasNew bool
	if strings.TrimSpace(newVersion) != "" {
		if v, err := ParseSemVer(newVersion); err == nil {
			parsedNew = v
			hasNew = true
		}
	}
	var blockers []string
	for _, inst := range activeInstalls {
		if inst.PackageName == targetPkg {
			continue
		}
		for _, dep := range inst.Dependencies {
			if dep.Name != targetPkg || dep.Optional {
				continue
			}
			if !hasNew {
				blockers = append(blockers, fmt.Sprintf("%s@%s requires %s %s", inst.PackageName, inst.PackageVersion, dep.Name, dep.VersionRange))
				continue
			}
			vr, err := ParseVersionRange(dep.VersionRange)
			if err != nil || !vr.Matches(parsedNew) {
				blockers = append(blockers, fmt.Sprintf("%s@%s requires %s %s (incompatible with %s)", inst.PackageName, inst.PackageVersion, dep.Name, dep.VersionRange, newVersion))
			}
		}
	}
	if len(blockers) > 0 {
		sort.Strings(blockers)
		return &DependencyError{
			Code:    CodePackageStillRequired,
			Message: fmt.Sprintf("package %q cannot be changed while still required by active dependents: %s", targetPkg, strings.Join(blockers, "; ")),
			Details: map[string]any{"blockers": blockers, "package": targetPkg},
		}
	}
	return nil
}

type depConstraint struct {
	from     string
	fromVer  string
	rangeRaw string
	vr       VersionRange
	optional bool
	path     string
}

type solverCandidate struct {
	step    InstallPlanStep
	ver     SemVer
	deps    []PackageDependency
	lineage string // e.g. "app@1.0.0 -> libX ^1.0.0 (1.2.0)"
}

// ResolveInstallPlan executes a deterministic Max-Satisfying SemVer backtracking topological solver
// for rootManifest against currently installed ACTIVE packages and available tenant registry releases.
//
// It detects cycles (PACKAGE_DEPENDENCY_CYCLE), missing dependencies (MISSING_DEPENDENCY), and
// incompatible / disjoint SemVer ranges (PACKAGE_DEPENDENCY_CONFLICT with full conflictPaths tree),
// returning steps in strict topological order (dependencies before dependents).
func ResolveInstallPlan(
	root PackageManifest,
	installed []InstalledSummary,
	registry []ReleaseSummary,
) ([]InstallPlanStep, error) {
	installedByName := map[string]InstalledSummary{}
	for _, in := range installed {
		installedByName[in.PackageName] = in
	}
	regByName := map[string][]ReleaseSummary{}
	for _, r := range registry {
		if r.Yanked {
			continue
		}
		regByName[r.Name] = append(regByName[r.Name], r)
	}
	for name := range regByName {
		sort.Slice(regByName[name], func(i, j int) bool {
			vi, ei := ParseSemVer(regByName[name][i].Version)
			vj, ej := ParseSemVer(regByName[name][j].Version)
			if ei != nil || ej != nil {
				return regByName[name][i].Version > regByName[name][j].Version
			}
			return vi.Compare(vj) > 0 // highest SemVer first (Max-Satisfying)
		})
	}

	rootVer, err := ParseSemVer(root.Version)
	if err != nil {
		return nil, &DependencyError{
			Code:    "INVALID_VERSION",
			Message: fmt.Sprintf("root package %q has invalid version %q: %v", root.Name, root.Version, err),
		}
	}
	rootAction := "INSTALL"
	rootCur := ""
	if cur, ok := installedByName[root.Name]; ok {
		rootCur = cur.PackageVersion
		rootAction = "UPGRADE"
	}

	rootCand := solverCandidate{
		step: InstallPlanStep{
			PackageName:    root.Name,
			Version:        root.Version,
			Action:         rootAction,
			CurrentVersion: rootCur,
			Source:         "ARCHIVE",
		},
		ver:     rootVer,
		deps:    root.Dependencies,
		lineage: fmt.Sprintf("%s@%s", root.Name, root.Version),
	}

	// Validate root dependency syntax upfront.
	for _, d := range root.Dependencies {
		if strings.TrimSpace(d.Name) == "" {
			continue
		}
		if _, err := ParseVersionRange(d.VersionRange); err != nil {
			return nil, &DependencyError{
				Code:    "INVALID_VERSION_RANGE",
				Message: fmt.Sprintf("package %q declares invalid constraint %q for %q", root.Name, d.VersionRange, d.Name),
			}
		}
	}

	type solverState struct {
		selected    map[string]solverCandidate
		absentOpt   map[string]bool
		constraints map[string][]depConstraint
	}

	cloneState := func(st solverState) solverState {
		ns := solverState{
			selected:    make(map[string]solverCandidate, len(st.selected)+1),
			absentOpt:   make(map[string]bool, len(st.absentOpt)),
			constraints: make(map[string][]depConstraint, len(st.constraints)+2),
		}
		for k, v := range st.selected {
			ns.selected[k] = v
		}
		for k, v := range st.absentOpt {
			ns.absentOpt[k] = v
		}
		for k, v := range st.constraints {
			cp := make([]depConstraint, len(v))
			copy(cp, v)
			ns.constraints[k] = cp
		}
		return ns
	}

	// detectCycle checks whether the selected graph + newly declared edges from pkg contain any directed cycle.
	detectCycle := func(sel map[string]solverCandidate) []string {
		state := map[string]int{} // 0=unvisited, 1=visiting, 2=done
		var stack []string
		names := make([]string, 0, len(sel))
		for k := range sel {
			names = append(names, k)
		}
		sort.Strings(names)

		var dfs func(u string) []string
		dfs = func(u string) []string {
			state[u] = 1
			stack = append(stack, u)
			node := sel[u]
			for _, d := range node.deps {
				v := strings.TrimSpace(d.Name)
				if v == "" {
					continue
				}
				if state[v] == 1 {
					idx := 0
					for i, s := range stack {
						if s == v {
							idx = i
							break
						}
					}
					cycle := append([]string(nil), stack[idx:]...)
					cycle = append(cycle, v)
					return cycle
				}
				if _, exists := sel[v]; exists && state[v] == 0 {
					if cyc := dfs(v); len(cyc) > 0 {
						return cyc
					}
				}
			}
			stack = stack[:len(stack)-1]
			state[u] = 2
			return nil
		}
		for _, n := range names {
			if state[n] == 0 {
				if cyc := dfs(n); len(cyc) > 0 {
					return cyc
				}
			}
		}
		return nil
	}

	addNodeConstraints := func(st *solverState, cand solverCandidate) *DependencyError {
		for _, dep := range cand.deps {
			depName := strings.TrimSpace(dep.Name)
			if depName == "" {
				continue
			}
			vr, err := ParseVersionRange(dep.VersionRange)
			if err != nil {
				return &DependencyError{
					Code:    "INVALID_VERSION_RANGE",
					Message: fmt.Sprintf("package %q declares invalid constraint %q for %q", cand.step.PackageName, dep.VersionRange, depName),
				}
			}
			cPath := fmt.Sprintf("%s -> %s %s", cand.lineage, depName, dep.VersionRange)
			st.constraints[depName] = append(st.constraints[depName], depConstraint{
				from:     cand.step.PackageName,
				fromVer:  cand.step.Version,
				rangeRaw: dep.VersionRange,
				vr:       vr,
				optional: dep.Optional,
				path:     cPath,
			})
			if depName == cand.step.PackageName {
				return &DependencyError{
					Code:    CodePackageDependencyCycle,
					Message: fmt.Sprintf("circular package dependency detected: %s -> %s", depName, depName),
					Details: map[string]any{"cycle": []string{depName, depName}},
				}
			}
			// If depName is already selected, verify both acyclicity and constraint compatibility immediately.
			if existing, ok := st.selected[depName]; ok {
				if cyc := detectCycle(st.selected); len(cyc) > 0 {
					return &DependencyError{
						Code:    CodePackageDependencyCycle,
						Message: fmt.Sprintf("circular package dependency detected: %s", strings.Join(cyc, " -> ")),
						Details: map[string]any{"cycle": cyc},
					}
				}
				if !vr.Matches(existing.ver) {
					return buildConflictError(depName, st.constraints[depName], len(regByName[depName]) == 0 && installedByName[depName].PackageName == "")
				}
			}
			if !dep.Optional && st.absentOpt[depName] {
				delete(st.absentOpt, depName)
			}
		}
		return nil
	}

	// Build candidate list for depName matching all current constraints (installed first if matching, then max-satisfying registry releases).
	candidatesFor := func(depName string, cList []depConstraint) []solverCandidate {
		matchesAll := func(v SemVer) bool {
			for _, c := range cList {
				if !c.vr.Matches(v) {
					return false
				}
			}
			return true
		}
		firstReq := cList[0]
		var out []solverCandidate
		seenVer := map[string]bool{}
		if cur, ok := installedByName[depName]; ok {
			if cv, err := ParseSemVer(cur.PackageVersion); err == nil && matchesAll(cv) {
				seenVer[cur.PackageVersion] = true
				out = append(out, solverCandidate{
					step: InstallPlanStep{
						PackageName:    depName,
						Version:        cur.PackageVersion,
						Action:         "SATISFIED",
						CurrentVersion: cur.PackageVersion,
						RequiredBy:     firstReq.from,
						Source:         "INSTALLED",
					},
					ver:     cv,
					deps:    cur.Dependencies,
					lineage: fmt.Sprintf("%s (%s)", firstReq.path, cur.PackageVersion),
				})
			}
		}
		for _, rel := range regByName[depName] {
			if seenVer[rel.Version] {
				continue
			}
			rv, err := ParseSemVer(rel.Version)
			if err != nil || !matchesAll(rv) {
				continue
			}
			seenVer[rel.Version] = true
			act := "INSTALL"
			curVer := ""
			if cur, ok := installedByName[depName]; ok {
				act = "UPGRADE"
				curVer = cur.PackageVersion
			}
			out = append(out, solverCandidate{
				step: InstallPlanStep{
					PackageName:    depName,
					Version:        rel.Version,
					Action:         act,
					CurrentVersion: curVer,
					RequiredBy:     firstReq.from,
					Source:         "REGISTRY",
				},
				ver:     rv,
				deps:    rel.Dependencies,
				lineage: fmt.Sprintf("%s (%s)", firstReq.path, rel.Version),
			})
		}
		return out
	}

	const maxBacktrackSteps = 2000
	stepsExplored := 0
	var bestErr *DependencyError
	recordErr := func(e *DependencyError) {
		if e == nil {
			return
		}
		if bestErr == nil {
			bestErr = e
			return
		}
		// Prefer cycle errors over generic conflicts, and richer conflictPaths over shallower ones.
		if e.Code == CodePackageDependencyCycle && bestErr.Code != CodePackageDependencyCycle {
			bestErr = e
			return
		}
		if bestErr.Code != CodePackageDependencyCycle {
			newPaths, _ := e.Details["conflictPaths"].([]string)
			oldPaths, _ := bestErr.Details["conflictPaths"].([]string)
			if len(newPaths) > len(oldPaths) {
				bestErr = e
			}
		}
	}

	var solve func(st solverState) (map[string]solverCandidate, bool)
	solve = func(st solverState) (map[string]solverCandidate, bool) {
		stepsExplored++
		if stepsExplored > maxBacktrackSteps {
			return nil, false
		}
		// Find next unresolved dependency deterministically (required deps first, alphabetical).
		var nextPkg string
		nextRequired := false
		names := make([]string, 0, len(st.constraints))
		for k := range st.constraints {
			names = append(names, k)
		}
		sort.Strings(names)
		for _, name := range names {
			if _, ok := st.selected[name]; ok || st.absentOpt[name] {
				continue
			}
			req := false
			for _, c := range st.constraints[name] {
				if !c.optional {
					req = true
					break
				}
			}
			if nextPkg == "" || (req && !nextRequired) {
				nextPkg = name
				nextRequired = req
			}
		}
		if nextPkg == "" {
			if cyc := detectCycle(st.selected); len(cyc) > 0 {
				recordErr(&DependencyError{
					Code:    CodePackageDependencyCycle,
					Message: fmt.Sprintf("circular package dependency detected: %s", strings.Join(cyc, " -> ")),
					Details: map[string]any{"cycle": cyc},
				})
				return nil, false
			}
			return st.selected, true
		}

		cList := st.constraints[nextPkg]
		cands := candidatesFor(nextPkg, cList)
		if len(cands) == 0 {
			if !nextRequired {
				ns := cloneState(st)
				ns.absentOpt[nextPkg] = true
				return solve(ns)
			}
			isMissing := len(regByName[nextPkg]) == 0 && installedByName[nextPkg].PackageName == ""
			recordErr(buildConflictError(nextPkg, cList, isMissing))
			return nil, false
		}

		for _, cand := range cands {
			ns := cloneState(st)
			ns.selected[nextPkg] = cand
			if cyc := detectCycle(ns.selected); len(cyc) > 0 {
				recordErr(&DependencyError{
					Code:    CodePackageDependencyCycle,
					Message: fmt.Sprintf("circular package dependency detected: %s", strings.Join(cyc, " -> ")),
					Details: map[string]any{"cycle": cyc},
				})
				continue
			}
			if derr := addNodeConstraints(&ns, cand); derr != nil {
				recordErr(derr)
				continue
			}
			if sol, ok := solve(ns); ok {
				return sol, true
			}
		}
		return nil, false
	}

	initState := solverState{
		selected:    map[string]solverCandidate{root.Name: rootCand},
		absentOpt:   map[string]bool{},
		constraints: map[string][]depConstraint{},
	}
	if derr := addNodeConstraints(&initState, rootCand); derr != nil {
		return nil, derr
	}
	sol, ok := solve(initState)
	if !ok {
		if bestErr != nil {
			return nil, bestErr
		}
		return nil, &DependencyError{
			Code:    CodePackageDependencyConflict,
			Message: fmt.Sprintf("unable to satisfy SemVer dependency graph for %s@%s", root.Name, root.Version),
		}
	}

	// Emit strict deterministic topological order (dependencies strictly before dependents, root last).
	visited := map[string]bool{}
	var order []string
	var topo func(name string)
	topo = func(name string) {
		if visited[name] {
			return
		}
		visited[name] = true
		node := sol[name]
		depNames := make([]string, 0, len(node.deps))
		for _, d := range node.deps {
			dn := strings.TrimSpace(d.Name)
			if dn != "" {
				if _, ok := sol[dn]; ok {
					depNames = append(depNames, dn)
				}
			}
		}
		sort.Strings(depNames)
		for _, dn := range depNames {
			topo(dn)
		}
		order = append(order, name)
	}
	topo(root.Name)

	steps := make([]InstallPlanStep, 0, len(order))
	for _, name := range order {
		if cand, ok := sol[name]; ok {
			steps = append(steps, cand.step)
		}
	}
	return steps, nil
}

func buildConflictError(depName string, cList []depConstraint, missing bool) *DependencyError {
	var reqStrs []string
	var conflictPaths []string
	seenPath := map[string]bool{}
	for _, c := range cList {
		reqStrs = append(reqStrs, fmt.Sprintf("%s@%s requires %s %s", c.from, c.fromVer, depName, c.vr.Raw))
		if c.path != "" && !seenPath[c.path] {
			seenPath[c.path] = true
			conflictPaths = append(conflictPaths, c.path)
		}
	}
	sort.Strings(reqStrs)
	sort.Strings(conflictPaths)
	if missing {
		return &DependencyError{
			Code:    CodeMissingDependency,
			Message: fmt.Sprintf("missing required package dependency %q (%s)", depName, strings.Join(reqStrs, "; ")),
			Details: map[string]any{
				"package":       depName,
				"constraints":   reqStrs,
				"conflictPaths": conflictPaths,
			},
		}
	}
	return &DependencyError{
		Code:    CodePackageDependencyConflict,
		Message: fmt.Sprintf("no release of %q satisfies all constraints (%s)", depName, strings.Join(reqStrs, "; ")),
		Details: map[string]any{
			"package":       depName,
			"constraints":   reqStrs,
			"conflictPaths": conflictPaths,
		},
	}
}

func mapKeys[V any](m map[string]V) []string {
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
