import { cleanup, fireEvent, render, screen, waitFor } from "@testing-library/react";
import { I18nextProvider } from "react-i18next";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { AuditSiemPanel } from "./components/AuditSiemPanel";
import { CryptoBaselineCard } from "./components/CryptoBaselineCard";
import { ToastProvider } from "./design-system";
import i18n, { setAppLocale } from "./i18n";
import type { AuditSIEMSink, CryptoProfileBaseline } from "./types";

const listAuditSIEMSinksMock = vi.fn();
const createAuditSIEMSinkMock = vi.fn();
const testAuditSIEMSinkMock = vi.fn();
const deleteAuditSIEMSinkMock = vi.fn();

vi.mock("./api", async (importOriginal) => {
  const actual = await importOriginal<typeof import("./api")>();
  return {
    ...actual,
    listAuditSIEMSinks: (...args: unknown[]) => listAuditSIEMSinksMock(...args),
    createAuditSIEMSink: (...args: unknown[]) => createAuditSIEMSinkMock(...args),
    testAuditSIEMSink: (...args: unknown[]) => testAuditSIEMSinkMock(...args),
    deleteAuditSIEMSink: (...args: unknown[]) => deleteAuditSIEMSinkMock(...args),
  };
});

const SAMPLE_SESSION = {
  omsUrl: "http://127.0.0.1:8080",
  queryUrl: "http://127.0.0.1:8082",
  actionUrl: "http://127.0.0.1:8081",
  iamUrl: "http://127.0.0.1:8087",
  ontology: "supply_chain",
  scenarioId: "",
  token: "tok",
  actor: "alice",
  groups: "platform-admin",
  markings: "",
};

const SAMPLE_SINKS: AuditSIEMSink[] = [
  {
    id: "siem_01",
    orgId: "default",
    name: "corp-soc-webhook",
    kind: "WEBHOOK",
    endpoint: "https://siem.corp.internal/ingest",
    tables: ["iam.audit_log", "audit.read_log"],
    hmacAlg: "SM3",
    enabled: true,
    cursors: [
      {
        sinkId: "siem_01",
        orgId: "default",
        tableName: "iam.audit_log",
        lastCreatedAt: "2026-12-24T04:00:00Z",
        lastId: "42",
        deliveredCount: 128,
        updatedAt: "2026-12-24T04:00:00Z",
      },
    ],
    createdAt: "2026-12-24T00:00:00Z",
    updatedAt: "2026-12-24T04:00:00Z",
  },
];

describe("Envelope KMS Baseline Card & Real-Time Audit SIEM Panel (zh-CN / en-US)", () => {
  beforeEach(() => {
    vi.clearAllMocks();
    listAuditSIEMSinksMock.mockResolvedValue({
      sinks: SAMPLE_SINKS,
      supportedTables: ["iam.audit_log", "oms.secret_audit", "iam.checkpoint_event", "audit.read_log"],
    });
    createAuditSIEMSinkMock.mockResolvedValue(SAMPLE_SINKS[0]);
    testAuditSIEMSinkMock.mockResolvedValue({
      sinkId: "siem_01",
      kind: "WEBHOOK",
      endpoint: "https://siem.corp.internal/ingest",
      delivered: true,
      hmacAlg: "SM3",
      statusCode: 200,
      latencyMs: 18,
      testedAt: "2026-12-24T04:05:00Z",
    });
    deleteAuditSIEMSinkMock.mockResolvedValue({ deleted: true, id: "siem_01" });
  });

  afterEach(() => {
    cleanup();
  });

  it("displays active HSM HTTP KMS envelope status in CryptoBaselineCard in both zh-CN and en-US", () => {
    const baseline: CryptoProfileBaseline = {
      profile: "gm",
      cipher: "SM4-GCM",
      cipherPrefix: "gm1:",
      kmsProvider: "http_kms",
      kmsKeyId: "hsm-gm-slot-01",
      kmsEnvelopeActive: true,
      kmsFormat: "kms1:<b64url(wrappedDEK)>:gm1:<nonce+ct>",
      hashAlg: "SM3",
      jwtSigningAlg: "SM2",
      activeKid: "kid-sm2-01",
      supportedSigningAlgs: ["RS256", "ES256", "SM2"],
      gmSelfTestPassed: true,
      allChainsValid: true,
      totalByHashAlg: { SHA256: 12, SM3: 45 },
      checkedAt: "2026-12-24T04:00:00Z",
    };

    for (const locale of ["zh-CN", "en-US"] as const) {
      setAppLocale(locale);
      const { unmount } = render(
        <I18nextProvider i18n={i18n}>
          <CryptoBaselineCard baseline={baseline} />
        </I18nextProvider>,
      );

      expect(screen.getByTestId("crypto-kms-envelope-badge")).toBeTruthy();
      expect(screen.getByTestId("crypto-kms-provider-value").textContent).toBe(
        locale === "zh-CN" ? "硬件密码机 HTTP 网关" : "Hardware HSM HTTP Gateway",
      );
      expect(screen.getByText(/hsm-gm-slot-01/)).toBeTruthy();
      unmount();
    }
  });

  it("lists SIEM sinks, executes connectivity probe, and creates a new sink in zh-CN & en-US", async () => {
    for (const locale of ["zh-CN", "en-US"] as const) {
      setAppLocale(locale);
      const { unmount } = render(
        <I18nextProvider i18n={i18n}>
          <ToastProvider>
            <AuditSiemPanel session={SAMPLE_SESSION} />
          </ToastProvider>
        </I18nextProvider>,
      );

      await waitFor(() => {
        expect(screen.getByTestId("siem-sinks-table")).toBeTruthy();
      });
      expect(screen.getByText("corp-soc-webhook")).toBeTruthy();
      expect(screen.getByText("HMAC-SM3")).toBeTruthy();

      fireEvent.click(screen.getByTestId("siem-test-btn-siem_01"));
      await waitFor(() => {
        expect(screen.getByTestId("siem-test-badge-siem_01")).toBeTruthy();
      });
      expect(screen.getByTestId("siem-test-badge-siem_01").textContent).toContain("18ms");

      fireEvent.click(screen.getByTestId("siem-new-sink-btn"));
      fireEvent.change(screen.getByTestId("siem-input-name"), { target: { value: "qradar-tls" } });
      fireEvent.change(screen.getByTestId("siem-select-kind"), { target: { value: "SYSLOG_TLS" } });
      fireEvent.change(screen.getByTestId("siem-input-endpoint"), { target: { value: "tls://siem.corp:6514" } });
      fireEvent.click(screen.getByTestId("siem-save-sink-btn"));

      await waitFor(() => {
        expect(createAuditSIEMSinkMock).toHaveBeenCalledWith(
          SAMPLE_SESSION,
          expect.objectContaining({
            name: "qradar-tls",
            kind: "SYSLOG_TLS",
            endpoint: "tls://siem.corp:6514",
          }),
        );
      });

      unmount();
    }
  });
});
