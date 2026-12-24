import {
  BookOpen,
  Box,
  Compass,
  Database,
  FileText,
  FolderTree,
  Globe,
  Layers,
  LayoutDashboard,
  Moon,
  Search,
  Share2,
  Sparkles,
  Sun,
  Workflow,
  Zap,
} from "lucide-react";
import { useEffect, useMemo, useRef, useState } from "react";
import { useTranslation } from "react-i18next";
import { searchGlobalCatalog, type SessionConfig } from "../api";
import { Badge, Spinner, type BadgeTone } from "../design-system";
import { getCurrentLocale, setAppLocale } from "../i18n";
import { resolveOntologyName } from "../i18n/ontology";
import { IAM_PUBLIC_URL } from "../oidc";
import type { CatalogSearchItem, CompiledOntology, OntologySummary } from "../types";
import type { ConsolePageKey } from "./ConsoleShell";

export interface PaletteNavItem {
  key: ConsolePageKey;
  label: string;
  desc: string;
}

export interface GlobalCommandPaletteProps {
  open: boolean;
  onClose: () => void;
  session: SessionConfig;
  ontologies: OntologySummary[];
  compiled: CompiledOntology | null;
  navItems: PaletteNavItem[];
  theme: string;
  toggleTheme: () => void;
  onSelectPage: (page: ConsolePageKey) => void;
  onUpdateSession: (next: SessionConfig) => void;
  onQuickSelectObjectType?: (otApiName: string) => void;
}

interface PaletteEntry {
  id: string;
  section: string;
  badge: string;
  badgeTone: BadgeTone;
  title: string;
  subtitle: string;
  metaChips?: Array<{ label: string; tone?: BadgeTone }>;
  kindIcon?: string;
  run: () => void;
}

const FILTER_KINDS = [
  "",
  "OBJECT_TYPE",
  "ACTION_TYPE",
  "FUNCTION_TYPE",
  "WORKSHOP_APP",
  "PIPELINE",
  "ICEBERG_DATASET",
  "AGENT_TYPE",
  "LIVE_REPORT",
  "MEDIA_SET",
  "COMPASS_FOLDER",
] as const;

function kindBadgeTone(kind: string): BadgeTone {
  switch (kind) {
    case "OBJECT_TYPE":
    case "INTERFACE_TYPE":
      return "green";
    case "ACTION_TYPE":
    case "FUNCTION_TYPE":
      return "amber";
    case "AGENT_TYPE":
    case "WORKSHOP_APP":
      return "ai";
    case "COMPASS_FOLDER":
    case "LIVE_REPORT":
    case "MEDIA_SET":
    case "PIPELINE":
    case "ICEBERG_DATASET":
      return "blue";
    default:
      return "neutral";
  }
}

function renderKindIcon(kind?: string) {
  switch (kind) {
    case "OBJECT_TYPE":
    case "INTERFACE_TYPE":
      return <Database size={13} />;
    case "ACTION_TYPE":
      return <Zap size={13} />;
    case "FUNCTION_TYPE":
      return <Box size={13} />;
    case "WORKSHOP_APP":
      return <LayoutDashboard size={13} />;
    case "PIPELINE":
    case "ICEBERG_DATASET":
      return <Workflow size={13} />;
    case "AGENT_TYPE":
      return <Sparkles size={13} />;
    case "LIVE_REPORT":
      return <BookOpen size={13} />;
    case "MEDIA_SET":
      return <FileText size={13} />;
    case "COMPASS_FOLDER":
      return <FolderTree size={13} />;
    case "ONTOLOGY":
      return <Layers size={13} />;
    case "LANG":
      return <Globe size={13} />;
    case "THEME_LIGHT":
      return <Sun size={13} />;
    case "THEME_DARK":
      return <Moon size={13} />;
    case "PAGE":
      return <Share2 size={13} />;
    default:
      return <Compass size={13} />;
  }
}

function resolveCatalogItemTitle(item: CatalogSearchItem, locale: string): string {
  const loc = item.i18n?.[locale]?.displayName?.trim();
  if (loc) return loc;
  return item.displayName || item.apiName;
}

function resolveCatalogItemDesc(item: CatalogSearchItem, locale: string): string {
  const loc = item.i18n?.[locale]?.description?.trim();
  if (loc) return loc;
  return item.description || "";
}

