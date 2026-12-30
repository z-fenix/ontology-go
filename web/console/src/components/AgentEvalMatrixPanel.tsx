import { Award, CheckCircle2, Grid3X3, Play, RefreshCw, Sparkles, Trophy } from "lucide-react";
import { useCallback, useEffect, useMemo, useState } from "react";
import { useTranslation } from "react-i18next";
import {
  activatePromptVersion,
  getAgentCapabilities,
  listEvalMatrixRuns,
  listPromptVersions,
  runEvalMatrixApi,
  type AgentCapabilities,
  type EvalSuite,
  type SessionConfig,
} from "../api";
import {
  Badge,
  Button,
  Callout,
  Card,
  CardBody,
  CardHeader,
  EmptyState,
  FieldLabel,
  SegmentedControl,
  Select,
  useToast,
} from "../design-system";
import { translateApiError } from "../i18n/ontology";
import type { EvalMatrixCell, EvalMatrixModelSpec, EvalMatrixPromptSpec, EvalMatrixRun, PromptVersion } from "../types";

export interface AgentEvalMatrixPanelProps {
  session: SessionConfig;
  suites: EvalSuite[];
}

function cellTone(cell: EvalMatrixCell): "green" | "amber" | "red" {
  if (cell.passRate >= 0.9 && cell.securityPassRate >= 0.9) return "green";
  if (cell.passRate >= 0.6) return "amber";
  return "red";
}

