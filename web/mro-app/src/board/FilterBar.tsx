import type { CSSProperties } from "react";
import { PRIORITIES, isFiltered, NO_FILTERS, type Filters } from "./model";

export default function FilterBar(props: { filters: Filters; onChange: (f: Filters) => void; shown: number; total: number }) {
  const f = props.filters;
  const togglePriority = (level: number) =>
    props.onChange({
      ...f,
      priorities: f.priorities.includes(level) ? f.priorities.filter((p) => p !== level) : [...f.priorities, level],
    });
  return (
    <div className="filterbar">
      <div className="search-box">
        <span aria-hidden>⌕</span>
        <input
          value={f.text}
          onChange={(e) => props.onChange({ ...f, text: e.target.value })}
          placeholder="搜索工单号、摘要、机号、技师"
          aria-label="搜索"
        />
      </div>
      <div className="chips" role="group" aria-label="按优先级筛选">
        {PRIORITIES.map((p) => (
          <button
            key={p.level}
            className={f.priorities.includes(p.level) ? "chip chip-on" : "chip"}
            onClick={() => togglePriority(p.level)}
            style={{ "--chip": p.color } as CSSProperties}
          >
            <span className="chip-dot" />P{p.level}
          </button>
        ))}
      </div>
      <button
        className={f.groundedOnly ? "chip chip-on" : "chip"}
        style={{ "--chip": "#f87168" } as CSSProperties}
        onClick={() => props.onChange({ ...f, groundedOnly: !f.groundedOnly })}
      >
        ✈ 停场飞机
      </button>
      <button
        className={f.unassignedOnly ? "chip chip-on" : "chip"}
        style={{ "--chip": "#8c9bab" } as CSSProperties}
        onClick={() => props.onChange({ ...f, unassignedOnly: !f.unassignedOnly })}
      >
        未指派
      </button>
      {isFiltered(f) && (
        <button className="chip chip-clear" onClick={() => props.onChange(NO_FILTERS)}>
          清除筛选 · {props.shown}/{props.total}
        </button>
      )}
    </div>
  );
}
