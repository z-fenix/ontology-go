import { useState } from "react";
import { ModernButton } from "./Button";
import { countTrimmedRunes } from "./FormFields";

export type ApprovalActionMode = "approve" | "self-confirm" | "disabled" | "resolved";

export interface ApprovalActionBarProps {
  mode: ApprovalActionMode;
  busy?: boolean;
  /** Explanations rendered explicitly alongside disabled buttons (never tooltip-only). */
  disabledReasons?: string[];
  /** Message replacing buttons when request is expired, conflicted, invalidated, or already decided. */
  resolvedMessage?: string;
  /** Whether the requester may withdraw this approval type. */
  canWithdraw?: boolean;
  /** When the requester views a non-withdrawable pending request. */
  nonWithdrawableHint?: string;
  approveLabel?: string;
  rejectLabel?: string;
  withdrawLabel?: string;
  commentPlaceholder?: string;
  emptyRejectError?: string;
  tooLongError?: string;
  onApprove?: (comment: string) => void;
  onReject?: (comment: string) => void;
  onWithdraw?: () => void;
  /** Optional extra action (e.g. "执行" / "继续执行" when approved and waiting for requester). */
  extraAction?: React.ReactNode;
  className?: string;
  "data-testid"?: string;
}

export function ApprovalActionBar({
  mode,
  busy = false,
  disabledReasons = [],
  resolvedMessage,
  canWithdraw = false,
  nonWithdrawableHint,
  approveLabel,
  rejectLabel = "驳回",
  withdrawLabel = "撤回",
  commentPlaceholder = "填写审批意见（驳回他人申请必填，最多 500 字）",
  emptyRejectError = "驳回他人申请前请填写驳回原因。",
  tooLongError = "审批意见不能超过 500 字。",
  onApprove,
  onReject,
  onWithdraw,
  extraAction,
  className = "",
  "data-testid": testId,
}: ApprovalActionBarProps) {
  const [comment, setComment] = useState("");
  const [validationError, setValidationError] = useState("");

  const trimmed = comment.trim();
  const runeCount = countTrimmedRunes(comment);
  const effectiveApproveLabel =
    approveLabel ?? (mode === "self-confirm" ? "确认并写入主干" : "批准");

  const submitApprove = () => {
    if (runeCount > 500) {
      setValidationError(tooLongError);
      return;
    }
    setValidationError("");
    onApprove?.(trimmed);
  };

  const submitReject = () => {
    if (mode === "approve" && runeCount === 0) {
      setValidationError(emptyRejectError);
      return;
    }
    if (runeCount > 500) {
      setValidationError(tooLongError);
      return;
    }
    setValidationError("");
    onReject?.(trimmed);
  };

  if (mode === "resolved") {
    return (
      <div
        data-testid={testId}
        className={`min-h-16 px-5 py-3 border-t flex items-center justify-between gap-3 shrink-0 ${className}`}
        style={{ background: "var(--er-subtle)", borderColor: "var(--er-line)" }}
      >
        <span className="text-[13px] font-medium" style={{ color: "var(--er-text-2)" }}>
          {resolvedMessage || "该审批单已结束。"}
        </span>
        {extraAction}
      </div>
    );
  }

  if (mode === "disabled") {
    return (
      <div
        data-testid={testId}
        className={`min-h-16 px-5 py-3 border-t flex items-center justify-between gap-3 flex-wrap shrink-0 ${className}`}
        style={{ background: "var(--er-subtle)", borderColor: "var(--er-line)" }}
      >
        <div className="flex flex-col gap-0.5 min-w-0 flex-1">
          {disabledReasons.length > 0 && (
            <div className="text-[13px] font-medium" style={{ color: "var(--er-text)" }} data-testid="approval-disabled-reasons">
              {disabledReasons.join("；")}
            </div>
          )}
          {nonWithdrawableHint && !canWithdraw && (
            <div className="text-[12px]" style={{ color: "var(--er-text-2)" }}>
              {nonWithdrawableHint}
            </div>
          )}
        </div>
        <div className="flex items-center gap-2 shrink-0">
          {extraAction}
          {canWithdraw && onWithdraw && (
            <ModernButton variant="secondary" loading={busy} onPress={onWithdraw} data-testid="approval-withdraw-btn">
              {withdrawLabel}
            </ModernButton>
          )}
          <ModernButton variant="primary" isDisabled data-testid="approval-approve-btn">
            {effectiveApproveLabel}
          </ModernButton>
        </div>
      </div>
    );
  }

  return (
    <div
      data-testid={testId}
      className={`min-h-16 px-5 py-2.5 border-t flex flex-col gap-1.5 shrink-0 ${className}`}
      style={{ background: "var(--er-subtle)", borderColor: "var(--er-line)" }}
    >
      <div className="flex items-center gap-2.5">
        <div className="flex-1 min-w-0 relative flex items-center">
          <input
            type="text"
            value={comment}
            disabled={busy}
            onChange={(e) => {
              setComment(e.target.value);
              if (validationError) setValidationError("");
            }}
            placeholder={commentPlaceholder}
            aria-label={commentPlaceholder}
            data-testid="approval-comment-input"
            className="h-8 w-full rounded-[4px] border pl-2.5 pr-14 text-[13px] outline-none"
            style={{
              background: "var(--er-canvas)",
              borderColor: validationError || runeCount > 500 ? "var(--er-danger)" : "var(--er-control)",
              color: "var(--er-text)",
            }}
          />
          <span
            className="absolute right-2.5 text-[11px] er-mono pointer-events-none"
            style={{ color: runeCount > 500 ? "var(--er-danger)" : "var(--er-text-3)" }}
            data-testid="approval-comment-counter"
          >
            {runeCount}/500
          </span>
        </div>
        {extraAction}
        {canWithdraw && onWithdraw && (
          <ModernButton variant="ghost" loading={busy} onPress={onWithdraw} data-testid="approval-withdraw-btn">
            {withdrawLabel}
          </ModernButton>
        )}
        <ModernButton variant="secondary" loading={busy} onPress={submitReject} data-testid="approval-reject-btn">
          {rejectLabel}
        </ModernButton>
        <ModernButton variant="primary" loading={busy} onPress={submitApprove} data-testid="approval-approve-btn">
          {effectiveApproveLabel}
        </ModernButton>
      </div>
      {validationError && (
        <div role="alert" className="text-[12px]" style={{ color: "var(--er-danger)" }} data-testid="approval-validation-error">
          {validationError}
        </div>
      )}
    </div>
  );
}
