import type { CSSProperties } from "react";
import { Plane, Search, UserX } from "lucide-react";
import { PRIORITIES, isFiltered, NO_FILTERS, type Filters } from "./model";

export default function FilterBar(props: { filters: Filters; onChange: (f: Filters) => void; shown: number; total: number }) {
  const f = props.filters;
  const togglePriority = (level: number) =>
    props.onChange({
      ...f,
      priorities: f.priorities.includes(level) ? f.priorities.filter((p) => p !== level) : [...f.priorities, level],
    });
  return (
    <div className="filterbar" data-testid="mro-filterbar">
      <div className="search-box">
        <Search size={14} aria-hidden="true" />
        <input
          value={f.text}
          onChange={(e) => props.onChange({ ...f, text: e.target.value })}
          placeholder="搜索工单号、摘要、机号、航站或技师"
          aria-label="搜索工单"
        />
      </div>
      <div className="chips" role="group" aria-label="按优先级筛选">
        {PRIORITIES.map((p) => (
          <button
            key={p.level}
            type="button"
            className={f.priorities.includes(p.level) ? "chip chip-on" : "chip"}
            onClick={() => togglePriority(p.level)}
            style={{ "--chip": p.color } as CSSProperties}
          >
            <span className="chip-dot" />
            P{p.level} {p.name}
          </button>
        ))}
      </div>
      <button
        type="button"
        className={f.groundedOnly ? "chip chip-on" : "chip"}
        style={{ "--chip": "#ae2e24" } as CSSProperties}
        onClick={() => props.onChange({ ...f, groundedOnly: !f.groundedOnly })}
      >
        <Plane size={13} aria-hidden="true" />+ 只看停场飞机
      </button>
      <button
        type="button"
        className={f.unassignedOnly ? "chip chip-on" : "chip"}
        style={{ "--chip": "#6b778c" } as CSSProperties}
        onClick={() => props.onChange({ ...f, unassignedOnly: !f.unassignedOnly })}
      >
        <UserX size={13} aria-hidden="true" />+ 只看未指派
      </button>
      {isFiltered(f) && (
        <button type="button" className="chip chip-clear" onClick={() => props.onChange(NO_FILTERS)}>
          清除筛选 · {props.shown}/{props.total}
        </button>
      )}
    </div>
  );
}
