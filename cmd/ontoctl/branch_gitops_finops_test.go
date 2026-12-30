package main

import (
	"encoding/json"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/acme/ontology/internal/oms"
	"github.com/acme/ontology/internal/pkgbundle"
)

func TestBranchGitOpsPullDiffLockAndHeadConflict(t *testing.T) {
	remoteHead := int64(3)
	remoteFiles := []sourceFile{
		{
			Path: "ontology.yaml",
			Content: `ontology:
  apiName: mro
  displayName: MRO Demo
`,
		},
		{
			Path: "objects.yaml",
			Content: `objectTypes:
  - apiName: WorkOrder
    displayName: Work Order
    primaryKey: id
    titleProperty: title
    properties:
      id:
        type: string
        required: true
      title:
        type: string
        required: true
`,
		},
	}

	var publishAttempt int
	srv, f := newFakeBranchOMS(t, map[string]func() (int, any){
		"GET " + branchBase + "/feat-gitops/files": func() (int, any) {
			return http.StatusOK, map[string]any{
				"ontology":    "mro",
				"branch":      "feat-gitops",
				"status":      "OPEN",
				"baseVersion": 2,
				"headVersion": remoteHead,
				"files":       remoteFiles,
			}
		},
		"POST " + branchBase + "/feat-gitops/versions": func() (int, any) {
			publishAttempt++
			if publishAttempt == 1 {
				remoteHead = 4
				return http.StatusCreated, map[string]any{"version": 4, "status": "ACTIVE"}
			}
			return http.StatusConflict, map[string]any{
				"errorCode": "BRANCH_HEAD_CONFLICT",
				"message":   "branch feat-gitops head version is v5, expected v4",
			}
		},
	})

	dir := filepath.Join(t.TempDir(), "mro-workspace")

	// 1. Pull branch -> writes YAML files + .onto-branch-lock.json.
	out, err := run("branch", "pull", "feat-gitops", dir, "--oms", srv.URL, "--ontology", "mro")
	if err != nil || !strings.Contains(out, "pulled branch feat-gitops (head v3") {
		t.Fatalf("branch pull failed: %v\n%s", err, out)
	}
	lock, err := readBranchLock(dir)
	if err != nil || lock == nil || lock.HeadVersion != 3 || lock.Branch != "feat-gitops" || len(lock.FileHashes) != 2 {
		t.Fatalf("unexpected .onto-branch-lock.json: %+v err=%v", lock, err)
	}

	// 2. Local edit -> branch pull WITHOUT --force MUST refuse (dirty guard).
	objPath := filepath.Join(dir, "objects.yaml")
	edited := remoteFiles[1].Content + "      priority:\n        type: string\n"
	if err := os.WriteFile(objPath, []byte(edited), 0o644); err != nil {
		t.Fatal(err)
	}
	outDirty, errDirty := run("branch", "pull", "feat-gitops", dir, "--oms", srv.URL, "--ontology", "mro")
	if errDirty == nil || !strings.Contains(outDirty, "pull refused") {
		t.Fatalf("expected dirty pull refusal, err=%v out=%s", errDirty, outDirty)
	}

	// 3. `ontoctl branch diff` reports MODIFIED objects.yaml.
	diffOut, err := run("branch", "diff", "feat-gitops", dir, "--oms", srv.URL, "--ontology", "mro", "--format", "json")
	if err != nil {
		t.Fatalf("branch diff failed: %v\n%s", err, diffOut)
	}
	var parsedDiff struct {
		HasDiff bool                  `json:"hasDiff"`
		Files   []localBranchFileDiff `json:"files"`
	}
	if err := json.Unmarshal([]byte(diffOut), &parsedDiff); err != nil || !parsedDiff.HasDiff || len(parsedDiff.Files) != 1 || parsedDiff.Files[0].Status != "MODIFIED" {
		t.Fatalf("unexpected branch diff json: %s (err=%v)", diffOut, err)
	}

	// 4. `ontoctl branch publish` auto-sends expectedHeadVersion=3 from lock and bumps lock to v4.
	pubOut, err := run("branch", "publish", "feat-gitops", dir, "--oms", srv.URL, "--ontology", "mro")
	if err != nil || !strings.Contains(pubOut, "published branch feat-gitops version 4") {
		t.Fatalf("branch publish failed: %v\n%s", err, pubOut)
	}
	lastCall := f.calls[len(f.calls)-1]
	if gotExp, _ := lastCall.body["expectedHeadVersion"].(float64); int64(gotExp) != 3 {
		t.Fatalf("expected auto expectedHeadVersion=3, got %#v", lastCall.body["expectedHeadVersion"])
	}
	lock2, _ := readBranchLock(dir)
	if lock2 == nil || lock2.HeadVersion != 4 {
		t.Fatalf("expected lock updated to v4, got %+v", lock2)
	}

	// 5. Second publish encounters 409 BRANCH_HEAD_CONFLICT -> fails cleanly.
	confOut, confErr := run("branch", "publish", "feat-gitops", dir, "--oms", srv.URL, "--ontology", "mro")
	if confErr == nil || !strings.Contains(confOut, "BRANCH_HEAD_CONFLICT") {
		t.Fatalf("expected BRANCH_HEAD_CONFLICT failure, err=%v out=%s", confErr, confOut)
	}
}

