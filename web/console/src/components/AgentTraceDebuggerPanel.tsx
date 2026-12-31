import { Activity, Clock, Coins, Cpu, FlaskConical, Play, RefreshCw, ShieldCheck } from "lucide-react";
import { useCallback, useEffect, useMemo, useState } from "react";
import { useTranslation } from "react-i18next";
import {
  exportTraceToEvalCase,
  getOntologyTrace,
  listOntologyTraces,
  listPromptVersions,
  replayOntologyTrace,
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
  Select,
  Spinner,
  useToast,
  type BadgeTone,
} from "../design-system";
import { translateApiError } from "../i18n/ontology";
import type {
  CompiledOntology,
  ExecutionSpan,
  ExecutionTrace,
  PromptVersion,
  TraceDetail,
  TraceExportEvalResult,
  TraceReplayResult,
} from "../types";

interface Props {
  ontology: CompiledOntology;
  session: SessionConfig;
}

function statusTone(status: string): BadgeTone {
  switch (status.toUpperCase()) {
    case "SUCCEEDED":
      return "green";
    case "FAILED":
    case "BLOCKED":
      return "red";
    case "ABORTED":
      return "amber";
    default:
      return "blue";
  }
}

function spanTone(kind: string): BadgeTone {
  switch (kind) {
    case "LLM_CALL":
      return "ai";
    case "TOOL_CALL":
      return "blue";
    case "RAG_RETRIEVE":
      return "green";
    case "SUBAGENT_DELEGATE":
      return "amber";
    case "GUARDRAIL":
      return "red";
    default:
      return "neutral";
  }
}

function formatDelta(n: number, unit = ""): string {
  const prefix = n > 0 ? "+" : "";
  return `${prefix}${n}${unit}`;
}

interface SpanMediaSummaryItem {
  filename?: string;
  documentId?: string;
  attachmentId?: string;
  mimeType: string;
  sizeBytes?: number;
  pageCount?: number;
}

function extractSpanMedia(span: ExecutionSpan): SpanMediaSummaryItem[] {
  const raw = span.outputJson?.media;
  if (!Array.isArray(raw)) return [];
  return raw.filter(
    (item): item is SpanMediaSummaryItem =>
      Boolean(item && typeof item === "object" && typeof (item as Record<string, unknown>).mimeType === "string"),
  );
}

function formatMediaKB(bytes?: number): string {
  if (!bytes || bytes <= 0) return "0 KB";
  if (bytes < 1024) return `${bytes} B`;
  return `${(bytes / 1024).toFixed(1)} KB`;
}

