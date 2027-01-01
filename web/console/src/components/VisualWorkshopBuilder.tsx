import {
  ArrowDown,
  ArrowUp,
  Eye,
  FilePlus2,
  LayoutGrid,
  Lock,
  Plus,
  Shield,
  Sliders,
  Trash2,
} from "lucide-react";
import { useMemo, useState } from "react";
import { useTranslation } from "react-i18next";
import type { SessionConfig } from "../api";
import {
  Badge,
  Button,
  Callout,
  Card,
  CardBody,
  CardHeader,
  FieldLabel,
  Input,
  Select,
  Switch,
  Textarea,
} from "../design-system";
import { getCurrentLocale } from "../i18n";
import type {
  CompiledOntology,
  WorkshopAccessPolicy,
  WorkshopAppSpec,
  WorkshopPageSpec,
  WorkshopVariableSpec,
  WorkshopWidgetSpec,
} from "../types";
import { parseWorkshopAppYaml, updateWorkshopAppYaml } from "../utils/workshopYaml";
import { WorkshopAppRenderer } from "../views/ViewEngine";

interface VisualWorkshopBuilderProps {
  yamlText: string;
  readOnly: boolean;
  ontology: CompiledOntology;
  session: SessionConfig;
  onChangeYaml: (nextYaml: string) => void;
}

const WIDGET_KINDS: Array<{ value: WorkshopWidgetSpec["kind"]; zh: string; en: string }> = [
  { value: "filter_bar", zh: "条件筛选栏 (filter_bar)", en: "Filter Bar (filter_bar)" },
  { value: "metric_card", zh: "KPI 指标卡 (metric_card)", en: "Metric Card (metric_card)" },
  { value: "chart", zh: "通用聚合图表 (chart)", en: "Aggregate Chart (chart)" },
  { value: "quiver_card", zh: "Quiver 分析卡片 (quiver_card)", en: "Quiver Analytics Card (quiver_card)" },
  { value: "process_flow", zh: "状态机流程挖掘图 (process_flow)", en: "Process Mining Flow (process_flow)" },
  { value: "object_table", zh: "对象明细表 (object_table)", en: "Object Table (object_table)" },
  { value: "object_list", zh: "对象卡片列表 (object_list)", en: "Object Card List (object_list)" },
  { value: "pivot_table", zh: "多维交叉透视表 (pivot_table)", en: "Pivot Matrix Table (pivot_table)" },
  { value: "tree_table", zh: "自关联树形表 (tree_table)", en: "Self-Referential Tree Table (tree_table)" },
  { value: "button_group", zh: "事件按钮组 (button_group)", en: "Button Group (button_group)" },
  { value: "semantic_search", zh: "语义混合检索 (semantic_search)", en: "Semantic Search (semantic_search)" },
  { value: "kanban_board", zh: "拖拽状态看板 (kanban_board)", en: "Kanban Board (kanban_board)" },
  { value: "gantt_timeline", zh: "可编辑甘特图 (gantt_timeline)", en: "Editable Gantt (gantt_timeline)" },
  { value: "editable_grid", zh: "批量可编辑表 (editable_grid)", en: "Editable Grid (editable_grid)" },
  { value: "document_preview", zh: "媒体文档预览 (document_preview)", en: "Document Preview (document_preview)" },
  { value: "object_view", zh: "360° 对象视图 (object_view)", en: "Object 360° View (object_view)" },
  { value: "timeseries_chart", zh: "联邦时序曲线 (timeseries_chart)", en: "TimeSeries Chart (timeseries_chart)" },
  { value: "action_panel", zh: "受控动作面板 (action_panel)", en: "Action Panel (action_panel)" },
  { value: "aip_agent", zh: "嵌入式 AIP 智能体 (aip_agent)", en: "Embedded AIP Agent (aip_agent)" },
  { value: "scenario_bar", zh: "沙箱切换条 (scenario_bar)", en: "Scenario Bar (scenario_bar)" },
  { value: "scenario_matrix", zh: "多情景决策矩阵 (scenario_matrix)", en: "Scenario Decision Matrix (scenario_matrix)" },
  { value: "map", zh: "空间态势地图 (map)", en: "Geo Map (map)" },
  { value: "spatial_map", zh: "多图层空间态势地图 (spatial_map)", en: "Multi-Layer Spatial Map (spatial_map)" },
  { value: "operational_queue", zh: "运营 SLA 分诊队列 (operational_queue)", en: "Operational SLA Queue (operational_queue)" },
  { value: "markdown_card", zh: "动态简报卡片 (markdown_card)", en: "Dynamic Markdown Card (markdown_card)" },
  { value: "object_diff", zh: "对象属性对比 (object_diff)", en: "Object Property Diff (object_diff)" },
  { value: "embedded_module", zh: "嵌入子模块 (embedded_module)", en: "Embedded Sub-Module (embedded_module)" },
];

function parseBindingsText(raw: string): Record<string, string> | undefined {
  const out: Record<string, string> = {};
  for (const line of raw.split("\n")) {
    const trimmed = line.trim();
    if (!trimmed) continue;
    const eq = trimmed.indexOf("=");
    if (eq > 0 && eq < trimmed.length - 1) {
      out[trimmed.slice(0, eq).trim()] = trimmed.slice(eq + 1).trim();
    }
  }
  return Object.keys(out).length > 0 ? out : undefined;
}

function formatBindingsText(map?: Record<string, string>): string {
  if (!map) return "";
  return Object.entries(map)
    .map(([k, v]) => `${k}=${v}`)
    .join("\n");
}

function parseCsvList(raw: string): string[] | undefined {
  const list = raw
    .split(",")
    .map((s) => s.trim())
    .filter(Boolean);
  return list.length > 0 ? list : undefined;
}

function cleanAccess(pol: WorkshopAccessPolicy): WorkshopAccessPolicy | undefined {
  const out: WorkshopAccessPolicy = {};
  if (pol.allowedGroups?.length) out.allowedGroups = pol.allowedGroups;
  if (pol.allowedRoles?.length) out.allowedRoles = pol.allowedRoles;
  if (pol.requiredMarkings?.length) out.requiredMarkings = pol.requiredMarkings;
  return Object.keys(out).length > 0 ? out : undefined;
}

