import type {
  I18nMap,
  WorkshopAccessPolicy,
  WorkshopAppSpec,
  WorkshopButtonSpec,
  WorkshopEventActionSpec,
  WorkshopPageSpec,
  WorkshopWidgetSpec,
} from "../types";

function yamlStr(val: string): string {
  if (
    /^[A-Za-z0-9_.\-/]+$/.test(val) &&
    !["true", "false", "null", "yes", "no", "on", "off"].includes(val.toLowerCase()) &&
    !/^-?\d+(\.\d+)?$/.test(val)
  ) {
    return val;
  }
  return JSON.stringify(val);
}

function serializeI18n(lines: string[], indent: string, i18n?: I18nMap): void {
  if (!i18n || Object.keys(i18n).length === 0) return;
  lines.push(`${indent}i18n:`);
  for (const [loc, entry] of Object.entries(i18n)) {
    if (!entry) continue;
    lines.push(`${indent}  ${loc}:`);
    if (entry.displayName) lines.push(`${indent}    displayName: ${yamlStr(entry.displayName)}`);
    if (entry.description) lines.push(`${indent}    description: ${yamlStr(entry.description)}`);
  }
}

function serializeAccess(lines: string[], indent: string, access?: WorkshopAccessPolicy): void {
  if (!access) return;
  const g = access.allowedGroups?.filter(Boolean) ?? [];
  const r = access.allowedRoles?.filter(Boolean) ?? [];
  const m = access.requiredMarkings?.filter(Boolean) ?? [];
  if (g.length === 0 && r.length === 0 && m.length === 0) return;
  lines.push(`${indent}access:`);
  if (g.length > 0) lines.push(`${indent}  allowedGroups: [${g.map(yamlStr).join(", ")}]`);
  if (r.length > 0) lines.push(`${indent}  allowedRoles: [${r.map(yamlStr).join(", ")}]`);
  if (m.length > 0) lines.push(`${indent}  requiredMarkings: [${m.map(yamlStr).join(", ")}]`);
}

function serializeEventActions(lines: string[], indent: string, actions: WorkshopEventActionSpec[]): void {
  for (const act of actions) {
    lines.push(`${indent}- kind: ${yamlStr(act.kind)}`);
    const sub = `${indent}  `;
    if (act.pageId) lines.push(`${sub}pageId: ${yamlStr(act.pageId)}`);
    if (act.targetVariable) lines.push(`${sub}targetVariable: ${yamlStr(act.targetVariable)}`);
    if (act.value !== undefined && act.value !== "") lines.push(`${sub}value: ${yamlStr(act.value)}`);
    if (act.filterField) lines.push(`${sub}filterField: ${yamlStr(act.filterField)}`);
    if (act.objectView) lines.push(`${sub}objectView: ${yamlStr(act.objectView)}`);
    if (act.actionType) lines.push(`${sub}actionType: ${yamlStr(act.actionType)}`);
    if (act.title) lines.push(`${sub}title: ${yamlStr(act.title)}`);
    serializeI18n(lines, sub, act.i18n);
    if (act.paramBindings && Object.keys(act.paramBindings).length > 0) {
      lines.push(`${sub}paramBindings:`);
      for (const [pk, pv] of Object.entries(act.paramBindings)) {
        if (pv !== undefined && pv !== "") lines.push(`${sub}  ${pk}: ${yamlStr(pv)}`);
      }
    }
  }
}

