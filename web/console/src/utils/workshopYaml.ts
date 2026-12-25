import {
  Document,
  Pair,
  Scalar,
  YAMLMap,
  YAMLSeq,
  isMap,
  isPair,
  isScalar,
  isSeq,
  parse,
  parseDocument,
  visit,
  type Node,
  type Tags,
} from "yaml";
import type { WorkshopAppSpec, WorkshopPageSpec, WorkshopWidgetSpec } from "../types";

type Fields = Record<string, unknown>;

// ============================================================================
// Comparing and building values
// ============================================================================

function isFields(value: unknown): value is Fields {
  return typeof value === "object" && value !== null && !Array.isArray(value);
}

/** Deep equality in which a missing key equals an undefined one. */
function isEqual(a: unknown, b: unknown): boolean {
  if (Object.is(a, b)) return true;
  if (Array.isArray(a) && Array.isArray(b)) return a.length === b.length && a.every((item, i) => isEqual(item, b[i]));
  if (!isFields(a) || !isFields(b)) return false;
  return [...new Set([...Object.keys(a), ...Object.keys(b)])].every((key) => isEqual(a[key], b[key]));
}

/** Values that a cleared or unused form field leaves behind. They are not written. */
function isUnset(value: unknown): boolean {
  return value === undefined || value === null || (Array.isArray(value) && value.length === 0);
}

/** Whether a plain (unquoted) text would be read as a date, a number or a boolean by a YAML 1.1 reader. */
function needsQuotes(text: string): boolean {
  if (text.includes("\n")) return false;
  try {
    return typeof parse(text, { schema: "yaml-1.1", logLevel: "silent" }) !== "string";
  } catch {
    return false; // not a valid plain text, the library quotes it
  }
}

function toNode(value: unknown): Node {
  if (Array.isArray(value)) {
    const seq = new YAMLSeq<Node>();
    seq.items = value.map(toNode);
    seq.flow = seq.items.every(isScalar);
    return seq;
  }
  if (isFields(value)) {
    const map = new YAMLMap<Node, Node>();
    map.items = Object.entries(value)
      .filter(([, item]) => !isUnset(item) && item !== "")
      .map(([key, item]) => new Pair(toNode(key), toNode(item)));
    return map;
  }
  const scalar = new Scalar(value);
  if (typeof value === "string" && needsQuotes(value)) scalar.type = Scalar.QUOTE_DOUBLE;
  return scalar;
}

// ============================================================================
// Editing a document: only what differs between two values is touched
// ============================================================================

function editNode(node: Node | null, before: unknown, next: unknown): Node {
  if (isMap<Node, Node | null>(node) && isFields(before) && isFields(next)) {
    editMap(node, before, next);
    return node;
  }
  if (isSeq<Node | null>(node) && Array.isArray(before) && Array.isArray(next)) {
    editSeq(node, before, next);
    return node;
  }
  const replacement = toNode(next);
  if (isScalar(node) && isScalar(replacement)) {
    replacement.comment = node.comment;
    replacement.commentBefore = node.commentBefore;
    replacement.spaceBefore = node.spaceBefore;
    if (typeof node.value === "string" && typeof next === "string") replacement.type ??= node.type;
  }
  return replacement;
}

function editMap(map: YAMLMap<Node, Node | null>, before: Fields, next: Fields): void {
  for (const key of new Set([...Object.keys(before), ...Object.keys(next)])) {
    if (isEqual(before[key], next[key])) continue;
    const at = map.items.findIndex((pair) => String(isScalar(pair.key) ? pair.key.value : pair.key) === key);
    if (at >= 0 && isUnset(next[key])) map.items.splice(at, 1);
    else if (at >= 0) map.items[at].value = editNode(map.items[at].value, before[key], next[key]);
    else if (!isUnset(next[key]) && next[key] !== "") map.items.push(new Pair(toNode(key), toNode(next[key])));
  }
}

/** Items that were moved keep their nodes; an item that changed is edited in its place. */
function editSeq(seq: YAMLSeq<Node | null>, before: unknown[], next: unknown[]): void {
  const nodes = [...seq.items];
  const unused = new Set(before.keys());
  const origin = next.map((item, i) => (i < before.length && isEqual(before[i], item) && unused.delete(i) ? i : -1));
  next.forEach((item, i) => {
    if (origin[i] >= 0) return;
    const moved = [...unused].find((j) => isEqual(before[j], item));
    if (moved === undefined) return;
    origin[i] = moved;
    unused.delete(moved);
  });
  seq.items = next.map((item, i) => {
    if (origin[i] >= 0) return nodes[origin[i]];
    return unused.delete(i) ? editNode(nodes[i], before[i], item) : toNode(item);
  });
}

// ============================================================================
// Reading and writing documents
// ============================================================================

/** Numbers that were not edited are written as in the source, such as 010 or 12345678901234567890. */
const numbersAsWritten = (tags: Tags): Tags =>
  tags.map((tag) => {
    if (typeof tag !== "object" || tag.collection || !tag.stringify || !/:(int|float)$/.test(tag.tag)) return tag;
    const { stringify } = tag;
    return { ...tag, stringify: (item, ...rest) => item.source ?? stringify(item, ...rest) };
  });

