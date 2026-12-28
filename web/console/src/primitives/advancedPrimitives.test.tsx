import { cleanup, fireEvent, render, screen } from "@testing-library/react";
import { afterEach, describe, expect, it, vi } from "vitest";
import { ConsoleEditionProvider, FieldLabel, Modal } from "../design-system";
import {
  ChartFrame,
  ChecklistPanel,
  DiffViewer,
  EntityMergeComparison,
  FormStepper,
  LayeredLineage,
  MapLegend,
  StateMachineBar,
  StepRail,
  TemporalHistoryBanner,
  ThreeWayMergeRow,
  TraceWaterfall,
  TreeRow,
  normalizeChartSeries,
} from "./index";

afterEach(() => cleanup());

describe("Advanced Environment-Rail primitives", () => {
  it("renders StepRail and DiffViewer with split/unified switch and breaking markers", () => {
    const onSelect = vi.fn();
    render(
      <div>
        <StepRail
          items={[
            { id: "s1", label: "拉取数据", status: "ok", durationText: "1.2s" },
            { id: "s2", label: "写入对象", status: "danger", detail: "2 行被隔离" },
          ]}
          onSelect={onSelect}
        />
        <DiffViewer
          title="v3 → v4"
          lines={[
            { id: "l1", kind: "added", after: "priority: integer" },
            { id: "l2", kind: "breaking", before: "status: string", after: "status: enum", breakingReason: "类型缩小" },
          ]}
        />
      </div>,
    );

    fireEvent.click(screen.getByText("拉取数据"));
    expect(onSelect).toHaveBeenCalledTimes(1);
    expect(screen.getByText(/类型缩小/)).toBeTruthy();
    fireEvent.click(screen.getByText("合并"));
    expect(screen.getByText(/status: string → status: enum/)).toBeTruthy();
  });

  it("collapses >4 ChartFrame series into 其他 and toggles accessible data table", () => {
    const normalized = normalizeChartSeries(
      ["A", "B", "C", "D", "E", "F"],
      [{ label: "Q1", values: { A: 10, B: 20, C: 30, D: 40, E: 5, F: 7 } }],
    );
    expect(normalized.series).toEqual(["A", "B", "C", "D", "其他"]);
    expect(normalized.rows[0].values["其他"]).toBe(12);

    render(
      <ChartFrame
        data-testid="cf"
        title="订单趋势"
        seriesNames={["A", "B", "C", "D", "E"]}
        rows={[{ label: "1月", values: { A: 100, B: 80, C: 50, D: 20, E: 15 } }]}
      />,
    );
    fireEvent.click(screen.getByTestId("cf-toggle-table"));
    expect(screen.getByTestId("cf-data-table")).toBeTruthy();
    expect(screen.getByText("100")).toBeTruthy();
  });

  it("supports TreeRow keyboard expand, TemporalHistoryBanner return, and EntityMergeComparison side picking", () => {
    const onExpand = vi.fn();
    const onReturn = vi.fn();
    const onPick = vi.fn();
    render(
      <div>
        <TreeRow
          id="f1"
          depth={0}
          hasChildren
          expanded={false}
          onToggleExpand={onExpand}
          label="供应链项目"
          data-testid="tree-f1"
        />
        <TemporalHistoryBanner timestampIso="2026-12-20T08:00:00Z" onReturnToCurrent={onReturn} />
        <EntityMergeComparison
          keptLabel="MAT-2170"
          duplicateLabel="MAT-2170A"
          fields={[
            { key: "vendor", label: "供应商", keptValue: "Alpha", duplicateValue: "Beta" },
            { key: "cost", label: "成本", keptValue: "100", duplicateValue: "200", masked: true },
          ]}
          selection={{ vendor: "kept" }}
          onSelectSide={onPick}
        />
      </div>,
    );

    fireEvent.keyDown(screen.getByTestId("tree-f1"), { key: "ArrowRight" });
    expect(onExpand).toHaveBeenCalledTimes(1);

    fireEvent.click(screen.getByTestId("temporal-return-current-btn"));
    expect(onReturn).toHaveBeenCalledTimes(1);

    fireEvent.click(screen.getByTestId("merge-pick-dup-vendor"));
    expect(onPick).toHaveBeenCalledWith("vendor", "duplicate");
  });

  it("renders FormStepper, ChecklistPanel, StateMachineBar, LayeredLineage, TraceWaterfall, ThreeWayMergeRow, and MapLegend", () => {
    const onStep = vi.fn();
    const onTransition = vi.fn();
    const onChoose = vi.fn();
    const onToggleLayer = vi.fn();

    render(
      <div>
        <FormStepper
          steps={[
            { id: "basic", label: "基础参数", status: "completed" },
            { id: "confirm", label: "确认提交", status: "current" },
          ]}
          onSelectStep={onStep}
        />
        <ChecklistPanel
          title="合并前检查"
          items={[
            { id: "compile", label: "编译校验", status: "pass" },
            { id: "review", label: "评审批准", status: "fail", detail: "还差 1 位评审人" },
          ]}
        />
        <StateMachineBar
          currentState="OPEN"
          currentStateLabel="待处置"
          transitions={[
            { actionType: "ack", label: "确认预警", targetState: "已确认", allowed: true },
            { actionType: "close", label: "关闭", targetState: "已闭环", allowed: false, disabledReason: "无权限" },
          ]}
          onTriggerTransition={onTransition}
        />
        <LayeredLineage
          nodes={[
            { id: "n1", layer: "object", label: "SupplyOrder", fieldLabel: "riskScore" },
            { id: "n2", layer: "consumer", label: "SecretBoard", unauthorized: true },
          ]}
        />
        <TraceWaterfall
          spans={[
            { id: "sp1", label: "LLM 推理", kind: "LLM", status: "ok", offsetMs: 0, durationMs: 420 },
            { id: "sp2", label: "安全护栏", kind: "GUARDRAIL", status: "blocked", offsetMs: 420, durationMs: 12 },
          ]}
        />
        <ThreeWayMergeRow
          data-testid="tw"
          fieldLabel="数量"
          baseValue="100"
          mainValue="120"
          sandboxValue="150"
          choice={null}
          onChoose={onChoose}
        />
        <MapLegend
          layers={[{ id: "wh", label: "分拨仓库", color: "#0F766E", visible: true, count: 9 }]}
          onToggleLayer={onToggleLayer}
        />
      </div>,
    );

    fireEvent.click(screen.getByTestId("form-step-basic"));
    expect(onStep).toHaveBeenCalledWith("basic");
    expect(screen.getByText("不通过")).toBeTruthy();

    fireEvent.click(screen.getByTestId("state-transition-ack"));
    expect(onTransition).toHaveBeenCalledTimes(1);
    expect(screen.getByText("无权查看")).toBeTruthy();
    expect(screen.getByText("420 ms")).toBeTruthy();

    fireEvent.click(screen.getByTestId("tw-sandbox"));
    expect(onChoose).toHaveBeenCalledWith("sandbox");

    fireEvent.click(screen.getByTestId("map-legend-layer-wh"));
    expect(onToggleLayer).toHaveBeenCalledWith("wh");
  });

  it("renders React Aria dialog semantics and explicit required labels in modern edition", () => {
    render(
      <ConsoleEditionProvider edition="modern">
        <FieldLabel required>目标编号</FieldLabel>
        <Modal open onClose={() => {}} title="确认操作">
          <div>modal content</div>
        </Modal>
      </ConsoleEditionProvider>,
    );
    expect(screen.getByRole("dialog")).toBeTruthy();
    expect(screen.getByText("modal content")).toBeTruthy();
  });
});
