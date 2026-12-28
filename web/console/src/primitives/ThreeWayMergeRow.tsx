export type ThreeWayChoice = "main" | "sandbox" | "custom" | "discard";

export interface ThreeWayMergeRowProps {
  fieldLabel: string;
  baseValue: string;
  mainValue: string;
  sandboxValue: string;
  choice: ThreeWayChoice | null;
  discardOnly?: boolean;
  masked?: boolean;
  errorText?: string;
  onChoose: (choice: ThreeWayChoice) => void;
  "data-testid"?: string;
}

export function ThreeWayMergeRow({
  fieldLabel,
  baseValue,
  mainValue,
  sandboxValue,
  choice,
  discardOnly = false,
  masked = false,
  errorText,
  onChoose,
  "data-testid": testId,
}: ThreeWayMergeRowProps) {
  const options: Array<{ key: ThreeWayChoice; label: string }> = discardOnly
    ? [{ key: "discard", label: "放弃沙箱改动" }]
    : [
        { key: "main", label: "采用主干" },
        { key: "sandbox", label: "保留沙箱" },
        { key: "discard", label: "放弃改动" },
      ];

  const handleKeyDown = (e: React.KeyboardEvent<HTMLDivElement>) => {
    if (discardOnly) return;
    const keys: ThreeWayChoice[] = ["main", "sandbox", "discard"];
    const cur = choice ? keys.indexOf(choice) : -1;
    if (e.key === "ArrowRight") {
      e.preventDefault();
      onChoose(keys[(cur + 1) % keys.length]);
    } else if (e.key === "ArrowLeft") {
      e.preventDefault();
      onChoose(keys[(cur - 1 + keys.length) % keys.length]);
    }
  };

  return (
    <div
      tabIndex={0}
      onKeyDown={handleKeyDown}
      data-testid={testId}
      className="min-h-14 px-3.5 py-2 border-b flex flex-col gap-1.5 outline-none"
      style={{
        borderColor: errorText ? "var(--er-danger)" : "var(--er-line)",
        background: "var(--er-canvas)",
      }}
    >
      <div className="grid grid-cols-4 gap-3 items-center text-[12px]">
        <div className="font-semibold truncate">{fieldLabel}</div>
        <div className="truncate er-mono" style={{ color: "var(--er-text-3)" }}>
          基线：{masked ? "已脱敏" : baseValue || "—"}
        </div>
        <div className="truncate er-mono" style={{ color: "var(--er-accent)" }}>
          主干：{masked ? "已脱敏" : mainValue || "—"}
        </div>
        <div className="truncate er-mono" style={{ color: "var(--er-sandbox)" }}>
          沙箱：{masked ? "已脱敏" : sandboxValue || "—"}
        </div>
      </div>

      <div className="flex items-center justify-between gap-2 flex-wrap">
        <div className="flex items-center gap-1.5">
          {options.map((opt) => {
            const selected = choice === opt.key;
            return (
              <button
                key={opt.key}
                type="button"
                onClick={() => onChoose(opt.key)}
                data-testid={testId ? `${testId}-${opt.key}` : undefined}
                className="h-7 px-2.5 rounded-[4px] border text-[12px] cursor-pointer"
                style={{
                  background: selected ? "var(--er-accent-bg)" : "var(--er-canvas)",
                  borderColor: selected ? "var(--er-accent)" : "var(--er-control)",
                  color: selected ? "var(--er-accent)" : "var(--er-text)",
                  fontWeight: selected ? 600 : 400,
                }}
              >
                {opt.label}
              </button>
            );
          })}
        </div>
        {errorText && (
          <span className="text-[12px]" style={{ color: "var(--er-danger)" }}>
            {errorText}
          </span>
        )}
      </div>
    </div>
  );
}
