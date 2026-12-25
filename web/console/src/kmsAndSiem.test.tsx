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
    authType: "BEARER",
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

function renderPanel() {
  return render(
    <I18nextProvider i18n={i18n}>
      <ToastProvider>
        <AuditSiemPanel session={SAMPLE_SESSION} />
      </ToastProvider>
    </I18nextProvider>,
  );
}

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
      const { unmount } = renderPanel();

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

  it("says why an upgrade disabled a sink", async () => {
    listAuditSIEMSinksMock.mockResolvedValue({
      sinks: [
        { ...SAMPLE_SINKS[0], id: "env", enabled: false, disabledReason: "ENV_SECRET_REF", authSecretRef: "env://SIEM_TOKEN" },
        { ...SAMPLE_SINKS[0], id: "plain", enabled: false, disabledReason: "PLAINTEXT_SECRET_REMOVED" },
        { ...SAMPLE_SINKS[0], id: "http", enabled: false, disabledReason: "ENDPOINT_NOT_HTTPS" },
        { ...SAMPLE_SINKS[0], id: "creds", enabled: false, disabledReason: "ENDPOINT_CREDENTIALS_REMOVED" },
      ],
      supportedTables: ["iam.audit_log"],
    });
    for (const [locale, env, plain, http, creds] of [
      ["zh-CN", "不再支持 env://", "明文密钥已清除", "只支持 https://", "地址里的用户名和密码已清除"],
      ["en-US", "env:// is no longer supported", "plain-text secret was removed", "only https:// is supported", "user name and password in the endpoint were removed"],
    ] as const) {
      setAppLocale(locale);
      const { unmount } = renderPanel();
      await waitFor(() => {
        expect(screen.getByTestId("siem-disabled-reason-env").textContent).toContain(env);
      });
      expect(screen.getByTestId("siem-disabled-reason-plain").textContent).toContain(plain);
      expect(screen.getByTestId("siem-disabled-reason-http").textContent).toContain(http);
      expect(screen.getByTestId("siem-disabled-reason-creds").textContent).toContain(creds);
      unmount();
    }
  });

  it("says in the language of the user why a delivery or a test failed", async () => {
    const failed = { ...SAMPLE_SINKS[0], lastError: "server text" };
    listAuditSIEMSinksMock.mockResolvedValue({
      sinks: [
        { ...failed, id: "egress", lastErrorKind: "EGRESS_DENIED" },
        { ...failed, id: "connection", lastErrorKind: "CONNECTION_FAILED" },
        { ...failed, id: "secret", lastErrorKind: "SECRET_UNAVAILABLE" },
        { ...failed, id: "format", lastErrorKind: "SECRET_MALFORMED" },
        { ...failed, id: "auth", lastErrorKind: "AUTH_REJECTED", lastErrorStatusCode: 403 },
        { ...failed, id: "receiver", lastErrorKind: "RECEIVER_ERROR", lastErrorStatusCode: 503 },
        { ...failed, id: "platform" },
      ],
      supportedTables: ["iam.audit_log"],
    });
    testAuditSIEMSinkMock.mockResolvedValue({
      sinkId: "auth",
      kind: "WEBHOOK",
      endpoint: "https://siem.corp.internal/ingest",
      delivered: false,
      statusCode: 401,
      latencyMs: 18,
      error: "server text",
      errorKind: "AUTH_REJECTED",
      testedAt: "2026-12-24T04:05:00Z",
    });
    for (const [locale, texts, tested] of [
      [
        "zh-CN",
        { egress: "被出站白名单拦截", connection: "无法连接目标", secret: "读取密钥失败", format: "密钥内容为空或格式不对", auth: "对方拒绝了鉴权（HTTP 403）", receiver: "对方返回了错误（HTTP 503）", platform: "server text" },
        /对方拒绝了鉴权（HTTP 401）/,
      ],
      [
        "en-US",
        { egress: "Blocked by the egress allowlist", connection: "Cannot connect to the receiver", secret: "The secret cannot be read", format: "The secret is empty or has the wrong format", auth: "rejected the authentication (HTTP 403)", receiver: "answered with an error (HTTP 503)", platform: "server text" },
        /rejected the authentication \(HTTP 401\)/,
      ],
    ] as const) {
      setAppLocale(locale);
      const { unmount } = renderPanel();
      await screen.findByTestId("siem-sinks-table");
      for (const [id, text] of Object.entries(texts)) {
        expect(screen.getByTestId(`siem-last-error-${id}`).textContent).toContain(text);
      }
      fireEvent.click(screen.getByTestId("siem-test-btn-auth"));
      expect(await screen.findByText(tested)).toBeTruthy();
      unmount();
    }
  });

  it("describes the secret reference as the server accepts it and explains a refusal", async () => {
    for (const [locale, secretRefused, endpointRefused, credentialsRefused] of [
      ["zh-CN", "请填写 vault:// 开头的密钥引用，不要填写明文", "Webhook 目标地址只支持 https://", "目标地址不能包含用户名或密码，请存入本组织密钥库并引用"],
      ["en-US", "Enter a secret reference that starts with vault://, not the secret itself.", "A webhook endpoint must be an https:// URL.", "The endpoint must not contain a user name or password. Store them in your organization's vault and reference them."],
    ] as const) {
      setAppLocale(locale);
      const { unmount } = renderPanel();
      fireEvent.click(await screen.findByTestId("siem-new-sink-btn"));
      const hint = screen.getByTestId("siem-secret-ref-hint").textContent ?? "";
      expect(hint).toContain("vault://");
      expect(hint + screen.getByTestId("siem-input-secret-ref").getAttribute("placeholder")).not.toMatch(/env:\/\/|secret:\/\//);

      fireEvent.change(screen.getByTestId("siem-input-name"), { target: { value: "soc" } });
      fireEvent.change(screen.getByTestId("siem-input-endpoint"), { target: { value: "https://siem.corp/in" } });
      for (const [errorCode, text] of [
        ["SIEM_SECRET_REF_UNSUPPORTED", secretRefused],
        ["SIEM_ENDPOINT_NOT_HTTPS", endpointRefused],
        ["SIEM_ENDPOINT_HAS_CREDENTIALS", credentialsRefused],
      ]) {
        createAuditSIEMSinkMock.mockRejectedValueOnce(Object.assign(new Error("refused"), { errorCode }));
        fireEvent.click(screen.getByTestId("siem-save-sink-btn"));
        expect(await screen.findByText(text)).toBeTruthy();
      }
      unmount();
    }
  });

  it("offers basic authentication for a webhook and needs a secret for it", async () => {
    setAppLocale("zh-CN");
    createAuditSIEMSinkMock.mockResolvedValue(SAMPLE_SINKS[0]);
    renderPanel();
    fireEvent.click(await screen.findByTestId("siem-new-sink-btn"));
    fireEvent.change(screen.getByTestId("siem-input-name"), { target: { value: "soc" } });
    fireEvent.change(screen.getByTestId("siem-input-endpoint"), { target: { value: "https://siem.corp/in" } });
    expect((screen.getByTestId("siem-select-auth-type") as HTMLSelectElement).value).toBe("BEARER");
    fireEvent.change(screen.getByTestId("siem-select-auth-type"), { target: { value: "BASIC" } });
    expect(screen.getByTestId("siem-secret-ref-hint").textContent).toContain("用户名:密码");
    expect((screen.getByTestId("siem-save-sink-btn") as HTMLButtonElement).disabled).toBe(true);
    fireEvent.change(screen.getByTestId("siem-input-secret-ref"), { target: { value: "vault://soc/hec" } });
    fireEvent.click(screen.getByTestId("siem-save-sink-btn"));
    await waitFor(() => {
      expect(createAuditSIEMSinkMock).toHaveBeenLastCalledWith(
        expect.anything(),
        expect.objectContaining({ authType: "BASIC", authSecretRef: "vault://soc/hec" }),
      );
    });

    // Syslog neither authenticates nor signs, so a choice made before does not stay behind.
    fireEvent.click(await screen.findByTestId("siem-new-sink-btn"));
    fireEvent.change(screen.getByTestId("siem-input-name"), { target: { value: "syslog" } });
    fireEvent.change(screen.getByTestId("siem-select-auth-type"), { target: { value: "BASIC" } });
    fireEvent.change(screen.getByTestId("siem-input-secret-ref"), { target: { value: "vault://soc/hec" } });
    fireEvent.change(screen.getByTestId("siem-select-kind"), { target: { value: "SYSLOG_TLS" } });
    fireEvent.change(screen.getByTestId("siem-input-endpoint"), { target: { value: "siem.corp:6514" } });
    expect(screen.queryByTestId("siem-select-auth-type")).toBeNull();
    expect(screen.queryByTestId("siem-input-secret-ref")).toBeNull();
    fireEvent.click(screen.getByTestId("siem-save-sink-btn"));
    await waitFor(() => {
      expect(createAuditSIEMSinkMock).toHaveBeenLastCalledWith(
        expect.anything(),
        expect.objectContaining({ kind: "SYSLOG_TLS", authType: "BEARER", authSecretRef: "" }),
      );
    });
  });
});
