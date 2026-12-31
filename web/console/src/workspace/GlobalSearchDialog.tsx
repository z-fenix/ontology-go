import {
  ArrowRight,
  Bookmark,
  BookOpen,
  Bot,
  Compass,
  Database,
  FileText,
  Layers,
  Radio,
  Search,
  Sparkles,
  Workflow,
  X,
  Zap,
} from "lucide-react";
import { useCallback, useEffect, useMemo, useRef, useState } from "react";
import { useTranslation } from "react-i18next";
import { multiObjectHybridSearch, searchGlobalCatalog, type SessionConfig } from "../api";
import { getCurrentLocale } from "../i18n";
import { resolveOntologyName } from "../i18n/ontology";
import type { CatalogSearchItem, FacetBucket, ObjectView, OntologySummary } from "../types";
import { EmptyStateView, ModernButton, NoticeBanner } from "../primitives";
import { renderSafeHighlightSnippet } from "../utils/safeHighlight";
import { WORKSPACE_MODULES, type WorkspaceModuleKey } from "./navigation";

export interface GlobalSearchDialogProps {
  open: boolean;
  onClose: () => void;
  session: SessionConfig;
  ontologies: OntologySummary[];
  onNavigateModule: (
    module: WorkspaceModuleKey,
    opts?: { ontology?: string; objectType?: string; objectPk?: string; branchMain?: boolean },
  ) => void;
}

const ASSET_KIND_OPTIONS: Array<{ kind: string; zh: string; en: string }> = [
  { kind: "OBJECT_TYPE", zh: "对象类型", en: "Object Type" },
  { kind: "INTERFACE_TYPE", zh: "语义接口", en: "Interface" },
  { kind: "ACTION_TYPE", zh: "动作", en: "Action" },
  { kind: "FUNCTION_TYPE", zh: "函数", en: "Function" },
  { kind: "SKILL_TYPE", zh: "智能体技能", en: "Skill" },
  { kind: "AGENT_TYPE", zh: "智能体", en: "Agent" },
  { kind: "AUTOMATION", zh: "自动化规则", en: "Automation" },
  { kind: "EVENT_SUBSCRIPTION", zh: "事件订阅", en: "Event Stream" },
  { kind: "WORKSHOP_APP", zh: "应用", en: "Workshop App" },
  { kind: "PIPELINE", zh: "管道", en: "Pipeline" },
  { kind: "ICEBERG_DATASET", zh: "数据集", en: "Dataset" },
  { kind: "LIVE_REPORT", zh: "活文档", en: "Live Report" },
  { kind: "MEDIA_SET", zh: "文档集", en: "Media Set" },
  { kind: "SAVED_OBJECT_SET", zh: "保存对象集", en: "Saved ObjectSet" },
  { kind: "COMPASS_FOLDER", zh: "项目文件夹", en: "Project Folder" },
];

const ASSET_KIND_LABEL_MAP = new Map(ASSET_KIND_OPTIONS.map((o) => [o.kind, o]));

const UNFILTERED_ASSET_LIMIT = 36;
const FILTERED_ASSET_LIMIT = 100;

function targetModuleForAsset(item: CatalogSearchItem): WorkspaceModuleKey {
  switch (item.kind) {
    case "OBJECT_TYPE":
    case "SAVED_OBJECT_SET":
      return "object-explorer";
    case "INTERFACE_TYPE":
    case "ACTION_TYPE":
      return "ontology-manager";
    case "FUNCTION_TYPE":
      return "function-hosting";
    case "SKILL_TYPE":
    case "AGENT_TYPE":
      return "agent-studio";
    case "AUTOMATION":
      return "platform-monitor";
    case "EVENT_SUBSCRIPTION":
      return "developer-console";
    case "WORKSHOP_APP":
      return "workshop";
    case "PIPELINE":
    case "ICEBERG_DATASET":
      return "pipeline-builder";
    case "LIVE_REPORT":
      return "reports";
    case "MEDIA_SET":
      return "media-sets";
    case "COMPASS_FOLDER":
      return "compliance-governance";
    default:
      return "ontology-manager";
  }
}

