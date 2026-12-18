import {
  BookOpen,
  FileSpreadsheet,
  FileText,
  FolderPlus,
  Layers,
  Link2,
  RefreshCw,
  Search,
  Sparkles,
  Trash2,
  Upload,
} from "lucide-react";
import { useCallback, useEffect, useMemo, useRef, useState } from "react";
import {
  createMediaSet,
  deleteMediaDocument,
  deleteMediaSet,
  ingestMediaText,
  listMediaChunks,
  listMediaDocuments,
  listMediaSets,
  searchMediaSets,
  uploadMediaFile,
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
  Spinner,
  Textarea,
  useToast,
} from "../design-system";
import { getCurrentLocale } from "../i18n";
import type { CompiledOntology, MediaChunk, MediaChunkHit, MediaDocument, MediaSet } from "../types";

export interface MediaSetsViewProps {
  ontology: CompiledOntology;
  session: SessionConfig;
}

export function MediaSetsView({ ontology, session }: MediaSetsViewProps) {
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

  // Ingest Document modal (file upload or quick text/Markdown paste)
  const [ingestOpen, setIngestOpen] = useState(false);
  const [ingestTab, setIngestTab] = useState<"file" | "text">("file");
  const [uploadFile, setUploadFile] = useState<File | null>(null);
  const [pasteFilename, setPasteFilename] = useState("maintenance-sop.md");
  const [pasteText, setPasteText] = useState("");
  const [bindObjectType, setBindObjectType] = useState("");
  const [bindObjectPk, setBindObjectPk] = useState("");
  const [docMarkings, setDocMarkings] = useState("");
  const [ingestEmbeddingMode, setIngestEmbeddingMode] = useState<"live" | "deterministic">("deterministic");
  const [ingesting, setIngesting] = useState(false);
  const [ingestErr, setIngestErr] = useState("");
  const fileInputRef = useRef<HTMLInputElement>(null);

  // PgVector RAG Search Playground
  const [ragQuery, setRagQuery] = useState("");
  const [ragMode, setRagMode] = useState<"hybrid" | "semantic" | "keyword">("hybrid");
  const [ragEmbMode, setRagEmbMode] = useState<"live" | "deterministic">("deterministic");
  const [ragScopeAll, setRagScopeAll] = useState(true);
  const [ragLoading, setRagLoading] = useState(false);
  const [ragErr, setRagErr] = useState("");
  const [ragHits, setRagHits] = useState<MediaChunkHit[]>([]);
  const [ragMeta, setRagMeta] = useState<{ mode: string; embeddingMode?: string } | null>(null);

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
      return;
    }
    setLoadingDocs(true);
    try {
      const list = await listMediaDocuments(session, selectedSetId);
      setDocuments(list);
      setSelectedDoc((prev) => (prev && list.some((d) => d.id === prev.id) ? prev : null));
    } catch (e) {
      toast(isEn ? "Failed to load documents" : "加载文档列表失败", { tone: "danger", detail: (e as Error).message });
    } finally {
      setLoadingDocs(false);
    }
  }, [session, selectedSetId, isEn, toast]);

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
          setIngestErr(isEn ? "Please select a file (.pdf, .xlsx, .csv, .md, .txt)" : "请先选择要上传的文件（支持 .pdf / .xlsx / .csv / .md / .txt）");
          setIngesting(false);
          return;
        }
        doc = await uploadMediaFile(session, selectedSetId, uploadFile, {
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
      toast(
        isEn ? `Indexed ${doc.filename} (${doc.chunkCount} chunks)` : `已解析入库 ${doc.filename}（共 ${doc.chunkCount} 个向量分块）`,
        { tone: "success" },
      );
      await Promise.all([loadSets(), loadDocs()]);
      void openDocChunks(doc);
    } catch (e) {
      setIngestErr((e as Error).message);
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
          <div className="flex items-center gap-2">
            <h1 className="text-[18px] font-bold m-0">
              {isEn ? "Media Sets & PgVector Document RAG" : "Media Sets 文档知识库与 pgvector 向量检索"}
            </h1>
            <Badge tone="blue">pgvector HNSW · vector(1024)</Badge>
            <Badge tone="green">PG 19 RLS + CBAC Markings</Badge>
          </div>
          <p className="text-[12.5px] mt-1 mb-0" style={{ color: "var(--text-muted)" }}>
            {isEn
              ? "Ingest PDF, Excel, CSV, and Markdown manuals, bind them to Ontology objects, and run permission-filtered hybrid RAG with verifiable [file · page] citations."
              : "上传 PDF / Excel / CSV / Markdown 技术手册与制度文档，绑定本体对象并生成可溯源页码/工作表分块；AIP Agent 通过 search_media_chunks 工具严格继承用户权限实时检索引用。"}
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
                <Button
                  size="sm"
                  variant="primary"
                  icon={<Upload size={13} />}
                  onClick={() => {
                    setIngestErr("");
                    setIngestOpen(true);
                  }}
                >
                  {isEn ? "Upload / Ingest Document" : "上传 / 导入文档"}
                </Button>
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
                              {doc.fileExt === ".xlsx" || doc.fileExt === ".csv" ? (
                                <FileSpreadsheet size={15} style={{ color: "var(--success)" }} />
                              ) : (
                                <FileText size={15} style={{ color: "var(--accent)" }} />
                              )}
                              <div>
                                <div className="font-medium">{doc.filename}</div>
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
                            <div className="inline-flex items-center gap-1.5">
                              <Button
                                size="xs"
                                onClick={(e) => {
                                  e.stopPropagation();
                                  void openDocChunks(doc);
                                }}
                              >
                                {isEn ? "Chunks" : "查看分块"}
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

            {/* Chunk Inspector */}
            {selectedDoc && (
              <div className="rounded-[10px] border p-3.5 flex flex-col gap-2.5" style={{ borderColor: "var(--border-subtle)", background: "var(--bg-surface-muted)" }}>
                <div className="flex items-center justify-between gap-2">
                  <div className="flex items-center gap-2">
                    <Layers size={14} style={{ color: "var(--accent)" }} />
                    <span className="text-[13px] font-semibold">
                      {isEn ? `Extracted Chunks · ${selectedDoc.filename}` : `解析分块明细 · ${selectedDoc.filename}`}
                    </span>
                    <Badge tone="blue">{chunks.length} {isEn ? "chunks" : "块"}</Badge>
                  </div>
                  <Button size="xs" onClick={() => setSelectedDoc(null)}>
                    {isEn ? "Close" : "收起"}
                  </Button>
                </div>
                {loadingChunks ? (
                  <Spinner />
                ) : (
                  <div className="grid grid-cols-1 md:grid-cols-2 gap-2.5 max-h-[300px] overflow-y-auto pr-1">
                    {chunks.map((c) => (
                      <div
                        key={c.id}
                        className="rounded-[8px] border p-2.5 text-[12px] flex flex-col gap-1.5"
                        style={{ background: "var(--bg-surface)", borderColor: "var(--border-subtle)" }}
                      >
                        <div className="flex items-center justify-between gap-2">
                          <Badge tone="blue">#{c.chunkIndex + 1} · {c.sourceLocator}</Badge>
                          <span className="font-mono-num text-[11px]" style={{ color: "var(--text-faint)" }}>
                            ~{c.tokenEstimate} tokens
                          </span>
                        </div>
                        <div className="whitespace-pre-wrap leading-relaxed" style={{ color: "var(--text-secondary)" }}>
                          {c.content}
                        </div>
                      </div>
                    ))}
                  </div>
                )}
              </div>
            )}
          </CardBody>
        </Card>
      </div>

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
              <Select value={ragMode} onChange={(e) => setRagMode(e.target.value as "hybrid" | "semantic" | "keyword")}>
                <option value="hybrid">Hybrid (RRF)</option>
                <option value="semantic">Semantic (HNSW)</option>
                <option value="keyword">Keyword (tsvector)</option>
              </Select>
            </div>
            <div className="md:col-span-2">
              <FieldLabel>{isEn ? "Embedding Mode" : "向量模式 (Header)"}</FieldLabel>
              <Select
                value={ragEmbMode}
                disabled={ragMode === "keyword"}
                onChange={(e) => setRagEmbMode(e.target.value as "live" | "deterministic")}
              >
                <option value="deterministic">deterministic (测试/离线)</option>
                <option value="live">live (实时 API / 503 守卫)</option>
              </Select>
            </div>
            <div className="md:col-span-2">
              <FieldLabel>{isEn ? "Scope" : "检索范围"}</FieldLabel>
              <Select value={ragScopeAll ? "all" : "selected"} onChange={(e) => setRagScopeAll(e.target.value === "all")}>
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
                  <div className="flex items-center gap-3 text-[11px] font-mono-num" style={{ color: "var(--text-faint)" }}>
                    <span>set: {hit.mediaSetName}</span>
                    {hit.vectorScore !== undefined && hit.vectorScore > 0 && <span>vec: {hit.vectorScore.toFixed(3)}</span>}
                    {hit.textScore !== undefined && hit.textScore > 0 && <span>txt: {hit.textScore.toFixed(3)}</span>}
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
          <div className="flex gap-2">
            <Button size="sm" variant={ingestTab === "file" ? "primary" : "default"} onClick={() => setIngestTab("file")}>
              {isEn ? "Upload File (.pdf/.xlsx/.csv/.md/.txt)" : "上传本地文件 (.pdf/.xlsx/.csv/.md/.txt)"}
            </Button>
            <Button size="sm" variant={ingestTab === "text" ? "primary" : "default"} onClick={() => setIngestTab("text")}>
              {isEn ? "Paste Markdown / Text" : "在线录入 Markdown / 文本"}
            </Button>
          </div>

          {ingestTab === "file" ? (
            <div>
              <FieldLabel required>{isEn ? "Choose Document File" : "选择文档文件"}</FieldLabel>
              <input
                ref={fileInputRef}
                type="file"
                accept=".pdf,.xlsx,.csv,.md,.txt,.json,.yaml,.yml"
                onChange={(e) => setUploadFile(e.target.files?.[0] || null)}
                className="block w-full text-[12.5px]"
              />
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
                <Input value={pasteFilename} onChange={(e) => setPasteFilename(e.target.value)} placeholder="cfm56-egt-sop.md" />
              </div>
              <div>
                <FieldLabel required>{isEn ? "Document Content" : "文档正文内容"}</FieldLabel>
                <Textarea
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
              <FieldLabel>{isEn ? "Bind ObjectType (optional)" : "绑定本体对象类型（可选）"}</FieldLabel>
              <Select value={bindObjectType} onChange={(e) => setBindObjectType(e.target.value)}>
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
                value={bindObjectPk}
                onChange={(e) => setBindObjectPk(e.target.value)}
                disabled={!bindObjectType}
                placeholder="e.g. 9V-SKA or ORD-8801"
              />
            </div>
          </div>

          <div className="grid grid-cols-1 md:grid-cols-2 gap-2.5">
            <div>
              <FieldLabel>{isEn ? "Embedding Mode" : "向量化模式"}</FieldLabel>
              <Select value={ingestEmbeddingMode} onChange={(e) => setIngestEmbeddingMode(e.target.value as "live" | "deterministic")}>
                <option value="deterministic">deterministic (显式测试/离线模式)</option>
                <option value="live">live (真实 Embedding API / 未配置返回 503)</option>
              </Select>
            </div>
            <div>
              <FieldLabel>{isEn ? "Document Markings (optional)" : "附加 CBAC 标记（可选）"}</FieldLabel>
              <Input value={docMarkings} onChange={(e) => setDocMarkings(e.target.value)} placeholder="COMPARTMENT:FINANCE" />
            </div>
          </div>

          {ingestErr && <Callout tone="danger">{ingestErr}</Callout>}
        </div>
      </Modal>
    </div>
  );
}
