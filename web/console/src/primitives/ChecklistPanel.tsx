import { AlertCircle, AlertTriangle, CheckCircle2 } from "lucide-react";
import { useTranslation } from "react-i18next";

export type ChecklistStatus = "pass" | "confirm" | "fail";

export interface ChecklistItem {
  id: string;
  label: string;
  status: ChecklistStatus;
  detail?: string;
}

export interface ChecklistPanelProps {
  title?: string;
  items: ChecklistItem[];
  className?: string;
  "data-testid"?: string;
}

export function ChecklistPanel({ title, items, className = "", "data-testid": testId }: ChecklistPanelProps) {
  const { i18n } = useTranslation();
  const hasCjkLabels = /[\u4e00-\u9fff]/.test(`${title ?? ""}${items.map((it) => it.label).join("")}`);
  const isEn = Boolean(i18n?.language?.toLowerCase().startsWith("en")) && !hasCjkLabels;
  return (
    <section
      data-testid={testId}
      className={`rounded-[4px] border overflow-hidden ${className}`}
      style={{ borderColor: "var(--er-line)", background: "var(--er-canvas)" }}
    >
      {title && (
        <div
          className="px-3.5 h-9 border-b flex items-center text-[13px] font-semibold"
          style={{ borderColor: "var(--er-line)", background: "var(--er-subtle)" }}
        >
          {title}
        </div>
      )}
      <ul className="m-0 p-0 list-none divide-y" style={{ borderColor: "var(--er-line)" }}>
        {items.map((item) => {
          const color =
            item.status === "pass"
              ? "var(--er-ok)"
              : item.status === "confirm"
                ? "var(--er-warn)"
                : "var(--er-danger)";
          const statusText =
            item.status === "pass"
              ? isEn
                ? "Passed"
                : "通过"
              : item.status === "confirm"
                ? isEn
                  ? "Needs Confirmation"
                  : "需要确认"
                : isEn
                  ? "Failed"
                  : "不通过";
          return (
            <li
              key={item.id}
              data-checklist-status={item.status}
              className="min-h-9 px-3.5 py-2 flex items-center justify-between gap-3 text-[13px]"
            >
              <div className="flex items-center gap-2 min-w-0">
                <span className="shrink-0" style={{ color }} aria-hidden="true">
                  {item.status === "pass" ? (
                    <CheckCircle2 size={14} />
                  ) : item.status === "confirm" ? (
                    <AlertTriangle size={14} />
                  ) : (
                    <AlertCircle size={14} />
                  )}
                </span>
                <div className="min-w-0">
                  <div className="font-medium truncate">{item.label}</div>
                  {item.detail && (
                    <div className="text-[12px] truncate" style={{ color: "var(--er-text-2)" }}>
                      {item.detail}
                    </div>
                  )}
                </div>
              </div>
              <span className="text-[12px] font-medium shrink-0" style={{ color }}>
                {statusText}
              </span>
            </li>
          );
        })}
      </ul>
    </section>
  );
}
