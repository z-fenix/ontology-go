import { useState } from "react";
import { SwitchField } from "./FormFields";

export interface MergeFieldItem {
  key: string;
  label: string;
  keptValue: string;
  duplicateValue: string;
  masked?: boolean;
}

export interface EntityMergeComparisonProps {
  keptLabel: string;
  duplicateLabel: string;
  fields: MergeFieldItem[];
  selection: Record<string, "kept" | "duplicate">;
  onSelectSide: (fieldKey: string, side: "kept" | "duplicate") => void;
  readOnly?: boolean;
  "data-testid"?: string;
}

export function EntityMergeComparison({
  keptLabel,
  duplicateLabel,
  fields,
  selection,
  onSelectSide,
  readOnly = false,
  "data-testid": testId,
}: EntityMergeComparisonProps) {
  const [diffOnly, setDiffOnly] = useState(true);
  const visibleFields = diffOnly
    ? fields.filter((f) => f.keptValue !== f.duplicateValue)
    : fields;

  return (
    <div data-testid={testId} className="flex flex-col gap-2">
      <div className="flex items-center justify-between gap-2">
        <SwitchField
          label="只看不同"
          checked={diffOnly}
          onChange={setDiffOnly}
          data-testid="entity-merge-diff-only"
        />
        <span className="text-[12px] er-mono" style={{ color: "var(--er-text-3)" }}>
          {visibleFields.length} / {fields.length}
        </span>
      </div>

      <table className="w-full border-collapse text-[12px] border" style={{ borderColor: "var(--er-line)" }}>
        <thead>
          <tr className="h-8 border-b" style={{ background: "var(--er-subtle)", borderColor: "var(--er-line)" }}>
            <th className="px-3 text-left font-medium w-[140px]" style={{ color: "var(--er-text-2)" }}>
              字段
            </th>
            <th className="px-3 text-left font-medium" style={{ color: "var(--er-text-2)" }}>
              保留的对象 ({keptLabel})
            </th>
            <th className="px-3 text-left font-medium" style={{ color: "var(--er-accent)" }}>
              合并结果
            </th>
            <th className="px-3 text-left font-medium" style={{ color: "var(--er-text-2)" }}>
              被合并的对象 ({duplicateLabel})
            </th>
          </tr>
        </thead>
        <tbody>
          {visibleFields.map((field) => {
            const chosen = selection[field.key] ?? "kept";
            const resultVal = field.masked
              ? "已脱敏"
              : chosen === "duplicate"
                ? field.duplicateValue
                : field.keptValue;
            return (
              <tr
                key={field.key}
                className="h-10 border-b"
                style={{ borderColor: "var(--er-line)" }}
                onKeyDown={(e) => {
                  if (readOnly || field.masked) return;
                  if (e.key === "ArrowLeft") {
                    e.preventDefault();
                    onSelectSide(field.key, "kept");
                  } else if (e.key === "ArrowRight") {
                    e.preventDefault();
                    onSelectSide(field.key, "duplicate");
                  }
                }}
              >
                <td className="px-3 font-medium">{field.label}</td>
                <td className="px-3">
                  <button
                    type="button"
                    disabled={readOnly || field.masked}
                    onClick={() => onSelectSide(field.key, "kept")}
                    data-testid={`merge-pick-kept-${field.key}`}
                    className="w-full text-left px-2 py-1 rounded-[4px] border cursor-pointer disabled:cursor-not-allowed"
                    style={{
                      background: chosen === "kept" ? "var(--er-accent-bg)" : "var(--er-canvas)",
                      borderColor: chosen === "kept" ? "var(--er-accent)" : "var(--er-line)",
                      color: field.masked ? "var(--er-text-3)" : "var(--er-text)",
                    }}
                  >
                    {field.masked ? "已脱敏" : field.keptValue || "—"}
                  </button>
                </td>
                <td className="px-3 er-mono font-medium" style={{ color: "var(--er-accent)" }}>
                  {resultVal || "—"}
                </td>
                <td className="px-3">
                  <button
                    type="button"
                    disabled={readOnly || field.masked}
                    onClick={() => onSelectSide(field.key, "duplicate")}
                    data-testid={`merge-pick-dup-${field.key}`}
                    className="w-full text-left px-2 py-1 rounded-[4px] border cursor-pointer disabled:cursor-not-allowed"
                    style={{
                      background: chosen === "duplicate" ? "var(--er-accent-bg)" : "var(--er-canvas)",
                      borderColor: chosen === "duplicate" ? "var(--er-accent)" : "var(--er-line)",
                      color: field.masked ? "var(--er-text-3)" : "var(--er-text)",
                    }}
                  >
                    {field.masked ? "已脱敏" : field.duplicateValue || "—"}
                  </button>
                </td>
              </tr>
            );
          })}
        </tbody>
      </table>
    </div>
  );
}
