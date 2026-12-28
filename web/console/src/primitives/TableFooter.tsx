import { ChevronLeft, ChevronRight } from "lucide-react";
import { ModernButton } from "./Button";

export interface TableFooterProps {
  total: number;
  page: number;
  pageSize: number;
  onPageChange: (nextPage: number) => void;
  summaryText?: string;
  prevLabel?: string;
  nextLabel?: string;
  className?: string;
}

export function TableFooter({
  total,
  page,
  pageSize,
  onPageChange,
  summaryText,
  prevLabel = "上一页",
  nextLabel = "下一页",
  className = "",
}: TableFooterProps) {
  const totalPages = Math.max(1, Math.ceil(total / Math.max(1, pageSize)));
  const safePage = Math.min(Math.max(1, page), totalPages);
  const start = total === 0 ? 0 : (safePage - 1) * pageSize + 1;
  const end = Math.min(total, safePage * pageSize);

  return (
    <div
      className={`h-10 px-4 border-t flex items-center justify-between gap-4 shrink-0 text-[12px] ${className}`}
      style={{
        background: "var(--er-canvas)",
        borderColor: "var(--er-line)",
        color: "var(--er-text-2)",
      }}
    >
      <div className="er-mono">
        {summaryText ?? `第 ${start}–${end} 条，共 ${total} 条`}
      </div>
      <div className="flex items-center gap-2">
        <span className="er-mono" style={{ color: "var(--er-text-3)" }}>
          {safePage} / {totalPages}
        </span>
        <ModernButton
          size="sm"
          variant="secondary"
          icon={<ChevronLeft size={13} />}
          isDisabled={safePage <= 1}
          onPress={() => onPageChange(safePage - 1)}
          aria-label={prevLabel}
        >
          {prevLabel}
        </ModernButton>
        <ModernButton
          size="sm"
          variant="secondary"
          icon={<ChevronRight size={13} />}
          isDisabled={safePage >= totalPages}
          onPress={() => onPageChange(safePage + 1)}
          aria-label={nextLabel}
        >
          {nextLabel}
        </ModernButton>
      </div>
    </div>
  );
}
