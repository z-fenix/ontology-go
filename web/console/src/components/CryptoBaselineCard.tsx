import { KeyRound, Lock, RefreshCw, ShieldAlert, ShieldCheck, Terminal } from "lucide-react";
import { useTranslation } from "react-i18next";
import { Badge, Button, Card, CardBody, CardHeader } from "../design-system";
import type { CryptoProfileBaseline } from "../types";

interface CryptoBaselineCardProps {
  baseline: CryptoProfileBaseline | null;
  onRefresh?: () => void;
}

export function CryptoBaselineCard({ baseline, onRefresh }: CryptoBaselineCardProps) {
  const { t } = useTranslation();
  const isGM = baseline?.profile === "gm";
  const kmsProv = baseline?.kmsProvider || "local";
  const kmsLabel =
    kmsProv === "vault_transit"
      ? t("cryptoBaseline.kmsVaultTransit")
      : kmsProv === "http_kms"
        ? t("cryptoBaseline.kmsHttpHsm")
        : t("cryptoBaseline.kmsLocal");
  const ledgers = baseline?.ledgers ?? [];
  const totalSha = baseline?.totalByHashAlg?.SHA256 ?? 0;
  const totalSm3 = baseline?.totalByHashAlg?.SM3 ?? 0;

  return (
    <Card data-testid="crypto-baseline-card">
      <CardHeader
        title={t("cryptoBaseline.cardTitle")}
        subtitle={t("cryptoBaseline.cardSubtitle")}
        action={
          <div className="flex items-center gap-2 flex-wrap">
            <Badge tone={isGM ? "blue" : "neutral"} data-testid="crypto-profile-mode-badge">
              <Lock size={11} />{" "}
              {isGM ? t("cryptoBaseline.badgeGm") : t("cryptoBaseline.badgeStandard")}
            </Badge>
            {baseline?.kmsEnvelopeActive && (
              <Badge tone="ai" data-testid="crypto-kms-envelope-badge">
                <KeyRound size={11} /> {t("cryptoBaseline.kmsEnvelopeBadge")}
              </Badge>
            )}
            <Badge
              tone={baseline?.gmSelfTestPassed !== false ? "green" : "red"}
              data-testid="crypto-selftest-badge"
            >
              {baseline?.gmSelfTestPassed !== false ? (
                <>
                  <ShieldCheck size={11} /> {t("cryptoBaseline.metricSelfTest")}: {t("cryptoBaseline.selfTestPassed")}
                </>
              ) : (
                <>
                  <ShieldAlert size={11} /> {t("cryptoBaseline.metricSelfTest")}: {t("cryptoBaseline.selfTestFailed")}
                </>
              )}
            </Badge>
            {onRefresh && (
              <Button size="sm" icon={<RefreshCw size={12} />} onClick={onRefresh}>
                {t("cryptoBaseline.btnRefresh")}
              </Button>
            )}
          </div>
        }
      />
      <CardBody className="flex flex-col gap-4">
        <div className="grid grid-cols-1 sm:grid-cols-2 lg:grid-cols-5 gap-3">
          <div
            className="rounded-lg border p-3 flex flex-col gap-1"
            style={{ borderColor: "var(--border-subtle)", background: "var(--bg-subtle)" }}
          >
            <span className="text-[11px] font-medium" style={{ color: "var(--text-muted)" }}>
              {t("cryptoBaseline.metricProfile")}
            </span>
            <span className="text-[13px] font-semibold" data-testid="crypto-profile-value">
              {isGM ? t("cryptoBaseline.modeGm") : t("cryptoBaseline.modeStandard")}
            </span>
            <span className="text-[11px] font-mono" style={{ color: "var(--text-muted)" }}>
              {t("cryptoBaseline.prefixLabel")}: {baseline?.cipherPrefix || (isGM ? "gm1:" : "v1:")}
            </span>
          </div>

          <div
            className="rounded-lg border p-3 flex flex-col gap-1"
            style={{ borderColor: "var(--border-subtle)", background: "var(--bg-subtle)" }}
          >
            <span className="text-[11px] font-medium" style={{ color: "var(--text-muted)" }}>
              {t("cryptoBaseline.metricKms")}
            </span>
            <span className="text-[13px] font-semibold truncate" data-testid="crypto-kms-provider-value">
              {kmsLabel}
            </span>
            <span className="text-[11px] font-mono truncate" style={{ color: "var(--text-muted)" }}>
              {baseline?.kmsKeyId
                ? `${t("cryptoBaseline.kmsKeyIdLabel")}: ${baseline.kmsKeyId}`
                : baseline?.kmsFormat || (isGM ? "gm1:<nonce+ct>" : "v1:<nonce+ct>")}
            </span>
          </div>

          <div
            className="rounded-lg border p-3 flex flex-col gap-1"
            style={{ borderColor: "var(--border-subtle)", background: "var(--bg-subtle)" }}
          >
            <span className="text-[11px] font-medium" style={{ color: "var(--text-muted)" }}>
              {t("cryptoBaseline.metricCipher")}
            </span>
            <span className="text-[13px] font-semibold font-mono" data-testid="crypto-cipher-value">
              {baseline?.cipher || (isGM ? "SM4-GCM" : "AES-256-GCM")}
            </span>
            <span className="text-[11px] font-mono" style={{ color: "var(--text-muted)" }}>
              {t("cryptoBaseline.metricHash")}: {baseline?.hashAlg || (isGM ? "SM3" : "SHA256")}
            </span>
          </div>

          <div
            className="rounded-lg border p-3 flex flex-col gap-1"
            style={{ borderColor: "var(--border-subtle)", background: "var(--bg-subtle)" }}
          >
            <span className="text-[11px] font-medium" style={{ color: "var(--text-muted)" }}>
              {t("cryptoBaseline.metricJwt")}
            </span>
            <div className="flex items-center gap-1.5">
              <KeyRound size={13} />
              <span className="text-[13px] font-semibold font-mono" data-testid="crypto-jwt-alg-value">
                {baseline?.jwtSigningAlg || (isGM ? "SM2" : "RS256")}
              </span>
            </div>
            <span className="text-[11px] font-mono truncate" style={{ color: "var(--text-muted)" }}>
              KID: {baseline?.activeKid || "—"}
            </span>
          </div>

          <div
            className="rounded-lg border p-3 flex flex-col gap-1"
            style={{ borderColor: "var(--border-subtle)", background: "var(--bg-subtle)" }}
          >
            <span className="text-[11px] font-medium" style={{ color: "var(--text-muted)" }}>
              {t("cryptoBaseline.metricChainStatus")}
            </span>
            <div className="flex items-center gap-1.5">
              <Badge tone={baseline?.allChainsValid !== false ? "green" : "red"}>
                {baseline?.allChainsValid !== false
                  ? t("cryptoBaseline.chainsIntact")
                  : t("cryptoBaseline.chainsBroken")}
              </Badge>
            </div>
            <span className="text-[11px] font-mono" style={{ color: "var(--text-muted)" }}>
              SHA-256: {totalSha} · SM3: {totalSm3}
            </span>
          </div>
        </div>

        {ledgers.length > 0 && (
          <div className="overflow-x-auto rounded-lg border" style={{ borderColor: "var(--border-subtle)" }}>
            <div
              className="px-3 py-2 text-[11.5px] font-semibold border-b flex items-center justify-between gap-2 flex-wrap"
              style={{ borderColor: "var(--border-subtle)", background: "var(--bg-subtle)" }}
            >
              <span>{t("cryptoBaseline.ledgerBreakdownTitle")}</span>
              <span className="text-[11px] font-mono font-normal" style={{ color: "var(--text-muted)" }}>
                {t("cryptoBaseline.supportedAlgsLabel")}: {(baseline?.supportedSigningAlgs ?? ["RS256", "ES256", "SM2"]).join(" / ")}
              </span>
            </div>
            <table className="w-full text-left border-collapse text-[12px]" data-testid="crypto-ledger-breakdown-table">
              <thead>
                <tr className="border-b" style={{ borderColor: "var(--border-subtle)", color: "var(--text-muted)" }}>
                  <th className="py-2 px-3">{t("cryptoBaseline.colLedger")}</th>
                  <th className="py-2 px-3">{t("cryptoBaseline.colTotal")}</th>
                  <th className="py-2 px-3">{t("cryptoBaseline.colSha256")}</th>
                  <th className="py-2 px-3">{t("cryptoBaseline.colSm3")}</th>
                  <th className="py-2 px-3">{t("cryptoBaseline.colLatestAlg")}</th>
                  <th className="py-2 px-3 text-right">{t("cryptoBaseline.colChainState")}</th>
                </tr>
              </thead>
              <tbody>
                {ledgers.map((lg) => (
                  <tr key={lg.table} className="border-b last:border-b-0" style={{ borderColor: "var(--border-subtle)" }}>
                    <td className="py-2 px-3 font-mono font-medium">{lg.table}</td>
                    <td className="py-2 px-3 font-mono-num">{lg.totalRows}</td>
                    <td className="py-2 px-3 font-mono-num">{lg.hashAlgCounts?.SHA256 ?? 0}</td>
                    <td className="py-2 px-3 font-mono-num">{lg.hashAlgCounts?.SM3 ?? 0}</td>
                    <td className="py-2 px-3">
                      <Badge tone={lg.latestHashAlg === "SM3" ? "blue" : "neutral"} mono>
                        {lg.latestHashAlg || (lg.hashedRows > 0 ? "SHA256" : "—")}
                      </Badge>
                    </td>
                    <td className="py-2 px-3 text-right">
                      <Badge tone={lg.chainVerified ? "green" : "red"}>
                        {lg.chainVerified ? t("cryptoBaseline.statusValid") : t("cryptoBaseline.statusBroken")}
                      </Badge>
                    </td>
                  </tr>
                ))}
              </tbody>
            </table>
          </div>
        )}

        <div
          className="rounded-lg border px-3 py-2 flex items-center justify-between gap-3 flex-wrap text-[11.5px]"
          style={{ borderColor: "var(--border-subtle)", background: "var(--bg-subtle)" }}
        >
          <span className="inline-flex items-center gap-1.5 font-medium" style={{ color: "var(--text-secondary)" }}>
            <Terminal size={12} /> {t("cryptoBaseline.cliVerifyHint")}
          </span>
          <code className="font-mono text-[11px]" style={{ color: "var(--text-primary)" }}>
            ontoctl compliance verify-bundle compliance-audit.zip --jwks jwks.json
          </code>
        </div>
      </CardBody>
    </Card>
  );
}