function serializeWidget(lines: string[], indent: string, w: WorkshopWidgetSpec): void {
  lines.push(`${indent}- id: ${yamlStr(w.id)}`);
  const sub = `${indent}  `;
  lines.push(`${sub}kind: ${yamlStr(w.kind)}`);
  if (w.title) lines.push(`${sub}title: ${yamlStr(w.title)}`);
  serializeI18n(lines, sub, w.i18n);
  if (w.colSpan !== undefined) lines.push(`${sub}colSpan: ${Math.max(1, Math.min(12, Math.round(w.colSpan)))}`);
  if (w.objectType) lines.push(`${sub}objectType: ${yamlStr(w.objectType)}`);
  if (w.objectView) lines.push(`${sub}objectView: ${yamlStr(w.objectView)}`);
  if (w.inputVariable) lines.push(`${sub}inputVariable: ${yamlStr(w.inputVariable)}`);
  if (w.outputVariable) lines.push(`${sub}outputVariable: ${yamlStr(w.outputVariable)}`);
  if (w.markdownTemplate) lines.push(`${sub}markdownTemplate: ${yamlStr(w.markdownTemplate)}`);
  if (w.diffMode) lines.push(`${sub}diffMode: ${yamlStr(w.diffMode)}`);
  if (w.compareVariable) lines.push(`${sub}compareVariable: ${yamlStr(w.compareVariable)}`);
  if (w.diffProperties && w.diffProperties.length > 0) {
    lines.push(`${sub}diffProperties: [${w.diffProperties.map(yamlStr).join(", ")}]`);
  }
  if (w.columns && w.columns.length > 0) {
    lines.push(`${sub}columns: [${w.columns.map(yamlStr).join(", ")}]`);
  }
  if (w.editableColumns && w.editableColumns.length > 0) {
    lines.push(`${sub}editableColumns: [${w.editableColumns.map(yamlStr).join(", ")}]`);
  }
  if (w.groupByProperty) lines.push(`${sub}groupByProperty: ${yamlStr(w.groupByProperty)}`);
  if (w.startProperty) lines.push(`${sub}startProperty: ${yamlStr(w.startProperty)}`);
  if (w.endProperty) lines.push(`${sub}endProperty: ${yamlStr(w.endProperty)}`);
  if (w.editable) lines.push(`${sub}editable: true`);
  if (w.startParam) lines.push(`${sub}startParam: ${yamlStr(w.startParam)}`);
  if (w.endParam) lines.push(`${sub}endParam: ${yamlStr(w.endParam)}`);
  if (w.laneParam) lines.push(`${sub}laneParam: ${yamlStr(w.laneParam)}`);
  if (w.stepHours !== undefined && w.stepHours > 0) lines.push(`${sub}stepHours: ${Math.round(w.stepHours)}`);
  if (w.filterFields && w.filterFields.length > 0) {
    lines.push(`${sub}filterFields: [${w.filterFields.map(yamlStr).join(", ")}]`);
  }
  if (w.metric && (w.metric.op || w.metric.field || w.metric.unit || w.metric.tone)) {
    const parts: string[] = [];
    if (w.metric.op) parts.push(`op: ${yamlStr(w.metric.op)}`);
    if (w.metric.field) parts.push(`field: ${yamlStr(w.metric.field)}`);
    if (w.metric.unit) parts.push(`unit: ${yamlStr(w.metric.unit)}`);
    if (w.metric.tone) parts.push(`tone: ${yamlStr(w.metric.tone)}`);
    lines.push(`${sub}metric: { ${parts.join(", ")} }`);
  }
  if (w.chart && (w.chart.chartType || w.chart.groupBy)) {
    lines.push(`${sub}chart:`);
    if (w.chart.chartType) lines.push(`${sub}  chartType: ${yamlStr(w.chart.chartType)}`);
    if (w.chart.groupBy) lines.push(`${sub}  groupBy: ${yamlStr(w.chart.groupBy)}`);
    if (w.chart.metricOp) lines.push(`${sub}  metricOp: ${yamlStr(w.chart.metricOp)}`);
    if (w.chart.metricField) lines.push(`${sub}  metricField: ${yamlStr(w.chart.metricField)}`);
    if (w.chart.limit !== undefined && w.chart.limit > 0) lines.push(`${sub}  limit: ${Math.round(w.chart.limit)}`);
    if (w.chart.sortDesc !== undefined) lines.push(`${sub}  sortDesc: ${w.chart.sortDesc ? "true" : "false"}`);
    if (w.chart.unit) lines.push(`${sub}  unit: ${yamlStr(w.chart.unit)}`);
    if (w.chart.tone) lines.push(`${sub}  tone: ${yamlStr(w.chart.tone)}`);
  }
  if (w.events) {
    const hasAny =
      (w.events.onRowClick?.length ?? 0) > 0 ||
      (w.events.onChartClick?.length ?? 0) > 0 ||
      (w.events.onCardClick?.length ?? 0) > 0 ||
      (w.events.onActionSuccess?.length ?? 0) > 0;
    if (hasAny) {
      lines.push(`${sub}events:`);
      if (w.events.onRowClick?.length) {
        lines.push(`${sub}  onRowClick:`);
        serializeEventActions(lines, `${sub}    `, w.events.onRowClick);
      }
      if (w.events.onChartClick?.length) {
        lines.push(`${sub}  onChartClick:`);
        serializeEventActions(lines, `${sub}    `, w.events.onChartClick);
      }
      if (w.events.onCardClick?.length) {
        lines.push(`${sub}  onCardClick:`);
        serializeEventActions(lines, `${sub}    `, w.events.onCardClick);
      }
      if (w.events.onActionSuccess?.length) {
        lines.push(`${sub}  onActionSuccess:`);
        serializeEventActions(lines, `${sub}    `, w.events.onActionSuccess);
      }
    }
  }
  if (w.buttons && w.buttons.length > 0) {
    lines.push(`${sub}buttons:`);
    for (const btn of w.buttons as WorkshopButtonSpec[]) {
      lines.push(`${sub}  - id: ${yamlStr(btn.id)}`);
      lines.push(`${sub}    label: ${yamlStr(btn.label)}`);
      serializeI18n(lines, `${sub}    `, btn.i18n);
      if (btn.variant) lines.push(`${sub}    variant: ${yamlStr(btn.variant)}`);
      if (btn.icon) lines.push(`${sub}    icon: ${yamlStr(btn.icon)}`);
      lines.push(`${sub}    events:`);
      serializeEventActions(lines, `${sub}      `, btn.events ?? []);
    }
  }
  if (w.actionType) lines.push(`${sub}actionType: ${yamlStr(w.actionType)}`);
  if (w.objectParam) lines.push(`${sub}objectParam: ${yamlStr(w.objectParam)}`);
  if (w.statusParam) lines.push(`${sub}statusParam: ${yamlStr(w.statusParam)}`);
  if (w.paramBindings && Object.keys(w.paramBindings).length > 0) {
    lines.push(`${sub}paramBindings:`);
    for (const [pk, pv] of Object.entries(w.paramBindings)) {
      if (pv) lines.push(`${sub}  ${pk}: ${yamlStr(pv)}`);
    }
  }
  if (w.timeseriesProperty) lines.push(`${sub}timeseriesProperty: ${yamlStr(w.timeseriesProperty)}`);
  if (w.attachmentProperty) lines.push(`${sub}attachmentProperty: ${yamlStr(w.attachmentProperty)}`);
  if (w.mediaSet) lines.push(`${sub}mediaSet: ${yamlStr(w.mediaSet)}`);
  if (w.customComponent) lines.push(`${sub}customComponent: ${yamlStr(w.customComponent)}`);
  if (w.config && Object.keys(w.config).length > 0) {
    lines.push(`${sub}config:`);
    for (const [ck, cv] of Object.entries(w.config)) {
      if (cv === undefined || cv === "") continue;
      lines.push(`${sub}  ${ck}: ${typeof cv === "string" ? yamlStr(cv) : JSON.stringify(cv)}`);
    }
  }
}

