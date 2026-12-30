import { Activity, Coins, Cpu, HardDrive, RefreshCw } from "lucide-react";
import { useCallback, useEffect, useState } from "react";
import { useTranslation } from "react-i18next";
import { fetchFinOpsSummary, type SessionConfig } from "../api";
import {
  Badge,
  Button,
  Callout,
  Card,
  CardBody,
  CardHeader,
  KpiCard,
  Select,
  Spinner,
} from "../design-system";
import { translateApiError } from "../i18n/ontology";
import type { FinOpsSummaryResponse } from "../types";

export interface FinOpsAttributionPanelProps {
  session: SessionConfig;
}

function formatStorageBytes(bytes: number): string {
  if (!Number.isFinite(bytes) || bytes <= 0) return "0 B";
  const kb = 1024;
  const mb = kb * 1024;
  const gb = mb * 1024;
  if (bytes >= gb) return `${(bytes / gb).toFixed(2)} GiB`;
  if (bytes >= mb) return `${(bytes / mb).toFixed(2)} MiB`;
  if (bytes >= kb) return `${(bytes / kb).toFixed(2)} KiB`;
  return `${bytes} B`;
}

export function FinOpsAttributionPanel({ session }: FinOpsAttributionPanelProps) {
  const { t } = useTranslation();
  const [windowDays, setWindowDays] = useState<number>(30);
  const [data, setData] = useState<FinOpsSummaryResponse | null>(null);
  const [loading, setLoading] = useState(false);
  const [error, setError] = useState("");

  const load = useCallback(async () => {
    setLoading(true);
    setError("");
    try {
      const res = await fetchFinOpsSummary(session, { windowDays });
      setData(res);
    } catch (e) {
      setError(translateApiError(e, t));
    } finally {
      setLoading(false);
    }
  }, [session, windowDays, t]);

  useEffect(() => {
    void load();
  }, [load]);

  const totals = data?.totals;

  return (
    <div className="flex flex-col gap-4" data-testid="finops-attribution-panel">
      <div className="flex items-start justify-between gap-4 flex-wrap">
        <div>
          <h2 className="text-[16px] font-semibold m-0">{t("finops.title")}</h2>
          <p className="text-[12.5px] mt-1 mb-0" style={{ color: "var(--text-muted)" }}>
            {t("finops.subtitle")}
          </p>
        </div>
        <div className="flex items-center gap-2">
          <Select
            aria-label={t("finops.windowDaysLabel")}
            value={String(windowDays)}
            onChange={(e) => setWindowDays(Number(e.target.value))}
            data-testid="finops-window-select"
          >
            {[7, 30, 90].map((d) => (
              <option key={d} value={String(d)}>
                {t("finops.windowDaysOption", { days: d })}
              </option>
            ))}
          </Select>
          <Button
            size="sm"
            icon={<RefreshCw size={13} className={loading ? "animate-spin" : ""} />}
            loading={loading}
            onClick={() => void load()}
            data-testid="finops-refresh-btn"
          >
            {t("workspace.env.manualRefresh")}
          </Button>
        </div>
      </div>

      {error && (
        <Callout tone="danger" data-testid="finops-error-callout">
          {error}
        </Callout>
      )}

      {loading && !data ? (
        <div className="py-10 text-center">
          <Spinner />
        </div>
      ) : data && totals ? (
        <>
          <div className="grid grid-cols-1 md:grid-cols-2 xl:grid-cols-4 gap-3.5">
            <KpiCard
              label={t("finops.kpiApiCalls")}
              value={totals.apiCalls.toLocaleString()}
              meta={t("finops.kpiApiSub", {
                reads: totals.apiReads.toLocaleString(),
                writes: totals.apiWrites.toLocaleString(),
                errors: totals.apiErrors.toLocaleString(),
              })}
              rightSlot={<Activity size={16} />}
            />
            <KpiCard
              label={t("finops.kpiAiCost")}
              value={`¥${totals.aiCostCny.toFixed(4)}`}
              meta={t("finops.kpiAiSub", {
                tokens: totals.aiTotalTokens.toLocaleString(),
                requests: totals.aiRequests.toLocaleString(),
              })}
              rightSlot={<Coins size={16} />}
            />
            <KpiCard
              label={t("finops.kpiCompute")}
              value={(totals.pipelineRuns + totals.syncRuns).toLocaleString()}
              meta={t("finops.kpiComputeSub", {
                pipes: totals.pipelineRuns.toLocaleString(),
                ms: totals.pipelineDurationMs.toLocaleString(),
                rows: totals.syncRows.toLocaleString(),
              })}
              rightSlot={<Cpu size={16} />}
            />
            <KpiCard
              label={t("finops.kpiStorage")}
              value={formatStorageBytes(totals.storageBytes)}
              meta={t("finops.kpiStorageSub", {
                tables: totals.objectTableCount,
                datasets: totals.datasetCount,
                runtimes: totals.activeRuntimes,
              })}
              rightSlot={<HardDrive size={16} />}
            />
          </div>

          <div className="grid grid-cols-1 xl:grid-cols-2 gap-4">
            <Card className="overflow-hidden">
              <CardHeader title={t("finops.byOntologyTitle")} />
              <CardBody className="overflow-x-auto">
                {data.byOntology.length === 0 ? (
                  <div className="py-6 text-center text-[12.5px]" style={{ color: "var(--text-muted)" }}>
                    {t("finops.emptyRows")}
                  </div>
                ) : (
                  <table className="w-full border-collapse text-[12.5px]" data-testid="finops-ontology-table">
                    <thead>
                      <tr className="border-b text-left" style={{ borderColor: "var(--border-subtle)", color: "var(--text-muted)" }}>
                        <th className="py-2 pr-3">{t("finops.colOntology")}</th>
                        <th className="py-2 pr-3 text-right">{t("finops.colApiCalls")}</th>
                        <th className="py-2 pr-3 text-right">{t("finops.colAiTokens")}</th>
                        <th className="py-2 pr-3 text-right">{t("finops.colAiCost")}</th>
                        <th className="py-2 pr-3 text-right">{t("finops.colPipelines")}</th>
                        <th className="py-2 text-right">{t("finops.colStorage")}</th>
                      </tr>
                    </thead>
                    <tbody>
                      {data.byOntology.map((row) => (
                        <tr key={row.ontology} className="border-b" style={{ borderColor: "var(--border-subtle)" }}>
                          <td className="py-2 pr-3 font-mono-num font-medium">{row.ontology}</td>
                          <td className="py-2 pr-3 text-right font-mono-num">{row.apiCalls.toLocaleString()}</td>
                          <td className="py-2 pr-3 text-right font-mono-num">{row.aiTotalTokens.toLocaleString()}</td>
                          <td className="py-2 pr-3 text-right font-mono-num">¥{row.aiCostCny.toFixed(4)}</td>
                          <td className="py-2 pr-3 text-right font-mono-num">{row.pipelineRuns.toLocaleString()}</td>
                          <td className="py-2 text-right font-mono-num">{formatStorageBytes(row.storageBytes)}</td>
                        </tr>
                      ))}
                    </tbody>
                  </table>
                )}
              </CardBody>
            </Card>

            <Card className="overflow-hidden">
              <CardHeader title={t("finops.byConsumerTitle")} />
              <CardBody className="overflow-x-auto">
                {data.byConsumer.length === 0 ? (
                  <div className="py-6 text-center text-[12.5px]" style={{ color: "var(--text-muted)" }}>
                    {t("finops.emptyRows")}
                  </div>
                ) : (
                  <table className="w-full border-collapse text-[12.5px]" data-testid="finops-consumer-table">
                    <thead>
                      <tr className="border-b text-left" style={{ borderColor: "var(--border-subtle)", color: "var(--text-muted)" }}>
                        <th className="py-2 pr-3">{t("finops.colConsumer")}</th>
                        <th className="py-2 pr-3 text-right">{t("finops.colApiCalls")}</th>
                        <th className="py-2 pr-3 text-right">{t("finops.colShare")}</th>
                        <th className="py-2">{t("finops.colOntology")}</th>
                      </tr>
                    </thead>
                    <tbody>
                      {data.byConsumer.map((c) => (
                        <tr key={c.consumerId} className="border-b" style={{ borderColor: "var(--border-subtle)" }}>
                          <td className="py-2 pr-3 font-mono-num font-medium">{c.consumerId}</td>
                          <td className="py-2 pr-3 text-right font-mono-num">{c.totalCalls.toLocaleString()}</td>
                          <td className="py-2 pr-3 text-right font-mono-num">
                            <Badge tone="blue" mono>
                              {c.sharePercent.toFixed(1)}%
                            </Badge>
                          </td>
                          <td className="py-2 font-mono-num text-[11.5px]" style={{ color: "var(--text-muted)" }}>
                            {c.ontologies.join(", ")}
                          </td>
                        </tr>
                      ))}
                    </tbody>
                  </table>
                )}
              </CardBody>
            </Card>
          </div>

          <Card className="overflow-hidden">
            <CardHeader title={t("finops.byModelTitle")} />
            <CardBody className="overflow-x-auto">
              {data.byModel.length === 0 ? (
                <div className="py-6 text-center text-[12.5px]" style={{ color: "var(--text-muted)" }}>
                  {t("finops.emptyRows")}
                </div>
              ) : (
                <table className="w-full border-collapse text-[12.5px]" data-testid="finops-model-table">
                  <thead>
                    <tr className="border-b text-left" style={{ borderColor: "var(--border-subtle)", color: "var(--text-muted)" }}>
                      <th className="py-2 pr-3">{t("finops.colModel")}</th>
                      <th className="py-2 pr-3">{t("finops.colSourceKind")}</th>
                      <th className="py-2 pr-3 text-right">{t("finops.colRequests")}</th>
                      <th className="py-2 pr-3 text-right">{t("finops.colAiTokens")}</th>
                      <th className="py-2 text-right">{t("finops.colAiCost")}</th>
                    </tr>
                  </thead>
                  <tbody>
                    {data.byModel.map((m, idx) => (
                      <tr key={`${m.provider}-${m.model}-${m.sourceKind}-${idx}`} className="border-b" style={{ borderColor: "var(--border-subtle)" }}>
                        <td className="py-2 pr-3 font-mono-num font-medium">
                          {m.provider} / {m.model}
                        </td>
                        <td className="py-2 pr-3">
                          <Badge tone="neutral" mono>
                            {m.sourceKind}
                          </Badge>
                        </td>
                        <td className="py-2 pr-3 text-right font-mono-num">{m.requests.toLocaleString()}</td>
                        <td className="py-2 pr-3 text-right font-mono-num">{m.totalTokens.toLocaleString()}</td>
                        <td className="py-2 text-right font-mono-num">¥{m.costCny.toFixed(4)}</td>
                      </tr>
                    ))}
                  </tbody>
                </table>
              )}
            </CardBody>
          </Card>
        </>
      ) : null}
    </div>
  );
}
