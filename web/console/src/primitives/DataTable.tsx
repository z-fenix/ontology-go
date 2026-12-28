import { useEffect, useState, type ReactNode } from "react";
import {
  Cell as AriaCell,
  Checkbox as AriaCheckbox,
  Column as AriaColumn,
  Row as AriaRow,
  Table as AriaTable,
  TableBody as AriaTableBody,
  TableHeader as AriaTableHeader,
  type Selection,
} from "react-aria-components";
import { Check, Minus } from "lucide-react";

export interface DataTableColumn<T> {
  key: string;
  header: string;
  numeric?: boolean;
  width?: string;
  isRowHeader?: boolean;
  render: (row: T) => ReactNode;
}

export interface DataTableProps<T> {
  "aria-label": string;
  columns: DataTableColumn<T>[];
  rows: T[];
  rowKey: (row: T) => string;
  loading?: boolean;
  skeletonRows?: number;
  selectionMode?: "none" | "single" | "multiple";
  selectedKeys?: Set<string>;
  onSelectionChange?: (keys: Set<string>) => void;
  onRowAction?: (row: T) => void;
  activeRowKey?: string;
  emptyState?: ReactNode;
  partialError?: ReactNode;
  className?: string;
  "data-testid"?: string;
}

export function DataTable<T>({
  "aria-label": ariaLabel,
  columns,
  rows,
  rowKey,
  loading = false,
  skeletonRows = 8,
  selectionMode = "none",
  selectedKeys,
  onSelectionChange,
  onRowAction,
  activeRowKey,
  emptyState,
  partialError,
  className = "",
  "data-testid": testId,
}: DataTableProps<T>) {
  // Delay showing skeletons by 300ms to avoid flash on fast loads.
  const [showSkeleton, setShowSkeleton] = useState(false);
  useEffect(() => {
    if (!loading) {
      setShowSkeleton(false);
      return;
    }
    const timer = window.setTimeout(() => setShowSkeleton(true), 300);
    return () => window.clearTimeout(timer);
  }, [loading]);

  const rowMap = new Map<string, T>();
  for (const row of rows) {
    rowMap.set(rowKey(row), row);
  }

  const handleSelection = (sel: Selection) => {
    if (!onSelectionChange) return;
    if (sel === "all") {
      onSelectionChange(new Set(rows.map(rowKey)));
      return;
    }
    onSelectionChange(new Set(Array.from(sel, (k) => String(k))));
  };

  if (loading && showSkeleton && rows.length === 0) {
    const count = Math.max(1, skeletonRows);
    return (
      <div className={`w-full overflow-auto ${className}`} data-testid={testId ? `${testId}-skeleton` : undefined}>
        <table className="w-full border-collapse">
          <thead>
            <tr className="h-8 border-b" style={{ background: "var(--er-subtle)", borderColor: "var(--er-line)" }}>
              {columns.map((col) => (
                <th
                  key={col.key}
                  className={`px-3 text-[12px] font-medium truncate ${col.numeric ? "text-right" : "text-left"}`}
                  style={{ color: "var(--er-text-2)", width: col.width }}
                >
                  {col.header}
                </th>
              ))}
            </tr>
          </thead>
          <tbody>
            {Array.from({ length: count }).map((_, idx) => (
              <tr key={idx} className="h-9 border-b" style={{ borderColor: "var(--er-line)" }}>
                {columns.map((col) => (
                  <td key={col.key} className="px-3">
                    <div
                      className="h-3.5 rounded-[3px] w-3/4"
                      style={{ background: "var(--er-inset)" }}
                    />
                  </td>
                ))}
              </tr>
            ))}
          </tbody>
        </table>
      </div>
    );
  }

  if (!loading && rows.length === 0 && emptyState) {
    return (
      <div className={`w-full flex flex-col ${className}`} data-testid={testId}>
        {partialError}
        {emptyState}
      </div>
    );
  }

  return (
    <div className={`w-full overflow-auto ${className}`} data-testid={testId}>
      {partialError}
      <AriaTable
        aria-label={ariaLabel}
        selectionMode={selectionMode}
        selectedKeys={selectedKeys ? selectedKeys : undefined}
        onSelectionChange={onSelectionChange ? handleSelection : undefined}
        onRowAction={
          onRowAction
            ? (key) => {
                const target = rowMap.get(String(key));
                if (target) onRowAction(target);
              }
            : undefined
        }
        className="w-full border-collapse table-fixed"
      >
        <AriaTableHeader
          className="sticky top-0 z-10 border-b"
          style={{ background: "var(--er-subtle)", borderColor: "var(--er-line)" }}
        >
          {selectionMode === "multiple" && (
            <AriaColumn className="w-9 h-8 px-2 text-center" aria-label="Select">
              <AriaCheckbox slot="selection" className="inline-flex items-center justify-center cursor-pointer">
                {({ isSelected, isIndeterminate }) => (
                  <span
                    className="h-[14px] w-[14px] rounded-[3px] border inline-flex items-center justify-center"
                    style={{
                      background: isSelected || isIndeterminate ? "var(--er-accent)" : "var(--er-canvas)",
                      borderColor: isSelected || isIndeterminate ? "var(--er-accent)" : "var(--er-control)",
                      color: "var(--er-on-accent)",
                    }}
                  >
                    {isIndeterminate ? <Minus size={11} strokeWidth={3} /> : isSelected ? <Check size={11} strokeWidth={3} /> : null}
                  </span>
                )}
              </AriaCheckbox>
            </AriaColumn>
          )}
          {columns.map((col, idx) => (
            <AriaColumn
              key={col.key}
              id={col.key}
              isRowHeader={col.isRowHeader ?? idx === 0}
              className={`h-8 px-3 text-[12px] font-medium truncate outline-none ${col.numeric ? "text-right" : "text-left"}`}
              style={{ color: "var(--er-text-2)", width: col.width }}
            >
              <span title={col.header}>{col.header}</span>
            </AriaColumn>
          ))}
        </AriaTableHeader>
        <AriaTableBody>
          {rows.map((row) => {
            const id = rowKey(row);
            const isActive = activeRowKey === id;
            return (
              <AriaRow
                key={id}
                id={id}
                className="h-9 border-b text-[13px] outline-none cursor-pointer transition-colors hover:bg-[var(--er-subtle)] data-[selected]:bg-[var(--er-accent-bg)]"
                style={{
                  borderColor: "var(--er-line)",
                  background: isActive ? "var(--er-accent-bg)" : undefined,
                  color: "var(--er-text)",
                }}
              >
                {selectionMode === "multiple" && (
                  <AriaCell className="w-9 px-2 text-center">
                    <AriaCheckbox slot="selection" className="inline-flex items-center justify-center cursor-pointer">
                      {({ isSelected }) => (
                        <span
                          className="h-[14px] w-[14px] rounded-[3px] border inline-flex items-center justify-center"
                          style={{
                            background: isSelected ? "var(--er-accent)" : "var(--er-canvas)",
                            borderColor: isSelected ? "var(--er-accent)" : "var(--er-control)",
                            color: "var(--er-on-accent)",
                          }}
                        >
                          {isSelected ? <Check size={11} strokeWidth={3} /> : null}
                        </span>
                      )}
                    </AriaCheckbox>
                  </AriaCell>
                )}
                {columns.map((col) => (
                  <AriaCell
                    key={col.key}
                    className={`px-3 py-1.5 truncate ${col.numeric ? "er-num" : ""}`}
                  >
                    {col.render(row)}
                  </AriaCell>
                ))}
              </AriaRow>
            );
          })}
        </AriaTableBody>
      </AriaTable>
    </div>
  );
}
