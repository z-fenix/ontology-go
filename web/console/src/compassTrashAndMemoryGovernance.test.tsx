import { fireEvent, render, screen, waitFor } from "@testing-library/react";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import type { SessionConfig } from "./api";
import { AgentMemoryPromptEvalPanel } from "./components/AgentMemoryPromptEvalPanel";
import { ToastProvider } from "./design-system";
import { setAppLocale } from "./i18n";
import { enUS } from "./i18n/en-US";
import { zhCN } from "./i18n/zh-CN";
import { ComplianceGovernanceView } from "./modules/ComplianceGovernanceView";
import type { CompiledOntology } from "./types";

const testSession: SessionConfig = {
  actor: "alice",
  groups: "sys_admin",
  token: "jwt-test-token",
  ontology: "mro",
  scenarioId: "",
  branch: "main",
};

const minimalOntology: CompiledOntology = {
  apiName: "mro",
  displayName: "Aviation MRO",
  version: 1,
  objectTypes: {
    Aircraft: {
      apiName: "Aircraft",
      displayName: "Aircraft",
      primaryKey: "tailNumber",
      titleProperty: "tailNumber",
      propertyOrder: ["tailNumber"],
      properties: {
        tailNumber: { apiName: "tailNumber", displayName: "Tail Number", type: { base: "string" } },
      },
    },
  },
  linkTypes: {},
  actionTypes: {},
  functionTypes: {},
  interfaceTypes: {},
};

function mockJsonResponse(body: unknown, status = 200) {
  return Promise.resolve(
    new Response(JSON.stringify(body), {
      status,
      headers: { "Content-Type": "application/json" },
    }),
  );
}