/**
 * Serializes one WorkshopAppSpec (single-page or multi-page) into schema-valid YAML conforming to schemas/views.schema.json.
 */
export function serializeWorkshopAppYaml(app: WorkshopAppSpec, asList = true): string {
  const lines: string[] = [];
  const baseIndent = asList ? "    " : "  ";
  if (asList) {
    lines.push("workshopApps:");
    lines.push(`  - apiName: ${yamlStr(app.apiName || "customWorkbench")}`);
  } else {
    lines.push("workshopApp:");
    lines.push(`  apiName: ${yamlStr(app.apiName || "customWorkbench")}`);
  }
  if (app.displayName) lines.push(`${baseIndent}displayName: ${yamlStr(app.displayName)}`);
  if (app.description) lines.push(`${baseIndent}description: ${yamlStr(app.description)}`);
  if (app.icon) lines.push(`${baseIndent}icon: ${yamlStr(app.icon)}`);
  if (app.navigation) lines.push(`${baseIndent}navigation: ${yamlStr(app.navigation)}`);
  serializeI18n(lines, baseIndent, app.i18n);
  serializeAccess(lines, baseIndent, app.access);

  if (app.variables && app.variables.length > 0) {
    lines.push(`${baseIndent}variables:`);
    for (const v of app.variables) {
      lines.push(`${baseIndent}  - name: ${yamlStr(v.name)}`);
      lines.push(`${baseIndent}    kind: ${yamlStr(v.kind)}`);
      if (v.objectType) lines.push(`${baseIndent}    objectType: ${yamlStr(v.objectType)}`);
      if (v.interfaceType) lines.push(`${baseIndent}    interfaceType: ${yamlStr(v.interfaceType)}`);
      if (v.defaultValue !== undefined && v.defaultValue !== "") {
        lines.push(`${baseIndent}    defaultValue: ${JSON.stringify(v.defaultValue)}`);
      }
    }
  }

  if (app.pages && app.pages.length > 0) {
    lines.push(`${baseIndent}pages:`);
    for (const pg of app.pages) {
      lines.push(`${baseIndent}  - id: ${yamlStr(pg.id)}`);
      lines.push(`${baseIndent}    title: ${yamlStr(pg.title)}`);
      if (pg.description) lines.push(`${baseIndent}    description: ${yamlStr(pg.description)}`);
      if (pg.icon) lines.push(`${baseIndent}    icon: ${yamlStr(pg.icon)}`);
      serializeI18n(lines, `${baseIndent}    `, pg.i18n);
      serializeAccess(lines, `${baseIndent}    `, pg.access);
      lines.push(`${baseIndent}    widgets:`);
      for (const w of pg.widgets ?? []) {
        serializeWidget(lines, `${baseIndent}      `, w);
      }
    }
  } else {
    lines.push(`${baseIndent}widgets:`);
    for (const w of app.widgets ?? []) {
      serializeWidget(lines, `${baseIndent}  `, w);
    }
  }
  return lines.join("\n") + "\n";
}

