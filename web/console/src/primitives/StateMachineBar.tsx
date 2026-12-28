import { useRef } from "react";
import { ArrowRight, Flag, Lock } from "lucide-react";

export interface StateTransitionOption {
  actionType: string;
  label: string;
  targetState: string;
  allowed: boolean;
  disabledReason?: string;
}

export interface StateMachineBarProps {
  currentState: string;
  currentStateLabel?: string;
  isTerminal?: boolean;
  transitions: StateTransitionOption[];
  onTriggerTransition?: (option: StateTransitionOption) => void;
  className?: string;
  "data-testid"?: string;
}

export function StateMachineBar({
  currentState,
  currentStateLabel,
  isTerminal = false,
  transitions,
  onTriggerTransition,
  className = "",
  "data-testid": testId,
}: StateMachineBarProps) {
  const btnRefs = useRef<Array<HTMLButtonElement | null>>([]);

  const handleKeyDown = (index: number, e: React.KeyboardEvent<HTMLButtonElement>) => {
    if (e.key === "ArrowRight" && index < transitions.length - 1) {
      e.preventDefault();
      btnRefs.current[index + 1]?.focus();
    } else if (e.key === "ArrowLeft" && index > 0) {
      e.preventDefault();
      btnRefs.current[index - 1]?.focus();
    }
  };

  return (
    <div
      data-testid={testId}
      className={`min-h-8 px-3 py-1.5 rounded-[4px] border flex flex-wrap items-center gap-2 text-[12px] ${className}`}
      style={{ borderColor: "var(--er-line)", background: "var(--er-subtle)" }}
    >
      <span
        data-testid="state-machine-current"
        className="h-6 px-2.5 rounded-[4px] inline-flex items-center gap-1.5 font-semibold"
        style={{
          background: isTerminal ? "var(--er-text-2)" : "var(--er-accent)",
          color: "var(--er-on-accent)",
        }}
      >
        {isTerminal && <Flag size={11} aria-hidden="true" />}
        <span>{currentStateLabel || currentState}</span>
      </span>

      {isTerminal ? (
        <span style={{ color: "var(--er-text-2)" }}>已到终态</span>
      ) : transitions.length === 0 ? (
        <span style={{ color: "var(--er-text-3)" }}>无可用后续状态变更</span>
      ) : (
        <>
          <ArrowRight size={13} style={{ color: "var(--er-text-3)" }} aria-hidden="true" />
          <div className="flex flex-wrap items-center gap-1.5">
            {transitions.map((opt, idx) => (
              <button
                key={`${opt.actionType}:${opt.targetState}`}
                ref={(el) => {
                  btnRefs.current[idx] = el;
                }}
                type="button"
                disabled={!opt.allowed}
                title={opt.disabledReason}
                onKeyDown={(e) => handleKeyDown(idx, e)}
                onClick={() => opt.allowed && onTriggerTransition?.(opt)}
                data-testid={`state-transition-${opt.actionType}`}
                className="h-7 px-2.5 rounded-[4px] border inline-flex items-center gap-1.5 cursor-pointer disabled:cursor-not-allowed"
                style={{
                  background: opt.allowed ? "var(--er-canvas)" : "var(--er-inset)",
                  borderColor: opt.allowed ? "var(--er-control)" : "var(--er-line)",
                  color: opt.allowed ? "var(--er-text)" : "var(--er-text-3)",
                }}
              >
                {!opt.allowed && <Lock size={11} aria-hidden="true" />}
                <span>{opt.label}</span>
                <span className="text-[11px]" style={{ color: "var(--er-text-3)" }}>
                  → {opt.targetState}
                </span>
              </button>
            ))}
          </div>
        </>
      )}
    </div>
  );
}
