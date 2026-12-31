import { AlertTriangle, Plus, RefreshCw, ShieldCheck, Trash2, Zap } from "lucide-react";
import { useCallback, useEffect, useState } from "react";
import { useTranslation } from "react-i18next";
import {
  deleteFinOpsBudget,
  evaluateFinOpsBudgets,
  listFinOpsBudgetAlerts,
  listFinOpsBudgets,
  updateFinOpsBudget,
  upsertFinOpsBudget,
  type SessionConfig,
} from "../api";
import {
  Badge,
  Button,
  Callout,
  Card,
  CardBody,
  CardHeader,
  FieldLabel,
  Input,
  Modal,
  Select,
  useToast,
} from "../design-system";
import { translateApiError } from "../i18n/ontology";
import type { FinOpsBudget, FinOpsBudgetAlert } from "../types";

export interface FinOpsBudgetsPanelProps {
  session: SessionConfig;
}

export function FinOpsBudgetsPanel({ session }: FinOpsBudgetsPanelProps) {
  const { t } = useTranslation();
  const { toast } = useToast();

  const [budgets, setBudgets] = useState<FinOpsBudget[]>([]);
  const [alerts, setAlerts] = useState<FinOpsBudgetAlert[]>([]);
  const [loading, setLoading] = useState(false);
  const [evaluating, setEvaluating] = useState(false);
  const [error, setError] = useState("");

  const [createOpen, setCreateOpen] = useState(false);
  const [form, setForm] = useState({
    name: "",
    scopeKind: "ORGANIZATION",
    scopeId: "*",
    period: "DAILY",
    metric: "AI_COST_CNY",
    limitValue: "50",
    warnPercent: "80",
    enforcementMode: "HARD_CAP",
  });

  const [overrideTarget, setOverrideTarget] = useState<FinOpsBudget | null>(null);
  const [overrideLimit, setOverrideLimit] = useState("");
  const [overrideHours, setOverrideHours] = useState("4");
  const [overrideJust, setOverrideJust] = useState("");

  const load = useCallback(async () => {
    setLoading(true);
    setError("");
    try {
      const [bList, aList] = await Promise.all([
        listFinOpsBudgets(session),
        listFinOpsBudgetAlerts(session, 50),
      ]);
      setBudgets(bList);
      setAlerts(aList);
    } catch (e) {
      setError(translateApiError(e, t));
    } finally {
      setLoading(false);
    }
  }, [session, t]);

  useEffect(() => {
    void load();
  }, [load]);

  const handleEvaluate = async () => {
    setEvaluating(true);
    setError("");
    try {
      const res = await evaluateFinOpsBudgets(session);
      toast(
        t("finopsBudgets.toastEvaluated", { count: res.evaluated, alerts: res.newAlerts }),
        { tone: res.breachedCount > 0 ? "warning" : "success" },
      );
      await load();
    } catch (e) {
      setError(translateApiError(e, t));
    } finally {
      setEvaluating(false);
    }
  };

  const handleCreate = async () => {
    const limitNum = Number(form.limitValue);
    const warnNum = Number(form.warnPercent);
    if (!form.name.trim() || !Number.isFinite(limitNum) || limitNum <= 0) return;
    setError("");
    try {
      await upsertFinOpsBudget(session, {
        name: form.name.trim(),
        scopeKind: form.scopeKind,
        scopeId: form.scopeId.trim() || "*",
        period: form.period,
        metric: form.metric,
        limitValue: limitNum,
        warnPercent: Number.isFinite(warnNum) ? warnNum : 80,
        enforcementMode: form.enforcementMode,
        enabled: true,
      });
      toast(t("finopsBudgets.toastSaved"), { tone: "success" });
      setCreateOpen(false);
      setForm({ ...form, name: "" });
      await load();
    } catch (e) {
      setError(translateApiError(e, t));
    }
  };

  const handleApplyOverride = async () => {
    if (!overrideTarget) return;
    const limitNum = Number(overrideLimit);
    const hrs = Number(overrideHours) || 2;
    if (!Number.isFinite(limitNum) || limitNum <= 0) return;
    setError("");
    try {
      const expiresAt = new Date(Date.now() + hrs * 3600 * 1000).toISOString();
      await updateFinOpsBudget(session, overrideTarget.id, {
        overrideLimitValue: limitNum,
        overrideExpiresAt: expiresAt,
        overrideJustification: overrideJust.trim(),
      });
      toast(t("finopsBudgets.toastOverrideSaved"), { tone: "success" });
      setOverrideTarget(null);
      setOverrideJust("");
      await load();
    } catch (e) {
      setError(translateApiError(e, t));
    }
  };

  return (
    <div className="flex flex-col gap-4" data-testid="finops-budgets-panel">
      <Card className="overflow-hidden">
        <CardHeader
          title={
            <>
              <ShieldCheck size={15} style={{ color: "var(--accent)" }} />
              {t("finopsBudgets.panelTitle")}
            </>
          }
          subtitle={t("finopsBudgets.panelSubtitle")}
          action={
            <div className="flex items-center gap-2">
              <Button
                size="sm"
                icon={<RefreshCw size={12} className={loading ? "animate-spin" : ""} />}
                onClick={() => void load()}
              >
                {t("common.refresh")}
              </Button>
              <Button
                size="sm"
                icon={<Zap size={12} />}
                loading={evaluating}
                onClick={() => void handleEvaluate()}
                data-testid="finops-evaluate-budgets-btn"
              >
                {t("finopsBudgets.evaluateNowBtn")}
              </Button>
              <Button
                size="sm"
                variant="primary"
                icon={<Plus size={12} />}
                onClick={() => setCreateOpen(true)}
                data-testid="finops-create-budget-btn"
              >
                {t("finopsBudgets.createBtn")}
              </Button>
            </div>
          }
        />
        <CardBody className="flex flex-col gap-3">
          {error && <Callout tone="danger">{error}</Callout>}

          {budgets.length === 0 ? (
            <div className="py-6 text-center text-[12.5px]" style={{ color: "var(--text-muted)" }}>
              {t("finopsBudgets.emptyBudgets")}
            </div>
          ) : (
            <div className="grid grid-cols-1 lg:grid-cols-2 gap-3" data-testid="finops-budgets-list">
              {budgets.map((b) => {
                const pct = Math.min(100, Math.round(b.utilizationRatio * 100));
                const barColor =
                  b.status === "BREACHED"
                    ? "var(--danger, #ef4444)"
                    : b.status === "WARN"
                      ? "var(--warning, #f59e0b)"
                      : "var(--accent)";
                return (
                  <div
                    key={b.id}
                    className="rounded-lg border p-3 flex flex-col gap-2"
                    style={{
                      borderColor: "var(--border-subtle)",
                      background: "var(--bg-surface-muted)",
                    }}
                  >
                    <div className="flex items-start justify-between gap-2">
                      <div className="min-w-0">
                        <div className="font-semibold text-[13px] truncate">{b.name}</div>
                        <div className="text-[11.5px] font-mono-num" style={{ color: "var(--text-muted)" }}>
                          {b.scopeKind}:{b.scopeId} · {b.period} ({b.periodKey}) · {b.metric}
                        </div>
                      </div>
                      <div className="flex items-center gap-1.5 shrink-0">
                        <Badge tone={b.enforcementMode === "HARD_CAP" ? "red" : "amber"} mono>
                          {b.enforcementMode}
                        </Badge>
                        <Badge
                          tone={
                            b.status === "BREACHED"
                              ? "red"
                              : b.status === "WARN"
                                ? "amber"
                                : "green"
                          }
                          mono
                        >
                          {b.status}
                        </Badge>
                      </div>
                    </div>

                    <div className="flex items-center justify-between text-[12px] font-mono-num">
                      <span>
                        {b.usedValue.toLocaleString()} / {b.effectiveLimit.toLocaleString()}
                      </span>
                      <span className="font-semibold">{(b.utilizationRatio * 100).toFixed(1)}%</span>
                    </div>
                    <div
                      className="h-2 rounded-full overflow-hidden"
                      style={{ background: "var(--border-subtle)" }}
                    >
                      <div
                        className="h-full rounded-full transition-all"
                        style={{ width: `${pct}%`, background: barColor }}
                      />
                    </div>

                    {b.overrideActive && (
                      <div className="flex items-center gap-1.5 text-[11px]">
                        <Badge tone="blue">{t("finopsBudgets.overrideActiveBadge")}</Badge>
                        <span style={{ color: "var(--text-muted)" }}>
                          {b.overrideJustification}
                        </span>
                      </div>
                    )}

                    <div className="flex items-center justify-end gap-2 pt-1">
                      <Button
                        size="xs"
                        onClick={() => {
                          setOverrideTarget(b);
                          setOverrideLimit(String(Math.max(b.effectiveLimit * 2, b.usedValue + 10)));
                          setOverrideJust("");
                        }}
                      >
                        {t("finopsBudgets.overrideBtn")}
                      </Button>
                      {b.overrideActive && (
                        <Button
                          size="xs"
                          variant="ghost"
                          onClick={async () => {
                            try {
                              await updateFinOpsBudget(session, b.id, { clearOverride: true });
                              await load();
                            } catch (e) {
                              setError(translateApiError(e, t));
                            }
                          }}
                        >
                          {t("finopsBudgets.clearOverrideBtn")}
                        </Button>
                      )}
                      <Button
                        size="xs"
                        variant="ghost"
                        icon={<Trash2 size={12} />}
                        onClick={async () => {
                          try {
                            await deleteFinOpsBudget(session, b.id);
                            toast(t("finopsBudgets.toastDeleted"), { tone: "warning" });
                            await load();
                          } catch (e) {
                            setError(translateApiError(e, t));
                          }
                        }}
                      >
                        {t("finopsBudgets.deleteBtn")}
                      </Button>
                    </div>
                  </div>
                );
              })}
            </div>
          )}

          {/* Deduplicated Alert Ledger */}
          <div className="pt-2 border-t" style={{ borderColor: "var(--border-subtle)" }}>
            <div className="text-[12.5px] font-semibold mb-2 flex items-center gap-1.5">
              <AlertTriangle size={13} style={{ color: "var(--warning, #f59e0b)" }} />
              {t("finopsBudgets.alertsTitle")} ({alerts.length})
            </div>
            {alerts.length === 0 ? (
              <div className="text-[12px] py-3" style={{ color: "var(--text-muted)" }}>
                {t("finopsBudgets.emptyAlerts")}
              </div>
            ) : (
              <div className="overflow-x-auto">
                <table className="console-table" data-testid="finops-budget-alerts-table">
                  <thead>
                    <tr>
                      <th>{t("finopsBudgets.nameLabel")}</th>
                      <th>{t("finopsBudgets.periodLabel")}</th>
                      <th>{t("finopsBudgets.metricLabel")}</th>
                      <th>{t("finopsBudgets.severityLabel")}</th>
                      <th className="text-right">{t("finopsBudgets.usageLimitLabel")}</th>
                    </tr>
                  </thead>
                  <tbody>
                    {alerts.map((al) => (
                      <tr key={al.id}>
                        <td className="font-medium text-[12px]">{al.budgetName || al.budgetId}</td>
                        <td className="font-mono-num text-[12px]">{al.periodKey}</td>
                        <td className="font-mono-num text-[12px]">{al.metric || "—"}</td>
                        <td>
                          <Badge tone={al.severity === "BREACH" ? "red" : "amber"} mono>
                            {al.severity}
                          </Badge>
                        </td>
                        <td className="text-right font-mono-num text-[12px]">
                          {al.usedValue.toLocaleString()} / {al.limitValue.toLocaleString()} (
                          {(al.utilizationRatio * 100).toFixed(1)}%)
                        </td>
                      </tr>
                    ))}
                  </tbody>
                </table>
              </div>
            )}
          </div>
        </CardBody>
      </Card>

      <Modal
        open={createOpen}
        onClose={() => setCreateOpen(false)}
        title={t("finopsBudgets.createBtn")}
        width={560}
      >
        <div className="flex flex-col gap-3">
          <div>
            <FieldLabel>{t("finopsBudgets.nameLabel")}</FieldLabel>
            <Input
              value={form.name}
              placeholder={t("finopsBudgets.namePlaceholder")}
              onChange={(e) => setForm({ ...form, name: e.target.value })}
              className="w-full"
            />
          </div>
          <div className="grid grid-cols-2 gap-3">
            <div>
              <FieldLabel>{t("finopsBudgets.scopeKindLabel")}</FieldLabel>
              <Select
                value={form.scopeKind}
                onChange={(e) => setForm({ ...form, scopeKind: e.target.value })}
                className="w-full"
              >
                <option value="ORGANIZATION">ORGANIZATION</option>
                <option value="ONTOLOGY">ONTOLOGY</option>
                <option value="AGENT_TYPE">AGENT_TYPE</option>
                <option value="PIPELINE">PIPELINE</option>
              </Select>
            </div>
            <div>
              <FieldLabel>{t("finopsBudgets.scopeIdLabel")}</FieldLabel>
              <Input
                value={form.scopeId}
                onChange={(e) => setForm({ ...form, scopeId: e.target.value })}
                className="w-full"
              />
            </div>
          </div>
          <div className="grid grid-cols-2 gap-3">
            <div>
              <FieldLabel>{t("finopsBudgets.periodLabel")}</FieldLabel>
              <Select
                value={form.period}
                onChange={(e) => setForm({ ...form, period: e.target.value })}
                className="w-full"
              >
                <option value="DAILY">DAILY</option>
                <option value="MONTHLY">MONTHLY</option>
              </Select>
            </div>
            <div>
              <FieldLabel>{t("finopsBudgets.metricLabel")}</FieldLabel>
              <Select
                value={form.metric}
                onChange={(e) => setForm({ ...form, metric: e.target.value })}
                className="w-full"
              >
                <option value="AI_COST_CNY">AI_COST_CNY</option>
                <option value="API_CALLS">API_CALLS</option>
                <option value="PIPELINE_DURATION_MS">PIPELINE_DURATION_MS</option>
                <option value="COMPUTE_SECONDS">COMPUTE_SECONDS</option>
              </Select>
            </div>
          </div>
          <div className="grid grid-cols-3 gap-3">
            <div>
              <FieldLabel>{t("finopsBudgets.limitLabel")}</FieldLabel>
              <Input
                type="number"
                value={form.limitValue}
                onChange={(e) => setForm({ ...form, limitValue: e.target.value })}
                className="w-full"
              />
            </div>
            <div>
              <FieldLabel>{t("finopsBudgets.warnPctLabel")}</FieldLabel>
              <Input
                type="number"
                value={form.warnPercent}
                onChange={(e) => setForm({ ...form, warnPercent: e.target.value })}
                className="w-full"
              />
            </div>
            <div>
              <FieldLabel>{t("finopsBudgets.modeLabel")}</FieldLabel>
              <Select
                value={form.enforcementMode}
                onChange={(e) => setForm({ ...form, enforcementMode: e.target.value })}
                className="w-full"
              >
                <option value="WARN_ONLY">{t("finopsBudgets.modeWarnOnly")}</option>
                <option value="HARD_CAP">{t("finopsBudgets.modeHardCap")}</option>
              </Select>
            </div>
          </div>
          <div className="flex justify-end gap-2 pt-2">
            <Button onClick={() => setCreateOpen(false)}>{t("common.cancel")}</Button>
            <Button variant="primary" onClick={() => void handleCreate()}>
              {t("finopsBudgets.createBtn")}
            </Button>
          </div>
        </div>
      </Modal>

      <Modal
        open={Boolean(overrideTarget)}
        onClose={() => setOverrideTarget(null)}
        title={t("finopsBudgets.overrideModalTitle")}
        width={480}
      >
        <div className="flex flex-col gap-3">
          <div className="grid grid-cols-2 gap-3">
            <div>
              <FieldLabel>{t("finopsBudgets.overrideLimitLabel")}</FieldLabel>
              <Input
                type="number"
                value={overrideLimit}
                onChange={(e) => setOverrideLimit(e.target.value)}
                className="w-full"
              />
            </div>
            <div>
              <FieldLabel>{t("finopsBudgets.overrideHoursLabel")}</FieldLabel>
              <Input
                type="number"
                value={overrideHours}
                onChange={(e) => setOverrideHours(e.target.value)}
                className="w-full"
              />
            </div>
          </div>
          <div>
            <FieldLabel>{t("finopsBudgets.overrideJustLabel")}</FieldLabel>
            <Input
              value={overrideJust}
              onChange={(e) => setOverrideJust(e.target.value)}
              className="w-full"
            />
          </div>
          <div className="flex justify-end gap-2 pt-2">
            <Button onClick={() => setOverrideTarget(null)}>{t("common.cancel")}</Button>
            <Button
              variant="primary"
              disabled={overrideJust.trim().length < 8}
              onClick={() => void handleApplyOverride()}
            >
              {t("finopsBudgets.overrideConfirmBtn")}
            </Button>
          </div>
        </div>
      </Modal>
    </div>
  );
}