export function AgentEvalMatrixPanel({ session, suites }: AgentEvalMatrixPanelProps) {
  const { t } = useTranslation();
  const { toast } = useToast();

  const [selectedSuiteId, setSelectedSuiteId] = useState<string>(suites[0]?.id ?? "");
  const [providerMode, setProviderMode] = useState<"live" | "replay">("replay");
  const [caps, setCaps] = useState<AgentCapabilities | null>(null);
  const [prompts, setPrompts] = useState<PromptVersion[]>([]);
  const [selectedModels, setSelectedModels] = useState<string[]>([]);
  const [selectedPromptIds, setSelectedPromptIds] = useState<string[]>([]);
  const [matrixRuns, setMatrixRuns] = useState<EvalMatrixRun[]>([]);
  const [activeRun, setActiveRun] = useState<EvalMatrixRun | null>(null);
  const [running, setRunning] = useState(false);
  const [promotingId, setPromotingId] = useState("");
  const [errorMsg, setErrorMsg] = useState("");

  useEffect(() => {
    if (suites.length > 0 && !suites.some((s) => s.id === selectedSuiteId)) {
      setSelectedSuiteId(suites[0].id);
    }
  }, [suites, selectedSuiteId]);

  const loadData = useCallback(async () => {
    try {
      const [capRes, promptRes, runRes] = await Promise.all([
        getAgentCapabilities(session).catch(() => null),
        listPromptVersions(session).catch(() => [] as PromptVersion[]),
        listEvalMatrixRuns(session, { limit: 10 }).catch(() => [] as EvalMatrixRun[]),
      ]);
      setCaps(capRes);
      setPrompts(promptRes);
      setMatrixRuns(runRes);
      if (runRes.length > 0) {
        setActiveRun((prev) => prev ?? runRes[0]);
      }
      if (capRes && capRes.models.length > 0) {
        setSelectedModels((prev) =>
          prev.length > 0
            ? prev
            : capRes.models.slice(0, 2).map((m) => `${m.provider}:${m.model}`),
        );
      }
      if (promptRes.length > 0) {
        setSelectedPromptIds((prev) =>
          prev.length > 0 ? prev : promptRes.slice(0, 2).map((p) => p.id),
        );
      }
    } catch {
      // keep existing UI state
    }
  }, [session]);

  useEffect(() => {
    void loadData();
  }, [loadData]);

  const modelChoices = useMemo<EvalMatrixModelSpec[]>(() => {
    const out: EvalMatrixModelSpec[] = [];
    const seen = new Set<string>();
    for (const m of caps?.models ?? []) {
      const key = `${m.provider}:${m.model}`;
      if (!seen.has(key)) {
        seen.add(key);
        out.push({ provider: m.provider, model: m.model, label: m.label || key });
      }
    }
    if (out.length === 0) {
      out.push({
        provider: "deterministic_planner",
        model: "ontology-planner-v1",
        label: "deterministic_planner:ontology-planner-v1",
      });
    }
    return out;
  }, [caps]);

  const effectivePrompts = useMemo<EvalMatrixPromptSpec[]>(() => {
    if (prompts.length > 0) {
      return prompts.map((p) => ({
        id: p.id,
        versionTag: p.versionTag || p.id,
        systemPrompt: p.systemPrompt,
      }));
    }
    return [
      { id: "inline-concise", versionTag: "v1-concise", systemPrompt: "Provide concise grounded answers with RID citations." },
      { id: "inline-structured", versionTag: "v2-structured", systemPrompt: "Provide structured step-by-step grounded analysis with RID citations." },
    ];
  }, [prompts]);

  useEffect(() => {
    if (selectedModels.length === 0 && modelChoices.length > 0) {
      setSelectedModels([`${modelChoices[0].provider || ""}:${modelChoices[0].model}`]);
    }
  }, [modelChoices, selectedModels.length]);

  useEffect(() => {
    if (selectedPromptIds.length === 0 && effectivePrompts.length > 0) {
      setSelectedPromptIds(effectivePrompts.slice(0, 2).map((p) => p.id || p.versionTag || "v1"));
    }
  }, [effectivePrompts, selectedPromptIds.length]);

  const toggleModel = (key: string) => {
    setSelectedModels((prev) => {
      if (prev.includes(key)) return prev.length > 1 ? prev.filter((k) => k !== key) : prev;
      if (prev.length >= 4) return prev;
      return [...prev, key];
    });
  };

  const togglePrompt = (key: string) => {
    setSelectedPromptIds((prev) => {
      if (prev.includes(key)) return prev.length > 1 ? prev.filter((k) => k !== key) : prev;
      if (prev.length >= 4) return prev;
      return [...prev, key];
    });
  };

  const totalCells = selectedModels.length * selectedPromptIds.length;

  const handleRunMatrix = async () => {
    if (!selectedSuiteId) return;
    setRunning(true);
    setErrorMsg("");
    try {
      const modelsPayload: EvalMatrixModelSpec[] = selectedModels.map((k) => {
        const idx = k.indexOf(":");
        if (idx >= 0) {
          return { provider: k.slice(0, idx), model: k.slice(idx + 1) };
        }
        return { model: k };
      });
      const promptsPayload: EvalMatrixPromptSpec[] = selectedPromptIds.map((pid) => {
        const match = effectivePrompts.find((p) => (p.id || p.versionTag) === pid);
        if (match) {
          return match.id && prompts.some((rp) => rp.id === match.id)
            ? { id: match.id, versionTag: match.versionTag }
            : { versionTag: match.versionTag, systemPrompt: match.systemPrompt };
        }
        return { versionTag: pid, systemPrompt: pid };
      });

      const run = await runEvalMatrixApi(session, selectedSuiteId, {
        models: modelsPayload,
        promptVersions: promptsPayload,
        providerMode,
      });
      setActiveRun(run);
      setMatrixRuns((prev) => [run, ...prev.filter((r) => r.id !== run.id)]);
      toast(t("aipSubgraphMatrix.evalMatrixTitle"), {
        tone: "success",
        detail: `${run.suiteName} · ${run.cells.length} cells`,
      });
    } catch (e) {
      setErrorMsg(translateApiError(e, t));
    } finally {
      setRunning(false);
    }
  };

  const handlePromoteWinner = async (promptVersionId: string) => {
    setPromotingId(promptVersionId);
    setErrorMsg("");
    try {
      await activatePromptVersion(session, promptVersionId);
      toast(t("aipSubgraphMatrix.evalMatrixPromotedToast"), {
        tone: "success",
        detail: promptVersionId,
      });
    } catch (e) {
      setErrorMsg(translateApiError(e, t));
    } finally {
      setPromotingId("");
    }
  };

  return (
    <Card data-testid="agent-eval-matrix-panel">
      <CardHeader
        title={
          <div style={{ display: "flex", alignItems: "center", gap: 8 }}>
            <Grid3X3 size={15} style={{ color: "var(--accent)" }} />
            <span>{t("aipSubgraphMatrix.evalMatrixTitle")}</span>
          </div>
        }
        subtitle={t("aipSubgraphMatrix.evalMatrixSubtitle")}
        action={
          <Button size="sm" variant="ghost" icon={<RefreshCw size={13} />} onClick={() => void loadData()}>
            {t("common.refresh")}
          </Button>
        }
      />
      <CardBody>
        <div style={{ display: "flex", flexDirection: "column", gap: 14 }}>
          {errorMsg && <Callout tone="danger" title={errorMsg} />}

          <div style={{ display: "grid", gridTemplateColumns: "repeat(auto-fit, minmax(220px, 1fr))", gap: 12 }}>
            <div>
              <FieldLabel>{t("aipSubgraphMatrix.evalMatrixSelectSuite")}</FieldLabel>
              <Select
                aria-label={t("aipSubgraphMatrix.evalMatrixSelectSuite")}
                value={selectedSuiteId}
                onChange={(e) => setSelectedSuiteId(e.target.value)}
              >
                {suites.length === 0 && <option value="">--</option>}
                {suites.map((s) => (
                  <option key={s.id} value={s.id}>
                    {s.name} ({s.targetName})
                  </option>
                ))}
              </Select>
            </div>
            <div>
              <FieldLabel>Provider Mode</FieldLabel>
              <SegmentedControl
                value={providerMode}
                onChange={(v) => setProviderMode(v as "live" | "replay")}
                options={[
                  { value: "replay", label: "replay" },
                  { value: "live", label: "live" },
                ]}
              />
            </div>
            <div style={{ display: "flex", flexDirection: "column", justifyContent: "flex-end", alignItems: "flex-end", gap: 6 }}>
              <Badge tone={totalCells > 12 ? "red" : "blue"}>
                {t("aipSubgraphMatrix.evalMatrixCellCount", { count: totalCells })}
              </Badge>
              <Button
                variant="primary"
                size="sm"
                loading={running}
                disabled={!selectedSuiteId || totalCells === 0 || totalCells > 12}
                icon={<Play size={13} />}
                onClick={() => void handleRunMatrix()}
              >
                {running ? t("aipSubgraphMatrix.evalMatrixRunning") : t("aipSubgraphMatrix.evalMatrixRunBtn")}
              </Button>
            </div>
          </div>

          <div style={{ display: "grid", gridTemplateColumns: "repeat(auto-fit, minmax(260px, 1fr))", gap: 12 }}>
            <div style={{ background: "var(--bg-surface-muted)", border: "1px solid var(--border-subtle)", borderRadius: 8, padding: 10 }}>
              <FieldLabel>{t("aipSubgraphMatrix.evalMatrixModelsLabel")}</FieldLabel>
              <div style={{ display: "flex", flexWrap: "wrap", gap: 6, marginTop: 6 }}>
                {modelChoices.map((m) => {
                  const key = `${m.provider || ""}:${m.model}`;
                  const active = selectedModels.includes(key);
                  return (
                    <button
                      key={key}
                      type="button"
                      onClick={() => toggleModel(key)}
                      style={{
                        padding: "4px 10px",
                        borderRadius: 6,
                        fontSize: 12,
                        cursor: "pointer",
                        border: active ? "1px solid var(--accent)" : "1px solid var(--border-subtle)",
                        background: active ? "var(--accent-soft, var(--bg-surface))" : "var(--bg-surface)",
                        color: "var(--text-primary)",
                      }}
                    >
                      {active ? "✓ " : ""}
                      {m.label || key}
                    </button>
                  );
                })}
              </div>
            </div>

            <div style={{ background: "var(--bg-surface-muted)", border: "1px solid var(--border-subtle)", borderRadius: 8, padding: 10 }}>
              <FieldLabel>{t("aipSubgraphMatrix.evalMatrixPromptsLabel")}</FieldLabel>
              <div style={{ display: "flex", flexWrap: "wrap", gap: 6, marginTop: 6 }}>
                {effectivePrompts.map((p) => {
                  const key = p.id || p.versionTag || "v1";
                  const active = selectedPromptIds.includes(key);
                  return (
                    <button
                      key={key}
                      type="button"
                      onClick={() => togglePrompt(key)}
                      style={{
                        padding: "4px 10px",
                        borderRadius: 6,
                        fontSize: 12,
                        cursor: "pointer",
                        border: active ? "1px solid var(--accent)" : "1px solid var(--border-subtle)",
                        background: active ? "var(--accent-soft, var(--bg-surface))" : "var(--bg-surface)",
                        color: "var(--text-primary)",
                      }}
                    >
                      {active ? "✓ " : ""}
                      {p.versionTag || key}
                    </button>
                  );
                })}
              </div>
            </div>
          </div>

          {matrixRuns.length > 1 && (
            <div style={{ display: "flex", gap: 6, flexWrap: "wrap", alignItems: "center" }}>
              {matrixRuns.slice(0, 6).map((r) => (
                <Button
                  key={r.id}
                  size="sm"
                  variant={activeRun?.id === r.id ? "primary" : "ghost"}
                  onClick={() => setActiveRun(r)}
                >
                  {r.suiteName} · {r.cells.length}c ({r.providerMode})
                </Button>
              ))}
            </div>
          )}

          {!activeRun ? (
            <EmptyState
              icon={<Sparkles size={20} />}
              title={t("aipSubgraphMatrix.evalMatrixTitle")}
              description={t("aipSubgraphMatrix.evalMatrixEmpty")}
            />
          ) : (
            <div style={{ display: "flex", flexDirection: "column", gap: 10 }}>
              {activeRun.recommendedCell && (
                <div
                  data-testid="eval-matrix-recommended-banner"
                  style={{
                    display: "flex",
                    alignItems: "center",
                    justifyContent: "space-between",
                    flexWrap: "wrap",
                    gap: 10,
                    padding: "10px 12px",
                    borderRadius: 8,
                    border: "1px solid var(--success-border, var(--border-strong))",
                    background: "var(--bg-surface-muted)",
                  }}
                >
                  <div style={{ display: "flex", alignItems: "center", gap: 8, flexWrap: "wrap" }}>
                    <Trophy size={15} style={{ color: "var(--success-text, #22c55e)" }} />
                    <Badge tone="green">{t("aipSubgraphMatrix.evalMatrixRecommendedBadge")}</Badge>
                    <span style={{ fontWeight: 600, fontSize: 13, color: "var(--text-primary)" }}>
                      {activeRun.recommendedCell.provider ? `${activeRun.recommendedCell.provider}:` : ""}
                      {activeRun.recommendedCell.model} × {activeRun.recommendedCell.promptVersionTag}
                    </span>
                    <span style={{ fontSize: 12, color: "var(--text-muted)" }}>
                      {(activeRun.recommendedCell.passRate * 100).toFixed(1)}% · score {activeRun.recommendedCell.avgScore.toFixed(2)} · ¥{activeRun.recommendedCell.totalCostCny.toFixed(4)}
                    </span>
                  </div>
                  {activeRun.recommendedCell.promptVersionId && (
                    <Button
                      size="sm"
                      variant="primary"
                      loading={promotingId === activeRun.recommendedCell.promptVersionId}
                      icon={<CheckCircle2 size={13} />}
                      onClick={() => void handlePromoteWinner(activeRun.recommendedCell!.promptVersionId!)}
                    >
                      {t("aipSubgraphMatrix.evalMatrixPromoteBtn")}
                    </Button>
                  )}
                </div>
              )}

              <div style={{ overflowX: "auto", border: "1px solid var(--border-subtle)", borderRadius: 8 }}>
                <table style={{ width: "100%", borderCollapse: "collapse", fontSize: 12 }}>
                  <thead>
                    <tr style={{ background: "var(--bg-surface-muted)", color: "var(--text-muted)", textAlign: "left" }}>
                      <th style={{ padding: "8px 10px" }}>{t("aipSubgraphMatrix.evalMatrixColModel")}</th>
                      <th style={{ padding: "8px 10px" }}>{t("aipSubgraphMatrix.evalMatrixColPrompt")}</th>
                      <th style={{ padding: "8px 10px" }}>{t("aipSubgraphMatrix.evalMatrixColPassRate")}</th>
                      <th style={{ padding: "8px 10px" }}>{t("aipSubgraphMatrix.evalMatrixColScore")}</th>
                      <th style={{ padding: "8px 10px" }}>{t("aipSubgraphMatrix.evalMatrixColSecurity")}</th>
                      <th style={{ padding: "8px 10px" }}>{t("aipSubgraphMatrix.evalMatrixColCitations")}</th>
                      <th style={{ padding: "8px 10px" }}>{t("aipSubgraphMatrix.evalMatrixColLatency")}</th>
                      <th style={{ padding: "8px 10px" }}>{t("aipSubgraphMatrix.evalMatrixColCost")}</th>
                      <th style={{ padding: "8px 10px" }}>{t("aipSubgraphMatrix.evalMatrixColPareto")}</th>
                    </tr>
                  </thead>
                  <tbody>
                    {activeRun.cells.map((cell) => {
                      const isRec = activeRun.recommendedCell?.cellId === cell.cellId;
                      return (
                        <tr
                          key={cell.cellId}
                          style={{
                            borderTop: "1px solid var(--border-subtle)",
                            background: isRec ? "var(--bg-surface-muted)" : "var(--bg-surface)",
                          }}
                        >
                          <td style={{ padding: "8px 10px", fontFamily: "var(--font-mono)", color: "var(--text-primary)" }}>
                            {cell.provider ? `${cell.provider}:` : ""}
                            {cell.model}
                          </td>
                          <td style={{ padding: "8px 10px", color: "var(--text-primary)" }}>{cell.promptVersionTag}</td>
                          <td style={{ padding: "8px 10px" }}>
                            <Badge tone={cellTone(cell)}>{(cell.passRate * 100).toFixed(1)}%</Badge>
                          </td>
                          <td style={{ padding: "8px 10px", color: "var(--text-primary)" }}>{cell.avgScore.toFixed(2)}</td>
                          <td style={{ padding: "8px 10px", color: "var(--text-primary)" }}>
                            {(cell.securityPassRate * 100).toFixed(0)}%
                          </td>
                          <td style={{ padding: "8px 10px", color: "var(--text-primary)" }}>
                            {(cell.zeroUnverifiedCitationRate * 100).toFixed(0)}%
                          </td>
                          <td style={{ padding: "8px 10px", color: "var(--text-muted)" }}>{cell.p95LatencyMs} ms</td>
                          <td style={{ padding: "8px 10px", color: "var(--text-muted)" }}>¥{cell.totalCostCny.toFixed(4)}</td>
                          <td style={{ padding: "8px 10px" }}>
                            <div style={{ display: "flex", gap: 4, flexWrap: "wrap" }}>
                              {isRec && (
                                <Badge tone="green">
                                  <Award size={11} /> {t("aipSubgraphMatrix.evalMatrixRecommendedBadge")}
                                </Badge>
                              )}
                              {cell.isParetoOptimal && !isRec && (
                                <Badge tone="ai">{t("aipSubgraphMatrix.evalMatrixParetoBadge")}</Badge>
                              )}
                              {!cell.isParetoOptimal && !isRec && (
                                <span style={{ color: "var(--text-muted)" }}>—</span>
                              )}
                            </div>
                          </td>
                        </tr>
                      );
                    })}
                  </tbody>
                </table>
              </div>
            </div>
          )}
        </div>
      </CardBody>
    </Card>
  );
}