export function VisualWorkshopBuilder({
  yamlText,
  readOnly,
  ontology,
  session,
  onChangeYaml,
}: VisualWorkshopBuilderProps) {
  const { t } = useTranslation();
  const locale = getCurrentLocale();
  const isEn = locale === "en-US";

  const parsed = useMemo(() => parseWorkshopAppYaml(yamlText), [yamlText]);
  const [selectedPageIdx, setSelectedPageIdx] = useState<number>(0);
  const [selectedWidgetIdx, setSelectedWidgetIdx] = useState<number>(0);
  const [showLivePreview, setShowLivePreview] = useState<boolean>(true);

  const objectTypes = useMemo(
    () =>
      Object.values(ontology.objectTypes ?? {})
        .filter((o) => !o.virtual)
        .sort((a, b) => a.apiName.localeCompare(b.apiName)),
    [ontology.objectTypes],
  );
  const interfaceTypes = useMemo(
    () => Object.values(ontology.interfaceTypes ?? {}).sort((a, b) => a.apiName.localeCompare(b.apiName)),
    [ontology.interfaceTypes],
  );
  const actionTypes = useMemo(
    () => Object.keys(ontology.actionTypes ?? {}).sort(),
    [ontology.actionTypes],
  );
  const objectViews = useMemo(
    () => Object.keys(ontology.objectViews ?? {}).sort(),
    [ontology.objectViews],
  );
  const agentTypes = useMemo(
    () => Object.keys(ontology.agentTypes ?? {}).sort(),
    [ontology.agentTypes],
  );

  if (!parsed) {
    return (
      <Callout tone="warning" title={isEn ? "Cannot parse WorkshopApp YAML" : "无法解析当前 WorkshopApp YAML"}>
        {isEn
          ? "Switch to YAML Source mode to fix syntax or ensure the file starts with workshopApp: / workshopApps:."
          : "请切换回「YAML 源码模式」检查语法，或确保文件根节点为 workshopApp: / workshopApps:。"}
      </Callout>
    );
  }

  const { app } = parsed;
  const isMultiPage = Boolean(app.pages && app.pages.length > 0);
  const pages: WorkshopPageSpec[] = isMultiPage
    ? (app.pages as WorkshopPageSpec[])
    : [{ id: "main", title: app.displayName || app.apiName || "Overview", widgets: app.widgets ?? [] }];
  const safePageIdx = Math.min(selectedPageIdx, Math.max(0, pages.length - 1));
  const activePage = pages[safePageIdx] ?? pages[0];
  // The widgets of a single-page app move to its first page; widgets beside existing pages stay.
  const pagedAppWidgets = isMultiPage ? app.widgets : undefined;
  const widgets = activePage?.widgets ?? [];
  const variables = app.variables ?? [];
  const safeIdx = Math.min(selectedWidgetIdx, Math.max(0, widgets.length - 1));
  const activeWidget = widgets[safeIdx] ?? null;

  const commitApp = (nextApp: WorkshopAppSpec) => {
    if (readOnly) return;
    onChangeYaml(updateWorkshopAppYaml(yamlText, nextApp));
  };

  const commitActivePageWidgets = (nextWidgets: WorkshopWidgetSpec[]) => {
    if (isMultiPage) {
      const nextPages = pages.map((pg, idx) => (idx === safePageIdx ? { ...pg, widgets: nextWidgets } : pg));
      commitApp({ ...app, pages: nextPages, widgets: pagedAppWidgets });
    } else {
      commitApp({ ...app, widgets: nextWidgets });
    }
  };

  const addPage = () => {
    const idx = pages.length + 1;
    const newPage: WorkshopPageSpec = {
      id: `page${idx}`,
      title: isEn ? `Page ${idx}` : `页面 ${idx}`,
      widgets: [],
    };
    const nextPages = [...pages, newPage];
    commitApp({ ...app, navigation: app.navigation || "tabs", pages: nextPages, widgets: pagedAppWidgets });
    setSelectedPageIdx(nextPages.length - 1);
    setSelectedWidgetIdx(0);
  };

  const updatePage = (idx: number, patch: Partial<WorkshopPageSpec>) => {
    const nextPages = pages.map((pg, i) => (i === idx ? { ...pg, ...patch } : pg));
    commitApp({ ...app, pages: nextPages, widgets: pagedAppWidgets });
  };

  const removePage = (idx: number) => {
    if (pages.length <= 1) return;
    const nextPages = pages.filter((_, i) => i !== idx);
    commitApp({ ...app, pages: nextPages, widgets: pagedAppWidgets });
    setSelectedPageIdx(Math.max(0, Math.min(safePageIdx, nextPages.length - 1)));
    setSelectedWidgetIdx(0);
  };

  const updateMeta = (patch: Partial<WorkshopAppSpec>) => {
    commitApp({ ...app, ...patch });
  };

  const addVariable = () => {
    const firstOT = objectTypes[0]?.apiName || "";
    const idx = variables.length + 1;
    const nextVar: WorkshopVariableSpec = {
      name: `varSet${idx}`,
      kind: "objectSet",
      objectType: firstOT,
    };
    commitApp({ ...app, variables: [...variables, nextVar] });
  };

  const updateVariable = (i: number, patch: Partial<WorkshopVariableSpec>) => {
    const next = variables.map((v, idx) => (idx === i ? { ...v, ...patch } : v));
    commitApp({ ...app, variables: next });
  };

  const removeVariable = (i: number) => {
    commitApp({ ...app, variables: variables.filter((_, idx) => idx !== i) });
  };

  const addWidget = (kind: WorkshopWidgetSpec["kind"]) => {
    const firstSetVar = variables.find((v) => v.kind === "objectSet")?.name;
    const firstSelVar = variables.find((v) => v.kind === "selectedObject")?.name;
    const firstOT = variables.find((v) => v.objectType)?.objectType || objectTypes[0]?.apiName || "";
    const otSpec = ontology.objectTypes?.[firstOT];
    const cols = (otSpec?.propertyOrder ?? []).filter((p) => otSpec?.properties[p]?.type?.base !== "vector").slice(0, 4);

    const timeProps = (otSpec?.propertyOrder ?? []).filter(
      (p) => otSpec?.properties[p]?.type?.base === "timestamp" || otSpec?.properties[p]?.type?.base === "date",
    );
    const groupProp = (otSpec?.propertyOrder ?? []).find((p) => p === "status") || cols[0];
    const w: WorkshopWidgetSpec = {
      id: `widget_${kind.slice(0, 6)}_${Date.now().toString(36).slice(-3)}`,
      kind,
      title: WIDGET_KINDS.find((k) => k.value === kind)?.[isEn ? "en" : "zh"]?.split(" (")[0] || kind,
      colSpan:
        kind === "filter_bar" ||
        kind === "scenario_bar" ||
        kind === "scenario_matrix" ||
        kind === "kanban_board" ||
        kind === "gantt_timeline" ||
        kind === "button_group" ||
        kind === "process_flow" ||
        kind === "embedded_module"
          ? 12
          : 6,
      objectType: kind === "semantic_search" ? firstOT : undefined,
      inputVariable:
        kind === "object_view" || kind === "timeseries_chart" || kind === "document_preview" || kind === "object_diff"
          ? firstSelVar || firstSetVar
          : kind === "button_group" || kind === "markdown_card" || kind === "aip_agent" || kind === "quiver_card" || kind === "embedded_module" || kind === "scenario_matrix"
            ? undefined
            : firstSetVar,
      markdownTemplate:
        kind === "markdown_card"
          ? isEn
            ? `### Operations Summary\n- Active count: **{{${firstSetVar || "items"}.count}}**`
            : `### 运营态势摘要\n- 当前记录数：**{{${firstSetVar || "items"}.count}}**`
          : undefined,
      diffMode: kind === "object_diff" ? "scenario" : undefined,
      outputVariable:
        kind === "object_table" ||
        kind === "object_list" ||
        kind === "tree_table" ||
        kind === "kanban_board" ||
        kind === "gantt_timeline" ||
        kind === "editable_grid" ||
        kind === "semantic_search"
          ? firstSelVar
          : kind === "filter_bar"
            ? firstSetVar
            : undefined,
      columns:
        kind === "object_table" ||
        kind === "object_list" ||
        kind === "tree_table" ||
        kind === "editable_grid" ||
        kind === "kanban_board" ||
        kind === "semantic_search"
          ? cols
          : undefined,
      quiverCard:
        kind === "quiver_card"
          ? {
              cardKind: "aggregate_chart",
              objectType: firstOT,
              chartType: "bar",
              groupBy: groupProp || cols[0] || "id",
              metricOp: "count",
            }
          : undefined,
      processFlow:
        kind === "process_flow"
          ? {
              stateProperty: otSpec?.stateMachine?.property || undefined,
              slaThresholdSeconds: 3600,
              windowDays: 90,
              topVariantsLimit: 8,
              targetVariable: firstSetVar,
            }
          : undefined,
      embeddedModule:
        kind === "embedded_module"
          ? {
              targetApp:
                Object.keys(ontology.workshopApps ?? {}).find((k) => k !== app.apiName) || "",
            }
          : undefined,
      pivot:
        kind === "pivot_table"
          ? {
              rowProperty: groupProp || cols[0] || "id",
              columnProperty: cols[1] || cols[0] || "id",
              metricOp: "count",
            }
          : undefined,
      agentType: kind === "aip_agent" ? agentTypes[0] || undefined : undefined,
      contextVariables:
        kind === "aip_agent"
          ? ([firstSetVar, firstSelVar].filter(Boolean) as string[])
          : undefined,
      parentProperty: kind === "tree_table" ? cols[1] || cols[0] : undefined,
      maxDepth: kind === "tree_table" ? 5 : undefined,
      editableColumns: kind === "editable_grid" ? (groupProp ? [groupProp] : cols.slice(1, 2)) : undefined,
      groupByProperty: kind === "kanban_board" ? groupProp : undefined,
      startProperty: kind === "gantt_timeline" ? timeProps[0] || cols[0] : undefined,
      endProperty: kind === "gantt_timeline" ? timeProps[1] || timeProps[0] || cols[0] : undefined,
      filterFields: kind === "filter_bar" ? cols.slice(0, 3) : undefined,
      metric: kind === "metric_card" ? { op: "count", tone: "blue" } : undefined,
      chart:
        kind === "chart"
          ? { chartType: "bar", groupBy: groupProp || cols[0] || "id", metricOp: "count", tone: "blue" }
          : undefined,
      buttons:
        kind === "button_group"
          ? [
              {
                id: "btn_reset",
                label: isEn ? "Reset Filters" : "重置筛选",
                variant: "default",
                events: [{ kind: "resetFilters", targetVariable: firstSetVar }],
              },
            ]
          : undefined,
      actionType:
        kind === "action_panel" || kind === "kanban_board" || kind === "editable_grid" ? actionTypes[0] : undefined,
    };
    const nextWidgets = [...widgets, w];
    commitActivePageWidgets(nextWidgets);
    setSelectedWidgetIdx(nextWidgets.length - 1);
  };

  const updateWidget = (i: number, patch: Partial<WorkshopWidgetSpec>) => {
    const next = widgets.map((w, idx) => (idx === i ? { ...w, ...patch } : w));
    commitActivePageWidgets(next);
  };

  const moveWidget = (i: number, delta: -1 | 1) => {
    const target = i + delta;
    if (target < 0 || target >= widgets.length) return;
    const next = [...widgets];
    const tmp = next[i];
    next[i] = next[target];
    next[target] = tmp;
    commitActivePageWidgets(next);
    setSelectedWidgetIdx(target);
  };

  const removeWidget = (i: number) => {
    const next = widgets.filter((_, idx) => idx !== i);
    commitActivePageWidgets(next);
    setSelectedWidgetIdx(Math.max(0, Math.min(selectedWidgetIdx, next.length - 1)));
  };

  // Resolve ObjectType for the currently selected widget
  const widgetTargetOT = (() => {
    if (!activeWidget) return objectTypes[0]?.apiName || "";
    if (activeWidget.objectType) return activeWidget.objectType;
    const iv = variables.find((v) => v.name === activeWidget.inputVariable);
    if (iv?.objectType) return iv.objectType;
    return variables.find((v) => v.objectType)?.objectType || objectTypes[0]?.apiName || "";
  })();
  const widgetOTSpec = ontology.objectTypes?.[widgetTargetOT];
  const widgetOTProps = (widgetOTSpec?.propertyOrder ?? Object.keys(widgetOTSpec?.properties ?? {})).filter(
    (p) => widgetOTSpec?.properties[p]?.type?.base !== "vector",
  );
  const widgetTSProps = widgetOTProps.filter((p) => widgetOTSpec?.properties[p]?.type?.base === "timeseries");
  const actionSpec = activeWidget?.actionType ? ontology.actionTypes?.[activeWidget.actionType] : undefined;

  return (
    <div className="flex flex-col gap-3" data-testid="visual-workshop-builder">
      {readOnly && (
        <Callout tone="warning">
          <div className="flex items-center gap-1.5 text-[12px]">
            <Lock size={13} />
            {isEn
              ? "Read-only branch: visual editing is disabled to protect production main. Open or create a draft branch to edit."
              : "当前分支为只读状态（主干受保护）：可视化拖拽编辑已锁定，请新建或切换至 OPEN 草稿分支编辑。"}
          </div>
        </Callout>
      )}

      {/* App Metadata & Reactive Variables */}
      <div className="grid grid-cols-1 xl:grid-cols-2 gap-3">
        <Card>
          <CardHeader
            title={
              <div className="flex items-center gap-1.5 text-[12.5px]">
                <Sliders size={13} />
                {isEn ? "Workshop App Metadata" : "应用元数据"}
              </div>
            }
            action={
              <Button
                size="xs"
                variant={showLivePreview ? "primary" : "default"}
                icon={<Eye size={12} />}
                onClick={() => setShowLivePreview((v) => !v)}
              >
                {showLivePreview ? (isEn ? "Hide Preview" : "隐藏实时预览") : (isEn ? "Live Preview" : "开启实时预览")}
              </Button>
            }
          />
          <CardBody className="grid grid-cols-1 sm:grid-cols-2 gap-2.5">
            <div>
              <FieldLabel>apiName</FieldLabel>
              <Input
                value={app.apiName}
                disabled={readOnly}
                onChange={(e) => updateMeta({ apiName: e.target.value })}
              />
            </div>
            <div>
              <FieldLabel>{isEn ? "Display Name" : "显示名称"}</FieldLabel>
              <Input
                value={app.displayName || ""}
                disabled={readOnly}
                onChange={(e) => updateMeta({ displayName: e.target.value })}
              />
            </div>
            <div className="sm:col-span-2">
              <FieldLabel>{isEn ? "Description" : "应用说明"}</FieldLabel>
              <Input
                value={app.description || ""}
                disabled={readOnly}
                onChange={(e) => updateMeta({ description: e.target.value })}
              />
            </div>
            <div>
              <FieldLabel>{t("appBuilder.builderAppNavLabel")}</FieldLabel>
              <Select
                value={app.navigation || "tabs"}
                disabled={readOnly}
                onChange={(e) => updateMeta({ navigation: e.target.value })}
              >
                <option value="tabs">{t("appBuilder.navModeTabs")}</option>
                <option value="sidebar">{t("appBuilder.navModeSidebar")}</option>
              </Select>
            </div>
            <div>
              <FieldLabel>{t("appBuilder.builderAppAccessLabel")}</FieldLabel>
              <Input
                value={(app.access?.allowedGroups ?? []).join(", ")}
                disabled={readOnly}
                placeholder={t("appBuilder.builderCommaGroupsPlaceholder")}
                onChange={(e) =>
                  updateMeta({
                    access: cleanAccess({ ...(app.access ?? {}), allowedGroups: parseCsvList(e.target.value) }),
                  })
                }
              />
            </div>
            <div className="sm:col-span-2 flex items-center justify-between gap-2 pt-1" data-testid="builder-enable-action-cart">
              <span className="text-[12px] font-medium" style={{ color: "var(--text-primary)" }}>
                {t("viewsDossiersWorkshop.builderEnableActionCart")}
              </span>
              <Switch
                checked={Boolean(app.enableActionCart)}
                onChange={(checked) => {
                  if (!readOnly) updateMeta({ enableActionCart: checked || undefined });
                }}
              />
            </div>
          </CardBody>
        </Card>

        <Card>
          <CardHeader
            title={
              <div className="flex items-center gap-1.5 text-[12.5px]">
                <LayoutGrid size={13} />
                {isEn ? `Reactive Variables (${variables.length})` : `响应式联动变量 (${variables.length})`}
              </div>
            }
            action={
              !readOnly ? (
                <Button size="xs" icon={<Plus size={12} />} onClick={addVariable}>
                  {isEn ? "Variable" : "添加变量"}
                </Button>
              ) : undefined
            }
          />
          <CardBody className="flex flex-col gap-1.5 max-h-40 overflow-y-auto">
            {variables.map((v, i) => (
              <div key={`${v.name}-${i}`} className="grid grid-cols-12 gap-1.5 items-center">
                <Input
                  className="col-span-4 h-7 text-[12px] font-mono"
                  value={v.name}
                  disabled={readOnly}
                  onChange={(e) => updateVariable(i, { name: e.target.value })}
                />
                <Select
                  className="col-span-3 h-7 text-[12px]"
                  value={v.kind}
                  disabled={readOnly}
                  onChange={(e) => updateVariable(i, { kind: e.target.value })}
                >
                  <option value="objectSet">objectSet</option>
                  <option value="selectedObject">selectedObject</option>
                  <option value="scalar">scalar</option>
                </Select>
                <Select
                  className="col-span-4 h-7 text-[12px]"
                  value={v.interfaceType ? `@${v.interfaceType}` : v.objectType || ""}
                  disabled={readOnly}
                  onChange={(e) => {
                    const val = e.target.value;
                    if (val.startsWith("@")) {
                      updateVariable(i, { objectType: undefined, interfaceType: val.slice(1) });
                    } else {
                      updateVariable(i, { objectType: val || undefined, interfaceType: undefined });
                    }
                  }}
                >
                  <option value="">--</option>
                  <optgroup label={t("polymorphic.bindObjectTypeGroup")}>
                    {objectTypes.map((ot) => (
                      <option key={ot.apiName} value={ot.apiName}>
                        {ot.apiName}
                      </option>
                    ))}
                  </optgroup>
                  {interfaceTypes.length > 0 && (
                    <optgroup label={t("polymorphic.bindInterfaceTypeGroup")}>
                      {interfaceTypes.map((it) => (
                        <option key={`@${it.apiName}`} value={`@${it.apiName}`}>
                          @{it.apiName}
                        </option>
                      ))}
                    </optgroup>
                  )}
                </Select>
                <div className="col-span-1 flex justify-end">
                  {!readOnly && (
                    <Button size="xs" variant="ghost" icon={<Trash2 size={11} />} onClick={() => removeVariable(i)} />
                  )}
                </div>
              </div>
            ))}
            {variables.length === 0 && (
              <div className="text-[12px] py-2" style={{ color: "var(--text-muted)" }}>
                {isEn ? "No reactive variables yet." : "暂无联动变量。"}
              </div>
            )}
          </CardBody>
        </Card>
      </div>

      {/* Multi-Page Tabs & Page Access Control Bar */}
      <Card>
        <CardHeader
          title={
            <div className="flex items-center gap-2 text-[12.5px]">
              <FilePlus2 size={13} />
              {t("appBuilder.builderPagesTitle")} ({pages.length})
            </div>
          }
          action={
            !readOnly ? (
              <Button size="xs" icon={<Plus size={12} />} onClick={addPage} data-testid="builder-add-page-btn">
                {t("appBuilder.builderAddPageBtn")}
              </Button>
            ) : undefined
          }
        />
        <CardBody className="flex flex-col gap-2.5">
          <div className="flex flex-wrap items-center gap-1.5">
            {pages.map((pg, idx) => {
              const active = idx === safePageIdx;
              const restricted = Boolean(
                pg.access?.allowedGroups?.length || pg.access?.allowedRoles?.length || pg.access?.requiredMarkings?.length,
              );
              return (
                <div
                  key={`${pg.id}-${idx}`}
                  className="inline-flex items-center gap-1 rounded-lg border px-2.5 py-1 text-[12px] cursor-pointer"
                  style={
                    active
                      ? { background: "var(--accent)", color: "#fff", borderColor: "var(--accent)" }
                      : { borderColor: "var(--border-subtle)", color: "var(--text-secondary)" }
                  }
                  onClick={() => {
                    setSelectedPageIdx(idx);
                    setSelectedWidgetIdx(0);
                  }}
                >
                  <span>{pg.title || pg.id}</span>
                  {restricted && <Shield size={11} />}
                  {!readOnly && pages.length > 1 && (
                    <button
                      type="button"
                      className="ml-1 opacity-75 hover:opacity-100"
                      onClick={(e) => {
                        e.stopPropagation();
                        removePage(idx);
                      }}
                    >
                      <Trash2 size={11} />
                    </button>
                  )}
                </div>
              );
            })}
          </div>
          {isMultiPage && activePage && (
            <div className="grid grid-cols-1 sm:grid-cols-3 gap-2 pt-1 border-t" style={{ borderColor: "var(--border-subtle)" }}>
              <div>
                <FieldLabel>{t("appBuilder.builderPageIdLabel")}</FieldLabel>
                <Input
                  value={activePage.id}
                  disabled={readOnly}
                  onChange={(e) => updatePage(safePageIdx, { id: e.target.value })}
                />
              </div>
              <div>
                <FieldLabel>{t("appBuilder.builderPageTitleLabel")}</FieldLabel>
                <Input
                  value={activePage.title}
                  disabled={readOnly}
                  onChange={(e) => updatePage(safePageIdx, { title: e.target.value })}
                />
              </div>
              <div>
                <FieldLabel>{t("appBuilder.builderPageAccessLabel")}</FieldLabel>
                <Input
                  value={(activePage.access?.allowedGroups ?? []).join(", ")}
                  disabled={readOnly}
                  placeholder={t("appBuilder.builderCommaGroupsPlaceholder")}
                  onChange={(e) =>
                    updatePage(safePageIdx, {
                      access: cleanAccess({ ...(activePage.access ?? {}), allowedGroups: parseCsvList(e.target.value) }),
                    })
                  }
                />
              </div>
            </div>
          )}
        </CardBody>
      </Card>

      {/* 12-Col Layout Grid & Selected Widget Inspector */}
      <div className="grid grid-cols-1 xl:grid-cols-12 gap-3">
        {/* Left: 12-column visual widget layout */}
        <Card className="xl:col-span-7">
          <CardHeader
            title={
              <div className="flex items-center gap-2 text-[12.5px]">
                <LayoutGrid size={13} />
                {isEn ? `12-Col Grid Canvas (${widgets.length} widgets)` : `12 列响应式栅格画布（${widgets.length} 个组件）`}
              </div>
            }
            action={
              !readOnly ? (
                <div className="flex flex-wrap items-center gap-1">
                  {(
                    [
                      "filter_bar",
                      "metric_card",
                      "chart",
                      "quiver_card",
                      "object_table",
                      "object_list",
                      "pivot_table",
                      "button_group",
                      "semantic_search",
                      "kanban_board",
                      "gantt_timeline",
                      "editable_grid",
                      "action_panel",
                      "aip_agent",
                    ] as const
                  ).map((k) => (
                    <Button key={k} size="xs" icon={<Plus size={11} />} onClick={() => addWidget(k)} data-testid={`builder-add-widget-${k}`}>
                      {k.replace("_", " ")}
                    </Button>
                  ))}
                </div>
              ) : undefined
            }
          />
          <CardBody>
            <div className="grid grid-cols-12 gap-2">
              {widgets.map((w, i) => {
                const span = Math.max(1, Math.min(12, w.colSpan ?? 6));
                const active = i === safeIdx;
                return (
                  <div
                    key={`${w.id}-${i}`}
                    onClick={() => setSelectedWidgetIdx(i)}
                    style={{
                      gridColumn: `span ${span} / span ${span}`,
                      borderColor: active ? "var(--accent)" : "var(--border-subtle)",
                      background: active ? "var(--accent-soft)" : "var(--bg-subtle)",
                    }}
                    className="rounded-lg border p-2.5 cursor-pointer transition-all flex flex-col gap-1.5"
                  >
                    <div className="flex items-center justify-between gap-1">
                      <div className="flex items-center gap-1.5 min-w-0">
                        <Badge tone="blue" mono>{w.kind}</Badge>
                        <span className="text-[12px] font-semibold truncate" style={{ color: "var(--text-primary)" }}>
                          {w.title || w.id}
                        </span>
                      </div>
                      <Badge tone="neutral" mono>{span}/12</Badge>
                    </div>
                    <div className="flex items-center justify-between gap-1 text-[11px]" style={{ color: "var(--text-muted)" }}>
                      <span className="font-mono truncate">
                        {w.inputVariable ? `in:${w.inputVariable}` : ""}
                        {w.outputVariable ? ` → out:${w.outputVariable}` : ""}
                        {w.actionType ? ` act:${w.actionType}` : ""}
                      </span>
                      {!readOnly && (
                        <div className="flex items-center gap-0.5 shrink-0" onClick={(e) => e.stopPropagation()}>
                          <button
                            type="button"
                            className="p-0.5 rounded hover:bg-black/10 disabled:opacity-30"
                            disabled={i === 0}
                            onClick={() => moveWidget(i, -1)}
                            title={isEn ? "Move up" : "上移"}
                          >
                            <ArrowUp size={11} />
                          </button>
                          <button
                            type="button"
                            className="p-0.5 rounded hover:bg-black/10 disabled:opacity-30"
                            disabled={i === widgets.length - 1}
                            onClick={() => moveWidget(i, 1)}
                            title={isEn ? "Move down" : "下移"}
                          >
                            <ArrowDown size={11} />
                          </button>
                          <button
                            type="button"
                            className="p-0.5 rounded hover:bg-red-500/20 text-red-500"
                            onClick={() => removeWidget(i)}
                            title={isEn ? "Remove widget" : "删除组件"}
                          >
                            <Trash2 size={11} />
                          </button>
                        </div>
                      )}
                    </div>
                  </div>
                );
              })}
            </div>
          </CardBody>
        </Card>

        {/* Right: Widget Property Inspector */}
        <Card className="xl:col-span-5">
          <CardHeader
            title={
              <span className="text-[12.5px]">
                {activeWidget
                  ? isEn
                    ? `Inspector: ${activeWidget.id}`
                    : `组件属性面板：${activeWidget.id}`
                  : isEn
                    ? "Select a widget"
                    : "选择组件以编辑"}
              </span>
            }
          />
          <CardBody className="flex flex-col gap-2.5">
            {activeWidget ? (
              <>
                <div className="grid grid-cols-2 gap-2">
                  <div>
                    <FieldLabel>Widget ID</FieldLabel>
                    <Input
                      value={activeWidget.id}
                      disabled={readOnly}
                      onChange={(e) => updateWidget(safeIdx, { id: e.target.value })}
                    />
                  </div>
                  <div>
                    <FieldLabel>{isEn ? "Grid ColSpan (1-12)" : "栅格列宽 (colSpan)"}</FieldLabel>
                    <Select
                      value={String(activeWidget.colSpan ?? 6)}
                      disabled={readOnly}
                      onChange={(e) => updateWidget(safeIdx, { colSpan: Number(e.target.value) })}
                    >
                      {[3, 4, 5, 6, 7, 8, 12].map((n) => (
                        <option key={n} value={n}>
                          {n} / 12
                        </option>
                      ))}
                    </Select>
                  </div>
                </div>

                <div className="grid grid-cols-2 gap-2">
                  <div>
                    <FieldLabel>{isEn ? "Kind" : "组件类型"}</FieldLabel>
                    <Select
                      value={activeWidget.kind}
                      disabled={readOnly}
                      onChange={(e) => updateWidget(safeIdx, { kind: e.target.value })}
                    >
                      {WIDGET_KINDS.map((k) => (
                        <option key={k.value} value={k.value}>
                          {isEn ? k.en : k.zh}
                        </option>
                      ))}
                    </Select>
                  </div>
                  <div>
                    <FieldLabel>{isEn ? "Title" : "标题"}</FieldLabel>
                    <Input
                      value={activeWidget.title || ""}
                      disabled={readOnly}
                      onChange={(e) => updateWidget(safeIdx, { title: e.target.value })}
                    />
                  </div>
                </div>

                <div className="grid grid-cols-2 gap-2">
                  <div>
                    <FieldLabel>inputVariable</FieldLabel>
                    <Select
                      value={activeWidget.inputVariable || ""}
                      disabled={readOnly}
                      onChange={(e) => updateWidget(safeIdx, { inputVariable: e.target.value || undefined })}
                    >
                      <option value="">--</option>
                      {variables.map((v) => (
                        <option key={v.name} value={v.name}>
                          {v.name} ({v.kind})
                        </option>
                      ))}
                    </Select>
                  </div>
                  <div>
                    <FieldLabel>outputVariable</FieldLabel>
                    <Select
                      value={activeWidget.outputVariable || ""}
                      disabled={readOnly}
                      onChange={(e) => updateWidget(safeIdx, { outputVariable: e.target.value || undefined })}
                    >
                      <option value="">--</option>
                      {variables.map((v) => (
                        <option key={v.name} value={v.name}>
                          {v.name} ({v.kind})
                        </option>
                      ))}
                    </Select>
                  </div>
                </div>

                {activeWidget.kind === "metric_card" && (
                  <div className="grid grid-cols-3 gap-2">
                    <div>
                      <FieldLabel>metric.op</FieldLabel>
                      <Select
                        value={activeWidget.metric?.op || "count"}
                        disabled={readOnly}
                        onChange={(e) =>
                          updateWidget(safeIdx, { metric: { ...(activeWidget.metric ?? {}), op: e.target.value } })
                        }
                      >
                        <option value="count">count</option>
                        <option value="sum">sum</option>
                        <option value="avg">avg</option>
                        <option value="min">min</option>
                        <option value="max">max</option>
                      </Select>
                    </div>
                    <div>
                      <FieldLabel>metric.field</FieldLabel>
                      <Select
                        value={activeWidget.metric?.field || ""}
                        disabled={readOnly || (activeWidget.metric?.op || "count") === "count"}
                        onChange={(e) =>
                          updateWidget(safeIdx, {
                            metric: { ...(activeWidget.metric ?? {}), field: e.target.value || undefined },
                          })
                        }
                      >
                        <option value="">--</option>
                        {widgetOTProps.map((p) => (
                          <option key={p} value={p}>
                            {p}
                          </option>
                        ))}
                      </Select>
                    </div>
                    <div>
                      <FieldLabel>metric.tone</FieldLabel>
                      <Select
                        value={activeWidget.metric?.tone || "blue"}
                        disabled={readOnly}
                        onChange={(e) =>
                          updateWidget(safeIdx, { metric: { ...(activeWidget.metric ?? {}), tone: e.target.value } })
                        }
                      >
                        {["neutral", "blue", "green", "amber", "red", "ai"].map((tone) => (
                          <option key={tone} value={tone}>
                            {tone}
                          </option>
                        ))}
                      </Select>
                    </div>
                  </div>
                )}

                {(activeWidget.kind === "object_table" ||
                  activeWidget.kind === "filter_bar" ||
                  activeWidget.kind === "kanban_board" ||
                  activeWidget.kind === "editable_grid") && (
                  <div>
                    <FieldLabel>
                      {activeWidget.kind === "filter_bar"
                        ? isEn
                          ? "Filter Fields (comma-separated)"
                          : "筛选字段 (逗号分隔)"
                        : isEn
                          ? "Visible Columns / Card Fields (comma-separated)"
                          : "展示列 / 卡片字段 (逗号分隔)"}
                    </FieldLabel>
                    <Input
                      className="w-full"
                      value={
                        activeWidget.kind === "filter_bar"
                          ? (activeWidget.filterFields ?? []).join(", ")
                          : (activeWidget.columns ?? []).join(", ")
                      }
                      disabled={readOnly}
                      onChange={(e) => {
                        const list = e.target.value
                          .split(",")
                          .map((s) => s.trim())
                          .filter(Boolean);
                        if (activeWidget.kind === "filter_bar") updateWidget(safeIdx, { filterFields: list });
                        else updateWidget(safeIdx, { columns: list });
                      }}
                    />
                  </div>
                )}

                {activeWidget.kind === "editable_grid" && (
                  <div>
                    <FieldLabel>{isEn ? "Editable Columns (comma-separated)" : "允许行内编辑列 (editableColumns)"}</FieldLabel>
                    <Input
                      className="w-full"
                      value={(activeWidget.editableColumns ?? []).join(", ")}
                      disabled={readOnly}
                      onChange={(e) =>
                        updateWidget(safeIdx, {
                          editableColumns: e.target.value
                            .split(",")
                            .map((s) => s.trim())
                            .filter(Boolean),
                        })
                      }
                    />
                  </div>
                )}

                {(activeWidget.kind === "kanban_board" || activeWidget.kind === "gantt_timeline") && (
                  <div>
                    <FieldLabel>groupByProperty</FieldLabel>
                    <Select
                      className="w-full"
                      value={activeWidget.groupByProperty || ""}
                      disabled={readOnly}
                      onChange={(e) => updateWidget(safeIdx, { groupByProperty: e.target.value || undefined })}
                    >
                      <option value="">--</option>
                      {widgetOTProps.map((p) => (
                        <option key={p} value={p}>
                          {p}
                        </option>
                      ))}
                    </Select>
                  </div>
                )}

                {activeWidget.kind === "chart" && (
                  <div className="flex flex-col gap-2 rounded-lg border p-2.5" style={{ borderColor: "var(--border-subtle)" }}>
                    <div className="text-[11.5px] font-semibold" style={{ color: "var(--text-secondary)" }}>
                      {t("appBuilder.builderChartConfigTitle")}
                    </div>
                    <div className="grid grid-cols-2 gap-2">
                      <div>
                        <FieldLabel>{t("appBuilder.builderChartTypeLabel")}</FieldLabel>
                        <Select
                          value={activeWidget.chart?.chartType || "bar"}
                          disabled={readOnly}
                          onChange={(e) =>
                            updateWidget(safeIdx, {
                              chart: {
                                groupBy: activeWidget.chart?.groupBy || widgetOTProps[0] || "id",
                                ...(activeWidget.chart ?? {}),
                                chartType: e.target.value,
                              },
                            })
                          }
                        >
                          <option value="bar">{t("appBuilder.chartTypeBar")}</option>
                          <option value="line">{t("appBuilder.chartTypeLine")}</option>
                          <option value="area">{t("appBuilder.chartTypeArea")}</option>
                          <option value="pie">{t("appBuilder.chartTypePie")}</option>
                          <option value="donut">{t("appBuilder.chartTypeDonut")}</option>
                        </Select>
                      </div>
                      <div>
                        <FieldLabel>{t("appBuilder.builderChartGroupByLabel")}</FieldLabel>
                        <Select
                          value={activeWidget.chart?.groupBy || ""}
                          disabled={readOnly}
                          onChange={(e) =>
                            updateWidget(safeIdx, {
                              chart: {
                                chartType: activeWidget.chart?.chartType || "bar",
                                ...(activeWidget.chart ?? {}),
                                groupBy: e.target.value,
                              },
                            })
                          }
                        >
                          <option value="">--</option>
                          {widgetOTProps.map((p) => (
                            <option key={p} value={p}>
                              {p}
                            </option>
                          ))}
                        </Select>
                      </div>
                    </div>
                    <div className="grid grid-cols-3 gap-2">
                      <div>
                        <FieldLabel>{t("appBuilder.builderChartMetricOpLabel")}</FieldLabel>
                        <Select
                          value={activeWidget.chart?.metricOp || "count"}
                          disabled={readOnly}
                          onChange={(e) =>
                            updateWidget(safeIdx, {
                              chart: {
                                chartType: activeWidget.chart?.chartType || "bar",
                                groupBy: activeWidget.chart?.groupBy || widgetOTProps[0] || "id",
                                ...(activeWidget.chart ?? {}),
                                metricOp: e.target.value,
                              },
                            })
                          }
                        >
                          <option value="count">count</option>
                          <option value="sum">sum</option>
                          <option value="avg">avg</option>
                          <option value="min">min</option>
                          <option value="max">max</option>
                        </Select>
                      </div>
                      <div>
                        <FieldLabel>{t("appBuilder.builderChartMetricFieldLabel")}</FieldLabel>
                        <Select
                          value={activeWidget.chart?.metricField || ""}
                          disabled={readOnly || (activeWidget.chart?.metricOp || "count") === "count"}
                          onChange={(e) =>
                            updateWidget(safeIdx, {
                              chart: {
                                chartType: activeWidget.chart?.chartType || "bar",
                                groupBy: activeWidget.chart?.groupBy || widgetOTProps[0] || "id",
                                ...(activeWidget.chart ?? {}),
                                metricField: e.target.value || undefined,
                              },
                            })
                          }
                        >
                          <option value="">--</option>
                          {widgetOTProps.map((p) => (
                            <option key={p} value={p}>
                              {p}
                            </option>
                          ))}
                        </Select>
                      </div>
                      <div>
                        <FieldLabel>{t("appBuilder.builderChartLimitLabel")}</FieldLabel>
                        <Input
                          type="number"
                          value={String(activeWidget.chart?.limit ?? 12)}
                          disabled={readOnly}
                          onChange={(e) =>
                            updateWidget(safeIdx, {
                              chart: {
                                chartType: activeWidget.chart?.chartType || "bar",
                                groupBy: activeWidget.chart?.groupBy || widgetOTProps[0] || "id",
                                ...(activeWidget.chart ?? {}),
                                limit: Math.round(Number(e.target.value)) || 12,
                              },
                            })
                          }
                        />
                      </div>
                    </div>
                  </div>
                )}

                {activeWidget.kind === "gantt_timeline" && (
                  <div className="flex flex-col gap-2">
                    <div className="grid grid-cols-2 gap-2">
                      <div>
                        <FieldLabel>startProperty</FieldLabel>
                        <Select
                          className="w-full"
                          value={activeWidget.startProperty || ""}
                          disabled={readOnly}
                          onChange={(e) => updateWidget(safeIdx, { startProperty: e.target.value || undefined })}
                        >
                          <option value="">--</option>
                          {widgetOTProps.map((p) => (
                            <option key={p} value={p}>
                              {p}
                            </option>
                          ))}
                        </Select>
                      </div>
                      <div>
                        <FieldLabel>endProperty</FieldLabel>
                        <Select
                          className="w-full"
                          value={activeWidget.endProperty || ""}
                          disabled={readOnly}
                          onChange={(e) => updateWidget(safeIdx, { endProperty: e.target.value || undefined })}
                        >
                          <option value="">--</option>
                          {widgetOTProps.map((p) => (
                            <option key={p} value={p}>
                              {p}
                            </option>
                          ))}
                        </Select>
                      </div>
                    </div>
                    <div className="rounded-lg border p-2.5 flex flex-col gap-2" style={{ borderColor: "var(--border-subtle)" }}>
                      <div className="flex items-center justify-between gap-2">
                        <span className="text-[11.5px] font-semibold" style={{ color: "var(--text-secondary)" }}>
                          {t("appBuilder.builderGanttEditTitle")}
                        </span>
                        <Switch
                          checked={Boolean(activeWidget.editable)}
                          onChange={(next) => {
                            if (!readOnly) updateWidget(safeIdx, { editable: next || undefined });
                          }}
                          label={t("appBuilder.builderGanttEditableLabel")}
                        />
                      </div>
                      {activeWidget.editable && (
                        <div className="grid grid-cols-2 gap-2">
                          <div>
                            <FieldLabel>actionType</FieldLabel>
                            <Select
                              value={activeWidget.actionType || ""}
                              disabled={readOnly}
                              onChange={(e) => updateWidget(safeIdx, { actionType: e.target.value || undefined })}
                            >
                              <option value="">--</option>
                              {actionTypes.map((a) => (
                                <option key={a} value={a}>
                                  {a}
                                </option>
                              ))}
                            </Select>
                          </div>
                          <div>
                            <FieldLabel>objectParam</FieldLabel>
                            <Input
                              value={activeWidget.objectParam || ""}
                              disabled={readOnly}
                              onChange={(e) => updateWidget(safeIdx, { objectParam: e.target.value || undefined })}
                            />
                          </div>
                          <div>
                            <FieldLabel>{t("appBuilder.builderGanttStartParamLabel")}</FieldLabel>
                            <Input
                              value={activeWidget.startParam || ""}
                              disabled={readOnly}
                              onChange={(e) => updateWidget(safeIdx, { startParam: e.target.value || undefined })}
                            />
                          </div>
                          <div>
                            <FieldLabel>{t("appBuilder.builderGanttEndParamLabel")}</FieldLabel>
                            <Input
                              value={activeWidget.endParam || ""}
                              disabled={readOnly}
                              onChange={(e) => updateWidget(safeIdx, { endParam: e.target.value || undefined })}
                            />
                          </div>
                          <div>
                            <FieldLabel>{t("appBuilder.builderGanttLaneParamLabel")}</FieldLabel>
                            <Input
                              value={activeWidget.laneParam || ""}
                              disabled={readOnly}
                              onChange={(e) => updateWidget(safeIdx, { laneParam: e.target.value || undefined })}
                            />
                          </div>
                          <div>
                            <FieldLabel>{t("appBuilder.builderGanttStepHoursLabel")}</FieldLabel>
                            <Input
                              type="number"
                              value={String(activeWidget.stepHours ?? 6)}
                              disabled={readOnly}
                              onChange={(e) => updateWidget(safeIdx, { stepHours: Math.round(Number(e.target.value)) || undefined })}
                            />
                          </div>
                        </div>
                      )}
                    </div>
                  </div>
                )}

                {activeWidget.kind === "markdown_card" && (
                  <div>
                    <FieldLabel>{t("workshopWidgets.builderMarkdownTemplate")}</FieldLabel>
                    <Textarea
                      rows={4}
                      value={activeWidget.markdownTemplate || ""}
                      disabled={readOnly}
                      onChange={(e) => updateWidget(safeIdx, { markdownTemplate: e.target.value })}
                    />
                  </div>
                )}

                {activeWidget.kind === "tree_table" && (
                  <div className="grid grid-cols-1 md:grid-cols-2 gap-2">
                    <div>
                      <FieldLabel>{t("workshopWidgets.builderParentProperty")}</FieldLabel>
                      <Input
                        className="w-full"
                        value={activeWidget.parentProperty || ""}
                        disabled={readOnly}
                        onChange={(e) => updateWidget(safeIdx, { parentProperty: e.target.value || undefined })}
                      />
                    </div>
                    <div>
                      <FieldLabel>{t("workshopWidgets.builderMaxDepth")}</FieldLabel>
                      <Input
                        type="number"
                        min={1}
                        max={10}
                        className="w-full"
                        value={String(activeWidget.maxDepth ?? 5)}
                        disabled={readOnly}
                        onChange={(e) => updateWidget(safeIdx, { maxDepth: Math.round(Number(e.target.value)) || undefined })}
                      />
                    </div>
                  </div>
                )}

                {activeWidget.kind === "object_diff" && (
                  <div className="grid grid-cols-1 md:grid-cols-3 gap-2">
                    <div>
                      <FieldLabel>{t("workshopWidgets.builderDiffMode")}</FieldLabel>
                      <Select
                        className="w-full"
                        value={activeWidget.diffMode || "scenario"}
                        disabled={readOnly}
                        onChange={(e) =>
                          updateWidget(safeIdx, {
                            diffMode: e.target.value as "objects" | "scenario",
                            ...(e.target.value === "scenario" ? { compareVariable: undefined } : {}),
                          })
                        }
                      >
                        <option value="scenario">{t("workshopWidgets.diffModeScenario")}</option>
                        <option value="objects">{t("workshopWidgets.diffModeObjects")}</option>
                      </Select>
                    </div>
                    {activeWidget.diffMode === "objects" && (
                      <div>
                        <FieldLabel>{t("workshopWidgets.builderCompareVariable")}</FieldLabel>
                        <Select
                          className="w-full"
                          value={activeWidget.compareVariable || ""}
                          disabled={readOnly}
                          onChange={(e) => updateWidget(safeIdx, { compareVariable: e.target.value || undefined })}
                        >
                          <option value="">--</option>
                          {variables
                            .filter((v) => v.kind === "selectedObject")
                            .map((v) => (
                              <option key={v.name} value={v.name}>
                                {v.name}
                              </option>
                            ))}
                        </Select>
                      </div>
                    )}
                    <div className={activeWidget.diffMode === "objects" ? "" : "md:col-span-2"}>
                      <FieldLabel>{t("workshopWidgets.builderDiffProperties")}</FieldLabel>
                      <Input
                        className="w-full"
                        value={(activeWidget.diffProperties ?? []).join(", ")}
                        disabled={readOnly}
                        onChange={(e) => updateWidget(safeIdx, { diffProperties: parseCsvList(e.target.value) })}
                      />
                    </div>
                  </div>
                )}

                {activeWidget.kind === "document_preview" && (
                  <div className="grid grid-cols-2 gap-2">
                    <div>
                      <FieldLabel>mediaSet</FieldLabel>
                      <Input
                        className="w-full"
                        value={activeWidget.mediaSet || ""}
                        disabled={readOnly}
                        placeholder="mro_vision_manuals"
                        onChange={(e) => updateWidget(safeIdx, { mediaSet: e.target.value || undefined })}
                      />
                    </div>
                    <div>
                      <FieldLabel>attachmentProperty</FieldLabel>
                      <Select
                        className="w-full"
                        value={activeWidget.attachmentProperty || ""}
                        disabled={readOnly}
                        onChange={(e) => updateWidget(safeIdx, { attachmentProperty: e.target.value || undefined })}
                      >
                        <option value="">--</option>
                        {widgetOTProps.map((p) => (
                          <option key={p} value={p}>
                            {p}
                          </option>
                        ))}
                      </Select>
                    </div>
                  </div>
                )}

                {(activeWidget.kind === "kanban_board" || activeWidget.kind === "editable_grid") && (
                  <div className="grid grid-cols-3 gap-2">
                    <div>
                      <FieldLabel>actionType</FieldLabel>
                      <Select
                        className="w-full"
                        value={activeWidget.actionType || ""}
                        disabled={readOnly}
                        onChange={(e) => updateWidget(safeIdx, { actionType: e.target.value || undefined })}
                      >
                        <option value="">--</option>
                        {actionTypes.map((a) => (
                          <option key={a} value={a}>
                            {a}
                          </option>
                        ))}
                      </Select>
                    </div>
                    <div>
                      <FieldLabel>objectParam</FieldLabel>
                      <Input
                        className="w-full"
                        value={activeWidget.objectParam || ""}
                        disabled={readOnly}
                        placeholder="workOrder"
                        onChange={(e) => updateWidget(safeIdx, { objectParam: e.target.value || undefined })}
                      />
                    </div>
                    <div>
                      <FieldLabel>statusParam</FieldLabel>
                      <Input
                        className="w-full"
                        value={activeWidget.statusParam || ""}
                        disabled={readOnly}
                        placeholder="status"
                        onChange={(e) => updateWidget(safeIdx, { statusParam: e.target.value || undefined })}
                      />
                    </div>
                  </div>
                )}

                {activeWidget.kind === "timeseries_chart" && (
                  <div>
                    <FieldLabel>timeseriesProperty</FieldLabel>
                    <Select
                      value={activeWidget.timeseriesProperty || ""}
                      disabled={readOnly}
                      onChange={(e) => updateWidget(safeIdx, { timeseriesProperty: e.target.value || undefined })}
                    >
                      <option value="">--</option>
                      {widgetTSProps.map((p) => (
                        <option key={p} value={p}>
                          {p}
                        </option>
                      ))}
                    </Select>
                  </div>
                )}

                {activeWidget.kind === "object_view" && (
                  <div>
                    <FieldLabel>config.objectView</FieldLabel>
                    <Select
                      value={String(activeWidget.config?.objectView ?? "")}
                      disabled={readOnly}
                      onChange={(e) =>
                        updateWidget(safeIdx, {
                          config: { ...(activeWidget.config ?? {}), objectView: e.target.value || undefined },
                        })
                      }
                    >
                      <option value="">({isEn ? "Default" : "默认视图"})</option>
                      {objectViews.map((v) => (
                        <option key={v} value={v}>
                          {v}
                        </option>
                      ))}
                    </Select>
                  </div>
                )}

                {activeWidget.kind === "quiver_card" && (
                  <div className="flex flex-col gap-2" data-testid="inspector-quiver-card">
                    <div className="grid grid-cols-2 gap-2">
                      <div>
                        <FieldLabel>{t("appBuilder.builderQuiverBoardId")}</FieldLabel>
                        <Input
                          className="w-full"
                          value={activeWidget.quiverCard?.boardId || ""}
                          disabled={readOnly}
                          placeholder="qb_..."
                          onChange={(e) =>
                            updateWidget(safeIdx, {
                              quiverCard: { ...(activeWidget.quiverCard ?? {}), boardId: e.target.value || undefined },
                            })
                          }
                        />
                      </div>
                      <div>
                        <FieldLabel>{t("appBuilder.builderQuiverCardId")}</FieldLabel>
                        <Input
                          className="w-full"
                          value={activeWidget.quiverCard?.cardId || ""}
                          disabled={readOnly}
                          placeholder="card_1"
                          onChange={(e) =>
                            updateWidget(safeIdx, {
                              quiverCard: { ...(activeWidget.quiverCard ?? {}), cardId: e.target.value || undefined },
                            })
                          }
                        />
                      </div>
                    </div>
                    <div className="grid grid-cols-3 gap-2">
                      <div>
                        <FieldLabel>{t("appBuilder.builderQuiverCardKind")}</FieldLabel>
                        <Select
                          className="w-full"
                          value={activeWidget.quiverCard?.cardKind || "aggregate_chart"}
                          disabled={readOnly}
                          onChange={(e) =>
                            updateWidget(safeIdx, {
                              quiverCard: { ...(activeWidget.quiverCard ?? {}), cardKind: e.target.value },
                            })
                          }
                        >
                          <option value="aggregate_chart">aggregate_chart</option>
                          <option value="metric">metric</option>
                          <option value="timeseries_formula">timeseries_formula</option>
                        </Select>
                      </div>
                      <div>
                        <FieldLabel>objectType</FieldLabel>
                        <Select
                          className="w-full"
                          value={
                            activeWidget.quiverCard?.interfaceType
                              ? `@${activeWidget.quiverCard.interfaceType}`
                              : activeWidget.quiverCard?.objectType || ""
                          }
                          disabled={readOnly}
                          onChange={(e) => {
                            const val = e.target.value;
                            if (val.startsWith("@")) {
                              updateWidget(safeIdx, {
                                quiverCard: { ...(activeWidget.quiverCard ?? {}), objectType: undefined, interfaceType: val.slice(1) },
                              });
                            } else {
                              updateWidget(safeIdx, {
                                quiverCard: { ...(activeWidget.quiverCard ?? {}), objectType: val || undefined, interfaceType: undefined },
                              });
                            }
                          }}
                        >
                          <option value="">--</option>
                          {objectTypes.map((ot) => (
                            <option key={ot.apiName} value={ot.apiName}>
                              {ot.apiName}
                            </option>
                          ))}
                          {interfaceTypes.map((it) => (
                            <option key={`@${it.apiName}`} value={`@${it.apiName}`}>
                              @{it.apiName}
                            </option>
                          ))}
                        </Select>
                      </div>
                      <div>
                        <FieldLabel>chartType</FieldLabel>
                        <Select
                          className="w-full"
                          value={activeWidget.quiverCard?.chartType || "bar"}
                          disabled={readOnly}
                          onChange={(e) =>
                            updateWidget(safeIdx, {
                              quiverCard: { ...(activeWidget.quiverCard ?? {}), chartType: e.target.value },
                            })
                          }
                        >
                          {["bar", "line", "area", "pie", "donut"].map((ct) => (
                            <option key={ct} value={ct}>
                              {ct}
                            </option>
                          ))}
                        </Select>
                      </div>
                    </div>
                    <div className="grid grid-cols-3 gap-2">
                      <div>
                        <FieldLabel>groupBy</FieldLabel>
                        <Input
                          className="w-full"
                          value={activeWidget.quiverCard?.groupBy || ""}
                          disabled={readOnly}
                          onChange={(e) =>
                            updateWidget(safeIdx, {
                              quiverCard: { ...(activeWidget.quiverCard ?? {}), groupBy: e.target.value || undefined },
                            })
                          }
                        />
                      </div>
                      <div>
                        <FieldLabel>metricOp</FieldLabel>
                        <Select
                          className="w-full"
                          value={activeWidget.quiverCard?.metricOp || "count"}
                          disabled={readOnly}
                          onChange={(e) =>
                            updateWidget(safeIdx, {
                              quiverCard: { ...(activeWidget.quiverCard ?? {}), metricOp: e.target.value },
                            })
                          }
                        >
                          {["count", "countDistinct", "sum", "avg", "min", "max", "p50", "p90", "p95", "p99"].map((op) => (
                            <option key={op} value={op}>
                              {op}
                            </option>
                          ))}
                        </Select>
                      </div>
                      <div>
                        <FieldLabel>metricField</FieldLabel>
                        <Input
                          className="w-full"
                          value={activeWidget.quiverCard?.metricField || ""}
                          disabled={readOnly}
                          onChange={(e) =>
                            updateWidget(safeIdx, {
                              quiverCard: { ...(activeWidget.quiverCard ?? {}), metricField: e.target.value || undefined },
                            })
                          }
                        />
                      </div>
                    </div>
                    {activeWidget.quiverCard?.cardKind === "timeseries_formula" && (
                      <div>
                        <FieldLabel>formula</FieldLabel>
                        <Input
                          className="w-full"
                          value={activeWidget.quiverCard?.formula || ""}
                          disabled={readOnly}
                          placeholder="rollingMean(egt, 5)"
                          onChange={(e) =>
                            updateWidget(safeIdx, {
                              quiverCard: { ...(activeWidget.quiverCard ?? {}), formula: e.target.value || undefined },
                            })
                          }
                        />
                      </div>
                    )}
                    <div>
                      <FieldLabel>{t("appBuilder.builderQuiverParamBindings")}</FieldLabel>
                      <Input
                        className="w-full"
                        data-testid="inspector-quiver-param-bindings"
                        value={Object.entries(activeWidget.quiverCard?.parameterBindings ?? {})
                          .map(([k, v]) => `${k}=${v}`)
                          .join(", ")}
                        disabled={readOnly}
                        placeholder="status=selectedStatus"
                        onChange={(e) => {
                          const bindings: Record<string, string> = {};
                          for (const seg of e.target.value.split(",")) {
                            const idx = seg.indexOf("=");
                            if (idx > 0) {
                              const k = seg.slice(0, idx).trim();
                              const v = seg.slice(idx + 1).trim();
                              if (k && v) bindings[k] = v;
                            }
                          }
                          updateWidget(safeIdx, {
                            quiverCard: {
                              ...(activeWidget.quiverCard ?? {}),
                              parameterBindings: Object.keys(bindings).length > 0 ? bindings : undefined,
                            },
                          });
                        }}
                      />
                    </div>
                    <div className="grid grid-cols-2 gap-2">
                      <div>
                        <FieldLabel>{t("appBuilder.builderQuiverClickVar")}</FieldLabel>
                        <Select
                          className="w-full"
                          data-testid="inspector-quiver-click-var"
                          value={activeWidget.events?.onChartClick?.[0]?.targetVariable || ""}
                          disabled={readOnly}
                          onChange={(e) => {
                            const tv = e.target.value;
                            const nextEvents = { ...(activeWidget.events ?? {}) };
                            if (!tv) {
                              delete nextEvents.onChartClick;
                            } else {
                              const existing = activeWidget.events?.onChartClick?.[0];
                              nextEvents.onChartClick = [
                                {
                                  kind: existing?.kind || "setVariable",
                                  targetVariable: tv,
                                  filterField: existing?.filterField || activeWidget.quiverCard?.groupBy || "status",
                                  value: "{{clicked.group}}",
                                },
                              ];
                            }
                            updateWidget(safeIdx, {
                              events: Object.keys(nextEvents).length > 0 ? nextEvents : undefined,
                            });
                          }}
                        >
                          <option value="">--</option>
                          {variables.map((v) => (
                            <option key={v.name} value={v.name}>
                              {v.name} ({v.kind})
                            </option>
                          ))}
                        </Select>
                      </div>
                      <div>
                        <FieldLabel>{t("appBuilder.builderQuiverClickField")}</FieldLabel>
                        <Input
                          className="w-full"
                          value={activeWidget.events?.onChartClick?.[0]?.filterField || ""}
                          disabled={readOnly || !activeWidget.events?.onChartClick?.[0]}
                          placeholder="status"
                          onChange={(e) => {
                            const existing = activeWidget.events?.onChartClick?.[0];
                            if (!existing) return;
                            updateWidget(safeIdx, {
                              events: {
                                ...(activeWidget.events ?? {}),
                                onChartClick: [{ ...existing, filterField: e.target.value || undefined }],
                              },
                            });
                          }}
                        />
                      </div>
                    </div>
                  </div>
                )}

                {activeWidget.kind === "process_flow" && (() => {
                  const boundVar = variables.find((v) => v.name === activeWidget.inputVariable);
                  const boundOT = boundVar?.objectType ? ontology.objectTypes?.[boundVar.objectType] : undefined;
                  const enumStateProps = Object.values(boundOT?.properties ?? {}).filter((p) => {
                    if (p.derived || p.type?.base !== "string" || p.type?.elem) return false;
                    if (boundOT?.stateMachine?.property === p.apiName) return true;
                    if ((p.constraints?.enum?.length ?? 0) > 0) return true;
                    const vt = p.valueType ? ontology.valueTypes?.[p.valueType] : undefined;
                    return (vt?.constraints?.enum?.length ?? 0) > 0;
                  });
                  return (
                    <div className="flex flex-col gap-2" data-testid="inspector-process-flow">
                      <div className="grid grid-cols-2 gap-2">
                        <div>
                          <FieldLabel>{t("appBuilder.builderProcessFlowStateProp")}</FieldLabel>
                          <Select
                            className="w-full"
                            data-testid="inspector-process-flow-state"
                            value={activeWidget.processFlow?.stateProperty || ""}
                            disabled={readOnly}
                            onChange={(e) =>
                              updateWidget(safeIdx, {
                                processFlow: {
                                  slaThresholdSeconds: activeWidget.processFlow?.slaThresholdSeconds ?? 3600,
                                  ...(activeWidget.processFlow ?? {}),
                                  stateProperty: e.target.value || undefined,
                                },
                              })
                            }
                          >
                            <option value="">{t("appBuilder.builderProcessFlowStateAuto")}</option>
                            {enumStateProps.map((p) => (
                              <option key={p.apiName} value={p.apiName}>
                                {p.apiName}
                              </option>
                            ))}
                          </Select>
                        </div>
                        <div>
                          <FieldLabel>{t("appBuilder.builderProcessFlowTargetVar")}</FieldLabel>
                          <Select
                            className="w-full"
                            data-testid="inspector-process-flow-target-var"
                            value={activeWidget.processFlow?.targetVariable || ""}
                            disabled={readOnly}
                            onChange={(e) =>
                              updateWidget(safeIdx, {
                                processFlow: {
                                  slaThresholdSeconds: activeWidget.processFlow?.slaThresholdSeconds ?? 3600,
                                  ...(activeWidget.processFlow ?? {}),
                                  targetVariable: e.target.value || undefined,
                                },
                              })
                            }
                          >
                            <option value="">--</option>
                            {variables
                              .filter((v) => v.kind === "objectSet")
                              .map((v) => (
                                <option key={v.name} value={v.name}>
                                  {v.name} ({v.objectType || "objectSet"})
                                </option>
                              ))}
                          </Select>
                        </div>
                      </div>
                      <div className="grid grid-cols-3 gap-2">
                        <div>
                          <FieldLabel>{t("appBuilder.builderProcessFlowSla")}</FieldLabel>
                          <Input
                            type="number"
                            min={1}
                            className="w-full"
                            data-testid="inspector-process-flow-sla"
                            value={String(activeWidget.processFlow?.slaThresholdSeconds ?? 3600)}
                            disabled={readOnly}
                            onChange={(e) =>
                              updateWidget(safeIdx, {
                                processFlow: {
                                  ...(activeWidget.processFlow ?? {}),
                                  slaThresholdSeconds: Math.max(1, Number(e.target.value) || 3600),
                                },
                              })
                            }
                          />
                        </div>
                        <div>
                          <FieldLabel>{t("appBuilder.builderProcessFlowWindowDays")}</FieldLabel>
                          <Input
                            type="number"
                            min={1}
                            max={365}
                            className="w-full"
                            data-testid="inspector-process-flow-window"
                            value={String(activeWidget.processFlow?.windowDays ?? 90)}
                            disabled={readOnly}
                            onChange={(e) =>
                              updateWidget(safeIdx, {
                                processFlow: {
                                  slaThresholdSeconds: activeWidget.processFlow?.slaThresholdSeconds ?? 3600,
                                  ...(activeWidget.processFlow ?? {}),
                                  windowDays: Math.max(1, Number(e.target.value) || 90),
                                },
                              })
                            }
                          />
                        </div>
                        <div>
                          <FieldLabel>{t("appBuilder.builderProcessFlowTopVariants")}</FieldLabel>
                          <Input
                            type="number"
                            min={1}
                            max={50}
                            className="w-full"
                            data-testid="inspector-process-flow-variants"
                            value={String(activeWidget.processFlow?.topVariantsLimit ?? 8)}
                            disabled={readOnly}
                            onChange={(e) =>
                              updateWidget(safeIdx, {
                                processFlow: {
                                  slaThresholdSeconds: activeWidget.processFlow?.slaThresholdSeconds ?? 3600,
                                  ...(activeWidget.processFlow ?? {}),
                                  topVariantsLimit: Math.max(1, Math.min(50, Number(e.target.value) || 8)),
                                },
                              })
                            }
                          />
                        </div>
                      </div>
                    </div>
                  );
                })()}

                {activeWidget.kind === "embedded_module" && (() => {
                  const otherApps = Object.values(ontology.workshopApps ?? {})
                    .filter((cand) => cand.apiName !== app.apiName)
                    .sort((a, b) => a.apiName.localeCompare(b.apiName));
                  const targetSpec = activeWidget.embeddedModule?.targetApp
                    ? ontology.workshopApps?.[activeWidget.embeddedModule.targetApp]
                    : undefined;
                  return (
                    <div className="flex flex-col gap-2" data-testid="inspector-embedded-module">
                      <div>
                        <FieldLabel required>{t("viewsDossiersWorkshop.builderEmbeddedTargetApp")}</FieldLabel>
                        <Select
                          className="w-full"
                          data-testid="inspector-embedded-target-app"
                          value={activeWidget.embeddedModule?.targetApp || ""}
                          disabled={readOnly}
                          onChange={(e) =>
                            updateWidget(safeIdx, {
                              embeddedModule: {
                                ...(activeWidget.embeddedModule ?? { targetApp: "" }),
                                targetApp: e.target.value,
                                pageId: undefined,
                              },
                            })
                          }
                        >
                          <option value="">--</option>
                          {otherApps.map((oa) => (
                            <option key={oa.apiName} value={oa.apiName}>
                              {oa.displayName || oa.apiName} ({oa.apiName})
                            </option>
                          ))}
                        </Select>
                      </div>
                      {(targetSpec?.pages?.length ?? 0) > 0 && (
                        <div>
                          <FieldLabel>{t("viewsDossiersWorkshop.builderEmbeddedPageId")}</FieldLabel>
                          <Select
                            className="w-full"
                            value={activeWidget.embeddedModule?.pageId || ""}
                            disabled={readOnly}
                            onChange={(e) =>
                              updateWidget(safeIdx, {
                                embeddedModule: {
                                  ...(activeWidget.embeddedModule ?? { targetApp: "" }),
                                  pageId: e.target.value || undefined,
                                },
                              })
                            }
                          >
                            <option value="">--</option>
                            {(targetSpec?.pages ?? []).map((pg) => (
                              <option key={pg.id} value={pg.id}>
                                {pg.title} ({pg.id})
                              </option>
                            ))}
                          </Select>
                        </div>
                      )}
                      <div>
                        <FieldLabel>{t("viewsDossiersWorkshop.builderEmbeddedInputs")}</FieldLabel>
                        <Textarea
                          rows={2}
                          disabled={readOnly}
                          value={formatBindingsText(activeWidget.embeddedModule?.inputBindings)}
                          onChange={(e) =>
                            updateWidget(safeIdx, {
                              embeddedModule: {
                                ...(activeWidget.embeddedModule ?? { targetApp: "" }),
                                inputBindings: parseBindingsText(e.target.value),
                              },
                            })
                          }
                          placeholder="childVar=parentVar"
                        />
                      </div>
                      <div>
                        <FieldLabel>{t("viewsDossiersWorkshop.builderEmbeddedOutputs")}</FieldLabel>
                        <Textarea
                          rows={2}
                          disabled={readOnly}
                          value={formatBindingsText(activeWidget.embeddedModule?.outputBindings)}
                          onChange={(e) =>
                            updateWidget(safeIdx, {
                              embeddedModule: {
                                ...(activeWidget.embeddedModule ?? { targetApp: "" }),
                                outputBindings: parseBindingsText(e.target.value),
                              },
                            })
                          }
                          placeholder="childVar=parentVar"
                        />
                      </div>
                    </div>
                  );
                })()}

                {activeWidget.kind === "scenario_matrix" && (
                  <div className="flex flex-col gap-2" data-testid="inspector-scenario-matrix">
                    <div>
                      <FieldLabel required>objectSetVariable</FieldLabel>
                      <Select
                        className="w-full"
                        value={activeWidget.scenarioMatrix?.objectSetVariable || ""}
                        disabled={readOnly}
                        onChange={(e) =>
                          updateWidget(safeIdx, {
                            scenarioMatrix: {
                              metrics: activeWidget.scenarioMatrix?.metrics ?? [{ id: "totalCount", label: "Count", op: "count", direction: "maximize", weight: 1 }],
                              ...(activeWidget.scenarioMatrix ?? {}),
                              objectSetVariable: e.target.value,
                            },
                          })
                        }
                      >
                        <option value="">--</option>
                        {(app.variables ?? [])
                          .filter((v) => v.kind === "objectSet")
                          .map((v) => (
                            <option key={v.name} value={v.name}>
                              {v.name} ({v.objectType || `@${v.interfaceType}`})
                            </option>
                          ))}
                      </Select>
                    </div>
                    <div className="grid grid-cols-2 gap-2">
                      <div>
                        <FieldLabel>maxScenarios (2..6)</FieldLabel>
                        <Input
                          type="number"
                          min={2}
                          max={6}
                          disabled={readOnly}
                          value={activeWidget.scenarioMatrix?.maxScenarios ?? 4}
                          onChange={(e) =>
                            updateWidget(safeIdx, {
                              scenarioMatrix: {
                                metrics: activeWidget.scenarioMatrix?.metrics ?? [{ id: "totalCount", label: "Count", op: "count", direction: "maximize", weight: 1 }],
                                ...(activeWidget.scenarioMatrix ?? {}),
                                maxScenarios: Math.max(2, Math.min(6, Number(e.target.value) || 4)),
                              },
                            })
                          }
                        />
                      </div>
                      <label className="flex items-center gap-2 text-[12px] pt-5 cursor-pointer">
                        <input
                          type="checkbox"
                          disabled={readOnly}
                          checked={Boolean(activeWidget.scenarioMatrix?.allowSubmitBest)}
                          onChange={(e) =>
                            updateWidget(safeIdx, {
                              scenarioMatrix: {
                                metrics: activeWidget.scenarioMatrix?.metrics ?? [{ id: "totalCount", label: "Count", op: "count", direction: "maximize", weight: 1 }],
                                ...(activeWidget.scenarioMatrix ?? {}),
                                allowSubmitBest: e.target.checked,
                              },
                            })
                          }
                        />
                        <span>allowSubmitBest</span>
                      </label>
                    </div>
                  </div>
                )}

                {activeWidget.kind === "custom" && (
                  <div className="flex flex-col gap-2" data-testid="inspector-custom-iframe">
                    <div>
                      <FieldLabel>customIframe.iframeUrl</FieldLabel>
                      <Input
                        value={activeWidget.customIframe?.iframeUrl || ""}
                        disabled={readOnly}
                        placeholder="https://plugins.internal.example/widget"
                        onChange={(e) =>
                          updateWidget(safeIdx, {
                            customIframe: e.target.value.trim()
                              ? {
                                  ...(activeWidget.customIframe ?? { iframeUrl: "" }),
                                  iframeUrl: e.target.value,
                                }
                              : undefined,
                          })
                        }
                      />
                    </div>
                    {activeWidget.customIframe && (
                      <>
                        <div className="grid grid-cols-2 gap-2">
                          <div>
                            <FieldLabel>height (px)</FieldLabel>
                            <Input
                              type="number"
                              min={120}
                              max={2400}
                              disabled={readOnly}
                              value={activeWidget.customIframe.height ?? 360}
                              onChange={(e) =>
                                updateWidget(safeIdx, {
                                  customIframe: {
                                    ...activeWidget.customIframe!,
                                    height: Number(e.target.value) || 360,
                                  },
                                })
                              }
                            />
                          </div>
                          <div>
                            <FieldLabel>allowedActions (CSV)</FieldLabel>
                            <Input
                              disabled={readOnly}
                              value={(activeWidget.customIframe.allowedActions ?? []).join(", ")}
                              onChange={(e) =>
                                updateWidget(safeIdx, {
                                  customIframe: {
                                    ...activeWidget.customIframe!,
                                    allowedActions: e.target.value.split(",").map((s) => s.trim()).filter(Boolean),
                                  },
                                })
                              }
                            />
                          </div>
                        </div>
                        <div className="grid grid-cols-2 gap-2">
                          <div>
                            <FieldLabel>inputVariables (CSV)</FieldLabel>
                            <Input
                              disabled={readOnly}
                              value={(activeWidget.customIframe.inputVariables ?? []).join(", ")}
                              onChange={(e) =>
                                updateWidget(safeIdx, {
                                  customIframe: {
                                    ...activeWidget.customIframe!,
                                    inputVariables: e.target.value.split(",").map((s) => s.trim()).filter(Boolean),
                                  },
                                })
                              }
                            />
                          </div>
                          <div>
                            <FieldLabel>writableVariables (CSV)</FieldLabel>
                            <Input
                              disabled={readOnly}
                              value={(activeWidget.customIframe.writableVariables ?? []).join(", ")}
                              onChange={(e) =>
                                updateWidget(safeIdx, {
                                  customIframe: {
                                    ...activeWidget.customIframe!,
                                    writableVariables: e.target.value.split(",").map((s) => s.trim()).filter(Boolean),
                                  },
                                })
                              }
                            />
                          </div>
                        </div>
                      </>
                    )}
                  </div>
                )}

                {activeWidget.kind === "pivot_table" && (
                  <div className="flex flex-col gap-2" data-testid="inspector-pivot-table">
                    <div className="grid grid-cols-2 gap-2">
                      <div>
                        <FieldLabel>{t("appBuilder.builderPivotRow")}</FieldLabel>
                        <Select
                          className="w-full"
                          data-testid="inspector-pivot-row"
                          value={activeWidget.pivot?.rowProperty || ""}
                          disabled={readOnly}
                          onChange={(e) =>
                            updateWidget(safeIdx, {
                              pivot: {
                                rowProperty: e.target.value,
                                columnProperty: activeWidget.pivot?.columnProperty || widgetOTProps[0] || "id",
                                metricOp: activeWidget.pivot?.metricOp || "count",
                                metricField: activeWidget.pivot?.metricField,
                                unit: activeWidget.pivot?.unit,
                              },
                            })
                          }
                        >
                          <option value="">--</option>
                          {widgetOTProps.map((p) => (
                            <option key={p} value={p}>
                              {p}
                            </option>
                          ))}
                        </Select>
                      </div>
                      <div>
                        <FieldLabel>{t("appBuilder.builderPivotCol")}</FieldLabel>
                        <Select
                          className="w-full"
                          data-testid="inspector-pivot-col"
                          value={activeWidget.pivot?.columnProperty || ""}
                          disabled={readOnly}
                          onChange={(e) =>
                            updateWidget(safeIdx, {
                              pivot: {
                                rowProperty: activeWidget.pivot?.rowProperty || widgetOTProps[0] || "id",
                                columnProperty: e.target.value,
                                metricOp: activeWidget.pivot?.metricOp || "count",
                                metricField: activeWidget.pivot?.metricField,
                                unit: activeWidget.pivot?.unit,
                              },
                            })
                          }
                        >
                          <option value="">--</option>
                          {widgetOTProps.map((p) => (
                            <option key={p} value={p}>
                              {p}
                            </option>
                          ))}
                        </Select>
                      </div>
                    </div>
                    <div className="grid grid-cols-3 gap-2">
                      <div>
                        <FieldLabel>{t("appBuilder.builderPivotOp")}</FieldLabel>
                        <Select
                          className="w-full"
                          data-testid="inspector-pivot-op"
                          value={activeWidget.pivot?.metricOp || "count"}
                          disabled={readOnly}
                          onChange={(e) =>
                            updateWidget(safeIdx, {
                              pivot: {
                                rowProperty: activeWidget.pivot?.rowProperty || widgetOTProps[0] || "id",
                                columnProperty: activeWidget.pivot?.columnProperty || widgetOTProps[0] || "id",
                                metricOp: e.target.value,
                                metricField: e.target.value === "count" ? undefined : activeWidget.pivot?.metricField,
                                unit: activeWidget.pivot?.unit,
                              },
                            })
                          }
                        >
                          {["count", "countDistinct", "sum", "avg", "min", "max", "p50", "p90", "p95", "p99"].map((op) => (
                            <option key={op} value={op}>
                              {op}
                            </option>
                          ))}
                        </Select>
                      </div>
                      <div>
                        <FieldLabel>{t("appBuilder.builderPivotField")}</FieldLabel>
                        <Select
                          className="w-full"
                          value={activeWidget.pivot?.metricField || ""}
                          disabled={readOnly || (activeWidget.pivot?.metricOp || "count") === "count"}
                          onChange={(e) =>
                            updateWidget(safeIdx, {
                              pivot: {
                                rowProperty: activeWidget.pivot?.rowProperty || widgetOTProps[0] || "id",
                                columnProperty: activeWidget.pivot?.columnProperty || widgetOTProps[0] || "id",
                                metricOp: activeWidget.pivot?.metricOp || "count",
                                metricField: e.target.value || undefined,
                                unit: activeWidget.pivot?.unit,
                              },
                            })
                          }
                        >
                          <option value="">--</option>
                          {widgetOTProps.map((p) => (
                            <option key={p} value={p}>
                              {p}
                            </option>
                          ))}
                        </Select>
                      </div>
                      <div>
                        <FieldLabel>{t("appBuilder.builderPivotUnit")}</FieldLabel>
                        <Input
                          className="w-full"
                          value={activeWidget.pivot?.unit || ""}
                          disabled={readOnly}
                          placeholder="USD / h"
                          onChange={(e) =>
                            updateWidget(safeIdx, {
                              pivot: {
                                rowProperty: activeWidget.pivot?.rowProperty || widgetOTProps[0] || "id",
                                columnProperty: activeWidget.pivot?.columnProperty || widgetOTProps[0] || "id",
                                metricOp: activeWidget.pivot?.metricOp || "count",
                                metricField: activeWidget.pivot?.metricField,
                                unit: e.target.value || undefined,
                              },
                            })
                          }
                        />
                      </div>
                    </div>
                  </div>
                )}

                {activeWidget.kind === "object_list" && (
                  <div className="flex flex-col gap-2" data-testid="inspector-object-list">
                    <div>
                      <FieldLabel>{t("appBuilder.builderObjectListCols")}</FieldLabel>
                      <Input
                        className="w-full"
                        data-testid="inspector-object-list-cols"
                        value={(activeWidget.columns ?? []).join(", ")}
                        disabled={readOnly}
                        placeholder={widgetOTProps.slice(0, 3).join(", ")}
                        onChange={(e) => updateWidget(safeIdx, { columns: parseCsvList(e.target.value) })}
                      />
                    </div>
                    <div>
                      <FieldLabel>{t("appBuilder.builderObjectListClickEvent")}</FieldLabel>
                      <Select
                        className="w-full"
                        data-testid="inspector-object-list-click-event"
                        value={activeWidget.events?.onRowClick?.[0]?.kind || ""}
                        disabled={readOnly}
                        onChange={(e) => {
                          const kind = e.target.value;
                          const nextEvents = { ...(activeWidget.events ?? {}) };
                          if (!kind) {
                            delete nextEvents.onRowClick;
                          } else {
                            nextEvents.onRowClick = [
                              {
                                kind,
                                targetVariable:
                                  kind === "setVariable"
                                    ? activeWidget.outputVariable ||
                                      variables.find((v) => v.kind === "selectedObject")?.name ||
                                      variables[0]?.name
                                    : undefined,
                                objectView: kind === "openDrawer" ? objectViews[0] : undefined,
                                actionType:
                                  kind === "openActionDrawer" || (kind === "openDrawer" && !objectViews[0])
                                    ? actionTypes[0]
                                    : undefined,
                                pageId: kind === "navigatePage" ? pages[0]?.id : undefined,
                              },
                            ];
                          }
                          updateWidget(safeIdx, {
                            events: Object.keys(nextEvents).length > 0 ? nextEvents : undefined,
                          });
                        }}
                      >
                        <option value="">--</option>
                        <option value="setVariable">setVariable</option>
                        <option value="openDrawer">openDrawer</option>
                        <option value="openActionDrawer">openActionDrawer</option>
                        <option value="navigatePage">navigatePage</option>
                      </Select>
                    </div>
                  </div>
                )}

                {activeWidget.kind === "aip_agent" && (
                  <div className="flex flex-col gap-2" data-testid="inspector-aip-agent">
                    <div>
                      <FieldLabel>{t("appBuilder.builderAgentType")}</FieldLabel>
                      {agentTypes.length > 0 ? (
                        <Select
                          className="w-full"
                          data-testid="inspector-agent-type"
                          value={activeWidget.agentType || ""}
                          disabled={readOnly}
                          onChange={(e) => updateWidget(safeIdx, { agentType: e.target.value || undefined })}
                        >
                          <option value="">--</option>
                          {agentTypes.map((ag) => (
                            <option key={ag} value={ag}>
                              {ag}
                            </option>
                          ))}
                        </Select>
                      ) : (
                        <Input
                          className="w-full"
                          data-testid="inspector-agent-type"
                          value={activeWidget.agentType || ""}
                          disabled={readOnly}
                          placeholder="mroCopilot"
                          onChange={(e) => updateWidget(safeIdx, { agentType: e.target.value || undefined })}
                        />
                      )}
                    </div>
                    <div>
                      <FieldLabel>{t("appBuilder.builderAgentContextVars")}</FieldLabel>
                      <div className="flex flex-wrap gap-1.5" data-testid="inspector-agent-context-vars">
                        {variables.map((v) => {
                          const selectedVars = activeWidget.contextVariables ?? [];
                          const checked = selectedVars.includes(v.name);
                          return (
                            <Button
                              key={v.name}
                              size="xs"
                              variant={checked ? "primary" : "default"}
                              disabled={readOnly}
                              onClick={() => {
                                const next = checked
                                  ? selectedVars.filter((x) => x !== v.name)
                                  : [...selectedVars, v.name];
                                updateWidget(safeIdx, { contextVariables: next.length > 0 ? next : undefined });
                              }}
                              data-testid={`inspector-agent-ctx-${v.name}`}
                            >
                              {v.name}
                            </Button>
                          );
                        })}
                      </div>
                    </div>
                  </div>
                )}

                {activeWidget.kind === "action_panel" && (
                  <div className="flex flex-col gap-2">
                    <div>
                      <FieldLabel>actionType</FieldLabel>
                      <Select
                        value={activeWidget.actionType || ""}
                        disabled={readOnly}
                        onChange={(e) => updateWidget(safeIdx, { actionType: e.target.value || undefined })}
                      >
                        <option value="">--</option>
                        {actionTypes.map((a) => (
                          <option key={a} value={a}>
                            {a}
                          </option>
                        ))}
                      </Select>
                    </div>
                    {actionSpec && (actionSpec.paramOrder ?? []).length > 0 && (
                      <div className="flex flex-col gap-1">
                        <FieldLabel>paramBindings</FieldLabel>
                        {(actionSpec.paramOrder ?? []).map((pn) => (
                          <div key={pn} className="grid grid-cols-2 gap-1.5 items-center">
                            <span className="text-[11px] font-mono" style={{ color: "var(--text-secondary)" }}>
                              {pn}
                            </span>
                            <Select
                              className="h-7 text-[11px]"
                              value={activeWidget.paramBindings?.[pn] || ""}
                              disabled={readOnly}
                              onChange={(e) => {
                                const nextB = { ...(activeWidget.paramBindings ?? {}) };
                                if (e.target.value) nextB[pn] = e.target.value;
                                else delete nextB[pn];
                                updateWidget(safeIdx, { paramBindings: Object.keys(nextB).length ? nextB : undefined });
                              }}
                            >
                              <option value="">({isEn ? "manual input" : "手工输入"})</option>
                              {variables.map((v) => (
                                <option key={v.name} value={v.name}>
                                  {v.name}
                                </option>
                              ))}
                            </Select>
                          </div>
                        ))}
                      </div>
                    )}
                  </div>
                )}
              </>
            ) : (
              <div className="text-[12px] py-6 text-center" style={{ color: "var(--text-muted)" }}>
                {isEn ? "Add or click a widget on the left canvas." : "请在左侧画布点击或添加组件。"}
              </div>
            )}
          </CardBody>
        </Card>
      </div>

      {/* Live Embedded WorkshopApp Preview */}
      {showLivePreview && widgets.length > 0 && (
        <Card>
          <CardHeader
            title={
              <div className="flex items-center gap-2 text-[12.5px]">
                <Eye size={13} />
                {isEn ? "Live WorkshopApp Preview (Real-time Ontology Data)" : "实时声明式工作台预览（联动真实本体查询服务）"}
                <Badge tone="green">{isEn ? "Synced with YAML" : "与分支 YAML 双向同步"}</Badge>
              </div>
            }
          />
          <CardBody className="p-3" style={{ background: "var(--bg-subtle)" }}>
            <WorkshopAppRenderer ontology={ontology} session={session} appSpec={app} />
          </CardBody>
        </Card>
      )}
    </div>
  );
}
