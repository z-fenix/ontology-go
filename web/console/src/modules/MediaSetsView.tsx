import {
  BookOpen,
  Clock,
  FileAudio,
  FileCheck2,
  FileImage,
  FileSpreadsheet,
  FileText,
  FolderPlus,
  GitCompare,
  Layers,
  Link2,
  Paperclip,
  Play,
  Plus,
  Presentation,
  RefreshCw,
  Search,
  Settings2,
  ShieldCheck,
  Sparkles,
  Trash2,
  Upload,
  Workflow,
} from "lucide-react";
import { useCallback, useEffect, useMemo, useRef, useState } from "react";
import { useTranslation } from "react-i18next";
import {
  createMediaEvalCase,
  createMediaEvalSuite,
  createMediaPipeline,
  createMediaSet,
  deleteMediaDocument,
  deleteMediaEvalCase,
  deleteMediaEvalSuite,
  deleteMediaPipeline,
  deleteMediaSet,
  fetchMediaDocumentContent,
  ingestMediaText,
  listMediaChunks,
  listMediaDocuments,
  listMediaDrafts,
  listMediaEvalCases,
  listMediaEvalRuns,
  listMediaEvalSuites,
  listMediaPipelines,
  listMediaS3WatchCursors,
  listMediaSets,
  runMediaEvalSuite,
  runMediaPipeline,
  searchMediaSets,
  syncMediaS3Watch,
  updateMediaSetPolicy,
  uploadMediaFile,
  type SessionConfig,
} from "../api";
import { MediaDocumentDiffPanel } from "../components/MediaDocumentDiffPanel";
import { MediaVisionExtractionDrawer } from "../components/MediaVisionExtractionDrawer";
import { PdfCitationViewer } from "../components/PdfCitationViewer";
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
  Spinner,
  Switch,
  Textarea,
  useToast,
} from "../design-system";
import { getCurrentLocale } from "../i18n";
import { resolveLabel, translateApiError } from "../i18n/ontology";
import type {
  CompiledOntology,
  MediaChunk,
  MediaChunkHit,
  MediaCustomRedactor,
  MediaDocument,
  MediaExtractionDraft,
  MediaExtractionEvalCase,
  MediaExtractionEvalRun,
  MediaExtractionEvalSuite,
  MediaExtractionPipeline,
  MediaS3WatchCursor,
  MediaSet,
} from "../types";

export interface MediaSetsViewProps {
  ontology: CompiledOntology;
  session: SessionConfig;
}

const AUDIO_EXTS = new Set([".mp3", ".wav", ".m4a", ".ogg"]);
const IMAGE_EXTS = new Set([".png", ".jpg", ".jpeg", ".webp"]);
const AUDIO_TIMESTAMP_LOCATOR_RE = /^\[\d{2}:\d{2}(?::\d{2})?\s*-\s*\d{2}:\d{2}(?::\d{2})?\]/;

function formatDurationLabel(sec: number): string {
  if (!Number.isFinite(sec) || sec <= 0) return "00:00";
  const total = Math.round(sec);
  const h = Math.floor(total / 3600);
  const m = Math.floor((total % 3600) / 60);
  const s = total % 60;
  const pad = (n: number) => String(n).padStart(2, "0");
  return h > 0 ? `${pad(h)}:${pad(m)}:${pad(s)}` : `${pad(m)}:${pad(s)}`;
}

