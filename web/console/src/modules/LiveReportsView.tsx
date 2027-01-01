import {
  Activity,
  BarChart3,
  BookOpen,
  CalendarClock,
  Download,
  FileArchive,
  FileText,
  GitBranch,
  Play,
  Plus,
  Printer,
  RefreshCw,
  Save,
  Share2,
  ShieldAlert,
  Sliders,
  Table2,
  Trash2,
} from "lucide-react";
import { useCallback, useEffect, useMemo, useState } from "react";
import { useTranslation } from "react-i18next";
import {
  Bar,
  BarChart,
  CartesianGrid,
  Cell,
  Line,
  LineChart,
  Pie,
  PieChart,
  ResponsiveContainer,
  Tooltip as ReTooltip,
  XAxis,
  YAxis,
} from "recharts";
import {
  ApiError,
  createLiveReport,
  createLiveReportSubscription,
  deleteLiveReport,
  deleteLiveReportSubscription,
  downloadLiveReportSnapshot,
  exportLiveReportPDF,
  listLiveReports,
  listLiveReportSnapshots,
  listLiveReportSubscriptions,
  listQuiverBoards,
  listScenarios,
  listVertexGraphViews,
  renderLiveReport,
  replaceLiveReportShares,
  runLiveReportSubscription,
  updateLiveReport,
  updateLiveReportSubscription,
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
import { resolveLabel, translateApiError } from "../i18n/ontology";
import type {
  CompiledOntology,
  EvaluatedLiveReport,
  LiveReport,
  LiveReportParameter,
  LiveReportSection,
  LiveReportSnapshot,
  LiveReportSubscription,
  QuiverBoard,
  SavedObjectSetShare,
  ScenarioMeta,
  VertexGraphView,
} from "../types";
import { ReportDossiersModal } from "../components/ReportDossiersModal";
import { reportParameterText, reportParameterValue } from "../reportParameters";
import { FormattedPropertyValue } from "../utils/propertyRender";
import { saveBlob } from "../utils/saveBlob";
import type { LinkedReport } from "../workspace/navigation";

const REPORT_CHART_COLORS = ["#10b981", "#3b82f6", "#f59e0b", "#8b5cf6", "#ef4444", "#06b6d4"];

interface LiveReportsViewProps {
  ontology: CompiledOntology;
  session: SessionConfig;
  /** The report of a link, which opens as soon as the reports are loaded. */
  linkedReport?: LinkedReport | null;
  onLinkFollowed?: () => void;
}

export function LiveReportsView({ ontology, session, linkedReport = null, onLinkFollowed }: LiveReportsViewProps) {
  const { t } = useTranslation();
  const locale = getCurrentLocale();
  const { toast } = useToast();

  const objectTypeNames = useMemo(
    () => Object.keys(ontology.objectTypes).filter((k) => !k.endsWith("Log")).sort(),
    [ontology],
  );

  const [reports, setReports] = useState<LiveReport[]>([]);
  const [graphViews, setGraphViews] = useState<VertexGraphView[]>([]);
  const [quiverBoards, setQuiverBoards] = useState<QuiverBoard[]>([]);
  const [scenarios, setScenarios] = useState<ScenarioMeta[]>([]);
  const [loadingList, setLoadingList] = useState(false);
  const [searchText, setSearchText] = useState("");
  const [selectedId, setSelectedId] = useState<string>("");

  // Draft editor state
  const [title, setTitle] = useState("");
  const [description, setDescription] = useState("");
  const [visibility, setVisibility] = useState<"PRIVATE" | "SHARED" | "ORG">("PRIVATE");
  const [parameters, setParameters] = useState<LiveReportParameter[]>([]);
  const [runtimeParams, setRuntimeParams] = useState<Record<string, string>>({});
  const [dossierModalOpen, setDossierModalOpen] = useState(false);
  const [sections, setSections] = useState<LiveReportSection[]>([]);
  const [saving, setSaving] = useState(false);

  // Live security-trimmed preview state
  const [evaluated, setEvaluated] = useState<EvaluatedLiveReport | null>(null);
  const [rendering, setRendering] = useState(false);
  const [exportingPdf, setExportingPdf] = useState(false);
  const [pdfReceipt, setPdfReceipt] = useState<{ exportId: string; watermark: string; redacted: string[] } | null>(null);

  // HTTP 428 justification modal
  const [justModalOpen, setJustModalOpen] = useState(false);
  const [justification, setJustification] = useState("");

  // Share modal
  const [shareModalOpen, setShareModalOpen] = useState(false);
  const [shareDrafts, setShareDrafts] = useState<SavedObjectSetShare[]>([]);
  const [newPrincipalKind, setNewPrincipalKind] = useState<"USER" | "GROUP">("GROUP");
  const [newPrincipalId, setNewPrincipalId] = useState("");
  const [newShareRole, setNewShareRole] = useState<"VIEWER" | "EDITOR" | "OWNER">("VIEWER");

  // Scheduled watermarked subscriptions & personal snapshots modal
  const [subModalOpen, setSubModalOpen] = useState(false);
  const [subModalTab, setSubModalTab] = useState<"schedules" | "snapshots">("schedules");
  const [subscriptions, setSubscriptions] = useState<LiveReportSubscription[]>([]);
  const [snapshots, setSnapshots] = useState<LiveReportSnapshot[]>([]);
  const [loadingSubs, setLoadingSubs] = useState(false);
  const [subName, setSubName] = useState("");
  const [subCron, setSubCron] = useState("0 8 * * 1");
  const [subTz, setSubTz] = useState("Asia/Shanghai");
  const [subUsers, setSubUsers] = useState(session.actor || "");
  const [subGroups, setSubGroups] = useState("");
  const [subAttachPdf, setSubAttachPdf] = useState(false);
  const [subTtlHours, setSubTtlHours] = useState("168");
  const [subBusyId, setSubBusyId] = useState("");

  const selectedReport = useMemo(
    () => reports.find((r) => r.reportId === selectedId) ?? null,
    [reports, selectedId],
  );

  const loadAll = useCallback(async () => {
    setLoadingList(true);
    try {
      const [rpts, gvs, qbs, scs] = await Promise.all([
        listLiveReports(session, { q: searchText || undefined }),
        listVertexGraphViews(session).catch(() => [] as VertexGraphView[]),
        listQuiverBoards(session).catch(() => [] as QuiverBoard[]),
        listScenarios(session).catch(() => [] as ScenarioMeta[]),
      ]);
      setReports(rpts);
      setGraphViews(gvs);
      setQuiverBoards(qbs);
      setScenarios(scs);
    } catch (e) {
      toast(translateApiError(e, t), { tone: "danger" });
    } finally {
      setLoadingList(false);
    }
  }, [session, searchText, t, toast]);

  useEffect(() => {
    void loadAll();
  }, [loadAll]);

  const loadSubscriptionsAndSnapshots = useCallback(
    async (reportId: string) => {
      if (!reportId) return;
      setLoadingSubs(true);
      try {
        const [subs, snaps] = await Promise.all([
          listLiveReportSubscriptions(session, reportId).catch(() => [] as LiveReportSubscription[]),
          listLiveReportSnapshots(session, reportId).catch(() => [] as LiveReportSnapshot[]),
        ]);
        setSubscriptions(subs);
        setSnapshots(snaps);
      } finally {
        setLoadingSubs(false);
      }
    },
    [session],
  );

  const cleanedRuntimeParams = useCallback(() => {
    const out: Record<string, unknown> = {};
    for (const [k, v] of Object.entries(runtimeParams)) {
      if (v.trim() !== "") out[k] = reportParameterValue(parameters.find((p) => p.name === k)?.kind ?? "string", v);
    }
    return Object.keys(out).length > 0 ? out : undefined;
  }, [parameters, runtimeParams]);

  /** Parameter values as "label = value"; a required one without a value says that it is missing. */
  const parameterSummary = (values: Record<string, unknown> | undefined) =>
    parameters
      .filter((p) => p.required || values?.[p.name] !== undefined)
      .map((p) => {
        const value = values?.[p.name] ?? p.defaultValue;
        const text = value === undefined || value === null ? t("liveReports.subParamMissing") : reportParameterText(value);
        return `${p.label || p.name} = ${text}`;
      })
      .join(" · ") || t("liveReports.subParamsNone");

  const openSubscriptionModal = async (initialTab: "schedules" | "snapshots" = "schedules") => {
    if (!selectedId) return;
    setSubModalTab(initialTab);
    setSubModalOpen(true);
    await loadSubscriptionsAndSnapshots(selectedId);
  };

  const handleCreateSubscription = async () => {
    if (!selectedId || !subName.trim()) return;
    const recipientUsers = subUsers
      .split(",")
      .map((s) => s.trim())
      .filter(Boolean);
    const recipientGroups = subGroups
      .split(",")
      .map((s) => s.trim())
      .filter(Boolean);
    setSubBusyId("create");
    try {
      const created = await createLiveReportSubscription(session, selectedId, {
        name: subName.trim(),
        cronExpr: subCron.trim(),
        timezone: subTz.trim() || "UTC",
        recipientUsers,
        recipientGroups,
        parameters: cleanedRuntimeParams(),
        attachPdfOnDirectEmail: subAttachPdf,
        snapshotTtlHours: Math.max(1, Math.min(8760, Number(subTtlHours) || 168)),
      });
      toast(t("liveReports.subCreatedToast", { name: created.name }), { tone: "success" });
      setSubName("");
      await loadSubscriptionsAndSnapshots(selectedId);
    } catch (e) {
      toast(translateApiError(e, t), { tone: "danger" });
    } finally {
      setSubBusyId("");
    }
  };

  const handleRunSubscriptionNow = async (subId: string) => {
    if (!selectedId) return;
    setSubBusyId(`run:${subId}`);
    try {
      const res = await runLiveReportSubscription(session, selectedId, subId);
      toast(
        t("liveReports.subRunDoneToast", {
          recipients: res.recipientsResolved,
          snapshots: res.snapshotsCreated,
          groups: res.groupNoticesQueued,
        }),
        { tone: "success" },
      );
      await loadSubscriptionsAndSnapshots(selectedId);
      if (res.snapshotsCreated > 0) {
        setSubModalTab("snapshots");
      }
    } catch (e) {
      toast(translateApiError(e, t), { tone: "danger" });
    } finally {
      setSubBusyId("");
    }
  };

  const handleToggleSubscription = async (sub: LiveReportSubscription) => {
    if (!selectedId) return;
    setSubBusyId(`toggle:${sub.subscriptionId}`);
    try {
      await updateLiveReportSubscription(session, selectedId, sub.subscriptionId, { enabled: !sub.enabled });
      await loadSubscriptionsAndSnapshots(selectedId);
    } catch (e) {
      toast(translateApiError(e, t), { tone: "danger" });
    } finally {
      setSubBusyId("");
    }
  };

  const handleUseCurrentParameters = async (sub: LiveReportSubscription) => {
    if (!selectedId) return;
    setSubBusyId(`params:${sub.subscriptionId}`);
    try {
      await updateLiveReportSubscription(session, selectedId, sub.subscriptionId, { parameters: cleanedRuntimeParams() ?? {} });
      toast(t("liveReports.subParamsSavedToast", { name: sub.name }), { tone: "success" });
      await loadSubscriptionsAndSnapshots(selectedId);
    } catch (e) {
      toast(translateApiError(e, t), { tone: "danger" });
    } finally {
      setSubBusyId("");
    }
  };

  const handleDeleteSubscription = async (subId: string) => {
    if (!selectedId) return;
    setSubBusyId(`del:${subId}`);
    try {
      await deleteLiveReportSubscription(session, selectedId, subId);
      toast(t("liveReports.subDeletedToast"), { tone: "success" });
      await loadSubscriptionsAndSnapshots(selectedId);
    } catch (e) {
      toast(translateApiError(e, t), { tone: "danger" });
    } finally {
      setSubBusyId("");
    }
  };

  const handleDownloadSnapshot = async (snap: LiveReportSnapshot) => {
    setSubBusyId(`dl:${snap.snapshotId}`);
    try {
      const res = await downloadLiveReportSnapshot(session, snap.snapshotId);
      saveBlob(res.blob, res.filename);
      toast(t("liveReports.snapDownloadedToast", { filename: res.filename }), { tone: "success" });
    } catch (e) {
      toast(translateApiError(e, t), { tone: "danger" });
    } finally {
      setSubBusyId("");
    }
  };

  const handleSelectReport = useCallback(
    async (rpt: LiveReport) => {
      setSelectedId(rpt.reportId);
      setTitle(rpt.title);
      setDescription(rpt.description || "");
      setVisibility((rpt.visibility as "PRIVATE" | "SHARED" | "ORG") || "PRIVATE");
      setParameters(rpt.parameters ?? []);
      const initRuntime: Record<string, string> = {};
      for (const p of rpt.parameters ?? []) {
        if (p.defaultValue !== undefined && p.defaultValue !== null) {
          initRuntime[p.name] = reportParameterText(p.defaultValue);
        }
      }
      setRuntimeParams(initRuntime);
      setSections(rpt.sections ?? []);
      setShareDrafts(rpt.shares ?? []);
      setPdfReceipt(null);
      setRendering(true);
      try {
        const ev = await renderLiveReport(session, rpt.reportId);
        setEvaluated(ev);
      } catch (e) {
        setEvaluated(null);
        toast(translateApiError(e, t), { tone: "danger" });
      } finally {
        setRendering(false);
      }
    },
    [session, t, toast],
  );

  useEffect(() => {
    const match = linkedReport && reports.find((r) => r.reportId === linkedReport.reportId);
    if (!match) return;
    onLinkFollowed?.();
    void handleSelectReport(match);
    if (linkedReport.snapshotId) {
      setSubModalTab("snapshots");
      setSubModalOpen(true);
      void loadSubscriptionsAndSnapshots(match.reportId);
    }
  }, [linkedReport, onLinkFollowed, reports, handleSelectReport, loadSubscriptionsAndSnapshots]);

  const startNewReport = () => {
    const defaultOT = objectTypeNames[0] || "";
    const defaultGroupBy = defaultOT
      ? Object.keys(ontology.objectTypes[defaultOT]?.properties ?? {}).find(
          (k) => k === "status" || k === "region" || k === "priority",
        ) || ""
      : "";
    setSelectedId("");
    setTitle(locale === "en-US" ? "Operational Live Briefing" : "实时本体运营简报");
    setDescription("");
    setVisibility("PRIVATE");
    setParameters([]);
    setRuntimeParams({});
    setSections([
      {
        id: "sec_1",
        kind: "markdown",
        title: locale === "en-US" ? "Executive Summary" : "执行摘要",
        markdown:
          locale === "en-US"
            ? "This briefing pulls real-time ontology metrics trimmed to the viewer's permissions."
            : "本简报直接绑定实时本体数据，每次刷新与导出均按查看人实时权限自动裁剪。",
      },
      ...(defaultOT
        ? [
            {
              id: "sec_2",
              kind: "kpi",
              title: locale === "en-US" ? `Total ${defaultOT}` : `${resolveLabel(ontology.objectTypes[defaultOT], locale, defaultOT)}总数`,
              objectType: defaultOT,
              op: "count",
            },
            ...(defaultGroupBy
              ? [
                  {
                    id: "sec_3",
                    kind: "aggregation",
                    title: locale === "en-US" ? `${defaultOT} Breakdown` : `${resolveLabel(ontology.objectTypes[defaultOT], locale, defaultOT)}分布统计`,
                    objectType: defaultOT,
                    groupBy: defaultGroupBy,
                    op: "count",
                    limit: 10,
                  },
                ]
              : []),
            {
              id: "sec_4",
              kind: "table",
              title: locale === "en-US" ? `Live ${defaultOT} Records` : `${resolveLabel(ontology.objectTypes[defaultOT], locale, defaultOT)}明细表`,
              objectType: defaultOT,
              limit: 15,
            },
          ]
        : []),
    ]);
    setEvaluated(null);
    setPdfReceipt(null);
  };

  const addParameter = () => {
    const defaultOT = objectTypeNames[0] || "";
    const idx = parameters.length + 1;
    setParameters((prev) => [
      ...prev,
      {
        name: idx === 1 ? "targetObject" : `param_${idx}`,
        label: idx === 1 ? (locale === "en-US" ? "Target Object" : "目标对象") : `Param ${idx}`,
        kind: idx === 1 && defaultOT ? "objectRef" : "string",
        objectType: idx === 1 ? defaultOT : undefined,
        required: idx === 1,
      },
    ]);
  };

  const updateParameter = (idx: number, patch: Partial<LiveReportParameter>) => {
    setParameters((prev) => prev.map((p, i) => (i === idx ? { ...p, ...patch } : p)));
  };

  const removeParameter = (idx: number) => {
    setParameters((prev) => prev.filter((_, i) => i !== idx));
  };

  const addSection = (kind: LiveReportSection["kind"]) => {
    const defaultOT = objectTypeNames[0] || "";
    const nextIdx = sections.length + 1;
    const base: LiveReportSection = {
      id: `sec_${Date.now()}_${nextIdx}`,
      kind,
      title:
        kind === "markdown"
          ? t("liveReports.sectionKindMarkdown")
          : kind === "kpi"
            ? t("liveReports.sectionKindKpi")
            : kind === "aggregation"
              ? t("liveReports.sectionKindAgg")
              : kind === "chart"
                ? t("viewsDossiersWorkshop.reportSectionChart")
                : kind === "process_summary"
                  ? t("viewsDossiersWorkshop.reportSectionProcess")
                  : kind === "timeseries"
                    ? "Time-Series"
                    : kind === "spatial_map"
                      ? "Spatial Map"
                      : kind === "quiver_card"
                        ? "Quiver Card"
                        : kind === "scenario_summary"
                          ? "Scenario Summary"
                          : kind === "table"
                            ? t("liveReports.sectionKindTable")
                            : t("liveReports.sectionKindGraph"),
    };
    if (kind === "markdown") {
      base.markdown = "";
    } else if (kind === "graph_summary") {
      base.graphViewId = graphViews[0]?.viewId || "";
    } else if (kind === "chart") {
      base.objectType = defaultOT;
      base.chartType = "bar";
      base.op = "count";
    } else if (kind === "process_summary") {
      base.objectType = defaultOT;
      base.slaThresholdSeconds = 3600;
      base.windowDays = 90;
    } else if (kind === "timeseries") {
      base.objectType = defaultOT;
      base.interval = "1h";
      base.op = "avg";
    } else if (kind === "spatial_map") {
      base.objectType = defaultOT;
      base.limit = 50;
    } else if (kind === "quiver_card") {
      base.quiverBoardId = quiverBoards[0]?.boardId || "";
    } else if (kind === "scenario_summary") {
      base.scenarioId = scenarios[0]?.scenarioId || "";
    } else {
      base.objectType = defaultOT;
      if (kind === "kpi" || kind === "aggregation") base.op = "count";
      if (kind === "table") base.limit = 20;
    }
    setSections((prev) => [...prev, base]);
  };

  const updateSection = (idx: number, patch: Partial<LiveReportSection>) => {
    setSections((prev) => prev.map((s, i) => (i === idx ? { ...s, ...patch } : s)));
  };

  const removeSection = (idx: number) => {
    setSections((prev) => prev.filter((_, i) => i !== idx));
  };

  const handleSave = async () => {
    if (!title.trim()) return;
    setSaving(true);
    try {
      let saved: LiveReport;
      if (selectedId) {
        saved = await updateLiveReport(session, selectedId, {
          title: title.trim(),
          description: description.trim(),
          visibility,
          parameters,
          sections,
        });
      } else {
        saved = await createLiveReport(session, {
          title: title.trim(),
          description: description.trim(),
          visibility,
          parameters,
          sections,
        });
      }
      toast(t("liveReports.toastSaved"), { tone: "success" });
      await loadAll();
      await handleSelectReport(saved);
    } catch (e) {
      toast(translateApiError(e, t), { tone: "danger" });
    } finally {
      setSaving(false);
    }
  };

  const handleRefreshLive = async () => {
    if (!selectedId) return;
    setRendering(true);
    try {
      const ev = await renderLiveReport(session, selectedId, cleanedRuntimeParams());
      setEvaluated(ev);
    } catch (e) {
      toast(translateApiError(e, t), { tone: "danger" });
    } finally {
      setRendering(false);
    }
  };

  const handleExportPDF = async (justText?: string) => {
    if (!selectedId) return;
    setExportingPdf(true);
    try {
      const res = await exportLiveReportPDF(session, selectedId, justText, cleanedRuntimeParams());
      const url = URL.createObjectURL(res.blob);
      const a = document.createElement("a");
      a.href = url;
      a.download = res.filename;
      document.body.appendChild(a);
      a.click();
      a.remove();
      setTimeout(() => URL.revokeObjectURL(url), 1000);
      setJustModalOpen(false);
      setJustification("");
      setPdfReceipt({ exportId: res.exportId, watermark: res.watermark, redacted: res.redactedColumns });
      toast(t("liveReports.pdfReceiptTitle"), { tone: "success" });
    } catch (e) {
      if (e instanceof ApiError && e.status === 428) {
        setJustModalOpen(true);
      } else {
        toast(translateApiError(e, t), { tone: "danger" });
      }
    } finally {
      setExportingPdf(false);
    }
  };

  const handleDelete = async () => {
    if (!selectedId) return;
    try {
      await deleteLiveReport(session, selectedId);
      toast(t("liveReports.toastDeleted"), { tone: "success" });
      setSelectedId("");
      setEvaluated(null);
      setSections([]);
      setTitle("");
      await loadAll();
    } catch (e) {
      toast(translateApiError(e, t), { tone: "danger" });
    }
  };

  const handleSaveShares = async () => {
    if (!selectedId) return;
    try {
      const updated = await replaceLiveReportShares(session, selectedId, shareDrafts, visibility);
      setShareDrafts(updated);
      setShareModalOpen(false);
      toast(t("liveReports.toastSharesUpdated"), { tone: "success" });
      await loadAll();
    } catch (e) {
      toast(translateApiError(e, t), { tone: "danger" });
    }
  };

  const canEdit = !selectedReport || selectedReport.myRole === "OWNER" || selectedReport.myRole === "EDITOR";
  const isOwner = !selectedReport || selectedReport.myRole === "OWNER";

  return (
    <div className="p-5 flex flex-col gap-4" data-testid="live-reports-view">
      {/* Header */}
      <div className="flex items-start justify-between gap-4 flex-wrap">
        <div>
          <h2 className="text-[18px] font-semibold flex items-center gap-2" style={{ color: "var(--text-primary)" }}>
            <BookOpen size={18} style={{ color: "var(--accent)" }} />
            {t("liveReports.pageTitle")}
          </h2>
          <p className="text-[12.5px] mt-1" style={{ color: "var(--text-secondary)" }}>
            {t("liveReports.pageSubtitle")}
          </p>
        </div>
        <div className="flex items-center gap-2 flex-wrap">
          <Button
            size="sm"
            variant="primary"
            icon={<Plus size={14} />}
            onClick={startNewReport}
            data-testid="live-reports-new-btn"
          >
            {t("liveReports.btnNewReport")}
          </Button>
          {selectedId && (
            <>
              <Button
                size="sm"
                icon={<RefreshCw size={13} />}
                loading={rendering}
                onClick={() => void handleRefreshLive()}
                data-testid="live-reports-refresh-btn"
              >
                {t("liveReports.btnRefreshLive")}
              </Button>
              <Button size="sm" icon={<Printer size={13} />} onClick={() => window.print()}>
                {t("liveReports.btnPrintView")}
              </Button>
              <Button
                size="sm"
                variant="primary"
                icon={<Download size={13} />}
                loading={exportingPdf}
                onClick={() => void handleExportPDF()}
                data-testid="live-reports-export-pdf-btn"
              >
                {t("liveReports.btnExportPdf")}
              </Button>
              <Button
                size="sm"
                variant="default"
                icon={<FileArchive size={13} />}
                onClick={() => setDossierModalOpen(true)}
                data-testid="open-generate-dossiers-btn"
              >
                {t("viewsDossiersWorkshop.dossierGenerateBtn")}
              </Button>
              <Button
                size="sm"
                icon={<CalendarClock size={13} />}
                onClick={() => void openSubscriptionModal("schedules")}
                data-testid="live-reports-subscriptions-btn"
              >
                {t("liveReports.btnSubscriptions")}
              </Button>
              {isOwner && (
                <Button size="sm" icon={<Share2 size={13} />} onClick={() => setShareModalOpen(true)}>
                  {t("liveReports.btnShare")}
                </Button>
              )}
            </>
          )}
        </div>
      </div>

      {pdfReceipt && (
        <div data-testid="live-reports-pdf-receipt">
          <Callout tone="success" title={t("liveReports.pdfReceiptTitle")}>
            <div className="text-[12px] font-mono-num">
              {t("liveReports.pdfReceiptDesc", { exportId: pdfReceipt.exportId, watermark: pdfReceipt.watermark })}
            </div>
            {pdfReceipt.redacted.length > 0 && (
              <div className="text-[11.5px] mt-1">
                {t("liveReports.metaRedacted")}: {pdfReceipt.redacted.join(", ")}
              </div>
            )}
          </Callout>
        </div>
      )}

      {/* 3-Column Workspace: Saved List | Declarative Composer | Live Security-Trimmed Preview */}
      <div className="grid grid-cols-12 gap-4 items-start">
        {/* Left: Report list */}
        <Card className="col-span-12 lg:col-span-3">
          <CardHeader title={t("liveReports.listTitle")} />
          <CardBody className="flex flex-col gap-2.5">
            <Input
              value={searchText}
              onChange={(e) => setSearchText(e.target.value)}
              placeholder={t("liveReports.searchPlaceholder")}
            />
            {loadingList ? (
              <div className="py-6 flex justify-center">
                <Spinner />
              </div>
            ) : reports.length === 0 ? (
              <EmptyState title={t("liveReports.emptyList")} />
            ) : (
              <div className="flex flex-col gap-1.5">
                {reports.map((r) => {
                  const active = r.reportId === selectedId;
                  return (
                    <button
                      key={r.reportId}
                      type="button"
                      onClick={() => void handleSelectReport(r)}
                      className="text-left rounded-lg border px-3 py-2.5 transition-all"
                      style={{
                        background: active ? "var(--accent-soft)" : "var(--bg-surface)",
                        borderColor: active ? "var(--accent)" : "var(--border-subtle)",
                      }}
                    >
                      <div className="flex items-center justify-between gap-2">
                        <strong className="text-[12.5px] truncate" style={{ color: "var(--text-primary)" }}>
                          {r.title}
                        </strong>
                        <Badge tone={r.visibility === "ORG" ? "green" : r.visibility === "SHARED" ? "blue" : "neutral"}>
                          {r.visibility}
                        </Badge>
                      </div>
                      <div className="text-[11px] mt-1 flex items-center justify-between" style={{ color: "var(--text-muted)" }}>
                        <span>{r.createdBy}</span>
                        <span>{r.sections?.length ?? 0}</span>
                      </div>
                    </button>
                  );
                })}
              </div>
            )}
          </CardBody>
        </Card>

        {/* Middle: Declarative Section Composer */}
        <Card className="col-span-12 lg:col-span-4">
          <CardHeader
            title={selectedId ? t("common.edit") : t("liveReports.btnNewReport")}
            action={
              <div className="flex items-center gap-1.5">
                {canEdit && (
                  <Button
                    size="xs"
                    variant="primary"
                    icon={<Save size={12} />}
                    loading={saving}
                    disabled={!title.trim()}
                    onClick={() => void handleSave()}
                    data-testid="live-reports-save-btn"
                  >
                    {t("liveReports.btnSave")}
                  </Button>
                )}
                {selectedId && isOwner && (
                  <Button size="xs" variant="danger" icon={<Trash2 size={12} />} onClick={() => void handleDelete()}>
                    {t("liveReports.btnDelete")}
                  </Button>
                )}
              </div>
            }
          />
          <CardBody className="flex flex-col gap-3">
            <div>
              <FieldLabel required>{t("liveReports.editorTitle")}</FieldLabel>
              <Input
                value={title}
                onChange={(e) => setTitle(e.target.value)}
                placeholder={t("liveReports.editorTitlePlaceholder")}
                disabled={!canEdit}
                className="w-full"
                data-testid="live-reports-title-input"
              />
            </div>
            <div>
              <FieldLabel>{t("liveReports.editorDesc")}</FieldLabel>
              <Input
                value={description}
                onChange={(e) => setDescription(e.target.value)}
                placeholder={t("liveReports.editorDescPlaceholder")}
                disabled={!canEdit}
                className="w-full"
              />
            </div>
            <div>
              <FieldLabel>{t("liveReports.editorVis")}</FieldLabel>
              <Select
                value={visibility}
                onChange={(e) => setVisibility(e.target.value as "PRIVATE" | "SHARED" | "ORG")}
                disabled={!isOwner}
                className="w-full"
              >
                <option value="PRIVATE">{t("vertexGraph.visPrivate")}</option>
                <option value="SHARED">{t("vertexGraph.visShared")}</option>
                <option value="ORG">{t("vertexGraph.visOrg")}</option>
              </Select>
            </div>

            {/* Parameterized Dossier Template Parameters */}
            <div className="pt-2 border-t" style={{ borderColor: "var(--border-subtle)" }} data-testid="report-parameters-editor">
              <div className="flex items-center justify-between gap-2 mb-2">
                <strong className="text-[12.5px] flex items-center gap-1.5" style={{ color: "var(--text-primary)" }}>
                  <Sliders size={12} /> {t("viewsDossiersWorkshop.reportParamsTitle")}
                </strong>
                {canEdit && (
                  <Button size="xs" icon={<Plus size={11} />} onClick={addParameter} data-testid="report-add-param-btn">
                    {t("viewsDossiersWorkshop.reportParamsAdd")}
                  </Button>
                )}
              </div>
              {parameters.length === 0 ? (
                <div className="text-[11.5px] mb-2" style={{ color: "var(--text-muted)" }}>
                  {t("viewsDossiersWorkshop.reportParamsEmpty")}
                </div>
              ) : (
                <div className="flex flex-col gap-1.5 mb-2">
                  {parameters.map((p, pi) => (
                    <div
                      key={`${p.name}-${pi}`}
                      className="rounded-lg border p-2 grid grid-cols-12 gap-1.5 items-center"
                      style={{ background: "var(--bg-subtle)", borderColor: "var(--border-subtle)" }}
                    >
                      <Input
                        className="col-span-4 h-7 text-[11.5px]"
                        value={p.name}
                        disabled={!canEdit}
                        placeholder="name"
                        onChange={(e) => updateParameter(pi, { name: e.target.value })}
                      />
                      <Select
                        className="col-span-3 h-7 text-[11.5px]"
                        value={p.kind}
                        disabled={!canEdit}
                        onChange={(e) => updateParameter(pi, { kind: e.target.value, defaultValue: undefined })}
                      >
                        <option value="objectRef">objectRef</option>
                        <option value="objectSet">objectSet</option>
                        <option value="string">string</option>
                        <option value="date">date</option>
                        <option value="timestamp">timestamp</option>
                      </Select>
                      {(p.kind === "objectRef" || p.kind === "objectSet") ? (
                        <Select
                          className="col-span-4 h-7 text-[11.5px]"
                          value={p.objectType || ""}
                          disabled={!canEdit}
                          onChange={(e) => updateParameter(pi, { objectType: e.target.value })}
                        >
                          <option value="">ObjectType</option>
                          {objectTypeNames.map((otn) => (
                            <option key={otn} value={otn}>
                              {otn}
                            </option>
                          ))}
                        </Select>
                      ) : (
                        <Input
                          className="col-span-4 h-7 text-[11.5px]"
                          value={p.defaultValue !== undefined ? String(p.defaultValue) : ""}
                          disabled={!canEdit}
                          placeholder="default"
                          onChange={(e) => updateParameter(pi, { defaultValue: e.target.value || undefined })}
                        />
                      )}
                      {canEdit && (
                        <Button
                          size="xs"
                          variant="ghost"
                          className="col-span-1"
                          icon={<Trash2 size={11} />}
                          onClick={() => removeParameter(pi)}
                        />
                      )}
                    </div>
                  ))}
                </div>
              )}
            </div>

            <div className="pt-1 border-t" style={{ borderColor: "var(--border-subtle)" }}>
              <div className="flex items-center justify-between gap-2 mb-2">
                <strong className="text-[12.5px]" style={{ color: "var(--text-primary)" }}>
                  {t("liveReports.sectionsTitle")}
                </strong>
              </div>
              {canEdit && (
                <div className="flex flex-wrap gap-1.5 mb-3">
                  <Button size="xs" icon={<FileText size={11} />} onClick={() => addSection("markdown")}>
                    {t("liveReports.btnAddMarkdown")}
                  </Button>
                  <Button size="xs" icon={<BarChart3 size={11} />} onClick={() => addSection("kpi")}>
                    {t("liveReports.btnAddKpi")}
                  </Button>
                  <Button size="xs" icon={<BarChart3 size={11} />} onClick={() => addSection("aggregation")}>
                    {t("liveReports.btnAddAgg")}
                  </Button>
                  <Button size="xs" icon={<BarChart3 size={11} />} onClick={() => addSection("chart")}>
                    {t("viewsDossiersWorkshop.reportSectionChart")}
                  </Button>
                  <Button size="xs" icon={<Activity size={11} />} onClick={() => addSection("process_summary")}>
                    {t("viewsDossiersWorkshop.reportSectionProcess")}
                  </Button>
                  <Button size="xs" icon={<Table2 size={11} />} onClick={() => addSection("table")}>
                    {t("liveReports.btnAddTable")}
                  </Button>
                  <Button size="xs" icon={<GitBranch size={11} />} onClick={() => addSection("graph_summary")}>
                    {t("liveReports.btnAddGraph")}
                  </Button>
                  <Button size="xs" icon={<Activity size={11} />} onClick={() => addSection("timeseries")} data-testid="report-add-timeseries-btn">
                    Time-Series
                  </Button>
                  <Button size="xs" icon={<BarChart3 size={11} />} onClick={() => addSection("spatial_map")} data-testid="report-add-spatial-btn">
                    Spatial Map
                  </Button>
                  <Button size="xs" icon={<BarChart3 size={11} />} onClick={() => addSection("quiver_card")} data-testid="report-add-quiver-btn">
                    Quiver Card
                  </Button>
                  <Button size="xs" icon={<GitBranch size={11} />} onClick={() => addSection("scenario_summary")} data-testid="report-add-scenario-btn">
                    Scenario Delta
                  </Button>
                </div>
              )}

              <div className="flex flex-col gap-2.5 max-h-[520px] overflow-y-auto pr-1">
                {sections.map((sec, idx) => {
                  const ot = sec.objectType ? ontology.objectTypes[sec.objectType] : undefined;
                  const propNames = ot ? Object.keys(ot.properties) : [];
                  return (
                    <div
                      key={sec.id}
                      className="rounded-lg border p-2.5 flex flex-col gap-2"
                      style={{ background: "var(--bg-subtle)", borderColor: "var(--border-subtle)" }}
                    >
                      <div className="flex items-center justify-between gap-2">
                        <Badge tone="blue">{sec.kind}</Badge>
                        {canEdit && (
                          <Button size="xs" variant="ghost" icon={<Trash2 size={11} />} onClick={() => removeSection(idx)} />
                        )}
                      </div>
                      <Input
                        value={sec.title}
                        onChange={(e) => updateSection(idx, { title: e.target.value })}
                        placeholder={t("liveReports.fieldSectionTitle")}
                        disabled={!canEdit}
                      />
                      {sec.kind === "markdown" && (
                        <Textarea
                          rows={3}
                          value={sec.markdown || ""}
                          onChange={(e) => updateSection(idx, { markdown: e.target.value })}
                          placeholder={t("liveReports.fieldMarkdown")}
                          disabled={!canEdit}
                        />
                      )}
                      {(sec.kind === "kpi" || sec.kind === "aggregation" || sec.kind === "chart" || sec.kind === "table" || sec.kind === "process_summary") && (
                        <>
                          <Select
                            value={sec.objectType || ""}
                            onChange={(e) => updateSection(idx, { objectType: e.target.value, groupBy: "", field: "" })}
                            disabled={!canEdit}
                            className="w-full"
                          >
                            <option value="">{t("liveReports.fieldObjectType")}</option>
                            {objectTypeNames.map((name) => (
                              <option key={name} value={name}>
                                {resolveLabel(ontology.objectTypes[name], locale, name)} ({name})
                              </option>
                            ))}
                          </Select>
                          {sec.kind === "chart" && (
                            <Select
                              value={sec.chartType || "bar"}
                              onChange={(e) => updateSection(idx, { chartType: e.target.value })}
                              disabled={!canEdit}
                              className="w-full"
                            >
                              <option value="bar">bar</option>
                              <option value="line">line</option>
                              <option value="pie">pie</option>
                            </Select>
                          )}
                          {(sec.kind === "kpi" || sec.kind === "aggregation" || sec.kind === "chart") && (
                            <div className="grid grid-cols-2 gap-2">
                              <Select
                                value={sec.op || "count"}
                                onChange={(e) => updateSection(idx, { op: e.target.value })}
                                disabled={!canEdit}
                              >
                                <option value="count">count</option>
                                <option value="sum">sum</option>
                                <option value="avg">avg</option>
                                <option value="min">min</option>
                                <option value="max">max</option>
                                <option value="countDistinct">countDistinct</option>
                              </Select>
                              <Select
                                value={sec.field || ""}
                                onChange={(e) => updateSection(idx, { field: e.target.value })}
                                disabled={!canEdit}
                              >
                                <option value="">{t("liveReports.fieldAggField")}</option>
                                {propNames.map((pn) => (
                                  <option key={pn} value={pn}>
                                    {resolveLabel(ot?.properties[pn], locale, pn)}
                                  </option>
                                ))}
                              </Select>
                            </div>
                          )}
                          {(sec.kind === "aggregation" || sec.kind === "chart") && (
                            <Select
                              value={sec.groupBy || ""}
                              onChange={(e) => updateSection(idx, { groupBy: e.target.value })}
                              disabled={!canEdit}
                              className="w-full"
                            >
                              <option value="">{t("liveReports.fieldGroupBy")}</option>
                              {propNames.map((pn) => (
                                <option key={pn} value={pn}>
                                  {resolveLabel(ot?.properties[pn], locale, pn)}
                                </option>
                              ))}
                            </Select>
                          )}
                          {(sec.kind === "kpi" || sec.kind === "aggregation" || sec.kind === "chart") && (
                            <Input
                              value={sec.unit || ""}
                              onChange={(e) => updateSection(idx, { unit: e.target.value })}
                              placeholder={t("liveReports.fieldUnit")}
                              disabled={!canEdit}
                            />
                          )}
                        </>
                      )}
                      {sec.kind === "graph_summary" && (
                        <Select
                          value={sec.graphViewId || ""}
                          onChange={(e) => updateSection(idx, { graphViewId: e.target.value })}
                          disabled={!canEdit}
                          className="w-full"
                        >
                          <option value="">{t("liveReports.fieldGraphView")}</option>
                          {graphViews.map((g) => (
                            <option key={g.viewId} value={g.viewId}>
                              {g.name}
                            </option>
                          ))}
                        </Select>
                      )}
                      {sec.kind === "timeseries" && (
                        <div className="flex flex-col gap-2">
                          <Select
                            value={sec.objectType || ""}
                            onChange={(e) => updateSection(idx, { objectType: e.target.value, field: "" })}
                            disabled={!canEdit}
                            className="w-full"
                          >
                            <option value="">{t("liveReports.fieldObjectType")}</option>
                            {objectTypeNames.map((name) => (
                              <option key={name} value={name}>{name}</option>
                            ))}
                          </Select>
                          <div className="grid grid-cols-2 gap-2">
                            <Input
                              value={sec.objectPk || ""}
                              onChange={(e) => updateSection(idx, { objectPk: e.target.value })}
                              placeholder="objectPk (e.g. ENG-01)"
                              disabled={!canEdit}
                            />
                            <Input
                              value={sec.field || ""}
                              onChange={(e) => updateSection(idx, { field: e.target.value })}
                              placeholder="timeseries property"
                              disabled={!canEdit}
                            />
                          </div>
                        </div>
                      )}
                      {sec.kind === "spatial_map" && (
                        <div className="grid grid-cols-2 gap-2">
                          <Select
                            value={sec.objectType || ""}
                            onChange={(e) => updateSection(idx, { objectType: e.target.value, geoProperty: "" })}
                            disabled={!canEdit}
                          >
                            <option value="">{t("liveReports.fieldObjectType")}</option>
                            {objectTypeNames.map((name) => (
                              <option key={name} value={name}>{name}</option>
                            ))}
                          </Select>
                          <Input
                            value={sec.geoProperty || ""}
                            onChange={(e) => updateSection(idx, { geoProperty: e.target.value })}
                            placeholder="geoProperty"
                            disabled={!canEdit}
                          />
                        </div>
                      )}
                      {sec.kind === "quiver_card" && (
                        <div className="grid grid-cols-2 gap-2">
                          <Select
                            value={sec.quiverBoardId || ""}
                            onChange={(e) => updateSection(idx, { quiverBoardId: e.target.value })}
                            disabled={!canEdit}
                          >
                            <option value="">Quiver Board</option>
                            {quiverBoards.map((b) => (
                              <option key={b.boardId} value={b.boardId}>{b.name}</option>
                            ))}
                          </Select>
                          <Input
                            value={sec.quiverCardId || ""}
                            onChange={(e) => updateSection(idx, { quiverCardId: e.target.value })}
                            placeholder="cardId (optional)"
                            disabled={!canEdit}
                          />
                        </div>
                      )}
                      {sec.kind === "scenario_summary" && (
                        <Select
                          value={sec.scenarioId || ""}
                          onChange={(e) => updateSection(idx, { scenarioId: e.target.value })}
                          disabled={!canEdit}
                          className="w-full"
                        >
                          <option value="">Scenario</option>
                          {scenarios.map((sc) => (
                            <option key={sc.scenarioId} value={sc.scenarioId}>
                              {sc.name} ({sc.status})
                            </option>
                          ))}
                        </Select>
                      )}
                    </div>
                  );
                })}
              </div>
            </div>
          </CardBody>
        </Card>

        {/* Right: Live Security-Trimmed Briefing Preview */}
        <Card className="col-span-12 lg:col-span-5">
          <CardHeader title={t("liveReports.previewTitle")} />
          <CardBody className="flex flex-col gap-3">
            {parameters.length > 0 && selectedId && (
              <div
                className="rounded-lg border p-2.5 flex flex-col gap-2"
                style={{ background: "var(--bg-subtle)", borderColor: "var(--border-subtle)" }}
                data-testid="report-runtime-params-bar"
              >
                <div className="flex items-center justify-between gap-2">
                  <span className="text-[11.5px] font-semibold" style={{ color: "var(--text-primary)" }}>
                    {t("viewsDossiersWorkshop.reportParamsRunBar")}
                  </span>
                  <Button size="xs" variant="primary" icon={<Play size={11} />} onClick={() => void handleRefreshLive()}>
                    {t("liveReports.btnRefreshLive")}
                  </Button>
                </div>
                <div className="grid grid-cols-2 gap-2">
                  {parameters.map((p) => (
                    <Input
                      key={p.name}
                      value={runtimeParams[p.name] ?? ""}
                      onChange={(e) => setRuntimeParams((prev) => ({ ...prev, [p.name]: e.target.value }))}
                      placeholder={`${p.label || p.name} (${p.kind})`}
                      className="h-7 text-[11.5px]"
                    />
                  ))}
                </div>
              </div>
            )}
            <Callout tone="info">{t("liveReports.previewHint")}</Callout>
            {rendering ? (
              <div className="py-12 flex justify-center">
                <Spinner />
              </div>
            ) : !evaluated ? (
              <EmptyState title={t("liveReports.emptyList")} />
            ) : (
              <div className="flex flex-col gap-4" data-testid="live-reports-preview">
                {evaluated.preview && (
                  <div data-testid="report-preview-notice">
                    <Callout tone="warning" title={t("liveReports.previewIncompleteTitle")}>
                      {t("liveReports.previewIncompleteDesc", {
                        params: (evaluated.missingParameters ?? [])
                          .map((name) => parameters.find((p) => p.name === name)?.label || name)
                          .join(", "),
                      })}
                    </Callout>
                  </div>
                )}
                <div
                  className="rounded-lg border p-3.5"
                  style={{ background: "var(--bg-subtle)", borderColor: "var(--border-subtle)" }}
                >
                  <h3 className="text-[16px] font-semibold" style={{ color: "var(--text-primary)" }}>
                    {evaluated.title}
                  </h3>
                  {evaluated.description && (
                    <p className="text-[12px] mt-0.5" style={{ color: "var(--text-secondary)" }}>
                      {evaluated.description}
                    </p>
                  )}
                  <div className="flex flex-wrap gap-2 mt-2.5 text-[11px]">
                    <Badge tone="blue">
                      {t("liveReports.metaActor")}: {evaluated.actor}
                    </Badge>
                    <Badge tone="neutral">
                      {t("liveReports.metaBranch")}: {evaluated.branch}
                    </Badge>
                    <Badge tone={evaluated.sensitivity === "RESTRICTED" || evaluated.sensitivity === "CONFIDENTIAL" ? "amber" : "green"}>
                      {t("liveReports.metaSensitivity")}: {evaluated.sensitivity}
                    </Badge>
                    {evaluated.redactedColumns.length > 0 && (
                      <Badge tone="red">
                        {t("liveReports.metaRedacted")}: {evaluated.redactedColumns.join(", ")}
                      </Badge>
                    )}
                    {evaluated.markingsSeen.length > 0 && (
                      <Badge tone="amber">
                        {t("liveReports.metaMarkings")}: {evaluated.markingsSeen.join(", ")}
                      </Badge>
                    )}
                  </div>
                </div>

                {evaluated.sections.map((sec, idx) => {
                  const ot = sec.objectType ? ontology.objectTypes[sec.objectType] : undefined;
                  return (
                    <div
                      key={sec.id}
                      className="rounded-lg border p-3.5 flex flex-col gap-2"
                      style={{ background: "var(--bg-surface)", borderColor: "var(--border-subtle)" }}
                    >
                      <strong className="text-[13.5px]" style={{ color: "var(--text-primary)" }}>
                        {idx + 1}. {sec.title}
                      </strong>
                      {sec.error ? (
                        <Callout tone="danger">{sec.error}</Callout>
                      ) : sec.kind === "markdown" ? (
                        <p className="text-[12.5px] whitespace-pre-wrap leading-relaxed" style={{ color: "var(--text-secondary)" }}>
                          {sec.markdown}
                        </p>
                      ) : sec.kind === "kpi" ? (
                        <div className="text-[24px] font-bold font-mono-num" style={{ color: "var(--accent)" }}>
                          {sec.metricValue !== null && sec.metricValue !== undefined
                            ? Number.isInteger(sec.metricValue)
                              ? sec.metricValue.toLocaleString()
                              : sec.metricValue.toFixed(2)
                            : "—"}
                          {sec.unit ? <span className="text-[13px] font-normal ml-1.5">{sec.unit}</span> : null}
                        </div>
                      ) : sec.kind === "aggregation" ? (
                        !sec.buckets || sec.buckets.length === 0 ? (
                          <span className="text-[12px]" style={{ color: "var(--text-muted)" }}>
                            {t("liveReports.noRows")}
                          </span>
                        ) : (
                          <div className="flex flex-col gap-1.5">
                            {(() => {
                              const maxVal = Math.max(...sec.buckets.map((b) => b.value), 1);
                              return sec.buckets.map((b) => (
                                <div key={b.key} className="flex items-center gap-2 text-[12px]">
                                  <span className="w-28 truncate" style={{ color: "var(--text-secondary)" }}>
                                    {b.key}
                                  </span>
                                  <div className="flex-1 h-2.5 rounded overflow-hidden" style={{ background: "var(--bg-subtle)" }}>
                                    <div
                                      className="h-full rounded"
                                      style={{ width: `${Math.max(4, (b.value / maxVal) * 100)}%`, background: "var(--accent)" }}
                                    />
                                  </div>
                                  <span className="w-16 text-right font-mono-num">
                                    {Number.isInteger(b.value) ? b.value : b.value.toFixed(2)}
                                    {sec.unit ? ` ${sec.unit}` : ""}
                                  </span>
                                </div>
                              ));
                            })()}
                          </div>
                        )
                      ) : sec.kind === "chart" ? (
                        !sec.buckets || sec.buckets.length === 0 ? (
                          <span className="text-[12px]" style={{ color: "var(--text-muted)" }}>
                            {t("liveReports.noRows")}
                          </span>
                        ) : (
                          <div className="h-[190px] w-full">
                            <ResponsiveContainer width="100%" height="100%">
                              {sec.chartType === "line" ? (
                                <LineChart data={sec.buckets}>
                                  <CartesianGrid strokeDasharray="3 3" stroke="var(--border-subtle)" />
                                  <XAxis dataKey="key" tick={{ fontSize: 11 }} />
                                  <YAxis tick={{ fontSize: 11 }} />
                                  <ReTooltip />
                                  <Line type="monotone" dataKey="value" stroke="#10b981" strokeWidth={2} isAnimationActive={false} />
                                </LineChart>
                              ) : sec.chartType === "pie" ? (
                                <PieChart>
                                  <Pie data={sec.buckets} dataKey="value" nameKey="key" outerRadius={68} isAnimationActive={false}>
                                    {sec.buckets.map((b, bi) => (
                                      <Cell key={b.key} fill={REPORT_CHART_COLORS[bi % REPORT_CHART_COLORS.length]} />
                                    ))}
                                  </Pie>
                                  <ReTooltip />
                                </PieChart>
                              ) : (
                                <BarChart data={sec.buckets}>
                                  <CartesianGrid strokeDasharray="3 3" stroke="var(--border-subtle)" />
                                  <XAxis dataKey="key" tick={{ fontSize: 11 }} />
                                  <YAxis tick={{ fontSize: 11 }} />
                                  <ReTooltip />
                                  <Bar dataKey="value" fill="#10b981" radius={[4, 4, 0, 0]} isAnimationActive={false} />
                                </BarChart>
                              )}
                            </ResponsiveContainer>
                          </div>
                        )
                      ) : sec.kind === "process_summary" ? (
                        !sec.processSummary ? (
                          <span className="text-[12px]" style={{ color: "var(--text-muted)" }}>
                            {t("liveReports.noRows")}
                          </span>
                        ) : (
                          <div className="flex flex-col gap-2 text-[12px]">
                            <div className="flex flex-wrap gap-2">
                              <Badge tone="blue" mono>Cases: {sec.processSummary.totalCases}</Badge>
                              <Badge tone={sec.processSummary.slaBreachCases > 0 ? "red" : "green"} mono>
                                SLA: {sec.processSummary.slaBreachCases}
                              </Badge>
                              <Badge tone="neutral" mono>Avg: {sec.processSummary.avgCycleSeconds.toFixed(1)}s</Badge>
                            </div>
                            {(sec.processSummary.bottlenecks ?? []).map((edge, ei) => (
                              <div key={ei} className="font-mono-num text-[11.5px]" style={{ color: "var(--text-secondary)" }}>
                                {edge.from} → {edge.to} ({edge.transitionCount} · {edge.avgSeconds.toFixed(1)}s)
                              </div>
                            ))}
                          </div>
                        )
                      ) : sec.kind === "table" ? (
                        !sec.rows || sec.rows.length === 0 ? (
                          <span className="text-[12px]" style={{ color: "var(--text-muted)" }}>
                            {t("liveReports.noRows")}
                          </span>
                        ) : (
                          <div className="overflow-x-auto">
                            <table className="w-full text-[11.5px] border-collapse">
                              <thead>
                                <tr style={{ borderBottom: "1px solid var(--border-subtle)" }}>
                                  {(sec.columns ?? []).slice(0, 6).map((col) => (
                                    <th key={col} className="text-left py-1.5 px-2 font-medium" style={{ color: "var(--text-muted)" }}>
                                      {resolveLabel(ot?.properties[col], locale, col)}
                                    </th>
                                  ))}
                                </tr>
                              </thead>
                              <tbody>
                                {sec.rows.slice(0, 15).map((row, ri) => (
                                  <tr key={String(row._pk ?? ri)} style={{ borderBottom: "1px solid var(--border-subtle)" }}>
                                    {(sec.columns ?? []).slice(0, 6).map((col) => (
                                      <td key={col} className="py-1.5 px-2">
                                        <FormattedPropertyValue
                                          value={row[col]}
                                          property={ot?.properties[col]}
                                          ontology={ontology}
                                          locale={locale}
                                        />
                                      </td>
                                    ))}
                                  </tr>
                                ))}
                              </tbody>
                            </table>
                          </div>
                        )
                      ) : sec.kind === "timeseries" ? (
                        !sec.timeseriesPoints || sec.timeseriesPoints.length === 0 ? (
                          <span className="text-[12px]" style={{ color: "var(--text-muted)" }}>
                            {t("liveReports.noRows")}
                          </span>
                        ) : (
                          <div className="flex flex-col gap-2" data-testid="report-section-timeseries">
                            {sec.timeseriesStats && (
                              <div className="flex flex-wrap gap-2 text-[11px]">
                                <Badge tone="blue" mono>Points: {sec.timeseriesStats.count}</Badge>
                                <Badge tone="neutral" mono>Min: {sec.timeseriesStats.min.toFixed(2)}{sec.unit ? ` ${sec.unit}` : ""}</Badge>
                                <Badge tone="neutral" mono>Avg: {sec.timeseriesStats.avg.toFixed(2)}{sec.unit ? ` ${sec.unit}` : ""}</Badge>
                                <Badge tone="green" mono>Max: {sec.timeseriesStats.max.toFixed(2)}{sec.unit ? ` ${sec.unit}` : ""}</Badge>
                              </div>
                            )}
                            <div style={{ width: "100%", height: 180 }}>
                              <ResponsiveContainer width="100%" height="100%">
                                <LineChart data={sec.timeseriesPoints}>
                                  <CartesianGrid strokeDasharray="3 3" stroke="var(--border-subtle)" />
                                  <XAxis dataKey="timestamp" tick={{ fontSize: 10 }} />
                                  <YAxis tick={{ fontSize: 10 }} />
                                  <ReTooltip />
                                  <Line type="monotone" dataKey="value" stroke="#3b82f6" strokeWidth={2} dot={false} isAnimationActive={false} />
                                </LineChart>
                              </ResponsiveContainer>
                            </div>
                          </div>
                        )
                      ) : sec.kind === "spatial_map" ? (
                        !sec.spatialFeatures || sec.spatialFeatures.length === 0 ? (
                          <span className="text-[12px]" style={{ color: "var(--text-muted)" }}>
                            {t("liveReports.noRows")}
                          </span>
                        ) : (
                          <div className="flex flex-col gap-2" data-testid="report-section-spatial-map">
                            <Badge tone="green" mono>{sec.spatialFeatures.length} features</Badge>
                            <div className="grid grid-cols-1 sm:grid-cols-2 gap-1.5">
                              {sec.spatialFeatures.slice(0, 12).map((ft) => (
                                <div
                                  key={ft.pk}
                                  className="rounded border px-2 py-1 text-[11.5px] flex items-center justify-between gap-2"
                                  style={{ borderColor: "var(--border-subtle)", background: "var(--bg-surface-muted)" }}
                                >
                                  <span className="truncate font-medium">{ft.title || ft.pk}</span>
                                  <span className="font-mono-num text-[10.5px]" style={{ color: "var(--text-muted)" }}>
                                    {ft.lat.toFixed(3)}, {ft.lon.toFixed(3)}
                                  </span>
                                </div>
                              ))}
                            </div>
                          </div>
                        )
                      ) : sec.kind === "quiver_card" ? (
                        !sec.quiverCard ? (
                          <span className="text-[12px]" style={{ color: "var(--text-muted)" }}>
                            {t("liveReports.noRows")}
                          </span>
                        ) : (
                          <div className="flex flex-col gap-2" data-testid="report-section-quiver-card">
                            <div className="text-[11.5px]" style={{ color: "var(--text-muted)" }}>
                              {sec.quiverCard.boardName || sec.quiverCard.boardId} · {sec.quiverCard.cardTitle || sec.quiverCard.cardId}
                            </div>
                            {sec.quiverCard.metricValue !== undefined && sec.quiverCard.metricValue !== null ? (
                              <div className="text-[20px] font-bold font-mono-num" style={{ color: "var(--accent)" }}>
                                {sec.quiverCard.metricValue}{sec.quiverCard.unit ? ` ${sec.quiverCard.unit}` : ""}
                              </div>
                            ) : (sec.quiverCard.buckets?.length ?? 0) > 0 ? (
                              <div className="flex flex-col gap-1">
                                {(sec.quiverCard.buckets ?? []).map((b) => (
                                  <div key={b.key} className="flex items-center justify-between text-[12px]">
                                    <span>{b.key}</span>
                                    <span className="font-mono-num font-semibold">{b.value}</span>
                                  </div>
                                ))}
                              </div>
                            ) : null}
                          </div>
                        )
                      ) : sec.kind === "scenario_summary" ? (
                        !sec.scenarioSummary ? (
                          <span className="text-[12px]" style={{ color: "var(--text-muted)" }}>
                            {t("liveReports.noRows")}
                          </span>
                        ) : (
                          <div className="flex flex-col gap-2" data-testid="report-section-scenario-summary">
                            <div className="flex flex-wrap gap-2">
                              <Badge tone="blue">{sec.scenarioSummary.title || sec.scenarioSummary.scenarioId}</Badge>
                              <Badge tone="green" mono>+{sec.scenarioSummary.createdCount}</Badge>
                              <Badge tone="amber" mono>~{sec.scenarioSummary.modifiedCount}</Badge>
                              <Badge tone="red" mono>-{sec.scenarioSummary.deletedCount}</Badge>
                            </div>
                            {(sec.scenarioSummary.sampleChanges ?? []).slice(0, 8).map((ch, ci) => (
                              <div key={`${ch.objectType}-${ch.pk}-${ci}`} className="font-mono-num text-[11px]" style={{ color: "var(--text-secondary)" }}>
                                [{ch.op}] {ch.objectType}:{ch.pk} {ch.changedFields?.length ? `(${ch.changedFields.join(", ")})` : ""}
                              </div>
                            ))}
                          </div>
                        )
                      ) : (
                        <div className="text-[12.5px]" style={{ color: "var(--text-secondary)" }}>
                          <strong>{sec.graphViewName || "—"}</strong> ·{" "}
                          {t("liveReports.graphNodesEdges", {
                            nodes: sec.graphNodeCount ?? 0,
                            edges: sec.graphEdgeCount ?? 0,
                          })}
                        </div>
                      )}
                    </div>
                  );
                })}
              </div>
            )}
          </CardBody>
        </Card>
      </div>

      {/* HTTP 428 Sensitive Report Export Justification Modal */}
      <Modal
        open={justModalOpen}
        onClose={() => setJustModalOpen(false)}
        title={t("liveReports.pdf428Title")}
      >
        <div className="flex flex-col gap-3">
          <Callout tone="warning" title={t("liveReports.pdf428Title")}>
            <div className="flex items-start gap-2">
              <ShieldAlert size={15} className="shrink-0 mt-0.5" />
              <span>{t("liveReports.pdf428Desc")}</span>
            </div>
          </Callout>
          <Textarea
            rows={3}
            value={justification}
            onChange={(e) => setJustification(e.target.value)}
            placeholder={t("liveReports.pdf428Placeholder")}
            data-testid="live-reports-428-input"
          />
          <div className="flex justify-end gap-2">
            <Button size="sm" onClick={() => setJustModalOpen(false)}>
              {t("common.cancel")}
            </Button>
            <Button
              size="sm"
              variant="primary"
              disabled={justification.trim().length < 8}
              loading={exportingPdf}
              onClick={() => void handleExportPDF(justification.trim())}
              data-testid="live-reports-428-confirm"
            >
              {t("liveReports.pdf428Confirm")}
            </Button>
          </div>
        </div>
      </Modal>

      {/* Share Collaborators Modal */}
      <Modal
        open={shareModalOpen}
        onClose={() => setShareModalOpen(false)}
        title={t("liveReports.shareModalTitle")}
      >
        <div className="flex flex-col gap-3">
          <div className="grid grid-cols-12 gap-2 items-end">
            <div className="col-span-3">
              <FieldLabel>{t("liveReports.shareGranteeKind")}</FieldLabel>
              <Select
                value={newPrincipalKind}
                onChange={(e) => setNewPrincipalKind(e.target.value as "USER" | "GROUP")}
                className="w-full"
              >
                <option value="GROUP">{t("liveReports.shareGroup")}</option>
                <option value="USER">{t("liveReports.shareUser")}</option>
              </Select>
            </div>
            <div className="col-span-5">
              <FieldLabel>{t("liveReports.shareGranteeId")}</FieldLabel>
              <Input value={newPrincipalId} onChange={(e) => setNewPrincipalId(e.target.value)} />
            </div>
            <div className="col-span-2">
              <FieldLabel>{t("liveReports.shareRole")}</FieldLabel>
              <Select
                value={newShareRole}
                onChange={(e) => setNewShareRole(e.target.value as "VIEWER" | "EDITOR" | "OWNER")}
                className="w-full"
              >
                <option value="VIEWER">{t("liveReports.roleViewer")}</option>
                <option value="EDITOR">{t("liveReports.roleEditor")}</option>
                <option value="OWNER">{t("liveReports.roleOwner")}</option>
              </Select>
            </div>
            <div className="col-span-2">
              <Button
                size="sm"
                className="w-full"
                disabled={!newPrincipalId.trim()}
                onClick={() => {
                  setShareDrafts((prev) => [
                    ...prev.filter((x) => !(x.principalKind === newPrincipalKind && x.principalId === newPrincipalId.trim())),
                    { principalKind: newPrincipalKind, principalId: newPrincipalId.trim(), role: newShareRole },
                  ]);
                  setNewPrincipalId("");
                }}
              >
                {t("liveReports.btnAddShare")}
              </Button>
            </div>
          </div>
          <div className="flex flex-col gap-1.5">
            {shareDrafts.map((sh) => (
              <div
                key={`${sh.principalKind}:${sh.principalId}`}
                className="flex items-center justify-between rounded border px-3 py-1.5 text-[12px]"
                style={{ borderColor: "var(--border-subtle)" }}
              >
                <span>
                  <Badge tone="blue" className="mr-2">
                    {sh.principalKind}
                  </Badge>
                  <strong>{sh.principalId}</strong> · {sh.role}
                </span>
                <Button
                  size="xs"
                  variant="ghost"
                  icon={<Trash2 size={11} />}
                  onClick={() =>
                    setShareDrafts((prev) =>
                      prev.filter((x) => !(x.principalKind === sh.principalKind && x.principalId === sh.principalId)),
                    )
                  }
                />
              </div>
            ))}
          </div>
          <div className="flex justify-end gap-2 pt-2">
            <Button size="sm" onClick={() => setShareModalOpen(false)}>
              {t("common.cancel")}
            </Button>
            <Button size="sm" variant="primary" onClick={() => void handleSaveShares()}>
              {t("liveReports.btnSaveShares")}
            </Button>
          </div>
        </div>
      </Modal>

      <Modal
        open={subModalOpen}
        onClose={() => setSubModalOpen(false)}
        title={t("liveReports.subModalTitle")}
      >
        <div className="space-y-4" data-testid="live-report-subscriptions-modal">
          <p className="text-xs leading-relaxed" style={{ color: "var(--text-secondary)" }}>
            {t("liveReports.subModalIntro")}
          </p>

          <SegmentedControl
            value={subModalTab}
            onChange={(v) => setSubModalTab(v as "schedules" | "snapshots")}
            options={[
              { value: "schedules", label: `${t("liveReports.subTabSchedules")} (${subscriptions.length})` },
              { value: "snapshots", label: `${t("liveReports.subTabSnapshots")} (${snapshots.length})` },
            ]}
          />

          {loadingSubs ? (
            <div className="py-6 flex justify-center">
              <Spinner />
            </div>
          ) : subModalTab === "schedules" ? (
            <div className="space-y-4">
              {canEdit && (
                <div
                  className="rounded-lg border p-3 space-y-3"
                  style={{ borderColor: "var(--border-subtle)", background: "var(--bg-surface-2)" }}
                >
                  <div className="text-xs font-semibold" style={{ color: "var(--text-primary)" }}>
                    {t("liveReports.subCreateTitle")}
                  </div>
                  <div className="grid grid-cols-1 gap-3 sm:grid-cols-2">
                    <div>
                      <FieldLabel>{t("liveReports.subNameLabel")}</FieldLabel>
                      <Input
                        className="w-full"
                        value={subName}
                        onChange={(e) => setSubName(e.target.value)}
                        placeholder={t("liveReports.subNamePlaceholder")}
                        data-testid="report-sub-name-input"
                      />
                    </div>
                    <div>
                      <FieldLabel>{t("liveReports.subCronLabel")}</FieldLabel>
                      <Input
                        className="w-full font-mono"
                        value={subCron}
                        onChange={(e) => setSubCron(e.target.value)}
                        data-testid="report-sub-cron-input"
                      />
                    </div>
                    <div>
                      <FieldLabel>{t("liveReports.subTzLabel")}</FieldLabel>
                      <Input
                        className="w-full"
                        value={subTz}
                        onChange={(e) => setSubTz(e.target.value)}
                      />
                    </div>
                    <div>
                      <FieldLabel>{t("liveReports.subTtlLabel")}</FieldLabel>
                      <Input
                        className="w-full"
                        type="number"
                        min={1}
                        max={8760}
                        value={subTtlHours}
                        onChange={(e) => setSubTtlHours(e.target.value)}
                      />
                    </div>
                    <div>
                      <FieldLabel>{t("liveReports.subUsersLabel")}</FieldLabel>
                      <Input
                        className="w-full"
                        value={subUsers}
                        onChange={(e) => setSubUsers(e.target.value)}
                        placeholder={t("liveReports.subUsersPlaceholder")}
                        data-testid="report-sub-users-input"
                      />
                    </div>
                    <div>
                      <FieldLabel>{t("liveReports.subGroupsLabel")}</FieldLabel>
                      <Input
                        className="w-full"
                        value={subGroups}
                        onChange={(e) => setSubGroups(e.target.value)}
                        placeholder={t("liveReports.subGroupsPlaceholder")}
                      />
                    </div>
                  </div>
                  <label className="flex items-center gap-2 text-xs cursor-pointer" style={{ color: "var(--text-secondary)" }}>
                    <input
                      type="checkbox"
                      checked={subAttachPdf}
                      onChange={(e) => setSubAttachPdf(e.target.checked)}
                    />
                    <span>{t("liveReports.subAttachPdfLabel")}</span>
                  </label>
                  {parameters.length > 0 && (
                    <div className="text-[11.5px]" style={{ color: "var(--text-secondary)" }} data-testid="report-sub-params">
                      {t("liveReports.subParamsLabel")}: {parameterSummary(cleanedRuntimeParams())}
                    </div>
                  )}
                  <div className="flex justify-end">
                    <Button
                      size="sm"
                      variant="primary"
                      icon={<Plus size={13} />}
                      loading={subBusyId === "create"}
                      disabled={!subName.trim() || (!subUsers.trim() && !subGroups.trim())}
                      onClick={() => void handleCreateSubscription()}
                      data-testid="report-sub-create-btn"
                    >
                      {t("liveReports.subCreateBtn")}
                    </Button>
                  </div>
                </div>
              )}

              {subscriptions.length === 0 ? (
                <EmptyState title={t("liveReports.subEmpty")} />
              ) : (
                <div className="space-y-2 max-h-[260px] overflow-y-auto pr-1">
                  {subscriptions.map((sub) => (
                    <div
                      key={sub.subscriptionId}
                      className="rounded-lg border p-3 flex flex-wrap items-center justify-between gap-2"
                      style={{ borderColor: "var(--border-subtle)", background: "var(--bg-surface-2)" }}
                      data-testid={`report-sub-row-${sub.subscriptionId}`}
                    >
                      <div className="min-w-0 flex-1 space-y-1">
                        <div className="flex flex-wrap items-center gap-1.5">
                          <strong className="text-xs" style={{ color: "var(--text-primary)" }}>
                            {sub.name}
                          </strong>
                          <Badge tone={sub.enabled ? "green" : "neutral"}>
                            {sub.enabled ? t("liveReports.subEnabledBadge") : t("liveReports.subDisabledBadge")}
                          </Badge>
                          <Badge tone="blue" mono>
                            {sub.cronExpr} · {sub.timezone}
                          </Badge>
                          {sub.attachPdfOnDirectEmail && (
                            <Badge tone="amber">{t("liveReports.subDirectPdfBadge")}</Badge>
                          )}
                        </div>
                        <div className="text-[11px] font-mono" style={{ color: "var(--text-muted)" }}>
                          {sub.nextRunAt ? `${t("liveReports.subNextRun")}: ${new Date(sub.nextRunAt).toLocaleString()}` : ""}
                          {sub.lastRunAt ? ` · ${t("liveReports.subLastRun")}: ${new Date(sub.lastRunAt).toLocaleString()}` : ""}
                        </div>
                        {parameters.length > 0 && (
                          <div className="text-[11px] break-all" style={{ color: "var(--text-muted)" }}>
                            {t("liveReports.subParamsLabel")}: {parameterSummary(sub.parameters)}
                          </div>
                        )}
                      </div>
                      {canEdit && (
                        <div className="flex items-center gap-1.5 shrink-0">
                          <Button
                            size="xs"
                            variant="primary"
                            icon={<Play size={11} />}
                            loading={subBusyId === `run:${sub.subscriptionId}`}
                            onClick={() => void handleRunSubscriptionNow(sub.subscriptionId)}
                            data-testid={`report-sub-run-btn-${sub.subscriptionId}`}
                          >
                            {t("liveReports.subRunNowBtn")}
                          </Button>
                          {parameters.length > 0 && (
                            <Button
                              size="xs"
                              variant="default"
                              icon={<Sliders size={11} />}
                              loading={subBusyId === `params:${sub.subscriptionId}`}
                              onClick={() => void handleUseCurrentParameters(sub)}
                              data-testid={`report-sub-use-params-btn-${sub.subscriptionId}`}
                            >
                              {t("liveReports.subUseCurrentParamsBtn")}
                            </Button>
                          )}
                          <Button
                            size="xs"
                            variant="default"
                            loading={subBusyId === `toggle:${sub.subscriptionId}`}
                            onClick={() => void handleToggleSubscription(sub)}
                          >
                            {sub.enabled ? t("liveReports.subDisableBtn") : t("liveReports.subEnableBtn")}
                          </Button>
                          <Button
                            size="xs"
                            variant="ghost"
                            icon={<Trash2 size={11} />}
                            loading={subBusyId === `del:${sub.subscriptionId}`}
                            onClick={() => void handleDeleteSubscription(sub.subscriptionId)}
                          />
                        </div>
                      )}
                    </div>
                  ))}
                </div>
              )}
            </div>
          ) : snapshots.length === 0 ? (
            <EmptyState title={t("liveReports.snapEmpty")} />
          ) : (
            <div className="space-y-2 max-h-[360px] overflow-y-auto pr-1" data-testid="report-snapshots-list">
              {snapshots.map((sn) => (
                <div
                  key={sn.snapshotId}
                  className="rounded-lg border p-3 flex flex-wrap items-center justify-between gap-2"
                  style={{ borderColor: "var(--border-subtle)", background: "var(--bg-surface-2)" }}
                  data-testid={`report-snap-row-${sn.snapshotId}`}
                >
                  <div className="min-w-0 flex-1 space-y-1">
                    <div className="flex flex-wrap items-center gap-1.5">
                      <strong className="text-xs font-mono break-all" style={{ color: "var(--text-primary)" }}>
                        {sn.filename || sn.snapshotId}
                      </strong>
                      <Badge tone="green" mono>{sn.recipientId}</Badge>
                      {sn.dossierJobId && <Badge tone="blue">{t("liveReports.snapFromAutomation")}</Badge>}
                      <Badge tone="neutral" mono>{Math.max(1, Math.round(sn.sizeBytes / 1024))} KB</Badge>
                    </div>
                    <div className="text-[11px] font-mono break-all" style={{ color: "var(--text-muted)" }}>
                      {t("liveReports.snapWatermarkLabel")}: {sn.watermarkText}
                    </div>
                    <div className="text-[11px]" style={{ color: "var(--text-muted)" }}>
                      {t("liveReports.snapExpiresAt")}: {new Date(sn.expiresAt).toLocaleString()}
                    </div>
                  </div>
                  <Button
                    size="xs"
                    variant="primary"
                    icon={<Download size={11} />}
                    loading={subBusyId === `dl:${sn.snapshotId}`}
                    onClick={() => void handleDownloadSnapshot(sn)}
                    data-testid={`report-snap-download-btn-${sn.snapshotId}`}
                  >
                    {t("liveReports.snapDownloadBtn")}
                  </Button>
                </div>
              ))}
            </div>
          )}
        </div>
      </Modal>
      <ReportDossiersModal
        open={dossierModalOpen}
        onClose={() => setDossierModalOpen(false)}
        session={session}
        report={selectedReport}
        initialParameters={cleanedRuntimeParams()}
      />
    </div>
  );
}
