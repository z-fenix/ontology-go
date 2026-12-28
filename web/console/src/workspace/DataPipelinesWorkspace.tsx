import { Suspense, lazy, useEffect, useState } from "react";
import { useTranslation } from "react-i18next";
import {
  getOntologyHealth,
  listPipelineDAGRuns,
  listPipelineDefs,
  overrideHealthCircuit,
  type SessionConfig,
} from "../api";
import { Spinner } from "../design-system";
import type { CompiledOntology, OntologyHealthReport, PipelineRunRecord } from "../types";
import {
  ModernButton,
  NoticeBanner,
  OverlayDrawer,
  StepRail,
  TextAreaField,
  countTrimmedRunes,
  useModernToast,
  type StepRailItem,
} from "../primitives";

const PipelineBuilderView = lazy(() =>
  import("../modules/PipelineBuilderView").then((m) => ({ default: m.PipelineBuilderView })),
);
const MediaSetsView = lazy(() =>
  import("../modules/MediaSetsView").then((m) => ({ default: m.MediaSetsView })),
);
const FunctionHostingView = lazy(() =>
  import("../modules/FunctionHostingView").then((m) => ({ default: m.FunctionHostingView })),
);

export interface DataPipelinesWorkspaceProps {
  mode: "pipeline-builder" | "media-sets" | "function-hosting";
  session: SessionConfig;
  ontology: CompiledOntology;
}