func TestFinOpsSummaryAndPackagePreflightCLI(t *testing.T) {
	pkgBytes, _, err := pkgbundle.BuildArchive(pkgbundle.BuildOptions{Name: "demo-pkg", Version: "1.2.0"}, []pkgbundle.FileEntry{
		{Path: "ontology.yaml", Content: "apiVersion: ontology/v1\nkind: Ontology\napiName: demo\ndisplayName: Demo\n"},
	})
	if err != nil {
		t.Fatal(err)
	}
	pkgFile := filepath.Join(t.TempDir(), "demo.ontopkg.tar.gz")
	if err := os.WriteFile(pkgFile, pkgBytes, 0o644); err != nil {
		t.Fatal(err)
	}

	srv, _ := newFakeBranchOMS(t, map[string]func() (int, any){
		"GET /api/v1/finops/summary": reply(http.StatusOK, oms.FinOpsSummaryResponse{
			OrgID:      "default",
			WindowDays: 30,
			Since:      "2026-12-01",
			Totals: oms.FinOpsTotals{
				APICalls:        420,
				APIReads:        400,
				APIWrites:       20,
				ActiveConsumers: 1,
				AIRequests:      12,
				AITotalTokens:   8400,
				AICostCNY:       1.2345,
				StorageBytes:    2048,
			},
			ByOntology: []oms.FinOpsOntologySummary{{Ontology: "mro", APICalls: 420, AITotalTokens: 8400, AICostCNY: 1.2345, StorageBytes: 2048}},
			ByConsumer: []oms.FinOpsConsumerSummary{{ConsumerID: "osdk-web", TotalCalls: 420, ReadCount: 400, WriteCount: 20, SharePercent: 100, Ontologies: []string{"mro"}}},
		}),
		"POST /api/v1/packages/preflight-diff": reply(http.StatusOK, oms.PackagePreflightResult{
			TargetOntology:       "demo",
			TargetExists:         true,
			ExistingVersion:      2,
			ChecksumVerified:     true,
			Signature:            pkgbundle.SignatureVerification{Status: "UNSIGNED", Allowed: true},
			Manifest:             pkgbundle.PackageManifest{Name: "demo-pkg", Version: "1.2.0"},
			SDKCompatible:        true,
			FederationCompatible: true,
			ReadyToInstall:       true,
		}),
	})

	finOut, err := run("finops", "summary", "--oms", srv.URL, "--window-days", "30")
	if err != nil || !strings.Contains(finOut, "FinOps Summary") || !strings.Contains(finOut, "osdk-web") {
		t.Fatalf("ontoctl finops summary failed: %v\n%s", err, finOut)
	}

	preOut, err := run("package", "preflight", pkgFile, "--oms", srv.URL, "--target-ontology", "demo")
	if err != nil || !strings.Contains(preOut, "Promotion Preflight [READY]") {
		t.Fatalf("ontoctl package preflight failed: %v\n%s", err, preOut)
	}
}
