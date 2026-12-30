import {
  CheckCircle2,
  Eye,
  FileCheck2,
  FileImage,
  GitBranch,
  Plus,
  Save,
  Send,
  Sparkles,
  Trash2,
  XCircle,
} from "lucide-react";
import { useCallback, useEffect, useMemo, useState } from "react";
import { useTranslation } from "react-i18next";
import {
  commitMediaDraft,
  extractMediaDraft,
  fetchMediaDocumentContent,
  listMediaChunks,
  listMediaDrafts,
  updateMediaDraft,
  type SessionConfig,
} from "../api";
import {
  Badge,
  Button,
  Callout,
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
import { PdfCitationViewer } from "./PdfCitationViewer";
import type {
  ActionParam,
  ActionType,
  CitationBBox,
  CompiledOntology,
  ExtractedChildRecord,
  MediaChunk,
  MediaDocument,
  MediaExtractionDraft,
  MediaFieldCitation,
  MediaStagingFailedStep,
  SubgraphChildSpec,
} from "../types";

export interface MediaVisionExtractionDrawerProps {
  open: boolean;
  onClose: () => void;
  ontology: CompiledOntology;
  session: SessionConfig;
  document: MediaDocument | null;
  onDraftChanged?: () => void;
}

function isImageDoc(doc: MediaDocument | null): boolean {
  if (!doc) return false;
  const ext = (doc.fileExt || "").toLowerCase();
  return ext === ".png" || ext === ".jpg" || ext === ".jpeg" || ext === ".webp" || doc.contentType.startsWith("image/");
}

function isPdfDoc(doc: MediaDocument | null): boolean {
  if (!doc) return false;
  return (doc.fileExt || "").toLowerCase() === ".pdf" || doc.contentType.includes("pdf");
}

function defaultActionName(ontology: CompiledOntology): string {
  const actions = Object.values(ontology.actionTypes || {});
  const createFirst = actions.find((a) => a.apiName.toLowerCase().startsWith("create"));
  return createFirst?.apiName || actions[0]?.apiName || "";
}

function coerceInputVal(param: ActionParam | undefined, raw: string): unknown {
  if (!param) return raw;
  if (param.type.kind === "objectRefList") {
    return raw
      .split(",")
      .map((s) => s.trim())
      .filter(Boolean);
  }
  const base = param.type.base;
  if (base === "integer" || base === "long") {
    if (raw.trim() === "") return "";
    const n = Number(raw);
    return Number.isFinite(n) ? Math.trunc(n) : raw;
  }
  if (base === "double" || base === "decimal") {
    if (raw.trim() === "") return "";
    const n = Number(raw);
    return Number.isFinite(n) ? n : raw;
  }
  if (base === "boolean") {
    return raw === "true";
  }
  return raw;
}

function formatCommitSummary(resp: Record<string, unknown> | undefined, isEn: boolean): string {
  if (!resp) return "";
  const parts: string[] = [];
  if (resp.status) parts.push(`${isEn ? "Status" : "状态"}: ${String(resp.status)}`);
  if (resp.ontologyVersion) parts.push(`v${String(resp.ontologyVersion)}`);
  if (resp.consistencyToken) parts.push(String(resp.consistencyToken));
  const edits = resp.edits as { created?: Array<{ type: string; pk: string }>; modified?: Array<{ type: string; pk: string }> } | undefined;
  const touched = [...(edits?.created || []), ...(edits?.modified || [])];
  if (touched.length > 0) {
    parts.push(`${isEn ? "Objects" : "变更对象"}: ${touched.map((o) => `${o.type}/${o.pk}`).join(", ")}`);
  }
  return parts.length > 0 ? parts.join(" · ") : JSON.stringify(resp);
}

export function MediaVisionExtractionDrawer({
  open,
  onClose,
  ontology,
  session,
  document: doc,
  onDraftChanged,
}: MediaVisionExtractionDrawerProps) {
  const { t } = useTranslation();
  const isEn = getCurrentLocale() === "en-US";
  const { toast } = useToast();

  const actionTypes = useMemo(
    () => Object.values(ontology.actionTypes || {}).sort((a, b) => a.apiName.localeCompare(b.apiName)),
    [ontology.actionTypes],
  );

  const [previewTab, setPreviewTab] = useState<"source" | "chunks">("source");
  const [contentBlobUrl, setContentBlobUrl] = useState<string>("");
  const [contentType, setContentType] = useState<string>("");
  const [contentText, setContentText] = useState<string>("");
  const [loadingPreview, setLoadingPreview] = useState(false);
  const [chunks, setChunks] = useState<MediaChunk[]>([]);

  const [targetActionType, setTargetActionType] = useState<string>(() => defaultActionName(ontology));
  const [extractionMode, setExtractionMode] = useState<"SINGLE" | "SUBGRAPH">("SINGLE");
  const [rootStepId, setRootStepId] = useState<string>("root");
  const [childSpecs, setChildSpecs] = useState<Array<{ targetActionType: string; parentParam: string; relationName: string }>>([]);
  const [providerMode, setProviderMode] = useState<"live" | "replay">("live");
  const [instructions, setInstructions] = useState<string>("");

  const [drafts, setDrafts] = useState<MediaExtractionDraft[]>([]);
  const [activeDraft, setActiveDraft] = useState<MediaExtractionDraft | null>(null);
  const [editableFields, setEditableFields] = useState<Record<string, unknown>>({});
  const [editableChildren, setEditableChildren] = useState<ExtractedChildRecord[]>([]);
  const [selectedChildStepId, setSelectedChildStepId] = useState<string>("");
  const [reviewNotes, setReviewNotes] = useState<string>("");

  const [extracting, setExtracting] = useState(false);
  const [saving, setSaving] = useState(false);
  const [committing, setCommitting] = useState(false);
  const [stagingScenario, setStagingScenario] = useState(false);
  const [errorMsg, setErrorMsg] = useState<string>("");
  const [commitBanner, setCommitBanner] = useState<{
    rid: string;
    summary: string;
    scenarioId?: string;
    failedSteps?: MediaStagingFailedStep[];
  } | null>(null);
  const [activeCitation, setActiveCitation] = useState<{
    label: string;
    page?: number;
    quote?: string;
    bboxes?: CitationBBox[];
  } | null>(null);

  useEffect(() => {
    if (!targetActionType || !ontology.actionTypes?.[targetActionType]) {
      setTargetActionType(defaultActionName(ontology));
    }
  }, [ontology, targetActionType]);

  const selectDraft = useCallback((d: MediaExtractionDraft | null) => {
    setActiveDraft(d);
    setEditableFields(d ? { ...(d.extractedFields || {}) } : {});
    setEditableChildren(
      d?.subgraphPayload?.children
        ? d.subgraphPayload.children.map((c) => ({ ...c, fields: { ...(c.fields || {}) } }))
        : [],
    );
    setSelectedChildStepId("");
    if (d?.extractionMode === "SUBGRAPH") {
      setExtractionMode("SUBGRAPH");
      if (d.subgraphPayload?.rootStepId) setRootStepId(d.subgraphPayload.rootStepId);
    }
    setReviewNotes(d?.reviewNotes || "");
    if (d?.targetActionType) {
      setTargetActionType(d.targetActionType);
    }
    setCommitBanner(
      d?.status === "SUBMITTED"
        ? {
            rid: d.submittedActionRid || "APPLIED",
            summary: formatCommitSummary(d.actionResponse, isEn),
          }
        : null,
    );
  }, [isEn]);

  // Load original binary/text preview, chunks, and existing drafts whenever opened for a document.
  useEffect(() => {
    if (!open || !doc) return;
    let active = true;
    let createdUrl = "";

    setErrorMsg("");
    setCommitBanner(null);
    setLoadingPreview(true);
    setPreviewTab("source");

    void (async () => {
      try {
        const [contentRes, chunkList, draftList] = await Promise.all([
          fetchMediaDocumentContent(session, doc.mediaSetId, doc.id).catch(() => null),
          listMediaChunks(session, doc.mediaSetId, doc.id).catch(() => [] as MediaChunk[]),
          listMediaDrafts(session, { documentId: doc.id, limit: 20 }).catch(() => [] as MediaExtractionDraft[]),
        ]);
        if (!active) {
          if (contentRes?.blobUrl) URL.revokeObjectURL(contentRes.blobUrl);
          return;
        }
        if (contentRes) {
          createdUrl = contentRes.blobUrl;
          setContentBlobUrl(contentRes.blobUrl);
          setContentType(contentRes.contentType);
          setContentText(contentRes.text || "");
        } else {
          setContentBlobUrl("");
          setContentType("");
          setContentText("");
        }
        setChunks(chunkList);
        setDrafts(draftList);
        if (draftList.length > 0) {
          selectDraft(draftList[0]);
        } else {
          selectDraft(null);
        }
      } finally {
        if (active) setLoadingPreview(false);
      }
    })();

    return () => {
      active = false;
      if (createdUrl) URL.revokeObjectURL(createdUrl);
    };
  }, [open, doc, session, selectDraft]);

  const activeActionSpec: ActionType | undefined = useMemo(
    () => ontology.actionTypes?.[activeDraft?.targetActionType || targetActionType],
    [ontology.actionTypes, activeDraft?.targetActionType, targetActionType],
  );

  const citationByField = useMemo(() => {
    const map: Record<string, MediaFieldCitation> = {};
    for (const c of activeDraft?.fieldCitations || []) {
      map[c.field] = c;
    }
    return map;
  }, [activeDraft]);

  const orderedFieldNames = useMemo(() => {
    const set = new Set<string>();
    const out: string[] = [];
    for (const pn of activeActionSpec?.paramOrder || []) {
      if (!set.has(pn)) {
        set.add(pn);
        out.push(pn);
      }
    }
    for (const k of Object.keys(editableFields)) {
      if (!set.has(k)) {
        set.add(k);
        out.push(k);
      }
    }
    return out;
  }, [activeActionSpec, editableFields]);

  const handleRunExtract = async () => {
    if (!doc || !targetActionType) return;
    setExtracting(true);
    setErrorMsg("");
    setCommitBanner(null);
    try {
      const normalizedRoot = rootStepId.trim() || "root";
      const childExtractions: SubgraphChildSpec[] =
        extractionMode === "SUBGRAPH"
          ? childSpecs
              .filter((c) => c.targetActionType)
              .map((c, idx) => ({
                stepPrefix: c.relationName || `child_${idx + 1}`,
                relationName: c.relationName || undefined,
                targetActionType: c.targetActionType,
                parentBindings: c.parentParam
                  ? { [c.parentParam]: `{{$batch.${normalizedRoot}}}` }
                  : undefined,
              }))
          : [];

      const created = await extractMediaDraft(session, {
        mediaSetId: doc.mediaSetId,
        documentId: doc.id,
        targetActionType,
        extractionMode,
        subgraphBlueprint:
          extractionMode === "SUBGRAPH" && childExtractions.length > 0
            ? { rootStepId: normalizedRoot, childExtractions }
            : undefined,
        providerMode,
        instructions: instructions.trim() || undefined,
      });
      setDrafts((prev) => [created, ...prev.filter((d) => d.id !== created.id)]);
      selectDraft(created);
      onDraftChanged?.();
      toast(
        isEn
          ? `Extracted ${Object.keys(created.extractedFields || {}).length} structured fields (${created.providerMode})`
          : `已完成多模态结构化抽取（共 ${Object.keys(created.extractedFields || {}).length} 个字段 · 模式 ${created.providerMode}）`,
        { tone: "success" },
      );
    } catch (e) {
      const msg = (e as Error).message;
      setErrorMsg(msg);
      toast(isEn ? "Extraction failed" : "视觉抽取返回显式错误", { tone: "danger", detail: msg });
    } finally {
      setExtracting(false);
    }
  };

  const isSubgraphDraft = activeDraft?.extractionMode === "SUBGRAPH" || editableChildren.length > 0;

  const currentSubgraphPayload = useMemo(() => {
    if (!isSubgraphDraft) return undefined;
    return {
      rootStepId: activeDraft?.subgraphPayload?.rootStepId || rootStepId.trim() || "root",
      children: editableChildren,
    };
  }, [isSubgraphDraft, activeDraft?.subgraphPayload?.rootStepId, rootStepId, editableChildren]);

  const handleSaveDraft = async (nextStatus?: "PENDING_REVIEW" | "REJECTED") => {
    if (!activeDraft) return;
    setSaving(true);
    setErrorMsg("");
    try {
      const updated = await updateMediaDraft(session, activeDraft.id, {
        extractedFields: editableFields,
        subgraphPayload: currentSubgraphPayload,
        reviewNotes,
        status: nextStatus,
      });
      setDrafts((prev) => prev.map((d) => (d.id === updated.id ? updated : d)));
      selectDraft(updated);
      onDraftChanged?.();
      toast(
        nextStatus === "REJECTED"
          ? isEn
            ? "Draft rejected"
            : "已拒绝该抽取草案"
          : isEn
            ? "Saved reviewer edits"
            : "已保存人工核对修改",
        { tone: "success" },
      );
    } catch (e) {
      setErrorMsg((e as Error).message);
    } finally {
      setSaving(false);
    }
  };

  const handleCommitDraft = async (stageInScenario = false) => {
    if (!activeDraft) return;
    if (stageInScenario) {
      setStagingScenario(true);
    } else {
      setCommitting(true);
    }
    setErrorMsg("");
    try {
      const res = await commitMediaDraft(session, activeDraft.id, {
        parameters: editableFields,
        subgraphPayload: currentSubgraphPayload,
        stageInScenario: stageInScenario || undefined,
        scenarioName: stageInScenario ? `${doc?.filename || "Draft"} CoW Scenario` : undefined,
        reviewNotes: reviewNotes || undefined,
      });
      setDrafts((prev) => prev.map((d) => (d.id === res.draft.id ? res.draft : d)));
      selectDraft(res.draft);
      setCommitBanner({
        rid: res.stagedInScenario
          ? res.scenarioId || "SCENARIO_STAGED"
          : res.draft.submittedActionRid || "APPLIED",
        summary: res.stagedInScenario
          ? t("aipSubgraphMatrix.stagedScenarioBanner", { scenarioId: res.scenarioId || "" })
          : formatCommitSummary(res.actionResult ?? res.batchResult, isEn),
        scenarioId: res.scenarioId,
        failedSteps: res.failedSteps,
      });
      onDraftChanged?.();
      const failedCount = res.failedSteps?.length ?? 0;
      if (failedCount > 0) {
        toast(t("aipSubgraphMatrix.stagedPartiallyTitle", { count: failedCount }), { tone: "warning" });
        return;
      }
      toast(
        res.stagedInScenario
          ? t("aipSubgraphMatrix.stagedScenarioBanner", { scenarioId: res.scenarioId || "" })
          : isEn
            ? `Committed via standard action-service (${res.draft.submittedActionRid || "OK"})`
            : `已通过标准 action-service 校验并落库（${res.draft.submittedActionRid || "已提交"}）`,
        { tone: "success" },
      );
    } catch (e) {
      const msg = (e as Error).message;
      setErrorMsg(msg);
      toast(isEn ? "Action commit rejected" : "Action 提交校验未通过", { tone: "danger", detail: msg });
    } finally {
      setCommitting(false);
      setStagingScenario(false);
    }
  };

  const isReadOnlyDraft = activeDraft?.status === "SUBMITTED" || activeDraft?.status === "REJECTED";

  return (
    <Modal
      open={open}
      onClose={onClose}
      width={1080}
      title={
        <div className="flex items-center gap-2 flex-wrap">
          <Sparkles size={15} style={{ color: "var(--accent)" }} />
          <span>{isEn ? "Multimodal Vision Extraction & Human Review" : "AI 视觉结构化抽取与人机核对落库"}</span>
          {doc && (
            <Badge tone="blue" mono>
              {doc.filename} · v{doc.versionNum || 1}
            </Badge>
          )}
        </div>
      }
    >
      {!doc ? null : (
        <div className="grid grid-cols-1 lg:grid-cols-12 gap-4" data-testid="vision-extraction-workbench">
          {/* Left Pane: Original Visual / PDF / Text Preview + Chunks */}
          <div className="lg:col-span-5 flex flex-col gap-3">
            <div className="flex items-center justify-between gap-2">
              <SegmentedControl
                value={previewTab}
                onChange={(v) => setPreviewTab(v as "source" | "chunks")}
                options={[
                  { value: "source", label: isEn ? "Original Preview" : "原件预览" },
                  { value: "chunks", label: isEn ? `Chunks (${chunks.length})` : `解析分块 (${chunks.length})` },
                ]}
              />
              <Badge tone="neutral" mono>
                {doc.fileExt} · {(doc.byteSize / 1024).toFixed(1)} KB
              </Badge>
            </div>

            <div
              className="rounded-[10px] border p-3 overflow-auto max-h-[540px] min-h-[340px]"
              style={{ borderColor: "var(--border-subtle)", background: "var(--bg-surface-muted)" }}
            >
              {loadingPreview ? (
                <div className="py-16 text-center">
                  <Spinner />
                </div>
              ) : previewTab === "source" ? (
                isImageDoc(doc) && contentBlobUrl ? (
                  <div className="flex flex-col gap-2">
                    <div className="flex items-center gap-1.5 text-[11.5px]" style={{ color: "var(--text-muted)" }}>
                      <FileImage size={13} />
                      <span>{isEn ? "Original image asset (base64 encoded for live Vision LLM)" : "原始影像件（live 模式将以 Base64 传给多模态 Vision 模型）"}</span>
                    </div>
                    <img
                      src={contentBlobUrl}
                      alt={doc.filename}
                      className="max-w-full rounded-[8px] border object-contain"
                      style={{ borderColor: "var(--border-subtle)", background: "var(--bg-surface)" }}
                    />
                  </div>
                ) : isPdfDoc(doc) && contentBlobUrl ? (
                  <PdfCitationViewer
                    blobUrl={contentBlobUrl}
                    filename={doc.filename}
                    pageCountHint={doc.pageCount || 1}
                    initialPage={activeCitation?.page}
                    bboxes={activeCitation?.bboxes}
                    highlightQuote={activeCitation?.quote}
                    highlightLabel={activeCitation?.label}
                    height={460}
                  />
                ) : contentText ? (
                  <pre className="m-0 whitespace-pre-wrap text-[12px] leading-relaxed font-mono" style={{ color: "var(--text-secondary)" }}>
                    {contentText}
                  </pre>
                ) : (
                  <div className="py-12 text-center text-[12.5px]" style={{ color: "var(--text-muted)" }}>
                    {isEn
                      ? `Binary content (${contentType || doc.contentType}). Switch to Chunks tab to inspect extracted text.`
                      : `二进制原件（${contentType || doc.contentType}），可切换至「解析分块」查看抽取片段。`}
                  </div>
                )
              ) : (
                <div className="flex flex-col gap-2">
                  {chunks.map((ch) => (
                    <div
                      key={ch.id}
                      className="rounded-[8px] border p-2.5 text-[12px]"
                      style={{ background: "var(--bg-surface)", borderColor: "var(--border-subtle)" }}
                    >
                      <div className="flex items-center justify-between gap-2 mb-1">
                        <Badge tone="blue">#{ch.chunkIndex + 1} · {ch.sourceLocator}</Badge>
                        <div className="flex items-center gap-1.5">
                          {ch.pageNumber ? <span className="text-[11px] font-mono" style={{ color: "var(--text-faint)" }}>P.{ch.pageNumber}</span> : null}
                          {isPdfDoc(doc) && (
                            <Button
                              size="xs"
                              onClick={() => {
                                setActiveCitation({
                                  label: `#${ch.chunkIndex + 1} · ${ch.sourceLocator}`,
                                  page: ch.bboxes?.[0]?.page || ch.pageNumber || 1,
                                  quote: ch.content.slice(0, 120),
                                  bboxes: ch.bboxes,
                                });
                                setPreviewTab("source");
                              }}
                            >
                              {isEn ? "Locate" : "定位高亮"}
                            </Button>
                          )}
                        </div>
                      </div>
                      <div className="whitespace-pre-wrap leading-relaxed" style={{ color: "var(--text-secondary)" }}>
                        {ch.content}
                      </div>
                    </div>
                  ))}
                </div>
              )}
            </div>
          </div>

          {/* Right Pane: Vision Extraction Trigger + Structured Field Review + Action Commit */}
          <div className="lg:col-span-7 flex flex-col gap-3">
            <div
              className="rounded-[10px] border p-3 flex flex-col gap-2.5"
              style={{ borderColor: "var(--border-subtle)", background: "var(--bg-surface)" }}
            >
              <div className="grid grid-cols-1 sm:grid-cols-2 gap-2.5">
                <div>
                  <FieldLabel required>{isEn ? "Target ActionType" : "目标入库 ActionType"}</FieldLabel>
                  <Select
                    className="w-full"
                    value={targetActionType}
                    onChange={(e) => setTargetActionType(e.target.value)}
                    data-testid="vision-action-select"
                  >
                    {actionTypes.map((at) => (
                      <option key={at.apiName} value={at.apiName}>
                        {at.apiName} ({at.displayName || at.apiName})
                      </option>
                    ))}
                  </Select>
                </div>
                <div>
                  <FieldLabel>{isEn ? "Vision Provider Mode (X-AI-Provider-Mode)" : "Vision 模型执行模式"}</FieldLabel>
                  <Select
                    className="w-full"
                    value={providerMode}
                    onChange={(e) => setProviderMode(e.target.value as "live" | "replay")}
                    data-testid="vision-provider-mode-select"
                  >
                    <option value="replay">replay（{isEn ? "Explicit deterministic extraction" : "显式确定性结构化抽取演练"}）</option>
                    <option value="live">live（{isEn ? "Live Vision LLM / strict 503 if unconfigured" : "真实多模态模型 / 未配置严格 503"}）</option>
                  </Select>
                </div>
              </div>
              <div className="flex items-center justify-between gap-2 flex-wrap">
                <FieldLabel>{t("aipSubgraphMatrix.extractionModeLabel")}</FieldLabel>
                <SegmentedControl
                  value={extractionMode}
                  onChange={(v) => {
                    const next = v as "SINGLE" | "SUBGRAPH";
                    setExtractionMode(next);
                    if (next === "SUBGRAPH" && childSpecs.length === 0 && actionTypes.length > 0) {
                      const second = actionTypes.find((a) => a.apiName !== targetActionType) ?? actionTypes[0];
                      setChildSpecs([{ targetActionType: second.apiName, parentParam: second.paramOrder?.[1] || second.paramOrder?.[0] || "", relationName: "items" }]);
                    }
                  }}
                  options={[
                    { value: "SINGLE", label: t("aipSubgraphMatrix.modeSingle") },
                    { value: "SUBGRAPH", label: t("aipSubgraphMatrix.modeSubgraph") },
                  ]}
                />
              </div>
              {extractionMode === "SUBGRAPH" && (
                <div
                  className="rounded-[8px] border p-2.5 flex flex-col gap-2"
                  style={{ borderColor: "var(--border-subtle)", background: "var(--bg-surface-muted)" }}
                  data-testid="vision-subgraph-blueprint-builder"
                >
                  <div className="flex items-center justify-between gap-2 flex-wrap">
                    <div className="flex items-center gap-2">
                      <span className="text-[11.5px] font-semibold">{t("aipSubgraphMatrix.childSpecsTitle")}</span>
                      <Badge tone="blue" mono>
                        {t("aipSubgraphMatrix.parentRefHint")}
                      </Badge>
                    </div>
                    <Button
                      size="xs"
                      icon={<Plus size={11} />}
                      onClick={() => {
                        const fallback = actionTypes[0]?.apiName || "";
                        setChildSpecs((prev) => [...prev, { targetActionType: fallback, parentParam: "", relationName: `child_${prev.length + 1}` }]);
                      }}
                    >
                      {t("aipSubgraphMatrix.addChildSpec")}
                    </Button>
                  </div>
                  <div className="grid grid-cols-1 sm:grid-cols-3 gap-2">
                    <div>
                      <FieldLabel>{t("aipSubgraphMatrix.rootStepIdLabel")}</FieldLabel>
                      <Input
                        className="w-full font-mono text-[12px]"
                        value={rootStepId}
                        onChange={(e) => setRootStepId(e.target.value)}
                      />
                    </div>
                  </div>
                  {childSpecs.map((cs, idx) => (
                    <div key={idx} className="grid grid-cols-1 sm:grid-cols-12 gap-2 items-end">
                      <div className="sm:col-span-5">
                        <FieldLabel>{t("aipSubgraphMatrix.childActionLabel")}</FieldLabel>
                        <Select
                          className="w-full"
                          value={cs.targetActionType}
                          onChange={(e) =>
                            setChildSpecs((prev) =>
                              prev.map((item, i) => (i === idx ? { ...item, targetActionType: e.target.value } : item)),
                            )
                          }
                        >
                          {actionTypes.map((at) => (
                            <option key={at.apiName} value={at.apiName}>
                              {at.apiName}
                            </option>
                          ))}
                        </Select>
                      </div>
                      <div className="sm:col-span-5">
                        <FieldLabel>{t("aipSubgraphMatrix.parentParamLabel")}</FieldLabel>
                        <Input
                          className="w-full font-mono text-[12px]"
                          value={cs.parentParam}
                          placeholder="poId"
                          onChange={(e) =>
                            setChildSpecs((prev) =>
                              prev.map((item, i) => (i === idx ? { ...item, parentParam: e.target.value } : item)),
                            )
                          }
                        />
                      </div>
                      <div className="sm:col-span-2 flex justify-end">
                        <Button
                          size="xs"
                          variant="danger"
                          icon={<Trash2 size={11} />}
                          onClick={() => setChildSpecs((prev) => prev.filter((_, i) => i !== idx))}
                        >
                          {t("aipSubgraphMatrix.removeChildRow")}
                        </Button>
                      </div>
                    </div>
                  ))}
                </div>
              )}
              <div className="flex items-end gap-2">
                <div className="flex-1">
                  <FieldLabel>{isEn ? "Extraction Instructions (optional)" : "附加抽取指令（可选）"}</FieldLabel>
                  <Input
                    className="w-full"
                    value={instructions}
                    onChange={(e) => setInstructions(e.target.value)}
                    placeholder={isEn ? "e.g. Prioritize serial number and priority fields from page 1" : "例如：重点提取故障机号、优先级与预估维修费用"}
                  />
                </div>
                <Button
                  variant="primary"
                  icon={<Sparkles size={13} />}
                  loading={extracting}
                  disabled={!targetActionType}
                  onClick={() => void handleRunExtract()}
                  data-testid="vision-run-extract-btn"
                >
                  {isEn ? "Run Vision Extract" : "运行 AI 视觉抽取"}
                </Button>
              </div>
            </div>

            {errorMsg && (
              <Callout tone="danger" title={isEn ? "Explicit Vision / Action Error" : "显式校验或执行错误"}>
                <span data-testid="vision-error-callout">{errorMsg}</span>
              </Callout>
            )}

            {commitBanner && (
              <Callout
                tone={commitBanner.failedSteps?.length ? "warning" : "success"}
                title={
                  commitBanner.failedSteps?.length
                    ? t("aipSubgraphMatrix.stagedPartiallyTitle", { count: commitBanner.failedSteps.length })
                    : commitBanner.scenarioId
                      ? t("aipSubgraphMatrix.stagedScenarioTitle")
                      : isEn
                        ? "Committed via Standard action-service"
                        : "已通过标准 action-service 校验提交落库"
                }
              >
                <div
                  className="flex flex-col gap-1 text-[12px]"
                  data-testid={commitBanner.failedSteps?.length ? "vision-commit-partial" : "vision-commit-success"}
                >
                  {!commitBanner.scenarioId && (
                    <div>
                      {isEn ? "Action RID:" : "Action 执行凭证："} <strong className="font-mono">{commitBanner.rid}</strong>
                    </div>
                  )}
                  <div className="font-mono text-[11.5px] break-words opacity-85">{commitBanner.summary}</div>
                  {!!commitBanner.failedSteps?.length && (
                    <ul className="list-disc pl-4 max-h-[160px] overflow-y-auto">
                      {commitBanner.failedSteps.map((f) => (
                        <li key={f.index}>
                          <span className="font-mono">{f.stepId || `#${f.index + 1}`}</span>
                          {f.actionType ? ` (${f.actionType})` : ""}: {f.message}
                        </li>
                      ))}
                    </ul>
                  )}
                </div>
              </Callout>
            )}

            {/* Active Draft Review Form */}
            {activeDraft ? (
              <div
                className="rounded-[10px] border p-3.5 flex flex-col gap-3 max-h-[380px] overflow-y-auto"
                style={{ borderColor: "var(--border-subtle)", background: "var(--bg-surface)" }}
                data-testid="vision-draft-review-form"
              >
                <div className="flex items-center justify-between gap-2 flex-wrap">
                  <div className="flex items-center gap-2 flex-wrap">
                    <FileCheck2 size={14} style={{ color: "var(--accent)" }} />
                    <span className="text-[13px] font-semibold">
                      {isEn ? "Human Review Draft" : "待人工核对结构化草案"}
                    </span>
                    <Badge
                      tone={
                        activeDraft.status === "SUBMITTED"
                          ? "green"
                          : activeDraft.status === "REJECTED"
                            ? "red"
                            : "amber"
                      }
                      data-testid="vision-draft-status-badge"
                    >
                      {activeDraft.status}
                    </Badge>
                    <Badge tone="blue" mono>
                      {activeDraft.providerMode} · {activeDraft.targetActionType}
                    </Badge>
                  </div>
                  <span className="font-mono text-[11px]" style={{ color: "var(--text-faint)" }}>
                    {activeDraft.id}
                  </span>
                </div>

                {(activeDraft.warnings || []).length > 0 && (
                  <Callout tone="warning">
                    <ul className="m-0 pl-4 text-[11.5px] flex flex-col gap-0.5">
                      {activeDraft.warnings.map((w, i) => (
                        <li key={i}>{w}</li>
                      ))}
                    </ul>
                  </Callout>
                )}

                <div className="flex flex-col gap-2.5">
                  {orderedFieldNames.map((field) => {
                    const param = activeActionSpec?.parameters?.[field];
                    const cit = citationByField[field];
                    const rawVal = editableFields[field];
                    const strVal =
                      rawVal === undefined || rawVal === null
                        ? ""
                        : Array.isArray(rawVal)
                          ? rawVal.join(", ")
                          : String(rawVal);
                    const confPct = cit ? Math.round(cit.confidence * 100) : null;
                    const confTone = confPct === null ? "neutral" : confPct >= 85 ? "green" : confPct >= 65 ? "amber" : "red";

                    return (
                      <div
                        key={field}
                        className="rounded-[8px] border p-2.5 flex flex-col gap-1.5"
                        style={{ borderColor: "var(--border-subtle)", background: "var(--bg-surface-muted)" }}
                      >
                        <div className="flex items-center justify-between gap-2 flex-wrap">
                          <div className="flex items-center gap-1.5">
                            <span className="text-[12px] font-semibold">
                              {param?.displayName || field}
                            </span>
                            <span className="font-mono text-[11px]" style={{ color: "var(--text-faint)" }}>
                              {field}
                            </span>
                            {param?.required && <Badge tone="red">{isEn ? "Required" : "必填"}</Badge>}
                          </div>
                          {cit && (
                            <div className="flex items-center gap-1.5 flex-wrap">
                              <button
                                type="button"
                                data-testid={`vision-citation-jump-${field}`}
                                onClick={() => {
                                  const resolvedBboxes =
                                    cit.bboxes && cit.bboxes.length > 0
                                      ? cit.bboxes
                                      : activeDraft?.citationBboxes?.[field];
                                  setActiveCitation({
                                    label: param?.displayName || field,
                                    page: resolvedBboxes?.[0]?.page || cit.pageNumber || 1,
                                    quote: cit.quote,
                                    bboxes: resolvedBboxes,
                                  });
                                  setPreviewTab("source");
                                }}
                                className="inline-flex items-center gap-1 cursor-pointer bg-transparent border-0 p-0"
                                title={isEn ? "Click to highlight in PDF preview" : "点击跳转到 PDF 原件对应坐标高亮"}
                              >
                                <Badge tone="blue">
                                  {cit.pageNumber ? `P.${cit.pageNumber} · ` : ""}
                                  {cit.sourceLocator}
                                </Badge>
                              </button>
                              <Badge tone={confTone} mono>
                                {confPct}%
                              </Badge>
                            </div>
                          )}
                        </div>

                        {param?.constraints?.enum && param.constraints.enum.length > 0 ? (
                          <Select
                            className="w-full"
                            disabled={isReadOnlyDraft}
                            value={strVal}
                            onChange={(e) =>
                              setEditableFields((prev) => ({
                                ...prev,
                                [field]: coerceInputVal(param, e.target.value),
                              }))
                            }
                            data-testid={`vision-field-${field}`}
                          >
                            <option value="">--</option>
                            {param.constraints.enum.map((ev) => (
                              <option key={ev} value={ev}>
                                {ev}
                              </option>
                            ))}
                          </Select>
                        ) : (
                          <Input
                            className="w-full"
                            disabled={isReadOnlyDraft}
                            type={
                              param?.type?.base === "integer" ||
                              param?.type?.base === "long" ||
                              param?.type?.base === "double" ||
                              param?.type?.base === "decimal"
                                ? "number"
                                : "text"
                            }
                            value={strVal}
                            onChange={(e) =>
                              setEditableFields((prev) => ({
                                ...prev,
                                [field]: coerceInputVal(param, e.target.value),
                              }))
                            }
                            data-testid={`vision-field-${field}`}
                          />
                        )}

                        {cit?.quote && (
                          <div className="text-[11px] leading-snug truncate" style={{ color: "var(--text-muted)" }} title={cit.quote}>
                            <Eye size={11} className="inline mr-1 align-middle" />
                            {cit.quote}
                          </div>
                        )}
                      </div>
                    );
                  })}
                </div>

                {isSubgraphDraft && (
                  <div
                    className="rounded-[8px] border p-2.5 flex flex-col gap-2"
                    style={{ borderColor: "var(--border-subtle)", background: "var(--bg-surface-muted)" }}
                    data-testid="vision-subgraph-children-table"
                  >
                    <div className="flex items-center justify-between gap-2 flex-wrap">
                      <div className="flex items-center gap-1.5">
                        <span className="text-[12px] font-semibold">{t("aipSubgraphMatrix.childRowsTitle")}</span>
                        <Badge tone="blue" mono>{editableChildren.length}</Badge>
                      </div>
                      {!isReadOnlyDraft && (
                        <Button
                          size="xs"
                          icon={<Plus size={11} />}
                          onClick={() => {
                            const template = editableChildren[0];
                            const nextIdx = editableChildren.length;
                            const nextAction = template?.targetActionType || childSpecs[0]?.targetActionType || targetActionType;
                            setEditableChildren((prev) => [
                              ...prev,
                              {
                                stepId: `row_${nextIdx + 1}`,
                                rowIndex: nextIdx,
                                relationName: template?.relationName || "items",
                                targetActionType: nextAction,
                                targetObjectType: template?.targetObjectType,
                                fields: template ? Object.fromEntries(Object.keys(template.fields).map((k) => [k, String(template.fields[k] ?? "").includes("$batch.") ? template.fields[k] : ""])) : {},
                                minConfidence: 1.0,
                              },
                            ]);
                          }}
                        >
                          {t("aipSubgraphMatrix.addChildRow")}
                        </Button>
                      )}
                    </div>
                    <div className="flex flex-col gap-2">
                      {editableChildren.map((child, rowIdx) => {
                        const isSelected = selectedChildStepId === child.stepId;
                        const rowBboxes =
                          child.rowBboxes && child.rowBboxes.length > 0
                            ? child.rowBboxes
                            : activeDraft?.childCitationBboxes?.find((e) => e.stepId === child.stepId)?.rowBboxes;
                        return (
                          <div
                            key={child.stepId || rowIdx}
                            data-testid={`vision-child-row-${rowIdx}`}
                            onClick={() => {
                              setSelectedChildStepId(child.stepId);
                              if (rowBboxes && rowBboxes.length > 0) {
                                setActiveCitation({
                                  label: `${child.targetActionType} #${rowIdx + 1}`,
                                  page: rowBboxes[0].page || 1,
                                  bboxes: rowBboxes,
                                });
                                setPreviewTab("source");
                              }
                            }}
                            className="rounded-[8px] border p-2 flex flex-col gap-1.5 cursor-pointer"
                            style={{
                              borderColor: isSelected ? "var(--accent)" : "var(--border-subtle)",
                              background: "var(--bg-surface)",
                            }}
                          >
                            <div className="flex items-center justify-between gap-2 flex-wrap">
                              <div className="flex items-center gap-1.5">
                                <Badge tone="blue" mono>{child.stepId}</Badge>
                                <span className="font-mono text-[11px]" style={{ color: "var(--text-muted)" }}>
                                  {child.targetActionType}
                                </span>
                                <Badge tone={child.minConfidence >= 0.85 ? "green" : "amber"} mono>
                                  {Math.round((child.minConfidence || 0) * 100)}%
                                </Badge>
                              </div>
                              <div className="flex items-center gap-1.5">
                                {rowBboxes && rowBboxes.length > 0 && (
                                  <Badge tone="ai" data-testid={`vision-child-bbox-badge-${rowIdx}`}>
                                    P.{rowBboxes[0].page} · {t("aipSubgraphMatrix.highlightBbox")}
                                  </Badge>
                                )}
                                {!isReadOnlyDraft && (
                                  <Button
                                    size="xs"
                                    variant="danger"
                                    onClick={(e) => {
                                      e.stopPropagation();
                                      setEditableChildren((prev) => prev.filter((_, i) => i !== rowIdx));
                                    }}
                                  >
                                    {t("aipSubgraphMatrix.removeChildRow")}
                                  </Button>
                                )}
                              </div>
                            </div>
                            <div className="grid grid-cols-2 sm:grid-cols-3 gap-1.5">
                              {Object.entries(child.fields || {}).map(([fk, fv]) => (
                                <div key={fk} onClick={(e) => e.stopPropagation()}>
                                  <span className="block font-mono text-[10.5px]" style={{ color: "var(--text-muted)" }}>
                                    {fk}
                                  </span>
                                  <Input
                                    className="w-full h-7 text-[11.5px]"
                                    disabled={isReadOnlyDraft}
                                    value={fv == null ? "" : String(fv)}
                                    onChange={(e) => {
                                      const val = e.target.value;
                                      setEditableChildren((prev) =>
                                        prev.map((item, i) =>
                                          i === rowIdx ? { ...item, fields: { ...item.fields, [fk]: val } } : item,
                                        ),
                                      );
                                    }}
                                  />
                                </div>
                              ))}
                            </div>
                          </div>
                        );
                      })}
                    </div>
                  </div>
                )}

                <div>
                  <FieldLabel>{isEn ? "Reviewer Notes" : "核对审批备注"}</FieldLabel>
                  <Textarea
                    rows={2}
                    className="w-full"
                    disabled={isReadOnlyDraft}
                    value={reviewNotes}
                    onChange={(e) => setReviewNotes(e.target.value)}
                    placeholder={isEn ? "Optional verification notes recorded in audit history..." : "可选：记录人工核对说明，将随草案归档留痕..."}
                  />
                </div>

                {!isReadOnlyDraft && (
                  <div className="flex items-center justify-between gap-2 flex-wrap pt-1 border-t" style={{ borderColor: "var(--border-subtle)" }}>
                    <div className="flex items-center gap-2">
                      <Button
                        size="sm"
                        icon={<Save size={13} />}
                        loading={saving}
                        onClick={() => void handleSaveDraft("PENDING_REVIEW")}
                        data-testid="vision-save-draft-btn"
                      >
                        {isEn ? "Save Edits" : "保存核对修改"}
                      </Button>
                      <Button
                        size="sm"
                        variant="danger"
                        icon={<XCircle size={13} />}
                        disabled={saving || committing}
                        onClick={() => void handleSaveDraft("REJECTED")}
                      >
                        {isEn ? "Reject" : "拒绝草案"}
                      </Button>
                    </div>
                    <div className="flex items-center gap-2 flex-wrap">
                      <Button
                        size="sm"
                        icon={<GitBranch size={13} />}
                        loading={stagingScenario}
                        disabled={committing || saving}
                        onClick={() => void handleCommitDraft(true)}
                        data-testid="vision-stage-scenario-btn"
                      >
                        {t("aipSubgraphMatrix.stageInScenario")}
                      </Button>
                      <Button
                        size="sm"
                        variant="primary"
                        icon={<Send size={13} />}
                        loading={committing}
                        disabled={stagingScenario}
                        onClick={() => void handleCommitDraft(false)}
                        data-testid="vision-commit-action-btn"
                      >
                        {session.scenarioId.trim()
                          ? t("aipSubgraphMatrix.stageInActiveScenario")
                          : isSubgraphDraft
                            ? t("aipSubgraphMatrix.commitSubgraphAtomic")
                            : isEn
                              ? "Commit via Action Service"
                              : "通过标准 Action 校验提交入库"}
                      </Button>
                    </div>
                  </div>
                )}
              </div>
            ) : (
              <div
                className="rounded-[10px] border border-dashed p-8 text-center text-[12.5px]"
                style={{ borderColor: "var(--border-subtle)", color: "var(--text-muted)" }}
              >
                {isEn
                  ? "Choose a target ActionType above and click 'Run Vision Extract' to generate a structured review draft with field-level citations."
                  : "请在上方选择目标入库 ActionType，点击「运行 AI 视觉抽取」生成带页码引用与置信度的待核对结构化草案。"}
              </div>
            )}

            {/* Existing Drafts History Switcher */}
            {drafts.length > 0 && (
              <div className="flex flex-col gap-1.5">
                <div className="text-[11.5px] font-semibold" style={{ color: "var(--text-muted)" }}>
                  {isEn ? `Extraction Draft History (${drafts.length})` : `该文档历史抽取草案 (${drafts.length})`}
                </div>
                <div className="flex flex-wrap gap-1.5">
                  {drafts.map((d) => {
                    const selected = activeDraft?.id === d.id;
                    return (
                      <button
                        key={d.id}
                        type="button"
                        onClick={() => selectDraft(d)}
                        className="px-2.5 py-1 rounded-[7px] border text-[11.5px] cursor-pointer inline-flex items-center gap-1.5"
                        style={{
                          background: selected ? "var(--accent-soft)" : "var(--bg-surface)",
                          borderColor: selected ? "var(--accent)" : "var(--border-subtle)",
                          color: "var(--text-primary)",
                        }}
                      >
                        {d.status === "SUBMITTED" && <CheckCircle2 size={11} className="text-emerald-600" />}
                        <span className="font-mono">{d.targetActionType}</span>
                        <Badge tone={d.status === "SUBMITTED" ? "green" : d.status === "REJECTED" ? "red" : "amber"}>
                          {d.status}
                        </Badge>
                      </button>
                    );
                  })}
                </div>
              </div>
            )}
          </div>
        </div>
      )}
    </Modal>
  );
}