export function DataPipelinesWorkspace({ mode, session, ontology }: DataPipelinesWorkspaceProps) {
  const { i18n } = useTranslation();
  const isEn = i18n.language.startsWith("en");
  const { pushToast } = useModernToast();

  const [latestRun, setLatestRun] = useState<PipelineRunRecord | null>(null);
  const [health, setHealth] = useState<OntologyHealthReport | null>(null);
  const [overrideOpen, setOverrideOpen] = useState(false);
  const [overrideJust, setOverrideJust] = useState("");
  const [overrideErr, setOverrideErr] = useState("");
  const [overriding, setOverriding] = useState(false);

  useEffect(() => {
    if (mode !== "pipeline-builder") return;
    void listPipelineDefs(session)
      .then((defs) => (defs[0]?.id ? listPipelineDAGRuns(session, defs[0].id, 1) : []))
      .then((runs) => setLatestRun(runs[0] ?? null))
      .catch(() => setLatestRun(null));
    void getOntologyHealth(session)
      .then(setHealth)
      .catch(() => setHealth(null));
  }, [mode, session]);

  const title =
    mode === "pipeline-builder"
      ? isEn
        ? "Data Pipelines"
        : "数据管道"
      : mode === "media-sets"
        ? isEn
          ? "Media Sets"
          : "文档集"
        : isEn
          ? "Function Hosting"
          : "函数托管";

  const stepItems: StepRailItem[] = latestRun
    ? [
        {
          id: "trigger",
          label: isEn ? "Ingest & Validate" : "拉取与校验",
          status: "ok",
        },
        {
          id: "transform",
          label: isEn ? "Transform / AI Logic" : "转换与 AI 逻辑",
          status: latestRun.status === "FAILED" ? "danger" : latestRun.status === "RUNNING" ? "running" : "ok",
        },
        {
          id: "materialize",
          label: isEn ? "Materialize" : "物化落盘",
          status:
            latestRun.status === "SUCCEEDED"
              ? "ok"
              : latestRun.status === "FAILED"
                ? "skipped"
                : "waiting",
        },
      ]
    : [];

  const handleOverrideCircuit = async () => {
    if (countTrimmedRunes(overrideJust) < 8) {
      setOverrideErr(isEn ? "Justification must be at least 8 characters." : "单次放行事由至少需要 8 个字符。");
      return;
    }
    setOverriding(true);
    setOverrideErr("");
    try {
      await overrideHealthCircuit(session, {
        objectType: "*",
        targetKind: "PIPELINE",
        targetId: latestRun?.pipelineId || "*",
        justification: overrideJust.trim(),
      });
      pushToast(isEn ? "Single-run circuit override issued" : "已签发单次熔断放行", { tone: "success" });
      setOverrideOpen(false);
      setOverrideJust("");
    } catch (e) {
      setOverrideErr((e as Error).message || "Override failed");
    } finally {
      setOverriding(false);
    }
  };

  return (
    <div className="flex-1 min-h-0 flex flex-col overflow-hidden" data-testid={`data-workspace-${mode}`}>
      <div
        className="h-14 px-5 border-b flex items-center justify-between gap-3 shrink-0"
        style={{ borderColor: "var(--er-line)" }}
      >
        <h1 className="text-[20px] leading-[28px] font-semibold m-0">{title}</h1>
        {mode === "pipeline-builder" && health?.circuitOpen && (
          <ModernButton
            size="sm"
            variant="danger"
            onPress={() => setOverrideOpen(true)}
            data-testid="open-circuit-override-btn"
          >
            {isEn ? "Issue Single-Run Override" : "签发单次放行"}
          </ModernButton>
        )}
      </div>

      {mode === "pipeline-builder" && health?.circuitOpen && (
        <div className="px-5 pt-3 shrink-0">
          <NoticeBanner
            tone="danger"
            title={isEn ? "Downstream Health Circuit Breaker Active" : "下游数据健康熔断已触发"}
            data-testid="health-circuit-open-banner"
          >
            {isEn
              ? "Automated sync and downstream pipelines are paused until failing health checks recover or an authorized single-run override is issued."
              : "数据健康检查未通过，已暂停下游同步；可先修复异常或签发带事由的单次放行。"}
          </NoticeBanner>
        </div>
      )}

      {mode === "pipeline-builder" && stepItems.length > 0 && (
        <div className="px-5 py-2.5 border-b shrink-0" style={{ borderColor: "var(--er-line)", background: "var(--er-subtle)" }}>
          <StepRail items={stepItems} data-testid="pipeline-latest-step-rail" />
        </div>
      )}

      <div className="flex-1 min-h-0 overflow-y-auto">
        <Suspense
          fallback={
            <div className="flex-1 flex items-center justify-center p-8">
              <Spinner label={isEn ? "Loading workspace..." : "正在加载模块..."} />
            </div>
          }
        >
          {mode === "pipeline-builder" && <PipelineBuilderView ontology={ontology} session={session} />}
          {mode === "media-sets" && <MediaSetsView ontology={ontology} session={session} />}
          {mode === "function-hosting" && <FunctionHostingView ontology={ontology} session={session} />}
        </Suspense>
      </div>

      <OverlayDrawer
        open={overrideOpen}
        onClose={() => setOverrideOpen(false)}
        title={isEn ? "Single-Run Health Circuit Override" : "签发健康熔断单次放行"}
        hasUnsavedChanges={Boolean(overrideJust.trim())}
        footer={
          <>
            <ModernButton variant="secondary" onPress={() => setOverrideOpen(false)}>
              {isEn ? "Cancel" : "取消"}
            </ModernButton>
            <ModernButton
              variant="danger"
              loading={overriding}
              onPress={() => void handleOverrideCircuit()}
              data-testid="confirm-circuit-override-btn"
            >
              {isEn ? "Confirm Override" : "确认签发"}
            </ModernButton>
          </>
        }
      >
        <div className="flex flex-col gap-3">
          {overrideErr && <NoticeBanner tone="danger">{overrideErr}</NoticeBanner>}
          <TextAreaField
            label={isEn ? "Override Justification" : "放行事由"}
            required
            value={overrideJust}
            onChange={setOverrideJust}
            maxRunes={500}
            description={isEn ? "Minimum 8 characters; recorded in compliance audit." : "至少 8 个字符，将记入审计链。"}
            data-testid="circuit-override-justification"
          />
        </div>
      </OverlayDrawer>
    </div>
  );
}
