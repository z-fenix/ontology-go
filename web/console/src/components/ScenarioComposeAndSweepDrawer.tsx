import {
  AlertTriangle,
  Award,
  CheckCircle2,
  GitMerge,
  Layers,
  Play,
  Plus,
  Rocket,
  Sliders,
  Trash2,
  TrendingDown,
  TrendingUp,
} from "lucide-react";
import { useEffect, useMemo, useState } from "react";
import { useTranslation } from "react-i18next";
import {
  ApiError,
  composeScenarios,
  getScenarioDetail,
  materializeScenarioSweep,
  sweepScenarioParameters,
  type SessionConfig,
} from "../api";
import {
  Badge,
  Button,
  Callout,
  Card,
  CardHeader,
  EmptyState,
  FieldLabel,
  Input,
  Modal,
  SegmentedControl,
  Select,
  Spinner,
  useToast,
} from "../design-system";
import type {
  ActionParam,
  CompiledOntology,
  ComposeConflictItem,
  ComposeConflictResolution,
  ScenarioDetail,
  ScenarioMeta,
  ScenarioSweepAxis,
  ScenarioSweepResult,
  ScenarioSweepVariant,
} from "../types";

interface Props {
  open: boolean;
  onClose: () => void;
  ontology: CompiledOntology;
  session: SessionConfig;
  scenarios: ScenarioMeta[];
  activeScenarioId?: string;
  onScenarioCreated: (detail: ScenarioDetail) => void;
}

interface GridAxisDraft {
  id: string;
  parameter: string;
  rawValues: string;
}

function fmtVal(v: unknown): string {
  if (v === null || v === undefined) return "—";
  if (typeof v === "object") return JSON.stringify(v);
  return String(v);
}

function coerceParamValue(raw: string, param?: ActionParam): unknown {
  const s = raw.trim();
  const base = param?.type?.base;
  if (base === "integer" || base === "long") {
    const n = Number.parseInt(s, 10);
    if (!Number.isNaN(n)) return n;
  }
  if (base === "double" || base === "decimal") {
    const n = Number(s);
    if (!Number.isNaN(n)) return n;
  }
  if (base === "boolean") {
    if (s.toLowerCase() === "true") return true;
    if (s.toLowerCase() === "false") return false;
  }
  if (s === "true") return true;
  if (s === "false") return false;
  if (s !== "" && !Number.isNaN(Number(s)) && !base) {
    return Number(s);
  }
  return s;
}

function parseAxisValues(raw: string, param?: ActionParam): unknown[] {
  return raw
    .split(",")
    .map((item) => item.trim())
    .filter((item) => item.length > 0)
    .map((item) => coerceParamValue(item, param));
}

function conflictKey(c: ComposeConflictItem): string {
  return `${c.objectType}::${c.pk}::${c.property ?? ""}`;
}