function renderAssetKindIcon(kind: string) {
  switch (kind) {
    case "OBJECT_TYPE":
      return <Database size={14} style={{ color: "var(--er-accent)" }} className="shrink-0" aria-hidden="true" />;
    case "SKILL_TYPE":
      return <BookOpen size={14} style={{ color: "var(--er-accent)" }} className="shrink-0" aria-hidden="true" />;
    case "AGENT_TYPE":
      return <Bot size={14} style={{ color: "var(--er-accent)" }} className="shrink-0" aria-hidden="true" />;
    case "AUTOMATION":
      return <Zap size={14} style={{ color: "var(--er-warn)" }} className="shrink-0" aria-hidden="true" />;
    case "EVENT_SUBSCRIPTION":
      return <Radio size={14} style={{ color: "var(--er-ok)" }} className="shrink-0" aria-hidden="true" />;
    case "SAVED_OBJECT_SET":
      return <Bookmark size={14} style={{ color: "var(--er-accent)" }} className="shrink-0" aria-hidden="true" />;
    case "PIPELINE":
    case "ICEBERG_DATASET":
      return <Workflow size={14} style={{ color: "var(--er-text-3)" }} className="shrink-0" aria-hidden="true" />;
    default:
      return <FileText size={14} style={{ color: "var(--er-text-3)" }} className="shrink-0" aria-hidden="true" />;
  }
}

