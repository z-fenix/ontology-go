package pkgbundle

import (
	"errors"
	"strings"
	"testing"

	"github.com/acme/ontology/internal/spec"
)

func TestSemVerParsingOrderingAndRanges(t *testing.T) {
	v100, err := ParseSemVer("1.0.0")
	if err != nil {
		t.Fatalf("ParseSemVer: %v", err)
	}
	v120, _ := ParseSemVer("1.2.0")
	v125, _ := ParseSemVer("1.2.5")
	v200, _ := ParseSemVer("2.0.0")
	v100Alpha, _ := ParseSemVer("1.0.0-alpha.1")

	if v100Alpha.Compare(v100) >= 0 {
		t.Fatalf("expected 1.0.0-alpha.1 < 1.0.0")
	}
	if v100.Compare(v120) >= 0 || v120.Compare(v200) >= 0 {
		t.Fatalf("unexpected SemVer ordering")
	}

	cases := []struct {
		expr string
		ver  SemVer
		want bool
	}{
		{"^1.0.0", v125, true},
		{"^1.0.0", v200, false},
		{"~1.2.0", v125, true},
		{"~1.2.0", v100, false},
		{">=1.0.0 <2.0.0", v120, true},
		{">=1.0.0 <2.0.0", v200, false},
		{"1.2.0", v120, true},
		{"1.2.0", v125, false},
		{"*", v200, true},
	}
	for _, tc := range cases {
		vr, err := ParseVersionRange(tc.expr)
		if err != nil {
			t.Fatalf("ParseVersionRange(%q): %v", tc.expr, err)
		}
		if got := vr.Matches(tc.ver); got != tc.want {
			t.Errorf("range %q matching %s = %v, want %v", tc.expr, tc.ver, got, tc.want)
		}
	}
}

