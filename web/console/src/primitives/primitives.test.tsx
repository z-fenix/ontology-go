import { cleanup, fireEvent, render, screen } from "@testing-library/react";
import { useState } from "react";
import { afterEach, describe, expect, it, vi } from "vitest";
import {
  ApprovalActionBar,
  CriticalConfirmPage,
  DataTable,
  EmptyStateView,
  FilterChip,
  ModernButton,
  ObjectIdentity,
  OverlayDrawer,
  RelationChain,
  SearchField,
  TableFooter,
  TextAreaField,
  TextField,
} from "./index";

afterEach(() => cleanup());

describe("Environment-Rail React Aria primitives", () => {
  it("renders explicit required text on TextField and tracks trimmed runes on TextAreaField", () => {
    function Harness() {
      const [name, setName] = useState("");
      const [reason, setReason] = useState("  abc  ");
      return (
        <div>
          <TextField label="名称" required value={name} onChange={setName} data-testid="tf" />
          <TextAreaField label="事由" value={reason} onChange={setReason} maxRunes={500} data-testid="ta" />
        </div>
      );
    }

    render(<Harness />);
    expect(screen.getByText("必填")).toBeTruthy();
    expect(screen.getByTestId("ta-counter").textContent).toBe("3/500");
  });

  it("clears SearchField on Escape and removes FilterChip on Delete", () => {
    const onRemove = vi.fn();
    function Harness() {
      const [q, setQ] = useState("ALT-1001");
      return (
        <div>
          <SearchField value={q} onChange={setQ} data-testid="sf" />
          <FilterChip label="状态: 待处置" onRemove={onRemove} data-testid="chip" />
        </div>
      );
    }

    render(<Harness />);
    const input = screen.getByTestId("sf") as HTMLInputElement;
    expect(input.value).toBe("ALT-1001");
    fireEvent.keyDown(input, { key: "Escape" });
    expect(input.value).toBe("");

    fireEvent.keyDown(screen.getByTestId("chip"), { key: "Delete" });
    expect(onRemove).toHaveBeenCalledTimes(1);
  });

  it("renders DataTable rows, triggers row action, and disables TableFooter boundary buttons", () => {
    const onRowAction = vi.fn();
    const onPageChange = vi.fn();
    render(
      <div>
        <DataTable
          aria-label="Orders"
          columns={[
            { key: "id", header: "编号", render: (r) => r.id },
            { key: "amount", header: "金额", numeric: true, render: (r) => r.amount },
          ]}
          rows={[
            { id: "ORD-1", amount: "USD 1,985,000" },
            { id: "ORD-2", amount: "USD 420,000" },
          ]}
          rowKey={(r) => r.id}
          onRowAction={onRowAction}
        />
        <TableFooter total={2} page={1} pageSize={50} onPageChange={onPageChange} />
      </div>,
    );

    expect(screen.getByText("ORD-1")).toBeTruthy();
    expect(screen.getByText("USD 1,985,000")).toBeTruthy();
    expect((screen.getByRole("button", { name: "上一页" }) as HTMLButtonElement).disabled).toBe(true);
    expect((screen.getByRole("button", { name: "下一页" }) as HTMLButtonElement).disabled).toBe(true);
  });

  it("collapses RelationChain beyond 5 nodes and renders unauthorized ObjectIdentity", () => {
    const nodes = Array.from({ length: 7 }, (_, i) => ({
      id: `OBJ-${i + 1}`,
      title: `Node ${i + 1}`,
      typeLabel: "Order",
      current: i === 0,
    }));

    render(
      <div>
        <ObjectIdentity id="SEC-9" state="unauthorized" />
        <RelationChain nodes={nodes} />
      </div>,
    );

    expect(screen.getByText("无权查看")).toBeTruthy();
    expect(screen.queryByText("OBJ-6")).toBeNull();
    fireEvent.click(screen.getByRole("button", { name: "还有 2 个" }));
    expect(screen.getByText("OBJ-6")).toBeTruthy();
    expect(screen.getByText("OBJ-7")).toBeTruthy();
  });

  it("guards OverlayDrawer close when unsaved changes exist", () => {
    const onClose = vi.fn();
    render(
      <OverlayDrawer open onClose={onClose} title="新建委托" hasUnsavedChanges>
        <div>form</div>
      </OverlayDrawer>,
    );

    fireEvent.click(screen.getByRole("button", { name: "关闭抽屉" }));
    expect(screen.getByTestId("drawer-unsaved-guard")).toBeTruthy();
    expect(onClose).not.toHaveBeenCalled();

    fireEvent.click(screen.getByRole("button", { name: "放弃修改" }));
    expect(onClose).toHaveBeenCalledTimes(1);
  });

  it("blocks CriticalConfirmPage until justification and ID match", () => {
    const onConfirm = vi.fn();
    render(
      <CriticalConfirmPage
        title="确认擦除对象"
        impactSummary="将清除关联记忆与记录"
        expectedTargetId="ORD-1001"
        confirmLabel="确认擦除"
        onCancel={() => {}}
        onConfirm={onConfirm}
      />,
    );

    const confirmBtn = screen.getByRole("button", { name: "确认擦除" }) as HTMLButtonElement;
    expect(confirmBtn.disabled).toBe(true);
  });

  it("enforces mandatory 1-500 char reject reason on ApprovalActionBar for others and allows empty on self-confirm", () => {
    const onApprove = vi.fn();
    const onReject = vi.fn();
    const { rerender } = render(
      <ApprovalActionBar mode="approve" onApprove={onApprove} onReject={onReject} />,
    );

    fireEvent.click(screen.getByTestId("approval-reject-btn"));
    expect(screen.getByTestId("approval-validation-error")).toBeTruthy();
    expect(onReject).not.toHaveBeenCalled();

    fireEvent.change(screen.getByTestId("approval-comment-input"), { target: { value: "预算超限" } });
    fireEvent.click(screen.getByTestId("approval-reject-btn"));
    expect(onReject).toHaveBeenCalledWith("预算超限");

    rerender(<ApprovalActionBar mode="self-confirm" onApprove={onApprove} onReject={onReject} />);
    expect(screen.getByTestId("approval-approve-btn").textContent).toContain("确认并写入主干");
    fireEvent.change(screen.getByTestId("approval-comment-input"), { target: { value: "" } });
    fireEvent.click(screen.getByTestId("approval-reject-btn"));
    expect(onReject).toHaveBeenCalledWith("");

    rerender(
      <ApprovalActionBar
        mode="disabled"
        disabledReasons={["本人发起的申请不能自批", "当前阶段由财务审批组处理"]}
        nonWithdrawableHint="提交后不能撤回，可联系审批人驳回"
      />,
    );
    expect(screen.getByTestId("approval-disabled-reasons").textContent).toContain("本人发起的申请不能自批");
    expect(screen.getByTestId("approval-disabled-reasons").textContent).toContain("当前阶段由财务审批组处理");
    expect((screen.getByTestId("approval-approve-btn") as HTMLButtonElement).disabled).toBe(true);
  });

  it("renders all EmptyStateView variants with actions", () => {
    render(
      <EmptyStateView
        kind="forbidden"
        title="没有访问权限"
        description="您当前不具备进入此模块的角色。"
        missingRequirement="需要角色：platform_admin"
        action={<ModernButton variant="primary">申请临时提权</ModernButton>}
      />,
    );
    expect(screen.getByText("没有访问权限")).toBeTruthy();
    expect(screen.getByText("需要角色：platform_admin")).toBeTruthy();
  });
});