export function GlobalSearchDialog({
  open,
  onClose,
  session,
  ontologies,
  onNavigateModule,
}: GlobalSearchDialogProps) {
  const { t, i18n } = useTranslation();
  const isEn = i18n.language.startsWith("en");
  const locale = getCurrentLocale();

  const [query, setQuery] = useState("");
  const [selectedKind, setSelectedKind] = useState<string>("");
  const [assets, setAssets] = useState<CatalogSearchItem[]>([]);
  const [totalAssets, setTotalAssets] = useState<number>(0);
  const [failedKinds, setFailedKinds] = useState<string[]>([]);
  const [assetError, setAssetError] = useState<string>("");
  const [loadingAssets, setLoadingAssets] = useState<boolean>(false);
  const [hybridMode, setHybridMode] = useState<"hybrid" | "text" | "semantic">("hybrid");
  const [selectedObjectTypeFacet, setSelectedObjectTypeFacet] = useState<string>("");
  const [objectHits, setObjectHits] = useState<ObjectView[]>([]);
  const [objectTypeFacets, setObjectTypeFacets] = useState<FacetBucket[]>([]);
  const [loadingObjects, setLoadingObjects] = useState<boolean>(false);
  const inputRef = useRef<HTMLInputElement>(null);

  useEffect(() => {
    if (open) {
      window.setTimeout(() => inputRef.current?.focus(), 20);
    }
  }, [open]);

  useEffect(() => {
    if (!open) return;
    const onKey = (e: KeyboardEvent) => {
      if (e.key === "Escape") {
        e.preventDefault();
        onClose();
      }
    };
    window.addEventListener("keydown", onKey);
    return () => window.removeEventListener("keydown", onKey);
  }, [open, onClose]);

  const runCatalogSearch = useCallback(async () => {
    if (!open || !session.token) return;
    setLoadingAssets(true);
    setAssetError("");
    try {
      // Catalog asset search always queries main branch.
      const mainCfg: SessionConfig = { ...session, branch: "main", scenarioId: "" };
      const limit = selectedKind ? FILTERED_ASSET_LIMIT : UNFILTERED_ASSET_LIMIT;
      const res = await searchGlobalCatalog(mainCfg, query, {
        limit,
        kinds: selectedKind ? [selectedKind] : undefined,
      });
      setAssets(res.items ?? []);
      setTotalAssets(res.total ?? (res.items?.length ?? 0));
      setFailedKinds(res.failedKinds ?? []);
    } catch (e) {
      setAssets([]);
      setTotalAssets(0);
      setFailedKinds([]);
      setAssetError((e as Error).message || t("workspace.search.assetSearchFailed"));
    } finally {
      setLoadingAssets(false);
    }
  }, [open, session, query, selectedKind, t]);

  const runHybridObjectSearch = useCallback(async () => {
    const trimmed = query.trim();
    if (!open || !session.token || !session.ontology || trimmed.length < 2) {
      setObjectHits([]);
      setObjectTypeFacets([]);
      return;
    }
    setLoadingObjects(true);
    try {
      const res = await multiObjectHybridSearch(session, {
        query: trimmed,
        mode: hybridMode,
        highlight: true,
        pageSize: 12,
        ...(selectedObjectTypeFacet ? { objectTypes: [selectedObjectTypeFacet] } : {}),
      });
      setObjectHits(res.data ?? []);
      if (!selectedObjectTypeFacet) {
        setObjectTypeFacets(res.facets?._objectType ?? []);
      }
    } catch {
      setObjectHits([]);
    } finally {
      setLoadingObjects(false);
    }
  }, [open, session, query, hybridMode, selectedObjectTypeFacet]);

  useEffect(() => {
    if (!open) return;
    const timer = window.setTimeout(() => {
      void runCatalogSearch();
      void runHybridObjectSearch();
    }, 120);
    return () => window.clearTimeout(timer);
  }, [open, runCatalogSearch, runHybridObjectSearch]);

  const lowerQ = query.trim().toLowerCase();

  const matchedPages = useMemo(() => {
    if (selectedKind) return [];
    return WORKSPACE_MODULES.filter((mod) => {
      if (!lowerQ) return true;
      const label = t(mod.labelKey).toLowerCase();
      return label.includes(lowerQ) || mod.key.toLowerCase().includes(lowerQ);
    }).slice(0, 8);
  }, [lowerQ, selectedKind, t]);

  const matchedOntologies = useMemo(() => {
    if (selectedKind) return [];
    return ontologies.filter((ont) => {
      if (!lowerQ) return true;
      const name = resolveOntologyName(ont.apiName, ont.displayName, undefined, locale).toLowerCase();
      return name.includes(lowerQ) || ont.apiName.toLowerCase().includes(lowerQ);
    });
  }, [ontologies, lowerQ, selectedKind, locale]);

  if (!open) return null;

  const displayedLimit = selectedKind ? FILTERED_ASSET_LIMIT : UNFILTERED_ASSET_LIMIT;
  const visibleAssets = assets.slice(0, displayedLimit);
  const remainingAssets = Math.max(0, totalAssets - visibleAssets.length);
  const hasAnyResults =
    matchedPages.length > 0 || matchedOntologies.length > 0 || visibleAssets.length > 0 || objectHits.length > 0;

  return (
    <div
      role="dialog"
      aria-modal="true"
      aria-label={t("workspace.search.title")}
      data-testid="global-search-dialog"
      className="fixed inset-0 z-[85] flex items-start justify-center pt-[8vh] bg-black/40 p-4"
      onMouseDown={(e) => {
        if (e.target === e.currentTarget) onClose();
      }}
    >
      <div
        className="w-[740px] max-w-full max-h-[78vh] rounded-[6px] border flex flex-col overflow-hidden"
        style={{
          background: "var(--er-canvas)",
          borderColor: "var(--er-line)",
          boxShadow: "var(--er-shadow-overlay)",
        }}
      >
        {/* Input bar */}
        <div
          className="px-4 h-12 border-b flex items-center gap-2.5 shrink-0"
          style={{ borderColor: "var(--er-line)" }}
        >
          <Search size={16} style={{ color: "var(--er-text-3)" }} aria-hidden="true" />
          <input
            ref={inputRef}
            type="text"
            value={query}
            onChange={(e) => setQuery(e.target.value)}
            placeholder={t("workspace.search.placeholder")}
            data-testid="global-search-input"
            className="flex-1 h-8 border-0 bg-transparent text-[14px] outline-none"
            style={{ color: "var(--er-text)" }}
          />
          {query && (
            <button
              type="button"
              onClick={() => setQuery("")}
              aria-label={t("workspace.search.clearSearch")}
              className="h-6 w-6 inline-flex items-center justify-center rounded-[4px] border-0 bg-transparent cursor-pointer"
              style={{ color: "var(--er-text-3)" }}
            >
              <X size={14} />
            </button>
          )}
          <kbd
            className="px-1.5 py-0.5 rounded-[4px] border text-[11px] er-mono"
            style={{ borderColor: "var(--er-line)", color: "var(--er-text-3)" }}
          >
            Esc
          </kbd>
        </div>

        {/* Type filter strip */}
        <div
          className="px-4 py-2 border-b flex items-center gap-1.5 overflow-x-auto shrink-0"
          style={{ borderColor: "var(--er-line)", background: "var(--er-subtle)" }}
        >
          <button
            type="button"
            onClick={() => setSelectedKind("")}
            data-testid="search-kind-all"
            className="h-7 px-2.5 rounded-[4px] border text-[12px] whitespace-nowrap cursor-pointer"
            style={{
              background: selectedKind === "" ? "var(--er-accent-bg)" : "var(--er-canvas)",
              borderColor: selectedKind === "" ? "var(--er-accent)" : "var(--er-line)",
              color: selectedKind === "" ? "var(--er-accent)" : "var(--er-text-2)",
              fontWeight: selectedKind === "" ? 600 : 400,
            }}
          >
            {t("workspace.search.filterAll")}
          </button>
          {ASSET_KIND_OPTIONS.map((opt) => {
            const active = selectedKind === opt.kind;
            return (
              <button
                key={opt.kind}
                type="button"
                onClick={() => setSelectedKind(active ? "" : opt.kind)}
                data-testid={`search-kind-${opt.kind}`}
                className="h-7 px-2.5 rounded-[4px] border text-[12px] whitespace-nowrap cursor-pointer"
                style={{
                  background: active ? "var(--er-accent-bg)" : "var(--er-canvas)",
                  borderColor: active ? "var(--er-accent)" : "var(--er-line)",
                  color: active ? "var(--er-accent)" : "var(--er-text-2)",
                  fontWeight: active ? 600 : 400,
                }}
              >
                {isEn ? opt.en : opt.zh}
              </button>
            );
          })}
        </div>

        {/* Main-branch scope note + Hybrid Search Mode selector */}
        <div
          className="px-4 py-1.5 border-b text-[12px] flex items-center justify-between gap-2 shrink-0 flex-wrap"
          style={{ borderColor: "var(--er-line)", color: "var(--er-text-3)" }}
        >
          <span>{t("workspace.search.mainOnlyHint")}</span>
          <div className="flex items-center gap-1.5">
            {(["hybrid", "text", "semantic"] as const).map((m) => (
              <button
                key={m}
                type="button"
                data-testid={`global-search-mode-${m}`}
                onClick={() => setHybridMode(m)}
                className="h-6 px-2 rounded-[4px] border text-[11px] cursor-pointer"
                style={{
                  background: hybridMode === m ? "var(--er-accent-bg)" : "var(--er-canvas)",
                  borderColor: hybridMode === m ? "var(--er-accent)" : "var(--er-line)",
                  color: hybridMode === m ? "var(--er-accent)" : "var(--er-text-2)",
                  fontWeight: hybridMode === m ? 600 : 400,
                }}
              >
                {m === "hybrid"
                  ? t("workspace.search.modeHybrid")
                  : m === "text"
                    ? t("workspace.search.modeText")
                    : t("workspace.search.modeSemantic")}
              </button>
            ))}
            {(loadingAssets || loadingObjects) && (
              <span className="er-mono">{isEn ? "Searching..." : "搜索中..."}</span>
            )}
          </div>
        </div>

        {/* Results */}
        <div className="flex-1 min-h-0 overflow-y-auto p-3 flex flex-col gap-3">
          {assetError && (
            <NoticeBanner
              tone="danger"
              title={t("workspace.search.assetSearchFailed")}
              data-testid="global-search-asset-error"
              action={
                <ModernButton
                  size="sm"
                  variant="secondary"
                  onPress={() => void runCatalogSearch()}
                  data-testid="global-search-retry-btn"
                >
                  {t("workspace.search.retry")}
                </ModernButton>
              }
            >
              {assetError}
            </NoticeBanner>
          )}

          {!assetError && failedKinds.length > 0 && (
            <NoticeBanner
              tone="warn"
              action={
                <ModernButton size="sm" variant="secondary" onPress={() => void runCatalogSearch()}>
                  {t("workspace.search.retry")}
                </ModernButton>
              }
            >
              {t("workspace.search.partialFailed", { kinds: failedKinds.join(", ") })}
            </NoticeBanner>
          )}

          {(objectHits.length > 0 || objectTypeFacets.length > 0) && query.trim().length >= 2 && (
            <section data-testid="global-search-live-objects">
              <div className="px-2 pb-1 flex items-center justify-between gap-2 flex-wrap">
                <span className="text-[11px] font-semibold uppercase flex items-center gap-1" style={{ color: "var(--er-text-3)" }}>
                  <Sparkles size={11} style={{ color: "var(--er-accent)" }} aria-hidden="true" />
                  {t("workspace.search.sectionLiveObjects")} ({objectHits.length})
                </span>
                {objectTypeFacets.length > 0 && (
                  <div className="flex items-center gap-1 flex-wrap" data-testid="global-search-object-type-facets">
                    <button
                      type="button"
                      data-testid="global-search-facet-all"
                      onClick={() => setSelectedObjectTypeFacet("")}
                      className="h-5 px-2 rounded-[4px] border text-[11px] cursor-pointer"
                      style={{
                        background: !selectedObjectTypeFacet ? "var(--er-accent-bg)" : "var(--er-canvas)",
                        borderColor: !selectedObjectTypeFacet ? "var(--er-accent)" : "var(--er-line)",
                        color: !selectedObjectTypeFacet ? "var(--er-accent)" : "var(--er-text-2)",
                      }}
                    >
                      {t("workspace.search.allObjectTypesFacet")}
                    </button>
                    {objectTypeFacets.map((fb) => {
                      const active = selectedObjectTypeFacet === fb.value;
                      return (
                        <button
                          key={fb.value}
                          type="button"
                          data-testid={`global-search-facet-${fb.value}`}
                          onClick={() => setSelectedObjectTypeFacet(active ? "" : fb.value)}
                          className="h-5 px-2 rounded-[4px] border text-[11px] cursor-pointer er-mono"
                          style={{
                            background: active ? "var(--er-accent-bg)" : "var(--er-canvas)",
                            borderColor: active ? "var(--er-accent)" : "var(--er-line)",
                            color: active ? "var(--er-accent)" : "var(--er-text-2)",
                          }}
                        >
                          {fb.value} ({fb.count})
                        </button>
                      );
                    })}
                  </div>
                )}
              </div>
              <div className="flex flex-col gap-1">
                {objectHits.map((hit) => {
                  const firstHighlightEntry = hit.highlights
                    ? Object.entries(hit.highlights).find(([, arr]) => arr && arr.length > 0)
                    : undefined;
                  return (
                    <button
                      key={`${hit.type}:${hit.pk}`}
                      type="button"
                      data-testid={`global-search-hit-${hit.type}-${hit.pk}`}
                      onClick={() => {
                        onNavigateModule("object-explorer", {
                          ontology: hit.ontology || session.ontology,
                          objectType: hit.type,
                          objectPk: hit.pk,
                        });
                        onClose();
                      }}
                      className="px-2.5 py-2 rounded-[4px] border hover:bg-[var(--er-subtle)] flex flex-col gap-1 text-left cursor-pointer"
                      style={{
                        background: "var(--er-canvas)",
                        borderColor: "var(--er-line)",
                        color: "var(--er-text)",
                      }}
                    >
                      <div className="flex items-center justify-between gap-2 w-full">
                        <div className="flex items-center gap-2 min-w-0">
                          <span
                            className="px-1.5 py-0.5 rounded-[4px] text-[11px] er-mono shrink-0"
                            style={{ background: "var(--er-accent-bg)", color: "var(--er-accent)" }}
                          >
                            {hit.type}
                          </span>
                          <span className="er-mono text-[12px] font-medium truncate">{hit.pk}</span>
                        </div>
                        {typeof hit.score === "number" && (
                          <span className="er-mono text-[11px] shrink-0" style={{ color: "var(--er-text-3)" }}>
                            {hit.score.toFixed(3)}
                          </span>
                        )}
                      </div>
                      {firstHighlightEntry && (
                        <div
                          className="text-[12px] leading-snug truncate"
                          style={{ color: "var(--er-text-2)" }}
                          data-testid={`global-search-highlight-${hit.type}-${hit.pk}`}
                        >
                          <span className="er-mono text-[11px] mr-1.5" style={{ color: "var(--er-text-3)" }}>
                            {firstHighlightEntry[0]}:
                          </span>
                          {renderSafeHighlightSnippet(firstHighlightEntry[1][0])}
                        </div>
                      )}
                    </button>
                  );
                })}
              </div>
            </section>
          )}

          {matchedPages.length > 0 && (
            <section>
              <div className="px-2 pb-1 text-[11px] font-semibold uppercase" style={{ color: "var(--er-text-3)" }}>
                {t("workspace.search.sectionPages")}
              </div>
              <div className="flex flex-col gap-0.5">
                {matchedPages.map((mod) => (
                  <button
                    key={mod.key}
                    type="button"
                    onClick={() => {
                      onNavigateModule(mod.key);
                      onClose();
                    }}
                    className="h-9 px-2.5 rounded-[4px] border-0 bg-transparent hover:bg-[var(--er-subtle)] flex items-center justify-between gap-2 text-left cursor-pointer"
                    style={{ color: "var(--er-text)" }}
                  >
                    <span className="flex items-center gap-2 text-[13px] truncate">
                      <Compass size={14} style={{ color: "var(--er-text-3)" }} aria-hidden="true" />
                      <span>{t(mod.labelKey)}</span>
                    </span>
                    <ArrowRight size={13} style={{ color: "var(--er-text-3)" }} aria-hidden="true" />
                  </button>
                ))}
              </div>
            </section>
          )}

          {matchedOntologies.length > 0 && (
            <section>
              <div className="px-2 pb-1 text-[11px] font-semibold uppercase" style={{ color: "var(--er-text-3)" }}>
                {t("workspace.search.sectionOntologies")}
              </div>
              <div className="flex flex-col gap-0.5">
                {matchedOntologies.map((ont) => (
                  <button
                    key={ont.apiName}
                    type="button"
                    onClick={() => {
                      onNavigateModule("overview", { ontology: ont.apiName, branchMain: true });
                      onClose();
                    }}
                    className="h-9 px-2.5 rounded-[4px] border-0 bg-transparent hover:bg-[var(--er-subtle)] flex items-center justify-between gap-2 text-left cursor-pointer"
                    style={{ color: "var(--er-text)" }}
                  >
                    <span className="flex items-center gap-2 text-[13px] truncate">
                      <Layers size={14} style={{ color: "var(--er-accent)" }} aria-hidden="true" />
                      <span className="font-medium">
                        {resolveOntologyName(ont.apiName, ont.displayName, undefined, locale)}
                      </span>
                      <span className="er-mono text-[12px]" style={{ color: "var(--er-text-3)" }}>
                        {ont.apiName}
                      </span>
                    </span>
                    <span className="text-[11px] er-mono" style={{ color: "var(--er-text-3)" }}>
                      v{ont.activeVersion}
                    </span>
                  </button>
                ))}
              </div>
            </section>
          )}

          {visibleAssets.length > 0 && (
            <section>
              <div className="px-2 pb-1 text-[11px] font-semibold uppercase" style={{ color: "var(--er-text-3)" }}>
                {t("workspace.search.sectionAssets")} ({totalAssets})
              </div>
              <div className="flex flex-col gap-0.5">
                {visibleAssets.map((item) => {
                  const crossOntology = Boolean(item.ontology && item.ontology !== session.ontology);
                  return (
                    <button
                      key={`${item.kind}:${item.ontology}:${item.id}`}
                      type="button"
                      data-testid={`search-asset-${item.id}`}
                      onClick={() => {
                        const navObjectType =
                          item.kind === "OBJECT_TYPE"
                            ? item.apiName || item.id
                            : item.kind === "SAVED_OBJECT_SET" && item.metadata?.resultKind === "OBJECT_TYPE"
                              ? item.metadata?.resultType
                              : undefined;
                        onNavigateModule(targetModuleForAsset(item), {
                          ontology: item.ontology || session.ontology,
                          objectType: navObjectType,
                          branchMain: true,
                        });
                        onClose();
                      }}
                      className="min-h-9 px-2.5 py-1.5 rounded-[4px] border-0 bg-transparent hover:bg-[var(--er-subtle)] flex items-center justify-between gap-3 text-left cursor-pointer"
                      style={{ color: "var(--er-text)" }}
                    >
                      <div className="flex items-center gap-2 min-w-0 flex-1">
                        {renderAssetKindIcon(item.kind)}
                        <span
                          data-testid={`search-asset-kind-${item.kind}`}
                          className="px-1.5 py-0.5 rounded-[4px] text-[10px] font-medium shrink-0"
                          style={{ background: "var(--er-subtle)", color: "var(--er-text-2)" }}
                        >
                          {(() => {
                            const lbl = ASSET_KIND_LABEL_MAP.get(item.kind);
                            return lbl ? (isEn ? lbl.en : lbl.zh) : item.kind;
                          })()}
                        </span>
                        <span className="er-mono text-[12px] shrink-0" style={{ color: "var(--er-accent)" }}>
                          {item.apiName || item.id}
                        </span>
                        <span className="text-[13px] truncate">
                          {resolveOntologyName(item.apiName || item.id, item.displayName, item.i18n, locale)}
                        </span>
                      </div>
                      <div className="flex items-center gap-2 shrink-0 text-[11px]">
                        <span className="er-mono" style={{ color: "var(--er-text-3)" }}>
                          {item.ontology || "global"}
                        </span>
                        {crossOntology && (
                          <span
                            className="px-1.5 py-0.5 rounded-[4px]"
                            style={{ background: "var(--er-accent-bg)", color: "var(--er-accent)" }}
                          >
                            {t("workspace.search.jumpMainTag")}
                          </span>
                        )}
                      </div>
                    </button>
                  );
                })}
              </div>

              {remainingAssets > 0 && !selectedKind && (
                <div
                  data-testid="global-search-more-hint"
                  className="mt-2 px-3 py-2 rounded-[4px] text-[12px] text-center"
                  style={{ background: "var(--er-subtle)", color: "var(--er-text-2)" }}
                >
                  {t("workspace.search.moreHint", { count: remainingAssets })}
                </div>
              )}
            </section>
          )}

          {!loadingAssets && !hasAnyResults && !assetError && (
            <EmptyStateView
              kind="no-results"
              title={t("workspace.search.noMatchesTitle")}
              description={t("workspace.search.noMatchesDesc")}
              action={
                <ModernButton
                  variant="secondary"
                  onPress={() => {
                    setQuery("");
                    setSelectedKind("");
                  }}
                >
                  {t("workspace.search.clearSearch")}
                </ModernButton>
              }
            />
          )}
        </div>
      </div>
    </div>
  );
}
