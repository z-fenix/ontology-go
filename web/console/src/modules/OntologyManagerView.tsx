import {
  ArrowRight,
  Box,
  Database,
  FileCode2,
  GitBranch,
  GitCompare,
  Hash,
  KeyRound,
  Layers,
  Link2,
  Search,
  ShieldCheck,
  Sparkles,
  Workflow,
  Zap,
} from "lucide-react";
import { useCallback, useEffect, useMemo, useState } from "react";
import { useTranslation } from "react-i18next";
import {
  aggregateInterface,
  diffBranch,
  diffVersions,
  getFederationDependencies,
  listBranches,
  listCodeRules,
  listMigrations,
  listVersions,
  searchInterface,
  type SessionConfig,
} from "../api";
import { AssetUsageAndSunsetPanel } from "../components/AssetUsageAndSunsetPanel";
import { CodeRuleInspector } from "../components/CodeRuleInspector";
import { GovernanceLineageHealthPanel } from "../components/GovernanceLineageHealthPanel";
import { MigrationBackfillJobsCard } from "../components/MigrationBackfillJobsCard";
import { OntologyTopologyGraph } from "../components/OntologyTopologyGraph";
import { StateMachineContractCard } from "../components/StateMachineCard";
import { StorageReclaimModal } from "../components/StorageReclaimModal";
import { StorageReconcileModal } from "../components/StorageReconcileModal";
import {
  Badge,
  Button,
  Callout,
  Card,
  CardBody,
  CardHeader,
  Drawer,
  EmptyState,
  Input,
  SegmentedControl,
  Select,
  type BadgeTone,
} from "../design-system";
import { getCurrentLocale } from "../i18n";
import {
  resolveDescription,
  resolveEnumLabel,
  resolveLabel,
  resolveOntologyName,
  resolveSensitivityLabel,
  translateApiError,
} from "../i18n/ontology";
import type {
  AppliedMigration,
  BranchRecord,
  CodeRuleView,
  CompiledOntology,
  FederationDependenciesResponse,
  ObjectView,
  Property,
  SpecChange,
  VersionDiffResult,
  VersionRecord,
} from "../types";

type AssetKind = "object" | "codeRule" | "link" | "action" | "function" | "agent" | "interface" | "automation" | "connector";

interface SelectedAsset {
  kind: AssetKind;
  id: string;
}

interface OntologyManagerViewProps {
  ontology: CompiledOntology;
  session: SessionConfig;
  onExploreType?: (objectType: string) => void;
}

function formatTypeRef(p: Property): string {
  const t = p.type;
  if (!t) return "unknown";
  if (t.base === "array" && t.elem) return `array<${t.elem.base}>`;
  if (t.base === "vector" && t.dim) return `vector(${t.dim})`;
  if (t.base === "decimal" && t.precision) return `decimal(${t.precision},${t.scale ?? 0})`;
  return t.base;
}

function sensitivityTone(s?: string): BadgeTone {
  switch (s) {
    case "RESTRICTED":
      return "red";
    case "CONFIDENTIAL":
      return "amber";
    case "INTERNAL":
      return "blue";
    default:
      return "neutral";
  }
}

