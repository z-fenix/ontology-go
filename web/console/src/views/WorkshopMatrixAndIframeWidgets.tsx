import { CheckCircle2, Layers, Lock, RefreshCw, Send, ShieldAlert, Trophy, XCircle } from "lucide-react";
import { useCallback, useEffect, useMemo, useRef, useState } from "react";
import { useTranslation } from "react-i18next";
import {
  aggregateObjects,
  applyAction,
  searchObjects,
  transitionScenario,
  type SessionConfig,
} from "../api";
import { Badge, Button, Callout, Card, CardBody, CardHeader, Spinner, useToast } from "../design-system";
import type {
  CompiledOntology,
  ScenarioMeta,
  WorkshopAppSpec,
  WorkshopScenarioMetricSpec,
  WorkshopWidgetSpec,
} from "../types";

export interface ScenarioMatrixWidgetProps {
  ontology: CompiledOntology;
  appSpec: WorkshopAppSpec;
  session: SessionConfig;
  widget: WorkshopWidgetSpec;
  title: string;
  scenarios: ScenarioMeta[];
  refreshTick: number;
  onScenarioSubmitted?: () => void;
}

interface ScenarioColumnResult {
  key: string; // "__baseline__" | scenarioId
  label: string;
  status: string;
  scenarioId?: string;
  values: Record<string, number>;
  constraintsPassed: Record<string, boolean>;
  allConstraintsMet: boolean;
  weightedScore: number;
}

function checkMetricConstraint(value: number, m: WorkshopScenarioMetricSpec): boolean {
  if (!m.constraintOp || m.constraintValue === undefined) return true;
  const target = m.constraintValue;
  switch (m.constraintOp) {
    case "eq":
      return Math.abs(value - target) < 1e-9;
    case "ne":
      return Math.abs(value - target) >= 1e-9;
    case "gt":
      return value > target;
    case "gte":
      return value >= target;
    case "lt":
      return value < target;
    case "lte":
      return value <= target;
    default:
      return true;
  }
}