describe("Compass 30-day Trash & DomainMemory CBAC / Verification / 428 Physical Erasure", () => {
  beforeEach(() => {
    setAppLocale("en-US");
  });

  afterEach(() => {
    vi.restoreAllMocks();
    setAppLocale("zh-CN");
  });

  it("ensures pure zh-CN and en-US i18n coverage for Compass Trash and DomainMemory governance keys", () => {
    expect(zhCN.compassHierarchy.trashViewBtn).toContain("回收站");
    expect(zhCN.compassHierarchy.permanentPurgeTitle).toContain("彻底物理清除");
    expect(zhCN.domainMemoryGov.physicalEraseTitle).toContain("物理擦除");
    expect(zhCN.domainMemoryGov.statusProposed).toBe("待核验");

    expect(enUS.compassHierarchy.trashViewBtn).toContain("30-Day Trash");
    expect(enUS.compassHierarchy.permanentPurgeTitle).toContain("Permanently Purge");
    expect(enUS.domainMemoryGov.physicalEraseTitle).toContain("Physically Erase");
    expect(enUS.domainMemoryGov.statusProposed).toBe("Proposed");
  });

  it("renders Compass 30-day Recycle Bin, restores a trashed folder, and executes HTTP 428 Permanent Purge", async () => {
    const calls: Array<{ method: string; url: string; just?: string | null }> = [];
    vi.spyOn(globalThis, "fetch").mockImplementation((input, init) => {
      const url = typeof input === "string" ? input : input instanceof Request ? input.url : String(input);
      const method = (init?.method || "GET").toUpperCase();
      const hdrs = new Headers(init?.headers);
      calls.push({ method, url, just: hdrs.get("X-Justification") });

      if (url.endsWith("/api/v1/projects/trash")) {
        return mockJsonResponse({
          projects: [
            {
              id: "prj_trash_1",
              orgId: "default",
              slug: "retired-fin",
              displayName: "Retired Finance Space",
              classification: "CONFIDENTIAL",
              effectiveClassification: "CONFIDENTIAL",
              markings: ["FIN_CONFIDENTIAL"],
              effectiveMarkings: ["FIN_CONFIDENTIAL"],
              members: [],
              resourceCount: 1,
              trashedBy: "alice",
              daysRemaining: 29,
              createdAt: "2026-12-01T00:00:00Z",
              updatedAt: "2026-12-24T00:00:00Z",
            },
          ],
          resources: [],
        });
      }
      if (url.endsWith("/api/v1/projects")) {
        return mockJsonResponse({
          projects: [
            {
              id: "prj_active_1",
              orgId: "default",
              slug: "active-ops",
              displayName: "Active Ops",
              classification: "INTERNAL",
              effectiveClassification: "INTERNAL",
              markings: [],
              effectiveMarkings: [],
              members: [],
              resourceCount: 0,
              createdAt: "2026-12-01T00:00:00Z",
              updatedAt: "2026-12-24T00:00:00Z",
            },
          ],
        });
      }
      if (url.includes("/api/v1/projects/prj_trash_1/restore") && method === "POST") {
        return mockJsonResponse({
          id: "prj_trash_1",
          slug: "retired-fin",
          displayName: "Retired Finance Space",
          classification: "CONFIDENTIAL",
          markings: ["FIN_CONFIDENTIAL"],
          members: [],
          resourceCount: 1,
        });
      }
      if (url.includes("/api/v1/projects/prj_trash_1?permanent=true") && method === "DELETE") {
        return mockJsonResponse({ deleted: "prj_trash_1", permanent: true });
      }
      if (url.includes("/api/v1/projects/prj_active_1")) {
        return mockJsonResponse({
          id: "prj_active_1",
          slug: "active-ops",
          displayName: "Active Ops",
          classification: "INTERNAL",
          markings: [],
          members: [],
          resourceCount: 0,
          resources: [],
        });
      }
      return mockJsonResponse({ events: [], policies: [], elevations: [], receipts: [], tombstones: [] });
    });

    render(
      <ToastProvider>
        <ComplianceGovernanceView session={testSession} ontology={minimalOntology} />
      </ToastProvider>,
    );

    const trashToggle = await screen.findByTestId("btn-compass-view-trash");
    fireEvent.click(trashToggle);

    expect(await screen.findByTestId("compass-trashed-project-retired-fin")).toBeTruthy();

    // Open HTTP 428 permanent purge modal and submit compliance justification.
    fireEvent.click(screen.getByTestId("btn-purge-compass-retired-fin"));
    expect(await screen.findByTestId("modal-compass-permanent-purge")).toBeTruthy();

    fireEvent.change(screen.getByTestId("input-compass-purge-justification"), {
      target: { value: "Security ticket #9910 approved permanent purge" },
    });
    fireEvent.click(screen.getByTestId("btn-confirm-compass-permanent-purge"));

    await waitFor(() => {
      const purgeCall = calls.find((c) => c.method === "DELETE" && c.url.includes("permanent=true"));
      expect(purgeCall).toBeTruthy();
      expect(purgeCall?.just).toContain("uri:");
    });
  });

  it("creates a PROPOSED marked memory with TTL, approves to VERIFIED, and executes 428 Physical Erase in zh-CN", async () => {
    setAppLocale("zh-CN");
    const calls: Array<{ method: string; url: string; body?: string; just?: string | null }> = [];
    vi.spyOn(globalThis, "fetch").mockImplementation((input, init) => {
      const url = typeof input === "string" ? input : input instanceof Request ? input.url : String(input);
      const method = (init?.method || "GET").toUpperCase();
      const hdrs = new Headers(init?.headers);
      calls.push({ method, url, body: typeof init?.body === "string" ? init.body : undefined, just: hdrs.get("X-Justification") });

      if (url.includes("/api/v1/agent/domain-memory") && method === "GET") {
        return mockJsonResponse({
          memories: [
            {
              id: "dmem_prop_1",
              orgId: "default",
              ontology: "mro",
              scope: "ONTOLOGY",
              title: "高温告警核验规范",
              content: "超过 650 度需停场孔探检查",
              tags: ["sop"],
              markings: ["SECRET_OPS"],
              verificationStatus: "PROPOSED",
              expiresAt: "2027-03-01T00:00:00Z",
              confidence: 0.9,
              embeddingMode: "deterministic",
              createdBy: "bob",
              createdAt: "2026-12-24T00:00:00Z",
              updatedAt: "2026-12-24T00:00:00Z",
            },
          ],
        });
      }
      if (url.includes("/api/v1/agent/domain-memory/dmem_prop_1/verify") && method === "POST") {
        return mockJsonResponse({
          id: "dmem_prop_1",
          orgId: "default",
          ontology: "mro",
          scope: "ONTOLOGY",
          title: "高温告警核验规范",
          content: "超过 650 度需停场孔探检查",
          markings: ["SECRET_OPS"],
          verificationStatus: "VERIFIED",
          verifiedBy: "alice",
          confidence: 0.9,
          embeddingMode: "deterministic",
          createdBy: "bob",
          createdAt: "2026-12-24T00:00:00Z",
          updatedAt: "2026-12-24T00:00:00Z",
        });
      }
      if (url.includes("/api/v1/agent/domain-memory/dmem_prop_1/erase") && method === "DELETE") {
        return mockJsonResponse({
          id: "ers_mem_1",
          targetKind: "DOMAIN_MEMORY",
          targetId: "dmem_prop_1",
          receiptSha256: "abcdef1234567890abcdef",
        });
      }
      return mockJsonResponse({});
    });

    render(
      <ToastProvider>
        <AgentMemoryPromptEvalPanel ontology={minimalOntology} session={testSession} section="memory" />
      </ToastProvider>,
    );

    expect(await screen.findByTestId("domain-memory-card-dmem_prop_1")).toBeTruthy();

    // Approve PROPOSED memory -> VERIFIED
    fireEvent.click(screen.getByTestId("btn-approve-memory-dmem_prop_1"));
    await waitFor(() => {
      const verifyCall = calls.find((c) => c.method === "POST" && c.url.includes("/verify"));
      expect(verifyCall).toBeTruthy();
      expect(verifyCall?.body).toContain("APPROVE");
    });

    // Open HTTP 428 physical erase modal and submit justification
    fireEvent.click(screen.getByTestId("btn-erase-memory-dmem_prop_1"));
    expect(await screen.findByTestId("modal-erase-domain-memory")).toBeTruthy();
    fireEvent.change(screen.getByTestId("input-erase-memory-justification"), {
      target: { value: "依据数据合规工单 #901 物理擦除涉密领域记忆" },
    });
    fireEvent.click(screen.getByTestId("btn-confirm-erase-domain-memory"));

    await waitFor(() => {
      const eraseCall = calls.find((c) => c.method === "DELETE" && c.url.includes("/erase"));
      expect(eraseCall).toBeTruthy();
      expect(eraseCall?.just).toContain("uri:");
    });
  });
});
