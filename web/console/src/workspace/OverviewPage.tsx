import { ArrowRight, Layers, RefreshCw } from "lucide-react";
import { useCallback, useEffect, useState } from "react";
import { useTranslation } from "react-i18next";
import {
  listActionRuns,
  listAllActionApprovals,
  probeServiceHealth,
  type SessionConfig,
} from "../api";
import { getCurrentLocale } from "../i18n";
import { resolveOntologyName } from "../i18n/ontology";
import type { ActionRunRecord, ApprovalRequest, OntologySummary } from "../types";
import {
  DataTable,
  EmptyStateView,
  ModernButton,
  StatusIndicator,
} from "../primitives";
import type { WorkspaceModuleKey } from "./navigation";

export interface OverviewPageProps {
  session: SessionConfig;
  ontologies: OntologySummary[];
  onNavigateModule: (module: WorkspaceModuleKey, opts?: { ontology?: string; approvalId?: string; branchMain?: boolean }) => void;
  onHealthUpdate?: (ok: number, total: number) => void;
}

const SERVICE_NAMES: Array<{ id: string; probeKey: string; zh: string; en: string }> = [
  { id: "oms", probeKey: "OMS (:8080)", zh: "元数据服务 (OMS)", en: "Metadata (OMS)" },
  { id: "action", probeKey: "Action (:8081)", zh: "动作内核 (Action)", en: "Action Engine" },
  { id: "query", probeKey: "Query (:8082)", zh: "查询引擎 (Query)", en: "Query Engine" },
  { id: "graphql", probeKey: "GraphQL (:8084)", zh: "图查询网关 (GraphQL)", en: "GraphQL Gateway" },
  { id: "workbench", probeKey: "Workbench (:8085)", zh: "工作台服务 (Workbench)", en: "Workbench Service" },
  { id: "agent", probeKey: "Agent (:8086)", zh: "智能体服务 (Agent)", en: "Agent Runtime" },
  { id: "iam", probeKey: "IAM (:8087)", zh: "身份鉴权 (IAM)", en: "Identity (IAM)" },
];

