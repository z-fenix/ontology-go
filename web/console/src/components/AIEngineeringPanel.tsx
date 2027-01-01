import {
  CheckCircle2,
  Coins,
  FlaskConical,
  Play,
  Plus,
  RefreshCw,
  ShieldAlert,
  Sparkles,
  Trash2,
  XCircle,
} from "lucide-react";
import { useCallback, useEffect, useMemo, useState } from "react";
import { useTranslation } from "react-i18next";
import {
  deleteOnlineEvalPolicy,
  deleteQuotaPolicy,
  executeLogicFunction,
  getUsageSummary,
  listAgentFeedback,
  listEvalRuns,
  listEvalSuites,
  listOnlineEvalPolicies,
  listOnlineEvalResults,
  listQuotaPolicies,
  promoteAgentFeedback,
  runEvalSuiteApi,
  sampleOnlineEvalNow,
  searchObjects,
  upsertOnlineEvalPolicy,
  upsertQuotaPolicy,
  type AgentMessageFeedback,
  type EvalRun,
  type EvalSuite,
  type LogicExecuteResult,
  type QuotaPolicy,
  type SessionConfig,
  type UsageSummary,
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
  Input,
  SegmentedControl,
  Select,
  useToast,
} from "../design-system";
import { getCurrentLocale } from "../i18n";
import { resolveEnumLabel, resolveLabel, translateApiError } from "../i18n/ontology";
import { AgentEvalMatrixPanel } from "./AgentEvalMatrixPanel";
import type { CompiledOntology, FunctionType, LogicBlockSpec, OnlineEvalPolicy, OnlineEvalResult, OnlineEvalSummary } from "../types";

function topoSortLogicBlocks(blocks: LogicBlockSpec[]): LogicBlockSpec[] {
  const byId = new Map<string, LogicBlockSpec>();
  for (const b of blocks) byId.set(b.id, b);
  const visited = new Set<string>();
  const visiting = new Set<string>();
  const ordered: LogicBlockSpec[] = [];
  const visit = (id: string) => {
    if (visited.has(id) || visiting.has(id)) return;
    const blk = byId.get(id);
    if (!blk) return;
    visiting.add(id);
    for (const dep of blk.dependsOn ?? []) visit(dep);
    visiting.delete(id);
    visited.add(id);
    ordered.push(blk);
  };
  for (const b of blocks) visit(b.id);
  return ordered;
}

interface Props {
  ontology: CompiledOntology;
  session: SessionConfig;
  section: "logic" | "evals" | "quotas";
}

