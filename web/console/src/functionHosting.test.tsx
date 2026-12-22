import { fireEvent, screen, waitFor } from "@testing-library/react";
import { describe, expect, it } from "vitest";
import { enUS } from "./i18n/en-US";
import { zhCN } from "./i18n/zh-CN";
import { FunctionHostingView } from "./modules/FunctionHostingView";
import { startBackend } from "./testing/backend";
import { ontology, renderPage, session } from "./testing/fixtures";
import type { FunctionPackage, FunctionRelease } from "./types";

function collectLeafEntries(obj: Record<string, unknown>, prefix = ""): Array<[string, string]> {
  const out: Array<[string, string]> = [];
  for (const [k, v] of Object.entries(obj)) {
    const path = prefix ? `${prefix}.${k}` : k;
    if (typeof v === "string") {
      out.push([path, v]);
    } else if (v && typeof v === "object") {
      out.push(...collectLeafEntries(v as Record<string, unknown>, path));
    }
  }
  return out;
}

describe("function hosting workbench & bilingual purity", () => {
  it("keeps zh-CN and en-US functionHosting/error dictionaries 100% symmetric with zero mixed-language leakage", () => {
    const zhFn = collectLeafEntries(zhCN.functionHosting as unknown as Record<string, unknown>);
    const enFn = collectLeafEntries(enUS.functionHosting as unknown as Record<string, unknown>);
    expect(zhFn.map(([k]) => k).sort()).toEqual(enFn.map(([k]) => k).sort());

    const zhErr = collectLeafEntries(zhCN.errors as unknown as Record<string, unknown>);
    const enErr = collectLeafEntries(enUS.errors as unknown as Record<string, unknown>);
    expect(zhErr.map(([k]) => k).sort()).toEqual(enErr.map(([k]) => k).sort());

    for (const [k, val] of [...enFn, ...enErr]) {
      expect(val, `en-US key ${k} leaks CJK`).not.toMatch(/[\u4e00-\u9fff]/);
    }

    for (const [k, val] of zhFn) {
      if (
        k.startsWith("status.") ||
        k.startsWith("driver.") ||
        k.startsWith("health.") ||
        k.startsWith("auditAction.")
      ) {
        expect(val, `zh-CN key ${k} should be localized Chinese`).toMatch(/[\u4e00-\u9fff]/);
      }
    }
  });

  it("renders hosted packages, views Docker container logs, deploys v3, updates canary rollout, and executes instant rollback", async () => {
    let deployedPayload: Record<string, unknown> | null = null;
    let rolloutPayload: Record<string, unknown> | null = null;
    let rollbackCalled = false;
    let promotedVersion = "";

    const releases: FunctionRelease[] = [
      {
        id: "rel_v2",
        orgId: "default",
        packageId: "pkg_go",
        ontology: "fleet",
        runtimeName: "go_ref",
        version: "v2",
        seq: 2,
        driver: "DOCKER",
        imageRef: "ontology-runtime-go:v2",
        imageDigest: "sha256:22222222222222222222222222222222",
        containerPort: 9100,
        replicas: 1,
        cpuMillicores: 250,
        memoryMb: 128,
        pidsLimit: 64,
        status: "CANARY",
        endpoints: ["http://172.22.0.12:9100"],
        containerIds: ["ctr_v2"],
        discoveredFunctions: [{ ref: "echoSummary", kind: "query" }],
        missingContractRefs: [],
        healthStatus: "HEALTHY",
        notes: "Canary optimization",
        createdBy: "alice",
        createdAt: "2026-12-22T05:10:00Z",
      },
      {
        id: "rel_v1",
        orgId: "default",
        packageId: "pkg_go",
        ontology: "fleet",
        runtimeName: "go_ref",
        version: "v1",
        seq: 1,
        driver: "DOCKER",
        imageRef: "ontology-runtime-go:v1",
        imageDigest: "sha256:11111111111111111111111111111111",
        containerPort: 9100,
        replicas: 1,
        cpuMillicores: 250,
        memoryMb: 128,
        pidsLimit: 64,
        status: "ACTIVE",
        endpoints: ["http://172.22.0.11:9100"],
        containerIds: ["ctr_v1"],
        discoveredFunctions: [{ ref: "echoSummary", kind: "query" }],
        missingContractRefs: [],
        healthStatus: "HEALTHY",
        notes: "Initial release",
        createdBy: "alice",
        createdAt: "2026-12-22T05:00:00Z",
      },
    ];

    const pkg: FunctionPackage = {
      id: "pkg_go",
      orgId: "default",
      ontology: "fleet",
      runtimeName: "go_ref",
      driver: "DOCKER",
      language: "go",
      description: "Go reference runtime",
      runtimeTokenHint: "••••a1b2",
      defaultTimeoutMs: 10000,
      defaultMaxConcurrency: 16,
      maxStandbyReleases: 2,
      autoRollbackEnabled: true,
      autoRollbackErrorRate: 0.2,
      autoRollbackMinSamples: 10,
      activeReleaseId: "rel_v1",
      canaryReleaseId: "rel_v2",
      canaryWeight: 20,
      rolloutRules: [{ id: "rule-1", kind: "GROUP", matchValue: "qa", targetVersion: "v2" }],
      createdBy: "alice",
      updatedBy: "alice",
      createdAt: "2026-12-22T05:00:00Z",
      updatedAt: "2026-12-22T05:10:00Z",
      activeRelease: releases[1],
      canaryRelease: releases[0],
      releaseCount: 2,
    };

    startBackend({
      "GET /oms/api/v1/ontologies/fleet/functions/packages": () => ({
        ontology: "fleet",
        availableDrivers: ["DOCKER", "EXTERNAL"],
        packages: [pkg],
      }),
      "GET /oms/api/v1/ontologies/fleet/functions/packages/go_ref": () => ({
        package: pkg,
        releases,
        audit: [
          {
            id: 1,
            orgId: "default",
            ontology: "fleet",
            runtimeName: "go_ref",
            action: "ROLLOUT_UPDATE",
            actor: "alice",
            fromVersion: "v1",
            toVersion: "v2",
            summary: "canary v2 weight=20% rules=1",
            createdAt: "2026-12-22T05:11:00Z",
          },
        ],
        availableDrivers: ["DOCKER", "EXTERNAL"],
      }),
      "GET /oms/api/v1/ontologies/fleet/functions/packages/go_ref/releases/v1/logs": () => ({
        ontology: "fleet",
        runtimeName: "go_ref",
        version: "v1",
        tail: 200,
        logs: "2026/12/22 05:00:01 go-function-runtime listening on :9100 version=v1",
      }),
      "POST /oms/api/v1/ontologies/fleet/functions/packages/go_ref/releases": (req) => {
        deployedPayload = req.body as Record<string, unknown>;
        const newRel = {
          ...releases[0],
          id: "rel_v3",
          version: "v3",
          seq: 3,
          status: "READY",
          imageRef: String(deployedPayload.imageRef || "ontology-runtime-go:v3"),
        };
        releases.unshift(newRel);
        pkg.releaseCount = releases.length;
        return newRel;
      },
      "PUT /oms/api/v1/ontologies/fleet/functions/packages/go_ref/rollout": (req) => {
        rolloutPayload = req.body as Record<string, unknown>;
        pkg.canaryWeight = Number(rolloutPayload.canaryWeight ?? 0);
        return pkg;
      },
      "POST /oms/api/v1/ontologies/fleet/functions/packages/go_ref/rollback": () => {
        rollbackCalled = true;
        pkg.canaryReleaseId = "";
        pkg.canaryWeight = 0;
        pkg.canaryRelease = undefined;
        return pkg;
      },
      "POST /oms/api/v1/ontologies/fleet/functions/packages/go_ref/promote": (req) => {
        const body = req.body as { version: string };
        promotedVersion = body.version;
        return releases[0];
      },
    });

    renderPage(<FunctionHostingView ontology={ontology} session={session} />);

    expect(await screen.findByTestId("function-hosting-view")).toBeTruthy();
    expect(await screen.findByTestId("fn-driver-badge-DOCKER")).toBeTruthy();
    expect(await screen.findByTestId("fn-release-row-v1")).toBeTruthy();
    expect(screen.getByTestId("fn-release-row-v2")).toBeTruthy();

    // 1. Open container logs drawer for v1
    fireEvent.click(screen.getByTestId("fn-logs-btn-v1"));
    await waitFor(() => {
      expect(screen.getByTestId("fn-logs-pre").textContent).toContain("go-function-runtime listening on :9100");
    });

    // 2. Deploy new immutable release v3
    fireEvent.click(screen.getByTestId("fn-deploy-btn"));
    fireEvent.change(await screen.findByTestId("fn-deploy-version-input"), { target: { value: "v3" } });
    fireEvent.change(screen.getByTestId("fn-deploy-image-input"), { target: { value: "ontology-runtime-go:v3" } });
    fireEvent.click(screen.getByTestId("fn-deploy-submit-btn"));
    await waitFor(() => {
      expect(deployedPayload).toBeTruthy();
      expect(deployedPayload?.version).toBe("v3");
      expect(deployedPayload?.imageRef).toBe("ontology-runtime-go:v3");
    });

    // 3. Promote v2
    fireEvent.click(await screen.findByTestId("fn-promote-btn-v2"));
    await waitFor(() => {
      expect(promotedVersion).toBe("v2");
    });

    // 4. Switch to Canary & Targeted Rules tab, update weight & execute instant rollback
    fireEvent.click(screen.getByText(/灰度流量与定向规则|Canary & Targeted Rules/));
    const slider = await screen.findByTestId("fn-canary-weight-slider");
    fireEvent.change(slider, { target: { value: "35" } });
    fireEvent.click(screen.getByTestId("fn-apply-rollout-btn"));
    await waitFor(() => {
      expect(rolloutPayload?.canaryWeight).toBe(35);
    });

    fireEvent.change(screen.getByTestId("fn-rollback-reason-input"), { target: { value: "high latency" } });
    fireEvent.click(screen.getByTestId("fn-rollback-btn"));
    await waitFor(() => {
      expect(rollbackCalled).toBe(true);
    });
  });
});