export function OverviewPage({
  session,
  ontologies,
  onNavigateModule,
  onHealthUpdate,
}: OverviewPageProps) {
  const { t, i18n } = useTranslation();
  const isEn = i18n.language.startsWith("en");
  const locale = getCurrentLocale();

  const [pending, setPending] = useState<ApprovalRequest[]>([]);
  const [recentRuns, setRecentRuns] = useState<ActionRunRecord[]>([]);
  const [health, setHealth] = useState<Record<string, { ok: boolean; latencyMs: number }>>({});
  const [healthProbed, setHealthProbed] = useState<boolean>(false);
  const [loading, setLoading] = useState(false);

  const load = useCallback(async () => {
    setLoading(true);
    try {
      const [apprRes, runList, healthMap] = await Promise.all([
        listAllActionApprovals(session, "PENDING_APPROVAL").catch(() => ({ approvals: [] as ApprovalRequest[], total: 0 })),
        listActionRuns(session, 10).catch(() => [] as ActionRunRecord[]),
        probeServiceHealth(session).catch(() => ({})),
      ]);
      setPending(apprRes.approvals.filter((a) => a.canDecide || a.canExecute).slice(0, 5));
      setRecentRuns(runList);
      setHealth(healthMap);
      const entries = Object.values(healthMap);
      if (entries.length > 0) {
        setHealthProbed(true);
        onHealthUpdate?.(entries.filter((e) => e.ok).length, entries.length);
      }
    } finally {
      setLoading(false);
    }
  }, [session, onHealthUpdate]);

  useEffect(() => {
    void load();
  }, [load]);

  return (
    <div className="flex-1 min-h-0 flex flex-col overflow-hidden" data-testid="modern-overview-page">
      {/* Title Row (56px) */}
      <div
        className="h-14 px-5 border-b flex items-center justify-between gap-3 shrink-0"
        style={{ borderColor: "var(--er-line)" }}
      >
        <div>
          <h1 className="text-[20px] leading-[28px] font-semibold m-0">{t("workspace.overview.title")}</h1>
        </div>
        <ModernButton
          size="sm"
          variant="secondary"
          icon={<RefreshCw size={13} />}
          loading={loading}
          onPress={() => void load()}
        >
          {t("workspace.env.manualRefresh")}
        </ModernButton>
      </div>

      <div className="flex-1 min-h-0 overflow-y-auto p-5 flex flex-col gap-5">
        {/* Top Row: Action Needed + Platform Services */}
        <div className="grid grid-cols-1 xl:grid-cols-2 gap-5">
          {/* Action Needed */}
          <section
            className="rounded-[6px] border p-4 flex flex-col gap-3"
            style={{ background: "var(--er-canvas)", borderColor: "var(--er-line)" }}
          >
            <div className="flex items-center justify-between gap-2">
              <h2 className="text-[14px] font-semibold m-0">
                {t("workspace.overview.pendingTitle")} ({pending.length})
              </h2>
              <ModernButton
                size="sm"
                variant="ghost"
                icon={<ArrowRight size={13} />}
                onPress={() => onNavigateModule("approvals")}
              >
                {t("workspace.overview.viewAllApprovals")}
              </ModernButton>
            </div>

            {pending.length === 0 ? (
              <div className="py-6 text-center text-[13px]" style={{ color: "var(--er-text-2)" }}>
                {t("workspace.overview.noPending")}
              </div>
            ) : (
              <div className="flex flex-col divide-y" style={{ borderColor: "var(--er-line)" }}>
                {pending.map((req) => (
                  <button
                    key={req.id}
                    type="button"
                    onClick={() => onNavigateModule("approvals", { approvalId: req.id })}
                    className="py-2.5 px-2 -mx-2 rounded-[4px] border-0 bg-transparent hover:bg-[var(--er-subtle)] flex items-center justify-between gap-3 text-left cursor-pointer"
                    style={{ color: "var(--er-text)" }}
                  >
                    <div className="min-w-0">
                      <div className="text-[13px] font-medium truncate">
                        {req.summary || req.actionType}
                      </div>
                      <div className="text-[12px] er-mono" style={{ color: "var(--er-text-3)" }}>
                        {req.ontology} · {req.id}
                      </div>
                    </div>
                    <span className="text-[12px] er-mono shrink-0" style={{ color: req.expiresAt ? "var(--er-warn)" : "var(--er-text-3)" }}>
                      {req.expiresAt ? new Date(req.expiresAt).toLocaleDateString() : t("workspace.approvals.noDeadline")}
                    </span>
                  </button>
                ))}
              </div>
            )}
          </section>

          {/* Platform Services Health */}
          <section
            className="rounded-[6px] border p-4 flex flex-col gap-3"
            style={{ background: "var(--er-canvas)", borderColor: "var(--er-line)" }}
            data-testid="overview-services-panel"
          >
            <div className="flex items-center justify-between gap-2">
              <div className="flex items-center gap-2">
                <h2 className="text-[14px] font-semibold m-0">{t("workspace.overview.servicesTitle")}</h2>
                {(() => {
                  const totalCount = SERVICE_NAMES.length;
                  const okCount = SERVICE_NAMES.filter((s) => health[s.probeKey]?.ok).length;
                  const ratioLabel = healthProbed ? `${okCount}/${totalCount}` : "—";
                  const statusText = !healthProbed
                    ? t("overview.serviceChecking")
                    : okCount === totalCount
                      ? isEn
                        ? "All Healthy"
                        : "全部正常"
                      : isEn
                        ? "Attention"
                        : "需关注";
                  return (
                    <span
                      data-testid="overview-health-summary"
                      className="inline-flex items-center gap-1.5 text-[12px] er-mono"
                    >
                      <StatusIndicator
                        tone={!healthProbed ? "neutral" : okCount === totalCount ? "ok" : "warn"}
                        label={`${ratioLabel} · ${statusText}`}
                      />
                    </span>
                  );
                })()}
              </div>
              <ModernButton
                size="sm"
                variant="ghost"
                onPress={() => onNavigateModule("platform-monitor")}
              >
                {t("workspace.modules.platform-monitor")}
              </ModernButton>
            </div>
            <div className="grid grid-cols-1 sm:grid-cols-2 gap-2">
              {SERVICE_NAMES.map((svc) => {
                const probe = health[svc.probeKey];
                const isOk = probe ? probe.ok : undefined;
                return (
                  <div
                    key={svc.id}
                    data-testid={`service-health-${svc.id}`}
                    className="px-3 py-2 rounded-[4px] border flex items-center justify-between gap-2"
                    style={{ borderColor: "var(--er-line)", background: "var(--er-subtle)" }}
                  >
                    <span className="text-[12px] font-medium truncate">{isEn ? svc.en : svc.zh}</span>
                    <div className="flex items-center gap-2 shrink-0">
                      {probe && (
                        <span className="text-[11px] er-mono" style={{ color: "var(--er-text-3)" }}>
                          {probe.latencyMs} ms
                        </span>
                      )}
                      <StatusIndicator
                        tone={isOk === undefined ? "neutral" : isOk ? "ok" : "danger"}
                        label={
                          isOk === undefined
                            ? "—"
                            : isOk
                              ? t("workspace.overview.serviceOnline")
                              : t("workspace.overview.serviceOffline")
                        }
                      />
                    </div>
                  </div>
                );
              })}
            </div>
          </section>
        </div>

        {/* My Ontologies */}
        <section
          className="rounded-[6px] border p-4 flex flex-col gap-3"
          style={{ background: "var(--er-canvas)", borderColor: "var(--er-line)" }}
        >
          <h2 className="text-[14px] font-semibold m-0">{t("workspace.overview.ontologiesTitle")}</h2>
          {ontologies.length === 0 ? (
            <EmptyStateView
              kind="empty"
              title={t("workspace.overview.noOntologies")}
              description={t("workspace.overview.subtitle")}
            />
          ) : (
            <div className="grid grid-cols-1 md:grid-cols-3 gap-3">
              {ontologies.map((ont) => {
                const active = ont.apiName === session.ontology;
                return (
                  <div
                    key={ont.apiName}
                    className="p-3.5 rounded-[6px] border flex flex-col justify-between gap-3"
                    style={{
                      borderColor: active ? "var(--er-accent)" : "var(--er-line)",
                      background: active ? "var(--er-accent-bg)" : "var(--er-subtle)",
                    }}
                  >
                    <div className="flex items-start justify-between gap-2">
                      <div className="min-w-0">
                        <div className="flex items-center gap-1.5 font-semibold text-[13px] truncate">
                          <Layers size={14} style={{ color: "var(--er-accent)" }} aria-hidden="true" />
                          <span className="truncate">
                            {resolveOntologyName(ont.apiName, ont.displayName, undefined, locale)}
                          </span>
                        </div>
                        <div className="mt-0.5 text-[12px] er-mono" style={{ color: "var(--er-text-2)" }}>
                          {ont.apiName} · {t("workspace.overview.versionLabel", { version: ont.activeVersion })}
                        </div>
                      </div>
                    </div>
                    <div className="flex justify-end">
                      <ModernButton
                        size="sm"
                        variant={active ? "primary" : "secondary"}
                        onPress={() =>
                          onNavigateModule("object-explorer", { ontology: ont.apiName, branchMain: true })
                        }
                      >
                        {t("workspace.overview.enterOntology")}
                      </ModernButton>
                    </div>
                  </div>
                );
              })}
            </div>
          )}
        </section>

        {/* Recent Actions */}
        <section
          className="rounded-[6px] border p-4 flex flex-col gap-3"
          style={{ background: "var(--er-canvas)", borderColor: "var(--er-line)" }}
        >
          <h2 className="text-[14px] font-semibold m-0">{t("workspace.overview.recentActionsTitle")}</h2>
          <DataTable
            aria-label={t("workspace.overview.recentActionsTitle")}
            rows={recentRuns}
            rowKey={(r) => r.actionRid}
            emptyState={
              <div className="py-6 text-center text-[13px]" style={{ color: "var(--er-text-2)" }}>
                {t("workspace.overview.noRecentActions")}
              </div>
            }
            columns={[
              {
                key: "action",
                header: t("workspace.overview.colAction"),
                render: (r) => <span className="er-mono font-medium">{r.actionType}</span>,
              },
              {
                key: "actor",
                header: t("workspace.overview.colActor"),
                width: "140px",
                render: (r) => <span className="er-mono">{r.actorId || "—"}</span>,
              },
              {
                key: "status",
                header: t("workspace.overview.colStatus"),
                width: "130px",
                render: (r) => (
                  <StatusIndicator
                    tone={r.status === "APPLIED" ? "ok" : r.status === "FAILED" ? "danger" : "warn"}
                    label={r.status}
                  />
                ),
              },
              {
                key: "time",
                header: t("workspace.overview.colTime"),
                width: "170px",
                numeric: true,
                render: (r) => (r.createdAt ? new Date(r.createdAt).toLocaleString() : "—"),
              },
            ]}
          />
        </section>
      </div>
    </div>
  );
}
