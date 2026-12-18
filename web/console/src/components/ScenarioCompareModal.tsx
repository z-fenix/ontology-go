import { CheckCircle2, GitCompare, TrendingDown, TrendingUp } from "lucide-react";
import { useEffect, useState } from "react";
import { compareScenarios, type SessionConfig } from "../api";
import { Badge, Button, Callout, Card, CardBody, CardHeader, EmptyState, Modal, Spinner, type BadgeTone } from "../design-system";
import { getCurrentLocale } from "../i18n";
import type { CompareScenariosResult, ScenarioMeta } from "../types";

interface Props {
  open: boolean;
  onClose: () => void;
  session: SessionConfig;
  scenarios: ScenarioMeta[];
  onCommitWinner?: (scenarioId: string) => void;
}

function opBadge(op: string): BadgeTone {
  if (op === "CREATE") return "green";
  if (op === "MODIFY") return "blue";
  if (op === "DELETE") return "red";
  return "neutral";
}

function fmt(v: unknown): string {
  if (v === null || v === undefined) return "—";
  if (typeof v === "object") return JSON.stringify(v);
  return String(v);
}

export function ScenarioCompareModal({ open, onClose, session, scenarios, onCommitWinner }: Props) {
  const locale = getCurrentLocale();
  const isEn = locale === "en-US";

  const [selectedIds, setSelectedIds] = useState<string[]>([]);
  const [loading, setLoading] = useState(false);
  const [err, setErr] = useState("");
  const [result, setResult] = useState<CompareScenariosResult | null>(null);

  useEffect(() => {
    if (!open) return;
    const defaults = scenarios
      .filter((s) => s.status !== "DISCARDED")
      .slice(0, 3)
      .map((s) => s.scenarioId);
    setSelectedIds(defaults);
    setResult(null);
    setErr("");
  }, [open, scenarios]);

  const toggleId = (id: string) => {
    setSelectedIds((prev) =>
      prev.includes(id) ? prev.filter((x) => x !== id) : prev.length < 6 ? [...prev, id] : prev,
    );
  };

  const runCompare = async () => {
    if (selectedIds.length === 0) return;
    setLoading(true);
    setErr("");
    try {
      const res = await compareScenarios(session, selectedIds);
      setResult(res);
    } catch (e) {
      setErr((e as Error).message);
      setResult(null);
    } finally {
      setLoading(false);
    }
  };

  useEffect(() => {
    if (open && selectedIds.length >= 2 && !result && !loading) {
      void runCompare();
    }
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [open, selectedIds.length]);

  return (
    <Modal
      open={open}
      onClose={onClose}
      title={
        <span className="flex items-center gap-2">
          <GitCompare size={16} style={{ color: "var(--accent)" }} />
          {isEn ? "Multi-Scenario Parallel Comparison Matrix" : "多沙箱并行推演对比矩阵（Scenario Compare）"}
        </span>
      }
      width={920}
      footer={
        <>
          <Button onClick={onClose}>{isEn ? "Close" : "关闭"}</Button>
          <Button
            variant="primary"
            icon={<GitCompare size={13} />}
            disabled={selectedIds.length === 0}
            loading={loading}
            onClick={() => void runCompare()}
            data-testid="scenario-compare-run-btn"
          >
            {isEn ? `Compare (${selectedIds.length})` : `并行对比已选方案 (${selectedIds.length})`}
          </Button>
        </>
      }
    >
      <div className="flex flex-col gap-4" data-testid="scenario-compare-modal">
        {/* Scenario Picker Chips */}
        <div className="flex flex-wrap items-center gap-2">
          {scenarios.length === 0 ? (
            <EmptyState title={isEn ? "No scenarios created yet" : "当前暂无可对比的 CoW 沙箱方案"} />
          ) : (
            scenarios.map((sc) => {
              const checked = selectedIds.includes(sc.scenarioId);
              return (
                <button
                  key={sc.scenarioId}
                  type="button"
                  onClick={() => toggleId(sc.scenarioId)}
                  className="rounded-lg border px-2.5 py-1.5 text-[12px] flex items-center gap-2 transition-colors"
                  style={{
                    borderColor: checked ? "var(--accent)" : "var(--border-subtle)",
                    background: checked ? "var(--accent-soft)" : "var(--bg-surface)",
                  }}
                  data-testid={`compare-pick-${sc.scenarioId}`}
                >
                  <input type="checkbox" readOnly checked={checked} />
                  <span className="font-medium">{sc.name}</span>
                  <Badge tone={sc.status === "OPEN" ? "blue" : sc.status === "COMMITTED" ? "green" : "neutral"} className="text-[10px]">
                    {sc.status}
                  </Badge>
                </button>
              );
            })
          )}
        </div>

        {err && <Callout tone="danger">{err}</Callout>}
        {loading && <div className="py-8 text-center"><Spinner label={isEn ? "Evaluating scenario KPIs..." : "正在并行评估各沙箱 KPI 与对象差异..."} /></div>}

        {result && !loading && (
          <>
            {/* Scenario Overview Cards */}
            <div className="grid grid-cols-1 md:grid-cols-3 gap-3">
              {result.scenarios.map((sc) => (
                <Card key={sc.scenarioId}>
                  <CardBody className="p-3 flex flex-col gap-2">
                    <div className="flex items-center justify-between gap-2">
                      <strong className="text-[13px] truncate">{sc.name}</strong>
                      <Badge tone={sc.status === "OPEN" ? "blue" : sc.status === "COMMITTED" ? "green" : "amber"}>
                        {sc.status}
                      </Badge>
                    </div>
                    <div className="flex flex-wrap gap-1.5 text-[11px] font-mono-num">
                      <Badge tone="neutral">{isEn ? "Steps" : "步骤"}: {sc.stepCount}</Badge>
                      <Badge tone="green">+{sc.summary?.created?.length ?? 0}</Badge>
                      <Badge tone="blue">~{sc.summary?.modified?.length ?? 0}</Badge>
                      <Badge tone="red">-{sc.summary?.deleted?.length ?? 0}</Badge>
                    </div>
                    {onCommitWinner && (sc.status === "OPEN" || sc.status === "PENDING_APPROVAL") && (
                      <Button
                        size="xs"
                        variant="success"
                        icon={<CheckCircle2 size={11} />}
                        onClick={() => {
                          onCommitWinner(sc.scenarioId);
                          onClose();
                        }}
                      >
                        {isEn ? "Select & Commit Winner" : "选为最优并提交"}
                      </Button>
                    )}
                  </CardBody>
                </Card>
              ))}
            </div>

            {/* KPI Comparison Matrix */}
            {result.metrics.length > 0 && (
              <Card className="overflow-hidden">
                <CardHeader title={isEn ? "Aggregated KPI Comparison vs Production" : "关键指标（KPI）对比矩阵 vs 生产主干"} />
                <div className="overflow-x-auto">
                  <table className="console-table compact">
                    <thead>
                      <tr>
                        <th>{isEn ? "KPI Metric" : "指标维度"}</th>
                        <th>{isEn ? "Baseline" : "生产基线"}</th>
                        {result.scenarios.map((sc) => (
                          <th key={sc.scenarioId}>{sc.name}</th>
                        ))}
                      </tr>
                    </thead>
                    <tbody>
                      {result.metrics.map((m, mIdx) => {
                        const baseVal = result.scenarios[0]?.metrics[mIdx]?.baseline ?? 0;
                        return (
                          <tr key={m.id || mIdx}>
                            <td className="font-medium text-[12px]">
                              {m.label || `${m.objectType}.${m.property}`}{" "}
                              <Badge tone="neutral" mono className="text-[10px]">{m.op.toUpperCase()}</Badge>
                            </td>
                            <td className="font-mono-num text-[12px]">{baseVal.toLocaleString()}</td>
                            {result.scenarios.map((sc) => {
                              const mv = sc.metrics[mIdx];
                              if (!mv) return <td key={sc.scenarioId}>—</td>;
                              const isNeg = mv.delta < 0;
                              const isPos = mv.delta > 0;
                              return (
                                <td key={sc.scenarioId} className="font-mono-num text-[12px]">
                                  <div className="flex items-center gap-1.5 flex-wrap">
                                    <strong>{mv.scenarioValue.toLocaleString()}</strong>
                                    {mv.delta !== 0 && (
                                      <Badge tone={isNeg ? "green" : isPos ? "amber" : "neutral"} mono>
                                        {isNeg ? <TrendingDown size={10} /> : <TrendingUp size={10} />}
                                        {mv.delta > 0 ? `+${mv.delta}` : mv.delta}
                                        {mv.deltaPercent !== undefined && mv.deltaPercent !== null ? ` (${mv.deltaPercent}%)` : ""}
                                      </Badge>
                                    )}
                                  </div>
                                </td>
                              );
                            })}
                          </tr>
                        );
                      })}
                    </tbody>
                  </table>
                </div>
              </Card>
            )}

            {/* Object-by-Object Diff Matrix */}
            <Card className="overflow-hidden">
              <CardHeader
                title={isEn ? "Object-by-Object Side-by-Side Diff" : "受影响对象逐项横向差异对比"}
                action={<Badge mono>{result.objectDiffs.length}</Badge>}
              />
              {result.objectDiffs.length === 0 ? (
                <CardBody className="py-5 text-[12px]" style={{ color: "var(--text-muted)" }}>
                  {isEn ? "No simulated object mutations in the selected scenarios." : "所选沙箱尚未产生对象模拟变更。"}
                </CardBody>
              ) : (
                <div className="overflow-x-auto max-h-[280px]">
                  <table className="console-table compact">
                    <thead>
                      <tr>
                        <th>{isEn ? "Object" : "对象"}</th>
                        <th>{isEn ? "Production Baseline" : "生产基线值"}</th>
                        {result.scenarios.map((sc) => (
                          <th key={sc.scenarioId}>{sc.name}</th>
                        ))}
                      </tr>
                    </thead>
                    <tbody>
                      {result.objectDiffs.map((row) => (
                        <tr key={`${row.objectType}:${row.pk}`}>
                          <td className="font-mono-num text-[12px]">
                            <Badge tone="blue">{row.objectType}</Badge>{" "}
                            <strong>{row.pk}</strong>
                          </td>
                          <td className="font-mono-num text-[11.5px]">
                            {row.touchedFields.map((f) => (
                              <div key={f}>
                                <span style={{ color: "var(--text-muted)" }}>{f}:</span> {fmt(row.baselineProps?.[f])}
                              </div>
                            ))}
                          </td>
                          {result.scenarios.map((sc) => {
                            const cell = row.byScenario[sc.scenarioId];
                            return (
                              <td key={sc.scenarioId} className="font-mono-num text-[11.5px]">
                                <div className="mb-1">
                                  <Badge tone={opBadge(cell?.op || "UNCHANGED")} mono className="text-[10px]">
                                    {cell?.op || "UNCHANGED"}
                                  </Badge>
                                </div>
                                {row.touchedFields.map((f) => (
                                  <div key={f}>
                                    <span style={{ color: "var(--text-muted)" }}>{f}:</span>{" "}
                                    <strong>{fmt(cell?.props?.[f])}</strong>
                                  </div>
                                ))}
                              </td>
                            );
                          })}
                        </tr>
                      ))}
                    </tbody>
                  </table>
                </div>
              )}
            </Card>
          </>
        )}
      </div>
    </Modal>
  );
}