function readDocument(yamlText: string): Document | null {
  try {
    const doc = parseDocument(yamlText, { merge: true, customTags: numbersAsWritten, logLevel: "silent" });
    if (doc.errors.length > 0 || !isMap(doc.contents)) return null;
    let shared = false;
    visit(doc, {
      Alias: () => {
        shared = true;
        return visit.BREAK;
      },
      Pair: (_, pair) => {
        if (!isScalar(pair.key) || pair.key.source !== "<<") return undefined;
        shared = true;
        return visit.BREAK;
      },
    });
    // With anchors, an edit in one place would also change the others: write the values out instead.
    return shared ? new Document(doc.toJS(), { aliasDuplicateObjects: false }) : doc;
  } catch {
    return null; // such as an alias without an anchor
  }
}

function writeDocument(doc: Document, source = ""): string {
  visit(doc, {
    Collection: (_, node) => {
      if (!node.flow) return;
      // An empty value would be written as "key:,", in which the Go reader takes the colon as part of the key.
      for (const item of node.items) {
        if (isPair(item) && isScalar(item.value) && item.value.value === null) item.value.source ||= "null";
      }
      // The library pads all flow collections or none: keep the padding of the source, and write
      // new ones like the files of this project do, [a, b] and { a: b }.
      const padded = node.range ? /\s/.test(source.charAt(node.range[0] + 1)) : isMap(node);
      const write = node.toString.bind(node);
      node.toString = (ctx, ...rest) => write(ctx && { ...ctx, flowCollectionPadding: padded ? " " : "" }, ...rest);
    },
  });
  const flatLists = /^([ \t]*)[^\s#-][^\n]*:[ \t]*\r?\n\1- /m.test(source);
  return doc.toString({ lineWidth: 0, indentSeq: !flatLists });
}

function locateApp(doc: Document): { node: YAMLMap<Node, Node | null>; asList: boolean } | null {
  const list = doc.get("workshopApps", true);
  if (isSeq(list) && isMap<Node, Node | null>(list.items[0])) return { node: list.items[0], asList: true };
  const single = doc.get("workshopApp", true);
  return isMap<Node, Node | null>(single) ? { node: single, asList: false } : null;
}

function readApp(node: YAMLMap<Node, Node | null>, doc: Document): WorkshopAppSpec {
  const rawApp = node.toJS(doc) as Fields;
  const pages = Array.isArray(rawApp.pages)
    ? (rawApp.pages as WorkshopPageSpec[]).map((pg) => ({
        ...pg,
        widgets: Array.isArray(pg?.widgets) ? pg.widgets : [],
      }))
    : undefined;
  return {
    ...(rawApp as unknown as WorkshopAppSpec),
    apiName: String(rawApp.apiName || "customWorkbench"),
    displayName: rawApp.displayName ? String(rawApp.displayName) : "",
    description: rawApp.description ? String(rawApp.description) : "",
    variables: Array.isArray(rawApp.variables) ? (rawApp.variables as WorkshopAppSpec["variables"]) : [],
    pages: pages && pages.length > 0 ? pages : undefined,
    widgets: Array.isArray(rawApp.widgets) ? (rawApp.widgets as WorkshopWidgetSpec[]) : [],
  };
}

/**
 * Checks whether a YAML file represents a workshopApp / workshopApps document.
 */
export function isWorkshopAppYaml(yamlText: string): boolean {
  return /^\s*(workshopApps|workshopApp)\s*:/m.test(yamlText);
}

/**
 * Reads the app that the visual builder edits: workshopApp, or the first entry of workshopApps.
 * Returns null when the text is not valid YAML or has no app.
 */
export function parseWorkshopAppYaml(yamlText: string): { app: WorkshopAppSpec; asList: boolean } | null {
  const doc = readDocument(yamlText);
  const located = doc && locateApp(doc);
  return located ? { app: readApp(located.node, doc), asList: located.asList } : null;
}

/**
 * Writes an edited app back into the text that parseWorkshopAppYaml read it from. Everything that
 * the edit did not change stays: unknown fields, comments, other apps and other definitions.
 */
export function updateWorkshopAppYaml(yamlText: string, app: WorkshopAppSpec): string {
  const doc = readDocument(yamlText);
  const located = doc && locateApp(doc);
  if (!located) return yamlText;
  const { node } = located;
  let before = readApp(node, doc);
  const next = { ...app, apiName: app.apiName || "customWorkbench" };

  const widgets = node.get("widgets", true);
  if (!before.pages && next.pages?.length && isSeq(widgets)) {
    // The widgets of a single-page app become those of its first page.
    const { id, title } = next.pages[0];
    const page = toNode({ id, title }) as YAMLMap<Node, Node>;
    page.items.push(new Pair(toNode("widgets"), widgets as Node));
    const pages = new YAMLSeq<Node>();
    pages.items = [page];
    node.delete("widgets");
    node.delete("pages");
    node.items.push(new Pair(toNode("pages"), pages));
    before = { ...before, pages: [{ id, title, widgets: before.widgets ?? [] }], widgets: [] };
  }
  editMap(node, before as unknown as Fields, next as unknown as Fields);
  return writeDocument(doc, yamlText);
}

/**
 * Writes a new app as a document of its own, under workshopApps or workshopApp.
 */
export function serializeWorkshopAppYaml(app: WorkshopAppSpec, asList = true): string {
  const doc = new Document();
  doc.contents = toNode(asList ? { workshopApps: [app] } : { workshopApp: app });
  return writeDocument(doc);
}