// ============================================================================
// Recursive-descent YAML subset parser for WorkshopApp YAML round-tripping
// ============================================================================

interface YamlLine {
  indent: number;
  text: string;
}

function stripInlineComment(line: string): string {
  let inSingle = false;
  let inDouble = false;
  for (let i = 0; i < line.length; i++) {
    const ch = line[i];
    if (ch === "'" && !inDouble) {
      inSingle = !inSingle;
    } else if (ch === '"' && !inSingle && line[i - 1] !== "\\") {
      inDouble = !inDouble;
    } else if (ch === "#" && !inSingle && !inDouble && (i === 0 || /\s/.test(line[i - 1]))) {
      return line.slice(0, i).trimEnd();
    }
  }
  return line.trimEnd();
}

function splitTopLevel(inner: string, sep = ","): string[] {
  const parts: string[] = [];
  let cur = "";
  let inSingle = false;
  let inDouble = false;
  let depth = 0;
  for (let i = 0; i < inner.length; i++) {
    const ch = inner[i];
    if (ch === "'" && !inDouble) inSingle = !inSingle;
    else if (ch === '"' && !inSingle && inner[i - 1] !== "\\") inDouble = !inDouble;
    else if (!inSingle && !inDouble) {
      if (ch === "[" || ch === "{") depth++;
      else if (ch === "]" || ch === "}") depth = Math.max(0, depth - 1);
      else if (ch === sep && depth === 0) {
        parts.push(cur.trim());
        cur = "";
        continue;
      }
    }
    cur += ch;
  }
  if (cur.trim()) parts.push(cur.trim());
  return parts;
}

function findKeyColon(text: string): number {
  let inSingle = false;
  let inDouble = false;
  for (let i = 0; i < text.length; i++) {
    const ch = text[i];
    if (ch === "'" && !inDouble) inSingle = !inSingle;
    else if (ch === '"' && !inSingle && text[i - 1] !== "\\") inDouble = !inDouble;
    else if (ch === ":" && !inSingle && !inDouble) {
      if (i + 1 === text.length || text[i + 1] === " " || text[i + 1] === "\t") return i;
    }
  }
  return -1;
}

