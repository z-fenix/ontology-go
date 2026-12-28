import { fireEvent, render, screen, waitFor } from "@testing-library/react";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import * as api from "./api";
import { EntityResolutionDrawer } from "./components/EntityResolutionDrawer";
import { ToastProvider } from "./design-system";
import i18n from "./i18n";
import type { ObjectType, ObjectView } from "./types";

const supplier: ObjectType = {
  apiName: "Supplier",
  displayName: "供应商",
  primaryKey: "id",
  titleProperty: "legalName",
  entityResolution: {
    enabled: true,
    threshold: 0.78,
    blockingKeys: [
      { kind: "EXACT", property: "countryCode" },
      { kind: "TRIGRAM", property: "legalName", minSimilarity: 0.4 },
    ],
    matchFields: [
      { property: "legalName", matcher: "jaro_winkler", weight: 0.6 },
      { property: "taxId", matcher: "exact", weight: 0.4 },
    ],
    survivorship: {
      defaultStrategy: "MOST_RECENT_EDIT",
      sourcePriority: ["erp_master", "crm_sync"],
      properties: {
        creditLimit: { strategy: "SOURCE_PRIORITY" },
        bankAccount: { strategy: "NON_NULL" },
      },
    },
  },
  properties: {
    id: { apiName: "id", type: { base: "string" }, required: true },
    countryCode: { apiName: "countryCode", type: { base: "string" }, required: true },
    legalName: { apiName: "legalName", type: { base: "string" }, required: true },
    taxId: { apiName: "taxId", type: { base: "string" } },
    creditLimit: { apiName: "creditLimit", type: { base: "double" } },
    bankAccount: { apiName: "bankAccount", type: { base: "string" }, cipher: { channel: "piiVault" } },
    auditNote: { apiName: "auditNote", type: { base: "string" } },
  },
  propertyOrder: ["id", "countryCode", "legalName", "taxId", "creditLimit", "bankAccount", "auditNote"],
};

const session: api.SessionConfig = {
  ontology: "supply_chain",
  actor: "alice",
  groups: "sys_admin",
  token: "",
  scenarioId: "",
  branch: "main",
};

const leftObj: ObjectView = {
  type: "Supplier",
  pk: "SUP-1",
  rid: "rid-1",
  version: 2,
  __redacted: ["auditNote"],
  __cipherFields: { bankAccount: { channel: "piiVault", masked: true, canDecrypt: false } },
  properties: {
    id: "SUP-1",
    countryCode: "CN",
    legalName: "Acme Precision Co.",
    taxId: "TX-8801",
    creditLimit: 50000,
    bankAccount: "••••6789",
    auditNote: null,
  },
};

const rightObj: ObjectView = {
  type: "Supplier",
  pk: "SUP-2",
  rid: "rid-2",
  version: 1,
  __redacted: ["auditNote"],
  __cipherFields: { bankAccount: { channel: "piiVault", masked: true, canDecrypt: false } },
  properties: {
    id: "SUP-2",
    countryCode: "CN",
    legalName: "Acme Precision Corp",
    taxId: "TX-8801",
    creditLimit: 120000,
    bankAccount: "••••4321",
    auditNote: null,
  },
};

