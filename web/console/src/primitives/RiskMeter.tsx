export interface RiskMeterProps {
  score: number;
  className?: string;
}

export function RiskMeter({ score, className = "" }: RiskMeterProps) {
  const clamped = Math.max(0, Math.min(100, Math.round(score)));
  const color =
    clamped >= 80
      ? "var(--er-danger)"
      : clamped >= 50
        ? "var(--er-warn-mark)"
        : "var(--er-ok)";

  return (
    <span className={`inline-flex items-center gap-2 ${className}`}>
      <span
        className="inline-block h-[4px] w-[32px] rounded-full overflow-hidden shrink-0"
        style={{ background: "var(--er-inset)" }}
        aria-hidden="true"
      >
        <span
          className="block h-full rounded-full"
          style={{ width: `${clamped}%`, background: color }}
        />
      </span>
      <span className="text-[12px] er-num font-medium" style={{ color }}>
        {clamped}
      </span>
    </span>
  );
}
