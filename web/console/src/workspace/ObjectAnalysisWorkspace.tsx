import { Suspense, lazy, useState } from "react";
import { useTranslation } from "react-i18next";
import type { SessionConfig } from "../api";
import { Spinner } from "../design-system";
import type { CompiledOntology, ObjectView, ScenarioMeta } from "../types";
import {
  ChartFrame,
  DataTable,
  ModernButton,
  TemporalHistoryBanner,
  ViewSwitch,
} from "../primitives";
import type { LinkedReport } from "./navigation";

const ObjectExplorerView = lazy(() =>
  import("../modules/ObjectExplorerView").then((m) => ({ default: m.ObjectExplorerView })),
);
const VertexScenarioView = lazy(() =>
  import("../modules/VertexScenarioView").then((m) => ({ default: m.VertexScenarioView })),
);
const QuiverAnalysisView = lazy(() =>
  import("../modules/QuiverAnalysisView").then((m) => ({ default: m.QuiverAnalysisView })),
);
const LiveReportsView = lazy(() =>
  import("../modules/LiveReportsView").then((m) => ({ default: m.LiveReportsView })),
);
const WorkshopAppsView = lazy(() =>
  import("../modules/WorkshopAppsView").then((m) => ({ default: m.WorkshopAppsView })),
);

export interface ObjectAnalysisWorkspaceProps {
  mode: "object-explorer" | "vertex" | "quiver" | "reports" | "workshop";
  session: SessionConfig;
  ontology: CompiledOntology;
  scenarios?: ScenarioMeta[];
  explorerTypeHint?: string;
  explorerFocusHint?: { type: string; pk: string; tab?: string } | null;
  vertexSeedHint?: ObjectView | null;
  linkedApprovalId?: string;
  linkedReport?: LinkedReport | null;
  initialAppName?: string;
  initialPageId?: string;
  initialSavedViewId?: string;
  onFocusConsumed?: () => void;
  onOpenInVertex?: (obj: ObjectView) => void;
  onJumpToFederatedObject?: (targetOntology: string, objectType: string, pk: string) => void;
  onActivateScenario?: (scenarioId: string) => void;
  onScenariosChanged?: (list: ScenarioMeta[]) => void;
  onLinkFollowed?: () => void;
  onSessionChange?: (patch: Partial<SessionConfig>) => void;
  onOpenModelStudio?: () => void;
}