export function ScenarioMatrixWidget({
  appSpec,
  session,
  widget,
  title,
  scenarios,
  refreshTick,
  onScenarioSubmitted,
}: ScenarioMatrixWidgetProps) {
  const { t } = useTranslation();
  const { toast } = useToast();

  const cfg = widget.scenarioMatrix;
  const maxScenarios = Math.max(2, Math.min(6, cfg?.maxScenarios ?? 4));
  const metrics = cfg?.metrics ?? [];

  const targetVarName = cfg?.objectSetVariable || widget.inputVariable || "";
  const targetVar = useMemo(
    () => (appSpec.variables ?? []).find((v) => v.name === targetVarName),
    [appSpec.variables, targetVarName],
  );
  const objectType = targetVar?.objectType || widget.objectType || "";

  const openScenarios = useMemo(
    () => scenarios.filter((s) => s.status === "OPEN" || s.status === "PENDING_APPROVAL"),
    [scenarios],
  );

  const [selectedIds, setSelectedIds] = useState<string[]>([]);
  const [rawValues, setRawValues] = useState<Record<string, Record<string, number>>>({});
  const [loading, setLoading] = useState(false);
  const [submittingId, setSubmittingId] = useState("");

  useEffect(() => {
    setSelectedIds((prev) => {
      const validPrev = prev.filter((id) => openScenarios.some((s) => s.scenarioId === id));
      if (validPrev.length > 0) return validPrev.slice(0, maxScenarios);
      return openScenarios.slice(0, maxScenarios).map((s) => s.scenarioId);
    });
  }, [openScenarios, maxScenarios]);

  const evaluateMatrix = useCallback(async () => {
    if (!objectType || metrics.length === 0) return;
    setLoading(true);
    try {
      const cols: Array<{ key: string; scenarioId?: string }> = [
        { key: "__baseline__" },
        ...selectedIds.map((id) => ({ key: id, scenarioId: id })),
      ];
      const apiMetrics = metrics.map((m) => ({
        op: m.op || "count",
        field: m.op === "count" ? undefined : m.field,
        name: m.id,
      }));
      const entries = await Promise.all(
        cols.map(async (col) => {
          const colSession: SessionConfig = {
            ...session,
            scenarioId: col.scenarioId ?? "",
          };
          const res = await aggregateObjects(colSession, objectType, {
            metrics: apiMetrics,
          });
          const row = res.groups?.[0]?.metrics ?? {};
          const parsed: Record<string, number> = {};
          for (const m of metrics) {
            const raw = row[m.id];
            parsed[m.id] = typeof raw === "number" ? raw : Number(raw ?? 0) || 0;
          }
          return [col.key, parsed] as const;
        }),
      );
      setRawValues(Object.fromEntries(entries));
    } catch {
      // Keep prior values on transient error
    } finally {
      setLoading(false);
    }
  }, [objectType, metrics, selectedIds, session]);

  useEffect(() => {
    void evaluateMatrix();
  }, [evaluateMatrix, refreshTick]);

  const columns: ScenarioColumnResult[] = useMemo(() => {
    const baseCols = [
      { key: "__baseline__", label: t("workspace.portal.scenarioMatrixBaseline"), status: "BASELINE" },
      ...selectedIds.map((id) => {
        const sc = openScenarios.find((s) => s.scenarioId === id);
        return {
          key: id,
          scenarioId: id,
          label: sc?.name || id,
          status: sc?.status || "OPEN",
        };
      }),
    ];

    const metricRanges: Record<string, { min: number; max: number }> = {};
    for (const m of metrics) {
      const vals = baseCols.map((c) => rawValues[c.key]?.[m.id] ?? 0);
      metricRanges[m.id] = {
        min: vals.length ? Math.min(...vals) : 0,
        max: vals.length ? Math.max(...vals) : 0,
      };
    }

    const totalWeight = metrics.reduce((acc, m) => acc + (m.weight ?? 1), 0) || 1;

    return baseCols.map((col) => {
      const vals = rawValues[col.key] ?? {};
      const constraintsPassed: Record<string, boolean> = {};
      let allMet = true;
      let scoreAcc = 0;

      for (const m of metrics) {
        const v = vals[m.id] ?? 0;
        const ok = checkMetricConstraint(v, m);
        constraintsPassed[m.id] = ok;
        if (!ok) allMet = false;

        const w = m.weight ?? 1;
        const { min, max } = metricRanges[m.id];
        const span = max - min;
        let norm = 1;
        if (m.direction === "minimize") {
          norm = span === 0 ? 1 : (max - v) / span;
        } else if (m.direction === "maximize") {
          norm = span === 0 ? 1 : (v - min) / span;
        } else {
          norm = 0.5;
        }
        scoreAcc += (w / totalWeight) * norm * 100;
      }

      return {
        ...col,
        values: vals,
        constraintsPassed,
        allConstraintsMet: allMet,
        weightedScore: Number(scoreAcc.toFixed(1)),
      };
    });
  }, [selectedIds, openScenarios, rawValues, metrics, t]);

  const bestScenario = useMemo(() => {
    const candidates = columns.filter((c) => c.scenarioId && c.allConstraintsMet);
    if (candidates.length === 0) return null;
    return candidates.reduce((best, cur) => (cur.weightedScore > best.weightedScore ? cur : best), candidates[0]);
  }, [columns]);

  const handleSubmitBest = async () => {
    if (!bestScenario?.scenarioId) return;
    setSubmittingId(bestScenario.scenarioId);
    try {
      await transitionScenario(session, bestScenario.scenarioId, "propose");
      toast(t("workspace.portal.scenarioMatrixSubmittedToast", { name: bestScenario.label }), { tone: "success" });
      onScenarioSubmitted?.();
    } catch (e) {
      toast((e as Error).message, { tone: "danger" });
    } finally {
      setSubmittingId("");
    }
  };

  const toggleScenario = (id: string) => {
    setSelectedIds((prev) => {
      if (prev.includes(id)) return prev.filter((x) => x !== id);
      if (prev.length >= maxScenarios) return [...prev.slice(1), id];
      return [...prev, id];
    });
  };

  return (
    <div data-testid="workshop-scenario-matrix">
      <Card>
        <CardHeader
          title={
            <span className="flex items-center gap-2">
              <Layers size={14} style={{ color: "var(--accent)" }} />
              {title || t("workspace.portal.scenarioMatrixTitle")}
            </span>
          }
          action={
            <div className="flex items-center gap-2">
              <Button size="xs" icon={<RefreshCw size={11} />} loading={loading} onClick={() => void evaluateMatrix()} />
              {cfg?.allowSubmitBest && bestScenario?.scenarioId && (
                <Button
                  size="xs"
                  variant="primary"
                  icon={<Send size={11} />}
                  loading={submittingId === bestScenario.scenarioId}
                  onClick={() => void handleSubmitBest()}
                  data-testid="scenario-matrix-submit-best-btn"
                >
                  {t("workspace.portal.scenarioMatrixSubmitBest")}
                </Button>
              )}
            </div>
          }
        />
        <CardBody className="flex flex-col gap-3">
          {openScenarios.length > 0 && (
            <div className="flex flex-wrap items-center gap-1.5">
              <span className="text-[11.5px] mr-1" style={{ color: "var(--text-muted)" }}>
                {t("workspace.portal.scenarioMatrixAddScenario")}:
              </span>
              {openScenarios.map((sc) => {
                const active = selectedIds.includes(sc.scenarioId);
                return (
                  <button
                    key={sc.scenarioId}
                    type="button"
                    onClick={() => toggleScenario(sc.scenarioId)}
                    className="px-2 py-0.5 rounded border text-[11.5px] cursor-pointer"
                    style={{
                      borderColor: active ? "var(--accent)" : "var(--border-subtle)",
                      background: active ? "var(--accent-soft)" : "var(--bg-surface-muted)",
                      color: active ? "var(--accent)" : "var(--text-secondary)",
                    }}
                  >
                    {sc.name}
                  </button>
                );
              })}
            </div>
          )}

          {loading && Object.keys(rawValues).length === 0 ? (
            <div className="py-6 text-center">
              <Spinner />
            </div>
          ) : (
            <div className="overflow-x-auto">
              <table className="w-full text-[12px] border-collapse">
                <thead>
                  <tr style={{ borderBottom: "1px solid var(--border-subtle)" }}>
                    <th className="text-left py-2 px-2.5 font-semibold" style={{ color: "var(--text-muted)" }}>
                      KPI
                    </th>
                    {columns.map((col) => {
                      const isBest = bestScenario?.key === col.key;
                      return (
                        <th
                          key={col.key}
                          className="text-left py-2 px-2.5 font-semibold"
                          style={{
                            background: isBest ? "var(--accent-soft)" : "transparent",
                            color: "var(--text-primary)",
                          }}
                        >
                          <div className="flex items-center gap-1.5">
                            <span>{col.label}</span>
                            {isBest && (
                              <Badge tone="green">
                                <Trophy size={10} className="inline mr-1" />
                                {t("workspace.portal.scenarioMatrixBestBadge")}
                              </Badge>
                            )}
                          </div>
                        </th>
                      );
                    })}
                  </tr>
                </thead>
                <tbody>
                  {metrics.map((m) => (
                    <tr key={m.id} style={{ borderBottom: "1px solid var(--border-subtle)" }}>
                      <td className="py-2 px-2.5 font-medium">
                        <div>{m.label}</div>
                        <div className="text-[10.5px] font-mono-num" style={{ color: "var(--text-muted)" }}>
                          {m.op}{m.field ? `(${m.field})` : ""}{m.constraintOp ? ` · ${m.constraintOp} ${m.constraintValue}` : ""}
                        </div>
                      </td>
                      {columns.map((col) => {
                        const val = col.values[m.id] ?? 0;
                        const passed = col.constraintsPassed[m.id] !== false;
                        return (
                          <td key={`${m.id}-${col.key}`} className="py-2 px-2.5 font-mono-num">
                            <div className="flex items-center gap-1.5">
                              <span>
                                {Number.isInteger(val) ? val : val.toFixed(2)}
                                {m.unit ? ` ${m.unit}` : ""}
                              </span>
                              {m.constraintOp && (
                                passed ? (
                                  <CheckCircle2 size={12} style={{ color: "#10b981" }} aria-label={t("workspace.portal.scenarioMatrixPass")} />
                                ) : (
                                  <XCircle size={12} style={{ color: "#ef4444" }} aria-label={t("workspace.portal.scenarioMatrixFail")} />
                                )
                              )}
                            </div>
                          </td>
                        );
                      })}
                    </tr>
                  ))}
                  <tr style={{ background: "var(--bg-surface-muted)" }}>
                    <td className="py-2 px-2.5 font-semibold">{t("workspace.portal.scenarioMatrixScore")}</td>
                    {columns.map((col) => (
                      <td key={`score-${col.key}`} className="py-2 px-2.5 font-mono-num font-bold">
                        <Badge tone={col.allConstraintsMet ? "green" : "red"} mono>
                          {col.weightedScore.toFixed(1)} / 100
                        </Badge>
                      </td>
                    ))}
                  </tr>
                </tbody>
              </table>
            </div>
          )}
        </CardBody>
      </Card>
    </div>
  );
}

