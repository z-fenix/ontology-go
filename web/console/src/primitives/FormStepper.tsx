import { AlertCircle, Check } from "lucide-react";

export type FormStepStatus = "completed" | "current" | "error" | "pending";

export interface FormStepItem {
  id: string;
  label: string;
  status: FormStepStatus;
}

export interface FormStepperProps {
  steps: FormStepItem[];
  onSelectStep: (stepId: string) => void;
  "data-testid"?: string;
}

export function FormStepper({ steps, onSelectStep, "data-testid": testId }: FormStepperProps) {
  return (
    <nav
      aria-label="Form steps"
      data-testid={testId}
      className="h-10 px-2 border-b flex items-center gap-3 overflow-x-auto shrink-0"
      style={{ borderColor: "var(--er-line)", background: "var(--er-subtle)" }}
    >
      {steps.map((step, idx) => {
        const badgeBg =
          step.status === "error"
            ? "var(--er-danger)"
            : step.status === "current" || step.status === "completed"
              ? "var(--er-accent)"
              : "var(--er-inset)";
        const badgeColor =
          step.status === "pending" ? "var(--er-text-2)" : "var(--er-on-accent)";

        return (
          <button
            key={step.id}
            type="button"
            onClick={() => onSelectStep(step.id)}
            aria-current={step.status === "current" ? "step" : undefined}
            data-testid={`form-step-${step.id}`}
            className="h-8 px-2 rounded-[4px] border-0 bg-transparent inline-flex items-center gap-2 text-[12px] cursor-pointer whitespace-nowrap"
            style={{
              color:
                step.status === "error"
                  ? "var(--er-danger)"
                  : step.status === "current"
                    ? "var(--er-text)"
                    : "var(--er-text-2)",
              fontWeight: step.status === "current" ? 600 : 400,
            }}
          >
            <span
              className="h-5 w-5 rounded-full inline-flex items-center justify-center text-[11px] er-mono shrink-0"
              style={{ background: badgeBg, color: badgeColor }}
            >
              {step.status === "completed" ? (
                <Check size={12} strokeWidth={3} />
              ) : step.status === "error" ? (
                <AlertCircle size={12} />
              ) : (
                idx + 1
              )}
            </span>
            <span>{step.label}</span>
          </button>
        );
      })}
    </nav>
  );
}