export function GlobalCommandPalette({
  open,
  onClose,
  session,
  ontologies,
  compiled,
  navItems,
  theme,
  toggleTheme,
  onSelectPage,
  onUpdateSession,
  onQuickSelectObjectType,
}: GlobalCommandPaletteProps) {
  const { t } = useTranslation();
  const locale = getCurrentLocale();
  const isEn = locale === "en-US";

  const [query, setQuery] = useState("");
  const [selectedKind, setSelectedKind] = useState<string>("");
  const [catalogItems, setCatalogItems] = useState<CatalogSearchItem[]>([]);
  const [searching, setSearching] = useState(false);
  const [activeIndex, setActiveIndex] = useState(0);
  const inputRef = useRef<HTMLInputElement>(null);

  useEffect(() => {
    if (!open) return;
    setQuery("");
    setSelectedKind("");
    setActiveIndex(0);
    window.setTimeout(() => inputRef.current?.focus(), 30);
  }, [open]);

  useEffect(() => {
    if (!open || !session.token) {
      setCatalogItems([]);
      setSearching(false);
      return;
    }
    let cancelled = false;
    setSearching(true);
    const delay = query.trim() ? 160 : 0;
    const timer = window.setTimeout(() => {
      searchGlobalCatalog(session, query, {
        limit: 30,
        kinds: selectedKind ? [selectedKind] : undefined,
      })
        .then((res) => {
          if (!cancelled) {
            setCatalogItems(res.items ?? []);
          }
        })
        .catch(() => {
          if (!cancelled) {
            setCatalogItems([]);
          }
        })
        .finally(() => {
          if (!cancelled) {
            setSearching(false);
          }
        });
    }, delay);
    return () => {
      cancelled = true;
      window.clearTimeout(timer);
    };
  }, [open, session, query, selectedKind]);

  const entries = useMemo<PaletteEntry[]>(() => {
    const q = query.trim().toLowerCase();
    const list: PaletteEntry[] = [];

    // 1. Server-side security-trimmed cross-asset catalog hits.
    for (const item of catalogItems) {
      const title = resolveCatalogItemTitle(item, locale);
      const desc = resolveCatalogItemDesc(item, locale);
      const kindLabel = t(`nav.commandPaletteKind_${item.kind}`, item.kind);
      const pathText = item.pathSlugs && item.pathSlugs.length > 0 ? item.pathSlugs.join(" / ") : "";
      const subtitleParts = [
        item.ontology ? `${item.ontology} · ${item.apiName}` : item.apiName,
        pathText,
        desc,
      ].filter(Boolean);
      const metaChips: Array<{ label: string; tone?: BadgeTone }> = [];
      if (item.ontology) {
        metaChips.push({ label: item.ontology, tone: "neutral" });
      }
      if (item.classification && item.classification !== "PUBLIC" && item.classification !== "INTERNAL") {
        metaChips.push({ label: item.classification, tone: item.classification === "RESTRICTED" ? "red" : "amber" });
      }
      if (item.markings && item.markings.length > 0) {
        metaChips.push({ label: `CBAC:${item.markings[0]}${item.markings.length > 1 ? ` +${item.markings.length - 1}` : ""}`, tone: "amber" });
      }

      list.push({
        id: `catalog:${item.id}`,
        section: t("nav.commandPaletteGroupCatalog"),
        badge: kindLabel,
        badgeTone: kindBadgeTone(item.kind),
        title,
        subtitle: subtitleParts.join(" · "),
        metaChips,
        kindIcon: item.kind,
        run: () => {
          if (item.ontology && item.ontology !== session.ontology) {
            onUpdateSession({ ...session, ontology: item.ontology, branch: "main", scenarioId: "" });
          }
          if (item.kind === "OBJECT_TYPE") {
            onQuickSelectObjectType?.(item.apiName);
          }
          onSelectPage((item.targetPage as ConsolePageKey) || "overview");
        },
      });
    }

    // 2. Local Console pages, Ontology domains, and System actions (when All filter is active).
    if (!selectedKind) {
      for (const nav of navItems) {
        if (!q || nav.label.toLowerCase().includes(q) || nav.desc.toLowerCase().includes(q) || nav.key.includes(q)) {
          list.push({
            id: `page:${nav.key}`,
            section: t("nav.commandPaletteGroupPages"),
            badge: isEn ? "Page" : "页面",
            badgeTone: "blue",
            title: nav.label,
            subtitle: nav.desc,
            kindIcon: "PAGE",
            run: () => onSelectPage(nav.key),
          });
        }
      }

      for (const ont of ontologies) {
        const display = resolveOntologyName(
          ont.apiName,
          ont.displayName,
          compiled?.apiName === ont.apiName ? compiled.i18n : undefined,
          locale,
        );
        if (!q || ont.apiName.toLowerCase().includes(q) || display.toLowerCase().includes(q)) {
          list.push({
            id: `ont:${ont.apiName}`,
            section: t("nav.commandPaletteGroupOntologies"),
            badge: `v${ont.activeVersion ?? "?"}`,
            badgeTone: "ai",
            title: display,
            subtitle: isEn ? `Switch workspace domain to ${ont.apiName}` : `切换当前控制台治理域至 ${ont.apiName}`,
            kindIcon: "ONTOLOGY",
            run: () => onUpdateSession({ ...session, ontology: ont.apiName, scenarioId: "" }),
          });
        }
      }

      if (!q || "language lang 中文 english 切换语言".includes(q)) {
        list.push({
          id: "cmd:lang",
          section: t("nav.commandPaletteGroupSystem"),
          badge: isEn ? "中文" : "EN",
          badgeTone: "blue",
          title: isEn ? "Switch Language to 简体中文" : "切换界面语言至 English (en-US)",
          subtitle: isEn ? "Live bilingual toggle for console & ontology metadata" : "实时切换控制台与本体元数据语言并同步后端请求头",
          kindIcon: "LANG",
          run: () => setAppLocale(isEn ? "zh-CN" : "en-US"),
        });
      }

      if (!q || "深色浅色主题theme dark light".includes(q)) {
        list.push({
          id: "cmd:theme",
          section: t("nav.commandPaletteGroupSystem"),
          badge: isEn ? "Theme" : "主题",
          badgeTone: "neutral",
          title:
            theme === "dark"
              ? isEn
                ? "Switch to Light Theme"
                : "切换至浅色主题"
              : isEn
                ? "Switch to Dark Theme"
                : "切换至深色主题",
          subtitle: isEn ? "Toggle console appearance and remember preference" : "实时切换控制台视觉主题并记住偏好",
          kindIcon: theme === "dark" ? "THEME_LIGHT" : "THEME_DARK",
          run: toggleTheme,
        });
      }

      if (!q || "sso iam 账户登录8087 account".includes(q)) {
        list.push({
          id: "cmd:sso",
          section: t("nav.commandPaletteGroupSystem"),
          badge: "SSO",
          badgeTone: "amber",
          title: `${t("nav.accountCenter")} (:8087)`,
          subtitle: isEn ? "Manage OIDC sessions, TOTP MFA, and Personal Access Tokens" : "管理 OIDC 会话、多因素认证与个人访问令牌",
          run: () => window.open(`${IAM_PUBLIC_URL}/account?lang=${locale}`, "_blank", "noopener,noreferrer"),
        });
      }
    }

    return list.slice(0, 36);
  }, [
    catalogItems,
    query,
    selectedKind,
    navItems,
    ontologies,
    compiled,
    session,
    theme,
    toggleTheme,
    onSelectPage,
    onUpdateSession,
    onQuickSelectObjectType,
    t,
    locale,
    isEn,
  ]);

  useEffect(() => {
    setActiveIndex(0);
  }, [query, selectedKind, catalogItems.length]);

  if (!open) return null;

  const executeEntry = (entry: PaletteEntry | undefined) => {
    if (!entry) return;
    onClose();
    entry.run();
  };

  return (
    <div
      data-testid="global-command-palette"
      className="fixed inset-0 z-[70] flex items-start justify-center pt-[9vh] px-4"
      style={{ background: "rgba(15, 23, 42, 0.38)", backdropFilter: "blur(3px)" }}
      onClick={(e) => {
        if (e.target === e.currentTarget) onClose();
      }}
    >
      <div
        className="w-[680px] max-w-full rounded-xl border overflow-hidden flex flex-col"
        style={{
          background: "var(--bg-surface)",
          borderColor: "var(--border-subtle)",
          boxShadow: "var(--shadow-lg)",
        }}
      >
        {/* Search Input Row */}
        <div className="flex items-center gap-2.5 px-4 py-3" style={{ borderBottom: "1px solid var(--border-subtle)" }}>
          <Search size={16} style={{ color: "var(--accent)" }} className="shrink-0" />
          <input
            ref={inputRef}
            data-testid="cmdk-input"
            value={query}
            onChange={(e) => setQuery(e.target.value)}
            onKeyDown={(e) => {
              if (e.key === "ArrowDown") {
                e.preventDefault();
                setActiveIndex((prev) => (entries.length === 0 ? 0 : (prev + 1) % entries.length));
              } else if (e.key === "ArrowUp") {
                e.preventDefault();
                setActiveIndex((prev) => (entries.length === 0 ? 0 : (prev - 1 + entries.length) % entries.length));
              } else if (e.key === "Enter") {
                e.preventDefault();
                executeEntry(entries[activeIndex] ?? entries[0]);
              } else if (e.key === "Escape") {
                e.preventDefault();
                onClose();
              }
            }}
            placeholder={t("nav.commandPlaceholder")}
            className="flex-1 bg-transparent border-0 outline-none text-[14px]"
            style={{ color: "var(--text-primary)" }}
          />
          {searching && <Spinner />}
          <button
            type="button"
            onClick={onClose}
            className="rounded border px-1.5 py-0.5 text-[10.5px] font-mono-num cursor-pointer shrink-0"
            style={{ borderColor: "var(--border-subtle)", color: "var(--text-muted)" }}
          >
            ESC
          </button>
        </div>

        {/* Asset Kind Filter Pills */}
        <div
          data-testid="cmdk-kind-filter"
          className="flex items-center gap-1.5 px-3.5 py-2 overflow-x-auto"
          style={{ borderBottom: "1px solid var(--border-subtle)", background: "var(--bg-surface-muted)" }}
        >
          {FILTER_KINDS.map((kind) => {
            const active = selectedKind === kind;
            const label = kind === "" ? t("nav.commandPaletteAllKinds") : t(`nav.commandPaletteKind_${kind}`, kind);
            return (
              <button
                key={kind || "ALL"}
                type="button"
                data-testid={`cmdk-filter-${kind || "ALL"}`}
                onClick={() => setSelectedKind(kind)}
                className="rounded-full px-2.5 py-0.5 text-[11px] font-medium whitespace-nowrap cursor-pointer border transition-colors"
                style={
                  active
                    ? {
                        background: "var(--accent)",
                        color: "#fff",
                        borderColor: "var(--accent)",
                      }
                    : {
                        background: "var(--bg-surface)",
                        color: "var(--text-secondary)",
                        borderColor: "var(--border-subtle)",
                      }
                }
              >
                {label}
              </button>
            );
          })}
        </div>

        {/* Results List */}
        <div data-testid="cmdk-results" className="max-h-[410px] overflow-y-auto p-2 flex flex-col gap-0.5">
          {searching && entries.length === 0 ? (
            <div className="py-10 text-center">
              <Spinner label={t("nav.commandPaletteSearching")} />
            </div>
          ) : entries.length === 0 ? (
            <div className="py-10 text-center text-[12.5px]" style={{ color: "var(--text-muted)" }}>
              {t("nav.commandEmpty")}
            </div>
          ) : (
            entries.map((entry, idx) => {
              const showSectionHeader = idx === 0 || entries[idx - 1].section !== entry.section;
              const isSelected = idx === activeIndex;
              return (
                <div key={entry.id}>
                  {showSectionHeader && (
                    <div
                      className="px-2.5 pt-2 pb-1 text-[10.5px] font-semibold uppercase tracking-wide"
                      style={{ color: "var(--text-faint)" }}
                    >
                      {entry.section}
                    </div>
                  )}
                  <button
                    type="button"
                    data-testid={`cmdk-item-${entry.id}`}
                    onMouseEnter={() => setActiveIndex(idx)}
                    onClick={() => executeEntry(entry)}
                    className="flex items-center gap-2.5 w-full rounded-[8px] px-3 py-2 text-left cursor-pointer border-0 transition-colors"
                    style={{
                      background: isSelected ? "var(--accent-soft)" : "transparent",
                      color: isSelected ? "var(--accent-text)" : "var(--text-primary)",
                    }}
                  >
                    <span className="shrink-0" style={{ color: isSelected ? "var(--accent)" : "var(--text-muted)" }}>
                      {renderKindIcon(entry.kindIcon)}
                    </span>
                    <Badge tone={entry.badgeTone} mono className="shrink-0 text-[10.5px]">
                      {entry.badge}
                    </Badge>
                    <span className="font-semibold text-[13px] shrink-0 max-w-[210px] truncate">{entry.title}</span>
                    <span className="text-[11.5px] truncate flex-1 min-w-0" style={{ color: "var(--text-muted)" }}>
                      {entry.subtitle}
                    </span>
                    {entry.metaChips && entry.metaChips.length > 0 && (
                      <div className="hidden sm:flex items-center gap-1 shrink-0">
                        {entry.metaChips.map((chip) => (
                          <Badge key={chip.label} tone={chip.tone ?? "neutral"} mono className="text-[10px] px-1.5 py-0">
                            {chip.label}
                          </Badge>
                        ))}
                      </div>
                    )}
                  </button>
                </div>
              );
            })
          )}
        </div>

        {/* Footer Hint */}
        <div
          className="px-4 py-2 flex items-center justify-between gap-2 text-[11px]"
          style={{
            background: "var(--bg-surface-muted)",
            borderTop: "1px solid var(--border-subtle)",
            color: "var(--text-muted)",
          }}
        >
          <span className="truncate">{t("nav.commandPaletteSubtitle")}</span>
          <span className="font-mono-num shrink-0">{t("nav.commandPaletteNavHint")}</span>
        </div>
      </div>
    </div>
  );
}
