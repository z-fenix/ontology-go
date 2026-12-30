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
			Code:    "PACKAGE_IN_USE",
			Message: fmt.Sprintf("package %q cannot be changed: %s", targetPkg, strings.Join(blockers, "; ")),
			Details: map[string]any{"blockers": blockers, "package": targetPkg},
		}
	}
	return nil
}

// ResolveInstallPlan resolves the transitive dependency graph for rootManifest against currently
// installed ACTIVE packages and available tenant registry releases.
// It detects cycles (DEPENDENCY_CYCLE), missing dependencies (MISSING_DEPENDENCY), and incompatible
// version constraints (VERSION_CONFLICT), returning steps in strict topological order (dependencies first).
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
			return vi.Compare(vj) > 0 // highest SemVer first
		})
	}

	// Track accumulated version constraints per package across the full graph so conflicts are caught cleanly.
	constraints := map[string][]struct {
		from string
		vr   VersionRange
	}{}
	selected := map[string]InstallPlanStep{}
	depsOf := map[string][]PackageDependency{
		root.Name: root.Dependencies,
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
		if cur.PackageVersion == root.Version {
			rootAction = "UPGRADE" // re-install / refresh explicit root
		} else {
			rootAction = "UPGRADE"
		}
	}
	selected[root.Name] = InstallPlanStep{
		PackageName:    root.Name,
		Version:        root.Version,
		Action:         rootAction,
		CurrentVersion: rootCur,
		Source:         "ARCHIVE",
	}

	// Cycle detection + BFS/DFS resolution.
	visiting := map[string]bool{}
	visited := map[string]bool{}
	var order []string

	var visit func(pkgName string, path []string) error
	visit = func(pkgName string, path []string) error {
		if visiting[pkgName] {
			cycle := append(append([]string(nil), path...), pkgName)
			return &DependencyError{
				Code:    "DEPENDENCY_CYCLE",
				Message: fmt.Sprintf("circular package dependency detected: %s", strings.Join(cycle, " -> ")),
				Details: map[string]any{"cycle": cycle},
			}
		}
		if visited[pkgName] {
			return nil
		}
		visiting[pkgName] = true
		nextPath := append(append([]string(nil), path...), pkgName)

		for _, dep := range depsOf[pkgName] {
			depName := strings.TrimSpace(dep.Name)
			if depName == "" {
				continue
			}
			vr, err := ParseVersionRange(dep.VersionRange)
			if err != nil {
				return &DependencyError{
					Code:    "INVALID_VERSION_RANGE",
					Message: fmt.Sprintf("package %q declares invalid constraint %q for %q", pkgName, dep.VersionRange, depName),
				}
			}
			constraints[depName] = append(constraints[depName], struct {
				from string
				vr   VersionRange
			}{from: pkgName, vr: vr})

			// If depName is the root package itself, check cycle + version match.
			if depName == root.Name {
				if visiting[root.Name] {
					cycle := append(nextPath, root.Name)
					return &DependencyError{
						Code:    "DEPENDENCY_CYCLE",
						Message: fmt.Sprintf("circular package dependency detected: %s", strings.Join(cycle, " -> ")),
						Details: map[string]any{"cycle": cycle},
					}
				}
				if !vr.Matches(rootVer) {
					return &DependencyError{
						Code:    "VERSION_CONFLICT",
						Message: fmt.Sprintf("dependency %q requires %s %s, incompatible with %s", pkgName, root.Name, dep.VersionRange, root.Version),
					}
				}
				continue
			}

			// Select the best satisfying version (prefer already-installed if it satisfies all accumulated constraints).
			chosen, err := selectBestVersion(depName, pkgName, dep.Optional, constraints[depName], installedByName, regByName)
			if err != nil {
				return err
			}
			if chosen == nil {
				continue // optional dependency absent
			}
			selected[depName] = chosen.step
			depsOf[depName] = chosen.deps
			if err := visit(depName, nextPath); err != nil {
				return err
			}
		}

		delete(visiting, pkgName)
		visited[pkgName] = true
		order = append(order, pkgName)
		return nil
	}

	if err := visit(root.Name, nil); err != nil {
		return nil, err
	}

	// Re-verify every selected version satisfies EVERY constraint accumulated across diamond branches.
	for depName, cList := range constraints {
		st, ok := selected[depName]
		if !ok {
			continue
		}
		sv, err := ParseSemVer(st.Version)
		if err != nil {
			continue
		}
		for _, c := range cList {
			if !c.vr.Matches(sv) {
				// Try re-selecting from registry matching ALL constraints together.
				rechosen, rerr := selectBestVersion(depName, c.from, false, cList, installedByName, regByName)
				if rerr != nil {
					return nil, rerr
				}
				selected[depName] = rechosen.step
			}
		}
	}

	steps := make([]InstallPlanStep, 0, len(order))
	for _, name := range order {
		if st, ok := selected[name]; ok {
			steps = append(steps, st)
		}
	}
	return steps, nil
}

type chosenDep struct {
	step InstallPlanStep
	deps []PackageDependency
}

func selectBestVersion(
	depName, requiredBy string,
	optional bool,
	cList []struct {
		from string
		vr   VersionRange
	},
	installedByName map[string]InstalledSummary,
	regByName map[string][]ReleaseSummary,
) (*chosenDep, error) {
	matchesAll := func(v SemVer) bool {
		for _, c := range cList {
			if !c.vr.Matches(v) {
				return false
			}
		}
		return true
	}

	// 1. Check currently installed ACTIVE package first.
	if cur, ok := installedByName[depName]; ok {
		if cv, err := ParseSemVer(cur.PackageVersion); err == nil && matchesAll(cv) {
			return &chosenDep{
				step: InstallPlanStep{
					PackageName:    depName,
					Version:        cur.PackageVersion,
					Action:         "SATISFIED",
					CurrentVersion: cur.PackageVersion,
					RequiredBy:     requiredBy,
					Source:         "INSTALLED",
				},
				deps: cur.Dependencies,
			}, nil
		}
	}

	// 2. Search highest matching non-yanked release in tenant registry.
	releases := regByName[depName]
	for _, rel := range releases {
		rv, err := ParseSemVer(rel.Version)
		if err != nil {
			continue
		}
		if matchesAll(rv) {
			act := "INSTALL"
			curVer := ""
			if cur, ok := installedByName[depName]; ok {
				act = "UPGRADE"
				curVer = cur.PackageVersion
			}
			return &chosenDep{
				step: InstallPlanStep{
					PackageName:    depName,
					Version:        rel.Version,
					Action:         act,
					CurrentVersion: curVer,
					RequiredBy:     requiredBy,
					Source:         "REGISTRY",
				},
				deps: rel.Dependencies,
			}, nil
		}
	}

	if optional {
		return nil, nil
	}

	var reqStrs []string
	for _, c := range cList {
		reqStrs = append(reqStrs, fmt.Sprintf("%s requires %s", c.from, c.vr.Raw))
	}
	if len(releases) == 0 && installedByName[depName].PackageName == "" {
		return nil, &DependencyError{
			Code:    "MISSING_DEPENDENCY",
			Message: fmt.Sprintf("missing required package dependency %q (%s)", depName, strings.Join(reqStrs, ", ")),
			Details: map[string]any{"package": depName, "constraints": reqStrs},
		}
	}
	return nil, &DependencyError{
		Code:    "VERSION_CONFLICT",
		Message: fmt.Sprintf("no release of %q satisfies all constraints (%s)", depName, strings.Join(reqStrs, "; ")),
		Details: map[string]any{"package": depName, "constraints": reqStrs},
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