export function AgentTraceDebuggerPanel({ ontology, session }: Props) {
  const { t } = useTranslation();
  const { toast } = useToast();

  const [kindFilter, setKindFilter] = useState<string>("");
  const [traces, setTraces] = useState<ExecutionTrace[]>([]);
  const [loadingList, setLoadingList] = useState(false);
  const [selectedTraceId, setSelectedTraceId] = useState<string>("");
  const [detail, setDetail] = useState<TraceDetail | null>(null);
  const [loadingDetail, setLoadingDetail] = useState(false);
  const [selectedSpan, setSelectedSpan] = useState<ExecutionSpan | null>(null);
  const [prompts, setPrompts] = useState<PromptVersion[]>([]);

  // Replay form state
  const [candidatePromptId, setCandidatePromptId] = useState<string>("");
  const [candidateModel, setCandidateModel] = useState<string>("");
  const [providerMode, setProviderMode] = useState<"live" | "replay">("live");
  const [replaying, setReplaying] = useState(false);
  const [replayErr, setReplayErr] = useState<string>("");
  const [replayResult, setReplayResult] = useState<TraceReplayResult | null>(null);

  // Trace-to-Eval export modal state
  const [exportOpen, setExportOpen] = useState(false);
  const [exportSuiteName, setExportSuiteName] = useState("");
  const [exportCaseId, setExportCaseId] = useState("");
  const [exportDescription, setExportDescription] = useState("");
  const [exporting, setExporting] = useState(false);
  const [exportErr, setExportErr] = useState("");
  const [exportResult, setExportResult] = useState<TraceExportEvalResult | null>(null);

  const loadList = useCallback(async () => {
    setLoadingList(true);
    try {
      const [list, pvs] = await Promise.all([
        listOntologyTraces(session, { kind: kindFilter || undefined, limit: 50 }),
        listPromptVersions(session, { ontology: ontology.apiName }).catch(() => [] as PromptVersion[]),
      ]);
      setTraces(list);
      setPrompts(pvs);
      if (list.length > 0) {
        setSelectedTraceId((prev) => (prev && list.some((tr) => tr.id === prev) ? prev : list[0].id));
      } else {
        setSelectedTraceId("");
        setDetail(null);
        setSelectedSpan(null);
      }
    } catch (err) {
      toast(translateApiError(err, t), { tone: "danger" });
    } finally {
      setLoadingList(false);
    }
  }, [session, ontology.apiName, kindFilter, toast, t]);

  useEffect(() => {
    void loadList();
  }, [loadList]);

  useEffect(() => {
    if (!selectedTraceId) {
      setDetail(null);
      setSelectedSpan(null);
      setReplayResult(null);
      setReplayErr("");
      return;
    }
    let cancelled = false;
    setLoadingDetail(true);
    setReplayResult(null);
    setReplayErr("");
    getOntologyTrace(session, selectedTraceId)
      .then((d) => {
        if (cancelled) return;
        setDetail(d);
        setSelectedSpan(d.spans?.[0] ?? null);
      })
      .catch((err) => {
        if (!cancelled) toast(translateApiError(err, t), { tone: "danger" });
      })
      .finally(() => {
        if (!cancelled) setLoadingDetail(false);
      });
    return () => {
      cancelled = true;
    };
  }, [selectedTraceId, session, toast, t]);

  const totalSpanMs = useMemo(() => {
    if (!detail?.spans?.length) return 1;
    const sum = detail.spans.reduce((acc, s) => acc + Math.max(1, s.durationMs || 0), 0);
    return Math.max(1, detail.trace.totalDurationMs || 0, sum);
  }, [detail]);

  const spanOffsets = useMemo(() => {
    const out: Array<{ span: ExecutionSpan; leftPct: number; widthPct: number }> = [];
    if (!detail?.spans?.length) return out;
    let cursor = 0;
    for (const sp of detail.spans) {
      const dur = Math.max(1, sp.durationMs || 1);
      const leftPct = Math.min(92, (cursor / totalSpanMs) * 100);
      const widthPct = Math.max(6, Math.min(100 - leftPct, (dur / totalSpanMs) * 100));
      out.push({ span: sp, leftPct, widthPct });
      cursor += dur;
    }
    return out;
  }, [detail, totalSpanMs]);

  const handleRunReplay = async () => {
    if (!detail) return;
    setReplaying(true);
    setReplayErr("");
    setReplayResult(null);
    try {
      const res = await replayOntologyTrace(session, detail.trace.id, {
        promptVersionId: candidatePromptId || undefined,
        model: candidateModel.trim() || undefined,
        providerMode,
      });
      setReplayResult(res);
    } catch (err) {
      setReplayErr(translateApiError(err, t));
    } finally {
      setReplaying(false);
    }
  };

  const openExportModal = () => {
    if (!detail) return;
    const target = detail.trace.functionName || detail.trace.agentType || "agent";
    setExportSuiteName(`trace_regression_${target}`);
    setExportCaseId(`trace_${detail.trace.id}`);
    setExportDescription(`Exported from production trace ${detail.trace.id}`);
    setExportErr("");
    setExportResult(null);
    setExportOpen(true);
  };

  const handleExportToEval = async () => {
    if (!detail) return;
    setExporting(true);
    setExportErr("");
    try {
      const res = await exportTraceToEvalCase(session, detail.trace.id, {
        suiteName: exportSuiteName.trim() || undefined,
        caseId: exportCaseId.trim() || undefined,
        description: exportDescription.trim() || undefined,
      });
      setExportResult(res);
      toast(
        t("traceEvalExport.exportedTitle", {
          suite: res.suite?.name || exportSuiteName,
          caseId: res.case?.id || exportCaseId,
        }),
        { tone: "success" },
      );
    } catch (err) {
      setExportErr(translateApiError(err, t));
    } finally {
      setExporting(false);
    }
  };

  const kindLabel = (k: string) => t(`traceDebugger.kind_${k}`, { defaultValue: k });
  const spanLabel = (k: string) => t(`traceDebugger.span_${k}`, { defaultValue: k });
  const statusLabel = (s: string) => t(`traceDebugger.status_${s}`, { defaultValue: s });

  return (
    <div
      className="flex-1 min-h-0 overflow-y-auto p-5 flex flex-col gap-4"
      data-testid="agent-trace-debugger-panel"
      style={{ background: "var(--bg-canvas)" }}
    >
      {/* Header Banner */}
      <div className="flex flex-wrap items-start justify-between gap-3">
        <div className="min-w-0">
          <div className="flex items-center gap-2 flex-wrap">
            <h2 className="text-[15px] font-semibold" style={{ color: "var(--text-primary)" }}>
              {t("traceDebugger.title")}
            </h2>
            <Badge tone="green">
              <ShieldCheck size={11} />
              {t("traceDebugger.piiRedactedBadge")}
            </Badge>
          </div>
          <p className="text-[12px] mt-1" style={{ color: "var(--text-secondary)" }}>
            {t("traceDebugger.subtitle")}
          </p>
        </div>
        <div className="flex items-center gap-2">
          <Select
            value={kindFilter}
            onChange={(e) => setKindFilter(e.target.value)}
            data-testid="trace-kind-filter"
            className="h-8 text-[12px]"
          >
            <option value="">{t("traceDebugger.filterAll")}</option>
            <option value="AIP_LOGIC">{t("traceDebugger.kind_AIP_LOGIC")}</option>
            <option value="AGENT_TURN">{t("traceDebugger.kind_AGENT_TURN")}</option>
            <option value="WORKFLOW_STEP">{t("traceDebugger.kind_WORKFLOW_STEP")}</option>
          </Select>
          <Button size="xs" icon={<RefreshCw size={12} />} loading={loadingList} onClick={() => void loadList()}>
            {t("traceDebugger.refreshBtn")}
          </Button>
        </div>
      </div>

      {/* Main 2-Column Debugger Layout */}
      <div className="grid grid-cols-12 gap-4 items-start">
        {/* Left: Recorded Traces */}
        <div className="col-span-12 lg:col-span-4 flex flex-col gap-2">
          <Card>
            <CardHeader
              title={
                <span className="flex items-center gap-1.5">
                  <Activity size={14} style={{ color: "var(--accent)" }} />
                  {t("traceDebugger.tabLabel")} ({traces.length})
                </span>
              }
            />
            <CardBody className="flex flex-col gap-1.5 max-h-[680px] overflow-y-auto">
              {loadingList ? (
                <div className="py-6 flex justify-center">
                  <Spinner />
                </div>
              ) : traces.length === 0 ? (
                <EmptyState title={t("traceDebugger.tabLabel")} description={t("traceDebugger.emptyList")} />
              ) : (
                traces.map((tr) => {
                  const active = tr.id === selectedTraceId;
                  const target = tr.functionName || tr.agentType || tr.sessionId || tr.id;
                  return (
                    <button
                      key={tr.id}
                      type="button"
                      data-testid={`trace-item-${tr.id}`}
                      onClick={() => setSelectedTraceId(tr.id)}
                      className="w-full text-left rounded-lg border p-2.5 transition-colors flex flex-col gap-1 cursor-pointer"
                      style={{
                        borderColor: active ? "var(--accent)" : "var(--border-subtle)",
                        background: active ? "var(--accent-soft)" : "var(--bg-surface-muted)",
                      }}
                    >
                      <div className="flex items-center justify-between gap-2">
                        <span className="font-mono-num text-[12px] font-semibold truncate" style={{ color: "var(--text-primary)" }}>
                          {target}
                        </span>
                        <Badge tone={statusTone(tr.status)}>{statusLabel(tr.status)}</Badge>
                      </div>
                      <div className="flex items-center gap-1.5 flex-wrap">
                        <Badge tone="neutral">{kindLabel(tr.kind)}</Badge>
                        {tr.model && <Badge tone="ai" mono>{tr.model}</Badge>}
                        {tr.promptVersion && <Badge tone="blue" mono>{tr.promptVersion}</Badge>}
                      </div>
                      <div className="flex items-center justify-between text-[11px] font-mono-num" style={{ color: "var(--text-muted)" }}>
                        <span>{tr.totalDurationMs} ms · {tr.inputTokens + tr.outputTokens} tok</span>
                        <span>¥{Number(tr.costCny || 0).toFixed(4)}</span>
                      </div>
                    </button>
                  );
                })
              )}
            </CardBody>
          </Card>
        </div>

        {/* Right: Waterfall Timeline + Span Inspector + Candidate Replay */}
        <div className="col-span-12 lg:col-span-8 flex flex-col gap-4">
          {loadingDetail ? (
            <Card>
              <CardBody className="py-10 flex justify-center">
                <Spinner />
              </CardBody>
            </Card>
          ) : !detail ? (
            <Card>
              <CardBody>
                <EmptyState title={t("traceDebugger.waterfallTitle")} description={t("traceDebugger.selectHint")} />
              </CardBody>
            </Card>
          ) : (
            <>
              {/* Waterfall Timeline Card */}
              <Card>
                <CardHeader
                  title={
                    <span className="flex items-center gap-2 flex-wrap">
                      <span>{t("traceDebugger.waterfallTitle")}</span>
                      <Badge tone="neutral" mono>{detail.trace.id}</Badge>
                      <Badge tone={statusTone(detail.trace.status)}>{statusLabel(detail.trace.status)}</Badge>
                    </span>
                  }
                  action={
                    <div className="flex items-center gap-3 text-[11.5px] font-mono-num flex-wrap" style={{ color: "var(--text-muted)" }}>
                      <span className="flex items-center gap-1"><Clock size={12} /> {detail.trace.totalDurationMs} ms</span>
                      <span className="flex items-center gap-1"><Cpu size={12} /> {detail.trace.inputTokens + detail.trace.outputTokens} tok</span>
                      <span className="flex items-center gap-1"><Coins size={12} /> ¥{Number(detail.trace.costCny || 0).toFixed(4)}</span>
                      <Button
                        size="xs"
                        variant="default"
                        icon={<FlaskConical size={12} />}
                        onClick={openExportModal}
                        data-testid="trace-export-eval-btn"
                      >
                        {t("traceEvalExport.btnOpen")}
                      </Button>
                    </div>
                  }
                />
                <CardBody className="flex flex-col gap-2">
                  {spanOffsets.map(({ span, leftPct, widthPct }) => {
                    const isSel = selectedSpan?.id === span.id;
                    return (
                      <button
                        key={span.id}
                        type="button"
                        data-testid={`trace-span-${span.seq}`}
                        onClick={() => setSelectedSpan(span)}
                        className="w-full text-left rounded-lg border px-3 py-2 transition-colors flex flex-col gap-1.5 cursor-pointer"
                        style={{
                          borderColor: isSel ? "var(--accent)" : "var(--border-subtle)",
                          background: isSel ? "var(--accent-soft)" : "var(--bg-surface-muted)",
                        }}
                      >
                        <div className="flex items-center justify-between gap-2 flex-wrap">
                          <div className="flex items-center gap-2 min-w-0">
                            <span className="font-mono-num text-[11px]" style={{ color: "var(--text-muted)" }}>#{span.seq}</span>
                            <Badge tone={spanTone(span.spanKind)}>{spanLabel(span.spanKind)}</Badge>
                            <span className="text-[12px] font-medium truncate" style={{ color: "var(--text-primary)" }}>{span.name}</span>
                            {span.name === "multimodal_visual_taint_guard" && (
                              <Badge tone="amber" data-testid="trace-span-visual-taint-badge">
                                {t("multimodal.visualTaintGuardBadge")}
                              </Badge>
                            )}
                          </div>
                          <div className="flex items-center gap-2 text-[11px] font-mono-num" style={{ color: "var(--text-muted)" }}>
                            <span>{span.durationMs} ms</span>
                            {(span.inputTokens > 0 || span.outputTokens > 0) && (
                              <span>{span.inputTokens}/{span.outputTokens} tok</span>
                            )}
                            <Badge tone={statusTone(span.status)}>{statusLabel(span.status)}</Badge>
                          </div>
                        </div>
                        {(() => {
                          const mediaItems = extractSpanMedia(span);
                          if (mediaItems.length === 0) return null;
                          return (
                            <div className="flex flex-wrap gap-1.5" data-testid="trace-span-media-summary">
                              {mediaItems.map((m, idx) => (
                                <Badge key={`${m.documentId || m.attachmentId || m.filename || idx}-${idx}`} tone="blue" mono>
                                  {m.filename || m.documentId || m.attachmentId || "media"} · {m.mimeType} · {formatMediaKB(m.sizeBytes)}
                                  {m.pageCount && m.pageCount > 0 ? ` · ${t("multimodal.pagesCount", { count: m.pageCount })}` : ""}
                                </Badge>
                              ))}
                            </div>
                          );
                        })()}
                        <div
                          className="relative h-2 w-full rounded-full overflow-hidden"
                          style={{ background: "var(--border-subtle)" }}
                        >
                          <div
                            className="absolute top-0 bottom-0 rounded-full"
                            style={{
                              left: `${leftPct}%`,
                              width: `${widthPct}%`,
                              background: span.status === "FAILED" || span.status === "BLOCKED" ? "var(--danger)" : "var(--accent)",
                            }}
                          />
                        </div>
                      </button>
                    );
                  })}

                  {/* Span Inspector */}
                  {selectedSpan && (
                    <div
                      className="mt-2 rounded-lg border p-3 flex flex-col gap-2"
                      style={{ background: "var(--bg-surface-muted)", borderColor: "var(--border-subtle)" }}
                    >
                      <div className="flex items-center justify-between gap-2">
                        <strong className="text-[12px]" style={{ color: "var(--text-primary)" }}>
                          {t("traceDebugger.spanInspectorTitle")} · #{selectedSpan.seq} {selectedSpan.name}
                        </strong>
                        <Badge tone={spanTone(selectedSpan.spanKind)}>{spanLabel(selectedSpan.spanKind)}</Badge>
                      </div>
                      <div className="grid grid-cols-1 md:grid-cols-2 gap-2">
                        <div>
                          <div className="text-[11px] font-semibold mb-1" style={{ color: "var(--text-muted)" }}>
                            {t("traceDebugger.spanInputLabel")}
                          </div>
                          <pre
                            className="rounded border p-2 font-mono-num text-[11px] overflow-auto max-h-[160px] whitespace-pre-wrap break-all"
                            style={{ background: "var(--bg-surface)", borderColor: "var(--border-subtle)", color: "var(--text-primary)" }}
                          >
                            {JSON.stringify(selectedSpan.inputJson ?? {}, null, 2)}
                          </pre>
                        </div>
                        <div>
                          <div className="text-[11px] font-semibold mb-1" style={{ color: "var(--text-muted)" }}>
                            {t("traceDebugger.spanOutputLabel")}
                          </div>
                          <pre
                            className="rounded border p-2 font-mono-num text-[11px] overflow-auto max-h-[160px] whitespace-pre-wrap break-all"
                            style={{ background: "var(--bg-surface)", borderColor: "var(--border-subtle)", color: "var(--text-primary)" }}
                          >
                            {JSON.stringify(selectedSpan.outputJson ?? {}, null, 2)}
                          </pre>
                        </div>
                      </div>
                    </div>
                  )}
                </CardBody>
              </Card>

              {/* Candidate Replay Card */}
              <Card>
                <CardHeader
                  title={t("traceDebugger.replayTitle")}
                  action={<Badge tone="green">{t("traceDebugger.replaySandboxBadge")}</Badge>}
                />
                <CardBody className="flex flex-col gap-3">
                  <p className="text-[12px]" style={{ color: "var(--text-secondary)" }}>
                    {t("traceDebugger.replayDesc")}
                  </p>
                  <div className="grid grid-cols-1 md:grid-cols-2 gap-3 items-end">
                    <div className="md:col-span-2">
                      <FieldLabel>{t("traceDebugger.promptVersionLabel")}</FieldLabel>
                      <Select
                        className="w-full"
                        value={candidatePromptId}
                        onChange={(e) => setCandidatePromptId(e.target.value)}
                        data-testid="trace-replay-prompt-select"
                      >
                        <option value="">{t("traceDebugger.promptVersionKeep")}</option>
                        {prompts.map((pv) => (
                          <option key={pv.id} value={pv.id}>
                            {pv.functionName} · {pv.versionTag}
                          </option>
                        ))}
                      </Select>
                    </div>
                    <div>
                      <FieldLabel>{t("traceDebugger.modelLabel")}</FieldLabel>
                      <Input
                        className="w-full"
                        value={candidateModel}
                        onChange={(e) => setCandidateModel(e.target.value)}
                        placeholder={t("traceDebugger.modelPlaceholder")}
                        data-testid="trace-replay-model-input"
                      />
                    </div>
                    <div>
                      <FieldLabel>{t("traceDebugger.providerModeLabel")}</FieldLabel>
                      <Select
                        className="w-full"
                        value={providerMode}
                        onChange={(e) => setProviderMode(e.target.value as "live" | "replay")}
                        data-testid="trace-replay-mode-select"
                      >
                        <option value="live">{t("traceDebugger.modeLive")}</option>
                        <option value="replay">{t("traceDebugger.modeReplay")}</option>
                      </Select>
                    </div>
                  </div>
                  <div className="flex justify-end">
                    <Button
                      variant="primary"
                      size="sm"
                      icon={<Play size={13} />}
                      loading={replaying}
                      onClick={() => void handleRunReplay()}
                      data-testid="trace-run-replay-btn"
                    >
                      {t("traceDebugger.runReplayBtn")}
                    </Button>
                  </div>

                  {replayErr && <Callout tone="danger">{replayErr}</Callout>}

                  {replayResult && (
                    <div className="flex flex-col gap-3 pt-2 border-t" style={{ borderColor: "var(--border-subtle)" }}>
                      <div className="grid grid-cols-1 sm:grid-cols-3 gap-2">
                        <div
                          className="rounded-lg border p-2.5"
                          style={{ background: "var(--bg-surface-muted)", borderColor: "var(--border-subtle)" }}
                        >
                          <div className="text-[11px]" style={{ color: "var(--text-muted)" }}>{t("traceDebugger.deltaTokens")}</div>
                          <div className="font-mono-num text-[14px] font-semibold" style={{ color: "var(--text-primary)" }}>
                            {formatDelta(replayResult.totalTokenDelta, " tok")}
                          </div>
                          <div className="text-[10.5px] font-mono-num" style={{ color: "var(--text-muted)" }}>
                            {replayResult.baselineTokens} → {replayResult.candidateTokens}
                          </div>
                        </div>
                        <div
                          className="rounded-lg border p-2.5"
                          style={{ background: "var(--bg-surface-muted)", borderColor: "var(--border-subtle)" }}
                        >
                          <div className="text-[11px]" style={{ color: "var(--text-muted)" }}>{t("traceDebugger.deltaDuration")}</div>
                          <div className="font-mono-num text-[14px] font-semibold" style={{ color: "var(--text-primary)" }}>
                            {formatDelta(replayResult.totalDurationDeltaMs, " ms")}
                          </div>
                          <div className="text-[10.5px] font-mono-num" style={{ color: "var(--text-muted)" }}>
                            {replayResult.baselineDurationMs} → {replayResult.candidateDurationMs} ms
                          </div>
                        </div>
                        <div
                          className="rounded-lg border p-2.5"
                          style={{ background: "var(--bg-surface-muted)", borderColor: "var(--border-subtle)" }}
                        >
                          <div className="text-[11px]" style={{ color: "var(--text-muted)" }}>{t("traceDebugger.deltaCost")}</div>
                          <div className="font-mono-num text-[14px] font-semibold" style={{ color: "var(--text-primary)" }}>
                            {replayResult.totalCostDeltaCny >= 0 ? "+" : ""}¥{Number(replayResult.totalCostDeltaCny || 0).toFixed(4)}
                          </div>
                          <div
                            className="text-[10.5px] font-mono-num truncate"
                            title={`${replayResult.baselineModel || "-"} → ${replayResult.candidateModel || "-"}`}
                            style={{ color: "var(--text-muted)" }}
                          >
                            {replayResult.baselineModel || "-"} → {replayResult.candidateModel || "-"}
                          </div>
                        </div>
                      </div>

                      <div>
                        <div className="text-[11.5px] font-semibold mb-1" style={{ color: "var(--text-secondary)" }}>
                          {t("traceDebugger.diffOutputTitle")}
                        </div>
                        <pre
                          data-testid="trace-replay-diff"
                          className="rounded-lg border p-3 font-mono-num text-[11.5px] overflow-auto max-h-[240px] whitespace-pre-wrap"
                          style={{ background: "var(--bg-surface-muted)", borderColor: "var(--border-subtle)", color: "var(--text-primary)" }}
                        >
                          {replayResult.outputUnifiedDiff || t("traceDebugger.diffNoChange")}
                        </pre>
                      </div>

                      {replayResult.spanDiffs?.length > 0 && (
                        <div className="flex flex-col gap-1.5">
                          <div className="text-[11.5px] font-semibold" style={{ color: "var(--text-secondary)" }}>
                            {t("traceDebugger.spanDiffsTitle")} ({replayResult.spanDiffs.length})
                          </div>
                          {replayResult.spanDiffs.map((sd) => (
                            <div
                              key={sd.seq}
                              className="rounded border px-2.5 py-2 flex items-center justify-between gap-2 text-[11.5px]"
                              style={{ background: "var(--bg-surface-muted)", borderColor: "var(--border-subtle)" }}
                            >
                              <div className="flex items-center gap-2 min-w-0">
                                <span className="font-mono-num" style={{ color: "var(--text-muted)" }}>#{sd.seq}</span>
                                <Badge tone={spanTone(sd.spanKind)}>{spanLabel(sd.spanKind)}</Badge>
                                <span className="truncate" style={{ color: "var(--text-primary)" }}>{sd.name}</span>
                              </div>
                              <div className="flex items-center gap-2 font-mono-num shrink-0" style={{ color: "var(--text-muted)" }}>
                                <span>{formatDelta(sd.tokenDelta, " tok")}</span>
                                <span>{formatDelta(sd.durationDeltaMs, " ms")}</span>
                              </div>
                            </div>
                          ))}
                        </div>
                      )}
                    </div>
                  )}
                </CardBody>
              </Card>
            </>
          )}
        </div>
      </div>

      {/* Trace-to-Eval Sanitized Regression Case Modal */}
      <Modal
        open={exportOpen}
        onClose={() => setExportOpen(false)}
        title={t("traceEvalExport.modalTitle")}
        width={560}
      >
        <div className="flex flex-col gap-3" data-testid="trace-export-eval-modal">
          <p className="m-0 text-[12px]" style={{ color: "var(--text-secondary)" }}>
            {t("traceEvalExport.modalSubtitle")}
          </p>
          <div>
            <FieldLabel>{t("traceEvalExport.suiteNameLabel")}</FieldLabel>
            <Input
              value={exportSuiteName}
              onChange={(e) => setExportSuiteName(e.target.value)}
              data-testid="trace-export-suite-input"
            />
          </div>
          <div>
            <FieldLabel>{t("traceEvalExport.caseIdLabel")}</FieldLabel>
            <Input
              value={exportCaseId}
              onChange={(e) => setExportCaseId(e.target.value)}
              className="font-mono-num"
              data-testid="trace-export-case-input"
            />
          </div>
          <div>
            <FieldLabel>{t("traceEvalExport.descriptionLabel")}</FieldLabel>
            <Input
              value={exportDescription}
              onChange={(e) => setExportDescription(e.target.value)}
              data-testid="trace-export-desc-input"
            />
          </div>
          {exportErr && <Callout tone="danger">{exportErr}</Callout>}
          {exportResult && (
            <div data-testid="trace-export-eval-result">
              <Callout
                tone="success"
                title={t("traceEvalExport.exportedTitle", {
                  suite: exportResult.suite?.name || exportSuiteName,
                  caseId: exportResult.case?.id || exportCaseId,
                })}
              >
                <div className="text-[12px]">
                  {t("traceEvalExport.exportedSummary", {
                    pii: exportResult.redactedPiiCount ?? 0,
                    stripped: exportResult.strippedSpanCount ?? 0,
                    cites: exportResult.extractedCitedPks?.length ?? 0,
                  })}
                </div>
                {exportResult.extractedCitedPks && exportResult.extractedCitedPks.length > 0 && (
                  <div className="flex flex-wrap gap-1 mt-1.5">
                    {exportResult.extractedCitedPks.map((pk) => (
                      <Badge key={pk} tone="blue" mono>{pk}</Badge>
                    ))}
                  </div>
                )}
              </Callout>
            </div>
          )}
          <div className="flex items-center justify-end gap-2 pt-1">
            <Button size="sm" variant="default" onClick={() => setExportOpen(false)}>
              {t("common.close")}
            </Button>
            <Button
              size="sm"
              variant="primary"
              icon={<FlaskConical size={12} />}
              loading={exporting}
              onClick={() => void handleExportToEval()}
              data-testid="trace-export-eval-submit-btn"
            >
              {t("traceEvalExport.confirmBtn")}
            </Button>
          </div>
        </div>
      </Modal>
    </div>
  );
}
