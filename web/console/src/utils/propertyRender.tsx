import { Badge, type BadgeTone } from "../design-system";
import type { AppLocale } from "../i18n";
import { resolveEnumLabel } from "../i18n/ontology";
import type { CompiledOntology, ConditionalFormatRule, Property, PropertyRenderHints } from "../types";

function mapHintToneToBadgeTone(tone?: string): BadgeTone {
  switch ((tone || "").toLowerCase()) {
    case "danger":
      return "red";
    case "warning":
      return "amber";
    case "success":
      return "green";
    case "info":
      return "blue";
    default:
      return "neutral";
  }
}

/** Zero-eval conditional formatting evaluator for Ontology PropertyRenderHints (OT037). */
export function evaluateConditionalFormatting(
  raw: unknown,
  rules?: ConditionalFormatRule[],
): ConditionalFormatRule | null {
  if (!rules || rules.length === 0) return null;
  const isEmpty =
    raw === null ||
    raw === undefined ||
    raw === "" ||
    (Array.isArray(raw) && raw.length === 0);

  for (const rule of rules) {
    const op = (rule.op || "").trim();
    let matched = false;
    switch (op) {
      case "isEmpty":
        matched = isEmpty;
        break;
      case "isNotEmpty":
        matched = !isEmpty;
        break;
      case "eq":
        matched = !isEmpty && String(raw) === String(rule.value ?? "");
        break;
      case "ne":
        matched = String(raw ?? "") !== String(rule.value ?? "");
        break;
      case "gt":
        matched = !isEmpty && Number(raw) > Number(rule.value);
        break;
      case "gte":
        matched = !isEmpty && Number(raw) >= Number(rule.value);
        break;
      case "lt":
        matched = !isEmpty && Number(raw) < Number(rule.value);
        break;
      case "lte":
        matched = !isEmpty && Number(raw) <= Number(rule.value);
        break;
      case "in":
        matched =
          !isEmpty &&
          Array.isArray(rule.value) &&
          rule.value.map(String).includes(String(raw));
        break;
      case "contains":
        matched =
          !isEmpty &&
          String(raw).toLowerCase().includes(String(rule.value ?? "").toLowerCase());
        break;
    }
    if (matched) return rule;
  }
  return null;
}

function defaultTextForValue(
  raw: unknown,
  prop: Property | undefined,
  ontology: CompiledOntology | undefined,
  locale: string,
): string {
  if (raw === null || raw === undefined || raw === "") return "—";
  if (typeof raw === "boolean") {
    return locale.startsWith("en") ? (raw ? "Yes" : "No") : raw ? "是" : "否";
  }
  if (typeof raw === "object") {
    const obj = raw as Record<string, unknown>;
    if (typeof obj.lat === "number" && typeof obj.lon === "number") {
      return `${obj.lat.toFixed(4)}, ${obj.lon.toFixed(4)}`;
    }
    if (typeof obj.type === "string" && "coordinates" in obj) {
      return `GeoShape (${obj.type})`;
    }
    if (Array.isArray(raw)) return raw.map(String).join(", ");
    return JSON.stringify(raw);
  }
  const str = String(raw);
  if (prop) {
    const appLocale: AppLocale = locale.startsWith("en") ? "en-US" : "zh-CN";
    const enumRes = resolveEnumLabel(raw, prop, ontology, appLocale);
    if (enumRes.isLocalized && enumRes.label) return enumRes.label;
  }
  return str;
}