export interface SandboxedCustomIframeWidgetProps {
  ontology: CompiledOntology;
  appSpec: WorkshopAppSpec;
  session: SessionConfig;
  widget: WorkshopWidgetSpec;
  title: string;
  variables: Record<string, unknown>;
  setVariable: (name: string, value: unknown) => void;
  onStageAction?: (actionType: string, parameters: Record<string, unknown>) => Promise<void>;
  refreshAll: () => void;
}

export function SandboxedCustomIframeWidget({
  ontology,
  appSpec,
  session,
  widget,
  title,
  variables,
  setVariable,
  onStageAction,
  refreshAll,
}: SandboxedCustomIframeWidgetProps) {
  const { t } = useTranslation();
  const iframeRef = useRef<HTMLIFrameElement>(null);
  const cfg = widget.customIframe!;
  const [blockedNotice, setBlockedNotice] = useState("");

  const allowedInputs = useMemo(() => new Set(cfg.inputVariables ?? []), [cfg.inputVariables]);
  const allowedWrites = useMemo(() => new Set(cfg.writableVariables ?? []), [cfg.writableVariables]);
  const allowedActions = useMemo(() => new Set(cfg.allowedActions ?? []), [cfg.allowedActions]);

  const inputStatePayload = useMemo(() => {
    const filtered: Record<string, unknown> = {};
    for (const k of allowedInputs) {
      filtered[k] = variables[k];
    }
    return {
      ontology: ontology.apiName,
      appName: appSpec.apiName,
      widgetId: widget.id,
      variables: filtered,
    };
  }, [allowedInputs, variables, ontology.apiName, appSpec.apiName, widget.id]);

  // Push read-only inputVariables state into the sandboxed iframe (NEVER includes JWT/session credentials)
  const postHostState = useCallback(() => {
    try {
      iframeRef.current?.contentWindow?.postMessage(
        { type: "ONTO_HOST_STATE", payload: inputStatePayload },
        "*",
      );
    } catch {
      // ignore cross-origin postMessage errors before load
    }
  }, [inputStatePayload]);

  useEffect(() => {
    postHostState();
  }, [postHostState]);

  useEffect(() => {
    const onMessage = async (event: MessageEvent) => {
      if (iframeRef.current?.contentWindow && event.source && event.source !== iframeRef.current.contentWindow) {
        return;
      }
      const msg = event.data as {
        type?: string;
        requestId?: string;
        op?: string;
        payload?: Record<string, unknown>;
      } | null;
      if (!msg || msg.type !== "ONTO_PLUGIN_REQUEST" || !msg.requestId || !msg.op) return;

      const reply = (ok: boolean, data?: unknown, error?: string) => {
        try {
          (event.source as WindowProxy | null)?.postMessage(
            { type: "ONTO_HOST_RESPONSE", requestId: msg.requestId, ok, data, error },
            "*",
          );
        } catch {
          // ignore
        }
      };

      const payload = msg.payload ?? {};
      if (msg.op === "setVariable") {
        const varName = String(payload.name ?? "");
        if (!allowedWrites.has(varName)) {
          const errMsg = `Variable "${varName}" is not in writableVariables allowlist`;
          setBlockedNotice(t("workspace.portal.sandboxIframeBlocked", { op: `setVariable(${varName})` }));
          reply(false, undefined, errMsg);
          return;
        }
        setVariable(varName, payload.value);
        reply(true, { updated: varName });
        return;
      }

      if (msg.op === "runAction") {
        const act = String(payload.actionType ?? "");
        if (!allowedActions.has(act)) {
          const errMsg = `Action "${act}" is not in allowedActions allowlist`;
          setBlockedNotice(t("workspace.portal.sandboxIframeBlocked", { op: `runAction(${act})` }));
          reply(false, undefined, errMsg);
          return;
        }
        try {
          const res = await applyAction(session, act, (payload.parameters as Record<string, unknown>) ?? {});
          refreshAll();
          reply(true, res);
        } catch (e) {
          reply(false, undefined, (e as Error).message);
        }
        return;
      }

      if (msg.op === "stageAction") {
        const act = String(payload.actionType ?? "");
        if (!cfg.allowStageAction || !allowedActions.has(act)) {
          const errMsg = `stageAction("${act}") is not permitted by customIframe policy`;
          setBlockedNotice(t("workspace.portal.sandboxIframeBlocked", { op: `stageAction(${act})` }));
          reply(false, undefined, errMsg);
          return;
        }
        try {
          await onStageAction?.(act, (payload.parameters as Record<string, unknown>) ?? {});
          reply(true, { staged: act });
        } catch (e) {
          reply(false, undefined, (e as Error).message);
        }
        return;
      }

      if (msg.op === "queryObjects") {
        if (!cfg.allowQueryObjects) {
          const errMsg = "queryObjects is disabled for this customIframe widget";
          setBlockedNotice(t("workspace.portal.sandboxIframeBlocked", { op: "queryObjects" }));
          reply(false, undefined, errMsg);
          return;
        }
        const otName = String(payload.objectType ?? "");
        try {
          const page = await searchObjects(session, otName, {
            pageSize: Math.min(50, Number(payload.pageSize ?? 20) || 20),
            where: payload.where as Record<string, unknown> | undefined,
          });
          reply(true, page);
        } catch (e) {
          reply(false, undefined, (e as Error).message);
        }
        return;
      }

      reply(false, undefined, `Unsupported bridge op "${msg.op}"`);
    };

    window.addEventListener("message", onMessage);
    return () => window.removeEventListener("message", onMessage);
  }, [allowedWrites, allowedActions, cfg.allowStageAction, cfg.allowQueryObjects, session, setVariable, onStageAction, refreshAll, t]);

  return (
    <div data-testid="workshop-sandboxed-iframe">
      <Card>
        <CardHeader
          title={
            <span className="flex items-center gap-2">
              <Lock size={13} style={{ color: "var(--accent)" }} />
              {title}
            </span>
          }
          action={<Badge tone="ai">{t("workspace.portal.sandboxIframeBadge")}</Badge>}
        />
        <CardBody className="flex flex-col gap-2">
          {blockedNotice && (
            <Callout tone="warning">
              <span className="flex items-center gap-1.5 text-[12px]" data-testid="sandbox-iframe-blocked-notice">
                <ShieldAlert size={13} />
                {blockedNotice}
              </span>
            </Callout>
          )}
          <iframe
            ref={iframeRef}
            title={title}
            src={cfg.iframeUrl}
            sandbox="allow-scripts"
            referrerPolicy="no-referrer"
            onLoad={postHostState}
            style={{
              width: "100%",
              height: `${Math.max(120, Math.min(2400, cfg.height ?? 360))}px`,
              border: "1px solid var(--border-subtle)",
              borderRadius: "6px",
              background: "var(--bg-surface-muted)",
            }}
          />
        </CardBody>
      </Card>
    </div>
  );
}