function parseScalar(raw: string): unknown {
  const t = raw.trim();
  if (t === "" || t === "null" || t === "~") return "";
  if (t === "true") return true;
  if (t === "false") return false;
  if (/^-?\d+(\.\d+)?$/.test(t)) return Number(t);
  if (t.startsWith('"') && t.endsWith('"')) {
    try {
      return JSON.parse(t);
    } catch {
      return t.slice(1, -1);
    }
  }
  if (t.startsWith("'") && t.endsWith("'")) {
    return t.slice(1, -1).replace(/''/g, "'");
  }
  if (t.startsWith("[") && t.endsWith("]")) {
    const inner = t.slice(1, -1).trim();
    if (!inner) return [];
    return splitTopLevel(inner).map((item) => parseScalar(item));
  }
  if (t.startsWith("{") && t.endsWith("}")) {
    const inner = t.slice(1, -1).trim();
    const obj: Record<string, unknown> = {};
    if (!inner) return obj;
    for (const part of splitTopLevel(inner)) {
      const idx = findKeyColon(part);
      if (idx < 0) continue;
      const k = String(parseScalar(part.slice(0, idx)));
      const v = parseScalar(part.slice(idx + 1));
      if (k) obj[k] = v;
    }
    return obj;
  }
  return t;
}

function parseBlock(lines: YamlLine[], idx: number, baseIndent: number): [unknown, number] {
  if (idx >= lines.length || lines[idx].indent < baseIndent) return [null, idx];
  const first = lines[idx];
  const blockIndent = first.indent;

  // Sequence block
  if (first.text === "-" || first.text.startsWith("- ")) {
    const arr: unknown[] = [];
    let i = idx;
    while (i < lines.length && lines[i].indent === blockIndent && (lines[i].text === "-" || lines[i].text.startsWith("- "))) {
      const rest = lines[i].text.slice(1).trim();
      i++;
      if (!rest) {
        if (i < lines.length && lines[i].indent > blockIndent) {
          const [val, nextI] = parseBlock(lines, i, lines[i].indent);
          arr.push(val);
          i = nextI;
        } else {
          arr.push(null);
        }
        continue;
      }
      const colonIdx = findKeyColon(rest);
      if (colonIdx > 0) {
        const obj: Record<string, unknown> = {};
        const k = String(parseScalar(rest.slice(0, colonIdx)));
        const rawV = rest.slice(colonIdx + 1).trim();
        const itemIndent = blockIndent + 2;
        if (rawV) {
          obj[k] = parseScalar(rawV);
        } else if (i < lines.length && lines[i].indent > itemIndent) {
          const [childVal, nextI] = parseBlock(lines, i, lines[i].indent);
          obj[k] = childVal;
          i = nextI;
        } else if (i < lines.length && lines[i].indent === itemIndent && (lines[i].text === "-" || lines[i].text.startsWith("- "))) {
          const [childVal, nextI] = parseBlock(lines, i, lines[i].indent);
          obj[k] = childVal;
          i = nextI;
        } else {
          obj[k] = null;
        }
        // Parse sibling keys belonging to this sequence object item
        while (i < lines.length && lines[i].indent >= itemIndent) {
          const cur = lines[i];
          if (cur.indent > itemIndent) break;
          const ci = findKeyColon(cur.text);
          if (ci < 0) {
            i++;
            continue;
          }
          const sk = String(parseScalar(cur.text.slice(0, ci)));
          const sv = cur.text.slice(ci + 1).trim();
          i++;
          if (sv) {
            obj[sk] = parseScalar(sv);
          } else if (i < lines.length && lines[i].indent > cur.indent) {
            const [childVal, nextI] = parseBlock(lines, i, lines[i].indent);
            obj[sk] = childVal;
            i = nextI;
          } else if (i < lines.length && lines[i].indent === cur.indent && (lines[i].text === "-" || lines[i].text.startsWith("- "))) {
            const [childVal, nextI] = parseBlock(lines, i, lines[i].indent);
            obj[sk] = childVal;
            i = nextI;
          } else {
            obj[sk] = null;
          }
        }
        arr.push(obj);
      } else {
        arr.push(parseScalar(rest));
      }
    }
    return [arr, i];
  }

  // Mapping block
  const map: Record<string, unknown> = {};
  let i = idx;
  while (i < lines.length && lines[i].indent === blockIndent) {
    const cur = lines[i];
    const ci = findKeyColon(cur.text);
    if (ci < 0) {
      i++;
      continue;
    }
    const k = String(parseScalar(cur.text.slice(0, ci)));
    const rawV = cur.text.slice(ci + 1).trim();
    i++;
    if (rawV) {
      map[k] = parseScalar(rawV);
    } else if (i < lines.length && lines[i].indent > blockIndent) {
      const [childVal, nextI] = parseBlock(lines, i, lines[i].indent);
      map[k] = childVal;
      i = nextI;
    } else if (i < lines.length && lines[i].indent === blockIndent && (lines[i].text === "-" || lines[i].text.startsWith("- "))) {
      const [childVal, nextI] = parseBlock(lines, i, lines[i].indent);
      map[k] = childVal;
      i = nextI;
    } else {
      map[k] = null;
    }
  }
  return [map, i];
}

