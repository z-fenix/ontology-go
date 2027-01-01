import { CheckCircle2, ChevronLeft, ChevronRight, Clock, Globe2, Layers, Play, RotateCcw, ShoppingCart, Sparkles } from "lucide-react";
import { useCallback, useEffect, useMemo, useRef, useState } from "react";
import { useTranslation } from "react-i18next";
import {
  ApiError,
  executeFunction,
  executeLogicFunction,
  getObject,
  searchObjects,
  suggestObjectsOfType,
  validateAction,
  type SessionConfig,
} from "../api";
import { Badge, Button, Callout, Card, CardBody, CardHeader, FieldLabel, Input, Select, Textarea } from "../design-system";
import { getCurrentLocale } from "../i18n";
import { resolveEnumLabel, resolveLabel, translateApiError } from "../i18n/ontology";
import type { ActionFormSection, ActionParam, ActionType, ApplyResult, CompiledOntology, I18nMap, ObjectSuggestion, ObjectView } from "../types";
import { acceptsObjectType, boundParamObject, objectParamText, rejectedObjectReason } from "../utils/objectReferences";
import { useRepeatableApply } from "../utils/repeatableApply";
import {
  ArrayParamEditor,
  GeoPointParamPicker,
  GeoShapeParamEditor,
  StructParamEditor,
  isComplexOrSpatialBase,
  parseStructuredActionParam,
} from "./ComplexActionParamEditors";
import { MissingMarkingCallout } from "./MissingMarkingJitModal";

const RE_MUSTACHE = /\{\{([^}]+)\}\}/g;

function localizeMap(i18n: I18nMap | undefined, fallback: string, locale: string): string {
  const entry = i18n?.[locale] ?? i18n?.[locale.startsWith("en") ? "en-US" : "zh-CN"];
  return entry?.displayName || fallback;
}

function localizeDescMap(i18n: I18nMap | undefined, fallback: string | undefined, locale: string): string {
  const entry = i18n?.[locale] ?? i18n?.[locale.startsWith("en") ? "en-US" : "zh-CN"];
  return entry?.description || fallback || "";
}

function enumOptionsForParam(param: ActionParam, ontology: CompiledOntology): string[] | undefined {
  if (param.constraints?.enum && param.constraints.enum.length > 0) return param.constraints.enum;
  if (param.valueType && ontology.valueTypes?.[param.valueType]?.constraints?.enum?.length) {
    return ontology.valueTypes[param.valueType].constraints?.enum;
  }
  return undefined;
}

function coerceParamValue(raw: string, base: string | undefined): unknown {
  if (raw === "") return undefined;
  if (isComplexOrSpatialBase(base)) {
    return parseStructuredActionParam(raw, base);
  }
  if (base === "integer" || base === "long") {
    const n = parseInt(raw, 10);
    return Number.isNaN(n) ? raw : n;
  }
  if (base === "double" || base === "decimal") {
    const n = parseFloat(raw);
    return Number.isNaN(n) ? raw : n;
  }
  if (base === "boolean") return raw === "true";
  if (base === "mediaReference") {
    const trimmed = raw.trim();
    if (trimmed.startsWith("{")) {
      try {
        return JSON.parse(trimmed);
      } catch {
        return raw;
      }
    }
    return raw;
  }
  return raw;
}

function extractMustacheRefs(raw: string): Array<{ raw: string; param: string; prop?: string }> {
  const out: Array<{ raw: string; param: string; prop?: string }> = [];
  for (const m of raw.matchAll(RE_MUSTACHE)) {
    const inner = m[1].trim();
    const parts = inner.split(".");
    if (parts[0]) {
      out.push({ raw: m[0], param: parts[0], prop: parts[1] });
    }
  }
  return out;
}

function lookupPathValue(
  param: string,
  prop: string | undefined,
  values: Record<string, string>,
  resolvedObjects: Record<string, ObjectView>,
): unknown {
  if (!prop) {
    const v = values[param];
    return v === undefined || v === "" ? undefined : v;
  }
  if (prop === "pk") {
    const v = values[param];
    return v === undefined || v === "" ? undefined : v;
  }
  const obj = resolvedObjects[param];
  if (!obj) return undefined;
  const val = obj.properties?.[prop];
  return val === undefined || val === null || val === "" ? undefined : val;
}

function extractStructField(val: unknown, fieldPath: string | undefined): unknown {
  if (!fieldPath || !fieldPath.trim()) return val;
  let cur: unknown = val;
  for (const seg of fieldPath.trim().split(".")) {
    if (!cur || typeof cur !== "object") return undefined;
    cur = (cur as Record<string, unknown>)[seg];
  }
  return cur;
}

