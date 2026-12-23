import { cleanup, render, screen } from "@testing-library/react";
import { afterEach, describe, expect, it } from "vitest";
import { CryptoBaselineCard } from "./components/CryptoBaselineCard";
import { setAppLocale } from "./i18n";
import type { CryptoProfileBaseline } from "./types";

const sampleGMBaseline: CryptoProfileBaseline = {
  profile: "gm",
  cipher: "SM4-GCM",
  cipherPrefix: "gm1:",
  hashAlg: "SM3",
  jwtSigningAlg: "SM2",
  activeKid: "key-sm2-prod01",
  supportedSigningAlgs: ["RS256", "ES256", "SM2"],
  gmSelfTestPassed: true,
  allChainsValid: true,
  totalByHashAlg: { SHA256: 42, SM3: 18 },
  ledgers: [
    {
      table: "iam.audit_log",
      totalRows: 35,
      hashedRows: 35,
      hashAlgCounts: { SHA256: 25, SM3: 10 },
      chainVerified: true,
      latestHashAlg: "SM3",
    },
    {
      table: "oms.secret_audit",
      totalRows: 10,
      hashedRows: 10,
      hashAlgCounts: { SHA256: 7, SM3: 3 },
      chainVerified: true,
      latestHashAlg: "SM3",
    },
    {
      table: "iam.checkpoint_event",
      totalRows: 8,
      hashedRows: 8,
      hashAlgCounts: { SHA256: 5, SM3: 3 },
      chainVerified: true,
      latestHashAlg: "SM3",
    },
    {
      table: "audit.read_log",
      totalRows: 7,
      hashedRows: 7,
      hashAlgCounts: { SHA256: 5, SM3: 2 },
      chainVerified: true,
      latestHashAlg: "SM3",
    },
  ],
  checkedAt: "2026-12-24T00:00:00Z",
};

const sampleStandardBaseline: CryptoProfileBaseline = {
  ...sampleGMBaseline,
  profile: "standard",
  cipher: "AES-256-GCM",
  cipherPrefix: "v1:",
  hashAlg: "SHA256",
  jwtSigningAlg: "RS256",
  activeKid: "key-rsa-prod01",
  totalByHashAlg: { SHA256: 60, SM3: 0 },
};

describe("CryptoBaselineCard bilingual standard/gm rendering", () => {
  afterEach(() => {
    cleanup();
    setAppLocale("zh-CN");
  });

  it("renders GM SM2/SM3/SM4 baseline and mixed ledger breakdown in pure zh-CN", () => {
    setAppLocale("zh-CN");
    render(<CryptoBaselineCard baseline={sampleGMBaseline} />);

    expect(screen.getByTestId("crypto-baseline-card")).toBeTruthy();
    expect(screen.getByText("密码算法基线（标准 / 国密）")).toBeTruthy();
    expect(screen.getByTestId("crypto-profile-mode-badge").textContent).toContain("国密商用密码基线");
    expect(screen.getByTestId("crypto-cipher-value").textContent).toContain("SM4-GCM");
    expect(screen.getByTestId("crypto-jwt-alg-value").textContent).toContain("SM2");
    expect(screen.getByTestId("crypto-selftest-badge").textContent).toContain("自检通过");
    expect(screen.getByTestId("crypto-ledger-breakdown-table").textContent).toContain("iam.audit_log");
    expect(screen.getByTestId("crypto-ledger-breakdown-table").textContent).toContain("audit.read_log");
  });

  it("renders Standard baseline in pure en-US with zero Chinese characters", () => {
    setAppLocale("en-US");
    const { container } = render(<CryptoBaselineCard baseline={sampleStandardBaseline} />);

    expect(screen.getByText("Cryptographic Profile Baseline (Standard / GM)")).toBeTruthy();
    expect(screen.getByTestId("crypto-profile-mode-badge").textContent).toContain("International Standard Profile");
    expect(screen.getByTestId("crypto-cipher-value").textContent).toContain("AES-256-GCM");
    expect(screen.getByTestId("crypto-jwt-alg-value").textContent).toContain("RS256");
    expect(screen.getByTestId("crypto-selftest-badge").textContent).toContain("Passed");
    expect(/[\u4e00-\u9fff]/.test(container.textContent || "")).toBe(false);
  });
});