function parseYamlDocument(yamlText: string): Record<string, unknown> | null {
  const lines: YamlLine[] = [];
  for (const raw of yamlText.replace(/\r\n/g, "\n").split("\n")) {
    const cleaned = stripInlineComment(raw);
    const trimmed = cleaned.trim();
    if (!trimmed || trimmed === "---") continue;
    const indent = cleaned.length - cleaned.trimStart().length;
    lines.push({ indent, text: trimmed });
  }
  if (lines.length === 0) return null;
  const [val] = parseBlock(lines, 0, lines[0].indent);
  return val && typeof val === "object" && !Array.isArray(val) ? (val as Record<string, unknown>) : null;
}

/**
 * Checks whether a YAML file represents a workshopApp / workshopApps document.
 */
export function isWorkshopAppYaml(yamlText: string): boolean {
  return /^\s*(workshopApps|workshopApp)\s*:/m.test(yamlText);
}

/**
 * Parses a WorkshopApp YAML document (workshopApp: or first entry of workshopApps:) into a structured WorkshopAppSpec.
 */
export function parseWorkshopAppYaml(yamlText: string): { app: WorkshopAppSpec; asList: boolean } | null {
  const doc = parseYamlDocument(yamlText);
  if (!doc) return null;
  let asList = false;
  let rawApp: Record<string, unknown> | null = null;
  if (Array.isArray(doc.workshopApps) && doc.workshopApps.length > 0 && typeof doc.workshopApps[0] === "object") {
    asList = true;
    rawApp = doc.workshopApps[0] as Record<string, unknown>;
  } else if (doc.workshopApp && typeof doc.workshopApp === "object" && !Array.isArray(doc.workshopApp)) {
    asList = false;
    rawApp = doc.workshopApp as Record<string, unknown>;
  }
  if (!rawApp) return null;

  const pages = Array.isArray(rawApp.pages)
    ? (rawApp.pages as WorkshopPageSpec[]).map((pg) => ({
        ...pg,
        widgets: Array.isArray(pg.widgets) ? pg.widgets : [],
      }))
    : undefined;

  const app: WorkshopAppSpec = {
    ...(rawApp as unknown as WorkshopAppSpec),
    apiName: String(rawApp.apiName || "customWorkbench"),
    displayName: rawApp.displayName ? String(rawApp.displayName) : "",
    description: rawApp.description ? String(rawApp.description) : "",
    variables: Array.isArray(rawApp.variables) ? (rawApp.variables as WorkshopAppSpec["variables"]) : [],
    pages: pages && pages.length > 0 ? pages : undefined,
    widgets: Array.isArray(rawApp.widgets) ? (rawApp.widgets as WorkshopWidgetSpec[]) : [],
  };
  return { app, asList };
}