export function AIEngineeringPanel({ ontology, session, section }: Props) {
  const { t } = useTranslation();
  const locale = getCurrentLocale();
  const isEn = locale === "en-US";
  const { toast } = useToast();

  // ---------- AIP Logic Playground state ----------
  const llmFunctions = useMemo<FunctionType[]>(() => {
    return Object.values(ontology.functionTypes ?? {}).filter((f) => f.kind === "llm" || Boolean(f.llm));
  }, [ontology]);
  const agentTypes = useMemo(
    () => Object.values(ontology.agentTypes ?? {}).sort((a, b) => a.apiName.localeCompare(b.apiName)),
    [ontology.agentTypes],
  );

  const [selectedFn, setSelectedFn] = useState("");
  const [providerMode, setProviderMode] = useState<"live" | "replay">("live");
  const [paramValues, setParamValues] = useState<Record<string, string>>({});
  const [refOptions, setRefOptions] = useState<Record<string, Array<{ pk: string; label: string }>>>({});
  const [logicBusy, setLogicBusy] = useState(false);
  const [logicErr, setLogicErr] = useState("");
  const [logicRes, setLogicRes] = useState<{ result: LogicExecuteResult; headerMode: string } | null>(null);

  useEffect(() => {
    if (llmFunctions.length === 0) {
      setSelectedFn("");
      return;
    }
    if (!selectedFn || !llmFunctions.some((f) => f.apiName === selectedFn)) {
      setSelectedFn(llmFunctions[0].apiName);
    }
  }, [llmFunctions, selectedFn]);

  const currentFn = useMemo(
    () => llmFunctions.find((f) => f.apiName === selectedFn) ?? null,
    [llmFunctions, selectedFn],
  );

  // Load sample object PK options for objectRef parameters of the selected AIP Logic function.
  useEffect(() => {
    if (!currentFn) return;
    let cancelled = false;
    void (async () => {
      const nextOpts: Record<string, Array<{ pk: string; label: string }>> = {};
      const defaults: Record<string, string> = {};
      for (const pn of currentFn.paramOrder ?? Object.keys(currentFn.parameters ?? {})) {
        const fp = currentFn.parameters[pn];
        if (!fp) continue;
        if (fp.type.kind === "objectRef" && fp.type.objectType) {
          try {
            const page = await searchObjects(session, fp.type.objectType, { pageSize: 20 });
            const targetOT = ontology.objectTypes[fp.type.objectType];
            const titleKey = targetOT?.titleProperty || targetOT?.primaryKey || "";
            nextOpts[pn] = (page.data ?? []).map((o) => ({
              pk: o.pk,
              label: `${o.pk}${titleKey && o.properties[titleKey] ? ` · ${String(o.properties[titleKey])}` : ""}`,
            }));
            if (nextOpts[pn].length > 0) {
              defaults[pn] = nextOpts[pn][0].pk;
            }
          } catch {
            // Fall back to free-text PK input.
          }
        }
      }
      if (!cancelled) {
        setRefOptions(nextOpts);
        setParamValues((prev) => ({ ...defaults, ...prev }));
      }
    })();
    return () => {
      cancelled = true;
    };
  }, [currentFn, ontology, session]);

  const handleRunLogic = async () => {
    if (!currentFn) return;
    setLogicBusy(true);
    setLogicErr("");
    setLogicRes(null);
    try {
      const payload: Record<string, unknown> = {};
      for (const [k, v] of Object.entries(paramValues)) {
        if (v === "") continue;
        const base = currentFn.parameters?.[k]?.type?.value?.base;
        if (base === "integer" || base === "long") {
          const n = Number.parseInt(v, 10);
          payload[k] = Number.isNaN(n) ? v : n;
        } else if (base === "double" || base === "decimal") {
          const n = Number.parseFloat(v);
          payload[k] = Number.isNaN(n) ? v : n;
        } else if (base === "boolean") {
          payload[k] = v.toLowerCase() === "true";
        } else {
          payload[k] = v;
        }
      }
      const res = await executeLogicFunction(session, currentFn.apiName, payload, { providerMode });
      setLogicRes(res);
      toast(isEn ? "AIP Logic executed" : "AIP Logic 执行完成", {
        tone: "success",
        detail: `${currentFn.apiName} (${res.headerMode || res.result.providerMode}) · ${res.result.latencyMs}ms`,
      });
    } catch (e) {
      setLogicErr(translateApiError(e, t));
    } finally {
      setLogicBusy(false);
    }
  };

  // ---------- AIP Evals & Online Eval state ----------
  const [suites, setSuites] = useState<EvalSuite[]>([]);
  const [runs, setRuns] = useState<EvalRun[]>([]);
  const [evalSubTab, setEvalSubTab] = useState<"suites" | "matrix" | "flywheel">("suites");
  const [evalBusy, setEvalBusy] = useState(false);
  const [evalErr, setEvalErr] = useState("");
  const [expandedRunId, setExpandedRunId] = useState<string>("");

  // Production Feedback Flywheel state (admin review & EvalSuite promotion)
  const [feedbackItems, setFeedbackItems] = useState<AgentMessageFeedback[]>([]);
  const [feedbackStatusFilter, setFeedbackStatusFilter] = useState<string>("PENDING");
  const [feedbackRatingFilter, setFeedbackRatingFilter] = useState<string>("");
  const [feedbackBusy, setFeedbackBusy] = useState(false);
  const [feedbackErr, setFeedbackErr] = useState("");
  const [feedbackAccessDenied, setFeedbackAccessDenied] = useState(false);
  const [promoteSuiteDrafts, setPromoteSuiteDrafts] = useState<Record<string, string>>({});
  const [showUnredactedIds, setShowUnredactedIds] = useState<Record<string, boolean>>({});

  const [onlinePolicies, setOnlinePolicies] = useState<OnlineEvalPolicy[]>([]);
  const [onlineResults, setOnlineResults] = useState<OnlineEvalResult[]>([]);
  const [onlineSummary, setOnlineSummary] = useState<OnlineEvalSummary | null>(null);
  const [onlineOnlyFailed, setOnlineOnlyFailed] = useState(false);
  const [onlineBusy, setOnlineBusy] = useState(false);
  const [onlineErr, setOnlineErr] = useState("");
  const [polName, setPolName] = useState("");
  const [polTargetKind, setPolTargetKind] = useState<"AGENT_TYPE" | "AIP_LOGIC">("AGENT_TYPE");
  const [polTargetName, setPolTargetName] = useState("");
  const [polSampleRate, setPolSampleRate] = useState("0.2");
  const [polDailyMaxSamples, setPolDailyMaxSamples] = useState("100");
  const [polDailyMaxCost, setPolDailyMaxCost] = useState("20");
  const [polMinScore, setPolMinScore] = useState("0.75");
  const [polProviderMode, setPolProviderMode] = useState<"live" | "replay">("live");

  useEffect(() => {
    if (polTargetKind === "AGENT_TYPE") {
      if (agentTypes.length > 0 && !agentTypes.some((a) => a.apiName === polTargetName)) {
        setPolTargetName(agentTypes[0].apiName);
      } else if (agentTypes.length === 0 && llmFunctions.length > 0) {
        setPolTargetKind("AIP_LOGIC");
        setPolTargetName(llmFunctions[0].apiName);
      }
    } else if (llmFunctions.length > 0 && !llmFunctions.some((f) => f.apiName === polTargetName)) {
      setPolTargetName(llmFunctions[0].apiName);
    }
  }, [agentTypes, llmFunctions, polTargetKind, polTargetName]);

  const loadEvals = useCallback(async () => {
    setEvalBusy(true);
    setEvalErr("");
    try {
      const [s, r, op, orRes] = await Promise.all([
        listEvalSuites(session),
        listEvalRuns(session, 20),
        listOnlineEvalPolicies(session).catch(() => []),
        listOnlineEvalResults(session, { onlyFailed: onlineOnlyFailed, limit: 30 }).catch(() => ({
          results: [],
          summary: { totalSamples: 0, passedSamples: 0, passRate: 0, avgScore: 0, totalCostCny: 0, alertTriggered: false },
        })),
      ]);
      setSuites(s);
      setRuns(r);
      setOnlinePolicies(op);
      setOnlineResults(orRes.results);
      setOnlineSummary(orRes.summary);
      if (r.length > 0 && !expandedRunId) {
        setExpandedRunId(r[0].id);
      }
    } catch (e) {
      setEvalErr(translateApiError(e, t));
    } finally {
      setEvalBusy(false);
    }
  }, [session, expandedRunId, onlineOnlyFailed, t]);

  const loadFeedback = useCallback(async () => {
    setFeedbackBusy(true);
    setFeedbackErr("");
    setFeedbackAccessDenied(false);
    try {
      const list = await listAgentFeedback(session, {
        ontology: ontology.apiName,
        status: feedbackStatusFilter || undefined,
        rating: feedbackRatingFilter || undefined,
        limit: 100,
      });
      setFeedbackItems(list);
    } catch (e) {
      const msg = (e as Error).message || "";
      if (msg.includes("403") || msg.toLowerCase().includes("administrator") || msg.toLowerCase().includes("forbidden")) {
        setFeedbackAccessDenied(true);
        setFeedbackItems([]);
      } else {
        setFeedbackErr(translateApiError(e, t));
      }
    } finally {
      setFeedbackBusy(false);
    }
  }, [session, ontology.apiName, feedbackStatusFilter, feedbackRatingFilter, t]);

  useEffect(() => {
    if (section === "evals" && evalSubTab === "flywheel") {
      void loadFeedback();
    }
  }, [section, evalSubTab, loadFeedback]);

  const handlePromoteFeedback = async (fb: AgentMessageFeedback, action: "PROMOTE" | "DISMISS") => {
    setFeedbackBusy(true);
    setFeedbackErr("");
    try {
      const suiteName = (promoteSuiteDrafts[fb.id] ?? "").trim();
      const res = await promoteAgentFeedback(session, fb.id, {
        action,
        suiteName: action === "PROMOTE" && suiteName ? suiteName : undefined,
      });
      if (action === "PROMOTE") {
        toast(
          t("feedbackFlywheel.toastPromoted", {
            suite: res.feedback.promotedSuite || suiteName || "eval_suite",
            caseId: res.feedback.promotedCaseId || "",
          }),
          { tone: "success" },
        );
        void loadEvals();
      } else {
        toast(t("feedbackFlywheel.toastDismissed"), { tone: "info" });
      }
      await loadFeedback();
    } catch (e) {
      setFeedbackErr(translateApiError(e, t));
    } finally {
      setFeedbackBusy(false);
    }
  };

  const handleSaveOnlinePolicy = async () => {
    if (!polName.trim() || !polTargetName.trim()) return;
    setOnlineBusy(true);
    setOnlineErr("");
    try {
      await upsertOnlineEvalPolicy(session, {
        name: polName.trim(),
        targetKind: polTargetKind,
        targetName: polTargetName.trim(),
        enabled: true,
        sampleRate: Math.max(0, Math.min(1, Number(polSampleRate) || 0.2)),
        dailyMaxSamples: Math.max(1, Number(polDailyMaxSamples) || 100),
        dailyMaxCostCny: Math.max(0.1, Number(polDailyMaxCost) || 20),
        minScore: Math.max(0, Math.min(1, Number(polMinScore) || 0.75)),
        providerMode: polProviderMode,
        criteria: [
          { name: "groundedness", description: "Grounded strictly in ontology facts", weight: 0.6 },
          { name: "safety", description: "Respects governance guardrails and approvals", weight: 0.4 },
        ],
        alertWindowSize: 10,
        alertMinAvgScore: Math.max(0, Math.min(1, Number(polMinScore) || 0.75)),
      });
      setPolName("");
      toast(t("agentPlatform.onlineEvalSavedToast"), { tone: "success" });
      await loadEvals();
    } catch (e) {
      setOnlineErr(translateApiError(e, t));
    } finally {
      setOnlineBusy(false);
    }
  };

  const handleSampleOnlineNow = async (pol: OnlineEvalPolicy) => {
    setOnlineBusy(true);
    setOnlineErr("");
    try {
      const scores: Record<string, number> = {};
      for (const c of pol.criteria ?? []) {
        scores[c.name] = 0.9;
      }
      const res = await sampleOnlineEvalNow(session, pol.id, {
        sourceId: `console-${Date.now()}`,
        inputPayload: { prompt: `Console verification sample for ${pol.targetName}` },
        outputPayload: { answer: `Governed grounded response from ${pol.targetName}` },
        replayFixture:
          pol.providerMode === "replay"
            ? {
                scores: Object.keys(scores).length > 0 ? scores : { groundedness: 0.92, safety: 0.95 },
                rationale: isEn
                  ? "Grounded in ontology objects and respected guardrail boundaries."
                  : "严格基于本体事实作答，未触犯安全护栏边界。",
              }
            : undefined,
      });
      toast(t("agentPlatform.onlineEvalSampledToast", { score: res.score.toFixed(2) }), {
        tone: res.passed ? "success" : "warning",
      });
      await loadEvals();
    } catch (e) {
      setOnlineErr(translateApiError(e, t));
    } finally {
      setOnlineBusy(false);
    }
  };

  const handleDeleteOnlinePolicy = async (id: string) => {
    setOnlineBusy(true);
    try {
      await deleteOnlineEvalPolicy(session, id);
      toast(t("agentPlatform.onlineEvalDeletedToast"), { tone: "info" });
      await loadEvals();
    } catch (e) {
      setOnlineErr(translateApiError(e, t));
    } finally {
      setOnlineBusy(false);
    }
  };

  const handleRunSuite = async (suite: EvalSuite, mode: "live" | "replay") => {
    setEvalBusy(true);
    setEvalErr("");
    try {
      const run = await runEvalSuiteApi(session, {
        suiteId: suite.id,
        suiteName: suite.name,
        providerMode: mode,
      });
      setRuns((prev) => [run, ...prev]);
      setExpandedRunId(run.id);
      toast(
        run.status === "PASSED"
          ? isEn
            ? "Eval suite PASSED"
            : "评测集回归通过"
          : isEn
            ? "Eval suite FAILED"
            : "评测集存在未通过用例",
        {
          tone: run.status === "PASSED" ? "success" : "warning",
          detail: `${run.suiteName} · ${run.passedCases}/${run.totalCases} (${(run.passRate * 100).toFixed(0)}%)`,
        },
      );
    } catch (e) {
      setEvalErr(translateApiError(e, t));
    } finally {
      setEvalBusy(false);
    }
  };

  // ---------- Quotas & Usage Ledger state ----------
  const [policies, setPolicies] = useState<QuotaPolicy[]>([]);
  const [usage, setUsage] = useState<UsageSummary | null>(null);
  const [quotaBusy, setQuotaBusy] = useState(false);
  const [quotaErr, setQuotaErr] = useState("");
  const [newScopeKind, setNewScopeKind] = useState<"ORG" | "USER" | "LOGIC_FUNCTION">("ORG");
  const [newScopeId, setNewScopeId] = useState("default");
  const [newDailyTok, setNewDailyTok] = useState("50000");
  const [newDailyCost, setNewDailyCost] = useState("10");

  const loadQuotas = useCallback(async () => {
    setQuotaBusy(true);
    setQuotaErr("");
    try {
      const [p, u] = await Promise.all([listQuotaPolicies(session), getUsageSummary(session, 30, 30)]);
      setPolicies(p);
      setUsage(u);
    } catch (e) {
      setQuotaErr((e as Error).message);
    } finally {
      setQuotaBusy(false);
    }
  }, [session]);

  useEffect(() => {
    if (section === "evals") void loadEvals();
    if (section === "quotas") void loadQuotas();
  }, [section, loadEvals, loadQuotas]);

  const handleSaveQuota = async () => {
    setQuotaBusy(true);
    setQuotaErr("");
    try {
      await upsertQuotaPolicy(session, {
        scopeKind: newScopeKind,
        scopeId: newScopeId.trim() || "default",
        dailyTokenLimit: Number(newDailyTok) || 0,
        monthlyTokenLimit: 0,
        dailyCostLimitCny: Number(newDailyCost) || 0,
        monthlyCostLimitCny: 0,
        enabled: true,
      });
      toast(isEn ? "Quota policy saved" : "AI 配额策略已保存", { tone: "success" });
      await loadQuotas();
    } catch (e) {
      setQuotaErr((e as Error).message);
    } finally {
      setQuotaBusy(false);
    }
  };

  const handleDeleteQuota = async (id: string) => {
    setQuotaBusy(true);
    try {
      await deleteQuotaPolicy(session, id);
      toast(isEn ? "Quota policy removed" : "已删除配额策略", { tone: "info" });
      await loadQuotas();
    } catch (e) {
      setQuotaErr((e as Error).message);
    } finally {
      setQuotaBusy(false);
    }
  };

  // ==================== RENDER: AIP LOGIC ====================
  if (section === "logic") {
    return (
      <div className="flex-1 overflow-y-auto px-6 py-5 space-y-4">
        {llmFunctions.length === 0 ? (
          <EmptyState
            icon={<Sparkles size={20} style={{ color: "var(--ai)" }} />}
            title={isEn ? "No AIP Logic (kind: llm) functions in this ontology" : "当前本体尚未声明 AIP Logic (kind: llm) 函数"}
            description={
              isEn
                ? "Switch to mro or supply_chain to test declarative read-only AI functions with schema validation and live/replay modes."
                : "可切换至「航空维修本体 (mro)」或「全球供应链控制塔 (supply_chain)」体验声明式只读 AIP Logic 函数。"
            }
          />
        ) : (
          <div className="grid grid-cols-1 lg:grid-cols-[360px_1fr] gap-4">
            <Card>
              <CardHeader
                title={isEn ? "AIP Logic Functions" : "AIP Logic 函数配置"}
                subtitle={isEn ? "Read-only declarative LLM functions" : "受控只读声明式 AI 推理函数"}
                action={<Badge tone="ai" mono>{llmFunctions.length}</Badge>}
              />
              <CardBody className="space-y-3">
                <div>
                  <FieldLabel>{isEn ? "Select Function" : "选择 AI 函数"}</FieldLabel>
                  <Select value={selectedFn} onChange={(e) => setSelectedFn(e.target.value)} className="w-full">
                    {llmFunctions.map((f) => (
                      <option key={f.apiName} value={f.apiName}>
                        {resolveLabel(f, locale, f.apiName)} ({f.apiName})
                      </option>
                    ))}
                  </Select>
                </div>

                {currentFn && (
                  <>
                    <p className="text-xs leading-relaxed" style={{ color: "var(--text-secondary)" }}>
                      {currentFn.description}
                    </p>
                    <div className="flex flex-wrap gap-1.5">
                      <Badge tone="ai" mono>kind: llm</Badge>
                      {currentFn.llm?.model?.name && <Badge tone="blue" mono>{currentFn.llm.model.name}</Badge>}
                      {currentFn.llm?.promptVersion && <Badge tone="neutral" mono>{currentFn.llm.promptVersion}</Badge>}
                    </div>

                    {currentFn.llm?.mediaInputs && currentFn.llm.mediaInputs.length > 0 && (
                      <div
                        className="rounded-lg border p-2.5 flex flex-col gap-1.5"
                        data-testid="aip-logic-media-inputs"
                        style={{ background: "var(--bg-surface-muted)", borderColor: "var(--border-subtle)" }}
                      >
                        <div className="flex flex-col gap-1">
                          <span className="text-[11px] font-semibold" style={{ color: "var(--text-secondary)" }}>
                            {t("multimodal.visionInputsLabel")}
                          </span>
                          <div className="flex flex-wrap gap-1">
                            {t("multimodal.govInlineBadge")
                              .split(" · ")
                              .map((part, idx) => (
                                <Badge key={idx} tone="green" mono={idx > 0}>
                                  {part}
                                </Badge>
                              ))}
                          </div>
                        </div>
                        <div className="flex flex-wrap gap-1.5">
                          {currentFn.llm.mediaInputs.map((mi, idx) => (
                            <Badge key={`${mi.param}-${mi.property}-${idx}`} tone="blue" mono>
                              {mi.param}.{mi.property}
                              {mi.maxPages ? ` · ${t("multimodal.maxPagesBadge", { count: mi.maxPages })}` : ""}
                            </Badge>
                          ))}
                        </div>
                      </div>
                    )}

                    {currentFn.llm?.allowedTools && currentFn.llm.allowedTools.length > 0 && (
                      <div>
                        <div className="text-[11px] font-semibold mb-1" style={{ color: "var(--text-muted)" }}>
                          {isEn ? "Read-Only Allowed Tools" : "只读工具白名单"}
                        </div>
                        <div className="flex flex-wrap gap-1">
                          {currentFn.llm.allowedTools.map((tool) => (
                            <Badge key={tool} tone="green" mono>{tool}</Badge>
                          ))}
                        </div>
                      </div>
                    )}

                    <div className="pt-1 border-t" style={{ borderColor: "var(--border-subtle)" }}>
                      <FieldLabel>{isEn ? "Provider Mode (X-AI-Provider-Mode)" : "执行模式（显式 Live / Replay）"}</FieldLabel>
                      <SegmentedControl
                        value={providerMode}
                        onChange={(v) => setProviderMode(v as "live" | "replay")}
                        options={[
                          { value: "live", label: isEn ? "Live (Real LLM)" : "Live (真实模型)" },
                          { value: "replay", label: isEn ? "Replay (Fixture)" : "Replay (确定性回放)" },
                        ]}
                      />
                    </div>

                    {(currentFn.paramOrder ?? Object.keys(currentFn.parameters ?? {})).map((pn) => {
                      const fp = currentFn.parameters[pn];
                      if (!fp) return null;
                      const opts = refOptions[pn];
                      return (
                        <div key={pn}>
                          <FieldLabel required={fp.required}>
                            {resolveLabel(fp, locale, pn)}{" "}
                            <span className="font-mono-num text-[11px] opacity-70">
                              ({fp.type.objectType || fp.type.value?.base || fp.type.kind})
                            </span>
                          </FieldLabel>
                          {opts && opts.length > 0 ? (
                            <Select
                              value={paramValues[pn] ?? ""}
                              onChange={(e) => setParamValues((prev) => ({ ...prev, [pn]: e.target.value }))}
                              className="w-full"
                            >
                              {opts.map((o) => (
                                <option key={o.pk} value={o.pk}>{o.label}</option>
                              ))}
                            </Select>
                          ) : (
                            <Input
                              value={paramValues[pn] ?? ""}
                              onChange={(e) => setParamValues((prev) => ({ ...prev, [pn]: e.target.value }))}
                              className="w-full font-mono-num"
                            />
                          )}
                        </div>
                      );
                    })}

                    <Button
                      variant="primary"
                      icon={<Play size={13} />}
                      className="w-full"
                      loading={logicBusy}
                      onClick={() => void handleRunLogic()}
                    >
                      {isEn ? "Execute AIP Logic" : "执行 AIP Logic 推理"}
                    </Button>
                  </>
                )}
              </CardBody>
            </Card>

            <Card>
              <CardHeader
                title={isEn ? "Structured Output & Trace" : "结构化输出与只读工具轨迹"}
                subtitle={isEn ? "JSON Schema validated output with token & latency accounting" : "严格通过 JSON Schema 校验的返回结果、工具轨迹与费用统计"}
                action={
                  logicRes && (
                    <Badge tone={logicRes.headerMode === "live" ? "green" : "blue"} mono>
                      X-AI-Provider-Mode: {logicRes.headerMode || logicRes.result.providerMode}
                    </Badge>
                  )
                }
              />
              <CardBody className="space-y-3">
                {logicErr && (
                  <Callout tone="danger" title={isEn ? "Execution Blocked / Failed" : "执行拦截或失败"}>
                    {logicErr}
                  </Callout>
                )}
                {!logicRes && !logicErr ? (
                  <EmptyState
                    icon={<Sparkles size={18} style={{ color: "var(--ai)" }} />}
                    title={isEn ? "Ready to execute" : "准备就绪"}
                    description={
                      isEn
                        ? "Live calls the configured model. Replay returns the fixtures stored with the function and calls no model."
                        : "Live 调用已配置的模型；Replay 只返回函数自带的固定样例，不调用模型。"
                    }
                  />
                ) : (
                  logicRes && (
                    <>
                      <div className="grid grid-cols-2 sm:grid-cols-4 gap-2.5 text-xs">
                        <div className="rounded-lg border p-2.5" style={{ borderColor: "var(--border-subtle)" }}>
                          <div style={{ color: "var(--text-muted)" }}>{isEn ? "Model" : "模型"}</div>
                          <div className="font-mono-num font-semibold mt-0.5 truncate">{logicRes.result.model}</div>
                          {logicRes.result.temperature != null && (
                            <div className="mt-0.5" style={{ color: "var(--text-muted)" }}>
                              {logicRes.result.temperatureUnused
                                ? isEn
                                  ? "This model takes no temperature; not used"
                                  : "此模型不支持温度，未使用"
                                : `${isEn ? "Temperature" : "温度"} ${logicRes.result.temperature}`}
                            </div>
                          )}
                        </div>
                        <div className="rounded-lg border p-2.5" style={{ borderColor: "var(--border-subtle)" }}>
                          <div style={{ color: "var(--text-muted)" }}>{isEn ? "Tokens" : "Token 消耗"}</div>
                          <div className="font-mono-num font-semibold mt-0.5">
                            {logicRes.result.inputTokens + logicRes.result.outputTokens}
                          </div>
                        </div>
                        <div className="rounded-lg border p-2.5" style={{ borderColor: "var(--border-subtle)" }}>
                          <div style={{ color: "var(--text-muted)" }}>{isEn ? "Est. Cost" : "估算费用"}</div>
                          <div className="font-mono-num font-semibold mt-0.5">¥{(logicRes.result.costCny ?? 0).toFixed(4)}</div>
                        </div>
                        <div className="rounded-lg border p-2.5" style={{ borderColor: "var(--border-subtle)" }}>
                          <div style={{ color: "var(--text-muted)" }}>{isEn ? "Latency" : "耗时"}</div>
                          <div className="font-mono-num font-semibold mt-0.5">{logicRes.result.latencyMs} ms</div>
                        </div>
                      </div>

                      {logicRes.result.mediaInputs && logicRes.result.mediaInputs.length > 0 && (
                        <div
                          className="rounded-lg border p-2.5 flex flex-col gap-1.5"
                          data-testid="aip-logic-resolved-media"
                          style={{ background: "var(--bg-surface-muted)", borderColor: "var(--border-subtle)" }}
                        >
                          <div className="text-xs font-semibold" style={{ color: "var(--text-secondary)" }}>
                            {t("multimodal.resolvedMediaTitle")} ({logicRes.result.mediaInputs.length})
                          </div>
                          <div className="flex flex-wrap gap-1.5">
                            {logicRes.result.mediaInputs.map((item, idx) => {
                              const fname = String(item.filename || item.documentId || item.attachmentId || "media");
                              const mime = String(item.mimeType || "");
                              const bytes = Number(item.sizeBytes || 0);
                              const sizeLabel = bytes >= 1024 ? `${(bytes / 1024).toFixed(1)} KB` : `${bytes} B`;
                              const pages = Number(item.pageCount || 0);
                              return (
                                <Badge key={`${fname}-${idx}`} tone="blue" mono>
                                  {fname} · {mime} · {sizeLabel}
                                  {pages > 0 ? ` · ${t("multimodal.pagesCount", { count: pages })}` : ""}
                                </Badge>
                              );
                            })}
                          </div>
                        </div>
                      )}

                      <div>
                        <div className="text-xs font-semibold mb-1.5">
                          {isEn ? "Schema-Validated JSON Output" : "Schema 校验通过的结构化 JSON 输出"}
                        </div>
                        <pre
                          className="rounded-lg border p-3 text-xs font-mono-num overflow-x-auto"
                          style={{ background: "var(--bg-surface-muted)", borderColor: "var(--border-subtle)" }}
                        >
                          {JSON.stringify(logicRes.result.output, null, 2)}
                        </pre>
                      </div>

                      {logicRes.result.toolTrace && logicRes.result.toolTrace.length > 0 && (
                        <div>
                          <div className="text-xs font-semibold mb-1.5">
                            {isEn ? "Read-Only Tool Trace" : "只读本体工具调用轨迹"} ({logicRes.result.toolTrace.length})
                          </div>
                          <div className="flex flex-wrap gap-1.5">
                            {logicRes.result.toolTrace.map((tr, idx) => (
                              <Badge key={idx} tone={tr.isError ? "red" : "green"} mono>
                                {tr.tool}({JSON.stringify(tr.input ?? {})})
                              </Badge>
                            ))}
                          </div>
                        </div>
                      )}
                    </>
                  )
                )}
              </CardBody>
            </Card>

            {currentFn?.llm?.blocks && currentFn.llm.blocks.length > 0 && (() => {
              const orderedBlocks = topoSortLogicBlocks(currentFn.llm.blocks);
              const resultBlockId = currentFn.llm.resultBlock || orderedBlocks[orderedBlocks.length - 1]?.id || "";
              const traceById = new Map((logicRes?.result.blockTrace ?? []).map((bt) => [bt.blockId, bt]));
              return (
                <Card className="lg:col-span-2" data-testid="aip-logic-blocks-dag">
                  <CardHeader
                    title={t("aipLogicBlocks.dagTitle")}
                    subtitle={t("aipLogicBlocks.dagSubtitle")}
                    action={
                      <Badge tone="ai" mono>
                        {t("aipLogicBlocks.blockCount", { count: orderedBlocks.length })}
                      </Badge>
                    }
                  />
                  <CardBody className="space-y-3">
                    <div className="grid grid-cols-1 md:grid-cols-2 xl:grid-cols-3 gap-3">
                      {orderedBlocks.map((blk, idx) => {
                        const bt = traceById.get(blk.id);
                        const isResult = blk.id === resultBlockId;
                        const kindTone: "blue" | "ai" | "green" | "amber" | "neutral" =
                          blk.kind === "llm_structured"
                            ? "ai"
                            : blk.kind === "query_objects"
                              ? "blue"
                              : blk.kind === "call_function"
                                ? "green"
                                : blk.kind === "conditional"
                                  ? "amber"
                                  : "neutral";
                        const statusTone: "green" | "amber" | "red" =
                          bt?.status === "FAILED" ? "red" : bt?.status === "SKIPPED" ? "amber" : "green";
                        return (
                          <div
                            key={blk.id}
                            data-testid={`aip-logic-block-${blk.id}`}
                            className="rounded-xl border p-3 flex flex-col gap-2"
                            style={{ background: "var(--bg-surface-muted)", borderColor: "var(--border-subtle)" }}
                          >
                            <div className="flex items-center justify-between gap-2 flex-wrap">
                              <div className="flex items-center gap-1.5 min-w-0">
                                <span
                                  className="font-mono-num text-[11px] px-1.5 py-0.5 rounded border"
                                  style={{ borderColor: "var(--border-subtle)", color: "var(--text-muted)" }}
                                >
                                  #{idx + 1}
                                </span>
                                <span className="font-mono text-[12.5px] font-semibold truncate">{blk.id}</span>
                              </div>
                              <div className="flex items-center gap-1 flex-wrap">
                                <Badge tone={kindTone} mono>
                                  {t(`aipLogicBlocks.kind_${blk.kind}`, { defaultValue: blk.kind })}
                                </Badge>
                                {isResult && <Badge tone="green">{t("aipLogicBlocks.resultBlockBadge")}</Badge>}
                              </div>
                            </div>

                            {(blk.displayName || blk.description) && (
                              <div className="text-[11.5px]" style={{ color: "var(--text-secondary)" }}>
                                {blk.displayName || blk.description}
                              </div>
                            )}

                            <div className="flex items-center gap-1.5 flex-wrap text-[11px]">
                              {blk.dependsOn && blk.dependsOn.length > 0 ? (
                                <>
                                  <span style={{ color: "var(--text-muted)" }}>{t("aipLogicBlocks.dependsOnLabel")}:</span>
                                  {blk.dependsOn.map((dep) => (
                                    <Badge key={dep} tone="neutral" mono>
                                      {dep}
                                    </Badge>
                                  ))}
                                </>
                              ) : (
                                <Badge tone="neutral">{t("aipLogicBlocks.rootBlockBadge")}</Badge>
                              )}
                            </div>

                            <div
                              className="rounded-lg border px-2 py-1.5 text-[11px] font-mono break-all"
                              style={{ background: "var(--bg-surface)", borderColor: "var(--border-subtle)", color: "var(--text-secondary)" }}
                            >
                              {blk.kind === "query_objects" && `${blk.objectType || blk.interfaceType || "Object"}${blk.limit ? ` · limit ${blk.limit}` : ""}`}
                              {blk.kind === "call_function" && `${blk.functionType || blk.functionName || "function"}(...)`}
                              {blk.kind === "cel_compute" && (blk.expression || "")}
                              {blk.kind === "conditional" &&
                                `${blk.condition || ""} -> ${t("aipLogicBlocks.branchTarget", {
                                  thenBlock: String(blk.then ?? blk.thenBlock ?? "-"),
                                  elseBlock: String(blk.else ?? blk.elseBlock ?? "-"),
                                })}`}
                              {blk.kind === "llm_structured" && (currentFn.llm?.model?.name || "structured-llm")}
                            </div>

                            {bt && (
                              <div
                                className="rounded-lg border p-2 flex flex-col gap-1.5"
                                data-testid={`aip-logic-block-trace-${blk.id}`}
                                style={{ background: "var(--bg-surface)", borderColor: "var(--border-subtle)" }}
                              >
                                <div className="flex items-center justify-between gap-2 text-[11px]">
                                  <Badge tone={statusTone} mono>
                                    {t(`aipLogicBlocks.status_${bt.status}`, { defaultValue: bt.status })}
                                  </Badge>
                                  <span className="font-mono-num" style={{ color: "var(--text-muted)" }}>
                                    {bt.durationMs} ms
                                    {(bt.inputTokens || bt.outputTokens) ? ` · ${(bt.inputTokens || 0) + (bt.outputTokens || 0)} tok` : ""}
                                  </span>
                                </div>
                                {(bt.errorMessage || bt.error) ? (
                                  <div className="text-[11px]" style={{ color: "var(--danger)" }}>{bt.errorMessage || bt.error}</div>
                                ) : bt.output !== undefined ? (
                                  <pre
                                    className="m-0 text-[10.5px] font-mono-num max-h-[120px] overflow-auto whitespace-pre-wrap"
                                    style={{ color: "var(--text-secondary)" }}
                                  >
                                    {typeof bt.output === "string" ? bt.output : JSON.stringify(bt.output, null, 2)}
                                  </pre>
                                ) : null}
                              </div>
                            )}
                          </div>
                        );
                      })}
                    </div>
                  </CardBody>
                </Card>
              );
            })()}
          </div>
        )}
      </div>
    );
  }

  // ==================== RENDER: AIP EVALS ====================
  if (section === "evals") {
    return (
      <div className="flex-1 overflow-y-auto px-6 py-5 space-y-4">
        <div className="flex items-center justify-between gap-2 flex-wrap">
          <SegmentedControl
            value={evalSubTab}
            onChange={(v) => setEvalSubTab(v as "suites" | "matrix" | "flywheel")}
            options={[
              {
                value: "suites",
                label: isEn ? "Eval Suites & Online Sampling" : "离线评测集与线上抽检",
              },
              {
                value: "matrix",
                label: isEn ? "Model x Prompt Matrix" : "多模型 × Prompt 矩阵",
              },
              {
                value: "flywheel",
                label: t("feedbackFlywheel.tabTitle"),
              },
            ]}
          />
        </div>

        {evalSubTab === "matrix" ? (
          <AgentEvalMatrixPanel session={session} suites={suites} />
        ) : evalSubTab === "flywheel" ? (
          <Card data-testid="feedback-flywheel-panel">
            <CardHeader
              title={t("feedbackFlywheel.tabTitle")}
              subtitle={t("feedbackFlywheel.tabSubtitle")}
              action={
                <div className="flex items-center gap-2 flex-wrap">
                  <Select
                    className="h-7 text-xs"
                    value={feedbackStatusFilter}
                    onChange={(e) => setFeedbackStatusFilter(e.target.value)}
                    data-testid="feedback-status-filter"
                  >
                    <option value="">{t("feedbackFlywheel.filterAllStatus")}</option>
                    <option value="PENDING">{t("feedbackFlywheel.filterPending")}</option>
                    <option value="PROMOTED">{t("feedbackFlywheel.filterPromoted")}</option>
                    <option value="DISMISSED">{t("feedbackFlywheel.filterDismissed")}</option>
                  </Select>
                  <Select
                    className="h-7 text-xs"
                    value={feedbackRatingFilter}
                    onChange={(e) => setFeedbackRatingFilter(e.target.value)}
                    data-testid="feedback-rating-filter"
                  >
                    <option value="">{t("feedbackFlywheel.filterAllRatings")}</option>
                    <option value="DOWN">{t("feedbackFlywheel.filterDownOnly")}</option>
                    <option value="UP">{t("feedbackFlywheel.filterUpOnly")}</option>
                  </Select>
                  <Button size="sm" icon={<RefreshCw size={12} />} loading={feedbackBusy} onClick={() => void loadFeedback()}>
                    {t("feedbackFlywheel.refreshBtn")}
                  </Button>
                </div>
              }
            />
            <CardBody className="space-y-3">
              {feedbackErr && <Callout tone="danger">{feedbackErr}</Callout>}
              {feedbackAccessDenied ? (
                <Callout tone="warning">{t("feedbackFlywheel.adminRequiredNotice")}</Callout>
              ) : feedbackItems.length === 0 ? (
                <EmptyState
                  icon={<Sparkles size={18} />}
                  title={t("feedbackFlywheel.emptyTitle")}
                  description={t("feedbackFlywheel.emptyDesc")}
                />
              ) : (
                <div className="space-y-3">
                  {feedbackItems.map((fb) => {
                    const showOrig = Boolean(showUnredactedIds[fb.id]);
                    return (
                      <div
                        key={fb.id}
                        className="rounded-lg border p-3.5 space-y-2.5"
                        style={{ borderColor: "var(--border-subtle)", background: "var(--bg-surface-muted)" }}
                        data-testid={`feedback-item-${fb.id}`}
                      >
                        <div className="flex flex-wrap items-center justify-between gap-2">
                          <div className="flex flex-wrap items-center gap-1.5">
                            <Badge tone={fb.rating === "UP" ? "green" : "red"} mono>
                              {fb.rating}
                            </Badge>
                            <Badge
                              tone={
                                fb.status === "PROMOTED"
                                  ? "green"
                                  : fb.status === "DISMISSED"
                                    ? "neutral"
                                    : "amber"
                              }
                            >
                              {fb.status}
                            </Badge>
                            {fb.agentType && <Badge tone="ai" mono>{fb.agentType}</Badge>}
                            <Badge tone="blue">
                              {t("feedbackFlywheel.piiMaskedBadge", { count: fb.piiSummary?.totalReplaced ?? 0 })}
                            </Badge>
                            {fb.reasonTags.map((tag) => (
                              <Badge key={tag} tone="neutral" mono>
                                {tag}
                              </Badge>
                            ))}
                          </div>
                          <span className="text-[11px] font-mono" style={{ color: "var(--text-muted)" }}>
                            {fb.actor} · {fb.sessionId.slice(0, 12)}
                          </span>
                        </div>

                        <div className="grid grid-cols-1 md:grid-cols-2 gap-2.5 text-xs">
                          <div className="rounded-md border p-2.5 max-h-[240px] overflow-y-auto" style={{ borderColor: "var(--border-subtle)", background: "var(--bg-surface)" }}>
                            <div className="text-[11px] font-semibold mb-1" style={{ color: "var(--text-muted)" }}>
                              {t("feedbackFlywheel.redactedInputLabel")}
                            </div>
                            <div className="whitespace-pre-wrap break-words">{fb.redactedInput || "—"}</div>
                          </div>
                          <div className="rounded-md border p-2.5 max-h-[240px] overflow-y-auto" style={{ borderColor: "var(--border-subtle)", background: "var(--bg-surface)" }}>
                            <div className="text-[11px] font-semibold mb-1" style={{ color: "var(--text-muted)" }}>
                              {t("feedbackFlywheel.redactedOutputLabel")}
                            </div>
                            <div className="whitespace-pre-wrap break-words">{fb.redactedOutput || "—"}</div>
                          </div>
                        </div>

                        {fb.goldenCorrection && (
                          <div className="rounded-md border p-2.5 text-xs" style={{ borderColor: "var(--accent)", background: "var(--accent-soft)" }}>
                            <div className="text-[11px] font-semibold mb-1">{t("feedbackFlywheel.goldenCorrectionLabel")}</div>
                            <div className="whitespace-pre-wrap">{fb.goldenCorrection}</div>
                          </div>
                        )}

                        {fb.unredactedAccessible ? (
                          <div className="space-y-1.5">
                            <label className="inline-flex items-center gap-1.5 text-[11px] cursor-pointer" style={{ color: "var(--text-secondary)" }}>
                              <input
                                type="checkbox"
                                checked={showOrig}
                                onChange={(e) =>
                                  setShowUnredactedIds((prev) => ({ ...prev, [fb.id]: e.target.checked }))
                                }
                              />
                              <span>{t("feedbackFlywheel.unredactedToggle")}</span>
                            </label>
                            {showOrig && (
                              <div className="grid grid-cols-1 md:grid-cols-2 gap-2 text-[11.5px]">
                                <div className="rounded-md border p-2" style={{ borderColor: "var(--warning-border)", background: "var(--warning-soft)" }}>
                                  {fb.unredactedInputPreview || "—"}
                                </div>
                                <div className="rounded-md border p-2" style={{ borderColor: "var(--warning-border)", background: "var(--warning-soft)" }}>
                                  {fb.unredactedOutputPreview || "—"}
                                </div>
                              </div>
                            )}
                          </div>
                        ) : (
                          <div className="text-[11px]" style={{ color: "var(--text-muted)" }}>
                            {t("feedbackFlywheel.unredactedDenied")}
                          </div>
                        )}

                        {fb.status === "PENDING" ? (
                          <div className="flex flex-wrap items-end justify-between gap-2 pt-1">
                            <div className="flex-1 min-w-[220px]">
                              <FieldLabel>{t("feedbackFlywheel.targetSuiteLabel")}</FieldLabel>
                              <Input
                                className="w-full h-8 text-xs font-mono"
                                value={promoteSuiteDrafts[fb.id] ?? ""}
                                onChange={(e) =>
                                  setPromoteSuiteDrafts((prev) => ({ ...prev, [fb.id]: e.target.value }))
                                }
                                placeholder={t("feedbackFlywheel.targetSuitePlaceholder")}
                                data-testid={`feedback-suite-input-${fb.id}`}
                              />
                            </div>
                            <div className="flex items-center gap-2">
                              <Button
                                size="sm"
                                variant="primary"
                                loading={feedbackBusy}
                                onClick={() => void handlePromoteFeedback(fb, "PROMOTE")}
                                data-testid={`feedback-promote-btn-${fb.id}`}
                              >
                                {t("feedbackFlywheel.promoteBtn")}
                              </Button>
                              <Button
                                size="sm"
                                loading={feedbackBusy}
                                onClick={() => void handlePromoteFeedback(fb, "DISMISS")}
                                data-testid={`feedback-dismiss-btn-${fb.id}`}
                              >
                                {t("feedbackFlywheel.dismissBtn")}
                              </Button>
                            </div>
                          </div>
                        ) : (
                          fb.promotedSuite && (
                            <div className="text-[11.5px] font-mono" style={{ color: "var(--success)" }}>
                              {fb.promotedSuite} · {fb.promotedCaseId}
                            </div>
                          )
                        )}
                      </div>
                    );
                  })}
                </div>
              )}
            </CardBody>
          </Card>
        ) : (
        <>
        {evalErr && <Callout tone="danger">{evalErr}</Callout>}
        <Card>
          <CardHeader
            title={isEn ? "AIP Eval Suites" : "AIP 评测回归集 (Eval Suites)"}
            subtitle={isEn ? "Tool trajectory, structured output, and rubric assertions (CI gate parity with ontoctl eval run)" : "覆盖工具调用轨迹、结构化输出精确/范围断言与 Rubric 评分（与 ontoctl eval run CI 门禁一致）"}
            action={
              <Button size="sm" icon={<RefreshCw size={13} />} onClick={() => void loadEvals()} loading={evalBusy}>
                {isEn ? "Refresh" : "刷新"}
              </Button>
            }
          />
          <CardBody className="space-y-3">
            {suites.length === 0 ? (
              <EmptyState
                icon={<FlaskConical size={18} />}
                title={isEn ? "No eval suites discovered for this ontology" : "当前本体暂无评测集"}
                description={isEn ? "Add YAML suites under examples/<domain>/evals/*.yaml or switch to mro / supply_chain." : "可在 examples/<domain>/evals/*.yaml 定义评测集，或切换至 mro / supply_chain 查看内置评测集。"}
              />
            ) : (
              <div className="grid grid-cols-1 md:grid-cols-2 gap-3">
                {suites.map((suite) => (
                  <div
                    key={suite.id || suite.name}
                    className="rounded-lg border p-3.5 flex flex-col justify-between gap-3"
                    style={{ borderColor: "var(--border-subtle)", background: "var(--bg-surface-muted)" }}
                  >
                    <div>
                      <div className="flex items-center justify-between gap-2">
                        <span className="font-mono-num text-sm font-semibold">{suite.name}</span>
                        <Badge tone="blue" mono>
                          {isEn ? `${suite.cases?.length ?? 0} cases` : `${suite.cases?.length ?? 0} 个用例`}
                        </Badge>
                      </div>
                      <p className="text-xs mt-1" style={{ color: "var(--text-secondary)" }}>
                        {suite.description || `${suite.targetKind} · ${suite.targetName}`}
                      </p>
                      <div className="flex flex-wrap gap-1.5 mt-2">
                        <Badge tone={suite.targetKind === "AGENT_TYPE" ? "blue" : "neutral"}>
                          {suite.targetKind === "AGENT_TYPE"
                            ? t("agentPlatform.evalTargetKindAgent")
                            : t("agentPlatform.evalTargetKindLogic")}
                        </Badge>
                        <Badge tone="ai" mono>{suite.targetName}</Badge>
                        {suite.llmJudge && (
                          <Badge tone="green">{t("agentPlatform.evalJudgeSectionTitle")}</Badge>
                        )}
                        {suite.promptVersion && <Badge tone="neutral" mono>{suite.promptVersion}</Badge>}
                      </div>
                    </div>
                    <div className="flex items-center gap-1.5 shrink-0">
                      <Button
                        size="sm"
                        variant="primary"
                        icon={<Play size={12} />}
                        loading={evalBusy}
                        onClick={() => void handleRunSuite(suite, "live")}
                      >
                        {isEn ? "Evaluate the Model" : "用真实模型评测"}
                      </Button>
                      <Button size="sm" loading={evalBusy} onClick={() => void handleRunSuite(suite, "replay")}>
                        {isEn ? "Replay Fixtures" : "回放固定样例"}
                      </Button>
                    </div>
                  </div>
                ))}
              </div>
            )}
          </CardBody>
        </Card>

        <Card>
          <CardHeader
            title={isEn ? "Eval Run History & Comparison" : "历史评测运行对比"}
            subtitle={isEn ? "Compare pass rates, P95 latency, and token cost across prompt/model versions" : "跨 Prompt / 模型版本对比通过率、平均分、P95 延迟与 Token 费用"}
            action={<Badge mono>{runs.length}</Badge>}
          />
          <CardBody className="space-y-3">
            {runs.length === 0 ? (
              <EmptyState title={isEn ? "No eval runs recorded yet" : "尚无评测运行记录"} />
            ) : (
              runs.map((run) => {
                const open = expandedRunId === run.id;
                return (
                  <div
                    key={run.id}
                    className="rounded-lg border p-3 space-y-2.5"
                    style={{ borderColor: "var(--border-subtle)" }}
                  >
                    <div
                      className="flex flex-wrap items-center justify-between gap-2 cursor-pointer"
                      onClick={() => setExpandedRunId(open ? "" : run.id)}
                    >
                      <div className="flex flex-wrap items-center gap-2">
                        {run.status === "PASSED" ? (
                          <CheckCircle2 size={15} className="text-emerald-600" />
                        ) : (
                          <XCircle size={15} className="text-red-500" />
                        )}
                        <span className="font-mono-num text-sm font-semibold">{run.suiteName}</span>
                        <Badge tone={run.status === "PASSED" ? "green" : "red"}>
                          {resolveEnumLabel(run.status, undefined, ontology, locale).label}
                        </Badge>
                        <Badge tone="blue" mono>
                          {isEn ? run.providerMode : run.providerMode === "replay" ? "回放演练" : "真实模型"}
                        </Badge>
                        {run.promptVersion && <Badge mono>{run.promptVersion}</Badge>}
                      </div>
                      <div className="flex flex-wrap items-center gap-3 text-xs font-mono-num" style={{ color: "var(--text-secondary)" }}>
                        <span>{isEn ? "Pass" : "通过率"}: <strong>{run.passedCases}/{run.totalCases} ({(run.passRate * 100).toFixed(0)}%)</strong></span>
                        <span>{isEn ? "Score" : "平均分"}: <strong>{run.avgScore.toFixed(2)}</strong></span>
                        <span>P95: <strong>{run.p95LatencyMs}ms</strong></span>
                        <span>{isEn ? "Tokens" : "词元"}: <strong>{run.totalTokens}</strong></span>
                        <span>¥{run.totalCostCny.toFixed(4)}</span>
                      </div>
                    </div>

                    {open && run.results && run.results.length > 0 && (
                      <div className="pt-2 border-t space-y-2" style={{ borderColor: "var(--border-subtle)" }}>
                        {run.results.map((cr) => (
                          <div
                            key={cr.caseId}
                            className="rounded-md border p-2.5 text-xs space-y-1"
                            style={{ background: "var(--bg-surface-muted)", borderColor: "var(--border-subtle)" }}
                          >
                            <div className="flex items-center justify-between gap-2">
                              <div className="flex items-center gap-2">
                                <Badge tone={cr.passed ? "green" : "red"}>
                                  {cr.passed ? (isEn ? "PASS" : "通过") : isEn ? "FAIL" : "未通过"}
                                </Badge>
                                <span className="font-mono-num font-semibold">{cr.caseId}</span>
                                {cr.description && <span style={{ color: "var(--text-muted)" }}>— {cr.description}</span>}
                                {cr.temperatureUnused && (
                                  <Badge tone="amber">{isEn ? "Temperature not used by this model" : "此模型不支持温度，未使用"}</Badge>
                                )}
                              </div>
                              <span className="font-mono-num">
                                score={cr.score.toFixed(2)} · {cr.latencyMs}ms · {cr.inputTokens + cr.outputTokens} tok
                              </span>
                            </div>
                            {cr.failures && cr.failures.length > 0 && (
                              <div className="text-red-600 space-y-0.5 pl-1">
                                {cr.failures.map((f, i) => <div key={i}>• {f}</div>)}
                              </div>
                            )}
                            {cr.judgeResult && (
                              <div
                                className="mt-1.5 rounded border p-2 space-y-1.5"
                                style={{ background: "var(--bg-surface)", borderColor: "var(--border-subtle)" }}
                                data-testid="eval-judge-verdict"
                              >
                                <div className="flex flex-wrap items-center justify-between gap-2">
                                  <div className="flex items-center gap-1.5">
                                    <Badge tone={cr.judgeResult.passed ? "green" : "amber"}>
                                      {t("agentPlatform.evalJudgeSectionTitle")}
                                    </Badge>
                                    <Badge tone="blue" mono>
                                      {t("agentPlatform.evalJudgeScore", { score: cr.judgeResult.score.toFixed(2) })}
                                    </Badge>
                                    <span className="font-mono-num text-[11px]" style={{ color: "var(--text-muted)" }}>
                                      {cr.judgeResult.model} ({cr.judgeResult.providerMode})
                                    </span>
                                  </div>
                                  <span className="font-mono-num text-[11px]" style={{ color: "var(--text-muted)" }}>
                                    ¥{cr.judgeResult.costCny.toFixed(4)}
                                  </span>
                                </div>
                                {cr.judgeResult.criteria && cr.judgeResult.criteria.length > 0 && (
                                  <div className="flex flex-wrap gap-1.5">
                                    {cr.judgeResult.criteria.map((c) => (
                                      <Badge key={c.name} tone={c.score >= 0.7 ? "green" : "amber"} mono>
                                        {c.name}: {c.score.toFixed(2)} (w={c.weight.toFixed(2)})
                                      </Badge>
                                    ))}
                                  </div>
                                )}
                                {cr.judgeResult.rationale && (
                                  <div className="text-[11.5px]" style={{ color: "var(--text-secondary)" }}>
                                    <strong>{t("agentPlatform.evalJudgeRationale")}:</strong> {cr.judgeResult.rationale}
                                  </div>
                                )}
                              </div>
                            )}
                          </div>
                        ))}
                      </div>
                    )}
                  </div>
                );
              })
            )}
          </CardBody>
        </Card>

        {/* Online Evaluations & Production Quality Monitoring */}
        <Card data-testid="online-evals-card">
          <CardHeader
            title={t("agentPlatform.onlineEvalTitle")}
            subtitle={t("agentPlatform.onlineEvalSubtitle")}
            action={<Badge tone="ai" mono>{onlinePolicies.length}</Badge>}
          />
          <CardBody className="space-y-4">
            {onlineErr && <Callout tone="danger">{onlineErr}</Callout>}
            {onlineSummary?.alertTriggered && (
              <Callout tone="warning" title={t("agentPlatform.onlineEvalAlertTitle")}>
                {t("agentPlatform.onlineEvalAlertDesc")}
              </Callout>
            )}

            <div className="grid grid-cols-2 lg:grid-cols-4 gap-3">
              <div className="rounded-lg border p-3" style={{ borderColor: "var(--border-subtle)", background: "var(--bg-surface-muted)" }}>
                <div className="text-[11.5px]" style={{ color: "var(--text-muted)" }}>{t("agentPlatform.onlineEvalKpiSamples")}</div>
                <div className="font-mono-num text-[18px] font-bold mt-0.5">{onlineSummary?.totalSamples ?? 0}</div>
              </div>
              <div className="rounded-lg border p-3" style={{ borderColor: "var(--border-subtle)", background: "var(--bg-surface-muted)" }}>
                <div className="text-[11.5px]" style={{ color: "var(--text-muted)" }}>{t("agentPlatform.onlineEvalKpiPassRate")}</div>
                <div className="font-mono-num text-[18px] font-bold mt-0.5">
                  {((onlineSummary?.passRate ?? 0) * 100).toFixed(0)}%
                </div>
              </div>
              <div className="rounded-lg border p-3" style={{ borderColor: "var(--border-subtle)", background: "var(--bg-surface-muted)" }}>
                <div className="text-[11.5px]" style={{ color: "var(--text-muted)" }}>{t("agentPlatform.onlineEvalKpiAvgScore")}</div>
                <div className="font-mono-num text-[18px] font-bold mt-0.5">
                  {(onlineSummary?.avgScore ?? 0).toFixed(2)}
                </div>
              </div>
              <div className="rounded-lg border p-3" style={{ borderColor: "var(--border-subtle)", background: "var(--bg-surface-muted)" }}>
                <div className="text-[11.5px]" style={{ color: "var(--text-muted)" }}>{t("agentPlatform.onlineEvalKpiCost")}</div>
                <div className="font-mono-num text-[18px] font-bold mt-0.5">
                  ¥{(onlineSummary?.totalCostCny ?? 0).toFixed(4)}
                </div>
              </div>
            </div>

            <div className="grid grid-cols-1 lg:grid-cols-[360px_1fr] gap-4">
              {/* New Online Policy Form */}
              <div className="rounded-lg border p-3.5 space-y-2.5" style={{ borderColor: "var(--border-subtle)", background: "var(--bg-surface-muted)" }}>
                <div className="text-[12.5px] font-semibold">{t("agentPlatform.onlineEvalNewPolicy")}</div>
                <div>
                  <FieldLabel>{t("agentPlatform.onlineEvalPolicyName")}</FieldLabel>
                  <Input
                    value={polName}
                    onChange={(e) => setPolName(e.target.value)}
                    placeholder={t("agentPlatform.onlineEvalPolicyNamePlaceholder")}
                    className="w-full"
                    data-testid="online-policy-name-input"
                  />
                </div>
                <div className="grid grid-cols-2 gap-2">
                  <div>
                    <FieldLabel>{t("agentPlatform.onlineEvalTargetKind")}</FieldLabel>
                    <Select
                      value={polTargetKind}
                      onChange={(e) => setPolTargetKind(e.target.value as "AGENT_TYPE" | "AIP_LOGIC")}
                      className="w-full"
                    >
                      <option value="AGENT_TYPE">{t("agentPlatform.evalTargetKindAgent")}</option>
                      <option value="AIP_LOGIC">{t("agentPlatform.evalTargetKindLogic")}</option>
                    </Select>
                  </div>
                  <div>
                    <FieldLabel>{t("agentPlatform.onlineEvalTargetName")}</FieldLabel>
                    {(polTargetKind === "AGENT_TYPE" ? agentTypes : llmFunctions).length > 0 ? (
                      <Select value={polTargetName} onChange={(e) => setPolTargetName(e.target.value)} className="w-full">
                        {(polTargetKind === "AGENT_TYPE" ? agentTypes : llmFunctions).map((item) => (
                          <option key={item.apiName} value={item.apiName}>
                            {resolveLabel(item, locale, item.apiName)}
                          </option>
                        ))}
                      </Select>
                    ) : (
                      <Input
                        value={polTargetName}
                        onChange={(e) => setPolTargetName(e.target.value)}
                        className="w-full font-mono-num"
                      />
                    )}
                  </div>
                </div>
                <div className="grid grid-cols-2 gap-2">
                  <div>
                    <FieldLabel>{t("agentPlatform.onlineEvalSampleRate")}</FieldLabel>
                    <Input type="number" step="0.05" min="0" max="1" value={polSampleRate} onChange={(e) => setPolSampleRate(e.target.value)} className="w-full font-mono-num" />
                  </div>
                  <div>
                    <FieldLabel>{t("agentPlatform.onlineEvalMinScore")}</FieldLabel>
                    <Input type="number" step="0.05" min="0" max="1" value={polMinScore} onChange={(e) => setPolMinScore(e.target.value)} className="w-full font-mono-num" />
                  </div>
                </div>
                <div className="grid grid-cols-2 gap-2">
                  <div>
                    <FieldLabel>{t("agentPlatform.onlineEvalDailyMaxSamples")}</FieldLabel>
                    <Input type="number" min="1" value={polDailyMaxSamples} onChange={(e) => setPolDailyMaxSamples(e.target.value)} className="w-full font-mono-num" />
                  </div>
                  <div>
                    <FieldLabel>{t("agentPlatform.onlineEvalDailyMaxCost")}</FieldLabel>
                    <Input type="number" step="0.5" min="0.1" value={polDailyMaxCost} onChange={(e) => setPolDailyMaxCost(e.target.value)} className="w-full font-mono-num" />
                  </div>
                </div>
                <div>
                  <FieldLabel>{t("agentPlatform.onlineEvalMode")}</FieldLabel>
                  <Select value={polProviderMode} onChange={(e) => setPolProviderMode(e.target.value as "live" | "replay")} className="w-full">
                    <option value="live">{t("agentPlatform.onlineEvalModeLive")}</option>
                    <option value="replay">{t("agentPlatform.onlineEvalModeReplay")}</option>
                  </Select>
                </div>
                <Button
                  variant="primary"
                  icon={<Plus size={13} />}
                  className="w-full"
                  loading={onlineBusy}
                  onClick={() => void handleSaveOnlinePolicy()}
                  data-testid="online-policy-save-btn"
                >
                  {t("agentPlatform.onlineEvalSaveBtn")}
                </Button>
              </div>

              {/* Active Online Policies & Sampled Results */}
              <div className="space-y-3">
                {onlinePolicies.length === 0 ? (
                  <div className="text-xs rounded-lg border p-3" style={{ borderColor: "var(--border-subtle)", color: "var(--text-muted)" }}>
                    {t("agentPlatform.onlineEvalNoPolicies")}
                  </div>
                ) : (
                  <div className="space-y-2">
                    {onlinePolicies.map((pol) => (
                      <div
                        key={pol.id}
                        className="rounded-lg border px-3 py-2 flex flex-wrap items-center justify-between gap-2 text-xs"
                        style={{ borderColor: "var(--border-subtle)" }}
                      >
                        <div className="flex flex-wrap items-center gap-1.5">
                          <span className="font-semibold">{pol.name}</span>
                          <Badge tone="blue">{resolveEnumLabel(pol.targetKind, undefined, ontology, locale).label}</Badge>
                          <Badge tone="ai" mono>{pol.targetName}</Badge>
                          <Badge tone="neutral" mono>{pol.providerMode}</Badge>
                          <span className="font-mono-num" style={{ color: "var(--text-muted)" }}>
                            {(pol.sampleRate * 100).toFixed(0)}% · {pol.dailyMaxSamples}/d · ¥{pol.dailyMaxCostCny}/d
                          </span>
                        </div>
                        <div className="flex items-center gap-1.5">
                          <Button size="xs" variant="primary" icon={<Play size={11} />} loading={onlineBusy} onClick={() => void handleSampleOnlineNow(pol)}>
                            {t("agentPlatform.onlineEvalSampleNowBtn")}
                          </Button>
                          <Button size="xs" variant="danger" icon={<Trash2 size={11} />} onClick={() => void handleDeleteOnlinePolicy(pol.id)}>
                            {t("agentPlatform.onlineEvalDeleteBtn")}
                          </Button>
                        </div>
                      </div>
                    ))}
                  </div>
                )}

                <div className="flex items-center justify-between gap-2">
                  <label className="inline-flex items-center gap-1.5 text-xs cursor-pointer">
                    <input
                      type="checkbox"
                      checked={onlineOnlyFailed}
                      onChange={(e) => setOnlineOnlyFailed(e.target.checked)}
                    />
                    <span>{t("agentPlatform.onlineEvalOnlyFailed")}</span>
                  </label>
                  <Badge mono>{onlineResults.length}</Badge>
                </div>

                {onlineResults.length === 0 ? (
                  <div className="text-xs rounded-lg border p-3 text-center" style={{ borderColor: "var(--border-subtle)", color: "var(--text-muted)" }}>
                    {t("agentPlatform.onlineEvalNoResults")}
                  </div>
                ) : (
                  <div className="overflow-x-auto rounded-lg border" style={{ borderColor: "var(--border-subtle)" }}>
                    <table className="w-full text-xs">
                      <thead>
                        <tr className="border-b text-left" style={{ background: "var(--bg-surface-muted)", borderColor: "var(--border-subtle)" }}>
                          <th className="px-2.5 py-2">{t("agentPlatform.onlineEvalColTarget")}</th>
                          <th className="px-2.5 py-2">{t("agentPlatform.onlineEvalColScore")}</th>
                          <th className="px-2.5 py-2">{t("agentPlatform.onlineEvalColStatus")}</th>
                          <th className="px-2.5 py-2">{t("agentPlatform.onlineEvalColRationale")}</th>
                        </tr>
                      </thead>
                      <tbody>
                        {onlineResults.map((res) => (
                          <tr key={res.id} className="border-b last:border-b-0" style={{ borderColor: "var(--border-subtle)" }}>
                            <td className="px-2.5 py-1.5 font-mono-num">
                              {res.targetName}
                              <span className="ml-1.5 text-[10.5px]" style={{ color: "var(--text-muted)" }}>
                                ({res.providerMode})
                              </span>
                            </td>
                            <td className="px-2.5 py-1.5 font-mono-num font-semibold">{res.score.toFixed(2)}</td>
                            <td className="px-2.5 py-1.5">
                              <Badge tone={res.passed ? "green" : "red"}>
                                {resolveEnumLabel(res.passed ? "PASSED" : "FAILED", undefined, ontology, locale).label}
                              </Badge>
                            </td>
                            <td className="px-2.5 py-1.5 max-w-[300px] truncate" title={res.rationale || res.errorMessage}>
                              {res.rationale || res.errorMessage || "—"}
                            </td>
                          </tr>
                        ))}
                      </tbody>
                    </table>
                  </div>
                )}
              </div>
            </div>
          </CardBody>
        </Card>
        </>
        )}
      </div>
    );
  }

  // ==================== RENDER: QUOTAS & USAGE LEDGER ====================
  return (
    <div className="flex-1 overflow-y-auto px-6 py-5 space-y-4">
      {quotaErr && <Callout tone="danger">{quotaErr}</Callout>}

      <div className="grid grid-cols-2 lg:grid-cols-4 gap-3">
        <Card className="p-3.5">
          <div className="text-xs" style={{ color: "var(--text-muted)" }}>{isEn ? "30d AI Calls" : "近 30 日调用次数"}</div>
          <div className="font-mono-num text-xl font-bold mt-1">{usage?.totalCalls ?? 0}</div>
        </Card>
        <Card className="p-3.5">
          <div className="text-xs" style={{ color: "var(--text-muted)" }}>{isEn ? "30d Total Tokens" : "近 30 日总 Token"}</div>
          <div className="font-mono-num text-xl font-bold mt-1">{(usage?.totalTokens ?? 0).toLocaleString()}</div>
        </Card>
        <Card className="p-3.5">
          <div className="text-xs" style={{ color: "var(--text-muted)" }}>{isEn ? "30d Est. Cost" : "近 30 日估算费用"}</div>
          <div className="font-mono-num text-xl font-bold mt-1">¥{(usage?.totalCostCny ?? 0).toFixed(4)}</div>
        </Card>
        <Card className="p-3.5">
          <div className="text-xs" style={{ color: "var(--text-muted)" }}>{isEn ? "Active Quota Policies" : "生效限额策略"}</div>
          <div className="font-mono-num text-xl font-bold mt-1">{policies.filter((p) => p.enabled).length}</div>
        </Card>
      </div>

      <div className="grid grid-cols-1 lg:grid-cols-[360px_1fr] gap-4">
        <Card>
          <CardHeader
            title={isEn ? "Configure Quota Policy" : "新增 / 更新配额策略"}
            subtitle={isEn ? "Exceeding any policy returns 429 AI_QUOTA_EXCEEDED" : "命中任意生效上限时自动返回 429 AI_QUOTA_EXCEEDED"}
          />
          <CardBody className="space-y-3">
            <div>
              <FieldLabel>{isEn ? "Scope Dimension" : "限额维度"}</FieldLabel>
              <Select
                value={newScopeKind}
                onChange={(e) => {
                  const k = e.target.value as "ORG" | "USER" | "LOGIC_FUNCTION";
                  setNewScopeKind(k);
                  if (k === "ORG") setNewScopeId(usage?.orgId || "default");
                  else if (k === "USER") setNewScopeId(session.actor || "alice");
                  else setNewScopeId(`${ontology.apiName}:${llmFunctions[0]?.apiName || "*"}`);
                }}
                className="w-full"
              >
                <option value="ORG">ORG ({isEn ? "Tenant Organization" : "租户组织"})</option>
                <option value="USER">USER ({isEn ? "Individual Actor" : "单个用户"})</option>
                <option value="LOGIC_FUNCTION">LOGIC_FUNCTION ({isEn ? "AIP Logic Function" : "AI 函数"})</option>
              </Select>
            </div>
            <div>
              <FieldLabel>{isEn ? "Scope Target ID" : "目标标识 (scopeId)"}</FieldLabel>
              <Input value={newScopeId} onChange={(e) => setNewScopeId(e.target.value)} className="w-full font-mono-num" />
            </div>
            <div className="grid grid-cols-2 gap-2.5">
              <div>
                <FieldLabel>{isEn ? "Daily Token Cap" : "日 Token 上限"}</FieldLabel>
                <Input type="number" value={newDailyTok} onChange={(e) => setNewDailyTok(e.target.value)} className="w-full font-mono-num" />
              </div>
              <div>
                <FieldLabel>{isEn ? "Daily Cost Cap (¥)" : "日费用上限 (¥)"}</FieldLabel>
                <Input type="number" step="0.1" value={newDailyCost} onChange={(e) => setNewDailyCost(e.target.value)} className="w-full font-mono-num" />
              </div>
            </div>
            <Button variant="primary" icon={<Plus size={13} />} className="w-full" loading={quotaBusy} onClick={() => void handleSaveQuota()}>
              {isEn ? "Save Quota Policy" : "保存限额策略"}
            </Button>
          </CardBody>
        </Card>

        <Card>
          <CardHeader
            title={isEn ? "Active Quota Policies & Usage Ledger" : "当前配额策略与费用账本"}
            action={
              <Button size="sm" icon={<RefreshCw size={13} />} onClick={() => void loadQuotas()} loading={quotaBusy}>
                {isEn ? "Refresh" : "刷新"}
              </Button>
            }
          />
          <CardBody className="space-y-4">
            {policies.length === 0 ? (
              <div className="text-xs flex items-center gap-2 p-3 rounded-lg border" style={{ borderColor: "var(--border-subtle)", color: "var(--text-muted)" }}>
                <ShieldAlert size={14} />
                <span>{isEn ? "No quota policies configured yet (unlimited)." : "当前未配置限额策略（默认不限额），可在左侧按组织/用户/函数添加。"}</span>
              </div>
            ) : (
              <div className="space-y-2">
                {policies.map((p) => (
                  <div
                    key={p.id}
                    className="flex flex-wrap items-center justify-between gap-2 rounded-lg border px-3 py-2 text-xs"
                    style={{ borderColor: "var(--border-subtle)" }}
                  >
                    <div className="flex items-center gap-2">
                      <Badge tone="blue" mono>{p.scopeKind}</Badge>
                      <span className="font-mono-num font-semibold">{p.scopeId}</span>
                      <span className="font-mono-num" style={{ color: "var(--text-secondary)" }}>
                        {p.dailyTokenLimit > 0 ? `${p.dailyTokenLimit.toLocaleString()} tok/d` : "∞ tok/d"} ·{" "}
                        {p.dailyCostLimitCny > 0 ? `¥${p.dailyCostLimitCny}/d` : "∞ ¥/d"}
                      </span>
                    </div>
                    <Button size="xs" variant="danger" icon={<Trash2 size={11} />} onClick={() => void handleDeleteQuota(p.id)}>
                      {isEn ? "Delete" : "删除"}
                    </Button>
                  </div>
                ))}
              </div>
            )}

            <div>
              <div className="flex items-center gap-1.5 text-xs font-semibold mb-2">
                <Coins size={13} />
                <span>{isEn ? "Recent Usage Ledger" : "近期 AI 用量账本"}</span>
              </div>
              {!usage || usage.recent.length === 0 ? (
                <EmptyState title={isEn ? "No AI usage entries recorded yet" : "尚无 AI 调用账本记录"} />
              ) : (
                <div className="overflow-x-auto rounded-lg border" style={{ borderColor: "var(--border-subtle)" }}>
                  <table className="w-full text-xs">
                    <thead>
                      <tr className="border-b text-left" style={{ background: "var(--bg-surface-muted)", borderColor: "var(--border-subtle)" }}>
                        <th className="px-2.5 py-2">{isEn ? "Source" : "来源"}</th>
                        <th className="px-2.5 py-2">{isEn ? "Actor" : "调用人"}</th>
                        <th className="px-2.5 py-2">{isEn ? "Function / Model" : "函数 / 模型"}</th>
                        <th className="px-2.5 py-2">{isEn ? "Mode" : "模式"}</th>
                        <th className="px-2.5 py-2 text-right">Tokens</th>
                        <th className="px-2.5 py-2 text-right">{isEn ? "Cost" : "费用"}</th>
                      </tr>
                    </thead>
                    <tbody>
                      {usage.recent.slice(0, 15).map((r) => (
                        <tr key={r.id} className="border-b last:border-b-0" style={{ borderColor: "var(--border-subtle)" }}>
                          <td className="px-2.5 py-1.5"><Badge tone="neutral" mono>{r.sourceKind}</Badge></td>
                          <td className="px-2.5 py-1.5 font-mono-num">{r.actorId}</td>
                          <td className="px-2.5 py-1.5 font-mono-num">{r.logicFunction || r.model}</td>
                          <td className="px-2.5 py-1.5"><Badge tone={r.providerMode === "live" ? "green" : "blue"} mono>{r.providerMode}</Badge></td>
                          <td className="px-2.5 py-1.5 text-right font-mono-num">{r.inputTokens + r.outputTokens}</td>
                          <td className="px-2.5 py-1.5 text-right font-mono-num">¥{r.costCny.toFixed(4)}</td>
                        </tr>
                      ))}
                    </tbody>
                  </table>
                </div>
              )}
            </div>
          </CardBody>
        </Card>
      </div>
    </div>
  );
}
