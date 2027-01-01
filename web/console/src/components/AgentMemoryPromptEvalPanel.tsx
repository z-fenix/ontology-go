import {
  Bot,
  Brain,
  CheckCircle2,
  Clock,
  Eraser,
  GitCompare,
  Play,
  Plus,
  RefreshCw,
  Search,
  ShieldAlert,
  ShieldCheck,
  Sparkles,
  Trash2,
  XCircle,
} from "lucide-react";
import { useCallback, useEffect, useMemo, useState } from "react";
import { useTranslation } from "react-i18next";
import {
  activatePromptVersion,
  comparePromptVersions,
  createDomainMemory,
  deleteDomainMemory,
  deletePromptVersion,
  eraseDomainMemory,
  eraseEpisodicMemory,
  listAutonomousRuns,
  listDomainMemories,
  listEpisodicMemories,
  listEvalSuites,
  listPromptVersions,
  runAutonomousTask,
  searchDomainMemories,
  updateEpisodicMemory,
  upsertEpisodicMemory,
  upsertPromptVersion,
  verifyDomainMemory,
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
  Input,
  Modal,
  SegmentedControl,
  Select,
  Spinner,
  Textarea,
  useToast,
} from "../design-system";
import { getCurrentLocale } from "../i18n";
import { MarkdownContent } from "./MarkdownContent";
import type {
  AutonomousRun,
  CompiledOntology,
  DomainMemory,
  EpisodicMemory,
  PromptABCompareResult,
  PromptVersion,
} from "../types";

interface AgentMemoryPromptEvalPanelProps {
  ontology: CompiledOntology;
  session: SessionConfig;
  section: "memory" | "prompts" | "autonomous";
}

