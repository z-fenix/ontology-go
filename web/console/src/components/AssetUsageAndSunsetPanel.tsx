import { Activity, RefreshCw, ShieldAlert } from "lucide-react";
import { useCallback, useEffect, useMemo, useState } from "react";
import { useTranslation } from "react-i18next";
import { getOntologyAssetUsage, isForbidden, type SessionConfig } from "../api";
import {
  Badge,
  Button,
  Callout,
  Card,
  CardBody,
  CardHeader,
  EmptyState,
  Select,
  Spinner,
} from "../design-system";
import { translateApiError } from "../i18n/ontology";
import type { AssetUsageResponse } from "../types";

export interface AssetUsageAndSunsetPanelProps {
  session: SessionConfig;
}

const ASSET_KINDS: Array<{ value: string; label: string }> = [
  { value: "OBJECT_TYPE", label: "ObjectType" },
  { value: "PROPERTY", label: "Property" },
  { value: "INTERFACE_TYPE", label: "InterfaceType" },
  { value: "LINK_TYPE", label: "LinkType" },
  { value: "ACTION_TYPE", label: "ActionType" },
  { value: "FUNCTION_TYPE", label: "FunctionType" },
];

export function AssetUsageAndSunsetPanel({ session }: AssetUsageAndSunsetPanelProps) {
  const { t } = useTranslation();
  const [days, setDays] = useState<number>(14);
  const [assetKind, setAssetKind] = useState<string>("");
  const [deprecatedOnly, setDeprecatedOnly] = useState<boolean>(false);
  const [loading, setLoading] = useState<boolean>(false);
  const [forbidden, setForbidden] = useState<boolean>(false);
  const [err, setErr] = useState<string>("");
  const [data, setData] = useState<AssetUsageResponse | null>(null);

  const load = useCallback(async () => {
    setLoading(true);
    setErr("");
    setForbidden(false);
    try {
      const res = await getOntologyAssetUsage(session, {
        days,
        assetKind: assetKind || undefined,
      });
      setData(res);
    } catch (e) {
      if (isForbidden(e)) {
        setForbidden(true);
      } else {
        setErr(translateApiError(e, t));
      }
    } finally {
      setLoading(false);
    }
  }, [session, days, assetKind, t]);

  useEffect(() => {
    void load();
  }, [load]);

  const visibleItems = useMemo(() => {
    const list = data?.items ?? [];
    if (!deprecatedOnly) return list;
    return list.filter((it) => (it.status ?? "").toUpperCase() === "DEPRECATED");
  }, [data, deprecatedOnly]);

  return (
    <div className="flex flex-col gap-3" data-testid="asset-usage-sunset-panel">
      <Card>
        <CardHeader
          title={
            <span className="flex items-center gap-2">
              <Activity size={15} style={{ color: "var(--accent)" }} />
              {t("assetUsage.panelTitle")}
            </span>
          }
          subtitle={t("assetUsage.panelSubtitle")}
          action={
            <div className="flex items-center gap-2 flex-wrap">
              <Select
                value={String(days)}
                onChange={(e) => setDays(Number(e.target.value) || 14)}
                className="h-7 text-[12px]"
                data-testid="usage-days-select"
                aria-label={t("assetUsage.daysWindowLabel")}
              >
                {[7, 14, 30, 90].map((d) => (
                  <option key={d} value={String(d)}>
                    {t("assetUsage.daysOption", { days: d })}
                  </option>
                ))}
              </Select>
              <Select
                value={assetKind}
                onChange={(e) => setAssetKind(e.target.value)}
                className="h-7 text-[12px]"
                data-testid="usage-kind-select"
                aria-label={t("assetUsage.kindFilterLabel")}
              >
                <option value="">{t("assetUsage.kindAll")}</option>
                {ASSET_KINDS.map((k) => (
                  <option key={k.value} value={k.value}>
                    {k.label}
                  </option>
                ))}
              </Select>
              <label className="flex items-center gap-1.5 text-[12px] cursor-pointer px-1.5" style={{ color: "var(--text-secondary)" }}>
                <input
                  type="checkbox"
                  checked={deprecatedOnly}
                  onChange={(e) => setDeprecatedOnly(e.target.checked)}
                  data-testid="usage-deprecated-only-toggle"
                />
                <span>{t("assetUsage.deprecatedOnlyLabel")}</span>
              </label>
              <Button size="xs" icon={<RefreshCw size={12} />} loading={loading} onClick={() => void load()}>
                {t("common.refresh")}
              </Button>
            </div>
          }
        />
        <CardBody className="flex flex-col gap-3">
          {forbidden && <Callout tone="warning">{t("assetUsage.readOnlyNotice")}</Callout>}
          {err && <Callout tone="danger">{err}</Callout>}

          {loading && !data ? (
            <div className="py-8 text-center">
              <Spinner />
            </div>
          ) : data ? (
            <>
              <div className="grid grid-cols-2 lg:grid-cols-4 gap-2.5">
                <div
                  className="rounded-lg border px-3 py-2.5"
                  style={{ borderColor: "var(--border-subtle)", background: "var(--bg-surface-muted)" }}
                  data-testid="usage-kpi-reads"
                >
                  <div className="text-[11px]" style={{ color: "var(--text-muted)" }}>
                    {t("assetUsage.kpiReads")}
                  </div>
                  <div className="text-[18px] font-bold font-mono-num mt-0.5">{data.totalReads}</div>
                </div>
                <div
                  className="rounded-lg border px-3 py-2.5"
                  style={{ borderColor: "var(--border-subtle)", background: "var(--bg-surface-muted)" }}
                  data-testid="usage-kpi-writes"
                >
                  <div className="text-[11px]" style={{ color: "var(--text-muted)" }}>
                    {t("assetUsage.kpiWrites")}
                  </div>
                  <div className="text-[18px] font-bold font-mono-num mt-0.5">{data.totalWrites}</div>
                </div>
                <div
                  className="rounded-lg border px-3 py-2.5"
                  style={{ borderColor: "var(--border-subtle)", background: "var(--bg-surface-muted)" }}
                  data-testid="usage-kpi-consumers"
                >
                  <div className="text-[11px]" style={{ color: "var(--text-muted)" }}>
                    {t("assetUsage.kpiConsumers")}
                  </div>
                  <div className="text-[18px] font-bold font-mono-num mt-0.5">{data.activeConsumers}</div>
                </div>
                <div
                  className="rounded-lg border px-3 py-2.5"
                  style={{ borderColor: "var(--border-subtle)", background: "var(--bg-surface-muted)" }}
                  data-testid="usage-kpi-deprecated-active"
                >
                  <div className="text-[11px] flex items-center gap-1" style={{ color: "var(--text-muted)" }}>
                    {data.deprecatedActiveAssets > 0 && <ShieldAlert size={12} style={{ color: "var(--danger-text)" }} />}
                    {t("assetUsage.kpiDeprecatedActive")}
                  </div>
                  <div
                    className="text-[18px] font-bold font-mono-num mt-0.5"
                    style={{ color: data.deprecatedActiveAssets > 0 ? "var(--danger-text)" : "var(--text-primary)" }}
                  >
                    {data.deprecatedActiveAssets}
                  </div>
                </div>
              </div>

              {visibleItems.length === 0 ? (
                <EmptyState
                  icon={<Activity size={18} style={{ color: "var(--text-muted)" }} />}
                  title={t("assetUsage.emptyTitle")}
                  description={t("assetUsage.emptyDesc")}
                />
              ) : (
                <div className="overflow-x-auto rounded-lg border" style={{ borderColor: "var(--border-subtle)" }}>
                  <table className="w-full text-[12px]" data-testid="usage-asset-table">
                    <thead>
                      <tr className="border-b text-left" style={{ background: "var(--bg-surface-muted)", borderColor: "var(--border-subtle)" }}>
                        <th className="px-2.5 py-2">{t("assetUsage.colKind")}</th>
                        <th className="px-2.5 py-2">{t("assetUsage.colAsset")}</th>
                        <th className="px-2.5 py-2">{t("assetUsage.colLifecycle")}</th>
                        <th className="px-2.5 py-2 text-right">{t("assetUsage.colReads")}</th>
                        <th className="px-2.5 py-2 text-right">{t("assetUsage.colWrites")}</th>
                        <th className="px-2.5 py-2 text-right">{t("assetUsage.colErrors")}</th>
                        <th className="px-2.5 py-2">{t("assetUsage.colConsumers")}</th>
                      </tr>
                    </thead>
                    <tbody>
                      {visibleItems.map((it) => {
                        const key = `${it.assetKind}:${it.assetName}:${it.propertyName ?? ""}`;
                        const isDep = (it.status ?? "").toUpperCase() === "DEPRECATED";
                        const isExp = (it.status ?? "").toUpperCase() === "EXPERIMENTAL";
                        return (
                          <tr key={key} className="border-b last:border-b-0" style={{ borderColor: "var(--border-subtle)" }}>
                            <td className="px-2.5 py-2 whitespace-nowrap">
                              <Badge tone="neutral" mono>
                                {it.assetKind}
                              </Badge>
                            </td>
                            <td className="px-2.5 py-2 font-mono-num font-semibold">
                              {it.assetName}
                              {it.propertyName ? `.${it.propertyName}` : ""}
                            </td>
                            <td className="px-2.5 py-2">
                              <div className="flex items-center gap-1.5 flex-wrap">
                                <Badge tone={isDep ? "red" : isExp ? "amber" : "green"}>
                                  {isDep
                                    ? t("assetUsage.statusDeprecated")
                                    : isExp
                                      ? t("assetUsage.statusExperimental")
                                      : t("assetUsage.statusActive")}
                                </Badge>
                                {it.sunsetAt && (
                                  <Badge tone="amber" mono>
                                    {t("assetUsage.sunsetLabel", { date: it.sunsetAt.slice(0, 10) })}
                                  </Badge>
                                )}
                                {it.replacedBy && (
                                  <span className="text-[11px] font-mono-num" style={{ color: "var(--text-muted)" }}>
                                    → {it.replacedBy}
                                  </span>
                                )}
                              </div>
                            </td>
                            <td className="px-2.5 py-2 text-right font-mono-num">{it.readCount}</td>
                            <td className="px-2.5 py-2 text-right font-mono-num">{it.writeCount}</td>
                            <td className="px-2.5 py-2 text-right font-mono-num">{it.errorCount}</td>
                            <td className="px-2.5 py-2">
                              <div className="flex items-center gap-1 flex-wrap">
                                {(it.consumers ?? []).slice(0, 4).map((c) => (
                                  <Badge key={c.consumerId} tone="blue" mono>
                                    {c.consumerId} ({c.totalCalls})
                                  </Badge>
                                ))}
                              </div>
                            </td>
                          </tr>
                        );
                      })}
                    </tbody>
                  </table>
                </div>
              )}
            </>
          ) : null}
        </CardBody>
      </Card>
    </div>
  );
}
