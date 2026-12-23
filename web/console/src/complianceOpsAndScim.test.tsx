import { fireEvent, render, screen, waitFor } from "@testing-library/react";
import { beforeEach, describe, expect, it, vi } from "vitest";
import { ToastProvider } from "./design-system";
import i18n, { setAppLocale } from "./i18n";
import { ScimDirectorySyncPanel } from "./components/ScimDirectorySyncPanel";
import { ComplianceGovernanceView } from "./modules/ComplianceGovernanceView";
import type { SessionConfig } from "./api";

const session: SessionConfig = {
  ontology: "mro",
  branch: "main",
  actor: "admin",
  groups: "sys_admin,platform_admin",
  scenarioId: "",
  token: "test-jwt",
};

function jsonRes(body: unknown, status = 200) {
  return new Response(JSON.stringify(body), {
    status,
    headers: { "Content-Type": "application/json" },
  });
}

describe("Audit Cold-Archive & SCIM 2.0 Console UI (Pure Bilingual zh-CN / en-US)", () => {
  beforeEach(async () => {
    vi.restoreAllMocks();
    setAppLocale("zh-CN");
    await i18n.changeLanguage("zh-CN");
  });

  it("renders Cold-Archive scheduling, runs cold backup, lists Parquet receipts, and presigns downloads in zh-CN & en-US", async () => {
    const fetchMock = vi.spyOn(globalThis, "fetch").mockImplementation(async (input, init) => {
      const url = typeof input === "string" ? input : input instanceof URL ? input.toString() : input.url;
      const method = (init?.method || "GET").toUpperCase();

      if (url.includes("/compliance/retention") && method === "GET") {
        return jsonRes({
          orgId: "default",
          retentionDays: 180,
          archiveS3Prefix: "audit-cold/prod",
          autoArchiveEnabled: true,
          archiveCron: "30 2 * * *",
          pruneAfterArchive: true,
          archiveStorageReady: true,
          readAuditMode: "sensitive",
          updatedBy: "admin",
        });
      }
      if (url.includes("/compliance/retention") && method === "PUT") {
        return jsonRes({
          orgId: "default",
          retentionDays: 365,
          archiveS3Prefix: "audit-cold/prod",
          autoArchiveEnabled: true,
          archiveCron: "0 3 * * *",
          pruneAfterArchive: true,
          archiveStorageReady: true,
          readAuditMode: "sensitive",
          updatedBy: "admin",
        });
      }
      if (url.includes("/compliance/archive/receipts") && url.includes("/download")) {
        return jsonRes({
          receiptId: "arc_001",
          kind: "parquet",
          filename: "default_iam_audit_log_2026-01-01.parquet",
          contentType: "application/vnd.apache.parquet",
          sha256: "deadbeef1234567890",
          downloadUrl: "http://127.0.0.1:9000/ontology-attachments/arc_001.parquet?sig=1",
          expiresAt: "2026-12-23T12:00:00Z",
        });
      }
      if (url.includes("/compliance/archive/receipts")) {
        return jsonRes({
          storageReady: true,
          receipts: [
            {
              id: "arc_001",
              orgId: "default",
              tableName: "iam.audit_log",
              archiveDate: "2026-01-01",
              rowCount: 120,
              byteSize: 24576,
              parquetKey: "audit-cold/prod/default/iam_audit_log/dt=2026-01-01/arc_001.parquet",
              manifestKey: "audit-cold/prod/default/iam_audit_log/dt=2026-01-01/arc_001.manifest.json",
              parquetSha256: "deadbeef1234567890abcdef",
              manifestSha256: "cafebabe1234",
              chainVerified: true,
              prunedRows: 0,
              status: "ARCHIVED",
              triggeredBy: "automate-scheduler",
              createdAt: "2026-01-02T02:30:00Z",
            },
          ],
        });
      }
      if (url.includes("/compliance/archive/run") && method === "POST") {
        return jsonRes({
          orgId: "default",
          dryRun: false,
          pruneRequested: false,
          retentionDays: 180,
          beforeDate: "2026-12-23",
          pruneCutoffDate: "2026-06-26",
          archiveS3Prefix: "audit-cold/prod",
          tables: [{ tableName: "iam.audit_log", pendingDates: [], prunableDates: [], archivedDays: 1, prunedDays: 0, archivedRows: 120, archivedBytes: 24576, prunedRows: 0 }],
          receipts: [],
          totalArchivedRows: 120,
          totalArchivedBytes: 24576,
          totalPrunedRows: 0,
          failures: 0,
        });
      }
      if (url.includes("/compliance/integrity")) {
        return jsonRes({
          orgId: "default",
          verifiedAt: "2026-12-23T00:00:00Z",
          allChainsValid: true,
          retentionDays: 180,
          readAuditMode: "sensitive",
          minRetentionDays: 180,
          ledgers: [],
        });
      }
      return jsonRes({ projects: [], policies: [], events: [], elevations: [], receipts: [], tombstones: [] });
    });

    const openSpy = vi.spyOn(window, "open").mockImplementation(() => null);

    const { unmount } = render(
      <ToastProvider>
        <ComplianceGovernanceView session={session} />
      </ToastProvider>,
    );

    // Switch to Read Audit & Retention tab in zh-CN
    const readTabBtn = await screen.findByText(/读操作审计与留存/);
    fireEvent.click(readTabBtn);

    expect(await screen.findByTestId("cold-archive-policy-box")).toBeTruthy();
    expect(await screen.findByText("对象存储已就绪")).toBeTruthy();
    expect(await screen.findByText("审计冷归档回执账本（Parquet + Manifest）")).toBeTruthy();
    expect(await screen.findByText("2026-01-01")).toBeTruthy();
    expect((await screen.findAllByText("已冷备")).length).toBeGreaterThanOrEqual(2);

    // Trigger Cold Backup Now (prune=false)
    fireEvent.click(screen.getByTestId("btn-archive-backup-now"));
    expect(await screen.findByTestId("archive-run-summary")).toBeTruthy();

    // Trigger Parquet download presign
    fireEvent.click(screen.getByTestId("btn-dl-parquet-arc_001"));
    await waitFor(() => {
      expect(openSpy).toHaveBeenCalledWith(
        "http://127.0.0.1:9000/ontology-attachments/arc_001.parquet?sig=1",
        "_blank",
        "noopener,noreferrer",
      );
    });
    expect(fetchMock).toHaveBeenCalled();
    unmount();

    // Verify pure en-US mode
    setAppLocale("en-US");
    await i18n.changeLanguage("en-US");
    render(
      <ToastProvider>
        <ComplianceGovernanceView session={session} />
      </ToastProvider>,
    );
    const readTabEn = await screen.findByText(/Read Audit & Retention/);
    fireEvent.click(readTabEn);
    expect(await screen.findByText("Object Storage Ready")).toBeTruthy();
    expect(await screen.findByText("Audit Cold-Archive Receipts Ledger (Parquet + Manifest)")).toBeTruthy();
    expect(screen.queryByText("对象存储已就绪")).toBeNull();
  });

  it("issues, reveals once, and revokes SCIM 2.0 bearer tokens cleanly in zh-CN & en-US", async () => {
    let tokens = [
      {
        id: "scim_old",
        orgId: "default",
        name: "Entra ID Sync",
        tokenPrefix: "onto_scim_1234abcd",
        description: "Production HR sync",
        status: "ACTIVE",
        createdBy: "admin",
        createdAt: "2026-12-20T08:00:00Z",
      },
    ];

    vi.spyOn(globalThis, "fetch").mockImplementation(async (input, init) => {
      const url = typeof input === "string" ? input : input instanceof URL ? input.toString() : input.url;
      const method = (init?.method || "GET").toUpperCase();
      if (url.includes("/scim/tokens") && method === "GET") {
        return jsonRes({ orgId: "default", endpoint: "http://127.0.0.1:8087/scim/v2", tokens });
      }
      if (url.includes("/scim/tokens") && method === "POST") {
        const created = {
          id: "scim_new",
          orgId: "default",
          name: "Okta Prod",
          tokenPrefix: "onto_scim_9999ffff",
          description: "Okta sync",
          status: "ACTIVE",
          createdBy: "admin",
          createdAt: "2026-12-23T09:00:00Z",
        };
        tokens = [created, ...tokens];
        return jsonRes(
          {
            token: created,
            secret: "onto_scim_9999ffff_supersecretvalue",
            endpoint: "http://127.0.0.1:8087/scim/v2",
          },
          201,
        );
      }
      if (url.includes("/scim/tokens/scim_old") && method === "DELETE") {
        tokens = tokens.map((tk) => (tk.id === "scim_old" ? { ...tk, status: "REVOKED" } : tk));
        return jsonRes({ status: "REVOKED", id: "scim_old" });
      }
      return jsonRes({});
    });

    const { unmount } = render(
      <ToastProvider>
        <ScimDirectorySyncPanel session={session} />
      </ToastProvider>,
    );

    expect(await screen.findByText("SCIM 2.0 企业目录同步（RFC 7643 / RFC 7644）")).toBeTruthy();
    expect(await screen.findByText("Entra ID Sync")).toBeTruthy();

    // Open modal & issue new SCIM token
    fireEvent.click(screen.getByTestId("btn-open-issue-scim"));
    fireEvent.change(screen.getByTestId("input-scim-token-name"), { target: { value: "Okta Prod" } });
    fireEvent.click(screen.getByTestId("btn-confirm-issue-scim"));

    expect(await screen.findByTestId("scim-secret-banner")).toBeTruthy();
    expect(screen.getByTestId("scim-issued-secret").textContent).toBe("onto_scim_9999ffff_supersecretvalue");

    // Revoke existing token
    fireEvent.click(screen.getByTestId("btn-revoke-scim-scim_old"));
    expect(await screen.findByText("已吊销")).toBeTruthy();
    unmount();

    // Pure en-US verification
    setAppLocale("en-US");
    await i18n.changeLanguage("en-US");
    render(
      <ToastProvider>
        <ScimDirectorySyncPanel session={session} />
      </ToastProvider>,
    );
    expect(await screen.findByText("SCIM 2.0 Directory Synchronization (RFC 7643 / RFC 7644)")).toBeTruthy();
    expect(await screen.findByText("Issue SCIM Token")).toBeTruthy();
    expect(screen.queryByText("签发 SCIM 令牌")).toBeNull();
  });
});