export function OntologyManagerView({ ontology, session, onExploreType }: OntologyManagerViewProps) {
  const { t } = useTranslation();
  const locale = getCurrentLocale();
  const isEn = locale === "en-US";

  const objectTypes = useMemo(() => {
    const all = Object.values(ontology.objectTypes ?? {});
    return [...all].sort((a, b) => {
      const aScore = (a.virtual ? 2 : 0) + (a.apiName.endsWith("Log") ? 1 : 0);
      const bScore = (b.virtual ? 2 : 0) + (b.apiName.endsWith("Log") ? 1 : 0);
      return aScore - bScore || a.apiName.localeCompare(b.apiName);
    });
  }, [ontology]);
  const linkTypes = useMemo(() => Object.values(ontology.linkTypes ?? {}).filter((l) => !l.virtual), [ontology]);
  const actionTypes = useMemo(() => Object.values(ontology.actionTypes ?? {}), [ontology]);
  const functionTypes = useMemo(() => Object.values(ontology.functionTypes ?? {}), [ontology]);
  const agentTypes = useMemo(
    () => Object.values(ontology.agentTypes ?? {}).sort((a, b) => a.apiName.localeCompare(b.apiName)),
    [ontology],
  );
  const interfaceTypes = useMemo(() => Object.values(ontology.interfaceTypes ?? {}), [ontology]);
  const automations = useMemo(() => Object.values(ontology.automations ?? {}), [ontology]);
  const connectors = useMemo(() => Object.entries(ontology.connectors ?? {}), [ontology]);

  const [search, setSearch] = useState("");
  const [hideVirtualLogs, setHideVirtualLogs] = useState(true);
  const [selected, setSelected] = useState<SelectedAsset>(() => ({
    kind: "object",
    id: objectTypes[0]?.apiName ?? "",
  }));
  const [viewMode, setViewMode] = useState<"contract" | "er" | "lineage" | "health" | "federation" | "usage">("contract");
  const [reclaimModalOpen, setReclaimModalOpen] = useState(false);
  const [reconcileModalOpen, setReconcileModalOpen] = useState(false);
  const [federationDeps, setFederationDeps] = useState<FederationDependenciesResponse | null>(null);
  const [federationLoading, setFederationLoading] = useState(false);
  const [fedIfaceName, setFedIfaceName] = useState("");
  const [fedIncludeFederated, setFedIncludeFederated] = useState(true);
  const [fedTargetBranch, setFedTargetBranch] = useState("");
  const [fedPolyRows, setFedPolyRows] = useState<ObjectView[]>([]);
  const [fedPolyCount, setFedPolyCount] = useState<number | null>(null);
  const [fedPolyLoading, setFedPolyLoading] = useState(false);
  const [fedPolyErr, setFedPolyErr] = useState("");
  const [fedPolyRan, setFedPolyRan] = useState(false);

  const availableFedIfaces = useMemo(() => {
    const names = new Set<string>(Object.keys(ontology.interfaceTypes ?? {}));
    for (const n of federationDeps?.exports?.interfaceTypes ?? []) names.add(n);
    return Array.from(names).sort();
  }, [ontology.interfaceTypes, federationDeps?.exports?.interfaceTypes]);

  useEffect(() => {
    if (availableFedIfaces.length > 0 && (!fedIfaceName || !availableFedIfaces.includes(fedIfaceName))) {
      setFedIfaceName(availableFedIfaces[0]);
    }
  }, [availableFedIfaces, fedIfaceName]);

  const runFederatedInterfaceQuery = useCallback(async () => {
    if (!fedIfaceName) return;
    setFedPolyLoading(true);
    setFedPolyErr("");
    setFedPolyRan(true);
    try {
      const opts = fedTargetBranch.trim() ? { targetBranch: fedTargetBranch.trim() } : undefined;
      const [page, agg] = await Promise.all([
        searchInterface(session, fedIfaceName, { pageSize: 20, includeFederated: fedIncludeFederated }, opts),
        aggregateInterface(
          session,
          fedIfaceName,
          { metrics: [{ op: "count", name: "count" }], includeFederated: fedIncludeFederated },
          opts,
        ).catch(() => null),
      ]);
      setFedPolyRows(page.data ?? []);
      const rawCnt = agg?.groups?.[0]?.metrics?.count;
      setFedPolyCount(typeof rawCnt === "number" ? rawCnt : (page.data ?? []).length);
    } catch (e) {
      setFedPolyErr(translateApiError(e, t));
      setFedPolyRows([]);
      setFedPolyCount(null);
    } finally {
      setFedPolyLoading(false);
    }
  }, [fedIfaceName, fedIncludeFederated, fedTargetBranch, session, t]);

  const [codeRules, setCodeRules] = useState<CodeRuleView[]>([]);
  const [drawerOpen, setDrawerOpen] = useState(false);
  const [drawerTab, setDrawerTab] = useState<"diff" | "yaml" | "migrations">("diff");
  const [versions, setVersions] = useState<VersionRecord[]>([]);
  const [branches, setBranches] = useState<BranchRecord[]>([]);
  const [migrations, setMigrations] = useState<AppliedMigration[]>([]);
  const [baseVer, setBaseVer] = useState<number>(Math.max(1, ontology.version - 1));
  const [targetVer, setTargetVer] = useState<number>(ontology.version);
  const [diffRes, setDiffRes] = useState<VersionDiffResult | null>(null);
  const [selectedBranch, setSelectedBranch] = useState<string>("");
  const [branchChanges, setBranchChanges] = useState<SpecChange[] | null>(null);
  const [diffErr, setDiffErr] = useState<string>("");

  // Fallback synthesis of CodeRuleView from compiled ontology while /code-rules loads
  const mergedCodeRules = useMemo<CodeRuleView[]>(() => {
    if (codeRules.length > 0) return codeRules;
    const fromSpec = Object.values(ontology.codeRules ?? {});
    return fromSpec.map((cr) => ({
      ...cr,
      ontology: ontology.apiName,
      enabled: cr.enabled !== false,
      source: "spec",
      usedBy: [],
      watermarks: [],
    }));
  }, [codeRules, ontology]);

  const loadCodeRules = useCallback(async () => {
    try {
      const res = await listCodeRules(session);
      setCodeRules(res.codeRules);
    } catch {
      setCodeRules([]);
    }
  }, [session.ontology, session.token, session.actor, session.groups]);

  useEffect(() => {
    const firstOT = objectTypes[0]?.apiName ?? "";
    setSelected({ kind: "object", id: firstOT });
    setTargetVer(ontology.version);
    setBaseVer(Math.max(1, ontology.version - 1));
  }, [ontology.apiName, ontology.version, objectTypes]);

  useEffect(() => {
    let cancelled = false;
    setFederationLoading(true);
    void (async () => {
      try {
        const [v, b, m, cr, fed] = await Promise.all([
          listVersions(session).catch(() => []),
          listBranches(session).catch(() => []),
          listMigrations(session).catch(() => []),
          listCodeRules(session).catch(() => ({ codeRules: [], watermarks: [] })),
          getFederationDependencies(session).catch(() => null),
        ]);
        if (cancelled) return;
        setVersions(v);
        setBranches(b);
        setMigrations(m);
        setCodeRules(cr.codeRules);
        setFederationDeps(fed);
      } catch {
        // ignore optional metadata endpoints
      } finally {
        if (!cancelled) setFederationLoading(false);
      }
    })();
    return () => {
      cancelled = true;
    };
  }, [session.ontology, session.token]);

  const runVersionDiff = async (fromV: number, toV: number) => {
    setDiffErr("");
    setBranchChanges(null);
    try {
      const res = await diffVersions(session, toV, fromV);
      setDiffRes(res);
    } catch (e) {
      setDiffErr(translateApiError(e, t));
      setDiffRes(null);
    }
  };

  const runBranchDiff = async (br: string) => {
    setSelectedBranch(br);
    setDiffErr("");
    setDiffRes(null);
    try {
      const ch = await diffBranch(session, br);
      setBranchChanges(ch);
    } catch (e) {
      setDiffErr(translateApiError(e, t));
      setBranchChanges(null);
    }
  };

  const openGitOpsDrawer = () => {
    setDrawerOpen(true);
    if (versions.length >= 2 && !diffRes && !branchChanges) {
      void runVersionDiff(Math.max(1, ontology.version - 1), ontology.version);
    }
  };

  const q = search.trim().toLowerCase();
  const matches = (name: string, display?: string) =>
    !q || name.toLowerCase().includes(q) || (display || "").toLowerCase().includes(q);

  const visibleObjectTypes = objectTypes.filter((o) => (!hideVirtualLogs || !o.virtual) && matches(o.apiName, resolveLabel(o, locale)));
  const virtualLogCount = objectTypes.filter((o) => Boolean(o.virtual)).length;
  const filteredCodeRules = mergedCodeRules.filter((r) => matches(r.apiName, resolveLabel(r, locale)));
  const filteredLinks = linkTypes.filter((l) => matches(l.apiName, resolveLabel(l, locale)));
  const filteredActions = actionTypes.filter((a) => matches(a.apiName, resolveLabel(a, locale)));
  const filteredFunctions = functionTypes.filter((f) => matches(f.apiName, resolveLabel(f, locale)));
  const filteredAgentTypes = agentTypes.filter((ag) => matches(ag.apiName, resolveLabel(ag, locale)));
  const filteredInterfaces = interfaceTypes.filter((i) => matches(i.apiName, resolveLabel(i, locale)));
  const filteredAutomations = automations.filter((a) => matches(a.apiName, resolveLabel(a, locale)));

  const currentOT = selected.kind === "object" ? ontology.objectTypes[selected.id] ?? objectTypes[0] : null;
  const currentCodeRule = selected.kind === "codeRule" ? mergedCodeRules.find((r) => r.apiName === selected.id) ?? null : null;
  const currentLink = selected.kind === "link" ? ontology.linkTypes[selected.id] : null;
  const currentAction = selected.kind === "action" ? ontology.actionTypes[selected.id] : null;
  const currentFunction = selected.kind === "function" ? ontology.functionTypes?.[selected.id] : null;
  const currentAgent = selected.kind === "agent" ? ontology.agentTypes?.[selected.id] : null;
  const currentInterface = selected.kind === "interface" ? ontology.interfaceTypes?.[selected.id] : null;
  const currentAutomation = selected.kind === "automation" ? ontology.automations?.[selected.id] : null;
  const currentConnector = selected.kind === "connector" ? ontology.connectors?.[selected.id] : null;

  const relatedLinks = useMemo(() => {
    if (!currentOT) return [];
    return linkTypes.filter(
      (l) => l.from.objectType === currentOT.apiName || (!l.targetOntology && l.to.objectType === currentOT.apiName),
    );
  }, [currentOT, linkTypes]);

  const relatedActions = useMemo(() => {
    if (!currentOT) return [];
    return actionTypes.filter(
      (a) =>
        Object.values(a.parameters ?? {}).some((p) => p.type.objectType === currentOT.apiName) ||
        (a.rules ?? []).some((r) => (r as { objectType?: string }).objectType === currentOT.apiName),
    );
  }, [currentOT, actionTypes]);

  const renderTreeBtn = (kind: AssetKind, id: string, label: string, sub?: string, prefix?: string, prefixColor?: string) => {
    const active = selected.kind === kind && selected.id === id;
    return (
      <button
        key={`${kind}:${id}`}
        type="button"
        onClick={() => {
          setSelected({ kind, id });
          if (kind !== "object") setViewMode("contract");
        }}
        className="flex items-center gap-2 w-full rounded-[6px] px-2.5 py-1.5 text-[12.5px] text-left cursor-pointer transition-colors"
        style={
          active
            ? { background: "var(--accent-soft)", color: "var(--accent-text)", fontWeight: 600 }
            : { background: "transparent", color: "var(--text-secondary)", fontWeight: 500 }
        }
        title={sub ? `${label} (${sub})` : label}
      >
        <span className="font-mono-num text-[11px] shrink-0" style={{ color: active ? "var(--accent)" : prefixColor || "var(--text-faint)" }}>
          {prefix ?? (active ? "●" : "○")}
        </span>
        <span className="truncate text-[12.5px]">{label}</span>
        {sub && sub !== label && (
          <span className="ml-auto font-mono-num text-[10.5px] truncate max-w-[82px]" style={{ color: "var(--text-faint)" }}>
            {sub}
          </span>
        )}
      </button>
    );
  };

  const activeHeading = currentOT
    ? resolveLabel(currentOT, locale, currentOT.apiName)
    : currentCodeRule
      ? resolveLabel(currentCodeRule, locale, currentCodeRule.apiName)
      : currentLink
        ? resolveLabel(currentLink, locale, currentLink.apiName)
        : currentAction
          ? resolveLabel(currentAction, locale, currentAction.apiName)
          : currentFunction
            ? resolveLabel(currentFunction, locale, currentFunction.apiName)
            : currentAgent
              ? resolveLabel(currentAgent, locale, currentAgent.apiName)
              : currentInterface
                ? resolveLabel(currentInterface, locale, currentInterface.apiName)
              : currentAutomation
                ? resolveLabel(currentAutomation, locale, currentAutomation.apiName)
                : selected.id || resolveOntologyName(ontology.apiName, ontology.displayName, ontology.i18n, locale);

  return (
    <div className="flex flex-1 min-h-0 overflow-hidden">
      {/* LEFT ASSET TREE */}
      <aside
        className="w-[260px] shrink-0 flex flex-col overflow-hidden"
        style={{ background: "var(--bg-surface)", borderRight: "1px solid var(--border-subtle)" }}
      >
        <div className="p-3 shrink-0" style={{ borderBottom: "1px solid var(--border-subtle)" }}>
          <div className="relative">
            <Search size={13} className="absolute left-2.5 top-2.5" style={{ color: "var(--text-muted)" }} />
            <Input
              value={search}
              onChange={(e) => setSearch(e.target.value)}
              placeholder={t("ontology.searchAssets")}
              className="w-full pl-8"
            />
          </div>
        </div>

        <div className="flex-1 overflow-y-auto p-2 flex flex-col gap-3">
          {/* Object Types */}
          <div>
            <div className="flex items-center justify-between px-2 py-1 text-[11px] font-semibold" style={{ color: "var(--text-faint)" }}>
              <span>{t("ontology.groupObjects")}</span>
              <div className="flex items-center gap-1.5">
                {virtualLogCount > 0 && (
                  <button
                    type="button"
                    onClick={() => setHideVirtualLogs((v) => !v)}
                    className="text-[10px] underline cursor-pointer bg-transparent border-0"
                    style={{ color: "var(--accent-text)" }}
                  >
                    {hideVirtualLogs ? `+${virtualLogCount} ${isEn ? "Logs" : "日志"}` : isEn ? "Hide Logs" : "隐藏日志"}
                  </button>
                )}
                <span className="font-mono-num">{visibleObjectTypes.length}</span>
              </div>
            </div>
            {visibleObjectTypes.map((o) => renderTreeBtn("object", o.apiName, resolveLabel(o, locale, o.apiName), o.apiName))}
          </div>

          {/* Business Code Rules & Serial Sequences */}
          <div>
            <div className="flex items-center justify-between px-2 py-1 text-[11px] font-semibold" style={{ color: "var(--text-faint)" }}>
              <span>{t("ontology.groupCodeRules")}</span>
              <span className="font-mono-num">{filteredCodeRules.length}</span>
            </div>
            {filteredCodeRules.length === 0 ? (
              <div className="px-2.5 py-1 text-[11.5px]" style={{ color: "var(--text-faint)" }}>
                {t("ontology.noCodeRules")}
              </div>
            ) : (
              filteredCodeRules.map((r) => renderTreeBtn("codeRule", r.apiName, resolveLabel(r, locale, r.apiName), r.apiName, "#", "var(--accent)"))
            )}
          </div>

          {/* Link Types */}
          <div>
            <div className="flex items-center justify-between px-2 py-1 text-[11px] font-semibold" style={{ color: "var(--text-faint)" }}>
              <span>{t("ontology.groupLinks")}</span>
              <span className="font-mono-num">{filteredLinks.length}</span>
            </div>
            {filteredLinks.map((l) => renderTreeBtn("link", l.apiName, resolveLabel(l, locale, l.apiName), l.apiName, "↔"))}
          </div>

          {/* Action Types */}
          <div>
            <div className="flex items-center justify-between px-2 py-1 text-[11px] font-semibold" style={{ color: "var(--text-faint)" }}>
              <span>{t("ontology.groupActions")}</span>
              <span className="font-mono-num">{filteredActions.length}</span>
            </div>
            {filteredActions.map((a) => renderTreeBtn("action", a.apiName, resolveLabel(a, locale, a.apiName), a.apiName, "⚡", "var(--warning)"))}
          </div>

          {filteredFunctions.length > 0 && (
            <div>
              <div className="flex items-center justify-between px-2 py-1 text-[11px] font-semibold" style={{ color: "var(--text-faint)" }}>
                <span>{t("ontology.groupFunctions")}</span>
                <span className="font-mono-num">{filteredFunctions.length}</span>
              </div>
              {filteredFunctions.map((f) => renderTreeBtn("function", f.apiName, resolveLabel(f, locale, f.apiName), f.apiName, "ƒ", "var(--ai)"))}
            </div>
          )}

          {filteredAgentTypes.length > 0 && (
            <div>
              <div className="flex items-center justify-between px-2 py-1 text-[11px] font-semibold" style={{ color: "var(--text-faint)" }}>
                <span>{t("agentPlatform.groupAgentTypes")}</span>
                <span className="font-mono-num">{filteredAgentTypes.length}</span>
              </div>
              {filteredAgentTypes.map((ag) =>
                renderTreeBtn("agent", ag.apiName, resolveLabel(ag, locale, ag.apiName), ag.apiName, "◈", "var(--ai)"),
              )}
            </div>
          )}

          {filteredInterfaces.length > 0 && (
            <div>
              <div className="flex items-center justify-between px-2 py-1 text-[11px] font-semibold" style={{ color: "var(--text-faint)" }}>
                <span>{t("ontology.groupInterfaces")}</span>
                <span className="font-mono-num">{filteredInterfaces.length}</span>
              </div>
              {filteredInterfaces.map((i) => renderTreeBtn("interface", i.apiName, resolveLabel(i, locale, i.apiName), i.apiName, "◇"))}
            </div>
          )}

          {(filteredAutomations.length > 0 || connectors.length > 0) && (
            <div>
              <div className="flex items-center justify-between px-2 py-1 text-[11px] font-semibold" style={{ color: "var(--text-faint)" }}>
                <span>{t("ontology.groupAutomations")}</span>
                <span className="font-mono-num">{filteredAutomations.length + connectors.length}</span>
              </div>
              {filteredAutomations.map((a) =>
                renderTreeBtn("automation", a.apiName, resolveLabel(a, locale, a.apiName), a.enabled ? t("common.enabled") : t("common.disabled"), "⚙"),
              )}
              {connectors.map(([name, c]) => renderTreeBtn("connector", name, name, c.kind, "⛁"))}
            </div>
          )}

          <div>
            <div className="flex items-center justify-between px-2 py-1 text-[11px] font-semibold" style={{ color: "var(--text-faint)" }}>
              <span>{t("ontology.tabBranches")}</span>
              <span className="font-mono-num">{branches.length + 1}</span>
            </div>
            <button
              type="button"
              onClick={openGitOpsDrawer}
              className="flex items-center gap-2 w-full rounded-[6px] px-2.5 py-1.5 text-[12px] font-mono-num text-left cursor-pointer"
              style={{ color: "var(--text-secondary)" }}
            >
              <span style={{ color: "var(--success)" }}>●</span>
              <span className="truncate">
                main (v{ontology.version} · {isEn ? "Active" : "已发布"})
              </span>
            </button>
            {branches.map((br) => (
              <button
                key={br.name}
                type="button"
                onClick={() => {
                  setDrawerOpen(true);
                  setDrawerTab("diff");
                  void runBranchDiff(br.name);
                }}
                className="flex items-center gap-2 w-full rounded-[6px] px-2.5 py-1.5 text-[12px] font-mono-num text-left cursor-pointer"
                style={{ color: "var(--text-secondary)" }}
              >
                <span style={{ color: "var(--accent)" }}>⎇</span>
                <span className="truncate">{br.name}</span>
                <span className="ml-auto text-[10px]" style={{ color: "var(--text-faint)" }}>
                  {br.status}
                </span>
              </button>
            ))}
          </div>
        </div>
      </aside>

      {/* RIGHT WORKSPACE */}
      <div className="flex-1 min-w-0 overflow-y-auto px-6 py-5 flex flex-col gap-4">
        <div className="flex items-center justify-between gap-3 flex-wrap">
          <div className="min-w-0">
            <div className="flex items-center gap-2 flex-wrap">
              <h1 className="text-[17px] font-bold m-0">{activeHeading}</h1>
              {currentOT && <Badge tone="blue" mono>{currentOT.apiName}</Badge>}
              {currentOT?.status && currentOT.status !== "ACTIVE" && (
                <Badge tone={currentOT.status === "DEPRECATED" ? "red" : "amber"}>
                  {currentOT.status === "DEPRECATED"
                    ? t("semanticLifecycle.statusDeprecated")
                    : t("semanticLifecycle.statusExperimental")}
                </Badge>
              )}
              {currentOT?.sunsetAt && (
                <Badge tone="amber" mono>
                  {t("semanticLifecycle.sunsetAtBadge", { date: currentOT.sunsetAt.slice(0, 10) })}
                </Badge>
              )}
              {currentOT?.primaryKeyStrategy && currentOT.primaryKeyStrategy.strategy !== "manual" && (
                <Badge tone="amber">
                  <KeyRound size={11} />
                  {t(`ontology.pkStrategy_${currentOT.primaryKeyStrategy.strategy}`, {
                    defaultValue: currentOT.primaryKeyStrategy.strategy,
                  })}
                </Badge>
              )}
              {currentOT?.authz?.fgaType && <Badge tone="green" mono>OpenFGA: {currentOT.authz.fgaType}</Badge>}
              {currentOT && Object.values(currentOT.properties ?? {}).some((p) => p.type?.base === "geopoint" || p.type?.base === "geoshape") && (
                <Badge tone="neutral" mono>
                  {Object.values(currentOT.properties ?? {}).some((p) => p.type?.base === "geoshape")
                    ? t("semanticLifecycle.geoshapeBadge")
                    : "PostGIS"}
                </Badge>
              )}
              {currentOT?.retention && (
                <Badge tone="amber">
                  {t("semanticLifecycle.retentionSummary", {
                    days: currentOT.retention.ttlDays,
                    dataset: currentOT.retention.archiveDataset,
                    mode:
                      currentOT.retention.mode === "HARD_DELETE"
                        ? t("semanticLifecycle.retentionModeHard")
                        : t("semanticLifecycle.retentionModeSoft"),
                  })}
                </Badge>
              )}
              {currentOT?.virtual && (
                <Badge tone="ai">
                  {isEn ? "Virtual" : "虚拟对象"} ({currentOT.virtual.kind})
                </Badge>
              )}
            </div>
            <div className="text-[12px] mt-1 truncate" style={{ color: "var(--text-muted)" }}>
              {currentOT ? (
                <>
                  {resolveDescription(currentOT, locale) ? `${resolveDescription(currentOT, locale)} · ` : ""}
                  <span className="font-mono-num">
                    PK: {currentOT.primaryKey}
                    {currentOT.datasource
                      ? currentOT.datasource.dataset
                        ? ` · [VIRTUAL · Iceberg] dataset:${currentOT.datasource.dataset}${currentOT.datasource.datasetBranch ? `@${currentOT.datasource.datasetBranch}` : ""}`
                        : ` · ${currentOT.datasource.mode === "VIRTUAL" ? "[VIRTUAL] " : ""}${currentOT.datasource.connector || ""}.${currentOT.datasource.table || currentOT.datasource.endpoint || ""}`
                      : ""}
                  </span>
                </>
              ) : (
                <span className="font-mono-num">
                  {resolveOntologyName(ontology.apiName, ontology.displayName, ontology.i18n, locale)} · v{ontology.version}
                  {ontology.gitCommit ? ` · ${ontology.gitCommit.slice(0, 8)}` : ""}
                </span>
              )}
            </div>
          </div>

          <div className="flex items-center gap-2 flex-wrap">
            <SegmentedControl
              value={viewMode}
              onChange={setViewMode}
              options={[
                { value: "contract", label: t("ontology.tabSchema") },
                { value: "er", label: t("ontology.tabTopology"), testId: "ontology-view-er" },
                { value: "federation", label: t("federation.tabTitle"), testId: "ontology-view-federation" },
                { value: "lineage", label: isEn ? "Lineage & Impact" : "字段血缘" },
                { value: "health", label: isEn ? "Data Health" : "健康质检" },
                { value: "usage", label: t("assetUsage.tabTitle"), testId: "ontology-open-usage-telemetry-btn" },
              ]}
            />
            <Button icon={<GitCompare size={13} />} onClick={openGitOpsDrawer}>
              {isEn ? "Diff / Spec JSON" : "版本对比与规范"}
            </Button>
            <Button
              icon={<Database size={13} />}
              onClick={() => setReclaimModalOpen(true)}
              data-testid="open-storage-reclaim-btn"
            >
              {t("lakehouseDagDriftBacktest.storageReclaimBtn")}
            </Button>
            <Button
              icon={<Database size={13} />}
              onClick={() => setReconcileModalOpen(true)}
              data-testid="open-storage-reconcile-btn"
            >
              {t("storageReconcile.openBtn")}
            </Button>
            {currentOT && onExploreType && (
              <Button variant="primary" onClick={() => onExploreType(currentOT.apiName)}>
                {t("overview.openExplorer")} <ArrowRight size={13} />
              </Button>
            )}
          </div>
        </div>

        {/* Mode 1: Layered ER Topology, Federation Contracts, Lineage DAG, or Data Health */}
        {viewMode === "er" ? (
          <OntologyTopologyGraph
            ontology={ontology}
            selectedObjectType={currentOT?.apiName ?? ""}
            onSelectObjectType={(apiName) => setSelected({ kind: "object", id: apiName })}
          />
        ) : viewMode === "federation" ? (
          <div className="flex flex-col gap-3" data-testid="ontology-federation-panel">
            <Card>
              <CardHeader
                title={
                  <>
                    <Layers size={15} style={{ color: "var(--ai, var(--accent))" }} />
                    {t("federation.panelTitle")}
                  </>
                }
                action={<Badge tone="ai" mono>{ontology.apiName} · v{ontology.version}</Badge>}
              />
              <CardBody className="text-[12.5px]" style={{ color: "var(--text-muted)" }}>
                {federationLoading ? t("federation.loading") : t("federation.panelDesc")}
              </CardBody>
            </Card>

            <div className="grid grid-cols-1 lg:grid-cols-2 gap-3">
              {/* Exports Whitelist */}
              <Card>
                <CardHeader title={t("federation.exportsTitle")} />
                <CardBody className="flex flex-col gap-2 text-[12px]">
                  {(() => {
                    const exp = federationDeps?.exports ?? ontology.exports;
                    const groups: Array<[string, string[]]> = [
                      [t("federation.objectTypesLabel"), exp?.objectTypes ?? []],
                      [t("federation.interfaceTypesLabel"), exp?.interfaceTypes ?? []],
                      [t("federation.sharedPropertiesLabel"), exp?.sharedProperties ?? []],
                      [t("federation.valueTypesLabel"), exp?.valueTypes ?? []],
                    ].filter(([, arr]) => arr.length > 0) as Array<[string, string[]]>;
                    if (groups.length === 0) {
                      return <div style={{ color: "var(--text-muted)" }}>{t("federation.exportsEmpty")}</div>;
                    }
                    return groups.map(([label, items]) => (
                      <div key={label} className="flex flex-col gap-1">
                        <span className="text-[11px] font-semibold" style={{ color: "var(--text-secondary)" }}>{label}</span>
                        <div className="flex flex-wrap gap-1.5">
                          {items.map((name) => (
                            <Badge key={`${label}:${name}`} tone="blue" mono>{name}</Badge>
                          ))}
                        </div>
                      </div>
                    ));
                  })()}
                </CardBody>
              </Card>

              {/* Declared Read-Only Imports */}
              <Card>
                <CardHeader title={t("federation.importsTitle")} />
                <CardBody className="flex flex-col gap-2 text-[12px]">
                  {(() => {
                    const imps = federationDeps?.imports ?? ontology.imports ?? [];
                    if (imps.length === 0) {
                      return <div style={{ color: "var(--text-muted)" }}>{t("federation.importsEmpty")}</div>;
                    }
                    return imps.map((imp) => (
                      <div
                        key={`${imp.alias}:${imp.ontology}`}
                        className="flex items-center justify-between gap-2 rounded-md border px-3 py-2"
                        style={{ borderColor: "var(--border-subtle)", background: "var(--bg-surface-muted)" }}
                      >
                        <div className="flex items-center gap-2 min-w-0">
                          <Badge tone="ai" mono>{imp.alias}</Badge>
                          <span className="font-mono-num font-semibold truncate">{imp.ontology}</span>
                        </div>
                        <Badge mono>
                          {t("federation.minVersionLabel")}: v{imp.minVersion ?? 1}
                        </Badge>
                      </div>
                    ));
                  })()}
                </CardBody>
              </Card>

              {/* Upstream Providers */}
              <Card>
                <CardHeader
                  title={t("federation.upstreamTitle")}
                  action={<Badge mono>{federationDeps?.upstreamProviders?.length ?? 0}</Badge>}
                />
                <CardBody className="flex flex-col gap-2 text-[12px]">
                  {(federationDeps?.upstreamProviders ?? []).length === 0 ? (
                    <div style={{ color: "var(--text-muted)" }}>{t("federation.upstreamEmpty")}</div>
                  ) : (
                    (federationDeps?.upstreamProviders ?? []).map((ref) => (
                      <div
                        key={`up:${ref.providerOntology}:${ref.alias}`}
                        className="rounded-md border px-3 py-2 flex flex-col gap-1"
                        style={{ borderColor: "var(--border-subtle)", background: "var(--bg-surface-muted)" }}
                      >
                        <div className="flex items-center justify-between gap-2">
                          <span className="font-mono-num font-semibold">{ref.providerOntology}</span>
                          <Badge tone="ai" mono>{t("federation.aliasLabel")}: {ref.alias}</Badge>
                        </div>
                        <div className="flex flex-wrap gap-1">
                          {(ref.referencedAssets?.objectTypes ?? []).map((n) => <Badge key={`ot:${n}`} tone="blue" mono>{n}</Badge>)}
                          {(ref.referencedAssets?.interfaceTypes ?? []).map((n) => <Badge key={`if:${n}`} tone="green" mono>{n}</Badge>)}
                          {(ref.referencedAssets?.sharedProperties ?? []).map((n) => <Badge key={`sp:${n}`} tone="amber" mono>{n}</Badge>)}
                          {(ref.referencedAssets?.valueTypes ?? []).map((n) => <Badge key={`vt:${n}`} mono>{n}</Badge>)}
                        </div>
                        {(ref.referencedAssets?.reverseLinks ?? []).length > 0 && (
                          <div className="flex flex-col gap-1 pt-1">
                            <span className="text-[11px] font-semibold" style={{ color: "var(--text-secondary)" }}>
                              {t("federation.reverseLinksLabel")}
                            </span>
                            <div className="flex flex-wrap gap-1">
                              {(ref.referencedAssets?.reverseLinks ?? []).map((rl) => (
                                <Badge key={`up-rl:${rl.linkType}`} tone="ai" mono>
                                  {rl.providerObjectType}.{rl.reverseNavName} → {rl.consumerObjectType} [{rl.cardinality}]
                                </Badge>
                              ))}
                            </div>
                          </div>
                        )}
                        {(ref.referencedAssets?.derivedDependencies ?? []).length > 0 && (
                          <div className="flex flex-col gap-1 pt-1">
                            <span className="text-[11px] font-semibold" style={{ color: "var(--text-secondary)" }}>
                              {t("federation.derivedDepsLabel")}
                            </span>
                            <div className="flex flex-wrap gap-1">
                              {(ref.referencedAssets?.derivedDependencies ?? []).map((dep) => (
                                <Badge key={`up-dd:${dep.localType}.${dep.localProperty}:${dep.targetType}.${dep.targetField}`} tone="amber" mono>
                                  {dep.localType}.{dep.localProperty} ← {dep.targetType}.{dep.targetField}
                                </Badge>
                              ))}
                            </div>
                          </div>
                        )}
                      </div>
                    ))
                  )}
                </CardBody>
              </Card>

              {/* Downstream Consumers */}
              <Card>
                <CardHeader
                  title={t("federation.downstreamTitle")}
                  action={<Badge mono>{federationDeps?.downstreamConsumers?.length ?? 0}</Badge>}
                />
                <CardBody className="flex flex-col gap-2 text-[12px]">
                  {(federationDeps?.downstreamConsumers ?? []).length === 0 ? (
                    <div style={{ color: "var(--text-muted)" }}>{t("federation.downstreamEmpty")}</div>
                  ) : (
                    (federationDeps?.downstreamConsumers ?? []).map((ref) => (
                      <div
                        key={`dn:${ref.consumerOntology}:${ref.alias}`}
                        className="rounded-md border px-3 py-2 flex flex-col gap-1"
                        style={{ borderColor: "var(--border-subtle)", background: "var(--bg-surface-muted)" }}
                      >
                        <div className="flex items-center justify-between gap-2">
                          <span className="font-mono-num font-semibold">{ref.consumerOntology}</span>
                          <div className="flex items-center gap-1.5">
                            <Badge tone="ai" mono>{ref.alias}</Badge>
                            <Badge tone="blue" mono>v{ref.consumerVersion}</Badge>
                          </div>
                        </div>
                        <div className="flex flex-wrap gap-1">
                          {(ref.referencedAssets?.objectTypes ?? []).map((n) => <Badge key={`ot:${n}`} tone="blue" mono>{n}</Badge>)}
                          {(ref.referencedAssets?.interfaceTypes ?? []).map((n) => <Badge key={`if:${n}`} tone="green" mono>{n}</Badge>)}
                          {(ref.referencedAssets?.sharedProperties ?? []).map((n) => <Badge key={`sp:${n}`} tone="amber" mono>{n}</Badge>)}
                          {(ref.referencedAssets?.valueTypes ?? []).map((n) => <Badge key={`vt:${n}`} mono>{n}</Badge>)}
                        </div>
                        {(ref.referencedAssets?.reverseLinks ?? []).length > 0 && (
                          <div className="flex flex-col gap-1 pt-1" data-testid={`federation-downstream-reverse-links-${ref.consumerOntology}`}>
                            <span className="text-[11px] font-semibold" style={{ color: "var(--text-secondary)" }}>
                              {t("federation.reverseLinksLabel")}
                            </span>
                            <div className="flex flex-wrap gap-1">
                              {(ref.referencedAssets?.reverseLinks ?? []).map((rl) => (
                                <Badge key={`dn-rl:${rl.linkType}`} tone="ai" mono>
                                  {rl.providerObjectType}.{rl.reverseNavName} → {rl.consumerObjectType} ({rl.fkProperty}) [{rl.cardinality}]
                                </Badge>
                              ))}
                            </div>
                          </div>
                        )}
                        {ref.referencedAssets?.interfaceImplementations && Object.keys(ref.referencedAssets.interfaceImplementations).length > 0 && (
                          <div className="flex flex-col gap-1 pt-1" data-testid={`federation-downstream-impls-${ref.consumerOntology}`}>
                            <span className="text-[11px] font-semibold" style={{ color: "var(--text-secondary)" }}>
                              {t("federation.interfaceImplsLabel")}
                            </span>
                            <div className="flex flex-wrap gap-1">
                              {Object.entries(ref.referencedAssets.interfaceImplementations).map(([ifName, ots]) => (
                                <Badge key={`dn-impl:${ifName}`} tone="green" mono>
                                  @{ifName} ← {ots.join(", ")}
                                </Badge>
                              ))}
                            </div>
                          </div>
                        )}
                        {(ref.referencedAssets?.derivedDependencies ?? []).length > 0 && (
                          <div className="flex flex-col gap-1 pt-1" data-testid={`federation-downstream-derived-${ref.consumerOntology}`}>
                            <span className="text-[11px] font-semibold" style={{ color: "var(--text-secondary)" }}>
                              {t("federation.derivedDepsLabel")}
                            </span>
                            <div className="flex flex-wrap gap-1">
                              {(ref.referencedAssets?.derivedDependencies ?? []).map((dep) => (
                                <Badge key={`dn-dd:${dep.localType}.${dep.localProperty}:${dep.targetType}.${dep.targetField}`} tone="amber" mono>
                                  {dep.localType}.{dep.localProperty} ← {dep.targetType}.{dep.targetField}
                                </Badge>
                              ))}
                            </div>
                          </div>
                        )}
                      </div>
                    ))
                  )}
                </CardBody>
              </Card>
            </div>

            {availableFedIfaces.length > 0 && (
              <Card data-testid="federation-polymorphic-explorer">
                <CardHeader
                  title={
                    <>
                      <Sparkles size={15} style={{ color: "var(--ai, var(--accent))" }} />
                      {t("federation.polyExplorerTitle")}
                    </>
                  }
                  action={
                    fedPolyCount !== null ? (
                      <Badge tone="green" mono data-testid="federation-poly-matched-count">
                        {t("federation.polyTotalMatched", { count: fedPolyCount })}
                      </Badge>
                    ) : undefined
                  }
                />
                <CardBody className="flex flex-col gap-3 text-[12px]">
                  <div style={{ color: "var(--text-muted)" }}>{t("federation.polyExplorerDesc")}</div>
                  <div className="flex flex-wrap items-center gap-2">
                    <Select
                      value={fedIfaceName}
                      onChange={(e) => setFedIfaceName(e.target.value)}
                      data-testid="federation-interface-select"
                    >
                      {availableFedIfaces.map((name) => (
                        <option key={name} value={name}>@{name}</option>
                      ))}
                    </Select>
                    <label
                      className="inline-flex items-center gap-1.5 rounded-md border px-2.5 py-1.5 cursor-pointer select-none"
                      style={{ borderColor: "var(--border-subtle)", background: "var(--bg-surface-muted)" }}
                    >
                      <input
                        type="checkbox"
                        checked={fedIncludeFederated}
                        onChange={(e) => setFedIncludeFederated(e.target.checked)}
                        data-testid="federation-include-federated-checkbox"
                      />
                      <span>{t("federation.polyIncludeFederated")}</span>
                    </label>
                    <Input
                      className="flex-1 min-w-[220px]"
                      value={fedTargetBranch}
                      onChange={(e) => setFedTargetBranch(e.target.value)}
                      placeholder={t("federation.polyTargetBranchPlaceholder")}
                      data-testid="federation-target-branch-input"
                    />
                    <Button
                      size="sm"
                      variant="primary"
                      icon={<Search size={13} />}
                      disabled={!fedIfaceName || fedPolyLoading}
                      onClick={() => void runFederatedInterfaceQuery()}
                      data-testid="federation-interface-run-btn"
                    >
                      {t("federation.polyRunBtn")}
                    </Button>
                  </div>
                  {fedPolyErr && <Callout tone="danger">{fedPolyErr}</Callout>}
                  {fedPolyRan && !fedPolyLoading && !fedPolyErr && fedPolyRows.length === 0 && (
                    <div style={{ color: "var(--text-muted)" }}>{t("federation.polyEmpty")}</div>
                  )}
                  {fedPolyRows.length > 0 && (
                    <div className="overflow-x-auto">
                      <table className="console-table compact" data-testid="federation-poly-results-table">
                        <thead>
                          <tr>
                            <th>{t("federation.polyColOntology")}</th>
                            <th>{t("federation.polyColType")}</th>
                            <th>{t("federation.polyColPk")}</th>
                            {(ontology.interfaceTypes?.[fedIfaceName]?.propertyOrder ?? []).slice(0, 4).map((col) => (
                              <th key={col}>{col}</th>
                            ))}
                          </tr>
                        </thead>
                        <tbody>
                          {fedPolyRows.map((row) => {
                            const rowOnt = row.ontology || ontology.apiName;
                            return (
                              <tr key={`${rowOnt}:${row.type}:${row.pk}`} data-testid={`federation-poly-row-${rowOnt}-${row.type}-${row.pk}`}>
                                <td>
                                  <Badge tone={rowOnt !== ontology.apiName ? "ai" : "blue"} mono>{rowOnt}</Badge>
                                </td>
                                <td>
                                  <Badge mono>{row.type}</Badge>
                                </td>
                                <td className="font-mono-num">{row.pk}</td>
                                {(ontology.interfaceTypes?.[fedIfaceName]?.propertyOrder ?? []).slice(0, 4).map((col) => (
                                  <td key={col} className="font-mono-num">
                                    {row.properties?.[col] === null || row.properties?.[col] === undefined
                                      ? "—"
                                      : String(row.properties[col])}
                                  </td>
                                ))}
                              </tr>
                            );
                          })}
                        </tbody>
                      </table>
                    </div>
                  )}
                </CardBody>
              </Card>
            )}
          </div>
        ) : viewMode === "usage" ? (
          <AssetUsageAndSunsetPanel session={session} />
        ) : viewMode === "lineage" || viewMode === "health" ? (
          <GovernanceLineageHealthPanel mode={viewMode} ontology={ontology} session={session} />
        ) : currentCodeRule ? (
          /* Mode 2B: Business Code Rule Governance & Simulator */
          <CodeRuleInspector
            rule={currentCodeRule}
            session={session}
            onRefreshRules={() => void loadCodeRules()}
            onSelectObjectType={(apiName) => setSelected({ kind: "object", id: apiName })}
          />
        ) : currentOT ? (
          /* Mode 2A: ObjectType Contract Details */
          <>
            {(() => {
              const propOrder = currentOT.propertyOrder?.length ? currentOT.propertyOrder : Object.keys(currentOT.properties ?? {});
              const propsList = propOrder.map((k) => currentOT.properties[k]).filter(Boolean);
              const derivedCount = propsList.filter((p) => Boolean(p.derived || p.derivedFrom)).length;
              const sensitiveCount = propsList.filter((p) => p.sensitivity === "CONFIDENTIAL" || p.sensitivity === "RESTRICTED").length;
              const hasGeo = propsList.some((p) => p.type?.base === "geopoint" || p.type?.base === "geoshape");
              const pkStrat = currentOT.primaryKeyStrategy?.strategy || "manual";

              return (
                <>
                  {currentOT.status === "DEPRECATED" && (
                    <Callout tone="warning" title={t("semanticLifecycle.deprecatedTitle")}>
                      <div className="flex items-center gap-2 flex-wrap text-[12px]">
                        {currentOT.deprecatedReason && <span>{currentOT.deprecatedReason}</span>}
                        {currentOT.replacedBy && (
                          <Badge tone="blue" mono>
                            {t("semanticLifecycle.deprecatedReplacedBy", { target: currentOT.replacedBy })}
                          </Badge>
                        )}
                        {currentOT.sunsetAt && (
                          <Badge tone="amber" mono>
                            {t("semanticLifecycle.sunsetAtBadge", { date: currentOT.sunsetAt.slice(0, 10) })}
                          </Badge>
                        )}
                      </div>
                    </Callout>
                  )}
                  {((currentOT.aliases && currentOT.aliases.length > 0) || currentOT.aiHints) && (
                    <div className="flex items-center gap-2 flex-wrap px-0.5 text-[12px]">
                      {currentOT.aliases && currentOT.aliases.length > 0 && (
                        <>
                          <span style={{ color: "var(--text-muted)" }}>{t("semanticLifecycle.aliasesLabel")}:</span>
                          {currentOT.aliases.map((al) => (
                            <Badge key={al} tone="neutral">
                              {al}
                            </Badge>
                          ))}
                        </>
                      )}
                      {currentOT.aiHints && (
                        <span className="text-[11.5px]" style={{ color: "var(--text-secondary)" }}>
                          <strong style={{ color: "var(--text-muted)" }}>{t("semanticLifecycle.aiHintsLabel")}:</strong>{" "}
                          {currentOT.aiHints}
                        </span>
                      )}
                    </div>
                  )}
                  <div className="grid grid-cols-2 lg:grid-cols-4 gap-3">
                    <Card className="px-3.5 py-3">
                      <div className="text-[11.5px]" style={{ color: "var(--text-muted)" }}>
                        {t("ontology.propertiesTable")}
                      </div>
                      <div className="font-mono-num text-[18px] font-bold mt-0.5">
                        {propsList.length}{" "}
                        <span className="text-[11.5px] font-medium" style={{ color: "var(--text-muted)" }}>
                          {isEn ? `(${derivedCount} derived)` : `含 ${derivedCount} 派生`}
                        </span>
                      </div>
                    </Card>
                    <Card className="px-3.5 py-3">
                      <div className="text-[11.5px]" style={{ color: "var(--text-muted)" }}>
                        {t("ontology.pkStrategyLabel")}
                      </div>
                      <div className="text-[13.5px] font-semibold mt-1.5 flex items-center gap-1.5 flex-wrap">
                        <span>{t(`ontology.pkStrategy_${pkStrat}`, { defaultValue: pkStrat })}</span>
                        {currentOT.primaryKeyStrategy?.codeRule && (
                          <button
                            type="button"
                            onClick={() => setSelected({ kind: "codeRule", id: currentOT.primaryKeyStrategy!.codeRule! })}
                            className="font-mono-num text-[11px] underline cursor-pointer bg-transparent border-0"
                            style={{ color: "var(--accent-text)" }}
                          >
                            #{currentOT.primaryKeyStrategy.codeRule}
                          </button>
                        )}
                      </div>
                    </Card>
                    <Card className="px-3.5 py-3">
                      <div className="text-[11.5px]" style={{ color: "var(--text-muted)" }}>
                        {isEn ? "Sensitivity & Indexing" : "密级脱敏与索引"}
                      </div>
                      <div className="text-[13px] font-semibold mt-1.5" style={{ color: sensitiveCount > 0 ? "var(--warning-text)" : "var(--success-text)" }}>
                        {sensitiveCount > 0
                          ? isEn
                            ? `${sensitiveCount} Redacted Fields`
                            : `${sensitiveCount} 个受控密级字段`
                          : isEn
                            ? "Standard Visibility"
                            : "全部常规可见"}
                        {hasGeo ? " · PostGIS" : ""}
                      </div>
                    </Card>
                    <Card className="px-3.5 py-3">
                      <div className="text-[11.5px]" style={{ color: "var(--text-muted)" }}>
                        {isEn ? "Links / Actions" : "关联关系 / 写动作"}
                      </div>
                      <div className="font-mono-num text-[18px] font-bold mt-0.5">
                        {relatedLinks.length} / {relatedActions.length}
                      </div>
                    </Card>
                  </div>

                  {currentOT.stateMachine && (
                    <StateMachineContractCard
                      ontology={ontology}
                      objectType={currentOT}
                      onSelectAction={(actName) => setSelected({ kind: "action", id: actName })}
                    />
                  )}

                  {currentOT.datasources && currentOT.datasources.length > 1 && (
                    <Card>
                      <CardHeader
                        title={
                          <>
                            <Database size={14} style={{ color: "var(--accent)" }} />
                            {t("modelingExtra.multiDatasourceTitle", { count: currentOT.datasources.length })}
                          </>
                        }
                      />
                      <CardBody className="grid grid-cols-1 md:grid-cols-2 gap-2.5">
                        {currentOT.datasources.map((ds, idx) => {
                          const lifecycle = (ds.lifecycle || (idx === 0 ? "PRIMARY" : "ENRICHMENT")).toUpperCase();
                          const isPrimary = lifecycle === "PRIMARY";
                          const mappedCount = Object.keys(ds.columnMapping ?? {}).length;
                          return (
                            <div
                              key={ds.id || `${ds.connector}-${ds.table}-${idx}`}
                              className="rounded-lg border p-3 text-[12px] flex flex-col gap-1.5"
                              style={{ borderColor: "var(--border-subtle)", background: "var(--bg-surface-muted)" }}
                            >
                              <div className="flex items-center justify-between gap-2 flex-wrap">
                                <div className="flex items-center gap-1.5">
                                  <span className="font-mono-num font-semibold">{ds.id || `src_${idx + 1}`}</span>
                                  <Badge tone={isPrimary ? "blue" : "ai"}>
                                    {isPrimary ? t("modelingExtra.primaryBadge") : t("modelingExtra.enrichmentBadge")}
                                  </Badge>
                                </div>
                                {typeof ds.priority === "number" && (
                                  <Badge tone="neutral" mono>
                                    {t("modelingExtra.priorityLabel", { priority: ds.priority })}
                                  </Badge>
                                )}
                              </div>
                              <div className="font-mono-num text-[11.5px]" style={{ color: "var(--text-secondary)" }}>
                                {ds.connector}.{ds.table} · {t("modelingExtra.pkColLabel")}: {ds.primaryKeyColumn}
                                {mappedCount > 0
                                  ? isEn
                                    ? ` · ${mappedCount} cols`
                                    : ` · ${mappedCount} 个映射字段`
                                  : ""}
                              </div>
                            </div>
                          );
                        })}
                      </CardBody>
                    </Card>
                  )}

                  {currentOT.implements && currentOT.implements.length > 0 && (
                    <div className="flex items-center gap-2 flex-wrap px-0.5 text-[12px]">
                      <span style={{ color: "var(--text-muted)" }}>{t("modelingExtra.transitiveImplementsLabel")}:</span>
                      {currentOT.implements.map((ifaceName) => {
                        const isDirect = !currentOT.directImplements?.length || currentOT.directImplements.includes(ifaceName);
                        const ifaceSpec = ontology.interfaceTypes?.[ifaceName];
                        return (
                          <button
                            key={ifaceName}
                            type="button"
                            onClick={() => setSelected({ kind: "interface", id: ifaceName })}
                            className="inline-flex items-center gap-1 bg-transparent border-0 p-0 cursor-pointer"
                          >
                            <Badge tone={isDirect ? "blue" : "ai"} mono>
                              {resolveLabel(ifaceSpec, locale, ifaceName)}
                              {isDirect ? "" : ` (${t("modelingExtra.extendsLabel")})`}
                            </Badge>
                          </button>
                        );
                      })}
                    </div>
                  )}

                  <Card className="overflow-hidden">
                    <CardHeader
                      title={
                        <>
                          <Box size={14} style={{ color: "var(--accent)" }} />
                          {t("ontology.propertiesTable")}
                        </>
                      }
                      action={
                        <span className="font-mono-num text-[11.5px]" style={{ color: "var(--text-muted)" }}>
                          Schema v{ontology.version}
                        </span>
                      }
                    />
                    <div className="overflow-x-auto">
                      <table className="console-table">
                        <thead>
                          <tr>
                            <th>{t("ontology.colPropName")}</th>
                            <th>{t("ontology.colPropType")}</th>
                            <th>{t("ontology.colPropSensitivity")}</th>
                            <th>{t("ontology.colPropRules")}</th>
                            <th>{isEn ? "Visibility Relation" : "OpenFGA 可见性"}</th>
                          </tr>
                        </thead>
                        <tbody>
                          {propsList.map((p) => {
                            const isPK = p.apiName === currentOT.primaryKey;
                            const isTitle = p.apiName === currentOT.titleProperty;
                            const isDerived = Boolean(p.derived || p.derivedFrom);
                            const propLabel = resolveLabel(p, locale, p.apiName);
                            const enumVals = p.constraints?.enum ?? (p.valueType ? ontology.valueTypes?.[p.valueType]?.constraints?.enum : undefined);

                            return (
                              <tr key={p.apiName}>
                                <td>
                                  <div className="flex items-center gap-1.5 flex-wrap">
                                    <span className="font-semibold">{propLabel}</span>
                                    <span className="font-mono-num text-[11px]" style={{ color: "var(--text-muted)" }}>
                                      {p.apiName}
                                    </span>
                                    {isPK && (
                                      <Badge tone="blue" className="px-1.5 py-0 text-[10px]">
                                        {t("common.primaryKey")}
                                      </Badge>
                                    )}
                                    {isTitle && (
                                      <Badge tone="neutral" className="px-1.5 py-0 text-[10px]">
                                        {t("ontology.titleProp")}
                                      </Badge>
                                    )}
                                    {p.status && p.status !== "ACTIVE" && (
                                      <Badge
                                        tone={p.status === "DEPRECATED" ? "red" : "amber"}
                                        className="px-1.5 py-0 text-[10px]"
                                        title={p.deprecatedReason || p.replacedBy || p.status}
                                      >
                                        {p.status === "DEPRECATED"
                                          ? t("semanticLifecycle.statusDeprecated")
                                          : t("semanticLifecycle.statusExperimental")}
                                      </Badge>
                                    )}
                                    {p.sunsetAt && (
                                      <Badge tone="amber" mono className="px-1.5 py-0 text-[10px]">
                                        {t("semanticLifecycle.sunsetAtBadge", { date: p.sunsetAt.slice(0, 10) })}
                                      </Badge>
                                    )}
                                  </div>
                                  {((p.aliases && p.aliases.length > 0) || p.aiHints || p.replacedBy) && (
                                    <div className="flex items-center gap-1 flex-wrap mt-1 text-[10.5px]" style={{ color: "var(--text-muted)" }}>
                                      {p.aliases?.map((al) => (
                                        <span key={al} className="rounded px-1.5 py-0.2 border" style={{ borderColor: "var(--border-subtle)" }}>
                                          {al}
                                        </span>
                                      ))}
                                      {p.replacedBy && (
                                        <span className="font-mono-num" style={{ color: "var(--warning-text)" }}>
                                          → {p.replacedBy}
                                        </span>
                                      )}
                                      {p.aiHints && <span className="truncate max-w-[260px]" title={p.aiHints}>{p.aiHints}</span>}
                                    </div>
                                  )}
                                </td>
                                <td>
                                  <Badge
                                    tone={
                                      isDerived
                                        ? "ai"
                                        : p.type?.base === "uuid" ||
                                            p.type?.base === "geopoint" ||
                                            p.type?.base === "geoshape" ||
                                            p.type?.base === "mediaReference"
                                          ? "blue"
                                          : "neutral"
                                    }
                                    mono
                                  >
                                    {isDerived ? `${t("common.derived")} · ${formatTypeRef(p)}` : formatTypeRef(p)}
                                  </Badge>
                                </td>
                                <td>
                                  <Badge tone={sensitivityTone(p.sensitivity)} title={p.sensitivity || "INTERNAL"}>
                                    {resolveSensitivityLabel(p.sensitivity || "INTERNAL", locale)}
                                  </Badge>
                                </td>
                                <td>
                                  <div className="flex items-center gap-1.5 flex-wrap text-[11.5px]">
                                    {p.required && <Badge tone="neutral">{t("common.required")}</Badge>}
                                    {p.mediaConstraint?.allowedMediaSets && p.mediaConstraint.allowedMediaSets.length > 0 && (
                                      <Badge tone="blue" mono title={t("mediaRef.constraintAllowedSets")}>
                                        {t("mediaRef.constraintAllowedSets")}: {p.mediaConstraint.allowedMediaSets.join(", ")}
                                      </Badge>
                                    )}
                                    {p.mediaConstraint?.acceptMimeTypes && p.mediaConstraint.acceptMimeTypes.length > 0 && (
                                      <Badge tone="neutral" mono title={t("mediaRef.constraintMimeTypes")}>
                                        {t("mediaRef.constraintMimeTypes")}: {p.mediaConstraint.acceptMimeTypes.join(", ")}
                                      </Badge>
                                    )}
                                    {p.unique && <Badge tone="blue">{t("ontology.uniqueIndexBadge")}</Badge>}
                                    {p.codeRule && (
                                      <button
                                        type="button"
                                        onClick={() => setSelected({ kind: "codeRule", id: p.codeRule! })}
                                        className="inline-flex items-center gap-1 rounded-full border px-2 py-0.5 text-[11px] font-mono-num cursor-pointer"
                                        style={{
                                          background: "var(--warning-soft)",
                                          borderColor: "var(--warning-border)",
                                          color: "var(--warning-text)",
                                        }}
                                      >
                                        <Hash size={10} />
                                        {p.codeRule}
                                      </button>
                                    )}
                                    {enumVals && enumVals.length > 0 && (
                                      <span className="text-[11px]" style={{ color: "var(--text-muted)" }}>
                                        {t("ontology.enumValues")}:{" "}
                                        {enumVals
                                          .slice(0, 3)
                                          .map((ev) => resolveEnumLabel(ev, p, ontology, locale).label)
                                          .join(" / ")}
                                        {enumVals.length > 3 ? ` (+${enumVals.length - 3})` : ""}
                                      </span>
                                    )}
                                    {p.derived?.aggregate && (
                                      <span className="font-mono-num" style={{ color: "var(--ai-text)" }}>
                                        {p.derived.aggregate.op}({p.derived.aggregate.link})
                                      </span>
                                    )}
                                    {p.derived?.select && (
                                      <span className="font-mono-num" style={{ color: "var(--ai-text)" }}>
                                        {p.derived.select.link}.{p.derived.select.property}
                                      </span>
                                    )}
                                    {!p.required && !p.unique && !p.codeRule && !enumVals?.length && !p.derived && (
                                      <span style={{ color: "var(--text-faint)" }}>—</span>
                                    )}
                                  </div>
                                </td>
                                <td className="font-mono-num text-[12px]" style={{ color: p.visibleToRelation ? "var(--warning-text)" : "var(--text-muted)" }}>
                                  {p.visibleToRelation || "viewer"}
                                </td>
                              </tr>
                            );
                          })}
                        </tbody>
                      </table>
                    </div>
                  </Card>

                  <div className="grid grid-cols-1 lg:grid-cols-2 gap-4">
                    <Card>
                      <CardHeader
                        title={
                          <>
                            <Link2 size={14} style={{ color: "var(--accent)" }} />
                            {t("ontology.groupLinks")} ({relatedLinks.length})
                          </>
                        }
                      />
                      <CardBody className="flex flex-col gap-2">
                        {relatedLinks.length === 0 ? (
                          <div className="text-[12px]" style={{ color: "var(--text-muted)" }}>{t("common.empty")}</div>
                        ) : (
                          relatedLinks.map((l) => {
                            const targetType = l.from.objectType === currentOT.apiName ? l.to.objectType : l.from.objectType;
                            const importedMeta = l.targetOntology
                              ? ontology.importedObjectTypes?.[`${l.targetOntology}.${targetType}`]
                              : undefined;
                            const tgtLabel = importedMeta
                              ? resolveLabel(importedMeta, locale, `${l.targetOntology}.${targetType}`)
                              : resolveLabel(ontology.objectTypes[targetType], locale, l.targetOntology ? `${l.targetOntology}.${targetType}` : targetType);
                            return (
                              <div
                                key={l.apiName}
                                onClick={() => setSelected({ kind: "link", id: l.apiName })}
                                className="flex items-center justify-between gap-2 rounded-[7px] border px-3 py-2 text-[12.5px] cursor-pointer"
                                style={{ borderColor: "var(--border-subtle)" }}
                              >
                                <div className="flex items-center gap-1.5 min-w-0 flex-wrap">
                                  <span className="font-semibold truncate">{resolveLabel(l, locale, l.apiName)}</span>
                                  <span style={{ color: "var(--text-muted)" }}>→</span>
                                  <Badge tone={l.targetOntology ? "ai" : "blue"}>{tgtLabel}</Badge>
                                  {l.targetOntology && (
                                    <Badge tone="ai" mono data-testid={`federated-link-badge-${l.apiName}`}>
                                      {t("federation.readOnlyBadge", { ontology: l.targetOntology })}
                                    </Badge>
                                  )}
                                  {l.viaObjectType && <Badge tone="ai">{t("modelingExtra.objectifiedBadge")}</Badge>}
                                </div>
                                <Badge mono>
                                  {l.from.cardinality === "ONE" ? "1" : "N"} : {l.to.cardinality === "ONE" ? "1" : "N"}
                                </Badge>
                              </div>
                            );
                          })
                        )}
                      </CardBody>
                    </Card>

                    <Card>
                      <CardHeader
                        title={
                          <>
                            <Zap size={14} style={{ color: "var(--warning)" }} />
                            {t("ontology.groupActions")} ({relatedActions.length})
                          </>
                        }
                      />
                      <CardBody className="flex flex-col gap-2">
                        {relatedActions.length === 0 ? (
                          <div className="text-[12px]" style={{ color: "var(--text-muted)" }}>{t("common.empty")}</div>
                        ) : (
                          relatedActions.map((a) => (
                            <div
                              key={a.apiName}
                              onClick={() => setSelected({ kind: "action", id: a.apiName })}
                              className="flex items-center justify-between gap-2 rounded-[7px] border px-3 py-2 text-[12.5px] cursor-pointer"
                              style={{ borderColor: "var(--border-subtle)" }}
                            >
                              <div className="min-w-0">
                                <div className="font-semibold truncate">
                                  {resolveLabel(a, locale, a.apiName)}{" "}
                                  <span className="font-mono-num text-[11px] font-normal" style={{ color: "var(--text-muted)" }}>
                                    {a.apiName}
                                  </span>
                                </div>
                                <div className="text-[11.5px] truncate" style={{ color: "var(--text-muted)" }}>
                                  {resolveDescription(a, locale) || (a.function ? `${a.function.runtime}:${a.function.ref}` : "")}
                                </div>
                              </div>
                              <div className="flex items-center gap-1.5 shrink-0">
                                {a.ai?.exposeToAgents && <Badge tone="ai">{isEn ? "AIP Tool" : "AIP 可调用"}</Badge>}
                                {a.ai?.requireHumanConfirmation && <Badge tone="amber">{isEn ? "HITL" : "需确认"}</Badge>}
                              </div>
                            </div>
                          ))
                        )}
                      </CardBody>
                    </Card>
                  </div>
                </>
              );
            })()}
          </>
        ) : currentLink ? (
          <Card>
            <CardHeader
              title={<><Link2 size={15} /> {resolveLabel(currentLink, locale, currentLink.apiName)}</>}
              action={
                <div className="flex items-center gap-1.5 flex-wrap">
                  {currentLink.targetOntology && (
                    <Badge tone="ai" mono data-testid={`federated-link-badge-${currentLink.apiName}`}>
                      {t("federation.readOnlyBadge", { ontology: currentLink.targetOntology })}
                    </Badge>
                  )}
                  {currentLink.viaObjectType && <Badge tone="ai">{t("modelingExtra.objectifiedBadge")}</Badge>}
                  <Badge tone="blue" mono>{currentLink.apiName}</Badge>
                </div>
              }
            />
            <CardBody className="grid grid-cols-1 md:grid-cols-2 gap-4 text-[12.5px]">
              <div className="rounded-lg border p-3.5" style={{ borderColor: "var(--border-subtle)", background: "var(--bg-surface-muted)" }}>
                <div className="text-[11.5px]" style={{ color: "var(--text-muted)" }}>{isEn ? "Source (From)" : "源端 (From)"}</div>
                <div className="mt-1 font-semibold text-[14px]">
                  {resolveLabel(ontology.objectTypes[currentLink.from.objectType], locale, currentLink.from.objectType)}
                  <span className="font-mono-num text-[12px] ml-1.5" style={{ color: "var(--text-muted)" }}>
                    .{currentLink.from.apiName}
                  </span>
                </div>
                <Badge tone="blue" mono className="mt-2">{currentLink.from.cardinality}</Badge>
              </div>
              <div className="rounded-lg border p-3.5" style={{ borderColor: "var(--border-subtle)", background: "var(--bg-surface-muted)" }}>
                <div className="text-[11.5px]" style={{ color: "var(--text-muted)" }}>{isEn ? "Target (To)" : "目标端 (To)"}</div>
                <div className="mt-1 font-semibold text-[14px]">
                  {currentLink.targetOntology
                    ? resolveLabel(
                        ontology.importedObjectTypes?.[`${currentLink.targetOntology}.${currentLink.to.objectType}`],
                        locale,
                        `${currentLink.targetOntology}.${currentLink.to.objectType}`,
                      )
                    : resolveLabel(ontology.objectTypes[currentLink.to.objectType], locale, currentLink.to.objectType)}
                  {currentLink.to.apiName && (
                    <span className="font-mono-num text-[12px] ml-1.5" style={{ color: "var(--text-muted)" }}>
                      .{currentLink.to.apiName}
                    </span>
                  )}
                </div>
                <Badge tone={currentLink.targetOntology ? "ai" : "green"} mono className="mt-2">
                  {currentLink.targetOntology ? `${currentLink.targetOntology} · RO` : currentLink.to.cardinality}
                </Badge>
              </div>
              {currentLink.foreignKey && (
                <div className="md:col-span-2 font-mono-num text-[12px]" style={{ color: "var(--text-secondary)" }}>
                  {isEn ? "Foreign Key:" : "外键映射:"} {currentLink.foreignKey.on}.{currentLink.foreignKey.property}
                </div>
              )}
              {currentLink.joinTable && (
                <div className="md:col-span-2 font-mono-num text-[12px]" style={{ color: "var(--text-secondary)" }}>
                  {isEn ? "Join Table:" : "关联表:"} {currentLink.joinTable.connector}.{currentLink.joinTable.table} ({currentLink.joinTable.fromColumn} ↔ {currentLink.joinTable.toColumn})
                </div>
              )}
              {currentLink.viaObjectType && (
                <div
                  className="md:col-span-2 rounded-lg border p-3.5 flex flex-col gap-2"
                  style={{ borderColor: "var(--ai-border, var(--border-subtle))", background: "var(--bg-surface-muted)" }}
                >
                  <div className="flex items-center justify-between gap-2 flex-wrap">
                    <div className="flex items-center gap-2">
                      <Badge tone="ai">{t("modelingExtra.objectifiedBadge")}</Badge>
                      <span className="text-[12px]" style={{ color: "var(--text-muted)" }}>
                        {t("modelingExtra.viaObjectTypeLabel")}:
                      </span>
                      <button
                        type="button"
                        onClick={() => setSelected({ kind: "object", id: currentLink.viaObjectType!.objectType })}
                        className="font-semibold underline bg-transparent border-0 p-0 cursor-pointer"
                        style={{ color: "var(--accent-text)" }}
                      >
                        {resolveLabel(
                          ontology.objectTypes[currentLink.viaObjectType.objectType],
                          locale,
                          currentLink.viaObjectType.objectType,
                        )}
                      </button>
                      <span className="font-mono-num text-[11px]" style={{ color: "var(--text-muted)" }}>
                        ({currentLink.viaObjectType.objectType})
                      </span>
                    </div>
                    <span className="font-mono-num text-[11.5px]" style={{ color: "var(--text-secondary)" }}>
                      {t("modelingExtra.viaMappingLabel")}: {currentLink.viaObjectType.fromProperty} ↔{" "}
                      {currentLink.viaObjectType.toProperty}
                    </span>
                  </div>
                </div>
              )}
              {currentLink.properties && Object.keys(currentLink.properties).length > 0 && (
                <div className="md:col-span-2 mt-2">
                  <div className="mb-2 text-[11.5px] font-semibold" style={{ color: "var(--text-muted)" }}>
                    {isEn ? "First-Class Edge Properties" : "一等边属性 (Edge Properties)"} ({Object.keys(currentLink.properties).length})
                  </div>
                  <div className="rounded-lg border overflow-hidden" style={{ borderColor: "var(--border-subtle)" }}>
                    <table className="console-table compact">
                      <thead>
                        <tr>
                          <th>{isEn ? "Property" : "属性名"}</th>
                          <th>{isEn ? "Type" : "类型"}</th>
                          <th>{isEn ? "Sensitivity / Markings" : "密级与安全标记"}</th>
                        </tr>
                      </thead>
                      <tbody>
                        {(currentLink.propertyOrder ?? Object.keys(currentLink.properties)).map((epName) => {
                          const ep = currentLink.properties?.[epName];
                          if (!ep) return null;
                          return (
                            <tr key={epName}>
                              <td>
                                <span className="font-semibold">{resolveLabel(ep, locale, epName)}</span>{" "}
                                <span className="font-mono-num text-[11px] opacity-70">{epName}</span>
                              </td>
                              <td className="font-mono-num text-[11.5px]">{formatTypeRef(ep)}</td>
                              <td>
                                <div className="flex flex-wrap items-center gap-1">
                                  <Badge tone={sensitivityTone(ep.sensitivity)}>{resolveSensitivityLabel(ep.sensitivity, locale)}</Badge>
                                  {(ep.markings ?? []).map((mk) => (
                                    <Badge key={mk} tone="ai" mono>{mk}</Badge>
                                  ))}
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
            </CardBody>
          </Card>
        ) : currentAction ? (
          <Card className="overflow-hidden">
            <CardHeader
              title={<><Zap size={15} style={{ color: "var(--warning)" }} /> {resolveLabel(currentAction, locale, currentAction.apiName)}</>}
              subtitle={resolveDescription(currentAction, locale)}
              action={
                <div className="flex gap-1.5 flex-wrap">
                  <Badge tone="neutral" mono>{currentAction.apiName}</Badge>
                  {currentAction.undoable === false && (
                    <Badge tone="red">{t("modelingExtra.undoableDisabledBadge")}</Badge>
                  )}
                  {currentAction.function && <Badge tone="blue" mono>{currentAction.function.runtime}:{currentAction.function.ref}</Badge>}
                  {currentAction.ai?.exposeToAgents && <Badge tone="ai">{isEn ? "AIP Tool" : "AIP 可调用"}</Badge>}
                  {currentAction.ai?.requireHumanConfirmation && <Badge tone="amber">{isEn ? "HITL Gate" : "强制人工确认"}</Badge>}
                  {currentAction.approval && currentAction.approval.stages?.length > 0 && (
                    <Badge tone="amber">
                      {isEn
                        ? `Approval (${currentAction.approval.stages.length} stages)`
                        : `多级审批 (${currentAction.approval.stages.length} 阶段)`}
                    </Badge>
                  )}
                </div>
              }
            />
            <table className="console-table">
              <thead>
                <tr>
                  <th>{isEn ? "Parameter" : "参数名称 / 标识"}</th>
                  <th>{t("common.type")}</th>
                  <th>{t("common.required")}</th>
                  <th>{isEn ? "Constraints" : "约束"}</th>
                </tr>
              </thead>
              <tbody>
                {(currentAction.paramOrder ?? Object.keys(currentAction.parameters ?? {})).map((pk) => {
                  const p = currentAction.parameters[pk];
                  if (!p) return null;
                  return (
                    <tr key={pk}>
                      <td>
                        <span className="font-semibold">{resolveLabel(p, locale, p.apiName)}</span>
                        <span className="font-mono-num text-[11px] ml-1.5" style={{ color: "var(--text-muted)" }}>{p.apiName}</span>
                      </td>
                      <td>
                        <Badge tone="blue" mono>
                          {p.type.kind === "scalar" || p.type.kind === "primitive" ? p.type.base : `${p.type.kind}<${p.type.objectType}>`}
                        </Badge>
                      </td>
                      <td>{p.required ? <Badge tone="red">{t("common.required")}</Badge> : <Badge>{t("common.optional")}</Badge>}</td>
                      <td className="font-mono-num text-[11.5px]" style={{ color: "var(--text-muted)" }}>
                        {p.constraints ? JSON.stringify(p.constraints) : "—"}
                      </td>
                    </tr>
                  );
                })}
              </tbody>
            </table>
          </Card>
        ) : currentFunction ? (
          <Card className="overflow-hidden">
            <CardHeader
              title={<><Sparkles size={15} style={{ color: "var(--ai)" }} /> {resolveLabel(currentFunction, locale, currentFunction.apiName)}</>}
              subtitle={resolveDescription(currentFunction, locale)}
              action={
                currentFunction.kind === "llm" || currentFunction.llm ? (
                  <div className="flex flex-wrap items-center gap-1.5">
                    <Badge tone="ai" mono>AIP Logic (LLM)</Badge>
                    {currentFunction.llm?.model?.name && <Badge tone="blue" mono>{currentFunction.llm.model.name}</Badge>}
                    {currentFunction.llm?.promptVersion && <Badge tone="neutral" mono>{currentFunction.llm.promptVersion}</Badge>}
                  </div>
                ) : currentFunction.expression ? (
                  <Badge tone="blue" mono>CEL expression</Badge>
                ) : (
                  <Badge tone="green" mono>{currentFunction.function?.runtime}:{currentFunction.function?.ref}</Badge>
                )
              }
            />
            {currentFunction.llm && (
              <CardBody className="border-b space-y-2 text-xs" style={{ borderColor: "var(--border-subtle)" }}>
                {currentFunction.llm.prompt?.template && (
                  <div className="font-mono-num rounded p-2.5" style={{ background: "var(--bg-surface-muted)" }}>
                    {currentFunction.llm.prompt.template}
                  </div>
                )}
                {currentFunction.llm.blocks && currentFunction.llm.blocks.length > 0 && (
                  <div className="flex flex-wrap items-center gap-1.5">
                    <span style={{ color: "var(--text-muted)" }}>
                      {isEn ? "Logic Blocks:" : "逻辑块 DAG:"}
                    </span>
                    {currentFunction.llm.blocks.map((blk) => (
                      <Badge key={blk.id} tone="ai" mono>{blk.id} ({blk.kind})</Badge>
                    ))}
                  </div>
                )}
                {currentFunction.llm.allowedTools && currentFunction.llm.allowedTools.length > 0 && (
                  <div className="flex flex-wrap items-center gap-1.5">
                    <span style={{ color: "var(--text-muted)" }}>
                      {isEn ? "Read-only tools:" : "只读工具白名单:"}
                    </span>
                    {currentFunction.llm.allowedTools.map((tl) => (
                      <Badge key={tl} tone="green" mono>{tl}</Badge>
                    ))}
                  </div>
                )}
              </CardBody>
            )}
            <table className="console-table">
              <thead>
                <tr>
                  <th>{isEn ? "Parameter" : "入参"}</th>
                  <th>{t("common.type")}</th>
                  <th>{t("common.required")}</th>
                </tr>
              </thead>
              <tbody>
                {(currentFunction.paramOrder ?? Object.keys(currentFunction.parameters ?? {})).map((k) => {
                  const p = currentFunction.parameters[k];
                  if (!p) return null;
                  return (
                    <tr key={k}>
                      <td>
                        <span className="font-semibold">{resolveLabel(p, locale, p.apiName)}</span>
                        <span className="font-mono-num text-[11px] ml-1.5" style={{ color: "var(--text-muted)" }}>{p.apiName}</span>
                      </td>
                      <td><Badge tone="ai" mono>{p.type.kind} {p.type.value?.base || p.type.objectType || ""}</Badge></td>
                      <td>{p.required ? <Badge tone="red">{t("common.required")}</Badge> : <Badge>{t("common.optional")}</Badge>}</td>
                    </tr>
                  );
                })}
              </tbody>
            </table>
          </Card>
        ) : currentAgent ? (
          <div className="flex flex-col gap-4" data-testid="ontology-agent-type-card">
            <Card className="overflow-hidden">
              <CardHeader
                title={
                  <>
                    <Sparkles size={15} style={{ color: "var(--ai)" }} />
                    {resolveLabel(currentAgent, locale, currentAgent.apiName)}
                  </>
                }
                subtitle={resolveDescription(currentAgent, locale)}
                action={
                  <Badge tone="blue">{t("agentPlatform.agentTypePinnedBadge", { version: ontology.version })}</Badge>
                }
              />
              <CardBody className="flex flex-col gap-4">
                <div className="flex flex-wrap items-center gap-1.5">
                  <Badge tone="ai" mono>{currentAgent.apiName}</Badge>
                  {currentAgent.permissionMode && (
                    <Badge tone={currentAgent.permissionMode === "plan" ? "green" : currentAgent.permissionMode === "auto_safe" ? "amber" : "blue"}>
                      {t(`agent.mode_${currentAgent.permissionMode}`, { defaultValue: currentAgent.permissionMode })}
                    </Badge>
                  )}
                  {currentAgent.model?.name && <Badge tone="neutral" mono>{currentAgent.model.name}</Badge>}
                </div>
                <div>
                  <div className="flex items-center justify-between gap-2 mb-1.5">
                    <span className="text-[12px] font-semibold">{t("agentPlatform.agentTypePromptSection")}</span>
                    {currentAgent.promptVersionRef && (
                      <Badge tone="neutral" mono>
                        {t("agentPlatform.agentTypePromptRef")}: {currentAgent.promptVersionRef}
                      </Badge>
                    )}
                  </div>
                  {currentAgent.systemPrompt && (
                    <pre
                      className="m-0 rounded-lg border p-3 text-[12px] whitespace-pre-wrap leading-relaxed"
                      style={{ background: "var(--bg-surface-muted)", borderColor: "var(--border-subtle)" }}
                    >
                      {currentAgent.systemPrompt}
                    </pre>
                  )}
                </div>

                <div className="grid grid-cols-1 md:grid-cols-2 gap-3">
                  <div className="rounded-lg border p-3 space-y-2.5" style={{ borderColor: "var(--border-subtle)", background: "var(--bg-surface-muted)" }}>
                    <div className="text-[12px] font-semibold">{t("agentPlatform.agentTypeCapabilitiesSection")}</div>
                    <div className="space-y-1.5 text-[12px]">
                      <div className="flex flex-wrap items-center gap-1.5">
                        <span style={{ color: "var(--text-muted)" }}>{t("agentPlatform.agentTypeCapObjects")}:</span>
                        {(currentAgent.capabilities?.objectTypes ?? []).length > 0 ? (
                          currentAgent.capabilities!.objectTypes!.map((ot) => (
                            <button
                              key={ot}
                              type="button"
                              onClick={() => setSelected({ kind: "object", id: ot })}
                              className="bg-transparent border-0 p-0 cursor-pointer"
                            >
                              <Badge tone="blue" mono>{resolveLabel(ontology.objectTypes?.[ot], locale, ot)}</Badge>
                            </button>
                          ))
                        ) : (
                          <span style={{ color: "var(--text-faint)" }}>{t("agentPlatform.agentTypeCapAll")}</span>
                        )}
                      </div>
                      <div className="flex flex-wrap items-center gap-1.5">
                        <span style={{ color: "var(--text-muted)" }}>{t("agentPlatform.agentTypeCapActions")}:</span>
                        {(currentAgent.capabilities?.actionTypes ?? []).length > 0 ? (
                          currentAgent.capabilities!.actionTypes!.map((ac) => (
                            <button
                              key={ac}
                              type="button"
                              onClick={() => setSelected({ kind: "action", id: ac })}
                              className="bg-transparent border-0 p-0 cursor-pointer"
                            >
                              <Badge tone="amber" mono>{resolveLabel(ontology.actionTypes?.[ac], locale, ac)}</Badge>
                            </button>
                          ))
                        ) : (
                          <span style={{ color: "var(--text-faint)" }}>{t("agentPlatform.agentTypeCapAll")}</span>
                        )}
                      </div>
                      <div className="flex flex-wrap items-center gap-1.5">
                        <span style={{ color: "var(--text-muted)" }}>{t("agentPlatform.agentTypeCapFunctions")}:</span>
                        {(currentAgent.capabilities?.functionTypes ?? []).length > 0 ? (
                          currentAgent.capabilities!.functionTypes!.map((fn) => (
                            <button
                              key={fn}
                              type="button"
                              onClick={() => setSelected({ kind: "function", id: fn })}
                              className="bg-transparent border-0 p-0 cursor-pointer"
                            >
                              <Badge tone="ai" mono>{resolveLabel(ontology.functionTypes?.[fn], locale, fn)}</Badge>
                            </button>
                          ))
                        ) : (
                          <span style={{ color: "var(--text-faint)" }}>{t("agentPlatform.agentTypeCapAll")}</span>
                        )}
                      </div>
                      {(currentAgent.capabilities?.mcpServers ?? []).length > 0 && (
                        <div className="flex flex-wrap items-center gap-1.5">
                          <span style={{ color: "var(--text-muted)" }}>{t("agentPlatform.agentTypeCapMcp")}:</span>
                          {currentAgent.capabilities!.mcpServers!.map((srv) => (
                            <Badge key={srv} tone="neutral" mono>{srv}</Badge>
                          ))}
                        </div>
                      )}
                      <div className="flex items-center gap-1.5">
                        <span style={{ color: "var(--text-muted)" }}>{t("agentPlatform.agentTypeCapReadTools")}:</span>
                        <Badge tone={currentAgent.capabilities?.allowReadTools !== false ? "green" : "neutral"}>
                          {currentAgent.capabilities?.allowReadTools !== false
                            ? t("agentPlatform.guardrailEnabled")
                            : t("agentPlatform.guardrailDisabled")}
                        </Badge>
                      </div>
                    </div>
                  </div>

                  <div className="rounded-lg border p-3 space-y-2.5" style={{ borderColor: "var(--border-subtle)", background: "var(--bg-surface-muted)" }}>
                    <div className="flex items-center gap-1.5 text-[12px] font-semibold">
                      <ShieldCheck size={14} style={{ color: "var(--success)" }} />
                      <span>{t("agentPlatform.agentTypeGuardrailsSection")}</span>
                    </div>
                    <div className="grid grid-cols-2 gap-2 text-[12px]">
                      <div className="rounded border px-2.5 py-1.5" style={{ borderColor: "var(--border-subtle)", background: "var(--bg-surface)" }}>
                        <div className="text-[11px]" style={{ color: "var(--text-muted)" }}>{t("agentPlatform.guardrailDirect")}</div>
                        <div className="mt-1">
                          <Badge tone={(currentAgent.guardrails?.directInjection || "BLOCK") === "BLOCK" ? "red" : "amber"}>
                            {resolveEnumLabel(currentAgent.guardrails?.directInjection || "BLOCK", undefined, ontology, locale).label}
                          </Badge>
                        </div>
                      </div>
                      <div className="rounded border px-2.5 py-1.5" style={{ borderColor: "var(--border-subtle)", background: "var(--bg-surface)" }}>
                        <div className="text-[11px]" style={{ color: "var(--text-muted)" }}>{t("agentPlatform.guardrailIndirect")}</div>
                        <div className="mt-1">
                          <Badge tone={(currentAgent.guardrails?.indirectInjection || "SANITIZE") === "BLOCK" ? "red" : "blue"}>
                            {resolveEnumLabel(currentAgent.guardrails?.indirectInjection || "SANITIZE", undefined, ontology, locale).label}
                          </Badge>
                        </div>
                      </div>
                      <div className="rounded border px-2.5 py-1.5" style={{ borderColor: "var(--border-subtle)", background: "var(--bg-surface)" }}>
                        <div className="text-[11px]" style={{ color: "var(--text-muted)" }}>{t("agentPlatform.guardrailTaintHitl")}</div>
                        <div className="mt-1">
                          <Badge tone={currentAgent.guardrails?.taintDowngradeToApproval !== false ? "green" : "neutral"}>
                            {currentAgent.guardrails?.taintDowngradeToApproval !== false
                              ? t("agentPlatform.guardrailEnabled")
                              : t("agentPlatform.guardrailDisabled")}
                          </Badge>
                        </div>
                      </div>
                      <div className="rounded border px-2.5 py-1.5" style={{ borderColor: "var(--border-subtle)", background: "var(--bg-surface)" }}>
                        <div className="text-[11px]" style={{ color: "var(--text-muted)" }}>{t("agentPlatform.guardrailCanary")}</div>
                        <div className="mt-1">
                          <Badge tone={currentAgent.guardrails?.canaryProtection !== false ? "green" : "neutral"}>
                            {currentAgent.guardrails?.canaryProtection !== false
                              ? t("agentPlatform.guardrailEnabled")
                              : t("agentPlatform.guardrailDisabled")}
                          </Badge>
                        </div>
                      </div>
                    </div>

                    <div className="pt-2 border-t flex flex-wrap gap-3 text-[11.5px] font-mono-num" style={{ borderColor: "var(--border-subtle)", color: "var(--text-secondary)" }}>
                      <span>{t("agentPlatform.agentTypeMaxTurns", { count: currentAgent.budgets?.maxTurns ?? 12 })}</span>
                      <span>{t("agentPlatform.agentTypeMaxCost", { cost: (currentAgent.budgets?.maxCostCny ?? 5).toFixed(2) })}</span>
                    </div>
                  </div>
                </div>
              </CardBody>
            </Card>
          </div>
        ) : currentInterface ? (
          <Card className="overflow-hidden">
            <CardHeader
              title={<><Layers size={15} /> {resolveLabel(currentInterface, locale, currentInterface.apiName)}</>}
              subtitle={resolveDescription(currentInterface, locale)}
              action={<Badge tone="blue" mono>{currentInterface.apiName}</Badge>}
            />
            <CardBody className="flex flex-col gap-3">
              {currentInterface.extends && currentInterface.extends.length > 0 && (
                <div className="flex items-center gap-2 flex-wrap text-[12px]">
                  <span style={{ color: "var(--text-muted)" }}>{t("modelingExtra.extendsLabel")}:</span>
                  {currentInterface.extends.map((parentName) => (
                    <button
                      key={parentName}
                      type="button"
                      onClick={() => setSelected({ kind: "interface", id: parentName })}
                      className="bg-transparent border-0 p-0 cursor-pointer"
                    >
                      <Badge tone="ai" mono>
                        {resolveLabel(ontology.interfaceTypes?.[parentName], locale, parentName)}
                      </Badge>
                    </button>
                  ))}
                  {currentInterface.ancestors &&
                    currentInterface.ancestors.length > currentInterface.extends.length && (
                      <>
                        <span className="ml-2" style={{ color: "var(--text-muted)" }}>
                          {t("modelingExtra.ancestorsLabel")}:
                        </span>
                        {currentInterface.ancestors
                          .filter((a) => !currentInterface.extends?.includes(a))
                          .map((anc) => (
                            <button
                              key={anc}
                              type="button"
                              onClick={() => setSelected({ kind: "interface", id: anc })}
                              className="bg-transparent border-0 p-0 cursor-pointer"
                            >
                              <Badge tone="neutral" mono>
                                {resolveLabel(ontology.interfaceTypes?.[anc], locale, anc)}
                              </Badge>
                            </button>
                          ))}
                      </>
                    )}
                </div>
              )}

              <div className="rounded-lg border overflow-hidden" style={{ borderColor: "var(--border-subtle)" }}>
                <table className="console-table compact">
                  <thead>
                    <tr>
                      <th>{t("ontology.colPropName")}</th>
                      <th>{t("ontology.colPropType")}</th>
                      <th>{t("common.required")}</th>
                    </tr>
                  </thead>
                  <tbody>
                    {Object.values(currentInterface.properties ?? {}).map((p) => (
                      <tr key={p.apiName}>
                        <td>
                          <div className="flex items-center gap-1.5 flex-wrap">
                            <span className="font-semibold">{resolveLabel(p, locale, p.apiName)}</span>
                            <span className="font-mono-num text-[11px]" style={{ color: "var(--text-muted)" }}>
                              {p.apiName}
                            </span>
                            {p.inheritedFrom && (
                              <Badge tone="ai">
                                {t("modelingExtra.inheritedFromBadge", { iface: p.inheritedFrom })}
                              </Badge>
                            )}
                          </div>
                        </td>
                        <td className="font-mono-num text-[11.5px]">{formatTypeRef(p)}</td>
                        <td>
                          {p.required ? (
                            <Badge tone="red">{t("common.required")}</Badge>
                          ) : (
                            <Badge>{t("common.optional")}</Badge>
                          )}
                        </td>
                      </tr>
                    ))}
                  </tbody>
                </table>
              </div>

              {currentInterface.links && Object.keys(currentInterface.links).length > 0 && (
                <div className="flex flex-col gap-1.5">
                  <div className="text-[11.5px] font-semibold" style={{ color: "var(--text-muted)" }}>
                    {t("ontology.groupLinks")} ({Object.keys(currentInterface.links).length})
                  </div>
                  <div className="flex flex-wrap gap-2">
                    {Object.values(currentInterface.links).map((lk) => (
                      <div
                        key={lk.apiName}
                        className="inline-flex items-center gap-1.5 rounded-lg border px-2.5 py-1 text-[12px]"
                        style={{ borderColor: "var(--border-subtle)", background: "var(--bg-surface-muted)" }}
                      >
                        <span className="font-mono-num font-semibold">{lk.apiName}</span>
                        <span style={{ color: "var(--text-muted)" }}>→</span>
                        <Badge tone="blue" mono>{lk.target}</Badge>
                        {lk.cardinality && <Badge mono>{lk.cardinality}</Badge>}
                        {lk.inheritedFrom && (
                          <Badge tone="ai">
                            {t("modelingExtra.inheritedFromBadge", { iface: lk.inheritedFrom })}
                          </Badge>
                        )}
                      </div>
                    ))}
                  </div>
                </div>
              )}
            </CardBody>
          </Card>
        ) : currentAutomation ? (
          <Card>
            <CardHeader
              title={<><Workflow size={15} /> {resolveLabel(currentAutomation, locale, currentAutomation.apiName)}</>}
              subtitle={resolveDescription(currentAutomation, locale)}
              action={<Badge tone={currentAutomation.enabled ? "green" : "neutral"}>{currentAutomation.enabled ? t("common.enabled") : t("common.disabled")}</Badge>}
            />
            <CardBody className="font-mono-num text-[12px] flex flex-col gap-2">
              <div>{isEn ? "Trigger:" : "触发器:"} {JSON.stringify(currentAutomation.trigger)}</div>
              <div>{isEn ? "Action:" : "目标动作:"} {currentAutomation.action?.type || (currentAutomation.effect?.agentTask ? (isEn ? "Autonomous Agent Task" : "自主智能体任务") : "—")}</div>
            </CardBody>
          </Card>
        ) : currentConnector ? (
          <Card>
            <CardHeader title={<><Database size={15} /> {selected.id}</>} action={<Badge tone="blue" mono>{currentConnector.kind}</Badge>} />
            <CardBody>
              <pre className="font-mono-num text-[12px] m-0 p-3 rounded-lg overflow-x-auto" style={{ background: "var(--bg-surface-muted)" }}>
                {JSON.stringify(currentConnector, null, 2)}
              </pre>
            </CardBody>
          </Card>
        ) : (
          <EmptyState icon={<FileCode2 size={20} />} title={isEn ? "Select an asset on the left" : "请选择左侧本体资产"} />
        )}
      </div>

      {/* SLIDE-OVER DRAWER: GitOps Diff / Compiled Spec / Migrations */}
      <Drawer
        open={drawerOpen}
        onClose={() => setDrawerOpen(false)}
        width={580}
        title={
          <>
            <GitBranch size={16} style={{ color: "var(--accent)" }} />
            <span>{isEn ? "Schema Diff & Compiled Spec" : "GitOps 模型变更与编译规范"}</span>
            <Badge tone="blue" mono>v{ontology.version}</Badge>
          </>
        }
        subtitle={`${resolveOntologyName(ontology.apiName, ontology.displayName, ontology.i18n, locale)}${ontology.checksum ? ` · ${ontology.checksum.slice(0, 14)}…` : ""}`}
        footer={<Button variant="primary" onClick={() => setDrawerOpen(false)}>{t("common.close")}</Button>}
      >
        <div className="flex flex-col gap-4">
          <SegmentedControl
            value={drawerTab}
            onChange={setDrawerTab}
            options={[
              { value: "diff", label: t("ontology.diffModalTitle") },
              { value: "yaml", label: "Spec JSON" },
              { value: "migrations", label: `${t("ontology.tabMigrations")} (${migrations.length})` },
            ]}
          />

          {drawerTab === "diff" && (
            <div className="flex flex-col gap-3">
              <div className="flex items-center gap-2 flex-wrap">
                <Select value={baseVer} onChange={(e) => setBaseVer(Number(e.target.value))}>
                  {(versions.length ? versions : [{ version: ontology.version }]).map((v) => (
                    <option key={v.version} value={v.version}>v{v.version}</option>
                  ))}
                </Select>
                <span style={{ color: "var(--text-muted)" }}>→</span>
                <Select value={targetVer} onChange={(e) => setTargetVer(Number(e.target.value))}>
                  {(versions.length ? versions : [{ version: ontology.version }]).map((v) => (
                    <option key={v.version} value={v.version}>v{v.version}</option>
                  ))}
                </Select>
                <Button size="sm" variant="primary" onClick={() => void runVersionDiff(baseVer, targetVer)}>
                  {t("ontology.btnDiffPrev")}
                </Button>
              </div>

              {branches.length > 0 && (
                <div className="flex items-center gap-2 flex-wrap">
                  {branches.map((br) => (
                    <Button
                      key={br.name}
                      size="xs"
                      variant={selectedBranch === br.name ? "primary" : "default"}
                      onClick={() => void runBranchDiff(br.name)}
                    >
                      ⎇ {br.name}
                    </Button>
                  ))}
                </div>
              )}

              {diffErr && <Callout tone="danger">{diffErr}</Callout>}

              {(() => {
                const changes = branchChanges ?? diffRes?.changeset?.changes ?? [];
                if (changes.length === 0) {
                  return <Callout tone="success">{t("ontology.noDiff")}</Callout>;
                }
                return (
                  <div className="flex flex-col gap-2">
                    {changes.map((c, idx) => (
                      <div
                        key={idx}
                        className="rounded-lg border px-3 py-2 font-mono-num text-[12px]"
                        style={
                          c.breaking
                            ? { background: "var(--danger-soft)", borderColor: "var(--danger-border)", color: "var(--danger-text)" }
                            : { background: "var(--success-soft)", borderColor: "var(--success-border)", color: "var(--success-text)" }
                        }
                      >
                        <div className="font-bold">
                          {c.breaking ? `[${t("ontology.breakingChange")}] ` : "+ "}
                          {c.kind} {c.path}
                        </div>
                        {c.detail && <div className="mt-0.5 opacity-90">{c.detail}</div>}
                      </div>
                    ))}
                  </div>
                );
              })()}
            </div>
          )}

          {drawerTab === "yaml" && (
            <pre
              className="rounded-lg border p-3.5 text-[11.5px] font-mono-num overflow-x-auto m-0 leading-relaxed"
              style={{ background: "var(--bg-surface-muted)", borderColor: "var(--border-subtle)" }}
            >
              {JSON.stringify(ontology, null, 2)}
            </pre>
          )}

          {drawerTab === "migrations" && (
            <div className="flex flex-col gap-3">
              <MigrationBackfillJobsCard session={session} />
              {migrations.length === 0 ? (
                <div className="text-[12.5px] py-6 text-center" style={{ color: "var(--text-muted)" }}>
                  {t("ontology.noMigrations")}
                </div>
              ) : (
                migrations.map((m) => (
                  <div
                    key={m.key}
                    className="rounded-lg border p-3 text-[12px]"
                    style={{ borderColor: "var(--border-subtle)", background: "var(--bg-surface-muted)" }}
                  >
                    <div className="flex items-center justify-between gap-2">
                      <strong className="font-mono-num">{m.key}</strong>
                      <Badge tone={m.status === "APPLIED" ? "green" : "amber"} mono>{m.status}</Badge>
                    </div>
                    <div className="mt-1 font-mono-num text-[11px]" style={{ color: "var(--text-muted)" }}>
                      {m.type} · v{m.version} · {m.appliedBy}
                    </div>
                  </div>
                ))
              )}
            </div>
          )}
        </div>
      </Drawer>
      <StorageReclaimModal
        open={reclaimModalOpen}
        onClose={() => setReclaimModalOpen(false)}
        session={session}
        defaultObjectType={currentOT?.apiName}
      />
      <StorageReconcileModal
        open={reconcileModalOpen}
        onClose={() => setReconcileModalOpen(false)}
        session={session}
        ontology={ontology}
        defaultObjectType={currentOT?.apiName}
      />
    </div>
  );
}
