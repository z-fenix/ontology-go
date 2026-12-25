import type { TFunction } from "i18next";
import { getCurrentLocale } from "../i18n";
import { resolveLabel } from "../i18n/ontology";
import type { ActionParam, ActionType, CompiledOntology, ObjectView } from "../types";

// Primary keys are unique within one object type only: a factory and a warehouse may both be "100".
// Workshop variables can hold objects of several types, so an object is always handed on together
// with its type, and only to a parameter or variable that accepts that type.

/** What an object parameter or a selectedObject variable is declared to take. */
export interface ObjectTarget {
  objectType?: string;
  interface?: string;
}

const RE_WHOLE_TOKEN = /^\{\{([^{}]+)\}\}$/;
const RE_BINDING = /^(?:vars?\.)?([a-zA-Z_]\w*)(?:\.([a-zA-Z_]\w*))?$/;

function isObjectView(value: unknown): value is ObjectView {
  return Boolean(value) && typeof value === "object" && "pk" in (value as object) && "type" in (value as object);
}

/**
 * Returns the object that a binding such as "{{row}}", "{{vars.node.pk}}" or "node" stands for.
 * Literals, texts with several tokens and other properties are plain values, not objects.
 */
export function boundObject(
  expr: string | undefined,
  lookup: (name: string) => unknown,
  keyProperty?: (obj: ObjectView) => string | undefined,
): ObjectView | undefined {
  const text = (expr ?? "").trim();
  const match = (text.match(RE_WHOLE_TOKEN)?.[1].trim() ?? text).match(RE_BINDING);
  const value = match ? lookup(match[1]) : undefined;
  if (!match || !isObjectView(value)) return undefined;
  return !match[2] || match[2] === "pk" || match[2] === keyProperty?.(value) ? value : undefined;
}

/**
 * Returns the object bound to an object parameter. For an interface parameter the key property of
 * the object also stands for the object, because a bare key would not say which type it is.
 */
export function boundParamObject(
  ontology: CompiledOntology,
  param: ActionParam | undefined,
  expr: string | undefined,
  lookup: (name: string) => unknown,
): ObjectView | undefined {
  if (param?.type?.kind !== "objectRef") return undefined;
  return boundObject(expr, lookup, param.type.interface ? (obj) => ontology.objectTypes?.[obj.type]?.primaryKey : undefined);
}

export function acceptsObjectType(ontology: CompiledOntology, target: ObjectTarget, objectType: string): boolean {
  if (target.interface) {
    return (ontology.objectTypes?.[objectType]?.implements ?? []).includes(target.interface);
  }
  return Boolean(objectType) && target.objectType === objectType;
}

/** The value to submit for an object parameter: an interface parameter needs the type as well as the key. */
export function objectParamValue(param: ActionParam, obj: ObjectView): string | Record<string, string> {
  return param.type.interface
    ? { objectType: obj.type, primaryKey: obj.pk, type: obj.type, pk: obj.pk }
    : obj.pk;
}

/** The same value as text, the way GovernedActionForm keeps its fields. */
export function objectParamText(param: ActionParam, obj: ObjectView): string {
  const value = objectParamValue(param, obj);
  return typeof value === "string" ? value : JSON.stringify(value);
}

/** Names what the target accepts and what the object is, for the messages below. */
export function objectTypeMismatch(
  ontology: CompiledOntology,
  target: ObjectTarget,
  obj: Pick<ObjectView, "type" | "pk">,
): { accepted: string; type: string; pk: string } {
  const locale = getCurrentLocale();
  const accepted = target.interface
    ? resolveLabel(ontology.interfaceTypes?.[target.interface], locale, target.interface)
    : resolveLabel(ontology.objectTypes?.[target.objectType ?? ""], locale, target.objectType);
  return { accepted, type: resolveLabel(ontology.objectTypes?.[obj.type], locale, obj.type), pk: obj.pk };
}

/** Why an action cannot run on obj, or undefined when the parameter accepts it. */
export function rejectedObjectReason(
  ontology: CompiledOntology,
  param: ActionParam,
  paramName: string,
  obj: ObjectView,
  t: TFunction,
): string | undefined {
  if (acceptsObjectType(ontology, param.type, obj.type)) return undefined;
  return t("actionForm.objectTypeRejected", {
    target: resolveLabel(param, getCurrentLocale(), paramName),
    ...objectTypeMismatch(ontology, param.type, obj),
  });
}

/** Binds a row to the object parameter of an action, or says why the action cannot run on it. */
export function bindRowToAction(
  ontology: CompiledOntology,
  action: ActionType | undefined,
  objectParam: string | undefined,
  row: ObjectView,
  t: TFunction,
): { params: Record<string, unknown>; rejected?: string } {
  const objectParams = Object.entries(action?.parameters ?? {}).filter(([, p]) => p.type.kind === "objectRef");
  const name =
    objectParam ||
    objectParams.find(([, p]) => acceptsObjectType(ontology, p.type, row.type))?.[0] ||
    objectParams[0]?.[0] ||
    "object";
  const param = action?.parameters?.[name];
  if (param?.type.kind !== "objectRef") return { params: { [name]: row.pk } };
  const rejected = rejectedObjectReason(ontology, param, name, row, t);
  return rejected ? { params: {}, rejected } : { params: { [name]: objectParamValue(param, row) } };
}

/** Prefills the first object parameter that accepts obj; the form stays empty when there is none. */
export function initialValuesForObject(
  ontology: CompiledOntology,
  action: ActionType | undefined,
  obj: ObjectView,
): Record<string, string> {
  const match = Object.entries(action?.parameters ?? {}).find(
    ([, p]) => p.type.kind === "objectRef" && acceptsObjectType(ontology, p.type, obj.type),
  );
  return match ? { [match[0]]: objectParamText(match[1], obj) } : {};
}