/** Formats a raw property value using Ontology-level PropertyRenderHints (OT037). */
export function formatPropertyWithHints(
  raw: unknown,
  prop: Property | undefined,
  ontology: CompiledOntology | undefined,
  locale: string,
  overrideHints?: Partial<PropertyRenderHints>,
): string {
  if (raw === null || raw === undefined || raw === "") return "—";
  const hints: PropertyRenderHints | undefined = prop?.renderHints
    ? { ...prop.renderHints, ...overrideHints }
    : overrideHints && Object.keys(overrideHints).length > 0
      ? (overrideHints as PropertyRenderHints)
      : undefined;

  const fmt = (hints?.format || "").trim();
  const precision = hints?.precision;
  const useGrouping = hints?.thousandsSeparator !== false;
  const intlLocale = locale.startsWith("en") ? "en-US" : "zh-CN";

  if (fmt === "currency") {
    const num = Number(raw);
    if (Number.isFinite(num)) {
      const code = (hints?.currencyCode || (locale.startsWith("en") ? "USD" : "CNY")).trim();
      try {
        return new Intl.NumberFormat(intlLocale, {
          style: "currency",
          currency: code,
          minimumFractionDigits: precision ?? 2,
          maximumFractionDigits: precision ?? 2,
          useGrouping,
        }).format(num);
      } catch {
        const formatted = num.toLocaleString(intlLocale, {
          minimumFractionDigits: precision ?? 2,
          maximumFractionDigits: precision ?? 2,
          useGrouping,
        });
        return `${code} ${formatted}`;
      }
    }
  }

  if (fmt === "percent") {
    const num = Number(raw);
    if (Number.isFinite(num)) {
      const pct = Math.abs(num) <= 1 ? num * 100 : num;
      const formatted = pct.toLocaleString(intlLocale, {
        minimumFractionDigits: precision ?? 1,
        maximumFractionDigits: precision ?? 1,
        useGrouping,
      });
      return `${formatted}%`;
    }
  }

  if (fmt === "number") {
    const num = Number(raw);
    if (Number.isFinite(num)) {
      const formatted = num.toLocaleString(intlLocale, {
        minimumFractionDigits: precision,
        maximumFractionDigits: precision ?? 2,
        useGrouping,
      });
      return hints?.unit ? `${formatted} ${hints.unit}` : formatted;
    }
  }

  if (fmt === "datetime") {
    const d = new Date(String(raw));
    if (!Number.isNaN(d.getTime())) {
      return d.toLocaleString(intlLocale);
    }
  }

  if (fmt === "duration") {
    const num = Number(raw);
    if (Number.isFinite(num)) {
      const unit = hints?.unit || (locale.startsWith("en") ? "h" : "小时");
      const formatted =
        precision !== undefined ? num.toFixed(precision) : Number.isInteger(num) ? String(num) : num.toFixed(1);
      return `${formatted} ${unit}`;
    }
  }

  const base = defaultTextForValue(raw, prop, ontology, locale);
  if (hints?.unit && fmt !== "badge") {
    return `${base} ${hints.unit}`;
  }
  return base;
}

export interface FormattedPropertyValueProps {
  value: unknown;
  property?: Property;
  ontology?: CompiledOntology;
  locale: string;
  overrideHints?: Partial<PropertyRenderHints>;
}

/**
 * Shared metadata-driven renderer inheriting Ontology PropertyRenderHints & conditionalFormatting
 * across Object Explorer, Object Views 360°, Workshop tables/cards, and Quiver canvases.
 */
export function FormattedPropertyValue({
  value,
  property,
  ontology,
  locale,
  overrideHints,
}: FormattedPropertyValueProps) {
  const hints = property?.renderHints;
  const matched = evaluateConditionalFormatting(value, hints?.conditionalFormatting);
  const formatted = formatPropertyWithHints(value, property, ontology, locale, overrideHints);

  if (matched) {
    const localizedBadge =
      matched.i18n?.[locale]?.displayName ||
      matched.i18n?.[locale.startsWith("en") ? "en-US" : "zh-CN"]?.displayName ||
      matched.badgeText;
    const label = localizedBadge ? `${formatted} · ${localizedBadge}` : formatted;
    const badgeTone = mapHintToneToBadgeTone(matched.tone);
    if (hints?.format === "badge" || matched.badgeText || matched.tone !== "neutral") {
      return (
        <Badge tone={badgeTone} className={matched.bold ? "font-semibold" : undefined}>
          {label}
        </Badge>
      );
    }
    return <span className={matched.bold ? "font-semibold" : undefined}>{label}</span>;
  }

  if (hints?.format === "badge" && formatted !== "—") {
    return <Badge tone="neutral">{formatted}</Badge>;
  }

  return <span>{formatted}</span>;
}