export function ObjectAnalysisWorkspace({
  mode,
  session,
  ontology,
  scenarios = [],
  explorerTypeHint = "",
  explorerFocusHint = null,
  vertexSeedHint = null,
  linkedApprovalId = "",
  linkedReport = null,
  initialAppName = "",
  initialPageId = "",
  initialSavedViewId = "",
  onFocusConsumed,
  onOpenInVertex,
  onJumpToFederatedObject,
  onActivateScenario,
  onScenariosChanged,
  onLinkFollowed,
  onSessionChange,
  onOpenModelStudio,
}: ObjectAnalysisWorkspaceProps) {
  const { i18n } = useTranslation();
  const isEn = i18n.language.startsWith("en");

  const [historyTimestamp, setHistoryTimestamp] = useState<string>("");
  const [vertexSurface, setVertexSurface] = useState<"canvas" | "list">("canvas");
  const [quiverSummaryOpen, setQuiverSummaryOpen] = useState(false);

  const titleMap: Record<ObjectAnalysisWorkspaceProps["mode"], string> = {
    "object-explorer": isEn ? "Object Explorer" : "对象浏览器",
    vertex: isEn ? "Graph & Sandbox" : "图谱与沙箱",
    quiver: isEn ? "Quiver Analytics" : "多维分析",
    reports: isEn ? "Live Reports" : "活文档",
    workshop: isEn ? "Workshop Apps" : "工作台应用",
  };

  const objectTypeSummaryRows = Object.values(ontology.objectTypes ?? {}).map((ot) => ({
    label: ot.displayName || ot.apiName,
    values: {
      [isEn ? "Properties" : "属性数"]: Object.keys(ot.properties ?? {}).length,
    },
  }));

  return (
    <div className="flex-1 min-h-0 flex flex-col overflow-hidden" data-testid={`analysis-workspace-${mode}`}>
      {/* 56px Title Row */}
      <div
        className="h-14 px-5 border-b flex items-center justify-between gap-3 shrink-0"
        style={{ borderColor: "var(--er-line)" }}
      >
        <h1 className="text-[20px] leading-[28px] font-semibold m-0">{titleMap[mode]}</h1>

        <div className="flex items-center gap-2">
          {mode === "object-explorer" && !session.scenarioId && (
            <div className="flex items-center gap-1.5">
              <label className="text-[12px]" style={{ color: "var(--er-text-2)" }} htmlFor="explorer-asof-input">
                {isEn ? "Point-in-time:" : "历史时间点："}
              </label>
              <input
                id="explorer-asof-input"
                type="datetime-local"
                value={historyTimestamp}
                onChange={(e) => setHistoryTimestamp(e.target.value)}
                data-testid="temporal-asof-input"
                className="h-8 px-2 rounded-[4px] border text-[12px] er-mono"
                style={{
                  background: "var(--er-canvas)",
                  borderColor: "var(--er-control)",
                  color: "var(--er-text)",
                }}
              />
            </div>
          )}

          {mode === "vertex" && (
            <ViewSwitch
              aria-label="Graph view mode"
              value={vertexSurface}
              onChange={(v) => setVertexSurface(v as "canvas" | "list")}
              options={[
                { value: "canvas", label: isEn ? "Graph Canvas" : "图谱画布" },
                { value: "list", label: isEn ? "Accessible List" : "列表等价视图" },
              ]}
            />
          )}

          {mode === "quiver" && (
            <ModernButton
              size="sm"
              variant="secondary"
              onPress={() => setQuiverSummaryOpen((v) => !v)}
              data-testid="quiver-accessible-chart-toggle"
            >
              {quiverSummaryOpen
                ? isEn
                  ? "Hide Schema Chart"
                  : "收起模型指标"
                : isEn
                  ? "Accessible Data Table Chart"
                  : "指标与数据表"}
            </ModernButton>
          )}
        </div>
      </div>

      {/* 40px sticky point-in-time read-only bar */}
      {mode === "object-explorer" && historyTimestamp && (
        <TemporalHistoryBanner
          timestampIso={historyTimestamp}
          readOnlyHint={
            isEn
              ? "Point-in-time snapshot is strictly read-only. Mutation buttons are disabled."
              : "历史时间点整页只读，写入类操作已停用。"
          }
          returnLabel={isEn ? "Return to Current" : "回到当前"}
          onReturnToCurrent={() => setHistoryTimestamp("")}
        />
      )}

      {mode === "quiver" && quiverSummaryOpen && (
        <div className="px-5 pt-4 shrink-0">
          <ChartFrame
            data-testid="quiver-schema-chart-frame"
            title={isEn ? "Object Type Property Distribution" : "对象类型字段规模"}
            seriesNames={[isEn ? "Properties" : "属性数"]}
            rows={objectTypeSummaryRows}
          />
        </div>
      )}

      <div className="flex-1 min-h-0 flex flex-col overflow-hidden">
        {mode === "vertex" && vertexSurface === "list" ? (
          <div className="flex-1 min-h-0 overflow-y-auto p-5" data-testid="vertex-accessible-list">
            <DataTable
              aria-label={isEn ? "Sandbox list" : "沙箱与图谱对象列表"}
              rows={scenarios}
              rowKey={(s) => s.scenarioId}
              columns={[
                { key: "id", header: isEn ? "Sandbox ID" : "沙箱编号", render: (s) => <span className="er-mono">{s.scenarioId}</span> },
                { key: "name", header: isEn ? "Name" : "名称", render: (s) => s.name },
                { key: "status", header: isEn ? "Status" : "状态", render: (s) => s.status },
                {
                  key: "open",
                  header: isEn ? "Action" : "操作",
                  render: (s) => (
                    <ModernButton
                      size="sm"
                      variant="secondary"
                      onPress={() => {
                        onActivateScenario?.(s.scenarioId);
                        setVertexSurface("canvas");
                      }}
                    >
                      {isEn ? "Enter Sandbox" : "进入沙箱"}
                    </ModernButton>
                  ),
                },
              ]}
            />
          </div>
        ) : (
          <div className="flex-1 min-h-0 overflow-y-auto">
            <Suspense
              fallback={
                <div className="flex-1 flex items-center justify-center p-8">
                  <Spinner label={isEn ? "Loading workspace..." : "正在加载模块..."} />
                </div>
              }
            >
              {mode === "object-explorer" && (
                <ObjectExplorerView
                  ontology={ontology}
                  session={session}
                  initialObjectType={explorerTypeHint}
                  initialFocusObject={explorerFocusHint}
                  onFocusConsumed={onFocusConsumed}
                  onOpenInVertex={onOpenInVertex}
                  onJumpToFederatedObject={onJumpToFederatedObject}
                />
              )}
              {mode === "vertex" && (
                <VertexScenarioView
                  ontology={ontology}
                  session={session}
                  initialSeed={vertexSeedHint}
                  onActivateScenario={onActivateScenario ?? (() => {})}
                  onScenariosChanged={onScenariosChanged}
                  linkedApprovalId={linkedApprovalId}
                  onLinkFollowed={onLinkFollowed}
                />
              )}
              {mode === "quiver" && (
                <QuiverAnalysisView
                  ontology={ontology}
                  session={session}
                  onOpenModelStudio={onOpenModelStudio}
                />
              )}
              {mode === "reports" && (
                <LiveReportsView ontology={ontology} session={session} linkedReport={linkedReport} onLinkFollowed={onLinkFollowed} />
              )}
              {mode === "workshop" && (
                <div className="p-5">
                  <WorkshopAppsView
                    ontology={ontology}
                    session={session}
                    initialAppName={initialAppName}
                    initialPageId={initialPageId}
                    initialSavedViewId={initialSavedViewId}
                    onSessionChange={onSessionChange}
                    onOpenStudio={onOpenModelStudio}
                  />
                </div>
              )}
            </Suspense>
          </div>
        )}
      </div>
    </div>
  );
}
