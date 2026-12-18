import {
  ArrowDown,
  ArrowUp,
  Eye,
  LayoutGrid,
  Lock,
  Plus,
  Sliders,
  Trash2,
} from "lucide-react";
import { useMemo, useState } from "react";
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
} from "../design-system";
import { getCurrentLocale } from "../i18n";
import type {
  CompiledOntology,
  WorkshopAppSpec,
  WorkshopVariableSpec,
  WorkshopWidgetSpec,
} from "../types";
import { parseWorkshopAppYaml, serializeWorkshopAppYaml } from "../utils/workshopYaml";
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
  { value: "object_table", zh: "对象明细表 (object_table)", en: "Object Table (object_table)" },
  { value: "kanban_board", zh: "拖拽状态看板 (kanban_board)", en: "Kanban Board (kanban_board)" },
  { value: "gantt_timeline", zh: "甘特排程图 (gantt_timeline)", en: "Gantt Timeline (gantt_timeline)" },
  { value: "editable_grid", zh: "批量可编辑表 (editable_grid)", en: "Editable Grid (editable_grid)" },
  { value: "document_preview", zh: "媒体文档预览 (document_preview)", en: "Document Preview (document_preview)" },
  { value: "object_view", zh: "360° 对象视图 (object_view)", en: "Object 360° View (object_view)" },
  { value: "timeseries_chart", zh: "联邦时序曲线 (timeseries_chart)", en: "TimeSeries Chart (timeseries_chart)" },
  { value: "action_panel", zh: "受控动作面板 (action_panel)", en: "Action Panel (action_panel)" },
  { value: "scenario_bar", zh: "沙箱切换条 (scenario_bar)", en: "Scenario Bar (scenario_bar)" },
  { value: "map", zh: "空间态势地图 (map)", en: "Geo Map (map)" },
];

export function VisualWorkshopBuilder({
  yamlText,
  readOnly,
  ontology,
  session,
  onChangeYaml,
}: VisualWorkshopBuilderProps) {
  const locale = getCurrentLocale();
  const isEn = locale === "en-US";

  const parsed = useMemo(() => parseWorkshopAppYaml(yamlText), [yamlText]);
  const [selectedWidgetIdx, setSelectedWidgetIdx] = useState<number>(0);
  const [showLivePreview, setShowLivePreview] = useState<boolean>(true);

  const objectTypes = useMemo(
    () =>
      Object.values(ontology.objectTypes ?? {})
        .filter((o) => !o.virtual)
        .sort((a, b) => a.apiName.localeCompare(b.apiName)),
    [ontology.objectTypes],
  );
  const actionTypes = useMemo(
    () => Object.keys(ontology.actionTypes ?? {}).sort(),
    [ontology.actionTypes],
  );
  const objectViews = useMemo(
    () => Object.keys(ontology.objectViews ?? {}).sort(),
    [ontology.objectViews],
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

  const { app, asList } = parsed;
  const widgets = app.widgets ?? [];
  const variables = app.variables ?? [];
  const safeIdx = Math.min(selectedWidgetIdx, Math.max(0, widgets.length - 1));
  const activeWidget = widgets[safeIdx] ?? null;

  const commitApp = (nextApp: WorkshopAppSpec) => {
    if (readOnly) return;
    onChangeYaml(serializeWorkshopAppYaml(nextApp, asList));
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
        kind === "filter_bar" || kind === "scenario_bar" || kind === "kanban_board" || kind === "gantt_timeline"
          ? 12
          : 6,
      inputVariable:
        kind === "object_view" || kind === "timeseries_chart" || kind === "document_preview"
          ? firstSelVar || firstSetVar
          : firstSetVar,
      outputVariable:
        kind === "object_table" || kind === "kanban_board" || kind === "gantt_timeline" || kind === "editable_grid"
          ? firstSelVar
          : kind === "filter_bar"
            ? firstSetVar
            : undefined,
      columns: kind === "object_table" || kind === "editable_grid" || kind === "kanban_board" ? cols : undefined,
      editableColumns: kind === "editable_grid" ? (groupProp ? [groupProp] : cols.slice(1, 2)) : undefined,
      groupByProperty: kind === "kanban_board" ? groupProp : undefined,
      startProperty: kind === "gantt_timeline" ? timeProps[0] || cols[0] : undefined,
      endProperty: kind === "gantt_timeline" ? timeProps[1] || timeProps[0] || cols[0] : undefined,
      filterFields: kind === "filter_bar" ? cols.slice(0, 3) : undefined,
      metric: kind === "metric_card" ? { op: "count", tone: "blue" } : undefined,
      actionType:
        kind === "action_panel" || kind === "kanban_board" || kind === "editable_grid" ? actionTypes[0] : undefined,
    };
    const nextWidgets = [...widgets, w];
    commitApp({ ...app, widgets: nextWidgets });
    setSelectedWidgetIdx(nextWidgets.length - 1);
  };

  const updateWidget = (i: number, patch: Partial<WorkshopWidgetSpec>) => {
    const next = widgets.map((w, idx) => (idx === i ? { ...w, ...patch } : w));
    commitApp({ ...app, widgets: next });
  };

  const moveWidget = (i: number, delta: -1 | 1) => {
    const target = i + delta;
    if (target < 0 || target >= widgets.length) return;
    const next = [...widgets];
    const tmp = next[i];
    next[i] = next[target];
    next[target] = tmp;
    commitApp({ ...app, widgets: next });
    setSelectedWidgetIdx(target);
  };

  const removeWidget = (i: number) => {
    const next = widgets.filter((_, idx) => idx !== i);
    commitApp({ ...app, widgets: next });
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
                  value={v.objectType || ""}
                  disabled={readOnly}
                  onChange={(e) => updateVariable(i, { objectType: e.target.value || undefined })}
                >
                  <option value="">--</option>
                  {objectTypes.map((ot) => (
                    <option key={ot.apiName} value={ot.apiName}>
                      {ot.apiName}
                    </option>
                  ))}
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
                      "object_table",
                      "kanban_board",
                      "gantt_timeline",
                      "editable_grid",
                      "document_preview",
                      "action_panel",
                    ] as const
                  ).map((k) => (
                    <Button key={k} size="xs" icon={<Plus size={11} />} onClick={() => addWidget(k)}>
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

                {activeWidget.kind === "gantt_timeline" && (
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
