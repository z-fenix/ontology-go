import { fireEvent, screen } from "@testing-library/react";
import { describe, expect, it } from "vitest";
import { ComplianceGovernanceView } from "./modules/ComplianceGovernanceView";
import { startBackend } from "./testing/backend";
import { ontology, renderPage, session } from "./testing/fixtures";

describe("compliance governance read audit and physical erasure tabs", () => {
  it("renders 4-ledger integrity, read audit rows, and executes object erasure with receipt", async () => {
    let erasedPath = "";
    startBackend({
      "GET /oms/api/v1/compass/projects": () => ({ projects: [] }),
      "GET /iam/api/v1/iam/compliance/checkpoints/policies": () => ({ policies: [] }),
      "GET /iam/api/v1/iam/compliance/checkpoints/events": () => ({ events: [], chainVerified: true }),
      "GET /iam/api/v1/iam/compliance/jit": () => ({ elevations: [] }),
      "GET /iam/api/v1/iam/compliance/read-audits": () => ({
        chainVerified: true,
        events: [
          {
            id: "rlog_1",
            orgId: "default",
            ontology: "fleet",
            channel: "graphql",
            operation: "GET",
            actor: "alice",
            actorRoles: ["sys_admin"],
            objectType: "WorkOrder",
            objectPk: "WO-77",
            sensitivity: "RESTRICTED",
            markings: ["COMPARTMENT:AVIONICS"],
            returnedCount: 1,
            outcome: "ALLOWED",
            prevHash: "",
            entryHash: "abcdef1234567890abcdef1234567890",
            recordedAt: "2026-12-21T08:00:00Z",
          },
        ],
      }),
      "GET /iam/api/v1/iam/compliance/integrity": () => ({
        orgId: "default",
        verifiedAt: "2026-12-21T08:05:00Z",
        allChainsValid: true,
        retentionDays: 180,
        readAuditMode: "sensitive",
        minRetentionDays: 180,
        ledgers: [
          { table: "iam.audit_log", totalRows: 12, hashedRows: 12, chainVerified: true, latestHash: "1111222233334444" },
          { table: "oms.secret_audit", totalRows: 4, hashedRows: 4, chainVerified: true, latestHash: "5555666677778888" },
          { table: "iam.checkpoint_event", totalRows: 3, hashedRows: 3, chainVerified: true, latestHash: "9999aaaabbbbcccc" },
          { table: "audit.read_log", totalRows: 1, hashedRows: 1, chainVerified: true, latestHash: "abcdef1234567890" },
        ],
      }),
      "GET /iam/api/v1/iam/compliance/retention": () => ({
        orgId: "default",
        retentionDays: 180,
        readAuditMode: "sensitive",
        updatedBy: "system",
      }),
      "GET /iam/api/v1/iam/compliance/erasure/receipts": () => ({ receipts: [] }),
      "GET /action/api/v1/ontologies/fleet/erasure/tombstones": () => ({ tombstones: [] }),
      "POST /action/api/v1/ontologies/fleet/objects/WorkOrder/WO-77/erase": () => {
        erasedPath = "fleet/WorkOrder/WO-77";
        return {
          id: "ers_ui_test",
          orgId: "default",
          targetKind: "OBJECT",
          ontology: "fleet",
          objectType: "WorkOrder",
          targetId: "WO-77",
          actor: "alice",
          justification: "Compliance right-to-erasure test ticket #101",
          suppressResync: true,
          receiptSha256: "deadbeef1234567890deadbeef123456",
          recordedAt: "2026-12-21T08:10:00Z",
        };
      },
    });

    renderPage(<ComplianceGovernanceView session={session} ontology={ontology} />);

    // Open Read Audit & Retention tab
    const readTabBtn = await screen.findByText(/Read Audit & Retention|读操作审计与留存/);
    fireEvent.click(readTabBtn);
    expect(await screen.findByTestId("compliance-read-audit-tab")).toBeTruthy();
    expect(await screen.findByText("iam.audit_log")).toBeTruthy();
    expect(await screen.findByText("audit.read_log")).toBeTruthy();
    expect(await screen.findByText("fleet/WorkOrder/WO-77")).toBeTruthy();

    // Open Data Erasure & Key Health tab and trigger object erasure
    const erasureTabBtn = await screen.findByText(/Data Erasure & Key Health|数据擦除与密钥健康/);
    fireEvent.click(erasureTabBtn);
    expect(await screen.findByTestId("compliance-erasure-tab")).toBeTruthy();

    fireEvent.change(screen.getByTestId("input-erase-object-pk"), { target: { value: "WO-77" } });
    fireEvent.change(screen.getByTestId("input-erase-object-justification"), {
      target: { value: "Compliance right-to-erasure test ticket #101" },
    });
    fireEvent.click(screen.getByTestId("btn-execute-object-erasure"));

    await screen.findByText(/ers_ui_test/);
    expect(erasedPath).toBe("fleet/WorkOrder/WO-77");
  });
});
