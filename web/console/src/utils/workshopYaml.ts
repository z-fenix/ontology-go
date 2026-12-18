import type { WorkshopAppSpec, WorkshopVariableSpec, WorkshopWidgetSpec } from "../types";

function yamlStr(val: string): string {
  if (/^[A-Za-z0-9_.\-/]+$/.test(val) && !["true", "false", "null", "yes", "no"].includes(val.toLowerCase())) {
    return val;
  }
  return JSON.stringify(val);
}

/**
 * Serializes one WorkshopAppSpec into schema-valid YAML conforming to schemas/views.schema.json.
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
  if (app.i18n && Object.keys(app.i18n).length > 0) {
    lines.push(`${baseIndent}i18n:`);
    for (const [loc, entry] of Object.entries(app.i18n)) {
      if (!entry) continue;
      lines.push(`${baseIndent}  ${loc}:`);
      if (entry.displayName) lines.push(`${baseIndent}    displayName: ${yamlStr(entry.displayName)}`);
      if (entry.description) lines.push(`${baseIndent}    description: ${yamlStr(entry.description)}`);
    }
  }
  if (app.variables && app.variables.length > 0) {
    lines.push(`${baseIndent}variables:`);
    for (const v of app.variables) {
      lines.push(`${baseIndent}  - name: ${yamlStr(v.name)}`);
      lines.push(`${baseIndent}    kind: ${yamlStr(v.kind)}`);
      if (v.objectType) lines.push(`${baseIndent}    objectType: ${yamlStr(v.objectType)}`);
      if (v.defaultValue !== undefined && v.defaultValue !== "") {
        lines.push(`${baseIndent}    defaultValue: ${JSON.stringify(v.defaultValue)}`);
      }
    }
  }
  lines.push(`${baseIndent}widgets:`);
  for (const w of app.widgets ?? []) {
    lines.push(`${baseIndent}  - id: ${yamlStr(w.id)}`);
    lines.push(`${baseIndent}    kind: ${yamlStr(w.kind)}`);
    if (w.title) lines.push(`${baseIndent}    title: ${yamlStr(w.title)}`);
    if (w.colSpan !== undefined) lines.push(`${baseIndent}    colSpan: ${Math.max(1, Math.min(12, Math.round(w.colSpan)))}`);
    if (w.objectType) lines.push(`${baseIndent}    objectType: ${yamlStr(w.objectType)}`);
    if (w.inputVariable) lines.push(`${baseIndent}    inputVariable: ${yamlStr(w.inputVariable)}`);
    if (w.outputVariable) lines.push(`${baseIndent}    outputVariable: ${yamlStr(w.outputVariable)}`);
    if (w.columns && w.columns.length > 0) {
      lines.push(`${baseIndent}    columns: [${w.columns.map(yamlStr).join(", ")}]`);
    }
    if (w.editableColumns && w.editableColumns.length > 0) {
      lines.push(`${baseIndent}    editableColumns: [${w.editableColumns.map(yamlStr).join(", ")}]`);
    }
    if (w.groupByProperty) lines.push(`${baseIndent}    groupByProperty: ${yamlStr(w.groupByProperty)}`);
    if (w.startProperty) lines.push(`${baseIndent}    startProperty: ${yamlStr(w.startProperty)}`);
    if (w.endProperty) lines.push(`${baseIndent}    endProperty: ${yamlStr(w.endProperty)}`);
    if (w.filterFields && w.filterFields.length > 0) {
      lines.push(`${baseIndent}    filterFields: [${w.filterFields.map(yamlStr).join(", ")}]`);
    }
    if (w.metric && (w.metric.op || w.metric.field || w.metric.unit || w.metric.tone)) {
      const parts: string[] = [];
      if (w.metric.op) parts.push(`op: ${yamlStr(w.metric.op)}`);
      if (w.metric.field) parts.push(`field: ${yamlStr(w.metric.field)}`);
      if (w.metric.unit) parts.push(`unit: ${yamlStr(w.metric.unit)}`);
      if (w.metric.tone) parts.push(`tone: ${yamlStr(w.metric.tone)}`);
      lines.push(`${baseIndent}    metric: { ${parts.join(", ")} }`);
    }
    if (w.actionType) lines.push(`${baseIndent}    actionType: ${yamlStr(w.actionType)}`);
    if (w.objectParam) lines.push(`${baseIndent}    objectParam: ${yamlStr(w.objectParam)}`);
    if (w.statusParam) lines.push(`${baseIndent}    statusParam: ${yamlStr(w.statusParam)}`);
    if (w.paramBindings && Object.keys(w.paramBindings).length > 0) {
      lines.push(`${baseIndent}    paramBindings:`);
      for (const [pk, pv] of Object.entries(w.paramBindings)) {
        if (pv) lines.push(`${baseIndent}      ${pk}: ${yamlStr(pv)}`);
      }
    }
    if (w.timeseriesProperty) lines.push(`${baseIndent}    timeseriesProperty: ${yamlStr(w.timeseriesProperty)}`);
    if (w.attachmentProperty) lines.push(`${baseIndent}    attachmentProperty: ${yamlStr(w.attachmentProperty)}`);
    if (w.mediaSet) lines.push(`${baseIndent}    mediaSet: ${yamlStr(w.mediaSet)}`);
    if (w.customComponent) lines.push(`${baseIndent}    customComponent: ${yamlStr(w.customComponent)}`);
    if (w.config && Object.keys(w.config).length > 0) {
      lines.push(`${baseIndent}    config:`);
      for (const [ck, cv] of Object.entries(w.config)) {
        if (cv === undefined || cv === "") continue;
        lines.push(`${baseIndent}      ${ck}: ${typeof cv === "string" ? yamlStr(cv) : JSON.stringify(cv)}`);
      }
    }
  }
  return lines.join("\n") + "\n";
}

function unquote(s: string): string {
  const t = s.trim();
  if ((t.startsWith('"') && t.endsWith('"')) || (t.startsWith("'") && t.endsWith("'"))) {
    try {
      if (t.startsWith('"')) return JSON.parse(t) as string;
      return t.slice(1, -1).replace(/''/g, "'");
    } catch {
      return t.slice(1, -1);
    }
  }
  return t;
}

function parseInlineArray(raw: string): string[] {
  const trimmed = raw.trim();
  if (!trimmed.startsWith("[") || !trimmed.endsWith("]")) return [];
  const inner = trimmed.slice(1, -1).trim();
  if (!inner) return [];
  return inner.split(",").map((s) => unquote(s)).filter(Boolean);
}

function parseInlineObject(raw: string): Record<string, string> {
  const trimmed = raw.trim();
  if (!trimmed.startsWith("{") || !trimmed.endsWith("}")) return {};
  const inner = trimmed.slice(1, -1).trim();
  const out: Record<string, string> = {};
  if (!inner) return out;
  for (const part of inner.split(",")) {
    const idx = part.indexOf(":");
    if (idx < 0) continue;
    const k = part.slice(0, idx).trim();
    const v = unquote(part.slice(idx + 1));
    if (k) out[k] = v;
  }
  return out;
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
  const lines = yamlText.replace(/\r\n/g, "\n").split("\n");
  let asList = false;
  let rootFound = false;
  const app: WorkshopAppSpec = {
    apiName: "customWorkbench",
    displayName: "",
    description: "",
    variables: [],
    widgets: [],
  };

  type Section = "root" | "variables" | "widgets" | "i18n";
  type SubSection =
    | ""
    | "metric"
    | "paramBindings"
    | "config"
    | "columns"
    | "editableColumns"
    | "filterFields"
    | "widget_i18n";
  let section: Section = "root";
  let sub: SubSection = "";
  let curVar: WorkshopVariableSpec | null = null;
  let curWidget: WorkshopWidgetSpec | null = null;
  let appIndent = 0;

  const flushVar = () => {
    if (curVar && curVar.name) {
      app.variables = app.variables ?? [];
      app.variables.push(curVar);
    }
    curVar = null;
  };
  const flushWidget = () => {
    if (curWidget && curWidget.id) {
      app.widgets.push(curWidget);
    }
    curWidget = null;
  };

  for (const rawLine of lines) {
    const trimmed = rawLine.trim();
    if (!trimmed || trimmed.startsWith("#")) continue;
    const indent = rawLine.length - rawLine.trimStart().length;

    if (!rootFound) {
      if (/^workshopApps\s*:/.test(trimmed)) {
        asList = true;
        rootFound = true;
        continue;
      }
      if (/^workshopApp\s*:/.test(trimmed)) {
        asList = false;
        rootFound = true;
        continue;
      }
      continue;
    }

    // Stop if a second top-level workshopApps entry begins
    if (asList && trimmed.startsWith("- ") && indent <= 2 && app.apiName && (app.widgets.length > 0 || curWidget)) {
      break;
    }

    if (asList && indent <= 2 && trimmed.startsWith("- ")) {
      appIndent = indent + 2;
      const rest = trimmed.slice(2).trim();
      const idx = rest.indexOf(":");
      if (idx > 0) {
        const k = rest.slice(0, idx).trim();
        const v = unquote(rest.slice(idx + 1));
        if (k === "apiName") app.apiName = v;
        else if (k === "displayName") app.displayName = v;
      }
      section = "root";
      sub = "";
      continue;
    }

    if (appIndent === 0) appIndent = indent;

    if (indent <= appIndent) {
      flushVar();
      flushWidget();
      sub = "";
      const idx = trimmed.indexOf(":");
      if (idx < 0) continue;
      const k = trimmed.slice(0, idx).trim();
      const rawV = trimmed.slice(idx + 1).trim();
      if (k === "variables") {
        section = "variables";
      } else if (k === "widgets") {
        section = "widgets";
      } else if (k === "i18n") {
        section = "i18n";
      } else {
        section = "root";
        if (k === "apiName") app.apiName = unquote(rawV);
        else if (k === "displayName") app.displayName = unquote(rawV);
        else if (k === "description") app.description = unquote(rawV);
        else if (k === "icon") app.icon = unquote(rawV);
      }
      continue;
    }

    if (section === "variables") {
      if (trimmed.startsWith("- ")) {
        flushVar();
        curVar = { name: "", kind: "objectSet" };
        const rest = trimmed.slice(2).trim();
        const idx = rest.indexOf(":");
        if (idx > 0) {
          const k = rest.slice(0, idx).trim();
          const v = unquote(rest.slice(idx + 1));
          if (k === "name") curVar.name = v;
          else if (k === "kind") curVar.kind = v;
          else if (k === "objectType") curVar.objectType = v;
        }
        continue;
      }
      if (curVar) {
        const idx = trimmed.indexOf(":");
        if (idx > 0) {
          const k = trimmed.slice(0, idx).trim();
          const v = unquote(trimmed.slice(idx + 1));
          if (k === "name") curVar.name = v;
          else if (k === "kind") curVar.kind = v;
          else if (k === "objectType") curVar.objectType = v;
          else if (k === "defaultValue") curVar.defaultValue = v;
        }
      }
      continue;
    }

    if (section === "widgets") {
      if (trimmed.startsWith("- ") && indent <= appIndent + 2) {
        flushWidget();
        sub = "";
        curWidget = { id: "", kind: "object_table", colSpan: 6 };
        const rest = trimmed.slice(2).trim();
        const idx = rest.indexOf(":");
        if (idx > 0) {
          const k = rest.slice(0, idx).trim();
          const v = unquote(rest.slice(idx + 1));
          if (k === "id") curWidget.id = v;
          else if (k === "kind") curWidget.kind = v;
        }
        continue;
      }
      if (!curWidget) continue;

      if (indent > appIndent + 4) {
        if (sub === "columns" && trimmed.startsWith("- ")) {
          curWidget.columns = [...(curWidget.columns ?? []), unquote(trimmed.slice(2))];
          continue;
        }
        if (sub === "editableColumns" && trimmed.startsWith("- ")) {
          curWidget.editableColumns = [...(curWidget.editableColumns ?? []), unquote(trimmed.slice(2))];
          continue;
        }
        if (sub === "filterFields" && trimmed.startsWith("- ")) {
          curWidget.filterFields = [...(curWidget.filterFields ?? []), unquote(trimmed.slice(2))];
          continue;
        }
        const idx = trimmed.indexOf(":");
        if (idx > 0) {
          const k = trimmed.slice(0, idx).trim();
          const v = unquote(trimmed.slice(idx + 1));
          if (sub === "metric") {
            curWidget.metric = { ...(curWidget.metric ?? {}), [k]: v };
          } else if (sub === "paramBindings") {
            curWidget.paramBindings = { ...(curWidget.paramBindings ?? {}), [k]: v };
          } else if (sub === "config") {
            curWidget.config = { ...(curWidget.config ?? {}), [k]: v };
          }
        }
        continue;
      }

      sub = "";
      const idx = trimmed.indexOf(":");
      if (idx < 0) continue;
      const k = trimmed.slice(0, idx).trim();
      const rawV = trimmed.slice(idx + 1).trim();
      switch (k) {
        case "id":
          curWidget.id = unquote(rawV);
          break;
        case "kind":
          curWidget.kind = unquote(rawV);
          break;
        case "title":
          curWidget.title = unquote(rawV);
          break;
        case "colSpan":
          curWidget.colSpan = Number(rawV) || 6;
          break;
        case "objectType":
          curWidget.objectType = unquote(rawV);
          break;
        case "inputVariable":
          curWidget.inputVariable = unquote(rawV);
          break;
        case "outputVariable":
          curWidget.outputVariable = unquote(rawV);
          break;
        case "actionType":
          curWidget.actionType = unquote(rawV);
          break;
        case "objectParam":
          curWidget.objectParam = unquote(rawV);
          break;
        case "statusParam":
          curWidget.statusParam = unquote(rawV);
          break;
        case "groupByProperty":
          curWidget.groupByProperty = unquote(rawV);
          break;
        case "startProperty":
          curWidget.startProperty = unquote(rawV);
          break;
        case "endProperty":
          curWidget.endProperty = unquote(rawV);
          break;
        case "timeseriesProperty":
          curWidget.timeseriesProperty = unquote(rawV);
          break;
        case "attachmentProperty":
          curWidget.attachmentProperty = unquote(rawV);
          break;
        case "mediaSet":
          curWidget.mediaSet = unquote(rawV);
          break;
        case "customComponent":
          curWidget.customComponent = unquote(rawV);
          break;
        case "columns":
          if (rawV.startsWith("[")) curWidget.columns = parseInlineArray(rawV);
          else {
            curWidget.columns = [];
            sub = "columns";
          }
          break;
        case "editableColumns":
          if (rawV.startsWith("[")) curWidget.editableColumns = parseInlineArray(rawV);
          else {
            curWidget.editableColumns = [];
            sub = "editableColumns";
          }
          break;
        case "filterFields":
          if (rawV.startsWith("[")) curWidget.filterFields = parseInlineArray(rawV);
          else {
            curWidget.filterFields = [];
            sub = "filterFields";
          }
          break;
        case "metric":
          if (rawV.startsWith("{")) {
            const o = parseInlineObject(rawV);
            curWidget.metric = { op: o.op, field: o.field, unit: o.unit, tone: o.tone };
          } else {
            curWidget.metric = {};
            sub = "metric";
          }
          break;
        case "paramBindings":
          if (rawV.startsWith("{")) curWidget.paramBindings = parseInlineObject(rawV);
          else {
            curWidget.paramBindings = {};
            sub = "paramBindings";
          }
          break;
        case "config":
          if (rawV.startsWith("{")) curWidget.config = parseInlineObject(rawV);
          else {
            curWidget.config = {};
            sub = "config";
          }
          break;
        case "i18n":
          sub = "widget_i18n";
          break;
      }
    }
  }

  flushVar();
  flushWidget();
  if (!rootFound) return null;
  return { app, asList };
}