describe("EntityResolutionDrawer Triage Queue & Survivorship Preview", () => {
  beforeEach(async () => {
    vi.restoreAllMocks();
    await i18n.changeLanguage("en-US");
  });
  afterEach(() => vi.restoreAllMocks());

  it("runs blocking scan, previews survivorship with cipher & redacted fields, dismisses, and merges", async () => {
    vi.spyOn(api, "findDuplicateObjects").mockResolvedValue({
      objectType: "Supplier",
      ontologyVersion: 3,
      threshold: 0.78,
      scannedObjects: 2,
      candidates: [],
    });
    const scanSpy = vi.spyOn(api, "scanDuplicateCandidates").mockResolvedValue({
      objectType: "Supplier",
      ontologyVersion: 3,
      threshold: 0.78,
      scannedObjects: 100000,
      candidatePairsEvaluated: 42,
      matchedPairs: 1,
      newlyCreated: 1,
      updatedPending: 0,
      reactivated: 0,
      suppressedDismissed: 3,
      skippedMerged: 0,
      prunedStale: 0,
    });
    vi.spyOn(api, "listDuplicateCandidates").mockResolvedValue({
      objectType: "Supplier",
      ontologyVersion: 3,
      status: "PENDING_REVIEW",
      candidates: [
        {
          left: leftObj,
          right: rightObj,
          score: 0.94,
          fieldScores: [{ property: "legalName", matcher: "jaro_winkler", weight: 0.6, score: 0.9 }],
          status: "PENDING_REVIEW",
          pairFingerprint: "abcdef1234567890",
          scannedAt: "2026-12-28T06:00:00Z",
          updatedAt: "2026-12-28T06:00:00Z",
        },
      ],
    });
    const previewSpy = vi.spyOn(api, "previewEntityMerge").mockResolvedValue({
      objectType: "Supplier",
      ontologyVersion: 3,
      target: leftObj,
      sources: [rightObj],
      fields: [
        {
          property: "creditLimit",
          strategy: "SOURCE_PRIORITY",
          winnerPk: "SUP-2",
          sourceId: "erp_master",
          resolvedValue: 120000,
          explanation: "highest priority source erp_master on SUP-2",
        },
        {
          property: "bankAccount",
          strategy: "NON_NULL",
          winnerPk: "SUP-1",
          resolvedValue: "••••6789",
          cipher: true,
          explanation: "opaque cipher non-null value selected from SUP-1 without decryption",
        },
        {
          property: "auditNote",
          strategy: "REDACTED_TARGET_RETENTION",
          winnerPk: "SUP-1",
          resolvedValue: null,
          redacted: true,
          explanation: "redacted property retains target SUP-1 value",
        },
      ],
    });
    const dismissSpy = vi.spyOn(api, "dismissDuplicateCandidate").mockResolvedValue({
      objectType: "Supplier",
      ontologyVersion: 3,
      leftPk: "SUP-1",
      rightPk: "SUP-2",
      status: "DISMISSED",
      pairFingerprint: "abcdef1234567890",
      decidedBy: "alice",
      decisionReason: "separate legal subsidiaries",
    });
    const mergeSpy = vi.spyOn(api, "mergeObjects").mockResolvedValue({
      id: "mrg_triage_1",
      orgId: "default",
      ontology: "supply_chain",
      objectType: "Supplier",
      targetPk: "SUP-1",
      sourcePks: ["SUP-2"],
      status: "ACTIVE",
      targetAfterVersion: 3,
      actor: "alice",
      reason: "Consolidate verified duplicate supplier",
      mergedAt: "2026-12-28T06:05:00Z",
    });
    vi.spyOn(api, "listEntityMerges").mockResolvedValue([]);

    render(
      <ToastProvider>
        <EntityResolutionDrawer open onClose={() => {}} session={session} objectType={supplier} onChanged={() => {}} />
      </ToastProvider>,
    );

    fireEvent.click(screen.getByTestId("entity-resolution-tab-triage"));
    await waitFor(() => expect(screen.getByTestId("mdm-triage-candidate-0")).toBeTruthy());
    await waitFor(() => expect(previewSpy).toHaveBeenCalledTimes(1));

    const previewCard = screen.getByTestId("mdm-preview-merge-card");
    expect(previewCard.textContent).toContain("SOURCE_PRIORITY");
    expect(previewCard.textContent).toContain("Opaque Cipher");
    expect(previewCard.textContent).toContain("••••6789");
    expect(previewCard.textContent).toContain("REDACTED_TARGET_RETENTION");

    fireEvent.click(screen.getByTestId("mdm-triage-scan-btn"));
    await waitFor(() => expect(scanSpy).toHaveBeenCalledTimes(1));
    expect(screen.getByTestId("mdm-triage-scan-summary").textContent).toContain("100000");

    fireEvent.change(screen.getByTestId("mdm-dismiss-reason-input"), {
      target: { value: "separate legal subsidiaries" },
    });
    fireEvent.click(screen.getByTestId("mdm-dismiss-btn"));
    await waitFor(() => expect(dismissSpy).toHaveBeenCalledTimes(1));

    fireEvent.change(screen.getByTestId("mdm-triage-merge-reason-input"), {
      target: { value: "Consolidate verified duplicate supplier" },
    });
    fireEvent.click(screen.getByTestId("mdm-apply-preview-merge-btn"));
    await waitFor(() => expect(mergeSpy).toHaveBeenCalledTimes(1));
    expect(mergeSpy.mock.calls[0][2]).toEqual({
      targetPk: "SUP-1",
      sourcePks: ["SUP-2"],
      reason: "Consolidate verified duplicate supplier",
    });
  });
});