export function MediaSetsView({ ontology, session }: MediaSetsViewProps) {
  const { t } = useTranslation();
  const locale = getCurrentLocale();
  const isEn = locale === "en-US";
  const { toast } = useToast();

  const [mediaSets, setMediaSets] = useState<MediaSet[]>([]);
  const [selectedSetId, setSelectedSetId] = useState<string>("");
  const [documents, setDocuments] = useState<MediaDocument[]>([]);
  const [selectedDoc, setSelectedDoc] = useState<MediaDocument | null>(null);
  const [chunks, setChunks] = useState<MediaChunk[]>([]);
  const [loadingSets, setLoadingSets] = useState(false);
  const [loadingDocs, setLoadingDocs] = useState(false);
  const [loadingChunks, setLoadingChunks] = useState(false);

  // Create Media Set modal
  const [createOpen, setCreateOpen] = useState(false);
  const [newSetForm, setNewSetForm] = useState({ apiName: "", displayName: "", description: "", markings: "" });
  const [creating, setCreating] = useState(false);

  // S3 Watch & Deterministic PII Redaction Policy modal
  const [policyOpen, setPolicyOpen] = useState(false);
  const [policySaving, setPolicySaving] = useState(false);
  const [policyErr, setPolicyErr] = useState("");
  const [s3Syncing, setS3Syncing] = useState(false);
  const [s3Cursors, setS3Cursors] = useState<MediaS3WatchCursor[]>([]);
  const [policyForm, setPolicyForm] = useState({
    s3Enabled: false,
    s3Connector: "",
    s3Endpoint: "",
    s3Bucket: "",
    s3Prefix: "",
    s3AccessKeySecretRef: "",
    s3SecretKeySecretRef: "",
    s3PollIntervalSeconds: 60,
    detectors: [] as string[],
    customRegexText: "",
  });

  // Ingest Document modal (file upload or quick text/Markdown paste)
  const [ingestOpen, setIngestOpen] = useState(false);
  const [ingestTab, setIngestTab] = useState<"file" | "text">("file");
  const [uploadFile, setUploadFile] = useState<File | null>(null);
  const [pasteFilename, setPasteFilename] = useState("maintenance-sop.md");
  const [pasteText, setPasteText] = useState("");
  const [logicalDocKey, setLogicalDocKey] = useState("");
  const [changeSummary, setChangeSummary] = useState("");
  const [bindObjectType, setBindObjectType] = useState("");
  const [bindObjectPk, setBindObjectPk] = useState("");
  const [docMarkings, setDocMarkings] = useState("");
  const [ingestEmbeddingMode, setIngestEmbeddingMode] = useState<"live" | "deterministic">("live");
  const [ingesting, setIngesting] = useState(false);
  const [ingestErr, setIngestErr] = useState("");
  const fileInputRef = useRef<HTMLInputElement>(null);

  // Vision Structured Extraction Drawer & Document Version Diff Modal
  const [visionDoc, setVisionDoc] = useState<MediaDocument | null>(null);
  const [diffDoc, setDiffDoc] = useState<MediaDocument | null>(null);
  const [drafts, setDrafts] = useState<MediaExtractionDraft[]>([]);

  // Automated Document-to-Object Extraction Pipelines
  const [pipelines, setPipelines] = useState<MediaExtractionPipeline[]>([]);
  const [pipeModalOpen, setPipeModalOpen] = useState(false);
  const [pipeBusy, setPipeBusy] = useState(false);
  const [runningPipeId, setRunningPipeId] = useState<string>("");
  const [pipeErr, setPipeErr] = useState("");
  const actionList = useMemo(() => Object.values(ontology.actionTypes || {}).sort((a, b) => a.apiName.localeCompare(b.apiName)), [ontology.actionTypes]);
  const [pipeForm, setPipeForm] = useState({
    name: "",
    targetActionType: "",
    extractionMode: "SINGLE" as "SINGLE" | "SUBGRAPH",
    childActionType: "",
    childParentParam: "",
    attachmentParam: "",
    providerMode: "live" as "live" | "replay",
    autoCommitEnabled: true,
    autoCommitThreshold: 0.9,
    minEvalF1: 0,
    evalSuiteId: "",
    triggerOnIngest: true,
    reviewers: "",
    instructions: "",
  });

  // Golden Extraction Evals (MediaEval)
  const [evalSuites, setEvalSuites] = useState<MediaExtractionEvalSuite[]>([]);
  const [selectedEvalSuiteId, setSelectedEvalSuiteId] = useState<string>("");
  const [evalCases, setEvalCases] = useState<MediaExtractionEvalCase[]>([]);
  const [evalRuns, setEvalRuns] = useState<MediaExtractionEvalRun[]>([]);
  const [evalBusy, setEvalBusy] = useState(false);
  const [evalErr, setEvalErr] = useState("");
  const [newSuiteName, setNewSuiteName] = useState("");
  const [newSuiteMode, setNewSuiteMode] = useState<"SINGLE" | "SUBGRAPH">("SINGLE");
  const [newSuiteAction, setNewSuiteAction] = useState("");
  const [newSuiteTolerance, setNewSuiteTolerance] = useState("0.01");
  const [newSuiteMatchKeys, setNewSuiteMatchKeys] = useState("");
  const [newCaseName, setNewCaseName] = useState("");
  const [newCaseDocId, setNewCaseDocId] = useState("");
  const [newCaseFieldsJson, setNewCaseFieldsJson] = useState("{}");
  const [newCaseChildrenJson, setNewCaseChildrenJson] = useState("");
  const [newCaseFixtureJson, setNewCaseFixtureJson] = useState("");
  const [evalModelsCsv, setEvalModelsCsv] = useState("gpt-4o-mini,claude-sonnet-4");
  const [evalVariantsCsv, setEvalVariantsCsv] = useState("baseline,strict");
  const [evalProviderMode, setEvalProviderMode] = useState<"replay" | "live">("replay");

  // PgVector RAG Search Playground
  const [ragQuery, setRagQuery] = useState("");
  const [ragMode, setRagMode] = useState<"hybrid" | "semantic" | "keyword">("hybrid");
  const [ragEmbMode, setRagEmbMode] = useState<"live" | "deterministic">("live");
  const [ragScopeAll, setRagScopeAll] = useState(true);
  const [ragLoading, setRagLoading] = useState(false);
  const [ragErr, setRagErr] = useState("");
  const [ragHits, setRagHits] = useState<MediaChunkHit[]>([]);
  const [ragMeta, setRagMeta] = useState<{ mode: string; embeddingMode?: string } | null>(null);
  const [citationPreview, setCitationPreview] = useState<{
    hit: MediaChunkHit;
    blobUrl?: string;
    contentType?: string;
    text?: string;
    loading: boolean;
  } | null>(null);

  const openHitCitation = async (hit: MediaChunkHit) => {
    setCitationPreview({ hit, loading: true });
    try {
      const res = await fetchMediaDocumentContent(session, hit.mediaSetId, hit.documentId);
      setCitationPreview({
        hit,
        blobUrl: res.blobUrl,
        contentType: res.contentType,
        text: res.text,
        loading: false,
      });
    } catch {
      setCitationPreview({ hit, loading: false });
    }
  };

  const closeCitationPreview = () => {
    if (citationPreview?.blobUrl) URL.revokeObjectURL(citationPreview.blobUrl);
    setCitationPreview(null);
  };

  const objectTypeNames = useMemo(
    () => Object.keys(ontology.objectTypes || {}).filter((k) => !ontology.objectTypes[k]?.virtual).sort(),
    [ontology.objectTypes],
  );

  const loadSets = useCallback(async () => {
    setLoadingSets(true);
    try {
      const list = await listMediaSets(session);
      setMediaSets(list);
      setSelectedSetId((prev) => {
        if (prev && list.some((s) => s.id === prev)) return prev;
        return list[0]?.id || "";
      });
    } catch (e) {
      toast(isEn ? "Failed to load Media Sets" : "加载文档集失败", { tone: "danger", detail: (e as Error).message });
    } finally {
      setLoadingSets(false);
    }
  }, [session, isEn, toast]);

  useEffect(() => {
    void loadSets();
  }, [loadSets]);

  const loadDocs = useCallback(async () => {
    if (!selectedSetId) {
      setDocuments([]);
      setSelectedDoc(null);
      setChunks([]);
      setDrafts([]);
      setPipelines([]);
      setEvalSuites([]);
      setEvalCases([]);
      setEvalRuns([]);
      return;
    }
    setLoadingDocs(true);
    try {
      const [list, draftList, pipeList, suiteList, runList] = await Promise.all([
        listMediaDocuments(session, selectedSetId),
        listMediaDrafts(session, { mediaSetId: selectedSetId, limit: 30 }).catch(() => [] as MediaExtractionDraft[]),
        listMediaPipelines(session, selectedSetId).catch(() => [] as MediaExtractionPipeline[]),
        listMediaEvalSuites(session, selectedSetId).catch(() => [] as MediaExtractionEvalSuite[]),
        listMediaEvalRuns(session, selectedSetId, { limit: 20 }).catch(() => [] as MediaExtractionEvalRun[]),
      ]);
      setDocuments(list);
      setDrafts(draftList);
      setPipelines(pipeList);
      setEvalSuites(suiteList);
      setEvalRuns(runList);
      setSelectedEvalSuiteId((prev) => (prev && suiteList.some((s) => s.id === prev) ? prev : suiteList[0]?.id || ""));
      setNewCaseDocId((prev) => (prev && list.some((d) => d.id === prev) ? prev : list[0]?.id || ""));
      setSelectedDoc((prev) => (prev && list.some((d) => d.id === prev.id) ? list.find((d) => d.id === prev.id) || null : null));
    } catch (e) {
      toast(isEn ? "Failed to load documents" : "加载文档列表失败", { tone: "danger", detail: (e as Error).message });
    } finally {
      setLoadingDocs(false);
    }
  }, [session, selectedSetId, isEn, toast]);

  const handleCreatePipeline = async () => {
    if (!selectedSetId || !pipeForm.name.trim() || !pipeForm.targetActionType) return;
    setPipeBusy(true);
    setPipeErr("");
    try {
      const tokens = pipeForm.reviewers
        .split(",")
        .map((s) => s.trim())
        .filter(Boolean);
      const reviewerGroups: string[] = [];
      const reviewerUsers: string[] = [];
      for (const tok of tokens) {
        if (tok.toLowerCase().startsWith("group:")) {
          const grp = tok.slice(6).trim();
          if (grp) reviewerGroups.push(grp);
        } else {
          reviewerUsers.push(tok);
        }
      }
      await createMediaPipeline(session, selectedSetId, {
        name: pipeForm.name.trim(),
        targetActionType: pipeForm.targetActionType,
        extractionMode: pipeForm.extractionMode,
        subgraphBlueprint:
          pipeForm.extractionMode === "SUBGRAPH" && pipeForm.childActionType
            ? {
                rootStepId: "root",
                childExtractions: [
                  {
                    stepPrefix: "line",
                    targetActionType: pipeForm.childActionType,
                    parentBindings: pipeForm.childParentParam
                      ? { [pipeForm.childParentParam]: "{{$batch.root}}" }
                      : undefined,
                  },
                ],
              }
            : undefined,
        attachmentParam: pipeForm.attachmentParam || undefined,
        providerMode: pipeForm.providerMode,
        autoCommitEnabled: pipeForm.autoCommitEnabled,
        autoCommitThreshold: pipeForm.autoCommitThreshold,
        minEvalF1: pipeForm.minEvalF1 > 0 ? pipeForm.minEvalF1 : undefined,
        evalSuiteId: pipeForm.evalSuiteId || undefined,
        triggerOnIngest: pipeForm.triggerOnIngest,
        reviewerGroups,
        reviewerUsers,
        instructions: pipeForm.instructions.trim() || undefined,
      });
      setPipeModalOpen(false);
      setPipeForm((prev) => ({ ...prev, name: "", instructions: "", reviewers: "", minEvalF1: 0, evalSuiteId: "" }));
      toast(t("extractionPipelines.createdToast"), { tone: "success" });
      await loadDocs();
    } catch (e) {
      setPipeErr(translateApiError(e, t));
    } finally {
      setPipeBusy(false);
    }
  };

  const handleRunPipeline = async (pipe: MediaExtractionPipeline) => {
    const targetDoc = selectedDoc || documents[0];
    if (!selectedSetId || !targetDoc) {
      toast(t("extractionPipelines.selectDocHint"), { tone: "warning" });
      return;
    }
    setRunningPipeId(pipe.id);
    try {
      const res = await runMediaPipeline(session, selectedSetId, pipe.id, { documentId: targetDoc.id });
      if (res.evalGateBlocked) {
        toast(
          t("mediaEvals.gateBlockedToast", {
            latest: (res.latestEvalF1 ?? 0).toFixed(3),
            required: (res.minEvalF1 ?? pipe.minEvalF1 ?? 0).toFixed(3),
          }),
          { tone: "warning" },
        );
      } else if (res.outcome === "AUTO_COMMITTED") {
        toast(t("extractionPipelines.runAutoCommittedToast"), { tone: "success" });
      } else {
        toast(t("extractionPipelines.runPendingToast", { count: res.notifiedCount ?? 0 }), { tone: "info" });
      }
      await loadDocs();
    } catch (e) {
      toast(translateApiError(e, t), { tone: "danger" });
    } finally {
      setRunningPipeId("");
    }
  };

  const loadEvalCasesForSuite = useCallback(async () => {
    if (!selectedSetId || !selectedEvalSuiteId) {
      setEvalCases([]);
      return;
    }
    try {
      const cases = await listMediaEvalCases(session, selectedSetId, selectedEvalSuiteId);
      setEvalCases(cases);
    } catch {
      setEvalCases([]);
    }
  }, [session, selectedSetId, selectedEvalSuiteId]);

  useEffect(() => {
    void loadEvalCasesForSuite();
  }, [loadEvalCasesForSuite]);

  const handleCreateEvalSuite = async () => {
    const targetAct = newSuiteAction || actionList[0]?.apiName || "";
    if (!selectedSetId || !newSuiteName.trim() || !targetAct) return;
    setEvalBusy(true);
    setEvalErr("");
    try {
      const keys = newSuiteMatchKeys
        .split(",")
        .map((k) => k.trim())
        .filter(Boolean);
      const created = await createMediaEvalSuite(session, selectedSetId, {
        name: newSuiteName.trim(),
        extractionMode: newSuiteMode,
        targetActionType: targetAct,
        numericTolerance: Number.parseFloat(newSuiteTolerance) || 0,
        childMatchKeys: keys.length > 0 ? { [targetAct]: keys } : undefined,
      });
      setEvalSuites((prev) => [created, ...prev]);
      setSelectedEvalSuiteId(created.id);
      setNewSuiteName("");
      setNewSuiteMatchKeys("");
      toast(t("mediaEvals.suiteCreatedToast"), { tone: "success" });
    } catch (e) {
      setEvalErr(translateApiError(e, t));
    } finally {
      setEvalBusy(false);
    }
  };

  const handleDeleteEvalSuite = async (suiteId: string) => {
    if (!selectedSetId) return;
    setEvalBusy(true);
    try {
      await deleteMediaEvalSuite(session, selectedSetId, suiteId);
      setEvalSuites((prev) => prev.filter((s) => s.id !== suiteId));
      if (selectedEvalSuiteId === suiteId) setSelectedEvalSuiteId("");
      toast(t("mediaEvals.suiteDeletedToast"), { tone: "info" });
    } catch (e) {
      setEvalErr(translateApiError(e, t));
    } finally {
      setEvalBusy(false);
    }
  };

  const handleAddEvalCase = async () => {
    if (!selectedSetId || !selectedEvalSuiteId || !newCaseName.trim() || !newCaseDocId) return;
    setEvalBusy(true);
    setEvalErr("");
    try {
      const expectedFields = JSON.parse(newCaseFieldsJson.trim() || "{}") as Record<string, unknown>;
      const expectedChildren = newCaseChildrenJson.trim()
        ? (JSON.parse(newCaseChildrenJson.trim()) as Array<{ targetActionType?: string; fields: Record<string, unknown> }>)
        : undefined;
      const replayFixture = newCaseFixtureJson.trim()
        ? (JSON.parse(newCaseFixtureJson.trim()) as Record<string, unknown>)
        : undefined;
      const added = await createMediaEvalCase(session, selectedSetId, selectedEvalSuiteId, {
        documentId: newCaseDocId,
        name: newCaseName.trim(),
        expectedFields,
        expectedChildren,
        replayFixture,
      });
      setEvalCases((prev) => [...prev, added]);
      setNewCaseName("");
      toast(t("mediaEvals.caseAddedToast"), { tone: "success" });
    } catch (e) {
      setEvalErr(e instanceof Error ? e.message : String(e));
    } finally {
      setEvalBusy(false);
    }
  };

  const handleDeleteEvalCase = async (caseId: string) => {
    if (!selectedSetId || !selectedEvalSuiteId) return;
    try {
      await deleteMediaEvalCase(session, selectedSetId, selectedEvalSuiteId, caseId);
      setEvalCases((prev) => prev.filter((c) => c.id !== caseId));
    } catch (e) {
      setEvalErr(translateApiError(e, t));
    }
  };

  const handleRunMediaEval = async () => {
    if (!selectedSetId || !selectedEvalSuiteId) return;
    setEvalBusy(true);
    setEvalErr("");
    try {
      const models = evalModelsCsv
        .split(",")
        .map((m) => m.trim())
        .filter(Boolean);
      const variants = evalVariantsCsv
        .split(",")
        .map((v) => v.trim())
        .filter(Boolean)
        .map((name) => ({ name }));
      const run = await runMediaEvalSuite(session, selectedSetId, selectedEvalSuiteId, {
        providerMode: evalProviderMode,
        models: models.length > 0 ? models : ["default"],
        promptVariants: variants.length > 0 ? variants : [{ name: "baseline" }],
      });
      setEvalRuns((prev) => [run, ...prev]);
      toast(
        t("mediaEvals.runCompletedToast", {
          f1: run.overallF1.toFixed(3),
          model: run.bestModel || "-",
          variant: run.bestPromptVariant || "-",
        }),
        { tone: "success" },
      );
    } catch (e) {
      setEvalErr(translateApiError(e, t));
    } finally {
      setEvalBusy(false);
    }
  };

  const handleDeletePipeline = async (pipe: MediaExtractionPipeline) => {
    if (!selectedSetId) return;
    try {
      await deleteMediaPipeline(session, selectedSetId, pipe.id);
      toast(t("extractionPipelines.deletedToast"), { tone: "success" });
      await loadDocs();
    } catch (e) {
      toast(translateApiError(e, t), { tone: "danger" });
    }
  };

  useEffect(() => {
    void loadDocs();
  }, [loadDocs]);

  const openDocChunks = async (doc: MediaDocument) => {
    setSelectedDoc(doc);
    setLoadingChunks(true);
    try {
      const list = await listMediaChunks(session, doc.mediaSetId, doc.id);
      setChunks(list);
    } catch (e) {
      toast(isEn ? "Failed to load chunks" : "读取文档分块失败", { tone: "danger", detail: (e as Error).message });
      setChunks([]);
    } finally {
      setLoadingChunks(false);
    }
  };

  const handleCreateMediaSet = async () => {
    if (!newSetForm.apiName.trim()) return;
    setCreating(true);
    try {
      const markings = newSetForm.markings
        .split(",")
        .map((s) => s.trim())
        .filter(Boolean);
      const created = await createMediaSet(session, {
        apiName: newSetForm.apiName.trim(),
        displayName: newSetForm.displayName.trim() || newSetForm.apiName.trim(),
        description: newSetForm.description.trim(),
        markings,
      });
      setCreateOpen(false);
      setNewSetForm({ apiName: "", displayName: "", description: "", markings: "" });
      setSelectedSetId(created.id);
      toast(isEn ? `Created Media Set ${created.apiName}` : `已创建文档集 ${created.apiName}`, { tone: "success" });
      await loadSets();
    } catch (e) {
      toast(isEn ? "Create failed" : "创建文档集失败", { tone: "danger", detail: (e as Error).message });
    } finally {
      setCreating(false);
    }
  };

  const handleDeleteMediaSet = async (ms: MediaSet) => {
    try {
      await deleteMediaSet(session, ms.id);
      toast(isEn ? `Deleted ${ms.apiName}` : `已删除文档集 ${ms.apiName}`, { tone: "success" });
      await loadSets();
    } catch (e) {
      toast(isEn ? "Delete failed" : "删除失败", { tone: "danger", detail: (e as Error).message });
    }
  };

  const handleIngest = async () => {
    if (!selectedSetId) return;
    setIngesting(true);
    setIngestErr("");
    try {
      const markings = docMarkings
        .split(",")
        .map((s) => s.trim())
        .filter(Boolean);
      let doc: MediaDocument;
      if (ingestTab === "file") {
        if (!uploadFile) {
          setIngestErr(t("mediaMultimodal.missingFileError"));
          setIngesting(false);
          return;
        }
        doc = await uploadMediaFile(session, selectedSetId, uploadFile, {
          logicalDocKey: logicalDocKey.trim() || undefined,
          changeSummary: changeSummary.trim() || undefined,
          objectType: bindObjectType || undefined,
          objectPk: bindObjectPk.trim() || undefined,
          markings,
          embeddingMode: ingestEmbeddingMode,
        });
      } else {
        if (!pasteFilename.trim() || !pasteText.trim()) {
          setIngestErr(isEn ? "Filename and text content are required" : "请填写文件名与文档正文");
          setIngesting(false);
          return;
        }
        doc = await ingestMediaText(session, selectedSetId, {
          filename: pasteFilename.trim(),
          logicalDocKey: logicalDocKey.trim() || undefined,
          changeSummary: changeSummary.trim() || undefined,
          textContent: pasteText,
          objectType: bindObjectType || undefined,
          objectPk: bindObjectPk.trim() || undefined,
          markings,
          embeddingMode: ingestEmbeddingMode,
        });
      }
      setIngestOpen(false);
      setUploadFile(null);
      setPasteText("");
      setLogicalDocKey("");
      setChangeSummary("");
      toast(
        isEn
          ? `Indexed ${doc.filename} v${doc.versionNum || 1} (${doc.chunkCount} chunks)`
          : `已解析入库 ${doc.filename} v${doc.versionNum || 1}（共 ${doc.chunkCount} 个向量分块）`,
        { tone: "success" },
      );
      await Promise.all([loadSets(), loadDocs()]);
      void openDocChunks(doc);
    } catch (e) {
      setIngestErr(translateApiError(e, t));
    } finally {
      setIngesting(false);
    }
  };

  const handleDeleteDoc = async (doc: MediaDocument) => {
    try {
      await deleteMediaDocument(session, doc.mediaSetId, doc.id);
      if (selectedDoc?.id === doc.id) {
        setSelectedDoc(null);
        setChunks([]);
      }
      toast(isEn ? `Deleted ${doc.filename}` : `已删除文档 ${doc.filename}`, { tone: "success" });
      await Promise.all([loadSets(), loadDocs()]);
    } catch (e) {
      toast(isEn ? "Delete failed" : "删除文档失败", { tone: "danger", detail: (e as Error).message });
    }
  };

  const handleRagSearch = async () => {
    if (!ragQuery.trim()) return;
    setRagLoading(true);
    setRagErr("");
    try {
      const res = await searchMediaSets(session, {
        query: ragQuery.trim(),
        mediaSetId: ragScopeAll ? undefined : selectedSetId || undefined,
        mode: ragMode,
        embeddingMode: ragMode === "keyword" ? undefined : ragEmbMode,
        topK: 8,
      });
      setRagHits(res.hits || []);
      setRagMeta({ mode: res.mode, embeddingMode: res.embeddingMode });
    } catch (e) {
      setRagErr((e as Error).message);
      setRagHits([]);
      setRagMeta(null);
    } finally {
      setRagLoading(false);
    }
  };

  const selectedSet = mediaSets.find((s) => s.id === selectedSetId) || null;

  return (
    <div className="p-5 flex flex-col gap-4 max-w-[1480px] mx-auto w-full">
      {/* Header */}
      <div className="flex items-start justify-between gap-4 flex-wrap">
        <div>
          <div className="flex items-center gap-2 flex-wrap">
            <h1 className="text-[18px] font-bold m-0">
              {isEn ? "Media Sets, Vision Extraction & Document Diff" : "Media Sets 多模态文档知识库、视觉抽取与版本对比"}
            </h1>
            <Badge tone="blue">pgvector HNSW · Vision LLM</Badge>
            <Badge tone="green">PG 19 RLS + CBAC Markings</Badge>
          </div>
          <p className="text-[12.5px] mt-1 mb-0" style={{ color: "var(--text-muted)" }}>
            {isEn
              ? "Ingest Word (.docx), PowerPoint (.pptx with speaker notes), audio (.mp3/.wav/.m4a/.ogg via ASR), images (.png/.jpg/.webp), PDF, Excel, CSV, and Markdown manuals; run Vision extraction, compare revisions with Diff, and search via hybrid pgvector RAG."
              : "支持上传 Word（.docx）、PowerPoint（.pptx 含演讲者备注）、语音转写音频（.mp3/.wav/.m4a/.ogg）、图片（.png/.jpg/.webp）、扫描 PDF、Excel、CSV 与 Markdown 文档；提供多模态 Vision 抽取、多版本红绿 Diff 对比及 pgvector 混合权限检索。"}
          </p>
        </div>
        <div className="flex items-center gap-2">
          <Button icon={<RefreshCw size={13} className={loadingSets ? "animate-spin" : ""} />} onClick={() => void loadSets()}>
            {isEn ? "Refresh" : "刷新"}
          </Button>
          <Button variant="primary" icon={<FolderPlus size={14} />} onClick={() => setCreateOpen(true)}>
            {isEn ? "New Media Set" : "新建文档集"}
          </Button>
        </div>
      </div>

      {/* Main Grid: Media Sets List + Documents & Chunks */}
      <div className="grid grid-cols-1 lg:grid-cols-12 gap-4 items-start">
        {/* Left: Media Sets */}
        <Card className="lg:col-span-3">
          <CardHeader
            title={isEn ? "Media Sets" : "文档集列表"}
            subtitle={isEn ? `Ontology: ${ontology.apiName}` : `所属本体：${ontology.apiName}`}
          />
          <CardBody className="p-2 flex flex-col gap-1.5">
            {loadingSets && mediaSets.length === 0 ? (
              <div className="py-8 text-center">
                <Spinner />
              </div>
            ) : mediaSets.length === 0 ? (
              <div className="p-4 text-center text-[12.5px]" style={{ color: "var(--text-muted)" }}>
                {isEn ? "No Media Sets yet. Click 'New Media Set' to create one." : "当前本体暂无文档集，点击右上角“新建文档集”开始构建知识库。"}
              </div>
            ) : (
              mediaSets.map((ms) => {
                const active = ms.id === selectedSetId;
                return (
                  <div
                    key={ms.id}
                    onClick={() => {
                      setSelectedSetId(ms.id);
                      setSelectedDoc(null);
                      setChunks([]);
                    }}
                    className="rounded-[8px] border p-2.5 cursor-pointer transition-colors"
                    style={{
                      background: active ? "var(--accent-soft)" : "var(--bg-surface)",
                      borderColor: active ? "var(--accent)" : "var(--border-subtle)",
                    }}
                  >
                    <div className="flex items-center justify-between gap-2">
                      <span className="text-[13px] font-semibold truncate">{ms.displayName || ms.apiName}</span>
                      <button
                        type="button"
                        title={isEn ? "Delete Media Set" : "删除文档集"}
                        onClick={(e) => {
                          e.stopPropagation();
                          void handleDeleteMediaSet(ms);
                        }}
                        className="p-1 rounded hover:opacity-80 cursor-pointer bg-transparent border-0"
                        style={{ color: "var(--text-faint)" }}
                      >
                        <Trash2 size={13} />
                      </button>
                    </div>
                    <div className="font-mono-num text-[11px] mt-0.5" style={{ color: "var(--text-muted)" }}>
                      {ms.apiName}
                    </div>
                    <div className="flex items-center gap-1.5 mt-2 flex-wrap">
                      <Badge tone="neutral">{ms.documentCount} {isEn ? "docs" : "文档"}</Badge>
                      <Badge tone="blue">{ms.chunkCount} {isEn ? "chunks" : "分块"}</Badge>
                      {ms.s3Watch?.enabled && (
                        <Badge tone="green" mono data-testid={`media-s3-watch-badge-${ms.apiName}`}>
                          {t("mediaWatchRedaction.s3WatchBadge", {
                            bucket: ms.s3Watch.bucket,
                            prefix: ms.s3Watch.prefix || "",
                          })}
                        </Badge>
                      )}
                      {ms.s3Watch?.enabled && (ms.s3WatchCursorCount ?? 0) > 0 && (
                        <Badge tone="neutral" mono>
                          {t("mediaWatchRedaction.s3WatchCursorsBadge", { count: ms.s3WatchCursorCount })}
                        </Badge>
                      )}
                      {((ms.redactionPolicy?.builtInDetectors?.length ?? 0) + (ms.redactionPolicy?.customRegexes?.length ?? 0)) > 0 && (
                        <Badge tone="ai" data-testid={`media-pii-policy-badge-${ms.apiName}`}>
                          <ShieldCheck size={10} />
                          {t("mediaWatchRedaction.piiBadge", {
                            count:
                              (ms.redactionPolicy?.builtInDetectors?.length ?? 0) +
                              (ms.redactionPolicy?.customRegexes?.length ?? 0),
                          })}
                        </Badge>
                      )}
                      {(ms.markings || []).map((m) => (
                        <Badge key={m} tone="amber">{m}</Badge>
                      ))}
                    </div>
                  </div>
                );
              })
            )}
          </CardBody>
        </Card>

        {/* Center/Right: Documents + Chunk Inspector */}
        <Card className="lg:col-span-9">
          <CardHeader
            title={selectedSet ? `${selectedSet.displayName || selectedSet.apiName}` : isEn ? "Documents" : "文档清单"}
            subtitle={
              selectedSet
                ? selectedSet.description || `${selectedSet.apiName} · vector(${selectedSet.embeddingDim})`
                : isEn
                  ? "Select a Media Set on the left"
                  : "请在左侧选择或创建一个文档集"
            }
            action={
              selectedSet && (
                <div className="flex items-center gap-2 flex-wrap">
                  <Button
                    size="sm"
                    variant="default"
                    icon={<Settings2 size={13} />}
                    onClick={() => {
                      const sw = selectedSet.s3Watch;
                      const rp = selectedSet.redactionPolicy;
                      setPolicyForm({
                        s3Enabled: Boolean(sw?.enabled),
                        s3Connector: sw?.connector || "",
                        s3Endpoint: sw?.endpoint || "",
                        s3Bucket: sw?.bucket || "",
                        s3Prefix: sw?.prefix || "",
                        s3AccessKeySecretRef: sw?.accessKeySecretRef || "",
                        s3SecretKeySecretRef: sw?.secretKeySecretRef || "",
                        s3PollIntervalSeconds: sw?.pollIntervalSeconds || 60,
                        detectors: [...(rp?.builtInDetectors || [])],
                        customRegexText: (rp?.customRegexes || []).map((r) => `${r.name}=${r.pattern}`).join("\n"),
                      });
                      setPolicyErr("");
                      setPolicyOpen(true);
                      void listMediaS3WatchCursors(session, selectedSet.id)
                        .then(setS3Cursors)
                        .catch(() => setS3Cursors([]));
                    }}
                    data-testid="media-open-policy-btn"
                  >
                    {t("mediaWatchRedaction.policyBtn")}
                  </Button>
                  {selectedSet.s3Watch?.enabled && (
                    <Button
                      size="sm"
                      variant="default"
                      icon={<RefreshCw size={13} />}
                      loading={s3Syncing}
                      onClick={async () => {
                        setS3Syncing(true);
                        try {
                          const syncRes = await syncMediaS3Watch(session, selectedSet.id);
                          toast(
                            t("mediaWatchRedaction.syncDoneToast", {
                              scanned: syncRes.scannedObjects,
                              ingested: syncRes.ingestedCount,
                              skipped: syncRes.skippedCount,
                            }),
                            { tone: "success" },
                          );
                          await loadSets();
                          await loadDocs();
                        } catch (err) {
                          toast(translateApiError(err, t), { tone: "danger" });
                        } finally {
                          setS3Syncing(false);
                        }
                      }}
                      data-testid="media-s3-watch-sync-btn"
                    >
                      {t("mediaWatchRedaction.syncNowBtn")}
                    </Button>
                  )}
                  <Button
                    size="sm"
                    variant="primary"
                    icon={<Upload size={13} />}
                    onClick={() => {
                      setIngestErr("");
                      setLogicalDocKey("");
                      setChangeSummary("");
                      setIngestOpen(true);
                    }}
                    data-testid="media-open-ingest-btn"
                  >
                    {isEn ? "Upload / Ingest Document" : "上传 / 导入文档"}
                  </Button>
                </div>
              )
            }
          />
          <CardBody className="p-4 flex flex-col gap-4">
            {loadingDocs ? (
              <div className="py-10 text-center">
                <Spinner />
              </div>
            ) : documents.length === 0 ? (
              <div
                className="rounded-[10px] border border-dashed p-8 text-center text-[13px]"
                style={{ borderColor: "var(--border-subtle)", color: "var(--text-muted)" }}
              >
                {selectedSet
                  ? isEn
                    ? "No documents indexed in this Media Set yet. Upload a PDF, XLSX, CSV, or Markdown file."
                    : "该文档集尚无已入库文档，点击右上角“上传 / 导入文档”解析 PDF、Excel、CSV 或 Markdown。"
                  : isEn
                    ? "Create or select a Media Set to manage documents."
                    : "请先创建或选择一个文档集。"}
              </div>
            ) : (
              <div className="overflow-x-auto">
                <table className="w-full border-collapse text-[12.5px]">
                  <thead>
                    <tr className="text-left" style={{ borderBottom: "1px solid var(--border-subtle)", color: "var(--text-muted)" }}>
                      <th className="py-2 pr-3 font-semibold">{isEn ? "Document" : "文档名称"}</th>
                      <th className="py-2 pr-3 font-semibold">{isEn ? "Binding" : "绑定本体对象"}</th>
                      <th className="py-2 pr-3 font-semibold">{isEn ? "Pages / Chunks" : "页/节 · 分块数"}</th>
                      <th className="py-2 pr-3 font-semibold">{isEn ? "Embedding" : "向量模式"}</th>
                      <th className="py-2 pr-3 font-semibold">{isEn ? "Markings" : "安全标记"}</th>
                      <th className="py-2 text-right font-semibold">{isEn ? "Actions" : "操作"}</th>
                    </tr>
                  </thead>
                  <tbody>
                    {documents.map((doc) => {
                      const isSel = selectedDoc?.id === doc.id;
                      return (
                        <tr
                          key={doc.id}
                          onClick={() => void openDocChunks(doc)}
                          className="cursor-pointer transition-colors"
                          style={{
                            borderBottom: "1px solid var(--border-subtle)",
                            background: isSel ? "var(--accent-soft)" : "transparent",
                          }}
                        >
                          <td className="py-2.5 pr-3">
                            <div className="flex items-center gap-2">
                              {(() => {
                                const ext = (doc.fileExt || "").toLowerCase();
                                if (AUDIO_EXTS.has(ext)) return <FileAudio size={15} style={{ color: "#d97706" }} />;
                                if (ext === ".pptx") return <Presentation size={15} style={{ color: "#ea580c" }} />;
                                if (ext === ".docx") return <FileText size={15} style={{ color: "#2563eb" }} />;
                                if (IMAGE_EXTS.has(ext)) return <FileImage size={15} style={{ color: "#7c3aed" }} />;
                                if (ext === ".xlsx" || ext === ".csv") return <FileSpreadsheet size={15} style={{ color: "var(--success)" }} />;
                                return <FileText size={15} style={{ color: "var(--accent)" }} />;
                              })()}
                              <div>
                                <div className="font-medium flex items-center gap-1.5 flex-wrap">
                                  <span>{doc.filename}</span>
                                  <Badge tone="blue" mono>v{doc.versionNum || 1}</Badge>
                                  {(() => {
                                    const ext = (doc.fileExt || "").toLowerCase();
                                    if (ext === ".docx") return <Badge tone="blue" data-testid={`media-fmt-badge-${doc.id}`}>{t("mediaMultimodal.badgeWord")}</Badge>;
                                    if (ext === ".pptx") return <Badge tone="amber" data-testid={`media-fmt-badge-${doc.id}`}>{t("mediaMultimodal.badgePpt")}</Badge>;
                                    if (AUDIO_EXTS.has(ext)) return <Badge tone="ai" data-testid={`media-fmt-badge-${doc.id}`}>{t("mediaMultimodal.badgeAudio")}</Badge>;
                                    if (IMAGE_EXTS.has(ext)) return <Badge tone="ai">{t("mediaMultimodal.badgeImage")}</Badge>;
                                    if (ext === ".xlsx" || ext === ".csv") return <Badge tone="green">{t("mediaMultimodal.badgeSheet")}</Badge>;
                                    if (ext === ".pdf") return <Badge tone="neutral">{t("mediaMultimodal.badgePdf")}</Badge>;
                                    return null;
                                  })()}
                                </div>
                                <div className="font-mono-num text-[11px]" style={{ color: "var(--text-faint)" }}>
                                  {(doc.byteSize / 1024).toFixed(1)} KB · {doc.fileExt}
                                </div>
                              </div>
                            </div>
                          </td>
                          <td className="py-2.5 pr-3">
                            {doc.objectType ? (
                              <Badge tone="blue">
                                <span className="inline-flex items-center gap-1">
                                  <Link2 size={11} />
                                  {doc.objectType}/{doc.objectPk}
                                </span>
                              </Badge>
                            ) : (
                              <span style={{ color: "var(--text-faint)" }}>—</span>
                            )}
                          </td>
                          <td className="py-2.5 pr-3 font-mono-num">
                            {doc.pageCount} / {doc.chunkCount}
                          </td>
                          <td className="py-2.5 pr-3">
                            <Badge tone={doc.embeddingMode === "live" ? "green" : "neutral"}>{doc.embeddingMode}</Badge>
                          </td>
                          <td className="py-2.5 pr-3">
                            <div className="flex gap-1 flex-wrap">
                              {(doc.markings || []).length > 0 ? (
                                doc.markings!.map((m) => (
                                  <Badge key={m} tone="amber">{m}</Badge>
                                ))
                              ) : (
                                <span style={{ color: "var(--text-faint)" }}>—</span>
                              )}
                            </div>
                          </td>
                          <td className="py-2.5 text-right">
                            <div className="inline-flex items-center gap-1 flex-wrap justify-end">
                              <Button
                                size="xs"
                                variant="primary"
                                icon={<Sparkles size={11} />}
                                onClick={(e) => {
                                  e.stopPropagation();
                                  setVisionDoc(doc);
                                }}
                                data-testid={`doc-vision-extract-btn-${doc.filename}`}
                              >
                                {isEn ? "Vision Extract" : "AI 视觉抽取"}
                              </Button>
                              <Button
                                size="xs"
                                icon={<GitCompare size={11} />}
                                onClick={(e) => {
                                  e.stopPropagation();
                                  setDiffDoc(doc);
                                }}
                                data-testid={`doc-version-diff-btn-${doc.filename}`}
                              >
                                {isEn ? "Diff" : "版本 Diff"}
                              </Button>
                              <Button
                                size="xs"
                                icon={<Upload size={11} />}
                                onClick={(e) => {
                                  e.stopPropagation();
                                  setIngestErr("");
                                  setLogicalDocKey(doc.logicalDocKey || doc.filename);
                                  setPasteFilename(doc.filename);
                                  setChangeSummary(isEn ? `Update to v${(doc.versionNum || 1) + 1}` : `修订升级至 v${(doc.versionNum || 1) + 1}`);
                                  setIngestTab(
                                    [".md", ".txt", ".json", ".yaml", ".yml", ".csv"].includes((doc.fileExt || "").toLowerCase())
                                      ? "text"
                                      : "file",
                                  );
                                  setIngestOpen(true);
                                }}
                                data-testid={`doc-upload-new-version-btn-${doc.filename}`}
                              >
                                {isEn ? "New Ver" : "传新版"}
                              </Button>
                              <Button
                                size="xs"
                                onClick={(e) => {
                                  e.stopPropagation();
                                  void openDocChunks(doc);
                                }}
                              >
                                {isEn ? "Chunks" : "分块"}
                              </Button>
                              <Button
                                size="xs"
                                variant="danger"
                                icon={<Trash2 size={12} />}
                                onClick={(e) => {
                                  e.stopPropagation();
                                  void handleDeleteDoc(doc);
                                }}
                              />
                            </div>
                          </td>
                        </tr>
                      );
                    })}
                  </tbody>
                </table>
              </div>
            )}

            {/* Automated Document-to-Object Extraction Pipelines */}
            {selectedSetId && (
              <div
                className="rounded-[10px] border p-3.5 flex flex-col gap-2.5"
                style={{ borderColor: "var(--border-subtle)", background: "var(--bg-surface-muted)" }}
                data-testid="media-extraction-pipelines-panel"
              >
                <div className="flex items-center justify-between gap-2 flex-wrap">
                  <div className="flex items-center gap-2">
                    <Workflow size={14} style={{ color: "var(--accent)" }} />
                    <span className="text-[12.5px] font-semibold">{t("extractionPipelines.title")}</span>
                    <Badge tone="blue">{pipelines.length}</Badge>
                  </div>
                  <Button
                    size="xs"
                    variant="primary"
                    icon={<Plus size={12} />}
                    onClick={() => {
                      setPipeErr("");
                      setPipeForm((prev) => ({
                        ...prev,
                        targetActionType: prev.targetActionType || actionList[0]?.apiName || "",
                      }));
                      setPipeModalOpen(true);
                    }}
                    data-testid="new-extraction-pipeline-btn"
                  >
                    {t("extractionPipelines.newBtn")}
                  </Button>
                </div>
                <p className="text-[12px] m-0" style={{ color: "var(--text-muted)" }}>
                  {t("extractionPipelines.subtitle")}
                </p>
                {pipelines.length === 0 ? (
                  <div className="text-[12px] py-1" style={{ color: "var(--text-faint)" }}>
                    {t("extractionPipelines.empty")}
                  </div>
                ) : (
                  <div className="grid grid-cols-1 md:grid-cols-2 gap-2.5">
                    {pipelines.map((pipe) => (
                      <div
                        key={pipe.id}
                        className="rounded-[8px] border p-2.5 flex flex-col gap-2"
                        style={{ background: "var(--bg-surface)", borderColor: "var(--border-subtle)" }}
                      >
                        <div className="flex items-center justify-between gap-2">
                          <div className="min-w-0">
                            <div className="text-[12.5px] font-semibold truncate">{pipe.name}</div>
                            <div className="font-mono text-[11px] truncate" style={{ color: "var(--text-muted)" }}>
                              {pipe.targetActionType} · {pipe.providerMode}
                            </div>
                          </div>
                          <div className="flex items-center gap-1 shrink-0">
                            <Button
                              size="xs"
                              variant="primary"
                              icon={<Play size={11} />}
                              disabled={runningPipeId === pipe.id || documents.length === 0}
                              onClick={() => void handleRunPipeline(pipe)}
                              data-testid={`run-pipeline-btn-${pipe.name}`}
                            >
                              {t("extractionPipelines.runBtn")}
                            </Button>
                            <Button
                              size="xs"
                              variant="danger"
                              icon={<Trash2 size={11} />}
                              onClick={() => void handleDeletePipeline(pipe)}
                            >
                              {t("extractionPipelines.deleteBtn")}
                            </Button>
                          </div>
                        </div>
                        <div className="flex flex-wrap items-center gap-1.5">
                          <Badge tone={pipe.autoCommitEnabled ? "green" : "amber"}>
                            {pipe.autoCommitEnabled ? t("extractionPipelines.autoCommitBadge") : t("extractionPipelines.manualReviewBadge")}
                          </Badge>
                          <Badge tone="blue" mono>
                            {t("extractionPipelines.thresholdBadge", { pct: Math.round(pipe.autoCommitThreshold * 100) })}
                          </Badge>
                          {typeof pipe.minEvalF1 === "number" && pipe.minEvalF1 > 0 && (
                            <Badge tone="green" mono data-testid={`pipeline-f1-gate-badge-${pipe.name}`}>
                              {t("mediaEvals.minEvalF1Badge", { f1: pipe.minEvalF1.toFixed(2) })}
                            </Badge>
                          )}
                          {pipe.triggerOnIngest && <Badge tone="ai">{t("extractionPipelines.onIngestBadge")}</Badge>}
                        </div>
                      </div>
                    ))}
                  </div>
                )}
              </div>
            )}

            {/* Extraction Drafts Queue Strip */}
            {drafts.length > 0 && (
              <div
                className="rounded-[10px] border p-3 flex flex-col gap-2"
                style={{ borderColor: "var(--border-subtle)", background: "var(--bg-surface-muted)" }}
                data-testid="media-drafts-strip"
              >
                <div className="flex items-center justify-between gap-2 flex-wrap">
                  <div className="flex items-center gap-2 flex-wrap">
                    <FileCheck2 size={14} style={{ color: "var(--accent)" }} />
                    <span className="text-[12.5px] font-semibold">
                      {isEn ? "Vision Extraction Drafts Queue" : "视觉结构化抽取草案队列"}
                    </span>
                    <Badge tone="amber">
                      {drafts.filter((d) => d.status === "PENDING_REVIEW").length} {t("extractionPipelines.statusPendingReview")}
                    </Badge>
                    <Badge tone="blue">
                      {drafts.filter((d) => d.status === "AUTO_COMMITTED").length} {t("extractionPipelines.statusAutoCommitted")}
                    </Badge>
                    <Badge tone="green">
                      {drafts.filter((d) => d.status === "SUBMITTED").length} {t("extractionPipelines.statusSubmitted")}
                    </Badge>
                  </div>
                </div>
                <div className="flex flex-wrap gap-2">
                  {drafts.slice(0, 10).map((dr) => {
                    const matchedDoc = documents.find((x) => x.id === dr.documentId) || null;
                    const statusLabel =
                      dr.status === "AUTO_COMMITTED"
                        ? t("extractionPipelines.statusAutoCommitted")
                        : dr.status === "SUBMITTED"
                          ? t("extractionPipelines.statusSubmitted")
                          : dr.status === "REJECTED"
                            ? t("extractionPipelines.statusRejected")
                            : t("extractionPipelines.statusPendingReview");
                    const statusTone =
                      dr.status === "AUTO_COMMITTED" || dr.status === "SUBMITTED"
                        ? "green"
                        : dr.status === "REJECTED"
                          ? "red"
                          : "amber";
                    return (
                      <button
                        key={dr.id}
                        type="button"
                        onClick={() => matchedDoc && setVisionDoc(matchedDoc)}
                        className="rounded-[8px] border px-2.5 py-1.5 text-[12px] flex items-center gap-2 flex-wrap cursor-pointer"
                        style={{ background: "var(--bg-surface)", borderColor: "var(--border-subtle)", color: "var(--text-primary)" }}
                      >
                        <span className="font-mono font-medium">{dr.targetActionType}</span>
                        <Badge tone={statusTone}>{statusLabel}</Badge>
                        {typeof dr.minConfidence === "number" && dr.minConfidence > 0 && (
                          <Badge tone="neutral" mono>
                            {t("extractionPipelines.confidenceBadge", { pct: Math.round(dr.minConfidence * 100) })}
                          </Badge>
                        )}
                        {dr.boundAttachmentId && (
                          <Badge tone="blue" mono>
                            <span className="inline-flex items-center gap-1">
                              <Paperclip size={10} />
                              {t("extractionPipelines.provenanceBadge", { id: dr.boundAttachmentId.slice(0, 12) })}
                            </span>
                          </Badge>
                        )}
                        {dr.submittedActionRid && (
                          <span className="font-mono text-[10.5px]" style={{ color: "var(--text-faint)" }}>
                            {dr.submittedActionRid}
                          </span>
                        )}
                      </button>
                    );
                  })}
                </div>
              </div>
            )}

            {/* Chunk Inspector */}
            {selectedDoc && (
              <div className="rounded-[10px] border p-3.5 flex flex-col gap-2.5" style={{ borderColor: "var(--border-subtle)", background: "var(--bg-surface-muted)" }}>
                <div className="flex items-center justify-between gap-2 flex-wrap">
                  <div className="flex items-center gap-2 flex-wrap">
                    <Layers size={14} style={{ color: "var(--accent)" }} />
                    <span className="text-[13px] font-semibold">
                      {isEn ? `Extracted Chunks · ${selectedDoc.filename}` : `解析分块明细 · ${selectedDoc.filename}`}
                    </span>
                    <Badge tone="blue">{chunks.length} {isEn ? "chunks" : "块"}</Badge>
                    {AUDIO_EXTS.has((selectedDoc.fileExt || "").toLowerCase()) && (
                      <Badge tone="ai" data-testid="media-audio-meta-badge">
                        <span className="inline-flex items-center gap-1">
                          <Clock size={10} />
                          {t("mediaMultimodal.audioMetaBadge", {
                            duration: formatDurationLabel(Number(selectedDoc.metadata?.audioDurationSec || 0)),
                            lang: String(selectedDoc.metadata?.audioLanguage || "auto"),
                          })}
                        </span>
                      </Badge>
                    )}
                  </div>
                  <Button size="xs" onClick={() => setSelectedDoc(null)}>
                    {isEn ? "Close" : "收起"}
                  </Button>
                </div>
                {loadingChunks ? (
                  <Spinner />
                ) : (
                  <div className="grid grid-cols-1 md:grid-cols-2 gap-2.5 max-h-[300px] overflow-y-auto pr-1">
                    {chunks.map((c) => {
                      const isTimed = AUDIO_TIMESTAMP_LOCATOR_RE.test(c.sourceLocator || "");
                      return (
                        <div
                          key={c.id}
                          className="rounded-[8px] border p-2.5 text-[12px] flex flex-col gap-1.5"
                          style={{ background: "var(--bg-surface)", borderColor: "var(--border-subtle)" }}
                        >
                          <div className="flex items-center justify-between gap-2 flex-wrap">
                            <Badge tone={isTimed ? "ai" : "blue"} mono={isTimed}>
                              <span className="inline-flex items-center gap-1">
                                {isTimed && <Clock size={10} />}
                                #{c.chunkIndex + 1} · {c.sourceLocator}
                              </span>
                            </Badge>
                            <span className="font-mono-num text-[11px]" style={{ color: "var(--text-faint)" }}>
                              ~{c.tokenEstimate} tokens
                            </span>
                          </div>
                          <div className="whitespace-pre-wrap leading-relaxed" style={{ color: "var(--text-secondary)" }}>
                            {c.content}
                          </div>
                        </div>
                      );
                    })}
                  </div>
                )}
              </div>
            )}
          </CardBody>
        </Card>
      </div>

      {/* Golden Document Extraction Evals (MediaEval) */}
      {selectedSet && (() => {
        const activeSuite = evalSuites.find((s) => s.id === selectedEvalSuiteId) || null;
        const suiteRuns = selectedEvalSuiteId
          ? evalRuns.filter((r) => r.suiteId === selectedEvalSuiteId)
          : evalRuns;
        const latestRun = suiteRuns[0] || null;
        return (
          <Card data-testid="media-evals-panel">
            <CardHeader
              title={t("mediaEvals.panelTitle")}
              subtitle={t("mediaEvals.panelSubtitle")}
              action={
                <div className="flex items-center gap-1.5">
                  <Badge tone="ai" mono>{evalSuites.length}</Badge>
                  {latestRun && (
                    <Badge tone="green" mono data-testid="media-eval-latest-f1-badge">
                      F1 {latestRun.overallF1.toFixed(3)}
                    </Badge>
                  )}
                </div>
              }
            />
            <CardBody className="p-4 flex flex-col gap-4">
              {evalErr && <Callout tone="danger">{evalErr}</Callout>}

              <div className="grid grid-cols-1 lg:grid-cols-12 gap-4">
                {/* Left: Suites & Create Suite */}
                <div
                  className="lg:col-span-4 rounded-xl border p-3 flex flex-col gap-2.5"
                  style={{ background: "var(--bg-surface-muted)", borderColor: "var(--border-subtle)" }}
                >
                  <div className="text-[12.5px] font-semibold">{t("mediaEvals.newSuiteTitle")}</div>
                  <Input
                    value={newSuiteName}
                    onChange={(e) => setNewSuiteName(e.target.value)}
                    placeholder={t("mediaEvals.suiteNamePlaceholder")}
                    data-testid="media-eval-suite-name-input"
                  />
                  <div className="grid grid-cols-2 gap-2">
                    <Select
                      value={newSuiteMode}
                      onChange={(e) => setNewSuiteMode(e.target.value as "SINGLE" | "SUBGRAPH")}
                    >
                      <option value="SINGLE">SINGLE</option>
                      <option value="SUBGRAPH">SUBGRAPH</option>
                    </Select>
                    <Select
                      value={newSuiteAction || actionList[0]?.apiName || ""}
                      onChange={(e) => setNewSuiteAction(e.target.value)}
                    >
                      {actionList.map((a) => (
                        <option key={a.apiName} value={a.apiName}>{a.apiName}</option>
                      ))}
                    </Select>
                  </div>
                  <div className="grid grid-cols-2 gap-2">
                    <Input
                      type="number"
                      step="0.01"
                      min="0"
                      value={newSuiteTolerance}
                      onChange={(e) => setNewSuiteTolerance(e.target.value)}
                      placeholder={t("mediaEvals.numericToleranceLabel")}
                    />
                    <Input
                      value={newSuiteMatchKeys}
                      onChange={(e) => setNewSuiteMatchKeys(e.target.value)}
                      placeholder={t("mediaEvals.childMatchKeysPlaceholder")}
                    />
                  </div>
                  <Button
                    size="sm"
                    variant="primary"
                    icon={<Plus size={12} />}
                    loading={evalBusy}
                    disabled={!newSuiteName.trim()}
                    onClick={() => void handleCreateEvalSuite()}
                    data-testid="create-media-eval-suite-btn"
                  >
                    {t("mediaEvals.createSuiteBtn")}
                  </Button>

                  <div className="pt-2 border-t flex flex-col gap-1.5" style={{ borderColor: "var(--border-subtle)" }}>
                    {evalSuites.length === 0 ? (
                      <div className="text-[12px]" style={{ color: "var(--text-faint)" }}>
                        {t("mediaEvals.noSuites")}
                      </div>
                    ) : (
                      evalSuites.map((s) => (
                        <div
                          key={s.id}
                          className="rounded-lg border px-2.5 py-2 flex items-center justify-between gap-2 cursor-pointer"
                          style={{
                            background: s.id === selectedEvalSuiteId ? "var(--bg-surface)" : "transparent",
                            borderColor: s.id === selectedEvalSuiteId ? "var(--accent)" : "var(--border-subtle)",
                          }}
                          onClick={() => setSelectedEvalSuiteId(s.id)}
                          data-testid={`media-eval-suite-item-${s.name}`}
                        >
                          <div className="min-w-0">
                            <div className="text-[12.5px] font-semibold truncate">{s.name}</div>
                            <div className="text-[11px] font-mono truncate" style={{ color: "var(--text-muted)" }}>
                              {s.extractionMode} · {s.targetActionType}
                            </div>
                          </div>
                          <Button
                            size="xs"
                            variant="ghost"
                            icon={<Trash2 size={11} />}
                            onClick={(e) => {
                              e.stopPropagation();
                              void handleDeleteEvalSuite(s.id);
                            }}
                          />
                        </div>
                      ))
                    )}
                  </div>
                </div>

                {/* Right: Cases + Matrix Runner + Precision/Recall/F1 Matrix Table */}
                <div className="lg:col-span-8 flex flex-col gap-3">
                  {activeSuite && (
                    <>
                      <div
                        className="rounded-xl border p-3 flex flex-col gap-2.5"
                        style={{ background: "var(--bg-surface-muted)", borderColor: "var(--border-subtle)" }}
                      >
                        <div className="flex items-center justify-between gap-2 flex-wrap">
                          <span className="text-[12.5px] font-semibold">
                            {t("mediaEvals.casesTitle")} · {activeSuite.name}
                          </span>
                          <Badge tone="blue" mono>{evalCases.length}</Badge>
                        </div>
                        {evalCases.length > 0 && (
                          <div className="flex flex-wrap gap-1.5">
                            {evalCases.map((ec) => (
                              <div
                                key={ec.id}
                                className="rounded-lg border px-2 py-1 text-[11.5px] inline-flex items-center gap-1.5"
                                style={{ background: "var(--bg-surface)", borderColor: "var(--border-subtle)" }}
                              >
                                <span className="font-mono font-medium">{ec.name}</span>
                                <span style={{ color: "var(--text-muted)" }}>
                                  ({Object.keys(ec.expectedFields || {}).length}f
                                  {ec.expectedChildren?.length ? ` + ${ec.expectedChildren.length}r` : ""})
                                </span>
                                <button
                                  type="button"
                                  className="cursor-pointer opacity-70 hover:opacity-100"
                                  onClick={() => void handleDeleteEvalCase(ec.id)}
                                >
                                  <Trash2 size={10} />
                                </button>
                              </div>
                            ))}
                          </div>
                        )}
                        <div className="grid grid-cols-1 md:grid-cols-2 gap-2">
                          <Input
                            value={newCaseName}
                            onChange={(e) => setNewCaseName(e.target.value)}
                            placeholder={t("mediaEvals.caseNamePlaceholder")}
                          />
                          <Select
                            value={newCaseDocId}
                            onChange={(e) => setNewCaseDocId(e.target.value)}
                          >
                            <option value="">{t("mediaEvals.caseDocLabel")}</option>
                            {documents.map((d) => (
                              <option key={d.id} value={d.id}>{d.filename}</option>
                            ))}
                          </Select>
                        </div>
                        <div className="grid grid-cols-1 md:grid-cols-3 gap-2">
                          <Textarea
                            rows={2}
                            className="font-mono text-[11.5px]"
                            value={newCaseFieldsJson}
                            onChange={(e) => setNewCaseFieldsJson(e.target.value)}
                            placeholder={t("mediaEvals.expectedFieldsLabel")}
                          />
                          <Textarea
                            rows={2}
                            className="font-mono text-[11.5px]"
                            value={newCaseChildrenJson}
                            onChange={(e) => setNewCaseChildrenJson(e.target.value)}
                            placeholder={t("mediaEvals.expectedChildrenLabel")}
                          />
                          <Textarea
                            rows={2}
                            className="font-mono text-[11.5px]"
                            value={newCaseFixtureJson}
                            onChange={(e) => setNewCaseFixtureJson(e.target.value)}
                            placeholder={t("mediaEvals.replayFixtureLabel")}
                          />
                        </div>
                        <div>
                          <Button
                            size="xs"
                            icon={<Plus size={11} />}
                            loading={evalBusy}
                            disabled={!newCaseName.trim() || !newCaseDocId}
                            onClick={() => void handleAddEvalCase()}
                          >
                            {t("mediaEvals.addCaseBtn")}
                          </Button>
                        </div>
                      </div>

                      <div
                        className="rounded-xl border p-3 flex flex-col gap-2.5"
                        style={{ background: "var(--bg-surface-muted)", borderColor: "var(--border-subtle)" }}
                      >
                        <div className="text-[12.5px] font-semibold">{t("mediaEvals.runSectionTitle")}</div>
                        <div className="grid grid-cols-1 md:grid-cols-4 gap-2 items-end">
                          <div>
                            <FieldLabel>{t("mediaEvals.modelsLabel")}</FieldLabel>
                            <Input value={evalModelsCsv} onChange={(e) => setEvalModelsCsv(e.target.value)} className="font-mono text-[12px]" />
                          </div>
                          <div>
                            <FieldLabel>{t("mediaEvals.variantsLabel")}</FieldLabel>
                            <Input value={evalVariantsCsv} onChange={(e) => setEvalVariantsCsv(e.target.value)} className="font-mono text-[12px]" />
                          </div>
                          <div>
                            <FieldLabel>{t("mediaEvals.providerModeLabel")}</FieldLabel>
                            <Select
                              className="w-full"
                              value={evalProviderMode}
                              onChange={(e) => setEvalProviderMode(e.target.value as "replay" | "live")}
                            >
                              <option value="replay">{t("mediaEvals.modeReplay")}</option>
                              <option value="live">{t("mediaEvals.modeLive")}</option>
                            </Select>
                          </div>
                          <Button
                            variant="primary"
                            icon={<Play size={12} />}
                            loading={evalBusy}
                            disabled={evalCases.length === 0}
                            onClick={() => void handleRunMediaEval()}
                            data-testid="run-media-eval-btn"
                          >
                            {t("mediaEvals.runEvalBtn")}
                          </Button>
                        </div>

                        {latestRun && latestRun.matrixCells && latestRun.matrixCells.length > 0 ? (
                          <div className="overflow-x-auto pt-1">
                            <div className="text-[12px] font-semibold mb-1.5">{t("mediaEvals.matrixTitle")}</div>
                            <table
                              className="w-full text-left text-[12px] border-collapse"
                              data-testid="media-eval-matrix-table"
                            >
                              <thead>
                                <tr style={{ borderBottom: "1px solid var(--border-subtle)", color: "var(--text-muted)" }}>
                                  <th className="py-1.5 pr-3">{t("mediaEvals.colModel")}</th>
                                  <th className="py-1.5 pr-3">{t("mediaEvals.colVariant")}</th>
                                  <th className="py-1.5 pr-3">{t("mediaEvals.colCases")}</th>
                                  <th className="py-1.5 pr-3">{t("mediaEvals.colPrecision")}</th>
                                  <th className="py-1.5 pr-3">{t("mediaEvals.colRecall")}</th>
                                  <th className="py-1.5 pr-3">{t("mediaEvals.colF1")}</th>
                                  <th className="py-1.5">{t("mediaEvals.colRootChildF1")}</th>
                                </tr>
                              </thead>
                              <tbody>
                                {latestRun.matrixCells.map((cell, idx) => {
                                  const isBest =
                                    cell.model === latestRun.bestModel &&
                                    cell.promptVariant === latestRun.bestPromptVariant;
                                  return (
                                    <tr
                                      key={`${cell.model}-${cell.promptVariant}-${idx}`}
                                      style={{ borderBottom: "1px solid var(--border-subtle)" }}
                                    >
                                      <td className="py-1.5 pr-3 font-mono font-medium">
                                        {cell.model}
                                        {isBest && (
                                          <span className="ml-1.5">
                                            <Badge tone="green">{t("mediaEvals.bestWinnerBadge")}</Badge>
                                          </span>
                                        )}
                                      </td>
                                      <td className="py-1.5 pr-3 font-mono">{cell.promptVariant}</td>
                                      <td className="py-1.5 pr-3 font-mono-num">{cell.casesTotal}</td>
                                      <td className="py-1.5 pr-3 font-mono-num">{cell.precision.toFixed(3)}</td>
                                      <td className="py-1.5 pr-3 font-mono-num">{cell.recall.toFixed(3)}</td>
                                      <td className="py-1.5 pr-3 font-mono-num font-semibold">{cell.f1.toFixed(3)}</td>
                                      <td className="py-1.5 font-mono-num" style={{ color: "var(--text-muted)" }}>
                                        {(cell.rootF1 ?? cell.f1).toFixed(3)} / {(cell.childRowF1 ?? 0).toFixed(3)}
                                      </td>
                                    </tr>
                                  );
                                })}
                              </tbody>
                            </table>
                          </div>
                        ) : (
                          <div className="text-[12px]" style={{ color: "var(--text-faint)" }}>
                            {t("mediaEvals.noRuns")}
                          </div>
                        )}
                      </div>
                    </>
                  )}
                </div>
              </div>
            </CardBody>
          </Card>
        );
      })()}

      {/* Bottom: PgVector Hybrid RAG Retrieval Playground */}
      <Card>
        <CardHeader
          title={isEn ? "PgVector Hybrid RAG Retrieval Playground" : "PgVector 混合语义检索与溯源引用测试台"}
          subtitle={
            isEn
              ? "Live mode returns explicit 503 if ONTO_EMBEDDING_URL is unset; choose deterministic for explicit offline testing."
              : "支持 Hybrid（pgvector HNSW 余弦 + PostgreSQL tsvector RRF 融合）、Semantic 与 Keyword 检索；live 模式未配置外部向量端点时严格返回 503，不静默降级。"
          }
          action={<Badge tone="ai"><span className="inline-flex items-center gap-1"><Sparkles size={11} /> search_media_chunks</span></Badge>}
        />
        <CardBody className="p-4 flex flex-col gap-3">
          <div className="grid grid-cols-1 md:grid-cols-12 gap-2.5 items-end">
            <div className="md:col-span-5">
              <FieldLabel>{isEn ? "Query" : "自然语言或关键词查询"}</FieldLabel>
              <Input
                className="w-full"
                value={ragQuery}
                onChange={(e) => setRagQuery(e.target.value)}
                onKeyDown={(e) => {
                  if (e.key === "Enter") void handleRagSearch();
                }}
                placeholder={isEn ? "e.g. CFM56 EGT overheat 650C fuel nozzle troubleshooting..." : "例如：CFM56 发动机 EGT 超过 650 度排故步骤或燃油喷嘴检查..."}
              />
            </div>
            <div className="md:col-span-2">
              <FieldLabel>{isEn ? "Retrieval Mode" : "检索模式"}</FieldLabel>
              <Select className="w-full" value={ragMode} onChange={(e) => setRagMode(e.target.value as "hybrid" | "semantic" | "keyword")}>
                <option value="hybrid">Hybrid (RRF)</option>
                <option value="semantic">Semantic (HNSW)</option>
                <option value="keyword">Keyword (tsvector)</option>
              </Select>
            </div>
            <div className="md:col-span-2">
              <FieldLabel>{isEn ? "Embedding Mode" : "向量模式 (Header)"}</FieldLabel>
              <Select
                className="w-full"
                value={ragEmbMode}
                disabled={ragMode === "keyword"}
                onChange={(e) => setRagEmbMode(e.target.value as "live" | "deterministic")}
              >
                <option value="deterministic">
                  {isEn ? "Deterministic (offline test)" : "确定性模式（测试/离线）"}
                </option>
                <option value="live">
                  {isEn ? "Live API (strict 503 guard)" : "实时向量接口（缺密钥严报 503）"}
                </option>
              </Select>
            </div>
            <div className="md:col-span-2">
              <FieldLabel>{isEn ? "Scope" : "检索范围"}</FieldLabel>
              <Select className="w-full" value={ragScopeAll ? "all" : "selected"} onChange={(e) => setRagScopeAll(e.target.value === "all")}>
                <option value="all">{isEn ? "All Media Sets" : "当前本体全部文档集"}</option>
                <option value="selected" disabled={!selectedSetId}>
                  {isEn ? "Selected Media Set" : "仅当前选中文档集"}
                </option>
              </Select>
            </div>
            <div className="md:col-span-1">
              <Button variant="primary" className="w-full" icon={<Search size={13} />} disabled={ragLoading} onClick={() => void handleRagSearch()}>
                {isEn ? "Search" : "检索"}
              </Button>
            </div>
          </div>

          {ragErr && (
            <Callout tone="danger" title={isEn ? "RAG Retrieval Error" : "检索返回显式错误"}>
              {ragErr}
            </Callout>
          )}

          {ragMeta && (
            <div className="flex items-center gap-2 text-[12px]" style={{ color: "var(--text-muted)" }}>
              <span>{isEn ? `Matched ${ragHits.length} chunks` : `共召回 ${ragHits.length} 条权限内知识片段`}</span>
              <Badge tone="neutral">mode={ragMeta.mode}</Badge>
              {ragMeta.embeddingMode && <Badge tone={ragMeta.embeddingMode === "live" ? "green" : "blue"}>embedding={ragMeta.embeddingMode}</Badge>}
            </div>
          )}

          {ragHits.length > 0 && (
            <div className="grid grid-cols-1 md:grid-cols-2 gap-3">
              {ragHits.map((hit) => (
                <div
                  key={hit.chunkId}
                  className="rounded-[10px] border p-3.5 flex flex-col gap-2"
                  style={{ background: "var(--bg-surface-muted)", borderColor: "var(--border-subtle)" }}
                >
                  <div className="flex items-center justify-between gap-2 flex-wrap">
                    <div className="inline-flex items-center gap-1.5 font-semibold text-[12.5px]">
                      <BookOpen size={13} style={{ color: "var(--accent)" }} />
                      <span>{hit.citation}</span>
                    </div>
                    <div className="flex items-center gap-1.5">
                      <Badge tone="green">score {hit.score.toFixed(3)}</Badge>
                      {hit.objectType && (
                        <Badge tone="blue">{hit.objectType}/{hit.objectPk}</Badge>
                      )}
                    </div>
                  </div>
                  <div className="text-[12.5px] leading-relaxed whitespace-pre-wrap" style={{ color: "var(--text-secondary)" }}>
                    {hit.content}
                  </div>
                  <div className="flex items-center justify-between gap-3 text-[11px] font-mono-num" style={{ color: "var(--text-faint)" }}>
                    <div className="flex items-center gap-3">
                      <span>set: {hit.mediaSetName}</span>
                      {hit.vectorScore !== undefined && hit.vectorScore > 0 && <span>vec: {hit.vectorScore.toFixed(3)}</span>}
                      {hit.textScore !== undefined && hit.textScore > 0 && <span>txt: {hit.textScore.toFixed(3)}</span>}
                      {hit.bboxes && hit.bboxes.length > 0 && <Badge tone="amber" mono>bbox:{hit.bboxes.length}</Badge>}
                    </div>
                    <Button
                      size="xs"
                      onClick={() => void openHitCitation(hit)}
                      data-testid={`rag-hit-locate-${hit.chunkId}`}
                    >
                      {isEn ? "Locate Source" : "原件高亮定位"}
                    </Button>
                  </div>
                </div>
              ))}
            </div>
          )}
        </CardBody>
      </Card>

      {/* Create Media Set Modal */}
      <Modal
        open={createOpen}
        onClose={() => setCreateOpen(false)}
        title={isEn ? "Create Media Set" : "新建 Media Set 文档集"}
        footer={
          <div className="flex justify-end gap-2">
            <Button onClick={() => setCreateOpen(false)}>{isEn ? "Cancel" : "取消"}</Button>
            <Button variant="primary" disabled={creating || !newSetForm.apiName.trim()} onClick={() => void handleCreateMediaSet()}>
              {creating ? (isEn ? "Creating..." : "创建中...") : isEn ? "Create" : "确认创建"}
            </Button>
          </div>
        }
      >
        <div className="flex flex-col gap-3">
          <div>
            <FieldLabel required>API Name</FieldLabel>
            <Input
              value={newSetForm.apiName}
              onChange={(e) => setNewSetForm((s) => ({ ...s, apiName: e.target.value }))}
              placeholder="e.g. mro_manuals"
            />
          </div>
          <div>
            <FieldLabel>{isEn ? "Display Name" : "显示名称"}</FieldLabel>
            <Input
              value={newSetForm.displayName}
              onChange={(e) => setNewSetForm((s) => ({ ...s, displayName: e.target.value }))}
              placeholder={isEn ? "Aircraft Maintenance Manuals" : "航空器维修手册与排故 SOP"}
            />
          </div>
          <div>
            <FieldLabel>{isEn ? "Description" : "说明"}</FieldLabel>
            <Textarea
              rows={2}
              value={newSetForm.description}
              onChange={(e) => setNewSetForm((s) => ({ ...s, description: e.target.value }))}
            />
          </div>
          <div>
            <FieldLabel>{isEn ? "Mandatory CBAC Markings (comma-separated, optional)" : "强制 CBAC 安全标记（逗号分隔，可选）"}</FieldLabel>
            <Input
              value={newSetForm.markings}
              onChange={(e) => setNewSetForm((s) => ({ ...s, markings: e.target.value }))}
              placeholder="COMPARTMENT:MRO"
            />
          </div>
        </div>
      </Modal>

      {/* Ingest Document Modal */}
      <Modal
        open={ingestOpen}
        onClose={() => setIngestOpen(false)}
        title={isEn ? "Ingest Document into Media Set" : "上传 / 导入文档并生成 pgvector 向量索引"}
        footer={
          <div className="flex justify-end gap-2">
            <Button onClick={() => setIngestOpen(false)}>{isEn ? "Cancel" : "取消"}</Button>
            <Button variant="primary" disabled={ingesting} onClick={() => void handleIngest()}>
              {ingesting ? (isEn ? "Indexing..." : "解析向量化中...") : isEn ? "Ingest & Index" : "解析并写入 pgvector"}
            </Button>
          </div>
        }
      >
        <div className="flex flex-col gap-3">
          <div className="flex gap-2 flex-wrap">
            <Button size="sm" variant={ingestTab === "file" ? "primary" : "default"} onClick={() => setIngestTab("file")}>
              {t("mediaMultimodal.uploadTabLabel")}
            </Button>
            <Button size="sm" variant={ingestTab === "text" ? "primary" : "default"} onClick={() => setIngestTab("text")}>
              {isEn ? "Paste Markdown / Text" : "在线录入 Markdown / 文本"}
            </Button>
          </div>

          {ingestTab === "file" ? (
            <div>
              <FieldLabel required>{t("mediaMultimodal.chooseFileLabel")}</FieldLabel>
              <input
                ref={fileInputRef}
                data-testid="media-upload-file-input"
                type="file"
                accept=".docx,.pptx,.pdf,.xlsx,.csv,.md,.txt,.json,.yaml,.yml,.png,.jpg,.jpeg,.webp,.mp3,.wav,.m4a,.ogg"
                onChange={(e) => setUploadFile(e.target.files?.[0] || null)}
                className="block w-full text-[12.5px]"
              />
              <div className="mt-1 text-[11px]" style={{ color: "var(--text-faint)" }}>
                {t("mediaMultimodal.supportedHint")}
              </div>
              {uploadFile && (
                <div className="mt-1 text-[11.5px] font-mono-num" style={{ color: "var(--text-muted)" }}>
                  {uploadFile.name} ({(uploadFile.size / 1024).toFixed(1)} KB)
                </div>
              )}
            </div>
          ) : (
            <>
              <div>
                <FieldLabel required>{isEn ? "Filename" : "文件名（含扩展名）"}</FieldLabel>
                <Input className="w-full" value={pasteFilename} onChange={(e) => setPasteFilename(e.target.value)} placeholder="cfm56-egt-sop.md" />
              </div>
              <div>
                <FieldLabel required>{isEn ? "Document Content" : "文档正文内容"}</FieldLabel>
                <Textarea
                  className="w-full"
                  rows={6}
                  value={pasteText}
                  onChange={(e) => setPasteText(e.target.value)}
                  placeholder={isEn ? "# Section 1\nPaste technical documentation here..." : "# 第一章 排故规程\n输入维修手册、合规政策或供应链应急预案正文..."}
                />
              </div>
            </>
          )}

          <div className="grid grid-cols-1 md:grid-cols-2 gap-2.5">
            <div>
              <FieldLabel>{isEn ? "Logical Doc Key (groups v1/v2 versions)" : "逻辑文档标识（相同标识自动归组升级版本号）"}</FieldLabel>
              <Input
                className="w-full font-mono"
                value={logicalDocKey}
                onChange={(e) => setLogicalDocKey(e.target.value)}
                placeholder={isEn ? "Defaults to filename" : "留空则默认按文件名自动归组"}
              />
            </div>
            <div>
              <FieldLabel>{isEn ? "Version Change Summary (optional)" : "版本变更说明（可选）"}</FieldLabel>
              <Input
                className="w-full"
                value={changeSummary}
                onChange={(e) => setChangeSummary(e.target.value)}
                placeholder={isEn ? "e.g. Updated EGT limit to 660C" : "例如：更新液压检测压力阈值与排故步骤"}
              />
            </div>
          </div>

          <div className="grid grid-cols-1 md:grid-cols-2 gap-2.5">
            <div>
              <FieldLabel>{isEn ? "Bind ObjectType (optional)" : "绑定本体对象类型（可选）"}</FieldLabel>
              <Select className="w-full" value={bindObjectType} onChange={(e) => setBindObjectType(e.target.value)}>
                <option value="">{isEn ? "None (Ontology-wide)" : "不绑定具体对象"}</option>
                {objectTypeNames.map((n) => (
                  <option key={n} value={n}>
                    {n}
                  </option>
                ))}
              </Select>
            </div>
            <div>
              <FieldLabel>{isEn ? "Bind Object PK (optional)" : "绑定对象主键 PK（可选）"}</FieldLabel>
              <Input
                className="w-full"
                value={bindObjectPk}
                onChange={(e) => setBindObjectPk(e.target.value)}
                disabled={!bindObjectType}
                placeholder={isEn ? "e.g. 9V-SKA or ORD-8801" : "例如：9V-SKA 或 ORD-8801"}
              />
            </div>
          </div>

          <div className="grid grid-cols-1 md:grid-cols-2 gap-2.5">
            <div>
              <FieldLabel>{isEn ? "Embedding Mode" : "向量化模式"}</FieldLabel>
              <Select className="w-full" value={ingestEmbeddingMode} onChange={(e) => setIngestEmbeddingMode(e.target.value as "live" | "deterministic")}>
                <option value="deterministic">
                  {isEn ? "Deterministic (offline test)" : "确定性模式（显式测试/离线）"}
                </option>
                <option value="live">
                  {isEn ? "Live API (strict 503 guard)" : "实时向量接口（未配置严报 503）"}
                </option>
              </Select>
            </div>
            <div>
              <FieldLabel>{isEn ? "Document Markings (optional)" : "附加 CBAC 标记（可选）"}</FieldLabel>
              <Input className="w-full" value={docMarkings} onChange={(e) => setDocMarkings(e.target.value)} placeholder="COMPARTMENT:FINANCE" />
            </div>
          </div>

          {ingestErr && <Callout tone="danger">{ingestErr}</Callout>}
        </div>
      </Modal>

      {/* Create Automated Document-to-Object Extraction Pipeline Modal */}
      <Modal
        open={pipeModalOpen}
        onClose={() => setPipeModalOpen(false)}
        title={t("extractionPipelines.newBtn")}
        footer={
          <div className="flex justify-end gap-2">
            <Button onClick={() => setPipeModalOpen(false)}>{t("common.cancel")}</Button>
            <Button
              variant="primary"
              disabled={pipeBusy || !pipeForm.name.trim() || !pipeForm.targetActionType}
              onClick={() => void handleCreatePipeline()}
              data-testid="save-extraction-pipeline-btn"
            >
              {t("extractionPipelines.createSubmit")}
            </Button>
          </div>
        }
      >
        <div className="flex flex-col gap-3">
          {pipeErr && <Callout tone="danger">{pipeErr}</Callout>}
          <div>
            <FieldLabel required>{t("extractionPipelines.nameLabel")}</FieldLabel>
            <Input
              value={pipeForm.name}
              onChange={(e) => setPipeForm((s) => ({ ...s, name: e.target.value }))}
              placeholder={t("extractionPipelines.namePlaceholder")}
            />
          </div>
          <div className="grid grid-cols-1 md:grid-cols-2 gap-2.5">
            <div>
              <FieldLabel required>{t("extractionPipelines.targetActionLabel")}</FieldLabel>
              <Select
                className="w-full"
                value={pipeForm.targetActionType}
                onChange={(e) => setPipeForm((s) => ({ ...s, targetActionType: e.target.value, attachmentParam: "" }))}
              >
                {actionList.map((a) => (
                  <option key={a.apiName} value={a.apiName}>
                    {resolveLabel(a)} ({a.apiName})
                  </option>
                ))}
              </Select>
            </div>
            <div>
              <FieldLabel>{t("extractionPipelines.providerModeLabel")}</FieldLabel>
              <Select
                className="w-full"
                value={pipeForm.providerMode}
                onChange={(e) => setPipeForm((s) => ({ ...s, providerMode: e.target.value as "live" | "replay" }))}
              >
                <option value="live">{t("extractionPipelines.modeLive")}</option>
                <option value="replay">{t("extractionPipelines.modeReplay")}</option>
              </Select>
            </div>
          </div>
          <div className="grid grid-cols-1 md:grid-cols-2 gap-2.5">
            <div>
              <FieldLabel>{t("aipSubgraphMatrix.extractionModeLabel")}</FieldLabel>
              <Select
                className="w-full"
                value={pipeForm.extractionMode}
                onChange={(e) => setPipeForm((s) => ({ ...s, extractionMode: e.target.value as "SINGLE" | "SUBGRAPH" }))}
              >
                <option value="SINGLE">{t("aipSubgraphMatrix.modeSingle")}</option>
                <option value="SUBGRAPH">{t("aipSubgraphMatrix.modeSubgraph")}</option>
              </Select>
            </div>
            {pipeForm.extractionMode === "SUBGRAPH" && (
              <div>
                <FieldLabel>{t("aipSubgraphMatrix.childActionLabel")}</FieldLabel>
                <Select
                  className="w-full"
                  value={pipeForm.childActionType}
                  onChange={(e) => setPipeForm((s) => ({ ...s, childActionType: e.target.value }))}
                >
                  <option value="">--</option>
                  {actionList.map((a) => (
                    <option key={a.apiName} value={a.apiName}>
                      {resolveLabel(a)} ({a.apiName})
                    </option>
                  ))}
                </Select>
              </div>
            )}
          </div>
          {pipeForm.extractionMode === "SUBGRAPH" && (
            <div>
              <FieldLabel>{t("aipSubgraphMatrix.parentParamLabel")}</FieldLabel>
              <Input
                value={pipeForm.childParentParam}
                onChange={(e) => setPipeForm((s) => ({ ...s, childParentParam: e.target.value }))}
                placeholder="poId ({{$batch.root}})"
              />
            </div>
          )}
          <div>
            <FieldLabel>
              {t("extractionPipelines.thresholdLabel")}: {Math.round(pipeForm.autoCommitThreshold * 100)}%
            </FieldLabel>
            <input
              type="range"
              min={50}
              max={100}
              step={1}
              value={Math.round(pipeForm.autoCommitThreshold * 100)}
              onChange={(e) => setPipeForm((s) => ({ ...s, autoCommitThreshold: Number(e.target.value) / 100 }))}
              className="w-full"
            />
          </div>
          <div className="grid grid-cols-1 sm:grid-cols-2 gap-2.5">
            <div>
              <FieldLabel>{t("mediaEvals.minEvalF1Label")}</FieldLabel>
              <Input
                type="number"
                step="0.01"
                min={0}
                max={1}
                value={String(pipeForm.minEvalF1)}
                onChange={(e) =>
                  setPipeForm((s) => ({
                    ...s,
                    minEvalF1: Math.max(0, Math.min(1, Number.parseFloat(e.target.value) || 0)),
                  }))
                }
                className="w-full font-mono-num"
                data-testid="pipeline-min-eval-f1-input"
              />
            </div>
            <div>
              <FieldLabel>{t("mediaEvals.evalSuiteLinkLabel")}</FieldLabel>
              <Select
                className="w-full"
                value={pipeForm.evalSuiteId}
                onChange={(e) => setPipeForm((s) => ({ ...s, evalSuiteId: e.target.value }))}
              >
                <option value="">--</option>
                {evalSuites.map((es) => (
                  <option key={es.id} value={es.id}>{es.name}</option>
                ))}
              </Select>
            </div>
          </div>
          <div className="flex flex-col gap-2">
            <label className="flex items-center gap-2 text-[12.5px]">
              <Switch checked={pipeForm.autoCommitEnabled} onChange={(v) => setPipeForm((s) => ({ ...s, autoCommitEnabled: v }))} />
              <span>{t("extractionPipelines.autoCommitLabel")}</span>
            </label>
            <label className="flex items-center gap-2 text-[12.5px]">
              <Switch checked={pipeForm.triggerOnIngest} onChange={(v) => setPipeForm((s) => ({ ...s, triggerOnIngest: v }))} />
              <span>{t("extractionPipelines.triggerOnIngestLabel")}</span>
            </label>
          </div>
          <div>
            <FieldLabel>{t("extractionPipelines.reviewersLabel")}</FieldLabel>
            <Input
              value={pipeForm.reviewers}
              onChange={(e) => setPipeForm((s) => ({ ...s, reviewers: e.target.value }))}
              placeholder={t("extractionPipelines.reviewersPlaceholder")}
            />
          </div>
          <div>
            <FieldLabel>{t("extractionPipelines.instructionsLabel")}</FieldLabel>
            <Textarea
              rows={2}
              value={pipeForm.instructions}
              onChange={(e) => setPipeForm((s) => ({ ...s, instructions: e.target.value }))}
            />
          </div>
        </div>
      </Modal>

      {/* RAG Citation Source Preview Modal (PDF.js bbox / text-layer highlight) */}
      <Modal
        open={Boolean(citationPreview)}
        onClose={closeCitationPreview}
        width={820}
        title={
          citationPreview
            ? `${isEn ? "Citation Provenance" : "溯源原件坐标高亮"} · ${citationPreview.hit.filename}`
            : ""
        }
      >
        {citationPreview && (
          <div className="flex flex-col gap-3">
            {citationPreview.loading ? (
              <div className="py-12 text-center">
                <Spinner />
              </div>
            ) : citationPreview.blobUrl &&
              (citationPreview.contentType?.includes("pdf") || citationPreview.hit.filename.toLowerCase().endsWith(".pdf")) ? (
              <PdfCitationViewer
                blobUrl={citationPreview.blobUrl}
                filename={citationPreview.hit.filename}
                initialPage={citationPreview.hit.bboxes?.[0]?.page || citationPreview.hit.pageNumber || 1}
                bboxes={citationPreview.hit.bboxes}
                highlightQuote={citationPreview.hit.content.slice(0, 140)}
                highlightLabel={citationPreview.hit.citation}
                height={480}
              />
            ) : (
              <div className="rounded-[8px] border p-3 text-[12px] whitespace-pre-wrap" style={{ borderColor: "var(--border-subtle)" }}>
                <div className="font-semibold mb-1.5">{citationPreview.hit.citation}</div>
                <div style={{ color: "var(--text-secondary)" }}>{citationPreview.hit.content}</div>
              </div>
            )}
          </div>
        )}
      </Modal>

      {/* Multimodal Vision Extraction & Human-in-the-Loop Action Review Drawer */}
      <MediaVisionExtractionDrawer
        open={Boolean(visionDoc)}
        onClose={() => setVisionDoc(null)}
        ontology={ontology}
        session={session}
        document={visionDoc}
        onDraftChanged={() => void loadDocs()}
      />

      {/* S3 Prefix Watch & Deterministic PII Redaction Policy Modal */}
      <Modal
        open={policyOpen && Boolean(selectedSet)}
        onClose={() => setPolicyOpen(false)}
        title={t("mediaWatchRedaction.modalTitle")}
        width={680}
      >
        {selectedSet && (
          <div className="flex flex-col gap-4" data-testid="media-policy-modal">
            <div
              className="rounded-lg border p-3.5 flex flex-col gap-3"
              style={{ background: "var(--bg-surface-muted)", borderColor: "var(--border-subtle)" }}
            >
              <div className="text-[12.5px] font-semibold" style={{ color: "var(--text-primary)" }}>
                {t("mediaWatchRedaction.s3SectionTitle")}
              </div>
              <Switch
                checked={policyForm.s3Enabled}
                onChange={(checked) => setPolicyForm((f) => ({ ...f, s3Enabled: checked }))}
                label={t("mediaWatchRedaction.s3EnabledLabel")}
              />
              <div className="grid grid-cols-1 md:grid-cols-2 gap-2.5">
                <div>
                  <FieldLabel>{t("mediaWatchRedaction.s3BucketLabel")}</FieldLabel>
                  <Input
                    value={policyForm.s3Bucket}
                    onChange={(e) => setPolicyForm((f) => ({ ...f, s3Bucket: e.target.value }))}
                    placeholder="media-incoming"
                    data-testid="media-policy-s3-bucket"
                  />
                </div>
                <div>
                  <FieldLabel>{t("mediaWatchRedaction.s3PrefixLabel")}</FieldLabel>
                  <Input
                    value={policyForm.s3Prefix}
                    onChange={(e) => setPolicyForm((f) => ({ ...f, s3Prefix: e.target.value }))}
                    placeholder="invoices/"
                    data-testid="media-policy-s3-prefix"
                  />
                </div>
                <div>
                  <FieldLabel>{t("mediaWatchRedaction.s3EndpointLabel")}</FieldLabel>
                  <Input
                    value={policyForm.s3Endpoint}
                    onChange={(e) => setPolicyForm((f) => ({ ...f, s3Endpoint: e.target.value }))}
                    placeholder="http://rustfs:9000"
                    data-testid="media-policy-s3-endpoint"
                  />
                </div>
                <div>
                  <FieldLabel>{t("mediaWatchRedaction.s3IntervalLabel")}</FieldLabel>
                  <Input
                    type="number"
                    min={10}
                    max={86400}
                    value={String(policyForm.s3PollIntervalSeconds)}
                    onChange={(e) =>
                      setPolicyForm((f) => ({ ...f, s3PollIntervalSeconds: Number(e.target.value) || 60 }))
                    }
                    className="font-mono-num"
                  />
                </div>
                <div>
                  <FieldLabel>{t("mediaWatchRedaction.s3AccessKeyRefLabel")}</FieldLabel>
                  <Input
                    value={policyForm.s3AccessKeySecretRef}
                    onChange={(e) => setPolicyForm((f) => ({ ...f, s3AccessKeySecretRef: e.target.value }))}
                    placeholder="vault://s3_access_key"
                  />
                </div>
                <div>
                  <FieldLabel>{t("mediaWatchRedaction.s3SecretKeyRefLabel")}</FieldLabel>
                  <Input
                    value={policyForm.s3SecretKeySecretRef}
                    onChange={(e) => setPolicyForm((f) => ({ ...f, s3SecretKeySecretRef: e.target.value }))}
                    placeholder="vault://s3_secret_key"
                  />
                </div>
              </div>
              {s3Cursors.length > 0 ? (
                <div className="flex flex-col gap-1 pt-1">
                  <div className="text-[11px] font-semibold" style={{ color: "var(--text-muted)" }}>
                    {t("mediaWatchRedaction.cursorsTitle")} ({s3Cursors.length})
                  </div>
                  <div className="max-h-[120px] overflow-y-auto flex flex-col gap-1">
                    {s3Cursors.map((c) => (
                      <div
                        key={c.id}
                        className="rounded border px-2 py-1 flex items-center justify-between gap-2 text-[11px] font-mono-num"
                        style={{ background: "var(--bg-surface)", borderColor: "var(--border-subtle)" }}
                      >
                        <span className="truncate">{c.objectKey}</span>
                        <span style={{ color: "var(--text-muted)" }}>{c.etag.slice(0, 12)} · {c.byteSize} B</span>
                      </div>
                    ))}
                  </div>
                </div>
              ) : (
                <div className="text-[11px]" style={{ color: "var(--text-muted)" }}>
                  {t("mediaWatchRedaction.cursorsEmpty")}
                </div>
              )}
            </div>

            <div
              className="rounded-lg border p-3.5 flex flex-col gap-3"
              style={{ background: "var(--bg-surface-muted)", borderColor: "var(--border-subtle)" }}
            >
              <div className="flex items-center gap-2">
                <ShieldCheck size={14} style={{ color: "var(--accent)" }} />
                <span className="text-[12.5px] font-semibold" style={{ color: "var(--text-primary)" }}>
                  {t("mediaWatchRedaction.piiSectionTitle")}
                </span>
              </div>
              <p className="m-0 text-[11.5px]" style={{ color: "var(--text-secondary)" }}>
                {t("mediaWatchRedaction.piiSectionHint")}
              </p>
              <div className="grid grid-cols-1 sm:grid-cols-2 gap-2">
                {(["CN_ID_CARD", "PHONE", "EMAIL", "BANK_CARD"] as const).map((det) => {
                  const active = policyForm.detectors.includes(det);
                  return (
                    <Switch
                      key={det}
                      checked={active}
                      onChange={(checked) =>
                        setPolicyForm((f) => ({
                          ...f,
                          detectors: checked
                            ? Array.from(new Set([...f.detectors, det]))
                            : f.detectors.filter((d) => d !== det),
                        }))
                      }
                      label={t(`mediaWatchRedaction.detector_${det}`)}
                    />
                  );
                })}
              </div>
              <div>
                <FieldLabel>{t("mediaWatchRedaction.customRegexLabel")}</FieldLabel>
                <Textarea
                  rows={2}
                  value={policyForm.customRegexText}
                  onChange={(e) => setPolicyForm((f) => ({ ...f, customRegexText: e.target.value }))}
                  placeholder="EMP_TOKEN=EMP-[0-9]{6}"
                  className="font-mono-num text-[12px]"
                  data-testid="media-policy-custom-regex"
                />
              </div>
            </div>

            {policyErr && <Callout tone="danger">{policyErr}</Callout>}

            <div className="flex items-center justify-end gap-2">
              <Button size="sm" variant="default" onClick={() => setPolicyOpen(false)}>
                {t("common.close")}
              </Button>
              <Button
                size="sm"
                variant="primary"
                loading={policySaving}
                data-testid="media-policy-save-btn"
                onClick={async () => {
                  setPolicySaving(true);
                  setPolicyErr("");
                  try {
                    const customRegexes: MediaCustomRedactor[] = policyForm.customRegexText
                      .split("\n")
                      .map((ln) => ln.trim())
                      .filter(Boolean)
                      .map((ln, idx) => {
                        const eq = ln.indexOf("=");
                        if (eq > 0) {
                          return { name: ln.slice(0, eq).trim(), pattern: ln.slice(eq + 1).trim() };
                        }
                        return { name: `CUSTOM_${idx + 1}`, pattern: ln };
                      });
                    await updateMediaSetPolicy(session, selectedSet.id, {
                      s3Watch: policyForm.s3Enabled || policyForm.s3Bucket.trim()
                        ? {
                            enabled: policyForm.s3Enabled,
                            connector: policyForm.s3Connector.trim() || undefined,
                            endpoint: policyForm.s3Endpoint.trim() || undefined,
                            bucket: policyForm.s3Bucket.trim(),
                            prefix: policyForm.s3Prefix.trim() || undefined,
                            accessKeySecretRef: policyForm.s3AccessKeySecretRef.trim() || undefined,
                            secretKeySecretRef: policyForm.s3SecretKeySecretRef.trim() || undefined,
                            pollIntervalSeconds: policyForm.s3PollIntervalSeconds,
                          }
                        : undefined,
                      clearS3Watch: !policyForm.s3Enabled && !policyForm.s3Bucket.trim(),
                      redactionPolicy:
                        policyForm.detectors.length > 0 || customRegexes.length > 0
                          ? { builtInDetectors: policyForm.detectors, customRegexes }
                          : undefined,
                      clearRedactionPolicy: policyForm.detectors.length === 0 && customRegexes.length === 0,
                    });
                    toast(t("mediaWatchRedaction.policySavedToast"), { tone: "success" });
                    setPolicyOpen(false);
                    await loadSets();
                  } catch (err) {
                    setPolicyErr(translateApiError(err, t));
                  } finally {
                    setPolicySaving(false);
                  }
                }}
              >
                {t("mediaWatchRedaction.savePolicyBtn")}
              </Button>
            </div>
          </div>
        )}
      </Modal>

      {/* Document Version Timeline & Line/Section Diff Modal */}
      <MediaDocumentDiffPanel
        open={Boolean(diffDoc)}
        onClose={() => setDiffDoc(null)}
        session={session}
        document={diffDoc}
        onRequestUploadNewVersion={(target) => {
          setIngestErr("");
          setLogicalDocKey(target.logicalDocKey || target.filename);
          setPasteFilename(target.filename);
          setChangeSummary(isEn ? `Update to v${(target.versionNum || 1) + 1}` : `修订升级至 v${(target.versionNum || 1) + 1}`);
          setIngestTab(
            [".md", ".txt", ".json", ".yaml", ".yml", ".csv"].includes((target.fileExt || "").toLowerCase())
              ? "text"
              : "file",
          );
          setIngestOpen(true);
        }}
      />
    </div>
  );
}