export function ScenarioComposeAndSweepDrawer({
  open,
  onClose,
  ontology,
  session,
  scenarios,
  activeScenarioId,
  onScenarioCreated,
}: Props) {
  const { t } = useTranslation();
  const { toast } = useToast();

  const [tab, setTab] = useState<"compose" | "sweep">("compose");

  // --- Compose State ---
  const eligibleSources = useMemo(
    () => scenarios.filter((s) => s.status === "OPEN" || s.status === "PENDING_APPROVAL"),
    [scenarios],
  );
  const [selectedSourceIds, setSelectedSourceIds] = useState<string[]>([]);
  const [sourceDetails, setSourceDetails] = useState<Record<string, ScenarioDetail>>({});
  const [loadingDetails, setLoadingDetails] = useState<Record<string, boolean>>({});
  // Per source: undefined => all steps; string[] => cherry-picked actionRids
  const [cherryPicked, setCherryPicked] = useState<Record<string, string[] | undefined>>({});
  const [composeName, setComposeName] = useState("");
  const [composeDesc, setComposeDesc] = useState("");
  const [composeLoading, setComposeLoading] = useState(false);
  const [composeErr, setComposeErr] = useState("");
  const [conflicts, setConflicts] = useState<ComposeConflictItem[]>([]);
  const [resolutions, setResolutions] = useState<Record<string, string>>({});

  // --- Sweep State ---
  const actionList = useMemo(
    () => Object.values(ontology.actionTypes ?? {}).sort((a, b) => a.apiName.localeCompare(b.apiName)),
    [ontology],
  );
  const [sweepBaseId, setSweepBaseId] = useState<string>("");
  const [sweepActionName, setSweepActionName] = useState<string>("");
  const [fixedRaw, setFixedRaw] = useState<Record<string, string>>({});
  const [axes, setAxes] = useState<GridAxisDraft[]>([]);
  const [objectiveDir, setObjectiveDir] = useState<"maximize" | "minimize">("maximize");
  const [ephemeral, setEphemeral] = useState(true);
  const [sweepLoading, setSweepLoading] = useState(false);
  const [sweepErr, setSweepErr] = useState("");
  const [sweepResult, setSweepResult] = useState<ScenarioSweepResult | null>(null);
  const [materializingIdx, setMaterializingIdx] = useState<number | null>(null);
  const [materializedIds, setMaterializedIds] = useState<Record<number, string>>({});

  const selectedAction = sweepActionName ? ontology.actionTypes?.[sweepActionName] : undefined;
  const actionParams = useMemo(() => {
    if (!selectedAction) return [] as ActionParam[];
    const order = selectedAction.paramOrder?.length
      ? selectedAction.paramOrder
      : Object.keys(selectedAction.parameters ?? {});
    return order.map((k) => selectedAction.parameters[k]).filter(Boolean);
  }, [selectedAction]);

  useEffect(() => {
    if (!open) return;
    setComposeErr("");
    setConflicts([]);
    setResolutions({});
    setSweepErr("");
    setSweepResult(null);
    setMaterializedIds({});
    const initSources = eligibleSources.slice(0, 2).map((s) => s.scenarioId);
    setSelectedSourceIds(initSources);
    setCherryPicked({});
    if (!sweepActionName && actionList.length > 0) {
      setSweepActionName(actionList[0].apiName);
    }
    if (activeScenarioId && eligibleSources.some((s) => s.scenarioId === activeScenarioId)) {
      setSweepBaseId("");
    }
  }, [open, eligibleSources, actionList, sweepActionName, activeScenarioId]);

  // Reset sweep axes when action changes.
  useEffect(() => {
    if (!selectedAction) return;
    const scalarParam =
      actionParams.find((p) => ["integer", "long", "double", "decimal"].includes(p.type?.base ?? "")) ??
      actionParams.find((p) => p.type?.kind === "primitive") ??
      actionParams[0];
    setAxes(scalarParam ? [{ id: "ax_1", parameter: scalarParam.apiName, rawValues: "" }] : []);
    setFixedRaw({});
    setSweepResult(null);
    setSweepErr("");
  }, [selectedAction?.apiName]); // eslint-disable-line react-hooks/exhaustive-deps

  // Lazily load source scenario details when selected for Cherry-Pick.
  useEffect(() => {
    if (!open || tab !== "compose") return;
    for (const sid of selectedSourceIds) {
      if (sourceDetails[sid] || loadingDetails[sid]) continue;
      setLoadingDetails((prev) => ({ ...prev, [sid]: true }));
      void getScenarioDetail(session, sid)
        .then((det) => setSourceDetails((prev) => ({ ...prev, [sid]: det })))
        .catch(() => undefined)
        .finally(() => setLoadingDetails((prev) => ({ ...prev, [sid]: false })));
    }
  }, [open, tab, selectedSourceIds, session, sourceDetails, loadingDetails]);

  const toggleSource = (sid: string) => {
    setConflicts([]);
    setResolutions({});
    setComposeErr("");
    setSelectedSourceIds((prev) =>
      prev.includes(sid) ? prev.filter((x) => x !== sid) : prev.length < 6 ? [...prev, sid] : prev,
    );
  };

  const toggleCherryStep = (sid: string, actionRid: string, allRids: string[]) => {
    setConflicts([]);
    setResolutions({});
    setCherryPicked((prev) => {
      const cur = prev[sid] ?? allRids;
      const next = cur.includes(actionRid) ? cur.filter((x) => x !== actionRid) : [...cur, actionRid];
      return { ...prev, [sid]: next.length === allRids.length ? undefined : next };
    });
  };

  const handleCompose = async () => {
    if (selectedSourceIds.length < 2) return;
    setComposeLoading(true);
    setComposeErr("");
    try {
      const sources = selectedSourceIds.map((sid) => {
        const picked = cherryPicked[sid];
        return picked && picked.length > 0 ? { scenarioId: sid, actionRids: picked } : { scenarioId: sid };
      });
      const conflictResolutions: ComposeConflictResolution[] = conflicts
        .map((c) => {
          const winner = resolutions[conflictKey(c)];
          if (!winner) return null;
          return {
            objectType: c.objectType,
            pk: c.pk,
            ...(c.property ? { property: c.property } : {}),
            winnerScenarioId: winner,
          };
        })
        .filter((x): x is ComposeConflictResolution => x !== null);

      const res = await composeScenarios(session, {
        name: composeName.trim() || undefined,
        description: composeDesc.trim() || undefined,
        sources,
        conflictResolutions: conflictResolutions.length > 0 ? conflictResolutions : undefined,
      });
      setConflicts([]);
      setResolutions({});
      toast(
        t("scenarioComposeSweep.composeSuccessMsg", {
          steps: res.replayedSteps,
          resolved: res.resolvedConflicts,
        }),
        { tone: "success" },
      );
      onScenarioCreated(res.scenario);
      onClose();
    } catch (e) {
      if (e instanceof ApiError && e.errorCode === "SCENARIO_COMPOSE_CONFLICT") {
        const det = (e.details ?? {}) as { conflicts?: ComposeConflictItem[] };
        const items = Array.isArray(det.conflicts) ? det.conflicts : [];
        setConflicts(items);
        setResolutions((prev) => {
          const next = { ...prev };
          for (const item of items) {
            const k = conflictKey(item);
            if (!next[k] && item.candidates.length > 0) {
              next[k] = item.candidates[0].scenarioId;
            }
          }
          return next;
        });
      }
      setComposeErr((e as Error).message);
    } finally {
      setComposeLoading(false);
    }
  };

  // --- Sweep Calculations ---
  const gridParamNames = useMemo(() => new Set(axes.map((a) => a.parameter)), [axes]);
  const parsedAxes = useMemo<ScenarioSweepAxis[]>(() => {
    return axes
      .filter((a) => a.parameter)
      .map((a) => ({
        parameter: a.parameter,
        values: parseAxisValues(a.rawValues, selectedAction?.parameters?.[a.parameter]),
      }));
  }, [axes, selectedAction]);

  const estimatedVariants = useMemo(() => {
    if (parsedAxes.length === 0) return 0;
    return parsedAxes.reduce((acc, ax) => acc * Math.max(ax.values.length, 0), 1);
  }, [parsedAxes]);

  const addAxis = () => {
    if (axes.length >= 3) return;
    const unused = actionParams.find((p) => !gridParamNames.has(p.apiName)) ?? actionParams[0];
    if (!unused) return;
    setAxes((prev) => [...prev, { id: `ax_${Date.now()}`, parameter: unused.apiName, rawValues: "" }]);
  };

  const handleRunSweep = async () => {
    if (!selectedAction) return;
    setSweepLoading(true);
    setSweepErr("");
    setMaterializedIds({});
    try {
      const fixedParameters: Record<string, unknown> = {};
      for (const p of actionParams) {
        if (gridParamNames.has(p.apiName)) continue;
        const raw = fixedRaw[p.apiName];
        if (raw !== undefined && raw.trim() !== "") {
          fixedParameters[p.apiName] = coerceParamValue(raw, p);
        }
      }
      const res = await sweepScenarioParameters(session, {
        baseScenarioId: sweepBaseId || undefined,
        actionType: selectedAction.apiName,
        fixedParameters: Object.keys(fixedParameters).length > 0 ? fixedParameters : undefined,
        gridParameters: parsedAxes,
        ephemeral,
      });
      // Re-run with explicit objective direction if minimize requested and metrics were inferred.
      if (objectiveDir === "minimize" && res.metrics.length > 0) {
        const minRes = await sweepScenarioParameters(session, {
          baseScenarioId: sweepBaseId || undefined,
          actionType: selectedAction.apiName,
          fixedParameters: Object.keys(fixedParameters).length > 0 ? fixedParameters : undefined,
          gridParameters: parsedAxes,
          metrics: res.metrics,
          objectives: res.metrics
            .filter((m): m is typeof m & { id: string } => Boolean(m.id))
            .map((m) => ({ metricId: m.id, direction: "minimize" as const })),
          ephemeral,
        });
        setSweepResult(minRes);
      } else {
        setSweepResult(res);
      }
    } catch (e) {
      setSweepErr((e as Error).message);
      setSweepResult(null);
    } finally {
      setSweepLoading(false);
    }
  };

  const handleMaterialize = async (v: ScenarioSweepVariant) => {
    if (!selectedAction) return;
    setMaterializingIdx(v.variantIndex);
    setSweepErr("");
    try {
      const det = await materializeScenarioSweep(session, {
        name: v.name,
        baseScenarioId: sweepBaseId || undefined,
        actionType: selectedAction.apiName,
        parameters: v.parameters,
      });
      setMaterializedIds((prev) => ({ ...prev, [v.variantIndex]: det.scenarioId }));
      toast(t("scenarioComposeSweep.sweepMaterializeSuccess", { name: v.name }), { tone: "success" });
      onScenarioCreated(det);
    } catch (e) {
      setSweepErr((e as Error).message);
    } finally {
      setMaterializingIdx(null);
    }
  };

  return (
    <Modal
      open={open}
      onClose={onClose}
      title={
        <span className="flex items-center gap-2">
          <Layers size={16} style={{ color: "var(--accent)" }} />
          {t("scenarioComposeSweep.drawerTitle")}
        </span>
      }
      width={980}
      footer={
        <>
          <Button onClick={onClose}>{t("scenarioComposeSweep.closeBtn")}</Button>
          {tab === "compose" ? (
            <Button
              variant="primary"
              icon={<GitMerge size={13} />}
              disabled={selectedSourceIds.length < 2}
              loading={composeLoading}
              onClick={() => void handleCompose()}
              data-testid="scenario-compose-submit-btn"
            >
              {conflicts.length > 0
                ? t("scenarioComposeSweep.composeResubmitBtn")
                : t("scenarioComposeSweep.composeSubmitBtn")}
            </Button>
          ) : (
            <Button
              variant="primary"
              icon={<Play size={13} />}
              disabled={!selectedAction || parsedAxes.length === 0 || estimatedVariants === 0}
              loading={sweepLoading}
              onClick={() => void handleRunSweep()}
              data-testid="scenario-sweep-run-btn"
            >
              {t("scenarioComposeSweep.sweepRunBtn")}
            </Button>
          )}
        </>
      }
    >
      <div className="flex flex-col gap-4" data-testid="scenario-compose-sweep-drawer">
        <div className="flex items-center justify-between flex-wrap gap-2">
          <SegmentedControl
            value={tab}
            onChange={(v) => setTab(v as "compose" | "sweep")}
            options={[
              {
                value: "compose",
                label: (
                  <span className="flex items-center gap-1.5" data-testid="tab-scenario-compose">
                    <GitMerge size={12} />
                    {t("scenarioComposeSweep.tabCompose")}
                  </span>
                ),
              },
              {
                value: "sweep",
                label: (
                  <span className="flex items-center gap-1.5" data-testid="tab-scenario-sweep">
                    <Sliders size={12} />
                    {t("scenarioComposeSweep.tabSweep")}
                  </span>
                ),
              },
            ]}
          />
        </div>

        {/* ===================== TAB 1: CROSS-SCENARIO COMPOSE ===================== */}
        {tab === "compose" && (
          <div className="flex flex-col gap-3.5" data-testid="scenario-compose-pane">
            <div
              className="rounded-lg border px-3 py-2 text-[12px]"
              style={{
                borderColor: "var(--border-subtle)",
                background: "var(--bg-surface-muted)",
                color: "var(--text-secondary)",
              }}
            >
              {t("scenarioComposeSweep.composeHint")}
            </div>

            {eligibleSources.length < 2 ? (
              <EmptyState title={t("scenarioComposeSweep.composeEmpty")} />
            ) : (
              <>
                <div className="grid grid-cols-1 md:grid-cols-2 gap-3">
                  <div>
                    <FieldLabel>{t("scenarioComposeSweep.composeNameLabel")}</FieldLabel>
                    <Input
                      value={composeName}
                      onChange={(e) => setComposeName(e.target.value)}
                      placeholder={t("scenarioComposeSweep.composeNamePlaceholder")}
                      className="w-full"
                      data-testid="compose-name-input"
                    />
                  </div>
                  <div>
                    <FieldLabel>{t("scenarioComposeSweep.composeDescLabel")}</FieldLabel>
                    <Input
                      value={composeDesc}
                      onChange={(e) => setComposeDesc(e.target.value)}
                      placeholder={t("scenarioComposeSweep.composeDescPlaceholder")}
                      className="w-full"
                      data-testid="compose-desc-input"
                    />
                  </div>
                </div>

                <div>
                  <FieldLabel>
                    {t("scenarioComposeSweep.composeSelectSources", { count: selectedSourceIds.length })}
                  </FieldLabel>
                  <div className="grid grid-cols-1 md:grid-cols-2 gap-2.5 mt-1">
                    {eligibleSources.map((sc) => {
                      const picked = selectedSourceIds.includes(sc.scenarioId);
                      const det = sourceDetails[sc.scenarioId];
                      const steps = det?.steps ?? [];
                      const allRids = steps.map((s) => s.actionRid);
                      const selectedRids = cherryPicked[sc.scenarioId] ?? allRids;
                      return (
                        <div
                          key={sc.scenarioId}
                          className="rounded-lg border p-2.5 flex flex-col gap-2 transition-colors"
                          style={{
                            borderColor: picked ? "var(--accent)" : "var(--border-subtle)",
                            background: picked ? "var(--accent-soft)" : "var(--bg-surface)",
                          }}
                          data-testid={`compose-source-card-${sc.scenarioId}`}
                        >
                          <div className="flex items-center justify-between gap-2">
                            <label className="flex items-center gap-2 cursor-pointer text-[12.5px] font-medium min-w-0">
                              <input
                                type="checkbox"
                                checked={picked}
                                onChange={() => toggleSource(sc.scenarioId)}
                                data-testid={`compose-source-check-${sc.scenarioId}`}
                              />
                              <span className="truncate">{sc.name}</span>
                            </label>
                            <div className="flex items-center gap-1 shrink-0">
                              <Badge tone={sc.status === "OPEN" ? "blue" : "amber"} className="text-[10px]">
                                {sc.status}
                              </Badge>
                              {picked && steps.length > 0 && (
                                <Badge tone="neutral" mono className="text-[10px]">
                                  {cherryPicked[sc.scenarioId]
                                    ? t("scenarioComposeSweep.composeCherryPick", {
                                        selected: selectedRids.length,
                                        total: steps.length,
                                      })
                                    : t("scenarioComposeSweep.composeAllSteps", { count: steps.length })}
                                </Badge>
                              )}
                            </div>
                          </div>

                          {picked && (
                            <div
                              className="rounded-md border px-2.5 py-1.5 flex flex-col gap-1 text-[11.5px]"
                              style={{
                                borderColor: "var(--border-subtle)",
                                background: "var(--bg-surface-muted)",
                              }}
                            >
                              {loadingDetails[sc.scenarioId] ? (
                                <span style={{ color: "var(--text-muted)" }}>
                                  {t("scenarioComposeSweep.composeLoadingSteps")}
                                </span>
                              ) : steps.length === 0 ? (
                                <span style={{ color: "var(--text-muted)" }}>
                                  {t("scenarioComposeSweep.composeNoSteps")}
                                </span>
                              ) : (
                                steps.map((st) => {
                                  const isOn = selectedRids.includes(st.actionRid);
                                  return (
                                    <label
                                      key={st.actionRid}
                                      className="flex items-center justify-between gap-2 cursor-pointer py-0.5"
                                    >
                                      <span className="flex items-center gap-1.5 min-w-0">
                                        <input
                                          type="checkbox"
                                          checked={isOn}
                                          onChange={() => toggleCherryStep(sc.scenarioId, st.actionRid, allRids)}
                                          data-testid={`compose-step-check-${sc.scenarioId}-${st.actionRid}`}
                                        />
                                        <span className="font-mono text-[11px] truncate">
                                          #{st.seq} {st.actionType}
                                        </span>
                                      </span>
                                      <span className="text-[10.5px] font-mono" style={{ color: "var(--text-muted)" }}>
                                        {st.actorId}
                                      </span>
                                    </label>
                                  );
                                })
                              )}
                            </div>
                          )}
                        </div>
                      );
                    })}
                  </div>
                </div>

                {composeErr && <Callout tone="danger">{composeErr}</Callout>}

                {conflicts.length > 0 && (
                  <Card className="overflow-hidden" data-testid="scenario-compose-conflicts">
                    <CardHeader
                      title={
                        <span className="flex items-center gap-1.5" style={{ color: "var(--text-primary)" }}>
                          <AlertTriangle size={14} style={{ color: "#f59e0b" }} />
                          {t("scenarioComposeSweep.composeConflictTitle", { count: conflicts.length })}
                        </span>
                      }
                      action={<Badge tone="amber" mono>{conflicts.length}</Badge>}
                    />
                    <div className="overflow-x-auto">
                      <table className="console-table compact">
                        <thead>
                          <tr>
                            <th>Object / Property</th>
                            <th>{t("scenarioComposeSweep.composeConflictBaseline")}</th>
                            <th>{t("scenarioComposeSweep.composeConflictWinnerLabel")}</th>
                          </tr>
                        </thead>
                        <tbody>
                          {conflicts.map((c, idx) => {
                            const k = conflictKey(c);
                            return (
                              <tr key={k} data-testid={`compose-conflict-row-${idx}`}>
                                <td className="font-mono text-[12px]">
                                  <strong>
                                    {c.objectType}/{c.pk}
                                  </strong>
                                  {c.property ? `.${c.property}` : ""}
                                  <div>
                                    <Badge tone="amber" mono className="text-[10px]">
                                      {c.kind}
                                    </Badge>
                                  </div>
                                </td>
                                <td className="font-mono text-[11.5px]" style={{ color: "var(--text-muted)" }}>
                                  {fmtVal(c.baseline)}
                                </td>
                                <td>
                                  <div className="flex flex-wrap gap-1.5">
                                    {c.candidates.map((cand) => {
                                      const active = resolutions[k] === cand.scenarioId;
                                      return (
                                        <button
                                          key={cand.scenarioId}
                                          type="button"
                                          onClick={() =>
                                            setResolutions((prev) => ({ ...prev, [k]: cand.scenarioId }))
                                          }
                                          className="rounded-md border px-2 py-1 text-[11.5px] flex items-center gap-1.5 transition-colors"
                                          style={{
                                            borderColor: active ? "var(--accent)" : "var(--border-subtle)",
                                            background: active ? "var(--accent-soft)" : "var(--bg-surface-muted)",
                                            color: "var(--text-primary)",
                                          }}
                                          data-testid={`compose-conflict-pick-${idx}-${cand.scenarioId}`}
                                        >
                                          <Badge tone={active ? "blue" : "neutral"} className="text-[10px]">
                                            {cand.scenarioName || cand.scenarioId.slice(-8)}
                                          </Badge>
                                          <span className="font-mono">
                                            {cand.op === "DELETE" ? "DELETE" : fmtVal(cand.value)}
                                          </span>
                                        </button>
                                      );
                                    })}
                                  </div>
                                </td>
                              </tr>
                            );
                          })}
                        </tbody>
                      </table>
                    </div>
                  </Card>
                )}
              </>
            )}
          </div>
        )}

        {/* ===================== TAB 2: PARAMETER GRID SWEEP ===================== */}
        {tab === "sweep" && (
          <div className="flex flex-col gap-3.5" data-testid="scenario-sweep-pane">
            <div
              className="rounded-lg border px-3 py-2 text-[12px]"
              style={{
                borderColor: "var(--border-subtle)",
                background: "var(--bg-surface-muted)",
                color: "var(--text-secondary)",
              }}
            >
              {t("scenarioComposeSweep.sweepHint")}
            </div>

            <div className="grid grid-cols-1 md:grid-cols-3 gap-3">
              <div>
                <FieldLabel>{t("scenarioComposeSweep.sweepActionLabel")}</FieldLabel>
                <Select
                  className="w-full"
                  value={sweepActionName}
                  onChange={(e) => setSweepActionName(e.target.value)}
                  data-testid="sweep-action-select"
                >
                  {actionList.map((a) => (
                    <option key={a.apiName} value={a.apiName}>
                      {a.displayName || a.apiName} ({a.apiName})
                    </option>
                  ))}
                </Select>
              </div>
              <div>
                <FieldLabel>{t("scenarioComposeSweep.sweepBaseScenarioLabel")}</FieldLabel>
                <Select
                  className="w-full"
                  value={sweepBaseId}
                  onChange={(e) => setSweepBaseId(e.target.value)}
                  data-testid="sweep-base-scenario-select"
                >
                  <option value="">{t("scenarioComposeSweep.sweepBaseNone")}</option>
                  {eligibleSources.map((s) => (
                    <option key={s.scenarioId} value={s.scenarioId}>
                      {s.name} ({s.status})
                    </option>
                  ))}
                </Select>
              </div>
              <div>
                <FieldLabel>{t("scenarioComposeSweep.sweepObjectiveDirLabel")}</FieldLabel>
                <Select
                  className="w-full"
                  value={objectiveDir}
                  onChange={(e) => setObjectiveDir(e.target.value as "maximize" | "minimize")}
                  data-testid="sweep-objective-select"
                >
                  <option value="maximize">{t("scenarioComposeSweep.sweepDirMaximize")}</option>
                  <option value="minimize">{t("scenarioComposeSweep.sweepDirMinimize")}</option>
                </Select>
              </div>
            </div>

            {/* Fixed Parameters */}
            {actionParams.filter((p) => !gridParamNames.has(p.apiName)).length > 0 && (
              <div
                className="rounded-lg border p-3 flex flex-col gap-2"
                style={{ borderColor: "var(--border-subtle)", background: "var(--bg-surface-muted)" }}
              >
                <div className="text-[11.5px] font-semibold" style={{ color: "var(--text-secondary)" }}>
                  {t("scenarioComposeSweep.sweepFixedParamsTitle")}
                </div>
                <div className="grid grid-cols-1 sm:grid-cols-2 md:grid-cols-3 gap-2">
                  {actionParams
                    .filter((p) => !gridParamNames.has(p.apiName))
                    .map((p) => (
                      <div key={p.apiName}>
                        <FieldLabel>
                          {p.apiName}
                          {p.required ? " *" : ""}
                        </FieldLabel>
                        <Input
                          value={fixedRaw[p.apiName] ?? ""}
                          onChange={(e) => setFixedRaw((prev) => ({ ...prev, [p.apiName]: e.target.value }))}
                          placeholder={p.type?.objectType ? `${p.type.objectType} PK` : p.type?.base || "value"}
                          className="w-full"
                          data-testid={`sweep-fixed-param-${p.apiName}`}
                        />
                      </div>
                    ))}
                </div>
              </div>
            )}

            {/* Grid Axes */}
            <div
              className="rounded-lg border p-3 flex flex-col gap-2.5"
              style={{ borderColor: "var(--border-subtle)", background: "var(--bg-surface-muted)" }}
            >
              <div className="flex items-center justify-between gap-2 flex-wrap">
                <span className="text-[11.5px] font-semibold" style={{ color: "var(--text-secondary)" }}>
                  {t("scenarioComposeSweep.sweepGridAxesTitle")}
                </span>
                <div className="flex items-center gap-2">
                  <Badge
                    tone={estimatedVariants > 12 ? "red" : estimatedVariants > 0 ? "blue" : "neutral"}
                    mono
                    data-testid="sweep-variant-count"
                  >
                    {t("scenarioComposeSweep.sweepVariantsCounter", { count: estimatedVariants })}
                  </Badge>
                  <Button
                    size="xs"
                    icon={<Plus size={11} />}
                    disabled={axes.length >= 3 || axes.length >= actionParams.length}
                    onClick={addAxis}
                    data-testid="sweep-add-axis-btn"
                  >
                    {t("scenarioComposeSweep.sweepAddAxisBtn")}
                  </Button>
                </div>
              </div>

              {axes.map((ax, idx) => (
                <div key={ax.id} className="grid grid-cols-1 sm:grid-cols-12 gap-2 items-end">
                  <div className="sm:col-span-4">
                    <FieldLabel>{t("scenarioComposeSweep.sweepAxisParamLabel")}</FieldLabel>
                    <Select
                      className="w-full"
                      value={ax.parameter}
                      onChange={(e) =>
                        setAxes((prev) =>
                          prev.map((item, i) => (i === idx ? { ...item, parameter: e.target.value } : item)),
                        )
                      }
                      data-testid={`sweep-axis-param-${idx}`}
                    >
                      {actionParams.map((p) => (
                        <option key={p.apiName} value={p.apiName}>
                          {p.apiName} ({p.type?.objectType || p.type?.base || p.type?.kind})
                        </option>
                      ))}
                    </Select>
                  </div>
                  <div className="sm:col-span-7">
                    <FieldLabel>{t("scenarioComposeSweep.sweepAxisValuesLabel")}</FieldLabel>
                    <Input
                      value={ax.rawValues}
                      onChange={(e) =>
                        setAxes((prev) =>
                          prev.map((item, i) => (i === idx ? { ...item, rawValues: e.target.value } : item)),
                        )
                      }
                      placeholder={t("scenarioComposeSweep.sweepAxisValuesPlaceholder")}
                      className="w-full"
                      data-testid={`sweep-axis-values-${idx}`}
                    />
                  </div>
                  <div className="sm:col-span-1 flex justify-end">
                    <Button
                      size="xs"
                      variant="ghost"
                      disabled={axes.length <= 1}
                      icon={<Trash2 size={12} />}
                      onClick={() => setAxes((prev) => prev.filter((_, i) => i !== idx))}
                      title={t("scenarioComposeSweep.sweepRemoveAxisBtn")}
                    />
                  </div>
                </div>
              ))}

              <label className="flex items-center gap-2 text-[12px] cursor-pointer pt-1">
                <input
                  type="checkbox"
                  checked={ephemeral}
                  onChange={(e) => setEphemeral(e.target.checked)}
                  data-testid="sweep-ephemeral-toggle"
                />
                <span style={{ color: "var(--text-secondary)" }}>{t("scenarioComposeSweep.sweepEphemeralLabel")}</span>
              </label>

              {estimatedVariants > 12 && (
                <Callout tone="warning">
                  {t("scenarioComposeSweep.sweepGridExceeded", { count: estimatedVariants })}
                </Callout>
              )}
            </div>

            {sweepErr && <Callout tone="danger">{sweepErr}</Callout>}
            {sweepLoading && (
              <div className="py-6 text-center">
                <Spinner />
              </div>
            )}

            {sweepResult && !sweepLoading && (
              <Card className="overflow-hidden" data-testid="scenario-sweep-matrix">
                <CardHeader
                  title={
                    <span className="flex items-center gap-2 flex-wrap">
                      <span>{sweepResult.actionType}</span>
                      <Badge tone="blue" mono data-testid="sweep-summary-badge">
                        {t("scenarioComposeSweep.sweepSummaryBadge", {
                          total: sweepResult.totalVariants,
                          valid: sweepResult.validVariants,
                        })}
                      </Badge>
                      <Badge tone={sweepResult.ephemeral ? "ai" : "green"} data-testid="sweep-mode-badge">
                        {sweepResult.ephemeral
                          ? t("scenarioComposeSweep.sweepEphemeralBadge")
                          : t("scenarioComposeSweep.sweepPersistedBadge")}
                      </Badge>
                    </span>
                  }
                />
                <div className="overflow-x-auto max-h-[340px]">
                  <table className="console-table compact">
                    <thead>
                      <tr>
                        <th>{t("scenarioComposeSweep.sweepColVariant")}</th>
                        <th>{t("scenarioComposeSweep.sweepColStatus")}</th>
                        <th>{t("scenarioComposeSweep.sweepColPareto")}</th>
                        <th>{t("scenarioComposeSweep.sweepColMetrics")}</th>
                        <th>{t("scenarioComposeSweep.sweepColAction")}</th>
                      </tr>
                    </thead>
                    <tbody>
                      {sweepResult.variants.map((v) => {
                        const persistedId = materializedIds[v.variantIndex] || v.scenarioId;
                        return (
                          <tr key={v.variantIndex} data-testid={`sweep-variant-row-${v.variantIndex}`}>
                            <td className="font-mono text-[11.5px]">
                              <div className="font-semibold">{v.name}</div>
                              <div className="text-[10.5px]" style={{ color: "var(--text-muted)" }}>
                                {Object.entries(v.gridValues ?? {})
                                  .map(([k, val]) => `${k}=${fmtVal(val)}`)
                                  .join(" · ")}
                              </div>
                            </td>
                            <td>
                              {v.valid ? (
                                <Badge tone="green">
                                  <CheckCircle2 size={10} />
                                  {t("scenarioComposeSweep.sweepStatusValid")}
                                </Badge>
                              ) : (
                                <div className="flex flex-col gap-0.5">
                                  <Badge tone="red">{t("scenarioComposeSweep.sweepStatusInvalid")}</Badge>
                                  {v.violatedCode && (
                                    <span className="text-[10px] font-mono" style={{ color: "var(--text-muted)" }}>
                                      {v.violatedCode}
                                    </span>
                                  )}
                                </div>
                              )}
                            </td>
                            <td>
                              {v.isParetoOptimal ? (
                                <Badge tone="ai" data-testid={`sweep-pareto-badge-${v.variantIndex}`}>
                                  <Award size={10} />
                                  {t("scenarioComposeSweep.sweepParetoBadge")}
                                </Badge>
                              ) : (
                                <span className="text-[11px]" style={{ color: "var(--text-muted)" }}>
                                  —
                                </span>
                              )}
                            </td>
                            <td className="font-mono-num text-[11.5px]">
                              {v.valid ? (
                                <div className="flex flex-wrap gap-1.5">
                                  {(v.metrics ?? []).map((mv) => (
                                    <Badge
                                      key={mv.metricId}
                                      tone={mv.delta > 0 ? "green" : mv.delta < 0 ? "amber" : "neutral"}
                                      mono
                                    >
                                      {mv.delta > 0 ? (
                                        <TrendingUp size={10} />
                                      ) : mv.delta < 0 ? (
                                        <TrendingDown size={10} />
                                      ) : null}
                                      {mv.property}: {mv.scenarioValue} ({mv.delta >= 0 ? `+${mv.delta}` : mv.delta})
                                    </Badge>
                                  ))}
                                </div>
                              ) : (
                                <span className="text-[11px]" style={{ color: "var(--text-muted)" }}>
                                  {v.errorMessage || "—"}
                                </span>
                              )}
                            </td>
                            <td>
                              {v.valid ? (
                                persistedId ? (
                                  <Badge tone="green" mono data-testid={`sweep-materialized-badge-${v.variantIndex}`}>
                                    {t("scenarioComposeSweep.sweepMaterializedBadge")} ({persistedId.slice(-8)})
                                  </Badge>
                                ) : (
                                  <Button
                                    size="xs"
                                    variant="primary"
                                    icon={<Rocket size={11} />}
                                    loading={materializingIdx === v.variantIndex}
                                    onClick={() => void handleMaterialize(v)}
                                    data-testid={`sweep-materialize-btn-${v.variantIndex}`}
                                  >
                                    {t("scenarioComposeSweep.sweepMaterializeBtn")}
                                  </Button>
                                )
                              ) : (
                                <span className="text-[11px]" style={{ color: "var(--text-muted)" }}>
                                  —
                                </span>
                              )}
                            </td>
                          </tr>
                        );
                      })}
                    </tbody>
                  </table>
                </div>
              </Card>
            )}
          </div>
        )}
      </div>
    </Modal>
  );
}