func TestResolveInstallPlanTopologyConflictsCyclesAndOwnership(t *testing.T) {
	registry := []ReleaseSummary{
		{Name: "core-base", Version: "1.0.0"},
		{Name: "core-base", Version: "1.2.0"},
		{Name: "core-base", Version: "2.0.0", Yanked: true},
		{
			Name:    "mid-layer",
			Version: "1.0.0",
			Dependencies: []PackageDependency{
				{Name: "core-base", VersionRange: "^1.0.0"},
			},
		},
	}

	// 1. Happy path: app depends on mid-layer@^1.0.0 -> topological order is core-base@1.2.0 -> mid-layer@1.0.0 -> app@1.0.0.
	root := PackageManifest{
		Name:    "ops-app",
		Version: "1.0.0",
		Dependencies: []PackageDependency{
			{Name: "mid-layer", VersionRange: "^1.0.0"},
		},
	}
	steps, err := ResolveInstallPlan(root, nil, registry)
	if err != nil {
		t.Fatalf("ResolveInstallPlan happy path: %v", err)
	}
	if len(steps) != 3 || steps[0].PackageName != "core-base" || steps[0].Version != "1.2.0" || steps[1].PackageName != "mid-layer" || steps[2].PackageName != "ops-app" {
		t.Fatalf("unexpected topological plan: %+v", steps)
	}

	// 2. Already-installed dependency satisfies constraint (SATISFIED) without unnecessary upgrade.
	installed := []InstalledSummary{
		{PackageName: "core-base", PackageVersion: "1.0.0", TargetOntology: "ops"},
	}
	stepsSat, err := ResolveInstallPlan(root, installed, registry)
	if err != nil {
		t.Fatalf("ResolveInstallPlan satisfied: %v", err)
	}
	if stepsSat[0].Action != "SATISFIED" || stepsSat[0].Version != "1.0.0" {
		t.Fatalf("expected core-base@1.0.0 SATISFIED, got %+v", stepsSat[0])
	}

	// 3. Missing dependency -> MISSING_DEPENDENCY.
	_, err = ResolveInstallPlan(PackageManifest{
		Name:         "orphan-app",
		Version:      "1.0.0",
		Dependencies: []PackageDependency{{Name: "does-not-exist", VersionRange: "^1.0.0"}},
	}, nil, registry)
	var depErr *DependencyError
	if !errors.As(err, &depErr) || depErr.Code != "MISSING_DEPENDENCY" {
		t.Fatalf("expected MISSING_DEPENDENCY, got %v", err)
	}

	// 4. Version conflict -> VERSION_CONFLICT (note 2.0.0 is yanked!).
	_, err = ResolveInstallPlan(PackageManifest{
		Name:         "future-app",
		Version:      "1.0.0",
		Dependencies: []PackageDependency{{Name: "core-base", VersionRange: ">=2.0.0"}},
	}, nil, registry)
	if !errors.As(err, &depErr) || depErr.Code != "VERSION_CONFLICT" {
		t.Fatalf("expected VERSION_CONFLICT, got %v", err)
	}

	// 5. Circular dependency -> DEPENDENCY_CYCLE.
	cyclicReg := []ReleaseSummary{
		{Name: "pkg-b", Version: "1.0.0", Dependencies: []PackageDependency{{Name: "pkg-a", VersionRange: "^1.0.0"}}},
	}
	_, err = ResolveInstallPlan(PackageManifest{
		Name:         "pkg-a",
		Version:      "1.0.0",
		Dependencies: []PackageDependency{{Name: "pkg-b", VersionRange: "^1.0.0"}},
	}, nil, cyclicReg)
	if !errors.As(err, &depErr) || depErr.Code != "DEPENDENCY_CYCLE" {
		t.Fatalf("expected DEPENDENCY_CYCLE, got %v", err)
	}

	// 6. Cross-package asset ownership conflict detection.
	conflicts := CheckOwnershipConflicts("pkg-b", AssetOwnership{
		ObjectTypes: []string{"SharedAsset", "UniqueB"},
	}, []InstalledSummary{
		{PackageName: "pkg-a", PackageVersion: "1.0.0", OwnedAssets: AssetOwnership{ObjectTypes: []string{"SharedAsset"}}},
	})
	if len(conflicts) != 1 || conflicts[0].AssetName != "SharedAsset" {
		t.Fatalf("expected 1 ownership conflict on SharedAsset, got %+v", conflicts)
	}
	// Self-upgrade of pkg-a must NOT trigger ownership conflict with itself.
	selfConflicts := CheckOwnershipConflicts("pkg-a", AssetOwnership{
		ObjectTypes: []string{"SharedAsset"},
	}, []InstalledSummary{
		{PackageName: "pkg-a", PackageVersion: "1.0.0", OwnedAssets: AssetOwnership{ObjectTypes: []string{"SharedAsset"}}},
	})
	if len(selfConflicts) != 0 {
		t.Fatalf("self-upgrade must not conflict: %+v", selfConflicts)
	}

	// 7. PACKAGE_IN_USE guard when uninstalling or rolling back a depended-on package.
	active := []InstalledSummary{
		{PackageName: "core-base", PackageVersion: "1.2.0"},
		{PackageName: "ops-app", PackageVersion: "1.0.0", Dependencies: []PackageDependency{{Name: "core-base", VersionRange: "^1.2.0"}}},
	}
	if inUse := CheckDependentsBeforeChange("core-base", "", active); inUse == nil || inUse.Code != "PACKAGE_IN_USE" {
		t.Fatalf("expected PACKAGE_IN_USE on uninstall, got %v", inUse)
	}
	if inUse := CheckDependentsBeforeChange("core-base", "1.0.0", active); inUse == nil || inUse.Code != "PACKAGE_IN_USE" {
		t.Fatalf("expected PACKAGE_IN_USE on incompatible rollback to 1.0.0, got %v", inUse)
	}
	if okRollback := CheckDependentsBeforeChange("core-base", "1.2.1", active); okRollback != nil {
		t.Fatalf("compatible version 1.2.1 should pass: %v", okRollback)
	}

	// 8. FormatVersion 2 archive round-trip preserves dependencies and ownedAssets.
	ont := &spec.CompiledOntology{
		APIName:     "core_assets",
		ObjectTypes: map[string]*spec.ObjectType{"Asset": {APIName: "Asset"}},
	}
	raw, manifest, err := BuildArchive(BuildOptions{
		Name:         "core-assets",
		Version:      "1.0.0",
		Compiled:     ont,
		Dependencies: []PackageDependency{{Name: "shared-primitives", VersionRange: "^1.0.0"}},
	}, []FileEntry{{Path: "ontology.yaml", Content: "ontology:\n  apiName: core_assets\n"}})
	if err != nil {
		t.Fatalf("BuildArchive v2: %v", err)
	}
	if manifest.FormatVersion != FormatVersion || len(manifest.Dependencies) != 1 || len(manifest.OwnedAssets.ObjectTypes) != 1 {
		t.Fatalf("unexpected v2 manifest: %+v", manifest)
	}
	parsed, err := ReadAndVerifyArchive(raw)
	if err != nil || len(parsed.Manifest.Dependencies) != 1 || !strings.EqualFold(parsed.Manifest.ChecksumSHA256, manifest.ChecksumSHA256) {
		t.Fatalf("ReadAndVerifyArchive v2: parsed=%+v err=%v", parsed, err)
	}
}