export function AgentMemoryPromptEvalPanel({ ontology, session, section }: AgentMemoryPromptEvalPanelProps) {
  const { t } = useTranslation();
  const locale = getCurrentLocale();
  const isEn = locale === "en-US";
  const { toast } = useToast();

  const objectTypes = useMemo(
    () =>
      Object.values(ontology.objectTypes ?? {})
        .filter((o) => !o.virtual)
        .map((o) => o.apiName)
        .sort(),
    [ontology.objectTypes],
  );
  const llmFunctions = useMemo(
    () =>
      Object.values(ontology.functionTypes ?? {})
        .filter((f) => f.kind === "llm" || Boolean(f.llm))
        .map((f) => f.apiName)
        .sort(),
    [ontology.functionTypes],
  );

  // ---------- Domain Memory state ----------
  const [memoryKind, setMemoryKind] = useState<"domain" | "episodic">("domain");
  const [memories, setMemories] = useState<DomainMemory[]>([]);
  const [memLoading, setMemLoading] = useState(false);

  // ---------- Episodic Memory state ----------
  const [episodicItems, setEpisodicItems] = useState<EpisodicMemory[]>([]);
  const [epLoading, setEpLoading] = useState(false);
  const [epSummary, setEpSummary] = useState("");
  const [epDetailsJson, setEpDetailsJson] = useState("");
  const [epAnchorType, setEpAnchorType] = useState("");
  const [epAnchorPk, setEpAnchorPk] = useState("");
  const [epMarkings, setEpMarkings] = useState("");
  const [epConfidence, setEpConfidence] = useState("0.9");
  const [epTtlHours, setEpTtlHours] = useState("168");
  const [epSaving, setEpSaving] = useState(false);
  const [epEditingId, setEpEditingId] = useState("");
  const [epEditingSummary, setEpEditingSummary] = useState("");
  const [forgetTargetEp, setForgetTargetEp] = useState<EpisodicMemory | null>(null);
  const [forgetJust, setForgetJust] = useState("");
  const [forgetErr, setForgetErr] = useState("");
  const [forgetBusy, setForgetBusy] = useState(false);
  const [memTitle, setMemTitle] = useState("");
  const [memContent, setMemContent] = useState("");
  const [memScope, setMemScope] = useState<"ONTOLOGY" | "OBJECT" | "ORG">("ONTOLOGY");
  const [memObjectType, setMemObjectType] = useState("");
  const [memObjectPk, setMemObjectPk] = useState("");
  const [memTags, setMemTags] = useState("sop,best-practice");
  const [memMarkings, setMemMarkings] = useState("");
  const [memTtlDays, setMemTtlDays] = useState("");
  const [memInitialStatus, setMemInitialStatus] = useState<"VERIFIED" | "PROPOSED">("VERIFIED");
  const [memStatusFilter, setMemStatusFilter] = useState<"ALL" | "VERIFIED" | "PROPOSED" | "REJECTED">("ALL");
  const [memSaving, setMemSaving] = useState(false);
  const [memVerifyingId, setMemVerifyingId] = useState("");
  const [eraseTargetMem, setEraseTargetMem] = useState<DomainMemory | null>(null);
  const [eraseJust, setEraseJust] = useState("");
  const [eraseErr, setEraseErr] = useState("");
  const [eraseBusy, setEraseBusy] = useState(false);
  const [memQuery, setMemQuery] = useState("");
  const [memEmbeddingMode, setMemEmbeddingMode] = useState<"live" | "deterministic">("live");
  const [memSearchHits, setMemSearchHits] = useState<DomainMemory[] | null>(null);
  const [memSearching, setMemSearching] = useState(false);

  // ---------- Prompt A/B Eval state ----------
  const [prompts, setPrompts] = useState<PromptVersion[]>([]);
  const [evalSuites, setEvalSuites] = useState<EvalSuite[]>([]);
  const [promptLoading, setPromptLoading] = useState(false);
  const [pvFunc, setPvFunc] = useState(llmFunctions[0] || "");
  const [pvTag, setPvTag] = useState("v1-baseline");
  const [pvDesc, setPvDesc] = useState("");
  const [pvSys, setPvSys] = useState("");
  const [pvTpl, setPvTpl] = useState("");
  const [pvTemp, setPvTemp] = useState("");
  const [pvSaving, setPvSaving] = useState(false);

  const [cmpSuiteName, setCmpSuiteName] = useState("");
  const [cmpPromptAId, setCmpPromptAId] = useState("");
  const [cmpPromptBId, setCmpPromptBId] = useState("");
  const [cmpProviderMode, setCmpProviderMode] = useState<"replay" | "live">("live");
  const [cmpRunning, setCmpRunning] = useState(false);
  const [cmpResult, setCmpResult] = useState<PromptABCompareResult | null>(null);

  // ---------- Autonomous Agent state ----------
  const [autoRuns, setAutoRuns] = useState<AutonomousRun[]>([]);
  const [ownRunsOnly, setOwnRunsOnly] = useState(false);
  const [autoLoading, setAutoLoading] = useState(false);
  const [autoName, setAutoName] = useState("autonomousRiskDiagnosis");
  const [autoGuardrail, setAutoGuardrail] = useState<"READ_ONLY" | "APPROVAL_REQUIRED">("READ_ONLY");
  const [autoObjectType, setAutoObjectType] = useState("");
  const [autoObjectPk, setAutoObjectPk] = useState("");
  const [autoSaveMemory, setAutoSaveMemory] = useState(true);
  const [autoPrompt, setAutoPrompt] = useState(
    isEn
      ? "Inspect high-priority anomalies in this ontology, cross-check domain memory, and produce a concise risk assessment."
      : "巡检当前本体高风险异常对象，结合领域记忆给出根因研判与受控处置建议。",
  );
  const [autoRunning, setAutoRunning] = useState(false);
  const [selectedRun, setSelectedRun] = useState<AutonomousRun | null>(null);

  const loadMemories = useCallback(
    async (statusOverride?: "ALL" | "VERIFIED" | "PROPOSED" | "REJECTED") => {
      const targetStatus = statusOverride ?? memStatusFilter;
      setMemLoading(true);
      try {
        const list = await listDomainMemories(session, {
          ontology: ontology.apiName,
          status: targetStatus,
          limit: 50,
        });
        setMemories(list);
      } catch (e) {
        toast(isEn ? "Failed to load domain memories" : "加载领域记忆失败", {
          tone: "danger",
          detail: e instanceof Error ? e.message : String(e),
        });
      } finally {
        setMemLoading(false);
      }
    },
    [session, ontology.apiName, memStatusFilter, isEn, toast],
  );

  const loadPromptsAndSuites = useCallback(async () => {
    setPromptLoading(true);
    try {
      const [pvList, suites] = await Promise.all([
        listPromptVersions(session, { ontology: ontology.apiName }),
        listEvalSuites(session).catch(() => []),
      ]);
      setPrompts(pvList);
      setEvalSuites(suites);
      if (suites.length > 0 && !cmpSuiteName) {
        setCmpSuiteName(suites[0].name);
      }
      if (pvList.length >= 1 && !cmpPromptAId) setCmpPromptAId(pvList[0].id);
      if (pvList.length >= 2 && !cmpPromptBId) setCmpPromptBId(pvList[1].id);
    } catch (e) {
      toast(isEn ? "Failed to load prompt versions" : "加载 Prompt 版本失败", {
        tone: "danger",
        detail: e instanceof Error ? e.message : String(e),
      });
    } finally {
      setPromptLoading(false);
    }
  }, [session, ontology.apiName, cmpSuiteName, cmpPromptAId, cmpPromptBId, isEn, toast]);

  const loadAutonomousRuns = useCallback(async () => {
    setAutoLoading(true);
    try {
      const { runs: list, ownOnly } = await listAutonomousRuns(session, { ontology: ontology.apiName, limit: 30 });
      setAutoRuns(list);
      setOwnRunsOnly(ownOnly);
      if (list.length > 0 && !selectedRun) setSelectedRun(list[0]);
    } catch (e) {
      toast(isEn ? "Failed to load autonomous runs" : "加载自主任务历史失败", {
        tone: "danger",
        detail: e instanceof Error ? e.message : String(e),
      });
    } finally {
      setAutoLoading(false);
    }
  }, [session, ontology.apiName, selectedRun, isEn, toast]);

  const loadEpisodic = useCallback(async () => {
    setEpLoading(true);
    try {
      const list = await listEpisodicMemories(session, { ontology: ontology.apiName, limit: 50 });
      setEpisodicItems(list);
    } catch (e) {
      toast(isEn ? "Failed to load episodic memories" : "加载情景记忆失败", {
        tone: "danger",
        detail: e instanceof Error ? e.message : String(e),
      });
    } finally {
      setEpLoading(false);
    }
  }, [session, ontology.apiName, isEn, toast]);

  useEffect(() => {
    setPvFunc(llmFunctions[0] || "triageWorkOrderLogic");
    setCmpResult(null);
    setMemSearchHits(null);
    if (section === "memory") {
      void loadMemories();
      void loadEpisodic();
    } else if (section === "prompts") void loadPromptsAndSuites();
    else if (section === "autonomous") void loadAutonomousRuns();
  }, [section, ontology.apiName]);

  const handleCreateEpisodic = async () => {
    if (!epSummary.trim()) return;
    setEpSaving(true);
    try {
      const markings = epMarkings
        .split(",")
        .map((m) => m.trim())
        .filter(Boolean);
      const ttlHours = epTtlHours.trim() ? Number.parseInt(epTtlHours.trim(), 10) : undefined;
      const imp = Number.parseFloat(epConfidence);
      const created = await upsertEpisodicMemory(session, {
        ontology: ontology.apiName,
        anchorObjectType: epAnchorType || undefined,
        anchorObjectPk: epAnchorPk.trim() || undefined,
        summary: epSummary.trim(),
        content: epDetailsJson.trim() || epSummary.trim(),
        markings: markings.length > 0 ? markings : undefined,
        importance: Number.isFinite(imp) ? Math.max(0, Math.min(1, imp)) : 0.9,
        ttlHours: ttlHours && ttlHours > 0 ? ttlHours : undefined,
      });
      setEpisodicItems((prev) => [created, ...prev.filter((x) => x.id !== created.id)]);
      setEpSummary("");
      setEpDetailsJson("");
      setEpMarkings("");
      toast(t("episodicMemory.createdToast"), { tone: "success" });
    } catch (e) {
      toast(isEn ? "Failed to save episodic memory" : "保存情景记忆失败", {
        tone: "danger",
        detail: e instanceof Error ? e.message : String(e),
      });
    } finally {
      setEpSaving(false);
    }
  };

  const handleSaveEpisodicSummary = async (item: EpisodicMemory) => {
    if (!epEditingSummary.trim()) return;
    try {
      const updated = await updateEpisodicMemory(session, item.id, {
        summary: epEditingSummary.trim(),
      });
      setEpisodicItems((prev) => prev.map((x) => (x.id === item.id ? updated : x)));
      setEpEditingId("");
      setEpEditingSummary("");
      toast(t("episodicMemory.updatedToast"), { tone: "success" });
    } catch (e) {
      toast(isEn ? "Update failed" : "更新情景记忆失败", {
        tone: "danger",
        detail: e instanceof Error ? e.message : String(e),
      });
    }
  };

  const handleConfirmForgetEpisodic = async () => {
    if (!forgetTargetEp) return;
    if (forgetJust.trim().length < 12) {
      setForgetErr(t("episodicMemory.justificationTooShort"));
      return;
    }
    setForgetBusy(true);
    setForgetErr("");
    try {
      await eraseEpisodicMemory(session, forgetTargetEp.id, forgetJust.trim());
      setEpisodicItems((prev) => prev.filter((x) => x.id !== forgetTargetEp.id));
      toast(t("episodicMemory.erasedToast"), { tone: "success" });
      setForgetTargetEp(null);
      setForgetJust("");
    } catch (e) {
      setForgetErr(e instanceof Error ? e.message : String(e));
    } finally {
      setForgetBusy(false);
    }
  };

  // ---------- Handlers ----------

  const handleCreateMemory = async () => {
    if (!memTitle.trim() || !memContent.trim()) return;
    setMemSaving(true);
    try {
      const parsedMarks = memMarkings
        .split(",")
        .map((m) => m.trim())
        .filter(Boolean);
      const parsedTtl = memTtlDays.trim() ? Number.parseInt(memTtlDays.trim(), 10) : undefined;
      const saved = await createDomainMemory(session, {
        ontology: ontology.apiName,
        scope: memScope,
        objectType: memScope === "OBJECT" ? memObjectType || undefined : undefined,
        objectPk: memScope === "OBJECT" ? memObjectPk.trim() || undefined : undefined,
        title: memTitle.trim(),
        content: memContent.trim(),
        tags: memTags
          .split(",")
          .map((t) => t.trim())
          .filter(Boolean),
        markings: parsedMarks.length > 0 ? parsedMarks : undefined,
        verificationStatus: memInitialStatus,
        ttlDays: parsedTtl && parsedTtl > 0 ? parsedTtl : undefined,
        confidence: 0.9,
        embeddingMode: memEmbeddingMode,
      });
      setMemories((prev) => [saved, ...prev]);
      setMemTitle("");
      setMemContent("");
      setMemMarkings("");
      setMemTtlDays("");
      toast(isEn ? "Saved cross-session domain memory" : "已保存跨会话领域记忆并建立向量索引", { tone: "success" });
    } catch (e) {
      toast(isEn ? "Save failed" : "保存领域记忆失败", {
        tone: "danger",
        detail: e instanceof Error ? e.message : String(e),
      });
    } finally {
      setMemSaving(false);
    }
  };

  const handleVerifyMemory = async (id: string, decision: "APPROVE" | "REJECT") => {
    setMemVerifyingId(id);
    try {
      const updated = await verifyDomainMemory(session, id, decision);
      setMemories((prev) => prev.map((m) => (m.id === id ? updated : m)));
      toast(decision === "APPROVE" ? t("domainMemoryGov.approvedToast") : t("domainMemoryGov.rejectedToast"), {
        tone: decision === "APPROVE" ? "success" : "info",
      });
    } catch (e) {
      toast(isEn ? "Verification update failed" : "核验状态更新失败", {
        tone: "danger",
        detail: e instanceof Error ? e.message : String(e),
      });
    } finally {
      setMemVerifyingId("");
    }
  };

  const handleConfirmEraseMemory = async () => {
    if (!eraseTargetMem) return;
    if (eraseJust.trim().length < 12) {
      setEraseErr(t("domainMemoryGov.justificationTooShort"));
      return;
    }
    setEraseBusy(true);
    setEraseErr("");
    try {
      const receipt = await eraseDomainMemory(session, eraseTargetMem.id, eraseJust.trim());
      setMemories((prev) => prev.filter((m) => m.id !== eraseTargetMem.id));
      if (memSearchHits) setMemSearchHits((prev) => (prev ? prev.filter((m) => m.id !== eraseTargetMem.id) : null));
      toast(
        t("domainMemoryGov.erasedToast", {
          digest: (receipt.receiptSha256 || receipt.id || "").slice(0, 14),
        }),
        { tone: "success" },
      );
      setEraseTargetMem(null);
      setEraseJust("");
    } catch (e) {
      setEraseErr(e instanceof Error ? e.message : String(e));
    } finally {
      setEraseBusy(false);
    }
  };

  const handleSearchMemory = async () => {
    if (!memQuery.trim()) {
      setMemSearchHits(null);
      return;
    }
    setMemSearching(true);
    try {
      const hits = await searchDomainMemories(session, {
        ontology: ontology.apiName,
        query: memQuery.trim(),
        topK: 8,
        embeddingMode: memEmbeddingMode,
      });
      setMemSearchHits(hits);
    } catch (e) {
      toast(isEn ? "Semantic recall failed" : "语义召回失败", {
        tone: "danger",
        detail: e instanceof Error ? e.message : String(e),
      });
    } finally {
      setMemSearching(false);
    }
  };

  const handleDeleteMemory = async (id: string) => {
    try {
      await deleteDomainMemory(session, id);
      setMemories((prev) => prev.filter((m) => m.id !== id));
      if (memSearchHits) setMemSearchHits((prev) => (prev ? prev.filter((m) => m.id !== id) : null));
      toast(isEn ? "Deleted domain memory" : "已删除领域记忆", { tone: "info" });
    } catch (e) {
      toast(isEn ? "Delete failed" : "删除失败", {
        tone: "danger",
        detail: e instanceof Error ? e.message : String(e),
      });
    }
  };

  const handleCreatePrompt = async () => {
    if (!pvFunc.trim() || !pvTag.trim() || !pvTpl.trim()) return;
    setPvSaving(true);
    try {
      const saved = await upsertPromptVersion(session, {
        ontology: ontology.apiName,
        functionName: pvFunc.trim(),
        versionTag: pvTag.trim(),
        description: pvDesc.trim() || undefined,
        systemPrompt: pvSys.trim() || undefined,
        promptTemplate: pvTpl.trim(),
        temperature: pvTemp.trim() === "" ? undefined : Number(pvTemp),
      });
      setPrompts((prev) => [saved, ...prev.filter((p) => p.id !== saved.id)]);
      if (!cmpPromptAId) setCmpPromptAId(saved.id);
      else setCmpPromptBId(saved.id);
      setPvTag("");
      setPvDesc("");
      setPvTemp("");
      toast(isEn ? `Saved Prompt version "${saved.versionTag}"` : `已创建 Prompt 版本「${saved.versionTag}」`, { tone: "success" });
    } catch (e) {
      toast(isEn ? "Failed to save prompt version" : "保存 Prompt 版本失败", {
        tone: "danger",
        detail: e instanceof Error ? e.message : String(e),
      });
    } finally {
      setPvSaving(false);
    }
  };

  const handleComparePrompts = async () => {
    if (!cmpSuiteName) {
      toast(isEn ? "Select an Eval Suite first" : "请先选择一个评测套件", { tone: "warning" });
      return;
    }
    setCmpRunning(true);
    try {
      const res = await comparePromptVersions(session, {
        ontology: ontology.apiName,
        suiteName: cmpSuiteName,
        promptAId: cmpPromptAId || undefined,
        promptBId: cmpPromptBId || undefined,
        providerMode: cmpProviderMode,
      });
      setCmpResult(res);
      toast(
        isEn
          ? `A/B Comparison complete — Winner: ${res.winner}`
          : `Prompt A/B 对比评测完成 · 胜出版本：${res.winner}`,
        { tone: "success" },
      );
    } catch (e) {
      toast(isEn ? "Prompt A/B comparison failed" : "Prompt A/B 评测失败", {
        tone: "danger",
        detail: e instanceof Error ? e.message : String(e),
      });
    } finally {
      setCmpRunning(false);
    }
  };

  const handleRunAutonomous = async () => {
    if (!autoName.trim() || !autoPrompt.trim()) return;
    setAutoRunning(true);
    try {
      const run = await runAutonomousTask(session, {
        ontology: ontology.apiName,
        automationName: autoName.trim(),
        triggerKind: "MANUAL_TEST",
        objectType: autoObjectType || undefined,
        objectPk: autoObjectPk.trim() || undefined,
        guardrailMode: autoGuardrail,
        prompt: autoPrompt.trim(),
        maxTurns: 4,
        saveMemory: autoSaveMemory,
      });
      setAutoRuns((prev) => [run, ...prev]);
      setSelectedRun(run);
      toast(
        isEn
          ? `Autonomous Agent finished (${run.status})`
          : `自主后台 Agent 执行完成（状态：${run.status}）`,
        { tone: run.status === "FAILED" ? "danger" : "success" },
      );
    } catch (e) {
      toast(isEn ? "Autonomous Agent run failed" : "自主后台 Agent 执行失败", {
        tone: "danger",
        detail: e instanceof Error ? e.message : String(e),
      });
    } finally {
      setAutoRunning(false);
    }
  };

  // ---------- Render: Domain Memory ----------
  if (section === "memory") {
    const displayed = memSearchHits ?? memories;
    const statusLabel = (st?: string) => {
      switch ((st || "VERIFIED").toUpperCase()) {
        case "PROPOSED":
          return t("domainMemoryGov.statusProposed");
        case "REJECTED":
          return t("domainMemoryGov.statusRejected");
        default:
          return t("domainMemoryGov.statusVerified");
      }
    };
    const statusTone = (st?: string): "green" | "amber" | "red" => {
      switch ((st || "VERIFIED").toUpperCase()) {
        case "PROPOSED":
          return "amber";
        case "REJECTED":
          return "red";
        default:
          return "green";
      }
    };
    return (
      <div className="p-5 flex-1 overflow-y-auto flex flex-col gap-4">
        <div className="flex items-center justify-between gap-2 flex-wrap" data-testid="memory-kind-switcher">
          <SegmentedControl
            value={memoryKind}
            onChange={(v) => setMemoryKind(v as "domain" | "episodic")}
            options={[
              { value: "domain", label: t("episodicMemory.switcherDomain"), testId: "memory-kind-domain" },
              { value: "episodic", label: t("episodicMemory.switcherEpisodic"), testId: "memory-kind-episodic" },
            ]}
          />
          {memoryKind === "episodic" && (
            <Button size="xs" icon={<RefreshCw size={12} />} onClick={() => void loadEpisodic()} loading={epLoading}>
              {isEn ? "Refresh" : "刷新"}
            </Button>
          )}
        </div>

        {memoryKind === "episodic" ? (
          <div className="grid grid-cols-1 xl:grid-cols-12 gap-4" data-testid="episodic-memory-panel">
            <Card className="xl:col-span-5">
              <CardHeader
                title={
                  <div className="flex items-center gap-2 text-[13.5px]">
                    <Brain size={15} style={{ color: "var(--accent)" }} />
                    {t("episodicMemory.createCardTitle")}
                  </div>
                }
              />
              <CardBody className="flex flex-col gap-3">
                <Callout tone="info">
                  <span className="inline-flex items-center gap-1.5 text-[11.5px]">
                    <ShieldCheck size={13} />
                    {t("episodicMemory.monotonicHint")}
                  </span>
                </Callout>
                <div>
                  <FieldLabel required>{t("episodicMemory.summaryLabel")}</FieldLabel>
                  <Textarea
                    className="w-full"
                    rows={3}
                    value={epSummary}
                    onChange={(e) => setEpSummary(e.target.value)}
                    placeholder={t("episodicMemory.summaryPlaceholder")}
                    data-testid="episodic-memory-summary-input"
                  />
                </div>
                <div className="grid grid-cols-2 gap-2">
                  <div>
                    <FieldLabel>{t("episodicMemory.anchorTypeLabel")}</FieldLabel>
                    <Select
                      className="w-full"
                      value={epAnchorType}
                      onChange={(e) => setEpAnchorType(e.target.value)}
                      data-testid="episodic-memory-anchor-type"
                    >
                      <option value="">--</option>
                      {objectTypes.map((ot) => (
                        <option key={ot} value={ot}>{ot}</option>
                      ))}
                    </Select>
                  </div>
                  <div>
                    <FieldLabel>{t("episodicMemory.anchorPkLabel")}</FieldLabel>
                    <Input
                      className="w-full font-mono-num"
                      value={epAnchorPk}
                      onChange={(e) => setEpAnchorPk(e.target.value)}
                      placeholder="WO-20261201-0001"
                      data-testid="episodic-memory-anchor-pk"
                    />
                  </div>
                </div>
                <div>
                  <FieldLabel>{t("episodicMemory.markingsLabel")}</FieldLabel>
                  <Input
                    className="w-full font-mono"
                    value={epMarkings}
                    onChange={(e) => setEpMarkings(e.target.value)}
                    placeholder={t("episodicMemory.markingsPlaceholder")}
                    data-testid="episodic-memory-markings-input"
                  />
                </div>
                <div className="grid grid-cols-2 gap-2">
                  <div>
                    <FieldLabel>{t("episodicMemory.confidenceLabel")}</FieldLabel>
                    <Input
                      type="number"
                      step="0.05"
                      min="0"
                      max="1"
                      className="w-full font-mono-num"
                      value={epConfidence}
                      onChange={(e) => setEpConfidence(e.target.value)}
                    />
                  </div>
                  <div>
                    <FieldLabel>{t("episodicMemory.ttlHoursLabel")}</FieldLabel>
                    <Input
                      type="number"
                      min="1"
                      className="w-full font-mono-num"
                      value={epTtlHours}
                      onChange={(e) => setEpTtlHours(e.target.value)}
                    />
                  </div>
                </div>
                <div>
                  <FieldLabel>{t("episodicMemory.detailsLabel")}</FieldLabel>
                  <Textarea
                    className="w-full font-mono text-[12px]"
                    rows={2}
                    value={epDetailsJson}
                    onChange={(e) => setEpDetailsJson(e.target.value)}
                    placeholder='{"preferredBay": "Hangar-4"}'
                  />
                </div>
                <Button
                  variant="primary"
                  icon={<Plus size={13} />}
                  loading={epSaving}
                  disabled={!epSummary.trim()}
                  onClick={() => void handleCreateEpisodic()}
                  data-testid="episodic-memory-create-btn"
                >
                  {t("episodicMemory.createBtn")}
                </Button>
              </CardBody>
            </Card>

            <Card className="xl:col-span-7">
              <CardHeader
                title={t("episodicMemory.panelTitle")}
                subtitle={t("episodicMemory.panelSubtitle")}
                action={<Badge tone="ai" mono>{episodicItems.length}</Badge>}
              />
              <CardBody className="flex flex-col gap-3">
                {epLoading ? (
                  <div className="py-10 text-center"><Spinner /></div>
                ) : episodicItems.length === 0 ? (
                  <EmptyState
                    icon={<Brain size={18} style={{ color: "var(--accent)" }} />}
                    title={t("episodicMemory.emptyTitle")}
                    description={t("episodicMemory.emptyDesc")}
                  />
                ) : (
                  <div className="flex flex-col gap-2.5 max-h-[540px] overflow-y-auto">
                    {episodicItems.map((ep) => (
                      <div
                        key={ep.id}
                        data-testid={`episodic-memory-card-${ep.id}`}
                        className="rounded-xl border p-3 flex flex-col gap-2"
                        style={{ borderColor: "var(--border-subtle)", background: "var(--bg-subtle)" }}
                      >
                        <div className="flex items-start justify-between gap-2 flex-wrap">
                          <div className="flex items-center gap-1.5 flex-wrap">
                            <Badge tone="blue" mono>{t("episodicMemory.principalBadge", { principal: ep.userId })}</Badge>
                            {(ep.markings ?? []).map((mk) => (
                              <Badge key={mk} tone="red" mono>{mk}</Badge>
                            ))}
                            {ep.anchorObjectType && (
                              <Badge tone="neutral" mono>
                                {ep.anchorObjectType}:{ep.anchorObjectPk || "*"}
                              </Badge>
                            )}
                            <Badge tone="green" mono>
                              {t("episodicMemory.confidenceBadge", { pct: Math.round((ep.importance ?? 1) * 100) })}
                            </Badge>
                            {ep.scope && <Badge tone="neutral" mono>{ep.scope}</Badge>}
                            {ep.expiresAt && (
                              <Badge tone="amber" mono>
                                <span className="inline-flex items-center gap-1">
                                  <Clock size={10} />
                                  {t("episodicMemory.expiresAt", { date: ep.expiresAt.slice(0, 10) })}
                                </span>
                              </Badge>
                            )}
                          </div>
                          <div className="flex items-center gap-1 shrink-0">
                            <Button
                              size="xs"
                              variant="danger"
                              icon={<Eraser size={11} />}
                              onClick={() => {
                                setForgetTargetEp(ep);
                                setForgetJust("");
                                setForgetErr("");
                              }}
                              data-testid="episodic-memory-forget-btn"
                            >
                              {t("episodicMemory.forgetBtn")}
                            </Button>
                          </div>
                        </div>

                        {epEditingId === ep.id ? (
                          <div className="flex items-center gap-2">
                            <Input
                              className="flex-1"
                              value={epEditingSummary}
                              onChange={(e) => setEpEditingSummary(e.target.value)}
                            />
                            <Button size="xs" variant="primary" onClick={() => void handleSaveEpisodicSummary(ep)}>
                              {t("episodicMemory.saveSummaryBtn")}
                            </Button>
                            <Button size="xs" onClick={() => setEpEditingId("")}>
                              {isEn ? "Cancel" : "取消"}
                            </Button>
                          </div>
                        ) : (
                          <p
                            className="text-[12.5px] m-0 whitespace-pre-wrap cursor-pointer"
                            style={{ color: "var(--text-primary)" }}
                            onClick={() => {
                              setEpEditingId(ep.id);
                              setEpEditingSummary(ep.summary);
                            }}
                          >
                            {ep.summary}
                          </p>
                        )}

                        {ep.content && ep.content !== ep.summary && (
                          <div
                            className="rounded-lg border px-2.5 py-1.5 text-[12px] whitespace-pre-wrap"
                            style={{ background: "var(--bg-surface)", borderColor: "var(--border-subtle)", color: "var(--text-secondary)" }}
                          >
                            {ep.content}
                          </div>
                        )}
                      </div>
                    ))}
                  </div>
                )}
              </CardBody>
            </Card>

            <Modal
              open={Boolean(forgetTargetEp)}
              onClose={() => setForgetTargetEp(null)}
              title={t("episodicMemory.forgetModalTitle")}
              width={520}
            >
              <div className="flex flex-col gap-3" data-testid="modal-forget-episodic-memory">
                <Callout tone="danger">
                  <span className="inline-flex items-center gap-1.5">
                    <ShieldAlert size={14} />
                    {t("episodicMemory.forgetModalWarn")}
                  </span>
                </Callout>
                {forgetTargetEp && (
                  <div className="text-[12.5px] font-semibold" style={{ color: "var(--text-primary)" }}>
                    {forgetTargetEp.summary}
                  </div>
                )}
                {forgetErr && <Callout tone="danger">{forgetErr}</Callout>}
                <div>
                  <FieldLabel required>{t("episodicMemory.justificationLabel")}</FieldLabel>
                  <Textarea
                    className="w-full"
                    rows={3}
                    value={forgetJust}
                    onChange={(e) => setForgetJust(e.target.value)}
                    placeholder={t("episodicMemory.justificationPlaceholder")}
                    data-testid="input-forget-episodic-justification"
                  />
                </div>
                <div className="flex justify-end gap-2 pt-2">
                  <Button onClick={() => setForgetTargetEp(null)}>{isEn ? "Cancel" : "取消"}</Button>
                  <Button
                    variant="danger"
                    icon={<Eraser size={13} />}
                    loading={forgetBusy}
                    onClick={() => void handleConfirmForgetEpisodic()}
                    data-testid="btn-confirm-forget-episodic"
                  >
                    {t("episodicMemory.confirmForgetBtn")}
                  </Button>
                </div>
              </div>
            </Modal>
          </div>
        ) : (
        <div className="grid grid-cols-1 xl:grid-cols-12 gap-4">
        <Card className="xl:col-span-5">
          <CardHeader
            title={
              <div className="flex items-center gap-2 text-[13.5px]">
                <Brain size={15} style={{ color: "var(--accent)" }} />
                {isEn ? "Record Cross-Session Domain Memory" : "沉淀跨会话领域记忆"}
              </div>
            }
          />
          <CardBody className="flex flex-col gap-3">
            <Callout tone="info">
              <span className="inline-flex items-center gap-1.5 text-[11.5px]">
                <ShieldCheck size={13} />
                {t("domainMemoryGov.governanceHint")}
              </span>
            </Callout>
            <div className="grid grid-cols-2 gap-2">
              <div>
                <FieldLabel>{isEn ? "Scope" : "记忆作用域"}</FieldLabel>
                <Select className="w-full" value={memScope} onChange={(e) => setMemScope(e.target.value as "ONTOLOGY" | "OBJECT" | "ORG")}>
                  <option value="ONTOLOGY">{isEn ? `Ontology (${ontology.apiName})` : `本体域（${ontology.apiName}）`}</option>
                  <option value="OBJECT">{isEn ? "Object (Entity-bound)" : "对象绑定"}</option>
                  <option value="ORG">{isEn ? "Org (Tenant-wide)" : "租户全局"}</option>
                </Select>
              </div>
              <div>
                <FieldLabel>{t("domainMemoryGov.initialStatusLabel")}</FieldLabel>
                <Select
                  className="w-full"
                  value={memInitialStatus}
                  onChange={(e) => setMemInitialStatus(e.target.value as "VERIFIED" | "PROPOSED")}
                  data-testid="domain-memory-status-select"
                >
                  <option value="VERIFIED">{t("domainMemoryGov.statusVerified")}</option>
                  <option value="PROPOSED">{t("domainMemoryGov.statusProposed")}</option>
                </Select>
              </div>
            </div>

            <div className="grid grid-cols-2 gap-2">
              <div>
                <FieldLabel>{t("domainMemoryGov.markingsLabel")}</FieldLabel>
                <Input
                  className="w-full"
                  value={memMarkings}
                  onChange={(e) => setMemMarkings(e.target.value)}
                  placeholder={t("domainMemoryGov.markingsPlaceholder")}
                  data-testid="domain-memory-markings-input"
                />
              </div>
              <div>
                <FieldLabel>{t("domainMemoryGov.ttlDaysLabel")}</FieldLabel>
                <Input
                  className="w-full"
                  type="number"
                  min={1}
                  value={memTtlDays}
                  onChange={(e) => setMemTtlDays(e.target.value)}
                  placeholder={t("domainMemoryGov.ttlDaysPlaceholder")}
                  data-testid="domain-memory-ttl-input"
                />
              </div>
            </div>

            <div>
              <FieldLabel>{isEn ? "Tags (comma-separated)" : "标签（逗号分隔）"}</FieldLabel>
              <Input className="w-full" value={memTags} onChange={(e) => setMemTags(e.target.value)} />
            </div>

            {memScope === "OBJECT" && (
              <div className="grid grid-cols-2 gap-2">
                <div>
                  <FieldLabel>{isEn ? "Object Type" : "绑定对象类型"}</FieldLabel>
                  <Select className="w-full" value={memObjectType} onChange={(e) => setMemObjectType(e.target.value)}>
                    <option value="">--</option>
                    {objectTypes.map((ot) => (
                      <option key={ot} value={ot}>
                        {ot}
                      </option>
                    ))}
                  </Select>
                </div>
                <div>
                  <FieldLabel>{isEn ? "Object PK" : "对象主键"}</FieldLabel>
                  <Input className="w-full" value={memObjectPk} onChange={(e) => setMemObjectPk(e.target.value)} placeholder="B-1234" />
                </div>
              </div>
            )}

            <div>
              <FieldLabel>{isEn ? "Memory Title" : "记忆标题"}</FieldLabel>
              <Input
                className="w-full"
                value={memTitle}
                onChange={(e) => setMemTitle(e.target.value)}
                placeholder={isEn ? "e.g. Over-Temperature Escalation Rule" : "例如：高温告警停场处置规范"}
                data-testid="domain-memory-title-input"
              />
            </div>

            <div>
              <FieldLabel>{isEn ? "Distilled Knowledge / Operational Fact" : "沉淀知识与运维经验正文"}</FieldLabel>
              <Textarea
                className="w-full"
                rows={4}
                value={memContent}
                onChange={(e) => setMemContent(e.target.value)}
                placeholder={
                  isEn
                    ? "Enter verified business rules, incident learnings, or historical preferences for cross-session agent recall..."
                    : "输入经过核验的业务规则、排故经验或决策偏好，将自动写入向量索引供跨会话语义召回..."
                }
                data-testid="domain-memory-content-input"
              />
            </div>

            <Button
              variant="primary"
              icon={<Plus size={14} />}
              loading={memSaving}
              disabled={!memTitle.trim() || !memContent.trim()}
              onClick={() => void handleCreateMemory()}
              data-testid="domain-memory-save-btn"
            >
              {isEn ? "Save & Index Memory" : "保存并建立语义索引"}
            </Button>
          </CardBody>
        </Card>

        <Card className="xl:col-span-7">
          <CardHeader
            title={
              <div className="flex items-center gap-2 text-[13.5px]">
                <Search size={15} style={{ color: "var(--accent)" }} />
                {memSearchHits
                  ? isEn
                    ? `Semantic Recall Results (${memSearchHits.length})`
                    : `语义召回结果（${memSearchHits.length}）`
                  : isEn
                    ? `Tenant Domain Memories (${memories.length})`
                    : `当前租户领域记忆库（${memories.length}）`}
              </div>
            }
            action={
              <Button size="xs" icon={<RefreshCw size={12} />} onClick={() => { setMemSearchHits(null); void loadMemories(); }}>
                {isEn ? "Refresh" : "刷新"}
              </Button>
            }
          />
          <CardBody className="flex flex-col gap-3">
            <div className="flex items-center gap-1.5 flex-wrap">
              {(["ALL", "VERIFIED", "PROPOSED", "REJECTED"] as const).map((st) => (
                <Button
                  key={st}
                  size="xs"
                  variant={memStatusFilter === st ? "primary" : "default"}
                  data-testid={`memory-filter-${st}`}
                  onClick={() => {
                    setMemStatusFilter(st);
                    setMemSearchHits(null);
                    void loadMemories(st);
                  }}
                >
                  {st === "ALL"
                    ? t("domainMemoryGov.statusAll")
                    : st === "VERIFIED"
                      ? t("domainMemoryGov.statusVerified")
                      : st === "PROPOSED"
                        ? t("domainMemoryGov.statusProposed")
                        : t("domainMemoryGov.statusRejected")}
                </Button>
              ))}
            </div>

            <div className="flex gap-2">
              <Input
                className="flex-1"
                value={memQuery}
                onChange={(e) => setMemQuery(e.target.value)}
                onKeyDown={(e) => {
                  if (e.key === "Enter") void handleSearchMemory();
                }}
                placeholder={isEn ? "Semantic recall query across verified domain memory..." : "输入关键词或自然语言检索已核验跨会话记忆..."}
                data-testid="domain-memory-search-input"
              />
              <Select
                value={memEmbeddingMode}
                onChange={(e) => setMemEmbeddingMode(e.target.value as "live" | "deterministic")}
                aria-label={isEn ? "Embedding mode" : "向量模式"}
              >
                <option value="live">{isEn ? "Live Embedding Service" : "实时向量服务"}</option>
                <option value="deterministic">{isEn ? "Deterministic (Offline Test)" : "离线确定性模式"}</option>
              </Select>
              <Button variant="primary" icon={<Search size={13} />} loading={memSearching} onClick={() => void handleSearchMemory()} data-testid="domain-memory-search-btn">
                {isEn ? "Recall" : "语义召回"}
              </Button>
              {memSearchHits && (
                <Button onClick={() => { setMemQuery(""); setMemSearchHits(null); }}>
                  {isEn ? "Clear" : "重置"}
                </Button>
              )}
            </div>

            {memLoading ? (
              <div className="py-10 flex justify-center"><Spinner /></div>
            ) : displayed.length === 0 ? (
              <EmptyState
                icon={<Brain size={24} />}
                title={isEn ? "No domain memories recorded" : "暂无领域记忆记录"}
                description={isEn ? "Add governed domain knowledge on the left or enable automatic distillation on autonomous runs." : "可在左侧录入受控领域知识，或开启自主后台任务的自动记忆蒸馏。"}
              />
            ) : (
              <div className="flex flex-col gap-2.5 max-h-[540px] overflow-y-auto">
                {displayed.map((m) => (
                  <div
                    key={m.id}
                    data-testid={`domain-memory-card-${m.id}`}
                    className="rounded-xl border p-3 flex flex-col gap-1.5"
                    style={{ borderColor: "var(--border-subtle)", background: "var(--bg-subtle)" }}
                  >
                    <div className="flex items-start justify-between gap-2">
                      <div className="flex items-center gap-1.5 flex-wrap">
                        <strong className="text-[13px]" style={{ color: "var(--text-primary)" }}>{m.title}</strong>
                        <Badge tone={statusTone(m.verificationStatus)}>
                          {statusLabel(m.verificationStatus)}
                        </Badge>
                        {(m.markings ?? []).map((mk) => (
                          <Badge key={mk} tone="red" mono>{mk}</Badge>
                        ))}
                        {m.objectType && <Badge tone="neutral" mono>{m.objectType}:{m.objectPk}</Badge>}
                        {m.expiresAt && (
                          <Badge tone="amber">
                            <span className="inline-flex items-center gap-1">
                              <Clock size={10} />
                              {t("domainMemoryGov.expiresAtLabel")}: {m.expiresAt.slice(0, 10)}
                            </span>
                          </Badge>
                        )}
                        {typeof m.score === "number" && m.score > 0 && (
                          <Badge tone="green" mono>{m.score.toFixed(3)}</Badge>
                        )}
                      </div>
                      <div className="flex items-center gap-1 shrink-0">
                        {(m.verificationStatus || "VERIFIED").toUpperCase() === "PROPOSED" && (
                          <>
                            <Button
                              size="xs"
                              variant="primary"
                              icon={<CheckCircle2 size={11} />}
                              loading={memVerifyingId === m.id}
                              onClick={() => void handleVerifyMemory(m.id, "APPROVE")}
                              data-testid={`btn-approve-memory-${m.id}`}
                            >
                              {t("domainMemoryGov.approveBtn")}
                            </Button>
                            <Button
                              size="xs"
                              icon={<XCircle size={11} />}
                              loading={memVerifyingId === m.id}
                              onClick={() => void handleVerifyMemory(m.id, "REJECT")}
                              data-testid={`btn-reject-memory-${m.id}`}
                            >
                              {t("domainMemoryGov.rejectBtn")}
                            </Button>
                          </>
                        )}
                        <Button
                          size="xs"
                          variant="danger"
                          icon={<Eraser size={11} />}
                          onClick={() => {
                            setEraseTargetMem(m);
                            setEraseJust("");
                            setEraseErr("");
                          }}
                          data-testid={`btn-erase-memory-${m.id}`}
                        >
                          {t("domainMemoryGov.physicalEraseBtn")}
                        </Button>
                        <Button
                          size="xs"
                          variant="ghost"
                          icon={<Trash2 size={12} />}
                          onClick={() => void handleDeleteMemory(m.id)}
                          title={isEn ? "Delete" : "删除"}
                        />
                      </div>
                    </div>
                    <p className="text-[12.5px] m-0 whitespace-pre-wrap" style={{ color: "var(--text-secondary)" }}>
                      {m.content}
                    </p>
                    <div className="flex items-center gap-2 flex-wrap text-[11px]" style={{ color: "var(--text-muted)" }}>
                      {(m.tags ?? []).map((tag) => (
                        <Badge key={tag} tone="neutral">#{tag}</Badge>
                      ))}
                      <span>
                        {m.createdBy || "system"}
                        {m.verifiedBy ? ` · ${t("domainMemoryGov.verifiedByLabel")}: ${m.verifiedBy}` : ""}
                        {" · "}
                        {m.updatedAt?.slice(0, 19).replace("T", " ")}
                      </span>
                    </div>
                  </div>
                ))}
              </div>
            )}
          </CardBody>
        </Card>

        <Modal
          open={Boolean(eraseTargetMem)}
          onClose={() => setEraseTargetMem(null)}
          title={t("domainMemoryGov.physicalEraseTitle")}
          width={520}
        >
          <div className="flex flex-col gap-3" data-testid="modal-erase-domain-memory">
            <Callout tone="danger">
              <span className="inline-flex items-center gap-1.5">
                <ShieldAlert size={14} />
                {t("domainMemoryGov.physicalEraseWarning")}
              </span>
            </Callout>
            {eraseTargetMem && (
              <div className="text-[12.5px] font-semibold" style={{ color: "var(--text-primary)" }}>
                {eraseTargetMem.title} ({eraseTargetMem.id})
              </div>
            )}
            {eraseErr && <Callout tone="danger">{eraseErr}</Callout>}
            <div>
              <FieldLabel required>{t("domainMemoryGov.justificationLabel")}</FieldLabel>
              <Textarea
                className="w-full"
                rows={3}
                value={eraseJust}
                onChange={(e) => setEraseJust(e.target.value)}
                placeholder={t("domainMemoryGov.justificationPlaceholder")}
                data-testid="input-erase-memory-justification"
              />
            </div>
            <div className="flex justify-end gap-2 pt-2">
              <Button onClick={() => setEraseTargetMem(null)}>{isEn ? "Cancel" : "取消"}</Button>
              <Button
                variant="danger"
                icon={<Eraser size={13} />}
                loading={eraseBusy}
                onClick={() => void handleConfirmEraseMemory()}
                data-testid="btn-confirm-erase-domain-memory"
              >
                {t("domainMemoryGov.confirmEraseBtn")}
              </Button>
            </div>
          </div>
        </Modal>
        </div>
        )}
      </div>
    );
  }

  // ---------- Render: Prompt A/B Eval Workbench ----------
  if (section === "prompts") {
    return (
      <div className="p-5 flex-1 overflow-y-auto flex flex-col gap-4">
        <div className="grid grid-cols-1 xl:grid-cols-12 gap-4">
          {/* Create Prompt Version */}
          <Card className="xl:col-span-5">
            <CardHeader
              title={
                <div className="flex items-center gap-2 text-[13.5px]">
                  <Sparkles size={15} style={{ color: "var(--accent)" }} />
                  {isEn ? "Register Versioned Prompt" : "注册 Prompt 版本 (AIP Logic)"}
                </div>
              }
            />
            <CardBody className="flex flex-col gap-2.5">
              <div className="grid grid-cols-2 gap-2">
                <div>
                  <FieldLabel>{isEn ? "AIP Logic Function" : "目标 AIP Logic 函数"}</FieldLabel>
                  {llmFunctions.length > 0 ? (
                    <Select value={pvFunc} onChange={(e) => setPvFunc(e.target.value)}>
                      {llmFunctions.map((fn) => (
                        <option key={fn} value={fn}>{fn}</option>
                      ))}
                    </Select>
                  ) : (
                    <Input value={pvFunc} onChange={(e) => setPvFunc(e.target.value)} placeholder="triageWorkOrderLogic" />
                  )}
                </div>
                <div>
                  <FieldLabel>{isEn ? "Version Tag" : "版本标签"}</FieldLabel>
                  <Input value={pvTag} onChange={(e) => setPvTag(e.target.value)} placeholder="v2-strict-citation" data-testid="prompt-version-tag-input" />
                </div>
              </div>
              <div>
                <FieldLabel>{isEn ? "Change Note" : "变更说明"}</FieldLabel>
                <Input value={pvDesc} onChange={(e) => setPvDesc(e.target.value)} placeholder={isEn ? "e.g. Enforce RID citations & stricter risk rules" : "例如：强化 RID 证据引用与风险阈值规则"} />
              </div>
              <div>
                <FieldLabel>{isEn ? "System Prompt (Optional)" : "System Prompt（可选）"}</FieldLabel>
                <Textarea rows={2} value={pvSys} onChange={(e) => setPvSys(e.target.value)} placeholder="You are an ontology operations risk analyst..." />
              </div>
              <div>
                <FieldLabel>{isEn ? "Prompt Template" : "Prompt 模板正文"}</FieldLabel>
                <Textarea rows={4} value={pvTpl} onChange={(e) => setPvTpl(e.target.value)} placeholder="Analyze object {{workOrder}} with telemetry and return riskLevel..." data-testid="prompt-template-input" />
              </div>
              <div>
                <FieldLabel>{isEn ? "Temperature (Optional)" : "温度（可选）"}</FieldLabel>
                <Input
                  type="number"
                  min={0}
                  max={2}
                  step={0.1}
                  value={pvTemp}
                  onChange={(e) => setPvTemp(e.target.value)}
                  aria-label={isEn ? "Temperature" : "温度"}
                  placeholder={isEn ? "Empty: that of the function" : "留空则用函数的设置"}
                />
                <div className="text-[11px] mt-1" style={{ color: "var(--text-muted)" }}>
                  {isEn
                    ? "Only for models that take a temperature. Claude 4.7 and later do not; a run then says that it was not used."
                    : "仅对支持温度的模型生效。Claude 4.7 及以后的模型不支持，运行结果会注明未使用。"}
                </div>
              </div>
              <Button
                variant="primary"
                icon={<Plus size={14} />}
                loading={pvSaving}
                disabled={!pvFunc.trim() || !pvTag.trim() || !pvTpl.trim()}
                onClick={() => void handleCreatePrompt()}
                data-testid="prompt-save-btn"
              >
                {isEn ? "Save Prompt Version" : "保存 Prompt 版本"}
              </Button>
            </CardBody>
          </Card>

          {/* Version Catalog + A/B Runner */}
          <div className="xl:col-span-7 flex flex-col gap-4">
            <Card>
              <CardHeader
                title={
                  <div className="flex items-center gap-2 text-[13.5px]">
                    <GitCompare size={15} style={{ color: "var(--accent)" }} />
                    {isEn ? "Prompt A/B Head-to-Head Eval Runner" : "Prompt A/B 对比评测运行器"}
                  </div>
                }
              />
              <CardBody className="flex flex-col gap-3">
                <div className="grid grid-cols-1 sm:grid-cols-2 gap-3">
                  <div>
                    <FieldLabel>{isEn ? "Eval Suite" : "评测套件"}</FieldLabel>
                    <Select value={cmpSuiteName} onChange={(e) => setCmpSuiteName(e.target.value)}>
                      <option value="">--</option>
                      {evalSuites.map((s) => (
                        <option key={s.name} value={s.name}>{s.name} ({s.cases?.length ?? 0})</option>
                      ))}
                    </Select>
                  </div>
                  <div>
                    <FieldLabel>{isEn ? "Prompt Version A" : "基准版本 A"}</FieldLabel>
                    <Select value={cmpPromptAId} onChange={(e) => setCmpPromptAId(e.target.value)}>
                      <option value="">({isEn ? "Spec Default" : "本体默认基线"})</option>
                      {prompts.map((p) => (
                        <option key={p.id} value={p.id}>{p.versionTag} ({p.functionName})</option>
                      ))}
                    </Select>
                  </div>
                  <div>
                    <FieldLabel>{isEn ? "Prompt Version B" : "候选版本 B"}</FieldLabel>
                    <Select value={cmpPromptBId} onChange={(e) => setCmpPromptBId(e.target.value)}>
                      <option value="">({isEn ? "Spec Default" : "本体默认基线"})</option>
                      {prompts.map((p) => (
                        <option key={p.id} value={p.id}>{p.versionTag} ({p.functionName})</option>
                      ))}
                    </Select>
                  </div>
                  <div>
                    <FieldLabel>{isEn ? "Provider Mode" : "推理模式"}</FieldLabel>
                    <Select value={cmpProviderMode} onChange={(e) => setCmpProviderMode(e.target.value as "replay" | "live")}>
                      <option value="live">live ({isEn ? "Live LLM" : "真实模型"})</option>
                      <option value="replay">replay ({isEn ? "Deterministic" : "确定性回放"})</option>
                    </Select>
                  </div>
                </div>
                <div className="flex items-center justify-between gap-2">
                  <span className="text-[11.5px]" style={{ color: "var(--text-muted)" }}>
                    {isEn
                      ? "Runs every EvalCase under Version A and Version B and calculates Pass Rate, Score, Token, Cost & Latency deltas."
                      : "在同一评测集上并行回放版本 A 与版本 B，输出通过率、评分、Token 消耗、费用与延迟 Delta 回归明细。"}
                  </span>
                  <Button
                    variant="primary"
                    icon={<GitCompare size={13} />}
                    loading={cmpRunning}
                    disabled={!cmpSuiteName}
                    onClick={() => void handleComparePrompts()}
                    data-testid="prompt-ab-run-btn"
                  >
                    {isEn ? "Run A/B Compare" : "运行 A/B 对比评测"}
                  </Button>
                </div>
              </CardBody>
            </Card>

            {/* Saved Prompt Versions List */}
            <Card>
              <CardHeader
                title={isEn ? `Registered Prompt Versions (${prompts.length})` : `已注册 Prompt 版本库 (${prompts.length})`}
                action={
                  <Button size="xs" icon={<RefreshCw size={12} />} onClick={() => void loadPromptsAndSuites()}>
                    {isEn ? "Refresh" : "刷新"}
                  </Button>
                }
              />
              <CardBody className="flex flex-col gap-2 max-h-60 overflow-y-auto">
                {promptLoading ? (
                  <Spinner />
                ) : prompts.length === 0 ? (
                  <div className="text-[12px] py-3 text-center" style={{ color: "var(--text-muted)" }}>
                    {isEn ? "No custom prompt versions yet. Create one on the left or run A/B directly against spec defaults." : "暂无自定义 Prompt 版本，可在左侧注册或直接使用本体默认基线运行对比。"}
                  </div>
                ) : (
                  prompts.map((p) => (
                    <div
                      key={p.id}
                      className="rounded-lg border px-3 py-2 flex items-center justify-between gap-2"
                      style={{ borderColor: "var(--border-subtle)", background: "var(--bg-subtle)" }}
                    >
                      <div className="min-w-0">
                        <div className="flex items-center gap-2 flex-wrap">
                          <strong className="text-[12.5px] font-mono">{p.versionTag}</strong>
                          <Badge tone="blue" mono>{p.functionName}</Badge>
                          {p.temperature != null && <Badge tone="neutral" mono>T={p.temperature}</Badge>}
                          {p.isActive && <Badge tone="green"><CheckCircle2 size={10} /> ACTIVE</Badge>}
                        </div>
                        <div className="text-[11.5px] truncate mt-0.5" style={{ color: "var(--text-muted)" }}>
                          {p.description || p.promptTemplate}
                        </div>
                      </div>
                      <div className="flex items-center gap-1 shrink-0">
                        {p.isActive && (
                          <Button
                            size="xs"
                            onClick={async () => {
                              await upsertPromptVersion(session, { ...p, isActive: false });
                              toast(isEn ? "Back to the prompt of the ontology" : "已恢复使用本体中的提示词", { tone: "success" });
                              void loadPromptsAndSuites();
                            }}
                          >
                            {isEn ? "Deactivate" : "停用"}
                          </Button>
                        )}
                        {!p.isActive && (
                          <Button
                            size="xs"
                            onClick={async () => {
                              await activatePromptVersion(session, p.id);
                              toast(isEn ? `Activated ${p.versionTag}` : `已激活版本 ${p.versionTag}`, { tone: "success" });
                              void loadPromptsAndSuites();
                            }}
                          >
                            {isEn ? "Activate" : "激活"}
                          </Button>
                        )}
                        <Button
                          size="xs"
                          variant="ghost"
                          icon={<Trash2 size={12} />}
                          onClick={async () => {
                            await deletePromptVersion(session, p.id);
                            setPrompts((prev) => prev.filter((x) => x.id !== p.id));
                          }}
                        />
                      </div>
                    </div>
                  ))
                )}
              </CardBody>
            </Card>
          </div>
        </div>

        {/* Prompt A/B Comparison Result Matrix */}
        {cmpResult && (
          <Card>
            <CardHeader
              title={
                <div className="flex items-center gap-2 flex-wrap">
                  <span>{isEn ? `A/B Eval Result: ${cmpResult.suiteName}` : `Prompt A/B 对比报告：${cmpResult.suiteName}`}</span>
                  <Badge tone={cmpResult.winner === "B" ? "green" : cmpResult.winner === "A" ? "blue" : "neutral"}>
                    {isEn ? `Winner: ${cmpResult.winner}` : `胜出：${cmpResult.winner}`}
                  </Badge>
                  <Badge tone="ai" mono>{cmpResult.providerMode}</Badge>
                  {(["A", "B"] as const)
                    .filter((v) => (v === "A" ? cmpResult.runA : cmpResult.runB)?.results?.some((r) => r.temperatureUnused))
                    .map((v) => (
                      <Badge key={v} tone="amber">
                        {isEn ? `${v}: this model takes no temperature; not used` : `${v}：此模型不支持温度，未使用`}
                      </Badge>
                    ))}
                </div>
              }
            />
            <CardBody className="flex flex-col gap-3">
              <div className="grid grid-cols-2 sm:grid-cols-5 gap-2.5">
                <div className="rounded-lg border p-2.5" style={{ borderColor: "var(--border-subtle)" }}>
                  <div className="text-[11px]" style={{ color: "var(--text-muted)" }}>Pass Rate (A → B)</div>
                  <div className="text-[15px] font-bold font-mono">
                    {((cmpResult.runA?.passRate ?? 0) * 100).toFixed(0)}% → {((cmpResult.runB?.passRate ?? 0) * 100).toFixed(0)}%
                  </div>
                </div>
                <div className="rounded-lg border p-2.5" style={{ borderColor: "var(--border-subtle)" }}>
                  <div className="text-[11px]" style={{ color: "var(--text-muted)" }}>Avg Score Delta</div>
                  <div className="text-[15px] font-bold font-mono">
                    {cmpResult.avgScoreDelta >= 0 ? "+" : ""}{cmpResult.avgScoreDelta.toFixed(3)}
                  </div>
                </div>
                <div className="rounded-lg border p-2.5" style={{ borderColor: "var(--border-subtle)" }}>
                  <div className="text-[11px]" style={{ color: "var(--text-muted)" }}>Token Delta</div>
                  <div className="text-[15px] font-bold font-mono">
                    {cmpResult.tokenDelta >= 0 ? "+" : ""}{cmpResult.tokenDelta}
                  </div>
                </div>
                <div className="rounded-lg border p-2.5" style={{ borderColor: "var(--border-subtle)" }}>
                  <div className="text-[11px]" style={{ color: "var(--text-muted)" }}>Cost Delta (CNY)</div>
                  <div className="text-[15px] font-bold font-mono">
                    {cmpResult.costCnyDelta >= 0 ? "+" : ""}{cmpResult.costCnyDelta.toFixed(4)}
                  </div>
                </div>
                <div className="rounded-lg border p-2.5" style={{ borderColor: "var(--border-subtle)" }}>
                  <div className="text-[11px]" style={{ color: "var(--text-muted)" }}>Latency Delta</div>
                  <div className="text-[15px] font-bold font-mono">
                    {cmpResult.latencyMsDelta >= 0 ? "+" : ""}{cmpResult.latencyMsDelta} ms
                  </div>
                </div>
              </div>

              <div className="overflow-x-auto border rounded-lg" style={{ borderColor: "var(--border-subtle)" }}>
                <table className="w-full text-[12px] border-collapse">
                  <thead>
                    <tr style={{ background: "var(--bg-subtle)", color: "var(--text-muted)" }}>
                      <th className="text-left px-3 py-2">Case</th>
                      <th className="text-left px-3 py-2">A ({cmpResult.versionA.versionTag})</th>
                      <th className="text-left px-3 py-2">B ({cmpResult.versionB.versionTag})</th>
                      <th className="text-left px-3 py-2">Δ Score</th>
                      <th className="text-left px-3 py-2">Status</th>
                    </tr>
                  </thead>
                  <tbody>
                    {(cmpResult.caseDiffs ?? []).map((c) => (
                      <tr key={c.caseId} className="border-t" style={{ borderColor: "var(--border-subtle)" }}>
                        <td className="px-3 py-2 font-mono">{c.caseId}</td>
                        <td className="px-3 py-2">
                          <Badge tone={c.passedA ? "green" : "red"}>{c.passedA ? "PASS" : "FAIL"}</Badge>{" "}
                          <span className="font-mono">{c.scoreA.toFixed(2)}</span>
                        </td>
                        <td className="px-3 py-2">
                          <Badge tone={c.passedB ? "green" : "red"}>{c.passedB ? "PASS" : "FAIL"}</Badge>{" "}
                          <span className="font-mono">{c.scoreB.toFixed(2)}</span>
                        </td>
                        <td className="px-3 py-2 font-mono">
                          {c.scoreDelta >= 0 ? "+" : ""}{c.scoreDelta.toFixed(3)}
                        </td>
                        <td className="px-3 py-2">
                          <Badge tone={c.regressionState === "IMPROVED" ? "green" : c.regressionState === "REGRESSED" ? "red" : "neutral"}>
                            {c.regressionState}
                          </Badge>
                        </td>
                      </tr>
                    ))}
                  </tbody>
                </table>
              </div>
            </CardBody>
          </Card>
        )}
      </div>
    );
  }

  // ---------- Render: Autonomous Background Agent ----------
  return (
    <div className="p-5 flex-1 overflow-y-auto grid grid-cols-1 xl:grid-cols-12 gap-4">
      <Card className="xl:col-span-5">
        <CardHeader
          title={
            <div className="flex items-center gap-2 text-[13.5px]">
              <Bot size={15} style={{ color: "var(--accent)" }} />
              {isEn ? "Autonomous Agent Trigger (effect.agentTask)" : "自主后台 Agent 触发器 (effect.agentTask)"}
            </div>
          }
        />
        <CardBody className="flex flex-col gap-3">
          <Callout tone="info">
            <div className="flex items-center gap-1.5 text-[12px]">
              <ShieldCheck size={14} />
              {isEn
                ? "Strict guardrail enforcement: READ_ONLY runs in plan mode; APPROVAL_REQUIRED forces all write actions through human approval."
                : "强安全护栏约束：READ_ONLY 强制只读规划模式，APPROVAL_REQUIRED 所有写动作必须进入人工审批队列。"}
            </div>
          </Callout>

          <div className="grid grid-cols-2 gap-2">
            <div>
              <FieldLabel>{isEn ? "Automation Name" : "自动化规则名"}</FieldLabel>
              <Input value={autoName} onChange={(e) => setAutoName(e.target.value)} data-testid="autonomous-name-input" />
            </div>
            <div>
              <FieldLabel>{isEn ? "Guardrail Mode" : "安全护栏模式"}</FieldLabel>
              <Select value={autoGuardrail} onChange={(e) => setAutoGuardrail(e.target.value as "READ_ONLY" | "APPROVAL_REQUIRED")}>
                <option value="READ_ONLY">READ_ONLY ({isEn ? "Zero-Write Plan" : "只读巡检"})</option>
                <option value="APPROVAL_REQUIRED">APPROVAL_REQUIRED ({isEn ? "HITL Approval" : "写动作需人工审批"})</option>
              </Select>
            </div>
          </div>

          <div className="grid grid-cols-2 gap-2">
            <div>
              <FieldLabel>{isEn ? "Target ObjectType (Optional)" : "目标对象类型（可选）"}</FieldLabel>
              <Select value={autoObjectType} onChange={(e) => setAutoObjectType(e.target.value)}>
                <option value="">({isEn ? "Ontology-wide" : "全域巡检"})</option>
                {objectTypes.map((ot) => (
                  <option key={ot} value={ot}>{ot}</option>
                ))}
              </Select>
            </div>
            <div>
              <FieldLabel>{isEn ? "Target PK (Optional)" : "目标对象 PK（可选）"}</FieldLabel>
              <Input value={autoObjectPk} onChange={(e) => setAutoObjectPk(e.target.value)} placeholder="e.g. WO-1001" />
            </div>
          </div>

          <div>
            <FieldLabel>{isEn ? "Autonomous Task Prompt" : "自主研判任务指令"}</FieldLabel>
            <Textarea
              rows={4}
              value={autoPrompt}
              onChange={(e) => setAutoPrompt(e.target.value)}
              data-testid="autonomous-prompt-input"
            />
          </div>

          <label className="flex items-center gap-2 text-[12px] cursor-pointer" style={{ color: "var(--text-secondary)" }}>
            <input type="checkbox" checked={autoSaveMemory} onChange={(e) => setAutoSaveMemory(e.target.checked)} />
            {isEn ? "Distill conclusions into cross-session pgvector Domain Memory (saveMemory)" : "执行完成后自动将结论蒸馏写入跨会话 pgvector 领域记忆"}
          </label>

          <Button
            variant="primary"
            icon={<Play size={14} />}
            loading={autoRunning}
            disabled={!autoName.trim() || !autoPrompt.trim()}
            onClick={() => void handleRunAutonomous()}
            data-testid="autonomous-run-btn"
          >
            {isEn ? "Execute Governed Autonomous Run" : "立即触发受控自主 Agent 执行"}
          </Button>
        </CardBody>
      </Card>

      <div className="xl:col-span-7 flex flex-col gap-4">
        <Card>
          <CardHeader
            title={isEn ? `Autonomous Execution History (${autoRuns.length})` : `自主后台 Agent 执行账本 (${autoRuns.length})`}
            subtitle={ownRunsOnly ? (isEn ? "Only runs you triggered" : "只显示您触发的运行") : undefined}
            action={
              <Button size="xs" icon={<RefreshCw size={12} />} onClick={() => void loadAutonomousRuns()}>
                {isEn ? "Refresh" : "刷新"}
              </Button>
            }
          />
          <CardBody className="flex flex-col gap-2 max-h-64 overflow-y-auto">
            {autoLoading ? (
              <Spinner />
            ) : autoRuns.length === 0 ? (
              <EmptyState
                icon={<Bot size={24} />}
                title={isEn ? "No autonomous runs yet" : "暂无自主 Agent 执行记录"}
                description={isEn ? "Trigger a governed run on the left or configure effect.agentTask in an AutomationType." : "可在左侧发起受控演练，或在 AutomationType 中配置 effect.agentTask 自动触发。"}
              />
            ) : (
              autoRuns.map((r) => (
                <div
                  key={r.id}
                  onClick={() => setSelectedRun(r)}
                  className="rounded-lg border px-3 py-2 cursor-pointer flex items-center justify-between gap-2 transition-colors"
                  style={{
                    borderColor: selectedRun?.id === r.id ? "var(--accent)" : "var(--border-subtle)",
                    background: selectedRun?.id === r.id ? "var(--accent-soft)" : "var(--bg-subtle)",
                  }}
                >
                  <div className="min-w-0">
                    <div className="flex items-center gap-2 flex-wrap">
                      <strong className="text-[12.5px] font-mono">{r.automationName}</strong>
                      <Badge tone={r.status === "SUCCEEDED" ? "green" : r.status === "PENDING_APPROVAL" ? "amber" : r.status === "FAILED" ? "red" : "blue"}>
                        {r.status}
                      </Badge>
                      <Badge tone="neutral" mono>{r.guardrailMode}</Badge>
                    </div>
                    <div className="text-[11px] mt-0.5 truncate" style={{ color: "var(--text-muted)" }}>
                      {r.inputTokens + r.outputTokens} tok · {r.durationMs} ms · {r.createdAt?.slice(0, 19).replace("T", " ")}
                    </div>
                  </div>
                </div>
              ))
            )}
          </CardBody>
        </Card>

        {selectedRun && (
          <Card>
            <CardHeader
              title={
                <div className="flex items-center gap-2 flex-wrap">
                  <span>{isEn ? `Run Detail: ${selectedRun.automationName}` : `执行详情：${selectedRun.automationName}`}</span>
                  <Badge tone="blue" mono>{selectedRun.guardrailMode}</Badge>
                  {(selectedRun.approvalIds ?? []).length > 0 && (
                    <Badge tone="amber">{selectedRun.approvalIds?.length} {isEn ? "approvals queued" : "项待审批"}</Badge>
                  )}
                </div>
              }
            />
            <CardBody className="flex flex-col gap-2.5">
              {selectedRun.errorMessage && <Callout tone="danger">{selectedRun.errorMessage}</Callout>}
              <div>
                <FieldLabel>{isEn ? "Distilled Answer / Assessment" : "研判输出结论"}</FieldLabel>
                <div
                  className="rounded-lg border p-3 text-[12.5px]"
                  style={{ borderColor: "var(--border-subtle)", background: "var(--bg-subtle)", color: "var(--text-primary)" }}
                >
                  {selectedRun.answer ? (
                    <MarkdownContent content={selectedRun.answer} />
                  ) : (
                    <span>{isEn ? "(No answer text recorded)" : "（无文本结论输出）"}</span>
                  )}
                </div>
              </div>
              {selectedRun.toolTrace && selectedRun.toolTrace.length > 0 && (
                <div>
                  <FieldLabel>{isEn ? `Tool Trace (${selectedRun.toolTrace.length})` : `工具调用轨迹 (${selectedRun.toolTrace.length})`}</FieldLabel>
                  <pre
                    className="rounded-lg border p-2.5 text-[11px] font-mono overflow-auto max-h-40"
                    style={{ borderColor: "var(--border-subtle)", background: "var(--bg-subtle)" }}
                  >
                    {JSON.stringify(selectedRun.toolTrace, null, 2)}
                  </pre>
                </div>
              )}
            </CardBody>
          </Card>
        )}
      </div>
    </div>
  );
}