/** Evaluates common declarative CEL boolean expressions (==, !=, <, <=, >, >=, &&, ||, !, in) for visibleWhen. */
export function evaluateActionVisibleWhen(
  expr: string | undefined,
  values: Record<string, string>,
  action: ActionType,
  resolvedObjects: Record<string, ObjectView> = {},
): boolean {
  if (!expr || !expr.trim()) return true;

  const evalAtom = (atomRaw: string): boolean => {
    const atom = atomRaw.trim();
    if (!atom) return true;
    if (atom.startsWith("!(") && atom.endsWith(")")) {
      return !evaluateActionVisibleWhen(atom.slice(2, -1), values, action, resolvedObjects);
    }
    if (atom.startsWith("(") && atom.endsWith(")")) {
      return evaluateActionVisibleWhen(atom.slice(1, -1), values, action, resolvedObjects);
    }
    if (atom.startsWith("!")) {
      return !evalAtom(atom.slice(1));
    }

    const resolveLhs = (path: string): unknown => {
      const [root, prop] = path.trim().split(".");
      if (prop) {
        return lookupPathValue(root, prop, values, resolvedObjects);
      }
      const raw = values[root];
      if (raw !== undefined && raw !== "") return raw;
      const def = action.parameters[root]?.default;
      return def !== undefined && def !== null ? String(def) : "";
    };

    const inMatch = atom.match(/^([a-zA-Z_][a-zA-Z0-9_.]*)\s+in\s+\[(.+)\]$/);
    if (inMatch) {
      const lhs = String(resolveLhs(inMatch[1]) ?? "");
      const items = inMatch[2]
        .split(",")
        .map((s) => s.trim().replace(/^['"]|['"]$/g, ""));
      return items.includes(lhs);
    }

    const cmpMatch = atom.match(/^([a-zA-Z_][a-zA-Z0-9_.]*)\s*(==|!=|<=|>=|<|>)\s*(.+)$/);
    if (!cmpMatch) {
      const val = resolveLhs(atom);
      return Boolean(val) && val !== "false" && val !== "0";
    }
    const [, lhsPath, op, rhsRaw] = cmpMatch;
    const lhsVal = resolveLhs(lhsPath);
    const lhsStr = lhsVal === undefined || lhsVal === null ? "" : String(lhsVal);
    const rhsClean = rhsRaw.trim().replace(/^['"]|['"]$/g, "");
    const lhsNum = Number(lhsStr);
    const rhsNum = Number(rhsClean);
    const bothNum = lhsStr !== "" && rhsClean !== "" && !Number.isNaN(lhsNum) && !Number.isNaN(rhsNum);
    switch (op) {
      case "==":
        return bothNum ? lhsNum === rhsNum : lhsStr === rhsClean;
      case "!=":
        return bothNum ? lhsNum !== rhsNum : lhsStr !== rhsClean;
      case "<=":
        return bothNum ? lhsNum <= rhsNum : lhsStr <= rhsClean;
      case ">=":
        return bothNum ? lhsNum >= rhsNum : lhsStr >= rhsClean;
      case "<":
        return bothNum ? lhsNum < rhsNum : lhsStr < rhsClean;
      case ">":
        return bothNum ? lhsNum > rhsNum : lhsStr > rhsClean;
      default:
        return true;
    }
  };

  // Split by || then && outside quoted strings.
  const splitTop = (src: string, op: string): string[] => {
    const parts: string[] = [];
    let depth = 0;
    let quote: string | null = null;
    let start = 0;
    for (let i = 0; i < src.length; i++) {
      const ch = src[i];
      if (quote) {
        if (ch === quote && src[i - 1] !== "\\") quote = null;
        continue;
      }
      if (ch === "'" || ch === '"') {
        quote = ch;
      } else if (ch === "(") {
        depth++;
      } else if (ch === ")") {
        depth = Math.max(0, depth - 1);
      } else if (depth === 0 && src.slice(i, i + op.length) === op) {
        parts.push(src.slice(start, i));
        i += op.length - 1;
        start = i + 1;
      }
    }
    parts.push(src.slice(start));
    return parts;
  };

  const orParts = splitTop(expr, "||");
  if (orParts.length > 1) {
    return orParts.some((p) => evaluateActionVisibleWhen(p, values, action, resolvedObjects));
  }
  const andParts = splitTop(expr, "&&");
  if (andParts.length > 1) {
    return andParts.every((p) => evaluateActionVisibleWhen(p, values, action, resolvedObjects));
  }
  return evalAtom(expr);
}

interface ParamOptionState {
  status: "idle" | "waiting" | "loading" | "ready";
  waitingFor?: string;
  options: Array<{ value: string; label: string }>;
}

interface SuggestedDefaultState {
  loading: boolean;
  value?: string;
  fnName: string;
}

export interface GovernedActionFormProps {
  ontology: CompiledOntology;
  session: SessionConfig;
  action: ActionType;
  initialValues?: Record<string, string>;
  paramBindings?: Record<string, string>;
  workshopVariables?: Record<string, unknown>;
  compact?: boolean;
  showCardHeader?: boolean;
  title?: string;
  onApplied?: (res: ApplyResult) => void;
  onStageToCart?: (actionType: string, parameters: Record<string, unknown>, label?: string) => void;
}

export function GovernedActionForm({
  ontology,
  session,
  action,
  initialValues,
  paramBindings,
  workshopVariables,
  compact = false,
  showCardHeader = false,
  title,
  onApplied,
  onStageToCart,
}: GovernedActionFormProps) {
  const { t } = useTranslation();
  const locale = getCurrentLocale();
  const submitAction = useRepeatableApply();

  const paramNames = useMemo(
    () => action.paramOrder ?? Object.keys(action.parameters ?? {}),
    [action],
  );

  const initialKey = useMemo(() => JSON.stringify(initialValues ?? {}), [initialValues]);

  const computeBaseValues = useCallback((): Record<string, string> => {
    const next: Record<string, string> = {};
    for (const pn of paramNames) {
      const p = action.parameters[pn];
      if (p?.default !== undefined && p?.default !== null) {
        next[pn] = typeof p.default === "object" ? JSON.stringify(p.default, null, 2) : String(p.default);
      } else if (p?.type?.kind === "objectSet") {
        const base = p.type.interface
          ? { interfaceType: p.type.interface }
          : { objectType: p.type.objectType || "" };
        next[pn] = JSON.stringify({ base }, null, 2);
      }
    }
    for (const [k, v] of Object.entries(initialValues ?? {})) {
      if (v !== undefined && v !== null) next[k] = v;
    }
    return next;
  }, [action, initialValues, paramNames]);

  const hasPreCommitWebhook = useMemo(
    () => (action.sideEffects ?? []).some((se) => (se.mode || se.webhookMode || "").toUpperCase() === "PRE_COMMIT"),
    [action],
  );

  const [values, setValues] = useState<Record<string, string>>(() => computeBaseValues());
  const touchedRef = useRef<Set<string>>(new Set());
  const [touchedVersion, setTouchedVersion] = useState(0);
  const [resolvedObjects, setResolvedObjects] = useState<Record<string, ObjectView>>({});
  const [optionStates, setOptionStates] = useState<Record<string, ParamOptionState>>({});
  const [suggestedDefaults, setSuggestedDefaults] = useState<Record<string, SuggestedDefaultState>>({});
  const [activeStepIdx, setActiveStepIdx] = useState(0);
  const [showAllSections, setShowAllSections] = useState(false);
  const [busy, setBusy] = useState(false);
  const [paramErrors, setParamErrors] = useState<Record<string, string>>({});
  const [statusMsg, setStatusMsg] = useState<{
    tone: "success" | "warning" | "danger" | "info";
    text: string;
    rawErr?: unknown;
  } | null>(null);
  const [scheduleEnabled, setScheduleEnabled] = useState(false);
  const [scheduledLocal, setScheduledLocal] = useState("");
  const [returnEdits, setReturnEdits] = useState(false);
  const [lastResult, setLastResult] = useState<ApplyResult | null>(null);

  // Reset form state when switching ActionType or explicit initialValues.
  useEffect(() => {
    touchedRef.current = new Set();
    setTouchedVersion((v) => v + 1);
    setValues(computeBaseValues());
    setResolvedObjects({});
    setOptionStates({});
    setSuggestedDefaults({});
    setActiveStepIdx(0);
    setParamErrors({});
    setStatusMsg(null);
    setLastResult(null);
  }, [action.apiName, initialKey, computeBaseValues]);

  // Sync live Workshop paramBindings (without overriding explicit initialValues or user-edited fields).
  useEffect(() => {
    if (!paramBindings || !workshopVariables) return;
    setValues((prev) => {
      let changed = false;
      const next = { ...prev };
      for (const [paramName, bindExpr] of Object.entries(paramBindings)) {
        if (touchedRef.current.has(paramName)) continue;
        if (initialValues && initialValues[paramName] !== undefined && initialValues[paramName] !== "") continue;
        const pSpec = action.parameters[paramName];
        const boundObj = boundParamObject(ontology, pSpec, bindExpr, (v) => workshopVariables[v]);
        if (pSpec && boundObj && !acceptsObjectType(ontology, pSpec.type, boundObj.type)) {
          // Never leave the previous object in the field: the user has selected another one.
          if (next[paramName]) {
            next[paramName] = "";
            changed = true;
          }
          continue;
        }
        const [varName, fieldPath] = bindExpr.replace(/^\{\{|\}\}$/g, "").replace(/^vars?\./, "").split(".");
        const raw = workshopVariables[varName];
        let resolved = "";
        if (pSpec && boundObj) {
          resolved = objectParamText(pSpec, boundObj);
        } else if (raw && typeof raw === "object" && "pk" in (raw as Record<string, unknown>)) {
          const obj = raw as ObjectView;
          resolved = !fieldPath || fieldPath === "pk" ? obj.pk : String(obj.properties?.[fieldPath] ?? "");
        } else if (raw !== null && raw !== undefined) {
          resolved = String(raw);
        }
        if (resolved && next[paramName] !== resolved) {
          next[paramName] = resolved;
          changed = true;
        }
      }
      return changed ? next : prev;
    });
  }, [action, ontology, paramBindings, workshopVariables, initialValues]);

  // Bound objects that a visible parameter does not accept; the action stays locked until the
  // selection changes or the user fills in the parameter.
  const rejectedBindings = Object.entries(paramBindings ?? {}).flatMap(([paramName, bindExpr]) => {
    const param = action.parameters[paramName];
    const obj = boundParamObject(ontology, param, bindExpr, (v) => workshopVariables?.[v]);
    if (!param || !obj || touchedRef.current.has(paramName) || initialValues?.[paramName]) return [];
    if (!evaluateActionVisibleWhen(param.visibleWhen, values, action, resolvedObjects)) return [];
    const reason = rejectedObjectReason(ontology, param, paramName, obj, t);
    return reason ? [{ paramName, reason }] : [];
  });

  // Determine which objectRef parameters are referenced via dotted property access ({{objParam.prop}} or visibleWhen objParam.prop).
  const neededObjectRefParams = useMemo(() => {
    const needed = new Set<string>();
    for (const pn of paramNames) {
      const p = action.parameters[pn];
      if (!p) continue;
      for (const fv of Object.values(p.optionsFrom?.filter ?? {})) {
        for (const ref of extractMustacheRefs(fv)) {
          if (ref.prop && ref.prop !== "pk" && action.parameters[ref.param]?.type?.kind === "objectRef") {
            needed.add(ref.param);
          }
        }
      }
      for (const fpv of Object.values(p.defaultFromFunction?.params ?? {})) {
        for (const ref of extractMustacheRefs(fpv)) {
          if (ref.prop && ref.prop !== "pk" && action.parameters[ref.param]?.type?.kind === "objectRef") {
            needed.add(ref.param);
          }
        }
      }
      if (p.visibleWhen) {
        for (const m of p.visibleWhen.matchAll(/([a-zA-Z_][a-zA-Z0-9_]*)\.[a-zA-Z_][a-zA-Z0-9_]*/g)) {
          if (action.parameters[m[1]]?.type?.kind === "objectRef") {
            needed.add(m[1]);
          }
        }
      }
    }
    return Array.from(needed).sort();
  }, [action, paramNames]);

  const neededObjSignature = useMemo(
    () => neededObjectRefParams.map((pn) => `${pn}=${values[pn] ?? ""}`).join("|"),
    [neededObjectRefParams, values],
  );

  // Fetch referenced objectRef records so {{objParam.prop}} resolves dynamically.
  useEffect(() => {
    if (neededObjectRefParams.length === 0) return;
    let cancelled = false;
    void (async () => {
      for (const pn of neededObjectRefParams) {
        const pk = (values[pn] ?? "").trim();
        const objType = action.parameters[pn]?.type?.objectType;
        if (!pk || !objType) {
          setResolvedObjects((prev) => {
            if (!prev[pn]) return prev;
            const next = { ...prev };
            delete next[pn];
            return next;
          });
          continue;
        }
        if (resolvedObjects[pn]?.pk === pk && resolvedObjects[pn]?.type === objType) continue;
        try {
          const obj = await getObject(session, objType, pk);
          if (!cancelled) {
            setResolvedObjects((prev) => ({ ...prev, [pn]: obj }));
          }
        } catch {
          if (!cancelled) {
            setResolvedObjects((prev) => {
              const next = { ...prev };
              delete next[pn];
              return next;
            });
          }
        }
      }
    })();
    return () => {
      cancelled = true;
    };
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [neededObjSignature, session.ontology, session.branch, session.scenarioId, action.apiName]);

  // Debounced cascading optionsFrom.filter fetching (250ms debounce + AbortController).
  const optionsFromParams = useMemo(
    () => paramNames.filter((pn) => Boolean(action.parameters[pn]?.optionsFrom?.objectType)),
    [action, paramNames],
  );

  const optionsDepsSignature = useMemo(() => {
    const parts: string[] = [];
    for (const pn of optionsFromParams) {
      const filter = action.parameters[pn]?.optionsFrom?.filter ?? {};
      for (const [fk, fv] of Object.entries(filter)) {
        const refs = extractMustacheRefs(fv);
        if (refs.length === 0) {
          parts.push(`${pn}.${fk}=${fv}`);
        } else {
          for (const r of refs) {
            const val = lookupPathValue(r.param, r.prop, values, resolvedObjects);
            parts.push(`${pn}.${fk}:${r.param}.${r.prop ?? ""}=${String(val ?? "")}`);
          }
        }
      }
    }
    return parts.join("|");
  }, [action, optionsFromParams, values, resolvedObjects]);

  useEffect(() => {
    if (optionsFromParams.length === 0) return;
    let cancelled = false;
    const timer = window.setTimeout(() => {
      void (async () => {
        for (const pn of optionsFromParams) {
          const p = action.parameters[pn];
          const of = p?.optionsFrom;
          if (!of?.objectType) continue;
          const targetOT = ontology.objectTypes[of.objectType];
          const clauses: Array<Record<string, unknown>> = [];
          let missingUpstreamParam: string | null = null;

          for (const [fk, fv] of Object.entries(of.filter ?? {})) {
            const refs = extractMustacheRefs(fv);
            if (refs.length === 0) {
              const propBase = targetOT?.properties?.[fk]?.type?.base;
              clauses.push({ eq: { field: fk, value: coerceParamValue(fv, propBase) ?? fv } });
              continue;
            }
            const whole = fv.trim().match(/^\{\{([^}]+)\}\}$/);
            if (whole) {
              const r = refs[0];
              const resolved = lookupPathValue(r.param, r.prop, values, resolvedObjects);
              if (resolved === undefined || resolved === null || resolved === "") {
                missingUpstreamParam = r.param;
                break;
              }
              const propBase = targetOT?.properties?.[fk]?.type?.base;
              clauses.push({
                eq: {
                  field: fk,
                  value: typeof resolved === "string" ? (coerceParamValue(resolved, propBase) ?? resolved) : resolved,
                },
              });
            } else {
              let interpolated = fv;
              for (const r of refs) {
                const resolved = lookupPathValue(r.param, r.prop, values, resolvedObjects);
                if (resolved === undefined || resolved === null || resolved === "") {
                  missingUpstreamParam = r.param;
                  break;
                }
                interpolated = interpolated.replace(r.raw, String(resolved));
              }
              if (missingUpstreamParam) break;
              clauses.push({ eq: { field: fk, value: interpolated } });
            }
          }

          if (missingUpstreamParam) {
            const upLabel = resolveLabel(action.parameters[missingUpstreamParam], locale, missingUpstreamParam);
            if (!cancelled) {
              setOptionStates((prev) => ({
                ...prev,
                [pn]: { status: "waiting", waitingFor: upLabel, options: [] },
              }));
            }
            continue;
          }

          if (!cancelled) {
            setOptionStates((prev) => ({
              ...prev,
              [pn]: { status: "loading", options: prev[pn]?.options ?? [] },
            }));
          }

          try {
            const where = clauses.length > 1 ? { and: clauses } : clauses[0];
            const page = await searchObjects(session, of.objectType, { where, pageSize: 50 }, true);
            if (cancelled) return;
            const valKey = of.valueField || targetOT?.primaryKey || "";
            const lblKey = of.labelField || targetOT?.titleProperty || valKey;
            const opts = (page.data ?? []).map((o) => ({
              value: valKey === targetOT?.primaryKey ? o.pk : String(o.properties?.[valKey] ?? o.pk),
              label: String(o.properties?.[lblKey] ?? o.pk),
            }));
            setOptionStates((prev) => ({
              ...prev,
              [pn]: { status: "ready", options: opts },
            }));
            // Clear stale cascading selection if upstream changed and current value is no longer valid.
            if (Object.keys(of.filter ?? {}).some((k) => extractMustacheRefs(of.filter![k]).length > 0)) {
              setValues((prev) => {
                const cur = prev[pn];
                if (!cur) return prev;
                if (opts.some((o) => o.value === cur)) return prev;
                return { ...prev, [pn]: "" };
              });
            }
          } catch {
            if (!cancelled) {
              setOptionStates((prev) => ({
                ...prev,
                [pn]: { status: "ready", options: [] },
              }));
            }
          }
        }
      })();
    }, 200);

    return () => {
      cancelled = true;
      window.clearTimeout(timer);
    };
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [optionsDepsSignature, action.apiName, session.ontology, session.branch, session.scenarioId, locale]);

  // Debounced read-only defaultFromFunction prefill (250ms debounce + AbortController + touchedParams guard).
  const defaultFnParams = useMemo(
    () => paramNames.filter((pn) => Boolean(action.parameters[pn]?.defaultFromFunction?.function)),
    [action, paramNames],
  );

  const defaultFnDepsSignature = useMemo(() => {
    const parts: string[] = [];
    for (const pn of defaultFnParams) {
      const dff = action.parameters[pn]?.defaultFromFunction;
      if (!dff) continue;
      for (const [fpk, fpv] of Object.entries(dff.params ?? {})) {
        const refs = extractMustacheRefs(fpv);
        if (refs.length === 0) {
          parts.push(`${pn}.${fpk}=${fpv}`);
        } else {
          for (const r of refs) {
            const val = lookupPathValue(r.param, r.prop, values, resolvedObjects);
            parts.push(`${pn}.${fpk}:${r.param}.${r.prop ?? ""}=${String(val ?? "")}`);
          }
        }
      }
    }
    return parts.join("|");
  }, [action, defaultFnParams, values, resolvedObjects]);

  useEffect(() => {
    if (defaultFnParams.length === 0) return;
    const ac = new AbortController();
    const timer = window.setTimeout(() => {
      for (const pn of defaultFnParams) {
        const dff = action.parameters[pn]?.defaultFromFunction;
        if (!dff?.function) continue;
        const fnSpec = ontology.functionTypes?.[dff.function];
        if (!fnSpec) continue;

        const fnPayload: Record<string, unknown> = {};
        let missingRequired = false;

        for (const [fpk, fpv] of Object.entries(dff.params ?? {})) {
          const refs = extractMustacheRefs(fpv);
          let resolved: unknown = fpv;
          if (refs.length > 0) {
            const whole = fpv.trim().match(/^\{\{([^}]+)\}\}$/);
            if (whole) {
              resolved = lookupPathValue(refs[0].param, refs[0].prop, values, resolvedObjects);
            } else {
              let str = fpv;
              let missing = false;
              for (const r of refs) {
                const rv = lookupPathValue(r.param, r.prop, values, resolvedObjects);
                if (rv === undefined || rv === null || rv === "") {
                  missing = true;
                  break;
                }
                str = str.replace(r.raw, String(rv));
              }
              resolved = missing ? undefined : str;
            }
          }
          if (resolved === undefined || resolved === null || resolved === "") {
            if (fnSpec.parameters?.[fpk]?.required) {
              missingRequired = true;
              break;
            }
            continue;
          }
          const targetFnParam = fnSpec.parameters?.[fpk];
          if (targetFnParam?.type?.kind === "value" && typeof resolved === "string") {
            fnPayload[fpk] = coerceParamValue(resolved, targetFnParam.type.value?.base) ?? resolved;
          } else {
            fnPayload[fpk] = resolved;
          }
        }

        if (!missingRequired) {
          for (const [reqName, fp] of Object.entries(fnSpec.parameters ?? {})) {
            if (fp.required && fp.default === undefined && fnPayload[reqName] === undefined) {
              missingRequired = true;
              break;
            }
          }
        }
        if (missingRequired) continue;

        setSuggestedDefaults((prev) => ({
          ...prev,
          [pn]: { loading: true, value: prev[pn]?.value, fnName: dff.function },
        }));

        const promise =
          fnSpec.kind === "llm"
            ? executeLogicFunction(session, dff.function, fnPayload, { signal: ac.signal }).then((r) => r.result.output)
            : executeFunction(session, dff.function, fnPayload, { signal: ac.signal }).then((r) => r.output);

        promise
          .then((rawOut) => {
            if (ac.signal.aborted) return;
            const extracted = extractStructField(rawOut, dff.field);
            if (extracted === undefined || extracted === null) {
              setSuggestedDefaults((prev) => ({
                ...prev,
                [pn]: { loading: false, fnName: dff.function },
              }));
              return;
            }
            const formatted = typeof extracted === "object" ? JSON.stringify(extracted) : String(extracted);
            setSuggestedDefaults((prev) => ({
              ...prev,
              [pn]: { loading: false, value: formatted, fnName: dff.function },
            }));
            if (!touchedRef.current.has(pn)) {
              setValues((prev) => (prev[pn] === formatted ? prev : { ...prev, [pn]: formatted }));
            }
          })
          .catch(() => {
            if (ac.signal.aborted) return;
            setSuggestedDefaults((prev) => ({
              ...prev,
              [pn]: { loading: false, value: prev[pn]?.value, fnName: dff.function },
            }));
          });
      }
    }, 250);

    return () => {
      window.clearTimeout(timer);
      ac.abort();
    };
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [defaultFnDepsSignature, action.apiName, session.ontology, session.branch, session.scenarioId]);

  const clearParamError = (pn: string) => {
    setParamErrors((prev) => {
      if (!(pn in prev)) return prev;
      const next = { ...prev };
      delete next[pn];
      return next;
    });
  };

  const extractParamErrors = (err: unknown): Record<string, string> => {
    if (!(err instanceof ApiError) || !err.details) return {};
    const out: Record<string, string> = {};
    const direct = err.details.parameterErrors;
    if (direct && typeof direct === "object" && !Array.isArray(direct)) {
      for (const [k, v] of Object.entries(direct as Record<string, unknown>)) {
        if (typeof v === "string" && v.trim()) out[k] = v;
      }
    }
    const criteria = err.details.criteria;
    if (Array.isArray(criteria)) {
      for (const c of criteria) {
        const pe = (c as { parameterErrors?: Record<string, unknown> })?.parameterErrors;
        if (pe && typeof pe === "object") {
          for (const [k, v] of Object.entries(pe)) {
            if (!out[k] && typeof v === "string" && v.trim()) out[k] = v;
          }
        }
      }
    }
    return out;
  };

  const handleUserChange = (pn: string, nextVal: string) => {
    touchedRef.current.add(pn);
    setTouchedVersion((v) => v + 1);
    clearParamError(pn);
    setValues((prev) => ({ ...prev, [pn]: nextVal }));
  };

  const applySuggested = (pn: string, suggestedVal: string) => {
    touchedRef.current.delete(pn);
    setTouchedVersion((v) => v + 1);
    clearParamError(pn);
    setValues((prev) => ({ ...prev, [pn]: suggestedVal }));
  };

  // Compute effective form sections (declared sections + trailing ungrouped params if any).
  const effectiveSections = useMemo<ActionFormSection[]>(() => {
    const declared = action.sections ?? [];
    if (declared.length === 0) return [];
    const placed = new Set<string>();
    const out: ActionFormSection[] = [];
    for (const sec of declared) {
      const visParams = sec.parameters.filter((pn) => {
        placed.add(pn);
        const p = action.parameters[pn];
        return Boolean(p) && evaluateActionVisibleWhen(p.visibleWhen, values, action, resolvedObjects);
      });
      if (visParams.length > 0) {
        out.push({ ...sec, parameters: visParams });
      }
    }
    const remaining = paramNames.filter((pn) => {
      if (placed.has(pn)) return false;
      const p = action.parameters[pn];
      return Boolean(p) && evaluateActionVisibleWhen(p.visibleWhen, values, action, resolvedObjects);
    });
    if (remaining.length > 0) {
      out.push({
        id: "_other",
        title: t("actionForm.otherFieldsSection"),
        parameters: remaining,
      });
    }
    return out;
  }, [action, paramNames, values, resolvedObjects, t]);

  const safeStepIdx = Math.min(activeStepIdx, Math.max(0, effectiveSections.length - 1));

  const buildPayload = () => {
    const out: Record<string, unknown> = {};
    for (const pn of paramNames) {
      const p = action.parameters[pn];
      if (!p || !evaluateActionVisibleWhen(p.visibleWhen, values, action, resolvedObjects)) continue;
      const raw = values[pn] ?? "";
      if (raw === "") continue;
      const kind = p.type.kind;
      if (kind === "primitive" || kind === "scalar") {
        const coerced = coerceParamValue(raw, p.type.base);
        if (coerced !== undefined) out[pn] = coerced;
      } else if (kind === "objectRef" && p.type.interface) {
        const trimmed = raw.trim();
        if (trimmed.startsWith("{")) {
          try {
            out[pn] = JSON.parse(trimmed);
          } catch {
            out[pn] = trimmed;
          }
        } else if (trimmed.includes(":")) {
          const idx = trimmed.indexOf(":");
          const objectType = trimmed.slice(0, idx).trim();
          const primaryKey = trimmed.slice(idx + 1).trim();
          out[pn] = { objectType, primaryKey, type: objectType, pk: primaryKey };
        } else {
          out[pn] = raw;
        }
      } else if (kind === "objectSet") {
        try {
          const parsed = JSON.parse(raw);
          if (!parsed || typeof parsed !== "object" || Array.isArray(parsed)) {
            throw new Error("not-object");
          }
          out[pn] = parsed;
        } catch {
          throw new Error(t("kineticOps.objectSetInvalidJson", { param: pn }));
        }
      } else {
        out[pn] = raw;
      }
    }
    return out;
  };

  const handleValidate = async () => {
    setBusy(true);
    setStatusMsg(null);
    setParamErrors({});
    try {
      const res = await validateAction(session, action.apiName, buildPayload());
      const passed = res.validation?.result === "VALID" || res.status === "VALID";
      if (passed) {
        setParamErrors({});
        setStatusMsg({ tone: "info", text: t("actionForm.validatePassed") });
      } else {
        const pe: Record<string, string> = { ...(res.validation?.parameterErrors ?? {}) };
        for (const c of res.validation?.criteria ?? []) {
          for (const [k, v] of Object.entries(c.parameterErrors ?? {})) {
            if (!pe[k] && v) pe[k] = v;
          }
        }
        setParamErrors(pe);
        const failedMsgs = (res.validation?.criteria ?? [])
          .filter((c) => !c.passed)
          .map((c) => c.message || `criteria[${c.index}]`);
        setStatusMsg({
          tone: "warning",
          text: failedMsgs.join("; ") || t("actionForm.validateFailed"),
        });
      }
    } catch (e) {
      const pe = extractParamErrors(e);
      if (Object.keys(pe).length > 0) setParamErrors(pe);
      const text =
        e instanceof ApiError && e.errorCode === "VALIDATION_FUNCTION_UNAVAILABLE"
          ? t("actionForm.validationFunctionUnavailable")
          : translateApiError(e, t);
      setStatusMsg({ tone: "danger", text, rawErr: e });
    } finally {
      setBusy(false);
    }
  };

  const handleApply = async () => {
    setBusy(true);
    setStatusMsg(null);
    setParamErrors({});
    try {
      let scheduledAtISO: string | undefined;
      if (scheduleEnabled && !session.scenarioId) {
        const parsed = scheduledLocal ? new Date(scheduledLocal) : null;
        if (!parsed || Number.isNaN(parsed.getTime()) || parsed.getTime() <= Date.now()) {
          setStatusMsg({ tone: "warning", text: t("scheduledActions.invalidTime") });
          setBusy(false);
          return;
        }
        scheduledAtISO = parsed.toISOString();
      }
      const res = await submitAction(session, action.apiName, buildPayload(), {
        ...(scheduledAtISO ? { scheduledAt: scheduledAtISO } : {}),
        ...(returnEdits ? { returnEdits: true } : {}),
      });
      setParamErrors({});
      setLastResult(res);
      if (res.status === "PENDING_APPROVAL" && res.scheduledActionId) {
        setStatusMsg({
          tone: "warning",
          text: t("scheduledActions.scheduledPendingApproval", {
            approvalId: res.approvalId || "pending",
            id: res.scheduledActionId,
          }),
        });
      } else if (res.status === "PENDING_APPROVAL") {
        setStatusMsg({
          tone: "warning",
          text: t("actionForm.applyPendingApproval", { id: res.approvalId || res.actionRid || "pending" }),
        });
      } else if (res.status === "SCHEDULED") {
        setStatusMsg({
          tone: "success",
          text: t("scheduledActions.scheduledSuccess", {
            id: res.scheduledActionId || "scheduled",
            time: res.scheduledAt ? new Date(res.scheduledAt).toLocaleString(locale) : scheduledLocal,
          }),
        });
      } else {
        setStatusMsg({
          tone: "success",
          text: compact
            ? t("explorer.actionApplied", { id: res.actionRid || res.status || "OK" })
            : t("actionForm.applyCommitted", { id: res.actionRid || res.status || "OK" }),
        });
      }
      onApplied?.(res);
    } catch (e) {
      const pe = extractParamErrors(e);
      if (Object.keys(pe).length > 0) setParamErrors(pe);
      const text =
        e instanceof ApiError && e.errorCode === "VALIDATION_FUNCTION_UNAVAILABLE"
          ? t("actionForm.validationFunctionUnavailable")
          : translateApiError(e, t);
      setStatusMsg({ tone: "danger", text, rawErr: e });
    } finally {
      setBusy(false);
    }
  };

  const renderField = (pn: string) => {
    const p = action.parameters[pn];
    if (!p || !evaluateActionVisibleWhen(p.visibleWhen, values, action, resolvedObjects)) return null;
    const boundVar = paramBindings?.[pn];
    const enumVals = enumOptionsForParam(p, ontology);
    const optState = optionStates[pn];
    const suggested = suggestedDefaults[pn];
    const isTouched = touchedVersion >= 0 && touchedRef.current.has(pn);
    const hasOptionsFrom = Boolean(p.optionsFrom?.objectType);
    const fieldErr = paramErrors[pn];
    const errStyle = fieldErr ? { borderColor: "var(--danger)" } : undefined;
    const isNumeric =
      (p.type.kind === "primitive" || p.type.kind === "scalar") &&
      (p.type.base === "integer" || p.type.base === "long" || p.type.base === "double" || p.type.base === "decimal");
    const isComplexSpatial =
      (p.type.kind === "primitive" || p.type.kind === "scalar") && isComplexOrSpatialBase(p.type.base);
    const spanWide = !compact && (isComplexSpatial || p.type.kind === "objectSet");

    const parsedStructVal = (() => {
      if (p.type.base !== "struct") return {};
      try {
        const parsed = values[pn] ? JSON.parse(values[pn]) : {};
        return parsed && typeof parsed === "object" && !Array.isArray(parsed)
          ? (parsed as Record<string, unknown>)
          : {};
      } catch {
        return {};
      }
    })();

    const parsedArrayVal = (() => {
      if (p.type.base !== "array") return [];
      try {
        const parsed = values[pn] ? JSON.parse(values[pn]) : [];
        return Array.isArray(parsed) ? parsed : [];
      } catch {
        return [];
      }
    })();

    const parsedGeoPointVal = (() => {
      if (p.type.base !== "geopoint") return null;
      try {
        const parsed = values[pn] ? JSON.parse(values[pn]) : null;
        return parsed && typeof parsed === "object" && !Array.isArray(parsed)
          ? (parsed as { lat?: number; lon?: number })
          : null;
      } catch {
        return null;
      }
    })();

    const typeLabel =
      p.type.kind === "primitive" || p.type.kind === "scalar"
        ? p.type.base === "array" && p.type.elem
          ? `array<${p.type.elem.base}>`
          : p.type.base
        : p.type.objectType || p.type.interface || p.type.kind;

    return (
      <div
        key={pn}
        className={`flex flex-col gap-1 min-w-0 ${spanWide ? "md:col-span-2" : ""}`}
        data-testid={`action-field-${action.apiName}-${pn}`}
      >
        <div className="flex items-center justify-between gap-1 flex-wrap min-w-0">
          <FieldLabel required={p.required}>
            <span>{resolveLabel(p, locale, pn)}</span>{" "}
            <span className="font-mono-num font-normal opacity-70 text-[10.5px]">({typeLabel})</span>
          </FieldLabel>
          {boundVar && (
            <Badge tone="ai" mono className="text-[10px] max-w-full truncate">
              ← {boundVar}
            </Badge>
          )}
        </div>

        {p.type.kind === "objectSet" ? (
          <div className="flex flex-col gap-1">
            <Textarea
              rows={4}
              value={values[pn] ?? ""}
              onChange={(e) => handleUserChange(pn, e.target.value)}
              className="w-full text-[11.5px] font-mono-num"
              style={errStyle}
              aria-invalid={Boolean(fieldErr)}
              data-testid={`action-param-${action.apiName}-${pn}`}
              placeholder={`{"base":{"${p.type.interface ? "interfaceType" : "objectType"}":"${p.type.interface || p.type.objectType || ""}"}}`}
            />
            <div className="text-[10.5px]" style={{ color: "var(--text-muted)" }}>
              {t("kineticOps.objectSetHint")}
            </div>
          </div>
        ) : p.type.base === "struct" && p.fields && Object.keys(p.fields).length > 0 ? (
          <StructParamEditor
            path={pn}
            fields={p.fields}
            fieldOrder={p.fieldOrder}
            value={parsedStructVal}
            onChange={(nextObj) =>
              handleUserChange(pn, Object.keys(nextObj).length > 0 ? JSON.stringify(nextObj) : "")
            }
            hasError={Boolean(fieldErr)}
          />
        ) : p.type.base === "array" ? (
          <ArrayParamEditor
            path={pn}
            elemType={p.type.elem ?? { base: "string" }}
            elemFields={p.fields}
            elemFieldOrder={p.fieldOrder}
            value={parsedArrayVal}
            onChange={(nextArr) =>
              handleUserChange(pn, nextArr.length > 0 ? JSON.stringify(nextArr) : "")
            }
            hasError={Boolean(fieldErr)}
          />
        ) : p.type.base === "geopoint" ? (
          <GeoPointParamPicker
            path={pn}
            value={parsedGeoPointVal}
            onChange={(nextPt) => handleUserChange(pn, nextPt ? JSON.stringify(nextPt) : "")}
            hasError={Boolean(fieldErr)}
          />
        ) : p.type.base === "geoshape" ? (
          <GeoShapeParamEditor
            path={pn}
            rawValue={values[pn] ?? ""}
            onChangeRaw={(nextRaw) => handleUserChange(pn, nextRaw)}
            hasError={Boolean(fieldErr)}
          />
        ) : p.type.base === "mediaReference" ? (
          <Input
            type="text"
            value={values[pn] ?? ""}
            onChange={(e) => handleUserChange(pn, e.target.value)}
            className="w-full h-8 text-[12px] font-mono-num"
            style={errStyle}
            aria-invalid={Boolean(fieldErr)}
            data-testid={`action-param-${action.apiName}-${pn}`}
            placeholder='{"mediaSet":"maintenance_manuals","documentId":"doc_...","page":1}'
          />
        ) : enumVals && enumVals.length > 0 ? (
          <Select
            value={values[pn] ?? ""}
            onChange={(e) => handleUserChange(pn, e.target.value)}
            className="w-full h-8 text-[12px]"
            style={errStyle}
            aria-invalid={Boolean(fieldErr)}
            data-testid={`action-param-${action.apiName}-${pn}`}
          >
            <option value="">{t("actionForm.selectPlaceholder")}</option>
            {enumVals.map((ev) => (
              <option key={ev} value={ev}>
                {resolveEnumLabel(ev, undefined, ontology, locale).label} ({ev})
              </option>
            ))}
          </Select>
        ) : hasOptionsFrom && (optState?.status === "waiting" || optState?.status === "loading" || (optState?.options?.length ?? 0) > 0) ? (
          <Select
            value={values[pn] ?? ""}
            disabled={optState?.status === "waiting" || optState?.status === "loading"}
            onChange={(e) => handleUserChange(pn, e.target.value)}
            className="w-full h-8 text-[12px]"
            style={errStyle}
            aria-invalid={Boolean(fieldErr)}
            data-testid={`action-param-${action.apiName}-${pn}`}
          >
            <option value="">
              {optState?.status === "waiting"
                ? t("actionForm.waitingUpstreamOption", { upstream: optState.waitingFor })
                : optState?.status === "loading"
                  ? t("actionForm.loadingOptions")
                  : t("actionForm.selectPlaceholder")}
            </option>
            {(optState?.options ?? []).map((opt) => (
              <option key={opt.value} value={opt.value}>
                {opt.label === opt.value ? opt.value : `${opt.label} (${opt.value})`}
              </option>
            ))}
          </Select>
        ) : p.type.kind === "objectRef" && p.type.objectType ? (
          <ObjectRefSuggestInput
            session={session}
            actionApiName={action.apiName}
            paramName={pn}
            objectType={p.type.objectType}
            value={values[pn] ?? ""}
            onChange={(val) => handleUserChange(pn, val)}
            hasError={Boolean(fieldErr)}
            errStyle={errStyle}
            placeholder={
              p.default !== undefined && p.default !== null
                ? String(p.default)
                : `<${p.type.objectType} PK>`
            }
          />
        ) : (
          <Input
            type={isNumeric ? "number" : "text"}
            value={values[pn] ?? ""}
            onChange={(e) => handleUserChange(pn, e.target.value)}
            className="w-full h-8 text-[12px] font-mono-num"
            style={errStyle}
            aria-invalid={Boolean(fieldErr)}
            data-testid={`action-param-${action.apiName}-${pn}`}
            placeholder={
              hasOptionsFrom && optState?.status === "ready" && optState.options.length === 0
                ? t("actionForm.noCascadingOptions")
                : p.default !== undefined && p.default !== null
                  ? String(p.default)
                  : p.type.objectType
                    ? `<${p.type.objectType} PK>`
                    : !p.required
                      ? t("actionForm.autoHint")
                      : ""
            }
          />
        )}

        {fieldErr && (
          <div
            className="text-[11px] leading-snug break-words"
            style={{ color: "var(--danger-text)" }}
            role="alert"
            data-testid={`param-error-${pn}`}
          >
            {fieldErr}
          </div>
        )}

        {suggested?.loading && (
          <div className="text-[11px] flex items-center gap-1" style={{ color: "var(--accent)" }}>
            <Sparkles size={10} className="shrink-0" />
            <span className="break-words">{t("actionForm.computingDefault")}</span>
          </div>
        )}

        {!suggested?.loading && suggested?.value !== undefined && !isTouched && values[pn] === suggested.value && (
          <div className="pt-0.5" data-testid={`action-default-fn-badge-${pn}`}>
            <span
              className="inline-flex items-center gap-1 rounded-md border px-2 py-0.5 text-[11px] leading-snug max-w-full break-words"
              style={{
                background: "var(--ai-soft)",
                color: "var(--ai-text)",
                borderColor: "var(--ai-border)",
              }}
            >
              <Sparkles size={10} className="shrink-0" />
              <span>{t("actionForm.suggestedByFunction", { fn: suggested.fnName })}</span>
            </span>
          </div>
        )}

        {!suggested?.loading && suggested?.value !== undefined && isTouched && values[pn] !== suggested.value && (
          <div className="flex justify-end">
            <button
              type="button"
              onClick={() => applySuggested(pn, suggested.value!)}
              data-testid={`action-apply-suggested-${pn}`}
              className="inline-flex items-center gap-1 text-[11px] hover:underline cursor-pointer"
              style={{ color: "var(--accent)" }}
            >
              <RotateCcw size={10} />
              {t("actionForm.applySuggestedBtn", { value: suggested.value })}
            </button>
          </div>
        )}
      </div>
    );
  };

  const gridCls = compact ? "grid grid-cols-1 gap-3" : "grid grid-cols-1 md:grid-cols-2 gap-3";

  const formBody = (
    <div className="flex flex-col gap-3" data-testid={`governed-action-form-${action.apiName}`}>
      {action.sourceOntology && (
        <div className="flex flex-wrap items-center gap-1.5" data-testid="federated-action-provider-badge">
          <Badge tone="ai" mono>
            <Globe2 size={11} />{" "}
            {t("kineticFederationAndParams.federatedProviderBadge", {
              ontology: action.sourceOntology,
              remote: action.remoteApiName || action.apiName,
            })}
          </Badge>
        </div>
      )}
      {hasPreCommitWebhook && (
        <div className="flex flex-wrap items-center gap-1.5" data-testid={`action-precommit-badge-${action.apiName}`}>
          <Badge tone="amber" mono>
            {t("kineticOps.preCommitBadge")}
          </Badge>
          {session.scenarioId && (
            <Badge tone="ai" mono>
              {t("kineticOps.simulatedWebhookBadge")}
            </Badge>
          )}
        </div>
      )}
      {action.approval && action.approval.stages?.length > 0 && (
        <Callout tone="info">
          {action.approval.when
            ? t("actionForm.approvalPolicyNoticeWhen", {
                stages: action.approval.stages.length,
                when: action.approval.when,
              })
            : t("actionForm.approvalPolicyNotice", { stages: action.approval.stages.length })}
        </Callout>
      )}

      {effectiveSections.length > 0 ? (
        <div className="flex flex-col gap-3" data-testid={`action-sections-${action.apiName}`}>
          <div className="flex items-center justify-between gap-2 flex-wrap">
            <div className="flex items-center gap-1.5 flex-wrap">
              {effectiveSections.map((sec, idx) => {
                const isActive = !showAllSections && idx === safeStepIdx;
                return (
                  <button
                    key={sec.id}
                    type="button"
                    data-testid={`action-section-pill-${sec.id}`}
                    onClick={() => {
                      setShowAllSections(false);
                      setActiveStepIdx(idx);
                    }}
                    className="inline-flex items-center gap-1.5 rounded-lg border px-2.5 py-1 text-[12px] font-medium transition-colors cursor-pointer"
                    style={
                      isActive
                        ? { background: "var(--accent)", borderColor: "var(--accent)", color: "#fff" }
                        : {
                            background: "var(--bg-surface)",
                            borderColor: "var(--border-subtle)",
                            color: "var(--text-secondary)",
                          }
                    }
                  >
                    <span className="font-mono-num text-[11px] opacity-85">{idx + 1}.</span>
                    <span>{localizeMap(sec.i18n, sec.title, locale)}</span>
                  </button>
                );
              })}
            </div>
            {effectiveSections.length > 1 && (
              <Button
                size="xs"
                variant="ghost"
                icon={<Layers size={11} />}
                onClick={() => setShowAllSections((v) => !v)}
                data-testid={`action-sections-toggle-${action.apiName}`}
              >
                {showAllSections ? t("actionForm.btnShowSteppedSections") : t("actionForm.btnShowAllSections")}
              </Button>
            )}
          </div>

          {(showAllSections ? effectiveSections : [effectiveSections[safeStepIdx]]).map((sec) => {
            const desc = localizeDescMap(sec.i18n, sec.description, locale);
            return (
              <div
                key={sec.id}
                data-testid={`action-section-panel-${sec.id}`}
                className="rounded-lg border p-3 flex flex-col gap-2.5"
                style={{ background: "var(--bg-surface)", borderColor: "var(--border-subtle)" }}
              >
                <div>
                  <div className="text-[12.5px] font-semibold" style={{ color: "var(--text-primary)" }}>
                    {localizeMap(sec.i18n, sec.title, locale)}
                  </div>
                  {desc && (
                    <div className="text-[11.5px] mt-0.5" style={{ color: "var(--text-muted)" }}>
                      {desc}
                    </div>
                  )}
                </div>
                <div className={gridCls}>{sec.parameters.map(renderField)}</div>
              </div>
            );
          })}

          {!showAllSections && effectiveSections.length > 1 && (
            <div className="flex items-center justify-between gap-2">
              <span className="text-[11.5px] font-mono-num" style={{ color: "var(--text-muted)" }}>
                {t("actionForm.stepProgress", { current: safeStepIdx + 1, total: effectiveSections.length })}
              </span>
              <div className="flex items-center gap-1.5">
                <Button
                  size="xs"
                  icon={<ChevronLeft size={12} />}
                  disabled={safeStepIdx === 0}
                  onClick={() => setActiveStepIdx((i) => Math.max(0, i - 1))}
                  data-testid="action-section-prev"
                >
                  {t("actionForm.btnPrevStep")}
                </Button>
                <Button
                  size="xs"
                  disabled={safeStepIdx >= effectiveSections.length - 1}
                  onClick={() => setActiveStepIdx((i) => Math.min(effectiveSections.length - 1, i + 1))}
                  data-testid="action-section-next"
                >
                  {t("actionForm.btnNextStep")} <ChevronRight size={12} />
                </Button>
              </div>
            </div>
          )}
        </div>
      ) : (
        <div className={gridCls}>{paramNames.map(renderField)}</div>
      )}

      {!session.scenarioId && (
        <div
          className="rounded-lg border px-3 py-2 flex flex-col gap-2"
          style={{ borderColor: "var(--border-subtle)", background: "var(--bg-subtle)" }}
          data-testid={`action-schedule-box-${action.apiName}`}
        >
          <label className="inline-flex items-center gap-2 text-[12px] font-medium cursor-pointer select-none" style={{ color: "var(--text-secondary)" }}>
            <input
              type="checkbox"
              checked={scheduleEnabled}
              onChange={(e) => {
                const next = e.target.checked;
                setScheduleEnabled(next);
                if (next && !scheduledLocal) {
                  const dt = new Date(Date.now() + 30 * 60 * 1000);
                  const pad = (n: number) => String(n).padStart(2, "0");
                  setScheduledLocal(`${dt.getFullYear()}-${pad(dt.getMonth() + 1)}-${pad(dt.getDate())}T${pad(dt.getHours())}:${pad(dt.getMinutes())}`);
                }
              }}
              data-testid={`action-schedule-toggle-${action.apiName}`}
            />
            <Clock size={12} style={{ color: "var(--accent)" }} />
            <span>{t("scheduledActions.toggleLabel")}</span>
          </label>
          {scheduleEnabled && (
            <div className="flex flex-col gap-1">
              <FieldLabel>{t("scheduledActions.timeLabel")}</FieldLabel>
              <Input
                type="datetime-local"
                className="w-full font-mono-num"
                value={scheduledLocal}
                onChange={(e) => setScheduledLocal(e.target.value)}
                data-testid={`action-schedule-input-${action.apiName}`}
              />
              <div className="text-[11px]" style={{ color: "var(--text-muted)" }}>
                {t("scheduledActions.timeHint")}
              </div>
            </div>
          )}
        </div>
      )}

      <div
        className="rounded-lg border px-3 py-2 flex items-center justify-between gap-2 flex-wrap"
        style={{ borderColor: "var(--border-subtle)", background: "var(--bg-subtle)" }}
      >
        <label className="inline-flex items-center gap-2 text-[12px] font-medium cursor-pointer select-none" style={{ color: "var(--text-secondary)" }}>
          <input
            type="checkbox"
            checked={returnEdits}
            onChange={(e) => setReturnEdits(e.target.checked)}
            data-testid={`action-return-edits-toggle-${action.apiName}`}
          />
          <span>{t("kineticOps.returnEditsLabel")}</span>
        </label>
        {lastResult?.simulatedWebhook && (
          <Badge tone="ai" mono data-testid={`action-simulated-webhook-${action.apiName}`}>
            {t("kineticOps.simulatedWebhookBadge")}
          </Badge>
        )}
      </div>

      {lastResult && (returnEdits || (lastResult.createdObjects?.length ?? 0) > 0 || (lastResult.modifiedObjects?.length ?? 0) > 0 || (lastResult.deletedObjectKeys?.length ?? 0) > 0 || (lastResult.hiddenEditCount ?? 0) > 0) && (
        <div
          className="rounded-lg border p-3 flex flex-col gap-2"
          style={{ borderColor: "var(--border-subtle)", background: "var(--bg-subtle)" }}
          data-testid={`action-returned-edits-${action.apiName}`}
        >
          <div className="flex items-center justify-between gap-2 flex-wrap">
            <strong className="text-[12px]">{t("kineticOps.returnEditsTitle")}</strong>
            <div className="flex items-center gap-1.5 flex-wrap">
              <Badge tone="green" mono>
                {t("kineticOps.returnEditsCreated", { count: lastResult.createdObjects?.length ?? 0 })}
              </Badge>
              <Badge tone="blue" mono>
                {t("kineticOps.returnEditsModified", { count: lastResult.modifiedObjects?.length ?? 0 })}
              </Badge>
              <Badge tone="red" mono>
                {t("kineticOps.returnEditsDeleted", { count: lastResult.deletedObjectKeys?.length ?? 0 })}
              </Badge>
              {(lastResult.hiddenEditCount ?? 0) > 0 && (
                <Badge tone="amber" mono>
                  {t("kineticOps.returnEditsHidden", { count: lastResult.hiddenEditCount })}
                </Badge>
              )}
            </div>
          </div>
          {[...(lastResult.createdObjects ?? []), ...(lastResult.modifiedObjects ?? [])].slice(0, 6).map((obj) => (
            <div
              key={`${obj.type}:${obj.pk}`}
              className="rounded-md border px-2.5 py-1.5 text-[11px] font-mono-num flex flex-col gap-1"
              style={{ borderColor: "var(--border-subtle)", background: "var(--bg-surface)" }}
            >
              <div className="flex items-center justify-between gap-2 flex-wrap">
                <strong>{obj.type}/{obj.pk} (v{obj.version})</strong>
                {obj.__redacted && obj.__redacted.length > 0 && (
                  <Badge tone="amber" mono>
                    {t("kineticOps.returnEditsRedacted", { fields: obj.__redacted.join(", ") })}
                  </Badge>
                )}
              </div>
              <div className="truncate" style={{ color: "var(--text-secondary)" }}>
                {JSON.stringify(obj.properties)}
              </div>
            </div>
          ))}
        </div>
      )}

      {rejectedBindings.map(({ paramName, reason }) => (
        <div key={paramName} data-testid={`action-binding-rejected-${paramName}`}>
          <Callout tone="warning">{reason}</Callout>
        </div>
      ))}

      {statusMsg && (
        <>
          <Callout tone={statusMsg.tone}>{statusMsg.text}</Callout>
          {statusMsg.rawErr ? <MissingMarkingCallout session={session} error={statusMsg.rawErr} /> : null}
        </>
      )}

      <div className="flex flex-wrap items-center justify-between gap-2 pt-1">
        {!compact && (
          <div className="text-[11.5px] truncate flex-1 min-w-0" style={{ color: "var(--text-muted)" }}>
            {resolveLabel(action, locale, action.apiName)}
            {localizeDescMap(action.i18n, action.description, locale)
              ? ` · ${localizeDescMap(action.i18n, action.description, locale)}`
              : ""}
          </div>
        )}
        <div className={`flex items-center gap-2 ${compact ? "w-full" : ""}`}>
          <Button
            size="sm"
            icon={<CheckCircle2 size={13} />}
            loading={busy}
            disabled={rejectedBindings.length > 0}
            className={compact ? "flex-1" : ""}
            onClick={() => void handleValidate()}
            data-testid={`action-validate-${action.apiName}`}
          >
            {compact ? t("explorer.btnValidate") : t("actionForm.btnValidateDryRun")}
          </Button>
          {onStageToCart && (
            <Button
              size="sm"
              variant="default"
              icon={<ShoppingCart size={13} />}
              disabled={busy || rejectedBindings.length > 0}
              onClick={() => onStageToCart(action.apiName, buildPayload(), resolveLabel(action, locale, action.apiName))}
              data-testid={`action-stage-cart-${action.apiName}`}
            >
              {t("viewsDossiersWorkshop.actionCartAddBtn")}
            </Button>
          )}
          <Button
            size="sm"
            variant="primary"
            icon={<Play size={13} />}
            loading={busy}
            disabled={rejectedBindings.length > 0}
            className={compact ? "flex-1" : ""}
            onClick={() => void handleApply()}
            data-testid={`action-apply-${action.apiName}`}
          >
            {scheduleEnabled && !session.scenarioId
              ? t("scheduledActions.btnSchedule")
              : compact
                ? session.scenarioId
                  ? t("explorer.btnApplyScenario")
                  : t("explorer.btnApplyMain")
                : session.scenarioId
                  ? t("actionForm.btnExecuteScenario")
                  : t("actionForm.btnExecuteMain")}
          </Button>
        </div>
      </div>
    </div>
  );

  if (!showCardHeader) {
    return formBody;
  }

  return (
    <Card data-testid={`workshop-action-${action.apiName}`}>
      <CardHeader
        title={
          <span className="flex items-center gap-1.5">
            <Sparkles size={14} style={{ color: "var(--accent)" }} />
            {title || resolveLabel(action, locale, action.apiName)}
          </span>
        }
        action={
          <div className="flex items-center gap-1.5 flex-wrap">
            <Badge tone="blue" mono>
              {action.apiName}
            </Badge>
            {action.approval?.stages?.length ? (
              <Badge tone="amber">
                {t("actionForm.approvalStagesBadge", { stages: action.approval.stages.length })}
              </Badge>
            ) : null}
          </div>
        }
      />
      <CardBody>{formBody}</CardBody>
    </Card>
  );
}

interface ObjectRefSuggestInputProps {
  session: SessionConfig;
  actionApiName: string;
  paramName: string;
  objectType: string;
  value: string;
  onChange: (val: string) => void;
  hasError: boolean;
  errStyle?: React.CSSProperties;
  placeholder?: string;
}

function ObjectRefSuggestInput({
  session,
  actionApiName,
  paramName,
  objectType,
  value,
  onChange,
  hasError,
  errStyle,
  placeholder,
}: ObjectRefSuggestInputProps) {
  const { t } = useTranslation();
  const [open, setOpen] = useState(false);
  const [loading, setLoading] = useState(false);
  const [items, setItems] = useState<ObjectSuggestion[]>([]);

  useEffect(() => {
    if (!open) return;
    let cancelled = false;
    const timer = window.setTimeout(() => {
      setLoading(true);
      void suggestObjectsOfType(session, objectType, {
        prefix: value.trim(),
        fuzzy: true,
        limit: 8,
      })
        .then((res) => {
          if (!cancelled) setItems(res.suggestions ?? []);
        })
        .catch(() => {
          if (!cancelled) setItems([]);
        })
        .finally(() => {
          if (!cancelled) setLoading(false);
        });
    }, 150);
    return () => {
      cancelled = true;
      window.clearTimeout(timer);
    };
  }, [open, value, objectType, session.ontology, session.branch, session.scenarioId, session.token, session.actor]);

  return (
    <div className="relative">
      <Input
        type="text"
        value={value}
        onFocus={() => setOpen(true)}
        onBlur={() => window.setTimeout(() => setOpen(false), 160)}
        onChange={(e) => {
          onChange(e.target.value);
          setOpen(true);
        }}
        className="w-full h-8 text-[12px] font-mono-num"
        style={errStyle}
        aria-invalid={hasError}
        data-testid={`action-param-${actionApiName}-${paramName}`}
        placeholder={placeholder || t("timeseriesSpatialSuggestExports.suggestPlaceholder")}
      />
      {open && (
        <div
          className="absolute left-0 right-0 z-30 mt-1 max-h-56 overflow-y-auto rounded-lg border shadow-lg p-1 flex flex-col gap-0.5"
          style={{
            background: "var(--bg-surface)",
            borderColor: "var(--border-subtle)",
          }}
          data-testid="action-objectref-suggest-popover"
        >
          {loading ? (
            <div className="px-2 py-1.5 text-[11px]" style={{ color: "var(--text-muted)" }}>
              {t("timeseriesSpatialSuggestExports.suggestLoading")}
            </div>
          ) : items.length === 0 ? (
            <div className="px-2 py-1.5 text-[11px]" style={{ color: "var(--text-muted)" }}>
              {t("timeseriesSpatialSuggestExports.suggestEmpty")}
            </div>
          ) : (
            items.map((s) => (
              <button
                key={`${s.objectType}:${s.pk}`}
                type="button"
                onMouseDown={(e) => {
                  e.preventDefault();
                  onChange(s.pk);
                  setOpen(false);
                }}
                onClick={() => {
                  onChange(s.pk);
                  setOpen(false);
                }}
                className="w-full text-left rounded px-2 py-1.5 text-[11.5px] transition-colors cursor-pointer flex flex-col gap-0.5"
                style={{
                  background: "var(--bg-surface-muted)",
                  color: "var(--text-primary)",
                }}
                data-testid={`action-suggest-item-${s.pk}`}
              >
                <div className="flex items-center justify-between gap-1.5">
                  <span className="font-medium truncate">{s.title || s.pk}</span>
                  <span className="font-mono text-[10.5px] shrink-0" style={{ color: "var(--text-secondary)" }}>
                    {s.pk}
                  </span>
                </div>
                <div className="flex items-center gap-1.5 flex-wrap text-[10px]" style={{ color: "var(--text-muted)" }}>
                  {s.matchedField && (
                    <span>
                      {t("timeseriesSpatialSuggestExports.suggestMatchedField", { field: s.matchedField })}
                    </span>
                  )}
                  {(s.markings ?? []).map((m) => (
                    <Badge key={m} tone="amber" mono className="text-[9.5px]">
                      {m}
                    </Badge>
                  ))}
                </div>
              </button>
            ))
          )}
        </div>
      )}
    </div>
  );
}
